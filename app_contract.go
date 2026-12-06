package main

import (
	"fmt"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	agentaccessv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agentaccess/v1"
	persistencev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/persistence/v1"
	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/live"
	playerservice "github.com/obalunenko/Fallout-Terminal/v2/internal/player"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
	tunnelservice "github.com/obalunenko/Fallout-Terminal/v2/internal/tunnel"
	updateservice "github.com/obalunenko/Fallout-Terminal/v2/internal/update"
)

// The private protobuf graph governs trusted desktop semantics only. These
// adapters are invoked inside App while Wails continues carrying the existing
// native DTOs; no protobuf bytes, ProtoJSON, or generic envelope crosses Wails.

func applicationUpdateSnapshotToPrivate(snapshot updateservice.UpdateSnapshot) *privatev1.ApplicationUpdateSnapshot {
	semantic := &privatev1.ApplicationUpdateSnapshot{
		Revision:         snapshot.Revision,
		State:            applicationUpdateStateToPrivate(snapshot.State),
		InstalledVersion: snapshot.InstalledVersion,
		BytesDownloaded:  snapshot.Progress.BytesDownloaded,
		FailedStage:      applicationUpdateFailureStageToPrivate(snapshot.Failure.Stage),
	}
	if snapshot.AttemptID != "" {
		semantic.AttemptId = &snapshot.AttemptID
	}
	if snapshot.AvailableVersion != "" {
		semantic.AvailableVersion = &snapshot.AvailableVersion
	}
	if snapshot.ReleaseNotes != "" {
		semantic.ReleaseNotes = &snapshot.ReleaseNotes
	}
	if snapshot.Progress.DownloadSizeKnown {
		semantic.DownloadSize = &snapshot.Progress.DownloadSize
	}
	if snapshot.Failure.Message != "" {
		semantic.ErrorMessage = &snapshot.Failure.Message
	}
	if snapshot.Failure.RecoveryAction != "" {
		semantic.RecoveryAction = &snapshot.Failure.RecoveryAction
	}

	return semantic
}

func applicationUpdateSnapshotFromPrivate(snapshot *privatev1.ApplicationUpdateSnapshot) ApplicationUpdateSnapshot {
	if snapshot == nil {
		return ApplicationUpdateSnapshot{}
	}

	native := ApplicationUpdateSnapshot{
		Revision:         snapshot.GetRevision(),
		AttemptID:        snapshot.GetAttemptId(),
		State:            applicationUpdateStateFromPrivate(snapshot.GetState()),
		InstalledVersion: snapshot.GetInstalledVersion(),
		AvailableVersion: snapshot.GetAvailableVersion(),
		ReleaseNotes:     snapshot.GetReleaseNotes(),
		BytesDownloaded:  snapshot.GetBytesDownloaded(),
		FailedStage:      applicationUpdateFailureStageFromPrivate(snapshot.GetFailedStage()),
		ErrorMessage:     snapshot.GetErrorMessage(),
		RecoveryAction:   snapshot.GetRecoveryAction(),
	}
	if snapshot.DownloadSize != nil {
		downloadSize := snapshot.GetDownloadSize()
		native.DownloadSize = &downloadSize
	}

	return native
}

func routeApplicationUpdateOfferDecisionRequest(payload ApplicationUpdateOfferDecisionPayload) (ApplicationUpdateOfferDecisionPayload, error) {
	decision := applicationUpdateOfferDecisionToPrivate(payload.Decision)
	if decision == privatev1.ApplicationUpdateOfferDecision_APPLICATION_UPDATE_OFFER_DECISION_UNSPECIFIED {
		return ApplicationUpdateOfferDecisionPayload{}, fmt.Errorf("unsupported application update offer decision")
	}
	semantic := &privatev1.ResolveApplicationUpdateOfferRequest{AttemptId: payload.AttemptID, Decision: decision}

	return ApplicationUpdateOfferDecisionPayload{
		AttemptID: semantic.GetAttemptId(),
		Decision:  applicationUpdateOfferDecisionFromPrivate(semantic.GetDecision()),
	}, nil
}

func routeApplicationUpdateRestartDecisionRequest(payload ApplicationUpdateRestartDecisionPayload) (ApplicationUpdateRestartDecisionPayload, error) {
	decision := applicationUpdateRestartDecisionToPrivate(payload.Decision)
	if decision == privatev1.ApplicationUpdateRestartDecision_APPLICATION_UPDATE_RESTART_DECISION_UNSPECIFIED {
		return ApplicationUpdateRestartDecisionPayload{}, fmt.Errorf("unsupported application update restart decision")
	}
	semantic := &privatev1.ResolveApplicationUpdateRestartRequest{AttemptId: payload.AttemptID, Decision: decision}

	return ApplicationUpdateRestartDecisionPayload{
		AttemptID: semantic.GetAttemptId(),
		Decision:  applicationUpdateRestartDecisionFromPrivate(semantic.GetDecision()),
	}, nil
}

func applicationUpdateCommandResultToPrivate(result ApplicationUpdateCommandResult) *privatev1.ApplicationUpdateCommandResult {
	semantic := &privatev1.ApplicationUpdateCommandResult{
		Ok:       result.OK,
		Snapshot: applicationUpdateNativeSnapshotToPrivate(result.Snapshot),
	}
	if result.Error != "" {
		semantic.Error = &result.Error
	}

	return semantic
}

func applicationUpdateCommandResultFromPrivate(result *privatev1.ApplicationUpdateCommandResult) ApplicationUpdateCommandResult {
	if result == nil {
		return ApplicationUpdateCommandResult{}
	}

	return ApplicationUpdateCommandResult{
		OK:       result.GetOk(),
		Error:    result.GetError(),
		Snapshot: applicationUpdateSnapshotFromPrivate(result.GetSnapshot()),
	}
}

func applicationUpdateNativeSnapshotToPrivate(snapshot ApplicationUpdateSnapshot) *privatev1.ApplicationUpdateSnapshot {
	semantic := &privatev1.ApplicationUpdateSnapshot{
		Revision:         snapshot.Revision,
		State:            applicationUpdateStateToPrivate(updateservice.UpdateState(snapshot.State)),
		InstalledVersion: snapshot.InstalledVersion,
		BytesDownloaded:  snapshot.BytesDownloaded,
		FailedStage:      applicationUpdateFailureStageToPrivate(updateservice.FailureStage(snapshot.FailedStage)),
	}
	if snapshot.AttemptID != "" {
		semantic.AttemptId = &snapshot.AttemptID
	}
	if snapshot.AvailableVersion != "" {
		semantic.AvailableVersion = &snapshot.AvailableVersion
	}
	if snapshot.ReleaseNotes != "" {
		semantic.ReleaseNotes = &snapshot.ReleaseNotes
	}
	if snapshot.DownloadSize != nil {
		downloadSize := *snapshot.DownloadSize
		semantic.DownloadSize = &downloadSize
	}
	if snapshot.ErrorMessage != "" {
		semantic.ErrorMessage = &snapshot.ErrorMessage
	}
	if snapshot.RecoveryAction != "" {
		semantic.RecoveryAction = &snapshot.RecoveryAction
	}

	return semantic
}

func applicationUpdateStateToPrivate(state updateservice.UpdateState) privatev1.ApplicationUpdateState {
	switch state {
	case updateservice.UpdateStateDisabled:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_DISABLED
	case updateservice.UpdateStateIdle:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_IDLE
	case updateservice.UpdateStateChecking:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_CHECKING
	case updateservice.UpdateStateCurrent:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_CURRENT
	case updateservice.UpdateStateAvailable:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_AVAILABLE
	case updateservice.UpdateStateDeferred:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_DEFERRED
	case updateservice.UpdateStateDownloading:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_DOWNLOADING
	case updateservice.UpdateStateVerifying:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_VERIFYING
	case updateservice.UpdateStateStaging:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_STAGING
	case updateservice.UpdateStateReadyToRestart:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_READY_TO_RESTART
	case updateservice.UpdateStateApplying:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_APPLYING
	case updateservice.UpdateStateFailed:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_FAILED
	default:
		return privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_UNSPECIFIED
	}
}

func applicationUpdateStateFromPrivate(state privatev1.ApplicationUpdateState) string {
	switch state {
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_DISABLED:
		return string(updateservice.UpdateStateDisabled)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_IDLE:
		return string(updateservice.UpdateStateIdle)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_CHECKING:
		return string(updateservice.UpdateStateChecking)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_CURRENT:
		return string(updateservice.UpdateStateCurrent)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_AVAILABLE:
		return string(updateservice.UpdateStateAvailable)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_DEFERRED:
		return string(updateservice.UpdateStateDeferred)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_DOWNLOADING:
		return string(updateservice.UpdateStateDownloading)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_VERIFYING:
		return string(updateservice.UpdateStateVerifying)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_STAGING:
		return string(updateservice.UpdateStateStaging)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_READY_TO_RESTART:
		return string(updateservice.UpdateStateReadyToRestart)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_APPLYING:
		return string(updateservice.UpdateStateApplying)
	case privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_FAILED:
		return string(updateservice.UpdateStateFailed)
	default:
		return ""
	}
}

func applicationUpdateFailureStageToPrivate(stage updateservice.FailureStage) privatev1.ApplicationUpdateFailureStage {
	switch stage {
	case updateservice.FailureStageCheck:
		return privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_CHECK
	case updateservice.FailureStageDownload:
		return privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_DOWNLOAD
	case updateservice.FailureStageVerify:
		return privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_VERIFY
	case updateservice.FailureStageStage:
		return privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_STAGE
	case updateservice.FailureStageApply:
		return privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_APPLY
	case updateservice.FailureStageRelaunch:
		return privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_RELAUNCH
	case updateservice.FailureStageRecovery:
		return privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_RECOVERY
	default:
		return privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_UNSPECIFIED
	}
}

func applicationUpdateFailureStageFromPrivate(stage privatev1.ApplicationUpdateFailureStage) string {
	switch stage {
	case privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_CHECK:
		return string(updateservice.FailureStageCheck)
	case privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_DOWNLOAD:
		return string(updateservice.FailureStageDownload)
	case privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_VERIFY:
		return string(updateservice.FailureStageVerify)
	case privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_STAGE:
		return string(updateservice.FailureStageStage)
	case privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_APPLY:
		return string(updateservice.FailureStageApply)
	case privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_RELAUNCH:
		return string(updateservice.FailureStageRelaunch)
	case privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_RECOVERY:
		return string(updateservice.FailureStageRecovery)
	default:
		return ""
	}
}

func applicationUpdateOfferDecisionFromPrivate(decision privatev1.ApplicationUpdateOfferDecision) string {
	switch decision {
	case privatev1.ApplicationUpdateOfferDecision_APPLICATION_UPDATE_OFFER_DECISION_ACCEPT:
		return "accept"
	case privatev1.ApplicationUpdateOfferDecision_APPLICATION_UPDATE_OFFER_DECISION_DEFER:
		return "defer"
	default:
		return ""
	}
}

func applicationUpdateOfferDecisionToPrivate(decision string) privatev1.ApplicationUpdateOfferDecision {
	switch decision {
	case "accept":
		return privatev1.ApplicationUpdateOfferDecision_APPLICATION_UPDATE_OFFER_DECISION_ACCEPT
	case "defer":
		return privatev1.ApplicationUpdateOfferDecision_APPLICATION_UPDATE_OFFER_DECISION_DEFER
	default:
		return privatev1.ApplicationUpdateOfferDecision_APPLICATION_UPDATE_OFFER_DECISION_UNSPECIFIED
	}
}

func applicationUpdateRestartDecisionFromPrivate(decision privatev1.ApplicationUpdateRestartDecision) string {
	switch decision {
	case privatev1.ApplicationUpdateRestartDecision_APPLICATION_UPDATE_RESTART_DECISION_RESTART:
		return "restart"
	case privatev1.ApplicationUpdateRestartDecision_APPLICATION_UPDATE_RESTART_DECISION_POSTPONE:
		return "postpone"
	default:
		return ""
	}
}

func applicationUpdateRestartDecisionToPrivate(decision string) privatev1.ApplicationUpdateRestartDecision {
	switch decision {
	case "restart":
		return privatev1.ApplicationUpdateRestartDecision_APPLICATION_UPDATE_RESTART_DECISION_RESTART
	case "postpone":
		return privatev1.ApplicationUpdateRestartDecision_APPLICATION_UPDATE_RESTART_DECISION_POSTPONE
	default:
		return privatev1.ApplicationUpdateRestartDecision_APPLICATION_UPDATE_RESTART_DECISION_UNSPECIFIED
	}
}

func routeSavePublicAccessSettingsRequest(payload SavePublicAccessSettingsPayload) (SavePublicAccessSettingsPayload, error) {
	if payload.ReplacementProviderToken != "" && payload.DeleteProviderToken {
		return SavePublicAccessSettingsPayload{}, fmt.Errorf("provider credential change is ambiguous")
	}
	if payload.ReplacementPlayerPassword != "" && payload.DeletePlayerPassword {
		return SavePublicAccessSettingsPayload{}, fmt.Errorf("player credential change is ambiguous")
	}
	semantic := &privatev1.SavePublicAccessSettingsRequest{
		ExpectedRevision: payload.ExpectedRevision, EnabledPreference: payload.EnabledPreference,
		Username: payload.Username,
	}
	if payload.ReservedDomain != "" {
		domain := payload.ReservedDomain
		semantic.ReservedDomain = &domain
	}
	switch {
	case payload.ReplacementProviderToken != "":
		semantic.ProviderTokenChange = &privatev1.SavePublicAccessSettingsRequest_ReplacementProviderToken{ReplacementProviderToken: payload.ReplacementProviderToken}
	case payload.DeleteProviderToken:
		semantic.ProviderTokenChange = &privatev1.SavePublicAccessSettingsRequest_DeleteProviderToken{DeleteProviderToken: true}
	}
	switch {
	case payload.ReplacementPlayerPassword != "":
		semantic.PlayerPasswordChange = &privatev1.SavePublicAccessSettingsRequest_ReplacementPlayerPassword{ReplacementPlayerPassword: payload.ReplacementPlayerPassword}
	case payload.DeletePlayerPassword:
		semantic.PlayerPasswordChange = &privatev1.SavePublicAccessSettingsRequest_DeletePlayerPassword{DeletePlayerPassword: true}
	}
	routed := SavePublicAccessSettingsPayload{
		ExpectedRevision: semantic.GetExpectedRevision(), EnabledPreference: semantic.GetEnabledPreference(),
		ReservedDomain: semantic.GetReservedDomain(), Username: semantic.GetUsername(),
	}
	switch change := semantic.ProviderTokenChange.(type) {
	case nil:
	case *privatev1.SavePublicAccessSettingsRequest_ReplacementProviderToken:
		routed.ReplacementProviderToken = change.ReplacementProviderToken
	case *privatev1.SavePublicAccessSettingsRequest_DeleteProviderToken:
		routed.DeleteProviderToken = change.DeleteProviderToken
	default:
		return SavePublicAccessSettingsPayload{}, fmt.Errorf("unsupported provider credential change")
	}
	switch change := semantic.PlayerPasswordChange.(type) {
	case nil:
	case *privatev1.SavePublicAccessSettingsRequest_ReplacementPlayerPassword:
		routed.ReplacementPlayerPassword = change.ReplacementPlayerPassword
	case *privatev1.SavePublicAccessSettingsRequest_DeletePlayerPassword:
		routed.DeletePlayerPassword = change.DeletePlayerPassword
	default:
		return SavePublicAccessSettingsPayload{}, fmt.Errorf("unsupported player credential change")
	}
	return routed, nil
}

func routePublicAccessCommandRequest(payload PublicAccessCommandPayload) PublicAccessCommandPayload {
	semantic := &privatev1.PublicAccessCommandRequest{ExpectedRevision: payload.ExpectedRevision}
	return PublicAccessCommandPayload{ExpectedRevision: semantic.GetExpectedRevision()}
}

func publicAccessSnapshotToPrivate(snapshot tunnelservice.PublicAccessSnapshot) *privatev1.PublicAccessSnapshot {
	return &privatev1.PublicAccessSnapshot{
		Preferences:            tunnelservice.PreferencesToProto(snapshot.Preferences),
		ProviderTokenPresence:  secretPresenceToPrivate(snapshot.ProviderTokenPresence),
		PlayerPasswordPresence: secretPresenceToPrivate(snapshot.PlayerPasswordPresence),
		Status:                 publicAccessStatusToPrivate(snapshot.Status),
	}
}

func routePublicAccessSnapshot(snapshot tunnelservice.PublicAccessSnapshot) PublicAccessSnapshot {
	semantic := (&privatev1.PublicAccessStatusEvent{Snapshot: publicAccessSnapshotToPrivate(snapshot)}).GetSnapshot()
	preferences, err := tunnelservice.PreferencesFromProto(semantic.GetPreferences())
	if err != nil {
		preferences = tunnelservice.DefaultPublicAccessPreferences()
	}
	return PublicAccessSnapshot{
		Preferences: PublicAccessPreferences{
			Version: preferences.Version, EnabledPreference: preferences.EnabledPreference,
			ReservedDomain: preferences.ReservedDomain, Username: preferences.Username,
			ProviderTokenPresentHint:  preferences.ProviderTokenPresentHint,
			PlayerPasswordPresentHint: preferences.PlayerPasswordPresentHint, Revision: preferences.Revision,
		},
		ProviderTokenPresence:  secretPresenceFromPrivate(semantic.GetProviderTokenPresence()),
		PlayerPasswordPresence: secretPresenceFromPrivate(semantic.GetPlayerPasswordPresence()),
		Status:                 publicAccessStatusFromPrivate(semantic.GetStatus()),
	}
}

