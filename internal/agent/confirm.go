package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

const (
	// confirmationLifetime is the time a confirmation waits before it expires
	// (FR-036).
	confirmationLifetime = 10 * time.Minute
	// confirmationRetention keeps an ended confirmation so that late answers
	// get its stored outcome; it matches the confirmation task TTL.
	confirmationRetention = confirmationTaskTTL
	// fileRecheckInterval spaces the re-checks of a waiting confirmation
	// whose guard watches a file: no state publication announces a change on
	// disk (FR-037).
	fileRecheckInterval = 2 * time.Second
)

// CardSink shows the Overseer-card confirmations: the «Claude просит
// подтвердить» cards with «Подтвердить» and «Отклонить» next to the waiting
// player requests (FR-035). Root composition implements it by publishing
// agent-confirmations and updating the waiting-confirmation count; the GM's
// decision comes back through Service.DecideConfirmation.
type CardSink interface {
	// PublishCards replaces the shown cards with cards, oldest first. It is
	// called after every change, one call at a time and outside the agent's
	// locks, and must not call back into the Service.
	PublishCards(cards []Card)
}

// Card is one waiting Overseer-card confirmation.
type Card struct {
	ConfirmationID string
	Description    *agentv1.ConfirmationDescription
	CreatedAt      time.Time
}

// ConfirmationPath is where the GM answers a confirmation (research R5).
type ConfirmationPath string

// The confirmation paths.
const (
	// PathDialogTask: Claude's dialog inside a task with status
	// input_required, answered by tasks/update.
	PathDialogTask ConfirmationPath = "dialog_task"
	// PathOverseerCard: the Overseer card, while the task stays working.
	PathOverseerCard ConfirmationPath = "overseer_card"
	// PathDialogMRTR: Claude's dialog on the same request, answered by a
	// tools/call retry that carries requestState.
	PathDialogMRTR ConfirmationPath = "dialog_mrtr"
)

// Decision is the GM's answer to a confirmation.
type Decision int

// The decisions. The zero value declines, so a missing answer never applies.
const (
	DecisionDecline Decision = iota
	DecisionConfirm
)

// ElicitationDecision maps an elicitation result to a decision
// (contracts/mcp-endpoint.md § Confirmation elicitation): only action
// "accept" with decision "confirm" confirms. "accept" with "decline",
// "decline", and "cancel" all decline.
func ElicitationDecision(action, decision string) Decision {
	if action == "accept" && decision == "confirm" {
		return DecisionConfirm
	}
	return DecisionDecline
}

// confirmationState holds the confirmations of a Service.
type confirmationState struct {
	mu       sync.Mutex
	entries  map[string]*pendingConfirmation
	inputSeq uint64
	// publishMu orders card publications, so the last one always shows the
	// latest state.
	publishMu sync.Mutex

	// applyMu guards the confirmed App calls of the store generation
	// applyingGeneration: the cancel function of each call in flight, keyed
	// by applyingRunSeq at its start, and whether a stop of access halted
	// the generation (see HaltApplies).
	applyMu            sync.Mutex
	applyingGeneration uint64
	applyingHalted     bool
	applyingRuns       map[uint64]context.CancelFunc
	applyingRunSeq     uint64
}

type settlement int

const (
	statePending settlement = iota
	// stateSettling: one caller won the confirmation and is producing its
	// outcome; every other answer waits for done.
	stateSettling
	stateSettled
)

// pendingConfirmation is one confirmation (data-model.md
// PendingConfirmation). Its last_polled_at lives in the dialog task, whose
// store watches the poll gap.
type pendingConfirmation struct {
	id              string
	tool            Tool
	argumentsDigest string
	correlationID   string
	description     *agentv1.ConfirmationDescription
	// action is the handler's confirmation: its guard, apply, and stale
	// explanations.
	action     Confirmation
	path       ConfirmationPath
	inputKey   string
	createdAt  time.Time
	expiresAt  time.Time
	generation uint64
	stopExpiry func() bool
	done       chan struct{}

	// Guarded by confirmationState.mu.
	taskID  string
	state   settlement
	outcome agentv1.ConfirmationOutcome
	result  Complete
	// stopRecheck stops the pending file re-check, if any.
	stopRecheck func() bool
}

