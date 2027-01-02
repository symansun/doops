package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var _ workspaceAssetStore = (*MongoGatewayStore)(nil)

type mongoInventoryAgentAssetDoc struct {
	ID        string                        `bson:"_id,omitempty"`
	Kind      string                        `bson:"kind"`
	UpdatedAt string                        `bson:"updated_at"`
	Target    mongoResourceCatalogTarget    `bson:"target"`
	Asset     mongoInventoryAssetLinkRecord `bson:"asset"`
}

func (s *MongoGatewayStore) ReadWorkspaceAssets(r *http.Request, auth TokenAuth) (any, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx := r.Context()
	q := r.URL.Query()
	view := q.Get("view")
	t := workspaceTarget{q.Get("cluster"), q.Get("instance")}

	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, err
	}
	switch view {
	case "directory":
	case "targets", "manage":
		if !active || !isAdmin {
			return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
		}
	case "":
		allowed := false
		if active {
			if isAdmin {
				allowed = true
			} else {
				allowed, err = s.userHasGrantInContext(ctx, auth.UserID, t.Cluster, t.Instance)
				if err != nil {
					return nil, err
				}
			}
		}
		if !allowed {
			return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "当前账号无权使用该目标。"}
		}
	default:
		return nil, machineBadRequest("invalid_view", "未知的资产视图。")
	}

	if view == "targets" || view == "directory" {
		if !active {
			return map[string]any{"targets": []agentserver.TargetManifestTarget{}}, nil
		}
		cursor, err := s.Collection("targets").Find(
			ctx,
			bson.D{
				{Key: "kind", Value: "agent_status"},
				{Key: "agent.archived_at", Value: ""},
			},
			options.Find().SetSort(bson.D{
				{Key: "agent.cluster", Value: 1},
				{Key: "agent.instance", Value: 1},
			}),
		)
		if err != nil {
			return nil, err
		}
		defer cursor.Close(ctx)
		out := []agentserver.TargetManifestTarget{}
		for cursor.Next(ctx) {
			var doc mongoTargetAggregateDoc
			if err := cursor.Decode(&doc); err != nil {
				return nil, err
			}
			if !isAdmin {
				ok, gErr := s.userHasGrantInContext(ctx, auth.UserID, doc.Agent.Cluster, doc.Agent.Instance)
				if gErr != nil {
					return nil, gErr
				}
				if !ok {
					continue
				}
			}
			v := agentserver.TargetManifestTarget{
				Cluster:  doc.Agent.Cluster,
				Instance: doc.Agent.Instance,
				Mode:     doc.Agent.Mode,
			}
			if doc.Agent.KubernetesAvailable != nil {
				val := *doc.Agent.KubernetesAvailable
				v.KubernetesAvailable = &val
			}
			out = append(out, v)
		}
		if err := cursor.Err(); err != nil {
			return nil, err
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Cluster != out[j].Cluster {
				return out[i].Cluster < out[j].Cluster
			}
			return out[i].Instance < out[j].Instance
		})
		return map[string]any{"targets": out}, nil
	}

	if err := s.validateMongoWorkspaceTarget(ctx, t); err != nil {
		return nil, err
	}
	assets, err := s.buildMongoWorkspaceAssets(ctx, t, view == "manage")
	if err != nil {
		return nil, err
	}
	return map[string]any{"assets": assets}, nil
}

func (s *MongoGatewayStore) validateMongoWorkspaceTarget(ctx context.Context, t workspaceTarget) error {
	if !monitorID(t.Cluster) || !monitorID(t.Instance) {
		return machineBadRequest("invalid_target", "请选择具体的 Agent。")
	}
	count, err := s.Collection("targets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "agent_status"},
		{Key: "target.cluster", Value: t.Cluster},
		{Key: "target.instance", Value: t.Instance},
		{Key: "agent.archived_at", Value: ""},
	}, options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if count == 0 {
		return machineInventoryProblem{http.StatusNotFound, "target_not_registered", "目标未登记或已归档。"}
	}
	return nil
}