func publicAccessStatusToPrivate(status tunnelservice.PublicAccessStatus) *privatev1.PublicAccessStatus {
	semantic := &privatev1.PublicAccessStatus{
		State: publicAccessLifecycleToPrivate(status.State), Generation: status.Generation,
		SettingsRevision: status.SettingsRevision, ErrorCategory: publicAccessErrorToPrivate(status.ErrorCategory),
	}
	if status.PublicURL != "" {
		semantic.PublicUrl = &status.PublicURL
	}
	if status.ErrorMessage != "" {
		semantic.ErrorMessage = &status.ErrorMessage
	}
	return semantic
}

func publicAccessStatusFromPrivate(status *privatev1.PublicAccessStatus) PublicAccessStatus {
	if status == nil {
		return PublicAccessStatus{}
	}
	return PublicAccessStatus{
		State: publicAccessLifecycleFromPrivate(status.GetState()), Generation: status.GetGeneration(),
		SettingsRevision: status.GetSettingsRevision(), PublicURL: status.GetPublicUrl(),
		ErrorCategory: publicAccessErrorFromPrivate(status.GetErrorCategory()), ErrorMessage: status.GetErrorMessage(),
	}
}

func routePublicAccessCommandResult(result PublicAccessCommandResult) PublicAccessCommandResult {
	semantic := &privatev1.PublicAccessCommandResult{Ok: result.OK}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	nativeSnapshot := tunnelservice.PublicAccessSnapshot{
		Preferences: tunnelservice.PublicAccessPreferences{
			Version: result.Snapshot.Preferences.Version, EnabledPreference: result.Snapshot.Preferences.EnabledPreference,
			ReservedDomain: result.Snapshot.Preferences.ReservedDomain, Username: result.Snapshot.Preferences.Username,
			ProviderTokenPresentHint:  result.Snapshot.Preferences.ProviderTokenPresentHint,
			PlayerPasswordPresentHint: result.Snapshot.Preferences.PlayerPasswordPresentHint, Revision: result.Snapshot.Preferences.Revision,
		},
		ProviderTokenPresence:  secretPresenceFromNative(result.Snapshot.ProviderTokenPresence),
		PlayerPasswordPresence: secretPresenceFromNative(result.Snapshot.PlayerPasswordPresence),
		Status:                 publicAccessStatusFromNative(result.Snapshot.Status),
	}
	semantic.Snapshot = publicAccessSnapshotToPrivate(nativeSnapshot)
	return PublicAccessCommandResult{OK: semantic.GetOk(), Error: semantic.GetError(), Snapshot: routePublicAccessSnapshot(nativeSnapshot)}
}

func routeGeneratedPlayerPasswordResult(result GeneratedPlayerPasswordResult) GeneratedPlayerPasswordResult {
	semantic := &privatev1.GeneratedPlayerPasswordResult{Ok: result.OK, SettingsRevision: result.SettingsRevision}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	if result.GeneratedPassword != "" {
		semantic.GeneratedPassword = &result.GeneratedPassword
	}
	return GeneratedPlayerPasswordResult{OK: semantic.GetOk(), Error: semantic.GetError(), GeneratedPassword: semantic.GetGeneratedPassword(), SettingsRevision: semantic.GetSettingsRevision()}
}

func publicAccessLifecycleToPrivate(state tunnelservice.LifecycleState) privatev1.PublicAccessLifecycleState {
	switch state {
	case tunnelservice.LifecycleDisabled:
		return privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_DISABLED
	case tunnelservice.LifecycleStarting:
		return privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_STARTING
	case tunnelservice.LifecycleReady:
		return privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_READY
	case tunnelservice.LifecycleStopping:
		return privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_STOPPING
	case tunnelservice.LifecycleFailed:
		return privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_FAILED
	default:
		return privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_UNSPECIFIED
	}
}

func publicAccessLifecycleFromPrivate(state privatev1.PublicAccessLifecycleState) string {
	switch state {
	case privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_DISABLED:
		return "stopped"
	case privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_STARTING:
		return "starting"
	case privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_READY:
		return "ready"
	case privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_STOPPING:
		return "stopping"
	case privatev1.PublicAccessLifecycleState_PUBLIC_ACCESS_LIFECYCLE_STATE_FAILED:
		return "error"
	default:
		return ""
	}
}

func secretPresenceToPrivate(presence tunnelservice.SecretPresence) privatev1.SecretPresence {
	switch presence {
	case tunnelservice.SecretAbsent:
		return privatev1.SecretPresence_SECRET_PRESENCE_ABSENT
	case tunnelservice.SecretPresent:
		return privatev1.SecretPresence_SECRET_PRESENCE_PRESENT
	case tunnelservice.SecretUnknown:
		return privatev1.SecretPresence_SECRET_PRESENCE_UNKNOWN
	default:
		return privatev1.SecretPresence_SECRET_PRESENCE_UNSPECIFIED
	}
}

func secretPresenceFromPrivate(presence privatev1.SecretPresence) string {
	switch presence {
	case privatev1.SecretPresence_SECRET_PRESENCE_ABSENT:
		return "absent"
	case privatev1.SecretPresence_SECRET_PRESENCE_PRESENT:
		return "present"
	case privatev1.SecretPresence_SECRET_PRESENCE_UNKNOWN:
		return "unknown"
	default:
		return ""
	}
}

func secretPresenceFromNative(presence string) tunnelservice.SecretPresence {
	switch presence {
	case "absent":
		return tunnelservice.SecretAbsent
	case "present":
		return tunnelservice.SecretPresent
	default:
		return tunnelservice.SecretUnknown
	}
}

func publicAccessErrorToPrivate(category tunnelservice.ErrorCategory) privatev1.PublicAccessErrorCategory {
	if !category.Valid() {
		return privatev1.PublicAccessErrorCategory_PUBLIC_ACCESS_ERROR_CATEGORY_UNSPECIFIED
	}
	return privatev1.PublicAccessErrorCategory(category)
}

func publicAccessErrorFromPrivate(category privatev1.PublicAccessErrorCategory) string {
	if category == privatev1.PublicAccessErrorCategory_PUBLIC_ACCESS_ERROR_CATEGORY_UNSPECIFIED {
		return ""
	}
	native := tunnelservice.ErrorCategory(category)
	if !native.Valid() {
		return ""
	}
	names := [...]string{"", "validation", "settings_corrupt", "secret_store_locked", "secret_store_denied", "secret_store_unavailable", "credential_missing", "provider_authentication", "domain_unavailable", "network_unavailable", "timeout", "provider_failure", "shutdown_timeout", "conflict"}
	return names[native]
}

func publicAccessErrorFromNative(category string) tunnelservice.ErrorCategory {
	for candidate := tunnelservice.ErrorValidation; candidate <= tunnelservice.ErrorConflict; candidate++ {
		if publicAccessErrorFromPrivate(privatev1.PublicAccessErrorCategory(candidate)) == category {
			return candidate
		}
	}
	return 0
}

func publicAccessStatusFromNative(status PublicAccessStatus) tunnelservice.PublicAccessStatus {
	states := map[string]tunnelservice.LifecycleState{
		"disabled": tunnelservice.LifecycleDisabled, "stopped": tunnelservice.LifecycleDisabled,
		"starting": tunnelservice.LifecycleStarting, "ready": tunnelservice.LifecycleReady,
		"stopping": tunnelservice.LifecycleStopping,
		"failed":   tunnelservice.LifecycleFailed, "error": tunnelservice.LifecycleFailed,
	}
	return tunnelservice.PublicAccessStatus{State: states[status.State], Generation: status.Generation, SettingsRevision: status.SettingsRevision, PublicURL: status.PublicURL, ErrorCategory: publicAccessErrorFromNative(status.ErrorCategory), ErrorMessage: status.ErrorMessage}
}

func routeAgentAccessCommandRequest(payload AgentAccessCommandPayload) uint64 {
	return (&agentaccessv1.AgentAccessCommandRequest{ExpectedRevision: payload.ExpectedRevision}).GetExpectedRevision()
}

func agentAccessSnapshotToPrivate(status agentAccessStatus) *agentaccessv1.AgentAccessSnapshot {
	semantic := &agentaccessv1.AgentAccessSnapshot{
		State:                status.State,
		ErrorCategory:        status.ErrorCategory,
		Address:              status.Endpoint,
		KeyPresent:           status.KeyPresent,
		OpenConnections:      uint32(max(status.OpenConnections, 0)),
		Revision:             status.Revision,
		WaitingConfirmations: uint32(max(status.WaitingConfirmations, 0)),
	}
	if !status.LastRequest.IsZero() {
		semantic.LastRequestUnixMs = new(status.LastRequest.UnixMilli())
	}
	if status.LastClient != "" {
		semantic.LastClient = new(status.LastClient)
	}
	return semantic
}

func agentAccessSnapshotFromPrivate(snapshot *agentaccessv1.AgentAccessSnapshot) AgentAccessSnapshot {
	native := AgentAccessSnapshot{
		State:                agentAccessStateName(snapshot.GetState()),
		ErrorCategory:        agentAccessCategoryName(snapshot.GetErrorCategory()),
		Address:              snapshot.GetAddress(),
		KeyPresent:           snapshot.GetKeyPresent(),
		OpenConnections:      snapshot.GetOpenConnections(),
		LastClient:           snapshot.GetLastClient(),
		Revision:             snapshot.GetRevision(),
		WaitingConfirmations: snapshot.GetWaitingConfirmations(),
	}
	if snapshot.LastRequestUnixMs != nil {
		native.LastRequestUnixMs = new(snapshot.GetLastRequestUnixMs())
	}
	return native
}

func routeAgentAccessSnapshot(status agentAccessStatus) AgentAccessSnapshot {
	return agentAccessSnapshotFromPrivate(agentAccessSnapshotToPrivate(status))
}

func routeAgentAccessCommandResult(result agentAccessResult) AgentAccessCommandResult {
	semantic := &agentaccessv1.AgentAccessCommandResult{
		Ok:            result.OK,
		ErrorCategory: result.ErrorCategory,
		Snapshot:      agentAccessSnapshotToPrivate(result.Status),
	}
	if result.ConnectionCommand != "" {
		semantic.ConnectionCommand = new(result.ConnectionCommand)
	}
	return AgentAccessCommandResult{
		OK:                semantic.GetOk(),
		ErrorCategory:     agentAccessCategoryName(semantic.GetErrorCategory()),
		Snapshot:          agentAccessSnapshotFromPrivate(semantic.GetSnapshot()),
		ConnectionCommand: semantic.GetConnectionCommand(),
	}
}

// routeAgentConfirmationsEvent routes the waiting Overseer cards through
// fallout.terminal.agentaccess.v1.AgentConfirmationsEvent. No cards is an
// empty list, so the Overseer clears its cards.
func routeAgentConfirmationsEvent(cards []agent.Card, revision uint64) AgentConfirmationsEvent {
	semantic := &agentaccessv1.AgentConfirmationsEvent{Revision: revision}
	for _, card := range cards {
		semantic.Cards = append(semantic.Cards, &agentaccessv1.AgentConfirmationCard{
			ConfirmationId: card.ConfirmationID,
			Description:    proto.CloneOf(card.Description),
			CreatedUnixMs:  card.CreatedAt.UnixMilli(),
		})
	}
	native := AgentConfirmationsEvent{
		Cards: make([]AgentConfirmationCard, 0, len(semantic.GetCards())), Revision: semantic.GetRevision(),
	}
	for _, card := range semantic.GetCards() {
		description := card.GetDescription()
		native.Cards = append(native.Cards, AgentConfirmationCard{
			ConfirmationID: card.GetConfirmationId(),
			Description: AgentConfirmationDescription{
				Title: description.GetTitle(), Effects: slices.Clone(description.GetEffects()), ExpiresAt: description.GetExpiresAt(),
			},
			CreatedUnixMs: card.GetCreatedUnixMs(),
		})
	}
	return native
}

// routeDecideAgentConfirmationRequest routes the GM's answer on a card
// through fallout.terminal.agentaccess.v1.DecideAgentConfirmationRequest.
// Only "confirm" and "decline" for a named confirmation are valid.
func routeDecideAgentConfirmationRequest(payload AgentConfirmationDecisionPayload) (string, agent.Decision, bool) {
	semantic := &agentaccessv1.DecideAgentConfirmationRequest{ConfirmationId: strings.TrimSpace(payload.ConfirmationID)}
	switch payload.Decision {
	case "confirm":
		semantic.Decision = agentaccessv1.AgentConfirmationDecision_AGENT_CONFIRMATION_DECISION_CONFIRM
	case "decline":
		semantic.Decision = agentaccessv1.AgentConfirmationDecision_AGENT_CONFIRMATION_DECISION_DECLINE
	}
	id := semantic.GetConfirmationId()
	switch semantic.GetDecision() {
	case agentaccessv1.AgentConfirmationDecision_AGENT_CONFIRMATION_DECISION_CONFIRM:
		return id, agent.DecisionConfirm, id != ""
	case agentaccessv1.AgentConfirmationDecision_AGENT_CONFIRMATION_DECISION_DECLINE:
		return id, agent.DecisionDecline, id != ""
	default:
		return "", agent.DecisionDecline, false
	}
}

// routeDecideAgentConfirmationResult routes the answer's result through
// fallout.terminal.agentaccess.v1.DecideAgentConfirmationResult.
func routeDecideAgentConfirmationResult(outcome agentv1.ConfirmationOutcome, ok bool) AgentConfirmationDecisionResult {
	semantic := &agentaccessv1.DecideAgentConfirmationResult{Ok: ok, Outcome: outcome}
	result := AgentConfirmationDecisionResult{OK: semantic.GetOk()}
	if outcome := semantic.GetOutcome(); outcome != agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED {
		result.Outcome = strings.ToLower(strings.TrimPrefix(outcome.String(), "CONFIRMATION_OUTCOME_"))
	}
	return result
}

// agentAccessStateName returns the native state: "off", "waiting",
// "connected", or "failed". An unspecified state reads as off.
func agentAccessStateName(state agentaccessv1.AgentAccessState) string {
	switch state {
	case agentAccessWaiting:
		return "waiting"
	case agentAccessConnected:
		return "connected"
	case agentAccessFailed:
		return "failed"
	default:
		return "off"
	}
}

func routeAddCharacterRequest(payload CharacterCreatePayload) CharacterCreatePayload {
	semantic := &privatev1.AddCharacterRequest{
		DisplayName:      payload.Name,
		Intelligence:     int32(payload.Intelligence),
		ExpectedRevision: payload.ExpectedRevision,
	}
	if payload.HackerPerkAvailable != nil {
		value := *payload.HackerPerkAvailable
		semantic.HackerPerkAvailable = &value
	}
	routed := CharacterCreatePayload{
		Name:             semantic.GetDisplayName(),
		Intelligence:     int(semantic.GetIntelligence()),
		ExpectedRevision: semantic.GetExpectedRevision(),
	}
	if semantic.HackerPerkAvailable != nil {
		value := semantic.GetHackerPerkAvailable()
		routed.HackerPerkAvailable = &value
	}
	return routed
}

func routeUpdateCharacterRequest(payload CharacterUpdatePayload) CharacterUpdatePayload {
	semantic := &privatev1.RenameCharacterRequest{
		CharacterId:      string(payload.CharacterID),
		DisplayName:      payload.Name,
		Intelligence:     int32(payload.Intelligence),
		ExpectedRevision: payload.ExpectedRevision,
	}
	if payload.HackerPerkAvailable != nil {
		value := *payload.HackerPerkAvailable
		semantic.HackerPerkAvailable = &value
	}
	routed := CharacterUpdatePayload{
		CharacterID:      domain.CharacterID(semantic.GetCharacterId()),
		Name:             semantic.GetDisplayName(),
		Intelligence:     int(semantic.GetIntelligence()),
		ExpectedRevision: semantic.GetExpectedRevision(),
	}
	if semantic.HackerPerkAvailable != nil {
		value := semantic.GetHackerPerkAvailable()
		routed.HackerPerkAvailable = &value
	}
	return routed
}

func routeDeleteCharacterRequest(payload CharacterDeletePayload) CharacterDeletePayload {
	semantic := &privatev1.DeleteCharacterRequest{
		CharacterId:      string(payload.CharacterID),
		ExpectedRevision: payload.ExpectedRevision,
	}
	return CharacterDeletePayload{
		CharacterID:      domain.CharacterID(semantic.GetCharacterId()),
		ExpectedRevision: semantic.GetExpectedRevision(),
	}
}

func routeRenameLogicalSessionRequest(payload LogicalSessionRenamePayload) LogicalSessionRenamePayload {
	semantic := &privatev1.RenameLogicalSessionRequest{LogicalSessionId: string(payload.SessionID), FallbackName: payload.FallbackName}
	return LogicalSessionRenamePayload{SessionID: domain.LogicalSessionID(semantic.GetLogicalSessionId()), FallbackName: semantic.GetFallbackName()}
}

func routeAssignCharacterRequest(payload AssignmentPayload) AssignmentPayload {
	semantic := &privatev1.AssignCharacterRequest{LogicalSessionId: string(payload.SessionID), CharacterId: string(payload.CharacterID)}
	return AssignmentPayload{SessionID: domain.LogicalSessionID(semantic.GetLogicalSessionId()), CharacterID: domain.CharacterID(semantic.GetCharacterId())}
}

