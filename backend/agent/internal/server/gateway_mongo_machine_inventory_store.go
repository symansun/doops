package server

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var (
	_ machineInventoryStore          = (*MongoGatewayStore)(nil)
	_ pluginInputCredentialValidator = (*MongoGatewayStore)(nil)
)

type mongoMachineAssetRecord struct {
	AssetID     string   `bson:"asset_id"`
	Name        string   `bson:"name"`
	Kind        string   `bson:"kind"`
	Address     string   `bson:"address"`
	CPUCount    *int64   `bson:"cpu_count,omitempty"`
	MemoryGiB   *float64 `bson:"memory_gib,omitempty"`
	DiskGiB     *float64 `bson:"disk_gib,omitempty"`
	HostAssetID string   `bson:"host_asset_id,omitempty"`
	Cluster     string   `bson:"cluster"`
	Instance    string   `bson:"instance"`
	CreatedAt   string   `bson:"created_at"`
	Revision    int64    `bson:"revision"`
	Active      bool     `bson:"active"`
	Tags        []string `bson:"tags"`
}

type mongoInventoryMachineDoc struct {
	ID        string                     `bson:"_id,omitempty"`
	Kind      string                     `bson:"kind"`
	Status    string                     `bson:"status"`
	UpdatedAt string                     `bson:"updated_at"`
	Target    mongoResourceCatalogTarget `bson:"target"`
	Machine   mongoMachineAssetRecord    `bson:"machine"`
}

type mongoInventoryImportAttemptRecord struct {
	BatchID   string `bson:"batch_id"`
	AttemptID int64  `bson:"attempt_id"`
	Receipt   string `bson:"receipt"`
}

type mongoInventoryImportAttemptDoc struct {
	ID        string                            `bson:"_id,omitempty"`
	Kind      string                            `bson:"kind"`
	UpdatedAt string                            `bson:"updated_at"`
	Attempt   mongoInventoryImportAttemptRecord `bson:"attempt"`
}

type mongoMachineCredentialRecord struct {
	AssetID      string `bson:"asset_id"`
	CredentialID string `bson:"credential_id"`
	SSHPort      int    `bson:"ssh_port"`
	Username     string `bson:"username"`
	UpdatedBy    string `bson:"updated_by"`
	UpdatedAt    string `bson:"updated_at"`
}

type mongoMachineCredentialDoc struct {
	ID        string                       `bson:"_id,omitempty"`
	Kind      string                       `bson:"kind"`
	UpdatedAt string                       `bson:"updated_at"`
	Binding   mongoMachineCredentialRecord `bson:"binding"`
}

type mongoMachineLoginAccountRecord struct {
	AssetID      string `bson:"asset_id"`
	Username     string `bson:"username"`
	CredentialID string `bson:"credential_id"`
	VersionID    string `bson:"version_id"`
}

type mongoMachineLoginAccountDoc struct {
	ID        string                         `bson:"_id,omitempty"`
	Kind      string                         `bson:"kind"`
	UpdatedAt string                         `bson:"updated_at"`
	Account   mongoMachineLoginAccountRecord `bson:"account"`
}

type mongoMachineLoginKeyDoc struct {
	ID     string `bson:"_id,omitempty"`
	Kind   string `bson:"kind"`
	KeyMAC string `bson:"key_mac"`
}

func (s *MongoGatewayStore) VerifyCredentialRefActiveGlobally(ctx context.Context, credName string, requiredUse CredentialUse) error {
	return s.verifyMongoCredentialRef(ctx, credName, requiredUse, "", "", false)
}

func (s *MongoGatewayStore) VerifyCredentialRefBoundForTarget(ctx context.Context, credName string, requiredUse CredentialUse, cluster, instance string) error {
	return s.verifyMongoCredentialRef(ctx, credName, requiredUse, cluster, instance, true)
}

func (s *MongoGatewayStore) verifyMongoCredentialRef(
	ctx context.Context,
	credName string,
	requiredUse CredentialUse,
	cluster, instance string,
	requireTarget bool,
) error {
	if s == nil || s.database == nil {
		return ErrCredentialGrantDenied
	}
	var credDoc mongoCredentialAggregateDoc
	err := s.Collection("credentials").FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.name", Value: credName},
		{Key: "credential.state", Value: string(CredentialStateActive)},
	}).Decode(&credDoc)
	if err != nil {
		return ErrCredentialGrantDenied
	}
	if _, verErr := s.ActiveCredentialVersion(credDoc.Credential.ID); verErr != nil {
		return ErrCredentialGrantDenied
	}
	cursor, err := s.Collection("credentials").Find(ctx, bson.D{
		{Key: "kind", Value: "credential_grant"},
		{Key: "grant.credential_id", Value: credDoc.Credential.ID},
		{Key: "grant.state", Value: string(CredentialStateActive)},
	})
	if err != nil {
		return err
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var grantDoc mongoCredentialLifecycleDoc
		if cursor.Decode(&grantDoc) != nil {
			continue
		}
		var scope CredentialGrantScope
		if json.Unmarshal([]byte(grantDoc.Grant.ScopeJSON), &scope) != nil {
			continue
		}
		scope = normalizeCredentialGrantScope(scope)
		if requireTarget && (scope.Cluster != cluster || scope.Instance != instance) {
			continue
		}
		if scope.Use == "" {
			scope.Use = credentialUseForType(CredentialType(credDoc.Credential.Type))
		}
		if requiredUse != "" && scope.Use != requiredUse {
			continue
		}
		return nil
	}
	if err := cursor.Err(); err != nil {
		return err
	}
	return ErrCredentialGrantDenied
}

func (s *MongoGatewayStore) machineFromMongoDoc(
	ctx context.Context,
	rec mongoMachineAssetRecord,
	agentStatuses map[string]mongoAgentStatusRecord,
	loginAccounts map[string]json.RawMessage,
	includeLogins bool,
) inventoryMachine {
	tags := rec.Tags
	if tags == nil {
		tags = []string{}
	} else {
		tags = append([]string(nil), tags...)
		sort.Strings(tags)
	}
	targetStatus := "unbound"
	lastSeen := ""
	if rec.Cluster != "" {
		targetStatus = "offline"
		if st, ok := agentStatuses[rec.Cluster+"\x00"+rec.Instance]; ok {
			if st.Status != "" {
				targetStatus = st.Status
			}
			lastSeen = st.LastSeen
		}
	}
	var logins json.RawMessage
	if includeLogins {
		if raw, ok := loginAccounts[rec.AssetID]; ok {
			logins = raw
		} else {
			logins = json.RawMessage("[]")
		}
	}
	return inventoryMachine{
		machineInventoryInput: machineInventoryInput{
			Tags:        tags,
			AssetID:     rec.AssetID,
			Name:        rec.Name,
			Kind:        rec.Kind,
			Address:     rec.Address,
			CPUCount:    rec.CPUCount,
			MemoryGiB:   rec.MemoryGiB,
			DiskGiB:     rec.DiskGiB,
			HostAssetID: rec.HostAssetID,
			Cluster:     rec.Cluster,
			Instance:    rec.Instance,
			CreatedAt:   rec.CreatedAt,
		},
		Revision:      rec.Revision,
		TargetStatus:  targetStatus,
		LastSeen:      lastSeen,
		LoginAccounts: logins,
	}
}

func (s *MongoGatewayStore) loadMongoAgentStatusesMap(ctx context.Context) (map[string]mongoAgentStatusRecord, error) {
	out := map[string]mongoAgentStatusRecord{}
	cursor, err := s.Collection("targets").Find(ctx, bson.D{{Key: "kind", Value: "agent_status"}})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var doc mongoTargetAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		out[doc.Agent.Cluster+"\x00"+doc.Agent.Instance] = doc.Agent
	}
	return out, cursor.Err()
}