func (s *MongoGatewayStore) buildMongoWorkspaceAssets(ctx context.Context, t workspaceTarget, includeAll bool) ([]workspaceAsset, error) {
	assetsColl := s.Collection("assets")
	type assetKey struct {
		kind string
		id   string
	}
	assignedSet := map[assetKey]bool{}
	aCursor, err := assetsColl.Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_agent_asset"},
		{Key: "target.cluster", Value: t.Cluster},
		{Key: "target.instance", Value: t.Instance},
	})
	if err != nil {
		return nil, err
	}
	for aCursor.Next(ctx) {
		var doc mongoInventoryAgentAssetDoc
		if err := aCursor.Decode(&doc); err != nil {
			_ = aCursor.Close(ctx)
			return nil, err
		}
		assignedSet[assetKey{kind: doc.Asset.Kind, id: doc.Asset.AssetID}] = true
	}
	if err := aCursor.Err(); err != nil {
		_ = aCursor.Close(ctx)
		return nil, err
	}
	_ = aCursor.Close(ctx)

	var catalog []workspaceAsset

	// 1. Machines.
	mCursor, err := assetsColl.Find(ctx, bson.D{{Key: "kind", Value: "inventory_machine"}})
	if err != nil {
		return nil, err
	}
	for mCursor.Next(ctx) {
		var doc mongoInventoryMachineDoc
		if err := mCursor.Decode(&doc); err != nil {
			_ = mCursor.Close(ctx)
			return nil, err
		}
		linked := doc.Machine.Cluster == t.Cluster && doc.Machine.Instance == t.Instance
		assigned := assignedSet[assetKey{kind: "machine", id: doc.Machine.AssetID}]
		if includeAll || linked || assigned {
			catalog = append(catalog, workspaceAsset{
				Kind:     "machine",
				ID:       doc.Machine.AssetID,
				Name:     doc.Machine.Name,
				Address:  doc.Machine.Address,
				Linked:   linked,
				Assigned: assigned,
			})
		}
	}
	if err := mCursor.Err(); err != nil {
		_ = mCursor.Close(ctx)
		return nil, err
	}
	_ = mCursor.Close(ctx)

	// 2. Clusters (grouped by asset_id, min(name)).
	clusterName := map[string]string{}
	clusterLinked := map[string]bool{}
	csCursor, err := assetsColl.Find(ctx, bson.D{{Key: "kind", Value: "cluster_inventory_source"}})
	if err != nil {
		return nil, err
	}
	for csCursor.Next(ctx) {
		var doc mongoClusterSourceDoc
		if err := csCursor.Decode(&doc); err != nil {
			_ = csCursor.Close(ctx)
			return nil, err
		}
		if prev, ok := clusterName[doc.Source.AssetID]; !ok || doc.Source.Name < prev {
			clusterName[doc.Source.AssetID] = doc.Source.Name
		}
		srcCluster := firstNonEmpty(doc.Source.Cluster, doc.Target.Cluster)
		srcInstance := firstNonEmpty(doc.Source.Instance, doc.Target.Instance)
		if srcCluster == t.Cluster && srcInstance == t.Instance {
			clusterLinked[doc.Source.AssetID] = true
		}
	}
	if err := csCursor.Err(); err != nil {
		_ = csCursor.Close(ctx)
		return nil, err
	}
	_ = csCursor.Close(ctx)
	for id, name := range clusterName {
		linked := clusterLinked[id]
		assigned := assignedSet[assetKey{kind: "cluster", id: id}]
		if includeAll || linked || assigned {
			catalog = append(catalog, workspaceAsset{
				Kind:     "cluster",
				ID:       id,
				Name:     name,
				Linked:   linked,
				Assigned: assigned,
			})
		}
	}

	// 3. Systems (linked via deployments).
	systemLinked := map[string]bool{}
	dCursor, err := assetsColl.Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_business_deployment"},
		{Key: "target.cluster", Value: t.Cluster},
		{Key: "target.instance", Value: t.Instance},
	})
	if err != nil {
		return nil, err
	}
	for dCursor.Next(ctx) {
		var doc struct {
			Deployment mongoBusinessDeploymentRecord `bson:"deployment"`
		}
		if err := dCursor.Decode(&doc); err != nil {
			_ = dCursor.Close(ctx)
			return nil, err
		}
		systemLinked[doc.Deployment.AssetID] = true
	}
	if err := dCursor.Err(); err != nil {
		_ = dCursor.Close(ctx)
		return nil, err
	}
	_ = dCursor.Close(ctx)

	sCursor, err := assetsColl.Find(ctx, bson.D{{Key: "kind", Value: "inventory_business_system"}})
	if err != nil {
		return nil, err
	}
	for sCursor.Next(ctx) {
		var doc struct {
			System mongoBusinessSystemRecord `bson:"system"`
		}
		if err := sCursor.Decode(&doc); err != nil {
			_ = sCursor.Close(ctx)
			return nil, err
		}
		linked := systemLinked[doc.System.AssetID]
		assigned := assignedSet[assetKey{kind: "system", id: doc.System.AssetID}]
		if includeAll || linked || assigned {
			catalog = append(catalog, workspaceAsset{
				Kind:     "system",
				ID:       doc.System.AssetID,
				Name:     doc.System.Name,
				Linked:   linked,
				Assigned: assigned,
			})
		}
	}
	if err := sCursor.Err(); err != nil {
		_ = sCursor.Close(ctx)
		return nil, err
	}
	_ = sCursor.Close(ctx)

	if catalog == nil {
		catalog = []workspaceAsset{}
	}
	sort.Slice(catalog, func(i, j int) bool {
		if catalog[i].Kind != catalog[j].Kind {
			return catalog[i].Kind < catalog[j].Kind
		}
		return catalog[i].ID < catalog[j].ID
	})
	return catalog, nil
}

