package server

import (
	"context"

	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
	"time"
)

// Only fixed metadata fields cross the Agent tunnel. Every list has a completion marker.
const runtimeFields = `jsonpath={"runtime-begin\n"}{range .items[*]}{.metadata.namespace}{"\t"}{.metadata.name}{"\t"}{.metadata.uid}{"\t"}{range .metadata.ownerReferences[?(@.controller==true)]}{.apiVersion}{"/"}{.kind}{"/"}{.name}{"/"}{.uid}{end}{"\t"}`
const runtimeEnd = `{"\n"}{end}{"runtime-end\n"}`

var runtimeKinds = []struct{ kind, resource string }{{"Deployment", "deployments"}, {"ReplicaSet", "replicasets"}, {"StatefulSet", "statefulsets"}, {"DaemonSet", "daemonsets"}, {"CronJob", "cronjobs"}, {"Job", "jobs"}, {"Pod", "pods"}}

type runtimeObject struct {
	UID   string `json:"uid"`
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Owner string `json:"owner,omitempty"`
	Node  string `json:"node,omitempty"`
}
type runtimeKey struct {
	AssetID   string `json:"cluster_id"`
	Cluster   string `json:"cluster"`
	Instance  string `json:"instance"`
	Namespace string `json:"namespace"`
}
type runtimeRequest struct {
	runtimeKey
	Action      string `json:"action"`
	Application string `json:"application,omitempty"`
	Workload    string `json:"workload_uid,omitempty"`
	Revision    string `json:"revision,omitempty"`
}
type runtimeBinding struct {
	Application string `json:"application"`
	UID         string `json:"uid"`
	At          string `json:"at"`
}
type runtimeScope struct {
	runtimeKey
	Status       string           `json:"status"`
	Revision     string           `json:"revision"`
	At           string           `json:"observed_at"`
	Applications []string         `json:"applications"`
	Workloads    []runtimeObject  `json:"workloads"`
	Bindings     []runtimeBinding `json:"bindings"`
}

type runtimeStamp struct {
	UID, Verified, SourceVerified, Revision string
	Generation                              uint64
	Status                                  string
}

