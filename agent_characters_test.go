package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

func TestAgentOverseerCharacterMethodsBeforeBind(t *testing.T) {
	t.Parallel()
	overseer := newAgentOverseer()
	profile := agent.CharacterProfile{Name: "Спок", Intelligence: 7}

	for name, call := range map[string]func() (agent.CharacterChange, error){
		"add": func() (agent.CharacterChange, error) { return overseer.AddCharacter(t.Context(), profile, 1) },
		"update": func() (agent.CharacterChange, error) {
			return overseer.UpdateCharacter(t.Context(), "demo_scout", profile, 1)
		},
		"delete": func() (agent.CharacterChange, error) { return overseer.DeleteCharacter(t.Context(), "demo_scout", 1) },
	} {
		change, err := call()
		require.NoError(t, err, name)
		assert.Equal(t, agent.CharacterChange{Error: agentAppUnavailable}, change, name)
	}
}

func TestAgentOverseerCharacterMethodsAreTheAppCommands(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	before := fixture.overseer.Snapshot()
	revision := before.CoordinationRevision()
	require.Positive(t, revision)
	profile := agent.CharacterProfile{Name: "Спок", Intelligence: 7}

	// A moved coordination revision is the only refusal reported as
	// coordination staleness.
	for name, call := range map[string]func() (agent.CharacterChange, error){
		"add": func() (agent.CharacterChange, error) {
			return fixture.overseer.AddCharacter(t.Context(), profile, revision-1)
		},
		"update": func() (agent.CharacterChange, error) {
			return fixture.overseer.UpdateCharacter(t.Context(), "demo_scout", profile, revision-1)
		},
		"delete": func() (agent.CharacterChange, error) {
			return fixture.overseer.DeleteCharacter(t.Context(), "demo_guard", revision-1)
		},
	} {
		_, err := call()
		require.ErrorIs(t, err, agent.ErrCoordinationStale, name)
	}
	unknown, err := fixture.overseer.UpdateCharacter(t.Context(), "ghost", profile, revision)
	require.NoError(t, err, "an unknown character is App's refusal, not coordination staleness")
	require.False(t, unknown.OK)
	require.Contains(t, unknown.Error, "does not exist")
	require.Len(t, unknown.Roster, 4)

	added, err := fixture.overseer.AddCharacter(t.Context(), profile, revision)
	require.NoError(t, err)
	require.True(t, added.OK, "AddCharacter() = %#v", added)
	require.Len(t, added.Roster, 5)
	spock := added.Roster[4]
	require.NotEmpty(t, spock.ID, "App gives the new character its ID")
	require.Equal(t, domain.MasterRosterEntry{ID: spock.ID, Name: "Спок", Intelligence: 7}, spock)
	require.Equal(t, added.Roster, fixture.overseer.Snapshot().Coordination.Roster)

	updated, err := fixture.overseer.UpdateCharacter(t.Context(), spock.ID,
		agent.CharacterProfile{Name: "Спок", Intelligence: 8, HackerPerkAvailable: true}, fixture.overseer.Snapshot().CoordinationRevision())
	require.NoError(t, err)
	require.True(t, updated.OK, "UpdateCharacter() = %#v", updated)
	require.Equal(t, domain.MasterRosterEntry{ID: spock.ID, Name: "Спок", Intelligence: 8, HackerPerkAvailable: true}, updated.Roster[4])

	deleted, err := fixture.overseer.DeleteCharacter(t.Context(), spock.ID, fixture.overseer.Snapshot().CoordinationRevision())
	require.NoError(t, err)
	require.True(t, deleted.OK, "DeleteCharacter() = %#v", deleted)
	require.Equal(t, before.Coordination.Roster, deleted.Roster)

	require.True(t, fixture.app.StartBroadcast().OK)
	during, err := fixture.overseer.UpdateCharacter(t.Context(), "demo_scout", profile, fixture.overseer.Snapshot().CoordinationRevision())
	require.NoError(t, err, "the broadcast refusal is App's, not coordination staleness")
	require.False(t, during.OK)
	require.Equal(t, "player roster cannot change during a broadcast", during.Error)
}

// savedCharacter is one roster entry of a saved player configuration.
type savedCharacter struct {
	ID                  domain.CharacterID `json:"id"`
	Name                string             `json:"name"`
	Intelligence        int                `json:"intelligence"`
	HackerPerkAvailable bool               `json:"hackerPerkAvailable"`
}

// savedRoster reads the roster of the player configuration at path.
func savedRoster(t *testing.T, path string) []savedCharacter {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var file struct {
		Roster []savedCharacter `json:"roster"`
	}
	require.NoError(t, json.Unmarshal(raw, &file))
	return file.Roster
}

