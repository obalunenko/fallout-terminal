package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

const authoringArguments = `{"basedOnAuthoringRevision":"5","label":"Открыть шлюз","changes":[]}`

var taskIDPattern = regexp.MustCompile(`^t_[a-z2-7]{26}$`)

// confirmingAuthoring is an apply_authoring_changes handler that always asks
// for a confirmation guarded by the authoring revision. applies counts the
// applied calls.
func confirmingAuthoring(applies *atomic.Int32) agent.Handler {
	return func(_ context.Context, call *agent.Call) (agent.Reply, error) {
		return agent.NeedConfirmation(agent.Confirmation{
			Headline: "Изменить терминал " + agent.Quote("Шлюз"),
			Effects:  []string{agent.EffectLine("Гермодверь", "Заперта", "Открыта")},
			Guard:    agent.AuthoringGuard(call.Snapshot.AuthoringRevision),
			Apply: func(context.Context, agent.Snapshot) (proto.Message, error) {
				applies.Add(1)
				return &agentv1.AuthoringChangeResult{}, nil
			},
		}), nil
	}
}

// eventWaitTool is a wait_for_game_event handler whose wait matches when
// release closes.
func eventWaitTool(release <-chan struct{}) agent.Handler {
	return func(context.Context, *agent.Call) (agent.Reply, error) {
		return agent.LongRunning(agent.LongOperation{
			Kind:  agent.OperationEventWait,
			Limit: 10 * time.Minute,
			Run: func(ctx context.Context, timedOut <-chan struct{}) (proto.Message, error) {
				select {
				case <-release:
					return &agentv1.GameEventResult{Matched: true}, nil
				case <-timedOut:
					return &agentv1.GameEventResult{Message: "ничего не произошло"}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}), nil
	}
}

func arguments(t *testing.T, raw string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("arguments %s: %v", raw, err)
	}
	return v
}

// toolResult checks a CallToolResult and returns its structuredContent and
// the decoded text content.
func toolResult(t *testing.T, res map[string]any) (structured, text map[string]any) {
	t.Helper()
	if res["resultType"] != "complete" {
		t.Fatalf("resultType = %v, want complete", res["resultType"])
	}
	content, ok := res["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("content = %v, want one block", res["content"])
	}
	block := content[0].(map[string]any)
	if block["type"] != "text" {
		t.Fatalf("content type = %v, want text", block["type"])
	}
	if err := json.Unmarshal([]byte(block["text"].(string)), &text); err != nil {
		t.Fatalf("text content is not ProtoJSON: %v", err)
	}
	structured, _ = res["structuredContent"].(map[string]any)
	return structured, text
}

func TestListTools(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))
	h.register(t, "wait_for_game_event", eventWaitTool(release))
	h.register(t, "get_terminal", func(context.Context, *agent.Call) (agent.Reply, error) {
		return agent.Immediate(&agentv1.TerminalDetail{}), nil
	})
	h.register(t, "get_status", statusTool)

	res := h.call(t, "tools/list", nil, capsNone).result(t)
	if res["resultType"] != "complete" || res["ttlMs"] != float64(3600000) || res["cacheScope"] != "public" {
		t.Errorf("tools/list caching = %v %v %v, want complete 3600000 public", res["resultType"], res["ttlMs"], res["cacheScope"])
	}
	if _, ok := res["nextCursor"]; ok {
		t.Error("tools/list has nextCursor, want none")
	}

	catalogue := make(map[string]agent.Tool)
	for _, tool := range agent.Catalogue() {
		catalogue[tool.Name] = tool
	}
	var names []string
	for _, entry := range res["tools"].([]any) {
		def := entry.(map[string]any)
		name := def["name"].(string)
		names = append(names, name)
		checkListedToolDefinition(t, name, def, catalogue[name])
	}
	want := []string{"get_status", "get_terminal", "wait_for_game_event", "apply_authoring_changes"}
	if diff := cmp.Diff(want, names); diff != "" {
		t.Errorf("tools/list order (-want +got):\n%s", diff)
	}
}

