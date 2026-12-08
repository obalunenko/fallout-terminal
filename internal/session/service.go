// Package session owns validated, user-selected session documents and their
// ordered durable saves.
package session

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

// SaveState is the user-visible persistence state of the active session.
type SaveState string

const (
	SaveStateIdle   SaveState = "idle"
	SaveStateSaving SaveState = "saving"
	SaveStateSaved  SaveState = "saved"
	SaveStateFailed SaveState = "failed"
)

var errContextRequired = errors.New("session context is required")

// Locations separates user session suggestions, the immutable bundled demo,
// and application-owned metadata. Session content is never written to
// ApplicationSupport.
type Locations struct {
	DocumentsDefault   string
	BundledDemo        string
	ApplicationSupport string
}

// Dialog is the native file-dialog boundary used by the session service. An
// empty path with no error means the user canceled the dialog.
type Dialog interface {
	OpenFile(defaultPath string) (string, error)
	SaveFile(defaultPath string) (string, error)
}

// Store is the durable storage boundary used by the session service.
type Store interface {
	Read(path string) ([]byte, error)
	WriteAtomic(path string, data []byte) error
	CopyAtomic(source, destination string) error
}

// TerminalCatalog exposes detached, validated snapshots from the currently
// active session without allowing callers to mutate persistence-owned state.
type TerminalCatalog interface {
	LookupTerminal(terminalID string) (domain.TerminalTarget, bool)
	LookupTerminalTransition(sourceTerminalID, commandID string) (domain.TerminalTransitionTarget, bool)
	LookupTerminalGroup(terminalID string) (domain.TerminalGroupSnapshot, bool)
}

// SessionResult is returned by create, open, and demo-copy commands.
type SessionResult struct {
	OK       bool            `json:"ok"`
	Canceled bool            `json:"canceled"`
	Error    string          `json:"error,omitempty"`
	FilePath string          `json:"filePath,omitempty"`
	Session  *domain.Session `json:"session,omitempty"`
	// AuthoringRevision is the active session's authoring revision after the
	// command; zero when no session is active.
	AuthoringRevision uint64 `json:"authoringRevision,omitempty"`
}

// SaveResult reports both the caller's revision and the newest revision known
// to be durable when that caller completes.
type SaveResult struct {
	OK                bool   `json:"ok"`
	Error             string `json:"error,omitempty"`
	RequestedRevision uint64 `json:"requestedRevision"`
	SavedRevision     uint64 `json:"savedRevision,omitempty"`
}

// CommandStateResult reports one trusted ID-addressed durable mutation.
// Changed distinguishes a committed document replacement from an idempotent
// no-op; Revision is the newest durable document revision on success.
type CommandStateResult struct {
	OK       bool            `json:"ok"`
	Changed  bool            `json:"changed"`
	Error    string          `json:"error,omitempty"`
	Revision uint64          `json:"revision"`
	Session  *domain.Session `json:"session,omitempty"`
}

// TerminalGroupMutationResult reports one synchronous complete-set group
// replacement. Session is authoritative and detached on both success and
// rejection so callers can discard stale drafts safely.
type TerminalGroupMutationResult struct {
	OK                bool            `json:"ok"`
	Changed           bool            `json:"changed"`
	Error             string          `json:"error,omitempty"`
	Revision          uint64          `json:"revision"`
	AuthoringRevision uint64          `json:"authoringRevision"`
	Session           *domain.Session `json:"session,omitempty"`
}

// ActiveSession is an immutable snapshot of the current user-owned document.
type ActiveSession struct {
	Path              string          `json:"path,omitempty"`
	Session           *domain.Session `json:"session,omitempty"`
	RequestedRevision uint64          `json:"requestedRevision"`
	SavedRevision     uint64          `json:"savedRevision"`
	SaveState         SaveState       `json:"saveState"`
	// AuthoringRevision counts accepted changes to the authored configuration
	// of the active document. Live values (command states, device states,
	// fault activity) never advance it. Opening a document continues the
	// count of the one it replaces, so no two documents share a revision,
	// except the revision of an opening that Reinstate undid. It is
	// runtime-only and never persisted.
	AuthoringRevision uint64 `json:"authoringRevision"`
	// Activation identifies this opening of the active document. It changes
	// whenever a document becomes active, even the same file again, and
	// never on a save, an edit, or play, so two copies of one session never
	// share it, although they share their stored facility revision and
	// their session revisions restart alike. It is 0 before the first
	// document opens. It is runtime-only and never persisted.
	Activation uint64 `json:"activation"`
}

type savePayload struct {
	epoch             uint64
	path              string
	revision          uint64
	session           domain.Session
	data              []byte
	rollbackOnFailure bool
	priorSession      *domain.Session
	priorRevision     uint64
	// authored advances the authoring revision when the write succeeds.
	authored bool
}

type saveWaiter struct {
	epoch             uint64
	revision          uint64
	requestedRevision uint64
	reply             chan SaveResult
}