func routeReleaseCharacterRequest(sessionID string) string {
	return (&privatev1.ReleaseCharacterRequest{LogicalSessionId: sessionID}).GetLogicalSessionId()
}

func routeMoveCharacterRequest(payload MoveCharacterPayload) MoveCharacterPayload {
	semantic := &privatev1.MoveCharacterRequest{CharacterId: string(payload.CharacterID), DestinationSessionId: string(payload.ToSessionID)}
	return MoveCharacterPayload{CharacterID: domain.CharacterID(semantic.GetCharacterId()), ToSessionID: domain.LogicalSessionID(semantic.GetDestinationSessionId())}
}

func routeSetActiveControllerRequest(sessionID string) string {
	return (&privatev1.SetActiveControllerRequest{LogicalSessionId: sessionID}).GetLogicalSessionId()
}

func routeOpenURLRequest(rawURL string) string {
	return (&privatev1.OpenUrlRequest{Url: rawURL}).GetUrl()
}

func routeTerminalSwitchDecisionRequest(payload TerminalSwitchDecisionPayload) (TerminalSwitchDecisionPayload, error) {
	choice, err := terminalSwitchChoiceToPrivate(payload.Decision)
	if err != nil {
		return payload, err
	}
	semantic := &privatev1.TerminalSwitchDecisionRequest{SwitchId: string(payload.SwitchID), Choice: choice}
	return TerminalSwitchDecisionPayload{SwitchID: domain.SwitchID(semantic.GetSwitchId()), Decision: terminalSwitchChoiceFromPrivate(semantic.GetChoice())}, nil
}

func routeCommandExecutionDecisionRequest(payload CommandExecutionDecisionPayload) (CommandExecutionDecisionPayload, error) {
	decision, err := commandExecutionDecisionToPrivate(payload.Decision)
	if err != nil {
		return payload, err
	}
	semantic := &privatev1.ResolveCommandExecutionRequest{RequestId: payload.RequestID, Decision: decision}
	return CommandExecutionDecisionPayload{
		RequestID: semantic.GetRequestId(), Decision: commandExecutionDecisionFromPrivate(semantic.GetDecision()),
	}, nil
}

func routeTerminalNavigationDecisionRequest(payload TerminalNavigationDecisionPayload) (TerminalNavigationDecisionPayload, error) {
	decision, err := terminalNavigationDecisionToPrivate(payload.Decision)
	if err != nil {
		return payload, err
	}
	semantic := &privatev1.ResolveTerminalNavigationRequest{RequestId: payload.RequestID, Decision: decision}
	return TerminalNavigationDecisionPayload{
		RequestID: semantic.GetRequestId(), Decision: terminalNavigationDecisionFromPrivate(semantic.GetDecision()),
	}, nil
}

func routeResetCommandStateRequest(payload ResetCommandStatePayload) ResetCommandStatePayload {
	semantic := &privatev1.ResetCommandStateRequest{TerminalId: payload.TerminalID, CommandId: payload.CommandID}
	return ResetCommandStatePayload{TerminalID: semantic.GetTerminalId(), CommandID: semantic.GetCommandId()}
}

func routeTerminalActivationRequest(payload LiveTerminalPayload, reset bool) (LiveTerminalPayload, error) {
	tree, err := contentNodeToPrivate(payload.Tree)
	if err != nil {
		return payload, err
	}
	if reset {
		semantic := &privatev1.ResetFailedHackRequest{
			TerminalId: payload.TerminalID, TerminalName: payload.TerminalName, Tree: tree,
			HackLevel: int32(payload.HackLevel), IntroText: payload.IntroText,
		}
		return liveTerminalFromPrivate(semantic.GetTerminalId(), semantic.GetTerminalName(), semantic.GetTree(), semantic.GetHackLevel(), semantic.GetIntroText(), payload.Tree)
	}
	semantic := &privatev1.TerminalActivationRequest{
		TerminalId: payload.TerminalID, TerminalName: payload.TerminalName, Tree: tree,
		HackLevel: int32(payload.HackLevel), IntroText: payload.IntroText,
	}
	return liveTerminalFromPrivate(semantic.GetTerminalId(), semantic.GetTerminalName(), semantic.GetTree(), semantic.GetHackLevel(), semantic.GetIntroText(), payload.Tree)
}

func liveTerminalFromPrivate(id, name string, tree *persistencev1.ContentNode, level int32, intro string, template domain.ContentNode) (LiveTerminalPayload, error) {
	routedTree, err := contentNodeFromPrivate(tree, template)
	if err != nil {
		return LiveTerminalPayload{}, err
	}
	return LiveTerminalPayload{TerminalID: id, TerminalName: name, Tree: routedTree, HackLevel: int(level), IntroText: intro}, nil
}

func contentNodeToPrivate(node domain.ContentNode) (*persistencev1.ContentNode, error) {
	node = cloneTreeForBridgeValidation(node)
	return sessionservice.ContentNodeToProto(node)
}

func contentNodeFromPrivate(node *persistencev1.ContentNode, template domain.ContentNode) (domain.ContentNode, error) {
	result, err := sessionservice.ContentNodeFromProto(node, template)
	if err != nil {
		return domain.ContentNode{}, err
	}
	restoreContentNodeShape(&result, template)
	return result, nil
}

func restoreContentNodeShape(node *domain.ContentNode, template domain.ContentNode) {
	if node == nil {
		return
	}
	if template.Children == nil && len(node.Children) == 0 {
		node.Children = nil
	}
	for index := range node.Children {
		if index < len(template.Children) {
			restoreContentNodeShape(&node.Children[index], template.Children[index])
		}
	}
}

func publicLiveStateFromPrivate(terminal *playerv1.LiveTerminal) (*domain.PublicLiveState, error) {
	if terminal == nil || terminal.Tree == nil {
		return nil, fmt.Errorf("live terminal tree is required")
	}
	tree, err := publicContentNodeFromPrivate(terminal.Tree)
	if err != nil {
		return nil, err
	}
	navigation, err := publicNavigationFromPrivate(terminal.Navigation)
	if err != nil {
		return nil, err
	}
	presentation, err := controllerPresentationFromPrivate(terminal.ControllerPresentation)
	if err != nil {
		return nil, err
	}
	result := &domain.PublicLiveState{
		TerminalID:   terminal.GetTerminalId(),
		TerminalName: terminal.GetTerminalName(),
		Tree:         tree,
		HackLevel:    int(terminal.GetHackLevel()),
		IntroText:    terminal.GetIntroText(),
		Nav:          navigation,
		Hack:         publicHackFromPrivate(terminal.Hacking),
		Presentation: presentation,
	}
	if terminal.CommandExecution != nil {
		execution, conversionErr := commandExecutionPresentationFromPrivate(terminal.CommandExecution)
		if conversionErr != nil {
			return nil, conversionErr
		}
		result.CommandExecution = execution
	}
	if terminal.TerminalNavigation != nil {
		navigationPresentation, conversionErr := terminalNavigationPresentationFromPrivate(terminal.TerminalNavigation)
		if conversionErr != nil {
			return nil, conversionErr
		}
		result.TerminalNavigation = navigationPresentation
	}
	if terminal.Effects != nil {
		result.Effects = make([]domain.TerminalPresentationEffect, 0, len(terminal.Effects))
		for _, effect := range terminal.Effects {
			switch effect {
			case playerv1.TerminalPresentationEffect_TERMINAL_PRESENTATION_EFFECT_DISPLAY_UNSTABLE:
				result.Effects = append(result.Effects, domain.TerminalPresentationEffectDisplayUnstable)
			case playerv1.TerminalPresentationEffect_TERMINAL_PRESENTATION_EFFECT_UNSPECIFIED:
				continue
			default:
				return nil, fmt.Errorf("unsupported terminal presentation effect %d", effect)
			}
		}
	}
	return result, nil
}

func publicContentNodeFromPrivate(node *playerv1.ContentNode) (domain.ContentNode, error) {
	if node == nil {
		return domain.ContentNode{}, fmt.Errorf("content node is required")
	}
	result := domain.ContentNode{ID: node.GetId(), Name: node.GetName()}
	switch content := node.GetContent().(type) {
	case *playerv1.ContentNode_Folder:
		if content.Folder == nil {
			return domain.ContentNode{}, fmt.Errorf("content folder is required")
		}
		result.Type = domain.NodeFolder
		if content.Folder.Children != nil {
			result.Children = make([]domain.ContentNode, len(content.Folder.Children))
			for index, child := range content.Folder.Children {
				converted, err := publicContentNodeFromPrivate(child)
				if err != nil {
					return domain.ContentNode{}, err
				}
				result.Children[index] = converted
			}
		}
	case *playerv1.ContentNode_Command:
		if content.Command == nil {
			return domain.ContentNode{}, fmt.Errorf("content command is required")
		}
		result.Type = domain.NodeCommand
		result.Text = content.Command.GetText()
		if content.Command.Available != nil {
			result.Available = new(content.Command.GetAvailable())
		}
	case *playerv1.ContentNode_Entry:
		if content.Entry == nil {
			return domain.ContentNode{}, fmt.Errorf("content entry is required")
		}
		result.Type = domain.NodeEntry
		result.Description = content.Entry.GetDescription()
	default:
		return domain.ContentNode{}, fmt.Errorf("content node variant is required")
	}
	return result, nil
}

func publicNavigationFromPrivate(navigation *playerv1.NavigationState) (domain.NavState, error) {
	if navigation == nil {
		return domain.NavState{}, fmt.Errorf("navigation state is required")
	}
	result := domain.NavState{Path: slices.Clone(navigation.GetPath())}
	switch navigation.GetMode() {
	case playerv1.NavigationMode_NAVIGATION_MODE_LIST:
		result.Mode = "list"
	case playerv1.NavigationMode_NAVIGATION_MODE_ENTRY:
		result.Mode = "entry"
	default:
		return domain.NavState{}, fmt.Errorf("unsupported navigation mode %d", navigation.GetMode())
	}
	if navigation.ViewEntryId != nil {
		result.ViewEntryID = new(navigation.GetViewEntryId())
	}
	if navigation.CommandNodeId != nil {
		result.CommandNodeID = new(navigation.GetCommandNodeId())
	}
	return result, nil
}

func commandExecutionPresentationFromPrivate(
	presentation *playerv1.CommandExecutionPresentation,
) (*domain.CommandExecutionPresentation, error) {
	if presentation == nil {
		return nil, nil
	}
	result := &domain.CommandExecutionPresentation{CommandID: presentation.GetCommandNodeId()}
	switch presentation.GetPhase() {
	case playerv1.CommandExecutionPhase_COMMAND_EXECUTION_PHASE_PENDING:
		result.Phase = domain.CommandExecutionPhasePending
	case playerv1.CommandExecutionPhase_COMMAND_EXECUTION_PHASE_REJECTED:
		result.Phase = domain.CommandExecutionPhaseRejected
	default:
		return nil, fmt.Errorf("unsupported command execution phase %d", presentation.GetPhase())
	}
	return result, nil
}

func terminalNavigationPresentationFromPrivate(
	presentation *playerv1.TerminalNavigationPresentation,
) (*domain.TerminalNavigationPresentation, error) {
	if presentation == nil {
		return nil, nil
	}
	result := &domain.TerminalNavigationPresentation{RouteDepth: presentation.GetRouteDepth()}
	if presentation.ReturnTarget != nil {
		result.ReturnTarget = &domain.TerminalReturnTarget{
			TerminalID: presentation.ReturnTarget.GetTerminalId(), TerminalName: presentation.ReturnTarget.GetTerminalName(),
		}
	}
	if presentation.Pending != nil {
		direction, err := previewTerminalNavigationDirectionFromPrivate(presentation.Pending.GetDirection())
		if err != nil {
			return nil, err
		}
		result.Pending = &domain.PendingTerminalNavigationPresentation{
			Direction: direction, TargetTerminalID: presentation.Pending.GetTargetTerminalId(),
			TargetTerminalName: presentation.Pending.GetTargetTerminalName(),
		}
	}
	return result, nil
}

func previewTerminalNavigationDirectionFromPrivate(
	direction playerv1.TerminalNavigationDirection,
) (domain.TerminalNavigationDirection, error) {
	switch direction {
	case playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_FORWARD:
		return domain.TerminalNavigationForward, nil
	case playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_RETURN:
		return domain.TerminalNavigationReturn, nil
	default:
		return "", fmt.Errorf("unsupported terminal navigation direction %d", direction)
	}
}

func controllerPresentationFromPrivate(
	presentation *playerv1.ControllerTerminalPresentation,
) (domain.ControllerTerminalPresentation, error) {
	if presentation == nil {
		return domain.ControllerTerminalPresentation{}, fmt.Errorf("controller presentation is required")
	}
	result := domain.ControllerTerminalPresentation{ContextKey: presentation.GetContextKey()}
	switch variant := presentation.GetPresentation().(type) {
	case *playerv1.ControllerTerminalPresentation_None:
		if variant.None == nil {
			return domain.ControllerTerminalPresentation{}, fmt.Errorf("empty controller presentation is required")
		}
		result.Kind = domain.ControllerTerminalPresentationNone
	case *playerv1.ControllerTerminalPresentation_Menu:
		if variant.Menu == nil {
			return domain.ControllerTerminalPresentation{}, fmt.Errorf("menu controller presentation is required")
		}
		result.Kind = domain.ControllerTerminalPresentationMenu
		result.TargetID = variant.Menu.GetTargetId()
	case *playerv1.ControllerTerminalPresentation_Page:
		if variant.Page == nil {
			return domain.ControllerTerminalPresentation{}, fmt.Errorf("page controller presentation is required")
		}
		result.Kind = domain.ControllerTerminalPresentationPage
		result.PageIndex = variant.Page.GetPageIndex()
	case *playerv1.ControllerTerminalPresentation_Hacking:
		if variant.Hacking == nil {
			return domain.ControllerTerminalPresentation{}, fmt.Errorf("hacking controller presentation is required")
		}
		result.Kind = domain.ControllerTerminalPresentationHacking
		switch target := variant.Hacking.GetTarget().(type) {
		case *playerv1.HackingPreview_TargetId:
			result.TargetID = target.TargetId
		case *playerv1.HackingPreview_PatternId:
			result.PatternID = target.PatternId
		default:
			return domain.ControllerTerminalPresentation{}, fmt.Errorf("hacking preview target is required")
		}
	default:
		return domain.ControllerTerminalPresentation{}, fmt.Errorf("controller presentation variant is required")
	}
	return result, nil
}

func runtimeStatusToPrivate(status RuntimeStatus) *privatev1.RuntimeStatus {
	// Lifecycle phase is intentionally not serialized. Existing server-info and
	// startup-error fields are the complete Overseer-visible startup projection.
	result := &privatev1.RuntimeStatus{
		ClientCount: uint32(max(status.ClientCount, 0)), SaveState: status.SaveState,
		RequestedRevision: status.RequestedRevision,
		CoordinationState: coordinationStateToPrivate(status.CoordinationState),
	}
	if status.ServerInfo != nil {
		result.ServerInfo = serverInfoToPrivate(*status.ServerInfo)
	}
	if status.HackState != nil {
		result.HackState = publicHackToPrivate(status.HackState)
	}
	if status.StartupError != "" {
		result.StartupError = &status.StartupError
	}
	if status.SavedRevision != 0 {
		result.SavedRevision = &status.SavedRevision
	}
	return result
}

func runtimeStatusFromPrivate(status *privatev1.RuntimeStatus) RuntimeStatus {
	if status == nil {
		return RuntimeStatus{}
	}
	result := RuntimeStatus{
		ClientCount:       int(status.GetClientCount()),
		HackState:         publicHackFromPrivate(status.GetHackState()),
		SaveState:         status.GetSaveState(),
		RequestedRevision: status.GetRequestedRevision(),
		CoordinationState: coordinationStateFromPrivate(status.GetCoordinationState()),
	}
	if status.ServerInfo != nil {
		value := serverInfoFromPrivate(status.ServerInfo)
		result.ServerInfo = &value
	}
	if status.StartupError != nil {
		result.StartupError = status.GetStartupError()
	}
	if status.SavedRevision != nil {
		result.SavedRevision = status.GetSavedRevision()
	}
	return result
}

func routeRuntimeStatus(status RuntimeStatus) RuntimeStatus {
	return runtimeStatusFromPrivate(runtimeStatusToPrivate(status))
}

func commandResultToPrivate(result CommandResult) *privatev1.CommandResult {
	semantic := &privatev1.CommandResult{Ok: result.OK}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	return semantic
}

func routeCommandResult(result CommandResult) CommandResult {
	semantic := commandResultToPrivate(result)
	return CommandResult{OK: semantic.GetOk(), Error: semantic.GetError()}
}

func routeLogAccessResult(result LogAccessResult) LogAccessResult {
	semantic := &privatev1.LogAccessResult{
		Ok:            result.OK,
		DirectoryPath: result.DirectoryPath,
	}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	if result.ActiveLogPath != "" {
		semantic.ActiveLogPath = &result.ActiveLogPath
	}
	return LogAccessResult{
		OK:            semantic.GetOk(),
		Error:         semantic.GetError(),
		DirectoryPath: semantic.GetDirectoryPath(),
		ActiveLogPath: semantic.GetActiveLogPath(),
	}
}

