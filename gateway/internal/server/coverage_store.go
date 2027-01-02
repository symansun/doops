package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var _ assetCoverageStore = (*MongoGatewayStore)(nil)

type mongoCoverageBaselineRecord struct {
	ID       string `bson:"id"`
	FrozenAt string `bson:"frozen_at"`
	FrozenBy string `bson:"frozen_by"`
	Snapshot string `bson:"snapshot"`
}

type mongoCoverageBaselineDoc struct {
	ID        string                      `bson:"_id,omitempty"`
	Kind      string                      `bson:"kind"`
	UpdatedAt string                      `bson:"updated_at"`
	Baseline  mongoCoverageBaselineRecord `bson:"baseline"`
}

type mongoCoverageRegisterRecord struct {
	Kind        string `bson:"kind"`
	ScopeID     string `bson:"scope_id"`
	EntryKey    string `bson:"entry_key"`
	Scope       string `bson:"scope"`
	Revision    int64  `bson:"revision"`
	DocumentRef string `bson:"document_ref"`
	EntriesJSON string `bson:"entries_json"`
	UpdatedBy   string `bson:"updated_by"`
	UpdatedAt   string `bson:"updated_at"`
}

type mongoCoverageRegisterDoc struct {
	ID        string                      `bson:"_id,omitempty"`
	Kind      string                      `bson:"kind"`
	UpdatedAt string                      `bson:"updated_at"`
	Register  mongoCoverageRegisterRecord `bson:"register"`
}

type mongoCoverageClusterVersionRecord struct {
	ClusterID        string `bson:"cluster_id"`
	ID               string `bson:"id"`
	FrozenAt         string `bson:"frozen_at"`
	FrozenBy         string `bson:"frozen_by"`
	Snapshot         string `bson:"snapshot"`
	DocumentRef      string `bson:"document_ref"`
	RegisterRevision int64  `bson:"register_revision"`
}

type mongoCoverageClusterVersionDoc struct {
	ID        string                            `bson:"_id,omitempty"`
	Kind      string                            `bson:"kind"`
	UpdatedAt string                            `bson:"updated_at"`
	Version   mongoCoverageClusterVersionRecord `bson:"version"`
}

