package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

// playersPath is the player configuration the character snapshots load.
const playersPath = "/Campaigns/g1/characters/players.json"

// rosterSnapshot is a session open between broadcasts with a player
// configuration of three characters and one connected player.
func rosterSnapshot() Snapshot {
	return Snapshot{
		Session:           &domain.Session{Version: 1, Name: "Убежище 76"},
		SessionRevision:   12,
		AuthoringRevision: 5,
		Coordination: &domain.MasterCoordinationState{
			Revision:     40,
			PlayerConfig: &domain.PlayerConfigMetadata{Status: "loaded", Name: "players", FilePath: playersPath, Version: 1},
			Roster: []domain.MasterRosterEntry{
				{ID: "c-spock", Name: "Спок", Intelligence: 7},
				{ID: "c-nora", Name: "Нора", Intelligence: 8, HackerPerkAvailable: true},
				{ID: "c-irma", Name: "Ирма", Intelligence: 6},
			},
			Sessions: []domain.MasterSessionEntry{{ID: "ls-1", FallbackName: "Ноутбук Лены", Connected: true}},
		},
	}
}

// rosterBroadcastSnapshot is rosterSnapshot during a broadcast: «Нора» is
// assigned to the connected player ls-1, «Ирма» to ls-2, whose player has
// disconnected, and «Спок» to nobody.
func rosterBroadcastSnapshot() Snapshot {
	snapshot := rosterSnapshot()
	coordination := snapshot.Coordination
	coordination.Broadcast = &domain.MasterBroadcastState{ID: "b-1", ControllerSessionID: new(domain.LogicalSessionID("ls-1"))}
	coordination.Roster[1].ClaimedBySessionID = new(domain.LogicalSessionID("ls-1"))
	coordination.Roster[2].ClaimedBySessionID = new(domain.LogicalSessionID("ls-2"))
	coordination.Sessions = []domain.MasterSessionEntry{
		{
			ID: "ls-1", FallbackName: "Ноутбук Лены", Connected: true, Role: domain.PlayerRoleActive,
			Character: &domain.PlayerCharacter{ID: "c-nora", Name: "Нора"},
		},
		{
			ID: "ls-2", FallbackName: "Планшет", Role: domain.PlayerRoleObserver,
			Character: &domain.PlayerCharacter{ID: "c-irma", Name: "Ирма"},
		},
	}
	return snapshot
}

func characterHarness(t *testing.T, snapshot Snapshot) *serviceHarness {
	t.Helper()
	h := newServiceHarness(t)
	h.overseer.set(snapshot)
	h.register(t, "list_characters", ListCharacters)
	h.register(t, "change_character", ChangeCharacter(h.overseer))
	return h
}

func addCharacter(based, name string, intelligence int32, perk bool) *agentv1.ChangeCharacterRequest {
	return &agentv1.ChangeCharacterRequest{BasedOnRosterDigest: based, Change: &agentv1.ChangeCharacterRequest_Add{
		Add: &agentv1.AddCharacter{DisplayName: name, Intelligence: intelligence, HackerPerkAvailable: perk},
	}}
}

func updateCharacter(based, id, name string, intelligence int32, perk bool) *agentv1.ChangeCharacterRequest {
	return &agentv1.ChangeCharacterRequest{BasedOnRosterDigest: based, Change: &agentv1.ChangeCharacterRequest_Update{
		Update: &agentv1.UpdateCharacter{CharacterId: id, DisplayName: name, Intelligence: intelligence, HackerPerkAvailable: perk},
	}}
}

func deleteCharacter(based, id string) *agentv1.ChangeCharacterRequest {
	return &agentv1.ChangeCharacterRequest{BasedOnRosterDigest: based, Change: &agentv1.ChangeCharacterRequest_Delete{
		Delete: &agentv1.DeleteCharacter{CharacterId: id},
	}}
}

// acceptCharacters makes the fake App accept every character change at
// once, even during a broadcast, with the roster unchanged.
func acceptCharacters(h *serviceHarness) {
	h.overseer.characterAnswer = func(characterCall) (CharacterChange, error) {
		return CharacterChange{OK: true, Roster: h.overseer.Snapshot().Coordination.Roster}, nil
	}
}

func characterResultOf(t *testing.T, complete Complete) *agentv1.ChangeCharacterResult {
	t.Helper()
	result, ok := complete.Result.(*agentv1.ChangeCharacterResult)
	require.True(t, ok, "result is %T", complete.Result)
	return result
}