func (s *MongoGatewayStore) loadMongoLoginAccountsMap(ctx context.Context) (map[string]json.RawMessage, error) {
	type accountRow struct {
		Username     string `json:"username"`
		CredentialID string `json:"credential_id"`
	}
	grouped := map[string][]accountRow{}
	cursor, err := s.Collection("credentials").Find(ctx, bson.D{{Key: "kind", Value: "inventory_machine_login_account"}})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	for cursor.Next(ctx) {
		var doc mongoMachineLoginAccountDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		grouped[doc.Account.AssetID] = append(grouped[doc.Account.AssetID], accountRow{
			Username:     doc.Account.Username,
			CredentialID: doc.Account.CredentialID,
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	out := make(map[string]json.RawMessage, len(grouped))
	for assetID, rows := range grouped {
		sort.Slice(rows, func(i, j int) bool { return rows[i].Username < rows[j].Username })
		raw, _ := json.Marshal(rows)
		out[assetID] = raw
	}
	return out, nil
}

func (s *MongoGatewayStore) populateMongoMachineSSHCredentials(ctx context.Context, machines []inventoryMachine) error {
	if len(machines) == 0 {
		return nil
	}
	indexByAsset := make(map[string]int, len(machines))
	assetIDs := make(bson.A, 0, len(machines))
	for i, m := range machines {
		indexByAsset[m.AssetID] = i
		assetIDs = append(assetIDs, m.AssetID)
	}
	bCursor, err := s.Collection("credentials").Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine_credential"},
		{Key: "binding.asset_id", Value: bson.D{{Key: "$in", Value: assetIDs}}},
	})
	if err != nil {
		return err
	}
	defer bCursor.Close(ctx)

	var bindings []mongoMachineCredentialRecord
	credIDs := bson.A{}
	credSeen := map[string]bool{}
	for bCursor.Next(ctx) {
		var doc mongoMachineCredentialDoc
		if err := bCursor.Decode(&doc); err != nil {
			continue
		}
		bindings = append(bindings, doc.Binding)
		if doc.Binding.CredentialID != "" && !credSeen[doc.Binding.CredentialID] {
			credSeen[doc.Binding.CredentialID] = true
			credIDs = append(credIDs, doc.Binding.CredentialID)
		}
	}
	if len(bindings) == 0 {
		return bCursor.Err()
	}

	credsByID := map[string]mongoCredentialRecord{}
	if len(credIDs) > 0 {
		cCursor, err := s.Collection("credentials").Find(ctx, bson.D{
			{Key: "kind", Value: "credential"},
			{Key: "credential.id", Value: bson.D{{Key: "$in", Value: credIDs}}},
			{Key: "credential.scope", Value: bson.D{{Key: "$ne", Value: string(machineVaultScope)}}},
		})
		if err != nil {
			return err
		}
		for cCursor.Next(ctx) {
			var doc mongoCredentialAggregateDoc
			if cCursor.Decode(&doc) == nil {
				credsByID[doc.Credential.ID] = doc.Credential
			}
		}
		_ = cCursor.Close(ctx)
	}

	for _, b := range bindings {
		port := b.SSHPort
		if port <= 0 {
			port = 22
		}
		credName := ""
		credState := "revoked"
		if cred, ok := credsByID[b.CredentialID]; ok {
			credName = cred.Name
			credState = cred.State
		}
		if idx, ok := indexByAsset[b.AssetID]; ok {
			copyBinding := machineSSHCredentialBinding{
				CredentialID:    b.CredentialID,
				CredentialName:  credName,
				CredentialState: credState,
				SSHPort:         port,
				Username:        b.Username,
				UpdatedBy:       b.UpdatedBy,
				UpdatedAt:       b.UpdatedAt,
			}
			machines[idx].SSHCredential = &copyBinding
		}
	}
	return nil
}

func (s *MongoGatewayStore) populateMongoMachineSampleTimestamps(ctx context.Context, machines []inventoryMachine) {
	if len(machines) == 0 {
		return
	}
	runs := s.Collection("runs")
	obs := s.Collection("observations")
	for i := range machines {
		m := &machines[i]
		if m.Cluster == "" || m.Instance == "" {
			continue
		}
		var best int64
		var snapDoc struct {
			Snap struct {
				CollectedAtMs int64 `bson:"collected_at_ms"`
			} `bson:"snap"`
		}
		if err := runs.FindOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "monitor_resource_snapshot"},
				{Key: "snap.cluster", Value: m.Cluster},
				{Key: "snap.instance", Value: m.Instance},
				{Key: "snap.asset_kind", Value: bson.D{{Key: "$in", Value: bson.A{"vm", "physical"}}}},
				{Key: "snap.asset_id", Value: bson.D{{Key: "$in", Value: bson.A{m.AssetID, m.Instance}}}},
				{Key: "snap.status", Value: bson.D{{Key: "$in", Value: bson.A{"ok", "warning", "critical"}}}},
			},
			options.FindOne().SetSort(bson.D{{Key: "snap.collected_at_ms", Value: -1}}),
		).Decode(&snapDoc); err == nil && snapDoc.Snap.CollectedAtMs > best {
			best = snapDoc.Snap.CollectedAtMs
		}

		var sampleDoc struct {
			Sample struct {
				AtMs int64 `bson:"at_ms"`
			} `bson:"sample"`
		}
		if err := obs.FindOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "asset_monitor_sample"},
				{Key: "target.cluster", Value: m.Cluster},
				{Key: "target.instance", Value: m.Instance},
				{Key: "sample.type", Value: bson.D{{Key: "$in", Value: bson.A{"machine", "os", "kernel"}}}},
				{Key: "sample.asset_id", Value: bson.D{{Key: "$in", Value: bson.A{m.AssetID, m.Instance}}}},
				{Key: "sample.status", Value: "ok"},
			},
			options.FindOne().SetSort(bson.D{{Key: "sample.at_ms", Value: -1}}),
		).Decode(&sampleDoc); err == nil && sampleDoc.Sample.AtMs > best {
			best = sampleDoc.Sample.AtMs
		}

		if best > 0 {
			v := best
			m.LastSampleMs = &v
		}
	}
}

