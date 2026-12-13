package server

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var _ agentResourceSyncStore = (*MongoGatewayStore)(nil)

type mongoAgentResourceStateRecord struct {
	Mode                string `bson:"mode,omitempty"`
	KubernetesAvailable *bool  `bson:"kubernetes_available,omitempty"`
	Supported           bool   `bson:"supported"`
	ManifestRevision    uint64 `bson:"manifest_revision"`
	ManifestHash        string `bson:"manifest_hash"`
	GeneratedAt         string `bson:"generated_at"`
	ConnectionAt        string `bson:"connection_at"`
	ObservationHash     string `bson:"observation_hash"`
	LastObservedAt      string `bson:"last_observed_at"`
	AppliedRevision     uint64 `bson:"applied_revision"`
}

type mongoAgentResourceStateDoc struct {
	ID        any                           `bson:"_id,omitempty"`
	Kind      string                        `bson:"kind"`
	Status    string                        `bson:"status"`
	UpdatedAt string                        `bson:"updated_at"`
	Target    mongoResourceCatalogTarget    `bson:"target"`
	State     mongoAgentResourceStateRecord `bson:"state"`
}

type mongoAgentObservationRecord struct {
	Kind        string `bson:"kind"`
	Key         string `bson:"key"`
	DetailsJSON string `bson:"details_json"`
	FirstSeen   string `bson:"first_seen"`
	LastSeen    string `bson:"last_seen"`
	Generation  uint64 `bson:"generation"`
	Misses      int    `bson:"misses"`
}

type mongoAgentObservationDoc struct {
	ID        any                         `bson:"_id,omitempty"`
	Kind      string                      `bson:"kind"`
	UpdatedAt string                      `bson:"updated_at"`
	Target    mongoResourceCatalogTarget  `bson:"target"`
	Obs       mongoAgentObservationRecord `bson:"obs"`
}

type mongoClusterInventorySourceRecord struct {
	Cluster       string `bson:"cluster"`
	Instance      string `bson:"instance"`
	AssetID       string `bson:"asset_id"`
	Name          string `bson:"name"`
	KubeSystemUID string `bson:"kube_system_uid"`
	VerifiedAt    string `bson:"verified_at"`
	VerifiedBy    string `bson:"verified_by"`
	Scope         string `bson:"scope"`
}

type mongoClusterInventoryNamespaceRecord struct {
	Cluster             string `bson:"cluster"`
	Instance            string `bson:"instance"`
	Name                string `bson:"name"`
	UID                 string `bson:"uid"`
	NamespaceObservedAt string `bson:"namespace_observed_at"`
	PodsListedAt        string `bson:"pods_listed_at"`
	VerifiedAt          string `bson:"verified_at"`
	VerifiedBy          string `bson:"verified_by"`
	Scope               string `bson:"scope"`
}

type mongoInventoryAssetLinkRecord struct {
	Cluster  string `bson:"cluster"`
	Instance string `bson:"instance"`
	Kind     string `bson:"kind"`
	AssetID  string `bson:"asset_id"`
}

type mongoMachineDiagnosticBindingRecord struct {
	AssetID    string `bson:"asset_id"`
	Cluster    string `bson:"cluster"`
	Instance   string `bson:"instance"`
	HostSHA256 string `bson:"host_sha256"`
}

type mongoBusinessSystemRecord struct {
	AssetID  string                     `bson:"asset_id"`
	Name     string                     `bson:"name"`
	Owner    string                     `bson:"owner"`
	Active   bool                       `bson:"active"`
	Websites []inventoryBusinessWebsite `bson:"websites,omitempty"`
}

type mongoBusinessDeploymentRecord struct {
	AssetID      string `bson:"asset_id"`
	Cluster      string `bson:"cluster"`
	Instance     string `bson:"instance"`
	Namespace    string `bson:"namespace"`
	Application  string `bson:"application"`
	DatabaseName string `bson:"database_name"`
}

type mongoClusterSourceDoc struct {
	ID        any                               `bson:"_id,omitempty"`
	Kind      string                            `bson:"kind"`
	Status    string                            `bson:"status"`
	UpdatedAt string                            `bson:"updated_at"`
	Target    mongoResourceCatalogTarget        `bson:"target"`
	Source    mongoClusterInventorySourceRecord `bson:"source"`
}

type mongoClusterNamespaceDoc struct {
	ID        any                                  `bson:"_id,omitempty"`
	Kind      string                               `bson:"kind"`
	Status    string                               `bson:"status"`
	UpdatedAt string                               `bson:"updated_at"`
	Target    mongoResourceCatalogTarget           `bson:"target"`
	Namespace mongoClusterInventoryNamespaceRecord `bson:"namespace"`
}

func (s *MongoGatewayStore) AgentResourceSyncReady(context.Context) bool {
	return s != nil && s.database != nil
}

func (s *MongoGatewayStore) ReconcileAgentResources(
	ctx context.Context,
	agent *GatewayAgent,
	snapshot *agentResourceSnapshot,
	digest string,
) (targetManifestStatus, error) {
	if s == nil || s.database == nil {
		return targetManifestStatus{}, errResourceSyncMigration
	}
	return s.targetResourceMongoTransaction(ctx, agent.Cluster, agent.Instance, agent, snapshot, digest)
}

func (s *MongoGatewayStore) ReadTargetManifest(ctx context.Context, cluster, instance string) (targetManifestStatus, error) {
	if s == nil || s.database == nil {
		return targetManifestStatus{}, errResourceSyncMigration
	}
	return s.targetResourceMongoTransaction(ctx, cluster, instance, nil, nil, "")
}

