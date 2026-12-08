package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// liveActionSnapshot is a running broadcast of «Убежище 76»: Нора (ls-1)
// controls «Терминал шлюза», Ирма (ls-2) observes, and a guest (ls-3) has
// no character. Нора's request to run «Открыть гермодверь» waits for the
// GM, and a hacking puzzle runs on the active terminal.
func liveActionSnapshot() Snapshot {
	snapshot := liveSnapshot()
	session := domain.CloneSession(*snapshot.Session)
	session.Terminals = []domain.Terminal{
		{
			ID: "t-gate", Name: "Терминал шлюза", HackLevel: 2, IntroText: "ROBCO",
			Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "root", Children: []domain.ContentNode{{
				ID: "cmd-open", Type: domain.NodeCommand, Name: "Открыть гермодверь",
				StateChange: &domain.StateChangeConfig{CompletedName: "Гермодверь открыта", ConfirmationText: "Открыть?"},
			}}},
			CommandStates: map[string]domain.CommandExecutionState{"cmd-open": {CompletedName: "Гермодверь открыта"}},
		},
		{
			ID: "t-archive", Name: "Архив смотрителя",
			Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "root"},
		},
	}
	session.Facility = &domain.Facility{
		Revision: 7,
		Devices: []domain.FacilityDevice{
			{
				ID: "vault-door", Name: "Гермодверь Убежища 76", Kind: domain.FacilityDeviceKindDoor,
				InitialStateID: "locked", CurrentStateID: "locked",
				States: []domain.FacilityDeviceState{{ID: "locked", Name: "Заперта"}, {ID: "open", Name: "Открыта"}},
				Transitions: []domain.FacilityDeviceTransition{
					{ID: "open", Name: "Открыть", SourceStateID: "locked", DestinationStateID: "open"},
				},
			},
			{
				ID: "turret", Name: "Турель Т-3", Kind: domain.FacilityDeviceKindCustom, CustomKind: "turret",
				InitialStateID: "standby", CurrentStateID: "standby",
				States: []domain.FacilityDeviceState{{ID: "standby", Name: "Дежурство"}, {ID: "alert", Name: "Тревога"}},
			},
			{
				ID: "lamp", Name: "Аварийная лампа", Kind: domain.FacilityDeviceKindCustom, CustomKind: "lamp",
				InitialStateID: "off", CurrentStateID: "on",
				States: []domain.FacilityDeviceState{{ID: "off", Name: "Выключена"}, {ID: "on", Name: "Горит"}},
			},
		},
		Conditions: []domain.DiagnosticCondition{
			{
				ID: "door-jam", Name: "Заклинило привод", Category: domain.DiagnosticConditionCategoryOffline,
				Device: &domain.DiagnosticDeviceScope{DeviceID: "vault-door"},
			},
			{
				ID: "lamp-flicker", Name: "Мерцание", Category: domain.DiagnosticConditionCategoryOffline,
				Device: &domain.DiagnosticDeviceScope{DeviceID: "lamp"}, CurrentActive: true,
			},
		},
	}
	snapshot.Session = &session

	coordination := snapshot.Coordination
	coordination.PlayerConfig = &domain.PlayerConfigMetadata{Status: playerConfigLoaded, Name: "Отряд"}
	nora, irma := domain.LogicalSessionID("ls-1"), domain.LogicalSessionID("ls-2")
	coordination.Roster = []domain.MasterRosterEntry{
		{ID: "c-1", Name: "Нора", Intelligence: 8, ClaimedBySessionID: &nora},
		{ID: "c-2", Name: "Ирма", Intelligence: 6, ClaimedBySessionID: &irma},
		{ID: "c-3", Name: "Вера", Intelligence: 5},
	}
	coordination.Sessions = append(coordination.Sessions,
		domain.MasterSessionEntry{ID: "ls-3", FallbackName: "Гость", Connected: true})
	coordination.PendingCommandExecution = &domain.MasterPendingCommandExecution{
		RequestID: "req-1", BroadcastID: "b-1", TerminalID: "t-gate", CommandID: "cmd-open",
		CommandName: "Открыть гермодверь", Mode: domain.CommandApprovalModeStateChange, ConfirmationText: "Открыть?",
		FacilityAction: &domain.PendingFacilityAction{
			ExpectedFacilityRevision: 7,
			TransitionRequests:       []domain.FacilityTransitionRequest{{DeviceID: "vault-door", TransitionID: "open"}},
		},
	}
	return snapshot
}

// withoutBroadcast returns s with no broadcast running: nobody controls a
// terminal and nothing waits for the GM.
func withoutBroadcast(s Snapshot) Snapshot {
	s.Coordination = domain.CloneMasterCoordinationState(s.Coordination)
	s.Coordination.Broadcast = nil
	s.Coordination.PendingCommandExecution = nil
	s.PuzzleID = ""
	return s
}

// startedBroadcast starts broadcast b-9 in s.
func startedBroadcast(s Snapshot) Snapshot {
	s = navigate(s)
	s.Coordination.Broadcast = &domain.MasterBroadcastState{ID: "b-9"}
	return s
}

// otherPlayerConfig loads another player configuration file in s.
func otherPlayerConfig(s Snapshot) Snapshot {
	s = navigate(s)
	config := *s.Coordination.PlayerConfig
	config.FilePath = "/Campaigns/other-players.json"
	s.Coordination.PlayerConfig = &config
	return s
}

// unlinkedPlayerConfig leaves s with no player configuration loaded, as a
// new session does.
func unlinkedPlayerConfig(s Snapshot) Snapshot {
	s = navigate(s)
	s.Coordination.PlayerConfig = nil
	return s
}

// sessionLeft disconnects the logical session id.
func sessionLeft(id domain.LogicalSessionID) func(Snapshot) Snapshot {
	return func(s Snapshot) Snapshot {
		s = navigate(s)
		for index := range s.Coordination.Sessions {
			if s.Coordination.Sessions[index].ID == id {
				s.Coordination.Sessions[index].Connected = false
			}
		}
		return s
	}
}

// Without a broadcast, a live action asks, applies at once, or is refused
// with a code.
const (
	offAsks    = "asks"
	offApplies = "applies"
)

// liveActionCase is one of the 18 actions of contracts/agent-tools.md § Live
// actions.
type liveActionCase struct {
	name string
	args string
	rule string
	// snapshot is the state of the call; nil means liveActionSnapshot.
	snapshot func() Snapshot
	// calls are the App calls a confirmed action makes, with the call's
	// correlation ID.
	calls    func(correlationID string) []liveCall
	headline string
	guard    GuardKind
	stale    []func(Snapshot) Snapshot
	holds    []func(Snapshot) Snapshot
	// offline is what a call without a broadcast does: offAsks, offApplies,
	// or the code it is refused with at once.
	offline string
	// needsBroadcast is true when App refuses the action outside a broadcast.
	needsBroadcast bool
	// hack is the hacking progress players see on the active terminal; nil
	// means no puzzle runs.
	hack *HackView
}

func (c liveActionCase) state() Snapshot {
	if c.snapshot != nil {
		return c.snapshot()
	}
	return liveActionSnapshot()
}

// view is what the players of state see.
func (c liveActionCase) view(state Snapshot) PlayView {
	if c.hack == nil {
		return PlayView{}
	}
	hack := *c.hack
	return PlayView{TerminalID: state.ActiveTerminalID(), Hack: &hack}
}

// harness serves the case's tool on state, with what its players see.
func (c liveActionCase) harness(t *testing.T, state Snapshot) *serviceHarness {
	t.Helper()
	h := liveHarness(t, state)
	h.overseer.setPlay(c.view(state))
	return h
}

// runningHack is a hacking puzzle in progress; failedHack is one the
// players locked out of.
var (
	runningHack = HackView{Level: 2, AttemptsMax: 4, AttemptsLeft: 3}
	failedHack  = HackView{Level: 2, AttemptsMax: 4, Failed: true}
)

func calls(list ...liveCall) func(string) []liveCall {
	return func(string) []liveCall { return list }
}

func call(method string, args ...any) liveCall {
	return liveCall{method: method, args: args}
}

func liveActionCases() []liveActionCase {
	noBroadcast := func() Snapshot { return withoutBroadcast(liveActionSnapshot()) }
	broadcastStale := []func(Snapshot) Snapshot{newBroadcast, switchTerminal}
	// Showing or clearing a terminal drops the players' «НАЗАД» route, which
	// its confirmation names, so a change to the route withdraws it. Ending
	// the broadcast and showing or clearing a terminal also cancel whatever
	// player request waits when the GM confirms, which their confirmations
	// say whatever waits now, so a request that arrives or is decided
	// meanwhile leaves them valid (FR-029).
	terminalChangeStale := append(slices.Clone(broadcastStale), returnRoute("t-archive"))
	broadcastHolds := []func(Snapshot) Snapshot{navigate, hackMove, facilityChange, handOver, authoringEdit}
	requestHolds := append(slices.Clone(broadcastHolds), resolveRequest, newRequest, navigationRequested)
	facilityStale := []func(Snapshot) Snapshot{facilityChange, openCopy}
	facilityHolds := []func(Snapshot) Snapshot{navigate, hackMove, newPuzzle, authoringEdit, resolveRequest, handOver}
	hackStale := []func(Snapshot) Snapshot{newPuzzle, switchTerminal}
	hackHolds := []func(Snapshot) Snapshot{navigate, hackMove, facilityChange, authoringEdit}
	sessionsHolds := []func(Snapshot) Snapshot{navigate, hackMove, facilityChange, authoringEdit}
	unsupported := agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST.String()
	return []liveActionCase{
		{
			name: "start_broadcast", args: `{"startBroadcast":{}}`, rule: "E", snapshot: noBroadcast,
			calls: calls(call("StartBroadcast")), headline: "Начать трансляцию", guard: GuardBroadcast,
			// T212 (FR-037): the session and player configuration it would
			// start with are its state too.
			stale:   []func(Snapshot) Snapshot{startedBroadcast, openCopy, otherPlayerConfig, unlinkedPlayerConfig},
			holds:   []func(Snapshot) Snapshot{navigate, authoringEdit, facilityChange},
			offline: offAsks,
		},
		{
			name: "stop_broadcast", args: `{"stopBroadcast":{}}`, rule: "C",
			calls: calls(call("EndBroadcast")), headline: "Закончить трансляцию", guard: GuardBroadcast,
			// Without a broadcast there is nothing to end (rule C).
			stale: broadcastStale, holds: append(slices.Clone(requestHolds), returnRoute("t-archive")), offline: unsupported, needsBroadcast: true,
		},
		{
			name: "activate_terminal", args: `{"activateTerminal":{"terminalId":"t-archive","onExistingProgress":"PROGRESS_CHOICE_PRESERVE"}}`, rule: "C",
			calls: calls(call("RequestTerminalActivation", "t-archive")), headline: "Показать игрокам терминал «Архив смотрителя»",
			// Players see a terminal only during a broadcast (rule C).
			guard: GuardBroadcast, stale: terminalChangeStale, holds: requestHolds, offline: unsupported, needsBroadcast: true,
		},
		{
			// A puzzle runs on the active terminal, so clearing the screen
			// needs a choice about it.
			name: "clear_terminal", args: `{"clearTerminal":{"onExistingProgress":"PROGRESS_CHOICE_PRESERVE"}}`, rule: "C",
			calls: calls(call("RequestTerminalClear")), headline: "Убрать терминал с экранов игроков",
			// Players see a terminal only during a broadcast (rule C).
			guard: GuardBroadcast, stale: terminalChangeStale, holds: requestHolds, offline: unsupported, needsBroadcast: true,
		},
		{
			name: "decide_player_request", args: `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_APPROVE"}}`, rule: "C",
			calls:    calls(call("ResolveCommandExecution", "req-1", domain.CommandExecutionApprove)),
			headline: "Одобрить запрос «Открыть гермодверь»", guard: GuardRequest,
			stale: []func(Snapshot) Snapshot{resolveRequest, newBroadcast},
			holds: []func(Snapshot) Snapshot{navigate, hackMove, facilityChange, handOver, authoringEdit},
			// Without a broadcast no request can wait.
			offline: unsupported, needsBroadcast: true,
		},
		{
			name: "run_device_transition", args: `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"open","basedOnFacilityRevision":"7"}}`, rule: "C",
			calls: func(correlationID string) []liveCall {
				return []liveCall{call("ApplyFacilityDeviceTransition", FacilityPlay{
					DeviceID: "vault-door", TransitionID: "open", ExpectedFacilityRevision: 7, CorrelationID: correlationID, ExpectedDocument: 3,
				})}
			},
			headline: "Выполнить переход «Открыть» устройства «Гермодверь Убежища 76»", guard: GuardFacility,
			stale: facilityStale, holds: facilityHolds, offline: offApplies,
		},
		{
			name: "force_device_state", args: `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"}}`, rule: "C",
			calls: func(correlationID string) []liveCall {
				return []liveCall{call("ForceFacilityDeviceState", FacilityPlay{
					DeviceID: "turret", StateID: "alert", ExpectedFacilityRevision: 7, CorrelationID: correlationID, ExpectedDocument: 3,
				})}
			},
			headline: "Перевести устройство «Турель Т-3» в состояние «Тревога»", guard: GuardFacility,
			stale: facilityStale, holds: facilityHolds, offline: offApplies,
		},
		{
			name: "set_fault_active", args: `{"setFaultActive":{"conditionId":"door-jam","active":true,"basedOnFacilityRevision":"7"}}`, rule: "C",
			calls: func(correlationID string) []liveCall {
				return []liveCall{call("SetFacilityConditionActive", FacilityPlay{
					ConditionID: "door-jam", Active: true, ExpectedFacilityRevision: 7, CorrelationID: correlationID, ExpectedDocument: 3,
				})}
			},
			headline: "Включить неисправность «Заклинило привод»", guard: GuardFacility,
			stale: facilityStale, holds: facilityHolds, offline: offApplies,
		},
		{
			name: "reset_device", args: `{"resetDevice":{"deviceId":"lamp","basedOnFacilityRevision":"7"}}`, rule: "D",
			calls: func(correlationID string) []liveCall {
				return []liveCall{call("ResetFacilityDevice", FacilityPlay{
					DeviceID: "lamp", ExpectedFacilityRevision: 7, CorrelationID: correlationID, ExpectedDocument: 3,
				})}
			},
			headline: "Вернуть устройство «Аварийная лампа» в начальное состояние", guard: GuardFacility,
			stale: facilityStale, holds: facilityHolds, offline: offAsks,
		},
		{
			name: "reset_scene", args: `{"resetScene":{"basedOnSessionRevision":"12","basedOnFacilityRevision":"7"}}`, rule: "D",
			calls: func(correlationID string) []liveCall {
				return []liveCall{call("ResetScene", SceneReset{
					ExpectedSessionRevision: 12, ExpectedFacilityRevision: 7, CorrelationID: correlationID, ExpectedDocument: 3,
				})}
			},
			headline: "Вернуть весь объект в начальное состояние", guard: GuardScene,
			stale:   []func(Snapshot) Snapshot{facilityChange, liveSessionSave, openCopy},
			holds:   []func(Snapshot) Snapshot{navigate, hackMove, newPuzzle, resolveRequest, handOver},
			offline: offAsks,
		},
		{
			name: "reset_command_state", args: `{"resetCommandState":{"terminalId":"t-gate","commandId":"cmd-open"}}`, rule: "D",
			calls:    calls(call("ResetCommandState", "t-gate", "cmd-open", uint64(3))),
			headline: "Сбросить команду «Открыть гермодверь» терминала «Терминал шлюза»", guard: GuardCommandState,
			stale:   []func(Snapshot) Snapshot{clearCommandState, openCopy},
			holds:   []func(Snapshot) Snapshot{navigate, hackMove, facilityChange, newPuzzle},
			offline: offAsks,
		},
		{
			name: "reset_failed_hack", args: `{"resetFailedHack":{"terminalId":"t-gate"}}`, rule: "D",
			calls:    calls(call("ResetFailedHack", "t-gate", liveActionSnapshot().Hack())),
			headline: "Снять блокировку взлома терминала «Терминал шлюза»", guard: GuardHack,
			stale: hackStale, holds: hackHolds, offline: unsupported, needsBroadcast: true, hack: &failedHack,
		},
		{
			name: "force_hack_success", args: `{"forceHackSuccess":{}}`, rule: "C",
			calls:    calls(call("ForceHackSuccess", liveActionSnapshot().Hack())),
			headline: "Засчитать взлом терминала «Терминал шлюза»", guard: GuardHack,
			// Without a broadcast no hack runs.
			stale: hackStale, holds: hackHolds, offline: unsupported, needsBroadcast: true, hack: &runningHack,
		},
		{
			name: "set_controller", args: `{"setController":{"logicalSessionId":"ls-2"}}`, rule: "C",
			calls:    calls(call("SetActiveController", domain.LogicalSessionID("ls-2"))),
			headline: "Передать управление игроку «Ирма»", guard: GuardSessions,
			stale: []func(Snapshot) Snapshot{handOver, disconnect, sessionLeft("ls-2")}, holds: sessionsHolds,
			offline: unsupported, needsBroadcast: true,
		},
		{
			name: "assign_character", args: `{"assignCharacter":{"logicalSessionId":"ls-3","characterId":"c-3"}}`, rule: "C",
			calls:    calls(call("AssignCharacter", domain.LogicalSessionID("ls-3"), domain.CharacterID("c-3"))),
			headline: "Назначить персонажа «Вера» игроку «Гость»", guard: GuardSessions,
			stale: []func(Snapshot) Snapshot{sessionLeft("ls-3"), handOver, claimCharacter("c-3", "ls-4"), renamePlayer("ls-3")}, holds: sessionsHolds,
			offline: unsupported, needsBroadcast: true,
		},
		{
			name: "release_character", args: `{"releaseCharacter":{"logicalSessionId":"ls-2"}}`, rule: "C",
			calls:    calls(call("ReleaseCharacter", domain.LogicalSessionID("ls-2"))),
			headline: "Освободить персонажа «Ирма»", guard: GuardSessions,
			stale: []func(Snapshot) Snapshot{sessionLeft("ls-2"), handOver, claimCharacter("c-2", "ls-4"), renamePlayer("ls-2")}, holds: sessionsHolds,
			offline: unsupported, needsBroadcast: true,
		},
		{
			name: "move_character", args: `{"moveCharacter":{"characterId":"c-2","destinationSessionId":"ls-3"}}`, rule: "C",
			calls:    calls(call("MoveCharacter", domain.CharacterID("c-2"), domain.LogicalSessionID("ls-3"))),
			headline: "Перенести персонажа «Ирма» к игроку «Гость»", guard: GuardSessions,
			stale: []func(Snapshot) Snapshot{
				sessionLeft("ls-2"), sessionLeft("ls-3"), handOver, claimCharacter("c-2", "ls-4"), renamePlayer("ls-3"),
			}, holds: sessionsHolds,
			offline: unsupported, needsBroadcast: true,
		},
		{
			name: "rename_logical_session", args: `{"renameLogicalSession":{"logicalSessionId":"ls-3","fallbackName":"Наблюдатель"}}`, rule: "C",
			calls:    calls(call("RenameLogicalSession", domain.LogicalSessionID("ls-3"), "Наблюдатель")),
			headline: "Переименовать игрока «Гость»", guard: GuardSessions,
			// The coordinator refuses the rename once another player goes by
			// the name: a player who joins with it, or another client's rename.
			stale: []func(Snapshot) Snapshot{
				sessionLeft("ls-3"), renamePlayer("ls-3"), renamePlayerAs("ls-2", "Наблюдатель"), playerJoins("ls-4", "Наблюдатель"),
			},
			holds:   append(slices.Clone(sessionsHolds), renamePlayer("ls-2"), playerJoins("ls-4", "PLAYER 4")),
			offline: offApplies,
		},
	}
}