func (s *MongoGatewayStore) ReadMachineInventory(r *http.Request, auth TokenAuth) (any, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	ctx := r.Context()
	query := r.URL.Query()
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, err
	}

	if query.Has("batch_id") {
		if !active || !isAdmin {
			return nil, machineInventoryProblem{http.StatusForbidden, "inventory_forbidden", "platform administrator required"}
		}
		batchID := query.Get("batch_id")
		filter := bson.D{
			{Key: "kind", Value: "inventory_import_attempt"},
			{Key: "attempt.batch_id", Value: batchID},
		}
		if rawAttempt := strings.TrimSpace(query.Get("attempt_id")); rawAttempt != "" {
			attemptID, pErr := strconv.ParseInt(rawAttempt, 10, 64)
			if pErr != nil {
				return nil, machineInventoryProblem{http.StatusNotFound, "batch_not_found", "batch attempt not found"}
			}
			filter = append(filter, bson.E{Key: "attempt.attempt_id", Value: attemptID})
		}
		var doc mongoInventoryImportAttemptDoc
		err := s.Collection("assets").FindOne(
			ctx,
			filter,
			options.FindOne().SetSort(bson.D{{Key: "attempt.attempt_id", Value: -1}}),
		).Decode(&doc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, machineInventoryProblem{http.StatusNotFound, "batch_not_found", "batch attempt not found"}
		}
		if err != nil {
			return nil, err
		}
		return decodeInventoryReceipt(doc.Attempt.Receipt, batchID, doc.Attempt.AttemptID)
	}

	tags, err := normalizeMachineTags(query["tag"])
	if err != nil {
		return nil, err
	}
	if !active {
		return map[string]any{"machines": []inventoryMachine{}}, nil
	}

	filter := bson.D{{Key: "kind", Value: "inventory_machine"}}
	if len(tags) > 0 {
		tagArr := make(bson.A, 0, len(tags))
		for _, tag := range tags {
			tagArr = append(tagArr, tag)
		}
		filter = append(filter, bson.E{Key: "machine.tags", Value: bson.D{{Key: "$all", Value: tagArr}}})
	}
	cursor, err := s.Collection("assets").Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "machine.asset_id", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var recs []mongoMachineAssetRecord
	byID := map[string]mongoMachineAssetRecord{}
	for cursor.Next(ctx) {
		var doc mongoInventoryMachineDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, err
		}
		recs = append(recs, doc.Machine)
		byID[doc.Machine.AssetID] = doc.Machine
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}

	statuses, err := s.loadMongoAgentStatusesMap(ctx)
	if err != nil {
		return nil, err
	}
	var logins map[string]json.RawMessage
	if isAdmin {
		logins, err = s.loadMongoLoginAccountsMap(ctx)
		if err != nil {
			return nil, err
		}
	}

	machines := make([]inventoryMachine, 0, len(recs))
	for _, rec := range recs {
		if !isAdmin {
			if rec.Cluster == "" || rec.Instance == "" {
				continue
			}
			allowed, gErr := s.userHasGrantInContext(ctx, auth.UserID, rec.Cluster, rec.Instance)
			if gErr != nil {
				return nil, gErr
			}
			if !allowed {
				continue
			}
			if rec.HostAssetID != "" {
				host, ok := byID[rec.HostAssetID]
				if ok && host.Cluster != "" && host.Instance != "" {
					hostOK, hErr := s.userHasGrantInContext(ctx, auth.UserID, host.Cluster, host.Instance)
					if hErr != nil {
						return nil, hErr
					}
					if !hostOK {
						rec.HostAssetID = ""
					}
				} else {
					rec.HostAssetID = ""
				}
			}
		}
		machines = append(machines, s.machineFromMongoDoc(ctx, rec, statuses, logins, isAdmin))
	}

	s.populateMongoMachineSampleTimestamps(ctx, machines)
	if err := s.populateMongoMachineSSHCredentials(ctx, machines); err != nil {
		return nil, err
	}
	if credFilter := strings.TrimSpace(query.Get("credential_id")); credFilter != "" {
		filtered := make([]inventoryMachine, 0, len(machines))
		for _, m := range machines {
			if m.SSHCredential != nil && (m.SSHCredential.CredentialID == credFilter || m.SSHCredential.CredentialName == credFilter) {
				filtered = append(filtered, m)
			}
		}
		machines = filtered
	}
	return map[string]any{"machines": machines}, nil
}

func (s *MongoGatewayStore) PostMachineInventory(ctx context.Context, auth TokenAuth, req machineInventoryRequest, parseErr error) (any, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	action := "request"
	switch req.Action {
	case "create", "update", "preview", "import", "bind_credential", "unbind_credential":
		action = req.Action
	}
	event := AuditEvent{Action: GatewayAction("inventory:machine:" + action), Session: "machine-inventory"}.withAuth(auth)
	if req.Machine != nil && safeMachineID(req.Machine.AssetID) {
		event.CommandSummary = "asset_id=" + req.Machine.AssetID
	}
	auditID, err := s.StartAudit(event)
	if err != nil {
		return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
	}

	var result any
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

		finish := AuditFinish{Status: "success"}
		switch {
		case req.Action == "bind_credential":
			res, fin, e := s.applyMongoMachineBindCredential(txCtx, auth, req)
			if e != nil {
				return e
			}
			result, finish = res, fin
		case req.Action == "unbind_credential":
			res, fin, e := s.applyMongoMachineUnbindCredential(txCtx, req)
			if e != nil {
				return e
			}
			result, finish = res, fin
		case req.Machine != nil:
			m, e := s.saveMongoInventoryMachine(txCtx, *req.Machine, req.ExpectedRevision)
			if e != nil {
				return e
			}
			finish.Cluster, finish.Instance = m.Cluster, m.Instance
			finish.CommandSummary = "asset_id=" + m.AssetID
			result = map[string]any{"machine": m}
		default:
			batch, e := s.runMongoInventoryBatch(txCtx, req, auditID, auth)
			if e != nil {
				return e
			}
			if _, e := s.Collection("audit_events").UpdateOne(
				txCtx,
				bson.D{{Key: "kind", Value: "audit_event"}, {Key: "audit.id", Value: auditID}},
				bson.D{{Key: "$set", Value: bson.D{{Key: "audit.correlation_id", Value: batch.BatchID}}}},
			); e != nil {
				return machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
			}
			counts := map[string]int{}
			for _, row := range batch.Rows {
				counts[row.Status]++
			}
			finish.CommandSummary = fmt.Sprintf("batch_id=%s new=%d imported=%d duplicate=%d error=%d", batch.BatchID, counts["new"], counts["imported"], counts["duplicate"], counts["error"])
			result = batch
		}

		if e := s.finishAuditInContext(txCtx, auditID, finish); e != nil {
			return machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
		}
		return nil
	})
	if err != nil {
		p := publicInventoryProblem(err)
		status := "error"
		if p.status == http.StatusForbidden {
			status = "forbidden"
		}
		if finErr := s.FinishAudit(auditID, AuditFinish{Status: status, Error: p.code}); finErr != nil {
			return nil, machineInventoryProblem{http.StatusServiceUnavailable, "audit_unavailable", "audit unavailable"}
		}
	}
	return result, err
}