// checkListedToolDefinition checks that def, the tools/list entry of the tool
// name, carries the title, description, schemas, annotations, and _meta of
// its catalogue entry tool.
func checkListedToolDefinition(t *testing.T, name string, def map[string]any, tool agent.Tool) {
	t.Helper()
	if def["title"] != tool.Title || def["description"] != tool.Description {
		t.Errorf("%s: title or description differ from the catalogue", name)
	}
	for _, part := range []struct {
		key string
		md  protoreflect.MessageDescriptor
	}{{"inputSchema", tool.Request}, {"outputSchema", tool.Result}} {
		var want any
		_ = json.Unmarshal(mustMessageSchema(t, part.md), &want)
		if diff := cmp.Diff(want, def[part.key]); diff != "" {
			t.Errorf("%s %s (-want +got):\n%s", name, part.key, diff)
		}
	}
	wantAnnotations := map[string]any{
		"readOnlyHint":    tool.Annotations.ReadOnly,
		"destructiveHint": tool.Annotations.Destructive,
		"idempotentHint":  tool.Annotations.Idempotent,
		"openWorldHint":   false,
	}
	if diff := cmp.Diff(wantAnnotations, def["annotations"]); diff != "" {
		t.Errorf("%s annotations (-want +got):\n%s", name, diff)
	}
	meta, hasMeta := def["_meta"]
	switch {
	case tool.Meta == nil && hasMeta:
		t.Errorf("%s _meta = %v, want none", name, meta)
	case tool.Meta != nil && !equalJSON(meta, tool.Meta):
		t.Errorf("%s _meta = %v, want %v", name, meta, tool.Meta)
	}
}

func TestCallToolComplete(t *testing.T) {
	h := newHarness(t)
	h.register(t, "get_status", statusTool)

	res := h.call(t, "tools/call", map[string]any{"name": "get_status", "arguments": map[string]any{}}, capsNone).result(t)
	structured, text := toolResult(t, res)
	if res["isError"] != false {
		t.Errorf("isError = %v, want false", res["isError"])
	}
	if diff := cmp.Diff(text, structured); diff != "" {
		t.Errorf("structuredContent differs from the text content (-text +structured):\n%s", diff)
	}
	if structured["applicationVersion"] != harnessVersion || structured["sessionOpen"] != true {
		t.Errorf("structuredContent = %v, want the handler's StatusResult", structured)
	}
}

func TestCallToolFailures(t *testing.T) {
	h := newHarness(t)
	h.register(t, "get_status", func(context.Context, *agent.Call) (agent.Reply, error) {
		return agent.Reply{}, agent.Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, "Нет такого")
	})
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))

	t.Run("error without a result field", func(t *testing.T) {
		res := h.call(t, "tools/call", map[string]any{"name": "get_status"}, capsNone).result(t)
		structured, text := toolResult(t, res)
		if structured != nil || res["isError"] != true {
			t.Errorf("structuredContent = %v, isError = %v; want none and true", structured, res["isError"])
		}
		if text["code"] != "AGENT_ERROR_CODE_NOT_FOUND" {
			t.Errorf("text = %v, want the AgentError", text)
		}
	})
	t.Run("invalid arguments", func(t *testing.T) {
		res := h.call(t, "tools/call", map[string]any{"name": "apply_authoring_changes", "arguments": map[string]any{"bogus": 1}}, capsNone).result(t)
		structured, _ := toolResult(t, res)
		if res["isError"] != true || dig(t, structured, "outcome", "error", "code") != "AGENT_ERROR_CODE_INVALID_ARGUMENT" {
			t.Errorf("result = %v, want INVALID_ARGUMENT with isError", res)
		}
	})
	t.Run("confirmation without dialogs or tasks", func(t *testing.T) {
		res := h.call(t, "tools/call", map[string]any{"name": "apply_authoring_changes", "arguments": arguments(t, authoringArguments)}, capsNone).result(t)
		structured, _ := toolResult(t, res)
		if res["isError"] != true || dig(t, structured, "outcome", "error", "code") != "AGENT_ERROR_CODE_CONFIRMATION_UNSUPPORTED" {
			t.Errorf("result = %v, want CONFIRMATION_UNSUPPORTED with isError", res)
		}
	})
	if applies.Load() != 0 {
		t.Errorf("applies = %d, want 0", applies.Load())
	}
}

