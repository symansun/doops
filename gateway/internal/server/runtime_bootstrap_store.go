package server

import (
	"context"
	"errors"
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type edgeRoutePersistence interface {
	LoadEdgeRouteSnapshot() (*agentserver.EdgeRouteSnapshot, error)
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

// GatewayRuntimeStore is the control-plane persistence contract satisfied by
// *MongoGatewayStore.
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
	return h.lifecycleStore
}

var errRuntimeStoreUnavailable = errors.New("gateway_runtime_store_unavailable")

func writeStoreUnsupported(w http.ResponseWriter, code string) {
	agentserver.WriteDoopsError(w, http.StatusNotImplemented, "", agentserver.DoopsErrorResponse{
		Error:   code,
		Code:    code,
		Message: "当前存储后端不支持该接口",
	})
}

var _ GatewayRuntimeStore = (*MongoGatewayStore)(nil)

// GatewayStoreBackend reports the validated DOOPS_GATEWAY_STORE selection.
func GatewayStoreBackend() (string, error) {
	return gatewayStoreBackend()
}

// OpenGatewayRuntimeStore opens the Gateway's MongoDB control-plane store.
// MongoDB requires a valid TLS replica-set URI, database name, and a writable
// absolute DOOPS_GATEWAY_DATA_DIR for Skill bundles and File-First artifacts.
func OpenGatewayRuntimeStore(ctx context.Context, _ string) (GatewayRuntimeStore, error) {
	if _, err := gatewayStoreBackend(); err != nil {
		return nil, err
	}
	dataDir, err := gatewayDataDir()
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
	if err := agentserver.ValidateCoreMCPContracts(); err != nil {
		_ = store.Close(ctx)
		return nil, fmt.Errorf("gateway_mongo_validate_core_mcp_failed: %w", err)
	}
	if err := seedMongoBuiltinSystemMCPServers(ctx, store); err != nil {
		_ = store.Close(ctx)
		return nil, fmt.Errorf("gateway_mongo_seed_builtin_mcp_failed: %w", err)
	}
	return store, nil
}
