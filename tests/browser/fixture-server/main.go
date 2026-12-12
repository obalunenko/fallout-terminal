package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/live"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/nav"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/player"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/tunnel"
)

const (
	fixtureAddress           = "127.0.0.1:34119"
	fixtureEdgeUsername      = "players"
	fixtureEdgePassword      = "password-long-enough"
	fixtureRandomSeed        = uint64(0x435254)
	fixtureApprovalRequestID = "approval-request-1"
	fixturePlayerRevision    = uint64(41)

	fixtureFacilityTerminalID               = "terminal-facility-security"
	fixtureFacilityCommandID                = "command-open-security-door"
	fixtureFacilityDoorID                   = "device-security-door"
	fixtureFacilityAlarmID                  = "device-security-alarm"
	fixtureFacilityCondition                = "condition-security-authorization"
	fixtureFacilityPowerID                  = "device-primary-power"
	fixtureFacilityCoolingID                = "device-reactor-cooling"
	fixtureFacilityReactorID                = "device-main-reactor"
	fixtureFacilityNetworkID                = "device-operations-network"
	fixtureFacilityOfflineConditionID       = "condition-security-offline"
	fixtureFacilityUnpoweredConditionID     = "condition-reactor-unpowered"
	fixtureFacilityNetworkConditionID       = "condition-network-isolated"
	fixtureFacilityStorageConditionID       = "condition-archive-damaged"
	fixtureFacilityDisplayConditionID       = "condition-reactor-display"
	fixtureFacilityCustomConditionID        = "condition-cooling-contamination"
	fixtureFacilityNetworkRecoveryProgramID = "program-network-recovery"
	fixtureFacilityDiagnosticTerminalID     = "terminal-facility-diagnostics"
	fixtureFacilityDiagnosticRemoteID       = "terminal-facility-diagnostics-remote"

	fixtureFacilityReactorTerminalID     = "terminal-facility-reactor"
	fixtureFacilityMaintenanceTerminalID = "terminal-facility-maintenance"
	fixtureFacilityNetworkTerminalID     = "terminal-facility-network"
	fixtureFacilityArchiveTerminalID     = "terminal-facility-archive"

	fixtureFacilityOperationsGroupID  = "group-facility-operations"
	fixtureFacilityEngineeringGroupID = "group-facility-engineering"
	fixtureFacilityRecordsGroupID     = "group-facility-records"
)

const (
	// fixtureContentTypeHeader is the Content-Type header name.
	fixtureContentTypeHeader = "Content-Type"
	// fixtureJSONContentType is the content type of every JSON response.
	fixtureJSONContentType = "application/json"
	// fixtureHTMLContentType is the content type of every served page.
	fixtureHTMLContentType = "text/html; charset=utf-8"
	// fixtureJavaScriptContentType is the content type of every served script.
	fixtureJavaScriptContentType = "text/javascript; charset=utf-8"
	// fixtureAgentSaveCorrelationID correlates every Claude authoring step.
	fixtureAgentSaveCorrelationID = "agent-save"
	// fixtureInvalidAgentSave refuses an agent-save request whose body is
	// not a usable save.
	fixtureInvalidAgentSave = "invalid agent authoring save"
)

type ids struct{ next atomic.Uint64 }

type fixtureRandom struct {
	mu     sync.Mutex
	state  uint64
	forced []int
}

type fixtureCommandStateStore struct {
	mu            sync.Mutex
	states        map[string]domain.CommandExecutionState
	revision      uint64
	executeWrites int
	failNext      bool
}

// fixtureCanonicalSession is the durable session a fixture store owns: the
// session, the revision of its last durable write, and the runtime-only
// authoring revision. Its methods mirror the session store's authoring
// operations and expect the caller to serialize access.
type fixtureCanonicalSession struct {
	session           domain.Session
	sessionRevision   uint64
	authoringRevision uint64
}

// fixtureFacilityPlayerState is the durable store behind the real
// coordinator: it applies world actions, authoring saves, and scene resets to
// its canonical session.
type fixtureFacilityPlayerState struct {
	mu sync.Mutex
	fixtureCanonicalSession

	scenario string
	// sharedProjection marks the multi-terminal scenario, whose facility the
	// fixture lifecycle projects directly.
	sharedProjection   bool
	resetNavigationFor string
	appliedRequests    map[string]struct{}
	lastRequestID      string
	lastResult         *fixtureFacilityResult
	resolutionAttempts int
	durableWrites      int
	successfulActions  int
	duplicateResults   int
	authoringSaves     int
	sceneResets        int
}

var (
	_ control.FacilityStore     = (*fixtureFacilityPlayerState)(nil)
	_ control.FacilityPlayStore = (*fixtureFacilityPlayerState)(nil)
	_ control.AuthoringStore    = (*fixtureFacilityPlayerState)(nil)
	_ control.SceneResetStore   = (*fixtureFacilityPlayerState)(nil)
)

type fixtureFacilityDiagnosticState struct {
	mu sync.Mutex

	active   bool
	scenario string
	session  domain.Session
	audit    fixtureFacilityDiagnosticAudit
}

type fixtureFacilityDiagnosticAudit struct {
	DurableWrites        int `json:"durableWrites"`
	ApprovedRecoveries   int `json:"approvedRecoveries"`
	ConditionSwitches    int `json:"conditionSwitches"`
	ProjectionReplays    int `json:"projectionReplays"`
	VisualStateMutations int `json:"visualStateMutations"`
}

type fixtureFacilityDiagnosticSnapshot struct {
	ActiveCondition       map[string]string                   `json:"activeCondition"`
	Facility              fixtureFacilitySnapshot             `json:"facility"`
	BlockedCapabilities   []domain.FacilityCapability         `json:"blockedCapabilities"`
	PresentationEffects   []domain.TerminalPresentationEffect `json:"presentationEffects"`
	AuthoredRecordDigest  string                              `json:"authoredRecordDigest"`
	AuthoredContentDigest string                              `json:"authoredContentDigest"`
	Audit                 fixtureFacilityDiagnosticAudit      `json:"audit"`
}

type fixtureFacilityResult struct {
	OK                        bool                       `json:"ok"`
	Changed                   bool                       `json:"changed"`
	CorrelationID             string                     `json:"correlationId"`
	Failure                   domain.FacilityFailureCode `json:"failure"`
	PreviousFacilityRevision  uint64                     `json:"previousFacilityRevision"`
	ResultingFacilityRevision uint64                     `json:"resultingFacilityRevision"`
	AffectedDeviceIDs         []string                   `json:"affectedDeviceIds"`
	AffectedConditionIDs      []string                   `json:"affectedConditionIds"`
}

type fixtureFacilityStateResponse struct {
	Facility           fixtureFacilitySnapshot `json:"facility"`
	LastFacilityResult *fixtureFacilityResult  `json:"lastFacilityResult,omitempty"`
	Audit              fixtureFacilityAudit    `json:"audit"`
}

type fixtureFacilitySnapshot struct {
	Revision        uint64            `json:"revision"`
	DeviceStates    map[string]string `json:"deviceStates"`
	ConditionStates map[string]bool   `json:"conditionStates"`
	DeviceIDs       []string          `json:"deviceIds"`
	TerminalCount   int               `json:"terminalCount"`
	GroupCount      int               `json:"groupCount"`
}

type fixtureFacilityAudit struct {
	ResolutionAttempts     int `json:"resolutionAttempts"`
	DurableWrites          int `json:"durableWrites"`
	SuccessfulWorldActions int `json:"successfulWorldActions"`
	DuplicateResults       int `json:"duplicateResults"`
	AuthoringSaves         int `json:"authoringSaves"`
	SceneResets            int `json:"sceneResets"`
}

// fixtureFacilityAuthoringState is the facility-authoring page's fake session
// store. It has no coordinator: preview and explanation call internal/live
// directly, and the store keeps the device feed and the coordination state
// the page polls itself.
type fixtureFacilityAuthoringState struct {
	mu sync.Mutex
	fixtureCanonicalSession

	saveCalls       int
	repairWrites    int
	previewCalls    int
	resetWrites     int
	publishedEvents int
	nextFailure     string

	feed fixtureFacilityFeed
	// coordinationRevision steps whenever the polled coordination content,
	// held encoded in coordinationContent, changes. A reset keeps it, so an
	// open page takes the next state.
	coordinationRevision uint64
	coordinationContent  []byte
	// playerSessionRevision is the session revision of the newest write a
	// player command made, 0 before any.
	playerSessionRevision uint64
}

// fixtureFacilityChangeLimit is how many recent changes each device's feed
// keeps, as in the coordinator.
const fixtureFacilityChangeLimit = 5

// fixtureFacilityFeed is a fake store's device feed, kept as the coordinator
// keeps its own: the five newest entries per device, stamped with a
// sequence that clearing the feed never reuses.
type fixtureFacilityFeed struct {
	sequence uint64
	changes  map[string][]domain.FacilityChange
}

type fixtureFacilityAuthoringSnapshot struct {
	Facility             *domain.Facility `json:"facility"`
	SaveCalls            int              `json:"saveCalls"`
	RepairWrites         int              `json:"repairWrites"`
	BindingCount         int              `json:"bindingCount"`
	BrokenReferenceCount int              `json:"brokenReferenceCount"`
	SessionRevision      uint64           `json:"sessionRevision"`
	AuthoringRevision    uint64           `json:"authoringRevision"`
	PreviewCalls         int              `json:"previewCalls"`
	ResetWrites          int              `json:"resetWrites"`
	PublishedEvents      int              `json:"publishedEvents"`
}

// fixtureFacilityPreviewRequest mirrors the App's FacilityPreviewPayload.
type fixtureFacilityPreviewRequest struct {
	ExpectedFacilityRevision  uint64                             `json:"expectedFacilityRevision"`
	ExpectedAuthoringRevision uint64                             `json:"expectedAuthoringRevision"`
	TerminalID                string                             `json:"terminalId"`
	DeviceState               *domain.FacilityDeviceStatePreview `json:"deviceState,omitempty"`
	Condition                 *domain.FacilityConditionPreview   `json:"condition,omitempty"`
}

// fixtureFacilityPreviewResult mirrors the App's FacilityPreviewResult.
type fixtureFacilityPreviewResult struct {
	OK               bool                       `json:"ok"`
	Failure          domain.FacilityFailureCode `json:"failure,omitempty"`
	Issues           []domain.FacilityIssue     `json:"issues,omitempty"`
	FacilityRevision uint64                     `json:"facilityRevision"`
	Terminal         *domain.PublicLiveState    `json:"terminal,omitempty"`
	Current          *domain.PublicLiveState    `json:"current,omitempty"`
	Differences      []live.PreviewDifference   `json:"differences,omitempty"`
}

// fixtureAuthoringSaveRequest mirrors the App's AuthoringSavePayload.
type fixtureAuthoringSaveRequest struct {
	Session                   *domain.Session `json:"session"`
	ExpectedAuthoringRevision uint64          `json:"expectedAuthoringRevision"`
	CorrelationID             string          `json:"correlationId"`
}

// fixtureSceneResetRequest mirrors the App's SceneResetPayload.
type fixtureSceneResetRequest struct {
	ExpectedSessionRevision  uint64 `json:"expectedSessionRevision"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// control returns the coordinator's request, made by the Overseer as the
// desktop payload is.
func (request fixtureSceneResetRequest) control() control.SceneResetRequest {
	return control.SceneResetRequest{
		ExpectedSessionRevision: request.ExpectedSessionRevision, ExpectedFacilityRevision: request.ExpectedFacilityRevision,
		CorrelationID: request.CorrelationID,
	}
}

// fixturePresentationRequest mirrors the App's PresentationPayload.
type fixturePresentationRequest struct {
	ExpectedAuthoringRevision uint64 `json:"expectedAuthoringRevision"`
}

// fixturePresentationResult mirrors the App's PresentationResult.
type fixturePresentationResult struct {
	OK                bool                       `json:"ok"`
	Failure           domain.FacilityFailureCode `json:"failure,omitempty"`
	SessionRevision   uint64                     `json:"sessionRevision"`
	FacilityRevision  uint64                     `json:"facilityRevision"`
	AuthoringRevision uint64                     `json:"authoringRevision"`
	Terminals         []live.TerminalExplanation `json:"terminals"`
}

// fixtureOpenedSession is one canonical session as a fixture page opens it,
// with the revisions the Overseer authors against.
type fixtureOpenedSession struct {
	OK                bool           `json:"ok"`
	Session           domain.Session `json:"session"`
	SessionRevision   uint64         `json:"sessionRevision"`
	AuthoringRevision uint64         `json:"authoringRevision"`
}

type fixtureFacilityDeviceResetRequest struct {
	DeviceID                 string `json:"deviceId"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// fixtureFacilityTransitionRequest mirrors the App's
// FacilityDeviceTransitionPayload.
type fixtureFacilityTransitionRequest struct {
	DeviceID                 string `json:"deviceId"`
	TransitionID             string `json:"transitionId"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// control returns the coordinator's request, made by the Overseer.
func (request fixtureFacilityTransitionRequest) control() control.FacilityDeviceTransitionRequest {
	return control.FacilityDeviceTransitionRequest{
		DeviceID: request.DeviceID, TransitionID: request.TransitionID,
		ExpectedFacilityRevision: request.ExpectedFacilityRevision, CorrelationID: request.CorrelationID,
	}
}

// fixtureFacilityForceRequest mirrors the App's FacilityDeviceForcePayload.
type fixtureFacilityForceRequest struct {
	DeviceID                 string `json:"deviceId"`
	StateID                  string `json:"stateId"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// control returns the coordinator's request, made by the Overseer.
func (request fixtureFacilityForceRequest) control() control.FacilityDeviceForceRequest {
	return control.FacilityDeviceForceRequest{
		DeviceID: request.DeviceID, StateID: request.StateID,
		ExpectedFacilityRevision: request.ExpectedFacilityRevision, CorrelationID: request.CorrelationID,
	}
}

// fixtureFacilityConditionActiveRequest mirrors the App's
// FacilityConditionActivePayload.
type fixtureFacilityConditionActiveRequest struct {
	ConditionID              string `json:"conditionId"`
	Active                   bool   `json:"active"`
	ExpectedFacilityRevision uint64 `json:"expectedFacilityRevision"`
	CorrelationID            string `json:"correlationId"`
}

// control returns the coordinator's request, made by the Overseer.
func (request fixtureFacilityConditionActiveRequest) control() control.FacilityConditionActiveRequest {
	return control.FacilityConditionActiveRequest{
		ConditionID: request.ConditionID, Active: request.Active,
		ExpectedFacilityRevision: request.ExpectedFacilityRevision, CorrelationID: request.CorrelationID,
	}
}

// fixturePlayerCommandRequest is a player's request to run one authored
// facility command and the Overseer's decision on it. Only the
// facility-authoring fixture's player route accepts it.
type fixturePlayerCommandRequest struct {
	TerminalID string                          `json:"terminalId"`
	CommandID  string                          `json:"commandId"`
	Decision   domain.CommandExecutionDecision `json:"decision"`
}

// fixturePlayerSessionState is the session-state event the facility-authoring
// fixture publishes after a player command changed the session. Published
// is the session revision of the newest such write, 0 before any.
type fixturePlayerSessionState struct {
	Published uint64         `json:"published"`
	Revision  uint64         `json:"revision"`
	Session   domain.Session `json:"session"`
}

type fixtureFacilityInspectionResult struct {
	OK               bool                             `json:"ok"`
	Failure          domain.FacilityFailureCode       `json:"failure,omitempty"`
	Issues           []domain.FacilityIssue           `json:"issues,omitempty"`
	SessionRevision  uint64                           `json:"sessionRevision"`
	FacilityRevision uint64                           `json:"facilityRevision"`
	Report           *domain.FacilityDependencyReport `json:"report,omitempty"`
}

// fixtureFacilityAuthoringRequest seeds the facility-authoring session from a
// journey. Only the fixture's seeding route accepts it; the Overseer saves
// through fixtureAuthoringSaveRequest.
type fixtureFacilityAuthoringRequest struct {
	Session                  domain.Session `json:"session"`
	ExpectedSessionRevision  uint64         `json:"expectedSessionRevision"`
	ExpectedFacilityRevision uint64         `json:"expectedFacilityRevision"`
	CorrelationID            string         `json:"correlationId"`
}

type fixtureFacilityInspectionRequest struct {
	Target                   domain.FacilityEntityReference `json:"target"`
	ExpectedSessionRevision  uint64                         `json:"expectedSessionRevision"`
	ExpectedFacilityRevision uint64                         `json:"expectedFacilityRevision"`
}

func (state *fixtureFacilityAuthoringState) reset(scenario string) error {
	scenario = strings.TrimSpace(scenario)
	if scenario == "" {
		scenario = "authored"
	}
	if scenario != "empty" && scenario != "referenced-device" && scenario != "authored" && scenario != "operations" {
		return fmt.Errorf("unknown facility authoring scenario %q", scenario)
	}
	session := facilityAuthoringFixtureSession(scenario == "empty")
	if scenario == "operations" {
		for index := range session.Facility.Devices {
			device := &session.Facility.Devices[index]
			if device.ID == fixtureFacilityPowerID || device.ID == fixtureFacilityCoolingID {
				device.CurrentStateID = "online"
			}
		}
		privateRecovery := func() []domain.DiagnosticRecoveryReference {
			return []domain.DiagnosticRecoveryReference{{PrivateOverseerAction: new(true)}}
		}
		capability := func(value domain.FacilityCapability) []domain.DiagnosticEffect {
			return []domain.DiagnosticEffect{{CapabilityBlock: &domain.CapabilityBlockEffect{Capability: value}}}
		}
		session.Facility.Conditions = []domain.DiagnosticCondition{
			{
				ID: fixtureFacilityUnpoweredConditionID, Name: "Reactor controls unpowered",
				Category: domain.DiagnosticConditionCategoryUnpowered,
				Device:   &domain.DiagnosticDeviceScope{DeviceID: fixtureFacilityPowerID},
				Effects:  capability(domain.FacilityCapabilityExecuteCommand), Recovery: privateRecovery(),
			},
			{
				ID: fixtureFacilityCondition, Name: "Security authorization corrupted",
				Category:      domain.DiagnosticConditionCategoryAuthorizationCorrupted,
				Device:        &domain.DiagnosticDeviceScope{DeviceID: fixtureFacilityDoorID},
				InitialActive: false, CurrentActive: true,
				Effects: capability(domain.FacilityCapabilityViewEntry), Recovery: privateRecovery(),
			},
		}
	}
	if err := domain.ValidateSession(session); err != nil {
		return fmt.Errorf("invalid facility authoring fixture: %w", err)
	}
	state.mu.Lock()
	state.fixtureCanonicalSession = fixtureCanonicalSession{session: session, sessionRevision: 1, authoringRevision: 1}
	state.saveCalls = 0
	state.repairWrites = 0
	state.previewCalls = 0
	state.resetWrites = 0
	state.publishedEvents = 0
	state.nextFailure = ""
	state.feed.clear()
	state.playerSessionRevision = 0
	state.mu.Unlock()
	return nil
}

func (state *fixtureFacilityAuthoringState) sessionSnapshot() (domain.Session, uint64) {
	state.mu.Lock()
	defer state.mu.Unlock()
	return domain.CloneSession(state.session), state.sessionRevision
}

func (state *fixtureFacilityAuthoringState) opened() fixtureOpenedSession {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.openedLocked()
}

func (state *fixtureFacilityAuthoringState) inspect(
	request fixtureFacilityInspectionRequest,
) fixtureFacilityInspectionResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	facilityRevision := fixtureSessionFacilityRevision(state.session)
	result := fixtureFacilityInspectionResult{
		SessionRevision: state.sessionRevision, FacilityRevision: facilityRevision,
	}
	if request.ExpectedSessionRevision != state.sessionRevision || request.ExpectedFacilityRevision != facilityRevision {
		result.Failure = domain.FacilityFailureStaleRevision
		return result
	}
	report, issues := domain.BuildFacilityDependencyReport(state.session, request.Target)
	if len(issues) != 0 {
		result.Failure = issues[0].Code
		result.Issues = slices.Clone(issues)
		return result
	}
	result.OK = true
	result.Report = &report
	return result
}

// seed replaces the session for a journey through the fixture's seeding
// route. It checks the session and facility revisions and keeps the
// canonical device and fault values, but unlike saveAuthoring it keeps the
// candidate's command states and terminal groups, so a journey can seed a
// demo copy as it is. A seeded session is an opened one, so its feed starts
// empty.
func (state *fixtureFacilityAuthoringState) seed(
	request fixtureFacilityAuthoringRequest,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	previousFacilityRevision := fixtureSessionFacilityRevision(state.session)
	if request.ExpectedSessionRevision != state.sessionRevision ||
		request.ExpectedFacilityRevision != previousFacilityRevision {
		return state.rejectLocked(request.CorrelationID, domain.FacilityFailureStaleRevision, nil)
	}
	if strings.TrimSpace(request.CorrelationID) == "" {
		return state.rejectLocked(request.CorrelationID, domain.FacilityFailureInvalidConfiguration, nil)
	}

	candidate := domain.CloneSession(request.Session)
	protectFixtureFacilityCurrentValues(state.session.Facility, candidate.Facility)
	if candidate.Facility != nil {
		candidate.Facility.Revision = previousFacilityRevision
	}
	if issues := domain.ValidateFacilityAuthoringCandidate(state.session, candidate); len(issues) != 0 {
		return state.rejectLocked(request.CorrelationID, domain.FacilityFailureInvalidConfiguration, issues)
	}
	before := state.session.Facility
	result := state.commitAuthoredLocked(request.CorrelationID, candidate)
	state.countAuthoredWriteLocked(before, result)
	state.feed.clear()
	return result
}

// saveAuthoring is the Overseer's SaveAuthoring. Every accepted change goes
// live, so it counts as a publication, and drops the feeds of deleted
// devices. A failure set through next-operation applies to it, and it then
// saves nothing.
func (state *fixtureFacilityAuthoringState) saveAuthoring(
	request fixtureAuthoringSaveRequest,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	if failure := state.takeNextFailureLocked(); failure != "" {
		return state.rejectLocked(request.CorrelationID, failure, nil)
	}
	if request.Session == nil {
		return state.rejectLocked(
			request.CorrelationID, domain.FacilityFailureInvalidConfiguration,
			[]domain.FacilityIssue{fixtureAuthoringIssue("session", "")},
		)
	}
	before := state.session.Facility
	result := state.saveAuthoringLocked(*request.Session, request.ExpectedAuthoringRevision, request.CorrelationID)
	state.countAuthoredWriteLocked(before, result)
	if result.Changed {
		state.publishedEvents++
		state.feed.prune(state.session.Facility)
	}
	return result
}

// fixtureAgentSaveRequest is one Claude authoring step: the complete
// candidate, the revision the step is based on, and its undo label.
type fixtureAgentSaveRequest struct {
	Session                   *domain.Session `json:"session"`
	ExpectedAuthoringRevision uint64          `json:"expectedAuthoringRevision"`
	Label                     string          `json:"label"`
}

// fixtureAuthoringChange mirrors the App's AuthoringChangeAttribution.
type fixtureAuthoringChange struct {
	Actor                     string `json:"actor"`
	Label                     string `json:"label"`
	PreviousAuthoringRevision uint64 `json:"previousAuthoringRevision"`
	AuthoringRevision         uint64 `json:"authoringRevision"`
}

// fixtureAgentSessionEvent mirrors the App's session-state event of an agent
// save.
type fixtureAgentSessionEvent struct {
	Revision        uint64                 `json:"revision"`
	Session         *domain.Session        `json:"session"`
	AuthoringChange fixtureAuthoringChange `json:"authoringChange"`
}

// fixtureAgentSaveResult is the save result and, for a changed save, the
// session-state event the App publishes for it.
type fixtureAgentSaveResult struct {
	Result domain.FacilityOperationResult `json:"result"`
	Event  *fixtureAgentSessionEvent      `json:"event,omitempty"`
}

// agentSave is the App's saveAuthoring with Claude as the actor: the same
// save as the Overseer's, attributed in the session-state event it returns.
// A failure set through next-operation is left for the Overseer's next save.
func (state *fixtureFacilityAuthoringState) agentSave(request fixtureAgentSaveRequest) fixtureAgentSaveResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	if request.Session == nil {
		return fixtureAgentSaveResult{Result: state.rejectLocked(
			fixtureAgentSaveCorrelationID, domain.FacilityFailureInvalidConfiguration,
			[]domain.FacilityIssue{fixtureAuthoringIssue("session", "")},
		)}
	}
	before := state.session.Facility
	result := state.saveAuthoringLocked(*request.Session, request.ExpectedAuthoringRevision, fixtureAgentSaveCorrelationID)
	state.countAuthoredWriteLocked(before, result)
	if !result.Changed {
		return fixtureAgentSaveResult{Result: result}
	}
	state.publishedEvents++
	state.feed.prune(state.session.Facility)
	session := domain.CloneSession(*result.Session)
	return fixtureAgentSaveResult{Result: result, Event: &fixtureAgentSessionEvent{
		Revision: result.SessionRevision, Session: &session,
		AuthoringChange: fixtureAuthoringChange{
			Actor: "agent", Label: request.Label,
			PreviousAuthoringRevision: request.ExpectedAuthoringRevision, AuthoringRevision: result.AuthoringRevision,
		},
	}}
}

// fixtureAgentOpenRequest is a session Claude opens, and its file.
type fixtureAgentOpenRequest struct {
	Session  *domain.Session `json:"session"`
	FilePath string          `json:"filePath"`
}

// fixtureSessionDocumentChange mirrors the App's SessionDocumentChange.
type fixtureSessionDocumentChange struct {
	Opened            bool   `json:"opened"`
	FilePath          string `json:"filePath,omitempty"`
	AuthoringRevision uint64 `json:"authoringRevision"`
}

// fixtureAgentOpenEvent mirrors the session-state event with which the App
// announces a session Claude opened or a player configuration it linked.
type fixtureAgentOpenEvent struct {
	Revision       uint64                       `json:"revision"`
	Session        *domain.Session              `json:"session"`
	DocumentChange fixtureSessionDocumentChange `json:"documentChange"`
}

// agentOpen opens a session as the App's OpenSessionAt does and returns the
// event that announces it. As in the session store, the opened session
// starts at session revision 0 and continues the authoring revisions of the
// one it replaces, so a save based on the replaced session is stale. An
// opened session's feed starts empty.
func (state *fixtureFacilityAuthoringState) agentOpen(request fixtureAgentOpenRequest) (fixtureAgentOpenEvent, error) {
	if request.Session == nil || strings.TrimSpace(request.FilePath) == "" {
		return fixtureAgentOpenEvent{}, errors.New("an opened session needs a session and a file")
	}
	session := domain.NormalizeTerminalGroups(*request.Session)
	if err := domain.ValidateSession(session); err != nil {
		return fixtureAgentOpenEvent{}, fmt.Errorf("invalid opened session: %w", err)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.session = domain.CloneSession(session)
	state.sessionRevision = 0
	state.authoringRevision++
	state.feed.clear()
	return fixtureAgentOpenEvent{
		Revision: state.sessionRevision, Session: new(domain.CloneSession(state.session)),
		DocumentChange: fixtureSessionDocumentChange{
			Opened: true, FilePath: request.FilePath, AuthoringRevision: state.authoringRevision,
		},
	}, nil
}

// fixtureAgentLinkRequest is a player configuration Claude links to the open
// session: the session's new reference, and the authoring revision the
// command was decided on.
type fixtureAgentLinkRequest struct {
	PlayerConfig              string `json:"playerConfig"`
	ExpectedAuthoringRevision uint64 `json:"expectedAuthoringRevision"`
}

// errFixtureLinkStale refuses a link decided on an older authoring revision.
var errFixtureLinkStale = errors.New("the session changed since the link was decided")

// agentLink links a player configuration as the App's OpenPlayerConfigAt
// does and returns the event that announces it. As in the session store's
// AssociatePlayerConfig, the session revision steps on every link and the
// authoring revision only when the reference changed; as in
// runPlayerConfigPathCommand, a link decided on another authoring revision
// is refused, and the announcement carries no file.
func (state *fixtureFacilityAuthoringState) agentLink(request fixtureAgentLinkRequest) (fixtureAgentOpenEvent, error) {
	reference := strings.TrimSpace(request.PlayerConfig)
	if reference == "" {
		return fixtureAgentOpenEvent{}, errors.New("a link needs a player configuration reference")
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if request.ExpectedAuthoringRevision != state.authoringRevision {
		return fixtureAgentOpenEvent{}, errFixtureLinkStale
	}
	if state.session.PlayerConfig != reference {
		state.session.PlayerConfig = reference
		state.authoringRevision++
	}
	state.sessionRevision++
	return fixtureAgentOpenEvent{
		Revision: state.sessionRevision, Session: new(domain.CloneSession(state.session)),
		DocumentChange: fixtureSessionDocumentChange{AuthoringRevision: state.authoringRevision},
	}, nil
}

// fixtureSessionCheckResult mirrors the App's SessionCheckResult.
type fixtureSessionCheckResult struct {
	OK                bool                    `json:"ok"`
	SessionRevision   uint64                  `json:"sessionRevision"`
	AuthoringRevision uint64                  `json:"authoringRevision"`
	Problems          []domain.SessionFinding `json:"problems"`
	Notes             []domain.SessionFinding `json:"notes"`
}

// checkSession is the App's CheckSession on the canonical session with
// roster as the loaded player configuration; a nil roster is one that did
// not load.
func (state *fixtureFacilityAuthoringState) checkSession(roster *domain.PlayerConfig) fixtureSessionCheckResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	result := fixtureSessionCheckResult{
		OK: true, SessionRevision: state.sessionRevision, AuthoringRevision: state.authoringRevision,
		Problems: []domain.SessionFinding{}, Notes: []domain.SessionFinding{},
	}
	for _, finding := range domain.CheckSession(state.session, roster, roster != nil) {
		if finding.Severity == domain.FindingSeverityProblem {
			result.Problems = append(result.Problems, finding)
		} else {
			result.Notes = append(result.Notes, finding)
		}
	}
	return result
}

// loadFixtureDemoRoster reads the demo's player configuration, which the
// facility-authoring fixture's check treats as loaded.
func loadFixtureDemoRoster() (*domain.PlayerConfig, error) {
	raw, err := os.ReadFile(filepath.Clean("../../sessions/demo-players.json"))
	if err != nil {
		return nil, fmt.Errorf("read the demo roster: %w", err)
	}
	roster, err := domain.DecodePlayerConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("decode the demo roster: %w", err)
	}
	return &roster, nil
}

// countAuthoredWriteLocked counts one changed authored write, and a repair
// write when it removed the referenced primary power grid.
func (state *fixtureFacilityAuthoringState) countAuthoredWriteLocked(
	before *domain.Facility,
	result domain.FacilityOperationResult,
) {
	if !result.Changed {
		return
	}
	state.saveCalls++
	if fixtureFacilityHasDevice(before, fixtureFacilityPowerID) &&
		!fixtureFacilityHasDevice(state.session.Facility, fixtureFacilityPowerID) {
		state.repairWrites++
	}
}

// resetScene is the Overseer's ResetScene. A failure set through
// next-operation applies to it as to the other facility operations. A
// changed reset records one entry per device it changed.
func (state *fixtureFacilityAuthoringState) resetScene(
	request fixtureSceneResetRequest,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	if failed := state.operationFailure(request.CorrelationID, request.ExpectedFacilityRevision); failed != nil {
		failed.AuthoringRevision = state.authoringRevision
		return *failed
	}
	previous := domain.CloneFacility(state.session.Facility)
	result := state.resetSceneLocked(request.control())
	if result.Changed {
		state.resetWrites++
		state.publishedEvents++
		state.feed.add(state.session.Facility, time.Now(), fixtureSceneResetChanges(previous, state.session.Facility)...)
	}
	return result
}

func (state *fixtureFacilityAuthoringState) describe(request fixturePresentationRequest) fixturePresentationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.describeLocked(request)
}

func (state *fixtureFacilityAuthoringState) snapshot() fixtureFacilityAuthoringSnapshot {
	state.mu.Lock()
	defer state.mu.Unlock()
	broken := 0
	if err := domain.ValidateSession(state.session); err != nil {
		broken = 1
	}
	return fixtureFacilityAuthoringSnapshot{
		Facility: domain.CloneFacility(state.session.Facility), SaveCalls: state.saveCalls,
		RepairWrites: state.repairWrites, BindingCount: fixtureFacilityBindingCount(state.session),
		BrokenReferenceCount: broken, SessionRevision: state.sessionRevision,
		AuthoringRevision: state.authoringRevision,
		PreviewCalls:      state.previewCalls, ResetWrites: state.resetWrites,
		PublishedEvents: state.publishedEvents,
	}
}

// preview mirrors PreviewFacility on a suspended checkpoint of the authored
// terminal. Both projections and the differences come from internal/live,
// so the fake previews exactly what the app does.
func (state *fixtureFacilityAuthoringState) preview(
	previewer *live.Service,
	request fixtureFacilityPreviewRequest,
) fixtureFacilityPreviewResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.previewCalls++
	revision := fixtureSessionFacilityRevision(state.session)
	fail := func(code domain.FacilityFailureCode, issues []domain.FacilityIssue) fixtureFacilityPreviewResult {
		return fixtureFacilityPreviewResult{Failure: code, Issues: slices.Clone(issues), FacilityRevision: revision}
	}
	failOn := func(code domain.FacilityFailureCode, entityKind string) fixtureFacilityPreviewResult {
		return fail(code, []domain.FacilityIssue{{Code: code, EntityKind: entityKind}})
	}
	if request.ExpectedAuthoringRevision != 0 && request.ExpectedAuthoringRevision != state.authoringRevision {
		return failOn(domain.FacilityFailureStaleRevision, "session")
	}
	if request.ExpectedFacilityRevision != revision {
		return failOn(domain.FacilityFailureStaleRevision, "facility")
	}
	facility := state.session.Facility
	if facility == nil {
		return failOn(domain.FacilityFailureMissingReference, "facility")
	}
	terminal := fixtureTerminalByID(&state.session, request.TerminalID)
	if terminal == nil {
		return failOn(domain.FacilityFailureMissingReference, "terminal")
	}

	checkpoint := fixturePreviewCheckpoint(*terminal)
	preview := domain.FacilityPreview{
		ExpectedFacilityRevision: request.ExpectedFacilityRevision, TerminalID: request.TerminalID,
		DeviceState: request.DeviceState, Condition: request.Condition,
	}
	projection, issues := previewer.PreviewFacility(checkpoint, facility, preview)
	if len(issues) != 0 {
		return fail(issues[0].Code, issues)
	}
	current, issues := previewer.PreviewFacility(checkpoint, facility, fixtureCurrentFacilityPreview(preview, facility))
	if len(issues) != 0 {
		return failOn(domain.FacilityFailureInvalidConfiguration, "preview")
	}
	differences, issues := live.PreviewDifferences(checkpoint, facility, preview)
	if len(issues) != 0 {
		return fail(issues[0].Code, issues)
	}
	stripFixturePreviewBlocks(&projection.Tree)
	stripFixturePreviewBlocks(&current.Tree)
	return fixtureFacilityPreviewResult{
		OK: true, FacilityRevision: revision, Terminal: projection, Current: current, Differences: differences,
	}
}

// stripFixturePreviewBlocks drops entry blocks from a projected tree, as the
// app's player ContentEntry does: players get only the joined description.
func stripFixturePreviewBlocks(node *domain.ContentNode) {
	node.Blocks = nil
	for index := range node.Children {
		stripFixturePreviewBlocks(&node.Children[index])
	}
}

// fixturePreviewCheckpoint is the suspended checkpoint the coordinator
// previews a terminal that has no broadcast runtime from.
func fixturePreviewCheckpoint(terminal domain.Terminal) *domain.TerminalRuntime {
	return &domain.TerminalRuntime{
		TerminalID: terminal.ID, TerminalName: terminal.Name,
		AuthoredTree: domain.CloneContentNode(terminal.Root), Tree: domain.CloneContentNode(terminal.Root),
		CommandStates: domain.CloneCommandExecutionStates(terminal.CommandStates), HackLevel: terminal.HackLevel,
		IntroText: terminal.IntroText, Nav: nav.Default(), Lifecycle: domain.TerminalLifecycleSuspended,
	}
}

// fixtureCurrentFacilityPreview returns preview with its override set to the
// value the facility already holds, which projects what players see now.
func fixtureCurrentFacilityPreview(preview domain.FacilityPreview, facility *domain.Facility) domain.FacilityPreview {
	current := preview
	if preview.DeviceState != nil {
		state := *preview.DeviceState
		if device := fixtureFacilityDeviceByID(facility, state.DeviceID); device != nil {
			state.StateID = device.CurrentStateID
		}
		current.DeviceState = &state
	}
	if preview.Condition != nil {
		condition := *preview.Condition
		if authored := fixtureFacilityConditionByID(facility, condition.ConditionID); authored != nil {
			condition.Active = authored.CurrentActive
		}
		current.Condition = &condition
	}
	return current
}