// requireRosterSaved checks that the coordination roster and the saved
// player configuration hold the same characters in the same order, and
// returns them.
func requireRosterSaved(t *testing.T, fixture j5Fixture) []savedCharacter {
	t.Helper()
	var roster []savedCharacter
	for _, entry := range fixture.coordination.Snapshot().Roster {
		roster = append(roster, savedCharacter{
			ID: entry.ID, Name: entry.Name, Intelligence: entry.Intelligence, HackerPerkAvailable: entry.HackerPerkAvailable,
		})
	}
	require.Equal(t, roster, savedRoster(t, fixture.playersPath), "players.json holds the Overseer's roster")
	return roster
}

func savedCharacterOf(t *testing.T, roster []savedCharacter, id domain.CharacterID) (savedCharacter, bool) {
	t.Helper()
	for _, character := range roster {
		if character.ID == id {
			return character, true
		}
	}
	return savedCharacter{}, false
}

// callAsDialogClient runs tool as a client with dialogs and returns the
// first answer: a finished result or the confirmation it asks for.
func (tools agentToolsForTest) callAsDialogClient(t *testing.T, tool string, request proto.Message) agent.CallResult {
	t.Helper()
	arguments, err := protojson.Marshal(request)
	require.NoError(t, err)
	result, err := tools.service.CallTool(t.Context(), agent.ToolCall{
		Tool: tool, Arguments: arguments, Capabilities: agent.Capabilities{ElicitationForm: true},
	})
	require.NoError(t, err)
	return result
}

func characterUpdate(digest string, id domain.CharacterID, name string, intelligence int32, perk bool) *agentv1.ChangeCharacterRequest {
	return &agentv1.ChangeCharacterRequest{BasedOnRosterDigest: digest, Change: &agentv1.ChangeCharacterRequest_Update{
		Update: &agentv1.UpdateCharacter{CharacterId: string(id), DisplayName: name, Intelligence: intelligence, HackerPerkAvailable: perk},
	}}
}