func (s *MongoGatewayStore) RunCoverageTransaction(
	r *http.Request,
	auth TokenAuth,
	q url.Values,
	req coverageRequest,
	audit int64,
	parseErr error,
) (coverageReport, error) {
	var report coverageReport
	if s == nil || s.database == nil {
		return report, errors.New("gateway_mongodb_store_uninitialized")
	}
	err := s.WithTransaction(r.Context(), func(txCtx context.Context) error {
		active, isAdmin, _, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		if r.Method == http.MethodPost && (!active || !isAdmin) {
			return machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
		}
		if parseErr != nil {
			return parseErr
		}
		if !active {
			return machineInventoryProblem{403, "inventory_forbidden", "身份已失效"}
		}

		id := q.Get("baseline_id")
		now := time.Now().UTC()
		rawScope := q.Get("cluster_id")
		if req.ClusterID != nil {
			rawScope = *req.ClusterID
		}

		access, e := s.currentMongoCoverageAccess(txCtx, auth, active, isAdmin)
		if e != nil {
			return e
		}
		sources, e := s.coverageMongoClusterSources(txCtx)
		if e != nil {
			return e
		}
		if access.admin {
			access.clusters = sources
		}
		scope := ""
		if rawScope != "" {
			matched := false
			for _, knownCluster := range access.clusters {
				if knownCluster == rawScope {
					scope = knownCluster
					matched = true
					break
				}
			}
			if !matched {
				return machineInventoryProblem{404, "cluster_not_visible", "集群不存在或当前无权访问"}
			}
		}
		regs, e := s.coverageMongoRegisters(txCtx)
		if e != nil {
			return e
		}
		if !access.admin {
			indexMongoRegisterAccess(&access, regs)
		}

		known, e := s.coverageMongoKnownKeys(txCtx)
		if e != nil {
			return e
		}
		access.known = known

		capture := func(hosts []coverageHost) ([]coverageAsset, error) {
			captured, capErr := s.captureMongoCoverage(txCtx, auth, now, hosts)
			if capErr != nil {
				return nil, capErr
			}
			return mergeMongoCoverageRegisters(captured, regs, sources, known), nil
		}

		var lifecycleReceipt string
		if req.Action == "save_register" {
			if e := s.saveMongoCoverageRegister(txCtx, scope, *req.Register, sources, auth.UserID, formatTime(now)); e != nil {
				return e
			}
			lifecycleReceipt = coverageRegisterReceipt(scope, *req.Register)
			regs, e = s.coverageMongoRegisters(txCtx)
			if e != nil {
				return e
			}
			id = "live"
		}
		if req.Action == "set_machine_active" {
			lifecycleReceipt, e = s.setMongoCoverageMachineActive(txCtx, req)
			if e != nil {
				return e
			}
			id = "live"
		}
		if req.Action == "freeze" {
			assetsList, e := capture(req.VerifiedHosts)
			if e != nil {
				return e
			}
			assetsColl := s.Collection("assets")
			if scope != "" {
				reg, ok := regs[scope]
				if !ok {
					return machineInventoryProblem{409, "register_required", "请先确认此集群的底册"}
				}
				if req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
					return machineBadRequest("invalid_coverage_freeze", "冻结集群需要提供已核对的底册版本")
				}
				if reg.Revision != *req.ExpectedRevision {
					return machineInventoryProblem{409, "register_changed", "底册已变更，请刷新后核对"}
				}
				cnt, e := assetsColl.CountDocuments(txCtx, bson.D{
					{Key: "kind", Value: "asset_coverage_baseline"},
					{Key: "baseline.id", Value: req.BaselineID},
				}, options.Count().SetLimit(1))
				if e != nil {
					return e
				}
				if cnt > 0 {
					return machineInventoryProblem{409, "baseline_exists", "此编号已用于平台基线"}
				}
				if e := s.freezeMongoClusterCoverage(txCtx, scope, req.BaselineID, auth.UserID, formatTime(now), reg, assetsList); e != nil {
					return e
				}
			} else {
				usedCnt, e := assetsColl.CountDocuments(txCtx, bson.D{
					{Key: "kind", Value: "asset_coverage_cluster_version"},
					{Key: "version.id", Value: req.BaselineID},
				}, options.Count().SetLimit(1))
				if e != nil {
					return e
				}
				if usedCnt > 0 {
					return machineInventoryProblem{409, "baseline_exists", "编号已用于集群快照"}
				}
				payload, e := json.Marshal(assetsList)
				if e != nil {
					return e
				}
				nowText := formatTime(now)
				bDoc := mongoCoverageBaselineDoc{
					ID:        "asset_coverage_baseline:" + req.BaselineID,
					Kind:      "asset_coverage_baseline",
					UpdatedAt: nowText,
					Baseline: mongoCoverageBaselineRecord{
						ID:       req.BaselineID,
						FrozenAt: nowText,
						FrozenBy: auth.UserID,
						Snapshot: string(payload),
					},
				}
				if _, e := assetsColl.InsertOne(txCtx, bDoc); e != nil {
					if mongo.IsDuplicateKeyError(e) {
						return machineInventoryProblem{409, "baseline_exists", "该基线编号已冻结，请读取既有快照"}
					}
					return e
				}
				for cluster, reg := range regs {
					if cluster != "" {
						if e := s.freezeMongoClusterCoverage(txCtx, cluster, req.BaselineID, auth.UserID, nowText, reg, assetsList); e != nil {
							return e
						}
					}
				}
			}
			id = req.BaselineID
		}

		report = coverageReport{
			coverageSummary: coverageSummary{
				ClusterID: scope,
				Scope:     "visible",
				State:     "missing",
				Metrics:   map[string]*coverageMetric{"machines": {}, "systems": {}},
			},
			Baselines: []coverageVersion{},
			Rows:      []coverageLine{},
		}
		if access.admin {
			report.Scope = "platform"
		}
		versions, e := s.listMongoCoverageVersions(txCtx, scope, q.Has("summary"))
		if e != nil {
			return e
		}
		for _, v := range versions {
			report.Baselines = append(report.Baselines, v)
			if id == "" {
				id = v.ID
			}
			if v.ID == id {
				cv := v
				report.Baseline = &cv
			}
		}

		var assetsOut []coverageAsset
		switch {
		case id == "live":
			report.State = "live"
			assetsOut, e = capture(nil)
			reg, found := regs[scope]
			if access.admin && q.Get("format") != "csv" {
				if !found {
					reg.Entries = []coverageEntry{}
				}
				report.Register = &reg
			}
			if scope != "" {
				assetsOut = projectCoverage(assetsOut, scope)
				if !found {
					report.State = "register_missing"
				}
				report.RegisterRevision = reg.Revision
				if access.admin {
					report.Document = reg.Document
				}
			}
			if e == nil && scope == "" && access.admin && q.Get("format") != "csv" {
				report.Lifecycle, e = s.listMongoCoverageMachineStates(txCtx)
			}
		case report.Baseline != nil:
			report.State = "frozen"
			if scope != "" {
				var foundVer bool
				assetsOut, report.Document, report.RegisterRevision, foundVer, e = s.clusterMongoCoveragePayload(txCtx, scope, id)
				if !access.admin {
					report.Document = ""
				}
				if e == nil && !foundVer {
					report.State = "scope_unavailable"
				}
				break
			}
			var bDoc mongoCoverageBaselineDoc
			e = s.Collection("assets").FindOne(txCtx, bson.D{
				{Key: "kind", Value: "asset_coverage_baseline"},
				{Key: "baseline.id", Value: id},
			}).Decode(&bDoc)
			if e == nil {
				e = json.Unmarshal([]byte(bDoc.Baseline.Snapshot), &assetsOut)
			}
		case id != "":
			return machineInventoryProblem{404, "baseline_not_found", "基线不存在"}
		}
		if e != nil {
			return e
		}
		if q.Get("format") == "csv" && (report.State == "scope_unavailable" || report.State == "register_missing") {
			return machineInventoryProblem{409, report.State, "此版本缺少已确认的集群底册范围"}
		}
		if report.State == "missing" && q.Get("format") == "csv" {
			return machineInventoryProblem{409, "baseline_required", "请先冻结盘点基线"}
		}

		report.calculate(assetsOut, access, q)
		if audit != 0 {
			summary := lifecycleReceipt
			if summary == "" {
				summary = fmt.Sprintf("baseline_id=%s scope=%s kind=%s status=%s rows=%d", id, report.Scope, q.Get("kind"), q.Get("status"), len(report.Rows))
			}
			if scope != "" && req.Action != "save_register" {
				summary += " cluster_id=" + scope
			}
			if e := s.finishAuditInContext(txCtx, audit, AuditFinish{Status: "success", CommandSummary: summary}); e != nil {
				return e
			}
		}
		return nil
	})
	return report, err
}

