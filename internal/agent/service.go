package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// Size limits of contracts/agent-tools.md § Size limits (FR-022).
const (
	maxArgumentBytes      = 4 << 20
	maxChangesPerStep     = 500
	maxLabelRunes         = 80
	maxRunCardHeaderBytes = 16 << 10
	maxRunCardNotesBytes  = 64 << 10
	maxPageSize           = 200
	maxTimeoutSeconds     = 3600
)

// The agent.* log records (contracts/mcp-endpoint.md § Logging).
const (
	recordRequest      = "agent.request"
	recordOutcome      = "agent.outcome"
	recordConfirmation = "agent.confirmation"
	recordReads        = "agent.reads"
	recordBusy         = "agent.busy"
	sourceClaude       = "claude"
)

var (
	// ErrUnknownTool reports a tools/call for a tool that is not in the
	// catalogue or has no handler. The MCP adapter answers it with -32602.
	ErrUnknownTool = errors.New("agent: unknown tool")
	// ErrInvalidContinuation reports an MRTR retry whose confirmation is
	// unknown, is not on the MRTR path, or belongs to another tool or other
	// arguments. The MCP adapter answers it with -32602, the same as a
	// requestState that fails verification.
	ErrInvalidContinuation = errors.New("agent: invalid confirmation continuation")
)

// LogSink receives the agent's retained log records: agent.request,
// agent.outcome, agent.confirmation, and agent.reads, each with log-safe
// fields only and "source": "claude". The root composition writes them to the
// application logger. Records never contain display names, authored text,
// paths, the access key, or requestState (FR-057).
//
// A sink that panics loses that record and nothing else: no outcome changes.
type LogSink interface {
	Log(ctx context.Context, event string, fields map[string]any)
}

// Options configure a Service.
type Options struct {
	// Overseer is the application port. It is required.
	Overseer Overseer
	// Clock defaults to SystemClock.
	Clock Clock
	// Random defaults to crypto/rand.Reader.
	Random Random
	// Log receives the agent.* records. Nil discards them.
	Log LogSink
	// Cards enables the Overseer-card confirmation path for clients with the
	// tasks extension but without dialogs. Without it those confirmations are
	// refused with CONFIRMATION_UNSUPPORTED.
	Cards CardSink
}

// Service is the transport-independent agent core: the handler registry,
// tool dispatch, confirmations, long operations, and the agent.* records. The
// MCP adapter calls ListTools, CallTool, Operations, and the confirmation
// entry points; root composition calls OnState, OnActivity, WithdrawAll, and
// DecideConfirmation. Its methods are safe for concurrent use.
type Service struct {
	overseer Overseer
	clock    Clock
	random   Random
	log      LogSink
	cards    CardSink
	ops      *Operations

	mu       sync.RWMutex
	handlers map[string]Handler

	reads   minuteCounts
	busy    minuteCounts
	confirm confirmationState
	history sessionHistory
	rosters rosterHistory
	actions actionHistory
}

// NewService returns a Service with no tool handlers registered.
func NewService(opts Options) *Service {
	clock := opts.Clock
	if clock == nil {
		clock = SystemClock()
	}
	random := opts.Random
	if random == nil {
		random = rand.Reader
	}
	return &Service{
		overseer: opts.Overseer,
		clock:    clock,
		random:   random,
		log:      opts.Log,
		cards:    opts.Cards,
		ops:      newOperations(clock, random),
		handlers: make(map[string]Handler),
		confirm:  confirmationState{entries: make(map[string]*pendingConfirmation)},
		actions:  actionHistory{clock: clock},
	}
}

// Handler serves one tool. It receives the call with its decoded,
// size-checked arguments and returns exactly one of three replies:
//
//   - Immediate(result): the call is done. result is a message of the tool's
//     result type. For a tool that changes state (its result has an outcome
//     field) the agent sets outcome.applied, outcome.confirmation =
//     NOT_REQUIRED, and outcome.correlation_id; the handler sets
//     outcome.effects. When the App refused and the result carries details
//     such as validation issues, set outcome.error (or the result's error
//     field) instead of returning an error; the call then reports applied =
//     false and isError.
//   - NeedConfirmation(c): the call waits for the GM. Return it only when a
//     confirmation rule of the tool holds (contracts/agent-tools.md).
//     Validate the arguments first: invalid input is refused at once and
//     never asks.
//   - LongRunning(op): the call is an EVENT_WAIT or SESSION_CHECK long
//     operation. It runs as a task for clients with the tasks extension and
//     synchronously otherwise.
//
// A non-nil error refuses the call with nothing applied. Return Errorf or
// Refuse to choose the AgentErrorCode; any other error becomes INTERNAL, and
// its text never reaches Claude or the log.
//
// The agent fills an unset revisions field of every result from a fresh
// snapshot. Handlers never log: they set call.Action and call.TargetIDs, and
// the agent writes the records.
type Handler func(ctx context.Context, call *Call) (Reply, error)

