package agent

import (
	"context"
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

func newTestOperations() (*Operations, *fakeClock) {
	clock := newFakeClock()
	return newOperations(clock, &fakeRandom{}), clock
}

func passThrough(msg proto.Message, err error) Complete {
	return Complete{Result: msg, Error: resolveError(msg, err)}
}

// blockingWait is an event wait that ends only when its context ends, and
// reports that it did on stopped.
func blockingWait(limit time.Duration, stopped chan<- struct{}) LongOperation {
	return LongOperation{
		Kind:  OperationEventWait,
		Limit: limit,
		Run: func(ctx context.Context, _ <-chan struct{}) (proto.Message, error) {
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		},
	}
}

func TestOperationsTaskLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ops, clock := newTestOperations()
		release := make(chan struct{})
		want := &agentv1.GameEventResult{Matched: true, Kind: agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION}
		op := LongOperation{
			Kind:  OperationEventWait,
			Limit: 10 * time.Minute,
			Run: func(context.Context, <-chan struct{}) (proto.Message, error) {
				<-release
				return want, nil
			},
		}

		created, err := ops.start(t.Context(), ops.currentGeneration(), op, passThrough)
		require.NoError(t, err)
		assert.Regexp(t, `^t_[a-z2-7]{26}$`, created.ID)
		assert.Equal(t, OperationEventWait, created.Kind)
		assert.Equal(t, TaskWorking, created.Status)
		assert.Equal(t, "Ждёт события в игре", created.StatusMessage)
		assert.Equal(t, time.Second, created.PollInterval)
		assert.Equal(t, 70*time.Minute, created.TTL)
		assert.Equal(t, clock.Now(), created.CreatedAt)

		clock.Advance(5 * time.Second)
		close(release)
		synctest.Wait()

		task, err := ops.Get(created.ID)
		require.NoError(t, err)
		assert.Equal(t, TaskCompleted, task.Status)
		require.NotNil(t, task.Result)
		assert.Empty(t, cmp.Diff(want, task.Result.Result, protocmp.Transform()))
		assert.Equal(t, clock.Now(), task.LastUpdatedAt)
	})
}

func TestOperationsSessionCheckTiming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ops, clock := newTestOperations()
		stopped := make(chan struct{})
		op := LongOperation{
			Kind: OperationSessionCheck,
			Run: func(ctx context.Context, timedOut <-chan struct{}) (proto.Message, error) {
				assert.Nil(t, timedOut, "a session check has no limit")
				<-ctx.Done()
				close(stopped)
				return nil, ctx.Err()
			},
		}
		created, err := ops.start(t.Context(), ops.currentGeneration(), op, passThrough)
		require.NoError(t, err)
		assert.Equal(t, 2*time.Second, created.PollInterval)
		assert.Equal(t, time.Hour, created.TTL)
		assert.Equal(t, "Проверяет сессию", created.StatusMessage)

		clock.Advance(5 * time.Minute)
		task, err := ops.Get(created.ID)
		require.NoError(t, err)
		assert.Equal(t, TaskWorking, task.Status, "only event waits end on a poll gap")

		require.NoError(t, ops.Cancel(created.ID))
		synctest.Wait()
		<-stopped
	})
}

func TestOperationsEventWaitPollGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ops, clock := newTestOperations()
		stopped := make(chan struct{})
		created, err := ops.start(t.Context(), ops.currentGeneration(), blockingWait(time.Hour, stopped), passThrough)
		require.NoError(t, err)

		clock.Advance(30 * time.Second)
		_, err = ops.Get(created.ID)
		require.NoError(t, err)
		clock.Advance(59 * time.Second)
		task, err := ops.Get(created.ID)
		require.NoError(t, err)
		assert.Equal(t, TaskWorking, task.Status, "each poll restarts the gap")

		clock.Advance(60 * time.Second)
		synctest.Wait()
		<-stopped

		task, err = ops.Get(created.ID)
		require.NoError(t, err)
		assert.Equal(t, TaskCancelled, task.Status)
		assert.NotEmpty(t, task.StatusMessage)
	})
}

func TestOperationsCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ops, _ := newTestOperations()
		stopped := make(chan struct{})
		created, err := ops.start(t.Context(), ops.currentGeneration(), blockingWait(time.Hour, stopped), passThrough)
		require.NoError(t, err)

		require.NoError(t, ops.Cancel(created.ID))
		task, err := ops.Get(created.ID)
		require.NoError(t, err)
		assert.Equal(t, TaskCancelled, task.Status, "cancelled at once")
		synctest.Wait()
		<-stopped

		require.NoError(t, ops.Cancel(created.ID), "cancelling a finished task is acknowledged")
		assert.ErrorIs(t, ops.Cancel("t_unknown"), ErrUnknownTask)
		_, err = ops.Get("t_unknown")
		assert.ErrorIs(t, err, ErrUnknownTask)
	})
}

func TestOperationsClearAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ops, _ := newTestOperations()
		generation := ops.currentGeneration()
		stopped := make(chan struct{})
		running, err := ops.start(t.Context(), generation, blockingWait(time.Hour, stopped), passThrough)
		require.NoError(t, err)
		finished, err := ops.create(t.Context(), opSpec{kind: OperationSessionCheck, generation: generation, ttl: time.Hour})
		require.NoError(t, err)
		ops.complete(finished.ID, Complete{Result: &agentv1.SessionCheckReport{}})

		ops.ClearAll()
		synctest.Wait()
		<-stopped

		for _, id := range []string{running.ID, finished.ID} {
			_, err := ops.Get(id)
			assert.ErrorIs(t, err, ErrUnknownTask)
		}
		_, err = ops.create(t.Context(), opSpec{kind: OperationSessionCheck, generation: generation, ttl: time.Hour})
		assert.ErrorIs(t, err, errCleared, "a call that started before the clear creates nothing")
		_, err = ops.create(t.Context(), opSpec{kind: OperationSessionCheck, generation: ops.currentGeneration(), ttl: time.Hour})
		assert.NoError(t, err)
	})
}

func TestOperationsCancelHookRunsOnClear(t *testing.T) {
	ops, _ := newTestOperations()
	cancelled := 0
	created, err := ops.create(t.Context(), opSpec{
		kind: OperationConfirmation, generation: ops.currentGeneration(), status: TaskInputRequired,
		ttl: confirmationTaskTTL, cancel: func() { cancelled++ },
	})
	require.NoError(t, err)

	ops.ClearAll()
	ops.ClearAll()

	assert.Equal(t, 1, cancelled)
	_, err = ops.Get(created.ID)
	assert.ErrorIs(t, err, ErrUnknownTask)
}

func TestOperationsStoreCap(t *testing.T) {
	ops, clock := newTestOperations()
	generation := ops.currentGeneration()
	var ids []string
	for range maxOperations {
		task, err := ops.create(t.Context(), opSpec{kind: OperationSessionCheck, generation: generation, ttl: time.Hour})
		require.NoError(t, err)
		ids = append(ids, task.ID)
	}

	_, err := ops.create(t.Context(), opSpec{kind: OperationSessionCheck, generation: generation, ttl: time.Hour})
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_OPERATION_LIMIT, agentErrorOf(err).GetCode(),
		"a store full of running tasks refuses")

	ops.complete(ids[7], Complete{})
	ops.complete(ids[3], Complete{})
	_, err = ops.create(t.Context(), opSpec{kind: OperationSessionCheck, generation: generation, ttl: time.Hour})
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_OPERATION_LIMIT, agentErrorOf(err).GetCode(),
		"a store full of tasks within their retention refuses")
	for _, id := range []string{ids[3], ids[7]} {
		_, err := ops.Get(id)
		assert.NoError(t, err, "a finished task is never evicted before its retention ends")
	}

	clock.Advance(finishedRetention)
	_, err = ops.create(t.Context(), opSpec{kind: OperationSessionCheck, generation: generation, ttl: time.Hour})
	require.NoError(t, err, "tasks whose retention ended make room")
	_, err = ops.Get(ids[3])
	assert.ErrorIs(t, err, ErrUnknownTask)
	_, err = ops.Get(ids[0])
	assert.NoError(t, err, "running tasks are never evicted")
}

// A live game waits for events all evening: one wait every few seconds,
// each kept for an hour after it ends. The store never refuses that loop
// and keeps every result of the last hour (FR-039).
func TestOperationsKeepAnHourOfABusyEventLoop(t *testing.T) {
	ops, clock := newTestOperations()
	generation := ops.currentGeneration()
	type finished struct {
		id string
		at time.Time
	}
	var waits []finished
	for index := range 2 * 1200 {
		task, err := ops.create(t.Context(), opSpec{kind: OperationEventWait, generation: generation, ttl: 10*time.Minute + finishedRetention})
		require.NoError(t, err, "wait %d", index)
		ops.complete(task.ID, Complete{})
		waits = append(waits, finished{id: task.ID, at: clock.Now()})
		clock.Advance(3 * time.Second)
	}

	missing := 0
	for _, wait := range waits {
		if clock.Now().Sub(wait.at) >= finishedRetention {
			continue
		}
		if _, err := ops.Get(wait.id); err != nil {
			missing++
		}
	}
	assert.Zero(t, missing, "every result of the last hour is retrievable")
}