func (s *MongoGatewayStore) currentMongoCoverageAccess(ctx context.Context, auth TokenAuth, active, isAdmin bool) (coverageAccess, error) {
	a := coverageAccess{
		admin:    isAdmin,
		grants:   map[coverageTarget]bool{},
		machines: map[string]bool{},
		systems:  map[string]bool{},
		clusters: map[coverageTarget]string{},
	}
	if !active {
		return a, machineInventoryProblem{403, "inventory_forbidden", "身份已失效"}
	}
	if isAdmin {
		a.grants[coverageTarget{"*", "*"}] = true
		return a, nil
	}
	gCursor, err := s.Collection("targets").Find(ctx, bson.D{
		{Key: "kind", Value: "grant"},
		{Key: "grant.user_id", Value: auth.UserID},
	})
	if err != nil {
		return a, err
	}
	for gCursor.Next(ctx) {
		var doc mongoTargetAggregateDoc
		if err := gCursor.Decode(&doc); err != nil {
			_ = gCursor.Close(ctx)
			return a, err
		}
		a.grants[coverageTarget{doc.Grant.Cluster, doc.Grant.Instance}] = true
	}
	if err := gCursor.Err(); err != nil {
		_ = gCursor.Close(ctx)
		return a, err
	}
	_ = gCursor.Close(ctx)

	machines, _, err := s.listMongoVisibleMachines(ctx, auth)
	if err != nil {
		return a, err
	}
	for _, m := range machines {
		a.machines[m.AssetID] = true
	}
	systems, err := s.ListBusinessInventory(ctx, auth)
	if err != nil {
		return a, err
	}
	for _, sys := range systems {
		a.systems[sys.AssetID] = true
	}
	clusters, err := s.ListInventoryClusters(ctx, auth)
	if err != nil {
		return a, err
	}
	for _, c := range clusters {
		a.clusters[coverageTarget{c.Cluster, c.Instance}] = c.AssetID
	}
	return a, nil
}

