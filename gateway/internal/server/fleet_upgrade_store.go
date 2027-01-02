package server

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/user/doops/agent/pkg/agentserver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	fleetCatalogSystemStateID  = "fleet_release_catalog"
	fleetPoliciesSystemStateID = "fleet_cluster_policies"
	fleetRolloutDocIDPrefix    = "fleet_rollout:"
	fleetRolloutRetentionMax   = 50
)

type fleetCatalogStateDoc struct {
	ID        string               `bson:"_id"`
	Kind      string               `bson:"kind"`
	UpdatedAt string               `bson:"updated_at"`
	Releases  []FleetReleaseRecord `bson:"releases"`
}

type fleetPoliciesStateDoc struct {
	ID        string               `bson:"_id"`
	Kind      string               `bson:"kind"`
	UpdatedAt string               `bson:"updated_at"`
	Policies  []FleetClusterPolicy `bson:"policies"`
}

type fleetRolloutStateDoc struct {
	ID        string       `bson:"_id"`
	Kind      string       `bson:"kind"`
	UpdatedAt string       `bson:"updated_at"`
	Rollout   FleetRollout `bson:"rollout"`
}

// fleetUpgradeStore persists Release Catalog, Cluster Policies, and Rollout
// state inside the canonical MongoDB `system_state` collection (zero new
// collections, zero new methods on MongoGatewayStore).
type fleetUpgradeStore struct {
	mongo *MongoGatewayStore

	mu       sync.RWMutex
	releases []FleetReleaseRecord
	policies map[string]FleetClusterPolicy
	rollouts map[string]FleetRollout
}

func newFleetUpgradeStore(hub *GatewayHub) *fleetUpgradeStore {
	var ms *MongoGatewayStore
	if hub != nil {
		if unwrapped, ok := asMongoGatewayStore(hub.runtimeStore); ok {
			ms = unwrapped
		}
	}
	st := &fleetUpgradeStore{
		mongo:    ms,
		policies: make(map[string]FleetClusterPolicy),
		rollouts: make(map[string]FleetRollout),
	}
	st.loadFromMongo()
	return st
}

func (s *fleetUpgradeStore) loadFromMongo() {
	if s.mongo == nil || s.mongo.database == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	coll := s.mongo.Collection("system_state")

	var catDoc fleetCatalogStateDoc
	if err := coll.FindOne(ctx, bson.D{{Key: "_id", Value: fleetCatalogSystemStateID}}).Decode(&catDoc); err == nil {
		s.releases = append([]FleetReleaseRecord(nil), catDoc.Releases...)
	}

	var polDoc fleetPoliciesStateDoc
	if err := coll.FindOne(ctx, bson.D{{Key: "_id", Value: fleetPoliciesSystemStateID}}).Decode(&polDoc); err == nil {
		for _, p := range polDoc.Policies {
			if p.Cluster != "" {
				s.policies[p.Cluster] = p
			}
		}
	}

	cursor, err := coll.Find(ctx, bson.D{{Key: "kind", Value: "fleet_rollout"}}, options.Find().SetSort(bson.D{{Key: "updated_at", Value: -1}}).SetLimit(fleetRolloutRetentionMax))
	if err == nil {
		defer cursor.Close(ctx)
		nowText := formatTime(time.Now().UTC())
		for cursor.Next(ctx) {
			var doc fleetRolloutStateDoc
			if cursor.Decode(&doc) != nil || doc.Rollout.ID == "" {
				continue
			}
			r := doc.Rollout
			if r.Status == "running" {
				r.Status = "paused"
				r.PauseReason = "gateway_restarted_during_rollout"
				r.UpdatedAt = nowText
				for i := range r.Targets {
					p := r.Targets[i].Phase
					if p != "pending" && p != "succeeded" && p != "failed" && p != "rolled_back" && p != "cancelled" && p != "skipped" {
						r.Targets[i].Events = append(r.Targets[i].Events, FleetRolloutEvent{
							Time:    nowText,
							Phase:   p,
							Message: "Gateway 在升级执行期间重启；请核对节点当前版本并决定恢复或回滚",
						})
					}
				}
				r.Summary = summarizeFleetRollout(r.Targets)
				_ = s.persistRolloutDoc(ctx, r)
			}
			s.rollouts[r.ID] = r
		}
	}
}

func (s *fleetUpgradeStore) ListReleases() []FleetReleaseRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := append([]FleetReleaseRecord(nil), s.releases...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].Version > out[j].Version
	})
	return out
}