// TestAgentJ7MaintainsTheCharacters is quickstart J7 on the server. Claude
// maintains the characters of a demo copy through the real agent.Service
// with the tools registerAgentTools registers, the agentOverseer port, and
// an *App over production session, player-configuration, live, and
// coordination services on the real file system. After each step the
// Overseer's coordination roster and the saved players.json agree.
func TestAgentJ7MaintainsTheCharacters(t *testing.T) {
	fixture := newJ5Fixture(t)
	tools := fixture.tools
	demo, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	sessionPath := filepath.Join(filepath.Dir(fixture.sessionPath), "vault-76.json")
	require.NoError(t, os.WriteFile(sessionPath, demo, 0o600))

	opened := tools.call(t, "open_session", &agentv1.OpenSessionRequest{Path: sessionPath})
	require.False(t, opened.IsError(), "%v", opened.Error)
	linked := tools.call(t, "open_player_config", &agentv1.OpenPlayerConfigRequest{
		Path: fixture.playersPath, BasedOnAuthoringRevision: fixture.overseer.Snapshot().AuthoringRevision,
	})
	require.False(t, linked.IsError(), "%v", linked.Error)

	listed := tools.call(t, "list_characters", &agentv1.ListCharactersRequest{})
	require.False(t, listed.IsError(), "%v", listed.Error)
	list := listed.Result.(*agentv1.CharacterList)
	require.Equal(t, fixture.playersPath, list.GetPlayerConfigPath())
	saved := requireRosterSaved(t, fixture)
	require.Len(t, list.GetRoster(), len(saved))
	for index, character := range list.GetRoster() {
		require.Equal(t, string(saved[index].ID), character.GetCharacterId())
		require.Equal(t, saved[index].Name, character.GetDisplayName())
	}
	digest := list.GetRevisions().GetRosterDigest()
	require.Equal(t, fixture.overseer.Snapshot().RosterDigest(), digest)

	// Add «Спок»: App gives the stable ID, and players.json saves it.
	added := tools.call(t, "change_character", &agentv1.ChangeCharacterRequest{BasedOnRosterDigest: digest,
		Change: &agentv1.ChangeCharacterRequest_Add{Add: &agentv1.AddCharacter{DisplayName: "Спок", Intelligence: 7}}})
	require.False(t, added.IsError(), "%v", added.Error)
	addResult := added.Result.(*agentv1.ChangeCharacterResult)
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, addResult.GetOutcome().GetConfirmation())
	require.True(t, addResult.GetOutcome().GetApplied())
	spock := domain.CharacterID(addResult.GetCharacterId())
	require.NotEmpty(t, spock)
	saved = requireRosterSaved(t, fixture)
	character, ok := savedCharacterOf(t, saved, spock)
	require.True(t, ok, "players.json holds the new character")
	require.Equal(t, savedCharacter{ID: spock, Name: "Спок", Intelligence: 7}, character)
	require.Equal(t, fixture.overseer.Snapshot().RosterDigest(), addResult.GetRevisions().GetRosterDigest())

	// J7 step 1: «У Спока Интеллект 8 и перк Хакер» keeps the ID.
	updated := tools.call(t, "change_character", characterUpdate(addResult.GetRevisions().GetRosterDigest(), spock, "Спок", 8, true))
	require.False(t, updated.IsError(), "%v", updated.Error)
	updateResult := updated.Result.(*agentv1.ChangeCharacterResult)
	require.Equal(t, string(spock), updateResult.GetCharacterId())
	require.Equal(t, []string{"Интеллект персонажа «Спок»: 7 → 8", "Перк «Хакер» персонажа «Спок»: нет → есть"},
		updateResult.GetOutcome().GetEffects())
	character, _ = savedCharacterOf(t, requireRosterSaved(t, fixture), spock)
	require.Equal(t, savedCharacter{ID: spock, Name: "Спок", Intelligence: 8, HackerPerkAvailable: true}, character)

	// A rename keeps the ID.
	renamed := tools.call(t, "change_character", characterUpdate(updateResult.GetRevisions().GetRosterDigest(), spock, "Спок Второй", 8, true))
	require.False(t, renamed.IsError(), "%v", renamed.Error)
	renameResult := renamed.Result.(*agentv1.ChangeCharacterResult)
	require.Equal(t, string(spock), renameResult.GetCharacterId())
	character, _ = savedCharacterOf(t, requireRosterSaved(t, fixture), spock)
	require.Equal(t, savedCharacter{ID: spock, Name: "Спок Второй", Intelligence: 8, HackerPerkAvailable: true}, character)

	// An out-of-range Intelligence changes nothing and says why.
	before := savedRoster(t, fixture.playersPath)
	invalid := tools.call(t, "change_character", characterUpdate(renameResult.GetRevisions().GetRosterDigest(), spock, "Спок Второй", 11, true))
	require.True(t, invalid.IsError())
	require.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, invalid.Error.GetCode())
	require.Contains(t, invalid.Error.GetMessage(), "Интеллект должен быть целым числом от 1 до 10")
	require.Equal(t, before, requireRosterSaved(t, fixture))

	// Deleting an unassigned character asks, and the GM confirms.
	message, deleted := tools.confirm(t, "change_character", &agentv1.ChangeCharacterRequest{
		BasedOnRosterDigest: renameResult.GetRevisions().GetRosterDigest(),
		Change:              &agentv1.ChangeCharacterRequest_Delete{Delete: &agentv1.DeleteCharacter{CharacterId: "demo_guard"}},
	}, agent.DecisionConfirm)
	require.Contains(t, message, "Удалить персонажа «Престон Гарви»")
	require.False(t, deleted.IsError(), "%v", deleted.Error)
	deleteOutcome := deleted.Result.(*agentv1.ChangeCharacterResult).GetOutcome()
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, deleteOutcome.GetConfirmation())
	require.True(t, deleteOutcome.GetApplied())
	saved = requireRosterSaved(t, fixture)
	_, ok = savedCharacterOf(t, saved, "demo_guard")
	require.False(t, ok, "players.json no longer holds the deleted character")
	require.Len(t, saved, 4)

	// J7 step 2, during a broadcast: «Пайпер Райт» is assigned to a
	// connected player and «Ник Валентайн» to one who disconnected; «Спок
	// Второй» is unassigned.
	require.True(t, fixture.app.StartBroadcast().OK)
	broadcast := fixture.coordination.Snapshot().Broadcast.ID
	connected := fixture.coordination.CreateSession("j7-connected")
	selected := fixture.coordination.SelectCharacter(controlservice.CharacterSelection{
		ConnectionID: "j7-connected", SessionID: connected.SessionID, RequestID: "select-1",
		BroadcastID: broadcast, CharacterID: "demo_scout",
	})
	require.True(t, selected.Accepted, "SelectCharacter() = %#v", selected)
	gone := fixture.coordination.CreateSession("j7-gone")
	selected = fixture.coordination.SelectCharacter(controlservice.CharacterSelection{
		ConnectionID: "j7-gone", SessionID: gone.SessionID, RequestID: "select-2",
		BroadcastID: broadcast, CharacterID: "demo_technician",
	})
	require.True(t, selected.Accepted, "SelectCharacter() = %#v", selected)
	fixture.coordination.DetachConnection("j7-gone")
	digest = fixture.overseer.Snapshot().RosterDigest()
	during := savedRoster(t, fixture.playersPath)

	// App refuses every roster change during a broadcast, as the Overseer
	// does, so change_character refuses each of them before asking the GM:
	// even the rename players would see now (rule H) and a deletion (rule D).
	for name, request := range map[string]*agentv1.ChangeCharacterRequest{
		"a rename of the connected player's character":      characterUpdate(digest, "demo_scout", "Пайпер", 7, false),
		"a rename of an unassigned character":               characterUpdate(digest, spock, "Спок Третий", 8, true),
		"a rename of a character whose player disconnected": characterUpdate(digest, "demo_technician", "Ник", 8, true),
		"Intelligence of the connected player's character":  characterUpdate(digest, "demo_scout", "Пайпер Райт", 9, false),
		"a deletion": {
			BasedOnRosterDigest: digest,
			Change:              &agentv1.ChangeCharacterRequest_Delete{Delete: &agentv1.DeleteCharacter{CharacterId: string(spock)}},
		},
	} {
		result := tools.callAsDialogClient(t, "change_character", request)
		require.Nil(t, result.InputRequired, "%s must not ask", name)
		require.NotNil(t, result.Complete, name)
		require.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING, result.Complete.Error.GetCode(), name)
	}
	require.Equal(t, during, requireRosterSaved(t, fixture), "nothing changed during the broadcast")
}

