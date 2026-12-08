package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

const approveArgs = `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_APPROVE"}}`

var (
	dialogTask = Capabilities{Tasks: true, ElicitationForm: true}
	tasksOnly  = Capabilities{Tasks: true}
	dialogOnly = Capabilities{ElicitationForm: true}
)

// confirmFixture serves perform_live_action with a handler that asks to
// approve the waiting player request req-1 under a REQUEST guard.
type confirmFixture struct {
	*serviceHarness
	cards *recordingCards

	mu       sync.Mutex
	applies  int
	applyErr error
	// applyPanics makes every apply panic, as an App call that fails
	// unexpectedly.
	applyPanics bool
	// applyGate, when set, holds every apply after it signals applying,
	// until the gate closes: a decision whose App call is still running.
	applyGate chan struct{}
	applying  chan struct{}
	// asked, when set, runs once the handler has prepared its confirmation.
	asked func()
	// guardPanics and unappliedPanics make the confirmation's guard and its
	// result for an outcome that applied nothing panic, as code with a bug
	// does.
	guardPanics     atomic.Bool
	unappliedPanics atomic.Bool
}

func newConfirmFixture(t *testing.T, withCards bool) *confirmFixture {
	t.Helper()
	f := &confirmFixture{}
	f.serviceHarness = newServiceHarness(t, func(opts *Options) {
		if withCards {
			f.cards = &recordingCards{}
			opts.Cards = f.cards
		}
	})
	f.overseer.set(guardSnapshot())
	f.register(t, "perform_live_action", f.handle)
	return f
}

func (f *confirmFixture) handle(_ context.Context, call *Call) (Reply, error) {
	decision := call.Request.(*agentv1.PerformLiveActionRequest).GetDecidePlayerRequest()
	call.Action = "decide_player_request"
	call.TargetIDs = []string{decision.GetRequestId()}
	if f.asked != nil {
		f.asked()
	}
	return NeedConfirmation(Confirmation{
		Headline: "Одобрить запрос " + Quote("Открыть гермодверь"),
		Effects:  []string{EffectLine("Гермодверь Убежища 76", "Заперта", "Открыта")},
		Guard:    RequestGuard(call.Snapshot, decision.GetRequestId()).And(f.faultyGuard()),
		Apply:    f.apply,
		Unapplied: func(Snapshot) proto.Message {
			if f.unappliedPanics.Load() {
				panic("the unapplied result failed unexpectedly")
			}
			return nil
		},
	}), nil
}

// faultyGuard always holds, but panics once guardPanics is set.
func (f *confirmFixture) faultyGuard() DependencyGuard {
	return DependencyGuard{fingerprint: func(Snapshot) string {
		if f.guardPanics.Load() {
			panic("the guard failed unexpectedly")
		}
		return ""
	}}
}

func (f *confirmFixture) apply(context.Context, Snapshot) (proto.Message, error) {
	f.mu.Lock()
	gate, applying := f.applyGate, f.applying
	f.mu.Unlock()
	if gate != nil {
		applying <- struct{}{}
		<-gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.applyPanics {
		panic("the App call failed unexpectedly")
	}
	f.applies++
	if f.applyErr != nil {
		return nil, f.applyErr
	}
	return &agentv1.LiveActionResult{}, nil
}

func (f *confirmFixture) appliedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.applies
}

func (f *confirmFixture) startTask(t *testing.T, capabilities Capabilities) Task {
	t.Helper()
	result := f.call(t, "perform_live_action", approveArgs, capabilities)
	require.NotNil(t, result.Task, "expected a task")
	return *result.Task
}

func (f *confirmFixture) task(t *testing.T, id string) Task {
	t.Helper()
	task, err := f.svc.Operations().Get(id)
	require.NoError(t, err)
	return task
}

// finalOutcome returns the outcome of a completed task.
func (f *confirmFixture) finalOutcome(t *testing.T, id string) (*agentv1.ActionOutcome, Complete) {
	t.Helper()
	task := f.task(t, id)
	require.Equal(t, TaskCompleted, task.Status)
	require.NotNil(t, task.Result)
	return outcomeOf(t, task.Result.Result), *task.Result
}

func (f *confirmFixture) retry(t *testing.T, confirmationID string, decision Decision) Complete {
	t.Helper()
	result, err := f.svc.CallTool(t.Context(), ToolCall{
		Tool:         "perform_live_action",
		Arguments:    json.RawMessage(approveArgs),
		Capabilities: dialogOnly,
		Continuation: &Continuation{ConfirmationID: confirmationID, Decision: decision},
	})
	require.NoError(t, err)
	require.NotNil(t, result.Complete)
	return *result.Complete
}

// holdApply makes every later apply wait until the returned release is
// called, and returns the channel each waiting apply signals on.
func (f *confirmFixture) holdApply(t *testing.T) (applying <-chan struct{}, release func()) {
	t.Helper()
	gate := make(chan struct{})
	signals := make(chan struct{}, 4)
	f.mu.Lock()
	f.applyGate, f.applying = gate, signals
	f.mu.Unlock()
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	return signals, release
}

// outcomeOfTask returns the stored outcome of the confirmation whose task is
// taskID, or UNSPECIFIED when it has none.
func (f *confirmFixture) outcomeOfTask(taskID string) agentv1.ConfirmationOutcome {
	f.svc.confirm.mu.Lock()
	defer f.svc.confirm.mu.Unlock()
	for _, p := range f.svc.confirm.entries {
		if p.taskID == taskID {
			return p.outcome
		}
	}
	return agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED
}

func (f *confirmFixture) confirmationOutcomes() []string {
	var outcomes []string
	for _, record := range f.sink.events(recordConfirmation) {
		outcomes = append(outcomes, record.fields["outcome"].(string))
	}
	return outcomes
}

