package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/runcard"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// fileWorld is a temporary folder that holds the application bundle and the
// Application Support directory, which Claude may never reach (research R10).
type fileWorld struct {
	root    string
	bundle  string
	support string
	rules   PathRules
}

func newFileWorld(t *testing.T) fileWorld {
	t.Helper()
	root := t.TempDir()
	bundle := filepath.Join(root, "Fallout Terminal.app")
	support := filepath.Join(root, "Library", "Application Support", "com.vaulttec.fallout-terminal")
	require.NoError(t, os.MkdirAll(filepath.Join(bundle, "Contents", "Resources", "sessions"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(bundle, "Contents", "Resources", "sessions", "demo.json"), []byte("{}"), 0o600))
	require.NoError(t, os.MkdirAll(support, 0o700))
	return fileWorld{root: root, bundle: bundle, support: support, rules: PathRules{Protected: []string{bundle, support}}}
}

func (w fileWorld) path(elements ...string) string {
	return filepath.Join(append([]string{w.root}, elements...)...)
}

func (w fileWorld) mkdir(t *testing.T, elements ...string) string {
	t.Helper()
	directory := w.path(elements...)
	require.NoError(t, os.MkdirAll(directory, 0o700))
	return directory
}

// fileHarness serves the five file tools over a fake App with snapshot.
func fileHarness(t *testing.T, world fileWorld, snapshot Snapshot) *serviceHarness {
	t.Helper()
	h := newServiceHarness(t)
	h.overseer.set(snapshot)
	h.register(t, "open_session", OpenSession(h.overseer, world.rules))
	h.register(t, "create_session", CreateSession(h.overseer, world.rules))
	h.register(t, "open_player_config", OpenPlayerConfig(h.overseer, world.rules))
	h.register(t, "create_player_config", CreatePlayerConfig(h.overseer, world.rules))
	h.register(t, "write_handout_pack", WriteHandoutPack(h.overseer, world.rules))
	return h
}

var cyrillic = regexp.MustCompile(`\p{Cyrillic}`)

func requireRefusal(t *testing.T, complete Complete, code agentv1.AgentErrorCode) {
	t.Helper()
	require.True(t, complete.IsError(), "the call must be refused")
	require.Equal(t, code, complete.Error.GetCode(), "%s", complete.Error.GetMessage())
	assert.Regexp(t, cyrillic, complete.Error.GetMessage(), "the reason is Russian")
}

func TestFileToolsRefusePathsOutsideTheRules(t *testing.T) {
	world := newFileWorld(t)
	world.mkdir(t, "campaign")
	world.mkdir(t, "folder.json")
	require.NoError(t, os.WriteFile(world.path("plain"), []byte("x"), 0o600))
	require.NoError(t, os.Symlink(world.support, world.path("support-link")))
	require.NoError(t, os.Symlink(filepath.Join(world.bundle, "Contents", "Resources", "sessions", "demo.json"), world.path("campaign", "demo.json")))
	shouted := filepath.Join(filepath.Dir(world.support), strings.ToUpper(filepath.Base(world.support)))

	open := func(path string) (string, proto.Message) {
		return "open_session", &agentv1.OpenSessionRequest{Path: path}
	}
	tests := map[string]struct {
		tool    string
		request proto.Message
	}{
		"relative":              {"open_session", &agentv1.OpenSessionRequest{Path: filepath.Join("campaign", "session.json")}},
		"dot segment":           {"open_session", &agentv1.OpenSessionRequest{Path: world.root + "/./campaign/session.json"}},
		"parent segment":        {"open_session", &agentv1.OpenSessionRequest{Path: world.root + "/campaign/../session.json"}},
		"double separator":      {"open_session", &agentv1.OpenSessionRequest{Path: world.root + "//session.json"}},
		"trailing separator":    {"open_session", &agentv1.OpenSessionRequest{Path: world.path("session.json") + "/"}},
		"wrong extension":       {"open_session", &agentv1.OpenSessionRequest{Path: world.path("campaign", "session.txt")}},
		"upper-case extension":  {"open_session", &agentv1.OpenSessionRequest{Path: world.path("campaign", "session.JSON")}},
		"run card as session":   {"create_session", &agentv1.CreateSessionRequest{Path: world.path("campaign", "card.md")}},
		"session as run card":   {"write_handout_pack", &agentv1.WriteHandoutPackRequest{RunCardPath: new(world.path("campaign", "card.json"))}},
		"no file name":          {"create_player_config", &agentv1.CreatePlayerConfigRequest{Path: world.path("campaign", ".json")}},
		"missing folder":        {"create_session", &agentv1.CreateSessionRequest{Path: world.path("missing", "session.json")}},
		"file as folder":        {"create_session", &agentv1.CreateSessionRequest{Path: world.path("plain", "session.json")}},
		"folder as file":        {"open_session", &agentv1.OpenSessionRequest{Path: world.path("folder.json")}},
		"bundle":                {"open_session", &agentv1.OpenSessionRequest{Path: filepath.Join(world.bundle, "Contents", "Resources", "sessions", "demo.json")}},
		"bundle root":           {"create_session", &agentv1.CreateSessionRequest{Path: filepath.Join(world.bundle, "session.json")}},
		"application support":   {"create_player_config", &agentv1.CreatePlayerConfigRequest{Path: filepath.Join(world.support, "agent-access.json")}},
		"support by link":       {"create_session", &agentv1.CreateSessionRequest{Path: world.path("support-link", "session.json")}},
		"bundle file by link":   {"open_session", &agentv1.OpenSessionRequest{Path: world.path("campaign", "demo.json")}},
		"support in other case": {"open_player_config", &agentv1.OpenPlayerConfigRequest{Path: filepath.Join(shouted, "players.json")}},
		"run card in bundle":    {"write_handout_pack", &agentv1.WriteHandoutPackRequest{RunCardPath: new(filepath.Join(world.bundle, "card.md"))}},
		"longer than 4096":      {"open_session", &agentv1.OpenSessionRequest{Path: "/" + strings.Repeat("a", 4096) + ".json"}},
		"NUL byte":              {"open_session", &agentv1.OpenSessionRequest{Path: world.path("campaign", "bad\x00.json")}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := fileHarness(t, world, demoSnapshot(t))

			complete := h.complete(t, tt.tool, argsOf(t, tt.request))

			requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_PATH_NOT_ALLOWED)
			assert.Empty(t, h.overseer.recordedFileCalls(), "a refused path reaches no App call")
		})
	}

	t.Run("allowed path", func(t *testing.T) {
		h := fileHarness(t, world, Snapshot{})
		tool, request := open(world.path("campaign", "session.json"))

		complete := h.complete(t, tool, argsOf(t, request))

		require.False(t, complete.IsError(), "%v", complete.Error)
		assert.Equal(t, []liveCall{{method: "OpenSessionAt", args: []any{world.path("campaign", "session.json"), uint64(0)}}}, h.overseer.recordedFileCalls())
	})
}

// Each file and player-configuration tool carries the authoring revision it
// depends on, 0 with no session open, and is refused STALE with the current
// revision when it differs: before asking and before any App call (FR-029).
func TestFileToolsRefuseAStaleAuthoringRevision(t *testing.T) {
	world := newFileWorld(t)
	directory := world.mkdir(t, "campaign")
	sessionPath := filepath.Join(directory, "open.json")
	require.NoError(t, os.WriteFile(sessionPath, []byte("{}"), 0o600))
	existing := filepath.Join(directory, "existing.json")
	require.NoError(t, os.WriteFile(existing, []byte("{}"), 0o600))
	arguments := func(based uint64) string {
		return fmt.Sprintf(`{"path":%q,"basedOnAuthoringRevision":"%d"}`, existing, based)
	}
	snapshot := demoSnapshot(t)
	for _, tool := range []string{"open_session", "create_session", "open_player_config", "create_player_config"} {
		t.Run(tool, func(t *testing.T) {
			h := fileHarness(t, world, snapshot)
			h.overseer.setStatus(Status{SessionPath: sessionPath})

			first := h.call(t, tool, arguments(snapshot.AuthoringRevision-1), dialogOnly)

			require.NotNil(t, first.Complete, "a stale call never asks")
			requireRefusal(t, *first.Complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE)
			assert.Contains(t, first.Complete.Error.GetMessage(), "текущая ревизия авторского содержимого — 9",
				"the refusal names the current revision")
			assert.Empty(t, h.overseer.recordedFileCalls(), "nothing is opened or created")
		})
	}

	t.Run("no session open is revision 0", func(t *testing.T) {
		h := fileHarness(t, world, Snapshot{})

		stale := h.complete(t, "open_session", arguments(snapshot.AuthoringRevision))
		requireRefusal(t, stale, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE)
		assert.Empty(t, h.overseer.recordedFileCalls())

		opened := h.complete(t, "open_session", arguments(0))
		require.False(t, opened.IsError(), "%v", opened.Error)
	})
}

