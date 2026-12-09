package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type edgeRoutePersistence interface {
	LoadEdgeRouteSnapshot() (*edgeRouteSnapshot, error)
	MarkEdgeAgentOnline(cluster, instance, remote string, sessions int, generation uint64) error
	MarkEdgeAgentOffline(cluster, instance string, sessions int) error
	VerifyEdgeEnrollment(token, cluster, instance string) (EdgeEnrollment, error)
}

type executionPersistence interface {
	saveExecutionRecord(record *executionRecord, ttl time.Duration) error
	loadExecutionRecords(now time.Time) ([]executionRecordRow, error)
	purgeExecutionRecords(now time.Time) error
}

type detachedTaskPersistence interface {
	recoverAndPruneDetachedTasks(now time.Time) error
	loadDetachedTasks() ([]detachedTask, error)
	upsertDetachedTask(task detachedTask) error
	updateDetachedTaskOutput(auditID int64, taskID, output string) error
	finishDetachedTask(auditID int64, status string, finishedAt time.Time) error
	deleteDetachedTask(auditID int64) error
	markDetachedTaskCancelRequested(auditID int64) error
}

// GatewayRuntimeStore is the backend-agnostic persistence contract satisfied by
// both SQL (*GatewayStore) and MongoDB (*MongoGatewayStore) stores.
type GatewayRuntimeStore interface {
	auditPersistence
	authPersistence
	webhookPersistence
	targetPersistence
	credentialPersistence
	skillsPersistence
	imageLedgerPersistence
	monitorPersistence
	runtimePersistence
	adminPersistence
	edgeRoutePersistence
	executionPersistence
	detachedTaskPersistence

	StoreBackend() string
	StoreLocation() string
	StoreDataDir() string
	AuditStorageMode() string
	AuditDocDir() string
	CloseStore() error
	VerifySecretKey() (GatewaySecretKeyState, error)
	RecoverInterruptedExecutions() error
	setWebhookWake(fn func())

	EnqueuePlatformEvent(ctx context.Context, ev PlatformEvent) (string, bool, error)
	FinishExecutionAudit(ctx context.Context, id int64, finish AuditFinish, ev PlatformEvent) error
	MarkExecutionDispatched(id int64) error
	MarkExecutionUncertain(id int64) error
	FinalizeExecution(id int64) error
	AuditEventStatus(id int64) (string, error)
	UnresolvedExecutions(cluster, instance string) ([]AuditEvent, error)

	DeleteExpiredTokens(now time.Time) (int64, error)
	PurgeExpiredAudit(before time.Time) (AuditPurgeResult, error)
	PurgeAuditBefore(auth TokenAuth, before time.Time) (int64, error)
	MatchSensitiveText(userID, cluster, instance, text, scope string) (string, bool)

	ListAgentEnrollments() ([]AgentEnrollment, error)
	CreateAgentEnrollment(cluster, instance string) (CreatedAgentEnrollment, error)
	RevokeAgentEnrollment(id string) error
	PruneOfflineAgentStatus(now time.Time) (int64, error)
	PruneMonitorRetention(now time.Time, policy monitorRetentionPolicy, force bool) monitorRetentionResult
}

func hubRuntimeStore(h *GatewayHub) GatewayRuntimeStore {
	if h == nil {
		return nil
	}
	if h.lifecycleStore != nil {
		return h.lifecycleStore
	}
	if h.store != nil {
		return h.store
	}
	return nil
}

var errSQLStoreRequired = errors.New("sql_store_required")

func writeSQLStoreUnsupported(w http.ResponseWriter, code string) {
	writeDoopsError(w, http.StatusNotImplemented, "", doopsErrorResponse{
		Error:   code,
		Code:    code,
		Message: "该历史 SQL 观测/资产接口尚未迁移至当前非 SQL 存储后端",
	})
}

func requireSQLStoreRoute(h *GatewayHub, code string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.store != nil {
			next(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if _, err := h.authenticateUser(r); err != nil {
			h.writeUserAuthError(w, r, err)
			return
		}
		writeSQLStoreUnsupported(w, code)
	}
}

func (s *GatewayStore) CloseStore() error {
	return s.Close()
}

func (s *GatewayStore) setWebhookWake(fn func()) {
	if s == nil {
		return
	}
	s.webhookWake = fn
}

var (
	_ GatewayRuntimeStore = (*GatewayStore)(nil)
	_ GatewayRuntimeStore = (*MongoGatewayStore)(nil)
)

// GatewayStoreBackend reports the validated DOOPS_GATEWAY_STORE selection.
func GatewayStoreBackend() (string, error) {
	return gatewayStoreBackend()
}

// OpenGatewayRuntimeStore opens the configured Gateway backend (sqlite, mysql, or
// mongodb). MongoDB requires a valid TLS replica-set URI, database name, and a
// writable absolute DOOPS_GATEWAY_DATA_DIR for Skill bundles and File-First artifacts.
func OpenGatewayRuntimeStore(ctx context.Context, path string) (GatewayRuntimeStore, error) {
	backend, err := gatewayStoreBackend()
	if err != nil {
		return nil, err
	}
	if backend == "mongodb" {
		dataDir, err := gatewayMySQLDataDir()
		if err != nil {
			return nil, err
		}
		uri := strings.TrimSpace(os.Getenv(GatewayMongoURIEnv))
		database := strings.TrimSpace(os.Getenv(GatewayMongoDatabaseEnv))
		store, err := OpenGatewayMongoStore(ctx, GatewayMongoOpenOptions{
			URI:      uri,
			Database: database,
			Timeout:  15 * time.Second,
		})
		if err != nil {
			return nil, err
		}
		store.dataDir = dataDir
		if parsed, parseErr := url.Parse(uri); parseErr == nil && parsed.Host != "" {
			store.sanitizedHost = parsed.Host
		}
		if err := seedMongoBuiltinSystemSkills(ctx, store); err != nil {
			_ = store.Close(ctx)
			return nil, fmt.Errorf("gateway_mongo_seed_builtin_skills_failed: %w", err)
		}
		return store, nil
	}
	return OpenGatewayStore(path)
}
