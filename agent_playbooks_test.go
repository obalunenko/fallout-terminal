package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// The example format of contracts/playbooks.md, validation item 5: every
// ```json fence names its tool and the expected outcome, «ok» or an
// AgentErrorCode without its prefix. The playbooks package checks the format
// strictly (TestPlaybookExamplesParseAsToolRequests); this test runs the
// examples.
var (
	playbookFencePattern = regexp.MustCompile("^```json tool=([a-z_]+) expect=([A-Z_]+|ok)$")
	// playbookDirPattern is the {{dir}} placeholder with the path after it.
	playbookDirPattern = regexp.MustCompile(`\{\{dir\}\}((?:/[^"\\/]+)*)`)
	// playbookPlaceholderPattern is any other placeholder.
	playbookPlaceholderPattern = regexp.MustCompile(`\{\{([A-Za-z]+)\}\}`)
)

// livePlaybooks are the playbooks whose examples start from the live scene;
// the others start from the preparation scene (see newPlaybookScene).
var livePlaybooks = map[string]bool{"run-live-game": true}

type playbookExample struct {
	location  string
	tool      string
	expect    string
	arguments string
}

// playbookExamplesOf returns the ```json examples of one playbook file in
// document order.
func playbookExamplesOf(t *testing.T, uri, content string) []playbookExample {
	t.Helper()
	var (
		examples []playbookExample
		open     *playbookExample
		body     strings.Builder
	)
	for number, line := range strings.Split(content, "\n") {
		switch {
		case open != nil && line == "```":
			open.arguments = body.String()
			examples = append(examples, *open)
			open = nil
		case open != nil:
			body.WriteString(line + "\n")
		case strings.HasPrefix(line, "```json"):
			match := playbookFencePattern.FindStringSubmatch(line)
			require.NotNil(t, match, "%s:%d: malformed example fence %q", uri, number+1, line)
			open = &playbookExample{location: uri + ":" + strconv.Itoa(number+1), tool: match[1], expect: match[2]}
			body.Reset()
		}
	}
	require.Nil(t, open, "%s: an example fence is never closed", uri)
	return examples
}

// TestPlaybookExamplesPassTheShippingValidation is validation item 5 of
// contracts/playbooks.md (FR-050, SC-009). Every ```json example of every
// embedded playbook runs through the real agent.Service with the tools
// registerAgentTools registers, the agentOverseer port, and an *App over
// production session, player-configuration, live, and coordination services
// on the real file system, over a fresh copy of sessions/demo.json with the
// roster of sessions/demo-players.json.
//
// Rules:
//   - Each playbook file is one flow: its examples run in document order
//     against one fresh copy of the demo, so an example may build on the ones
//     before it in the same file. No state crosses files.
//   - Placeholders are filled the way the playbooks tell Claude to fill them:
//     {{dir}} is the campaign folder that holds demo.json, demo-players.json,
//     and players.json; the revisions and {{document}} come from get_status; {{lastSequence}},
//     {{broadcastId}}, and {{requestId}} come from get_situation.
//   - expect=ok: the call ends without an error and reports no check
//     problem; a change also applies and reports no validation or facility
//     issue. When the call asks for the GM's confirmation, the test confirms
//     as the GM.
//     A wait_for_game_event runs as a task, and another player then joins
//     with a free character, which must end the wait with a match.
//   - expect=<CODE>: the call fails with AGENT_ERROR_CODE_<CODE>.
func TestPlaybookExamplesPassTheShippingValidation(t *testing.T) {
	t.Parallel()
	manifest, err := playbooks.New("9.9.9")
	require.NoError(t, err)
	perSkill := make(map[string]int)
	for _, skill := range manifest.Skills() {
		for _, file := range skill.Files {
			content, ok := manifest.Lookup(file.URI)
			require.True(t, ok)
			examples := playbookExamplesOf(t, file.URI, content)
			perSkill[skill.Name] += len(examples)
			if len(examples) == 0 {
				continue
			}
			name := strings.TrimPrefix(file.URI, "skill://")
			live := livePlaybooks[skill.Name]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				scene := newPlaybookScene(t, live)
				for _, example := range examples {
					scene.run(t, example)
				}
			})
		}
	}
	total := 0
	for _, skill := range manifest.Skills() {
		require.Positive(t, perSkill[skill.Name], "playbook %q has no example", skill.Name)
		total += perSkill[skill.Name]
	}
	t.Logf("running %d playbook examples: %v", total, perSkill)
}

// playbookScene is the application state a playbook file's examples run in.
type playbookScene struct {
	j5Fixture
	// dir is the campaign folder {{dir}} names.
	dir string
	// controller is the logical session of the scene's controlling player,
	// or "" outside the live scene.
	controller domain.LogicalSessionID
}

