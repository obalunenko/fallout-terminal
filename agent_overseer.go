package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
	"github.com/obalunenko/logger"
)

// agentStateReceiver receives the runtime state after accepted publications
// and the player activity of every commit. *agent.Service implements it.
type agentStateReceiver interface {
	OnState(agent.Snapshot)
	OnActivity(agent.ActivityEvent)
}

// coordinationPlayService reads the coordinator's projection together with
// the active terminal's hacking puzzle and its stage and the players' return
// route, under one coordinator lock.
type coordinationPlayService interface {
	SnapshotWithPlay() (*domain.MasterCoordinationState, controlservice.PlayState)
}

// coordinationLiveView projects the active terminal as an assigned logical
// session sees it.
type coordinationLiveView interface {
	CurrentLiveForSession(domain.LogicalSessionID) (*domain.PublicLiveState, uint64, bool)
}

// sessionSaveWaiter waits until the open session's pending saves are
// written.
type sessionSaveWaiter interface {
	Snapshot() sessionservice.ActiveSession
	WaitSaved(context.Context) error
}

// agentFileStore reads a session's file and writes a run card atomically,
// as session.Storage does.
type agentFileStore interface {
	Read(path string) ([]byte, error)
	WriteAtomic(path string, data []byte) error
}

var (
	_ agent.Overseer          = (*agentOverseer)(nil)
	_ agentStateObserver      = (*agentOverseer)(nil)
	_ activityObserver        = (*agentOverseer)(nil)
	_ agentStateReceiver      = (*agent.Service)(nil)
	_ coordinationPlayService = (*controlservice.Service)(nil)
	_ coordinatedExpectedHack = (*controlservice.Service)(nil)
	_ coordinationLiveView    = (*controlservice.Service)(nil)
	_ sessionSaveWaiter       = (*sessionservice.Service)(nil)
	_ sessionPathCommands     = (*sessionservice.Service)(nil)
	_ sessionDocumentReader   = (*sessionservice.Service)(nil)
	_ agentFileStore          = (*sessionservice.Storage)(nil)
)

// agentOverseer is the agent's port to the App (research R7) and the App's
// agentStateObserver and activityObserver.
//
// One goroutine delivers states to the receiver. A publication only marks a
// delivery as due; the goroutine then builds a fresh snapshot and calls
// OnState. Publications that arrive while a delivery runs collapse into one
// more delivery, of the latest state. So publication never waits for the
// agent, deliveries stay in order, and the last one always shows the current
// state. Building a snapshot takes the session service's and the
// coordinator's locks, which a publishing goroutine may hold, so it never
// runs on the publishing goroutine.
type agentOverseer struct {
	due  chan struct{} // holds a token while a delivery is due
	done chan struct{} // closed by stop
	// files reads the open session's file and writes run cards. It is the
	// operating system's file system, as the session service's storage is.
	files agentFileStore

	mu       sync.Mutex
	app      *App
	receiver agentStateReceiver
	stopped  bool

	delivery sync.WaitGroup
}

// newAgentOverseer returns an overseer that reports nothing until bind.
func newAgentOverseer() *agentOverseer {
	return &agentOverseer{due: make(chan struct{}, 1), done: make(chan struct{}), files: sessionservice.NewStorage(nil)}
}

// bind connects the overseer to app and starts delivering accepted states to
// receiver. Call it once, after app has taken the overseer as its
// AgentStateObserver and the agent service has taken it as its Overseer.
func (o *agentOverseer) bind(app *App, receiver agentStateReceiver) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.app = app
	o.receiver = receiver
	if !o.stopped {
		o.delivery.Go(func() { o.deliver(receiver) })
	}
}

// stop ends delivery and waits for an OnState call in progress to return.
// Later publications are ignored. It is safe to call more than once and
// before bind. The caller must not hold an App or coordinator lock, because
// the delivery it waits for may need one.
func (o *agentOverseer) stop() {
	o.mu.Lock()
	if !o.stopped {
		o.stopped = true
		close(o.done)
	}
	o.mu.Unlock()
	o.delivery.Wait()
}

func (o *agentOverseer) observeAgentState() {
	select {
	case o.due <- struct{}{}:
	default:
		// A delivery is already due, and it will read this state.
	}
}

// observeActivity forwards each audit event to the receiver as an
// agent.ActivityEvent, in commit order, on the committing goroutine. The
// receiver only appends to its history, so this never blocks the
// coordinator. Events before bind and after stop are dropped.
func (o *agentOverseer) observeActivity(events []controlservice.AuditEvent, revision uint64) {
	o.mu.Lock()
	receiver, stopped := o.receiver, o.stopped
	o.mu.Unlock()
	if receiver == nil || stopped {
		return
	}
	for _, event := range events {
		receiver.OnActivity(agentActivityEvent(event, revision))
	}
}