func (s *MongoGatewayStore) saveMongoInventoryMachine(ctx context.Context, m machineInventoryInput, revision *int64) (inventoryMachine, error) {
	var empty inventoryMachine
	var tagErr error
	if m.Tags, tagErr = normalizeMachineTags(m.Tags); tagErr != nil {
		return empty, tagErr
	}
	if normalized, issue := normalizeMachineCreatedAt(m.CreatedAt); issue != nil {
		return empty, *issue
	} else {
		m.CreatedAt = normalized
	}
	if issue := m.validate(); issue != nil {
		return empty, *issue
	}

	assets := s.Collection("assets")
	var existingDoc mongoInventoryMachineDoc
	err := assets.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: m.AssetID},
	}).Decode(&existingDoc)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return empty, err
	}
	switch {
	case revision == nil && err == nil:
		return empty, machineInventoryProblem{http.StatusConflict, "asset_id_exists", "asset_id already exists"}
	case revision != nil && errors.Is(err, mongo.ErrNoDocuments):
		return empty, machineInventoryProblem{http.StatusNotFound, "machine_not_found", "machine not found"}
	case revision != nil && existingDoc.Machine.Revision != *revision:
		return empty, machineInventoryProblem{http.StatusConflict, "revision_conflict", "revision changed; reload the machine"}
	}

	if m.HostAssetID != "" {
		var hostDoc mongoInventoryMachineDoc
		hErr := assets.FindOne(ctx, bson.D{
			{Key: "kind", Value: "inventory_machine"},
			{Key: "machine.asset_id", Value: m.HostAssetID},
		}).Decode(&hostDoc)
		if errors.Is(hErr, mongo.ErrNoDocuments) || (hErr == nil && hostDoc.Machine.Kind != "physical") {
			return empty, machineBadRequest("invalid_host_asset_id", inventoryHostRequired)
		}
		if hErr != nil {
			return empty, hErr
		}
	}

	if m.Cluster != "" {
		count, tErr := s.Collection("targets").CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: m.Cluster},
			{Key: "target.instance", Value: m.Instance},
			{Key: "agent.archived_at", Value: ""},
		}, options.Count().SetLimit(1))
		if tErr != nil {
			return empty, tErr
		}
		if count == 0 {
			return empty, machineBadRequest("target_not_registered", "cluster and instance must match a registered, unarchived target")
		}
	}

	nowText := formatTime(time.Now().UTC())
	tags := m.Tags
	if revision == nil {
		createdAt := m.CreatedAt
		if createdAt == "" {
			createdAt = nowText
		}
		if tags == nil {
			tags = []string{}
		}
		rec := mongoMachineAssetRecord{
			AssetID:     m.AssetID,
			Name:        m.Name,
			Kind:        m.Kind,
			Address:     m.Address,
			CPUCount:    m.CPUCount,
			MemoryGiB:   m.MemoryGiB,
			DiskGiB:     m.DiskGiB,
			HostAssetID: m.HostAssetID,
			Cluster:     m.Cluster,
			Instance:    m.Instance,
			CreatedAt:   createdAt,
			Revision:    1,
			Active:      true,
			Tags:        tags,
		}
		doc := mongoInventoryMachineDoc{
			ID:        "inventory_machine:" + m.AssetID,
			Kind:      "inventory_machine",
			Status:    "active",
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: m.Cluster, Instance: m.Instance},
			Machine:   rec,
		}
		if _, err := assets.InsertOne(ctx, doc); err != nil {
			if mongo.IsDuplicateKeyError(err) {
				return empty, machineInventoryProblem{http.StatusConflict, "asset_id_exists", "asset_id already exists"}
			}
			return empty, err
		}
	} else {
		if existingDoc.Machine.Kind == "physical" && m.Kind == "vm" {
			vmCount, cErr := assets.CountDocuments(ctx, bson.D{
				{Key: "kind", Value: "inventory_machine"},
				{Key: "machine.host_asset_id", Value: m.AssetID},
			}, options.Count().SetLimit(1))
			if cErr != nil {
				return empty, cErr
			}
			if vmCount > 0 {
				return empty, machineInventoryProblem{http.StatusConflict, "host_in_use", "kind cannot change while VMs reference this host"}
			}
		}
		createdAt := existingDoc.Machine.CreatedAt
		if m.CreatedAt != "" {
			createdAt = m.CreatedAt
		}
		if tags == nil {
			tags = existingDoc.Machine.Tags
		}
		if tags == nil {
			tags = []string{}
		}
		rec := mongoMachineAssetRecord{
			AssetID:     m.AssetID,
			Name:        m.Name,
			Kind:        m.Kind,
			Address:     m.Address,
			CPUCount:    m.CPUCount,
			MemoryGiB:   m.MemoryGiB,
			DiskGiB:     m.DiskGiB,
			HostAssetID: m.HostAssetID,
			Cluster:     m.Cluster,
			Instance:    m.Instance,
			CreatedAt:   createdAt,
			Revision:    *revision + 1,
			Active:      true,
			Tags:        tags,
		}
		res, err := assets.ReplaceOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "inventory_machine"},
				{Key: "machine.asset_id", Value: m.AssetID},
				{Key: "machine.revision", Value: *revision},
			},
			mongoInventoryMachineDoc{
				ID:        "inventory_machine:" + m.AssetID,
				Kind:      "inventory_machine",
				Status:    "active",
				UpdatedAt: nowText,
				Target:    mongoResourceCatalogTarget{Cluster: m.Cluster, Instance: m.Instance},
				Machine:   rec,
			},
		)
		if err != nil {
			return empty, err
		}
		if res.MatchedCount != 1 {
			return empty, machineInventoryProblem{http.StatusConflict, "revision_conflict", "revision changed; reload the machine"}
		}
	}

	var savedDoc mongoInventoryMachineDoc
	if err := assets.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: m.AssetID},
	}).Decode(&savedDoc); err != nil {
		return empty, err
	}
	statuses, err := s.loadMongoAgentStatusesMap(ctx)
	if err != nil {
		return empty, err
	}
	logins, err := s.loadMongoLoginAccountsMap(ctx)
	if err != nil {
		return empty, err
	}
	return s.machineFromMongoDoc(ctx, savedDoc.Machine, statuses, logins, true), nil
}

func (s *MongoGatewayStore) lookupMongoManagedSSHCredential(ctx context.Context, ref string) (CredentialResource, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || !validCredentialMetadataToken(ref, 128) {
		return CredentialResource{}, machineBadRequest("invalid_credential_id", "credential_id must be a valid credential identifier or name")
	}
	cursor, err := s.Collection("credentials").Find(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.scope", Value: bson.D{{Key: "$ne", Value: string(machineVaultScope)}}},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: "credential.id", Value: ref}},
			bson.D{{Key: "credential.name", Value: ref}},
		}},
	})
	if err != nil {
		return CredentialResource{}, err
	}
	defer cursor.Close(ctx)
	var matches []CredentialResource
	for cursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if err := cursor.Decode(&doc); err != nil {
			return CredentialResource{}, err
		}
		matches = append(matches, credentialResourceFromMongo(doc.Credential))
	}
	if err := cursor.Err(); err != nil {
		return CredentialResource{}, err
	}
	if len(matches) == 0 {
		return CredentialResource{}, machineInventoryProblem{http.StatusNotFound, "credential_not_found", "managed credential not found"}
	}
	if len(matches) > 1 {
		return CredentialResource{}, machineInventoryProblem{http.StatusConflict, "credential_ambiguous", "multiple credentials match this name; specify credential id"}
	}
	res := matches[0]
	if res.State != CredentialStateActive {
		return CredentialResource{}, machineInventoryProblem{http.StatusConflict, "credential_revoked", "credential is not active"}
	}
	if res.Type != CredentialTypeOpaque {
		return CredentialResource{}, machineBadRequest("credential_type_unsupported", "machine SSH binding requires an opaque managed credential")
	}
	return res, nil
}

