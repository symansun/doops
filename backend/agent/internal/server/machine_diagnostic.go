package server

import (
	"context"

	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"

	"strconv"
)

const diagSlots int64 = 8 * 24 * 60

type diagnosticApp struct {
	SystemID    string `json:"system_id"`
	Namespace   string `json:"namespace"`
	Application string `json:"application"`
}
type diagnosticProcess struct {
	PID        int            `json:"pid"`
	Start      *int64         `json:"start_ticks"`
	RSS        *int64         `json:"rss_bytes"`
	Name       string         `json:"name"`
	Deployment *diagnosticApp `json:"deployment,omitempty"`
}
type diagnosticResources struct {
	CPUTotal    *int64 `json:"cpu_total_ticks,omitempty"`
	CPUIdle     *int64 `json:"cpu_idle_ticks,omitempty"`
	MemoryTotal *int64 `json:"memory_total_bytes,omitempty"`
	MemoryUsed  *int64 `json:"memory_used_bytes,omitempty"`
}

func validDiagnosticPair(total, part *int64) bool {
	return (total == nil && part == nil) || (total != nil && part != nil && *total > 0 && *part >= 0 && *part <= *total)
}

type diagnosticSample struct {
	diagnosticResources
	AssetID     string              `json:"asset_id"`
	Cluster     string              `json:"cluster"`
	Instance    string              `json:"instance"`
	Fingerprint string              `json:"host_sha256,omitempty"`
	Source      string              `json:"source"`
	At          int64               `json:"at_ms"`
	OS          string              `json:"os"`
	Version     string              `json:"version"`
	Kernel      string              `json:"kernel"`
	BootID      string              `json:"boot_id"`
	BootAt      int64               `json:"boot_at"`
	OOM         *int64              `json:"oom_kills"`
	Exited      int                 `json:"exited"`
	Processes   []diagnosticProcess `json:"processes"`
}

var diagBootID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)
var diagVersion = regexp.MustCompile(`^[a-zA-Z0-9._:+~-]{1,128}$`)
var diagComm = regexp.MustCompile(`^(?:[\pL\pN_. +:/@-]{1,31}|\[redacted\])$`)

func (v *diagnosticSample) valid(id, cluster, instance, fp string) bool {
	if !validDiagnosticPair(v.CPUTotal, v.CPUIdle) || !validDiagnosticPair(v.MemoryTotal, v.MemoryUsed) || v.AssetID != id || v.Cluster != cluster || v.Instance != instance || v.Fingerprint != fp || v.Source != "host-procfs" || v.At <= 0 || v.BootAt < 1 || v.BootAt > v.At/1000 || !diagBootID.MatchString(v.BootID) || !diagVersion.MatchString(v.OS) || (v.Version != "" && !diagVersion.MatchString(v.Version)) || !diagVersion.MatchString(v.Kernel) || v.Exited < 0 || (v.OOM != nil && *v.OOM < 0) || len(v.Processes) > 32768 {
		return false
	}
	seen := make(map[int]bool, len(v.Processes))
	for _, p := range v.Processes {
		if p.PID <= 0 || seen[p.PID] || p.Start == nil || *p.Start < 0 || p.RSS == nil || *p.RSS < 0 || !diagComm.MatchString(p.Name) || !inventoryMetadata(p.Name) {
			return false
		}
		seen[p.PID] = true
	}
	return seen[1]
}