func TestOperationsRetention(t *testing.T) {
	ops, clock := newTestOperations()
	generation := ops.currentGeneration()
	wait, err := ops.create(t.Context(), opSpec{kind: OperationEventWait, generation: generation, ttl: 70 * time.Minute})
	require.NoError(t, err)
	check, err := ops.create(t.Context(), opSpec{kind: OperationSessionCheck, generation: generation, ttl: time.Hour})
	require.NoError(t, err)

	clock.Advance(30 * time.Minute)
	ops.complete(wait.ID, Complete{})
	clock.Advance(50 * time.Minute)
	ops.complete(check.ID, Complete{})

	_, err = ops.Get(wait.ID)
	assert.NoError(t, err, "kept for an hour after it finished")
	clock.Advance(10 * time.Minute)
	_, err = ops.Get(wait.ID)
	assert.ErrorIs(t, err, ErrUnknownTask, "gone an hour after it finished")

	clock.Advance(49 * time.Minute)
	_, err = ops.Get(check.ID)
	assert.NoError(t, err, "a session check is kept an hour after completion")
	clock.Advance(time.Minute)
	_, err = ops.Get(check.ID)
	assert.ErrorIs(t, err, ErrUnknownTask)
}

func TestOperationsRespond(t *testing.T) {
	ops, _ := newTestOperations()
	var decisions []Decision
	created, err := ops.create(t.Context(), opSpec{
		kind: OperationConfirmation, generation: ops.currentGeneration(),
		status: TaskInputRequired, input: &TaskInput{Key: "confirm-1", Message: "Claude просит подтвердить"},
		ttl: confirmationTaskTTL, pollInterval: time.Second,
		onInput: func(_ context.Context, decision Decision) { decisions = append(decisions, decision) },
	})
	require.NoError(t, err)
	assert.Equal(t, &TaskInput{Key: "confirm-1", Message: "Claude просит подтвердить"}, created.Input)

	require.NoError(t, ops.Respond(t.Context(), created.ID, "confirm-2", DecisionConfirm))
	assert.Empty(t, decisions, "other keys are ignored")

	require.NoError(t, ops.Respond(t.Context(), created.ID, "confirm-1", DecisionConfirm))
	require.NoError(t, ops.Respond(t.Context(), created.ID, "confirm-1", DecisionDecline))
	assert.Equal(t, []Decision{DecisionConfirm}, decisions, "the key is answered once")

	task, err := ops.Get(created.ID)
	require.NoError(t, err)
	assert.Equal(t, TaskWorking, task.Status)
	assert.Nil(t, task.Input)

	assert.ErrorIs(t, ops.Respond(t.Context(), "t_unknown", "confirm-1", DecisionConfirm), ErrUnknownTask)
}

func TestOperationsFailedOnPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ops, _ := newTestOperations()
		op := LongOperation{
			Kind: OperationSessionCheck,
			Run:  func(context.Context, <-chan struct{}) (proto.Message, error) { panic("broken check") },
		}
		created, err := ops.start(t.Context(), ops.currentGeneration(), op, passThrough)
		require.NoError(t, err)
		synctest.Wait()

		task, err := ops.Get(created.ID)
		require.NoError(t, err)
		assert.Equal(t, TaskFailed, task.Status)
		assert.NotEmpty(t, task.Failure)
	})
}

func TestRunSyncLimits(t *testing.T) {
	tests := map[string]struct {
		kind  OperationKind
		limit time.Duration
		want  time.Duration
	}{
		"an event wait is capped at 50 s":          {kind: OperationEventWait, limit: 10 * time.Minute, want: 50 * time.Second},
		"an event wait without a limit gets 50 s":  {kind: OperationEventWait, want: 50 * time.Second},
		"a shorter event wait keeps its own limit": {kind: OperationEventWait, limit: 10 * time.Second, want: 10 * time.Second},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clock := newFakeClock()
				start := clock.Now()
				var elapsed time.Duration
				done := make(chan struct{})
				op := LongOperation{
					Kind:  tt.kind,
					Limit: tt.limit,
					Run: func(_ context.Context, timedOut <-chan struct{}) (proto.Message, error) {
						<-timedOut
						elapsed = clock.Now().Sub(start)
						return &agentv1.GameEventResult{Message: "ничего не произошло"}, nil
					},
				}
				go func() {
					defer close(done)
					msg, err := runSync(t.Context(), clock, op)
					assert.NoError(t, err)
					assert.Equal(t, "ничего не произошло", msg.(*agentv1.GameEventResult).GetMessage())
				}()
				synctest.Wait()
				clock.Advance(tt.want - time.Second)
				synctest.Wait()
				select {
				case <-done:
					t.Fatal("returned before the limit")
				default:
				}
				clock.Advance(time.Second)
				<-done
				assert.Equal(t, tt.want, elapsed)
			})
		})
	}
}

func TestRunSyncSessionCheckHasNoLimit(t *testing.T) {
	op := LongOperation{
		Kind: OperationSessionCheck,
		Run: func(_ context.Context, timedOut <-chan struct{}) (proto.Message, error) {
			assert.Nil(t, timedOut)
			return &agentv1.SessionCheckReport{}, nil
		},
	}
	msg, err := runSync(t.Context(), newFakeClock(), op)
	require.NoError(t, err)
	assert.Empty(t, cmp.Diff(&agentv1.SessionCheckReport{}, msg, protocmp.Transform()))
}