func liveHarness(t *testing.T, snapshot Snapshot, configure ...func(*Options)) *serviceHarness {
	t.Helper()
	h := newServiceHarness(t, configure...)
	h.overseer.set(snapshot)
	h.register(t, "perform_live_action", PerformLiveAction(h.overseer))
	return h
}

// prepareLive runs the handler directly and returns its confirmation.
func prepareLive(t *testing.T, overseer Overseer, snapshot Snapshot, arguments string) *Confirmation {
	t.Helper()
	tool, ok := lookupTool("perform_live_action")
	require.True(t, ok)
	request, err := decodeArguments(tool, json.RawMessage(arguments))
	require.NoError(t, err)
	reply, err := PerformLiveAction(overseer)(t.Context(), &Call{
		Request: request, Snapshot: snapshot, CorrelationID: "a_test", actions: &actionHistory{},
	})
	require.NoError(t, err)
	require.NotNil(t, reply.confirm, "%s must ask for confirmation", arguments)
	return reply.confirm
}

func TestLiveActionCasesCoverTheCatalogue(t *testing.T) {
	var names []string
	for _, c := range liveActionCases() {
		names = append(names, c.name)
	}
	fields := (&agentv1.PerformLiveActionRequest{}).ProtoReflect().Descriptor().Oneofs().ByName("action").Fields()
	var want []string
	for index := range fields.Len() {
		want = append(want, string(fields.Get(index).Name()))
	}
	assert.Equal(t, want, names, "one case per live action, in catalogue order")
	assert.Len(t, names, 18)
}

// TestPerformLiveActionCallsTheOverseerMethodAfterConfirm covers FR-028 and
// SC-003: each action makes exactly the App call the Overseer makes, with
// the same payload, and only after «Подтвердить».
func TestPerformLiveActionCallsTheOverseerMethodAfterConfirm(t *testing.T) {
	for _, c := range liveActionCases() {
		t.Run(c.name, func(t *testing.T) {
			h := c.harness(t, c.state())

			message, complete := h.confirmCall(t, "perform_live_action", c.args, DecisionConfirm)

			require.Nil(t, complete.Error, "confirmed %s: %v", c.name, complete.Error)
			outcome := outcomeOf(t, complete.Result)
			assert.True(t, outcome.GetApplied())
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
			assert.Contains(t, message, c.headline)
			assert.Empty(t, cmp.Diff(c.calls(outcome.GetCorrelationId()), h.overseer.recordedLiveCalls(),
				cmp.AllowUnexported(liveCall{}, Basis{})), "the Overseer's App call with its payload")
			result := complete.Result.(*agentv1.LiveActionResult)
			assert.NotNil(t, result.GetSituation(), "the result carries the situation after the call")
			assert.NotNil(t, result.GetRevisions())
		})
	}
}

// TestPerformLiveActionRequestDecidedMeanwhileIsStale covers FR-036 for the
// race in which the GM decides the same player request in the Overseer while
// Claude's confirmed decision is on its way: App answers OK with a duplicate
// facility result, which must read as STALE with nothing applied, never as
// Claude's own applied decision.
func TestPerformLiveActionRequestDecidedMeanwhileIsStale(t *testing.T) {
	var decide liveActionCase
	for _, c := range liveActionCases() {
		if c.name == "decide_player_request" {
			decide = c
		}
	}
	require.NotEmpty(t, decide.name)
	h := liveHarness(t, decide.state())
	h.overseer.liveAnswer = func(liveCall) LiveResult {
		return LiveResult{OK: true, Facility: &domain.FacilityOperationResult{Failure: domain.FacilityFailureDuplicate}}
	}

	_, complete := h.confirmCall(t, "perform_live_action", decide.args, DecisionConfirm)

	outcome := outcomeOf(t, complete.Result)
	assert.False(t, outcome.GetApplied(), "the Overseer's decision won; Claude's applied nothing")
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcome.GetConfirmation())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, outcome.GetError().GetCode())

	// The declined transitions of an applied reject are not a refusal.
	h = liveHarness(t, decide.state())
	h.overseer.liveAnswer = func(liveCall) LiveResult {
		return LiveResult{OK: true, Facility: &domain.FacilityOperationResult{Failure: domain.FacilityFailureRejected}}
	}
	_, complete = h.confirmCall(t, "perform_live_action", decide.args, DecisionConfirm)
	outcome = outcomeOf(t, complete.Result)
	assert.True(t, outcome.GetApplied(), "the decision applied")
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
}

// TestPerformLiveActionDeclinedOrExpiredAppliesNothing covers SC-003.
func TestPerformLiveActionDeclinedOrExpiredAppliesNothing(t *testing.T) {
	for _, c := range liveActionCases() {
		t.Run(c.name, func(t *testing.T) {
			h := c.harness(t, c.state())

			_, declined := h.confirmCall(t, "perform_live_action", c.args, DecisionDecline)

			outcome := outcomeOf(t, declined.Result)
			assert.False(t, outcome.GetApplied())
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcome.GetConfirmation())
			assert.False(t, declined.IsError(), "a decline is the GM's outcome, not an error")

			expiring := h.call(t, "perform_live_action", c.args, dialogOnly)
			require.NotNil(t, expiring.InputRequired)
			h.clock.Advance(confirmationLifetime)
			p := h.svc.confirmation(expiring.InputRequired.ConfirmationID)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_EXPIRED, h.svc.outcomeOf(p))

			assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing reaches App")
		})
	}
}

// TestPerformLiveActionConfirmationRules covers rules C, D, and E: during a
// broadcast every action asks; without one, rule C actions apply at once,
// except those that check for a broadcast before asking and are refused at
// once, and resets (D) and starting the broadcast (E) still ask.
func TestPerformLiveActionConfirmationRules(t *testing.T) {
	for _, c := range liveActionCases() {
		t.Run(c.name, func(t *testing.T) {
			state := c.state()
			if state.Broadcasting() {
				h := c.harness(t, state)
				asked := h.call(t, "perform_live_action", c.args, dialogOnly)
				require.NotNil(t, asked.InputRequired, "during a broadcast %s asks", c.name)
				assert.Empty(t, h.overseer.recordedLiveCalls())
			}

			h := c.harness(t, withoutBroadcast(state))
			result := h.call(t, "perform_live_action", c.args, dialogOnly)
			switch c.offline {
			case offAsks:
				require.NotNil(t, result.InputRequired, "rule %s asks without a broadcast", c.rule)
				assert.Contains(t, []string{"D", "E"}, c.rule)
				assert.Empty(t, h.overseer.recordedLiveCalls())
			case offApplies:
				require.NotNil(t, result.Complete, "rule C applies at once without a broadcast")
				require.Nil(t, result.Complete.Error)
				outcome := outcomeOf(t, result.Complete.Result)
				assert.True(t, outcome.GetApplied())
				assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, outcome.GetConfirmation())
				assert.NotEmpty(t, outcome.GetEffects(), "an action applied at once still reports its effects")
				assert.Len(t, h.overseer.recordedLiveCalls(), 1)
			default:
				require.NotNil(t, result.Complete)
				require.NotNil(t, result.Complete.Error)
				assert.Equal(t, c.offline, result.Complete.Error.GetCode().String())
				assert.Empty(t, h.overseer.recordedLiveCalls())
			}
		})
	}
}

// TestPerformLiveActionGuardsGoStaleOnlyOnTheirOwnState covers FR-029:
// each action's guard watches the state of contracts/agent-tools.md § Live
// actions, and player navigation and hacking moves leave it valid.
func TestPerformLiveActionGuardsGoStaleOnlyOnTheirOwnState(t *testing.T) {
	for _, c := range liveActionCases() {
		t.Run(c.name, func(t *testing.T) {
			overseer := &fakeOverseer{snapshot: c.state(), play: c.view(c.state())}
			confirmation := prepareLive(t, overseer, c.state(), c.args)

			assert.Equal(t, c.guard, confirmation.Guard.Kind())
			assert.Equal(t, c.headline, confirmation.Headline)
			assert.NotEmpty(t, confirmation.Effects)
			assert.True(t, confirmation.Guard.Holds(c.state()))
			for index, mutate := range c.holds {
				assert.True(t, confirmation.Guard.Holds(mutate(c.state())), "holds after change %d", index)
			}
			for index, mutate := range c.stale {
				assert.False(t, confirmation.Guard.Holds(mutate(c.state())), "stale after change %d", index)
			}
		})
	}
}

// TestPerformLiveActionNavigationKeepsAPendingDeviceActionValid covers the
// edge case of a player who navigates and hacks while a device action
// waits: the action stays valid and applies; a facility change withdraws
// it.
func TestPerformLiveActionNavigationKeepsAPendingDeviceActionValid(t *testing.T) {
	const args = `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"open","basedOnFacilityRevision":"7"}}`
	h := liveHarness(t, liveActionSnapshot())

	first := h.call(t, "perform_live_action", args, dialogOnly)
	require.NotNil(t, first.InputRequired)
	moved := hackMove(navigate(liveActionSnapshot()))
	h.overseer.set(moved)
	h.svc.OnState(moved)
	result, err := h.svc.CallTool(t.Context(), ToolCall{
		Tool: "perform_live_action", Arguments: json.RawMessage(args), Capabilities: dialogOnly,
		Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
	})
	require.NoError(t, err)
	outcome := outcomeOf(t, result.Complete.Result)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
	assert.True(t, outcome.GetApplied())
	assert.Len(t, h.overseer.recordedLiveCalls(), 1)

	second := h.call(t, "perform_live_action", args, dialogOnly)
	require.NotNil(t, second.InputRequired)
	changed := facilityChange(moved)
	h.overseer.set(changed)
	h.svc.OnState(changed)
	p := h.svc.confirmation(second.InputRequired.ConfirmationID)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
	assert.Len(t, h.overseer.recordedLiveCalls(), 1, "a withdrawn action never reaches App")
}

