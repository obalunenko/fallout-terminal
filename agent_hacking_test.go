package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

// agentHackTerminal is the demo's level-1 hacked terminal.
const agentHackTerminal = "t_demo_hack_1"

// playerGuess dispatches one hacking guess of the controller connection on
// the active terminal.
func playerGuess(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID, requestID, targetID string) domain.ActionResult {
	t.Helper()
	state := fixture.coordination.Snapshot()
	return fixture.coordination.DispatchPlayerAction(connection, domain.RuntimeCommand{
		RequestID: requestID, BroadcastID: state.Broadcast.ID, TerminalID: *state.Broadcast.ActiveTerminalID,
		Kind: domain.RuntimeCommandGuess, TargetID: targetID,
	})
}

// liveHack returns the hacking state App shows the Overseer.
func liveHack(t *testing.T, fixture agentOverseerFixture) *domain.PublicHackState {
	t.Helper()
	hack := fixture.app.GetRuntimeStatus().HackState
	require.NotNil(t, hack, "the active terminal runs a puzzle")
	return hack
}

// fillerTargets lists the guess targets of hack that never match: filler
// characters outside the candidate words that open no bracket pattern.
func fillerTargets(hack *domain.PublicHackState) []string {
	var fillers []string
	for column, content := range hack.Columns {
		for index, character := range content.Text {
			inWord := slices.ContainsFunc(content.Words, func(word domain.HackWord) bool {
				return index >= word.Start && index < word.Start+word.Length
			})
			if !inWord && !strings.ContainsRune("([{<", character) {
				fillers = append(fillers, fmt.Sprintf("%d:%d", column, index))
			}
		}
	}
	return fillers
}

// failLiveHack spends every attempt of the active puzzle on filler
// characters, which locks the puzzle out.
func failLiveHack(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID) {
	t.Helper()
	failLiveHackAs(t, fixture, connection, "fail")
}

// failLiveHackAs is failLiveHack with request IDs that start with prefix, so
// that the players can lock out a later puzzle too: a repeated request ID
// replays its first result.
func failLiveHackAs(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID, prefix string) {
	t.Helper()
	hack := liveHack(t, fixture)
	fillers := fillerTargets(hack)
	require.GreaterOrEqual(t, len(fillers), hack.AttemptsLeft)
	for attempt := range hack.AttemptsLeft {
		result := playerGuess(t, fixture, connection, fmt.Sprintf("%s-%d", prefix, attempt), fillers[attempt])
		require.True(t, result.Accepted, "guess %d = %#v", attempt, result)
	}
	require.True(t, liveHack(t, fixture).Failed, "the puzzle is locked out")
}

// requireNoHackingContent checks that encoded carries none of hack's
// candidate words, board, likeness lines, or answer (FR-012). A word the
// authored session also holds, such as DUST in INDUSTRIES, says nothing of
// the puzzle and is not checked.
func requireNoHackingContent(t *testing.T, label string, encoded, authored []byte, hack *domain.PublicHackState) {
	t.Helper()
	words := 0
	for _, column := range hack.Columns {
		assert.NotContains(t, string(encoded), column.Text, "%s carries the hacking board", label)
		for _, word := range column.Words {
			text := column.Text[word.Start : word.Start+word.Length]
			if strings.Contains(string(authored), text) {
				continue
			}
			assert.NotContains(t, string(encoded), text, "%s carries a candidate word", label)
			words++
		}
	}
	require.NotZero(t, words, "the puzzle shows candidate words to the players")
	assert.NotContains(t, string(encoded), "правильно", "%s carries a likeness line", label)
}

// requireHackCounters checks that state keeps only the counters the Overseer
// shows of hack.
func requireHackCounters(t *testing.T, label string, state *playerv1.PublicHackState, hack *domain.PublicHackState) {
	t.Helper()
	require.NotNil(t, state, "%s keeps the hacking progress", label)
	assert.Equal(t, &agent.HackView{
		Level: hack.Level, AttemptsMax: hack.AttemptsMax, AttemptsLeft: hack.AttemptsLeft, Solved: hack.Solved, Failed: hack.Failed,
	}, &agent.HackView{
		Level: int(state.GetLevel()), AttemptsMax: int(state.GetAttemptsMax()), AttemptsLeft: int(state.GetAttemptsLeft()),
		Solved: state.GetSolved(), Failed: state.GetFailed(),
	}, "%s keeps the Overseer's counters", label)
	assert.Zero(t, state.GetWordLength(), "%s carries the word length", label)
	assert.Empty(t, state.GetColumns(), "%s carries the board", label)
	assert.Empty(t, state.GetLog(), "%s carries the guess log", label)
	assert.Empty(t, state.GetPatterns(), "%s carries the bracket patterns", label)
}