func rosterEntry(t *testing.T, snapshot Snapshot, id domain.CharacterID) domain.MasterRosterEntry {
	t.Helper()
	for _, entry := range snapshot.Coordination.Roster {
		if entry.ID == id {
			return entry
		}
	}
	require.FailNow(t, "character is not in the roster", "character %q", id)
	return domain.MasterRosterEntry{}
}

func TestListCharactersMatchesTheRosterAndTheLogicalSessions(t *testing.T) {
	snapshot := rosterBroadcastSnapshot()
	h := characterHarness(t, snapshot)

	complete := h.complete(t, "list_characters", `{}`)

	require.False(t, complete.IsError(), "%v", complete.Error)
	want := &agentv1.CharacterList{
		PlayerConfigPath: playersPath,
		Revisions:        snapshot.Revisions(),
		Roster: []*privatev1.CharacterState{
			{CharacterId: "c-spock", DisplayName: "Спок", Intelligence: 7},
			{CharacterId: "c-nora", DisplayName: "Нора", Intelligence: 8, HackerPerkAvailable: true, LogicalSessionId: new("ls-1")},
			{CharacterId: "c-irma", DisplayName: "Ирма", Intelligence: 6, LogicalSessionId: new("ls-2")},
		},
		LogicalSessions: []*privatev1.LogicalSessionState{
			{
				LogicalSessionId: "ls-1", FallbackName: "Ноутбук Лены", Connected: true, ActiveStreams: 1,
				CharacterId: new("c-nora"), Role: playerv1.PlayerRole_PLAYER_ROLE_ACTIVE,
			},
			{
				LogicalSessionId: "ls-2", FallbackName: "Планшет", CharacterId: new("c-irma"),
				Role: playerv1.PlayerRole_PLAYER_ROLE_OBSERVER,
			},
		},
	}
	assert.Empty(t, cmp.Diff(want, complete.Result, protocmp.Transform()))
	assert.Equal(t, snapshot.RosterDigest(), complete.Result.(*agentv1.CharacterList).GetRevisions().GetRosterDigest(),
		"the digest is the one change_character takes")

	t.Run("no player configuration", func(t *testing.T) {
		snapshot := rosterSnapshot()
		snapshot.Coordination = &domain.MasterCoordinationState{Revision: 3}
		h := characterHarness(t, snapshot)
		complete := h.complete(t, "list_characters", `{}`)
		require.False(t, complete.IsError(), "%v", complete.Error)
		list := complete.Result.(*agentv1.CharacterList)
		assert.Empty(t, list.GetPlayerConfigPath())
		assert.Empty(t, list.GetRoster())
	})

	t.Run("no session", func(t *testing.T) {
		h := characterHarness(t, Snapshot{})
		complete := h.complete(t, "list_characters", `{}`)
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION, complete.Error.GetCode())
	})
}

