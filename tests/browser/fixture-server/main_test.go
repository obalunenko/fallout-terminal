package main

import (
	"testing"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/live"
	"github.com/stretchr/testify/require"
)

const lifecycleTestTerminalID = "terminal-lifecycle"

var lifecycleTestUnstable = []domain.TerminalPresentationEffect{domain.TerminalPresentationEffectDisplayUnstable}

func newLifecycleTestLifecycle() *fixtureFacilityLifecycle {
	return &fixtureFacilityLifecycle{
		base:        live.New(nil, nil),
		state:       &fixtureFacilityPlayerState{},
		diagnostics: &fixtureFacilityDiagnosticState{},
	}
}

// lifecycleTestTarget is a terminal whose entry depends on the door, so a
// fault scoped to the door applies to it.
func lifecycleTestTarget(effects ...domain.TerminalPresentationEffect) domain.TerminalTarget {
	return domain.TerminalTarget{
		TerminalID: lifecycleTestTerminalID, TerminalName: "LIFECYCLE",
		Tree: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{{
			ID: "door-status", Type: domain.NodeEntry, Name: "DOOR STATUS",
			VisibleWhen: &domain.FacilityStateEquality{DeviceID: "door", StateID: "sealed"},
		}}},
		Effects: effects,
	}
}

// lifecycleTestFacility has one display fault, scoped to the test terminal
// or to the door it depends on, in the given position.
func lifecycleTestFacility(scope string, active bool) *domain.Facility {
	condition := domain.DiagnosticCondition{
		ID: "flicker", Name: "Flicker", Category: domain.DiagnosticConditionCategoryDisplayUnstable,
		InitialActive: false, CurrentActive: active,
		Effects: []domain.DiagnosticEffect{{DisplayInstability: &domain.DisplayInstabilityEffect{}}},
	}
	switch scope {
	case "terminal":
		condition.Terminal = &domain.DiagnosticTerminalScope{TerminalID: lifecycleTestTerminalID}
	case "device":
		condition.Device = &domain.DiagnosticDeviceScope{DeviceID: "door"}
	}
	return &domain.Facility{
		Revision: 1,
		Devices: []domain.FacilityDevice{{
			ID: "door", Name: "Door", Kind: domain.FacilityDeviceKindDoor,
			InitialStateID: "sealed", CurrentStateID: "sealed",
			States: []domain.FacilityDeviceState{{ID: "sealed", Name: "Sealed"}, {ID: "open", Name: "Open"}},
		}},
		Conditions: []domain.DiagnosticCondition{condition},
	}
}

func TestFixtureFacilityLifecycleProjectsAFaultSwitchedOff(t *testing.T) {
	t.Parallel()

	for _, scope := range []string{"terminal", "device"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			lifecycle := newLifecycleTestLifecycle()
			runtime, _ := lifecycle.CreateRuntime(lifecycleTestTarget())
			require.NotNil(t, runtime)

			for _, step := range []struct {
				active bool
				want   []domain.TerminalPresentationEffect
			}{
				{active: false, want: nil},
				{active: true, want: lifecycleTestUnstable},
				{active: false, want: nil},
				{active: true, want: lifecycleTestUnstable},
			} {
				projection := lifecycle.ProjectFacility(runtime, lifecycleTestFacility(scope, step.active))
				require.NotNil(t, projection)
				require.Equal(t, step.want, projection.Effects, "the projection with the fault active=%t", step.active)
				require.Equal(t, step.want, lifecycle.ProjectRuntime(runtime).Effects,
					"the checkpoint every later player update carries, with the fault active=%t", step.active)
			}
		})
	}
}