func (s *MongoGatewayStore) targetResourceMongoTransaction(
	ctx context.Context,
	cluster, instance string,
	agent *GatewayAgent,
	snapshot *agentResourceSnapshot,
	digest string,
) (targetManifestStatus, error) {
	var result targetManifestStatus
	threshold, err := observationMissThreshold()
	if err != nil {
		return result, err
	}
	err = s.WithTransaction(ctx, func(txCtx context.Context) error {
		result = targetManifestStatus{}
		m := &result.Manifest
		m.Target = targetManifestTarget{Cluster: cluster, Instance: instance}

		var agentDoc mongoTargetAggregateDoc
		findErr := s.Collection("targets").FindOne(txCtx, bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "agent.archived_at", Value: ""},
		}).Decode(&agentDoc)
		if errors.Is(findErr, mongo.ErrNoDocuments) {
			return ErrAgentStatusNotFound
		}
		if findErr != nil {
			return findErr
		}
		result.Online = agentDoc.Agent.Status == "online"
		generation := agentDoc.Agent.Generation
		connected := agentDoc.Agent.ConnectedAt
		m.Target.Mode = agentDoc.Agent.Mode
		var available *bool
		if agentDoc.Agent.KubernetesAvailable != nil {
			val := *agentDoc.Agent.KubernetesAvailable
			available = &val
		}

		if agent != nil && (!result.Online || generation != agent.Generation || connected != formatTime(agent.ConnectedAt.UTC())) {
			return errResourceSyncDisconnected
		}

		now := formatTime(time.Now().UTC())
		assets := s.Collection("assets")
		stateFilter := bson.D{
			{Key: "kind", Value: "agent_resource_state"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		}
		if _, err := assets.UpdateOne(
			txCtx,
			stateFilter,
			bson.D{{Key: "$setOnInsert", Value: bson.D{
				{Key: "_id", Value: "agent_resource_state:" + cluster + "/" + instance},
				{Key: "kind", Value: "agent_resource_state"},
				{Key: "status", Value: "connected"},
				{Key: "updated_at", Value: now},
				{Key: "target", Value: bson.D{{Key: "cluster", Value: cluster}, {Key: "instance", Value: instance}}},
			}}},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			return err
		}

		if snapshot != nil {
			if agent == nil || !snapshot.valid() || agentResourceDigest(*snapshot) != digest {
				return errors.New("invalid_agent_observations")
			}
			if err := s.storeMongoObservationEpoch(txCtx, cluster, instance, generation, *snapshot, now, threshold); err != nil {
				return err
			}
			if _, err := assets.UpdateOne(txCtx, stateFilter, bson.D{{Key: "$set", Value: bson.D{
				{Key: "updated_at", Value: now},
				{Key: "state.mode", Value: snapshot.Mode},
				{Key: "state.kubernetes_available", Value: snapshot.KubernetesAvailable},
				{Key: "state.supported", Value: true},
				{Key: "state.observation_hash", Value: digest},
				{Key: "state.last_observed_at", Value: now},
				{Key: "state.connection_at", Value: connected},
			}}}); err != nil {
				return err
			}
			if m.Target.Mode != snapshot.Mode || available == nil || *available != snapshot.KubernetesAvailable {
				if _, err := s.Collection("targets").UpdateOne(
					txCtx,
					bson.D{
						{Key: "kind", Value: "agent_status"},
						{Key: "target.cluster", Value: cluster},
						{Key: "target.instance", Value: instance},
						{Key: "agent.generation", Value: generation},
						{Key: "agent.connected_at", Value: connected},
					},
					bson.D{{Key: "$set", Value: bson.D{
						{Key: "agent.mode", Value: snapshot.Mode},
						{Key: "agent.kubernetes_available", Value: snapshot.KubernetesAvailable},
						{Key: "updated_at", Value: now},
					}}},
				); err != nil {
					return err
				}
				m.Target.Mode = snapshot.Mode
				val := snapshot.KubernetesAvailable
				available = &val
			}
		}

		var stateDoc mongoAgentResourceStateDoc
		if err := assets.FindOne(txCtx, stateFilter).Decode(&stateDoc); err != nil {
			return err
		}
		result.Supported = stateDoc.State.Supported
		m.Revision = stateDoc.State.ManifestRevision
		oldDigest := stateDoc.State.ManifestHash
		m.GeneratedAt = stateDoc.State.GeneratedAt
		result.LastObservedAt = stateDoc.State.LastObservedAt
		result.AppliedRevision = stateDoc.State.AppliedRevision
		if stateDoc.State.ConnectionAt != connected {
			result.Supported = false
			result.AppliedRevision = 0
			result.LastObservedAt = ""
		}
		if available != nil {
			val := *available
			m.Target.KubernetesAvailable = &val
		}

		declared, err := s.declaredAgentResourcesMongo(txCtx, cluster, instance)
		if err != nil {
			return err
		}
		var observed []agentObservationRow
		if result.Supported {
			observed, err = s.readMongoAgentObservations(txCtx, cluster, instance)
			if err != nil {
				return err
			}
		}
		m.Resources = mergeAgentResources(cluster, declared, observed, threshold)
		m.Counts = make(map[string]int)
		for _, r := range m.Resources {
			m.Counts[r.Kind]++
		}
		if err = boundTargetManifest(m); err != nil {
			return err
		}
		m.Digest = m.contentDigest()
		if m.Digest != oldDigest {
			m.Revision++
			m.GeneratedAt = now
			if _, err := assets.UpdateOne(txCtx, stateFilter, bson.D{{Key: "$set", Value: bson.D{
				{Key: "updated_at", Value: now},
				{Key: "state.manifest_revision", Value: m.Revision},
				{Key: "state.manifest_hash", Value: m.Digest},
				{Key: "state.generated_at", Value: now},
			}}}); err != nil {
				return err
			}
		}
		return nil
	})
	return result, err
}