// Service coordinates dialogs, validation, active-path ownership, and one
// serialized writer. The writer may coalesce queued revisions for the same
// document, but every accepted caller waits until its revision (or a newer
// one) is durable.
type Service struct {
	store     Store
	dialog    Dialog
	locations Locations

	commandMu  sync.Mutex
	documentMu sync.Mutex
	mu         sync.Mutex
	active     ActiveSession
	// epoch is the active document's Activation, which tags its saves.
	epoch  uint64
	closed bool
	// lastEpoch is the last Activation handed out, and lastAuthoringRevision
	// the highest authoring revision an opening started from. An opening
	// never reuses either, not even after Reinstate makes an earlier
	// document active again.
	lastEpoch             uint64
	lastAuthoringRevision uint64
	// replaced is the document that the opening whose Activation is
	// replacedBy replaced. Reinstate makes it active again.
	replaced   ActiveSession
	replacedBy uint64

	pending    []savePayload
	waiters    []saveWaiter
	durable    map[uint64]uint64
	wake       chan struct{}
	workerDone chan struct{}
	// writing is true while the worker writes a payload of writingEpoch.
	writing      bool
	writingEpoch uint64
	// idle holds the WaitSaved callers to release once the active session
	// has no queued or in-flight save.
	idle []chan struct{}
}

// NewService starts an idle session service and its serialized save worker.
func NewService(store Store, dialog Dialog, locations Locations) *Service {
	service := &Service{
		store:      store,
		dialog:     dialog,
		locations:  locations,
		active:     ActiveSession{SaveState: SaveStateIdle},
		durable:    make(map[uint64]uint64),
		wake:       make(chan struct{}, 1),
		workerDone: make(chan struct{}),
	}
	go service.runSaveWorker()
	return service
}

// LookupTerminal returns the latest detached target authored in the active session.
func (service *Service) LookupTerminal(terminalID string) (domain.TerminalTarget, bool) {
	service.mu.Lock()
	defer service.mu.Unlock()
	terminal := terminalByID(service.active.Session, terminalID)
	if terminal == nil {
		return domain.TerminalTarget{}, false
	}
	return terminalTarget(*terminal), true
}

// LookupTerminalGroup returns the latest detached ordered group containing terminalID.
func (service *Service) LookupTerminalGroup(terminalID string) (domain.TerminalGroupSnapshot, bool) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.active.Session == nil {
		return domain.TerminalGroupSnapshot{}, false
	}
	return domain.TerminalGroupFor(*service.active.Session, terminalID)
}

// LookupTerminalTransition resolves a command link and target from one locked
// current-session snapshot, so source and destination cannot come from different revisions.
func (service *Service) LookupTerminalTransition(sourceTerminalID, commandID string) (domain.TerminalTransitionTarget, bool) {
	service.mu.Lock()
	defer service.mu.Unlock()
	source := terminalByID(service.active.Session, sourceTerminalID)
	if source == nil {
		return domain.TerminalTransitionTarget{}, false
	}
	command := contentNodeByID(&source.Root, commandID)
	if command == nil || command.Type != domain.NodeCommand || command.TerminalTransition == nil {
		return domain.TerminalTransitionTarget{}, false
	}
	target := terminalByID(service.active.Session, command.TerminalTransition.TargetTerminalID)
	if target == nil || target.ID == source.ID {
		return domain.TerminalTransitionTarget{}, false
	}
	sourceGroup, sourceGrouped := domain.TerminalGroupFor(*service.active.Session, source.ID)
	targetGroup, targetGrouped := domain.TerminalGroupFor(*service.active.Session, target.ID)
	if !sourceGrouped || !targetGrouped || sourceGroup.ID != targetGroup.ID {
		return domain.TerminalTransitionTarget{}, false
	}
	return domain.TerminalTransitionTarget{
		SourceTerminalID:   source.ID,
		SourceTerminalName: source.Name,
		CommandID:          command.ID,
		CommandName:        command.Name,
		Target:             terminalTarget(*target),
	}, true
}

func terminalTarget(terminal domain.Terminal) domain.TerminalTarget {
	cloned := domain.CloneSession(domain.Session{Version: 1, Name: "catalog", Terminals: []domain.Terminal{terminal}}).Terminals[0]
	return domain.TerminalTarget{
		TerminalID: cloned.ID, TerminalName: cloned.Name, Tree: cloned.Root,
		CommandStates: cloned.CommandStates, HackLevel: cloned.HackLevel, IntroText: cloned.IntroText,
	}
}

// Create asks for an explicit destination, writes a valid starter document,
// and activates it only after the write succeeds.
func (service *Service) Create(ctx context.Context) SessionResult {
	service.commandMu.Lock()
	defer service.commandMu.Unlock()

	if err := service.available(ctx); err != nil {
		return sessionFailure("new session is unavailable")
	}
	if service.dialog == nil {
		return sessionFailure("new session dialog is unavailable")
	}

	defaultPath := filepath.Join(service.locations.DocumentsDefault, "session.json")
	target, err := service.dialog.SaveFile(defaultPath)
	if err != nil {
		return sessionFailure("could not choose a new session destination")
	}
	if target == "" {
		return SessionResult{Canceled: true}
	}
	if err := contextError(ctx); err != nil {
		return sessionFailure("new session was canceled")
	}
	return service.createLocked(target, "")
}

// CreateAt is Create for an explicit path instead of a dialog choice. An
// empty name names the session after its file, as Create does.
func (service *Service) CreateAt(ctx context.Context, path, name string) SessionResult {
	service.commandMu.Lock()
	defer service.commandMu.Unlock()

	if err := service.available(ctx); err != nil {
		return sessionFailure("new session is unavailable")
	}
	return service.createLocked(path, name)
}