func (s *fleetUpgradeStore) GetRelease(idOrVersion string) (FleetReleaseRecord, bool) {
	key := strings.TrimSpace(idOrVersion)
	if key == "" {
		return FleetReleaseRecord{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.releases {
		if r.ID == key || r.Version == key {
			return r, true
		}
	}
	return FleetReleaseRecord{}, false
}

func (s *fleetUpgradeStore) UpsertRelease(ctx context.Context, rec FleetReleaseRecord) (FleetReleaseRecord, error) {
	if err := validateFleetReleaseRecord(&rec); err != nil {
		return FleetReleaseRecord{}, err
	}
	nowText := formatTime(time.Now().UTC())
	s.mu.Lock()
	defer s.mu.Unlock()
	updated := false
	for i := range s.releases {
		if (rec.ID != "" && s.releases[i].ID == rec.ID) || s.releases[i].Version == rec.Version {
			rec.ID = s.releases[i].ID
			rec.CreatedAt = s.releases[i].CreatedAt
			if rec.CreatedBy == "" {
				rec.CreatedBy = s.releases[i].CreatedBy
			}
			rec.UpdatedAt = nowText
			s.releases[i] = rec
			updated = true
			break
		}
	}
	if !updated {
		if rec.ID == "" {
			rec.ID = "rel_" + agentserver.RandomHex(8)
		}
		rec.CreatedAt = nowText
		rec.UpdatedAt = nowText
		s.releases = append(s.releases, rec)
	}
	if err := s.persistCatalogLocked(ctx, nowText); err != nil {
		return FleetReleaseRecord{}, err
	}
	return rec, nil
}

func (s *fleetUpgradeStore) DeleteRelease(ctx context.Context, idOrVersion string) (bool, error) {
	key := strings.TrimSpace(idOrVersion)
	if key == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]FleetReleaseRecord, 0, len(s.releases))
	removed := false
	for _, r := range s.releases {
		if r.ID == key || r.Version == key {
			removed = true
			continue
		}
		next = append(next, r)
	}
	if !removed {
		return false, nil
	}
	s.releases = next
	if err := s.persistCatalogLocked(ctx, formatTime(time.Now().UTC())); err != nil {
		return false, err
	}
	return true, nil
}

func (s *fleetUpgradeStore) persistCatalogLocked(ctx context.Context, nowText string) error {
	if s.mongo == nil || s.mongo.database == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	doc := fleetCatalogStateDoc{
		ID:        fleetCatalogSystemStateID,
		Kind:      "fleet_release_catalog",
		UpdatedAt: nowText,
		Releases:  append([]FleetReleaseRecord(nil), s.releases...),
	}
	_, err := s.mongo.Collection("system_state").ReplaceOne(
		cctx,
		bson.D{{Key: "_id", Value: fleetCatalogSystemStateID}},
		doc,
		options.Replace().SetUpsert(true),
	)
	return err
}

func (s *fleetUpgradeStore) ListPolicies() []FleetClusterPolicy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]FleetClusterPolicy, 0, len(s.policies))
	for _, p := range s.policies {
		out = append(out, cloneFleetClusterPolicy(p))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Cluster < out[j].Cluster })
	return out
}

func (s *fleetUpgradeStore) GetPolicy(cluster string) (FleetClusterPolicy, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.policies[strings.TrimSpace(cluster)]
	if !ok {
		return FleetClusterPolicy{}, false
	}
	return cloneFleetClusterPolicy(p), true
}

func (s *fleetUpgradeStore) UpsertPolicy(ctx context.Context, pol FleetClusterPolicy) (FleetClusterPolicy, error) {
	if err := validateFleetClusterPolicy(&pol); err != nil {
		return FleetClusterPolicy{}, err
	}
	nowText := formatTime(time.Now().UTC())
	pol.UpdatedAt = nowText
	s.mu.Lock()
	defer s.mu.Unlock()
	s.policies[pol.Cluster] = cloneFleetClusterPolicy(pol)
	if err := s.persistPoliciesLocked(ctx, nowText); err != nil {
		return FleetClusterPolicy{}, err
	}
	return cloneFleetClusterPolicy(pol), nil
}

func (s *fleetUpgradeStore) DeletePolicy(ctx context.Context, cluster string) (bool, error) {
	key := strings.TrimSpace(cluster)
	if key == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.policies[key]; !ok {
		return false, nil
	}
	delete(s.policies, key)
	if err := s.persistPoliciesLocked(ctx, formatTime(time.Now().UTC())); err != nil {
		return false, err
	}
	return true, nil
}