// TestCreateFileToolsRefuseATooLongNameBeforeAsking covers FR-022: the
// domain caps a session's and a player configuration's name, so App would
// refuse a longer one only after the GM confirmed. The call is refused at
// once with LIMIT_EXCEEDED naming the limit, and nothing is asked or created.
func TestCreateFileToolsRefuseATooLongNameBeforeAsking(t *testing.T) {
	world := newFileWorld(t)
	directory := world.mkdir(t, "campaign")
	// An existing file makes create_player_config ask as well.
	existing := filepath.Join(directory, "existing.json")
	require.NoError(t, os.WriteFile(existing, []byte("{}"), 0o600))
	snapshot := demoSnapshot(t)
	name := strings.Repeat("я", 150) // 300 bytes
	tests := map[string]proto.Message{
		"create_session": &agentv1.CreateSessionRequest{
			Path: filepath.Join(directory, "new.json"), Name: name, BasedOnAuthoringRevision: snapshot.AuthoringRevision,
		},
		"create_player_config": &agentv1.CreatePlayerConfigRequest{
			Path: existing, Name: name, BasedOnAuthoringRevision: snapshot.AuthoringRevision,
		},
	}
	for tool, request := range tests {
		t.Run(tool, func(t *testing.T) {
			h := fileHarness(t, world, snapshot)

			result := h.call(t, tool, argsOf(t, request), dialogOnly)

			require.NotNil(t, result.Complete, "a name App would refuse never asks")
			requireRefusal(t, *result.Complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED)
			assert.Equal(t, "name", result.Complete.Error.GetLimit())
			assert.Contains(t, result.Complete.Error.GetMessage(), limitMessages["name"])
			assert.Empty(t, h.overseer.recordedFileCalls(), "nothing is created")
			assert.Empty(t, h.sink.events(recordConfirmation), "the GM is never asked")
		})
	}
}

// TestFileToolsReportAppsStaleRefusal covers FR-036: the handler's revision
// check runs outside App's lock, so the GM may open or change a session
// before the App call runs. App then refuses the call, which the tool
// reports as STALE with the revision current then, whether it applied at
// once or after the GM confirmed it.
func TestFileToolsReportAppsStaleRefusal(t *testing.T) {
	world := newFileWorld(t)
	directory := world.mkdir(t, "campaign")
	sessionPath := filepath.Join(directory, "open.json")
	require.NoError(t, os.WriteFile(sessionPath, []byte("{}"), 0o600))
	path := filepath.Join(directory, "target.json")
	based := demoSnapshot(t).AuthoringRevision
	tests := map[string]struct {
		tool     string
		snapshot Snapshot
		request  proto.Message
		confirm  bool
		// revision is the authoring revision App finds when the call
		// reaches it.
		revision uint64
	}{
		"create_session with no session open": {
			tool: "create_session", request: &agentv1.CreateSessionRequest{Path: path}, revision: based,
		},
		"open_session confirmed over the open session": {
			tool: "open_session", snapshot: demoSnapshot(t), confirm: true, revision: based + 1,
			request: &agentv1.OpenSessionRequest{Path: path, BasedOnAuthoringRevision: based},
		},
		"open_player_config": {
			tool: "open_player_config", snapshot: demoSnapshot(t), revision: based + 1,
			request: &agentv1.OpenPlayerConfigRequest{Path: path, BasedOnAuthoringRevision: based},
		},
		"create_player_config": {
			tool: "create_player_config", snapshot: demoSnapshot(t), revision: based + 1,
			request: &agentv1.CreatePlayerConfigRequest{Path: path, BasedOnAuthoringRevision: based},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := fileHarness(t, world, tt.snapshot)
			h.overseer.setStatus(Status{SessionPath: sessionPath})
			// The GM's session reaches App first, so App refuses the call.
			moved := demoSnapshot(t)
			moved.AuthoringRevision = tt.revision
			h.overseer.sessionAnswer = func(liveCall) SessionFile {
				h.overseer.set(moved)
				return SessionFile{Stale: true}
			}
			h.overseer.configAnswer = func(liveCall) PlayerConfigFile {
				h.overseer.set(moved)
				return PlayerConfigFile{Stale: true}
			}

			var complete Complete
			if tt.confirm {
				_, complete = h.confirmCall(t, tt.tool, argsOf(t, tt.request), DecisionConfirm)
				assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcomeOf(t, complete.Result).GetConfirmation())
			} else {
				complete = h.complete(t, tt.tool, argsOf(t, tt.request))
			}

			requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE)
			assert.Contains(t, complete.Error.GetMessage(), fmt.Sprintf("текущая ревизия авторского содержимого — %d", tt.revision),
				"the refusal names the revision App found")
			calls := h.overseer.recordedFileCalls()
			require.Len(t, calls, 1)
			assert.Equal(t, tt.snapshot.AuthoringRevision, calls[0].args[len(calls[0].args)-1],
				"App receives the revision the call was decided on")
		})
	}
}

func TestOpenSessionWithoutAnOpenSessionAppliesAtOnce(t *testing.T) {
	world := newFileWorld(t)
	world.mkdir(t, "campaign")
	path := world.path("campaign", "session.json")
	h := fileHarness(t, world, Snapshot{})

	complete := h.complete(t, "open_session", argsOf(t, &agentv1.OpenSessionRequest{Path: path}))

	require.False(t, complete.IsError(), "%v", complete.Error)
	result := complete.Result.(*agentv1.SessionFileResult)
	assert.True(t, result.GetOutcome().GetApplied())
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, result.GetOutcome().GetConfirmation())
	assert.Equal(t, path, result.GetPath())
	assert.Equal(t, uint64(1), result.GetRevisions().GetAuthoringRevision(), "the result reports the opened session")
	assert.Empty(t, result.GetValidation())
}

func TestSessionFileToolsAskBeforeReplacingTheOpenSession(t *testing.T) {
	world := newFileWorld(t)
	world.mkdir(t, "campaign")
	path := world.path("campaign", "session.json")
	based := demoSnapshot(t).AuthoringRevision
	tests := map[string]struct {
		tool    string
		request proto.Message
		method  string
	}{
		"open_session": {"open_session", &agentv1.OpenSessionRequest{Path: path, BasedOnAuthoringRevision: based}, "OpenSessionAt"},
		"create_session": {
			"create_session", &agentv1.CreateSessionRequest{Path: path, Name: "Медотсек", BasedOnAuthoringRevision: based}, "CreateSessionAt",
		},
	}
	for name, tt := range tests {
		t.Run(name+" declined", func(t *testing.T) {
			h := fileHarness(t, world, demoSnapshot(t))

			message, complete := h.confirmCall(t, tt.tool, argsOf(t, tt.request), DecisionDecline)

			assert.Contains(t, message, Quote("Убежище 76 — День Возрождения"), "the confirmation names the session it replaces")
			assert.Contains(t, message, path)
			assert.Contains(t, message, "История отмены")
			require.False(t, complete.IsError())
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcomeOf(t, complete.Result).GetConfirmation())
			assert.False(t, outcomeOf(t, complete.Result).GetApplied())
			assert.Empty(t, h.overseer.recordedFileCalls(), "a declined replacement opens nothing")
			_, err := os.Stat(path)
			assert.ErrorIs(t, err, os.ErrNotExist)
		})
		t.Run(name+" confirmed", func(t *testing.T) {
			h := fileHarness(t, world, demoSnapshot(t))

			_, complete := h.confirmCall(t, tt.tool, argsOf(t, tt.request), DecisionConfirm)

			require.False(t, complete.IsError(), "%v", complete.Error)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcomeOf(t, complete.Result).GetConfirmation())
			assert.True(t, outcomeOf(t, complete.Result).GetApplied())
			calls := h.overseer.recordedFileCalls()
			require.Len(t, calls, 1)
			assert.Equal(t, tt.method, calls[0].method)
			assert.Equal(t, path, calls[0].args[0])
			assert.Equal(t, based, calls[0].args[len(calls[0].args)-1], "App receives the revision the GM confirmed the replacement at")
		})
	}
}