// TestAgentPreviewTerminalCarriesNoHackingContent covers FR-012 on the real
// App: during a broadcast, preview_terminal of the active hacked terminal,
// with and without a device-state variant, carries none of the puzzle's
// candidate words, likeness lines, patterns, or answer, while a guess's
// likeness is in the players' log and after the answer is. The views keep
// only the counters the Overseer shows.
func TestAgentPreviewTerminalCarriesNoHackingContent(t *testing.T) {
	t.Parallel()
	fixture, tools := newAgentServiceFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	connection, _ := joinAgentFixturePlayer(t, fixture, "hacker")
	fixture.activate(t, agentHackTerminal)
	guessed := playerGuess(t, fixture, connection, "guess-filler", fillerTargets(liveHack(t, fixture))[0])
	require.True(t, guessed.Accepted, "a filler guess = %#v", guessed)
	require.NotEmpty(t, liveHack(t, fixture).Log, "the guess and its likeness are in the players' log")

	preview := func(t *testing.T, label string, hack *domain.PublicHackState) {
		t.Helper()
		snapshot := fixture.overseer.Snapshot()
		authored := mustEncodeSessionForAgentTest(t, *snapshot.Session)
		plain := &agentv1.PreviewTerminalRequest{
			TerminalId: agentHackTerminal, BasedOnAuthoringRevision: snapshot.AuthoringRevision,
		}
		variant := &agentv1.PreviewTerminalRequest{
			TerminalId: agentHackTerminal, BasedOnAuthoringRevision: snapshot.AuthoringRevision,
			BasedOnFacilityRevision: snapshot.FacilityRevision(),
			Variant: &agentv1.PreviewTerminalRequest_DeviceState{DeviceState: &privatev1.PreviewFacilityDeviceState{
				DeviceId: "vault-door-main", StateId: "open",
			}},
		}
		for name, request := range map[string]*agentv1.PreviewTerminalRequest{"current": plain, "variant": variant} {
			read := tools.call(t, "preview_terminal", request)
			require.False(t, read.IsError(), "%s %s: %v", label, name, read.Error)
			encoded, err := protojson.Marshal(read.Result)
			require.NoError(t, err)
			requireNoHackingContent(t, label+" "+name, encoded, authored, hack)
			if name == "variant" {
				result := read.Result.(*agentv1.PreviewTerminalResult)
				requireHackCounters(t, label+" preview", result.GetPreview().GetTerminal().GetHacking(), hack)
				requireHackCounters(t, label+" current view", result.GetPreview().GetCurrent().GetHacking(), hack)
			}
		}
	}

	inProgress := liveHack(t, fixture)
	require.False(t, inProgress.Solved || inProgress.Failed, "a filler guess spends one attempt")
	preview(t, "in progress", inProgress)

	require.True(t, fixture.app.ForceHackSuccess().OK)
	solved := liveHack(t, fixture)
	require.True(t, solved.Solved)
	preview(t, "solved", solved)
}

func forceHackSuccessAction() *agentv1.PerformLiveActionRequest {
	return &agentv1.PerformLiveActionRequest{Action: &agentv1.PerformLiveActionRequest_ForceHackSuccess{
		ForceHackSuccess: &agentv1.ForceHackSuccess{},
	}}
}

func resetFailedHackAction(terminalID string) *agentv1.PerformLiveActionRequest {
	return &agentv1.PerformLiveActionRequest{Action: &agentv1.PerformLiveActionRequest_ResetFailedHack{
		ResetFailedHack: &agentv1.ResetFailedHack{TerminalId: terminalID},
	}}
}

