package agent

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// startWait starts wait_for_game_event as a client with the tasks
// extension and returns the created task.
func startWait(t *testing.T, h *serviceHarness, request *agentv1.WaitForGameEventRequest) Task {
	t.Helper()
	result := h.call(t, "wait_for_game_event", argsOf(t, request), Capabilities{Tasks: true})
	require.NotNil(t, result.Task, "the wait runs as a task")
	require.Equal(t, OperationEventWait, result.Task.Kind)
	return *result.Task
}

// taskOf lets every goroutine of the bubble settle and then reads task id.
func taskOf(t *testing.T, h *serviceHarness, id string) Task {
	t.Helper()
	synctest.Wait()
	task, err := h.svc.Operations().Get(id)
	require.NoError(t, err)
	return task
}

// eventOf returns the result of the completed wait id.
func eventOf(t *testing.T, h *serviceHarness, id string) *agentv1.GameEventResult {
	t.Helper()
	task := taskOf(t, h, id)
	require.Equal(t, TaskCompleted, task.Status, "status message %q", task.StatusMessage)
	require.NotNil(t, task.Result)
	require.False(t, task.Result.IsError(), "%v", task.Result.Error)
	result, ok := task.Result.Result.(*agentv1.GameEventResult)
	require.True(t, ok)
	return result
}

// waiterCount is how many waits are registered on the history.
func waiterCount(h *serviceHarness) int {
	h.svc.actions.mu.Lock()
	defer h.svc.actions.mu.Unlock()
	return len(h.svc.actions.waiters)
}

func kinds(values ...agentv1.GameEventKind) []agentv1.GameEventKind {
	return values
}

func TestWaitForGameEventEndsOnEachKind(t *testing.T) {
	cases := map[agentv1.GameEventKind]func(t *testing.T, h *serviceHarness){
		agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED: func(t *testing.T, h *serviceHarness) {
			h.publish(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
				state.PendingCommandExecution = evacuationRequest()
			}))
		},
		agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION: func(*testing.T, *serviceHarness) {},
		agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED: func(t *testing.T, h *serviceHarness) {
			h.publish(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
				observer := domain.LogicalSessionID("ls-2")
				state.Broadcast.ControllerSessionID = &observer
			}))
		},
		agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_CONNECTION: func(_ *testing.T, h *serviceHarness) {
			h.svc.OnActivity(activity("player.disconnected", ""))
		},
		agentv1.GameEventKind_GAME_EVENT_KIND_FACILITY_CHANGED: func(t *testing.T, h *serviceHarness) {
			advanced := withCoordination(gameSnapshot(t), func(*domain.MasterCoordinationState) {})
			h.publish(withSession(advanced, func(session *domain.Session) { session.Facility.Revision++ }))
		},
		agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED: func(t *testing.T, h *serviceHarness) {
			h.publish(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) { state.Broadcast = nil }))
		},
	}
	for kind, happen := range cases {
		t.Run(kind.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newGameHarness(t)
				task := startWait(t, h, &agentv1.WaitForGameEventRequest{Kinds: kinds(kind)})
				// A navigation is a player action, and no other kind.
				h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
				if kind != agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION {
					require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status, "a navigation does not end a %s wait", kind)
				}

				happen(t, h)

				result := eventOf(t, h, task.ID)
				assert.True(t, result.GetMatched())
				assert.Equal(t, kind, result.GetKind())
				require.NotNil(t, result.GetSituation(), "the event comes with the situation after it")
				require.NotEmpty(t, result.GetActions(), "the new actions come with the event")
				assert.Equal(t, uint64(1), result.GetActions()[0].GetSequence())
				assert.Zero(t, waiterCount(h), "a finished wait unregisters")
			})
		})
	}
}

func TestWaitForGameEventReportsTheRequestAndItsEffects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED)})

		h.publish(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
			state.PendingCommandExecution = evacuationRequest()
		}))

		result := eventOf(t, h, task.ID)
		require.Len(t, result.GetSituation().GetPending(), 1)
		pending := result.GetSituation().GetPending()[0]
		assert.Equal(t, "Открыть гермодверь и включить сигнал последней эвакуации?",
			pending.GetCommandExecution().GetConfirmationText())
		assert.Contains(t, pending.GetEffects().GetOnApprove(), "Гермодверь Убежища 76: Заперта → Открыта")
		assert.NotEmpty(t, pending.GetEffects().GetOnReject())
	})
}