// agentActivityEvent converts an audit event to the agent's form: its safe
// identifiers and categories, with the facility facts filling identifiers
// the event itself leaves empty.
func agentActivityEvent(event controlservice.AuditEvent, revision uint64) agent.ActivityEvent {
	activity := agent.ActivityEvent{
		Name: event.Name, Mode: event.Mode, Outcome: event.Outcome, Decision: event.Decision, Reason: event.Reason,
		Revision: revision, BroadcastID: event.BroadcastID, SessionID: event.SessionID, CharacterID: event.CharacterID,
		TerminalID: event.TerminalID, NodeID: event.CommandID, RequestID: event.RequestID, PuzzleID: event.PuzzleID,
	}
	if activity.NodeID == "" {
		activity.NodeID = event.NodeID
	}
	if facts := event.Facility; facts != nil {
		if activity.BroadcastID == "" {
			activity.BroadcastID = facts.BroadcastID
		}
		if activity.TerminalID == "" {
			activity.TerminalID = facts.TerminalID
		}
		if activity.NodeID == "" {
			activity.NodeID = cmp.Or(facts.CommandID, facts.EntryID)
		}
	}
	return activity
}

func (o *agentOverseer) deliver(receiver agentStateReceiver) {
	for {
		select {
		case <-o.done:
			return
		case <-o.due:
			o.deliverOne(receiver)
		}
	}
}

// deliverOne delivers the current state to receiver. A panic while the state
// is built or taken neither takes the application down nor ends the
// delivery: it is logged as an internal failure, without its text, and the
// next publication is delivered as usual (FR-057).
func (o *agentOverseer) deliverOne(receiver agentStateReceiver) {
	defer func() {
		if recover() != nil {
			o.boundApp().recordOperation("agent.state-delivery", "failed", logger.Fields{"failure": "internal"})
		}
	}()
	receiver.OnState(o.Snapshot())
}

func (o *agentOverseer) boundApp() *App {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.app
}

// CheckSession runs App.CheckSession.
func (o *agentOverseer) CheckSession() agent.SessionCheck {
	app := o.boundApp()
	if app == nil {
		return agent.SessionCheck{}
	}
	result := app.CheckSession()
	return agent.SessionCheck{
		OK:                result.OK,
		SessionRevision:   result.SessionRevision,
		AuthoringRevision: result.AuthoringRevision,
		Problems:          result.Problems,
		Notes:             result.Notes,
	}
}

// Snapshot copies the canonical session and the coordinator's projection with
// the active puzzle's ID and the players' return route, so later changes
// never show through. These are the
// sources App.CheckSession reads. It takes no App lock, only the session
// service's and the coordinator's own locks.
func (o *agentOverseer) Snapshot() agent.Snapshot {
	app := o.boundApp()
	if app == nil {
		return agent.Snapshot{}
	}
	var snapshot agent.Snapshot
	if sessions, ok := app.deps.Sessions.(sessionSnapshotService); ok {
		if active := sessions.Snapshot(); active.Session != nil {
			session := domain.CloneSession(*active.Session)
			snapshot.Session = &session
			snapshot.Document = active.Activation
			snapshot.SessionRevision = active.SavedRevision
			snapshot.AuthoringRevision = active.AuthoringRevision
		}
	}
	switch coordination := app.deps.Coordination.(type) {
	case nil:
		// No coordinator: Coordination stays nil.
	case coordinationPlayService:
		state, play := coordination.SnapshotWithPlay()
		snapshot.Coordination = domain.CloneMasterCoordinationState(state)
		snapshot.PuzzleID = play.Puzzle.ID
		snapshot.PuzzleStage = agentPuzzleStage(play.Puzzle)
		snapshot.ReturnRoute = slices.Clone(play.ReturnRoute)
		snapshot.RuntimeTerminals = slices.Clone(play.RuntimeTerminals)
	default:
		snapshot.Coordination = domain.CloneMasterCoordinationState(coordination.Snapshot())
	}
	return snapshot
}

// agentPuzzleStage is the stage of the coordinator's active puzzle.
func agentPuzzleStage(puzzle controlservice.ActivePuzzle) agent.PuzzleStage {
	switch {
	case puzzle.Solved:
		return agent.PuzzleSolved
	case puzzle.Failed:
		return agent.PuzzleLockedOut
	default:
		return agent.PuzzleInProgress
	}
}

// PlayView reports the active terminal as the Overseer shows it, from
// App.GetRuntimeStatus: the broadcast's active terminal, which its
// coordination state names, with the hacking state behind the Overseer's
// «ВЗЛОМ УСПЕШЕН» and «НОВАЯ ГОЛОВОЛОМКА», whether or not a player holds a
// character. When an assigned logical session sees the terminal, the
// controller first, the coordinator's projection for it adds the menu and
// the navigation, and its hacking state, read under the same coordinator
// lock as its terminal, replaces App's. The hacking progress keeps only the
// counters the Overseer shows: no words, answer, patterns, or log (FR-012).
func (o *agentOverseer) PlayView() agent.PlayView {
	app := o.boundApp()
	if app == nil {
		return agent.PlayView{}
	}
	status := app.GetRuntimeStatus()
	state := status.CoordinationState
	if state == nil || state.Broadcast == nil || state.Broadcast.ActiveTerminalID == nil {
		return agent.PlayView{}
	}
	view := agent.PlayView{TerminalID: *state.Broadcast.ActiveTerminalID, Hack: agentHackView(status.HackState)}
	live, ok := app.deps.Coordination.(coordinationLiveView)
	if !ok {
		return view
	}
	for _, sessionID := range agentViewSessions(state) {
		projection, _, ok := live.CurrentLiveForSession(sessionID)
		if !ok || projection == nil || projection.TerminalID != view.TerminalID {
			continue
		}
		view.Tree, view.Nav = projection.Tree, projection.Nav
		view.Hack = agentHackView(projection.Hack)
		return view
	}
	return view
}

