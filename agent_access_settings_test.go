package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"

	configv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/config/v1"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/testutil"
)

const agentAccessSettingsTestPath = "/private/application-support/agent-access.json"

func agentAccessSettingsTestClock() time.Time {
	return time.Date(2026, time.November, 30, 21, 32, 0, 0, time.UTC)
}

func TestAgentAccessSettingsMissingFileGivesDisabledDefaults(t *testing.T) {
	t.Parallel()

	store := newAgentAccessSettingsFile(agentAccessSettingsTestPath, testutil.NewFakeFileSystem(), agentAccessSettingsTestClock)
	preferences, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, defaultAgentAccessPreferences(), preferences)
	assert.Equal(t, uint32(1), preferences.Version)
	assert.False(t, preferences.EnabledPreference, "access is off by default (FR-002)")
	assert.False(t, preferences.KeyPresentHint)
}

func TestAgentAccessSettingsRoundTripExactVersionOneSecretFreeDocument(t *testing.T) {
	t.Parallel()

	filesystem := testutil.NewFakeFileSystem()
	store := newAgentAccessSettingsFile(agentAccessSettingsTestPath, filesystem, agentAccessSettingsTestClock)
	saved := agentAccessPreferences{Version: 1, EnabledPreference: true, KeyPresentHint: true, Revision: 7}
	require.NoError(t, store.Save(saved))

	raw, ok := filesystem.File(agentAccessSettingsTestPath)
	require.True(t, ok)
	var document map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &document))
	keys := make([]string, 0, len(document))
	for key := range document {
		keys = append(keys, key)
	}
	assert.ElementsMatch(t, []string{"version", "enabledPreference", "keyPresentHint", "revision"}, keys)
	for _, forbidden := range []string{`"key"`, "ftk_", "token", "secret", "password", "authorization"} {
		assert.NotContains(t, strings.ToLower(string(raw)), forbidden)
	}

	loaded, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, saved, loaded)

	directoryMode, ok := filesystem.Mode(filepath.Dir(agentAccessSettingsTestPath))
	require.True(t, ok)
	assert.Equal(t, 0o700, int(directoryMode.Perm()))
	fileMode, ok := filesystem.Mode(agentAccessSettingsTestPath)
	require.True(t, ok)
	assert.Equal(t, 0o600, int(fileMode.Perm()))
	assert.Len(t, filesystem.RenameCalls(), 1, "a save is one same-directory atomic rename")
	for _, path := range filesystem.Paths() {
		assert.True(t, strings.HasPrefix(path, filepath.Dir(agentAccessSettingsTestPath)+string(filepath.Separator)), path)
	}
}

// The document's fields are the JSON names of the protobuf contract
// fallout.terminal.config.v1.AgentAccessPreferences.
func TestAgentAccessSettingsDocumentMatchesTheProtobufContract(t *testing.T) {
	t.Parallel()

	fields := (&configv1.AgentAccessPreferences{}).ProtoReflect().Descriptor().Fields()
	var contract []string
	for i := range fields.Len() {
		contract = append(contract, fields.Get(i).JSONName())
	}
	raw, err := json.Marshal(agentAccessSettingsDocument{})
	require.NoError(t, err)
	var document map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &document))
	var names []string
	for name := range document {
		names = append(names, name)
	}
	slices.Sort(contract)
	slices.Sort(names)
	assert.Equal(t, contract, names)
	assert.Equal(t, protoreflect.Uint64Kind, fields.ByName("revision").Kind())
}

func TestAgentAccessSettingsQuarantinesMalformedUnknownAndFutureDocuments(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		raw  string
	}{
		{name: "malformed", raw: `{"version":`},
		{name: "unknown field", raw: `{"version":1,"enabledPreference":true,"accessKey":"ftk_canary"}`},
		{name: "future version", raw: `{"version":2,"enabledPreference":true}`},
		{name: "missing version", raw: `{"enabledPreference":true}`},
		{name: "trailing data", raw: `{"version":1}{"version":1}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			filesystem := testutil.NewFakeFileSystem()
			filesystem.SeedFile(agentAccessSettingsTestPath, []byte(test.raw))
			store := newAgentAccessSettingsFile(agentAccessSettingsTestPath, filesystem, agentAccessSettingsTestClock)
			preferences, err := store.Load()
			require.ErrorIs(t, err, errAgentAccessSettingsRecovered)
			assert.NotContains(t, err.Error(), test.raw)
			assert.Equal(t, defaultAgentAccessPreferences(), preferences)
			_, exists := filesystem.File(agentAccessSettingsTestPath)
			assert.False(t, exists, "the corrupt document is moved aside")
			paths := filesystem.Paths()
			require.Len(t, paths, 1)
			assert.Equal(t, "agent-access.corrupt-20261130T213200.000000000Z.json", filepath.Base(paths[0]))
			mode, ok := filesystem.Mode(paths[0])
			require.True(t, ok)
			assert.Equal(t, 0o600, int(mode.Perm()))
		})
	}
}

func TestAgentAccessSettingsQuarantineKeepsTheDevelopmentProfileName(t *testing.T) {
	t.Parallel()

	path := "/private/application-support/agent-access.dev.json"
	filesystem := testutil.NewFakeFileSystem()
	filesystem.SeedFile(path, []byte(`{"version":9}`))
	_, err := newAgentAccessSettingsFile(path, filesystem, agentAccessSettingsTestClock).Load()
	require.ErrorIs(t, err, errAgentAccessSettingsRecovered)
	paths := filesystem.Paths()
	require.Len(t, paths, 1)
	assert.Equal(t, "agent-access.dev.corrupt-20261130T213200.000000000Z.json", filepath.Base(paths[0]))
}

func TestAgentAccessSettingsAtomicWriteFailureLeavesNoTemporaryFile(t *testing.T) {
	t.Parallel()

	filesystem := testutil.NewFakeFileSystem()
	temporary := filepath.Join(filepath.Dir(agentAccessSettingsTestPath), ".agent-access-000001")
	filesystem.RenameErrors[temporary] = errors.New("injected rename failure")
	store := newAgentAccessSettingsFile(agentAccessSettingsTestPath, filesystem, agentAccessSettingsTestClock)

	err := store.Save(agentAccessPreferences{Version: 1, EnabledPreference: true, Revision: 1})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), temporary)
	_, exists := filesystem.File(temporary)
	assert.False(t, exists, "the temporary file is removed")
	_, exists = filesystem.File(agentAccessSettingsTestPath)
	assert.False(t, exists)
}

func TestAgentAccessSettingsRefusesAnUnsupportedVersionOnSave(t *testing.T) {
	t.Parallel()

	filesystem := testutil.NewFakeFileSystem()
	store := newAgentAccessSettingsFile(agentAccessSettingsTestPath, filesystem, agentAccessSettingsTestClock)
	require.Error(t, store.Save(agentAccessPreferences{Version: 2}))
	assert.Empty(t, filesystem.Paths())
}

func TestAgentAccessSettingsRealFileHasOwnerOnlyMode(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "support", "agent-access.json")
	store := newAgentAccessSettingsFile(path, nil, nil)
	require.NoError(t, store.Save(agentAccessPreferences{Version: 1, KeyPresentHint: true, Revision: 3}))
	info, err := os.Stat(path)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, 0o600, int(info.Mode().Perm()))
	}
	loaded, err := store.Load()
	require.NoError(t, err)
	assert.Equal(t, agentAccessPreferences{Version: 1, KeyPresentHint: true, Revision: 3}, loaded)
}