// createLocked writes a starter session named name to target and activates
// it. The caller holds commandMu.
func (service *Service) createLocked(target, name string) SessionResult {
	target, err := service.writableTarget(target)
	if err != nil {
		return sessionFailure(err.Error())
	}
	if strings.TrimSpace(name) == "" {
		name = sessionNameFromPath(target)
	}

	created := starterSession(name)
	if err := verifySessionContract(created); err != nil {
		return sessionFailure("could not verify the new session contract")
	}
	data, err := domain.EncodeSession(created)
	if err != nil {
		return sessionFailure("could not prepare the new session")
	}
	if service.store == nil {
		return sessionFailure("session storage is unavailable")
	}
	if err := service.store.WriteAtomic(target, data); err != nil {
		return sessionFailure("could not write the new session")
	}
	return service.activate(target, created)
}

// Open asks for an explicit document and activates it only after the complete
// version-1 document has decoded and validated successfully.
func (service *Service) Open(ctx context.Context) SessionResult {
	service.commandMu.Lock()
	defer service.commandMu.Unlock()

	if err := service.available(ctx); err != nil {
		return openSessionUnavailable()
	}
	if service.dialog == nil {
		return sessionFailure("open session dialog is unavailable")
	}

	target, err := service.dialog.OpenFile(service.locations.DocumentsDefault)
	if err != nil {
		return sessionFailure("could not choose a session to open")
	}
	if target == "" {
		return SessionResult{Canceled: true}
	}
	if err := contextError(ctx); err != nil {
		return sessionFailure("open session was canceled")
	}
	return service.openLocked(target)
}

// OpenAt is Open for an explicit path instead of a dialog choice. An invalid
// document leaves the active session active.
func (service *Service) OpenAt(ctx context.Context, path string) SessionResult {
	service.commandMu.Lock()
	defer service.commandMu.Unlock()

	if err := service.available(ctx); err != nil {
		return openSessionUnavailable()
	}
	return service.openLocked(path)
}

// ReadAt decodes and verifies the document at path as OpenAt does before it
// activates one, and returns the session the file would open, or OpenAt's
// refusal. It activates and writes nothing, and it never waits for a
// command, such as one whose file dialog is open.
func (service *Service) ReadAt(ctx context.Context, path string) SessionResult {
	if err := service.available(ctx); err != nil {
		return openSessionUnavailable()
	}
	target, document, read := service.readDocument(path)
	if !read.OK {
		return read
	}
	return SessionResult{OK: true, FilePath: target, Session: sessionPointer(domain.NormalizeTerminalGroups(document))}
}

// openLocked activates the valid version-1 document at target. The caller
// holds commandMu.
func (service *Service) openLocked(target string) SessionResult {
	target, opened, read := service.readDocument(target)
	if !read.OK {
		return read
	}
	return service.activate(target, opened)
}

// readDocument reads the valid version-1 document at target. read is OK
// with the document's clean path and its session, or the refusal of a
// document that would not open.
func (service *Service) readDocument(target string) (path string, document domain.Session, read SessionResult) {
	target, err := service.userDocumentPath(target)
	if err != nil {
		return "", domain.Session{}, sessionFailure(err.Error())
	}
	if samePath(target, service.locations.BundledDemo) {
		return "", domain.Session{}, sessionFailure("the bundled demo is read-only; copy it before editing")
	}
	if service.store == nil {
		return "", domain.Session{}, sessionFailure("session storage is unavailable")
	}

	data, err := service.store.Read(target)
	if err != nil {
		return "", domain.Session{}, sessionFailure("could not read the selected session")
	}
	document, err = domain.DecodeSession(data)
	if err != nil {
		return "", domain.Session{}, sessionFailure("the selected file is not a valid version-1 session")
	}
	if err := verifySessionContract(document); err != nil {
		return "", domain.Session{}, sessionFailure("the selected file does not satisfy the session contract")
	}
	return target, document, SessionResult{OK: true}
}

// CopyDemo validates the immutable bundled sample, asks for a distinct
// destination, and activates only the writable copy.
func (service *Service) CopyDemo(ctx context.Context) SessionResult {
	service.commandMu.Lock()
	defer service.commandMu.Unlock()

	if err := service.available(ctx); err != nil {
		return sessionFailure("demo copy is unavailable")
	}
	if service.dialog == nil {
		return sessionFailure("demo copy dialog is unavailable")
	}

	defaultPath := filepath.Join(service.locations.DocumentsDefault, "demo.json")
	destination, err := service.dialog.SaveFile(defaultPath)
	if err != nil {
		return sessionFailure("could not choose a demo destination")
	}
	if destination == "" {
		return SessionResult{Canceled: true}
	}
	if err := contextError(ctx); err != nil {
		return sessionFailure("demo copy was canceled")
	}
	destination, err = service.writableTarget(destination)
	if err != nil {
		return sessionFailure(err.Error())
	}
	if service.store == nil {
		return sessionFailure("session storage is unavailable")
	}

	data, err := service.store.Read(service.locations.BundledDemo)
	if err != nil {
		return sessionFailure("could not read the bundled demo")
	}
	demo, err := domain.DecodeSession(data)
	if err != nil {
		return sessionFailure("the bundled demo is not a valid version-1 session")
	}
	if err := verifySessionContract(demo); err != nil {
		return sessionFailure("the bundled demo does not satisfy the session contract")
	}
	if demo.PlayerConfig != "" {
		source, destinationConfig, err := demoCompanionPaths(service.locations.BundledDemo, destination, demo.PlayerConfig)
		if err != nil {
			return sessionFailure("the bundled demo player config reference is invalid")
		}
		configData, err := service.store.Read(source)
		if err != nil {
			return sessionFailure("could not read the bundled demo player config")
		}
		if _, err := domain.DecodePlayerConfig(configData); err != nil {
			return sessionFailure("the bundled demo player config is not valid version 1")
		}
		if err := service.store.CopyAtomic(source, destinationConfig); err != nil {
			return sessionFailure("could not create a writable demo player config copy")
		}
	}
	if err := service.store.CopyAtomic(service.locations.BundledDemo, destination); err != nil {
		return sessionFailure("could not create a writable demo copy")
	}
	return service.activate(destination, demo)
}