// TestAgentForcesTheHackOfATerminalActivatedBeforeAnyCharacter covers
// FR-028: a hacked terminal activated before any player picked a character
// shows its puzzle in the Overseer, whose «ВЗЛОМ УСПЕШЕН» then succeeds, so
// force_hack_success asks the GM and succeeds too.
func TestAgentForcesTheHackOfATerminalActivatedBeforeAnyCharacter(t *testing.T) {
	t.Parallel()
	fixture, tools := newAgentServiceFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	fixture.activate(t, agentHackTerminal)
	hack := liveHack(t, fixture)
	require.False(t, hack.Solved || hack.Failed, "the Overseer offers «ВЗЛОМ УСПЕШЕН»")

	_, forced := tools.confirm(t, "perform_live_action", forceHackSuccessAction(), agent.DecisionConfirm)

	require.False(t, forced.IsError(), "%v", forced.Error)
	assert.True(t, liveHack(t, fixture).Solved, "the puzzle is solved")
}

// TestAgentPlaysTheHackAfterEveryCharacterIsReleased covers FR-028: once the
// players released every character, the Overseer still shows the active
// terminal's puzzle and «НОВАЯ ГОЛОВОЛОМКА» and «ВЗЛОМ УСПЕШЕН» still
// succeed, so reset_failed_hack and force_hack_success ask the GM and
// succeed too.
func TestAgentPlaysTheHackAfterEveryCharacterIsReleased(t *testing.T) {
	t.Parallel()
	fixture, tools := newAgentServiceFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	connection, sessionID := joinAgentFixturePlayer(t, fixture, "hacker")
	fixture.activate(t, agentHackTerminal)
	failLiveHack(t, fixture, connection)
	require.True(t, fixture.app.ReleaseCharacter(string(sessionID)).OK)

	_, reset := tools.confirm(t, "perform_live_action", resetFailedHackAction(agentHackTerminal), agent.DecisionConfirm)

	require.False(t, reset.IsError(), "%v", reset.Error)
	hack := liveHack(t, fixture)
	assert.False(t, hack.Solved || hack.Failed, "a new puzzle runs")

	_, forced := tools.confirm(t, "perform_live_action", forceHackSuccessAction(), agent.DecisionConfirm)

	require.False(t, forced.IsError(), "%v", forced.Error)
	assert.True(t, liveHack(t, fixture).Solved, "the puzzle is solved")
}

// TestAgentHackResolvedMeanwhileWithdrawsClaudesConfirmation covers FR-037
// on the real App: Claude's force_hack_success waits on an Overseer card
// while the hack it would resolve is resolved another way, by the GM's
// «ВЗЛОМ УСПЕШЕН» or by the players locking it out. The puzzle keeps its
// identity, yet its stage changed, so the confirmation is withdrawn and
// nothing of Claude's applies.
func TestAgentHackResolvedMeanwhileWithdrawsClaudesConfirmation(t *testing.T) {
	tests := map[string]struct {
		resolve func(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID)
		check   func(t *testing.T, hack *domain.PublicHackState)
	}{
		"the GM's «ВЗЛОМ УСПЕШЕН»": {
			resolve: func(t *testing.T, fixture agentOverseerFixture, _ domain.ConnectionID) {
				require.True(t, fixture.app.ForceHackSuccess().OK)
			},
			check: func(t *testing.T, hack *domain.PublicHackState) { assert.True(t, hack.Solved) },
		},
		"the players locking it out": {
			resolve: func(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID) {
				failLiveHack(t, fixture, connection)
			},
			check: func(t *testing.T, hack *domain.PublicHackState) { assert.True(t, hack.Failed) },
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cards := &agentCardRecorder{}
			fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Cards = cards })
			require.True(t, fixture.app.StartBroadcast().OK)
			connection, _ := joinAgentFixturePlayer(t, fixture, "hacker")
			fixture.activate(t, agentHackTerminal)
			puzzle := fixture.overseer.Snapshot().PuzzleID
			require.NotEmpty(t, puzzle)
			task, card := askOnCard(t, tools, cards, forceHackSuccessAction())

			tt.resolve(t, fixture, connection)
			require.Equal(t, puzzle, fixture.overseer.Snapshot().PuzzleID, "the puzzle keeps its identity")

			// Only the App's own state delivery can withdraw, and it publishes
			// the cards right after the outcome.
			assert.Eventually(t, func() bool { return len(cards.shown()) == 0 }, 5*time.Second, 10*time.Millisecond,
				"the withdrawn card disappears")
			outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)
			assert.False(t, ok, "a late «Подтвердить» decides nothing")
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome)
			withdrawn, err := tools.service.Operations().Get(task.ID)
			require.NoError(t, err)
			require.Equal(t, agent.TaskCompleted, withdrawn.Status)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN,
				withdrawn.Result.Result.(*agentv1.LiveActionResult).GetOutcome().GetConfirmation())
			tt.check(t, liveHack(t, fixture))
		})
	}
}