// newPlaybookScene opens a fresh copy of the demo session at
// <campaign>/demo.json with its roster loaded and no broadcast: the
// preparation scene. The live scene then starts the broadcast, makes
// «Терминал смотрителя — Убежище 76» active, and has Пайпер Райт take
// control, open «ПРОТОКОЛ ВЫХОДА», and request «Открыть выход и подать
// сигнал», which waits for the GM.
func newPlaybookScene(t *testing.T, live bool) playbookScene {
	t.Helper()
	scene := playbookScene{j5Fixture: newJ5Fixture(t)}
	scene.dir = filepath.Join(scene.root, "campaign")
	demo, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	players, err := os.ReadFile("sessions/demo-players.json")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(scene.dir, "demo.json"), demo, 0o600))
	for _, name := range []string{"demo-players.json", "players.json"} {
		require.NoError(t, os.WriteFile(filepath.Join(scene.dir, name), players, 0o600))
	}
	opened := scene.overseer.OpenSessionAt(t.Context(), filepath.Join(scene.dir, "demo.json"), 0)
	require.True(t, opened.OK, "OpenSessionAt() = %#v", opened)
	require.Len(t, scene.overseer.Snapshot().Coordination.Roster, 4, "the demo roster is loaded")
	if !live {
		return scene
	}

	require.True(t, scene.app.StartBroadcast().OK)
	connection, controller := scene.join(t, "controller", "demo_scout")
	scene.controller = controller
	require.True(t, scene.app.SetActiveController(string(controller)).OK)
	terminal := terminalForSessionState(scene.sessions.Snapshot().Session, "t_demo1")
	require.NotNil(t, terminal)
	activated := scene.app.RequestTerminalActivation(LiveTerminalPayload{
		TerminalID: terminal.ID, TerminalName: terminal.Name, Tree: terminal.Root,
		HackLevel: terminal.HackLevel, IntroText: terminal.IntroText,
	})
	require.True(t, activated.OK, "RequestTerminalActivation() = %#v", activated)
	require.True(t, scene.navigate(t, connection, "scene-enter", "enter", "n_folder_actions").Accepted)
	require.True(t, scene.navigate(t, connection, "scene-request", "command", "n_cmd_open_evacuation").Accepted)
	require.NotNil(t, scene.coordination.Snapshot().PendingCommandExecution, "the request waits for the GM")
	return scene
}

// join connects a player who takes character in the running broadcast and
// returns the connection and its logical session.
func (scene playbookScene) join(t *testing.T, name string, character domain.CharacterID) (domain.ConnectionID, domain.LogicalSessionID) {
	t.Helper()
	state := scene.coordination.Snapshot()
	require.NotNil(t, state.Broadcast, "a broadcast runs")
	connection := domain.ConnectionID("playbook-" + name)
	session := scene.coordination.CreateSession(connection)
	selected := scene.coordination.SelectCharacter(controlservice.CharacterSelection{
		ConnectionID: connection, SessionID: session.SessionID, RequestID: "select-" + name,
		BroadcastID: state.Broadcast.ID, CharacterID: character,
	})
	require.True(t, selected.Accepted, "SelectCharacter() = %#v", selected)
	return connection, session.SessionID
}

// navigate dispatches one navigation of a player on the active terminal.
func (scene playbookScene) navigate(t *testing.T, connection domain.ConnectionID, requestID, action, nodeID string) domain.ActionResult {
	t.Helper()
	state := scene.coordination.Snapshot()
	return scene.coordination.DispatchPlayerAction(connection, domain.RuntimeCommand{
		RequestID: requestID, BroadcastID: state.Broadcast.ID, TerminalID: *state.Broadcast.ActiveTerminalID,
		Kind: domain.RuntimeCommandNavigate, Action: action, NodeID: nodeID,
	})
}

// read calls a read-only tool and returns its result.
func (scene playbookScene) read(t *testing.T, tool string) proto.Message {
	t.Helper()
	result, err := scene.tools.service.CallTool(t.Context(), agent.ToolCall{Tool: tool})
	require.NoError(t, err)
	require.NotNil(t, result.Complete, "%s must answer at once", tool)
	require.False(t, result.Complete.IsError(), "%s: %v", tool, result.Complete.Error)
	return result.Complete.Result
}

// fill replaces the placeholders of arguments with values from live state.
func (scene playbookScene) fill(t *testing.T, example playbookExample) string {
	t.Helper()
	arguments := playbookDirPattern.ReplaceAllStringFunc(example.arguments, func(match string) string {
		rest := playbookDirPattern.FindStringSubmatch(match)[1]
		encoded, err := json.Marshal(filepath.Join(scene.dir, filepath.FromSlash(rest)))
		require.NoError(t, err)
		return strings.Trim(string(encoded), `"`)
	})
	values := make(map[string]string)
	if playbookPlaceholderPattern.MatchString(arguments) {
		revisions := scene.read(t, "get_status").(*agentv1.StatusResult).GetRevisions()
		values["authoringRevision"] = strconv.FormatUint(revisions.GetAuthoringRevision(), 10)
		values["sessionRevision"] = strconv.FormatUint(revisions.GetSessionRevision(), 10)
		values["facilityRevision"] = strconv.FormatUint(revisions.GetFacilityRevision(), 10)
		values["document"] = strconv.FormatUint(revisions.GetDocument(), 10)
	}
	if strings.Contains(arguments, "{{lastSequence}}") || strings.Contains(arguments, "{{broadcastId}}") ||
		strings.Contains(arguments, "{{requestId}}") {
		situation := scene.read(t, "get_situation").(*agentv1.GameSituation)
		values["lastSequence"] = strconv.FormatUint(situation.GetLastSequence(), 10)
		values["broadcastId"] = situation.GetRevisions().GetBroadcastId()
		for _, pending := range situation.GetPending() {
			if id := pending.GetCommandExecution().GetRequestId() + pending.GetTerminalNavigation().GetRequestId(); id != "" {
				values["requestId"] = id
			}
		}
	}
	return playbookPlaceholderPattern.ReplaceAllStringFunc(arguments, func(match string) string {
		name := playbookPlaceholderPattern.FindStringSubmatch(match)[1]
		value, ok := values[name]
		require.True(t, ok, "%s: no value for %s", example.location, match)
		return value
	})
}

