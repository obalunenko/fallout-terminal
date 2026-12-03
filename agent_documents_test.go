package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/obalunenko/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	liveservice "github.com/obalunenko/Fallout-Terminal/v2/internal/live"
	playerconfigservice "github.com/obalunenko/Fallout-Terminal/v2/internal/playerconfig"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/testutil"
)

// agentDocumentFixture is an App over production services on a temporary
// folder that holds two sessions, A and B, each linking its own roster, with
// A open and its roster loaded. B differs from A in its name and facility
// revision, so each part of the application tells which one it holds. The
// GM's «Открыть сессию» dialog chooses B. The registered agent tools reach
// the App through the agentOverseer port, as main composes them.
type agentDocumentFixture struct {
	app          *App
	sessions     *sessionservice.Service
	coordination *failingFacilityReplacementForAgentTest
	overseer     *agentOverseer
	tools        agentToolsForTest
	events       *recordingEventSink
	log          *operationHookLogger
	agentLog     *recordingAgentLog

	pathA, playersA string
	pathB, playersB string
	sessionB        domain.Session
}

func newAgentDocumentFixture(t *testing.T) agentDocumentFixture {
	t.Helper()
	root := t.TempDir()
	rawSession, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	rawPlayers, err := os.ReadFile("sessions/demo-players.json")
	require.NoError(t, err)
	sessionA, err := domain.DecodeSession(rawSession)
	require.NoError(t, err)
	require.NotNil(t, sessionA.Facility)

	fixture := agentDocumentFixture{
		pathA: filepath.Join(root, "a.json"), playersA: filepath.Join(root, "a-players.json"),
		pathB: filepath.Join(root, "b.json"), playersB: filepath.Join(root, "b-players.json"),
	}
	sessionA.PlayerConfig = filepath.Base(fixture.playersA)
	fixture.sessionB = domain.CloneSession(sessionA)
	fixture.sessionB.Name = "Сессия Б"
	fixture.sessionB.PlayerConfig = filepath.Base(fixture.playersB)
	fixture.sessionB.Facility.Revision += 7
	for path, data := range map[string][]byte{
		fixture.pathA: mustEncodeSessionForAgentTest(t, sessionA), fixture.playersA: rawPlayers,
		fixture.pathB: mustEncodeSessionForAgentTest(t, fixture.sessionB), fixture.playersB: rawPlayers,
	} {
		require.NoError(t, os.WriteFile(path, data, 0o600))
	}

	fixture.sessions = sessionservice.NewService(
		sessionservice.NewStorage(nil), &testutil.FakeDialog{OpenResult: fixture.pathB}, sessionservice.Locations{DocumentsDefault: root},
	)
	t.Cleanup(func() { shutdownSessionsForAppTest(t, fixture.sessions) })
	configs := playerconfigservice.NewService(playerconfigservice.NewStorage(nil), &testutil.FakeDialog{}, root)
	live := liveservice.New(nil, nil)
	router := &coordinationEffectRouter{}
	store := &sessionCommandStateStore{service: fixture.sessions}
	coordinator := controlservice.New(controlservice.Config{
		Enqueue: router.Enqueue, Runtime: live, Terminals: live, TrustedHack: live, RosterStore: configs,
		CommandStateStore: store, FacilityStore: store, AuthoringStore: store, TerminalGroupStore: store,
		TerminalCatalog: fixture.sessions,
	})
	t.Cleanup(coordinator.Shutdown)
	fixture.coordination = &failingFacilityReplacementForAgentTest{Service: coordinator}

	fixture.overseer = newAgentOverseer()
	fixture.agentLog = &recordingAgentLog{}
	fixture.tools = newAgentToolsFor(t, fixture.overseer, func(options *agent.Options) { options.Log = fixture.agentLog })
	fixture.events = &recordingEventSink{recorder: &callRecorder{}}
	fixture.log = &operationHookLogger{state: &operationHookState{}}
	fixture.app = NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: fixture.sessions, PlayerConfigs: configs, Coordination: fixture.coordination, CoordinationEvents: router,
		AgentStateObserver: fixture.overseer, ActivityObserver: fixture.overseer, Events: fixture.events,
		Logger: fixture.log,
	})
	router.Bind(nil, fixture.app)
	fixture.overseer.bind(fixture.app, fixture.tools.service)
	t.Cleanup(fixture.overseer.stop)

	opened := fixture.app.OpenSessionAt(fixture.pathA, 0)
	require.True(t, opened.OK, "OpenSessionAt(A) = %#v", opened)
	loaded := fixture.app.LoadReferencedPlayerConfig()
	require.True(t, loaded.OK, "LoadReferencedPlayerConfig() = %#v", loaded)
	return fixture
}