func TestConfirmationDialogTaskAppliesOnce(t *testing.T) {
	f := newConfirmFixture(t, false)

	task := f.startTask(t, dialogTask)

	assert.Equal(t, OperationConfirmation, task.Kind)
	assert.Equal(t, TaskInputRequired, task.Status)
	assert.Equal(t, confirmationTaskTTL, task.TTL)
	assert.Equal(t, time.Second, task.PollInterval)
	require.NotNil(t, task.Input)
	assert.Equal(t, "confirm-1", task.Input.Key)
	assert.Equal(t, "Claude просит подтвердить:\n"+
		"• Одобрить запрос «Открыть гермодверь»\n"+
		"• Гермодверь Убежища 76: Заперта → Открыта\n"+
		"Подтверждение действует до 21:42.", task.Input.Message)
	assert.Zero(t, f.appliedCount(), "nothing applies before the GM answers")

	require.NoError(t, f.svc.Operations().Respond(t.Context(), task.ID, "confirm-1", DecisionConfirm))
	require.NoError(t, f.svc.Operations().Respond(t.Context(), task.ID, "confirm-1", DecisionConfirm))

	assert.Equal(t, 1, f.appliedCount())
	outcome, complete := f.finalOutcome(t, task.ID)
	assert.False(t, complete.IsError())
	assert.True(t, outcome.GetApplied())
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
	assert.Equal(t, []string{"Одобрить запрос «Открыть гермодверь»", "Гермодверь Убежища 76: Заперта → Открыта"}, outcome.GetEffects())

	requests := f.sink.events(recordRequest)
	confirmations := f.sink.events(recordConfirmation)
	outcomes := f.sink.events(recordOutcome)
	require.Len(t, requests, 1)
	require.Len(t, confirmations, 1)
	require.Len(t, outcomes, 1)
	correlationID := outcome.GetCorrelationId()
	assert.Equal(t, correlationID, requests[0].fields["correlation_id"])
	assert.Equal(t, []string{"req-1"}, requests[0].fields["target_ids"])
	assert.Equal(t, map[string]any{
		"source": "claude", "correlation_id": correlationID, "path": "dialog_task", "outcome": "confirmed",
	}, confirmations[0].fields)
	assert.Equal(t, correlationID, outcomes[0].fields["correlation_id"])
	assert.Equal(t, "applied", outcomes[0].fields["outcome"])
}

func TestConfirmationWithAFailingSink(t *testing.T) {
	f := newConfirmFixture(t, false)
	f.svc.log = panickingSink{}
	task := f.startTask(t, dialogTask)

	require.NoError(t, f.svc.Operations().Respond(t.Context(), task.ID, task.Input.Key, DecisionConfirm))

	outcome, complete := f.finalOutcome(t, task.ID)
	assert.False(t, complete.IsError())
	assert.True(t, outcome.GetApplied())
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
	assert.Equal(t, 1, f.appliedCount())
}

// TestConfirmationWhoseApplyPanicsStillEnds covers FR-036: an App call that
// panics once the GM confirms ends the confirmation in one outcome, CONFIRMED
// with nothing applied and INTERNAL, as an App call that returns an internal
// error does. Its task completes, and a later answer gets that outcome at
// once instead of waiting for one that never comes.
func TestConfirmationWhoseApplyPanicsStillEnds(t *testing.T) {
	// Each confirm is the GM's «Подтвердить» of the confirmation id names.
	respond := func(t *testing.T, f *confirmFixture, asked CallResult, _ string) {
		_ = f.svc.Operations().Respond(t.Context(), asked.Task.ID, asked.Task.Input.Key, DecisionConfirm)
	}
	confirmOnCard := func(t *testing.T, f *confirmFixture, _ CallResult, id string) {
		f.svc.DecideConfirmation(t.Context(), id, DecisionConfirm)
	}
	retry := func(t *testing.T, f *confirmFixture, _ CallResult, id string) {
		_, _ = f.svc.CallTool(t.Context(), ToolCall{
			Tool: "perform_live_action", Arguments: json.RawMessage(approveArgs), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: id, Decision: DecisionConfirm},
		})
	}
	tests := map[string]struct {
		capabilities Capabilities
		confirm      func(t *testing.T, f *confirmFixture, asked CallResult, id string)
		// answersAgain is false for the dialog task, which takes one answer.
		answersAgain bool
	}{
		"dialog task":   {capabilities: dialogTask, confirm: respond},
		"overseer card": {capabilities: tasksOnly, confirm: confirmOnCard, answersAgain: true},
		"mrtr":          {capabilities: dialogOnly, confirm: retry, answersAgain: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newConfirmFixture(t, true)
			f.applyPanics = true
			asked := f.call(t, "perform_live_action", approveArgs, tt.capabilities)
			var id string
			switch {
			case asked.InputRequired != nil:
				id = asked.InputRequired.ConfirmationID
			case len(f.cards.last()) == 1:
				id = f.cards.last()[0].ConfirmationID
			}

			answerPromptly(t, "the GM's «Подтвердить»", func() { tt.confirm(t, f, asked, id) })
			if tt.answersAgain {
				answerPromptly(t, "a later answer", func() { tt.confirm(t, f, asked, id) })
			}

			var complete Complete
			if asked.Task != nil {
				_, complete = f.finalOutcome(t, asked.Task.ID)
			} else {
				complete = f.retry(t, id, DecisionConfirm)
			}
			outcome := outcomeOf(t, complete.Result)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
			assert.False(t, outcome.GetApplied())
			require.True(t, complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, complete.Error.GetCode())
			assert.NotContains(t, complete.Error.GetMessage(), "unexpectedly", "the panic's text never reaches Claude")
			assert.Empty(t, f.svc.waitingConfirmations())
			assert.Empty(t, f.cards.last())
			assert.Equal(t, []string{"confirmed"}, f.confirmationOutcomes(), "exactly one outcome")
			outcomes := f.sink.events(recordOutcome)
			require.Len(t, outcomes, 1)
			assert.Equal(t, "not_applied", outcomes[0].fields["outcome"])
			assert.Equal(t, "internal", outcomes[0].fields["failure"])
		})
	}
}