// agentViewSessions lists the logical sessions holding a character, the
// controller first: any of them sees the active terminal.
func agentViewSessions(state *domain.MasterCoordinationState) []domain.LogicalSessionID {
	var sessions []domain.LogicalSessionID
	if controller := state.Broadcast.ControllerSessionID; controller != nil {
		sessions = append(sessions, *controller)
	}
	for _, session := range state.Sessions {
		if session.Character != nil && !slices.Contains(sessions, session.ID) {
			sessions = append(sessions, session.ID)
		}
	}
	return sessions
}

// agentHackView keeps the hacking counters of state, or returns nil.
func agentHackView(state *domain.PublicHackState) *agent.HackView {
	if state == nil {
		return nil
	}
	return &agent.HackView{
		Level: state.Level, AttemptsMax: state.AttemptsMax, AttemptsLeft: state.AttemptsLeft,
		Solved: state.Solved, Failed: state.Failed,
	}
}

// Status reports the open session's path and public access as the Overseer
// shows them: App.GetRuntimeStatus for the player addresses and the
// public-access state App keeps for GetPublicAccess, redacted. It reads no
// secret: the public-access snapshot carries presence and status only. It
// never waits for a public-access command, which can hold its lock across
// the secure store and the tunnel connect.
func (o *agentOverseer) Status() agent.Status {
	app := o.boundApp()
	if app == nil {
		return agent.Status{PublicAccess: agent.PublicAccessOff}
	}
	var status agent.Status
	if sessions, ok := app.deps.Sessions.(sessionSnapshotService); ok {
		status.SessionPath = sessions.Snapshot().Path
	}
	access := app.keptPublicAccess()
	status.PublicAccess = agentPublicAccessState(access.Status.State)
	status.PlayerAddresses = agentPlayerAddresses(app.GetRuntimeStatus().ServerInfo, access.Status)
	return status
}

// DescribePresentation runs App.DescribePresentation and returns its private
// contract form. With no App bound it reports that no session is open.
func (o *agentOverseer) DescribePresentation(expectedAuthoringRevision uint64) *privatev1.DescribePresentationResult {
	app := o.boundApp()
	if app == nil {
		return &privatev1.DescribePresentationResult{Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED}
	}
	return presentationResultToPrivate(app.DescribePresentation(PresentationPayload{
		ExpectedAuthoringRevision: expectedAuthoringRevision,
	}))
}

// PreviewFacility runs App.PreviewFacility with the request's override and
// returns its private contract form. A request without exactly one override
// is refused as App refuses one.
func (o *agentOverseer) PreviewFacility(request *privatev1.PreviewFacilityRequest) *privatev1.PreviewFacilityResult {
	app := o.boundApp()
	if app == nil {
		return &privatev1.PreviewFacilityResult{Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED}
	}
	preview, err := facilityPreviewRequestFromPrivate(request)
	if err != nil {
		invalid := privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_INVALID_CONFIGURATION
		return &privatev1.PreviewFacilityResult{
			Failure: invalid, Issues: []*privatev1.FacilityIssue{{Code: invalid, EntityKind: "request"}},
		}
	}
	result := app.PreviewFacility(FacilityPreviewPayload{
		ExpectedFacilityRevision:  preview.ExpectedFacilityRevision,
		ExpectedAuthoringRevision: preview.ExpectedAuthoringRevision,
		TerminalID:                preview.TerminalID,
		DeviceState:               preview.DeviceState,
		Condition:                 preview.Condition,
	})
	return facilityPreviewResultToPrivate(controlservice.FacilityPreviewResult{
		OK: result.OK, Failure: result.Failure, Issues: result.Issues, FacilityRevision: result.FacilityRevision,
		Terminal: result.Terminal, Current: result.Current, Differences: result.Differences,
	})
}

// InspectFacilityDependencies runs App.InspectFacilityDependencies and
// returns its private contract form.
func (o *agentOverseer) InspectFacilityDependencies(
	request *privatev1.InspectFacilityDependenciesRequest,
) *privatev1.InspectFacilityDependenciesResult {
	app := o.boundApp()
	if app == nil {
		return &privatev1.InspectFacilityDependenciesResult{
			Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED,
		}
	}
	routed := facilityDependencyInspectionRequestFromPrivate(request)
	result := app.InspectFacilityDependencies(FacilityDependencyInspectionPayload(routed))
	return facilityDependencyInspectionResultToPrivate(facilityDependencyInspectionResult(result))
}

