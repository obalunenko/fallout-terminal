package main

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	persistencev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/persistence/v1"
)

// awaitCommandLockWaiter waits until a goroutine whose stack holds frame
// waits for a mutex, the Overseer's command lock the test holds, or until
// returned closes because the call did not wait at all.
func awaitCommandLockWaiter(t *testing.T, frame string, returned <-chan struct{}) {
	t.Helper()
	require.Eventually(t, func() bool {
		select {
		case <-returned:
			return true
		default:
		}
		buffer := make([]byte, 1<<22)
		for stack := range strings.SplitSeq(string(buffer[:runtime.Stack(buffer, true)]), "\n\n") {
			if strings.Contains(stack, frame) && strings.Contains(stack, "sync.(*Mutex).Lock") {
				return true
			}
		}
		return false
	}, 5*time.Second, time.Millisecond, "the call waits for the Overseer's command lock")
}

// callAfterCancel runs tool with request as a client without dialogs or
// tasks while the Overseer's command lock is held, as by a slow save. Once
// the call waits for the lock, its request is cancelled, and only then is
// the lock released. It returns the call's answer.
func callAfterCancel(t *testing.T, app *App, service *agent.Service, tool string, request proto.Message) error {
	t.Helper()
	arguments, err := protojson.Marshal(request)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	app.coordinationCommandMu.Lock()
	unlock := func() { app.coordinationCommandMu.Unlock() }
	returned := make(chan struct{})
	answered := make(chan error, 1)
	go func() {
		defer close(returned)
		_, err := service.CallTool(ctx, agent.ToolCall{Tool: tool, Arguments: arguments})
		answered <- err
	}()
	awaitCommandLockWaiter(t, "CallTool", returned)
	cancel()
	unlock()
	select {
	case err := <-answered:
		return err
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the cancelled call never returned")
		return nil
	}
}

// requireCancelledOutcome checks the single agent.outcome record: the call
// applied nothing, and its request was cancelled.
func requireCancelledOutcome(t *testing.T, log *recordingAgentLog) {
	t.Helper()
	outcomes := log.events("agent.outcome")
	require.Len(t, outcomes, 1, "one state-changing call: %s", log.dump())
	assert.Equal(t, "not_applied", outcomes[0].fields["outcome"])
	assert.Equal(t, "cancelled", outcomes[0].fields["failure"])
}