func (s *MongoGatewayStore) coverageMongoClusterSources(ctx context.Context) (map[coverageTarget]string, error) {
	cursor, err := s.Collection("assets").Find(ctx, bson.D{{Key: "kind", Value: "cluster_inventory_source"}})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	sources := map[coverageTarget]string{}
	for cursor.Next(ctx) {
		var doc mongoClusterSourceDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		c := firstNonEmpty(doc.Source.Cluster, doc.Target.Cluster)
		inst := firstNonEmpty(doc.Source.Instance, doc.Target.Instance)
		sources[coverageTarget{c, inst}] = doc.Source.AssetID
	}
	return sources, cursor.Err()
}

func (s *MongoGatewayStore) coverageMongoRegisters(ctx context.Context) (map[string]coverageRegister, error) {
	cursor, err := s.Collection("assets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "asset_coverage_register"}},
		options.Find().SetSort(bson.D{{Key: "register.scope", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	out := map[string]coverageRegister{}
	for cursor.Next(ctx) {
		var doc mongoCoverageRegisterDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		var entries []coverageEntry
		if err := json.Unmarshal([]byte(doc.Register.EntriesJSON), &entries); err != nil {
			return nil, err
		}
		out[doc.Register.Scope] = coverageRegister{
			Document: doc.Register.DocumentRef,
			Revision: doc.Register.Revision,
			Entries:  entries,
		}
	}
	return out, cursor.Err()
}

func indexMongoRegisterAccess(a *coverageAccess, regs map[string]coverageRegister) {
	a.assignments = map[coverageKey]map[coverageTarget]bool{}
	for scope, reg := range regs {
		for _, e := range reg.Entries {
			if scope != "" && a.clusters[e.Source] == scope && a.allows(e.Source) {
				k := coverageKey{e.Kind, e.AssetID}
				if a.assignments[k] == nil {
					a.assignments[k] = map[coverageTarget]bool{}
				}
				a.assignments[k][e.Source] = true
			}
		}
	}
}

func (s *MongoGatewayStore) coverageMongoKnownKeys(ctx context.Context) (map[coverageKey]bool, error) {
	known := map[coverageKey]bool{}
	assets := s.Collection("assets")
	cursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: bson.D{{Key: "$in", Value: bson.A{"inventory_machine", "inventory_business_system"}}}}})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var doc struct {
			Kind    string `bson:"kind"`
			Machine struct {
				AssetID string `bson:"asset_id"`
			} `bson:"machine"`
			System struct {
				AssetID string `bson:"asset_id"`
			} `bson:"system"`
		}
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		switch doc.Kind {
		case "inventory_machine":
			known[coverageKey{"machines", doc.Machine.AssetID}] = true
		case "inventory_business_system":
			known[coverageKey{"systems", doc.System.AssetID}] = true
		}
	}
	return known, cursor.Err()
}