func TestSessionReplacementIsWithdrawnWhenTheSessionOrBroadcastChanges(t *testing.T) {
	world := newFileWorld(t)
	world.mkdir(t, "campaign")
	path := world.path("campaign", "session.json")
	tests := map[string]func(Snapshot) Snapshot{
		"broadcast starts": func(s Snapshot) Snapshot {
			terminal := "t_demo1"
			s.Coordination = &domain.MasterCoordinationState{Revision: 71, Broadcast: &domain.MasterBroadcastState{ID: "b-1", ActiveTerminalID: &terminal}}
			return s
		},
		"session edited": func(s Snapshot) Snapshot {
			s.AuthoringRevision++
			return s
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			h := fileHarness(t, world, demoSnapshot(t))
			arguments := argsOf(t, &agentv1.OpenSessionRequest{Path: path, BasedOnAuthoringRevision: h.overseer.Snapshot().AuthoringRevision})
			first := h.call(t, "open_session", arguments, dialogOnly)
			require.NotNil(t, first.InputRequired)

			h.svc.OnState(change(h.overseer.Snapshot()))

			result, err := h.svc.CallTool(t.Context(), ToolCall{
				Tool: "open_session", Arguments: []byte(arguments), Capabilities: dialogOnly,
				Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
			})
			require.NoError(t, err)
			require.NotNil(t, result.Complete)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcomeOf(t, result.Complete.Result).GetConfirmation())
			assert.Empty(t, h.overseer.recordedFileCalls())
		})
	}
}

// TestSessionReplacementGoneStaleNamesWhatChanged covers FR-019 and
// US4/AC4 for file actions: a waiting session replacement withdrawn or
// confirmed after the GM edited the session says why, with the current
// revision and the changed items.
func TestSessionReplacementGoneStaleNamesWhatChanged(t *testing.T) {
	world := newFileWorld(t)
	world.mkdir(t, "campaign")
	path := world.path("campaign", "session.json")
	edit := func(h *serviceHarness) Snapshot {
		current := h.overseer.Snapshot()
		edited := domain.CloneSession(*current.Session)
		terminalOf(&edited, "t_demo1").Name = "Аварийный пульт"
		current.Session = &edited
		current.SessionRevision++
		current.AuthoringRevision++
		h.overseer.set(current)
		return current
	}
	for name, withdraw := range map[string]bool{"withdrawn": true, "confirmed": false} {
		t.Run(name, func(t *testing.T) {
			h := fileHarness(t, world, demoSnapshot(t))
			arguments := argsOf(t, &agentv1.OpenSessionRequest{Path: path, BasedOnAuthoringRevision: h.overseer.Snapshot().AuthoringRevision})
			first := h.call(t, "open_session", arguments, dialogOnly)
			require.NotNil(t, first.InputRequired)
			current := edit(h)
			if withdraw {
				h.svc.OnState(current)
			}

			result, err := h.svc.CallTool(t.Context(), ToolCall{
				Tool: "open_session", Arguments: []byte(arguments), Capabilities: dialogOnly,
				Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
			})
			require.NoError(t, err)
			require.NotNil(t, result.Complete)
			outcome := outcomeOf(t, result.Complete.Result)
			reason := outcome.GetError()
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, reason.GetCode())
			assert.Contains(t, reason.GetMessage(), strconv.FormatUint(current.AuthoringRevision, 10), "the refusal names the current revision")
			require.NotEmpty(t, reason.GetIssues(), "the refusal lists the changed items")
			assert.Equal(t, "t_demo1", reason.GetIssues()[0].GetTerminalId())
			assert.Empty(t, h.overseer.recordedFileCalls())
		})
	}
}

func TestFileToolsAreRefusedDuringABroadcast(t *testing.T) {
	world := newFileWorld(t)
	world.mkdir(t, "campaign")
	path := world.path("campaign", "session.json")
	players := world.path("campaign", "players.json")
	based := broadcastSnapshot(t, "t_demo1").AuthoringRevision
	tests := map[string]struct {
		tool    string
		request proto.Message
	}{
		"open_session":         {"open_session", &agentv1.OpenSessionRequest{Path: path, BasedOnAuthoringRevision: based}},
		"create_session":       {"create_session", &agentv1.CreateSessionRequest{Path: path, BasedOnAuthoringRevision: based}},
		"open_player_config":   {"open_player_config", &agentv1.OpenPlayerConfigRequest{Path: players, BasedOnAuthoringRevision: based}},
		"create_player_config": {"create_player_config", &agentv1.CreatePlayerConfigRequest{Path: players, BasedOnAuthoringRevision: based}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := fileHarness(t, world, broadcastSnapshot(t, "t_demo1"))
			h.overseer.setStatus(Status{SessionPath: world.path("campaign", "open.json")})

			result := h.call(t, tt.tool, argsOf(t, tt.request), dialogOnly)

			require.NotNil(t, result.Complete, "a broadcast refuses the call without asking")
			requireRefusal(t, *result.Complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING)
			assert.Empty(t, h.overseer.recordedFileCalls())
		})
	}
}

func TestSessionFileToolsReportAppRefusalsAsTheOverseerDoes(t *testing.T) {
	world := newFileWorld(t)
	world.mkdir(t, "campaign")
	path := world.path("campaign", "broken.json")
	h := fileHarness(t, world, Snapshot{})
	h.overseer.sessionAnswer = func(liveCall) SessionFile {
		return SessionFile{Error: "the selected file is not a valid version-1 session"}
	}

	complete := h.complete(t, "open_session", argsOf(t, &agentv1.OpenSessionRequest{Path: path}))

	requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED)
	assert.Equal(t, "Выбранный файл не является сессией версии 1. Выберите другой файл.", complete.Error.GetMessage())
	assert.Nil(t, h.overseer.Snapshot().Session, "an invalid file opens nothing")

	h.overseer.sessionAnswer = func(liveCall) SessionFile { return SessionFile{Error: "something new"} }
	unknown := h.complete(t, "create_session", argsOf(t, &agentv1.CreateSessionRequest{Path: path}))
	requireRefusal(t, unknown, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED)
	assert.Equal(t, sessionFileMessages.general+" Причина: something new", unknown.Error.GetMessage())

	h.overseer.sessionAnswer = func(liveCall) SessionFile { return SessionFile{BroadcastRunning: true, Error: "no"} }
	late := h.complete(t, "open_session", argsOf(t, &agentv1.OpenSessionRequest{Path: path}))
	requireRefusal(t, late, agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING)
}

// TestOpenSessionRefusesAnInvalidFileBeforeAsking covers step 1 of the
// order of a confirmed call and FR-026: open_session reads and verifies the
// target as App's open does before it asks to replace the open session, so
// an invalid file is refused at once with the Overseer's words, never asked
// about, and opens nothing.
func TestOpenSessionRefusesAnInvalidFileBeforeAsking(t *testing.T) {
	world := newFileWorld(t)
	world.mkdir(t, "campaign")
	path := world.path("campaign", "broken.json")
	tests := map[string]Snapshot{
		"over an open session": demoSnapshot(t),
		"with no session open": {},
	}
	for name, snapshot := range tests {
		t.Run(name, func(t *testing.T) {
			h := fileHarness(t, world, snapshot)
			h.overseer.readAnswer = func(string) SessionFile {
				return SessionFile{Error: "the selected file is not a valid version-1 session"}
			}
			arguments := argsOf(t, &agentv1.OpenSessionRequest{Path: path, BasedOnAuthoringRevision: snapshot.AuthoringRevision})

			result := h.call(t, "open_session", arguments, dialogOnly)

			require.NotNil(t, result.Complete, "an invalid file never asks")
			requireRefusal(t, *result.Complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED)
			assert.Equal(t, "Выбранный файл не является сессией версии 1. Выберите другой файл.", result.Complete.Error.GetMessage())
			assert.Equal(t, []string{path}, h.overseer.recordedReads(), "the file is verified before anything else")
			assert.Empty(t, h.overseer.recordedFileCalls(), "nothing is opened")
			assert.Empty(t, h.svc.waitingConfirmations())
		})
	}

	t.Run("a valid file asks", func(t *testing.T) {
		h := fileHarness(t, world, demoSnapshot(t))
		arguments := argsOf(t, &agentv1.OpenSessionRequest{Path: path, BasedOnAuthoringRevision: demoSnapshot(t).AuthoringRevision})

		result := h.call(t, "open_session", arguments, dialogOnly)

		require.NotNil(t, result.InputRequired, "a file that would open asks to replace the open session")
		assert.Equal(t, []string{path}, h.overseer.recordedReads())
		assert.Empty(t, h.overseer.recordedFileCalls())
	})
}