// TestAgentCharacterDeletionStaysOnTheDecidedPlayerConfig covers FR-036 on
// the real App: while Claude's deletion of «Престон Гарви» waits, the GM
// opens a copy of players.json with the same characters. The waiting
// deletion is withdrawn and changes neither file, and App itself refuses a
// deletion whose coordination revision was read before the copy opened, so
// a copy that opens between the guard's last check and the App call is safe
// too.
func TestAgentCharacterDeletionStaysOnTheDecidedPlayerConfig(t *testing.T) {
	fixture := newJ5Fixture(t)
	tools := fixture.tools
	demo, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	sessionPath := filepath.Join(filepath.Dir(fixture.sessionPath), "vault-76.json")
	require.NoError(t, os.WriteFile(sessionPath, demo, 0o600))
	opened := tools.call(t, "open_session", &agentv1.OpenSessionRequest{Path: sessionPath})
	require.False(t, opened.IsError(), "%v", opened.Error)
	linked := tools.call(t, "open_player_config", &agentv1.OpenPlayerConfigRequest{
		Path: fixture.playersPath, BasedOnAuthoringRevision: fixture.overseer.Snapshot().AuthoringRevision,
	})
	require.False(t, linked.IsError(), "%v", linked.Error)
	players, err := os.ReadFile(fixture.playersPath)
	require.NoError(t, err)
	copyPath := filepath.Join(filepath.Dir(fixture.playersPath), "players-copy.json")
	require.NoError(t, os.WriteFile(copyPath, players, 0o600))

	decided := fixture.overseer.Snapshot()
	request := &agentv1.ChangeCharacterRequest{
		BasedOnRosterDigest: decided.RosterDigest(),
		Change:              &agentv1.ChangeCharacterRequest_Delete{Delete: &agentv1.DeleteCharacter{CharacterId: "demo_guard"}},
	}
	asked := tools.callAsDialogClient(t, "change_character", request)
	require.NotNil(t, asked.InputRequired, "a deletion asks (rule D)")

	reopened := fixture.overseer.OpenPlayerConfigAt(t.Context(), copyPath, fixture.overseer.Snapshot().AuthoringRevision)
	require.True(t, reopened.OK, "OpenPlayerConfigAt(copy) = %#v", reopened)
	current := fixture.overseer.Snapshot()
	require.Equal(t, decided.RosterDigest(), current.RosterDigest(), "the copy holds the same characters")
	// Only the App's own delivery of the state after the copy opened can
	// withdraw; once the GM answers, the guard's last check would refuse it
	// as STALE instead.
	fixture.deliveries.await(t, current.CoordinationRevision())

	arguments, err := protojson.Marshal(request)
	require.NoError(t, err)
	answered, err := tools.service.CallTool(t.Context(), agent.ToolCall{
		Tool: "change_character", Arguments: arguments, Capabilities: agent.Capabilities{ElicitationForm: true},
		Continuation: &agent.Continuation{ConfirmationID: asked.InputRequired.ConfirmationID, Decision: agent.DecisionConfirm},
	})
	require.NoError(t, err)
	require.NotNil(t, answered.Complete)
	outcome := answered.Complete.Result.(*agentv1.ChangeCharacterResult).GetOutcome()
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
	assert.False(t, outcome.GetApplied())

	stale, err := fixture.overseer.DeleteCharacter(t.Context(), "demo_guard", decided.CoordinationRevision())
	require.ErrorIs(t, err, agent.ErrCoordinationStale, "App refuses a revision read before the copy opened")
	assert.False(t, stale.OK)
	for _, path := range []string{fixture.playersPath, copyPath} {
		_, kept := savedCharacterOf(t, savedRoster(t, path), "demo_guard")
		assert.True(t, kept, "%s still holds «Престон Гарви»", path)
	}
}

