package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"

	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

type serviceHarness struct {
	svc      *Service
	clock    *fakeClock
	overseer *fakeOverseer
	sink     *recordingSink
}

func newServiceHarness(t *testing.T, configure ...func(*Options)) *serviceHarness {
	t.Helper()
	h := &serviceHarness{
		clock:    newFakeClock(),
		overseer: &fakeOverseer{snapshot: liveSnapshot()},
		sink:     &recordingSink{},
	}
	opts := Options{Overseer: h.overseer, Clock: h.clock, Random: &fakeRandom{}, Log: h.sink}
	for _, apply := range configure {
		apply(&opts)
	}
	h.svc = NewService(opts)
	t.Cleanup(h.svc.Operations().ClearAll)
	return h
}

func (h *serviceHarness) register(t *testing.T, name string, handler Handler) {
	t.Helper()
	require.NoError(t, h.svc.Register(name, handler))
}

func (h *serviceHarness) call(t *testing.T, tool, arguments string, capabilities Capabilities) CallResult {
	t.Helper()
	result, err := h.svc.CallTool(t.Context(), ToolCall{
		Tool: tool, Arguments: json.RawMessage(arguments), Capabilities: capabilities,
	})
	require.NoError(t, err)
	return result
}

func (h *serviceHarness) complete(t *testing.T, tool, arguments string) Complete {
	t.Helper()
	result := h.call(t, tool, arguments, Capabilities{})
	require.NotNil(t, result.Complete)
	require.Nil(t, result.Task)
	require.Nil(t, result.InputRequired)
	return *result.Complete
}

func outcomeOf(t *testing.T, result proto.Message) *agentv1.ActionOutcome {
	t.Helper()
	m := result.ProtoReflect()
	fd := messageField(m, "outcome", actionOutcomeName)
	require.NotNil(t, fd, "%s has no outcome", m.Descriptor().FullName())
	return m.Get(fd).Message().Interface().(*agentv1.ActionOutcome)
}

func refuse(code agentv1.AgentErrorCode) Handler {
	return func(context.Context, *Call) (Reply, error) {
		return Reply{}, Errorf(code, "отказ %s", code)
	}
}

func statusHandler(context.Context, *Call) (Reply, error) {
	return Immediate(&agentv1.StatusResult{ApplicationVersion: "v2.0.0"}), nil
}

func TestServiceListTools(t *testing.T) {
	h := newServiceHarness(t)
	assert.Empty(t, h.svc.ListTools(), "no handlers, no tools")

	h.register(t, "change_character", statusHandler)
	h.register(t, "check_session", statusHandler)
	h.register(t, "get_status", statusHandler)

	var names []string
	for _, tool := range h.svc.ListTools() {
		names = append(names, tool.Name)
	}
	assert.Equal(t, []string{"get_status", "check_session", "change_character"}, names)

	assert.ErrorIs(t, h.svc.Register("delete_everything", statusHandler), ErrUnknownTool)
	assert.Error(t, h.svc.Register("get_status", statusHandler), "a tool has one handler")
	assert.Error(t, h.svc.Register("get_facility", nil))
}

func TestServiceUnknownTool(t *testing.T) {
	h := newServiceHarness(t)
	for _, name := range []string{"get_status", "delete_everything"} {
		_, err := h.svc.CallTool(t.Context(), ToolCall{Tool: name})
		assert.ErrorIs(t, err, ErrUnknownTool, name)
	}
}

