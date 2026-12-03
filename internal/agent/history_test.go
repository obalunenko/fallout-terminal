package agent

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// gameSnapshot is the demo session during broadcast b-1 on «t_demo1»: Нора
// (ls-1) controls the terminal and Ирма (ls-2) observes it.
func gameSnapshot(t *testing.T) Snapshot {
	t.Helper()
	snapshot := broadcastSnapshot(t, "t_demo1")
	controller := domain.LogicalSessionID("ls-1")
	coordination := snapshot.Coordination
	coordination.Revision = 40
	coordination.PlayerConfig = &domain.PlayerConfigMetadata{Status: "loaded", Name: "Демо", Version: 1}
	coordination.Broadcast.ID = "b-1"
	coordination.Broadcast.ControllerSessionID = &controller
	claimedBy := func(id domain.LogicalSessionID) *domain.LogicalSessionID { return &id }
	coordination.Roster = []domain.MasterRosterEntry{
		{ID: "c-1", Name: "Нора", Intelligence: 8, ClaimedBySessionID: claimedBy("ls-1")},
		{ID: "c-2", Name: "Ирма", Intelligence: 6, ClaimedBySessionID: claimedBy("ls-2")},
	}
	coordination.Sessions = []domain.MasterSessionEntry{
		{
			ID: "ls-1", FallbackName: "Игрок 1", Connected: true, Role: domain.PlayerRoleActive,
			Character: &domain.PlayerCharacter{ID: "c-1", Name: "Нора"},
		},
		{
			ID: "ls-2", FallbackName: "Игрок 2", Connected: true, Role: domain.PlayerRoleObserver,
			Character: &domain.PlayerCharacter{ID: "c-2", Name: "Ирма"},
		},
	}
	return snapshot
}

// withCoordination returns snapshot with a detached coordination state that
// edit changed and whose revision advanced by one. Snapshots are immutable,
// so tests derive new states this way.
func withCoordination(snapshot Snapshot, edit func(*domain.MasterCoordinationState)) Snapshot {
	coordination := domain.CloneMasterCoordinationState(snapshot.Coordination)
	coordination.Revision++
	edit(coordination)
	snapshot.Coordination = coordination
	return snapshot
}

// withSession returns snapshot with a detached session that edit changed.
func withSession(snapshot Snapshot, edit func(*domain.Session)) Snapshot {
	session := domain.CloneSession(*snapshot.Session)
	edit(&session)
	snapshot.Session = &session
	return snapshot
}

// newGameHarness serves the US3 tools over gameSnapshot, which the service
// has already seen published.
func newGameHarness(t *testing.T) *serviceHarness {
	t.Helper()
	h := newServiceHarness(t)
	h.register(t, "get_situation", GetSituation(h.overseer))
	h.register(t, "list_player_actions", ListPlayerActions)
	h.register(t, "wait_for_game_event", WaitForGameEvent(h.overseer))
	h.publish(gameSnapshot(t))
	return h
}

// publish makes snapshot the current state and delivers it as the root
// observer does.
func (h *serviceHarness) publish(snapshot Snapshot) {
	h.overseer.set(snapshot)
	h.svc.OnState(snapshot)
}

// activity is one audit event of the controller, Нора (c-1), on «t_demo1»
// in broadcast b-1.
func activity(name, mode string) ActivityEvent {
	return ActivityEvent{
		Name: name, Mode: mode, Outcome: "accepted", BroadcastID: "b-1", SessionID: "ls-1", CharacterID: "c-1",
		TerminalID: "t_demo1",
	}
}

func listActions(t *testing.T, h *serviceHarness, request *agentv1.ListPlayerActionsRequest) *agentv1.PlayerActionPage {
	t.Helper()
	complete := h.complete(t, "list_player_actions", argsOf(t, request))
	require.False(t, complete.IsError(), "%v", complete.Error)
	page, ok := complete.Result.(*agentv1.PlayerActionPage)
	require.True(t, ok)
	return page
}

// heldActions is how many player actions the history holds in memory.
func (h *actionHistory) heldActions() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.entries.len()
}

func sequencesOf(actions []*agentv1.PlayerAction) []uint64 {
	sequences := []uint64{}
	for _, action := range actions {
		sequences = append(sequences, action.GetSequence())
	}
	return sequences
}

