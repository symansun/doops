package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var (
	_ clusterInventoryStore  = (*MongoGatewayStore)(nil)
	_ clusterProfileStore    = (*MongoGatewayStore)(nil)
	_ businessInventoryStore = (*MongoGatewayStore)(nil)
	_ nodeLinkStore          = (*MongoGatewayStore)(nil)
)

type mongoClusterProfileRecord struct {
	AssetID     string `bson:"asset_id"`
	Name        string `bson:"name"`
	Environment string `bson:"environment"`
	Contact     string `bson:"contact"`
	CreatedBy   string `bson:"created_by"`
	Revision    int64  `bson:"revision"`
}

type mongoClusterProfileDoc struct {
	ID        string                    `bson:"_id,omitempty"`
	Kind      string                    `bson:"kind"`
	Status    string                    `bson:"status"`
	UpdatedAt string                    `bson:"updated_at"`
	Profile   mongoClusterProfileRecord `bson:"profile"`
}

type mongoBusinessSystemDoc struct {
	ID        string                    `bson:"_id,omitempty"`
	Kind      string                    `bson:"kind"`
	Status    string                    `bson:"status"`
	UpdatedAt string                    `bson:"updated_at"`
	System    mongoBusinessSystemDetail `bson:"system"`
}

type mongoBusinessSystemDetail struct {
	AssetID  string                     `bson:"asset_id"`
	Name     string                     `bson:"name"`
	Owner    string                     `bson:"owner"`
	Active   bool                       `bson:"active"`
	Revision int64                      `bson:"revision"`
	Websites []inventoryBusinessWebsite `bson:"websites,omitempty"`
}

type mongoBusinessDeploymentDetail struct {
	AssetID      string `bson:"asset_id"`
	Cluster      string `bson:"cluster"`
	Instance     string `bson:"instance"`
	Namespace    string `bson:"namespace"`
	Application  string `bson:"application"`
	DatabaseName string `bson:"database_name"`
	VerifiedAt   string `bson:"verified_at"`
	VerifiedBy   string `bson:"verified_by"`
}

type mongoBusinessDeploymentDoc struct {
	ID         string                        `bson:"_id,omitempty"`
	Kind       string                        `bson:"kind"`
	Status     string                        `bson:"status"`
	UpdatedAt  string                        `bson:"updated_at"`
	Target     mongoResourceCatalogTarget    `bson:"target"`
	Deployment mongoBusinessDeploymentDetail `bson:"deployment"`
}

type mongoNodeLinkRecord struct {
	Cluster   string `bson:"cluster"`
	Instance  string `bson:"instance"`
	NodeName  string `bson:"node_name"`
	MachineID string `bson:"machine_id"`
}

type mongoNodeLinkDoc struct {
	ID        string                     `bson:"_id,omitempty"`
	Kind      string                     `bson:"kind"`
	UpdatedAt string                     `bson:"updated_at"`
	Target    mongoResourceCatalogTarget `bson:"target"`
	Link      mongoNodeLinkRecord        `bson:"link"`
}

func (s *MongoGatewayStore) authorizeMongoInventory(ctx context.Context, auth TokenAuth, req inventoryRequest) error {
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return err
	}
	if !active || ((req.Action == "import" || req.Action == "attach") && !isAdmin) {
		return inventoryFailure{403, "inventory_forbidden"}
	}
	allowed := isAdmin
	if !allowed {
		allowed, err = s.userHasGrantInContext(ctx, auth.UserID, req.Cluster, req.Instance)
		if err != nil {
			return err
		}
	}
	if !allowed {
		return inventoryFailure{403, "inventory_forbidden"}
	}
	if req.Action == "attach" {
		assets := s.Collection("assets")
		profileCount, err := assets.CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "inventory_cluster_profile"},
			{Key: "profile.asset_id", Value: req.AssetID},
			{Key: "profile.name", Value: req.Name},
			{Key: "profile.created_by", Value: auth.UserID},
		}, options.Count().SetLimit(1))
		if err != nil {
			return err
		}
		if profileCount == 0 {
			return inventoryFailure{409, "cluster_identity_conflict"}
		}
		srcCount, err := assets.CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "cluster_inventory_source"},
			{Key: "$or", Value: bson.A{
				bson.D{{Key: "source.asset_id", Value: req.AssetID}},
				bson.D{{Key: "target.cluster", Value: req.Cluster}, {Key: "target.instance", Value: req.Instance}},
			}},
		}, options.Count().SetLimit(1))
		if err != nil {
			return err
		}
		if srcCount > 0 {
			return inventoryFailure{409, "cluster_identity_conflict"}
		}
	}
	return nil
}

func (s *MongoGatewayStore) ListInventoryClusters(ctx context.Context, auth TokenAuth) ([]inventoryCluster, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, err
	}
	if !active {
		return []inventoryCluster{}, nil
	}
	statuses, err := s.loadMongoAgentStatusesMap(ctx)
	if err != nil {
		return nil, err
	}
	assets := s.Collection("assets")

	nsByTarget := map[string][]inventoryNamespace{}
	nsCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "cluster_inventory_namespace"}})
	if err != nil {
		return nil, err
	}
	for nsCursor.Next(ctx) {
		var doc mongoClusterNamespaceDoc
		if err := nsCursor.Decode(&doc); err != nil {
			_ = nsCursor.Close(ctx)
			return nil, err
		}
		c := firstNonEmpty(doc.Namespace.Cluster, doc.Target.Cluster)
		inst := firstNonEmpty(doc.Namespace.Instance, doc.Target.Instance)
		key := c + "\x00" + inst
		nsByTarget[key] = append(nsByTarget[key], inventoryNamespace{
			Name:                doc.Namespace.Name,
			UID:                 doc.Namespace.UID,
			Scope:               doc.Namespace.Scope,
			VerifiedAt:          doc.Namespace.VerifiedAt,
			VerifiedBy:          doc.Namespace.VerifiedBy,
			NamespaceObservedAt: doc.Namespace.NamespaceObservedAt,
			PodsListedAt:        doc.Namespace.PodsListedAt,
		})
	}
	if err := nsCursor.Err(); err != nil {
		_ = nsCursor.Close(ctx)
		return nil, err
	}
	_ = nsCursor.Close(ctx)

	srcCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "cluster_inventory_source"}})
	if err != nil {
		return nil, err
	}
	defer srcCursor.Close(ctx)

	var clusters []inventoryCluster
	for srcCursor.Next(ctx) {
		var doc mongoClusterSourceDoc
		if err := srcCursor.Decode(&doc); err != nil {
			return nil, err
		}
		c := firstNonEmpty(doc.Source.Cluster, doc.Target.Cluster)
		inst := firstNonEmpty(doc.Source.Instance, doc.Target.Instance)
		if !isAdmin {
			allowed, gErr := s.userHasGrantInContext(ctx, auth.UserID, c, inst)
			if gErr != nil {
				return nil, gErr
			}
			if !allowed {
				continue
			}
		}
		status := "offline"
		if st, ok := statuses[c+"\x00"+inst]; ok && st.Status != "" {
			status = st.Status
		}
		nss := nsByTarget[c+"\x00"+inst]
		if nss == nil {
			nss = []inventoryNamespace{}
		}
		sort.Slice(nss, func(i, j int) bool { return nss[i].Name < nss[j].Name })
		clusters = append(clusters, inventoryCluster{
			AssetID:    doc.Source.AssetID,
			Name:       doc.Source.Name,
			Cluster:    c,
			Instance:   inst,
			Status:     status,
			Scope:      doc.Source.Scope,
			VerifiedAt: doc.Source.VerifiedAt,
			VerifiedBy: doc.Source.VerifiedBy,
			Namespaces: nss,
		})
	}
	if err := srcCursor.Err(); err != nil {
		return nil, err
	}
	if clusters == nil {
		clusters = []inventoryCluster{}
	}
	sort.Slice(clusters, func(i, j int) bool {
		if clusters[i].AssetID != clusters[j].AssetID {
			return clusters[i].AssetID < clusters[j].AssetID
		}
		if clusters[i].Cluster != clusters[j].Cluster {
			return clusters[i].Cluster < clusters[j].Cluster
		}
		return clusters[i].Instance < clusters[j].Instance
	})
	return clusters, nil
}