// TestPerformLiveActionDeviceAndSceneActionsStayOnTheirDocument covers FR-029
// for two copies of one session: they share the facility revision and the
// command states, and their session revisions restart alike, so a device,
// fault, scene, or command-state action asked on one copy is withdrawn once
// the other is open and refused if the GM confirms first, while an authored
// edit or a player move on the same document leaves it valid, and the App
// call carries the document it was decided on.
func TestPerformLiveActionDeviceAndSceneActionsStayOnTheirDocument(t *testing.T) {
	for _, c := range liveActionCases() {
		if c.guard != GuardFacility && c.guard != GuardScene && c.guard != GuardCommandState {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			resume := func(t *testing.T, h *serviceHarness, asked CallResult) Complete {
				t.Helper()
				result, err := h.svc.CallTool(t.Context(), ToolCall{
					Tool: "perform_live_action", Arguments: json.RawMessage(c.args), Capabilities: dialogOnly,
					Continuation: &Continuation{ConfirmationID: asked.InputRequired.ConfirmationID, Decision: DecisionConfirm},
				})
				require.NoError(t, err)
				require.NotNil(t, result.Complete)
				return *result.Complete
			}

			t.Run("another copy withdraws it", func(t *testing.T) {
				h := liveHarness(t, c.state())
				asked := h.call(t, "perform_live_action", c.args, dialogOnly)
				require.NotNil(t, asked.InputRequired)

				copied := openCopy(c.state())
				h.overseer.set(copied)
				h.svc.OnState(copied)

				p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
				assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
				assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing reaches the copy")
			})

			t.Run("another copy refuses the GM's confirmation", func(t *testing.T) {
				h := liveHarness(t, c.state())
				asked := h.call(t, "perform_live_action", c.args, dialogOnly)
				require.NotNil(t, asked.InputRequired)

				h.overseer.set(openCopy(c.state()))
				complete := resume(t, h, asked)

				outcome := outcomeOf(t, complete.Result)
				assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcome.GetConfirmation())
				assert.False(t, outcome.GetApplied())
				assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
				assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing reaches the copy")
			})

			t.Run("an edit and player moves on the same document keep it", func(t *testing.T) {
				h := liveHarness(t, c.state())
				asked := h.call(t, "perform_live_action", c.args, dialogOnly)
				require.NotNil(t, asked.InputRequired)

				moved := hackMove(navigate(c.state()))
				if c.guard != GuardScene {
					// The scene guard watches the session revision, which an
					// edit advances; a device or command-state guard does not.
					moved = authoringEdit(moved)
				}
				h.overseer.set(moved)
				h.svc.OnState(moved)
				complete := resume(t, h, asked)

				outcome := outcomeOf(t, complete.Result)
				assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
				assert.True(t, outcome.GetApplied())
				assert.Empty(t, cmp.Diff(c.calls(outcome.GetCorrelationId()), h.overseer.recordedLiveCalls(),
					cmp.AllowUnexported(liveCall{}, Basis{})), "the App call names the document it was decided on")
			})
		})
	}
}

// TestPerformLiveActionBindsToTheDocumentClaudeRead covers FR-029 and the
// edge case of two clients acting at once for the device, fault, and scene
// actions: a copy of the session shares their revisions, so an action that
// names the document Claude read is refused as STALE at once, never asked
// about, when another document is open, and an action on the document read
// asks as usual and carries it to App.
func TestPerformLiveActionBindsToTheDocumentClaudeRead(t *testing.T) {
	actions := map[string]string{
		"run_device_transition": `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"open","basedOnFacilityRevision":"7","basedOnDocument":"%d"}}`,
		"force_device_state":    `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7","basedOnDocument":"%d"}}`,
		"set_fault_active":      `{"setFaultActive":{"conditionId":"door-jam","active":true,"basedOnFacilityRevision":"7","basedOnDocument":"%d"}}`,
		"reset_device":          `{"resetDevice":{"deviceId":"lamp","basedOnFacilityRevision":"7","basedOnDocument":"%d"}}`,
		"reset_scene":           `{"resetScene":{"basedOnSessionRevision":"12","basedOnFacilityRevision":"7","basedOnDocument":"%d"}}`,
	}
	read := liveActionSnapshot()
	for name, format := range actions {
		t.Run(name+" read on another copy", func(t *testing.T) {
			h := liveHarness(t, openCopy(read))

			result := h.call(t, "perform_live_action", fmt.Sprintf(format, read.Document), dialogOnly)

			require.NotNil(t, result.Complete, "an action read on another copy never asks")
			require.NotNil(t, result.Complete.Error)
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, result.Complete.Error.GetCode(), result.Complete.Error.GetMessage())
			assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing reaches the copy")
			assert.Empty(t, h.svc.waitingConfirmations())
		})
		t.Run(name+" read on the open document", func(t *testing.T) {
			h := liveHarness(t, read)

			_, complete := h.confirmCall(t, "perform_live_action", fmt.Sprintf(format, read.Document), DecisionConfirm)

			require.Nil(t, complete.Error, "%v", complete.Error)
			calls := h.overseer.recordedLiveCalls()
			require.Len(t, calls, 1)
			assert.Contains(t, fmt.Sprintf("%+v", calls[0].args[0]), fmt.Sprintf("ExpectedDocument:%d", read.Document))
		})
	}
}

// TestPerformLiveActionStaleOrWithdrawnChangesNothing covers Scenario 4.4:
// an Overseer decision on the same request withdraws Claude's confirmation,
// and a guarded state that changed before «Подтвердить» refuses it as STALE.
func TestPerformLiveActionStaleOrWithdrawnChangesNothing(t *testing.T) {
	t.Run("withdrawn by the Overseer's decision", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		const args = `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_REJECT"}}`
		first := h.call(t, "perform_live_action", args, dialogOnly)
		require.NotNil(t, first.InputRequired)

		resolved := resolveRequest(liveActionSnapshot())
		h.overseer.set(resolved)
		h.svc.OnState(resolved)
		result, err := h.svc.CallTool(t.Context(), ToolCall{
			Tool: "perform_live_action", Arguments: json.RawMessage(args), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
		})
		require.NoError(t, err)
		outcome := outcomeOf(t, result.Complete.Result)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
		assert.False(t, outcome.GetApplied())
		assert.Empty(t, h.overseer.recordedLiveCalls())
	})

	t.Run("stale before the App call", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		const args = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"}}`
		first := h.call(t, "perform_live_action", args, dialogOnly)
		require.NotNil(t, first.InputRequired)

		h.overseer.set(facilityChange(liveActionSnapshot()))
		result, err := h.svc.CallTool(t.Context(), ToolCall{
			Tool: "perform_live_action", Arguments: json.RawMessage(args), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
		})
		require.NoError(t, err)
		outcome := outcomeOf(t, result.Complete.Result)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcome.GetConfirmation())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, result.Complete.Error.GetCode())
		assert.Empty(t, h.overseer.recordedLiveCalls())
	})

	t.Run("App refuses a stale facility revision", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			return domain.FacilityOperationResult{Failure: domain.FacilityFailureStaleRevision, PreviousFacilityRevision: 8, ResultingFacilityRevision: 8}
		}
		const args = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"}}`

		_, complete := h.confirmCall(t, "perform_live_action", args, DecisionConfirm)

		outcome := outcomeOf(t, complete.Result)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcome.GetConfirmation())
		assert.False(t, outcome.GetApplied())
	})

	t.Run("App refuses a command-state reset decided on another document", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.liveAnswer = func(liveCall) LiveResult {
			return LiveResult{Error: "the session changed after the command was decided", Stale: true}
		}
		const args = `{"resetCommandState":{"terminalId":"t-gate","commandId":"cmd-open"}}`

		_, complete := h.confirmCall(t, "perform_live_action", args, DecisionConfirm)

		outcome := outcomeOf(t, complete.Result)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcome.GetConfirmation())
		assert.False(t, outcome.GetApplied())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
	})

	t.Run("App rejects after the GM confirmed", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			return domain.FacilityOperationResult{Failure: domain.FacilityFailurePreconditionFailed, PreviousFacilityRevision: 7, ResultingFacilityRevision: 7}
		}
		const args = `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"open","basedOnFacilityRevision":"7"}}`

		_, complete := h.confirmCall(t, "perform_live_action", args, DecisionConfirm)

		outcome := outcomeOf(t, complete.Result)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
		assert.False(t, outcome.GetApplied())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
		assert.Equal(t, facilityFailureMessages[domain.FacilityFailurePreconditionFailed], complete.Error.GetMessage())
	})
}

// TestPerformLiveActionStaleOrWithdrawnReturnsTheCurrentSituation covers
// T121 (US4/AC4): a live action that ends STALE or WITHDRAWN applies nothing
// and returns the current situation, as an applied one does.
func TestPerformLiveActionStaleOrWithdrawnReturnsTheCurrentSituation(t *testing.T) {
	const (
		decide = `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_REJECT"}}`
		force  = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"}}`
	)
	answer := func(t *testing.T, h *serviceHarness, args, confirmationID string) Complete {
		t.Helper()
		result, err := h.svc.CallTool(t.Context(), ToolCall{
			Tool: "perform_live_action", Arguments: json.RawMessage(args), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: confirmationID, Decision: DecisionConfirm},
		})
		require.NoError(t, err)
		require.NotNil(t, result.Complete)
		return *result.Complete
	}
	situationOf := func(t *testing.T, complete Complete, want agentv1.ConfirmationOutcome) *agentv1.GameSituation {
		t.Helper()
		outcome := outcomeOf(t, complete.Result)
		require.Equal(t, want, outcome.GetConfirmation())
		assert.False(t, outcome.GetApplied())
		situation := complete.Result.(*agentv1.LiveActionResult).GetSituation()
		require.NotNil(t, situation, "Claude receives the current state")
		return situation
	}

	t.Run("withdrawn by the Overseer's decision", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		first := h.call(t, "perform_live_action", decide, dialogOnly)
		require.NotNil(t, first.InputRequired)
		resolved := resolveRequest(liveActionSnapshot())
		h.overseer.set(resolved)
		h.svc.OnState(resolved)

		situation := situationOf(t, answer(t, h, decide, first.InputRequired.ConfirmationID),
			agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN)

		assert.Empty(t, situation.GetPending(), "the request the GM decided no longer waits")
		assert.Equal(t, resolved.CoordinationRevision(), situation.GetRevisions().GetCoordinationRevision())
	})

	t.Run("withdrawn when access stops", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		task := h.call(t, "perform_live_action", decide, dialogTask).Task
		require.NotNil(t, task)

		h.svc.WithdrawAll()

		stored, err := h.svc.Operations().Get(task.ID)
		require.NoError(t, err)
		require.NotNil(t, stored.Result)
		situation := situationOf(t, *stored.Result, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN)
		assert.Len(t, situation.GetPending(), 1, "the request still waits for the GM")
	})

	t.Run("stale before the App call", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		first := h.call(t, "perform_live_action", force, dialogOnly)
		require.NotNil(t, first.InputRequired)
		h.overseer.set(facilityChange(liveActionSnapshot()))

		complete := answer(t, h, force, first.InputRequired.ConfirmationID)

		situation := situationOf(t, complete, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE)
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
		assert.Equal(t, uint64(8), situation.GetRevisions().GetFacilityRevision(), "the situation after the change")
		assert.Empty(t, h.overseer.recordedLiveCalls())
	})

	t.Run("stale before asking", func(t *testing.T) {
		h := newServiceHarness(t)
		h.overseer.set(liveActionSnapshot())
		live := PerformLiveAction(h.overseer)
		h.register(t, "perform_live_action", func(ctx context.Context, call *Call) (Reply, error) {
			reply, err := live(ctx, call)
			// The facility changes while the call prepares its confirmation.
			h.overseer.set(facilityChange(liveActionSnapshot()))
			return reply, err
		})

		result := h.call(t, "perform_live_action", force, dialogOnly)

		require.NotNil(t, result.Complete, "a guard that already fails never asks")
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, result.Complete.Error.GetCode())
		situation := result.Complete.Result.(*agentv1.LiveActionResult).GetSituation()
		require.NotNil(t, situation, "Claude receives the current state")
		assert.Equal(t, uint64(8), situation.GetRevisions().GetFacilityRevision())
	})

	t.Run("App refuses a stale facility revision", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			return domain.FacilityOperationResult{Failure: domain.FacilityFailureStaleRevision, PreviousFacilityRevision: 8, ResultingFacilityRevision: 8}
		}

		_, complete := h.confirmCall(t, "perform_live_action", force, DecisionConfirm)

		situationOf(t, complete, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE)
	})
}

// decisionRequired answers a terminal activation or clear as App does when
// the active terminal's hack is unfinished: DECISION_REQUIRED, with the
// switch to resolve.
func decisionRequired(c liveCall) LiveResult {
	if c.method == "RequestTerminalActivation" || c.method == "RequestTerminalClear" {
		return LiveResult{OK: true, SwitchID: "sw-1"}
	}
	return LiveResult{OK: true}
}

// TestPerformLiveActionActivateTerminalResolvesTheProgressDecision covers
// activate_terminal on a terminal switch that needs a decision: App's
// DECISION_REQUIRED is resolved with on_existing_progress.
func TestPerformLiveActionActivateTerminalResolvesTheProgressDecision(t *testing.T) {
	tests := []struct {
		choice string
		want   domain.TerminalSwitchChoice
	}{
		{choice: "PROGRESS_CHOICE_PRESERVE", want: domain.TerminalSwitchPreserve},
		{choice: "PROGRESS_CHOICE_DISCARD", want: domain.TerminalSwitchDiscard},
	}
	for _, tt := range tests {
		t.Run(string(tt.want), func(t *testing.T) {
			h := liveHarness(t, liveActionSnapshot())
			h.overseer.liveAnswer = decisionRequired
			args := `{"activateTerminal":{"terminalId":"t-archive","onExistingProgress":"` + tt.choice + `"}}`

			_, complete := h.confirmCall(t, "perform_live_action", args, DecisionConfirm)

			assert.Equal(t, []liveCall{
				call("RequestTerminalActivation", "t-archive"),
				call("ResolveTerminalSwitch", "sw-1", tt.want),
			}, h.overseer.recordedLiveCalls())
			require.Nil(t, complete.Error, "%v", complete.Error)
			assert.True(t, outcomeOf(t, complete.Result).GetApplied())
		})
	}
}

