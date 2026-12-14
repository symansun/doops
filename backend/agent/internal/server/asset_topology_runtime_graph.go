package server

import (
	"sort"
	"strings"
)

// Join each snapshot to a currently managed namespace and its exact authorized source.
// Aggregate after filtering so a second observer cannot reveal a revoked source's evidence.

func (s runtimeScope) proof(record, at string) topologyEvidence {
	return topologyEvidence{Record: record, Cluster: s.Cluster, Instance: s.Instance, Namespace: s.Namespace, VerifiedAt: at, Status: s.Status}
}
func (s runtimeScope) objectID(o runtimeObject) string {
	kind := "workload"
	if o.Kind == "Pod" {
		kind = "pod"
	}
	return topologyID(kind, s.AssetID, s.Namespace, o.UID)
}
func (s *runtimeScope) addObjects(g *topologyBuilder, objects map[string]runtimeObject) {
	for _, o := range objects {
		id := s.objectID(o)
		kind := "workload"
		if o.Kind == "Pod" {
			kind = "pod"
		} else {
			s.Workloads = append(s.Workloads, runtimeObject{UID: o.UID, Kind: o.Kind, Name: o.Name})
		}
		g.nodes[id] = topologyNode{id, kind, o.Kind + "/" + o.Name, o.UID, s.Namespace}
		if o.Kind == "Pod" && o.Node != "" {
			node := g.node("node", o.Node, o.Node, "", s.Cluster, s.Instance, o.Node)
			g.edge(id, node, "scheduled_on", "deployment", s.proof("pod_node_name", s.At))
		}
		fields := strings.Split(o.Owner, "/")
		if len(fields) != 5 {
			continue
		}
		parent, found := objects[fields[4]]
		if !found || parent.Name != fields[3] || parent.Kind != fields[2] {
			continue
		}
		if controllerPair(fields[0]+"/"+fields[1], parent.Kind, o.Kind) {
			g.edge(s.objectID(parent), id, "controls", "deployment", s.proof("controller_uid", s.At))
		}
	}
	sort.Slice(s.Workloads, func(i, j int) bool {
		a, b := s.Workloads[i], s.Workloads[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.UID < b.UID
	})
}
func controllerPair(version, parent, child string) bool {
	switch version {
	case "apps/v1":
		return (parent == "Deployment" && child == "ReplicaSet") || ((parent == "StatefulSet" || parent == "DaemonSet" || parent == "ReplicaSet") && child == "Pod")
	case "batch/v1":
		return (parent == "CronJob" && child == "Job") || (parent == "Job" && child == "Pod")
	}
	return false
}