func TestWaitForGameEventAWaitingDecisionDoesNotEndANewWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		pending := withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
			state.PendingCommandExecution = evacuationRequest()
		})
		h.publish(pending)
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED)})

		h.publish(withCoordination(pending, func(*domain.MasterCoordinationState) {}))
		require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status, "the same request is not new")

		h.publish(withCoordination(pending, func(state *domain.MasterCoordinationState) {
			state.PendingCommandExecution.RequestID = "r-next"
		}))
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED, eventOf(t, h, task.ID).GetKind())
	})
}

func TestWaitForGameEventAfterASequenceWithMatchesEndsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		h.svc.OnActivity(activity("player.connected", ""))
		h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
		h.svc.OnActivity(activity("player.action.outcome", "navigation-entry"))

		task := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION), AfterSequence: new(uint64(1)), BroadcastId: new("b-1"),
		})

		result := eventOf(t, h, task.ID)
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION, result.GetKind())
		assert.Equal(t, []uint64{2, 3}, sequencesOf(result.GetActions()))

		connection := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_CONNECTION), AfterSequence: new(uint64(1)), BroadcastId: new("b-1"),
		})
		assert.Equal(t, TaskWorking, taskOf(t, h, connection.ID).Status, "no connection after sequence 1")

		fresh := startWait(t, h, &agentv1.WaitForGameEventRequest{Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION)})
		assert.Equal(t, TaskWorking, taskOf(t, h, fresh.ID).Status, "without after_sequence only new actions count")

		decision := withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
			state.PendingCommandExecution = evacuationRequest()
		})
		h.publish(decision)
		requested := activity("command.request_received", "state-change")
		requested.RequestID = "r-open"
		requested.NodeID = "n_cmd_open_evacuation"
		h.svc.OnActivity(requested)
		replayed := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED), AfterSequence: new(uint64(3)), BroadcastId: new("b-1"),
		})
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED, eventOf(t, h, replayed.ID).GetKind(),
			"a request after the sequence that still waits for the GM ends the wait at once")
	})
}

// T205 (FR-031, Edge Case «Claude connects in the middle of a broadcast»):
// the coordinator audits only forward transitions, so the history records a
// «НАЗАД» return from the published state, under the request ID the GM
// decides. A wait that catches up from before it ends at once, and the
// history records how the GM decided it.
func TestWaitForGameEventCatchesUpWithAWaitingReturn(t *testing.T) {
	returning := func(t *testing.T) Snapshot {
		return withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
			state.PendingTerminalNavigation = &domain.MasterPendingTerminalNavigation{
				RequestID: "nav-return", BroadcastID: "b-1", Direction: domain.TerminalNavigationReturn,
				SourceTerminalID: "t_demo1", TargetTerminalID: "t_demo2", RouteDepth: 1,
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
		h.svc.OnActivity(activity("player.action.outcome", "navigation-back"))
		h.publish(returning(t))

		task := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED), AfterSequence: new(uint64(1)), BroadcastId: new("b-1"),
		})

		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED, eventOf(t, h, task.ID).GetKind(),
			"a return after the sequence that still waits for the GM ends the wait at once")
		actions := listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions()
		require.Len(t, actions, 3)
		requested := actions[2]
		assert.Equal(t, agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_REQUESTED, requested.GetKind())
		assert.Equal(t, "nav-return", requested.GetRequestId())
		assert.Equal(t, "t_demo1", requested.GetTerminalId())
		assert.Equal(t, "c-1", requested.GetCharacterId(), "the controller asked")
	})

	failedBefore := func(state *domain.MasterCoordinationState) {
		state.TerminalNavigationNotice = &domain.MasterTerminalNavigationNotice{
			Reason: domain.TerminalNavigationNoticeTargetMissing, SourceTerminalID: "t_demo1",
		}
	}
	tests := map[string]struct {
		// before changes the waiting state, after the state that ends it.
		before func(*domain.MasterCoordinationState)
		decide func(*domain.MasterCoordinationState)
		after  func(Snapshot) Snapshot
		// deep puts two points on the «НАЗАД» route instead of one.
		deep    bool
		outcome string
		reason  string
	}{
		// Code review: a failure whose notice is like the last one's is
		// still a failure, and an end the GM did not decide is not a
		// rejection.
		"failed again with the same notice": {
			before: failedBefore, decide: failedBefore, outcome: "failed",
			reason: string(domain.TerminalNavigationNoticeTargetMissing),
		},
		"superseded by a facility replacement": {
			decide: func(*domain.MasterCoordinationState) {},
			after: func(s Snapshot) Snapshot {
				session := domain.CloneSession(*s.Session)
				session.Facility.Revision++
				s.Session = &session
				return s
			},
			outcome: "superseded",
		},
		"superseded when the GM shows the source again": {
			decide:  func(*domain.MasterCoordinationState) {},
			after:   func(s Snapshot) Snapshot { s.ReturnRoute = nil; return s },
			outcome: "superseded",
		},
		"approved": {
			decide: func(state *domain.MasterCoordinationState) {
				target := "t_demo2"
				state.Broadcast.ActiveTerminalID = &target
			},
			after:   func(s Snapshot) Snapshot { s.ReturnRoute = nil; return s },
			outcome: "succeeded",
		},
		// Fifth code review: on a deeper route, the GM showing the target
		// by hand drops the whole route, which an approval does not.
		"superseded when the GM shows the target by hand": {
			decide: func(state *domain.MasterCoordinationState) {
				target := "t_demo2"
				state.Broadcast.ActiveTerminalID = &target
			},
			deep:    true,
			after:   func(s Snapshot) Snapshot { s.ReturnRoute = nil; return s },
			outcome: "superseded",
		},
		"approved on a deeper route": {
			decide: func(state *domain.MasterCoordinationState) {
				target := "t_demo2"
				state.Broadcast.ActiveTerminalID = &target
			},
			deep:    true,
			after:   func(s Snapshot) Snapshot { s.ReturnRoute = []string{"t_demo3"}; return s },
			outcome: "succeeded",
		},
		"rejected": {decide: func(*domain.MasterCoordinationState) {}, outcome: "declined"},
		"superseded by a cleared screen": {
			decide:  func(state *domain.MasterCoordinationState) { state.Broadcast.ActiveTerminalID = nil },
			outcome: "superseded",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newGameHarness(t)
			pending := returning(t)
			pending.ReturnRoute = []string{"t_demo2"}
			if tt.deep {
				pending.ReturnRoute = []string{"t_demo3", "t_demo2"}
			}
			if tt.before != nil {
				pending = withCoordination(pending, tt.before)
			}
			h.publish(pending)

			ended := withCoordination(pending, func(state *domain.MasterCoordinationState) {
				state.PendingTerminalNavigation = nil
				state.TerminalNavigationNotice = nil
				tt.decide(state)
			})
			if tt.after != nil {
				ended = tt.after(ended)
			}
			h.publish(ended)

			actions := listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions()
			require.Len(t, actions, 2)
			decided := actions[1]
			assert.Equal(t, agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_DECIDED, decided.GetKind())
			assert.Equal(t, "nav-return", decided.GetRequestId())
			assert.Equal(t, tt.outcome, decided.GetOutcome())
			assert.Equal(t, tt.reason, decided.GetReason())
		})
	}
}

