package agentserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/user/doops/agent/pkg/dispatcher"
	"github.com/user/doops/protocol/api"
	"io"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
)

type DoagentToolTrace struct {
	ToolCallID                      string
	ToolName                        string
	Status                          string
	ErrorCode                       string
	ExitCode                        *int32
	policyDenial                    string
	AttestationSchema               string
	ContextSchema                   string
	OperationID                     string
	ContextDigest                   string
	PlanDigest                      string
	PlanBindingDigest               string
	ExecutionMode                   string
	MutationAuthorized              *bool
	MutationAuthorityDigest         string
	CapabilityKey                   string
	AttestedTool                    string
	EvidenceKind                    string
	EvidenceSubject                 string
	ObservedAt                      string
	CanonicalScope                  map[string]interface{}
	ScopeDigest                     string
	InputDigest                     string
	AttestedResultDigest            string
	PublicResultDigest              string
	InputJSON                       json.RawMessage `json:"-" yaml:"-"`
	ResultJSON                      json.RawMessage `json:"-" yaml:"-"`
	Sequence                        uint64          `json:"-" yaml:"-"`
	TerminalSequence                uint64          `json:"-" yaml:"-"`
	expectedSessionID               string
	expectedMutationAuthorityDigest string
}

type DoagentToolTraceCollector struct {
	mu                              sync.Mutex
	Calls                           map[string]DoagentToolTrace `json:"-" yaml:"-"`
	sequence                        uint64
	collectAgentReport              bool
	ordinaryAsk                     bool
	AllowBashApplyEvidence          bool `json:"-" yaml:"-"`
	expectedSessionID               string
	expectedMutationAuthorityDigest string
	finalMessage                    string
	finalReport                     json.RawMessage
	turnResult                      map[string]interface{}
	defaultModel                    string
	observedModel                   string
	inputTokens                     uint64
	OnToolTerminal                  func(DoagentToolTrace) `json:"-" yaml:"-"`
	outputTokens                    uint64
	totalTokens                     uint64
}

func (c *DoagentToolTraceCollector) setDefaultModel(model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.defaultModel = strings.TrimSpace(model)
}

func (c *DoagentToolTraceCollector) observeUsageLocked(update map[string]interface{}) {
	if rawModel, ok := update["model"].(string); ok {
		if m := strings.TrimSpace(rawModel); m != "" && ValidCredentialMetadataToken(m, 128) {
			c.observedModel = m
		}
	}
	readTokenUint := func(src map[string]interface{}, key string) (uint64, bool) {
		val, exists := src[key]
		if !exists || val == nil {
			return 0, false
		}
		encoded, err := json.Marshal(val)
		if err != nil {
			return 0, false
		}
		var n uint64
		if err := json.Unmarshal(encoded, &n); err != nil {
			return 0, false
		}
		return n, true
	}
	apply := func(src map[string]interface{}) {
		if inTok, ok := readTokenUint(src, "inputTokens"); ok && inTok > c.inputTokens {
			c.inputTokens = inTok
		}
		if outTok, ok := readTokenUint(src, "outputTokens"); ok && outTok > c.outputTokens {
			c.outputTokens = outTok
		}
		if totTok, ok := readTokenUint(src, "totalTokens"); ok && totTok > c.totalTokens {
			c.totalTokens = totTok
		}
	}
	if usage, ok := update["usage"].(map[string]interface{}); ok {
		apply(usage)
	}
	apply(update)
}

func (c *DoagentToolTraceCollector) attachUsageToResponse(v interface{}) interface{} {
	resp, ok := v.(api.JSONRPCResponse)
	if !ok || resp.Result == nil {
		return v
	}
	resultMap, ok := resp.Result.(map[string]interface{})
	if !ok {
		return v
	}
	c.mu.Lock()
	model := c.observedModel
	if model == "" {
		model = c.defaultModel
	}
	inTok, outTok, totTok := c.inputTokens, c.outputTokens, c.totalTokens
	c.mu.Unlock()
	if totTok == 0 && (inTok > 0 || outTok > 0) {
		totTok = inTok + outTok
	}
	if model == "" && inTok == 0 && outTok == 0 && totTok == 0 {
		return v
	}
	const maxAuditInt = uint64(1<<63 - 1)
	clamp := func(x uint64) int64 {
		if x > maxAuditInt {
			return int64(maxAuditInt)
		}
		return int64(x)
	}
	resultMap["_doops_usage"] = map[string]interface{}{
		"model":         model,
		"input_tokens":  clamp(inTok),
		"output_tokens": clamp(outTok),
		"total_tokens":  clamp(totTok),
	}
	resp.Result = resultMap
	return resp
}