// requestConfirmation creates the confirmation a handler asked for and
// returns its task, its MRTR input request, or a refusal (research R5).
func (s *Service) requestConfirmation(ctx context.Context, tool Tool, call *Call, capabilities Capabilities, c Confirmation) CallResult {
	if c.Apply == nil {
		return s.completeNow(ctx, tool, call, nil, errors.New("confirmation without an apply function"))
	}
	if current := s.overseer.Snapshot(); !c.Guard.Holds(current) {
		return s.completeNow(ctx, tool, call, s.unappliedFor(tool, c, current), c.staleRefusal(current))
	}
	path, ok := s.confirmationPath(capabilities)
	if !ok {
		return s.completeNow(ctx, tool, call, nil, errConfirmationUnsupported(capabilities))
	}
	digest, err := argumentsDigest(call.Request)
	if err != nil {
		return s.completeNow(ctx, tool, call, nil, err)
	}
	id, err := newID(s.random, "c_")
	if err != nil {
		return s.completeNow(ctx, tool, call, nil, err)
	}

	now := s.clock.Now()
	expiresAt := now.Add(confirmationLifetime)
	p := &pendingConfirmation{
		id:              id,
		tool:            tool,
		argumentsDigest: digest,
		correlationID:   call.CorrelationID,
		description:     NewDescription(c.Headline, c.Effects, expiresAt),
		action:          c,
		path:            path,
		createdAt:       now,
		expiresAt:       expiresAt,
		generation:      call.generation,
		done:            make(chan struct{}),
	}
	if path != PathOverseerCard {
		p.inputKey = s.nextInputKey()
	}
	message := ConfirmationMessage(p.description.GetEffects(), expiresAt)
	p.stopExpiry = s.clock.AfterFunc(confirmationLifetime, func() {
		ctx := context.Background()
		defer s.recoverBackground(ctx, p.correlationID)
		s.settle(ctx, p, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_EXPIRED)
	})

	var task Task
	if path != PathDialogMRTR {
		task, err = s.ops.create(ctx, s.confirmationTaskSpec(p, message))
		switch {
		case errors.Is(err, errCleared):
			// Access stopped while this call ran.
			s.settle(ctx, p, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN)
			result := s.resultOf(p)
			return CallResult{Complete: &result}
		case err != nil:
			p.stopExpiry()
			return s.completeNow(ctx, tool, call, nil, err)
		}
	}
	s.register(p, task.ID)
	// A stop ends the request contexts before it withdraws and clears, so a
	// confirmation registered after the clear finds the store's generation
	// moved on or its request ended, and one registered before it is
	// withdrawn by the stop itself. Likewise, a state published after the
	// guard check above found no waiting confirmation to withdraw, so the
	// guard is checked again now that OnState sees p (FR-037).
	if s.ops.currentGeneration() != p.generation || ctx.Err() != nil || !holdsSafely(c.Guard, s.overseer.Snapshot()) {
		s.settle(ctx, p, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN)
		result := s.resultOf(p)
		return CallResult{Complete: &result}
	}
	if c.Guard.watchesFile() {
		s.recheckFile(p)
	}

	switch path {
	case PathDialogMRTR:
		return CallResult{InputRequired: &InputRequired{
			ConfirmationID:  p.id,
			InputKey:        p.inputKey,
			Message:         message,
			Tool:            tool.Name,
			ArgumentsDigest: digest,
			ExpiresAt:       expiresAt,
			StateExpiresAt:  p.createdAt.Add(confirmationRetention),
		}}
	case PathOverseerCard:
		s.publishCards()
	}
	return CallResult{Task: &task}
}

// confirmationPath chooses the path by the client's capabilities.
func (s *Service) confirmationPath(capabilities Capabilities) (ConfirmationPath, bool) {
	switch {
	case capabilities.Tasks && capabilities.ElicitationForm:
		return PathDialogTask, true
	case capabilities.Tasks && s.cards != nil:
		return PathOverseerCard, true
	case capabilities.ElicitationForm:
		return PathDialogMRTR, true
	default:
		return "", false
	}
}

func errConfirmationUnsupported(capabilities Capabilities) error {
	code := agentv1.AgentErrorCode_AGENT_ERROR_CODE_CONFIRMATION_UNSUPPORTED
	if capabilities.Tasks {
		return Errorf(code, "Нужно подтверждение ведущего, но клиент не показывает диалоги, "+
			"а карточки подтверждения в Смотрителе недоступны. Выполните это действие в Смотрителе.")
	}
	return Errorf(code, "Нужно подтверждение ведущего, но клиент не поддерживает ни долгие операции, "+
		"ни диалоги. Выполните это действие в Смотрителе.")
}

func (s *Service) nextInputKey() string {
	s.confirm.mu.Lock()
	defer s.confirm.mu.Unlock()
	s.confirm.inputSeq++
	return fmt.Sprintf("confirm-%d", s.confirm.inputSeq)
}