func (s *MongoGatewayStore) captureMongoCoverage(
	ctx context.Context,
	auth TokenAuth,
	at time.Time,
	hosts []coverageHost,
) ([]coverageAsset, error) {
	machines, inactive, err := s.listMongoVisibleMachines(ctx, auth)
	if err != nil {
		return nil, err
	}
	confirmed := map[coverageHost]bool{}
	for _, pair := range hosts {
		confirmed[pair] = true
	}
	assetsOut := []coverageAsset{}
	indexes := map[string]int{}
	for _, m := range machines {
		if inactive[m.AssetID] {
			continue
		}
		indexes[m.AssetID] = len(assetsOut)
		assetsOut = append(assetsOut, coverageAsset{
			Kind:     "machines",
			AssetID:  m.AssetID,
			Name:     m.Name,
			Target:   coverageTarget{m.Cluster, m.Instance},
			Evidence: []coverageEvidence{},
		})
	}
	for _, vm := range machines {
		child, ok := indexes[vm.AssetID]
		host, exists := indexes[vm.HostAssetID]
		if !ok || !exists {
			continue
		}
		key := coverageHost{vm.AssetID, vm.HostAssetID, vm.Revision}
		verified := confirmed[key]
		delete(confirmed, key)
		e := coverageEvidence{
			Type:        "host",
			Reference:   vm.HostAssetID,
			PeerMachine: vm.HostAssetID,
			Source:      assetsOut[host].Target,
			Verified:    verified,
			Revision:    vm.Revision,
		}
		if verified {
			e.VerifiedAt = formatTime(at)
		}
		assetsOut[child].Evidence = append(assetsOut[child].Evidence, e)
		e.Type = "hosts_vm"
		e.Reference = vm.AssetID
		e.PeerMachine = vm.AssetID
		e.Source = assetsOut[child].Target
		assetsOut[host].Evidence = append(assetsOut[host].Evidence, e)
	}
	if len(confirmed) > 0 {
		return nil, machineInventoryProblem{409, "host_changed", "宿主关系或机器版本已变更，请重新核验"}
	}
	links, err := s.ListNodeLinks(ctx, auth)
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		if i, ok := indexes[l.MachineID]; ok && l.Source == "manual" {
			assetsOut[i].Evidence = append(assetsOut[i].Evidence, coverageEvidence{
				Type:         "node",
				Reference:    l.NodeName,
				ClusterAsset: l.AssetID,
				Source:       coverageTarget{l.Cluster, l.Instance},
				Verified:     true,
			})
		}
	}
	systems, err := s.ListBusinessInventory(ctx, auth)
	if err != nil {
		return nil, err
	}
	for _, sys := range systems {
		if !sys.Active {
			continue
		}
		row := coverageAsset{Kind: "systems", AssetID: sys.AssetID, Name: sys.Name, Evidence: []coverageEvidence{}}
		for _, d := range sys.Deployments {
			verified, err := time.Parse(time.RFC3339Nano, d.VerifiedAt)
			ref := d.Namespace + "/" + d.Application
			if d.Database != "" {
				ref += " → " + d.Database
			}
			row.Evidence = append(row.Evidence, coverageEvidence{
				Type:       "deployment",
				Reference:  ref,
				Source:     coverageTarget{d.Cluster, d.Instance},
				Verified:   err == nil && !verified.After(at) && d.Application != "",
				VerifiedAt: d.VerifiedAt,
			})
		}
		assetsOut = append(assetsOut, row)
	}
	return assetsOut, nil
}