func routeSessionOperationResult(result sessionservice.SessionResult) sessionservice.SessionResult {
	semantic := &privatev1.SessionOperationResult{Ok: result.OK, Canceled: result.Canceled, AuthoringRevision: result.AuthoringRevision}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	if result.FilePath != "" {
		semantic.FilePath = &result.FilePath
	}
	if result.Session != nil {
		semantic.Session, _ = sessionservice.SessionToProto(*result.Session)
	}
	routed := sessionservice.SessionResult{
		OK: semantic.GetOk(), Canceled: semantic.GetCanceled(), Error: semantic.GetError(), FilePath: semantic.GetFilePath(),
		AuthoringRevision: semantic.GetAuthoringRevision(),
	}
	if semantic.Session != nil {
		template := domain.Session{}
		if result.Session != nil {
			template = *result.Session
		}
		if value, err := sessionservice.SessionFromProto(semantic.Session, template); err == nil {
			routed.Session = &value
		}
	}
	return routed
}

func routeSessionStateResult(result SessionStateResult) SessionStateResult {
	semantic := &privatev1.SessionStateResult{Ok: result.OK, Revision: result.Revision}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	if result.Session != nil {
		semantic.Session, _ = sessionservice.SessionToProto(*result.Session)
	}
	routed := SessionStateResult{OK: semantic.GetOk(), Error: semantic.GetError(), Revision: semantic.GetRevision()}
	if semantic.Session != nil {
		template := domain.Session{}
		if result.Session != nil {
			template = *result.Session
		}
		if value, err := sessionservice.SessionFromProto(semantic.Session, template); err == nil {
			restoreSessionNativeShape(&value, template)
			routed.Session = &value
		}
	}
	return routed
}

func routeTerminalGroupReplacementRequest(payload TerminalGroupReplacementPayload) TerminalGroupReplacementPayload {
	semantic := &privatev1.ReplaceTerminalGroupsRequest{
		TerminalGroups:               make([]*persistencev1.TerminalGroup, 0, len(payload.TerminalGroups)),
		ExpectedSessionRevision:      payload.ExpectedSessionRevision,
		ExpectedCoordinationRevision: payload.ExpectedCoordinationRevision,
	}
	for _, group := range payload.TerminalGroups {
		semantic.TerminalGroups = append(semantic.TerminalGroups, &persistencev1.TerminalGroup{
			Id: group.ID, Name: group.Name, TerminalIds: append([]string(nil), group.TerminalIDs...),
		})
	}
	routed := TerminalGroupReplacementPayload{
		TerminalGroups:               make([]domain.TerminalGroup, 0, len(semantic.GetTerminalGroups())),
		ExpectedSessionRevision:      semantic.GetExpectedSessionRevision(),
		ExpectedCoordinationRevision: semantic.GetExpectedCoordinationRevision(),
	}
	for _, group := range semantic.GetTerminalGroups() {
		routed.TerminalGroups = append(routed.TerminalGroups, domain.TerminalGroup{
			ID: group.GetId(), Name: group.GetName(), TerminalIDs: append([]string(nil), group.GetTerminalIds()...),
		})
	}
	return routed
}

func routeTerminalGroupReplacementResult(result TerminalGroupReplacementResult) TerminalGroupReplacementResult {
	semantic := &privatev1.ReplaceTerminalGroupsResult{
		Ok:                result.OK,
		SessionRevision:   result.SessionRevision,
		CoordinationState: coordinationStateToPrivate(result.CoordinationState),
		AuthoringRevision: result.AuthoringRevision,
	}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	if result.Session != nil {
		semantic.Session, _ = sessionservice.SessionToProto(*result.Session)
	}
	routed := TerminalGroupReplacementResult{
		OK:                semantic.GetOk(),
		Error:             semantic.GetError(),
		SessionRevision:   semantic.GetSessionRevision(),
		CoordinationState: coordinationStateFromPrivate(semantic.GetCoordinationState()),
		AuthoringRevision: semantic.GetAuthoringRevision(),
	}
	if semantic.Session != nil {
		template := domain.Session{}
		if result.Session != nil {
			template = *result.Session
		}
		if value, err := sessionservice.SessionFromProto(semantic.Session, template); err == nil {
			restoreSessionNativeShape(&value, template)
			routed.Session = &value
		}
	}
	return routed
}

func routePlayerConfigResult(result PlayerConfigCommandResult) PlayerConfigCommandResult {
	semantic := &privatev1.PlayerConfigOperationResult{
		Ok: result.OK, Canceled: result.Canceled, State: coordinationStateToPrivate(result.State),
		AuthoringRevision: result.AuthoringRevision,
	}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	if result.Session != nil {
		semantic.Session, _ = sessionservice.SessionToProto(*result.Session)
	}
	if result.Config != nil {
		semantic.PlayerConfigMetadata = playerConfigMetadataToPrivate(result.Config)
	}
	routed := PlayerConfigCommandResult{
		OK: semantic.GetOk(), Canceled: semantic.GetCanceled(), Error: semantic.GetError(),
		Config:            playerConfigMetadataFromPrivate(semantic.GetPlayerConfigMetadata()),
		State:             coordinationStateFromPrivate(semantic.GetState()),
		AuthoringRevision: semantic.GetAuthoringRevision(),
	}
	if semantic.Session != nil {
		template := domain.Session{}
		if result.Session != nil {
			template = *result.Session
		}
		if value, err := sessionservice.SessionFromProto(semantic.Session, template); err == nil {
			routed.Session = &value
		}
	}
	return routed
}

func coordinationResultToPrivate(result CoordinationCommandResult) *privatev1.CoordinationResult {
	semantic := &privatev1.CoordinationResult{Ok: result.OK, State: coordinationStateToPrivate(result.State)}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	return semantic
}

func routeCoordinationResult(result CoordinationCommandResult) CoordinationCommandResult {
	semantic := coordinationResultToPrivate(result)
	return CoordinationCommandResult{OK: semantic.GetOk(), Error: semantic.GetError(), State: coordinationStateFromPrivate(semantic.GetState())}
}

func routeResolveCommandExecutionResult(result ResolveCommandExecutionResult) ResolveCommandExecutionResult {
	semantic := &privatev1.ResolveCommandExecutionResult{
		Ok: result.OK, State: coordinationStateToPrivate(result.State),
	}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	if result.FacilityResult != nil {
		facilityResult, err := facilityOperationResultToPrivate(*result.FacilityResult)
		if err != nil {
			return ResolveCommandExecutionResult{
				Error: "facility operation result could not be represented by the private contract",
				State: domain.CloneMasterCoordinationState(result.State),
			}
		}
		semantic.FacilityResult = facilityResult
	}
	routed := ResolveCommandExecutionResult{
		OK: semantic.GetOk(), Error: semantic.GetError(), State: coordinationStateFromPrivate(semantic.GetState()),
	}
	if semantic.FacilityResult != nil {
		facilityResult, err := facilityOperationResultFromPrivate(semantic.FacilityResult, *result.FacilityResult)
		if err != nil {
			return ResolveCommandExecutionResult{
				Error: "facility operation result could not be represented by the private contract",
				State: domain.CloneMasterCoordinationState(result.State),
			}
		}
		routed.FacilityResult = facilityResult
	}
	return routed
}

func facilityOperationResultToPrivate(result domain.FacilityOperationResult) (*privatev1.FacilityOperationResult, error) {
	semantic := &privatev1.FacilityOperationResult{
		Ok:                        result.OK,
		Changed:                   result.Changed,
		CorrelationId:             result.CorrelationID,
		Failure:                   facilityFailureCodeToPrivate(result.Failure),
		SessionRevision:           result.SessionRevision,
		PreviousFacilityRevision:  result.PreviousFacilityRevision,
		ResultingFacilityRevision: result.ResultingFacilityRevision,
		AffectedDeviceIds:         slices.Clone(result.AffectedDeviceIDs),
		AffectedConditionIds:      slices.Clone(result.AffectedConditionIDs),
		AuthoringRevision:         result.AuthoringRevision,
	}
	for _, reference := range result.ResetCommands {
		semantic.ResetCommands = append(semantic.ResetCommands, &privatev1.CommandReference{
			TerminalId: reference.TerminalID, CommandId: reference.CommandID,
		})
	}
	if result.Issues != nil {
		semantic.Issues = make([]*privatev1.FacilityIssue, len(result.Issues))
		for index, issue := range result.Issues {
			semantic.Issues[index] = facilityIssueToPrivate(issue)
		}
	}
	if result.Session != nil {
		session, err := sessionservice.SessionToProto(*result.Session)
		if err != nil {
			return nil, fmt.Errorf("mapping facility operation session: %w", err)
		}
		semantic.Session = session
	}
	return semantic, nil
}

func facilityOperationResultFromPrivate(
	result *privatev1.FacilityOperationResult,
	template domain.FacilityOperationResult,
) (*domain.FacilityOperationResult, error) {
	if result == nil {
		return nil, nil
	}
	failure := facilityFailureCodeFromPrivate(result.GetFailure())
	if result.GetFailure() == privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_UNSPECIFIED && template.Failure == "" {
		failure = ""
	}
	native := &domain.FacilityOperationResult{
		OK:                        result.GetOk(),
		Changed:                   result.GetChanged(),
		CorrelationID:             result.GetCorrelationId(),
		Failure:                   failure,
		SessionRevision:           result.GetSessionRevision(),
		PreviousFacilityRevision:  result.GetPreviousFacilityRevision(),
		ResultingFacilityRevision: result.GetResultingFacilityRevision(),
		AffectedDeviceIDs:         slices.Clone(result.GetAffectedDeviceIds()),
		AffectedConditionIDs:      slices.Clone(result.GetAffectedConditionIds()),
		AuthoringRevision:         result.GetAuthoringRevision(),
	}
	for _, reference := range result.GetResetCommands() {
		native.ResetCommands = append(native.ResetCommands, domain.CommandReference{
			TerminalID: reference.GetTerminalId(), CommandID: reference.GetCommandId(),
		})
	}
	if result.Issues != nil {
		native.Issues = make([]domain.FacilityIssue, len(result.Issues))
		for index, issue := range result.Issues {
			native.Issues[index] = facilityIssueFromPrivate(issue)
		}
	}
	if result.Session != nil {
		sessionTemplate := domain.Session{}
		if template.Session != nil {
			sessionTemplate = *template.Session
		}
		session, err := sessionservice.SessionFromProto(result.Session, sessionTemplate)
		if err != nil {
			return nil, fmt.Errorf("mapping facility operation session: %w", err)
		}
		restoreSessionNativeShape(&session, sessionTemplate)
		native.Session = &session
	}
	return native, nil
}

func facilityIssueToPrivate(issue domain.FacilityIssue) *privatev1.FacilityIssue {
	semantic := &privatev1.FacilityIssue{
		Code:       facilityFailureCodeToPrivate(issue.Code),
		EntityKind: issue.EntityKind,
	}
	if issue.EntityID != nil {
		semantic.EntityId = new(*issue.EntityID)
	}
	if issue.ReferenceKind != nil {
		semantic.ReferenceKind = new(*issue.ReferenceKind)
	}
	if issue.ReferenceID != nil {
		semantic.ReferenceId = new(*issue.ReferenceID)
	}
	return semantic
}

func facilityIssueFromPrivate(issue *privatev1.FacilityIssue) domain.FacilityIssue {
	if issue == nil {
		return domain.FacilityIssue{}
	}
	native := domain.FacilityIssue{
		Code:       facilityFailureCodeFromPrivate(issue.GetCode()),
		EntityKind: issue.GetEntityKind(),
	}
	if issue.EntityId != nil {
		native.EntityID = new(issue.GetEntityId())
	}
	if issue.ReferenceKind != nil {
		native.ReferenceKind = new(issue.GetReferenceKind())
	}
	if issue.ReferenceId != nil {
		native.ReferenceID = new(issue.GetReferenceId())
	}
	return native
}

func facilityPreviewRequestToPrivate(preview domain.FacilityPreview) (*privatev1.PreviewFacilityRequest, error) {
	semantic := &privatev1.PreviewFacilityRequest{
		ExpectedFacilityRevision:  preview.ExpectedFacilityRevision,
		ExpectedAuthoringRevision: preview.ExpectedAuthoringRevision,
		TerminalId:                preview.TerminalID,
	}
	switch {
	case preview.DeviceState != nil && preview.Condition == nil:
		semantic.Preview = &privatev1.PreviewFacilityRequest_DeviceState{
			DeviceState: &privatev1.PreviewFacilityDeviceState{
				DeviceId: preview.DeviceState.DeviceID,
				StateId:  preview.DeviceState.StateID,
			},
		}
	case preview.DeviceState == nil && preview.Condition != nil:
		semantic.Preview = &privatev1.PreviewFacilityRequest_Condition{
			Condition: &privatev1.PreviewFacilityCondition{
				ConditionId: preview.Condition.ConditionID,
				Active:      preview.Condition.Active,
			},
		}
	default:
		return nil, fmt.Errorf("exactly one facility preview variant is required")
	}
	return semantic, nil
}

func facilityPreviewRequestFromPrivate(request *privatev1.PreviewFacilityRequest) (domain.FacilityPreview, error) {
	if request == nil {
		return domain.FacilityPreview{}, fmt.Errorf("facility preview request is required")
	}
	preview := domain.FacilityPreview{
		ExpectedFacilityRevision:  request.GetExpectedFacilityRevision(),
		ExpectedAuthoringRevision: request.GetExpectedAuthoringRevision(),
		TerminalID:                request.GetTerminalId(),
	}
	switch variant := request.GetPreview().(type) {
	case *privatev1.PreviewFacilityRequest_DeviceState:
		if variant.DeviceState == nil {
			return domain.FacilityPreview{}, fmt.Errorf("facility device-state preview is required")
		}
		preview.DeviceState = &domain.FacilityDeviceStatePreview{
			DeviceID: variant.DeviceState.GetDeviceId(),
			StateID:  variant.DeviceState.GetStateId(),
		}
	case *privatev1.PreviewFacilityRequest_Condition:
		if variant.Condition == nil {
			return domain.FacilityPreview{}, fmt.Errorf("facility condition preview is required")
		}
		preview.Condition = &domain.FacilityConditionPreview{
			ConditionID: variant.Condition.GetConditionId(),
			Active:      variant.Condition.GetActive(),
		}
	default:
		return domain.FacilityPreview{}, fmt.Errorf("facility preview variant is required")
	}
	return preview, nil
}

func facilityPreviewResultToPrivate(result controlservice.FacilityPreviewResult) *privatev1.PreviewFacilityResult {
	semantic := &privatev1.PreviewFacilityResult{
		Ok:               result.OK,
		Failure:          facilityFailureCodeToPrivate(result.Failure),
		FacilityRevision: result.FacilityRevision,
		Terminal:         playerservice.LiveToProto(result.Terminal),
		Current:          playerservice.LiveToProto(result.Current),
	}
	for _, difference := range result.Differences {
		semantic.Differences = append(semantic.Differences, previewDifferenceToPrivate(difference))
	}
	if result.Issues != nil {
		semantic.Issues = make([]*privatev1.FacilityIssue, len(result.Issues))
		for index, issue := range result.Issues {
			semantic.Issues[index] = facilityIssueToPrivate(issue)
		}
	}
	return semantic
}

func facilityPreviewResultFromPrivate(result *privatev1.PreviewFacilityResult) (controlservice.FacilityPreviewResult, error) {
	if result == nil {
		return controlservice.FacilityPreviewResult{}, fmt.Errorf("facility preview result is required")
	}
	failure := facilityFailureCodeFromPrivate(result.GetFailure())
	if result.GetOk() && result.GetFailure() == privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_UNSPECIFIED {
		failure = ""
	}
	native := controlservice.FacilityPreviewResult{
		OK:               result.GetOk(),
		Failure:          failure,
		FacilityRevision: result.GetFacilityRevision(),
	}
	if result.Issues != nil {
		native.Issues = make([]domain.FacilityIssue, len(result.Issues))
		for index, issue := range result.Issues {
			native.Issues[index] = facilityIssueFromPrivate(issue)
		}
	}
	if result.Terminal != nil {
		terminal, err := publicLiveStateFromPrivate(result.Terminal)
		if err != nil {
			return controlservice.FacilityPreviewResult{}, fmt.Errorf("mapping facility preview terminal: %w", err)
		}
		native.Terminal = terminal
	}
	if result.Current != nil {
		current, err := publicLiveStateFromPrivate(result.Current)
		if err != nil {
			return controlservice.FacilityPreviewResult{}, fmt.Errorf("mapping facility preview current terminal: %w", err)
		}
		native.Current = current
	}
	for _, difference := range result.GetDifferences() {
		native.Differences = append(native.Differences, previewDifferenceFromPrivate(difference))
	}
	return native, nil
}

// clonePointer returns a detached copy of an optional value.
func clonePointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	return new(*value)
}

func previewDifferenceToPrivate(difference live.PreviewDifference) *privatev1.PreviewDifference {
	return &privatev1.PreviewDifference{
		Kind: previewDifferenceKindToPrivate(difference.Kind), NodeId: difference.NodeID,
		BlockId: clonePointer(difference.BlockID), Before: clonePointer(difference.Before), After: clonePointer(difference.After),
	}
}

func previewDifferenceFromPrivate(difference *privatev1.PreviewDifference) live.PreviewDifference {
	native := live.PreviewDifference{
		Kind: previewDifferenceKindFromPrivate(difference.GetKind()), NodeID: difference.GetNodeId(),
	}
	if difference.BlockId != nil {
		native.BlockID = new(difference.GetBlockId())
	}
	if difference.Before != nil {
		native.Before = new(difference.GetBefore())
	}
	if difference.After != nil {
		native.After = new(difference.GetAfter())
	}
	return native
}