// snapshotHookOverseer is the App's agentOverseer with a hook that runs once,
// right after the next Snapshot the agent service takes. When the GM confirms
// an action, that Snapshot is the one the action's guard is checked on last,
// so the hook runs between that check and the App call.
type snapshotHookOverseer struct {
	*agentOverseer

	mu   sync.Mutex
	hook func()
}

func (o *snapshotHookOverseer) Snapshot() agent.Snapshot {
	snapshot := o.agentOverseer.Snapshot()
	o.mu.Lock()
	hook := o.hook
	o.hook = nil
	o.mu.Unlock()
	if hook != nil {
		hook()
	}
	return snapshot
}

// afterNextSnapshot arms hook.
func (o *snapshotHookOverseer) afterNextSnapshot(hook func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.hook = hook
}

// newHookedAgentServiceFixture is newAgentServiceFixture whose agent service
// reaches the App through a snapshotHookOverseer.
func newHookedAgentServiceFixture(t *testing.T) (agentOverseerFixture, agentToolsForTest, *snapshotHookOverseer) {
	t.Helper()
	var tools agentToolsForTest
	var hooked *snapshotHookOverseer
	fixture := buildAgentOverseerFixture(t, "sessions/demo.json", "demo-players.json", func(overseer *agentOverseer) agentStateReceiver {
		hooked = &snapshotHookOverseer{agentOverseer: overseer}
		tools = newAgentToolsFor(t, hooked)
		return tools.service
	})
	return fixture, tools, hooked
}

// showTerminal shows terminalID to the players as the GM does, keeping the
// unfinished hack of the terminal they leave.
func showTerminal(t *testing.T, fixture agentOverseerFixture, terminalID string) {
	t.Helper()
	payload, ok := agentLiveTerminalPayload(fixture.app, terminalID)
	require.True(t, ok, "terminal %q", terminalID)
	result := fixture.app.RequestTerminalActivation(payload)
	require.True(t, result.OK, "RequestTerminalActivation() = %#v", result)
	if result.Status == "decision-required" {
		result = fixture.app.ResolveTerminalSwitch(TerminalSwitchDecisionPayload{
			SwitchID: result.SwitchID, Decision: domain.TerminalSwitchPreserve,
		})
		require.True(t, result.OK, "ResolveTerminalSwitch() = %#v", result)
	}
	require.Equal(t, "activated", result.Status)
}