// Call is one tool call as a Handler sees it.
type Call struct {
	// Request holds the arguments, as a message of the tool's request type.
	Request proto.Message
	// Snapshot is the runtime state when the call arrived. Build dependency
	// guards from it.
	Snapshot Snapshot
	// CorrelationID ties the call's log records together. Pass it to App
	// payloads that take a correlation ID.
	CorrelationID string
	// Action and TargetIDs describe a state-changing call in its
	// agent.request record: the action category (for example
	// "activate_terminal") and the log-safe IDs it targets. Never put display
	// names, text, or paths in them; the record replaces a target ID that is
	// not a safe identifier with a placeholder.
	Action    string
	TargetIDs []string

	generation uint64
	history    *sessionHistory
	rosters    *rosterHistory
	actions    *actionHistory
}

// SessionAt returns the canonical session at authoringRevision when the agent
// still remembers it, or nil. A stale refusal compares it with the current
// session to name what changed (FR-019).
func (c *Call) SessionAt(authoringRevision uint64) *domain.Session {
	if c.history == nil {
		return nil
	}
	return c.history.at(authoringRevision)
}

// SessionAtSessionRevision returns the canonical session at sessionRevision
// when the agent still remembers it, or nil. A stale group replacement
// compares it with the current session to name the changed groups (FR-019).
func (c *Call) SessionAtSessionRevision(sessionRevision uint64) *domain.Session {
	if c.history == nil {
		return nil
	}
	return c.history.atSessionRevision(sessionRevision)
}

// rosterAt returns the roster whose digest is rosterDigest while the agent
// still remembers it. A stale change_character compares it with the current
// roster to name the changed characters (FR-019).
func (c *Call) rosterAt(rosterDigest string) ([]rosterDigestEntry, bool) {
	if c.rosters == nil {
		return nil, false
	}
	return c.rosters.at(rosterDigest)
}

// Reply is a Handler's answer. Build it with Immediate, NeedConfirmation, or
// LongRunning.
type Reply struct {
	result  proto.Message
	confirm *Confirmation
	long    *LongOperation
}

// Immediate replies with a finished result.
func Immediate(result proto.Message) Reply {
	return Reply{result: result}
}

// NeedConfirmation replies that the call waits for the GM's confirmation.
func NeedConfirmation(c Confirmation) Reply {
	return Reply{confirm: &c}
}

// LongRunning replies that the call is a long operation.
func LongRunning(op LongOperation) Reply {
	return Reply{long: &op}
}

// Confirmation is a prepared action that waits for the GM (data-model.md
// PendingConfirmation). The engine chooses the path from the client's
// capabilities (research R5), adds the expiry, and ends the confirmation in
// exactly one outcome.
type Confirmation struct {
	// Headline is the first line, for example
	// "Одобрить запрос " + Quote(commandName).
	Headline string
	// Effects are the remaining lines, one per effect, built with EffectLine
	// and display names. One call has one confirmation however many changes
	// it makes (FR-034).
	Effects []string
	// Guard is the state the action depends on. A guard that already fails
	// refuses the call as STALE without asking; one that fails on a published
	// state withdraws the confirmation; one that fails right before Apply
	// ends it STALE.
	Guard DependencyGuard
	// Apply makes the App call once the GM confirms. current is the snapshot
	// the guard was re-checked on; take App revision arguments from
	// Guard.AppRevisions(current). It returns the tool's result message. The
	// engine sets outcome.confirmation, outcome.applied, outcome.effects, and
	// outcome.correlation_id.
	//
	// Report an App refusal with an error from Errorf or Refuse, or with
	// outcome.error in the result: code STALE ends the confirmation STALE,
	// and any other code ends it CONFIRMED with applied = false.
	Apply func(ctx context.Context, current Snapshot) (proto.Message, error)
	// Stale, when set, gives the STALE refusal of an action whose guard
	// fails on current, before asking or when the GM confirms: the current
	// revision and the changed items (FR-019). Without it the refusal only
	// says that the state changed.
	Stale func(current Snapshot) error
	// Unapplied, when set, gives the result of an outcome that applied
	// nothing because the state moved on, STALE or WITHDRAWN, built from
	// current so Claude receives the current state (US4/AC4). The engine
	// sets its outcome. Without it the result carries only the outcome and
	// the revisions.
	Unapplied func(current Snapshot) proto.Message
}