// TestAgentRefusesAClaimChangeAppRefusesWithoutAsking covers FR-028, FR-034,
// and FR-036 on the real App: a player or character action whose change the
// coordinator refuses, such as a character for a player who already has one,
// is refused at once with a reason naming the player or character. It never
// asks the GM to confirm a change App then refuses, and App itself refuses
// the same change.
func TestAgentRefusesAClaimChangeAppRefusesWithoutAsking(t *testing.T) {
	t.Parallel()
	fixture, tools := newAgentServiceFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	_, hacker := joinAgentFixturePlayer(t, fixture, "hacker")
	guest := fixture.coordination.CreateSession("agent-guest").SessionID
	away := fixture.coordination.CreateSession("agent-away").SessionID
	roster := fixture.coordination.Snapshot().Roster
	require.GreaterOrEqual(t, len(roster), 3)
	require.True(t, fixture.app.AssignCharacter(AssignmentPayload{SessionID: away, CharacterID: roster[1].ID}).OK)
	fixture.coordination.DetachConnection("agent-away")
	var guestName string
	for _, session := range fixture.coordination.Snapshot().Sessions {
		if session.ID == guest {
			guestName = session.FallbackName
		}
	}
	require.NotEmpty(t, guestName)

	tests := []struct {
		name    string
		request *agentv1.PerformLiveActionRequest
		names   string
		app     func() CoordinationCommandResult
	}{
		{
			name:    "a character for a player who already has one",
			request: claimAction(&agentv1.AssignCharacter{LogicalSessionId: string(hacker), CharacterId: string(roster[2].ID)}),
			names:   roster[0].Name,
			app: func() CoordinationCommandResult {
				return fixture.app.AssignCharacter(AssignmentPayload{SessionID: hacker, CharacterID: roster[2].ID})
			},
		},
		{
			name:    "a character another player holds",
			request: claimAction(&agentv1.AssignCharacter{LogicalSessionId: string(guest), CharacterId: string(roster[0].ID)}),
			names:   roster[0].Name,
			app: func() CoordinationCommandResult {
				return fixture.app.AssignCharacter(AssignmentPayload{SessionID: guest, CharacterID: roster[0].ID})
			},
		},
		{
			name:    "a release from a player without a character",
			request: claimAction(&agentv1.ReleaseCharacter{LogicalSessionId: string(guest)}),
			names:   guestName,
			app:     func() CoordinationCommandResult { return fixture.app.ReleaseCharacter(string(guest)) },
		},
		{
			name:    "a move to a player who already has a character",
			request: claimAction(&agentv1.MoveCharacter{CharacterId: string(roster[2].ID), DestinationSessionId: string(hacker)}),
			names:   roster[0].Name,
			app: func() CoordinationCommandResult {
				return fixture.app.MoveCharacter(MoveCharacterPayload{CharacterID: roster[2].ID, ToSessionID: hacker})
			},
		},
		{
			name:    "control for a player without a character",
			request: claimAction(&agentv1.SetController{LogicalSessionId: string(guest)}),
			names:   guestName,
			app:     func() CoordinationCommandResult { return fixture.app.SetActiveController(string(guest)) },
		},
		{
			name:    "control for a disconnected player",
			request: claimAction(&agentv1.SetController{LogicalSessionId: string(away)}),
			names:   roster[1].Name,
			app:     func() CoordinationCommandResult { return fixture.app.SetActiveController(string(away)) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			revision := fixture.coordination.Revision()

			result := tools.callAsDialogClient(t, "perform_live_action", tt.request)

			require.Nil(t, result.InputRequired, "a change App refuses never asks the GM")
			require.NotNil(t, result.Complete)
			require.NotNil(t, result.Complete.Error)
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, result.Complete.Error.GetCode(),
				result.Complete.Error.GetMessage())
			assert.Contains(t, result.Complete.Error.GetMessage(), agent.Quote(tt.names), "the reason names the player or character")
			assert.Equal(t, revision, fixture.coordination.Revision(), "nothing changed")
			refused := tt.app()
			assert.False(t, refused.OK, "App refuses the same change")
			assert.NotEmpty(t, refused.Error)
		})
	}
}

