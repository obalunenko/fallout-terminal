package mcp

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
)

// startTask calls tool as a client with capabilities caps and returns the
// created task's ID.
func startTask(t *testing.T, h *harness, tool, args string, caps map[string]any) string {
	t.Helper()
	res := h.call(t, "tools/call", map[string]any{"name": tool, "arguments": arguments(t, args)}, caps).result(t)
	if res["resultType"] != "task" {
		t.Fatalf("tools/call %s = %v, want a task", tool, res)
	}
	return res["taskId"].(string)
}

func getTask(t *testing.T, h *harness, id string) map[string]any {
	t.Helper()
	return h.call(t, "tasks/get", map[string]any{"taskId": id}, capsTasks).result(t)
}

// waitTask polls tasks/get until the task reaches status. The operation
// finishes on its own goroutine, so the poll is bounded in real time.
func waitTask(t *testing.T, h *harness, id, status string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		task := getTask(t, h, id)
		if task["status"] == status {
			return task
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s stayed %v, want %s", id, task["status"], status)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestTasksRequireTheExtension(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.register(t, "wait_for_game_event", eventWaitTool(release))
	id := startTask(t, h, "wait_for_game_event", `{}`, capsTasks)

	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		for _, caps := range []map[string]any{capsNone, capsElicitation} {
			params := map[string]any{"taskId": id, "inputResponses": map[string]any{}}
			errObj := h.call(t, method, params, caps).rpcError(t, http.StatusBadRequest, codeMissingCapability)
			want := map[string]any{"requiredCapabilities": map[string]any{"extensions": map[string]any{extensionTasks: map[string]any{}}}}
			if diff := cmp.Diff(want, errObj["data"]); diff != "" {
				t.Errorf("%s data (-want +got):\n%s", method, diff)
			}
		}
	}
	if got := getTask(t, h, id); got["status"] != "working" {
		t.Errorf("status = %v, want the task untouched", got["status"])
	}
}

func TestTasksUnknownIDs(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.register(t, "wait_for_game_event", eventWaitTool(release))
	cleared := startTask(t, h, "wait_for_game_event", `{}`, capsTasks)
	h.service.Operations().ClearAll()

	for _, id := range []string{"t_aaaaaaaaaaaaaaaaaaaaaaaaaa", cleared} {
		for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
			params := map[string]any{"taskId": id, "inputResponses": map[string]any{}}
			errObj := h.call(t, method, params, capsTasks).rpcError(t, http.StatusOK, codeInvalidParams)
			// T124: after a restart or a stop Claude reads the state afresh
			// instead of retrying blindly.
			message, _ := errObj["message"].(string)
			for _, tool := range []string{"get_situation", "get_status"} {
				if !strings.Contains(message, tool) {
					t.Errorf("%s %s message %q does not tell Claude to read the state again with %s", method, id, message, tool)
				}
			}
		}
	}
	h.call(t, "tasks/get", map[string]any{"taskId": ""}, capsTasks).rpcError(t, http.StatusOK, codeInvalidParams)
}

// TestTasksExpiredIDs covers research R11 § Methods: a finished task past its
// retention is unknown to every tasks/* method, not only to tasks/get, so
// tasks/cancel and an answer through tasks/update get -32602 as well.
func TestTasksExpiredIDs(t *testing.T) {
	h := newHarness(t)
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))

	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		t.Run(method, func(t *testing.T) {
			res := h.call(t, "tools/call", map[string]any{
				"name": "apply_authoring_changes", "arguments": arguments(t, authoringArguments),
			}, capsBoth).result(t)
			id, _ := res["taskId"].(string)
			ttl, _ := res["ttlMs"].(float64)
			if id == "" || ttl < float64(time.Hour/time.Millisecond) {
				t.Fatalf("tools/call = %v, want a task kept at least the hour a finished task stays", res)
			}
			h.call(t, "tasks/cancel", map[string]any{"taskId": id}, capsTasks).result(t)
			// The task finished as it was created, so its ttl, longer than
			// the hour a finished task stays, ends its retention.
			h.clock.Advance(time.Duration(ttl) * time.Millisecond)

			params := map[string]any{"taskId": id, "inputResponses": confirmAnswer("confirm")}
			h.call(t, method, params, capsBoth).rpcError(t, http.StatusOK, codeInvalidParams)
		})
	}
	if applies.Load() != 0 {
		t.Errorf("applies = %d, want 0", applies.Load())
	}
}