// answerPromptly runs answer on its own goroutine and requires that it
// returns within a few seconds without panicking.
func answerPromptly(t *testing.T, what string, answer func()) {
	t.Helper()
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		answer()
	}()
	var panicked any
	returned := false
	select {
	case panicked = <-done:
		returned = true
	case <-time.After(5 * time.Second):
	}
	require.True(t, returned, "%s waits for an outcome that never comes", what)
	require.Nil(t, panicked, "%s panicked", what)
}

// confirmationOfTask returns the confirmation whose task is taskID, or nil.
func (f *confirmFixture) confirmationOfTask(taskID string) *pendingConfirmation {
	f.svc.confirm.mu.Lock()
	defer f.svc.confirm.mu.Unlock()
	for _, p := range f.svc.confirm.entries {
		if p.taskID == taskID {
			return p
		}
	}
	return nil
}

// TestConfirmationSettlingSurvivesAPanic covers FR-036: once an answer, the
// expiry, a poll gap, or a published state wins a confirmation, settling it
// ends it in one outcome even when a step of settling panics: re-checking the
// guard, building the result of an outcome that applied nothing, or
// publishing the cards. A panic before the outcome is recorded ends the
// confirmation with that outcome, nothing applied, and INTERNAL without the
// panic's text; one after it loses only the step that panicked. Either way
// the task completes, a later answer returns at once, and the panic never
// reaches the goroutine that settled, which may be the state delivery or a
// timer, so the application survives.
func TestConfirmationSettlingSurvivesAPanic(t *testing.T) {
	type settle func(t *testing.T, f *confirmFixture, task Task, p *pendingConfirmation)
	respond := func(t *testing.T, f *confirmFixture, task Task, _ *pendingConfirmation) {
		_ = f.svc.Operations().Respond(t.Context(), task.ID, task.Input.Key, DecisionConfirm)
	}
	respondStale := func(t *testing.T, f *confirmFixture, task Task, p *pendingConfirmation) {
		f.overseer.set(resolveRequest(guardSnapshot()))
		respond(t, f, task, p)
	}
	onCard := func(t *testing.T, f *confirmFixture, _ Task, p *pendingConfirmation) {
		f.svc.DecideConfirmation(t.Context(), p.id, DecisionConfirm)
	}
	publish := func(change func(Snapshot) Snapshot) settle {
		return func(_ *testing.T, f *confirmFixture, _ Task, _ *pendingConfirmation) {
			changed := change(guardSnapshot())
			f.overseer.set(changed)
			f.svc.OnState(changed)
		}
	}
	after := func(d time.Duration) settle {
		return func(_ *testing.T, f *confirmFixture, _ Task, _ *pendingConfirmation) { f.clock.Advance(d) }
	}
	guard := func(f *confirmFixture) { f.guardPanics.Store(true) }
	unapplied := func(f *confirmFixture) { f.unappliedPanics.Store(true) }
	cards := func(f *confirmFixture) { f.cards.panics.Store(true) }
	state := func(f *confirmFixture) { f.overseer.snapshotPanics.Store(true) }

	const (
		confirmed = agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED
		stale     = agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE
		withdrawn = agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN
		expired   = agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_EXPIRED
	)
	tests := map[string]struct {
		capabilities Capabilities
		arm          func(*confirmFixture)
		settle       settle
		want         agentv1.ConfirmationOutcome
		// internal is set when the panic came before the outcome was
		// recorded; applied when the App call applied.
		internal, applied bool
	}{
		"dialog task: the guard panics on «Подтвердить»": {
			capabilities: dialogTask, arm: guard, settle: respond, want: confirmed, internal: true,
		},
		"dialog task: the unapplied result panics on a stale «Подтвердить»": {
			capabilities: dialogTask, arm: unapplied, settle: respondStale, want: stale, internal: true,
		},
		"dialog task: the guard panics on a poll gap": {
			capabilities: dialogTask, arm: guard, settle: after(pollGap), want: withdrawn, internal: true,
		},
		"dialog task: the unapplied result panics on a poll gap": {
			capabilities: dialogTask, arm: unapplied, settle: after(pollGap), want: withdrawn, internal: true,
		},
		"card: the guard panics on «Подтвердить»": {
			capabilities: tasksOnly, arm: guard, settle: onCard, want: confirmed, internal: true,
		},
		"card: the guard panics on a published state": {
			capabilities: tasksOnly, arm: guard, settle: publish(navigate), want: withdrawn, internal: true,
		},
		"card: the unapplied result panics on a withdrawal": {
			capabilities: tasksOnly, arm: unapplied, settle: publish(resolveRequest), want: withdrawn, internal: true,
		},
		"card: publishing the cards panics on «Подтвердить»": {
			capabilities: tasksOnly, arm: cards, settle: onCard, want: confirmed, applied: true,
		},
		"card: publishing the cards panics on expiry": {
			capabilities: tasksOnly, arm: cards, settle: after(confirmationLifetime), want: expired,
		},
		"card: the guard panics on expiry": {
			capabilities: tasksOnly, arm: guard, settle: after(confirmationLifetime), want: expired,
		},
		// The state is read for the result's revisions and the record's.
		"card: reading the state panics on expiry": {
			capabilities: tasksOnly, arm: state, settle: after(confirmationLifetime), want: expired, internal: true,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newConfirmFixture(t, true)
			task := f.startTask(t, tt.capabilities)
			p := f.confirmationOfTask(task.ID)
			require.NotNil(t, p)
			tt.arm(f)

			answerPromptly(t, "settling", func() { tt.settle(t, f, task, p) })
			f.overseer.snapshotPanics.Store(false)

			outcome, complete := f.finalOutcome(t, task.ID)
			assert.Equal(t, tt.want, outcome.GetConfirmation())
			assert.Equal(t, tt.applied, outcome.GetApplied())
			if tt.internal {
				require.True(t, complete.IsError())
				assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, complete.Error.GetCode())
				assert.NotContains(t, complete.Error.GetMessage(), "unexpectedly", "the panic's text never reaches Claude")
				assert.Equal(t, outcome.GetCorrelationId(), p.correlationID)
				assert.NotEmpty(t, outcome.GetEffects(), "the outcome keeps what the GM was asked")
			}
			answerPromptly(t, "a later answer", func() {
				later, decided := f.svc.decide(t.Context(), p, DecisionConfirm)
				assert.False(t, decided)
				assert.Equal(t, tt.want, outcomeOf(t, later.Result).GetConfirmation())
			})
			assert.Empty(t, f.svc.waitingConfirmations())
			if tt.capabilities == tasksOnly && !f.cards.panics.Load() {
				assert.Empty(t, f.cards.last(), "the ended card disappears")
			}
			wantApplies := 0
			if tt.applied {
				wantApplies = 1
			}
			assert.Equal(t, wantApplies, f.appliedCount())

			assert.Equal(t, []string{enumName(tt.want, "CONFIRMATION_OUTCOME_")}, f.confirmationOutcomes(), "exactly one outcome")
			outcomes := f.sink.events(recordOutcome)
			require.Len(t, outcomes, 1)
			assert.Equal(t, p.correlationID, outcomes[0].fields["correlation_id"])
			if tt.internal {
				assert.Equal(t, "internal", outcomes[0].fields["failure"])
			}
			encoded := fmt.Sprintf("%v", f.sink.all())
			assert.NotContains(t, encoded, "unexpectedly", "the panic's text never reaches the log")
		})
	}
}

