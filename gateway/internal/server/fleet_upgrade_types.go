package server

import (
	"fmt"
	"github.com/user/doops/agent/pkg/agentserver"
	"net/url"
	"regexp"
	"strings"
)

var fleetReleaseVersionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// FleetReleaseRecord is one published Agent release entry in the Gateway
// Release Catalog (stored in canonical MongoDB system_state).
type FleetReleaseRecord struct {
	ID         string `json:"id" bson:"id"`
	Version    string `json:"version" bson:"version"`
	Commit     string `json:"commit" bson:"commit"`
	AgentImage string `json:"agent_image" bson:"agent_image"`
	CIURL      string `json:"ci_url,omitempty" bson:"ci_url,omitempty"`
	Channel    string `json:"channel" bson:"channel"` // stable | canary
	Notes      string `json:"notes,omitempty" bson:"notes,omitempty"`
	CreatedAt  string `json:"created_at" bson:"created_at"`
	UpdatedAt  string `json:"updated_at" bson:"updated_at"`
	CreatedBy  string `json:"created_by,omitempty" bson:"created_by,omitempty"`
}

// FleetTargetOverride configures per-instance mirror, workload, or strategy
// overrides inside a cluster upgrade policy.
type FleetTargetOverride struct {
	Namespace             string `json:"namespace,omitempty" bson:"namespace,omitempty"`
	Workload              string `json:"workload,omitempty" bson:"workload,omitempty"`
	ImageMirrorRepository string `json:"image_mirror_repository,omitempty" bson:"image_mirror_repository,omitempty"`
	Strategy              string `json:"strategy,omitempty" bson:"strategy,omitempty"` // auto | self | delegate
	SyncMirror            *bool  `json:"sync_mirror,omitempty" bson:"sync_mirror,omitempty"`
}

// FleetClusterPolicy defines per-cluster image mirroring and Rancher-style
// Cluster Delegate upgrade behavior.
type FleetClusterPolicy struct {
	Cluster               string                         `json:"cluster" bson:"cluster"`
	DelegateInstance      string                         `json:"delegate_instance,omitempty" bson:"delegate_instance,omitempty"`
	ImageMirrorRepository string                         `json:"image_mirror_repository,omitempty" bson:"image_mirror_repository,omitempty"`
	SyncMirror            bool                           `json:"sync_mirror" bson:"sync_mirror"`
	TargetOverrides       map[string]FleetTargetOverride `json:"target_overrides,omitempty" bson:"target_overrides,omitempty"`
	UpdatedAt             string                         `json:"updated_at,omitempty" bson:"updated_at,omitempty"`
	UpdatedBy             string                         `json:"updated_by,omitempty" bson:"updated_by,omitempty"`
}

// FleetRolloutEvent records one timestamped state transition on a target.
type FleetRolloutEvent struct {
	Time     string `json:"time" bson:"time"`
	Phase    string `json:"phase" bson:"phase"`
	Message  string `json:"message" bson:"message"`
	Category string `json:"category,omitempty" bson:"category,omitempty"`
}

