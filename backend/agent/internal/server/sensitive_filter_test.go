package server

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func openSensitiveStore(t *testing.T) *testMongoStore {
	t.Helper()
	store := openTestGatewayStore(t)
	t.Cleanup(func() { store.Close() })
	return store
}

func TestSensitiveFilterRulesPersistAndMatch(t *testing.T) {
	store := openTestGatewayStoreDedicated(t, "", "", true)
	t.Cleanup(func() { store.Close() })
	created, skipped, err := store.AddSensitiveRules([]SensitiveRuleInput{
		{Text: "  RM   -RF  ", Scope: "command"},
		{Text: "CANARY_SENSITIVE_TERM", Scope: "prompt"},
		{Text: "rm -rf", Scope: "command"},
	})
	if err != nil {
		t.Fatalf("add rules: %v", err)
	}
	if len(created) != 2 || len(skipped) != 1 || skipped[0] != "rm -rf" {
		t.Fatalf("created=%d skipped=%v", len(created), skipped)
	}
	if created[0].Scope != sensitiveScopeCommand || !created[0].Enabled || created[0].ID == "" {
		t.Fatalf("unexpected command rule: %+v", created[0])
	}

	var persisted mongoSensitiveFilterDoc
	if err := store.Collection(gatewayMongoSchemaCollection).FindOne(context.Background(), bson.D{
		{Key: "_id", Value: gatewayMongoSensitiveFilterDocID},
	}).Decode(&persisted); err != nil {
		t.Fatalf("read persisted filter doc: %v", err)
	}
	if len(persisted.Filter.Rules) != 2 {
		t.Fatalf("persisted %d rules, want 2", len(persisted.Filter.Rules))
	}

	view, err := store.ListSensitiveFilter()
	if err != nil {
		t.Fatalf("list filter: %v", err)
	}
	if len(view.Rules) != 2 {
		t.Fatalf("listed %d rules, want 2", len(view.Rules))
	}
	if view.Enabled {
		t.Fatal("filter must be disabled by default")
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "please Run   rm -rf /tmp/x", sensitiveScopeCommand); blocked {
		t.Fatal("disabled filter must not match even when a rule exists")
	}
	if _, err := store.UpdateSensitiveFilter(new(true), nil); err != nil {
		t.Fatalf("enable filter: %v", err)
	}

	if rule, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "please Run   rm -rf /tmp/x", sensitiveScopeCommand); !blocked {
		t.Fatal("expected command rule to match case-insensitively with folded whitespace")
	} else if rule != created[0].ID {
		t.Fatalf("matched rule %q, want %q", rule, created[0].ID)
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "run rm -rf /tmp/x", sensitiveScopePrompt); blocked {
		t.Fatal("command rule must not match prompts")
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "here is CANARY_SENSITIVE_TERM", sensitiveScopePrompt); !blocked {
		t.Fatal("expected prompt rule to match")
	}

	// Reopen against the same MongoDB database and prove system_state is the source of truth.
	reopened := reopenTestGatewayStore(t, store, true)
	defer reopened.Close()
	view, err = reopened.ListSensitiveFilter()
	if err != nil || len(view.Rules) != 2 {
		t.Fatalf("reopened view=%d err=%v", len(view.Rules), err)
	}
	if !view.Enabled {
		t.Fatal("enabled switch must persist across reopen")
	}
}

func TestSensitiveFilterRuleLifecycle(t *testing.T) {
	store := openSensitiveStore(t)
	created, _, err := store.AddSensitiveRules([]SensitiveRuleInput{{Text: "kubectl delete", Scope: "all"}})
	if err != nil {
		t.Fatalf("add rule: %v", err)
	}
	rule := created[0]
	updated, err := store.SetSensitiveRuleEnabled(rule.ID, false)
	if err != nil || updated.Enabled {
		t.Fatalf("disable rule: enabled=%v err=%v", updated.Enabled, err)
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "kubectl delete pod", sensitiveScopeCommand); blocked {
		t.Fatal("disabled rule must not match")
	}
	if _, err := store.SetSensitiveRuleEnabled("sw_missing", true); !errors.Is(err, errSensitiveRuleNotFound) {
		t.Fatalf("missing rule err = %v", err)
	}
	if err := store.DeleteSensitiveRule(rule.ID); err != nil {
		t.Fatalf("delete rule: %v", err)
	}
	if err := store.DeleteSensitiveRule(rule.ID); !errors.Is(err, errSensitiveRuleNotFound) {
		t.Fatalf("second delete err = %v", err)
	}
	view, err := store.ListSensitiveFilter()
	if err != nil || len(view.Rules) != 0 {
		t.Fatalf("view=%d err=%v", len(view.Rules), err)
	}
}

