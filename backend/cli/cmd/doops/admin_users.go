package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"golang.org/x/term"
)

type gatewayAdminUserSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Disabled    bool   `json:"disabled"`
	HasPassword bool   `json:"has_password"`
	GrantCount  int    `json:"grant_count"`
	IsAdmin     bool   `json:"is_admin"`
	CreatedAt   string `json:"created_at"`
}

type gatewayAdminUsersResponse struct {
	Users []gatewayAdminUserSummary `json:"users"`
}

type gatewayAdminUserCreateRequest struct {
	Name     string `json:"name"`
	Password string `json:"password"`
	Admin    bool   `json:"admin"`
}

type gatewayAdminUserCreateResponse struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	IsAdmin bool   `json:"is_admin"`
}

type gatewayAdminGrant struct {
	ID        int64  `json:"id"`
	UserID    string `json:"user_id"`
	UserName  string `json:"user_name"`
	Cluster   string `json:"cluster"`
	Instance  string `json:"instance"`
	CreatedAt string `json:"created_at"`
}

type gatewayAdminGrantsResponse struct {
	Grants []gatewayAdminGrant `json:"grants"`
}

type gatewayAdminGrantRequest struct {
	UserID   string `json:"user_id,omitempty"`
	User     string `json:"user,omitempty"`
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
}

type gatewayAdminUserDisableRequest struct {
	UserID   string `json:"user_id"`
	Disabled bool   `json:"disabled"`
}

type gatewayAdminUserDeleteRequest struct {
	UserID string `json:"user_id,omitempty"`
	User   string `json:"user,omitempty"`
}

type gatewayAdminUserDeleteResponse struct {
	UserID  string `json:"user_id"`
	Deleted bool   `json:"deleted"`
}

type gatewayAdminUserPasswordRequest struct {
	UserID   string `json:"user_id,omitempty"`
	User     string `json:"user,omitempty"`
	Password string `json:"password"`
}

func GatewayAdminUsersList(gateway, adminToken string) ([]gatewayAdminUserSummary, error) {
	raw, err := gatewayAdminRequest("GET", gateway, adminToken, "/v1/admin/users", nil, nil)
	if err != nil {
		return nil, err
	}
	var parsed gatewayAdminUsersResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	return parsed.Users, nil
}

func GatewayAdminUserCreate(gateway, adminToken string, create gatewayAdminUserCreateRequest) (gatewayAdminUserCreateResponse, error) {
	create.Name = strings.TrimSpace(create.Name)
	if create.Name == "" {
		return gatewayAdminUserCreateResponse{}, fmt.Errorf("user is required")
	}
	if strings.TrimSpace(create.Password) == "" {
		return gatewayAdminUserCreateResponse{}, fmt.Errorf("password is required")
	}
	body, err := json.Marshal(create)
	if err != nil {
		return gatewayAdminUserCreateResponse{}, err
	}
	raw, err := gatewayAdminRequest("POST", gateway, adminToken, "/v1/admin/users", nil, body)
	if err != nil {
		return gatewayAdminUserCreateResponse{}, err
	}
	var parsed gatewayAdminUserCreateResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return gatewayAdminUserCreateResponse{}, err
	}
	if strings.TrimSpace(parsed.ID) == "" {
		return gatewayAdminUserCreateResponse{}, fmt.Errorf("gateway user create returned empty user id")
	}
	return parsed, nil
}

func GatewayAdminUserDisable(gateway, adminToken, userID string, disabled bool) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return fmt.Errorf("user id is required")
	}
	body, err := json.Marshal(gatewayAdminUserDisableRequest{UserID: userID, Disabled: disabled})
	if err != nil {
		return err
	}
	_, err = gatewayAdminRequest("POST", gateway, adminToken, "/v1/admin/users/disable", nil, body)
	return err
}

func GatewayAdminUserDelete(gateway, adminToken, userID, userName string) (gatewayAdminUserDeleteResponse, error) {
	userID = strings.TrimSpace(userID)
	userName = strings.TrimSpace(userName)
	if userID == "" && userName == "" {
		return gatewayAdminUserDeleteResponse{}, fmt.Errorf("user id or user is required")
	}
	if userID != "" && userName != "" {
		return gatewayAdminUserDeleteResponse{}, fmt.Errorf("user id and user are mutually exclusive")
	}
	body, err := json.Marshal(gatewayAdminUserDeleteRequest{UserID: userID, User: userName})
	if err != nil {
		return gatewayAdminUserDeleteResponse{}, err
	}
	raw, err := gatewayAdminRequest("POST", gateway, adminToken, "/v1/admin/users/delete", nil, body)
	if err != nil {
		return gatewayAdminUserDeleteResponse{}, err
	}
	var parsed gatewayAdminUserDeleteResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return gatewayAdminUserDeleteResponse{}, err
	}
	if !parsed.Deleted || strings.TrimSpace(parsed.UserID) == "" {
		return gatewayAdminUserDeleteResponse{}, fmt.Errorf("gateway user delete returned unexpected response")
	}
	return parsed, nil
}

