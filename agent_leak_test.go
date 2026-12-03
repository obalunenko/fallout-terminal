package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/mcp"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
)

// agentLeakOutputEnv names a directory that receives every output
// TestAgentOutputsCarryNoAccessKey captured, so scripts/secret-leak-check.sh
// can scan them too.
const agentLeakOutputEnv = "FALLOUT_AGENT_LEAK_OUTPUT"

// agentAccessKeyPattern matches any agent access key (internal/agent/mcp).
var agentAccessKeyPattern = regexp.MustCompile(`ftk_[A-Za-z0-9_-]{43}`)

// capturingAgentLog keeps every agent.* record.
type capturingAgentLog struct {
	mu      sync.Mutex
	records []map[string]any
}

func (l *capturingAgentLog) Log(_ context.Context, event string, fields map[string]any) {
	record := maps.Clone(fields)
	if record == nil {
		record = map[string]any{}
	}
	record["event"] = event
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, record)
}

func (l *capturingAgentLog) all() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.records)
}

// TestAgentOutputsCarryNoAccessKey covers SC-006 for the agent surface. It
// enables access on the composed listener over the real App, makes Claude's
// requests with the key over HTTP, and checks that no response, agent.* log
// record, App event, or access status carries the key or any other agent
// access key. Only the one-time connection command may hold it.
func TestAgentOutputsCarryNoAccessKey(t *testing.T) {
	logs := &capturingAgentLog{}
	fixture, tools := newAgentServiceFixture(t, func(options *agent.Options) { options.Log = logs })
	address := freeLoopbackAddress(t)
	manifest, err := playbooks.New("9.9.9")
	require.NoError(t, err)
	verifier := &mcp.AccessVerifier{}
	var statusMu sync.Mutex
	var statuses []agentAccessStatus
	controller, err := newAgentAccessController(agentAccessConfig{
		Address:  address,
		Settings: &memoryAgentAccessSettings{},
		Keys:     &fakeAgentKeyStore{},
		Service:  tools.service,
		Verifier: verifier,
		Log:      logs,
		Publish: func(status agentAccessStatus) {
			statusMu.Lock()
			defer statusMu.Unlock()
			statuses = append(statuses, status)
		},
		NewEndpoint: func(callbacks mcp.Callbacks) (agentEndpoint, error) {
			return mcp.NewHandler(
				mcp.Config{Address: address, ApplicationVersion: "9.9.9"},
				mcp.Deps{Service: tools.service, Verifier: verifier, Playbooks: manifest, Log: logs},
				callbacks,
			)
		},
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		assert.NoError(t, controller.Shutdown(ctx))
	})
	controller.Restore(t.Context())
	enabled := controller.Enable(t.Context(), controller.Snapshot().Revision)
	require.True(t, enabled.OK, "enable: %v", enabled.ErrorCategory)
	key := commandKey(t, enabled.ConnectionCommand)

	url := "http://" + address + mcp.EndpointPath
	client := newAgentMCPClient(t, url, address, key)
	outputs := map[string]any{}
	tool := func(name string, arguments map[string]any) map[string]any {
		if arguments == nil {
			arguments = map[string]any{}
		}
		return map[string]any{"name": name, "arguments": arguments}
	}
	requests := []struct {
		label  string
		method string
		params map[string]any
	}{
		{"discover", "server/discover", nil},
		{"tools-list", "tools/list", nil},
		{"skills-list", "skills/list", nil},
		{"resources-list", "resources/list", nil},
		{"get_status", "tools/call", tool("get_status", nil)},
		{"get_session_overview", "tools/call", tool("get_session_overview", nil)},
		{"get_terminal", "tools/call", tool("get_terminal", map[string]any{"terminalId": "t_demo1"})},
		{"get_facility", "tools/call", tool("get_facility", nil)},
		{"get_situation", "tools/call", tool("get_situation", nil)},
		{"list_player_actions", "tools/call", tool("list_player_actions", nil)},
		{"list_characters", "tools/call", tool("list_characters", nil)},
		{"check_session", "tools/call", tool("check_session", nil)},
		{"invalid_change", "tools/call", tool("apply_authoring_changes", map[string]any{
			"basedOnAuthoringRevision": "1", "label": "x", "changes": []any{},
		})},
	}
	// Skills are served only to a client that declares their extension.
	capabilities := map[string]any{"extensions": map[string]any{"io.modelcontextprotocol/skills": map[string]any{}}}
	for _, request := range requests {
		status, body := client.call(t, request.method, request.params, capabilities)
		require.Equal(t, http.StatusOK, status, "%s: %v", request.label, body)
		outputs["responses/"+request.label] = body
	}
	_, refused := newAgentMCPClient(t, url, address, key+"x").call(t, "tools/list", nil, nil)
	outputs["responses/refused-wrong-key"] = refused

	outputs["logs/agent-records"] = logs.all()
	statusMu.Lock()
	outputs["events/agent-access-status"] = slices.Clone(statuses)
	statusMu.Unlock()
	fixture.events.mu.Lock()
	outputs["events/app"] = slices.Clone(fixture.events.records)
	fixture.events.mu.Unlock()

	require.NotEmpty(t, logs.all(), "the journey produced agent.* records")
	directory := os.Getenv(agentLeakOutputEnv)
	for name, output := range outputs {
		encoded, err := json.MarshalIndent(output, "", "  ")
		require.NoError(t, err, name)
		assert.NotContains(t, string(encoded), key, "%s carries the access key", name)
		assert.False(t, agentAccessKeyPattern.Match(encoded), "%s carries an agent access key", name)
		if directory != "" {
			path := filepath.Join(directory, filepath.FromSlash(name)+".json")
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, encoded, 0o600), fmt.Sprintf("write %s", path))
		}
	}
}