func TestSensitiveFilterWhitelists(t *testing.T) {
	store := openSensitiveStore(t)
	if _, _, err := store.AddSensitiveRules([]SensitiveRuleInput{{Text: "drop database", Scope: "all"}}); err != nil {
		t.Fatalf("add rule: %v", err)
	}
	if _, err := store.UpdateSensitiveFilter(new(true), nil); err != nil {
		t.Fatalf("enable filter: %v", err)
	}

	if _, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "drop database prod", sensitiveScopeCommand); !blocked {
		t.Fatal("expected block before whitelisting")
	}
	if _, err := store.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "user", UserID: "usr_a"}); err != nil {
		t.Fatalf("whitelist user: %v", err)
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "other", "node", "drop database prod", sensitiveScopeCommand); blocked {
		t.Fatal("whitelisted user must be exempt on every target")
	}
	if _, blocked := store.MatchSensitiveText("usr_b", "dev", "node", "drop database prod", sensitiveScopeCommand); !blocked {
		t.Fatal("other users must still be filtered")
	}

	if _, err := store.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "target", Cluster: "dev"}); err != nil {
		t.Fatalf("whitelist target: %v", err)
	}
	if _, blocked := store.MatchSensitiveText("usr_b", "dev", "any-instance", "drop database prod", sensitiveScopeCommand); blocked {
		t.Fatal("cluster-wide target whitelist must cover every instance")
	}
	if _, blocked := store.MatchSensitiveText("usr_b", "prod", "node", "drop database prod", sensitiveScopeCommand); !blocked {
		t.Fatal("other clusters must still be filtered")
	}

	if _, err := store.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "target", Cluster: "dev"}); !errors.Is(err, errSensitiveWhitelistExists) {
		t.Fatalf("duplicate target err = %v", err)
	}
	if err := store.DeleteSensitiveWhitelist(SensitiveWhitelistInput{Kind: "user", UserID: "usr_a"}); err != nil {
		t.Fatalf("delete user whitelist: %v", err)
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "prod", "node", "drop database prod", sensitiveScopeCommand); !blocked {
		t.Fatal("removed user whitelist must be filtered again")
	}
}

func TestSensitiveFilterValidation(t *testing.T) {
	store := openSensitiveStore(t)
	cases := []struct {
		name  string
		input SensitiveRuleInput
	}{
		{name: "empty text", input: SensitiveRuleInput{Scope: "all"}},
		{name: "newline", input: SensitiveRuleInput{Text: "line\nbreak", Scope: "all"}},
		{name: "control", input: SensitiveRuleInput{Text: "bell\a", Scope: "all"}},
		{name: "bad scope", input: SensitiveRuleInput{Text: "term", Scope: "other"}},
	}
	for _, tc := range cases {
		if _, _, err := store.AddSensitiveRules([]SensitiveRuleInput{tc.input}); !errors.Is(err, errSensitiveInvalid) {
			t.Fatalf("%s err = %v", tc.name, err)
		}
	}
	if _, err := store.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "user"}); !errors.Is(err, errSensitiveInvalid) {
		t.Fatalf("empty user err = %v", err)
	}
	if _, err := store.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "user", UserID: "usr_a", Cluster: "dev"}); !errors.Is(err, errSensitiveInvalid) {
		t.Fatalf("user with cluster err = %v", err)
	}
	if _, err := store.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "target", UserID: "usr_a", Cluster: "dev"}); !errors.Is(err, errSensitiveInvalid) {
		t.Fatalf("target with user err = %v", err)
	}
	if _, err := store.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "target", Cluster: "dev node"}); !errors.Is(err, errSensitiveInvalid) {
		t.Fatalf("target with space err = %v", err)
	}
}

func TestSensitiveFilterCorruptFileFailsOpen(t *testing.T) {
	store := openSensitiveStore(t)
	if _, _, err := store.AddSensitiveRules([]SensitiveRuleInput{{Text: "secret", Scope: "all"}}); err != nil {
		t.Fatalf("add rule: %v", err)
	}
	if _, err := store.UpdateSensitiveFilter(new(true), nil); err != nil {
		t.Fatalf("enable filter: %v", err)
	}
	if _, err := store.Collection(gatewayMongoSchemaCollection).UpdateOne(
		context.Background(),
		bson.D{{Key: "_id", Value: gatewayMongoSensitiveFilterDocID}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "filter", Value: "{broken"}}}},
	); err != nil {
		t.Fatalf("corrupt filter document: %v", err)
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "secret", sensitiveScopeCommand); blocked {
		t.Fatal("corrupt filter document must fail open")
	}
	if _, err := store.ListSensitiveFilter(); err == nil {
		t.Fatal("list must report the corrupt filter document")
	}
}