func TestElicitationDecision(t *testing.T) {
	tests := []struct {
		action, decision string
		want             Decision
	}{
		{action: "accept", decision: "confirm", want: DecisionConfirm},
		{action: "accept", decision: "decline", want: DecisionDecline},
		{action: "accept", decision: "", want: DecisionDecline},
		{action: "decline", want: DecisionDecline},
		{action: "cancel", want: DecisionDecline},
		{action: "decline", decision: "confirm", want: DecisionDecline},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, ElicitationDecision(tt.action, tt.decision), "%s/%s", tt.action, tt.decision)
	}
}

func TestConfirmationDeclineAndCancel(t *testing.T) {
	answers := map[string][2]string{
		"accept with decline": {"accept", "decline"},
		"decline":             {"decline", ""},
		"cancel":              {"cancel", ""},
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			f := newConfirmFixture(t, false)
			task := f.startTask(t, dialogTask)

			decision := ElicitationDecision(answer[0], answer[1])
			require.NoError(t, f.svc.Operations().Respond(t.Context(), task.ID, task.Input.Key, decision))

			outcome, complete := f.finalOutcome(t, task.ID)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcome.GetConfirmation())
			assert.False(t, outcome.GetApplied())
			assert.False(t, complete.IsError(), "a GM outcome is not an error")
			assert.Zero(t, f.appliedCount())
			assert.Equal(t, []string{"declined"}, f.confirmationOutcomes())
		})
	}
}

func TestConfirmationExpiresOnTheDialogTask(t *testing.T) {
	f := newConfirmFixture(t, false)
	task := f.startTask(t, dialogTask)

	for range 19 {
		f.clock.Advance(30 * time.Second)
		assert.Equal(t, TaskInputRequired, f.task(t, task.ID).Status)
	}
	f.clock.Advance(30 * time.Second)

	outcome, complete := f.finalOutcome(t, task.ID)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_EXPIRED, outcome.GetConfirmation())
	assert.False(t, complete.IsError())
	require.NoError(t, f.svc.Operations().Respond(t.Context(), task.ID, task.Input.Key, DecisionConfirm))
	assert.Zero(t, f.appliedCount(), "an answer after expiry changes nothing")
	assert.Equal(t, []string{"expired"}, f.confirmationOutcomes())
}

func TestConfirmationExpiresOnTheMRTRPath(t *testing.T) {
	f := newConfirmFixture(t, false)
	result := f.call(t, "perform_live_action", approveArgs, dialogOnly)
	require.NotNil(t, result.InputRequired)
	input := *result.InputRequired
	assert.Regexp(t, `^c_[a-z2-7]{26}$`, input.ConfirmationID)
	assert.Equal(t, "confirm-1", input.InputKey)
	assert.Equal(t, "perform_live_action", input.Tool)
	assert.Equal(t, f.clock.Now().Add(10*time.Minute), input.ExpiresAt)
	assert.Contains(t, input.Message, "Подтверждение действует до 21:42.")
	assert.Len(t, input.ArgumentsDigest, 64)

	f.clock.Advance(10*time.Minute - time.Second)
	assert.Empty(t, f.confirmationOutcomes(), "the MRTR path has no poll check")
	f.clock.Advance(time.Second)
	assert.Equal(t, []string{"expired"}, f.confirmationOutcomes())

	late := f.retry(t, input.ConfirmationID, DecisionConfirm)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_EXPIRED, outcomeOf(t, late.Result).GetConfirmation())
	assert.Zero(t, f.appliedCount())
}

func TestConfirmationDialogTaskPollGap(t *testing.T) {
	t.Run("polling keeps it waiting", func(t *testing.T) {
		f := newConfirmFixture(t, false)
		task := f.startTask(t, dialogTask)
		for range 8 {
			f.clock.Advance(59 * time.Second)
			assert.Equal(t, TaskInputRequired, f.task(t, task.ID).Status)
		}
		assert.Empty(t, f.confirmationOutcomes())
	})

	t.Run("60 s without a poll withdraws it", func(t *testing.T) {
		f := newConfirmFixture(t, false)
		task := f.startTask(t, dialogTask)
		f.clock.Advance(60 * time.Second)

		outcome, complete := f.finalOutcome(t, task.ID)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
		assert.False(t, complete.IsError())
		assert.Zero(t, f.appliedCount())
	})
}