func TestWaitForGameEventTimeLimitEndsWithNothingHappened(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{TimeoutSeconds: 30})
		assert.Equal(t, 30*time.Second+time.Hour, task.TTL, "the result outlives the limit by an hour")
		synctest.Wait() // the wait arms its limit once it runs

		h.clock.Advance(29 * time.Second)
		require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status)
		h.clock.Advance(time.Second)

		result := eventOf(t, h, task.ID)
		assert.False(t, result.GetMatched())
		assert.Equal(t, "ничего не произошло", result.GetMessage())
		require.NotNil(t, result.GetSituation(), "the time limit comes with the current situation")
		assert.True(t, result.GetSituation().GetBroadcastRunning())
		assert.Zero(t, waiterCount(h))
	})
}

func TestWaitForGameEventDefaultsToTenMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{})
		assert.Equal(t, 10*time.Minute+time.Hour, task.TTL)
		complete := h.complete(t, "wait_for_game_event", `{"timeoutSeconds":3601}`)
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED, complete.Error.GetCode())
	})
}

func TestWaitForGameEventCancelEndsItCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{})
		before := h.overseer.Snapshot()

		require.NoError(t, h.svc.Operations().Cancel(task.ID))

		assert.Equal(t, TaskCancelled, taskOf(t, h, task.ID).Status)
		assert.Zero(t, waiterCount(h))
		assert.Equal(t, before, h.overseer.Snapshot(), "nothing in the game changes")
	})
}

func TestWaitForGameEventEndsCancelledAfterSixtySecondsWithoutPolls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{TimeoutSeconds: 600})

		h.clock.Advance(59 * time.Second)
		require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status, "a poll keeps the wait alive")
		h.clock.Advance(59 * time.Second)
		require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status)
		h.clock.Advance(60 * time.Second)
		synctest.Wait()

		task, err := h.svc.Operations().Get(task.ID)
		require.NoError(t, err)
		assert.Equal(t, TaskCancelled, task.Status)
		assert.Zero(t, waiterCount(h))
	})
}