func TestCallToolProtocolErrors(t *testing.T) {
	h := newHarness(t)
	h.register(t, "get_status", statusTool)
	tests := []struct {
		name   string
		params map[string]any
	}{
		{name: "tool outside the catalogue", params: map[string]any{"name": "delete_everything"}},
		{name: "catalogue tool without a handler", params: map[string]any{"name": "get_facility"}},
		{name: "empty tool name", params: map[string]any{"name": ""}},
		{name: "arguments not an object", params: map[string]any{"name": "get_status", "arguments": []any{1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h.call(t, "tools/call", tt.params, capsNone).rpcError(t, http.StatusOK, codeInvalidParams)
		})
	}
}

func TestCallToolCreatesTask(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.register(t, "wait_for_game_event", eventWaitTool(release))

	res := h.call(t, "tools/call", map[string]any{"name": "wait_for_game_event"}, capsTasks).result(t)
	taskID, _ := res["taskId"].(string)
	if !taskIDPattern.MatchString(taskID) {
		t.Errorf("taskId = %q, want t_ and 26 base32 characters", taskID)
	}
	delete(res, "taskId")
	delete(res, "_meta")
	want := map[string]any{
		"resultType":     "task",
		"status":         "working",
		"statusMessage":  "Ждёт события в игре",
		"createdAt":      "2026-11-30T21:32:00Z",
		"lastUpdatedAt":  "2026-11-30T21:32:00Z",
		"ttlMs":          float64((10*time.Minute + time.Hour).Milliseconds()),
		"pollIntervalMs": float64(1000),
	}
	if diff := cmp.Diff(want, res); diff != "" {
		t.Errorf("CreateTaskResult (-want +got):\n%s", diff)
	}

	// The task exists before the response is written.
	got := h.call(t, "tasks/get", map[string]any{"taskId": taskID}, capsTasks).result(t)
	if got["status"] != "working" {
		t.Errorf("tasks/get status = %v, want working", got["status"])
	}
}

func TestCallToolLongOperationWithoutTasks(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	close(release)
	h.register(t, "wait_for_game_event", eventWaitTool(release))

	for _, caps := range []map[string]any{capsNone, capsElicitation} {
		res := h.call(t, "tools/call", map[string]any{"name": "wait_for_game_event"}, caps).result(t)
		structured, _ := toolResult(t, res)
		if structured["matched"] != true {
			t.Errorf("structuredContent = %v, want the matched event", structured)
		}
	}
}

// requestConfirmation calls apply_authoring_changes as a dialog-only client
// and returns the InputRequiredResult.
func requestConfirmation(t *testing.T, h *harness) map[string]any {
	t.Helper()
	res := h.call(t, "tools/call", map[string]any{"name": "apply_authoring_changes", "arguments": arguments(t, authoringArguments)}, capsElicitation).result(t)
	if res["resultType"] != "input_required" {
		t.Fatalf("resultType = %v, want input_required", res["resultType"])
	}
	return res
}

// retry sends the MRTR retry of apply_authoring_changes.
func retry(t *testing.T, h *harness, tool, args, state string, responses map[string]any) reply {
	t.Helper()
	return h.call(t, "tools/call", map[string]any{
		"name":           tool,
		"arguments":      arguments(t, args),
		"requestState":   state,
		"inputResponses": responses,
	}, capsElicitation)
}

func confirmAnswer(decision string) map[string]any {
	return map[string]any{"confirm-1": map[string]any{"action": "accept", "content": map[string]any{"decision": decision}}}
}

func TestCallToolMRTRRoundTrip(t *testing.T) {
	h := newHarness(t)
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))

	res := requestConfirmation(t, h)
	state, _ := res["requestState"].(string)
	if state == "" {
		t.Fatal("InputRequiredResult has no requestState")
	}
	requests := res["inputRequests"].(map[string]any)
	if len(requests) != 1 || requests["confirm-1"] == nil {
		t.Fatalf("inputRequests = %v, want exactly confirm-1", requests)
	}
	form := requests["confirm-1"].(map[string]any)
	if form["method"] != "elicitation/create" || dig(t, form, "params", "mode") != "form" {
		t.Errorf("input request = %v, want an elicitation/create form", form)
	}
	message, _ := dig(t, form, "params", "message").(string)
	if !strings.HasPrefix(message, "Claude просит подтвердить:") || !strings.Contains(message, "Гермодверь: Заперта → Открыта") {
		t.Errorf("message = %q, want the confirmation description", message)
	}
	var wantSchema any
	_ = json.Unmarshal(confirmationSchema, &wantSchema)
	if diff := cmp.Diff(wantSchema, dig(t, form, "params", "requestedSchema")); diff != "" {
		t.Errorf("requestedSchema (-want +got):\n%s", diff)
	}
	if applies.Load() != 0 {
		t.Fatalf("applied before the answer")
	}

	// The retry may format the same arguments differently.
	reordered := `{"changes":[],"label":"Открыть шлюз","basedOnAuthoringRevision":5}`
	done := retry(t, h, "apply_authoring_changes", reordered, state, confirmAnswer("confirm")).result(t)
	structured, _ := toolResult(t, done)
	if done["isError"] != false || dig(t, structured, "outcome", "applied") != true ||
		dig(t, structured, "outcome", "confirmation") != "CONFIRMATION_OUTCOME_CONFIRMED" {
		t.Errorf("retry result = %v, want applied and CONFIRMED", done)
	}

	// A repeated answer gets the stored outcome and applies nothing again.
	again := retry(t, h, "apply_authoring_changes", authoringArguments, state, confirmAnswer("confirm")).result(t)
	if structured, _ := toolResult(t, again); dig(t, structured, "outcome", "confirmation") != "CONFIRMATION_OUTCOME_CONFIRMED" {
		t.Errorf("repeated retry = %v, want the stored outcome", again)
	}
	if applies.Load() != 1 {
		t.Errorf("applies = %d, want 1", applies.Load())
	}
}