// TestCreateSessionOverAFileIsWithdrawnWhenASessionOpensMeanwhile covers
// T132 (constitution Local Agent Access, Confirmation; rule F): an overwrite
// asked with no session open describes no replacement, so a session the GM
// opens while it waits withdraws it rather than being replaced unannounced.
func TestCreateSessionOverAFileIsWithdrawnWhenASessionOpensMeanwhile(t *testing.T) {
	world := newFileWorld(t)
	directory := world.mkdir(t, "campaign")
	target := filepath.Join(directory, "existing.json")
	require.NoError(t, os.WriteFile(target, []byte("{}"), 0o600))
	h := fileHarness(t, world, Snapshot{})
	arguments := argsOf(t, &agentv1.CreateSessionRequest{Path: target, Name: "Медотсек"})
	first := h.call(t, "create_session", arguments, dialogOnly)
	require.NotNil(t, first.InputRequired, "overwriting an existing file asks (rule G)")
	assert.NotContains(t, first.InputRequired.Message, "заменит", "nothing is replaced while no session is open")

	opened := demoSnapshot(t)
	h.overseer.set(opened)
	h.svc.OnState(opened)

	result, err := h.svc.CallTool(t.Context(), ToolCall{
		Tool: "create_session", Arguments: []byte(arguments), Capabilities: dialogOnly,
		Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
	})
	require.NoError(t, err)
	require.NotNil(t, result.Complete)
	outcome := outcomeOf(t, result.Complete.Result)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
	assert.False(t, outcome.GetApplied())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, outcome.GetError().GetCode(), "the withdrawal says the session changed")
	assert.Empty(t, h.overseer.recordedFileCalls(), "the GM's session is not replaced")
}

func TestCreateFileToolsNameAnExistingFileAndADeclineWritesNothing(t *testing.T) {
	world := newFileWorld(t)
	directory := world.mkdir(t, "campaign")
	sessionPath := filepath.Join(directory, "open.json")
	require.NoError(t, os.WriteFile(sessionPath, []byte("{}"), 0o600))
	tests := map[string]struct {
		tool     string
		request  func(path string) proto.Message
		snapshot func(t *testing.T) Snapshot
		method   string
	}{
		"create_session": {
			tool: "create_session",
			request: func(path string) proto.Message {
				return &agentv1.CreateSessionRequest{Path: path, Name: "Медотсек"}
			},
			snapshot: func(*testing.T) Snapshot { return Snapshot{} },
			method:   "CreateSessionAt",
		},
		"create_player_config": {
			tool: "create_player_config",
			request: func(path string) proto.Message {
				return &agentv1.CreatePlayerConfigRequest{Path: path, Name: "Группа 1", BasedOnAuthoringRevision: demoSnapshot(t).AuthoringRevision}
			},
			snapshot: demoSnapshot,
			method:   "CreatePlayerConfigAt",
		},
	}
	for name, tt := range tests {
		target := filepath.Join(directory, name+".json")
		for _, decision := range []Decision{DecisionDecline, DecisionConfirm} {
			t.Run(name+" "+decisionLabel(decision), func(t *testing.T) {
				require.NoError(t, os.WriteFile(target, []byte("old content"), 0o600))
				h := fileHarness(t, world, tt.snapshot(t))
				h.overseer.setStatus(Status{SessionPath: sessionPath})

				message, complete := h.confirmCall(t, tt.tool, argsOf(t, tt.request(target)), decision)

				assert.Contains(t, message, "Файл "+target+" уже существует и будет перезаписан", "rule G names the file")
				require.False(t, complete.IsError(), "%v", complete.Error)
				stored, err := os.ReadFile(target)
				require.NoError(t, err)
				assert.Equal(t, "old content", string(stored), "the fake App writes nothing itself")
				if decision == DecisionDecline {
					assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcomeOf(t, complete.Result).GetConfirmation())
					assert.Empty(t, h.overseer.recordedFileCalls(), "a decline reaches no App call")
					return
				}
				calls := h.overseer.recordedFileCalls()
				require.Len(t, calls, 1)
				assert.Equal(t, tt.method, calls[0].method)
			})
		}
		t.Run(name+" file changed while asking", func(t *testing.T) {
			require.NoError(t, os.WriteFile(target, []byte("old content"), 0o600))
			h := fileHarness(t, world, tt.snapshot(t))
			h.overseer.setStatus(Status{SessionPath: sessionPath})
			arguments := argsOf(t, tt.request(target))
			first := h.call(t, tt.tool, arguments, dialogOnly)
			require.NotNil(t, first.InputRequired)

			require.NoError(t, os.WriteFile(target, []byte("newer and longer content"), 0o600))
			result, err := h.svc.CallTool(t.Context(), ToolCall{
				Tool: tt.tool, Arguments: []byte(arguments), Capabilities: dialogOnly,
				Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
			})

			require.NoError(t, err)
			require.NotNil(t, result.Complete)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcomeOf(t, result.Complete.Result).GetConfirmation())
			assert.Empty(t, h.overseer.recordedFileCalls(), "a changed file is never overwritten")
		})
	}
}

// TestFileGuardedConfirmationIsWithdrawnWhenTheFileChangesOnDisk covers
// T129 (FR-037): no state publication announces a change on disk, so a
// waiting confirmation that guards a file re-checks it on the clock, is
// withdrawn when the file changes, and leaves no re-check behind once it
// ends.
func TestFileGuardedConfirmationIsWithdrawnWhenTheFileChangesOnDisk(t *testing.T) {
	world := newFileWorld(t)
	directory := world.mkdir(t, "campaign")
	sessionPath := filepath.Join(directory, "open.json")
	require.NoError(t, os.WriteFile(sessionPath, []byte("{}"), 0o600))
	target := filepath.Join(directory, "players.json")
	arguments := argsOf(t, &agentv1.CreatePlayerConfigRequest{
		Path: target, Name: "Группа 1", BasedOnAuthoringRevision: demoSnapshot(t).AuthoringRevision,
	})
	ask := func(t *testing.T) (*serviceHarness, *pendingConfirmation) {
		t.Helper()
		require.NoError(t, os.WriteFile(target, []byte("old content"), 0o600))
		h := fileHarness(t, world, demoSnapshot(t))
		h.overseer.setStatus(Status{SessionPath: sessionPath})
		asked := h.call(t, "create_player_config", arguments, dialogOnly)
		require.NotNil(t, asked.InputRequired, "rule G asks before overwriting: %v", asked.Complete)
		return h, h.svc.confirmation(asked.InputRequired.ConfirmationID)
	}

	t.Run("changed on disk", func(t *testing.T) {
		h, p := ask(t)

		h.clock.Advance(fileRecheckInterval)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, h.svc.outcomeOf(p),
			"an unchanged file keeps the confirmation waiting")
		require.NoError(t, os.WriteFile(target, []byte("newer and longer content"), 0o600))
		h.clock.Advance(fileRecheckInterval)

		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
		assert.Empty(t, h.overseer.recordedFileCalls(), "a changed file is never overwritten")
		assert.Zero(t, h.clock.pending(), "no re-check outlives the confirmation")
	})

	t.Run("answered", func(t *testing.T) {
		h, p := ask(t)
		h.clock.Advance(fileRecheckInterval)

		_, decided := h.svc.decide(t.Context(), p, DecisionDecline)

		assert.True(t, decided)
		assert.Zero(t, h.clock.pending(), "the re-check stops when the confirmation ends")
	})

	// A panic on the re-check's timer goroutine never takes the application
	// down: it is logged as an internal failure of the call, without its
	// text, and the GM can still answer (FR-036, FR-057).
	t.Run("a re-check that panics", func(t *testing.T) {
		h, p := ask(t)
		h.overseer.changeAfterNextSnapshot(func() { panic("the overseer failed unexpectedly") })

		answerPromptly(t, "the re-check", func() { h.clock.Advance(fileRecheckInterval) })

		failures := h.sink.events(recordOutcome)
		require.Len(t, failures, 1)
		assert.Equal(t, "internal", failures[0].fields["failure"])
		assert.Equal(t, p.correlationID, failures[0].fields["correlation_id"])
		assert.NotContains(t, fmt.Sprintf("%v", h.sink.all()), "unexpectedly", "the panic's text never reaches the log")
		_, decided := h.svc.decide(t.Context(), p, DecisionDecline)
		assert.True(t, decided, "the confirmation still waits for the GM")
	})
}

func TestCreateSessionOfANewFileWithoutAnOpenSessionAppliesAtOnce(t *testing.T) {
	world := newFileWorld(t)
	path := filepath.Join(world.mkdir(t, "campaign"), "medbay.json")
	h := fileHarness(t, world, Snapshot{})

	complete := h.complete(t, "create_session", argsOf(t, &agentv1.CreateSessionRequest{Path: path}))

	require.False(t, complete.IsError(), "%v", complete.Error)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, outcomeOf(t, complete.Result).GetConfirmation())
	assert.Equal(t, []liveCall{{method: "CreateSessionAt", args: []any{path, "", uint64(0)}}}, h.overseer.recordedFileCalls(),
		"an empty name lets App name the session after its file, as «Новая сессия» does; no session open is revision 0")
	assert.Equal(t, path, complete.Result.(*agentv1.SessionFileResult).GetPath())
}