// TestPerformLiveActionTerminalChangeWithoutAProgressChoice covers FR-036 and
// FR-034 for activate_terminal and clear_terminal without
// on_existing_progress. While the active terminal's hack is unfinished, the
// coordinator would cancel the waiting player request and drop the «НАЗАД»
// route and then ask about the hack, which the action could only cancel, so
// the call is refused at once: nothing is asked and nothing changes. A hack
// that starts while the GM decides withdraws the confirmation, and one App
// still asks about is refused, naming what the change already dropped.
func TestPerformLiveActionTerminalChangeWithoutAProgressChoice(t *testing.T) {
	changes := map[string]string{
		"activation": `{"activateTerminal":{"terminalId":"t-archive"}}`,
		"clear":      `{"clearTerminal":{}}`,
	}
	finished := func() Snapshot { return solvePuzzle(liveActionSnapshot()) }
	for name, args := range changes {
		t.Run(name+" with an unfinished hack is refused before asking", func(t *testing.T) {
			h := liveHarness(t, liveActionSnapshot())

			result := h.call(t, "perform_live_action", args, dialogOnly)

			require.NotNil(t, result.Complete, "the GM is never asked")
			require.NotNil(t, result.Complete.Error)
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, result.Complete.Error.GetCode())
			for _, part := range []string{"незаконченный взлом", "Ничего не изменено", "PROGRESS_CHOICE_PRESERVE", "PROGRESS_CHOICE_DISCARD"} {
				assert.Contains(t, result.Complete.Error.GetMessage(), part)
			}
			assert.False(t, outcomeOf(t, result.Complete.Result).GetApplied())
			assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing reaches App")
			assert.Empty(t, h.svc.waitingConfirmations())
		})

		t.Run(name+" withdrawn when a hack starts meanwhile", func(t *testing.T) {
			h := liveHarness(t, finished())
			asked := h.call(t, "perform_live_action", args, dialogOnly)
			require.NotNil(t, asked.InputRequired, "a finished hack needs no choice")

			restarted := restartPuzzle(finished())
			h.overseer.set(restarted)
			h.svc.OnState(restarted)

			p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
			assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing reaches App")
		})

		// T211 (FR-036, FR-034): a choice about the hack covers only the
		// hack the confirmation names.
		t.Run(name+" with a choice withdrawn when a hack it did not name starts", func(t *testing.T) {
			h := liveHarness(t, finished())
			var withChoice map[string]map[string]any
			require.NoError(t, json.Unmarshal([]byte(args), &withChoice))
			for _, action := range withChoice {
				action["onExistingProgress"] = "PROGRESS_CHOICE_DISCARD"
			}
			encoded, err := json.Marshal(withChoice)
			require.NoError(t, err)
			asked := h.call(t, "perform_live_action", string(encoded), dialogOnly)
			require.NotNil(t, asked.InputRequired)
			assert.NotContains(t, asked.InputRequired.Message, "Незавершённый взлом", "the puzzle had ended")

			restarted := restartPuzzle(finished())
			h.overseer.set(restarted)
			h.svc.OnState(restarted)

			p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
			assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing reaches App")
		})

		// Code review (FR-036): a choice covers only the hack the
		// confirmation names, not one that replaced it or that ended.
		for meanwhile, change := range map[string]func(Snapshot) Snapshot{
			"replaced by another": restartPuzzle,
			"solved":              solvePuzzle,
		} {
			t.Run(name+" with a choice withdrawn when the hack it names is "+meanwhile, func(t *testing.T) {
				h := liveHarness(t, liveActionSnapshot())
				var withChoice map[string]map[string]any
				require.NoError(t, json.Unmarshal([]byte(args), &withChoice))
				for _, action := range withChoice {
					action["onExistingProgress"] = "PROGRESS_CHOICE_DISCARD"
				}
				encoded, err := json.Marshal(withChoice)
				require.NoError(t, err)
				asked := h.call(t, "perform_live_action", string(encoded), dialogOnly)
				require.NotNil(t, asked.InputRequired)
				require.Contains(t, asked.InputRequired.Message, "Незавершённый взлом")

				changed := change(liveActionSnapshot())
				require.NotEqual(t, liveActionSnapshot().PuzzleID+"/"+strconv.Itoa(int(liveActionSnapshot().PuzzleStage)),
					changed.PuzzleID+"/"+strconv.Itoa(int(changed.PuzzleStage)))
				h.overseer.set(changed)
				h.svc.OnState(changed)

				p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
				assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
				assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing reaches App")
			})
		}

		t.Run(name+" App still asks about the hack", func(t *testing.T) {
			h := liveHarness(t, finished())
			h.overseer.liveAnswer = decisionRequired

			_, complete := h.confirmCall(t, "perform_live_action", args, DecisionConfirm)

			calls := h.overseer.recordedLiveCalls()
			require.Len(t, calls, 2)
			assert.Equal(t, call("ResolveTerminalSwitch", "sw-1", domain.TerminalSwitchCancel), calls[1])
			assert.False(t, outcomeOf(t, complete.Result).GetApplied())
			require.NotNil(t, complete.Error)
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
			assert.Contains(t, complete.Error.GetMessage(), "on_existing_progress")
			// The change dropped the waiting request before App asked about
			// the hack, so the refusal does not claim nothing changed.
			assert.Contains(t, complete.Error.GetMessage(), "Запрос игрока «Открыть гермодверь»: ждёт решения → отменён")
			assert.NotContains(t, complete.Error.GetMessage(), "Ничего не изменено")
		})
	}
}

// TestPerformLiveActionRefusedByAppOutsideABroadcastIsNoBroadcast covers
// contracts/agent-tools.md § Live actions: App's own preconditions stay
// authoritative, and an action it refuses for want of a broadcast reports
// NO_BROADCAST.
func TestPerformLiveActionRefusedByAppOutsideABroadcastIsNoBroadcast(t *testing.T) {
	for _, c := range liveActionCases() {
		if c.offline != offApplies {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			h := liveHarness(t, withoutBroadcast(c.state()))
			h.overseer.liveAnswer = func(liveCall) LiveResult { return LiveResult{Error: "no broadcast is active"} }
			h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
				return domain.FacilityOperationResult{Failure: domain.FacilityFailureRuntimeContextEnded}
			}

			complete := h.complete(t, "perform_live_action", c.args)

			require.NotNil(t, complete.Error)
			assert.Len(t, h.overseer.recordedLiveCalls(), 1, "App decides")
			outcome := outcomeOf(t, complete.Result)
			assert.False(t, outcome.GetApplied())
			switch {
			case c.needsBroadcast:
				assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST, complete.Error.GetCode())
				assert.Contains(t, complete.Error.GetMessage(), "no broadcast is active", "App's reason reaches Claude")
			case c.guard == GuardFacility:
				assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION, complete.Error.GetCode())
			default:
				assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
			}
		})
	}
}

// TestPerformLiveActionDescribesEveryEffectInRussian covers FR-034: one
// confirmation names every affected device, fault, command, and character
// with display names and «до → после» states.
func TestPerformLiveActionDescribesEveryEffectInRussian(t *testing.T) {
	snapshot := liveActionSnapshot()
	overseer := &fakeOverseer{snapshot: snapshot}
	decision := pendingDecisions(overseer, snapshot)[0].GetEffects()
	tests := []struct {
		name string
		args string
		want []string
	}{
		{
			name: "approve a player request",
			args: `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_APPROVE"}}`,
			want: decision.GetOnApprove(),
		},
		{
			name: "reject a player request",
			args: `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_REJECT"}}`,
			want: decision.GetOnReject(),
		},
		{
			name: "device transition",
			args: `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"open","basedOnFacilityRevision":"7"}}`,
			want: []string{"Гермодверь Убежища 76: Заперта → Открыта"},
		},
		{
			name: "forced state",
			args: `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"}}`,
			want: []string{"Турель Т-3: Дежурство → Тревога"},
		},
		{
			name: "fault switch",
			args: `{"setFaultActive":{"conditionId":"door-jam","active":true,"basedOnFacilityRevision":"7"}}`,
			want: []string{"Неисправность «Заклинило привод»: не активна → активна"},
		},
		{
			name: "device reset",
			args: `{"resetDevice":{"deviceId":"lamp","basedOnFacilityRevision":"7"}}`,
			want: []string{"Аварийная лампа: Горит → Выключена", "Неисправность «Мерцание»: активна → не активна"},
		},
		{
			name: "scene reset",
			args: `{"resetScene":{"basedOnSessionRevision":"12","basedOnFacilityRevision":"7"}}`,
			want: []string{
				"Аварийная лампа: Горит → Выключена", "Неисправность «Мерцание»: активна → не активна",
				"Команда «Открыть гермодверь» терминала «Терминал шлюза»: выполнена → не выполнена",
			},
		},
		{
			name: "handover",
			args: `{"setController":{"logicalSessionId":"ls-2"}}`,
			want: []string{"Управляющий: «Нора» → «Ирма»", "«Нора» станет наблюдателем"},
		},
		{
			name: "activate a terminal",
			args: `{"activateTerminal":{"terminalId":"t-archive","onExistingProgress":"PROGRESS_CHOICE_DISCARD"}}`,
			want: []string{
				"Активный терминал: «Терминал шлюза» → «Архив смотрителя»",
				"Незавершённый взлом терминала «Терминал шлюза»: сбросится",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			confirmation := prepareLive(t, overseer, snapshot, tt.args)
			for _, line := range tt.want {
				assert.Contains(t, confirmation.Effects, line)
			}
		})
	}

	t.Run("one confirmation per request", func(t *testing.T) {
		h := liveHarness(t, snapshot)
		result := h.call(t, "perform_live_action", tests[0].args, dialogOnly)
		require.NotNil(t, result.InputRequired)
		for _, line := range decision.GetOnApprove() {
			assert.Contains(t, result.InputRequired.Message, "• "+line)
		}
		assert.Len(t, h.svc.waitingConfirmations(), 1)
	})
}

// TestActivateTerminalNamesNoUnfinishedHackOnceThePuzzleEnded covers FR-034:
// a switch away from a solved or locked-out puzzle leaves no unfinished hack,
// so the confirmation does not describe one.
func TestActivateTerminalNamesNoUnfinishedHackOnceThePuzzleEnded(t *testing.T) {
	for _, stage := range []PuzzleStage{PuzzleSolved, PuzzleLockedOut} {
		snapshot := liveActionSnapshot()
		snapshot.PuzzleStage = stage
		confirmation := prepareLive(t, &fakeOverseer{snapshot: snapshot}, snapshot,
			`{"activateTerminal":{"terminalId":"t-archive","onExistingProgress":"PROGRESS_CHOICE_DISCARD"}}`)
		assert.Contains(t, confirmation.Effects, "Активный терминал: «Терминал шлюза» → «Архив смотрителя»")
		for _, line := range confirmation.Effects {
			assert.NotContains(t, line, "Незавершённый взлом", "stage %d", stage)
		}
	}
}

// returnRequested has the players ask to go back along their «НАЗАД» route to
// terminal "t-archive" while no command request waits. command is the
// command they once left that terminal by, or "" for a route along the
// terminal group's order, which has none.
func returnRequested(command string) func(Snapshot) Snapshot {
	return func(s Snapshot) Snapshot {
		s = resolveRequest(s)
		s.Coordination.PendingTerminalNavigation = &domain.MasterPendingTerminalNavigation{
			RequestID: "nav-2", BroadcastID: s.BroadcastID(), Direction: domain.TerminalNavigationReturn,
			SourceTerminalID: "t-gate", CommandName: command, TargetTerminalID: "t-archive", TargetTerminalName: "Архив",
		}
		s.ReturnRoute = []string{"t-archive"}
		return s
	}
}

// switchPending leaves the GM's own terminal change to target (nil clears
// the screen) waiting for the GM's decision about the unfinished hack.
func switchPending(target *string) func(Snapshot) Snapshot {
	return func(s Snapshot) Snapshot {
		s = navigate(s)
		s.Coordination.PendingSwitch = &domain.MasterPendingSwitch{
			SwitchID: "sw-9", BroadcastID: s.BroadcastID(), SourceTerminalID: "t-gate", TargetTerminalID: target,
		}
		return s
	}
}

// TestTerminalChangesNameWhatTheyDropForThePlayers covers FR-034 and US4/AC1:
// showing or clearing a terminal cancels the player request waiting for the
// GM when the GM confirms and drops the players' «НАЗАД» route, and ending
// the broadcast cancels the request too. Each confirmation names the request
// waiting when Claude asks, a command request by its command and a return by
// the terminal it returns to, the GM's own terminal change waiting for a
// decision about the hack, and the route, and says that a request still
// waiting when the GM confirms is cancelled, whether or not one waits now.
func TestTerminalChangesNameWhatTheyDropForThePlayers(t *testing.T) {
	const (
		activate    = `{"activateTerminal":{"terminalId":"t-archive","onExistingProgress":"PROGRESS_CHOICE_PRESERVE"}}`
		clearScreen = `{"clearTerminal":{"onExistingProgress":"PROGRESS_CHOICE_PRESERVE"}}`
		stop        = `{"stopBroadcast":{}}`
	)
	const (
		command     = "Запрос игрока «Открыть гермодверь»: ждёт решения → отменён"
		navigation  = "Запрос игрока «К архиву»: ждёт решения → отменён"
		goingBack   = "Возврат «НАЗАД» к терминалу «Архив смотрителя»: ждёт решения → отменён"
		switching   = "Смена терминала на «Архив смотрителя»: ждёт решения о взломе → отменена"
		clearing    = "Снятие терминала с экранов: ждёт решения о взломе → отменено"
		later       = "Запрос игрока, который будет ждать решения в момент подтверждения: отменится"
		route       = "Возврат «НАЗАД»: к терминалу «Архив смотрителя» → нет"
		longRoute   = "Возврат «НАЗАД»: к терминалам «Терминал шлюза», «Архив смотрителя» → нет"
		namedByNone = "Запрос игрока «»"
	)
	archive := "t-archive"
	nothingWaits := func() Snapshot { return resolveRequest(liveActionSnapshot()) }
	tests := []struct {
		name     string
		snapshot func() Snapshot
		args     string
		want     []string
		absent   []string
	}{
		{name: "activation with a waiting command", args: activate, want: []string{command, later}},
		{
			name: "activation with a waiting terminal change", args: activate, want: []string{navigation, later},
			snapshot: func() Snapshot { return navigationRequested(liveActionSnapshot()) },
		},
		{
			name: "activation with a return along the group's order", args: activate, want: []string{goingBack, route, later},
			snapshot: func() Snapshot { return returnRequested("")(liveActionSnapshot()) }, absent: []string{namedByNone},
		},
		{
			name: "clear with a return along an authored transition", args: clearScreen, want: []string{goingBack, route, later},
			snapshot: func() Snapshot { return returnRequested("К шлюзу")(liveActionSnapshot()) }, absent: []string{"«К шлюзу»"},
		},
		{
			name: "activation with the GM's terminal change waiting", args: activate, want: []string{command, switching, later},
			snapshot: func() Snapshot { return switchPending(&archive)(liveActionSnapshot()) },
		},
		{
			name: "clear with the GM's screen clear waiting", args: clearScreen, want: []string{clearing, later},
			snapshot: func() Snapshot { return switchPending(nil)(nothingWaits()) },
		},
		{
			name: "activation with a return route", args: activate, want: []string{route, later},
			snapshot: func() Snapshot { return returnRoute("t-archive")(nothingWaits()) },
		},
		{
			name: "clear with a request and a longer route", args: clearScreen, want: []string{command, longRoute, later},
			snapshot: func() Snapshot { return returnRoute("t-archive", "t-gate")(liveActionSnapshot()) },
		},
		{
			name: "activation when nothing waits", args: activate, snapshot: nothingWaits, want: []string{later},
			absent: []string{"Запрос игрока «", "НАЗАД", "ждёт решения →", "ждёт решения о взломе"},
		},
		{
			name: "ending the broadcast with a request and a route", args: stop, want: []string{command, later}, absent: []string{"НАЗАД"},
			snapshot: func() Snapshot { return returnRoute("t-archive")(liveActionSnapshot()) },
		},
		{
			name: "ending the broadcast with a return", args: stop, want: []string{goingBack, later}, absent: []string{namedByNone},
			snapshot: func() Snapshot { return returnRequested("")(liveActionSnapshot()) },
		},
		{
			name: "ending the broadcast with the GM's terminal change waiting", args: stop, want: []string{switching, later},
			snapshot: func() Snapshot { return switchPending(&archive)(nothingWaits()) },
		},
		{name: "ending the broadcast when nothing waits", args: stop, snapshot: nothingWaits, want: []string{later}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := liveActionSnapshot()
			if tt.snapshot != nil {
				snapshot = tt.snapshot()
			}

			confirmation := prepareLive(t, &fakeOverseer{snapshot: snapshot}, snapshot, tt.args)

			for _, line := range tt.want {
				assert.Contains(t, confirmation.Effects, line)
			}
			for _, part := range tt.absent {
				for _, line := range confirmation.Effects {
					assert.NotContains(t, line, part)
				}
			}
		})
	}
}

