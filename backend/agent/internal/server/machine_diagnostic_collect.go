package server

import (
	"context"

	"encoding/json"
	"errors"

	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	"github.com/user/doops/agent/api"
)

const diagnosticReadTool = "doops_machine_diagnostic_sample"
const diagnosticFreshness = 5 * time.Minute

var diagFingerprint = regexp.MustCompile(`^[0-9a-f]{64}$`)

type diagnosticTarget struct {
	AssetID  string `json:"asset_id"`
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
}

func (t diagnosticTarget) valid() bool {
	return safeMachineID(t.AssetID) && safeMachineID(t.Cluster) && safeMachineID(t.Instance)
}

// Only the Agent operator selects the read-only evidence root. The RPC has no path or command argument.
func agentDiagnosticSample(raw json.RawMessage) (*diagnosticSample, error) {
	var t diagnosticTarget
	if decodeStrictCredentialPayload(raw, &t) != nil || !t.valid() {
		return nil, errors.New("invalid_diagnostic_target")
	}
	now := time.Now().UnixMilli()
	v, err := readDiagnosticSample(os.Getenv("DOOPS_AGENT_MACHINE_DIAGNOSTICS_ROOT"), t.AssetID, t.Cluster, t.Instance, now-diagnosticFreshness.Milliseconds(), now, 0)
	if err != nil || v == nil {
		return nil, errors.New("fresh_host_sample_unavailable")
	}
	return v, nil
}

type diagnosticRequest struct {
	diagnosticTarget
	Action      string  `json:"action"`
	Fingerprint *string `json:"host_sha256,omitempty"`
}

func (h *GatewayHub) collectMachineDiagnostic(r *http.Request, store machineDiagnosticStore, auth TokenAuth) (any, error) {
	var req diagnosticRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4097))
	if err != nil || len(raw) > 4096 || r.URL.RawQuery != "" || decodeStrictCredentialPayload(raw, &req) != nil || !req.valid() {
		return nil, monitorErr(400, "invalid_diagnostic_request")
	}
	switch req.Action {
	case "bind":
		if req.Fingerprint == nil || !diagFingerprint.MatchString(*req.Fingerprint) {
			return nil, monitorErr(400, "invalid_host_fingerprint")
		}
	case "refresh":
		if req.Fingerprint != nil {
			return nil, monitorErr(400, "invalid_diagnostic_request")
		}
	default:
		return nil, monitorErr(400, "invalid_diagnostic_request")
	}
	if h.targetStore == nil {
		return nil, monitorErr(501, "machine_diagnostic_backend_unsupported")
	}
	audit, err := h.targetStore.StartAudit(AuditEvent{Cluster: req.Cluster, Instance: req.Instance, Session: "machine-diagnostic", Action: GatewayAction("machine:diagnostic:" + req.Action), CommandSummary: req.AssetID}.withAuth(auth))
	if err != nil {
		return nil, err
	}
	result, err := h.pullMachineDiagnostic(r.Context(), store, auth, req, audit)
	if err != nil {
		failure := inventoryFailure{503, "machine_diagnostics_unavailable"}
		errors.As(err, &failure)
		if finishErr := h.targetStore.FinishAudit(audit, AuditFinish{Status: "error", Error: failure.code}); finishErr != nil {
			return nil, finishErr
		}
	}
	return result, err
}

type diagnosticBinding struct {
	fp       string
	revision int64
}

func (h *GatewayHub) pullMachineDiagnostic(ctx context.Context, store machineDiagnosticStore, auth TokenAuth, req diagnosticRequest, audit int64) (any, error) {
	agent := h.getAgent(req.Cluster, req.Instance)
	state, err := store.CheckDiagnosticTarget(ctx, auth, req, agent)
	if err != nil {
		return nil, err
	}
	lease, err := agent.acquireActionLease(ctx, ActionWrite, "machine-diagnostic:"+req.AssetID, h.opts.MaxQueuedPerTarget, h.opts.TargetQueueTimeout)
	if err != nil {
		return nil, monitorErr(409, "diagnostic_busy")
	}
	defer lease.Release()
	args, err := json.Marshal(req.diagnosticTarget)
	if err != nil {
		return nil, err
	}
	var sample diagnosticSample
	err = agent.relayToolCall(ctx, api.ToolCallParams{Name: diagnosticReadTool, Arguments: args}, min(h.opts.OperationTimeout, 15*time.Second), func(msg gatewayWSMessage) error {
		if _, ok := msg.Parsed["id"]; !ok {
			return nil
		}
		var reply struct {
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(msg.Raw, &reply) != nil || decodeStrictCredentialPayload(reply.Result, &sample) != nil {
			return monitorErr(503, "fresh_host_sample_unavailable")
		}
		return nil
	})
	if err != nil {
		return nil, monitorErr(503, "fresh_host_sample_unavailable")
	}
	fp := state.fp
	if req.Action == "bind" {
		fp = *req.Fingerprint
	}
	if !sample.valid(req.AssetID, req.Cluster, req.Instance, fp) {
		return nil, monitorErr(409, "host_verification_failed")
	}
	if h.getAgent(req.Cluster, req.Instance) != agent {
		return nil, monitorErr(409, "diagnostic_target_changed")
	}
	return store.PersistDiagnosticSample(ctx, auth, req, agent, state, fp, sample, audit)
}