// staleRefusal returns c's STALE refusal for current.
func (c Confirmation) staleRefusal(current Snapshot) error {
	if c.Stale == nil {
		return errGuardStale()
	}
	return c.Stale(current)
}

// unappliedResult returns c's result for an outcome that applied nothing
// because the state moved on, or nil for the engine's empty result.
func (c Confirmation) unappliedResult(current Snapshot) proto.Message {
	if c.Unapplied == nil {
		return nil
	}
	return c.Unapplied(current)
}

// LongOperation is a long-running read: an event wait or a session check
// (research R11).
type LongOperation struct {
	// Kind is OperationEventWait or OperationSessionCheck.
	Kind OperationKind
	// Limit is an event wait's own time limit. The timedOut channel passed to
	// Run closes after it, or after 50 s for a client without tasks,
	// whichever is first. Zero means no limit of its own.
	Limit time.Duration
	// Run computes the result. It returns the «ничего не произошло» result
	// when timedOut closes, and returns promptly once ctx is done; the
	// operation then reads as cancelled and its result is dropped. Report
	// failures as Handler errors are reported.
	Run func(ctx context.Context, timedOut <-chan struct{}) (proto.Message, error)
}

// ToolCall is one tools/call request.
type ToolCall struct {
	// Tool is the tool name.
	Tool string
	// Arguments is the raw JSON arguments object; empty means {}.
	Arguments json.RawMessage
	// Capabilities are the client capabilities declared on this request.
	Capabilities Capabilities
	// ClientInfo is the self-reported client. It is for display only and is
	// never used for security.
	ClientInfo ClientInfo
	// Continuation is set on an MRTR retry, after the adapter verified its
	// requestState.
	Continuation *Continuation
}

// Capabilities are the client capabilities that choose a confirmation path
// and whether long operations become tasks.
type Capabilities struct {
	// Tasks is true when the client declared io.modelcontextprotocol/tasks.
	Tasks bool
	// ElicitationForm is true when the client declared elicitation.form or an
	// empty elicitation object.
	ElicitationForm bool
}

// ClientInfo is the self-reported clientInfo of a request.
type ClientInfo struct {
	Name    string
	Version string
}

// Continuation answers an MRTR confirmation.
type Continuation struct {
	// ConfirmationID comes from the verified requestState.
	ConfirmationID string
	// Decision is the elicitation answer; see ElicitationDecision.
	Decision Decision
}

// CallResult is the outcome of CallTool. Exactly one field is set.
type CallResult struct {
	// Complete is a finished result.
	Complete *Complete
	// Task is a created task: a long operation, or a confirmation on the
	// dialog-task or Overseer-card path.
	Task *Task
	// InputRequired asks for an MRTR confirmation.
	InputRequired *InputRequired
}

// Complete is a finished tool result.
type Complete struct {
	// Result is the structured result, a message of the tool's result type.
	// It is nil only when the call failed and the result type has no field
	// for the error; Error then explains the failure.
	Result proto.Message
	// Error is set when nothing was applied because of an error. When the
	// result type has an outcome or error field, the same error is set there.
	Error *agentv1.AgentError
}

// IsError reports the MCP isError flag (contracts/agent-tools.md § Results
// and errors): true exactly when nothing was applied because of an error.
// DECLINED, EXPIRED, and WITHDRAWN are GM outcomes and not errors.
func (c Complete) IsError() bool {
	return c.Error != nil
}

// InputRequired is everything the MCP adapter needs to sign requestState and
// send the elicitation/create form of an MRTR confirmation.
type InputRequired struct {
	ConfirmationID string
	// InputKey is the inputRequests key, confirm-<n>.
	InputKey string
	// Message is the elicitation message text.
	Message string
	Tool    string
	// ArgumentsDigest is the hex SHA-256 of the canonical arguments.
	ArgumentsDigest string
	// ExpiresAt is when the confirmation expires (FR-036).
	ExpiresAt time.Time
	// StateExpiresAt is when requestState stops being accepted: the end of
	// the confirmation's retention, so an answer that comes after it expired
	// gets its stored EXPIRED outcome (US4/AC3).
	StateExpiresAt time.Time
}

// refusal is an error that refuses a tool call with an AgentError.
type refusal struct {
	detail *agentv1.AgentError
}

func (r *refusal) Error() string {
	return fmt.Sprintf("agent: %s: %s", r.detail.GetCode(), r.detail.GetMessage())
}