func TestFixtureFacilityLifecycleKeepsTargetEffectsOverTheFacility(t *testing.T) {
	t.Parallel()

	lifecycle := newLifecycleTestLifecycle()
	runtime, _ := lifecycle.CreateRuntime(lifecycleTestTarget(lifecycleTestUnstable...))
	require.NotNil(t, runtime)

	for _, active := range []bool{false, true, false} {
		projection := lifecycle.ProjectFacility(runtime, lifecycleTestFacility("terminal", active))
		require.Equal(t, lifecycleTestUnstable, projection.Effects,
			"a target's own effect stays whatever the fault, with the fault active=%t", active)
	}
	require.Equal(t, lifecycleTestUnstable, lifecycle.ProjectFacility(runtime, nil).Effects,
		"a target's own effect stays without a facility")

	require.NotNil(t, lifecycle.UpdateRuntime(runtime, lifecycleTestTarget()))
	require.Empty(t, lifecycle.ProjectFacility(runtime, lifecycleTestFacility("terminal", false)).Effects,
		"a target without effects clears the earlier target's effect")
}

// TestFixtureGroupReplacementRefusalsCarryAuthoringRevision checks that a
// refused group replacement carries the canonical session with its current
// authoring revision, as App's does, so the Overseer adopts a Claude step
// the refusal brings (FR-018, T173).
func TestFixtureGroupReplacementRefusalsCarryAuthoringRevision(t *testing.T) {
	var store fixtureTerminalGroupingStore
	require.NoError(t, store.reset("ordered"))
	opened := store.activeSnapshot()
	decided := opened.Revision

	step := domain.CloneSession(*opened.Session)
	step.Terminals[0].Name = "Терминал Альфа · CLAUDE"
	saved := store.agentSave(fixtureAgentSaveRequest{
		Session: &step, ExpectedAuthoringRevision: opened.AuthoringRevision, Label: "Альфа",
	})
	require.True(t, saved.Result.Changed)
	current := store.activeSnapshot()

	for name, request := range map[string]fixtureTerminalGroupReplacementRequest{
		"stale": {
			TerminalGroups:               current.Session.TerminalGroups,
			ExpectedSessionRevision:      decided,
			ExpectedCoordinationRevision: store.coordinationRevision,
		},
		"invalid": {
			TerminalGroups:               []domain.TerminalGroup{{ID: "north-route", Name: "Север", TerminalIDs: []string{"alpha"}}},
			ExpectedSessionRevision:      current.Revision,
			ExpectedCoordinationRevision: store.coordinationRevision,
		},
	} {
		t.Run(name, func(t *testing.T) {
			result := store.replaceGroups(request)
			require.False(t, result.OK)
			require.NotEmpty(t, result.Error)
			require.Equal(t, current.AuthoringRevision, result.AuthoringRevision)
			require.Equal(t, current.Revision, result.SessionRevision)
			require.Equal(t, current.Session, result.Session)
		})
	}
}

// TestFixtureAgentLinkAnnouncesLikeApp checks that Claude's player
// configuration link moves the revisions as the session store's
// AssociatePlayerConfig does and is announced with the App's shape: a
// document change without a file or an attribution, carrying the authoring
// revision after the link (FR-026, T199).
func TestFixtureAgentLinkAnnouncesLikeApp(t *testing.T) {
	var state fixtureFacilityAuthoringState
	require.NoError(t, state.reset("authored"))
	opened := state.sessionRevision
	decided := state.authoringRevision

	linked, err := state.agentLink(fixtureAgentLinkRequest{PlayerConfig: "players.json", ExpectedAuthoringRevision: decided})
	require.NoError(t, err)
	require.Equal(t, opened+1, linked.Revision)
	require.Equal(t, fixtureSessionDocumentChange{AuthoringRevision: decided + 1}, linked.DocumentChange)
	require.Equal(t, "players.json", linked.Session.PlayerConfig)

	// The same reference again steps only the session revision.
	relinked, err := state.agentLink(fixtureAgentLinkRequest{PlayerConfig: "players.json", ExpectedAuthoringRevision: decided + 1})
	require.NoError(t, err)
	require.Equal(t, opened+2, relinked.Revision)
	require.Equal(t, decided+1, relinked.DocumentChange.AuthoringRevision)

	_, err = state.agentLink(fixtureAgentLinkRequest{PlayerConfig: "other.json", ExpectedAuthoringRevision: decided})
	require.ErrorIs(t, err, errFixtureLinkStale)
	require.Equal(t, "players.json", state.session.PlayerConfig)
}