func TestChangeCharacterAddsAndUpdatesUnderTheStableIDTheAppGives(t *testing.T) {
	snapshot := rosterSnapshot()
	h := characterHarness(t, snapshot)

	added := h.complete(t, "change_character", argsOf(t, addCharacter(snapshot.RosterDigest(), "  Сэм  ", 5, false)))

	require.False(t, added.IsError(), "%v", added.Error)
	outcome := outcomeOf(t, added.Result)
	assert.True(t, outcome.GetApplied())
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, outcome.GetConfirmation())
	assert.Equal(t, []string{"Новый персонаж «Сэм»: интеллект 5, перк «Хакер» нет"}, outcome.GetEffects())
	newID := domain.CharacterID(characterResultOf(t, added).GetCharacterId())
	assert.Equal(t, domain.CharacterID("c-new-40"), newID, "App gives the new character its stable ID (FR-055)")
	assert.Equal(t, []characterCall{{
		method: "AddCharacter", profile: CharacterProfile{Name: "Сэм", Intelligence: 5}, coordinationRevision: 40,
	}}, h.overseer.recordedCharacterCalls(), "the name is trimmed as the Overseer trims it")
	assert.Len(t, characterResultOf(t, added).GetRoster(), 4)
	assert.Empty(t, cmp.Diff(h.overseer.Snapshot().Revisions(), characterResultOf(t, added).GetRevisions(), protocmp.Transform()),
		"the result reports the revisions after the call")

	// J7 step 1: «У Спока Интеллект 8 и перк Хакер».
	current := h.overseer.Snapshot()
	updated := h.complete(t, "change_character", argsOf(t, updateCharacter(current.RosterDigest(), "c-spock", "Спок", 8, true)))

	require.False(t, updated.IsError(), "%v", updated.Error)
	assert.Equal(t, "c-spock", characterResultOf(t, updated).GetCharacterId())
	assert.Equal(t, []string{
		"Интеллект персонажа «Спок»: 7 → 8",
		"Перк «Хакер» персонажа «Спок»: нет → есть",
	}, outcomeOf(t, updated.Result).GetEffects())
	assert.Equal(t, domain.MasterRosterEntry{ID: "c-spock", Name: "Спок", Intelligence: 8, HackerPerkAvailable: true},
		rosterEntry(t, h.overseer.Snapshot(), "c-spock"))

	current = h.overseer.Snapshot()
	renamed := h.complete(t, "change_character", argsOf(t, updateCharacter(current.RosterDigest(), string(newID), "Сэм Хоторн", 5, false)))

	require.False(t, renamed.IsError(), "%v", renamed.Error)
	assert.Equal(t, string(newID), characterResultOf(t, renamed).GetCharacterId(), "a rename keeps the ID (FR-055)")
	assert.Equal(t, []string{"Имя персонажа: «Сэм» → «Сэм Хоторн»"}, outcomeOf(t, renamed.Result).GetEffects())
	assert.Equal(t, "Сэм Хоторн", rosterEntry(t, h.overseer.Snapshot(), newID).Name)
	calls := h.overseer.recordedCharacterCalls()
	require.Len(t, calls, 3)
	assert.Equal(t, characterCall{
		method: "UpdateCharacter", id: newID, profile: CharacterProfile{Name: "Сэм Хоторн", Intelligence: 5},
		coordinationRevision: current.CoordinationRevision(),
	}, calls[2])

	requests := h.sink.events(recordRequest)
	require.Len(t, requests, 3)
	assert.Equal(t, "add_character", requests[0].fields["action"])
	assert.NotContains(t, requests[0].fields, "target_ids", "a new character has no ID yet")
	assert.Equal(t, "update_character", requests[1].fields["action"])
	assert.Equal(t, []string{"c-spock"}, requests[1].fields["target_ids"])
	for _, record := range h.sink.all() {
		encoded, err := json.Marshal(record.fields)
		require.NoError(t, err)
		for _, name := range []string{"Спок", "Сэм"} {
			assert.NotContains(t, string(encoded), name, "%s records never hold character names (FR-057)", record.event)
		}
	}
}

func TestChangeCharacterRefusesAnInvalidProfileWithTheOverseerWording(t *testing.T) {
	snapshot := rosterSnapshot()
	digest := snapshot.RosterDigest()
	tests := map[string]struct {
		request *agentv1.ChangeCharacterRequest
		code    string
		message string
		entity  string
	}{
		"Intelligence 0 on add": {
			request: addCharacter(digest, "Сэм", 0, false),
			code:    "character-intelligence", message: "Интеллект должен быть целым числом от 1 до 10",
		},
		"Intelligence 11 on add": {
			request: addCharacter(digest, "Сэм", 11, true),
			code:    "character-intelligence", message: "Интеллект должен быть целым числом от 1 до 10",
		},
		"Intelligence 11 on update": {
			request: updateCharacter(digest, "c-spock", "Спок", 11, false),
			code:    "character-intelligence", message: "Интеллект должен быть целым числом от 1 до 10", entity: "c-spock",
		},
		"a blank name": {
			request: updateCharacter(digest, "c-spock", "   ", 8, false),
			code:    "character-name", message: "Укажите имя персонажа", entity: "c-spock",
		},
		"a name over 80 characters": {
			request: addCharacter(digest, strings.Repeat("Я", domain.MaxCharacterNameRunes+1), 5, false),
			code:    "character-name", message: "не длиннее 80 символов",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := characterHarness(t, snapshot)

			complete := h.complete(t, "change_character", argsOf(t, tt.request))

			require.True(t, complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
			assert.Contains(t, complete.Error.GetMessage(), tt.message)
			assert.Contains(t, complete.Error.GetMessage(), "ничего не изменено")
			require.Len(t, complete.Error.GetIssues(), 1)
			issue := complete.Error.GetIssues()[0]
			assert.Equal(t, tt.code, issue.GetCode())
			assert.Contains(t, issue.GetMessage(), tt.message)
			if tt.entity != "" {
				assert.Equal(t, "character", issue.GetEntityKind())
				assert.Equal(t, tt.entity, issue.GetEntityId())
			}
			assert.False(t, outcomeOf(t, complete.Result).GetApplied())
			assert.Empty(t, h.overseer.recordedCharacterCalls(), "nothing reaches App")
			assert.Equal(t, snapshot.RosterDigest(), h.overseer.Snapshot().RosterDigest(), "nothing changes")
		})
	}
}

