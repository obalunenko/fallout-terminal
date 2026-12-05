package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/runcard"
	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	persistencev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/persistence/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	liveservice "github.com/obalunenko/Fallout-Terminal/v2/internal/live"
	playerconfigservice "github.com/obalunenko/Fallout-Terminal/v2/internal/playerconfig"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/testutil"
	tunnelservice "github.com/obalunenko/Fallout-Terminal/v2/internal/tunnel"
)

func TestAgentOverseerReportsNothingBeforeBind(t *testing.T) {
	t.Parallel()
	overseer := newAgentOverseer()
	t.Cleanup(overseer.stop)

	overseer.observeAgentState()
	overseer.observeAgentState()

	require.Equal(t, agent.Snapshot{}, overseer.Snapshot())
	require.Equal(t, agent.SessionCheck{}, overseer.CheckSession())
}

func TestAgentOverseerSnapshotWithoutSessionOrPuzzleSupport(t *testing.T) {
	t.Parallel()

	t.Run("no services", func(t *testing.T) {
		t.Parallel()
		overseer := bindAgentOverseerForTest(t, NewAppWithDependencies(t.Context(), AppDependencies{}))

		require.Equal(t, agent.Snapshot{}, overseer.Snapshot())
	})

	t.Run("coordinator without puzzle support", func(t *testing.T) {
		t.Parallel()
		state := &domain.MasterCoordinationState{Revision: 7}
		overseer := bindAgentOverseerForTest(t, NewAppWithDependencies(t.Context(), AppDependencies{
			Coordination: &recordingCoordinationService{state: state},
		}))

		require.Equal(t, agent.Snapshot{Coordination: state}, overseer.Snapshot())
	})
}

func TestAgentOverseerSnapshotCopiesTheRuntimeState(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	require.Empty(t, fixture.overseer.Snapshot().PuzzleID, "no terminal is active")

	fixture.activate(t, "t_demo_hack_1")
	snapshot := fixture.overseer.Snapshot()

	active := fixture.sessions.Snapshot()
	require.NotNil(t, snapshot.Session)
	require.Equal(t, active.Session, snapshot.Session)
	require.Equal(t, active.SavedRevision, snapshot.SessionRevision)
	require.Equal(t, active.AuthoringRevision, snapshot.AuthoringRevision)
	require.NotZero(t, snapshot.AuthoringRevision)
	require.Equal(t, fixture.coordination.Snapshot(), snapshot.Coordination)
	require.Equal(t, "t_demo_hack_1", snapshot.ActiveTerminalID())
	require.NotEmpty(t, snapshot.PuzzleID)
	require.Equal(t, []string{snapshot.PuzzleID}, fixture.audit.startedPuzzles(),
		"PuzzleID must be the identity the coordinator reports for the started puzzle")
}

func TestAgentOverseerSnapshotIsImmutable(t *testing.T) {
	t.Parallel()

	t.Run("later App changes", func(t *testing.T) {
		t.Parallel()
		fixture := newAgentOverseerFixture(t)
		snapshot := fixture.overseer.Snapshot()
		before := encodeAgentSnapshotForTest(t, snapshot)

		candidate := domain.CloneSession(*snapshot.Session)
		candidate.Name = "Убежище 77"
		saved := fixture.app.SaveAuthoring(AuthoringSavePayload{
			Session: &candidate, ExpectedAuthoringRevision: snapshot.AuthoringRevision, CorrelationID: "agent-overseer-immutable",
		})
		require.True(t, saved.OK, "SaveAuthoring() = %#v", saved)
		fixture.updateCharacter(t, "demo_scout", func(payload *CharacterUpdatePayload) { payload.Name = "Пайпер" })

		require.Equal(t, before, encodeAgentSnapshotForTest(t, snapshot), "later App changes must not show through")
		current := fixture.overseer.Snapshot()
		require.Equal(t, "Убежище 77", current.Session.Name)
		require.Equal(t, "Пайпер", rosterEntryForAgentTest(t, current, "demo_scout").Name)
	})

	t.Run("shared service state", func(t *testing.T) {
		t.Parallel()
		activeTerminal := "t-1"
		sessions := &sharedAgentSessions{active: sessionservice.ActiveSession{
			Session: &domain.Session{
				Version: 1, Name: "Shared", Terminals: []domain.Terminal{{ID: "t-1", Name: "One"}},
				Facility: &domain.Facility{Revision: 3},
			},
			SavedRevision: 4, AuthoringRevision: 2,
		}}
		coordination := &sharedAgentCoordination{
			state: &domain.MasterCoordinationState{
				Revision:  9,
				Roster:    []domain.MasterRosterEntry{{ID: "c-1", Name: "Нора", Intelligence: 8}},
				Broadcast: &domain.MasterBroadcastState{ID: "b-1", ActiveTerminalID: &activeTerminal},
			},
			puzzleID: "puzzle-1",
		}
		overseer := bindAgentOverseerForTest(t, NewAppWithDependencies(t.Context(), AppDependencies{
			Sessions: sessions, Coordination: coordination,
		}))

		snapshot := overseer.Snapshot()
		require.Equal(t, uint64(4), snapshot.SessionRevision)
		require.Equal(t, uint64(2), snapshot.AuthoringRevision)
		require.Equal(t, uint64(3), snapshot.FacilityRevision())
		require.Equal(t, uint64(9), snapshot.CoordinationRevision())
		require.Equal(t, "t-1", snapshot.ActiveTerminalID())
		require.Equal(t, "puzzle-1", snapshot.PuzzleID)
		before := encodeAgentSnapshotForTest(t, snapshot)

		sessions.active.Session.Name = "Changed"
		sessions.active.Session.Terminals[0].Name = "Changed"
		sessions.active.Session.Facility.Revision = 99
		coordination.state.Revision = 99
		coordination.state.Roster[0].Name = "Changed"
		activeTerminal = "t-2"

		require.Equal(t, before, encodeAgentSnapshotForTest(t, snapshot),
			"the snapshot must not share memory with the services")
	})
}

func TestAgentOverseerRosterDigestIgnoresClaimsAndFollowsProfiles(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	before := fixture.overseer.Snapshot()

	player := fixture.coordination.CreateSession("agent-overseer-digest")
	claimed := fixture.app.AssignCharacter(AssignmentPayload{SessionID: player.SessionID, CharacterID: "demo_scout"})
	require.True(t, claimed.OK, "AssignCharacter() = %#v", claimed)
	afterClaim := fixture.overseer.Snapshot()
	require.NotNil(t, rosterEntryForAgentTest(t, afterClaim, "demo_scout").ClaimedBySessionID)
	require.Greater(t, afterClaim.CoordinationRevision(), before.CoordinationRevision())
	require.Equal(t, before.RosterDigest(), afterClaim.RosterDigest(), "a claim must not change the roster digest")

	released := fixture.app.ReleaseCharacter(string(player.SessionID))
	require.True(t, released.OK, "ReleaseCharacter() = %#v", released)
	require.Equal(t, before.RosterDigest(), fixture.overseer.Snapshot().RosterDigest(), "a release must not change the roster digest")

	// The roster can change only between broadcasts.
	require.True(t, fixture.app.EndBroadcast().OK)
	edits := []struct {
		name string
		edit func(*CharacterUpdatePayload)
	}{
		{name: "rename", edit: func(payload *CharacterUpdatePayload) { payload.Name = "Пайпер" }},
		{name: "intelligence", edit: func(payload *CharacterUpdatePayload) { payload.Intelligence = 9 }},
		{name: "hacker perk", edit: func(payload *CharacterUpdatePayload) {
			payload.HackerPerkAvailable = new(!*payload.HackerPerkAvailable)
		}},
	}
	for _, edit := range edits {
		previous := fixture.overseer.Snapshot().RosterDigest()
		fixture.updateCharacter(t, "demo_scout", edit.edit)
		require.NotEqual(t, previous, fixture.overseer.Snapshot().RosterDigest(), "%s must change the roster digest", edit.name)
	}
}

func TestAgentOverseerCheckSessionAdaptsTheAppCheck(t *testing.T) {
	t.Parallel()

	t.Run("no session", func(t *testing.T) {
		t.Parallel()
		overseer := bindAgentOverseerForTest(t, NewAppWithDependencies(t.Context(), AppDependencies{}))

		require.Equal(t, agent.SessionCheck{}, overseer.CheckSession())
	})

	t.Run("demo baseline", func(t *testing.T) {
		t.Parallel()
		app, sessions := openCheckedSessionForAppTest(t, demoSessionForAppTest(t), true)
		overseer := bindAgentOverseerForTest(t, app)
		active := sessions.Snapshot()
		want := app.CheckSession()

		got := overseer.CheckSession()

		require.True(t, got.OK)
		require.Equal(t, active.SavedRevision, got.SessionRevision)
		require.Equal(t, active.AuthoringRevision, got.AuthoringRevision)
		require.Empty(t, got.Problems, "the demo must have no problems (SC-010)")
		require.Equal(t, want.Notes, got.Notes)
	})

	t.Run("seeded problem", func(t *testing.T) {
		t.Parallel()
		app, _ := openCheckedSessionForAppTest(t, demoSessionForAppTest(t), false)
		overseer := bindAgentOverseerForTest(t, app)
		want := app.CheckSession()
		require.NotEmpty(t, want.Problems)

		got := overseer.CheckSession()

		require.Equal(t, agent.SessionCheck{
			OK: want.OK, SessionRevision: want.SessionRevision, AuthoringRevision: want.AuthoringRevision,
			Problems: want.Problems, Notes: want.Notes,
		}, got)
	})
}

func TestAgentOverseerForwardsAcceptedStatesWithoutBlockingPublication(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sessions := &sharedAgentSessions{}
		coordination := &sharedAgentCoordination{state: &domain.MasterCoordinationState{Revision: 1}}
		receiver := &recordingStateReceiver{}
		overseer := newAgentOverseer()
		app := NewAppWithDependencies(t.Context(), AppDependencies{
			Sessions: sessions, Coordination: coordination, AgentStateObserver: overseer,
		})
		overseer.bind(app, receiver)
		t.Cleanup(overseer.stop)
		publish := func(revision uint64) {
			app.publishCoordinationState(coordination.commit(revision))
		}

		receiver.hold()
		publish(2)
		synctest.Wait()
		reads := coordination.reads()
		publish(3)
		publish(4)
		publish(5)
		synctest.Wait()
		require.Equal(t, reads, coordination.reads(), "a publication must never build the snapshot itself")

		receiver.release()
		synctest.Wait()
		require.Equal(t, []uint64{2, 5}, receiver.coordinationRevisions(),
			"deliveries keep publication order and collapse to the latest state")

		session := domain.Session{Version: 1, Name: "Forwarded", Terminals: []domain.Terminal{}}
		sessions.set(sessionservice.ActiveSession{Session: &session, SavedRevision: 8, AuthoringRevision: 1})
		app.publishSessionState(SessionStateEvent{Revision: 8, Session: &session})
		synctest.Wait()
		delivered := receiver.snapshots()
		require.Len(t, delivered, 3)
		latest := delivered[2]
		require.Equal(t, uint64(8), latest.SessionRevision, "session publications must be forwarded too")
		require.Equal(t, uint64(5), latest.CoordinationRevision())

		overseer.stop()
		publish(6)
		synctest.Wait()
		require.Len(t, receiver.snapshots(), 3, "nothing is delivered after stop")
		overseer.stop()
	})
}

// panickingStateReceiver panics on the first state it is given, as a
// receiver with a bug does, and records the states after it.
type panickingStateReceiver struct {
	recordingStateReceiver
	panicked atomic.Bool
}

func (receiver *panickingStateReceiver) OnState(snapshot agent.Snapshot) {
	if receiver.panicked.CompareAndSwap(false, true) {
		panic("the agent failed unexpectedly")
	}
	receiver.recordingStateReceiver.OnState(snapshot)
}

// TestAgentOverseerDeliverySurvivesAPanic covers FR-036 and FR-057: a panic
// while the agent takes a published state neither takes the application
// down nor ends the delivery. It is logged as an internal failure without
// the panic's text, and the next publication is delivered.
func TestAgentOverseerDeliverySurvivesAPanic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		recorder := testutil.NewRecordingLogger()
		coordination := &sharedAgentCoordination{state: &domain.MasterCoordinationState{Revision: 1}}
		receiver := &panickingStateReceiver{}
		overseer := newAgentOverseer()
		app := NewAppWithDependencies(t.Context(), AppDependencies{
			Sessions: &sharedAgentSessions{}, Coordination: coordination, AgentStateObserver: overseer, Logger: recorder,
		})
		overseer.bind(app, receiver)
		t.Cleanup(overseer.stop)

		app.publishCoordinationState(coordination.commit(2))
		synctest.Wait()
		app.publishCoordinationState(coordination.commit(3))
		synctest.Wait()

		require.True(t, receiver.panicked.Load(), "the first delivery panicked")
		assert.Equal(t, []uint64{3}, receiver.coordinationRevisions(), "the delivery goes on after the panic")
		records := recorder.Records()
		assert.True(t, slices.ContainsFunc(records, func(record testutil.LogRecord) bool {
			return record.Fields["operation"] == "agent.state-delivery" && record.Fields["failure"] == "internal"
		}), "the panic is logged as an internal failure: %v", records)
		assert.NotContains(t, fmt.Sprintf("%v", records), "unexpectedly", "the panic's text never reaches the log")
	})
}

func TestAgentOverseerForwardsPublicationsFromInsideTheCoordinator(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	fixture.activate(t, "t_demo_hack_1")
	want := fixture.overseer.Snapshot()

	require.Eventually(t, func() bool {
		snapshots := fixture.receiver.snapshots()
		if len(snapshots) == 0 {
			return false
		}
		latest := snapshots[len(snapshots)-1]
		return latest.CoordinationRevision() == want.CoordinationRevision() && latest.PuzzleID == want.PuzzleID
	}, 5*time.Second, time.Millisecond, "the receiver must get the state of the last publication")
}

// agentOverseerFixture is an App over production session, player
// configuration, live, and coordination services, wired as in main, with the
// demo session open, its roster loaded, and an agentOverseer bound as the
// App's state observer. The overseer of newAgentOverseerFixture delivers to
// receiver, and that of newAgentServiceFixture delivers to its agent service
// through deliveries.
type agentOverseerFixture struct {
	app          *App
	sessions     *sessionservice.Service
	coordination *controlservice.Service
	overseer     *agentOverseer
	receiver     *recordingStateReceiver
	deliveries   *agentDeliveryRecorder
	audit        *puzzleAuditRecorder
	events       *recordingEventSink
	fileSystem   *testutil.FakeFileSystem
}

// agentFixtureSessionPath is where the fixture's session file lives.
const agentFixtureSessionPath = "/Campaigns/demo.json"

func newAgentOverseerFixture(t *testing.T) agentOverseerFixture {
	t.Helper()
	return newAgentOverseerFixtureFor(t, "sessions/demo.json", "demo-players.json")
}

// newAgentOverseerFixtureFor opens sessionFile as the fixture's session, with
// the demo roster at the player configuration name the session links.
func newAgentOverseerFixtureFor(t *testing.T, sessionFile, playersName string) agentOverseerFixture {
	t.Helper()
	receiver := &recordingStateReceiver{}
	fixture := buildAgentOverseerFixture(t, sessionFile, playersName, func(*agentOverseer) agentStateReceiver { return receiver })
	fixture.receiver = receiver
	return fixture
}

// newAgentServiceFixture is the demo fixture with its overseer bound to a
// real agent service that serves the registered tools, as main composes
// them: published states and player activity reach the service, through
// fixture.deliveries. configure adjusts the service options, for example to
// add a card sink.
func newAgentServiceFixture(t *testing.T, configure ...func(*agent.Options)) (agentOverseerFixture, agentToolsForTest) {
	t.Helper()
	var tools agentToolsForTest
	deliveries := &agentDeliveryRecorder{}
	fixture := buildAgentOverseerFixture(t, "sessions/demo.json", "demo-players.json", func(overseer *agentOverseer) agentStateReceiver {
		tools = newAgentToolsFor(t, overseer, configure...)
		deliveries.receiver = tools.service
		return deliveries
	})
	fixture.deliveries = deliveries
	return fixture, tools
}

// buildAgentOverseerFixture builds the fixture with its overseer bound to
// the receiver receive returns.
func buildAgentOverseerFixture(
	t *testing.T, sessionFile, playersName string, receive func(*agentOverseer) agentStateReceiver,
) agentOverseerFixture {
	t.Helper()
	const target = agentFixtureSessionPath
	rawSession, err := os.ReadFile(sessionFile)
	require.NoError(t, err)
	rawPlayers, err := os.ReadFile("sessions/demo-players.json")
	require.NoError(t, err)
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(target, rawSession)
	fileSystem.SeedFile("/Campaigns/"+playersName, rawPlayers)

	sessions := sessionservice.NewService(
		sessionservice.NewStorage(fileSystem),
		&testutil.FakeDialog{OpenResult: target},
		sessionservice.Locations{DocumentsDefault: "/Campaigns"},
	)
	t.Cleanup(func() { shutdownSessionsForAppTest(t, sessions) })
	configs := playerconfigservice.NewService(playerconfigservice.NewStorage(fileSystem), &testutil.FakeDialog{}, "/Campaigns")
	live := liveservice.New(nil, nil)
	router := &coordinationEffectRouter{}
	audit := &puzzleAuditRecorder{}
	store := &sessionCommandStateStore{service: sessions}
	coordination := controlservice.New(controlservice.Config{
		Enqueue: func(effect controlservice.Effect) {
			audit.record(effect.Audit)
			router.Enqueue(effect)
		},
		Runtime: live, Terminals: live, TrustedHack: live, RosterStore: configs,
		CommandStateStore: store, FacilityStore: store, AuthoringStore: store, TerminalGroupStore: store,
		TerminalCatalog: sessions,
	})
	t.Cleanup(coordination.Shutdown)
	overseer := newAgentOverseer()
	events := &recordingEventSink{recorder: &callRecorder{}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, PlayerConfigs: configs, Coordination: coordination, CoordinationEvents: router,
		AgentStateObserver: overseer, ActivityObserver: overseer, Events: events,
	})
	router.Bind(nil, app)
	overseer.bind(app, receive(overseer))
	t.Cleanup(overseer.stop)

	opened := app.OpenSession()
	require.True(t, opened.OK, "OpenSession() = %#v", opened)
	loaded := app.LoadReferencedPlayerConfig()
	require.True(t, loaded.OK, "LoadReferencedPlayerConfig() = %#v", loaded)
	return agentOverseerFixture{
		app: app, sessions: sessions, coordination: coordination, overseer: overseer, audit: audit,
		events: events, fileSystem: fileSystem,
	}
}

// activate makes terminalID of the open session the active terminal of the
// running broadcast.
func (fixture agentOverseerFixture) activate(t *testing.T, terminalID string) {
	t.Helper()
	terminal := terminalForSessionState(fixture.sessions.Snapshot().Session, terminalID)
	require.NotNil(t, terminal, "terminal %q", terminalID)
	result := fixture.app.RequestTerminalActivation(LiveTerminalPayload{
		TerminalID: terminal.ID, TerminalName: terminal.Name, Tree: terminal.Root,
		HackLevel: terminal.HackLevel, IntroText: terminal.IntroText,
	})
	require.True(t, result.OK, "RequestTerminalActivation() = %#v", result)
	require.Equal(t, "activated", result.Status)
}

// updateCharacter replaces the profile of characterID with its current
// profile changed by edit.
func (fixture agentOverseerFixture) updateCharacter(t *testing.T, characterID domain.CharacterID, edit func(*CharacterUpdatePayload)) {
	t.Helper()
	snapshot := fixture.overseer.Snapshot()
	entry := rosterEntryForAgentTest(t, snapshot, characterID)
	payload := CharacterUpdatePayload{
		CharacterID: entry.ID, Name: entry.Name, Intelligence: entry.Intelligence,
		HackerPerkAvailable: new(entry.HackerPerkAvailable), ExpectedRevision: snapshot.CoordinationRevision(),
	}
	edit(&payload)
	result := fixture.app.UpdateCharacter(payload)
	require.True(t, result.OK, "UpdateCharacter() = %#v", result)
}

func bindAgentOverseerForTest(t *testing.T, app *App) *agentOverseer {
	t.Helper()
	overseer := newAgentOverseer()
	overseer.bind(app, &recordingStateReceiver{})
	t.Cleanup(overseer.stop)
	return overseer
}

func rosterEntryForAgentTest(t *testing.T, snapshot agent.Snapshot, characterID domain.CharacterID) domain.MasterRosterEntry {
	t.Helper()
	require.NotNil(t, snapshot.Coordination)
	for _, entry := range snapshot.Coordination.Roster {
		if entry.ID == characterID {
			return entry
		}
	}
	require.FailNow(t, "character is not in the roster", "character %q", characterID)
	return domain.MasterRosterEntry{}
}

