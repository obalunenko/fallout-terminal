package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

// FR-033, constitution: Local Agent Access (Confirmation). App refuses,
// under coordinationCommandMu, a step Claude decided to save without asking
// when the GM showed another terminal before the save took the lock, so it
// can never change what players see unconfirmed.
func TestAgentSaveDecidedBeforeTheGMShowsAnotherTerminalIsRefused(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	fixture.activate(t, "t_demo1")
	decided := fixture.overseer.Snapshot()
	candidate := domain.CloneSession(*decided.Session)
	candidate.Name = "Убежище 76 — правка Claude"
	save := func(correlationID string, basis agent.Basis) domain.FacilityOperationResult {
		return fixture.overseer.SaveAuthoring(t.Context(), agent.AuthoringSave{
			Session: candidate, ExpectedAuthoringRevision: decided.AuthoringRevision,
			CorrelationID: correlationID, Label: "Название", Basis: basis,
		})
	}
	basis := agent.ViewBasis(decided)
	fixture.activate(t, "t_demo_hack_1")

	refused := save("agent-basis-1", basis)

	require.False(t, refused.OK)
	require.Equal(t, domain.FacilityFailureStaleRevision, refused.Failure)
	require.True(t, basis.Moved())
	require.Equal(t, decided.AuthoringRevision, fixture.overseer.Snapshot().AuthoringRevision, "nothing saved")

	saved := save("agent-basis-2", agent.ViewBasis(fixture.overseer.Snapshot()))
	require.True(t, saved.OK, "a step decided on the current state saves: %#v", saved)
}

// Rule C: App refuses a device change Claude decided to apply without asking
// because no broadcast ran, when a broadcast started before it took the
// lock.
func TestAgentDeviceChangeDecidedBeforeABroadcastStartsIsRefused(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	decided := fixture.overseer.Snapshot()
	require.False(t, decided.Broadcasting())
	play := func(correlationID string, basis agent.Basis) domain.FacilityOperationResult {
		current := fixture.overseer.Snapshot()
		return fixture.overseer.ApplyFacilityDeviceTransition(t.Context(), agent.FacilityPlay{
			DeviceID: "vault-door-main", TransitionID: "open",
			ExpectedFacilityRevision: current.FacilityRevision(), CorrelationID: correlationID,
			ExpectedDocument: current.Document, Basis: basis,
		})
	}
	basis := agent.NoBroadcastBasis(decided)
	require.True(t, fixture.app.StartBroadcast().OK)

	refused := play("agent-basis-3", basis)

	require.False(t, refused.OK)
	require.Equal(t, domain.FacilityFailureStaleRevision, refused.Failure)
	require.True(t, basis.Moved())
	require.Equal(t, decided.FacilityRevision(), fixture.overseer.Snapshot().FacilityRevision(), "the device did not change")

	applied := play("agent-basis-4", agent.Basis{})
	require.True(t, applied.OK, "a change the GM confirmed rests on its guard: %#v", applied)
}

// T236: the GM's «В ЭФИР» waits for coordinationCommandMu, which a change
// Claude applies holds from its basis check to its commit, so the terminal
// players see cannot change between the two.
func TestTheGMShowingATerminalWaitsForAnAgentChangeInProgress(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	fixture.activate(t, "t_demo1")
	terminal := terminalForSessionState(fixture.sessions.Snapshot().Session, "t_demo_hack_1")
	require.NotNil(t, terminal)

	fixture.app.coordinationCommandMu.Lock()
	shown := make(chan TerminalSwitchCommandResult, 1)
	go func() {
		shown <- fixture.app.RequestTerminalActivation(LiveTerminalPayload{
			TerminalID: terminal.ID, TerminalName: terminal.Name, Tree: terminal.Root,
			HackLevel: terminal.HackLevel, IntroText: terminal.IntroText,
		})
	}()
	select {
	case result := <-shown:
		fixture.app.coordinationCommandMu.Unlock()
		t.Fatalf("the GM's show ran while a change held the command lock: %#v", result)
	case <-time.After(50 * time.Millisecond):
	}
	require.Equal(t, "t_demo1", fixture.overseer.Snapshot().ActiveTerminalID())
	fixture.app.coordinationCommandMu.Unlock()

	result := <-shown
	require.True(t, result.OK, "%#v", result)
	require.Equal(t, "t_demo_hack_1", fixture.overseer.Snapshot().ActiveTerminalID())
}