// SaveAuthoring saves Claude's step through App.saveAuthoring, the save
// behind App.SaveAuthoring, with the agent as its actor and the step label.
func (o *agentOverseer) SaveAuthoring(ctx context.Context, save agent.AuthoringSave) domain.FacilityOperationResult {
	app := o.boundApp()
	if app == nil {
		return domain.FacilityOperationResult{CorrelationID: save.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
	}
	session := domain.CloneSession(save.Session)
	return app.saveAuthoring(ctx, AuthoringSavePayload{
		Session: &session, ExpectedAuthoringRevision: save.ExpectedAuthoringRevision, CorrelationID: save.CorrelationID,
	}, domain.FacilityChangeActorAgent, save.Label, o.holds(save.Basis))
}

// agentTerminalGroupsLabel names Claude's terminal-group replacement in the
// session-state attribution the Overseer receives.
const agentTerminalGroupsLabel = "Группы терминалов"

// errAgentDocumentChanged reports a change App refused because it was
// decided on a document that is no longer open. The agent then finds its
// guard failed and refuses the call as stale.
var errAgentDocumentChanged = errors.New("the open session changed after the change was decided")

// ReplaceTerminalGroups runs the replacement behind App.ReplaceTerminalGroups
// with the agent as its actor, so the Overseer shows Claude's groups. It
// reports errAgentDocumentChanged when document is no longer the open
// document, and agent.ErrCoordinationStale when App refused only because the
// coordination revision had moved on: the coordinator checks that revision
// first, so a refusal whose state carries another revision was refused for
// it alone.
func (o *agentOverseer) ReplaceTerminalGroups(
	ctx context.Context, groups []domain.TerminalGroup, document, sessionRevision, coordinationRevision uint64, basis agent.Basis,
) (agent.TerminalGroupsReplacement, error) {
	app := o.boundApp()
	if app == nil {
		return agent.TerminalGroupsReplacement{Error: "coordination service is unavailable"}, nil
	}
	result := app.replaceTerminalGroups(ctx, TerminalGroupReplacementPayload{
		TerminalGroups: domain.CloneTerminalGroups(groups), ExpectedSessionRevision: sessionRevision,
		ExpectedCoordinationRevision: coordinationRevision,
	}, domain.FacilityChangeActorAgent, agentTerminalGroupsLabel, document, o.holds(basis))
	switch {
	case !result.OK && result.Error == requestEnded:
		return agent.TerminalGroupsReplacement{}, context.Cause(ctx)
	case !result.OK && result.Error == pathCommandStale:
		return agent.TerminalGroupsReplacement{}, errAgentDocumentChanged
	}
	if !result.OK && result.CoordinationState != nil && result.CoordinationState.Revision != coordinationRevision {
		return agent.TerminalGroupsReplacement{}, agent.ErrCoordinationStale
	}
	return agent.TerminalGroupsReplacement{
		OK: result.OK, Error: result.Error, SessionRevision: result.SessionRevision, Session: result.Session,
	}, nil
}

// The live-play methods below run the App method the Overseer's controls
// call, with the payload they send (contracts/agent-tools.md § Live
// actions). Facility play and scene resets name the agent as their actor, so
// the device feed shows Claude (research R12). Each runs only while ctx has
// not ended by the time it holds coordinationCommandMu (see agentCommand).

// agentAppUnavailable answers a live-play call before bind or after the App
// is gone.
const agentAppUnavailable = "coordination service is unavailable"

// agentCommand runs command, an App command that does not take
// coordinationCommandMu itself, for the agent under that lock, so it waits
// for the Overseer's commands as theirs do. It runs command only while ctx,
// the agent call's request, has not ended once the lock is held, and
// reports whether it ran: a call cancelled while it waited never applies
// (FR-007).
func agentCommand[T any](app *App, ctx context.Context, command func() T) (T, bool) {
	app.coordinationCommandMu.Lock()
	defer app.coordinationCommandMu.Unlock()
	if ctx.Err() != nil {
		var zero T
		return zero, false
	}
	return command(), true
}

// agentLiveCommand is agentCommand for a live-play command, with
// requestEnded as the answer of one that did not run.
func agentLiveCommand[T any](app *App, ctx context.Context, command func() T, answer func(T) agent.LiveResult) agent.LiveResult {
	result, ran := agentCommand(app, ctx, command)
	if !ran {
		return agent.LiveResult{Error: requestEnded}
	}
	return answer(result)
}

// holds returns the check App runs under coordinationCommandMu before it
// applies a change decided on basis (agent.Basis): it reads the state
// afresh, so it sees every change committed before the lock was taken.
func (o *agentOverseer) holds(basis agent.Basis) func() bool {
	return func() bool { return basis.Holds(o.Snapshot()) }
}

func (o *agentOverseer) StartBroadcast(ctx context.Context) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, app.startBroadcastLocked, agentCoordinationResult)
}

func (o *agentOverseer) EndBroadcast(ctx context.Context) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, app.EndBroadcast, agentCoordinationResult)
}

// RequestTerminalActivation runs App.RequestTerminalActivation with the
// payload the Overseer's «В ЭФИР» builds from the canonical terminal.
func (o *agentOverseer) RequestTerminalActivation(ctx context.Context, terminalID string) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	payload, ok := agentLiveTerminalPayload(app, terminalID)
	if !ok {
		return agent.LiveResult{Error: fmt.Sprintf("terminal %q is not in the open session", terminalID)}
	}
	return agentLiveCommand(app, ctx, func() TerminalSwitchCommandResult {
		return app.requestTerminalActivationLocked(payload)
	}, agentTerminalSwitchResult)
}

func (o *agentOverseer) RequestTerminalClear(ctx context.Context) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, app.requestTerminalClearLocked, agentTerminalSwitchResult)
}

func (o *agentOverseer) ResolveTerminalSwitch(ctx context.Context, switchID string, choice domain.TerminalSwitchChoice) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, func() TerminalSwitchCommandResult {
		return app.resolveTerminalSwitchLocked(TerminalSwitchDecisionPayload{SwitchID: domain.SwitchID(switchID), Decision: choice})
	}, agentTerminalSwitchResult)
}