func parseRuntime(output, kind, namespace string, seen map[string]runtimeObject) error {
	bad := inventoryFailure{502, "invalid_runtime_projection"}
	if len(output) > 1024*1024 {
		return bad
	}
	text, ok := strings.CutSuffix(output, "\nKubernetes operation complete.")
	if !ok {
		return bad
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for len(lines) > 0 && strings.HasPrefix(lines[0], "Warning: ") {
		lines = lines[1:]
	}
	if len(lines) < 2 || lines[0] != "runtime-begin" || lines[len(lines)-1] != "runtime-end" {
		return bad
	}
	for _, line := range lines[1 : len(lines)-1] {
		f := strings.Split(line, "\t")
		if len(f) != 5 || f[0] != namespace || len(f[1]) > 253 || !inventoryNodeName.MatchString(f[1]) || !agentserver.SafeMachineID(f[2]) {
			return bad
		}
		if f[4] != "" && (kind != "Pod" || len(f[4]) > 253 || !inventoryNodeName.MatchString(f[4])) {
			return bad
		}
		obj := runtimeObject{UID: f[2], Kind: kind, Name: f[1], Owner: f[3], Node: f[4]}
		if old, exists := seen[obj.UID]; exists && old != obj {
			return bad
		}
		seen[obj.UID] = obj
		if len(seen) > 4096 {
			return inventoryFailure{413, "runtime_scope_too_large"}
		}
	}
	return nil
}
func (h *GatewayHub) collectRuntime(ctx context.Context, store assetTopologyStore, auth TokenAuth, k runtimeKey, start runtimeStamp, session string) (map[string]runtimeObject, error) {
	agent := h.getAgent(k.Cluster, k.Instance)
	if agent == nil || start.Status != "online" || agent.Generation != start.Generation {
		return nil, inventoryFailure{503, "runtime_source_offline"}
	}
	ctx, cancel := context.WithTimeout(contextWithInternalAuditAuth(ctx, auth), 45*time.Second)
	defer cancel()
	objects := map[string]runtimeObject{}
	for _, kind := range runtimeKinds {
		stamp, err := store.CurrentRuntimeStamp(ctx, auth, k)
		if err != nil {
			return nil, err
		}
		if stamp != start {
			return nil, inventoryFailure{409, "runtime_scope_changed"}
		}
		projection := runtimeFields
		if kind.kind == "Pod" {
			projection += `{.spec.nodeName}`
		}
		projection += runtimeEnd
		data, err := h.RunInternalToolCall(ctx, k.Cluster, k.Instance, "doops_k8s", map[string]any{"operation": "get", "session_id": session, "kind": kind.resource, "namespace": k.Namespace, "output": projection})
		if err != nil {
			if strings.Contains(data, "(Forbidden)") || strings.Contains(data, "(Unauthorized)") {
				return nil, inventoryFailure{403, "runtime_kubernetes_denied"}
			}
			if ctx.Err() != nil {
				return nil, inventoryFailure{504, "runtime_read_timeout"}
			}
			return nil, inventoryFailure{502, "runtime_agent_read_failed"}
		}
		if err = parseRuntime(data, kind.kind, k.Namespace, objects); err != nil {
			return nil, err
		}
	}
	return objects, nil
}
func (h *GatewayHub) handleRuntimeTopology(w http.ResponseWriter, r *http.Request, store assetTopologyStore, auth TokenAuth) {
	var req runtimeRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || r.URL.RawQuery != "" || !inventoryKeyPattern.MatchString(req.AssetID) || !inventoryKeyPattern.MatchString(req.Cluster) || !inventoryKeyPattern.MatchString(req.Instance) || !agentserver.InventoryNamespacePattern.MatchString(req.Namespace) || !agentserver.InventoryMetadata(req.AssetID+" "+req.Cluster+" "+req.Instance) || !req.validAction() {
		inventoryHTTPError(w, inventoryFailure{400, "invalid_runtime_request"})
		return
	}
	if h.targetStore == nil {
		inventoryHTTPError(w, inventoryFailure{501, "asset_topology_backend_unsupported"})
		return
	}
	session := "runtime-" + agentserver.RandomHex(12)
	auditID, err := h.targetStore.StartAudit(AuditEvent{Cluster: req.Cluster, Instance: req.Instance, Action: GatewayAction("asset_topology:" + req.Action), Session: session, CommandSummary: req.AssetID + "/" + req.Namespace + " " + req.Application + " " + req.Workload}.withAuth(auth))
	if err == nil {
		err = h.applyRuntime(r.Context(), store, auth, req, session, auditID)
		if err != nil {
			code := "runtime_store_unavailable"
			var failure inventoryFailure
			if errors.As(err, &failure) {
				code = failure.code
			}
			if finishErr := h.targetStore.FinishAudit(auditID, AuditFinish{Status: "error", Error: code}); finishErr != nil {
				err = finishErr
			}
		}
	}
	if err != nil {
		var failure inventoryFailure
		if !errors.As(err, &failure) {
			failure = inventoryFailure{503, "runtime_store_unavailable"}
		}
		inventoryHTTPError(w, failure)
		return
	}
	agentserver.WriteJSONHTTP(w, map[string]string{"action": req.Action, "status": "success"})
}
func (r runtimeRequest) validAction() bool {
	switch r.Action {
	case "collect":
		return r.Application == "" && r.Workload == "" && r.Revision == ""
	case "bind", "unbind":
		return agentserver.SafeMachineID(r.Application) && agentserver.SafeMachineID(r.Workload) && agentserver.SafeMachineID(r.Revision)
	}
	return false
}
func (h *GatewayHub) applyRuntime(ctx context.Context, store assetTopologyStore, auth TokenAuth, r runtimeRequest, session string, auditID int64) error {
	start, err := store.CurrentRuntimeStamp(ctx, auth, r.runtimeKey)
	if err != nil {
		return err
	}
	var objects map[string]runtimeObject
	if r.Action == "collect" {
		objects, err = h.collectRuntime(ctx, store, auth, r.runtimeKey, start, session)
		if err != nil {
			return err
		}
	}
	return store.CommitRuntimeAction(ctx, auth, r, start, objects, session, auditID)
}

// Reserve the writer, then recheck identity, grants, managed namespace, Agent generation and previous snapshot.