func demoCompanionPaths(bundledSession, destination, reference string) (string, string, error) {
	reference = filepath.Clean(reference)
	if reference == "." || filepath.IsAbs(reference) || reference == ".." || strings.HasPrefix(reference, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("demo companion reference must stay beside the session")
	}
	sourceDirectory := filepath.Dir(bundledSession)
	destinationDirectory := filepath.Dir(destination)
	source := filepath.Join(sourceDirectory, reference)
	destinationConfig := filepath.Join(destinationDirectory, reference)
	if samePath(source, bundledSession) || samePath(destinationConfig, destination) {
		return "", "", fmt.Errorf("demo companion must differ from the session")
	}
	return source, destinationConfig, nil
}

// ExecuteCommandState captures one state-changing command's current authored
// completed name and result text, then waits until the new document revision
// is durably replaced. An existing snapshot is an idempotent no-op.
func (service *Service) ExecuteCommandState(ctx context.Context, terminalID, commandID string) CommandStateResult {
	return service.mutateCommandStates(ctx, func(candidate *domain.Session) (bool, error) {
		terminal := terminalByID(candidate, terminalID)
		if terminal == nil {
			return false, fmt.Errorf("terminal does not exist")
		}
		command := contentNodeByID(&terminal.Root, commandID)
		if command == nil || command.Type != domain.NodeCommand || command.StateChange == nil {
			return false, fmt.Errorf("state-changing command does not exist")
		}
		if _, exists := terminal.CommandStates[commandID]; exists {
			return false, nil
		}
		if terminal.CommandStates == nil {
			terminal.CommandStates = make(map[string]domain.CommandExecutionState)
		}
		state := domain.CommandExecutionState{
			CompletedName: command.StateChange.CompletedName,
			ResultText:    command.Text,
		}
		if change := command.StateChange.EntryContentChange; change != nil {
			state.EntryContentChange = &domain.EntryContentChange{
				BlockID:       change.BlockID,
				CompletedText: change.CompletedText,
			}
		}
		terminal.CommandStates[commandID] = state
		return true, nil
	})
}

// ResetCommandState removes only one durable snapshot. A valid command that
// is already in its initial state is an idempotent no-op without a file write.
func (service *Service) ResetCommandState(ctx context.Context, terminalID, commandID string) CommandStateResult {
	return service.mutateCommandStates(ctx, func(candidate *domain.Session) (bool, error) {
		terminal := terminalByID(candidate, terminalID)
		if terminal == nil {
			return false, fmt.Errorf("terminal does not exist")
		}
		command := contentNodeByID(&terminal.Root, commandID)
		if command == nil || command.Type != domain.NodeCommand || command.StateChange == nil {
			return false, fmt.Errorf("state-changing command does not exist")
		}
		if _, exists := terminal.CommandStates[commandID]; !exists {
			return false, nil
		}
		delete(terminal.CommandStates, commandID)
		if len(terminal.CommandStates) == 0 {
			terminal.CommandStates = nil
		}
		return true, nil
	})
}

func (service *Service) mutateCommandStates(ctx context.Context, mutate func(*domain.Session) (bool, error)) CommandStateResult {
	if err := contextError(ctx); err != nil {
		return commandStateFailure(0, "command state mutation was canceled")
	}
	service.commandMu.Lock()
	defer service.commandMu.Unlock()
	service.documentMu.Lock()
	defer service.documentMu.Unlock()

	reply := make(chan SaveResult, 1)
	service.mu.Lock()
	if service.closed {
		service.mu.Unlock()
		return commandStateFailure(0, "session service is shut down")
	}
	if service.active.Path == "" || service.active.Session == nil {
		revision := service.active.SavedRevision
		service.mu.Unlock()
		return commandStateFailure(revision, "there is no active session path")
	}
	if samePath(service.active.Path, service.locations.BundledDemo) {
		revision := service.active.SavedRevision
		service.mu.Unlock()
		return commandStateFailure(revision, "the bundled demo cannot be changed in place")
	}

	prior := cloneSession(*service.active.Session)
	candidate := cloneSession(prior)
	changed, err := mutate(&candidate)
	if err != nil {
		revision := service.active.SavedRevision
		service.mu.Unlock()
		return commandStateFailure(revision, err.Error())
	}
	if !changed {
		result := CommandStateResult{
			OK: true, Revision: service.active.SavedRevision, Session: sessionPointer(candidate),
		}
		service.mu.Unlock()
		return result
	}
	data, err := encodeAcceptedSession(candidate)
	if err != nil {
		revision := service.active.SavedRevision
		service.mu.Unlock()
		return commandStateFailure(revision, "command state mutation is invalid")
	}

	epoch := service.epoch
	priorRevision := service.active.RequestedRevision
	revision := priorRevision + 1
	if revision <= service.active.SavedRevision {
		revision = service.active.SavedRevision + 1
	}
	service.active.RequestedRevision = revision
	service.active.Session = sessionPointer(candidate)
	service.active.SaveState = SaveStateSaving
	service.pending = append(service.pending, savePayload{
		epoch: epoch, path: service.active.Path, revision: revision,
		session: candidate, data: append([]byte(nil), data...),
		rollbackOnFailure: true, priorSession: sessionPointer(prior), priorRevision: priorRevision,
	})
	service.waiters = append(service.waiters, saveWaiter{
		epoch: epoch, revision: revision, requestedRevision: revision, reply: reply,
	})
	service.signalWorkerLocked()
	service.mu.Unlock()

	saved := <-reply
	if !saved.OK {
		return commandStateFailure(saved.SavedRevision, "could not save the command state")
	}
	active := service.Snapshot()
	return CommandStateResult{
		OK: true, Changed: true, Revision: saved.SavedRevision, Session: active.Session,
	}
}

