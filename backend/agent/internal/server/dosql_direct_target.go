package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/user/doops/agent/api"
)

type doSQLTarget struct {
	Engine   string
	Driver   string
	DSN      string
	Database string
	Address  string
}

// readDoSQLSecretData reads the Gateway-materialized Secret only after its
// credential identity labels prove it is the binding this operation was granted.
// When materialized via runtimeOpaqueContextKind (ephemeral 0600 env.json used
// by on-demand read-only MCP leases or non-K8s targets), it reads that verified
// runtime file directly without invoking kubectl.
func readDoSQLSecretData(ctx context.Context, binding api.AgentCredentialBinding) (map[string]string, error) {
	if binding.ContextKind == runtimeOpaqueContextKind && validRuntimeOpaqueEnvPath(binding.ContextSocket) {
		return readRuntimeDoSQLSecretFile(binding)
	}
	output, err := exec.CommandContext(ctx, "kubectl", "get", "secret", binding.ResourceName,
		"-n", binding.Namespace, "-o", "json").Output()
	if err != nil {
		return nil, errors.New("dosql_credential_secret_unavailable")
	}
	var secret doSQLSecret
	if err := json.Unmarshal(output, &secret); err != nil {
		return nil, errors.New("dosql_credential_secret_invalid")
	}
	if secret.Metadata.Labels["doops.sh/credential-id"] != binding.CredentialID ||
		secret.Metadata.Labels["doops.sh/credential-grant-id"] != binding.GrantID ||
		secret.Metadata.Annotations["doops.sh/credential-version"] != binding.VersionID {
		return nil, errors.New("dosql_credential_secret_scope_mismatch")
	}
	data := make(map[string]string, len(binding.Keys))
	for _, key := range binding.Keys {
		encoded, ok := secret.Data[key]
		if !ok {
			return nil, errors.New("dosql_credential_secret_key_missing")
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, errors.New("dosql_credential_secret_invalid")
		}
		data[key] = string(decoded)
	}
	return data, nil
}

func readRuntimeDoSQLSecretFile(binding api.AgentCredentialBinding) (map[string]string, error) {
	info, err := os.Lstat(binding.ContextSocket)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		return nil, errors.New("dosql_credential_secret_unavailable")
	}
	raw, err := os.ReadFile(binding.ContextSocket)
	if err != nil {
		return nil, errors.New("dosql_credential_secret_unavailable")
	}
	defer clear(raw)
	var all map[string]string
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, errors.New("dosql_credential_secret_invalid")
	}
	data := make(map[string]string, len(binding.Keys))
	for _, key := range binding.Keys {
		val, ok := all[key]
		if !ok {
			return nil, errors.New("dosql_credential_secret_key_missing")
		}
		data[key] = val
	}
	return data, nil
}

func doSQLConnectionTarget(engine, databaseName string, data map[string]string) (doSQLTarget, error) {
	switch engine {
	case "postgres":
		return doSQLURITarget(engine, "pgx", databaseName, data["connection_uri"], doSQLSchemesForEngine(engine), "5432")
	case "oracle":
		return doSQLURITarget(engine, "oracle", databaseName, data["connection_uri"], doSQLSchemesForEngine(engine), "1521")
	case "mongodb":
		return doSQLURITarget(engine, "mongo", databaseName, data["connection_uri"], doSQLSchemesForEngine(engine), "27017")
	case "mssql":
		return doSQLMSSQLTarget(databaseName, data["connection_uri"])
	case "mysql":
		if uri := data["connection_uri"]; uri != "" {
			return doSQLMySQLTarget(databaseName, uri, "", "", "")
		}
		return doSQLMySQLTarget(databaseName, data["SPRING_DATASOURCE_URL"], "jdbc:mysql://",
			data["SPRING_DATASOURCE_USERNAME"], data["SPRING_DATASOURCE_PASSWORD"])
	}
	if _, err := doSQLExternalDriverPath(engine); err == nil {
		return doSQLExternalTarget(engine, databaseName, data["connection_uri"])
	}
	return doSQLTarget{}, errors.New("dosql_engine_invalid")
}

// isInstanceDefaultDatabase returns true when a database credential URI points
// to a server-level default/admin database rather than an isolated application
// database. Such shared-instance credentials may switch to a validated sibling
// database on the same authorized host/port/user for strictly read-only calls.
func isInstanceDefaultDatabase(engine, database string) bool {
	db := strings.ToLower(strings.TrimSpace(database))
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "mysql":
		return db == "" || db == "mysql" || db == "sys"
	case "postgres":
		return db == "" || db == "postgres" || db == "template1" || db == "kingbase"
	case "mssql":
		return db == "" || db == "master"
	case "mongodb":
		return db == "" || db == "admin"
	default:
		return false
	}
}

