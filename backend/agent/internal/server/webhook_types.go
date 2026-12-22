package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	webhookEventAPIVersion   = "1"
	webhookMaxBodyBytes      = 60 << 10
	webhookMaxURLLength      = 2048
	webhookMaxEndpoints      = 32
	webhookMaxSubscriptions  = 32
	webhookMaxScenarios      = 16
	webhookMaxActors         = 32
	webhookMaxAtMobiles      = 20
	webhookMaxKeywordLength  = 64
	webhookMaxSignSecretLen  = 512
	webhookMaxConsoleURLLen  = 512
	webhookMaxNameLength     = 128
	webhookMaxDescription    = 512
	webhookSecretBytes       = 32
	webhookPreviousSecretTTL = 24 * time.Hour

	WebhookProviderGeneric  = "generic"
	WebhookProviderDingTalk = "dingtalk"
)

var (
	ErrWebhookNotFound             = errors.New("webhook_not_found")
	ErrWebhookInvalidURL           = errors.New("webhook_invalid_url")
	ErrWebhookURLTooLong           = errors.New("webhook_url_too_long")
	ErrWebhookBlockedDestination   = errors.New("webhook_blocked_destination")
	ErrWebhookNameInvalid          = errors.New("webhook_name_invalid")
	ErrWebhookEventUnknown         = errors.New("webhook_event_unknown")
	ErrWebhookScopeInvalid         = errors.New("webhook_scope_invalid")
	ErrWebhookLimitExceeded        = errors.New("webhook_limit_exceeded")
	ErrWebhookEndpointDisabled     = errors.New("webhook_endpoint_disabled")
	ErrWebhookDeliveryNotRetryable = errors.New("webhook_delivery_not_retryable")
	ErrWebhookProviderInvalid      = errors.New("webhook_provider_invalid")
	ErrWebhookScenarioUnknown      = errors.New("webhook_scenario_unknown")
	ErrWebhookOptionsInvalid       = errors.New("webhook_options_invalid")
)

// webhookEventCatalog is the closed v1 subscription catalog. webhook.test is
// intentionally absent: it is only addressable through the test endpoint.
var webhookEventCatalog = map[string]struct{}{
	"execution.finished":        {},
	"execution.outcome_unknown": {},
	"agent.connected":           {},
	"agent.disconnected":        {},
	"monitor.alert.opened":      {},
	"monitor.alert.resolved":    {},
	"inspection.run.finished":   {},
	"admin.mutation":            {},
	"credential.changed":        {},
	"auth.event":                {},
	"background_task.finished":  {},
}

// webhookScenarioCatalog is the closed catalog of DoOps operational scenarios
// used for notification filtering and human-readable presentation.
var webhookScenarioCatalog = map[string]struct{}{
	"k8s":            {},
	"ai_ops":         {},
	"database":       {},
	"website":        {},
	"host_shell":     {},
	"terminal":       {},
	"workspace":      {},
	"credential":     {},
	"platform_admin": {},
	"auth_security":  {},
	"observability":  {},
}

type WebhookProviderOptions struct {
	Keyword     string   `bson:"keyword,omitempty" json:"keyword,omitempty"`
	AtMobiles   []string `bson:"at_mobiles,omitempty" json:"at_mobiles,omitempty"`
	AtAllOnRisk bool     `bson:"at_all_on_risk,omitempty" json:"at_all_on_risk,omitempty"`
	ConsoleURL  string   `bson:"console_url,omitempty" json:"console_url,omitempty"`
}

type PlatformEvent struct {
	ID            string
	Type          string
	OccurredAt    time.Time
	ActorUserID   string
	ActorUsername string
	ActorKind     string
	Scenario      string
	RiskLevel     string
	Status        string
	Cluster       string
	Instance      string
	CorrelationID string
	Body          []byte
	DedupeKey     string
}

type WebhookEndpoint struct {
	ID                string
	Name              string
	Description       string
	Provider          string
	HasSignSecret     bool
	URLHost           string
	URLSHA256         string
	Enabled           bool
	ScopeCluster      string
	ScopeInstance     string
	EventTypes        []string
	Scenarios         []string
	MutationOnly      bool
	ExcludeInternal   bool
	ActorUsernames    []string
	ProviderOptions   *WebhookProviderOptions
	CreatedBy         string
	CreatedAt         string
	UpdatedAt         string
	LastSuccessAtMs   int64
	LastFailureAtMs   int64
	LastErrorCategory string
}

type WebhookCreateInput struct {
	Name            string
	Description     string
	Provider        string
	URL             string
	SignSecret      string
	EventTypes      []string
	Scenarios       []string
	MutationOnly    bool
	ExcludeInternal bool
	ActorUsernames  []string
	ProviderOptions *WebhookProviderOptions
	ScopeCluster    string
	ScopeInstance   string
	Enabled         *bool
	CreatedBy       string
}