func mergeMongoCoverageRegisters(
	assetsList []coverageAsset,
	regs map[string]coverageRegister,
	sources map[coverageTarget]string,
	known map[coverageKey]bool,
) []coverageAsset {
	index := map[coverageKey]int{}
	for i, a := range assetsList {
		index[coverageKey{a.Kind, a.AssetID}] = i
		for j, e := range a.Evidence {
			if e.Type == "deployment" {
				assetsList[i].Evidence[j].ClusterAsset = sources[e.Source]
			}
		}
	}
	scopes := make([]string, 0, len(regs))
	for scope := range regs {
		scopes = append(scopes, scope)
	}
	sort.Strings(scopes)
	for _, scope := range scopes {
		reg := regs[scope]
		for _, e := range reg.Entries {
			k := coverageKey{e.Kind, e.AssetID}
			i, exists := index[k]
			if !exists {
				if known[k] {
					continue
				}
				i = len(assetsList)
				index[k] = i
				assetsList = append(assetsList, coverageAsset{
					Kind:         e.Kind,
					AssetID:      e.AssetID,
					Name:         e.Name,
					RegisterOnly: true,
					Evidence:     []coverageEvidence{},
				})
			}
			assetsList[i].Memberships = append(assetsList[i].Memberships, coverageMembership{e.Name, scope, reg.Document, e.Source})
		}
	}
	sort.Slice(assetsList, func(i, j int) bool {
		a, b := assetsList[i], assetsList[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.AssetID < b.AssetID
	})
	return assetsList
}

func (s *MongoGatewayStore) saveMongoCoverageRegister(
	ctx context.Context,
	scope string,
	reg coverageRegister,
	sources map[coverageTarget]string,
	actor, at string,
) error {
	validText := func(v string) bool {
		return strings.TrimSpace(v) != "" && len(v) <= 256 && agentserver.InventoryMetadata(v)
	}
	if reg.Revision < 0 || !validText(reg.Document) || reg.Entries == nil {
		return machineBadRequest("invalid_register", "请提供底册凭据编号、资产清单及当前版本")
	}
	seen := map[coverageKey]bool{}
	for _, e := range reg.Entries {
		k := coverageKey{e.Kind, e.AssetID}
		if seen[k] || !slices.Contains([]string{"machines", "systems"}, e.Kind) || !agentserver.SafeMachineID(e.AssetID) || !validText(e.Name) {
			return machineBadRequest("invalid_register_entry", "请核对重复编号、资产类型和名称")
		}
		seen[k] = true
		if e.Source != (coverageTarget{}) && (scope == "" || e.Source.Cluster == "" || e.Source.Instance == "" || sources[e.Source] != scope) {
			return machineBadRequest("invalid_register_source", "可见来源必须是此集群已登记的精确目标")
		}
	}
	data, err := json.Marshal(reg.Entries)
	if err != nil {
		return err
	}
	assetsColl := s.Collection("assets")
	if reg.Revision == 0 {
		doc := mongoCoverageRegisterDoc{
			ID:        "asset_coverage_register:" + scope,
			Kind:      "asset_coverage_register",
			UpdatedAt: at,
			Register: mongoCoverageRegisterRecord{
				Kind:        "scope",
				ScopeID:     scope,
				EntryKey:    scope,
				Scope:       scope,
				Revision:    1,
				DocumentRef: reg.Document,
				EntriesJSON: string(data),
				UpdatedBy:   actor,
				UpdatedAt:   at,
			},
		}
		if _, err := assetsColl.InsertOne(ctx, doc); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				return machineInventoryProblem{409, "register_changed", "底册已变更，请刷新后核对"}
			}
			return err
		}
		return nil
	}
	res, err := assetsColl.UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "asset_coverage_register"},
			{Key: "register.scope", Value: scope},
			{Key: "register.revision", Value: reg.Revision},
		},
		bson.D{
			{Key: "$inc", Value: bson.D{{Key: "register.revision", Value: int64(1)}}},
			{Key: "$set", Value: bson.D{
				{Key: "updated_at", Value: at},
				{Key: "register.document_ref", Value: reg.Document},
				{Key: "register.entries_json", Value: string(data)},
				{Key: "register.updated_by", Value: actor},
				{Key: "register.updated_at", Value: at},
			}},
		},
	)
	if err != nil {
		return err
	}
	if res.MatchedCount != 1 {
		return machineInventoryProblem{409, "register_changed", "底册已变更，请刷新后核对"}
	}
	return nil
}

func (s *MongoGatewayStore) setMongoCoverageMachineActive(ctx context.Context, req coverageRequest) (string, error) {
	assetsColl := s.Collection("assets")
	var mDoc mongoInventoryMachineDoc
	err := assetsColl.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: req.MachineID},
	}).Decode(&mDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", machineInventoryProblem{404, "machine_not_found", "机器不存在"}
	}
	if err != nil {
		return "", err
	}
	if mDoc.Machine.Revision != *req.ExpectedRevision {
		return "", machineInventoryProblem{409, "revision_conflict", "机器版本已变化，请刷新后重新核对"}
	}
	if mDoc.Machine.Active == *req.Active {
		return "", machineInventoryProblem{409, "lifecycle_unchanged", "机器已处于所选状态，请刷新后核对"}
	}
	res, err := assetsColl.UpdateOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "inventory_machine"},
			{Key: "machine.asset_id", Value: req.MachineID},
			{Key: "machine.revision", Value: mDoc.Machine.Revision},
		},
		bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "machine.active", Value: *req.Active},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}},
			{Key: "$inc", Value: bson.D{{Key: "machine.revision", Value: int64(1)}}},
		},
	)
	if err != nil {
		return "", err
	}
	if res.MatchedCount != 1 {
		return "", machineInventoryProblem{409, "revision_conflict", "机器版本已变化，请刷新后重新核对"}
	}
	next := mDoc.Machine.Revision + 1
	return fmt.Sprintf("machine_id=%s active=%t->%t revision=%d->%d", req.MachineID, mDoc.Machine.Active, *req.Active, mDoc.Machine.Revision, next), nil
}