func (s *MongoGatewayStore) applyMongoMachineBindCredential(ctx context.Context, auth TokenAuth, req machineInventoryRequest) (map[string]any, AuditFinish, error) {
	assetIDs, err := normalizeMachineAssetIDs(req.AssetIDs, maxMachineCredentialBatch)
	if err != nil {
		return nil, AuditFinish{}, err
	}
	port := 22
	if req.SSHPort != nil {
		if *req.SSHPort < 1 || *req.SSHPort > 65535 {
			return nil, AuditFinish{}, machineBadRequest("invalid_ssh_port", "ssh_port must be between 1 and 65535")
		}
		port = *req.SSHPort
	}
	username := ""
	if req.Username != nil {
		username = strings.TrimSpace(*req.Username)
		if len(username) > 128 || !inventoryMetadata(username) {
			return nil, AuditFinish{}, machineBadRequest("invalid_username", "username must be a short identifier without credential material")
		}
	}
	cluster, instance := "", ""
	if req.Cluster != nil {
		cluster = strings.TrimSpace(*req.Cluster)
	}
	if req.Instance != nil {
		instance = strings.TrimSpace(*req.Instance)
	}
	if (cluster == "") != (instance == "") {
		return nil, AuditFinish{}, machineBadRequest("invalid_target", "cluster and instance must be provided together")
	}
	if cluster != "" {
		if cluster == "*" || instance == "*" || !inventoryMetadata(cluster) || !inventoryMetadata(instance) {
			return nil, AuditFinish{}, machineBadRequest("invalid_target", "cluster and instance must identify a registered target")
		}
		targetExists, tErr := s.Collection("targets").CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "agent_status"},
			{Key: "target.cluster", Value: cluster},
			{Key: "target.instance", Value: instance},
			{Key: "agent.archived_at", Value: ""},
		}, options.Count().SetLimit(1))
		if tErr != nil {
			return nil, AuditFinish{}, tErr
		}
		if targetExists == 0 {
			return nil, AuditFinish{}, machineBadRequest("target_not_registered", "cluster and instance must match a registered, unarchived target")
		}
	}

	cred, err := s.lookupMongoManagedSSHCredential(ctx, req.CredentialID)
	if err != nil {
		return nil, AuditFinish{}, err
	}

	assets := s.Collection("assets")
	for _, id := range assetIDs {
		cnt, err := assets.CountDocuments(ctx, bson.D{
			{Key: "kind", Value: "inventory_machine"},
			{Key: "machine.asset_id", Value: id},
		}, options.Count().SetLimit(1))
		if err != nil {
			return nil, AuditFinish{}, err
		}
		if cnt == 0 {
			return nil, AuditFinish{}, machineInventoryProblem{http.StatusNotFound, "machine_not_found", fmt.Sprintf("machine %s not found", id)}
		}
	}

	now := formatTime(time.Now().UTC())
	credsColl := s.Collection("credentials")
	for _, id := range assetIDs {
		if _, err := credsColl.UpdateOne(
			ctx,
			bson.D{
				{Key: "kind", Value: "inventory_machine_credential"},
				{Key: "binding.asset_id", Value: id},
			},
			bson.D{
				{Key: "$setOnInsert", Value: bson.D{
					{Key: "_id", Value: "inventory_machine_credential:" + id},
					{Key: "kind", Value: "inventory_machine_credential"},
					{Key: "binding.asset_id", Value: id},
				}},
				{Key: "$set", Value: bson.D{
					{Key: "updated_at", Value: now},
					{Key: "binding.credential_id", Value: cred.ID},
					{Key: "binding.ssh_port", Value: port},
					{Key: "binding.username", Value: username},
					{Key: "binding.updated_by", Value: auth.UserID},
					{Key: "binding.updated_at", Value: now},
				}},
			},
			options.UpdateOne().SetUpsert(true),
		); err != nil {
			return nil, AuditFinish{}, err
		}
		if cluster != "" {
			if _, err := assets.UpdateOne(
				ctx,
				bson.D{
					{Key: "kind", Value: "inventory_machine"},
					{Key: "machine.asset_id", Value: id},
				},
				bson.D{
					{Key: "$set", Value: bson.D{
						{Key: "updated_at", Value: now},
						{Key: "target.cluster", Value: cluster},
						{Key: "target.instance", Value: instance},
						{Key: "machine.cluster", Value: cluster},
						{Key: "machine.instance", Value: instance},
					}},
					{Key: "$inc", Value: bson.D{{Key: "machine.revision", Value: int64(1)}}},
				},
			); err != nil {
				return nil, AuditFinish{}, err
			}
		}
	}

	activeVersionCount, _ := credsColl.CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.credential_id", Value: cred.ID},
		{Key: "version.state", Value: string(CredentialVersionActive)},
	}, options.Count().SetLimit(1))

	grantReady := false
	if cluster != "" && activeVersionCount > 0 {
		gCursor, gErr := credsColl.Find(ctx, bson.D{
			{Key: "kind", Value: "credential_grant"},
			{Key: "grant.credential_id", Value: cred.ID},
			{Key: "grant.state", Value: string(CredentialStateActive)},
		})
		if gErr == nil {
			for gCursor.Next(ctx) {
				var gDoc mongoCredentialLifecycleDoc
				if gCursor.Decode(&gDoc) == nil {
					var sc CredentialGrantScope
					if json.Unmarshal([]byte(gDoc.Grant.ScopeJSON), &sc) == nil {
						sc = normalizeCredentialGrantScope(sc)
						if sc.Cluster == cluster && sc.Instance == instance && sc.Use == CredentialUseOpaqueSecret {
							grantReady = true
							break
						}
					}
				}
			}
			_ = gCursor.Close(ctx)
		}
	}

	finish := AuditFinish{
		Status:         "success",
		Cluster:        cluster,
		Instance:       instance,
		CommandSummary: fmt.Sprintf("credential_id=%s count=%d port=%d", cred.ID, len(assetIDs), port),
	}
	res := map[string]any{
		"bound":          len(assetIDs),
		"asset_ids":      assetIDs,
		"credential_id":  cred.ID,
		"credential":     cred.Name,
		"ssh_port":       port,
		"username":       username,
		"active_version": activeVersionCount > 0,
		"grant_ready":    grantReady,
	}
	if cluster != "" {
		res["cluster"] = cluster
		res["instance"] = instance
	}
	return res, finish, nil
}

func (s *MongoGatewayStore) applyMongoMachineUnbindCredential(ctx context.Context, req machineInventoryRequest) (map[string]any, AuditFinish, error) {
	assetIDs, err := normalizeMachineAssetIDs(req.AssetIDs, maxMachineCredentialBatch)
	if err != nil {
		return nil, AuditFinish{}, err
	}
	if _, err := s.Collection("credentials").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine_credential"},
		{Key: "binding.asset_id", Value: bson.D{{Key: "$in", Value: assetIDs}}},
	}); err != nil {
		return nil, AuditFinish{}, err
	}
	finish := AuditFinish{
		Status:         "success",
		CommandSummary: fmt.Sprintf("unbound_count=%d", len(assetIDs)),
	}
	return map[string]any{
		"unbound":   len(assetIDs),
		"asset_ids": assetIDs,
	}, finish, nil
}

func (s *MongoGatewayStore) runMongoInventoryBatch(ctx context.Context, req machineInventoryRequest, auditID int64, auth TokenAuth) (inventoryBatch, error) {
	withLogins := req.Scope != nil && *req.Scope == machineLoginScope
	rows, err := parseInventoryCSV(*req.CSV, withLogins)
	if err != nil {
		return inventoryBatch{}, err
	}
	confirmation := req.PreviewToken
	if req.Action == "import" && (confirmation == nil || *confirmation == "") {
		return inventoryBatch{}, machineBadRequest("preview_token_required", "preview the CSV before confirming the import")
	}
	if req.Action == "preview" && confirmation != nil {
		return inventoryBatch{}, machineBadRequest("invalid_inventory_request", "preview_token is only accepted on import")
	}
	if err := s.classifyMongoInventoryRows(ctx, rows); err != nil {
		return inventoryBatch{}, err
	}

	var batch inventoryBatch
	var token string
	if withLogins {
		batch, token, err = s.planMongoMachineLoginBatch(ctx, *req.CSV, rows)
		if err != nil {
			return inventoryBatch{}, err
		}
	} else {
		batch = metadataBatch(inventoryBatchContent{BatchID: inventoryBatchID(*req.CSV)})
		token = inventoryPreviewToken(batch.BatchID, rows)
	}

	if confirmation == nil {
		batch.PreviewToken = token
	} else {
		if *confirmation != token {
			return inventoryBatch{}, machineInventoryProblem{http.StatusConflict, "preview_stale", "preview changed; preview the CSV again before confirming"}
		}
		if withLogins {
			if err := s.importMongoMachineLoginBatch(ctx, rows, &batch.CredentialResult, auth); err != nil {
				return inventoryBatch{}, err
			}
		} else if err := s.importMongoInventoryRows(ctx, rows); err != nil {
			return inventoryBatch{}, err
		}
	}

	batch.Rows = make([]inventoryRowResult, len(rows))
	for i, row := range rows {
		batch.Rows[i] = row.result
	}
	if confirmation != nil {
		batch.AttemptID = auditID
		receipt, err := json.Marshal(batch)
		if err != nil {
			return inventoryBatch{}, err
		}
		attemptDoc := mongoInventoryImportAttemptDoc{
			ID:        "inventory_import_attempt:" + batch.BatchID + ":" + strconv.FormatInt(auditID, 10),
			Kind:      "inventory_import_attempt",
			UpdatedAt: formatTime(time.Now().UTC()),
			Attempt: mongoInventoryImportAttemptRecord{
				BatchID:   batch.BatchID,
				AttemptID: auditID,
				Receipt:   string(receipt),
			},
		}
		if _, err := s.Collection("assets").InsertOne(ctx, attemptDoc); err != nil {
			return inventoryBatch{}, err
		}
	}
	return batch, nil
}