func TestChangeCharacterRefusesAStaleRosterDigest(t *testing.T) {
	read := rosterSnapshot()
	current := rosterSnapshot()
	current.Coordination.Roster[0].Intelligence = 9 // the GM edited «Спок» in the Overseer
	current.Coordination.Revision++

	for name, request := range map[string]*agentv1.ChangeCharacterRequest{
		"add":    addCharacter(read.RosterDigest(), "Сэм", 5, false),
		"update": updateCharacter(read.RosterDigest(), "c-spock", "Спок", 8, true),
		"delete": deleteCharacter(read.RosterDigest(), "c-irma"),
	} {
		t.Run(name, func(t *testing.T) {
			h := characterHarness(t, current)

			result := h.call(t, "change_character", argsOf(t, request), dialogOnly)

			require.NotNil(t, result.Complete, "a stale change never asks")
			require.True(t, result.Complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, result.Complete.Error.GetCode())
			assert.Contains(t, result.Complete.Error.GetMessage(), "list_characters")
			assert.Empty(t, h.overseer.recordedCharacterCalls())
		})
	}

	t.Run("no digest", func(t *testing.T) {
		h := characterHarness(t, current)
		complete := h.complete(t, "change_character", argsOf(t, addCharacter("", "Сэм", 5, false)))
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, complete.Error.GetCode())
		assert.Empty(t, h.overseer.recordedCharacterCalls())
	})
}

// TestChangeCharacterStaleRefusalListsTheChangedCharacters covers T122
// (FR-019): a stale based_on_roster_digest is refused with the current
// digest and the characters that changed since the roster Claude read, while
// the agent still knows that roster, and says so when it does not.
func TestChangeCharacterStaleRefusalListsTheChangedCharacters(t *testing.T) {
	read := rosterSnapshot()
	// Meanwhile the GM edits «Спок», removes «Ирма», and adds «Сэм».
	current := rosterSnapshot()
	current.Coordination.Roster = []domain.MasterRosterEntry{
		{ID: "c-spock", Name: "Спок", Intelligence: 9},
		{ID: "c-nora", Name: "Нора", Intelligence: 8, HackerPerkAvailable: true},
		{ID: "c-sam", Name: "Сэм", Intelligence: 5},
	}
	current.Coordination.Revision++
	type item struct{ code, kind, id string }
	itemsOf := func(issues []*agentv1.ValidationIssue) []item {
		var items []item
		for _, issue := range issues {
			items = append(items, item{issue.GetCode(), issue.GetEntityKind(), issue.GetEntityId()})
		}
		return items
	}
	requireStale := func(t *testing.T, complete Complete) {
		t.Helper()
		require.True(t, complete.IsError())
		require.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
		assert.Contains(t, complete.Error.GetMessage(), "list_characters")
		assert.Equal(t, current.RosterDigest(), characterResultOf(t, complete).GetRevisions().GetRosterDigest(),
			"the refusal carries the current digest")
	}
	changed := []item{{"changed", "character", "c-spock"}, {"added", "character", "c-sam"}, {"removed", "character", "c-irma"}}

	t.Run("the roster Claude read is known", func(t *testing.T) {
		h := characterHarness(t, read)
		require.False(t, h.complete(t, "list_characters", `{}`).IsError())
		h.overseer.set(current)

		complete := h.complete(t, "change_character", argsOf(t, updateCharacter(read.RosterDigest(), "c-nora", "Нора", 8, false)))

		requireStale(t, complete)
		assert.Contains(t, complete.Error.GetMessage(), "Изменилось персонажей: 3")
		assert.ElementsMatch(t, changed, itemsOf(complete.Error.GetIssues()), "the refusal lists exactly the changed characters")
		assert.Empty(t, h.overseer.recordedCharacterCalls())
	})

	t.Run("the roster Claude read is unknown", func(t *testing.T) {
		h := characterHarness(t, current)

		complete := h.complete(t, "change_character", argsOf(t, updateCharacter(strings.Repeat("0", 64), "c-nora", "Нора", 8, false)))

		requireStale(t, complete)
		assert.Contains(t, complete.Error.GetMessage(), "уже неизвестен")
		assert.Empty(t, complete.Error.GetIssues())
	})

	t.Run("a confirmed deletion gone stale", func(t *testing.T) {
		h := characterHarness(t, read)
		arguments := argsOf(t, deleteCharacter(read.RosterDigest(), "c-nora"))
		first := h.call(t, "change_character", arguments, dialogOnly)
		require.NotNil(t, first.InputRequired)
		h.overseer.set(current)

		result, err := h.svc.CallTool(t.Context(), ToolCall{
			Tool: "change_character", Arguments: json.RawMessage(arguments), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
		})

		require.NoError(t, err)
		require.NotNil(t, result.Complete)
		requireStale(t, *result.Complete)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcomeOf(t, result.Complete.Result).GetConfirmation())
		assert.ElementsMatch(t, changed, itemsOf(result.Complete.Error.GetIssues()))
		assert.Empty(t, h.overseer.recordedCharacterCalls())
	})
}

