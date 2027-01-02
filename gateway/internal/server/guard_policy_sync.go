package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/protocol"
)

const (
	guardPolicyCacheRefreshInterval = 15 * time.Second
	guardPolicyPushTimeout          = 5 * time.Second
	guardPolicyBroadcastConcurrency = 16
)

type compiledSensitiveRule struct {
	id    string
	match string
}

type compiledGatewayPolicy struct {
	view                   SensitiveFilterView
	guardPolicy            dispatcher.GuardPolicy
	enabled                bool
	userWhitelist          map[string]struct{}
	targetClusterWhitelist map[string]struct{}
	targetExactWhitelist   map[string]struct{}
	commandRules           []compiledSensitiveRule
	promptRules            []compiledSensitiveRule
	loadedAt               time.Time
}

func computeSensitiveFilterDigest(view SensitiveFilterView) string {
	toggles := dispatcher.NormalizedGuardPolicy(view.GuardToggles)
	toggleKeys := make([]string, 0, len(toggles))
	for k := range toggles {
		toggleKeys = append(toggleKeys, k)
	}
	sort.Strings(toggleKeys)

	rules := make([]SensitiveRule, len(view.Rules))
	copy(rules, view.Rules)
	sort.Slice(rules, func(i, j int) bool {
		if rules[i].ID != rules[j].ID {
			return rules[i].ID < rules[j].ID
		}
		if rules[i].Scope != rules[j].Scope {
			return rules[i].Scope < rules[j].Scope
		}
		return rules[i].Text < rules[j].Text
	})

	whitelist := make([]SensitiveWhitelistEntry, len(view.Whitelist))
	copy(whitelist, view.Whitelist)
	sort.Slice(whitelist, func(i, j int) bool {
		ki := sensitiveWhitelistKey(whitelist[i].Kind, whitelist[i].UserID, whitelist[i].Cluster, whitelist[i].Instance)
		kj := sensitiveWhitelistKey(whitelist[j].Kind, whitelist[j].UserID, whitelist[j].Cluster, whitelist[j].Instance)
		return ki < kj
	})

	var b strings.Builder
	if view.Enabled {
		b.WriteString("enabled=1\n")
	} else {
		b.WriteString("enabled=0\n")
	}
	for _, k := range toggleKeys {
		fmt.Fprintf(&b, "guard:%s=%t\n", k, toggles[k])
	}
	for _, r := range rules {
		fmt.Fprintf(&b, "rule:%s|%s|%t|%s\n", r.ID, r.Scope, r.Enabled, normalizeSensitiveMatchText(r.Text))
	}
	for _, w := range whitelist {
		fmt.Fprintf(&b, "wl:%s|%s|%s|%s\n", w.Kind, w.UserID, w.Cluster, w.Instance)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func compileGatewayPolicy(view SensitiveFilterView, loadedAt time.Time) *compiledGatewayPolicy {
	normalizedToggles := dispatcher.NormalizedGuardPolicy(view.GuardToggles)
	view.GuardToggles = normalizedToggles
	if view.Rules == nil {
		view.Rules = []SensitiveRule{}
	}
	if view.Whitelist == nil {
		view.Whitelist = []SensitiveWhitelistEntry{}
	}
	if view.Revision == 0 {
		view.Revision = 1
	}
	if strings.TrimSpace(view.Digest) == "" {
		view.Digest = computeSensitiveFilterDigest(view)
	}
	compiled := &compiledGatewayPolicy{
		view:                   view,
		guardPolicy:            dispatcher.GuardPolicy(normalizedToggles),
		enabled:                view.Enabled,
		userWhitelist:          make(map[string]struct{}),
		targetClusterWhitelist: make(map[string]struct{}),
		targetExactWhitelist:   make(map[string]struct{}),
		loadedAt:               loadedAt,
	}
	for _, entry := range view.Whitelist {
		switch entry.Kind {
		case "user":
			if uid := strings.TrimSpace(entry.UserID); uid != "" {
				compiled.userWhitelist[uid] = struct{}{}
			}
		case "target":
			c := strings.TrimSpace(entry.Cluster)
			i := strings.TrimSpace(entry.Instance)
			if c == "" {
				continue
			}
			if i == "" {
				compiled.targetClusterWhitelist[c] = struct{}{}
			} else {
				compiled.targetExactWhitelist[c+"\x00"+i] = struct{}{}
			}
		}
	}
	for _, rule := range view.Rules {
		if !rule.Enabled {
			continue
		}
		match := normalizeSensitiveMatchText(rule.Text)
		if match == "" {
			continue
		}
		cr := compiledSensitiveRule{id: rule.ID, match: match}
		if sensitiveScopeMatches(rule.Scope, sensitiveScopeCommand) {
			compiled.commandRules = append(compiled.commandRules, cr)
		}
		if sensitiveScopeMatches(rule.Scope, sensitiveScopePrompt) {
			compiled.promptRules = append(compiled.promptRules, cr)
		}
	}
	return compiled
}

func (c *compiledGatewayPolicy) isWhitelisted(userID, cluster, instance string) bool {
	if c == nil {
		return false
	}
	if uid := strings.TrimSpace(userID); uid != "" {
		if _, ok := c.userWhitelist[uid]; ok {
			return true
		}
	}
	if cl := strings.TrimSpace(cluster); cl != "" {
		if _, ok := c.targetClusterWhitelist[cl]; ok {
			return true
		}
		if inst := strings.TrimSpace(instance); inst != "" {
			if _, ok := c.targetExactWhitelist[cl+"\x00"+inst]; ok {
				return true
			}
		}
	}
	return false
}

func (c *compiledGatewayPolicy) matchSensitive(userID, cluster, instance, text, scope string) (string, bool) {
	if c == nil || !c.enabled {
		return "", false
	}
	wantedScope := normalizeSensitiveScope(scope)
	if wantedScope == "" || wantedScope == sensitiveScopeAll {
		return "", false
	}
	normalizedText := normalizeSensitiveMatchText(text)
	if normalizedText == "" {
		return "", false
	}
	if c.isWhitelisted(userID, cluster, instance) {
		return "", false
	}
	rules := c.commandRules
	if wantedScope == sensitiveScopePrompt {
		rules = c.promptRules
	}
	for _, rule := range rules {
		if strings.Contains(normalizedText, rule.match) {
			return rule.id, true
		}
	}
	return "", false
}

// gatewayGuardPolicyCache caches the compiled Gateway interception policy in
// memory so hot-path execution checks avoid per-request MongoDB roundtrips and
// never silently fail open during transient database blips.
type gatewayGuardPolicyCache struct {
	current    atomic.Pointer[compiledGatewayPolicy]
	refreshing atomic.Bool
	onChangeMu sync.RWMutex
	onChange   []func(SensitiveFilterView)
}

func newGatewayGuardPolicyCache() *gatewayGuardPolicyCache {
	return &gatewayGuardPolicyCache{}
}

func (c *gatewayGuardPolicyCache) Store(view SensitiveFilterView) *compiledGatewayPolicy {
	compiled := compileGatewayPolicy(view, time.Now().UTC())
	c.current.Store(compiled)
	return compiled
}

func (c *gatewayGuardPolicyCache) NotifyChange(view SensitiveFilterView) {
	if c == nil {
		return
	}
	compiled := c.Store(view)
	c.onChangeMu.RLock()
	listeners := append([]func(SensitiveFilterView){}, c.onChange...)
	c.onChangeMu.RUnlock()
	for _, fn := range listeners {
		if fn != nil {
			fn(compiled.view)
		}
	}
}

func (c *gatewayGuardPolicyCache) AddOnChange(fn func(SensitiveFilterView)) {
	if c == nil || fn == nil {
		return
	}
	c.onChangeMu.Lock()
	c.onChange = append(c.onChange, fn)
	c.onChangeMu.Unlock()
}

func (c *gatewayGuardPolicyCache) Hydrate(loader func() (SensitiveFilterView, error)) {
	if c == nil || loader == nil {
		return
	}
	view, err := loader()
	if err != nil {
		log.Printf("[gateway] initial guard policy load failed (using default guard toggles): %v", err)
		c.Store(SensitiveFilterView{
			Revision:     1,
			GuardToggles: dispatcher.NormalizedGuardPolicy(nil),
		})
		return
	}
	c.Store(view)
}

func (c *gatewayGuardPolicyCache) Load(loader func() (SensitiveFilterView, error)) *compiledGatewayPolicy {
	if c == nil {
		if loader != nil {
			if view, err := loader(); err == nil {
				return compileGatewayPolicy(view, time.Now().UTC())
			}
		}
		return compileGatewayPolicy(SensitiveFilterView{Revision: 1}, time.Now().UTC())
	}
	cur := c.current.Load()
	if cur != nil {
		if loader != nil && time.Since(cur.loadedAt) > guardPolicyCacheRefreshInterval {
			if c.refreshing.CompareAndSwap(false, true) {
				go func(prevDigest string, prevRev uint64) {
					defer c.refreshing.Store(false)
					view, err := loader()
					if err != nil {
						return
					}
					next := c.Store(view)
					if next.view.Revision != prevRev || next.view.Digest != prevDigest {
						c.onChangeMu.RLock()
						listeners := append([]func(SensitiveFilterView){}, c.onChange...)
						c.onChangeMu.RUnlock()
						for _, fn := range listeners {
							if fn != nil {
								fn(next.view)
							}
						}
					}
				}(cur.view.Digest, cur.view.Revision)
			}
		}
		return cur
	}
	if loader != nil {
		if view, err := loader(); err == nil {
			return c.Store(view)
		} else {
			log.Printf("[gateway] guard policy lazy load failed (falling back to default guard toggles): %v", err)
		}
	}
	return compileGatewayPolicy(SensitiveFilterView{Revision: 1}, time.Now().UTC())
}

// buildTargetGuardPolicySnapshot projects only target-relevant whitelist state
// so one Agent never receives another cluster/instance's target names.
func buildTargetGuardPolicySnapshot(view SensitiveFilterView, cluster, instance string) protocol.GuardPolicySnapshot {
	compiled := compileGatewayPolicy(view, time.Now().UTC())
	targetWhitelisted := false
	if cl := strings.TrimSpace(cluster); cl != "" {
		if _, ok := compiled.targetClusterWhitelist[cl]; ok {
			targetWhitelisted = true
		} else if inst := strings.TrimSpace(instance); inst != "" {
			if _, ok := compiled.targetExactWhitelist[cl+"\x00"+inst]; ok {
				targetWhitelisted = true
			}
		}
	}
	users := make([]string, 0, len(compiled.userWhitelist))
	for uid := range compiled.userWhitelist {
		users = append(users, uid)
	}
	sort.Strings(users)

	rules := make([]protocol.GuardPolicyRuleDTO, 0, len(view.Rules))
	for _, r := range view.Rules {
		if !r.Enabled || !sensitiveScopeMatches(r.Scope, sensitiveScopeCommand) {
			continue
		}
		rules = append(rules, protocol.GuardPolicyRuleDTO{
			ID:      r.ID,
			Pattern: r.Text,
			Scope:   r.Scope,
			Enabled: r.Enabled,
		})
	}
	return protocol.GuardPolicySnapshot{
		Revision:           compiled.view.Revision,
		Digest:             compiled.view.Digest,
		SensitiveEnabled:   compiled.enabled,
		GuardToggles:       dispatcher.NormalizedGuardPolicy(compiled.view.GuardToggles),
		Rules:              rules,
		TargetWhitelisted:  targetWhitelisted,
		WhitelistedUserIDs: users,
	}
}

type gatewayPolicyDecision struct {
	Blocked  bool
	Category string
	Message  string
	RuleID   string
}

type sensitiveFilterLoader interface {
	ListSensitiveFilter() (SensitiveFilterView, error)
}

func storePolicyCache(store any) *gatewayGuardPolicyCache {
	if ms, ok := asMongoGatewayStore(store); ok && ms != nil {
		return ms.policyCache
	}
	return nil
}

func publishStoreSensitiveFilter(s *MongoGatewayStore, view SensitiveFilterView) {
	if s == nil || s.policyCache == nil {
		return
	}
	s.policyCache.NotifyChange(view)
}

type sensitiveTextMatcher interface {
	MatchSensitiveText(userID, cluster, instance, text, scope string) (string, bool)
}

func evaluateGatewayPolicy(
	hub *GatewayHub,
	store sensitiveFilterLoader,
	userID, cluster, instance, text, scope string,
) gatewayPolicyDecision {
	return evaluateGatewayPolicyWithOpts(hub, store, userID, cluster, instance, text, scope, false)
}

func evaluateGatewayPolicyWithOpts(
	hub *GatewayHub,
	store sensitiveFilterLoader,
	userID, cluster, instance, text, scope string,
	togglesOnly bool,
) gatewayPolicyDecision {
	checkGuard := dispatcher.CheckWithPolicy
	if togglesOnly {
		checkGuard = dispatcher.CheckGuardToggles
	}
	var cache *gatewayGuardPolicyCache
	if hub != nil && hub.policySync != nil {
		cache = hub.policySync.cache
	}
	if cache == nil {
		cache = storePolicyCache(store)
	}
	wantedScope := normalizeSensitiveScope(scope)
	// Mock/fake stores in unit tests (not backed by MongoGatewayStore or a
	// NewGatewayHub-initialized policySync) may only implement MatchSensitiveText.
	if cache == nil {
		if wantedScope == sensitiveScopeCommand {
			defaultPolicy := dispatcher.GuardPolicy(dispatcher.NormalizedGuardPolicy(nil))
			if len(defaultPolicy.EnabledIDs()) > 0 {
				if gerr := checkGuard(text, defaultPolicy); gerr != nil {
					return gatewayPolicyDecision{
						Blocked:  true,
						Category: "blocked_command",
						Message:  gerr.Error(),
					}
				}
			}
		}
		if matcher, ok := store.(sensitiveTextMatcher); ok && matcher != nil {
			if ruleID, blocked := matcher.MatchSensitiveText(userID, cluster, instance, text, wantedScope); blocked {
				category := "sensitive_command_blocked"
				if wantedScope == sensitiveScopePrompt {
					category = "sensitive_prompt_blocked"
				}
				return gatewayPolicyDecision{
					Blocked:  true,
					Category: category,
					Message:  category,
					RuleID:   ruleID,
				}
			}
		}
		return gatewayPolicyDecision{}
	}
	var loader func() (SensitiveFilterView, error)
	if store != nil {
		loader = store.ListSensitiveFilter
	}
	compiled := cache.Load(loader)
	if wantedScope == sensitiveScopeCommand && len(compiled.guardPolicy.EnabledIDs()) > 0 {
		if gerr := checkGuard(text, compiled.guardPolicy); gerr != nil {
			return gatewayPolicyDecision{
				Blocked:  true,
				Category: "blocked_command",
				Message:  gerr.Error(),
			}
		}
	}
	if ruleID, blocked := compiled.matchSensitive(userID, cluster, instance, text, wantedScope); blocked {
		category := "sensitive_command_blocked"
		if wantedScope == sensitiveScopePrompt {
			category = "sensitive_prompt_blocked"
		}
		return gatewayPolicyDecision{
			Blocked:  true,
			Category: category,
			Message:  category,
			RuleID:   ruleID,
		}
	}
	return gatewayPolicyDecision{}
}

// gatewayGuardPolicySync pushes Gateway's unified interception policy snapshot
// to Agents before registration and broadcasts live updates on policy changes.
type gatewayGuardPolicySync struct {
	hub    *GatewayHub
	cache  *gatewayGuardPolicyCache
	loader func() (SensitiveFilterView, error)
	sem    chan struct{}
}

func newGatewayGuardPolicySync(hub *GatewayHub, store GatewayRuntimeStore) *gatewayGuardPolicySync {
	cache := storePolicyCache(store)
	if cache == nil {
		cache = newGatewayGuardPolicyCache()
		if ms, ok := asMongoGatewayStore(store); ok && ms != nil {
			ms.policyCache = cache
		}
	}
	loader := store.ListSensitiveFilter
	cache.Hydrate(loader)
	syncer := &gatewayGuardPolicySync{
		hub:    hub,
		cache:  cache,
		loader: loader,
		sem:    make(chan struct{}, guardPolicyBroadcastConcurrency),
	}
	cache.AddOnChange(syncer.Broadcast)
	return syncer
}

func (s *gatewayGuardPolicySync) PushToAgent(ctx context.Context, agent *GatewayAgent) error {
	if s == nil || agent == nil || !agent.GuardPolicySync {
		return nil
	}
	compiled := s.cache.Load(s.loader)
	return s.pushViewToAgent(ctx, agent, compiled.view)
}

func (s *gatewayGuardPolicySync) pushViewToAgent(ctx context.Context, agent *GatewayAgent, view SensitiveFilterView) error {
	if agent == nil || !agent.GuardPolicySync {
		return nil
	}
	snap := buildTargetGuardPolicySnapshot(view, agent.Cluster, agent.Instance)
	rawResult, err := callAgentJSONRPC(ctx, agent, protocol.GuardPolicySyncMethod, snap)
	if err != nil {
		return err
	}
	var res protocol.GuardPolicyApplyResult
	if len(rawResult) > 0 && json.Unmarshal(rawResult, &res) == nil && res.Applied {
		agent.stateMu.Lock()
		if res.Revision > agent.AppliedPolicyRevision {
			agent.AppliedPolicyRevision = res.Revision
		}
		agent.stateMu.Unlock()
	}
	return nil
}

func (s *gatewayGuardPolicySync) Broadcast(view SensitiveFilterView) {
	if s == nil || s.hub == nil || s.hub.registry == nil {
		return
	}
	agents := guardPolicySyncAgents(s.hub.registry)
	if len(agents) == 0 {
		return
	}
	baseCtx := s.hub.bgCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	for _, agent := range agents {
		a := agent
		go func() {
			select {
			case s.sem <- struct{}{}:
				defer func() { <-s.sem }()
			case <-baseCtx.Done():
				return
			}
			pushCtx, cancel := context.WithTimeout(baseCtx, guardPolicyPushTimeout)
			defer cancel()
			if err := s.pushViewToAgent(pushCtx, a, view); err != nil {
				log.Printf("[gateway] guard policy broadcast failed: target=%s revision=%d err=%v", a.Key, view.Revision, err)
			}
		}()
	}
}

func guardPolicySyncAgents(registry *AgentRegistry) []*GatewayAgent {
	if registry == nil {
		return nil
	}
	registry.mu.RLock()
	defer registry.mu.RUnlock()
	agents := make([]*GatewayAgent, 0, len(registry.sessions))
	for _, agent := range registry.sessions {
		if agent != nil && agent.GuardPolicySync {
			agents = append(agents, agent)
		}
	}
	return agents
}

// callAgentJSONRPC sends a lightweight control-plane JSON-RPC request directly
// over the Agent WebSocket without acquiring a tool lease or creating an audit row.
func callAgentJSONRPC(ctx context.Context, agent *GatewayAgent, method string, params any) (json.RawMessage, error) {
	if agent == nil {
		return nil, errGatewayAgentDisconnected
	}
	select {
	case <-agent.closed:
		return nil, errGatewayAgentDisconnected
	default:
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := atomic.AddInt64(&agent.reqID, 1)
	ch := agent.registerPending(id, "")
	defer agent.unregisterPending(id)
	if err := agent.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"id":      id,
		"params":  params,
	}); err != nil {
		return nil, fmt.Errorf("%w: %s dispatch failed: %v", errGatewayAgentDisconnected, method, err)
	}
	for {
		msg, ok, err := ch.dequeue()
		if err != nil {
			return nil, err
		}
		if ok {
			if msg.Parsed != nil {
				if _, hasID := msg.Parsed["id"]; hasID {
					if rpcErr, exists := msg.Parsed["error"]; exists && rpcErr != nil {
						if detail, ok := rpcErr.(map[string]any); ok {
							if text, _ := detail["message"].(string); strings.TrimSpace(text) != "" {
								return nil, errors.New(strings.TrimSpace(text))
							}
						}
						return nil, fmt.Errorf("%s failed: %v", method, rpcErr)
					}
					if result, exists := msg.Parsed["result"]; exists {
						raw, marshalErr := json.Marshal(result)
						if marshalErr != nil {
							return nil, marshalErr
						}
						return raw, nil
					}
					return nil, nil
				}
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ch.notify:
		case <-agent.closed:
			return nil, errGatewayAgentDisconnected
		}
	}
}