func (s *MongoGatewayStore) classifyMongoInventoryRows(ctx context.Context, rows []inventoryCSVRow) error {
	first := map[string]int{}
	conflicts := map[string]string{}
	for i, row := range rows {
		id := row.result.AssetID
		if id == "" || row.referenceOnly {
			continue
		}
		j, ok := first[id]
		if !ok {
			first[id] = i
			continue
		}
		field := inventoryDifference(rows[j].machine, row.machine, false)
		if field != "" {
			conflicts[id] = field
		} else if (row.result.Status == "error") != (rows[j].result.Status == "error") {
			conflicts[id] = "asset_id"
		}
	}

	assets := s.Collection("assets")
	findMachine := func(assetID string) (mongoMachineAssetRecord, bool, error) {
		var doc mongoInventoryMachineDoc
		err := assets.FindOne(ctx, bson.D{
			{Key: "kind", Value: "inventory_machine"},
			{Key: "machine.asset_id", Value: assetID},
		}).Decode(&doc)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return mongoMachineAssetRecord{}, false, nil
		}
		if err != nil {
			return mongoMachineAssetRecord{}, false, err
		}
		return doc.Machine, true, nil
	}

	availableHosts := map[string]bool{}
	for _, kind := range []string{"physical", "vm"} {
		for i := range rows {
			row := &rows[i]
			m := row.machine
			result := &row.result
			if field := conflicts[result.AssetID]; !row.referenceOnly && field != "" {
				result.Status, result.Code, result.Field, result.Message = "error", "batch_asset_conflict", field, "conflicting "+field+" for this asset_id; resolve all rows for this identifier"
			}
			if m.Kind != kind || result.Status == "error" {
				continue
			}
			if j := first[m.AssetID]; j != i {
				if rows[j].result.Status == "error" {
					result.Status, result.Code, result.Field, result.Message = "error", rows[j].result.Code, rows[j].result.Field, rows[j].result.Message
				} else {
					result.Status, result.Code, result.Message = "duplicate", "duplicate_row", "machine metadata matches an earlier row"
				}
				continue
			}
			existing, found, err := findMachine(m.AssetID)
			if err != nil {
				return err
			}
			if found {
				existingInput := machineInventoryInput{
					AssetID:     existing.AssetID,
					Name:        existing.Name,
					Kind:        existing.Kind,
					Address:     existing.Address,
					CPUCount:    existing.CPUCount,
					MemoryGiB:   existing.MemoryGiB,
					DiskGiB:     existing.DiskGiB,
					HostAssetID: existing.HostAssetID,
					CreatedAt:   existing.CreatedAt,
				}
				if field := inventoryDifference(existingInput, m, true); field != "" {
					result.Status, result.Code, result.Field, result.Message = "error", "registered_asset_conflict", field, field+" conflicts with the registered asset; edit it using its current revision"
				} else {
					result.Status, result.Code, result.Message = "duplicate", "already_registered", "asset already registered"
				}
				continue
			}
			if m.HostAssetID != "" && !availableHosts[m.HostAssetID] {
				host, hostFound, err := findMachine(m.HostAssetID)
				if err != nil {
					return err
				}
				if !hostFound || host.Kind != "physical" {
					result.Status, result.Code, result.Message = "error", "invalid_host_asset_id", inventoryHostRequired
					continue
				}
			}
			result.Status, result.Code, result.Message = "new", "ready_to_import", "ready to import"
			if kind == "physical" && result.Status != "error" {
				availableHosts[m.AssetID] = true
			}
		}
	}
	return nil
}

func (s *MongoGatewayStore) importMongoInventoryRows(ctx context.Context, rows []inventoryCSVRow) error {
	assets := s.Collection("assets")
	failed := map[string]inventoryRowResult{}
	nowText := formatTime(time.Now().UTC())
	for _, kind := range []string{"physical", "vm"} {
		for i := range rows {
			row := &rows[i]
			m, result := row.machine, &row.result
			if m.Kind != kind {
				continue
			}
			if previous, ok := failed[m.AssetID]; ok && result.Status == "duplicate" {
				result.Status, result.Code, result.Message = "error", previous.Code, previous.Message
			}
			if result.Status != "new" {
				continue
			}
			if _, ok := failed[m.HostAssetID]; ok {
				result.Status, result.Code, result.Message = "error", "invalid_host_asset_id", inventoryHostRequired
			} else {
				createdAt, issue := normalizeMachineCreatedAt(m.CreatedAt)
				if issue != nil {
					return *issue
				}
				if createdAt == "" {
					createdAt = nowText
				}
				tags := m.Tags
				if tags == nil {
					tags = []string{}
				}
				doc := mongoInventoryMachineDoc{
					ID:        "inventory_machine:" + m.AssetID,
					Kind:      "inventory_machine",
					Status:    "active",
					UpdatedAt: nowText,
					Target:    mongoResourceCatalogTarget{Cluster: m.Cluster, Instance: m.Instance},
					Machine: mongoMachineAssetRecord{
						AssetID:     m.AssetID,
						Name:        m.Name,
						Kind:        m.Kind,
						Address:     m.Address,
						CPUCount:    m.CPUCount,
						MemoryGiB:   m.MemoryGiB,
						DiskGiB:     m.DiskGiB,
						HostAssetID: m.HostAssetID,
						Cluster:     m.Cluster,
						Instance:    m.Instance,
						CreatedAt:   createdAt,
						Revision:    1,
						Active:      true,
						Tags:        tags,
					},
				}
				if _, err := assets.InsertOne(ctx, doc); err != nil {
					if mongo.IsDuplicateKeyError(err) {
						result.Status, result.Code, result.Message = "error", "insert_rejected", "asset_id could not be inserted; check registration constraints"
					} else {
						return err
					}
				} else {
					result.Status, result.Code, result.Message = "imported", "asset_imported", "asset registered"
				}
			}
			if result.Status == "error" {
				failed[m.AssetID] = *result
			}
		}
	}
	return nil
}