func TestCallToolMRTRDecline(t *testing.T) {
	for name, responses := range map[string]map[string]any{
		"accept with decline": confirmAnswer("decline"),
		"decline":             {"confirm-1": map[string]any{"action": "decline"}},
		"cancel":              {"confirm-1": map[string]any{"action": "cancel"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			var applies atomic.Int32
			h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))
			state := requestConfirmation(t, h)["requestState"].(string)

			res := retry(t, h, "apply_authoring_changes", authoringArguments, state, responses).result(t)
			structured, _ := toolResult(t, res)
			if res["isError"] != false || dig(t, structured, "outcome", "applied") == true ||
				dig(t, structured, "outcome", "confirmation") != "CONFIRMATION_OUTCOME_DECLINED" {
				t.Errorf("result = %v, want DECLINED, not applied, not an error", res)
			}
			if applies.Load() != 0 {
				t.Errorf("applies = %d, want 0", applies.Load())
			}
		})
	}
}

// T232, US4/AC3: a dialog-only client whose GM answers after the
// confirmation expired is told it expired, not that its state is invalid.
func TestCallToolMRTRLateAnswerGetsTheExpiredOutcome(t *testing.T) {
	h := newHarness(t)
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))
	state := requestConfirmation(t, h)["requestState"].(string)
	h.clock.Advance(11 * time.Minute)

	late := retry(t, h, "apply_authoring_changes", authoringArguments, state, confirmAnswer("confirm")).result(t)

	if structured, _ := toolResult(t, late); dig(t, structured, "outcome", "confirmation") != "CONFIRMATION_OUTCOME_EXPIRED" {
		t.Fatalf("late answer: %v, want an EXPIRED outcome", structured)
	}
	if applies.Load() != 0 {
		t.Errorf("applies = %d, want 0", applies.Load())
	}
}