// TestPerformLiveActionNamesAReturnRequestByItsTerminal covers FR-034 for
// decide_player_request: a «НАЗАД» return request is not a command of its
// own, so its confirmation names the terminal it returns to, whether the
// route follows the terminal group's order or an authored transition.
func TestPerformLiveActionNamesAReturnRequestByItsTerminal(t *testing.T) {
	for name, command := range map[string]string{"group order": "", "authored transition": "К шлюзу"} {
		t.Run(name, func(t *testing.T) {
			snapshot := returnRequested(command)(liveActionSnapshot())

			confirmation := prepareLive(t, &fakeOverseer{snapshot: snapshot}, snapshot,
				`{"decidePlayerRequest":{"requestId":"nav-2","decision":"REQUEST_DECISION_REJECT"}}`)

			assert.Equal(t, "Отклонить возврат «НАЗАД» к терминалу «Архив смотрителя»", confirmation.Headline)
		})
	}
}

// TestPerformLiveActionRefusesInvalidInputWithoutAsking covers step 1 of the
// order of a confirmed call: invalid input never asks.
func TestPerformLiveActionRefusesInvalidInputWithoutAsking(t *testing.T) {
	tests := []struct {
		name     string
		snapshot func() Snapshot
		args     string
		want     agentv1.AgentErrorCode
	}{
		{name: "no action", args: `{}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT},
		{name: "unknown terminal", args: `{"activateTerminal":{"terminalId":"t-none"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND},
		{name: "unknown request", args: `{"decidePlayerRequest":{"requestId":"req-9","decision":"REQUEST_DECISION_APPROVE"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND},
		{name: "no decision", args: `{"decidePlayerRequest":{"requestId":"req-1"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT},
		{name: "unknown device", args: `{"runDeviceTransition":{"deviceId":"reactor","transitionId":"open","basedOnFacilityRevision":"7"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND},
		{name: "unknown transition", args: `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"close","basedOnFacilityRevision":"7"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND},
		{name: "older facility revision", args: `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"open","basedOnFacilityRevision":"6"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE},
		{name: "unknown state", args: `{"forceDeviceState":{"deviceId":"turret","stateId":"melted","basedOnFacilityRevision":"7"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND},
		{name: "unknown fault", args: `{"setFaultActive":{"conditionId":"gone","active":true,"basedOnFacilityRevision":"7"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND},
		{name: "older session revision", args: `{"resetScene":{"basedOnSessionRevision":"11","basedOnFacilityRevision":"7"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE},
		{name: "unknown command", args: `{"resetCommandState":{"terminalId":"t-gate","commandId":"cmd-none"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND},
		{name: "unknown player", args: `{"setController":{"logicalSessionId":"ls-9"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND},
		{name: "unknown character", args: `{"assignCharacter":{"logicalSessionId":"ls-3","characterId":"c-9"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND},
		{name: "blank name", args: `{"renameLogicalSession":{"logicalSessionId":"ls-3","fallbackName":"  "}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT},
		{name: "a broadcast already runs", args: `{"startBroadcast":{}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING},
		{
			name: "no player configuration", args: `{"startBroadcast":{}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_PLAYER_CONFIG,
			snapshot: func() Snapshot {
				s := withoutBroadcast(liveActionSnapshot())
				s.Coordination.PlayerConfig = nil
				return s
			},
		},
		{
			name: "no session", args: `{"forceHackSuccess":{}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION,
			snapshot: func() Snapshot { return Snapshot{} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := liveActionSnapshot()
			if tt.snapshot != nil {
				snapshot = tt.snapshot()
			}
			h := liveHarness(t, snapshot)

			result := h.call(t, "perform_live_action", tt.args, dialogOnly)

			require.NotNil(t, result.Complete, "invalid input never asks")
			require.NotNil(t, result.Complete.Error)
			assert.Equal(t, tt.want, result.Complete.Error.GetCode(), result.Complete.Error.GetMessage())
			assert.Empty(t, h.overseer.recordedLiveCalls())
			assert.Empty(t, h.svc.waitingConfirmations())
		})
	}
}

// TestPerformLiveActionChecksTheHackStageBeforeAsking covers step 1 of the
// order of a confirmed call and FR-034 for the hacking actions: a failed-hack
// reset or a forced success with nothing to reset or force, on the terminal
// the players see now, is refused at once and never asks; one that applies
// describes the stage that holds.
func TestPerformLiveActionChecksTheHackStageBeforeAsking(t *testing.T) {
	const (
		reset = `{"resetFailedHack":{"terminalId":"t-gate"}}`
		force = `{"forceHackSuccess":{}}`
	)
	solved := HackView{Level: 2, AttemptsMax: 4, AttemptsLeft: 2, Solved: true}
	noTerminal := func() Snapshot {
		s := liveActionSnapshot()
		s.Coordination.Broadcast.ActiveTerminalID = nil
		s.PuzzleID = ""
		return s
	}
	refusals := []struct {
		name     string
		snapshot func() Snapshot
		args     string
		hack     *HackView
		want     agentv1.AgentErrorCode
		contains string
	}{
		{name: "reset without a broadcast", snapshot: noBroadcastSnapshot, args: reset, hack: &failedHack,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST},
		{name: "reset of a terminal the players do not see", args: `{"resetFailedHack":{"terminalId":"t-archive"}}`, hack: &failedHack,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: "«Архив смотрителя»"},
		{name: "reset with no terminal shown", snapshot: noTerminal, args: reset,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: "«Терминал шлюза»"},
		{name: "reset with no puzzle", args: reset,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: "нет взлома"},
		{name: "reset of a hack in progress", args: reset, hack: &runningHack,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: "3 из 4"},
		{name: "reset of a solved hack", args: reset, hack: &solved,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: "успешен"},
		{name: "force without a broadcast", snapshot: noBroadcastSnapshot, args: force, hack: &runningHack,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST},
		{name: "force with no terminal shown", snapshot: noTerminal, args: force,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: "ни одного терминала"},
		{name: "force with no puzzle", args: force,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: "нет взлома"},
		{name: "force of a solved hack", args: force, hack: &solved,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: "успешен"},
		{name: "force of a failed hack", args: force, hack: &failedHack,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: "reset_failed_hack"},
	}
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := liveActionSnapshot()
			if tt.snapshot != nil {
				snapshot = tt.snapshot()
			}
			h := liveActionCase{hack: tt.hack}.harness(t, snapshot)

			result := h.call(t, "perform_live_action", tt.args, dialogOnly)

			require.NotNil(t, result.Complete, "nothing to reset or force never asks")
			require.NotNil(t, result.Complete.Error)
			assert.Equal(t, tt.want, result.Complete.Error.GetCode(), result.Complete.Error.GetMessage())
			assert.Contains(t, result.Complete.Error.GetMessage(), tt.contains)
			assert.Empty(t, h.overseer.recordedLiveCalls())
			assert.Empty(t, h.svc.waitingConfirmations())
		})
	}

	described := []struct {
		name string
		args string
		hack HackView
		want []string
	}{
		{name: "reset of a locked-out hack", args: reset, hack: failedHack, want: []string{
			"Взлом терминала «Терминал шлюза»: заблокирован → новая головоломка",
			"Игроки смогут снова взломать терминал «Терминал шлюза»",
		}},
		{name: "force of a hack in progress", args: force, hack: runningHack, want: []string{
			"Взлом терминала «Терминал шлюза»: идёт → успешен",
			"Игроки получат доступ к терминалу «Терминал шлюза»",
		}},
	}
	for _, tt := range described {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := liveActionSnapshot()
			overseer := &fakeOverseer{snapshot: snapshot, play: liveActionCase{hack: &tt.hack}.view(snapshot)}

			confirmation := prepareLive(t, overseer, snapshot, tt.args)

			assert.Equal(t, tt.want, confirmation.Effects)
		})
	}
}

func noBroadcastSnapshot() Snapshot {
	return withoutBroadcast(liveActionSnapshot())
}

// TestPerformLiveActionChecksClaimsBeforeAsking covers step 1 of the order of
// a confirmed call, FR-028, and FR-036 for the player and character actions:
// a change the coordinator would refuse, by its own preconditions applied to
// the call's snapshot, is refused at once with a reason naming the player or
// character, and never asks the GM to confirm what App then refuses.
func TestPerformLiveActionChecksClaimsBeforeAsking(t *testing.T) {
	irmaLeft := func() Snapshot { return sessionLeft("ls-2")(liveActionSnapshot()) }
	tests := []struct {
		name     string
		snapshot func() Snapshot
		args     string
		want     agentv1.AgentErrorCode
		contains []string
	}{
		{
			name: "control for a player without a character", args: `{"setController":{"logicalSessionId":"ls-3"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Гость»", "нет персонажа"},
		},
		{
			name: "control for a disconnected player", snapshot: irmaLeft, args: `{"setController":{"logicalSessionId":"ls-2"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Ирма»", "не подключён"},
		},
		{
			name: "control without a broadcast", snapshot: noBroadcastSnapshot, args: `{"setController":{"logicalSessionId":"ls-2"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "assign to a player who has a character", args: `{"assignCharacter":{"logicalSessionId":"ls-2","characterId":"c-3"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Ирма»", "уже есть персонаж"},
		},
		{
			name: "assign a claimed character", args: `{"assignCharacter":{"logicalSessionId":"ls-3","characterId":"c-1"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Нора»", "move_character"},
		},
		{
			name: "assign without a broadcast", snapshot: noBroadcastSnapshot, args: `{"assignCharacter":{"logicalSessionId":"ls-3","characterId":"c-3"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "release from a player without a character", args: `{"releaseCharacter":{"logicalSessionId":"ls-3"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Гость»", "нет персонажа"},
		},
		{
			name: "release without a broadcast", snapshot: noBroadcastSnapshot, args: `{"releaseCharacter":{"logicalSessionId":"ls-2"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "move to a player who has a character", args: `{"moveCharacter":{"characterId":"c-3","destinationSessionId":"ls-1"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Нора»", "уже есть персонаж"},
		},
		{
			name: "move to the player who holds it", args: `{"moveCharacter":{"characterId":"c-2","destinationSessionId":"ls-2"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Ирма»", "уже есть персонаж"},
		},
		{
			name: "move without a broadcast", snapshot: noBroadcastSnapshot, args: `{"moveCharacter":{"characterId":"c-2","destinationSessionId":"ls-3"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "control for the player who already controls", args: `{"setController":{"logicalSessionId":"ls-1"}}`,
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Нора»", "уже управляющий"},
		},
		// Without a broadcast the coordinator refuses before it looks the IDs
		// up, so an unknown player or character reads NO_BROADCAST too.
		{
			name: "control for an unknown player without a broadcast", snapshot: noBroadcastSnapshot,
			args: `{"setController":{"logicalSessionId":"ls-9"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "assign an unknown character without a broadcast", snapshot: noBroadcastSnapshot,
			args: `{"assignCharacter":{"logicalSessionId":"ls-3","characterId":"c-9"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "assign to an unknown player without a broadcast", snapshot: noBroadcastSnapshot,
			args: `{"assignCharacter":{"logicalSessionId":"ls-9","characterId":"c-3"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "release from an unknown player without a broadcast", snapshot: noBroadcastSnapshot,
			args: `{"releaseCharacter":{"logicalSessionId":"ls-9"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "move an unknown character without a broadcast", snapshot: noBroadcastSnapshot,
			args: `{"moveCharacter":{"characterId":"c-9","destinationSessionId":"ls-3"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "move to an unknown player without a broadcast", snapshot: noBroadcastSnapshot,
			args: `{"moveCharacter":{"characterId":"c-2","destinationSessionId":"ls-9"}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		},
		{
			name: "a blank player is still a missing argument", snapshot: noBroadcastSnapshot,
			args: `{"releaseCharacter":{"logicalSessionId":"  "}}`, want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := liveActionSnapshot()
			if tt.snapshot != nil {
				snapshot = tt.snapshot()
			}
			h := liveHarness(t, snapshot)

			result := h.call(t, "perform_live_action", tt.args, dialogOnly)

			require.NotNil(t, result.Complete, "a change App refuses never asks")
			require.NotNil(t, result.Complete.Error)
			assert.Equal(t, tt.want, result.Complete.Error.GetCode(), result.Complete.Error.GetMessage())
			for _, part := range tt.contains {
				assert.Contains(t, result.Complete.Error.GetMessage(), part)
			}
			assert.Empty(t, h.overseer.recordedLiveCalls())
			assert.Empty(t, h.svc.waitingConfirmations())
		})
	}
}

// TestPerformLiveActionChecksTheRenameBeforeAsking covers step 1 of the order
// of a confirmed call and FR-022 for rename_logical_session: a fallback name
// over the coordinator's 80-rune cap is refused at once with LIMIT_EXCEEDED
// naming the limit, and one another player goes by with INVALID_ARGUMENT
// naming that player, so the GM never confirms a rename App refuses.
func TestPerformLiveActionChecksTheRenameBeforeAsking(t *testing.T) {
	tablet := func() Snapshot {
		s := liveActionSnapshot()
		s.Coordination.Sessions[1].FallbackName = "Планшет"
		return s
	}
	rename := func(id, name string) string {
		return fmt.Sprintf(`{"renameLogicalSession":{"logicalSessionId":%q,"fallbackName":%q}}`, id, name)
	}
	longest := strings.Repeat("ж", 80)
	tests := []struct {
		name     string
		snapshot func() Snapshot
		args     string
		want     agentv1.AgentErrorCode
		limit    string
		contains []string
	}{
		{
			name: "a name over the cap", args: rename("ls-3", longest+"ж"),
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED, limit: "fallbackName", contains: []string{"81", "80"},
		},
		{
			name: "the name of a player without a character", args: rename("ls-1", " Гость "),
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Гость»", `"ls-3"`},
		},
		{
			name: "the name of a player with a character", snapshot: tablet, args: rename("ls-3", "Планшет"),
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Планшет»", "«Ирма»", `"ls-2"`},
		},
		{
			name: "an unknown player", args: rename("ls-9", "Планшет"),
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, contains: []string{`"ls-9"`},
		},
		// The coordinator applies nothing for the player's own name, so
		// there is nothing to confirm.
		{
			name: "the player's own name", args: rename("ls-3", " Гость "),
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Гость»", `"ls-3"`, "уже носит имя"},
		},
		{
			name: "the own name of a player with a character", snapshot: tablet, args: rename("ls-2", "Планшет"),
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Ирма»", "«Планшет»", "уже носит имя"},
		},
		{
			name: "the player's own name without a broadcast", snapshot: noBroadcastSnapshot, args: rename("ls-3", "Гость"),
			want: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Гость»", "уже носит имя"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := liveActionSnapshot()
			if tt.snapshot != nil {
				snapshot = tt.snapshot()
			}
			h := liveHarness(t, snapshot)

			result := h.call(t, "perform_live_action", tt.args, dialogOnly)

			require.NotNil(t, result.Complete, "a rename App refuses never asks")
			require.NotNil(t, result.Complete.Error)
			assert.Equal(t, tt.want, result.Complete.Error.GetCode(), result.Complete.Error.GetMessage())
			assert.Equal(t, tt.limit, result.Complete.Error.GetLimit())
			for _, part := range tt.contains {
				assert.Contains(t, result.Complete.Error.GetMessage(), part)
			}
			assert.Empty(t, h.overseer.recordedLiveCalls())
			assert.Empty(t, h.svc.waitingConfirmations())
		})
	}

	t.Run("a name at the cap asks", func(t *testing.T) {
		confirmation := prepareLive(t, &fakeOverseer{snapshot: liveActionSnapshot()}, liveActionSnapshot(), rename("ls-3", " "+longest+" "))
		assert.Contains(t, confirmation.Effects, EffectLine("Игрок", "«Гость»", Quote(longest)))
	})
}

// TestPerformLiveActionClaimTakenMeanwhileIsWithdrawn covers FR-036 for the
// character actions: while Claude's assignment or move of a free character
// waits for the GM, a player picks that character, or another client's
// change gives it to someone. The confirmation describes the character as
// free, so it is withdrawn and nothing reaches App; otherwise a move would
// take the character from a player the GM never saw.
func TestPerformLiveActionClaimTakenMeanwhileIsWithdrawn(t *testing.T) {
	tests := map[string]string{
		"assign": `{"assignCharacter":{"logicalSessionId":"ls-3","characterId":"c-3"}}`,
		"move":   `{"moveCharacter":{"characterId":"c-3","destinationSessionId":"ls-3"}}`,
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			h := liveHarness(t, liveActionSnapshot())
			first := h.call(t, "perform_live_action", args, dialogOnly)
			require.NotNil(t, first.InputRequired)

			claimed := claimCharacter("c-3", "ls-4")(liveActionSnapshot())
			h.overseer.set(claimed)
			h.svc.OnState(claimed)
			result, err := h.svc.CallTool(t.Context(), ToolCall{
				Tool: "perform_live_action", Arguments: json.RawMessage(args), Capabilities: dialogOnly,
				Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
			})

			require.NoError(t, err)
			require.NotNil(t, result.Complete)
			outcome := outcomeOf(t, result.Complete.Result)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
			assert.False(t, outcome.GetApplied())
			assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing reaches App")
		})
	}
}

// TestPerformLiveActionDescribesControlChanges covers FR-034 for the
// character actions: besides the character, the confirmation names every
// change of control and every player who becomes an observer, as the
// coordinator applies them. Releasing or moving the controller's character
// clears control, a move never hands control over, and the first character
// of a connected player becomes control when nobody controls.
func TestPerformLiveActionDescribesControlChanges(t *testing.T) {
	noController := func() Snapshot {
		s := liveActionSnapshot()
		s.Coordination.Broadcast.ControllerSessionID = nil
		return s
	}
	guestLeft := func() Snapshot { return sessionLeft("ls-3")(noController()) }
	tests := []struct {
		name     string
		snapshot func() Snapshot
		args     string
		want     []string
	}{
		{
			name: "release the controller's character",
			args: `{"releaseCharacter":{"logicalSessionId":"ls-1"}}`,
			want: []string{"Игрок «ls-1»: «Нора» → без персонажа", "Управляющий: «Нора» → нет"},
		},
		{
			name: "release an observer's character",
			args: `{"releaseCharacter":{"logicalSessionId":"ls-2"}}`,
			want: []string{"Игрок «ls-2»: «Ирма» → без персонажа"},
		},
		{
			name: "move the controller's character",
			args: `{"moveCharacter":{"characterId":"c-1","destinationSessionId":"ls-3"}}`,
			want: []string{
				"Персонаж «Нора»: игрок «ls-1» → игрок «Гость»", "Управляющий: «Нора» → нет", "«Гость» станет наблюдателем",
			},
		},
		{
			name: "move an observer's character",
			args: `{"moveCharacter":{"characterId":"c-2","destinationSessionId":"ls-3"}}`,
			want: []string{"Персонаж «Ирма»: игрок «ls-2» → игрок «Гость»", "«Гость» станет наблюдателем"},
		},
		{
			name: "move a free character while nobody controls", snapshot: noController,
			args: `{"moveCharacter":{"characterId":"c-3","destinationSessionId":"ls-3"}}`,
			want: []string{"Персонаж «Вера»: не назначен → игрок «Гость»", "«Гость» станет наблюдателем"},
		},
		{
			name: "assign while someone controls",
			args: `{"assignCharacter":{"logicalSessionId":"ls-3","characterId":"c-3"}}`,
			want: []string{"Игрок «Гость»: без персонажа → «Вера»", "«Гость» станет наблюдателем"},
		},
		{
			name: "assign to a connected player while nobody controls", snapshot: noController,
			args: `{"assignCharacter":{"logicalSessionId":"ls-3","characterId":"c-3"}}`,
			want: []string{"Игрок «Гость»: без персонажа → «Вера»", "Управляющий: нет → «Гость»"},
		},
		{
			name: "assign to a disconnected player while nobody controls", snapshot: guestLeft,
			args: `{"assignCharacter":{"logicalSessionId":"ls-3","characterId":"c-3"}}`,
			want: []string{"Игрок «Гость»: без персонажа → «Вера»", "«Гость» станет наблюдателем"},
		},
		{
			name: "hand control over",
			args: `{"setController":{"logicalSessionId":"ls-2"}}`,
			want: []string{"Управляющий: «Нора» → «Ирма»", "«Нора» станет наблюдателем"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := liveActionSnapshot()
			if tt.snapshot != nil {
				snapshot = tt.snapshot()
			}

			confirmation := prepareLive(t, &fakeOverseer{snapshot: snapshot}, snapshot, tt.args)

			assert.Equal(t, tt.want, confirmation.Effects)
		})
	}
}

// TestPerformLiveActionLogsSafeTargets checks the agent.request record of a
// live action: its category and IDs, never display names.
func TestPerformLiveActionLogsSafeTargets(t *testing.T) {
	h := liveHarness(t, liveActionSnapshot())

	h.call(t, "perform_live_action", `{"setController":{"logicalSessionId":"ls-2"}}`, dialogOnly)

	records := h.sink.events(recordRequest)
	require.Len(t, records, 1)
	assert.Equal(t, "set_controller", records[0].fields["action"])
	assert.Equal(t, []string{"ls-2"}, records[0].fields["target_ids"])
	encoded, err := json.Marshal(h.sink.all())
	require.NoError(t, err)
	for _, name := range []string{"Ирма", "Нора", "Терминал шлюза"} {
		assert.NotContains(t, string(encoded), name)
	}
	assert.True(t, slices.ContainsFunc(h.sink.all(), func(record logRecord) bool { return record.event == recordRequest }))
}

// T203 (US4, FR-034, FR-036): the actions of one GM request share one
// confirmation and apply in order, each at the revisions the earlier ones
// reached.
func TestPerformLiveActionBatchAsksOnceAndAppliesInOrder(t *testing.T) {
	const batch = `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_APPROVE"},` +
		`"then":[{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"}}]}`
	// approvalMoves answers the approval as App does: the facility moves on
	// to revision 8, plus extra changes someone else makes meanwhile.
	approvalMoves := func(h *serviceHarness, extra int) {
		h.overseer.liveAnswer = func(liveCall) LiveResult {
			next := facilityChange(h.overseer.Snapshot())
			for range extra {
				next = facilityChange(next)
			}
			h.overseer.set(next)
			return LiveResult{OK: true, Facility: &domain.FacilityOperationResult{
				OK: true, Changed: true, PreviousFacilityRevision: 7, ResultingFacilityRevision: 8, SessionRevision: 13,
			}}
		}
	}

	t.Run("one confirmation names every action", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())

		result := h.call(t, "perform_live_action", batch, dialogOnly)

		require.NotNil(t, result.InputRequired)
		for _, line := range []string{
			"Действие 1: Одобрить запрос «Открыть гермодверь»",
			"Действие 2: Перевести устройство «Турель Т-3» в состояние «Тревога»",
			"Турель Т-3: Дежурство → Тревога",
		} {
			assert.Contains(t, result.InputRequired.Message, line)
		}
		assert.Empty(t, h.overseer.recordedLiveCalls(), "nothing applies before the GM confirms")
		assert.Len(t, h.svc.waitingConfirmations(), 1, "one confirmation")
	})

	t.Run("confirmed, they apply in order", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		approvalMoves(h, 0)

		_, complete := h.confirmCall(t, "perform_live_action", batch, DecisionConfirm)

		require.False(t, complete.IsError(), "%v", complete.Error)
		calls := h.overseer.recordedLiveCalls()
		require.Len(t, calls, 2)
		assert.Equal(t, call("ResolveCommandExecution", "req-1", domain.CommandExecutionApprove), calls[0])
		require.Equal(t, "ForceFacilityDeviceState", calls[1].method)
		assert.Equal(t, uint64(8), calls[1].args[0].(FacilityPlay).ExpectedFacilityRevision,
			"the second action applies at the revision the first reached")
		result := complete.Result.(*agentv1.LiveActionResult)
		assert.True(t, result.GetOutcome().GetApplied())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, result.GetOutcome().GetConfirmation())
		assert.Equal(t, uint32(2), result.GetAppliedActions())
		assert.Contains(t, result.GetOutcome().GetEffects(), "Турель Т-3: Дежурство → Тревога")
	})

	t.Run("declined, nothing applies", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())

		_, complete := h.confirmCall(t, "perform_live_action", batch, DecisionDecline)

		assert.Empty(t, h.overseer.recordedLiveCalls())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcomeOf(t, complete.Result).GetConfirmation())
	})

	t.Run("a change while it waits withdraws every action", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		asked := h.call(t, "perform_live_action", batch, dialogOnly)
		require.NotNil(t, asked.InputRequired)

		changed := facilityChange(liveActionSnapshot())
		h.overseer.set(changed)
		h.svc.OnState(changed)

		p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
		assert.Empty(t, h.overseer.recordedLiveCalls())
	})

	t.Run("someone else changing what a later action depends on stops it", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		approvalMoves(h, 1)

		_, complete := h.confirmCall(t, "perform_live_action", batch, DecisionConfirm)

		assert.Len(t, h.overseer.recordedLiveCalls(), 1, "only the first action applied")
		result := complete.Result.(*agentv1.LiveActionResult)
		outcome := result.GetOutcome()
		assert.False(t, outcome.GetApplied())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation(),
			"the GM confirmed and a change applied, so the outcome is never STALE")
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, outcome.GetError().GetCode())
		assert.Contains(t, outcome.GetError().GetMessage(), "Действие 2 из 2")
		assert.Contains(t, outcome.GetError().GetMessage(), "Действие 1 применено, его изменения остались; следующие не применены.")
		// Fourth code review (SC-008): the stopped action's refusal does
		// not say that nothing changed.
		assert.Contains(t, outcome.GetError().GetMessage(), "само оно не применено")
		assert.NotContains(t, strings.ToLower(outcome.GetError().GetMessage()), "ничего не")
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		records := h.sink.events("agent.outcome")
		require.NotEmpty(t, records)
		last := records[len(records)-1].fields
		assert.Equal(t, "partially_applied", last["outcome"], "the record never denies a change that happened (SC-008)")
		assert.Equal(t, uint32(1), last["applied_actions"])
	})

	// Independent check of Phase 20 (FR-007, FR-036, FR-056): a stop while
	// the batch applies ends it CONFIRMED with what applied, never
	// WITHDRAWN, which would deny the change that happened.
	t.Run("a stop part way leaves the applied actions reported", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.liveAnswer = func(liveCall) LiveResult {
			h.svc.HaltApplies()
			return LiveResult{OK: true}
		}

		_, complete := h.confirmCall(t, "perform_live_action", batch, DecisionConfirm)

		assert.Len(t, h.overseer.recordedLiveCalls(), 1, "nothing applies after the stop")
		result := complete.Result.(*agentv1.LiveActionResult)
		outcome := result.GetOutcome()
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
		assert.False(t, outcome.GetApplied())
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		assert.Contains(t, outcome.GetError().GetMessage(), "доступ для Claude выключен")
		assert.NotContains(t, outcome.GetEffects(), "Турель Т-3: Дежурство → Тревога", "the effects are those that applied")
		records := h.sink.events("agent.outcome")
		require.NotEmpty(t, records)
		assert.Equal(t, "partially_applied", records[len(records)-1].fields["outcome"])
	})

	runLiveBatchLaterActionSubtests(t)
	runLiveBatchPartialResultSubtests(t)
	runLiveBatchForesightSubtests(t)
	runLiveBatchStopSubtests(t)
}

// liveBatchShowArchive opens perform_live_action arguments whose first action
// shows the archive terminal; a test appends the actions that follow it.
const liveBatchShowArchive = `{"activateTerminal":{"terminalId":"t-archive","onExistingProgress":"PROGRESS_CHOICE_PRESERVE"},`

// runLiveBatchLaterActionSubtests runs the subtests of
// TestPerformLiveActionBatchAsksOnceAndAppliesInOrder in which later actions
// are described, guarded, and applied on the state the earlier ones leave,
// and in which the request ends part way.
func runLiveBatchLaterActionSubtests(t *testing.T) {
	// T214 (FR-034, US4): a later action is described on the state the
	// earlier ones leave, so showing a terminal after approving the waiting
	// request does not say it cancels that request, and it applies.
	t.Run("a decision, then a terminal change, applies in full", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.liveAnswer = func(call liveCall) LiveResult {
			if call.method == "ResolveCommandExecution" {
				decided := h.overseer.Snapshot()
				decided.Coordination = domain.CloneMasterCoordinationState(decided.Coordination)
				decided.Coordination.PendingCommandExecution = nil
				h.overseer.set(decided)
			}
			return LiveResult{OK: true}
		}
		const approveThenShow = `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_APPROVE"},` +
			`"then":[{"activateTerminal":{"terminalId":"t-archive","onExistingProgress":"PROGRESS_CHOICE_PRESERVE"}}]}`

		message, complete := h.confirmCall(t, "perform_live_action", approveThenShow, DecisionConfirm)

		assert.Contains(t, message, "Действие 2: Показать игрокам терминал «Архив смотрителя»")
		assert.NotContains(t, message, "Запрос игрока «Открыть гермодверь»: ждёт решения → отменён",
			"the first action decides the request, so the second does not cancel it")
		assert.Equal(t, []liveCall{
			call("ResolveCommandExecution", "req-1", domain.CommandExecutionApprove),
			call("RequestTerminalActivation", "t-archive"),
		}, h.overseer.recordedLiveCalls())
		result := complete.Result.(*agentv1.LiveActionResult)
		assert.True(t, result.GetOutcome().GetApplied(), "%v", result.GetOutcome().GetError())
		assert.Equal(t, uint32(2), result.GetAppliedActions())
	})

	t.Run("an action the batch already took is refused before asking", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		const twice = `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_APPROVE"},` +
			`"then":[{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_REJECT"}}]}`

		complete := h.complete(t, "perform_live_action", twice)

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, complete.Error.GetCode())
		assert.True(t, strings.HasPrefix(complete.Error.GetMessage(), "Действие 2 из 2: "), complete.Error.GetMessage())
		assert.Empty(t, h.overseer.recordedLiveCalls())
	})

	// T213 (FR-056, SC-008): a batch that applies without asking and whose
	// request ends after its first action answers with what applied, and its
	// record never says the call was cancelled.
	t.Run("a request that ends part way reports what applied", func(t *testing.T) {
		h := liveHarness(t, withoutBroadcast(liveActionSnapshot()))
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			cancel()
			return domain.FacilityOperationResult{OK: true, Changed: true}
		}
		const both = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"lamp","stateId":"off","basedOnFacilityRevision":"7"}}]}`

		answer, err := h.svc.CallTool(ctx, ToolCall{Tool: "perform_live_action", Arguments: json.RawMessage(both)})

		require.NoError(t, err, "a change applied, so the call answers with its result")
		require.NotNil(t, answer.Complete)
		assert.Len(t, h.overseer.recordedLiveCalls(), 1, "nothing applies after the request ends")
		result := answer.Complete.Result.(*agentv1.LiveActionResult)
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		assert.False(t, result.GetOutcome().GetApplied())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, result.GetOutcome().GetConfirmation(),
			"the change applied without asking")
		assert.Contains(t, result.GetOutcome().GetError().GetMessage(), "запрос Claude отменён")
		assert.Contains(t, result.GetOutcome().GetEffects(), "Турель Т-3: Дежурство → Тревога")
		records := h.sink.events("agent.outcome")
		require.Len(t, records, 1)
		assert.Equal(t, "partially_applied", records[0].fields["outcome"])
		assert.Equal(t, uint32(1), records[0].fields["applied_actions"])
		assert.Equal(t, "rejected", records[0].fields["failure"], "not cancelled: its change stays")
	})

	// Code review (FR-036): a command-state reset saves the session without
	// a facility result; the scene reset after it is not stopped by the
	// batch's own session change.
	t.Run("a command-state reset, then a scene reset, applies in full", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.liveAnswer = func(liveCall) LiveResult {
			saved := h.overseer.Snapshot()
			saved.SessionRevision++
			h.overseer.set(saved)
			return LiveResult{OK: true}
		}
		const resets = `{"resetCommandState":{"terminalId":"t-gate","commandId":"cmd-open"},` +
			`"then":[{"resetScene":{"basedOnSessionRevision":"12","basedOnFacilityRevision":"7"}}]}`

		_, complete := h.confirmCall(t, "perform_live_action", resets, DecisionConfirm)

		require.Nil(t, complete.Error)
		result := complete.Result.(*agentv1.LiveActionResult)
		assert.True(t, result.GetOutcome().GetApplied())
		assert.Equal(t, uint32(2), result.GetAppliedActions())
		assert.Len(t, h.overseer.recordedLiveCalls(), 2)
	})

	// Code review (FR-034): a later action is described and guarded on the
	// state the earlier ones leave. Stopping the broadcast after showing
	// another terminal waits for the GM and applies, rather than reading
	// the terminal the players leave.
	t.Run("a terminal change, then stopping the broadcast, applies in full", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.liveAnswer = func(call liveCall) LiveResult {
			if call.method == "RequestTerminalActivation" {
				shown := h.overseer.Snapshot()
				shown.Coordination = domain.CloneMasterCoordinationState(shown.Coordination)
				archive := "t-archive"
				shown.Coordination.Broadcast.ActiveTerminalID = &archive
				shown.Coordination.PendingCommandExecution = nil
				shown.PuzzleID = ""
				h.overseer.set(shown)
			}
			return LiveResult{OK: true}
		}

		message, complete := h.confirmCall(t, "perform_live_action", liveBatchShowArchive+`"then":[{"stopBroadcast":{}}]}`, DecisionConfirm)

		require.Nil(t, complete.Error, "asked: %s", message)
		result := complete.Result.(*agentv1.LiveActionResult)
		assert.True(t, result.GetOutcome().GetApplied())
		assert.Equal(t, uint32(2), result.GetAppliedActions())
		calls := h.overseer.recordedLiveCalls()
		require.Len(t, calls, 2)
		assert.Equal(t, "EndBroadcast", calls[1].method)
	})

	// Code review (FR-034): approving a «НАЗАД» return moves the players, so
	// the action after it is described and guarded on the terminal they
	// return to.
	t.Run("an approved return, then stopping the broadcast, applies in full", func(t *testing.T) {
		returning := liveActionSnapshot()
		returning.Coordination = domain.CloneMasterCoordinationState(returning.Coordination)
		returning.Coordination.PendingCommandExecution = nil
		returning.Coordination.PendingTerminalNavigation = &domain.MasterPendingTerminalNavigation{
			RequestID: "nav-1", BroadcastID: returning.Coordination.Broadcast.ID, Direction: domain.TerminalNavigationReturn,
			SourceTerminalID: "t-gate", TargetTerminalID: "t-archive", RouteDepth: 1,
		}
		returning.ReturnRoute = []string{"t-archive"}
		h := liveHarness(t, returning)
		h.overseer.liveAnswer = func(call liveCall) LiveResult {
			if call.method == "ResolveTerminalNavigation" {
				returned := h.overseer.Snapshot()
				returned.Coordination = domain.CloneMasterCoordinationState(returned.Coordination)
				archive := "t-archive"
				returned.Coordination.Broadcast.ActiveTerminalID = &archive
				returned.Coordination.PendingTerminalNavigation = nil
				returned.ReturnRoute = nil
				returned.PuzzleID = ""
				h.overseer.set(returned)
			}
			return LiveResult{OK: true}
		}
		const approveThenStop = `{"decidePlayerRequest":{"requestId":"nav-1","decision":"REQUEST_DECISION_APPROVE"},` +
			`"then":[{"stopBroadcast":{}}]}`

		message, complete := h.confirmCall(t, "perform_live_action", approveThenStop, DecisionConfirm)

		require.Nil(t, complete.Error, "asked: %s", message)
		result := complete.Result.(*agentv1.LiveActionResult)
		assert.True(t, result.GetOutcome().GetApplied())
		assert.Equal(t, uint32(2), result.GetAppliedActions())
	})

	// Second code review (FR-029, FR-036): a player request that arrives
	// while the batch waits keeps it valid, as it keeps one action valid; the
	// terminal change then cancels it, as its confirmation says.
	t.Run("a player request that arrives while it waits does not stop it", func(t *testing.T) {
		quiet := liveActionSnapshot()
		quiet.Coordination = domain.CloneMasterCoordinationState(quiet.Coordination)
		quiet.Coordination.PendingCommandExecution = nil
		h := liveHarness(t, quiet)
		const forceThenShow = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"activateTerminal":{"terminalId":"t-archive","onExistingProgress":"PROGRESS_CHOICE_PRESERVE"}}]}`
		first := h.call(t, "perform_live_action", forceThenShow, dialogOnly)
		require.NotNil(t, first.InputRequired)

		arrived := liveActionSnapshot()
		h.overseer.set(arrived)
		h.svc.OnState(arrived)
		answer, err := h.svc.CallTool(t.Context(), ToolCall{
			Tool: "perform_live_action", Arguments: json.RawMessage(forceThenShow), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
		})

		require.NoError(t, err)
		require.NotNil(t, answer.Complete)
		require.Nil(t, answer.Complete.Error)
		result := answer.Complete.Result.(*agentv1.LiveActionResult)
		assert.True(t, result.GetOutcome().GetApplied())
		assert.Equal(t, uint32(2), result.GetAppliedActions())
		// Third code review: the result says what applied, the request the
		// terminal change cancelled included.
		assert.Contains(t, result.GetOutcome().GetEffects(), "Запрос игрока «Открыть гермодверь»: ждёт решения → отменён")
	})
}

// runLiveBatchPartialResultSubtests runs the subtests of
// TestPerformLiveActionBatchAsksOnceAndAppliesInOrder in which a batch that
// panics or stops part way reports what applied, and its result keeps the
// newest facility result.
func runLiveBatchPartialResultSubtests(t *testing.T) {
	// Third code review (FR-036, SC-008): a panic after the batch stopped
	// part way, or after every action applied, does not make the result
	// deny the changes that stay.
	t.Run("a panic after the batch stopped part way reports what applied", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		calls := 0
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			calls++
			if calls == 1 {
				return domain.FacilityOperationResult{OK: true, Changed: true}
			}
			// The batch reads the situation once, then its result's
			// revisions fail.
			h.overseer.changeAfterNextSnapshot(func() {
				h.overseer.changeAfterNextSnapshot(func() { panic("the state failed unexpectedly") })
			})
			return domain.FacilityOperationResult{Failure: domain.FacilityFailurePreconditionFailed, PreviousFacilityRevision: 7, ResultingFacilityRevision: 7}
		}
		const both = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"lamp","stateId":"off","basedOnFacilityRevision":"7"}}]}`

		_, complete := h.confirmCall(t, "perform_live_action", both, DecisionConfirm)

		result := complete.Result.(*agentv1.LiveActionResult)
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, result.GetOutcome().GetError().GetCode())
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		assert.Equal(t, []string{"Турель Т-3: Дежурство → Тревога"}, result.GetOutcome().GetEffects())
		records := h.sink.events("agent.outcome")
		require.Len(t, records, 1)
		assert.Equal(t, "partially_applied", records[0].fields["outcome"])
	})

	// Fourth code review (SC-008): an action counts as applied as soon as
	// App applied it, so a panic reading the state right after it still
	// reports it.
	t.Run("a panic right after the first action applied reports it", func(t *testing.T) {
		h := liveHarness(t, withoutBroadcast(liveActionSnapshot()))
		calls := 0
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			calls++
			if calls == 1 {
				h.overseer.changeAfterNextSnapshot(func() { panic("the state failed unexpectedly") })
			}
			return domain.FacilityOperationResult{OK: true, Changed: true}
		}
		const both = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"lamp","stateId":"off","basedOnFacilityRevision":"7"}}]}`

		answer, err := h.svc.CallTool(t.Context(), ToolCall{Tool: "perform_live_action", Arguments: json.RawMessage(both)})

		require.NoError(t, err)
		require.NotNil(t, answer.Complete)
		result := answer.Complete.Result.(*agentv1.LiveActionResult)
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		assert.Equal(t, []string{"Турель Т-3: Дежурство → Тревога"}, result.GetOutcome().GetEffects())
		records := h.sink.events("agent.outcome")
		require.Len(t, records, 1)
		assert.Equal(t, "partially_applied", records[0].fields["outcome"])
	})

	// Fourth code review: the result carries the facility result of the
	// newest action that had one, not only the last action's.
	t.Run("the result keeps the newest facility result", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			return domain.FacilityOperationResult{OK: true, Changed: true, PreviousFacilityRevision: 7, ResultingFacilityRevision: 8}
		}
		const forceThenReset = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"resetCommandState":{"terminalId":"t-gate","commandId":"cmd-open"}}]}`

		_, complete := h.confirmCall(t, "perform_live_action", forceThenReset, DecisionConfirm)

		require.Nil(t, complete.Error)
		result := complete.Result.(*agentv1.LiveActionResult)
		assert.Equal(t, uint32(2), result.GetAppliedActions())
		assert.Equal(t, uint64(8), result.GetFacilityResult().GetResultingFacilityRevision())
	})

	// Fifth code review (FR-029, FR-036): only an action that saves the
	// session moves the batch's session revision on, so a save someone else
	// makes while a controller change applies stops the scene reset after it.
	t.Run("someone else's session save during a controller change stops a scene reset", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.liveAnswer = func(liveCall) LiveResult {
			saved := h.overseer.Snapshot()
			saved.SessionRevision++
			h.overseer.set(saved)
			return LiveResult{OK: true}
		}
		const controlThenReset = `{"setController":{"logicalSessionId":"ls-2"},` +
			`"then":[{"resetScene":{"basedOnSessionRevision":"12","basedOnFacilityRevision":"7"}}]}`

		message, complete := h.confirmCall(t, "perform_live_action", controlThenReset, DecisionConfirm)

		result, ok := complete.Result.(*agentv1.LiveActionResult)
		require.True(t, ok, "asked: %s", message)
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		assert.Contains(t, result.GetOutcome().GetError().GetMessage(), "Действие 2 из 2")
		assert.Len(t, h.overseer.recordedLiveCalls(), 1, "the scene reset never reaches App")
	})

	// Fifth code review (SC-008): a panic reading the situation of a stopped
	// batch still reports what applied.
	t.Run("a panic reading a stopped batch's situation reports what applied", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		calls := 0
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			calls++
			if calls == 1 {
				return domain.FacilityOperationResult{OK: true, Changed: true}
			}
			// The situation fails, and so does reading it again.
			h.overseer.changeAfterNextSnapshot(func() {
				h.overseer.changeAfterNextSnapshot(func() { panic("the state failed again") })
				panic("the state failed unexpectedly")
			})
			return domain.FacilityOperationResult{Failure: domain.FacilityFailurePreconditionFailed, PreviousFacilityRevision: 7, ResultingFacilityRevision: 7}
		}
		const both = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"lamp","stateId":"off","basedOnFacilityRevision":"7"}}]}`

		_, complete := h.confirmCall(t, "perform_live_action", both, DecisionConfirm)

		result := complete.Result.(*agentv1.LiveActionResult)
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		records := h.sink.events("agent.outcome")
		require.Len(t, records, 1)
		assert.Equal(t, "partially_applied", records[0].fields["outcome"])
	})
}