func encodeAgentSnapshotForTest(t *testing.T, snapshot agent.Snapshot) string {
	t.Helper()
	encoded, err := json.Marshal(snapshot)
	require.NoError(t, err)
	return string(encoded)
}

// recordingStateReceiver records every delivered snapshot and activity
// event. After hold, each OnState waits until release.
type recordingStateReceiver struct {
	mu        sync.Mutex
	delivered []agent.Snapshot
	activity  []agent.ActivityEvent
	gate      chan struct{}
}

func (receiver *recordingStateReceiver) OnState(snapshot agent.Snapshot) {
	receiver.mu.Lock()
	receiver.delivered = append(receiver.delivered, snapshot)
	gate := receiver.gate
	receiver.mu.Unlock()
	if gate != nil {
		<-gate
	}
}

func (receiver *recordingStateReceiver) OnActivity(event agent.ActivityEvent) {
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	receiver.activity = append(receiver.activity, event)
}

func (receiver *recordingStateReceiver) activities() []agent.ActivityEvent {
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	return slices.Clone(receiver.activity)
}

func (receiver *recordingStateReceiver) hold() {
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	receiver.gate = make(chan struct{})
}

func (receiver *recordingStateReceiver) release() {
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	close(receiver.gate)
	receiver.gate = nil
}

func (receiver *recordingStateReceiver) snapshots() []agent.Snapshot {
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	return append([]agent.Snapshot(nil), receiver.delivered...)
}

func (receiver *recordingStateReceiver) coordinationRevisions() []uint64 {
	var revisions []uint64
	for _, snapshot := range receiver.snapshots() {
		revisions = append(revisions, snapshot.CoordinationRevision())
	}
	return revisions
}

// agentDeliveryRecorder passes the App's state deliveries to receiver and
// records the coordination revision of each once receiver has taken it.
type agentDeliveryRecorder struct {
	receiver agentStateReceiver

	mu        sync.Mutex
	delivered uint64
}

func (r *agentDeliveryRecorder) OnState(snapshot agent.Snapshot) {
	r.receiver.OnState(snapshot)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delivered = max(r.delivered, snapshot.CoordinationRevision())
}

func (r *agentDeliveryRecorder) OnActivity(event agent.ActivityEvent) {
	r.receiver.OnActivity(event)
}

// await waits until receiver has taken a state at coordination revision or
// later.
func (r *agentDeliveryRecorder) await(t *testing.T, revision uint64) {
	t.Helper()
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.delivered >= revision
	}, 5*time.Second, time.Millisecond, "the App delivers the state at coordination revision %d", revision)
}

// puzzleAuditRecorder keeps the puzzle IDs of the coordinator's hack.started
// audit events.
type puzzleAuditRecorder struct {
	mu      sync.Mutex
	started []string
}

func (recorder *puzzleAuditRecorder) record(events []controlservice.AuditEvent) {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	for _, event := range events {
		if event.Name == "hack.started" {
			recorder.started = append(recorder.started, event.PuzzleID)
		}
	}
}

func (recorder *puzzleAuditRecorder) startedPuzzles() []string {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	return append([]string(nil), recorder.started...)
}

// sharedAgentSessions returns its active session without copying it.
type sharedAgentSessions struct {
	mu     sync.Mutex
	active sessionservice.ActiveSession
}

func (sessions *sharedAgentSessions) Snapshot() sessionservice.ActiveSession {
	sessions.mu.Lock()
	defer sessions.mu.Unlock()
	return sessions.active
}

func (*sharedAgentSessions) Shutdown(context.Context) error {
	return nil
}

func (sessions *sharedAgentSessions) set(active sessionservice.ActiveSession) {
	sessions.mu.Lock()
	defer sessions.mu.Unlock()
	sessions.active = active
}

// sharedAgentCoordination returns its state without copying it and counts
// SnapshotWithPlay calls.
type sharedAgentCoordination struct {
	mu        sync.Mutex
	state     *domain.MasterCoordinationState
	puzzleID  string
	readCount int
}

func (coordination *sharedAgentCoordination) Snapshot() *domain.MasterCoordinationState {
	coordination.mu.Lock()
	defer coordination.mu.Unlock()
	return coordination.state
}

func (coordination *sharedAgentCoordination) SnapshotWithPlay() (*domain.MasterCoordinationState, controlservice.PlayState) {
	coordination.mu.Lock()
	defer coordination.mu.Unlock()
	coordination.readCount++
	return coordination.state, controlservice.PlayState{Puzzle: controlservice.ActivePuzzle{ID: coordination.puzzleID}}
}

func (*sharedAgentCoordination) AddCharacter(domain.CharacterCreatePayload) (*domain.MasterCoordinationState, error) {
	return nil, errors.ErrUnsupported
}

func (*sharedAgentCoordination) StartBroadcast() (*domain.MasterCoordinationState, error) {
	return nil, errors.ErrUnsupported
}

// commit replaces the state with one at revision and returns a copy, as the
// coordinator does before the App publishes.
func (coordination *sharedAgentCoordination) commit(revision uint64) *domain.MasterCoordinationState {
	coordination.mu.Lock()
	defer coordination.mu.Unlock()
	coordination.state = &domain.MasterCoordinationState{Revision: revision}
	return domain.CloneMasterCoordinationState(coordination.state)
}

func (coordination *sharedAgentCoordination) reads() int {
	coordination.mu.Lock()
	defer coordination.mu.Unlock()
	return coordination.readCount
}

func TestAgentOverseerStatusIsUnboundOff(t *testing.T) {
	t.Parallel()
	overseer := newAgentOverseer()
	t.Cleanup(overseer.stop)
	require.Equal(t, agent.Status{PublicAccess: agent.PublicAccessOff}, overseer.Status())
}

// TestAgentOverseerStatusReportsPublicAccessRedacted checks that get_status
// sees public access only as its state and the player addresses: never a
// provider token, a player password, or an error message (FR-013).
func TestAgentOverseerStatusReportsPublicAccessRedacted(t *testing.T) {
	t.Parallel()

	preferences := tunnelservice.DefaultPublicAccessPreferences()
	preferences.Username = "players"
	ready := tunnelservice.PublicAccessSnapshot{
		Preferences: preferences, ProviderTokenPresence: tunnelservice.SecretPresent, PlayerPasswordPresence: tunnelservice.SecretPresent,
		Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleReady, Generation: 1, PublicURL: "https://vault.example"},
	}
	failed := ready
	failed.Status = tunnelservice.PublicAccessStatus{
		State: tunnelservice.LifecycleFailed, Generation: 2,
		ErrorCategory: tunnelservice.ErrorProviderAuthentication, ErrorMessage: "provider said: token ftk_canary rejected",
	}
	for _, test := range []struct {
		name      string
		snapshot  tunnelservice.PublicAccessSnapshot
		state     agent.PublicAccessState
		addresses []string
	}{
		{name: "ready", snapshot: ready, state: agent.PublicAccessOn, addresses: []string{"http://192.168.1.20:3690", "https://vault.example"}},
		{name: "failed", snapshot: failed, state: agent.PublicAccessFailed, addresses: []string{"http://192.168.1.20:3690"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			recorder := &callRecorder{}
			sessions := &sharedAgentSessions{}
			sessions.set(sessionservice.ActiveSession{Path: "/Campaigns/vault76.json", Session: &domain.Session{Version: 1, Name: "Убежище 76"}})
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				Sessions: sessions,
				Player: &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{
					URL: "http://192.168.1.20:3690", LocalURL: "http://192.168.1.20:3690", Port: 3690,
				}},
				PublicAccess: &recordingPublicAccessCore{recorder: recorder, snapshot: test.snapshot},
			})
			require.NoError(t, app.Start(t.Context()))
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
				defer cancel()
				require.NoError(t, app.Shutdown(ctx))
			})
			app.acceptPublicAccessSnapshot(test.snapshot, false)

			status := bindAgentOverseerForTest(t, app).Status()
			require.Equal(t, agent.Status{
				SessionPath: "/Campaigns/vault76.json", PublicAccess: test.state, PlayerAddresses: test.addresses,
			}, status)
			encoded, err := json.Marshal(status)
			require.NoError(t, err)
			for _, secret := range []string{"ftk_canary", "provider said", "players", "token"} {
				require.NotContains(t, string(encoded), secret)
			}
		})
	}
}

// blockingPublicAccessCore is a public-access core whose Start waits until
// release closes, as a start waits on the secure store and the tunnel
// connect. Start then reports ready.
type blockingPublicAccessCore struct {
	entered chan struct{}
	release chan struct{}
	ready   tunnelservice.PublicAccessSnapshot

	mu       sync.Mutex
	snapshot tunnelservice.PublicAccessSnapshot
}

func (core *blockingPublicAccessCore) Initialize(context.Context) tunnelservice.PublicAccessSnapshot {
	return core.Snapshot()
}

func (core *blockingPublicAccessCore) Snapshot() tunnelservice.PublicAccessSnapshot {
	core.mu.Lock()
	defer core.mu.Unlock()
	return core.snapshot
}

func (core *blockingPublicAccessCore) Start(context.Context, uint64) tunnelservice.PublicAccessResult {
	close(core.entered)
	<-core.release
	core.mu.Lock()
	defer core.mu.Unlock()
	core.snapshot = core.ready
	return tunnelservice.PublicAccessResult{OK: true, Snapshot: core.ready}
}

func (core *blockingPublicAccessCore) Stop(context.Context, uint64) tunnelservice.PublicAccessResult {
	return tunnelservice.PublicAccessResult{Snapshot: core.Snapshot()}
}

func (core *blockingPublicAccessCore) Reconfigure(context.Context, tunnelservice.PublicAccessMutation) tunnelservice.PublicAccessResult {
	return tunnelservice.PublicAccessResult{Snapshot: core.Snapshot()}
}

func (*blockingPublicAccessCore) Shutdown(context.Context) error {
	return nil
}

// TestAgentStatusAnswersWhilePublicAccessStarts covers plan.md Performance
// Goals (reads under 200 ms) and FR-013 on the real App: while the GM's
// public-access start waits on the provider, get_status and the session path
// write_handout_pack reads still answer, with public access redacted to its
// state and the player addresses.
func TestAgentStatusAnswersWhilePublicAccessStarts(t *testing.T) {
	t.Parallel()
	preferences := tunnelservice.DefaultPublicAccessPreferences()
	preferences.Username = "players"
	off := tunnelservice.PublicAccessSnapshot{
		Preferences: preferences, ProviderTokenPresence: tunnelservice.SecretPresent, PlayerPasswordPresence: tunnelservice.SecretPresent,
		Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, SettingsRevision: preferences.Revision},
	}
	ready := off
	ready.Status = tunnelservice.PublicAccessStatus{
		State: tunnelservice.LifecycleReady, Generation: 1, SettingsRevision: preferences.Revision, PublicURL: "https://vault.example",
	}
	core := &blockingPublicAccessCore{entered: make(chan struct{}), release: make(chan struct{}), ready: ready, snapshot: off}
	sessions := &sharedAgentSessions{}
	sessions.set(sessionservice.ActiveSession{Path: "/Campaigns/vault76.json", Session: &domain.Session{Version: 1, Name: "Убежище 76"}})
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions,
		Player: &recordingPlayerServer{recorder: &callRecorder{}, info: domain.ServerInfo{
			URL: "http://192.168.1.20:3690", LocalURL: "http://192.168.1.20:3690", Port: 3690,
		}},
		PublicAccess: core,
	})
	require.NoError(t, app.Start(t.Context()))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(t, app.Shutdown(ctx))
	})
	release := sync.OnceFunc(func() { close(core.release) })
	t.Cleanup(release)
	overseer := bindAgentOverseerForTest(t, app)
	tools := newAgentToolsFor(t, overseer)

	started := make(chan PublicAccessCommandResult, 1)
	go func() {
		started <- app.StartPublicAccess(PublicAccessCommandPayload{ExpectedRevision: preferences.Revision})
	}()
	select {
	case <-core.entered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "StartPublicAccess never reached the provider")
	}

	type answer struct {
		result agent.CallResult
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		result, err := tools.service.CallTool(t.Context(), agent.ToolCall{Tool: "get_status", Arguments: []byte(`{}`)})
		answered <- answer{result: result, err: err}
	}()
	var got answer
	select {
	case got = <-answered:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "get_status waits for the public-access start")
	}
	require.NoError(t, got.err)
	require.NotNil(t, got.result.Complete)
	status := got.result.Complete.Result.(*agentv1.StatusResult)
	assert.Equal(t, string(agent.PublicAccessOff), status.GetPublicAccessState())
	assert.Equal(t, []string{"http://192.168.1.20:3690"}, status.GetPlayerAddresses())
	assert.Equal(t, "/Campaigns/vault76.json", overseer.Status().SessionPath, "write_handout_pack reads the session path")

	release()
	require.True(t, (<-started).OK)
	after := overseer.Status()
	assert.Equal(t, agent.Status{
		SessionPath: "/Campaigns/vault76.json", PublicAccess: agent.PublicAccessOn,
		PlayerAddresses: []string{"http://192.168.1.20:3690", "https://vault.example"},
	}, after)
	encoded, err := json.Marshal(after)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "players", "public access stays redacted (FR-013)")
}

func TestAgentOverseerReadsAreTheAppReads(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	snapshot := fixture.overseer.Snapshot()

	presentation := fixture.overseer.DescribePresentation(snapshot.AuthoringRevision)
	require.True(t, presentation.GetOk())
	wantPresentation := presentationResultToPrivate(fixture.app.DescribePresentation(PresentationPayload{
		ExpectedAuthoringRevision: snapshot.AuthoringRevision,
	}))
	require.Empty(t, cmp.Diff(wantPresentation, presentation, protocmp.Transform()))
	stale := fixture.overseer.DescribePresentation(snapshot.AuthoringRevision + 1)
	require.Equal(t, privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_STALE_REVISION, stale.GetFailure())

	previewRequest := &privatev1.PreviewFacilityRequest{
		ExpectedFacilityRevision: snapshot.FacilityRevision(), TerminalId: "t_demo1",
		ExpectedAuthoringRevision: snapshot.AuthoringRevision,
		Preview: &privatev1.PreviewFacilityRequest_DeviceState{DeviceState: &privatev1.PreviewFacilityDeviceState{
			DeviceId: "vault-door-main", StateId: "open",
		}},
	}
	preview := fixture.overseer.PreviewFacility(previewRequest)
	require.True(t, preview.GetOk(), "PreviewFacility() = %v", preview)
	require.NotEmpty(t, preview.GetDifferences(), "opening the door shows the open route")
	appPreview := fixture.app.PreviewFacility(FacilityPreviewPayload{
		ExpectedFacilityRevision: snapshot.FacilityRevision(), ExpectedAuthoringRevision: snapshot.AuthoringRevision,
		TerminalID: "t_demo1", DeviceState: &domain.FacilityDeviceStatePreview{DeviceID: "vault-door-main", StateID: "open"},
	})
	wantPreview := facilityPreviewResultToPrivate(controlservice.FacilityPreviewResult{
		OK: appPreview.OK, Failure: appPreview.Failure, Issues: appPreview.Issues, FacilityRevision: appPreview.FacilityRevision,
		Terminal: appPreview.Terminal, Current: appPreview.Current, Differences: appPreview.Differences,
	})
	require.Empty(t, cmp.Diff(wantPreview, preview, protocmp.Transform()))
	noVariant := fixture.overseer.PreviewFacility(&privatev1.PreviewFacilityRequest{TerminalId: "t_demo1"})
	require.Equal(t, privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_INVALID_CONFIGURATION, noVariant.GetFailure())

	inspection := &privatev1.InspectFacilityDependenciesRequest{
		Target: &privatev1.FacilityEntityReference{
			Kind: privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE, EntityId: "vault-door-main",
		},
		ExpectedSessionRevision: snapshot.SessionRevision, ExpectedFacilityRevision: snapshot.FacilityRevision(),
	}
	report := fixture.overseer.InspectFacilityDependencies(inspection)
	require.True(t, report.GetOk(), "InspectFacilityDependencies() = %v", report)
	require.NotEmpty(t, report.GetReport().GetDependencies())
	wantReport := facilityDependencyInspectionResultToPrivate(facilityDependencyInspectionResult(
		fixture.app.InspectFacilityDependencies(FacilityDependencyInspectionPayload{
			Target:                  &domain.FacilityEntityReference{Kind: domain.FacilityEntityKindDevice, EntityID: "vault-door-main"},
			ExpectedSessionRevision: snapshot.SessionRevision, ExpectedFacilityRevision: snapshot.FacilityRevision(),
		}),
	))
	require.Empty(t, cmp.Diff(wantReport, report, protocmp.Transform()))
	inspection.ExpectedSessionRevision--
	require.Equal(t, privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_STALE_REVISION,
		fixture.overseer.InspectFacilityDependencies(inspection).GetFailure())

	require.Equal(t, snapshot, fixture.overseer.Snapshot(), "reads change no state")
}

func TestAgentOverseerSaveAuthoringAttributesTheStepToClaude(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	before := fixture.overseer.Snapshot()
	candidate := domain.CloneSession(*before.Session)
	candidate.Name = "Убежище 76 — правка Claude"

	result := fixture.overseer.SaveAuthoring(t.Context(), agent.AuthoringSave{
		Session: candidate, ExpectedAuthoringRevision: before.AuthoringRevision, CorrelationID: "agent-save-1", Label: "Название",
	})

	require.True(t, result.OK, "SaveAuthoring() = %#v", result)
	require.Equal(t, before.AuthoringRevision+1, result.AuthoringRevision)
	after := fixture.overseer.Snapshot()
	require.Equal(t, "Убежище 76 — правка Claude", after.Session.Name)
	published := sessionStateEventsOf(t, fixture.events)
	require.NotEmpty(t, published)
	require.Equal(t, &AuthoringChangeAttribution{
		Actor: domain.FacilityChangeActorAgent, Label: "Название",
		PreviousAuthoringRevision: before.AuthoringRevision, AuthoringRevision: after.AuthoringRevision,
	}, published[len(published)-1].AuthoringChange)

	stale := fixture.overseer.SaveAuthoring(t.Context(), agent.AuthoringSave{
		Session: candidate, ExpectedAuthoringRevision: before.AuthoringRevision, CorrelationID: "agent-save-2", Label: "Название",
	})
	require.Equal(t, domain.FacilityFailureStaleRevision, stale.Failure)
	require.Len(t, sessionStateEventsOf(t, fixture.events), len(published), "a refused save publishes nothing")
}

func TestAgentOverseerReplaceTerminalGroupsReportsCoordinationOnlyStaleness(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	snapshot := fixture.overseer.Snapshot()
	require.Positive(t, snapshot.CoordinationRevision())
	groups := domain.EnsureTerminalGroups(*snapshot.Session).TerminalGroups
	groups[0].Name = "Пульт Смотрителя"

	_, err := fixture.overseer.ReplaceTerminalGroups(t.Context(), groups, snapshot.Document, snapshot.SessionRevision, snapshot.CoordinationRevision()-1, agent.Basis{})
	require.ErrorIs(t, err, agent.ErrCoordinationStale)

	staleSession, err := fixture.overseer.ReplaceTerminalGroups(t.Context(), groups, snapshot.Document, snapshot.SessionRevision-1, snapshot.CoordinationRevision(), agent.Basis{})
	require.NoError(t, err, "a stale session revision is App's refusal, not coordination staleness")
	require.False(t, staleSession.OK)
	require.NotEmpty(t, staleSession.Error)

	replaced, err := fixture.overseer.ReplaceTerminalGroups(t.Context(), groups, snapshot.Document, snapshot.SessionRevision, snapshot.CoordinationRevision(), agent.Basis{})
	require.NoError(t, err)
	require.True(t, replaced.OK, "ReplaceTerminalGroups() = %#v", replaced)
	require.Equal(t, "Пульт Смотрителя", replaced.Session.TerminalGroups[0].Name)
	require.Equal(t, "Пульт Смотрителя", fixture.overseer.Snapshot().Session.TerminalGroups[0].Name)
}

// agentToolsForTest serves the registered agent tools over fixture's App, as
// main composes them.
type agentToolsForTest struct {
	service *agent.Service
}

func newAgentToolsForTest(t *testing.T, fixture agentOverseerFixture) agentToolsForTest {
	t.Helper()
	return newAgentToolsFor(t, fixture.overseer)
}

// newAgentToolsFor serves the registered agent tools over overseer, the
// App's agentOverseer or a test wrapper of it.
func newAgentToolsFor(t *testing.T, overseer agent.Overseer, configure ...func(*agent.Options)) agentToolsForTest {
	t.Helper()
	options := agent.Options{Overseer: overseer}
	for _, apply := range configure {
		apply(&options)
	}
	service := agent.NewService(options)
	t.Cleanup(service.Operations().ClearAll)
	manifest, err := playbooks.New("9.9.9")
	require.NoError(t, err)
	require.NoError(t, registerAgentTools(service, overseer, manifest, "9.9.9", agent.PathRules{}))
	return agentToolsForTest{service: service}
}