func (s *MongoGatewayStore) AuthorizeClusterImport(ctx context.Context, auth TokenAuth, req inventoryRequest) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	return s.authorizeMongoInventory(ctx, auth, req)
}

func (s *MongoGatewayStore) CommitClusterImport(
	ctx context.Context,
	auth TokenAuth,
	req inventoryRequest,
	agentGeneration uint64,
	namespaces []inventoryNamespace,
	auditID int64,
) (inventoryCluster, error) {
	scope := "list_namespaces"
	if req.Namespace != "" {
		scope = "list_pods"
	}
	row := inventoryCluster{
		AssetID: req.AssetID, Name: req.Name, Cluster: req.Cluster, Instance: req.Instance,
		Scope: scope, VerifiedBy: auth.UserID, Status: "online",
	}
	if s == nil || s.database == nil {
		return row, errors.New("gateway_mongodb_store_uninitialized")
	}
	err := s.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := s.authorizeMongoInventory(txCtx, auth, req); err != nil {
			return err
		}
		onlineCount, err := s.Collection("targets").CountDocuments(txCtx, bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: req.Cluster},
			{Key: "target.instance", Value: req.Instance},
			{Key: "agent.status", Value: "online"},
			{Key: "agent.generation", Value: agentGeneration},
		}, options.Count().SetLimit(1))
		if err != nil {
			return err
		}
		if onlineCount == 0 {
			return inventoryFailure{503, "target_connection_changed"}
		}

		row.VerifiedAt = formatTime(time.Now())
		copied := make([]inventoryNamespace, len(namespaces))
		copy(copied, namespaces)
		for i := range copied {
			copied[i].Scope, copied[i].VerifiedAt, copied[i].VerifiedBy = row.Scope, row.VerifiedAt, row.VerifiedBy
			if row.Scope == "list_namespaces" {
				copied[i].NamespaceObservedAt = row.VerifiedAt
			} else {
				copied[i].PodsListedAt = row.VerifiedAt
			}
		}
		row.Namespaces = copied

		if req.Action == "import" || req.Action == "attach" {
			if err := s.saveMongoInventoryObservation(txCtx, row); err != nil {
				return err
			}
		}
		if err := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success"}); err != nil {
			return err
		}
		return nil
	})
	return row, err
}

func (s *MongoGatewayStore) saveMongoInventoryObservation(ctx context.Context, row inventoryCluster) error {
	systemUID := ""
	for _, ns := range row.Namespaces {
		if ns.Name == "kube-system" {
			systemUID = ns.UID
		}
	}
	assets := s.Collection("assets")
	cursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "cluster_inventory_source"}})
	if err != nil {
		return err
	}
	var existingSource *mongoClusterSourceDoc
	for cursor.Next(ctx) {
		var doc mongoClusterSourceDoc
		if err := cursor.Decode(&doc); err != nil {
			_ = cursor.Close(ctx)
			return err
		}
		c := firstNonEmpty(doc.Source.Cluster, doc.Target.Cluster)
		inst := firstNonEmpty(doc.Source.Instance, doc.Target.Instance)
		if c == row.Cluster && inst == row.Instance {
			if doc.Source.AssetID != row.AssetID {
				_ = cursor.Close(ctx)
				return inventoryFailure{409, "cluster_identity_conflict"}
			}
			cp := doc
			existingSource = &cp
		}
		if doc.Source.AssetID == row.AssetID &&
			(doc.Source.Name != row.Name || (doc.Source.KubeSystemUID != "" && systemUID != "" && doc.Source.KubeSystemUID != systemUID)) {
			_ = cursor.Close(ctx)
			return inventoryFailure{409, "cluster_identity_conflict"}
		}
	}
	if err := cursor.Err(); err != nil {
		_ = cursor.Close(ctx)
		return err
	}
	_ = cursor.Close(ctx)

	uid := systemUID
	if uid == "" && existingSource != nil {
		uid = existingSource.Source.KubeSystemUID
	}
	srcDoc := mongoClusterSourceDoc{
		ID:        "cluster_inventory_source:" + row.Cluster + "/" + row.Instance,
		Kind:      "cluster_inventory_source",
		Status:    "verified",
		UpdatedAt: row.VerifiedAt,
		Target:    mongoResourceCatalogTarget{Cluster: row.Cluster, Instance: row.Instance},
		Source: mongoClusterInventorySourceRecord{
			Cluster:       row.Cluster,
			Instance:      row.Instance,
			AssetID:       row.AssetID,
			Name:          row.Name,
			KubeSystemUID: uid,
			VerifiedAt:    row.VerifiedAt,
			VerifiedBy:    row.VerifiedBy,
			Scope:         row.Scope,
		},
	}
	if _, err := assets.ReplaceOne(
		ctx,
		bson.D{
			{Key: "kind", Value: "cluster_inventory_source"},
			{Key: "target.cluster", Value: row.Cluster},
			{Key: "target.instance", Value: row.Instance},
		},
		srcDoc,
		options.Replace().SetUpsert(true),
	); err != nil {
		return err
	}

	existingNS := map[string]mongoClusterInventoryNamespaceRecord{}
	nsCursor, err := assets.Find(ctx, bson.D{
		{Key: "kind", Value: "cluster_inventory_namespace"},
		{Key: "target.cluster", Value: row.Cluster},
		{Key: "target.instance", Value: row.Instance},
	})
	if err != nil {
		return err
	}
	for nsCursor.Next(ctx) {
		var doc mongoClusterNamespaceDoc
		if err := nsCursor.Decode(&doc); err != nil {
			_ = nsCursor.Close(ctx)
			return err
		}
		existingNS[doc.Namespace.Name] = doc.Namespace
	}
	if err := nsCursor.Err(); err != nil {
		_ = nsCursor.Close(ctx)
		return err
	}
	_ = nsCursor.Close(ctx)

	if row.Scope == "list_namespaces" {
		if len(row.Namespaces) == 0 {
			if _, err := assets.DeleteMany(ctx, bson.D{
				{Key: "kind", Value: "cluster_inventory_namespace"},
				{Key: "target.cluster", Value: row.Cluster},
				{Key: "target.instance", Value: row.Instance},
			}); err != nil {
				return err
			}
		} else {
			keep := make(bson.A, 0, len(row.Namespaces))
			for _, ns := range row.Namespaces {
				keep = append(keep, ns.Name)
			}
			if _, err := assets.DeleteMany(ctx, bson.D{
				{Key: "kind", Value: "cluster_inventory_namespace"},
				{Key: "target.cluster", Value: row.Cluster},
				{Key: "target.instance", Value: row.Instance},
				{Key: "namespace.name", Value: bson.D{{Key: "$nin", Value: keep}}},
			}); err != nil {
				return err
			}
		}
	}

	if len(row.Namespaces) > 0 {
		models := make([]mongo.WriteModel, 0, len(row.Namespaces))
		for _, ns := range row.Namespaces {
			prev := existingNS[ns.Name]
			mergedUID := firstNonEmpty(ns.UID, prev.UID)
			mergedObsAt := firstNonEmpty(ns.NamespaceObservedAt, prev.NamespaceObservedAt)
			mergedPodsAt := firstNonEmpty(ns.PodsListedAt, prev.PodsListedAt)
			if ns.UID != "" && prev.UID != "" && ns.UID != prev.UID {
				mergedPodsAt = ""
			}
			nsDoc := mongoClusterNamespaceDoc{
				ID:        "cluster_inventory_namespace:" + row.Cluster + "/" + row.Instance + ":" + ns.Name,
				Kind:      "cluster_inventory_namespace",
				Status:    "verified",
				UpdatedAt: row.VerifiedAt,
				Target:    mongoResourceCatalogTarget{Cluster: row.Cluster, Instance: row.Instance},
				Namespace: mongoClusterInventoryNamespaceRecord{
					Cluster:             row.Cluster,
					Instance:            row.Instance,
					Name:                ns.Name,
					UID:                 mergedUID,
					NamespaceObservedAt: mergedObsAt,
					PodsListedAt:        mergedPodsAt,
					VerifiedAt:          ns.VerifiedAt,
					VerifiedBy:          ns.VerifiedBy,
					Scope:               ns.Scope,
				},
			}
			models = append(models, mongo.NewReplaceOneModel().
				SetFilter(bson.D{
					{Key: "kind", Value: "cluster_inventory_namespace"},
					{Key: "target.cluster", Value: row.Cluster},
					{Key: "target.instance", Value: row.Instance},
					{Key: "namespace.name", Value: ns.Name},
				}).
				SetReplacement(nsDoc).
				SetUpsert(true))
		}
		if _, err := assets.BulkWrite(ctx, models); err != nil {
			return err
		}
	}
	return nil
}