// TestRosterHistoryKeepsTheRostersSeenLast covers the bound of T122: the
// history keeps the rosterHistoryLimit rosters seen most recently.
func TestRosterHistoryKeepsTheRostersSeenLast(t *testing.T) {
	roster := func(intelligence int) Snapshot {
		snapshot := rosterSnapshot()
		snapshot.Coordination.Roster[0].Intelligence = intelligence
		return snapshot
	}
	known := func(h *rosterHistory, snapshot Snapshot) bool {
		_, ok := h.at(snapshot.RosterDigest())
		return ok
	}
	var h rosterHistory
	for intelligence := range rosterHistoryLimit + 1 {
		h.record(roster(intelligence))
	}
	assert.False(t, known(&h, roster(0)), "the roster seen first is forgotten")
	for intelligence := 1; intelligence <= rosterHistoryLimit; intelligence++ {
		assert.True(t, known(&h, roster(intelligence)), "roster %d is kept", intelligence)
	}

	h.record(roster(1)) // seen again, so kept the longest
	h.record(roster(100))
	assert.True(t, known(&h, roster(1)))
	assert.False(t, known(&h, roster(2)), "the least recently seen roster makes room")
}

func TestChangeCharacterDeleteAlwaysAsks(t *testing.T) {
	t.Run("confirmed between broadcasts", func(t *testing.T) {
		snapshot := rosterSnapshot()
		h := characterHarness(t, snapshot)

		message, complete := h.confirmCall(t, "change_character", argsOf(t, deleteCharacter(snapshot.RosterDigest(), "c-irma")), DecisionConfirm)

		assert.Contains(t, message, "Удалить персонажа «Ирма»")
		assert.Contains(t, message, "интеллект 6")
		require.False(t, complete.IsError(), "%v", complete.Error)
		outcome := outcomeOf(t, complete.Result)
		assert.True(t, outcome.GetApplied())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())
		assert.Equal(t, "c-irma", characterResultOf(t, complete).GetCharacterId())
		assert.Equal(t, []characterCall{{method: "DeleteCharacter", id: "c-irma", coordinationRevision: 40}},
			h.overseer.recordedCharacterCalls())
		for _, entry := range h.overseer.Snapshot().Coordination.Roster {
			assert.NotEqual(t, domain.CharacterID("c-irma"), entry.ID)
		}
	})

	t.Run("declined", func(t *testing.T) {
		snapshot := rosterSnapshot()
		h := characterHarness(t, snapshot)

		_, complete := h.confirmCall(t, "change_character", argsOf(t, deleteCharacter(snapshot.RosterDigest(), "c-irma")), DecisionDecline)

		require.False(t, complete.IsError())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcomeOf(t, complete.Result).GetConfirmation())
		assert.Empty(t, h.overseer.recordedCharacterCalls())
	})

	t.Run("an assigned character between broadcasts", func(t *testing.T) {
		snapshot := rosterBroadcastSnapshot()
		snapshot.Coordination.Broadcast = nil
		h := characterHarness(t, snapshot)

		result := h.call(t, "change_character", argsOf(t, deleteCharacter(snapshot.RosterDigest(), "c-nora")), dialogOnly)

		require.NotNil(t, result.InputRequired, "every deletion asks (rule D)")
		assert.Contains(t, result.InputRequired.Message, "Удалить персонажа «Нора»")
		assert.Contains(t, result.InputRequired.Message, "Персонаж назначен игроку «Ноутбук Лены»")
		assert.Empty(t, h.overseer.recordedCharacterCalls())
	})
}