type WebhookUpdateInput struct {
	Name               *string
	Description        *string
	Provider           *string
	URL                *string
	SignSecret         *string
	ClearSignSecret    bool
	EventTypes         []string
	EventTypesSet      bool
	Scenarios          []string
	ScenariosSet       bool
	MutationOnly       *bool
	ExcludeInternal    *bool
	ActorUsernames     []string
	ActorUsernamesSet  bool
	ProviderOptions    *WebhookProviderOptions
	ProviderOptionsSet bool
	ScopeCluster       *string
	ScopeInstance      *string
	Enabled            *bool
}

type WebhookDelivery struct {
	ID              string `json:"id"`
	EndpointID      string `json:"endpoint_id"`
	EventID         string `json:"event_id"`
	Status          string `json:"status"`
	Attempt         int    `json:"attempt"`
	NextAttemptAtMs int64  `json:"next_attempt_at_ms"`
	ResponseStatus  int    `json:"response_status"`
	ErrorCategory   string `json:"error_category"`
	CreatedAtMs     int64  `json:"created_at_ms"`
	UpdatedAtMs     int64  `json:"updated_at_ms"`
	DeliveredAtMs   int64  `json:"delivered_at_ms"`
}

type webhookDeliveryJob struct {
	DeliveryID            string
	EndpointID            string
	EndpointName          string
	Provider              string
	EventID               string
	EventType             string
	OccurredAt            string
	ActorUserID           string
	ActorUsername         string
	Cluster               string
	Instance              string
	CorrelationID         string
	Body                  []byte
	URL                   string
	Secret                string
	PreviousSecret        string
	PreviousSecretExpires int64
	SignSecret            string
	ProviderOptions       *WebhookProviderOptions
	Attempt               int
	LeaseToken            string
}

func randomWebhookID(prefix string, n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return prefix + fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return prefix + hex.EncodeToString(buf)
}

func newPlatformEvent(eventType string, at time.Time, actor, cluster, instance, correlation string, data any, dedupe string) (PlatformEvent, error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if eventType != "webhook.test" {
		if _, ok := webhookEventCatalog[eventType]; !ok {
			return PlatformEvent{}, ErrWebhookEventUnknown
		}
	}
	id := randomWebhookID("evt_", 12)
	envelope := map[string]any{
		"api_version": webhookEventAPIVersion,
		"id":          id,
		"type":        eventType,
		"occurred_at": at.UTC().Format(time.RFC3339Nano),
		"data":        data,
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return PlatformEvent{}, err
	}
	if len(body) > webhookMaxBodyBytes {
		return PlatformEvent{}, fmt.Errorf("platform event body exceeds %d bytes", webhookMaxBodyBytes)
	}
	ev := PlatformEvent{
		ID: id, Type: eventType, OccurredAt: at.UTC(), ActorUserID: actor,
		Cluster: cluster, Instance: instance, CorrelationID: correlation,
		Body: body, DedupeKey: strings.TrimSpace(dedupe),
	}
	if m, ok := data.(map[string]any); ok {
		ev.ActorUsername, _ = m["actor_username"].(string)
		ev.ActorKind, _ = m["actor_kind"].(string)
		ev.Scenario, _ = m["scenario"].(string)
		ev.RiskLevel, _ = m["risk_level"].(string)
		ev.Status, _ = m["status"].(string)
		if ev.Status == "" {
			ev.Status, _ = m["state"].(string)
		}
	}
	if strings.TrimSpace(ev.Scenario) == "" {
		ev.Scenario = defaultScenarioForEventType(eventType)
	}
	if strings.TrimSpace(ev.ActorKind) == "" {
		ev.ActorKind = inferWebhookActorKind(ev.ActorUserID, ev.ActorUsername)
	}
	if strings.TrimSpace(ev.RiskLevel) == "" {
		switch eventType {
		case "monitor.alert.opened", "monitor.alert.resolved", "agent.disconnected", "agent.connected", "inspection.run.finished":
			ev.RiskLevel = "alert"
		case "credential.changed", "admin.mutation":
			ev.RiskLevel = "high_risk"
		case "auth.event":
			ev.RiskLevel = "security"
		}
	}
	return ev, nil
}

func normalizeWebhookProvider(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "" || p == WebhookProviderGeneric {
		return WebhookProviderGeneric, nil
	}
	if p == WebhookProviderDingTalk {
		return WebhookProviderDingTalk, nil
	}
	return "", fmt.Errorf("%w: %s", ErrWebhookProviderInvalid, p)
}

