package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
)

// errUnknownTask answers a task ID the store does not hold: never created,
// expired, evicted, or cleared by a restart, disable, or key replacement.
// It sends Claude back to the current state rather than to a blind retry.
var errUnknownTask = invalidParams("Invalid params: unknown task. It expired, or the application restarted, " +
	"or access was turned off or its key replaced. Read the current state again with get_situation or get_status before acting.")

type taskParams struct {
	TaskID         string                     `json:"taskId"`
	InputResponses map[string]json.RawMessage `json:"inputResponses"`
}

// detailedTask is the tasks extension's GetTaskResult: the Task fields plus
// the member its status calls for.
type detailedTask struct {
	resultBase
	taskFields
	InputRequests map[string]inputRequest `json:"inputRequests,omitempty"`
	Result        *callToolResult         `json:"result,omitempty"`
	Error         *taskError              `json:"error,omitempty"`
}

// taskError is the JSON-RPC error of a failed task.
type taskError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// taskRequest decodes the params of a tasks/* request. Clients without the
// tasks extension never reach the store.
func taskRequest(req *request) (taskParams, error) {
	if !req.meta.capabilities.Tasks {
		return taskParams{}, missingTasksCapability()
	}
	var params taskParams
	if err := decodeParams(req, &params); err != nil {
		return taskParams{}, err
	}
	if params.TaskID == "" {
		return taskParams{}, invalidParams("Invalid params: missing taskId")
	}
	return params, nil
}

func taskStoreError(err error) error {
	if errors.Is(err, agent.ErrUnknownTask) {
		return errUnknownTask
	}
	return err
}

// getTask runs tasks/get. Reading a task records the poll that keeps an
// event wait or a dialog confirmation alive.
func (h *Handler) getTask(_ context.Context, req *request) (result, error) {
	params, err := taskRequest(req)
	if err != nil {
		return nil, err
	}
	task, err := h.service.Operations().Get(params.TaskID)
	if err != nil {
		return nil, taskStoreError(err)
	}
	res, err := detailedTaskOf(task)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// detailedTaskOf renders a task by status (contracts/mcp-endpoint.md § Tool
// results).
func detailedTaskOf(task agent.Task) (*detailedTask, error) {
	res := &detailedTask{ResultType: resultComplete, taskFields: taskFieldsOf(task)}
	switch task.Status {
	case agent.TaskInputRequired:
		if task.Input != nil {
			res.InputRequests = confirmationRequests(task.Input.Key, task.Input.Message)
		}
	case agent.TaskCompleted:
		if task.Result != nil {
			complete, err := completeResult(*task.Result)
			if err != nil {
				return nil, err
			}
			res.Result = complete
		}
	case agent.TaskFailed:
		res.Error = &taskError{Code: codeInternalError, Message: task.Failure}
		if res.StatusMessage == "" {
			res.StatusMessage = task.Failure
		}
	}
	return res, nil
}

// updateTask runs tasks/update. Only the answer to the outstanding
// confirm-<n> key counts: keys of another form are ignored here, and the
// agent ignores confirm keys that are not outstanding.
func (h *Handler) updateTask(ctx context.Context, req *request) (result, error) {
	params, err := taskRequest(req)
	if err != nil {
		return nil, err
	}
	if params.InputResponses == nil {
		return nil, invalidParams("Invalid params: missing inputResponses")
	}
	decisions := make(map[string]agent.Decision, len(params.InputResponses))
	for key, raw := range params.InputResponses {
		if !strings.HasPrefix(key, confirmKeyPrefix) {
			continue
		}
		answer, err := decodeElicitResult(raw)
		if err != nil {
			return nil, err
		}
		if decisions[key], err = answer.decision(); err != nil {
			return nil, err
		}
	}
	ops := h.service.Operations()
	if len(decisions) == 0 {
		// Nothing to deliver, but an unknown task is still an error.
		if _, err := ops.Get(params.TaskID); err != nil {
			return nil, taskStoreError(err)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(decisions)) {
		if err := ops.Respond(ctx, params.TaskID, key, decisions[key]); err != nil {
			return nil, taskStoreError(err)
		}
	}
	return &emptyResult{ResultType: resultComplete}, nil
}

// cancelTask runs tasks/cancel. Cancellation is cooperative: an event wait
// or session check stops, and a confirmation ends WITHDRAWN.
func (h *Handler) cancelTask(_ context.Context, req *request) (result, error) {
	params, err := taskRequest(req)
	if err != nil {
		return nil, err
	}
	if err := h.service.Operations().Cancel(params.TaskID); err != nil {
		return nil, taskStoreError(err)
	}
	return &emptyResult{ResultType: resultComplete}, nil
}