func TestConfirmationWithdrawnWhenThePublishedStateBreaksTheGuard(t *testing.T) {
	f := newConfirmFixture(t, false)
	task := f.startTask(t, dialogTask)

	f.svc.OnState(hackMove(navigate(guardSnapshot())))
	assert.Equal(t, TaskInputRequired, f.task(t, task.ID).Status, "player moves leave it waiting")

	f.svc.OnState(resolveRequest(guardSnapshot()))

	outcome, complete := f.finalOutcome(t, task.ID)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
	assert.False(t, complete.IsError())
	require.NoError(t, f.svc.Operations().Respond(t.Context(), task.ID, task.Input.Key, DecisionConfirm))
	assert.Zero(t, f.appliedCount())
	assert.Equal(t, []string{"withdrawn"}, f.confirmationOutcomes())
}

// TestConfirmationWithdrawnWhenTheStateChangesWhileItRegisters covers
// FR-037: a state change published between the guard check and the
// registration of a confirmation reaches no waiting confirmation. The
// confirmation checks its guard again once registered and is withdrawn, so
// the GM is never left a request that no longer waits.
func TestConfirmationWithdrawnWhenTheStateChangesWhileItRegisters(t *testing.T) {
	for name, capabilities := range map[string]Capabilities{"dialog task": dialogTask, "overseer card": tasksOnly, "mrtr": dialogOnly} {
		t.Run(name, func(t *testing.T) {
			f := newConfirmFixture(t, true)
			f.asked = func() {
				// The next Snapshot is the guard check before asking.
				f.overseer.changeAfterNextSnapshot(func() {
					resolved := resolveRequest(guardSnapshot())
					f.overseer.set(resolved)
					f.svc.OnState(resolved)
				})
			}

			result := f.call(t, "perform_live_action", approveArgs, capabilities)

			require.NotNil(t, result.Complete, "the confirmation ends before the GM is asked")
			outcome := outcomeOf(t, result.Complete.Result)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, outcome.GetError().GetCode(), "the withdrawal names the change")
			assert.False(t, result.Complete.IsError())
			assert.Equal(t, []string{"withdrawn"}, f.confirmationOutcomes())
			assert.Empty(t, f.svc.waitingConfirmations())
			assert.Empty(t, f.cards.last(), "no card is left waiting")
			assert.Zero(t, f.appliedCount())
		})
	}
}

func TestConfirmationStaleAtApply(t *testing.T) {
	f := newConfirmFixture(t, false)
	task := f.startTask(t, dialogTask)
	f.overseer.set(resolveRequest(guardSnapshot())) // no publication reached OnState yet

	require.NoError(t, f.svc.Operations().Respond(t.Context(), task.ID, task.Input.Key, DecisionConfirm))

	outcome, complete := f.finalOutcome(t, task.ID)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcome.GetConfirmation())
	assert.False(t, outcome.GetApplied())
	assert.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
	assert.Zero(t, f.appliedCount(), "App is never called under a failed guard")
	assert.Equal(t, "stale", f.sink.events(recordOutcome)[0].fields["failure"])
}

func TestConfirmationStaleBeforeAsking(t *testing.T) {
	f := newConfirmFixture(t, false)
	f.overseer.set(resolveRequest(guardSnapshot()))

	result := f.call(t, "perform_live_action", approveArgs, dialogTask)

	require.NotNil(t, result.Complete, "a stale call never asks")
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, result.Complete.Error.GetCode())
	assert.Empty(t, f.confirmationOutcomes())
}

func TestConfirmationAppRefusalAfterConfirm(t *testing.T) {
	tests := map[string]struct {
		code    agentv1.AgentErrorCode
		outcome agentv1.ConfirmationOutcome
	}{
		"validation rejects": {
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, outcome: agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED,
		},
		"App reports staleness": {
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, outcome: agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newConfirmFixture(t, false)
			f.applyErr = Errorf(tt.code, "Смотритель отказал")
			task := f.startTask(t, dialogTask)

			require.NoError(t, f.svc.Operations().Respond(t.Context(), task.ID, task.Input.Key, DecisionConfirm))

			outcome, complete := f.finalOutcome(t, task.ID)
			assert.Equal(t, 1, f.appliedCount())
			assert.Equal(t, tt.outcome, outcome.GetConfirmation())
			assert.False(t, outcome.GetApplied())
			assert.True(t, complete.IsError())
			assert.Equal(t, tt.code, outcome.GetError().GetCode())
		})
	}
}

func TestConfirmationLateAnswers(t *testing.T) {
	t.Run("Overseer card", func(t *testing.T) {
		f := newConfirmFixture(t, true)
		f.startTask(t, tasksOnly)
		cards := f.cards.last()
		require.Len(t, cards, 1)
		id := cards[0].ConfirmationID

		outcome, ok := f.svc.DecideConfirmation(t.Context(), id, DecisionDecline)
		assert.True(t, ok)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcome)

		outcome, ok = f.svc.DecideConfirmation(t.Context(), id, DecisionConfirm)
		assert.False(t, ok)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcome, "the stored outcome")
		assert.Zero(t, f.appliedCount())

		outcome, ok = f.svc.DecideConfirmation(t.Context(), "c_unknown", DecisionConfirm)
		assert.False(t, ok)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, outcome)
	})

	t.Run("MRTR retry", func(t *testing.T) {
		f := newConfirmFixture(t, false)
		result := f.call(t, "perform_live_action", approveArgs, dialogOnly)
		require.NotNil(t, result.InputRequired)
		id := result.InputRequired.ConfirmationID

		first := f.retry(t, id, DecisionConfirm)
		second := f.retry(t, id, DecisionDecline)

		assert.Equal(t, 1, f.appliedCount())
		assert.True(t, outcomeOf(t, first.Result).GetApplied())
		assert.Same(t, first.Result, second.Result, "a late answer gets the stored result")
		assert.Equal(t, []string{"confirmed"}, f.confirmationOutcomes())
	})
}