// confirmationTaskSpec describes the task of a dialog-task or Overseer-card
// confirmation. Cancelling the task withdraws the confirmation.
func (s *Service) confirmationTaskSpec(p *pendingConfirmation, message string) opSpec {
	// withdraw also runs on the timer goroutine of the poll gap.
	withdraw := func() {
		ctx := context.Background()
		defer s.recoverBackground(ctx, p.correlationID)
		s.settle(ctx, p, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN)
	}
	spec := opSpec{
		kind:          OperationConfirmation,
		generation:    p.generation,
		ttl:           confirmationTaskTTL,
		pollInterval:  confirmationPollInterval,
		cancel:        withdraw,
		cancelMessage: "Подтверждение отозвано",
		withdraw:      func(cancelTask func()) { s.cancelConfirmation(p, cancelTask) },
	}
	if p.path == PathOverseerCard {
		spec.statusMessage = "Ожидает подтверждения мастера в Overseer"
		return spec
	}
	spec.status = TaskInputRequired
	spec.statusMessage = "Ожидает подтверждения ведущего в диалоге"
	spec.input = &TaskInput{Key: p.inputKey, Message: message}
	spec.pollGap = pollGap
	spec.onPollGap = withdraw
	spec.onInput = func(ctx context.Context, decision Decision) { s.decide(ctx, p, decision) }
	return spec
}

// register makes p findable by ID and forgets confirmations that ended long
// ago or before the last stop.
func (s *Service) register(p *pendingConfirmation, taskID string) {
	now := s.clock.Now()
	generation := s.ops.currentGeneration()
	s.confirm.mu.Lock()
	defer s.confirm.mu.Unlock()
	p.taskID = taskID
	for id, old := range s.confirm.entries {
		if old.state == stateSettled && (old.generation != generation || now.Sub(old.createdAt) >= confirmationRetention) {
			delete(s.confirm.entries, id)
		}
	}
	s.confirm.entries[p.id] = p
}

// confirmation returns the confirmation with id, or nil when it is unknown. A
// confirmation asked before the last stop is unknown too, like its task: the
// stop withdraws it, which records its outcome, and then ClearAll moves the
// store's generation on (FR-007). Only a confirmation that ended without a
// stop keeps its outcome for late answers (FR-036).
func (s *Service) confirmation(id string) *pendingConfirmation {
	generation := s.ops.currentGeneration()
	s.confirm.mu.Lock()
	defer s.confirm.mu.Unlock()
	p := s.confirm.entries[id]
	if p == nil || p.generation != generation {
		return nil
	}
	return p
}

func (s *Service) waitingConfirmations() []*pendingConfirmation {
	s.confirm.mu.Lock()
	defer s.confirm.mu.Unlock()
	var waiting []*pendingConfirmation
	for _, p := range s.confirm.entries {
		if p.state == statePending {
			waiting = append(waiting, p)
		}
	}
	return waiting
}

// claim moves p from pending to settling. Exactly one caller wins, which
// makes the outcome unique and the apply run at most once.
func (s *Service) claim(p *pendingConfirmation) bool {
	s.confirm.mu.Lock()
	defer s.confirm.mu.Unlock()
	if p.state != statePending {
		return false
	}
	p.state = stateSettling
	return true
}

func (s *Service) resultOf(p *pendingConfirmation) Complete {
	<-p.done
	s.confirm.mu.Lock()
	defer s.confirm.mu.Unlock()
	return p.result
}

func (s *Service) outcomeOf(p *pendingConfirmation) agentv1.ConfirmationOutcome {
	s.confirm.mu.Lock()
	defer s.confirm.mu.Unlock()
	return p.outcome
}

// decide answers p. A confirmation re-checks the guard and applies; a decline
// ends it DECLINED. An answer after the outcome waits for it and returns the
// stored result (FR-036). decided reports whether this answer decided.
func (s *Service) decide(ctx context.Context, p *pendingConfirmation, decision Decision) (result Complete, decided bool) {
	if !s.claim(p) {
		return s.resultOf(p), false
	}
	known := &settling{outcome: agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED}
	produce := func() Complete {
		return s.finish(p.tool, p.correlationID, nil, nil, known.outcome, p.description.GetEffects())
	}
	if decision == DecisionConfirm {
		known.outcome = agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED
		produce = func() Complete { return s.applyConfirmed(ctx, p, known) }
	}
	return s.settleClaimed(ctx, p, known, produce), true
}

