package agent

import (
	"context"
	"errors"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// OperationKind is the kind of a long operation (data-model.md
// LongOperation.kind).
type OperationKind string

// The long-operation kinds.
const (
	OperationEventWait    OperationKind = "EVENT_WAIT"
	OperationConfirmation OperationKind = "CONFIRMATION"
	OperationSessionCheck OperationKind = "SESSION_CHECK"
)

// TaskStatus is the MCP task status of a long operation.
type TaskStatus string

// The task statuses. Completed, failed, and cancelled are terminal.
const (
	TaskWorking       TaskStatus = "working"
	TaskInputRequired TaskStatus = "input_required"
	TaskCompleted     TaskStatus = "completed"
	TaskFailed        TaskStatus = "failed"
	TaskCancelled     TaskStatus = "cancelled"
)

const (
	// maxOperations caps the store (data-model.md § Store cap). A finished
	// task stays for its retention, so the cap holds a busy live game's
	// loop, one event wait every few seconds for an hour, with room to spare.
	maxOperations = 4096
	// finishedRetention is the least time a finished task stays readable
	// (FR-039).
	finishedRetention = time.Hour
	// pollGap is the silence after which an event wait is cancelled and a
	// dialog-task confirmation withdrawn (FR-037, FR-039).
	pollGap = 60 * time.Second
	// syncWaitLimit keeps a synchronous event wait inside Claude Code's 60 s
	// request timer (research R11).
	syncWaitLimit = 50 * time.Second

	eventWaitPollInterval    = time.Second
	sessionCheckPollInterval = 2 * time.Second
	confirmationPollInterval = time.Second
	sessionCheckTTL          = time.Hour
	confirmationTaskTTL      = 70 * time.Minute
)

// ErrUnknownTask reports a task ID that the store does not hold: never
// created, expired, evicted, or cleared. The MCP adapter answers it with
// -32602.
var ErrUnknownTask = errors.New("agent: unknown task")

// errCleared reports that the store was cleared after the call that tried to
// create a task began, or that the call's request has already ended.
var errCleared = errors.New("agent: operations cleared")

// Task is a snapshot of one long operation, the shape of tasks/get and of a
// task-creating tools/call result.
type Task struct {
	ID            string
	Kind          OperationKind
	Status        TaskStatus
	StatusMessage string
	// Input is the outstanding confirmation dialog while Status is
	// input_required, and nil otherwise.
	Input *TaskInput
	// Result is set when Status is completed.
	Result *Complete
	// Failure is the Russian message of an internal error when Status is
	// failed.
	Failure       string
	CreatedAt     time.Time
	LastUpdatedAt time.Time
	TTL           time.Duration
	PollInterval  time.Duration
}

// TaskInput is the single elicitation input request of a dialog-task
// confirmation. The adapter sends it as an elicitation/create form keyed Key.
type TaskInput struct {
	// Key is confirm-<n>, unique for the run and never reused.
	Key string
	// Message is the elicitation message text.
	Message string
}

// Operations is the in-memory long-operation store behind the MCP tasks
// methods (research R11). Its methods are safe for concurrent use.
type Operations struct {
	clock  Clock
	random Random

	mu         sync.Mutex
	entries    map[string]*operation
	generation uint64
}

// operation is one store entry (data-model.md LongOperation).
type operation struct {
	id            string
	kind          OperationKind
	status        TaskStatus
	statusMessage string
	input         *TaskInput
	result        *Complete
	failure       string
	createdAt     time.Time
	updatedAt     time.Time
	finishedAt    time.Time
	lastPolledAt  time.Time
	ttl           time.Duration
	pollInterval  time.Duration
	generation    uint64

	pollGap       time.Duration
	onPollGap     func()
	cancel        func()
	cancelMessage string
	withdraw      func(cancelTask func())
	onInput       func(context.Context, Decision)
}

// opSpec describes a task to create.
type opSpec struct {
	kind          OperationKind
	generation    uint64
	status        TaskStatus
	statusMessage string
	input         *TaskInput
	ttl           time.Duration
	pollInterval  time.Duration
	// pollGap, when set, ends the task after that long without tasks/get:
	// onPollGap runs, or the task is cancelled when onPollGap is nil.
	pollGap   time.Duration
	onPollGap func()
	// cancel runs once when the task is cancelled by tasks/cancel, a poll
	// gap, or ClearAll; cancelMessage becomes its status message.
	cancel        func()
	cancelMessage string
	// withdraw, when set, answers tasks/cancel in place of cancel. It
	// receives cancelTask, which marks the task cancelled, and calls it only
	// when the cancellation wins; otherwise the work that won completes the
	// task with its own result (FR-036).
	withdraw func(cancelTask func())
	// onInput receives the answer to Input.
	onInput func(context.Context, Decision)
}

func newOperations(clock Clock, random Random) *Operations {
	return &Operations{clock: clock, random: random, entries: make(map[string]*operation)}
}

func (e *operation) finished() bool {
	return e.status == TaskCompleted || e.status == TaskFailed || e.status == TaskCancelled
}

// expiresAt is created_at + ttl, but never sooner than an hour after the
// task finished.
func (e *operation) expiresAt() time.Time {
	at := e.createdAt.Add(e.ttl)
	if keep := e.finishedAt.Add(finishedRetention); keep.After(at) {
		return keep
	}
	return at
}

func (e *operation) snapshot() Task {
	task := Task{
		ID: e.id, Kind: e.kind, Status: e.status, StatusMessage: e.statusMessage,
		Result: e.result, Failure: e.failure,
		CreatedAt: e.createdAt, LastUpdatedAt: e.updatedAt, TTL: e.ttl, PollInterval: e.pollInterval,
	}
	if e.input != nil {
		input := *e.input
		task.Input = &input
	}
	return task
}

// Get returns the task id for tasks/get and records the poll, which keeps an
// event wait or a dialog-task confirmation alive.
func (o *Operations) Get(id string) (Task, error) {
	now := o.clock.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	e, ok := o.liveEntryLocked(id, now)
	if !ok {
		return Task{}, ErrUnknownTask
	}
	e.lastPolledAt = now
	return e.snapshot(), nil
}

// liveEntryLocked returns task id unless the store does not hold it, which is
// also the case once a finished task's retention ended: every tasks/* method
// answers such an ID as unknown (research R11).
func (o *Operations) liveEntryLocked(id string, now time.Time) (*operation, bool) {
	o.dropExpiredLocked(now)
	e, ok := o.entries[id]
	return e, ok
}

// Respond delivers the answer to the outstanding input key of task id
// (tasks/update). An answer for any other key, or for a task that is not
// waiting for input, is ignored; a finished task past its retention is
// unknown. The confirmation then applies or ends on the caller's goroutine.
func (o *Operations) Respond(ctx context.Context, id, key string, decision Decision) error {
	now := o.clock.Now()
	o.mu.Lock()
	e, ok := o.liveEntryLocked(id, now)
	if !ok {
		o.mu.Unlock()
		return ErrUnknownTask
	}
	if e.status != TaskInputRequired || e.input == nil || e.input.Key != key || e.onInput == nil {
		o.mu.Unlock()
		return nil
	}
	e.status = TaskWorking
	e.statusMessage = "Применяет решение ведущего"
	e.input = nil
	e.updatedAt = now
	onInput := e.onInput
	o.mu.Unlock()
	onInput(ctx, decision)
	return nil
}

// Cancel cancels task id cooperatively (tasks/cancel). An event wait or
// session check reads as cancelled at once and stops. A confirmation ends
// WITHDRAWN and its task reads as cancelled, unless an answer already
// decides it: the task then completes with that answer's result (FR-036).
// Cancelling a finished task changes nothing, and one past its retention is
// unknown.
func (o *Operations) Cancel(id string) error {
	now := o.clock.Now()
	o.mu.Lock()
	e, ok := o.liveEntryLocked(id, now)
	o.mu.Unlock()
	if !ok {
		return ErrUnknownTask
	}
	if e.withdraw != nil {
		e.withdraw(func() { o.markCancelled(e, e.cancelMessage) })
		return nil
	}
	o.cancelEntry(e, e.cancelMessage)
	return nil
}

// ClearAll ends every running task as cancelled and then forgets every task,
// for disable, key replacement, and shutdown (FR-007). Later reads of any
// earlier ID get ErrUnknownTask, every earlier confirmation becomes unknown,
// and calls that began before the clear create no tasks. Stop admitting
// requests and end their contexts before calling it: a call whose request
// context has ended creates no task either.
func (o *Operations) ClearAll() {
	now := o.clock.Now()
	o.mu.Lock()
	var hooks []func()
	for _, e := range o.entries {
		if e.finished() {
			continue
		}
		e.status = TaskCancelled
		e.statusMessage = e.cancelMessage
		e.updatedAt, e.finishedAt = now, now
		if e.cancel != nil {
			hooks = append(hooks, e.cancel)
		}
	}
	o.entries = make(map[string]*operation)
	o.generation++
	o.mu.Unlock()
	for _, hook := range hooks {
		hook()
	}
}

func (o *Operations) currentGeneration() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.generation
}

