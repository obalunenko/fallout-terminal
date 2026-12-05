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
		"navigation-enter":                    {activity("player.action.outcome", "navigation-enter"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_NAVIGATED},
		"navigation-back":                     {activity("player.action.outcome", "navigation-back"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_NAVIGATED},
		"navigation-entry":                    {activity("player.action.outcome", "navigation-entry"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_ENTRY_OPENED},
		"navigation-command is a command.*":   {activity("player.action.outcome", "navigation-command"), none},
		"hack-guess is a hack.*":              {activity("player.action.outcome", "hack-guess"), none},
		"the request is not the action":       {activity("player.action.request", "navigation-enter"), none},
		"a fault-blocked entry":               {decided("player.action.outcome", "navigation-entry", "fault-blocked"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED},
		"a fault-blocked command":             {decided("player.action.outcome", "navigation-command", "fault-blocked"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED},
		"a fault-blocked guess is a hack.*":   {decided("player.action.outcome", "hack-guess", "fault-blocked"), none},
		"a fault-blocked pattern is a hack.*": {decided("player.action.outcome", "hack-pattern", "fault-blocked"), none},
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
		"select-character":                    {activity("player.action.outcome", "select-character"), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_OTHER},
		"hack.interrupted":                    {activity("hack.interrupted", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_OTHER},
		"hack.reset":                          {activity("hack.reset", ""), agentv1.PlayerActionKind_PLAYER_ACTION_KIND_OTHER},
		"presentation-menu is telemetry":      {activity("player.action.outcome", "presentation-menu"), none},
		"presentation-hacking is telemetry":   {activity("player.action.outcome", "presentation-hacking"), none},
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
		h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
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
		h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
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
		h.svc.OnActivity(activity("player.action.outcome", "navigation-back"))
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
		h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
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
		h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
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

// T204 (FR-030a, research R9): an entry records what happened to the
// player's action, from the outcome the coordinator commits, never the
// «received» of its request. A fault's capability block is the facility's
// refusal, recorded once even though the coordinator also writes the
// command's «invalid» outcome.
func TestPlayerActionsRecordTheOutcomeOfTheAction(t *testing.T) {
	// batch is what one coordinator commit emits for a player action, in
	// order: its request and outcome, then any command outcome.
	batch := func(mode, outcome string, command bool) []ActivityEvent {
		request := activity("player.action.request", mode)
		request.RequestID, request.Outcome, request.NodeID = "r-9", "received", "n-target"
		result := request
		result.Name, result.Outcome = "player.action.outcome", outcome
		events := []ActivityEvent{request, result}
		if command {
			events = append(events, ActivityEvent{
				Name: "command.request_outcome", Outcome: "invalid", RequestID: "r-9", BroadcastID: "b-1",
				SessionID: "ls-1", TerminalID: "t_demo1", NodeID: "n-target",
			})
		}
		return events
	}
	tests := map[string]struct {
		events      []ActivityEvent
		kind        agentv1.PlayerActionKind
		outcome     string
		wantReason  string
		wantEntries int
	}{
		"an opened entry": {
			events: batch("navigation-entry", "accepted", false),
			kind:   agentv1.PlayerActionKind_PLAYER_ACTION_KIND_ENTRY_OPENED, outcome: "accepted", wantEntries: 1,
		},
		"a navigation the controller lost": {
			events: batch("navigation-enter", "not-controller", false),
			kind:   agentv1.PlayerActionKind_PLAYER_ACTION_KIND_NAVIGATED, outcome: "not-controller", wantEntries: 1,
		},
		"an entry a fault blocks": {
			events: batch("navigation-entry", "fault-blocked", false),
			kind:   agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED, outcome: "fault-blocked",
			wantReason: "fault-blocked", wantEntries: 1,
		},
		"a command a fault blocks": {
			events: batch("navigation-command", "fault-blocked", true),
			kind:   agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED, outcome: "fault-blocked",
			wantReason: "fault-blocked", wantEntries: 1,
		},
		"an invalid command is still a command request": {
			events: batch("navigation-command", "invalid-action", true),
			kind:   agentv1.PlayerActionKind_PLAYER_ACTION_KIND_COMMAND_REQUESTED, outcome: "invalid", wantEntries: 1,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newGameHarness(t)
			for _, event := range tt.events {
				h.svc.OnActivity(event)
			}

			actions := listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions()
			require.Len(t, actions, tt.wantEntries)
			assert.Equal(t, tt.kind, actions[0].GetKind())
			assert.Equal(t, tt.outcome, actions[0].GetOutcome())
			assert.Equal(t, tt.wantReason, actions[0].GetReason())
			assert.Equal(t, "r-9", actions[0].GetRequestId())
		})
	}
}

// Independent check of Phase 21 (FR-030a): a «НАЗАД» return observed from a
// published state between a fault-blocked command and the coordinator's
// «invalid» outcome of it leaves that outcome out all the same.
func TestPlayerActionsDropABlockedCommandsOutcomeAfterAReturn(t *testing.T) {
	h := newGameHarness(t)
	request := activity("player.action.request", "navigation-command")
	request.RequestID, request.Outcome = "r-9", "received"
	blocked := request
	blocked.Name, blocked.Outcome = "player.action.outcome", "fault-blocked"
	h.svc.OnActivity(request)
	h.svc.OnActivity(blocked)
	h.publish(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
		state.PendingTerminalNavigation = &domain.MasterPendingTerminalNavigation{
			RequestID: "nav-return", BroadcastID: "b-1", Direction: domain.TerminalNavigationReturn,
			SourceTerminalID: "t_demo1", TargetTerminalID: "t_demo2", RouteDepth: 1,
		}
	}))
	h.svc.OnActivity(ActivityEvent{
		Name: "command.request_outcome", Outcome: "invalid", RequestID: "r-9", BroadcastID: "b-1",
		SessionID: "ls-1", TerminalID: "t_demo1",
	})

	var got []agentv1.PlayerActionKind
	for _, action := range listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions() {
		got = append(got, action.GetKind())
	}

	assert.Equal(t, []agentv1.PlayerActionKind{
		agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED,
		agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_REQUESTED,
	}, got)
}

// Third code review (FR-030a): only a blocked command gets the
// coordinator's «invalid» outcome, and a new broadcast forgets it, so a
// later outcome with the same request ID is never dropped.
func TestPlayerActionsKeepALaterOutcomeOfABlockedRequestID(t *testing.T) {
	outcome := func(broadcast domain.BroadcastID) ActivityEvent {
		return ActivityEvent{
			Name: "command.request_outcome", Outcome: "invalid", RequestID: "r-9", BroadcastID: broadcast,
			SessionID: "ls-1", TerminalID: "t_demo1",
		}
	}
	tests := map[string]struct {
		mode      string
		broadcast domain.BroadcastID
		want      int
	}{
		"after a blocked entry, which gets no outcome": {mode: "navigation-entry", broadcast: "b-1", want: 2},
		"in a new broadcast":                           {mode: "navigation-command", broadcast: "b-2", want: 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newGameHarness(t)
			blocked := activity("player.action.outcome", tt.mode)
			blocked.RequestID, blocked.Outcome = "r-9", "fault-blocked"
			h.svc.OnActivity(blocked)
			h.publish(withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
				state.Broadcast.ID = tt.broadcast
			}))
			h.svc.OnActivity(outcome(tt.broadcast))

			actions := listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions()

			assert.Len(t, actions, tt.want, "the later outcome is an entry: %v", actions)
		})
	}
}