// Errorf returns an error that refuses a tool call with code and a Russian
// message for Claude.
func Errorf(code agentv1.AgentErrorCode, format string, args ...any) error {
	return &refusal{detail: &agentv1.AgentError{Code: code, Message: fmt.Sprintf(format, args...)}}
}

// Refuse returns an error that refuses a tool call with detail, which may
// carry validation issues and the exceeded limit.
func Refuse(detail *agentv1.AgentError) error {
	return &refusal{detail: detail}
}

// agentErrorOf maps err to the AgentError a result reports. Errors that are
// not refusals become INTERNAL without their text.
func agentErrorOf(err error) *agentv1.AgentError {
	if err == nil {
		return nil
	}
	if r, ok := errors.AsType[*refusal](err); ok {
		return r.detail
	}
	return &agentv1.AgentError{
		Code:    agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL,
		Message: "Внутренняя ошибка приложения.",
	}
}

// resolveError returns the error of a reply: err when set, otherwise the
// error the result itself carries.
func resolveError(result proto.Message, err error) *agentv1.AgentError {
	if err != nil {
		return agentErrorOf(err)
	}
	if result == nil {
		return nil
	}
	m := result.ProtoReflect()
	if fd := messageField(m, "outcome", actionOutcomeName); fd != nil && m.Has(fd) {
		if detail := m.Get(fd).Message().Interface().(*agentv1.ActionOutcome).GetError(); detail != nil {
			return detail
		}
	}
	if fd := messageField(m, "error", agentErrorName); fd != nil && m.Has(fd) {
		return m.Get(fd).Message().Interface().(*agentv1.AgentError)
	}
	return nil
}

var (
	actionOutcomeName = (&agentv1.ActionOutcome{}).ProtoReflect().Descriptor().FullName()
	agentErrorName    = (&agentv1.AgentError{}).ProtoReflect().Descriptor().FullName()
	revisionsName     = (&agentv1.Revisions{}).ProtoReflect().Descriptor().FullName()
)

// messageField returns m's singular message field name of type typeName, or
// nil when m has none.
func messageField(m protoreflect.Message, name protoreflect.Name, typeName protoreflect.FullName) protoreflect.FieldDescriptor {
	fd := m.Descriptor().Fields().ByName(name)
	if fd == nil || fd.IsList() || fd.IsMap() || fd.Message() == nil || fd.Message().FullName() != typeName {
		return nil
	}
	return fd
}

