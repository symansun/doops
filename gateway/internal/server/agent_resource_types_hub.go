package server

import (
	"errors"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/url"
	"strings"
)

var (
	errResourceSyncDisconnected = errors.New("target_manifest_agent_offline")
	errResourceSyncUnsupported  = errors.New("target_manifest_agent_unsupported")
	errResourceSyncMigration    = errors.New("target_manifest_migration_required")
)

type targetManifestStatus struct {
	Manifest        agentserver.TargetManifest `json:"manifest"`
	LastObservedAt  string                     `json:"last_observed_at,omitempty"`
	AppliedRevision uint64                     `json:"applied_revision"`
	Online          bool                       `json:"online"`
	Supported       bool                       `json:"supported"`
}

func validDeclaredResourceName(kind, name string) bool {
	if !agentserver.ValidManifestDisplayName(name) {
		return false
	}
	switch kind {
	case "credential":
		return true // Creation accepts human-readable names; storage limits vary by engine.
	case "site", "database", "image", "repository":
		return catalogText(name, false)
	case "namespace":
		return agentserver.InventoryNamespacePattern.MatchString(name)
	default:
		return len(name) <= 256 // Machine, business system and cluster inventory names.
	}
}

// Escape UTF-8 bytes outside the existing ref alphabet, including '%' itself.
// The dot-only names must survive path normalization as single segments too.
var credentialSegmentEscapes = strings.NewReplacer("+", "%20", "%3A", ":", "~", "%7E")

func credentialManifestNameSegment(name string) string {
	if name == "." || name == ".." {
		return strings.Repeat("%2E", len(name))
	}
	return credentialSegmentEscapes.Replace(url.QueryEscape(name))
}

// validManifestRef calls this for every path segment. Decode once and check
// the canonical spelling so a literal percent sequence cannot alias another name.
func validResourceMetadataToken(segment string) bool {
	name, err := url.PathUnescape(segment)
	return err == nil && agentserver.ValidManifestDisplayName(name) && credentialManifestNameSegment(name) == segment
}