func TestWaitForGameEventDisableCancelsItAndForgetsItsHandle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{})

		h.svc.Operations().ClearAll()
		synctest.Wait()

		_, err := h.svc.Operations().Get(task.ID)
		assert.ErrorIs(t, err, ErrUnknownTask, "after access is enabled again the handle is unknown")
		assert.Zero(t, waiterCount(h), "the wait ended")
	})
}

func TestWaitForGameEventBroadcastEndEndsEveryWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		h.svc.OnActivity(activity("player.connected", ""))
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED), AfterSequence: new(uint64(0)),
		})
		require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status)

		h.publish(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) { state.Broadcast = nil }))

		result := eventOf(t, h, task.ID)
		assert.True(t, result.GetMatched())
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, result.GetKind())
		assert.Equal(t, []uint64{1}, sequencesOf(result.GetActions()), "the actions are taken before the history clears")
		assert.False(t, result.GetSituation().GetBroadcastRunning())
		assert.Empty(t, listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions(), "the history is cleared")
	})
}

// endBroadcast ends b-1 and, when next is not empty, starts broadcast next
// with the actions sequences 1..count.
func endBroadcast(t *testing.T, h *serviceHarness, next domain.BroadcastID, count int) {
	t.Helper()
	ended := withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) { state.Broadcast = nil })
	h.publish(ended)
	if next == "" {
		return
	}
	h.publish(withCoordination(ended, func(state *domain.MasterCoordinationState) {
		state.Broadcast = &domain.MasterBroadcastState{ID: next}
	}))
	for range count {
		event := activity("player.action.outcome", "navigation-enter")
		event.BroadcastID = next
		h.svc.OnActivity(event)
	}
}

// reportEnd runs the wait that reports the end of b-1, from its notice, to
// a reader who read up to sequence after, once no wait ran when it ended.
func reportEnd(t *testing.T, h *serviceHarness, after uint64) {
	t.Helper()
	ended := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
		AfterSequence: new(after), BroadcastId: new("b-1"),
	}).ID)
	require.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, ended.GetKind())
	require.Empty(t, ended.GetActions(), "every action of b-1 up to %d was read", after)
	require.False(t, ended.GetMore())
}

// T136 (FR-031, FR-030a, Edge Case: Claude connects mid-broadcast):
// sequences restart at 1 in each broadcast, so after_sequence counts only in
// the broadcast it was read in. A cursor of an ended broadcast never hides the
// next broadcast's actions.
func TestWaitForGameEventCursorOfAnEndedBroadcastHidesNothing(t *testing.T) {
	playerAction := kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION)
	t.Run("the end of the broadcast names the cursor of its actions", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newGameHarness(t)
			for range 3 {
				h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
			}
			task := startWait(t, h, &agentv1.WaitForGameEventRequest{
				Kinds:         kinds(agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED),
				AfterSequence: new(uint64(1)), BroadcastId: new("b-1"),
			})

			endBroadcast(t, h, "", 0)

			result := eventOf(t, h, task.ID)
			assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, result.GetKind())
			assert.Equal(t, []uint64{2, 3}, sequencesOf(result.GetActions()))
			assert.Equal(t, "b-1", result.GetBroadcastId(), "the actions belong to the ended broadcast")
			assert.Equal(t, uint64(3), result.GetNextAfterSequence())
		})
	})
	t.Run("a cursor of the ended broadcast waits for the first action of the next broadcast", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newGameHarness(t)
			for range 3 {
				h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
			}
			endBroadcast(t, h, "", 0)
			reportEnd(t, h, 3)
			task := startWait(t, h, &agentv1.WaitForGameEventRequest{
				Kinds: playerAction, AfterSequence: new(uint64(3)), BroadcastId: new("b-1"),
			})
			require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status)

			endBroadcast(t, h, "b-2", 1)

			result := eventOf(t, h, task.ID)
			assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION, result.GetKind())
			assert.Equal(t, []uint64{1}, sequencesOf(result.GetActions()), "no broadcast runs, so the cursor counts in none")
			assert.Equal(t, "b-2", result.GetBroadcastId())
			assert.Equal(t, uint64(1), result.GetNextAfterSequence())
		})
	})
	t.Run("a cursor of the ended broadcast replays the running one from its first action", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newGameHarness(t)
			for range 3 {
				h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
			}
			endBroadcast(t, h, "b-2", 5)
			reportEnd(t, h, 3)

			stale := startWait(t, h, &agentv1.WaitForGameEventRequest{
				Kinds: playerAction, AfterSequence: new(uint64(3)), BroadcastId: new("b-1"),
			})
			current := startWait(t, h, &agentv1.WaitForGameEventRequest{
				Kinds: playerAction, AfterSequence: new(uint64(3)), BroadcastId: new("b-2"),
			})

			result := eventOf(t, h, stale.ID)
			assert.Equal(t, []uint64{1, 2, 3, 4, 5}, sequencesOf(result.GetActions()))
			assert.Equal(t, "b-2", result.GetBroadcastId())
			assert.Equal(t, uint64(5), result.GetNextAfterSequence())
			assert.Equal(t, []uint64{4, 5}, sequencesOf(eventOf(t, h, current.ID).GetActions()),
				"a cursor of the running broadcast still counts")
		})
	})
	t.Run("a wait that times out returns the cursor it counted after", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newGameHarness(t)
			for range 3 {
				h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
			}
			endBroadcast(t, h, "b-2", 2)
			reportEnd(t, h, 3)
			task := startWait(t, h, &agentv1.WaitForGameEventRequest{
				Kinds:         kinds(agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED),
				AfterSequence: new(uint64(3)), BroadcastId: new("b-1"), TimeoutSeconds: 1,
			})
			synctest.Wait()

			h.clock.Advance(time.Second)

			result := eventOf(t, h, task.ID)
			assert.False(t, result.GetMatched())
			assert.Equal(t, "b-2", result.GetBroadcastId())
			assert.Zero(t, result.GetNextAfterSequence(), "the cursor of b-1 counted from the first action of b-2")
		})
	})
}