// applyConfirmed re-checks p's guard on a fresh snapshot and makes the App
// call. It keeps known up to date with the outcome and whether the App call
// applied.
func (s *Service) applyConfirmed(ctx context.Context, p *pendingConfirmation, known *settling) Complete {
	stale := agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE
	current := s.overseer.Snapshot()
	if !p.action.Guard.Holds(current) {
		known.outcome = stale
		return s.finish(p.tool, p.correlationID, s.unappliedFor(p.tool, p.action, current),
			agentErrorOf(p.action.staleRefusal(current)), stale, p.description.GetEffects())
	}
	// The App call must complete even when the answering request goes away,
	// but not once access stops: then the App refuses it, unless it already
	// holds the Overseer's command lock, and the stop withdraws it (FR-007).
	// A panicking call still ends the confirmation in one outcome, or its
	// task would stay working and every later answer would wait for it
	// (FR-036); a panicking long operation ends the same way (see
	// Operations.start).
	// The stop cancels run at once, not later from a callback: a batch
	// checks it between its actions.
	run, cancel := s.startConfirmedApply(ctx, p.generation)
	defer cancel()
	result, err := recovering(func() (proto.Message, error) {
		return p.action.Apply(run, current)
	})
	detail := resolveError(result, err)
	batch, partial := partlyApplied(result)
	if detail != nil && run.Err() != nil && !partial {
		withdrawn := agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN
		known.outcome = withdrawn
		return s.unappliedOutcome(p, withdrawn)
	}
	if detail.GetCode() == agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE {
		known.outcome = stale
		if result == nil {
			// The refusal and the result describe one moment (FR-019). The
			// guard's refusal replaces the App's only when the guard itself
			// fails; otherwise the App refused for a cause the guard does
			// not watch, and its own reason stands.
			fresh := s.overseer.Snapshot()
			result = s.unappliedFor(p.tool, p.action, fresh)
			if p.action.Stale != nil && !p.action.Guard.Holds(fresh) {
				detail = agentErrorOf(p.action.Stale(fresh))
			}
		}
	}
	known.applied = detail == nil
	if partial {
		known.partly = batch
	}
	effects := p.description.GetEffects()
	if applied, ok := result.(*agentv1.LiveActionResult); ok && applied.GetAppliedActions() > 0 {
		// A batch reports what its actions did as they applied, each
		// described on the state it applied on.
		effects = applied.GetOutcome().GetEffects()
	}
	return s.finish(p.tool, p.correlationID, result, detail, known.outcome, effects)
}

// partlyApplied reports whether result is a batch of live actions that
// stopped after some of them applied (contracts/agent-tools.md § Live
// actions). The GM confirmed it and changes happened, so it ends CONFIRMED,
// never WITHDRAWN, with the effects that applied.
func partlyApplied(result proto.Message) (*agentv1.LiveActionResult, bool) {
	batch, ok := result.(*agentv1.LiveActionResult)
	return batch, ok && batch.GetAppliedActions() > 0 && batch.GetOutcome().GetError() != nil
}

// settle ends a waiting p with an outcome that applies nothing: DECLINED,
// EXPIRED, or WITHDRAWN. A WITHDRAWN result carries the current state, and
// when p was withdrawn because its state changed, outcome.error names the
// change as the STALE refusal would, while the call stays a GM outcome
// rather than an error (US4/AC4, FR-019). It reports false when p had
// already ended.
func (s *Service) settle(ctx context.Context, p *pendingConfirmation, outcome agentv1.ConfirmationOutcome) bool {
	if !s.claim(p) {
		return false
	}
	s.settleClaimed(ctx, p, &settling{outcome: outcome}, func() Complete { return s.unappliedOutcome(p, outcome) })
	return true
}

// settling is what is known of the outcome of a claimed confirmation while
// its result is built: the outcome it ends with and whether its App call
// applied.
type settling struct {
	outcome agentv1.ConfirmationOutcome
	applied bool
	// partly is the result of a batch that stopped after some of its
	// actions applied.
	partly *agentv1.LiveActionResult
}

// settleClaimed ends p, which the caller claimed, with the result produce
// builds and the outcome in known. Nothing may leave a claimed p unsettled,
// or its task would stay working, every later answer would wait for it, and
// a panic on the state delivery or a timer would take the application down
// (FR-036). So a panic in produce, whether in the guard, the result of an
// outcome that applied nothing, or the result's own parts, ends p with the
// outcome and applied state known so far and INTERNAL, without the panic's
// text; conclude contains its own.
func (s *Service) settleClaimed(ctx context.Context, p *pendingConfirmation, known *settling, produce func() Complete) Complete {
	result, err := recovering(func() (Complete, error) { return produce(), nil })
	if err != nil {
		result = internalOutcome(p, *known)
	}
	s.conclude(ctx, p, known.outcome, result)
	return result
}