func TestPlayerConfigToolsLinkTheFileToTheOpenSession(t *testing.T) {
	world := newFileWorld(t)
	directory := world.mkdir(t, "campaign")
	sessionPath := filepath.Join(directory, "open.json")
	require.NoError(t, os.WriteFile(sessionPath, []byte("{}"), 0o600))
	path := filepath.Join(directory, "players.json")
	claimed := domain.LogicalSessionID("ls-1")
	answer := func(liveCall) PlayerConfigFile {
		return PlayerConfigFile{OK: true, Path: path, Reference: "players.json", Roster: []domain.MasterRosterEntry{
			{ID: "spock", Name: "Спок", Intelligence: 8, HackerPerkAvailable: true, ClaimedBySessionID: &claimed},
			{ID: "kirk", Name: "Кирк", Intelligence: 6},
		}}
	}
	for _, tool := range []string{"open_player_config", "create_player_config"} {
		t.Run(tool, func(t *testing.T) {
			h := fileHarness(t, world, demoSnapshot(t))
			h.overseer.setStatus(Status{SessionPath: sessionPath})
			h.overseer.configAnswer = answer
			based := h.overseer.Snapshot().AuthoringRevision
			var request proto.Message = &agentv1.OpenPlayerConfigRequest{Path: path, BasedOnAuthoringRevision: based}
			if tool == "create_player_config" {
				request = &agentv1.CreatePlayerConfigRequest{Path: path, BasedOnAuthoringRevision: based}
			}

			complete := h.complete(t, tool, argsOf(t, request))

			require.False(t, complete.IsError(), "%v", complete.Error)
			result := complete.Result.(*agentv1.PlayerConfigFileResult)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, result.GetOutcome().GetConfirmation())
			assert.Equal(t, path, result.GetPath())
			assert.Equal(t, "players.json", result.GetReference())
			require.Len(t, result.GetRoster(), 2)
			assert.Equal(t, "spock", result.GetRoster()[0].GetCharacterId())
			assert.Equal(t, "Спок", result.GetRoster()[0].GetDisplayName())
			assert.Equal(t, "ls-1", result.GetRoster()[0].GetLogicalSessionId())
			assert.Equal(t, int32(8), result.GetRoster()[0].GetIntelligence())
			assert.True(t, result.GetRoster()[0].GetHackerPerkAvailable())
			assert.Nil(t, result.GetRoster()[1].LogicalSessionId)
		})
	}

	t.Run("App refusal", func(t *testing.T) {
		h := fileHarness(t, world, demoSnapshot(t))
		h.overseer.configAnswer = func(liveCall) PlayerConfigFile {
			return PlayerConfigFile{Error: "the selected file is not a valid version-1 player config"}
		}

		complete := h.complete(t, "open_player_config", argsOf(t, &agentv1.OpenPlayerConfigRequest{
			Path: path, BasedOnAuthoringRevision: h.overseer.Snapshot().AuthoringRevision,
		}))

		requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED)
		assert.Equal(t, "Выбранный файл не является файлом игроков версии 1. Выберите другой файл или создайте новый.", complete.Error.GetMessage())
	})

	t.Run("no session", func(t *testing.T) {
		h := fileHarness(t, world, Snapshot{})

		complete := h.complete(t, "create_player_config", argsOf(t, &agentv1.CreatePlayerConfigRequest{Path: path}))

		requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION)
		assert.Empty(t, h.overseer.recordedFileCalls())
	})
}

// create_player_config links a player configuration on another volume, as
// the Overseer's NewPlayerConfig does: agent-only rules are prohibited
// (Constitution: Local Agent Access, parity). Only write_handout_pack needs
// the configuration on the session's volume (FR-042).
func TestCreatePlayerConfigOnAnotherVolumeLinksItAsTheOverseerDoes(t *testing.T) {
	h, fixture := newPackHarness(t, func(world *fileWorld, fixture packFixture) {
		world.rules.volume = fakeVolumes(filepath.Dir(fixture.configPath))
	})
	require.NoError(t, os.Remove(fixture.configPath))
	h.overseer.configAnswer = func(liveCall) PlayerConfigFile {
		// App writes the empty configuration and links it relative to the
		// session, as NewPlayerConfig does.
		assert.NoError(t, os.WriteFile(fixture.configPath, []byte(`{"version":1,"name":"players","roster":[]}`), 0o600))
		return PlayerConfigFile{OK: true, Path: fixture.configPath, Reference: packReference}
	}
	based := h.overseer.Snapshot().AuthoringRevision

	complete := h.complete(t, "create_player_config", argsOf(t, &agentv1.CreatePlayerConfigRequest{
		Path: fixture.configPath, BasedOnAuthoringRevision: based,
	}))

	require.False(t, complete.IsError(), "%v", complete.Error)
	result := complete.Result.(*agentv1.PlayerConfigFileResult)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, result.GetOutcome().GetConfirmation())
	assert.Equal(t, packReference, result.GetReference())
	assert.Equal(t, []liveCall{{method: "CreatePlayerConfigAt", args: []any{fixture.configPath, "", based}}},
		h.overseer.recordedFileCalls(), "App creates and links the file, whatever volume holds it")

	pack := h.complete(t, "write_handout_pack", argsOf(t, packRequest(fixture)))

	requireRefusal(t, pack, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_RELATIVE_LINK)
	_, err := os.Stat(fixture.cardPath)
	assert.ErrorIs(t, err, os.ErrNotExist, "the pack still needs the player configuration on the session's volume")
}

// fakeVolumes reports every path under one of others as on volume "usb" and
// every other path as on volume "disk", as different device IDs would.
func fakeVolumes(others ...string) func(string) (string, error) {
	return func(path string) (string, error) {
		if _, err := os.Stat(path); err != nil {
			return "", err
		}
		for _, other := range others {
			if path == other || strings.HasPrefix(path, other+string(filepath.Separator)) {
				return "usb", nil
			}
		}
		return "disk", nil
	}
}

// packFixture is quickstart J5's layout: a session under
// preparation/session-07/handouts that links the group's
// characters/players.json, and the run card beside the handouts.
type packFixture struct {
	sessionPath string
	configPath  string
	cardPath    string
	session     domain.Session
}

const packReference = "../../../characters/players.json"

func newPackHarness(t *testing.T, configure ...func(*fileWorld, packFixture)) (*serviceHarness, packFixture) {
	t.Helper()
	world := newFileWorld(t)
	group := world.mkdir(t, "campaign", "groups", "g1")
	require.NoError(t, os.MkdirAll(filepath.Join(group, "characters"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(group, "preparation", "session-07", "handouts"), 0o700))
	fixture := packFixture{
		sessionPath: filepath.Join(group, "preparation", "session-07", "handouts", "terminal-medbay.json"),
		configPath:  filepath.Join(group, "characters", "players.json"),
		cardPath:    filepath.Join(group, "preparation", "session-07", "terminal-medbay-run-card.md"),
		session:     demoSession(t),
	}
	fixture.session.PlayerConfig = packReference
	encoded, err := domain.EncodeSession(fixture.session)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(fixture.sessionPath, encoded, 0o600))
	require.NoError(t, os.WriteFile(fixture.configPath, []byte(`{"version":1,"name":"players","roster":[]}`), 0o600))
	for _, apply := range configure {
		apply(&world, fixture)
	}
	session := domain.CloneSession(fixture.session)
	h := fileHarness(t, world, Snapshot{
		Session: &session, SessionRevision: 4, AuthoringRevision: 3,
		Coordination: &domain.MasterCoordinationState{
			Revision:     9,
			PlayerConfig: &domain.PlayerConfigMetadata{Status: "loaded", Name: "players", FilePath: fixture.configPath, Version: 1},
			Roster: []domain.MasterRosterEntry{
				{ID: "spock", Name: "Спок", Intelligence: 8}, {ID: "kirk", Name: "Кирк", Intelligence: 6},
				{ID: "uhura", Name: "Ухура", Intelligence: 7},
			},
		},
	})
	h.overseer.setStatus(Status{SessionPath: fixture.sessionPath})
	h.overseer.check = SessionCheck{
		OK: true, SessionRevision: 4, AuthoringRevision: 3,
		Notes: []domain.SessionFinding{{
			Kind: domain.FindingKindUnusedTransition, Severity: domain.FindingSeverityNote,
			DeviceID: "reactor-main", TransitionID: "scram", Message: "Переход не запускают команды.",
		}},
	}
	return h, fixture
}

func packRequest(fixture packFixture) *agentv1.WriteHandoutPackRequest {
	return &agentv1.WriteHandoutPackRequest{
		RunCardPath:   new(fixture.cardPath),
		RunCardHeader: "---\ncampaign: g1\nsession: 7\n---",
		RunCardNotes: []*agentv1.RunCardNote{
			{Title: "Последствия в мире", Markdown: "Если игроки откроют гермодверь, *рейдеры* узнают об убежище."},
			{Markdown: "Секрет мастера: реактор на грани."},
		},
	}
}