func (s *MongoGatewayStore) storeMongoObservationEpoch(
	ctx context.Context,
	cluster, instance string,
	generation uint64,
	snapshot agentResourceSnapshot,
	now string,
	threshold int,
) error {
	obsColl := s.Collection("observations")
	if len(snapshot.Complete) > 0 {
		kinds := make(bson.A, 0, len(snapshot.Complete))
		for _, kind := range snapshot.Complete {
			kinds = append(kinds, kind)
		}
		filter := bson.D{
			{Key: "kind", Value: "agent_observation"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "obs.kind", Value: bson.D{{Key: "$in", Value: kinds}}},
		}
		pipeline := mongo.Pipeline{
			{{Key: "$set", Value: bson.D{
				{Key: "obs.misses", Value: bson.D{{Key: "$min", Value: bson.A{
					bson.D{{Key: "$add", Value: bson.A{
						bson.D{{Key: "$ifNull", Value: bson.A{"$obs.misses", 0}}},
						1,
					}}},
					threshold,
				}}}},
				{Key: "updated_at", Value: now},
			}}},
		}
		if _, err := obsColl.UpdateMany(ctx, filter, pipeline); err != nil {
			return err
		}
	}
	if len(snapshot.Resources) == 0 {
		return nil
	}

	for start := 0; start < len(snapshot.Resources); start += agentObservationUpsertBatchSize {
		end := start + agentObservationUpsertBatchSize
		if end > len(snapshot.Resources) {
			end = len(snapshot.Resources)
		}
		chunk := snapshot.Resources[start:end]
		models := make([]mongo.WriteModel, 0, len(chunk))
		for _, o := range chunk {
			data, err := json.Marshal(o)
			if err != nil {
				return err
			}
			filter := bson.D{
				{Key: "kind", Value: "agent_observation"},
				{Key: "target.cluster", Value: cluster},
				{Key: "target.instance", Value: instance},
				{Key: "obs.kind", Value: o.Kind},
				{Key: "obs.key", Value: o.Key},
			}
			update := bson.D{
				{Key: "$setOnInsert", Value: bson.D{
					{Key: "_id", Value: "agent_observation:" + cluster + "/" + instance + ":" + o.Kind + ":" + o.Key},
					{Key: "kind", Value: "agent_observation"},
					{Key: "target", Value: bson.D{{Key: "cluster", Value: cluster}, {Key: "instance", Value: instance}}},
					{Key: "obs.kind", Value: o.Kind},
					{Key: "obs.key", Value: o.Key},
					{Key: "obs.first_seen", Value: now},
				}},
				{Key: "$set", Value: bson.D{
					{Key: "updated_at", Value: now},
					{Key: "obs.details_json", Value: string(data)},
					{Key: "obs.last_seen", Value: now},
					{Key: "obs.generation", Value: generation},
					{Key: "obs.misses", Value: 0},
				}},
			}
			models = append(models, mongo.NewUpdateOneModel().SetFilter(filter).SetUpdate(update).SetUpsert(true))
		}
		if _, err := obsColl.BulkWrite(ctx, models); err != nil {
			return err
		}
	}
	return nil
}

func (s *MongoGatewayStore) readMongoAgentObservations(ctx context.Context, cluster, instance string) ([]agentObservationRow, error) {
	cursor, err := s.Collection("observations").Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "agent_observation"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		},
		options.Find().SetSort(bson.D{
			{Key: "obs.kind", Value: 1},
			{Key: "obs.key", Value: 1},
		}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var out []agentObservationRow
	for cursor.Next(ctx) {
		var doc mongoAgentObservationDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		var r agentObservationRow
		r.seen = doc.Obs.LastSeen
		r.misses = doc.Obs.Misses
		if err := decodeResourceSync([]byte(doc.Obs.DetailsJSON), 4096, &r.agentResourceObservation); err != nil {
			return nil, err
		}
		if !r.valid() {
			return nil, errors.New("invalid_agent_observations")
		}
		out = append(out, r)
	}
	return out, cursor.Err()
}

type mongoDeclaredSortEntry struct {
	rawID string
	use   string
	item  declaredAgentResource
}