func (o *agentOverseer) ResolveCommandExecution(
	ctx context.Context, requestID string, decision domain.CommandExecutionDecision,
) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, func() ResolveCommandExecutionResult {
		return app.resolveCommandExecutionLocked(CommandExecutionDecisionPayload{RequestID: requestID, Decision: decision})
	}, func(result ResolveCommandExecutionResult) agent.LiveResult {
		return agent.LiveResult{OK: result.OK, Error: result.Error, Facility: result.FacilityResult}
	})
}

func (o *agentOverseer) ResolveTerminalNavigation(
	ctx context.Context, requestID string, decision domain.TerminalNavigationDecision,
) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, func() ResolveTerminalNavigationResult {
		return app.resolveTerminalNavigationLocked(TerminalNavigationDecisionPayload{RequestID: requestID, Decision: decision})
	}, func(result ResolveTerminalNavigationResult) agent.LiveResult {
		return agent.LiveResult{OK: result.OK, Error: result.Error}
	})
}

func (o *agentOverseer) ApplyFacilityDeviceTransition(ctx context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	app := o.boundApp()
	if app == nil {
		return facilityPlayContextEndedForApp(play.CorrelationID, play.ExpectedFacilityRevision)
	}
	return app.applyFacilityDeviceTransition(ctx, FacilityDeviceTransitionPayload{
		DeviceID: play.DeviceID, TransitionID: play.TransitionID,
		ExpectedFacilityRevision: play.ExpectedFacilityRevision, CorrelationID: play.CorrelationID,
	}, domain.FacilityChangeActorAgent, play.ExpectedDocument, o.holds(play.Basis))
}

func (o *agentOverseer) ForceFacilityDeviceState(ctx context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	app := o.boundApp()
	if app == nil {
		return facilityPlayContextEndedForApp(play.CorrelationID, play.ExpectedFacilityRevision)
	}
	return app.forceFacilityDeviceState(ctx, FacilityDeviceForcePayload{
		DeviceID: play.DeviceID, StateID: play.StateID,
		ExpectedFacilityRevision: play.ExpectedFacilityRevision, CorrelationID: play.CorrelationID,
	}, domain.FacilityChangeActorAgent, play.ExpectedDocument, o.holds(play.Basis))
}

func (o *agentOverseer) SetFacilityConditionActive(ctx context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	app := o.boundApp()
	if app == nil {
		return facilityPlayContextEndedForApp(play.CorrelationID, play.ExpectedFacilityRevision)
	}
	return app.setFacilityConditionActive(ctx, FacilityConditionActivePayload{
		ConditionID: play.ConditionID, Active: play.Active,
		ExpectedFacilityRevision: play.ExpectedFacilityRevision, CorrelationID: play.CorrelationID,
	}, domain.FacilityChangeActorAgent, play.ExpectedDocument, o.holds(play.Basis))
}

func (o *agentOverseer) ResetFacilityDevice(ctx context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	app := o.boundApp()
	if app == nil {
		return facilityPlayContextEndedForApp(play.CorrelationID, play.ExpectedFacilityRevision)
	}
	return app.resetFacilityDevice(ctx, FacilityDeviceResetPayload{
		DeviceID: play.DeviceID, ExpectedFacilityRevision: play.ExpectedFacilityRevision, CorrelationID: play.CorrelationID,
	}, domain.FacilityChangeActorAgent, play.ExpectedDocument)
}

func (o *agentOverseer) ResetScene(ctx context.Context, reset agent.SceneReset) domain.FacilityOperationResult {
	app := o.boundApp()
	if app == nil {
		return facilityPlayContextEndedForApp(reset.CorrelationID, reset.ExpectedFacilityRevision)
	}
	return app.resetScene(ctx, SceneResetPayload{
		ExpectedSessionRevision: reset.ExpectedSessionRevision, ExpectedFacilityRevision: reset.ExpectedFacilityRevision,
		CorrelationID: reset.CorrelationID,
	}, domain.FacilityChangeActorAgent, reset.ExpectedDocument)
}

// ResetCommandState runs the reset behind App.ResetCommandState, which
// refuses it when expectedDocument is no longer the open document.
func (o *agentOverseer) ResetCommandState(ctx context.Context, terminalID, commandID string, expectedDocument uint64) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	result := app.resetCommandState(ctx, ResetCommandStatePayload{TerminalID: terminalID, CommandID: commandID}, expectedDocument)
	return agent.LiveResult{OK: result.OK, Error: result.Error, Stale: !result.OK && result.Error == pathCommandStale}
}

// ResetFailedHack runs the reset behind App.ResetFailedHack with the payload
// the Overseer's «НОВАЯ ГОЛОВОЛОМКА» builds from the canonical terminal. The
// coordinator refuses it when the puzzle the players see is no longer
// decided.
func (o *agentOverseer) ResetFailedHack(ctx context.Context, terminalID string, decided agent.HackTarget) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	payload, ok := agentLiveTerminalPayload(app, terminalID)
	if !ok {
		return agent.LiveResult{Error: fmt.Sprintf("terminal %q is not in the open session", terminalID)}
	}
	expected := agentPuzzleExpectation(decided)
	return agentLiveCommand(app, ctx, func() CoordinationCommandResult {
		return app.resetFailedHack(payload, &expected)
	}, func(result CoordinationCommandResult) agent.LiveResult {
		return agent.LiveResult{OK: result.OK, Error: result.Error, Stale: agentHackStale(result.OK, result.Error)}
	})
}