func TestTaskDialogConfirmation(t *testing.T) {
	h := newHarness(t)
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))

	res := h.call(t, "tools/call", map[string]any{"name": "apply_authoring_changes", "arguments": arguments(t, authoringArguments)}, capsBoth).result(t)
	if res["resultType"] != "task" || res["status"] != "input_required" || res["ttlMs"] != float64(4200000) {
		t.Fatalf("tools/call = %v, want an input_required task", res)
	}
	id := res["taskId"].(string)

	task := getTask(t, h, id)
	requests, _ := task["inputRequests"].(map[string]any)
	if task["status"] != "input_required" || len(requests) != 1 || requests["confirm-1"] == nil {
		t.Fatalf("tasks/get = %v, want input_required with exactly confirm-1", task)
	}
	if dig(t, requests, "confirm-1", "method") != "elicitation/create" || dig(t, requests, "confirm-1", "params", "mode") != "form" {
		t.Errorf("input request = %v, want an elicitation/create form", requests["confirm-1"])
	}

	update := func(responses map[string]any) {
		t.Helper()
		ack := h.call(t, "tasks/update", map[string]any{"taskId": id, "inputResponses": responses}, capsBoth).result(t)
		delete(ack, "_meta")
		if diff := cmp.Diff(map[string]any{"resultType": "complete"}, ack); diff != "" {
			t.Errorf("tasks/update result (-want +got):\n%s", diff)
		}
	}
	update(map[string]any{
		"confirm-9": map[string]any{"action": "accept", "content": map[string]any{"decision": "confirm"}},
		"other":     "not an elicitation result",
	})
	if got := getTask(t, h, id); got["status"] != "input_required" || applies.Load() != 0 {
		t.Fatalf("after answers for other keys: status %v, applies %d; want them ignored", got["status"], applies.Load())
	}

	update(confirmAnswer("confirm"))
	checkConfirmedDialogTask(t, getTask(t, h, id))

	update(confirmAnswer("confirm"))
	if applies.Load() != 1 {
		t.Errorf("applies = %d, want 1", applies.Load())
	}
}

// checkConfirmedDialogTask checks that task completed with an applied,
// CONFIRMED result that carries no _meta.
func checkConfirmedDialogTask(t *testing.T, task map[string]any) {
	t.Helper()
	if task["status"] != "completed" || task["inputRequests"] != nil {
		t.Fatalf("tasks/get = %v, want completed", task)
	}
	result := task["result"].(map[string]any)
	if _, ok := result["_meta"]; ok {
		t.Error("the task's result carries _meta, want it only on the response")
	}
	structured, _ := toolResult(t, result)
	if result["isError"] != false || dig(t, structured, "outcome", "applied") != true ||
		dig(t, structured, "outcome", "confirmation") != "CONFIRMATION_OUTCOME_CONFIRMED" {
		t.Errorf("task result = %v, want applied and CONFIRMED", result)
	}
}

func TestTaskEventWaitCompletes(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	h.register(t, "wait_for_game_event", eventWaitTool(release))
	id := startTask(t, h, "wait_for_game_event", `{}`, capsTasks)

	task := getTask(t, h, id)
	for _, key := range []string{"inputRequests", "result", "error"} {
		if _, ok := task[key]; ok {
			t.Errorf("working task has %s", key)
		}
	}
	if task["status"] != "working" || task["statusMessage"] != "Ждёт события в игре" {
		t.Errorf("tasks/get = %v, want working with its status message", task)
	}

	close(release)
	task = waitTask(t, h, id, "completed")
	structured, _ := toolResult(t, task["result"].(map[string]any))
	if structured["matched"] != true {
		t.Errorf("task result = %v, want the matched event", structured)
	}
}