func (s *MongoGatewayStore) ChangeWorkspaceAsset(w http.ResponseWriter, r *http.Request, auth TokenAuth) (any, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	auditID, err := s.StartAudit(AuditEvent{Action: GatewayAction("inventory:asset:assign"), Session: "asset-scope"}.withAuth(auth))
	if err != nil {
		return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
	}

	err = s.WithTransaction(r.Context(), func(txCtx context.Context) error {
		active, isAdmin, _, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		if !active || !isAdmin {
			return machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
		}
		var req scopeChange
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.Assigned == nil || !monitorID(req.ID) || (req.Kind != "machine" && req.Kind != "system" && req.Kind != "cluster") {
			return machineBadRequest("invalid_assignment", "资产或分配参数无效。")
		}
		if e := s.validateMongoWorkspaceTarget(txCtx, req.workspaceTarget); e != nil {
			return e
		}
		assetsColl := s.Collection("assets")
		var filter bson.D
		switch req.Kind {
		case "machine":
			filter = bson.D{{Key: "kind", Value: "inventory_machine"}, {Key: "machine.asset_id", Value: req.ID}}
		case "cluster":
			filter = bson.D{{Key: "kind", Value: "cluster_inventory_source"}, {Key: "source.asset_id", Value: req.ID}}
		case "system":
			filter = bson.D{{Key: "kind", Value: "inventory_business_system"}, {Key: "system.asset_id", Value: req.ID}}
		}
		cnt, e := assetsColl.CountDocuments(txCtx, filter, options.Count().SetLimit(1))
		if e != nil {
			return e
		}
		if cnt == 0 {
			return machineInventoryProblem{http.StatusNotFound, "asset_not_found", "资产已不在台账中。"}
		}

		linkFilter := bson.D{
			{Key: "kind", Value: "inventory_agent_asset"},
			{Key: "asset.cluster", Value: req.Cluster},
			{Key: "asset.instance", Value: req.Instance},
			{Key: "asset.kind", Value: req.Kind},
			{Key: "asset.asset_id", Value: req.ID},
		}
		verb := "remove"
		if *req.Assigned {
			verb = "add"
			nowText := formatTime(time.Now().UTC())
			if _, e := assetsColl.UpdateOne(
				txCtx,
				linkFilter,
				bson.D{{Key: "$setOnInsert", Value: mongoInventoryAgentAssetDoc{
					ID:        "inventory_agent_asset:" + req.Cluster + "/" + req.Instance + ":" + req.Kind + ":" + req.ID,
					Kind:      "inventory_agent_asset",
					UpdatedAt: nowText,
					Target:    mongoResourceCatalogTarget{Cluster: req.Cluster, Instance: req.Instance},
					Asset: mongoInventoryAssetLinkRecord{
						Cluster:  req.Cluster,
						Instance: req.Instance,
						Kind:     req.Kind,
						AssetID:  req.ID,
					},
				}}},
				options.UpdateOne().SetUpsert(true),
			); e != nil {
				return e
			}
		} else {
			if _, e := assetsColl.DeleteMany(txCtx, linkFilter); e != nil {
				return e
			}
		}
		if e := s.finishAuditInContext(txCtx, auditID, AuditFinish{
			Status:         "success",
			Cluster:        req.Cluster,
			Instance:       req.Instance,
			CommandSummary: verb + " " + req.Kind + " asset_id=" + req.ID,
		}); e != nil {
			return e
		}
		return nil
	})
	if err != nil {
		p := publicInventoryProblem(err)
		status := "error"
		if p.status == http.StatusForbidden {
			status = "forbidden"
		}
		if auditErr := s.FinishAudit(auditID, AuditFinish{Status: status, Error: p.code}); auditErr != nil {
			return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
		}
		return nil, err
	}
	return map[string]bool{"saved": true}, nil
}