func NewDoagentToolTraceCollector(collectAgentReport bool) *DoagentToolTraceCollector {
	return &DoagentToolTraceCollector{
		Calls:              make(map[string]DoagentToolTrace),
		collectAgentReport: collectAgentReport,
	}
}

func (c *DoagentToolTraceCollector) BindSession(sessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expectedSessionID = strings.TrimSpace(sessionID)
}

func (c *DoagentToolTraceCollector) BindMutationAuthority(digest string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expectedMutationAuthorityDigest = strings.TrimSpace(digest)
}

func (c *DoagentToolTraceCollector) Collect(update map[string]interface{}) error {
	if update["replay"] == true {
		return nil
	}
	c.mu.Lock()
	c.observeUsageLocked(update)
	c.mu.Unlock()
	if update["sessionUpdate"] == "turn_finished" {
		terminal, err := doagentUIStrings(update, []string{"turnId", "status", "stopReason", "failureClass", "failureReason", "error"})
		if err != nil {
			return err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.turnResult = terminal
		return nil
	}
	if update["sessionUpdate"] == "agent_report" {
		if !c.collectAgentReport {
			return nil
		}
		report, ok := update["report"].(map[string]interface{})
		if !ok {
			return fmt.Errorf("agent report must be an object")
		}
		encoded, err := stableDoagentJSON(report)
		if err != nil {
			return fmt.Errorf("encode agent report: %w", err)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.finalReport) != 0 {
			return fmt.Errorf("multiple agent reports were observed")
		}
		c.finalReport = encoded
		return nil
	}
	if update["sessionUpdate"] == "agent_message" {
		text, err := doagentAgentMessageText(update["content"])
		if err != nil {
			return err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.finalMessage != "" {
			return fmt.Errorf("multiple final agent messages were observed")
		}
		c.finalMessage = text
		return nil
	}
	if update["sessionUpdate"] == doagentStreamedReplyUpdate {
		text, err := doagentAgentMessageText(update["content"])
		if err != nil {
			return err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.finalMessage == "" {
			c.finalMessage = text
		}
		return nil
	}
	updateType, _ := update["sessionUpdate"].(string)
	if updateType != "tool_call" && updateType != "tool_call_update" {
		return nil
	}
	if c.ordinaryAsk && StringField(update, "turnId") == "" {
		return nil
	}
	toolCallID, _ := update["toolCallId"].(string)
	if strings.TrimSpace(toolCallID) == "" {
		return nil
	}

	c.mu.Lock()

	trace, exists := c.Calls[toolCallID]
	wasTerminal := exists && (trace.Status == "completed" || trace.Status == "failed")
	c.sequence++
	if !exists {
		trace.ToolCallID = toolCallID
		trace.Sequence = c.sequence
	}
	if toolName := doagentToolName(update); toolName != "" {
		if trace.ToolName != "" && trace.ToolName != toolName {
			c.mu.Unlock()
			return fmt.Errorf("conflicting duplicate toolCallId %q tool name", toolCallID)
		}
		trace.ToolName = toolName
	}
	if input, ok, err := doagentToolInput(update); err != nil {
		c.mu.Unlock()
		return fmt.Errorf("read tool call %q input: %w", toolCallID, err)
	} else if ok {
		encoded, err := stableDoagentJSON(input)
		if err != nil {
			c.mu.Unlock()
			return fmt.Errorf("encode tool call %q input: %w", toolCallID, err)
		}
		if len(trace.InputJSON) != 0 && !bytes.Equal(trace.InputJSON, encoded) {
			c.mu.Unlock()
			return fmt.Errorf("conflicting duplicate toolCallId %q input", toolCallID)
		}
		trace.InputJSON = encoded
	}
	if status, _ := update["status"].(string); strings.TrimSpace(status) != "" {
		if (trace.Status == "completed" || trace.Status == "failed") && status != trace.Status {
			c.mu.Unlock()
			return fmt.Errorf("conflicting duplicate toolCallId %q status", toolCallID)
		}
		trace.Status = status
		if c.ordinaryAsk && status == "failed" && trace.ToolName == "Bash" && trace.policyDenial == "" {
			output, _ := doagentAgentMessageText(update["content"])
			if denial := dispatcher.ReportedDenial(output); denial != nil {
				trace.policyDenial = denial.Error()
			}
		}
	}
	if result, ok := update["rawOutput"]; ok {
		if err := mergeDoagentToolAttestationUpdate(update, result); err != nil {
			c.mu.Unlock()
			return fmt.Errorf("read tool call %q attestation: %w", toolCallID, err)
		}
		encoded, err := stableDoagentJSON(result)
		if err != nil {
			c.mu.Unlock()
			return fmt.Errorf("encode tool call %q result: %w", toolCallID, err)
		}
		if len(trace.ResultJSON) != 0 && !bytes.Equal(trace.ResultJSON, encoded) {
			c.mu.Unlock()
			return fmt.Errorf("conflicting duplicate toolCallId %q result", toolCallID)
		}
		trace.ResultJSON = encoded
	}
	stringFields := []struct {
		source string
		target *string
	}{
		{"attestationSchemaVersion", &trace.AttestationSchema},
		{"contextSchemaVersion", &trace.ContextSchema},
		{"operationId", &trace.OperationID},
		{"contextDigest", &trace.ContextDigest},
		{"planDigest", &trace.PlanDigest},
		{"planBindingDigest", &trace.PlanBindingDigest},
		{"executionMode", &trace.ExecutionMode},
		{"mutationAuthorityDigest", &trace.MutationAuthorityDigest},
		{"capabilityKey", &trace.CapabilityKey},
		{"attestedTool", &trace.AttestedTool},
		{"evidenceKind", &trace.EvidenceKind},
		{"evidenceSubject", &trace.EvidenceSubject},
		{"scopeDigest", &trace.ScopeDigest},
		{"inputDigest", &trace.InputDigest},
		{"resultDigest", &trace.AttestedResultDigest},
		{"publicResultDigest", &trace.PublicResultDigest},
	}
	if (c.ordinaryAsk || c.AllowBashApplyEvidence) && (trace.Status == "completed" || trace.Status == "failed") {
		if number, ok := update["exitCode"].(json.Number); ok {
			value, err := number.Int64()
			if err != nil || value != int64(int32(value)) {
				c.mu.Unlock()
				return fmt.Errorf("invalid tool exitCode")
			}
			exit := int32(value)
			if trace.ExitCode != nil && *trace.ExitCode != exit {
				c.mu.Unlock()
				return fmt.Errorf("conflicting tool exitCode")
			}
			trace.ExitCode = &exit
		}
		if code := StringField(update, "errorCode"); code != "" {
			if trace.ErrorCode != "" && trace.ErrorCode != code {
				c.mu.Unlock()
				return fmt.Errorf("conflicting tool errorCode")
			}
			trace.ErrorCode = code
		}
	}
	for _, field := range stringFields {
		value, exists := update[field.source]
		if !exists {
			continue
		}
		text, ok := value.(string)
		if !ok {
			c.mu.Unlock()
			return fmt.Errorf("%s must be a string", field.source)
		}
		if *field.target != "" && *field.target != text {
			c.mu.Unlock()
			return fmt.Errorf("conflicting %s", field.source)
		}
		*field.target = text
	}
	if (trace.Status == "completed" || trace.Status == "failed") && trace.ObservedAt == "" {
		trace.ObservedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if (trace.Status == "completed" || trace.Status == "failed") && trace.TerminalSequence == 0 {
		trace.TerminalSequence = c.sequence
	}
	if value, exists := update["mutationAuthorized"]; exists {
		authorized, ok := value.(bool)
		if !ok {
			c.mu.Unlock()
			return fmt.Errorf("mutationAuthorized must be a boolean")
		}
		if trace.MutationAuthorized != nil && *trace.MutationAuthorized != authorized {
			c.mu.Unlock()
			return fmt.Errorf("conflicting mutationAuthorized")
		}
		trace.MutationAuthorized = &authorized
	}
	if value, exists := update["canonicalScope"]; exists {
		scope, ok := value.(map[string]interface{})
		if !ok {
			c.mu.Unlock()
			return fmt.Errorf("canonicalScope must be an object")
		}
		if trace.CanonicalScope != nil && !reflect.DeepEqual(trace.CanonicalScope, scope) {
			c.mu.Unlock()
			return fmt.Errorf("conflicting canonicalScope")
		}
		trace.CanonicalScope = scope
	}
	c.Calls[toolCallID] = trace
	var emitCopy *DoagentToolTrace
	var emitCB func(DoagentToolTrace)
	if !wasTerminal && (trace.Status == "completed" || trace.Status == "failed") && c.OnToolTerminal != nil {
		copied := trace
		emitCopy = &copied
		emitCB = c.OnToolTerminal
	}
	c.mu.Unlock()
	if emitCB != nil && emitCopy != nil {
		emitCB(*emitCopy)
	}
	return nil
}

func doagentToolName(update map[string]interface{}) string {
	for _, field := range []string{"toolName", "name"} {
		if value, _ := update[field].(string); strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	for _, field := range []string{"input", "args", "rawInput"} {
		value, ok := update[field]
		if !ok {
			continue
		}
		_, toolName := normalizeDoagentToolInput(value)
		if toolName != "" {
			return toolName
		}
	}
	return ""
}

func doagentToolInput(update map[string]interface{}) (interface{}, bool, error) {
	var input interface{}
	found := false
	for _, field := range []string{"input", "args", "rawInput"} {
		value, ok := update[field]
		if !ok {
			continue
		}
		normalized, _ := normalizeDoagentToolInput(value)
		if found {
			current, err := stableDoagentJSON(normalized)
			if err != nil {
				return nil, false, err
			}
			previous, err := stableDoagentJSON(input)
			if err != nil {
				return nil, false, err
			}
			if !bytes.Equal(previous, current) {
				return nil, false, fmt.Errorf("conflicting input fields")
			}
			continue
		}
		input = normalized
		found = true
	}
	return input, found, nil
}

func normalizeDoagentToolInput(value interface{}) (interface{}, string) {
	object, ok := value.(map[string]interface{})
	if !ok {
		return value, ""
	}
	toolName, _ := object["toolName"].(string)
	if strings.TrimSpace(toolName) == "" {
		toolName, _ = object["name"].(string)
	}
	toolName = strings.TrimSpace(toolName)
	if toolName == "" {
		return value, ""
	}
	for _, field := range []string{"args", "arguments", "input"} {
		if args, exists := object[field]; exists {
			return args, toolName
		}
	}
	return value, toolName
}

func (c *DoagentToolTraceCollector) orderedTraces() []DoagentToolTrace {
	c.mu.Lock()
	defer c.mu.Unlock()

	traces := make([]DoagentToolTrace, 0, len(c.Calls))
	for id, trace := range c.Calls {
		trace.ToolCallID = id
		trace.expectedSessionID = c.expectedSessionID
		trace.expectedMutationAuthorityDigest = c.expectedMutationAuthorityDigest
		traces = append(traces, trace)
	}
	sort.Slice(traces, func(i, j int) bool {
		if traces[i].Sequence == traces[j].Sequence {
			return traces[i].ToolCallID < traces[j].ToolCallID
		}
		return traces[i].Sequence < traces[j].Sequence
	})
	return traces
}

func (c *DoagentToolTraceCollector) Completed() []DoagentToolTrace {
	var traces []DoagentToolTrace
	for _, trace := range c.orderedTraces() {
		if trace.eligible() {
			traces = append(traces, trace)
		}
	}
	return traces
}

func StringSliceContains(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

type doagentRuntimeToolBinding struct {
	Server string
	Tool   string
}

func RuntimeToolBinding(modelTool string) doagentRuntimeToolBinding {
	if spec, ok := lookupStructuredDoopsMutationSpec(modelTool); ok {
		return doagentRuntimeToolBinding{Server: spec.Server, Tool: spec.MCPTool}
	}
	return doagentRuntimeToolBinding{}
}

func stableDoagentJSON(value interface{}) (json.RawMessage, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoded, err := DecodeDoagentJSONValue(data)
	if err != nil {
		return nil, err
	}
	return json.Marshal(decoded)
}

func DecodeDoagentJSONValue(data []byte) (interface{}, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value interface{}
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("expected exactly one JSON value")
		}
		return nil, err
	}
	return value, nil
}

func StringField(object map[string]interface{}, field string) string {
	value, _ := object[field].(string)
	return value
}
