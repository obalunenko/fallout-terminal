package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
)

const (
	resultTask          = "task"
	resultInputRequired = "input_required"

	methodElicitation = "elicitation/create"
	// confirmKeyPrefix starts the single inputRequests key of a confirmation,
	// confirm-<n>.
	confirmKeyPrefix = "confirm-"
)

// confirmationSchema is the requestedSchema of every confirmation dialog
// (contracts/mcp-endpoint.md § Confirmation elicitation). It never asks for
// secrets.
var confirmationSchema = json.RawMessage(`{"type":"object","properties":{"decision":{"type":"string","title":"Решение","oneOf":[{"const":"confirm","title":"Подтвердить"},{"const":"decline","title":"Отклонить"}]}},"required":["decision"]}`)

// errInvalidState is the single answer to every requestState or MRTR
// continuation that fails, whatever the cause, an unusable answer included.
var errInvalidState = invalidParams("Invalid params: invalid requestState. It was altered, it expired, or the " +
	"application restarted, or access was turned off or its key replaced. Read the current state again with " +
	"get_situation or get_status before acting.")

// toolDefinition is one tools/list entry.
type toolDefinition struct {
	Name         string          `json:"name"`
	Title        string          `json:"title,omitempty"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
	Annotations  toolAnnotations `json:"annotations"`
	Meta         map[string]any  `json:"_meta,omitempty"`
}

// toolAnnotations are always sent in full, because MCP's defaults
// (destructiveHint and openWorldHint true) do not fit these tools. Every
// tool acts only on the local application.
type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

// toolDefinitions derives the tools/list entry of every catalogue tool.
func toolDefinitions(tools []agent.Tool) (map[string]toolDefinition, error) {
	definitions := make(map[string]toolDefinition, len(tools))
	for _, tool := range tools {
		input, err := MessageSchema(tool.Request)
		if err != nil {
			return nil, fmt.Errorf("input schema of %s: %w", tool.Name, err)
		}
		output, err := MessageSchema(tool.Result)
		if err != nil {
			return nil, fmt.Errorf("output schema of %s: %w", tool.Name, err)
		}
		definitions[tool.Name] = toolDefinition{
			Name:         tool.Name,
			Title:        tool.Title,
			Description:  tool.Description,
			InputSchema:  input,
			OutputSchema: output,
			Annotations: toolAnnotations{
				ReadOnlyHint:    tool.Annotations.ReadOnly,
				DestructiveHint: tool.Annotations.Destructive,
				IdempotentHint:  tool.Annotations.Idempotent,
			},
			Meta: tool.Meta,
		}
	}
	return definitions, nil
}

type listToolsResult struct {
	resultBase
	Tools []toolDefinition `json:"tools"`
	cacheable
}

// listTools lists the tools that have a handler, in catalogue order, with no
// pagination.
func (h *Handler) listTools(context.Context, *request) (result, error) {
	registered := h.service.ListTools()
	tools := make([]toolDefinition, 0, len(registered))
	for _, tool := range registered {
		tools = append(tools, h.tools[tool.Name])
	}
	return &listToolsResult{ResultType: resultComplete, Tools: tools, cacheable: publicCache()}, nil
}

type callToolParams struct {
	Name           string                     `json:"name"`
	Arguments      json.RawMessage            `json:"arguments"`
	InputResponses map[string]json.RawMessage `json:"inputResponses"`
	RequestState   *string                    `json:"requestState"`
}

// callToolResult is MCP's CallToolResult.
type callToolResult struct {
	resultBase
	Content           []textContent   `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// taskFields are the fields of the tasks extension's Task.
type taskFields struct {
	TaskID         string `json:"taskId"`
	Status         string `json:"status"`
	StatusMessage  string `json:"statusMessage,omitempty"`
	CreatedAt      string `json:"createdAt"`
	LastUpdatedAt  string `json:"lastUpdatedAt"`
	TTLMs          int64  `json:"ttlMs"`
	PollIntervalMs int64  `json:"pollIntervalMs,omitempty"`
}

// createTaskResult is the tasks extension's CreateTaskResult.
type createTaskResult struct {
	resultBase
	taskFields
}

// inputRequiredResult is MCP's InputRequiredResult for an MRTR confirmation.
type inputRequiredResult struct {
	resultBase
	InputRequests map[string]inputRequest `json:"inputRequests"`
	RequestState  string                  `json:"requestState"`
}

type inputRequest struct {
	Method string       `json:"method"`
	Params elicitParams `json:"params"`
}

type elicitParams struct {
	Mode            string          `json:"mode"`
	Message         string          `json:"message"`
	RequestedSchema json.RawMessage `json:"requestedSchema"`
}

// confirmationRequests returns the inputRequests that ask the GM to confirm
// under key.
func confirmationRequests(key, message string) map[string]inputRequest {
	return map[string]inputRequest{key: {
		Method: methodElicitation,
		Params: elicitParams{Mode: "form", Message: message, RequestedSchema: confirmationSchema},
	}}
}

// elicitResult is MCP's ElicitResult, as far as a confirmation reads it.
type elicitResult struct {
	Action  string                     `json:"action"`
	Content map[string]json.RawMessage `json:"content"`
}

// decision maps an elicitation answer to the GM's decision.
func (e elicitResult) decision() (agent.Decision, error) {
	switch e.Action {
	case "accept", "decline", "cancel":
	default:
		return agent.DecisionDecline, invalidParams("Invalid params: unknown elicitation action")
	}
	var choice string
	_ = json.Unmarshal(e.Content["decision"], &choice)
	return agent.ElicitationDecision(e.Action, choice), nil
}

func decodeElicitResult(raw json.RawMessage) (elicitResult, error) {
	var answer elicitResult
	if len(raw) == 0 || raw[0] != '{' || json.Unmarshal(raw, &answer) != nil {
		return elicitResult{}, invalidParams("Invalid params: malformed input response")
	}
	return answer, nil
}

// callTool runs tools/call: a fresh call, or an MRTR retry that carries
// requestState and the dialog's answer.
func (h *Handler) callTool(ctx context.Context, req *request) (result, error) {
	var params callToolParams
	if err := decodeParams(req, &params); err != nil {
		// Check 8 matched the body's tool name to Mcp-Name, so it is a
		// string even when the other params are unusable.
		var named struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(req.params, &named)
		h.service.RefuseCall(ctx, named.Name, agent.CallInvalidParams)
		return nil, err
	}
	if params.Name == "" {
		return nil, invalidParams("Invalid params: missing tool name")
	}
	if a := bytes.TrimSpace(params.Arguments); len(a) > 0 && a[0] != '{' && !bytes.Equal(a, []byte("null")) {
		h.service.RefuseCall(ctx, params.Name, agent.CallInvalidParams)
		return nil, invalidParams("Invalid params: arguments must be an object")
	}
	call := agent.ToolCall{
		Tool:         params.Name,
		Arguments:    params.Arguments,
		Capabilities: req.meta.capabilities,
		ClientInfo:   req.meta.clientInfo,
	}
	if params.RequestState != nil {
		continuation, err := h.continuation(ctx, params)
		if err != nil {
			return nil, err
		}
		call.Continuation = continuation
	}

	outcome, err := h.service.CallTool(ctx, call)
	switch {
	case errors.Is(err, agent.ErrUnknownTool):
		return nil, invalidParams("Invalid params: unknown tool " + params.Name)
	case errors.Is(err, agent.ErrInvalidContinuation):
		return nil, errInvalidState
	case err != nil:
		return nil, fmt.Errorf("call %s: %w", params.Name, err)
	}

	switch {
	case outcome.Complete != nil:
		res, err := completeResult(*outcome.Complete)
		if err != nil {
			return nil, err
		}
		return res, nil
	case outcome.Task != nil:
		// The agent creates tasks only for clients with the tasks extension;
		// never send a result type the client did not declare.
		if !req.meta.capabilities.Tasks {
			return nil, fmt.Errorf("call %s: task for a client without the tasks extension", params.Name)
		}
		return &createTaskResult{ResultType: resultTask, taskFields: taskFieldsOf(*outcome.Task)}, nil
	case outcome.InputRequired != nil:
		return h.inputRequired(*outcome.InputRequired)
	}
	return nil, fmt.Errorf("call %s: empty call result", params.Name)
}

// continuation verifies an MRTR retry: requestState must be ours, unexpired,
// and issued for this tool and these arguments, and the retry must answer
// the confirmation. Every refusal gets the same answer, errInvalidState, and
// is logged with its safe category (SC-008).
func (h *Handler) continuation(ctx context.Context, params callToolParams) (*agent.Continuation, error) {
	digest, err := agent.ArgumentsDigest(params.Name, params.Arguments)
	if errors.Is(err, agent.ErrUnknownTool) {
		return nil, invalidParams("Invalid params: unknown tool " + params.Name)
	}
	if err != nil {
		h.service.RefuseRetry(ctx, params.Name, agent.RetryStateMismatched)
		return nil, errInvalidState
	}
	confirmationID, err := h.signer.verify(*params.RequestState, params.Name, digest)
	if err != nil {
		h.service.RefuseRetry(ctx, params.Name, retryFailureOf(err))
		return nil, errInvalidState
	}
	decision, err := confirmationAnswer(params.InputResponses)
	if err != nil {
		h.service.RefuseRetry(ctx, params.Name, agent.RetryInvalidAnswer)
		return nil, errInvalidState
	}
	return &agent.Continuation{ConfirmationID: confirmationID, Decision: decision}, nil
}

// retryFailureOf maps a requestState verification error to its log
// category.
func retryFailureOf(err error) agent.RetryFailure {
	switch {
	case errors.Is(err, errRequestStateExpired):
		return agent.RetryStateExpired
	case errors.Is(err, errRequestStateMismatched):
		return agent.RetryStateMismatched
	default:
		return agent.RetryStateInvalid
	}
}

// confirmationAnswer reads the single confirm-<n> answer of an MRTR retry.
func confirmationAnswer(responses map[string]json.RawMessage) (agent.Decision, error) {
	var keys []string
	for key := range responses {
		if strings.HasPrefix(key, confirmKeyPrefix) {
			keys = append(keys, key)
		}
	}
	if len(keys) != 1 {
		return agent.DecisionDecline, invalidParams("Invalid params: inputResponses must answer the confirmation")
	}
	answer, err := decodeElicitResult(responses[keys[0]])
	if err != nil {
		return agent.DecisionDecline, err
	}
	return answer.decision()
}

func (h *Handler) inputRequired(input agent.InputRequired) (result, error) {
	state, err := h.signer.sign(input.ConfirmationID, input.Tool, input.ArgumentsDigest, input.StateExpiresAt)
	if err != nil {
		return nil, err
	}
	return &inputRequiredResult{
		ResultType:    resultInputRequired,
		InputRequests: confirmationRequests(input.InputKey, input.Message),
		RequestState:  state,
	}, nil
}

// completeResult renders a finished call (contracts/mcp-endpoint.md § Tool
// results): the ProtoJSON text, the same object as structuredContent, and
// isError. A failed call whose result type has no room for the error
// carries the error's ProtoJSON as text only.
func completeResult(c agent.Complete) (*callToolResult, error) {
	payload := proto.Message(c.Result)
	if c.Result == nil {
		if c.Error == nil {
			return nil, errors.New("complete result without a result or an error")
		}
		payload = c.Error
	}
	encoded, err := protojson.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode tool result: %w", err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, encoded); err != nil {
		return nil, fmt.Errorf("compact tool result: %w", err)
	}
	res := &callToolResult{
		ResultType: resultComplete,
		Content:    []textContent{{Type: "text", Text: compact.String()}},
		IsError:    c.IsError(),
	}
	if c.Result != nil {
		res.StructuredContent = slices.Clone(compact.Bytes())
	}
	return res, nil
}

func taskFieldsOf(task agent.Task) taskFields {
	return taskFields{
		TaskID:         task.ID,
		Status:         string(task.Status),
		StatusMessage:  task.StatusMessage,
		CreatedAt:      formatTime(task.CreatedAt),
		LastUpdatedAt:  formatTime(task.LastUpdatedAt),
		TTLMs:          task.TTL.Milliseconds(),
		PollIntervalMs: task.PollInterval.Milliseconds(),
	}
}

// formatTime renders an ISO 8601 UTC timestamp.
func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}
