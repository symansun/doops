package server

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var (
	_ assetDashboardStore = (*MongoGatewayStore)(nil)
	_ assetTopologyStore  = (*MongoGatewayStore)(nil)
)

type mongoRuntimeSnapshotRecord struct {
	Cluster    string `bson:"cluster"`
	Instance   string `bson:"instance"`
	Namespace  string `bson:"namespace"`
	AssetID    string `bson:"asset_id"`
	Revision   string `bson:"revision"`
	ObservedAt string `bson:"observed_at"`
	Objects    string `bson:"objects"`
}

type mongoRuntimeSnapshotDoc struct {
	ID        string                     `bson:"_id,omitempty"`
	Kind      string                     `bson:"kind"`
	UpdatedAt string                     `bson:"updated_at"`
	Target    mongoResourceCatalogTarget `bson:"target"`
	Snapshot  mongoRuntimeSnapshotRecord `bson:"snapshot"`
}

type mongoRuntimeBindingRecord struct {
	Cluster     string `bson:"cluster"`
	Instance    string `bson:"instance"`
	Namespace   string `bson:"namespace"`
	Application string `bson:"application"`
	Workload    string `bson:"workload"`
	VerifiedAt  string `bson:"verified_at"`
}

type mongoRuntimeBindingDoc struct {
	ID        string                     `bson:"_id,omitempty"`
	Kind      string                     `bson:"kind"`
	UpdatedAt string                     `bson:"updated_at"`
	Target    mongoResourceCatalogTarget `bson:"target"`
	Binding   mongoRuntimeBindingRecord  `bson:"binding"`
}

func (s *MongoGatewayStore) listMongoVisibleMachines(ctx context.Context, auth TokenAuth) ([]inventoryMachine, map[string]bool, error) {
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, nil, err
	}
	if !active {
		return []inventoryMachine{}, map[string]bool{}, nil
	}
	statuses, err := s.loadMongoAgentStatusesMap(ctx)
	if err != nil {
		return nil, nil, err
	}
	cursor, err := s.Collection("assets").Find(
		ctx,
		bson.D{{Key: "kind", Value: "inventory_machine"}},
		options.Find().SetSort(bson.D{{Key: "machine.asset_id", Value: 1}}),
	)
	if err != nil {
		return nil, nil, err
	}
	defer cursor.Close(ctx)

	var recs []mongoMachineAssetRecord
	byID := map[string]mongoMachineAssetRecord{}
	inactive := map[string]bool{}
	for cursor.Next(ctx) {
		var doc mongoInventoryMachineDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, nil, err
		}
		recs = append(recs, doc.Machine)
		byID[doc.Machine.AssetID] = doc.Machine
		if !doc.Machine.Active {
			inactive[doc.Machine.AssetID] = true
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, nil, err
	}

	var logins map[string]json.RawMessage
	if isAdmin {
		logins, err = s.loadMongoLoginAccountsMap(ctx)
		if err != nil {
			return nil, nil, err
		}
	}

	out := make([]inventoryMachine, 0, len(recs))
	for _, rec := range recs {
		if !isAdmin {
			if rec.Cluster == "" || rec.Instance == "" {
				continue
			}
			allowed, gErr := s.userHasGrantInContext(ctx, auth.UserID, rec.Cluster, rec.Instance)
			if gErr != nil {
				return nil, nil, gErr
			}
			if !allowed {
				continue
			}
			if rec.HostAssetID != "" {
				host, ok := byID[rec.HostAssetID]
				if ok && host.Cluster != "" && host.Instance != "" {
					hostOK, hErr := s.userHasGrantInContext(ctx, auth.UserID, host.Cluster, host.Instance)
					if hErr != nil {
						return nil, nil, hErr
					}
					if !hostOK {
						rec.HostAssetID = ""
					}
				} else {
					rec.HostAssetID = ""
				}
			}
		}
		out = append(out, s.machineFromMongoDoc(ctx, rec, statuses, logins, isAdmin))
	}
	return out, inactive, nil
}

func (s *MongoGatewayStore) AssetDashboard(ctx context.Context, auth TokenAuth) (assetDashboard, error) {
	var empty assetDashboard
	if s == nil || s.database == nil {
		return empty, errors.New("gateway_mongodb_store_uninitialized")
	}
	sources, err := s.ListInventoryClusters(ctx, auth)
	if err != nil {
		return empty, err
	}
	machines, _, err := s.listMongoVisibleMachines(ctx, auth)
	if err != nil {
		return empty, err
	}
	links, err := s.ListNodeLinks(ctx, auth)
	if err != nil {
		return empty, err
	}
	systems, err := s.ListBusinessInventory(ctx, auth)
	if err != nil {
		return empty, err
	}
	return buildAssetDashboard(sources, machines, links, systems), nil
}

