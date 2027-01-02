package server

import (
	"github.com/user/doops/agent/pkg/agentserver"
	"strings"
	"testing"
)

func TestCOSSnapshotGatewayCapabilityIsSeparateFromAgent(t *testing.T) {
	for _, agent := range []*GatewayAgent{nil, {}, {COSSnapshotExecutable: true}} {
		capabilities := clientCapabilitiesFor(agent, agentserver.DefaultTimeouts().DetachedTaskTimeout)
		gatewayProtocols, _ := capabilities["gatewayProtocols"].(map[string]interface{})
		if !cosSnapshotExecutableCapabilityCompatible(gatewayProtocols[agentserver.CosSnapshotExecutableProtocol]) {
			t.Fatalf("Gateway capability absent: %#v", capabilities)
		}
		protocols, _ := capabilities["protocols"].(map[string]interface{})
		if _, exists := protocols[agentserver.CosSnapshotExecutableProtocol]; exists {
			t.Fatalf("Gateway capability confused with Agent projection: %#v", capabilities)
		}
	}
	current := &GatewayAgent{}
	initialize := gatewayTestInitializeResult("cos")
	initialize["capabilities"].(map[string]interface{})["protocols"].(map[string]interface{})[agentserver.CosSnapshotExecutableProtocol] = agentserver.CosSnapshotExecutableCapability()
	current.applyInitializeResult(initialize)
	if !current.COSSnapshotExecutable {
		t.Fatal("Agent capability not decoded")
	}
	current.applyInitializeResult(gatewayTestInitializeResult("legacy"))
	if current.COSSnapshotExecutable {
		t.Fatal("Agent capability survived replacement metadata")
	}
}

func TestCOSSnapshotAgentAdvertisesCapabilityOverWebSocket(t *testing.T) {
	gw := agentserver.NewGateway()
	server := newGatewayAuthorizedAgentServer(t, gw)
	defer server.Close()
	conn := dialAgentTestWS(t, server.URL)
	defer conn.Close()
	if err := conn.WriteJSON(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]interface{}{}}); err != nil {
		t.Fatal(err)
	}
	var response map[string]interface{}
	if err := conn.ReadJSON(&response); err != nil {
		t.Fatal(err)
	}
	result, _ := response["result"].(map[string]interface{})
	capabilities, _ := result["capabilities"].(map[string]interface{})
	protocols, _ := capabilities["protocols"].(map[string]interface{})
	if !cosSnapshotExecutableCapabilityCompatible(protocols[agentserver.CosSnapshotExecutableProtocol]) {
		t.Fatalf("Agent did not advertise executable sync: %#v", response)
	}
}

func TestStructuredSSHCapabilityRequiresExactSchema(t *testing.T) {
	if !structuredSSHCapabilityCompatible(agentserver.StructuredSSHCapability()) {
		t.Fatal("current structured SSH capability must be accepted")
	}
	for _, legacy := range []interface{}{
		nil,
		structuredSSHSchema,
		map[string]interface{}{
			"schemaVersion":  structuredSSHSchema,
			"tool":           "doops_shell",
			"structuredArgv": true,
		},
		map[string]interface{}{
			"schemaVersion": structuredSSHSchema,
			"tool":          "doops_ssh",
		},
	} {
		if structuredSSHCapabilityCompatible(legacy) {
			t.Fatalf("legacy or incomplete capability was accepted: %#v", legacy)
		}
	}
}

func TestExecutionLifecycleCapabilityRequiresExactSchema(t *testing.T) {
	if !executionLifecycleCapabilityCompatible(agentserver.ExecutionLifecycleCapability()) {
		t.Fatal("current execution lifecycle capability must be accepted")
	}
	for name, invalid := range invalidExecutionLifecycleCapabilities() {
		if executionLifecycleCapabilityCompatible(invalid) {
			t.Fatalf("invalid lifecycle capability %s was accepted: %#v", name, invalid)
		}
	}
}

func invalidExecutionLifecycleCapabilities() map[string]interface{} {
	cases := map[string]interface{}{"missing": nil, "boolean": true, "string": executionLifecycleSchema}
	for field := range agentserver.ExecutionLifecycleCapability() {
		missing := agentserver.ExecutionLifecycleCapability()
		delete(missing, field)
		cases["missing-"+field] = missing
		wrongType := agentserver.ExecutionLifecycleCapability()
		wrongType[field] = 1
		cases["wrong-type-"+field] = wrongType
		disabled := agentserver.ExecutionLifecycleCapability()
		disabled[field] = false
		cases["disabled-"+field] = disabled
	}
	version := agentserver.ExecutionLifecycleCapability()
	version["schemaVersion"] = "unsupported"
	cases["version"] = version
	extra := agentserver.ExecutionLifecycleCapability()
	extra["extra"] = true
	cases["extra"] = extra
	return cases
}

