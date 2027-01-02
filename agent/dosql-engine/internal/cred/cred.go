package cred

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Target describes a normalized database connection resolved strictly from a
// Gateway-materialized 0600 DOOPS_CRED_FILE_* file (never from CLI argv).
type Target struct {
	Engine         string `json:"engine"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	User           string `json:"-"`
	Password       string `json:"-"`
	Database       string `json:"database"`
	DatabaseLocked bool   `json:"database_locked,omitempty"`
	SSLMode        string `json:"ssl_mode,omitempty"`
	AuthSource     string `json:"auth_source,omitempty"`
	RawURI         string `json:"-"`
	SourceEnv      string `json:"source_env,omitempty"`
}

var (
	ErrMissingCredential = errors.New("missing_credential_file: no DOOPS_CRED_FILE_* materialized")
	ErrInvalidCredential = errors.New("invalid_credential_payload")
	ErrUnsupportedEngine = errors.New("unsupported_engine")
	ErrDatabaseLocked    = errors.New("database_override_forbidden: credential is locked to its bound database")
	ErrDatabaseRequired  = errors.New("database_required: write operations require an explicit non-system target database")
)

var defaultPorts = map[string]int{
	"mysql":    3306,
	"postgres": 5432,
	"mongodb":  27017,
}

var mysqlSystemDBs = map[string]bool{
	"":                   true,
	"mysql":              true,
	"information_schema": true,
	"performance_schema": true,
	"sys":                true,
}

var postgresSystemDBs = map[string]bool{
	"":          true,
	"postgres":  true,
	"kingbase":  true,
	"template0": true,
	"template1": true,
}

var mongoSystemDBs = map[string]bool{
	"":       true,
	"admin":  true,
	"local":  true,
	"config": true,
}

// NormalizeEngine canonicalizes common engine aliases to mysql | postgres | mongodb.
func NormalizeEngine(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return "auto"
	case "mysql", "mariadb", "tidb", "oceanbase", "mysql2":
		return "mysql"
	case "postgres", "postgresql", "pg", "kingbase", "kingbasees", "opengauss", "gaussdb":
		return "postgres"
	case "mongo", "mongodb", "mongodb+srv":
		return "mongodb"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

// SecretValues returns raw, URL-encoded, and Base64 variants of secrets for redaction.
func (t *Target) SecretValues() []string {
	if t == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if len(v) < 3 {
			return
		}
		variants := []string{
			v,
			url.QueryEscape(v),
			url.PathEscape(v),
			base64.StdEncoding.EncodeToString([]byte(v)),
		}
		for _, item := range variants {
			if len(item) >= 3 && !seen[item] {
				seen[item] = true
				out = append(out, item)
			}
		}
	}
	add(t.Password)
	add(t.RawURI)
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// Redact replaces any known secret variants in text with [REDACTED].
func Redact(text string, secrets []string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	out := text
	for _, s := range secrets {
		if s != "" {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	return out
}

// IsSystemOrDefaultDatabase reports whether dbName is a shared/default instance
// database rather than an application schema.
func IsSystemOrDefaultDatabase(engine, dbName string) bool {
	db := strings.ToLower(strings.TrimSpace(dbName))
	switch NormalizeEngine(engine) {
	case "mysql":
		return mysqlSystemDBs[db]
	case "postgres":
		return postgresSystemDBs[db]
	case "mongodb":
		return mongoSystemDBs[db]
	default:
		return db == ""
	}
}

// ResolveEffectiveDatabase applies cross-database read/write rules.
// Shared instance credentials bound to a default/system DB may read other
// visible databases on the same instance via overrideDB; writes require an
// explicit non-system database and locked credentials reject overrides.
func (t *Target) ResolveEffectiveDatabase(overrideDB string, readOnly bool) (string, error) {
	overrideDB = strings.TrimSpace(overrideDB)
	bound := strings.TrimSpace(t.Database)

	if overrideDB != "" {
		if err := validateDatabaseIdentifier(overrideDB); err != nil {
			return "", err
		}
		if t.DatabaseLocked && bound != "" && !strings.EqualFold(overrideDB, bound) {
			return "", ErrDatabaseLocked
		}
		if !readOnly && bound != "" && !IsSystemOrDefaultDatabase(t.Engine, bound) && !strings.EqualFold(overrideDB, bound) {
			return "", ErrDatabaseLocked
		}
		if !readOnly && IsSystemOrDefaultDatabase(t.Engine, overrideDB) {
			return "", ErrDatabaseRequired
		}
		return overrideDB, nil
	}

	if !readOnly && IsSystemOrDefaultDatabase(t.Engine, bound) {
		return "", ErrDatabaseRequired
	}
	return bound, nil
}

func validateDatabaseIdentifier(name string) error {
	if name == "" || len(name) > 128 {
		return fmt.Errorf("invalid_database_name: %q", name)
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '$' {
			continue
		}
		return fmt.Errorf("invalid_database_name: illegal character in %q", name)
	}
	return nil
}

// LoadFromEnv locates and parses a materialized DOOPS_CRED_FILE_* JSON/URI file.
func LoadFromEnv(credEnvKey, engineOverride string) (*Target, error) {
	type candidate struct {
		key  string
		path string
	}
	var cands []candidate
	seen := map[string]bool{}
	push := func(k string) {
		k = strings.TrimSpace(k)
		if k == "" {
			return
		}
		if !strings.HasPrefix(k, "DOOPS_CRED_FILE_") {
			k = "DOOPS_CRED_FILE_" + k
		}
		if seen[k] {
			return
		}
		v := strings.TrimSpace(os.Getenv(k))
		if v == "" {
			return
		}
		seen[k] = true
		cands = append(cands, candidate{key: k, path: v})
	}

	if strings.TrimSpace(credEnvKey) != "" {
		push(credEnvKey)
	}
	for _, k := range []string{"DOOPS_CRED_FILE_DB", "DOOPS_CRED_FILE_DB_CREDENTIAL", "DOOPS_CRED_FILE_DATABASE"} {
		push(k)
	}
	envPairs := os.Environ()
	sort.Strings(envPairs)
	for _, kv := range envPairs {
		k, _, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(k, "DOOPS_CRED_FILE_") {
			push(k)
		}
	}

	for _, c := range cands {
		rawBytes, err := os.ReadFile(c.path)
		if err != nil {
			continue
		}
		raw := strings.TrimSpace(string(rawBytes))
		if raw == "" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			payload = map[string]any{"connection_uri": raw}
		}
		return ParsePayload(payload, engineOverride, c.key)
	}
	return nil, ErrMissingCredential
}

// ParsePayload parses either structured fields or connection_uri/dsn payloads.
func ParsePayload(payload map[string]any, engineOverride, sourceEnv string) (*Target, error) {
	if len(payload) == 0 {
		return nil, fmt.Errorf("%w: empty payload", ErrInvalidCredential)
	}

	strField := func(keys ...string) string {
		for _, k := range keys {
			if raw, ok := payload[k]; ok && raw != nil {
				s := strings.TrimSpace(fmt.Sprint(raw))
				if s != "" && s != "<nil>" {
					return s
				}
			}
		}
		return ""
	}
	boolField := func(keys ...string) bool {
		for _, k := range keys {
			if raw, ok := payload[k]; ok && raw != nil {
				switch v := raw.(type) {
				case bool:
					return v
				case string:
					b, err := strconv.ParseBool(strings.TrimSpace(v))
					if err == nil {
						return b
					}
				}
			}
		}
		return false
	}

	t := &Target{
		Engine:         NormalizeEngine(engineOverride),
		Host:           strField("host", "hostname", "server"),
		User:           strField("user", "username", "uid"),
		Password:       strField("password", "passwd", "pwd"),
		Database:       strField("database", "dbname", "db", "database_name", "schema"),
		DatabaseLocked: boolField("database_locked", "lock_database"),
		SSLMode:        strField("sslmode", "ssl_mode", "tls", "ssl"),
		AuthSource:     strField("auth_source", "authSource"),
		SourceEnv:      sourceEnv,
	}

	if portStr := strField("port"); portStr != "" {
		if p, err := strconv.Atoi(portStr); err == nil && p > 0 && p <= 65535 {
			t.Port = p
		}
	}
	if t.Engine == "auto" {
		t.Engine = NormalizeEngine(strField("engine", "type", "dialect", "database_engine"))
	}

	rawURI := strField("connection_uri", "dsn", "uri", "url", "connection_url")
	if rawURI != "" {
		t.RawURI = rawURI
		if err := mergeURI(t, rawURI); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidCredential, err)
		}
	}

	if t.Engine == "auto" {
		switch t.Port {
		case 3306, 4000:
			t.Engine = "mysql"
		case 5432, 54321, 26000:
			t.Engine = "postgres"
		case 27017:
			t.Engine = "mongodb"
		default:
			t.Engine = "mysql"
		}
	}

	if _, ok := defaultPorts[t.Engine]; !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedEngine, t.Engine)
	}
	if t.Host == "" && !strings.HasPrefix(strings.ToLower(t.RawURI), "mongodb") {
		return nil, fmt.Errorf("%w: missing host", ErrInvalidCredential)
	}
	if t.Port == 0 {
		t.Port = defaultPorts[t.Engine]
	}
	return t, nil
}

func mergeURI(t *Target, rawURI string) error {
	// Support Go MySQL DSN form: user:pass@tcp(host:port)/dbname?params
	if !strings.Contains(rawURI, "://") && strings.Contains(rawURI, "@tcp(") {
		if t.Engine == "auto" {
			t.Engine = "mysql"
		}
		at := strings.Index(rawURI, "@tcp(")
		userPass := rawURI[:at]
		rest := rawURI[at+len("@tcp("):]
		closeIdx := strings.Index(rest, ")")
		if closeIdx < 0 {
			return errors.New("malformed tcp() dsn")
		}
		hostPort := rest[:closeIdx]
		after := rest[closeIdx+1:]
		if u, p, ok := strings.Cut(userPass, ":"); ok {
			if t.User == "" {
				t.User = u
			}
			if t.Password == "" {
				t.Password = p
			}
		} else if t.User == "" {
			t.User = userPass
		}
		if h, pStr, ok := strings.Cut(hostPort, ":"); ok {
			if t.Host == "" {
				t.Host = h
			}
			if t.Port == 0 {
				if p, err := strconv.Atoi(pStr); err == nil {
					t.Port = p
				}
			}
		} else if t.Host == "" {
			t.Host = hostPort
		}
		if strings.HasPrefix(after, "/") {
			dbAndQuery := strings.TrimPrefix(after, "/")
			dbPart, queryPart, _ := strings.Cut(dbAndQuery, "?")
			if t.Database == "" {
				t.Database = strings.TrimSpace(dbPart)
			}
			if queryPart != "" && t.SSLMode == "" {
				if q, err := url.ParseQuery(queryPart); err == nil {
					if tlsVal := q.Get("tls"); tlsVal != "" {
						t.SSLMode = tlsVal
					}
				}
			}
		}
		return nil
	}

	u, err := parseFlexibleURI(rawURI)
	if err != nil {
		return errors.New("malformed connection_uri")
	}
	if t.Engine == "auto" && u.Scheme != "" {
		t.Engine = NormalizeEngine(u.Scheme)
	}
	if t.Host == "" && u.Hostname() != "" {
		t.Host = u.Hostname()
	}
	if t.Port == 0 && u.Port() != "" {
		if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 && p <= 65535 {
			t.Port = p
		}
	}
	if u.User != nil {
		if t.User == "" {
			t.User = u.User.Username()
		}
		if t.Password == "" {
			if p, ok := u.User.Password(); ok {
				t.Password = p
			}
		}
	}
	if t.Database == "" {
		t.Database = strings.TrimPrefix(strings.TrimSpace(u.Path), "/")
	}
	q := u.Query()
	if t.SSLMode == "" {
		for _, k := range []string{"sslmode", "tls", "ssl"} {
			if v := strings.TrimSpace(q.Get(k)); v != "" {
				t.SSLMode = v
				break
			}
		}
	}
	if t.AuthSource == "" {
		if v := strings.TrimSpace(q.Get("authSource")); v != "" {
			t.AuthSource = v
		}
	}
	return nil
}

// parseFlexibleURI handles standard RFC 3986 URIs and also recovers DB URIs
// whose password contains unescaped '/', '@', '#', or '%' characters.
func parseFlexibleURI(rawURI string) (*url.URL, error) {
	if u, err := url.Parse(rawURI); err == nil && u.Hostname() != "" {
		return u, nil
	}
	scheme, rest, ok := strings.Cut(rawURI, "://")
	if !ok || scheme == "" {
		return url.Parse(rawURI)
	}
	queryPart := ""
	authorityAndPath := rest
	if beforeQ, afterQ, hasQ := strings.Cut(rest, "?"); hasQ {
		authorityAndPath = beforeQ
		queryPart = "?" + afterQ
	}
	atIdx := strings.LastIndex(authorityAndPath, "@")
	if atIdx <= 0 {
		return url.Parse(rawURI)
	}
	userInfo := authorityAndPath[:atIdx]
	hostAndPath := authorityAndPath[atIdx+1:]
	var encodedUser string
	if user, pass, hasPass := strings.Cut(userInfo, ":"); hasPass {
		encodedUser = url.UserPassword(user, pass).String()
	} else {
		encodedUser = url.User(userInfo).String()
	}
	rebuilt := scheme + "://" + encodedUser + "@" + hostAndPath + queryPart
	return url.Parse(rebuilt)
}