// TestAgentRefusesARenameAppRefusesWithoutAsking covers FR-022 and step 1 of
// the order of a confirmed call on the real App: during a broadcast, where a
// rename asks the GM, a fallback name over the 80-rune cap is refused at once
// with LIMIT_EXCEEDED naming the limit, and one another player goes by with
// INVALID_ARGUMENT naming that player. App itself refuses the same renames,
// and a name at the cap still asks.
func TestAgentRefusesARenameAppRefusesWithoutAsking(t *testing.T) {
	t.Parallel()
	fixture, tools := newAgentServiceFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	guest := fixture.coordination.CreateSession("agent-guest").SessionID
	tablet := fixture.coordination.CreateSession("agent-tablet").SessionID
	require.True(t, fixture.app.RenameLogicalSession(LogicalSessionRenamePayload{SessionID: tablet, FallbackName: "Планшет"}).OK)
	longest := strings.Repeat("ж", controlservice.MaxFallbackNameRunes)

	tests := []struct {
		name     string
		fallback string
		code     agentv1.AgentErrorCode
		limit    string
		contains []string
	}{
		{
			name: "a name over the cap", fallback: longest + "ж",
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED, limit: "fallbackName", contains: []string{"80"},
		},
		{
			name: "another player's name", fallback: " Планшет ",
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, contains: []string{"«Планшет»", string(tablet)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			revision := fixture.coordination.Revision()

			result := tools.callAsDialogClient(t, "perform_live_action", renameAction(guest, tt.fallback))

			require.Nil(t, result.InputRequired, "a rename App refuses never asks the GM")
			require.NotNil(t, result.Complete)
			require.NotNil(t, result.Complete.Error)
			assert.Equal(t, tt.code, result.Complete.Error.GetCode(), result.Complete.Error.GetMessage())
			assert.Equal(t, tt.limit, result.Complete.Error.GetLimit())
			for _, part := range tt.contains {
				assert.Contains(t, result.Complete.Error.GetMessage(), part)
			}
			assert.Equal(t, revision, fixture.coordination.Revision(), "nothing changed")
			refused := fixture.app.RenameLogicalSession(LogicalSessionRenamePayload{SessionID: guest, FallbackName: tt.fallback})
			assert.False(t, refused.OK, "App refuses the same rename")
		})
	}

	asked := tools.callAsDialogClient(t, "perform_live_action", renameAction(guest, " "+longest+" "))
	require.NotNil(t, asked.InputRequired, "a name at the cap asks the GM: %#v", asked.Complete)
}

// renameAction wraps rename_logical_session as a perform_live_action request.
func renameAction(sessionID domain.LogicalSessionID, fallbackName string) *agentv1.PerformLiveActionRequest {
	return &agentv1.PerformLiveActionRequest{Action: &agentv1.PerformLiveActionRequest_RenameLogicalSession{
		RenameLogicalSession: &agentv1.RenameLogicalSession{LogicalSessionId: string(sessionID), FallbackName: fallbackName},
	}}
}

// claimAction wraps a player or character action as a perform_live_action
// request.
func claimAction(action proto.Message) *agentv1.PerformLiveActionRequest {
	request := &agentv1.PerformLiveActionRequest{}
	switch action := action.(type) {
	case *agentv1.AssignCharacter:
		request.Action = &agentv1.PerformLiveActionRequest_AssignCharacter{AssignCharacter: action}
	case *agentv1.ReleaseCharacter:
		request.Action = &agentv1.PerformLiveActionRequest_ReleaseCharacter{ReleaseCharacter: action}
	case *agentv1.MoveCharacter:
		request.Action = &agentv1.PerformLiveActionRequest_MoveCharacter{MoveCharacter: action}
	case *agentv1.SetController:
		request.Action = &agentv1.PerformLiveActionRequest_SetController{SetController: action}
	}
	return request
}

// coordinationSession returns the logical session id as the coordinator
// holds it now.
func coordinationSession(t *testing.T, fixture agentOverseerFixture, id domain.LogicalSessionID) domain.MasterSessionEntry {
	t.Helper()
	for _, session := range fixture.coordination.Snapshot().Sessions {
		if session.ID == id {
			return session
		}
	}
	require.FailNow(t, "the logical session does not exist", "session %q", id)
	return domain.MasterSessionEntry{}
}

