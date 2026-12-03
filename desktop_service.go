package main

import (
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
)

// desktopService is the complete generated desktop allowlist. It forwards to
// the transport-neutral core so validation, protobuf adapters, authorization,
// persistence, and redaction remain owned by existing application services.
// The core App itself is deliberately never registered with Wails.
type desktopService struct {
	core *App
}

func newDesktopService(core *App) *desktopService {
	return &desktopService{core: core}
}

func (service *desktopService) GetRuntimeStatus() RuntimeStatus {
	return service.core.GetRuntimeStatus()
}

func (service *desktopService) GetApplicationUpdateStatus() ApplicationUpdateSnapshot {
	return service.core.GetApplicationUpdateStatus()
}

func (service *desktopService) ResolveApplicationUpdateOffer(payload ApplicationUpdateOfferDecisionPayload) ApplicationUpdateCommandResult {
	return service.core.ResolveApplicationUpdateOffer(payload)
}

func (service *desktopService) ResolveApplicationUpdateRestart(payload ApplicationUpdateRestartDecisionPayload) ApplicationUpdateCommandResult {
	return service.core.ResolveApplicationUpdateRestart(payload)
}

func (service *desktopService) NewSession() sessionservice.SessionResult {
	return service.core.NewSession()
}

func (service *desktopService) OpenSession() sessionservice.SessionResult {
	return service.core.OpenSession()
}

func (service *desktopService) CopyDemo() sessionservice.SessionResult {
	return service.core.CopyDemo()
}

func (service *desktopService) ReplaceTerminalGroups(payload TerminalGroupReplacementPayload) TerminalGroupReplacementResult {
	return service.core.ReplaceTerminalGroups(payload)
}

func (service *desktopService) InspectFacilityDependencies(payload FacilityDependencyInspectionPayload) FacilityDependencyInspectionResult {
	return service.core.InspectFacilityDependencies(payload)
}

func (service *desktopService) SaveAuthoring(payload AuthoringSavePayload) domain.FacilityOperationResult {
	return service.core.SaveAuthoring(payload)
}

func (service *desktopService) ResetScene(payload SceneResetPayload) domain.FacilityOperationResult {
	return service.core.ResetScene(payload)
}

func (service *desktopService) DescribePresentation(payload PresentationPayload) PresentationResult {
	return service.core.DescribePresentation(payload)
}

func (service *desktopService) PreviewFacility(payload FacilityPreviewPayload) FacilityPreviewResult {
	return service.core.PreviewFacility(payload)
}

func (service *desktopService) ResetFacilityDevice(payload FacilityDeviceResetPayload) domain.FacilityOperationResult {
	return service.core.ResetFacilityDevice(payload)
}

func (service *desktopService) ApplyFacilityDeviceTransition(payload FacilityDeviceTransitionPayload) domain.FacilityOperationResult {
	return service.core.ApplyFacilityDeviceTransition(payload)
}

func (service *desktopService) ForceFacilityDeviceState(payload FacilityDeviceForcePayload) domain.FacilityOperationResult {
	return service.core.ForceFacilityDeviceState(payload)
}

func (service *desktopService) SetFacilityConditionActive(payload FacilityConditionActivePayload) domain.FacilityOperationResult {
	return service.core.SetFacilityConditionActive(payload)
}

func (service *desktopService) LoadReferencedPlayerConfig() PlayerConfigCommandResult {
	return service.core.LoadReferencedPlayerConfig()
}

func (service *desktopService) NewPlayerConfig() PlayerConfigCommandResult {
	return service.core.NewPlayerConfig()
}

func (service *desktopService) OpenPlayerConfig() PlayerConfigCommandResult {
	return service.core.OpenPlayerConfig()
}

func (service *desktopService) RequestTerminalActivation(payload LiveTerminalPayload) TerminalSwitchCommandResult {
	return service.core.RequestTerminalActivation(payload)
}

func (service *desktopService) RequestTerminalClear() TerminalSwitchCommandResult {
	return service.core.RequestTerminalClear()
}

func (service *desktopService) ResolveTerminalSwitch(payload TerminalSwitchDecisionPayload) TerminalSwitchCommandResult {
	return service.core.ResolveTerminalSwitch(payload)
}

func (service *desktopService) ResolveCommandExecution(payload CommandExecutionDecisionPayload) ResolveCommandExecutionResult {
	return service.core.ResolveCommandExecution(payload)
}