// failingFacilityReplacementForAgentTest is the coordinator whose
// ReplaceFacility fails once fail is set, keeping the facility it holds.
type failingFacilityReplacementForAgentTest struct {
	*controlservice.Service
	fail atomic.Bool
}

func (coordination *failingFacilityReplacementForAgentTest) ReplaceFacility(
	facility *domain.Facility,
) (*domain.MasterCoordinationState, error) {
	if coordination.fail.Load() {
		return coordination.Snapshot(), errors.New("facility replacement failed")
	}
	return coordination.Service.ReplaceFacility(facility)
}

// operationHookLogger is a logger.Logger that runs a hook, once armed, when
// App records a completed operation.
type operationHookLogger struct {
	state  *operationHookState
	fields logger.Fields
}

type operationHookState struct {
	mu        sync.Mutex
	operation string
	hook      func()
}

// afterOperation arms hook to run once, on the goroutine that records the
// completion of operation.
func (log *operationHookLogger) afterOperation(operation string, hook func()) {
	log.state.mu.Lock()
	defer log.state.mu.Unlock()
	log.state.operation, log.state.hook = operation, hook
}

func (log *operationHookLogger) completed() {
	log.state.mu.Lock()
	hook := log.state.hook
	if hook == nil || log.fields["operation"] != log.state.operation {
		log.state.mu.Unlock()
		return
	}
	log.state.hook = nil
	log.state.mu.Unlock()
	hook()
}

func (log *operationHookLogger) Debug(string) {}
func (log *operationHookLogger) Info(string)  { log.completed() }
func (log *operationHookLogger) Warn(string)  { log.completed() }
func (log *operationHookLogger) Error(string) {}
func (log *operationHookLogger) Fatal(string) {}

func (log *operationHookLogger) WithError(err error) logger.Logger {
	return log.WithField("error", err)
}

func (log *operationHookLogger) WithField(key string, value any) logger.Logger {
	return log.WithFields(logger.Fields{key: value})
}

func (log *operationHookLogger) WithFields(fields logger.Fields) logger.Logger {
	derived := &operationHookLogger{state: log.state, fields: make(logger.Fields, len(log.fields)+len(fields))}
	maps.Copy(derived.fields, log.fields)
	maps.Copy(derived.fields, fields)
	return derived
}

// documentState is which document each part of the application holds.
type documentState struct {
	SessionPath       string
	Activation        uint64
	AuthoringRevision uint64
	// FacilityRevision is the coordinator's facility revision.
	FacilityRevision uint64
	// PlayerConfig is the file of the coordinator's player configuration.
	PlayerConfig string
}

func (fixture agentDocumentFixture) documentState(t *testing.T) documentState {
	t.Helper()
	active := fixture.sessions.Snapshot()
	coordination := fixture.coordination.Snapshot()
	state := documentState{
		SessionPath: active.Path, Activation: active.Activation, AuthoringRevision: active.AuthoringRevision,
	}
	if coordination.FacilityRevision != nil {
		state.FacilityRevision = *coordination.FacilityRevision
	}
	if coordination.PlayerConfig != nil {
		state.PlayerConfig = coordination.PlayerConfig.FilePath
	}
	return state
}

// documentChanges lists the documents the Overseer window was told about
// since mark.
func (fixture agentDocumentFixture) documentChanges(t *testing.T, mark int) []SessionDocumentChange {
	t.Helper()
	var changes []SessionDocumentChange
	for _, record := range fixture.events.Records()[mark:] {
		if record.Name != sessionStateEvent {
			continue
		}
		event, ok := record.Payload.(SessionStateEvent)
		require.True(t, ok, "session-state payload %T", record.Payload)
		if event.DocumentChange != nil {
			changes = append(changes, *event.DocumentChange)
		}
	}
	return changes
}