// ForceHackSuccess runs the completion behind App.ForceHackSuccess, which the
// coordinator refuses when the puzzle the players see is no longer decided.
func (o *agentOverseer) ForceHackSuccess(ctx context.Context, decided agent.HackTarget) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	expected := agentPuzzleExpectation(decided)
	return agentLiveCommand(app, ctx, func() CommandResult {
		return app.forceHackSuccess(&expected)
	}, func(result CommandResult) agent.LiveResult {
		return agent.LiveResult{OK: result.OK, Error: result.Error, Stale: agentHackStale(result.OK, result.Error)}
	})
}

// agentPuzzleExpectation is the coordinator's form of the puzzle a hacking
// action was decided on; agentPuzzleStage is its inverse.
func agentPuzzleExpectation(decided agent.HackTarget) controlservice.PuzzleExpectation {
	return controlservice.PuzzleExpectation{
		TerminalID: decided.TerminalID,
		Puzzle: controlservice.ActivePuzzle{
			ID:     decided.PuzzleID,
			Solved: decided.Stage == agent.PuzzleSolved,
			Failed: decided.Stage == agent.PuzzleLockedOut,
		},
	}
}

// agentHackStale reports App's refusal of a hacking command decided on a
// puzzle the players no longer see.
func agentHackStale(ok bool, message string) bool {
	return !ok && message == controlservice.ErrHackStale.Error()
}

func (o *agentOverseer) SetActiveController(ctx context.Context, sessionID domain.LogicalSessionID) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, func() CoordinationCommandResult {
		return app.SetActiveController(string(sessionID))
	}, agentCoordinationResult)
}

func (o *agentOverseer) AssignCharacter(
	ctx context.Context, sessionID domain.LogicalSessionID, characterID domain.CharacterID,
) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, func() CoordinationCommandResult {
		return app.AssignCharacter(AssignmentPayload{SessionID: sessionID, CharacterID: characterID})
	}, agentCoordinationResult)
}

func (o *agentOverseer) ReleaseCharacter(ctx context.Context, sessionID domain.LogicalSessionID) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, func() CoordinationCommandResult {
		return app.ReleaseCharacter(string(sessionID))
	}, agentCoordinationResult)
}

func (o *agentOverseer) MoveCharacter(
	ctx context.Context, characterID domain.CharacterID, toSessionID domain.LogicalSessionID,
) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	return agentLiveCommand(app, ctx, func() CoordinationCommandResult {
		return app.MoveCharacter(MoveCharacterPayload{CharacterID: characterID, ToSessionID: toSessionID})
	}, agentCoordinationResult)
}

// RenameLogicalSession refuses, under coordinationCommandMu, a rename decided
// on a basis that moved: one applied without asking because no broadcast ran
// must not rename a player during a broadcast the GM started meanwhile.
func (o *agentOverseer) RenameLogicalSession(
	ctx context.Context, sessionID domain.LogicalSessionID, fallbackName string, basis agent.Basis,
) agent.LiveResult {
	app := o.boundApp()
	if app == nil {
		return agent.LiveResult{Error: agentAppUnavailable}
	}
	holds := o.holds(basis)
	return agentLiveCommand(app, ctx, func() CoordinationCommandResult {
		if !holds() {
			return app.coordinationFailure(pathCommandStale)
		}
		return app.RenameLogicalSession(LogicalSessionRenamePayload{SessionID: sessionID, FallbackName: fallbackName})
	}, agentCoordinationResult)
}

// sessionServiceUnavailable answers a session command before bind or after
// the App is gone, as App answers without a session service.
const sessionServiceUnavailable = "session service is unavailable"

// OpenSessionAt runs App.OpenSessionAt and, in the same command, loads the
// player configuration the session links, as the Overseer does right after
// it opens a session (see App.openSessionAtLinkingRoster).
func (o *agentOverseer) OpenSessionAt(ctx context.Context, path string, expectedAuthoringRevision uint64) agent.SessionFile {
	app := o.boundApp()
	if app == nil {
		return agent.SessionFile{Error: sessionServiceUnavailable}
	}
	return agentSessionFile(app.openSessionAtLinkingRoster(ctx, path, expectedAuthoringRevision))
}

// ReadSessionAt runs App.ReadSessionAt.
func (o *agentOverseer) ReadSessionAt(path string) agent.SessionFile {
	app := o.boundApp()
	if app == nil {
		return agent.SessionFile{Error: sessionServiceUnavailable}
	}
	return agentSessionFile(app.ReadSessionAt(path))
}

// CreateSessionAt runs App.CreateSessionAt.
func (o *agentOverseer) CreateSessionAt(ctx context.Context, path, name string, expectedAuthoringRevision uint64) agent.SessionFile {
	app := o.boundApp()
	if app == nil {
		return agent.SessionFile{Error: sessionServiceUnavailable}
	}
	return agentSessionFile(app.createSessionAt(ctx, path, name, expectedAuthoringRevision))
}

func agentSessionFile(result sessionservice.SessionResult) agent.SessionFile {
	return agent.SessionFile{
		OK: result.OK, Error: result.Error, BroadcastRunning: result.Error == sessionChangeDuringBroadcast,
		Stale: result.Error == pathCommandStale, Path: result.FilePath, Session: result.Session,
	}
}