func TestCallToolMRTRRefusesInvalidState(t *testing.T) {
	h := newHarness(t)
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))
	h.register(t, "get_status", statusTool)
	state := requestConfirmation(t, h)["requestState"].(string)
	tampered := []byte(state)
	if middle := len(tampered) / 2; tampered[middle] == 'A' {
		tampered[middle] = 'B'
	} else {
		tampered[middle] = 'A'
	}
	otherArguments := strings.Replace(authoringArguments, "Открыть шлюз", "Закрыть шлюз", 1)

	tests := []struct {
		name, tool, args, state string
		advance                 time.Duration
	}{
		{name: "tampered", tool: "apply_authoring_changes", args: authoringArguments, state: string(tampered)},
		{name: "garbage", tool: "apply_authoring_changes", args: authoringArguments, state: "not-a-request-state"},
		{name: "other tool", tool: "get_status", args: `{}`, state: state},
		{name: "other arguments", tool: "apply_authoring_changes", args: otherArguments, state: state},
		{name: "undecodable arguments", tool: "apply_authoring_changes", args: `{"bogus":true}`, state: state},
		// Last, because it moves the clock past the confirmation's
		// retention, which requestState lasts for (T232).
		{name: "expired", tool: "apply_authoring_changes", args: authoringArguments, state: state, advance: 70 * time.Minute},
	}
	var messages []string
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h.clock.Advance(tt.advance)
			errObj := retry(t, h, tt.tool, tt.args, tt.state, confirmAnswer("confirm")).rpcError(t, http.StatusOK, codeInvalidParams)
			messages = append(messages, errObj["message"].(string))
		})
	}
	for _, message := range messages {
		if message != messages[0] {
			t.Errorf("refusal messages differ: %q", messages)
			break
		}
	}
	// A dialog-only client retrying after a restart, disable, or key
	// replacement is told to read the state again (Edge Cases, T131).
	if len(messages) > 0 && (!strings.Contains(messages[0], "get_situation") || !strings.Contains(messages[0], "get_status")) {
		t.Errorf("refusal message %q does not tell Claude to read the state again", messages[0])
	}
	if applies.Load() != 0 {
		t.Errorf("applies = %d, want 0", applies.Load())
	}
}

// TestCallToolMRTRRefusedRetriesAreLogged covers T125 (SC-008, FR-056):
// every refused confirmation retry leaves correlated agent.request and
// agent.outcome records with a safe failure category, and no record carries
// the requestState.
func TestCallToolMRTRRefusedRetriesAreLogged(t *testing.T) {
	const tool = "apply_authoring_changes"
	h := newHarness(t)
	var applies atomic.Int32
	h.register(t, tool, confirmingAuthoring(&applies))
	state := requestConfirmation(t, h)["requestState"].(string)
	tampered := []byte(state)
	if middle := len(tampered) / 2; tampered[middle] == 'A' {
		tampered[middle] = 'B'
	} else {
		tampered[middle] = 'A'
	}
	digest, err := agent.ArgumentsDigest(tool, json.RawMessage(authoringArguments))
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := h.handler.signer.sign("c_unknown", tool, digest, h.clock.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, args, state, failure string
		responses                  map[string]any
		advance                    time.Duration
	}{
		{name: "tampered", args: authoringArguments, state: string(tampered), failure: "request_state_invalid"},
		{name: "other arguments", args: strings.Replace(authoringArguments, "Открыть шлюз", "Закрыть шлюз", 1), state: state, failure: "request_state_mismatched"},
		{name: "unknown confirmation", args: authoringArguments, state: unknown, failure: "unknown_confirmation"},
		{name: "no answer", args: authoringArguments, state: state, failure: "invalid_answer", responses: map[string]any{}},
		// Last, because it moves the clock past the confirmation's
		// retention, which requestState lasts for (T232).
		{name: "expired", args: authoringArguments, state: state, failure: "request_state_expired", advance: 70 * time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h.clock.Advance(tt.advance)
			requests, outcomes := len(h.sink.events("agent.request")), len(h.sink.events("agent.outcome"))
			responses := tt.responses
			if responses == nil {
				responses = confirmAnswer("confirm")
			}

			retry(t, h, tool, tt.args, tt.state, responses).rpcError(t, http.StatusOK, codeInvalidParams)

			newRequests, newOutcomes := h.sink.events("agent.request")[requests:], h.sink.events("agent.outcome")[outcomes:]
			if len(newRequests) != 1 || len(newOutcomes) != 1 {
				t.Fatalf("records = %v and %v, want one agent.request and one agent.outcome", newRequests, newOutcomes)
			}
			checkRefusedRetryRecords(t, newRequests[0].fields, newOutcomes[0].fields, tool, tt.failure, tt.state, state)
		})
	}
	if applies.Load() != 0 {
		t.Errorf("applies = %d, want 0", applies.Load())
	}
}

