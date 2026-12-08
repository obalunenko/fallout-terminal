package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	tunnelservice "github.com/obalunenko/Fallout-Terminal/v2/internal/tunnel"
)

// agentAccessSettingsVersion is the only version of agent-access.json.
const agentAccessSettingsVersion = 1

// errAgentAccessSettingsRecovered reports a preference file that could not be
// read as version 1. It was moved aside and the defaults apply.
var errAgentAccessSettingsRecovered = errors.New("saved agent-access settings were reset safely")

// agentAccessPreferences is the non-secret agent access preference
// (data-model.md AgentAccessPreferences). The key itself lives only in the
// secure store.
type agentAccessPreferences struct {
	// Version is exactly agentAccessSettingsVersion.
	Version uint32
	// EnabledPreference is the GM's choice; access is off by default (FR-002).
	EnabledPreference bool
	// KeyPresentHint is not authoritative: startup reconciles it with the
	// secure store's Presence.
	KeyPresentHint bool
	// Revision advances on every accepted change. A command whose
	// expected_revision predates it is refused with CONFLICT.
	Revision uint64
}

func defaultAgentAccessPreferences() agentAccessPreferences {
	return agentAccessPreferences{Version: agentAccessSettingsVersion}
}

// agentAccessSettingsDocument is the JSON form of agent-access.json. Its field
// names are the JSON names of fallout.terminal.config.v1.AgentAccessPreferences.
type agentAccessSettingsDocument struct {
	Version           uint32 `json:"version"`
	EnabledPreference bool   `json:"enabledPreference"`
	KeyPresentHint    bool   `json:"keyPresentHint"`
	Revision          uint64 `json:"revision"`
}

// agentAccessSettingsFile stores agentAccessPreferences like public-access.json
// (contracts/desktop-bridge.md § Persisted settings): a strict decode, a
// corrupt file moved aside to <name>.corrupt-<ts>.json, and atomic owner-only
// writes.
type agentAccessSettingsFile struct {
	path       string
	filesystem tunnelservice.FileSystem
	now        func() time.Time
}

// newAgentAccessSettingsFile returns the store of the file at path. A nil
// filesystem uses the operating system and a nil now uses time.Now.
func newAgentAccessSettingsFile(path string, filesystem tunnelservice.FileSystem, now func() time.Time) *agentAccessSettingsFile {
	if filesystem == nil {
		filesystem = osSettingsFileSystem{}
	}
	if now == nil {
		now = time.Now
	}
	return &agentAccessSettingsFile{path: filepath.Clean(path), filesystem: filesystem, now: now}
}

// Load reads the preferences. A missing file gives the defaults. A file that
// is not a valid version-1 document is quarantined, and Load returns the
// defaults with errAgentAccessSettingsRecovered.
func (store *agentAccessSettingsFile) Load() (agentAccessPreferences, error) {
	defaults := defaultAgentAccessPreferences()
	if !filepath.IsAbs(store.path) {
		return defaults, errors.New("agent-access settings path is unavailable")
	}
	raw, err := store.filesystem.ReadFile(store.path)
	if errors.Is(err, fs.ErrNotExist) {
		return defaults, nil
	}
	if err != nil {
		return defaults, errors.New("read agent-access settings failed")
	}
	document, err := decodeAgentAccessSettings(raw)
	if err != nil || document.Version != agentAccessSettingsVersion {
		store.quarantine()
		return defaults, errAgentAccessSettingsRecovered
	}
	return agentAccessPreferences(document), nil
}