var previewDifferenceKinds = map[live.PreviewDifferenceKind]privatev1.PreviewDifferenceKind{
	live.PreviewDifferenceNameChanged:        privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_NAME_CHANGED,
	live.PreviewDifferenceTextChanged:        privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_TEXT_CHANGED,
	live.PreviewDifferenceAppears:            privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_APPEARS,
	live.PreviewDifferenceDisappears:         privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_DISAPPEARS,
	live.PreviewDifferenceBecomesAvailable:   privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_BECOMES_AVAILABLE,
	live.PreviewDifferenceBecomesUnavailable: privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_BECOMES_UNAVAILABLE,
}

func previewDifferenceKindToPrivate(kind live.PreviewDifferenceKind) privatev1.PreviewDifferenceKind {
	return previewDifferenceKinds[kind]
}

func previewDifferenceKindFromPrivate(kind privatev1.PreviewDifferenceKind) live.PreviewDifferenceKind {
	for native, semantic := range previewDifferenceKinds {
		if semantic == kind {
			return native
		}
	}
	return ""
}

func authoringSaveRequestToPrivate(request controlservice.AuthoringSaveRequest) (*privatev1.SaveAuthoringRequest, error) {
	session, err := sessionservice.SessionToProto(request.Candidate)
	if err != nil {
		return nil, fmt.Errorf("mapping authoring candidate: %w", err)
	}
	return &privatev1.SaveAuthoringRequest{
		Session: session, ExpectedAuthoringRevision: request.ExpectedAuthoringRevision, CorrelationId: request.CorrelationID,
	}, nil
}

func authoringSaveRequestFromPrivate(
	request *privatev1.SaveAuthoringRequest,
	template domain.Session,
) (controlservice.AuthoringSaveRequest, error) {
	if request == nil || request.Session == nil {
		return controlservice.AuthoringSaveRequest{}, fmt.Errorf("authoring session is required")
	}
	candidate, err := sessionservice.SessionFromProto(request.Session, template)
	if err != nil {
		return controlservice.AuthoringSaveRequest{}, fmt.Errorf("mapping authoring candidate: %w", err)
	}
	restoreSessionNativeShape(&candidate, template)
	return controlservice.AuthoringSaveRequest{
		Candidate: candidate, ExpectedAuthoringRevision: request.GetExpectedAuthoringRevision(),
		CorrelationID: request.GetCorrelationId(),
	}, nil
}

func routeSceneResetRequest(payload SceneResetPayload) controlservice.SceneResetRequest {
	semantic := &privatev1.ResetSceneRequest{
		ExpectedSessionRevision:  payload.ExpectedSessionRevision,
		ExpectedFacilityRevision: payload.ExpectedFacilityRevision,
		CorrelationId:            payload.CorrelationID,
	}
	return controlservice.SceneResetRequest{
		ExpectedSessionRevision:  semantic.GetExpectedSessionRevision(),
		ExpectedFacilityRevision: semantic.GetExpectedFacilityRevision(),
		CorrelationID:            semantic.GetCorrelationId(),
	}
}

func routePresentationRequest(payload PresentationPayload) PresentationPayload {
	semantic := &privatev1.DescribePresentationRequest{ExpectedAuthoringRevision: payload.ExpectedAuthoringRevision}
	return PresentationPayload{ExpectedAuthoringRevision: semantic.GetExpectedAuthoringRevision()}
}

func presentationResultToPrivate(result PresentationResult) *privatev1.DescribePresentationResult {
	semantic := &privatev1.DescribePresentationResult{
		Ok: result.OK, Failure: facilityFailureCodeToPrivate(result.Failure),
		SessionRevision: result.SessionRevision, FacilityRevision: result.FacilityRevision,
		AuthoringRevision: result.AuthoringRevision,
	}
	for _, terminal := range result.Terminals {
		nodes := make([]*privatev1.NodePresentation, len(terminal.Nodes))
		for index, node := range terminal.Nodes {
			nodes[index] = nodePresentationToPrivate(node)
		}
		semantic.Terminals = append(semantic.Terminals, &privatev1.TerminalPresentation{
			TerminalId: terminal.TerminalID, Nodes: nodes,
		})
	}
	return semantic
}

func presentationResultFromPrivate(result *privatev1.DescribePresentationResult) PresentationResult {
	failure := facilityFailureCodeFromPrivate(result.GetFailure())
	if result.GetFailure() == privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_UNSPECIFIED {
		failure = ""
	}
	native := PresentationResult{
		OK: result.GetOk(), Failure: failure, SessionRevision: result.GetSessionRevision(),
		FacilityRevision: result.GetFacilityRevision(), AuthoringRevision: result.GetAuthoringRevision(),
		Terminals: make([]live.TerminalExplanation, len(result.GetTerminals())),
	}
	for index, terminal := range result.GetTerminals() {
		nodes := make([]live.NodeExplanation, len(terminal.GetNodes()))
		for nodeIndex, node := range terminal.GetNodes() {
			nodes[nodeIndex] = nodePresentationFromPrivate(node)
		}
		native.Terminals[index] = live.TerminalExplanation{TerminalID: terminal.GetTerminalId(), Nodes: nodes}
	}
	return native
}

func nodePresentationToPrivate(node live.NodeExplanation) *privatev1.NodePresentation {
	semantic := &privatev1.NodePresentation{
		NodeId: node.NodeID, PlayerName: node.PlayerName, Visible: node.Visible, Available: clonePointer(node.Available),
		NameRules:         presentationRulesToPrivate(node.NameRules),
		VisibilityRules:   presentationRulesToPrivate(node.VisibilityRules),
		AvailabilityRules: presentationRulesToPrivate(node.AvailabilityRules),
	}
	for _, block := range node.Blocks {
		semantic.Blocks = append(semantic.Blocks, &privatev1.BlockPresentation{
			BlockId: block.BlockID, PlayerText: block.PlayerText, TextRules: presentationRulesToPrivate(block.TextRules),
		})
	}
	return semantic
}

func nodePresentationFromPrivate(node *privatev1.NodePresentation) live.NodeExplanation {
	native := live.NodeExplanation{
		NodeID: node.GetNodeId(), PlayerName: node.GetPlayerName(), Visible: node.GetVisible(),
		NameRules:         presentationRulesFromPrivate(node.GetNameRules()),
		VisibilityRules:   presentationRulesFromPrivate(node.GetVisibilityRules()),
		AvailabilityRules: presentationRulesFromPrivate(node.GetAvailabilityRules()),
	}
	if node.Available != nil {
		native.Available = new(node.GetAvailable())
	}
	for _, block := range node.GetBlocks() {
		native.Blocks = append(native.Blocks, live.BlockExplanation{
			BlockID: block.GetBlockId(), PlayerText: block.GetPlayerText(),
			TextRules: presentationRulesFromPrivate(block.GetTextRules()),
		})
	}
	return native
}

func presentationRulesToPrivate(rules []live.PresentationRule) []*privatev1.PresentationRule {
	semantic := make([]*privatev1.PresentationRule, len(rules))
	for index, rule := range rules {
		value := &privatev1.PresentationRule{
			Kind: presentationRuleKinds[rule.Kind], Precedence: rule.Precedence,
			ConditionHolds: rule.ConditionHolds, PlayersSee: rule.PlayersSee,
		}
		switch condition := rule.Condition; {
		case condition.DeviceState != nil:
			value.Condition = &privatev1.PresentationRule_DeviceState{DeviceState: &persistencev1.FacilityStateEquality{
				DeviceId: condition.DeviceState.DeviceID, StateId: condition.DeviceState.StateID,
			}}
		case condition.CommandExecuted != nil:
			value.Condition = &privatev1.PresentationRule_CommandExecuted{CommandExecuted: &privatev1.CommandExecutedCondition{
				TerminalId: condition.CommandExecuted.TerminalID, CommandId: condition.CommandExecuted.CommandID,
			}}
		case condition.DiagnosticActive != nil:
			value.Condition = &privatev1.PresentationRule_DiagnosticActive{DiagnosticActive: &privatev1.DiagnosticActiveCondition{
				ConditionId: condition.DiagnosticActive.ConditionID,
			}}
		}
		if effect, ok := presentationRuleEffects[rule.Effect]; ok {
			value.Value = &privatev1.PresentationRule_Effect{Effect: effect}
		} else {
			value.Value = &privatev1.PresentationRule_Text{Text: rule.Text}
		}
		semantic[index] = value
	}
	return semantic
}

func presentationRulesFromPrivate(rules []*privatev1.PresentationRule) []live.PresentationRule {
	native := make([]live.PresentationRule, len(rules))
	for index, rule := range rules {
		value := live.PresentationRule{
			Precedence: rule.GetPrecedence(), ConditionHolds: rule.GetConditionHolds(), PlayersSee: rule.GetPlayersSee(),
		}
		for kind, semantic := range presentationRuleKinds {
			if semantic == rule.GetKind() {
				value.Kind = kind
			}
		}
		switch condition := rule.GetCondition().(type) {
		case *privatev1.PresentationRule_DeviceState:
			value.Condition.DeviceState = &domain.FacilityStateEquality{
				DeviceID: condition.DeviceState.GetDeviceId(), StateID: condition.DeviceState.GetStateId(),
			}
		case *privatev1.PresentationRule_CommandExecuted:
			value.Condition.CommandExecuted = &live.CommandExecutedCondition{
				TerminalID: condition.CommandExecuted.GetTerminalId(), CommandID: condition.CommandExecuted.GetCommandId(),
			}
		case *privatev1.PresentationRule_DiagnosticActive:
			value.Condition.DiagnosticActive = &live.DiagnosticActiveCondition{
				ConditionID: condition.DiagnosticActive.GetConditionId(),
			}
		}
		switch ruleValue := rule.GetValue().(type) {
		case *privatev1.PresentationRule_Text:
			value.Text = ruleValue.Text
		case *privatev1.PresentationRule_Effect:
			for effect, semantic := range presentationRuleEffects {
				if semantic == ruleValue.Effect {
					value.Effect = effect
				}
			}
		}
		native[index] = value
	}
	return native
}

var presentationRuleKinds = map[live.PresentationRuleKind]privatev1.PresentationRuleKind{
	live.PresentationRuleKindAuthoredName:               privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_AUTHORED_NAME,
	live.PresentationRuleKindNameAfterExecution:         privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_NAME_AFTER_EXECUTION,
	live.PresentationRuleKindStateName:                  privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_STATE_NAME,
	live.PresentationRuleKindStateVisibility:            privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_STATE_VISIBILITY,
	live.PresentationRuleKindDiagnosticForcedVisibility: privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_DIAGNOSTIC_FORCED_VISIBILITY,
	live.PresentationRuleKindStateAvailability:          privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_STATE_AVAILABILITY,
	live.PresentationRuleKindDiagnosticCapabilityBlock:  privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_DIAGNOSTIC_CAPABILITY_BLOCK,
	live.PresentationRuleKindInitialText:                privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_INITIAL_TEXT,
	live.PresentationRuleKindTextAfterExecution:         privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_TEXT_AFTER_EXECUTION,
	live.PresentationRuleKindStateText:                  privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_STATE_TEXT,
	live.PresentationRuleKindDiagnosticSubstitution:     privatev1.PresentationRuleKind_PRESENTATION_RULE_KIND_DIAGNOSTIC_SUBSTITUTION,
}

var presentationRuleEffects = map[live.PresentationRuleEffect]privatev1.PresentationRuleEffect{
	live.PresentationRuleEffectVisible:     privatev1.PresentationRuleEffect_PRESENTATION_RULE_EFFECT_VISIBLE,
	live.PresentationRuleEffectAvailable:   privatev1.PresentationRuleEffect_PRESENTATION_RULE_EFFECT_AVAILABLE,
	live.PresentationRuleEffectUnavailable: privatev1.PresentationRuleEffect_PRESENTATION_RULE_EFFECT_UNAVAILABLE,
}

func facilityDeviceResetRequestToPrivate(request controlservice.FacilityDeviceResetRequest) *privatev1.ResetFacilityDeviceRequest {
	return &privatev1.ResetFacilityDeviceRequest{
		DeviceId:                 request.DeviceID,
		ExpectedFacilityRevision: request.ExpectedFacilityRevision,
		CorrelationId:            request.CorrelationID,
	}
}

func facilityDeviceResetRequestFromPrivate(request *privatev1.ResetFacilityDeviceRequest) controlservice.FacilityDeviceResetRequest {
	if request == nil {
		return controlservice.FacilityDeviceResetRequest{}
	}
	return controlservice.FacilityDeviceResetRequest{
		DeviceID:                 request.GetDeviceId(),
		ExpectedFacilityRevision: request.GetExpectedFacilityRevision(),
		CorrelationID:            request.GetCorrelationId(),
	}
}

func facilityDeviceTransitionRequestToPrivate(
	request controlservice.FacilityDeviceTransitionRequest,
) *privatev1.ApplyFacilityDeviceTransitionRequest {
	return &privatev1.ApplyFacilityDeviceTransitionRequest{
		DeviceId:                 request.DeviceID,
		TransitionId:             request.TransitionID,
		ExpectedFacilityRevision: request.ExpectedFacilityRevision,
		CorrelationId:            request.CorrelationID,
	}
}

func facilityDeviceTransitionRequestFromPrivate(
	request *privatev1.ApplyFacilityDeviceTransitionRequest,
) controlservice.FacilityDeviceTransitionRequest {
	if request == nil {
		return controlservice.FacilityDeviceTransitionRequest{}
	}
	return controlservice.FacilityDeviceTransitionRequest{
		DeviceID:                 request.GetDeviceId(),
		TransitionID:             request.GetTransitionId(),
		ExpectedFacilityRevision: request.GetExpectedFacilityRevision(),
		CorrelationID:            request.GetCorrelationId(),
	}
}

func facilityDeviceForceRequestToPrivate(
	request controlservice.FacilityDeviceForceRequest,
) *privatev1.ForceFacilityDeviceStateRequest {
	return &privatev1.ForceFacilityDeviceStateRequest{
		DeviceId:                 request.DeviceID,
		StateId:                  request.StateID,
		ExpectedFacilityRevision: request.ExpectedFacilityRevision,
		CorrelationId:            request.CorrelationID,
	}
}

func facilityDeviceForceRequestFromPrivate(
	request *privatev1.ForceFacilityDeviceStateRequest,
) controlservice.FacilityDeviceForceRequest {
	if request == nil {
		return controlservice.FacilityDeviceForceRequest{}
	}
	return controlservice.FacilityDeviceForceRequest{
		DeviceID:                 request.GetDeviceId(),
		StateID:                  request.GetStateId(),
		ExpectedFacilityRevision: request.GetExpectedFacilityRevision(),
		CorrelationID:            request.GetCorrelationId(),
	}
}

func facilityConditionActiveRequestToPrivate(
	request controlservice.FacilityConditionActiveRequest,
) *privatev1.SetFacilityConditionActiveRequest {
	return &privatev1.SetFacilityConditionActiveRequest{
		ConditionId:              request.ConditionID,
		Active:                   request.Active,
		ExpectedFacilityRevision: request.ExpectedFacilityRevision,
		CorrelationId:            request.CorrelationID,
	}
}

func facilityConditionActiveRequestFromPrivate(
	request *privatev1.SetFacilityConditionActiveRequest,
) controlservice.FacilityConditionActiveRequest {
	if request == nil {
		return controlservice.FacilityConditionActiveRequest{}
	}
	return controlservice.FacilityConditionActiveRequest{
		ConditionID:              request.GetConditionId(),
		Active:                   request.GetActive(),
		ExpectedFacilityRevision: request.GetExpectedFacilityRevision(),
		CorrelationID:            request.GetCorrelationId(),
	}
}

type facilityDependencyInspectionRequest struct {
	Target                   *domain.FacilityEntityReference
	ExpectedSessionRevision  uint64
	ExpectedFacilityRevision uint64
}

func facilityDependencyInspectionRequestToPrivate(request facilityDependencyInspectionRequest) *privatev1.InspectFacilityDependenciesRequest {
	semantic := &privatev1.InspectFacilityDependenciesRequest{
		ExpectedSessionRevision:  request.ExpectedSessionRevision,
		ExpectedFacilityRevision: request.ExpectedFacilityRevision,
	}
	if request.Target != nil {
		semantic.Target = facilityEntityReferenceToPrivate(*request.Target)
	}
	return semantic
}

func facilityDependencyInspectionRequestFromPrivate(request *privatev1.InspectFacilityDependenciesRequest) facilityDependencyInspectionRequest {
	if request == nil {
		return facilityDependencyInspectionRequest{}
	}
	native := facilityDependencyInspectionRequest{
		ExpectedSessionRevision:  request.GetExpectedSessionRevision(),
		ExpectedFacilityRevision: request.GetExpectedFacilityRevision(),
	}
	if request.Target != nil {
		target := facilityEntityReferenceFromPrivate(request.Target)
		native.Target = &target
	}
	return native
}

type facilityDependencyInspectionResult struct {
	OK               bool
	Failure          domain.FacilityFailureCode
	Issues           []domain.FacilityIssue
	SessionRevision  uint64
	FacilityRevision uint64
	Report           *domain.FacilityDependencyReport
}

func facilityDependencyInspectionResultToPrivate(result facilityDependencyInspectionResult) *privatev1.InspectFacilityDependenciesResult {
	semantic := &privatev1.InspectFacilityDependenciesResult{
		Ok:               result.OK,
		Failure:          facilityFailureCodeToPrivate(result.Failure),
		SessionRevision:  result.SessionRevision,
		FacilityRevision: result.FacilityRevision,
	}
	if result.Issues != nil {
		semantic.Issues = make([]*privatev1.FacilityIssue, len(result.Issues))
		for index, issue := range result.Issues {
			semantic.Issues[index] = facilityIssueToPrivate(issue)
		}
	}
	if result.Report != nil {
		semantic.Report = facilityDependencyReportToPrivate(*result.Report)
	}
	return semantic
}