func TestConfirmationMRTRContinuationMustMatch(t *testing.T) {
	f := newConfirmFixture(t, false)
	result := f.call(t, "perform_live_action", approveArgs, dialogOnly)
	require.NotNil(t, result.InputRequired)
	id := result.InputRequired.ConfirmationID
	f.register(t, "change_character", f.handle)

	tests := map[string]ToolCall{
		"unknown confirmation": {Tool: "perform_live_action", Arguments: json.RawMessage(approveArgs),
			Continuation: &Continuation{ConfirmationID: "c_unknown", Decision: DecisionConfirm}},
		"other arguments": {Tool: "perform_live_action",
			Arguments:    json.RawMessage(`{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_REJECT"}}`),
			Continuation: &Continuation{ConfirmationID: id, Decision: DecisionConfirm}},
		"other tool": {Tool: "change_character", Arguments: json.RawMessage(approveArgs),
			Continuation: &Continuation{ConfirmationID: id, Decision: DecisionConfirm}},
		"malformed arguments": {Tool: "perform_live_action", Arguments: json.RawMessage(`{"x":1}`),
			Continuation: &Continuation{ConfirmationID: id, Decision: DecisionConfirm}},
	}
	for name, call := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := f.svc.CallTool(t.Context(), call)
			assert.ErrorIs(t, err, ErrInvalidContinuation)
		})
	}
	assert.Zero(t, f.appliedCount())
}

func TestConfirmationOverseerCard(t *testing.T) {
	f := newConfirmFixture(t, true)

	task := f.startTask(t, tasksOnly)

	assert.Equal(t, TaskWorking, task.Status)
	assert.Equal(t, "Ожидает подтверждения мастера в Overseer", task.StatusMessage)
	assert.Nil(t, task.Input)
	cards := f.cards.last()
	require.Len(t, cards, 1)
	assert.Equal(t, f.clock.Now(), cards[0].CreatedAt)
	assert.Equal(t, "Claude просит подтвердить", cards[0].Description.GetTitle())
	assert.Equal(t, "2026-11-30T21:42:00Z", cards[0].Description.GetExpiresAt())

	f.clock.Advance(5 * time.Minute)
	assert.Equal(t, TaskWorking, f.task(t, task.ID).Status, "the card path has no poll gap")

	outcome, ok := f.svc.DecideConfirmation(t.Context(), cards[0].ConfirmationID, DecisionConfirm)
	assert.True(t, ok)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
	assert.Empty(t, f.cards.last(), "the card disappears")
	final, _ := f.finalOutcome(t, task.ID)
	assert.True(t, final.GetApplied())
	assert.Equal(t, 1, f.appliedCount())
	assert.Equal(t, "overseer_card", f.sink.events(recordConfirmation)[0].fields["path"])
}

func TestConfirmationCardDecisionIgnoresOtherPaths(t *testing.T) {
	f := newConfirmFixture(t, true)
	result := f.call(t, "perform_live_action", approveArgs, dialogOnly)
	require.NotNil(t, result.InputRequired)

	_, ok := f.svc.DecideConfirmation(t.Context(), result.InputRequired.ConfirmationID, DecisionConfirm)

	assert.False(t, ok)
	assert.Zero(t, f.appliedCount())
}

func TestConfirmationUnsupported(t *testing.T) {
	tests := map[string]struct {
		withCards    bool
		capabilities Capabilities
	}{
		"tasks without dialogs and no card sink": {capabilities: tasksOnly},
		"neither tasks nor dialogs":              {withCards: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newConfirmFixture(t, tt.withCards)

			result := f.call(t, "perform_live_action", approveArgs, tt.capabilities)

			require.NotNil(t, result.Complete)
			assert.True(t, result.Complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_CONFIRMATION_UNSUPPORTED, result.Complete.Error.GetCode())
			assert.NotEmpty(t, result.Complete.Error.GetMessage())
			assert.False(t, outcomeOf(t, result.Complete.Result).GetApplied())
			assert.Zero(t, f.appliedCount())
			assert.Equal(t, "confirmation_unsupported", f.sink.events(recordOutcome)[0].fields["failure"])
		})
	}
}

func TestConfirmationTaskCancelWithdraws(t *testing.T) {
	f := newConfirmFixture(t, false)
	task := f.startTask(t, dialogTask)

	require.NoError(t, f.svc.Operations().Cancel(task.ID))

	cancelled := f.task(t, task.ID)
	assert.Equal(t, TaskCancelled, cancelled.Status)
	assert.Equal(t, "Подтверждение отозвано", cancelled.StatusMessage)
	assert.Equal(t, []string{"withdrawn"}, f.confirmationOutcomes())
	require.NoError(t, f.svc.Operations().Respond(t.Context(), task.ID, task.Input.Key, DecisionConfirm))
	assert.Zero(t, f.appliedCount())
}

// TestConfirmationTaskCancelLosesToADecisionInProgress covers FR-036: a
// tasks/cancel that arrives while the GM's «Подтвердить» is applying finds
// the confirmation decided. The task then completes with the decision's
// result instead of reading cancelled while the change reaches the players.
func TestConfirmationTaskCancelLosesToADecisionInProgress(t *testing.T) {
	tests := map[string]struct {
		capabilities Capabilities
		decide       func(t *testing.T, f *confirmFixture, task Task)
	}{
		"dialog task answered by tasks/update": {
			capabilities: dialogTask,
			decide: func(t *testing.T, f *confirmFixture, task Task) {
				assert.NoError(t, f.svc.Operations().Respond(context.WithoutCancel(t.Context()), task.ID, task.Input.Key, DecisionConfirm))
			},
		},
		"overseer card": {
			capabilities: tasksOnly,
			decide: func(t *testing.T, f *confirmFixture, _ Task) {
				f.svc.DecideConfirmation(context.WithoutCancel(t.Context()), f.cards.last()[0].ConfirmationID, DecisionConfirm)
			},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newConfirmFixture(t, true)
			task := f.startTask(t, tt.capabilities)
			applying, release := f.holdApply(t)
			decided := make(chan struct{})
			go func() {
				defer close(decided)
				tt.decide(t, f, task)
			}()
			<-applying

			require.NoError(t, f.svc.Operations().Cancel(task.ID))
			release()
			<-decided

			outcome, complete := f.finalOutcome(t, task.ID)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
			assert.True(t, outcome.GetApplied())
			assert.False(t, complete.IsError())
			assert.Equal(t, 1, f.appliedCount())
			assert.Equal(t, []string{"confirmed"}, f.confirmationOutcomes(), "exactly one outcome, the decision's")
		})
	}
}