// FleetRolloutTargetState tracks one target Agent inside a server-side rollout.
type FleetRolloutTargetState struct {
	Cluster          string              `json:"cluster" bson:"cluster"`
	Instance         string              `json:"instance" bson:"instance"`
	Key              string              `json:"key" bson:"key"`
	Wave             int                 `json:"wave" bson:"wave"`
	Strategy         string              `json:"strategy" bson:"strategy"` // self | delegate
	DelegateInstance string              `json:"delegate_instance,omitempty" bson:"delegate_instance,omitempty"`
	SourceImage      string              `json:"source_image,omitempty" bson:"source_image,omitempty"`
	EffectiveImage   string              `json:"effective_image,omitempty" bson:"effective_image,omitempty"`
	SyncMirror       bool                `json:"sync_mirror,omitempty" bson:"sync_mirror,omitempty"`
	OperationID      string              `json:"operation_id" bson:"operation_id"`
	Phase            string              `json:"phase" bson:"phase"`
	PreviousVersion  string              `json:"previous_version,omitempty" bson:"previous_version,omitempty"`
	PreviousCommit   string              `json:"previous_commit,omitempty" bson:"previous_commit,omitempty"`
	PreviousBootID   string              `json:"previous_boot_id,omitempty" bson:"previous_boot_id,omitempty"`
	JobName          string              `json:"job_name,omitempty" bson:"job_name,omitempty"`
	JobNamespace     string              `json:"job_namespace,omitempty" bson:"job_namespace,omitempty"`
	TargetNamespace  string              `json:"target_namespace,omitempty" bson:"target_namespace,omitempty"`
	TargetWorkload   string              `json:"target_workload,omitempty" bson:"target_workload,omitempty"`
	VerifiedVersion  string              `json:"verified_version,omitempty" bson:"verified_version,omitempty"`
	VerifiedCommit   string              `json:"verified_commit,omitempty" bson:"verified_commit,omitempty"`
	VerifiedBootID   string              `json:"verified_boot_id,omitempty" bson:"verified_boot_id,omitempty"`
	Category         string              `json:"category,omitempty" bson:"category,omitempty"`
	Error            string              `json:"error,omitempty" bson:"error,omitempty"`
	RollbackOutcome  string              `json:"rollback_outcome,omitempty" bson:"rollback_outcome,omitempty"`
	StartedAt        string              `json:"started_at,omitempty" bson:"started_at,omitempty"`
	FinishedAt       string              `json:"finished_at,omitempty" bson:"finished_at,omitempty"`
	Events           []FleetRolloutEvent `json:"events,omitempty" bson:"events,omitempty"`
}

type FleetRolloutSummary struct {
	Total      int `json:"total" bson:"total"`
	Pending    int `json:"pending" bson:"pending"`
	Running    int `json:"running" bson:"running"`
	Succeeded  int `json:"succeeded" bson:"succeeded"`
	Failed     int `json:"failed" bson:"failed"`
	RolledBack int `json:"rolled_back" bson:"rolled_back"`
	Cancelled  int `json:"cancelled" bson:"cancelled"`
}

// FleetRollout is a server-side persisted progressive upgrade execution across
// one or many Agent targets.
type FleetRollout struct {
	ID                           string                    `json:"id" bson:"id"`
	ReleaseID                    string                    `json:"release_id,omitempty" bson:"release_id,omitempty"`
	TargetVersion                string                    `json:"target_version,omitempty" bson:"target_version,omitempty"`
	TargetCommit                 string                    `json:"target_commit,omitempty" bson:"target_commit,omitempty"`
	SourceImage                  string                    `json:"source_image,omitempty" bson:"source_image,omitempty"`
	CIURL                        string                    `json:"ci_url,omitempty" bson:"ci_url,omitempty"`
	Mode                         string                    `json:"mode" bson:"mode"`         // preflight | apply | rollback
	Strategy                     string                    `json:"strategy" bson:"strategy"` // auto | self | delegate
	CanaryFirst                  bool                      `json:"canary_first" bson:"canary_first"`
	BatchSize                    int                       `json:"batch_size" bson:"batch_size"`
	PauseOnFailure               bool                      `json:"pause_on_failure" bson:"pause_on_failure"`
	WaitForDrain                 bool                      `json:"wait_for_drain" bson:"wait_for_drain"`
	DrainTimeoutSec              int                       `json:"drain_timeout_sec" bson:"drain_timeout_sec"`
	AllowMissingRollbackBaseline bool                      `json:"allow_missing_rollback_baseline,omitempty" bson:"allow_missing_rollback_baseline,omitempty"`
	Status                       string                    `json:"status" bson:"status"` // pending | running | paused | succeeded | failed | cancelled
	PauseReason                  string                    `json:"pause_reason,omitempty" bson:"pause_reason,omitempty"`
	CurrentWave                  int                       `json:"current_wave" bson:"current_wave"`
	TotalWaves                   int                       `json:"total_waves" bson:"total_waves"`
	CreatedBy                    string                    `json:"created_by,omitempty" bson:"created_by,omitempty"`
	CreatedByName                string                    `json:"created_by_name,omitempty" bson:"created_by_name,omitempty"`
	CreatedAt                    string                    `json:"created_at" bson:"created_at"`
	UpdatedAt                    string                    `json:"updated_at" bson:"updated_at"`
	FinishedAt                   string                    `json:"finished_at,omitempty" bson:"finished_at,omitempty"`
	Targets                      []FleetRolloutTargetState `json:"targets" bson:"targets"`
	Summary                      FleetRolloutSummary       `json:"summary" bson:"summary"`
}