func facilityDependencyInspectionResultFromPrivate(result *privatev1.InspectFacilityDependenciesResult) facilityDependencyInspectionResult {
	if result == nil {
		return facilityDependencyInspectionResult{}
	}
	failure := facilityFailureCodeFromPrivate(result.GetFailure())
	if result.GetOk() && result.GetFailure() == privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_UNSPECIFIED {
		failure = ""
	}
	native := facilityDependencyInspectionResult{
		OK:               result.GetOk(),
		Failure:          failure,
		SessionRevision:  result.GetSessionRevision(),
		FacilityRevision: result.GetFacilityRevision(),
	}
	if result.Issues != nil {
		native.Issues = make([]domain.FacilityIssue, len(result.Issues))
		for index, issue := range result.Issues {
			native.Issues[index] = facilityIssueFromPrivate(issue)
		}
	}
	if result.Report != nil {
		report := facilityDependencyReportFromPrivate(result.Report)
		native.Report = &report
	}
	return native
}

func facilityDependencyReportToPrivate(report domain.FacilityDependencyReport) *privatev1.FacilityDependencyReport {
	semantic := &privatev1.FacilityDependencyReport{Target: facilityEntityReferenceToPrivate(report.Target)}
	if report.Dependencies != nil {
		semantic.Dependencies = make([]*privatev1.FacilityDependency, len(report.Dependencies))
		for index, dependency := range report.Dependencies {
			semantic.Dependencies[index] = facilityDependencyToPrivate(dependency)
		}
	}
	return semantic
}

func facilityDependencyReportFromPrivate(report *privatev1.FacilityDependencyReport) domain.FacilityDependencyReport {
	if report == nil {
		return domain.FacilityDependencyReport{}
	}
	native := domain.FacilityDependencyReport{Target: facilityEntityReferenceFromPrivate(report.Target)}
	if report.Dependencies != nil {
		native.Dependencies = make([]domain.FacilityDependency, len(report.Dependencies))
		for index, dependency := range report.Dependencies {
			native.Dependencies[index] = facilityDependencyFromPrivate(dependency)
		}
	}
	return native
}

func facilityEntityReferenceToPrivate(reference domain.FacilityEntityReference) *privatev1.FacilityEntityReference {
	semantic := &privatev1.FacilityEntityReference{
		Kind:     facilityEntityKindToPrivate(reference.Kind),
		EntityId: reference.EntityID,
	}
	if reference.OwnerID != nil {
		semantic.OwnerId = new(*reference.OwnerID)
	}
	return semantic
}

func facilityEntityReferenceFromPrivate(reference *privatev1.FacilityEntityReference) domain.FacilityEntityReference {
	if reference == nil {
		return domain.FacilityEntityReference{}
	}
	native := domain.FacilityEntityReference{
		Kind:     facilityEntityKindFromPrivate(reference.GetKind()),
		EntityID: reference.GetEntityId(),
	}
	if reference.OwnerId != nil {
		native.OwnerID = new(reference.GetOwnerId())
	}
	return native
}

func facilityDependencyToPrivate(dependency domain.FacilityDependency) *privatev1.FacilityDependency {
	semantic := &privatev1.FacilityDependency{
		Kind:     facilityDependencyKindToPrivate(dependency.Kind),
		SourceId: dependency.SourceID,
		TargetId: dependency.TargetID,
		Property: dependency.Property,
	}
	if dependency.TerminalID != nil {
		semantic.TerminalId = new(*dependency.TerminalID)
	}
	return semantic
}

func facilityDependencyFromPrivate(dependency *privatev1.FacilityDependency) domain.FacilityDependency {
	if dependency == nil {
		return domain.FacilityDependency{}
	}
	native := domain.FacilityDependency{
		Kind:     facilityDependencyKindFromPrivate(dependency.GetKind()),
		SourceID: dependency.GetSourceId(),
		TargetID: dependency.GetTargetId(),
		Property: dependency.GetProperty(),
	}
	if dependency.TerminalId != nil {
		native.TerminalID = new(dependency.GetTerminalId())
	}
	return native
}

func routeResolveTerminalNavigationResult(result ResolveTerminalNavigationResult) ResolveTerminalNavigationResult {
	semantic := &privatev1.ResolveTerminalNavigationResult{Ok: result.OK, State: coordinationStateToPrivate(result.State)}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	return ResolveTerminalNavigationResult{
		OK: semantic.GetOk(), Error: semantic.GetError(), State: coordinationStateFromPrivate(semantic.GetState()),
	}
}

func terminalSwitchResultToPrivate(result TerminalSwitchCommandResult) *privatev1.TerminalSwitchResult {
	semantic := &privatev1.TerminalSwitchResult{Ok: result.OK, State: coordinationStateToPrivate(result.State), Status: terminalSwitchStatusToPrivate(result.Status)}
	if result.Error != "" {
		semantic.Error = &result.Error
	}
	if result.SwitchID != "" {
		value := string(result.SwitchID)
		semantic.SwitchId = &value
	}
	return semantic
}

func routeTerminalSwitchResult(result TerminalSwitchCommandResult) TerminalSwitchCommandResult {
	semantic := terminalSwitchResultToPrivate(result)
	return TerminalSwitchCommandResult{
		OK: semantic.GetOk(), Error: semantic.GetError(), Status: terminalSwitchStatusFromPrivate(semantic.GetStatus()),
		SwitchID: domain.SwitchID(semantic.GetSwitchId()), State: coordinationStateFromPrivate(semantic.GetState()),
	}
}

func routeServerInfoEvent(info domain.ServerInfo) domain.ServerInfo {
	semantic := &privatev1.ServerInformationEvent{ServerInfo: serverInfoToPrivate(info)}
	return serverInfoFromPrivate(semantic.GetServerInfo())
}

func routeClientCountEvent(count int) int {
	semantic := &privatev1.ClientCountEvent{ClientCount: uint32(max(count, 0))}
	return int(semantic.GetClientCount())
}

func routeHackStateEvent(state *domain.PublicHackState) *domain.PublicHackState {
	semantic := &privatev1.HackStateEvent{HackState: publicHackToPrivate(state)}
	return publicHackFromPrivate(semantic.GetHackState())
}

func routeCoordinationEvent(state *domain.MasterCoordinationState) *domain.MasterCoordinationState {
	semantic := &privatev1.CoordinationStateEvent{CoordinationState: coordinationStateToPrivate(state)}
	return coordinationStateFromPrivate(semantic.GetCoordinationState())
}

func routeSessionStateEvent(event SessionStateEvent) SessionStateEvent {
	semantic := &privatev1.SessionStateEvent{Revision: event.Revision}
	if event.Session != nil {
		semantic.Session, _ = sessionservice.SessionToProto(*event.Session)
	}
	if change := event.AuthoringChange; change != nil {
		semantic.AuthoringChange = &privatev1.AuthoringChangeAttribution{
			Actor: facilityChangeActorToPrivate(change.Actor), Label: change.Label,
			PreviousAuthoringRevision: change.PreviousAuthoringRevision, AuthoringRevision: change.AuthoringRevision,
		}
	}
	if change := event.DocumentChange; change != nil {
		semantic.DocumentChange = &privatev1.SessionDocumentChange{
			Opened: change.Opened, FilePath: change.FilePath, AuthoringRevision: change.AuthoringRevision,
		}
	}
	routed := SessionStateEvent{Revision: semantic.GetRevision()}
	if change := semantic.GetDocumentChange(); change != nil {
		routed.DocumentChange = &SessionDocumentChange{
			Opened: change.GetOpened(), FilePath: change.GetFilePath(), AuthoringRevision: change.GetAuthoringRevision(),
		}
	}
	if change := semantic.GetAuthoringChange(); change != nil {
		routed.AuthoringChange = &AuthoringChangeAttribution{
			Actor: facilityChangeActorFromPrivate(change.GetActor()), Label: change.GetLabel(),
			PreviousAuthoringRevision: change.GetPreviousAuthoringRevision(), AuthoringRevision: change.GetAuthoringRevision(),
		}
	}
	if semantic.Session != nil {
		template := domain.Session{}
		if event.Session != nil {
			template = *event.Session
		}
		if value, err := sessionservice.SessionFromProto(semantic.Session, template); err == nil {
			restoreSessionNativeShape(&value, template)
			routed.Session = &value
		}
	}
	return routed
}

// facilityChangeActorToPrivate maps an actor to its private contract value;
// an unknown actor stays unspecified, which reads as the Overseer.
func facilityChangeActorToPrivate(actor domain.FacilityChangeActor) privatev1.FacilityChangeActor {
	switch actor {
	case domain.FacilityChangeActorOverseer:
		return privatev1.FacilityChangeActor_FACILITY_CHANGE_ACTOR_OVERSEER
	case domain.FacilityChangeActorAgent:
		return privatev1.FacilityChangeActor_FACILITY_CHANGE_ACTOR_AGENT
	default:
		return privatev1.FacilityChangeActor_FACILITY_CHANGE_ACTOR_UNSPECIFIED
	}
}

// facilityChangeActorFromPrivate maps a private actor back; UNSPECIFIED
// reads as the Overseer, so changes from before feature 043 keep their
// meaning.
func facilityChangeActorFromPrivate(actor privatev1.FacilityChangeActor) domain.FacilityChangeActor {
	if actor == privatev1.FacilityChangeActor_FACILITY_CHANGE_ACTOR_AGENT {
		return domain.FacilityChangeActorAgent
	}
	return domain.FacilityChangeActorOverseer
}

func restoreSessionNativeShape(session *domain.Session, template domain.Session) {
	if session == nil {
		return
	}
	for index := range session.Terminals {
		for templateIndex := range template.Terminals {
			if template.Terminals[templateIndex].ID != session.Terminals[index].ID {
				continue
			}
			if template.Terminals[templateIndex].CommandStates != nil && session.Terminals[index].CommandStates == nil {
				session.Terminals[index].CommandStates = make(map[string]domain.CommandExecutionState)
			}
			restoreContentNodeNativeShape(&session.Terminals[index].Root, template.Terminals[templateIndex].Root)
			break
		}
	}
}

func restoreContentNodeNativeShape(node *domain.ContentNode, template domain.ContentNode) {
	if node == nil {
		return
	}
	if template.Children == nil {
		node.Children = nil
		return
	}
	for index := range node.Children {
		if index < len(template.Children) {
			restoreContentNodeNativeShape(&node.Children[index], template.Children[index])
		}
	}
}

func coordinationStateToPrivate(state *domain.MasterCoordinationState) *privatev1.CoordinationState {
	if state == nil {
		return nil
	}
	result := &privatev1.CoordinationState{
		Roster:          make([]*privatev1.CharacterState, 0, len(state.Roster)),
		LogicalSessions: make([]*privatev1.LogicalSessionState, 0, len(state.Sessions)),
		Revision:        state.Revision,
		PlayerConfig:    playerConfigMetadataToPrivate(state.PlayerConfig),
	}
	if state.FacilityRevision != nil {
		result.FacilityRevision = new(*state.FacilityRevision)
	}
	for _, entry := range state.Roster {
		mapped := &privatev1.CharacterState{
			CharacterId:         string(entry.ID),
			DisplayName:         entry.Name,
			Intelligence:        int32(entry.Intelligence),
			HackerPerkAvailable: entry.HackerPerkAvailable,
		}
		if entry.ClaimedBySessionID != nil {
			value := string(*entry.ClaimedBySessionID)
			mapped.LogicalSessionId = &value
		}
		result.Roster = append(result.Roster, mapped)
	}
	for _, session := range state.Sessions {
		mapped := &privatev1.LogicalSessionState{LogicalSessionId: string(session.ID), FallbackName: session.FallbackName, Connected: session.Connected, Role: playerRoleToPrivate(session.Role)}
		if session.Connected {
			mapped.ActiveStreams = 1
		}
		if session.Character != nil {
			value := string(session.Character.ID)
			mapped.CharacterId = &value
		}
		result.LogicalSessions = append(result.LogicalSessions, mapped)
	}
	if state.Broadcast != nil {
		result.Broadcast = &privatev1.BroadcastState{BroadcastId: string(state.Broadcast.ID), Revision: state.Revision}
		if state.Broadcast.ControllerSessionID != nil {
			value := string(*state.Broadcast.ControllerSessionID)
			result.Broadcast.ActiveControllerSessionId = &value
		}
		if state.Broadcast.ActiveTerminalID != nil {
			value := *state.Broadcast.ActiveTerminalID
			result.Broadcast.ActiveTerminalId = &value
		}
	}
	if state.PendingSwitch != nil {
		targetID := ""
		if state.PendingSwitch.TargetTerminalID != nil {
			targetID = *state.PendingSwitch.TargetTerminalID
		}
		result.PendingTerminalSwitch = &privatev1.PendingTerminalSwitch{
			SwitchId: string(state.PendingSwitch.SwitchID), TerminalId: targetID,
			BroadcastId: string(state.PendingSwitch.BroadcastID), SourceTerminalId: state.PendingSwitch.SourceTerminalID,
		}
		if state.PendingSwitch.TargetTerminalID != nil {
			value := *state.PendingSwitch.TargetTerminalID
			result.PendingTerminalSwitch.TargetTerminalId = &value
		}
	}
	if state.PendingCommandExecution != nil {
		pending := state.PendingCommandExecution
		result.PendingCommandExecution = &privatev1.PendingCommandExecution{
			RequestId: pending.RequestID, BroadcastId: string(pending.BroadcastID),
			TerminalId: pending.TerminalID, CommandId: pending.CommandID,
			CommandName: pending.CommandName, ConfirmationText: pending.ConfirmationText,
			CommandMode:    string(pending.Mode),
			FacilityAction: pendingFacilityActionSummaryToPrivate(pending.FacilityAction),
		}
	}
	if state.PendingTerminalNavigation != nil {
		pending := state.PendingTerminalNavigation
		result.PendingTerminalNavigation = &privatev1.PendingTerminalNavigation{
			RequestId: pending.RequestID, BroadcastId: string(pending.BroadcastID),
			Direction:        terminalNavigationDirectionToPrivate(pending.Direction),
			SourceTerminalId: pending.SourceTerminalID, SourceTerminalName: pending.SourceTerminalName,
			CommandId: pending.CommandID, CommandName: pending.CommandName,
			TargetTerminalId: pending.TargetTerminalID, TargetTerminalName: pending.TargetTerminalName,
			RouteDepth: pending.RouteDepth,
		}
	}
	if state.TerminalNavigationNotice != nil {
		notice := state.TerminalNavigationNotice
		result.TerminalNavigationNotice = &privatev1.TerminalNavigationNotice{
			Reason: terminalNavigationNoticeToPrivate(notice.Reason), SourceTerminalId: notice.SourceTerminalID, CommandId: notice.CommandID,
		}
		if notice.TargetTerminalID != nil {
			value := *notice.TargetTerminalID
			result.TerminalNavigationNotice.TargetTerminalId = &value
		}
	}
	if len(state.FacilityChanges) > 0 {
		result.FacilityChanges = make([]*privatev1.FacilityChange, len(state.FacilityChanges))
		for index, change := range state.FacilityChanges {
			result.FacilityChanges[index] = facilityChangeToPrivate(change)
		}
	}
	return result
}