func TestConfirmationWithdrawAllAndClearAll(t *testing.T) {
	f := newConfirmFixture(t, true)
	dialog := f.startTask(t, dialogTask)
	card := f.startTask(t, tasksOnly)
	cards := f.cards.last()
	require.Len(t, cards, 1)
	mrtr := f.call(t, "perform_live_action", approveArgs, dialogOnly)
	require.NotNil(t, mrtr.InputRequired)

	f.svc.WithdrawAll()
	f.svc.Operations().ClearAll()

	assert.Equal(t, []string{"withdrawn", "withdrawn", "withdrawn"}, f.confirmationOutcomes())
	assert.Empty(t, f.cards.last())
	for _, id := range []string{dialog.ID, card.ID} {
		_, err := f.svc.Operations().Get(id)
		assert.ErrorIs(t, err, ErrUnknownTask)
	}
	// FR-007: every confirmation from before the stop is unknown afterwards,
	// not answered with its stored outcome.
	_, err := f.svc.CallTool(t.Context(), ToolCall{
		Tool: "perform_live_action", Arguments: json.RawMessage(approveArgs), Capabilities: dialogOnly,
		Continuation: &Continuation{ConfirmationID: mrtr.InputRequired.ConfirmationID, Decision: DecisionConfirm},
	})
	assert.ErrorIs(t, err, ErrInvalidContinuation)
	outcomes := f.sink.events(recordOutcome)
	assert.Equal(t, string(RetryUnknownConfirmation), outcomes[len(outcomes)-1].fields["failure"])
	outcome, ok := f.svc.DecideConfirmation(t.Context(), cards[0].ConfirmationID, DecisionConfirm)
	assert.False(t, ok)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, outcome)
	assert.Zero(t, f.appliedCount())
}

// TestCallAdmittedBeforeAStopRegistersNothingAfterIt covers T120 for a
// request admitted just before access stopped that reaches the store only
// after the stop ended its context and cleared the store: it leaves no
// waiting confirmation, card, or task behind.
func TestCallAdmittedBeforeAStopRegistersNothingAfterIt(t *testing.T) {
	stopped := func(t *testing.T, f *confirmFixture) context.Context {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		// The stop ends the request contexts first and then clears.
		cancel()
		f.svc.WithdrawAll()
		f.svc.Operations().ClearAll()
		return ctx
	}
	for name, capabilities := range map[string]Capabilities{"dialog task": dialogTask, "overseer card": tasksOnly, "mrtr": dialogOnly} {
		t.Run(name, func(t *testing.T) {
			f := newConfirmFixture(t, true)
			ctx := stopped(t, f)

			result, err := f.svc.CallTool(ctx, ToolCall{
				Tool: "perform_live_action", Arguments: json.RawMessage(approveArgs), Capabilities: capabilities,
			})

			require.NoError(t, err)
			require.NotNil(t, result.Complete, "neither a task nor a dialog")
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcomeOf(t, result.Complete.Result).GetConfirmation())
			assert.Empty(t, f.svc.waitingConfirmations())
			assert.Empty(t, f.cards.last())
			assert.Zero(t, f.appliedCount())
		})
	}
	t.Run("long operation", func(t *testing.T) {
		f := newConfirmFixture(t, false)
		f.register(t, "wait_for_game_event", func(context.Context, *Call) (Reply, error) {
			return LongRunning(LongOperation{Kind: OperationEventWait, Run: func(ctx context.Context, _ <-chan struct{}) (proto.Message, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}}), nil
		})
		ctx := stopped(t, f)

		result, err := f.svc.CallTool(ctx, ToolCall{Tool: "wait_for_game_event", Arguments: json.RawMessage(`{}`), Capabilities: tasksOnly})

		require.NoError(t, err)
		assert.Nil(t, result.Task, "no task is created after the clear")
		assert.NotNil(t, result.Complete)
	})
}

func TestConfirmationClearAllAloneWithdrawsTaskConfirmations(t *testing.T) {
	f := newConfirmFixture(t, false)
	f.startTask(t, dialogTask)

	f.svc.Operations().ClearAll()

	assert.Equal(t, []string{"withdrawn"}, f.confirmationOutcomes())
}

func TestConfirmationRacingAnswersApplyAtMostOnce(t *testing.T) {
	for range 50 {
		f := newConfirmFixture(t, true)
		dialog := f.startTask(t, dialogTask)
		cardTask := f.startTask(t, tasksOnly)
		card := f.cards.last()[0].ConfirmationID

		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 3 {
			wg.Go(func() {
				<-start
				_ = f.svc.Operations().Respond(t.Context(), dialog.ID, dialog.Input.Key, DecisionConfirm)
			})
			wg.Go(func() {
				<-start
				f.svc.DecideConfirmation(t.Context(), card, DecisionConfirm)
			})
			wg.Go(func() {
				<-start
				_ = f.svc.Operations().Cancel(dialog.ID)
				_ = f.svc.Operations().Cancel(cardTask.ID)
			})
		}
		wg.Go(func() {
			<-start
			f.svc.WithdrawAll()
		})
		wg.Go(func() {
			<-start
			f.svc.OnState(resolveRequest(guardSnapshot()))
		})
		close(start)
		wg.Wait()

		for _, id := range []string{dialog.ID, cardTask.ID} {
			assertRacedTaskOutcome(t, f, id)
		}
		outcomes := f.confirmationOutcomes()
		assert.Len(t, outcomes, 2, "exactly one outcome per confirmation")
		confirmed := 0
		for _, outcome := range outcomes {
			if outcome == "confirmed" {
				confirmed++
			}
		}
		assert.Equal(t, confirmed, f.appliedCount(), "each confirmed confirmation applies once, the others never")
	}
}