func TestServiceDecodesArgumentsStrictly(t *testing.T) {
	invalid := agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT
	tests := map[string]struct {
		arguments string
		wantCode  agentv1.AgentErrorCode
		wantID    string
		contains  string
	}{
		"camel-case field": {arguments: `{"terminalId":"t-gate"}`, wantID: "t-gate"},
		"proto field name": {arguments: `{"terminal_id":"t-gate"}`, wantID: "t-gate"},
		"no arguments":     {arguments: ``},
		"null arguments":   {arguments: `null`},
		"unknown field":    {arguments: `{"terminalId":"t-gate","force":true}`, wantCode: invalid, contains: "force"},
		"wrong type":       {arguments: `{"terminalId":7}`, wantCode: invalid},
		"malformed JSON":   {arguments: `{"terminalId":`, wantCode: invalid},
		"not an object":    {arguments: `["t-gate"]`, wantCode: invalid},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newServiceHarness(t)
			var got *agentv1.GetTerminalRequest
			h.register(t, "get_terminal", func(_ context.Context, call *Call) (Reply, error) {
				got = call.Request.(*agentv1.GetTerminalRequest)
				return Immediate(&agentv1.TerminalDetail{}), nil
			})

			complete := h.complete(t, "get_terminal", tt.arguments)

			if tt.wantCode == agentv1.AgentErrorCode_AGENT_ERROR_CODE_UNSPECIFIED {
				assert.False(t, complete.IsError())
				require.NotNil(t, got)
				assert.Equal(t, tt.wantID, got.GetTerminalId())
				return
			}
			assert.Nil(t, got, "the handler never runs")
			assert.True(t, complete.IsError())
			assert.Equal(t, tt.wantCode, complete.Error.GetCode())
			assert.Contains(t, complete.Error.GetMessage(), tt.contains)
			assert.Nil(t, complete.Result, "TerminalDetail has no field for the error")
		})
	}
}

func TestServiceSizeLimits(t *testing.T) {
	changes := func(n int) string {
		items := make([]string, n)
		for i := range items {
			items[i] = `{"deleteTerminal":{"terminalId":"t"}}`
		}
		return strings.Join(items, ",")
	}
	notes := func(bytes int) string {
		return fmt.Sprintf(`[{"title":"А","markdown":%q},{"markdown":%q}]`, strings.Repeat("x", bytes/2), strings.Repeat("y", bytes-bytes/2-len("А")))
	}
	tests := map[string]struct {
		tool      string
		arguments string
		limit     string
	}{
		"500 changes":         {tool: "apply_authoring_changes", arguments: `{"changes":[` + changes(500) + `]}`},
		"501 changes":         {tool: "apply_authoring_changes", arguments: `{"changes":[` + changes(501) + `]}`, limit: "changes"},
		"80-rune label":       {tool: "apply_authoring_changes", arguments: `{"label":"` + strings.Repeat("ж", 80) + `"}`},
		"81-rune label":       {tool: "apply_authoring_changes", arguments: `{"label":"` + strings.Repeat("ж", 81) + `"}`, limit: "label"},
		"16 KiB header":       {tool: "write_handout_pack", arguments: `{"runCardHeader":"` + strings.Repeat("h", 16<<10) + `"}`},
		"oversized header":    {tool: "write_handout_pack", arguments: `{"runCardHeader":"` + strings.Repeat("h", 16<<10+1) + `"}`, limit: "runCardHeader"},
		"64 KiB notes":        {tool: "write_handout_pack", arguments: `{"runCardNotes":` + notes(64<<10) + `}`},
		"oversized notes":     {tool: "write_handout_pack", arguments: `{"runCardNotes":` + notes(64<<10+1) + `}`, limit: "runCardNotes"},
		"page of 200":         {tool: "list_player_actions", arguments: `{"pageSize":200}`},
		"page of 201":         {tool: "list_player_actions", arguments: `{"pageSize":201}`, limit: "pageSize"},
		"one-hour wait":       {tool: "wait_for_game_event", arguments: `{"timeoutSeconds":3600}`},
		"longer wait":         {tool: "wait_for_game_event", arguments: `{"timeoutSeconds":3601}`, limit: "timeoutSeconds"},
		"oversized arguments": {tool: "get_terminal", arguments: `{"terminalId":"` + strings.Repeat("t", 4<<20) + `"}`, limit: "requestBody"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newServiceHarness(t)
			called := false
			h.register(t, tt.tool, func(_ context.Context, call *Call) (Reply, error) {
				called = true
				return Immediate(nil), nil
			})

			complete := h.complete(t, tt.tool, tt.arguments)

			if tt.limit == "" {
				assert.True(t, called)
				assert.False(t, complete.IsError())
				return
			}
			assert.False(t, called, "a step over a limit is refused whole")
			assert.True(t, complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED, complete.Error.GetCode())
			assert.Equal(t, tt.limit, complete.Error.GetLimit())
		})
	}
}