func (s *MongoGatewayStore) ReadAssetTopology(ctx context.Context, auth TokenAuth, scope string) (assetTopology, error) {
	var empty assetTopology
	if s == nil || s.database == nil {
		return empty, errors.New("gateway_mongodb_store_uninitialized")
	}
	clusters, err := s.ListInventoryClusters(ctx, auth)
	if err != nil {
		return empty, err
	}
	if scope != "" {
		visible := false
		for _, source := range clusters {
			if source.AssetID == scope {
				visible = true
				break
			}
		}
		if !visible {
			return empty, errTopologyScope
		}
	}
	machines, _, err := s.listMongoVisibleMachines(ctx, auth)
	if err != nil {
		return empty, err
	}
	links, err := s.ListNodeLinks(ctx, auth)
	if err != nil {
		return empty, err
	}
	systems, err := s.ListBusinessInventory(ctx, auth)
	if err != nil {
		return empty, err
	}
	g := buildAssetTopology(scope, clusters, machines, links, systems)
	scopes, err := s.readMongoRuntimeGraph(ctx, auth, scope, &g, systems)
	if err != nil {
		return empty, err
	}
	out := g.result()
	out.Runtime = scopes
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return out, err
	}
	out.CanBind = active && isAdmin
	return out, nil
}

func (s *MongoGatewayStore) readMongoRuntimeGraph(
	ctx context.Context,
	auth TokenAuth,
	scope string,
	g *topologyBuilder,
	systems []inventoryBusinessSystem,
) ([]runtimeScope, error) {
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, err
	}
	if !active {
		return []runtimeScope{}, nil
	}

	statuses, err := s.loadMongoAgentStatusesMap(ctx)
	if err != nil {
		return nil, err
	}
	assets := s.Collection("assets")

	srcFilter := bson.D{{Key: "kind", Value: "cluster_inventory_source"}}
	if scope != "" {
		srcFilter = append(srcFilter, bson.E{Key: "source.asset_id", Value: scope})
	}
	srcCursor, err := assets.Find(ctx, srcFilter)
	if err != nil {
		return nil, err
	}
	sourcesByTarget := map[string]mongoClusterInventorySourceRecord{}
	for srcCursor.Next(ctx) {
		var doc mongoClusterSourceDoc
		if err := srcCursor.Decode(&doc); err != nil {
			_ = srcCursor.Close(ctx)
			return nil, err
		}
		c := firstNonEmpty(doc.Source.Cluster, doc.Target.Cluster)
		inst := firstNonEmpty(doc.Source.Instance, doc.Target.Instance)
		if !isAdmin {
			ok, gErr := s.userHasGrantInContext(ctx, auth.UserID, c, inst)
			if gErr != nil {
				_ = srcCursor.Close(ctx)
				return nil, gErr
			}
			if !ok {
				continue
			}
		}
		src := doc.Source
		src.Cluster, src.Instance = c, inst
		sourcesByTarget[c+"\x00"+inst] = src
	}
	if err := srcCursor.Err(); err != nil {
		_ = srcCursor.Close(ctx)
		return nil, err
	}
	_ = srcCursor.Close(ctx)

	snapCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "asset_runtime_snapshot"}})
	if err != nil {
		return nil, err
	}
	snaps := map[string]mongoRuntimeSnapshotRecord{}
	for snapCursor.Next(ctx) {
		var doc mongoRuntimeSnapshotDoc
		if err := snapCursor.Decode(&doc); err != nil {
			_ = snapCursor.Close(ctx)
			return nil, err
		}
		k := doc.Snapshot.Cluster + "\x00" + doc.Snapshot.Instance + "\x00" + doc.Snapshot.Namespace + "\x00" + doc.Snapshot.AssetID
		snaps[k] = doc.Snapshot
	}
	if err := snapCursor.Err(); err != nil {
		_ = snapCursor.Close(ctx)
		return nil, err
	}
	_ = snapCursor.Close(ctx)

	bindCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "asset_workload_binding"}})
	if err != nil {
		return nil, err
	}
	bindingsMap := map[string][]runtimeBinding{}
	for bindCursor.Next(ctx) {
		var doc mongoRuntimeBindingDoc
		if err := bindCursor.Decode(&doc); err != nil {
			_ = bindCursor.Close(ctx)
			return nil, err
		}
		k := doc.Binding.Cluster + "\x00" + doc.Binding.Instance + "\x00" + doc.Binding.Namespace
		bindingsMap[k] = append(bindingsMap[k], runtimeBinding{
			Application: doc.Binding.Application,
			UID:         doc.Binding.Workload,
			At:          doc.Binding.VerifiedAt,
		})
	}
	if err := bindCursor.Err(); err != nil {
		_ = bindCursor.Close(ctx)
		return nil, err
	}
	_ = bindCursor.Close(ctx)

	type appKey struct{ cluster, instance, ns string }
	apps := map[appKey]map[string]bool{}
	for _, sys := range systems {
		for _, d := range sys.Deployments {
			if d.VerifiedAt != "" {
				ak := appKey{d.Cluster, d.Instance, d.Namespace}
				if apps[ak] == nil {
					apps[ak] = map[string]bool{}
				}
				apps[ak][d.Application] = true
			}
		}
	}

	nsCursor, err := assets.Find(ctx, bson.D{
		{Key: "kind", Value: "cluster_inventory_namespace"},
		{Key: "namespace.verified_at", Value: bson.D{{Key: "$ne", Value: ""}}},
	})
	if err != nil {
		return nil, err
	}
	defer nsCursor.Close(ctx)

	result := []runtimeScope{}
	for nsCursor.Next(ctx) {
		var doc mongoClusterNamespaceDoc
		if err := nsCursor.Decode(&doc); err != nil {
			return nil, err
		}
		c := firstNonEmpty(doc.Namespace.Cluster, doc.Target.Cluster)
		inst := firstNonEmpty(doc.Namespace.Instance, doc.Target.Instance)
		src, ok := sourcesByTarget[c+"\x00"+inst]
		if !ok {
			continue
		}
		status := "offline"
		if st, ok := statuses[c+"\x00"+inst]; ok && st.Status != "" {
			status = st.Status
		}
		rs := runtimeScope{
			runtimeKey: runtimeKey{
				AssetID:   src.AssetID,
				Cluster:   c,
				Instance:  inst,
				Namespace: doc.Namespace.Name,
			},
			Status: status,
		}
		rawObjects := "{}"
		if snap, ok := snaps[c+"\x00"+inst+"\x00"+doc.Namespace.Name+"\x00"+src.AssetID]; ok {
			rs.Revision = snap.Revision
			rs.At = snap.ObservedAt
			if snap.Objects != "" {
				rawObjects = snap.Objects
			}
		}
		objects := map[string]runtimeObject{}
		if err := json.Unmarshal([]byte(rawObjects), &objects); err != nil {
			return nil, err
		}
		rs.Workloads = []runtimeObject{}
		rs.Applications = []string{}
		rs.Bindings = []runtimeBinding{}
		visibleApps := apps[appKey{c, inst, doc.Namespace.Name}]
		for name := range visibleApps {
			rs.Applications = append(rs.Applications, name)
		}
		sort.Strings(rs.Applications)
		rs.addObjects(g, objects)

		if rs.Revision != "" {
			bList := append([]runtimeBinding(nil), bindingsMap[c+"\x00"+inst+"\x00"+doc.Namespace.Name]...)
			sort.Slice(bList, func(i, j int) bool {
				if bList[i].Application != bList[j].Application {
					return bList[i].Application < bList[j].Application
				}
				return bList[i].UID < bList[j].UID
			})
			for _, b := range bList {
				o, ok := objects[b.UID]
				if !ok || o.Kind == "Pod" || !visibleApps[b.Application] {
					continue
				}
				rs.Bindings = append(rs.Bindings, b)
				proof := rs.proof("runtime_binding", b.At)
				g.edge(topologyID("application", "cluster", rs.AssetID, rs.Namespace, b.Application), rs.objectID(o), "bound_workload", "deployment", proof)
			}
		}
		result = append(result, rs)
	}
	if err := nsCursor.Err(); err != nil {
		return nil, err
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		if a.AssetID != b.AssetID {
			return a.AssetID < b.AssetID
		}
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		if a.Instance != b.Instance {
			return a.Instance < b.Instance
		}
		return a.Namespace < b.Namespace
	})
	return result, nil
}