// retargetDoSQLReadTarget produces a copy of an already-validated doSQLTarget
// pointing to a different database on the exact same host, port, user, and
// driver options. Only safe single-segment database identifiers are accepted.
func retargetDoSQLReadTarget(target doSQLTarget, newDB string) (doSQLTarget, error) {
	newDB = strings.TrimSpace(newDB)
	if !validDatabaseName(newDB) {
		return doSQLTarget{}, fmt.Errorf("dosql_request_invalid: database_name %q is invalid", newDB)
	}
	if newDB == target.Database {
		return target, nil
	}
	switch target.Engine {
	case "mysql":
		cfg, err := mysql.ParseDSN(target.DSN)
		if err != nil {
			return doSQLTarget{}, errors.New("dosql_connection_uri_invalid: cannot retarget mysql DSN")
		}
		cfg.DBName = newDB
		out := target
		out.DSN = cfg.FormatDSN()
		out.Database = newDB
		return out, nil
	case "postgres", "mongodb":
		parsed, rawHostList, err := parseDoSQLURI(target.DSN)
		if err != nil {
			return doSQLTarget{}, fmt.Errorf("dosql_connection_uri_invalid: cannot retarget %s DSN", target.Engine)
		}
		parsed.Path = "/" + newDB
		hostPart := parsed.Host
		if rawHostList != "" {
			hostPart = rawHostList
		}
		var dsn strings.Builder
		dsn.WriteString(parsed.Scheme)
		dsn.WriteString("://")
		if parsed.User != nil {
			dsn.WriteString(parsed.User.String())
			dsn.WriteByte('@')
		}
		dsn.WriteString(hostPart)
		dsn.WriteString(parsed.EscapedPath())
		if parsed.RawQuery != "" {
			dsn.WriteByte('?')
			dsn.WriteString(parsed.RawQuery)
		}
		out := target
		out.DSN = dsn.String()
		out.Database = newDB
		return out, nil
	case "mssql":
		parsed, err := url.Parse(target.DSN)
		if err != nil {
			return doSQLTarget{}, errors.New("dosql_connection_uri_invalid: cannot retarget mssql DSN")
		}
		q := parsed.Query()
		q.Set("database", newDB)
		parsed.RawQuery = q.Encode()
		out := target
		out.DSN = parsed.String()
		out.Database = newDB
		return out, nil
	default:
		return doSQLTarget{}, fmt.Errorf("dosql_database_name_mismatch: credential points to %q, request names %q", target.Database, newDB)
	}
}

// The mssql driver takes its database as a query parameter, so the URL path is
// moved there before the DSN is formed.
func doSQLMSSQLTarget(databaseName, raw string) (doSQLTarget, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "sqlserver" && parsed.Scheme != "mssql") {
		return doSQLTarget{}, errors.New("dosql_connection_uri_invalid: mssql credential needs connection_uri sqlserver://user:password@host:port/database")
	}
	if err := doSQLValidateTargetURI("mssql", parsed); err != nil {
		return doSQLTarget{}, err
	}
	database := strings.Trim(parsed.Path, "/")
	if database != databaseName {
		return doSQLTarget{}, fmt.Errorf("dosql_database_name_mismatch: credential points to %q, request names %q", database, databaseName)
	}
	port := parsed.Port()
	if port == "" {
		port = "1433"
	}
	query := parsed.Query()
	query.Set("database", database)
	dsn := url.URL{Scheme: "sqlserver", User: parsed.User, Host: net.JoinHostPort(parsed.Hostname(), port), RawQuery: query.Encode()}
	return doSQLTarget{Engine: "mssql", Driver: "sqlserver", DSN: dsn.String(), Database: database, Address: dsn.Host}, nil
}

// splitMultiHostURI separates the raw authority host list before invoking
// net/url.Parse, because Go's net/url rejects RFC-3986-incompatible multi-host
// authorities such as "db-a.test:5432,db-b.test" or "[::1]:5432,[::2]:5433"
// that libpq/pgx v5.13+ and MongoDB accept.
func parseDoSQLURI(raw string) (*url.URL, string, error) {
	trimmed := strings.TrimSpace(raw)
	schemeEnd := strings.Index(trimmed, "://")
	if schemeEnd <= 0 {
		u, err := url.Parse(trimmed)
		return u, "", err
	}
	afterScheme := trimmed[schemeEnd+3:]
	authEnd := strings.IndexAny(afterScheme, "/?#")
	authority := afterScheme
	rest := ""
	if authEnd >= 0 {
		authority = afterScheme[:authEnd]
		rest = afterScheme[authEnd:]
	}
	userPart := ""
	hostList := authority
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		userPart = authority[:at+1]
		hostList = authority[at+1:]
	}
	if !strings.Contains(hostList, ",") {
		u, err := url.Parse(trimmed)
		return u, "", err
	}
	u, err := url.Parse(trimmed[:schemeEnd+3] + userPart + "placeholder.invalid" + rest)
	if err != nil {
		return nil, "", err
	}
	return u, hostList, nil
}