// FR-030a, FR-031: sequences restart at 1 in each broadcast, so a cursor
// without the broadcast it was read in may belong to an ended one. Counted in
// the running broadcast it would hide that broadcast's first actions, and
// ignored it would replay the same page forever, so it is refused.
func TestCursorWithoutItsBroadcastIsRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		for range 3 {
			h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
		}
		endBroadcast(t, h, "b-2", 5)

		for _, tool := range []string{"wait_for_game_event", "list_player_actions"} {
			complete := h.complete(t, tool, `{"afterSequence":"3"}`)
			require.True(t, complete.IsError(), "%s counted a sequence of b-1 in b-2", tool)
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, complete.Error.GetCode(), tool)
			assert.Contains(t, complete.Error.GetMessage(), "broadcast_id", tool)
		}
		assert.Zero(t, waiterCount(h), "a refused wait never waits")

		page := listActions(t, h, &agentv1.ListPlayerActionsRequest{})
		assert.Equal(t, []uint64{1, 2, 3, 4, 5}, sequencesOf(page.GetActions()), "the first page needs no broadcast")
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION), AfterSequence: new(uint64(0)),
		})
		assert.Equal(t, []uint64{1, 2, 3, 4, 5}, sequencesOf(eventOf(t, h, task.ID).GetActions()),
			"nor does a wait from the first action")
	})
}

// FR-030a, FR-031: a wait running when the broadcast ends gets the ended
// broadcast's actions after its cursor in a page of at most 200, as every
// other event does, and then the history clears. more says that actions
// were left unread: the next wait naming the ended broadcast reports how
// many, once, and none of them.
func TestWaitForGameEventBroadcastEndPagesItsActionsThenClearsThem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		const recorded = maxPageSize + 50
		for range recorded {
			h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
		}
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds:         kinds(agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED),
			AfterSequence: new(uint64(1)), BroadcastId: new("b-1"),
		})
		require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status)

		endBroadcast(t, h, "", 0)

		first := eventOf(t, h, task.ID)
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, first.GetKind())
		sequences := sequencesOf(first.GetActions())
		require.Len(t, sequences, maxPageSize)
		assert.Equal(t, uint64(2), sequences[0])
		assert.Equal(t, uint64(maxPageSize+1), first.GetNextAfterSequence())
		assert.Equal(t, "b-1", first.GetBroadcastId())
		assert.True(t, first.GetMore(), "more actions of the ended broadcast were left")

		rest := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
			AfterSequence: new(first.GetNextAfterSequence()), BroadcastId: new(first.GetBroadcastId()),
		}).ID)
		assert.True(t, rest.GetMatched())
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, rest.GetKind())
		assert.Empty(t, rest.GetActions(), "the history cleared at the end")
		assert.Equal(t, uint64(recorded-maxPageSize-1), rest.GetUndeliveredActions())
		assert.Contains(t, rest.GetMessage(), strconv.Itoa(recorded-maxPageSize-1))
		assert.Equal(t, "b-1", rest.GetBroadcastId())
		assert.Equal(t, first.GetNextAfterSequence(), rest.GetNextAfterSequence())
		assert.False(t, rest.GetMore())

		after := startWait(t, h, &agentv1.WaitForGameEventRequest{
			AfterSequence: new(rest.GetNextAfterSequence()), BroadcastId: new(rest.GetBroadcastId()),
		})
		assert.Equal(t, TaskWorking, taskOf(t, h, after.ID).Status, "the end is reported once; the next wait waits")
	})
}