// ReplaceTerminalGroups synchronously compares and replaces the complete
// canonical group set. It is the narrow trusted persistence capability used
// by the coordinator while holding its own transition lock.
func (service *Service) ReplaceTerminalGroups(
	ctx context.Context,
	groups []domain.TerminalGroup,
	expectedRevision uint64,
) TerminalGroupMutationResult {
	if err := contextError(ctx); err != nil {
		return terminalGroupMutationFailure(0, nil, "terminal group replacement was canceled")
	}
	service.commandMu.Lock()
	defer service.commandMu.Unlock()
	service.documentMu.Lock()
	defer service.documentMu.Unlock()

	service.mu.Lock()
	if service.closed {
		service.mu.Unlock()
		return terminalGroupMutationFailure(0, nil, "session service is shut down")
	}
	if service.active.Path == "" || service.active.Session == nil {
		revision := service.active.SavedRevision
		service.mu.Unlock()
		return terminalGroupMutationFailure(revision, nil, "there is no active session path")
	}
	canonical := cloneSession(*service.active.Session)
	revision := service.active.SavedRevision
	path := service.active.Path
	if expectedRevision != revision {
		service.mu.Unlock()
		return terminalGroupMutationFailure(revision, &canonical, "session revision changed; review the latest terminal groups")
	}
	if samePath(path, service.locations.BundledDemo) {
		service.mu.Unlock()
		return terminalGroupMutationFailure(revision, &canonical, "the bundled demo cannot be changed in place")
	}
	service.mu.Unlock()

	diff, err := domain.ValidateTerminalGroupReplacement(canonical, groups)
	if err != nil {
		return terminalGroupMutationFailure(revision, &canonical, err.Error())
	}
	if !diff.Changed {
		return TerminalGroupMutationResult{
			OK: true, Revision: revision, AuthoringRevision: service.Snapshot().AuthoringRevision,
			Session: sessionPointer(canonical),
		}
	}
	candidate := cloneSession(canonical)
	candidate.TerminalGroups = domain.CloneTerminalGroups(groups)
	data, err := encodeAcceptedSession(candidate)
	if err != nil {
		return terminalGroupMutationFailure(revision, &canonical, "terminal group candidate is invalid")
	}
	if service.store == nil || service.store.WriteAtomic(path, data) != nil {
		return terminalGroupMutationFailure(revision, &canonical, "could not save terminal groups")
	}

	service.mu.Lock()
	defer service.mu.Unlock()
	if service.closed || service.active.Path != path || service.active.SavedRevision != revision {
		return terminalGroupMutationFailure(service.active.SavedRevision, service.active.Session, "active session changed while saving terminal groups")
	}
	nextRevision := revision + 1
	service.active.Session = sessionPointer(candidate)
	service.active.RequestedRevision = nextRevision
	service.active.SavedRevision = nextRevision
	service.active.SaveState = SaveStateSaved
	service.active.AuthoringRevision++
	service.durable[service.epoch] = nextRevision
	return TerminalGroupMutationResult{
		OK: true, Changed: true, Revision: nextRevision, AuthoringRevision: service.active.AuthoringRevision,
		Session: sessionPointer(candidate),
	}
}

// AssociatePlayerConfig atomically saves a normalized relative reference and
// updates the active session only after the durable replacement succeeds.
func (service *Service) AssociatePlayerConfig(ctx context.Context, playerConfigPath string) SessionResult {
	service.commandMu.Lock()
	defer service.commandMu.Unlock()

	if err := contextError(ctx); err != nil {
		return sessionFailure("player config association was canceled")
	}
	service.mu.Lock()
	if service.closed || service.active.Path == "" || service.active.Session == nil {
		service.mu.Unlock()
		return sessionFailure("there is no active session")
	}
	active := cloneActive(service.active)
	epoch := service.epoch
	service.mu.Unlock()

	playerConfigPath = filepath.Clean(strings.TrimSpace(playerConfigPath))
	if !filepath.IsAbs(playerConfigPath) || playerConfigPath == string(filepath.Separator) {
		return sessionFailure("player config path must be absolute")
	}
	reference, err := filepath.Rel(filepath.Dir(active.Path), playerConfigPath)
	if err != nil || filepath.IsAbs(reference) || filepath.Clean(reference) == "." {
		return sessionFailure("could not create a relative player config reference")
	}
	candidate := cloneSession(*active.Session)
	candidate.PlayerConfig = filepath.Clean(reference)
	if err := verifySessionContract(candidate); err != nil {
		return sessionFailure("could not verify the player config association")
	}
	data, err := domain.EncodeSession(candidate)
	if err != nil {
		return sessionFailure("could not prepare the player config association")
	}
	if service.store == nil || service.store.WriteAtomic(active.Path, data) != nil {
		return sessionFailure("could not save the player config association")
	}

	service.mu.Lock()
	defer service.mu.Unlock()
	if service.closed || service.epoch != epoch || service.active.Path != active.Path {
		return sessionFailure("active session changed while saving the player config association")
	}
	revision := service.active.RequestedRevision + 1
	if revision <= service.active.SavedRevision {
		revision = service.active.SavedRevision + 1
	}
	service.active.Session = sessionPointer(candidate)
	service.active.RequestedRevision = revision
	service.active.SavedRevision = revision
	service.active.SaveState = SaveStateSaved
	if candidate.PlayerConfig != active.Session.PlayerConfig {
		service.active.AuthoringRevision++
	}
	service.durable[epoch] = revision
	return SessionResult{
		OK: true, FilePath: active.Path, Session: sessionPointer(candidate),
		AuthoringRevision: service.active.AuthoringRevision,
	}
}

