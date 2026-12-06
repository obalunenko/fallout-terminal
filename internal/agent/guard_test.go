package agent

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// guardSnapshot is liveSnapshot with a pending command request, a terminal
// command state, and a broadcast running.
func guardSnapshot() Snapshot {
	snapshot := liveSnapshot()
	snapshot.Session.Terminals = []domain.Terminal{{
		ID:            "t-gate",
		CommandStates: map[string]domain.CommandExecutionState{"cmd-open": {CompletedName: "Открыто"}},
	}}
	snapshot.Coordination.PendingCommandExecution = &domain.MasterPendingCommandExecution{
		RequestID: "req-1", BroadcastID: "b-1", TerminalID: "t-gate", CommandID: "cmd-open",
	}
	return snapshot
}

// The mutations below each change one kind of state. A mutation clones what
// it changes, so it never touches the captured snapshot.

func navigate(s Snapshot) Snapshot {
	coordination := domain.CloneMasterCoordinationState(s.Coordination)
	coordination.Revision++
	s.Coordination = coordination
	return s
}

func hackMove(s Snapshot) Snapshot {
	// A guess changes only the coordination revision; the puzzle stays.
	return navigate(s)
}

func newPuzzle(s Snapshot) Snapshot {
	s = navigate(s)
	s.PuzzleID = "hack-2"
	return s
}

// solvePuzzle and lockOutPuzzle end the puzzle, which keeps its identity.
func solvePuzzle(s Snapshot) Snapshot {
	s = navigate(s)
	s.PuzzleStage = PuzzleSolved
	return s
}

func lockOutPuzzle(s Snapshot) Snapshot {
	s = navigate(s)
	s.PuzzleStage = PuzzleLockedOut
	return s
}

// openCopy opens another copy of the session: the same content, session
// revision, and facility revision, as a copy of one file has, but another
// document, whose authoring revision continues the previous one's.
func openCopy(s Snapshot) Snapshot {
	session := domain.CloneSession(*s.Session)
	s.Session = &session
	s.Document++
	s.AuthoringRevision++
	return s
}

func authoringEdit(s Snapshot) Snapshot {
	s.SessionRevision++
	s.AuthoringRevision++
	return s
}

func liveSessionSave(s Snapshot) Snapshot {
	// A command-state or device-state save advances only the session revision.
	s.SessionRevision++
	return s
}

func facilityChange(s Snapshot) Snapshot {
	session := *s.Session
	facility := *session.Facility
	facility.Revision++
	session.Facility = &facility
	s.Session = &session
	s.SessionRevision++
	return s
}

func resolveRequest(s Snapshot) Snapshot {
	s = navigate(s)
	s.Coordination.PendingCommandExecution = nil
	return s
}

// newRequest replaces the waiting request with another the players sent.
func newRequest(s Snapshot) Snapshot {
	s = navigate(s)
	pending := *s.Coordination.PendingCommandExecution
	pending.RequestID = "req-2"
	s.Coordination.PendingCommandExecution = &pending
	return s
}

// navigationRequested has the players ask to go to another terminal while
// no command request waits.
func navigationRequested(s Snapshot) Snapshot {
	s = resolveRequest(s)
	s.Coordination.PendingTerminalNavigation = &domain.MasterPendingTerminalNavigation{
		RequestID: "nav-1", BroadcastID: s.BroadcastID(), SourceTerminalID: "t-gate", CommandName: "К архиву", TargetTerminalID: "t-archive",
	}
	return s
}

// returnRoute gives the players a «НАЗАД» back through terminalIDs, in stack
// order: they return to the last one first.
func returnRoute(terminalIDs ...string) func(Snapshot) Snapshot {
	return func(s Snapshot) Snapshot {
		s = navigate(s)
		s.ReturnRoute = terminalIDs
		return s
	}
}

func newBroadcast(s Snapshot) Snapshot {
	s = navigate(s)
	broadcast := *s.Coordination.Broadcast
	broadcast.ID = "b-2"
	s.Coordination.Broadcast = &broadcast
	return s
}

func switchTerminal(s Snapshot) Snapshot {
	s = navigate(s)
	broadcast := *s.Coordination.Broadcast
	other := "t-archive"
	broadcast.ActiveTerminalID = &other
	s.Coordination.Broadcast = &broadcast
	return s
}