func GatewayAdminUserPassword(gateway, adminToken, userID, userName, password string) error {
	userID = strings.TrimSpace(userID)
	userName = strings.TrimSpace(userName)
	password = strings.TrimSpace(password)
	if userID == "" && userName == "" {
		return fmt.Errorf("user id or user is required")
	}
	if userID != "" && userName != "" {
		return fmt.Errorf("user id and user are mutually exclusive")
	}
	if password == "" {
		return fmt.Errorf("password is required")
	}
	body, err := json.Marshal(gatewayAdminUserPasswordRequest{
		UserID: userID, User: userName, Password: password,
	})
	if err != nil {
		return err
	}
	_, err = gatewayAdminRequest("POST", gateway, adminToken, "/v1/admin/users/password", nil, body)
	return err
}

func GatewayAdminGrantsList(gateway, adminToken, userID string) ([]gatewayAdminGrant, error) {
	query := url.Values{}
	if strings.TrimSpace(userID) != "" {
		query.Set("user_id", strings.TrimSpace(userID))
	}
	raw, err := gatewayAdminRequest("GET", gateway, adminToken, "/v1/admin/grants", query, nil)
	if err != nil {
		return nil, err
	}
	var parsed gatewayAdminGrantsResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	return parsed.Grants, nil
}

func GatewayAdminGrantCreate(gateway, adminToken string, grant gatewayAdminGrantRequest) error {
	grant.UserID = strings.TrimSpace(grant.UserID)
	grant.User = strings.TrimSpace(grant.User)
	grant.Cluster = strings.TrimSpace(grant.Cluster)
	grant.Instance = strings.TrimSpace(grant.Instance)
	if grant.UserID == "" && grant.User == "" {
		return fmt.Errorf("user id or user is required")
	}
	if grant.Cluster == "" || grant.Instance == "" {
		return fmt.Errorf("cluster and instance are required")
	}
	body, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	_, err = gatewayAdminRequest("POST", gateway, adminToken, "/v1/admin/grants", nil, body)
	return err
}

func GatewayAdminGrantDelete(gateway, adminToken string, id int64) error {
	if id <= 0 {
		return fmt.Errorf("grant id must be positive")
	}
	_, err := gatewayAdminRequest("DELETE", gateway, adminToken, "/v1/admin/grants",
		url.Values{"id": []string{fmt.Sprintf("%d", id)}}, nil)
	return err
}

func runAdminUsers(args []string, servers []Server, configErr error) {
	if len(args) == 0 {
		printAdminUsersUsage(os.Stderr)
		os.Exit(2)
	}
	if isHelpArg(args[0]) {
		printAdminUsersUsage(os.Stdout)
		return
	}
	switch args[0] {
	case "list":
		runAdminUserList(args[1:], servers, configErr)
	case "create":
		runAdminUserCreate(args[1:], servers, configErr)
	case "password":
		runAdminUserPassword(args[1:], servers, configErr)
	case "disable":
		runAdminUserDisable(args[1:], servers, configErr)
	case "delete", "rm":
		runAdminUserDelete(args[1:], servers, configErr)
	default:
		printAdminUsersUsage(os.Stderr)
		os.Exit(2)
	}
}