// TestAgentHackActionNeverActsOnAnotherPuzzle covers FR-036 on the real App:
// the GM confirms Claude's hacking action and its guard holds, yet before the
// App call the puzzle it was decided on stops being the one the players see,
// because the GM showed another terminal, or gave a new puzzle that the
// players locked out again. App refuses the call as STALE in the same
// coordinator commit that would act, so the other puzzle stays as it is.
func TestAgentHackActionNeverActsOnAnotherPuzzle(t *testing.T) {
	tests := map[string]struct {
		// prepare readies the hack the action is decided on.
		prepare func(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID)
		action  *agentv1.PerformLiveActionRequest
		// meanwhile changes the active puzzle after the agent's last check.
		meanwhile func(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID)
		// check checks the hack the players see afterwards.
		check func(t *testing.T, hack *domain.PublicHackState)
	}{
		"force_hack_success once the GM shows another terminal": {
			prepare: func(*testing.T, agentOverseerFixture, domain.ConnectionID) {},
			action:  forceHackSuccessAction(),
			meanwhile: func(t *testing.T, fixture agentOverseerFixture, _ domain.ConnectionID) {
				showTerminal(t, fixture, "t_demo_hack_2")
			},
			check: func(t *testing.T, hack *domain.PublicHackState) {
				assert.False(t, hack.Solved, "the other terminal's puzzle is not solved")
			},
		},
		"reset_failed_hack once the GM gave a new puzzle the players locked out again": {
			prepare: failLiveHack,
			action:  resetFailedHackAction(agentHackTerminal),
			meanwhile: func(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID) {
				payload, ok := agentLiveTerminalPayload(fixture.app, agentHackTerminal)
				require.True(t, ok)
				require.True(t, fixture.app.ResetFailedHack(payload).OK, "the GM's «НОВАЯ ГОЛОВОЛОМКА»")
				failLiveHackAs(t, fixture, connection, "fail-again")
			},
			check: func(t *testing.T, hack *domain.PublicHackState) {
				assert.True(t, hack.Failed, "the newer puzzle stays locked out")
			},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture, tools, hooked := newHookedAgentServiceFixture(t)
			require.True(t, fixture.app.StartBroadcast().OK)
			connection, _ := joinAgentFixturePlayer(t, fixture, "hacker")
			fixture.activate(t, agentHackTerminal)
			tt.prepare(t, fixture, connection)
			arguments, err := protojson.Marshal(tt.action)
			require.NoError(t, err)
			dialog := agent.Capabilities{ElicitationForm: true}
			asked, err := tools.service.CallTool(t.Context(), agent.ToolCall{
				Tool: "perform_live_action", Arguments: arguments, Capabilities: dialog,
			})
			require.NoError(t, err)
			require.NotNil(t, asked.InputRequired, "the hacking action asks the GM")
			decided := fixture.overseer.Snapshot().PuzzleID
			var current string
			hooked.afterNextSnapshot(func() {
				tt.meanwhile(t, fixture, connection)
				current = fixture.overseer.Snapshot().PuzzleID
			})

			answered, err := tools.service.CallTool(t.Context(), agent.ToolCall{
				Tool: "perform_live_action", Arguments: arguments, Capabilities: dialog,
				Continuation: &agent.Continuation{ConfirmationID: asked.InputRequired.ConfirmationID, Decision: agent.DecisionConfirm},
			})

			require.NoError(t, err)
			require.NotNil(t, answered.Complete)
			require.NotEmpty(t, current, "the hook ran between the agent's check and its App call")
			require.NotEqual(t, decided, current, "another puzzle is active")
			outcome := answered.Complete.Result.(*agentv1.LiveActionResult).GetOutcome()
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcome.GetConfirmation())
			assert.False(t, outcome.GetApplied())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, answered.Complete.Error.GetCode(), answered.Complete.Error.GetMessage())
			assert.Equal(t, current, fixture.overseer.Snapshot().PuzzleID, "the players keep the puzzle the GM left them")
			tt.check(t, liveHack(t, fixture))
		})
	}
}

// TestAgentHackConfirmationStaysTrueAfterAGuess covers FR-034 on the real App:
// a player's guess spends an attempt but does not withdraw Claude's waiting
// force_hack_success, even once the App delivers the state after it, so the
// card the GM confirms must not state an attempt count that the guess made
// untrue.
func TestAgentHackConfirmationStaysTrueAfterAGuess(t *testing.T) {
	t.Parallel()
	cards := &agentCardRecorder{}
	fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Cards = cards })
	require.True(t, fixture.app.StartBroadcast().OK)
	connection, _ := joinAgentFixturePlayer(t, fixture, "hacker")
	fixture.activate(t, agentHackTerminal)
	before := liveHack(t, fixture)
	_, card := askOnCard(t, tools, cards, forceHackSuccessAction())

	guessed := playerGuess(t, fixture, connection, "guess-after-ask", fillerTargets(before)[0])
	require.True(t, guessed.Accepted, "a filler guess = %#v", guessed)
	// A player who joins makes the App deliver the state after the guess.
	fixture.coordination.CreateSession("agent-latecomer")
	fixture.deliveries.await(t, fixture.coordination.Snapshot().Revision)

	after := liveHack(t, fixture)
	require.Less(t, after.AttemptsLeft, before.AttemptsLeft, "the guess spent an attempt")
	require.False(t, after.Solved || after.Failed, "the hack is still in progress")
	shown := cards.shown()
	require.Len(t, shown, 1, "a guess does not withdraw the confirmation")
	require.Equal(t, card.ConfirmationID, shown[0].ConfirmationID)
	name := "«" + terminalForSessionState(fixture.sessions.Snapshot().Session, agentHackTerminal).Name + "»"
	assert.Equal(t, []string{
		"Засчитать взлом терминала " + name,
		"Взлом терминала " + name + ": идёт → успешен",
		"Игроки получат доступ к терминалу " + name,
	}, shown[0].Description.GetEffects(), "the card describes only what the guess left true")
}