func TestWriteHandoutPackWritesOnlyTheRunCard(t *testing.T) {
	h, fixture := newPackHarness(t)
	sessionBefore, err := os.ReadFile(fixture.sessionPath)
	require.NoError(t, err)
	request := packRequest(fixture)

	complete := h.complete(t, "write_handout_pack", argsOf(t, request))

	require.False(t, complete.IsError(), "%v", complete.Error)
	result := complete.Result.(*agentv1.HandoutPackResult)
	assert.True(t, result.GetOutcome().GetApplied())
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, result.GetOutcome().GetConfirmation(),
		"notes never block the pack and a new run card asks nothing")
	assert.Equal(t, packReference, result.GetPlayerConfigReference())
	assert.Empty(t, result.GetProblems())

	wantCard := runcard.Render(runcard.Input{
		Session: fixture.session, Characters: 3, Header: request.GetRunCardHeader(),
		Notes: []runcard.Note{
			{Title: "Последствия в мире", Markdown: "Если игроки откроют гермодверь, *рейдеры* узнают об убежище."},
			{Markdown: "Секрет мастера: реактор на грани."},
		},
	})
	assert.Equal(t, []*agentv1.WrittenFile{
		{Path: fixture.sessionPath, Kind: agentv1.WrittenFileKind_WRITTEN_FILE_KIND_SESSION, Bytes: uint64(len(sessionBefore))},
		{Path: fixture.cardPath, Kind: agentv1.WrittenFileKind_WRITTEN_FILE_KIND_RUN_CARD, Bytes: uint64(len(wantCard))},
	}, stripProtoState(result.GetFiles()))

	assert.Equal(t, []string{"SavedSession", "WriteRunCard"}, fileMethods(h.overseer.recordedFileCalls()),
		"the pack verifies the session and writes only the run card")
	cards := h.overseer.writtenRunCards()
	require.Len(t, cards, 1)
	assert.Equal(t, fixture.cardPath, cards[0].path)
	assert.Equal(t, string(wantCard), string(cards[0].data))
	assert.True(t, strings.HasPrefix(string(cards[0].data), request.GetRunCardHeader()+"\n"), "the header comes first, verbatim")
	assert.Contains(t, string(cards[0].data), "## Последствия в мире\n\nЕсли игроки откроют гермодверь, *рейдеры* узнают об убежище.")
	assert.Contains(t, string(cards[0].data), "Секрет мастера: реактор на грани.")

	sessionAfter, err := os.ReadFile(fixture.sessionPath)
	require.NoError(t, err)
	assert.Equal(t, sessionBefore, sessionAfter, "the pack never writes the session")
	encoded, err := domain.EncodeSession(*h.overseer.Snapshot().Session)
	require.NoError(t, err)
	assert.Equal(t, encoded, sessionAfter, "the session file is domain.EncodeSession of the canonical session")
	for _, text := range []string{"campaign: g1", "рейдеры", "Секрет мастера", "Последствия в мире"} {
		assert.NotContains(t, string(sessionAfter), text, "GM text never reaches the session file")
	}
	assert.Empty(t, h.overseer.savedSessions(), "the pack saves no session of its own")
	assert.Positive(t, h.overseer.savedDeadline)
	assert.LessOrEqual(t, h.overseer.savedDeadline, sessionSaveTimeout, "the autosave wait is bounded to 2 s")
}

func TestWriteHandoutPackWithoutARunCardOnlyChecksTheSession(t *testing.T) {
	h, fixture := newPackHarness(t)

	complete := h.complete(t, "write_handout_pack", `{}`)

	require.False(t, complete.IsError(), "%v", complete.Error)
	result := complete.Result.(*agentv1.HandoutPackResult)
	require.Len(t, result.GetFiles(), 1)
	assert.Equal(t, fixture.sessionPath, result.GetFiles()[0].GetPath())
	assert.Equal(t, agentv1.WrittenFileKind_WRITTEN_FILE_KIND_SESSION, result.GetFiles()[0].GetKind())
	assert.Empty(t, h.overseer.writtenRunCards())
}

func TestWriteHandoutPackOverAnExistingRunCardNamesItAndADeclineWritesNothing(t *testing.T) {
	for _, decision := range []Decision{DecisionDecline, DecisionConfirm} {
		t.Run(decisionLabel(decision), func(t *testing.T) {
			h, fixture := newPackHarness(t)
			require.NoError(t, os.WriteFile(fixture.cardPath, []byte("old card"), 0o600))

			message, complete := h.confirmCall(t, "write_handout_pack", argsOf(t, packRequest(fixture)), decision)

			assert.Contains(t, message, "Файл "+fixture.cardPath+" уже существует и будет перезаписан", "rule G names the run card")
			require.False(t, complete.IsError(), "%v", complete.Error)
			stored, err := os.ReadFile(fixture.cardPath)
			require.NoError(t, err)
			if decision == DecisionDecline {
				assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcomeOf(t, complete.Result).GetConfirmation())
				assert.Equal(t, "old card", string(stored), "a decline writes nothing")
				assert.Empty(t, h.overseer.recordedFileCalls(), "a decline neither verifies nor writes")
				return
			}
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcomeOf(t, complete.Result).GetConfirmation())
			result := complete.Result.(*agentv1.HandoutPackResult)
			require.Len(t, result.GetFiles(), 2)
			assert.True(t, result.GetFiles()[1].GetOverwritten())
			assert.Contains(t, string(stored), "# Карточка показа: ")
		})
	}
}

func TestWriteHandoutPackRefusesReportedProblemsAndWritesNothing(t *testing.T) {
	tests := map[string]domain.SessionFinding{
		"missing player configuration": {
			Kind: domain.FindingKindPlayerConfigMissing, Severity: domain.FindingSeverityProblem,
			Message: "Сессия не связана с файлом игроков.",
		},
		"unrecoverable block": {
			Kind: domain.FindingKindUnrecoverableBlock, Severity: domain.FindingSeverityProblem,
			ConditionID: "door-offline", DeviceID: "vault-door-main", Message: "Неисправность блокирует игроков — тупик.",
		},
		"validation": {
			Kind: domain.FindingKindValidation, Severity: domain.FindingSeverityProblem,
			Message: "Смотритель отклонит сессию: name must not be blank",
		},
	}
	for name, problem := range tests {
		t.Run(name, func(t *testing.T) {
			h, fixture := newPackHarness(t)
			h.overseer.check.Problems = []domain.SessionFinding{problem}

			complete := h.complete(t, "write_handout_pack", argsOf(t, packRequest(fixture)))

			requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED)
			result := complete.Result.(*agentv1.HandoutPackResult)
			require.Len(t, result.GetProblems(), 1, "Claude receives every problem")
			assert.Equal(t, sessionFindingToProto(problem), result.GetProblems()[0])
			assert.False(t, result.GetOutcome().GetApplied())
			assert.Empty(t, h.overseer.recordedFileCalls(), "a problem writes nothing")
			_, err := os.Stat(fixture.cardPath)
			assert.ErrorIs(t, err, os.ErrNotExist)
		})
	}

	t.Run("no session", func(t *testing.T) {
		h, fixture := newPackHarness(t)
		h.overseer.set(Snapshot{})
		h.overseer.check = SessionCheck{}

		complete := h.complete(t, "write_handout_pack", argsOf(t, packRequest(fixture)))

		requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION)
		assert.Empty(t, h.overseer.recordedFileCalls())
	})
}

func TestWriteHandoutPackNeedsARelativeLinkOnOneVolume(t *testing.T) {
	tests := map[string]struct {
		// reference replaces the session's link when set.
		reference func(packFixture) string
		configure func(*fileWorld, packFixture)
		// removeConfig deletes the player configuration's file.
		removeConfig bool
	}{
		"absolute reference": {
			reference: func(fixture packFixture) string { return fixture.configPath },
		},
		"reference to another file": {
			reference: func(packFixture) string { return "../../../characters/other.json" },
		},
		"player configuration on another volume": {
			configure: func(world *fileWorld, fixture packFixture) {
				world.rules.volume = fakeVolumes(filepath.Dir(fixture.configPath))
			},
		},
		"player configuration gone": {removeConfig: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			var options []func(*fileWorld, packFixture)
			if tt.configure != nil {
				options = append(options, tt.configure)
			}
			h, fixture := newPackHarness(t, options...)
			if tt.removeConfig {
				require.NoError(t, os.Remove(fixture.configPath))
			}
			if tt.reference != nil {
				snapshot := h.overseer.Snapshot()
				snapshot.Session.PlayerConfig = tt.reference(fixture)
				h.overseer.set(snapshot)
			}

			complete := h.complete(t, "write_handout_pack", argsOf(t, packRequest(fixture)))

			requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_RELATIVE_LINK)
			assert.Empty(t, h.overseer.recordedFileCalls(), "players.json is neither copied nor written, and no run card is written")
			_, err := os.Stat(fixture.cardPath)
			assert.ErrorIs(t, err, os.ErrNotExist)
		})
	}
}