// TestAppSessionOpenWhoseFacilityFailsKeepsTheOpenSession covers opening
// session B while A is open when the coordinator refuses B's facility, both
// as Claude's confirmed open_session and as the GM's «Открыть сессию». The
// opening is rolled back: the session service, the coordinator's facility
// and player configuration, the Overseer window, and the caller's result all
// agree that A stays open, so the GM's saves of A go on.
func TestAppSessionOpenWhoseFacilityFailsKeepsTheOpenSession(t *testing.T) {
	tests := map[string]func(t *testing.T, fixture agentDocumentFixture, before documentState){
		"Claude's open_session": func(t *testing.T, fixture agentDocumentFixture, before documentState) {
			_, opened := fixture.tools.confirm(t, "open_session", &agentv1.OpenSessionRequest{
				Path: fixture.pathB, BasedOnAuthoringRevision: before.AuthoringRevision,
			}, agent.DecisionConfirm)

			require.True(t, opened.IsError(), "Claude is told the session did not open")
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, opened.Error.GetCode(), opened.Error.GetMessage())
			result := opened.Result.(*agentv1.SessionFileResult)
			assert.False(t, result.GetOutcome().GetApplied())
			assert.Equal(t, before.Activation, result.GetRevisions().GetDocument(), "the result reports A as the open document")
		},
		"the GM's «Открыть сессию»": func(t *testing.T, fixture agentDocumentFixture, _ documentState) {
			opened := fixture.app.OpenSession()

			assert.False(t, opened.OK, "the Overseer is told the session did not open: %#v", opened)
			assert.NotEmpty(t, opened.Error)
		},
	}
	for name, open := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newAgentDocumentFixture(t)
			before := fixture.documentState(t)
			require.Equal(t, documentState{
				SessionPath: fixture.pathA, Activation: before.Activation, AuthoringRevision: before.AuthoringRevision,
				FacilityRevision: fixture.sessionB.Facility.Revision - 7, PlayerConfig: fixture.playersA,
			}, before, "A is open with its facility and roster")
			mark := len(fixture.events.Records())
			fixture.coordination.fail.Store(true)

			open(t, fixture, before)

			assert.Equal(t, before, fixture.documentState(t),
				"the session service, the coordinator's facility, and its player configuration still hold A")
			assert.Empty(t, fixture.documentChanges(t, mark), "the Overseer window is told of no other document")
			fixture.coordination.fail.Store(false)
			session := fixture.sessions.Snapshot().Session
			require.NotNil(t, session)
			edited := domain.CloneSession(*session)
			edited.Name = "Сессия А, правка"
			saved := fixture.app.SaveAuthoring(AuthoringSavePayload{
				Session: &edited, ExpectedAuthoringRevision: before.AuthoringRevision, CorrelationID: "gm-save-after-failed-open",
			})
			assert.True(t, saved.OK, "the GM's next save of A applies: %#v", saved)
		})
	}
}

// TestAgentOpenSessionLoadsTheLinkedRosterInTheSameCommand covers
// open_session: the roster the opened session links is loaded in the same
// command that opens it, so no Overseer command, which takes the same lock,
// runs while the session is open without its roster.
func TestAgentOpenSessionLoadsTheLinkedRosterInTheSameCommand(t *testing.T) {
	t.Parallel()
	fixture := newAgentDocumentFixture(t)
	before := fixture.documentState(t)
	var between documentState
	fixture.log.afterOperation("session.open", func() {
		// This runs once open_session's session command released the
		// Overseer's command lock. A GM command takes it now and sees what
		// that command left.
		fixture.app.coordinationCommandMu.Lock()
		defer fixture.app.coordinationCommandMu.Unlock()
		between = fixture.documentState(t)
	})

	_, opened := fixture.tools.confirm(t, "open_session", &agentv1.OpenSessionRequest{
		Path: fixture.pathB, BasedOnAuthoringRevision: before.AuthoringRevision,
	}, agent.DecisionConfirm)

	require.False(t, opened.IsError(), "%v", opened.Error)
	require.Equal(t, fixture.pathB, between.SessionPath, "the hook ran after B opened")
	assert.Equal(t, fixture.playersB, between.PlayerConfig, "B's roster is loaded before any other command runs")
	assert.Equal(t, fixture.playersB, fixture.documentState(t).PlayerConfig)
}