// create adds a running task for the request whose context is ctx. It
// refuses with errCleared when the store was cleared since spec.generation
// or ctx has ended, and with OPERATION_LIMIT when the store is full of tasks
// that are running or still within their retention: a finished task is
// never evicted before its retention ends (FR-039).
func (o *Operations) create(ctx context.Context, spec opSpec) (Task, error) {
	id, err := newID(o.random, "t_")
	if err != nil {
		return Task{}, err
	}
	now := o.clock.Now()
	status := spec.status
	if status == "" {
		status = TaskWorking
	}

	o.mu.Lock()
	if spec.generation != o.generation || ctx.Err() != nil {
		o.mu.Unlock()
		return Task{}, errCleared
	}
	o.dropExpiredLocked(now)
	if len(o.entries) >= maxOperations {
		o.mu.Unlock()
		return Task{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_OPERATION_LIMIT,
			"Слишком много долгих операций (не больше %d): идущие и завершённые за последний час, чьи результаты ещё хранятся. "+
				"Дождитесь завершения или отмените ненужные и повторите позже.", maxOperations)
	}
	e := &operation{
		id: id, kind: spec.kind, status: status, statusMessage: spec.statusMessage, input: spec.input,
		createdAt: now, updatedAt: now, lastPolledAt: now,
		ttl: spec.ttl, pollInterval: spec.pollInterval, generation: o.generation,
		pollGap: spec.pollGap, onPollGap: spec.onPollGap,
		cancel: spec.cancel, cancelMessage: spec.cancelMessage, withdraw: spec.withdraw, onInput: spec.onInput,
	}
	o.entries[id] = e
	task := e.snapshot()
	o.mu.Unlock()

	if e.pollGap > 0 {
		o.watch(e, e.pollGap)
	}
	return task, nil
}

