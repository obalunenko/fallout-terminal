package control

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

// claimCommand is one GM claim or control command and the side-effect-free
// check of its preconditions.
type claimCommand struct {
	name  string
	run   func(*Service) error
	check func(*domain.MasterCoordinationState) error
}

func assignCommand(sessionID domain.LogicalSessionID, characterID domain.CharacterID) claimCommand {
	return claimCommand{
		name: "AssignCharacter",
		run: func(service *Service) error {
			_, err := service.AssignCharacter(sessionID, characterID)
			return err
		},
		check: func(state *domain.MasterCoordinationState) error {
			return CheckAssignCharacter(state, sessionID, characterID)
		},
	}
}

func releaseCommand(sessionID domain.LogicalSessionID) claimCommand {
	return claimCommand{
		name: "ReleaseCharacter",
		run: func(service *Service) error {
			_, err := service.ReleaseCharacter(sessionID)
			return err
		},
		check: func(state *domain.MasterCoordinationState) error {
			return CheckReleaseCharacter(state, sessionID)
		},
	}
}

func moveCommand(characterID domain.CharacterID, toSessionID domain.LogicalSessionID) claimCommand {
	return claimCommand{
		name: "MoveCharacter",
		run: func(service *Service) error {
			_, err := service.MoveCharacter(characterID, toSessionID)
			return err
		},
		check: func(state *domain.MasterCoordinationState) error {
			return CheckMoveCharacter(state, characterID, toSessionID)
		},
	}
}

func controllerCommand(sessionID domain.LogicalSessionID) claimCommand {
	return claimCommand{
		name: "SetActiveController",
		run: func(service *Service) error {
			_, err := service.SetActiveController(sessionID)
			return err
		},
		check: func(state *domain.MasterCoordinationState) error {
			return CheckSetActiveController(state, sessionID)
		},
	}
}

// requireClaimRefusal checks that command is refused with want, changing
// nothing, and that its check refuses the state the command met alike.
func requireClaimRefusal(t *testing.T, service *Service, command claimCommand, want ClaimRefusal) {
	t.Helper()
	before := service.Snapshot()
	checked := command.check(before)
	var refusal *ClaimRefusal
	assertRejectedCoordinationMutation(t, service, func() error {
		err := command.run(service)
		require.ErrorAs(t, err, &refusal, "%s refuses with a *ClaimRefusal", command.name)
		return err
	})
	assert.Equal(t, want, *refusal, command.name)
	assert.Equal(t, refusal, checked, "%s's check refuses the state the command met alike", command.name)
}

// TestClaimChecksAreTheCommandsPreconditions covers the shared claim
// preconditions: every refusal of AssignCharacter, ReleaseCharacter,
// MoveCharacter, and SetActiveController is the *ClaimRefusal its Check
// function gives for the coordination snapshot the command met, with the
// command's error text, and a command whose check passes applies. A caller
// that checks a snapshot first therefore never asks the GM to confirm a
// change the coordinator refuses.
func TestClaimChecksAreTheCommandsPreconditions(t *testing.T) {
	service := New(Config{IDs: &counterIDSource{}, Runtime: &recordingTerminalRuntime{}})
	var roster []domain.CharacterID
	for _, name := range []string{"Mara", "Boone", "Veronica"} {
		state, err := addCharacter(service, name)
		require.NoError(t, err)
		roster = append(roster, state.Roster[len(state.Roster)-1].ID)
	}
	mara, boone, veronica := roster[0], roster[1], roster[2]
	holder := service.CreateSession("holder").SessionID
	guest := service.CreateSession("guest").SessionID
	away := service.CreateSession("away").SessionID
	const ghost, nobody = domain.LogicalSessionID("ghost"), domain.CharacterID("nobody")

	noBroadcast := ClaimRefusal{Reason: ClaimNoBroadcast}
	for _, command := range []claimCommand{
		assignCommand(guest, veronica), releaseCommand(holder), moveCommand(mara, guest), controllerCommand(holder),
	} {
		requireClaimRefusal(t, service, command, noBroadcast)
	}
	assert.EqualError(t, &noBroadcast, "no broadcast is active")

	_, err := service.StartBroadcast()
	require.NoError(t, err)
	for _, command := range []claimCommand{assignCommand(holder, mara), assignCommand(away, boone)} {
		require.NoError(t, command.check(service.Snapshot()), command.name)
		require.NoError(t, command.run(service), command.name)
	}
	service.DetachConnection("away")

	tests := []struct {
		command claimCommand
		want    ClaimRefusal
		text    string
	}{
		{
			command: assignCommand(ghost, veronica), want: ClaimRefusal{Reason: ClaimUnknownSession, SessionID: ghost},
			text: `logical session "ghost" does not exist`,
		},
		{
			command: assignCommand(guest, nobody), want: ClaimRefusal{Reason: ClaimUnknownCharacter, CharacterID: nobody},
			text: `character "nobody" does not exist`,
		},
		{
			command: assignCommand(holder, veronica), want: ClaimRefusal{Reason: ClaimSessionHasCharacter, SessionID: holder},
			text: `logical session "` + string(holder) + `" already has a character`,
		},
		{
			command: assignCommand(guest, mara), want: ClaimRefusal{Reason: ClaimCharacterClaimed, CharacterID: mara},
			text: `character "` + string(mara) + `" is currently claimed`,
		},
		{command: releaseCommand(ghost), want: ClaimRefusal{Reason: ClaimUnknownSession, SessionID: ghost}},
		{
			command: releaseCommand(guest), want: ClaimRefusal{Reason: ClaimSessionHasNoCharacter, SessionID: guest},
			text: `logical session "` + string(guest) + `" has no character`,
		},
		{command: moveCommand(nobody, guest), want: ClaimRefusal{Reason: ClaimUnknownCharacter, CharacterID: nobody}},
		{command: moveCommand(veronica, ghost), want: ClaimRefusal{Reason: ClaimUnknownSession, SessionID: ghost}},
		{command: moveCommand(veronica, holder), want: ClaimRefusal{Reason: ClaimSessionHasCharacter, SessionID: holder}},
		{command: moveCommand(mara, holder), want: ClaimRefusal{Reason: ClaimSessionHasCharacter, SessionID: holder}},
		{command: controllerCommand(ghost), want: ClaimRefusal{Reason: ClaimUnknownSession, SessionID: ghost}},
		{command: controllerCommand(guest), want: ClaimRefusal{Reason: ClaimSessionHasNoCharacter, SessionID: guest}},
		{
			command: controllerCommand(away), want: ClaimRefusal{Reason: ClaimSessionDisconnected, SessionID: away},
			text: `logical session "` + string(away) + `" is disconnected`,
		},
	}
	for _, tt := range tests {
		requireClaimRefusal(t, service, tt.command, tt.want)
		if tt.text != "" {
			assert.EqualError(t, &tt.want, tt.text, "the coordinator's error text")
		}
	}

	for _, command := range []claimCommand{
		controllerCommand(holder), moveCommand(boone, guest), releaseCommand(guest), assignCommand(guest, veronica),
	} {
		require.NoError(t, command.check(service.Snapshot()), command.name)
		require.NoError(t, command.run(service), command.name)
	}
}
