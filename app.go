package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/live"
	playerconfigservice "github.com/obalunenko/Fallout-Terminal/v2/internal/playerconfig"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
	tunnelservice "github.com/obalunenko/Fallout-Terminal/v2/internal/tunnel"
	updateservice "github.com/obalunenko/Fallout-Terminal/v2/internal/update"
	"github.com/obalunenko/logger"
)

const (
	serverInfoEvent         = "server-info"
	clientCountEvent        = "client-count"
	hackStateEvent          = "hack-state"
	coordinationStateEvent  = "coordination-state"
	sessionStateEvent       = "session-state"
	publicAccessStatusEvent = "public-access-status"
	agentAccessStatusEvent  = "agent-access-status"
	agentConfirmationsEvent = "agent-confirmations"
)

var (
	errApplicationContextRequired       = errors.New("application context is required")
	errApplicationShutdown              = errors.New("application shutdown")
	errApplicationStartupComplete       = errors.New("application startup complete")
	errApplicationStartupTimeout        = errors.New("application startup timed out")
	errApplicationCleanupComplete       = errors.New("application cleanup complete")
	errApplicationCleanupTimeout        = errors.New("application cleanup timed out")
	errPublicAccessClipboardUnavailable = errors.New("system clipboard is unavailable")
)

// SessionService is the lifecycle boundary for the ordered persistence worker.
// Session commands extend this interface when they are introduced.
type SessionService interface {
	Shutdown(context.Context) error
}

type sessionCommands interface {
	Create(context.Context) sessionservice.SessionResult
	Open(context.Context) sessionservice.SessionResult
	CopyDemo(context.Context) sessionservice.SessionResult
	Snapshot() sessionservice.ActiveSession
	// Reinstate undoes the opening whose Activation is activation (see
	// sessionservice.Service.Reinstate).
	Reinstate(activation uint64) bool
}

type sessionPlayerConfigCommands interface {
	Snapshot() sessionservice.ActiveSession
	AssociatePlayerConfig(context.Context, string) sessionservice.SessionResult
}

// sessionPathCommands opens and creates sessions at explicit paths, the
// session commands without their native dialog.
type sessionPathCommands interface {
	CreateAt(ctx context.Context, path, name string) sessionservice.SessionResult
	OpenAt(ctx context.Context, path string) sessionservice.SessionResult
}

// sessionDocumentReader reads and verifies a session file as opening it
// would, without opening it.
type sessionDocumentReader interface {
	ReadAt(ctx context.Context, path string) sessionservice.SessionResult
}

// playerConfigPathCommands opens and creates player configurations at
// explicit paths, the player-configuration commands without their native
// dialog.
type playerConfigPathCommands interface {
	CreateAt(ctx context.Context, path, name string) playerconfigservice.Result
	OpenAt(ctx context.Context, path string) playerconfigservice.Result
}

type sessionSnapshotService interface {
	Snapshot() sessionservice.ActiveSession
}

type sessionCommandStateCommands interface {
	ResetCommandState(context.Context, string, string) sessionservice.CommandStateResult
}

// PlayerConfigService owns trusted native selection and strict durable files.
type PlayerConfigService interface {
	Create(context.Context) playerconfigservice.Result
	Open(context.Context) playerconfigservice.Result
	LoadReferenced(string, string) playerconfigservice.Result
}

// LiveService owns canonical shared player state.
type LiveService interface {
	Update(domain.ContentNode, *string) (*domain.PublicLiveState, bool)
	Clear()
	Snapshot() *domain.PublicLiveState
	ForceHackSuccess() (*domain.PublicHackState, bool)
}

// CoordinationService owns process-local logical sessions, roster, claims,
// broadcast lifetime, and controller state behind one transaction boundary.
type CoordinationService interface {
	Snapshot() *domain.MasterCoordinationState
	AddCharacter(domain.CharacterCreatePayload) (*domain.MasterCoordinationState, error)
	StartBroadcast() (*domain.MasterCoordinationState, error)
}

// coordinationCorrectionService is the additive trusted roster/session seam.
// Keeping it additive lets focused lifecycle fakes provide only the commands
// they exercise while production control.Service implements the complete set.
type coordinationCorrectionService interface {
	UpdateCharacter(domain.CharacterUpdatePayload) (*domain.MasterCoordinationState, error)
	DeleteCharacter(domain.CharacterDeletePayload) (*domain.MasterCoordinationState, error)
	RenameLogicalSession(domain.LogicalSessionID, string) (*domain.MasterCoordinationState, error)
	AssignCharacter(domain.LogicalSessionID, domain.CharacterID) (*domain.MasterCoordinationState, error)
	ReleaseCharacter(domain.LogicalSessionID) (*domain.MasterCoordinationState, error)
	MoveCharacter(domain.CharacterID, domain.LogicalSessionID) (*domain.MasterCoordinationState, error)
}

type coordinationControllerService interface {
	SetActiveController(domain.LogicalSessionID) (*domain.MasterCoordinationState, error)
}

type coordinationTerminalGroupService interface {
	ReplaceTerminalGroups(context.Context, domain.TerminalGroupCandidate) (*domain.MasterCoordinationState, *controlservice.TerminalGroupMutation, error)
}

type coordinationAuthoringService interface {
	SaveAuthoring(context.Context, controlservice.AuthoringSaveRequest) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error)
}

type coordinationSceneResetService interface {
	ResetScene(context.Context, controlservice.SceneResetRequest) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error)
}

type coordinationFacilityPreviewService interface {
	PreviewFacility(context.Context, domain.FacilityPreview) controlservice.FacilityPreviewResult
}

type coordinationFacilityInspectionService interface {
	InspectFacilityDependencies(context.Context, controlservice.FacilityDependencyInspectionRequest) controlservice.FacilityDependencyInspectionResult
}

type coordinationFacilityResetService interface {
	ResetFacilityDevice(context.Context, controlservice.FacilityDeviceResetRequest) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error)
}

type coordinationFacilityTransitionService interface {
	ApplyFacilityDeviceTransition(context.Context, controlservice.FacilityDeviceTransitionRequest) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error)
}

type coordinationFacilityForceService interface {
	ForceFacilityDeviceState(context.Context, controlservice.FacilityDeviceForceRequest) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error)
}

type coordinationFacilityConditionActiveService interface {
	SetFacilityConditionActive(context.Context, controlservice.FacilityConditionActiveRequest) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error)
}

type coordinationFacilityLifecycleService interface {
	ReplaceFacility(*domain.Facility) (*domain.MasterCoordinationState, error)
}

type coordinationMasterEventDeferral interface {
	Commit()
	Discard(*domain.MasterCoordinationState)
}

type coordinationMasterEventDeferrer interface {
	DeferMasterEvents() coordinationMasterEventDeferral
}

type noopCoordinationMasterEventDeferral struct{}

func (noopCoordinationMasterEventDeferral) Commit() {}

func (noopCoordinationMasterEventDeferral) Discard(*domain.MasterCoordinationState) {}

// coordinationTerminalService is the trusted terminal-selection boundary. It
// keeps terminal choice, runtime checkpoints, and publication ordered by the
// same coordinator that owns assignments and controller authority.
type coordinationTerminalService interface {
	RequestTerminalActivation(domain.TerminalTarget) (*domain.MasterCoordinationState, error)
	RequestTerminalClear() (*domain.MasterCoordinationState, error)
	ResetFailedHack(domain.TerminalTarget) (*domain.MasterCoordinationState, error)
}

type coordinationTerminalCanonicalRefreshService interface {
	RefreshActiveTerminal(domain.TerminalTarget) (*domain.MasterCoordinationState, error)
}

type coordinationTerminalDecisionService interface {
	ResolveTerminalSwitch(domain.SwitchID, domain.TerminalSwitchChoice) (*domain.MasterCoordinationState, error)
}

type coordinationCommandExecutionService interface {
	ResolveCommandExecution(context.Context, string, domain.CommandExecutionDecision) (*domain.MasterCoordinationState, *controlservice.CommandStateMutation, *domain.FacilityOperationResult, error)
}

type coordinationCommandStateResetService interface {
	ResetCommandState(context.Context, string, string) (*domain.MasterCoordinationState, *controlservice.CommandStateMutation, error)
}

type coordinationTerminalNavigationService interface {
	ResolveTerminalNavigation(string, domain.TerminalNavigationDecision) (*domain.MasterCoordinationState, error)
}

type coordinationBroadcastLifecycleService interface {
	EndBroadcast() (*domain.MasterCoordinationState, error)
}

type coordinationPlayerConfigService interface {
	InstallPlayerConfig(domain.PlayerConfigHandle, []domain.CharacterRosterEntry) (*domain.MasterCoordinationState, error)
	ClearPlayerConfig() (*domain.MasterCoordinationState, error)
}

type coordinationShutdownService interface {
	Shutdown()
}

type coordinatedHackSuccess interface {
	ForceHackSuccess() (*domain.PublicHackState, bool)
}

// coordinatedExpectedHack runs the trusted hacking operations for a caller
// that decided them on one puzzle: the coordinator refuses them with
// controlservice.ErrHackStale, in the commit that would act, once another
// terminal or puzzle is active.
type coordinatedExpectedHack interface {
	ForceExpectedHackSuccess(controlservice.PuzzleExpectation) (*domain.PublicHackState, error)
	ResetExpectedFailedHack(domain.TerminalTarget, controlservice.PuzzleExpectation) (*domain.MasterCoordinationState, error)
}

// Browser is the allowlisted external-browser boundary.
type Browser interface {
	OpenURL(string) error
}

// ClipboardWriter is the native-only boundary for one-shot trusted text.
type ClipboardWriter interface {
	SetText(string) bool
}

// PlayerServer owns the in-process HTTP/Connect listener.
type PlayerServer interface {
	Start(context.Context) (domain.ServerInfo, error)
	Stop(context.Context) error
}

// playerPublisher is implemented by the complete player server. Keeping
// publication separate from the lifecycle interface preserves construction
// compatibility with partial-start and test servers while making every live
// bridge mutation observable by connected browsers.
type playerPublisher interface {
	PublishUpdate()
	PublishHack()
}

// DesktopRuntime represents the readiness and release boundary of the desktop
// host independently of Wails globals.
type DesktopRuntime interface {
	Ready(context.Context) error
	Close(context.Context) error
}

type logDirectoryOpener interface {
	OpenDirectory(string) error
}

// EventSink publishes narrow, public values to the Overseer frontend.
type EventSink interface {
	Emit(name string, payload any) error
}

// PublicAccessSettingsStore persists only the versioned, non-secret public-
// access preferences. Production credentials remain behind SecretStore.
type PublicAccessSettingsStore interface {
	Load() (tunnelservice.PublicAccessPreferences, error)
	Save(tunnelservice.PublicAccessPreferences) error
}

// PublicAccessCore owns the embedded endpoint lifecycle and its secret-free
// state. App exposes only trusted desktop methods around this core.
type PublicAccessCore interface {
	Initialize(context.Context) tunnelservice.PublicAccessSnapshot
	Snapshot() tunnelservice.PublicAccessSnapshot
	Start(context.Context, uint64) tunnelservice.PublicAccessResult
	Stop(context.Context, uint64) tunnelservice.PublicAccessResult
	Reconfigure(context.Context, tunnelservice.PublicAccessMutation) tunnelservice.PublicAccessResult
	Shutdown(context.Context) error
}

// ApplicationUpdateService is the transport-neutral update boundary exposed
// through the narrow desktop facade. Provider and replacement details remain
// owned by internal/update and its composition adapters.
type ApplicationUpdateService interface {
	Snapshot() updateservice.UpdateSnapshot
	Status(context.Context) updateservice.UpdateSnapshot
	ResolveOffer(context.Context, string, updateservice.OfferDecision) updateservice.CommandResult
	ResolveRestart(context.Context, string, updateservice.RestartDecision) updateservice.CommandResult
}

// coordinationStateObserver receives accepted private coordination snapshots
// for root-owned side effects that are not part of the frontend event bridge.
type coordinationStateObserver interface {
	observeCoordinationState(*domain.MasterCoordinationState)
}

// agentStateObserver is told about every session state and coordination
// state the App accepts, so the agent can withdraw confirmations whose
// guarded state changed and finish event waits (research R9). The App calls
// it after the frontend event, outside its own locks. The coordinator may
// still hold its lock (it publishes from inside its transactions), so an
// implementation must return at once and read the new state elsewhere.
type agentStateObserver interface {
	observeAgentState()
}

// activityObserver receives every semantic audit event of the coordinator
// with its commit revision, the feed of the agent's player-action history
// (research R9). The App calls it from recordAuditEvents, which runs inside
// the coordinator's commit and so in commit order. The coordinator's lock,
// and for Overseer commands the App's coordination-command lock, may still be
// held, so an implementation must return at once and must not call back into
// the App or the coordinator.
type activityObserver interface {
	observeActivity(events []controlservice.AuditEvent, revision uint64)
}

// agentAccessCore is the local agent endpoint behind the «ПОМОЩНИК CLAUDE»
// panel. *agentAccessController implements it.
type agentAccessCore interface {
	Restore(context.Context)
	Snapshot() agentAccessStatus
	Enable(context.Context, uint64) agentAccessResult
	Disable(context.Context, uint64) agentAccessResult
	ReplaceKey(context.Context, uint64) agentAccessResult
	Shutdown(context.Context) error
}

// agentConfirmationDecider resolves the Overseer-card confirmations of the
// local agent. *agent.Service implements it; a confirmed action applies on
// the caller's goroutine through the App's own methods.
type agentConfirmationDecider interface {
	DecideConfirmation(ctx context.Context, id string, decision agent.Decision) (agentv1.ConfirmationOutcome, bool)
}

// AppDependencies contains constructed services. Construction acquires no
// external resources; Start owns acquisition in contract order.
type AppDependencies struct {
	Sessions             SessionService
	PlayerConfigs        PlayerConfigService
	Live                 LiveService
	Coordination         CoordinationService
	CoordinationEvents   coordinationMasterEventDeferrer
	Player               PlayerServer
	Desktop              DesktopRuntime
	Browser              Browser
	LogDirectoryOpener   logDirectoryOpener
	LogDirectory         string
	ActiveLogPath        func() string
	Clipboard            ClipboardWriter
	Events               EventSink
	PublicSettings       PublicAccessSettingsStore
	PublicSecrets        tunnelservice.SecretStore
	PublicAccess         PublicAccessCore
	Updates              ApplicationUpdateService
	CoordinationObserver coordinationStateObserver
	AgentStateObserver   agentStateObserver
	ActivityObserver     activityObserver
	AgentAccess          agentAccessCore
	AgentConfirmations   agentConfirmationDecider
	PasswordEntropy      io.Reader
	Logger               logger.Logger
	StartupTimeout       time.Duration
	ShutdownTimeout      time.Duration
}

// RuntimeStatus is the synchronous startup/status snapshot used to avoid
// losing events emitted before the frontend subscribes.
type RuntimeStatus struct {
	ServerInfo        *domain.ServerInfo              `json:"serverInfo"`
	ClientCount       int                             `json:"clientCount"`
	HackState         *domain.PublicHackState         `json:"hackState"`
	StartupError      string                          `json:"startupError,omitempty"`
	SaveState         string                          `json:"saveState"`
	RequestedRevision uint64                          `json:"requestedRevision"`
	SavedRevision     uint64                          `json:"savedRevision"`
	CoordinationState *domain.MasterCoordinationState `json:"coordinationState"`
}

// CommandResult is used for privileged commands that do not return a model.
type CommandResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// LogAccessResult identifies the fixed retained-log location even when the
// native shell cannot open it, so the Overseer can navigate there manually.
type LogAccessResult struct {
	OK            bool   `json:"ok"`
	Error         string `json:"error,omitempty"`
	DirectoryPath string `json:"directoryPath"`
	ActiveLogPath string `json:"activeLogPath,omitempty"`
}

// ApplicationUpdateSnapshot is the narrow, non-sensitive update projection
// exposed to the Overseer. Provider metadata, verification evidence, local
// paths, and helper state remain behind the native boundary.
type ApplicationUpdateSnapshot struct {
	Revision         uint64  `json:"revision"`
	AttemptID        string  `json:"attemptId,omitempty"`
	State            string  `json:"state"`
	InstalledVersion string  `json:"installedVersion"`
	AvailableVersion string  `json:"availableVersion,omitempty"`
	ReleaseNotes     string  `json:"releaseNotes,omitempty"`
	BytesDownloaded  uint64  `json:"bytesDownloaded"`
	DownloadSize     *uint64 `json:"downloadSize,omitempty"`
	FailedStage      string  `json:"failedStage,omitempty"`
	ErrorMessage     string  `json:"errorMessage,omitempty"`
	RecoveryAction   string  `json:"recoveryAction,omitempty"`
}

type ApplicationUpdateOfferDecisionPayload struct {
	AttemptID string `json:"attemptId"`
	Decision  string `json:"decision"`
}

type ApplicationUpdateRestartDecisionPayload struct {
	AttemptID string `json:"attemptId"`
	Decision  string `json:"decision"`
}

// ApplicationUpdateCommandResult includes the authoritative snapshot for
// both accepted and rejected decisions.
type ApplicationUpdateCommandResult struct {
	OK       bool                      `json:"ok"`
	Error    string                    `json:"error,omitempty"`
	Snapshot ApplicationUpdateSnapshot `json:"snapshot"`
}

// SessionStateResult returns the canonical durable document and its
// session-owned revision after a trusted command-state mutation.
type SessionStateResult struct {
	OK       bool            `json:"ok"`
	Error    string          `json:"error,omitempty"`
	Revision uint64          `json:"revision"`
	Session  *domain.Session `json:"session,omitempty"`
}

// SessionStateEvent is emitted only after a command-state mutation reaches
// durability. It intentionally excludes the user-selected file path.
type SessionStateEvent struct {
	Revision uint64          `json:"revision"`
	Session  *domain.Session `json:"session"`
	// AuthoringChange attributes an agent authoring save, so the Overseer can
	// record it as one undo step. It is nil for Overseer saves and live
	// changes.
	AuthoringChange *AuthoringChangeAttribution `json:"authoringChange,omitempty"`
	// DocumentChange announces a session or player configuration that
	// Claude opened or created. It is nil for saves and live changes.
	DocumentChange *SessionDocumentChange `json:"documentChange,omitempty"`
}

// SessionDocumentChange marks a session-state event that carries a session
// or player configuration Claude opened, created, or linked. The Overseer
// installs the event's session as the result of its own session or
// player-configuration command, which no Overseer dialog waited for.
type SessionDocumentChange struct {
	// Opened is true when the session replaced the open one; FilePath is
	// then its file.
	Opened   bool   `json:"opened"`
	FilePath string `json:"filePath,omitempty"`
	// AuthoringRevision is the session's authoring revision after the
	// change.
	AuthoringRevision uint64 `json:"authoringRevision"`
}

// AuthoringChangeAttribution names who made an authoring save and the step
// label the Overseer's undo history shows as «CLAUDE: <label>».
type AuthoringChangeAttribution struct {
	Actor                     domain.FacilityChangeActor `json:"actor"`
	Label                     string                     `json:"label"`
	PreviousAuthoringRevision uint64                     `json:"previousAuthoringRevision"`
	AuthoringRevision         uint64                     `json:"authoringRevision"`
}

// TerminalGroupReplacementPayload is the private complete-set authoring
// request. Both revisions are captured from the canonical state reviewed by
// the Overseer.
type TerminalGroupReplacementPayload struct {
	TerminalGroups               []domain.TerminalGroup `json:"terminalGroups"`
	ExpectedSessionRevision      uint64                 `json:"expectedSessionRevision"`
	ExpectedCoordinationRevision uint64                 `json:"expectedCoordinationRevision"`
}

// TerminalGroupReplacementResult returns both authoritative owners on success
// and on stale rejection so the frontend never keeps an optimistic draft.
type TerminalGroupReplacementResult struct {
	OK                bool                            `json:"ok"`
	Error             string                          `json:"error,omitempty"`
	SessionRevision   uint64                          `json:"sessionRevision"`
	Session           *domain.Session                 `json:"session,omitempty"`
	CoordinationState *domain.MasterCoordinationState `json:"coordinationState"`
	AuthoringRevision uint64                          `json:"authoringRevision,omitempty"`
}

// AuthoringSavePayload is one complete authored session saved against the
// authoring revision the Overseer last saw. Live values in Session are
// ignored; the session service keeps its own.
type AuthoringSavePayload struct {
	Session                   *domain.Session `json:"session"`
	ExpectedAuthoringRevision uint64          `json:"expectedAuthoringRevision"`
	CorrelationID             string          `json:"correlationId"`
}