func (o *Operations) dropExpiredLocked(now time.Time) {
	for id, e := range o.entries {
		if e.finished() && !now.Before(e.expiresAt()) {
			delete(o.entries, id)
		}
	}
}

// watch ends e after its poll gap without tasks/get. Each poll moves the
// deadline, so the timer re-arms for the remaining silence.
func (o *Operations) watch(e *operation, after time.Duration) {
	o.clock.AfterFunc(after, func() {
		now := o.clock.Now()
		o.mu.Lock()
		if e.finished() || o.entries[e.id] != e {
			o.mu.Unlock()
			return
		}
		if idle := now.Sub(e.lastPolledAt); idle < e.pollGap {
			o.mu.Unlock()
			o.watch(e, e.pollGap-idle)
			return
		}
		onPollGap := e.onPollGap
		o.mu.Unlock()
		if onPollGap != nil {
			onPollGap()
			return
		}
		o.cancelEntry(e, "Отменено: задачу не опрашивали 60 секунд")
	})
}

// cancelEntry ends a running e as cancelled and runs its cancel hook once.
func (o *Operations) cancelEntry(e *operation, message string) {
	if o.markCancelled(e, message) && e.cancel != nil {
		e.cancel()
	}
}

// markCancelled ends a running e as cancelled with message, without its
// cancel hook, and reports whether it did.
func (o *Operations) markCancelled(e *operation, message string) bool {
	now := o.clock.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	if e.finished() {
		return false
	}
	e.status = TaskCancelled
	e.statusMessage = message
	e.input = nil
	e.updatedAt, e.finishedAt = now, now
	return true
}