// run runs one example and checks its expected outcome.
func (scene playbookScene) run(t *testing.T, example playbookExample) {
	t.Helper()
	arguments := json.RawMessage(scene.fill(t, example))
	var complete agent.Complete
	if example.tool == "wait_for_game_event" {
		complete = scene.wait(t, example, arguments)
	} else {
		complete = scene.call(t, example, arguments)
	}

	if example.expect != "ok" {
		require.True(t, complete.IsError(), "%s: %s succeeded, want %s", example.location, example.tool, example.expect)
		require.Equal(t, "AGENT_ERROR_CODE_"+example.expect, complete.Error.GetCode().String(),
			"%s: %s: %s", example.location, example.tool, complete.Error.GetMessage())
		return
	}
	require.False(t, complete.IsError(), "%s: %s: %v", example.location, example.tool, complete.Error)
	// A change must apply and leave no validation or facility issue. A read
	// reports the session as it is, with the check's notes, so only a check
	// problem fails it.
	issues := []protoreflect.Name{"problems"}
	if outcome, ok := complete.Result.(interface{ GetOutcome() *agentv1.ActionOutcome }); ok {
		require.True(t, outcome.GetOutcome().GetApplied(), "%s: %s applied nothing: %v", example.location, example.tool, outcome.GetOutcome())
		issues = append(issues, "validation", "facility_issues")
	}
	result := complete.Result.ProtoReflect()
	for _, field := range issues {
		if fd := result.Descriptor().Fields().ByName(field); fd != nil {
			require.Zero(t, result.Get(fd).List().Len(), "%s: %s reports %s: %v", example.location, example.tool, field, complete.Result)
		}
	}
}

// call runs a tool as a client with dialogs and, when the call asks for the
// GM's confirmation, confirms it as the GM would.
func (scene playbookScene) call(t *testing.T, example playbookExample, arguments json.RawMessage) agent.Complete {
	t.Helper()
	dialog := agent.Capabilities{ElicitationForm: true}
	result, err := scene.tools.service.CallTool(t.Context(), agent.ToolCall{Tool: example.tool, Arguments: arguments, Capabilities: dialog})
	require.NoError(t, err, example.location)
	if result.InputRequired != nil {
		result, err = scene.tools.service.CallTool(t.Context(), agent.ToolCall{
			Tool: example.tool, Arguments: arguments, Capabilities: dialog,
			Continuation: &agent.Continuation{ConfirmationID: result.InputRequired.ConfirmationID, Decision: agent.DecisionConfirm},
		})
		require.NoError(t, err, example.location)
	}
	require.NotNil(t, result.Complete, "%s: %s did not finish", example.location, example.tool)
	return *result.Complete
}

// wait runs wait_for_game_event as a client with tasks while another
// player joins the broadcast with the first free character.
func (scene playbookScene) wait(t *testing.T, example playbookExample, arguments json.RawMessage) agent.Complete {
	t.Helper()
	require.NotEmpty(t, scene.controller, "%s: a wait example needs the live scene", example.location)
	result, err := scene.tools.service.CallTool(t.Context(), agent.ToolCall{
		Tool: example.tool, Arguments: arguments, Capabilities: agent.Capabilities{Tasks: true},
	})
	require.NoError(t, err, example.location)
	if result.Complete != nil {
		return *result.Complete
	}
	require.NotNil(t, result.Task, "%s: the wait runs as a task", example.location)
	var free domain.CharacterID
	for _, entry := range scene.coordination.Snapshot().Roster {
		if entry.ClaimedBySessionID == nil {
			free = entry.ID
			break
		}
	}
	require.NotEmpty(t, free, "%s: no free character is left to join", example.location)
	scene.join(t, example.location, free)
	task, _ := awaitTask(t, scene.tools.service, result.Task.ID, 10*time.Second)
	require.Equal(t, agent.TaskCompleted, task.Status, "%s: %s", example.location, task.Failure)
	if event, ok := task.Result.Result.(*agentv1.GameEventResult); ok && !task.Result.IsError() {
		require.True(t, event.GetMatched(), "%s: the player's arrival must end the wait", example.location)
	}
	return *task.Result
}