// Register serves the catalogue tool name with handler.
func (s *Service) Register(name string, handler Handler) error {
	if _, ok := lookupTool(name); !ok {
		return fmt.Errorf("register %q: %w", name, ErrUnknownTool)
	}
	if handler == nil {
		return fmt.Errorf("register %q: nil handler", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.handlers[name]; ok {
		return fmt.Errorf("register %q: tool already has a handler", name)
	}
	s.handlers[name] = handler
	return nil
}

// ListTools returns the tools that have a handler, in catalogue order.
func (s *Service) ListTools() []Tool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	tools := make([]Tool, 0, len(s.handlers))
	for _, tool := range catalogue {
		if _, ok := s.handlers[tool.Name]; ok {
			tools = append(tools, tool.clone())
		}
	}
	return tools
}

// Operations returns the long-operation store behind tasks/get,
// tasks/update, and tasks/cancel. Root composition calls its ClearAll on
// disable, key replacement, and shutdown.
func (s *Service) Operations() *Operations {
	return s.ops
}

func (s *Service) lookup(name string) (Tool, Handler, bool) {
	tool, ok := lookupTool(name)
	if !ok {
		return Tool{}, nil, false
	}
	s.mu.RLock()
	handler, ok := s.handlers[name]
	s.mu.RUnlock()
	return tool, handler, ok
}

// CallTool runs one tools/call. It decodes the arguments strictly, enforces
// the size limits, assigns a correlation ID, runs the tool's handler, and
// returns a finished result, a created task, or an MRTR input request.
//
// The error is non-nil only for protocol failures: ErrUnknownTool,
// ErrInvalidContinuation, ctx ending during a synchronous long operation or
// before a state-changing call applied anything, or a broken random source.
// Tool failures are results with IsError.
func (s *Service) CallTool(ctx context.Context, request ToolCall) (CallResult, error) {
	tool, handler, ok := s.lookup(request.Tool)
	if !ok {
		return CallResult{}, ErrUnknownTool
	}
	if request.Continuation != nil {
		return s.continueConfirmation(ctx, tool, request)
	}
	correlationID, err := newID(s.random, "a_")
	if err != nil {
		return CallResult{}, fmt.Errorf("call %s: %w", tool.Name, err)
	}
	call := &Call{
		Snapshot:      s.overseer.Snapshot(),
		CorrelationID: correlationID,
		generation:    s.ops.currentGeneration(),
		history:       &s.history,
		rosters:       &s.rosters,
		actions:       &s.actions,
	}
	s.history.record(call.Snapshot)
	s.rosters.record(call.Snapshot)
	if tool.Annotations.ReadOnly {
		s.countRead(tool.Name)
	}
	reply, err := recovering(func() (Reply, error) { return s.dispatch(ctx, tool, handler, call, request.Arguments) })
	s.logRequest(ctx, tool, call)
	switch {
	case err != nil:
		return s.completeOnRequest(ctx, tool, call, nil, err)
	case reply.long != nil:
		return s.runLong(ctx, tool, call, request.Capabilities, *reply.long)
	case reply.confirm != nil:
		return s.requestConfirmation(ctx, tool, call, request.Capabilities, *reply.confirm), nil
	default:
		return s.completeOnRequest(ctx, tool, call, reply.result, nil)
	}
}

// failureCancelled is the agent.outcome failure of a state-changing call
// whose request ended before the call applied anything (FR-007).
const failureCancelled = "cancelled"

// completeOnRequest finishes a call that answers on its own request, as
// completeNow does, unless the call changes state, applied nothing, and its
// request ended: the App refuses every change of a request that ended
// before the change held the Overseer's command lock, as it does when the
// client cancels the call or access stops. Such a call answers with the
// request's error, and its agent.outcome record says it was cancelled. A
// batch of live actions that the end stopped after some of them applied
// answers with its result instead, and its record says what applied
// (SC-008).
func (s *Service) completeOnRequest(ctx context.Context, tool Tool, call *Call, result proto.Message, err error) (CallResult, error) {
	complete := s.finish(tool, call.CorrelationID, result, resolveError(result, err),
		agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, nil)
	_, partial := partlyApplied(complete.Result)
	if ended := ctx.Err(); ended != nil && !tool.Annotations.ReadOnly && !applied(complete.Result) && !partial {
		s.writeOutcome(context.WithoutCancel(ctx), tool, call.CorrelationID, false, failureCancelled)
		return CallResult{}, ended
	}
	s.logOutcome(context.WithoutCancel(ctx), tool, call.CorrelationID, complete)
	return CallResult{Complete: &complete}, nil
}

func (s *Service) dispatch(ctx context.Context, tool Tool, handler Handler, call *Call, arguments json.RawMessage) (Reply, error) {
	request, err := decodeArguments(tool, arguments)
	if err != nil {
		return Reply{}, err
	}
	if err := checkLimits(request); err != nil {
		return Reply{}, err
	}
	call.Request = request
	for decision := 1; ; decision++ {
		reply, err := handler(ctx, call)
		if !errors.Is(err, errDecideAgain) {
			return reply, err
		}
		// App refused a change that was to apply without asking, before
		// it applied, because the state it was decided on moved (Basis).
		// Decide again on the current state.
		if decision == maxDecisions {
			return Reply{}, errDecisionKeptMoving()
		}
		call.Snapshot = s.overseer.Snapshot()
		call.Action, call.TargetIDs = "", nil
		s.history.record(call.Snapshot)
		s.rosters.record(call.Snapshot)
	}
}

// errPanicked stands for a handler, a long operation run on the request, or
// a confirmed App call that panicked. It is not a refusal, so the result
// reports INTERNAL without the panic's text, and the agent.outcome record
// carries only that category (FR-056).
var errPanicked = errors.New("agent: call panicked")

// recovering runs run and turns a panic into errPanicked. The call must still
// end in one result with its agent.request and agent.outcome records, and a
// panic on the request's goroutine would otherwise drop the client's
// connection without either (SC-008).
func recovering[T any](run func() (T, error)) (result T, err error) {
	defer func() {
		if recover() != nil {
			var zero T
			result, err = zero, errPanicked
		}
	}()
	return run()
}

// completeNow finishes a call that ends on its own request.
func (s *Service) completeNow(ctx context.Context, tool Tool, call *Call, result proto.Message, err error) CallResult {
	complete := s.finish(tool, call.CorrelationID, result, resolveError(result, err),
		agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, nil)
	s.logOutcome(ctx, tool, call.CorrelationID, complete)
	return CallResult{Complete: &complete}
}

func (s *Service) runLong(ctx context.Context, tool Tool, call *Call, capabilities Capabilities, op LongOperation) (CallResult, error) {
	finish := func(result proto.Message, err error) Complete {
		complete := s.finish(tool, call.CorrelationID, result, resolveError(result, err),
			agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, nil)
		s.logOutcome(context.WithoutCancel(ctx), tool, call.CorrelationID, complete)
		return complete
	}
	if !capabilities.Tasks {
		result, err := recovering(func() (proto.Message, error) { return runSync(ctx, s.clock, op) })
		if ctxErr := ctx.Err(); ctxErr != nil {
			return CallResult{}, ctxErr
		}
		complete := finish(result, err)
		return CallResult{Complete: &complete}, nil
	}
	task, err := s.ops.start(ctx, call.generation, op, finish)
	if err != nil {
		return s.completeNow(ctx, tool, call, nil, err), nil
	}
	return CallResult{Task: &task}, nil
}

// finish fills the agent-owned parts of a result: the outcome of a
// state-changing tool, the error slot, and unset revisions. It also removes
// any hacking puzzle content (see redactHacking). confirmation is
// UNSPECIFIED for calls that never asked.
func (s *Service) finish(tool Tool, correlationID string, result proto.Message, detail *agentv1.AgentError, confirmation agentv1.ConfirmationOutcome, effects []string) Complete {
	if result != nil && result.ProtoReflect().Descriptor().FullName() != tool.Result.FullName() {
		// A handler bug: never send a result that contradicts the tool's
		// output schema.
		result, detail = nil, agentErrorOf(fmt.Errorf("%s returned %s", tool.Name, result.ProtoReflect().Descriptor().FullName()))
	}
	if result == nil {
		result = tool.resultType.New().Interface()
	}
	m := result.ProtoReflect()
	if fd := messageField(m, "outcome", actionOutcomeName); fd != nil {
		outcome := m.Mutable(fd).Message().Interface().(*agentv1.ActionOutcome)
		finishActionOutcome(outcome, result, correlationID, detail, confirmation, effects)
	} else if detail != nil {
		fd := messageField(m, "error", agentErrorName)
		if fd == nil {
			return Complete{Error: detail}
		}
		m.Set(fd, protoreflect.ValueOfMessage(detail.ProtoReflect()))
	}
	if fd := messageField(m, "revisions", revisionsName); fd != nil && !m.Has(fd) {
		m.Set(fd, protoreflect.ValueOfMessage(s.overseer.Snapshot().Revisions().ProtoReflect()))
	}
	redactHacking(m)
	return Complete{Result: result, Error: detail}
}

// finishActionOutcome fills outcome, the outcome of result, a state-changing
// tool's result, for finish: whether it applied, the confirmation, which is
// NOT_REQUIRED for a call that changed state without asking, the error
// detail, the call's correlationID, and effects when they are set.
func finishActionOutcome(
	outcome *agentv1.ActionOutcome, result proto.Message, correlationID string,
	detail *agentv1.AgentError, confirmation agentv1.ConfirmationOutcome, effects []string,
) {
	asked := confirmation != agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED
	outcome.Applied = detail == nil && (!asked || confirmation == agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED)
	// A batch that stopped part way changed state without asking, so it
	// needed no confirmation either.
	if _, partial := partlyApplied(result); !asked && (detail == nil || partial) {
		confirmation = agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED
	}
	outcome.Confirmation = confirmation
	outcome.Error = detail
	outcome.CorrelationId = correlationID
	if effects != nil {
		outcome.Effects = slices.Clone(effects)
	}
}

// decodeArguments decodes raw strictly into the tool's request type: unknown
// fields are refused with their name (research R6).
func decodeArguments(tool Tool, raw json.RawMessage) (proto.Message, error) {
	if len(raw) > maxArgumentBytes {
		return nil, Refuse(&agentv1.AgentError{
			Code:    agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED,
			Message: "Аргументы занимают больше 4 МиБ.",
			Limit:   "requestBody",
		})
	}
	request := tool.requestType.New().Interface()
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return request, nil
	}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal(raw, request); err != nil {
		return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
			"Аргументы %s не разобраны: %v", tool.Name, err)
	}
	return request, nil
}