func (service *desktopService) ResolveTerminalNavigation(payload TerminalNavigationDecisionPayload) ResolveTerminalNavigationResult {
	return service.core.ResolveTerminalNavigation(payload)
}

func (service *desktopService) ForceHackSuccess() CommandResult {
	return service.core.ForceHackSuccess()
}

func (service *desktopService) ResetFailedHack(payload LiveTerminalPayload) CoordinationCommandResult {
	return service.core.ResetFailedHack(payload)
}

func (service *desktopService) ResetCommandState(payload ResetCommandStatePayload) SessionStateResult {
	return service.core.ResetCommandState(payload)
}

func (service *desktopService) AddCharacter(payload CharacterCreatePayload) CoordinationCommandResult {
	return service.core.AddCharacter(payload)
}

func (service *desktopService) UpdateCharacter(payload CharacterUpdatePayload) CoordinationCommandResult {
	return service.core.UpdateCharacter(payload)
}

func (service *desktopService) DeleteCharacter(payload CharacterDeletePayload) CoordinationCommandResult {
	return service.core.DeleteCharacter(payload)
}

func (service *desktopService) RenameLogicalSession(payload LogicalSessionRenamePayload) CoordinationCommandResult {
	return service.core.RenameLogicalSession(payload)
}

func (service *desktopService) AssignCharacter(payload AssignmentPayload) CoordinationCommandResult {
	return service.core.AssignCharacter(payload)
}

func (service *desktopService) ReleaseCharacter(sessionID string) CoordinationCommandResult {
	return service.core.ReleaseCharacter(sessionID)
}

func (service *desktopService) MoveCharacter(payload MoveCharacterPayload) CoordinationCommandResult {
	return service.core.MoveCharacter(payload)
}

func (service *desktopService) SetActiveController(sessionID string) CoordinationCommandResult {
	return service.core.SetActiveController(sessionID)
}

func (service *desktopService) StartBroadcast() CoordinationCommandResult {
	return service.core.StartBroadcast()
}

func (service *desktopService) EndBroadcast() CoordinationCommandResult {
	return service.core.EndBroadcast()
}

func (service *desktopService) OpenURL(rawURL string) CommandResult {
	return service.core.OpenURL(rawURL)
}

func (service *desktopService) OpenLogLocation() LogAccessResult {
	return service.core.OpenLogLocation()
}

func (service *desktopService) GetPublicAccess() PublicAccessSnapshot {
	return service.core.GetPublicAccess()
}

func (service *desktopService) CopyPublicAccessCredentials() CommandResult {
	return service.core.CopyPublicAccessCredentials()
}

func (service *desktopService) SavePublicAccessSettings(payload SavePublicAccessSettingsPayload) PublicAccessCommandResult {
	return service.core.SavePublicAccessSettings(payload)
}

func (service *desktopService) GeneratePlayerPassword(payload PublicAccessCommandPayload) GeneratedPlayerPasswordResult {
	return service.core.GeneratePlayerPassword(payload)
}

func (service *desktopService) StartPublicAccess(payload PublicAccessCommandPayload) PublicAccessCommandResult {
	return service.core.StartPublicAccess(payload)
}

func (service *desktopService) StopPublicAccess(payload PublicAccessCommandPayload) PublicAccessCommandResult {
	return service.core.StopPublicAccess(payload)
}

func (service *desktopService) GetAgentAccess() AgentAccessSnapshot {
	return service.core.GetAgentAccess()
}

func (service *desktopService) EnableAgentAccess(payload AgentAccessCommandPayload) AgentAccessCommandResult {
	return service.core.EnableAgentAccess(payload)
}

func (service *desktopService) DisableAgentAccess(payload AgentAccessCommandPayload) AgentAccessCommandResult {
	return service.core.DisableAgentAccess(payload)
}

func (service *desktopService) ReplaceAgentAccessKey(payload AgentAccessCommandPayload) AgentAccessCommandResult {
	return service.core.ReplaceAgentAccessKey(payload)
}

func (service *desktopService) DecideAgentConfirmation(payload AgentConfirmationDecisionPayload) AgentConfirmationDecisionResult {
	return service.core.DecideAgentConfirmation(payload)
}

func (service *desktopService) CheckSession() SessionCheckResult {
	return service.core.CheckSession()
}