func (state *fixtureFacilityAuthoringState) nextOperationFailure(failure string) {
	state.mu.Lock()
	state.nextFailure = strings.TrimSpace(failure)
	state.mu.Unlock()
}

func (state *fixtureFacilityAuthoringState) operationFailure(
	correlationID string,
	expectedRevision uint64,
) *domain.FacilityOperationResult {
	current := fixtureSessionFacilityRevision(state.session)
	code := state.takeNextFailureLocked()
	if expectedRevision != current {
		code = domain.FacilityFailureStaleRevision
	}
	if code == "" {
		return nil
	}
	return &domain.FacilityOperationResult{
		CorrelationID: correlationID, Failure: code, SessionRevision: state.sessionRevision,
		PreviousFacilityRevision: current, ResultingFacilityRevision: current,
	}
}

// takeNextFailureLocked clears the failure set through next-operation and
// returns its code: stale-revision for "stale-revision", persistence-failed
// for any other text, and "" when none is set.
func (state *fixtureFacilityAuthoringState) takeNextFailureLocked() domain.FacilityFailureCode {
	failure := state.nextFailure
	state.nextFailure = ""
	switch failure {
	case "":
		return ""
	case string(domain.FacilityFailureStaleRevision):
		return domain.FacilityFailureStaleRevision
	default:
		return domain.FacilityFailurePersistenceFailed
	}
}

// resetDevice is the Overseer's ResetFacilityDevice. A reset that only
// restores faults is a change too.
func (state *fixtureFacilityAuthoringState) resetDevice(
	request fixtureFacilityDeviceResetRequest,
) domain.FacilityOperationResult {
	return state.play(
		&state.resetWrites, request.CorrelationID, request.ExpectedFacilityRevision,
		fixtureResetEdit(request.DeviceID),
		func(previous, resulting *domain.Facility) []domain.FacilityChange {
			reset := fixtureDeviceReset(previous, resulting, request.DeviceID)
			if reset == nil {
				return nil
			}
			return []domain.FacilityChange{{DeviceID: request.DeviceID, Reset: reset}}
		},
	)
}

// applyTransition is ApplyFacilityDeviceTransition: one authored transition
// with a player command's source-state, precondition, and fault-effect rules,
// made by actor, the Overseer or Claude. It marks no command executed.
func (state *fixtureFacilityAuthoringState) applyTransition(
	request fixtureFacilityTransitionRequest,
	actor domain.FacilityChangeActor,
) domain.FacilityOperationResult {
	return state.play(
		nil, request.CorrelationID, request.ExpectedFacilityRevision,
		fixtureTransitionEdit(request.DeviceID, request.TransitionID),
		func(previous, resulting *domain.Facility) []domain.FacilityChange {
			from, to, moved := fixtureMovedDevice(previous, resulting, request.DeviceID)
			if !moved {
				return nil
			}
			return []domain.FacilityChange{{DeviceID: request.DeviceID, Actor: actor, Transition: &domain.FacilityChangeTransition{
				TransitionID: request.TransitionID, FromStateID: from, ToStateID: to,
			}}}
		},
	)
}

// forceState is the Overseer's ForceFacilityDeviceState. Journeys also use it
// to set device states behind the Overseer's back.
func (state *fixtureFacilityAuthoringState) forceState(
	request fixtureFacilityForceRequest,
) domain.FacilityOperationResult {
	return state.play(
		nil, request.CorrelationID, request.ExpectedFacilityRevision,
		fixtureForceEdit(request.DeviceID, request.StateID),
		func(previous, resulting *domain.Facility) []domain.FacilityChange {
			from, to, moved := fixtureMovedDevice(previous, resulting, request.DeviceID)
			if !moved {
				return nil
			}
			return []domain.FacilityChange{{
				DeviceID: request.DeviceID, Forced: &domain.FacilityChangeForced{FromStateID: from, ToStateID: to},
			}}
		},
	)
}

// setConditionActive is the Overseer's SetFacilityConditionActive. Journeys
// also use it to set fault positions behind the Overseer's back. A
// terminal-scoped fault has no device feed.
func (state *fixtureFacilityAuthoringState) setConditionActive(
	request fixtureFacilityConditionActiveRequest,
) domain.FacilityOperationResult {
	return state.play(
		nil, request.CorrelationID, request.ExpectedFacilityRevision,
		fixtureConditionActiveEdit(request.ConditionID, request.Active),
		func(_, resulting *domain.Facility) []domain.FacilityChange {
			condition := fixtureFacilityConditionByID(resulting, request.ConditionID)
			if condition == nil || condition.Device == nil {
				return nil
			}
			return []domain.FacilityChange{{DeviceID: condition.Device.DeviceID, Fault: &domain.FacilityChangeFault{
				ConditionID: condition.ID, Active: condition.CurrentActive,
			}}}
		},
	)
}

// play runs one Overseer play change on the canonical session and, when it
// changed, counts it in writes (when set) and records its feed entries. A
// failure set through next-operation applies to it as to the other facility
// operations, and a stale rejection carries the canonical session.
func (state *fixtureFacilityAuthoringState) play(
	writes *int,
	correlationID string,
	expectedRevision uint64,
	edit fixtureFacilityEdit,
	changes func(previous, resulting *domain.Facility) []domain.FacilityChange,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	if failed := state.operationFailure(correlationID, expectedRevision); failed != nil {
		if failed.Failure == domain.FacilityFailureStaleRevision {
			failed.Session = new(domain.CloneSession(state.session))
		}
		return *failed
	}
	previous := domain.CloneFacility(state.session.Facility)
	result := state.playLocked(correlationID, expectedRevision, edit)
	if !result.Changed {
		return result
	}
	if writes != nil {
		*writes++
	}
	state.publishedEvents++
	state.feed.add(state.session.Facility, time.Now(), changes(previous, state.session.Facility)...)
	return result
}

// readPlayerEntry reports whether a fault refuses opening entryID on
// terminalID, and feeds the refusal when it does.
func (state *fixtureFacilityAuthoringState) readPlayerEntry(terminalID, entryID string) (bool, error) {
	state.mu.Lock()
	defer state.mu.Unlock()
	facility := state.session.Facility
	terminal := fixtureTerminalByID(&state.session, terminalID)
	if facility == nil || terminal == nil {
		return false, fmt.Errorf("unknown player terminal %q", terminalID)
	}
	if entry := fixtureNodeByID(&terminal.Root, entryID); entry == nil || entry.Type != domain.NodeEntry {
		return false, fmt.Errorf("unknown entry %q", entryID)
	}
	blocking := fixtureBlockingConditions(facility, *terminal, domain.FacilityCapabilityViewEntry)
	if len(blocking) == 0 {
		return false, nil
	}
	state.feed.add(facility, time.Now(), fixtureFaultBlockChanges(terminalID, "", entryID, domain.FacilityCapabilityViewEntry, blocking, nil)...)
	return true, nil
}

// resolvePlayerCommand stands in for a player's request to run an authored
// facility command and the Overseer's decision on it, as the coordinator
// resolves them. An active fault that blocks the command refuses it before
// any decision. An approved command applies its action with a player
// command's rules in one write and is marked executed; a declined or failed
// one changes nothing. Either way the feed gets the coordinator's entries. A
// failure set through next-operation applies to an approval. It reports an
// error when the request names no facility command.
func (state *fixtureFacilityAuthoringState) resolvePlayerCommand(
	request fixturePlayerCommandRequest,
) (domain.FacilityOperationResult, error) {
	if request.Decision != domain.CommandExecutionApprove && request.Decision != domain.CommandExecutionReject {
		return domain.FacilityOperationResult{}, fmt.Errorf("unknown player command decision %q", request.Decision)
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	facility := state.session.Facility
	terminal := fixtureTerminalByID(&state.session, request.TerminalID)
	if facility == nil || terminal == nil {
		return domain.FacilityOperationResult{}, fmt.Errorf("unknown player terminal %q", request.TerminalID)
	}
	command := fixtureNodeByID(&terminal.Root, request.CommandID)
	if command == nil || command.Type != domain.NodeCommand || command.StateChange == nil ||
		command.StateChange.FacilityAction == nil {
		return domain.FacilityOperationResult{}, fmt.Errorf("command %q has no facility action", request.CommandID)
	}

	action := command.StateChange.FacilityAction
	revision := facility.Revision
	at := time.Now()
	// refuse records reason, when set, for each device the action names.
	refuse := func(issue *domain.FacilityIssue, reason domain.FacilityChangeRefusalReason) domain.FacilityOperationResult {
		if reason != "" {
			state.feed.add(facility, at, fixturePlayerRefusalChanges(
				request.TerminalID, request.CommandID, fixtureAuthoredActionRequests(facility, action), reason,
			)...)
		}
		return domain.FacilityOperationResult{
			Failure: issue.Code, Issues: []domain.FacilityIssue{*issue}, SessionRevision: state.sessionRevision,
			PreviousFacilityRevision: revision, ResultingFacilityRevision: revision,
		}
	}
	// The coordinator refuses a blocked request before it becomes pending,
	// and a request whose action does not resolve before any decision.
	capability := domain.CommandFacilityCapability(*command)
	if blocking := fixtureBlockingConditions(facility, *terminal, capability); len(blocking) != 0 {
		var targets []string
		for _, transition := range fixtureAuthoredActionRequests(facility, action) {
			targets = append(targets, transition.DeviceID)
		}
		state.feed.add(facility, at, fixtureFaultBlockChanges(request.TerminalID, request.CommandID, "", capability, blocking, targets)...)
		issue := fixtureFacilityIssue(domain.FacilityFailureRejected, "capability", string(capability))
		return refuse(issue, ""), nil
	}
	requests, failure := fixtureCommandTransitions(facility, action)
	if failure != nil {
		return refuse(failure, fixtureRefusalReason(failure.Code)), nil
	}
	if request.Decision == domain.CommandExecutionReject {
		issue := fixtureFacilityIssue(domain.FacilityFailureRejected, "request", "")
		return refuse(issue, domain.FacilityChangeRefusalDeclined), nil
	}
	if failed := state.operationFailure("", revision); failed != nil {
		return refuse(fixtureFacilityIssue(failed.Failure, "facility", ""), fixtureRefusalReason(failed.Failure)), nil
	}

	candidate := domain.CloneSession(state.session)
	deviceIDs, conditionIDs, failure := resolveFixtureTransitions(candidate.Facility, requests)
	if failure != nil {
		return refuse(failure, fixtureRefusalReason(failure.Code)), nil
	}
	candidateTerminal := fixtureTerminalByID(&candidate, request.TerminalID)
	completed := domain.CommandExecutionState{CompletedName: command.StateChange.CompletedName, ResultText: command.Text}
	if change := command.StateChange.EntryContentChange; change != nil {
		clone := *change
		completed.EntryContentChange = &clone
	}
	if candidateTerminal.CommandStates == nil {
		candidateTerminal.CommandStates = make(map[string]domain.CommandExecutionState, 1)
	}
	candidateTerminal.CommandStates[request.CommandID] = completed
	candidate.Facility.Revision = revision + 1

	previous := state.session.Facility
	state.session = candidate
	state.sessionRevision++
	state.publishedEvents++
	state.playerSessionRevision = state.sessionRevision
	state.feed.add(candidate.Facility, at, fixturePlayerCommandChanges(
		previous, candidate.Facility, request.TerminalID, request.CommandID, requests,
	)...)
	return domain.FacilityOperationResult{
		OK: true, Changed: true, SessionRevision: state.sessionRevision,
		PreviousFacilityRevision: revision, ResultingFacilityRevision: candidate.Facility.Revision,
		AffectedDeviceIDs: deviceIDs, AffectedConditionIDs: conditionIDs,
		Session: new(domain.CloneSession(candidate)),
	}, nil
}

// playerSession returns the session-state event a player command's write
// published, as the App publishes one after a durable command result.
func (state *fixtureFacilityAuthoringState) playerSession() fixturePlayerSessionState {
	state.mu.Lock()
	defer state.mu.Unlock()
	return fixturePlayerSessionState{
		Published: state.playerSessionRevision, Revision: state.sessionRevision,
		Session: domain.CloneSession(state.session),
	}
}

// coordination is the coordination state the facility-authoring page polls in
// place of the coordinator's: no players and no broadcast, but the facility
// revision and the device feed, newest first. Its revision steps whenever
// that content changed since the last read, so the Overseer takes every
// change in order. That also means journeys on this fixture cannot catch a
// coordinator change published at an old revision; facility-play-feed's
// command-blocked journey checks that against the real coordinator.
func (state *fixtureFacilityAuthoringState) coordination() domain.MasterCoordinationState {
	state.mu.Lock()
	defer state.mu.Unlock()
	coordination := domain.MasterCoordinationState{
		PlayerConfig: &domain.PlayerConfigMetadata{Name: "Fixture players", FilePath: "fixture-players.json"},
		Roster:       []domain.MasterRosterEntry{}, Sessions: []domain.MasterSessionEntry{},
		FacilityChanges: state.feed.snapshot(),
	}
	if state.session.Facility != nil {
		coordination.FacilityRevision = new(state.session.Facility.Revision)
	}
	if content, err := json.Marshal(coordination); err == nil && !bytes.Equal(content, state.coordinationContent) {
		state.coordinationContent = content
		state.coordinationRevision++
	}
	coordination.Revision = state.coordinationRevision
	return coordination
}

func fixtureFacilityConditionByID(facility *domain.Facility, conditionID string) *domain.DiagnosticCondition {
	if facility == nil {
		return nil
	}
	for index := range facility.Conditions {
		if facility.Conditions[index].ID == conditionID {
			return &facility.Conditions[index]
		}
	}
	return nil
}

func fixtureSessionFacilityRevision(session domain.Session) uint64 {
	if session.Facility == nil {
		return 0
	}
	return session.Facility.Revision
}

func (store *fixtureCanonicalSession) openedLocked() fixtureOpenedSession {
	return fixtureOpenedSession{
		OK: true, Session: domain.CloneSession(store.session),
		SessionRevision: store.sessionRevision, AuthoringRevision: store.authoringRevision,
	}
}

// rejectLocked reports a refused operation against the canonical session,
// which the Overseer rebases onto.
func (store *fixtureCanonicalSession) rejectLocked(
	correlationID string,
	failure domain.FacilityFailureCode,
	issues []domain.FacilityIssue,
) domain.FacilityOperationResult {
	facilityRevision := fixtureSessionFacilityRevision(store.session)
	return domain.FacilityOperationResult{
		CorrelationID: correlationID, Failure: failure, Issues: slices.Clone(issues),
		SessionRevision: store.sessionRevision, PreviousFacilityRevision: facilityRevision,
		ResultingFacilityRevision: facilityRevision, AuthoringRevision: store.authoringRevision,
		Session: new(domain.CloneSession(store.session)),
	}
}

// playLocked mirrors the session store's Overseer play changes: it checks the
// facility, the facility revision, and the correlation ID, applies edit to a
// candidate, and commits a changed candidate with the facility revision
// advanced by one. Only a stale rejection carries the canonical session, as
// the App returns it.
func (store *fixtureCanonicalSession) playLocked(
	correlationID string,
	expectedRevision uint64,
	edit fixtureFacilityEdit,
) domain.FacilityOperationResult {
	current := fixtureSessionFacilityRevision(store.session)
	result := domain.FacilityOperationResult{
		CorrelationID: correlationID, SessionRevision: store.sessionRevision,
		PreviousFacilityRevision: current, ResultingFacilityRevision: current,
	}
	fail := func(issue *domain.FacilityIssue) domain.FacilityOperationResult {
		result.Failure = issue.Code
		result.Issues = []domain.FacilityIssue{*issue}
		return result
	}
	if store.session.Facility == nil {
		return fail(fixtureFacilityIssue(domain.FacilityFailureMissingReference, "facility", ""))
	}
	if expectedRevision != current {
		result = fail(fixtureFacilityIssue(domain.FacilityFailureStaleRevision, "facility", ""))
		result.Session = new(domain.CloneSession(store.session))
		return result
	}
	if strings.TrimSpace(correlationID) == "" {
		return fail(fixtureFacilityIssue(domain.FacilityFailureInvalidConfiguration, "request", ""))
	}

	candidate := domain.CloneSession(store.session)
	deviceIDs, conditionIDs, failure := edit(candidate.Facility)
	if failure != nil {
		return fail(failure)
	}
	result.OK = true
	if len(deviceIDs) == 0 && len(conditionIDs) == 0 {
		result.Session = new(domain.CloneSession(store.session))
		return result
	}
	candidate.Facility.Revision++
	store.session = candidate
	store.sessionRevision++
	result.Changed = true
	result.SessionRevision = store.sessionRevision
	result.ResultingFacilityRevision = candidate.Facility.Revision
	result.AffectedDeviceIDs = deviceIDs
	result.AffectedConditionIDs = conditionIDs
	result.Session = new(domain.CloneSession(candidate))
	return result
}

// saveAuthoringLocked mirrors the session store's SaveAuthoring. Only another
// authored change makes it stale: the candidate's live values are replaced
// with the canonical ones before it is validated.
func (store *fixtureCanonicalSession) saveAuthoringLocked(
	candidate domain.Session,
	expectedAuthoringRevision uint64,
	correlationID string,
) domain.FacilityOperationResult {
	if expectedAuthoringRevision != store.authoringRevision {
		return store.rejectLocked(correlationID, domain.FacilityFailureStaleRevision, nil)
	}
	if strings.TrimSpace(correlationID) == "" {
		return store.rejectLocked(
			correlationID, domain.FacilityFailureInvalidConfiguration,
			[]domain.FacilityIssue{fixtureAuthoringIssue("request", "")},
		)
	}
	merged, issues := mergeFixtureAuthoringLiveValues(candidate, store.session)
	if len(issues) == 0 {
		issues = validateFixtureAuthoringCandidate(merged, store.session)
	}
	if len(issues) != 0 {
		return store.rejectLocked(correlationID, fixtureAuthoringFailureCode(issues), issues)
	}
	return store.commitAuthoredLocked(correlationID, merged)
}

// commitAuthoredLocked writes a validated candidate that carries the
// canonical live values. The session and authoring revisions step only when
// the document changed, and the facility revision only when the facility
// definition did.
func (store *fixtureCanonicalSession) commitAuthoredLocked(
	correlationID string,
	candidate domain.Session,
) domain.FacilityOperationResult {
	previousFacilityRevision := fixtureSessionFacilityRevision(store.session)
	result := domain.FacilityOperationResult{
		OK: true, CorrelationID: correlationID, SessionRevision: store.sessionRevision,
		PreviousFacilityRevision: previousFacilityRevision, ResultingFacilityRevision: previousFacilityRevision,
		AuthoringRevision: store.authoringRevision,
	}
	if fixtureJSONEqual(store.session, candidate) {
		result.Session = new(domain.CloneSession(store.session))
		return result
	}
	if !fixtureJSONEqual(store.session.Facility, candidate.Facility) {
		result.AffectedDeviceIDs, result.AffectedConditionIDs = fixtureFacilityAffectedIDs(
			store.session.Facility, candidate.Facility,
		)
		if candidate.Facility != nil {
			candidate.Facility.Revision = previousFacilityRevision + 1
		}
	}
	store.session = domain.CloneSession(candidate)
	store.sessionRevision++
	store.authoringRevision++
	result.Changed = true
	result.SessionRevision = store.sessionRevision
	result.ResultingFacilityRevision = fixtureSessionFacilityRevision(store.session)
	result.AuthoringRevision = store.authoringRevision
	result.Session = new(domain.CloneSession(store.session))
	return result
}

// resetSceneLocked mirrors the session store's ResetScene: one write returns
// every device and fault to its starting value and clears every terminal's
// executed commands. The facility revision steps only when a device or fault
// changed, and the authoring revision never changes.
func (store *fixtureCanonicalSession) resetSceneLocked(request control.SceneResetRequest) domain.FacilityOperationResult {
	facilityRevision := fixtureSessionFacilityRevision(store.session)
	failOn := func(code domain.FacilityFailureCode, entityKind string) domain.FacilityOperationResult {
		return store.rejectLocked(request.CorrelationID, code, []domain.FacilityIssue{{Code: code, EntityKind: entityKind}})
	}
	if request.ExpectedSessionRevision != store.sessionRevision {
		return failOn(domain.FacilityFailureStaleRevision, "session")
	}
	if request.ExpectedFacilityRevision != facilityRevision {
		return failOn(domain.FacilityFailureStaleRevision, "facility")
	}
	if strings.TrimSpace(request.CorrelationID) == "" {
		return failOn(domain.FacilityFailureInvalidConfiguration, "request")
	}

	candidate := domain.CloneSession(store.session)
	deviceIDs, conditionIDs, resetCommands := resetFixtureScene(&candidate)
	result := domain.FacilityOperationResult{
		OK: true, CorrelationID: request.CorrelationID, SessionRevision: store.sessionRevision,
		PreviousFacilityRevision: facilityRevision, ResultingFacilityRevision: facilityRevision,
		AuthoringRevision: store.authoringRevision,
	}
	facilityChanged := len(deviceIDs) != 0 || len(conditionIDs) != 0
	if !facilityChanged && len(resetCommands) == 0 {
		result.Session = new(domain.CloneSession(store.session))
		return result
	}
	if facilityChanged {
		candidate.Facility.Revision = facilityRevision + 1
	}
	store.session = candidate
	store.sessionRevision++
	result.Changed = true
	result.SessionRevision = store.sessionRevision
	result.ResultingFacilityRevision = fixtureSessionFacilityRevision(candidate)
	result.AffectedDeviceIDs = deviceIDs
	result.AffectedConditionIDs = conditionIDs
	result.ResetCommands = resetCommands
	result.Session = new(domain.CloneSession(candidate))
	return result
}

// describeLocked mirrors DescribePresentation: what players see of every
// terminal, explained by internal/live from the canonical session.
func (store *fixtureCanonicalSession) describeLocked(request fixturePresentationRequest) fixturePresentationResult {
	result := fixturePresentationResult{
		SessionRevision: store.sessionRevision, FacilityRevision: fixtureSessionFacilityRevision(store.session),
		AuthoringRevision: store.authoringRevision, Terminals: []live.TerminalExplanation{},
	}
	if request.ExpectedAuthoringRevision != 0 && request.ExpectedAuthoringRevision != store.authoringRevision {
		result.Failure = domain.FacilityFailureStaleRevision
		return result
	}
	result.OK = true
	result.Terminals = live.ExplainSession(store.session)
	return result
}

// mergeFixtureAuthoringLiveValues returns a detached copy of candidate with
// the canonical live values, as the session store merges them: terminal
// command states, terminal groups, device current states, fault activity, and
// the facility revision. Entities new to candidate start at their initial
// values, and the state of a removed command is dropped.
func mergeFixtureAuthoringLiveValues(candidate, canonical domain.Session) (domain.Session, []domain.FacilityIssue) {
	merged := domain.CloneSession(candidate)
	terminalIDs := make(map[string]struct{}, len(merged.Terminals))
	for _, terminal := range merged.Terminals {
		terminalIDs[terminal.ID] = struct{}{}
	}
	merged.TerminalGroups = nil
	for _, group := range canonical.TerminalGroups {
		retained := domain.TerminalGroup{ID: group.ID, Name: group.Name}
		for _, terminalID := range group.TerminalIDs {
			if _, exists := terminalIDs[terminalID]; exists {
				retained.TerminalIDs = append(retained.TerminalIDs, terminalID)
			}
		}
		if len(retained.TerminalIDs) != 0 {
			merged.TerminalGroups = append(merged.TerminalGroups, retained)
		}
	}
	// A canonical session without groups is the legacy shape the fixtures
	// author; it stays without groups rather than gaining singletons.
	if len(canonical.TerminalGroups) != 0 {
		merged = domain.EnsureTerminalGroups(merged)
	}

	canonicalStates := make(map[string]map[string]domain.CommandExecutionState, len(canonical.Terminals))
	for _, terminal := range canonical.Terminals {
		canonicalStates[terminal.ID] = terminal.CommandStates
	}
	for index := range merged.Terminals {
		terminal := &merged.Terminals[index]
		states := domain.CloneCommandExecutionStates(canonicalStates[terminal.ID])
		terminal.CommandStates = nil
		for _, commandID := range slices.Sorted(maps.Keys(states)) {
			node := fixtureNodeByID(&terminal.Root, commandID)
			if node == nil {
				continue
			}
			if node.Type != domain.NodeCommand || node.StateChange == nil {
				return domain.Session{}, []domain.FacilityIssue{fixtureAuthoringIssue("command", commandID)}
			}
			if terminal.CommandStates == nil {
				terminal.CommandStates = make(map[string]domain.CommandExecutionState, len(states))
			}
			terminal.CommandStates[commandID] = states[commandID]
		}
	}

	if canonical.Facility != nil && merged.Facility == nil {
		return domain.Session{}, []domain.FacilityIssue{fixtureAuthoringIssue("facility", "")}
	}
	protectFixtureFacilityCurrentValues(canonical.Facility, merged.Facility)
	if merged.Facility != nil {
		merged.Facility.Revision = fixtureSessionFacilityRevision(canonical)
	}
	return merged, nil
}

// validateFixtureAuthoringCandidate checks a merged candidate against the
// canonical session it replaces: every removed facility entity unreferenced
// and a valid session.
func validateFixtureAuthoringCandidate(candidate, canonical domain.Session) []domain.FacilityIssue {
	if issues := domain.ValidateFacilityAuthoringCandidate(canonical, candidate); len(issues) != 0 {
		return issues
	}
	if err := domain.ValidateSession(candidate); err != nil {
		return []domain.FacilityIssue{fixtureAuthoringIssue("session", "")}
	}
	return nil
}

// fixtureAuthoringFailureCode reports a missing reference or a conflict
// before any other invalid configuration, as the session store does.
func fixtureAuthoringFailureCode(issues []domain.FacilityIssue) domain.FacilityFailureCode {
	for _, issue := range issues {
		switch issue.Code {
		case domain.FacilityFailureMissingReference, domain.FacilityFailureConflict:
			return issue.Code
		}
	}
	return domain.FacilityFailureInvalidConfiguration
}

func fixtureAuthoringIssue(entityKind, entityID string) domain.FacilityIssue {
	issue := domain.FacilityIssue{Code: domain.FacilityFailureInvalidConfiguration, EntityKind: entityKind}
	if entityID != "" {
		issue.EntityID = new(entityID)
	}
	return issue
}

// resetFixtureScene returns every device and fault of session to its
// starting value and clears every terminal's executed commands. It reports
// the sorted IDs of the devices and faults that changed and the cleared
// commands ordered by terminal ID, then command ID.
func resetFixtureScene(
	session *domain.Session,
) (deviceIDs, conditionIDs []string, commands []domain.CommandReference) {
	if facility := session.Facility; facility != nil {
		for index := range facility.Devices {
			device := &facility.Devices[index]
			if device.CurrentStateID != device.InitialStateID {
				device.CurrentStateID = device.InitialStateID
				deviceIDs = append(deviceIDs, device.ID)
			}
		}
		for index := range facility.Conditions {
			condition := &facility.Conditions[index]
			if condition.CurrentActive != condition.InitialActive {
				condition.CurrentActive = condition.InitialActive
				conditionIDs = append(conditionIDs, condition.ID)
			}
		}
	}
	for index := range session.Terminals {
		terminal := &session.Terminals[index]
		for _, commandID := range slices.Sorted(maps.Keys(terminal.CommandStates)) {
			commands = append(commands, domain.CommandReference{TerminalID: terminal.ID, CommandID: commandID})
		}
		terminal.CommandStates = nil
	}
	slices.Sort(deviceIDs)
	slices.Sort(conditionIDs)
	slices.SortFunc(commands, func(left, right domain.CommandReference) int {
		return cmp.Or(cmp.Compare(left.TerminalID, right.TerminalID), cmp.Compare(left.CommandID, right.CommandID))
	})
	return deviceIDs, conditionIDs, commands
}

// fixtureJSONEqual reports whether left and right encode to the same JSON,
// so nil and empty collections compare equal as they do once stored.
func fixtureJSONEqual(left, right any) bool {
	leftData, leftErr := json.Marshal(left)
	rightData, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftData, rightData)
}

// fixtureFacilityEdit changes a candidate facility in place, as one of the
// session store's play changes does, and returns the sorted device and fault
// IDs it affected, or its first failure. No affected ID means unchanged.
type fixtureFacilityEdit func(facility *domain.Facility) (deviceIDs, conditionIDs []string, failure *domain.FacilityIssue)

func fixtureFacilityIssue(code domain.FacilityFailureCode, entityKind, entityID string) *domain.FacilityIssue {
	issue := &domain.FacilityIssue{Code: code, EntityKind: entityKind}
	if entityID != "" {
		issue.EntityID = new(entityID)
	}
	return issue
}

// fixtureResetEdit restores deviceID and the faults scoped to it to their
// starting values.
func fixtureResetEdit(deviceID string) fixtureFacilityEdit {
	return func(facility *domain.Facility) ([]string, []string, *domain.FacilityIssue) {
		if strings.TrimSpace(deviceID) == "" {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureInvalidConfiguration, "device", deviceID)
		}
		device := fixtureFacilityDeviceByID(facility, deviceID)
		if device == nil {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureMissingReference, "device", deviceID)
		}
		var deviceIDs, conditionIDs []string
		if device.CurrentStateID != device.InitialStateID {
			device.CurrentStateID = device.InitialStateID
			deviceIDs = append(deviceIDs, deviceID)
		}
		for index := range facility.Conditions {
			condition := &facility.Conditions[index]
			if condition.Device != nil && condition.Device.DeviceID == deviceID &&
				condition.CurrentActive != condition.InitialActive {
				condition.CurrentActive = condition.InitialActive
				conditionIDs = append(conditionIDs, condition.ID)
			}
		}
		slices.Sort(conditionIDs)
		return deviceIDs, conditionIDs, nil
	}
}

// fixtureTransitionEdit runs transitionID of deviceID with a player
// command's rules.
func fixtureTransitionEdit(deviceID, transitionID string) fixtureFacilityEdit {
	return func(facility *domain.Facility) ([]string, []string, *domain.FacilityIssue) {
		if strings.TrimSpace(deviceID) == "" {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureInvalidConfiguration, "device", deviceID)
		}
		if strings.TrimSpace(transitionID) == "" {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureInvalidConfiguration, "transition", transitionID)
		}
		return resolveFixtureTransitions(facility, []domain.FacilityTransitionRequest{
			{DeviceID: deviceID, TransitionID: transitionID},
		})
	}
}

// fixtureForceEdit sets deviceID to stateID without checking any transition
// or precondition and without running any fault effect.
func fixtureForceEdit(deviceID, stateID string) fixtureFacilityEdit {
	return func(facility *domain.Facility) ([]string, []string, *domain.FacilityIssue) {
		if strings.TrimSpace(deviceID) == "" {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureInvalidConfiguration, "device", deviceID)
		}
		if strings.TrimSpace(stateID) == "" {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureInvalidConfiguration, "state", stateID)
		}
		device := fixtureFacilityDeviceByID(facility, deviceID)
		if device == nil {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureMissingReference, "device", deviceID)
		}
		if !slices.ContainsFunc(device.States, func(state domain.FacilityDeviceState) bool { return state.ID == stateID }) {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureMissingReference, "state", stateID)
		}
		if device.CurrentStateID == stateID {
			return nil, nil, nil
		}
		device.CurrentStateID = stateID
		return []string{deviceID}, nil, nil
	}
}

// fixtureConditionActiveEdit sets the current position of conditionID,
// whatever its scope or recovery list. Its starting position never changes.
func fixtureConditionActiveEdit(conditionID string, active bool) fixtureFacilityEdit {
	return func(facility *domain.Facility) ([]string, []string, *domain.FacilityIssue) {
		if strings.TrimSpace(conditionID) == "" {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureInvalidConfiguration, "condition", conditionID)
		}
		condition := fixtureFacilityConditionByID(facility, conditionID)
		if condition == nil {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureMissingReference, "condition", conditionID)
		}
		if condition.CurrentActive == active {
			return nil, nil, nil
		}
		condition.CurrentActive = active
		return nil, []string{conditionID}, nil
	}
}

// resolveFixtureTransitions applies requests to facility, all or nothing,
// with the session store's world-action rules: each device once, in its
// transition's source state, every precondition met by the facility as it
// was, and consistent fault effects. It returns the sorted IDs of the moved
// devices and of the faults the effects name, or the first failure.
func resolveFixtureTransitions(
	facility *domain.Facility,
	requests []domain.FacilityTransitionRequest,
) (deviceIDs, conditionIDs []string, failure *domain.FacilityIssue) {
	if len(requests) == 0 {
		return nil, nil, fixtureFacilityIssue(domain.FacilityFailureInvalidConfiguration, "action", "")
	}
	destinations := make(map[string]string, len(requests))
	effects := make(map[string]bool)
	for _, request := range requests {
		if _, duplicate := destinations[request.DeviceID]; duplicate {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureDuplicate, "device", request.DeviceID)
		}
		device := fixtureFacilityDeviceByID(facility, request.DeviceID)
		if device == nil {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureMissingReference, "device", request.DeviceID)
		}
		index := slices.IndexFunc(device.Transitions, func(transition domain.FacilityDeviceTransition) bool {
			return transition.ID == request.TransitionID
		})
		if index < 0 {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureMissingReference, "transition", request.TransitionID)
		}
		transition := device.Transitions[index]
		if device.CurrentStateID != transition.SourceStateID {
			return nil, nil, fixtureFacilityIssue(domain.FacilityFailureInvalidTransition, "device", request.DeviceID)
		}
		for _, precondition := range transition.Preconditions {
			required := fixtureFacilityDeviceByID(facility, precondition.DeviceID)
			if required == nil {
				return nil, nil, fixtureFacilityIssue(domain.FacilityFailureMissingReference, "device", precondition.DeviceID)
			}
			if required.CurrentStateID != precondition.StateID {
				return nil, nil, fixtureFacilityIssue(domain.FacilityFailurePreconditionFailed, "device", precondition.DeviceID)
			}
		}
		for _, effect := range transition.ConditionEffects {
			if fixtureFacilityConditionByID(facility, effect.ConditionID) == nil {
				return nil, nil, fixtureFacilityIssue(domain.FacilityFailureMissingReference, "condition", effect.ConditionID)
			}
			if active, seen := effects[effect.ConditionID]; seen && active != effect.Active {
				return nil, nil, fixtureFacilityIssue(domain.FacilityFailureConflict, "condition", effect.ConditionID)
			}
			effects[effect.ConditionID] = effect.Active
		}
		destinations[request.DeviceID] = transition.DestinationStateID
	}
	for deviceID, stateID := range destinations {
		fixtureFacilityDeviceByID(facility, deviceID).CurrentStateID = stateID
	}
	for conditionID, active := range effects {
		fixtureFacilityConditionByID(facility, conditionID).CurrentActive = active
	}
	return slices.Sorted(maps.Keys(destinations)), slices.Sorted(maps.Keys(effects)), nil
}

// fixtureCommandTransitions resolves a command's authored action to its
// transition requests, as the coordinator does when the request arrives.
func fixtureCommandTransitions(
	facility *domain.Facility,
	action *domain.FacilityActionConfig,
) ([]domain.FacilityTransitionRequest, *domain.FacilityIssue) {
	switch {
	case action.Transitions != nil && action.RecoveryProgramID == nil:
		return domain.CloneFacilityTransitionRequests(action.Transitions.Transitions), nil
	case action.Transitions == nil && action.RecoveryProgramID != nil:
		requests, issues := domain.ExpandRecoveryProgram(facility, *action.RecoveryProgramID)
		if len(issues) != 0 {
			issue := issues[0]
			return nil, &issue
		}
		return requests, nil
	default:
		return nil, fixtureFacilityIssue(domain.FacilityFailureInvalidConfiguration, "action", "")
	}
}

// fixtureAuthoredActionRequests returns the transition requests an authored
// action names, its own or its recovery program's, as the coordinator names
// the devices of a refused request.
func fixtureAuthoredActionRequests(
	facility *domain.Facility,
	action *domain.FacilityActionConfig,
) []domain.FacilityTransitionRequest {
	switch {
	case action.Transitions != nil:
		return action.Transitions.Transitions
	case action.RecoveryProgramID != nil && facility != nil:
		programID := strings.TrimSpace(*action.RecoveryProgramID)
		for _, program := range facility.RecoveryPrograms {
			if program.ID == programID {
				return program.Transitions
			}
		}
	}
	return nil
}