// controllerOf returns the logical session that controls the running
// broadcast, or "".
func controllerOf(t *testing.T, fixture agentOverseerFixture) domain.LogicalSessionID {
	t.Helper()
	broadcast := fixture.coordination.Snapshot().Broadcast
	require.NotNil(t, broadcast, "a broadcast runs")
	if broadcast.ControllerSessionID == nil {
		return ""
	}
	return *broadcast.ControllerSessionID
}

// TestAgentClaimTakenMeanwhileWithdrawsClaudesConfirmation covers FR-036 on
// the real App with two clients at the table: Claude's assignment or move of
// a free character waits for the GM while another player picks that
// character. The confirmation describes the character as free, so it is
// withdrawn: nothing of Claude's applies, and the player keeps the
// character. Unguarded, the move would take it from a player the GM never
// saw, and the assignment would end CONFIRMED with App's refusal.
func TestAgentClaimTakenMeanwhileWithdrawsClaudesConfirmation(t *testing.T) {
	t.Parallel()
	tests := map[string]func(guest domain.LogicalSessionID, character domain.CharacterID) *agentv1.PerformLiveActionRequest{
		"assign_character": func(guest domain.LogicalSessionID, character domain.CharacterID) *agentv1.PerformLiveActionRequest {
			return claimAction(&agentv1.AssignCharacter{LogicalSessionId: string(guest), CharacterId: string(character)})
		},
		"move_character": func(guest domain.LogicalSessionID, character domain.CharacterID) *agentv1.PerformLiveActionRequest {
			return claimAction(&agentv1.MoveCharacter{CharacterId: string(character), DestinationSessionId: string(guest)})
		},
	}
	for name, request := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture, tools := newAgentServiceFixture(t)
			require.True(t, fixture.app.StartBroadcast().OK)
			joinAgentFixturePlayer(t, fixture, "hacker")
			guest := fixture.coordination.CreateSession("agent-guest").SessionID
			character := fixture.coordination.Snapshot().Roster[1]
			require.Nil(t, character.ClaimedBySessionID, "the character is free when Claude asks")
			call := request(guest, character.ID)
			asked := tools.callAsDialogClient(t, "perform_live_action", call)
			require.NotNil(t, asked.InputRequired, "during a broadcast the action asks the GM")

			rival := fixture.coordination.CreateSession("agent-rival").SessionID
			picked := fixture.coordination.SelectCharacter(controlservice.CharacterSelection{
				ConnectionID: "agent-rival", SessionID: rival, RequestID: "select-rival",
				BroadcastID: fixture.coordination.Snapshot().Broadcast.ID, CharacterID: character.ID,
			})
			require.True(t, picked.Accepted, "SelectCharacter() = %#v", picked)
			// Only the App's own delivery of the state after the pick can
			// withdraw; once the GM answers, the guard's last check would
			// refuse it as STALE instead.
			fixture.deliveries.await(t, fixture.coordination.Snapshot().Revision)
			arguments, err := protojson.Marshal(call)
			require.NoError(t, err)
			answered, err := tools.service.CallTool(t.Context(), agent.ToolCall{
				Tool: "perform_live_action", Arguments: arguments, Capabilities: agent.Capabilities{ElicitationForm: true},
				Continuation: &agent.Continuation{ConfirmationID: asked.InputRequired.ConfirmationID, Decision: agent.DecisionConfirm},
			})

			require.NoError(t, err)
			require.NotNil(t, answered.Complete)
			outcome := answered.Complete.Result.(*agentv1.LiveActionResult).GetOutcome()
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
			assert.False(t, outcome.GetApplied())
			held := coordinationSession(t, fixture, rival).Character
			require.NotNil(t, held, "the player keeps the character")
			assert.Equal(t, character.ID, held.ID)
			assert.Nil(t, coordinationSession(t, fixture, guest).Character, "Claude's player got nothing")
		})
	}
}