// SceneResetPayload restores the starting scene against the revisions the
// Overseer counted its confirmation against.
type SceneResetPayload struct {
	ExpectedSessionRevision  uint64 `json:"expectedSessionRevision"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// PresentationPayload asks what players see of every terminal. A non-zero
// expected authoring revision rejects an explanation of older edits.
type PresentationPayload struct {
	ExpectedAuthoringRevision uint64 `json:"expectedAuthoringRevision"`
}

// PresentationResult explains, per terminal and node, what players see now
// and which display rule decides it.
type PresentationResult struct {
	OK                bool                       `json:"ok"`
	Failure           domain.FacilityFailureCode `json:"failure,omitempty"`
	SessionRevision   uint64                     `json:"sessionRevision"`
	FacilityRevision  uint64                     `json:"facilityRevision"`
	AuthoringRevision uint64                     `json:"authoringRevision"`
	Terminals         []live.TerminalExplanation `json:"terminals"`
}

// FacilityPreviewPayload selects one detached state or condition override for
// a single terminal at the exact facility revision inspected by the Overseer.
type FacilityPreviewPayload struct {
	ExpectedFacilityRevision  uint64                             `json:"expectedFacilityRevision"`
	ExpectedAuthoringRevision uint64                             `json:"expectedAuthoringRevision"`
	TerminalID                string                             `json:"terminalId"`
	DeviceState               *domain.FacilityDeviceStatePreview `json:"deviceState,omitempty"`
	Condition                 *domain.FacilityConditionPreview   `json:"condition,omitempty"`
}

// FacilityPreviewResult is a detached, private pair of terminal projections:
// what players see now (Current) and under the override (Terminal).
type FacilityPreviewResult struct {
	OK               bool                       `json:"ok"`
	Failure          domain.FacilityFailureCode `json:"failure,omitempty"`
	Issues           []domain.FacilityIssue     `json:"issues,omitempty"`
	FacilityRevision uint64                     `json:"facilityRevision"`
	Terminal         *domain.PublicLiveState    `json:"terminal,omitempty"`
	Current          *domain.PublicLiveState    `json:"current,omitempty"`
	Differences      []live.PreviewDifference   `json:"differences,omitempty"`
}

// FacilityDeviceResetPayload restores one device and its directly scoped
// conditions after the Overseer confirms the operation.
type FacilityDeviceResetPayload struct {
	DeviceID                 string `json:"deviceId"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// FacilityDeviceTransitionPayload runs one authored transition of one device
// from the Overseer play card.
type FacilityDeviceTransitionPayload struct {
	DeviceID                 string `json:"deviceId"`
	TransitionID             string `json:"transitionId"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// FacilityDeviceForcePayload sets one device to any of its states, without
// transitions, preconditions, or fault effects.
type FacilityDeviceForcePayload struct {
	DeviceID                 string `json:"deviceId"`
	StateID                  string `json:"stateId"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// FacilityConditionActivePayload switches the current position of one fault.
type FacilityConditionActivePayload struct {
	ConditionID              string `json:"conditionId"`
	Active                   bool   `json:"active"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// FacilityDependencyInspectionPayload identifies one stable authored entity
// without exposing the facility graph through the player service.
type FacilityDependencyInspectionPayload struct {
	Target                   *domain.FacilityEntityReference `json:"target"`
	ExpectedSessionRevision  uint64                          `json:"expectedSessionRevision"`
	ExpectedFacilityRevision uint64                          `json:"expectedFacilityRevision"`
}

// FacilityDependencyInspectionResult is the detached private dependency
// projection for one canonical session revision.
type FacilityDependencyInspectionResult struct {
	OK               bool                             `json:"ok"`
	Failure          domain.FacilityFailureCode       `json:"failure"`
	Issues           []domain.FacilityIssue           `json:"issues,omitempty"`
	SessionRevision  uint64                           `json:"sessionRevision"`
	FacilityRevision uint64                           `json:"facilityRevision"`
	Report           *domain.FacilityDependencyReport `json:"report,omitempty"`
}

// PublicAccessPreferences is the secret-free native desktop projection.
type PublicAccessPreferences struct {
	Version                   uint32 `json:"version"`
	EnabledPreference         bool   `json:"enabledPreference"`
	ReservedDomain            string `json:"reservedDomain,omitempty"`
	Username                  string `json:"username"`
	ProviderTokenPresentHint  bool   `json:"providerTokenPresentHint"`
	PlayerPasswordPresentHint bool   `json:"playerPasswordPresentHint"`
	Revision                  uint64 `json:"revision"`
}

type PublicAccessStatus struct {
	State            string `json:"state"`
	Generation       uint64 `json:"generation"`
	SettingsRevision uint64 `json:"settingsRevision"`
	PublicURL        string `json:"publicUrl,omitempty"`
	ErrorCategory    string `json:"errorCategory,omitempty"`
	ErrorMessage     string `json:"errorMessage,omitempty"`
}

type PublicAccessSnapshot struct {
	Preferences            PublicAccessPreferences `json:"preferences"`
	ProviderTokenPresence  string                  `json:"providerTokenPresence"`
	PlayerPasswordPresence string                  `json:"playerPasswordPresence"`
	Status                 PublicAccessStatus      `json:"status"`
}

// SavePublicAccessSettingsPayload is ephemeral trusted input. Its secret
// fields are consumed into byte buffers and are never copied into a result,
// event, status, or persistence model.
type SavePublicAccessSettingsPayload struct {
	ExpectedRevision          uint64 `json:"expectedRevision"`
	EnabledPreference         bool   `json:"enabledPreference"`
	ReservedDomain            string `json:"reservedDomain,omitempty"`
	Username                  string `json:"username"`
	ReplacementProviderToken  string `json:"replacementProviderToken,omitempty"`
	DeleteProviderToken       bool   `json:"deleteProviderToken,omitempty"`
	ReplacementPlayerPassword string `json:"replacementPlayerPassword,omitempty"`
	DeletePlayerPassword      bool   `json:"deletePlayerPassword,omitempty"`
}

type PublicAccessCommandPayload struct {
	ExpectedRevision uint64 `json:"expectedRevision"`
}

type PublicAccessCommandResult struct {
	OK       bool                 `json:"ok"`
	Error    string               `json:"error,omitempty"`
	Snapshot PublicAccessSnapshot `json:"snapshot"`
}

// GeneratedPlayerPasswordResult is deliberately not reusable and contains no
// snapshot. GeneratedPassword is populated only after secure-store replacement
// and settings persistence both succeed.
type GeneratedPlayerPasswordResult struct {
	OK                bool   `json:"ok"`
	Error             string `json:"error,omitempty"`
	GeneratedPassword string `json:"generatedPassword,omitempty"`
	SettingsRevision  uint64 `json:"settingsRevision"`
}

// CoordinationCommandResult returns the authoritative detached state for
// both accepted and rejected roster/broadcast commands.
type CoordinationCommandResult struct {
	OK    bool                            `json:"ok"`
	Error string                          `json:"error,omitempty"`
	State *domain.MasterCoordinationState `json:"state"`
}

// ResolveCommandExecutionResult is the private Overseer-only response to one
// exact pending command decision.
type ResolveCommandExecutionResult struct {
	OK             bool                            `json:"ok"`
	Error          string                          `json:"error,omitempty"`
	State          *domain.MasterCoordinationState `json:"state"`
	FacilityResult *domain.FacilityOperationResult `json:"facilityResult,omitempty"`
}

// ResolveTerminalNavigationResult is the private response for one exact
// forward/return decision and its resulting authoritative coordination state.
type ResolveTerminalNavigationResult struct {
	OK    bool                            `json:"ok"`
	Error string                          `json:"error,omitempty"`
	State *domain.MasterCoordinationState `json:"state"`
}

// PlayerConfigCommandResult combines durable metadata with authoritative roster state.
type PlayerConfigCommandResult struct {
	OK       bool                            `json:"ok"`
	Canceled bool                            `json:"canceled"`
	Error    string                          `json:"error,omitempty"`
	Config   *domain.PlayerConfigMetadata    `json:"playerConfig,omitempty"`
	Session  *domain.Session                 `json:"session,omitempty"`
	State    *domain.MasterCoordinationState `json:"state"`
	// AuthoringRevision is set after a player-config association.
	AuthoringRevision uint64 `json:"authoringRevision,omitempty"`
}

// TerminalSwitchCommandResult describes either a completed terminal selection
// or a later decision gate. SwitchID remains empty for direct activation and
// clear operations; unfinished-puzzle choices populate it in the US8 flow.
type TerminalSwitchCommandResult struct {
	OK       bool                            `json:"ok"`
	Error    string                          `json:"error,omitempty"`
	Status   string                          `json:"status,omitempty"`
	SwitchID domain.SwitchID                 `json:"switchId,omitempty"`
	State    *domain.MasterCoordinationState `json:"state"`
}

// CharacterCreatePayload carries one complete trusted player profile and the
// coordination revision it was based on.
type CharacterCreatePayload struct {
	Name                string `json:"name"`
	Intelligence        int    `json:"intelligence"`
	HackerPerkAvailable *bool  `json:"hackerPerkAvailable"`
	ExpectedRevision    uint64 `json:"expectedRevision"`
}

// CharacterUpdatePayload carries a complete replacement profile for one
// stable roster identity and the coordination revision it was based on.
type CharacterUpdatePayload struct {
	CharacterID         domain.CharacterID `json:"characterId"`
	Name                string             `json:"name"`
	Intelligence        int                `json:"intelligence"`
	HackerPerkAvailable *bool              `json:"hackerPerkAvailable"`
	ExpectedRevision    uint64             `json:"expectedRevision"`
}

// CharacterDeletePayload identifies one stable roster identity and the
// coordination revision the deletion was based on.
type CharacterDeletePayload struct {
	CharacterID      domain.CharacterID `json:"characterId"`
	ExpectedRevision uint64             `json:"expectedRevision"`
}

// LogicalSessionRenamePayload changes only a process-local fallback label.
type LogicalSessionRenamePayload struct {
	SessionID    domain.LogicalSessionID `json:"sessionId"`
	FallbackName string                  `json:"fallbackName"`
}

// AssignmentPayload assigns one available character to one unassigned
// logical session.
type AssignmentPayload struct {
	SessionID   domain.LogicalSessionID `json:"sessionId"`
	CharacterID domain.CharacterID      `json:"characterId"`
}

// MoveCharacterPayload atomically transfers one stable character identity.
type MoveCharacterPayload struct {
	CharacterID domain.CharacterID      `json:"characterId"`
	ToSessionID domain.LogicalSessionID `json:"toSessionId"`
}

// LiveTerminalPayload is the validated set-live bridge input.
type LiveTerminalPayload struct {
	TerminalID   string             `json:"terminalId"`
	TerminalName string             `json:"terminalName"`
	Tree         domain.ContentNode `json:"tree"`
	HackLevel    int                `json:"hackLevel"`
	IntroText    string             `json:"introText"`
}

// TerminalSwitchDecisionPayload resolves one opaque unfinished-puzzle switch
// request with an exact allowlisted decision.
type TerminalSwitchDecisionPayload struct {
	SwitchID domain.SwitchID             `json:"switchId"`
	Decision domain.TerminalSwitchChoice `json:"decision"`
}

// CommandExecutionDecisionPayload resolves one exact server-owned pending
// request. The authored prompt itself is carried only by coordination state.
type CommandExecutionDecisionPayload struct {
	RequestID string                          `json:"requestId"`
	Decision  domain.CommandExecutionDecision `json:"decision"`
}

type TerminalNavigationDecisionPayload struct {
	RequestID string                            `json:"requestId"`
	Decision  domain.TerminalNavigationDecision `json:"decision"`
}

// ResetCommandStatePayload addresses one authored state-changing command by
// stable terminal and command IDs.
type ResetCommandStatePayload struct {
	TerminalID string `json:"terminalId"`
	CommandID  string `json:"commandId"`
}

// App is the Wails composition root. Domain behavior remains in internal
// packages; App owns lifecycle and the narrow desktop facade.
type App struct {
	lifecycleMu           sync.Mutex
	coordinationCommandMu sync.Mutex
	publicAccessCommandMu sync.Mutex
	mu                    sync.RWMutex

	deps   AppDependencies
	root   context.Context
	ctx    context.Context
	cancel context.CancelCauseFunc
	log    logger.Logger

	phase                    string
	serverInfo               *domain.ServerInfo
	clientCount              int
	hackState                *domain.PublicHackState
	coordinationState        *domain.MasterCoordinationState
	startupError             string
	saveState                string
	requestedRevision        uint64
	savedRevision            uint64
	publishedSessionRevision uint64
	playerStarted            bool
	desktopReady             bool
	sessionsClosed           bool
	processStateCleared      bool
	publicAccessClosed       bool
	agentAccessClosed        bool
	stopped                  bool

	publicAccessLoaded      bool
	publicAccessPreferences tunnelservice.PublicAccessPreferences
	providerTokenPresence   tunnelservice.SecretPresence
	playerPasswordPresence  tunnelservice.SecretPresence
	publicAccessStatus      tunnelservice.PublicAccessStatus

	// documentCommand, guarded by mu, is the latest session or
	// player-configuration command; CheckSession, DescribePresentation,
	// PreviewFacility, and InspectFacilityDependencies read around it (see
	// documentRead).
	documentCommand *documentCommand
}

// documentCommand is a session or player-configuration command. It holds
// coordinationCommandMu through its file dialog, then changes the session
// and, in later steps, the coordinator's facility and player configuration.
// Its session change advances the authoring revision, unless it links the
// player configuration the session already links.
type documentCommand struct {
	// authoringRevision is the session's authoring revision when the
	// command started.
	authoringRevision uint64
	done              chan struct{} // closed when the command ends
}

// running reports whether the command has not ended.
func (command *documentCommand) running() bool {
	select {
	case <-command.done:
		return false
	default:
		return true
	}
}

// startDocumentCommand marks a session or player-configuration command as
// started; the caller holds coordinationCommandMu and calls the returned
// function when the command ends.
func (app *App) startDocumentCommand() (end func()) {
	command := &documentCommand{done: make(chan struct{})}
	if sessions, ok := app.deps.Sessions.(sessionSnapshotService); ok {
		command.authoringRevision = sessions.Snapshot().AuthoringRevision
	}
	app.mu.Lock()
	app.documentCommand = command
	app.mu.Unlock()
	return func() { close(command.done) }
}

func (app *App) latestDocumentCommand() *documentCommand {
	app.mu.RLock()
	defer app.mu.RUnlock()
	return app.documentCommand
}

// lifecyclePhase returns the host-owned lifecycle observation used by Go
// tests and adapters. It is deliberately absent from RuntimeStatus and every
// protobuf/native DTO; the Overseer derives presentation from serverInfo and
// startupError instead.
func (app *App) lifecyclePhase() string {
	app.mu.RLock()
	defer app.mu.RUnlock()
	return app.phase
}

// NewApp constructs the application without acquiring external resources.
func NewApp(ctx context.Context) *App {
	return NewAppWithDependencies(ctx, AppDependencies{})
}

// NewAppWithDependencies constructs a testable composition root.
func NewAppWithDependencies(ctx context.Context, deps AppDependencies) *App {
	if ctx == nil {
		panic(errApplicationContextRequired)
	}
	preferences := tunnelservice.DefaultPublicAccessPreferences()
	applicationLogger := deps.Logger
	if applicationLogger == nil {
		applicationLogger = logger.FromContext(ctx)
	}
	app := &App{
		deps: deps, root: ctx, ctx: ctx, log: applicationLogger, phase: "constructed", saveState: string(sessionservice.SaveStateIdle),
		publicAccessPreferences: preferences,
		providerTokenPresence:   tunnelservice.SecretUnknown,
		playerPasswordPresence:  tunnelservice.SecretUnknown,
		publicAccessStatus: tunnelservice.PublicAccessStatus{
			State: tunnelservice.LifecycleDisabled, SettingsRevision: preferences.Revision,
		},
	}
	if deps.Coordination != nil {
		app.coordinationState = domain.CloneMasterCoordinationState(deps.Coordination.Snapshot())
	}
	return app
}

func (app *App) recordOperation(operation, outcome string, fields logger.Fields) {
	if app == nil || app.log == nil {
		return
	}
	entry := app.log.WithFields(fields).WithFields(logger.Fields{
		"operation": operation,
		"outcome":   outcome,
	})
	switch outcome {
	case "failed", "rejected":
		entry.Warn("application operation completed")
	default:
		entry.Info("application operation completed")
	}
}

// recordAuditEvents writes the coordinator's audit events to the retained
// log and passes them, in the same order, to the activity observer.
func (app *App) recordAuditEvents(events []controlservice.AuditEvent, revision uint64) {
	if app == nil {
		return
	}
	if app.deps.ActivityObserver != nil && len(events) > 0 {
		app.deps.ActivityObserver.observeActivity(events, revision)
	}
	if app.log == nil {
		return
	}
	for _, event := range events {
		fields := logger.Fields{"event": event.Name, "outcome": event.Outcome, "revision": revision}
		if facilityAuditEvent(event.Name) {
			outcome := facilityAuditOutcome(event.Outcome)
			fields["outcome"] = outcome
			addFacilityAuditLogFields(fields, event)
			app.recordRuntimeAuditEvent(outcome, fields)
			continue
		}
		if event.Decision != "" {
			fields["decision"] = event.Decision
		}
		if event.Reason != "" {
			fields["reason"] = event.Reason
		}
		if event.SessionID != "" {
			fields["session_id"] = string(event.SessionID)
		}
		if event.Role != "" {
			fields["role"] = string(event.Role)
		}
		if event.PreviousRole != "" {
			fields["previous_role"] = string(event.PreviousRole)
		}
		if event.RequestID != "" {
			fields["request_id"] = event.RequestID
		}
		if event.BroadcastID != "" {
			fields["broadcast_id"] = string(event.BroadcastID)
		}
		if event.TerminalID != "" {
			fields["terminal_id"] = event.TerminalID
		}
		if event.CommandID != "" {
			fields["command_id"] = event.CommandID
		}
		if event.Mode != "" {
			fields["mode"] = event.Mode
		}
		if event.PuzzleID != "" {
			fields["puzzle_id"] = event.PuzzleID
		}
		if event.PreviousPuzzleID != "" {
			fields["previous_puzzle_id"] = event.PreviousPuzzleID
		}
		if facts := event.Facility; facts != nil && facts.Action == controlservice.FacilityAuditActionCapabilityBlock {
			// A fault-blocked request logs what was blocked and by which faults (FR-006).
			fields["facility_action"] = string(facts.Action)
			fields["capability"] = string(facts.Capability)
			fields["condition_ids"] = sortedUniqueAuditIDs(facts.ConditionIDs)
			if facts.EntryID != "" {
				fields["entry_id"] = facts.EntryID
			}
			if event.CommandID == "" && facts.CommandID != "" {
				fields["command_id"] = facts.CommandID
			}
		}
		if strings.HasPrefix(event.Name, "hack.") {
			fields["attempts_left"] = event.AttemptsLeft
			if event.Name == "hack.started" {
				fields["hack_level"] = event.HackLevel
				fields["attempts_max"] = event.AttemptsMax
			}
		}
		app.recordRuntimeAuditEvent(event.Outcome, fields)
	}
}

func (app *App) recordRuntimeAuditEvent(outcome string, fields logger.Fields) {
	entry := app.log.WithFields(fields)
	switch outcome {
	case "failed", "declined", "rejected", "stale", "superseded", "duplicate", "invalid", "conflict", "interrupted",
		"unassigned", "not-controller", "controller-disconnected", "stale-broadcast", "stale-terminal", "fault-blocked":
		entry.Warn("runtime audit event")
	default:
		entry.Info("runtime audit event")
	}
}

func facilityAuditEvent(name string) bool {
	switch name {
	case "facility.request_received", "facility.decision", "facility.transition", "facility.failure",
		"facility.reset", "facility.overseer_transition", "facility.force", "facility.fault":
		return true
	default:
		return false
	}
}

func facilityAuditOutcome(outcome string) string {
	switch outcome {
	case "pending", "succeeded", "failed", "declined", "rejected", "committed", "unchanged",
		"stale", "duplicate", "conflict", "invalid", "missing-reference", "invalid-transition",
		"precondition-failed", "stale-revision", "invalid-configuration", "persistence-failed",
		"runtime-context-ended":
		return outcome
	default:
		return "invalid"
	}
}

func addFacilityAuditLogFields(fields logger.Fields, event controlservice.AuditEvent) {
	facts := event.Facility
	if facts == nil {
		return
	}
	if facilityAuditDecision(event.Decision) {
		fields["decision"] = event.Decision
	}
	correlationID := facts.CorrelationID
	if correlationID == "" {
		correlationID = event.RequestID
	}
	if correlationID != "" {
		fields["correlation_id"] = correlationID
	}
	if event.RequestID != "" {
		fields["request_id"] = event.RequestID
	}
	broadcastID := event.BroadcastID
	if broadcastID == "" {
		broadcastID = facts.BroadcastID
	}
	if broadcastID != "" {
		fields["broadcast_id"] = string(broadcastID)
	}
	terminalID := event.TerminalID
	if terminalID == "" {
		terminalID = facts.TerminalID
	}
	if terminalID != "" {
		fields["terminal_id"] = terminalID
	}
	commandID := event.CommandID
	if commandID == "" {
		commandID = facts.CommandID
	}
	if commandID != "" {
		fields["command_id"] = commandID
	}
	if knownFacilityAuditAction(facts.Action) {
		fields["facility_action"] = string(facts.Action)
	}
	fields["previous_facility_revision"] = facts.PreviousFacilityRevision
	fields["resulting_facility_revision"] = facts.ResultingFacilityRevision
	fields["device_ids"] = sortedUniqueAuditIDs(facts.DeviceIDs)
	fields["condition_ids"] = sortedUniqueAuditIDs(facts.ConditionIDs)
	if transitions := sortedDeviceAuditTransitions(facts.DeviceTransitions); len(transitions) != 0 {
		fields["device_transitions"] = transitions
	}
	if transitions := sortedConditionAuditTransitions(facts.ConditionTransitions); len(transitions) != 0 {
		fields["condition_transitions"] = transitions
	}
	if facts.Action == controlservice.FacilityAuditActionReset &&
		(facts.ResetScope == "device" || facts.ResetScope == "facility") {
		fields["reset_scope"] = facts.ResetScope
	}
	switch {
	case facts.Action == controlservice.FacilityAuditActionTransition && facts.TransitionID != "":
		fields["transition_id"] = facts.TransitionID
	case facts.Action == controlservice.FacilityAuditActionForce && facts.TargetStateID != "":
		fields["target_state_id"] = facts.TargetStateID
	case facts.Action == controlservice.FacilityAuditActionFault && facts.TargetActive != nil:
		fields["target_active"] = *facts.TargetActive
	}
	if knownFacilityFailure(facts.Failure) && facts.Failure != domain.FacilityFailureUnspecified {
		fields["facility_failure"] = string(facts.Failure)
	}
}

func facilityAuditDecision(decision string) bool {
	switch decision {
	case "approve", "decline", "reject":
		return true
	default:
		return false
	}
}

func knownFacilityAuditAction(action controlservice.FacilityAuditAction) bool {
	switch action {
	case controlservice.FacilityAuditActionCommand,
		controlservice.FacilityAuditActionReset,
		controlservice.FacilityAuditActionTransition,
		controlservice.FacilityAuditActionForce,
		controlservice.FacilityAuditActionFault:
		return true
	default:
		return false
	}
}

func knownFacilityFailure(failure domain.FacilityFailureCode) bool {
	switch failure {
	case domain.FacilityFailureUnspecified,
		domain.FacilityFailureRejected,
		domain.FacilityFailureMissingReference,
		domain.FacilityFailureInvalidTransition,
		domain.FacilityFailurePreconditionFailed,
		domain.FacilityFailureStaleRevision,
		domain.FacilityFailureConflict,
		domain.FacilityFailureDuplicate,
		domain.FacilityFailureInvalidConfiguration,
		domain.FacilityFailurePersistenceFailed,
		domain.FacilityFailureRuntimeContextEnded:
		return true
	default:
		return false
	}
}

func sortedUniqueAuditIDs(ids []string) []string {
	clone := slices.Clone(ids)
	slices.Sort(clone)
	return slices.Compact(clone)
}

func sortedDeviceAuditTransitions(
	transitions []controlservice.FacilityDeviceAuditTransition,
) []controlservice.FacilityDeviceAuditTransition {
	clone := slices.Clone(transitions)
	slices.SortFunc(clone, func(left, right controlservice.FacilityDeviceAuditTransition) int {
		if order := strings.Compare(left.DeviceID, right.DeviceID); order != 0 {
			return order
		}
		if order := strings.Compare(left.PreviousStateID, right.PreviousStateID); order != 0 {
			return order
		}
		return strings.Compare(left.ResultingStateID, right.ResultingStateID)
	})
	return slices.Compact(clone)
}

func sortedConditionAuditTransitions(
	transitions []controlservice.FacilityConditionAuditTransition,
) []controlservice.FacilityConditionAuditTransition {
	clone := slices.Clone(transitions)
	slices.SortFunc(clone, func(left, right controlservice.FacilityConditionAuditTransition) int {
		if order := strings.Compare(left.ConditionID, right.ConditionID); order != 0 {
			return order
		}
		if left.PreviousActive != right.PreviousActive {
			if !left.PreviousActive {
				return -1
			}
			return 1
		}
		if left.ResultingActive == right.ResultingActive {
			return 0
		}
		if !left.ResultingActive {
			return -1
		}
		return 1
	})
	return slices.Compact(clone)
}

func operationOutcome(ok, canceled bool) string {
	if ok {
		return "succeeded"
	}
	if canceled {
		return "cancelled"
	}
	return "failed"
}

func publicAccessLogFields(snapshot PublicAccessSnapshot) logger.Fields {
	fields := logger.Fields{
		"state":    snapshot.Status.State,
		"revision": snapshot.Status.SettingsRevision,
	}
	if snapshot.Status.ErrorCategory != "" {
		fields["error_category"] = snapshot.Status.ErrorCategory
	}
	return fields
}

func (app *App) emitEvent(name string, payload any) {
	if app == nil || app.deps.Events == nil {
		return
	}
	if err := app.deps.Events.Emit(name, payload); err != nil && app.log != nil {
		app.log.WithFields(logger.Fields{
			"error_category": "delivery_failed",
			"event":          name,
		}).Error("desktop event delivery failed")
	}
}

// GetPublicAccess returns only reconciled presence and non-secret settings.
func (app *App) GetPublicAccess() PublicAccessSnapshot {
	app.publicAccessCommandMu.Lock()
	defer app.publicAccessCommandMu.Unlock()
	if app.deps.PublicAccess != nil {
		snapshot := app.deps.PublicAccess.Snapshot()
		app.acceptPublicAccessSnapshot(snapshot, false)
		return routePublicAccessSnapshot(snapshot)
	}
	app.loadPublicAccessLocked(app.contextSnapshot())
	return app.keptPublicAccess()
}

// CopyPublicAccessCredentials writes the saved player login and password to
// the native clipboard without returning the password through the desktop API.
func (app *App) CopyPublicAccessCredentials() (result CommandResult) {
	defer func() {
		app.recordOperation("public-access.credentials-share", operationOutcome(result.OK, false), nil)
	}()
	app.publicAccessCommandMu.Lock()
	defer app.publicAccessCommandMu.Unlock()

	ctx := app.contextSnapshot()
	var preferences tunnelservice.PublicAccessPreferences
	if app.deps.PublicAccess != nil {
		snapshot := app.deps.PublicAccess.Snapshot()
		app.acceptPublicAccessSnapshot(snapshot, false)
		preferences = snapshot.Preferences
	} else {
		app.loadPublicAccessLocked(ctx)
		app.mu.RLock()
		preferences = app.publicAccessPreferences
		app.mu.RUnlock()
	}
	normalized, err := preferences.Normalized()
	if err != nil {
		return routeCommandResult(CommandResult{Error: tunnelservice.ErrorValidation.SafeMessage()})
	}
	if app.deps.Clipboard == nil {
		return routeCommandResult(CommandResult{Error: errPublicAccessClipboardUnavailable.Error()})
	}
	err = tunnelservice.WithPlayerPassword(ctx, app.deps.PublicSecrets, func(password []byte) error {
		if !app.deps.Clipboard.SetText("Логин: " + normalized.Username + "\nПароль: " + string(password)) {
			return errPublicAccessClipboardUnavailable
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errPublicAccessClipboardUnavailable) {
			return routeCommandResult(CommandResult{Error: errPublicAccessClipboardUnavailable.Error()})
		}
		return routeCommandResult(CommandResult{Error: publicAccessSecretCategory(err).SafeMessage()})
	}
	return routeCommandResult(CommandResult{OK: true})
}

// SavePublicAccessSettings validates the complete proposed revision before
// applying scoped secure-store changes and then the atomic non-secret file write.
func (app *App) SavePublicAccessSettings(payload SavePublicAccessSettingsPayload) (result PublicAccessCommandResult) {
	defer func() {
		app.recordOperation("public-access.settings", operationOutcome(result.OK, false), publicAccessLogFields(result.Snapshot))
	}()
	app.publicAccessCommandMu.Lock()
	defer app.publicAccessCommandMu.Unlock()
	ctx := app.contextSnapshot()
	if app.deps.PublicAccess != nil {
		routed, err := routeSavePublicAccessSettingsRequest(payload)
		if err != nil {
			return app.publicAccessCoreFailure(app.deps.PublicAccess.Snapshot(), tunnelservice.ErrorValidation)
		}
		providerValue := []byte(routed.ReplacementProviderToken)
		passwordValue := []byte(routed.ReplacementPlayerPassword)
		routed.ReplacementProviderToken = ""
		routed.ReplacementPlayerPassword = ""
		defer clear(providerValue)
		defer clear(passwordValue)
		current := app.deps.PublicAccess.Snapshot()
		mutation := tunnelservice.PublicAccessMutation{
			ExpectedRevision:        routed.ExpectedRevision,
			PersistVisibleOverrides: true,
			Preferences: tunnelservice.PublicAccessPreferences{
				Version: tunnelservice.PublicAccessSettingsVersion, EnabledPreference: routed.EnabledPreference,
				ReservedDomain: routed.ReservedDomain, Username: routed.Username,
			},
			ProviderToken:  tunnelservice.SecretMutation{Replacement: providerValue, Delete: routed.DeleteProviderToken},
			PlayerPassword: tunnelservice.SecretMutation{Replacement: passwordValue, Delete: routed.DeletePlayerPassword},
		}
		if routed.ExpectedRevision != current.Preferences.Revision {
			return app.publicAccessCoreFailure(current, tunnelservice.ErrorConflict)
		}
		result := app.deps.PublicAccess.Reconfigure(ctx, mutation)
		app.acceptPublicAccessSnapshot(result.Snapshot, true)
		return routePublicAccessCommandResult(PublicAccessCommandResult{
			OK: result.OK, Error: result.Error, Snapshot: routePublicAccessSnapshot(result.Snapshot),
		})
	}
	app.loadPublicAccessLocked(ctx)

	routed, err := routeSavePublicAccessSettingsRequest(payload)
	if err != nil {
		return app.publicAccessFailureLocked(tunnelservice.ErrorValidation, err.Error())
	}
	app.mu.RLock()
	current := app.publicAccessPreferences
	app.mu.RUnlock()
	if routed.ExpectedRevision != current.Revision {
		return app.publicAccessFailureLocked(tunnelservice.ErrorConflict, tunnelservice.ErrorConflict.SafeMessage())
	}
	proposed := tunnelservice.PublicAccessPreferences{
		Version: tunnelservice.PublicAccessSettingsVersion, EnabledPreference: routed.EnabledPreference,
		ReservedDomain: routed.ReservedDomain, Username: routed.Username, Revision: current.Revision + 1,
		ProviderTokenPresentHint:  current.ProviderTokenPresentHint,
		PlayerPasswordPresentHint: current.PlayerPasswordPresentHint,
	}
	proposed, err = proposed.Normalized()
	if err != nil {
		return app.publicAccessFailureLocked(tunnelservice.ErrorValidation, tunnelservice.ErrorValidation.SafeMessage())
	}
	providerValue := []byte(routed.ReplacementProviderToken)
	passwordValue := []byte(routed.ReplacementPlayerPassword)
	defer clear(providerValue)
	defer clear(passwordValue)
	if len(providerValue) > 0 {
		if err := tunnelservice.ValidateProviderToken(providerValue); err != nil {
			return app.publicAccessFailureLocked(tunnelservice.ErrorValidation, tunnelservice.ErrorValidation.SafeMessage())
		}
	}
	if len(passwordValue) > 0 {
		if err := tunnelservice.ValidatePlayerPassword(passwordValue); err != nil {
			return app.publicAccessFailureLocked(tunnelservice.ErrorValidation, tunnelservice.ErrorValidation.SafeMessage())
		}
	}
	if err := app.applySecretMutationLocked(ctx, tunnelservice.ProviderAccountToken, providerValue, routed.DeleteProviderToken); err != nil {
		return app.publicAccessSecretFailureLocked(err)
	}
	if err := app.applySecretMutationLocked(ctx, tunnelservice.PlayerBasicAuthPassword, passwordValue, routed.DeletePlayerPassword); err != nil {
		app.reconcilePublicAccessPresenceLocked(ctx)
		return app.publicAccessSecretFailureLocked(err)
	}
	app.reconcilePublicAccessPresenceLocked(ctx)
	app.mu.RLock()
	proposed.ProviderTokenPresentHint = app.providerTokenPresence == tunnelservice.SecretPresent
	proposed.PlayerPasswordPresentHint = app.playerPasswordPresence == tunnelservice.SecretPresent
	app.mu.RUnlock()
	if app.deps.PublicSettings == nil {
		return app.publicAccessFailureLocked(tunnelservice.ErrorSettingsCorrupt, tunnelservice.ErrorSettingsCorrupt.SafeMessage())
	}
	if err := app.deps.PublicSettings.Save(proposed); err != nil {
		return app.publicAccessFailureLocked(tunnelservice.ErrorSettingsCorrupt, tunnelservice.ErrorSettingsCorrupt.SafeMessage())
	}
	app.mu.Lock()
	app.publicAccessPreferences = proposed
	app.publicAccessStatus = tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, Generation: app.publicAccessStatus.Generation + 1, SettingsRevision: proposed.Revision}
	app.mu.Unlock()
	return app.publicAccessSuccessLocked()
}

func (app *App) GeneratePlayerPassword(payload PublicAccessCommandPayload) (result GeneratedPlayerPasswordResult) {
	defer func() {
		app.recordOperation("public-access.password", operationOutcome(result.OK, false), logger.Fields{"revision": result.SettingsRevision})
	}()
	app.publicAccessCommandMu.Lock()
	defer app.publicAccessCommandMu.Unlock()
	ctx := app.contextSnapshot()
	if app.deps.PublicAccess != nil {
		current := app.deps.PublicAccess.Snapshot()
		routed := routePublicAccessCommandRequest(payload)
		if routed.ExpectedRevision != current.Preferences.Revision {
			return routeGeneratedPlayerPasswordResult(GeneratedPlayerPasswordResult{Error: tunnelservice.ErrorConflict.SafeMessage(), SettingsRevision: current.Preferences.Revision})
		}
		source := app.deps.PasswordEntropy
		if source == nil {
			source = rand.Reader
		}
		generated, err := tunnelservice.GeneratePlayerPassword(source)
		if err != nil {
			return routeGeneratedPlayerPasswordResult(GeneratedPlayerPasswordResult{Error: tunnelservice.ErrorProviderFailure.SafeMessage(), SettingsRevision: current.Preferences.Revision})
		}
		defer clear(generated)
		oneTimeValue := string(generated)
		result := app.deps.PublicAccess.Reconfigure(ctx, tunnelservice.PublicAccessMutation{
			ExpectedRevision: routed.ExpectedRevision,
			Preferences:      current.Preferences,
			PlayerPassword:   tunnelservice.SecretMutation{Replacement: generated},
		})
		app.acceptPublicAccessSnapshot(result.Snapshot, true)
		if !result.OK {
			return routeGeneratedPlayerPasswordResult(GeneratedPlayerPasswordResult{Error: result.Error, SettingsRevision: result.Snapshot.Preferences.Revision})
		}
		return routeGeneratedPlayerPasswordResult(GeneratedPlayerPasswordResult{OK: true, GeneratedPassword: oneTimeValue, SettingsRevision: result.Snapshot.Preferences.Revision})
	}
	app.loadPublicAccessLocked(ctx)
	routed := routePublicAccessCommandRequest(payload)
	app.mu.RLock()
	current := app.publicAccessPreferences
	app.mu.RUnlock()
	if routed.ExpectedRevision != current.Revision {
		return routeGeneratedPlayerPasswordResult(GeneratedPlayerPasswordResult{Error: tunnelservice.ErrorConflict.SafeMessage(), SettingsRevision: current.Revision})
	}
	source := app.deps.PasswordEntropy
	if source == nil {
		source = rand.Reader
	}
	generated, err := tunnelservice.GeneratePlayerPassword(source)
	if err != nil {
		return routeGeneratedPlayerPasswordResult(GeneratedPlayerPasswordResult{Error: tunnelservice.ErrorProviderFailure.SafeMessage(), SettingsRevision: current.Revision})
	}
	defer clear(generated)
	if err := tunnelservice.ReplaceSecret(ctx, app.deps.PublicSecrets, tunnelservice.PlayerBasicAuthPassword, generated); err != nil {
		app.publicAccessSecretFailureLocked(err)
		return routeGeneratedPlayerPasswordResult(GeneratedPlayerPasswordResult{Error: publicAccessSecretCategory(err).SafeMessage(), SettingsRevision: current.Revision})
	}
	current.Revision++
	current.PlayerPasswordPresentHint = true
	if app.deps.PublicSettings == nil || savePublicAccessMutationSettings(app.deps.PublicSettings, current, false) != nil {
		app.reconcilePublicAccessPresenceLocked(ctx)
		app.publicAccessFailureLocked(tunnelservice.ErrorSettingsCorrupt, tunnelservice.ErrorSettingsCorrupt.SafeMessage())
		return routeGeneratedPlayerPasswordResult(GeneratedPlayerPasswordResult{Error: tunnelservice.ErrorSettingsCorrupt.SafeMessage(), SettingsRevision: current.Revision - 1})
	}
	app.mu.Lock()
	app.publicAccessPreferences = current
	app.playerPasswordPresence = tunnelservice.SecretPresent
	app.publicAccessStatus = tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, Generation: app.publicAccessStatus.Generation + 1, SettingsRevision: current.Revision}
	app.mu.Unlock()
	app.emitPublicAccessStatusLocked()
	return routeGeneratedPlayerPasswordResult(GeneratedPlayerPasswordResult{OK: true, GeneratedPassword: string(generated), SettingsRevision: current.Revision})
}

type mutationAwarePublicAccessSettingsStore interface {
	SaveForMutation(tunnelservice.PublicAccessPreferences, bool) error
}

func savePublicAccessMutationSettings(settings PublicAccessSettingsStore, preferences tunnelservice.PublicAccessPreferences, persistVisibleOverrides bool) error {
	if aware, ok := settings.(mutationAwarePublicAccessSettingsStore); ok {
		return aware.SaveForMutation(preferences, persistVisibleOverrides)
	}
	return settings.Save(preferences)
}

func (app *App) StartPublicAccess(payload PublicAccessCommandPayload) (result PublicAccessCommandResult) {
	var diagnosticCode tunnelservice.PublicAccessDiagnosticCode
	defer func() {
		fields := publicAccessLogFields(result.Snapshot)
		if diagnosticCode.Valid() {
			fields["diagnostic_code"] = diagnosticCode.String()
		}
		app.recordOperation("public-access.start", operationOutcome(result.OK, false), fields)
	}()
	app.publicAccessCommandMu.Lock()
	defer app.publicAccessCommandMu.Unlock()
	if app.deps.PublicAccess != nil {
		result := app.deps.PublicAccess.Start(app.contextSnapshot(), routePublicAccessCommandRequest(payload).ExpectedRevision)
		diagnosticCode = result.DiagnosticCode
		app.acceptPublicAccessSnapshot(result.Snapshot, true)
		return routePublicAccessCommandResult(PublicAccessCommandResult{
			OK: result.OK, Error: result.Error, Snapshot: routePublicAccessSnapshot(result.Snapshot),
		})
	}
	app.loadPublicAccessLocked(app.contextSnapshot())
	if routePublicAccessCommandRequest(payload).ExpectedRevision != app.publicAccessPreferences.Revision {
		return app.publicAccessFailureLocked(tunnelservice.ErrorConflict, tunnelservice.ErrorConflict.SafeMessage())
	}
	return app.publicAccessFailureLocked(tunnelservice.ErrorProviderFailure, "Public access is not available yet; local access remains available.")
}

func (app *App) StopPublicAccess(payload PublicAccessCommandPayload) (result PublicAccessCommandResult) {
	defer func() {
		app.recordOperation("public-access.stop", operationOutcome(result.OK, false), publicAccessLogFields(result.Snapshot))
	}()
	app.publicAccessCommandMu.Lock()
	defer app.publicAccessCommandMu.Unlock()
	if app.deps.PublicAccess != nil {
		result := app.deps.PublicAccess.Stop(app.contextSnapshot(), routePublicAccessCommandRequest(payload).ExpectedRevision)
		app.acceptPublicAccessSnapshot(result.Snapshot, true)
		return routePublicAccessCommandResult(PublicAccessCommandResult{
			OK: result.OK, Error: result.Error, Snapshot: routePublicAccessSnapshot(result.Snapshot),
		})
	}
	app.loadPublicAccessLocked(app.contextSnapshot())
	if routePublicAccessCommandRequest(payload).ExpectedRevision != app.publicAccessPreferences.Revision {
		return app.publicAccessFailureLocked(tunnelservice.ErrorConflict, tunnelservice.ErrorConflict.SafeMessage())
	}
	app.mu.Lock()
	app.publicAccessStatus = tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, Generation: app.publicAccessStatus.Generation + 1, SettingsRevision: app.publicAccessPreferences.Revision}
	app.mu.Unlock()
	return app.publicAccessSuccessLocked()
}

func (app *App) loadPublicAccessLocked(ctx context.Context) {
	app.mu.RLock()
	loaded := app.publicAccessLoaded
	app.mu.RUnlock()
	if loaded {
		return
	}
	preferences := tunnelservice.DefaultPublicAccessPreferences()
	category := tunnelservice.ErrorCategory(0)
	message := ""
	if app.deps.PublicSettings != nil {
		loadedPreferences, err := app.deps.PublicSettings.Load()
		if err == nil {
			preferences = loadedPreferences
		} else if errors.Is(err, tunnelservice.ErrSettingsRecovered) {
			category, message = tunnelservice.ErrorSettingsCorrupt, tunnelservice.ErrorSettingsCorrupt.SafeMessage()
		} else {
			category, message = tunnelservice.ErrorSettingsCorrupt, tunnelservice.ErrorSettingsCorrupt.SafeMessage()
		}
	}
	app.mu.Lock()
	app.publicAccessLoaded = true
	app.publicAccessPreferences = preferences
	app.publicAccessStatus = tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, SettingsRevision: preferences.Revision}
	if category != 0 {
		app.publicAccessStatus.State = tunnelservice.LifecycleFailed
		app.publicAccessStatus.ErrorCategory = category
		app.publicAccessStatus.ErrorMessage = message
	}
	app.mu.Unlock()
	app.reconcilePublicAccessPresenceLocked(ctx)
}

func (app *App) reconcilePublicAccessPresenceLocked(ctx context.Context) {
	provider, providerErr := tunnelservice.SecretUnknown, error(nil)
	password, passwordErr := tunnelservice.SecretUnknown, error(nil)
	if app.deps.PublicSecrets != nil {
		provider, providerErr = app.deps.PublicSecrets.Presence(ctx, tunnelservice.ProviderAccountToken)
		password, passwordErr = app.deps.PublicSecrets.Presence(ctx, tunnelservice.PlayerBasicAuthPassword)
	}
	app.mu.Lock()
	app.providerTokenPresence = provider
	app.playerPasswordPresence = password
	if providerErr != nil || passwordErr != nil {
		failure := providerErr
		if failure == nil {
			failure = passwordErr
		}
		category := publicAccessSecretCategory(failure)
		app.publicAccessStatus = tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleFailed, Generation: app.publicAccessStatus.Generation, SettingsRevision: app.publicAccessPreferences.Revision, ErrorCategory: category, ErrorMessage: category.SafeMessage()}
	}
	app.mu.Unlock()
}

func (app *App) applySecretMutationLocked(ctx context.Context, ref tunnelservice.SecretRef, replacement []byte, deleteValue bool) error {
	if len(replacement) > 0 {
		return tunnelservice.ReplaceSecret(ctx, app.deps.PublicSecrets, ref, replacement)
	}
	if deleteValue {
		return tunnelservice.DeleteSecret(ctx, app.deps.PublicSecrets, ref)
	}
	return nil
}

// keptPublicAccess returns the public-access state App keeps under app.mu. It
// never waits on publicAccessCommandMu, which a command holds while it reads
// the secure store or connects the tunnel, so the agent's reads answer
// meanwhile (plan.md Performance Goals). The core publishes every change to
// acceptPublicAccessSnapshot, so the kept state follows it. Like
// GetPublicAccess, it carries presence and status, never a secret (FR-013).
func (app *App) keptPublicAccess() PublicAccessSnapshot {
	app.mu.RLock()
	snapshot := tunnelservice.PublicAccessSnapshot{Preferences: app.publicAccessPreferences, ProviderTokenPresence: app.providerTokenPresence, PlayerPasswordPresence: app.playerPasswordPresence, Status: app.publicAccessStatus}
	app.mu.RUnlock()
	return routePublicAccessSnapshot(snapshot)
}

func (app *App) publicAccessSuccessLocked() PublicAccessCommandResult {
	snapshot := app.keptPublicAccess()
	app.emitPublicAccessStatusLocked()
	return routePublicAccessCommandResult(PublicAccessCommandResult{OK: true, Snapshot: snapshot})
}

func (app *App) publicAccessFailureLocked(category tunnelservice.ErrorCategory, message string) PublicAccessCommandResult {
	app.mu.Lock()
	app.publicAccessStatus = tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleFailed, Generation: app.publicAccessStatus.Generation, SettingsRevision: app.publicAccessPreferences.Revision, ErrorCategory: category, ErrorMessage: message}
	app.mu.Unlock()
	snapshot := app.keptPublicAccess()
	app.emitPublicAccessStatusLocked()
	return routePublicAccessCommandResult(PublicAccessCommandResult{Error: message, Snapshot: snapshot})
}

func (app *App) publicAccessSecretFailureLocked(err error) PublicAccessCommandResult {
	category := publicAccessSecretCategory(err)
	return app.publicAccessFailureLocked(category, category.SafeMessage())
}

func publicAccessSecretCategory(err error) tunnelservice.ErrorCategory {
	switch {
	case errors.Is(err, tunnelservice.ErrSecretStoreLocked):
		return tunnelservice.ErrorSecretStoreLocked
	case errors.Is(err, tunnelservice.ErrSecretStoreDenied), errors.Is(err, tunnelservice.ErrSecretStoreUserCancelled):
		return tunnelservice.ErrorSecretStoreDenied
	default:
		return tunnelservice.ErrorSecretStoreUnavailable
	}
}

func (app *App) emitPublicAccessStatusLocked() {
	if app.deps.Events != nil {
		app.emitEvent(publicAccessStatusEvent, app.keptPublicAccess())
	}
}

func (app *App) acceptPublicAccessSnapshot(snapshot tunnelservice.PublicAccessSnapshot, emit bool) {
	app.mu.Lock()
	if app.publicAccessLoaded && publicAccessSnapshotOlder(snapshot, app.publicAccessPreferences, app.publicAccessStatus) {
		app.mu.Unlock()
		return
	}
	app.publicAccessLoaded = true
	app.publicAccessPreferences = snapshot.Preferences
	app.providerTokenPresence = snapshot.ProviderTokenPresence
	app.playerPasswordPresence = snapshot.PlayerPasswordPresence
	app.publicAccessStatus = snapshot.Status
	serverInfoChanged := false
	if app.serverInfo != nil {
		if snapshot.Status.State == tunnelservice.LifecycleReady && snapshot.Status.PublicURL != "" {
			localURL := app.serverInfo.LocalURL
			if localURL == "" || !app.serverInfo.Tunnel {
				localURL = app.serverInfo.URL
			}
			if app.serverInfo.URL != snapshot.Status.PublicURL || !app.serverInfo.Tunnel {
				app.serverInfo.URL = snapshot.Status.PublicURL
				app.serverInfo.LocalURL = localURL
				app.serverInfo.Tunnel = true
				app.serverInfo.TunnelError = ""
				serverInfoChanged = true
			}
		} else if app.serverInfo.Tunnel {
			app.serverInfo.URL = app.serverInfo.LocalURL
			app.serverInfo.Tunnel = false
			app.serverInfo.TunnelError = snapshot.Status.ErrorMessage
			serverInfoChanged = true
		}
	}
	serverInfo := cloneServerInfoPointer(app.serverInfo)
	app.mu.Unlock()
	if emit && app.deps.Events != nil {
		if serverInfoChanged && serverInfo != nil {
			app.emitEvent(serverInfoEvent, routeServerInfoEvent(*serverInfo))
		}
		app.emitEvent(publicAccessStatusEvent, routePublicAccessSnapshot(snapshot))
	}
}

func (app *App) publicAccessCoreFailure(snapshot tunnelservice.PublicAccessSnapshot, category tunnelservice.ErrorCategory) PublicAccessCommandResult {
	app.acceptPublicAccessSnapshot(snapshot, false)
	return routePublicAccessCommandResult(PublicAccessCommandResult{
		Error: category.SafeMessage(), Snapshot: routePublicAccessSnapshot(snapshot),
	})
}

func publicAccessSnapshotOlder(candidate tunnelservice.PublicAccessSnapshot, preferences tunnelservice.PublicAccessPreferences, status tunnelservice.PublicAccessStatus) bool {
	return candidate.Status.Generation < status.Generation ||
		candidate.Status.Generation == status.Generation && candidate.Preferences.Revision < preferences.Revision
}

// GetAgentAccess returns the redacted agent access status.
func (app *App) GetAgentAccess() AgentAccessSnapshot {
	if app.deps.AgentAccess == nil {
		return routeAgentAccessSnapshot(agentAccessStatus{State: agentAccessOff})
	}
	return routeAgentAccessSnapshot(app.deps.AgentAccess.Snapshot())
}

// EnableAgentAccess turns agent access on. Only its result carries the
// one-time connection command, on first enable.
func (app *App) EnableAgentAccess(payload AgentAccessCommandPayload) AgentAccessCommandResult {
	return app.agentAccessCommand(payload, agentAccessCore.Enable)
}

// DisableAgentAccess turns agent access off. The key stays stored.
func (app *App) DisableAgentAccess(payload AgentAccessCommandPayload) AgentAccessCommandResult {
	return app.agentAccessCommand(payload, agentAccessCore.Disable)
}

// ReplaceAgentAccessKey replaces the access key; the frontend confirms
// first. Its result carries the new connection command once.
func (app *App) ReplaceAgentAccessKey(payload AgentAccessCommandPayload) AgentAccessCommandResult {
	return app.agentAccessCommand(payload, agentAccessCore.ReplaceKey)
}

func (app *App) agentAccessCommand(
	payload AgentAccessCommandPayload,
	run func(agentAccessCore, context.Context, uint64) agentAccessResult,
) AgentAccessCommandResult {
	if app.deps.AgentAccess == nil {
		return routeAgentAccessCommandResult(agentAccessResult{
			ErrorCategory: agentAccessInternal, Status: agentAccessStatus{State: agentAccessOff},
		})
	}
	expectedRevision := routeAgentAccessCommandRequest(payload)
	return routeAgentAccessCommandResult(run(app.deps.AgentAccess, app.contextSnapshot(), expectedRevision))
}

// publishAgentAccessStatus emits agent-access-status. The status never holds
// the key or the connection command.
func (app *App) publishAgentAccessStatus(status agentAccessStatus) {
	app.emitEvent(agentAccessStatusEvent, routeAgentAccessSnapshot(status))
}

// DecideAgentConfirmation answers an Overseer-card confirmation with the GM's
// «Подтвердить» or «Отклонить» (FR-035). A confirmed action applies on this
// goroutine through the App methods the Overseer uses, so it runs while no
// App lock is held. An unknown decision, or a confirmation that is unknown or
// already ended, decides nothing.
func (app *App) DecideAgentConfirmation(payload AgentConfirmationDecisionPayload) AgentConfirmationDecisionResult {
	id, decision, valid := routeDecideAgentConfirmationRequest(payload)
	if !valid || app.deps.AgentConfirmations == nil {
		return routeDecideAgentConfirmationResult(agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, false)
	}
	outcome, ok := app.deps.AgentConfirmations.DecideConfirmation(app.contextSnapshot(), id, decision)
	return routeDecideAgentConfirmationResult(outcome, ok)
}

// publishAgentConfirmations emits agent-confirmations with the waiting
// Overseer cards.
func (app *App) publishAgentConfirmations(event AgentConfirmationsEvent) {
	app.emitEvent(agentConfirmationsEvent, event)
}

// Start acquires the player listener, publishes local status, allows the
// desktop to become ready, then starts optional public access and begins
// restoring agent access in the background. Fatal partial startup is unwound
// in reverse acquisition order.
func (app *App) Start(ctx context.Context) error {
	app.lifecycleMu.Lock()
	defer app.lifecycleMu.Unlock()
	if ctx == nil {
		return errApplicationContextRequired
	}
	app.mu.RLock()
	alreadyStarted := app.playerStarted
	app.mu.RUnlock()
	if alreadyStarted {
		return nil
	}
	if app.log != nil {
		app.log.WithField("phase", "starting").Info("application startup started")
	}
	if app.deps.Player == nil {
		return app.failLocked(errors.New("player server is not configured"))
	}
	runtimeContext, cancel := context.WithCancelCause(ctx)
	if setter, ok := app.deps.Events.(interface{ SetContext(context.Context) }); ok {
		setter.SetContext(runtimeContext)
	}
	app.mu.Lock()
	app.ctx = runtimeContext
	app.cancel = cancel
	app.stopped = false
	app.mu.Unlock()
	if app.deps.PublicAccess == nil {
		app.publicAccessCommandMu.Lock()
		app.loadPublicAccessLocked(runtimeContext)
		app.publicAccessCommandMu.Unlock()
	}

	acquisitionContext := runtimeContext
	if app.deps.StartupTimeout > 0 {
		deadlineContext, stopDeadline := context.WithTimeoutCause(runtimeContext, app.deps.StartupTimeout, errApplicationStartupTimeout)
		bounded, cancel := context.WithCancelCause(deadlineContext)
		defer func() {
			cancel(errApplicationStartupComplete)
			stopDeadline()
		}()
		acquisitionContext = bounded
	}
	app.coordinationCommandMu.Lock()
	restoreErr := app.restoreActiveSessionFacility()
	app.coordinationCommandMu.Unlock()
	if restoreErr != nil {
		return app.failLocked(errors.New("restore active session facility"))
	}

	app.setPhase("starting-player-server")
	info, err := app.deps.Player.Start(acquisitionContext)
	if err != nil {
		return app.failLocked(fmt.Errorf("start player server: %w", err))
	}
	app.mu.Lock()
	app.playerStarted = true
	app.serverInfo = cloneServerInfo(info)
	app.mu.Unlock()
	if app.log != nil {
		app.log.WithField("port", info.Port).Info("player server ready")
	}
	if app.deps.PublicAccess != nil {
		app.acceptPublicAccessSnapshot(app.deps.PublicAccess.Initialize(runtimeContext), false)
	}

	if app.deps.Events != nil {
		if err := app.deps.Events.Emit(serverInfoEvent, routeServerInfoEvent(info)); err != nil {
			return app.failLocked(fmt.Errorf("publish player server status to desktop bridge: %w", err))
		}
	}

	app.setPhase("desktop-loading")
	if app.deps.Desktop != nil {
		if err := app.deps.Desktop.Ready(runtimeContext); err != nil {
			return app.failLocked(fmt.Errorf("make desktop ready: %w", err))
		}
		app.mu.Lock()
		app.desktopReady = true
		app.mu.Unlock()
		if app.log != nil {
			app.log.Info("desktop runtime ready")
		}
	}
	app.setPhase("ready-local")
	if app.log != nil {
		app.log.WithField("phase", "ready-local").Info("application ready")
	}
	if app.deps.PublicAccess != nil || app.deps.PublicSettings != nil || app.deps.PublicSecrets != nil {
		app.publicAccessCommandMu.Lock()
		app.emitPublicAccessStatusLocked()
		app.publicAccessCommandMu.Unlock()
	}
	if app.deps.AgentAccess != nil {
		// Restoring agent access never fails startup: a failure leaves it
		// off with a safe category (FR-009, FR-060). It reads the secure
		// store, which can wait on an operating-system prompt, so it runs on
		// its own goroutine without lifecycleMu: neither the Overseer nor
		// quitting waits for it. Shutdown ends runtimeContext and stops
		// agent access, which then refuses to start a listener for a
		// restore that ends later.
		go app.deps.AgentAccess.Restore(runtimeContext)
	}

	return nil
}

// Shutdown releases public access, the player listener, persistence worker, then desktop.
// It is safe in every lifecycle phase and on repeated calls.
func (app *App) Shutdown(ctx context.Context) error {
	app.lifecycleMu.Lock()
	defer app.lifecycleMu.Unlock()
	if ctx == nil {
		return errApplicationContextRequired
	}
	app.mu.RLock()
	alreadyStopped := app.stopped
	app.mu.RUnlock()
	if alreadyStopped {
		return nil
	}
	app.cancelRuntime(errApplicationShutdown)
	if app.log != nil {
		app.log.WithField("phase", "stopping").Info("application shutdown started")
	}
	cleanupContext, cancel := app.shutdownContext(ctx)
	defer cancel(errApplicationCleanupComplete)
	err := app.shutdownLocked(cleanupContext, false)
	if err == nil && app.log != nil {
		app.log.WithField("phase", "stopped").Info("application shutdown completed")
	}
	return err
}

// GetRuntimeStatus returns a detached status snapshot.
func (app *App) GetRuntimeStatus() RuntimeStatus {
	// The coordinator is the canonical owner of transient request state. Read it
	// before the app lock so a frontend reload can recover a request even when
	// its original bridge event was published before the new listener existed.
	var canonicalCoordination *domain.MasterCoordinationState
	if app.deps.Coordination != nil {
		canonicalCoordination = domain.CloneMasterCoordinationState(app.deps.Coordination.Snapshot())
	}

	app.mu.Lock()
	defer app.mu.Unlock()
	if canonicalCoordination != nil &&
		(app.coordinationState == nil || canonicalCoordination.Revision >= app.coordinationState.Revision) {
		app.coordinationState = canonicalCoordination
	}
	status := RuntimeStatus{
		ServerInfo:        cloneServerInfoPointer(app.serverInfo),
		ClientCount:       app.clientCount,
		HackState:         clonePublicHackState(app.hackState),
		StartupError:      app.startupError,
		SaveState:         app.saveState,
		RequestedRevision: app.requestedRevision,
		SavedRevision:     app.savedRevision,
		CoordinationState: domain.CloneMasterCoordinationState(app.coordinationState),
	}
	return routeRuntimeStatus(status)
}

// GetApplicationUpdateStatus returns immediately and lets the manager arm its
// launch-scoped check only after the frontend has installed its event listener.
func (app *App) GetApplicationUpdateStatus() ApplicationUpdateSnapshot {
	if app.deps.Updates == nil {
		return ApplicationUpdateSnapshot{State: string(updateservice.UpdateStateDisabled)}
	}
	app.mu.RLock()
	ready := app.desktopReady && app.phase == "ready-local"
	app.mu.RUnlock()
	if !ready {
		return nativeApplicationUpdateSnapshot(app.deps.Updates.Snapshot())
	}
	return nativeApplicationUpdateSnapshot(app.deps.Updates.Status(app.contextSnapshot()))
}

// publishApplicationUpdateSnapshot is the only update-state event boundary.
// The manager retains the authoritative state; the core only converts its
// detached, safe projection after local startup has completed.
func (app *App) publishApplicationUpdateSnapshot(snapshot updateservice.UpdateSnapshot) {
	app.emitEvent(applicationUpdateStatusEvent, nativeApplicationUpdateSnapshot(snapshot))
}

// ResolveApplicationUpdateOffer validates the authored decision vocabulary
// before forwarding it to the application-owned manager.
func (app *App) ResolveApplicationUpdateOffer(payload ApplicationUpdateOfferDecisionPayload) ApplicationUpdateCommandResult {
	routed, err := routeApplicationUpdateOfferDecisionRequest(payload)
	if err != nil {
		return app.applicationUpdateFailure(err.Error())
	}
	if app.deps.Updates == nil {
		return app.applicationUpdateFailure("Application update service is unavailable.")
	}
	return nativeApplicationUpdateCommandResult(app.deps.Updates.ResolveOffer(
		app.contextSnapshot(), routed.AttemptID, updateservice.OfferDecision(routed.Decision),
	))
}

// ResolveApplicationUpdateRestart forwards only validated restart decisions.
func (app *App) ResolveApplicationUpdateRestart(payload ApplicationUpdateRestartDecisionPayload) ApplicationUpdateCommandResult {
	routed, err := routeApplicationUpdateRestartDecisionRequest(payload)
	if err != nil {
		return app.applicationUpdateFailure(err.Error())
	}
	if app.deps.Updates == nil {
		return app.applicationUpdateFailure("Application update service is unavailable.")
	}
	return nativeApplicationUpdateCommandResult(app.deps.Updates.ResolveRestart(
		app.contextSnapshot(), routed.AttemptID, updateservice.RestartDecision(routed.Decision),
	))
}

func (app *App) applicationUpdateFailure(message string) ApplicationUpdateCommandResult {
	snapshot := ApplicationUpdateSnapshot{State: string(updateservice.UpdateStateDisabled)}
	if app.deps.Updates != nil {
		snapshot = nativeApplicationUpdateSnapshot(app.deps.Updates.Snapshot())
	}
	return ApplicationUpdateCommandResult{Error: message, Snapshot: snapshot}
}

func nativeApplicationUpdateSnapshot(snapshot updateservice.UpdateSnapshot) ApplicationUpdateSnapshot {
	return applicationUpdateSnapshotFromPrivate(applicationUpdateSnapshotToPrivate(snapshot))
}

func nativeApplicationUpdateCommandResult(result updateservice.CommandResult) ApplicationUpdateCommandResult {
	return ApplicationUpdateCommandResult{
		OK:       result.OK,
		Error:    result.Error,
		Snapshot: nativeApplicationUpdateSnapshot(result.Snapshot),
	}
}

// sessionOpenOperation is the operation record of every command that opens a
// session, from the Overseer's dialog or for an explicit path.
const sessionOpenOperation = "session.open"

// NewSession opens the native destination dialog and creates a validated
// starter session.
func (app *App) NewSession() sessionservice.SessionResult {
	return app.runSessionCommand("session.create", sessionCommands.Create)
}

// OpenSession opens and validates an existing version-1 session.
func (app *App) OpenSession() sessionservice.SessionResult {
	return app.runSessionCommand(sessionOpenOperation, sessionCommands.Open)
}

// CopyDemo creates an explicit writable copy of the bundled demo.
func (app *App) CopyDemo() sessionservice.SessionResult {
	return app.runSessionCommand("session.copy-demo", sessionCommands.CopyDemo)
}

// The refusals of a session or player-configuration change while a broadcast
// runs, of a path command whose expected authoring revision is not the
// current one, and of a session command whose session opened but whose
// facility the coordinator did not take.
const (
	sessionChangeDuringBroadcast      = "session cannot change during a broadcast"
	playerConfigChangeDuringBroadcast = "player config cannot change during a broadcast"
	pathCommandStale                  = "the session changed after the command was decided"
	sessionFacilityNotInstalled       = "the session's facility could not be installed; the open session did not change"
	// requestEnded refuses a command for a caller whose request ended while
	// the command waited for coordinationCommandMu: the agent's calls once
	// access stops or the client cancels them (FR-007).
	requestEnded = "the request ended before the command ran"
)

// CreateSessionAt is NewSession for path instead of a dialog choice: the same
// flow creates, opens, and installs the starter session, and resets the
// facility and the player configuration. An empty name names the session
// after its file. It is refused while a broadcast runs, when the Overseer
// offers no session commands, and when expectedAuthoringRevision is not the
// current authoring revision (see runSessionPathCommand).
func (app *App) CreateSessionAt(path, name string, expectedAuthoringRevision uint64) sessionservice.SessionResult {
	return app.createSessionAt(app.contextSnapshot(), path, name, expectedAuthoringRevision)
}

// createSessionAt is CreateSessionAt for a caller whose request is ctx: it
// creates nothing once ctx has ended (see runSessionPathCommand).
func (app *App) createSessionAt(ctx context.Context, path, name string, expectedAuthoringRevision uint64) sessionservice.SessionResult {
	return app.runSessionPathCommand(ctx, "session.create", expectedAuthoringRevision, func(commands sessionCommands, ctx context.Context) sessionservice.SessionResult {
		paths, ok := commands.(sessionPathCommands)
		if !ok {
			return sessionservice.SessionResult{Error: sessionServiceUnavailable}
		}
		if app.broadcastActive() {
			return sessionservice.SessionResult{Error: sessionChangeDuringBroadcast}
		}
		return paths.CreateAt(ctx, path, name)
	}, nil)
}

// OpenSessionAt is OpenSession for path instead of a dialog choice. An
// invalid file leaves the open session open. It is refused while a broadcast
// runs, when the Overseer offers no session commands, and when
// expectedAuthoringRevision is not the current authoring revision (see
// runSessionPathCommand).
func (app *App) OpenSessionAt(path string, expectedAuthoringRevision uint64) sessionservice.SessionResult {
	return app.runSessionPathCommand(app.contextSnapshot(), sessionOpenOperation, expectedAuthoringRevision, openSessionAtPath(app, path), nil)
}

// openSessionAtLinkingRoster is OpenSessionAt for a caller whose request is
// ctx: it opens nothing once ctx has ended (see runSessionPathCommand). In
// the same command it loads the player configuration the opened session
// links, as the Overseer does right after it opens a session, so no other
// command runs while the session is open without its roster. A roster that
// does not load leaves the configuration missing, which the session check
// reports.
func (app *App) openSessionAtLinkingRoster(ctx context.Context, path string, expectedAuthoringRevision uint64) sessionservice.SessionResult {
	return app.runSessionPathCommand(ctx, sessionOpenOperation, expectedAuthoringRevision, openSessionAtPath(app, path),
		func(opened sessionservice.SessionResult) {
			if opened.Session == nil || strings.TrimSpace(opened.Session.PlayerConfig) == "" {
				return
			}
			loaded := app.loadReferencedPlayerConfigLocked()
			app.recordOperation("player-config.load-referenced", operationOutcome(loaded.OK, loaded.Canceled), nil)
		})
}

// openSessionAtPath is the session command that opens the session at path.
func openSessionAtPath(app *App, path string) func(sessionCommands, context.Context) sessionservice.SessionResult {
	return func(commands sessionCommands, ctx context.Context) sessionservice.SessionResult {
		paths, ok := commands.(sessionPathCommands)
		if !ok {
			return sessionservice.SessionResult{Error: sessionServiceUnavailable}
		}
		if app.broadcastActive() {
			return sessionservice.SessionResult{Error: sessionChangeDuringBroadcast}
		}
		return paths.OpenAt(ctx, path)
	}
}

// ReadSessionAt decodes and verifies the session file at path with the
// decoding and verification OpenSessionAt uses, and opens nothing: the
// result is OK with the session the file would open, or OpenSessionAt's
// refusal of it. It takes no App lock, so it answers while an Overseer file
// dialog is open. The agent's open_session calls it before it asks to
// replace the open session (FR-026).
func (app *App) ReadSessionAt(path string) sessionservice.SessionResult {
	reader, ok := app.deps.Sessions.(sessionDocumentReader)
	if !ok {
		return sessionservice.SessionResult{Error: sessionServiceUnavailable}
	}
	return routeSessionOperationResult(reader.ReadAt(app.contextSnapshot(), path))
}

func (app *App) runSessionCommand(
	operation string,
	command func(sessionCommands, context.Context) sessionservice.SessionResult,
) (result sessionservice.SessionResult) {
	defer func() {
		app.recordOperation(operation, operationOutcome(result.OK, result.Canceled), nil)
	}()
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	return app.runSessionCommandLocked(command)
}

// runSessionPathCommand runs a session command for an explicit path, which
// no Overseer dialog waits for, and announces the opened session to the
// Overseer window (FR-026). It announces under the command's lock, so the
// announcement precedes every later event of the new session. A non-nil
// opened then completes the opening under the same lock.
//
// expectedAuthoringRevision is the authoring revision the caller decided
// the command on, 0 with no session open. The command is refused unless it
// is current when the lock is taken: the Overseer's dialog commands hold the
// lock while their dialog is open, so a session the GM opens meanwhile is
// never replaced by a command decided without it (FR-036). It is refused
// with requestEnded, too, when ctx, the caller's request, ended while the
// command waited for the lock (FR-007).
func (app *App) runSessionPathCommand(
	ctx context.Context,
	operation string,
	expectedAuthoringRevision uint64,
	command func(sessionCommands, context.Context) sessionservice.SessionResult,
	opened func(sessionservice.SessionResult),
) (result sessionservice.SessionResult) {
	defer func() {
		app.recordOperation(operation, operationOutcome(result.OK, result.Canceled), nil)
	}()
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	switch {
	case ctx.Err() != nil:
		return sessionservice.SessionResult{Error: requestEnded}
	case app.currentAuthoringRevision() != expectedAuthoringRevision:
		return sessionservice.SessionResult{Error: pathCommandStale}
	}
	result = app.runSessionCommandLocked(command)
	if result.OK {
		app.announceSessionDocument(SessionDocumentChange{Opened: true})
		if opened != nil {
			opened(result)
		}
	}
	return result
}

// runSessionCommandLocked runs command and, when it opened a session,
// installs the session's facility and clears the player configuration. When
// the coordinator does not take the facility, the opening is undone, so the
// session service, the coordinator's facility and player configuration, and
// the caller all keep the session that was open, and the command is refused
// with sessionFacilityNotInstalled. The caller holds coordinationCommandMu.
func (app *App) runSessionCommandLocked(
	command func(sessionCommands, context.Context) sessionservice.SessionResult,
) sessionservice.SessionResult {
	commands, ok := app.deps.Sessions.(sessionCommands)
	if !ok {
		return sessionservice.SessionResult{Error: sessionServiceUnavailable}
	}
	endDocumentCommand := app.startDocumentCommand()
	defer endDocumentCommand()
	commandResult := command(commands, app.contextSnapshot())
	app.captureSessionStatus(commands)
	if commandResult.OK {
		if err := app.replaceSessionFacility(commandResult.Session); err != nil {
			commandResult = app.undoSessionOpening(commands)
		} else {
			app.resetSessionStateOrdering()
		}
	}
	app.resetPlayerConfigForSession(commandResult)
	return routeSessionOperationResult(commandResult)
}

// undoSessionOpening reinstates the session that the opening of the active
// session replaced, after the coordinator refused the opened session's
// facility. The coordinator still holds the facility and the player
// configuration of the reinstated session: a refused replacement changes
// neither. The caller holds coordinationCommandMu.
func (app *App) undoSessionOpening(commands sessionCommands) sessionservice.SessionResult {
	if !commands.Reinstate(commands.Snapshot().Activation) {
		// Only a session service that shut down meanwhile keeps the opened
		// session.
		return sessionservice.SessionResult{Error: "session facility could not be restored"}
	}
	app.captureSessionStatus(commands)
	return sessionservice.SessionResult{Error: sessionFacilityNotInstalled}
}

func (app *App) restoreActiveSessionFacility() error {
	sessions, ok := app.deps.Sessions.(sessionSnapshotService)
	if !ok {
		return nil
	}
	active := sessions.Snapshot()
	app.captureActiveSessionStatus(active)
	if active.Session == nil {
		return nil
	}
	app.resetSessionStateOrdering()
	return app.replaceSessionFacility(active.Session)
}

func (app *App) replaceSessionFacility(session *domain.Session) error {
	coordination, ok := app.deps.Coordination.(coordinationFacilityLifecycleService)
	if !ok {
		return nil
	}
	if session == nil {
		return errors.New("loaded session is unavailable")
	}
	state, err := coordination.ReplaceFacility(domain.CloneFacility(session.Facility))
	if err != nil {
		return err
	}
	if state == nil {
		return errors.New("facility replacement returned no coordination state")
	}
	app.publishCoordinationStateIfNewer(state)
	return nil
}

// ReplaceTerminalGroups routes the one private complete-set mutation through
// the coordinator, then publishes the durable session before the matching
// coordination revision.
func (app *App) ReplaceTerminalGroups(payload TerminalGroupReplacementPayload) TerminalGroupReplacementResult {
	return app.replaceTerminalGroups(app.contextSnapshot(), payload, domain.FacilityChangeActorOverseer, "", anyDocument, nil)
}

// replaceTerminalGroups is the replacement behind ReplaceTerminalGroups for
// every actor. A replacement advances the authoring revision, and the
// result reports the revision after it; a refusal reports the current one.
// An agent replacement attributes its
// session-state event with label, as an agent authoring save does, so the
// Overseer installs the new groups and adopts that authoring revision; an
// Overseer replacement publishes no attribution. A replacement decided on a
// document other than expectedDocument is refused with pathCommandStale
// (see documentStillOpen), and one whose request ctx ended while it waited
// for coordinationCommandMu with requestEnded. One whose holds no longer
// holds is refused with pathCommandStale too (see holdsForApp).
func (app *App) replaceTerminalGroups(
	ctx context.Context,
	payload TerminalGroupReplacementPayload,
	actor domain.FacilityChangeActor,
	label string,
	expectedDocument uint64,
	holds func() bool,
) TerminalGroupReplacementResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	payload = routeTerminalGroupReplacementRequest(payload)
	switch {
	case ctx.Err() != nil:
		return routeTerminalGroupReplacementResult(app.terminalGroupReplacementFailure(requestEnded, nil))
	case !app.documentStillOpen(expectedDocument), !holdsForApp(holds):
		return routeTerminalGroupReplacementResult(app.terminalGroupReplacementFailure(pathCommandStale, nil))
	}

	coordination, ok := app.deps.Coordination.(coordinationTerminalGroupService)
	if !ok {
		return routeTerminalGroupReplacementResult(app.terminalGroupReplacementFailure("coordination service is unavailable", nil))
	}
	candidate := domain.TerminalGroupCandidate{
		TerminalGroups:               domain.CloneTerminalGroups(payload.TerminalGroups),
		ExpectedSessionRevision:      payload.ExpectedSessionRevision,
		ExpectedCoordinationRevision: payload.ExpectedCoordinationRevision,
	}
	// coordinationCommandMu serializes every authored change, so the
	// authoring revision read before and after the replacement brackets it.
	previousAuthoringRevision := app.currentAuthoringRevision()
	state, mutation, err := coordination.ReplaceTerminalGroups(app.contextSnapshot(), candidate)
	if err != nil {
		result := app.terminalGroupReplacementFailure(err.Error(), state)
		if mutation != nil {
			result.SessionRevision = mutation.Revision
			if mutation.Session.Version != 0 {
				result.Session = sessionPointerForApp(mutation.Session)
			}
		}
		return routeTerminalGroupReplacementResult(result)
	}
	if mutation == nil {
		return routeTerminalGroupReplacementResult(app.terminalGroupReplacementFailure("terminal groups were not replaced", state))
	}
	canonicalSession := domain.CloneSession(mutation.Session)
	authoringRevision := app.currentAuthoringRevision()
	app.acceptSessionStateRevision(mutation.Revision)
	if mutation.Changed {
		event := SessionStateEvent{Revision: mutation.Revision, Session: &canonicalSession}
		if actor == domain.FacilityChangeActorAgent {
			event.AuthoringChange = &AuthoringChangeAttribution{
				Actor: actor, Label: label,
				PreviousAuthoringRevision: previousAuthoringRevision, AuthoringRevision: authoringRevision,
			}
		}
		app.publishSessionState(event)
		app.publishCoordinationState(state)
	}
	return routeTerminalGroupReplacementResult(TerminalGroupReplacementResult{
		OK:                true,
		SessionRevision:   mutation.Revision,
		Session:           sessionPointerForApp(canonicalSession),
		CoordinationState: domain.CloneMasterCoordinationState(state),
		AuthoringRevision: authoringRevision,
	})
}

func (app *App) terminalGroupReplacementFailure(message string, state *domain.MasterCoordinationState) TerminalGroupReplacementResult {
	result := TerminalGroupReplacementResult{
		Error:             message,
		CoordinationState: domain.CloneMasterCoordinationState(state),
	}
	if result.CoordinationState == nil {
		app.mu.RLock()
		result.CoordinationState = domain.CloneMasterCoordinationState(app.coordinationState)
		app.mu.RUnlock()
	}
	if sessions, ok := app.deps.Sessions.(sessionCommands); ok {
		active := sessions.Snapshot()
		app.captureSessionStatus(sessions)
		result.SessionRevision = active.SavedRevision
		if active.Session != nil {
			result.Session = sessionPointerForApp(*active.Session)
			// The Overseer compares it with its own to tell whether the
			// session it is handed carries a step it has not installed.
			result.AuthoringRevision = active.AuthoringRevision
		}
	}
	return result
}

// SaveAuthoring saves one terminal or facility edit, or an undo or redo,
// against the authoring revision the Overseer last saw. Live changes never
// make it stale. Accepted edits reach players at once.
func (app *App) SaveAuthoring(payload AuthoringSavePayload) domain.FacilityOperationResult {
	return app.saveAuthoring(app.contextSnapshot(), payload, domain.FacilityChangeActorOverseer, "", nil)
}

// saveAuthoring is the save behind SaveAuthoring for every actor: the same
// validation, revisions, publication, persistence, and logging. ctx is the
// caller's request: the save is refused, and changes nothing, when ctx ended
// while it waited for coordinationCommandMu, and ctx bounds the
// coordinator's commit. An agent save adds its actor to the operation record
// and attributes the session-state event with label, so the Overseer records
// the step as one undo entry; an Overseer save publishes no attribution.
func (app *App) saveAuthoring(
	ctx context.Context,
	payload AuthoringSavePayload,
	actor domain.FacilityChangeActor,
	label string,
	holds func() bool,
) (result domain.FacilityOperationResult) {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	defer func() { app.recordAuthoringSave(actor, result) }()

	if ctx.Err() != nil {
		return facilityOperationFailureForApp(payload.CorrelationID, domain.FacilityFailureRuntimeContextEnded, "request", 0, 0)
	}
	if !holdsForApp(holds) {
		return facilityOperationFailureForApp(payload.CorrelationID, domain.FacilityFailureStaleRevision, "session", 0, 0)
	}
	if payload.Session == nil {
		return facilityOperationFailureForApp(payload.CorrelationID, domain.FacilityFailureInvalidConfiguration, "session", 0, 0)
	}
	semantic, err := authoringSaveRequestToPrivate(controlservice.AuthoringSaveRequest{
		Candidate: domain.CloneSession(*payload.Session), ExpectedAuthoringRevision: payload.ExpectedAuthoringRevision,
		CorrelationID: payload.CorrelationID,
	})
	if err != nil {
		return facilityOperationFailureForApp(payload.CorrelationID, domain.FacilityFailureInvalidConfiguration, "session", 0, 0)
	}
	routed, err := authoringSaveRequestFromPrivate(semantic, *payload.Session)
	if err != nil {
		return facilityOperationFailureForApp(payload.CorrelationID, domain.FacilityFailureInvalidConfiguration, "session", 0, 0)
	}
	coordination, ok := app.deps.Coordination.(coordinationAuthoringService)
	if !ok {
		return facilityOperationFailureForApp(routed.CorrelationID, domain.FacilityFailureRuntimeContextEnded, "request", 0, 0)
	}
	masterEvents := app.deferMasterEvents()
	defer masterEvents.Commit()

	app.mu.Lock()
	app.saveState = string(sessionservice.SaveStateSaving)
	app.mu.Unlock()
	state, operation, _ := coordination.SaveAuthoring(ctx, routed)
	detached, valid := app.detachFacilityMutation(state, operation, routed.CorrelationID)
	if !valid {
		masterEvents.Discard(state)
		app.markSaveState(sessionservice.SaveStateFailed)
		return facilityOperationFailureForApp(routed.CorrelationID, domain.FacilityFailurePersistenceFailed, "session", 0, 0)
	}
	if !detached.OK {
		masterEvents.Discard(state)
		app.markSaveState(sessionservice.SaveStateFailed)
		return detached
	}
	if detached.Changed {
		canonical := domain.CloneSession(*detached.Session)
		app.acceptSessionStateRevision(detached.SessionRevision)
		event := SessionStateEvent{Revision: detached.SessionRevision, Session: &canonical}
		if actor == domain.FacilityChangeActorAgent {
			event.AuthoringChange = &AuthoringChangeAttribution{
				Actor: actor, Label: label,
				PreviousAuthoringRevision: routed.ExpectedAuthoringRevision, AuthoringRevision: detached.AuthoringRevision,
			}
		}
		app.publishSessionState(event)
		masterEvents.Commit()
		app.publishCoordinationStateIfNewer(state)
	} else {
		masterEvents.Discard(state)
		app.markSaveState(sessionservice.SaveStateSaved)
	}
	return detached
}

// recordAuthoringSave records the outcome of an authoring save. The record
// names the actor of an agent save only.
func (app *App) recordAuthoringSave(actor domain.FacilityChangeActor, result domain.FacilityOperationResult) {
	fields := logger.Fields{
		"authoring_revision": result.AuthoringRevision, "session_revision": result.SessionRevision,
		"facility_revision": result.ResultingFacilityRevision, "changed": result.Changed,
		"failure": string(result.Failure),
	}
	if actor == domain.FacilityChangeActorAgent {
		fields["actor"] = string(actor)
	}
	app.recordOperation("authoring.save", operationOutcome(result.OK, false), fields)
}

// detachFacilityMutation detaches the coordinator's answer, operation, to the
// facility mutation correlationID names. It reports false when there is no
// answer, or when it does not detach, answers another mutation, accepts the
// mutation without a session, or reports a change that state cannot publish.
func (app *App) detachFacilityMutation(
	state *domain.MasterCoordinationState,
	operation *domain.FacilityOperationResult,
	correlationID string,
) (domain.FacilityOperationResult, bool) {
	if operation == nil {
		return domain.FacilityOperationResult{}, false
	}
	detached, err := detachedFacilityOperationResultForApp(*operation)
	valid := err == nil && detached.CorrelationID == correlationID &&
		(!detached.OK || detached.Session != nil) &&
		(!detached.OK || !detached.Changed || app.canPublishFacilityMutationState(
			state, detached.SessionRevision, detached.ResultingFacilityRevision,
		))
	return detached, valid
}

// ResetScene returns every device, fault, and executed command of every
// terminal to its starting value in one step. Players keep their terminal,
// route, and hacking progress.
func (app *App) ResetScene(payload SceneResetPayload) domain.FacilityOperationResult {
	return app.resetScene(app.contextSnapshot(), payload, domain.FacilityChangeActorOverseer, anyDocument)
}

// resetScene is the scene reset behind ResetScene for every actor; every
// feed entry names actor (research R12). A reset decided on a document other
// than expectedDocument is refused as stale (see documentStillOpen), and one
// whose request ctx ended while it waited for coordinationCommandMu as a
// context that ended.
func (app *App) resetScene(
	ctx context.Context,
	payload SceneResetPayload,
	actor domain.FacilityChangeActor,
	expectedDocument uint64,
) domain.FacilityOperationResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()

	routed := routeSceneResetRequest(payload)
	if ctx.Err() != nil {
		return facilityPlayContextEndedForApp(routed.CorrelationID, routed.ExpectedFacilityRevision)
	}
	if routed.CorrelationID == "" || strings.TrimSpace(routed.CorrelationID) != routed.CorrelationID {
		return facilityOperationFailureForApp(
			routed.CorrelationID, domain.FacilityFailureInvalidConfiguration, "request",
			routed.ExpectedSessionRevision, routed.ExpectedFacilityRevision,
		)
	}
	if !app.documentStillOpen(expectedDocument) {
		return facilityOperationFailureForApp(
			routed.CorrelationID, domain.FacilityFailureStaleRevision, "session",
			routed.ExpectedSessionRevision, routed.ExpectedFacilityRevision,
		)
	}
	routed.Actor = actor
	coordination, ok := app.deps.Coordination.(coordinationSceneResetService)
	if !ok {
		return facilityOperationFailureForApp(
			routed.CorrelationID, domain.FacilityFailureRuntimeContextEnded, "request",
			routed.ExpectedSessionRevision, routed.ExpectedFacilityRevision,
		)
	}
	masterEvents := app.deferMasterEvents()
	defer masterEvents.Commit()

	state, operation, _ := coordination.ResetScene(app.contextSnapshot(), routed)
	detached, valid := app.detachFacilityMutation(state, operation, routed.CorrelationID)
	if !valid {
		masterEvents.Discard(state)
		return facilityOperationFailureForApp(
			routed.CorrelationID, domain.FacilityFailurePersistenceFailed, "facility",
			routed.ExpectedSessionRevision, routed.ExpectedFacilityRevision,
		)
	}
	if detached.OK && detached.Changed {
		canonical := domain.CloneSession(*detached.Session)
		app.acceptSessionStateRevision(detached.SessionRevision)
		app.publishSessionState(SessionStateEvent{Revision: detached.SessionRevision, Session: &canonical})
		masterEvents.Commit()
		app.publishCoordinationStateIfNewer(state)
	} else {
		masterEvents.Discard(state)
	}
	return detached
}

// DescribePresentation explains what players see of every terminal of the
// active session and which display rule decides it. It never changes state,
// and it answers while an Overseer file dialog is open (see
// documentSnapshot).
func (app *App) DescribePresentation(payload PresentationPayload) PresentationResult {
	routed := routePresentationRequest(payload)
	sessions, ok := app.deps.Sessions.(sessionSnapshotService)
	if !ok {
		return presentationResultFromPrivate(presentationResultToPrivate(PresentationResult{
			Failure: domain.FacilityFailureRuntimeContextEnded, Terminals: []live.TerminalExplanation{},
		}))
	}
	active, _ := app.documentSnapshot(sessions)
	result := PresentationResult{
		SessionRevision: active.SavedRevision, AuthoringRevision: active.AuthoringRevision,
		Terminals: []live.TerminalExplanation{},
	}
	switch {
	case active.Session == nil:
		result.Failure = domain.FacilityFailureRuntimeContextEnded
	case routed.ExpectedAuthoringRevision != 0 && routed.ExpectedAuthoringRevision != active.AuthoringRevision:
		result.Failure = domain.FacilityFailureStaleRevision
		result.FacilityRevision = facilityRevisionForApp(active.Session.Facility)
	default:
		result.OK = true
		result.FacilityRevision = facilityRevisionForApp(active.Session.Facility)
		result.Terminals = live.ExplainSession(*active.Session)
	}
	return presentationResultFromPrivate(presentationResultToPrivate(result))
}

// CheckSession runs the session check on the canonical session and player
// configuration. The Overseer's «ПРОВЕРИТЬ СЕССИЮ» and the agent's
// check_session and get_session_overview call it. It never changes state,
// and it answers while an Overseer file dialog is open (see
// documentSnapshot).
func (app *App) CheckSession() SessionCheckResult {
	sessions, ok := app.deps.Sessions.(sessionSnapshotService)
	if !ok {
		return SessionCheckResult{}
	}
	active, coordination := app.documentSnapshot(sessions)
	if active.Session == nil {
		return SessionCheckResult{}
	}
	cfg, cfgResolved := playerConfigForCheck(coordination)
	if !cfgResolved {
		cfg = app.unloadedPlayerConfigForCheck(active)
	}

	result := SessionCheckResult{
		OK: true, SessionRevision: active.SavedRevision, AuthoringRevision: active.AuthoringRevision,
	}
	for _, finding := range domain.CheckSession(*active.Session, cfg, cfgResolved) {
		if finding.Severity == domain.FindingSeverityProblem {
			result.Problems = append(result.Problems, finding)
		} else {
			result.Notes = append(result.Notes, finding)
		}
	}
	return routeSessionCheckResult(result)
}

// documentSnapshot reads the active session and the coordinator's state as
// one consistent pair without waiting for coordinationCommandMu, which the
// Overseer's session and player-configuration commands hold while their
// file dialog is open (research R10). See documentRead.
func (app *App) documentSnapshot(
	sessions sessionSnapshotService,
) (sessionservice.ActiveSession, *domain.MasterCoordinationState) {
	var coordination *domain.MasterCoordinationState
	active := app.documentRead(sessions, func(sessionservice.ActiveSession) {
		coordination = nil
		if app.deps.Coordination != nil {
			coordination = app.deps.Coordination.Snapshot()
		}
	})
	return active, coordination
}

// documentRead reads the active session, then runs read with it to read the
// coordinator, and returns that session once both reads form one consistent
// pair. It never waits for coordinationCommandMu, which the Overseer's
// session and player-configuration commands hold while their file dialog is
// open (research R10). Every other command holding that lock changes the
// session and the coordinator's player configuration in one step, if at
// all. A document command changes the session before the coordinator, so
// reads made while the session keeps the command's starting authoring
// revision, before and after read, predate both changes. Reads that fall
// between the two changes wait for the command, which by then waits on no
// dialog, and run again; only the last run of read stands.
func (app *App) documentRead(
	sessions sessionSnapshotService, read func(sessionservice.ActiveSession),
) sessionservice.ActiveSession {
	for {
		command := app.latestDocumentCommand()
		running := command != nil && command.running()
		active := sessions.Snapshot()
		read(active)
		switch {
		case app.latestDocumentCommand() != command:
			// Another command started during the reads: read again.
			continue
		case !running:
			return active
		case active.AuthoringRevision == command.authoringRevision &&
			sessions.Snapshot().AuthoringRevision == command.authoringRevision:
			// The session read before and after the coordinator still has
			// the starting revision: the command had changed neither yet.
			return active
		}
		<-command.done
	}
}

// playerConfigCheckReader reads the session's player configuration without
// validating its characters; playerconfigservice.Service implements it.
type playerConfigCheckReader interface {
	ReadReferencedForCheck(sessionPath, reference string) (domain.PlayerConfig, bool)
}

// unloadedPlayerConfigForCheck reads the player configuration the session
// links when the coordinator holds none, so the check names each character
// that kept it from loading (FR-047). It returns nil when the session links
// none or the file is not a roster. The check still reports the
// configuration as not loaded.
func (app *App) unloadedPlayerConfigForCheck(active sessionservice.ActiveSession) *domain.PlayerConfig {
	reader, ok := app.deps.PlayerConfigs.(playerConfigCheckReader)
	if !ok || active.Session == nil || active.Path == "" || strings.TrimSpace(active.Session.PlayerConfig) == "" {
		return nil
	}
	config, ok := reader.ReadReferencedForCheck(active.Path, active.Session.PlayerConfig)
	if !ok {
		return nil
	}
	return &config
}

// playerConfigForCheck rebuilds the loaded player configuration from the
// coordination state and reports whether one is loaded. Opening a session
// clears the coordinator's configuration; it holds one again only after the
// session's reference loaded, or after a created or opened file became that
// reference. So a loaded configuration is the one the reference resolved to.
func playerConfigForCheck(state *domain.MasterCoordinationState) (*domain.PlayerConfig, bool) {
	if state == nil || state.PlayerConfig == nil {
		return nil, false
	}
	roster := make([]domain.CharacterRosterEntry, len(state.Roster))
	for index, entry := range state.Roster {
		roster[index] = domain.CharacterRosterEntry{
			ID: entry.ID, Name: entry.Name, Intelligence: entry.Intelligence,
			HackerPerkAvailable: entry.HackerPerkAvailable,
		}
	}
	return &domain.PlayerConfig{Version: state.PlayerConfig.Version, Name: state.PlayerConfig.Name, Roster: roster}, true
}

func (app *App) markSaveState(state sessionservice.SaveState) {
	app.mu.Lock()
	app.saveState = string(state)
	app.mu.Unlock()
}

func facilityRevisionForApp(facility *domain.Facility) uint64 {
	if facility == nil {
		return 0
	}
	return facility.Revision
}

func knownFacilityRecoveryFailureForApp(failure domain.FacilityFailureCode) bool {
	switch failure {
	case domain.FacilityFailureMissingReference,
		domain.FacilityFailureInvalidTransition,
		domain.FacilityFailurePreconditionFailed,
		domain.FacilityFailureStaleRevision,
		domain.FacilityFailureConflict,
		domain.FacilityFailureDuplicate,
		domain.FacilityFailureInvalidConfiguration,
		domain.FacilityFailurePersistenceFailed,
		domain.FacilityFailureRuntimeContextEnded:
		return true
	case "", domain.FacilityFailureUnspecified, domain.FacilityFailureRejected:
		return false
	default:
		return false
	}
}

func (app *App) deferMasterEvents() coordinationMasterEventDeferral {
	if app.deps.CoordinationEvents != nil {
		return app.deps.CoordinationEvents.DeferMasterEvents()
	}
	return noopCoordinationMasterEventDeferral{}
}

// PreviewFacility validates one private preview request through the protobuf
// boundary and returns a detached projection without publishing runtime state.
// It answers while an Overseer file dialog is open: it brackets the
// coordinator's preview with the session reads of documentRead, so it never
// pairs a session a command has opened, whose terminals the coordinator's
// catalog already serves, with the facility the command has yet to install,
// or checks the expected authoring revision against another session than
// the one it previewed.
func (app *App) PreviewFacility(payload FacilityPreviewPayload) FacilityPreviewResult {
	request := domain.FacilityPreview{
		ExpectedFacilityRevision: payload.ExpectedFacilityRevision,
		TerminalID:               payload.TerminalID,
		DeviceState:              cloneFacilityDeviceStatePreview(payload.DeviceState),
		Condition:                cloneFacilityConditionPreview(payload.Condition),

		ExpectedAuthoringRevision: payload.ExpectedAuthoringRevision,
	}
	semantic, err := facilityPreviewRequestToPrivate(request)
	if err != nil || !validFacilityPreviewRequestForApp(request) {
		return facilityPreviewFailureForApp(
			domain.FacilityFailureInvalidConfiguration,
			payload.ExpectedFacilityRevision,
			"request",
		)
	}
	routed, err := facilityPreviewRequestFromPrivate(semantic)
	if err != nil {
		return facilityPreviewFailureForApp(
			domain.FacilityFailureInvalidConfiguration,
			payload.ExpectedFacilityRevision,
			"request",
		)
	}
	coordination, ok := app.deps.Coordination.(coordinationFacilityPreviewService)
	if !ok {
		return facilityPreviewFailureForApp(
			domain.FacilityFailureRuntimeContextEnded,
			payload.ExpectedFacilityRevision,
			"preview",
		)
	}

	// A preview of older edits never reaches the coordinator.
	var result controlservice.FacilityPreviewResult
	stale := false
	preview := func(active sessionservice.ActiveSession) {
		expected := routed.ExpectedAuthoringRevision
		stale = expected != 0 && expected != active.AuthoringRevision
		if !stale {
			result = coordination.PreviewFacility(app.contextSnapshot(), routed)
		}
	}
	if sessions, ok := app.deps.Sessions.(sessionSnapshotService); ok {
		app.documentRead(sessions, preview)
	} else {
		preview(sessionservice.ActiveSession{})
	}
	if stale {
		return facilityPreviewFailureForApp(domain.FacilityFailureStaleRevision, payload.ExpectedFacilityRevision, "session")
	}
	detached, conversionErr := facilityPreviewResultFromPrivate(facilityPreviewResultToPrivate(result))
	if conversionErr != nil || !validFacilityPreviewResultForApp(detached, routed) {
		return facilityPreviewFailureForApp(
			domain.FacilityFailurePersistenceFailed,
			payload.ExpectedFacilityRevision,
			"preview",
		)
	}
	return FacilityPreviewResult{
		OK:               detached.OK,
		Failure:          detached.Failure,
		Issues:           detached.Issues,
		FacilityRevision: detached.FacilityRevision,
		Terminal:         detached.Terminal,
		Current:          detached.Current,
		Differences:      detached.Differences,
	}
}

// currentAuthoringRevision returns the open session's authoring revision, or
// 0 when no session is open, as the agent's snapshot reports it.
func (app *App) currentAuthoringRevision() uint64 {
	sessions, ok := app.deps.Sessions.(sessionSnapshotService)
	if !ok {
		return 0
	}
	active := sessions.Snapshot()
	if active.Session == nil {
		return 0
	}
	return active.AuthoringRevision
}

func validFacilityPreviewRequestForApp(preview domain.FacilityPreview) bool {
	if preview.TerminalID == "" || strings.TrimSpace(preview.TerminalID) != preview.TerminalID {
		return false
	}
	if preview.DeviceState != nil {
		return preview.Condition == nil && preview.DeviceState.DeviceID != "" && preview.DeviceState.StateID != "" &&
			strings.TrimSpace(preview.DeviceState.DeviceID) == preview.DeviceState.DeviceID &&
			strings.TrimSpace(preview.DeviceState.StateID) == preview.DeviceState.StateID
	}
	return preview.Condition != nil && preview.Condition.ConditionID != "" &&
		strings.TrimSpace(preview.Condition.ConditionID) == preview.Condition.ConditionID
}

func validFacilityPreviewResultForApp(
	result controlservice.FacilityPreviewResult,
	request domain.FacilityPreview,
) bool {
	if !result.OK {
		return result.Terminal == nil && knownFacilityRecoveryFailureForApp(result.Failure)
	}
	return result.Failure == "" && result.FacilityRevision == request.ExpectedFacilityRevision &&
		result.Terminal != nil && result.Terminal.TerminalID == request.TerminalID
}

func facilityPreviewFailureForApp(
	failure domain.FacilityFailureCode,
	facilityRevision uint64,
	entityKind string,
) FacilityPreviewResult {
	result, err := facilityPreviewResultFromPrivate(facilityPreviewResultToPrivate(controlservice.FacilityPreviewResult{
		Failure: failure,
		Issues: []domain.FacilityIssue{{
			Code: failure, EntityKind: entityKind,
		}},
		FacilityRevision: facilityRevision,
	}))
	if err != nil {
		return FacilityPreviewResult{
			Failure: failure,
			Issues:  []domain.FacilityIssue{{Code: failure, EntityKind: entityKind}},
		}
	}
	return FacilityPreviewResult{
		Failure:          result.Failure,
		Issues:           result.Issues,
		FacilityRevision: result.FacilityRevision,
	}
}

func cloneFacilityDeviceStatePreview(preview *domain.FacilityDeviceStatePreview) *domain.FacilityDeviceStatePreview {
	if preview == nil {
		return nil
	}
	clone := *preview
	return &clone
}

func cloneFacilityConditionPreview(preview *domain.FacilityConditionPreview) *domain.FacilityConditionPreview {
	if preview == nil {
		return nil
	}
	clone := *preview
	return &clone
}

// ResetFacilityDevice restores one device and its directly scoped conditions
// through the serialized coordinator operation.
func (app *App) ResetFacilityDevice(payload FacilityDeviceResetPayload) domain.FacilityOperationResult {
	return app.resetFacilityDevice(app.contextSnapshot(), payload, domain.FacilityChangeActorOverseer, anyDocument)
}

// resetFacilityDevice is the reset behind ResetFacilityDevice for every
// actor; the feed entry names actor (research R12). A reset decided on a
// document other than expectedDocument is refused as stale (see
// documentStillOpen).
// One whose request ctx ended while it waited for coordinationCommandMu is
// refused as a context that ended.
func (app *App) resetFacilityDevice(
	ctx context.Context,
	payload FacilityDeviceResetPayload,
	actor domain.FacilityChangeActor,
	expectedDocument uint64,
) domain.FacilityOperationResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	switch {
	case ctx.Err() != nil:
		return facilityPlayContextEndedForApp(payload.CorrelationID, payload.ExpectedFacilityRevision)
	case !app.documentStillOpen(expectedDocument):
		return facilityPlayDocumentChangedForApp(payload.CorrelationID, payload.ExpectedFacilityRevision)
	}

	routed := facilityDeviceResetRequestFromPrivate(facilityDeviceResetRequestToPrivate(
		controlservice.FacilityDeviceResetRequest{
			DeviceID:                 payload.DeviceID,
			ExpectedFacilityRevision: payload.ExpectedFacilityRevision,
			CorrelationID:            payload.CorrelationID,
		},
	))
	if !exactFacilityIDsForApp(routed.DeviceID, routed.CorrelationID) {
		return facilityPlayInvalidRequestForApp(routed.CorrelationID, routed.ExpectedFacilityRevision)
	}
	routed.Actor = actor
	coordination, ok := app.deps.Coordination.(coordinationFacilityResetService)
	if !ok {
		return facilityPlayContextEndedForApp(routed.CorrelationID, routed.ExpectedFacilityRevision)
	}
	return app.playFacility(
		routed.CorrelationID,
		routed.ExpectedFacilityRevision,
		func(ctx context.Context) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
			return coordination.ResetFacilityDevice(ctx, routed)
		},
		facilityPlayRules{
			known: knownFacilityRecoveryFailureForApp,
			validChange: func(result domain.FacilityOperationResult) bool {
				return validFacilityResetChangeForApp(result, routed.DeviceID)
			},
		},
	)
}

// ApplyFacilityDeviceTransition runs one authored transition of one device
// from the Overseer play card through the serialized coordinator operation.
func (app *App) ApplyFacilityDeviceTransition(payload FacilityDeviceTransitionPayload) domain.FacilityOperationResult {
	return app.applyFacilityDeviceTransition(app.contextSnapshot(), payload, domain.FacilityChangeActorOverseer, anyDocument, nil)
}

// applyFacilityDeviceTransition is the transition behind
// ApplyFacilityDeviceTransition for every actor; the feed entry names actor
// (research R12). A transition decided on a document other than
// expectedDocument is refused as stale (see documentStillOpen).
// One whose request ctx ended while it waited for coordinationCommandMu is
// refused as a context that ended.
func (app *App) applyFacilityDeviceTransition(
	ctx context.Context,
	payload FacilityDeviceTransitionPayload,
	actor domain.FacilityChangeActor,
	expectedDocument uint64,
	holds func() bool,
) domain.FacilityOperationResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	switch {
	case ctx.Err() != nil:
		return facilityPlayContextEndedForApp(payload.CorrelationID, payload.ExpectedFacilityRevision)
	case !app.documentStillOpen(expectedDocument), !holdsForApp(holds):
		return facilityPlayDocumentChangedForApp(payload.CorrelationID, payload.ExpectedFacilityRevision)
	}

	routed := facilityDeviceTransitionRequestFromPrivate(facilityDeviceTransitionRequestToPrivate(
		controlservice.FacilityDeviceTransitionRequest{
			DeviceID:                 payload.DeviceID,
			TransitionID:             payload.TransitionID,
			ExpectedFacilityRevision: payload.ExpectedFacilityRevision,
			CorrelationID:            payload.CorrelationID,
		},
	))
	if !exactFacilityIDsForApp(routed.DeviceID, routed.TransitionID, routed.CorrelationID) {
		return facilityPlayInvalidRequestForApp(routed.CorrelationID, routed.ExpectedFacilityRevision)
	}
	routed.Actor = actor
	coordination, ok := app.deps.Coordination.(coordinationFacilityTransitionService)
	if !ok {
		return facilityPlayContextEndedForApp(routed.CorrelationID, routed.ExpectedFacilityRevision)
	}
	return app.playFacility(
		routed.CorrelationID,
		routed.ExpectedFacilityRevision,
		func(ctx context.Context) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
			return coordination.ApplyFacilityDeviceTransition(ctx, routed)
		},
		facilityPlayRules{
			known: knownFacilityPlayFailureForApp,
			// An authored transition never loops to its own source state, so
			// a successful one always changes the device.
			changeRequired: true,
			validChange: func(result domain.FacilityOperationResult) bool {
				return slices.Equal(result.AffectedDeviceIDs, []string{routed.DeviceID}) &&
					strictlyIncreasingIDsForApp(result.AffectedConditionIDs)
			},
		},
	)
}

// ForceFacilityDeviceState sets one device to any of its states, without
// transitions, preconditions, or fault effects, through the serialized
// coordinator operation.
func (app *App) ForceFacilityDeviceState(payload FacilityDeviceForcePayload) domain.FacilityOperationResult {
	return app.forceFacilityDeviceState(app.contextSnapshot(), payload, domain.FacilityChangeActorOverseer, anyDocument, nil)
}

// forceFacilityDeviceState is the forced change behind
// ForceFacilityDeviceState for every actor; the feed entry names actor
// (research R12). A change decided on a document other than
// expectedDocument is refused as stale (see documentStillOpen).
// One whose request ctx ended while it waited for coordinationCommandMu is
// refused as a context that ended.
func (app *App) forceFacilityDeviceState(
	ctx context.Context,
	payload FacilityDeviceForcePayload,
	actor domain.FacilityChangeActor,
	expectedDocument uint64,
	holds func() bool,
) domain.FacilityOperationResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	switch {
	case ctx.Err() != nil:
		return facilityPlayContextEndedForApp(payload.CorrelationID, payload.ExpectedFacilityRevision)
	case !app.documentStillOpen(expectedDocument), !holdsForApp(holds):
		return facilityPlayDocumentChangedForApp(payload.CorrelationID, payload.ExpectedFacilityRevision)
	}

	routed := facilityDeviceForceRequestFromPrivate(facilityDeviceForceRequestToPrivate(
		controlservice.FacilityDeviceForceRequest{
			DeviceID:                 payload.DeviceID,
			StateID:                  payload.StateID,
			ExpectedFacilityRevision: payload.ExpectedFacilityRevision,
			CorrelationID:            payload.CorrelationID,
		},
	))
	if !exactFacilityIDsForApp(routed.DeviceID, routed.StateID, routed.CorrelationID) {
		return facilityPlayInvalidRequestForApp(routed.CorrelationID, routed.ExpectedFacilityRevision)
	}
	routed.Actor = actor
	coordination, ok := app.deps.Coordination.(coordinationFacilityForceService)
	if !ok {
		return facilityPlayContextEndedForApp(routed.CorrelationID, routed.ExpectedFacilityRevision)
	}
	return app.playFacility(
		routed.CorrelationID,
		routed.ExpectedFacilityRevision,
		func(ctx context.Context) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
			return coordination.ForceFacilityDeviceState(ctx, routed)
		},
		facilityPlayRules{
			known: knownFacilityPlayFailureForApp,
			validChange: func(result domain.FacilityOperationResult) bool {
				return slices.Equal(result.AffectedDeviceIDs, []string{routed.DeviceID}) &&
					len(result.AffectedConditionIDs) == 0
			},
		},
	)
}

// SetFacilityConditionActive switches the current position of one fault
// through the serialized coordinator operation. Its starting position never
// changes.
func (app *App) SetFacilityConditionActive(payload FacilityConditionActivePayload) domain.FacilityOperationResult {
	return app.setFacilityConditionActive(app.contextSnapshot(), payload, domain.FacilityChangeActorOverseer, anyDocument, nil)
}

// setFacilityConditionActive is the fault switch behind
// SetFacilityConditionActive for every actor; the feed entry names actor
// (research R12). A switch decided on a document other than
// expectedDocument is refused as stale (see documentStillOpen).
// One whose request ctx ended while it waited for coordinationCommandMu is
// refused as a context that ended.
func (app *App) setFacilityConditionActive(
	ctx context.Context,
	payload FacilityConditionActivePayload,
	actor domain.FacilityChangeActor,
	expectedDocument uint64,
	holds func() bool,
) domain.FacilityOperationResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	switch {
	case ctx.Err() != nil:
		return facilityPlayContextEndedForApp(payload.CorrelationID, payload.ExpectedFacilityRevision)
	case !app.documentStillOpen(expectedDocument), !holdsForApp(holds):
		return facilityPlayDocumentChangedForApp(payload.CorrelationID, payload.ExpectedFacilityRevision)
	}

	routed := facilityConditionActiveRequestFromPrivate(facilityConditionActiveRequestToPrivate(
		controlservice.FacilityConditionActiveRequest{
			ConditionID:              payload.ConditionID,
			Active:                   payload.Active,
			ExpectedFacilityRevision: payload.ExpectedFacilityRevision,
			CorrelationID:            payload.CorrelationID,
		},
	))
	if !exactFacilityIDsForApp(routed.ConditionID, routed.CorrelationID) {
		return facilityPlayInvalidRequestForApp(routed.CorrelationID, routed.ExpectedFacilityRevision)
	}
	routed.Actor = actor
	coordination, ok := app.deps.Coordination.(coordinationFacilityConditionActiveService)
	if !ok {
		return facilityPlayContextEndedForApp(routed.CorrelationID, routed.ExpectedFacilityRevision)
	}
	return app.playFacility(
		routed.CorrelationID,
		routed.ExpectedFacilityRevision,
		func(ctx context.Context) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
			return coordination.SetFacilityConditionActive(ctx, routed)
		},
		facilityPlayRules{
			known: knownFacilityPlayFailureForApp,
			validChange: func(result domain.FacilityOperationResult) bool {
				return len(result.AffectedDeviceIDs) == 0 &&
					slices.Equal(result.AffectedConditionIDs, []string{routed.ConditionID})
			},
		},
	)
}

// facilityPlayRules are the result rules of one Overseer play method.
type facilityPlayRules struct {
	// known accepts the method's failure codes.
	known func(domain.FacilityFailureCode) bool
	// changeRequired rejects a successful result that changed nothing.
	changeRequired bool
	// validChange checks the affected IDs of a changed result.
	validChange func(domain.FacilityOperationResult) bool
}

// playFacility runs one Overseer play change on the coordinator and checks
// its result with rules. A changed result publishes the canonical session,
// then the coordination state that carries the feed. A stale rejection
// carries the canonical session. A result that does not verify becomes a
// persistence failure and publishes nothing.
func (app *App) playFacility(
	correlationID string,
	expectedRevision uint64,
	run func(context.Context) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error),
	rules facilityPlayRules,
) domain.FacilityOperationResult {
	masterEvents := app.deferMasterEvents()
	defer masterEvents.Commit()

	state, result, _ := run(app.contextSnapshot())
	if result == nil {
		masterEvents.Discard(state)
		return facilityOperationFailureForApp(
			correlationID, domain.FacilityFailurePersistenceFailed, "facility", 0, expectedRevision,
		)
	}
	detached, conversionErr := detachedFacilityOperationResultForApp(*result)
	if conversionErr != nil || detached.CorrelationID != correlationID ||
		!validFacilityPlayResultForApp(detached, expectedRevision, rules) ||
		(detached.OK && detached.Changed && !app.canPublishFacilityMutationState(
			state,
			detached.SessionRevision,
			detached.ResultingFacilityRevision,
		)) {
		masterEvents.Discard(state)
		return facilityOperationFailureForApp(
			correlationID, domain.FacilityFailurePersistenceFailed, "facility", 0, expectedRevision,
		)
	}
	if !detached.OK || !detached.Changed {
		masterEvents.Discard(state)
		return app.withStaleFacilitySession(detached)
	}
	canonical := domain.CloneSession(*detached.Session)
	app.acceptSessionStateRevision(detached.SessionRevision)
	app.publishSessionState(SessionStateEvent{Revision: detached.SessionRevision, Session: &canonical})
	masterEvents.Commit()
	app.publishCoordinationStateIfNewer(state)
	return detached
}

// withStaleFacilitySession fills a stale play rejection with the canonical
// session of the active snapshot when the coordinator rejected the change
// before the store answered, so the Overseer can refresh the card. The
// session is filled only when it is at the rejection's facility revision.
func (app *App) withStaleFacilitySession(result domain.FacilityOperationResult) domain.FacilityOperationResult {
	if result.Failure != domain.FacilityFailureStaleRevision || result.Session != nil {
		return result
	}
	sessions, ok := app.deps.Sessions.(sessionSnapshotService)
	if !ok {
		return result
	}
	active := sessions.Snapshot()
	if active.Session == nil || active.Session.Facility == nil ||
		active.Session.Facility.Revision != result.ResultingFacilityRevision {
		return result
	}
	result.SessionRevision = active.SavedRevision
	result.Session = sessionPointerForApp(*active.Session)
	return result
}

// validFacilityPlayResultForApp reports whether result is an exact answer to
// one Overseer play change sent at expectedRevision under rules. An unchanged
// result names no ID.
func validFacilityPlayResultForApp(
	result domain.FacilityOperationResult,
	expectedRevision uint64,
	rules facilityPlayRules,
) bool {
	if !result.OK {
		return validFacilityPlayFailureForApp(result, rules.known)
	}
	if (result.Failure != "" && result.Failure != domain.FacilityFailureUnspecified) ||
		result.PreviousFacilityRevision != expectedRevision {
		return false
	}
	if !result.Changed {
		return !rules.changeRequired && result.ResultingFacilityRevision == result.PreviousFacilityRevision &&
			len(result.AffectedDeviceIDs) == 0 && len(result.AffectedConditionIDs) == 0
	}
	return result.SessionRevision != 0 && result.Session != nil && result.Session.Facility != nil &&
		result.ResultingFacilityRevision == result.PreviousFacilityRevision+1 &&
		result.Session.Facility.Revision == result.ResultingFacilityRevision &&
		rules.validChange(result)
}

// validFacilityPlayFailureForApp reports whether a rejected play change
// changed nothing. Only a stale rejection may carry a session, and only the
// canonical one at the rejection's facility revision.
func validFacilityPlayFailureForApp(
	result domain.FacilityOperationResult,
	known func(domain.FacilityFailureCode) bool,
) bool {
	if result.Changed || !known(result.Failure) ||
		result.PreviousFacilityRevision != result.ResultingFacilityRevision ||
		len(result.AffectedDeviceIDs) != 0 || len(result.AffectedConditionIDs) != 0 {
		return false
	}
	if result.Session == nil {
		return true
	}
	return result.Failure == domain.FacilityFailureStaleRevision && result.Session.Facility != nil &&
		result.Session.Facility.Revision == result.ResultingFacilityRevision
}

// validFacilityResetChangeForApp reports whether a changed device reset
// names the device or nothing, names only faults scoped to the device, and
// names at least one ID. A reset that only restores faults names no device.
func validFacilityResetChangeForApp(result domain.FacilityOperationResult, deviceID string) bool {
	if len(result.AffectedDeviceIDs) != 0 && !slices.Equal(result.AffectedDeviceIDs, []string{deviceID}) {
		return false
	}
	if (len(result.AffectedDeviceIDs) == 0 && len(result.AffectedConditionIDs) == 0) ||
		hasDuplicateStrings(result.AffectedConditionIDs) {
		return false
	}
	for _, conditionID := range result.AffectedConditionIDs {
		scoped := slices.ContainsFunc(result.Session.Facility.Conditions, func(condition domain.DiagnosticCondition) bool {
			return condition.ID == conditionID && condition.Device != nil && condition.Device.DeviceID == deviceID
		})
		if !scoped {
			return false
		}
	}
	return true
}

// knownFacilityPlayFailureForApp accepts every known failure of an Overseer
// play change. Unlike a recovery, a play change may be rejected.
func knownFacilityPlayFailureForApp(failure domain.FacilityFailureCode) bool {
	return knownFacilityFailure(failure) && failure != domain.FacilityFailureUnspecified
}

// exactFacilityIDsForApp reports whether every ID is non-blank and unpadded.
func exactFacilityIDsForApp(ids ...string) bool {
	for _, id := range ids {
		if id == "" || strings.TrimSpace(id) != id {
			return false
		}
	}
	return true
}

// strictlyIncreasingIDsForApp reports whether ids are non-blank, sorted, and
// unique.
func strictlyIncreasingIDsForApp(ids []string) bool {
	for index, id := range ids {
		if id == "" || (index > 0 && ids[index-1] >= id) {
			return false
		}
	}
	return true
}

// anyDocument is the expected document of a change that does not depend on
// which document is open: the Overseer's own controls act on the document
// the window shows.
const anyDocument = 0

// documentStillOpen reports whether expected, a non-zero activation of a
// document (sessionservice.ActiveSession.Activation) that a change was
// decided on, still names the open document; anyDocument skips the check.
// Two copies of one session share their facility revision, and their
// session revisions restart alike, so only the activation tells them apart
// (FR-029). Every document opens under coordinationCommandMu, so for a
// caller that holds it the answer holds until it unlocks.
// holdsForApp reports whether a change Claude decided to apply without
// asking the GM still rests on the state it was decided on (agent.Basis).
// App calls it once it holds coordinationCommandMu, right before the change
// applies. A nil holds is a change that rests on nothing more, as every
// Overseer change does.
func holdsForApp(holds func() bool) bool {
	return holds == nil || holds()
}

func (app *App) documentStillOpen(expected uint64) bool {
	if expected == anyDocument {
		return true
	}
	sessions, ok := app.deps.Sessions.(sessionSnapshotService)
	return ok && sessions.Snapshot().Activation == expected
}

// facilityPlayDocumentChangedForApp refuses as stale a play-card change
// decided on a document that is no longer open.
func facilityPlayDocumentChangedForApp(correlationID string, expectedRevision uint64) domain.FacilityOperationResult {
	return facilityOperationFailureForApp(
		correlationID, domain.FacilityFailureStaleRevision, "session", 0, expectedRevision,
	)
}

func facilityPlayInvalidRequestForApp(correlationID string, expectedRevision uint64) domain.FacilityOperationResult {
	return facilityOperationFailureForApp(
		correlationID, domain.FacilityFailureInvalidConfiguration, "request", 0, expectedRevision,
	)
}

func facilityPlayContextEndedForApp(correlationID string, expectedRevision uint64) domain.FacilityOperationResult {
	return facilityOperationFailureForApp(
		correlationID, domain.FacilityFailureRuntimeContextEnded, "request", 0, expectedRevision,
	)
}

func hasDuplicateStrings(values []string) bool {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value == "" {
			return true
		}
		if _, duplicate := seen[value]; duplicate {
			return true
		}
		seen[value] = struct{}{}
	}
	return false
}

func (app *App) canPublishFacilityMutationState(
	state *domain.MasterCoordinationState,
	sessionRevision uint64,
	facilityRevision uint64,
) bool {
	if state == nil {
		return false
	}
	stateFacilityRevision := uint64(0)
	if state.FacilityRevision != nil {
		stateFacilityRevision = *state.FacilityRevision
	}
	if stateFacilityRevision != facilityRevision {
		return false
	}
	app.mu.RLock()
	defer app.mu.RUnlock()
	if app.coordinationState != nil && state.Revision <= app.coordinationState.Revision {
		return false
	}
	return sessionRevision > app.publishedSessionRevision && sessionRevision > app.savedRevision
}

// InspectFacilityDependencies reads one exact canonical session snapshot and
// never publishes or mutates facility, coordination, or player state. It
// answers while an Overseer file dialog is open (see documentSnapshot).
func (app *App) InspectFacilityDependencies(payload FacilityDependencyInspectionPayload) FacilityDependencyInspectionResult {
	request := facilityDependencyInspectionRequest(payload)
	routed := facilityDependencyInspectionRequestFromPrivate(facilityDependencyInspectionRequestToPrivate(request))
	if routed.Target == nil {
		return routeFacilityDependencyInspectionResultForApp(facilityDependencyInspectionResult{
			Failure: domain.FacilityFailureInvalidConfiguration,
			Issues:  []domain.FacilityIssue{{Code: domain.FacilityFailureInvalidConfiguration, EntityKind: "request"}},
		})
	}
	sessions, ok := app.deps.Sessions.(sessionSnapshotService)
	if !ok {
		return routeFacilityDependencyInspectionResultForApp(facilityDependencyInspectionResult{
			Failure: domain.FacilityFailureRuntimeContextEnded,
			Issues:  []domain.FacilityIssue{{Code: domain.FacilityFailureRuntimeContextEnded, EntityKind: "session"}},
		})
	}
	active, _ := app.documentSnapshot(sessions)
	if active.Session == nil {
		return routeFacilityDependencyInspectionResultForApp(facilityDependencyInspectionResult{
			Failure:         domain.FacilityFailureRuntimeContextEnded,
			Issues:          []domain.FacilityIssue{{Code: domain.FacilityFailureRuntimeContextEnded, EntityKind: "session"}},
			SessionRevision: active.SavedRevision,
		})
	}
	facilityRevision := uint64(0)
	if active.Session.Facility != nil {
		facilityRevision = active.Session.Facility.Revision
	}
	if active.RequestedRevision != active.SavedRevision {
		return routeFacilityDependencyInspectionResultForApp(facilityDependencyInspectionResult{
			Failure:          domain.FacilityFailureStaleRevision,
			Issues:           []domain.FacilityIssue{{Code: domain.FacilityFailureStaleRevision, EntityKind: "session"}},
			SessionRevision:  active.SavedRevision,
			FacilityRevision: facilityRevision,
		})
	}
	if routed.ExpectedSessionRevision != active.SavedRevision || routed.ExpectedFacilityRevision != facilityRevision {
		return routeFacilityDependencyInspectionResultForApp(facilityDependencyInspectionResult{
			Failure:          domain.FacilityFailureStaleRevision,
			Issues:           []domain.FacilityIssue{{Code: domain.FacilityFailureStaleRevision, EntityKind: "facility"}},
			SessionRevision:  active.SavedRevision,
			FacilityRevision: facilityRevision,
		})
	}
	coordination, available := app.deps.Coordination.(coordinationFacilityInspectionService)
	if !available {
		return routeFacilityDependencyInspectionResultForApp(facilityDependencyInspectionResult{
			Failure: domain.FacilityFailureRuntimeContextEnded,
			Issues: []domain.FacilityIssue{{
				Code: domain.FacilityFailureRuntimeContextEnded, EntityKind: "inspection",
			}},
			SessionRevision:  active.SavedRevision,
			FacilityRevision: facilityRevision,
		})
	}
	inspected := coordination.InspectFacilityDependencies(app.contextSnapshot(), controlservice.FacilityDependencyInspectionRequest{
		Session:                  domain.CloneSession(*active.Session),
		Target:                   *routed.Target,
		ExpectedFacilityRevision: routed.ExpectedFacilityRevision,
	})
	if !validFacilityDependencyInspectionResultForApp(inspected, routed.ExpectedFacilityRevision) {
		return routeFacilityDependencyInspectionResultForApp(facilityDependencyInspectionResult{
			Failure: domain.FacilityFailurePersistenceFailed,
			Issues: []domain.FacilityIssue{{
				Code: domain.FacilityFailurePersistenceFailed, EntityKind: "inspection",
			}},
			SessionRevision:  active.SavedRevision,
			FacilityRevision: facilityRevision,
		})
	}
	return routeFacilityDependencyInspectionResultForApp(facilityDependencyInspectionResult{
		OK:               inspected.OK,
		Failure:          inspected.Failure,
		Issues:           inspected.Issues,
		SessionRevision:  active.SavedRevision,
		FacilityRevision: inspected.FacilityRevision,
		Report:           inspected.Report,
	})
}

func validFacilityDependencyInspectionResultForApp(
	result controlservice.FacilityDependencyInspectionResult,
	expectedFacilityRevision uint64,
) bool {
	if result.OK {
		return result.Failure == "" && result.FacilityRevision == expectedFacilityRevision && result.Report != nil
	}
	return knownFacilityRecoveryFailureForApp(result.Failure) && result.Report == nil
}

func detachedFacilityOperationResultForApp(result domain.FacilityOperationResult) (domain.FacilityOperationResult, error) {
	semantic, err := facilityOperationResultToPrivate(result)
	if err != nil {
		return domain.FacilityOperationResult{}, err
	}
	detached, err := facilityOperationResultFromPrivate(semantic, result)
	if err != nil {
		return domain.FacilityOperationResult{}, err
	}
	if detached == nil {
		return domain.FacilityOperationResult{}, fmt.Errorf("facility operation result is required")
	}
	return *detached, nil
}

func facilityOperationFailureForApp(
	correlationID string,
	failure domain.FacilityFailureCode,
	entityKind string,
	sessionRevision uint64,
	facilityRevision uint64,
) domain.FacilityOperationResult {
	result, err := detachedFacilityOperationResultForApp(domain.FacilityOperationResult{
		CorrelationID: correlationID,
		Failure:       failure,
		Issues: []domain.FacilityIssue{{
			Code: failure, EntityKind: entityKind,
		}},
		SessionRevision:           sessionRevision,
		PreviousFacilityRevision:  facilityRevision,
		ResultingFacilityRevision: facilityRevision,
	})
	if err != nil {
		return domain.FacilityOperationResult{
			CorrelationID: correlationID,
			Failure:       failure,
			Issues:        []domain.FacilityIssue{{Code: failure, EntityKind: entityKind}},
		}
	}
	return result
}

func routeFacilityDependencyInspectionResultForApp(result facilityDependencyInspectionResult) FacilityDependencyInspectionResult {
	routed := facilityDependencyInspectionResultFromPrivate(facilityDependencyInspectionResultToPrivate(result))
	return FacilityDependencyInspectionResult(routed)
}

func sessionPointerForApp(session domain.Session) *domain.Session {
	clone := domain.CloneSession(session)
	return &clone
}

// LoadReferencedPlayerConfig reloads the active session's durable roster.
func (app *App) LoadReferencedPlayerConfig() (result PlayerConfigCommandResult) {
	defer func() {
		app.recordOperation("player-config.load-referenced", operationOutcome(result.OK, result.Canceled), nil)
	}()
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	return app.loadReferencedPlayerConfigLocked()
}

// loadReferencedPlayerConfigLocked is LoadReferencedPlayerConfig for a
// caller that holds coordinationCommandMu.
func (app *App) loadReferencedPlayerConfigLocked() PlayerConfigCommandResult {
	sessions, ok := app.deps.Sessions.(sessionPlayerConfigCommands)
	if !ok || app.deps.PlayerConfigs == nil {
		return app.playerConfigFailure("player config service is unavailable", false)
	}
	if failure := app.playerConfigChangePrecondition(); failure != nil {
		return *failure
	}
	active := sessions.Snapshot()
	if strings.TrimSpace(active.Session.PlayerConfig) == "" {
		return app.playerConfigFailure("no player config is associated with this session", false)
	}
	loaded := app.deps.PlayerConfigs.LoadReferenced(active.Path, active.Session.PlayerConfig)
	return app.installPlayerConfig(loaded, false)
}

// NewPlayerConfig creates, associates, and installs one empty durable roster.
func (app *App) NewPlayerConfig() PlayerConfigCommandResult {
	return app.runPlayerConfigCommand("player-config.create", PlayerConfigService.Create)
}

// OpenPlayerConfig selects, associates, and installs an existing durable roster.
func (app *App) OpenPlayerConfig() PlayerConfigCommandResult {
	return app.runPlayerConfigCommand("player-config.open", PlayerConfigService.Open)
}

// CreatePlayerConfigAt is NewPlayerConfig for path instead of a dialog
// choice. An empty name names the configuration after its file. It is
// refused when expectedAuthoringRevision is not the current authoring
// revision (see runPlayerConfigPathCommand).
func (app *App) CreatePlayerConfigAt(path, name string, expectedAuthoringRevision uint64) PlayerConfigCommandResult {
	return app.createPlayerConfigAt(app.contextSnapshot(), path, name, expectedAuthoringRevision)
}

// createPlayerConfigAt is CreatePlayerConfigAt for a caller whose request is
// ctx: it creates nothing once ctx has ended (see runPlayerConfigPathCommand).
func (app *App) createPlayerConfigAt(ctx context.Context, path, name string, expectedAuthoringRevision uint64) PlayerConfigCommandResult {
	return app.runPlayerConfigPathCommand(ctx, "player-config.create", expectedAuthoringRevision, func(configs PlayerConfigService, ctx context.Context) playerconfigservice.Result {
		paths, ok := configs.(playerConfigPathCommands)
		if !ok {
			return playerconfigservice.Result{Error: "player config service is unavailable"}
		}
		return paths.CreateAt(ctx, path, name)
	})
}

// OpenPlayerConfigAt is OpenPlayerConfig for path instead of a dialog choice:
// it loads the configuration and links it to the open session. It is refused
// when expectedAuthoringRevision is not the current authoring revision (see
// runPlayerConfigPathCommand).
func (app *App) OpenPlayerConfigAt(path string, expectedAuthoringRevision uint64) PlayerConfigCommandResult {
	return app.openPlayerConfigAt(app.contextSnapshot(), path, expectedAuthoringRevision)
}

// openPlayerConfigAt is OpenPlayerConfigAt for a caller whose request is ctx:
// it loads and links nothing once ctx has ended (see
// runPlayerConfigPathCommand).
func (app *App) openPlayerConfigAt(ctx context.Context, path string, expectedAuthoringRevision uint64) PlayerConfigCommandResult {
	return app.runPlayerConfigPathCommand(ctx, "player-config.open", expectedAuthoringRevision, func(configs PlayerConfigService, ctx context.Context) playerconfigservice.Result {
		paths, ok := configs.(playerConfigPathCommands)
		if !ok {
			return playerconfigservice.Result{Error: "player config service is unavailable"}
		}
		return paths.OpenAt(ctx, path)
	})
}

// runPlayerConfigCommand loads a configuration with load under the
// player-configuration precondition, links it to the open session, and
// installs its roster.
func (app *App) runPlayerConfigCommand(
	operation string,
	load func(PlayerConfigService, context.Context) playerconfigservice.Result,
) (result PlayerConfigCommandResult) {
	defer func() {
		app.recordOperation(operation, operationOutcome(result.OK, result.Canceled), nil)
	}()
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	return app.runPlayerConfigCommandLocked(load)
}

// runPlayerConfigPathCommand runs a player-configuration command for an
// explicit path, which no Overseer dialog waits for, and announces the
// session's new link to the Overseer window (FR-026). It refuses the
// command, as runSessionPathCommand does, unless expectedAuthoringRevision
// is current when the lock is taken, so the command never relinks a session
// the GM opened or changed while it waited (FR-036), and when ctx, the
// caller's request, ended while it waited (FR-007).
func (app *App) runPlayerConfigPathCommand(
	ctx context.Context,
	operation string,
	expectedAuthoringRevision uint64,
	load func(PlayerConfigService, context.Context) playerconfigservice.Result,
) (result PlayerConfigCommandResult) {
	defer func() {
		app.recordOperation(operation, operationOutcome(result.OK, result.Canceled), nil)
	}()
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	switch {
	case ctx.Err() != nil:
		return app.playerConfigFailure(requestEnded, false)
	case app.currentAuthoringRevision() != expectedAuthoringRevision:
		return app.playerConfigFailure(pathCommandStale, false)
	}
	result = app.runPlayerConfigCommandLocked(load)
	if result.OK {
		app.announceSessionDocument(SessionDocumentChange{})
	}
	return result
}

// runPlayerConfigCommandLocked is runPlayerConfigCommand for a caller that
// holds coordinationCommandMu.
func (app *App) runPlayerConfigCommandLocked(
	load func(PlayerConfigService, context.Context) playerconfigservice.Result,
) PlayerConfigCommandResult {
	if app.deps.PlayerConfigs == nil {
		return app.playerConfigFailure("player config service is unavailable", false)
	}
	if failure := app.playerConfigChangePrecondition(); failure != nil {
		return *failure
	}
	endDocumentCommand := app.startDocumentCommand()
	defer endDocumentCommand()
	return app.installPlayerConfig(load(app.deps.PlayerConfigs, app.contextSnapshot()), true)
}

func (app *App) playerConfigChangePrecondition() *PlayerConfigCommandResult {
	sessions, ok := app.deps.Sessions.(sessionPlayerConfigCommands)
	if !ok {
		result := app.playerConfigFailure("session service cannot associate player configs", false)
		return &result
	}
	active := sessions.Snapshot()
	if active.Path == "" || active.Session == nil {
		result := app.playerConfigFailure("there is no active session", false)
		return &result
	}
	if app.broadcastActive() {
		result := app.playerConfigFailure(playerConfigChangeDuringBroadcast, false)
		return &result
	}
	return nil
}

// broadcastActive reports whether the published coordination state has a
// running broadcast.
func (app *App) broadcastActive() bool {
	app.mu.RLock()
	defer app.mu.RUnlock()
	return app.coordinationState != nil && app.coordinationState.Broadcast != nil
}

func (app *App) installPlayerConfig(result playerconfigservice.Result, associate bool) PlayerConfigCommandResult {
	if result.Canceled {
		return app.playerConfigFailure("", true)
	}
	if !result.OK || result.Config == nil || result.FilePath == "" {
		message := result.Error
		if message == "" {
			message = "player config could not be loaded"
		}
		return app.playerConfigFailure(message, false)
	}
	coordination, ok := app.deps.Coordination.(coordinationPlayerConfigService)
	if !ok {
		return app.playerConfigFailure("coordination service cannot install player configs", false)
	}
	var associatedSession *domain.Session
	if associate {
		sessions, ok := app.deps.Sessions.(sessionPlayerConfigCommands)
		if !ok {
			return app.playerConfigFailure("session service cannot associate player configs", false)
		}
		associated := sessions.AssociatePlayerConfig(app.contextSnapshot(), result.FilePath)
		if !associated.OK {
			message := associated.Error
			if message == "" {
				message = "player config association could not be saved"
			}
			return app.playerConfigFailure(message, associated.Canceled)
		}
		associatedSession = associated.Session
	} else if sessions, ok := app.deps.Sessions.(sessionPlayerConfigCommands); ok {
		associatedSession = sessions.Snapshot().Session
	}
	handle := domain.PlayerConfigHandle{
		Path:          result.FilePath,
		Version:       result.Config.Version,
		Name:          result.Config.Name,
		ContentDigest: result.ContentDigest,
	}
	state, err := coordination.InstallPlayerConfig(handle, result.Config.Roster)
	if err != nil {
		return app.playerConfigFailure(err.Error(), false)
	}
	app.publishCoordinationState(state)
	return routePlayerConfigResult(PlayerConfigCommandResult{
		OK:      true,
		Config:  &domain.PlayerConfigMetadata{Status: "loaded", FilePath: handle.Path, Version: handle.Version, Name: handle.Name},
		Session: associatedSession,
		State:   domain.CloneMasterCoordinationState(state),
	})
}

func (app *App) playerConfigFailure(message string, canceled bool) PlayerConfigCommandResult {
	app.mu.RLock()
	state := domain.CloneMasterCoordinationState(app.coordinationState)
	app.mu.RUnlock()
	return routePlayerConfigResult(PlayerConfigCommandResult{Canceled: canceled, Error: message, State: state})
}

func (app *App) resetPlayerConfigForSession(result sessionservice.SessionResult) {
	if !result.OK {
		return
	}
	coordination, ok := app.deps.Coordination.(coordinationPlayerConfigService)
	if !ok {
		return
	}
	state, err := coordination.ClearPlayerConfig()
	if err == nil && state != nil {
		app.publishCoordinationState(state)
	}
}

// AddCharacter validates the complete trusted player profile before entering
// the coordinator and publishes only its detached authoritative projection.
func (app *App) AddCharacter(payload CharacterCreatePayload) CoordinationCommandResult {
	if err := domain.ValidateCharacterIntelligence(payload.Intelligence); err != nil {
		return app.coordinationFailure(err.Error())
	}
	payload = routeAddCharacterRequest(payload)
	name, err := domain.ValidateCharacterName(payload.Name)
	if err != nil {
		return app.coordinationFailure(err.Error())
	}
	if payload.HackerPerkAvailable == nil {
		return app.coordinationFailure("character Hacker perk availability is required")
	}
	if app.deps.Coordination == nil {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, err := app.deps.Coordination.AddCharacter(domain.CharacterCreatePayload{
		Name:                name,
		Intelligence:        payload.Intelligence,
		HackerPerkAvailable: *payload.HackerPerkAvailable,
		ExpectedRevision:    payload.ExpectedRevision,
	})
	return app.completeCoordinationCommand(state, err, "character could not be added")
}

// UpdateCharacter validates a complete trusted player profile before entering
// the coordinator transaction.
func (app *App) UpdateCharacter(payload CharacterUpdatePayload) CoordinationCommandResult {
	if err := domain.ValidateCharacterIntelligence(payload.Intelligence); err != nil {
		return app.coordinationFailure(err.Error())
	}
	payload = routeUpdateCharacterRequest(payload)
	if strings.TrimSpace(string(payload.CharacterID)) == "" {
		return app.coordinationFailure("character ID must not be blank")
	}
	name, err := domain.ValidateCharacterName(payload.Name)
	if err != nil {
		return app.coordinationFailure(err.Error())
	}
	if payload.HackerPerkAvailable == nil {
		return app.coordinationFailure("character Hacker perk availability is required")
	}
	coordination, ok := app.deps.Coordination.(coordinationCorrectionService)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, commandErr := coordination.UpdateCharacter(domain.CharacterUpdatePayload{
		CharacterID:         payload.CharacterID,
		Name:                name,
		Intelligence:        payload.Intelligence,
		HackerPerkAvailable: *payload.HackerPerkAvailable,
		ExpectedRevision:    payload.ExpectedRevision,
	})
	return app.completeCoordinationCommand(state, commandErr, "character could not be updated")
}

// DeleteCharacter removes only an existing unclaimed roster identity.
func (app *App) DeleteCharacter(payload CharacterDeletePayload) CoordinationCommandResult {
	payload = routeDeleteCharacterRequest(payload)
	if strings.TrimSpace(string(payload.CharacterID)) == "" {
		return app.coordinationFailure("character ID must not be blank")
	}
	coordination, ok := app.deps.Coordination.(coordinationCorrectionService)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, err := coordination.DeleteCharacter(domain.CharacterDeletePayload{
		CharacterID:      payload.CharacterID,
		ExpectedRevision: payload.ExpectedRevision,
	})
	return app.completeCoordinationCommand(state, err, "character could not be deleted")
}

// RenameLogicalSession validates and trims the private fallback label without
// exposing it to durable session persistence.
func (app *App) RenameLogicalSession(payload LogicalSessionRenamePayload) CoordinationCommandResult {
	payload = routeRenameLogicalSessionRequest(payload)
	if strings.TrimSpace(string(payload.SessionID)) == "" {
		return app.coordinationFailure("session ID must not be blank")
	}
	fallbackName, err := controlservice.FallbackName(payload.FallbackName)
	if err != nil {
		return app.coordinationFailure(err.Error())
	}
	coordination, ok := app.deps.Coordination.(coordinationCorrectionService)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, commandErr := coordination.RenameLogicalSession(payload.SessionID, fallbackName)
	return app.completeCoordinationCommand(state, commandErr, "logical session could not be renamed")
}

// AssignCharacter installs one authoritative current-broadcast claim.
func (app *App) AssignCharacter(payload AssignmentPayload) CoordinationCommandResult {
	payload = routeAssignCharacterRequest(payload)
	if strings.TrimSpace(string(payload.SessionID)) == "" {
		return app.coordinationFailure("session ID must not be blank")
	}
	if strings.TrimSpace(string(payload.CharacterID)) == "" {
		return app.coordinationFailure("character ID must not be blank")
	}
	coordination, ok := app.deps.Coordination.(coordinationCorrectionService)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, err := coordination.AssignCharacter(payload.SessionID, payload.CharacterID)
	return app.completeCoordinationCommand(state, err, "character could not be assigned")
}

// ReleaseCharacter removes one claim and leaves controller selection to an
// explicit trusted command.
func (app *App) ReleaseCharacter(sessionID string) CoordinationCommandResult {
	sessionID = routeReleaseCharacterRequest(sessionID)
	if strings.TrimSpace(sessionID) == "" {
		return app.coordinationFailure("session ID must not be blank")
	}
	coordination, ok := app.deps.Coordination.(coordinationCorrectionService)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, err := coordination.ReleaseCharacter(domain.LogicalSessionID(sessionID))
	return app.completeCoordinationCommand(state, err, "character could not be released")
}

// MoveCharacter transfers a stable roster identity to one unassigned logical
// session in the coordinator's single authoritative order.
func (app *App) MoveCharacter(payload MoveCharacterPayload) CoordinationCommandResult {
	payload = routeMoveCharacterRequest(payload)
	if strings.TrimSpace(string(payload.CharacterID)) == "" {
		return app.coordinationFailure("character ID must not be blank")
	}
	if strings.TrimSpace(string(payload.ToSessionID)) == "" {
		return app.coordinationFailure("destination session ID must not be blank")
	}
	coordination, ok := app.deps.Coordination.(coordinationCorrectionService)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, err := coordination.MoveCharacter(payload.CharacterID, payload.ToSessionID)
	return app.completeCoordinationCommand(state, err, "character could not be moved")
}

// SetActiveController atomically designates one connected assigned logical
// session as the sole controller for the current broadcast.
func (app *App) SetActiveController(sessionID string) CoordinationCommandResult {
	sessionID = routeSetActiveControllerRequest(sessionID)
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return app.coordinationFailure("session ID must not be blank")
	}
	coordination, ok := app.deps.Coordination.(coordinationControllerService)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, err := coordination.SetActiveController(domain.LogicalSessionID(sessionID))
	return app.completeCoordinationCommand(state, err, "active controller could not be changed")
}

// StartBroadcast creates a fresh broadcast epoch through the coordinator.
func (app *App) StartBroadcast() CoordinationCommandResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	return app.startBroadcastLocked()
}

// startBroadcastLocked is StartBroadcast for a caller that holds
// coordinationCommandMu.
func (app *App) startBroadcastLocked() (result CoordinationCommandResult) {
	defer func() {
		app.recordOperation("broadcast.start", operationOutcome(result.OK, false), nil)
	}()
	if app.deps.Coordination == nil {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, err := app.deps.Coordination.StartBroadcast()
	if err != nil {
		return app.coordinationFailure(err.Error())
	}
	if state == nil {
		return app.coordinationFailure("broadcast could not be started")
	}
	app.publishCoordinationState(state)
	return routeCoordinationResult(CoordinationCommandResult{OK: true, State: domain.CloneMasterCoordinationState(state)})
}

// EndBroadcast ends only the process-local broadcast epoch. Authored durable
// terminals and the active session document remain outside this boundary.
func (app *App) EndBroadcast() (result CoordinationCommandResult) {
	defer func() {
		app.recordOperation("broadcast.end", operationOutcome(result.OK, false), nil)
	}()
	coordination, ok := app.deps.Coordination.(coordinationBroadcastLifecycleService)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, err := coordination.EndBroadcast()
	return app.completeCoordinationCommand(state, err, "broadcast could not be ended")
}

// RequestTerminalActivation validates and normalizes authored content before
// asking the coordinator to atomically select the broadcast-wide terminal.
// It holds coordinationCommandMu, so a change Claude decided on the terminal
// players saw applies before or after it, never across it.
func (app *App) RequestTerminalActivation(payload LiveTerminalPayload) TerminalSwitchCommandResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	return app.requestTerminalActivationLocked(payload)
}

// requestTerminalActivationLocked is RequestTerminalActivation for a caller
// that holds coordinationCommandMu.
func (app *App) requestTerminalActivationLocked(payload LiveTerminalPayload) TerminalSwitchCommandResult {
	payload.TerminalID = strings.TrimSpace(payload.TerminalID)
	payload.TerminalName = strings.TrimSpace(payload.TerminalName)
	if err := app.validateLiveTerminal(payload.TerminalID, payload.TerminalName, payload.Tree, payload.HackLevel, payload.IntroText); err != nil {
		return app.terminalSwitchFailure(err.Error(), nil)
	}
	payload, err := routeTerminalActivationRequest(payload, false)
	if err != nil {
		return app.terminalSwitchFailure("terminal request could not be represented by the private contract", nil)
	}
	coordination, ok := app.deps.Coordination.(coordinationTerminalService)
	if !ok {
		return app.terminalSwitchFailure("coordination service is unavailable", nil)
	}
	target := domain.TerminalTarget{
		TerminalID: payload.TerminalID, TerminalName: payload.TerminalName,
		Tree: payload.Tree, HackLevel: payload.HackLevel, IntroText: payload.IntroText,
		CommandStates: app.canonicalCommandStates(payload.TerminalID),
	}
	state, err := coordination.RequestTerminalActivation(target)
	return app.completeTerminalSwitchRequest(state, err, "activated", "terminal could not be activated")
}

// RequestTerminalClear clears only the active terminal selection. The
// broadcast, assignments, identities, and controller remain authoritative.
// It holds coordinationCommandMu, as RequestTerminalActivation does.
func (app *App) RequestTerminalClear() TerminalSwitchCommandResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	return app.requestTerminalClearLocked()
}

// requestTerminalClearLocked is RequestTerminalClear for a caller that holds
// coordinationCommandMu.
func (app *App) requestTerminalClearLocked() TerminalSwitchCommandResult {
	coordination, ok := app.deps.Coordination.(coordinationTerminalService)
	if !ok {
		return app.terminalSwitchFailure("coordination service is unavailable", nil)
	}
	state, err := coordination.RequestTerminalClear()
	return app.completeTerminalSwitchRequest(state, err, "cleared", "active terminal could not be cleared")
}

// ResolveTerminalSwitch validates the opaque decision payload and lets the
// coordinator re-evaluate the latest private source state before committing.
func (app *App) ResolveTerminalSwitch(payload TerminalSwitchDecisionPayload) TerminalSwitchCommandResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	return app.resolveTerminalSwitchLocked(payload)
}

// resolveTerminalSwitchLocked is ResolveTerminalSwitch for a caller that
// holds coordinationCommandMu.
func (app *App) resolveTerminalSwitchLocked(payload TerminalSwitchDecisionPayload) TerminalSwitchCommandResult {
	if payload.SwitchID == "" {
		return app.terminalSwitchFailure("switch ID must not be blank", nil)
	}
	if payload.Decision != domain.TerminalSwitchPreserve && payload.Decision != domain.TerminalSwitchDiscard && payload.Decision != domain.TerminalSwitchCancel {
		return app.terminalSwitchFailure("terminal switch decision must be preserve, discard, or cancel", nil)
	}
	payload, err := routeTerminalSwitchDecisionRequest(payload)
	if err != nil {
		return app.terminalSwitchFailure("terminal switch decision could not be represented by the private contract", nil)
	}
	coordination, ok := app.deps.Coordination.(coordinationTerminalDecisionService)
	if !ok {
		return app.terminalSwitchFailure("coordination service is unavailable", nil)
	}
	app.mu.RLock()
	pending := domain.CloneMasterCoordinationState(app.coordinationState)
	app.mu.RUnlock()
	status := "activated"
	if payload.Decision == domain.TerminalSwitchCancel {
		status = "cancelled"
	} else if pending != nil && pending.PendingSwitch != nil && pending.PendingSwitch.SwitchID == payload.SwitchID && pending.PendingSwitch.TargetTerminalID == nil {
		status = "cleared"
	}
	state, err := coordination.ResolveTerminalSwitch(payload.SwitchID, payload.Decision)
	return app.completeTerminalSwitchCommand(state, err, status, "terminal switch could not be resolved")
}

// ResolveCommandExecution approves or rejects the exact current private
// request. A durable session event is emitted only after approve has reached
// the session store and returned a changed canonical document.
func (app *App) ResolveCommandExecution(payload CommandExecutionDecisionPayload) ResolveCommandExecutionResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	return app.resolveCommandExecutionLocked(payload)
}

// resolveCommandExecutionLocked is ResolveCommandExecution for a caller that
// holds coordinationCommandMu.
func (app *App) resolveCommandExecutionLocked(payload CommandExecutionDecisionPayload) ResolveCommandExecutionResult {
	payload.RequestID = strings.TrimSpace(payload.RequestID)
	if payload.RequestID == "" {
		return app.commandExecutionFailure("command execution request ID must not be blank", nil)
	}
	if payload.Decision != domain.CommandExecutionApprove && payload.Decision != domain.CommandExecutionReject {
		return app.commandExecutionFailure("command execution decision must be approve or reject", nil)
	}
	routed, err := routeCommandExecutionDecisionRequest(payload)
	if err != nil {
		return app.commandExecutionFailure("command execution decision could not be represented by the private contract", nil)
	}
	coordination, ok := app.deps.Coordination.(coordinationCommandExecutionService)
	if !ok {
		return app.commandExecutionFailure("coordination service is unavailable", nil)
	}

	state, mutation, facilityResult, err := coordination.ResolveCommandExecution(app.contextSnapshot(), routed.RequestID, routed.Decision)
	if state != nil {
		app.publishCoordinationStateIfNewer(state)
	}
	if facilityResult != nil {
		if facilityResult.OK && facilityResult.Changed && facilityResult.Session != nil {
			canonical := domain.CloneSession(*facilityResult.Session)
			app.acceptSessionStateRevision(facilityResult.SessionRevision)
			app.publishSessionState(SessionStateEvent{Revision: facilityResult.SessionRevision, Session: &canonical})
		}
		return routeResolveCommandExecutionResult(ResolveCommandExecutionResult{
			OK:             true,
			State:          domain.CloneMasterCoordinationState(state),
			FacilityResult: facilityResult,
		})
	}
	if err != nil {
		return app.commandExecutionFailure(commandExecutionMasterError(err), state)
	}
	if state == nil {
		return app.commandExecutionFailure("command execution could not be resolved", nil)
	}

	if mutation != nil {
		app.acceptSessionStateRevision(mutation.Revision)
		if mutation.Changed {
			session := mutation.Session
			app.publishSessionState(SessionStateEvent{Revision: mutation.Revision, Session: &session})
		}
	}
	return routeResolveCommandExecutionResult(ResolveCommandExecutionResult{
		OK: true, State: domain.CloneMasterCoordinationState(state),
	})
}

// ResolveTerminalNavigation validates and routes an exact private enum/request
// pair, then accepts only a newer coordination revision from the coordinator.
func (app *App) ResolveTerminalNavigation(payload TerminalNavigationDecisionPayload) ResolveTerminalNavigationResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	return app.resolveTerminalNavigationLocked(payload)
}

// resolveTerminalNavigationLocked is ResolveTerminalNavigation for a caller
// that holds coordinationCommandMu.
func (app *App) resolveTerminalNavigationLocked(payload TerminalNavigationDecisionPayload) ResolveTerminalNavigationResult {
	payload.RequestID = strings.TrimSpace(payload.RequestID)
	if payload.RequestID == "" {
		return app.terminalNavigationFailure("terminal navigation request ID must not be blank", nil)
	}
	if payload.Decision != domain.TerminalNavigationApprove && payload.Decision != domain.TerminalNavigationReject {
		return app.terminalNavigationFailure("terminal navigation decision must be approve or reject", nil)
	}
	routed, err := routeTerminalNavigationDecisionRequest(payload)
	if err != nil {
		return app.terminalNavigationFailure("terminal navigation decision could not be represented by the private contract", nil)
	}
	coordination, ok := app.deps.Coordination.(coordinationTerminalNavigationService)
	if !ok {
		return app.terminalNavigationFailure("coordination service is unavailable", nil)
	}
	state, err := coordination.ResolveTerminalNavigation(routed.RequestID, routed.Decision)
	if state != nil {
		app.publishCoordinationStateIfNewer(state)
	}
	if err != nil {
		return app.terminalNavigationFailure("terminal navigation request is no longer valid", state)
	}
	if state == nil {
		return app.terminalNavigationFailure("terminal navigation could not be resolved", nil)
	}
	return routeResolveTerminalNavigationResult(ResolveTerminalNavigationResult{OK: true, State: domain.CloneMasterCoordinationState(state)})
}

func (app *App) terminalNavigationFailure(message string, state *domain.MasterCoordinationState) ResolveTerminalNavigationResult {
	if state == nil {
		app.mu.RLock()
		state = domain.CloneMasterCoordinationState(app.coordinationState)
		app.mu.RUnlock()
	}
	return routeResolveTerminalNavigationResult(ResolveTerminalNavigationResult{Error: message, State: domain.CloneMasterCoordinationState(state)})
}

func (app *App) publishCoordinationStateIfNewer(state *domain.MasterCoordinationState) {
	if state == nil {
		return
	}
	clone := domain.CloneMasterCoordinationState(state)
	app.mu.Lock()
	if app.coordinationState != nil && clone.Revision <= app.coordinationState.Revision {
		app.mu.Unlock()
		return
	}
	app.coordinationState = clone
	app.mu.Unlock()
	if app.deps.Events != nil {
		app.emitEvent(coordinationStateEvent, routeCoordinationEvent(domain.CloneMasterCoordinationState(clone)))
	}
	app.notifyAgentState()
}

func (app *App) commandExecutionFailure(message string, state *domain.MasterCoordinationState) ResolveCommandExecutionResult {
	if state == nil {
		app.mu.RLock()
		state = domain.CloneMasterCoordinationState(app.coordinationState)
		app.mu.RUnlock()
	}
	return routeResolveCommandExecutionResult(ResolveCommandExecutionResult{
		Error: message, State: domain.CloneMasterCoordinationState(state),
	})
}

func commandExecutionMasterError(err error) string {
	switch {
	case errors.Is(err, controlservice.ErrCommandExecutionStale):
		return "command execution request is no longer pending"
	case errors.Is(err, controlservice.ErrCommandExecutionPersistence):
		return "command execution could not be persisted"
	default:
		return "command execution could not be resolved"
	}
}

// ResetFailedHack validates the latest authored terminal payload at the
// trusted desktop edge, then asks the coordinator to replace only the failed
// active puzzle. Player transports never receive this command surface.
func (app *App) ResetFailedHack(payload LiveTerminalPayload) CoordinationCommandResult {
	return app.resetFailedHack(payload, nil)
}

// resetFailedHack is the reset behind ResetFailedHack. A non-nil expected is
// the active terminal and puzzle the reset was decided on; the reset is then
// refused with controlservice.ErrHackStale when they changed meanwhile, for
// example when the players locked out a newer puzzle.
func (app *App) resetFailedHack(payload LiveTerminalPayload, expected *controlservice.PuzzleExpectation) CoordinationCommandResult {
	payload.TerminalID = strings.TrimSpace(payload.TerminalID)
	payload.TerminalName = strings.TrimSpace(payload.TerminalName)
	if err := app.validateLiveTerminal(payload.TerminalID, payload.TerminalName, payload.Tree, payload.HackLevel, payload.IntroText); err != nil {
		return app.coordinationFailure(err.Error())
	}
	payload, err := routeTerminalActivationRequest(payload, true)
	if err != nil {
		return app.coordinationFailure("failed hacking reset could not be represented by the private contract")
	}
	coordination, ok := app.deps.Coordination.(coordinationTerminalService)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	target := domain.TerminalTarget{
		TerminalID: payload.TerminalID, TerminalName: payload.TerminalName,
		Tree: payload.Tree, HackLevel: payload.HackLevel, IntroText: payload.IntroText,
		CommandStates: app.canonicalCommandStates(payload.TerminalID),
	}
	if expected == nil {
		state, err := coordination.ResetFailedHack(target)
		return app.completeCoordinationCommand(state, err, "failed hacking puzzle could not be reset")
	}
	expectedHack, ok := app.deps.Coordination.(coordinatedExpectedHack)
	if !ok {
		return app.coordinationFailure("coordination service is unavailable")
	}
	state, err := expectedHack.ResetExpectedFailedHack(target, *expected)
	return app.completeCoordinationCommand(state, err, "failed hacking puzzle could not be reset")
}

// ResetCommandState removes one durable execution snapshot. Successful
// no-ops return the canonical document without publishing a new revision.
func (app *App) ResetCommandState(payload ResetCommandStatePayload) SessionStateResult {
	return app.resetCommandState(app.contextSnapshot(), payload, anyDocument)
}

// resetCommandState is the reset behind ResetCommandState. A copy of the
// session holds the same command states, so a reset decided on a document
// other than expectedDocument is refused with pathCommandStale (see
// documentStillOpen), and one whose request ctx ended while it waited for
// coordinationCommandMu with requestEnded.
func (app *App) resetCommandState(ctx context.Context, payload ResetCommandStatePayload, expectedDocument uint64) SessionStateResult {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	if ctx.Err() != nil {
		return routeSessionStateResult(SessionStateResult{Error: requestEnded})
	}

	payload.TerminalID = strings.TrimSpace(payload.TerminalID)
	payload.CommandID = strings.TrimSpace(payload.CommandID)
	if payload.TerminalID == "" {
		return routeSessionStateResult(SessionStateResult{Error: "terminal ID must not be blank"})
	}
	if payload.CommandID == "" {
		return routeSessionStateResult(SessionStateResult{Error: "command ID must not be blank"})
	}
	if !app.documentStillOpen(expectedDocument) {
		return routeSessionStateResult(SessionStateResult{Error: pathCommandStale})
	}
	payload = routeResetCommandStateRequest(payload)
	if coordination, ok := app.deps.Coordination.(coordinationCommandStateResetService); ok {
		state, mutation, err := coordination.ResetCommandState(
			app.contextSnapshot(), payload.TerminalID, payload.CommandID,
		)
		if !errors.Is(err, controlservice.ErrCommandStateStorageUnavailable) {
			return app.completeCoordinatedCommandStateReset(state, mutation, err)
		}
	}
	commands, ok := app.deps.Sessions.(sessionCommandStateCommands)
	if !ok {
		return routeSessionStateResult(SessionStateResult{Error: "coordination service is unavailable"})
	}
	result := commands.ResetCommandState(app.contextSnapshot(), payload.TerminalID, payload.CommandID)
	return app.completeCommandStateReset(payload.TerminalID, result)
}

func (app *App) completeCoordinatedCommandStateReset(
	state *domain.MasterCoordinationState,
	mutation *controlservice.CommandStateMutation,
	err error,
) SessionStateResult {
	if state != nil {
		app.publishCoordinationStateIfNewer(state)
	}
	if err != nil {
		return routeSessionStateResult(SessionStateResult{Error: err.Error()})
	}
	if mutation == nil {
		return routeSessionStateResult(SessionStateResult{Error: "command state reset returned no session"})
	}

	canonical := domain.CloneSession(mutation.Session)
	app.acceptSessionStateRevision(mutation.Revision)
	if mutation.Changed {
		app.publishSessionState(SessionStateEvent{Revision: mutation.Revision, Session: &canonical})
	}
	return routeSessionStateResult(SessionStateResult{
		OK: true, Revision: mutation.Revision, Session: sessionPointerForApp(canonical),
	})
}

func (app *App) completeCommandStateReset(terminalID string, result sessionservice.CommandStateResult) SessionStateResult {
	if !result.OK {
		message := result.Error
		if message == "" {
			message = "command state could not be reset"
		}
		return routeSessionStateResult(SessionStateResult{Error: message, Revision: result.Revision})
	}
	if result.Session == nil {
		return routeSessionStateResult(SessionStateResult{Error: "command state reset returned no session", Revision: result.Revision})
	}

	native := SessionStateResult{OK: true, Revision: result.Revision, Session: result.Session}
	app.acceptSessionStateRevision(result.Revision)
	if !result.Changed {
		return routeSessionStateResult(native)
	}

	refreshError := ""
	terminal := terminalForSessionState(result.Session, terminalID)
	if terminal == nil {
		refreshError = "reset terminal is missing from the canonical session"
	} else if app.isActiveTerminal(terminalID) {
		if coordination, ok := app.deps.Coordination.(coordinationTerminalCanonicalRefreshService); ok {
			state, err := coordination.RefreshActiveTerminal(domain.TerminalTarget{
				TerminalID: terminal.ID, TerminalName: terminal.Name, Tree: terminal.Root,
				CommandStates: cloneCommandExecutionStates(terminal.CommandStates),
				HackLevel:     terminal.HackLevel, IntroText: terminal.IntroText,
			})
			if err != nil || state == nil {
				refreshError = "active terminal could not be refreshed"
			} else {
				app.publishCoordinationState(state)
			}
		} else {
			refreshError = "coordination service is unavailable"
		}
	}

	routed := routeSessionStateResult(native)
	app.publishSessionState(SessionStateEvent{Revision: routed.Revision, Session: routed.Session})
	if refreshError != "" {
		return routeSessionStateResult(SessionStateResult{Error: refreshError, Revision: routed.Revision, Session: routed.Session})
	}
	return routed
}

func (app *App) canonicalCommandStates(terminalID string) map[string]domain.CommandExecutionState {
	sessions, ok := app.deps.Sessions.(sessionCommands)
	if !ok {
		return nil
	}
	terminal := terminalForSessionState(sessions.Snapshot().Session, terminalID)
	if terminal == nil {
		return nil
	}
	return cloneCommandExecutionStates(terminal.CommandStates)
}

func cloneCommandExecutionStates(states map[string]domain.CommandExecutionState) map[string]domain.CommandExecutionState {
	return domain.CloneCommandExecutionStates(states)
}

func terminalForSessionState(session *domain.Session, terminalID string) *domain.Terminal {
	if session == nil {
		return nil
	}
	for index := range session.Terminals {
		if session.Terminals[index].ID == terminalID {
			return &session.Terminals[index]
		}
	}
	return nil
}

func (app *App) isActiveTerminal(terminalID string) bool {
	app.mu.RLock()
	defer app.mu.RUnlock()
	return app.coordinationState != nil &&
		app.coordinationState.Broadcast != nil &&
		app.coordinationState.Broadcast.ActiveTerminalID != nil &&
		*app.coordinationState.Broadcast.ActiveTerminalID == terminalID
}

func (app *App) acceptSessionStateRevision(revision uint64) {
	app.mu.Lock()
	if revision > app.requestedRevision {
		app.requestedRevision = revision
	}
	if revision > app.savedRevision {
		app.savedRevision = revision
	}
	app.saveState = string(sessionservice.SaveStateSaved)
	app.mu.Unlock()
}

func (app *App) resetSessionStateOrdering() {
	app.mu.Lock()
	app.publishedSessionRevision = 0
	app.mu.Unlock()
}

func (app *App) publishSessionState(event SessionStateEvent) {
	if event.Revision == 0 || event.Session == nil {
		return
	}
	app.mu.Lock()
	if event.Revision <= app.publishedSessionRevision {
		app.mu.Unlock()
		return
	}
	app.publishedSessionRevision = event.Revision
	app.mu.Unlock()
	if app.deps.Events != nil {
		app.emitEvent(sessionStateEvent, routeSessionStateEvent(event))
	}
	app.notifyAgentState()
}

// announceSessionDocument tells the Overseer window about the session or
// player configuration a path command opened, created, or linked. No
// Overseer dialog waits for that result, so the window learns it from
// session-state and installs it as the result of its own command (FR-026).
// change is completed with the session's file, when it was opened, and its
// authoring revision. The caller holds coordinationCommandMu, so the
// announcement precedes every later event of the session.
func (app *App) announceSessionDocument(change SessionDocumentChange) {
	sessions, ok := app.deps.Sessions.(sessionSnapshotService)
	if !ok {
		return
	}
	active := sessions.Snapshot()
	if active.Session == nil {
		return
	}
	change.AuthoringRevision = active.AuthoringRevision
	if change.Opened {
		change.FilePath = active.Path
	}
	// An opened session's first revision is 0, which publishSessionState
	// never publishes, so the announcement takes its own path while keeping
	// the published ordering.
	app.mu.Lock()
	app.publishedSessionRevision = max(app.publishedSessionRevision, active.SavedRevision)
	app.mu.Unlock()
	app.emitEvent(sessionStateEvent, routeSessionStateEvent(SessionStateEvent{
		Revision: active.SavedRevision, Session: active.Session, DocumentChange: &change,
	}))
	app.notifyAgentState()
}

// notifyAgentState tells the agent about an accepted session or coordination
// state. Callers must not hold app.mu.
func (app *App) notifyAgentState() {
	if app.deps.AgentStateObserver != nil {
		app.deps.AgentStateObserver.observeAgentState()
	}
}

// ForceHackSuccess completes an eligible puzzle and publishes the sanitized
// result.
func (app *App) ForceHackSuccess() CommandResult {
	return app.forceHackSuccess(nil)
}

// forceHackSuccess is the completion behind ForceHackSuccess. A non-nil
// expected is the active terminal and puzzle the completion was decided on;
// the completion is then refused with controlservice.ErrHackStale when they
// changed meanwhile, for example when the GM showed another terminal.
func (app *App) forceHackSuccess(expected *controlservice.PuzzleExpectation) CommandResult {
	if expected != nil {
		coordination, ok := app.deps.Coordination.(coordinatedExpectedHack)
		if !ok {
			return commandFailure("coordination service is unavailable")
		}
		state, err := coordination.ForceExpectedHackSuccess(*expected)
		if err != nil {
			return commandFailure(err.Error())
		}
		app.updateHackState(state)
		return routeCommandResult(CommandResult{OK: true})
	}
	if coordination, ok := app.deps.Coordination.(coordinatedHackSuccess); ok {
		state, accepted := coordination.ForceHackSuccess()
		if !accepted {
			return commandFailure("no active hacking puzzle")
		}
		app.updateHackState(state)
		return routeCommandResult(CommandResult{OK: true})
	}

	// Compatibility for partial compositions that predate the coordinator's
	// trusted operation. Production injects the ordered coordinator path.
	if app.deps.Live == nil {
		return commandFailure("live service is unavailable")
	}
	state, ok := app.deps.Live.ForceHackSuccess()
	if !ok {
		return commandFailure("no active hacking puzzle")
	}
	if publisher, ok := app.deps.Player.(playerPublisher); ok {
		publisher.PublishHack()
	}
	app.updateHackState(state)
	return routeCommandResult(CommandResult{OK: true})
}

// OpenURL validates immediately before crossing the system-browser boundary.
func (app *App) OpenURL(rawURL string) CommandResult {
	rawURL = routeOpenURLRequest(rawURL)
	parsed, err := url.ParseRequestURI(strings.TrimSpace(rawURL))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return commandFailure("external URL must be an absolute HTTP or HTTPS URL")
	}
	if app.deps.Browser == nil {
		return commandFailure("external browser is unavailable")
	}
	if err := app.deps.Browser.OpenURL(parsed.String()); err != nil {
		return commandFailure("could not open the external URL")
	}
	return routeCommandResult(CommandResult{OK: true})
}

// OpenLogLocation opens the application-owned retained-log directory. The
// frontend supplies no path and cannot use this operation as a file launcher.
func (app *App) OpenLogLocation() LogAccessResult {
	result := LogAccessResult{DirectoryPath: app.deps.LogDirectory}
	if app.deps.ActiveLogPath != nil {
		result.ActiveLogPath = app.deps.ActiveLogPath()
	}
	if app.deps.LogDirectoryOpener == nil || result.DirectoryPath == "" {
		result.Error = "The application log directory is unavailable."
		return routeLogAccessResult(result)
	}
	if err := app.deps.LogDirectoryOpener.OpenDirectory(result.DirectoryPath); err != nil {
		result.Error = "Could not open the application log directory."
		return routeLogAccessResult(result)
	}
	result.OK = true
	return routeLogAccessResult(result)
}

func (app *App) failLocked(cause error) error {
	app.mu.Lock()
	app.startupError = cause.Error()
	app.phase = "failed"
	app.mu.Unlock()
	app.cancelRuntime(cause)
	cleanupContext, cancel := app.freshShutdownContext()
	defer cancel(errApplicationCleanupComplete)
	cleanupErr := app.shutdownLocked(cleanupContext, true)
	if cleanupErr != nil {
		return errors.Join(cause, cleanupErr)
	}
	return cause
}

func (app *App) shutdownLocked(ctx context.Context, preserveFailure bool) error {
	app.mu.Lock()
	if app.stopped {
		app.mu.Unlock()
		return nil
	}
	app.phase = "stopping"
	playerStarted := app.playerStarted
	desktopReady := app.desktopReady
	sessionsOpen := app.deps.Sessions != nil && !app.sessionsClosed
	publicAccessOpen := app.deps.PublicAccess != nil && !app.publicAccessClosed
	agentAccessOpen := app.deps.AgentAccess != nil && !app.agentAccessClosed
	clearProcessState := !app.processStateCleared
	app.processStateCleared = true
	app.mu.Unlock()

	var cleanupErrors []error
	if agentAccessOpen {
		// The agent stops first, within its share of the budget, so no tool
		// call reaches a service that is already stopping. It never holds an
		// App lock that the agent's state delivery needs.
		agentContext, cancelAgent := context.WithTimeout(ctx, agentStopBudget)
		if err := app.deps.AgentAccess.Shutdown(agentContext); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("stop agent access: %w", err))
		}
		cancelAgent()
		app.mu.Lock()
		app.agentAccessClosed = true
		app.mu.Unlock()
	}
	if publicAccessOpen {
		if err := app.deps.PublicAccess.Shutdown(ctx); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("stop embedded public access: %w", err))
		} else {
			app.mu.Lock()
			app.publicAccessClosed = true
			app.mu.Unlock()
		}
	}
	if clearProcessState && app.deps.Live != nil {
		app.deps.Live.Clear()
		app.mu.Lock()
		app.hackState = nil
		app.mu.Unlock()
	}
	if clearProcessState {
		if coordination, ok := app.deps.Coordination.(coordinationShutdownService); ok {
			coordination.Shutdown()
			app.mu.Lock()
			app.coordinationState = nil
			app.mu.Unlock()
		}
	}
	if playerStarted && app.deps.Player != nil {
		if err := app.deps.Player.Stop(ctx); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("stop player server: %w", err))
		} else {
			app.mu.Lock()
			app.playerStarted = false
			app.mu.Unlock()
		}
	}
	if sessionsOpen {
		if err := app.deps.Sessions.Shutdown(ctx); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("stop session service: %w", err))
		} else {
			app.mu.Lock()
			app.sessionsClosed = true
			app.mu.Unlock()
		}
	}
	if desktopReady && app.deps.Desktop != nil {
		if err := app.deps.Desktop.Close(ctx); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("close desktop runtime: %w", err))
		} else {
			app.mu.Lock()
			app.desktopReady = false
			app.mu.Unlock()
		}
	}

	app.mu.Lock()
	remaining := app.playerStarted || app.desktopReady ||
		(app.deps.Sessions != nil && !app.sessionsClosed) ||
		(app.deps.PublicAccess != nil && !app.publicAccessClosed)
	app.stopped = !remaining
	if !remaining {
		app.serverInfo = nil
	}
	if preserveFailure {
		app.phase = "failed"
	} else if remaining {
		app.phase = "stop-failed"
	} else {
		app.phase = "stopped"
	}
	app.mu.Unlock()
	return errors.Join(cleanupErrors...)
}

func (app *App) setPhase(phase string) {
	app.mu.Lock()
	defer app.mu.Unlock()
	app.phase = phase
	app.stopped = false
}

func (app *App) freshShutdownContext() (context.Context, context.CancelCauseFunc) {
	return app.shutdownContext(app.root)
}

func (app *App) shutdownContext(parent context.Context) (context.Context, context.CancelCauseFunc) {
	timeout := app.deps.ShutdownTimeout
	if timeout <= 0 {
		timeout = wailsShutdownTimeout
	}
	return boundedCleanupContext(parent, timeout, errApplicationCleanupTimeout)
}

func boundedCleanupContext(parent context.Context, timeout time.Duration, timeoutCause error) (context.Context, context.CancelCauseFunc) {
	detached := context.WithoutCancel(parent)
	deadline := time.Now().Add(timeout)
	if parent.Err() == nil {
		if parentDeadline, ok := parent.Deadline(); ok && parentDeadline.Before(deadline) {
			deadline = parentDeadline
		}
	}
	deadlineContext, stopDeadline := context.WithDeadlineCause(detached, deadline, timeoutCause)
	ctx, cancel := context.WithCancelCause(deadlineContext)
	return ctx, func(cause error) {
		cancel(cause)
		stopDeadline()
	}
}

func (app *App) cancelRuntime(cause error) {
	app.mu.RLock()
	cancel := app.cancel
	app.mu.RUnlock()
	if cancel != nil {
		cancel(cause)
	}
}

func cloneServerInfo(info domain.ServerInfo) *domain.ServerInfo {
	clone := info
	return &clone
}

func cloneServerInfoPointer(info *domain.ServerInfo) *domain.ServerInfo {
	if info == nil {
		return nil
	}
	return cloneServerInfo(*info)
}

func (app *App) contextSnapshot() context.Context {
	app.mu.RLock()
	defer app.mu.RUnlock()
	return app.ctx
}

func (app *App) captureSessionStatus(commands sessionCommands) {
	app.captureActiveSessionStatus(commands.Snapshot())
}

func (app *App) captureActiveSessionStatus(snapshot sessionservice.ActiveSession) {
	app.mu.Lock()
	app.saveState = string(snapshot.SaveState)
	app.requestedRevision = snapshot.RequestedRevision
	app.savedRevision = snapshot.SavedRevision
	app.mu.Unlock()
}

// updateHackState is the trusted desktop projection boundary for accepted
// typed guess and pattern actions. Only the detached public projection enters
// RuntimeStatus or crosses the desktop event bridge.
//
// A player's move commits only this projection, which no coordination-state
// publication follows, so the agent learns here that the players solved or
// locked out the puzzle, and withdraws a confirmation decided on its earlier
// stage (FR-037). Moves that leave the stage, such as a guess that only spends
// an attempt or any menu navigation, change nothing the agent's guards watch
// and are not delivered. A move never starts a puzzle: the coordinator starts
// one only in a commit that shows a terminal or replaces a locked-out puzzle,
// and that commit publishes the coordination state, whose delivery carries
// the new puzzle's identity to the agent.
func (app *App) updateHackState(state *domain.PublicHackState) {
	clone := clonePublicHackState(state)
	app.mu.Lock()
	stageChanged := publicHackStage(app.hackState) != publicHackStage(clone)
	app.hackState = clone
	app.mu.Unlock()
	if app.deps.Events != nil {
		app.emitEvent(hackStateEvent, routeHackStateEvent(clonePublicHackState(clone)))
	}
	if stageChanged {
		app.notifyAgentState()
	}
}

// publicHackStage is how far state got: no puzzle, in progress, solved, or
// locked out.
func publicHackStage(state *domain.PublicHackState) string {
	switch {
	case state == nil:
		return "none"
	case state.Solved:
		return "solved"
	case state.Failed:
		return "locked-out"
	default:
		return "in-progress"
	}
}

func (app *App) updateClientCount(count int) {
	if count < 0 {
		count = 0
	}
	app.mu.Lock()
	app.clientCount = count
	app.mu.Unlock()
	if app.deps.Events != nil {
		app.emitEvent(clientCountEvent, routeClientCountEvent(count))
	}
}

func (app *App) publishCoordinationState(state *domain.MasterCoordinationState) {
	clone := domain.CloneMasterCoordinationState(state)
	app.mu.Lock()
	if clone != nil && app.coordinationState != nil && clone.Revision < app.coordinationState.Revision {
		app.mu.Unlock()
		return
	}
	app.coordinationState = clone
	app.mu.Unlock()
	if app.deps.Events != nil {
		app.emitEvent(coordinationStateEvent, routeCoordinationEvent(domain.CloneMasterCoordinationState(clone)))
	}
	if app.deps.CoordinationObserver != nil {
		app.deps.CoordinationObserver.observeCoordinationState(domain.CloneMasterCoordinationState(clone))
	}
	app.notifyAgentState()
}

func (app *App) coordinationFailure(message string) CoordinationCommandResult {
	app.mu.RLock()
	state := domain.CloneMasterCoordinationState(app.coordinationState)
	app.mu.RUnlock()
	return routeCoordinationResult(CoordinationCommandResult{Error: message, State: state})
}

func (app *App) completeCoordinationCommand(state *domain.MasterCoordinationState, err error, nilStateMessage string) CoordinationCommandResult {
	if err != nil {
		if state == nil {
			return app.coordinationFailure(err.Error())
		}
		return routeCoordinationResult(CoordinationCommandResult{Error: err.Error(), State: domain.CloneMasterCoordinationState(state)})
	}
	if state == nil {
		return app.coordinationFailure(nilStateMessage)
	}
	app.publishCoordinationState(state)
	return routeCoordinationResult(CoordinationCommandResult{OK: true, State: domain.CloneMasterCoordinationState(state)})
}

func (app *App) terminalSwitchFailure(message string, state *domain.MasterCoordinationState) TerminalSwitchCommandResult {
	if state == nil {
		app.mu.RLock()
		state = domain.CloneMasterCoordinationState(app.coordinationState)
		app.mu.RUnlock()
	}
	return routeTerminalSwitchResult(TerminalSwitchCommandResult{Error: message, State: domain.CloneMasterCoordinationState(state)})
}

func (app *App) completeTerminalSwitchCommand(state *domain.MasterCoordinationState, err error, status, nilStateMessage string) TerminalSwitchCommandResult {
	if err != nil {
		return app.terminalSwitchFailure(err.Error(), state)
	}
	if state == nil {
		return app.terminalSwitchFailure(nilStateMessage, nil)
	}
	app.publishCoordinationState(state)
	return routeTerminalSwitchResult(TerminalSwitchCommandResult{
		OK: true, Status: status, State: domain.CloneMasterCoordinationState(state),
	})
}

func (app *App) completeTerminalSwitchRequest(state *domain.MasterCoordinationState, err error, completedStatus, nilStateMessage string) TerminalSwitchCommandResult {
	if err != nil {
		return app.terminalSwitchFailure(err.Error(), state)
	}
	if state == nil {
		return app.terminalSwitchFailure(nilStateMessage, nil)
	}
	status := completedStatus
	var switchID domain.SwitchID
	if state.PendingSwitch != nil {
		status = "decision-required"
		switchID = state.PendingSwitch.SwitchID
	}
	app.publishCoordinationState(state)
	return routeTerminalSwitchResult(TerminalSwitchCommandResult{
		OK: true, Status: status, SwitchID: switchID,
		State: domain.CloneMasterCoordinationState(state),
	})
}

func (app *App) validateLiveTerminal(id, name string, tree domain.ContentNode, hackLevel int, intro string) error {
	validationTree := cloneTreeForBridgeValidation(tree)
	if sessions, ok := app.deps.Sessions.(sessionCommands); ok {
		active := sessions.Snapshot()
		if active.Session != nil {
			for index := range active.Session.Terminals {
				if active.Session.Terminals[index].ID != id {
					continue
				}
				terminal := active.Session.Terminals[index]
				terminal.Name = name
				terminal.HackLevel = hackLevel
				terminal.IntroText = intro
				terminal.Root = validationTree
				active.Session.Terminals[index] = terminal
				return domain.ValidateSession(*active.Session)
			}
			return fmt.Errorf("terminal %q is not part of the active session", id)
		}
	}
	return validateIsolatedLiveTerminal(id, name, validationTree, hackLevel, intro)
}

func validateIsolatedLiveTerminal(id, name string, tree domain.ContentNode, hackLevel int, intro string) error {
	terminal := domain.Terminal{
		ID: id, Name: name, HackLevel: hackLevel, IntroText: intro, Root: tree,
	}
	return domain.ValidateSession(domain.Session{
		Version:   1,
		Name:      "Live Terminal",
		Terminals: []domain.Terminal{terminal},
	})
}

// Wails decodes an empty authored folder as either nil or an empty slice
// depending on the JavaScript payload shape. Both represent the same empty
// folder at this bridge; durable JSON decoding remains strict about arrays.
func cloneTreeForBridgeValidation(node domain.ContentNode) domain.ContentNode {
	clone := node
	if node.Type == domain.NodeFolder && node.Children == nil {
		clone.Children = []domain.ContentNode{}
	} else {
		clone.Children = make([]domain.ContentNode, len(node.Children))
	}
	for index := range node.Children {
		clone.Children[index] = cloneTreeForBridgeValidation(node.Children[index])
	}
	return clone
}

func commandFailure(message string) CommandResult {
	return routeCommandResult(CommandResult{Error: message})
}

func clonePublicHackState(state *domain.PublicHackState) *domain.PublicHackState {
	if state == nil {
		return nil
	}
	clone := *state
	if state.Log != nil {
		clone.Log = append([]string{}, state.Log...)
	}
	clone.Patterns = append([]domain.PublicHackPattern(nil), state.Patterns...)
	clone.Columns = make([]domain.HackColumn, len(state.Columns))
	for index, column := range state.Columns {
		clone.Columns[index] = column
		clone.Columns[index].Addresses = append([]string(nil), column.Addresses...)
		clone.Columns[index].Words = append([]domain.HackWord(nil), column.Words...)
	}
	return &clone
}