// FleetVersionMatrixItem combines live Agent telemetry with cluster policy
// resolution so the Console displays one unified version & upgrade view.
type FleetVersionMatrixItem struct {
	Cluster             string `json:"cluster"`
	Instance            string `json:"instance"`
	Key                 string `json:"key"`
	Status              string `json:"status"` // online | offline
	Mode                string `json:"mode,omitempty"`
	PodNamespace        string `json:"pod_namespace,omitempty"`
	ReleaseVersion      string `json:"release_version,omitempty"`
	ReleaseCommit       string `json:"release_commit,omitempty"`
	UpgradeAudit        bool   `json:"upgrade_audit"`
	DelegateUpgrade     bool   `json:"delegate_upgrade"`
	ActiveOps           int    `json:"active_ops"`
	QueuedOps           int    `json:"queued_ops"`
	Busy                bool   `json:"busy"`
	VersionState        string `json:"version_state"`      // aligned | drifted | unknown | offline
	EffectiveStrategy   string `json:"effective_strategy"` // self | delegate
	DelegateInstance    string `json:"delegate_instance,omitempty"`
	EffectiveMirrorRepo string `json:"effective_mirror_repo,omitempty"`
	SyncMirror          bool   `json:"sync_mirror"`
	LastSeen            string `json:"last_seen,omitempty"`
}

type FleetVersionSummary struct {
	Total        int `json:"total"`
	Online       int `json:"online"`
	Offline      int `json:"offline"`
	Aligned      int `json:"aligned"`
	Drifted      int `json:"drifted"`
	Unknown      int `json:"unknown"`
	ActiveBuilds int `json:"active_rollouts"`
}

type FleetUpgradeOverviewResponse struct {
	GatewayVersion string                   `json:"gateway_version"`
	GatewayCommit  string                   `json:"gateway_commit"`
	LatestRelease  *FleetReleaseRecord      `json:"latest_release,omitempty"`
	Releases       []FleetReleaseRecord     `json:"releases"`
	Policies       []FleetClusterPolicy     `json:"policies"`
	Agents         []FleetVersionMatrixItem `json:"agents"`
	Rollouts       []FleetRollout           `json:"rollouts"`
	Summary        FleetVersionSummary      `json:"summary"`
}

func rewriteImageWithMirrorRepository(image, mirrorRepo string) (string, error) {
	mirrorRepo = strings.TrimSpace(mirrorRepo)
	image = strings.TrimSpace(image)
	if mirrorRepo == "" {
		return image, nil
	}
	if !agentserver.ImageRepositoryPattern.MatchString(mirrorRepo) {
		return "", fmt.Errorf("invalid image_mirror_repository %q", mirrorRepo)
	}
	_, tag, digest, err := agentserver.ParseUpgradeImage(image)
	if err != nil {
		return "", err
	}
	if digest != "" {
		return mirrorRepo + "@" + digest, nil
	}
	return mirrorRepo + ":" + tag, nil
}