// internalOutcome is the result of p when building it panicked: the outcome
// and applied state in known, with INTERNAL in outcome.error and the effects
// the GM was asked about. It reads no state, which could panic again. A
// change that applied is no error (contracts/agent-tools.md § Results and
// errors), so only one that did not is.
func internalOutcome(p *pendingConfirmation, known settling) Complete {
	detail := agentErrorOf(errPanicked)
	if known.partly != nil {
		// The batch's applied changes stay: report them, not that nothing
		// applied (SC-008).
		return Complete{Result: &agentv1.LiveActionResult{
			Outcome: &agentv1.ActionOutcome{
				Confirmation: known.outcome, Error: detail, CorrelationId: p.correlationID,
				Effects: slices.Clone(known.partly.GetOutcome().GetEffects()),
			},
			FacilityResult: known.partly.GetFacilityResult(),
			AppliedActions: known.partly.GetAppliedActions(),
		}, Error: detail}
	}
	result := p.tool.resultType.New().Interface()
	m := result.ProtoReflect()
	fd := messageField(m, "outcome", actionOutcomeName)
	if fd == nil {
		return Complete{Error: detail}
	}
	m.Set(fd, protoreflect.ValueOfMessage((&agentv1.ActionOutcome{
		Applied: known.applied, Confirmation: known.outcome, Error: detail,
		CorrelationId: p.correlationID, Effects: slices.Clone(p.description.GetEffects()),
	}).ProtoReflect()))
	if known.applied {
		return Complete{Result: result}
	}
	return Complete{Result: result, Error: detail}
}

// cancelConfirmation withdraws p for a tasks/cancel of its task. The task
// reads cancelled only when the withdrawal wins: an answer that already
// decides p completes the task with its own result, so the task never reads
// cancelled while the GM's change applies (FR-036).
func (s *Service) cancelConfirmation(p *pendingConfirmation, cancelTask func()) {
	if !s.claim(p) {
		return
	}
	withdrawn := agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN
	s.settleClaimed(context.Background(), p, &settling{outcome: withdrawn}, func() Complete {
		cancelTask()
		return s.unappliedOutcome(p, withdrawn)
	})
}

// unappliedOutcome builds the result of p ending with an outcome that
// applies nothing; see settle.
func (s *Service) unappliedOutcome(p *pendingConfirmation, outcome agentv1.ConfirmationOutcome) Complete {
	var result proto.Message
	var reason *agentv1.AgentError
	if outcome == agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN {
		current := s.overseer.Snapshot()
		result = s.unappliedFor(p.tool, p.action, current)
		if !p.action.Guard.Holds(current) {
			reason = agentErrorOf(p.action.staleRefusal(current))
		}
	}
	complete := s.finish(p.tool, p.correlationID, result, nil, outcome, p.description.GetEffects())
	if reason != nil {
		if fd := messageField(complete.Result.ProtoReflect(), "outcome", actionOutcomeName); fd != nil {
			complete.Result.ProtoReflect().Mutable(fd).Message().Interface().(*agentv1.ActionOutcome).Error = reason
		}
	}
	return complete
}

// unappliedFor builds the result of an outcome that applied nothing from the
// one snapshot current, so its payload and its revisions describe the same
// moment: the action's own result when it builds one, else the tool's empty
// result.
func (s *Service) unappliedFor(tool Tool, c Confirmation, current Snapshot) proto.Message {
	result := c.unappliedResult(current)
	if result == nil {
		result = tool.resultType.New().Interface()
	}
	m := result.ProtoReflect()
	if fd := messageField(m, "revisions", revisionsName); fd != nil && !m.Has(fd) {
		m.Set(fd, protoreflect.ValueOfMessage(current.Revisions().ProtoReflect()))
	}
	return result
}

// recheckFile re-checks p's guard every fileRecheckInterval while p waits,
// and withdraws p once the guarded file changed on disk (FR-037). conclude
// stops the re-check.
func (s *Service) recheckFile(p *pendingConfirmation) {
	s.confirm.mu.Lock()
	defer s.confirm.mu.Unlock()
	if p.state != statePending {
		return
	}
	p.stopRecheck = s.clock.AfterFunc(fileRecheckInterval, func() {
		ctx := context.Background()
		defer s.recoverBackground(ctx, p.correlationID)
		if !holdsSafely(p.action.Guard, s.overseer.Snapshot()) {
			s.settle(ctx, p, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN)
			return
		}
		s.recheckFile(p)
	})
}