func TestTaskCancel(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.register(t, "wait_for_game_event", eventWaitTool(release))
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))

	tests := []struct {
		name, tool, args string
		caps             map[string]any
		message          string
	}{
		{name: "event wait", tool: "wait_for_game_event", args: `{}`, caps: capsTasks, message: "Ожидание отменено"},
		{name: "confirmation", tool: "apply_authoring_changes", args: authoringArguments, caps: capsBoth, message: "Подтверждение отозвано"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id := startTask(t, h, tt.tool, tt.args, tt.caps)
			ack := h.call(t, "tasks/cancel", map[string]any{"taskId": id}, capsTasks).result(t)
			if ack["resultType"] != "complete" || len(ack) != 2 {
				t.Errorf("tasks/cancel result = %v, want a bare acknowledgement", ack)
			}
			task := getTask(t, h, id)
			if task["status"] != "cancelled" || task["statusMessage"] != tt.message {
				t.Errorf("tasks/get = %v, want cancelled with %q", task, tt.message)
			}
		})
	}
	if applies.Load() != 0 {
		t.Errorf("applies = %d, want 0", applies.Load())
	}
}

func TestTaskGetKeepsEventWaitAlive(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h.register(t, "wait_for_game_event", eventWaitTool(release))
	id := startTask(t, h, "wait_for_game_event", `{}`, capsTasks)

	for range 3 {
		h.clock.Advance(40 * time.Second)
		if got := getTask(t, h, id); got["status"] != "working" {
			t.Fatalf("status after a polled 40 s = %v, want working", got["status"])
		}
	}
	h.clock.Advance(61 * time.Second)
	if got := getTask(t, h, id); got["status"] != "cancelled" {
		t.Errorf("status after 61 s without tasks/get = %v, want cancelled", got["status"])
	}
}

func TestTaskFailed(t *testing.T) {
	h := newHarness(t)
	h.register(t, "check_session", func(context.Context, *agent.Call) (agent.Reply, error) {
		return agent.LongRunning(agent.LongOperation{
			Kind: agent.OperationSessionCheck,
			Run: func(context.Context, <-chan struct{}) (proto.Message, error) {
				panic("session check broke")
			},
		}), nil
	})
	id := startTask(t, h, "check_session", `{}`, capsTasks)

	task := waitTask(t, h, id, "failed")
	wantError := map[string]any{"code": float64(codeInternalError), "message": "Внутренняя ошибка приложения."}
	if diff := cmp.Diff(wantError, task["error"]); diff != "" {
		t.Errorf("failed task error (-want +got):\n%s", diff)
	}
	if task["statusMessage"] != "Внутренняя ошибка приложения." {
		t.Errorf("statusMessage = %v, want the failure", task["statusMessage"])
	}
}

func TestTaskUpdateRefusesMalformedResponses(t *testing.T) {
	h := newHarness(t)
	var applies atomic.Int32
	h.register(t, "apply_authoring_changes", confirmingAuthoring(&applies))
	id := startTask(t, h, "apply_authoring_changes", authoringArguments, capsBoth)

	for name, params := range map[string]map[string]any{
		"no inputResponses": {"taskId": id},
		"answer not object": {"taskId": id, "inputResponses": map[string]any{"confirm-1": "confirm"}},
		"unknown action":    {"taskId": id, "inputResponses": map[string]any{"confirm-1": map[string]any{"action": "maybe"}}},
	} {
		t.Run(name, func(t *testing.T) {
			h.call(t, "tasks/update", params, capsBoth).rpcError(t, http.StatusOK, codeInvalidParams)
		})
	}
	if got := getTask(t, h, id); got["status"] != "input_required" || applies.Load() != 0 {
		t.Errorf("status %v, applies %d; want the confirmation still waiting", got["status"], applies.Load())
	}
}