// Snapshot returns detached state safe for concurrent callers to inspect. The
// document revisions are process-local; any facility revision and current
// values in Session are the canonical values loaded from durable storage.
func (service *Service) Snapshot() ActiveSession {
	if service == nil {
		return ActiveSession{SaveState: SaveStateIdle}
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	return cloneActive(service.active)
}

// Shutdown rejects new work, drains every already accepted save, and is safe
// to call repeatedly or concurrently.
func (service *Service) Shutdown(ctx context.Context) error {
	if service == nil {
		return nil
	}
	if ctx == nil {
		return errContextRequired
	}
	service.mu.Lock()
	service.closed = true
	service.signalWorkerLocked()
	done := service.workerDone
	service.mu.Unlock()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (service *Service) runSaveWorker() {
	defer close(service.workerDone)
	for {
		<-service.wake
		for {
			payload, ok, stop := service.nextPayload()
			if stop {
				return
			}
			if !ok {
				break
			}

			var writeErr error
			if service.store == nil {
				writeErr = errors.New("session storage is unavailable")
			} else {
				writeErr = service.store.WriteAtomic(payload.path, payload.data)
			}
			service.finishPayload(payload, writeErr)
		}
	}
}

// nextPayload takes the newest queued revision for the oldest document epoch.
// This preserves path ordering while collapsing bursts of edits for one file.
func (service *Service) nextPayload() (savePayload, bool, bool) {
	service.mu.Lock()
	defer service.mu.Unlock()
	if len(service.pending) == 0 {
		return savePayload{}, false, service.closed
	}

	selected := service.pending[0]
	consumed := 1
	for consumed < len(service.pending) && service.pending[consumed].epoch == selected.epoch {
		selected = service.pending[consumed]
		consumed++
	}
	service.pending = append([]savePayload(nil), service.pending[consumed:]...)
	service.writing, service.writingEpoch = true, selected.epoch
	if service.epoch == selected.epoch {
		service.active.SaveState = SaveStateSaving
	}
	return selected, true, false
}

func (service *Service) finishPayload(payload savePayload, writeErr error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.writing = false
	defer service.releaseIdleLocked()

	if writeErr == nil && payload.revision > service.durable[payload.epoch] {
		service.durable[payload.epoch] = payload.revision
	}
	durableRevision := service.durable[payload.epoch]
	if service.epoch == payload.epoch {
		service.active.SavedRevision = durableRevision
		if writeErr == nil {
			service.active.Session = sessionPointer(payload.session)
			if payload.authored {
				service.active.AuthoringRevision++
			}
			if service.active.RequestedRevision <= durableRevision {
				service.active.SaveState = SaveStateSaved
			} else {
				service.active.SaveState = SaveStateSaving
			}
		} else if payload.rollbackOnFailure && service.active.RequestedRevision == payload.revision {
			service.active.Session = sessionPointer(*payload.priorSession)
			service.active.RequestedRevision = payload.priorRevision
			service.active.SaveState = SaveStateFailed
		} else {
			service.active.SaveState = SaveStateFailed
		}
	}

	remaining := service.waiters[:0]
	for _, waiter := range service.waiters {
		if waiter.epoch != payload.epoch || waiter.revision > payload.revision {
			remaining = append(remaining, waiter)
			continue
		}
		if durableRevision >= waiter.revision {
			waiter.reply <- SaveResult{
				OK:                true,
				RequestedRevision: waiter.requestedRevision,
				SavedRevision:     durableRevision,
			}
		} else {
			waiter.reply <- saveFailure(waiter.requestedRevision, durableRevision, "could not save the session")
		}
	}
	service.waiters = remaining
}

func (service *Service) activate(path string, session domain.Session) SessionResult {
	copy := domain.NormalizeTerminalGroups(session)
	service.mu.Lock()
	if service.closed {
		service.mu.Unlock()
		return sessionFailure("session service is shut down")
	}
	service.lastEpoch++
	service.epoch = service.lastEpoch
	// The new document continues the authoring revisions of the one it
	// replaces, so a save based on any revision of an earlier document is
	// refused as stale and never reaches the new file. The caller holds
	// commandMu, so no save of the earlier document is in flight, and
	// replaced is that document as it was saved.
	authoringRevision := max(service.lastAuthoringRevision, service.active.AuthoringRevision) + 1
	service.lastAuthoringRevision = authoringRevision
	service.replaced, service.replacedBy = service.active, service.epoch
	service.active = ActiveSession{
		Path:              path,
		Session:           sessionPointer(copy),
		SaveState:         SaveStateSaved,
		AuthoringRevision: authoringRevision,
		Activation:        service.epoch,
	}
	service.durable[service.epoch] = 0
	// Saves queued for the previous document no longer concern its waiters.
	service.releaseIdleLocked()
	service.mu.Unlock()
	return SessionResult{OK: true, FilePath: path, Session: sessionPointer(copy), AuthoringRevision: authoringRevision}
}

// Reinstate undoes the opening whose Activation is activation: the document
// that opening replaced becomes the active document again as it was then,
// with its path, session, revisions, and Activation, or no document is
// active when none was. A caller that opened a document but could not
// complete the switch, such as App when the coordinator refuses the new
// document's facility, uses it so that every part of the application keeps
// the earlier document. No later opening reuses the undone opening's
// Activation or authoring revision. The reinstated document keeps counting
// its own authoring revisions one by one, as every caller expects, so its
// next change takes the undone opening's revision: only a reader in the
// moment between the opening and Reinstate can have seen that revision on
// the other document. It reports false and changes nothing when another
// document has become active since, or the service is shut down.
func (service *Service) Reinstate(activation uint64) bool {
	service.commandMu.Lock()
	defer service.commandMu.Unlock()
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.closed || activation == 0 || activation != service.replacedBy {
		return false
	}
	service.active = service.replaced
	service.replaced, service.replacedBy = ActiveSession{}, 0
	service.epoch = service.active.Activation
	service.releaseIdleLocked()
	return true
}

// WaitSaved blocks until the ordered save worker holds no queued or in-flight
// payload for the active session, so the active session's file holds every
// save accepted before the call (research R13). It returns ctx's error when
// ctx ends first; the saves still complete.
func (service *Service) WaitSaved(ctx context.Context) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	service.mu.Lock()
	if !service.savingLocked() {
		service.mu.Unlock()
		return nil
	}
	done := make(chan struct{})
	service.idle = append(service.idle, done)
	service.mu.Unlock()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	select {
	case <-done:
		return nil
	default:
		service.idle = slices.DeleteFunc(service.idle, func(waiter chan struct{}) bool { return waiter == done })
		return ctx.Err()
	}
}

// savingLocked reports whether a save of the active session is queued or
// being written. The caller holds mu.
func (service *Service) savingLocked() bool {
	if service.writing && service.writingEpoch == service.epoch {
		return true
	}
	return slices.ContainsFunc(service.pending, func(payload savePayload) bool { return payload.epoch == service.epoch })
}

// releaseIdleLocked releases the WaitSaved callers once the active session
// has no queued or in-flight save. The caller holds mu.
func (service *Service) releaseIdleLocked() {
	if service.savingLocked() {
		return
	}
	for _, done := range service.idle {
		close(done)
	}
	service.idle = nil
}

func (service *Service) available(ctx context.Context) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.closed {
		return errors.New("session service is shut down")
	}
	return nil
}