func coordinationStateFromPrivate(state *privatev1.CoordinationState) *domain.MasterCoordinationState {
	if state == nil {
		return nil
	}
	result := &domain.MasterCoordinationState{Revision: state.GetRevision(), PlayerConfig: playerConfigMetadataFromPrivate(state.GetPlayerConfig())}
	if state.FacilityRevision != nil {
		result.FacilityRevision = new(state.GetFacilityRevision())
	}
	for _, entry := range state.GetRoster() {
		mapped := domain.MasterRosterEntry{
			ID:                  domain.CharacterID(entry.GetCharacterId()),
			Name:                entry.GetDisplayName(),
			Intelligence:        int(entry.GetIntelligence()),
			HackerPerkAvailable: entry.GetHackerPerkAvailable(),
		}
		if entry.LogicalSessionId != nil {
			value := domain.LogicalSessionID(entry.GetLogicalSessionId())
			mapped.ClaimedBySessionID = &value
		}
		result.Roster = append(result.Roster, mapped)
	}
	for _, session := range state.GetLogicalSessions() {
		mapped := domain.MasterSessionEntry{
			ID: domain.LogicalSessionID(session.GetLogicalSessionId()), FallbackName: session.GetFallbackName(),
			Connected: session.GetConnected(), Role: playerRoleFromPrivate(session.GetRole()),
		}
		if session.CharacterId != nil {
			characterID := domain.CharacterID(session.GetCharacterId())
			mapped.Character = &domain.PlayerCharacter{ID: characterID}
			for _, roster := range result.Roster {
				if roster.ID == characterID {
					mapped.Character.Name = roster.Name
					break
				}
			}
		}
		result.Sessions = append(result.Sessions, mapped)
	}
	if state.Broadcast != nil {
		result.Broadcast = &domain.MasterBroadcastState{ID: domain.BroadcastID(state.Broadcast.GetBroadcastId())}
		if state.Broadcast.ActiveControllerSessionId != nil {
			value := domain.LogicalSessionID(state.Broadcast.GetActiveControllerSessionId())
			result.Broadcast.ControllerSessionID = &value
		}
		if state.Broadcast.ActiveTerminalId != nil {
			value := state.Broadcast.GetActiveTerminalId()
			result.Broadcast.ActiveTerminalID = &value
		}
	}
	if state.PendingTerminalSwitch != nil {
		pending := state.PendingTerminalSwitch
		result.PendingSwitch = &domain.MasterPendingSwitch{
			SwitchID: domain.SwitchID(pending.GetSwitchId()), BroadcastID: domain.BroadcastID(pending.GetBroadcastId()),
			SourceTerminalID: pending.GetSourceTerminalId(),
		}
		if pending.TargetTerminalId != nil {
			value := pending.GetTargetTerminalId()
			result.PendingSwitch.TargetTerminalID = &value
		}
	}
	if state.PendingCommandExecution != nil {
		pending := state.PendingCommandExecution
		result.PendingCommandExecution = &domain.MasterPendingCommandExecution{
			RequestID: pending.GetRequestId(), BroadcastID: domain.BroadcastID(pending.GetBroadcastId()),
			TerminalID: pending.GetTerminalId(), CommandID: pending.GetCommandId(),
			CommandName: pending.GetCommandName(), Mode: domain.CommandApprovalMode(pending.GetCommandMode()),
			ConfirmationText: pending.GetConfirmationText(), FacilityAction: pendingFacilityActionSummaryFromPrivate(pending.GetFacilityAction()),
		}
	}
	if state.PendingTerminalNavigation != nil {
		pending := state.PendingTerminalNavigation
		result.PendingTerminalNavigation = &domain.MasterPendingTerminalNavigation{
			RequestID: pending.GetRequestId(), BroadcastID: domain.BroadcastID(pending.GetBroadcastId()),
			Direction:        terminalNavigationDirectionFromPrivate(pending.GetDirection()),
			SourceTerminalID: pending.GetSourceTerminalId(), SourceTerminalName: pending.GetSourceTerminalName(),
			CommandID: pending.GetCommandId(), CommandName: pending.GetCommandName(),
			TargetTerminalID: pending.GetTargetTerminalId(), TargetTerminalName: pending.GetTargetTerminalName(),
			RouteDepth: pending.GetRouteDepth(),
		}
	}
	if state.TerminalNavigationNotice != nil {
		notice := state.TerminalNavigationNotice
		result.TerminalNavigationNotice = &domain.MasterTerminalNavigationNotice{
			Reason: terminalNavigationNoticeFromPrivate(notice.GetReason()), SourceTerminalID: notice.GetSourceTerminalId(), CommandID: notice.GetCommandId(),
		}
		if notice.TargetTerminalId != nil {
			value := notice.GetTargetTerminalId()
			result.TerminalNavigationNotice.TargetTerminalID = &value
		}
	}
	if len(state.GetFacilityChanges()) > 0 {
		result.FacilityChanges = make([]domain.FacilityChange, len(state.GetFacilityChanges()))
		for index, change := range state.GetFacilityChanges() {
			result.FacilityChanges[index] = facilityChangeFromPrivate(change)
		}
	}
	return result
}

// facilityChangeToPrivate maps one feed entry. It maps the first set variant,
// because the domain entry carries exactly one.
func facilityChangeToPrivate(change domain.FacilityChange) *privatev1.FacilityChange {
	result := &privatev1.FacilityChange{
		Sequence:         change.Sequence,
		DeviceId:         change.DeviceID,
		OccurredAtUnixMs: change.OccurredAtUnixMs,
		Actor:            facilityChangeActorToPrivate(change.Actor),
	}
	switch {
	case change.Transition != nil:
		result.Change = &privatev1.FacilityChange_Transition{Transition: &privatev1.FacilityChangeTransition{
			TransitionId: change.Transition.TransitionID,
			FromStateId:  change.Transition.FromStateID,
			ToStateId:    change.Transition.ToStateID,
		}}
	case change.Forced != nil:
		result.Change = &privatev1.FacilityChange_Forced{Forced: &privatev1.FacilityChangeForced{
			FromStateId: change.Forced.FromStateID,
			ToStateId:   change.Forced.ToStateID,
		}}
	case change.Fault != nil:
		result.Change = &privatev1.FacilityChange_Fault{Fault: &privatev1.FacilityChangeFault{
			ConditionId: change.Fault.ConditionID,
			Active:      change.Fault.Active,
		}}
	case change.Reset != nil:
		result.Change = &privatev1.FacilityChange_Reset_{Reset_: &privatev1.FacilityChangeReset{
			FromStateId:  change.Reset.FromStateID,
			ToStateId:    change.Reset.ToStateID,
			ConditionIds: slices.Clone(change.Reset.ConditionIDs),
		}}
	case change.SceneReset != nil:
		result.Change = &privatev1.FacilityChange_SceneReset{SceneReset: &privatev1.FacilityChangeSceneReset{
			FromStateId:  change.SceneReset.FromStateID,
			ToStateId:    change.SceneReset.ToStateID,
			ConditionIds: slices.Clone(change.SceneReset.ConditionIDs),
		}}
	case change.PlayerCommand != nil:
		result.Change = &privatev1.FacilityChange_PlayerCommand{PlayerCommand: &privatev1.FacilityChangePlayerCommand{
			TerminalId:   change.PlayerCommand.TerminalID,
			CommandId:    change.PlayerCommand.CommandID,
			TransitionId: change.PlayerCommand.TransitionID,
			FromStateId:  change.PlayerCommand.FromStateID,
			ToStateId:    change.PlayerCommand.ToStateID,
		}}
	case change.PlayerRefusal != nil:
		result.Change = &privatev1.FacilityChange_PlayerRefusal{PlayerRefusal: &privatev1.FacilityChangePlayerRefusal{
			TerminalId:   change.PlayerRefusal.TerminalID,
			CommandId:    change.PlayerRefusal.CommandID,
			Reason:       facilityChangeRefusalReasonToPrivate(change.PlayerRefusal.Reason),
			EntryId:      change.PlayerRefusal.EntryID,
			Capability:   facilityCapabilityToPrivate(change.PlayerRefusal.Capability),
			ConditionIds: slices.Clone(change.PlayerRefusal.ConditionIDs),
			Attempts:     change.PlayerRefusal.Attempts,
		}}
	}
	return result
}

// facilityChangeFromPrivate maps one feed entry back. An unspecified actor
// stays empty, as player entries carry it, and the Overseer renders an
// Overseer-side entry without an actor as its own.
func facilityChangeFromPrivate(change *privatev1.FacilityChange) domain.FacilityChange {
	result := domain.FacilityChange{
		Sequence:         change.GetSequence(),
		DeviceID:         change.GetDeviceId(),
		OccurredAtUnixMs: change.GetOccurredAtUnixMs(),
	}
	if actor := change.GetActor(); actor != privatev1.FacilityChangeActor_FACILITY_CHANGE_ACTOR_UNSPECIFIED {
		result.Actor = facilityChangeActorFromPrivate(actor)
	}
	switch variant := change.GetChange().(type) {
	case *privatev1.FacilityChange_Transition:
		result.Transition = &domain.FacilityChangeTransition{
			TransitionID: variant.Transition.GetTransitionId(),
			FromStateID:  variant.Transition.GetFromStateId(),
			ToStateID:    variant.Transition.GetToStateId(),
		}
	case *privatev1.FacilityChange_Forced:
		result.Forced = &domain.FacilityChangeForced{
			FromStateID: variant.Forced.GetFromStateId(),
			ToStateID:   variant.Forced.GetToStateId(),
		}
	case *privatev1.FacilityChange_Fault:
		result.Fault = &domain.FacilityChangeFault{
			ConditionID: variant.Fault.GetConditionId(),
			Active:      variant.Fault.GetActive(),
		}
	case *privatev1.FacilityChange_Reset_:
		result.Reset = &domain.FacilityChangeReset{
			FromStateID:  variant.Reset_.GetFromStateId(),
			ToStateID:    variant.Reset_.GetToStateId(),
			ConditionIDs: slices.Clone(variant.Reset_.GetConditionIds()),
		}
	case *privatev1.FacilityChange_SceneReset:
		result.SceneReset = &domain.FacilityChangeReset{
			FromStateID:  variant.SceneReset.GetFromStateId(),
			ToStateID:    variant.SceneReset.GetToStateId(),
			ConditionIDs: slices.Clone(variant.SceneReset.GetConditionIds()),
		}
	case *privatev1.FacilityChange_PlayerCommand:
		result.PlayerCommand = &domain.FacilityChangePlayerCommand{
			TerminalID:   variant.PlayerCommand.GetTerminalId(),
			CommandID:    variant.PlayerCommand.GetCommandId(),
			TransitionID: variant.PlayerCommand.GetTransitionId(),
			FromStateID:  variant.PlayerCommand.GetFromStateId(),
			ToStateID:    variant.PlayerCommand.GetToStateId(),
		}
	case *privatev1.FacilityChange_PlayerRefusal:
		result.PlayerRefusal = &domain.FacilityChangePlayerRefusal{
			TerminalID:   variant.PlayerRefusal.GetTerminalId(),
			CommandID:    variant.PlayerRefusal.GetCommandId(),
			Reason:       facilityChangeRefusalReasonFromPrivate(variant.PlayerRefusal.GetReason()),
			EntryID:      variant.PlayerRefusal.GetEntryId(),
			Capability:   facilityCapabilityFromPrivate(variant.PlayerRefusal.GetCapability()),
			ConditionIDs: slices.Clone(variant.PlayerRefusal.GetConditionIds()),
			Attempts:     variant.PlayerRefusal.GetAttempts(),
		}
	}
	return result
}

func facilityChangeRefusalReasonToPrivate(reason domain.FacilityChangeRefusalReason) privatev1.FacilityChangeRefusalReason {
	switch reason {
	case domain.FacilityChangeRefusalDeclined:
		return privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_DECLINED
	case domain.FacilityChangeRefusalPreconditionFailed:
		return privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_PRECONDITION_FAILED
	case domain.FacilityChangeRefusalTransitionUnavailable:
		return privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_TRANSITION_UNAVAILABLE
	case domain.FacilityChangeRefusalFaultBlocked:
		return privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_FAULT_BLOCKED
	case domain.FacilityChangeRefusalStale:
		return privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_STALE
	case domain.FacilityChangeRefusalWithdrawn:
		return privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_WITHDRAWN
	case domain.FacilityChangeRefusalFailed:
		return privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_FAILED
	default:
		return privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_UNSPECIFIED
	}
}

func facilityChangeRefusalReasonFromPrivate(reason privatev1.FacilityChangeRefusalReason) domain.FacilityChangeRefusalReason {
	switch reason {
	case privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_DECLINED:
		return domain.FacilityChangeRefusalDeclined
	case privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_PRECONDITION_FAILED:
		return domain.FacilityChangeRefusalPreconditionFailed
	case privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_TRANSITION_UNAVAILABLE:
		return domain.FacilityChangeRefusalTransitionUnavailable
	case privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_FAULT_BLOCKED:
		return domain.FacilityChangeRefusalFaultBlocked
	case privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_STALE:
		return domain.FacilityChangeRefusalStale
	case privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_WITHDRAWN:
		return domain.FacilityChangeRefusalWithdrawn
	case privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_FAILED:
		return domain.FacilityChangeRefusalFailed
	default:
		return domain.FacilityChangeRefusalUnspecified
	}
}

func facilityCapabilityToPrivate(capability domain.FacilityCapability) persistencev1.FacilityCapability {
	switch capability {
	case domain.FacilityCapabilityExecuteCommand:
		return persistencev1.FacilityCapability_FACILITY_CAPABILITY_EXECUTE_COMMAND
	case domain.FacilityCapabilityViewEntry:
		return persistencev1.FacilityCapability_FACILITY_CAPABILITY_VIEW_ENTRY
	case domain.FacilityCapabilityHack:
		return persistencev1.FacilityCapability_FACILITY_CAPABILITY_HACK
	case domain.FacilityCapabilityTerminalTransition:
		return persistencev1.FacilityCapability_FACILITY_CAPABILITY_TERMINAL_TRANSITION
	case domain.FacilityCapabilityRunRecoveryProgram:
		return persistencev1.FacilityCapability_FACILITY_CAPABILITY_RUN_RECOVERY_PROGRAM
	default:
		return persistencev1.FacilityCapability_FACILITY_CAPABILITY_UNSPECIFIED
	}
}

func facilityCapabilityFromPrivate(capability persistencev1.FacilityCapability) domain.FacilityCapability {
	switch capability {
	case persistencev1.FacilityCapability_FACILITY_CAPABILITY_EXECUTE_COMMAND:
		return domain.FacilityCapabilityExecuteCommand
	case persistencev1.FacilityCapability_FACILITY_CAPABILITY_VIEW_ENTRY:
		return domain.FacilityCapabilityViewEntry
	case persistencev1.FacilityCapability_FACILITY_CAPABILITY_HACK:
		return domain.FacilityCapabilityHack
	case persistencev1.FacilityCapability_FACILITY_CAPABILITY_TERMINAL_TRANSITION:
		return domain.FacilityCapabilityTerminalTransition
	case persistencev1.FacilityCapability_FACILITY_CAPABILITY_RUN_RECOVERY_PROGRAM:
		return domain.FacilityCapabilityRunRecoveryProgram
	default:
		return domain.FacilityCapabilityUnspecified
	}
}

func pendingFacilityActionSummaryToPrivate(action *domain.PendingFacilityAction) *privatev1.PendingFacilityActionSummary {
	if action == nil {
		return nil
	}
	result := &privatev1.PendingFacilityActionSummary{
		ExpectedFacilityRevision: action.ExpectedFacilityRevision,
		ConditionIds:             slices.Clone(action.AffectedConditionIDs),
	}
	if action.TransitionRequests != nil {
		result.DeviceIds = make([]string, len(action.TransitionRequests))
		for index, transition := range action.TransitionRequests {
			result.DeviceIds[index] = transition.DeviceID
		}
	}
	if action.RecoveryProgramID != nil {
		result.RecoveryProgramId = new(*action.RecoveryProgramID)
	}
	return result
}

func pendingFacilityActionSummaryFromPrivate(summary *privatev1.PendingFacilityActionSummary) *domain.PendingFacilityAction {
	if summary == nil {
		return nil
	}
	result := &domain.PendingFacilityAction{
		ExpectedFacilityRevision: summary.GetExpectedFacilityRevision(),
		AffectedConditionIDs:     slices.Clone(summary.GetConditionIds()),
	}
	if summary.DeviceIds != nil {
		result.TransitionRequests = make([]domain.FacilityTransitionRequest, len(summary.DeviceIds))
		for index, deviceID := range summary.DeviceIds {
			result.TransitionRequests[index].DeviceID = deviceID
		}
	}
	if summary.RecoveryProgramId != nil {
		result.RecoveryProgramID = new(summary.GetRecoveryProgramId())
	}
	return result
}

func terminalNavigationDirectionToPrivate(direction domain.TerminalNavigationDirection) playerv1.TerminalNavigationDirection {
	switch direction {
	case domain.TerminalNavigationForward:
		return playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_FORWARD
	case domain.TerminalNavigationReturn:
		return playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_RETURN
	default:
		return playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_UNSPECIFIED
	}
}

func terminalNavigationDirectionFromPrivate(direction playerv1.TerminalNavigationDirection) domain.TerminalNavigationDirection {
	switch direction {
	case playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_FORWARD:
		return domain.TerminalNavigationForward
	case playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_RETURN:
		return domain.TerminalNavigationReturn
	default:
		return ""
	}
}

func terminalNavigationNoticeToPrivate(reason domain.TerminalNavigationNoticeReason) privatev1.TerminalNavigationNoticeReason {
	switch reason {
	case domain.TerminalNavigationNoticeTargetMissing:
		return privatev1.TerminalNavigationNoticeReason_TERMINAL_NAVIGATION_NOTICE_REASON_TARGET_MISSING
	case domain.TerminalNavigationNoticeSelfTarget:
		return privatev1.TerminalNavigationNoticeReason_TERMINAL_NAVIGATION_NOTICE_REASON_SELF_TARGET
	case domain.TerminalNavigationNoticeCommandStale:
		return privatev1.TerminalNavigationNoticeReason_TERMINAL_NAVIGATION_NOTICE_REASON_COMMAND_STALE
	case domain.TerminalNavigationNoticeTargetChanged:
		return privatev1.TerminalNavigationNoticeReason_TERMINAL_NAVIGATION_NOTICE_REASON_TARGET_CHANGED
	default:
		return privatev1.TerminalNavigationNoticeReason_TERMINAL_NAVIGATION_NOTICE_REASON_UNSPECIFIED
	}
}

func terminalNavigationNoticeFromPrivate(reason privatev1.TerminalNavigationNoticeReason) domain.TerminalNavigationNoticeReason {
	switch reason {
	case privatev1.TerminalNavigationNoticeReason_TERMINAL_NAVIGATION_NOTICE_REASON_TARGET_MISSING:
		return domain.TerminalNavigationNoticeTargetMissing
	case privatev1.TerminalNavigationNoticeReason_TERMINAL_NAVIGATION_NOTICE_REASON_SELF_TARGET:
		return domain.TerminalNavigationNoticeSelfTarget
	case privatev1.TerminalNavigationNoticeReason_TERMINAL_NAVIGATION_NOTICE_REASON_COMMAND_STALE:
		return domain.TerminalNavigationNoticeCommandStale
	case privatev1.TerminalNavigationNoticeReason_TERMINAL_NAVIGATION_NOTICE_REASON_TARGET_CHANGED:
		return domain.TerminalNavigationNoticeTargetChanged
	default:
		return ""
	}
}