// fixtureBlockingConditions returns the active conditions that block
// capability on terminal, as the coordinator's blockingFacilityConditions
// does: a terminal-scoped fault on that terminal, or a device-scoped one whose
// device the terminal's content references.
func fixtureBlockingConditions(
	facility *domain.Facility,
	terminal domain.Terminal,
	capability domain.FacilityCapability,
) []domain.DiagnosticCondition {
	var blocking []domain.DiagnosticCondition
	for _, condition := range facility.Conditions {
		if !condition.CurrentActive || !slices.ContainsFunc(condition.Effects, func(effect domain.DiagnosticEffect) bool {
			return effect.CapabilityBlock != nil && effect.CapabilityBlock.Capability == capability
		}) {
			continue
		}
		switch {
		case condition.Terminal != nil && condition.Device == nil:
			if condition.Terminal.TerminalID == terminal.ID {
				blocking = append(blocking, condition)
			}
		case condition.Device != nil && condition.Terminal == nil:
			if fixtureContentReferencesDevice(terminal.Root, facility, condition.Device.DeviceID) {
				blocking = append(blocking, condition)
			}
		}
	}
	return blocking
}

// fixtureFaultBlockChanges mirrors the coordinator's facilityBlockRefusalChanges:
// one refusal per device in the union of the blocking device faults' devices
// and targetDeviceIDs.
func fixtureFaultBlockChanges(
	terminalID, commandID, entryID string,
	capability domain.FacilityCapability,
	conditions []domain.DiagnosticCondition,
	targetDeviceIDs []string,
) []domain.FacilityChange {
	deviceIDs := slices.Clone(targetDeviceIDs)
	var conditionIDs []string
	for _, condition := range conditions {
		conditionIDs = append(conditionIDs, condition.ID)
		if condition.Device != nil {
			deviceIDs = append(deviceIDs, condition.Device.DeviceID)
		}
	}
	slices.Sort(conditionIDs)
	slices.Sort(deviceIDs)
	var changes []domain.FacilityChange
	for _, deviceID := range slices.Compact(deviceIDs) {
		changes = append(changes, domain.FacilityChange{DeviceID: deviceID, PlayerRefusal: &domain.FacilityChangePlayerRefusal{
			TerminalID: terminalID, CommandID: commandID, EntryID: entryID, Reason: domain.FacilityChangeRefusalFaultBlocked,
			Capability: capability, ConditionIDs: slices.Compact(slices.Clone(conditionIDs)), Attempts: 1,
		}})
	}
	return changes
}

// fixtureContentReferencesDevice reports whether node or a descendant names
// deviceID in a display rule, a text variant, or a facility action.
func fixtureContentReferencesDevice(node domain.ContentNode, facility *domain.Facility, deviceID string) bool {
	names := func(equality *domain.FacilityStateEquality) bool {
		return equality != nil && equality.DeviceID == deviceID
	}
	variantNames := func(variant domain.FacilityTextVariant) bool { return variant.When.DeviceID == deviceID }
	if names(node.VisibleWhen) || names(node.AvailableWhen) || slices.ContainsFunc(node.FacilityNameVariants, variantNames) ||
		slices.ContainsFunc(node.Blocks, func(block domain.EntryContentBlock) bool {
			return slices.ContainsFunc(block.FacilityTextVariants, variantNames)
		}) {
		return true
	}
	if node.StateChange != nil && node.StateChange.FacilityAction != nil {
		action := node.StateChange.FacilityAction
		var requests []domain.FacilityTransitionRequest
		if action.Transitions != nil {
			requests = action.Transitions.Transitions
		} else if action.RecoveryProgramID != nil {
			requests, _ = domain.ExpandRecoveryProgram(facility, *action.RecoveryProgramID)
		}
		if slices.ContainsFunc(requests, func(request domain.FacilityTransitionRequest) bool {
			return request.DeviceID == deviceID
		}) {
			return true
		}
	}
	return slices.ContainsFunc(node.Children, func(child domain.ContentNode) bool {
		return fixtureContentReferencesDevice(child, facility, deviceID)
	})
}

// fixtureRefusalReason maps the facility failure of a player request to its
// feed reason, as the coordinator does. A duplicate decision, or no failure,
// records nothing.
func fixtureRefusalReason(failure domain.FacilityFailureCode) domain.FacilityChangeRefusalReason {
	switch failure {
	case "", domain.FacilityFailureUnspecified, domain.FacilityFailureDuplicate:
		return ""
	case domain.FacilityFailureRejected:
		return domain.FacilityChangeRefusalDeclined
	case domain.FacilityFailurePreconditionFailed:
		return domain.FacilityChangeRefusalPreconditionFailed
	case domain.FacilityFailureInvalidTransition:
		return domain.FacilityChangeRefusalTransitionUnavailable
	case domain.FacilityFailureStaleRevision:
		return domain.FacilityChangeRefusalStale
	default:
		return domain.FacilityChangeRefusalFailed
	}
}

// add records changes in order with the next sequence and the commit time
// at. An entry for a device missing from facility is skipped.
func (feed *fixtureFacilityFeed) add(facility *domain.Facility, at time.Time, changes ...domain.FacilityChange) {
	for _, change := range changes {
		if fixtureFacilityDeviceByID(facility, change.DeviceID) == nil {
			continue
		}
		feed.sequence++
		change.Sequence = feed.sequence
		change.OccurredAtUnixMs = at.UnixMilli()
		if feed.changes == nil {
			feed.changes = make(map[string][]domain.FacilityChange)
		}
		previous := feed.changes[change.DeviceID]
		// A repeated fault-block refusal replaces the newest entry and counts
		// one more attempt, as the coordinator's feed does.
		if len(previous) != 0 && fixtureRepeatsFaultBlock(previous[0], change) {
			refusal := *change.PlayerRefusal
			refusal.Attempts = max(previous[0].PlayerRefusal.Attempts, 1) + 1
			change.PlayerRefusal = &refusal
			previous = previous[1:]
		}
		entries := append([]domain.FacilityChange{change}, previous...)
		feed.changes[change.DeviceID] = entries[:min(len(entries), fixtureFacilityChangeLimit)]
	}
}

func fixtureRepeatsFaultBlock(newest, change domain.FacilityChange) bool {
	left, right := newest.PlayerRefusal, change.PlayerRefusal
	return left != nil && right != nil &&
		right.Reason == domain.FacilityChangeRefusalFaultBlocked && left.Reason == right.Reason &&
		left.TerminalID == right.TerminalID && left.CommandID == right.CommandID &&
		left.EntryID == right.EntryID && left.Capability == right.Capability &&
		slices.Equal(left.ConditionIDs, right.ConditionIDs)
}

// clear empties the feed, as opening a session does. The sequence goes on.
func (feed *fixtureFacilityFeed) clear() {
	feed.changes = nil
}

// prune drops the feeds of devices missing from facility.
func (feed *fixtureFacilityFeed) prune(facility *domain.Facility) {
	maps.DeleteFunc(feed.changes, func(deviceID string, _ []domain.FacilityChange) bool {
		return fixtureFacilityDeviceByID(facility, deviceID) == nil
	})
}

// snapshot flattens every device's feed, newest first by sequence. An empty
// feed yields nil.
func (feed *fixtureFacilityFeed) snapshot() []domain.FacilityChange {
	var flat []domain.FacilityChange
	for _, entries := range feed.changes {
		flat = append(flat, domain.CloneFacilityChanges(entries)...)
	}
	slices.SortFunc(flat, func(left, right domain.FacilityChange) int {
		return cmp.Compare(right.Sequence, left.Sequence)
	})
	return flat
}

// fixtureMovedDevice returns the states deviceID moved between, when it moved.
func fixtureMovedDevice(previous, resulting *domain.Facility, deviceID string) (from, to string, moved bool) {
	before := fixtureFacilityDeviceByID(previous, deviceID)
	after := fixtureFacilityDeviceByID(resulting, deviceID)
	if before == nil || after == nil || before.CurrentStateID == after.CurrentStateID {
		return "", "", false
	}
	return before.CurrentStateID, after.CurrentStateID, true
}

// fixtureDeviceReset describes a reset of deviceID, or returns nil when
// neither its state nor its device-scoped faults changed.
func fixtureDeviceReset(previous, resulting *domain.Facility, deviceID string) *domain.FacilityChangeReset {
	before := fixtureFacilityDeviceByID(previous, deviceID)
	after := fixtureFacilityDeviceByID(resulting, deviceID)
	if before == nil || after == nil {
		return nil
	}
	var conditionIDs []string
	for _, condition := range resulting.Conditions {
		if condition.Device == nil || condition.Device.DeviceID != deviceID {
			continue
		}
		if prior := fixtureFacilityConditionByID(previous, condition.ID); prior != nil &&
			prior.CurrentActive != condition.CurrentActive {
			conditionIDs = append(conditionIDs, condition.ID)
		}
	}
	if before.CurrentStateID == after.CurrentStateID && len(conditionIDs) == 0 {
		return nil
	}
	slices.Sort(conditionIDs)
	return &domain.FacilityChangeReset{
		FromStateID: before.CurrentStateID, ToStateID: after.CurrentStateID, ConditionIDs: conditionIDs,
	}
}

// fixtureSceneResetChanges records one scene-reset entry per device the reset
// changed, in device ID order.
func fixtureSceneResetChanges(previous, resulting *domain.Facility) []domain.FacilityChange {
	if resulting == nil {
		return nil
	}
	var changes []domain.FacilityChange
	for _, device := range resulting.Devices {
		if reset := fixtureDeviceReset(previous, resulting, device.ID); reset != nil {
			changes = append(changes, domain.FacilityChange{DeviceID: device.ID, SceneReset: reset})
		}
	}
	slices.SortStableFunc(changes, func(left, right domain.FacilityChange) int {
		return strings.Compare(left.DeviceID, right.DeviceID)
	})
	return changes
}

// fixturePlayerCommandChanges records each device an approved player command
// moved, in device ID order.
func fixturePlayerCommandChanges(
	previous, resulting *domain.Facility,
	terminalID, commandID string,
	requests []domain.FacilityTransitionRequest,
) []domain.FacilityChange {
	ordered := slices.Clone(requests)
	slices.SortStableFunc(ordered, func(left, right domain.FacilityTransitionRequest) int {
		return strings.Compare(left.DeviceID, right.DeviceID)
	})
	var changes []domain.FacilityChange
	for _, request := range ordered {
		if from, to, moved := fixtureMovedDevice(previous, resulting, request.DeviceID); moved {
			changes = append(changes, domain.FacilityChange{
				DeviceID: request.DeviceID,
				PlayerCommand: &domain.FacilityChangePlayerCommand{
					TerminalID: terminalID, CommandID: commandID, TransitionID: request.TransitionID,
					FromStateID: from, ToStateID: to,
				},
			})
		}
	}
	return changes
}

// fixturePlayerRefusalChanges records one refusal per device a player request
// targeted, in device ID order.
func fixturePlayerRefusalChanges(
	terminalID, commandID string,
	requests []domain.FacilityTransitionRequest,
	reason domain.FacilityChangeRefusalReason,
) []domain.FacilityChange {
	deviceIDs := make([]string, 0, len(requests))
	for _, request := range requests {
		deviceIDs = append(deviceIDs, request.DeviceID)
	}
	slices.Sort(deviceIDs)
	var changes []domain.FacilityChange
	for _, deviceID := range slices.Compact(deviceIDs) {
		changes = append(changes, domain.FacilityChange{
			DeviceID: deviceID,
			PlayerRefusal: &domain.FacilityChangePlayerRefusal{
				TerminalID: terminalID, CommandID: commandID, Reason: reason,
			},
		})
	}
	return changes
}

func (state *fixtureFacilityDiagnosticState) reset(scenario string) error {
	session, activeConditionID, err := facilityDiagnosticSession(strings.TrimSpace(scenario))
	if err != nil {
		return err
	}
	if err := domain.ValidateSession(session); err != nil {
		return fmt.Errorf("invalid facility diagnostic fixture: %w", err)
	}
	state.mu.Lock()
	state.active = true
	state.scenario = strings.TrimSpace(scenario)
	state.session = domain.CloneSession(session)
	state.audit = fixtureFacilityDiagnosticAudit{}
	state.mu.Unlock()
	if activeConditionID == "" {
		return errors.New("facility diagnostic fixture has no active condition")
	}
	return nil
}

// deactivate ends the diagnostics fixture and reports whether it was active.
func (state *fixtureFacilityDiagnosticState) deactivate() bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	wasActive := state.active
	state.active = false
	return wasActive
}

func (state *fixtureFacilityDiagnosticState) sessionSnapshot() (domain.Session, bool) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.active {
		return domain.Session{}, false
	}
	return domain.CloneSession(state.session), true
}

func (state *fixtureFacilityDiagnosticState) projectionFacility() *domain.Facility {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.active {
		return nil
	}
	return domain.CloneFacility(state.session.Facility)
}

func (state *fixtureFacilityDiagnosticState) target() (domain.TerminalTarget, bool) {
	session, ok := state.sessionSnapshot()
	if !ok {
		return domain.TerminalTarget{}, false
	}
	terminal := fixtureTerminalByID(&session, fixtureFacilityDiagnosticTerminalID)
	if terminal == nil {
		return domain.TerminalTarget{}, false
	}
	return fixtureTarget(*terminal), true
}

func (state *fixtureFacilityDiagnosticState) replay() {
	state.mu.Lock()
	state.audit.ProjectionReplays++
	state.mu.Unlock()
}

// recover clears an active fault when the Overseer approves its recovery
// command.
func (state *fixtureFacilityDiagnosticState) recover(conditionID string) (domain.FacilityOperationResult, error) {
	state.mu.Lock()
	defer state.mu.Unlock()
	result, err := state.setConditionActiveLocked(conditionID, false)
	if err == nil {
		state.audit.ApprovedRecoveries++
	}
	return result, err
}

// setConditionActive is the Overseer's fault switch,
// SetFacilityConditionActive.
func (state *fixtureFacilityDiagnosticState) setConditionActive(
	conditionID string,
	active bool,
) (domain.FacilityOperationResult, error) {
	state.mu.Lock()
	defer state.mu.Unlock()
	result, err := state.setConditionActiveLocked(conditionID, active)
	if err == nil {
		state.audit.ConditionSwitches++
	}
	return result, err
}

// setConditionActiveLocked moves one fault to the given position in one
// durable write. A fault already there is an error.
func (state *fixtureFacilityDiagnosticState) setConditionActiveLocked(
	conditionID string,
	active bool,
) (domain.FacilityOperationResult, error) {
	if !state.active || state.session.Facility == nil {
		return domain.FacilityOperationResult{}, errors.New("facility diagnostic fixture is inactive")
	}
	condition := fixtureDiagnosticConditionByID(state.session.Facility, conditionID)
	if condition == nil || condition.CurrentActive == active {
		return domain.FacilityOperationResult{}, errors.New("diagnostic condition is missing or already in that position")
	}
	previous := state.session.Facility.Revision
	condition.CurrentActive = active
	state.session.Facility.Revision++
	state.audit.DurableWrites++
	canonical := domain.CloneSession(state.session)
	return domain.FacilityOperationResult{
		OK: true, Changed: true, PreviousFacilityRevision: previous,
		ResultingFacilityRevision: state.session.Facility.Revision,
		AffectedConditionIDs:      []string{conditionID}, Session: &canonical,
	}, nil
}

func (state *fixtureFacilityDiagnosticState) snapshot() fixtureFacilityDiagnosticSnapshot {
	state.mu.Lock()
	defer state.mu.Unlock()
	conditionStates := make(map[string]bool)
	activeCondition := map[string]string{}
	blocked := make([]domain.FacilityCapability, 0)
	presentationEffects := make([]domain.TerminalPresentationEffect, 0)
	if state.session.Facility != nil {
		for _, condition := range state.session.Facility.Conditions {
			conditionStates[condition.ID] = condition.CurrentActive
			if !condition.CurrentActive {
				continue
			}
			activeCondition["id"] = condition.ID
			activeCondition["category"] = string(condition.Category)
			if condition.CustomCategory != "" {
				activeCondition["customCategory"] = condition.CustomCategory
			}
			for _, effect := range condition.Effects {
				if effect.CapabilityBlock != nil {
					blocked = append(blocked, effect.CapabilityBlock.Capability)
				}
				if effect.DisplayInstability != nil {
					presentationEffects = append(presentationEffects, domain.TerminalPresentationEffectDisplayUnstable)
				}
			}
		}
	}
	return fixtureFacilityDiagnosticSnapshot{
		ActiveCondition: activeCondition,
		Facility: fixtureFacilitySnapshot{
			Revision:        fixtureSessionFacilityRevision(state.session),
			ConditionStates: conditionStates,
		},
		BlockedCapabilities: blocked, PresentationEffects: presentationEffects,
		AuthoredRecordDigest:  fixtureDiagnosticDigest(fixtureDiagnosticAuthoredRecord()),
		AuthoredContentDigest: fixtureDiagnosticDigest(fixtureDiagnosticAuthoredContent()),
		Audit:                 state.audit,
	}
}

func fixtureDiagnosticConditionByID(facility *domain.Facility, conditionID string) *domain.DiagnosticCondition {
	if facility == nil {
		return nil
	}
	for index := range facility.Conditions {
		if facility.Conditions[index].ID == conditionID {
			return &facility.Conditions[index]
		}
	}
	return nil
}

func fixtureDiagnosticDigest(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}

func fixtureDiagnosticAuthoredRecord() string {
	return strings.Repeat("RECORD 04-B // SECTOR 7 CORRIDOR PRESSURE NOMINAL\n", 96) + "END OF AUTHORED RECORD"
}

func fixtureDiagnosticDamagedRecord() string {
	return strings.Repeat("R_C_RD 04-B // S_CT_R 7 C_RR_PT_D ??__??\n", 96) + "_ND _F D_M_G_D R_C_RD"
}

// fixtureDiagnosticAffectedEntryText is the blockable entry's own text, which
// no refusal or error message shares, so a journey can tell it opened.
const fixtureDiagnosticAffectedEntryText = "AFFECTED ENTRY TEXT // READABLE"

func fixtureDiagnosticAuthoredContent() string {
	return "STABLE REFERENCE\nAFFECTED ENTRY\nAFFECTED COMMAND\nREMOTE TERMINAL\nDAMAGED RECORD"
}

func facilityDiagnosticSession(scenario string) (domain.Session, string, error) {
	conditionID := map[string]string{
		"offline":                   fixtureFacilityOfflineConditionID,
		"unpowered":                 fixtureFacilityUnpoweredConditionID,
		"transition-recovery":       fixtureFacilityUnpoweredConditionID,
		"network-isolated":          fixtureFacilityNetworkConditionID,
		"program-recovery":          fixtureFacilityNetworkConditionID,
		"storage-damaged":           fixtureFacilityStorageConditionID,
		"storage-damaged-multipage": fixtureFacilityStorageConditionID,
		"authorization-corrupted":   fixtureFacilityCondition,
		"private-recovery-escape":   fixtureFacilityCondition,
		"display-unstable":          fixtureFacilityDisplayConditionID,
		"custom":                    fixtureFacilityCustomConditionID,
	}[scenario]
	if conditionID == "" {
		return domain.Session{}, "", fmt.Errorf("unknown facility diagnostic scenario %q", scenario)
	}

	privateRecovery := true
	terminalScope := func() *domain.DiagnosticTerminalScope {
		return &domain.DiagnosticTerminalScope{TerminalID: fixtureFacilityDiagnosticTerminalID}
	}
	privateReference := func() domain.DiagnosticRecoveryReference {
		return domain.DiagnosticRecoveryReference{PrivateOverseerAction: &privateRecovery}
	}
	capability := func(value domain.FacilityCapability) domain.DiagnosticEffect {
		return domain.DiagnosticEffect{CapabilityBlock: &domain.CapabilityBlockEffect{Capability: value}}
	}
	condition := func(id, name string, category domain.DiagnosticConditionCategory, effects ...domain.DiagnosticEffect) domain.DiagnosticCondition {
		active := id == conditionID
		return domain.DiagnosticCondition{
			ID: id, Name: name, Category: category, Terminal: terminalScope(),
			InitialActive: active, CurrentActive: active, Effects: effects,
			Recovery: []domain.DiagnosticRecoveryReference{privateReference()},
		}
	}

	conditions := []domain.DiagnosticCondition{
		condition(fixtureFacilityOfflineConditionID, "Security terminal offline", domain.DiagnosticConditionCategoryOffline,
			capability(domain.FacilityCapabilityViewEntry)),
		condition(fixtureFacilityUnpoweredConditionID, "Reactor controls unpowered", domain.DiagnosticConditionCategoryUnpowered,
			capability(domain.FacilityCapabilityExecuteCommand)),
		condition(fixtureFacilityNetworkConditionID, "Operations network isolated", domain.DiagnosticConditionCategoryNetworkIsolated,
			capability(domain.FacilityCapabilityTerminalTransition), capability(domain.FacilityCapabilityRunRecoveryProgram),
			domain.DiagnosticEffect{DiagnosticPath: &domain.DiagnosticPathEffect{
				TerminalID: fixtureFacilityDiagnosticTerminalID, NodeID: "diagnostic-isolation",
			}}),
		condition(fixtureFacilityStorageConditionID, "Archive storage damaged", domain.DiagnosticConditionCategoryStorageDamaged,
			domain.DiagnosticEffect{RecordSubstitution: &domain.RecordSubstitutionEffect{
				TerminalID: fixtureFacilityDiagnosticTerminalID, BlockID: "block-damaged-record",
				ReplacementText: fixtureDiagnosticDamagedRecord(),
			}}),
		condition(fixtureFacilityCondition, "Security authorization corrupted", domain.DiagnosticConditionCategoryAuthorizationCorrupted,
			capability(domain.FacilityCapabilityExecuteCommand)),
		condition(fixtureFacilityDisplayConditionID, "Reactor display unstable", domain.DiagnosticConditionCategoryDisplayUnstable,
			domain.DiagnosticEffect{DisplayInstability: &domain.DisplayInstabilityEffect{}}),
		condition(fixtureFacilityCustomConditionID, "Cooling loop contamination", domain.DiagnosticConditionCategoryCustom,
			capability(domain.FacilityCapabilityHack)),
	}
	conditions[len(conditions)-1].CustomCategory = "coolant-contamination"
	if scenario == "transition-recovery" {
		// A player recovery command on the blocked terminal must itself be
		// runnable, so this scenario's power fault blocks only remote access,
		// which the scenario does not offer.
		conditions[1].Effects = []domain.DiagnosticEffect{capability(domain.FacilityCapabilityTerminalTransition)}
	}

	state := func(id, name string) domain.FacilityDeviceState {
		return domain.FacilityDeviceState{ID: id, Name: name}
	}
	devices := []domain.FacilityDevice{
		{
			ID: fixtureFacilityPowerID, Name: "Primary power grid", Kind: domain.FacilityDeviceKindPowerGrid,
			InitialStateID: "offline", CurrentStateID: "offline",
			States: []domain.FacilityDeviceState{state("offline", "Offline"), state("online", "Online")},
			Transitions: []domain.FacilityDeviceTransition{{
				ID: "restore", Name: "Restore primary power", SourceStateID: "offline", DestinationStateID: "online",
				ConditionEffects: []domain.FacilityConditionEffect{{ConditionID: fixtureFacilityUnpoweredConditionID, Active: false}},
				Recovery:         true,
			}},
		},
		{
			ID: fixtureFacilityNetworkID, Name: "Operations network", Kind: domain.FacilityDeviceKindNetworkSegment,
			InitialStateID: "isolated", CurrentStateID: "isolated",
			States: []domain.FacilityDeviceState{state("isolated", "Isolated"), state("connected", "Connected")},
			Transitions: []domain.FacilityDeviceTransition{{
				ID: "reconnect", Name: "Reconnect operations network", SourceStateID: "isolated", DestinationStateID: "connected",
				ConditionEffects: []domain.FacilityConditionEffect{{ConditionID: fixtureFacilityNetworkConditionID, Active: false}},
				Recovery:         true,
			}},
		},
	}
	conditions[1].Recovery = append(conditions[1].Recovery, domain.DiagnosticRecoveryReference{
		Transition: &domain.FacilityTransitionRequest{DeviceID: fixtureFacilityPowerID, TransitionID: "restore"},
	})
	programID := fixtureFacilityNetworkRecoveryProgramID
	conditions[2].Recovery = append(conditions[2].Recovery, domain.DiagnosticRecoveryReference{RecoveryProgramID: &programID})

	falseVisibility := &domain.FacilityStateEquality{DeviceID: fixtureFacilityPowerID, StateID: "online"}
	entry := func(id, name, description string) domain.ContentNode {
		return domain.ContentNode{ID: id, Type: domain.NodeEntry, Name: name, Description: description}
	}
	stableReference := entry("stable-reference", "STABLE REFERENCE", "AUTHORED CONTENT REMAINS INTACT")
	command := func(id, name string) domain.ContentNode {
		return domain.ContentNode{ID: id, Type: domain.NodeCommand, Name: name, Text: name + " COMPLETE"}
	}
	remoteTerminal := domain.ContentNode{
		ID: "remote-terminal", Type: domain.NodeCommand, Name: "REMOTE TERMINAL",
		TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: fixtureFacilityDiagnosticRemoteID},
	}
	recoveryProgramID := fixtureFacilityNetworkRecoveryProgramID
	runRecoveryProgram := domain.ContentNode{
		ID: "run-recovery-program", Type: domain.NodeCommand, Name: "RUN RECOVERY PROGRAM", Text: "RECOVERY PROGRAM COMPLETE",
		StateChange: &domain.StateChangeConfig{
			CompletedName: "RECOVERY PROGRAM RAN", ConfirmationText: "Run the network recovery program?",
			FacilityAction: &domain.FacilityActionConfig{RecoveryProgramID: &recoveryProgramID},
		},
	}
	diagnosticPath := domain.ContentNode{
		ID: "diagnostic-isolation", Type: domain.NodeEntry, Name: "ISOLATION DIAGNOSTICS",
		Description: "NETWORK SEGMENT ISOLATED // BACK PATH AVAILABLE", VisibleWhen: falseVisibility,
	}
	damagedRecord := domain.ContentNode{
		ID: "damaged-record", Type: domain.NodeEntry, Name: "DAMAGED RECORD",
		Blocks: []domain.EntryContentBlock{{ID: "block-damaged-record", InitialText: fixtureDiagnosticAuthoredRecord()}},
	}
	restorePower := domain.ContentNode{
		ID: "restore-primary-power", Type: domain.NodeCommand, Name: "RESTORE PRIMARY POWER", Text: "PRIMARY POWER RESTORED",
	}
	recoverNetwork := domain.ContentNode{
		ID: "run-network-recovery", Type: domain.NodeCommand, Name: "RUN NETWORK RECOVERY HOLOTAPE", Text: "NETWORK RECOVERY COMPLETE",
	}
	children := []domain.ContentNode{stableReference, diagnosticPath, damagedRecord}
	switch scenario {
	case "offline":
		children = append(children, entry("affected-entry", "AFFECTED ENTRY", fixtureDiagnosticAffectedEntryText))
	case "unpowered":
		children = append(children, command("affected-command", "AFFECTED COMMAND"))
	case "transition-recovery":
		children = append(children, restorePower)
	case "network-isolated":
		children = append(children, remoteTerminal, runRecoveryProgram)
	case "program-recovery":
		children = append(children, recoverNetwork)
	case "authorization-corrupted":
		children = append(children, command("security-override", "SECURITY OVERRIDE"))
	case "private-recovery-escape":
		children = append(children, command("affected-command", "AFFECTED COMMAND"))
	}
	hackLevel := 0
	if scenario == "custom" {
		// The coolant fault blocks hacking, so the terminal starts locked.
		hackLevel = 1
	}
	session := domain.Session{
		Version: 1, Name: "Facility diagnostic fixture",
		Terminals: []domain.Terminal{
			{
				ID: fixtureFacilityDiagnosticTerminalID, Name: "Facility diagnostics", IntroText: "FACILITY DIAGNOSTIC NETWORK",
				HackLevel: hackLevel,
				Root:      domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: children},
			},
			{
				ID: fixtureFacilityDiagnosticRemoteID, Name: "Remote diagnostics", IntroText: "REMOTE DIAGNOSTICS",
				Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}},
			},
		},
		TerminalGroups: []domain.TerminalGroup{{
			ID: "facility-diagnostics", Name: "Facility diagnostics",
			TerminalIDs: []string{fixtureFacilityDiagnosticTerminalID, fixtureFacilityDiagnosticRemoteID},
		}},
		Facility: &domain.Facility{
			Revision: 7, Devices: devices, Conditions: conditions,
			RecoveryPrograms: []domain.RecoveryProgram{{
				ID: fixtureFacilityNetworkRecoveryProgramID, Name: "VAULT-TEC NETWORK RECOVERY",
				Transitions: []domain.FacilityTransitionRequest{{DeviceID: fixtureFacilityNetworkID, TransitionID: "reconnect"}},
			}},
		},
	}
	return session, conditionID, nil
}

func (state *fixtureFacilityPlayerState) reset(scenario string) error {
	scenario = strings.TrimSpace(scenario)
	if scenario == "" {
		scenario = "ready"
	}
	switch scenario {
	case "ready", "stale-revision", "conflict", "persistence-failure", "concurrent-resolution", "shared-projection",
		"force-failure", "command-blocked":
	default:
		return fmt.Errorf("unknown facility player-state scenario %q", scenario)
	}

	state.mu.Lock()
	defer state.mu.Unlock()
	state.scenario = scenario
	state.sharedProjection = scenario == "shared-projection"
	session := facilityPlayerSession(nil)
	if state.sharedProjection {
		session = facilityProjectionSession()
	}
	if scenario == "command-blocked" {
		// The door's fault also blocks running commands, so the coordinator
		// itself refuses the player and feeds the door.
		condition := &session.Facility.Conditions[0]
		condition.Effects = append(condition.Effects, domain.DiagnosticEffect{
			CapabilityBlock: &domain.CapabilityBlockEffect{Capability: domain.FacilityCapabilityExecuteCommand},
		})
	}
	state.fixtureCanonicalSession = fixtureCanonicalSession{session: session, sessionRevision: 1, authoringRevision: 1}
	state.resetNavigationFor = ""
	state.appliedRequests = make(map[string]struct{})
	state.lastRequestID = ""
	state.lastResult = nil
	state.resolutionAttempts = 0
	state.durableWrites = 0
	state.successfulActions = 0
	state.duplicateResults = 0
	state.authoringSaves = 0
	state.sceneResets = 0
	return nil
}

// opened returns the canonical session as the Overseer opens it.
func (state *fixtureFacilityPlayerState) opened() fixtureOpenedSession {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.openedLocked()
}

// canonicalFacility returns the facility the coordinator installs for this
// store.
func (state *fixtureFacilityPlayerState) canonicalFacility() *domain.Facility {
	state.mu.Lock()
	defer state.mu.Unlock()
	return domain.CloneFacility(state.session.Facility)
}

func (state *fixtureFacilityPlayerState) target(terminalID string) (domain.TerminalTarget, bool) {
	state.mu.Lock()
	defer state.mu.Unlock()
	terminal := fixtureTerminalByID(&state.session, terminalID)
	if terminal == nil {
		return domain.TerminalTarget{}, false
	}
	return fixtureTarget(*terminal), true
}

// projectionFacility returns the facility the fixture lifecycle projects in
// place of the coordinator's, which only the shared-projection scenario has.
func (state *fixtureFacilityPlayerState) projectionFacility() *domain.Facility {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.sharedProjection {
		return nil
	}
	return domain.CloneFacility(state.session.Facility)
}

func (state *fixtureFacilityPlayerState) describe(request fixturePresentationRequest) fixturePresentationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.describeLocked(request)
}

func (state *fixtureFacilityPlayerState) resetNavigation(terminalID string) {
	state.mu.Lock()
	state.resetNavigationFor = terminalID
	state.mu.Unlock()
}

func (state *fixtureFacilityPlayerState) takeNavigationReset(terminalID string) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.resetNavigationFor != terminalID {
		return false
	}
	state.resetNavigationFor = ""
	return true
}

func (state *fixtureFacilityPlayerState) applyProjectionTransition() error {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.sharedProjection || state.session.Facility == nil {
		return errors.New("shared facility projection is not active")
	}
	facility := state.session.Facility
	door := fixtureFacilityDeviceByID(facility, fixtureFacilityDoorID)
	alarm := fixtureFacilityDeviceByID(facility, fixtureFacilityAlarmID)
	if door == nil || alarm == nil {
		return errors.New("shared facility projection is incomplete")
	}
	if door.CurrentStateID == "open" && alarm.CurrentStateID == "silent" {
		return nil
	}
	if door.CurrentStateID != "locked" || alarm.CurrentStateID != "armed" {
		return errors.New("shared facility projection has an invalid transition source")
	}
	door.CurrentStateID = "open"
	alarm.CurrentStateID = "silent"
	security := fixtureTerminalByID(&state.session, fixtureFacilityTerminalID)
	if security == nil {
		return errors.New("shared facility security terminal is missing")
	}
	security.CommandStates = map[string]domain.CommandExecutionState{
		fixtureFacilityCommandID: {
			CompletedName: "SECURITY DOOR OPEN // LEGACY SNAPSHOT", ResultText: "Previously completed command result.",
			EntryContentChange: &domain.EntryContentChange{
				BlockID: "block-security-door", CompletedText: "SECURITY DOOR: LEGACY COMMAND COMPLETE",
			},
		},
	}
	for index := range facility.Conditions {
		if facility.Conditions[index].ID == fixtureFacilityCondition {
			facility.Conditions[index].CurrentActive = false
		}
	}
	facility.Revision++
	state.sessionRevision++
	return nil
}

func (state *fixtureFacilityPlayerState) moveTerminal(terminalID, groupID string) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.sharedProjection {
		return errors.New("shared facility projection is not active")
	}
	if fixtureTerminalByID(&state.session, terminalID) == nil {
		return fmt.Errorf("unknown shared facility terminal %q", terminalID)
	}
	groups := state.session.TerminalGroups
	targetGroup := -1
	for index := range groups {
		group := &groups[index]
		if group.ID == groupID {
			targetGroup = index
		}
		group.TerminalIDs = removeFixtureString(group.TerminalIDs, terminalID)
	}
	if targetGroup < 0 {
		return fmt.Errorf("unknown shared facility group %q", groupID)
	}
	groups[targetGroup].TerminalIDs = append(groups[targetGroup].TerminalIDs, terminalID)
	// A group replacement is an authored change.
	state.sessionRevision++
	state.authoringRevision++
	return nil
}

func (state *fixtureFacilityPlayerState) scenarioForAttempt(requestID string) string {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.resolutionAttempts++
	if state.lastRequestID == "" {
		state.lastRequestID = requestID
	}
	return state.scenario
}

// ApplyWorldAction applies an approved command's device transitions and its
// completed state to the canonical session in one durable write.
func (state *fixtureFacilityPlayerState) ApplyWorldAction(
	_ context.Context,
	request control.FacilityMutationRequest,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	switch state.scenario {
	case "stale-revision":
		return state.worldActionFailureLocked(request.CorrelationID, domain.FacilityFailureStaleRevision)
	case "persistence-failure":
		return state.worldActionFailureLocked(request.CorrelationID, domain.FacilityFailurePersistenceFailed)
	}
	if _, applied := state.appliedRequests[request.CorrelationID]; applied {
		return fixtureFacilityOperationResult(state.recordDuplicateLocked(request.CorrelationID), state.sessionRevision, nil)
	}
	previousRevision := fixtureSessionFacilityRevision(state.session)
	if request.ExpectedFacilityRevision != previousRevision {
		return state.worldActionFailureLocked(request.CorrelationID, domain.FacilityFailureStaleRevision)
	}

	candidate := domain.CloneSession(state.session)
	deviceIDs, conditionIDs, failure := applyFixtureTransitions(candidate.Facility, request.Transitions)
	if failure != domain.FacilityFailureUnspecified {
		return state.worldActionFailureLocked(request.CorrelationID, failure)
	}
	terminal := fixtureTerminalByID(&candidate, request.TerminalID)
	if terminal == nil {
		return state.worldActionFailureLocked(request.CorrelationID, domain.FacilityFailureMissingReference)
	}
	command := fixtureNodeByID(&terminal.Root, request.CommandID)
	if command == nil || command.StateChange == nil {
		return state.worldActionFailureLocked(request.CorrelationID, domain.FacilityFailureMissingReference)
	}
	completed := domain.CommandExecutionState{CompletedName: command.StateChange.CompletedName, ResultText: command.Text}
	if change := command.StateChange.EntryContentChange; change != nil {
		clone := *change
		completed.EntryContentChange = &clone
	}
	if terminal.CommandStates == nil {
		terminal.CommandStates = make(map[string]domain.CommandExecutionState, 1)
	}
	terminal.CommandStates[request.CommandID] = completed
	candidate.Facility.Revision = previousRevision + 1

	state.session = candidate
	state.sessionRevision++
	state.appliedRequests[request.CorrelationID] = struct{}{}
	state.durableWrites++
	state.successfulActions++
	result := fixtureFacilityResult{
		OK: true, Changed: true, CorrelationID: request.CorrelationID,
		PreviousFacilityRevision: previousRevision, ResultingFacilityRevision: candidate.Facility.Revision,
		AffectedDeviceIDs: deviceIDs, AffectedConditionIDs: conditionIDs,
	}
	state.lastResult = new(result)
	return fixtureFacilityOperationResult(result, state.sessionRevision, new(domain.CloneSession(candidate)))
}

