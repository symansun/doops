package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const maxCredentialPayloadBytes = 1 << 20

type credentialResource struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Scope  string            `json:"scope"`
	Type   string            `json:"type"`
	State  string            `json:"state"`
	Grants []credentialGrant `json:"grants,omitempty"`
}

type credentialVersion struct {
	ID            string `json:"id"`
	CredentialID  string `json:"credential_id"`
	PayloadDigest string `json:"payload_digest"`
	State         string `json:"state"`
	CreatedAt     string `json:"created_at,omitempty"`
}

type credentialGrant struct {
	ID           string               `json:"id"`
	CredentialID string               `json:"credential_id"`
	Scope        credentialGrantScope `json:"scope"`
	State        string               `json:"state"`
}

type credentialGrantScope struct {
	Cluster         string                  `json:"cluster"`
	Instance        string                  `json:"instance"`
	Namespace       string                  `json:"namespace"`
	Use             string                  `json:"use"`
	Workload        credentialGrantWorkload `json:"workload"`
	DatabaseAssetID string                  `json:"database_asset_id,omitempty"`
	EnvironmentID   string                  `json:"environment_id,omitempty"`
	DatabaseEngine  string                  `json:"database_engine,omitempty"`
	DatabaseName    string                  `json:"database_name,omitempty"`
	ImageRepository string                  `json:"image_repository,omitempty"`
	ImageDigest     string                  `json:"image_digest,omitempty"`
	HelmRelease     string                  `json:"helm_release,omitempty"`
	HelmChart       string                  `json:"helm_chart,omitempty"`
	RequiredKeys    []string                `json:"required_keys,omitempty"`
}

type credentialGrantWorkload struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type credentialBundle struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Scope string `json:"scope"`
	State string `json:"state"`
}

type credentialVerificationEvidence struct {
	Status          string `json:"status"`
	ResourceVersion string `json:"resourceVersion"`
	Digest          string `json:"digest"`
	ErrorCategory   string `json:"errorCategory"`
}

type credentialVerifyResponse struct {
	Status   string                           `json:"status"`
	Evidence []credentialVerificationEvidence `json:"evidence"`
}

func runCredentialCommand(args []string, sessionName string, servers []Server, configErr error, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := fmt.Fprint(stdout, `Usage:
  doops credential create        创建凭据元数据
  doops credential configure     一次完成受管凭据写入、目标绑定、验证和激活
  doops credential list          查询当前 target 可见或当前用户管理的凭据（支持 --json）
  doops credential grants        查询指定凭据的 target 绑定列表（支持 --json）
  doops credential versions      查询指定凭据的版本元数据列表（支持 --json，绝不输出 payload）
  doops credential preflight     检查项目开发所需 credentialRef 是否可用
  doops credential put           从 stdin 写入新的凭据版本
  doops credential grant         将凭据绑定到一个 target
  doops credential grant-revoke  解除一个 target 上的凭据绑定
  doops credential verify        在 target 上验证 staged 版本
  doops credential promote       激活已验证的凭据版本
  doops credential revoke        吊销凭据资源
  doops credential bundle-create 从 stdin 创建凭据 bundle
  doops credential bundle-get    按名称查询凭据 bundle

Use "doops credential <subcommand> -h" for command flags.
`)
		return err
	}
	var err error
	switch args[0] {
	case "create":
		err = runCredentialCreate(args[1:], servers, configErr, stdout)
	case "configure":
		err = runCredentialConfigure(args[1:], sessionName, servers, configErr, stdin, stdout)
	case "list":
		err = runCredentialList(args[1:], servers, configErr, stdout)
	case "grants":
		err = runCredentialGrantsList(args[1:], servers, configErr, stdout)
	case "versions":
		err = runCredentialVersionsList(args[1:], servers, configErr, stdout)
	case "preflight":
		err = runCredentialPreflight(args[1:], sessionName, servers, configErr, stdout)
	case "put":
		err = runCredentialPut(args[1:], servers, configErr, stdin, stdout)
	case "grant":
		err = runCredentialGrant(args[1:], servers, configErr, stdout)
	case "grant-revoke":
		err = runCredentialGrantRevoke(args[1:], servers, configErr, stdout)
	case "verify":
		err = runCredentialVerify(args[1:], sessionName, servers, configErr, stdout)
	case "promote":
		err = runCredentialPromote(args[1:], servers, configErr, stdout)
	case "revoke":
		err = runCredentialRevoke(args[1:], servers, configErr, stdout)
	case "bundle-create":
		err = runCredentialBundleCreate(args[1:], servers, configErr, stdin, stdout)
	case "bundle-get":
		err = runCredentialBundleGet(args[1:], servers, configErr, stdout)
	default:
		return fmt.Errorf("unsupported credential subcommand %q", args[0])
	}
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

