package agentserver

import (
	"errors"
	"sort"
	"strings"

	"github.com/user/doops/protocol/protocol"
)

var (
	ErrInlineCredentialMaterial      = errors.New("inline credential material is forbidden")
	credentialInlineMaterialPatterns = protocol.InlineCredentialMaterialPatterns
)

type CredentialPlanReference struct {
	Name  string               `json:"name"`
	Scope CredentialGrantScope `json:"scope"`
}

type CredentialGrantScope struct {
	Cluster         string                 `json:"cluster"`
	Instance        string                 `json:"instance"`
	Namespace       string                 `json:"namespace"`
	Use             CredentialUse          `json:"use"`
	Workload        CredentialPlanWorkload `json:"workload"`
	DatabaseAssetID string                 `json:"database_asset_id,omitempty"`
	EnvironmentID   string                 `json:"environment_id,omitempty"`
	DatabaseEngine  string                 `json:"database_engine,omitempty"`
	DatabaseName    string                 `json:"database_name,omitempty"`
	ImageRepository string                 `json:"image_repository,omitempty"`
	ImageDigest     string                 `json:"image_digest,omitempty"`
	HelmRelease     string                 `json:"helm_release,omitempty"`
	HelmChart       string                 `json:"helm_chart,omitempty"`
	RequiredKeys    []string               `json:"required_keys,omitempty"`
}

type CredentialPlanWorkload struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func NormalizeCredentialGrantScope(scope CredentialGrantScope) CredentialGrantScope {
	scope.Cluster = strings.TrimSpace(scope.Cluster)
	scope.Instance = strings.TrimSpace(scope.Instance)
	scope.Namespace = strings.TrimSpace(scope.Namespace)
	scope.Workload.Kind = strings.ToLower(strings.TrimSpace(scope.Workload.Kind))
	scope.Workload.Name = strings.TrimSpace(scope.Workload.Name)
	scope.DatabaseAssetID = strings.TrimSpace(scope.DatabaseAssetID)
	scope.EnvironmentID = strings.TrimSpace(scope.EnvironmentID)
	scope.DatabaseEngine = strings.ToLower(strings.TrimSpace(scope.DatabaseEngine))
	scope.DatabaseName = strings.TrimSpace(scope.DatabaseName)
	scope.ImageRepository = strings.Trim(strings.TrimSpace(scope.ImageRepository), "/")
	scope.ImageDigest = strings.TrimSpace(scope.ImageDigest)
	scope.HelmRelease = strings.TrimSpace(scope.HelmRelease)
	scope.HelmChart = strings.TrimSpace(scope.HelmChart)
	scope.RequiredKeys = NormalizedCredentialKeys(scope.RequiredKeys)
	if scope.Use == CredentialUseDatabase {
		// Database assets carry optional metadata labels; Gateway only
		// grants target-scoped use of the opaque credential and its staging namespace.
		scope.Workload = CredentialPlanWorkload{}
		scope.DatabaseAssetID = ""
		scope.EnvironmentID = ""
		scope.DatabaseEngine = ""
		scope.DatabaseName = ""
		scope.RequiredKeys = nil
	}
	return scope
}

func ValidateCredentialGrantScope(scope CredentialGrantScope) error {
	scope = NormalizeCredentialGrantScope(scope)
	if scope.Cluster == "" || scope.Instance == "" || !ValidKubernetesCredentialName(scope.Namespace) {
		return errors.New("credential_scope_invalid")
	}
	if scope.Use != "" && !ValidCredentialUse(scope.Use) {
		return errors.New("credential_scope_invalid")
	}
	if scope.Workload.Kind != "" || scope.Workload.Name != "" {
		switch scope.Workload.Kind {
		case "deployment", "statefulset", "daemonset":
		default:
			return errors.New("credential_scope_invalid")
		}
		if !ValidKubernetesCredentialName(scope.Workload.Name) {
			return errors.New("credential_scope_invalid")
		}
	}
	if scope.ImageRepository != "" || scope.ImageDigest != "" {
		if scope.ImageRepository == "" || !ValidCredentialSHA256Digest(scope.ImageDigest) {
			return errors.New("credential_scope_invalid")
		}
	}
	for _, key := range scope.RequiredKeys {
		if !ValidCredentialMetadataToken(key, 253) {
			return errors.New("credential_scope_invalid")
		}
	}
	return nil
}

func NormalizedCredentialKeys(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func CredentialScopeEqual(left, right CredentialGrantScope) bool {
	left = NormalizeCredentialGrantScope(left)
	right = NormalizeCredentialGrantScope(right)
	return left.Cluster == right.Cluster && left.Instance == right.Instance
}

func ValidCredentialSHA256Digest(value string) bool {
	const prefix = "sha256:"
	value = strings.TrimSpace(value)
	return strings.HasPrefix(value, prefix) && ValidLowerHex(strings.TrimPrefix(value, prefix), 64)
}

func validDatabaseName(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') || char == '_' || char == '-' || char == '.' {
			continue
		}
		return false
	}
	return true
}

func validDatabaseCredentialKeys(engine string, keys []string) bool {
	hasExactKeys := func(want map[string]struct{}) bool {
		if len(keys) != len(want) {
			return false
		}
		for _, key := range keys {
			if _, ok := want[key]; !ok {
				return false
			}
		}
		return true
	}
	uriOnly := map[string]struct{}{"connection_uri": {}}
	springMySQL := map[string]struct{}{
		"SPRING_DATASOURCE_URL":      {},
		"SPRING_DATASOURCE_USERNAME": {},
		"SPRING_DATASOURCE_PASSWORD": {},
	}
	switch engine {
	case "", "mysql":
		return hasExactKeys(uriOnly) || hasExactKeys(springMySQL)
	case "postgres", "mongodb", "oracle", "mssql":
		return hasExactKeys(uriOnly)
	default:
		return false
	}
}

func CredentialScalarContainsInlineMaterial(value string) bool {
	return protocol.CredentialScalarContainsInlineMaterial(value)
}

func normalizeCredentialKey(key string) string {
	return protocol.NormalizeCredentialKey(key)
}

func CredentialSecretLikeKey(key string) bool {
	return protocol.CredentialSecretLikeKey(key)
}