// assertRacedTaskOutcome checks the task id after racing answers: a
// cancelled task's confirmation was withdrawn, and any other task reports
// its confirmation's outcome, applied exactly when it was confirmed.
func assertRacedTaskOutcome(t *testing.T, f *confirmFixture, id string) {
	t.Helper()
	task := f.task(t, id)
	if task.Status == TaskCancelled {
		// tasks/cancel won: nothing applied for this confirmation.
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, f.outcomeOfTask(id),
			"a task reads cancelled only when its confirmation was withdrawn")
		return
	}
	outcome, _ := f.finalOutcome(t, id)
	assert.Equal(t, outcome.GetConfirmation(), f.outcomeOfTask(id), "the task reports the confirmation's outcome")
	switch outcome.GetConfirmation() {
	case agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED:
		assert.True(t, outcome.GetApplied())
	case agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN:
		assert.False(t, outcome.GetApplied())
	default:
		t.Fatalf("unexpected outcome %s", outcome.GetConfirmation())
	}
}

// TestUnappliedResultsDescribeOneMoment covers FR-019 and US4/AC4: the result
// of an outcome that applied nothing carries the revisions of the snapshot
// its payload was built from, never of a later one, so Claude cannot pair
// old changed items with newer revisions.
func TestUnappliedResultsDescribeOneMoment(t *testing.T) {
	h := newServiceHarness(t)
	tool, ok := lookupTool("replace_terminal_groups")
	require.True(t, ok)
	moment := Snapshot{SessionRevision: 7, AuthoringRevision: 3, Session: &domain.Session{Version: 1, Name: "Убежище"}}
	later := moment
	later.SessionRevision, later.AuthoringRevision = 8, 4
	h.overseer.set(later)

	withHook := Confirmation{Unapplied: func(current Snapshot) proto.Message {
		return &agentv1.TerminalGroupsResult{}
	}}
	for name, c := range map[string]Confirmation{"with an Unapplied hook": withHook, "without one": {}} {
		t.Run(name, func(t *testing.T) {
			result := h.svc.unappliedFor(tool, c, moment)
			groups, ok := result.(*agentv1.TerminalGroupsResult)
			require.True(t, ok, "result = %T", result)
			assert.Equal(t, uint64(7), groups.GetRevisions().GetSessionRevision())
			assert.Equal(t, uint64(3), groups.GetRevisions().GetAuthoringRevision())
		})
	}
}

// TestAppStaleAtConfirmDescribesOneMoment covers T133 (FR-019): when the App
// call of a confirmed action answers STALE, the refusal is rebuilt from the
// same snapshot as the result's revisions, so its changed items and the
// revisions describe one moment.
func TestAppStaleAtConfirmDescribesOneMoment(t *testing.T) {
	h := newServiceHarness(t)
	asked := Snapshot{SessionRevision: 7, Session: &domain.Session{Version: 1, Name: "Убежище"}}
	h.overseer.set(asked)
	fresh := asked
	fresh.SessionRevision = 9
	h.register(t, "replace_terminal_groups", func(context.Context, *Call) (Reply, error) {
		return NeedConfirmation(Confirmation{
			Headline: "Заменить группы терминалов",
			Guard:    GroupsGuard(asked.Document, asked.SessionRevision),
			Apply: func(context.Context, Snapshot) (proto.Message, error) {
				// App refused: the session moved on while the GM decided.
				h.overseer.set(fresh)
				return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, "ответ App о ревизии 8")
			},
			Stale: func(current Snapshot) error {
				return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, "текущая ревизия сессии %d", current.SessionRevision)
			},
		}), nil
	})

	_, complete := h.confirmCall(t, "replace_terminal_groups", `{"basedOnSessionRevision":"7"}`, DecisionConfirm)

	result, ok := complete.Result.(*agentv1.TerminalGroupsResult)
	require.True(t, ok, "result = %T", complete.Result)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, result.GetOutcome().GetConfirmation())
	assert.Equal(t, uint64(9), result.GetRevisions().GetSessionRevision())
	assert.Contains(t, complete.Error.GetMessage(), "текущая ревизия сессии 9", "the refusal describes the same moment as the revisions")
}

// TestAppStaleAtConfirmKeepsItsOwnReasonWhileTheGuardHolds covers the other
// half of T133: when the App answers STALE for a reason the action's guard
// does not watch (the guard still holds), its own reason stands rather than
// the guard's refusal, which would name the wrong cause.
func TestAppStaleAtConfirmKeepsItsOwnReasonWhileTheGuardHolds(t *testing.T) {
	h := newServiceHarness(t)
	asked := Snapshot{SessionRevision: 7, Session: &domain.Session{Version: 1, Name: "Убежище"}}
	h.overseer.set(asked)
	h.register(t, "replace_terminal_groups", func(context.Context, *Call) (Reply, error) {
		return NeedConfirmation(Confirmation{
			Headline: "Заменить группы терминалов",
			Guard:    GroupsGuard(asked.Document, asked.SessionRevision),
			Apply: func(context.Context, Snapshot) (proto.Message, error) {
				return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, "собственная причина App")
			},
			Stale: func(Snapshot) error {
				return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, "сессия изменилась")
			},
		}), nil
	})

	_, complete := h.confirmCall(t, "replace_terminal_groups", `{"basedOnSessionRevision":"7"}`, DecisionConfirm)

	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
	assert.Equal(t, "собственная причина App", complete.Error.GetMessage(), "the App's own reason stands")
}