func (s *MongoGatewayStore) ListClusterProfiles(ctx context.Context, auth TokenAuth) ([]clusterProfile, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, err
	}
	if !active {
		return []clusterProfile{}, nil
	}
	assets := s.Collection("assets")
	hasSources := map[string]bool{}
	visibleSources := map[string]bool{}
	srcCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "cluster_inventory_source"}})
	if err != nil {
		return nil, err
	}
	for srcCursor.Next(ctx) {
		var doc mongoClusterSourceDoc
		if err := srcCursor.Decode(&doc); err != nil {
			_ = srcCursor.Close(ctx)
			return nil, err
		}
		hasSources[doc.Source.AssetID] = true
		c := firstNonEmpty(doc.Source.Cluster, doc.Target.Cluster)
		inst := firstNonEmpty(doc.Source.Instance, doc.Target.Instance)
		if isAdmin {
			visibleSources[doc.Source.AssetID] = true
		} else {
			allowed, gErr := s.userHasGrantInContext(ctx, auth.UserID, c, inst)
			if gErr != nil {
				_ = srcCursor.Close(ctx)
				return nil, gErr
			}
			if allowed {
				visibleSources[doc.Source.AssetID] = true
			}
		}
	}
	if err := srcCursor.Err(); err != nil {
		_ = srcCursor.Close(ctx)
		return nil, err
	}
	_ = srcCursor.Close(ctx)

	pCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "inventory_cluster_profile"}})
	if err != nil {
		return nil, err
	}
	defer pCursor.Close(ctx)

	out := []clusterProfile{}
	for pCursor.Next(ctx) {
		var doc mongoClusterProfileDoc
		if err := pCursor.Decode(&doc); err != nil {
			return nil, err
		}
		p := doc.Profile
		visible := (!hasSources[p.AssetID] && p.CreatedBy == auth.UserID) || visibleSources[p.AssetID]
		if !visible {
			continue
		}
		out = append(out, clusterProfile{
			ID:          p.AssetID,
			Name:        p.Name,
			Environment: p.Environment,
			Contact:     p.Contact,
			Revision:    p.Revision,
		})
	}
	if err := pCursor.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (s *MongoGatewayStore) MutateClusterProfile(
	ctx context.Context,
	auth TokenAuth,
	op string,
	profile clusterProfile,
	cluster, instance, verified string,
) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	auditID, err := s.StartAudit(AuditEvent{Action: GatewayAction("cluster_profile:" + op), Session: "asset-catalog"}.withAuth(auth))
	if err != nil {
		return assetIssue(503, "audit_unavailable")
	}

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		active, isAdmin, _, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		if !active || !isAdmin {
			return assetIssue(403, "inventory_forbidden")
		}
		assets := s.Collection("assets")
		nowText := formatTime(time.Now().UTC())
		if op == "create" {
			doc := mongoClusterProfileDoc{
				ID:        "inventory_cluster_profile:" + profile.ID,
				Kind:      "inventory_cluster_profile",
				Status:    "active",
				UpdatedAt: nowText,
				Profile: mongoClusterProfileRecord{
					AssetID:     profile.ID,
					Name:        profile.Name,
					Environment: profile.Environment,
					Contact:     profile.Contact,
					CreatedBy:   auth.UserID,
					Revision:    1,
				},
			}
			if _, e := assets.InsertOne(txCtx, doc); e != nil {
				return e
			}
			if e := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success"}); e != nil {
				return assetIssue(503, "audit_unavailable")
			}
			return nil
		}

		srcCursor, e := assets.Find(txCtx, bson.D{
			{Key: "kind", Value: "cluster_inventory_source"},
			{Key: "source.asset_id", Value: profile.ID},
		})
		if e != nil {
			return e
		}
		count := 0
		outside := false
		for srcCursor.Next(txCtx) {
			var doc mongoClusterSourceDoc
			if e = srcCursor.Decode(&doc); e != nil {
				_ = srcCursor.Close(txCtx)
				return e
			}
			count++
			c := firstNonEmpty(doc.Source.Cluster, doc.Target.Cluster)
			inst := firstNonEmpty(doc.Source.Instance, doc.Target.Instance)
			allowed := false
			if active {
				if isAdmin {
					allowed = true
				} else {
					allowed, e = s.userHasGrantInContext(txCtx, auth.UserID, c, inst)
					if e != nil {
						_ = srcCursor.Close(txCtx)
						return e
					}
				}
			}
			if !allowed {
				outside = true
			}
		}
		if e = srcCursor.Err(); e != nil {
			_ = srcCursor.Close(txCtx)
			return e
		}
		_ = srcCursor.Close(txCtx)
		if outside {
			return assetIssue(403, "inventory_forbidden")
		}

		var profDoc mongoClusterProfileDoc
		var rev int64
		var owner string
		pErr := assets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "inventory_cluster_profile"},
			{Key: "profile.asset_id", Value: profile.ID},
		}).Decode(&profDoc)
		if pErr == nil {
			rev = profDoc.Profile.Revision
			owner = profDoc.Profile.CreatedBy
		} else if !errors.Is(pErr, mongo.ErrNoDocuments) {
			return pErr
		}
		if rev != profile.Revision || count == 0 && (owner == "" || owner != auth.UserID) {
			return assetIssue(409, "record_conflict")
		}

		switch op {
		case "update":
			nextRev := rev + 1
			createdBy := firstNonEmpty(owner, auth.UserID)
			doc := mongoClusterProfileDoc{
				ID:        "inventory_cluster_profile:" + profile.ID,
				Kind:      "inventory_cluster_profile",
				Status:    "active",
				UpdatedAt: nowText,
				Profile: mongoClusterProfileRecord{
					AssetID:     profile.ID,
					Name:        profile.Name,
					Environment: profile.Environment,
					Contact:     profile.Contact,
					CreatedBy:   createdBy,
					Revision:    nextRev,
				},
			}
			if _, e = assets.ReplaceOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "inventory_cluster_profile"},
					{Key: "profile.asset_id", Value: profile.ID},
				},
				doc,
				options.Replace().SetUpsert(true),
			); e != nil {
				return e
			}
			if _, e = assets.UpdateMany(
				txCtx,
				bson.D{
					{Key: "kind", Value: "cluster_inventory_source"},
					{Key: "source.asset_id", Value: profile.ID},
				},
				bson.D{{Key: "$set", Value: bson.D{
					{Key: "source.name", Value: profile.Name},
					{Key: "updated_at", Value: nowText},
				}}},
			); e != nil {
				return e
			}
		case "delete":
			if count != 0 {
				return assetIssue(409, "asset_has_sources")
			}
			if _, e = assets.DeleteOne(txCtx, bson.D{
				{Key: "kind", Value: "inventory_cluster_profile"},
				{Key: "profile.asset_id", Value: profile.ID},
			}); e != nil {
				return e
			}
		case "unlink":
			if !monitorID(cluster) || !monitorID(instance) || verified == "" {
				return assetIssue(400, "invalid_record")
			}
			if e = s.authorizeMongoInventory(txCtx, auth, inventoryRequest{Action: "import", Cluster: cluster, Instance: instance}); e != nil {
				if _, ok := e.(inventoryFailure); ok {
					return assetIssue(403, "inventory_forbidden")
				}
				return e
			}
			var srcDoc mongoClusterSourceDoc
			if e = assets.FindOne(txCtx, bson.D{
				{Key: "kind", Value: "cluster_inventory_source"},
				{Key: "source.asset_id", Value: profile.ID},
				{Key: "target.cluster", Value: cluster},
				{Key: "target.instance", Value: instance},
				{Key: "source.verified_at", Value: verified},
			}).Decode(&srcDoc); errors.Is(e, mongo.ErrNoDocuments) {
				return assetIssue(409, "record_conflict")
			} else if e != nil {
				return e
			}
			inUse, e := s.clusterSourceInUse(txCtx, cluster, instance, profile.ID)
			if e != nil {
				return e
			}
			if inUse {
				return assetIssue(409, "cluster_source_in_use")
			}
			if count == 1 && owner == "" {
				if _, e = assets.InsertOne(txCtx, mongoClusterProfileDoc{
					ID:        "inventory_cluster_profile:" + profile.ID,
					Kind:      "inventory_cluster_profile",
					Status:    "active",
					UpdatedAt: nowText,
					Profile: mongoClusterProfileRecord{
						AssetID:   profile.ID,
						Name:      srcDoc.Source.Name,
						CreatedBy: auth.UserID,
						Revision:  1,
					},
				}); e != nil {
					return e
				}
			}
			if _, e = assets.DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: "cluster_inventory_namespace"},
				{Key: "target.cluster", Value: cluster},
				{Key: "target.instance", Value: instance},
			}); e != nil {
				return e
			}
			if _, e = assets.DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: "cluster_inventory_source"},
				{Key: "target.cluster", Value: cluster},
				{Key: "target.instance", Value: instance},
			}); e != nil {
				return e
			}
		default:
			return assetIssue(400, "invalid_record")
		}

		if e := s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success"}); e != nil {
			return assetIssue(503, "audit_unavailable")
		}
		return nil
	})
	if err != nil {
		if finErr := s.FinishAudit(auditID, AuditFinish{Status: "error", Error: "catalog_change_rejected"}); finErr != nil {
			return assetIssue(503, "audit_unavailable")
		}
	}
	return err
}