func handOver(s Snapshot) Snapshot {
	s = navigate(s)
	broadcast := *s.Coordination.Broadcast
	controller := domain.LogicalSessionID("ls-2")
	broadcast.ControllerSessionID = &controller
	s.Coordination.Broadcast = &broadcast
	return s
}

func disconnect(s Snapshot) Snapshot {
	s = navigate(s)
	s.Coordination.Sessions[0].Connected = false
	return s
}

func renameCharacter(s Snapshot) Snapshot {
	s = navigate(s)
	s.Coordination.Roster[0].Name = "Ирма Кей"
	return s
}

// renamePlayer gives the logical session id another name of its own.
func renamePlayer(id domain.LogicalSessionID) func(Snapshot) Snapshot {
	return renamePlayerAs(id, "Сторож")
}

// renamePlayerAs renames the logical session id to name, as another client's
// rename does.
func renamePlayerAs(id domain.LogicalSessionID, name string) func(Snapshot) Snapshot {
	return func(s Snapshot) Snapshot {
		s = navigate(s)
		for index := range s.Coordination.Sessions {
			if s.Coordination.Sessions[index].ID == id {
				s.Coordination.Sessions[index].FallbackName = name
			}
		}
		return s
	}
}

// playerJoins connects a new player as the logical session id, who goes by
// name, as the coordinator's next fallback name gives one.
func playerJoins(id domain.LogicalSessionID, name string) func(Snapshot) Snapshot {
	return func(s Snapshot) Snapshot {
		s = navigate(s)
		s.Coordination.Sessions = append(s.Coordination.Sessions, domain.MasterSessionEntry{ID: id, FallbackName: name, Connected: true})
		return s
	}
}

// claimCharacter gives character id to the new player by, as a player's own
// selection or another client's confirmed change does; the player who held
// it, if any, is left without one.
func claimCharacter(id domain.CharacterID, by domain.LogicalSessionID) func(Snapshot) Snapshot {
	return func(s Snapshot) Snapshot {
		s = navigate(s)
		for index := range s.Coordination.Sessions {
			if character := s.Coordination.Sessions[index].Character; character != nil && character.ID == id {
				s.Coordination.Sessions[index].Character = nil
			}
		}
		name := ""
		for index := range s.Coordination.Roster {
			if entry := &s.Coordination.Roster[index]; entry.ID == id {
				entry.ClaimedBySessionID = &by
				name = entry.Name
			}
		}
		s.Coordination.Sessions = append(s.Coordination.Sessions, domain.MasterSessionEntry{
			ID: by, Connected: true, Character: &domain.PlayerCharacter{ID: id, Name: name},
		})
		return s
	}
}

// openAnotherPlayerConfig loads another player configuration that holds
// the same roster.
func openAnotherPlayerConfig(s Snapshot) Snapshot {
	s = navigate(s)
	s.Coordination.PlayerConfig = &domain.PlayerConfigMetadata{
		Status: "loaded", Name: "Игроки", FilePath: "/Campaigns/g2/characters/players.json", Version: 1,
	}
	return s
}

func clearCommandState(s Snapshot) Snapshot {
	session := *s.Session
	session.Terminals = []domain.Terminal{{ID: "t-gate"}}
	s.Session = &session
	s.SessionRevision++
	return s
}