func (service *Service) writableTarget(path string) (string, error) {
	path, err := service.userDocumentPath(path)
	if err != nil {
		return "", err
	}
	if samePath(path, service.locations.BundledDemo) {
		return "", errors.New("the bundled demo is read-only; choose another destination")
	}
	return path, nil
}

func (service *Service) userDocumentPath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("session path is empty")
	}
	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) {
		return "", errors.New("session path must be absolute")
	}
	if cleaned == string(filepath.Separator) {
		return "", errors.New("session path does not name a file")
	}
	return cleaned, nil
}

func (service *Service) signalWorkerLocked() {
	select {
	case service.wake <- struct{}{}:
	default:
	}
}

func starterSession(name string) domain.Session {
	return domain.NormalizeTerminalGroups(domain.Session{
		Version: 1,
		Name:    name,
		Terminals: []domain.Terminal{{
			ID:        "terminal-1",
			Name:      "Terminal 1",
			HackLevel: 0,
			IntroText: "",
			Root: domain.ContentNode{
				ID:       "root",
				Type:     domain.NodeFolder,
				Name:     "ROOT",
				Children: []domain.ContentNode{},
			},
		}},
	})
}

func sessionNameFromPath(path string) string {
	base := filepath.Base(path)
	name := strings.TrimSpace(strings.TrimSuffix(base, filepath.Ext(base)))
	if name == "" {
		return "New Session"
	}
	return name
}

func samePath(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	return filepath.Clean(left) == filepath.Clean(right)
}

func contextError(ctx context.Context) error {
	if ctx == nil {
		return errContextRequired
	}
	return ctx.Err()
}

func sessionFailure(message string) SessionResult {
	return SessionResult{Error: message}
}

// openSessionUnavailable refuses to open or read a session once the service
// has shut down, or when the caller's context is missing or has ended.
func openSessionUnavailable() SessionResult {
	return sessionFailure("open session is unavailable")
}

func saveFailure(requested, saved uint64, message string) SaveResult {
	return SaveResult{Error: message, RequestedRevision: requested, SavedRevision: saved}
}

func commandStateFailure(revision uint64, message string) CommandStateResult {
	return CommandStateResult{Error: message, Revision: revision}
}

func terminalGroupMutationFailure(revision uint64, session *domain.Session, message string) TerminalGroupMutationResult {
	result := TerminalGroupMutationResult{Error: message, Revision: revision}
	if session != nil {
		result.Session = sessionPointer(*session)
	}
	return result
}