// checkRefusedRetryRecords checks the agent.request and agent.outcome records
// of a refused confirmation retry of tool: they share one correlation ID, the
// request names its source, tool, and revisions, the outcome is not_applied
// with failure, and neither carries the requestState the retry sent or the
// one the server issued.
func checkRefusedRetryRecords(t *testing.T, request, outcome map[string]any, tool, failure, sentState, issuedState string) {
	t.Helper()
	if request["correlation_id"] == "" || request["correlation_id"] != outcome["correlation_id"] {
		t.Errorf("correlation IDs %v and %v, want one shared ID", request["correlation_id"], outcome["correlation_id"])
	}
	if request["source"] != "claude" || request["tool"] != tool || request["revisions_before"] == nil {
		t.Errorf("agent.request = %v, want the source, the tool, and the revisions before", request)
	}
	if outcome["outcome"] != "not_applied" || outcome["failure"] != failure || outcome["revisions_after"] == nil {
		t.Errorf("agent.outcome = %v, want not_applied with failure %q", outcome, failure)
	}
	for _, record := range []map[string]any{request, outcome} {
		if text := fmt.Sprint(record); strings.Contains(text, sentState) || strings.Contains(text, issuedState) {
			t.Errorf("record %s carries the requestState", text)
		}
	}
}

// T201 (constitution Local Agent Access, Observability; FR-056; SC-008): a
// call of a state-changing tool that the endpoint refuses before dispatch
// still writes one correlated agent.request and agent.outcome.
func TestCallsRefusedBeforeDispatchAreLogged(t *testing.T) {
	const tool = "apply_authoring_changes"
	call := func(h *harness, t *testing.T, arguments any) *http.Request {
		return h.request(t, "tools/call", map[string]any{"name": tool, "arguments": arguments}, capsNone)
	}
	header := func(key, value string) func(*harness, *testing.T) *http.Request {
		return func(h *harness, t *testing.T) *http.Request {
			req := call(h, t, json.RawMessage(authoringArguments))
			req.Header.Set(key, value)
			return req
		}
	}
	raw := func(body string) func(*harness, *testing.T) *http.Request {
		return func(h *harness, t *testing.T) *http.Request { return h.rawRequest(t, body) }
	}
	tests := []struct {
		name    string
		config  func(*Config)
		request func(*harness, *testing.T) *http.Request
		status  int
		failure string
	}{
		{
			name:   "body too large",
			config: func(c *Config) { c.MaxBodyBytes = 1 << 10 },
			request: func(h *harness, t *testing.T) *http.Request {
				return call(h, t, map[string]any{"label": strings.Repeat("ш", 1<<10)})
			},
			status: http.StatusRequestEntityTooLarge, failure: "request_too_large",
		},
		{name: "media type", request: header("Content-Type", "text/plain"), status: http.StatusUnsupportedMediaType, failure: "invalid_request"},
		{name: "accept", request: header("Accept", "application/json"), status: http.StatusNotAcceptable, failure: "invalid_request"},
		{name: "protocol version", request: header(headerProtocolVersion, "2025-06-18"), status: http.StatusBadRequest, failure: "invalid_request"},
		{name: "routing header", request: header(headerName, "get_status"), status: http.StatusBadRequest, failure: "invalid_request"},
		{
			name:    "json-rpc version",
			request: raw(`{"jsonrpc":"1.0","id":1,"method":"tools/call","params":{"name":"` + tool + `"}}`),
			status:  http.StatusBadRequest, failure: "invalid_request",
		},
		{
			name:    "_meta",
			request: raw(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `"}}`),
			status:  http.StatusBadRequest, failure: "invalid_params",
		},
		{
			name:    "arguments",
			request: func(h *harness, t *testing.T) *http.Request { return call(h, t, []int{1}) },
			status:  http.StatusOK, failure: "invalid_params",
		},
		{
			name: "params",
			request: func(h *harness, t *testing.T) *http.Request {
				return h.request(t, "tools/call", map[string]any{"name": tool, "inputResponses": "yes"}, capsNone)
			},
			status: http.StatusOK, failure: "invalid_params",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var configure []func(*Config)
			if tt.config != nil {
				configure = append(configure, tt.config)
			}
			h := newHarness(t, configure...)

			if got := h.do(t, tt.request(h, t)); got.status != tt.status {
				t.Fatalf("status = %d %s, want %d", got.status, got.body, tt.status)
			}

			assertRefusedCallRecords(t, h, tool, tt.failure)
		})
	}
}