// call runs tool with request as a client without dialogs or tasks.
func (tools agentToolsForTest) call(t *testing.T, tool string, request proto.Message) agent.Complete {
	t.Helper()
	arguments, err := protojson.Marshal(request)
	require.NoError(t, err)
	result, err := tools.service.CallTool(t.Context(), agent.ToolCall{Tool: tool, Arguments: arguments})
	require.NoError(t, err)
	require.NotNil(t, result.Complete, "%s must answer at once", tool)
	return *result.Complete
}

// j2Step is quickstart J2's request: a medical-bay terminal with the chief
// physician's log of three entries, a folder of five patient cards, and the
// unlock and lock commands of a new «Аптечный шкаф» that moves between
// «Заперт» and «Открыт» both ways.
func j2Step(t *testing.T, basedOn uint64) *agentv1.ApplyAuthoringChangesRequest {
	t.Helper()
	node := func(content domain.ContentNode) *agentv1.AuthoringChange {
		persisted, err := sessionservice.ContentNodeToProto(content)
		require.NoError(t, err)
		return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutNode{PutNode: &agentv1.PutNode{
			TerminalId: "t_med", Node: persisted,
		}}}
	}
	folder := func(id, name, prefix, entryName string, count int) domain.ContentNode {
		folder := domain.ContentNode{ID: id, Type: domain.NodeFolder, Name: name}
		for index := 1; index <= count; index++ {
			folder.Children = append(folder.Children, domain.ContentNode{
				ID: fmt.Sprintf("%s_%d", prefix, index), Type: domain.NodeEntry, Name: fmt.Sprintf("%s %d", entryName, index),
				Description: fmt.Sprintf("%s %d: запись медотсека.", entryName, index),
			})
		}
		return folder
	}
	command := func(id, name, completed, transition string) domain.ContentNode {
		return domain.ContentNode{
			ID: id, Type: domain.NodeCommand, Name: name, Text: completed + ".",
			StateChange: &domain.StateChangeConfig{
				CompletedName: completed, ConfirmationText: name + "?",
				FacilityAction: &domain.FacilityActionConfig{Transitions: &domain.FacilityTransitionList{
					Transitions: []domain.FacilityTransitionRequest{{DeviceID: "med-cabinet", TransitionID: transition}},
				}},
			},
		}
	}
	return &agentv1.ApplyAuthoringChangesRequest{
		BasedOnAuthoringRevision: basedOn,
		Label:                    "Медотсек",
		Changes: []*agentv1.AuthoringChange{
			{Change: &agentv1.AuthoringChange_PutDevice{PutDevice: &agentv1.PutDevice{Device: &persistencev1.FacilityDevice{
				Id: "med-cabinet", Name: "Аптечный шкаф", Kind: persistencev1.FacilityDeviceKind_FACILITY_DEVICE_KIND_CUSTOM,
				CustomKind: new("cabinet"), InitialStateId: "locked",
				States: []*persistencev1.FacilityDeviceState{{Id: "locked", Name: "Заперт"}, {Id: "unlocked", Name: "Открыт"}},
				Transitions: []*persistencev1.FacilityDeviceTransition{
					{Id: "unlock", Name: "Открыть", SourceStateId: "locked", DestinationStateId: "unlocked"},
					{Id: "lock", Name: "Закрыть", SourceStateId: "unlocked", DestinationStateId: "locked"},
				},
			}}}},
			{Change: &agentv1.AuthoringChange_PutTerminal{PutTerminal: &agentv1.PutTerminal{Terminal: &agentv1.TerminalSettings{
				Id: "t_med", Name: "Терминал медотсека", HackLevel: 1, IntroText: "МЕДОТСЕК УБЕЖИЩА 76",
			}}}},
			node(folder("n_med_log", "ЖУРНАЛ ГЛАВВРАЧА", "n_med_log", "ЗАПИСЬ", 3)),
			node(folder("n_med_cards", "КАРТЫ ПАЦИЕНТОВ", "n_med_card", "КАРТА", 5)),
			node(command("n_med_unlock", "Разблокировать аптечный шкаф", "Шкаф разблокирован", "unlock")),
			node(command("n_med_lock", "Заблокировать аптечный шкаф", "Шкаф заблокирован", "lock")),
		},
	}
}

// TestAgentJ2PreparesContentInOneStep is quickstart J2 against the real agent
// service, the agentOverseer port, and an App over a copy of the demo session
// with no broadcast (SC-002).
func TestAgentJ2PreparesContentInOneStep(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	tools := newAgentToolsForTest(t, fixture)

	read := tools.call(t, "get_session_overview", &agentv1.GetSessionOverviewRequest{})
	require.False(t, read.IsError(), "%v", read.Error)
	overview, ok := read.Result.(*agentv1.SessionOverview)
	require.True(t, ok)
	basedOn := overview.GetRevisions().GetAuthoringRevision()

	// 1. One step adds the terminal, its menu, the device, and its commands.
	applied := tools.call(t, "apply_authoring_changes", j2Step(t, basedOn))
	require.False(t, applied.IsError(), "%v", applied.Error)
	result, ok := applied.Result.(*agentv1.AuthoringChangeResult)
	require.True(t, ok)
	require.True(t, result.GetOutcome().GetApplied())
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, result.GetOutcome().GetConfirmation(),
		"preparing content outside a broadcast asks nothing")
	require.Equal(t, basedOn+1, result.GetRevisions().GetAuthoringRevision(), "one step is one save")

	session := fixture.overseer.Snapshot().Session
	terminal := terminalForSessionState(session, "t_med")
	require.NotNil(t, terminal)
	items := 0
	var unlock *domain.ContentNode
	var walk func(node *domain.ContentNode)
	walk = func(node *domain.ContentNode) {
		for index := range node.Children {
			items++
			if node.Children[index].ID == "n_med_unlock" {
				unlock = &node.Children[index]
			}
			walk(&node.Children[index])
		}
	}
	walk(&terminal.Root)
	require.GreaterOrEqual(t, items, 10, "SC-002: at least ten menu items")
	var cabinet *domain.FacilityDevice
	for index := range session.Facility.Devices {
		if session.Facility.Devices[index].ID == "med-cabinet" {
			cabinet = &session.Facility.Devices[index]
		}
	}
	require.NotNil(t, cabinet)
	require.Len(t, cabinet.Transitions, 2, "SC-002: one device with two transitions")
	require.NotNil(t, unlock)
	require.Equal(t, []domain.FacilityTransitionRequest{{DeviceID: "med-cabinet", TransitionID: "unlock"}},
		unlock.StateChange.FacilityAction.Transitions.Transitions, "SC-002: a command runs a transition")

	check := fixture.app.CheckSession()
	require.True(t, check.OK)
	require.Empty(t, check.Problems, "SC-002: the check reports zero problems")

	published := sessionStateEventsOf(t, fixture.events)
	require.Equal(t, &AuthoringChangeAttribution{
		Actor: domain.FacilityChangeActorAgent, Label: "Медотсек", PreviousAuthoringRevision: basedOn, AuthoringRevision: basedOn + 1,
	}, published[len(published)-1].AuthoringChange, "the Overseer receives one undo step labelled as Claude's")

	// 2. preview_terminal is the Overseer's «Предпросмотр».
	current := fixture.overseer.Snapshot()
	previewed := tools.call(t, "preview_terminal", &agentv1.PreviewTerminalRequest{
		TerminalId: "t_med", BasedOnAuthoringRevision: current.AuthoringRevision,
	})
	require.False(t, previewed.IsError(), "%v", previewed.Error)
	presentation := presentationResultToPrivate(fixture.app.DescribePresentation(PresentationPayload{
		ExpectedAuthoringRevision: current.AuthoringRevision,
	}))
	var want *privatev1.TerminalPresentation
	for _, terminal := range presentation.GetTerminals() {
		if terminal.GetTerminalId() == "t_med" {
			want = terminal
		}
	}
	require.NotNil(t, want)
	require.Empty(t, cmp.Diff(want, previewed.Result.(*agentv1.PreviewTerminalResult).GetCurrent(), protocmp.Transform()))

	// 3. A transition to a state that does not exist changes nothing.
	invalid := &agentv1.ApplyAuthoringChangesRequest{
		BasedOnAuthoringRevision: current.AuthoringRevision, Label: "Шкаф",
		Changes: []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_PutDevice{PutDevice: &agentv1.PutDevice{
			Device: &persistencev1.FacilityDevice{
				Id: "med-cabinet", Name: "Аптечный шкаф", Kind: persistencev1.FacilityDeviceKind_FACILITY_DEVICE_KIND_CUSTOM,
				CustomKind: new("cabinet"), InitialStateId: "locked",
				States: []*persistencev1.FacilityDeviceState{{Id: "locked", Name: "Заперт"}, {Id: "unlocked", Name: "Открыт"}},
				Transitions: []*persistencev1.FacilityDeviceTransition{
					{Id: "unlock", Name: "Открыть", SourceStateId: "locked", DestinationStateId: "missing"},
					{Id: "lock", Name: "Закрыть", SourceStateId: "unlocked", DestinationStateId: "locked"},
				},
			},
		}}}},
	}
	refused := tools.call(t, "apply_authoring_changes", invalid)
	require.True(t, refused.IsError())
	require.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, refused.Error.GetCode())
	require.NotEmpty(t, refused.Error.GetIssues())
	require.Contains(t, refused.Error.GetIssues()[0].GetMessage(), "Смотритель отклонит сессию: ")
	require.Equal(t, current.SessionRevision, fixture.overseer.Snapshot().SessionRevision, "an invalid step saves nothing")

	// 4. After the GM edits a node, a step from the older reading is stale.
	edited := domain.CloneSession(*current.Session)
	terminalForSessionState(&edited, "t_med").Root.Children[0].Name = "ЖУРНАЛ ГЛАВНОГО ВРАЧА"
	saved := fixture.app.SaveAuthoring(AuthoringSavePayload{
		Session: &edited, ExpectedAuthoringRevision: current.AuthoringRevision, CorrelationID: "overseer-edit",
	})
	require.True(t, saved.OK, "SaveAuthoring() = %#v", saved)
	stale := tools.call(t, "apply_authoring_changes", &agentv1.ApplyAuthoringChangesRequest{
		BasedOnAuthoringRevision: current.AuthoringRevision, Label: "Журнал",
		Changes: []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_PutTerminal{PutTerminal: &agentv1.PutTerminal{
			Terminal: &agentv1.TerminalSettings{Id: "t_med", Name: "Медотсек", HackLevel: 1},
		}}}},
	})
	require.True(t, stale.IsError())
	require.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, stale.Error.GetCode())
	require.Contains(t, stale.Error.GetMessage(), strconv.FormatUint(saved.AuthoringRevision, 10))
	require.Len(t, stale.Error.GetIssues(), 1)
	require.Equal(t, "n_med_log", stale.Error.GetIssues()[0].GetNodeId(), "the refusal names the node the GM changed")
	require.Equal(t, saved.AuthoringRevision, fixture.overseer.Snapshot().AuthoringRevision)
}

// A step on a session saved before feature 043 writes only what it changes
// and keeps the fields the application does not know (FR-059).
func TestAgentStepOnAPreFeatureSessionSavesOnlyTheChangedItem(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixtureFor(t, "internal/session/testdata/pre-agent-session.json", "vault81-players.json")
	tools := newAgentToolsForTest(t, fixture)
	original, ok := fixture.fileSystem.File(agentFixtureSessionPath)
	require.True(t, ok)
	before, err := domain.DecodeSession(original)
	require.NoError(t, err)
	snapshot := fixture.overseer.Snapshot()
	gate := terminalForSessionState(snapshot.Session, "t81_gate")
	logNode, err := sessionservice.ContentNodeToProto(gate.Root.Children[0])
	require.NoError(t, err)
	logNode.GetEntry().Description = "Смена приняла пост в 07:00."

	applied := tools.call(t, "apply_authoring_changes", &agentv1.ApplyAuthoringChangesRequest{
		BasedOnAuthoringRevision: snapshot.AuthoringRevision, Label: "Журнал",
		Changes: []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_PutNode{PutNode: &agentv1.PutNode{
			TerminalId: "t81_gate", Node: logNode,
		}}}},
	})

	require.False(t, applied.IsError(), "%v", applied.Error)
	written, ok := fixture.fileSystem.File(agentFixtureSessionPath)
	require.True(t, ok)
	after, err := domain.DecodeSession(written)
	require.NoError(t, err)
	want := domain.CloneSession(before)
	terminalForSessionState(&want, "t81_gate").Root.Children[0].Description = "Смена приняла пост в 07:00."
	wantEncoded, err := domain.EncodeSession(want)
	require.NoError(t, err)
	require.Equal(t, string(wantEncoded), string(written), "the file differs from the original only in the edited entry")
	for _, unknown := range []string{`"campaignNotes"`, `"legacyTheme": "amber"`, `"legacyColor": "green"`, `"legacyColor": "red"`, `"maintenanceLog"`} {
		require.Contains(t, string(written), unknown, "unknown fields stay")
	}
	require.Equal(t, 1, after.Version)
}

func TestAgentActivityEventKeepsTheSafeIdentifiers(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		event controlservice.AuditEvent
		want  agent.ActivityEvent
	}{
		"a command request": {
			event: controlservice.AuditEvent{
				Name: "command.request_received", Outcome: "accepted", Decision: "approve", Reason: "none",
				SessionID: "ls-1", Role: domain.PlayerRoleActive, RequestID: "r-1", BroadcastID: "b-1",
				TerminalID: "t-1", CommandID: "n-cmd", Mode: "state-change", PuzzleID: "p-1",
			},
			want: agent.ActivityEvent{
				Name: "command.request_received", Mode: "state-change", Outcome: "accepted", Decision: "approve",
				Reason: "none", Revision: 9, BroadcastID: "b-1", SessionID: "ls-1", TerminalID: "t-1", NodeID: "n-cmd",
				RequestID: "r-1", PuzzleID: "p-1",
			},
		},
		"a navigation names its node and the character who acted": {
			event: controlservice.AuditEvent{
				Name: "player.action.request", Outcome: "received", SessionID: "ls-1", CharacterID: "c-1", BroadcastID: "b-1",
				TerminalID: "t-1", NodeID: "n-entry", Mode: "navigation-entry",
			},
			want: agent.ActivityEvent{
				Name: "player.action.request", Mode: "navigation-entry", Outcome: "received", Revision: 9,
				BroadcastID: "b-1", SessionID: "ls-1", CharacterID: "c-1", TerminalID: "t-1", NodeID: "n-entry",
			},
		},
		"facility facts fill what the event leaves empty": {
			event: controlservice.AuditEvent{
				Name: "facility.failure", Outcome: "fault-blocked", RequestID: "r-2",
				Facility: &controlservice.FacilityAuditFacts{
					BroadcastID: "b-1", TerminalID: "t-2", EntryID: "n-blocked", DeviceIDs: []string{"door"},
				},
			},
			want: agent.ActivityEvent{
				Name: "facility.failure", Outcome: "fault-blocked", Revision: 9, BroadcastID: "b-1",
				TerminalID: "t-2", NodeID: "n-blocked", RequestID: "r-2",
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, agentActivityEvent(tc.event, 9))
		})
	}
}

func TestAgentOverseerForwardsActivityOnlyWhileBound(t *testing.T) {
	t.Parallel()
	events := []controlservice.AuditEvent{{Name: "player.connected", BroadcastID: "b-1"}, {Name: "hack.started"}}
	overseer := newAgentOverseer()
	overseer.observeActivity(events, 1)

	receiver := &recordingStateReceiver{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{AgentStateObserver: overseer, ActivityObserver: overseer})
	overseer.bind(app, receiver)
	t.Cleanup(overseer.stop)
	app.recordAuditEvents(events, 2)
	overseer.stop()
	app.recordAuditEvents(events, 3)

	got := receiver.activities()
	require.Len(t, got, 2, "only the events between bind and stop arrive")
	assert.Equal(t, "player.connected", got[0].Name)
	assert.Equal(t, "hack.started", got[1].Name)
	assert.Equal(t, uint64(2), got[1].Revision)
}

// joinAgentFixturePlayer connects a player who takes the first character of
// the running broadcast and returns its connection and logical session.
func joinAgentFixturePlayer(t *testing.T, fixture agentOverseerFixture, name string) (domain.ConnectionID, domain.LogicalSessionID) {
	t.Helper()
	state := fixture.coordination.Snapshot()
	require.NotNil(t, state.Broadcast, "a broadcast runs")
	connection := domain.ConnectionID("agent-" + name)
	session := fixture.coordination.CreateSession(connection)
	selected := fixture.coordination.SelectCharacter(controlservice.CharacterSelection{
		ConnectionID: connection, SessionID: session.SessionID, RequestID: "select-" + name,
		BroadcastID: state.Broadcast.ID, CharacterID: state.Roster[0].ID,
	})
	require.True(t, selected.Accepted, "SelectCharacter() = %#v", selected)
	if fixture.coordination.Snapshot().Broadcast.ControllerSessionID == nil {
		require.True(t, fixture.app.SetActiveController(string(session.SessionID)).OK)
	}
	return connection, session.SessionID
}

// playerNavigate dispatches one navigation of the player on the active
// terminal.
func playerNavigate(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID, requestID, action, nodeID string) domain.ActionResult {
	t.Helper()
	state := fixture.coordination.Snapshot()
	return fixture.coordination.DispatchPlayerAction(connection, domain.RuntimeCommand{
		RequestID: requestID, BroadcastID: state.Broadcast.ID, TerminalID: *state.Broadcast.ActiveTerminalID,
		Kind: domain.RuntimeCommandNavigate, Action: action, NodeID: nodeID,
	})
}

func TestAgentSituationShowsWhatThePlayersSeeWithoutTheHackingAnswer(t *testing.T) {
	t.Parallel()
	fixture, tools := newAgentServiceFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	_, sessionID := joinAgentFixturePlayer(t, fixture, "hacker")
	fixture.activate(t, "t_demo_hack_1")

	view := fixture.overseer.PlayView()
	status := fixture.app.GetRuntimeStatus()
	require.NotNil(t, status.HackState, "the greenhouse terminal starts a puzzle")
	assert.Equal(t, "t_demo_hack_1", view.TerminalID)
	assert.Equal(t, &agent.HackView{
		Level: status.HackState.Level, AttemptsMax: status.HackState.AttemptsMax, AttemptsLeft: status.HackState.AttemptsLeft,
	}, view.Hack, "the view keeps only the counters")

	read := tools.call(t, "get_situation", &agentv1.GetSituationRequest{})
	require.False(t, read.IsError(), "%v", read.Error)
	situation := read.Result.(*agentv1.GameSituation)
	assert.Equal(t, "t_demo_hack_1", situation.GetActiveTerminalId())
	assert.Equal(t, string(sessionID), situation.GetController().GetLogicalSessionId())
	assert.Equal(t, agentv1.HackingStage_HACKING_STAGE_IN_PROGRESS, situation.GetHacking().GetStage())
	assert.Equal(t, fixture.overseer.Snapshot().PuzzleID, situation.GetHacking().GetPuzzleId())
	encoded, err := protojson.Marshal(situation)
	require.NoError(t, err)
	words := 0
	for _, column := range status.HackState.Columns {
		for _, word := range column.Words {
			text := column.Text[word.Start : word.Start+word.Length]
			assert.NotContains(t, string(encoded), text, "a candidate word must never reach Claude")
			words++
		}
	}
	require.NotZero(t, words, "the puzzle shows candidate words to the players")
}

// awaitTask polls task id every millisecond until it is no longer working
// and returns it with the time it was first seen finished.
func awaitTask(t *testing.T, service *agent.Service, id string, limit time.Duration) (agent.Task, time.Time) {
	t.Helper()
	ticker := time.NewTicker(time.Millisecond)
	t.Cleanup(ticker.Stop)
	deadline := time.Now().Add(limit)
	for {
		task, err := service.Operations().Get(id)
		require.NoError(t, err)
		if task.Status != agent.TaskWorking {
			return task, time.Now()
		}
		require.True(t, time.Now().Before(deadline), "task %s is still working after %s", id, limit)
		<-ticker.C
	}
}

// startAgentWait starts wait_for_game_event as a client with tasks.
func startAgentWait(t *testing.T, tools agentToolsForTest, request *agentv1.WaitForGameEventRequest) agent.Task {
	t.Helper()
	arguments, err := protojson.Marshal(request)
	require.NoError(t, err)
	result, err := tools.service.CallTool(t.Context(), agent.ToolCall{
		Tool: "wait_for_game_event", Arguments: arguments, Capabilities: agent.Capabilities{Tasks: true},
	})
	require.NoError(t, err)
	require.NotNil(t, result.Task, "the wait runs as a task")
	return *result.Task
}

// j3Requests is how many player requests TestAgentJ3WatchesTheGame measures
// (SC-004 asks for at least 20).
const j3Requests = 25