func TestWriteHandoutPackVerifiesTheSessionIsSavedAtItsOwnPath(t *testing.T) {
	tests := map[string]struct {
		configure func(*fakeOverseer)
		code      agentv1.AgentErrorCode
		methods   []string
	}{
		"file differs from the open session": {
			configure: func(o *fakeOverseer) { o.savedFile = []byte(`{"version":1}`) },
			code:      agentv1.AgentErrorCode_AGENT_ERROR_CODE_PERSISTENCE_FAILED,
			methods:   []string{"SavedSession"},
		},
		"autosave does not finish in time": {
			configure: func(o *fakeOverseer) { o.savedErr = context.DeadlineExceeded },
			code:      agentv1.AgentErrorCode_AGENT_ERROR_CODE_PERSISTENCE_FAILED,
			methods:   []string{"SavedSession"},
		},
		"another session opened meanwhile": {
			configure: func(o *fakeOverseer) { o.savedPath = "/elsewhere/other.json" },
			code:      agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			methods:   []string{"SavedSession"},
		},
		"run card write fails": {
			configure: func(o *fakeOverseer) { o.writeErr = os.ErrPermission },
			code:      agentv1.AgentErrorCode_AGENT_ERROR_CODE_PERSISTENCE_FAILED,
			methods:   []string{"SavedSession", "WriteRunCard"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h, fixture := newPackHarness(t)
			h.overseer.mu.Lock()
			tt.configure(h.overseer)
			h.overseer.mu.Unlock()

			complete := h.complete(t, "write_handout_pack", argsOf(t, packRequest(fixture)))

			requireRefusal(t, complete, tt.code)
			assert.Equal(t, tt.methods, fileMethods(h.overseer.recordedFileCalls()))
			_, err := os.Stat(fixture.cardPath)
			assert.ErrorIs(t, err, os.ErrNotExist, "nothing is written")
		})
	}
}

// A session file holds the open session when it decodes to it, however it is
// formatted: a session opened from a file written by hand or by an older
// version is saved until its first change (FR-041).
func TestWriteHandoutPackAcceptsTheOpenSessionInAnyFormatting(t *testing.T) {
	tests := map[string]struct {
		file func(t *testing.T, session domain.Session) []byte
		code agentv1.AgentErrorCode
	}{
		"the same session indented differently": {
			file: func(t *testing.T, session domain.Session) []byte {
				encoded, err := domain.EncodeSession(session)
				require.NoError(t, err)
				var compact bytes.Buffer
				require.NoError(t, json.Compact(&compact, encoded))
				return compact.Bytes()
			},
		},
		"a session that differs": {
			file: func(t *testing.T, session domain.Session) []byte {
				session.Terminals[0].Name = "Чужой терминал"
				encoded, err := domain.EncodeSession(session)
				require.NoError(t, err)
				return encoded
			},
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_PERSISTENCE_FAILED,
		},
		"a file that is no session": {
			file: func(*testing.T, domain.Session) []byte { return []byte(`{"version":1}`) },
			code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_PERSISTENCE_FAILED,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h, fixture := newPackHarness(t)
			h.overseer.mu.Lock()
			h.overseer.savedFile = tt.file(t, domain.CloneSession(fixture.session))
			h.overseer.mu.Unlock()

			complete := h.complete(t, "write_handout_pack", argsOf(t, packRequest(fixture)))

			if tt.code != agentv1.AgentErrorCode_AGENT_ERROR_CODE_UNSPECIFIED {
				requireRefusal(t, complete, tt.code)
				assert.Empty(t, h.overseer.writtenRunCards(), "nothing is written")
				return
			}
			require.False(t, complete.IsError(), "%v", complete.Error)
			assert.Len(t, h.overseer.writtenRunCards(), 1)
		})
	}
}

func decisionLabel(decision Decision) string {
	if decision == DecisionConfirm {
		return "confirmed"
	}
	return "declined"
}

func fileMethods(calls []liveCall) []string {
	methods := make([]string, 0, len(calls))
	for _, call := range calls {
		methods = append(methods, call.method)
	}
	return methods
}

// stripProtoState returns files as fresh messages, so assert.Equal compares
// their fields only.
func stripProtoState(files []*agentv1.WrittenFile) []*agentv1.WrittenFile {
	stripped := make([]*agentv1.WrittenFile, 0, len(files))
	for _, file := range files {
		stripped = append(stripped, &agentv1.WrittenFile{
			Path: file.GetPath(), Kind: file.GetKind(), Bytes: file.GetBytes(), Overwritten: file.GetOverwritten(),
		})
	}
	return stripped
}

// overseerErrorTable matches one area of OVERSEER_ERROR_MESSAGES in
// overseer.js: its general message and its byText entries.
func overseerErrorTable(t *testing.T, source, area string) fileMessages {
	t.Helper()
	start := strings.Index(source, "  '"+area+"': Object.freeze({")
	require.GreaterOrEqual(t, start, 0, "overseer.js has no %s error area", area)
	end := strings.Index(source[start:], "\n  }),")
	require.Positive(t, end)
	entry := regexp.MustCompile(`^'([^']+)': '([^']*)',$`)
	general := regexp.MustCompile(`^general: '([^']*)',$`)
	table := fileMessages{byText: make(map[string]string)}
	for line := range strings.SplitSeq(source[start:start+end], "\n") {
		line = strings.TrimSpace(line)
		if match := general.FindStringSubmatch(line); match != nil {
			table.general = match[1]
			continue
		}
		if match := entry.FindStringSubmatch(line); match != nil {
			table.byText[match[1]] = match[2]
		}
	}
	return table
}

// TestFileErrorMessagesMatchTheOverseer keeps the messages of the file tools
// identical to the Overseer's, so Claude reads what the GM reads (FR-017).
func TestFileErrorMessagesMatchTheOverseer(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "frontend", "overseer", "src", "overseer.js"))
	require.NoError(t, err)
	assert.Equal(t, overseerErrorTable(t, string(source), "session"), sessionFileMessages)
	assert.Equal(t, overseerErrorTable(t, string(source), "player-config"), playerConfigFileMessages)
	assert.Equal(t, "Сессия не открыта. Откройте или создайте сессию.", playerConfigFileMessages.message("there is no active session"),
		"a message is found in every area, as overseerErrorMessage looks it up")
}

func TestSavedSessionTimeoutIsTwoSeconds(t *testing.T) {
	assert.Equal(t, 2*time.Second, sessionSaveTimeout)
}

func TestWriteHandoutPackChecksAgainAfterTheGMConfirms(t *testing.T) {
	h, fixture := newPackHarness(t)
	require.NoError(t, os.WriteFile(fixture.cardPath, []byte("old card"), 0o600))
	arguments := argsOf(t, packRequest(fixture))
	first := h.call(t, "write_handout_pack", arguments, dialogOnly)
	require.NotNil(t, first.InputRequired)

	// While the GM decides, the session gains a problem.
	h.overseer.mu.Lock()
	h.overseer.check.Problems = []domain.SessionFinding{{
		Kind: domain.FindingKindGroupMembership, Severity: domain.FindingSeverityProblem, TerminalID: "t_demo2",
		Message: "Терминал не входит ни в одну группу.",
	}}
	h.overseer.mu.Unlock()
	result, err := h.svc.CallTool(t.Context(), ToolCall{
		Tool: "write_handout_pack", Arguments: []byte(arguments), Capabilities: dialogOnly,
		Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
	})

	require.NoError(t, err)
	require.NotNil(t, result.Complete)
	requireRefusal(t, *result.Complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED)
	assert.Len(t, result.Complete.Result.(*agentv1.HandoutPackResult).GetProblems(), 1)
	assert.Empty(t, h.overseer.recordedFileCalls(), "nothing is verified or written")
	stored, err := os.ReadFile(fixture.cardPath)
	require.NoError(t, err)
	assert.Equal(t, "old card", string(stored))
}