// TestAgentCallsWaitingForTheCommandLockApplyNothingOnceCancelled covers
// FR-007 on the real App for every state-changing call Claude makes without
// a confirmation: the call waits for the Overseer's command lock behind
// another command, its request ends, as when the GM turns access off, and
// then the lock frees. Nothing applies, no feed entry names Claude, and the
// agent.outcome record says the call was cancelled.
func TestAgentCallsWaitingForTheCommandLockApplyNothingOnceCancelled(t *testing.T) {
	type state struct {
		AuthoringRevision uint64
		FacilityRevision  uint64
		Alarm             string
		Groups            []domain.TerminalGroup
		Roster            string
		ClaudesFeed       int
	}
	stateOf := func(t *testing.T, fixture agentOverseerFixture) state {
		t.Helper()
		snapshot := fixture.overseer.Snapshot()
		current := state{
			AuthoringRevision: snapshot.AuthoringRevision, FacilityRevision: snapshot.FacilityRevision(),
			Alarm:  deviceStateForAgentTest(t, fixture, "evacuation-alarm"),
			Groups: domain.EnsureTerminalGroups(*snapshot.Session).TerminalGroups, Roster: snapshot.RosterDigest(),
		}
		for _, change := range snapshot.Coordination.FacilityChanges {
			if change.Actor == domain.FacilityChangeActorAgent {
				current.ClaudesFeed++
			}
		}
		return current
	}
	tests := map[string]func(t *testing.T, snapshot agent.Snapshot) (string, proto.Message){
		"a live action outside a broadcast": func(_ *testing.T, snapshot agent.Snapshot) (string, proto.Message) {
			return "perform_live_action", &agentv1.PerformLiveActionRequest{
				Action: &agentv1.PerformLiveActionRequest_RunDeviceTransition{RunDeviceTransition: &agentv1.RunDeviceTransition{
					DeviceId: "evacuation-alarm", TransitionId: "sound-evacuation", BasedOnFacilityRevision: snapshot.FacilityRevision(),
				}},
			}
		},
		"an authoring save": func(t *testing.T, snapshot agent.Snapshot) (string, proto.Message) {
			return "apply_authoring_changes", j2Step(t, snapshot.AuthoringRevision)
		},
		"a group replacement": func(_ *testing.T, snapshot agent.Snapshot) (string, proto.Message) {
			groups := domain.CloneTerminalGroups(domain.EnsureTerminalGroups(*snapshot.Session).TerminalGroups)
			groups[0].Name = "Группа, переименованная Claude"
			proto := make([]*persistencev1.TerminalGroup, len(groups))
			for index, group := range groups {
				proto[index] = &persistencev1.TerminalGroup{Id: group.ID, Name: group.Name, TerminalIds: group.TerminalIDs}
			}
			return "replace_terminal_groups", &agentv1.ReplaceTerminalGroupsRequest{
				BasedOnSessionRevision: snapshot.SessionRevision, TerminalGroups: proto,
			}
		},
		"a character command": func(_ *testing.T, snapshot agent.Snapshot) (string, proto.Message) {
			return "change_character", &agentv1.ChangeCharacterRequest{
				BasedOnRosterDigest: snapshot.RosterDigest(),
				Change:              &agentv1.ChangeCharacterRequest_Add{Add: &agentv1.AddCharacter{DisplayName: "Спок", Intelligence: 7}},
			}
		},
	}
	for name, build := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := &recordingAgentLog{}
			fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Log = log })
			before := stateOf(t, fixture)
			tool, request := build(t, fixture.overseer.Snapshot())

			err := callAfterCancel(t, fixture.app, tools.service, tool, request)

			assert.Equal(t, before, stateOf(t, fixture), "nothing applies and no feed entry names Claude")
			requireCancelledOutcome(t, log)
			assert.ErrorIs(t, err, context.Canceled, "the cancelled call answers as cancelled")
		})
	}

	t.Run("a file command", func(t *testing.T) {
		t.Parallel()
		fixture := newAgentDocumentFixture(t)
		before := fixture.documentState(t)

		err := callAfterCancel(t, fixture.app, fixture.tools.service, "open_player_config", &agentv1.OpenPlayerConfigRequest{
			Path: fixture.playersB, BasedOnAuthoringRevision: before.AuthoringRevision,
		})

		assert.Equal(t, before, fixture.documentState(t), "the open session keeps its roster and link")
		requireCancelledOutcome(t, fixture.agentLog)
		assert.ErrorIs(t, err, context.Canceled, "the cancelled call answers as cancelled")
	})
}

// TestAgentAccessStopWithdrawsAConfirmedChangeThatWaitsForTheCommandLock
// covers FR-007 for a change the GM confirmed on the Overseer card: its App
// call waits for the Overseer's command lock when the GM turns access off,
// and then the lock frees. The stop withdraws the change before it applies,
// so nothing applies and no feed entry names Claude.
func TestAgentAccessStopWithdrawsAConfirmedChangeThatWaitsForTheCommandLock(t *testing.T) {
	t.Parallel()
	fixture, tools, cards, _ := newAgentCardFixture(t)
	access := newAgentAccessHarness(t, withAgentService(tools.service))
	access.enable(t)
	before := fixture.overseer.Snapshot()
	alarm := deviceStateForAgentTest(t, fixture, "evacuation-alarm")
	_, card := askOnCard(t, tools, cards, &agentv1.PerformLiveActionRequest{
		Action: &agentv1.PerformLiveActionRequest_RunDeviceTransition{RunDeviceTransition: &agentv1.RunDeviceTransition{
			DeviceId: "evacuation-alarm", TransitionId: "sound-evacuation", BasedOnFacilityRevision: before.FacilityRevision(),
		}},
	})

	fixture.app.coordinationCommandMu.Lock()
	returned := make(chan struct{})
	decided := make(chan agentv1.ConfirmationOutcome, 1)
	go func() {
		defer close(returned)
		outcome, _ := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)
		decided <- outcome
	}()
	awaitCommandLockWaiter(t, "DecideConfirmation", returned)
	disabled := access.controller.Disable(t.Context(), access.controller.Snapshot().Revision)
	fixture.app.coordinationCommandMu.Unlock()

	require.True(t, disabled.OK, "Disable: %v", disabled.ErrorCategory)
	select {
	case outcome := <-decided:
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome, "the stop withdraws the change")
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the confirmed change never ended")
	}
	assert.Equal(t, before.FacilityRevision(), fixture.overseer.Snapshot().FacilityRevision(), "nothing applies")
	assert.Equal(t, alarm, deviceStateForAgentTest(t, fixture, "evacuation-alarm"))
	assert.Empty(t, fixture.app.GetRuntimeStatus().CoordinationState.FacilityChanges, "no feed entry names Claude")
}
