package agentserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

func probeAgentMachine(ctx context.Context, r targetRuntime) ([]AgentResourceObservation, bool) {
	// A container's machine-id is not evidence of the host binding.
	if ctx.Err() != nil || runtime.GOOS != "linux" || r.Container || r.InCluster {
		return nil, false
	}
	raw, err := os.ReadFile("/etc/machine-id")
	id := strings.TrimSpace(string(raw))
	if err != nil || !ValidLowerHex(id, 32) || id == strings.Repeat("0", 32) {
		return nil, false
	}
	fingerprint := sha256.Sum256([]byte(id))
	return []AgentResourceObservation{{Kind: "machine", Key: "host", Name: "host", Identity: hex.EncodeToString(fingerprint[:])}}, true
}

func DatabaseObservationIdentity(engine, host, port, name string) string {
	engine = strings.ToLower(engine)
	if engine == "postgresql" {
		engine = "postgres"
	}
	if engine == "" || !CatalogHost(host) || !CatalogPort(port) || !AssetLabel.MatchString(name) || !InventoryMetadata(name) {
		return ""
	}
	// Only the Kubernetes service suffix denotes the same endpoint in both forms.
	host = strings.ToLower(host)
	if strings.HasSuffix(host, ".svc.cluster.local") {
		host = strings.TrimSuffix(host, ".cluster.local")
	}
	return AgentResourceDigest([]string{engine, host, port, name})
}

func ProbeAgentDatabases(ctx context.Context) ([]AgentResourceObservation, bool) {
	// The same inventory grouping owns controller/service identities for CLI and Agent sync.
	data, err := runAgentResourceProbe(ctx, 16<<20, "kubectl", "--request-timeout=4s", "get", "pods,services,deployments,statefulsets", "--all-namespaces", "--output", "json")
	if err != nil {
		return nil, false
	}
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if json.Unmarshal(data, &list) != nil || list.Items == nil {
		return nil, false
	}
	candidates := DatabaseInventoryRows(list.Items, "", "")
	if len(candidates) > agentResourceProbeMaxRows {
		return nil, false
	}
	rows := make([]AgentResourceObservation, 0, len(candidates))
	probeTargets := make([]databaseCandidate, 0, len(candidates))
	byKey := map[string]int{}
	for _, c := range candidates {
		if !InventoryNamespacePattern.MatchString(c.Namespace) || !ValidObservationToken(c.Service) || !CatalogHost(c.Service) {
			return nil, false
		}
		key := strings.Join([]string{c.Namespace, c.Service, c.Engine}, "/")
		// A namespace and workload name can together exceed the 128-byte observation key.
		if len(key) > 128 {
			key = AgentResourceDigest(key)
		}
		identity := DatabaseObservationIdentity(c.Engine, c.Host, strconv.Itoa(c.Port), c.DatabaseName)
		if i, exists := byKey[key]; exists {
			// Unrelated workloads and services may have the same Kubernetes name.
			if rows[i].Identity != identity {
				rows[i].Identity = ""
			}
			continue
		}
		byKey[key] = len(rows)
		probeTargets = append(probeTargets, c)
		rows = append(rows, AgentResourceObservation{
			Kind:     "database",
			Key:      key,
			Name:     c.Service,
			Identity: identity,
		})
	}
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i := range probeTargets {
		wg.Add(1)
		go func(idx int, cand databaseCandidate) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			availability, reason := databaseEndpointAvailability(ctx, cand)
			rows[idx].Availability = availability
			rows[idx].AvailabilityReason = reason
		}(i, probeTargets[i])
	}
	wg.Wait()
	return rows, true
}

func databaseEndpointAvailability(ctx context.Context, candidate databaseCandidate) (string, string) {
	if candidate.Host == "" || candidate.Port <= 0 {
		return "endpoint_unavailable", "service_endpoint_or_port_unresolved"
	}
	dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	address := net.JoinHostPort(candidate.Host, strconv.Itoa(candidate.Port))
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", address)
	if err != nil {
		return "endpoint_unavailable", "service_endpoint_connection_failed"
	}
	_ = conn.Close()
	return "endpoint_available", "service_endpoint_connection_succeeded"
}