func (s *MongoGatewayStore) clusterSourceInUse(ctx context.Context, cluster, instance, assetID string) (bool, error) {
	cnt, err := s.Collection("assets").CountDocuments(ctx, bson.D{
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "kind", Value: "inventory_node_link"}, {Key: "target.cluster", Value: cluster}, {Key: "target.instance", Value: instance}},
			bson.D{{Key: "kind", Value: "inventory_business_deployment"}, {Key: "target.cluster", Value: cluster}, {Key: "target.instance", Value: instance}},
			bson.D{{Key: "kind", Value: "inventory_agent_asset"}, {Key: "asset.kind", Value: "cluster"}, {Key: "asset.asset_id", Value: assetID}},
		}},
	}, options.Count().SetLimit(1))
	return cnt > 0, err
}

func (s *MongoGatewayStore) ListBusinessInventory(ctx context.Context, auth TokenAuth) ([]inventoryBusinessSystem, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, err
	}
	if !active {
		return []inventoryBusinessSystem{}, nil
	}
	assets := s.Collection("assets")

	depsBySystem := map[string][]inventoryBusinessDeployment{}
	dCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "inventory_business_deployment"}})
	if err != nil {
		return nil, err
	}
	for dCursor.Next(ctx) {
		var doc mongoBusinessDeploymentDoc
		if err := dCursor.Decode(&doc); err != nil {
			_ = dCursor.Close(ctx)
			return nil, err
		}
		if !isAdmin {
			allowed, gErr := s.userHasGrantInContext(ctx, auth.UserID, doc.Deployment.Cluster, doc.Deployment.Instance)
			if gErr != nil {
				_ = dCursor.Close(ctx)
				return nil, gErr
			}
			if !allowed {
				continue
			}
		}
		depsBySystem[doc.Deployment.AssetID] = append(depsBySystem[doc.Deployment.AssetID], inventoryBusinessDeployment{
			Cluster:     doc.Deployment.Cluster,
			Instance:    doc.Deployment.Instance,
			Namespace:   doc.Deployment.Namespace,
			Application: doc.Deployment.Application,
			Database:    doc.Deployment.DatabaseName,
			VerifiedAt:  doc.Deployment.VerifiedAt,
		})
	}
	if err := dCursor.Err(); err != nil {
		_ = dCursor.Close(ctx)
		return nil, err
	}
	_ = dCursor.Close(ctx)

	sCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "inventory_business_system"}})
	if err != nil {
		return nil, err
	}
	defer sCursor.Close(ctx)

	targetGrantCache := map[[2]string]bool{}
	systems := []inventoryBusinessSystem{}
	for sCursor.Next(ctx) {
		var doc mongoBusinessSystemDoc
		if err := sCursor.Decode(&doc); err != nil {
			return nil, err
		}
		deps := depsBySystem[doc.System.AssetID]
		if deps == nil {
			deps = []inventoryBusinessDeployment{}
		}
		websites := doc.System.Websites
		if websites == nil {
			websites = []inventoryBusinessWebsite{}
		}
		if !isAdmin {
			visibleSites := make([]inventoryBusinessWebsite, 0, len(websites))
			for _, w := range websites {
				if w.Cluster == "" || w.Instance == "" {
					continue
				}
				key := [2]string{w.Cluster, w.Instance}
				allowed, ok := targetGrantCache[key]
				if !ok {
					allowed, err = s.userHasGrantInContext(ctx, auth.UserID, w.Cluster, w.Instance)
					if err != nil {
						return nil, err
					}
					targetGrantCache[key] = allowed
				}
				if allowed {
					visibleSites = append(visibleSites, w)
				}
			}
			websites = visibleSites
			if len(deps) == 0 && len(websites) == 0 {
				continue
			}
		}
		sort.Slice(deps, func(i, j int) bool {
			a, b := deps[i], deps[j]
			if a.Cluster != b.Cluster {
				return a.Cluster < b.Cluster
			}
			if a.Instance != b.Instance {
				return a.Instance < b.Instance
			}
			if a.Namespace != b.Namespace {
				return a.Namespace < b.Namespace
			}
			if a.Application != b.Application {
				return a.Application < b.Application
			}
			return a.Database < b.Database
		})
		systems = append(systems, inventoryBusinessSystem{
			AssetID:     doc.System.AssetID,
			Name:        doc.System.Name,
			Owner:       doc.System.Owner,
			Active:      doc.System.Active,
			Revision:    doc.System.Revision,
			Deployments: deps,
			Websites:    websites,
		})
	}
	if err := sCursor.Err(); err != nil {
		return nil, err
	}
	sort.Slice(systems, func(i, j int) bool { return systems[i].AssetID < systems[j].AssetID })
	return systems, nil
}