// runLiveBatchForesightSubtests runs the subtests of
// TestPerformLiveActionBatchAsksOnceAndAppliesInOrder about what a batch
// foresees: a cleared screen or a forced hack success lets a later terminal
// change apply, while a broadcast start or end, a forced hack success, and a
// terminal change make some later actions impossible. It also covers how a
// refused first action and a panic after the last action are reported.
func runLiveBatchForesightSubtests(t *testing.T) {
	// Fifth code review: a first action App refuses is named as any other.
	t.Run("a first action App refuses is named", func(t *testing.T) {
		h := liveHarness(t, withoutBroadcast(liveActionSnapshot()))
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			return domain.FacilityOperationResult{Failure: domain.FacilityFailurePreconditionFailed, PreviousFacilityRevision: 7, ResultingFacilityRevision: 7}
		}
		const both = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"lamp","stateId":"off","basedOnFacilityRevision":"7"}}]}`

		complete := h.complete(t, "perform_live_action", both)

		require.NotNil(t, complete.Error)
		assert.True(t, strings.HasPrefix(complete.Error.GetMessage(), "Действие 1 из 2 («"), complete.Error.GetMessage())
	})

	// Fifth code review (FR-034): a cleared screen shows no hack, so showing
	// a terminal after clearing it is not refused.
	t.Run("clearing the screen, then showing a terminal, applies in full", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.liveAnswer = func(call liveCall) LiveResult {
			shown := h.overseer.Snapshot()
			shown.Coordination = domain.CloneMasterCoordinationState(shown.Coordination)
			shown.Coordination.PendingCommandExecution = nil
			shown.PuzzleID = ""
			shown.Coordination.Broadcast.ActiveTerminalID = nil
			if call.method == "RequestTerminalActivation" {
				archive := "t-archive"
				shown.Coordination.Broadcast.ActiveTerminalID = &archive
			}
			h.overseer.set(shown)
			return LiveResult{OK: true}
		}
		const clearThenShow = `{"clearTerminal":{"onExistingProgress":"PROGRESS_CHOICE_DISCARD"},` +
			`"then":[{"activateTerminal":{"terminalId":"t-archive"}}]}`

		message, complete := h.confirmCall(t, "perform_live_action", clearThenShow, DecisionConfirm)

		require.Nil(t, complete.Error, "asked: %s", message)
		result := complete.Result.(*agentv1.LiveActionResult)
		assert.True(t, result.GetOutcome().GetApplied())
		assert.Equal(t, uint32(2), result.GetAppliedActions())
	})

	t.Run("a panic after every action applied still reports them", func(t *testing.T) {
		h := liveHarness(t, withoutBroadcast(liveActionSnapshot()))
		calls := 0
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			calls++
			if calls == 2 {
				// The batch then reads the situation, which fails.
				h.overseer.changeAfterNextSnapshot(func() { panic("the state failed unexpectedly") })
			}
			return domain.FacilityOperationResult{OK: true, Changed: true}
		}
		const both = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"lamp","stateId":"off","basedOnFacilityRevision":"7"}}]}`

		answer, err := h.svc.CallTool(t.Context(), ToolCall{Tool: "perform_live_action", Arguments: json.RawMessage(both)})

		require.NoError(t, err)
		require.NotNil(t, answer.Complete)
		result := answer.Complete.Result.(*agentv1.LiveActionResult)
		assert.True(t, result.GetOutcome().GetApplied())
		assert.Equal(t, uint32(2), result.GetAppliedActions())
		records := h.sink.events("agent.outcome")
		require.Len(t, records, 1)
		assert.Equal(t, "applied", records[0].fields["outcome"])
	})

	// Third code review (FR-034, FR-036): a forced hack success is foreseen,
	// so a terminal change after it no longer names the hack and applies.
	inPlay := func(h *serviceHarness) {
		hack := runningHack
		h.overseer.setPlay(PlayView{TerminalID: "t-gate", Hack: &hack})
	}
	t.Run("a forced hack success, then a terminal change, applies in full", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		inPlay(h)
		h.overseer.liveAnswer = func(call liveCall) LiveResult {
			if call.method == "ForceHackSuccess" {
				solved := h.overseer.Snapshot()
				solved.PuzzleStage = PuzzleSolved
				h.overseer.set(solved)
				hack := runningHack
				hack.Solved = true
				h.overseer.setPlay(PlayView{TerminalID: "t-gate", Hack: &hack})
			}
			return LiveResult{OK: true}
		}
		const solveThenShow = `{"forceHackSuccess":{},` +
			`"then":[{"activateTerminal":{"terminalId":"t-archive","onExistingProgress":"PROGRESS_CHOICE_PRESERVE"}}]}`

		message, complete := h.confirmCall(t, "perform_live_action", solveThenShow, DecisionConfirm)

		assert.NotContains(t, message, "Незавершённый взлом", "the hack is solved by then")
		require.Nil(t, complete.Error, "asked: %s", message)
		result := complete.Result.(*agentv1.LiveActionResult)
		assert.True(t, result.GetOutcome().GetApplied())
		assert.Equal(t, uint32(2), result.GetAppliedActions())
	})

	t.Run("a hack action after a forced hack success is refused before asking", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		inPlay(h)

		result := h.call(t, "perform_live_action", `{"forceHackSuccess":{},"then":[{"forceHackSuccess":{}}]}`, dialogOnly)

		require.NotNil(t, result.Complete, "the GM is never asked")
		require.NotNil(t, result.Complete.Error)
		assert.Contains(t, result.Complete.Error.GetMessage(), "Действие 2 из 2")
		assert.Contains(t, result.Complete.Error.GetMessage(), "Передайте это действие отдельным вызовом")
		assert.Empty(t, h.overseer.recordedLiveCalls())
	})

	// Second code review (FR-034): what follows the start or the end of the
	// broadcast is not foreseen, so that change must come last.
	for name, args := range map[string]struct {
		snapshot Snapshot
		batch    string
	}{
		"a broadcast start before a terminal change": {
			snapshot: withoutBroadcast(liveActionSnapshot()),
			batch:    `{"startBroadcast":{},"then":[{"activateTerminal":{"terminalId":"t-archive"}}]}`,
		},
		"a broadcast end before a scene reset": {
			snapshot: liveActionSnapshot(),
			batch:    `{"stopBroadcast":{},"then":[{"resetScene":{"basedOnSessionRevision":"12","basedOnFacilityRevision":"7"}}]}`,
		},
	} {
		t.Run(name+" is refused before asking", func(t *testing.T) {
			h := liveHarness(t, args.snapshot)

			result := h.call(t, "perform_live_action", args.batch, dialogOnly)

			require.NotNil(t, result.Complete, "the GM is never asked")
			require.NotNil(t, result.Complete.Error)
			assert.Contains(t, result.Complete.Error.GetMessage(), "Действие 1 из 2")
			assert.Contains(t, result.Complete.Error.GetMessage(), "последним действием")
			assert.Empty(t, h.overseer.recordedLiveCalls())
			assert.Empty(t, h.svc.waitingConfirmations())
		})
	}

	// Code review (FR-034, FR-017): what a terminal change makes impossible
	// is refused before the GM is asked.
	refusedAfterAMove := map[string]struct {
		then string
		want string
	}{
		"a decision about the request it cancels": {
			then: `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_APPROVE"}}`,
		},
		"a hack action on the terminal it shows": {
			then: `{"forceHackSuccess":{}}`, want: "Передайте это действие отдельным вызовом",
		},
		"another terminal change": {
			then: `{"clearTerminal":{"onExistingProgress":"PROGRESS_CHOICE_DISCARD"}}`, want: "Передайте это действие отдельным вызовом",
		},
	}
	for name, tt := range refusedAfterAMove {
		t.Run("a terminal change, then "+name+", is refused before asking", func(t *testing.T) {
			h := liveHarness(t, liveActionSnapshot())

			result := h.call(t, "perform_live_action", liveBatchShowArchive+`"then":[`+tt.then+`]}`, dialogOnly)

			require.NotNil(t, result.Complete, "the GM is never asked")
			require.NotNil(t, result.Complete.Error)
			assert.Contains(t, result.Complete.Error.GetMessage(), "Действие 2 из 2")
			assert.Contains(t, result.Complete.Error.GetMessage(), tt.want)
			assert.Empty(t, h.overseer.recordedLiveCalls())
			assert.Empty(t, h.svc.waitingConfirmations())
			// Fourth code review: the record names no target of a call
			// refused before its actions were all prepared.
			requests := h.sink.events(recordRequest)
			require.Len(t, requests, 1)
			assert.Empty(t, requests[0].fields["target_ids"])
		})
	}
}