func TestSensitiveFilterToggle(t *testing.T) {
	store := openTestGatewayStoreDedicated(t, "", "", true)
	t.Cleanup(func() { store.Close() })
	if _, _, err := store.AddSensitiveRules([]SensitiveRuleInput{{Text: "drop table", Scope: "command"}}); err != nil {
		t.Fatalf("add rule: %v", err)
	}
	if view, err := store.ListSensitiveFilter(); err != nil || view.Enabled {
		t.Fatalf("default enabled=%v err=%v", view.Enabled, err)
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "drop table users", sensitiveScopeCommand); blocked {
		t.Fatal("filter must stay open until enabled")
	}
	if _, err := store.UpdateSensitiveFilter(new(true), nil); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "drop table users", sensitiveScopeCommand); !blocked {
		t.Fatal("enabled filter must block")
	}
	if _, err := store.UpdateSensitiveFilter(new(false), nil); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, blocked := store.MatchSensitiveText("usr_a", "dev", "node", "drop table users", sensitiveScopeCommand); blocked {
		t.Fatal("disabled filter must stop blocking")
	}
	reopened := reopenTestGatewayStore(t, store, true)
	defer reopened.Close()
	if view, err := reopened.ListSensitiveFilter(); err != nil || view.Enabled {
		t.Fatalf("reopened enabled=%v err=%v", view.Enabled, err)
	}
}

func TestSensitiveFilterExtractsOnlyUserText(t *testing.T) {
	cases := []struct {
		name string
		tool string
		args string
		want []sensitiveFilterSegment
	}{
		{name: "prompt", tool: "doops_agent_prompt", args: `{"instruction":"deploy"}`,
			want: []sensitiveFilterSegment{{text: "deploy", scope: sensitiveScopePrompt}}},
		{name: "shell", tool: "doops_shell", args: `{"command":"ls -la"}`,
			want: []sensitiveFilterSegment{{text: "ls -la", scope: sensitiveScopeCommand}}},
		{name: "background", tool: "doops_bg", args: `{"command":"tail -f log"}`,
			want: []sensitiveFilterSegment{{text: "tail -f log", scope: sensitiveScopeCommand}}},
		{name: "ssh", tool: "doops_ssh", args: `{"command":["rm","-rf","/tmp"]}`,
			want: []sensitiveFilterSegment{{text: "rm -rf /tmp", scope: sensitiveScopeCommand}}},
		{name: "structured k8s", tool: "doops_k8s", args: `{"command":"delete"}`, want: nil},
	}
	for _, tc := range cases {
		got := sensitiveFilterSegmentsForTool(tc.tool, json.RawMessage(tc.args))
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: got %#v, want %#v", tc.name, got, tc.want)
		}
	}
}

func TestSensitiveFilterBlocksGatewayToolCalls(t *testing.T) {
	fixture := newExecutionLifecycleFixture(t, GatewayHubOptions{})
	startClusterAgent(t, fixture, "dev")
	client := fixture.client(t, fixture.admin)
	auth, err := fixture.store.VerifyUserToken(fixture.admin.Plaintext)
	if err != nil {
		t.Fatalf("verify admin token: %v", err)
	}
	if _, _, err := fixture.store.AddSensitiveRules([]SensitiveRuleInput{
		{Text: "rm -rf /", Scope: "command"},
		{Text: "CANARY_PROMPT_TERM", Scope: "prompt"},
		{Text: "DROP CANARY_TABLE", Scope: "command"},
	}); err != nil {
		t.Fatalf("add rules: %v", err)
	}
	if _, err := fixture.store.UpdateSensitiveFilter(new(true), nil); err != nil {
		t.Fatalf("enable filter: %v", err)
	}

	lifecycleSend(t, client, 2, "doops_shell", "sensitive-session", map[string]any{"command": "echo DROP CANARY_TABLE"})
	response := readK8SFunctionalResponse(t, client, 2)
	rpcError, _ := response["error"].(map[string]any)
	if rpcError == nil || rpcError["code"] != float64(-32003) || rpcError["message"] != "sensitive_command_blocked" {
		t.Fatalf("expected command denial: %#v", response)
	}
	if response["result"] != nil {
		t.Fatalf("denied command must not reach the Agent: %#v", response)
	}

	lifecycleSend(t, client, 3, "doops_agent_prompt", "sensitive-session", map[string]any{"instruction": "run CANARY_PROMPT_TERM"})
	response = readK8SFunctionalResponse(t, client, 3)
	rpcError, _ = response["error"].(map[string]any)
	if rpcError == nil || rpcError["code"] != float64(-32003) || rpcError["message"] != "sensitive_prompt_blocked" {
		t.Fatalf("expected prompt denial: %#v", response)
	}

	// The whitelisted user is exempt even though the same text matches a rule.
	if _, err := fixture.store.AddSensitiveWhitelist(SensitiveWhitelistInput{Kind: "user", UserID: auth.UserID}); err != nil {
		t.Fatalf("whitelist admin: %v", err)
	}
	if rule, blocked := fixture.store.MatchSensitiveText(auth.UserID, "dev", "local", "echo rm -rf /", sensitiveScopeCommand); blocked {
		t.Fatalf("whitelisted user matched rule %q", rule)
	}
}