func doSQLURITarget(engine, driver, databaseName, raw string, schemes []string, defaultPort string) (doSQLTarget, error) {
	parsed, rawHostList, err := parseDoSQLURI(raw)
	if err != nil || (rawHostList == "" && parsed.Hostname() == "") || !containsDoSQLString(schemes, parsed.Scheme) {
		return doSQLTarget{}, fmt.Errorf("dosql_connection_uri_invalid: %s credential needs connection_uri %s://user:password@host:port/database", engine, schemes[0])
	}
	if err := doSQLValidateTargetURI(engine, parsed); err != nil {
		return doSQLTarget{}, err
	}
	database := strings.Trim(parsed.Path, "/")
	if database != databaseName {
		return doSQLTarget{}, fmt.Errorf("dosql_database_name_mismatch: credential points to %q, request names %q", database, databaseName)
	}
	effectiveDefaultPort := defaultPort
	if parsed.Scheme == "kingbase" || parsed.Scheme == "kingbase8" {
		effectiveDefaultPort = "54321"
	}
	port := parsed.Port()
	if port == "" {
		port = effectiveDefaultPort
	}
	address := net.JoinHostPort(parsed.Hostname(), port)
	if engine == "mongodb" || engine == "postgres" {
		hostList := parsed.Host
		if rawHostList != "" {
			hostList = rawHostList
		}
		var endpoints []string
		for _, host := range strings.Split(hostList, ",") {
			endpoint, err := url.Parse(engine + "://" + host)
			if err != nil || endpoint.Hostname() == "" {
				return doSQLTarget{}, errors.New("dosql_connection_uri_invalid: invalid database endpoint")
			}
			port := endpoint.Port()
			if port == "" {
				port = effectiveDefaultPort
			}
			endpoints = append(endpoints, net.JoinHostPort(endpoint.Hostname(), port))
		}
		address = strings.Join(endpoints, ",")
	} else if rawHostList != "" {
		return doSQLTarget{}, errors.New("dosql_connection_uri_invalid: multi-host authority is unsupported for this engine")
	}
	// The driver must receive the same explicit endpoint as the journal.
	// In particular, pgx otherwise takes an omitted port from PGPORT.
	scheme := parsed.Scheme
	if engine == "postgres" {
		scheme = "postgres"
	}
	var dsn strings.Builder
	dsn.WriteString(scheme)
	dsn.WriteString("://")
	if parsed.User != nil {
		dsn.WriteString(parsed.User.String())
		dsn.WriteByte('@')
	}
	dsn.WriteString(address)
	dsn.WriteString(parsed.EscapedPath())
	if parsed.RawQuery != "" {
		dsn.WriteByte('?')
		dsn.WriteString(parsed.RawQuery)
	}
	return doSQLTarget{
		Engine: engine, Driver: driver, DSN: dsn.String(), Database: database,
		Address: address,
	}, nil
}

func doSQLValidateTargetURI(engine string, parsed *url.URL) error {
	if parsed.Path == "/" || parsed.Path != "/"+strings.Trim(parsed.Path, "/") || parsed.Fragment != "" {
		return errors.New("dosql_connection_uri_invalid: use exactly /database without a trailing slash or fragment")
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return errors.New("dosql_connection_uri_invalid: malformed query options")
	}
	// These driver options can replace or add to the authority/path target.
	// Reject them before selecting a journal, instead of silently discarding
	// them or hashing connection strings that contain rotating credentials.
	var forbidden []string
	switch engine {
	case "postgres":
		forbidden = []string{"host", "hostaddr", "port", "database", "dbname", "service", "servicefile"}
	case "mssql":
		forbidden = []string{"server", "port", "database", "failoverpartner", "failoverport"}
	case "oracle":
		forbidden = []string{"connstr", "server", "service name", "sid", "instance name", "unix socket"}
	case "mongodb":
		forbidden = []string{"host", "port", "database", "dbname"}
	}
	for key := range query {
		if containsDoSQLString(forbidden, strings.ToLower(key)) {
			return errors.New("dosql_connection_uri_target_override_unsupported: put the endpoint and database in URI authority/path, without target or failover query options")
		}
	}
	return nil
}

