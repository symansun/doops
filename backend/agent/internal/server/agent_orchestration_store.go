package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrAgentInstanceNotFound   = errors.New("agent_instance_not_found")
	ErrAgentInstanceConflict   = errors.New("agent_instance_conflict")
	ErrAgentInstanceInvalid    = errors.New("agent_instance_invalid")
	ErrAgentInstanceTransition = errors.New("agent_instance_invalid_transition")
)

var agentInstanceCreateMu sync.Mutex

type AgentInstance struct {
	ID              string   `json:"id"`
	RequestID       string   `json:"request_id"`
	Name            string   `json:"name"`
	TenantID        string   `json:"tenant_id"`
	Cluster         string   `json:"cluster"`
	Instance        string   `json:"instance"`
	Namespace       string   `json:"namespace"`
	GatewayURL      string   `json:"gateway_url"`
	ImageRepository string   `json:"image_repository"`
	ImageDigest     string   `json:"image_digest"`
	SkillProfile    string   `json:"skill_profile"`
	SkillSlugs      []string `json:"skill_slugs"`
	HostAccess      bool     `json:"host_access"`
	Kubeconfig      string   `json:"kubeconfig_source"`
	Status          string   `json:"status"`
	FailureReason   string   `json:"failure_reason,omitempty"`
	CreatedBy       string   `json:"created_by"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
}

type AgentInstanceCreateRequest struct {
	RequestID       string
	Name            string
	TenantID        string
	Cluster         string
	Instance        string
	Namespace       string
	GatewayURL      string
	ImageRepository string
	ImageDigest     string
	SkillProfile    string
	SkillSlugs      []string
	HostAccess      bool
	Kubeconfig      string
	CreatedBy       string
}

type AgentSkillProfile struct {
	Slug        string   `json:"slug"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	SkillSlugs  []string `json:"skill_slugs"`
	Enabled     bool     `json:"enabled"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

type AgentInstanceAssignment struct {
	InstanceID   string `json:"instance_id"`
	UserID       string `json:"user_id"`
	Role         string `json:"role"`
	CreatedBy    string `json:"created_by"`
	CreatedAt    string `json:"created_at"`
	RevokedAt    string `json:"revoked_at,omitempty"`
	GrantCreated bool   `json:"grant_created"`
}

var agentOrchestrationNamePattern = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,62}$`)
var agentOrchestrationDigestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// agentRuntimeImageSkills lists the Agent-image runtime skills under skills/agent/.
// Builtin system inspection/plugin skills are merged dynamically from builtinSystemSkills
// so adding or retiring a builtin skill package never requires hand-editing a second Go map.
var agentRuntimeImageSkills = []string{
	"k8s", "image-build", "docker-runtime", "java-ops", "middleware-ops", "vm-deploy",
	"security-baseline", "crowdsec-admin",
	"dosecurity", "dosql", "nginx-ops", "shell", "distill",
}

var agentOrchestrationKnownSkills = buildAgentOrchestrationKnownSkills()

func buildAgentOrchestrationKnownSkills() map[string]struct{} {
	out := make(map[string]struct{}, len(agentRuntimeImageSkills)+len(builtinSystemSkills))
	for _, slug := range agentRuntimeImageSkills {
		out[slug] = struct{}{}
	}
	for _, spec := range builtinSystemSkills {
		out[spec.Slug] = struct{}{}
	}
	return out
}

var agentOrchestrationKnownProfiles = map[string]struct{}{
	"system-admin": {},
	"general-ops":  {},
}

var agentOrchestrationProfileSkills = map[string]map[string]struct{}{
	"system-admin": agentOrchestrationKnownSkills,
	"general-ops": {
		"k8s": {}, "image-build": {}, "docker-runtime": {}, "java-ops": {}, "middleware-ops": {}, "vm-deploy": {},
		"nginx-ops": {}, "dosql": {}, "shell": {}, "distill": {},
	},
}

