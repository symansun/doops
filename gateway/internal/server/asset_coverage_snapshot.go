package server

type coverageTarget struct {
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
}
type coverageEvidence struct {
	Type         string         `json:"type"`
	Reference    string         `json:"reference"`
	Source       coverageTarget `json:"source"`
	ClusterAsset string         `json:"cluster_asset,omitempty"`
	PeerMachine  string         `json:"peer_machine,omitempty"`
	Verified     bool           `json:"verified"`
	VerifiedAt   string         `json:"verified_at,omitempty"`
	Revision     int64          `json:"revision,omitempty"`
}
type coverageAsset struct {
	Memberships  []coverageMembership `json:"memberships,omitempty"`
	RegisterOnly bool                 `json:"register_only,omitempty"`
	Kind         string               `json:"kind"`
	AssetID      string               `json:"asset_id"`
	Name         string               `json:"name"`
	Target       coverageTarget       `json:"target"`
	Evidence     []coverageEvidence   `json:"evidence"`
}
type coverageHost struct {
	MachineID string `json:"machine_id"`
	HostID    string `json:"host_id"`
	Revision  int64  `json:"revision"`
}

// Machine and business identities live in separate inventories. Snapshot both ends
// of each host edge so either asset can be reconciled without exposing a hidden peer.

type coverageAccess struct {
	admin             bool
	known             map[coverageKey]bool
	assignments       map[coverageKey]map[coverageTarget]bool
	grants            map[coverageTarget]bool
	machines, systems map[string]bool
	clusters          map[coverageTarget]string
}

func (a coverageAccess) allows(t coverageTarget) bool {
	return a.admin || (t.Cluster != "" && t.Instance != "" && (a.grants[t] || a.grants[coverageTarget{t.Cluster, "*"}] || a.grants[coverageTarget{"*", t.Instance}] || a.grants[coverageTarget{"*", "*"}]))
}
func (a coverageAccess) visible(row coverageAsset) (coverageAsset, bool) {
	if a.admin {
		return row, true
	}
	key := coverageKey{row.Kind, row.AssetID}
	visibleMemberships := []coverageMembership{}
	assigned := false
	for _, m := range row.Memberships {
		if m.ClusterID == "" || !a.clusterVisible(m.ClusterID) {
			continue
		}
		if row.RegisterOnly && !a.assignments[key][m.Source] {
			continue
		}
		if m.Source != (coverageTarget{}) {
			if a.clusters[m.Source] != m.ClusterID || !a.allows(m.Source) {
				continue
			}
			if a.assignments[key][m.Source] {
				assigned = true
				if row.RegisterOnly {
					row.Name = m.Name
				}
			}
		}
		visibleMemberships = append(visibleMemberships, m)
	}
	row.Memberships = visibleMemberships
	if row.RegisterOnly {
		return row, assigned && (!a.known[key] || row.Kind == "machines" && a.machines[row.AssetID] || row.Kind == "systems" && a.systems[row.AssetID])
	}
	if row.Kind == "machines" && (!a.machines[row.AssetID] || !a.allows(row.Target)) {
		return coverageAsset{}, false
	}
	if row.Kind == "systems" && !a.systems[row.AssetID] {
		return coverageAsset{}, false
	}
	evidence := []coverageEvidence{}
	for _, e := range row.Evidence {
		if a.allows(e.Source) && (e.PeerMachine == "" || a.machines[e.PeerMachine]) && (e.ClusterAsset == "" || a.clusters[e.Source] == e.ClusterAsset) {
			evidence = append(evidence, e)
		}
	}
	row.Evidence = evidence
	return row, row.Kind == "machines" || len(evidence) > 0 || assigned
}

// The machine API shares revision with this action but never depends on the coverage migration.