// checkLimits enforces the per-request size limits; domain caps stay with
// App validation.
func checkLimits(request proto.Message) error {
	switch r := request.(type) {
	case *agentv1.ApplyAuthoringChangesRequest:
		if n := len(r.GetChanges()); n > maxChangesPerStep {
			return limitExceeded("changes", "В шаге %d изменений, а можно не больше %d.", n, maxChangesPerStep)
		}
		if n := utf8.RuneCountInString(r.GetLabel()); n > maxLabelRunes {
			return limitExceeded("label", "Подпись шага длиной %d символов, а можно не больше %d.", n, maxLabelRunes)
		}
	case *agentv1.WriteHandoutPackRequest:
		if n := len(r.GetRunCardHeader()); n > maxRunCardHeaderBytes {
			return limitExceeded("runCardHeader", "Заголовок карточки занимает %d байт, а можно не больше %d.", n, maxRunCardHeaderBytes)
		}
		total := 0
		for _, note := range r.GetRunCardNotes() {
			total += len(note.GetTitle()) + len(note.GetMarkdown())
		}
		if total > maxRunCardNotesBytes {
			return limitExceeded("runCardNotes", "Заметки карточки занимают %d байт, а можно не больше %d.", total, maxRunCardNotesBytes)
		}
	case *agentv1.ListPlayerActionsRequest:
		if n := r.GetPageSize(); n > maxPageSize {
			return limitExceeded("pageSize", "Размер страницы %d, а можно не больше %d.", n, maxPageSize)
		}
	case *agentv1.WaitForGameEventRequest:
		if n := r.GetTimeoutSeconds(); n > maxTimeoutSeconds {
			return limitExceeded("timeoutSeconds", "Ожидание %d секунд, а можно не больше %d.", n, maxTimeoutSeconds)
		}
	}
	return nil
}