// T147: a page of any event says when more actions already follow it.
func TestWaitForGameEventSaysWhenMoreActionsFollow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		for range maxPageSize + 1 {
			h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
		}

		first := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION), AfterSequence: new(uint64(0)),
		}).ID)
		assert.Len(t, first.GetActions(), maxPageSize)
		assert.True(t, first.GetMore())

		last := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds:         kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION),
			AfterSequence: new(first.GetNextAfterSequence()), BroadcastId: new(first.GetBroadcastId()),
		}).ID)
		assert.Equal(t, []uint64{maxPageSize + 1}, sequencesOf(last.GetActions()))
		assert.False(t, last.GetMore())
	})
}

// FR-030a, FR-031: when the broadcast ends while no wait runs, its history
// clears with it, so the actions recorded after the newest cursor Claude was
// given are lost. Claude still learns of them: the next wait naming the
// ended broadcast ends at once with BROADCAST_ENDED and their number, and
// the end is reported once.
func TestWaitForGameEventReportsAnEndBetweenWaitsOnceWithTheUndeliveredCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		for range 3 {
			h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
		}
		read := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION), AfterSequence: new(uint64(0)),
		}).ID)
		require.Equal(t, []uint64{1, 2, 3}, sequencesOf(read.GetActions()))
		// Two more actions, then the end, while Claude is between waits.
		h.svc.OnActivity(activity("player.action.outcome", "navigation-back"))
		h.svc.OnActivity(activity("player.action.outcome", "navigation-entry"))

		endBroadcast(t, h, "", 0)

		assert.Empty(t, listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions(), "the history is cleared")
		gone := listActions(t, h, &agentv1.ListPlayerActionsRequest{
			AfterSequence: read.GetNextAfterSequence(), BroadcastId: new(read.GetBroadcastId()),
		})
		assert.Empty(t, gone.GetActions(), "the actions of the ended broadcast are not readable")
		ended := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds:         kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION),
			AfterSequence: new(read.GetNextAfterSequence()), BroadcastId: new(read.GetBroadcastId()),
		}).ID)
		assert.True(t, ended.GetMatched())
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, ended.GetKind())
		assert.Empty(t, ended.GetActions())
		assert.Equal(t, uint64(2), ended.GetUndeliveredActions(), "sequences 4 and 5 were never delivered")
		assert.Contains(t, ended.GetMessage(), "очищена")
		assert.Equal(t, "b-1", ended.GetBroadcastId())
		assert.Equal(t, uint64(3), ended.GetNextAfterSequence())
		assert.False(t, ended.GetMore())
		assert.False(t, ended.GetSituation().GetBroadcastRunning())

		next := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds:         kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION),
			AfterSequence: new(ended.GetNextAfterSequence()), BroadcastId: new(ended.GetBroadcastId()),
		})
		require.Equal(t, TaskWorking, taskOf(t, h, next.ID).Status, "the end is reported once")
		endBroadcast(t, h, "b-2", 1)
		started := eventOf(t, h, next.ID)
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION, started.GetKind())
		assert.Equal(t, "b-2", started.GetBroadcastId())
		assert.Equal(t, []uint64{1}, sequencesOf(started.GetActions()), "the next broadcast counts from its first action")
	})
}