func TestServiceErrorCodesSetIsError(t *testing.T) {
	codes := []agentv1.AgentErrorCode{
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_PATH_NOT_ALLOWED,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_RELATIVE_LINK,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_OPERATION_LIMIT,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_PERSISTENCE_FAILED,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_CONFIRMATION_UNSUPPORTED,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_PLAYER_CONFIG,
		agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL,
	}
	for _, code := range codes {
		t.Run(code.String(), func(t *testing.T) {
			h := newServiceHarness(t)
			h.register(t, "perform_live_action", refuse(code))
			h.register(t, "preview_terminal", refuse(code))
			h.register(t, "get_terminal", refuse(code))

			live := h.complete(t, "perform_live_action", `{}`)
			assert.True(t, live.IsError())
			assert.Equal(t, code, live.Error.GetCode())
			outcome := outcomeOf(t, live.Result)
			assert.False(t, outcome.GetApplied())
			assert.Equal(t, code, outcome.GetError().GetCode())
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, outcome.GetConfirmation())

			preview := h.complete(t, "preview_terminal", `{}`)
			assert.True(t, preview.IsError())
			assert.Equal(t, code, preview.Result.(*agentv1.PreviewTerminalResult).GetError().GetCode())

			read := h.complete(t, "get_terminal", `{}`)
			assert.True(t, read.IsError())
			assert.Nil(t, read.Result)
			assert.Equal(t, code, read.Error.GetCode())
		})
	}
}

func TestServiceRefusesAResultOfTheWrongType(t *testing.T) {
	h := newServiceHarness(t)
	h.register(t, "change_character", statusHandler)

	complete := h.complete(t, "change_character", `{}`)

	assert.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, complete.Error.GetCode())
	assert.IsType(t, &agentv1.ChangeCharacterResult{}, complete.Result)
	assert.False(t, outcomeOf(t, complete.Result).GetApplied())
}

func TestServiceInternalErrorsHideTheirText(t *testing.T) {
	h := newServiceHarness(t)
	h.register(t, "open_session", func(context.Context, *Call) (Reply, error) {
		return Reply{}, errors.New("open /Users/gm/Убежище.json: permission denied")
	})

	complete := h.complete(t, "open_session", `{"path":"/Users/gm/Убежище.json"}`)

	assert.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, complete.Error.GetCode())
	assert.NotContains(t, complete.Error.GetMessage(), "/Users/gm")
	for _, record := range h.sink.all() {
		assert.NotContains(t, fmt.Sprint(record.fields), "/Users/gm")
	}
}

func TestServiceImmediateOutcome(t *testing.T) {
	h := newServiceHarness(t)
	h.register(t, "change_character", func(_ context.Context, call *Call) (Reply, error) {
		return Immediate(&agentv1.ChangeCharacterResult{
			CharacterId: "c-3",
			Outcome:     &agentv1.ActionOutcome{Effects: []string{"Персонаж «Сэм» добавлен"}},
		}), nil
	})

	complete := h.complete(t, "change_character", `{"add":{"displayName":"Сэм","intelligence":5}}`)

	assert.False(t, complete.IsError())
	outcome := outcomeOf(t, complete.Result)
	assert.True(t, outcome.GetApplied())
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, outcome.GetConfirmation())
	assert.Equal(t, []string{"Персонаж «Сэм» добавлен"}, outcome.GetEffects())
	assert.Regexp(t, `^a_[a-z2-7]{26}$`, outcome.GetCorrelationId())
	assert.Empty(t, cmp.Diff(liveSnapshot().Revisions(), complete.Result.(*agentv1.ChangeCharacterResult).GetRevisions(),
		protocmp.Transform()), "unset revisions come from a fresh snapshot")
}

func TestServiceRejectionInResult(t *testing.T) {
	h := newServiceHarness(t)
	issue := &agentv1.ValidationIssue{Code: "name-required", Message: "Имя терминала пустое.", TerminalId: "t-gate"}
	h.register(t, "apply_authoring_changes", func(context.Context, *Call) (Reply, error) {
		return Immediate(&agentv1.AuthoringChangeResult{
			Outcome:    &agentv1.ActionOutcome{Error: &agentv1.AgentError{Code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, Issues: []*agentv1.ValidationIssue{issue}}},
			Validation: []*agentv1.ValidationIssue{issue},
			Revisions:  &agentv1.Revisions{AuthoringRevision: 5},
		}), nil
	})

	complete := h.complete(t, "apply_authoring_changes", `{"basedOnAuthoringRevision":"5"}`)

	assert.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
	result := complete.Result.(*agentv1.AuthoringChangeResult)
	assert.False(t, result.GetOutcome().GetApplied())
	assert.Len(t, result.GetValidation(), 1)
	assert.Empty(t, cmp.Diff(&agentv1.Revisions{AuthoringRevision: 5}, result.GetRevisions(), protocmp.Transform()),
		"handler revisions are kept")
}