// applyFixtureTransitions moves each requested device along its authored
// transition and applies the transitions' fault effects. It reports the
// moved devices in request order and the affected faults sorted.
func applyFixtureTransitions(
	facility *domain.Facility,
	requests []domain.FacilityTransitionRequest,
) (deviceIDs, conditionIDs []string, failure domain.FacilityFailureCode) {
	if facility == nil {
		return nil, nil, domain.FacilityFailureMissingReference
	}
	effects := make(map[string]bool)
	for _, request := range requests {
		device := fixtureFacilityDeviceByID(facility, request.DeviceID)
		if device == nil {
			return nil, nil, domain.FacilityFailureMissingReference
		}
		index := slices.IndexFunc(device.Transitions, func(transition domain.FacilityDeviceTransition) bool {
			return transition.ID == request.TransitionID
		})
		if index < 0 || device.Transitions[index].SourceStateID != device.CurrentStateID {
			return nil, nil, domain.FacilityFailureInvalidTransition
		}
		transition := device.Transitions[index]
		device.CurrentStateID = transition.DestinationStateID
		deviceIDs = append(deviceIDs, device.ID)
		for _, effect := range transition.ConditionEffects {
			effects[effect.ConditionID] = effect.Active
		}
	}
	for _, conditionID := range slices.Sorted(maps.Keys(effects)) {
		condition := fixtureFacilityConditionByID(facility, conditionID)
		if condition == nil {
			return nil, nil, domain.FacilityFailureMissingReference
		}
		condition.CurrentActive = effects[conditionID]
		conditionIDs = append(conditionIDs, conditionID)
	}
	return deviceIDs, conditionIDs, domain.FacilityFailureUnspecified
}

// SaveAuthoring implements control.AuthoringStore over the canonical session.
func (state *fixtureFacilityPlayerState) SaveAuthoring(
	_ context.Context,
	request control.AuthoringSaveRequest,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	result := state.saveAuthoringLocked(request.Candidate, request.ExpectedAuthoringRevision, request.CorrelationID)
	if result.Changed {
		state.authoringSaves++
	}
	return result
}

// ResetScene implements control.SceneResetStore over the canonical session.
// The force-failure scenario fails the durable write and rolls it back, so a
// journey can confirm that a failed scene reset changes nothing.
func (state *fixtureFacilityPlayerState) ResetScene(
	_ context.Context,
	request control.SceneResetRequest,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	before := state.fixtureCanonicalSession
	result := state.resetSceneLocked(request)
	if !result.Changed {
		return result
	}
	if state.scenario == "force-failure" {
		state.fixtureCanonicalSession = before
		return state.rejectLocked(
			request.CorrelationID, domain.FacilityFailurePersistenceFailed,
			[]domain.FacilityIssue{{Code: domain.FacilityFailurePersistenceFailed, EntityKind: "persistence"}},
		)
	}
	state.sceneResets++
	return result
}

// ApplyFacilityDeviceTransition implements control.FacilityPlayStore over
// the canonical session, with a player command's rules and no command state.
func (state *fixtureFacilityPlayerState) ApplyFacilityDeviceTransition(
	_ context.Context,
	request control.FacilityDeviceTransitionRequest,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.playLocked(
		request.CorrelationID, request.ExpectedFacilityRevision,
		fixtureTransitionEdit(request.DeviceID, request.TransitionID),
	)
}

// ForceFacilityDeviceState implements control.FacilityPlayStore over the
// canonical session.
func (state *fixtureFacilityPlayerState) ForceFacilityDeviceState(
	_ context.Context,
	request control.FacilityDeviceForceRequest,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.playLocked(
		request.CorrelationID, request.ExpectedFacilityRevision, fixtureForceEdit(request.DeviceID, request.StateID),
	)
}

// SetFacilityConditionActive implements control.FacilityPlayStore over the
// canonical session.
func (state *fixtureFacilityPlayerState) SetFacilityConditionActive(
	_ context.Context,
	request control.FacilityConditionActiveRequest,
) domain.FacilityOperationResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.playLocked(
		request.CorrelationID, request.ExpectedFacilityRevision,
		fixtureConditionActiveEdit(request.ConditionID, request.Active),
	)
}

func fixtureFacilityOperationResult(
	result fixtureFacilityResult,
	sessionRevision uint64,
	session *domain.Session,
) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{
		OK: result.OK, Changed: result.Changed, CorrelationID: result.CorrelationID,
		Failure: result.Failure, SessionRevision: sessionRevision,
		PreviousFacilityRevision: result.PreviousFacilityRevision, ResultingFacilityRevision: result.ResultingFacilityRevision,
		AffectedDeviceIDs: slices.Clone(result.AffectedDeviceIDs), AffectedConditionIDs: slices.Clone(result.AffectedConditionIDs),
		Session: session,
	}
}

func (state *fixtureFacilityPlayerState) currentRequestID() string {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.lastRequestID
}

func (state *fixtureFacilityPlayerState) recordRejected(requestID string) fixtureFacilityResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	result := state.resultLocked(requestID, domain.FacilityFailureRejected)
	state.lastResult = new(result)
	return result
}

func (state *fixtureFacilityPlayerState) recordFailure(
	requestID string,
	failure domain.FacilityFailureCode,
) fixtureFacilityResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.recordFailureLocked(requestID, failure)
}

func (state *fixtureFacilityPlayerState) recordFailureLocked(
	requestID string,
	failure domain.FacilityFailureCode,
) fixtureFacilityResult {
	result := state.resultLocked(requestID, failure)
	state.lastResult = new(result)
	return result
}

func (state *fixtureFacilityPlayerState) worldActionFailureLocked(
	requestID string,
	failure domain.FacilityFailureCode,
) domain.FacilityOperationResult {
	return fixtureFacilityOperationResult(state.recordFailureLocked(requestID, failure), state.sessionRevision, nil)
}

func (state *fixtureFacilityPlayerState) recordDuplicate(requestID string) fixtureFacilityResult {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.recordDuplicateLocked(requestID)
}

func (state *fixtureFacilityPlayerState) recordDuplicateLocked(requestID string) fixtureFacilityResult {
	state.duplicateResults++
	result := state.resultLocked(requestID, domain.FacilityFailureDuplicate)
	state.lastResult = new(result)
	return result
}

func (state *fixtureFacilityPlayerState) resultLocked(
	requestID string,
	failure domain.FacilityFailureCode,
) fixtureFacilityResult {
	return fixtureFacilityResult{
		CorrelationID:             requestID,
		Failure:                   failure,
		PreviousFacilityRevision:  fixtureSessionFacilityRevision(state.session),
		ResultingFacilityRevision: fixtureSessionFacilityRevision(state.session),
		AffectedDeviceIDs:         []string{fixtureFacilityDoorID, fixtureFacilityAlarmID},
		AffectedConditionIDs:      []string{fixtureFacilityCondition},
	}
}

func (state *fixtureFacilityPlayerState) snapshot() fixtureFacilityStateResponse {
	state.mu.Lock()
	defer state.mu.Unlock()
	var lastResult *fixtureFacilityResult
	if state.lastResult != nil {
		result := *state.lastResult
		result.AffectedDeviceIDs = append([]string(nil), state.lastResult.AffectedDeviceIDs...)
		result.AffectedConditionIDs = append([]string(nil), state.lastResult.AffectedConditionIDs...)
		lastResult = &result
	}
	return fixtureFacilityStateResponse{
		Facility:           projectionFacilitySnapshot(state.session),
		LastFacilityResult: lastResult,
		Audit: fixtureFacilityAudit{
			ResolutionAttempts:     state.resolutionAttempts,
			DurableWrites:          state.durableWrites,
			SuccessfulWorldActions: state.successfulActions,
			DuplicateResults:       state.duplicateResults,
			AuthoringSaves:         state.authoringSaves,
			SceneResets:            state.sceneResets,
		},
	}
}

// fixtureFacilityLifecycle keeps the browser fixture's canonical session as
// the only facility authority while exercising the production projector.
type fixtureFacilityLifecycle struct {
	base        *live.Service
	state       *fixtureFacilityPlayerState
	diagnostics *fixtureFacilityDiagnosticState

	mu sync.Mutex
	// pinned holds, by terminal ID, the presentation effects the latest
	// target carried, as the CRT journeys set them. ProjectFacility adds them
	// to the effects the facility projects, which it recomputes every time.
	pinned map[string][]domain.TerminalPresentationEffect
}

type fixtureFacilityLifecycleState struct {
	mu sync.Mutex

	session                   domain.Session
	hydratedBeforePublication bool
	staleResolutions          int
	restoreSequence           []fixtureFacilityRestore
}

type fixtureFacilityRestore struct {
	Action               string `json:"action"`
	FacilityBeforePublic bool   `json:"facilityBeforePublic"`
}

type fixtureFacilityLifecycleSnapshot struct {
	Facility                  *fixtureFacilitySnapshot `json:"facility"`
	PersistedFacility         *fixtureFacilitySnapshot `json:"persistedFacility"`
	HydratedBeforePublication bool                     `json:"hydratedBeforePublication"`
	PendingRequests           int                      `json:"pendingRequests"`
	StaleResolutions          int                      `json:"staleResolutions"`
	RestoreSequence           []fixtureFacilityRestore `json:"restoreSequence"`
}

func (state *fixtureFacilityLifecycleState) reset(scenario string) error {
	scenario = strings.TrimSpace(scenario)
	if scenario == "" {
		scenario = "persisted"
	}
	var session domain.Session
	switch scenario {
	case "persisted", "pending":
		session = facilityLifecycleSession()
	case "legacy-v1":
		session = facilityLifecycleLegacySession()
	default:
		return fmt.Errorf("unknown facility lifecycle scenario %q", scenario)
	}

	state.mu.Lock()
	state.session = domain.CloneSession(session)
	state.hydratedBeforePublication = false
	state.staleResolutions = 0
	state.restoreSequence = nil
	state.mu.Unlock()
	return nil
}

func (state *fixtureFacilityLifecycleState) loadedSession() domain.Session {
	state.mu.Lock()
	defer state.mu.Unlock()
	return domain.CloneSession(state.session)
}

func (state *fixtureFacilityLifecycleState) recordHydration(action string, pendingInvalidated bool) {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.hydratedBeforePublication = true
	if pendingInvalidated {
		state.staleResolutions++
	}
	if action != "" {
		state.restoreSequence = append(state.restoreSequence, fixtureFacilityRestore{
			Action: action, FacilityBeforePublic: true,
		})
	}
}

func (state *fixtureFacilityLifecycleState) snapshot(service *control.Service) fixtureFacilityLifecycleSnapshot {
	state.mu.Lock()
	session := domain.CloneSession(state.session)
	hydrated := state.hydratedBeforePublication
	staleResolutions := state.staleResolutions
	restoreSequence := slices.Clone(state.restoreSequence)
	state.mu.Unlock()

	var facility *fixtureFacilitySnapshot
	if session.Facility != nil {
		snapshot := projectionFacilitySnapshot(session)
		facility = &snapshot
	}
	persisted := facility
	if facility != nil {
		clone := *facility
		clone.DeviceStates = maps.Clone(facility.DeviceStates)
		clone.ConditionStates = maps.Clone(facility.ConditionStates)
		clone.DeviceIDs = slices.Clone(facility.DeviceIDs)
		persisted = &clone
	}
	pendingRequests := 0
	if service != nil && service.Snapshot().PendingCommandExecution != nil {
		pendingRequests = 1
	}
	return fixtureFacilityLifecycleSnapshot{
		Facility:                  facility,
		PersistedFacility:         persisted,
		HydratedBeforePublication: hydrated,
		PendingRequests:           pendingRequests,
		StaleResolutions:          staleResolutions,
		RestoreSequence:           restoreSequence,
	}
}

func (lifecycle *fixtureFacilityLifecycle) CreateRuntime(target domain.TerminalTarget) (*domain.TerminalRuntime, *domain.PublicLiveState) {
	lifecycle.state.takeNavigationReset(target.TerminalID)
	runtime, projection := lifecycle.base.CreateRuntime(target)
	lifecycle.pin(target, runtime, projection)
	return runtime, projection
}

func (lifecycle *fixtureFacilityLifecycle) UpdateRuntime(runtime *domain.TerminalRuntime, target domain.TerminalTarget) *domain.PublicLiveState {
	if lifecycle.state.takeNavigationReset(target.TerminalID) {
		runtime.Nav = nav.Default()
	}
	projection := lifecycle.base.UpdateRuntime(runtime, target)
	lifecycle.pin(target, runtime, projection)
	return projection
}

// pin records the effects of target, which the production projector built
// projection from, and applies them to runtime and projection. A projection
// that did not build records nothing.
func (lifecycle *fixtureFacilityLifecycle) pin(
	target domain.TerminalTarget,
	runtime *domain.TerminalRuntime,
	projection *domain.PublicLiveState,
) {
	if runtime == nil || projection == nil {
		return
	}
	lifecycle.mu.Lock()
	if len(target.Effects) == 0 {
		delete(lifecycle.pinned, target.TerminalID)
	} else {
		if lifecycle.pinned == nil {
			lifecycle.pinned = make(map[string][]domain.TerminalPresentationEffect)
		}
		lifecycle.pinned[target.TerminalID] = slices.Clone(target.Effects)
	}
	lifecycle.mu.Unlock()
	applyFixturePresentationEffects(runtime, projection, target.Effects)
}

func (lifecycle *fixtureFacilityLifecycle) pinnedEffects(terminalID string) []domain.TerminalPresentationEffect {
	lifecycle.mu.Lock()
	defer lifecycle.mu.Unlock()
	return slices.Clone(lifecycle.pinned[terminalID])
}

func applyFixturePresentationEffects(
	runtime *domain.TerminalRuntime,
	projection *domain.PublicLiveState,
	effects []domain.TerminalPresentationEffect,
) {
	if runtime != nil {
		runtime.Effects = slices.Clone(effects)
	}
	if projection != nil {
		projection.Effects = slices.Clone(effects)
	}
}

func (lifecycle *fixtureFacilityLifecycle) ProjectFacility(runtime *domain.TerminalRuntime, facility *domain.Facility) *domain.PublicLiveState {
	if projected := lifecycle.diagnostics.projectionFacility(); projected != nil {
		facility = projected
	} else if projected := lifecycle.state.projectionFacility(); projected != nil {
		facility = projected
	}
	projection := lifecycle.base.ProjectFacility(runtime, facility)
	if runtime == nil {
		return projection
	}
	effects := runtime.Effects
	for _, effect := range lifecycle.pinnedEffects(runtime.TerminalID) {
		if !slices.Contains(effects, effect) {
			effects = append(effects, effect)
		}
	}
	applyFixturePresentationEffects(runtime, projection, effects)
	return projection
}

func (lifecycle *fixtureFacilityLifecycle) ProjectRuntime(runtime *domain.TerminalRuntime) *domain.PublicLiveState {
	return lifecycle.base.ProjectRuntime(runtime)
}

func (lifecycle *fixtureFacilityLifecycle) SuspendRuntime(runtime *domain.TerminalRuntime) {
	lifecycle.base.SuspendRuntime(runtime)
}

func (lifecycle *fixtureFacilityLifecycle) ReactivateRuntime(
	runtime *domain.TerminalRuntime,
	target domain.TerminalTarget,
) *domain.PublicLiveState {
	if lifecycle.state.takeNavigationReset(target.TerminalID) {
		runtime.Nav = nav.Default()
	}
	projection := lifecycle.base.ReactivateRuntime(runtime, target)
	lifecycle.pin(target, runtime, projection)
	return projection
}

func (lifecycle *fixtureFacilityLifecycle) DiscardRuntime(
	target domain.TerminalTarget,
) (*domain.TerminalRuntime, *domain.PublicLiveState) {
	lifecycle.state.takeNavigationReset(target.TerminalID)
	runtime, projection := lifecycle.base.DiscardRuntime(target)
	lifecycle.pin(target, runtime, projection)
	return runtime, projection
}

func (lifecycle *fixtureFacilityLifecycle) ResetFailedHack(
	runtime *domain.TerminalRuntime,
	target domain.TerminalTarget,
) (*domain.TerminalRuntime, *domain.PublicLiveState) {
	replacement, projection := lifecycle.base.ResetFailedHack(runtime, target)
	lifecycle.pin(target, replacement, projection)
	return replacement, projection
}

func fixtureFacilityDeviceByID(facility *domain.Facility, deviceID string) *domain.FacilityDevice {
	if facility == nil {
		return nil
	}
	for index := range facility.Devices {
		if facility.Devices[index].ID == deviceID {
			return &facility.Devices[index]
		}
	}
	return nil
}

func removeFixtureString(values []string, target string) []string {
	result := values[:0]
	for _, value := range values {
		if value != target {
			result = append(result, value)
		}
	}
	return result
}

func projectionFacilitySnapshot(session domain.Session) fixtureFacilitySnapshot {
	facility := session.Facility
	if facility == nil {
		return fixtureFacilitySnapshot{}
	}
	deviceStates := make(map[string]string, len(facility.Devices))
	deviceIDs := make([]string, 0, len(facility.Devices))
	for _, device := range facility.Devices {
		deviceIDs = append(deviceIDs, device.ID)
		deviceStates[device.ID] = device.CurrentStateID
	}
	conditionStates := make(map[string]bool, len(facility.Conditions))
	for _, condition := range facility.Conditions {
		conditionStates[condition.ID] = condition.CurrentActive
	}
	return fixtureFacilitySnapshot{
		Revision:        facility.Revision,
		DeviceStates:    deviceStates,
		ConditionStates: conditionStates,
		DeviceIDs:       deviceIDs,
		TerminalCount:   len(session.Terminals),
		GroupCount:      len(session.TerminalGroups),
	}
}

// fixtureAuthoringOperationsScript gives a fixture page whose server stores
// the canonical session its SaveAuthoring, ResetScene, and
// DescribePresentation bindings. Calls join the shared fixture call log and
// in-flight count, and a changed result publishes the canonical session as
// the app's session-state event does.
const fixtureAuthoringOperationsScript = `export function authoringOperations(base) {
  async function post(path, payload) {
    const response = await fetch(base + "/" + path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload ?? {}),
    });
    if (!response.ok) throw new Error(base + " " + path + " failed");
    return response.json();
  }

  function operation(method, path) {
    return payload => {
      const run = async ([request]) => {
        const result = await post(path, request);
        if (result?.ok && result.changed && result.session) {
          globalThis.__desktopFixture?.emit("session-state", {
            revision: result.sessionRevision,
            session: structuredClone(result.session),
          });
        }
        return result;
      };
      const fixture = globalThis.__desktopFixture;
      return fixture?.track
        ? fixture.track(method, [payload ?? {}], run)
        : run([structuredClone(payload ?? {})]);
    };
  }

  return {
    SaveAuthoring: operation("SaveAuthoring", "save-authoring"),
    ResetScene: operation("ResetScene", "reset-scene"),
    DescribePresentation: operation("DescribePresentation", "describe"),
  };
}
`

var fixtureCommandResult = "Доступ в сектор разрешён.\n" +
	"ПРОТОКОЛ ДОСТУПА:\n" +
	strings.Repeat("Состояние гермозатвора подтверждено. Контрольные цепи переведены в штатный режим. "+
		"Маршрут эвакуации свободен. Аварийные блокировки сняты. Диагностический журнал сохранён.\n", 80) +
	"Конец отчёта."

type fixtureAuthoringStore struct {
	mu       sync.Mutex
	session  domain.Session
	revision uint64
}

type fixtureTerminalGroupingStore struct {
	mu                   sync.Mutex
	scenario             string
	persisted            domain.Session
	active               domain.Session
	revision             uint64
	authoringRevision    uint64
	coordinationRevision uint64
	activationHistory    []string
	lastActiveTerminalID string
}

type fixturePlayerManagementStore struct {
	mu        sync.Mutex
	revision  uint64
	nextID    uint64
	roster    []fixturePlayerProfile
	broadcast bool
	failNext  string
}

type fixturePlayerProfile struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Intelligence        int    `json:"intelligence"`
	HackerPerkAvailable bool   `json:"hackerPerkAvailable"`
}

type fixtureAddPlayerRequest struct {
	Name                string `json:"name"`
	Intelligence        int    `json:"intelligence"`
	HackerPerkAvailable *bool  `json:"hackerPerkAvailable"`
	ExpectedRevision    uint64 `json:"expectedRevision"`
}

type fixtureUpdatePlayerRequest struct {
	CharacterID         string `json:"characterId"`
	Name                string `json:"name"`
	Intelligence        int    `json:"intelligence"`
	HackerPerkAvailable *bool  `json:"hackerPerkAvailable"`
	ExpectedRevision    uint64 `json:"expectedRevision"`
}

type fixtureDeletePlayerRequest struct {
	CharacterID      string `json:"characterId"`
	ExpectedRevision uint64 `json:"expectedRevision"`
}

type fixturePlayerManagementState struct {
	Revision     uint64                 `json:"revision"`
	PlayerConfig map[string]any         `json:"playerConfig"`
	Roster       []fixturePlayerProfile `json:"roster"`
	Sessions     []map[string]any       `json:"sessions"`
	Broadcast    map[string]any         `json:"broadcast"`
}

type fixturePlayerManagementResult struct {
	OK    bool                         `json:"ok"`
	Error string                       `json:"error,omitempty"`
	State fixturePlayerManagementState `json:"state"`
}

func (store *fixturePlayerManagementStore) reset() {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.revision = fixturePlayerRevision
	store.nextID = 1
	store.roster = nil
	store.broadcast = false
	store.failNext = ""
}

func (store *fixturePlayerManagementStore) snapshot() fixturePlayerManagementState {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.snapshotLocked()
}

func (store *fixturePlayerManagementStore) failNextSave(message string) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.failNext = strings.TrimSpace(message)
	if store.failNext == "" {
		store.failNext = "fixture player configuration save failed"
	}
}

func (store *fixturePlayerManagementStore) advanceRevision() fixturePlayerManagementState {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.revision++
	return store.snapshotLocked()
}

func (store *fixturePlayerManagementStore) setBroadcast(active bool) fixturePlayerManagementState {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.broadcast != active {
		store.broadcast = active
		store.revision++
	}
	return store.snapshotLocked()
}

func validateFixturePlayerProfile(name string, intelligence int, hackerPerkAvailable *bool) (string, string) {
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		return "", "character name must not be blank"
	}
	if len([]rune(trimmedName)) > 80 {
		return "", "character name must be at most 80 characters"
	}
	if intelligence < 1 || intelligence > 10 {
		return "", "Intelligence must be an integer from 1 to 10"
	}
	if hackerPerkAvailable == nil {
		return "", "Hacker perk availability must be selected"
	}
	return trimmedName, ""
}

func (store *fixturePlayerManagementStore) add(request fixtureAddPlayerRequest) fixturePlayerManagementResult {
	store.mu.Lock()
	defer store.mu.Unlock()

	failure := func(message string) fixturePlayerManagementResult {
		return fixturePlayerManagementResult{Error: message, State: store.snapshotLocked()}
	}
	if store.broadcast {
		return failure("player profiles cannot be changed while a broadcast is active")
	}
	name, validationError := validateFixturePlayerProfile(request.Name, request.Intelligence, request.HackerPerkAvailable)
	if validationError != "" {
		return failure(validationError)
	}
	if request.ExpectedRevision != store.revision {
		return failure("coordination state changed; review the latest player list")
	}
	if store.failNext != "" {
		message := store.failNext
		store.failNext = ""
		return failure(message)
	}

	profile := fixturePlayerProfile{
		ID:                  fmt.Sprintf("fixture-player-%d", store.nextID),
		Name:                name,
		Intelligence:        request.Intelligence,
		HackerPerkAvailable: *request.HackerPerkAvailable,
	}
	store.nextID++
	store.roster = append(store.roster, profile)
	store.revision++
	return fixturePlayerManagementResult{OK: true, State: store.snapshotLocked()}
}

func (store *fixturePlayerManagementStore) update(request fixtureUpdatePlayerRequest) fixturePlayerManagementResult {
	store.mu.Lock()
	defer store.mu.Unlock()

	failure := func(message string) fixturePlayerManagementResult {
		return fixturePlayerManagementResult{Error: message, State: store.snapshotLocked()}
	}
	if store.broadcast {
		return failure("player profiles cannot be changed while a broadcast is active")
	}
	name, validationError := validateFixturePlayerProfile(request.Name, request.Intelligence, request.HackerPerkAvailable)
	if validationError != "" {
		return failure(validationError)
	}
	if request.ExpectedRevision != store.revision {
		return failure("coordination state changed; review the latest player list")
	}
	characterID := strings.TrimSpace(request.CharacterID)
	if characterID == "" {
		return failure("character ID must not be blank")
	}
	index := -1
	for candidateIndex := range store.roster {
		if store.roster[candidateIndex].ID == characterID {
			index = candidateIndex
			break
		}
	}
	if index < 0 {
		return failure("character does not exist")
	}
	current := store.roster[index]
	if current.Name == name && current.Intelligence == request.Intelligence && current.HackerPerkAvailable == *request.HackerPerkAvailable {
		return fixturePlayerManagementResult{OK: true, State: store.snapshotLocked()}
	}
	if store.failNext != "" {
		message := store.failNext
		store.failNext = ""
		return failure(message)
	}
	store.roster[index] = fixturePlayerProfile{
		ID:                  current.ID,
		Name:                name,
		Intelligence:        request.Intelligence,
		HackerPerkAvailable: *request.HackerPerkAvailable,
	}
	store.revision++
	return fixturePlayerManagementResult{OK: true, State: store.snapshotLocked()}
}

func (store *fixturePlayerManagementStore) delete(request fixtureDeletePlayerRequest) fixturePlayerManagementResult {
	store.mu.Lock()
	defer store.mu.Unlock()

	failure := func(message string) fixturePlayerManagementResult {
		return fixturePlayerManagementResult{Error: message, State: store.snapshotLocked()}
	}
	if store.broadcast {
		return failure("player profiles cannot be changed while a broadcast is active")
	}
	if request.ExpectedRevision != store.revision {
		return failure("coordination state changed; review the latest player list")
	}
	characterID := strings.TrimSpace(request.CharacterID)
	if characterID == "" {
		return failure("character ID must not be blank")
	}
	index := -1
	for candidateIndex := range store.roster {
		if store.roster[candidateIndex].ID == characterID {
			index = candidateIndex
			break
		}
	}
	if index < 0 {
		return failure("character does not exist")
	}
	if store.failNext != "" {
		message := store.failNext
		store.failNext = ""
		return failure(message)
	}
	store.roster = append(store.roster[:index:index], store.roster[index+1:]...)
	store.revision++
	return fixturePlayerManagementResult{OK: true, State: store.snapshotLocked()}
}

func (store *fixturePlayerManagementStore) snapshotLocked() fixturePlayerManagementState {
	roster := append([]fixturePlayerProfile(nil), store.roster...)
	if roster == nil {
		roster = []fixturePlayerProfile{}
	}
	var broadcast map[string]any
	if store.broadcast {
		broadcast = map[string]any{"id": "fixture-player-management-broadcast"}
	}
	return fixturePlayerManagementState{
		Revision: store.revision,
		PlayerConfig: map[string]any{
			"status": "loaded", "name": "Player management fixture",
			"filePath": "/private/tmp/fallout-player-management.json", "version": 1,
		},
		Roster: roster, Sessions: []map[string]any{}, Broadcast: broadcast,
	}
}

type fixtureTerminalCatalog struct {
	mu      sync.Mutex
	session domain.Session
}

func (catalog *fixtureTerminalCatalog) replace(session domain.Session) {
	catalog.mu.Lock()
	catalog.session = domain.NormalizeTerminalGroups(domain.CloneSession(session))
	catalog.mu.Unlock()
}

func (catalog *fixtureTerminalCatalog) snapshot() domain.Session {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	return domain.CloneSession(catalog.session)
}

func (catalog *fixtureTerminalCatalog) LookupTerminal(id string) (domain.TerminalTarget, bool) {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	terminal := fixtureTerminalByID(&catalog.session, id)
	if terminal == nil {
		return domain.TerminalTarget{}, false
	}
	return fixtureTarget(*terminal), true
}

func (catalog *fixtureTerminalCatalog) LookupTerminalGroup(id string) (domain.TerminalGroupSnapshot, bool) {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	return domain.TerminalGroupFor(catalog.session, id)
}

func (catalog *fixtureTerminalCatalog) LookupTerminalTransition(sourceID, commandID string) (domain.TerminalTransitionTarget, bool) {
	catalog.mu.Lock()
	defer catalog.mu.Unlock()
	source := fixtureTerminalByID(&catalog.session, sourceID)
	if source == nil {
		return domain.TerminalTransitionTarget{}, false
	}
	command := fixtureNodeByID(&source.Root, commandID)
	if command == nil || command.TerminalTransition == nil {
		return domain.TerminalTransitionTarget{}, false
	}
	target := fixtureTerminalByID(&catalog.session, command.TerminalTransition.TargetTerminalID)
	if target == nil || target.ID == source.ID {
		return domain.TerminalTransitionTarget{}, false
	}
	sourceGroup, sourceGrouped := domain.TerminalGroupFor(catalog.session, source.ID)
	targetGroup, targetGrouped := domain.TerminalGroupFor(catalog.session, target.ID)
	if !sourceGrouped || !targetGrouped || sourceGroup.ID == "" || sourceGroup.ID != targetGroup.ID {
		return domain.TerminalTransitionTarget{}, false
	}
	return domain.TerminalTransitionTarget{
		SourceTerminalID: source.ID, SourceTerminalName: source.Name,
		CommandID: command.ID, CommandName: command.Name, Target: fixtureTarget(*target),
	}, true
}

func fixtureTarget(terminal domain.Terminal) domain.TerminalTarget {
	clone := domain.CloneSession(domain.Session{Version: 1, Name: "fixture", Terminals: []domain.Terminal{terminal}}).Terminals[0]
	return domain.TerminalTarget{TerminalID: clone.ID, TerminalName: clone.Name, Tree: clone.Root, CommandStates: clone.CommandStates, HackLevel: clone.HackLevel, IntroText: clone.IntroText}
}

func fixtureNodeByID(node *domain.ContentNode, id string) *domain.ContentNode {
	if node == nil {
		return nil
	}
	if node.ID == id {
		return node
	}
	for index := range node.Children {
		if found := fixtureNodeByID(&node.Children[index], id); found != nil {
			return found
		}
	}
	return nil
}

func (store *fixtureTerminalGroupingStore) orderedNavigation() bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.scenario == "ordered-navigation"
}

type fixtureSessionStateResult struct {
	OK                bool            `json:"ok"`
	Error             string          `json:"error,omitempty"`
	Revision          uint64          `json:"revision"`
	Session           *domain.Session `json:"session,omitempty"`
	AuthoringRevision uint64          `json:"authoringRevision,omitempty"`
}

type fixtureResetCommandRequest struct {
	TerminalID string `json:"terminalId"`
	CommandID  string `json:"commandId"`
}

func (store *fixtureAuthoringStore) reset() {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.session = stateChangingAuthoringSession()
	store.revision = 1
}

func (store *fixtureAuthoringStore) snapshot() fixtureSessionStateResult {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.resultLocked()
}

func (store *fixtureAuthoringStore) save(session domain.Session) fixtureSessionStateResult {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.session = cloneFixtureSession(session)
	store.revision++
	return store.resultLocked()
}

func (store *fixtureAuthoringStore) resetCommand(request fixtureResetCommandRequest) fixtureSessionStateResult {
	store.mu.Lock()
	defer store.mu.Unlock()
	terminal := fixtureTerminalByID(&store.session, strings.TrimSpace(request.TerminalID))
	if terminal == nil {
		return fixtureSessionStateResult{Error: "terminal does not exist", Revision: store.revision}
	}
	commandID := strings.TrimSpace(request.CommandID)
	if _, exists := terminal.CommandStates[commandID]; exists {
		delete(terminal.CommandStates, commandID)
		if len(terminal.CommandStates) == 0 {
			terminal.CommandStates = nil
		}
		store.revision++
	}
	return store.resultLocked()
}

func (store *fixtureAuthoringStore) resultLocked() fixtureSessionStateResult {
	session := cloneFixtureSession(store.session)
	return fixtureSessionStateResult{OK: true, Revision: store.revision, Session: &session}
}

func (store *fixtureTerminalGroupingStore) reset(scenario string) error {
	session, err := terminalGroupingSession(scenario)
	if err != nil {
		return err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	store.scenario = strings.TrimSpace(scenario)
	if store.scenario == "" {
		store.scenario = "canonical"
	}
	store.persisted = domain.CloneSession(session)
	store.active = normalizeFixtureTerminalGroups(session)
	store.revision = 1
	store.authoringRevision = 1
	store.coordinationRevision = 1
	store.activationHistory = nil
	store.lastActiveTerminalID = ""
	return nil
}

func (store *fixtureTerminalGroupingStore) persistedSnapshot() domain.Session {
	store.mu.Lock()
	defer store.mu.Unlock()
	return domain.CloneSession(store.persisted)
}

func (store *fixtureTerminalGroupingStore) activeSnapshot() fixtureSessionStateResult {
	store.mu.Lock()
	defer store.mu.Unlock()
	session := domain.CloneSession(store.active)
	return fixtureSessionStateResult{
		OK: true, Revision: store.revision, Session: &session, AuthoringRevision: store.authoringRevision,
	}
}

type fixtureTerminalGroupReplacementRequest struct {
	TerminalGroups               []domain.TerminalGroup `json:"terminalGroups"`
	ExpectedSessionRevision      uint64                 `json:"expectedSessionRevision"`
	ExpectedCoordinationRevision uint64                 `json:"expectedCoordinationRevision"`
}

type fixtureTerminalGroupReplacementResult struct {
	OK                bool                            `json:"ok"`
	Error             string                          `json:"error,omitempty"`
	SessionRevision   uint64                          `json:"sessionRevision"`
	Session           *domain.Session                 `json:"session,omitempty"`
	CoordinationState *domain.MasterCoordinationState `json:"coordinationState"`
	AuthoringRevision uint64                          `json:"authoringRevision,omitempty"`
}

func (store *fixtureTerminalGroupingStore) replaceGroups(request fixtureTerminalGroupReplacementRequest) fixtureTerminalGroupReplacementResult {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.replaceGroupsLocked(request)
}

// fixtureAgentGroupReplacementRequest is Claude's replace_terminal_groups:
// the complete group set, the session revision it was decided on, and the
// step label.
type fixtureAgentGroupReplacementRequest struct {
	TerminalGroups          []domain.TerminalGroup `json:"terminalGroups"`
	ExpectedSessionRevision uint64                 `json:"expectedSessionRevision"`
	Label                   string                 `json:"label"`
}

// fixtureAgentGroupReplacement is the replacement result and, for an
// accepted replacement, the attributed session-state event the App
// publishes before the result's coordination state.
type fixtureAgentGroupReplacement struct {
	Result fixtureTerminalGroupReplacementResult `json:"result"`
	Event  *fixtureAgentSessionEvent             `json:"event,omitempty"`
}

// agentReplaceGroups replaces the groups as the agent port's
// ReplaceTerminalGroups does: against the current coordination revision,
// which the port takes at apply time, with Claude as the event's actor.
func (store *fixtureTerminalGroupingStore) agentReplaceGroups(
	request fixtureAgentGroupReplacementRequest,
) fixtureAgentGroupReplacement {
	store.mu.Lock()
	defer store.mu.Unlock()
	previousAuthoringRevision := store.authoringRevision
	result := store.replaceGroupsLocked(fixtureTerminalGroupReplacementRequest{
		TerminalGroups:               request.TerminalGroups,
		ExpectedSessionRevision:      request.ExpectedSessionRevision,
		ExpectedCoordinationRevision: store.coordinationRevision,
	})
	if !result.OK {
		return fixtureAgentGroupReplacement{Result: result}
	}
	session := domain.CloneSession(*result.Session)
	return fixtureAgentGroupReplacement{Result: result, Event: &fixtureAgentSessionEvent{
		Revision: result.SessionRevision, Session: &session,
		AuthoringChange: fixtureAuthoringChange{
			Actor: "agent", Label: request.Label,
			PreviousAuthoringRevision: previousAuthoringRevision, AuthoringRevision: result.AuthoringRevision,
		},
	}}
}

func (store *fixtureTerminalGroupingStore) replaceGroupsLocked(
	request fixtureTerminalGroupReplacementRequest,
) fixtureTerminalGroupReplacementResult {
	canonical := domain.CloneSession(store.active)
	result := fixtureTerminalGroupReplacementResult{
		SessionRevision: store.revision,
		Session:         &canonical,
		CoordinationState: &domain.MasterCoordinationState{
			Revision: store.coordinationRevision,
		},
		AuthoringRevision: store.authoringRevision,
	}
	if request.ExpectedSessionRevision != store.revision || request.ExpectedCoordinationRevision != store.coordinationRevision {
		result.Error = "СОСТОЯНИЕ ИЗМЕНИЛОСЬ; ПРЕДЛОЖЕНИЕ УСТАРЕЛО, ПРОВЕРЬТЕ ГРУППЫ ЕЩЁ РАЗ"
		return result
	}
	if _, err := domain.ValidateTerminalGroupReplacement(store.active, request.TerminalGroups); err != nil {
		result.Error = err.Error()
		return result
	}
	store.active.TerminalGroups = cloneFixtureGroups(request.TerminalGroups)
	store.persisted = domain.CloneSession(store.active)
	store.revision++
	store.authoringRevision++
	store.coordinationRevision++
	canonical = domain.CloneSession(store.active)
	result.OK = true
	result.SessionRevision = store.revision
	result.AuthoringRevision = store.authoringRevision
	result.Session = &canonical
	result.CoordinationState = &domain.MasterCoordinationState{Revision: store.coordinationRevision}
	return result
}

func (store *fixtureTerminalGroupingStore) advanceRevisions(session, coordination bool) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if session {
		store.revision++
	}
	if coordination {
		store.coordinationRevision++
	}
}

