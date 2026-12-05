package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/platform"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/testutil"
	tunnelservice "github.com/obalunenko/Fallout-Terminal/v2/internal/tunnel"
)

func TestRunMainReportsVersionBeforeApplicationComposition(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	compositionStarted := false

	exitCode := runMain([]string{"--version"}, &stdout, &stderr, func() {
		compositionStarted = true
	})

	assert.Equal(t, 0, exitCode)
	assert.Equal(t, "development\n", stdout.String())
	assert.Empty(t, stderr.String())
	assert.False(t, compositionStarted)
}

func TestRunMainRejectsVersionArgumentsBeforeApplicationComposition(t *testing.T) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	compositionStarted := false

	exitCode := runMain([]string{"--version", "unexpected"}, &stdout, &stderr, func() {
		compositionStarted = true
	})

	assert.Equal(t, 2, exitCode)
	assert.Empty(t, stdout.String())
	assert.NotEmpty(t, stderr.String())
	assert.False(t, compositionStarted)
}

func TestRunMainRejectsVersionOutputFailuresBeforeApplicationComposition(t *testing.T) {
	tests := []struct {
		name      string
		arguments []string
	}{
		{name: "version output", arguments: []string{"--version"}},
		{name: "usage output", arguments: []string{"--version", "unexpected"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			compositionStarted := false
			exitCode := runMain(test.arguments, failingWriter{}, failingWriter{}, func() {
				compositionStarted = true
			})

			assert.Equal(t, 1, exitCode)
			assert.False(t, compositionStarted)
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("synthetic write failure")
}

func TestDefaultApplicationConfigServesTheAgentOnAFixedLoopbackAddress(t *testing.T) {
	t.Parallel()

	server := defaultApplicationConfig(platform.SessionLocations{}).GetAgentServer()
	require.NotNil(t, server)
	assert.Equal(t, "127.0.0.1:3691", server.GetAddress())
	assert.Equal(t, uint32(4), server.GetMaxConnections())
	assert.Equal(t, uint32(32), server.GetMaxInFlight())
	assert.Equal(t, uint32(4<<20), server.GetMaxBodyBytes())
	require.NoError(t, validateAgentAddress(server.GetAddress()))
	assert.NotEqual(t, tunnelservice.PlayerUpstreamAddress, server.GetAddress(), "the tunnel never forwards the agent port")
}

func TestAgentAccessStoresAreSplitByBuildProfile(t *testing.T) {
	t.Parallel()

	applicationSupport := t.TempDir()
	productionSettings, productionKeys, err := agentAccessStoresForProfile(applicationSupport, true)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(applicationSupport, "agent-access.json"), productionSettings.path)
	assert.Equal(t, platform.NewAgentKeyStore(true), productionKeys)

	developmentSettings, developmentKeys, err := agentAccessStoresForProfile(applicationSupport, false)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(applicationSupport, "agent-access.dev.json"), developmentSettings.path)
	assert.Equal(t, platform.NewAgentKeyStore(false), developmentKeys)
	assert.NotEqual(t, productionKeys, developmentKeys, "a development run never touches the packaged key")

	_, _, err = agentAccessStoresForProfile("relative", true)
	require.Error(t, err)
}

func TestRegisterAgentToolsServesTheImplementedTools(t *testing.T) {
	t.Parallel()

	service := agent.NewService(agent.Options{Overseer: agentTestOverseer{}})
	manifest, err := playbooks.New("2.7.0")
	require.NoError(t, err)
	require.NoError(t, registerAgentTools(service, agentTestOverseer{}, manifest, "2.7.0", agent.PathRules{}))

	var names, catalogue []string
	for _, tool := range service.ListTools() {
		names = append(names, tool.Name)
	}
	for _, tool := range agent.Catalogue() {
		catalogue = append(catalogue, tool.Name)
	}
	want := []string{
		"get_status", "get_session_overview", "get_terminal", "get_facility", "preview_terminal",
		"inspect_dependencies", "get_situation", "list_player_actions", "list_characters", "wait_for_game_event",
		"check_session", "apply_authoring_changes", "replace_terminal_groups", "open_session", "create_session",
		"open_player_config", "create_player_config", "write_handout_pack", "perform_live_action", "change_character",
	}
	assert.Len(t, names, 20)
	assert.Equal(t, want, names, "all 20 tools are listed in catalogue order")
	assert.Equal(t, catalogue, names, "every catalogue tool has a handler")
	result, err := service.CallTool(t.Context(), agent.ToolCall{Tool: "get_status"})
	require.NoError(t, err)
	require.NotNil(t, result.Complete)
	status, ok := result.Complete.Result.(*agentv1.StatusResult)
	require.True(t, ok)
	assert.Equal(t, "2.7.0", status.GetApplicationVersion())
	assert.Equal(t, []string{"build-terminal-pack", "design-facility-scenario", "rehearse-session", "run-live-game"}, status.GetPlaybooks())
	assert.Equal(t, "off", status.GetPublicAccessState())
}

func TestAgentLogSinkWritesRecordsToTheApplicationLogger(t *testing.T) {
	t.Parallel()

	logs := testutil.NewRecordingLogger()
	sink := agentLogSink{log: logs}
	sink.Log(t.Context(), "agent.access.enabled", map[string]any{"category": "new_key"})
	sink.Log(t.Context(), "agent.auth.refused", map[string]any{"category": "key"})
	sink.Log(t.Context(), "agent.access.listen_failed", map[string]any{"category": "address_in_use"})
	sink.Log(t.Context(), "agent.busy", map[string]any{"tool": "perform_live_action", "count": 3})

	records := logs.Records()
	require.Len(t, records, 4)
	assert.Equal(t, "info", records[0].Level)
	assert.Equal(t, "agent event", records[0].Message)
	assert.Equal(t, map[string]any{"event": "agent.access.enabled", "category": "new_key"}, records[0].Fields)
	assert.Equal(t, "warn", records[1].Level)
	assert.Equal(t, "warn", records[2].Level)
	assert.Equal(t, "warn", records[3].Level, "busy refusals are refusals")
	assert.NotPanics(t, func() { agentLogSink{}.Log(t.Context(), "agent.request", map[string]any{}) })
}

func TestAgentFileRulesProtectTheBundleAndApplicationSupport(t *testing.T) {
	t.Parallel()

	support := "/Users/gm/Library/Application Support/com.vaulttec.fallout-terminal"
	tests := []struct {
		name     string
		packaged bool
		goos     string
		demo     string
		bundle   string
	}{
		{"macOS package", true, "darwin", "/Applications/Fallout Terminal.app/Contents/Resources/sessions/demo.json", "/Applications/Fallout Terminal.app"},
		{"portable package", true, "linux", "/opt/fallout-terminal/resources/sessions/demo.json", "/opt/fallout-terminal"},
		{"development build", false, "darwin", "/src/Fallout-Terminal/sessions/demo.json", "/src/Fallout-Terminal"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rules := agentFileRules(platform.SessionLocations{BundledDemo: test.demo, ApplicationSupport: support}, test.packaged, test.goos)
			assert.Equal(t, []string{filepath.FromSlash(test.bundle), support}, rules.Protected)
		})
	}
	assert.Empty(t, applicationBundleRootFor(true, "darwin", ""), "an unknown resource root protects nothing extra")
}