func TestServiceCorrelationIDs(t *testing.T) {
	h := newServiceHarness(t)
	var seen []string
	h.register(t, "replace_terminal_groups", func(_ context.Context, call *Call) (Reply, error) {
		seen = append(seen, call.CorrelationID)
		return Immediate(nil), nil
	})

	first := h.complete(t, "replace_terminal_groups", `{}`)
	second := h.complete(t, "replace_terminal_groups", `{}`)

	require.Len(t, seen, 2)
	assert.NotEqual(t, seen[0], seen[1])
	assert.Equal(t, seen[0], outcomeOf(t, first.Result).GetCorrelationId())
	assert.Equal(t, seen[1], outcomeOf(t, second.Result).GetCorrelationId())
}

func TestServiceRequestAndOutcomeRecords(t *testing.T) {
	h := newServiceHarness(t)
	h.register(t, "perform_live_action", func(_ context.Context, call *Call) (Reply, error) {
		call.Action = "set_fault_active"
		call.TargetIDs = []string{"cond-flood"}
		h.overseer.set(facilityChange(h.overseer.Snapshot()))
		return Immediate(nil), nil
	})
	h.register(t, "change_character", refuse(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE))

	applied := h.complete(t, "perform_live_action", `{"setFaultActive":{"conditionId":"cond-flood","active":true}}`)
	refused := h.complete(t, "change_character", `{}`)

	requests := h.sink.events(recordRequest)
	outcomes := h.sink.events(recordOutcome)
	require.Len(t, requests, 2)
	require.Len(t, outcomes, 2)

	assert.Equal(t, map[string]any{
		"source":         "claude",
		"correlation_id": outcomeOf(t, applied.Result).GetCorrelationId(),
		"tool":           "perform_live_action",
		"action":         "set_fault_active",
		"target_ids":     []string{"cond-flood"},
		"revisions_before": map[string]any{
			"session": uint64(12), "authoring": uint64(5), "facility": uint64(7), "coordination": uint64(40), "broadcast_id": "b-1",
		},
	}, requests[0].fields)
	assert.Equal(t, map[string]any{
		"source":         "claude",
		"correlation_id": outcomeOf(t, applied.Result).GetCorrelationId(),
		"outcome":        "applied",
		"revisions_after": map[string]any{
			"session": uint64(13), "authoring": uint64(5), "facility": uint64(8), "coordination": uint64(40), "broadcast_id": "b-1",
		},
	}, outcomes[0].fields)

	assert.Equal(t, outcomeOf(t, refused.Result).GetCorrelationId(), requests[1].fields["correlation_id"])
	assert.Equal(t, outcomeOf(t, refused.Result).GetCorrelationId(), outcomes[1].fields["correlation_id"])
	assert.Equal(t, "not_applied", outcomes[1].fields["outcome"])
	assert.Equal(t, "stale", outcomes[1].fields["failure"])

	assert.Empty(t, h.sink.events(recordReads))
}