// OpenPlayerConfigAt runs App.OpenPlayerConfigAt.
func (o *agentOverseer) OpenPlayerConfigAt(ctx context.Context, path string, expectedAuthoringRevision uint64) agent.PlayerConfigFile {
	app := o.boundApp()
	if app == nil {
		return agent.PlayerConfigFile{Error: "player config service is unavailable"}
	}
	return agentPlayerConfigFile(app.openPlayerConfigAt(ctx, path, expectedAuthoringRevision))
}

// CreatePlayerConfigAt runs App.CreatePlayerConfigAt.
func (o *agentOverseer) CreatePlayerConfigAt(
	ctx context.Context, path, name string, expectedAuthoringRevision uint64,
) agent.PlayerConfigFile {
	app := o.boundApp()
	if app == nil {
		return agent.PlayerConfigFile{Error: "player config service is unavailable"}
	}
	return agentPlayerConfigFile(app.createPlayerConfigAt(ctx, path, name, expectedAuthoringRevision))
}

func agentPlayerConfigFile(result PlayerConfigCommandResult) agent.PlayerConfigFile {
	file := agent.PlayerConfigFile{
		OK: result.OK, Error: result.Error, BroadcastRunning: result.Error == playerConfigChangeDuringBroadcast,
		Stale: result.Error == pathCommandStale,
	}
	if result.Config != nil {
		file.Path = result.Config.FilePath
	}
	if result.Session != nil {
		file.Reference = result.Session.PlayerConfig
	}
	if state := domain.CloneMasterCoordinationState(result.State); state != nil {
		file.Roster = state.Roster
	}
	return file
}

// SavedSession waits, until ctx ends, for the session service's ordered
// saves of the open session, then reads the session's file. The session and
// the file are read after the wait, without a lock between them: a save that
// lands in between makes them differ, and the pack refuses to write.
func (o *agentOverseer) SavedSession(ctx context.Context) (agent.SavedSession, error) {
	app := o.boundApp()
	if app == nil {
		return agent.SavedSession{}, errors.New(sessionServiceUnavailable)
	}
	sessions, ok := app.deps.Sessions.(sessionSaveWaiter)
	if !ok {
		return agent.SavedSession{}, errors.New("session service cannot wait for saves")
	}
	if err := sessions.WaitSaved(ctx); err != nil {
		return agent.SavedSession{}, fmt.Errorf("wait for the session's saves: %w", err)
	}
	active := sessions.Snapshot()
	if active.Path == "" || active.Session == nil {
		return agent.SavedSession{}, errors.New("no session is open")
	}
	data, err := o.files.Read(active.Path)
	if err != nil {
		return agent.SavedSession{}, fmt.Errorf("read the session file: %w", err)
	}
	return agent.SavedSession{
		Path: active.Path, Session: domain.CloneSession(*active.Session),
		Document: active.Activation, AuthoringRevision: active.AuthoringRevision, File: data,
	}, nil
}

// WriteRunCard writes a run card atomically with session.Storage.WriteAtomic,
// unless ctx has ended.
func (o *agentOverseer) WriteRunCard(ctx context.Context, path string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write the run card: %w", err)
	}
	if err := o.files.WriteAtomic(path, data); err != nil {
		return fmt.Errorf("write the run card: %w", err)
	}
	return nil
}

// The character methods below run the App method the Overseer's character
// editor calls, with the payload it sends. Each reports
// agent.ErrCoordinationStale as ReplaceTerminalGroups does: the coordinator
// checks the expected revision first, so a refusal whose state carries
// another revision was refused for it alone.

// AddCharacter runs App.AddCharacter.
func (o *agentOverseer) AddCharacter(
	ctx context.Context, profile agent.CharacterProfile, coordinationRevision uint64,
) (agent.CharacterChange, error) {
	return o.changeCharacter(ctx, coordinationRevision, func(app *App) CoordinationCommandResult {
		return app.AddCharacter(CharacterCreatePayload{
			Name: profile.Name, Intelligence: profile.Intelligence, HackerPerkAvailable: new(profile.HackerPerkAvailable),
			ExpectedRevision: coordinationRevision,
		})
	})
}

// UpdateCharacter runs App.UpdateCharacter.
func (o *agentOverseer) UpdateCharacter(
	ctx context.Context, characterID domain.CharacterID, profile agent.CharacterProfile, coordinationRevision uint64,
) (agent.CharacterChange, error) {
	return o.changeCharacter(ctx, coordinationRevision, func(app *App) CoordinationCommandResult {
		return app.UpdateCharacter(CharacterUpdatePayload{
			CharacterID: characterID, Name: profile.Name, Intelligence: profile.Intelligence,
			HackerPerkAvailable: new(profile.HackerPerkAvailable), ExpectedRevision: coordinationRevision,
		})
	})
}

// DeleteCharacter runs App.DeleteCharacter.
func (o *agentOverseer) DeleteCharacter(
	ctx context.Context, characterID domain.CharacterID, coordinationRevision uint64,
) (agent.CharacterChange, error) {
	return o.changeCharacter(ctx, coordinationRevision, func(app *App) CoordinationCommandResult {
		return app.DeleteCharacter(CharacterDeletePayload{CharacterID: characterID, ExpectedRevision: coordinationRevision})
	})
}