func sessionPointer(session domain.Session) *domain.Session {
	copy := cloneSession(session)
	return &copy
}

func cloneActive(active ActiveSession) ActiveSession {
	copy := active
	if active.Session != nil {
		copy.Session = sessionPointer(*active.Session)
	}
	return copy
}

func cloneSession(session domain.Session) domain.Session {
	return domain.CloneSession(session)
}

type terminalTransitionKey struct {
	terminalID string
	commandID  string
}

// CrossGroupTransitionEntity is the entity kind of the issue an authoring
// save is refused with for a CrossGroupTransition.
const CrossGroupTransitionEntity = "terminal-transition"

// CrossGroupTransition is a terminal transition that leads to a terminal of
// another group: command CommandID of terminal TerminalID moves players to
// terminal TargetTerminalID.
type CrossGroupTransition struct {
	TerminalID       string
	CommandID        string
	TargetTerminalID string
}

// FindCrossGroupTransition returns a terminal transition of candidate that
// leads to a terminal of another of candidate's groups and that canonical
// does not already make to the same terminal. An authoring save refuses such
// a transition. With several, it returns the first by terminal and command
// ID; ok is false when there is none.
func FindCrossGroupTransition(candidate, canonical domain.Session) (transition CrossGroupTransition, ok bool) {
	canonicalTargets := terminalTransitionTargets(canonical)
	groupByTerminal := make(map[string]string, len(candidate.Terminals))
	for _, group := range candidate.TerminalGroups {
		for _, terminalID := range group.TerminalIDs {
			groupByTerminal[terminalID] = group.ID
		}
	}

	targets := terminalTransitionTargets(candidate)
	keys := slices.SortedFunc(maps.Keys(targets), func(a, b terminalTransitionKey) int {
		return cmp.Or(cmp.Compare(a.terminalID, b.terminalID), cmp.Compare(a.commandID, b.commandID))
	})
	for _, key := range keys {
		targetID := targets[key]
		if groupByTerminal[key.terminalID] == groupByTerminal[targetID] {
			continue
		}
		if canonicalTargets[key] == targetID {
			continue
		}
		return CrossGroupTransition{TerminalID: key.terminalID, CommandID: key.commandID, TargetTerminalID: targetID}, true
	}
	return CrossGroupTransition{}, false
}

func terminalTransitionTargets(session domain.Session) map[terminalTransitionKey]string {
	targets := make(map[terminalTransitionKey]string)
	for _, terminal := range session.Terminals {
		walkTerminalTransitions(terminal.ID, terminal.Root, targets)
	}
	return targets
}

func walkTerminalTransitions(
	terminalID string,
	node domain.ContentNode,
	targets map[terminalTransitionKey]string,
) {
	if node.Type == domain.NodeCommand && node.TerminalTransition != nil {
		targets[terminalTransitionKey{terminalID: terminalID, commandID: node.ID}] =
			node.TerminalTransition.TargetTerminalID
	}
	for _, child := range node.Children {
		walkTerminalTransitions(terminalID, child, targets)
	}
}

func mergeCanonicalTerminalGroups(authored, canonical domain.Session) domain.Session {
	merged := cloneSession(authored)
	authoredTerminalIDs := make(map[string]struct{}, len(merged.Terminals))
	for _, terminal := range merged.Terminals {
		authoredTerminalIDs[terminal.ID] = struct{}{}
	}

	merged.TerminalGroups = make([]domain.TerminalGroup, 0, len(canonical.TerminalGroups))
	for _, canonicalGroup := range canonical.TerminalGroups {
		group := domain.TerminalGroup{
			ID:          canonicalGroup.ID,
			Name:        canonicalGroup.Name,
			TerminalIDs: make([]string, 0, len(canonicalGroup.TerminalIDs)),
		}
		for _, terminalID := range canonicalGroup.TerminalIDs {
			if _, exists := authoredTerminalIDs[terminalID]; exists {
				group.TerminalIDs = append(group.TerminalIDs, terminalID)
			}
		}
		if len(group.TerminalIDs) != 0 {
			merged.TerminalGroups = append(merged.TerminalGroups, group)
		}
	}
	return domain.EnsureTerminalGroups(merged)
}

func encodeAcceptedSession(candidate domain.Session) ([]byte, error) {
	if err := verifySessionContract(candidate); err != nil {
		return nil, err
	}
	data, err := domain.EncodeSession(candidate)
	if err != nil {
		return nil, err
	}
	if _, err := domain.DecodeSession(data); err != nil {
		return nil, err
	}
	return data, nil
}

func sessionsEqual(left, right domain.Session) bool {
	leftData, leftErr := domain.EncodeSession(left)
	rightData, rightErr := domain.EncodeSession(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftData, rightData)
}

func terminalByID(session *domain.Session, terminalID string) *domain.Terminal {
	if session == nil || strings.TrimSpace(terminalID) == "" {
		return nil
	}
	for index := range session.Terminals {
		if session.Terminals[index].ID == terminalID {
			return &session.Terminals[index]
		}
	}
	return nil
}

func contentNodeByID(node *domain.ContentNode, nodeID string) *domain.ContentNode {
	if node == nil || strings.TrimSpace(nodeID) == "" {
		return nil
	}
	if node.ID == nodeID {
		return node
	}
	for index := range node.Children {
		if found := contentNodeByID(&node.Children[index], nodeID); found != nil {
			return found
		}
	}
	return nil
}