var agentOrchestrationStatuses = map[string]struct{}{
	"pending": {}, "provisioning": {}, "waiting_for_agent": {}, "verifying": {},
	"ready": {}, "degraded": {}, "deleting": {}, "deleted": {}, "failed": {},
}

// agentOrchestrationStatusTransitions is the only state machine accepted by
// the orchestration store. Provisioner callbacks may repeat the current
// state, but they cannot skip an observation or move a terminal instance back
// into the provisioning path.
var agentOrchestrationStatusTransitions = map[string]map[string]struct{}{
	"pending": {
		"pending": {}, "provisioning": {}, "deleting": {}, "failed": {},
	},
	"provisioning": {
		"provisioning": {}, "waiting_for_agent": {}, "deleting": {}, "failed": {},
	},
	"waiting_for_agent": {
		"waiting_for_agent": {}, "verifying": {}, "deleting": {}, "failed": {},
	},
	"verifying": {
		"verifying": {}, "ready": {}, "degraded": {}, "deleting": {}, "failed": {},
	},
	"ready": {
		"ready": {}, "degraded": {}, "deleting": {},
	},
	"degraded": {
		"degraded": {}, "verifying": {}, "deleting": {}, "failed": {},
	},
	"deleting": {
		"deleting": {}, "deleted": {}, "failed": {},
	},
	"deleted": {
		"deleted": {},
	},
	"failed": {
		"failed": {}, "deleting": {},
	},
}

func validateAgentInstanceCreateRequest(req AgentInstanceCreateRequest) error {
	if strings.TrimSpace(req.RequestID) == "" || len(req.RequestID) > 128 {
		return fmt.Errorf("%w: request_id", ErrAgentInstanceInvalid)
	}
	for field, value := range map[string]string{
		"name": req.Name, "tenant_id": req.TenantID, "cluster": req.Cluster, "instance": req.Instance,
	} {
		if !agentOrchestrationNamePattern.MatchString(strings.TrimSpace(value)) {
			return fmt.Errorf("%w: %s", ErrAgentInstanceInvalid, field)
		}
	}
	if strings.TrimSpace(req.Namespace) != "doops-agents" {
		return fmt.Errorf("%w: namespace", ErrAgentInstanceInvalid)
	}
	gatewayURL, err := url.Parse(strings.TrimSpace(req.GatewayURL))
	if err != nil || gatewayURL.Scheme != "https" || gatewayURL.Host == "" || gatewayURL.User != nil || gatewayURL.RawQuery != "" || gatewayURL.Fragment != "" {
		return fmt.Errorf("%w: gateway_url", ErrAgentInstanceInvalid)
	}
	if strings.TrimSpace(req.ImageRepository) == "" || strings.ContainsAny(req.ImageRepository, " \t\r\n") || strings.Contains(req.ImageRepository, "@") {
		return fmt.Errorf("%w: image_repository", ErrAgentInstanceInvalid)
	}
	if !agentOrchestrationDigestPattern.MatchString(strings.TrimSpace(req.ImageDigest)) {
		return fmt.Errorf("%w: image_digest", ErrAgentInstanceInvalid)
	}
	if req.HostAccess {
		return fmt.Errorf("%w: host_access requires a separately approved profile", ErrAgentInstanceInvalid)
	}
	profile := strings.TrimSpace(req.SkillProfile)
	if _, ok := agentOrchestrationKnownProfiles[profile]; !ok {
		return fmt.Errorf("%w: skill_profile", ErrAgentInstanceInvalid)
	}
	if req.Kubeconfig == "" {
		req.Kubeconfig = "serviceAccount"
	}
	if req.Kubeconfig != "serviceAccount" {
		return fmt.Errorf("%w: kubeconfig_source", ErrAgentInstanceInvalid)
	}
	if len(req.SkillSlugs) == 0 || len(req.SkillSlugs) > 32 {
		return fmt.Errorf("%w: skill_slugs", ErrAgentInstanceInvalid)
	}
	seen := make(map[string]struct{}, len(req.SkillSlugs))
	for _, raw := range req.SkillSlugs {
		slug := strings.TrimSpace(raw)
		if slug == "" || slug != raw {
			return fmt.Errorf("%w: skill_slug", ErrAgentInstanceInvalid)
		}
		if _, ok := agentOrchestrationKnownSkills[slug]; !ok {
			return fmt.Errorf("%w: unregistered skill %q", ErrAgentInstanceInvalid, slug)
		}
		if _, ok := agentOrchestrationProfileSkills[profile][slug]; !ok {
			return fmt.Errorf("%w: skill %q is not allowed by profile %q", ErrAgentInstanceInvalid, slug, profile)
		}
		if _, ok := seen[slug]; ok {
			return fmt.Errorf("%w: duplicate skill %q", ErrAgentInstanceInvalid, slug)
		}
		seen[slug] = struct{}{}
	}
	return nil
}

