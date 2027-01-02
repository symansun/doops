package agentserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
)

type databaseCandidate struct {
	DatabaseAssetID string   `json:"database_asset_id"`
	RelatedAssetIDs []string `json:"related_asset_ids,omitempty"`
	Cluster         string   `json:"cluster,omitempty"`
	Instance        string   `json:"instance,omitempty"`
	Namespace       string   `json:"namespace"`
	Service         string   `json:"service"`
	Engine          string   `json:"engine"`
	Host            string   `json:"host"`
	Port            int      `json:"port,omitempty"`
	DatabaseName    string   `json:"database_name,omitempty"`
	Status          string   `json:"status"`
	Source          string   `json:"source"`
}

var jdbcSchemeEngines = map[string]string{
	"postgres": "postgres", "postgresql": "postgres",
	"kingbase": "postgres", "kingbase8": "postgres",
	"opengauss": "postgres", "gaussdb": "postgres",
	"mysql": "mysql", "mariadb": "mysql", "tidb": "mysql",
}

// databaseInventoryRows correlates non-secret Kubernetes workloads, Services,
// and Pods into deduplicated CMDB database candidates.
func DatabaseInventoryRows(objects []map[string]interface{}, cluster, instance string) []databaseCandidate {
	type resource struct {
		row        databaseCandidate
		meta, spec map[string]interface{}
	}
	var resources []*resource
	controllers := map[string]*resource{}
	services := map[string]*resource{}
	pods := map[string][]*resource{}
	for _, obj := range objects {
		meta, _ := obj["metadata"].(map[string]interface{})
		spec, _ := obj["spec"].(map[string]interface{})
		row, identified := databaseDiscoveryCandidate(obj, cluster, instance)
		r := &resource{row, meta, spec}
		ns := stringValue(meta["namespace"])
		name := stringValue(meta["name"])
		switch stringValue(obj["kind"]) {
		case "Pod":
			pods[ns] = append(pods[ns], r)
		case "Service":
			services[ns+"/"+name] = r
			r.row.Host = name + "." + ns + ".svc"
		case "StatefulSet":
			if uid := stringValue(meta["uid"]); identified && uid != "" {
				controllers[uid] = r
			}
		}
		if identified {
			resources = append(resources, r)
		}
	}
	grouped := map[*resource]*resource{}
	for ns, members := range pods {
		for _, p := range members {
			refs, _ := p.meta["ownerReferences"].([]interface{})
			for _, raw := range refs {
				ref, _ := raw.(map[string]interface{})
				owner := controllers[stringValue(ref["uid"])]
				if ref["controller"] == true && ref["kind"] == "StatefulSet" && owner != nil && owner.row.Namespace == ns && owner.row.Service == ref["name"] && p.row.Engine == owner.row.Engine && (p.row.DatabaseName == "" || p.row.DatabaseName == owner.row.DatabaseName) {
					grouped[p] = owner
					break
				}
			}
		}
	}
	for _, owner := range controllers {
		svc := services[owner.row.Namespace+"/"+stringValue(owner.spec["serviceName"])]
		if svc == nil {
			continue
		}
		selector, _ := svc.spec["selector"].(map[string]interface{})
		if len(selector) == 0 {
			continue
		}
		matched := false
		exclusive := true
		for _, pod := range pods[owner.row.Namespace] {
			labels, _ := pod.meta["labels"].(map[string]interface{})
			if !databaseSelectorMatches(selector, labels) {
				continue
			}
			if grouped[pod] != owner {
				exclusive = false
				break
			}
			matched = true
		}
		if !exclusive || !matched || (svc.row.Engine != "" && svc.row.Engine != owner.row.Engine) {
			continue
		}
		owner.row.Host = svc.row.Host
		owner.row.Port = databaseServicePort(svc.spec, owner.row.Engine)
		grouped[svc] = owner
	}
	for member, owner := range grouped {
		if id := member.row.DatabaseAssetID; id != "" && id != owner.row.DatabaseAssetID {
			owner.row.RelatedAssetIDs = append(owner.row.RelatedAssetIDs, id)
		}
	}
	rows := make([]databaseCandidate, 0, len(resources))
	for _, r := range resources {
		if grouped[r] != nil {
			continue
		}
		if r.row.Host == "" {
			r.row.Port = 0
		} else if r.row.Source == "Service" {
			r.row.Port = databaseServicePort(r.spec, r.row.Engine)
		}
		sort.Strings(r.row.RelatedAssetIDs)
		rows = append(rows, r.row)
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.DatabaseAssetID != b.DatabaseAssetID {
			return a.DatabaseAssetID < b.DatabaseAssetID
		}
		return a.Source < b.Source
	})
	return rows
}