// complete ends a running task id with result. It does nothing when the task
// already ended or was cleared.
func (o *Operations) complete(id string, result Complete) {
	o.finish(id, TaskCompleted, &result, "")
}

// fail ends a running task id as failed with an internal error.
func (o *Operations) fail(id, message string) {
	o.finish(id, TaskFailed, nil, message)
}

func (o *Operations) finish(id string, status TaskStatus, result *Complete, failure string) {
	now := o.clock.Now()
	o.mu.Lock()
	defer o.mu.Unlock()
	e, ok := o.entries[id]
	if !ok || e.finished() {
		return
	}
	e.status = status
	e.statusMessage = ""
	e.input = nil
	e.result = result
	e.failure = failure
	e.updatedAt, e.finishedAt = now, now
}

// start runs op as a task on its own goroutine and returns the created task.
// The task's context keeps ctx's values but not its cancellation, because the
// task outlives the request; tasks/cancel, a poll gap, and ClearAll cancel
// it. finish turns op's return values into the task result.
func (o *Operations) start(ctx context.Context, generation uint64, op LongOperation, finish func(proto.Message, error) Complete) (Task, error) {
	spec := opSpec{kind: op.Kind, generation: generation}
	switch op.Kind {
	case OperationEventWait:
		spec.statusMessage = "Ждёт события в игре"
		spec.cancelMessage = "Ожидание отменено"
		spec.ttl = op.Limit + finishedRetention
		spec.pollInterval = eventWaitPollInterval
		spec.pollGap = pollGap
	default:
		spec.statusMessage = "Проверяет сессию"
		spec.cancelMessage = "Проверка отменена"
		spec.ttl = sessionCheckTTL
		spec.pollInterval = sessionCheckPollInterval
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	spec.cancel = cancel
	task, err := o.create(ctx, spec)
	if err != nil {
		cancel()
		return Task{}, err
	}
	go func() {
		defer cancel()
		defer func() {
			// A panicking operation must not take the application down; the
			// task reports it as the internal error that failed is for.
			if recover() != nil {
				o.fail(task.ID, "Внутренняя ошибка приложения.")
			}
		}()
		timedOut, stop := afterChan(o.clock, op.Limit)
		defer stop()
		msg, err := op.Run(runCtx, timedOut)
		if runCtx.Err() != nil {
			return
		}
		o.complete(task.ID, finish(msg, err))
	}()
	return task, nil
}

// runSync runs op on the caller's goroutine for a client without the tasks
// extension (research R11). An event wait gets at most 50 s; a session check
// has no limit. ctx is the request context, so a client that disconnects ends
// the wait.
func runSync(ctx context.Context, clock Clock, op LongOperation) (proto.Message, error) {
	limit := op.Limit
	if op.Kind == OperationEventWait && (limit <= 0 || limit > syncWaitLimit) {
		limit = syncWaitLimit
	}
	timedOut, stop := afterChan(clock, limit)
	defer stop()
	return op.Run(ctx, timedOut)
}

// afterChan returns a channel that clock closes after d, and a function that
// stops it. A non-positive d gives a nil channel, which never closes.
func afterChan(clock Clock, d time.Duration) (<-chan struct{}, func()) {
	if d <= 0 {
		return nil, func() {
			// A nil channel has no timer to stop.
		}
	}
	ch := make(chan struct{})
	stop := clock.AfterFunc(d, func() { close(ch) })
	return ch, func() { stop() }
}