// conclude records p's outcome and then stops its timers, completes its
// task, writes the agent.confirmation and agent.outcome records, and
// refreshes the cards. Once the outcome is recorded, p has ended: a step
// after it that panics loses only itself, never the steps after it nor the
// goroutine that settled p.
func (s *Service) conclude(ctx context.Context, p *pendingConfirmation, outcome agentv1.ConfirmationOutcome, result Complete) {
	s.confirm.mu.Lock()
	p.state = stateSettled
	p.outcome = outcome
	p.result = result
	taskID := p.taskID
	stopRecheck := p.stopRecheck
	close(p.done)
	s.confirm.mu.Unlock()

	p.stopExpiry()
	if stopRecheck != nil {
		// A re-check already running finds p settled and arms no other.
		stopRecheck()
	}
	if taskID != "" {
		s.ops.complete(taskID, result)
	}
	s.emit(ctx, recordConfirmation, map[string]any{
		"correlation_id": p.correlationID,
		"path":           string(p.path),
		"outcome":        enumName(outcome, "CONFIRMATION_OUTCOME_"),
	})
	s.logOutcome(ctx, p.tool, p.correlationID, result)
	if p.path == PathOverseerCard {
		// The cards are refreshed after every change, so a refresh that
		// fails is made good by the next one.
		survive(s.publishCards)
	}
}

// survive runs step and drops its panic, for a step that reaches past the
// agent and whose failure must not stop the steps after it or the goroutine
// that runs it; see conclude and logOutcome.
func survive(step func()) {
	defer func() { _ = recover() }()
	step()
}

// holdsSafely reports whether guard holds on current, counting a guard that
// panics as failed. It serves the checks that withdraw a waiting
// confirmation, which run on the state delivery, a timer, or the request
// that registered it, so a guard that cannot be checked withdraws the
// confirmation instead of leaving it waiting or the panic loose; a guard
// that panics again while the withdrawal is built ends it with INTERNAL
// (see settleClaimed).
func holdsSafely(guard DependencyGuard, current Snapshot) (holds bool) {
	defer func() {
		if recover() != nil {
			holds = false
		}
	}()
	return guard.Holds(current)
}

// recoverBackground ends a panic on a goroutine that settles confirmations
// in the background, a confirmation's expiry or file re-check timer or its
// task's poll gap, with an agent.outcome record of failure internal for the
// call correlationID, without the panic's text, instead of taking the
// application down (FR-057). Settling contains its own panics, so this
// guards the goroutine against anything else. Defer it directly.
func (s *Service) recoverBackground(ctx context.Context, correlationID string) {
	if recover() == nil {
		return
	}
	s.emit(ctx, recordOutcome, map[string]any{
		"correlation_id": correlationID,
		"outcome":        "not_applied",
		"failure":        enumName(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, "AGENT_ERROR_CODE_"),
	})
}

// RetryFailure is the safe category of an MRTR confirmation retry refused
// before it reached its confirmation: the failure of the retry's
// agent.outcome record (FR-056). The client gets the same -32602 answer
// whatever the category.
type RetryFailure string

// The retry failures.
const (
	// RetryStateInvalid: requestState is not one this run signed. It was
	// tampered with, forged, or issued before a restart.
	RetryStateInvalid RetryFailure = "request_state_invalid"
	// RetryStateExpired: requestState outlived its confirmation.
	RetryStateExpired RetryFailure = "request_state_expired"
	// RetryStateMismatched: the retry names another tool or carries other
	// arguments than the call that asked.
	RetryStateMismatched RetryFailure = "request_state_mismatched"
	// RetryUnknownConfirmation: the confirmation requestState names is
	// unknown or is not answered by a retry.
	RetryUnknownConfirmation RetryFailure = "unknown_confirmation"
	// RetryInvalidAnswer: the retry does not carry exactly one usable answer
	// to the confirmation.
	RetryInvalidAnswer RetryFailure = "invalid_answer"
)

// retryAction is the agent.request action of a refused retry, whose own
// action is not known.
const retryAction = "confirmation_retry"

// RefuseRetry writes the correlated agent.request and agent.outcome records
// of an MRTR retry of tool that was refused with failure before it reached
// its confirmation (SC-008). The MCP adapter calls it for a requestState or
// an answer it refuses; the agent records the retries it refuses itself.
// The records never carry the requestState.
func (s *Service) RefuseRetry(ctx context.Context, tool string, failure RetryFailure) {
	if t, ok := lookupTool(tool); ok {
		s.logRefused(ctx, t, retryAction, string(failure))
	}
}

