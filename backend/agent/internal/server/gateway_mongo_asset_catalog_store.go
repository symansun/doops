package server

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var _ resourceCatalogStore = (*MongoGatewayStore)(nil)

type mongoResourceCatalogRecord struct {
	ID          string `bson:"id"`
	Kind        string `bson:"kind"`
	Cluster     string `bson:"cluster"`
	Instance    string `bson:"instance"`
	CreatedBy   string `bson:"created_by"`
	Name        string `bson:"name"`
	Environment string `bson:"environment"`
	DetailsJSON string `bson:"details_json"`
	IdentityKey string `bson:"identity_key"`
	Revision    int64  `bson:"revision"`
}

type mongoResourceCatalogTarget struct {
	Cluster  string `bson:"cluster"`
	Instance string `bson:"instance"`
}

type mongoResourceCatalogDoc struct {
	ID        string                     `bson:"_id,omitempty"`
	Kind      string                     `bson:"kind"`
	Status    string                     `bson:"status"`
	UpdatedAt string                     `bson:"updated_at"`
	Target    mongoResourceCatalogTarget `bson:"target"`
	Catalog   mongoResourceCatalogRecord `bson:"catalog"`
}

func (s *MongoGatewayStore) userHasGrantInContext(ctx context.Context, userID, cluster, instance string) (bool, error) {
	userID = strings.TrimSpace(userID)
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if userID == "" || cluster == "" || instance == "" {
		return false, nil
	}
	count, err := s.Collection("targets").CountDocuments(
		ctx,
		bson.D{
			{Key: "kind", Value: "grant"},
			{Key: "grant.user_id", Value: userID},
			{Key: "grant.cluster", Value: bson.D{{Key: "$in", Value: bson.A{"*", cluster}}}},
			{Key: "grant.instance", Value: bson.D{{Key: "$in", Value: bson.A{"*", instance}}}},
		},
		options.Count().SetLimit(1),
	)
	return count > 0, err
}

func (s *MongoGatewayStore) catalogRowVisible(ctx context.Context, active, isAdmin bool, userID string, rec mongoResourceCatalogRecord) (bool, error) {
	if !active {
		return false, nil
	}
	if rec.Cluster == "" {
		return rec.CreatedBy == userID, nil
	}
	if isAdmin {
		return true, nil
	}
	return s.userHasGrantInContext(ctx, userID, rec.Cluster, rec.Instance)
}