// TestChangeCharacterDuringABroadcastIsRefusedWithoutAsking covers parity
// (constitution 8.5.0, Local Agent Access): App refuses every roster change
// while a broadcast runs, and the Overseer disables its character editor
// then, so no change asks the GM for a confirmation that could never apply.
// TestChangeCharacterWithdrawnByARosterChangeReturnsTheCurrentRoster covers
// T130 (US4/AC4): a waiting deletion withdrawn through OnState, because the
// roster changed meanwhile, answers with the roster as it is now.
func TestChangeCharacterWithdrawnByARosterChangeReturnsTheCurrentRoster(t *testing.T) {
	snapshot := rosterSnapshot()
	h := characterHarness(t, snapshot)
	arguments := argsOf(t, deleteCharacter(snapshot.RosterDigest(), "c-irma"))
	asked := h.call(t, "change_character", arguments, dialogOnly)
	require.NotNil(t, asked.InputRequired, "a deletion asks (rule D)")

	current := rosterSnapshot()
	current.Coordination.Revision++
	current.Coordination.Roster[0].Name = "Спок Второй"
	h.overseer.set(current)
	h.svc.OnState(current)

	answered, err := h.svc.CallTool(t.Context(), ToolCall{
		Tool: "change_character", Arguments: json.RawMessage(arguments), Capabilities: dialogOnly,
		Continuation: &Continuation{ConfirmationID: asked.InputRequired.ConfirmationID, Decision: DecisionConfirm},
	})
	require.NoError(t, err)
	require.NotNil(t, answered.Complete)
	assert.False(t, answered.Complete.IsError(), "a withdrawal is the GM's outcome, not an error")
	outcome := outcomeOf(t, answered.Complete.Result)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
	assert.False(t, outcome.GetApplied())
	assert.Empty(t, h.overseer.recordedCharacterCalls(), "nothing reaches App")
	assert.Empty(t, cmp.Diff(characterStates(current.Coordination.Roster), characterResultOf(t, *answered.Complete).GetRoster(),
		protocmp.Transform()), "the withdrawal carries the roster as it is now")
	result := characterResultOf(t, *answered.Complete)
	reason := result.GetOutcome().GetError()
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, reason.GetCode(), "the withdrawal says why")
	require.Len(t, reason.GetIssues(), 1, "the withdrawal names the changed character")
	assert.Equal(t, "c-spock", reason.GetIssues()[0].GetEntityId())
	assert.Equal(t, current.RosterDigest(), result.GetRevisions().GetRosterDigest())
}

// TestChangeCharacterStaysOnTheDecidedPlayerConfig covers FR-036: a
// character change applies only to the player configuration it was decided
// on. Two configurations can hold the same roster, so another one opened
// while a deletion waits withdraws it when its state arrives, and a
// confirmation that comes first is refused as stale. Nothing reaches App.
func TestChangeCharacterStaysOnTheDecidedPlayerConfig(t *testing.T) {
	const otherPath = "/Campaigns/g2/characters/players.json"
	// another is rosterSnapshot after the GM opened another player
	// configuration with the same characters.
	another := func(t *testing.T) Snapshot {
		t.Helper()
		snapshot := rosterSnapshot()
		snapshot.Coordination.Revision++
		snapshot.Coordination.PlayerConfig = &domain.PlayerConfigMetadata{Status: "loaded", Name: "players", FilePath: otherPath, Version: 1}
		require.Equal(t, rosterSnapshot().RosterDigest(), snapshot.RosterDigest(), "both configurations hold the same roster")
		return snapshot
	}
	confirm := func(t *testing.T, h *serviceHarness, arguments, confirmationID string) Complete {
		t.Helper()
		answered, err := h.svc.CallTool(t.Context(), ToolCall{
			Tool: "change_character", Arguments: json.RawMessage(arguments), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: confirmationID, Decision: DecisionConfirm},
		})
		require.NoError(t, err)
		require.NotNil(t, answered.Complete)
		return *answered.Complete
	}

	t.Run("withdrawn when the other configuration's state arrives", func(t *testing.T) {
		snapshot := rosterSnapshot()
		h := characterHarness(t, snapshot)
		arguments := argsOf(t, deleteCharacter(snapshot.RosterDigest(), "c-irma"))
		asked := h.call(t, "change_character", arguments, dialogOnly)
		require.NotNil(t, asked.InputRequired, "a deletion asks (rule D)")

		current := another(t)
		h.overseer.set(current)
		h.svc.OnState(current)

		complete := confirm(t, h, arguments, asked.InputRequired.ConfirmationID)
		require.False(t, complete.IsError(), "a withdrawal is the GM's outcome, not an error: %v", complete.Error)
		outcome := outcomeOf(t, complete.Result)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
		assert.False(t, outcome.GetApplied())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, outcome.GetError().GetCode())
		assert.Contains(t, outcome.GetError().GetMessage(), otherPath, "the withdrawal names the configuration open now")
		assert.Empty(t, h.overseer.recordedCharacterCalls(), "nothing reaches App")
	})

	t.Run("refused when the confirmation comes before that state", func(t *testing.T) {
		snapshot := rosterSnapshot()
		h := characterHarness(t, snapshot)
		arguments := argsOf(t, deleteCharacter(snapshot.RosterDigest(), "c-irma"))
		asked := h.call(t, "change_character", arguments, dialogOnly)
		require.NotNil(t, asked.InputRequired)

		h.overseer.set(another(t))

		complete := confirm(t, h, arguments, asked.InputRequired.ConfirmationID)
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
		assert.Contains(t, complete.Error.GetMessage(), otherPath)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcomeOf(t, complete.Result).GetConfirmation())
		assert.Empty(t, h.overseer.recordedCharacterCalls(), "nothing reaches App")
	})
}