func validateFleetReleaseRecord(rec *FleetReleaseRecord) error {
	rec.Version = strings.TrimSpace(rec.Version)
	rec.Commit = strings.TrimSpace(strings.ToLower(rec.Commit))
	rec.AgentImage = strings.TrimSpace(rec.AgentImage)
	rec.CIURL = strings.TrimSpace(rec.CIURL)
	rec.Channel = strings.TrimSpace(strings.ToLower(rec.Channel))
	rec.Notes = strings.TrimSpace(rec.Notes)
	if rec.Channel == "" {
		rec.Channel = "stable"
	}
	if rec.Channel != "stable" && rec.Channel != "canary" {
		return fmt.Errorf("channel must be stable or canary")
	}
	if !fleetReleaseVersionPattern.MatchString(rec.Version) {
		return fmt.Errorf("version must be a valid release identifier (e.g. v0.3.219)")
	}
	if !upgradeAuditCommitPattern.MatchString(rec.Commit) {
		return fmt.Errorf("commit must be a 40-char lowercase git commit SHA")
	}
	if _, _, _, err := agentserver.ParseUpgradeImage(rec.AgentImage); err != nil {
		return fmt.Errorf("agent_image is invalid: %w", err)
	}
	if rec.CIURL != "" {
		u, err := url.Parse(rec.CIURL)
		if err != nil || len(rec.CIURL) > 512 || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("ci_url must be an HTTPS URL without credentials, query, or fragment")
		}
	}
	if len(rec.Notes) > 2000 {
		return fmt.Errorf("notes must be <= 2000 characters")
	}
	return nil
}

func validateFleetClusterPolicy(pol *FleetClusterPolicy) error {
	pol.Cluster = strings.TrimSpace(pol.Cluster)
	pol.DelegateInstance = strings.TrimSpace(pol.DelegateInstance)
	pol.ImageMirrorRepository = strings.TrimSpace(pol.ImageMirrorRepository)
	if pol.Cluster == "" || len(pol.Cluster) > 128 {
		return fmt.Errorf("cluster is required")
	}
	if len(pol.DelegateInstance) > 128 {
		return fmt.Errorf("delegate_instance is too long")
	}
	if pol.ImageMirrorRepository != "" && !agentserver.ImageRepositoryPattern.MatchString(pol.ImageMirrorRepository) {
		return fmt.Errorf("invalid image_mirror_repository %q", pol.ImageMirrorRepository)
	}
	if len(pol.TargetOverrides) > 200 {
		return fmt.Errorf("too many target_overrides")
	}
	cleaned := make(map[string]FleetTargetOverride, len(pol.TargetOverrides))
	for inst, ov := range pol.TargetOverrides {
		inst = strings.TrimSpace(inst)
		if inst == "" || len(inst) > 128 {
			return fmt.Errorf("invalid override instance name %q", inst)
		}
		ov.Namespace = strings.TrimSpace(ov.Namespace)
		ov.Workload = strings.TrimPrefix(strings.TrimSpace(ov.Workload), "deployment/")
		ov.ImageMirrorRepository = strings.TrimSpace(ov.ImageMirrorRepository)
		ov.Strategy = strings.TrimSpace(strings.ToLower(ov.Strategy))
		if ov.Namespace != "" {
			if err := agentserver.ValidateK8sName("namespace", ov.Namespace, 63); err != nil {
				return err
			}
		}
		if ov.Workload != "" {
			if err := agentserver.ValidateK8sName("workload", ov.Workload, 63); err != nil {
				return err
			}
		}
		if ov.ImageMirrorRepository != "" && !agentserver.ImageRepositoryPattern.MatchString(ov.ImageMirrorRepository) {
			return fmt.Errorf("invalid target override image_mirror_repository %q", ov.ImageMirrorRepository)
		}
		if ov.Strategy != "" && ov.Strategy != "auto" && ov.Strategy != "self" && ov.Strategy != "delegate" {
			return fmt.Errorf("invalid target override strategy %q", ov.Strategy)
		}
		cleaned[inst] = ov
	}
	pol.TargetOverrides = cleaned
	return nil
}

func summarizeFleetRollout(targets []FleetRolloutTargetState) FleetRolloutSummary {
	var s FleetRolloutSummary
	s.Total = len(targets)
	for _, t := range targets {
		switch t.Phase {
		case "pending":
			s.Pending++
		case "succeeded":
			s.Succeeded++
		case "rolled_back":
			s.RolledBack++
		case "failed":
			s.Failed++
		case "cancelled", "skipped":
			s.Cancelled++
		default:
			s.Running++
		}
	}
	return s
}