func (s *MongoGatewayStore) PostBusinessInventory(ctx context.Context, auth TokenAuth, req businessInventoryRequest, parseErr error) (any, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	action := "request"
	if req.Action == "create" || req.Action == "update" || req.Action == "delete" || req.Action == "batch_set_active" {
		action = req.Action
	}
	event := AuditEvent{Action: GatewayAction("inventory:system:" + action), Session: "business-inventory-" + agentserver.RandomHex(10)}.withAuth(auth)
	targetAssetID := req.AssetID
	if req.System != nil && agentserver.SafeMachineID(req.System.AssetID) {
		targetAssetID = req.System.AssetID
	}
	if agentserver.SafeMachineID(targetAssetID) {
		event.CommandSummary = "asset_id=" + targetAssetID
	} else if req.Action == "batch_set_active" && len(req.AssetIDs) > 0 && agentserver.SafeMachineID(req.AssetIDs[0]) {
		event.CommandSummary = fmt.Sprintf("batch_count=%d first=%s", len(req.AssetIDs), req.AssetIDs[0])
	}
	auditFailure := machineInventoryProblem{503, "audit_unavailable", "审计暂不可用"}
	auditID, err := s.StartAudit(event)
	if err != nil {
		return nil, auditFailure
	}

	var revision int64
	var batchResult map[string]any
	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		active, isAdmin, _, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		if !active || !isAdmin {
			return machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
		}
		if parseErr != nil {
			return parseErr
		}
		assets := s.Collection("assets")
		if req.Action == "batch_set_active" {
			ids, normErr := normalizeBatchMachineIDs(req.AssetIDs, "batch_set_active")
			if normErr != nil {
				return normErr
			}
			now := time.Now().UTC().Format(time.RFC3339)
			updatedIDs := make([]string, 0, len(ids))
			unchanged := 0
			missingIDs := []string{}
			for _, id := range ids {
				var existingDoc mongoBusinessSystemDoc
				findErr := assets.FindOne(txCtx, bson.D{
					{Key: "kind", Value: "inventory_business_system"},
					{Key: "system.asset_id", Value: id},
				}).Decode(&existingDoc)
				if errors.Is(findErr, mongo.ErrNoDocuments) {
					missingIDs = append(missingIDs, id)
					continue
				}
				if findErr != nil {
					return findErr
				}
				if existingDoc.System.Active == *req.Active {
					unchanged++
					continue
				}
				if _, updErr := assets.UpdateOne(txCtx, bson.D{
					{Key: "kind", Value: "inventory_business_system"},
					{Key: "system.asset_id", Value: id},
				}, bson.D{
					{Key: "$set", Value: bson.D{
						{Key: "system.active", Value: *req.Active},
						{Key: "updated_at", Value: now},
					}},
					{Key: "$inc", Value: bson.D{{Key: "system.revision", Value: 1}}},
				}); updErr != nil {
					return updErr
				}
				updatedIDs = append(updatedIDs, id)
			}
			if e := s.finishAuditInContext(txCtx, auditID, AuditFinish{
				Status:         "success",
				CommandSummary: fmt.Sprintf("active=%t updated=%d unchanged=%d missing=%d", *req.Active, len(updatedIDs), unchanged, len(missingIDs)),
			}); e != nil {
				return auditFailure
			}
			batchResult = map[string]any{
				"active":      *req.Active,
				"updated":     len(updatedIDs),
				"unchanged":   unchanged,
				"asset_ids":   updatedIDs,
				"missing_ids": missingIDs,
			}
			return nil
		}
		if req.Action == "delete" {
			var existingDoc mongoBusinessSystemDoc
			findErr := assets.FindOne(txCtx, bson.D{
				{Key: "kind", Value: "inventory_business_system"},
				{Key: "system.asset_id", Value: req.AssetID},
			}).Decode(&existingDoc)
			if errors.Is(findErr, mongo.ErrNoDocuments) {
				return machineInventoryProblem{404, "system_not_found", "业务系统不存在"}
			}
			if findErr != nil {
				return findErr
			}
			if existingDoc.System.Revision != *req.ExpectedRevision {
				return machineInventoryProblem{409, "revision_conflict", "系统已被修改，请重新读取后再删除"}
			}
			if _, e := assets.DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: "inventory_business_deployment"},
				{Key: "deployment.asset_id", Value: req.AssetID},
			}); e != nil {
				return e
			}
			if _, e := assets.DeleteMany(txCtx, bson.D{
				{Key: "kind", Value: "inventory_agent_asset"},
				{Key: "asset.kind", Value: "system"},
				{Key: "asset.asset_id", Value: req.AssetID},
			}); e != nil {
				return e
			}
			if _, e := assets.DeleteOne(txCtx, bson.D{
				{Key: "kind", Value: "inventory_business_system"},
				{Key: "system.asset_id", Value: req.AssetID},
			}); e != nil {
				return e
			}
			if e := s.finishAuditInContext(txCtx, auditID, AuditFinish{
				Status:         "success",
				CommandSummary: fmt.Sprintf("asset_id=%s deleted=true", req.AssetID),
			}); e != nil {
				return auditFailure
			}
			return nil
		}

		in := *req.System
		if e := in.validateAndNormalize(); e != nil {
			return e
		}
		var existingDoc mongoBusinessSystemDoc
		findErr := assets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "inventory_business_system"},
			{Key: "system.asset_id", Value: in.AssetID},
		}).Decode(&existingDoc)
		if findErr != nil && !errors.Is(findErr, mongo.ErrNoDocuments) {
			return findErr
		}
		switch {
		case req.ExpectedRevision == nil && findErr == nil:
			return machineInventoryProblem{409, "asset_id_exists", "该系统编号已登记"}
		case req.ExpectedRevision != nil && errors.Is(findErr, mongo.ErrNoDocuments):
			return machineInventoryProblem{404, "system_not_found", "业务系统不存在"}
		case req.ExpectedRevision != nil && existingDoc.System.Revision != *req.ExpectedRevision:
			return machineInventoryProblem{409, "revision_conflict", "系统已被修改，请重新读取后再编辑"}
		}
		for _, w := range in.Websites {
			if w.Cluster == "" {
				continue
			}
			cnt, cErr := s.Collection("targets").CountDocuments(txCtx, bson.D{
				{Key: "kind", Value: "agent_status"},
				{Key: "target.cluster", Value: w.Cluster},
				{Key: "target.instance", Value: w.Instance},
				{Key: "agent.archived_at", Value: ""},
			}, options.Count().SetLimit(1))
			if cErr != nil {
				return cErr
			}
			if cnt == 0 {
				return machineBadRequest("target_not_registered", "网站归属目标必须是已登记且未归档的 Agent 目标")
			}
		}

		nextRev := int64(1)
		if findErr == nil {
			nextRev = existingDoc.System.Revision + 1
		}
		nowText := formatTime(time.Now().UTC())
		sysDoc := mongoBusinessSystemDoc{
			ID:        "inventory_business_system:" + in.AssetID,
			Kind:      "inventory_business_system",
			Status:    "active",
			UpdatedAt: nowText,
			System: mongoBusinessSystemDetail{
				AssetID:  in.AssetID,
				Name:     in.Name,
				Owner:    in.Owner,
				Active:   *in.Active,
				Revision: nextRev,
				Websites: in.Websites,
			},
		}
		if _, e := assets.ReplaceOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "inventory_business_system"},
				{Key: "system.asset_id", Value: in.AssetID},
			},
			sysDoc,
			options.Replace().SetUpsert(true),
		); e != nil {
			return e
		}

		if in.Deployments != nil {
			if e := s.replaceMongoBusinessDeployments(txCtx, in.AssetID, auth.UserID, in.Deployments); e != nil {
				return e
			}
		}
		if e := s.finishAuditInContext(txCtx, auditID, AuditFinish{
			Status:         "success",
			CommandSummary: fmt.Sprintf("asset_id=%s revision=%d relation_source=manual", in.AssetID, nextRev),
		}); e != nil {
			return auditFailure
		}
		revision = nextRev
		return nil
	})
	if err != nil {
		p := businessProblem(err)
		status := "error"
		if p.status == 403 {
			status = "forbidden"
		}
		if finErr := s.FinishAudit(auditID, AuditFinish{Status: status, Error: p.code}); finErr != nil {
			return nil, auditFailure
		}
		return nil, p
	}
	if req.Action == "batch_set_active" {
		return batchResult, nil
	}
	if req.Action == "delete" {
		return map[string]any{"asset_id": targetAssetID, "deleted": true}, nil
	}
	return map[string]any{"asset_id": targetAssetID, "revision": revision}, nil
}