func TestPlayerActionHistoryMapsTheAuditTrail(t *testing.T) {
	const none = agentv1.PlayerActionKind_PLAYER_ACTION_KIND_UNSPECIFIED
	decided := func(name, mode, outcome string) ActivityEvent {
		event := activity(name, mode)
		event.Outcome = outcome
		return event
	}
	cases := map[string]struct {
		event ActivityEvent
		want  agentv1.PlayerActionKind
	}{
		"player.connected":                    {activity("player.connected", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_CONNECTED},
		"player.disconnected":                 {activity("player.disconnected", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_DISCONNECTED},
		"player.role_changed":                 {activity("player.role_changed", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_ROLE_CHANGED},
		"navigation-enter":                    {activity("player.action.request", "navigation-enter"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_NAVIGATED},
		"navigation-back":                     {activity("player.action.request", "navigation-back"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_NAVIGATED},
		"navigation-entry":                    {activity("player.action.request", "navigation-entry"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_ENTRY_OPENED},
		"navigation-command is a command.*":   {activity("player.action.request", "navigation-command"), none},
		"hack-guess is a hack.*":              {activity("player.action.request", "hack-guess"), none},
		"player.action.outcome":               {activity("player.action.outcome", "navigation-enter"), none},
		"command.request_received":            {activity("command.request_received", "state-change"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_COMMAND_REQUESTED},
		"command.request_outcome":             {activity("command.request_outcome", "ordinary"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_COMMAND_REQUESTED},
		"command.decision":                    {activity("command.decision", "state-change"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_COMMAND_DECIDED},
		"transition command.request_received": {activity("command.request_received", "terminal-transition"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_REQUESTED},
		"transition command.request_outcome":  {activity("command.request_outcome", "terminal-transition"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_REQUESTED},
		"transition command.decision":         {activity("command.decision", "terminal-transition"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_DECIDED},
		"hack.started":                        {activity("hack.started", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_STARTED},
		"hack.guess":                          {activity("hack.guess", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_GUESS},
		"hack.pattern":                        {activity("hack.pattern", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_GUESS},
		"hack.succeeded":                      {activity("hack.succeeded", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_SOLVED},
		"hack.failed":                         {activity("hack.failed", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_LOCKED_OUT},
		"facility.request_received":           {activity("facility.request_received", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REQUEST},
		"facility.failure":                    {decided("facility.failure", "", "fault-blocked"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED},
		"facility.decision declined":          {decided("facility.decision", "", "declined"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED},
		"facility.decision succeeded":         {decided("facility.decision", "", "succeeded"), none},
		"facility.transition":                 {activity("facility.transition", ""), none},
		"select-character":                    {activity("player.action.request", "select-character"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_OTHER},
		"hack.interrupted":                    {activity("hack.interrupted", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_OTHER},
		"hack.reset":                          {activity("hack.reset", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_OTHER},
		"presentation-menu is telemetry":      {activity("player.action.request", "presentation-menu"), none},
		"presentation-hacking is telemetry":   {activity("player.action.request", "presentation-hacking"), none},
		"facility.overseer_transition":        {activity("facility.overseer_transition", ""), none},
		"facility.force":                      {activity("facility.force", ""), none},
		"facility.fault":                      {activity("facility.fault", ""), none},
		"facility.reset":                      {activity("facility.reset", ""), none},
		"an event outside any broadcast":      {ActivityEvent{Name: "player.connected", SessionID: "ls-1"}, none},
		"an unknown event":                    {activity("broadcast.start", ""), none},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newGameHarness(t)
			h.svc.OnActivity(tc.event)

			page := listActions(t, h, &agentv1.ListPlayerActionsRequest{})

			if tc.want == none {
				assert.Empty(t, page.GetActions(), "the event is not a player action")
				return
			}
			require.Len(t, page.GetActions(), 1)
			assert.Equal(t, tc.want, page.GetActions()[0].GetKind())
		})
	}
}

func TestPlayerActionHistorySequencesStartAtOneForEachBroadcast(t *testing.T) {
	h := newGameHarness(t)
	for range 3 {
		h.svc.OnActivity(activity("player.action.request", "navigation-enter"))
	}
	page := listActions(t, h, &agentv1.ListPlayerActionsRequest{})
	assert.Equal(t, "b-1", page.GetBroadcastId())
	assert.Equal(t, []uint64{1, 2, 3}, sequencesOf(page.GetActions()))

	ended := withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) { state.Broadcast = nil })
	h.publish(ended)
	next := withCoordination(ended, func(state *domain.MasterCoordinationState) {
		state.Broadcast = &domain.MasterBroadcastState{ID: "b-2"}
	})
	h.publish(next)
	second := activity("player.connected", "")
	second.BroadcastID = "b-2"
	h.svc.OnActivity(second)
	h.svc.OnActivity(second)

	page = listActions(t, h, &agentv1.ListPlayerActionsRequest{})
	assert.Equal(t, "b-2", page.GetBroadcastId())
	assert.Equal(t, []uint64{1, 2}, sequencesOf(page.GetActions()), "a new broadcast numbers from 1")
}

func TestListPlayerActionsPagesAndReadsAfterASequence(t *testing.T) {
	h := newGameHarness(t)
	for range 7 {
		h.svc.OnActivity(activity("player.action.request", "navigation-enter"))
	}

	first := listActions(t, h, &agentv1.ListPlayerActionsRequest{PageSize: 3})
	assert.Equal(t, []uint64{1, 2, 3}, sequencesOf(first.GetActions()))
	assert.True(t, first.GetMore())
	assert.Equal(t, uint64(3), first.GetNextAfterSequence())

	second := listActions(t, h, &agentv1.ListPlayerActionsRequest{
		AfterSequence: first.GetNextAfterSequence(), BroadcastId: new(first.GetBroadcastId()), PageSize: 3,
	})
	assert.Equal(t, []uint64{4, 5, 6}, sequencesOf(second.GetActions()))
	assert.True(t, second.GetMore())

	last := listActions(t, h, &agentv1.ListPlayerActionsRequest{
		AfterSequence: second.GetNextAfterSequence(), BroadcastId: new(second.GetBroadcastId()), PageSize: 3,
	})
	assert.Equal(t, []uint64{7}, sequencesOf(last.GetActions()))
	assert.False(t, last.GetMore())
	assert.Equal(t, uint64(7), last.GetNextAfterSequence())

	caughtUp := listActions(t, h, &agentv1.ListPlayerActionsRequest{AfterSequence: 7, BroadcastId: new("b-1")})
	assert.Empty(t, caughtUp.GetActions())
	assert.False(t, caughtUp.GetMore())
	assert.Equal(t, uint64(7), caughtUp.GetNextAfterSequence(), "an empty page keeps the cursor")
	assert.Zero(t, caughtUp.GetTruncatedBeforeSequence())

	for range 60 {
		h.svc.OnActivity(activity("player.action.request", "navigation-back"))
	}
	defaults := listActions(t, h, &agentv1.ListPlayerActionsRequest{})
	assert.Len(t, defaults.GetActions(), 50, "the default page holds 50 actions")
	assert.True(t, defaults.GetMore())

	tooLarge := h.complete(t, "list_player_actions", `{"pageSize":201}`)
	require.True(t, tooLarge.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED, tooLarge.Error.GetCode())
}

// T136, FR-030a: a page cursor read in a broadcast that has ended returns
// none of its actions, which cleared with it, and says that it ended. The
// returned cursor starts at the first entry of the running broadcast,
// because sequences restart at 1 in each broadcast.
func TestListPlayerActionsCursorOfAnotherBroadcastSaysItEnded(t *testing.T) {
	h := newGameHarness(t)
	for range 3 {
		h.svc.OnActivity(activity("player.action.request", "navigation-enter"))
	}
	endBroadcast(t, h, "b-2", 5)

	stale := listActions(t, h, &agentv1.ListPlayerActionsRequest{AfterSequence: 3, BroadcastId: new("b-1")})
	assert.Equal(t, "b-2", stale.GetBroadcastId())
	assert.Empty(t, stale.GetActions())
	assert.Contains(t, stale.GetMessage(), "закончилась")
	assert.Zero(t, stale.GetNextAfterSequence(), "the next page of b-2 starts at its first entry")
	first := listActions(t, h, &agentv1.ListPlayerActionsRequest{
		AfterSequence: stale.GetNextAfterSequence(), BroadcastId: new(stale.GetBroadcastId()),
	})
	assert.Equal(t, []uint64{1, 2, 3, 4, 5}, sequencesOf(first.GetActions()))

	current := listActions(t, h, &agentv1.ListPlayerActionsRequest{AfterSequence: 3, BroadcastId: new("b-2")})
	assert.Equal(t, []uint64{4, 5}, sequencesOf(current.GetActions()))

	endBroadcast(t, h, "b-3", 0)
	empty := listActions(t, h, &agentv1.ListPlayerActionsRequest{AfterSequence: 5, BroadcastId: new("b-2")})
	assert.Equal(t, "b-3", empty.GetBroadcastId())
	assert.Empty(t, empty.GetActions())
	assert.Zero(t, empty.GetNextAfterSequence(), "the next page of b-3 starts at its first entry")
}

func TestPlayerActionHistoryCapSetsTruncatedBefore(t *testing.T) {
	h := newGameHarness(t)
	const appended = historyLimit + 5
	for range appended {
		h.svc.OnActivity(activity("player.action.request", "navigation-enter"))
	}

	page := listActions(t, h, &agentv1.ListPlayerActionsRequest{PageSize: 2})

	assert.Equal(t, []uint64{6, 7}, sequencesOf(page.GetActions()), "the oldest entries drop")
	assert.Equal(t, uint64(6), page.GetTruncatedBeforeSequence())
	tail := listActions(t, h, &agentv1.ListPlayerActionsRequest{AfterSequence: appended - 1, BroadcastId: new("b-1")})
	assert.Equal(t, []uint64{appended}, sequencesOf(tail.GetActions()), "sequences keep counting past the cap")
}

func TestPlayerActionHistoryClearsOnBroadcastStartAndEnd(t *testing.T) {
	t.Run("the end of the broadcast", func(t *testing.T) {
		h := newGameHarness(t)
		h.svc.OnActivity(activity("player.connected", ""))

		h.publish(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) { state.Broadcast = nil }))

		page := listActions(t, h, &agentv1.ListPlayerActionsRequest{})
		assert.Empty(t, page.GetActions())
		assert.Empty(t, page.GetBroadcastId())
		late := activity("player.disconnected", "")
		h.svc.OnActivity(late)
		assert.Empty(t, listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions(),
			"a late event of the ended broadcast is not recorded")
	})
	t.Run("the start of the next broadcast before its state arrives", func(t *testing.T) {
		h := newGameHarness(t)
		h.svc.OnActivity(activity("player.connected", ""))
		next := activity("player.role_changed", "")
		next.BroadcastID = "b-2"
		next.Revision = 45

		h.svc.OnActivity(next)
		h.overseer.set(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
			state.Revision = 45
			state.Broadcast.ID = "b-2"
		}))

		page := listActions(t, h, &agentv1.ListPlayerActionsRequest{})
		assert.Equal(t, "b-2", page.GetBroadcastId())
		require.Len(t, page.GetActions(), 1)
		assert.Equal(t, uint64(1), page.GetActions()[0].GetSequence())
		assert.Equal(t, agentv1.PlayerActionKind_PLAYER_ACTION_KIND_ROLE_CHANGED, page.GetActions()[0].GetKind())
	})
	t.Run("an older state never ends a newer broadcast", func(t *testing.T) {
		h := newGameHarness(t)
		next := activity("player.connected", "")
		next.BroadcastID = "b-2"
		next.Revision = 45
		h.svc.OnActivity(next)

		h.svc.OnState(gameSnapshot(t))

		h.overseer.set(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
			state.Revision = 45
			state.Broadcast.ID = "b-2"
		}))
		page := listActions(t, h, &agentv1.ListPlayerActionsRequest{})
		assert.Equal(t, "b-2", page.GetBroadcastId())
		assert.Len(t, page.GetActions(), 1, "the delivery of revision 40 was built before b-2 started")
	})
}

func TestPlayerActionsHoldIDsAndResolveNamesAtReadTime(t *testing.T) {
	h := newGameHarness(t)
	h.clock.Advance(90 * time.Second)
	event := activity("player.action.request", "navigation-entry")
	event.NodeID = "n_entry_vault_shutdown"
	event.RequestID = "r-7"
	event.Outcome = "received"
	event.Reason = "none"
	h.svc.OnActivity(event)

	page := listActions(t, h, &agentv1.ListPlayerActionsRequest{})
	want := &agentv1.PlayerAction{
		Sequence:         1,
		OccurredAt:       "2026-11-30T21:33:30Z",
		Kind:             agentv1.PlayerActionKind_PLAYER_ACTION_KIND_ENTRY_OPENED,
		LogicalSessionId: "ls-1",
		CharacterId:      "c-1",
		CharacterName:    "Нора",
		TerminalId:       "t_demo1",
		TerminalName:     "Терминал смотрителя — Убежище 76",
		NodeId:           "n_entry_vault_shutdown",
		NodeName:         "СВОДКА ЭВАКУАЦИИ",
		RequestId:        "r-7",
		Outcome:          "received",
		Reason:           "none",
	}
	require.Len(t, page.GetActions(), 1)
	assert.Empty(t, cmp.Diff(want, page.GetActions()[0], protocmp.Transform()))

	renamed := withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
		state.Roster[0].Name = "Нора Ли"
		state.Sessions[0].Character.Name = "Нора Ли"
	})
	renamed = withSession(renamed, func(session *domain.Session) {
		session.Terminals[0].Name = "Пульт смотрителя"
	})
	h.publish(renamed)

	action := listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions()[0]
	assert.Equal(t, "Нора Ли", action.GetCharacterName(), "names come from the current state")
	assert.Equal(t, "Пульт смотрителя", action.GetTerminalName())
	assert.Equal(t, "2026-11-30T21:33:30Z", action.GetOccurredAt(), "the entry itself does not change")
}

// An entry keeps the character who acted: releasing, moving, or
// reassigning characters later changes only the name it reads with
// (FR-030a).
func TestPlayerActionsKeepTheCharacterWhoActed(t *testing.T) {
	h := newGameHarness(t)
	h.svc.OnActivity(activity("player.action.request", "navigation-entry"))
	connected := activity("player.connected", "")
	connected.SessionID, connected.CharacterID = "ls-3", ""
	h.svc.OnActivity(connected)

	// The GM moves Нора away from ls-1, which now holds Ирма, renames Нора,
	// and gives her to the new player ls-3.
	claimedBy := func(id domain.LogicalSessionID) *domain.LogicalSessionID { return &id }
	moved := withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
		state.Roster[0].Name, state.Roster[0].ClaimedBySessionID = "Нора Ли", claimedBy("ls-3")
		state.Roster[1].ClaimedBySessionID = claimedBy("ls-1")
		state.Sessions[0].Character = &domain.PlayerCharacter{ID: "c-2", Name: "Ирма"}
		state.Sessions[1].Character = nil
		state.Sessions = append(state.Sessions, domain.MasterSessionEntry{
			ID: "ls-3", FallbackName: "Игрок 3", Connected: true, Role: domain.PlayerRoleObserver,
			Character: &domain.PlayerCharacter{ID: "c-1", Name: "Нора Ли"},
		})
	})
	h.publish(moved)

	actions := listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions()
	require.Len(t, actions, 2)
	assert.Equal(t, "ls-1", actions[0].GetLogicalSessionId())
	assert.Equal(t, "c-1", actions[0].GetCharacterId(), "the entry keeps who acted")
	assert.Equal(t, "Нора Ли", actions[0].GetCharacterName(), "with the character's current name")
	assert.Empty(t, actions[1].GetCharacterId(), "a player without a character then stays without one")
	assert.Empty(t, actions[1].GetCharacterName())
}

func TestPlayerActionsOfAnUnknownNodeCarryNoName(t *testing.T) {
	h := newGameHarness(t)
	event := activity("command.request_received", "state-change")
	event.NodeID = "n_removed"
	h.svc.OnActivity(event)

	action := listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions()[0]

	assert.Equal(t, "n_removed", action.GetNodeId())
	assert.Empty(t, action.GetNodeName(), fmt.Sprintf("%v", action))
}