// CallFailure is the safe category of a tools/call the MCP adapter refused
// before the call reached its tool: the failure of its agent.outcome record
// (FR-056).
type CallFailure string

// The call failures.
const (
	// CallBusy: the endpoint already serves its limit of requests.
	CallBusy CallFailure = "busy"
	// CallRequestTooLarge: the body exceeds the request size limit.
	CallRequestTooLarge CallFailure = "request_too_large"
	// CallInvalidRequest: the HTTP request or its JSON-RPC envelope is not
	// one the endpoint accepts: media type, Accept, protocol version,
	// routing headers, or JSON-RPC shape.
	CallInvalidRequest CallFailure = "invalid_request"
	// CallInvalidParams: the call's params or _meta cannot be used.
	CallInvalidParams CallFailure = "invalid_params"
)

// RefuseCall writes the correlated agent.request and agent.outcome records
// of a call to tool that the MCP adapter refused with failure before it
// reached the tool, so an attempt to change state leaves its trace even when
// the protocol refused it (constitution Local Agent Access, Observability;
// SC-008). A busy refusal is counted as agent.busy instead. Calls of
// read-only or unknown tools leave no record, because reads are aggregated
// and an unknown tool changes nothing.
func (s *Service) RefuseCall(ctx context.Context, tool string, failure CallFailure) {
	t, ok := lookupTool(tool)
	switch {
	case !ok || t.Annotations.ReadOnly:
	case failure == CallBusy:
		// A busy refusal comes when the endpoint is saturated, so it is
		// counted per tool and minute, as agent.busy, instead of logged
		// one by one (plan.md § Complexity Tracking).
		s.countPerMinute(&s.busy, recordBusy, t.Name)
	default:
		s.logRefused(ctx, t, "", string(failure))
	}
}

// logRefused writes the agent.request and agent.outcome records of a call of
// tool refused with failure before its handler ran. action is omitted when
// empty.
func (s *Service) logRefused(ctx context.Context, tool Tool, action, failure string) {
	correlationID, err := newID(s.random, "a_")
	if err != nil {
		// Without an ID the records cannot be correlated, and the call is
		// refused either way.
		return
	}
	// The call changed nothing, so one reading serves before and after.
	revisions := s.overseer.Snapshot()
	request := map[string]any{
		"correlation_id":   correlationID,
		"tool":             tool.Name,
		"revisions_before": revisionFields(revisions),
	}
	if action != "" {
		request["action"] = action
	}
	s.emit(ctx, recordRequest, request)
	s.emit(ctx, recordOutcome, map[string]any{
		"correlation_id":  correlationID,
		"outcome":         "not_applied",
		"failure":         failure,
		"revisions_after": revisionFields(revisions),
	})
}

// continueConfirmation answers an MRTR confirmation from a tools/call retry.
// The retry must name the same tool and carry the same arguments.
func (s *Service) continueConfirmation(ctx context.Context, tool Tool, request ToolCall) (CallResult, error) {
	refuse := func(failure RetryFailure) (CallResult, error) {
		s.RefuseRetry(ctx, tool.Name, failure)
		return CallResult{}, ErrInvalidContinuation
	}
	arguments, err := decodeArguments(tool, request.Arguments)
	if err != nil {
		return refuse(RetryStateMismatched)
	}
	digest, err := argumentsDigest(arguments)
	if err != nil {
		return refuse(RetryStateMismatched)
	}
	p := s.confirmation(request.Continuation.ConfirmationID)
	switch {
	case p == nil || p.path != PathDialogMRTR:
		return refuse(RetryUnknownConfirmation)
	case p.tool.Name != tool.Name || p.argumentsDigest != digest:
		return refuse(RetryStateMismatched)
	}
	result, _ := s.decide(ctx, p, request.Continuation.Decision)
	return CallResult{Complete: &result}, nil
}

// DecideConfirmation answers an Overseer-card confirmation for the GM's
// «Подтвердить» or «Отклонить». It applies on the caller's goroutine, so call
// it without holding App locks. ok is false for an unknown ID, a confirmation
// on another path, or one that has already ended; outcome is then the stored
// outcome, if any. A confirmation from before the last stop is unknown.
func (s *Service) DecideConfirmation(ctx context.Context, id string, decision Decision) (outcome agentv1.ConfirmationOutcome, ok bool) {
	p := s.confirmation(id)
	if p == nil || p.path != PathOverseerCard {
		return agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, false
	}
	_, ok = s.decide(ctx, p, decision)
	return s.outcomeOf(p), ok
}