// TestAgentJ3WatchesTheGame is quickstart J3 against the real agent service,
// the agentOverseer port, and an App over production session, player
// configuration, live, and coordination services with the demo session. A
// controller requests «Открыть выход и подать сигнал» j3Requests times, and
// each request ends a DECISION_NEEDED wait. The test measures the delay from
// the player's request to the finished wait (SC-004: 2 s for 95 %, 5 s for
// all).
func TestAgentJ3WatchesTheGame(t *testing.T) {
	fixture, tools := newAgentServiceFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	connection, sessionID := joinAgentFixturePlayer(t, fixture, "controller")
	fixture.activate(t, "t_demo1")
	require.True(t, playerNavigate(t, fixture, connection, "j3-enter", "enter", "n_folder_actions").Accepted)

	// 2. The situation matches the Overseer and the player screen.
	read := tools.call(t, "get_situation", &agentv1.GetSituationRequest{})
	require.False(t, read.IsError(), "%v", read.Error)
	situation := read.Result.(*agentv1.GameSituation)
	coordination := fixture.app.GetRuntimeStatus().CoordinationState
	live, _, ok := fixture.coordination.CurrentLiveForSession(sessionID)
	require.True(t, ok)
	assert.True(t, situation.GetBroadcastRunning())
	assert.Equal(t, *coordination.Broadcast.ActiveTerminalID, situation.GetActiveTerminalId())
	assert.Equal(t, live.TerminalName, situation.GetActiveTerminalName())
	assert.Equal(t, []string{"ПРОТОКОЛ ВЫХОДА"}, situation.GetMenuPath(), "the player's screen is %v", live.Nav)
	assert.Equal(t, string(*coordination.Broadcast.ControllerSessionID), situation.GetController().GetLogicalSessionId())
	assert.Equal(t, coordination.Roster[0].Name, situation.GetController().GetCharacterName())
	assert.Equal(t, agentv1.HackingStage_HACKING_STAGE_NONE, situation.GetHacking().GetStage())
	assert.NotZero(t, situation.GetLastSequence(), "the player's actions are in the history")
	assert.Len(t, situation.GetDevices(), len(fixture.overseer.Snapshot().Session.Facility.Devices))

	// 3. Each request ends a wait with the request, its text, and its effects.
	delays := make([]time.Duration, 0, j3Requests)
	for attempt := range j3Requests {
		wait := startAgentWait(t, tools, &agentv1.WaitForGameEventRequest{
			Kinds: []agentv1.GameEventKind{agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED},
		})
		playerRequestID := fmt.Sprintf("j3-open-%d", attempt)
		requested := time.Now()
		result := playerNavigate(t, fixture, connection, playerRequestID, "command", "n_cmd_open_evacuation")
		require.True(t, result.Accepted, "request %d = %#v", attempt, result)
		task, finished := awaitTask(t, tools.service, wait.ID, 10*time.Second)
		delays = append(delays, finished.Sub(requested))

		require.Equal(t, agent.TaskCompleted, task.Status)
		event := task.Result.Result.(*agentv1.GameEventResult)
		assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED, event.GetKind())
		require.Len(t, event.GetSituation().GetPending(), 1)
		pending := event.GetSituation().GetPending()[0]
		requestID := fixture.coordination.Snapshot().PendingCommandExecution.RequestID
		assert.Equal(t, requestID, pending.GetCommandExecution().GetRequestId(), "the wait reports the request the GM sees")
		assert.Equal(t, "Открыть гермодверь и включить сигнал последней эвакуации?",
			pending.GetCommandExecution().GetConfirmationText())
		assert.Contains(t, pending.GetEffects().GetOnApprove(), "Гермодверь Убежища 76: Заперта → Открыта")
		assert.Contains(t, pending.GetEffects().GetOnReject(), "Устройства не изменятся")

		// The GM rejects it, and the player returns to the folder.
		rejected := fixture.app.ResolveCommandExecution(CommandExecutionDecisionPayload{
			RequestID: requestID, Decision: domain.CommandExecutionReject,
		})
		require.True(t, rejected.OK, "ResolveCommandExecution() = %#v", rejected)
		require.True(t, playerNavigate(t, fixture, connection, playerRequestID+"-back", "back", "").Accepted)
		if live, _, _ := fixture.coordination.CurrentLiveForSession(sessionID); !slices.Contains(live.Nav.Path, "n_folder_actions") {
			require.True(t, playerNavigate(t, fixture, connection, playerRequestID+"-enter", "enter", "n_folder_actions").Accepted)
		}
	}
	sorted := slices.Sorted(slices.Values(delays))
	p95 := sorted[(len(sorted)*95+99)/100-1]
	worst := sorted[len(sorted)-1]
	t.Logf("SC-004 over %d requests: p50 %s, p95 %s, max %s", len(sorted), sorted[len(sorted)/2], p95, worst)
	assert.LessOrEqual(t, p95, 2*time.Second, "SC-004: 95 %% within 2 s")
	assert.LessOrEqual(t, worst, 5*time.Second, "SC-004: all within 5 s")

	// 4. A cancelled wait ends cancelled, and nothing in the game changes.
	before := fixture.overseer.Snapshot().Revisions()
	cancelled := startAgentWait(t, tools, &agentv1.WaitForGameEventRequest{})
	require.NoError(t, tools.service.Operations().Cancel(cancelled.ID))
	task, _ := awaitTask(t, tools.service, cancelled.ID, time.Second)
	assert.Equal(t, agent.TaskCancelled, task.Status)
	assert.Empty(t, cmp.Diff(before, fixture.overseer.Snapshot().Revisions(), protocmp.Transform()))

	// The history saw every request and decision.
	page := tools.call(t, "list_player_actions", &agentv1.ListPlayerActionsRequest{PageSize: 200})
	requests, decisions := 0, 0
	for _, action := range page.Result.(*agentv1.PlayerActionPage).GetActions() {
		switch action.GetKind() {
		case agentv1.PlayerActionKind_PLAYER_ACTION_KIND_COMMAND_REQUESTED:
			requests++
			assert.Equal(t, "Открыть выход и подать сигнал", action.GetNodeName())
		case agentv1.PlayerActionKind_PLAYER_ACTION_KIND_COMMAND_DECIDED:
			decisions++
		}
	}
	assert.Equal(t, j3Requests, requests)
	assert.Equal(t, j3Requests, decisions)
}

// agentCardRecorder is a card sink that keeps the last published cards.
type agentCardRecorder struct {
	mu    sync.Mutex
	cards []agent.Card
}

func (recorder *agentCardRecorder) PublishCards(cards []agent.Card) {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	recorder.cards = slices.Clone(cards)
}

func (recorder *agentCardRecorder) shown() []agent.Card {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	return slices.Clone(recorder.cards)
}

// newAgentCardFixture is the demo fixture with a running broadcast, a
// controller on «Терминал смотрителя — Убежище 76», and an agent service
// whose confirmations for clients without dialogs go to Overseer cards.
// T206 (contracts/agent-tools.md § Order of a confirmed call, step 1;
// FR-017): during a broadcast, deleting the terminal players see is refused
// at once with the Overseer's reason, so the GM is never asked to confirm a
// step App would refuse.
func TestAgentDeletingTheActiveTerminalIsRefusedBeforeAsking(t *testing.T) {
	fixture, tools := newAgentServiceFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	fixture.activate(t, "t_demo1")
	snapshot := fixture.overseer.Snapshot()
	require.Equal(t, []string{"t_demo1"}, snapshot.RuntimeTerminals, "the snapshot names the terminal the broadcast keeps")

	arguments, err := protojson.Marshal(&agentv1.ApplyAuthoringChangesRequest{
		BasedOnAuthoringRevision: snapshot.AuthoringRevision, Label: "Удаление",
		Changes: []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_DeleteTerminal{
			DeleteTerminal: &agentv1.DeleteTerminal{TerminalId: "t_demo1"},
		}}},
	})
	require.NoError(t, err)
	result, err := tools.service.CallTool(t.Context(), agent.ToolCall{
		Tool: "apply_authoring_changes", Arguments: arguments, Capabilities: agent.Capabilities{ElicitationForm: true},
	})
	require.NoError(t, err)

	require.NotNil(t, result.Complete, "nothing is asked")
	require.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, result.Complete.Error.GetCode())
	issues := result.Complete.Error.GetIssues()
	require.Len(t, issues, 2, "every problem of the step (FR-017)")
	assert.Equal(t, "t_demo1", issues[0].GetTerminalId())
	assert.Contains(t, issues[0].GetMessage(), "АКТИВНЫЙ ИЛИ СОХРАНЁННЫЙ ТЕРМИНАЛ НЕЛЬЗЯ УДАЛИТЬ")
	// T229: in the Overseer's words, naming t_demo2's return command that
	// would lose its target.
	assert.Equal(t, "t_demo1", issues[1].GetTerminalId())
	assert.Contains(t, issues[1].GetMessage(), "ТЕРМИНАЛ ИСПОЛЬЗУЕТСЯ КОМАНДАМИ ПЕРЕХОДА: ")
	assert.Equal(t, snapshot.AuthoringRevision, fixture.overseer.Snapshot().AuthoringRevision, "nothing is saved")
}

func newAgentCardFixture(t *testing.T) (agentOverseerFixture, agentToolsForTest, *agentCardRecorder, domain.ConnectionID) {
	t.Helper()
	cards := &agentCardRecorder{}
	fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Cards = cards })
	require.True(t, fixture.app.StartBroadcast().OK)
	connection, _ := joinAgentFixturePlayer(t, fixture, "controller")
	fixture.activate(t, "t_demo1")
	require.True(t, playerNavigate(t, fixture, connection, "j4-enter", "enter", "n_folder_actions").Accepted)
	return fixture, tools, cards, connection
}

// askOnCard calls perform_live_action as a client with long operations and
// no dialogs, and returns the confirmation's task and card.
func askOnCard(t *testing.T, tools agentToolsForTest, cards *agentCardRecorder, request *agentv1.PerformLiveActionRequest) (agent.Task, agent.Card) {
	t.Helper()
	arguments, err := protojson.Marshal(request)
	require.NoError(t, err)
	result, err := tools.service.CallTool(t.Context(), agent.ToolCall{
		Tool: "perform_live_action", Arguments: arguments, Capabilities: agent.Capabilities{Tasks: true},
	})
	require.NoError(t, err)
	require.NotNil(t, result.Task, "the confirmation waits on an Overseer card: %#v", result.Complete)
	shown := cards.shown()
	require.Len(t, shown, 1, "one card per confirmation")
	return *result.Task, shown[0]
}

// requestEvacuation has the controller ask to open the exit and sound the
// alarm, and returns the request the GM sees.
func requestEvacuation(t *testing.T, fixture agentOverseerFixture, connection domain.ConnectionID, requestID string) string {
	t.Helper()
	require.True(t, playerNavigate(t, fixture, connection, requestID, "command", "n_cmd_open_evacuation").Accepted)
	pending := fixture.coordination.Snapshot().PendingCommandExecution
	require.NotNil(t, pending, "the request waits for the GM")
	return pending.RequestID
}

func decideRequest(requestID string, decision agentv1.RequestDecision) *agentv1.PerformLiveActionRequest {
	return &agentv1.PerformLiveActionRequest{Action: &agentv1.PerformLiveActionRequest_DecidePlayerRequest{
		DecidePlayerRequest: &agentv1.DecidePlayerRequest{RequestId: requestID, Decision: decision},
	}}
}

func deviceStateForAgentTest(t *testing.T, fixture agentOverseerFixture, deviceID string) string {
	t.Helper()
	session := fixture.overseer.Snapshot().Session
	require.NotNil(t, session)
	for _, device := range session.Facility.Devices {
		if device.ID == deviceID {
			return device.CurrentStateID
		}
	}
	t.Fatalf("device %q is not in the session", deviceID)
	return ""
}

// TestAgentLiveOverseerDecisionWithdrawsClaudesConfirmation covers Scenario
// 4.4 and FR-037: the GM approves the player's request in the Overseer while
// Claude's confirmation of the same request waits on a card. The request
// applies once, and Claude's confirmation ends WITHDRAWN with nothing of its
// own applied.
func TestAgentLiveOverseerDecisionWithdrawsClaudesConfirmation(t *testing.T) {
	fixture, tools, cards, connection := newAgentCardFixture(t)
	requestID := requestEvacuation(t, fixture, connection, "j4-withdraw")
	_, card := askOnCard(t, tools, cards, decideRequest(requestID, agentv1.RequestDecision_REQUEST_DECISION_APPROVE))
	before := fixture.overseer.Snapshot().FacilityRevision()

	approved := fixture.app.ResolveCommandExecution(CommandExecutionDecisionPayload{
		RequestID: requestID, Decision: domain.CommandExecutionApprove,
	})
	require.True(t, approved.OK, "the Overseer's decision = %#v", approved)

	// Only the App's own state delivery can withdraw, and it publishes the
	// cards right after the decision.
	assert.Eventually(t, func() bool { return len(cards.shown()) == 0 }, 5*time.Second, 10*time.Millisecond,
		"the withdrawn card disappears")
	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)
	assert.False(t, ok, "a late «Подтвердить» decides nothing")
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome)
	assert.Equal(t, before+1, fixture.overseer.Snapshot().FacilityRevision(), "the request applied once")
	assert.Equal(t, "open", deviceStateForAgentTest(t, fixture, "vault-door-main"))
}

func activateTerminalAction(terminalID string) *agentv1.PerformLiveActionRequest {
	return &agentv1.PerformLiveActionRequest{Action: &agentv1.PerformLiveActionRequest_ActivateTerminal{
		ActivateTerminal: &agentv1.ActivateTerminal{TerminalId: terminalID},
	}}
}

// clearTerminalAction clears the players' screen, keeping an unfinished hack.
func clearTerminalAction() *agentv1.PerformLiveActionRequest {
	return &agentv1.PerformLiveActionRequest{Action: &agentv1.PerformLiveActionRequest_ClearTerminal{
		ClearTerminal: &agentv1.ClearTerminal{OnExistingProgress: agentv1.ProgressChoice_PROGRESS_CHOICE_PRESERVE},
	}}
}

// activeTerminalOf returns the terminal the players see, or "".
func activeTerminalOf(t *testing.T, fixture agentOverseerFixture) string {
	t.Helper()
	broadcast := fixture.coordination.Snapshot().Broadcast
	require.NotNil(t, broadcast, "a broadcast runs")
	if broadcast.ActiveTerminalID == nil {
		return ""
	}
	return *broadcast.ActiveTerminalID
}

// TestAgentTerminalChangeNamesTheRequestItCancels covers FR-034 and US4/AC1
// on the real App: the controller's command request waits for the GM when
// Claude asks to show another terminal. Showing it cancels the request, so
// the card names it, and once the GM confirms, it no longer waits.
func TestAgentTerminalChangeNamesTheRequestItCancels(t *testing.T) {
	t.Parallel()
	fixture, tools, cards, connection := newAgentCardFixture(t)
	requestEvacuation(t, fixture, connection, "t194-request")
	command := fixture.coordination.Snapshot().PendingCommandExecution.CommandName

	task, card := askOnCard(t, tools, cards, activateTerminalAction("t_demo2"))

	assert.Contains(t, card.Description.GetEffects(), "Запрос игрока «"+command+"»: ждёт решения → отменён")
	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)
	require.True(t, ok)
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
	confirmed, err := tools.service.Operations().Get(task.ID)
	require.NoError(t, err)
	assert.True(t, confirmed.Result.Result.(*agentv1.LiveActionResult).GetOutcome().GetApplied())
	assert.Equal(t, "t_demo2", activeTerminalOf(t, fixture))
	assert.Nil(t, fixture.coordination.Snapshot().PendingCommandExecution, "the request no longer waits")
}

// laterRequestCancelled is the line of every terminal change and broadcast
// end that a player request still waiting when the GM confirms is cancelled.
const laterRequestCancelled = "Запрос игрока, который будет ждать решения в момент подтверждения: отменится"

// TestAgentRequestArrivingLeavesClaudesTerminalChangeWaiting covers FR-029,
// FR-034, and US4/AC1 on the real App: Claude's activation waits on an
// Overseer card when the controller sends a command request. The request
// changes neither the broadcast nor the terminal the players see, so the
// card keeps waiting. It says that a request still waiting when the GM
// confirms is cancelled, and once the GM confirms, the request is.
func TestAgentRequestArrivingLeavesClaudesTerminalChangeWaiting(t *testing.T) {
	t.Parallel()
	fixture, tools, cards, connection := newAgentCardFixture(t)
	task, card := askOnCard(t, tools, cards, activateTerminalAction("t_demo2"))
	assert.Contains(t, card.Description.GetEffects(), laterRequestCancelled)
	for _, line := range card.Description.GetEffects() {
		require.NotContains(t, line, "Запрос игрока «", "no request waits yet")
	}

	requestEvacuation(t, fixture, connection, "t194-arrives")
	fixture.deliveries.await(t, fixture.coordination.Snapshot().Revision)

	require.Len(t, cards.shown(), 1, "the request leaves the card waiting")
	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)
	require.True(t, ok)
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
	confirmed, err := tools.service.Operations().Get(task.ID)
	require.NoError(t, err)
	require.Equal(t, agent.TaskCompleted, confirmed.Status)
	assert.True(t, confirmed.Result.Result.(*agentv1.LiveActionResult).GetOutcome().GetApplied())
	assert.Equal(t, "t_demo2", activeTerminalOf(t, fixture))
	assert.Nil(t, fixture.coordination.Snapshot().PendingCommandExecution, "the request is cancelled, as the card said")
}

// TestAgentTerminalChangeWithoutAProgressChoiceIsRefusedBeforeAsking covers
// FR-036 and FR-034 on the real App: the players see a terminal whose hack
// is in progress, and the controller's command request waits for the GM.
// Showing another terminal or clearing the screen without
// on_existing_progress would cancel the request and drop the «НАЗАД» route
// and then stop at the hack, so Claude's call is refused at once: no card is
// shown, the request still waits, and the players keep their terminal and
// route.
func TestAgentTerminalChangeWithoutAProgressChoiceIsRefusedBeforeAsking(t *testing.T) {
	t.Parallel()
	changes := map[string]*agentv1.PerformLiveActionRequest{
		"activation": activateTerminalAction("t_demo1"),
		"clear": {Action: &agentv1.PerformLiveActionRequest_ClearTerminal{
			ClearTerminal: &agentv1.ClearTerminal{},
		}},
	}
	for name, request := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cards := &agentCardRecorder{}
			fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Cards = cards })
			require.True(t, fixture.app.StartBroadcast().OK)
			connection, _ := joinAgentFixturePlayer(t, fixture, "controller")
			fixture.activate(t, "t_demo2")
			hacking := fixture.overseer.Snapshot()
			require.NotEmpty(t, hacking.PuzzleID, "the players see a hacked terminal")
			require.Equal(t, agent.PuzzleInProgress, hacking.PuzzleStage)
			require.NotEmpty(t, hacking.ReturnRoute, "«НАЗАД» returns to the group's first terminal")
			require.True(t, playerNavigate(t, fixture, connection, "progress-request", "command", "n2_cmd_trace").Accepted)
			waiting := fixture.coordination.Snapshot().PendingCommandExecution
			require.NotNil(t, waiting, "the request waits for the GM")
			arguments, err := protojson.Marshal(request)
			require.NoError(t, err)

			result, err := tools.service.CallTool(t.Context(), agent.ToolCall{
				Tool: "perform_live_action", Arguments: arguments, Capabilities: agent.Capabilities{Tasks: true},
			})

			require.NoError(t, err)
			require.NotNil(t, result.Complete, "the GM is never asked")
			require.NotNil(t, result.Complete.Error)
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, result.Complete.Error.GetCode())
			assert.Contains(t, result.Complete.Error.GetMessage(), "Ничего не изменено")
			assert.Contains(t, result.Complete.Error.GetMessage(), "PROGRESS_CHOICE_PRESERVE")
			assert.Empty(t, cards.shown(), "no card is shown")
			state := fixture.coordination.Snapshot()
			require.NotNil(t, state.PendingCommandExecution, "the request still waits")
			assert.Equal(t, waiting.RequestID, state.PendingCommandExecution.RequestID)
			assert.Nil(t, state.PendingSwitch, "nothing asks about the hack")
			assert.Equal(t, "t_demo2", activeTerminalOf(t, fixture))
			assert.Equal(t, hacking.ReturnRoute, fixture.overseer.Snapshot().ReturnRoute, "the players keep their «НАЗАД»")
		})
	}
}

