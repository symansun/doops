package server

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrEdgeRouteExists   = errors.New("edge route hostname already exists")
	ErrEdgeRouteNotFound = errors.New("edge route not found")
)

const edgeRouteColumns = `id, hostname, cluster, instance, backend, mode, enabled, max_conns, note, created_at, updated_at`

// The bootstrap revision row is not seeded here: gatewayStoreBootstrapRows
// owns it so the MySQL install path writes it too (INT-33).

// CreateEdgeRouteRequest 新增一条域名映射。Disabled 且不带 Backend 时是一条 deny 规则。
type CreateEdgeRouteRequest struct {
	Hostname string `json:"hostname"`
	Cluster  string `json:"cluster"`
	Instance string `json:"instance"`
	Backend  string `json:"backend"`
	Mode     string `json:"mode"`
	Disabled bool   `json:"disabled"`
	MaxConns int    `json:"max_conns"`
	Note     string `json:"note"`
}

// UpdateEdgeRouteRequest 局部更新。hostname 是路由身份，不可改，
// 改域名请删除后重建，避免唯一索引上的隐式搬迁。
type UpdateEdgeRouteRequest struct {
	Cluster  *string `json:"cluster,omitempty"`
	Instance *string `json:"instance,omitempty"`
	Backend  *string `json:"backend,omitempty"`
	Mode     *string `json:"mode,omitempty"`
	Enabled  *bool   `json:"enabled,omitempty"`
	MaxConns *int    `json:"max_conns,omitempty"`
	Note     *string `json:"note,omitempty"`
}

type edgeRouteInput struct {
	Hostname string
	Cluster  string
	Instance string
	Backend  string
	Mode     string
	Enabled  bool
	MaxConns int
	Note     string
}

func validateEdgeRouteInput(in edgeRouteInput) (edgeRouteInput, error) {
	hostname, err := parseEdgeHostname(in.Hostname)
	if err != nil {
		return edgeRouteInput{}, err
	}
	mode, err := normalizeEdgeRouteMode(in.Mode)
	if err != nil {
		return edgeRouteInput{}, err
	}
	out := edgeRouteInput{
		Hostname: hostname.Canonical,
		Cluster:  strings.TrimSpace(in.Cluster),
		Instance: strings.TrimSpace(in.Instance),
		Mode:     mode,
		Enabled:  in.Enabled,
		MaxConns: in.MaxConns,
		Note:     strings.TrimSpace(in.Note),
	}
	if out.MaxConns < 0 {
		return edgeRouteInput{}, fmt.Errorf("max_conns %d must not be negative", in.MaxConns)
	}
	if strings.TrimSpace(in.Backend) == "" {
		// deny 规则只需要 hostname；启用的路由必须有转发目标，否则命中后无处可去。
		if out.Enabled {
			return edgeRouteInput{}, errors.New("an enabled edge route requires a backend")
		}
		if out.Cluster != "" || out.Instance != "" {
			return edgeRouteInput{}, errors.New("a deny route must not name a cluster or instance")
		}
		return out, nil
	}
	backend, err := normalizeEdgeBackend(in.Backend)
	if err != nil {
		return edgeRouteInput{}, err
	}
	out.Backend = backend
	if out.Cluster == "" || out.Instance == "" {
		return edgeRouteInput{}, errors.New("a forwarding edge route requires both cluster and instance")
	}
	return out, nil
}

// LoadEdgeRouteSnapshot 在一个事务里同时读出修订号与全部路由，供 EdgeRegistry 原子替换。

type edgeRowScanner interface {
	Scan(dest ...any) error
}

func scanEdgeRoute(scanner edgeRowScanner) (EdgeRoute, error) {
	var (
		route   EdgeRoute
		enabled int
		created string
		updated string
	)
	if err := scanner.Scan(&route.ID, &route.Hostname, &route.Cluster, &route.Instance,
		&route.Backend, &route.Mode, &enabled, &route.MaxConns, &route.Note, &created, &updated); err != nil {
		return EdgeRoute{}, err
	}
	route.Enabled = enabled != 0
	route.CreatedAt, _ = parseTime(created)
	route.UpdatedAt, _ = parseTime(updated)
	return route, nil
}

type EdgeEnrollment struct {
	ID        string    `json:"id"`
	Cluster   string    `json:"cluster"`
	Instance  string    `json:"instance"`
	Prefix    string    `json:"prefix"`
	Revoked   bool      `json:"revoked"`
	CreatedAt time.Time `json:"created_at"`
}

type CreatedEdgeEnrollment struct {
	ID        string `json:"id"`
	Prefix    string `json:"prefix"`
	Plaintext string `json:"-"`
	Cluster   string `json:"cluster"`
	Instance  string `json:"instance"`
}

func edgeEnrollmentIDFromPlaintext(token string) string {
	parts := strings.Split(strings.TrimSpace(token), "_")
	if len(parts) < 5 || parts[0] != "dge" || parts[1] != "een" || !strings.HasPrefix(parts[2]+"_"+parts[3], "een_") {
		return ""
	}
	// dge_een_een_<hex>_<secret> → id een_<hex>
	return "een_" + parts[3]
}
