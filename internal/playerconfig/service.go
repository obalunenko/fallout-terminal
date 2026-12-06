// Package playerconfig owns native selection and durable authored roster files.
package playerconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

var (
	errStorageUnavailable                 = errors.New("player config storage is unavailable")
	errActivePlayerConfigNeedsReselection = errors.New("active player configuration is missing, unreadable, or changed; reopen or reselect it")
	errContextRequired                    = errors.New("player config context is required")
)

// Dialog is the native trusted file-dialog boundary. Empty paths mean cancel.
type Dialog interface {
	OpenFile(defaultPath string) (string, error)
	SaveFile(defaultPath string) (string, error)
}

// Store is the complete-file persistence boundary.
type Store interface {
	Read(path string) ([]byte, error)
	WriteAtomic(path string, data []byte) error
}

// Result reports a selected, created, or referenced player config.
type Result struct {
	OK            bool                 `json:"ok"`
	Canceled      bool                 `json:"canceled"`
	Error         string               `json:"error,omitempty"`
	FilePath      string               `json:"filePath,omitempty"`
	Config        *domain.PlayerConfig `json:"config,omitempty"`
	ContentDigest string               `json:"-"`
}

// Service owns player-config dialogs, strict decoding, and atomic saves.
type Service struct {
	store            Store
	dialog           Dialog
	documentsDefault string
}

// NewService constructs an idle player-config service.
func NewService(store Store, dialog Dialog, documentsDefault string) *Service {
	return &Service{store: store, dialog: dialog, documentsDefault: documentsDefault}
}

// Create asks for a path and atomically creates an empty version-1 config.
func (service *Service) Create(ctx context.Context) Result {
	if err := contextError(ctx); err != nil {
		return failure("new player config was canceled")
	}
	if service == nil || service.dialog == nil {
		return failure("new player config dialog is unavailable")
	}
	target, err := service.dialog.SaveFile(filepath.Join(service.documentsDefault, "players.json"))
	if err != nil {
		return failure("could not choose a new player config destination")
	}
	if target == "" {
		return Result{Canceled: true}
	}
	return service.create(target, "")
}

// CreateAt is Create for an explicit path instead of a dialog choice. An
// empty name names the config after its file, as Create does.
func (service *Service) CreateAt(ctx context.Context, path, name string) Result {
	if err := contextError(ctx); err != nil {
		return failure("new player config was canceled")
	}
	return service.create(path, name)
}

func (service *Service) create(target, name string) Result {
	target, err := absoluteFilePath(target)
	if err != nil {
		return failure(err.Error())
	}
	if strings.TrimSpace(name) == "" {
		name = nameFromPath(target)
	}
	config := domain.PlayerConfig{Version: 1, Name: name, Roster: []domain.CharacterRosterEntry{}}
	if err := verifyPlayerConfigContract(config); err != nil {
		return failure("could not verify the new player config contract")
	}
	digest, err := service.write(target, config)
	if err != nil {
		return failure("could not write the new player config")
	}
	return success(target, config, digest)
}

// Open asks for and strictly loads one existing player config.
func (service *Service) Open(ctx context.Context) Result {
	if err := contextError(ctx); err != nil {
		return failure("open player config was canceled")
	}
	if service == nil || service.dialog == nil {
		return failure("open player config dialog is unavailable")
	}
	target, err := service.dialog.OpenFile(service.documentsDefault)
	if err != nil {
		return failure("could not choose a player config")
	}
	if target == "" {
		return Result{Canceled: true}
	}
	return service.open(target)
}

// OpenAt is Open for an explicit path instead of a dialog choice.
func (service *Service) OpenAt(ctx context.Context, path string) Result {
	if err := contextError(ctx); err != nil {
		return failure("open player config was canceled")
	}
	return service.open(path)
}

func (service *Service) open(target string) Result {
	target, err := absoluteFilePath(target)
	if err != nil {
		return failure(err.Error())
	}
	return service.load(target)
}

// LoadReferenced resolves a normalized relative reference from a session file.
func (service *Service) LoadReferenced(sessionPath, reference string) Result {
	if _, err := absoluteFilePath(sessionPath); err != nil {
		return failure("active session path is invalid")
	}
	path, ok := referencedPath(sessionPath, reference)
	if !ok {
		return failure("player config reference must be a relative file path")
	}
	return service.load(path)
}

// ReadReferencedForCheck reads the roster that reference names from the
// folder of sessionPath without validating its characters, for the session
// check to name each invalid one (FR-047). It reports false when the file
// cannot be read or is not a version-1 roster. It loads nothing.
func (service *Service) ReadReferencedForCheck(sessionPath, reference string) (domain.PlayerConfig, bool) {
	path, ok := referencedPath(sessionPath, reference)
	if !ok || service == nil || service.store == nil {
		return domain.PlayerConfig{}, false
	}
	data, err := service.store.Read(path)
	if err != nil {
		return domain.PlayerConfig{}, false
	}
	config, err := domain.DecodePlayerConfigForCheck(data)
	return config, err == nil
}