func (s *MongoGatewayStore) declaredAgentResourcesMongo(ctx context.Context, cluster, instance string) ([]declaredAgentResource, error) {
	assets := s.Collection("assets")
	credsColl := s.Collection("credentials")
	var entries []mongoDeclaredSortEntry

	// Load target-scoped inventory_agent_assets links.
	linkedMachines := map[string]bool{}
	linkedClusters := map[string]bool{}
	linkedSystems := map[string]bool{}
	if linkCursor, err := assets.Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_agent_asset"},
		{Key: "target.cluster", Value: cluster},
		{Key: "target.instance", Value: instance},
	}); err != nil {
		return nil, err
	} else {
		for linkCursor.Next(ctx) {
			var doc struct {
				Asset mongoInventoryAssetLinkRecord `bson:"asset"`
			}
			if err := linkCursor.Decode(&doc); err != nil {
				_ = linkCursor.Close(ctx)
				return nil, err
			}
			switch doc.Asset.Kind {
			case "machine":
				linkedMachines[doc.Asset.AssetID] = true
			case "cluster":
				linkedClusters[doc.Asset.AssetID] = true
			case "system":
				linkedSystems[doc.Asset.AssetID] = true
			}
		}
		if err := linkCursor.Err(); err != nil {
			_ = linkCursor.Close(ctx)
			return nil, err
		}
		_ = linkCursor.Close(ctx)
	}

	// 1. Machines (owned or linked to this target) + diagnostic bindings.
	bindingsByAsset := map[string]string{}
	if bindCursor, err := assets.Find(ctx, bson.D{
		{Key: "kind", Value: "machine_diagnostic_binding"},
		{Key: "target.cluster", Value: cluster},
		{Key: "target.instance", Value: instance},
	}); err != nil {
		return nil, err
	} else {
		for bindCursor.Next(ctx) {
			var doc struct {
				Binding mongoMachineDiagnosticBindingRecord `bson:"binding"`
			}
			if err := bindCursor.Decode(&doc); err != nil {
				_ = bindCursor.Close(ctx)
				return nil, err
			}
			if doc.Binding.AssetID != "" && doc.Binding.HostSHA256 != "" {
				bindingsByAsset[doc.Binding.AssetID] = doc.Binding.HostSHA256
			}
		}
		if err := bindCursor.Err(); err != nil {
			_ = bindCursor.Close(ctx)
			return nil, err
		}
		_ = bindCursor.Close(ctx)
	}

	machineAddrs := map[string]string{}
	if mCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "inventory_machine"}}); err != nil {
		return nil, err
	} else {
		for mCursor.Next(ctx) {
			var doc struct {
				Machine struct {
					AssetID  string `bson:"asset_id"`
					Name     string `bson:"name"`
					Address  string `bson:"address"`
					Cluster  string `bson:"cluster"`
					Instance string `bson:"instance"`
				} `bson:"machine"`
			}
			if err := mCursor.Decode(&doc); err != nil {
				_ = mCursor.Close(ctx)
				return nil, err
			}
			owned := doc.Machine.Cluster == cluster && doc.Machine.Instance == instance
			if !owned && !linkedMachines[doc.Machine.AssetID] {
				continue
			}
			key, identity := "", ""
			if sha, ok := bindingsByAsset[doc.Machine.AssetID]; ok {
				key, identity = "host", sha
			}
			if doc.Machine.Address != "" {
				machineAddrs[doc.Machine.AssetID] = doc.Machine.Address
			}
			entries = append(entries, mongoDeclaredSortEntry{
				rawID: doc.Machine.AssetID,
				item: declaredAgentResource{
					key:      key,
					identity: identity,
					resource: targetManifestResource{
						Kind: "machine",
						Name: doc.Machine.Name,
					},
				},
			})
		}
		if err := mCursor.Err(); err != nil {
			_ = mCursor.Close(ctx)
			return nil, err
		}
		_ = mCursor.Close(ctx)
	}

	// 2. Clusters (direct sources + linked cluster sources).
	directClusters := map[string]bool{}
	clusterNamesByAsset := map[string]string{}
	if csCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "cluster_inventory_source"}}); err != nil {
		return nil, err
	} else {
		for csCursor.Next(ctx) {
			var doc mongoClusterSourceDoc
			if err := csCursor.Decode(&doc); err != nil {
				_ = csCursor.Close(ctx)
				return nil, err
			}
			srcCluster := firstNonEmpty(doc.Source.Cluster, doc.Target.Cluster)
			srcInstance := firstNonEmpty(doc.Source.Instance, doc.Target.Instance)
			if existing, ok := clusterNamesByAsset[doc.Source.AssetID]; !ok || doc.Source.Name < existing {
				clusterNamesByAsset[doc.Source.AssetID] = doc.Source.Name
			}
			if srcCluster == cluster && srcInstance == instance {
				directClusters[doc.Source.AssetID] = true
				entries = append(entries, mongoDeclaredSortEntry{
					rawID: doc.Source.AssetID,
					item: declaredAgentResource{
						key:      "current",
						identity: doc.Source.KubeSystemUID,
						resource: targetManifestResource{
							Kind: "cluster",
							Name: doc.Source.Name,
						},
					},
				})
			}
		}
		if err := csCursor.Err(); err != nil {
			_ = csCursor.Close(ctx)
			return nil, err
		}
		_ = csCursor.Close(ctx)
	}
	for assetID := range linkedClusters {
		if directClusters[assetID] {
			continue
		}
		name, ok := clusterNamesByAsset[assetID]
		if !ok {
			continue
		}
		entries = append(entries, mongoDeclaredSortEntry{
			rawID: assetID,
			item: declaredAgentResource{
				resource: targetManifestResource{
					Kind: "cluster",
					Name: name,
				},
			},
		})
	}

	// 3. Business systems (deployed on target or linked to target).
	deployedSystems := map[string]bool{}
	deploysBySystem := map[string][]string{}
	if dCursor, err := assets.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "inventory_business_deployment"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		},
		options.Find().SetSort(bson.D{
			{Key: "deployment.asset_id", Value: 1},
			{Key: "deployment.namespace", Value: 1},
			{Key: "deployment.application", Value: 1},
			{Key: "deployment.database_name", Value: 1},
		}),
	); err != nil {
		return nil, err
	} else {
		for dCursor.Next(ctx) {
			var doc struct {
				Deployment mongoBusinessDeploymentRecord `bson:"deployment"`
			}
			if err := dCursor.Decode(&doc); err != nil {
				_ = dCursor.Close(ctx)
				return nil, err
			}
			deployedSystems[doc.Deployment.AssetID] = true
			entry := doc.Deployment.Namespace + "/" + doc.Deployment.Application
			if doc.Deployment.DatabaseName != "" {
				entry += "(db:" + doc.Deployment.DatabaseName + ")"
			}
			if safeManifestAttrValue(entry) && len(deploysBySystem[doc.Deployment.AssetID]) < 16 {
				deploysBySystem[doc.Deployment.AssetID] = append(deploysBySystem[doc.Deployment.AssetID], entry)
			}
		}
		if err := dCursor.Err(); err != nil {
			_ = dCursor.Close(ctx)
			return nil, err
		}
		_ = dCursor.Close(ctx)
	}

	systemMeta := map[string]mongoBusinessSystemRecord{}
	siteLinks := []mongoBusinessSiteLink{}
	if sCursor, err := assets.Find(ctx, bson.D{{Key: "kind", Value: "inventory_business_system"}}); err != nil {
		return nil, err
	} else {
		for sCursor.Next(ctx) {
			var doc struct {
				System mongoBusinessSystemRecord `bson:"system"`
			}
			if err := sCursor.Decode(&doc); err != nil {
				_ = sCursor.Close(ctx)
				return nil, err
			}
			var matchingSites []inventoryBusinessWebsite
			for _, w := range doc.System.Websites {
				if strings.TrimSpace(w.Cluster) == cluster && strings.TrimSpace(w.Instance) == instance {
					matchingSites = append(matchingSites, w)
				}
			}
			if !deployedSystems[doc.System.AssetID] && !linkedSystems[doc.System.AssetID] && len(matchingSites) == 0 {
				continue
			}
			systemMeta[doc.System.AssetID] = doc.System
			entries = append(entries, mongoDeclaredSortEntry{
				rawID: doc.System.AssetID,
				item: declaredAgentResource{
					resource: targetManifestResource{
						Kind: "system",
						Name: doc.System.Name,
					},
				},
			})
			for _, w := range matchingSites {
				siteID := businessSiteManifestID(doc.System.AssetID, w)
				siteName := strings.TrimSpace(w.Name)
				if !validDeclaredResourceName("site", siteName) {
					siteName = strings.TrimSpace(w.Domain)
				}
				siteLinks = append(siteLinks, mongoBusinessSiteLink{
					siteID:   siteID,
					systemID: doc.System.AssetID,
					site:     w,
				})
				entries = append(entries, mongoDeclaredSortEntry{
					rawID: siteID,
					item: declaredAgentResource{
						identity: strings.ToLower(strings.TrimSpace(w.Domain)),
						resource: targetManifestResource{
							Kind: "site",
							Name: siteName,
						},
					},
				})
			}
		}
		if err := sCursor.Err(); err != nil {
			_ = sCursor.Close(ctx)
			return nil, err
		}
		_ = sCursor.Close(ctx)
	}

	// 4. Namespaces.
	if nsCursor, err := assets.Find(ctx, bson.D{
		{Key: "kind", Value: "cluster_inventory_namespace"},
		{Key: "target.cluster", Value: cluster},
		{Key: "target.instance", Value: instance},
	}); err != nil {
		return nil, err
	} else {
		for nsCursor.Next(ctx) {
			var doc mongoClusterNamespaceDoc
			if err := nsCursor.Decode(&doc); err != nil {
				_ = nsCursor.Close(ctx)
				return nil, err
			}
			entries = append(entries, mongoDeclaredSortEntry{
				rawID: doc.Namespace.Name,
				item: declaredAgentResource{
					key:      doc.Namespace.Name,
					identity: doc.Namespace.UID,
					resource: targetManifestResource{
						Kind: "namespace",
						Name: doc.Namespace.Name,
					},
				},
			})
		}
		if err := nsCursor.Err(); err != nil {
			_ = nsCursor.Close(ctx)
			return nil, err
		}
		_ = nsCursor.Close(ctx)
	}

	// 5. Catalog entries (built-in + plugin kinds).
	var catalogDocs []mongoResourceCatalogRecord
	if cCursor, err := assets.Find(
		ctx,
		bson.D{
			{Key: "kind", Value: "inventory_resource_catalog"},
			{Key: "catalog.cluster", Value: cluster},
			{Key: "catalog.instance", Value: instance},
		},
		options.Find().SetSort(bson.D{
			{Key: "catalog.kind", Value: 1},
			{Key: "catalog.id", Value: 1},
		}),
	); err != nil {
		return nil, err
	} else {
		for cCursor.Next(ctx) {
			var doc mongoResourceCatalogDoc
			if err := cCursor.Decode(&doc); err != nil {
				_ = cCursor.Close(ctx)
				return nil, err
			}
			catalogDocs = append(catalogDocs, doc.Catalog)
			kind := doc.Catalog.Kind
			switch kind {
			case "database", "image", "repository":
			default:
				continue
			}
			details := decodeCatalogDetailsStrings(doc.Catalog.DetailsJSON)
			manifestKind := kind
			identity := ""
			if kind == "database" {
				b, _ := json.Marshal([]string{details["engine"], details["host"], details["port"], details["database"]})
				identity = string(b)
			}
			entries = append(entries, mongoDeclaredSortEntry{
				rawID: doc.Catalog.ID,
				item: declaredAgentResource{
					identity: identity,
					resource: targetManifestResource{
						Kind: manifestKind,
						Name: doc.Catalog.Name,
					},
				},
			})
		}
		if err := cCursor.Err(); err != nil {
			_ = cCursor.Close(ctx)
			return nil, err
		}
		_ = cCursor.Close(ctx)
	}

	// 6. Credentials granted to this target.
	activeCreds := map[string]mongoCredentialRecord{}
	if credCursor, err := credsColl.Find(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.state", Value: string(CredentialStateActive)},
	}); err != nil {
		return nil, err
	} else {
		for credCursor.Next(ctx) {
			var doc mongoCredentialAggregateDoc
			if err := credCursor.Decode(&doc); err != nil {
				_ = credCursor.Close(ctx)
				return nil, err
			}
			activeCreds[doc.Credential.ID] = doc.Credential
		}
		if err := credCursor.Err(); err != nil {
			_ = credCursor.Close(ctx)
			return nil, err
		}
		_ = credCursor.Close(ctx)
	}
	if grantCursor, err := credsColl.Find(ctx, bson.D{
		{Key: "kind", Value: "credential_grant"},
		{Key: "grant.state", Value: string(CredentialStateActive)},
	}); err != nil {
		return nil, err
	} else {
		for grantCursor.Next(ctx) {
			var doc mongoCredentialLifecycleDoc
			if err := grantCursor.Decode(&doc); err != nil {
				_ = grantCursor.Close(ctx)
				return nil, err
			}
			cred, ok := activeCreds[doc.Grant.CredentialID]
			if !ok {
				continue
			}
			var scope CredentialGrantScope
			if json.Unmarshal([]byte(doc.Grant.ScopeJSON), &scope) != nil {
				continue
			}
			scope = normalizeCredentialGrantScope(scope)
			if scope.Cluster != cluster || scope.Instance != instance {
				continue
			}
			credRes := targetManifestResource{
				Kind:           "credential",
				Name:           cred.Name,
				CredentialType: cred.Type,
			}
			if safeManifestAttrValue(cred.Description) {
				credRes.Attributes = map[string]any{"description": cred.Description}
			}
			entries = append(entries, mongoDeclaredSortEntry{
				rawID: cred.Name,
				use:   string(scope.Use),
				item: declaredAgentResource{
					key:      cred.ID,
					resource: credRes,
				},
			})
		}
		if err := grantCursor.Err(); err != nil {
			_ = grantCursor.Close(ctx)
			return nil, err
		}
		_ = grantCursor.Close(ctx)
	}

	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.item.resource.Kind != b.item.resource.Kind {
			return a.item.resource.Kind < b.item.resource.Kind
		}
		if a.rawID != b.rawID {
			return a.rawID < b.rawID
		}
		if a.item.key != b.item.key {
			return a.item.key < b.item.key
		}
		return a.use < b.use
	})

	out := make([]declaredAgentResource, 0, len(entries))
	credentials := map[string]int{}
	for _, entry := range entries {
		d := entry.item
		r := &d.resource
		if !validDeclaredResourceName(r.Kind, r.Name) {
			return nil, errors.New("invalid_registered_resource_metadata")
		}
		if r.Kind == "credential" {
			r.Ref = "credential/" + credentialManifestNameSegment(r.Name)
		} else {
			r.Ref = observedManifestRef(r.Kind, entry.rawID, cluster)
			if !validObservationToken(entry.rawID) || !validManifestRef(r.Ref) {
				return nil, errors.New("invalid_registered_resource_metadata")
			}
		}
		switch r.Kind {
		case "site":
			d.identity = siteObservationIdentity(d.identity)
		case "database":
			var parts [4]string
			if err := json.Unmarshal([]byte(d.identity), &parts); err != nil {
				return nil, errors.New("invalid_registered_database_metadata")
			}
			d.identity = databaseObservationIdentity(parts[0], parts[1], parts[2], parts[3])
		case "credential":
			use := entry.use
			if !validCredentialUse(CredentialUse(use)) || credentialTypeAllowsUse(CredentialType(r.CredentialType), CredentialUse(use)) != nil {
				return nil, errors.New("invalid_registered_credential_metadata")
			}
			if i, exists := credentials[r.Ref]; exists {
				prev := &out[i]
				if prev.key != d.key {
					prev.resource.State = "conflict"
					prev.resource.Reason = "目标绑定了多个同名凭据，请核对授权"
					prev.resource.CredentialType = ""
					prev.resource.Uses = nil
					prev.resource.Attributes = nil
				} else if prev.resource.State != "conflict" && !slices.Contains(prev.resource.Uses, use) {
					prev.resource.Uses = append(prev.resource.Uses, use)
				}
				continue
			}
			credentials[r.Ref] = len(out)
			r.Uses = []string{use}
		}
		out = append(out, d)
	}

	// Enrich whitelisted non-secret operational attributes identically to SQL.
	enrichDeclaredResourceAttributesFromData(cluster, &out, catalogDocs, machineAddrs, systemMeta, deploysBySystem, siteLinks)
	return out, nil
}

