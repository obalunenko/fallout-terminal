package agent

import (
	"reflect"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

var statusPlaybooks = []string{"build-terminal-pack", "design-facility-scenario", "rehearse-session", "run-live-game"}

func TestGetStatusReportsTheOpenFilesBroadcastPublicAccessAndPlaybooks(t *testing.T) {
	h := newServiceHarness(t)
	snapshot := liveSnapshot()
	snapshot.Coordination.PlayerConfig = &domain.PlayerConfigMetadata{
		Status: "loaded", Name: "Убежище 76", FilePath: "/Campaigns/vault76-players.json", Version: 1,
	}
	h.overseer.set(snapshot)
	h.overseer.setStatus(Status{
		SessionPath:     "/Campaigns/vault76.json",
		PublicAccess:    PublicAccessOn,
		PlayerAddresses: []string{"http://192.168.1.20:3690", "https://vault.example"},
	})
	h.register(t, "get_status", GetStatus(h.overseer, StatusInfo{ApplicationVersion: "2.7.0", Playbooks: statusPlaybooks}))

	complete := h.complete(t, "get_status", `{}`)
	require.False(t, complete.IsError())
	want := &agentv1.StatusResult{
		ApplicationVersion: "2.7.0",
		ProtocolRevision:   "fallout.terminal.agent.v1",
		SessionOpen:        true,
		SessionPath:        "/Campaigns/vault76.json",
		SessionName:        "Убежище 76",
		PlayerConfigPath:   "/Campaigns/vault76-players.json",
		PlayerConfigStatus: "loaded",
		BroadcastRunning:   true,
		ActiveTerminalId:   "t-gate",
		PublicAccessState:  "on",
		PlayerAddresses:    []string{"http://192.168.1.20:3690", "https://vault.example"},
		Playbooks:          statusPlaybooks,
		Revisions:          snapshot.Revisions(),
	}
	if diff := cmp.Diff(want, complete.Result, protocmp.Transform()); diff != "" {
		t.Errorf("get_status result mismatch (-want +got):\n%s", diff)
	}
}

func TestGetStatusWithoutASessionReportsNoFiles(t *testing.T) {
	h := newServiceHarness(t)
	h.overseer.set(Snapshot{})
	h.overseer.setStatus(Status{SessionPath: "/Campaigns/closed.json", PublicAccess: PublicAccessOff})
	h.register(t, "get_status", GetStatus(h.overseer, StatusInfo{ApplicationVersion: "development", Playbooks: statusPlaybooks}))

	result, ok := h.complete(t, "get_status", `{}`).Result.(*agentv1.StatusResult)
	require.True(t, ok)
	assert.False(t, result.GetSessionOpen())
	assert.Empty(t, result.GetSessionPath(), "a path is reported only for an open session")
	assert.Empty(t, result.GetSessionName())
	assert.Empty(t, result.GetPlayerConfigPath())
	assert.False(t, result.GetBroadcastRunning())
	assert.Equal(t, "off", result.GetPublicAccessState())
	assert.Equal(t, statusPlaybooks, result.GetPlaybooks())
}

func TestGetStatusRefusesUnknownArguments(t *testing.T) {
	h := newServiceHarness(t)
	h.register(t, "get_status", GetStatus(h.overseer, StatusInfo{}))
	complete := h.complete(t, "get_status", `{"token":"x"}`)
	require.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, complete.Error.GetCode())
}

// The status carries no secret (FR-013): neither the result contract nor the
// port has a field that could hold the access key, the provider token, the
// player password, or other secure-store content.
func TestGetStatusExposesNoSecretField(t *testing.T) {
	forbidden := []string{"key", "token", "password", "secret", "credential", "auth", "username"}
	fields := (&agentv1.StatusResult{}).ProtoReflect().Descriptor().Fields()
	for i := range fields.Len() {
		name := strings.ToLower(string(fields.Get(i).Name()))
		for _, word := range forbidden {
			assert.NotContains(t, name, word, "StatusResult.%s", name)
		}
	}
	var portFields []string
	for field := range reflect.TypeFor[Status]().Fields() {
		portFields = append(portFields, field.Name)
	}
	assert.Equal(t, []string{"SessionPath", "PublicAccess", "PlayerAddresses"}, portFields,
		"a new port field must be reviewed against FR-013")

	h := newServiceHarness(t)
	h.overseer.setStatus(Status{PublicAccess: PublicAccessFailed, PlayerAddresses: []string{"http://192.168.1.20:3690"}})
	h.register(t, "get_status", GetStatus(h.overseer, StatusInfo{ApplicationVersion: "2.7.0", Playbooks: statusPlaybooks}))
	encoded, err := protojson.Marshal(h.complete(t, "get_status", `{}`).Result)
	require.NoError(t, err)
	for _, word := range []string{"ftk_", "Bearer", "password", "token"} {
		assert.NotContains(t, string(encoded), word)
	}
	assert.Contains(t, string(encoded), `"publicAccessState":"error"`)
}