// changeCharacter runs change as an agentCommand. A change that did not run
// because ctx ended reports the context's error, which RetryCoordination
// never retries.
func (o *agentOverseer) changeCharacter(
	ctx context.Context, coordinationRevision uint64, change func(*App) CoordinationCommandResult,
) (agent.CharacterChange, error) {
	app := o.boundApp()
	if app == nil {
		return agent.CharacterChange{Error: agentAppUnavailable}, nil
	}
	result, ran := agentCommand(app, ctx, func() CoordinationCommandResult { return change(app) })
	if !ran {
		return agent.CharacterChange{}, context.Cause(ctx)
	}
	return agentCharacterChange(result, coordinationRevision)
}

func agentCharacterChange(result CoordinationCommandResult, coordinationRevision uint64) (agent.CharacterChange, error) {
	if !result.OK && result.State != nil && result.State.Revision != coordinationRevision {
		return agent.CharacterChange{}, agent.ErrCoordinationStale
	}
	change := agent.CharacterChange{OK: result.OK, Error: result.Error}
	if state := domain.CloneMasterCoordinationState(result.State); state != nil {
		change.Roster = state.Roster
	}
	return change, nil
}

// agentLiveTerminalPayload builds the LiveTerminalPayload the Overseer sends
// for terminalID from the canonical session: its ID, name, menu, hacking
// level, and intro text.
func agentLiveTerminalPayload(app *App, terminalID string) (LiveTerminalPayload, bool) {
	sessions, ok := app.deps.Sessions.(sessionSnapshotService)
	if !ok {
		return LiveTerminalPayload{}, false
	}
	terminal := terminalForSessionState(sessions.Snapshot().Session, terminalID)
	if terminal == nil {
		return LiveTerminalPayload{}, false
	}
	return LiveTerminalPayload{
		TerminalID: terminal.ID, TerminalName: terminal.Name, Tree: domain.CloneContentNode(terminal.Root),
		HackLevel: terminal.HackLevel, IntroText: terminal.IntroText,
	}, true
}

func agentCoordinationResult(result CoordinationCommandResult) agent.LiveResult {
	return agent.LiveResult{OK: result.OK, Error: result.Error}
}

// agentTerminalSwitchResult reports a switch that waits for the progress
// decision with its switch ID.
func agentTerminalSwitchResult(result TerminalSwitchCommandResult) agent.LiveResult {
	live := agent.LiveResult{OK: result.OK, Error: result.Error}
	if result.OK && result.Status == "decision-required" {
		live.SwitchID = string(result.SwitchID)
	}
	return live
}

// agentPublicAccessState maps the desktop public-access state to its
// redacted agent form.
func agentPublicAccessState(state string) agent.PublicAccessState {
	switch state {
	case "starting":
		return agent.PublicAccessStarting
	case "ready":
		return agent.PublicAccessOn
	case "stopping":
		return agent.PublicAccessStopping
	case "error":
		return agent.PublicAccessFailed
	default:
		return agent.PublicAccessOff
	}
}

// agentPlayerAddresses lists the LAN address and, while public access is
// ready, the public link.
func agentPlayerAddresses(info *domain.ServerInfo, access PublicAccessStatus) []string {
	var addresses []string
	if info != nil {
		local := info.LocalURL
		if local == "" && !info.Tunnel {
			local = info.URL
		}
		if local != "" {
			addresses = append(addresses, local)
		}
	}
	if access.State == "ready" && access.PublicURL != "" && !slices.Contains(addresses, access.PublicURL) {
		addresses = append(addresses, access.PublicURL)
	}
	return addresses
}

// registerAgentTools registers a handler for every catalogue tool on
// service, in catalogue order. Every handler reaches the App only through
// overseer, and the file tools only paths that files permits.
func registerAgentTools(
	service *agent.Service, overseer agent.Overseer, manifest *playbooks.Manifest, applicationVersion string, files agent.PathRules,
) error {
	skills := manifest.Skills()
	names := make([]string, 0, len(skills))
	for _, skill := range skills {
		names = append(names, skill.Name)
	}
	tools := []struct {
		name    string
		handler agent.Handler
	}{
		{"get_status", agent.GetStatus(overseer, agent.StatusInfo{ApplicationVersion: applicationVersion, Playbooks: names})},
		{"get_session_overview", agent.GetSessionOverview(overseer)},
		{"get_terminal", agent.GetTerminal},
		{"get_facility", agent.GetFacility},
		{"preview_terminal", agent.PreviewTerminal(overseer)},
		{"inspect_dependencies", agent.InspectDependencies(overseer)},
		{"get_situation", agent.GetSituation(overseer)},
		{"list_player_actions", agent.ListPlayerActions},
		{"list_characters", agent.ListCharacters},
		{"wait_for_game_event", agent.WaitForGameEvent(overseer)},
		{"check_session", agent.CheckSession(overseer)},
		{"apply_authoring_changes", agent.ApplyAuthoringChanges(overseer)},
		{"replace_terminal_groups", agent.ReplaceTerminalGroups(overseer)},
		{"open_session", agent.OpenSession(overseer, files)},
		{"create_session", agent.CreateSession(overseer, files)},
		{"open_player_config", agent.OpenPlayerConfig(overseer, files)},
		{"create_player_config", agent.CreatePlayerConfig(overseer, files)},
		{"write_handout_pack", agent.WriteHandoutPack(overseer, files)},
		{"perform_live_action", agent.PerformLiveAction(overseer)},
		{"change_character", agent.ChangeCharacter(overseer)},
	}
	for _, tool := range tools {
		if err := service.Register(tool.name, tool.handler); err != nil {
			return err
		}
	}
	return nil
}