func TestDependencyGuards(t *testing.T) {
	captured := guardSnapshot()
	tests := map[string]struct {
		guard     DependencyGuard
		kind      GuardKind
		holds     []func(Snapshot) Snapshot
		goesStale []func(Snapshot) Snapshot
	}{
		"AUTHORING": {
			guard: AuthoringGuard(captured.AuthoringRevision), kind: GuardAuthoring,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, newPuzzle, liveSessionSave, facilityChange, resolveRequest, renameCharacter},
			goesStale: []func(Snapshot) Snapshot{authoringEdit, openCopy},
		},
		"GROUPS": {
			guard: GroupsGuard(captured.Document, captured.SessionRevision), kind: GuardGroups,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, newPuzzle, resolveRequest, handOver},
			goesStale: []func(Snapshot) Snapshot{authoringEdit, liveSessionSave, openCopy},
		},
		"FACILITY": {
			guard: FacilityGuard(captured.Document, captured.FacilityRevision()), kind: GuardFacility,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, newPuzzle, authoringEdit, resolveRequest, handOver},
			goesStale: []func(Snapshot) Snapshot{facilityChange, openCopy},
		},
		"SCENE": {
			guard: SceneGuard(captured.Document, captured.SessionRevision, captured.FacilityRevision()), kind: GuardScene,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, newPuzzle, resolveRequest},
			goesStale: []func(Snapshot) Snapshot{facilityChange, liveSessionSave, openCopy},
		},
		"REQUEST": {
			guard: RequestGuard(captured, "req-1"), kind: GuardRequest,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, newPuzzle, authoringEdit, facilityChange, handOver},
			goesStale: []func(Snapshot) Snapshot{resolveRequest, newBroadcast},
		},
		"BROADCAST": {
			guard: BroadcastGuard(captured), kind: GuardBroadcast,
			// A player request that arrives or is decided leaves the
			// broadcast and its terminal as they are (FR-029).
			holds: []func(Snapshot) Snapshot{
				navigate, hackMove, authoringEdit, handOver, resolveRequest, newRequest, navigationRequested, returnRoute("t-archive"),
			},
			goesStale: []func(Snapshot) Snapshot{newBroadcast, switchTerminal},
		},
		"BROADCAST with the return route": {
			guard: ReturnRouteGuard(captured), kind: GuardBroadcast,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, authoringEdit, handOver, resolveRequest, newRequest},
			goesStale: []func(Snapshot) Snapshot{returnRoute("t-archive"), returnRoute("t-archive", "t-gate")},
		},
		"ROSTER": {
			guard: RosterGuard(captured), kind: GuardRoster,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, newPuzzle, handOver, disconnect, authoringEdit},
			goesStale: []func(Snapshot) Snapshot{renameCharacter, openAnotherPlayerConfig},
		},
		"SESSIONS": {
			guard: SessionsGuard(captured, "ls-1"), kind: GuardSessions,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, authoringEdit, renameCharacter, claimCharacter("c-2", "ls-9")},
			goesStale: []func(Snapshot) Snapshot{handOver, disconnect, renamePlayer("ls-1")},
		},
		"SESSIONS of a fallback name": {
			guard: FallbackNameGuard(captured, "ls-1", "Сторож"), kind: GuardSessions,
			// The session renamed itself is the SESSIONS guard's to watch.
			holds: []func(Snapshot) Snapshot{
				navigate, hackMove, authoringEdit, handOver, disconnect, renamePlayer("ls-1"), renamePlayerAs("ls-2", "Планшет"),
				playerJoins("ls-9", "PLAYER 9"),
			},
			goesStale: []func(Snapshot) Snapshot{renamePlayer("ls-2"), playerJoins("ls-9", "Сторож")},
		},
		"SESSIONS of a character claim": {
			guard: ClaimGuard(captured, "c-2"), kind: GuardSessions,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, authoringEdit, handOver, disconnect, claimCharacter("c-9", "ls-9")},
			goesStale: []func(Snapshot) Snapshot{claimCharacter("c-2", "ls-9")},
		},
		"COMMAND_STATE": {
			guard: CommandStateGuard(captured, "t-gate", "cmd-open"), kind: GuardCommandState,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, authoringEdit, facilityChange},
			goesStale: []func(Snapshot) Snapshot{clearCommandState, openCopy},
		},
		"HACK": {
			guard: HackGuard(captured), kind: GuardHack,
			holds:     []func(Snapshot) Snapshot{navigate, hackMove, authoringEdit, facilityChange},
			goesStale: []func(Snapshot) Snapshot{newPuzzle, solvePuzzle, lockOutPuzzle, switchTerminal},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.kind, tt.guard.Kind())
			assert.True(t, tt.guard.Holds(captured), "holds on the captured state")
			for i, mutate := range tt.holds {
				assert.True(t, tt.guard.Holds(mutate(guardSnapshot())), "holds after change %d", i)
			}
			for i, mutate := range tt.goesStale {
				assert.False(t, tt.guard.Holds(mutate(guardSnapshot())), "stale after change %d", i)
			}
		})
	}
}

// TestGuardsSurvivePlayerMoves pins FR-029: player navigation and hacking
// moves never make an authoring, facility, request, or roster action stale.
func TestGuardsSurvivePlayerMoves(t *testing.T) {
	captured := guardSnapshot()
	guards := []DependencyGuard{
		AuthoringGuard(captured.AuthoringRevision),
		FacilityGuard(captured.Document, captured.FacilityRevision()),
		RequestGuard(captured, "req-1"),
		RosterGuard(captured),
	}
	moved := captured
	for range 25 {
		moved = hackMove(navigate(moved))
	}
	for _, guard := range guards {
		assert.True(t, guard.Holds(moved), guard.Kind())
	}
}