// retiredCredentialVerifyFlags were scope fields that verify used to require. The
// Gateway now verifies each binding with the scope stored when it was granted, so
// these are dropped with a note instead of failing the call.
var retiredCredentialVerifyFlags = []string{
	"namespace", "use", "workload-kind", "workload-name", "database-asset-id", "environment-id",
	"database-engine", "database-name", "image-repository", "image-digest", "helm-release",
	"helm-chart", "required-keys",
}

func runCredentialVerify(args []string, sessionName string, servers []Server, configErr error, stdout io.Writer) error {
	args = dropRetiredCredentialVerifyFlags(args, stdout)
	var target, subSession, id, versionID string
	flags := credentialFlagSet("credential verify", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&subSession, "session", "", "Session ID (can also be set before subcommand)")
	flags.StringVar(&id, "id", "", "Credential ID")
	flags.StringVar(&versionID, "version-id", "", "Staged credential version ID; every binding on the target is verified with its stored scope")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if strings.TrimSpace(subSession) != "" && strings.TrimSpace(sessionName) == "" {
		sessionName = strings.TrimSpace(subSession)
	}
	if flags.NArg() != 0 || strings.TrimSpace(target) == "" || strings.TrimSpace(id) == "" || strings.TrimSpace(versionID) == "" {
		return &exitCodeError{code: 2, err: fmt.Errorf("--target, --id and --version-id are required")}
	}
	gateway, token, cluster, instance, err := resolveCredentialListTarget(target, servers, configErr)
	if err != nil {
		return err
	}
	sessionName = resolveSession(sessionName)
	if strings.ContainsAny(cluster+instance, "*?") {
		return fmt.Errorf("--target must resolve an exact cluster/instance")
	}
	endpoint, err := credentialEndpoint(id, "verify")
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"version_id": strings.TrimSpace(versionID),
		"session_id": strings.TrimSpace(sessionName),
		"scope": credentialGrantScope{
			Cluster:  strings.TrimSpace(cluster),
			Instance: strings.TrimSpace(instance),
		},
	})
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodPost, gateway, token, endpoint, nil, body)
	if err != nil {
		return err
	}
	var response credentialVerifyResponse
	if err := json.Unmarshal(raw, &response); err != nil {
		return fmt.Errorf("decode credential verify response: %w", err)
	}
	if strings.TrimSpace(response.Status) == "" {
		return fmt.Errorf("credential verify response omitted status")
	}
	if _, err := fmt.Fprintf(stdout, "credential_id=%s version_id=%s status=%s evidence=%d\n",
		strings.TrimSpace(id), strings.TrimSpace(versionID), response.Status, len(response.Evidence)); err != nil {
		return err
	}
	for _, evidence := range response.Evidence {
		if _, err := fmt.Fprintf(stdout,
			"  status=%s resource_version=%s digest=%s error_category=%s\n",
			evidence.Status, evidence.ResourceVersion, evidence.Digest, evidence.ErrorCategory); err != nil {
			return err
		}
	}
	return nil
}