func (s *MongoGatewayStore) freezeMongoClusterCoverage(ctx context.Context, scope, id, actor, at string, reg coverageRegister, assetsList []coverageAsset) error {
	data, err := json.Marshal(projectCoverage(assetsList, scope))
	if err != nil {
		return err
	}
	doc := mongoCoverageClusterVersionDoc{
		ID:        "asset_coverage_cluster_version:" + scope + ":" + id,
		Kind:      "asset_coverage_cluster_version",
		UpdatedAt: at,
		Version: mongoCoverageClusterVersionRecord{
			ClusterID:        scope,
			ID:               id,
			FrozenAt:         at,
			FrozenBy:         actor,
			Snapshot:         string(data),
			DocumentRef:      reg.Document,
			RegisterRevision: reg.Revision,
		},
	}
	if _, err := s.Collection("assets").InsertOne(ctx, doc); err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return machineInventoryProblem{409, "baseline_exists", "该范围已有同编号的冻结版本"}
		}
		return err
	}
	return nil
}

func (s *MongoGatewayStore) listMongoCoverageVersions(ctx context.Context, scope string, limitOne bool) ([]coverageVersion, error) {
	assetsColl := s.Collection("assets")
	seen := map[string]bool{}
	var out []coverageVersion
	if scope != "" {
		vCursor, err := assetsColl.Find(ctx, bson.D{
			{Key: "kind", Value: "asset_coverage_cluster_version"},
			{Key: "version.cluster_id", Value: scope},
		})
		if err != nil {
			return nil, err
		}
		for vCursor.Next(ctx) {
			var doc mongoCoverageClusterVersionDoc
			if err := vCursor.Decode(&doc); err != nil {
				_ = vCursor.Close(ctx)
				return nil, err
			}
			seen[doc.Version.ID] = true
			out = append(out, coverageVersion{ID: doc.Version.ID, FrozenAt: doc.Version.FrozenAt})
		}
		if err := vCursor.Err(); err != nil {
			_ = vCursor.Close(ctx)
			return nil, err
		}
		_ = vCursor.Close(ctx)
	}
	bCursor, err := assetsColl.Find(ctx, bson.D{{Key: "kind", Value: "asset_coverage_baseline"}})
	if err != nil {
		return nil, err
	}
	for bCursor.Next(ctx) {
		var doc mongoCoverageBaselineDoc
		if err := bCursor.Decode(&doc); err != nil {
			_ = bCursor.Close(ctx)
			return nil, err
		}
		if scope != "" && seen[doc.Baseline.ID] {
			continue
		}
		out = append(out, coverageVersion{ID: doc.Baseline.ID, FrozenAt: doc.Baseline.FrozenAt})
	}
	if err := bCursor.Err(); err != nil {
		_ = bCursor.Close(ctx)
		return nil, err
	}
	_ = bCursor.Close(ctx)

	sort.Slice(out, func(i, j int) bool {
		if out[i].FrozenAt != out[j].FrozenAt {
			return out[i].FrozenAt > out[j].FrozenAt
		}
		return out[i].ID > out[j].ID
	})
	if limitOne && len(out) > 1 {
		out = out[:1]
	}
	return out, nil
}

func (s *MongoGatewayStore) clusterMongoCoveragePayload(ctx context.Context, scope, id string) ([]coverageAsset, string, int64, bool, error) {
	var doc mongoCoverageClusterVersionDoc
	err := s.Collection("assets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "asset_coverage_cluster_version"},
		{Key: "version.cluster_id", Value: scope},
		{Key: "version.id", Value: id},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, "", 0, false, nil
	}
	if err != nil {
		return nil, "", 0, false, err
	}
	var assetsOut []coverageAsset
	if err := json.Unmarshal([]byte(doc.Version.Snapshot), &assetsOut); err != nil {
		return nil, "", 0, true, err
	}
	return assetsOut, doc.Version.DocumentRef, doc.Version.RegisterRevision, true, nil
}

func (s *MongoGatewayStore) listMongoCoverageMachineStates(ctx context.Context) ([]coverageMachineState, error) {
	cursor, err := s.Collection("assets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "inventory_machine"}},
		options.Find().SetSort(bson.D{{Key: "machine.asset_id", Value: 1}}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	states := []coverageMachineState{}
	for cursor.Next(ctx) {
		var doc mongoInventoryMachineDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		states = append(states, coverageMachineState{
			AssetID:  doc.Machine.AssetID,
			Name:     doc.Machine.Name,
			Active:   doc.Machine.Active,
			Revision: doc.Machine.Revision,
		})
	}
	return states, cursor.Err()
}