// T215 (FR-030a): a hack guess a fault blocks is one entry, its hack.guess
// event's, although the coordinator also writes the player action's
// fault-blocked outcome.
func TestPlayerActionsRecordAFaultBlockedGuessOnce(t *testing.T) {
	h := newGameHarness(t)
	request := activity("player.action.request", "hack-guess")
	request.RequestID, request.Outcome = "r-9", "received"
	guess := activity("hack.guess", "")
	guess.Outcome = "rejected"
	result := request
	result.Name, result.Outcome = "player.action.outcome", "fault-blocked"
	for _, event := range []ActivityEvent{guess, request, result} {
		h.svc.OnActivity(event)
	}

	actions := listActions(t, h, &agentv1.ListPlayerActionsRequest{}).GetActions()

	require.Len(t, actions, 1)
	assert.Equal(t, agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_GUESS, actions[0].GetKind())
	assert.Equal(t, "rejected", actions[0].GetOutcome())
}

func TestPlayerActionsHoldIDsAndResolveNamesAtReadTime(t *testing.T) {
	h := newGameHarness(t)
	h.clock.Advance(90 * time.Second)
	event := activity("player.action.outcome", "navigation-entry")
	event.NodeID = "n_entry_vault_shutdown"
	event.RequestID = "r-7"
	event.Outcome = "accepted"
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
		Outcome:          "accepted",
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
	h.svc.OnActivity(activity("player.action.outcome", "navigation-entry"))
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