func mongoBusinessDeploymentID(assetID string, d inventoryBusinessDeployment) string {
	return "inventory_business_deployment:" + assetID + ":" + d.Cluster + "/" + d.Instance + ":" + d.Namespace + ":" + d.Application + ":" + d.Database
}

func (s *MongoGatewayStore) replaceMongoBusinessDeployments(ctx context.Context, assetID, actor string, deployments []inventoryBusinessDeployment) error {
	assets := s.Collection("assets")
	cursor, err := assets.Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_business_deployment"},
		{Key: "deployment.asset_id", Value: assetID},
	})
	if err != nil {
		return err
	}
	existing := map[inventoryBusinessDeployment]mongoBusinessDeploymentDoc{}
	for cursor.Next(ctx) {
		var doc mongoBusinessDeploymentDoc
		if err := cursor.Decode(&doc); err != nil {
			_ = cursor.Close(ctx)
			return err
		}
		k := inventoryBusinessDeployment{
			Cluster:     doc.Deployment.Cluster,
			Instance:    doc.Deployment.Instance,
			Namespace:   doc.Deployment.Namespace,
			Application: doc.Deployment.Application,
			Database:    doc.Deployment.DatabaseName,
		}
		existing[k] = doc
	}
	if err := cursor.Err(); err != nil {
		_ = cursor.Close(ctx)
		return err
	}
	_ = cursor.Close(ctx)

	desired := map[inventoryBusinessDeployment]bool{}
	verifiedAt := formatTime(time.Now().UTC())
	for _, d := range deployments {
		if desired[d] {
			continue
		}
		desired[d] = true
		if _, ok := existing[d]; ok {
			continue
		}
		cnt, err := s.Collection("targets").CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: d.Cluster},
			{Key: "target.instance", Value: d.Instance},
			{Key: "agent.archived_at", Value: ""},
		}, options.Count().SetLimit(1))
		if err != nil {
			return err
		}
		if cnt == 0 {
			return machineBadRequest("target_not_registered", "部署来源必须是已登记且未归档的 Agent 目标")
		}
		doc := mongoBusinessDeploymentDoc{
			ID:        mongoBusinessDeploymentID(assetID, d),
			Kind:      "inventory_business_deployment",
			Status:    "verified",
			UpdatedAt: verifiedAt,
			Target:    mongoResourceCatalogTarget{Cluster: d.Cluster, Instance: d.Instance},
			Deployment: mongoBusinessDeploymentDetail{
				AssetID:      assetID,
				Cluster:      d.Cluster,
				Instance:     d.Instance,
				Namespace:    d.Namespace,
				Application:  d.Application,
				DatabaseName: d.Database,
				VerifiedAt:   verifiedAt,
				VerifiedBy:   actor,
			},
		}
		if _, err := assets.InsertOne(ctx, doc); err != nil {
			return err
		}
	}
	for k := range existing {
		if !desired[k] {
			if _, err := assets.DeleteMany(ctx, bson.D{
				{Key: "kind", Value: "inventory_business_deployment"},
				{Key: "deployment.asset_id", Value: assetID},
				{Key: "deployment.cluster", Value: k.Cluster},
				{Key: "deployment.instance", Value: k.Instance},
				{Key: "deployment.namespace", Value: k.Namespace},
				{Key: "deployment.application", Value: k.Application},
				{Key: "deployment.database_name", Value: k.Database},
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *MongoGatewayStore) ListNodeLinks(ctx context.Context, auth TokenAuth) ([]inventoryNodeLink, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, err
	}
	if !active {
		return []inventoryNodeLink{}, nil
	}
	assets := s.Collection("assets")

	sources := map[string]mongoClusterInventorySourceRecord{}
	srcCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "cluster_inventory_source"}})
	if err != nil {
		return nil, err
	}
	for srcCursor.Next(ctx) {
		var doc mongoClusterSourceDoc
		if err := srcCursor.Decode(&doc); err != nil {
			_ = srcCursor.Close(ctx)
			return nil, err
		}
		c := firstNonEmpty(doc.Source.Cluster, doc.Target.Cluster)
		inst := firstNonEmpty(doc.Source.Instance, doc.Target.Instance)
		sources[c+"\x00"+inst] = doc.Source
	}
	if err := srcCursor.Err(); err != nil {
		_ = srcCursor.Close(ctx)
		return nil, err
	}
	_ = srcCursor.Close(ctx)

	machines := map[string]mongoMachineAssetRecord{}
	mCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "inventory_machine"}})
	if err != nil {
		return nil, err
	}
	for mCursor.Next(ctx) {
		var doc mongoInventoryMachineDoc
		if err := mCursor.Decode(&doc); err != nil {
			_ = mCursor.Close(ctx)
			return nil, err
		}
		machines[doc.Machine.AssetID] = doc.Machine
	}
	if err := mCursor.Err(); err != nil {
		_ = mCursor.Close(ctx)
		return nil, err
	}
	_ = mCursor.Close(ctx)

	lCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "inventory_node_link"}})
	if err != nil {
		return nil, err
	}
	defer lCursor.Close(ctx)

	links := []inventoryNodeLink{}
	for lCursor.Next(ctx) {
		var doc mongoNodeLinkDoc
		if err := lCursor.Decode(&doc); err != nil {
			return nil, err
		}
		src, ok := sources[doc.Link.Cluster+"\x00"+doc.Link.Instance]
		if !ok {
			continue
		}
		m, ok := machines[doc.Link.MachineID]
		if !ok {
			continue
		}
		if !isAdmin {
			srcOK, err := s.userHasGrantInContext(ctx, auth.UserID, doc.Link.Cluster, doc.Link.Instance)
			if err != nil {
				return nil, err
			}
			if !srcOK || m.Cluster == "" || m.Instance == "" {
				continue
			}
			mOK, err := s.userHasGrantInContext(ctx, auth.UserID, m.Cluster, m.Instance)
			if err != nil {
				return nil, err
			}
			if !mOK {
				continue
			}
		}
		links = append(links, inventoryNodeLink{
			nodeLinkKey: nodeLinkKey{
				AssetID:   src.AssetID,
				Cluster:   doc.Link.Cluster,
				Instance:  doc.Link.Instance,
				NodeName:  doc.Link.NodeName,
				MachineID: doc.Link.MachineID,
			},
			Source: "manual",
		})
	}
	if err := lCursor.Err(); err != nil {
		return nil, err
	}
	sort.Slice(links, func(i, j int) bool {
		a, b := links[i], links[j]
		if a.AssetID != b.AssetID {
			return a.AssetID < b.AssetID
		}
		if a.Cluster != b.Cluster {
			return a.Cluster < b.Cluster
		}
		if a.Instance != b.Instance {
			return a.Instance < b.Instance
		}
		return a.NodeName < b.NodeName
	})
	return links, nil
}