// FR-030a, FR-031: every wait running at the end takes the ended
// broadcast's actions after its own cursor before the history clears. The
// actions one wait delivered count as delivered to Claude, so the end is
// reported to a wait whose page left more with the number that no wait
// delivered.
func TestWaitForGameEventBroadcastEndGivesEachRunningWaitItsOwnActions(t *testing.T) {
	const recorded = maxPageSize + 50
	tests := map[string]struct {
		// cursors are the after_sequence of the two waits running at the end.
		cursors [2]uint64
		// undelivered is what the follow-up of the first wait reports.
		undelivered uint64
	}{
		"the second wait delivers what the first one's page left": {cursors: [2]uint64{0, 100}},
		"both pages leave the same actions":                       {cursors: [2]uint64{0, 0}, undelivered: recorded - maxPageSize},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newGameHarness(t)
				for range recorded {
					h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
				}
				var tasks [2]Task
				for index, cursor := range tt.cursors {
					tasks[index] = startWait(t, h, &agentv1.WaitForGameEventRequest{
						Kinds:         kinds(agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED),
						AfterSequence: new(cursor), BroadcastId: new("b-1"),
					})
					require.Equal(t, TaskWorking, taskOf(t, h, tasks[index].ID).Status)
				}

				endBroadcast(t, h, "", 0)

				var results [2]*agentv1.GameEventResult
				for index, cursor := range tt.cursors {
					results[index] = eventOf(t, h, tasks[index].ID)
					assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, results[index].GetKind())
					sequences := sequencesOf(results[index].GetActions())
					require.NotEmpty(t, sequences)
					assert.Equal(t, cursor+1, sequences[0], "wait %d starts after its own cursor", index)
					assert.Equal(t, min(uint64(recorded), cursor+maxPageSize), sequences[len(sequences)-1], "wait %d", index)
					assert.Equal(t, cursor+maxPageSize < recorded, results[index].GetMore(), "wait %d", index)
				}

				ended := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
					AfterSequence: new(results[0].GetNextAfterSequence()), BroadcastId: new("b-1"),
				}).ID)
				assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, ended.GetKind(),
					"the first wait's page left more, so its follow-up learns the end")
				assert.Empty(t, ended.GetActions())
				assert.Equal(t, tt.undelivered, ended.GetUndeliveredActions())
			})
		})
	}
}

// FR-030a: the end of the broadcast clears its history completely, whether
// or not a wait runs then. No read returns its actions, and the history
// holds none of them: only the notice of the end, the broadcast's ID and a
// count, stays until a wait reports it.
func TestPlayerActionHistoryKeepsNothingOfAnEndedBroadcast(t *testing.T) {
	for name, waiting := range map[string]bool{"with no wait running": false, "with a wait running": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newGameHarness(t)
				for range 3 {
					h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
				}
				if waiting {
					startWait(t, h, &agentv1.WaitForGameEventRequest{
						Kinds:         kinds(agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED),
						AfterSequence: new(uint64(1)), BroadcastId: new("b-1"),
					})
				}

				endBroadcast(t, h, "", 0)
				synctest.Wait()

				assert.Empty(t, listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions())
				assert.Empty(t, listActions(t, h, &agentv1.ListPlayerActionsRequest{BroadcastId: new("b-1")}).GetActions())
				situation := situationOf(t, h)
				assert.Empty(t, situation.GetRecentActions())
				assert.Zero(t, situation.GetLastSequence())
				// Memory is not observable through the tools, so the history
				// itself is asked.
				assert.Zero(t, h.svc.actions.heldActions(), "no action of the ended broadcast stays in memory")
				if waiting {
					return
				}
				ended := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
					AfterSequence: new(uint64(0)), BroadcastId: new("b-1"),
				}).ID)
				assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, ended.GetKind())
				assert.Empty(t, ended.GetActions())
				assert.Equal(t, uint64(3), ended.GetUndeliveredActions())
			})
		})
	}
}

// FR-030a: list_player_actions naming a broadcast that has ended returns
// none of its actions and says that it ended; its cursor points at the
// first action of the running broadcast. It leaves the notice of the end to
// the next wait.
func TestListPlayerActionsNamingAnEndedBroadcastSaysItEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		for range 3 {
			h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
		}
		read := listActions(t, h, &agentv1.ListPlayerActionsRequest{})
		require.Equal(t, uint64(3), read.GetNextAfterSequence())
		for range 3 {
			h.svc.OnActivity(activity("player.action.outcome", "navigation-back"))
		}
		endBroadcast(t, h, "b-2", 2)

		ended := listActions(t, h, &agentv1.ListPlayerActionsRequest{AfterSequence: 3, BroadcastId: new("b-1"), PageSize: 2})
		assert.Empty(t, ended.GetActions())
		assert.Contains(t, ended.GetMessage(), "b-1")
		assert.Contains(t, ended.GetMessage(), "закончилась")
		assert.Equal(t, "b-2", ended.GetBroadcastId(), "the cursor continues in the running broadcast")
		assert.Zero(t, ended.GetNextAfterSequence())
		assert.False(t, ended.GetMore())

		current := listActions(t, h, &agentv1.ListPlayerActionsRequest{
			AfterSequence: ended.GetNextAfterSequence(), BroadcastId: new(ended.GetBroadcastId()),
		})
		assert.Equal(t, []uint64{1, 2}, sequencesOf(current.GetActions()))
		assert.Empty(t, current.GetMessage())

		notice := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
			AfterSequence: new(uint64(3)), BroadcastId: new("b-1"),
		}).ID)
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, notice.GetKind())
		assert.Empty(t, notice.GetActions())
		assert.Equal(t, uint64(3), notice.GetUndeliveredActions(), "sequences 4 to 6 were never delivered")
		assert.Equal(t, uint64(3), notice.GetNextAfterSequence())
	})
}