func normalizeAgentSkillSlugs(slugs []string) []string {
	out := append([]string(nil), slugs...)
	sort.Strings(out)
	return out
}

func scanAgentInstance(scanner interface{ Scan(...any) error }) (AgentInstance, error) {
	var rec AgentInstance
	var skillJSON string
	var hostAccess int
	if err := scanner.Scan(&rec.ID, &rec.RequestID, &rec.Name, &rec.TenantID, &rec.Cluster, &rec.Instance, &rec.Namespace, &rec.GatewayURL, &rec.ImageRepository, &rec.ImageDigest, &rec.SkillProfile, &skillJSON, &hostAccess, &rec.Kubeconfig, &rec.Status, &rec.FailureReason, &rec.CreatedBy, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
		return AgentInstance{}, err
	}
	if err := json.Unmarshal([]byte(skillJSON), &rec.SkillSlugs); err != nil {
		return AgentInstance{}, fmt.Errorf("decode agent skill slugs: %w", err)
	}
	rec.HostAccess = hostAccess != 0
	return rec, nil
}

const agentInstanceColumns = `id, request_id, name, tenant_id, cluster, instance, namespace, gateway_url, image_repository, image_digest, skill_profile, skill_slugs_json, host_access, kubeconfig_source, status, failure_reason, created_by, created_at, updated_at`