// OnState re-checks the guard of every waiting confirmation against a
// published state and withdraws those whose guarded state changed (FR-037).
// It also ends the event waits the state matches, and starts or clears the
// player-action history when a broadcast starts or ends (research R9). Root
// composition calls it after each accepted session-state and
// coordination-state publication, outside App locks.
func (s *Service) OnState(snapshot Snapshot) {
	s.history.record(snapshot)
	s.rosters.record(snapshot)
	s.actions.observe(snapshot)
	for _, p := range s.waitingConfirmations() {
		if !holdsSafely(p.action.Guard, snapshot) {
			s.settle(context.Background(), p, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN)
		}
	}
}

// WithdrawAll withdraws every waiting confirmation, for disable, key
// replacement, and shutdown. Stop admitting requests and end their contexts
// first: a call whose request context has ended registers no confirmation.
// The Operations().ClearAll that follows makes every confirmation from
// before the stop unknown (FR-007).
func (s *Service) WithdrawAll() {
	for _, p := range s.waitingConfirmations() {
		s.settle(context.Background(), p, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN)
	}
}

// HaltApplies withdraws every change the GM confirmed whose App call has not
// applied yet, for disable, key replacement, and shutdown: the App refuses
// such a call, which may wait for the Overseer's command lock behind a slow
// command, once it holds the lock, and the change ends WITHDRAWN (FR-007).
// A call already holding the lock completes. Call it as the stop begins,
// before WithdrawAll; until the Operations().ClearAll that ends the stop,
// every confirmed change is refused.
func (s *Service) HaltApplies() {
	current := s.ops.currentGeneration()
	s.confirm.applyMu.Lock()
	defer s.confirm.applyMu.Unlock()
	s.advanceConfirmedAppliesLocked(current)
	s.confirm.applyingHalted = true
	s.cancelConfirmedAppliesLocked()
}

// startConfirmedApply returns the context of a confirmed App call of the
// store generation generation, with its cancel function. The context carries
// the values of ctx, the answering request's, but not its lifetime: it ends
// when its cancel function or HaltApplies runs, or once the store's
// generation moves on. It has already ended when generation is not the
// current one or a stop has halted it. HaltApplies cancels it before it
// returns, on the goroutine that calls it, so the call sees the stop at
// once.
func (s *Service) startConfirmedApply(ctx context.Context, generation uint64) (context.Context, context.CancelFunc) {
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	current := s.ops.currentGeneration()
	s.confirm.applyMu.Lock()
	defer s.confirm.applyMu.Unlock()
	s.advanceConfirmedAppliesLocked(current)
	if generation != current || s.confirm.applyingHalted {
		cancel()
		return run, cancel
	}
	if s.confirm.applyingRuns == nil {
		s.confirm.applyingRuns = make(map[uint64]context.CancelFunc)
	}
	s.confirm.applyingRunSeq++
	id := s.confirm.applyingRunSeq
	s.confirm.applyingRuns[id] = cancel
	return run, func() {
		s.confirm.applyMu.Lock()
		delete(s.confirm.applyingRuns, id)
		s.confirm.applyMu.Unlock()
		cancel()
	}
}

// advanceConfirmedAppliesLocked moves the confirmed App calls on to the store
// generation current: when it is a new one, it cancels the calls of the
// earlier generation and ends that generation's halt. The caller holds
// applyMu.
func (s *Service) advanceConfirmedAppliesLocked(current uint64) {
	if s.confirm.applyingGeneration == current {
		return
	}
	s.cancelConfirmedAppliesLocked()
	s.confirm.applyingGeneration = current
	s.confirm.applyingHalted = false
}

// cancelConfirmedAppliesLocked cancels every confirmed App call in flight,
// at once on the caller's goroutine rather than from another one. The
// caller holds applyMu.
func (s *Service) cancelConfirmedAppliesLocked() {
	for id, cancel := range s.confirm.applyingRuns {
		cancel()
		delete(s.confirm.applyingRuns, id)
	}
}

// publishCards sends the waiting Overseer-card confirmations to the card
// sink.
func (s *Service) publishCards() {
	if s.cards == nil {
		return
	}
	s.confirm.publishMu.Lock()
	defer s.confirm.publishMu.Unlock()

	s.confirm.mu.Lock()
	var cards []Card
	for _, p := range s.confirm.entries {
		if p.path == PathOverseerCard && p.state == statePending {
			cards = append(cards, Card{ConfirmationID: p.id, Description: p.description, CreatedAt: p.createdAt})
		}
	}
	s.confirm.mu.Unlock()

	slices.SortFunc(cards, func(a, b Card) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ConfirmationID, b.ConfirmationID))
	})
	s.cards.PublishCards(cards)
}