type mongoBusinessSiteLink struct {
	siteID   string
	systemID string
	site     inventoryBusinessWebsite
}

func decodeCatalogDetailsStrings(rawJSON string) map[string]string {
	if rawJSON == "" {
		return map[string]string{}
	}
	var rawObj map[string]any
	if json.Unmarshal([]byte(rawJSON), &rawObj) != nil {
		return map[string]string{}
	}
	details := make(map[string]string, len(rawObj))
	for k, v := range rawObj {
		if s, ok := v.(string); ok {
			details[k] = s
		}
	}
	return details
}

func enrichDeclaredResourceAttributesFromData(
	cluster string,
	out *[]declaredAgentResource,
	catalogDocs []mongoResourceCatalogRecord,
	machineAddrs map[string]string,
	systemMeta map[string]mongoBusinessSystemRecord,
	deploysBySystem map[string][]string,
	siteLinks []mongoBusinessSiteLink,
) {
	byRef := make(map[string]int, len(*out))
	for i := range *out {
		byRef[(*out)[i].resource.Ref] = i
	}

	for _, c := range catalogDocs {
		details := decodeCatalogDetailsStrings(c.DetailsJSON)
		ref := observedManifestRef(c.Kind, c.ID, cluster)
		attrs := map[string]string{}
		if safeManifestAttrValue(c.Environment) {
			attrs["environment"] = c.Environment
		}
		switch c.Kind {
		case "database":
			for _, k := range []string{"engine", "database"} {
				if v := details[k]; safeManifestAttrValue(v) {
					attrs[k] = v
				}
			}
		case "image":
			for _, k := range []string{"registry", "repository", "version"} {
				if v := details[k]; safeManifestAttrValue(v) {
					attrs[k] = v
				}
			}
		case "repository":
			if v := details["provider"]; catalogRepositoryProvider(v) && safeManifestAttrValue(v) {
				attrs["provider"] = v
			}
			if v := details["url"]; safeManifestAttrValue(v) {
				if _, ok := normalizeRepositoryURL(v); ok {
					attrs["url"] = v
				}
			}
			if v := details["default_branch"]; catalogGitBranch(v) && safeManifestAttrValue(v) {
				attrs["default_branch"] = v
			}
			if v := details["credential_ref"]; v != "" && catalogCredRefPart.MatchString(v) && safeManifestAttrValue(v) {
				attrs["credential_ref"] = v
			}
		default:
			if _, _, ok := parsePluginCatalogKind(c.Kind); !ok {
				continue
			}
			if !validDeclaredResourceName(c.Kind, c.Name) || !validObservationToken(c.ID) || !validManifestRef(ref) {
				continue
			}
			for k, v := range details {
				if sensitivePluginAttrKey(k) {
					continue
				}
				if len(k) == 0 || len(k) > 64 || !safeManifestAttrValue(v) {
					continue
				}
				attrs[k] = v
			}
			if _, exists := byRef[ref]; !exists {
				item := declaredAgentResource{
					resource: targetManifestResource{
						Ref:        ref,
						Kind:       c.Kind,
						Name:       c.Name,
						Attributes: stringAttributes(attrs),
					},
				}
				if len(item.resource.Attributes) == 0 {
					item.resource.Attributes = nil
				}
				byRef[ref] = len(*out)
				*out = append(*out, item)
			}
			continue
		}
		if idx, exists := byRef[ref]; exists && len(attrs) > 0 {
			(*out)[idx].resource.Attributes = stringAttributes(attrs)
		}
	}

	for id, addr := range machineAddrs {
		if idx, exists := byRef["machine/"+id]; exists && safeManifestAttrValue(addr) {
			if (*out)[idx].resource.Attributes == nil {
				(*out)[idx].resource.Attributes = map[string]any{}
			}
			(*out)[idx].resource.Attributes["address"] = addr
		}
	}

	for _, link := range siteLinks {
		if idx, exists := byRef["site/"+link.siteID]; exists {
			attrs := map[string]string{"system_id": link.systemID}
			if safeManifestAttrValue(link.site.Environment) {
				attrs["environment"] = link.site.Environment
			}
			if safeManifestAttrValue(link.site.Scheme) {
				attrs["scheme"] = link.site.Scheme
			}
			if safeManifestAttrValue(link.site.Domain) {
				attrs["domain"] = link.site.Domain
			}
			if safeManifestAttrValue(link.site.Path) {
				attrs["path"] = link.site.Path
			}
			(*out)[idx].resource.Attributes = stringAttributes(attrs)
		}
	}

	for id, meta := range systemMeta {
		if idx, exists := byRef["system/"+id]; exists {
			attrs := map[string]string{"active": strconv.FormatBool(meta.Active)}
			if safeManifestAttrValue(meta.Owner) {
				attrs["owner"] = meta.Owner
			}
			(*out)[idx].resource.Attributes = stringAttributes(attrs)
		}
	}

	for id, items := range deploysBySystem {
		if idx, exists := byRef["system/"+id]; exists {
			joined := strings.Join(items, ", ")
			if len(joined) > 253 {
				joined = joined[:250] + "..."
			}
			if (*out)[idx].resource.Attributes == nil {
				(*out)[idx].resource.Attributes = map[string]any{}
			}
			(*out)[idx].resource.Attributes["deployments"] = joined
		}
	}
}