func databaseSelectorMatches(selector, labels map[string]interface{}) bool {
	for key, value := range selector {
		if labels[key] != value {
			return false
		}
	}
	return true
}

func databaseServicePort(spec map[string]interface{}, engine string) int {
	ports, _ := spec["ports"].([]interface{})
	var tcp []int
	var named []int
	for _, raw := range ports {
		port, _ := raw.(map[string]interface{})
		protocol := stringValue(port["protocol"])
		number, _ := port["port"].(float64)
		if (protocol != "" && protocol != "TCP") || number <= 0 {
			continue
		}
		tcp = append(tcp, int(number))
		if strings.Contains(strings.ToLower(stringValue(port["name"])), engine) {
			named = append(named, int(number))
		}
	}
	if len(named) == 1 {
		return named[0]
	}
	if len(tcp) == 1 {
		return tcp[0]
	}
	return 0
}

func databaseDiscoveryObjects(ctx context.Context) ([]map[string]interface{}, error) {
	command := exec.CommandContext(ctx, "kubectl", "get", "pods,services,deployments,statefulsets", "--all-namespaces", "--output", "json")
	output, err := command.Output()
	if err != nil {
		return nil, errors.New("database_discovery_unavailable")
	}
	var list struct {
		Items []map[string]interface{} `json:"items"`
	}
	if err := json.Unmarshal(output, &list); err != nil {
		return nil, errors.New("database_discovery_invalid")
	}
	return list.Items, nil
}

func databaseDiscoveryCandidate(item map[string]interface{}, cluster, instance string) (databaseCandidate, bool) {
	metadata, _ := item["metadata"].(map[string]interface{})
	namespace, _ := metadata["namespace"].(string)
	name, _ := metadata["name"].(string)
	if namespace == "" || name == "" {
		return databaseCandidate{}, false
	}
	engine := detectDatabaseEngine(item)
	if engine == "" {
		return databaseCandidate{}, false
	}
	databaseName := detectDatabaseName(item, engine)
	port := detectDatabasePort(item, engine)
	status := "candidate"
	if databaseName == "" {
		status = "needs_database_name_or_credential"
	}
	return databaseCandidate{
		DatabaseAssetID: DatabaseAssetID(cluster, instance, namespace, name, engine),
		Cluster:         cluster, Instance: instance, Namespace: namespace, Service: name,
		Engine:       engine,
		Port:         port,
		DatabaseName: databaseName, Status: status, Source: stringValue(item["kind"]),
	}, true
}

func discoverDatabaseCandidates(ctx context.Context) (string, error) {
	cluster := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_CLUSTER"))
	instance := strings.TrimSpace(os.Getenv("DOOPS_GATEWAY_INSTANCE"))
	objects, err := databaseDiscoveryObjects(ctx)
	if err != nil {
		return "", err
	}
	items := DatabaseInventoryRows(objects, cluster, instance)
	totalCandidates := len(items)
	truncatedCandidates := false
	const maxDiscoverCandidates = 20
	if len(items) > maxDiscoverCandidates {
		prioritized := make([]databaseCandidate, 0, len(items))
		secondary := make([]databaseCandidate, 0, len(items))
		for _, item := range items {
			if item.Source == "StatefulSet" || item.Source == "Deployment" || item.DatabaseName != "" {
				prioritized = append(prioritized, item)
			} else {
				secondary = append(secondary, item)
			}
		}
		prioritized = append(prioritized, secondary...)
		items = prioritized[:maxDiscoverCandidates]
		truncatedCandidates = true
	}
	result := map[string]interface{}{
		"status":     "discovered",
		"cluster":    cluster,
		"instance":   instance,
		"candidates": items,
	}
	if truncatedCandidates {
		result["candidates_total"] = totalCandidates
		result["candidates_truncated"] = true
	}
	encoded, _ := json.Marshal(result)
	return string(encoded), nil
}

func DatabaseAssetID(cluster, instance, namespace, name, engine string) string {
	value := strings.ToLower(strings.Join([]string{cluster, instance, namespace, name, engine}, "_"))
	var builder strings.Builder
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '_' || char == '-' {
			builder.WriteRune(char)
		} else {
			builder.WriteByte('_')
		}
	}
	return "dbscan_" + strings.Trim(builder.String(), "_")
}