func doSQLMySQLTarget(databaseName, raw, prefix, user, password string) (doSQLTarget, error) {
	if prefix != "" && !strings.HasPrefix(raw, prefix) {
		return doSQLTarget{}, errors.New("dosql_connection_uri_invalid: mysql credential needs SPRING_DATASOURCE_URL jdbc:mysql://host:port/database or connection_uri mysql://user:password@host:port/database")
	}
	if prefix == "" {
		parsed, err := url.Parse(strings.TrimSpace(raw))
		if err != nil {
			return doSQLTarget{}, errors.New("dosql_connection_uri_invalid: mysql host is missing")
		}
		if engine, ok := doSQLEngineForScheme(parsed.Scheme); !ok || engine != "mysql" {
			return doSQLTarget{}, errors.New("dosql_connection_uri_invalid: mysql credential needs connection_uri mysql://user:password@host:port/database")
		}
		raw, prefix = "mysql://"+parsed.Host+parsed.RequestURI(), "mysql://"
		if parsed.User != nil {
			raw = "mysql://" + parsed.User.String() + "@" + parsed.Host + parsed.RequestURI()
		}
	}
	parsed, err := url.Parse("mysql://" + strings.TrimPrefix(raw, prefix))
	if err != nil || parsed.Hostname() == "" {
		return doSQLTarget{}, errors.New("dosql_connection_uri_invalid: mysql host is missing")
	}
	if parsed.User != nil {
		user = parsed.User.Username()
		password, _ = parsed.User.Password()
	}
	database := strings.Trim(parsed.Path, "/")
	if database != databaseName {
		return doSQLTarget{}, fmt.Errorf("dosql_database_name_mismatch: credential points to %q, request names %q", database, databaseName)
	}
	port := parsed.Port()
	if port == "" {
		port = "3306"
	}
	config := mysql.NewConfig()
	config.User, config.Passwd = user, password
	config.Net, config.Addr, config.DBName = "tcp", net.JoinHostPort(parsed.Hostname(), port), database
	config.Timeout, config.MultiStatements = 10*time.Second, false
	if err := applyMySQLURIQueryParams(config, parsed.RawQuery); err != nil {
		return doSQLTarget{}, err
	}
	return doSQLTarget{Engine: "mysql", Driver: "mysql", DSN: config.FormatDSN(), Database: database, Address: config.Addr}, nil
}

// applyMySQLURIQueryParams preserves explicit TLS, charset, and timezone
// parameters instead of silently dropping them (which broke TLS-required RDS
// instances and silently downgraded connections to plaintext).
func applyMySQLURIQueryParams(config *mysql.Config, rawQuery string) error {
	if strings.TrimSpace(rawQuery) == "" {
		return nil
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return errors.New("dosql_connection_uri_invalid: malformed mysql query options")
	}
	params := map[string]string{}
	for key, values := range query {
		if len(values) == 0 {
			continue
		}
		val := strings.TrimSpace(values[len(values)-1])
		switch strings.ToLower(key) {
		case "tls":
			switch strings.ToLower(val) {
			case "true", "false", "skip-verify", "preferred":
				config.TLSConfig = strings.ToLower(val)
			default:
				return fmt.Errorf("dosql_connection_uri_invalid: unsupported mysql tls mode %q", val)
			}
		case "usessl":
			if strings.EqualFold(val, "true") {
				config.TLSConfig = "true"
			} else if strings.EqualFold(val, "false") {
				config.TLSConfig = "false"
			}
		case "sslmode":
			switch strings.ToUpper(val) {
			case "DISABLED":
				config.TLSConfig = "false"
			case "PREFERRED":
				config.TLSConfig = "preferred"
			case "REQUIRED", "VERIFY_CA", "VERIFY_IDENTITY":
				config.TLSConfig = "true"
			default:
				return fmt.Errorf("dosql_connection_uri_invalid: unsupported mysql sslMode %q", val)
			}
		case "charset", "characterencoding":
			if val != "" {
				params["charset"] = val
			}
		case "collation":
			if val != "" {
				config.Collation = val
			}
		case "loc", "servertimezone":
			if val != "" {
				loc, err := time.LoadLocation(val)
				if err != nil {
					return fmt.Errorf("dosql_connection_uri_invalid: invalid mysql timezone %q", val)
				}
				config.Loc = loc
			}
		case "parsetime":
			config.ParseTime = strings.EqualFold(val, "true") || val == "1"
		case "interpolateparams":
			config.InterpolateParams = strings.EqualFold(val, "true") || val == "1"
		case "useunicode", "allowpublickeyretrieval", "zerodatetimebehavior", "autoreconnect", "rewritebatchedstatements":
			// Harmless JDBC client hints with no Go driver security impact.
		case "host", "port", "dbname", "database":
			// Never allow query params to override authority/path destination.
		default:
			return fmt.Errorf("dosql_connection_uri_param_unsupported: unsupported mysql parameter %q", key)
		}
	}
	if len(params) > 0 {
		config.Params = params
	}
	return nil
}