func (store *fixtureTerminalGroupingStore) setCoordinationRevision(revision uint64) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.coordinationRevision = revision
}

func (store *fixtureTerminalGroupingStore) runtimeStatus(coordination *domain.MasterCoordinationState) map[string]any {
	store.mu.Lock()
	defer store.mu.Unlock()
	if coordination == nil {
		coordination = &domain.MasterCoordinationState{Revision: store.coordinationRevision}
	}
	return map[string]any{
		"requestedRevision": store.revision,
		"savedRevision":     store.revision,
		"coordinationState": coordination,
	}
}

func (store *fixtureTerminalGroupingStore) navigationState(coordination *domain.MasterCoordinationState) map[string]any {
	store.mu.Lock()
	defer store.mu.Unlock()
	activeTerminalID := ""
	if coordination != nil && coordination.Broadcast != nil && coordination.Broadcast.ActiveTerminalID != nil {
		activeTerminalID = *coordination.Broadcast.ActiveTerminalID
	}
	if activeTerminalID != "" && activeTerminalID != store.lastActiveTerminalID {
		store.activationHistory = append(store.activationHistory, activeTerminalID)
		store.lastActiveTerminalID = activeTerminalID
	}
	var pending *domain.MasterPendingTerminalNavigation
	var pendingCommand *domain.MasterPendingCommandExecution
	if coordination != nil {
		pending = coordination.PendingTerminalNavigation
		pendingCommand = coordination.PendingCommandExecution
	}
	return map[string]any{
		"activeTerminalId":          activeTerminalID,
		"pendingCommandExecution":   pendingCommand,
		"pendingTerminalNavigation": pending,
		"activationHistory":         append([]string(nil), store.activationHistory...),
	}
}

func cloneFixtureGroups(groups []domain.TerminalGroup) []domain.TerminalGroup {
	clone := make([]domain.TerminalGroup, len(groups))
	for index, group := range groups {
		clone[index] = group
		clone[index].TerminalIDs = append([]string(nil), group.TerminalIDs...)
	}
	return clone
}

// saveAuthoring mirrors SaveAuthoring for the terminal-grouping page: it is
// checked against the authoring revision, and the canonical groups keep their
// members while a new terminal gets a singleton group.
func (store *fixtureTerminalGroupingStore) saveAuthoring(
	request fixtureAuthoringSaveRequest,
) domain.FacilityOperationResult {
	store.mu.Lock()
	defer store.mu.Unlock()

	facilityRevision := fixtureSessionFacilityRevision(store.active)
	result := domain.FacilityOperationResult{
		CorrelationID: request.CorrelationID, SessionRevision: store.revision,
		PreviousFacilityRevision: facilityRevision, ResultingFacilityRevision: facilityRevision,
		AuthoringRevision: store.authoringRevision, Session: new(domain.CloneSession(store.active)),
	}
	switch {
	case request.Session == nil:
		result.Failure = domain.FacilityFailureInvalidConfiguration
		result.Issues = []domain.FacilityIssue{fixtureAuthoringIssue("session", "")}
		return result
	case request.ExpectedAuthoringRevision != store.authoringRevision:
		result.Failure = domain.FacilityFailureStaleRevision
		return result
	case strings.TrimSpace(request.CorrelationID) == "":
		result.Failure = domain.FacilityFailureInvalidConfiguration
		result.Issues = []domain.FacilityIssue{fixtureAuthoringIssue("request", "")}
		return result
	}

	candidate := domain.CloneSession(*request.Session)
	candidate.TerminalGroups = store.mergedGroupsLocked(candidate)
	result.OK = true
	if fixtureJSONEqual(store.active, candidate) {
		return result
	}
	store.active = domain.CloneSession(candidate)
	store.persisted = domain.CloneSession(candidate)
	store.revision++
	store.authoringRevision++
	result.Changed = true
	result.SessionRevision = store.revision
	result.AuthoringRevision = store.authoringRevision
	result.ResultingFacilityRevision = fixtureSessionFacilityRevision(store.active)
	result.Session = new(domain.CloneSession(store.active))
	return result
}

// agentSave saves a Claude step as the agent port does: the same save as
// the Overseer's, attributed in the session-state event it returns for the
// journey to emit.
func (store *fixtureTerminalGroupingStore) agentSave(request fixtureAgentSaveRequest) fixtureAgentSaveResult {
	result := store.saveAuthoring(fixtureAuthoringSaveRequest{
		Session: request.Session, ExpectedAuthoringRevision: request.ExpectedAuthoringRevision, CorrelationID: fixtureAgentSaveCorrelationID,
	})
	if !result.Changed {
		return fixtureAgentSaveResult{Result: result}
	}
	session := domain.CloneSession(*result.Session)
	return fixtureAgentSaveResult{Result: result, Event: &fixtureAgentSessionEvent{
		Revision: result.SessionRevision, Session: &session,
		AuthoringChange: fixtureAuthoringChange{
			Actor: "agent", Label: request.Label,
			PreviousAuthoringRevision: request.ExpectedAuthoringRevision, AuthoringRevision: result.AuthoringRevision,
		},
	}}
}

// mergedGroupsLocked keeps each canonical group's members that candidate
// still has and gives every other terminal of candidate a singleton group.
func (store *fixtureTerminalGroupingStore) mergedGroupsLocked(candidate domain.Session) []domain.TerminalGroup {
	terminalByID := make(map[string]domain.Terminal, len(candidate.Terminals))
	for _, terminal := range candidate.Terminals {
		terminalByID[terminal.ID] = terminal
	}
	assigned := make(map[string]struct{}, len(candidate.Terminals))
	groups := make([]domain.TerminalGroup, 0, len(store.active.TerminalGroups)+len(candidate.Terminals))
	for _, group := range store.active.TerminalGroups {
		retainedIDs := make([]string, 0, len(group.TerminalIDs))
		for _, terminalID := range group.TerminalIDs {
			if _, exists := terminalByID[terminalID]; !exists {
				continue
			}
			retainedIDs = append(retainedIDs, terminalID)
			assigned[terminalID] = struct{}{}
		}
		if len(retainedIDs) == 0 {
			continue
		}
		group.TerminalIDs = retainedIDs
		groups = append(groups, group)
	}

	usedGroupIDs := make(map[string]struct{}, len(groups))
	usedGroupNames := make(map[string]struct{}, len(groups))
	for _, group := range groups {
		usedGroupIDs[strings.ToLower(strings.TrimSpace(group.ID))] = struct{}{}
		usedGroupNames[strings.ToLower(strings.TrimSpace(group.Name))] = struct{}{}
	}
	for _, terminal := range candidate.Terminals {
		if _, exists := assigned[terminal.ID]; exists {
			continue
		}
		groupID := uniqueFixtureGroupValue("singleton-"+terminal.ID, usedGroupIDs)
		groupName := uniqueFixtureGroupValue(terminal.Name, usedGroupNames)
		groups = append(groups, domain.TerminalGroup{
			ID: groupID, Name: groupName, TerminalIDs: []string{terminal.ID},
		})
	}
	return groups
}

func (store *fixtureTerminalGroupingStore) describe(request fixturePresentationRequest) fixturePresentationResult {
	store.mu.Lock()
	defer store.mu.Unlock()
	canonical := fixtureCanonicalSession{
		session: store.active, sessionRevision: store.revision, authoringRevision: store.authoringRevision,
	}
	return canonical.describeLocked(request)
}

func uniqueFixtureGroupValue(base string, used map[string]struct{}) string {
	base = strings.TrimSpace(base)
	if base == "" {
		base = "terminal-group"
	}
	for suffix := 1; ; suffix++ {
		candidate := base
		if suffix > 1 {
			candidate = fmt.Sprintf("%s-%d", base, suffix)
		}
		key := strings.ToLower(candidate)
		if _, exists := used[key]; exists {
			continue
		}
		used[key] = struct{}{}
		return candidate
	}
}

func normalizeFixtureTerminalGroups(session domain.Session) domain.Session {
	if len(session.Terminals) == 0 || len(session.TerminalGroups) != 0 {
		return domain.CloneSession(session)
	}
	normalized := domain.CloneSession(session)
	normalized.TerminalGroups = make([]domain.TerminalGroup, 0, len(normalized.Terminals))
	usedNames := make(map[string]struct{}, len(normalized.Terminals))
	for _, terminal := range normalized.Terminals {
		normalized.TerminalGroups = append(normalized.TerminalGroups, domain.TerminalGroup{
			ID:          "legacy-singleton-" + terminal.ID,
			Name:        uniqueFixtureGroupValue(terminal.Name, usedNames),
			TerminalIDs: []string{terminal.ID},
		})
	}
	return normalized
}