func detectDatabaseEngine(item map[string]interface{}) string {
	parts := []string{stringValue(item["kind"])}
	metadata, _ := item["metadata"].(map[string]interface{})
	parts = append(parts, stringValue(metadata["name"]))
	if labels, ok := metadata["labels"].(map[string]interface{}); ok {
		for key, value := range labels {
			parts = append(parts, key, stringValue(value))
		}
	}
	for _, image := range containerImages(item) {
		parts = append(parts, image)
	}
	value := strings.ToLower(strings.Join(parts, " "))
	switch {
	case strings.Contains(value, "mongodb") || strings.Contains(value, "mongo"):
		return "mongodb"
	case strings.Contains(value, "postgres"):
		return "postgres"
	case strings.Contains(value, "mysql") || strings.Contains(value, "mariadb") || strings.Contains(value, "tidb"):
		return "mysql"
	case strings.Contains(value, "oracle/database"), strings.Contains(value, "container-registry.oracle.com/database/"),
		strings.Contains(value, "oracle-xe"), strings.Contains(value, "oracle-free"):
		return "oracle"
	case strings.Contains(value, "mssql") || strings.Contains(value, "sqlserver") || strings.Contains(value, "sql-server") || strings.Contains(value, "azure-sql"):
		return "mssql"
	default:
		return ""
	}
}

func detectDatabaseName(item map[string]interface{}, engine string) string {
	for _, env := range containerEnv(item) {
		name := strings.ToUpper(stringValue(env["name"]))
		value, _ := env["value"].(string)
		if value == "" || env["valueFrom"] != nil {
			continue
		}
		if name == "POSTGRES_DB" || name == "MYSQL_DATABASE" || name == "MONGO_INITDB_DATABASE" || name == "DB_NAME" || name == "DATABASE_NAME" {
			return value
		}
		if (engine == "postgres" || engine == "mysql") && strings.Contains(name, "DATASOURCE_URL") {
			if parsed, err := url.Parse(strings.TrimPrefix(value, "jdbc:")); err == nil && parsed.Hostname() != "" && jdbcSchemeEngines[strings.ToLower(parsed.Scheme)] == engine && strings.Trim(parsed.Path, "/") != "" {
				return strings.Trim(parsed.Path, "/")
			}
		}
	}
	return ""
}

func detectDatabasePort(item map[string]interface{}, engine string) int {
	defaults := map[string]int{"mysql": 3306, "postgres": 5432, "mongodb": 27017, "mssql": 1433, "oracle": 1521}
	spec, _ := item["spec"].(map[string]interface{})
	ports, _ := spec["ports"].([]interface{})
	for _, raw := range ports {
		port, _ := raw.(map[string]interface{})
		if number, ok := port["port"].(float64); ok && number > 0 {
			return int(number)
		}
	}
	return defaults[engine]
}

func containerImages(item map[string]interface{}) []string {
	var result []string
	appendContainers := func(value interface{}) {
		containers, _ := value.([]interface{})
		for _, raw := range containers {
			container, _ := raw.(map[string]interface{})
			if image := stringValue(container["image"]); image != "" {
				result = append(result, image)
			}
		}
	}
	spec, _ := item["spec"].(map[string]interface{})
	appendContainers(spec["containers"])
	if template, ok := spec["template"].(map[string]interface{}); ok {
		if podSpec, ok := template["spec"].(map[string]interface{}); ok {
			appendContainers(podSpec["containers"])
		}
	}
	return result
}

func containerEnv(item map[string]interface{}) []map[string]interface{} {
	var result []map[string]interface{}
	appendContainers := func(value interface{}) {
		containers, _ := value.([]interface{})
		for _, raw := range containers {
			container, _ := raw.(map[string]interface{})
			envs, _ := container["env"].([]interface{})
			for _, envRaw := range envs {
				if env, ok := envRaw.(map[string]interface{}); ok {
					result = append(result, env)
				}
			}
		}
	}
	spec, _ := item["spec"].(map[string]interface{})
	appendContainers(spec["containers"])
	if template, ok := spec["template"].(map[string]interface{}); ok {
		if podSpec, ok := template["spec"].(map[string]interface{}); ok {
			appendContainers(podSpec["containers"])
		}
	}
	return result
}

func stringValue(value interface{}) string {
	text, _ := value.(string)
	return text
}

// Tool handler for database inventory discovery.

func (gw *Gateway) handleToolDatabaseInventory(call ToolInvocation) {
	ctx, reqID, writeJSON := call.Ctx, call.ReqID, call.WriteJSON
	result, err := discoverDatabaseCandidates(ctx)
	if err != nil {
		writeJSON(buildToolErrorResponse(reqID, err.Error()))
	} else {
		writeJSON(BuildSuccessResponse(reqID, result))
	}
}