func (s *MongoGatewayStore) ChangeNodeLink(ctx context.Context, auth TokenAuth, req nodeLinkRequest, valid bool) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	event := AuditEvent{Session: "node-links-" + agentserver.RandomHex(10), Action: "inventory:node:request"}.withAuth(auth)
	if valid {
		event.Action = GatewayAction("inventory:node:" + req.Action)
		event.Cluster, event.Instance = req.Cluster, req.Instance
		event.CommandSummary = fmt.Sprintf("asset_id=%s machine_id=%s node_name=%s source=manual", req.AssetID, req.MachineID, req.NodeName)
	}
	id, err := s.StartAudit(event)
	if err != nil {
		return machineInventoryProblem{503, "audit_unavailable", "audit unavailable"}
	}

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		active, isAdmin, _, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		if !active || !isAdmin {
			return machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
		}
		if !valid {
			return machineBadRequest("invalid_node_link", "expected bind or unbind, exact asset_id, cluster, instance, machine_id and a valid node_name")
		}
		assets := s.Collection("assets")
		srcCount, e := assets.CountDocuments(txCtx, bson.D{
			{Key: "kind", Value: "cluster_inventory_source"},
			{Key: "target.cluster", Value: req.Cluster},
			{Key: "target.instance", Value: req.Instance},
			{Key: "source.asset_id", Value: req.AssetID},
		}, options.Count().SetLimit(1))
		if e != nil {
			return e
		}
		machCount, e := assets.CountDocuments(txCtx, bson.D{
			{Key: "kind", Value: "inventory_machine"},
			{Key: "machine.asset_id", Value: req.MachineID},
		}, options.Count().SetLimit(1))
		if e != nil {
			return e
		}
		if srcCount == 0 || machCount == 0 {
			return machineInventoryProblem{404, "asset_not_found", "machine or imported cluster source not found"}
		}

		if req.Action == "unbind" {
			res, e := assets.DeleteOne(txCtx, bson.D{
				{Key: "kind", Value: "inventory_node_link"},
				{Key: "target.cluster", Value: req.Cluster},
				{Key: "target.instance", Value: req.Instance},
				{Key: "link.node_name", Value: req.NodeName},
				{Key: "link.machine_id", Value: req.MachineID},
			})
			if e != nil {
				return e
			}
			if res.DeletedCount != 1 {
				return machineInventoryProblem{404, "node_link_not_found", "exact node link not found"}
			}
		} else {
			doc := mongoNodeLinkDoc{
				ID:        "inventory_node_link:" + req.Cluster + "/" + req.Instance + ":" + req.NodeName,
				Kind:      "inventory_node_link",
				UpdatedAt: formatTime(time.Now().UTC()),
				Target:    mongoResourceCatalogTarget{Cluster: req.Cluster, Instance: req.Instance},
				Link: mongoNodeLinkRecord{
					Cluster:   req.Cluster,
					Instance:  req.Instance,
					NodeName:  req.NodeName,
					MachineID: req.MachineID,
				},
			}
			if _, e := assets.InsertOne(txCtx, doc); e != nil {
				if mongo.IsDuplicateKeyError(e) {
					return machineInventoryProblem{409, "node_link_conflict", "node name already bound on this source"}
				}
				return e
			}
		}

		if e := s.finishAuditInContext(txCtx, id, AuditFinish{Status: "success"}); e != nil {
			return machineInventoryProblem{503, "audit_unavailable", "audit unavailable"}
		}
		return nil
	})
	if err != nil {
		p := nodeLinkProblem(err)
		status := "error"
		if p.status == http.StatusForbidden {
			status = "forbidden"
		}
		if finErr := s.FinishAudit(id, AuditFinish{Status: status, Error: p.message}); finErr != nil {
			return machineInventoryProblem{503, "audit_unavailable", "audit unavailable"}
		}
		return p
	}
	return nil
}