// TestWriteHandoutPackBindsToTheSessionClaudePrepared covers FR-029 for the
// pack (contracts/agent-tools.md #18): a pack based on the authoring revision
// and document Claude prepared is refused as STALE, writing nothing, once
// the session changed or another document opened, before asking, while the
// GM decides, or while the session saves; a pack of the prepared session
// reports the revisions it covers.
func TestWriteHandoutPackBindsToTheSessionClaudePrepared(t *testing.T) {
	prepare := func(t *testing.T) (*serviceHarness, packFixture, Snapshot, *agentv1.WriteHandoutPackRequest) {
		t.Helper()
		h, fixture := newPackHarness(t)
		prepared := h.overseer.Snapshot()
		prepared.Document = 5
		h.overseer.set(prepared)
		request := packRequest(fixture)
		request.BasedOnAuthoringRevision = new(prepared.AuthoringRevision)
		request.BasedOnDocument = new(prepared.Document)
		return h, fixture, prepared, request
	}
	edited := func(s Snapshot) Snapshot {
		s.AuthoringRevision++
		s.SessionRevision++
		return s
	}

	t.Run("the prepared session reports its revisions", func(t *testing.T) {
		h, fixture, prepared, request := prepare(t)

		complete := h.complete(t, "write_handout_pack", argsOf(t, request))

		require.False(t, complete.IsError(), "%v", complete.Error)
		revisions := complete.Result.(*agentv1.HandoutPackResult).GetRevisions()
		assert.Equal(t, prepared.AuthoringRevision, revisions.GetAuthoringRevision())
		assert.Equal(t, prepared.Document, revisions.GetDocument())
		assert.FileExists(t, fixture.cardPath)
	})

	refusedAtOnce := map[string]func(Snapshot) Snapshot{
		"an edit since then": edited,
		"another document":   openCopy,
	}
	for name, change := range refusedAtOnce {
		t.Run(name+" refuses it at once", func(t *testing.T) {
			h, fixture, prepared, request := prepare(t)
			h.overseer.set(change(prepared))

			complete := h.complete(t, "write_handout_pack", argsOf(t, request))

			requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE)
			assert.Empty(t, h.overseer.recordedFileCalls(), "nothing is verified or written")
			assert.NoFileExists(t, fixture.cardPath)
		})
	}

	t.Run("an edit while the GM decides withdraws the overwrite", func(t *testing.T) {
		h, fixture, prepared, request := prepare(t)
		require.NoError(t, os.WriteFile(fixture.cardPath, []byte("old card"), 0o600))
		asked := h.call(t, "write_handout_pack", argsOf(t, request), dialogOnly)
		require.NotNil(t, asked.InputRequired)

		h.overseer.set(edited(prepared))
		h.svc.OnState(edited(prepared))

		p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
		require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
		withdrawn := h.svc.resultOf(p).Result.(*agentv1.HandoutPackResult).GetOutcome()
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, withdrawn.GetError().GetCode(), "the withdrawal names the change")
		assert.Empty(t, h.overseer.recordedFileCalls())
		stored, err := os.ReadFile(fixture.cardPath)
		require.NoError(t, err)
		assert.Equal(t, "old card", string(stored))
	})

	t.Run("an edit while the session saves refuses it", func(t *testing.T) {
		h, fixture, prepared, request := prepare(t)
		h.overseer.beforeSaved = func() { h.overseer.set(edited(prepared)) }

		complete := h.complete(t, "write_handout_pack", argsOf(t, request))

		requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE)
		assert.Equal(t, []string{"SavedSession"}, fileMethods(h.overseer.recordedFileCalls()), "no run card is written")
		assert.NoFileExists(t, fixture.cardPath)
	})
}

// renamedTerminal returns s with its first terminal renamed and both
// revisions advanced, as an Overseer edit leaves it.
func renamedTerminal(s Snapshot) Snapshot {
	session := domain.CloneSession(*s.Session)
	session.Terminals[0].Name = "Переименованный терминал"
	s.Session = &session
	s.SessionRevision++
	s.AuthoringRevision++
	return s
}

// TestWriteHandoutPackRendersTheSessionItChecked covers FR-041 for a pack
// without based_on_*: an edit that lands between the session check and the
// saved session refuses the pack as STALE, so it never renders a revision
// the check did not cover.
func TestWriteHandoutPackRendersTheSessionItChecked(t *testing.T) {
	h, fixture := newPackHarness(t)
	checked := h.overseer.Snapshot()
	h.overseer.beforeSaved = func() { h.overseer.set(renamedTerminal(checked)) }

	complete := h.complete(t, "write_handout_pack", argsOf(t, packRequest(fixture)))

	requireRefusal(t, complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE)
	assert.Equal(t, []string{"SavedSession"}, fileMethods(h.overseer.recordedFileCalls()), "no run card is written")
	assert.NoFileExists(t, fixture.cardPath)
}

// TestWriteHandoutPackOverwriteBindsToTheCheckedSession covers FR-036 for a
// pack without based_on_*: the GM confirms overwriting the run card of the
// session open when asked, so an edit or another document while the GM
// decides withdraws the confirmation, and one right before it applies
// refuses it as STALE, writing nothing.
func TestWriteHandoutPackOverwriteBindsToTheCheckedSession(t *testing.T) {
	changes := map[string]func(Snapshot) Snapshot{
		"an edit":          renamedTerminal,
		"another document": openCopy,
	}
	for name, change := range changes {
		t.Run(name+" while the GM decides withdraws it", func(t *testing.T) {
			h, fixture := newPackHarness(t)
			require.NoError(t, os.WriteFile(fixture.cardPath, []byte("old card"), 0o600))
			asked := h.call(t, "write_handout_pack", argsOf(t, packRequest(fixture)), dialogOnly)
			require.NotNil(t, asked.InputRequired)

			changed := change(h.overseer.Snapshot())
			h.overseer.set(changed)
			h.svc.OnState(changed)

			p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
			require.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
			withdrawn := h.svc.resultOf(p).Result.(*agentv1.HandoutPackResult).GetOutcome()
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, withdrawn.GetError().GetCode(), "the withdrawal names the change")
			assert.Empty(t, h.overseer.recordedFileCalls())
			stored, err := os.ReadFile(fixture.cardPath)
			require.NoError(t, err)
			assert.Equal(t, "old card", string(stored))
		})

		t.Run(name+" before it applies refuses it", func(t *testing.T) {
			h, fixture := newPackHarness(t)
			require.NoError(t, os.WriteFile(fixture.cardPath, []byte("old card"), 0o600))
			arguments := argsOf(t, packRequest(fixture))
			asked := h.call(t, "write_handout_pack", arguments, dialogOnly)
			require.NotNil(t, asked.InputRequired)

			h.overseer.set(change(h.overseer.Snapshot()))
			result, err := h.svc.CallTool(t.Context(), ToolCall{
				Tool: "write_handout_pack", Arguments: []byte(arguments), Capabilities: dialogOnly,
				Continuation: &Continuation{ConfirmationID: asked.InputRequired.ConfirmationID, Decision: DecisionConfirm},
			})

			require.NoError(t, err)
			require.NotNil(t, result.Complete)
			requireRefusal(t, *result.Complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcomeOf(t, result.Complete.Result).GetConfirmation())
			assert.Empty(t, h.overseer.recordedFileCalls())
			stored, err := os.ReadFile(fixture.cardPath)
			require.NoError(t, err)
			assert.Equal(t, "old card", string(stored))
		})
	}
}

func TestCreateSessionOverAFileWhileASessionIsOpenNamesBoth(t *testing.T) {
	world := newFileWorld(t)
	path := filepath.Join(world.mkdir(t, "campaign"), "medbay.json")
	require.NoError(t, os.WriteFile(path, []byte("old content"), 0o600))
	h := fileHarness(t, world, demoSnapshot(t))
	based := h.overseer.Snapshot().AuthoringRevision

	message, complete := h.confirmCall(t, "create_session", argsOf(t, &agentv1.CreateSessionRequest{
		Path: path, BasedOnAuthoringRevision: based,
	}), DecisionConfirm)

	assert.Contains(t, message, "Создать сессию «medbay» в файле "+path)
	assert.Contains(t, message, "Открытая сессия: «Убежище 76 — День Возрождения» → «medbay»")
	assert.Contains(t, message, overwriteLine(path))
	require.False(t, complete.IsError(), "%v", complete.Error)
	assert.Equal(t, []liveCall{{method: "CreateSessionAt", args: []any{path, "", based}}}, h.overseer.recordedFileCalls(),
		"App receives the revision the GM confirmed the replacement at")
}

// TestWriteHandoutPackConfirmedAfterTheSessionClosedIsRefused: the overwrite
// is bound to the session open when the GM was asked, so confirming it once
// that session closed refuses it as STALE.
func TestWriteHandoutPackConfirmedAfterTheSessionClosedIsRefused(t *testing.T) {
	h, fixture := newPackHarness(t)
	require.NoError(t, os.WriteFile(fixture.cardPath, []byte("old card"), 0o600))
	arguments := argsOf(t, packRequest(fixture))
	first := h.call(t, "write_handout_pack", arguments, dialogOnly)
	require.NotNil(t, first.InputRequired)

	h.overseer.set(Snapshot{})
	result, err := h.svc.CallTool(t.Context(), ToolCall{
		Tool: "write_handout_pack", Arguments: []byte(arguments), Capabilities: dialogOnly,
		Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
	})

	require.NoError(t, err)
	require.NotNil(t, result.Complete)
	requireRefusal(t, *result.Complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcomeOf(t, result.Complete.Result).GetConfirmation())
	assert.Empty(t, h.overseer.recordedFileCalls())
}