// FR-030a: only the broadcast that ended last keeps its notice; the end of
// the next broadcast replaces it.
func TestPlayerActionHistoryKeepsTheNoticeOfTheLastEndedBroadcastOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		for range 3 {
			h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
		}
		endBroadcast(t, h, "b-2", 2)

		ended := withCoordination(h.overseer.Snapshot(), func(state *domain.MasterCoordinationState) { state.Broadcast = nil })
		h.publish(ended)

		task := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds: kinds(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION), AfterSequence: new(uint64(0)), BroadcastId: new("b-1"),
		})
		assert.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status, "the end of b-2 replaced the notice of b-1")
		notice := eventOf(t, h, startWait(t, h, &agentv1.WaitForGameEventRequest{
			AfterSequence: new(uint64(0)), BroadcastId: new("b-2"),
		}).ID)
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, notice.GetKind())
		assert.Empty(t, notice.GetActions())
		assert.Equal(t, uint64(2), notice.GetUndeliveredActions())
	})
}

// FR-031: a wait whose limit comes as the broadcast ends delivers what the
// end gave it. The limit commits the wait to timing out; the end then
// releases it with the broadcast's actions and clears the history before the
// wait leaves it, so a timed-out result would lose them for good.
func TestWaitForGameEventDeliveredResultWinsOverItsLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		for range 3 {
			h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
		}
		task := startWait(t, h, &agentv1.WaitForGameEventRequest{
			Kinds:         kinds(agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED),
			AfterSequence: new(uint64(0)), BroadcastId: new("b-1"), TimeoutSeconds: 1,
		})
		require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status)

		// Holding the history keeps the timed-out wait registered until the
		// broadcast has ended.
		history := &h.svc.actions
		history.mu.Lock()
		h.clock.Advance(time.Second)
		history.switchBroadcastLocked("")
		history.mu.Unlock()

		result := eventOf(t, h, task.ID)
		assert.True(t, result.GetMatched(), "the end of the broadcast is delivered, not dropped for the limit")
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED, result.GetKind())
		assert.Equal(t, []uint64{1, 2, 3}, sequencesOf(result.GetActions()))
		assert.Equal(t, "b-1", result.GetBroadcastId())
		assert.Equal(t, uint64(3), result.GetNextAfterSequence())
		assert.Zero(t, waiterCount(h))
	})
}

func TestWaitForGameEventWithoutTasksWaitsAtMostFiftySeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		done := make(chan Complete, 1)
		go func() {
			result, err := h.svc.CallTool(t.Context(), ToolCall{
				Tool: "wait_for_game_event", Arguments: json.RawMessage(`{"timeoutSeconds":600}`),
			})
			assert.NoError(t, err)
			done <- *result.Complete
		}()
		synctest.Wait()

		h.clock.Advance(49 * time.Second)
		synctest.Wait()
		require.Empty(t, done)
		h.clock.Advance(time.Second)
		synctest.Wait()

		complete := <-done
		result := complete.Result.(*agentv1.GameEventResult)
		assert.False(t, result.GetMatched())
		assert.Equal(t, "ничего не произошло", result.GetMessage())
		assert.Zero(t, waiterCount(h))
	})
}

func TestWaitForGameEventWithoutTasksEndsWithTheEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		done := make(chan Complete, 1)
		go func() {
			result, err := h.svc.CallTool(t.Context(), ToolCall{Tool: "wait_for_game_event"})
			assert.NoError(t, err)
			done <- *result.Complete
		}()
		synctest.Wait()

		h.svc.OnActivity(activity("player.action.outcome", "navigation-back"))
		synctest.Wait()

		result := (<-done).Result.(*agentv1.GameEventResult)
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION, result.GetKind())
	})
}

func TestWaitForGameEventWithoutTasksEndsWhenTheClientDisconnects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newGameHarness(t)
		ctx, disconnect := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			_, err := h.svc.CallTool(ctx, ToolCall{Tool: "wait_for_game_event"})
			done <- err
		}()
		synctest.Wait()
		require.Equal(t, 1, waiterCount(h))

		disconnect()
		synctest.Wait()

		assert.ErrorIs(t, <-done, context.Canceled)
		assert.Zero(t, waiterCount(h))
	})
}