func readDiagnosticSample(rootPath, id, cluster, instance string, from, to, exact int64) (*diagnosticSample, error) {
	if rootPath == "" {
		return nil, monitorErr(503, "diagnostic_source_unconfigured")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.OpenRoot(filepath.Join(cluster, instance, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	read := func(slot int64) (*diagnosticSample, error) {
		name := strconv.FormatInt(slot, 10) + ".json"
		info, err := dir.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() > 4<<20 {
			return nil, monitorErr(503, "invalid_host_sample")
		}
		f, err := dir.Open(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() > 8<<20 {
			return nil, monitorErr(503, "invalid_host_sample")
		}
		var v diagnosticSample
		dec := json.NewDecoder(io.LimitReader(f, 8<<20+1))
		dec.DisallowUnknownFields()
		if dec.Decode(&v) != nil || dec.Decode(new(any)) != io.EOF || !diagFingerprint.MatchString(v.Fingerprint) || !v.valid(id, cluster, instance, v.Fingerprint) || v.At/60000%diagSlots != slot {
			return nil, monitorErr(503, "invalid_host_sample")
		}
		if v.At < from || v.At > to || (exact != 0 && v.At != exact) {
			return nil, nil
		}
		return &v, nil
	}
	if exact != 0 {
		return read(exact / 60000 % diagSlots)
	}
	handle, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	entries, err := handle.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	slots := make(map[int64]bool, len(entries))
	for _, file := range entries {
		name := file.Name()
		if filepath.Ext(name) != ".json" {
			continue
		}
		n, err := strconv.ParseInt(name[:len(name)-5], 10, 64)
		if err == nil && n >= 0 && n < diagSlots {
			slots[n] = true
		}
	}
	for minute := to / 60000; minute >= from/60000; minute-- {
		slot := minute % diagSlots
		if slots[slot] {
			v, err := read(slot)
			if err != nil || v != nil {
				return v, err
			}
		}
	}
	return nil, nil
}

type diagnosticMetric struct {
	Metric string   `json:"metric"`
	Device string   `json:"device"`
	Unit   string   `json:"unit"`
	At     int64    `json:"at_ms"`
	Value  *float64 `json:"value"`
	Status string   `json:"status"`
}

type diagnosticApplication struct {
	diagnosticApp
	Name      string             `json:"system_name"`
	Verified  string             `json:"verified_at"`
	Databases []string           `json:"databases"`
	Series    []diagnosticMetric `json:"series"`
}

// diagnosticVerifiedAtArg binds the sample instant in whole epoch seconds.
func diagnosticVerifiedAtArg(at int64) int64 {
	return at / 1000
}

type machineDiagnosticStore interface {
	ReadMachineDiagnostic(ctx context.Context, auth TokenAuth, query url.Values) (any, error)
	CheckDiagnosticTarget(ctx context.Context, auth TokenAuth, req diagnosticRequest, agent *GatewayAgent) (diagnosticBinding, error)
	PersistDiagnosticSample(ctx context.Context, auth TokenAuth, req diagnosticRequest, agent *GatewayAgent, priorState diagnosticBinding, fp string, sample diagnosticSample, auditID int64) (any, error)
}

func resolveMachineDiagnosticStore(h *GatewayHub) machineDiagnosticStore {
	rt := hubRuntimeStore(h)
	if ds, ok := rt.(machineDiagnosticStore); ok {
		return ds
	}

	return nil
}

func (h *GatewayHub) HandleMachineDiagnostics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, err := h.authenticateUser(r)
	if err != nil {
		h.writeUserAuthError(w, r, err)
		return
	}
	store := resolveMachineDiagnosticStore(h)
	if store == nil {
		p := inventoryFailure{http.StatusNotImplemented, "machine_diagnostic_backend_unsupported"}
		writeDoopsError(w, p.status, "", doopsErrorResponse{Error: p.code, Code: p.code, Message: p.code})
		return
	}
	var result any
	switch r.Method {
	case http.MethodPost:
		result, err = h.collectMachineDiagnostic(r, store, auth)
	case http.MethodGet:
		result, err = store.ReadMachineDiagnostic(r.Context(), auth, r.URL.Query())
	default:
		w.Header().Set("Allow", "GET, POST")
		err = monitorErr(405, "method_not_allowed")
	}
	if err != nil {
		p := inventoryFailure{503, "machine_diagnostics_unavailable"}
		errors.As(err, &p)
		writeDoopsError(w, p.status, "", doopsErrorResponse{Error: p.code, Code: p.code, Message: p.code})
		return
	}
	writeJSONHTTP(w, result)
}

func compareDiagnosticSamples(prev, current *diagnosticSample) map[string]any {
	result := map[string]any{"status": "first_sample"}
	if prev == nil {
		return result
	}
	result["previous"] = struct {
		At int64 `json:"at_ms"`
		diagnosticResources
	}{prev.At, prev.diagnosticResources}
	switch {
	case prev.BootID != current.BootID:
		result["status"] = "reboot"
	case current.At-prev.At > diagnosticFreshness.Milliseconds():
		result["status"] = "gap"
	case prev.CPUTotal == nil || current.CPUTotal == nil:
		result["status"] = "unknown"
	default:
		total, idle := *current.CPUTotal-*prev.CPUTotal, *current.CPUIdle-*prev.CPUIdle
		if total <= 0 || idle < 0 || idle > total {
			result["status"] = "counter_discontinuity"
		} else {
			result["status"] = "ok"
			result["cpu_percent"] = 100 * float64(total-idle) / float64(total)
		}
	}
	return result
}