func (s *GatewayStore) CreateAgentInstance(ctx context.Context, req AgentInstanceCreateRequest) (AgentInstance, error) {
	if req.Kubeconfig == "" {
		req.Kubeconfig = "serviceAccount"
	}
	if err := validateAgentInstanceCreateRequest(req); err != nil {
		return AgentInstance{}, err
	}
	req.SkillSlugs = normalizeAgentSkillSlugs(req.SkillSlugs)

	isMySQL := s.backend == "mysql" || s.dialect == gatewayDialectMySQL
	if !isMySQL {
		agentInstanceCreateMu.Lock()
		defer agentInstanceCreateMu.Unlock()
	}

	var (
		conn  *sql.Conn
		locks []string
		tx    *sql.Tx
		err   error
	)
	if isMySQL {
		conn, err = s.db.Conn(ctx)
		if err != nil {
			return AgentInstance{}, err
		}
		locks, err = acquireAgentInstanceCreateLocks(ctx, conn, req)
		if err != nil {
			_ = conn.Close()
			return AgentInstance{}, err
		}
		defer func() {
			releaseAgentInstanceCreateLocks(ctx, conn, locks)
			_ = conn.Close()
		}()
		tx, err = conn.BeginTx(ctx, nil)
	} else {
		tx, err = s.db.BeginTx(ctx, nil)
	}
	if err != nil {
		return AgentInstance{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	if existing, err := scanAgentInstance(tx.QueryRowContext(ctx,
		`SELECT `+agentInstanceColumns+` FROM agent_instances WHERE request_id=?`, req.RequestID)); err == nil {
		if sameAgentInstanceCreateRequest(existing, req) {
			return existing, nil
		}
		return AgentInstance{}, fmt.Errorf("%w: request_id already used", ErrAgentInstanceConflict)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return AgentInstance{}, err
	}
	// Ensure the exact target and name cannot be claimed by two active desired instances.
	if _, err := scanAgentInstance(tx.QueryRowContext(ctx, `SELECT `+agentInstanceColumns+` FROM agent_instances WHERE cluster=? AND instance=? AND status NOT IN ('deleted','failed')`, req.Cluster, req.Instance)); err == nil {
		return AgentInstance{}, fmt.Errorf("%w: cluster/instance already exists", ErrAgentInstanceConflict)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return AgentInstance{}, err
	}
	if _, err := scanAgentInstance(tx.QueryRowContext(ctx, `SELECT `+agentInstanceColumns+` FROM agent_instances WHERE name=? AND status NOT IN ('deleted','failed')`, req.Name)); err == nil {
		return AgentInstance{}, fmt.Errorf("%w: name already exists", ErrAgentInstanceConflict)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return AgentInstance{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rec := AgentInstance{ID: "ai-" + randomHex(16), RequestID: req.RequestID, Name: req.Name, TenantID: req.TenantID, Cluster: req.Cluster, Instance: req.Instance, Namespace: req.Namespace, GatewayURL: req.GatewayURL, ImageRepository: req.ImageRepository, ImageDigest: req.ImageDigest, SkillProfile: req.SkillProfile, SkillSlugs: req.SkillSlugs, HostAccess: false, Kubeconfig: "serviceAccount", Status: "pending", CreatedBy: req.CreatedBy, CreatedAt: now, UpdatedAt: now}
	payload, _ := json.Marshal(rec.SkillSlugs)
	if _, err := tx.ExecContext(ctx, `INSERT INTO agent_instances (`+agentInstanceColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, rec.ID, rec.RequestID, rec.Name, rec.TenantID, rec.Cluster, rec.Instance, rec.Namespace, rec.GatewayURL, rec.ImageRepository, rec.ImageDigest, rec.SkillProfile, string(payload), 0, rec.Kubeconfig, rec.Status, "", rec.CreatedBy, rec.CreatedAt, rec.UpdatedAt); err != nil {
		if isAgentInstanceUniqueErr(err) {
			_ = tx.Rollback()
			if existing, lookupErr := scanAgentInstance(s.db.QueryRowContext(ctx,
				`SELECT `+agentInstanceColumns+` FROM agent_instances WHERE request_id=?`, req.RequestID)); lookupErr == nil {
				if sameAgentInstanceCreateRequest(existing, req) {
					return existing, nil
				}
				return AgentInstance{}, fmt.Errorf("%w: request_id already used", ErrAgentInstanceConflict)
			}
			return AgentInstance{}, fmt.Errorf("%w: agent instance already exists", ErrAgentInstanceConflict)
		}
		return AgentInstance{}, err
	}
	if err := tx.Commit(); err != nil {
		return AgentInstance{}, err
	}
	committed = true
	return rec, nil
}

func agentInstanceCreateLockName(kind, value string) string {
	sum := sha256.Sum256([]byte(value))
	return "doops:agent-instance:" + kind + ":" + hex.EncodeToString(sum[:16])
}

func acquireAgentInstanceCreateLocks(ctx context.Context, conn *sql.Conn, req AgentInstanceCreateRequest) ([]string, error) {
	locks := []string{
		agentInstanceCreateLockName("name", req.Name),
		agentInstanceCreateLockName("target", req.Cluster+"\x00"+req.Instance),
	}
	sort.Strings(locks)
	acquired := make([]string, 0, len(locks))
	for _, lock := range locks {
		var ok int
		if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, 10)", lock).Scan(&ok); err != nil {
			releaseAgentInstanceCreateLocks(ctx, conn, acquired)
			return nil, err
		}
		if ok != 1 {
			releaseAgentInstanceCreateLocks(ctx, conn, acquired)
			return nil, fmt.Errorf("%w: creation lock timeout", ErrAgentInstanceConflict)
		}
		acquired = append(acquired, lock)
	}
	return acquired, nil
}

func releaseAgentInstanceCreateLocks(ctx context.Context, conn *sql.Conn, locks []string) {
	for i := len(locks) - 1; i >= 0; i-- {
		_, _ = conn.ExecContext(ctx, "SELECT RELEASE_LOCK(?)", locks[i])
	}
}

func isAgentInstanceUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "Duplicate entry") ||
		strings.Contains(strings.ToLower(msg), "unique constraint")
}