// TestAgentTerminalChangeNamesAReturnByItsTerminal covers FR-034 on the real
// App: the players start on the second terminal of a group, and «НАЗАД» at
// its root asks the GM to return them to the first, along the group's order,
// which names no command. Clearing the screen cancels that request, so the
// card names it as a return to that terminal, and once the GM confirms, it
// no longer waits.
func TestAgentTerminalChangeNamesAReturnByItsTerminal(t *testing.T) {
	t.Parallel()
	cards := &agentCardRecorder{}
	fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Cards = cards })
	require.True(t, fixture.app.StartBroadcast().OK)
	connection, _ := joinAgentFixturePlayer(t, fixture, "controller")
	fixture.activate(t, "t_demo2")
	require.True(t, playerNavigate(t, fixture, connection, "return-request", "back", "").Accepted)
	pending := fixture.coordination.Snapshot().PendingTerminalNavigation
	require.NotNil(t, pending, "the return waits for the GM")
	require.Equal(t, domain.TerminalNavigationReturn, pending.Direction)
	require.Empty(t, pending.CommandName, "a return along the group's order names no command")
	first := terminalForSessionState(fixture.sessions.Snapshot().Session, "t_demo1").Name

	_, card := askOnCard(t, tools, cards, clearTerminalAction())

	assert.Contains(t, card.Description.GetEffects(), "Возврат «НАЗАД» к терминалу «"+first+"»: ждёт решения → отменён")
	for _, line := range card.Description.GetEffects() {
		assert.NotContains(t, line, "«»", "every effect names what it is about")
	}
	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)
	require.True(t, ok)
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
	assert.Empty(t, activeTerminalOf(t, fixture))
	assert.Nil(t, fixture.coordination.Snapshot().PendingTerminalNavigation, "the return no longer waits")
}

// T205 (FR-031, Edge Case «Claude connects in the middle of a broadcast»)
// on the real App: a «НАЗАД» return that waits for the GM ends at once a
// wait that catches up from before it, under the request ID the GM decides,
// and the history records the GM's decision.
func TestAgentCatchUpWaitSeesAWaitingReturn(t *testing.T) {
	t.Parallel()
	fixture, tools := newAgentServiceFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	connection, _ := joinAgentFixturePlayer(t, fixture, "controller")
	fixture.activate(t, "t_demo2")
	read := tools.call(t, "list_player_actions", &agentv1.ListPlayerActionsRequest{}).Result.(*agentv1.PlayerActionPage)
	cursor, broadcast := read.GetNextAfterSequence(), read.GetBroadcastId()

	require.True(t, playerNavigate(t, fixture, connection, "return-request", "back", "").Accepted)
	pending := fixture.coordination.Snapshot().PendingTerminalNavigation
	require.NotNil(t, pending, "the return waits for the GM")
	require.Equal(t, domain.TerminalNavigationReturn, pending.Direction)

	task := startAgentWait(t, tools, &agentv1.WaitForGameEventRequest{
		Kinds:         []agentv1.GameEventKind{agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED},
		AfterSequence: &cursor, BroadcastId: &broadcast,
	})
	done, _ := awaitTask(t, tools.service, task.ID, time.Second)
	require.Equal(t, agent.TaskCompleted, done.Status, "the waiting return ends the catch-up wait at once")
	assert.Equal(t, agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED,
		done.Result.Result.(*agentv1.GameEventResult).GetKind())

	rejected := fixture.app.ResolveTerminalNavigation(TerminalNavigationDecisionPayload{
		RequestID: pending.RequestID, Decision: domain.TerminalNavigationReject,
	})
	require.True(t, rejected.OK, "ResolveTerminalNavigation() = %#v", rejected)
	require.Eventually(t, func() bool {
		page := tools.call(t, "list_player_actions", &agentv1.ListPlayerActionsRequest{AfterSequence: cursor, BroadcastId: &broadcast})
		var kinds []agentv1.PlayerActionKind
		for _, action := range page.Result.(*agentv1.PlayerActionPage).GetActions() {
			if action.GetRequestId() == pending.RequestID {
				kinds = append(kinds, action.GetKind())
			}
		}
		return slices.Equal(kinds, []agentv1.PlayerActionKind{
			agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_REQUESTED,
			agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_DECIDED,
		})
	}, time.Second, time.Millisecond, "the history holds the return and its decision under the GM's request ID")
}

// nextFallbackNameForAgentTest is the name the coordinator gives the next
// player who connects: the first «PLAYER n» nobody goes by.
func nextFallbackNameForAgentTest(fixture agentOverseerFixture) string {
	used := make(map[string]bool)
	for _, session := range fixture.coordination.Snapshot().Sessions {
		used[session.FallbackName] = true
	}
	for number := 1; ; number++ {
		if name := fmt.Sprintf("PLAYER %d", number); !used[name] {
			return name
		}
	}
}

// TestAgentRenameWithdrawnWhenTheNameIsTaken covers FR-036 and FR-037 on the
// real App: Claude's rename of the controller waits on an Overseer card while
// another player comes to go by the same name, a new player who gets it as
// the coordinator's next fallback name, or one another client renames. The
// coordinator would refuse the rename, so the card is withdrawn and the
// controller keeps their name.
func TestAgentRenameWithdrawnWhenTheNameIsTaken(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		// name is the name Claude asks for; take gives it to another player.
		name func(fixture agentOverseerFixture) string
		take func(t *testing.T, fixture agentOverseerFixture, name string)
	}{
		"a new player gets the name": {
			name: nextFallbackNameForAgentTest,
			take: func(t *testing.T, fixture agentOverseerFixture, name string) {
				joined := fixture.coordination.CreateSession("agent-latecomer")
				require.Equal(t, name, sessionNameForAgentTest(t, fixture, joined.SessionID), "the newcomer goes by the name Claude asked for")
			},
		},
		"another client's rename takes it": {
			name: func(agentOverseerFixture) string { return "Сторож" },
			take: func(t *testing.T, fixture agentOverseerFixture, name string) {
				observer := fixture.coordination.CreateSession("agent-observer")
				fixture.deliveries.await(t, fixture.coordination.Snapshot().Revision)
				renamed := fixture.app.RenameLogicalSession(LogicalSessionRenamePayload{SessionID: observer.SessionID, FallbackName: name})
				require.True(t, renamed.OK, "RenameLogicalSession() = %#v", renamed)
			},
		},
	}
	for label, tt := range tests {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			fixture, tools, cards, _ := newAgentCardFixture(t)
			controller := *fixture.coordination.Snapshot().Broadcast.ControllerSessionID
			before := sessionNameForAgentTest(t, fixture, controller)
			name := tt.name(fixture)
			task, card := askOnCard(t, tools, cards, renameAction(controller, name))

			tt.take(t, fixture, name)
			fixture.deliveries.await(t, fixture.coordination.Snapshot().Revision)

			assert.Empty(t, cards.shown(), "the withdrawn card disappears")
			outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)
			assert.False(t, ok, "a late «Подтвердить» decides nothing")
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome)
			withdrawn, err := tools.service.Operations().Get(task.ID)
			require.NoError(t, err)
			require.Equal(t, agent.TaskCompleted, withdrawn.Status)
			result := withdrawn.Result.Result.(*agentv1.LiveActionResult).GetOutcome()
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, result.GetConfirmation())
			assert.False(t, result.GetApplied())
			assert.Equal(t, before, sessionNameForAgentTest(t, fixture, controller), "the controller keeps their name")
		})
	}
}

// sessionNameForAgentTest returns the fallback name of the logical session id.
func sessionNameForAgentTest(t *testing.T, fixture agentOverseerFixture, id domain.LogicalSessionID) string {
	t.Helper()
	sessions := fixture.coordination.Snapshot().Sessions
	index := slices.IndexFunc(sessions, func(session domain.MasterSessionEntry) bool { return session.ID == id })
	require.NotEqual(t, -1, index, "session %q is in the coordination state", id)
	return sessions[index].FallbackName
}

// TestAgentTerminalClearNamesTheLostReturnRoute covers FR-034 on the real
// App: the players start on the second terminal of a group, so «НАЗАД»
// returns them to the first. Clearing the screen drops that route, so the
// card names it, and once the GM confirms, «НАЗАД» returns nowhere.
func TestAgentTerminalClearNamesTheLostReturnRoute(t *testing.T) {
	t.Parallel()
	cards := &agentCardRecorder{}
	fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Cards = cards })
	require.True(t, fixture.app.StartBroadcast().OK)
	fixture.activate(t, "t_demo2")
	require.Equal(t, []string{"t_demo1"}, fixture.overseer.Snapshot().ReturnRoute, "«НАЗАД» returns to the group's first terminal")
	first := terminalForSessionState(fixture.sessions.Snapshot().Session, "t_demo1").Name

	_, card := askOnCard(t, tools, cards, clearTerminalAction())

	assert.Contains(t, card.Description.GetEffects(), "Возврат «НАЗАД»: к терминалу «"+first+"» → нет")
	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)
	require.True(t, ok)
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
	assert.Empty(t, activeTerminalOf(t, fixture))
	assert.Empty(t, fixture.overseer.Snapshot().ReturnRoute, "«НАЗАД» returns nowhere")
}

// TestAgentLiveOverseerAndClaudeRacingOnOneRequestApplyOnce covers the
// same race run concurrently, under task test:race: whichever decision
// wins applies, the other changes nothing, and nothing applies twice.
func TestAgentLiveOverseerAndClaudeRacingOnOneRequestApplyOnce(t *testing.T) {
	fixture, tools, cards, connection := newAgentCardFixture(t)
	const rounds = 20
	for round := range rounds {
		requestID := requestEvacuation(t, fixture, connection, fmt.Sprintf("j4-race-%d", round))
		devices := len(fixture.coordination.Snapshot().PendingCommandExecution.FacilityAction.TransitionRequests)
		task, card := askOnCard(t, tools, cards, decideRequest(requestID, agentv1.RequestDecision_REQUEST_DECISION_REJECT))
		lastSequence := latestFacilityChange(fixture)

		var overseerOK bool
		var race sync.WaitGroup
		race.Go(func() {
			result := fixture.app.ResolveCommandExecution(CommandExecutionDecisionPayload{
				RequestID: requestID, Decision: domain.CommandExecutionReject,
			})
			// A decision on a request that is no longer current still answers
			// OK; its facility result says the decision did not apply.
			overseerOK = result.OK && (result.FacilityResult == nil ||
				!slices.Contains([]domain.FacilityFailureCode{
					domain.FacilityFailureDuplicate, domain.FacilityFailureStaleRevision, domain.FacilityFailureRuntimeContextEnded,
				}, result.FacilityResult.Failure))
		})
		race.Go(func() {
			tools.service.DecideConfirmation(context.Background(), card.ConfirmationID, agent.DecisionConfirm)
		})
		race.Wait()
		// When the Overseer's decision won, only the App's delivery of the
		// state after it withdraws Claude's confirmation, on the delivery
		// goroutine.
		fixture.deliveries.await(t, fixture.coordination.Snapshot().Revision)

		completed, err := tools.service.Operations().Get(task.ID)
		require.NoError(t, err)
		require.Equal(t, agent.TaskCompleted, completed.Status, "round %d", round)
		outcome := completed.Result.Result.(*agentv1.LiveActionResult).GetOutcome()
		require.NotEqual(t, overseerOK, outcome.GetApplied(),
			"round %d: exactly one decision applies (Overseer %t, Claude %s)", round, overseerOK, outcome.GetConfirmation())
		if overseerOK {
			require.Contains(t, []agentv1.ConfirmationOutcome{
				agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN,
				agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE,
				agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED,
			}, outcome.GetConfirmation(), "round %d: Claude's confirmation ends without applying", round)
		}
		var added int
		for _, change := range fixture.app.GetRuntimeStatus().CoordinationState.FacilityChanges {
			if change.Sequence > lastSequence {
				added++
				require.NotNil(t, change.PlayerRefusal, "round %d", round)
				require.Equal(t, domain.FacilityChangeRefusalDeclined, change.PlayerRefusal.Reason)
			}
		}
		require.Equal(t, devices, added, "round %d: one declined entry per device, never two", round)
		require.Empty(t, cards.shown())
		require.Nil(t, fixture.coordination.Snapshot().PendingCommandExecution)

		require.True(t, playerNavigate(t, fixture, connection, fmt.Sprintf("j4-race-%d-back", round), "back", "").Accepted)
		controller := *fixture.coordination.Snapshot().Broadcast.ControllerSessionID
		if live, _, _ := fixture.coordination.CurrentLiveForSession(controller); !slices.Contains(live.Nav.Path, "n_folder_actions") {
			require.True(t, playerNavigate(t, fixture, connection, fmt.Sprintf("j4-race-%d-enter", round), "enter", "n_folder_actions").Accepted)
		}
	}
	assert.Equal(t, "sealed", deviceStateForAgentTest(t, fixture, "vault-door-main"), "only rejections ran")
}

// latestFacilityChange returns the newest feed sequence, or zero.
func latestFacilityChange(fixture agentOverseerFixture) uint64 {
	var latest uint64
	for _, change := range fixture.app.GetRuntimeStatus().CoordinationState.FacilityChanges {
		latest = max(latest, change.Sequence)
	}
	return latest
}

// TestAgentLiveDeviceActionSurvivesControllerNavigation covers FR-029 and
// the edge case of a controller who keeps playing while Claude's device
// action waits: navigation and entries leave it valid, the GM's
// «Подтвердить» applies it once, and the device feed names Claude.
func TestAgentLiveDeviceActionSurvivesControllerNavigation(t *testing.T) {
	fixture, tools, cards, connection := newAgentCardFixture(t)
	before := fixture.overseer.Snapshot()
	task, card := askOnCard(t, tools, cards, &agentv1.PerformLiveActionRequest{
		Action: &agentv1.PerformLiveActionRequest_RunDeviceTransition{RunDeviceTransition: &agentv1.RunDeviceTransition{
			DeviceId: "evacuation-alarm", TransitionId: "sound-evacuation", BasedOnFacilityRevision: before.FacilityRevision(),
		}},
	})
	assert.Contains(t, card.Description.GetEffects(), "Сигнал эвакуации: Тишина → Эвакуация")

	for step := range 4 {
		action, node := "back", ""
		if step%2 == 1 {
			action, node = "enter", "n_folder_actions"
		}
		require.True(t, playerNavigate(t, fixture, connection, fmt.Sprintf("j4-nav-%d", step), action, node).Accepted)
		// A move changes nothing the agent's guards watch, so the App
		// delivers no state for it; a player who joins makes the App deliver
		// the state after the move.
		fixture.coordination.CreateSession(domain.ConnectionID(fmt.Sprintf("agent-latecomer-%d", step)))
		fixture.deliveries.await(t, fixture.coordination.Snapshot().Revision)
	}
	require.Greater(t, fixture.overseer.Snapshot().CoordinationRevision(), before.CoordinationRevision())
	require.Len(t, cards.shown(), 1, "navigation leaves the card waiting")

	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)

	require.True(t, ok)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
	after := fixture.overseer.Snapshot()
	assert.Equal(t, before.FacilityRevision()+1, after.FacilityRevision(), "the action applied once")
	assert.Equal(t, "evacuation", deviceStateForAgentTest(t, fixture, "evacuation-alarm"))
	feed := fixture.app.GetRuntimeStatus().CoordinationState.FacilityChanges
	require.NotEmpty(t, feed)
	assert.Equal(t, "evacuation-alarm", feed[0].DeviceID)
	assert.Equal(t, domain.FacilityChangeActorAgent, feed[0].Actor, "the feed names Claude")
	completed, err := tools.service.Operations().Get(task.ID)
	require.NoError(t, err)
	assert.Equal(t, agent.TaskCompleted, completed.Status)
	assert.True(t, completed.Result.Result.(*agentv1.LiveActionResult).GetOutcome().GetApplied())
}

// agentConfirmationEvents returns the agent-confirmations events the App
// emitted, in order.
func agentConfirmationEvents(fixture agentOverseerFixture) []AgentConfirmationsEvent {
	var events []AgentConfirmationsEvent
	for _, record := range fixture.events.Records() {
		if event, ok := record.Payload.(AgentConfirmationsEvent); ok && record.Name == agentConfirmationsEvent {
			events = append(events, event)
		}
	}
	return events
}

// TestAgentJ4ConfirmsADeviceActionOnTheOverseerCard is quickstart J4 step 5
// on the server side: a client with long operations and no dialogs asks for
// a device transition during a broadcast. The App emits the «Claude просит
// подтвердить» card, the GM's «Подтвердить» through
// App.DecideAgentConfirmation applies it once, the card ends, and the device
// feed names Claude (FR-035, FR-058, SC-003).
func TestAgentJ4ConfirmsADeviceActionOnTheOverseerCard(t *testing.T) {
	cards := &agentCardSink{}
	fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Cards = cards })
	fixture.app.deps.AgentConfirmations = tools.service
	var waiting []int
	var waitingMu sync.Mutex
	cards.bind(fixture.app.publishAgentConfirmations, func(count int) {
		waitingMu.Lock()
		defer waitingMu.Unlock()
		waiting = append(waiting, count)
	})
	require.True(t, fixture.app.StartBroadcast().OK)
	joinAgentFixturePlayer(t, fixture, "controller")
	fixture.activate(t, "t_demo1")
	before := fixture.overseer.Snapshot()

	arguments, err := protojson.Marshal(&agentv1.PerformLiveActionRequest{
		Action: &agentv1.PerformLiveActionRequest_RunDeviceTransition{RunDeviceTransition: &agentv1.RunDeviceTransition{
			DeviceId: "evacuation-alarm", TransitionId: "sound-evacuation", BasedOnFacilityRevision: before.FacilityRevision(),
		}},
	})
	require.NoError(t, err)
	asked, err := tools.service.CallTool(t.Context(), agent.ToolCall{
		Tool: "perform_live_action", Arguments: arguments, Capabilities: agent.Capabilities{Tasks: true},
	})
	require.NoError(t, err)
	require.NotNil(t, asked.Task, "the call waits for the GM")
	assert.Equal(t, "Ожидает подтверждения мастера в Overseer", asked.Task.StatusMessage)
	assert.Equal(t, before.FacilityRevision(), fixture.overseer.Snapshot().FacilityRevision(), "nothing applies before the GM answers")

	shown := agentConfirmationEvents(fixture)
	require.Len(t, shown, 1)
	require.Len(t, shown[0].Cards, 1)
	card := shown[0].Cards[0]
	assert.Equal(t, "Claude просит подтвердить", card.Description.Title)
	assert.Equal(t, []string{
		"Выполнить переход «Подать сигнал эвакуации» устройства «Сигнал эвакуации»",
		"Сигнал эвакуации: Тишина → Эвакуация",
	}, card.Description.Effects[:2])

	decided := fixture.app.DecideAgentConfirmation(AgentConfirmationDecisionPayload{
		ConfirmationID: card.ConfirmationID, Decision: "confirm",
	})

	assert.Equal(t, AgentConfirmationDecisionResult{OK: true, Outcome: "confirmed"}, decided)
	assert.Equal(t, before.FacilityRevision()+1, fixture.overseer.Snapshot().FacilityRevision(), "applied exactly once")
	assert.Equal(t, "evacuation", deviceStateForAgentTest(t, fixture, "evacuation-alarm"))
	feed := fixture.app.GetRuntimeStatus().CoordinationState.FacilityChanges
	require.NotEmpty(t, feed)
	assert.Equal(t, "evacuation-alarm", feed[0].DeviceID)
	require.NotNil(t, feed[0].Transition)
	assert.Equal(t, domain.FacilityChangeActorAgent, feed[0].Actor, "the feed names Claude")
	events := agentConfirmationEvents(fixture)
	assert.Empty(t, events[len(events)-1].Cards, "the decided card ends")
	assert.Greater(t, events[len(events)-1].Revision, shown[0].Revision)
	waitingMu.Lock()
	assert.Equal(t, []int{1, 0}, waiting, "the panel counts the waiting card")
	waitingMu.Unlock()
	completed, err := tools.service.Operations().Get(asked.Task.ID)
	require.NoError(t, err)
	assert.Equal(t, agent.TaskCompleted, completed.Status)
	outcome := completed.Result.Result.(*agentv1.LiveActionResult).GetOutcome()
	assert.True(t, outcome.GetApplied())
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome.GetConfirmation())

	again := fixture.app.DecideAgentConfirmation(AgentConfirmationDecisionPayload{
		ConfirmationID: card.ConfirmationID, Decision: "confirm",
	})
	assert.Equal(t, AgentConfirmationDecisionResult{Outcome: "confirmed"}, again, "a second press changes nothing")
	assert.Equal(t, before.FacilityRevision()+1, fixture.overseer.Snapshot().FacilityRevision())
}

// j5Fixture is quickstart J5's world in a temporary folder on the real file
// system: an empty campaign group with its players.json, and the
// application's bundle and Application Support folders. An App over
// production services serves the registered tools through the agentOverseer
// port, as main composes them, with no session open. The overseer delivers
// the App's states to the agent service through deliveries.
type j5Fixture struct {
	app          *App
	sessions     *sessionservice.Service
	coordination *controlservice.Service
	overseer     *agentOverseer
	tools        agentToolsForTest
	deliveries   *agentDeliveryRecorder
	root         string
	playersPath  string
	sessionPath  string
	cardPath     string
}