// TestAgentClaimConfirmationNamesTheControlChange covers FR-034 on the real
// App: a character action changes control as the coordinator decides, and
// the confirmation names that change besides the character. Releasing or
// moving the controller's character clears control without handing it to
// anyone; the first character of a connected player becomes control when
// nobody controls; a player who gets a character and no control becomes an
// observer. After the GM confirms, the state is the one described.
func TestAgentClaimConfirmationNamesTheControlChange(t *testing.T) {
	t.Parallel()
	type table struct {
		hacker, guest domain.MasterSessionEntry
		roster        []domain.MasterRosterEntry
	}
	tests := []struct {
		name string
		// controlled is set when a player controls before Claude asks.
		controlled bool
		request    func(table) *agentv1.PerformLiveActionRequest
		effects    func(table) []string
		// controller is the controller after the change, and observer the
		// player who becomes an observer, if any.
		controller func(table) domain.LogicalSessionID
		observer   func(table) domain.LogicalSessionID
	}{
		{
			name: "release the controller's character", controlled: true,
			request: func(at table) *agentv1.PerformLiveActionRequest {
				return claimAction(&agentv1.ReleaseCharacter{LogicalSessionId: string(at.hacker.ID)})
			},
			effects: func(at table) []string {
				return []string{
					agent.EffectLine("Игрок "+agent.Quote(at.hacker.FallbackName), agent.Quote(at.roster[0].Name), "без персонажа"),
					agent.EffectLine("Управляющий", agent.Quote(at.roster[0].Name), "нет"),
				}
			},
			controller: func(table) domain.LogicalSessionID { return "" },
			observer:   func(table) domain.LogicalSessionID { return "" },
		},
		{
			name: "move the controller's character", controlled: true,
			request: func(at table) *agentv1.PerformLiveActionRequest {
				return claimAction(&agentv1.MoveCharacter{CharacterId: string(at.roster[0].ID), DestinationSessionId: string(at.guest.ID)})
			},
			effects: func(at table) []string {
				return []string{
					agent.EffectLine("Персонаж "+agent.Quote(at.roster[0].Name),
						"игрок "+agent.Quote(at.hacker.FallbackName), "игрок "+agent.Quote(at.guest.FallbackName)),
					agent.EffectLine("Управляющий", agent.Quote(at.roster[0].Name), "нет"),
					agent.Quote(at.guest.FallbackName) + " станет наблюдателем",
				}
			},
			controller: func(table) domain.LogicalSessionID { return "" },
			observer:   func(at table) domain.LogicalSessionID { return at.guest.ID },
		},
		{
			name: "assign to a connected player while nobody controls",
			request: func(at table) *agentv1.PerformLiveActionRequest {
				return claimAction(&agentv1.AssignCharacter{LogicalSessionId: string(at.guest.ID), CharacterId: string(at.roster[1].ID)})
			},
			effects: func(at table) []string {
				return []string{
					agent.EffectLine("Игрок "+agent.Quote(at.guest.FallbackName), "без персонажа", agent.Quote(at.roster[1].Name)),
					agent.EffectLine("Управляющий", "нет", agent.Quote(at.guest.FallbackName)),
				}
			},
			controller: func(at table) domain.LogicalSessionID { return at.guest.ID },
			observer:   func(table) domain.LogicalSessionID { return "" },
		},
		{
			name: "assign while someone controls", controlled: true,
			request: func(at table) *agentv1.PerformLiveActionRequest {
				return claimAction(&agentv1.AssignCharacter{LogicalSessionId: string(at.guest.ID), CharacterId: string(at.roster[1].ID)})
			},
			effects: func(at table) []string {
				return []string{
					agent.EffectLine("Игрок "+agent.Quote(at.guest.FallbackName), "без персонажа", agent.Quote(at.roster[1].Name)),
					agent.Quote(at.guest.FallbackName) + " станет наблюдателем",
				}
			},
			controller: func(at table) domain.LogicalSessionID { return at.hacker.ID },
			observer:   func(at table) domain.LogicalSessionID { return at.guest.ID },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fixture, tools := newAgentServiceFixture(t)
			require.True(t, fixture.app.StartBroadcast().OK)
			var at table
			if tt.controlled {
				_, hacker := joinAgentFixturePlayer(t, fixture, "hacker")
				require.Equal(t, hacker, controllerOf(t, fixture))
				at.hacker = coordinationSession(t, fixture, hacker)
			}
			at.guest = coordinationSession(t, fixture, fixture.coordination.CreateSession("agent-guest").SessionID)
			at.roster = fixture.coordination.Snapshot().Roster
			require.GreaterOrEqual(t, len(at.roster), 2)
			want := tt.effects(at)

			message, confirmed := tools.confirm(t, "perform_live_action", tt.request(at), agent.DecisionConfirm)

			require.Nil(t, confirmed.Error, "%v", confirmed.Error)
			outcome := confirmed.Result.(*agentv1.LiveActionResult).GetOutcome()
			require.True(t, outcome.GetApplied())
			effects := outcome.GetEffects()
			require.NotEmpty(t, effects)
			assert.Equal(t, want, effects[1:], "after its headline, the confirmation names the control change")
			for _, line := range want {
				assert.Contains(t, message, line, "the GM read it")
			}
			assert.Equal(t, tt.controller(at), controllerOf(t, fixture), "control is as described")
			if observer := tt.observer(at); observer != "" {
				assert.Equal(t, domain.PlayerRoleObserver, coordinationSession(t, fixture, observer).Role,
					"the player became an observer, as described")
			}
		})
	}
}