func (s *MongoGatewayStore) ListCatalogRows(
	ctx context.Context,
	auth TokenAuth,
	kind string,
	pluginSchema *SkillPluginCatalogSchema,
) ([]catalogRow, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, err
	}
	if !active {
		return []catalogRow{}, nil
	}
	cursor, err := s.Collection("assets").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "inventory_resource_catalog"},
			{Key: "catalog.kind", Value: kind},
		},
		options.Find().SetSort(bson.D{
			{Key: "catalog.name", Value: 1},
			{Key: "catalog.id", Value: 1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	out := []catalogRow{}
	for cursor.Next(ctx) {
		var doc mongoResourceCatalogDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		visible, err := s.catalogRowVisible(ctx, active, isAdmin, auth.UserID, doc.Catalog)
		if err != nil {
			return nil, err
		}
		if !visible {
			continue
		}
		stored, err := catalogStoredValuesFromJSON([]byte(doc.Catalog.DetailsJSON), doc.Catalog.Kind, pluginSchema)
		if err != nil {
			return nil, err
		}
		out = append(out, catalogRow{
			ID:          doc.Catalog.ID,
			Kind:        doc.Catalog.Kind,
			Name:        doc.Catalog.Name,
			Environment: doc.Catalog.Environment,
			Cluster:     doc.Catalog.Cluster,
			Instance:    doc.Catalog.Instance,
			Details:     stored.Details,
			Attributes:  stored.Attributes,
			Revision:    doc.Catalog.Revision,
		})
	}
	if err := cursor.Err(); err != nil {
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

func (s *MongoGatewayStore) MutateCatalogRow(
	ctx context.Context,
	auth TokenAuth,
	op string,
	row catalogRow,
	stored catalogStoredValues,
	identity string,
) error {
	if s == nil || s.database == nil {
		return errors.New("gateway_mongodb_store_uninitialized")
	}
	auditID, err := s.StartAudit(AuditEvent{Action: GatewayAction("asset:catalog:" + op), Session: "asset-catalog"}.withAuth(auth))
	if err != nil {
		return assetIssue(503, "audit_unavailable")
	}

	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		active, isAdmin, _, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		if !active {
			return assetIssue(403, "inventory_forbidden")
		}
		assets := s.Collection("assets")
		if op != "create" {
			var doc mongoResourceCatalogDoc
			e = assets.FindOne(txCtx, bson.D{
				{Key: "kind", Value: "inventory_resource_catalog"},
				{Key: "catalog.id", Value: row.ID},
				{Key: "catalog.kind", Value: row.Kind},
				{Key: "catalog.revision", Value: row.Revision},
			}).Decode(&doc)
			if errors.Is(e, mongo.ErrNoDocuments) {
				return assetIssue(409, "record_conflict")
			}
			if e != nil {
				return e
			}
			visible, e := s.catalogRowVisible(txCtx, active, isAdmin, auth.UserID, doc.Catalog)
			if e != nil {
				return e
			}
			if !visible {
				return assetIssue(409, "record_conflict")
			}
			if !isAdmin && doc.Catalog.CreatedBy != auth.UserID {
				return assetIssue(403, "inventory_forbidden")
			}
			if op == "delete" {
				_, e = assets.DeleteOne(txCtx, bson.D{
					{Key: "kind", Value: "inventory_resource_catalog"},
					{Key: "catalog.id", Value: row.ID},
				})
				return e
			}
			if doc.Catalog.Cluster != "" && (doc.Catalog.Cluster != row.Cluster || doc.Catalog.Instance != row.Instance) {
				return assetIssue(409, "asset_target_immutable")
			}
		}

		if row.Cluster != "" {
			if !active {
				return assetIssue(403, "inventory_forbidden")
			}
			targetExists, e := s.Collection("targets").CountDocuments(
				txCtx,
				bson.D{
					{Key: "kind", Value: "agent_status"},
					{Key: "target.cluster", Value: row.Cluster},
					{Key: "target.instance", Value: row.Instance},
				},
				options.Count().SetLimit(1),
			)
			if e != nil {
				return e
			}
			allowed := false
			if targetExists > 0 {
				if isAdmin {
					allowed = true
				} else {
					allowed, e = s.userHasGrantInContext(txCtx, auth.UserID, row.Cluster, row.Instance)
					if e != nil {
						return e
					}
				}
			}
			if !allowed {
				return assetIssue(403, "inventory_forbidden")
			}
		}

		detailsBytes, _ := json.Marshal(catalogStoredValuesMap(stored))
		nowText := formatTime(time.Now().UTC())
		status := "pending"
		if row.Cluster != "" {
			status = "bound"
		}
		if op == "create" {
			doc := mongoResourceCatalogDoc{
				ID:        "inventory_resource_catalog:" + row.ID,
				Kind:      "inventory_resource_catalog",
				Status:    status,
				UpdatedAt: nowText,
				Target: mongoResourceCatalogTarget{
					Cluster:  row.Cluster,
					Instance: row.Instance,
				},
				Catalog: mongoResourceCatalogRecord{
					ID:          row.ID,
					Kind:        row.Kind,
					Cluster:     row.Cluster,
					Instance:    row.Instance,
					CreatedBy:   auth.UserID,
					Name:        row.Name,
					Environment: row.Environment,
					DetailsJSON: string(detailsBytes),
					IdentityKey: identity,
					Revision:    1,
				},
			}
			if _, e = assets.InsertOne(txCtx, doc); e != nil {
				if mongo.IsDuplicateKeyError(e) {
					return assetIssue(409, "asset_identity_exists")
				}
				return e
			}
		} else {
			res, e := assets.UpdateOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "inventory_resource_catalog"},
					{Key: "catalog.id", Value: row.ID},
				},
				bson.D{
					{Key: "$set", Value: bson.D{
						{Key: "status", Value: status},
						{Key: "updated_at", Value: nowText},
						{Key: "target.cluster", Value: row.Cluster},
						{Key: "target.instance", Value: row.Instance},
						{Key: "catalog.cluster", Value: row.Cluster},
						{Key: "catalog.instance", Value: row.Instance},
						{Key: "catalog.name", Value: row.Name},
						{Key: "catalog.environment", Value: row.Environment},
						{Key: "catalog.details_json", Value: string(detailsBytes)},
						{Key: "catalog.identity_key", Value: identity},
					}},
					{Key: "$inc", Value: bson.D{{Key: "catalog.revision", Value: int64(1)}}},
				},
			)
			if e != nil {
				if mongo.IsDuplicateKeyError(e) {
					return assetIssue(409, "asset_identity_exists")
				}
				return e
			}
			if res.MatchedCount != 1 {
				return assetIssue(409, "asset_identity_exists")
			}
		}

		if e = s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success"}); e != nil {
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

func (s *MongoGatewayStore) QueryCatalogDetailsForTarget(
	ctx context.Context,
	cluster, instance string,
	kinds []string,
) (map[string][]map[string]string, error) {
	if s == nil || s.database == nil || len(kinds) == 0 {
		return nil, nil
	}
	kindArr := make(bson.A, 0, len(kinds))
	for _, k := range kinds {
		kindArr = append(kindArr, k)
	}
	cursor, err := s.Collection("assets").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "inventory_resource_catalog"},
			{Key: "catalog.cluster", Value: cluster},
			{Key: "catalog.instance", Value: instance},
			{Key: "catalog.kind", Value: bson.D{{Key: "$in", Value: kindArr}}},
		},
		options.Find().
			SetSort(bson.D{
				{Key: "catalog.kind", Value: 1},
				{Key: "catalog.id", Value: 1},
			}).
			SetLimit(160),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	detailsByKind := make(map[string][]map[string]string, len(kinds))
	for cursor.Next(ctx) {
		var doc mongoResourceCatalogDoc
		if cursor.Decode(&doc) != nil {
			continue
		}
		var rawObj map[string]any
		if json.Unmarshal([]byte(doc.Catalog.DetailsJSON), &rawObj) != nil {
			continue
		}
		d := make(map[string]string, len(rawObj))
		for k, v := range rawObj {
			if str, ok := v.(string); ok {
				d[k] = str
			}
		}
		detailsByKind[doc.Catalog.Kind] = append(detailsByKind[doc.Catalog.Kind], d)
	}
	return detailsByKind, cursor.Err()
}