func runAdminUserPassword(args []string, servers []Server, configErr error) {
	var target, userID, userName, outFile string
	var passwordStdin, generatePassword, allowStdoutSecret bool
	fs := flag.NewFlagSet("admin user password", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose admin token should be used")
	fs.StringVar(&userID, "user-id", "", "Gateway user id")
	fs.StringVar(&userName, "user", "", "Gateway username")
	fs.BoolVar(&passwordStdin, "password-stdin", false, "Read the new password from stdin")
	fs.BoolVar(&generatePassword, "generate-password", false, "Generate a random password and print it once")
	fs.StringVar(&outFile, "out-file", "", "Atomically write generated secrets to this 0600 file instead of printing to stdout")
	fs.BoolVar(&allowStdoutSecret, "allow-stdout-secret", false, "Allow printing secrets to non-TTY stdout without warning")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(userID) == "" && strings.TrimSpace(userName) == "" {
		fmt.Fprintln(os.Stderr, "Error: exactly one of --user-id or --user is required")
		os.Exit(2)
	}
	if strings.TrimSpace(userID) != "" && strings.TrimSpace(userName) != "" {
		fmt.Fprintln(os.Stderr, "Error: --user-id and --user are mutually exclusive")
		os.Exit(2)
	}
	if passwordStdin && generatePassword {
		fmt.Fprintln(os.Stderr, "Error: --password-stdin and --generate-password are mutually exclusive")
		os.Exit(2)
	}
	gateway, token := applyTarget(target, servers, configErr)
	password, generated, err := readInitialPassword(passwordStdin, generatePassword)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if err := GatewayAdminUserPassword(gateway, token, userID, userName, password); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if generated {
		if err := emitAdminSecrets(os.Stdout, os.Stderr, outFile, allowStdoutSecret, []string{"generated_password=" + password}, nil); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	}
	fmt.Println("password_updated=true")
}

func runAdminUserDisable(args []string, servers []Server, configErr error) {
	var target, userID string
	var disabled bool
	fs := flag.NewFlagSet("admin user disable", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose admin token should be used")
	fs.StringVar(&userID, "user-id", "", "Gateway user id")
	fs.BoolVar(&disabled, "disabled", true, "Whether the user should be disabled")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(userID) == "" {
		fmt.Fprintln(os.Stderr, "Error: --user-id is required")
		os.Exit(2)
	}
	gateway, token := applyTarget(target, servers, configErr)
	if err := GatewayAdminUserDisable(gateway, token, userID, disabled); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("user_id=%s disabled=%t\n", userID, disabled)
}

func runAdminUserDelete(args []string, servers []Server, configErr error) {
	var target, userID, userName string
	fs := flag.NewFlagSet("admin user delete", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose admin token should be used")
	fs.StringVar(&userID, "user-id", "", "Gateway user id")
	fs.StringVar(&userName, "user", "", "Gateway username")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(userID) == "" && strings.TrimSpace(userName) == "" {
		fmt.Fprintln(os.Stderr, "Error: exactly one of --user-id or --user is required")
		os.Exit(2)
	}
	if strings.TrimSpace(userID) != "" && strings.TrimSpace(userName) != "" {
		fmt.Fprintln(os.Stderr, "Error: --user-id and --user are mutually exclusive")
		os.Exit(2)
	}
	gateway, token := applyTarget(target, servers, configErr)
	res, err := GatewayAdminUserDelete(gateway, token, userID, userName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("user_id=%s deleted=%t\n", res.UserID, res.Deleted)
}

func runAdminUserList(args []string, servers []Server, configErr error) {
	var target string
	var jsonOut bool
	fs := flag.NewFlagSet("admin user list", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose admin token should be used")
	fs.BoolVar(&jsonOut, "json", false, "Emit structured JSON output")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	gateway, token := applyTarget(target, servers, configErr)
	users, err := GatewayAdminUsersList(gateway, token)
	if err != nil {
		os.Exit(writeCLIError(err))
	}
	if users == nil {
		users = []gatewayAdminUserSummary{}
	}
	if jsonOut {
		exitOnErr(writeJSONOutput(os.Stdout, map[string]any{"users": users}))
		return
	}
	for _, user := range users {
		hasPwd := "false"
		if user.HasPassword {
			hasPwd = "true"
		}
		fmt.Printf("user_id=%s name=%s disabled=%t has_password=%s is_admin=%t grants=%d created_at=%s\n",
			user.ID, user.Name, user.Disabled, hasPwd, user.IsAdmin, user.GrantCount, user.CreatedAt)
	}
}

func runAdminUserCreate(args []string, servers []Server, configErr error) {
	var target, user, label, expires, outFile string
	var passwordStdin, generatePassword, allowStdoutSecret bool
	var grantTargets stringListFlag
	fs := flag.NewFlagSet("admin user create", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose admin token should be used")
	fs.StringVar(&user, "user", "", "New Gateway username")
	fs.BoolVar(&passwordStdin, "password-stdin", false, "Read the new user's password from stdin")
	fs.BoolVar(&generatePassword, "generate-password", false, "Generate a random password and print it once")
	fs.Var(&grantTargets, "grant-target", "Configured target to grant; repeat for multiple exact targets")
	fs.StringVar(&label, "name", "doops user token", "API key label")
	fs.StringVar(&expires, "expires", "", "Optional API key TTL, e.g. 720h")
	fs.StringVar(&outFile, "out-file", "", "Atomically write generated password and API key to this 0600 file instead of printing to stdout")
	fs.BoolVar(&allowStdoutSecret, "allow-stdout-secret", false, "Allow printing secrets to non-TTY stdout without warning")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}

	if strings.TrimSpace(user) == "" {
		fmt.Fprintln(os.Stderr, "Error: --user is required")
		fs.SetOutput(os.Stderr)
		fs.Usage()
		os.Exit(2)
	}
	user = strings.TrimSpace(user)
	if passwordStdin && generatePassword {
		fmt.Fprintln(os.Stderr, "Error: --password-stdin and --generate-password are mutually exclusive")
		os.Exit(2)
	}

	gateway, adminToken := applyTarget(target, servers, configErr)
	password, generated, err := readInitialPassword(passwordStdin, generatePassword)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	users, err := GatewayAdminUsersList(gateway, adminToken)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	for _, existing := range users {
		if existing.Name == strings.TrimSpace(user) {
			fmt.Fprintf(os.Stderr, "Error: user_exists: Gateway user %q already exists (user_id=%s); refusing duplicate creation\n", user, existing.ID)
			os.Exit(1)
		}
	}

	created, err := GatewayAdminUserCreate(gateway, adminToken, gatewayAdminUserCreateRequest{
		Name:     user,
		Password: password,
		Admin:    false,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	var issued gatewayAdminTokenCreateResponse
	var issuedToken bool
	rollback := func(cause error) {
		if issuedToken && issued.TokenID != "" {
			if revokeErr := GatewayAdminTokenRevoke(gateway, adminToken, issued.TokenID); revokeErr != nil {
				fmt.Fprintf(os.Stderr, "Rollback warning: revoke API key %s failed: %v\n", issued.TokenID, revokeErr)
			}
		}
		if disableErr := GatewayAdminUserDisable(gateway, adminToken, created.ID, true); disableErr != nil {
			fmt.Fprintf(os.Stderr, "Rollback warning: disable user %s failed: %v\n", created.ID, disableErr)
		}
		fmt.Fprintf(os.Stderr, "Error: %v; new user %s was disabled because provisioning did not complete\n", cause, created.ID)
		os.Exit(1)
	}

	grants, err := GatewayAdminGrantsList(gateway, adminToken, created.ID)
	if err != nil {
		rollback(err)
	}
	for _, grant := range grants {
		if err := GatewayAdminGrantDelete(gateway, adminToken, grant.ID); err != nil {
			rollback(fmt.Errorf("remove bootstrap grant %d: %w", grant.ID, err))
		}
	}

	seenScopes := make(map[string]struct{}, len(grantTargets))
	for _, grantTarget := range grantTargets {
		server := findServer(servers, grantTarget)
		if server == nil || strings.TrimSpace(server.Gateway) == "" {
			rollback(fmt.Errorf("grant target %q not found in local Gateway config", grantTarget))
		}
		if gatewayAuthKey(server.Gateway) != gatewayAuthKey(gateway) {
			rollback(fmt.Errorf("grant target %q belongs to a different Gateway", grantTarget))
		}
		scope := strings.TrimSpace(server.Cluster) + "/" + strings.TrimSpace(server.Instance)
		if _, ok := seenScopes[scope]; ok {
			rollback(fmt.Errorf("grant target %q duplicates scope %s", grantTarget, scope))
		}
		seenScopes[scope] = struct{}{}
		if err := GatewayAdminGrantCreate(gateway, adminToken, gatewayAdminGrantRequest{
			UserID:   created.ID,
			Cluster:  server.Cluster,
			Instance: server.Instance,
		}); err != nil {
			rollback(fmt.Errorf("grant target %q: %w", grantTarget, err))
		}
	}

	issued, err = GatewayAdminTokenCreate(gateway, adminToken, gatewayAdminTokenCreateRequest{
		User:    user,
		Name:    label,
		Expires: expires,
	})
	if err != nil {
		rollback(err)
	}
	issuedToken = true

	if err := verifyCreatedGatewayUser(gateway, adminToken, created.ID, user, grantTargets, servers); err != nil {
		rollback(err)
	}

	fmt.Printf("user_id=%s\n", created.ID)
	fmt.Printf("username=%s\n", user)
	if len(grantTargets) == 0 {
		fmt.Println("grant=none warning=user has no target permissions")
	} else {
		fmt.Printf("grant_targets=%s\n", strings.Join(grantTargets, ","))
	}
	fmt.Printf("token_type=%s\n", issued.TokenType)
	fmt.Printf("token_id=%s\n", issued.TokenID)
	secretLines := make([]string, 0, 2)
	if generated {
		secretLines = append(secretLines, "generated_password="+password)
	}
	secretLines = append(secretLines, "token="+issued.Token)
	if err := emitAdminSecrets(os.Stdout, os.Stderr, outFile, allowStdoutSecret, secretLines, []string{
		"warning=store this API key now; Gateway only keeps its hash",
	}); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func readInitialPassword(fromStdin, generate bool) (string, bool, error) {
	if generate {
		raw := make([]byte, 24)
		if _, err := io.ReadFull(rand.Reader, raw); err != nil {
			return "", false, fmt.Errorf("generate password: %w", err)
		}
		return base64.RawURLEncoding.EncodeToString(raw), true, nil
	}
	if fromStdin {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 16*1024+1))
		if err != nil {
			return "", false, fmt.Errorf("read password from stdin: %w", err)
		}
		if len(raw) > 16*1024 {
			return "", false, fmt.Errorf("password input exceeds 16 KiB")
		}
		password := strings.TrimSpace(string(raw))
		if password == "" {
			return "", false, fmt.Errorf("password from stdin is empty")
		}
		return password, false, nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", false, fmt.Errorf("password is required; use --password-stdin or --generate-password")
	}
	fmt.Fprint(os.Stderr, "New user password: ")
	raw, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", false, fmt.Errorf("read password: %w", err)
	}
	password := strings.TrimSpace(string(raw))
	if password == "" {
		return "", false, fmt.Errorf("password is empty")
	}
	return password, false, nil
}

func verifyCreatedGatewayUser(gateway, adminToken, userID, userName string, grantTargets stringListFlag, servers []Server) error {
	users, err := GatewayAdminUsersList(gateway, adminToken)
	if err != nil {
		return fmt.Errorf("verify user: %w", err)
	}
	var found *gatewayAdminUserSummary
	for i := range users {
		if users[i].ID == userID {
			found = &users[i]
			break
		}
	}
	if found == nil {
		return fmt.Errorf("verify user: created user %s not found", userID)
	}
	if found.Name != strings.TrimSpace(userName) || found.Disabled || found.IsAdmin || !found.HasPassword {
		return fmt.Errorf("verify user: unexpected state for %s", userID)
	}

	grants, err := GatewayAdminGrantsList(gateway, adminToken, userID)
	if err != nil {
		return fmt.Errorf("verify grants: %w", err)
	}
	expected := make(map[string]struct{}, len(grantTargets))
	for _, grantTarget := range grantTargets {
		server := findServer(servers, grantTarget)
		if server == nil {
			return fmt.Errorf("verify grant target %q no longer exists in local config", grantTarget)
		}
		expected[strings.TrimSpace(server.Cluster)+"/"+strings.TrimSpace(server.Instance)] = struct{}{}
	}
	for _, grant := range grants {
		if grant.Cluster == "*" || grant.Instance == "*" {
			return fmt.Errorf("verify grants: wildcard grant %d remains", grant.ID)
		}
		scope := strings.TrimSpace(grant.Cluster) + "/" + strings.TrimSpace(grant.Instance)
		if _, ok := expected[scope]; !ok {
			return fmt.Errorf("verify grants: unexpected scope %s", scope)
		}
		delete(expected, scope)
	}
	if len(expected) != 0 {
		return fmt.Errorf("verify grants: missing expected target grant")
	}
	return nil
}

func runAdminGrants(args []string, servers []Server, configErr error) {
	if len(args) == 0 {
		printAdminGrantsUsage(os.Stderr)
		os.Exit(2)
	}
	if isHelpArg(args[0]) {
		printAdminGrantsUsage(os.Stdout)
		return
	}
	switch args[0] {
	case "list":
		runAdminGrantList(args[1:], servers, configErr)
	case "add":
		runAdminGrantAdd(args[1:], servers, configErr)
	case "delete", "rm":
		runAdminGrantDelete(args[1:], servers, configErr)
	default:
		printAdminGrantsUsage(os.Stderr)
		os.Exit(2)
	}
}

func runAdminGrantList(args []string, servers []Server, configErr error) {
	var target, userID string
	var jsonOut bool
	fs := flag.NewFlagSet("admin grant list", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose admin token should be used")
	fs.StringVar(&userID, "user-id", "", "Optional Gateway user id")
	fs.BoolVar(&jsonOut, "json", false, "Emit structured JSON output")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	gateway, token := applyTarget(target, servers, configErr)
	grants, err := GatewayAdminGrantsList(gateway, token, userID)
	if err != nil {
		os.Exit(writeCLIError(err))
	}
	if grants == nil {
		grants = []gatewayAdminGrant{}
	}
	if jsonOut {
		exitOnErr(writeJSONOutput(os.Stdout, map[string]any{"grants": grants}))
		return
	}
	for _, grant := range grants {
		fmt.Printf("grant_id=%d user_id=%s user=%s cluster=%s instance=%s created_at=%s\n",
			grant.ID, grant.UserID, grant.UserName, grant.Cluster, grant.Instance, grant.CreatedAt)
	}
}

func runAdminGrantAdd(args []string, servers []Server, configErr error) {
	var target, scopeTarget, userID, user string
	fs := flag.NewFlagSet("admin grant add", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose admin token should be used")
	fs.StringVar(&scopeTarget, "scope-target", "", "Configured target whose exact cluster/instance should be granted")
	fs.StringVar(&userID, "user-id", "", "Gateway user id")
	fs.StringVar(&user, "user", "", "Gateway username")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	if strings.TrimSpace(userID) == "" && strings.TrimSpace(user) == "" {
		fmt.Fprintln(os.Stderr, "Error: exactly one of --user-id or --user is required")
		os.Exit(2)
	}
	if strings.TrimSpace(userID) != "" && strings.TrimSpace(user) != "" {
		fmt.Fprintln(os.Stderr, "Error: --user-id and --user are mutually exclusive")
		os.Exit(2)
	}
	gateway, token := applyTarget(target, servers, configErr)
	scope := findServer(servers, scopeTarget)
	if scope == nil {
		fmt.Fprintf(os.Stderr, "Error: scope target %q not found\n", scopeTarget)
		os.Exit(1)
	}
	if gatewayAuthKey(scope.Gateway) != gatewayAuthKey(gateway) {
		fmt.Fprintln(os.Stderr, "Error: --scope-target belongs to a different Gateway")
		os.Exit(1)
	}
	err := GatewayAdminGrantCreate(gateway, token, gatewayAdminGrantRequest{
		UserID: userID, User: user, Cluster: scope.Cluster, Instance: scope.Instance,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("grant_created=true user=%s user_id=%s cluster=%s instance=%s\n",
		user, userID, scope.Cluster, scope.Instance)
}

func runAdminGrantDelete(args []string, servers []Server, configErr error) {
	var target string
	var id int64
	fs := flag.NewFlagSet("admin grant delete", flag.ContinueOnError)
	fs.StringVar(&target, "target", "", "Configured gateway target whose admin token should be used")
	fs.Int64Var(&id, "id", 0, "Grant id")
	if helpShown, err := parseFlagSetWithHelp(fs, args, os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		return
	}
	gateway, token := applyTarget(target, servers, configErr)
	if err := GatewayAdminGrantDelete(gateway, token, id); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("grant_id=%d deleted=true\n", id)
}

func printAdminUsersUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: doops admin user list --target <gateway-target>")
	fmt.Fprintln(w, "       doops admin user create --target <gateway-target> --user <username> (--password-stdin|--generate-password) [--grant-target <target>] [--name label] [--expires 720h] [--out-file <path>] [--allow-stdout-secret]")
	fmt.Fprintln(w, "       doops admin user password --target <gateway-target> (--user-id <id>|--user <username>) (--password-stdin|--generate-password) [--out-file <path>] [--allow-stdout-secret]")
	fmt.Fprintln(w, "       doops admin user disable --target <gateway-target> --user-id <id> [--disabled=true|false]")
	fmt.Fprintln(w, "       doops admin user delete --target <gateway-target> (--user-id <id>|--user <username>)")
}

func printAdminGrantsUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: doops admin grant list --target <gateway-target> [--user-id <user-id>]")
	fmt.Fprintln(w, "       doops admin grant add --target <gateway-target> --scope-target <target> (--user-id <id>|--user <username>)")
	fmt.Fprintln(w, "       doops admin grant delete --target <gateway-target> --id <grant-id>")
}