func newJ5Fixture(t *testing.T) j5Fixture {
	t.Helper()
	root := t.TempDir()
	group := filepath.Join(root, "campaign", "groups", "g1")
	bundle := filepath.Join(root, "Fallout Terminal.app")
	support := filepath.Join(root, "Application Support", "com.vaulttec.fallout-terminal")
	handouts := filepath.Join(group, "preparation", "session-07", "handouts")
	for _, directory := range []string{filepath.Join(group, "characters"), handouts, bundle, support} {
		require.NoError(t, os.MkdirAll(directory, 0o700))
	}
	players, err := os.ReadFile("sessions/demo-players.json")
	require.NoError(t, err)
	playersPath := filepath.Join(group, "characters", "players.json")
	require.NoError(t, os.WriteFile(playersPath, players, 0o600))

	sessions := sessionservice.NewService(sessionservice.NewStorage(nil), &testutil.FakeDialog{}, sessionservice.Locations{
		DocumentsDefault: root, ApplicationSupport: support,
		BundledDemo: filepath.Join(bundle, "Contents", "Resources", "sessions", "demo.json"),
	})
	t.Cleanup(func() { shutdownSessionsForAppTest(t, sessions) })
	configs := playerconfigservice.NewService(playerconfigservice.NewStorage(nil), &testutil.FakeDialog{}, root)
	live := liveservice.New(nil, nil)
	router := &coordinationEffectRouter{}
	store := &sessionCommandStateStore{service: sessions}
	coordination := controlservice.New(controlservice.Config{
		Enqueue: router.Enqueue, Runtime: live, Terminals: live, TrustedHack: live, RosterStore: configs,
		CommandStateStore: store, FacilityStore: store, AuthoringStore: store, TerminalGroupStore: store,
		TerminalCatalog: sessions,
	})
	t.Cleanup(coordination.Shutdown)

	overseer := newAgentOverseer()
	service := agent.NewService(agent.Options{Overseer: overseer})
	t.Cleanup(service.Operations().ClearAll)
	manifest, err := playbooks.New("9.9.9")
	require.NoError(t, err)
	rules := agent.PathRules{Protected: []string{bundle, support}}
	require.NoError(t, registerAgentTools(service, overseer, manifest, "9.9.9", rules))
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, PlayerConfigs: configs, Coordination: coordination, CoordinationEvents: router,
		AgentStateObserver: overseer, ActivityObserver: overseer, Events: &recordingEventSink{recorder: &callRecorder{}},
	})
	router.Bind(nil, app)
	deliveries := &agentDeliveryRecorder{receiver: service}
	overseer.bind(app, deliveries)
	t.Cleanup(overseer.stop)
	return j5Fixture{
		app: app, sessions: sessions, coordination: coordination, overseer: overseer, tools: agentToolsForTest{service: service},
		deliveries: deliveries, root: root, playersPath: playersPath, sessionPath: filepath.Join(handouts, "terminal-medbay.json"),
		cardPath: filepath.Join(group, "preparation", "session-07", "terminal-medbay-run-card.md"),
	}
}

// confirm runs tool as a client with dialogs, answers its confirmation with
// decision, and returns the dialog message and the final result.
func (tools agentToolsForTest) confirm(t *testing.T, tool string, request proto.Message, decision agent.Decision) (string, agent.Complete) {
	t.Helper()
	arguments, err := protojson.Marshal(request)
	require.NoError(t, err)
	dialog := agent.Capabilities{ElicitationForm: true}
	first, err := tools.service.CallTool(t.Context(), agent.ToolCall{Tool: tool, Arguments: arguments, Capabilities: dialog})
	require.NoError(t, err)
	require.NotNil(t, first.InputRequired, "%s must ask the GM", tool)
	answered, err := tools.service.CallTool(t.Context(), agent.ToolCall{
		Tool: tool, Arguments: arguments, Capabilities: dialog,
		Continuation: &agent.Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: decision},
	})
	require.NoError(t, err)
	require.NotNil(t, answered.Complete)
	return first.InputRequired.Message, *answered.Complete
}

// j5Content is the content quickstart J5 fills the new session with: the
// medical-bay terminal and cabinet of J2, a fault that jams the cabinet, and
// a pair of transitions between the starter terminal and the medical bay.
func j5Content(t *testing.T, tools agentToolsForTest, overseer *agentOverseer) {
	t.Helper()
	step := j2Step(t, overseer.Snapshot().AuthoringRevision)
	// «Открыть» clears the jam, so it is the cabinet's recovery transition.
	step.Changes[0].GetPutDevice().GetDevice().GetTransitions()[0].Recovery = true
	step.Changes = append(step.Changes, &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutCondition{PutCondition: &agentv1.PutCondition{
		Condition: &persistencev1.DiagnosticCondition{
			Id: "cabinet-jammed", Name: "Замок шкафа заклинило",
			Category: persistencev1.DiagnosticConditionCategory_DIAGNOSTIC_CONDITION_CATEGORY_OFFLINE,
			Scope:    &persistencev1.DiagnosticCondition_Device{Device: &persistencev1.DiagnosticDeviceScope{DeviceId: "med-cabinet"}},
			Effects: []*persistencev1.DiagnosticEffect{{Effect: &persistencev1.DiagnosticEffect_CapabilityBlock{
				CapabilityBlock: &persistencev1.CapabilityBlockEffect{Capability: persistencev1.FacilityCapability_FACILITY_CAPABILITY_EXECUTE_COMMAND},
			}}},
			Recovery: []*persistencev1.DiagnosticRecoveryReference{{Recovery: &persistencev1.DiagnosticRecoveryReference_Transition{
				Transition: &persistencev1.FacilityTransitionRequest{DeviceId: "med-cabinet", TransitionId: "unlock"},
			}}},
		},
	}}})
	applied := tools.call(t, "apply_authoring_changes", step)
	require.False(t, applied.IsError(), "%v", applied.Error)

	// Joining the two terminals removes their own groups, so the GM confirms
	// it (rule D).
	_, grouped := tools.confirm(t, "replace_terminal_groups", &agentv1.ReplaceTerminalGroupsRequest{
		BasedOnSessionRevision: overseer.Snapshot().SessionRevision,
		TerminalGroups: []*persistencev1.TerminalGroup{{
			Id: "medbay-console", Name: "Пульт медотсека", TerminalIds: []string{"terminal-1", "t_med"},
		}},
	}, agent.DecisionConfirm)
	require.False(t, grouped.IsError(), "%v", grouped.Error)

	transition := func(terminalID, id, name, target string) *agentv1.AuthoringChange {
		persisted, err := sessionservice.ContentNodeToProto(domain.ContentNode{
			ID: id, Type: domain.NodeCommand, Name: name,
			TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: target},
		})
		require.NoError(t, err)
		return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutNode{PutNode: &agentv1.PutNode{
			TerminalId: terminalID, Node: persisted,
		}}}
	}
	linked := tools.call(t, "apply_authoring_changes", &agentv1.ApplyAuthoringChangesRequest{
		BasedOnAuthoringRevision: overseer.Snapshot().AuthoringRevision, Label: "Переходы медотсека",
		Changes: []*agentv1.AuthoringChange{
			transition("terminal-1", "n_to_med", "Открыть медотсек", "t_med"),
			transition("t_med", "n_med_back", "Вернуться к пульту", "terminal-1"),
		},
	})
	require.False(t, linked.IsError(), "%v", linked.Error)
}

// filesUnder lists the files under root, relative to it.
func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(root, path)
		files = append(files, relative)
		return err
	}))
	return files
}

// TestAgentJ5WritesTheHandoutPack is quickstart J5 against the real agent
// service, the agentOverseer port, and an App over production session,
// player-configuration, live, and coordination services on the real file
// system (User Story 5, SC-005).
func TestAgentJ5WritesTheHandoutPack(t *testing.T) {
	fixture := newJ5Fixture(t)
	tools := fixture.tools
	players, err := os.ReadFile(fixture.playersPath)
	require.NoError(t, err)

	// 1. Create the session at its target path, link the sibling
	// players.json, fill it, and write the pack with a header and notes.
	created := tools.call(t, "create_session", &agentv1.CreateSessionRequest{Path: fixture.sessionPath, Name: "Медотсек"})
	require.False(t, created.IsError(), "%v", created.Error)
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED,
		created.Result.(*agentv1.SessionFileResult).GetOutcome().GetConfirmation(), "no session was open and no file existed")
	linked := tools.call(t, "open_player_config", &agentv1.OpenPlayerConfigRequest{
		Path: fixture.playersPath, BasedOnAuthoringRevision: fixture.overseer.Snapshot().AuthoringRevision,
	})
	require.False(t, linked.IsError(), "%v", linked.Error)
	const reference = "../../../characters/players.json"
	require.Equal(t, reference, linked.Result.(*agentv1.PlayerConfigFileResult).GetReference())
	require.Len(t, linked.Result.(*agentv1.PlayerConfigFileResult).GetRoster(), 4)
	j5Content(t, tools, fixture.overseer)

	request := &agentv1.WriteHandoutPackRequest{
		RunCardPath:   new(fixture.cardPath),
		RunCardHeader: "---\ncampaign: g1\nsession: 7\nhandout: terminal-medbay\n---",
		RunCardNotes: []*agentv1.RunCardNote{
			{Title: "Последствия в мире", Markdown: "Если шкаф откроют силой, рейдеры Красного Каньона узнают о медотсеке."},
			{Markdown: "Секрет мастера: в шкафу нет антидота."},
		},
	}
	packed := tools.call(t, "write_handout_pack", request)
	require.False(t, packed.IsError(), "%v", packed.Error)
	pack := packed.Result.(*agentv1.HandoutPackResult)
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, pack.GetOutcome().GetConfirmation())
	require.Equal(t, reference, pack.GetPlayerConfigReference())
	require.Empty(t, pack.GetProblems())

	canonical := *fixture.sessions.Snapshot().Session
	sessionBytes, err := os.ReadFile(fixture.sessionPath)
	require.NoError(t, err)
	encoded, err := domain.EncodeSession(canonical)
	require.NoError(t, err)
	require.Equal(t, string(encoded), string(sessionBytes), "the session file is domain.EncodeSession of the canonical session")
	card, err := os.ReadFile(fixture.cardPath)
	require.NoError(t, err)
	wantCard := runcard.Render(runcard.Input{
		Session: canonical, Characters: 4, Header: request.GetRunCardHeader(),
		Notes: []runcard.Note{{Title: request.GetRunCardNotes()[0].GetTitle(), Markdown: request.GetRunCardNotes()[0].GetMarkdown()},
			{Markdown: request.GetRunCardNotes()[1].GetMarkdown()}},
	})
	require.Equal(t, string(wantCard), string(card))
	require.Equal(t, []*agentv1.WrittenFile{
		{Path: fixture.sessionPath, Kind: agentv1.WrittenFileKind_WRITTEN_FILE_KIND_SESSION, Bytes: uint64(len(sessionBytes))},
		{Path: fixture.cardPath, Kind: agentv1.WrittenFileKind_WRITTEN_FILE_KIND_RUN_CARD, Bytes: uint64(len(card))},
	}, slicesOfWrittenFiles(pack.GetFiles()))

	// The pack wrote only the run card: players.json is neither changed nor
	// copied, and no session copy exists anywhere.
	afterPlayers, err := os.ReadFile(fixture.playersPath)
	require.NoError(t, err)
	require.Equal(t, players, afterPlayers)
	require.ElementsMatch(t, []string{
		filepath.Join("campaign", "groups", "g1", "characters", "players.json"),
		filepath.Join("campaign", "groups", "g1", "preparation", "session-07", "handouts", "terminal-medbay.json"),
		filepath.Join("campaign", "groups", "g1", "preparation", "session-07", "terminal-medbay-run-card.md"),
	}, filesUnder(t, fixture.root))

	// The GM notes and header appear only in the card.
	for _, text := range []string{"campaign: g1", "рейдеры Красного Каньона", "нет антидота", "Последствия в мире"} {
		require.Contains(t, string(card), text)
		require.NotContains(t, string(sessionBytes), text, "GM text never reaches the session file")
	}

	// The run card covers every decision command, terminal transition,
	// device transition, and fault (SC-005).
	for _, want := range []string{
		"  - «Разблокировать аптечный шкаф» (`n_med_unlock`) — запрос: «Разблокировать аптечный шкаф?»; после одобрения: ",
		"  - «Заблокировать аптечный шкаф» (`n_med_lock`) — запрос: «Заблокировать аптечный шкаф?»; после одобрения: ",
		"  - «Открыть медотсек» (`n_to_med`) — запрос: переход на терминал «Терминал медотсека»",
		"  - «Вернуться к пульту» (`n_med_back`) — запрос: переход на терминал «Terminal 1»",
		"  - «Открыть медотсек» → «Терминал медотсека»; возврат: ",
		"  - «Вернуться к пульту» → «Terminal 1»; возврат: ",
		"  - «Открыть» (`unlock`): «Заперт» → «Открыт»; ",
		"  - «Закрыть» (`lock`): «Открыт» → «Заперт»; ",
		"- «Замок шкафа заклинило» (`cabinet-jammed`): блокирует выполнение команд на терминале «Терминал медотсека» (его меню связано с устройством «Аптечный шкаф»); восстановление: переход «Открыть» (`unlock`)",
		"- Player-config: `" + reference + "` — 4 персонажа\n",
	} {
		require.Contains(t, string(card), want)
	}

	// 2. Reopen the session in the application: it opens unchanged, with
	// its player configuration resolved.
	_, reopened := tools.confirm(t, "open_session", &agentv1.OpenSessionRequest{
		Path: fixture.sessionPath, BasedOnAuthoringRevision: fixture.overseer.Snapshot().AuthoringRevision,
	}, agent.DecisionConfirm)
	require.False(t, reopened.IsError(), "%v", reopened.Error)
	require.Equal(t, encoded, mustEncodeSessionForAgentTest(t, *fixture.sessions.Snapshot().Session), "the session reopens unchanged")
	afterOpen, err := os.ReadFile(fixture.sessionPath)
	require.NoError(t, err)
	require.Equal(t, sessionBytes, afterOpen)
	check := fixture.app.CheckSession()
	require.True(t, check.OK)
	require.Empty(t, check.Problems, "the player configuration resolves from the session's folder")
	require.Equal(t, fixture.playersPath, fixture.overseer.Snapshot().Coordination.PlayerConfig.FilePath)

	// 3. Repeating the pack asks to overwrite the run card, naming it; a
	// decline writes nothing.
	message, declined := tools.confirm(t, "write_handout_pack", request, agent.DecisionDecline)
	require.Contains(t, message, "Файл "+fixture.cardPath+" уже существует и будет перезаписан")
	require.False(t, declined.IsError())
	require.False(t, declined.Result.(*agentv1.HandoutPackResult).GetOutcome().GetApplied())
	unchanged, err := os.ReadFile(fixture.cardPath)
	require.NoError(t, err)
	require.Equal(t, card, unchanged)
	_, overwritten := tools.confirm(t, "write_handout_pack", request, agent.DecisionConfirm)
	require.False(t, overwritten.IsError(), "%v", overwritten.Error)
	require.True(t, overwritten.Result.(*agentv1.HandoutPackResult).GetFiles()[1].GetOverwritten())

	// 4. A session without a player configuration is refused, and nothing
	// is written.
	unlinkedPath := filepath.Join(filepath.Dir(fixture.sessionPath), "unlinked.json")
	unlinkedCard := filepath.Join(filepath.Dir(fixture.cardPath), "unlinked-run-card.md")
	_, unlinked := tools.confirm(t, "create_session", &agentv1.CreateSessionRequest{
		Path: unlinkedPath, BasedOnAuthoringRevision: fixture.overseer.Snapshot().AuthoringRevision,
	}, agent.DecisionConfirm)
	require.False(t, unlinked.IsError(), "%v", unlinked.Error)
	refused := tools.call(t, "write_handout_pack", &agentv1.WriteHandoutPackRequest{RunCardPath: new(unlinkedCard)})
	require.True(t, refused.IsError())
	require.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, refused.Error.GetCode())
	problems := refused.Result.(*agentv1.HandoutPackResult).GetProblems()
	require.NotEmpty(t, problems)
	require.Equal(t, agentv1.FindingKind_FINDING_KIND_PLAYER_CONFIG_MISSING, problems[0].GetKind())
	_, err = os.Stat(unlinkedCard)
	require.ErrorIs(t, err, os.ErrNotExist, "a refused pack writes no run card")
}

// TestAgentPackRightAfterOpeningAPreFeatureSession opens, through the real
// open path, a valid session file that is not formatted as the application
// writes it, as a session saved before feature 043 is, and writes the pack
// before any change. The file holds the open session, so the pack succeeds
// and leaves it untouched; a file that holds another session still fails
// (FR-041).
func TestAgentPackRightAfterOpeningAPreFeatureSession(t *testing.T) {
	fixture := newJ5Fixture(t)
	tools := fixture.tools
	folder := filepath.Dir(fixture.sessionPath)
	sessionPath := filepath.Join(folder, "vault81.json")
	original, err := os.ReadFile(filepath.Join("internal", "session", "testdata", "pre-agent-session.json"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(sessionPath, original, 0o600))
	players, err := os.ReadFile(fixture.playersPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(folder, "vault81-players.json"), players, 0o600))

	opened := tools.call(t, "open_session", &agentv1.OpenSessionRequest{Path: sessionPath})
	require.False(t, opened.IsError(), "%v", opened.Error)
	require.NotEqual(t, string(original), string(mustEncodeSessionForAgentTest(t, *fixture.sessions.Snapshot().Session)),
		"the file is not the application's encoding of the session it holds")

	cardPath := filepath.Join(folder, "vault81-run-card.md")
	packed := tools.call(t, "write_handout_pack", &agentv1.WriteHandoutPackRequest{RunCardPath: new(cardPath)})
	require.False(t, packed.IsError(), "%v", packed.Error)
	after, err := os.ReadFile(sessionPath)
	require.NoError(t, err)
	require.Equal(t, string(original), string(after), "the pack leaves the session file untouched")
	_, err = os.Stat(cardPath)
	require.NoError(t, err, "the run card is written")

	// A file that holds another session is not the open session saved.
	edited := strings.Replace(string(original), "Терминал проходной", "Терминал КПП", 1)
	require.NotEqual(t, string(original), edited)
	require.NoError(t, os.WriteFile(sessionPath, []byte(edited), 0o600))
	refused := tools.call(t, "write_handout_pack", &agentv1.WriteHandoutPackRequest{})
	require.True(t, refused.IsError())
	require.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_PERSISTENCE_FAILED, refused.Error.GetCode(), refused.Error.GetMessage())
}

func slicesOfWrittenFiles(files []*agentv1.WrittenFile) []*agentv1.WrittenFile {
	plain := make([]*agentv1.WrittenFile, 0, len(files))
	for _, file := range files {
		plain = append(plain, &agentv1.WrittenFile{
			Path: file.GetPath(), Kind: file.GetKind(), Bytes: file.GetBytes(), Overwritten: file.GetOverwritten(),
		})
	}
	return plain
}

func mustEncodeSessionForAgentTest(t *testing.T, session domain.Session) []byte {
	t.Helper()
	encoded, err := domain.EncodeSession(session)
	require.NoError(t, err)
	return encoded
}

func TestAgentOverseerFileMethodsBeforeBind(t *testing.T) {
	overseer := newAgentOverseer()

	assert.Equal(t, agent.SessionFile{Error: sessionServiceUnavailable}, overseer.OpenSessionAt(t.Context(), "/Campaigns/a.json", 0))
	assert.Equal(t, agent.SessionFile{Error: sessionServiceUnavailable}, overseer.CreateSessionAt(t.Context(), "/Campaigns/a.json", "", 0))
	assert.False(t, overseer.OpenPlayerConfigAt(t.Context(), "/Campaigns/p.json", 0).OK)
	assert.False(t, overseer.CreatePlayerConfigAt(t.Context(), "/Campaigns/p.json", "", 0).OK)
	_, err := overseer.SavedSession(t.Context())
	require.Error(t, err)
}