func TestChangeCharacterDuringABroadcastIsRefusedWithoutAsking(t *testing.T) {
	broadcast := rosterBroadcastSnapshot()
	tests := map[string]func(digest string) *agentv1.ChangeCharacterRequest{
		"a rename of a character assigned to a connected player": func(digest string) *agentv1.ChangeCharacterRequest {
			return updateCharacter(digest, "c-nora", "Нора Ли", 8, true)
		},
		"Intelligence of that character": func(digest string) *agentv1.ChangeCharacterRequest {
			return updateCharacter(digest, "c-nora", "Нора", 9, true)
		},
		"a rename of an unassigned character": func(digest string) *agentv1.ChangeCharacterRequest {
			return updateCharacter(digest, "c-spock", "Спок Второй", 7, false)
		},
		"an added character": func(digest string) *agentv1.ChangeCharacterRequest {
			return addCharacter(digest, "Сэм", 5, false)
		},
		"a deletion": func(digest string) *agentv1.ChangeCharacterRequest {
			return deleteCharacter(digest, "c-nora")
		},
	}
	for name, request := range tests {
		t.Run(name, func(t *testing.T) {
			h := characterHarness(t, broadcast)
			acceptCharacters(h)

			result := h.call(t, "change_character", argsOf(t, request(broadcast.RosterDigest())), dialogOnly)

			require.Nil(t, result.InputRequired, "nothing asks the GM")
			require.NotNil(t, result.Complete)
			require.True(t, result.Complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING, result.Complete.Error.GetCode())
			assert.Contains(t, result.Complete.Error.GetMessage(), "трансляц")
			assert.Empty(t, h.overseer.recordedCharacterCalls(), "nothing reaches App")
		})
	}

	t.Run("a rename with no broadcast running applies at once", func(t *testing.T) {
		between := rosterBroadcastSnapshot()
		between.Coordination.Broadcast = nil
		h := characterHarness(t, between)
		acceptCharacters(h)

		complete := h.complete(t, "change_character", argsOf(t, updateCharacter(between.RosterDigest(), "c-nora", "Нора Ли", 8, true)))

		require.False(t, complete.IsError(), "%v", complete.Error)
		outcome := outcomeOf(t, complete.Result)
		assert.True(t, outcome.GetApplied())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, outcome.GetConfirmation())
		assert.Len(t, h.overseer.recordedCharacterCalls(), 1)
	})
}

// TestChangeCharacterReportsTheAppRefusalWhenABroadcastStartsMeanwhile covers
// a deletion the GM confirms after a broadcast started: App refuses it, and
// the outcome says so with nothing applied.
func TestChangeCharacterReportsTheAppRefusalWhenABroadcastStartsMeanwhile(t *testing.T) {
	between := rosterBroadcastSnapshot()
	between.Coordination.Broadcast = nil
	h := characterHarness(t, between)
	h.overseer.characterAnswer = func(characterCall) (CharacterChange, error) {
		return CharacterChange{Error: "player roster cannot change during a broadcast"}, nil
	}
	asked := h.call(t, "change_character", argsOf(t, deleteCharacter(between.RosterDigest(), "c-irma")), dialogOnly)
	require.NotNil(t, asked.InputRequired)
	h.overseer.set(rosterBroadcastSnapshot())

	arguments := argsOf(t, deleteCharacter(between.RosterDigest(), "c-irma"))
	answered, err := h.svc.CallTool(t.Context(), ToolCall{
		Tool: "change_character", Arguments: json.RawMessage(arguments), Capabilities: dialogOnly,
		Continuation: &Continuation{ConfirmationID: asked.InputRequired.ConfirmationID, Decision: DecisionConfirm},
	})
	require.NoError(t, err)
	require.NotNil(t, answered.Complete)
	complete := *answered.Complete

	require.True(t, complete.IsError())
	outcome := outcomeOf(t, complete.Result)
	assert.False(t, outcome.GetApplied())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING, complete.Error.GetCode())
	assert.Contains(t, complete.Error.GetMessage(), "player roster cannot change during a broadcast")
}