func (s *MongoGatewayStore) SaveAgentResourceApplied(ctx context.Context, agent *GatewayAgent, revision uint64) error {
	if s == nil || s.database == nil {
		return errResourceSyncMigration
	}
	if agent == nil {
		return errResourceSyncDisconnected
	}
	connectedText := formatTime(agent.ConnectedAt.UTC())
	return s.WithTransaction(ctx, func(txCtx context.Context) error {
		agentCount, err := s.Collection("targets").CountDocuments(
			txCtx,
			bson.D{
				{Key: "kind", Value: "agent_status"},
				{Key: "target.cluster", Value: agent.Cluster},
				{Key: "target.instance", Value: agent.Instance},
				{Key: "agent.status", Value: "online"},
				{Key: "agent.generation", Value: agent.Generation},
				{Key: "agent.connected_at", Value: connectedText},
			},
			options.Count().SetLimit(1),
		)
		if err != nil {
			return err
		}
		if agentCount == 0 {
			return errResourceSyncDisconnected
		}
		res, err := s.Collection("assets").UpdateOne(
			txCtx,
			bson.D{
				{Key: "kind", Value: "agent_resource_state"},
				{Key: "target.cluster", Value: agent.Cluster},
				{Key: "target.instance", Value: agent.Instance},
				{Key: "state.manifest_revision", Value: revision},
			},
			bson.D{{Key: "$set", Value: bson.D{
				{Key: "state.applied_revision", Value: revision},
				{Key: "updated_at", Value: formatTime(time.Now().UTC())},
			}}},
		)
		if err != nil {
			return err
		}
		if res.MatchedCount != 1 {
			return errResourceSyncDisconnected
		}
		return nil
	})
}