func (s *MongoGatewayStore) CurrentRuntimeStamp(ctx context.Context, auth TokenAuth, k runtimeKey) (runtimeStamp, error) {
	var v runtimeStamp
	if s == nil || s.database == nil {
		return v, errors.New("gateway_mongodb_store_uninitialized")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return v, err
	}
	if !active {
		return v, inventoryFailure{404, "runtime_scope_unavailable"}
	}
	if !isAdmin {
		ok, gErr := s.userHasGrantInContext(ctx, auth.UserID, k.Cluster, k.Instance)
		if gErr != nil {
			return v, gErr
		}
		if !ok {
			return v, inventoryFailure{404, "runtime_scope_unavailable"}
		}
	}

	assets := s.Collection("assets")
	var srcDoc mongoClusterSourceDoc
	if err := assets.FindOne(ctx, bson.D{
		{Key: "kind", Value: "cluster_inventory_source"},
		{Key: "target.cluster", Value: k.Cluster},
		{Key: "target.instance", Value: k.Instance},
		{Key: "source.asset_id", Value: k.AssetID},
	}).Decode(&srcDoc); errors.Is(err, mongo.ErrNoDocuments) {
		return v, inventoryFailure{404, "runtime_scope_unavailable"}
	} else if err != nil {
		return v, err
	}

	var nsDoc mongoClusterNamespaceDoc
	if err := assets.FindOne(ctx, bson.D{
		{Key: "kind", Value: "cluster_inventory_namespace"},
		{Key: "target.cluster", Value: k.Cluster},
		{Key: "target.instance", Value: k.Instance},
		{Key: "namespace.name", Value: k.Namespace},
		{Key: "namespace.verified_at", Value: bson.D{{Key: "$ne", Value: ""}}},
	}).Decode(&nsDoc); errors.Is(err, mongo.ErrNoDocuments) {
		return v, inventoryFailure{404, "runtime_scope_unavailable"}
	} else if err != nil {
		return v, err
	}

	v.UID = nsDoc.Namespace.UID
	v.Verified = nsDoc.Namespace.VerifiedAt
	v.SourceVerified = srcDoc.Source.VerifiedAt
	v.Status = "offline"

	var agentDoc mongoTargetAggregateDoc
	if err := s.Collection("targets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "agent_status"},
		{Key: "target.cluster", Value: k.Cluster},
		{Key: "target.instance", Value: k.Instance},
	}).Decode(&agentDoc); err == nil {
		v.Generation = agentDoc.Agent.Generation
		if agentDoc.Agent.Status != "" {
			v.Status = agentDoc.Agent.Status
		}
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return v, err
	}

	var snapDoc mongoRuntimeSnapshotDoc
	if err := assets.FindOne(ctx, bson.D{
		{Key: "kind", Value: "asset_runtime_snapshot"},
		{Key: "target.cluster", Value: k.Cluster},
		{Key: "target.instance", Value: k.Instance},
		{Key: "snapshot.namespace", Value: k.Namespace},
		{Key: "snapshot.asset_id", Value: k.AssetID},
	}).Decode(&snapDoc); err == nil {
		v.Revision = snapDoc.Snapshot.Revision
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return v, err
	}

	return v, nil
}