func (s *MongoGatewayStore) checkMongoMachineLoginKey(ctx context.Context, initialize bool) error {
	mac, err := (*GatewayStore)(nil).machineLoginMAC("vault-key", "v1")
	if err != nil {
		return err
	}
	credsColl := s.Collection("credentials")
	var keyDoc mongoMachineLoginKeyDoc
	err = credsColl.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine_login_key"},
	}).Decode(&keyDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		count, cErr := credsColl.CountDocuments(ctx, bson.D{{Key: "kind", Value: "inventory_machine_login_account"}}, options.Count().SetLimit(1))
		if cErr != nil {
			return cErr
		}
		if count > 0 {
			return errors.New("machine login vault key marker missing")
		}
		if initialize {
			_, err := credsColl.InsertOne(ctx, mongoMachineLoginKeyDoc{
				ID:     "inventory_machine_login_key:singleton",
				Kind:   "inventory_machine_login_key",
				KeyMAC: mac,
			})
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !hmac.Equal([]byte(keyDoc.KeyMAC), []byte(mac)) {
		return ErrSecretKeyUnavailable
	}
	return nil
}

func (s *MongoGatewayStore) matchMongoMachineLogin(ctx context.Context, assetID, username, password string) (bool, error) {
	credsColl := s.Collection("credentials")
	var acctDoc mongoMachineLoginAccountDoc
	err := credsColl.FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine_login_account"},
		{Key: "account.asset_id", Value: assetID},
		{Key: "account.username", Value: username},
	}).Decode(&acctDoc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var credDoc mongoCredentialAggregateDoc
	if err := credsColl.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.id", Value: acctDoc.Account.CredentialID},
		{Key: "credential.scope", Value: string(machineVaultScope)},
		{Key: "credential.type", Value: string(CredentialTypeOpaque)},
		{Key: "credential.state", Value: string(CredentialStateActive)},
	}).Decode(&credDoc); err != nil {
		return false, err
	}
	var verDoc mongoCredentialAggregateDoc
	if err := credsColl.FindOne(ctx, bson.D{
		{Key: "kind", Value: "credential_version"},
		{Key: "version.id", Value: acctDoc.Account.VersionID},
		{Key: "version.credential_id", Value: credDoc.Credential.ID},
		{Key: "version.state", Value: string(CredentialVersionActive)},
	}).Decode(&verDoc); err != nil {
		return false, err
	}
	plain, err := s.decryptSecretWithAAD(
		verDoc.Version.PayloadCiphertext,
		machineLoginAAD(credDoc.Credential.ID, verDoc.Version.ID, verDoc.Version.PayloadDigest, assetID, username),
	)
	if err != nil {
		return false, err
	}
	var payload struct {
		Data map[string]string `json:"data"`
	}
	if json.Unmarshal([]byte(plain), &payload) != nil || payload.Data["username"] != username || payload.Data["password"] == "" {
		return false, ErrCredentialPayloadInvalid
	}
	if !hmac.Equal([]byte(payload.Data["password"]), []byte(password)) {
		return false, ErrMachineLoginConflict
	}
	return true, nil
}

func (s *MongoGatewayStore) planMongoMachineLoginBatch(ctx context.Context, text string, rows []inventoryCSVRow) (inventoryBatch, string, error) {
	batchID, err := (*GatewayStore)(nil).machineLoginMAC("machine-inventory-batch-v1", text)
	if err != nil {
		return inventoryBatch{}, "", machineLoginImportError(err)
	}
	first := make(map[[2]string]int)
	conflicts := make(map[[2]string]bool)
	for i, row := range rows {
		key := [2]string{row.machine.AssetID, row.username}
		if j, ok := first[key]; !ok {
			first[key] = i
		} else if rows[j].password != row.password {
			conflicts[key] = true
		}
	}
	var expected, existing int
	var plan strings.Builder
	fmt.Fprintln(&plan, batchID)
	assets := s.Collection("assets")
	for i := range rows {
		row := &rows[i]
		key := [2]string{row.machine.AssetID, row.username}
		if row.referenceOnly && row.result.Status != "error" {
			cnt, cErr := assets.CountDocuments(ctx, bson.D{
				{Key: "kind", Value: "inventory_machine"},
				{Key: "machine.asset_id", Value: row.machine.AssetID},
			}, options.Count().SetLimit(1))
			if cErr != nil {
				return inventoryBatch{}, "", cErr
			}
			if cnt == 0 {
				row.rejectLogin("machine_not_registered", "asset_id", "credentials without machine metadata require a registered asset_id")
			} else {
				row.result.Status, row.result.Code, row.result.Message = "duplicate", "already_registered", "asset already registered"
			}
		}
		switch {
		case row.result.Status == "error":
			row.result.CredentialStatus = "error"
		case row.username == "" || row.username != strings.TrimSpace(row.username) || strings.IndexFunc(row.username, unicode.IsControl) >= 0:
			row.rejectLogin("invalid_machine_username", "username", "username is required and must have no control characters or surrounding whitespace")
		case row.password == "":
			row.rejectLogin("machine_login_required", "password", "password is required")
		case conflicts[key]:
			row.rejectLogin("machine_login_conflict", "password", "different passwords for the same account in this batch")
		case first[key] != i:
			prior := rows[first[key]].result
			if prior.Status == "error" {
				row.rejectLogin(prior.Code, prior.Field, prior.Message)
			} else {
				row.result.CredentialStatus = "duplicate"
			}
		default:
			if err := s.checkMongoMachineLoginKey(ctx, false); err != nil {
				return inventoryBatch{}, "", machineLoginImportError(err)
			}
			stored, err := s.matchMongoMachineLogin(ctx, key[0], key[1], row.password)
			switch {
			case errors.Is(err, ErrMachineLoginConflict):
				row.rejectLogin("machine_login_conflict", "password", "a different password is already stored for this account")
			case err != nil:
				return inventoryBatch{}, "", machineLoginImportError(err)
			case stored:
				row.result.CredentialStatus = "existing"
				existing++
			default:
				row.result.CredentialStatus = "pending"
				expected++
			}
		}
		r := row.result
		fmt.Fprintf(&plan, "%d\t%s\t%s\t%s\t%s\n", r.Line, r.Status, r.Code, r.Field, r.CredentialStatus)
	}
	token, err := (*GatewayStore)(nil).machineLoginMAC("machine-inventory-preview-v1", plan.String())
	if err != nil {
		return inventoryBatch{}, "", machineLoginImportError(err)
	}
	return inventoryBatch{
		inventoryBatchContent: inventoryBatchContent{BatchID: batchID}, Scope: machineLoginScope,
		CredentialResult: inventoryCredentialResult{Status: "preview", Expected: &expected, Existing: &existing},
	}, token, nil
}

func (s *MongoGatewayStore) importMongoMachineLoginBatch(ctx context.Context, rows []inventoryCSVRow, result *inventoryCredentialResult, auth TokenAuth) error {
	invalid := machineInventoryProblem{http.StatusUnprocessableEntity, "machine_login_batch_rejected", "the batch contains row errors; correct them and preview again"}
	for _, row := range rows {
		if row.result.Status == "error" {
			return invalid
		}
	}
	if err := s.importMongoInventoryRows(ctx, rows); err != nil {
		return err
	}
	for i := range rows {
		row := &rows[i]
		if row.result.Status == "error" {
			return invalid
		}
		if row.result.CredentialStatus == "pending" {
			if err := s.storeMongoMachineLogin(ctx, row.machine.AssetID, row.username, row.password, auth); err != nil {
				return machineLoginImportError(err)
			}
			stored, err := s.matchMongoMachineLogin(ctx, row.machine.AssetID, row.username, row.password)
			if err != nil || !stored {
				return machineLoginImportError(err)
			}
			row.result.CredentialStatus = "saved"
			result.Saved++
		}
	}
	result.Status = "saved"
	return nil
}