func TestRequestGuardMatchesTerminalNavigation(t *testing.T) {
	snapshot := guardSnapshot()
	snapshot.Coordination.PendingCommandExecution = nil
	snapshot.Coordination.PendingTerminalNavigation = &domain.MasterPendingTerminalNavigation{RequestID: "nav-1", BroadcastID: "b-1"}

	assert.True(t, RequestGuard(snapshot, "nav-1").Holds(snapshot))
	assert.False(t, RequestGuard(snapshot, "req-1").Holds(snapshot))
}

func TestBroadcastGuardWithoutBroadcast(t *testing.T) {
	idle := guardSnapshot()
	idle.Coordination.Broadcast = nil
	guard := BroadcastGuard(idle)

	assert.True(t, guard.Holds(idle))
	assert.False(t, guard.Holds(guardSnapshot()), "a broadcast started meanwhile")
}

// restartPuzzle gives the active terminal a new puzzle in progress, as the
// GM's «НОВАЯ ГОЛОВОЛОМКА» does after a lockout.
func restartPuzzle(s Snapshot) Snapshot {
	s = navigate(s)
	s.PuzzleID = "hack-2"
	s.PuzzleStage = PuzzleInProgress
	return s
}

// TestUnfinishedHackGuard pins the guard of a terminal change asked without
// on_existing_progress (FR-036): it holds while the change leaves no
// unfinished hack behind, and fails once a puzzle in progress appears on the
// active terminal, which the coordinator would ask about. Play that only
// finishes or advances the puzzle leaves it valid (FR-029).
func TestUnfinishedHackGuard(t *testing.T) {
	finished := solvePuzzle(guardSnapshot())
	guard := UnfinishedHackGuard(finished, "t-archive")

	assert.Equal(t, GuardBroadcast, guard.Kind())
	assert.True(t, guard.Holds(finished))
	for name, mutate := range map[string]func(Snapshot) Snapshot{
		"a guess": hackMove, "navigation": navigate, "a lockout": lockOutPuzzle, "a request": newRequest,
	} {
		assert.True(t, guard.Holds(mutate(finished)), "holds after %s", name)
	}
	assert.False(t, guard.Holds(restartPuzzle(finished)), "a new puzzle in progress")
	assert.True(t, UnfinishedHackGuard(finished, "t-gate").Holds(restartPuzzle(finished)),
		"showing the active terminal again leaves nothing behind")
}

func TestFileGuard(t *testing.T) {
	stamp := FileStamp{Exists: true, Size: 512, ModTime: time.Date(2026, 11, 30, 20, 0, 0, 0, time.UTC)}
	tests := map[string]struct {
		current FileStamp
		err     error
		holds   bool
	}{
		"unchanged":        {current: stamp, holds: true},
		"same instant":     {current: FileStamp{Exists: true, Size: 512, ModTime: stamp.ModTime.In(time.FixedZone("MSK", 3*3600))}, holds: true},
		"resized":          {current: FileStamp{Exists: true, Size: 513, ModTime: stamp.ModTime}},
		"touched":          {current: FileStamp{Exists: true, Size: 512, ModTime: stamp.ModTime.Add(time.Second)}},
		"removed":          {current: FileStamp{}},
		"stat unavailable": {err: errors.New("permission denied")},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			guard := FileGuard(stamp, func() (FileStamp, error) { return tt.current, tt.err })
			assert.Equal(t, GuardFile, guard.Kind())
			assert.Equal(t, tt.holds, guard.Holds(guardSnapshot()))
		})
	}
}

func TestZeroGuardHolds(t *testing.T) {
	var guard DependencyGuard
	assert.True(t, guard.Holds(Snapshot{}))
}

