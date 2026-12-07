package server

import (
	"context"
	"time"
)

// monitorPersistence is the first persistence boundary extracted from
// GatewayStore. The existing SQL store satisfies it today. A MongoDB runs
// aggregate must satisfy the same contract before the runtime selector can
// expose MongoDB.
type monitorPersistence interface {
	ListMonitorSchedules(context.Context) ([]monitorScheduleRecord, error)
	GetMonitorSchedule(context.Context, string) (monitorScheduleRecord, error)
	SaveMonitorSchedule(context.Context, monitorScheduleRecord, bool) (monitorScheduleRecord, error)
	ToggleMonitorSchedule(context.Context, string, bool) (monitorScheduleRecord, error)
	DeleteMonitorSchedule(context.Context, string) error
	ClaimDueMonitorSchedules(context.Context, time.Time, int) ([]monitorScheduleRecord, error)
	CreateMonitorRun(context.Context, monitorRunRecord) error
	PersistMonitorRunResults(context.Context, monitorRunRecord, []monitorRunItemRecord, []monitorResourceSnapshot, []monitorSeriesBridgeEntry) (int, error)
	ListMonitorRunsFiltered(context.Context, TokenAuth, monitorRunListFilter) ([]monitorRunRecord, error)
	GetMonitorRunDetail(context.Context, TokenAuth, string) (monitorRunRecord, []monitorRunItemRecord, error)
	ListInspectionMetricSeries(context.Context, string, string, string, int64, int64) ([]monitorMetricSeries, error)
	ListLatestInspectionMetricPairs(context.Context, []monitorLatestMetricPair, func(string, string) bool) ([]monitorLatestMetricItem, error)
	ListLatestInspectionMetrics(context.Context, []string, []string, func(string, string) bool) ([]monitorLatestMetricItem, error)
	ListMonitorTargetsByTags(context.Context, []string) ([]monitorTargetRef, error)
	ListLatestMonitorResourceSnapshots(context.Context, TokenAuth, bool, string, string) ([]monitorResourceSnapshot, error)
	CountMonitorRuns(context.Context, TokenAuth, bool) (int, error)
	ListMonitorResourceHistory(context.Context, string, string, string, string, int64, int64) ([]monitorResourceSnapshot, error)

	ListAgentStatus() ([]AgentStatus, error)
	UserCanUseTarget(string, string, string) bool
	UserIsPlatformAdmin(string) bool

	GetPlatformSkill(context.Context, TokenAuth, string) (platformSkillRecord, error)
	SkillAllowedOnTarget(context.Context, platformSkillRecord, string, string) (bool, error)
	RecordPlatformSkillRun(context.Context, []string, int64)

	StartAudit(AuditEvent) (int64, error)
	FinishAudit(int64, AuditFinish) error

	IngestImageDiscoveryResult(context.Context, string, string, string, *ImageDiscoveryPayload) (int, int, error)
	ResolveImageDiscoveryEnvForTarget(context.Context, string, string) map[string]string
}

var _ monitorPersistence = (*GatewayStore)(nil)