func sameAgentInstanceCreateRequest(existing AgentInstance, req AgentInstanceCreateRequest) bool {
	reqSkillSlugs := normalizeAgentSkillSlugs(req.SkillSlugs)
	if existing.Name != req.Name || existing.TenantID != req.TenantID ||
		existing.Cluster != req.Cluster || existing.Instance != req.Instance ||
		existing.Namespace != req.Namespace || existing.GatewayURL != req.GatewayURL ||
		existing.ImageRepository != req.ImageRepository || existing.ImageDigest != req.ImageDigest ||
		existing.SkillProfile != req.SkillProfile || existing.Kubeconfig != req.Kubeconfig ||
		existing.HostAccess {
		return false
	}
	return strings.Join(normalizeAgentSkillSlugs(existing.SkillSlugs), "\x00") == strings.Join(reqSkillSlugs, "\x00")
}

func (s *GatewayStore) GetAgentInstance(ctx context.Context, id string) (AgentInstance, error) {
	rec, err := scanAgentInstance(s.db.QueryRowContext(ctx, `SELECT `+agentInstanceColumns+` FROM agent_instances WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return AgentInstance{}, ErrAgentInstanceNotFound
	}
	return rec, err
}

func (s *GatewayStore) ListAgentInstances(ctx context.Context) ([]AgentInstance, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentInstanceColumns+` FROM agent_instances ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentInstance
	for rows.Next() {
		rec, err := scanAgentInstance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *GatewayStore) UpdateAgentInstanceStatus(ctx context.Context, id, status, reason string) error {
	status = strings.TrimSpace(status)
	if _, ok := agentOrchestrationStatuses[status]; !ok {
		return fmt.Errorf("%w: status", ErrAgentInstanceInvalid)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		_ = tx.Rollback()
	}()

	selectSQL := `SELECT status FROM agent_instances WHERE id=?`
	if s.dialect == gatewayDialectMySQL {
		selectSQL += ` FOR UPDATE`
	}
	var current string
	if err := tx.QueryRowContext(ctx, selectSQL, id).Scan(&current); errors.Is(err, sql.ErrNoRows) {
		return ErrAgentInstanceNotFound
	} else if err != nil {
		return err
	}
	if allowed := agentOrchestrationStatusTransitions[current]; allowed == nil {
		return fmt.Errorf("%w: current status %q", ErrAgentInstanceTransition, current)
	} else if _, ok := allowed[status]; !ok {
		return fmt.Errorf("%w: %s -> %s", ErrAgentInstanceTransition, current, status)
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_instances SET status=?, failure_reason=?, updated_at=? WHERE id=?`, status, reason, time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

func (s *GatewayStore) ListAgentAssignments(ctx context.Context, instanceID string) ([]AgentInstanceAssignment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT instance_id,user_id,role,created_by,created_at,revoked_at,grant_created FROM agent_instance_assignments WHERE instance_id=? ORDER BY created_at,user_id`, instanceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentInstanceAssignment
	for rows.Next() {
		var a AgentInstanceAssignment
		var grantCreated int
		if err := rows.Scan(&a.InstanceID, &a.UserID, &a.Role, &a.CreatedBy, &a.CreatedAt, &a.RevokedAt, &grantCreated); err != nil {
			return nil, err
		}
		a.GrantCreated = grantCreated != 0
		out = append(out, a)
	}
	return out, rows.Err()
}