func TestAgentOverseerFileCommandsReportTheBroadcastRefusal(t *testing.T) {
	fixture := newAgentOverseerFixture(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	revision := fixture.overseer.Snapshot().AuthoringRevision

	for name, file := range map[string]agent.SessionFile{
		"open":   fixture.overseer.OpenSessionAt(t.Context(), agentFixtureSessionPath, revision),
		"create": fixture.overseer.CreateSessionAt(t.Context(), "/Campaigns/new.json", "", revision),
	} {
		assert.False(t, file.OK, name)
		assert.True(t, file.BroadcastRunning, name)
	}
	for name, file := range map[string]agent.PlayerConfigFile{
		"open":   fixture.overseer.OpenPlayerConfigAt(t.Context(), "/Campaigns/demo-players.json", revision),
		"create": fixture.overseer.CreatePlayerConfigAt(t.Context(), "/Campaigns/new-players.json", "", revision),
	} {
		assert.False(t, file.OK, name)
		assert.True(t, file.BroadcastRunning, name)
	}
	assert.Equal(t, agentFixtureSessionPath, fixture.sessions.Snapshot().Path, "the broadcast keeps its session")
}

// TestAgentOverseerFileCommandsReportAStaleRevision covers FR-036: a file
// command whose expected authoring revision is not the open session's is
// reported as Stale and changes nothing.
func TestAgentOverseerFileCommandsReportAStaleRevision(t *testing.T) {
	fixture := newAgentOverseerFixture(t)
	stale := fixture.overseer.Snapshot().AuthoringRevision - 1
	before := fixture.sessions.Snapshot()

	for name, file := range map[string]agent.SessionFile{
		"open":   fixture.overseer.OpenSessionAt(t.Context(), agentFixtureSessionPath, stale),
		"create": fixture.overseer.CreateSessionAt(t.Context(), "/Campaigns/new.json", "", stale),
	} {
		assert.Equal(t, agent.SessionFile{Error: pathCommandStale, Stale: true}, file, name)
	}
	for name, file := range map[string]agent.PlayerConfigFile{
		"open":   fixture.overseer.OpenPlayerConfigAt(t.Context(), "/Campaigns/demo-players.json", stale),
		"create": fixture.overseer.CreatePlayerConfigAt(t.Context(), "/Campaigns/new-players.json", "", stale),
	} {
		assert.False(t, file.OK, name)
		assert.True(t, file.Stale, name)
	}
	assert.Equal(t, before, fixture.sessions.Snapshot(), "the open session stays as it is")
	_, created := fixture.fileSystem.File("/Campaigns/new.json")
	assert.False(t, created, "no session file is written")
}

// TestAgentOverseerReadSessionAtVerifiesWithoutOpening covers FR-026 for
// open_session on the real App: the port reads and verifies a file with the
// decoding and verification App's open uses, refuses an invalid one with
// the reason App's open gives, and opens nothing, so the open session stays
// open whatever the answer.
func TestAgentOverseerReadSessionAtVerifiesWithoutOpening(t *testing.T) {
	fixture := newAgentOverseerFixture(t)
	demo, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	files := map[string][]byte{
		"/Campaigns/copy.json":      demo,
		"/Campaigns/broken.json":    []byte(`{"version":1,`),
		"/Campaigns/version-2.json": []byte(`{"version":2,"name":"bad","terminals":[]}`),
		"/Campaigns/contract.json":  []byte(`{"version":1,"name":"","terminals":[]}`),
	}
	for path, data := range files {
		fixture.fileSystem.SeedFile(path, data)
	}
	before := fixture.overseer.Snapshot()

	read := fixture.overseer.ReadSessionAt("/Campaigns/copy.json")

	assert.True(t, read.OK, "ReadSessionAt(valid) = %#v", read)
	assert.Equal(t, "/Campaigns/copy.json", read.Path)
	assert.Equal(t, before.Document, fixture.overseer.Snapshot().Document, "a valid file is not opened")
	for _, path := range []string{"/Campaigns/broken.json", "/Campaigns/version-2.json", "/Campaigns/contract.json", "/Campaigns/missing.json"} {
		refused := fixture.overseer.ReadSessionAt(path)

		assert.False(t, refused.OK, "ReadSessionAt(%s) = %#v", path, refused)
		opened := fixture.overseer.OpenSessionAt(t.Context(), path, fixture.overseer.Snapshot().AuthoringRevision)
		assert.False(t, opened.OK)
		assert.Equal(t, opened.Error, refused.Error, "%s is refused with the reason App's open gives", path)
	}
	after := fixture.overseer.Snapshot()
	assert.Equal(t, before.Document, after.Document, "the open session stays open")
	assert.Equal(t, before.AuthoringRevision, after.AuthoringRevision)
}

// TestAgentReplacedSessionRefusesTheOldWindowsSave covers FR-026: when
// Claude opens or creates a session, a save from the Overseer window that
// still holds the replaced session, based on its authoring revision, is
// refused and never reaches the new file.
func TestAgentReplacedSessionRefusesTheOldWindowsSave(t *testing.T) {
	const target = "/Campaigns/other.json"
	tests := map[string]func(agentOverseerFixture) agent.SessionFile{
		"open_session": func(fixture agentOverseerFixture) agent.SessionFile {
			return fixture.overseer.OpenSessionAt(t.Context(), target, fixture.overseer.Snapshot().AuthoringRevision)
		},
		"create_session": func(fixture agentOverseerFixture) agent.SessionFile {
			return fixture.overseer.CreateSessionAt(t.Context(), target, "", fixture.overseer.Snapshot().AuthoringRevision)
		},
	}
	for name, replace := range tests {
		t.Run(name, func(t *testing.T) {
			fixture := newAgentOverseerFixture(t)
			demo, err := os.ReadFile("sessions/demo.json")
			require.NoError(t, err)
			fixture.fileSystem.SeedFile(target, demo)
			window := fixture.sessions.Snapshot()

			replaced := replace(fixture)
			require.True(t, replaced.OK, "%s = %#v", name, replaced)
			require.NoError(t, fixture.sessions.WaitSaved(t.Context()))
			written, ok := fixture.fileSystem.File(target)
			require.True(t, ok)

			edit := domain.CloneSession(*window.Session)
			edit.Name = "Правка закрытой сессии"
			result := fixture.app.SaveAuthoring(AuthoringSavePayload{
				Session: &edit, ExpectedAuthoringRevision: window.AuthoringRevision, CorrelationID: "stale-window",
			})

			assert.False(t, result.OK, "SaveAuthoring() = %#v", result)
			assert.Equal(t, domain.FacilityFailureStaleRevision, result.Failure)
			require.NoError(t, fixture.sessions.WaitSaved(t.Context()))
			stored, ok := fixture.fileSystem.File(target)
			require.True(t, ok)
			assert.Equal(t, string(written), string(stored), "the new file is unchanged")
			assert.Equal(t, target, fixture.sessions.Snapshot().Path)
		})
	}
}

// openSessionCopyForAgentTest opens a copy of the fixture's session file
// through the agent's port and returns the snapshots before and after. The
// copies share their facility revision, which the test requires.
func openSessionCopyForAgentTest(t *testing.T, fixture agentOverseerFixture) (before, after agent.Snapshot) {
	t.Helper()
	const copyPath = "/Campaigns/demo-copy.json"
	require.NoError(t, fixture.sessions.WaitSaved(t.Context()))
	original, ok := fixture.fileSystem.File(agentFixtureSessionPath)
	require.True(t, ok)
	fixture.fileSystem.SeedFile(copyPath, original)
	before = fixture.overseer.Snapshot()

	opened := fixture.overseer.OpenSessionAt(t.Context(), copyPath, before.AuthoringRevision)

	require.True(t, opened.OK, "OpenSessionAt(copy) = %#v", opened)
	after = fixture.overseer.Snapshot()
	require.Equal(t, before.FacilityRevision(), after.FacilityRevision(), "the copies share the facility revision")
	require.NotEqual(t, before.Document, after.Document, "the copy is another document")
	return before, after
}

// T202 and the independent check of Phase 20 (FR-033) on the real App: the
// players' browsers already hold the output text of every command they can
// reach on the active terminal, so editing it during a broadcast changes
// what players hold now and waits for the GM.
func TestAgentCommandOutputPlayersHoldWaitsForTheGM(t *testing.T) {
	cards := &agentCardRecorder{}
	fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Cards = cards })
	require.True(t, fixture.app.StartBroadcast().OK)
	_, sessionID := joinAgentFixturePlayer(t, fixture, "controller")
	fixture.activate(t, "t_demo1")
	var commandText func(domain.ContentNode) (string, bool)
	commandText = func(node domain.ContentNode) (string, bool) {
		if node.ID == "n_cmd_ordinary_1" {
			return node.Text, true
		}
		for _, child := range node.Children {
			if text, ok := commandText(child); ok {
				return text, true
			}
		}
		return "", false
	}
	live, _, ok := fixture.coordination.CurrentLiveForSession(sessionID)
	require.True(t, ok)
	held, found := commandText(live.Tree)
	require.True(t, found, "the players' tree holds the command")
	require.NotEmpty(t, held, "and its output text, before anyone runs it")

	command := *findNodeForAgentTest(t, terminalForSessionState(fixture.sessions.Snapshot().Session, "t_demo1").Root, "n_cmd_ordinary_1")
	command.Text = "ТЕМПЕРАТУРА: −40°C"
	persisted, err := sessionservice.ContentNodeToProto(command)
	require.NoError(t, err)
	arguments, err := protojson.Marshal(&agentv1.ApplyAuthoringChangesRequest{
		BasedOnAuthoringRevision: fixture.overseer.Snapshot().AuthoringRevision, Label: "Датчики",
		Changes: []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_PutNode{PutNode: &agentv1.PutNode{
			TerminalId: "t_demo1", ParentId: "n_folder_actions", Node: persisted,
		}}}},
	})
	require.NoError(t, err)
	result, err := tools.service.CallTool(t.Context(), agent.ToolCall{
		Tool: "apply_authoring_changes", Arguments: arguments, Capabilities: agent.Capabilities{Tasks: true},
	})
	require.NoError(t, err)

	require.NotNil(t, result.Task, "the edit waits for the GM: %#v", result.Complete)
	require.Len(t, cards.shown(), 1)
	live, _, _ = fixture.coordination.CurrentLiveForSession(sessionID)
	still, _ := commandText(live.Tree)
	assert.Equal(t, held, still, "nothing reaches the players before the GM confirms")
}

// meddlingOverseer is the App's agentOverseer with the GM forcing the water
// purifier on the play card right after each player-request decision, as a
// GM can between two actions of Claude's batch.
type meddlingOverseer struct {
	*agentOverseer
	// meddled is the App's answer to the GM's change.
	meddled *domain.FacilityOperationResult
}

func (o meddlingOverseer) ResolveCommandExecution(
	ctx context.Context, requestID string, decision domain.CommandExecutionDecision,
) agent.LiveResult {
	result := o.agentOverseer.ResolveCommandExecution(ctx, requestID, decision)
	if result.Facility != nil {
		*o.meddled = o.boundApp().ForceFacilityDeviceState(FacilityDeviceForcePayload{
			DeviceID: "water-purifier-76", StateID: "service",
			ExpectedFacilityRevision: result.Facility.ResultingFacilityRevision, CorrelationID: "gm-meddles",
		})
	}
	return result
}

// The independent check of Phase 20 (FR-029, FR-036) on the real App: the GM
// changes the facility between the two actions of a confirmed batch, so the
// second, whose state that change moved on, does not apply; the approval
// stays applied, and the result is CONFIRMED with what applied.
func TestAgentBatchStopsWhenTheGMChangesTheFacilityBetweenItsActions(t *testing.T) {
	cards := &agentCardRecorder{}
	var tools agentToolsForTest
	deliveries := &agentDeliveryRecorder{}
	meddled := &domain.FacilityOperationResult{}
	fixture := buildAgentOverseerFixture(t, "sessions/demo.json", "demo-players.json", func(overseer *agentOverseer) agentStateReceiver {
		tools = newAgentToolsFor(t, meddlingOverseer{overseer, meddled}, func(options *agent.Options) { options.Cards = cards })
		deliveries.receiver = tools.service
		return deliveries
	})
	fixture.deliveries = deliveries
	require.True(t, fixture.app.StartBroadcast().OK)
	connection, _ := joinAgentFixturePlayer(t, fixture, "controller")
	fixture.activate(t, "t_demo1")
	require.True(t, playerNavigate(t, fixture, connection, "meddle-enter", "enter", "n_folder_actions").Accepted)
	requestID := requestEvacuation(t, fixture, connection, "meddle-open")

	task, card := askOnCard(t, tools, cards, &agentv1.PerformLiveActionRequest{
		Action: &agentv1.PerformLiveActionRequest_DecidePlayerRequest{DecidePlayerRequest: &agentv1.DecidePlayerRequest{
			RequestId: requestID, Decision: agentv1.RequestDecision_REQUEST_DECISION_APPROVE,
		}},
		Then: []*agentv1.LiveAction{{Action: &agentv1.LiveAction_ForceDeviceState{ForceDeviceState: &agentv1.ForceDeviceState{
			DeviceId: "security-turret", StateId: "tracking", BasedOnFacilityRevision: fixture.overseer.Snapshot().FacilityRevision(),
		}}}},
	})
	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)

	require.True(t, ok)
	require.True(t, meddled.OK && meddled.Changed, "the GM's change applied: %#v", *meddled)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome, "changes applied, so never STALE")
	done, _ := awaitTask(t, tools.service, task.ID, time.Second)
	result := done.Result.Result.(*agentv1.LiveActionResult)
	assert.False(t, result.GetOutcome().GetApplied())
	assert.Equal(t, uint32(1), result.GetAppliedActions())
	assert.Contains(t, result.GetOutcome().GetError().GetMessage(), "Действие 2 из 2")
	assert.NotContains(t, result.GetOutcome().GetEffects(), "Турель внешнего поста: Безопасный режим → Сопровождение",
		"the effects are those that applied")
	assert.Equal(t, "open", deviceStateForAgentTest(t, fixture, "vault-door-main"), "the approval stays applied")
	assert.Equal(t, "safe", deviceStateForAgentTest(t, fixture, "security-turret"), "the turret is not moved")
	assert.Equal(t, "service", deviceStateForAgentTest(t, fixture, "water-purifier-76"), "the GM's change applied")
}

// findNodeForAgentTest returns the node id below root.
func findNodeForAgentTest(t *testing.T, root domain.ContentNode, id string) *domain.ContentNode {
	t.Helper()
	if root.ID == id {
		return &root
	}
	for _, child := range root.Children {
		if node := findNodeForAgentTest(t, child, id); node != nil {
			return node
		}
	}
	return nil
}

// T203 (US4, quickstart J4 step 1) on the real App: «Одобри дверь и
// переведи турель в режим тревоги» is one confirmation, and «Подтвердить»
// applies both: the approval moves the facility on, and the turret's change
// still applies at the revision the approval reached.
func TestAgentBatchApprovesTheDoorAndMovesTheTurretInOneConfirmation(t *testing.T) {
	fixture, tools, cards, connection := newAgentCardFixture(t)
	requestID := requestEvacuation(t, fixture, connection, "batch-open")

	task, card := askOnCard(t, tools, cards, &agentv1.PerformLiveActionRequest{
		Action: &agentv1.PerformLiveActionRequest_DecidePlayerRequest{DecidePlayerRequest: &agentv1.DecidePlayerRequest{
			RequestId: requestID, Decision: agentv1.RequestDecision_REQUEST_DECISION_APPROVE,
		}},
		Then: []*agentv1.LiveAction{{Action: &agentv1.LiveAction_ForceDeviceState{ForceDeviceState: &agentv1.ForceDeviceState{
			DeviceId: "security-turret", StateId: "tracking", BasedOnFacilityRevision: fixture.overseer.Snapshot().FacilityRevision(),
		}}}},
	})
	effects := card.Description.GetEffects()
	assert.Contains(t, effects, "Гермодверь Убежища 76: Заперта → Открыта")
	assert.Contains(t, effects, "Турель внешнего поста: Безопасный режим → Сопровождение")

	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)

	require.True(t, ok)
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
	done, _ := awaitTask(t, tools.service, task.ID, time.Second)
	result := done.Result.Result.(*agentv1.LiveActionResult)
	require.True(t, result.GetOutcome().GetApplied(), "%v", result.GetOutcome().GetError())
	assert.Equal(t, uint32(2), result.GetAppliedActions())
	assert.Equal(t, "open", deviceStateForAgentTest(t, fixture, "vault-door-main"))
	assert.Equal(t, "tracking", deviceStateForAgentTest(t, fixture, "security-turret"))
}

// T214 (FR-034, US4) on the real App: «approve the request, then show the
// other terminal», in the order the contract recommends, is one consistent
// confirmation that applies in full. The terminal change is described after
// the approval, so it does not say it cancels the request.
func TestAgentBatchApprovesTheRequestThenShowsAnotherTerminal(t *testing.T) {
	fixture, tools, cards, connection := newAgentCardFixture(t)
	requestID := requestEvacuation(t, fixture, connection, "batch-show")

	task, card := askOnCard(t, tools, cards, &agentv1.PerformLiveActionRequest{
		Action: &agentv1.PerformLiveActionRequest_DecidePlayerRequest{DecidePlayerRequest: &agentv1.DecidePlayerRequest{
			RequestId: requestID, Decision: agentv1.RequestDecision_REQUEST_DECISION_APPROVE,
		}},
		Then: []*agentv1.LiveAction{{Action: &agentv1.LiveAction_ActivateTerminal{ActivateTerminal: &agentv1.ActivateTerminal{
			TerminalId: "t_demo2", OnExistingProgress: agentv1.ProgressChoice_PROGRESS_CHOICE_PRESERVE,
		}}}},
	})
	for _, line := range card.Description.GetEffects() {
		assert.NotContains(t, line, "ждёт решения → отменён", "the approval decides the request first")
	}

	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)

	require.True(t, ok)
	require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
	done, _ := awaitTask(t, tools.service, task.ID, time.Second)
	result := done.Result.Result.(*agentv1.LiveActionResult)
	require.True(t, result.GetOutcome().GetApplied(), "%v", result.GetOutcome().GetError())
	assert.Equal(t, uint32(2), result.GetAppliedActions())
	assert.Equal(t, "open", deviceStateForAgentTest(t, fixture, "vault-door-main"))
	assert.Equal(t, "t_demo2", activeTerminalOf(t, fixture))
}

// Code review (FR-034, FR-036) on the real App: a device change after a
// terminal change of the same batch is described with what the players will
// see on the terminal they are shown by then, and applies in full. Before,
// it was described on the terminal they left and stopped.
func TestAgentBatchDescribesADeviceChangeOnTheTerminalAnEarlierActionShows(t *testing.T) {
	const doorLine = "Игроки увидят: пункт «Открыть выход и подать сигнал» → «Выход уже открыт»"
	tests := map[string]struct {
		from, to string
		seen     bool
	}{
		"leaving the door's terminal": {to: "t_demo2", seen: false},
		"showing the door's terminal": {from: "t_demo2", to: "t_demo1", seen: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			fixture, tools, cards, _ := newAgentCardFixture(t)
			if tt.from != "" {
				fixture.activate(t, tt.from)
			}

			task, card := askOnCard(t, tools, cards, &agentv1.PerformLiveActionRequest{
				Action: &agentv1.PerformLiveActionRequest_ActivateTerminal{ActivateTerminal: &agentv1.ActivateTerminal{
					TerminalId: tt.to, OnExistingProgress: agentv1.ProgressChoice_PROGRESS_CHOICE_PRESERVE,
				}},
				Then: []*agentv1.LiveAction{{Action: &agentv1.LiveAction_ForceDeviceState{ForceDeviceState: &agentv1.ForceDeviceState{
					DeviceId: "vault-door-main", StateId: "open", BasedOnFacilityRevision: fixture.overseer.Snapshot().FacilityRevision(),
				}}}},
			})
			effects := card.Description.GetEffects()
			second := slices.IndexFunc(effects, func(line string) bool { return strings.HasPrefix(line, "Действие 2:") })
			require.Positive(t, second)
			assert.Equal(t, tt.seen, slices.Contains(effects[second:], doorLine), "action 2 on %s: %q", tt.to, effects[second:])

			outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)

			require.True(t, ok)
			require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
			done, _ := awaitTask(t, tools.service, task.ID, time.Second)
			result := done.Result.Result.(*agentv1.LiveActionResult)
			assert.True(t, result.GetOutcome().GetApplied(), "error: %v", result.GetOutcome().GetError())
			assert.Equal(t, uint32(2), result.GetAppliedActions())
			assert.Equal(t, tt.to, activeTerminalOf(t, fixture))
			assert.Equal(t, "open", deviceStateForAgentTest(t, fixture, "vault-door-main"))
		})
	}
}