func runCredentialGrantRevoke(args []string, servers []Server, configErr error, stdout io.Writer) error {
	var target, id, grantID, reason string
	var forceOffline bool
	flags := credentialFlagSet("credential grant-revoke", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&id, "id", "", "Credential ID")
	flags.StringVar(&grantID, "grant-id", "", "Credential grant ID")
	flags.BoolVar(&forceOffline, "force-offline", false, "Platform admin only: finalize revocation for an offline/decommissioned target without remote Secret cleanup")
	flags.StringVar(&reason, "reason", "", "Required audit reason when --force-offline is set")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 || strings.TrimSpace(id) == "" || strings.TrimSpace(grantID) == "" {
		return fmt.Errorf("--id and --grant-id are required")
	}
	reason = strings.TrimSpace(reason)
	if forceOffline && reason == "" {
		return fmt.Errorf("--reason is required when --force-offline is set")
	}
	if !forceOffline && reason != "" {
		return fmt.Errorf("--reason requires --force-offline")
	}
	gateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return err
	}
	endpoint, err := credentialEndpoint(id, "grants")
	if err != nil {
		return err
	}
	payload := map[string]any{"grant_id": strings.TrimSpace(grantID)}
	if forceOffline {
		payload["force_offline"] = true
		payload["reason"] = reason
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := gatewayCredentialRequest(http.MethodDelete, gateway, token, endpoint, nil, body); err != nil {
		return err
	}
	if forceOffline {
		_, err = fmt.Fprintf(stdout, "credential_id=%s credential_binding_id=%s revoked=true force_offline=true\n",
			strings.TrimSpace(id), strings.TrimSpace(grantID))
		return err
	}
	_, err = fmt.Fprintf(stdout, "credential_id=%s credential_binding_id=%s revoked=true\n",
		strings.TrimSpace(id), strings.TrimSpace(grantID))
	return err
}

func runCredentialBundleCreate(args []string, servers []Server, configErr error, stdin io.Reader, stdout io.Writer) error {
	var target string
	flags := credentialFlagSet("credential bundle-create", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("credential bundle-create accepts no positional arguments")
	}
	body, err := readCredentialPayload(stdin)
	if err != nil {
		return err
	}
	gateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodPost, gateway, token, "/v1/credential-bundles", nil, body)
	if err != nil {
		return err
	}
	var bundle credentialBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return fmt.Errorf("decode credential bundle response: %w", err)
	}
	if strings.TrimSpace(bundle.ID) == "" {
		return fmt.Errorf("credential bundle response omitted id")
	}
	_, err = fmt.Fprintf(stdout, "credential_bundle_id=%s name=%s scope=%s state=%s\n",
		bundle.ID, bundle.Name, bundle.Scope, bundle.State)
	return err
}

func runCredentialBundleGet(args []string, servers []Server, configErr error, stdout io.Writer) error {
	var target, name string
	flags := credentialFlagSet("credential bundle-get", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&name, "name", "", "Credential bundle name")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 || strings.TrimSpace(name) == "" {
		return fmt.Errorf("--name is required")
	}
	gateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodGet, gateway, token, "/v1/credential-bundles",
		url.Values{"name": []string{strings.TrimSpace(name)}}, nil)
	if err != nil {
		return err
	}
	var bundle credentialBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return fmt.Errorf("decode credential bundle response: %w", err)
	}
	if strings.TrimSpace(bundle.ID) == "" {
		return fmt.Errorf("credential bundle response omitted id")
	}
	_, err = fmt.Fprintf(stdout, "credential_bundle_id=%s name=%s scope=%s state=%s\n",
		bundle.ID, bundle.Name, bundle.Scope, bundle.State)
	return err
}

func runCredentialCreate(args []string, servers []Server, configErr error, stdout io.Writer) error {
	var target, name, scope, credentialType string
	flags := credentialFlagSet("credential create", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&name, "name", "", "Credential name")
	flags.StringVar(&scope, "scope", "", "Credential scope: personal or platform")
	flags.StringVar(&credentialType, "type", "", "Credential type")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 || strings.TrimSpace(name) == "" || strings.TrimSpace(scope) == "" || strings.TrimSpace(credentialType) == "" {
		return fmt.Errorf("--name, --scope and --type are required")
	}
	var err error
	gateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{
		"name":  strings.TrimSpace(name),
		"scope": strings.TrimSpace(scope),
		"type":  strings.TrimSpace(credentialType),
	})
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodPost, gateway, token, "/v1/credentials", nil, body)
	if err != nil {
		return err
	}
	var credential credentialResource
	if err := json.Unmarshal(raw, &credential); err != nil {
		return fmt.Errorf("decode credential create response: %w", err)
	}
	if strings.TrimSpace(credential.ID) == "" {
		return fmt.Errorf("credential create response omitted id")
	}
	_, err = fmt.Fprintf(stdout, "credential_id=%s\n", credential.ID)
	return err
}