// TestServicePanickingCallEndsInternalWithBothRecords covers FR-056 and
// SC-008: a handler, or a long operation run on the request, that panics
// ends the call as INTERNAL with its agent.request and agent.outcome
// records, and the panic's text reaches neither Claude nor the log.
func TestServicePanickingCallEndsInternalWithBothRecords(t *testing.T) {
	const secret = "panic text: Убежище 76"
	tests := map[string]Handler{
		"handler": func(_ context.Context, call *Call) (Reply, error) {
			call.Action = "set_fault_active"
			call.TargetIDs = []string{"cond-flood"}
			panic(secret)
		},
		"synchronous long operation": func(_ context.Context, call *Call) (Reply, error) {
			call.Action = "set_fault_active"
			call.TargetIDs = []string{"cond-flood"}
			return LongRunning(LongOperation{
				Kind: OperationSessionCheck,
				Run: func(context.Context, <-chan struct{}) (proto.Message, error) {
					panic(secret)
				},
			}), nil
		},
	}
	for name, handler := range tests {
		t.Run(name, func(t *testing.T) {
			h := newServiceHarness(t)
			h.register(t, "perform_live_action", handler)

			complete := h.complete(t, "perform_live_action", `{"setFaultActive":{"conditionId":"cond-flood","active":true}}`)

			require.True(t, complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, complete.Error.GetCode())
			assert.NotContains(t, complete.Error.GetMessage(), "panic text", "the panic's text never reaches Claude")
			outcome := outcomeOf(t, complete.Result)
			assert.False(t, outcome.GetApplied())
			requests := h.sink.events(recordRequest)
			outcomes := h.sink.events(recordOutcome)
			require.Len(t, requests, 1)
			require.Len(t, outcomes, 1)
			assert.Equal(t, outcome.GetCorrelationId(), requests[0].fields["correlation_id"])
			assert.Equal(t, "set_fault_active", requests[0].fields["action"])
			assert.Equal(t, outcome.GetCorrelationId(), outcomes[0].fields["correlation_id"])
			assert.Equal(t, "not_applied", outcomes[0].fields["outcome"])
			assert.Equal(t, "internal", outcomes[0].fields["failure"])
			for _, record := range h.sink.all() {
				assert.NotContains(t, fmt.Sprint(record.fields), "panic text", record.event)
			}
		})
	}
}

func TestServiceAggregatesReads(t *testing.T) {
	h := newServiceHarness(t)
	h.register(t, "get_status", statusHandler)
	h.register(t, "get_terminal", refuse(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND))

	h.clock.Advance(10 * time.Second) // 21:32:10
	for range 3 {
		h.complete(t, "get_status", `{}`)
	}
	h.complete(t, "get_terminal", `{"terminalId":"t-missing"}`)
	assert.Empty(t, h.sink.all(), "reads are never logged one by one")

	h.clock.Advance(50 * time.Second) // 21:33:00 closes the 21:32 window.
	h.complete(t, "get_status", `{}`)
	h.clock.Advance(90 * time.Second)

	var got []map[string]any
	for _, record := range h.sink.events(recordReads) {
		got = append(got, record.fields)
	}
	assert.Equal(t, []map[string]any{
		{"source": "claude", "tool": "get_status", "count": 3, "minute": "2026-11-30T21:32:00Z"},
		{"source": "claude", "tool": "get_terminal", "count": 1, "minute": "2026-11-30T21:32:00Z"},
		{"source": "claude", "tool": "get_status", "count": 1, "minute": "2026-11-30T21:33:00Z"},
	}, got)
	assert.Len(t, h.sink.all(), 3)
}

// TestServiceCountsBusyRefusals covers the second code review of the
// in-flight refusal (FR-056, plan.md § Complexity Tracking): when the
// endpoint is saturated, busy refusals of a state-changing tool are counted
// per tool and minute as agent.busy instead of logged one by one, and those
// of a read leave nothing.
func TestServiceCountsBusyRefusals(t *testing.T) {
	h := newServiceHarness(t)

	h.clock.Advance(10 * time.Second) // 21:32:10
	for range 3 {
		h.svc.RefuseCall(t.Context(), "perform_live_action", CallBusy)
	}
	h.svc.RefuseCall(t.Context(), "get_status", CallBusy)
	assert.Empty(t, h.sink.all(), "busy refusals are not logged one by one")
	h.clock.Advance(time.Minute)

	var got []map[string]any
	for _, record := range h.sink.events(recordBusy) {
		got = append(got, record.fields)
	}
	assert.Equal(t, []map[string]any{
		{"source": "claude", "tool": "perform_live_action", "count": 3, "minute": "2026-11-30T21:32:00Z"},
	}, got)
	assert.Len(t, h.sink.all(), 1)
}

func TestServiceFailingSinkChangesNoOutcome(t *testing.T) {
	run := func(t *testing.T, sink LogSink) []Complete {
		h := newServiceHarness(t, func(opts *Options) { opts.Log = sink })
		h.register(t, "get_status", statusHandler)
		h.register(t, "change_character", func(context.Context, *Call) (Reply, error) {
			return Immediate(&agentv1.ChangeCharacterResult{CharacterId: "c-3"}), nil
		})
		h.register(t, "replace_terminal_groups", refuse(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE))
		results := []Complete{
			h.complete(t, "get_status", `{}`),
			h.complete(t, "change_character", `{}`),
			h.complete(t, "replace_terminal_groups", `{}`),
		}
		h.clock.Advance(2 * time.Minute) // flush the reads through the sink
		return results
	}

	healthy := run(t, &recordingSink{})
	failing := run(t, panickingSink{})

	require.Len(t, failing, len(healthy))
	for i := range healthy {
		assert.Equal(t, healthy[i].IsError(), failing[i].IsError(), "result %d", i)
		assert.Empty(t, cmp.Diff(healthy[i].Result, failing[i].Result, protocmp.Transform()), "result %d", i)
	}
}