func queryMongoBusinessWebsiteDetailsForTarget(ctx context.Context, s *MongoGatewayStore, cluster, instance string) ([]map[string]string, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	cursor, err := s.Collection("assets").Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_business_system"},
		{Key: "system.active", Value: true},
	})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var out []map[string]string
	for cursor.Next(ctx) {
		var doc mongoBusinessSystemDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		for _, w := range doc.System.Websites {
			if strings.TrimSpace(w.Cluster) != cluster || strings.TrimSpace(w.Instance) != instance {
				continue
			}
			out = append(out, map[string]string{
				"scheme": w.Scheme,
				"domain": w.Domain,
				"path":   w.Path,
			})
		}
	}
	return out, cursor.Err()
}

func migrateMongoCatalogWebsitesToBusinessSystems(ctx context.Context, s *MongoGatewayStore) error {
	if s == nil || s.database == nil {
		return nil
	}
	assets := s.Collection("assets")
	cursor, err := assets.Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_resource_catalog"},
		{Key: "catalog.kind", Value: "website"},
	}, options.Find().SetSort(bson.D{{Key: "catalog.id", Value: 1}}))
	if err != nil {
		return err
	}
	var legacy []mongoResourceCatalogDoc
	for cursor.Next(ctx) {
		var doc mongoResourceCatalogDoc
		if err := cursor.Decode(&doc); err != nil {
			_ = cursor.Close(ctx)
			return err
		}
		legacy = append(legacy, doc)
	}
	if err := cursor.Err(); err != nil {
		_ = cursor.Close(ctx)
		return err
	}
	_ = cursor.Close(ctx)
	if len(legacy) == 0 {
		return nil
	}

	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		usedIDs := map[string]bool{}
		sysByID := map[string]mongoBusinessSystemDoc{}
		sCursor, err := assets.Find(txCtx, bson.D{{Key: "kind", Value: "inventory_business_system"}})
		if err != nil {
			return err
		}
		for sCursor.Next(txCtx) {
			var doc mongoBusinessSystemDoc
			if err := sCursor.Decode(&doc); err != nil {
				_ = sCursor.Close(txCtx)
				return err
			}
			usedIDs[doc.System.AssetID] = true
			sysByID[doc.System.AssetID] = doc
		}
		if err := sCursor.Err(); err != nil {
			_ = sCursor.Close(txCtx)
			return err
		}
		_ = sCursor.Close(txCtx)

		nowText := formatTime(time.Now().UTC())
		for _, r := range legacy {
			var rawObj map[string]any
			details := map[string]string{}
			if json.Unmarshal([]byte(r.Catalog.DetailsJSON), &rawObj) == nil {
				for k, v := range rawObj {
					if sv, ok := v.(string); ok {
						details[k] = sv
					}
				}
			}
			site := buildBusinessWebsiteFromLegacyCatalog(r.Catalog.Name, r.Catalog.Environment, r.Catalog.Cluster, r.Catalog.Instance, details)
			if agentserver.CatalogHost(site.Domain) {
				sysID := strings.TrimSpace(details["system_id"])
				owner := strings.TrimSpace(r.Catalog.CreatedBy)
				if owner == "" || !agentserver.InventoryMetadata(owner) {
					owner = "admin"
				}
				sysName := strings.TrimSpace(r.Catalog.Name)
				if sysName == "" || !agentserver.InventoryMetadata(sysName) {
					sysName = site.Domain
				}
				if sysID != "" && agentserver.SafeMachineID(sysID) && usedIDs[sysID] {
					existing := sysByID[sysID]
					merged, changed := appendUniqueBusinessWebsite(existing.System.Websites, site)
					if changed {
						existing.UpdatedAt = nowText
						existing.System.Revision++
						existing.System.Websites = merged
						if _, err := assets.ReplaceOne(txCtx, bson.D{
							{Key: "kind", Value: "inventory_business_system"},
							{Key: "system.asset_id", Value: sysID},
						}, existing); err != nil {
							return err
						}
						sysByID[sysID] = existing
					}
				} else {
					newID := sysID
					if newID == "" || !agentserver.SafeMachineID(newID) || usedIDs[newID] {
						newID = legacyMigratedSiteAssetID(site.Domain, r.Catalog.ID, usedIDs)
					}
					usedIDs[newID] = true
					sysDoc := mongoBusinessSystemDoc{
						ID:        "inventory_business_system:" + newID,
						Kind:      "inventory_business_system",
						Status:    "active",
						UpdatedAt: nowText,
						System: mongoBusinessSystemDetail{
							AssetID:  newID,
							Name:     sysName,
							Owner:    owner,
							Active:   true,
							Revision: 1,
							Websites: []inventoryBusinessWebsite{site},
						},
					}
					if _, err := assets.InsertOne(txCtx, sysDoc); err != nil {
						return err
					}
					sysByID[newID] = sysDoc
				}
			}
			if _, err := assets.DeleteOne(txCtx, bson.D{
				{Key: "kind", Value: "inventory_resource_catalog"},
				{Key: "catalog.kind", Value: "website"},
				{Key: "catalog.id", Value: r.Catalog.ID},
			}); err != nil {
				return err
			}
		}
		return nil
	})
}