func (s *MongoGatewayStore) storeMongoMachineLogin(ctx context.Context, assetID, username, password string, auth TokenAuth) error {
	if !safeMachineID(assetID) || username == "" || username != strings.TrimSpace(username) || password == "" || auth.UserID == "" {
		return ErrCredentialPayloadInvalid
	}
	if err := s.checkMongoMachineLoginKey(ctx, true); err != nil {
		return err
	}
	if stored, err := s.matchMongoMachineLogin(ctx, assetID, username, password); err != nil || stored {
		return err
	}
	cnt, err := s.Collection("assets").CountDocuments(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: assetID},
	}, options.Count().SetLimit(1))
	if err != nil {
		return err
	}
	if cnt == 0 {
		return errors.New("machine login asset missing")
	}
	credID, versionID := "cred_"+randomHex(12), "credver_"+randomHex(12)
	payload, err := json.Marshal(map[string]map[string]string{"data": {"username": username, "password": password}})
	if err != nil {
		return err
	}
	digest, err := (*GatewayStore)(nil).machineLoginMAC("payload/"+credID, string(payload))
	if err != nil {
		return err
	}
	ciphertext, err := s.encryptSecretWithAAD(string(payload), machineLoginAAD(credID, versionID, digest, assetID, username))
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	nowText := formatTime(now)
	credsColl := s.Collection("credentials")
	credDoc := buildMongoCredentialDoc(CredentialResource{
		ID:        credID,
		Name:      credID,
		Scope:     machineVaultScope,
		OwnerID:   auth.UserID,
		Type:      CredentialTypeOpaque,
		State:     CredentialStateActive,
		CreatedBy: auth.UserID,
		CreatedAt: now,
		UpdatedAt: now,
	})
	if _, err := credsColl.InsertOne(ctx, credDoc); err != nil {
		return err
	}
	verDoc := buildMongoCredentialVersionDoc(CredentialVersion{
		ID:            versionID,
		CredentialID:  credID,
		PayloadDigest: digest,
		State:         CredentialVersionActive,
		CreatedBy:     auth.UserID,
		CreatedAt:     now,
		PromotedAt:    &now,
	}, ciphertext, now)
	if _, err := credsColl.InsertOne(ctx, verDoc); err != nil {
		return err
	}
	acctDoc := mongoMachineLoginAccountDoc{
		ID:        "inventory_machine_login_account:" + assetID + ":" + username,
		Kind:      "inventory_machine_login_account",
		UpdatedAt: nowText,
		Account: mongoMachineLoginAccountRecord{
			AssetID:      assetID,
			Username:     username,
			CredentialID: credID,
			VersionID:    versionID,
		},
	}
	_, err = credsColl.InsertOne(ctx, acctDoc)
	return err
}

func (s *MongoGatewayStore) LoadMachinesForSSHVerify(ctx context.Context, assetIDs []string) ([]inventoryMachine, map[string]int, error) {
	if s == nil || s.database == nil {
		return nil, nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	if len(assetIDs) == 0 {
		return nil, map[string]int{}, nil
	}
	statuses, err := s.loadMongoAgentStatusesMap(ctx)
	if err != nil {
		return nil, nil, err
	}
	cursor, err := s.Collection("assets").Find(ctx, bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: bson.D{{Key: "$in", Value: assetIDs}}},
	})
	if err != nil {
		return nil, nil, err
	}
	defer cursor.Close(ctx)
	recsByID := map[string]mongoMachineAssetRecord{}
	for cursor.Next(ctx) {
		var doc mongoInventoryMachineDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, nil, err
		}
		recsByID[doc.Machine.AssetID] = doc.Machine
	}
	if err := cursor.Err(); err != nil {
		return nil, nil, err
	}
	loaded := make([]inventoryMachine, 0, len(assetIDs))
	byID := make(map[string]int, len(assetIDs))
	for _, id := range assetIDs {
		rec, ok := recsByID[id]
		if !ok {
			continue
		}
		byID[id] = len(loaded)
		loaded = append(loaded, s.machineFromMongoDoc(ctx, rec, statuses, nil, false))
	}
	if err := s.populateMongoMachineSSHCredentials(ctx, loaded); err != nil {
		return nil, nil, err
	}
	return loaded, byID, nil
}

func (s *MongoGatewayStore) ResolveMonitorSSHMachines(
	ctx context.Context,
	plan monitorRunPlan,
	actorID string,
	isAdmin bool,
	allowed func(inventoryMachine) bool,
) ([]resolvedMonitorSSHMachine, error) {
	if s == nil || s.database == nil {
		return nil, errors.New("gateway_mongodb_store_uninitialized")
	}
	if len(plan.MachineIDs) > 0 {
		loaded, byID, err := s.LoadMachinesForSSHVerify(ctx, plan.MachineIDs)
		if err != nil {
			return nil, err
		}
		out := make([]resolvedMonitorSSHMachine, 0, len(plan.MachineIDs))
		for _, id := range plan.MachineIDs {
			idx, ok := byID[id]
			if !ok {
				if isAdmin {
					out = append(out, resolvedMonitorSSHMachine{AssetID: id, Found: false})
				}
				continue
			}
			m := loaded[idx]
			if !allowed(m) {
				continue
			}
			out = append(out, resolvedMonitorSSHMachine{AssetID: id, Found: true, Machine: m})
		}
		return out, nil
	}

	credsColl := s.Collection("credentials")
	activeCredIDs := map[string]bool{}
	cCursor, err := credsColl.Find(ctx, bson.D{
		{Key: "kind", Value: "credential"},
		{Key: "credential.state", Value: string(CredentialStateActive)},
		{Key: "credential.scope", Value: bson.D{{Key: "$ne", Value: string(machineVaultScope)}}},
	})
	if err != nil {
		return nil, err
	}
	for cCursor.Next(ctx) {
		var doc mongoCredentialAggregateDoc
		if cCursor.Decode(&doc) == nil {
			activeCredIDs[doc.Credential.ID] = true
		}
	}
	_ = cCursor.Close(ctx)

	eligibleAssets := map[string]bool{}
	bCursor, err := credsColl.Find(ctx, bson.D{{Key: "kind", Value: "inventory_machine_credential"}})
	if err != nil {
		return nil, err
	}
	for bCursor.Next(ctx) {
		var doc mongoMachineCredentialDoc
		if bCursor.Decode(&doc) == nil && activeCredIDs[doc.Binding.CredentialID] {
			eligibleAssets[doc.Binding.AssetID] = true
		}
	}
	_ = bCursor.Close(ctx)

	laCursor, err := credsColl.Find(ctx, bson.D{{Key: "kind", Value: "inventory_machine_login_account"}})
	if err != nil {
		return nil, err
	}
	for laCursor.Next(ctx) {
		var doc mongoMachineLoginAccountDoc
		if laCursor.Decode(&doc) == nil {
			eligibleAssets[doc.Account.AssetID] = true
		}
	}
	_ = laCursor.Close(ctx)

	if len(eligibleAssets) == 0 {
		return nil, nil
	}
	assetArr := make(bson.A, 0, len(eligibleAssets))
	for id := range eligibleAssets {
		assetArr = append(assetArr, id)
	}
	filter := bson.D{
		{Key: "kind", Value: "inventory_machine"},
		{Key: "machine.asset_id", Value: bson.D{{Key: "$in", Value: assetArr}}},
	}
	if len(plan.Tags) > 0 {
		tagArr := make(bson.A, 0, len(plan.Tags))
		for _, tag := range plan.Tags {
			tagArr = append(tagArr, strings.ToLower(strings.TrimSpace(tag)))
		}
		filter = append(filter, bson.E{Key: "machine.tags", Value: bson.D{{Key: "$in", Value: tagArr}}})
	}
	statuses, err := s.loadMongoAgentStatusesMap(ctx)
	if err != nil {
		return nil, err
	}
	mCursor, err := s.Collection("assets").Find(
		ctx,
		filter,
		options.Find().
			SetSort(bson.D{{Key: "machine.asset_id", Value: 1}}).
			SetLimit(int64(maxMonitorSSHMachines)),
	)
	if err != nil {
		return nil, err
	}
	defer mCursor.Close(ctx)

	var loaded []inventoryMachine
	for mCursor.Next(ctx) {
		var doc mongoInventoryMachineDoc
		if err := mCursor.Decode(&doc); err != nil {
			return nil, err
		}
		loaded = append(loaded, s.machineFromMongoDoc(ctx, doc.Machine, statuses, nil, false))
	}
	if err := mCursor.Err(); err != nil {
		return nil, err
	}
	if err := s.populateMongoMachineSSHCredentials(ctx, loaded); err != nil {
		return nil, err
	}
	out := make([]resolvedMonitorSSHMachine, 0, len(loaded))
	for _, m := range loaded {
		if !allowed(m) {
			continue
		}
		out = append(out, resolvedMonitorSSHMachine{AssetID: m.AssetID, Found: true, Machine: m})
	}
	return out, nil
}
