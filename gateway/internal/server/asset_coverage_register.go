package server

import (
	"fmt"
)

// A register establishes membership. A documentary reference is never a verified topology edge.
type coverageEntry struct {
	Kind    string         `json:"kind"`
	AssetID string         `json:"asset_id"`
	Name    string         `json:"name"`
	Source  coverageTarget `json:"source"`
}
type coverageRegister struct {
	Document string          `json:"document_ref"`
	Entries  []coverageEntry `json:"entries"`
	Revision int64           `json:"revision"`
}
type coverageMembership struct {
	Name      string         `json:"registered_name"`
	ClusterID string         `json:"cluster_id"`
	Document  string         `json:"document_ref"`
	Source    coverageTarget `json:"source"`
}
type coverageKey struct{ kind, id string }

func (a coverageAccess) clusterVisible(id string) bool {
	for _, cluster := range a.clusters {
		if cluster == id {
			return true
		}
	}
	return false
}

// Merge the entire in-service inventory and all signed-off registers by (kind,id).
// Current readers may have only part of the inventory. A restricted or retired
// asset must never reappear as a new, register-only asset via a second source.

func projectCoverage(assets []coverageAsset, scope string) []coverageAsset {
	members := map[string]bool{}
	selected := []coverageAsset{}
	for _, a := range assets {
		for _, m := range a.Memberships {
			if m.ClusterID == scope {
				a.Memberships = []coverageMembership{m}
				if a.RegisterOnly {
					a.Name = m.Name
				}
				selected = append(selected, a)
				if a.Kind == "machines" {
					members[a.AssetID] = true
				}
				break
			}
		}
	}
	for i, a := range selected {
		edges := []coverageEvidence{}
		for _, e := range a.Evidence {
			if e.ClusterAsset == scope || e.PeerMachine != "" && members[e.PeerMachine] {
				edges = append(edges, e)
			}
		}
		selected[i].Evidence = edges
	}
	return selected
}

func coverageRegisterReceipt(scope string, reg coverageRegister) string {
	return fmt.Sprintf("cluster_id=%s register_revision=%d entries=%d", scope, reg.Revision+1, len(reg.Entries))
}