func serverInfoToPrivate(info domain.ServerInfo) *privatev1.ServerInformation {
	localURL := info.LocalURL
	if localURL == "" && !info.Tunnel {
		localURL = info.URL
	}
	result := &privatev1.ServerInformation{LocalUrl: localURL, TunnelEnabled: info.Tunnel, Ip: info.IP, Port: int32(info.Port), Url: info.URL}
	if info.Tunnel && info.URL != "" {
		result.PublicUrl = &info.URL
	}
	if info.TunnelError != "" {
		result.TunnelError = &info.TunnelError
	}
	return result
}

func serverInfoFromPrivate(info *privatev1.ServerInformation) domain.ServerInfo {
	if info == nil {
		return domain.ServerInfo{}
	}
	result := domain.ServerInfo{IP: info.GetIp(), Port: int(info.GetPort()), URL: info.GetUrl(), LocalURL: info.GetLocalUrl(), Tunnel: info.GetTunnelEnabled(), TunnelError: info.GetTunnelError()}
	return result
}

func playerConfigMetadataToPrivate(metadata *domain.PlayerConfigMetadata) *privatev1.PlayerConfigMetadata {
	if metadata == nil {
		return nil
	}
	return &privatev1.PlayerConfigMetadata{Status: metadata.Status, FilePath: metadata.FilePath, Version: int32(metadata.Version), Name: metadata.Name}
}

func playerConfigMetadataFromPrivate(metadata *privatev1.PlayerConfigMetadata) *domain.PlayerConfigMetadata {
	if metadata == nil {
		return nil
	}
	return &domain.PlayerConfigMetadata{Status: metadata.GetStatus(), FilePath: metadata.GetFilePath(), Version: int(metadata.GetVersion()), Name: metadata.GetName()}
}

func publicHackToPrivate(state *domain.PublicHackState) *playerv1.PublicHackState {
	if state == nil {
		return nil
	}
	result := &playerv1.PublicHackState{
		Level: int32(state.Level), WordLength: int32(state.WordLength), AttemptsMax: int32(state.AttemptsMax),
		AttemptsLeft: int32(state.AttemptsLeft), Solved: state.Solved, Failed: state.Failed, Log: append([]string(nil), state.Log...),
	}
	for _, column := range state.Columns {
		mapped := &playerv1.PublicHackColumn{Addresses: append([]string(nil), column.Addresses...), Text: column.Text}
		for _, word := range column.Words {
			mapped.Words = append(mapped.Words, &playerv1.PublicHackWord{Id: word.ID, Start: int32(word.Start), Length: int32(word.Length)})
		}
		result.Columns = append(result.Columns, mapped)
	}
	for _, pattern := range state.Patterns {
		result.Patterns = append(result.Patterns, &playerv1.PublicHackPattern{PatternId: pattern.ID, Row: int32(pattern.Row), Start: int32(pattern.Start), End: int32(pattern.End), Used: pattern.Used})
	}
	return result
}

func publicHackFromPrivate(state *playerv1.PublicHackState) *domain.PublicHackState {
	if state == nil {
		return nil
	}
	result := &domain.PublicHackState{
		Level: int(state.GetLevel()), WordLength: int(state.GetWordLength()), AttemptsMax: int(state.GetAttemptsMax()),
		AttemptsLeft: int(state.GetAttemptsLeft()), Solved: state.GetSolved(), Failed: state.GetFailed(), Log: append([]string(nil), state.GetLog()...),
	}
	for _, column := range state.GetColumns() {
		mapped := domain.HackColumn{Addresses: append([]string(nil), column.GetAddresses()...), Text: column.GetText()}
		for _, word := range column.GetWords() {
			mapped.Words = append(mapped.Words, domain.HackWord{ID: word.GetId(), Start: int(word.GetStart()), Length: int(word.GetLength())})
		}
		result.Columns = append(result.Columns, mapped)
	}
	for _, pattern := range state.GetPatterns() {
		result.Patterns = append(result.Patterns, domain.PublicHackPattern{ID: pattern.GetPatternId(), Row: int(pattern.GetRow()), Start: int(pattern.GetStart()), End: int(pattern.GetEnd()), Used: pattern.GetUsed()})
	}
	return result
}

func playerRoleToPrivate(role domain.PlayerRole) playerv1.PlayerRole {
	switch role {
	case domain.PlayerRoleUnassigned:
		return playerv1.PlayerRole_PLAYER_ROLE_UNASSIGNED
	case domain.PlayerRoleActive:
		return playerv1.PlayerRole_PLAYER_ROLE_ACTIVE
	case domain.PlayerRoleObserver:
		return playerv1.PlayerRole_PLAYER_ROLE_OBSERVER
	default:
		return playerv1.PlayerRole_PLAYER_ROLE_UNSPECIFIED
	}
}

func playerRoleFromPrivate(role playerv1.PlayerRole) domain.PlayerRole {
	switch role {
	case playerv1.PlayerRole_PLAYER_ROLE_UNASSIGNED:
		return domain.PlayerRoleUnassigned
	case playerv1.PlayerRole_PLAYER_ROLE_ACTIVE:
		return domain.PlayerRoleActive
	case playerv1.PlayerRole_PLAYER_ROLE_OBSERVER:
		return domain.PlayerRoleObserver
	default:
		return ""
	}
}

func terminalSwitchStatusToPrivate(status string) privatev1.TerminalSwitchStatus {
	switch status {
	case "activated":
		return privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_ACTIVATED
	case "cleared":
		return privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_CLEARED
	case "pending":
		return privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_PENDING
	case "preserved":
		return privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_PRESERVED
	case "discarded":
		return privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_DISCARDED
	case "cancelled", "canceled":
		return privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_CANCELED
	case "decision-required":
		return privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_DECISION_REQUIRED
	default:
		return privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_UNSPECIFIED
	}
}

func terminalSwitchStatusFromPrivate(status privatev1.TerminalSwitchStatus) string {
	switch status {
	case privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_ACTIVATED:
		return "activated"
	case privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_CLEARED:
		return "cleared"
	case privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_PENDING:
		return "pending"
	case privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_PRESERVED:
		return "preserved"
	case privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_DISCARDED:
		return "discarded"
	case privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_CANCELED:
		return "cancelled"
	case privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_DECISION_REQUIRED:
		return "decision-required"
	default:
		return ""
	}
}

func terminalSwitchChoiceToPrivate(choice domain.TerminalSwitchChoice) (privatev1.TerminalSwitchChoice, error) {
	switch choice {
	case domain.TerminalSwitchPreserve:
		return privatev1.TerminalSwitchChoice_TERMINAL_SWITCH_CHOICE_PRESERVE, nil
	case domain.TerminalSwitchDiscard:
		return privatev1.TerminalSwitchChoice_TERMINAL_SWITCH_CHOICE_DISCARD, nil
	case domain.TerminalSwitchCancel:
		return privatev1.TerminalSwitchChoice_TERMINAL_SWITCH_CHOICE_CANCEL, nil
	default:
		return privatev1.TerminalSwitchChoice_TERMINAL_SWITCH_CHOICE_UNSPECIFIED, fmt.Errorf("unsupported terminal switch choice %q", choice)
	}
}

func terminalSwitchChoiceFromPrivate(choice privatev1.TerminalSwitchChoice) domain.TerminalSwitchChoice {
	switch choice {
	case privatev1.TerminalSwitchChoice_TERMINAL_SWITCH_CHOICE_PRESERVE:
		return domain.TerminalSwitchPreserve
	case privatev1.TerminalSwitchChoice_TERMINAL_SWITCH_CHOICE_DISCARD:
		return domain.TerminalSwitchDiscard
	case privatev1.TerminalSwitchChoice_TERMINAL_SWITCH_CHOICE_CANCEL:
		return domain.TerminalSwitchCancel
	default:
		return ""
	}
}

func commandExecutionDecisionToPrivate(decision domain.CommandExecutionDecision) (privatev1.CommandExecutionDecision, error) {
	switch decision {
	case domain.CommandExecutionApprove:
		return privatev1.CommandExecutionDecision_COMMAND_EXECUTION_DECISION_APPROVE, nil
	case domain.CommandExecutionReject:
		return privatev1.CommandExecutionDecision_COMMAND_EXECUTION_DECISION_REJECT, nil
	default:
		return privatev1.CommandExecutionDecision_COMMAND_EXECUTION_DECISION_UNSPECIFIED, fmt.Errorf("unsupported command execution decision %q", decision)
	}
}

func commandExecutionDecisionFromPrivate(decision privatev1.CommandExecutionDecision) domain.CommandExecutionDecision {
	switch decision {
	case privatev1.CommandExecutionDecision_COMMAND_EXECUTION_DECISION_APPROVE:
		return domain.CommandExecutionApprove
	case privatev1.CommandExecutionDecision_COMMAND_EXECUTION_DECISION_REJECT:
		return domain.CommandExecutionReject
	default:
		return ""
	}
}

func facilityFailureCodeToPrivate(code domain.FacilityFailureCode) privatev1.FacilityFailureCode {
	switch code {
	case domain.FacilityFailureRejected:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_REJECTED
	case domain.FacilityFailureMissingReference:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE
	case domain.FacilityFailureInvalidTransition:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_INVALID_TRANSITION
	case domain.FacilityFailurePreconditionFailed:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_PRECONDITION_FAILED
	case domain.FacilityFailureStaleRevision:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_STALE_REVISION
	case domain.FacilityFailureConflict:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_CONFLICT
	case domain.FacilityFailureDuplicate:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_DUPLICATE
	case domain.FacilityFailureInvalidConfiguration:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_INVALID_CONFIGURATION
	case domain.FacilityFailurePersistenceFailed:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_PERSISTENCE_FAILED
	case domain.FacilityFailureRuntimeContextEnded:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED
	case domain.FacilityFailureUnspecified:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_UNSPECIFIED
	default:
		return privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_UNSPECIFIED
	}
}

func facilityFailureCodeFromPrivate(code privatev1.FacilityFailureCode) domain.FacilityFailureCode {
	switch code {
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_REJECTED:
		return domain.FacilityFailureRejected
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE:
		return domain.FacilityFailureMissingReference
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_INVALID_TRANSITION:
		return domain.FacilityFailureInvalidTransition
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_PRECONDITION_FAILED:
		return domain.FacilityFailurePreconditionFailed
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_STALE_REVISION:
		return domain.FacilityFailureStaleRevision
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_CONFLICT:
		return domain.FacilityFailureConflict
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_DUPLICATE:
		return domain.FacilityFailureDuplicate
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_INVALID_CONFIGURATION:
		return domain.FacilityFailureInvalidConfiguration
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_PERSISTENCE_FAILED:
		return domain.FacilityFailurePersistenceFailed
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED:
		return domain.FacilityFailureRuntimeContextEnded
	case privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_UNSPECIFIED:
		return domain.FacilityFailureUnspecified
	default:
		return domain.FacilityFailureUnspecified
	}
}

func facilityEntityKindToPrivate(kind domain.FacilityEntityKind) privatev1.FacilityEntityKind {
	switch kind {
	case domain.FacilityEntityKindDevice:
		return privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE
	case domain.FacilityEntityKindDeviceState:
		return privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE_STATE
	case domain.FacilityEntityKindDeviceTransition:
		return privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE_TRANSITION
	case domain.FacilityEntityKindCondition:
		return privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_CONDITION
	case domain.FacilityEntityKindRecoveryProgram:
		return privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_RECOVERY_PROGRAM
	case domain.FacilityEntityKindUnspecified:
		return privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_UNSPECIFIED
	default:
		return privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_UNSPECIFIED
	}
}

func facilityEntityKindFromPrivate(kind privatev1.FacilityEntityKind) domain.FacilityEntityKind {
	switch kind {
	case privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE:
		return domain.FacilityEntityKindDevice
	case privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE_STATE:
		return domain.FacilityEntityKindDeviceState
	case privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE_TRANSITION:
		return domain.FacilityEntityKindDeviceTransition
	case privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_CONDITION:
		return domain.FacilityEntityKindCondition
	case privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_RECOVERY_PROGRAM:
		return domain.FacilityEntityKindRecoveryProgram
	case privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_UNSPECIFIED:
		return domain.FacilityEntityKindUnspecified
	default:
		return domain.FacilityEntityKindUnspecified
	}
}

func facilityDependencyKindToPrivate(kind domain.FacilityDependencyKind) privatev1.FacilityDependencyKind {
	switch kind {
	case domain.FacilityDependencyKindTransitionPrecondition:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_TRANSITION_PRECONDITION
	case domain.FacilityDependencyKindTransitionConditionEffect:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_TRANSITION_CONDITION_EFFECT
	case domain.FacilityDependencyKindRecoveryReference:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_RECOVERY_REFERENCE
	case domain.FacilityDependencyKindRecoveryProgramTransition:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_RECOVERY_PROGRAM_TRANSITION
	case domain.FacilityDependencyKindCommandAction:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_COMMAND_ACTION
	case domain.FacilityDependencyKindNameVariant:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_NAME_VARIANT
	case domain.FacilityDependencyKindEntryContentVariant:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_ENTRY_CONTENT_VARIANT
	case domain.FacilityDependencyKindVisibility:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_VISIBILITY
	case domain.FacilityDependencyKindAvailability:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_AVAILABILITY
	case domain.FacilityDependencyKindDiagnosticScope:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_DIAGNOSTIC_SCOPE
	case domain.FacilityDependencyKindDiagnosticEffect:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_DIAGNOSTIC_EFFECT
	case domain.FacilityDependencyKindUnspecified:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_UNSPECIFIED
	default:
		return privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_UNSPECIFIED
	}
}

func facilityDependencyKindFromPrivate(kind privatev1.FacilityDependencyKind) domain.FacilityDependencyKind {
	switch kind {
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_TRANSITION_PRECONDITION:
		return domain.FacilityDependencyKindTransitionPrecondition
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_TRANSITION_CONDITION_EFFECT:
		return domain.FacilityDependencyKindTransitionConditionEffect
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_RECOVERY_REFERENCE:
		return domain.FacilityDependencyKindRecoveryReference
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_RECOVERY_PROGRAM_TRANSITION:
		return domain.FacilityDependencyKindRecoveryProgramTransition
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_COMMAND_ACTION:
		return domain.FacilityDependencyKindCommandAction
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_NAME_VARIANT:
		return domain.FacilityDependencyKindNameVariant
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_ENTRY_CONTENT_VARIANT:
		return domain.FacilityDependencyKindEntryContentVariant
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_VISIBILITY:
		return domain.FacilityDependencyKindVisibility
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_AVAILABILITY:
		return domain.FacilityDependencyKindAvailability
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_DIAGNOSTIC_SCOPE:
		return domain.FacilityDependencyKindDiagnosticScope
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_DIAGNOSTIC_EFFECT:
		return domain.FacilityDependencyKindDiagnosticEffect
	case privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_UNSPECIFIED:
		return domain.FacilityDependencyKindUnspecified
	default:
		return domain.FacilityDependencyKindUnspecified
	}
}

func terminalNavigationDecisionToPrivate(decision domain.TerminalNavigationDecision) (privatev1.TerminalNavigationDecision, error) {
	switch decision {
	case domain.TerminalNavigationApprove:
		return privatev1.TerminalNavigationDecision_TERMINAL_NAVIGATION_DECISION_APPROVE, nil
	case domain.TerminalNavigationReject:
		return privatev1.TerminalNavigationDecision_TERMINAL_NAVIGATION_DECISION_REJECT, nil
	default:
		return privatev1.TerminalNavigationDecision_TERMINAL_NAVIGATION_DECISION_UNSPECIFIED, fmt.Errorf("unsupported terminal navigation decision %q", decision)
	}
}

func terminalNavigationDecisionFromPrivate(decision privatev1.TerminalNavigationDecision) domain.TerminalNavigationDecision {
	switch decision {
	case privatev1.TerminalNavigationDecision_TERMINAL_NAVIGATION_DECISION_APPROVE:
		return domain.TerminalNavigationApprove
	case privatev1.TerminalNavigationDecision_TERMINAL_NAVIGATION_DECISION_REJECT:
		return domain.TerminalNavigationReject
	default:
		return ""
	}
}

// sessionCheckResultToPrivate is the bridge form of a session check: the
// agent's report of the same check, present only when a session was open.
func sessionCheckResultToPrivate(result SessionCheckResult) *agentaccessv1.RunSessionCheckResult {
	if !result.OK {
		return &agentaccessv1.RunSessionCheckResult{}
	}
	return &agentaccessv1.RunSessionCheckResult{Ok: true, Report: agent.SessionCheck{
		OK: true, SessionRevision: result.SessionRevision, AuthoringRevision: result.AuthoringRevision,
		Problems: result.Problems, Notes: result.Notes,
	}.Report()}
}

func sessionCheckResultFromPrivate(semantic *agentaccessv1.RunSessionCheckResult) SessionCheckResult {
	if !semantic.GetOk() {
		return SessionCheckResult{}
	}
	check := agent.SessionCheckFromReport(semantic.GetReport())
	return SessionCheckResult{
		OK: true, SessionRevision: check.SessionRevision, AuthoringRevision: check.AuthoringRevision,
		Problems: check.Problems, Notes: check.Notes,
	}
}

// routeSessionCheckResult routes the native result of «ПРОВЕРИТЬ СЕССИЮ»
// through fallout.terminal.agentaccess.v1.RunSessionCheckResult.
func routeSessionCheckResult(result SessionCheckResult) SessionCheckResult {
	return sessionCheckResultFromPrivate(sessionCheckResultToPrivate(result))
}