func TestClientCapabilitiesExposeOnlyAgentAdvertisedProtocols(t *testing.T) {
	legacy := clientCapabilitiesFor(&GatewayAgent{}, agentserver.DefaultTimeouts().DetachedTaskTimeout)
	if protocols, ok := legacy["protocols"].(map[string]interface{}); ok && len(protocols) != 0 {
		t.Fatalf("legacy Agent exposed unsupported protocols: %#v", legacy)
	}

	current := clientCapabilitiesFor(&GatewayAgent{StructuredSSH: true, NativeSSH: true, ManagedSudo: true, ExecutionLifecycle: true}, agentserver.DefaultTimeouts().DetachedTaskTimeout)
	protocols, ok := current["protocols"].(map[string]interface{})
	if !ok || !structuredSSHCapabilityCompatible(protocols[structuredSSHProtocol]) {
		t.Fatalf("current Agent did not expose structured SSH: %#v", current)
	}
	if !nativeSSHCapabilityCompatible(protocols[agentserver.NativeSSHProtocol]) {
		t.Fatalf("current Agent did not expose native SSH: %#v", current)
	}
	if !managedSudoCapabilityCompatible(protocols[agentserver.ManagedSudoProtocol]) {
		t.Fatalf("current Agent did not expose managedSudo: %#v", current)
	}
	if !executionLifecycleCapabilityCompatible(protocols[executionLifecycleProtocol]) {
		t.Fatalf("current Agent did not expose background lifecycle: %#v", current)
	}
}

func TestClientCapabilitiesExposeOnlyVerifiedReleaseCommit(t *testing.T) {
	legacy := clientCapabilitiesFor(&GatewayAgent{ReleaseCommit: ""}, agentserver.DefaultTimeouts().DetachedTaskTimeout)
	if _, ok := legacy["releaseCommit"]; ok {
		t.Fatalf("legacy Agent exposed an empty release commit: %#v", legacy)
	}

	release := strings.Repeat("a", 40)
	current := clientCapabilitiesFor(&GatewayAgent{ReleaseCommit: release}, agentserver.DefaultTimeouts().DetachedTaskTimeout)
	if got := current["releaseCommit"]; got != release {
		t.Fatalf("current Agent release commit = %#v", got)
	}
	short := clientCapabilitiesFor(&GatewayAgent{ReleaseCommit: "cc4a56843"}, agentserver.DefaultTimeouts().DetachedTaskTimeout)
	if _, ok := short["releaseCommit"]; ok {
		t.Fatalf("short Agent release commit was accepted: %#v", short)
	}
}

func TestCredentialPlanCapabilityRequiresExactContract(t *testing.T) {
	valid := agentserver.CredentialPlanCapability()
	if !credentialPlanCapabilityCompatible(valid) {
		t.Fatalf("current credential plan capability rejected: %#v", valid)
	}

	for name, capability := range map[string]interface{}{
		"legacy string": credentialPlanProtocolV2,
		"missing source revision": map[string]interface{}{
			"schemaVersion":            credentialPlanProtocolV2,
			"declarationSchemaVersion": credentialPlanDeclarationV3,
			"targetBinding":            true,
			"sessionBinding":           true,
			"buildDefinition":          true,
		},
		"wrong declaration schema": map[string]interface{}{
			"schemaVersion":            credentialPlanProtocolV2,
			"declarationSchemaVersion": "doops.sh/v2",
			"sourceRevision":           true,
			"targetBinding":            true,
			"sessionBinding":           true,
			"buildDefinition":          true,
		},
		"unknown field": map[string]interface{}{
			"schemaVersion":            credentialPlanProtocolV2,
			"declarationSchemaVersion": credentialPlanDeclarationV3,
			"sourceRevision":           true,
			"targetBinding":            true,
			"sessionBinding":           true,
			"buildDefinition":          true,
			"legacyFallback":           true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if credentialPlanCapabilityCompatible(capability) {
				t.Fatalf("incompatible credential plan capability accepted: %#v", capability)
			}
		})
	}
}

func TestManagedSudoCapabilityRequiresExactContract(t *testing.T) {
	if !managedSudoCapabilityCompatible(agentserver.ManagedSudoCapability()) {
		t.Fatal("current managedSudo capability must be accepted")
	}
	for _, invalid := range []interface{}{
		nil,
		true,
		managedSudoSchema,
		map[string]interface{}{"schemaVersion": managedSudoSchema, "sshSudo": true},
		map[string]interface{}{"schemaVersion": managedSudoSchema, "sshSudo": true, "shellSudo": false},
		map[string]interface{}{"schemaVersion": "wrong", "sshSudo": true, "shellSudo": true},
		map[string]interface{}{"schemaVersion": managedSudoSchema, "sshSudo": true, "shellSudo": true, "extra": true},
	} {
		if managedSudoCapabilityCompatible(invalid) {
			t.Fatalf("invalid managedSudo capability accepted: %#v", invalid)
		}
	}
}