func limitExceeded(limit, format string, args ...any) error {
	return Refuse(&agentv1.AgentError{
		Code:    agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED,
		Message: fmt.Sprintf(format, args...),
		Limit:   limit,
	})
}

// ArgumentsDigest returns the digest that InputRequired.ArgumentsDigest
// carries for a call of tool with arguments: the hex SHA-256 of the decoded
// arguments' canonical form, so formatting and key order do not change it.
// The MCP adapter verifies an MRTR retry's requestState against it. The
// error is ErrUnknownTool for a tool outside the catalogue, or the refusal
// of arguments that do not decode.
func ArgumentsDigest(tool string, arguments json.RawMessage) (string, error) {
	t, ok := lookupTool(tool)
	if !ok {
		return "", ErrUnknownTool
	}
	request, err := decodeArguments(t, arguments)
	if err != nil {
		return "", err
	}
	return argumentsDigest(request)
}

// argumentsDigest returns the hex SHA-256 of request's canonical ProtoJSON
// form. The form is stable within one run, which outlives every confirmation.
func argumentsDigest(request proto.Message) (string, error) {
	encoded, err := protojson.Marshal(request)
	if err != nil {
		return "", fmt.Errorf("encode arguments: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// emit writes one record. A panicking sink loses the record and nothing else
// (FR-057).
func (s *Service) emit(ctx context.Context, event string, fields map[string]any) {
	if s.log == nil {
		return
	}
	defer func() { _ = recover() }()
	fields["source"] = sourceClaude
	s.log.Log(ctx, event, fields)
}

// logRequest writes the agent.request record of a state-changing call.
func (s *Service) logRequest(ctx context.Context, tool Tool, call *Call) {
	if tool.Annotations.ReadOnly {
		return
	}
	fields := map[string]any{
		"correlation_id":   call.CorrelationID,
		"tool":             tool.Name,
		"revisions_before": revisionFields(call.Snapshot),
	}
	if call.Action != "" {
		fields["action"] = call.Action
	}
	if len(call.TargetIDs) > 0 {
		fields["target_ids"] = logSafeTargetIDs(call.TargetIDs)
	}
	s.emit(ctx, recordRequest, fields)
}

// invalidTargetID stands in a record for a target ID that is not a safe
// identifier.
const invalidTargetID = "<invalid-id>"

// logSafeTargetIDs returns a copy of ids for a record. Claude chooses the
// IDs of new items, and handlers name targets before validating them, so an
// ID may carry any text. Only IDs that pass the domain's identifier check,
// printable ASCII of bounded length, are kept; any other becomes
// invalidTargetID (FR-057).
func logSafeTargetIDs(ids []string) []string {
	safe := make([]string, len(ids))
	for index, id := range ids {
		if domain.ValidatePublicField(domain.PublicFieldActionTarget, id) != nil {
			id = invalidTargetID
		}
		safe[index] = id
	}
	return safe
}

// logOutcome writes the agent.outcome record of a state-changing call.
func (s *Service) logOutcome(ctx context.Context, tool Tool, correlationID string, complete Complete) {
	failure := ""
	if complete.Error != nil {
		failure = enumName(complete.Error.GetCode(), "AGENT_ERROR_CODE_")
	}
	wasApplied := applied(complete.Result)
	if batch, ok := complete.Result.(*agentv1.LiveActionResult); ok && !wasApplied && batch.GetAppliedActions() > 0 {
		// A batch of live actions that stopped part way: say what applied,
		// so the record does not deny changes that happened (SC-008).
		s.writeOutcomeFields(ctx, tool, correlationID, "partially_applied", failure,
			map[string]any{"applied_actions": batch.GetAppliedActions()})
		return
	}
	s.writeOutcome(ctx, tool, correlationID, wasApplied, failure)
}

// writeOutcome writes the agent.outcome record of a state-changing call that
// applied or not, with failure unless it is empty.
func (s *Service) writeOutcome(ctx context.Context, tool Tool, correlationID string, wasApplied bool, failure string) {
	outcome := "not_applied"
	if wasApplied {
		outcome = "applied"
	}
	s.writeOutcomeFields(ctx, tool, correlationID, outcome, failure, nil)
}

// writeOutcomeFields writes the agent.outcome record of a state-changing
// call with outcome, failure unless it is empty, and extra fields.
func (s *Service) writeOutcomeFields(ctx context.Context, tool Tool, correlationID, outcome, failure string, extra map[string]any) {
	if tool.Annotations.ReadOnly {
		return
	}
	fields := map[string]any{
		"correlation_id": correlationID,
		"outcome":        outcome,
	}
	maps.Copy(fields, extra)
	// The record is the log's only trace of the outcome, so it is written
	// even when the state cannot be read.
	survive(func() { fields["revisions_after"] = revisionFields(s.overseer.Snapshot()) })
	if failure != "" {
		fields["failure"] = failure
	}
	s.emit(ctx, recordOutcome, fields)
}

func applied(result proto.Message) bool {
	if result == nil {
		return false
	}
	m := result.ProtoReflect()
	fd := messageField(m, "outcome", actionOutcomeName)
	return fd != nil && m.Get(fd).Message().Interface().(*agentv1.ActionOutcome).GetApplied()
}

// enumName returns the lowercase value name of an enum without its prefix,
// for example "stale" for AGENT_ERROR_CODE_STALE.
func enumName(value fmt.Stringer, prefix string) string {
	return strings.ToLower(strings.TrimPrefix(value.String(), prefix))
}

func revisionFields(snapshot Snapshot) map[string]any {
	fields := map[string]any{
		"session":      snapshot.SessionRevision,
		"authoring":    snapshot.AuthoringRevision,
		"facility":     snapshot.FacilityRevision(),
		"coordination": snapshot.CoordinationRevision(),
	}
	if id := snapshot.BroadcastID(); id != "" {
		fields["broadcast_id"] = string(id)
	}
	return fields
}

// minuteCounts aggregates calls per tool for the current minute, written as
// one record per tool: reads, which are never logged one by one (FR-056),
// and calls refused because the endpoint is busy.
type minuteCounts struct {
	mu     sync.Mutex
	window time.Time
	counts map[string]int
}

// countRead counts one read.
func (s *Service) countRead(tool string) {
	s.countPerMinute(&s.reads, recordReads, tool)
}

// countPerMinute counts one call of tool in c, written as record. The first
// call of a minute arms a flush at the minute's end; a call in a later
// minute flushes a window whose timer has not fired yet.
func (s *Service) countPerMinute(c *minuteCounts, record, tool string) {
	now := s.clock.Now()
	window := now.Truncate(time.Minute)
	c.mu.Lock()
	var stale map[string]int
	staleWindow := c.window
	if len(c.counts) > 0 && !window.Equal(c.window) {
		stale = c.counts
		c.counts = nil
	}
	first := len(c.counts) == 0
	if first {
		c.window = window
		c.counts = make(map[string]int)
	}
	c.counts[tool]++
	c.mu.Unlock()

	s.emitCounts(record, staleWindow, stale)
	if first {
		s.clock.AfterFunc(window.Add(time.Minute).Sub(now), func() { s.flushCounts(c, record, window) })
	}
}

func (s *Service) flushCounts(c *minuteCounts, record string, window time.Time) {
	c.mu.Lock()
	if len(c.counts) == 0 || !c.window.Equal(window) {
		c.mu.Unlock()
		return
	}
	counts := c.counts
	c.counts = nil
	c.mu.Unlock()
	s.emitCounts(record, window, counts)
}

func (s *Service) emitCounts(record string, window time.Time, counts map[string]int) {
	for _, tool := range slices.Sorted(maps.Keys(counts)) {
		s.emit(context.Background(), record, map[string]any{
			"tool":   tool,
			"count":  counts[tool],
			"minute": window.UTC().Format(time.RFC3339),
		})
	}
}