// Third code review (FR-034, FR-036) on the real App: a later action is
// described and guarded on the players as the earlier ones leave them, as
// the coordinator changes them. Before, each of these stopped after its
// first action, or was refused before asking.
func TestAgentBatchChangesPlayersAsTheCoordinatorDoes(t *testing.T) {
	type players struct{ controller, newcomer domain.LogicalSessionID }
	tests := map[string]struct {
		// seated gives the newcomer a character first.
		seated bool
		batch  func(p players, character domain.CharacterID) *agentv1.PerformLiveActionRequest
		check  func(t *testing.T, state *domain.MasterCoordinationState, p players)
	}{
		"a character, then control, for a newcomer": {
			batch: func(p players, character domain.CharacterID) *agentv1.PerformLiveActionRequest {
				return &agentv1.PerformLiveActionRequest{
					Action: &agentv1.PerformLiveActionRequest_AssignCharacter{AssignCharacter: &agentv1.AssignCharacter{
						LogicalSessionId: string(p.newcomer), CharacterId: string(character),
					}},
					Then: []*agentv1.LiveAction{{Action: &agentv1.LiveAction_SetController{SetController: &agentv1.SetController{
						LogicalSessionId: string(p.newcomer),
					}}}},
				}
			},
			check: func(t *testing.T, state *domain.MasterCoordinationState, p players) {
				assert.Equal(t, p.newcomer, *state.Broadcast.ControllerSessionID)
			},
		},
		"control to the newcomer, then the former controller's character released": {
			seated: true,
			batch: func(p players, _ domain.CharacterID) *agentv1.PerformLiveActionRequest {
				return &agentv1.PerformLiveActionRequest{
					Action: &agentv1.PerformLiveActionRequest_SetController{SetController: &agentv1.SetController{
						LogicalSessionId: string(p.newcomer),
					}},
					Then: []*agentv1.LiveAction{{Action: &agentv1.LiveAction_ReleaseCharacter{ReleaseCharacter: &agentv1.ReleaseCharacter{
						LogicalSessionId: string(p.controller),
					}}}},
				}
			},
			check: func(t *testing.T, state *domain.MasterCoordinationState, p players) {
				assert.Equal(t, p.newcomer, *state.Broadcast.ControllerSessionID, "the release takes no control from the newcomer")
			},
		},
		"a rename, then control, for the newcomer": {
			seated: true,
			batch: func(p players, _ domain.CharacterID) *agentv1.PerformLiveActionRequest {
				return &agentv1.PerformLiveActionRequest{
					Action: &agentv1.PerformLiveActionRequest_RenameLogicalSession{RenameLogicalSession: &agentv1.RenameLogicalSession{
						LogicalSessionId: string(p.newcomer), FallbackName: "Гость шлюза",
					}},
					Then: []*agentv1.LiveAction{{Action: &agentv1.LiveAction_SetController{SetController: &agentv1.SetController{
						LogicalSessionId: string(p.newcomer),
					}}}},
				}
			},
			check: func(t *testing.T, state *domain.MasterCoordinationState, p players) {
				assert.Equal(t, p.newcomer, *state.Broadcast.ControllerSessionID)
			},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			fixture, tools, cards, _ := newAgentCardFixture(t)
			state := fixture.coordination.Snapshot()
			p := players{controller: *state.Broadcast.ControllerSessionID}
			p.newcomer = fixture.coordination.CreateSession(domain.ConnectionID("agent-newcomer")).SessionID
			character := state.Roster[1].ID
			if tt.seated {
				seated := fixture.app.AssignCharacter(AssignmentPayload{SessionID: p.newcomer, CharacterID: character})
				require.True(t, seated.OK, "AssignCharacter() = %#v", seated)
			}

			task, card := askOnCard(t, tools, cards, tt.batch(p, character))
			outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)

			require.True(t, ok)
			require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcome)
			done, _ := awaitTask(t, tools.service, task.ID, time.Second)
			result := done.Result.Result.(*agentv1.LiveActionResult)
			assert.True(t, result.GetOutcome().GetApplied(), "error: %v", result.GetOutcome().GetError())
			assert.Equal(t, uint32(2), result.GetAppliedActions())
			after := fixture.coordination.Snapshot()
			require.NotNil(t, after.Broadcast.ControllerSessionID)
			tt.check(t, after, p)
		})
	}
}

// T207 (FR-034, Edge Case «the confirmation describes the new view») on the
// real App: a device or scene reset names what players of the active
// terminal will see change, as forcing the same state does.
func TestAgentResetConfirmationDescribesWhatPlayersWillSee(t *testing.T) {
	resets := map[string]func(agent.Snapshot) *agentv1.PerformLiveActionRequest{
		"reset_device": func(snapshot agent.Snapshot) *agentv1.PerformLiveActionRequest {
			return &agentv1.PerformLiveActionRequest{Action: &agentv1.PerformLiveActionRequest_ResetDevice{ResetDevice: &agentv1.ResetDevice{
				DeviceId: "vault-door-main", BasedOnFacilityRevision: snapshot.FacilityRevision(),
			}}}
		},
		"reset_scene": func(snapshot agent.Snapshot) *agentv1.PerformLiveActionRequest {
			return &agentv1.PerformLiveActionRequest{Action: &agentv1.PerformLiveActionRequest_ResetScene{ResetScene: &agentv1.ResetScene{
				BasedOnSessionRevision: snapshot.SessionRevision, BasedOnFacilityRevision: snapshot.FacilityRevision(),
			}}}
		},
	}
	for name, reset := range resets {
		t.Run(name, func(t *testing.T) {
			fixture, tools, cards, _ := newAgentCardFixture(t)
			forced := fixture.app.ForceFacilityDeviceState(FacilityDeviceForcePayload{
				DeviceID: "vault-door-main", StateID: "open",
				ExpectedFacilityRevision: fixture.overseer.Snapshot().FacilityRevision(), CorrelationID: "open-door",
			})
			require.True(t, forced.OK, "ForceFacilityDeviceState() = %#v", forced)

			_, card := askOnCard(t, tools, cards, reset(fixture.overseer.Snapshot()))

			assert.Contains(t, card.Description.GetEffects(),
				"Игроки увидят: пункт «Выход уже открыт» → «Открыть выход и подать сигнал»")
		})
	}
}

// TestAgentDeviceConfirmationStaysOnItsDocument covers FR-029 for two copies
// of one session on the real App: Claude's device reset asked on one copy
// is withdrawn when the GM opens the other, although both have the same
// facility revision, and nothing reaches the copy.
func TestAgentDeviceConfirmationStaysOnItsDocument(t *testing.T) {
	cards := &agentCardRecorder{}
	fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Cards = cards })
	asked := fixture.overseer.Snapshot()
	require.NotZero(t, asked.Document, "an open session has a document")
	task, card := askOnCard(t, tools, cards, &agentv1.PerformLiveActionRequest{
		Action: &agentv1.PerformLiveActionRequest_ResetDevice{ResetDevice: &agentv1.ResetDevice{
			DeviceId: "evacuation-alarm", BasedOnFacilityRevision: asked.FacilityRevision(),
		}},
	})

	_, after := openSessionCopyForAgentTest(t, fixture)

	// Only the App's own state delivery can withdraw, and it publishes the
	// cards right after the copy opened.
	assert.Eventually(t, func() bool { return len(cards.shown()) == 0 }, 5*time.Second, 10*time.Millisecond,
		"the card of the other copy is withdrawn")
	outcome, ok := tools.service.DecideConfirmation(t.Context(), card.ConfirmationID, agent.DecisionConfirm)
	assert.False(t, ok, "a late «Подтвердить» decides nothing")
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome)
	assert.Equal(t, after.FacilityRevision(), fixture.overseer.Snapshot().FacilityRevision(), "nothing reaches the copy")
	withdrawn, err := tools.service.Operations().Get(task.ID)
	require.NoError(t, err)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN,
		withdrawn.Result.Result.(*agentv1.LiveActionResult).GetOutcome().GetConfirmation())
}

// TestAgentAppRefusesChangesDecidedOnAnotherDocument covers the moment
// between a guard's last check and App's lock: a document that opens there,
// for example from an Overseer file dialog that holds the lock meanwhile,
// makes App refuse the device, fault, scene, and group changes decided on
// the previous one as stale. Changes decided on the open document apply.
func TestAgentAppRefusesChangesDecidedOnAnotherDocument(t *testing.T) {
	fixture := newAgentOverseerFixture(t)
	before, after := openSessionCopyForAgentTest(t, fixture)
	initial := deviceStateForAgentTest(t, fixture, "evacuation-alarm")
	play := func(document uint64) agent.FacilityPlay {
		return agent.FacilityPlay{
			DeviceID: "evacuation-alarm", StateID: "evacuation", ConditionID: "door-offline", Active: true,
			ExpectedFacilityRevision: after.FacilityRevision(), CorrelationID: "t142-play", ExpectedDocument: document,
		}
	}
	changes := map[string]func(context.Context, agent.FacilityPlay) domain.FacilityOperationResult{
		"ForceFacilityDeviceState":   fixture.overseer.ForceFacilityDeviceState,
		"SetFacilityConditionActive": fixture.overseer.SetFacilityConditionActive,
		"ResetFacilityDevice":        fixture.overseer.ResetFacilityDevice,
		"ApplyFacilityDeviceTransition": func(ctx context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
			play.TransitionID = "sound-evacuation"
			return fixture.overseer.ApplyFacilityDeviceTransition(ctx, play)
		},
		"ResetScene": func(ctx context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
			return fixture.overseer.ResetScene(ctx, agent.SceneReset{
				ExpectedSessionRevision: after.SessionRevision, ExpectedFacilityRevision: play.ExpectedFacilityRevision,
				CorrelationID: play.CorrelationID, ExpectedDocument: play.ExpectedDocument,
			})
		},
	}
	for name, change := range changes {
		result := change(t.Context(), play(before.Document))

		assert.False(t, result.OK, "%s on the previous document = %#v", name, result)
		assert.Equal(t, domain.FacilityFailureStaleRevision, result.Failure, name)
	}
	groups := domain.EnsureTerminalGroups(*after.Session).TerminalGroups
	groups[0].Name = "Пульт другой копии"
	_, err := fixture.overseer.ReplaceTerminalGroups(t.Context(), groups, before.Document, after.SessionRevision, after.CoordinationRevision(), agent.Basis{})
	require.Error(t, err, "groups decided on the previous document")
	assert.NotErrorIs(t, err, agent.ErrCoordinationStale, "a retry with another coordination revision cannot help")
	current := fixture.overseer.Snapshot()
	assert.Equal(t, after.FacilityRevision(), current.FacilityRevision(), "nothing changed")
	assert.Equal(t, after.AuthoringRevision, current.AuthoringRevision, "nothing changed")
	assert.Equal(t, initial, deviceStateForAgentTest(t, fixture, "evacuation-alarm"))

	forced := fixture.overseer.ForceFacilityDeviceState(t.Context(), play(after.Document))
	assert.True(t, forced.OK, "a change decided on the open document applies: %#v", forced)
	assert.Equal(t, "evacuation", deviceStateForAgentTest(t, fixture, "evacuation-alarm"))
}

// TestAgentAppRefusesACommandStateResetDecidedOnAnotherDocument covers
// FR-029 and FR-036 for a command-state reset on the real App: a copy of the
// session holds the same command states, so a reset decided on one copy that
// reaches App after the other opened, for example from an Overseer file
// dialog that held App's lock meanwhile, is refused as stale and leaves the
// copy's command executed. A reset decided on the open document applies.
func TestAgentAppRefusesACommandStateResetDecidedOnAnotherDocument(t *testing.T) {
	fixture := newAgentOverseerFixture(t)
	executed := func() bool {
		session := fixture.overseer.Snapshot().Session
		require.NotNil(t, session)
		terminal := terminalForSessionState(session, "t_demo1")
		require.NotNil(t, terminal)
		_, ok := terminal.CommandStates["n_cmd_1"]
		return ok
	}
	before, after := openSessionCopyForAgentTest(t, fixture)
	require.True(t, executed(), "the copy holds the command's state")

	refused := fixture.overseer.ResetCommandState(t.Context(), "t_demo1", "n_cmd_1", before.Document)

	assert.False(t, refused.OK, "ResetCommandState() on the previous document = %#v", refused)
	assert.True(t, refused.Stale, "the refusal reads as stale")
	assert.True(t, executed(), "the copy's command stays executed")
	assert.Equal(t, after.SessionRevision, fixture.overseer.Snapshot().SessionRevision, "nothing changed")

	reset := fixture.overseer.ResetCommandState(t.Context(), "t_demo1", "n_cmd_1", after.Document)

	assert.True(t, reset.OK, "a reset decided on the open document applies: %#v", reset)
	assert.False(t, executed(), "the command is no longer executed")
}

// sessionStateEventsSince returns the session-state payloads emitted after
// the first mark records.
func sessionStateEventsSince(t *testing.T, fixture agentOverseerFixture, mark int) []SessionStateEvent {
	t.Helper()
	var events []SessionStateEvent
	for _, record := range fixture.events.Records()[mark:] {
		if record.Name != sessionStateEvent {
			continue
		}
		event, ok := record.Payload.(SessionStateEvent)
		require.True(t, ok, "session-state payload %T", record.Payload)
		events = append(events, event)
	}
	return events
}

// TestAgentFileCommandsAnnounceTheDocumentToTheOverseer covers FR-026: a
// session or player configuration that Claude opens or creates reaches the
// Overseer window on session-state, which the Overseer installs as the
// result of its own command. The Overseer's dialog commands, whose results
// the window installs itself, announce nothing.
func TestAgentFileCommandsAnnounceTheDocumentToTheOverseer(t *testing.T) {
	fixture := newAgentOverseerFixture(t)
	demo, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	fixture.fileSystem.SeedFile("/Campaigns/other.json", demo)
	players, err := os.ReadFile("sessions/demo-players.json")
	require.NoError(t, err)
	fixture.fileSystem.SeedFile("/Campaigns/other-players.json", players)
	current := func() uint64 { return fixture.overseer.Snapshot().AuthoringRevision }

	steps := []struct {
		name   string
		run    func() bool
		opened bool
	}{
		{name: "open_session", opened: true, run: func() bool { return fixture.overseer.OpenSessionAt(t.Context(), "/Campaigns/other.json", current()).OK }},
		{name: "open_player_config", run: func() bool {
			return fixture.overseer.OpenPlayerConfigAt(t.Context(), "/Campaigns/other-players.json", current()).OK
		}},
		{name: "create_session", opened: true, run: func() bool {
			return fixture.overseer.CreateSessionAt(t.Context(), "/Campaigns/created.json", "", current()).OK
		}},
		{name: "create_player_config", run: func() bool {
			return fixture.overseer.CreatePlayerConfigAt(t.Context(), "/Campaigns/created-players.json", "", current()).OK
		}},
	}
	for _, step := range steps {
		if !t.Run(step.name, func(t *testing.T) {
			mark := len(fixture.events.Records())
			require.True(t, step.run())

			active := fixture.sessions.Snapshot()
			want := SessionStateEvent{
				Revision: active.SavedRevision, Session: active.Session,
				DocumentChange: &SessionDocumentChange{AuthoringRevision: active.AuthoringRevision},
			}
			if step.opened {
				want.DocumentChange.Opened, want.DocumentChange.FilePath = true, active.Path
			}
			assert.Equal(t, []SessionStateEvent{want}, sessionStateEventsSince(t, fixture, mark))

			encoded, err := json.Marshal(want.DocumentChange)
			require.NoError(t, err)
			wantJSON := fmt.Sprintf(`{"opened":%t,"authoringRevision":%d}`, step.opened, active.AuthoringRevision)
			if step.opened {
				wantJSON = fmt.Sprintf(`{"opened":true,"filePath":%q,"authoringRevision":%d}`, active.Path, active.AuthoringRevision)
			}
			assert.JSONEq(t, wantJSON, string(encoded), "the frontend reads documentChange in this shape")
		}) {
			return
		}
	}

	t.Run("dialog open", func(t *testing.T) {
		mark := len(fixture.events.Records())
		require.True(t, fixture.app.OpenSession().OK)
		assert.Empty(t, sessionStateEventsSince(t, fixture, mark), "the Overseer installs its own result")
	})
}

func TestAgentOverseerSavedSessionReadsTheSessionFileAfterItsSaves(t *testing.T) {
	fixture := newAgentOverseerFixture(t)
	fixture.overseer.files = sessionservice.NewStorage(fixture.fileSystem)
	require.True(t, fixture.app.ResetCommandState(ResetCommandStatePayload{TerminalID: "t_demo1", CommandID: "n_cmd_1"}).OK)

	saved, err := fixture.overseer.SavedSession(t.Context())

	require.NoError(t, err)
	active := fixture.sessions.Snapshot()
	assert.Equal(t, agentFixtureSessionPath, saved.Path)
	assert.Equal(t, *active.Session, saved.Session)
	assert.Equal(t, active.Activation, saved.Document, "the open document")
	assert.Equal(t, active.AuthoringRevision, saved.AuthoringRevision, "the revision the file was read at")
	stored, ok := fixture.fileSystem.File(agentFixtureSessionPath)
	require.True(t, ok)
	assert.Equal(t, stored, saved.File)
	assert.Equal(t, mustEncodeSessionForAgentTest(t, saved.Session), saved.File, "the saved file is the canonical session")

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = fixture.overseer.SavedSession(canceled)
	require.ErrorIs(t, err, context.Canceled)
}

func TestAgentOverseerWriteRunCardIsAtomic(t *testing.T) {
	fixture := newAgentOverseerFixture(t)
	fixture.overseer.files = sessionservice.NewStorage(fixture.fileSystem)

	require.NoError(t, fixture.overseer.WriteRunCard(t.Context(), "/Campaigns/card.md", []byte("# Карточка\n")))

	stored, ok := fixture.fileSystem.File("/Campaigns/card.md")
	require.True(t, ok)
	assert.Equal(t, "# Карточка\n", string(stored))
	renames := fixture.fileSystem.RenameCalls()
	require.NotEmpty(t, renames)
	assert.Equal(t, "/Campaigns/card.md", renames[len(renames)-1].NewPath, "the card replaces its file with one rename")
}

// seedJ6Fault is quickstart J6 step 2: a fault on the overseer's terminal
// that blocks its commands and that nothing clears.
func seedJ6Fault(session *domain.Session) {
	session.Facility.Conditions = append(session.Facility.Conditions, domain.DiagnosticCondition{
		ID: "console-locked", Name: "Пульт заблокирован",
		Category: domain.DiagnosticConditionCategoryAuthorizationCorrupted,
		Terminal: &domain.DiagnosticTerminalScope{TerminalID: "t_demo1"},
		Effects: []domain.DiagnosticEffect{{
			CapabilityBlock: &domain.CapabilityBlockEffect{Capability: domain.FacilityCapabilityExecuteCommand},
		}},
	})
}

// TestAgentJ6ChecksTheSessionBeforePlay is quickstart J6 without the GUI and
// the real client: check_session through the agent service reports the
// demo copy's problems, as a task and synchronously, and the Overseer's
// «ПРОВЕРИТЬ СЕССИЮ» shows the same report for the same revision (FR-046 to
// FR-048, SC-010).
func TestAgentJ6ChecksTheSessionBeforePlay(t *testing.T) {
	tests := []struct {
		name string
		seed func(*domain.Session)
		want []*agentv1.SessionFinding
	}{
		{name: "unmodified demo"},
		{
			name: "fault that blocks without recovery",
			seed: seedJ6Fault,
			want: []*agentv1.SessionFinding{{
				Kind: agentv1.FindingKind_FINDING_KIND_UNRECOVERABLE_BLOCK, Severity: agentv1.FindingSeverity_FINDING_SEVERITY_PROBLEM,
				Message:    "Неисправность «Пульт заблокирован» блокирует игроков, но путь восстановления не задан — тупик.",
				TerminalId: "t_demo1", ConditionId: "console-locked",
			}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := demoSessionForAppTest(t)
			if test.seed != nil {
				test.seed(&session)
			}
			sessionFile := filepath.Join(t.TempDir(), "demo.json")
			require.NoError(t, os.WriteFile(sessionFile, mustEncodeSessionForAgentTest(t, session), 0o600))
			var tools agentToolsForTest
			fixture := buildAgentOverseerFixture(t, sessionFile, "demo-players.json", func(overseer *agentOverseer) agentStateReceiver {
				tools = newAgentToolsFor(t, overseer)
				return tools.service
			})

			complete := tools.call(t, "check_session", &agentv1.CheckSessionRequest{})

			require.False(t, complete.IsError(), "%v", complete.Error)
			report, ok := complete.Result.(*agentv1.SessionCheckReport)
			require.True(t, ok)
			if diff := cmp.Diff(test.want, report.GetProblems(), protocmp.Transform(), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("problems mismatch (-want +got):\n%s", diff)
			}
			active := fixture.sessions.Snapshot()
			assert.Equal(t, active.SavedRevision, report.GetRevisions().GetSessionRevision())
			assert.Equal(t, active.AuthoringRevision, report.GetRevisions().GetAuthoringRevision())

			arguments, err := protojson.Marshal(&agentv1.CheckSessionRequest{})
			require.NoError(t, err)
			started, err := tools.service.CallTool(t.Context(), agent.ToolCall{
				Tool: "check_session", Arguments: arguments, Capabilities: agent.Capabilities{Tasks: true},
			})
			require.NoError(t, err)
			require.NotNil(t, started.Task, "a client with tasks gets a handle")
			assert.Equal(t, agent.OperationSessionCheck, started.Task.Kind)
			task, _ := awaitTask(t, tools.service, started.Task.ID, 5*time.Second)
			require.Equal(t, agent.TaskCompleted, task.Status)
			require.NotNil(t, task.Result)
			if diff := cmp.Diff(report, task.Result.Result, protocmp.Transform()); diff != "" {
				t.Errorf("the task reports another check (-sync +task):\n%s", diff)
			}

			overseer := newDesktopService(fixture.app).CheckSession()

			require.True(t, overseer.OK)
			if diff := cmp.Diff(report, sessionCheckResultToPrivate(overseer).GetReport(), protocmp.Transform()); diff != "" {
				t.Errorf("«ПРОВЕРИТЬ СЕССИЮ» shows another report (-claude +overseer):\n%s", diff)
			}
		})
	}
}