func normalizeWebhookScenarios(scenarios []string) ([]string, error) {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(scenarios))
	for _, raw := range scenarios {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if _, ok := webhookScenarioCatalog[s]; !ok {
			return nil, fmt.Errorf("%w: %s", ErrWebhookScenarioUnknown, s)
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	sort.Strings(out)
	if len(out) > webhookMaxScenarios {
		return nil, ErrWebhookLimitExceeded
	}
	return out, nil
}

func normalizeWebhookActorUsernames(actors []string) ([]string, error) {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(actors))
	for _, raw := range actors {
		a := strings.TrimSpace(raw)
		if a == "" {
			continue
		}
		if len(a) > 64 || strings.ContainsAny(a, "\r\n\t") {
			return nil, ErrWebhookOptionsInvalid
		}
		key := strings.ToLower(a)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, a)
	}
	sort.Strings(out)
	if len(out) > webhookMaxActors {
		return nil, ErrWebhookLimitExceeded
	}
	return out, nil
}

func validateWebhookSignSecret(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > webhookMaxSignSecretLen || strings.ContainsAny(s, "\r\n") {
		return "", ErrWebhookOptionsInvalid
	}
	return s, nil
}

func normalizeWebhookProviderOptions(in *WebhookProviderOptions) (*WebhookProviderOptions, error) {
	if in == nil {
		return nil, nil
	}
	kw := strings.TrimSpace(in.Keyword)
	if len([]rune(kw)) > webhookMaxKeywordLength || strings.ContainsAny(kw, "\r\n") {
		return nil, ErrWebhookOptionsInvalid
	}
	seenMobiles := map[string]struct{}{}
	mobiles := make([]string, 0, len(in.AtMobiles))
	for _, raw := range in.AtMobiles {
		m := strings.TrimSpace(raw)
		if m == "" {
			continue
		}
		if len(m) < 5 || len(m) > 24 {
			return nil, ErrWebhookOptionsInvalid
		}
		for _, r := range m {
			if (r < '0' || r > '9') && r != '+' && r != '-' {
				return nil, ErrWebhookOptionsInvalid
			}
		}
		if _, dup := seenMobiles[m]; dup {
			continue
		}
		seenMobiles[m] = struct{}{}
		mobiles = append(mobiles, m)
	}
	if len(mobiles) > webhookMaxAtMobiles {
		return nil, ErrWebhookOptionsInvalid
	}
	sort.Strings(mobiles)

	consoleURL := strings.TrimSpace(in.ConsoleURL)
	if consoleURL != "" {
		if len(consoleURL) > webhookMaxConsoleURLLen {
			return nil, ErrWebhookOptionsInvalid
		}
		u, err := url.Parse(consoleURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, ErrWebhookOptionsInvalid
		}
		consoleURL = strings.TrimRight(u.String(), "/")
	}
	if kw == "" && len(mobiles) == 0 && !in.AtAllOnRisk && consoleURL == "" {
		return nil, nil
	}
	return &WebhookProviderOptions{
		Keyword:     kw,
		AtMobiles:   mobiles,
		AtAllOnRisk: in.AtAllOnRisk,
		ConsoleURL:  consoleURL,
	}, nil
}

func validateWebhookURLForProvider(ctx context.Context, provider, raw string) (normalized, host, digest string, err error) {
	normalized, host, digest, err = validateWebhookURL(ctx, raw)
	if err != nil {
		return "", "", "", err
	}
	if provider == WebhookProviderDingTalk {
		u, parseErr := url.Parse(normalized)
		if parseErr != nil {
			return "", "", "", ErrWebhookInvalidURL
		}
		if strings.EqualFold(u.Hostname(), "oapi.dingtalk.com") {
			if u.Scheme != "https" || strings.TrimSpace(u.Query().Get("access_token")) == "" {
				return "", "", "", ErrWebhookInvalidURL
			}
		}
	}
	return normalized, host, digest, nil
}

func webhookEventIsSystemObservability(eventType string) bool {
	switch eventType {
	case "monitor.alert.opened", "monitor.alert.resolved", "inspection.run.finished", "agent.connected", "agent.disconnected":
		return true
	default:
		return false
	}
}