// AgentAccessSnapshot is the native desktop form of
// fallout.terminal.agentaccess.v1.AgentAccessSnapshot: the redacted,
// secret-free agent access status of the «ПОМОЩНИК CLAUDE» panel.
type AgentAccessSnapshot struct {
	// State is "off", "waiting", "connected", or "failed".
	State string `json:"state"`
	// ErrorCategory says why access is off when State is "failed", for
	// example "address_in_use" or "secret_store_locked".
	ErrorCategory string `json:"errorCategory,omitempty"`
	// Address is the endpoint URL, for example http://127.0.0.1:3691/mcp.
	Address           string `json:"address"`
	KeyPresent        bool   `json:"keyPresent"`
	OpenConnections   uint32 `json:"openConnections"`
	LastRequestUnixMs *int64 `json:"lastRequestUnixMs,omitempty"`
	// LastClient is the self-reported client of the last request, for
	// display only.
	LastClient           string `json:"lastClient,omitempty"`
	Revision             uint64 `json:"revision"`
	WaitingConfirmations uint32 `json:"waitingConfirmations"`
}

// AgentAccessCommandPayload is the input of EnableAgentAccess,
// DisableAgentAccess, and ReplaceAgentAccessKey.
type AgentAccessCommandPayload struct {
	// ExpectedRevision is the snapshot revision the command is based on.
	ExpectedRevision uint64 `json:"expectedRevision"`
}

// AgentAccessCommandResult is the result of an agent access command.
type AgentAccessCommandResult struct {
	OK            bool                `json:"ok"`
	ErrorCategory string              `json:"errorCategory,omitempty"`
	Snapshot      AgentAccessSnapshot `json:"snapshot"`
	// ConnectionCommand is the one-time Claude Code command: present only on
	// first enable and after key replacement. The frontend shows it once and
	// never stores it.
	ConnectionCommand string `json:"connectionCommand,omitempty"`
}

// AgentConfirmationsEvent is the native desktop form of
// fallout.terminal.agentaccess.v1.AgentConfirmationsEvent: the «Claude просит
// подтвердить» cards waiting for the GM, oldest first. A newer Revision
// replaces every older event.
type AgentConfirmationsEvent struct {
	Cards    []AgentConfirmationCard `json:"cards"`
	Revision uint64                  `json:"revision"`
}

// AgentConfirmationCard is one waiting Overseer-card confirmation.
type AgentConfirmationCard struct {
	ConfirmationID string                       `json:"confirmationId"`
	Description    AgentConfirmationDescription `json:"description"`
	CreatedUnixMs  int64                        `json:"createdUnixMs"`
}

// AgentConfirmationDescription is the native form of
// fallout.terminal.agent.v1.ConfirmationDescription: the title, the headline
// followed by one line per effect, and the expiry in RFC 3339 UTC.
type AgentConfirmationDescription struct {
	Title     string   `json:"title"`
	Effects   []string `json:"effects"`
	ExpiresAt string   `json:"expiresAt"`
}

// AgentConfirmationDecisionPayload is the GM's answer on a card.
type AgentConfirmationDecisionPayload struct {
	ConfirmationID string `json:"confirmationId"`
	// Decision is "confirm" for «Подтвердить» or "decline" for «Отклонить».
	Decision string `json:"decision"`
}

// AgentConfirmationDecisionResult reports whether the answer decided the
// card. OK is false for an unknown or already ended confirmation, whose
// stored Outcome is then reported when there is one.
type AgentConfirmationDecisionResult struct {
	OK bool `json:"ok"`
	// Outcome is "confirmed", "stale", "declined", "expired", "withdrawn",
	// or empty.
	Outcome string `json:"outcome,omitempty"`
}

// SessionCheckResult is the native desktop form of
// fallout.terminal.agentaccess.v1.RunSessionCheckResult, the report
// «ПРОВЕРИТЬ СЕССИЮ» shows: the agent's check_session report of the same
// check, with problems and notes in report order. OK is false when no
// session is open, and the other fields are then empty.
type SessionCheckResult struct {
	OK bool `json:"ok"`
	// SessionRevision and AuthoringRevision identify the checked session.
	SessionRevision   uint64                  `json:"sessionRevision"`
	AuthoringRevision uint64                  `json:"authoringRevision"`
	Problems          []domain.SessionFinding `json:"problems"`
	Notes             []domain.SessionFinding `json:"notes"`
}