func TestServiceRecordsAreLogSafe(t *testing.T) {
	h := newServiceHarness(t)
	seeded := []string{"Нора", "Ирма", "Убежище 76", "/Users/gm/vault", "Открыть гермодверь", "Склад"}
	h.register(t, "create_session", func(_ context.Context, call *Call) (Reply, error) {
		call.Action = "create_session"
		return Immediate(&agentv1.SessionFileResult{Path: "/Users/gm/vault/Склад.json"}), nil
	})
	h.register(t, "apply_authoring_changes", refuse(agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED))
	h.register(t, "get_status", statusHandler)

	h.complete(t, "create_session", `{"path":"/Users/gm/vault/Склад.json","name":"Склад"}`)
	h.complete(t, "apply_authoring_changes", `{"label":"Открыть гермодверь"}`)
	h.complete(t, "get_status", `{}`)
	h.clock.Advance(2 * time.Minute)

	records := h.sink.all()
	require.NotEmpty(t, records)
	for _, record := range records {
		rendered := fmt.Sprint(record.fields)
		for _, value := range seeded {
			assert.NotContains(t, rendered, value, record.event)
		}
	}
}

func waitHandler(result *agentv1.GameEventResult) Handler {
	return func(_ context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.WaitForGameEventRequest)
		return LongRunning(LongOperation{
			Kind:  OperationEventWait,
			Limit: time.Duration(request.GetTimeoutSeconds()) * time.Second,
			Run: func(context.Context, <-chan struct{}) (proto.Message, error) {
				return result, nil
			},
		}), nil
	}
}

func TestServiceLongOperationWithoutTasksRunsSynchronously(t *testing.T) {
	h := newServiceHarness(t)
	want := &agentv1.GameEventResult{Matched: true, Kind: agentv1.GameEventKind_GAME_EVENT_KIND_FACILITY_CHANGED}
	h.register(t, "wait_for_game_event", waitHandler(want))

	complete := h.complete(t, "wait_for_game_event", `{"timeoutSeconds":600}`)

	assert.False(t, complete.IsError())
	assert.Empty(t, cmp.Diff(want, complete.Result, protocmp.Transform()))
}

func TestServiceLongOperationWithTasksReturnsATask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newServiceHarness(t)
		want := &agentv1.GameEventResult{Matched: true, Kind: agentv1.GameEventKind_GAME_EVENT_KIND_FACILITY_CHANGED}
		h.register(t, "wait_for_game_event", waitHandler(want))

		result := h.call(t, "wait_for_game_event", `{"timeoutSeconds":600}`, Capabilities{Tasks: true})

		require.NotNil(t, result.Task)
		assert.Nil(t, result.Complete)
		assert.Equal(t, OperationEventWait, result.Task.Kind)
		assert.Equal(t, 70*time.Minute, result.Task.TTL)
		synctest.Wait()
		task, err := h.svc.Operations().Get(result.Task.ID)
		require.NoError(t, err)
		assert.Equal(t, TaskCompleted, task.Status)
		require.NotNil(t, task.Result)
		assert.Empty(t, cmp.Diff(want, task.Result.Result, protocmp.Transform()))
	})
}

func TestServiceSynchronousWaitEndsWithTheRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newServiceHarness(t)
		h.register(t, "wait_for_game_event", func(context.Context, *Call) (Reply, error) {
			return LongRunning(LongOperation{
				Kind: OperationEventWait,
				Run: func(ctx context.Context, _ <-chan struct{}) (proto.Message, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				},
			}), nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() {
			_, err := h.svc.CallTool(ctx, ToolCall{Tool: "wait_for_game_event"})
			done <- err
		}()
		synctest.Wait()
		cancel()
		assert.ErrorIs(t, <-done, context.Canceled)
	})
}