// Save writes preferences atomically: a 0600 temporary file in the same
// directory, fsync, rename, and a directory fsync. A failed save leaves the
// previous file and no temporary file.
func (store *agentAccessSettingsFile) Save(preferences agentAccessPreferences) error {
	if !filepath.IsAbs(store.path) {
		return errors.New("agent-access settings path is unavailable")
	}
	if preferences.Version != agentAccessSettingsVersion {
		return errors.New("unsupported agent-access settings version")
	}
	raw, err := json.Marshal(agentAccessSettingsDocument(preferences))
	if err != nil {
		return errors.New("encode agent-access settings failed")
	}
	raw = append(raw, '\n')

	directory := filepath.Dir(store.path)
	if err := store.filesystem.MkdirAll(directory, 0o700); err != nil {
		return errors.New("create agent-access settings directory failed")
	}
	if err := store.filesystem.Chmod(directory, 0o700); err != nil {
		return errors.New("secure agent-access settings directory failed")
	}
	temporary, err := store.filesystem.CreateTemp(directory, ".agent-access-*")
	if err != nil {
		return errors.New("create temporary agent-access settings failed")
	}
	temporaryPath := temporary.Name()
	committed := false
	defer func() {
		_ = temporary.Close()
		if !committed {
			_ = store.filesystem.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return errors.New("secure temporary agent-access settings failed")
	}
	if _, err := temporary.Write(raw); err != nil {
		return errors.New("write temporary agent-access settings failed")
	}
	if err := temporary.Sync(); err != nil {
		return errors.New("sync temporary agent-access settings failed")
	}
	if err := temporary.Close(); err != nil {
		return errors.New("close temporary agent-access settings failed")
	}
	if err := store.filesystem.Rename(temporaryPath, store.path); err != nil {
		return errors.New("commit agent-access settings failed")
	}
	committed = true
	if err := store.filesystem.Chmod(store.path, 0o600); err != nil {
		return errors.New("secure agent-access settings failed")
	}
	directoryHandle, err := store.filesystem.Open(directory)
	if err != nil {
		return errors.New("open agent-access settings directory failed")
	}
	if err := directoryHandle.Sync(); err != nil {
		_ = directoryHandle.Close()
		return errors.New("sync agent-access settings directory failed")
	}
	if err := directoryHandle.Close(); err != nil {
		return errors.New("close agent-access settings directory failed")
	}
	return nil
}

// quarantine moves the unreadable file aside, for example agent-access.json
// to agent-access.corrupt-20261130T213200.000000000Z.json. Failures are
// ignored: the defaults apply either way.
func (store *agentAccessSettingsFile) quarantine() {
	directory := filepath.Dir(store.path)
	_ = store.filesystem.MkdirAll(directory, 0o700)
	_ = store.filesystem.Chmod(directory, 0o700)
	stem := strings.TrimSuffix(filepath.Base(store.path), filepath.Ext(store.path))
	name := stem + ".corrupt-" + store.now().UTC().Format("20060102T150405.000000000Z") + ".json"
	quarantinePath := filepath.Join(directory, name)
	if err := store.filesystem.Rename(store.path, quarantinePath); err == nil {
		_ = store.filesystem.Chmod(quarantinePath, 0o600)
	}
}

// decodeAgentAccessSettings decodes exactly one document and refuses unknown
// fields and trailing data.
func decodeAgentAccessSettings(raw []byte) (agentAccessSettingsDocument, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var document agentAccessSettingsDocument
	if err := decoder.Decode(&document); err != nil {
		return agentAccessSettingsDocument{}, err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return agentAccessSettingsDocument{}, errors.New("agent-access settings contain trailing data")
	}
	return document, nil
}

// osSettingsFileSystem is the operating system behind
// tunnelservice.FileSystem.
type osSettingsFileSystem struct{}

func (osSettingsFileSystem) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

func (osSettingsFileSystem) MkdirAll(path string, mode fs.FileMode) error {
	return os.MkdirAll(path, mode)
}

func (osSettingsFileSystem) CreateTemp(directory, pattern string) (tunnelservice.SyncWriteCloser, error) {
	return os.CreateTemp(directory, pattern)
}

func (osSettingsFileSystem) Rename(oldPath, newPath string) error { return os.Rename(oldPath, newPath) }

func (osSettingsFileSystem) Remove(path string) error { return os.Remove(path) }

func (osSettingsFileSystem) Chmod(path string, mode fs.FileMode) error { return os.Chmod(path, mode) }

func (osSettingsFileSystem) Open(path string) (tunnelservice.SyncCloser, error) {
	return os.Open(path)
}

var _ tunnelservice.FileSystem = osSettingsFileSystem{}