func (s *MongoGatewayStore) RegisterObservedResource(ctx context.Context, auth TokenAuth, cluster, instance, ref string) error {
	if s == nil || s.database == nil {
		return errResourceSyncMigration
	}
	auditID, err := s.StartAudit(AuditEvent{Action: GatewayAction("target_manifest:register"), Session: "asset-catalog"}.withAuth(auth))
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

		kind, key, _ := strings.Cut(ref, "/")
		if kind == "namespace" {
			key = strings.TrimPrefix(key, cluster+"/")
		}
		switch kind {
		case "site", "database":
			return machineInventoryProblem{409, "resource_requires_inventory_fields", manualCatalogRegistration(kind)}
		}
		if (kind != "cluster" && kind != "namespace") || !validObservationToken(key) || observedManifestRef(kind, key, cluster) != ref {
			return assetIssue(409, "resource_requires_inventory_fields")
		}

		var agentDoc mongoTargetAggregateDoc
		if e := s.Collection("targets").FindOne(txCtx, bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		}).Decode(&agentDoc); errors.Is(e, mongo.ErrNoDocuments) {
			return assetIssue(409, "resource_observation_stale")
		} else if e != nil {
			return e
		}

		assets := s.Collection("assets")
		var stateDoc mongoAgentResourceStateDoc
		if e := assets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "agent_resource_state"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		}).Decode(&stateDoc); errors.Is(e, mongo.ErrNoDocuments) {
			return assetIssue(409, "resource_observation_stale")
		} else if e != nil {
			return e
		}

		var obsDoc mongoAgentObservationDoc
		if e := s.Collection("observations").FindOne(txCtx, bson.D{
			{Key: "kind", Value: "agent_observation"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "obs.kind", Value: kind},
			{Key: "obs.key", Value: key},
		}).Decode(&obsDoc); errors.Is(e, mongo.ErrNoDocuments) {
			return assetIssue(409, "resource_observation_stale")
		} else if e != nil {
			return e
		}

		if obsDoc.Obs.Misses != 0 ||
			agentDoc.Agent.Status != "online" ||
			!stateDoc.State.Supported ||
			obsDoc.Obs.Generation != agentDoc.Agent.Generation ||
			obsDoc.Obs.LastSeen != stateDoc.State.LastObservedAt ||
			agentDoc.Agent.ConnectedAt != stateDoc.State.ConnectionAt {
			return assetIssue(409, "resource_observation_stale")
		}

		var o agentResourceObservation
		if decodeResourceSync([]byte(obsDoc.Obs.DetailsJSON), 4096, &o) != nil || o.Identity == "" {
			return assetIssue(409, "resource_identity_unavailable")
		}
		seen := obsDoc.Obs.LastSeen

		var srcDoc mongoClusterSourceDoc
		srcErr := assets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "cluster_inventory_source"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
		}).Decode(&srcDoc)
		if srcErr != nil && !errors.Is(srcErr, mongo.ErrNoDocuments) {
			return srcErr
		}

		if kind == "cluster" {
			if srcErr == nil {
				if srcDoc.Source.KubeSystemUID == o.Identity {
					if e = s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success"}); e != nil {
						return assetIssue(503, "audit_unavailable")
					}
					return nil
				}
				return assetIssue(409, "cluster_identity_conflict")
			}
			id := "k8s-" + o.Identity
			name := cluster
			var matchedSrc mongoClusterSourceDoc
			mErr := assets.FindOne(
				txCtx,
				bson.D{
					{Key: "kind", Value: "cluster_inventory_source"},
					{Key: "source.kube_system_uid", Value: o.Identity},
				},
				options.FindOne().SetSort(bson.D{{Key: "source.asset_id", Value: 1}}),
			).Decode(&matchedSrc)
			if mErr == nil {
				id = matchedSrc.Source.AssetID
				name = matchedSrc.Source.Name
			} else if !errors.Is(mErr, mongo.ErrNoDocuments) {
				return mErr
			}

			conflictCount, e := assets.CountDocuments(
				txCtx,
				bson.D{
					{Key: "kind", Value: "cluster_inventory_source"},
					{Key: "source.asset_id", Value: id},
					{Key: "source.kube_system_uid", Value: bson.D{{Key: "$ne", Value: o.Identity}}},
				},
				options.Count().SetLimit(1),
			)
			if e != nil {
				return e
			}
			if conflictCount > 0 {
				return assetIssue(409, "cluster_identity_conflict")
			}

			newSrc := mongoClusterSourceDoc{
				ID:        "cluster_inventory_source:" + cluster + "/" + instance,
				Kind:      "cluster_inventory_source",
				Status:    "verified",
				UpdatedAt: seen,
				Target:    mongoResourceCatalogTarget{Cluster: cluster, Instance: instance},
				Source: mongoClusterInventorySourceRecord{
					Cluster:       cluster,
					Instance:      instance,
					AssetID:       id,
					Name:          name,
					KubeSystemUID: o.Identity,
					VerifiedAt:    seen,
					VerifiedBy:    auth.UserID,
					Scope:         "list_namespaces",
				},
			}
			if _, e = assets.InsertOne(txCtx, newSrc); e != nil {
				return e
			}
			if e = s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success"}); e != nil {
				return assetIssue(503, "audit_unavailable")
			}
			return nil
		}

		if srcErr != nil {
			return assetIssue(409, "cluster_registration_required")
		}

		var clusterObsDoc mongoAgentObservationDoc
		cObsErr := s.Collection("observations").FindOne(txCtx, bson.D{
			{Key: "kind", Value: "agent_observation"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "obs.kind", Value: "cluster"},
			{Key: "obs.key", Value: "current"},
			{Key: "obs.misses", Value: 0},
			{Key: "obs.last_seen", Value: seen},
		}).Decode(&clusterObsDoc)
		if errors.Is(cObsErr, mongo.ErrNoDocuments) {
			return assetIssue(409, "cluster_identity_conflict")
		}
		if cObsErr != nil {
			return cObsErr
		}
		var clusterObs agentResourceObservation
		if decodeResourceSync([]byte(clusterObsDoc.Obs.DetailsJSON), 4096, &clusterObs) != nil || srcDoc.Source.KubeSystemUID != clusterObs.Identity {
			return assetIssue(409, "cluster_identity_conflict")
		}

		var nsDoc mongoClusterNamespaceDoc
		nsErr := assets.FindOne(txCtx, bson.D{
			{Key: "kind", Value: "cluster_inventory_namespace"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "namespace.name", Value: key},
		}).Decode(&nsDoc)
		if nsErr == nil {
			if nsDoc.Namespace.UID == o.Identity {
				if e = s.finishAuditInContext(txCtx, auditID, AuditFinish{Status: "success"}); e != nil {
					return assetIssue(503, "audit_unavailable")
				}
				return nil
			}
			return assetIssue(409, "namespace_identity_conflict")
		}
		if !errors.Is(nsErr, mongo.ErrNoDocuments) {
			return nsErr
		}

		newNS := mongoClusterNamespaceDoc{
			ID:        "cluster_inventory_namespace:" + cluster + "/" + instance + ":" + key,
			Kind:      "cluster_inventory_namespace",
			Status:    "verified",
			UpdatedAt: seen,
			Target:    mongoResourceCatalogTarget{Cluster: cluster, Instance: instance},
			Namespace: mongoClusterInventoryNamespaceRecord{
				Cluster:             cluster,
				Instance:            instance,
				Name:                key,
				UID:                 o.Identity,
				VerifiedAt:          seen,
				VerifiedBy:          auth.UserID,
				Scope:               "list_namespaces",
				NamespaceObservedAt: seen,
				PodsListedAt:        "",
			},
		}
		if _, e = assets.InsertOne(txCtx, newNS); e != nil {
			return e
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