func runCredentialList(args []string, servers []Server, configErr error, stdout io.Writer) error {
	var target, view string
	var jsonOut bool
	flags := credentialFlagSet("credential list", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&view, "view", "target", "Credential view: target or managed")
	flags.BoolVar(&jsonOut, "json", false, "Emit structured JSON output")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("credential list accepts no positional arguments")}
	}
	view = strings.TrimSpace(view)
	if view != "target" && view != "managed" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--view must be target or managed")}
	}
	credentials, err := listCredentialResources(target, view, servers, configErr)
	if err != nil {
		return err
	}
	if credentials == nil {
		credentials = []credentialResource{}
	}
	if jsonOut {
		return writeJSONOutput(stdout, map[string]any{
			"view":        view,
			"credentials": credentials,
		})
	}
	for _, credential := range credentials {
		bindingSummary := fmt.Sprintf("%d", len(credential.Grants))
		if view == "managed" {
			bindingSummary = "not_loaded"
		}
		if _, err := fmt.Fprintf(stdout, "credential_id=%s name=%s scope=%s type=%s state=%s bindings=%s\n",
			credential.ID, credential.Name, credential.Scope, credential.Type, credential.State, bindingSummary); err != nil {
			return err
		}
		for _, grant := range credential.Grants {
			extra := ""
			if grant.Scope.Use == "helmPull" {
				extra = fmt.Sprintf(" helm_release=%s helm_chart=%s", grant.Scope.HelmRelease, grant.Scope.HelmChart)
			}
			if _, err := fmt.Fprintf(stdout,
				"  binding_id=%s cluster=%s instance=%s namespace=%s use=%s workload=%s/%s database_asset_id=%s environment_id=%s database_engine=%s database_name=%s%s\n",
				grant.ID, grant.Scope.Cluster, grant.Scope.Instance, grant.Scope.Namespace,
				grant.Scope.Use, grant.Scope.Workload.Kind, grant.Scope.Workload.Name,
				grant.Scope.DatabaseAssetID, grant.Scope.EnvironmentID, grant.Scope.DatabaseEngine, grant.Scope.DatabaseName, extra,
			); err != nil {
				return err
			}
		}
	}
	return nil
}

func listCredentialResources(
	target string,
	view string,
	servers []Server,
	configErr error,
) ([]credentialResource, error) {
	gateway, token, routeCluster, routeInstance, err := resolveCredentialListTarget(
		target, servers, configErr,
	)
	if err != nil {
		return nil, err
	}
	query := url.Values{"view": []string{view}}
	if view == "target" {
		if routeCluster == "" || routeInstance == "" {
			return nil, fmt.Errorf("target credential view requires --target")
		}
		query.Set("cluster", routeCluster)
		query.Set("instance", routeInstance)
	}
	raw, err := gatewayCredentialRequest(http.MethodGet, gateway, token, "/v1/credentials", query, nil)
	if err != nil {
		return nil, err
	}
	var response struct {
		Credentials []credentialResource `json:"credentials"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, fmt.Errorf("decode credential list response: %w", err)
	}
	return response.Credentials, nil
}

func runCredentialGrantsList(args []string, servers []Server, configErr error, stdout io.Writer) error {
	var target, id string
	var jsonOut bool
	flags := credentialFlagSet("credential grants", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&id, "id", "", "Credential ID")
	flags.BoolVar(&jsonOut, "json", false, "Emit structured JSON output")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 || strings.TrimSpace(target) == "" || strings.TrimSpace(id) == "" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--target and --id are required")}
	}
	gateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return err
	}
	endpoint, err := credentialEndpoint(id, "grants")
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodGet, gateway, token, endpoint, nil, nil)
	if err != nil {
		return err
	}
	var resp struct {
		Grants []credentialGrant `json:"grants"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode credential grants response: %w", err)
	}
	if resp.Grants == nil {
		resp.Grants = []credentialGrant{}
	}
	if jsonOut {
		return writeJSONOutput(stdout, map[string]any{
			"credential_id": strings.TrimSpace(id),
			"grants":        resp.Grants,
		})
	}
	if len(resp.Grants) == 0 {
		_, err := fmt.Fprintln(stdout, "No grants found.")
		return err
	}
	for _, grant := range resp.Grants {
		if _, err := fmt.Fprintf(stdout,
			"grant_id=%s credential_id=%s state=%s target=%s/%s namespace=%s use=%s\n",
			grant.ID, grant.CredentialID, grant.State,
			grant.Scope.Cluster, grant.Scope.Instance, grant.Scope.Namespace, grant.Scope.Use,
		); err != nil {
			return err
		}
	}
	return nil
}