func TestChangeCharacterRetriesCoordinationOnlyStaleness(t *testing.T) {
	snapshot := rosterSnapshot()
	request := updateCharacter(snapshot.RosterDigest(), "c-spock", "Спок", 8, true)

	t.Run("a player navigates meanwhile", func(t *testing.T) {
		h := characterHarness(t, snapshot)
		attempts := 0
		h.overseer.characterAnswer = func(call characterCall) (CharacterChange, error) {
			attempts++
			if attempts < 3 {
				h.overseer.set(navigate(h.overseer.Snapshot()))
				return CharacterChange{}, ErrCoordinationStale
			}
			return CharacterChange{OK: true, Roster: h.overseer.Snapshot().Coordination.Roster}, nil
		}

		complete := h.complete(t, "change_character", argsOf(t, request))

		require.False(t, complete.IsError(), "%v", complete.Error)
		calls := h.overseer.recordedCharacterCalls()
		require.Len(t, calls, 3)
		assert.Equal(t, []uint64{40, 41, 42}, []uint64{
			calls[0].coordinationRevision, calls[1].coordinationRevision, calls[2].coordinationRevision,
		}, "each retry passes the current coordination revision")
	})

	t.Run("the coordination stays stale", func(t *testing.T) {
		h := characterHarness(t, snapshot)
		h.overseer.characterAnswer = func(characterCall) (CharacterChange, error) {
			return CharacterChange{}, ErrCoordinationStale
		}

		complete := h.complete(t, "change_character", argsOf(t, request))

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
		assert.Len(t, h.overseer.recordedCharacterCalls(), maxCoordinationRetries+1)
	})

	t.Run("the roster changes meanwhile", func(t *testing.T) {
		h := characterHarness(t, snapshot)
		h.overseer.characterAnswer = func(characterCall) (CharacterChange, error) {
			edited := navigate(h.overseer.Snapshot())
			edited.Coordination.Roster[0].Name = "Спок-Прайм"
			h.overseer.set(edited)
			return CharacterChange{}, ErrCoordinationStale
		}

		complete := h.complete(t, "change_character", argsOf(t, request))

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
		assert.Len(t, h.overseer.recordedCharacterCalls(), 1, "a broken roster guard stops the retries")
	})
}

func TestChangeCharacterRefusals(t *testing.T) {
	snapshot := rosterSnapshot()
	digest := snapshot.RosterDigest()
	noConfig := rosterSnapshot()
	noConfig.Coordination.PlayerConfig = nil
	tests := map[string]struct {
		snapshot  Snapshot
		arguments string
		code      agentv1.AgentErrorCode
		message   string
	}{
		"no session": {
			snapshot: Snapshot{}, arguments: argsOf(t, addCharacter(digest, "Сэм", 5, false)),
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION,
		},
		"no player configuration": {
			snapshot: noConfig, arguments: argsOf(t, addCharacter(noConfig.RosterDigest(), "Сэм", 5, false)),
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_PLAYER_CONFIG, message: "open_player_config",
		},
		"no change": {
			snapshot: snapshot, arguments: `{"basedOnRosterDigest":"` + digest + `"}`,
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
		},
		"no character ID": {
			snapshot: snapshot, arguments: argsOf(t, deleteCharacter(digest, " ")),
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, message: "characterId",
		},
		"an unknown character": {
			snapshot: snapshot, arguments: argsOf(t, updateCharacter(digest, "c-ghost", "Призрак", 5, false)),
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, message: "list_characters",
		},
		"an unknown character to delete": {
			snapshot: snapshot, arguments: argsOf(t, deleteCharacter(digest, "c-ghost")),
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := characterHarness(t, tt.snapshot)

			result := h.call(t, "change_character", tt.arguments, dialogOnly)

			require.NotNil(t, result.Complete, "a refused change never asks")
			require.True(t, result.Complete.IsError())
			assert.Equal(t, tt.code, result.Complete.Error.GetCode())
			assert.Contains(t, result.Complete.Error.GetMessage(), tt.message)
			assert.Empty(t, h.overseer.recordedCharacterCalls())
		})
	}

	t.Run("an App refusal", func(t *testing.T) {
		h := characterHarness(t, snapshot)
		h.overseer.characterAnswer = func(characterCall) (CharacterChange, error) {
			return CharacterChange{Error: "could not save player config: disk full", Roster: snapshot.Coordination.Roster}, nil
		}

		complete := h.complete(t, "change_character", argsOf(t, addCharacter(digest, "Сэм", 5, false)))

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
		assert.Contains(t, complete.Error.GetMessage(), "Не удалось изменить список игроков")
		assert.Contains(t, complete.Error.GetMessage(), "could not save player config: disk full")
		assert.False(t, outcomeOf(t, complete.Result).GetApplied())
	})
}