// runLiveBatchStopSubtests runs the subtests of
// TestPerformLiveActionBatchAsksOnceAndAppliesInOrder in which a batch stops
// at a later action whose request ended, that panics, or whose described
// change no longer holds, and in which an invalid or overlong batch is
// refused.
func runLiveBatchStopSubtests(t *testing.T) {
	// Independent check of Phase 22 (FR-036, FR-056): App refuses an action
	// whose request ended while it waited for the Overseer's command lock
	// as a context that ended; the batch reports the stop, not a closed
	// session.
	t.Run("a request that ends while a later action waits reports the stop", func(t *testing.T) {
		h := liveHarness(t, withoutBroadcast(liveActionSnapshot()))
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		calls := 0
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			calls++
			if calls == 1 {
				return domain.FacilityOperationResult{OK: true, Changed: true}
			}
			cancel()
			return domain.FacilityOperationResult{
				Failure: domain.FacilityFailureRuntimeContextEnded, PreviousFacilityRevision: 7, ResultingFacilityRevision: 7,
			}
		}
		const both = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"lamp","stateId":"off","basedOnFacilityRevision":"7"}}]}`

		answer, err := h.svc.CallTool(ctx, ToolCall{Tool: "perform_live_action", Arguments: json.RawMessage(both)})

		require.NoError(t, err)
		require.NotNil(t, answer.Complete)
		result := answer.Complete.Result.(*agentv1.LiveActionResult)
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, result.GetOutcome().GetError().GetCode())
		assert.Contains(t, result.GetOutcome().GetError().GetMessage(), "запрос Claude отменён")
		records := h.sink.events("agent.outcome")
		require.Len(t, records, 1)
		assert.Equal(t, "partially_applied", records[0].fields["outcome"])
		assert.Equal(t, "rejected", records[0].fields["failure"])
	})

	// Independent check of Phase 22 (FR-036, SC-008): a later action that
	// panics must not make the result and the record deny the change that
	// stays.
	t.Run("a later action that panics reports what applied", func(t *testing.T) {
		h := liveHarness(t, withoutBroadcast(liveActionSnapshot()))
		calls := 0
		h.overseer.playAnswer = func(liveCall) domain.FacilityOperationResult {
			calls++
			if calls == 2 {
				panic("App bug")
			}
			return domain.FacilityOperationResult{OK: true, Changed: true}
		}
		const both = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"lamp","stateId":"off","basedOnFacilityRevision":"7"}}]}`

		answer, err := h.svc.CallTool(t.Context(), ToolCall{Tool: "perform_live_action", Arguments: json.RawMessage(both)})

		require.NoError(t, err)
		require.NotNil(t, answer.Complete)
		result := answer.Complete.Result.(*agentv1.LiveActionResult)
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		assert.Equal(t, []string{"Турель Т-3: Дежурство → Тревога"}, result.GetOutcome().GetEffects())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, result.GetOutcome().GetError().GetCode())
		records := h.sink.events("agent.outcome")
		require.Len(t, records, 1)
		assert.Equal(t, "partially_applied", records[0].fields["outcome"])
		assert.Equal(t, uint32(1), records[0].fields["applied_actions"])
	})

	// Independent check of Phase 20 (FR-034, FR-036): an action an earlier
	// one of the batch changed would make another change than the GM
	// confirmed, so it does not apply.
	t.Run("an action whose described change no longer holds stops", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		h.overseer.playAnswer = func(call liveCall) domain.FacilityOperationResult {
			play := call.args[0].(FacilityPlay)
			next := facilityChange(h.overseer.Snapshot())
			facility := domain.CloneFacility(next.Session.Facility)
			for index := range facility.Devices {
				if facility.Devices[index].ID == play.DeviceID {
					facility.Devices[index].CurrentStateID = play.StateID
				}
			}
			session := *next.Session
			session.Facility = facility
			next.Session = &session
			h.overseer.set(next)
			return domain.FacilityOperationResult{
				OK: true, Changed: true, PreviousFacilityRevision: 7, ResultingFacilityRevision: facility.Revision,
				SessionRevision: next.SessionRevision,
			}
		}
		const twice = `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"turret","stateId":"standby","basedOnFacilityRevision":"7"}}]}`

		message, complete := h.confirmCall(t, "perform_live_action", twice, DecisionConfirm)

		assert.Contains(t, message, "Турель Т-3: Дежурство → Тревога")
		assert.Len(t, h.overseer.recordedLiveCalls(), 1, "the second change is not the one confirmed")
		result := complete.Result.(*agentv1.LiveActionResult)
		assert.Equal(t, uint32(1), result.GetAppliedActions())
		assert.Contains(t, result.GetOutcome().GetError().GetMessage(), "Турель Т-3: Тревога → Дежурство")
	})

	t.Run("an invalid action refuses the batch before asking", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		const invalid = `{"decidePlayerRequest":{"requestId":"req-1","decision":"REQUEST_DECISION_APPROVE"},` +
			`"then":[{"forceDeviceState":{"deviceId":"nowhere","stateId":"alert","basedOnFacilityRevision":"7"}}]}`

		complete := h.complete(t, "perform_live_action", invalid)

		require.True(t, complete.IsError())
		assert.True(t, strings.HasPrefix(complete.Error.GetMessage(), "Действие 2 из 2: "), complete.Error.GetMessage())
		assert.Empty(t, h.overseer.recordedLiveCalls())
	})

	t.Run("more than eight actions are refused", func(t *testing.T) {
		h := liveHarness(t, liveActionSnapshot())
		more := strings.Repeat(`{"forceHackSuccess":{}},`, maxLiveActions)
		arguments := `{"stopBroadcast":{},"then":[` + strings.TrimSuffix(more, ",") + `]}`

		complete := h.complete(t, "perform_live_action", arguments)

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED, complete.Error.GetCode())
		assert.Equal(t, "liveActions", complete.Error.GetLimit())
	})
}