func TestGuardAppRevisions(t *testing.T) {
	current := navigate(guardSnapshot())
	tests := map[string]struct {
		guard DependencyGuard
		want  AppRevisions
	}{
		"AUTHORING passes the captured authoring revision": {
			guard: AuthoringGuard(4), want: AppRevisions{Authoring: 4},
		},
		"GROUPS passes the captured document and session and the current coordination revision": {
			guard: GroupsGuard(3, 11), want: AppRevisions{Document: 3, Session: 11, Coordination: current.CoordinationRevision()},
		},
		"FACILITY passes the captured document and facility revision": {
			guard: FacilityGuard(3, 6), want: AppRevisions{Document: 3, Facility: 6},
		},
		"SCENE passes the captured document and both revisions": {
			guard: SceneGuard(3, 11, 6), want: AppRevisions{Document: 3, Session: 11, Facility: 6},
		},
		"COMMAND_STATE passes the captured document": {
			guard: CommandStateGuard(guardSnapshot(), "t-gate", "cmd-open"), want: AppRevisions{Document: guardSnapshot().Document},
		},
		"ROSTER passes the current coordination revision": {
			guard: RosterGuard(current), want: AppRevisions{Coordination: current.CoordinationRevision()},
		},
		"REQUEST passes nothing": {
			guard: RequestGuard(current, "req-1"),
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.guard.AppRevisions(current))
		})
	}
}

func TestRetryCoordination(t *testing.T) {
	staleCode := agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE

	t.Run("retries coordination-only staleness while the guard holds", func(t *testing.T) {
		overseer := &fakeOverseer{snapshot: guardSnapshot()}
		guard := RosterGuard(overseer.Snapshot())
		var revisions []uint64
		got, err := RetryCoordination(guard, overseer.Snapshot, func(revision uint64) (string, error) {
			revisions = append(revisions, revision)
			if len(revisions) < 3 {
				overseer.set(navigate(overseer.Snapshot()))
				return "", ErrCoordinationStale
			}
			return "saved", nil
		})
		require.NoError(t, err)
		assert.Equal(t, "saved", got)
		assert.Equal(t, []uint64{40, 41, 42}, revisions)
	})

	t.Run("gives up after three retries", func(t *testing.T) {
		overseer := &fakeOverseer{snapshot: guardSnapshot()}
		guard := RosterGuard(overseer.Snapshot())
		attempts := 0
		_, err := RetryCoordination(guard, overseer.Snapshot, func(uint64) (struct{}, error) {
			attempts++
			return struct{}{}, ErrCoordinationStale
		})
		assert.Equal(t, 4, attempts)
		assert.Equal(t, staleCode, agentErrorOf(err).GetCode())
	})

	t.Run("stops as stale when the guard fails", func(t *testing.T) {
		overseer := &fakeOverseer{snapshot: guardSnapshot()}
		guard := RosterGuard(overseer.Snapshot())
		attempts := 0
		_, err := RetryCoordination(guard, overseer.Snapshot, func(uint64) (struct{}, error) {
			attempts++
			overseer.set(renameCharacter(overseer.Snapshot()))
			return struct{}{}, ErrCoordinationStale
		})
		assert.Equal(t, 1, attempts)
		assert.Equal(t, staleCode, agentErrorOf(err).GetCode())
	})

	t.Run("does not call App when the guard already failed", func(t *testing.T) {
		overseer := &fakeOverseer{snapshot: guardSnapshot()}
		guard := RosterGuard(renameCharacter(guardSnapshot()))
		_, err := RetryCoordination(guard, overseer.Snapshot, func(uint64) (struct{}, error) {
			t.Fatal("App called under a failed guard")
			return struct{}{}, nil
		})
		assert.Equal(t, staleCode, agentErrorOf(err).GetCode())
	})

	t.Run("passes other errors through", func(t *testing.T) {
		overseer := &fakeOverseer{snapshot: guardSnapshot()}
		guard := RosterGuard(overseer.Snapshot())
		rejected := Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, "Имя персонажа пустое.")
		_, err := RetryCoordination(guard, overseer.Snapshot, func(uint64) (struct{}, error) {
			return struct{}{}, rejected
		})
		assert.ErrorIs(t, err, rejected)
	})
}

func TestGuardAndHoldsWhileEveryGuardHolds(t *testing.T) {
	base := Snapshot{AuthoringRevision: 4}
	stamp := FileStamp{Exists: true, Size: 3}
	file := stamp
	guard := AuthoringGuard(4).And(FileGuard(stamp, func() (FileStamp, error) { return file, nil }))

	assert.Equal(t, GuardAuthoring, guard.Kind(), "the combined guard keeps the first kind")
	assert.Equal(t, AppRevisions{Authoring: 4}, guard.AppRevisions(base))
	assert.True(t, guard.Holds(base))
	assert.False(t, guard.Holds(Snapshot{AuthoringRevision: 5}), "the first guard fails")
	file.Size = 4
	assert.False(t, guard.Holds(base), "the second guard fails")
}