func runCredentialVersionsList(args []string, servers []Server, configErr error, stdout io.Writer) error {
	var target, id string
	var jsonOut bool
	flags := credentialFlagSet("credential versions", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&id, "id", "", "Credential ID")
	flags.BoolVar(&jsonOut, "json", false, "Emit structured JSON output")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 || strings.TrimSpace(target) == "" || strings.TrimSpace(id) == "" {
		return &exitCodeError{code: exitCodeInvalidArgs, err: fmt.Errorf("--target and --id are required")}
	}
	gateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return err
	}
	endpoint, err := credentialEndpoint(id, "versions")
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodGet, gateway, token, endpoint, nil, nil)
	if err != nil {
		return err
	}
	var resp struct {
		Versions []credentialVersion `json:"versions"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("decode credential versions response: %w", err)
	}
	if resp.Versions == nil {
		resp.Versions = []credentialVersion{}
	}
	if jsonOut {
		return writeJSONOutput(stdout, map[string]any{
			"credential_id": strings.TrimSpace(id),
			"versions":      resp.Versions,
		})
	}
	if len(resp.Versions) == 0 {
		_, err := fmt.Fprintln(stdout, "No versions found.")
		return err
	}
	for _, v := range resp.Versions {
		if _, err := fmt.Fprintf(stdout,
			"version_id=%s credential_id=%s state=%s digest=%s\n",
			v.ID, v.CredentialID, v.State, v.PayloadDigest,
		); err != nil {
			return err
		}
	}
	return nil
}

func runCredentialPut(args []string, servers []Server, configErr error, stdin io.Reader, stdout io.Writer) error {
	var target, id string
	flags := credentialFlagSet("credential put", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&id, "id", "", "Credential ID")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 || strings.TrimSpace(id) == "" {
		return fmt.Errorf("--id is required")
	}
	payload, err := readCredentialPayload(stdin)
	if err != nil {
		return err
	}
	gateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return err
	}
	endpoint, err := credentialEndpoint(id, "payload")
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodPut, gateway, token, endpoint, nil, payload)
	if err != nil {
		return err
	}
	var version credentialVersion
	if err := json.Unmarshal(raw, &version); err != nil {
		return fmt.Errorf("decode credential put response: %w", err)
	}
	if strings.TrimSpace(version.ID) == "" || strings.TrimSpace(version.CredentialID) == "" {
		return fmt.Errorf("credential put response omitted version metadata")
	}
	_, err = fmt.Fprintf(stdout, "credential_id=%s version_id=%s state=%s payload_digest=%s\n",
		version.CredentialID, version.ID, version.State, version.PayloadDigest)
	return err
}

func runCredentialGrant(args []string, servers []Server, configErr error, stdout io.Writer) error {
	var target, id string
	var cluster, instance, namespace, use, workloadKind, workloadName string
	var databaseAssetID, environmentID, databaseEngine, databaseName string
	var imageRepository, imageDigest, helmRelease, helmChart, requiredKeys string
	flags := credentialFlagSet("credential grant", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&id, "id", "", "Credential ID")
	flags.StringVar(&namespace, "namespace", "default", "Secret materialization namespace (default: default)")
	flags.StringVar(&use, "use", "", "Optional credential use; inferred from credential type when omitted")
	flags.StringVar(&workloadKind, "workload-kind", "", "Optional workload metadata for imagePull materialization")
	flags.StringVar(&workloadName, "workload-name", "", "Optional workload metadata for imagePull materialization")
	flags.StringVar(&databaseAssetID, "database-asset-id", "", "Authorized database asset ID")
	flags.StringVar(&environmentID, "environment-id", "", "Authorized database environment ID")
	flags.StringVar(&databaseEngine, "database-engine", "", "Authorized database engine: mysql, postgres, or mongodb")
	flags.StringVar(&databaseName, "database-name", "", "Authorized database name")
	flags.StringVar(&imageRepository, "image-repository", "", "Optional image verification repository")
	flags.StringVar(&imageDigest, "image-digest", "", "Optional image verification digest")
	flags.StringVar(&helmRelease, "helm-release", "", "Optional Helm execution metadata")
	flags.StringVar(&helmChart, "helm-chart", "", "Optional Helm execution metadata")
	flags.StringVar(&requiredKeys, "required-keys", "", "Optional Secret keys")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 || strings.TrimSpace(target) == "" || strings.TrimSpace(id) == "" {
		return fmt.Errorf("--target and --id are required")
	}
	keyList, err := parseOptionalCredentialList(requiredKeys, "--required-keys")
	if err != nil {
		return err
	}
	gateway, token, cluster, instance, err := resolveCredentialListTarget(target, servers, configErr)
	if err != nil {
		return err
	}
	if strings.ContainsAny(cluster+instance, "*?") {
		return fmt.Errorf("--target must resolve an exact cluster/instance")
	}
	endpoint, err := credentialEndpoint(id, "grants")
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"scope": credentialGrantScope{
			Cluster:   strings.TrimSpace(cluster),
			Instance:  strings.TrimSpace(instance),
			Namespace: strings.TrimSpace(namespace),
			Use:       strings.TrimSpace(use),
			Workload: credentialGrantWorkload{
				Kind: strings.TrimSpace(workloadKind),
				Name: strings.TrimSpace(workloadName),
			},
			DatabaseAssetID: strings.TrimSpace(databaseAssetID),
			EnvironmentID:   strings.TrimSpace(environmentID),
			DatabaseEngine:  strings.TrimSpace(databaseEngine),
			DatabaseName:    strings.TrimSpace(databaseName),
			ImageRepository: strings.TrimSpace(imageRepository),
			ImageDigest:     strings.TrimSpace(imageDigest),
			HelmRelease:     strings.TrimSpace(helmRelease),
			HelmChart:       strings.TrimSpace(helmChart),
			RequiredKeys:    keyList,
		},
	})
	if err != nil {
		return err
	}
	raw, err := gatewayCredentialRequest(http.MethodPost, gateway, token, endpoint, nil, body)
	if err != nil {
		return err
	}
	var grant credentialGrant
	if err := json.Unmarshal(raw, &grant); err != nil {
		return fmt.Errorf("decode credential grant response: %w", err)
	}
	if strings.TrimSpace(grant.ID) == "" {
		return fmt.Errorf("credential grant response omitted id")
	}
	_, err = fmt.Fprintf(stdout, "credential_binding_id=%s credential_id=%s target=%s/%s\n",
		grant.ID, grant.CredentialID, grant.Scope.Cluster, grant.Scope.Instance)
	return err
}

func runCredentialPromote(args []string, servers []Server, configErr error, stdout io.Writer) error {
	var target, id, versionID string
	flags := credentialFlagSet("credential promote", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&id, "id", "", "Credential ID")
	flags.StringVar(&versionID, "version-id", "", "Credential version ID")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 || strings.TrimSpace(id) == "" || strings.TrimSpace(versionID) == "" {
		return fmt.Errorf("--id and --version-id are required")
	}
	gateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return err
	}
	endpoint, err := credentialEndpoint(id, "promote")
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"version_id": strings.TrimSpace(versionID)})
	if err != nil {
		return err
	}
	if _, err := gatewayCredentialRequest(http.MethodPost, gateway, token, endpoint, nil, body); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "credential_id=%s version_id=%s promoted=true\n", strings.TrimSpace(id), strings.TrimSpace(versionID))
	return err
}

func runCredentialRevoke(args []string, servers []Server, configErr error, stdout io.Writer) error {
	var target, id, reason string
	var forceOffline bool
	flags := credentialFlagSet("credential revoke", stdout)
	flags.StringVar(&target, "target", "", "Configured gateway target")
	flags.StringVar(&id, "id", "", "Credential ID")
	flags.BoolVar(&forceOffline, "force-offline", false, "Platform admin only: finalize revocation for offline/decommissioned targets without remote Secret cleanup")
	flags.StringVar(&reason, "reason", "", "Required audit reason when --force-offline is set")
	if helpShown, err := parseFlagSetWithHelp(flags, args, stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if flags.NArg() != 0 || strings.TrimSpace(id) == "" {
		return fmt.Errorf("--id is required")
	}
	reason = strings.TrimSpace(reason)
	if forceOffline && reason == "" {
		return fmt.Errorf("--reason is required when --force-offline is set")
	}
	if !forceOffline && reason != "" {
		return fmt.Errorf("--reason requires --force-offline")
	}
	gateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return err
	}
	endpoint, err := credentialEndpoint(id, "revoke")
	if err != nil {
		return err
	}
	var body []byte
	if forceOffline {
		body, err = json.Marshal(map[string]any{"force_offline": true, "reason": reason})
		if err != nil {
			return err
		}
	}
	raw, err := gatewayCredentialRequest(http.MethodPost, gateway, token, endpoint, nil, body)
	if err != nil {
		return err
	}
	if forceOffline {
		var resp struct {
			AbandonedTargets []string `json:"abandoned_targets"`
		}
		_ = json.Unmarshal(raw, &resp)
		targets := "none"
		if len(resp.AbandonedTargets) > 0 {
			targets = strings.Join(resp.AbandonedTargets, ",")
		}
		_, err = fmt.Fprintf(stdout, "credential_id=%s revoked=true force_offline=true abandoned_targets=%s\n",
			strings.TrimSpace(id), targets)
		return err
	}
	_, err = fmt.Fprintf(stdout, "credential_id=%s revoked=true\n", strings.TrimSpace(id))
	return err
}

func credentialFlagSet(name string, stdout io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stdout)
	return flags
}

func resolveCredentialGateway(target string, servers []Server, configErr error) (string, string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", "", fmt.Errorf("--target is required")
	}
	if configErr != nil {
		return "", "", configErr
	}
	server := findServer(servers, target)
	if server == nil {
		return "", "", errTargetNotFound(servers, target)
	}
	token, err := ResolveToken(*server)
	if err != nil {
		return "", "", err
	}
	return server.Gateway, token, nil
}

func resolveCredentialListTarget(
	target string,
	servers []Server,
	configErr error,
) (string, string, string, string, error) {
	target = strings.TrimSpace(target)
	resolvedGateway, token, err := resolveCredentialGateway(target, servers, configErr)
	if err != nil {
		return "", "", "", "", err
	}
	server := findServer(servers, target)
	if server == nil {
		return "", "", "", "", errTargetNotFound(servers, target)
	}
	cluster := strings.TrimSpace(server.Cluster)
	instance := strings.TrimSpace(server.Instance)
	if cluster == "" || instance == "" {
		return "", "", "", "", fmt.Errorf("target %q has no gateway cluster/instance route", target)
	}
	return resolvedGateway, token, cluster, instance, nil
}

func readCredentialPayload(stdin io.Reader) ([]byte, error) {
	payload, err := io.ReadAll(io.LimitReader(stdin, maxCredentialPayloadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read credential payload from stdin: %w", err)
	}
	if len(payload) > maxCredentialPayloadBytes {
		return nil, fmt.Errorf("credential payload exceeds %d bytes", maxCredentialPayloadBytes)
	}
	if !json.Valid(payload) {
		return nil, fmt.Errorf("credential payload from stdin must be valid JSON")
	}
	return payload, nil
}

func parseOptionalCredentialList(raw, flagName string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("%s must be a comma-separated non-empty list", flagName)
		}
		values = append(values, part)
	}
	return values, nil
}

func credentialEndpoint(id, operation string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" || strings.Contains(id, "/") {
		return "", fmt.Errorf("invalid credential id")
	}
	return "/v1/credentials/" + id + "/" + operation, nil
}

func gatewayCredentialRequest(method, gateway, token, endpoint string, query url.Values, body []byte) ([]byte, error) {
	requestURL, err := gatewayURLWithPath(gateway, endpoint, query)
	if err != nil {
		return nil, err
	}
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	request, err := http.NewRequest(method, requestURL, bodyReader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if token = strings.TrimSpace(token); token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := (&http.Client{Timeout: 11 * time.Minute}).Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxCredentialPayloadBytes+1))
	if err != nil {
		return nil, err
	}
	if len(responseBody) > maxCredentialPayloadBytes {
		return nil, fmt.Errorf("credential gateway response exceeds %d bytes", maxCredentialPayloadBytes)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, decodeGatewayHTTPError("credential gateway "+endpoint, response, responseBody)
	}
	return responseBody, nil
}

func dropRetiredCredentialVerifyFlags(args []string, stdout io.Writer) []string {
	kept := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		arg := args[index]
		name := strings.TrimLeft(strings.SplitN(arg, "=", 2)[0], "-")
		if !strings.HasPrefix(arg, "-") || !slices.Contains(retiredCredentialVerifyFlags, name) {
			kept = append(kept, arg)
			continue
		}
		fmt.Fprintf(stdout, "note: --%s ignored; verify uses the scope stored on each binding\n", name)
		if !strings.Contains(arg, "=") && index+1 < len(args) && !strings.HasPrefix(args[index+1], "-") {
			index++
		}
	}
	return kept
}