// T201 and the second code review: a call refused while the endpoint serves
// its limit is a busy refusal, counted per tool and minute as agent.busy; a
// refused read is aggregated, so it writes no records.
func TestCallsRefusedWhileBusyAreCountedAndReadsAreNot(t *testing.T) {
	h := newHarness(t, func(cfg *Config) { cfg.MaxInFlight = 1 })
	entered := make(chan struct{})
	release := make(chan struct{})
	h.register(t, "get_status", func(context.Context, *agent.Call) (agent.Reply, error) {
		close(entered)
		<-release
		return statusTool(context.Background(), nil)
	})
	// Registered after the harness, so it runs before the server stops and
	// a failed check cannot leave the blocked call holding it open.
	t.Cleanup(func() { close(release) })
	go func() {
		resp, err := h.client.Do(h.request(t, "tools/call", map[string]any{"name": "get_status"}, capsNone))
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	waitFor(t, entered, "the blocking tool")

	h.call(t, "tools/call", map[string]any{"name": "get_status"}, capsNone).rpcError(t, http.StatusServiceUnavailable, codeInvalidRequest)
	if got := h.sink.events("agent.request"); len(got) != 0 {
		t.Errorf("a refused read wrote %v, want no agent.request", got)
	}
	h.call(t, "tools/call", map[string]any{"name": "apply_authoring_changes"}, capsNone).
		rpcError(t, http.StatusServiceUnavailable, codeInvalidRequest)
	if got := h.sink.events("agent.request"); len(got) != 0 {
		t.Errorf("a busy refusal wrote %v, want it counted instead", got)
	}
	h.clock.Advance(time.Minute)
	busy := h.sink.events("agent.busy")
	if len(busy) != 1 || busy[0].fields["tool"] != "apply_authoring_changes" || busy[0].fields["count"] != 1 {
		t.Errorf("agent.busy = %v, want one record counting the refused apply_authoring_changes", busy)
	}
}

// assertRefusedCallRecords checks that h logged exactly one agent.request
// and one agent.outcome for a refused call of tool, sharing a correlation ID,
// with failure.
func assertRefusedCallRecords(t *testing.T, h *harness, tool, failure string) {
	t.Helper()
	requests, outcomes := h.sink.events("agent.request"), h.sink.events("agent.outcome")
	if len(requests) != 1 || len(outcomes) != 1 {
		t.Fatalf("records = %v and %v, want one agent.request and one agent.outcome", requests, outcomes)
	}
	request, outcome := requests[0].fields, outcomes[0].fields
	if request["correlation_id"] == "" || request["correlation_id"] != outcome["correlation_id"] {
		t.Errorf("correlation IDs %v and %v, want one shared ID", request["correlation_id"], outcome["correlation_id"])
	}
	if request["source"] != "claude" || request["tool"] != tool || request["revisions_before"] == nil {
		t.Errorf("agent.request = %v, want the source, the tool %q, and the revisions before", request, tool)
	}
	if outcome["outcome"] != "not_applied" || outcome["failure"] != failure || outcome["revisions_after"] == nil {
		t.Errorf("agent.outcome = %v, want not_applied with failure %q", outcome, failure)
	}
}

// TestCallToolMRTRNeedsTheAnswer covers contracts/mcp-endpoint.md § Logging:
// a retry without exactly one usable answer is refused with the same -32602
// answer as every other refused retry; only its log category differs.
func TestCallToolMRTRNeedsTheAnswer(t *testing.T) {
	h := newHarness(t)
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))
	state := requestConfirmation(t, h)["requestState"].(string)

	for name, responses := range map[string]map[string]any{
		"no responses":     nil,
		"another key":      {"name": map[string]any{"action": "accept"}},
		"unknown action":   {"confirm-1": map[string]any{"action": "maybe"}},
		"not an object":    {"confirm-1": "confirm"},
		"two confirm keys": {"confirm-1": map[string]any{"action": "accept"}, "confirm-2": map[string]any{"action": "accept"}},
	} {
		t.Run(name, func(t *testing.T) {
			errObj := retry(t, h, "apply_authoring_changes", authoringArguments, state, responses).rpcError(t, http.StatusOK, codeInvalidParams)
			if got := errObj["message"]; got != errInvalidState.Message {
				t.Errorf("refusal message = %q, want the single requestState answer %q", got, errInvalidState.Message)
			}
		})
	}
	if applies.Load() != 0 {
		t.Errorf("applies = %d, want 0", applies.Load())
	}
}