func fixtureTerminalByID(session *domain.Session, terminalID string) *domain.Terminal {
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

func cloneFixtureSession(session domain.Session) domain.Session {
	data, err := domain.EncodeSession(session)
	if err != nil {
		panic(err)
	}
	clone, err := domain.DecodeSession(data)
	if err != nil {
		panic(err)
	}
	return clone
}

func (store *fixtureCommandStateStore) reset() {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.states = nil
	store.revision = 1
	store.executeWrites = 0
	store.failNext = false
}

func (store *fixtureCommandStateStore) failNextSave() {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.failNext = true
}

func (store *fixtureCommandStateStore) ExecuteCommandState(_ context.Context, terminalID, commandID string) (control.CommandStateMutation, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.failNext {
		store.failNext = false
		return control.CommandStateMutation{}, errors.New("fixture atomic persistence failed")
	}
	if terminalID == fixtureFacilityTerminalID {
		if commandID != fixtureFacilityCommandID {
			return control.CommandStateMutation{}, errors.New("fixture facility command identity is invalid")
		}
		changed := false
		if _, completed := store.states[commandID]; !completed {
			if store.states == nil {
				store.states = make(map[string]domain.CommandExecutionState)
			}
			store.states[commandID] = domain.CommandExecutionState{
				CompletedName: "SECURITY DOOR OPEN",
				ResultText:    "Security door and alarm updated.",
			}
			store.revision++
			store.executeWrites++
			changed = true
		}
		return control.CommandStateMutation{
			Changed:  changed,
			Revision: store.revision,
			Session:  facilityPlayerSession(store.states),
		}, nil
	}
	if terminalID != "terminal-stateful" {
		return control.CommandStateMutation{}, errors.New("fixture command identity is invalid")
	}
	command := fixtureStateChangingCommand(commandID)
	if command == nil {
		return control.CommandStateMutation{}, errors.New("fixture command identity is invalid")
	}
	changed := false
	if _, completed := store.states[commandID]; !completed {
		if store.states == nil {
			store.states = make(map[string]domain.CommandExecutionState)
		}
		resultText := command.Text
		if command.ID == "doors" {
			resultText = fixtureCommandResult
		}
		state := domain.CommandExecutionState{
			CompletedName: command.StateChange.CompletedName,
			ResultText:    resultText,
		}
		if change := command.StateChange.EntryContentChange; change != nil {
			clone := *change
			state.EntryContentChange = &clone
		}
		store.states[commandID] = state
		store.revision++
		store.executeWrites++
		changed = true
	}
	return store.mutationLocked(changed), nil
}

func (store *fixtureCommandStateStore) ResetCommandState(_ context.Context, terminalID, commandID string) (control.CommandStateMutation, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if terminalID != "terminal-stateful" || commandID != "doors" {
		return control.CommandStateMutation{}, errors.New("fixture command identity is invalid")
	}
	_, changed := store.states[commandID]
	if changed {
		delete(store.states, commandID)
		store.revision++
	}
	return store.mutationLocked(changed), nil
}

func (store *fixtureCommandStateStore) mutationLocked(changed bool) control.CommandStateMutation {
	return control.CommandStateMutation{
		Changed:  changed,
		Revision: store.revision,
		Session:  stateChangingApprovalSession(store.states),
	}
}

func (store *fixtureCommandStateStore) target() domain.TerminalTarget {
	store.mu.Lock()
	defer store.mu.Unlock()
	target := stateChangingApprovalTarget()
	target.CommandStates = cloneFixtureCommandStates(store.states)
	return target
}

func (store *fixtureCommandStateStore) syncTarget() domain.TerminalTarget {
	store.mu.Lock()
	defer store.mu.Unlock()
	target := stateChangingSyncTarget()
	target.CommandStates = cloneFixtureCommandStates(store.states)
	return target
}

func (store *fixtureCommandStateStore) syncSession() domain.Session {
	store.mu.Lock()
	defer store.mu.Unlock()
	return stateChangingSyncSession(store.states)
}

func (store *fixtureCommandStateStore) session() domain.Session {
	store.mu.Lock()
	defer store.mu.Unlock()
	return stateChangingApprovalSession(store.states)
}

func (store *fixtureCommandStateStore) audit() (int, bool) {
	store.mu.Lock()
	defer store.mu.Unlock()
	_, completed := store.states["doors"]
	return store.executeWrites, completed
}

func (random *fixtureRandom) Intn(limit int) int {
	if limit <= 1 {
		return 0
	}
	random.mu.Lock()
	defer random.mu.Unlock()
	if len(random.forced) != 0 {
		value := random.forced[0]
		random.forced = random.forced[1:]
		if value < 0 {
			return limit - 1
		}
		return value % limit
	}
	random.state = random.state*6364136223846793005 + 1442695040888963407
	return int(random.state % uint64(limit))
}

func (random *fixtureRandom) forceDudRemoval(position string) bool {
	random.mu.Lock()
	defer random.mu.Unlock()
	switch position {
	case "revealed":
		random.forced = []int{0, 0}
	case "pending":
		random.forced = []int{0, -1}
	default:
		return false
	}
	return true
}

func (random *fixtureRandom) reset() {
	random.mu.Lock()
	defer random.mu.Unlock()
	random.state = fixtureRandomSeed
	random.forced = nil
}

type fixtureEdge struct {
	active           atomic.Bool
	publicGeneration atomic.Uint64
	service          *control.Service
	connect          *player.ConnectService
	hub              *player.SubscriptionHub
	ingress          tunnel.PublicIngress
	publicURL        string
}

type fixturePresentationGateState struct {
	release     chan struct{}
	blocked     chan struct{}
	unary       bool
	canceled    bool
	releaseOnce sync.Once
	blockedOnce sync.Once
}

// fixturePresentationGate makes presentation races deterministic: it pauses
// exactly one streamed or unary presentation before canonical dispatch.
type fixturePresentationGate struct {
	*control.Service
	context context.Context
	mu      sync.Mutex
	state   *fixturePresentationGateState
}

func (gate *fixturePresentationGate) arm() {
	gate.armTransport(false)
}

func (gate *fixturePresentationGate) armUnary() {
	gate.armTransport(true)
}

func (gate *fixturePresentationGate) armTransport(unary bool) {
	gate.cancel()
	gate.mu.Lock()
	gate.state = &fixturePresentationGateState{
		release: make(chan struct{}),
		blocked: make(chan struct{}),
		unary:   unary,
	}
	gate.mu.Unlock()
}

func (gate *fixturePresentationGate) cancel() {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.state == nil {
		return
	}
	gate.state.canceled = true
	gate.state.releaseOnce.Do(func() { close(gate.state.release) })
}

func (gate *fixturePresentationGate) release() {
	gate.mu.Lock()
	state := gate.state
	gate.mu.Unlock()
	if state == nil {
		return
	}
	state.releaseOnce.Do(func() { close(state.release) })
}

func (gate *fixturePresentationGate) cancelAfter(delay time.Duration) {
	gate.mu.Lock()
	if gate.state == nil {
		gate.mu.Unlock()
		return
	}
	state := gate.state
	state.canceled = true
	gate.mu.Unlock()
	time.AfterFunc(delay, func() {
		state.releaseOnce.Do(func() { close(state.release) })
	})
}

func (gate *fixturePresentationGate) isBlocked() bool {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if gate.state == nil {
		return false
	}
	select {
	case <-gate.state.blocked:
		return true
	default:
		return false
	}
}

func (gate *fixturePresentationGate) reset() {
	gate.cancel()
	gate.mu.Lock()
	gate.state = nil
	gate.mu.Unlock()
}

func (gate *fixturePresentationGate) DispatchPlayerAction(connectionID domain.ConnectionID, command domain.RuntimeCommand) domain.ActionResult {
	return gate.dispatchPresentation(command, false, func() domain.ActionResult {
		return gate.Service.DispatchPlayerAction(connectionID, command)
	})
}

func (gate *fixturePresentationGate) DispatchPlayerActionForRecognition(handle domain.RecognitionHandle, command domain.RuntimeCommand) domain.ActionResult {
	return gate.dispatchPresentation(command, true, func() domain.ActionResult {
		return gate.Service.DispatchPlayerActionForRecognition(handle, command)
	})
}

func (gate *fixturePresentationGate) dispatchPresentation(command domain.RuntimeCommand, unary bool, dispatch func() domain.ActionResult) domain.ActionResult {
	gate.mu.Lock()
	state := gate.state
	gate.mu.Unlock()
	if command.Kind != domain.RuntimeCommandPresentation || state == nil || state.unary != unary {
		return dispatch()
	}

	state.blockedOnce.Do(func() { close(state.blocked) })
	contextClosed := false
	select {
	case <-state.release:
	case <-gate.context.Done():
		contextClosed = true
	}
	gate.mu.Lock()
	canceled := state.canceled || contextClosed
	if gate.state == state {
		gate.state = nil
	}
	gate.mu.Unlock()
	if canceled {
		return domain.ActionResult{
			RequestID: command.RequestID,
			Reason:    domain.ActionReasonControllerDisconnected,
			Revision:  gate.Service.Snapshot().Revision,
		}
	}
	return dispatch()
}

type fixtureEdgeStatus struct {
	AuthBoundary           string `json:"authBoundary"`
	Upstream               string `json:"upstream"`
	Active                 bool   `json:"active"`
	AuthorizationForwarded bool   `json:"authorizationForwarded"`
	PublicURL              string `json:"publicUrl"`
}

func (source *ids) Next() string {
	return fmt.Sprintf("browser-fixture-%d", source.next.Add(1))
}

func (edge *fixtureEdge) reset() error {
	if edge.ingress == nil || edge.ingress.URL() == nil {
		return errors.New("fixture ingress is unavailable")
	}
	host := edge.ingress.URL().Host
	if publicURL, err := url.Parse(edge.publicURL); err == nil && publicURL.Host != "" {
		host = publicURL.Host
	}
	if err := edge.ingress.Activate(host, fixtureEdgeUsername, []byte(fixtureEdgePassword)); err != nil {
		return err
	}
	edge.active.Store(true)
	edge.publicGeneration.Store(0)
	return nil
}

type publicAccessFixtureSnapshot struct {
	Preferences            publicAccessFixturePreferences `json:"preferences"`
	ProviderTokenPresence  string                         `json:"providerTokenPresence"`
	PlayerPasswordPresence string                         `json:"playerPasswordPresence"`
	Status                 publicAccessFixtureStatus      `json:"status"`
}

type publicAccessFixturePreferences struct {
	Version  int    `json:"version"`
	Username string `json:"username"`
	Revision uint64 `json:"revision"`
}

type publicAccessFixtureStatus struct {
	State            string `json:"state"`
	Generation       uint64 `json:"generation"`
	SettingsRevision uint64 `json:"settingsRevision"`
	PublicURL        string `json:"publicUrl,omitempty"`
	ErrorCategory    string `json:"errorCategory,omitempty"`
	ErrorMessage     string `json:"errorMessage,omitempty"`
}

func (edge *fixtureEdge) publicFailure(kind string) (publicAccessFixtureSnapshot, bool) {
	failures := map[string][2]string{
		"invalid-token":        {"provider_authentication", "The provider rejected the account credential."},
		"revoked-token":        {"provider_authentication", "The provider rejected the account credential."},
		"no-network":           {"network_unavailable", "The network is unavailable; local access remains available."},
		"dns-timeout":          {"timeout", "Public access did not become ready in time."},
		"domain-conflict":      {"domain_unavailable", "The reserved domain is unavailable for this account."},
		"keychain-locked":      {"secret_store_locked", "Unlock Keychain and try again."},
		"keychain-denied":      {"secret_store_denied", "Allow Keychain access and try again."},
		"keychain-unavailable": {"secret_store_unavailable", "Keychain is unavailable; local access remains available."},
		"policy-failure":       {"provider_failure", "The public-access provider stopped unexpectedly."},
		"provider-failure":     {"provider_failure", "The public-access provider stopped unexpectedly."},
		"unexpected-done":      {"provider_failure", "The public-access provider stopped unexpectedly."},
		"close-failure":        {"provider_failure", "The public-access provider stopped unexpectedly."},
	}
	if kind == "stale-completion" {
		generation := edge.publicGeneration.Load()
		if generation > 0 {
			generation--
		}
		return edge.publicSnapshot(publicAccessFixtureStatus{
			State: "ready", Generation: generation, PublicURL: "https://stale.invalid",
		}), true
	}
	failure, ok := failures[kind]
	if !ok {
		return publicAccessFixtureSnapshot{}, false
	}
	return edge.publicSnapshot(publicAccessFixtureStatus{
		State: "error", Generation: edge.publicGeneration.Add(1),
		ErrorCategory: failure[0], ErrorMessage: failure[1],
	}), true
}

func (edge *fixtureEdge) publicRecovery() publicAccessFixtureSnapshot {
	return edge.publicSnapshot(publicAccessFixtureStatus{
		State: "ready", Generation: edge.publicGeneration.Add(1), PublicURL: "https://recovered.example",
	})
}

func (edge *fixtureEdge) publicSnapshot(status publicAccessFixtureStatus) publicAccessFixtureSnapshot {
	status.SettingsRevision = 0
	return publicAccessFixtureSnapshot{
		Preferences:           publicAccessFixturePreferences{Version: 1, Username: "players", Revision: 0},
		ProviderTokenPresence: "present", PlayerPasswordPresence: "present", Status: status,
	}
}

func (edge *fixtureEdge) update(response http.ResponseWriter) {
	updated := fixtureTerminal()
	updated.Tree.Children[0].Children = append(updated.Tree.Children[0].Children, domain.ContentNode{
		ID: "public-update", Type: domain.NodeEntry, Name: "PUBLIC UPDATE", Description: "STREAM UPDATE RECEIVED",
	})
	if _, err := edge.service.RefreshActiveTerminal(updated); err != nil {
		http.Error(response, err.Error(), http.StatusConflict)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (edge *fixtureEdge) activateHacking(response http.ResponseWriter) {
	target := fixtureTerminal()
	target.TerminalID = "terminal-hacking"
	target.TerminalName = "Security"
	target.HackLevel = 1
	if _, err := edge.service.RequestTerminalActivation(target); err != nil {
		http.Error(response, err.Error(), http.StatusConflict)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func activateCRTTerminal(service *control.Service, response http.ResponseWriter, target domain.TerminalTarget) bool {
	state, err := service.RequestTerminalActivation(target)
	if err != nil {
		http.Error(response, err.Error(), http.StatusConflict)
		return false
	}
	if state.PendingSwitch == nil {
		return true
	}
	if _, err = service.ResolveTerminalSwitch(state.PendingSwitch.SwitchID, domain.TerminalSwitchDiscard); err != nil {
		http.Error(response, err.Error(), http.StatusConflict)
		return false
	}
	return true
}

func activateLifecycleTerminal(service *control.Service, target domain.TerminalTarget) error {
	state, err := service.RequestTerminalActivation(target)
	if err != nil {
		return err
	}
	if state.PendingSwitch == nil {
		return nil
	}
	_, err = service.ResolveTerminalSwitch(state.PendingSwitch.SwitchID, domain.TerminalSwitchDiscard)
	return err
}

func activatePreservingTerminal(service *control.Service, target domain.TerminalTarget) error {
	state, err := service.RequestTerminalActivation(target)
	if err != nil {
		return err
	}
	if state.PendingSwitch == nil {
		return nil
	}
	_, err = service.ResolveTerminalSwitch(state.PendingSwitch.SwitchID, domain.TerminalSwitchPreserve)
	return err
}

func restartStateChangingBroadcast(service *control.Service, target domain.TerminalTarget) error {
	if _, err := service.EndBroadcast(); err != nil {
		return err
	}
	if _, err := service.StartBroadcast(); err != nil {
		return err
	}
	return activateLifecycleTerminal(service, target)
}

func facilityPlayerCoordinationState(service *control.Service) (map[string]any, error) {
	encoded, err := json.Marshal(service.Snapshot())
	if err != nil {
		return nil, fmt.Errorf("encode facility coordination state: %w", err)
	}
	var state map[string]any
	if err := json.Unmarshal(encoded, &state); err != nil {
		return nil, fmt.Errorf("decode facility coordination state: %w", err)
	}
	pending, ok := state["pendingCommandExecution"].(map[string]any)
	if !ok || pending["commandId"] != fixtureFacilityCommandID {
		return state, nil
	}
	pending["facilityAction"] = map[string]any{
		"expectedFacilityRevision": 0,
		"deviceIds":                []string{fixtureFacilityDoorID, fixtureFacilityAlarmID},
		"conditionIds":             []string{fixtureFacilityCondition},
	}
	return state, nil
}

// serveFixtureJSON answers one strict JSON payload of type T with what answer
// returns for it. An undecodable payload is a bad request with message
// invalid.
func serveFixtureJSON[T any](invalid string, answer func(context.Context, T) any) http.HandlerFunc {
	return func(response http.ResponseWriter, request *http.Request) {
		var payload T
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, invalid, http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(answer(request.Context(), payload))
	}
}

// withStaleSession fills a stale coordinator rejection with the canonical
// session at its facility revision, as the App fills it from the active
// snapshot.
func (state *fixtureFacilityPlayerState) withStaleSession(
	result *domain.FacilityOperationResult,
) *domain.FacilityOperationResult {
	if result == nil || result.Failure != domain.FacilityFailureStaleRevision || result.Session != nil {
		return result
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if fixtureSessionFacilityRevision(state.session) == result.ResultingFacilityRevision {
		result.SessionRevision = state.sessionRevision
		result.Session = new(domain.CloneSession(state.session))
	}
	return result
}

func resolveFacilityPlayerCommand(
	ctx context.Context,
	service *control.Service,
	fixture *fixtureFacilityPlayerState,
	requestID string,
	decision domain.CommandExecutionDecision,
) (*domain.MasterCoordinationState, fixtureFacilityResult, bool, error) {
	if requestID == "" {
		if pending := service.Snapshot().PendingCommandExecution; pending != nil {
			requestID = pending.RequestID
		} else {
			requestID = fixture.currentRequestID()
		}
	}
	scenario := fixture.scenarioForAttempt(requestID)
	if decision == domain.CommandExecutionApprove &&
		(scenario == "stale-revision" || scenario == "persistence-failure" || scenario == "conflict") {
		failure := domain.FacilityFailureCode(scenario)
		if scenario == "persistence-failure" {
			failure = domain.FacilityFailurePersistenceFailed
		}
		coordination, _, _, resolveErr := service.ResolveCommandExecution(ctx, requestID, domain.CommandExecutionReject)
		return coordination, fixture.recordFailure(requestID, failure), false, resolveErr
	}

	coordination, _, facilityResult, resolveErr := service.ResolveCommandExecution(ctx, requestID, decision)
	if resolveErr != nil && facilityResult == nil {
		return coordination, fixture.recordDuplicate(requestID), false, resolveErr
	}
	if decision == domain.CommandExecutionReject {
		return coordination, fixture.recordRejected(requestID), resolveErr == nil, resolveErr
	}
	if facilityResult != nil {
		if facilityResult.Failure == domain.FacilityFailureDuplicate {
			return coordination, fixture.recordDuplicate(requestID), false, resolveErr
		}
		result := fixtureFacilityResult{
			OK: facilityResult.OK, Changed: facilityResult.Changed, CorrelationID: facilityResult.CorrelationID,
			Failure:                  facilityResult.Failure,
			PreviousFacilityRevision: facilityResult.PreviousFacilityRevision, ResultingFacilityRevision: facilityResult.ResultingFacilityRevision,
			AffectedDeviceIDs:    slices.Clone(facilityResult.AffectedDeviceIDs),
			AffectedConditionIDs: slices.Clone(facilityResult.AffectedConditionIDs),
		}
		return coordination, result, result.OK, resolveErr
	}
	return coordination, fixture.recordDuplicate(requestID), false, resolveErr
}

func main() {
	rootContext := context.Background()
	ctx, stop := signal.NotifyContext(rootContext, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func validFixtureRuntimeLogID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '-' || character == '_' || character == '.' || character == ':' {
			continue
		}
		return false
	}
	return true
}

func run(ctx context.Context) error {
	if ctx == nil {
		return errors.New("fixture context is required")
	}
	playerAssets, err := fs.Sub(os.DirFS("../../frontend/client"), "dist")
	if err != nil {
		return fmt.Errorf("open built player assets: %w", err)
	}
	fixtureHackRandom := &fixtureRandom{state: fixtureRandomSeed}
	approvalStore := &fixtureCommandStateStore{}
	approvalStore.reset()
	facilityPlayerState := &fixtureFacilityPlayerState{}
	if err := facilityPlayerState.reset("ready"); err != nil {
		return fmt.Errorf("reset facility player-state fixture: %w", err)
	}
	facilityLifecycleState := &fixtureFacilityLifecycleState{}
	if err := facilityLifecycleState.reset("persisted"); err != nil {
		return fmt.Errorf("reset facility lifecycle fixture: %w", err)
	}
	facilityAuthoringState := &fixtureFacilityAuthoringState{}
	if err := facilityAuthoringState.reset("authored"); err != nil {
		return fmt.Errorf("reset facility authoring fixture: %w", err)
	}
	demoRoster, err := loadFixtureDemoRoster()
	if err != nil {
		return err
	}
	facilityDiagnosticState := &fixtureFacilityDiagnosticState{}
	authoringStore := &fixtureAuthoringStore{}
	authoringStore.reset()
	terminalGroupingStore := &fixtureTerminalGroupingStore{}
	if err := terminalGroupingStore.reset("canonical"); err != nil {
		return fmt.Errorf("reset terminal-grouping fixture: %w", err)
	}
	playerManagementStore := &fixturePlayerManagementStore{}
	playerManagementStore.reset()
	runtimeLogRoot, err := os.MkdirTemp("", "fallout-terminal-browser-runtime-logs-")
	if err != nil {
		return fmt.Errorf("create retained-log fixture directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(runtimeLogRoot) }()
	runtimeLogDirectory := filepath.Join(runtimeLogRoot, "logs")
	if err := os.MkdirAll(runtimeLogDirectory, 0o700); err != nil {
		return fmt.Errorf("create retained-log fixture: %w", err)
	}
	runtimeLogPath := filepath.Join(runtimeLogDirectory, "application-current.log")
	var runtimeLogMu sync.RWMutex
	navigationCatalog := &fixtureTerminalCatalog{}
	navigationCatalog.replace(terminalNavigationSession())
	var navigationPending atomic.Bool
	var navigationProjectionRevision atomic.Uint64
	liveService := live.New(fixtureHackRandom, nil)
	facilityLifecycle := &fixtureFacilityLifecycle{
		base: liveService, state: facilityPlayerState, diagnostics: facilityDiagnosticState,
	}
	var connectPlayer *player.ConnectService
	service := control.New(control.Config{
		IDs:               &ids{},
		Runtime:           liveService,
		Terminals:         facilityLifecycle,
		TrustedHack:       liveService,
		CommandStateStore: approvalStore,
		FacilityStore:     facilityPlayerState,
		AuthoringStore:    facilityPlayerState,
		TerminalCatalog:   navigationCatalog,
		Enqueue: func(effect control.Effect) {
			if connectPlayer != nil {
				connectPlayer.PublishEffect(effect)
			}
		},
	})
	if _, err := service.ReplaceFacility(facilityPlayerState.canonicalFacility()); err != nil {
		return fmt.Errorf("install facility player-state fixture: %w", err)
	}
	// syncFacilityDiagnostics installs the diagnostics fixture's facility in
	// the coordinator, so player requests on its terminal take the
	// application's refusal path. leaveFacilityDiagnostics ends the fixture
	// and puts the player-state facility back.
	syncFacilityDiagnostics := func() error {
		_, err := service.ReplaceFacility(facilityDiagnosticState.projectionFacility())
		return err
	}
	leaveFacilityDiagnostics := func() error {
		if !facilityDiagnosticState.deactivate() {
			return nil
		}
		_, err := service.ReplaceFacility(facilityPlayerState.canonicalFacility())
		return err
	}
	presentationGate := &fixturePresentationGate{Service: service, context: ctx}
	presentationHub := player.NewSubscriptionHub()
	connectPlayer, err = player.NewConnectService(player.ConnectServiceConfig{
		Coordinator: presentationGate,
		Hub:         presentationHub,
		Assets:      playerAssets,
	})
	if err != nil {
		return fmt.Errorf("construct fixture Connect service: %w", err)
	}
	rpcPath, rpcHandler := player.NewConnectHandler(connectPlayer)
	applicationHandler := player.NewApplicationHandler(playerAssets, rpcPath, rpcHandler, nil)
	edge := &fixtureEdge{service: service, connect: connectPlayer, hub: presentationHub}

	for _, name := range []string{"Mara", "Boone", "Arcade", "Cass", "Veronica", "Raul", "Lily"} {
		if _, err := service.AddCharacter(domain.CharacterCreatePayload{
			Name: name, Intelligence: 1, ExpectedRevision: service.Snapshot().Revision,
		}); err != nil {
			return err
		}
	}
	if _, err := service.StartBroadcast(); err != nil {
		return err
	}
	if _, err := service.RequestTerminalActivation(fixtureTerminal()); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /__fixture/desktop-api", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = fmt.Fprint(response, `<!doctype html><meta charset="utf-8">
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/desktop-bindings.js"}}</script>
<script type="module" src="/__fixture/desktop-api.js"></script>`)
	})
	mux.HandleFunc("GET /__fixture/player-management", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/desktop-bindings.js"}}</script>`, 1)
		page = strings.Replace(page, `class="start-screen" id="startScreen"`, `class="start-screen" id="startScreen" style="display:none"`, 1)
		page = strings.Replace(page, `id="mainLayout" style="display:none"`, `id="mainLayout" style="display:flex"`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("GET /__fixture/facility-diagnostics/overseer.js", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/overseer.js"))
		if readErr != nil {
			http.Error(response, "fixture overseer script is unavailable", http.StatusInternalServerError)
			return
		}
		script := strings.Replace(string(raw), `>ОДОБРИТЬ</button>`, `>ПОДТВЕРДИТЬ</button>`, 1)
		response.Header().Set(fixtureContentTypeHeader, fixtureJavaScriptContentType)
		_, _ = response.Write([]byte(script))
	})
	mux.HandleFunc("POST /__fixture/player-management/reset", func(response http.ResponseWriter, _ *http.Request) {
		playerManagementStore.reset()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/player-management/state", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(playerManagementStore.snapshot())
	})
	mux.HandleFunc("POST /__fixture/player-management/add", func(response http.ResponseWriter, request *http.Request) {
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		var payload fixtureAddPlayerRequest
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid player profile", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(playerManagementStore.add(payload))
	})
	mux.HandleFunc("POST /__fixture/player-management/update", func(response http.ResponseWriter, request *http.Request) {
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		var payload fixtureUpdatePlayerRequest
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid player profile", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(playerManagementStore.update(payload))
	})
	mux.HandleFunc("POST /__fixture/player-management/delete", func(response http.ResponseWriter, request *http.Request) {
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		var payload fixtureDeletePlayerRequest
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid player deletion", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(playerManagementStore.delete(payload))
	})
	mux.HandleFunc("POST /__fixture/player-management/set-broadcast", func(response http.ResponseWriter, request *http.Request) {
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		var payload struct {
			Active *bool `json:"active"`
		}
		if err := decoder.Decode(&payload); err != nil || payload.Active == nil {
			http.Error(response, "invalid broadcast state", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(playerManagementStore.setBroadcast(*payload.Active))
	})
	mux.HandleFunc("POST /__fixture/player-management/fail-next-save", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(request.Body).Decode(&payload)
		playerManagementStore.failNextSave(payload.Error)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/player-management/advance-revision", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(playerManagementStore.advanceRevision())
	})
	mux.HandleFunc("GET /__fixture/public-access-settings", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := string(raw)
		page = strings.Replace(page, `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/desktop-bindings.js"}}</script>`, 1)
		page = strings.Replace(page, `class="start-screen" id="startScreen"`, `class="start-screen" id="startScreen" style="display:none"`, 1)
		page = strings.Replace(page, `id="mainLayout" style="display:none"`, `id="mainLayout" style="display:flex"`, 1)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	// agent-access serves the Overseer as it launches: the start screen, with
	// no session open, holds the «ПОМОЩНИК CLAUDE» panel (043 FR-001).
	mux.HandleFunc("GET /__fixture/agent-access", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/desktop-bindings.js"}}</script>`, 1)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("POST /__fixture/runtime-logs/seed", func(response http.ResponseWriter, request *http.Request) {
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		var payload struct {
			CorrelationID string            `json:"correlationId"`
			Forbidden     map[string]string `json:"forbidden"`
		}
		if err := decoder.Decode(&payload); err != nil || !validFixtureRuntimeLogID(payload.CorrelationID) {
			http.Error(response, "invalid retained-log fixture", http.StatusBadRequest)
			return
		}
		contents := fmt.Sprintf(
			"event=command.request_received outcome=pending request_id=%s role=active\n"+
				"event=facility.request_received outcome=pending request_id=%s correlation_id=%s facility_action=command previous_facility_revision=7 resulting_facility_revision=7\n"+
				"event=facility.decision decision=approve outcome=succeeded request_id=%s correlation_id=%s facility_action=command previous_facility_revision=7 resulting_facility_revision=8\n",
			payload.CorrelationID,
			payload.CorrelationID,
			payload.CorrelationID,
			payload.CorrelationID,
			payload.CorrelationID,
		)
		runtimeLogMu.Lock()
		err := os.WriteFile(runtimeLogPath, []byte(contents), 0o600)
		runtimeLogMu.Unlock()
		if err != nil {
			http.Error(response, "retained-log fixture is unavailable", http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/runtime-logs/current", func(response http.ResponseWriter, _ *http.Request) {
		runtimeLogMu.RLock()
		contents, err := os.ReadFile(runtimeLogPath)
		runtimeLogMu.RUnlock()
		if err != nil {
			http.Error(response, "retained-log fixture is unavailable", http.StatusNotFound)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(struct {
			Path     string `json:"path"`
			Contents string `json:"contents"`
		}{Path: runtimeLogPath, Contents: string(contents)})
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-authoring", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/desktop-bindings.js"}}</script>`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-authoring/reset", func(response http.ResponseWriter, _ *http.Request) {
		authoringStore.reset()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-authoring/session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(authoringStore.snapshot())
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-authoring/save", func(response http.ResponseWriter, request *http.Request) {
		var session domain.Session
		if err := json.NewDecoder(request.Body).Decode(&session); err != nil {
			http.Error(response, "invalid authoring session", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(authoringStore.save(session))
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-authoring/reset-command", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureResetCommandRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(response, "invalid reset-command request", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(authoringStore.resetCommand(payload))
	})
	mux.HandleFunc("GET /__fixture/terminal-grouping/overseer", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/terminal-grouping/desktop-bindings.js"}}</script>`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("GET /__fixture/terminal-grouping/desktop-bindings.js", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJavaScriptContentType)
		_, _ = fmt.Fprint(response, `import { authoringOperations } from "/__fixture/authoring-operations.js";
export * from "/__fixture/desktop-bindings.js";

const authoring = authoringOperations("/__fixture/terminal-grouping");
export const SaveAuthoring = authoring.SaveAuthoring;
export const DescribePresentation = authoring.DescribePresentation;

export async function OpenSession() {
  const response = await fetch("/__fixture/terminal-grouping/open-session");
  const result = response.ok ? await response.json() : null;
  return {
    ok: response.ok && result?.ok === true,
    error: response.ok ? (result?.error ?? "") : "terminal grouping fixture is unavailable",
    filePath: "/private/tmp/fallout-terminal-grouping.json",
    session: result?.session ?? null,
    authoringRevision: Number(result?.authoringRevision ?? 0),
  };
}

export async function RequestTerminalActivation(payload) {
  const response = await fetch("/__fixture/terminal-grouping/activate-terminal", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
  return response.ok
    ? response.json()
    : { ok: false, error: "terminal grouping activation fixture is unavailable" };
}
`)
	})
	mux.HandleFunc("POST /__fixture/terminal-grouping/reset", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			Scenario string `json:"scenario"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid terminal-grouping reset", http.StatusBadRequest)
			return
		}
		if err := terminalGroupingStore.reset(payload.Scenario); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		active := terminalGroupingStore.activeSnapshot().Session
		if active == nil || len(active.Terminals) == 0 {
			http.Error(response, "terminal-grouping scenario has no terminal", http.StatusInternalServerError)
			return
		}
		navigationCatalog.replace(*active)
		if _, err := service.EndBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		if _, err := service.StartBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		initialTerminalID := active.Terminals[0].ID
		if strings.TrimSpace(payload.Scenario) == "ordered-navigation" {
			initialTerminalID = "gamma"
		}
		initial, ok := navigationCatalog.LookupTerminal(initialTerminalID)
		if !ok {
			http.Error(response, "terminal-grouping initial terminal is unavailable", http.StatusInternalServerError)
			return
		}
		if _, err := service.RequestTerminalActivation(initial); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		terminalGroupingStore.setCoordinationRevision(service.Snapshot().Revision)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/terminal-grouping/session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(terminalGroupingStore.persistedSnapshot())
	})
	mux.HandleFunc("GET /__fixture/terminal-grouping/open-session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(terminalGroupingStore.activeSnapshot())
	})
	mux.HandleFunc("POST /__fixture/terminal-grouping/save-authoring", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureAuthoringSaveRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(response, "invalid terminal-grouping authoring save", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(terminalGroupingStore.saveAuthoring(payload))
	})
	mux.HandleFunc("POST /__fixture/terminal-grouping/describe", func(response http.ResponseWriter, request *http.Request) {
		var payload fixturePresentationRequest
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(response, "invalid terminal-grouping presentation request", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(terminalGroupingStore.describe(payload))
	})
	mux.HandleFunc("GET /__fixture/terminal-grouping/status", func(response http.ResponseWriter, _ *http.Request) {
		var coordination *domain.MasterCoordinationState
		if terminalGroupingStore.orderedNavigation() {
			coordination = service.Snapshot()
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(terminalGroupingStore.runtimeStatus(coordination))
	})
	mux.HandleFunc("GET /__fixture/terminal-grouping/navigation-state", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(terminalGroupingStore.navigationState(service.Snapshot()))
	})
	mux.HandleFunc("POST /__fixture/terminal-grouping/activate-terminal", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			TerminalID string `json:"terminalId"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(response, "invalid terminal grouping activation", http.StatusBadRequest)
			return
		}
		target, ok := navigationCatalog.LookupTerminal(payload.TerminalID)
		if !ok {
			http.Error(response, "terminal grouping activation target is unavailable", http.StatusNotFound)
			return
		}
		state, err := service.RequestTerminalActivation(target)
		result := map[string]any{"ok": err == nil, "status": "activated", "state": state}
		if err != nil {
			result["error"] = err.Error()
			result["status"] = ""
		} else if state.PendingSwitch != nil {
			result["status"] = "decision-required"
			result["switchId"] = state.PendingSwitch.SwitchID
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	mux.HandleFunc("POST /__fixture/terminal-grouping/resolve-navigation", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			RequestID string                            `json:"requestId"`
			Decision  domain.TerminalNavigationDecision `json:"decision"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(response, "invalid terminal grouping navigation decision", http.StatusBadRequest)
			return
		}
		state, err := service.ResolveTerminalNavigation(payload.RequestID, payload.Decision)
		result := map[string]any{"ok": err == nil, "state": state}
		if err != nil {
			result["error"] = err.Error()
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	mux.HandleFunc("POST /__fixture/terminal-grouping/resolve-command", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			RequestID string                          `json:"requestId"`
			Decision  domain.CommandExecutionDecision `json:"decision"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(response, "invalid terminal grouping command decision", http.StatusBadRequest)
			return
		}
		state, _, _, err := service.ResolveCommandExecution(request.Context(), payload.RequestID, payload.Decision)
		result := map[string]any{"ok": err == nil, "state": state}
		if err != nil {
			result["error"] = err.Error()
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	mux.HandleFunc("POST /__fixture/terminal-grouping/replace-groups", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureTerminalGroupReplacementRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid terminal group replacement", http.StatusBadRequest)
			return
		}
		result := terminalGroupingStore.replaceGroups(payload)
		if result.OK && result.Session != nil {
			navigationCatalog.replace(*result.Session)
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	// agent-replace-groups replaces the groups as Claude's
	// replace_terminal_groups does and returns the attributed session-state
	// event for the journey to emit.
	mux.HandleFunc("POST /__fixture/terminal-grouping/agent-replace-groups", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureAgentGroupReplacementRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid agent terminal group replacement", http.StatusBadRequest)
			return
		}
		replaced := terminalGroupingStore.agentReplaceGroups(payload)
		if replaced.Result.OK && replaced.Result.Session != nil {
			navigationCatalog.replace(*replaced.Result.Session)
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(replaced)
	})
	// agent-save saves a Claude step as the agent port does and returns the
	// attributed session-state event for the journey to emit.
	mux.HandleFunc("POST /__fixture/terminal-grouping/agent-save", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureAgentSaveRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, fixtureInvalidAgentSave, http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(terminalGroupingStore.agentSave(payload))
	})
	mux.HandleFunc("POST /__fixture/terminal-grouping/advance-revisions", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			Session      bool `json:"session"`
			Coordination bool `json:"coordination"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(response, "invalid revision advance", http.StatusBadRequest)
			return
		}
		terminalGroupingStore.advanceRevisions(payload.Session, payload.Coordination)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/terminal-navigation/overseer", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/desktop-bindings.js"}}</script>`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("GET /__fixture/terminal-navigation/session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(navigationCatalog.snapshot())
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/save", func(response http.ResponseWriter, request *http.Request) {
		var candidate domain.Session
		if err := json.NewDecoder(request.Body).Decode(&candidate); err != nil {
			http.Error(response, "invalid terminal navigation session", http.StatusBadRequest)
			return
		}
		candidate.TerminalGroups = navigationCatalog.snapshot().TerminalGroups
		candidate = domain.EnsureTerminalGroups(candidate)
		if err := domain.ValidateSession(candidate); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		navigationCatalog.replace(candidate)
		navigationProjectionRevision.Add(1)
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(map[string]any{"ok": true, "revision": navigationProjectionRevision.Load()})
	})
	mux.HandleFunc("GET /__fixture/terminal-navigation/state", func(response http.ResponseWriter, _ *http.Request) {
		state := service.Snapshot()
		state.Revision += navigationProjectionRevision.Load()
		if navigationPending.Load() {
			state.PendingTerminalNavigation = &domain.MasterPendingTerminalNavigation{
				RequestID: "navigation-forward-1", BroadcastID: state.Broadcast.ID,
				Direction:        domain.TerminalNavigationForward,
				SourceTerminalID: "residential", SourceTerminalName: "Жилой терминал",
				CommandID: "go-security", CommandName: "ПЕРЕЙТИ В ОХРАНУ",
				TargetTerminalID: "security", TargetTerminalName: "Терминал охраны",
			}
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(state)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/reset", func(response http.ResponseWriter, _ *http.Request) {
		fixtureHackRandom.reset()
		navigationCatalog.replace(terminalNavigationSession())
		navigationPending.Store(false)
		navigationProjectionRevision.Store(0)
		if _, err := service.EndBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		if _, err := service.StartBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		source, _ := navigationCatalog.LookupTerminal("residential")
		if _, err := service.RequestTerminalActivation(source); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/group-full-route", func(response http.ResponseWriter, _ *http.Request) {
		session := navigationCatalog.snapshot()
		session.TerminalGroups = []domain.TerminalGroup{{
			ID: "navigation-full-route", Name: "Полный навигационный маршрут",
			TerminalIDs: []string{"residential", "security", "vault"},
		}}
		navigationCatalog.replace(session)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/pending-forward", func(response http.ResponseWriter, _ *http.Request) {
		navigationPending.Store(true)
		navigationProjectionRevision.Add(1)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/resolve", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			RequestID string `json:"requestId"`
			Decision  string `json:"decision"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil || (payload.Decision != "approve" && payload.Decision != "reject") {
			http.Error(response, "invalid terminal navigation decision", http.StatusBadRequest)
			return
		}
		var state *domain.MasterCoordinationState
		if navigationPending.Load() && payload.RequestID == "navigation-forward-1" {
			navigationPending.Store(false)
			navigationProjectionRevision.Add(1)
			state = service.Snapshot()
		} else if pending := service.Snapshot().PendingCommandExecution; pending != nil && pending.RequestID == payload.RequestID {
			resolved, _, _, resolveErr := service.ResolveCommandExecution(request.Context(), payload.RequestID, domain.CommandExecutionDecision(payload.Decision))
			if resolveErr != nil {
				response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
				_ = json.NewEncoder(response).Encode(map[string]any{"ok": false, "error": resolveErr.Error(), "state": resolved})
				return
			}
			state = resolved
		} else {
			decision := domain.TerminalNavigationReject
			if payload.Decision == "approve" {
				decision = domain.TerminalNavigationApprove
			}
			resolved, resolveErr := service.ResolveTerminalNavigation(payload.RequestID, decision)
			if resolveErr != nil {
				response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
				_ = json.NewEncoder(response).Encode(map[string]any{"ok": false, "error": resolveErr.Error(), "state": resolved})
				return
			}
			state = resolved
		}
		state.Revision += navigationProjectionRevision.Load()
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(map[string]any{"ok": true, "state": state})
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/switch-source", func(response http.ResponseWriter, _ *http.Request) {
		target, _ := navigationCatalog.LookupTerminal("residential")
		if err := activatePreservingTerminal(service, target); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/switch-target", func(response http.ResponseWriter, _ *http.Request) {
		target, _ := navigationCatalog.LookupTerminal("security")
		if err := activatePreservingTerminal(service, target); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/force-hack", func(response http.ResponseWriter, _ *http.Request) {
		if _, ok := service.ForceHackSuccess(); !ok {
			http.Error(response, "active terminal has no unfinished hack", http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/move-source-folder", func(response http.ResponseWriter, _ *http.Request) {
		session := navigationCatalog.snapshot()
		source := fixtureTerminalByID(&session, "residential")
		if source == nil {
			http.Error(response, "source terminal is unavailable", http.StatusConflict)
			return
		}
		var navigation domain.ContentNode
		for index := range source.Root.Children {
			if source.Root.Children[index].ID == "navigation" {
				navigation = source.Root.Children[index]
				source.Root.Children = append(source.Root.Children[:index], source.Root.Children[index+1:]...)
				break
			}
		}
		source.Root.Children = append(source.Root.Children, domain.ContentNode{
			ID: "archive", Type: domain.NodeFolder, Name: "АРХИВ", Children: []domain.ContentNode{navigation},
		})
		navigationCatalog.replace(session)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/delete-source-folder", func(response http.ResponseWriter, _ *http.Request) {
		session := navigationCatalog.snapshot()
		source := fixtureTerminalByID(&session, "residential")
		if source == nil {
			http.Error(response, "source terminal is unavailable", http.StatusConflict)
			return
		}
		for index := range source.Root.Children {
			if source.Root.Children[index].ID == "navigation" {
				source.Root.Children = append(source.Root.Children[:index], source.Root.Children[index+1:]...)
				break
			}
		}
		navigationCatalog.replace(session)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/remove-target", func(response http.ResponseWriter, _ *http.Request) {
		session := navigationCatalog.snapshot()
		for index := range session.Terminals {
			if session.Terminals[index].ID == "security" {
				session.Terminals = append(session.Terminals[:index], session.Terminals[index+1:]...)
				break
			}
		}
		navigationCatalog.replace(session)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/terminal-navigation/new-broadcast", func(response http.ResponseWriter, _ *http.Request) {
		if _, err := service.EndBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		if _, err := service.StartBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		source, _ := navigationCatalog.LookupTerminal("residential")
		if _, err := service.RequestTerminalActivation(source); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-approval/overseer", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/desktop-bindings.js"}}</script>`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-approval/state", func(response http.ResponseWriter, _ *http.Request) {
		state := service.Snapshot()
		if state.PendingCommandExecution != nil {
			state.PendingCommandExecution.RequestID = fixtureApprovalRequestID
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(state)
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-approval/session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(approvalStore.session())
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-approval/audit", func(response http.ResponseWriter, _ *http.Request) {
		executeWrites, completed := approvalStore.audit()
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(map[string]any{
			"executeWrites": executeWrites,
			"completed":     completed,
		})
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-approval/reset", func(response http.ResponseWriter, _ *http.Request) {
		approvalStore.reset()
		if _, err := service.EndBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		if _, err := service.StartBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := service.RequestTerminalActivation(approvalStore.target()); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-approval/reemit-pending", func(response http.ResponseWriter, _ *http.Request) {
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-approval/fail-next-save", func(response http.ResponseWriter, _ *http.Request) {
		approvalStore.failNextSave()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-approval/resolve", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			RequestID string `json:"requestId"`
			Decision  string `json:"decision"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(response, "invalid fixture command decision", http.StatusBadRequest)
			return
		}
		requestID := payload.RequestID
		if requestID == fixtureApprovalRequestID {
			if current := service.Snapshot().PendingCommandExecution; current != nil {
				requestID = current.RequestID
			}
		}
		state, _, _, resolveErr := service.ResolveCommandExecution(request.Context(), requestID, domain.CommandExecutionDecision(payload.Decision))
		result := map[string]any{"ok": resolveErr == nil, "state": state}
		if resolveErr != nil {
			result["error"] = resolveErr.Error()
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-sync/overseer", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/desktop-bindings.js"}}</script>`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-sync/state", func(response http.ResponseWriter, _ *http.Request) {
		state := service.Snapshot()
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(state)
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-sync/session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(approvalStore.syncSession())
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-sync/reset", func(response http.ResponseWriter, _ *http.Request) {
		approvalStore.reset()
		if err := restartStateChangingBroadcast(service, approvalStore.syncTarget()); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-sync/execute-command", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			CommandID string `json:"commandId"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid fixture command execution", http.StatusBadRequest)
			return
		}
		if _, err := approvalStore.ExecuteCommandState(request.Context(), "terminal-stateful", payload.CommandID); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		if _, err := service.RefreshActiveTerminal(approvalStore.syncTarget()); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-sync/resolve", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			RequestID string `json:"requestId"`
			Decision  string `json:"decision"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			http.Error(response, "invalid fixture command decision", http.StatusBadRequest)
			return
		}
		requestID := payload.RequestID
		if requestID == fixtureApprovalRequestID {
			if current := service.Snapshot().PendingCommandExecution; current != nil {
				requestID = current.RequestID
			}
		}
		state, _, _, resolveErr := service.ResolveCommandExecution(request.Context(), requestID, domain.CommandExecutionDecision(payload.Decision))
		result := map[string]any{"ok": resolveErr == nil, "state": state}
		if resolveErr != nil {
			result["error"] = resolveErr.Error()
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-sync/switch-away", func(response http.ResponseWriter, _ *http.Request) {
		if err := activateLifecycleTerminal(service, stateChangingSyncReserveTarget()); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-sync/switch-back", func(response http.ResponseWriter, _ *http.Request) {
		if err := activateLifecycleTerminal(service, approvalStore.syncTarget()); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-sync/restart-broadcast", func(response http.ResponseWriter, _ *http.Request) {
		if err := restartStateChangingBroadcast(service, approvalStore.syncTarget()); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/state-changing-command-sync/reopen-session", func(response http.ResponseWriter, _ *http.Request) {
		if err := restartStateChangingBroadcast(service, approvalStore.syncTarget()); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/state-changing-command-sync/audit", func(response http.ResponseWriter, _ *http.Request) {
		executeWrites, completed := approvalStore.audit()
		pendingRequests := 0
		if service.Snapshot().PendingCommandExecution != nil {
			pendingRequests = 1
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(map[string]any{
			"executeWrites":   executeWrites,
			"pendingRequests": pendingRequests,
			"completed":       completed,
		})
	})
	mux.HandleFunc("GET /__fixture/facility-diagnostics/overseer", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/facility-diagnostics/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/facility-diagnostics/desktop-bindings.js"}}</script>`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/facility-diagnostics/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("GET /__fixture/facility-diagnostics/desktop-bindings.js", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJavaScriptContentType)
		_, _ = fmt.Fprint(response, `import * as base from "/__fixture/desktop-bindings.js";
export * from "/__fixture/desktop-bindings.js";

async function coordinationState() {
  const response = await fetch("/__fixture/facility-diagnostics/coordination");
  if (!response.ok) throw new Error("facility diagnostics coordination is unavailable");
  return response.json();
}

export const Events = {
  On(name, callback) {
    if (name !== "coordination-state") return base.Events.On(name, callback);
    let active = true;
    let previous = "";
    const poll = async () => {
      try {
        const state = await coordinationState();
        const encoded = JSON.stringify(state);
        if (!active || encoded === previous) return;
        previous = encoded;
        callback({ data: state });
      } catch {
        // The next deterministic poll retries while the fixture is active.
      }
    };
    void poll();
    const interval = setInterval(() => { void poll(); }, 25);
    return () => { active = false; clearInterval(interval); };
  },
};

export async function GetRuntimeStatus() {
  const status = await base.GetRuntimeStatus();
  return { ...status, coordinationState: await coordinationState() };
}

export async function OpenSession() {
  const response = await fetch("/__fixture/facility-diagnostics/session");
  return {
    ok: response.ok,
    error: response.ok ? "" : "facility diagnostics session is unavailable",
    filePath: "/private/tmp/fallout-facility-diagnostics.json",
    session: response.ok ? await response.json() : null,
  };
}

export async function ResolveCommandExecution(payload) {
  const response = await fetch("/__fixture/facility-diagnostics/resolve", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload ?? {}),
  });
  return response.json();
}
`)
	})
	mux.HandleFunc("POST /__fixture/facility-diagnostics/reset", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			Scenario string `json:"scenario"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility diagnostic reset", http.StatusBadRequest)
			return
		}
		if err := facilityDiagnosticState.reset(payload.Scenario); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		if err := facilityPlayerState.reset("ready"); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		approvalStore.reset()
		fixtureHackRandom.reset()
		presentationGate.reset()
		navigationCatalog.replace(func() domain.Session {
			session, _ := facilityDiagnosticState.sessionSnapshot()
			return session
		}())
		if err := syncFacilityDiagnostics(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := service.EndBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		if _, err := service.StartBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		target, ok := facilityDiagnosticState.target()
		if !ok {
			http.Error(response, "facility diagnostic terminal is unavailable", http.StatusInternalServerError)
			return
		}
		if _, err := service.RequestTerminalActivation(target); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/facility-diagnostics/session", func(response http.ResponseWriter, _ *http.Request) {
		session, ok := facilityDiagnosticState.sessionSnapshot()
		if !ok {
			http.Error(response, "facility diagnostic fixture is inactive", http.StatusConflict)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(session)
	})
	mux.HandleFunc("GET /__fixture/facility-diagnostics/coordination", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(service.Snapshot())
	})
	mux.HandleFunc("GET /__fixture/facility-diagnostics/state", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityDiagnosticState.snapshot())
	})
	mux.HandleFunc("POST /__fixture/facility-diagnostics/replay-projection", func(response http.ResponseWriter, _ *http.Request) {
		target, ok := facilityDiagnosticState.target()
		if !ok {
			http.Error(response, "facility diagnostic fixture is inactive", http.StatusConflict)
			return
		}
		facilityDiagnosticState.replay()
		if _, err := service.RefreshActiveTerminal(target); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/facility-diagnostics/resolve", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			RequestID string                          `json:"requestId"`
			Decision  domain.CommandExecutionDecision `json:"decision"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil ||
			(payload.Decision != domain.CommandExecutionApprove && payload.Decision != domain.CommandExecutionReject) {
			http.Error(response, "invalid facility diagnostic decision", http.StatusBadRequest)
			return
		}
		pending := service.Snapshot().PendingCommandExecution
		commandID := ""
		if pending != nil && pending.RequestID == payload.RequestID {
			commandID = pending.CommandID
		}
		state, _, _, resolveErr := service.ResolveCommandExecution(request.Context(), payload.RequestID, payload.Decision)
		var facilityResult *domain.FacilityOperationResult
		if resolveErr == nil && payload.Decision == domain.CommandExecutionApprove {
			conditionID := map[string]string{
				"restore-primary-power": fixtureFacilityUnpoweredConditionID,
				"run-network-recovery":  fixtureFacilityNetworkConditionID,
			}[commandID]
			if conditionID != "" {
				result, recoverErr := facilityDiagnosticState.recover(conditionID)
				if recoverErr == nil {
					recoverErr = syncFacilityDiagnostics()
				}
				if recoverErr != nil {
					resolveErr = recoverErr
				} else {
					result.CorrelationID = payload.RequestID
					facilityResult = &result
					target, _ := facilityDiagnosticState.target()
					state, resolveErr = service.RefreshActiveTerminal(target)
				}
			}
		}
		result := map[string]any{"ok": resolveErr == nil, "state": state, "facilityResult": facilityResult}
		if resolveErr != nil {
			result["error"] = "facility diagnostic decision failed"
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	// set-condition-active is the Overseer's fault switch,
	// SetFacilityConditionActive, which works while every player capability
	// is blocked.
	mux.HandleFunc("POST /__fixture/facility-diagnostics/set-condition-active", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureFacilityConditionActiveRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil || strings.TrimSpace(payload.CorrelationID) == "" {
			http.Error(response, "invalid facility condition switch", http.StatusBadRequest)
			return
		}
		before := facilityDiagnosticState.snapshot().Facility.Revision
		if payload.ExpectedFacilityRevision != before {
			http.Error(response, "stale facility revision", http.StatusConflict)
			return
		}
		result, switchErr := facilityDiagnosticState.setConditionActive(payload.ConditionID, payload.Active)
		if switchErr != nil {
			http.Error(response, switchErr.Error(), http.StatusConflict)
			return
		}
		if err := syncFacilityDiagnostics(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		result.CorrelationID = payload.CorrelationID
		target, _ := facilityDiagnosticState.target()
		if _, err := service.RefreshActiveTerminal(target); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	mux.HandleFunc("GET /__fixture/facility-authoring/overseer", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/facility-authoring/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/facility-authoring/desktop-bindings.js"}}</script>`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("GET /__fixture/facility-authoring/desktop-bindings.js", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJavaScriptContentType)
		_, _ = fmt.Fprint(response, `import * as base from "/__fixture/desktop-bindings.js";
import { authoringOperations } from "/__fixture/authoring-operations.js";
export * from "/__fixture/desktop-bindings.js";

async function fixtureStatus() {
  const response = await fetch("/__fixture/facility-authoring/status");
  if (!response.ok) throw new Error("facility authoring fixture is unavailable");
  return response.json();
}

async function coordinationState() {
  const response = await fetch("/__fixture/facility-authoring/coordination");
  if (!response.ok) throw new Error("facility authoring coordination is unavailable");
  return response.json();
}

// A player command's write reaches the Overseer as the app's session-state
// event does, ahead of the coordination state that carries its feed entries.
let publishedPlayerSession = 0;
async function publishPlayerSession() {
  const response = await fetch("/__fixture/facility-authoring/player-session");
  if (!response.ok) return;
  const published = await response.json();
  if (published.published <= publishedPlayerSession) return;
  publishedPlayerSession = published.published;
  globalThis.__desktopFixture?.emit("session-state", { revision: published.revision, session: published.session });
}

export const Events = {
  On(name, callback) {
    // Journeys still reach every listener through __desktopFixture.emit.
    const release = base.Events.On(name, callback);
    if (name !== "coordination-state") return release;
    let active = true;
    let previous = "";
    const poll = async () => {
      try {
        const state = await coordinationState();
        const encoded = JSON.stringify(state);
        if (!active || encoded === previous) return;
        previous = encoded;
        await publishPlayerSession();
        if (active) callback({ data: state });
      } catch {
        // The next deterministic poll retries while the fixture is active.
      }
    };
    void poll();
    const interval = setInterval(() => { void poll(); }, 25);
    return () => {
      active = false;
      clearInterval(interval);
      release();
    };
  },
};

export async function GetRuntimeStatus() {
  const [status, fixture, coordination] = await Promise.all([
    base.GetRuntimeStatus(), fixtureStatus(), coordinationState(),
  ]);
  return { ...status, savedRevision: fixture.sessionRevision, coordinationState: coordination };
}

export async function OpenSession() {
  const response = await fetch("/__fixture/facility-authoring/open-session");
  const opened = response.ok ? await response.json() : null;
  return {
    ok: response.ok,
    error: response.ok ? "" : "facility authoring session is unavailable",
    filePath: "/private/tmp/fallout-facility-authoring.json",
    session: opened?.session ?? null,
    authoringRevision: Number(opened?.authoringRevision ?? 0),
  };
}

async function post(path, payload) {
  const response = await fetch("/__fixture/facility-authoring/" + path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(structuredClone(payload ?? {})),
  });
  if (!response.ok) throw new Error("facility authoring " + path + " failed");
  return response.json();
}

export const { SaveAuthoring, ResetScene, DescribePresentation } = authoringOperations("/__fixture/facility-authoring");
// CheckSession is tracked, so a journey can hold a check in flight.
export const CheckSession = () => globalThis.__desktopFixture.track("CheckSession", [], async () => {
  const response = await fetch("/__fixture/facility-authoring/check-session");
  if (!response.ok) throw new Error("facility authoring check is unavailable");
  return response.json();
});
// InspectFacilityDependencies is tracked, so a journey can hold a report
// while a Claude step's event reaches the page first.
export const InspectFacilityDependencies = payload => globalThis.__desktopFixture.track(
  "InspectFacilityDependencies", [payload], ([retained]) => post("inspect", retained));
export const PreviewFacility = payload => post("preview", payload);
export const ResetFacilityDevice = payload => post("reset-device", payload);
export const ApplyFacilityDeviceTransition = payload => post("apply-transition", payload);
export const ForceFacilityDeviceState = payload => post("force-state", payload);
export const SetFacilityConditionActive = payload => post("set-condition-active", payload);
`)
	})
	mux.HandleFunc("POST /__fixture/facility-authoring/reset", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			Scenario string `json:"scenario"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility authoring reset", http.StatusBadRequest)
			return
		}
		if err := facilityAuthoringState.reset(payload.Scenario); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/facility-authoring/status", func(response http.ResponseWriter, _ *http.Request) {
		opened := facilityAuthoringState.opened()
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(map[string]uint64{
			"sessionRevision": opened.SessionRevision, "authoringRevision": opened.AuthoringRevision,
		})
	})
	mux.HandleFunc("GET /__fixture/facility-authoring/open-session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.opened())
	})
	mux.HandleFunc("GET /__fixture/facility-authoring/session", func(response http.ResponseWriter, _ *http.Request) {
		session, _ := facilityAuthoringState.sessionSnapshot()
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(session)
	})
	mux.HandleFunc("GET /__fixture/facility-authoring/state", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.snapshot())
	})
	mux.HandleFunc("POST /__fixture/facility-authoring/inspect", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureFacilityInspectionRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility dependency inspection", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.inspect(payload))
	})
	// save seeds the session for a journey; the Overseer saves through
	// save-authoring.
	mux.HandleFunc("POST /__fixture/facility-authoring/save", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureFacilityAuthoringRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility authoring seed", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.seed(payload))
	})
	mux.HandleFunc("POST /__fixture/facility-authoring/save-authoring", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureAuthoringSaveRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility authoring save", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.saveAuthoring(payload))
	})
	// agent-save saves a Claude step as the agent port does and returns the
	// attributed session-state event for the journey to emit.
	mux.HandleFunc("POST /__fixture/facility-authoring/agent-save", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureAgentSaveRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, fixtureInvalidAgentSave, http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.agentSave(payload))
	})
	// check-session is the Overseer's CheckSession: the session check of the
	// canonical session with the demo roster loaded.
	mux.HandleFunc("GET /__fixture/facility-authoring/check-session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.checkSession(demoRoster))
	})
	// agent-open opens a session as Claude's open_session does and returns
	// the session-state event that announces it, for the journey to emit.
	mux.HandleFunc("POST /__fixture/facility-authoring/agent-open", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureAgentOpenRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid agent session open", http.StatusBadRequest)
			return
		}
		event, err := facilityAuthoringState.agentOpen(payload)
		if err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(event)
	})
	// agent-link links a player configuration as Claude's open_player_config
	// does and returns the session-state event that announces the link, for
	// the journey to emit.
	mux.HandleFunc("POST /__fixture/facility-authoring/agent-link", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureAgentLinkRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid agent player config link", http.StatusBadRequest)
			return
		}
		event, err := facilityAuthoringState.agentLink(payload)
		if errors.Is(err, errFixtureLinkStale) {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(event)
	})
	mux.HandleFunc("POST /__fixture/facility-authoring/describe", func(response http.ResponseWriter, request *http.Request) {
		var payload fixturePresentationRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility presentation request", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.describe(payload))
	})
	mux.HandleFunc("POST /__fixture/facility-authoring/next-operation", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			Failure string `json:"failure"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid next facility operation", http.StatusBadRequest)
			return
		}
		facilityAuthoringState.nextOperationFailure(payload.Failure)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/facility-authoring/preview", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureFacilityPreviewRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility preview", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.preview(liveService, payload))
	})
	mux.HandleFunc("POST /__fixture/facility-authoring/reset-device", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureFacilityDeviceResetRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility device reset", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.resetDevice(payload))
	})
	mux.HandleFunc("POST /__fixture/facility-authoring/reset-scene", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureSceneResetRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid scene reset", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.resetScene(payload))
	})
	mux.HandleFunc("POST /__fixture/facility-authoring/apply-transition", serveFixtureJSON(
		"invalid facility device transition",
		func(_ context.Context, payload fixtureFacilityTransitionRequest) any {
			return facilityAuthoringState.applyTransition(payload, domain.FacilityChangeActorOverseer)
		},
	))
	// agent-transition runs a device transition as Claude's confirmed
	// perform_live_action does: the Overseer's play change, with its feed
	// entry attributed to the agent.
	mux.HandleFunc("POST /__fixture/facility-authoring/agent-transition", serveFixtureJSON(
		"invalid agent device transition",
		func(_ context.Context, payload fixtureFacilityTransitionRequest) any {
			return facilityAuthoringState.applyTransition(payload, domain.FacilityChangeActorAgent)
		},
	))
	mux.HandleFunc("POST /__fixture/facility-authoring/force-state", serveFixtureJSON(
		"invalid facility device force",
		func(_ context.Context, payload fixtureFacilityForceRequest) any {
			return facilityAuthoringState.forceState(payload)
		},
	))
	mux.HandleFunc("POST /__fixture/facility-authoring/set-condition-active", serveFixtureJSON(
		"invalid facility condition switch",
		func(_ context.Context, payload fixtureFacilityConditionActiveRequest) any {
			return facilityAuthoringState.setConditionActive(payload)
		},
	))
	// player-command stands in for a connected player's facility command and
	// the Overseer's approval or decline, which this fixture has no
	// coordinator for.
	mux.HandleFunc("POST /__fixture/facility-authoring/player-command", func(response http.ResponseWriter, request *http.Request) {
		var payload fixturePlayerCommandRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid player facility command", http.StatusBadRequest)
			return
		}
		result, resolveErr := facilityAuthoringState.resolvePlayerCommand(payload)
		if resolveErr != nil {
			http.Error(response, resolveErr.Error(), http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	// player-entry is a controller opening an entry: a fault that blocks
	// view-entry refuses it and feeds the refusal, as the coordinator does.
	mux.HandleFunc("POST /__fixture/facility-authoring/player-entry", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			TerminalID string `json:"terminalId"`
			EntryID    string `json:"entryId"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid player entry request", http.StatusBadRequest)
			return
		}
		refused, readErr := facilityAuthoringState.readPlayerEntry(payload.TerminalID, payload.EntryID)
		if readErr != nil {
			http.Error(response, readErr.Error(), http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(map[string]bool{"refused": refused})
	})
	mux.HandleFunc("GET /__fixture/facility-authoring/player-session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.playerSession())
	})
	mux.HandleFunc("GET /__fixture/facility-authoring/coordination", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityAuthoringState.coordination())
	})

	mux.HandleFunc("GET /__fixture/facility-player-state/overseer", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/facility-player-state/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/facility-player-state/desktop-bindings.js"}}</script>`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/facility-diagnostics/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("GET /__fixture/facility-player-state/desktop-bindings.js", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJavaScriptContentType)
		_, _ = fmt.Fprint(response, `import * as base from "/__fixture/desktop-bindings.js";
import { authoringOperations } from "/__fixture/authoring-operations.js";
export * from "/__fixture/desktop-bindings.js";

export const { SaveAuthoring, ResetScene, DescribePresentation } = authoringOperations("/__fixture/facility-player-state");

async function coordinationState() {
  const response = await fetch("/__fixture/facility-player-state/coordination");
  if (!response.ok) throw new Error("facility coordination fixture is unavailable");
  return response.json();
}

export const Events = {
  On(name, callback) {
    if (name !== "coordination-state") return base.Events.On(name, callback);
    let active = true;
    let previous = "";
    const poll = async () => {
      try {
        const state = await coordinationState();
        const encoded = JSON.stringify(state);
        if (!active || encoded === previous) return;
        previous = encoded;
        callback({ data: state });
      } catch {
        // The next deterministic poll retries while the fixture is active.
      }
    };
    void poll();
    const interval = setInterval(() => { void poll(); }, 25);
    return () => {
      active = false;
      clearInterval(interval);
    };
  },
};

export async function GetRuntimeStatus() {
  const status = await base.GetRuntimeStatus();
  return { ...status, coordinationState: await coordinationState() };
}

export async function OpenSession() {
  const response = await fetch("/__fixture/facility-player-state/open-session");
  const opened = response.ok ? await response.json() : null;
  return {
    ok: response.ok,
    error: response.ok ? "" : "facility session fixture is unavailable",
    filePath: "/private/tmp/fallout-facility-player-state.json",
    session: opened?.session ?? null,
    authoringRevision: Number(opened?.authoringRevision ?? 0),
  };
}

export async function ResolveCommandExecution(payload) {
  const response = await fetch("/__fixture/facility-player-state/resolve", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload ?? {}),
  });
  const result = await response.json();
  // A durable command result reaches the Overseer as the app's
  // session-state event does.
  if (result?.ok) {
    const opened = await (await fetch("/__fixture/facility-player-state/open-session")).json();
    globalThis.__desktopFixture?.emit("session-state", {
      revision: opened.sessionRevision,
      session: structuredClone(opened.session),
    });
  }
  return result;
}

// Play changes run through the fixture's real coordinator, so they withdraw
// a pending request and feed the device feed as the app does.
async function playChange(path, payload) {
  const response = await fetch("/__fixture/facility-player-state/" + path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(structuredClone(payload ?? {})),
  });
  if (!response.ok) throw new Error("facility play change " + path + " failed");
  const result = await response.json();
  if (result?.ok && result.changed) {
    globalThis.__desktopFixture?.emit("session-state", {
      revision: result.sessionRevision,
      session: structuredClone(result.session),
    });
  }
  return result;
}

export const ApplyFacilityDeviceTransition = payload => playChange("apply-transition", payload);
export const ForceFacilityDeviceState = payload => playChange("force-state", payload);
export const SetFacilityConditionActive = payload => playChange("set-condition-active", payload);
`)
	})
	mux.HandleFunc("POST /__fixture/facility-player-state/reset", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			Scenario string `json:"scenario"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility player-state reset", http.StatusBadRequest)
			return
		}
		if err := facilityPlayerState.reset(payload.Scenario); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		// The shared projection's facility is projected by the fixture
		// lifecycle and is not one the coordinator installs, so authoring
		// saves and scene resets go through the coordinator only in the
		// other scenarios.
		if facilityPlayerState.projectionFacility() == nil {
			if _, err := service.ReplaceFacility(facilityPlayerState.canonicalFacility()); err != nil {
				http.Error(response, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if err := leaveFacilityDiagnostics(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		approvalStore.reset()
		fixtureHackRandom.reset()
		presentationGate.reset()
		if err := edge.reset(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := service.EndBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		if _, err := service.StartBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		target, ok := facilityPlayerState.target(fixtureFacilityTerminalID)
		if !ok {
			http.Error(response, "shared facility security terminal is missing", http.StatusInternalServerError)
			return
		}
		if _, err := service.RequestTerminalActivation(target); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/facility-player-state/session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityPlayerState.opened().Session)
	})
	mux.HandleFunc("GET /__fixture/facility-player-state/open-session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityPlayerState.opened())
	})
	mux.HandleFunc("POST /__fixture/facility-player-state/save-authoring", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureAuthoringSaveRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid shared facility authoring save", http.StatusBadRequest)
			return
		}
		result := domain.FacilityOperationResult{
			CorrelationID: payload.CorrelationID, Failure: domain.FacilityFailureInvalidConfiguration,
			Issues: []domain.FacilityIssue{fixtureAuthoringIssue("session", "")},
		}
		if payload.Session != nil {
			_, operation, _ := service.SaveAuthoring(request.Context(), control.AuthoringSaveRequest{
				Candidate: *payload.Session, ExpectedAuthoringRevision: payload.ExpectedAuthoringRevision,
				CorrelationID: payload.CorrelationID,
			})
			result = *operation
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	// agent-save saves a Claude step as the agent port does: through the
	// coordinator, which refreshes every broadcast terminal, so connected
	// players see the step at once. It returns the attributed session-state
	// event for the journey to emit to the Overseer.
	mux.HandleFunc("POST /__fixture/facility-player-state/agent-save", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureAgentSaveRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil || payload.Session == nil {
			http.Error(response, fixtureInvalidAgentSave, http.StatusBadRequest)
			return
		}
		_, operation, _ := service.SaveAuthoring(request.Context(), control.AuthoringSaveRequest{
			Candidate: *payload.Session, ExpectedAuthoringRevision: payload.ExpectedAuthoringRevision,
			CorrelationID: fixtureAgentSaveCorrelationID,
		})
		saved := fixtureAgentSaveResult{Result: *operation}
		if operation.OK && operation.Changed && operation.Session != nil {
			session := domain.CloneSession(*operation.Session)
			saved.Event = &fixtureAgentSessionEvent{
				Revision: operation.SessionRevision, Session: &session,
				AuthoringChange: fixtureAuthoringChange{
					Actor: "agent", Label: payload.Label,
					PreviousAuthoringRevision: payload.ExpectedAuthoringRevision, AuthoringRevision: operation.AuthoringRevision,
				},
			}
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(saved)
	})
	mux.HandleFunc("POST /__fixture/facility-player-state/reset-scene", func(response http.ResponseWriter, request *http.Request) {
		var payload fixtureSceneResetRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid shared facility scene reset", http.StatusBadRequest)
			return
		}
		_, operation, _ := service.ResetScene(request.Context(), payload.control())
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(operation)
	})
	mux.HandleFunc("POST /__fixture/facility-player-state/apply-transition", serveFixtureJSON(
		"invalid shared facility device transition",
		func(ctx context.Context, payload fixtureFacilityTransitionRequest) any {
			_, operation, _ := service.ApplyFacilityDeviceTransition(ctx, payload.control())
			return facilityPlayerState.withStaleSession(operation)
		},
	))
	mux.HandleFunc("POST /__fixture/facility-player-state/force-state", serveFixtureJSON(
		"invalid shared facility device force",
		func(ctx context.Context, payload fixtureFacilityForceRequest) any {
			_, operation, _ := service.ForceFacilityDeviceState(ctx, payload.control())
			return facilityPlayerState.withStaleSession(operation)
		},
	))
	mux.HandleFunc("POST /__fixture/facility-player-state/set-condition-active", serveFixtureJSON(
		"invalid shared facility condition switch",
		func(ctx context.Context, payload fixtureFacilityConditionActiveRequest) any {
			_, operation, _ := service.SetFacilityConditionActive(ctx, payload.control())
			return facilityPlayerState.withStaleSession(operation)
		},
	))
	mux.HandleFunc("POST /__fixture/facility-player-state/describe", func(response http.ResponseWriter, request *http.Request) {
		var payload fixturePresentationRequest
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid shared facility presentation request", http.StatusBadRequest)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityPlayerState.describe(payload))
	})
	mux.HandleFunc("GET /__fixture/facility-player-state/coordination", func(response http.ResponseWriter, _ *http.Request) {
		state, stateErr := facilityPlayerCoordinationState(service)
		if stateErr != nil {
			http.Error(response, stateErr.Error(), http.StatusInternalServerError)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(state)
	})
	mux.HandleFunc("GET /__fixture/facility-player-state/state", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityPlayerState.snapshot())
	})
	mux.HandleFunc("POST /__fixture/facility-player-state/resolve", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			RequestID string                          `json:"requestId"`
			Decision  domain.CommandExecutionDecision `json:"decision"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil ||
			(payload.Decision != domain.CommandExecutionApprove && payload.Decision != domain.CommandExecutionReject) {
			http.Error(response, "invalid facility command decision", http.StatusBadRequest)
			return
		}
		coordination, facilityResult, ok, resolveErr := resolveFacilityPlayerCommand(
			request.Context(), service, facilityPlayerState, payload.RequestID, payload.Decision,
		)
		result := map[string]any{
			"ok": ok, "state": coordination, "facilityResult": facilityResult,
		}
		if resolveErr != nil {
			result["error"] = "facility command decision failed"
		} else if !ok {
			result["error"] = "facility command could not change shared state"
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	mux.HandleFunc("POST /__fixture/facility-player-state/repeat-current-decision", func(response http.ResponseWriter, request *http.Request) {
		if pending := service.Snapshot().PendingCommandExecution; pending != nil {
			facilityPlayerState.scenarioForAttempt(pending.RequestID)
			result := map[string]any{
				"ok": false, "state": service.Snapshot(),
				"facilityResult": facilityPlayerState.recordDuplicate(pending.RequestID),
				"error":          "facility command decision failed",
			}
			response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
			_ = json.NewEncoder(response).Encode(result)
			return
		}
		coordination, facilityResult, ok, resolveErr := resolveFacilityPlayerCommand(
			request.Context(), service, facilityPlayerState, "", domain.CommandExecutionApprove,
		)
		result := map[string]any{
			"ok": ok, "state": coordination, "facilityResult": facilityResult,
		}
		if resolveErr != nil {
			result["error"] = "facility command decision failed"
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(result)
	})
	mux.HandleFunc("POST /__fixture/facility-player-state/activate-terminal", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			TerminalID string `json:"terminalId"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid shared facility terminal activation", http.StatusBadRequest)
			return
		}
		target, ok := facilityPlayerState.target(payload.TerminalID)
		if !ok {
			http.Error(response, "unknown shared facility terminal", http.StatusBadRequest)
			return
		}
		facilityPlayerState.resetNavigation(payload.TerminalID)
		if _, err := service.RequestTerminalActivation(target); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/facility-player-state/apply-projection-transition", func(response http.ResponseWriter, _ *http.Request) {
		if err := facilityPlayerState.applyProjectionTransition(); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		coordination := service.Snapshot()
		if coordination.Broadcast == nil || coordination.Broadcast.ActiveTerminalID == nil {
			http.Error(response, "shared facility terminal is not active", http.StatusConflict)
			return
		}
		target, ok := facilityPlayerState.target(*coordination.Broadcast.ActiveTerminalID)
		if !ok {
			http.Error(response, "active shared facility terminal is unknown", http.StatusConflict)
			return
		}
		if _, err := service.RefreshActiveTerminal(target); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/facility-player-state/move-terminal", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			TerminalID string `json:"terminalId"`
			GroupID    string `json:"groupId"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid shared facility group move", http.StatusBadRequest)
			return
		}
		if err := facilityPlayerState.moveTerminal(payload.TerminalID, payload.GroupID); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		coordination := service.Snapshot()
		if coordination.Broadcast != nil && coordination.Broadcast.ActiveTerminalID != nil {
			target, ok := facilityPlayerState.target(*coordination.Broadcast.ActiveTerminalID)
			if !ok {
				http.Error(response, "active shared facility terminal is unknown", http.StatusConflict)
				return
			}
			if _, err := service.RefreshActiveTerminal(target); err != nil {
				http.Error(response, err.Error(), http.StatusConflict)
				return
			}
		}
		response.WriteHeader(http.StatusNoContent)
	})

	installFacilityLifecycle := func(action string, restartBroadcast bool) error {
		loaded := facilityLifecycleState.loadedSession()
		navigationCatalog.replace(loaded)
		pendingInvalidated := service.Snapshot().PendingCommandExecution != nil
		if restartBroadcast {
			if _, err := service.EndBroadcast(); err != nil {
				return err
			}
		}
		if _, err := service.ReplaceFacility(loaded.Facility); err != nil {
			return err
		}
		facilityLifecycleState.recordHydration(action, pendingInvalidated)
		if !restartBroadcast {
			return nil
		}
		if _, err := service.StartBroadcast(); err != nil {
			return err
		}
		return activateLifecycleTerminal(service, fixtureTarget(loaded.Terminals[0]))
	}
	mux.HandleFunc("GET /__fixture/facility-lifecycle/overseer", func(response http.ResponseWriter, _ *http.Request) {
		raw, readErr := os.ReadFile(filepath.Clean("../../frontend/overseer/src/index.html"))
		if readErr != nil {
			http.Error(response, "fixture overseer page is unavailable", http.StatusInternalServerError)
			return
		}
		page := strings.Replace(string(raw), `<head>`, `<head>
<script type="importmap">{"imports":{"@wailsio/runtime":"/__fixture/facility-lifecycle/desktop-bindings.js","/bindings/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js":"/__fixture/facility-lifecycle/desktop-bindings.js"}}</script>`, 1)
		page = strings.ReplaceAll(page, `./overseer.css`, `/__fixture/overseer.css`)
		page = strings.ReplaceAll(page, `./overseer.js`, `/__fixture/overseer.js`)
		page = strings.ReplaceAll(page, `./desktop-api.js`, `/__fixture/desktop-api.js`)
		response.Header().Set(fixtureContentTypeHeader, fixtureHTMLContentType)
		_, _ = response.Write([]byte(page))
	})
	mux.HandleFunc("GET /__fixture/facility-lifecycle/desktop-bindings.js", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJavaScriptContentType)
		_, _ = fmt.Fprint(response, `import * as base from "/__fixture/desktop-bindings.js";
export * from "/__fixture/desktop-bindings.js";

async function coordinationState() {
  const response = await fetch("/__fixture/facility-lifecycle/coordination");
  if (!response.ok) throw new Error("facility lifecycle coordination fixture is unavailable");
  return response.json();
}

export const Events = {
  On(name, callback) {
    if (name !== "coordination-state") return base.Events.On(name, callback);
    let active = true;
    let previous = "";
    const poll = async () => {
      try {
        const state = await coordinationState();
        const encoded = JSON.stringify(state);
        if (!active || encoded === previous) return;
        previous = encoded;
        callback({ data: state });
      } catch {
        // The next deterministic poll retries while the fixture is active.
      }
    };
    void poll();
    const interval = setInterval(() => { void poll(); }, 25);
    return () => {
      active = false;
      clearInterval(interval);
    };
  },
};

export async function GetRuntimeStatus() {
  const status = await base.GetRuntimeStatus();
  return { ...status, coordinationState: await coordinationState() };
}

export async function OpenSession() {
  const response = await fetch("/__fixture/facility-lifecycle/session");
  return {
    ok: response.ok,
    error: response.ok ? "" : "facility lifecycle session fixture is unavailable",
    filePath: "/private/tmp/fallout-facility-lifecycle.json",
    session: response.ok ? await response.json() : null,
  };
}
`)
	})
	mux.HandleFunc("POST /__fixture/facility-lifecycle/reset", func(response http.ResponseWriter, request *http.Request) {
		var payload struct {
			Scenario string `json:"scenario"`
		}
		decoder := json.NewDecoder(request.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&payload); err != nil {
			http.Error(response, "invalid facility lifecycle reset", http.StatusBadRequest)
			return
		}
		if err := facilityLifecycleState.reset(payload.Scenario); err != nil {
			http.Error(response, err.Error(), http.StatusBadRequest)
			return
		}
		if err := facilityPlayerState.reset("ready"); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := leaveFacilityDiagnostics(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		approvalStore.reset()
		fixtureHackRandom.reset()
		presentationGate.reset()
		if err := edge.reset(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		if err := installFacilityLifecycle("", true); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/facility-lifecycle/session", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityLifecycleState.loadedSession())
	})
	mux.HandleFunc("GET /__fixture/facility-lifecycle/coordination", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(service.Snapshot())
	})
	mux.HandleFunc("GET /__fixture/facility-lifecycle/state", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(facilityLifecycleState.snapshot(service))
	})
	mux.HandleFunc("POST /__fixture/facility-lifecycle/stop-start-broadcast", func(response http.ResponseWriter, _ *http.Request) {
		if err := installFacilityLifecycle("", true); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/facility-lifecycle/reload-session", func(response http.ResponseWriter, _ *http.Request) {
		if err := installFacilityLifecycle("", false); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	for _, action := range []string{"restart-process", "self-update-handoff"} {
		mux.HandleFunc("POST /__fixture/facility-lifecycle/"+action, func(response http.ResponseWriter, _ *http.Request) {
			if err := installFacilityLifecycle(action, true); err != nil {
				http.Error(response, err.Error(), http.StatusInternalServerError)
				return
			}
			response.WriteHeader(http.StatusNoContent)
		})
	}
	mux.HandleFunc("GET /__fixture/overseer.css", func(response http.ResponseWriter, request *http.Request) {
		http.ServeFile(response, request, "../../frontend/overseer/src/overseer.css")
	})
	mux.HandleFunc("GET /__fixture/overseer.js", func(response http.ResponseWriter, request *http.Request) {
		http.ServeFile(response, request, "../../frontend/overseer/src/overseer.js")
	})
	mux.HandleFunc("GET /__fixture/desktop-api.js", func(response http.ResponseWriter, request *http.Request) {
		http.ServeFile(response, request, "../../frontend/overseer/src/desktop-api.js")
	})
	mux.HandleFunc("GET /__fixture/desktop-bindings.js", func(response http.ResponseWriter, request *http.Request) {
		http.ServeFile(response, request, "fixtures/desktop-bindings.js")
	})
	mux.HandleFunc("GET /__fixture/authoring-operations.js", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJavaScriptContentType)
		_, _ = fmt.Fprint(response, fixtureAuthoringOperationsScript)
	})
	mux.HandleFunc("POST /__fixture/reset", func(response http.ResponseWriter, _ *http.Request) {
		if err := leaveFacilityDiagnostics(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		fixtureHackRandom.reset()
		presentationGate.reset()
		if err := edge.reset(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := service.EndBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		if _, err := service.StartBroadcast(); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		if _, err := service.RequestTerminalActivation(fixtureTerminal()); err != nil {
			http.Error(response, err.Error(), http.StatusInternalServerError)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/reassign-controller", func(response http.ResponseWriter, _ *http.Request) {
		state := service.Snapshot()
		var target domain.LogicalSessionID
		for _, session := range state.Sessions {
			if session.Connected && session.Character != nil && session.Role == domain.PlayerRoleObserver {
				target = session.ID
				break
			}
		}
		if target == "" {
			http.Error(response, "connected assigned observer does not exist", http.StatusConflict)
			return
		}
		updated, err := service.SetActiveController(target)
		if err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(map[string]any{
			"controllerSessionId": target,
			"revision":            updated.Revision,
		})
	})
	mux.HandleFunc("POST /__fixture/update", func(response http.ResponseWriter, _ *http.Request) {
		updated := fixtureTerminal()
		updated.Tree.Children = append(updated.Tree.Children, domain.ContentNode{
			ID: "public-update", Type: domain.NodeEntry, Name: "PUBLIC UPDATE", Description: "STREAM UPDATE RECEIVED",
		})
		if _, err := service.RefreshActiveTerminal(updated); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/force-hack", func(response http.ResponseWriter, _ *http.Request) {
		if _, ok := service.ForceHackSuccess(); !ok {
			http.Error(response, "active terminal has no unfinished hack", http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/local/hacking", func(response http.ResponseWriter, _ *http.Request) {
		edge.activateHacking(response)
	})
	mux.HandleFunc("POST /__fixture/local/crt/approve-command", func(response http.ResponseWriter, request *http.Request) {
		pending := service.Snapshot().PendingCommandExecution
		if pending == nil {
			http.Error(response, "CRT command approval is not pending", http.StatusConflict)
			return
		}
		if _, _, _, err := service.ResolveCommandExecution(request.Context(), pending.RequestID, domain.CommandExecutionApprove); err != nil {
			http.Error(response, err.Error(), http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/local/crt/{state}", func(response http.ResponseWriter, request *http.Request) {
		state := request.PathValue("state")
		switch state {
		case "content":
			if _, err := service.RequestTerminalActivation(crtFixtureTerminal()); err != nil {
				http.Error(response, err.Error(), http.StatusConflict)
				return
			}
		case "unchanged":
			target := crtFixtureTerminal()
			if _, err := service.RefreshActiveTerminal(target); err != nil {
				http.Error(response, err.Error(), http.StatusConflict)
				return
			}
		case "replacement":
			target := crtReplacementTerminal()
			if _, err := service.RefreshActiveTerminal(target); err != nil {
				http.Error(response, err.Error(), http.StatusConflict)
				return
			}
		case "display-unstable":
			target := crtFixtureTerminal()
			target.TerminalID = "terminal-crt-display-unstable"
			target.Effects = []domain.TerminalPresentationEffect{domain.TerminalPresentationEffectDisplayUnstable}
			if !activateCRTTerminal(service, response, target) {
				return
			}
		case "display-stable":
			target := crtFixtureTerminal()
			target.TerminalID = "terminal-crt-display-stable"
			if !activateCRTTerminal(service, response, target) {
				return
			}
		case "waiting":
			if _, err := service.RequestTerminalClear(); err != nil {
				http.Error(response, err.Error(), http.StatusConflict)
				return
			}
		case "hacking", "blocked":
			if !activateCRTTerminal(service, response, crtHackingTerminal("a")) {
				return
			}
		case "hacking-unchanged":
			target := crtHackingTerminal("a")
			if _, err := service.RefreshActiveTerminal(target); err != nil {
				http.Error(response, err.Error(), http.StatusConflict)
				return
			}
		case "hacking-replacement":
			if !activateCRTTerminal(service, response, crtHackingTerminal("b")) {
				return
			}
		default:
			http.NotFound(response, request)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/local/crt/hacking-dud/{position}", func(response http.ResponseWriter, request *http.Request) {
		if !fixtureHackRandom.forceDudRemoval(request.PathValue("position")) {
			http.NotFound(response, request)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/local/disconnect", func(response http.ResponseWriter, _ *http.Request) {
		connectPlayer.CloseSubscriptions()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/presentation-uplinks/close", func(response http.ResponseWriter, _ *http.Request) {
		presentationHub.CloseUplinks(errors.New("fixture presentation uplinks closed"))
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/public-access/failure/", func(response http.ResponseWriter, request *http.Request) {
		kind := strings.TrimPrefix(request.URL.Path, "/__fixture/public-access/failure/")
		snapshot, ok := edge.publicFailure(kind)
		if !ok || strings.Contains(kind, "/") {
			http.NotFound(response, request)
			return
		}
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(snapshot)
	})
	mux.HandleFunc("POST /__fixture/public-access/recover", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(edge.publicRecovery())
	})
	mux.HandleFunc("GET /__fixture/edge/status", func(response http.ResponseWriter, request *http.Request) {
		response.Header().Set(fixtureContentTypeHeader, fixtureJSONContentType)
		_ = json.NewEncoder(response).Encode(fixtureEdgeStatus{
			AuthBoundary: "application-ingress", Upstream: "http://" + fixtureAddress,
			Active: edge.active.Load(), AuthorizationForwarded: request.Header.Get("Authorization") != "",
			PublicURL: edge.publicURL,
		})
	})
	mux.HandleFunc("POST /__fixture/edge/update", func(response http.ResponseWriter, _ *http.Request) {
		edge.update(response)
	})
	mux.HandleFunc("POST /__fixture/edge/hacking", func(response http.ResponseWriter, _ *http.Request) {
		edge.activateHacking(response)
	})
	mux.HandleFunc("POST /__fixture/edge/disconnect", func(response http.ResponseWriter, _ *http.Request) {
		edge.connect.CloseSubscriptions()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/edge/presentation-gate/arm", func(response http.ResponseWriter, _ *http.Request) {
		presentationGate.arm()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/edge/presentation-gate/arm-unary", func(response http.ResponseWriter, _ *http.Request) {
		presentationGate.armUnary()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /__fixture/edge/presentation-gate/blocked", func(response http.ResponseWriter, _ *http.Request) {
		if !presentationGate.isBlocked() {
			response.WriteHeader(http.StatusConflict)
			return
		}
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/edge/presentation-gate/release", func(response http.ResponseWriter, _ *http.Request) {
		presentationGate.release()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/edge/presentation-gate/cancel-uplinks", func(response http.ResponseWriter, _ *http.Request) {
		edge.hub.CloseUplinks(errors.New("fixture presentation uplinks rotated"))
		presentationGate.cancelAfter(2 * time.Second)
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /__fixture/edge/disable", func(response http.ResponseWriter, _ *http.Request) {
		edge.ingress.Deny()
		edge.active.Store(false)
		edge.connect.CloseSubscriptions()
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/__fixture/protected/", func(response http.ResponseWriter, request *http.Request) {
		username, password, ok := request.BasicAuth()
		if !ok || username != fixtureEdgeUsername || password != fixtureEdgePassword {
			response.Header().Set("WWW-Authenticate", `Basic realm="Fallout Terminal Players"`)
			http.Error(response, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		forwarded := request.Clone(request.Context())
		forwarded.URL.Path = "/" + strings.TrimPrefix(request.URL.Path, "/__fixture/protected/")
		applicationHandler.ServeHTTP(response, forwarded)
	})
	mux.Handle("/", applicationHandler)

	listener, err := net.Listen("tcp4", fixtureAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", fixtureAddress, err)
	}
	ingress, err := tunnel.NewPublicIngressFactory().Start(ctx, "http://"+fixtureAddress)
	if err != nil {
		_ = listener.Close()
		return fmt.Errorf("start fixture public ingress: %w", err)
	}
	edge.ingress = ingress
	publicTLS := httptest.NewUnstartedServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if !edge.active.Load() {
			http.NotFound(response, request)
			return
		}
		username, password, ok := request.BasicAuth()
		if !ok || username != fixtureEdgeUsername || password != fixtureEdgePassword {
			response.Header().Set("WWW-Authenticate", `Basic realm="Fallout Terminal Players"`)
			http.Error(response, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
			return
		}
		forwarded := request.Clone(request.Context())
		forwarded.Header.Del("Authorization")
		forwarded.Header.Del("Proxy-Authorization")
		mux.ServeHTTP(response, forwarded)
	}))
	publicTLS.EnableHTTP2 = true
	publicTLS.StartTLS()
	edge.publicURL = publicTLS.URL
	if err := edge.reset(); err != nil {
		publicTLS.Close()
		_ = ingress.Close(ctx)
		_ = listener.Close()
		return fmt.Errorf("activate fixture public ingress: %w", err)
	}
	fixtureProtocols := new(http.Protocols)
	fixtureProtocols.SetHTTP1(true)
	fixtureProtocols.SetUnencryptedHTTP2(true)
	httpServer := &http.Server{Handler: mux, Protocols: fixtureProtocols}
	serveErrors := make(chan error, 1)
	go func() {
		serveErrors <- httpServer.Serve(listener)
	}()

	select {
	case <-ctx.Done():
	case err := <-serveErrors:
		if err != nil && err != http.ErrServerClosed {
			return err
		}
		return nil
	}

	shutdownDeadline, stopShutdownDeadline := context.WithTimeoutCause(context.WithoutCancel(ctx), 3*time.Second, errors.New("fixture shutdown timed out"))
	shutdownContext, cancelShutdown := context.WithCancelCause(shutdownDeadline)
	defer func() {
		cancelShutdown(errors.New("fixture shutdown complete"))
		stopShutdownDeadline()
	}()
	ingress.Deny()
	publicTLS.Close()
	return errors.Join(ingress.Close(shutdownContext), httpServer.Shutdown(shutdownContext))
}

func fixtureTerminal() domain.TerminalTarget {
	return domain.TerminalTarget{
		TerminalID: "terminal-1", TerminalName: "Overseer", HackLevel: 0, IntroText: "WELCOME",
		Tree: domain.ContentNode{
			ID: "root", Type: domain.NodeFolder, Name: "ROOT",
			Children: []domain.ContentNode{
				{ID: "docs", Type: domain.NodeFolder, Name: "DOCS", Children: []domain.ContentNode{
					{ID: "report", Type: domain.NodeEntry, Name: "REPORT", Description: "SYSTEM NOMINAL"},
				}},
				{ID: "status", Type: domain.NodeEntry, Name: "STATUS", Description: "ALL SYSTEMS OPERATIONAL"},
			},
		},
	}
}

func facilityPlayerTarget(states map[string]domain.CommandExecutionState) domain.TerminalTarget {
	locked := domain.FacilityStateEquality{DeviceID: fixtureFacilityDoorID, StateID: "locked"}
	return domain.TerminalTarget{
		TerminalID:   fixtureFacilityTerminalID,
		TerminalName: "Security control",
		HackLevel:    0,
		IntroText:    "SECURITY CONTROL // FACILITY NETWORK",
		Tree: domain.ContentNode{
			ID: "root", Type: domain.NodeFolder, Name: "ROOT",
			Children: []domain.ContentNode{{
				ID: fixtureFacilityCommandID, Type: domain.NodeCommand,
				Name: "OPEN SECURITY DOOR", Text: "Security door and alarm updated.",
				FacilityNameVariants: []domain.FacilityTextVariant{{
					When: domain.FacilityStateEquality{DeviceID: fixtureFacilityDoorID, StateID: "open"},
					Text: "SECURITY DOOR OPEN",
				}},
				AvailableWhen: &locked,
				StateChange: &domain.StateChangeConfig{
					CompletedName:    "SECURITY DOOR OPEN",
					ConfirmationText: "Authorize the security-sector world action?",
					FacilityAction: &domain.FacilityActionConfig{Transitions: &domain.FacilityTransitionList{
						Transitions: []domain.FacilityTransitionRequest{
							{DeviceID: fixtureFacilityDoorID, TransitionID: "open"},
							{DeviceID: fixtureFacilityAlarmID, TransitionID: "silence"},
						},
					}},
				},
			}},
		},
		CommandStates: cloneFixtureCommandStates(states),
	}
}

func facilityPlayerSession(states map[string]domain.CommandExecutionState) domain.Session {
	target := facilityPlayerTarget(states)
	return domain.Session{
		Version: 1,
		Name:    "Facility player-state fixture",
		Terminals: []domain.Terminal{{
			ID: target.TerminalID, Name: target.TerminalName, HackLevel: target.HackLevel,
			IntroText: target.IntroText, Root: target.Tree, CommandStates: target.CommandStates,
		}},
		Facility: &domain.Facility{
			Devices: []domain.FacilityDevice{
				{
					ID: fixtureFacilityDoorID, Name: "Security sector door", Kind: domain.FacilityDeviceKindDoor,
					InitialStateID: "locked", CurrentStateID: "locked",
					States: []domain.FacilityDeviceState{{ID: "locked", Name: "Locked"}, {ID: "open", Name: "Open"}},
					Transitions: []domain.FacilityDeviceTransition{{
						ID: "open", Name: "Open", SourceStateID: "locked", DestinationStateID: "open",
						ConditionEffects: []domain.FacilityConditionEffect{{ConditionID: fixtureFacilityCondition, Active: false}},
						Recovery:         true,
					}},
				},
				{
					ID: fixtureFacilityAlarmID, Name: "Security alarm", Kind: domain.FacilityDeviceKindAlarm,
					InitialStateID: "armed", CurrentStateID: "armed",
					States: []domain.FacilityDeviceState{{ID: "armed", Name: "Armed"}, {ID: "silent", Name: "Silent"}},
					Transitions: []domain.FacilityDeviceTransition{{
						ID: "silence", Name: "Silence", SourceStateID: "armed", DestinationStateID: "silent",
					}},
				},
			},
			Conditions: []domain.DiagnosticCondition{{
				ID: fixtureFacilityCondition, Name: "Security authorization corrupted",
				Category:      domain.DiagnosticConditionCategoryAuthorizationCorrupted,
				Device:        &domain.DiagnosticDeviceScope{DeviceID: fixtureFacilityDoorID},
				InitialActive: true, CurrentActive: true,
				Effects: []domain.DiagnosticEffect{{
					CapabilityBlock: &domain.CapabilityBlockEffect{Capability: domain.FacilityCapabilityHack},
				}},
				Recovery: []domain.DiagnosticRecoveryReference{{
					Transition: &domain.FacilityTransitionRequest{DeviceID: fixtureFacilityDoorID, TransitionID: "open"},
				}},
			}},
			RecoveryPrograms: []domain.RecoveryProgram{},
		},
	}
}

func facilityProjectionSession() domain.Session {
	equality := func(deviceID, stateID string) domain.FacilityStateEquality {
		return domain.FacilityStateEquality{DeviceID: deviceID, StateID: stateID}
	}
	variant := func(deviceID, stateID, text string) domain.FacilityTextVariant {
		return domain.FacilityTextVariant{When: equality(deviceID, stateID), Text: text}
	}
	entry := func(id, name string, blocks ...domain.EntryContentBlock) domain.ContentNode {
		return domain.ContentNode{ID: id, Type: domain.NodeEntry, Name: name, Blocks: blocks}
	}
	terminal := func(id, name string, children ...domain.ContentNode) domain.Terminal {
		return domain.Terminal{
			ID: id, Name: name, IntroText: strings.ToUpper(name) + " // FACILITY NETWORK",
			Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: children},
		}
	}

	security := terminal(fixtureFacilityTerminalID, "Security control",
		func() domain.ContentNode {
			node := entry("entry-security-status", "FACILITY STATUS",
				domain.EntryContentBlock{
					ID: "block-security-power", InitialText: "PRIMARY POWER: OFFLINE",
					FacilityTextVariants: []domain.FacilityTextVariant{variant(fixtureFacilityPowerID, "online", "PRIMARY POWER: ONLINE")},
				},
				domain.EntryContentBlock{
					ID: "block-security-door", InitialText: "SECURITY DOOR: LOCKED",
					FacilityTextVariants: []domain.FacilityTextVariant{variant(fixtureFacilityDoorID, "open", "SECURITY DOOR: OPEN")},
				},
			)
			node.FacilityNameVariants = []domain.FacilityTextVariant{variant(fixtureFacilityDoorID, "open", "FACILITY STATUS // ACCESS OPEN")}
			return node
		}(),
		domain.ContentNode{
			ID: fixtureFacilityCommandID, Type: domain.NodeCommand, Name: "OPEN SECURITY DOOR",
			Text:          "Security door and alarm updated.",
			AvailableWhen: new(equality(fixtureFacilityPowerID, "online")),
			StateChange: &domain.StateChangeConfig{
				CompletedName: "SECURITY DOOR OPEN", ConfirmationText: "Authorize the security-sector world action?",
				EntryContentChange: &domain.EntryContentChange{
					BlockID: "block-security-door", CompletedText: "SECURITY DOOR: LEGACY COMMAND COMPLETE",
				},
				FacilityAction: &domain.FacilityActionConfig{Transitions: &domain.FacilityTransitionList{
					Transitions: []domain.FacilityTransitionRequest{
						{DeviceID: fixtureFacilityDoorID, TransitionID: "open"},
						{DeviceID: fixtureFacilityAlarmID, TransitionID: "silence"},
					},
				}},
			},
		},
		domain.ContentNode{
			ID: "folder-restricted-archive", Type: domain.NodeFolder, Name: "RESTRICTED ARCHIVE",
			VisibleWhen: new(equality(fixtureFacilityDoorID, "open")),
			Children: []domain.ContentNode{{
				ID: "entry-security-clearance", Type: domain.NodeEntry, Name: "CLEARANCE ACCEPTED",
				Description: "Protected records are now available.",
			}},
		},
	)
	reactor := terminal(fixtureFacilityReactorTerminalID, "Reactor control",
		entry("entry-reactor-status", "REACTOR STATUS",
			domain.EntryContentBlock{
				ID: "block-reactor-power", InitialText: "CONTROL POWER: OFFLINE",
				FacilityTextVariants: []domain.FacilityTextVariant{variant(fixtureFacilityPowerID, "online", "CONTROL POWER: ONLINE")},
			},
			domain.EntryContentBlock{
				ID: "block-reactor-core", InitialText: "REACTOR CORE: OFFLINE",
				FacilityTextVariants: []domain.FacilityTextVariant{variant(fixtureFacilityReactorID, "online", "REACTOR CORE: ONLINE")},
			},
		),
	)
	maintenance := terminal(fixtureFacilityMaintenanceTerminalID, "Maintenance station",
		domain.ContentNode{
			ID: "folder-maintenance-diagnostics", Type: domain.NodeFolder, Name: "DIAGNOSTIC TOOLS",
			Children: []domain.ContentNode{{
				ID: "command-network-recovery", Type: domain.NodeCommand, Name: "RUN NETWORK RECOVERY HOLOTAPE",
				Text: "Network recovery program completed.",
			}},
		},
	)
	network := terminal(fixtureFacilityNetworkTerminalID, "Network operations",
		entry("entry-network-report", "NETWORK STATUS", domain.EntryContentBlock{
			ID: "block-network-status", InitialText: "NETWORK: ISOLATED",
			FacilityTextVariants: []domain.FacilityTextVariant{variant(fixtureFacilityNetworkID, "connected", "NETWORK: CONNECTED")},
		}),
	)
	archive := terminal(fixtureFacilityArchiveTerminalID, "Records archive",
		entry("entry-archive-record", "RECORD 04-B", domain.EntryContentBlock{
			ID: "block-archive-record", InitialText: "RECORD 04-B // SECTOR 7 CORRIDOR PRESSURE NOMINAL",
		}),
	)

	condition := func(id, name string, category domain.DiagnosticConditionCategory, active bool) domain.DiagnosticCondition {
		return domain.DiagnosticCondition{
			ID: id, Name: name, Category: category, Terminal: &domain.DiagnosticTerminalScope{TerminalID: fixtureFacilityTerminalID},
			InitialActive: active, CurrentActive: active,
		}
	}
	conditions := []domain.DiagnosticCondition{
		condition("condition-security-offline", "Security terminal offline", domain.DiagnosticConditionCategoryOffline, false),
		condition("condition-reactor-unpowered", "Reactor controls unpowered", domain.DiagnosticConditionCategoryUnpowered, false),
		condition("condition-network-isolated", "Operations network isolated", domain.DiagnosticConditionCategoryNetworkIsolated, false),
		condition("condition-archive-damaged", "Archive storage damaged", domain.DiagnosticConditionCategoryStorageDamaged, false),
		condition(fixtureFacilityCondition, "Security authorization corrupted", domain.DiagnosticConditionCategoryAuthorizationCorrupted, true),
		condition("condition-reactor-display", "Reactor display unstable", domain.DiagnosticConditionCategoryDisplayUnstable, false),
		condition("condition-cooling-contamination", "Cooling loop contamination", domain.DiagnosticConditionCategoryCustom, false),
	}
	conditions[4].Device = &domain.DiagnosticDeviceScope{DeviceID: fixtureFacilityDoorID}
	conditions[4].Terminal = nil

	device := func(id, name string, kind domain.FacilityDeviceKind, initial, current string, states ...domain.FacilityDeviceState) domain.FacilityDevice {
		return domain.FacilityDevice{
			ID: id, Name: name, Kind: kind, InitialStateID: initial, CurrentStateID: current, States: states,
		}
	}
	devices := []domain.FacilityDevice{
		device(fixtureFacilityPowerID, "Primary power grid", domain.FacilityDeviceKindPowerGrid, "offline", "online",
			domain.FacilityDeviceState{ID: "offline", Name: "Offline"}, domain.FacilityDeviceState{ID: "online", Name: "Online"}),
		device(fixtureFacilityCoolingID, "Reactor cooling loop", domain.FacilityDeviceKindVentilation, "offline", "online",
			domain.FacilityDeviceState{ID: "offline", Name: "Offline"}, domain.FacilityDeviceState{ID: "online", Name: "Online"}),
		device(fixtureFacilityReactorID, "Main reactor", domain.FacilityDeviceKindReactor, "offline", "online",
			domain.FacilityDeviceState{ID: "offline", Name: "Offline"}, domain.FacilityDeviceState{ID: "online", Name: "Online"}),
		device(fixtureFacilityDoorID, "Security sector door", domain.FacilityDeviceKindDoor, "locked", "locked",
			domain.FacilityDeviceState{ID: "locked", Name: "Locked"}, domain.FacilityDeviceState{ID: "open", Name: "Open"}),
		device(fixtureFacilityAlarmID, "Security alarm", domain.FacilityDeviceKindAlarm, "armed", "armed",
			domain.FacilityDeviceState{ID: "armed", Name: "Armed"}, domain.FacilityDeviceState{ID: "silent", Name: "Silent"}),
		device(fixtureFacilityNetworkID, "Operations network", domain.FacilityDeviceKindNetworkSegment, "isolated", "connected",
			domain.FacilityDeviceState{ID: "isolated", Name: "Isolated"}, domain.FacilityDeviceState{ID: "connected", Name: "Connected"}),
	}
	devices[3].Transitions = []domain.FacilityDeviceTransition{{
		ID: "open", Name: "Open security door", SourceStateID: "locked", DestinationStateID: "open",
		Preconditions:    []domain.FacilityStateEquality{equality(fixtureFacilityPowerID, "online")},
		ConditionEffects: []domain.FacilityConditionEffect{{ConditionID: fixtureFacilityCondition, Active: false}},
	}}
	devices[4].Transitions = []domain.FacilityDeviceTransition{{
		ID: "silence", Name: "Silence security alarm", SourceStateID: "armed", DestinationStateID: "silent",
	}}

	return domain.Session{
		Version: 1, Name: "Multi-terminal facility projection fixture",
		Terminals: []domain.Terminal{security, reactor, maintenance, network, archive},
		TerminalGroups: []domain.TerminalGroup{
			{ID: fixtureFacilityOperationsGroupID, Name: "Operations", TerminalIDs: []string{fixtureFacilityTerminalID, fixtureFacilityNetworkTerminalID}},
			{ID: fixtureFacilityEngineeringGroupID, Name: "Engineering", TerminalIDs: []string{fixtureFacilityReactorTerminalID, fixtureFacilityMaintenanceTerminalID}},
			{ID: fixtureFacilityRecordsGroupID, Name: "Records", TerminalIDs: []string{fixtureFacilityArchiveTerminalID}},
		},
		Facility: &domain.Facility{Revision: 7, Devices: devices, Conditions: conditions, RecoveryPrograms: []domain.RecoveryProgram{}},
	}
}

func facilityLifecycleSession() domain.Session {
	open := domain.FacilityStateEquality{DeviceID: fixtureFacilityDoorID, StateID: "open"}
	return domain.Session{
		Version: 1,
		Name:    "Persistent facility lifecycle fixture",
		Terminals: []domain.Terminal{{
			ID: fixtureFacilityTerminalID, Name: "Security control", IntroText: "FACILITY STATE RESTORED",
			Root: domain.ContentNode{
				ID: "root", Type: domain.NodeFolder, Name: "ROOT",
				Children: []domain.ContentNode{
					{
						ID: "entry-lifecycle-door", Type: domain.NodeEntry, Name: "SECURITY DOOR: LOCKED",
						Description: "The durable facility state controls this record.",
						FacilityNameVariants: []domain.FacilityTextVariant{{
							When: open, Text: "SECURITY DOOR: OPEN",
						}},
					},
					{
						ID: "command-secure-lifecycle-door", Type: domain.NodeCommand, Name: "SECURE SECURITY DOOR",
						Text: "Security door request recorded.",
						StateChange: &domain.StateChangeConfig{
							CompletedName: "SECURITY DOOR SECURED", ConfirmationText: "Secure the security door?",
						},
					},
				},
			},
		}},
		Facility: &domain.Facility{
			Revision: 12,
			Devices: []domain.FacilityDevice{
				{
					ID: fixtureFacilityDoorID, Name: "Security sector door", Kind: domain.FacilityDeviceKindDoor,
					InitialStateID: "locked", CurrentStateID: "open",
					States: []domain.FacilityDeviceState{{ID: "locked", Name: "Locked"}, {ID: "open", Name: "Open"}},
				},
				{
					ID: fixtureFacilityAlarmID, Name: "Security alarm", Kind: domain.FacilityDeviceKindAlarm,
					InitialStateID: "armed", CurrentStateID: "silent",
					States: []domain.FacilityDeviceState{{ID: "armed", Name: "Armed"}, {ID: "silent", Name: "Silent"}},
				},
			},
			Conditions:       []domain.DiagnosticCondition{},
			RecoveryPrograms: []domain.RecoveryProgram{},
		},
	}
}

func facilityLifecycleLegacySession() domain.Session {
	return domain.Session{
		Version: 1,
		Name:    "Legacy lifecycle fixture",
		Terminals: []domain.Terminal{{
			ID: "terminal-legacy-lifecycle", Name: "Legacy terminal", IntroText: "VERSION 1 SESSION RESTORED",
			Root: domain.ContentNode{
				ID: "root", Type: domain.NodeFolder, Name: "ROOT",
				Children: []domain.ContentNode{{
					ID: "entry-legacy-ready", Type: domain.NodeEntry, Name: "LEGACY TERMINAL READY",
					Description: "No facility state is authored for this session.",
				}},
			},
		}},
	}
}

func facilityAuthoringFixtureSession(empty bool) domain.Session {
	equality := func(deviceID, stateID string) domain.FacilityStateEquality {
		return domain.FacilityStateEquality{DeviceID: deviceID, StateID: stateID}
	}
	securityEntry := domain.ContentNode{
		ID: "entry-security-status", Type: domain.NodeEntry, Name: "FACILITY STATUS",
		Blocks: []domain.EntryContentBlock{{ID: "block-security-power", InitialText: "PRIMARY POWER: OFFLINE"}},
	}
	startReactor := domain.ContentNode{
		ID: "command-start-reactor", Type: domain.NodeCommand, Name: "START MAIN REACTOR",
		Text: "Main reactor startup complete.",
	}
	if !empty {
		securityEntry.Blocks[0].FacilityTextVariants = []domain.FacilityTextVariant{{
			When: equality(fixtureFacilityPowerID, "online"), Text: "PRIMARY POWER: ONLINE",
		}}
		startReactor.AvailableWhen = new(equality(fixtureFacilityPowerID, "online"))
	}
	terminal := func(id, name string, children ...domain.ContentNode) domain.Terminal {
		return domain.Terminal{
			ID: id, Name: name, Root: domain.ContentNode{
				ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: children,
			},
		}
	}
	session := domain.Session{
		Version: 1, Name: "Facility authoring browser fixture",
		Terminals: []domain.Terminal{
			terminal(fixtureFacilityTerminalID, "Security control", securityEntry),
			terminal(fixtureFacilityReactorTerminalID, "Reactor control", startReactor),
		},
		Facility: &domain.Facility{
			Devices: []domain.FacilityDevice{}, Conditions: []domain.DiagnosticCondition{},
			RecoveryPrograms: []domain.RecoveryProgram{},
		},
	}
	if empty {
		return session
	}
	restorableDevice := func(id, name string, kind domain.FacilityDeviceKind) domain.FacilityDevice {
		return domain.FacilityDevice{
			ID: id, Name: name, Kind: kind, InitialStateID: "offline", CurrentStateID: "offline",
			States: []domain.FacilityDeviceState{{ID: "offline", Name: "Offline"}, {ID: "online", Name: "Online"}},
			Transitions: []domain.FacilityDeviceTransition{{
				ID: "restore", Name: "Restore", SourceStateID: "offline", DestinationStateID: "online", Recovery: true,
			}},
		}
	}
	session.Facility = &domain.Facility{
		Revision: 7,
		Devices: []domain.FacilityDevice{
			restorableDevice(fixtureFacilityPowerID, "Primary power grid", domain.FacilityDeviceKindPowerGrid),
			restorableDevice(fixtureFacilityCoolingID, "Reactor cooling loop", domain.FacilityDeviceKindVentilation),
			{
				ID: fixtureFacilityDoorID, Name: "Security sector door", Kind: domain.FacilityDeviceKindDoor,
				InitialStateID: "locked", CurrentStateID: "locked",
				States: []domain.FacilityDeviceState{{ID: "locked", Name: "Locked"}, {ID: "open", Name: "Open"}},
			},
		},
		Conditions: []domain.DiagnosticCondition{},
		RecoveryPrograms: []domain.RecoveryProgram{{
			ID: "program-network-recovery", Name: "VAULT-TEC NETWORK RECOVERY",
			Transitions: []domain.FacilityTransitionRequest{{DeviceID: fixtureFacilityPowerID, TransitionID: "restore"}},
		}},
	}
	return session
}

func protectFixtureFacilityCurrentValues(current, candidate *domain.Facility) {
	if candidate == nil {
		return
	}
	devices := make(map[string]string)
	conditions := make(map[string]bool)
	if current != nil {
		for _, device := range current.Devices {
			devices[device.ID] = device.CurrentStateID
		}
		for _, condition := range current.Conditions {
			conditions[condition.ID] = condition.CurrentActive
		}
	}
	for index := range candidate.Devices {
		device := &candidate.Devices[index]
		device.CurrentStateID = device.InitialStateID
		if value, ok := devices[device.ID]; ok {
			device.CurrentStateID = value
		}
	}
	for index := range candidate.Conditions {
		condition := &candidate.Conditions[index]
		condition.CurrentActive = condition.InitialActive
		if value, ok := conditions[condition.ID]; ok {
			condition.CurrentActive = value
		}
	}
}

func fixtureFacilityAffectedIDs(current, candidate *domain.Facility) ([]string, []string) {
	deviceBefore := make(map[string]domain.FacilityDevice)
	deviceAfter := make(map[string]domain.FacilityDevice)
	conditionBefore := make(map[string]domain.DiagnosticCondition)
	conditionAfter := make(map[string]domain.DiagnosticCondition)
	if current != nil {
		for _, device := range current.Devices {
			device.CurrentStateID = ""
			deviceBefore[device.ID] = device
		}
		for _, condition := range current.Conditions {
			condition.CurrentActive = false
			conditionBefore[condition.ID] = condition
		}
	}
	if candidate != nil {
		for _, device := range candidate.Devices {
			device.CurrentStateID = ""
			deviceAfter[device.ID] = device
		}
		for _, condition := range candidate.Conditions {
			condition.CurrentActive = false
			conditionAfter[condition.ID] = condition
		}
	}
	deviceIDs := fixtureChangedFacilityIDs(deviceBefore, deviceAfter)
	conditionIDs := fixtureChangedFacilityIDs(conditionBefore, conditionAfter)
	return deviceIDs, conditionIDs
}

func fixtureChangedFacilityIDs[T any](before, after map[string]T) []string {
	ids := make(map[string]struct{}, len(before)+len(after))
	for id := range before {
		ids[id] = struct{}{}
	}
	for id := range after {
		ids[id] = struct{}{}
	}
	changed := make([]string, 0, len(ids))
	for id := range ids {
		left, leftOK := before[id]
		right, rightOK := after[id]
		if leftOK != rightOK || !reflect.DeepEqual(left, right) {
			changed = append(changed, id)
		}
	}
	slices.Sort(changed)
	return changed
}

func fixtureFacilityHasDevice(facility *domain.Facility, deviceID string) bool {
	if facility == nil {
		return false
	}
	return slices.ContainsFunc(facility.Devices, func(device domain.FacilityDevice) bool {
		return device.ID == deviceID
	})
}

func fixtureFacilityBindingCount(session domain.Session) int {
	count := 0
	var visit func(domain.ContentNode)
	visit = func(node domain.ContentNode) {
		count += len(node.FacilityNameVariants)
		if node.VisibleWhen != nil {
			count++
		}
		if node.AvailableWhen != nil {
			count++
		}
		for _, block := range node.Blocks {
			count += len(block.FacilityTextVariants)
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	for _, terminal := range session.Terminals {
		visit(terminal.Root)
	}
	return count
}

func stateChangingApprovalTarget() domain.TerminalTarget {
	return domain.TerminalTarget{
		TerminalID: "terminal-stateful", TerminalName: "Терминал охраны", HackLevel: 0,
		Tree: domain.ContentNode{
			ID: "root", Type: domain.NodeFolder, Name: "ROOT",
			Children: []domain.ContentNode{
				{
					ID: "approval-guide", Type: domain.NodeFolder, Name: "СПРАВКА",
					Children: []domain.ContentNode{{
						ID: "archive-note", Type: domain.NodeEntry, Name: "ПАМЯТКА",
						Description: "Команды требуют разрешения смотрителя.",
					}},
				},
				{
					ID: "renderer-reference", Type: domain.NodeEntry, Name: "ЭТАЛОН РЕНДЕРА",
					Description: fixtureCommandResult,
				},
				{
					ID: "reactor-state", Type: domain.NodeEntry, Name: "СОСТОЯНИЕ РЕАКТОРА",
					Blocks: []domain.EntryContentBlock{
						{ID: "b_reactor_power", InitialText: "ПИТАНИЕ: ОТКЛЮЧЕНО"},
						{ID: "b_reactor_cooling", InitialText: "СТАТУС: НЕИЗВЕСТЕН"},
						{ID: "b_reactor_air", InitialText: "СТАТУС: НЕИЗВЕСТЕН"},
						{ID: "b_reactor_note", InitialText: ""},
						{ID: "b_reactor_lock", InitialText: "БЛОКИРОВКА: ВКЛЮЧЕНА"},
					},
				},
				{
					ID: "diagnostics", Type: domain.NodeCommand, Name: "Запустить диагностику",
					Text: "Диагностика завершена.",
				},
				{
					ID: "doors", Type: domain.NodeCommand, Name: "Открыть двери",
					Text: "Доступ в сектор разрешён.",
					StateChange: &domain.StateChangeConfig{
						CompletedName:    "Двери открыты",
						ConfirmationText: "Разрешить доступ в защищённый сектор?",
					},
				},
				fixtureReactorCommand(
					"n_reactor_power", "Включить питание реактора", "Питание реактора включено",
					"Подтвердить включение питания реактора?", "Питание реактора включено.",
					"b_reactor_power", "ПИТАНИЕ: ВКЛЮЧЕНО",
				),
				fixtureReactorCommand(
					"n_reactor_cooling", "Запустить охлаждение", "Охлаждение работает",
					"Подтвердить запуск охлаждения реактора?", "Охлаждение реактора запущено.",
					"b_reactor_cooling", "ОХЛАЖДЕНИЕ: НОРМА",
				),
				fixtureReactorCommand(
					"n_reactor_air", "Проверить вентиляцию", "Вентиляция проверена",
					"Подтвердить проверку вентиляции реактора?", "Вентиляция проверена.",
					"b_reactor_air", "ВЕНТИЛЯЦИЯ: НОРМА",
				),
				fixtureReactorCommand(
					"n_reactor_note", "Очистить примечание", "Примечание очищено",
					"Удалить служебное примечание?", "Примечание очищено.",
					"b_reactor_note", "",
				),
				fixtureReactorCommand(
					"n_reactor_lock", "Снять блокировку реактора", "Блокировка реактора снята",
					"Подтвердить снятие блокировки реактора?", "Блокировка реактора снята.",
					"b_reactor_lock", "БЛОКИРОВКА: СНЯТА",
				),
			},
		},
	}
}

func fixtureReactorCommand(id, name, completedName, confirmationText, resultText, blockID, completedText string) domain.ContentNode {
	return domain.ContentNode{
		ID: id, Type: domain.NodeCommand, Name: name, Text: resultText,
		StateChange: &domain.StateChangeConfig{
			CompletedName: completedName, ConfirmationText: confirmationText,
			EntryContentChange: &domain.EntryContentChange{BlockID: blockID, CompletedText: completedText},
		},
	}
}

func fixtureStateChangingCommand(commandID string) *domain.ContentNode {
	target := stateChangingApprovalTarget()
	var find func(*domain.ContentNode) *domain.ContentNode
	find = func(node *domain.ContentNode) *domain.ContentNode {
		if node.ID == commandID && node.Type == domain.NodeCommand && node.StateChange != nil {
			return node
		}
		for index := range node.Children {
			if command := find(&node.Children[index]); command != nil {
				return command
			}
		}
		return nil
	}
	return find(&target.Tree)
}

func stateChangingApprovalSession(states map[string]domain.CommandExecutionState) domain.Session {
	target := stateChangingApprovalTarget()
	return domain.Session{
		Version: 1,
		Name:    "State-changing approval fixture",
		Terminals: []domain.Terminal{{
			ID: target.TerminalID, Name: target.TerminalName, HackLevel: target.HackLevel,
			IntroText: target.IntroText, Root: target.Tree,
			CommandStates: cloneFixtureCommandStates(states),
		}},
	}
}

func stateChangingAuthoringSession() domain.Session {
	return domain.Session{
		Version: 1,
		Name:    "State-changing authoring fixture",
		Terminals: []domain.Terminal{{
			ID: "terminal-stateful", Name: "Терминал охраны",
			Root: domain.ContentNode{
				ID: "root", Type: domain.NodeFolder, Name: "ROOT",
				Children: []domain.ContentNode{
					{
						ID: "emergency-lights", Type: domain.NodeCommand,
						Name: "Включить аварийный свет", Text: "Аварийное освещение включено.",
					},
					{
						ID: "doors", Type: domain.NodeCommand, Name: "Открыть двери",
						Text: "Новая редакция результата открытия.",
						StateChange: &domain.StateChangeConfig{
							CompletedName: "Двери разблокированы", ConfirmationText: "Открыть двери?",
						},
					},
					{
						ID: "alarm", Type: domain.NodeCommand, Name: "Включить тревогу",
						Text: "Сигнал тревоги активирован.",
						StateChange: &domain.StateChangeConfig{
							CompletedName: "Сигнал тревоги активен", ConfirmationText: "Включить тревогу?",
						},
					},
				},
			},
			CommandStates: map[string]domain.CommandExecutionState{
				"doors": {CompletedName: "Двери открыты", ResultText: "Доступ в сектор разрешён."},
				"alarm": {CompletedName: "Тревога включена", ResultText: "Охрана сектора предупреждена."},
			},
		}},
	}
}

func terminalGroupingSession(scenario string) (domain.Session, error) {
	scenario = strings.TrimSpace(scenario)
	if scenario == "" {
		scenario = "canonical"
	}
	terminal := func(id, name string) domain.Terminal {
		return domain.Terminal{
			ID: id, Name: name,
			Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}},
		}
	}
	switch scenario {
	case "canonical":
		return domain.Session{
			Version: 1, Name: "Terminal grouping canonical fixture",
			Terminals: []domain.Terminal{
				terminal("residential", "Жилой терминал"),
				terminal("security", "Терминал охраны"),
				terminal("vault", "Терминал хранилища"),
			},
			TerminalGroups: []domain.TerminalGroup{
				{ID: "vault-route", Name: "Маршрут хранилища", TerminalIDs: []string{"security", "residential"}},
				{ID: "vault-standalone", Name: "Отдельное хранилище", TerminalIDs: []string{"vault"}},
			},
		}, nil
	case "singleton":
		return domain.Session{
			Version: 1, Name: "Terminal grouping singleton fixture",
			Terminals: []domain.Terminal{
				terminal("medical", "Медицинский терминал"),
				terminal("reactor", "Терминал реактора"),
				terminal("archive", "Архивный терминал"),
			},
			TerminalGroups: []domain.TerminalGroup{
				{ID: "medical-singleton", Name: "Медицинский блок", TerminalIDs: []string{"medical"}},
				{ID: "reactor-singleton", Name: "Реакторный блок", TerminalIDs: []string{"reactor"}},
				{ID: "archive-singleton", Name: "Архивный блок", TerminalIDs: []string{"archive"}},
			},
		}, nil
	case "ordered":
		return domain.Session{
			Version: 1, Name: "Terminal grouping ordered fixture",
			Terminals: []domain.Terminal{
				terminal("alpha", "Терминал Альфа"),
				terminal("beta", "Терминал Бета"),
				terminal("gamma", "Терминал Гамма"),
				terminal("delta", "Терминал Дельта"),
				terminal("epsilon", "Терминал Эпсилон"),
			},
			TerminalGroups: []domain.TerminalGroup{
				{ID: "south-route", Name: "Южный маршрут", TerminalIDs: []string{"delta", "beta"}},
				{ID: "north-route", Name: "Северный маршрут", TerminalIDs: []string{"gamma", "alpha"}},
				{ID: "epsilon-singleton", Name: "Терминал Гамма", TerminalIDs: []string{"epsilon"}},
			},
		}, nil
	case "legacy":
		legacyOne := terminal("legacy-one", "Старый терминал 1")
		legacyOne.Root.Children = append(legacyOne.Root.Children, domain.ContentNode{
			ID: "legacy-transition", Type: domain.NodeCommand, Name: "СТАРЫЙ ПЕРЕХОД",
			TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "legacy-two"},
		})
		return domain.Session{
			Version: 1, Name: "Terminal grouping legacy fixture",
			Terminals: []domain.Terminal{
				legacyOne,
				terminal("legacy-two", "Старый терминал 2"),
				terminal("legacy-three", "Старый терминал 3"),
			},
		}, nil
	case "legacy-multi-link":
		service := terminal("t-krel-service", "K-REL / СЕРВИСНЫЙ КОНТУР")
		service.Root.Children = append(service.Root.Children, domain.ContentNode{
			ID: "svc-access-admin", Type: domain.NodeCommand, Name: "ВХОД АДМИНИСТРАТОРА",
			TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "t-krel-admin"},
		})
		admin := terminal("t-krel-admin", "K-REL / АДМИНИСТРАТОР")
		admin.Root.Children = append(admin.Root.Children, domain.ContentNode{
			ID: "adm-emergency", Type: domain.NodeCommand, Name: "АВАРИЙНОЕ УПРАВЛЕНИЕ",
			TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "t-krel-emergency"},
		})
		emergency := terminal("t-krel-emergency", "K-REL / АВАРИЙНОЕ УПРАВЛЕНИЕ")
		emergency.HackLevel = 4
		return domain.Session{
			Version: 1, Name: "session-05-cold-storage",
			Terminals: []domain.Terminal{service, admin, emergency},
		}, nil
	case "legacy-multi-link-authored":
		return bug004AuthoredSession()
	case "ordered-navigation":
		alpha := terminal("alpha", "Терминал Альфа")
		alpha.Root.Children = append(alpha.Root.Children, domain.ContentNode{
			ID: "go-beta", Type: domain.NodeCommand, Name: "ПЕРЕЙТИ В ТЕРМИНАЛ БЕТА",
			TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "beta"},
		})
		beta := terminal("beta", "Терминал Бета")
		beta.Root.Children = append(beta.Root.Children,
			domain.ContentNode{
				ID: "go-gamma", Type: domain.NodeCommand, Name: "ПЕРЕЙТИ В ТЕРМИНАЛ ГАММА",
				TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "gamma"},
			},
			domain.ContentNode{
				ID: "go-gamma-backup", Type: domain.NodeCommand, Name: "РЕЗЕРВНЫЙ МАРШРУТ К ГАММЕ",
				TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "gamma"},
			},
		)
		gamma := terminal("gamma", "Терминал Гамма")
		gamma.Root.Children = append(gamma.Root.Children,
			domain.ContentNode{ID: "check-link", Type: domain.NodeCommand, Name: "ПРОВЕРИТЬ СВЯЗЬ", Text: "СВЯЗЬ СТАБИЛЬНА"},
			domain.ContentNode{
				ID: "go-delta", Type: domain.NodeCommand, Name: "ПЕРЕЙТИ В ТЕРМИНАЛ ДЕЛЬТА",
				TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "delta"},
			},
		)
		return domain.Session{
			Version: 1, Name: "Terminal grouping ordered navigation fixture",
			Terminals: []domain.Terminal{
				alpha, beta, gamma, terminal("delta", "Терминал Дельта"), terminal("epsilon", "Терминал Эпсилон"),
			},
			TerminalGroups: []domain.TerminalGroup{
				{ID: "ordered-route", Name: "Полный маршрут", TerminalIDs: []string{"alpha", "beta", "gamma", "delta"}},
				{ID: "epsilon-standalone", Name: "Отдельный терминал", TerminalIDs: []string{"epsilon"}},
			},
		}, nil
	default:
		return domain.Session{}, fmt.Errorf("unknown terminal-grouping scenario %q", scenario)
	}
}

func bug004AuthoredSession() (domain.Session, error) {
	const exactSHA256 = "b4ca8b89b7d7af32e05a9b598a007e36a747ef59ce3e2bd15a60d0b3f0ec9438"
	exactPath := strings.TrimSpace(os.Getenv("FALLOUT_BUG004_SOURCE"))
	candidates := []string{exactPath}
	if exactPath == "" {
		candidates = []string{
			filepath.Join("..", "fixtures", "session-05-cold-storage.json"),
			filepath.Join("tests", "fixtures", "session-05-cold-storage.json"),
			filepath.Join("..", "..", "tests", "fixtures", "session-05-cold-storage.json"),
		}
	}
	var raw []byte
	var sourcePath string
	var readErr error
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		raw, readErr = os.ReadFile(candidate)
		if readErr == nil {
			sourcePath = candidate
			break
		}
	}
	if readErr != nil || sourcePath == "" {
		return domain.Session{}, fmt.Errorf("read BUG-004 authored fixture: %w", readErr)
	}
	if exactPath != "" && fmt.Sprintf("%x", sha256.Sum256(raw)) != exactSHA256 {
		return domain.Session{}, fmt.Errorf("BUG-004 authored source SHA-256 does not match %s", exactSHA256)
	}
	session, err := domain.DecodeSession(raw)
	if err != nil {
		return domain.Session{}, fmt.Errorf("decode BUG-004 authored fixture %s: %w", sourcePath, err)
	}
	return session, nil
}

func terminalNavigationSession() domain.Session {
	return domain.Session{
		Version: 1, Name: "Terminal navigation fixture",
		Terminals: []domain.Terminal{
			{
				ID: "residential", Name: "Жилой терминал",
				Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{
					{ID: "ordinary", Type: domain.NodeCommand, Name: "ЗАПУСТИТЬ ДИАГНОСТИКУ", Text: "СИСТЕМА ИСПРАВНА"},
					{ID: "go-security", Type: domain.NodeCommand, Name: "ПЕРЕЙТИ В ОХРАНУ", TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "security"}},
					{ID: "navigation", Type: domain.NodeFolder, Name: "НАВИГАЦИЯ", Children: []domain.ContentNode{
						{ID: "go-security-nested", Type: domain.NodeCommand, Name: "ПЕРЕЙТИ В ОХРАНУ ИЗ ПАПКИ", TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "security"}},
					}},
					{ID: "completed", Type: domain.NodeCommand, Name: "ЗАВЕРШЁННАЯ КОМАНДА", Text: "Done", StateChange: &domain.StateChangeConfig{CompletedName: "ЗАВЕРШЁННАЯ КОМАНДА", ConfirmationText: "Run?"}},
				}},
				CommandStates: map[string]domain.CommandExecutionState{"completed": {CompletedName: "ЗАВЕРШЁННАЯ КОМАНДА", ResultText: "Done"}},
			},
			{
				ID: "security", Name: "Терминал охраны", HackLevel: 1,
				Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{
					{ID: "security-summary", Type: domain.NodeCommand, Name: "ЗАПРОСИТЬ СВОДКУ БЕЗОПАСНОСТИ", Text: "СЕКТОР БЕЗОПАСЕН"},
					{ID: "go-vault", Type: domain.NodeCommand, Name: "ПЕРЕЙТИ В ХРАНИЛИЩЕ", TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "vault"}},
				}},
			},
			{
				ID: "vault", Name: "Терминал хранилища",
				Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}},
			},
		},
		TerminalGroups: []domain.TerminalGroup{
			{ID: "navigation-route", Name: "Навигационный маршрут", TerminalIDs: []string{"residential", "security"}},
			{ID: "vault-singleton", Name: "Терминал хранилища", TerminalIDs: []string{"vault"}},
		},
	}
}

func stateChangingSyncTarget() domain.TerminalTarget {
	target := stateChangingApprovalTarget()
	target.TerminalName = "Терминал синхронизации"
	target.Tree.Children = append(target.Tree.Children, domain.ContentNode{
		ID: "archive", Type: domain.NodeFolder, Name: "АРХИВ",
		Children: []domain.ContentNode{{
			ID: "journal", Type: domain.NodeEntry, Name: "ЖУРНАЛ",
			Description: "Состояние дверей зарегистрировано.",
		}},
	})
	return target
}

func stateChangingSyncReserveTarget() domain.TerminalTarget {
	return domain.TerminalTarget{
		TerminalID: "terminal-reserve", TerminalName: "Резервный терминал", HackLevel: 0,
		Tree: domain.ContentNode{
			ID: "reserve-root", Type: domain.NodeFolder, Name: "ROOT",
			Children: []domain.ContentNode{{
				ID: "reserve-status", Type: domain.NodeEntry, Name: "РЕЗЕРВНЫЙ СТАТУС",
				Description: "Резервный канал активен.",
			}},
		},
	}
}

func stateChangingSyncSession(states map[string]domain.CommandExecutionState) domain.Session {
	target := stateChangingSyncTarget()
	return domain.Session{
		Version: 1,
		Name:    "State-changing synchronization fixture",
		Terminals: []domain.Terminal{{
			ID: target.TerminalID, Name: target.TerminalName, HackLevel: target.HackLevel,
			IntroText: target.IntroText, Root: target.Tree,
			CommandStates: cloneFixtureCommandStates(states),
		}},
	}
}

func cloneFixtureCommandStates(states map[string]domain.CommandExecutionState) map[string]domain.CommandExecutionState {
	if len(states) == 0 {
		return nil
	}
	clone := make(map[string]domain.CommandExecutionState, len(states))
	maps.Copy(clone, states)
	return clone
}

func crtFixtureTerminal() domain.TerminalTarget {
	children := make([]domain.ContentNode, 0, 25)
	for index := 1; index <= 21; index++ {
		children = append(children, domain.ContentNode{
			ID:          fmt.Sprintf("crt-row-%02d", index),
			Type:        domain.NodeEntry,
			Name:        fmt.Sprintf("ARCHIVE %02d", index),
			Description: fmt.Sprintf("CRT ARCHIVE LINE %02d", index),
		})
	}
	children = append(children,
		domain.ContentNode{ID: "crt-empty", Type: domain.NodeFolder, Name: "EMPTY", Children: []domain.ContentNode{}},
		domain.ContentNode{
			ID: "crt-record", Type: domain.NodeEntry, Name: "LONG RECORD",
			Description: strings.Repeat("ROBCO RECORD LINE\n", 48) + "RECORD COMPLETE",
		},
		domain.ContentNode{
			ID: "crt-command", Type: domain.NodeCommand, Name: "RUN DIAGNOSTIC",
			Text: strings.Repeat("DIAGNOSTIC OUTPUT\n", 96) + "DIAGNOSTIC COMPLETE",
		},
		domain.ContentNode{
			ID: "crt-literal", Type: domain.NodeEntry, Name: `<img data-crt-injected src=x onerror="window.__crtInjected=true">`,
			Description: `<script>window.__crtInjected=true</script> & literal terminal text`,
		},
	)

	return domain.TerminalTarget{
		TerminalID: "terminal-crt", TerminalName: "CRT Acceptance", HackLevel: 0,
		IntroText: "CRT PRESENTATION ACCEPTANCE",
		Tree:      domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: children},
	}
}

func crtReplacementTerminal() domain.TerminalTarget {
	target := crtFixtureTerminal()
	target.IntroText = "CRT REPLACEMENT ACCEPTANCE"
	target.Tree.Children = []domain.ContentNode{
		{ID: "crt-replacement-a", Type: domain.NodeEntry, Name: "REPLACEMENT ALPHA", Description: "ALPHA"},
		{ID: "crt-replacement-b", Type: domain.NodeEntry, Name: "REPLACEMENT BETA", Description: "BETA"},
		{ID: "crt-replacement-c", Type: domain.NodeEntry, Name: "REPLACEMENT GAMMA", Description: "GAMMA"},
	}
	return target
}

func crtHackingTerminal(identity string) domain.TerminalTarget {
	target := crtFixtureTerminal()
	target.TerminalID = "terminal-crt-hacking-" + identity
	target.TerminalName = "CRT Security " + strings.ToUpper(identity)
	target.HackLevel = 1
	return target
}