// referencedPath resolves reference, a relative file path, against the
// folder of sessionPath, an absolute file path.
func referencedPath(sessionPath, reference string) (string, bool) {
	sessionPath, err := absoluteFilePath(sessionPath)
	if err != nil {
		return "", false
	}
	reference = strings.TrimSpace(reference)
	if reference == "" || filepath.IsAbs(reference) || filepath.Clean(reference) == "." || strings.ContainsRune(reference, '\x00') {
		return "", false
	}
	return filepath.Clean(filepath.Join(filepath.Dir(sessionPath), reference)), true
}

// Save conditionally replaces the complete active roster before coordinator commit.
func (service *Service) Save(handle domain.PlayerConfigHandle, roster []domain.CharacterRosterEntry) (domain.PlayerConfigHandle, error) {
	path, err := absoluteFilePath(handle.Path)
	if err != nil {
		return domain.PlayerConfigHandle{}, err
	}
	if service == nil || service.store == nil {
		return domain.PlayerConfigHandle{}, errStorageUnavailable
	}
	current, err := service.store.Read(path)
	if err != nil {
		return domain.PlayerConfigHandle{}, errActivePlayerConfigNeedsReselection
	}
	if contentDigest(current) != handle.ContentDigest {
		return domain.PlayerConfigHandle{}, errActivePlayerConfigNeedsReselection
	}

	config := domain.PlayerConfig{Version: handle.Version, Name: handle.Name, Roster: cloneRoster(roster)}
	digest, err := service.write(path, config)
	if err != nil {
		return domain.PlayerConfigHandle{}, err
	}
	return domain.PlayerConfigHandle{
		Path:          path,
		Version:       config.Version,
		Name:          config.Name,
		ContentDigest: digest,
	}, nil
}

// RelativeReference normalizes configPath relative to the session directory.
func RelativeReference(sessionPath, configPath string) (string, error) {
	sessionPath, err := absoluteFilePath(sessionPath)
	if err != nil {
		return "", fmt.Errorf("active session path is invalid")
	}
	configPath, err = absoluteFilePath(configPath)
	if err != nil {
		return "", fmt.Errorf("player config path is invalid")
	}
	reference, err := filepath.Rel(filepath.Dir(sessionPath), configPath)
	if err != nil || filepath.IsAbs(reference) || filepath.Clean(reference) == "." {
		return "", fmt.Errorf("could not create a relative player config reference")
	}
	return filepath.Clean(reference), nil
}

func (service *Service) load(path string) Result {
	if service == nil || service.store == nil {
		return failure(errStorageUnavailable.Error())
	}
	data, err := service.store.Read(path)
	if err != nil {
		return failure("could not read the player config")
	}
	config, err := domain.DecodePlayerConfig(data)
	if err != nil {
		return failure("the selected file is not a valid version-1 player config")
	}
	if err := verifyPlayerConfigContract(config); err != nil {
		return failure("the selected file does not satisfy the player config contract")
	}
	return success(path, config, contentDigest(data))
}

func (service *Service) write(path string, config domain.PlayerConfig) (string, error) {
	if service == nil || service.store == nil {
		return "", errStorageUnavailable
	}
	if err := verifyPlayerConfigContract(config); err != nil {
		return "", err
	}
	data, err := domain.EncodePlayerConfig(config)
	if err != nil {
		return "", err
	}
	if err := service.store.WriteAtomic(path, data); err != nil {
		return "", fmt.Errorf("write player config: %w", err)
	}
	return contentDigest(data), nil
}

func absoluteFilePath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" || strings.ContainsRune(path, '\x00') {
		return "", fmt.Errorf("player config path is invalid")
	}
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) || path == string(filepath.Separator) {
		return "", fmt.Errorf("player config path must be an absolute file path")
	}
	return path, nil
}

func nameFromPath(path string) string {
	name := strings.TrimSpace(strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	if name == "" {
		return "Players"
	}
	return name
}

func success(path string, config domain.PlayerConfig, digest string) Result {
	copy := config
	copy.Roster = cloneRoster(config.Roster)
	return Result{OK: true, FilePath: path, Config: &copy, ContentDigest: digest}
}

func contentDigest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func failure(message string) Result { return Result{Error: message} }

func cloneRoster(roster []domain.CharacterRosterEntry) []domain.CharacterRosterEntry {
	if roster == nil {
		return nil
	}
	cloned := make([]domain.CharacterRosterEntry, len(roster))
	copy(cloned, roster)
	return cloned
}

func contextError(ctx context.Context) error {
	if ctx == nil {
		return errContextRequired
	}
	return ctx.Err()
}