func (s *fleetUpgradeStore) persistPoliciesLocked(ctx context.Context, nowText string) error {
	if s.mongo == nil || s.mongo.database == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	list := make([]FleetClusterPolicy, 0, len(s.policies))
	for _, p := range s.policies {
		list = append(list, cloneFleetClusterPolicy(p))
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Cluster < list[j].Cluster })
	doc := fleetPoliciesStateDoc{
		ID:        fleetPoliciesSystemStateID,
		Kind:      "fleet_cluster_policies",
		UpdatedAt: nowText,
		Policies:  list,
	}
	_, err := s.mongo.Collection("system_state").ReplaceOne(
		cctx,
		bson.D{{Key: "_id", Value: fleetPoliciesSystemStateID}},
		doc,
		options.Replace().SetUpsert(true),
	)
	return err
}

func (s *fleetUpgradeStore) SaveRollout(ctx context.Context, r FleetRollout) error {
	r.UpdatedAt = formatTime(time.Now().UTC())
	r.Summary = summarizeFleetRollout(r.Targets)
	cloned := cloneFleetRollout(r)
	s.mu.Lock()
	s.rollouts[r.ID] = cloned
	prunedIDs := s.pruneMemoryRolloutsLocked()
	s.mu.Unlock()
	if err := s.persistRolloutDoc(ctx, cloned); err != nil {
		return err
	}
	s.deleteRolloutDocs(ctx, prunedIDs)
	return nil
}

func (s *fleetUpgradeStore) GetRollout(id string) (FleetRollout, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.rollouts[strings.TrimSpace(id)]
	if !ok {
		return FleetRollout{}, false
	}
	return cloneFleetRollout(r), true
}

func (s *fleetUpgradeStore) ListRollouts(limit int) []FleetRollout {
	s.mu.RLock()
	out := make([]FleetRollout, 0, len(s.rollouts))
	for _, r := range s.rollouts {
		out = append(out, cloneFleetRollout(r))
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID > out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (s *fleetUpgradeStore) persistRolloutDoc(ctx context.Context, r FleetRollout) error {
	if s.mongo == nil || s.mongo.database == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	doc := fleetRolloutStateDoc{
		ID:        fleetRolloutDocIDPrefix + r.ID,
		Kind:      "fleet_rollout",
		UpdatedAt: r.UpdatedAt,
		Rollout:   r,
	}
	_, err := s.mongo.Collection("system_state").ReplaceOne(
		cctx,
		bson.D{{Key: "_id", Value: doc.ID}},
		doc,
		options.Replace().SetUpsert(true),
	)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	return nil
}

func (s *fleetUpgradeStore) deleteRolloutDocs(ctx context.Context, ids []string) {
	if len(ids) == 0 || s.mongo == nil || s.mongo.database == nil {
		return
	}
	docIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			docIDs = append(docIDs, fleetRolloutDocIDPrefix+id)
		}
	}
	if len(docIDs) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, _ = s.mongo.Collection("system_state").DeleteMany(
		cctx,
		bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: docIDs}}}},
	)
}

func (s *fleetUpgradeStore) pruneMemoryRolloutsLocked() []string {
	if len(s.rollouts) <= fleetRolloutRetentionMax {
		return nil
	}
	type pair struct {
		id        string
		createdAt string
	}
	all := make([]pair, 0, len(s.rollouts))
	for id, r := range s.rollouts {
		all = append(all, pair{id: id, createdAt: r.CreatedAt})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].createdAt > all[j].createdAt })
	pruned := make([]string, 0, len(all)-fleetRolloutRetentionMax)
	for _, drop := range all[fleetRolloutRetentionMax:] {
		delete(s.rollouts, drop.id)
		pruned = append(pruned, drop.id)
	}
	return pruned
}

func cloneFleetClusterPolicy(p FleetClusterPolicy) FleetClusterPolicy {
	out := p
	if len(p.TargetOverrides) > 0 {
		out.TargetOverrides = make(map[string]FleetTargetOverride, len(p.TargetOverrides))
		for k, v := range p.TargetOverrides {
			if v.SyncMirror != nil {
				b := *v.SyncMirror
				v.SyncMirror = &b
			}
			out.TargetOverrides[k] = v
		}
	}
	return out
}

func cloneFleetRollout(r FleetRollout) FleetRollout {
	out := r
	if len(r.Targets) > 0 {
		out.Targets = make([]FleetRolloutTargetState, len(r.Targets))
		for i, t := range r.Targets {
			tc := t
			if len(t.Events) > 0 {
				tc.Events = append([]FleetRolloutEvent(nil), t.Events...)
			}
			out.Targets[i] = tc
		}
	}
	return out
}