func webhookEndpointMatchesEvent(ep mongoWebhookEndpointRecord, ev PlatformEvent) bool {
	if ep.Enabled == 0 || ep.DeletedAt != "" {
		return false
	}
	eventMatched := false
	for _, t := range ep.EventTypes {
		if t == ev.Type {
			eventMatched = true
			break
		}
	}
	if !eventMatched {
		return false
	}
	if ep.ScopeCluster != "" {
		if ev.Cluster != ep.ScopeCluster {
			return false
		}
		if ep.ScopeInstance != "" && ev.Instance != ep.ScopeInstance {
			return false
		}
	}
	if ep.ExcludeInternal && !webhookEventIsSystemObservability(ev.Type) {
		actorKind := ev.ActorKind
		if actorKind == "" {
			actorKind = inferWebhookActorKind(ev.ActorUserID, ev.ActorUsername)
		}
		if actorKind == "system" {
			return false
		}
	}
	if len(ep.Scenarios) > 0 {
		scenario := ev.Scenario
		if scenario == "" {
			scenario = defaultScenarioForEventType(ev.Type)
		}
		matchedScenario := false
		for _, s := range ep.Scenarios {
			if s == scenario {
				matchedScenario = true
				break
			}
		}
		if !matchedScenario {
			return false
		}
	}
	if ep.MutationOnly && !webhookEventIsSystemObservability(ev.Type) {
		isHighOrMutate := ev.RiskLevel == "mutate" || ev.RiskLevel == "high_risk" || ev.RiskLevel == "security" || ev.RiskLevel == "alert"
		if !isHighOrMutate && !webhookStatusIsAbnormal(ev.Status) {
			return false
		}
	}
	if len(ep.ActorUsernames) > 0 && !webhookEventIsSystemObservability(ev.Type) {
		matchedActor := false
		for _, allowed := range ep.ActorUsernames {
			if strings.EqualFold(allowed, strings.TrimSpace(ev.ActorUsername)) ||
				strings.EqualFold(allowed, strings.TrimSpace(ev.ActorUserID)) {
				matchedActor = true
				break
			}
		}
		if !matchedActor {
			return false
		}
	}
	return true
}

func normalizeWebhookEventTypes(types []string) ([]string, error) {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(types))
	for _, raw := range types {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if _, ok := webhookEventCatalog[t]; !ok {
			return nil, fmt.Errorf("%w: %s", ErrWebhookEventUnknown, t)
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	sort.Strings(out)
	if len(out) > webhookMaxSubscriptions {
		return nil, ErrWebhookLimitExceeded
	}
	return out, nil
}

func validateWebhookScope(cluster, instance string) error {
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if instance != "" && cluster == "" {
		return ErrWebhookScopeInvalid
	}
	if len(cluster) > 64 || len(instance) > 64 {
		return ErrWebhookScopeInvalid
	}
	return nil
}

func validateWebhookName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > webhookMaxNameLength {
		return ErrWebhookNameInvalid
	}
	return nil
}

func validateWebhookURL(ctx context.Context, raw string) (normalized, host string, digest string, err error) {
	_ = ctx
	raw = strings.TrimSpace(raw)
	if len(raw) > webhookMaxURLLength {
		return "", "", "", ErrWebhookURLTooLong
	}
	u, parseErr := url.Parse(raw)
	if parseErr != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return "", "", "", ErrWebhookInvalidURL
	}
	if u.Port() != "" {
		var port int
		if _, portErr := fmt.Sscanf(u.Port(), "%d", &port); portErr != nil || port < 1 || port > 65535 {
			return "", "", "", ErrWebhookInvalidURL
		}
	}
	if u.Hostname() == "" {
		return "", "", "", ErrWebhookInvalidURL
	}
	sum := sha256.Sum256([]byte(u.String()))
	return u.String(), u.Host, hex.EncodeToString(sum[:]), nil
}

func resolveWebhookHost(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, ErrWebhookInvalidURL
	}
	out := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		out = append(out, addr.IP)
	}
	return out, nil
}

var webhookBlockedCIDRs = func() []*net.IPNet {
	raw := []string{
		"0.0.0.0/8", "127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12",
		"192.168.0.0/16", "100.64.0.0/10", "169.254.0.0/16",
		"192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4", "255.255.255.255/32",
		"::/128", "::1/128", "64:ff9b::/96", "64:ff9b:1::/48",
		"100::/64", "2001:db8::/32", "fc00::/7", "fe80::/10", "ff00::/8",
	}
	out := make([]*net.IPNet, 0, len(raw))
	for _, s := range raw {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}()

func webhookIPBlocked(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}
	for _, n := range webhookBlockedCIDRs {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func webhookDeliveryID(endpointID, eventID string) string {
	sum := sha256.Sum256([]byte(endpointID + "|" + eventID))
	return "dlv_" + hex.EncodeToString(sum[:])[:24]
}

func webhookAADURL(id string) []byte        { return []byte("webhook:" + id + ":url") }
func webhookAADSecret(id string) []byte     { return []byte("webhook:" + id + ":secret") }
func webhookAADPrevious(id string) []byte   { return []byte("webhook:" + id + ":secret:previous") }
func webhookAADSignSecret(id string) []byte { return []byte("webhook:" + id + ":sign_secret") }
