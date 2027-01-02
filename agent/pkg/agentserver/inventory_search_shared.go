package agentserver

import (
	"errors"
	"strings"
	"unicode/utf8"
)

const (
	GatewayInventorySearchMethod = "gateway/inventory/search"
	inventorySearchMaxQueryRunes = 256
)

var InventorySearchAllKinds = []string{
	"credential",
	"machine",
	"website",
	"system",
	"cluster",
	"repository",
	"database",
	"image",
}

type InventorySearchRequest struct {
	Query             string   `json:"query"`
	Kinds             []string `json:"kinds,omitempty"`
	Cluster           string   `json:"cluster,omitempty"`
	Instance          string   `json:"instance,omitempty"`
	Limit             int      `json:"limit,omitempty"`
	ActiveOnly        bool     `json:"active_only,omitempty"`
	HasSSHCredential  bool     `json:"has_ssh_credential,omitempty"`
	SSHReachable      bool     `json:"ssh_reachable,omitempty"`
	IncludeRelated    bool     `json:"include_related,omitempty"`
	MatchMode         string   `json:"match_mode,omitempty"`
	IncludeRevoked    bool     `json:"include_revoked,omitempty"`
	UnboundedInternal bool     `json:"-" yaml:"-"`
}

type InventorySearchScopeSummary struct {
	IsAdmin                bool `json:"is_admin"`
	AuthorizedTargetsCount int  `json:"authorized_targets_count,omitempty"`
}

type InventorySearchItem struct {
	Kind        string         `json:"kind"`
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Target      string         `json:"target,omitempty"`
	State       string         `json:"state,omitempty"`
	Attributes  map[string]any `json:"attributes,omitempty"`
	Score       int            `json:"-" yaml:"-"`
}

type InventorySearchResponse struct {
	Query            string                      `json:"query"`
	MatchMode        string                      `json:"match_mode,omitempty"`
	ResolutionStatus string                      `json:"resolution_status,omitempty"`
	AmbiguityHint    string                      `json:"ambiguity_hint,omitempty"`
	Scope            InventorySearchScopeSummary `json:"scope"`
	Total            int                         `json:"total"`
	Returned         int                         `json:"returned"`
	Truncated        bool                        `json:"truncated"`
	Partial          bool                        `json:"partial,omitempty"`
	CountsByKind     map[string]int              `json:"counts_by_kind"`
	SourceStatuses   map[string]string           `json:"source_statuses,omitempty"`
	SourceErrors     map[string]string           `json:"source_errors,omitempty"`
	Items            []InventorySearchItem       `json:"items"`
}

type GatewayReverseInventorySearchParams struct {
	SearchToken string `json:"search_token"`
	InventorySearchRequest
}

func NormalizeSearchTerms(query string) ([]string, error) {
	trimmed := strings.TrimSpace(query)
	if utf8.RuneCountInString(trimmed) > inventorySearchMaxQueryRunes {
		return nil, errors.New("inventory_search_query_too_long")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return nil, errors.New("inventory_search_query_invalid")
		}
	}
	if trimmed == "" {
		return nil, nil
	}
	fields := strings.Fields(strings.ToLower(trimmed))
	return fields, nil
}