func (s *MongoGatewayStore) CommitRuntimeAction(
	ctx context.Context,
	auth TokenAuth,
	r runtimeRequest,
	start runtimeStamp,
	objects map[string]runtimeObject,
	session string,
	auditID int64,
) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		current, err := s.CurrentRuntimeStamp(txCtx, auth, r.runtimeKey)
		if err != nil {
			return err
		}
		if start != current {
			return inventoryFailure{409, "runtime_scope_changed"}
		}
		assets := s.Collection("assets")
		nowText := formatTime(time.Now())
		if r.Action == "collect" {
			raw, err := json.Marshal(objects)
			if err != nil {
				return err
			}
			snapDoc := mongoRuntimeSnapshotDoc{
				ID:        "asset_runtime_snapshot:" + r.Cluster + "/" + r.Instance + ":" + r.Namespace,
				Kind:      "asset_runtime_snapshot",
				UpdatedAt: nowText,
				Target:    mongoResourceCatalogTarget{Cluster: r.Cluster, Instance: r.Instance},
				Snapshot: mongoRuntimeSnapshotRecord{
					Cluster:    r.Cluster,
					Instance:   r.Instance,
					Namespace:  r.Namespace,
					AssetID:    r.AssetID,
					Revision:   session,
					ObservedAt: nowText,
					Objects:    string(raw),
				},
			}
			if _, err := assets.ReplaceOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "asset_runtime_snapshot"},
					{Key: "target.cluster", Value: r.Cluster},
					{Key: "target.instance", Value: r.Instance},
					{Key: "snapshot.namespace", Value: r.Namespace},
				},
				snapDoc,
				options.Replace().SetUpsert(true),
			); err != nil {
				return err
			}
			if len(objects) == 0 {
				if _, err := assets.DeleteMany(txCtx, bson.D{
					{Key: "kind", Value: "asset_workload_binding"},
					{Key: "target.cluster", Value: r.Cluster},
					{Key: "target.instance", Value: r.Instance},
					{Key: "binding.namespace", Value: r.Namespace},
				}); err != nil {
					return err
				}
			} else {
				keys := make(bson.A, 0, len(objects))
				for k := range objects {
					keys = append(keys, k)
				}
				if _, err := assets.DeleteMany(txCtx, bson.D{
					{Key: "kind", Value: "asset_workload_binding"},
					{Key: "target.cluster", Value: r.Cluster},
					{Key: "target.instance", Value: r.Instance},
					{Key: "binding.namespace", Value: r.Namespace},
					{Key: "binding.workload", Value: bson.D{{Key: "$nin", Value: keys}}},
				}); err != nil {
					return err
				}
			}
		} else {
			active, isAdmin, _, err := s.resolveMongoInventoryActor(txCtx, auth)
			if err != nil {
				return err
			}
			if !active || !isAdmin {
				return inventoryFailure{403, "inventory_forbidden"}
			}
			if current.Revision != r.Revision {
				return inventoryFailure{409, "runtime_snapshot_changed"}
			}
			if r.Action == "bind" {
				if current.Status != "online" {
					return inventoryFailure{503, "runtime_source_offline"}
				}
				depCount, err := assets.CountDocuments(txCtx, bson.D{
					{Key: "kind", Value: "inventory_business_deployment"},
					{Key: "target.cluster", Value: r.Cluster},
					{Key: "target.instance", Value: r.Instance},
					{Key: "deployment.namespace", Value: r.Namespace},
					{Key: "deployment.application", Value: r.Application},
					{Key: "deployment.verified_at", Value: bson.D{{Key: "$ne", Value: ""}}},
				}, options.Count().SetLimit(1))
				if err != nil {
					return err
				}
				valid := false
				if depCount > 0 {
					var snapDoc mongoRuntimeSnapshotDoc
					sErr := assets.FindOne(txCtx, bson.D{
						{Key: "kind", Value: "asset_runtime_snapshot"},
						{Key: "target.cluster", Value: r.Cluster},
						{Key: "target.instance", Value: r.Instance},
						{Key: "snapshot.namespace", Value: r.Namespace},
						{Key: "snapshot.asset_id", Value: r.AssetID},
					}).Decode(&snapDoc)
					if sErr == nil && snapDoc.Snapshot.Objects != "" {
						var snapObjects map[string]runtimeObject
						if uErr := json.Unmarshal([]byte(snapDoc.Snapshot.Objects), &snapObjects); uErr != nil {
							return uErr
						}
						if obj, ok := snapObjects[r.Workload]; ok && obj.Kind != "Pod" {
							valid = true
						}
					} else if sErr != nil && !errors.Is(sErr, mongo.ErrNoDocuments) {
						return sErr
					}
				}
				if !valid {
					return inventoryFailure{409, "runtime_binding_subject_changed"}
				}
				bindFilter := bson.D{
					{Key: "kind", Value: "asset_workload_binding"},
					{Key: "target.cluster", Value: r.Cluster},
					{Key: "target.instance", Value: r.Instance},
					{Key: "binding.namespace", Value: r.Namespace},
					{Key: "binding.workload", Value: r.Workload},
				}
				bindDoc := mongoRuntimeBindingDoc{
					ID:        "asset_workload_binding:" + r.Cluster + "/" + r.Instance + ":" + r.Namespace + ":" + r.Workload,
					Kind:      "asset_workload_binding",
					UpdatedAt: nowText,
					Target:    mongoResourceCatalogTarget{Cluster: r.Cluster, Instance: r.Instance},
					Binding: mongoRuntimeBindingRecord{
						Cluster:     r.Cluster,
						Instance:    r.Instance,
						Namespace:   r.Namespace,
						Application: r.Application,
						Workload:    r.Workload,
						VerifiedAt:  nowText,
					},
				}
				if _, err := assets.UpdateOne(
					txCtx,
					bindFilter,
					bson.D{{Key: "$setOnInsert", Value: bindDoc}},
					options.UpdateOne().SetUpsert(true),
				); err != nil {
					return err
				}
			} else {
				if _, err := assets.DeleteMany(txCtx, bson.D{
					{Key: "kind", Value: "asset_workload_binding"},
					{Key: "target.cluster", Value: r.Cluster},
					{Key: "target.instance", Value: r.Instance},
					{Key: "binding.namespace", Value: r.Namespace},
					{Key: "binding.application", Value: r.Application},
					{Key: "binding.workload", Value: r.Workload},
				}); err != nil {
					return err
				}
			}
		}

		if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success"}); err != nil {
			return err
		}
		return nil
	})
}
