package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

// PerformLiveAction returns the perform_live_action handler
// (contracts/agent-tools.md #19 and § Live actions). Each action validates
// its arguments against the snapshot, describes every effect in Russian
// (FR-034), captures the guard of the state it depends on (FR-029), and
// makes exactly the App call the Overseer makes, through the port (FR-028).
//
// During a broadcast every action waits for the GM (rule C); device resets,
// the scene reset, command-state resets, and failed-hack resets always wait
// (rule D), and so does starting the broadcast (rule E). Otherwise the
// action applies at once, and App's own preconditions decide: an action App
// refuses for want of a broadcast reports NO_BROADCAST. The player and
// character actions apply the coordinator's own preconditions to the call's
// snapshot first, so the GM is never asked to confirm a change App refuses.
func PerformLiveAction(overseer Overseer) Handler {
	return func(ctx context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.PerformLiveActionRequest)
		if len(request.GetThen()) > 0 {
			return performLiveBatch(ctx, overseer, call, request)
		}
		basis := new(Basis)
		live := liveBuilder{overseer: overseer, snapshot: call.Snapshot, correlationID: call.CorrelationID, basis: basis}
		action, err := live.prepare(request)
		if err != nil {
			return Reply{}, err
		}
		call.Action = action.name
		call.TargetIDs = action.targets
		apply := func(ctx context.Context, current Snapshot) (proto.Message, error) {
			result, err := action.run(ctx, current)
			if err != nil {
				return nil, err
			}
			result.Outcome = &agentv1.ActionOutcome{Effects: action.effects}
			result.Situation = buildSituation(overseer, call.actions, overseer.Snapshot())
			return result, nil
		}
		if action.always || call.Snapshot.Broadcasting() {
			return NeedConfirmation(Confirmation{
				Headline: action.headline,
				Effects:  action.effects,
				Guard:    action.guard,
				Apply:    apply,
				// A STALE or WITHDRAWN action returns the situation it met
				// (US4/AC4).
				Unapplied: func(current Snapshot) proto.Message {
					return &agentv1.LiveActionResult{Situation: buildSituation(overseer, call.actions, current)}
				},
			}), nil
		}
		*basis = NoBroadcastBasis(call.Snapshot)
		result, err := apply(ctx, call.Snapshot)
		switch {
		case basis.Moved():
			// A broadcast started before App applied it: nothing applied.
			return Reply{}, errDecideAgain
		case err != nil:
			return Reply{}, err
		}
		return Immediate(result), nil
	}
}

// The Russian words that several live actions' refusals and effect lines
// share.
const (
	// liveNothingChanged closes a refusal that changed nothing.
	liveNothingChanged = "Ничего не изменено."
	// liveConditionWord starts the effect line of a fault.
	liveConditionWord = "Неисправность "
	// liveOfTerminalWord joins a command to its terminal.
	liveOfTerminalWord = " терминала "
	// liveControllerWord names the controller in effect lines.
	liveControllerWord = "Управляющий"
	// liveBecomesObserver follows a player who becomes an observer.
	liveBecomesObserver = " станет наблюдателем"
	// liveNoCharacter is the state of a player without a character.
	liveNoCharacter = "без персонажа"
	// livePlayerWord starts the effect line of a player.
	livePlayerWord = "Игрок "
)

// maxLiveActions caps the actions of one perform_live_action call: the
// action itself and up to seven in then (contracts/agent-tools.md § Size
// limits).
const maxLiveActions = 8

// performLiveBatch serves a call that carries several actions of one GM
// request in then (US4, FR-034). Every action is validated and described on
// the call's snapshot as the earlier actions leave it (see
// withoutDecidedRequest), and one confirmation names them all, in order,
// under the guards of every one: a change any of them depends on while it
// waits withdraws it, and nothing applies. Once the GM confirms, they apply
// in order; see applyLiveBatch. A batch asks when any of its actions would
// ask alone.
func performLiveBatch(ctx context.Context, overseer Overseer, call *Call, request *agentv1.PerformLiveActionRequest) (Reply, error) {
	requests := liveBatch(request)
	if len(requests) > maxLiveActions {
		return Reply{}, Refuse(&agentv1.AgentError{
			Code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED,
			Message: fmt.Sprintf("В одном вызове не больше %d действий: само действие и до %d в then. Ничего не изменено.",
				maxLiveActions, maxLiveActions-1),
			Limit: "liveActions",
		})
	}
	basis := new(Basis)
	live := liveBuilder{overseer: overseer, snapshot: call.Snapshot, correlationID: call.CorrelationID, basis: basis}
	ask := call.Snapshot.Broadcasting()
	plan, err := prepareLiveBatch(live, requests)
	if err != nil {
		return Reply{}, err
	}
	ask = ask || plan.always
	// The record names the actions and their targets only once every one
	// is prepared, as one action's does.
	call.Action, call.TargetIDs = strings.Join(plan.names, ","), append(call.TargetIDs, plan.targets...)
	apply := func(ctx context.Context, current Snapshot) (proto.Message, error) {
		return applyLiveBatch(ctx, overseer, call, requests, plan.actions, current, basis)
	}
	if !ask {
		*basis = NoBroadcastBasis(call.Snapshot)
		result, err := apply(ctx, call.Snapshot)
		switch {
		case err != nil && basis.Moved():
			// A broadcast started before App applied the first action:
			// nothing applied. One that starts later stops the batch, as
			// a change someone else makes does.
			return Reply{}, errDecideAgain
		case err != nil:
			return Reply{}, err
		}
		return Immediate(result), nil
	}
	return NeedConfirmation(Confirmation{
		Headline: fmt.Sprintf("Выполнить действия по порядку (%d)", len(plan.actions)),
		Effects:  plan.effects,
		Guard:    plan.guards[0].And(plan.guards[1:]...),
		Apply:    apply,
		Unapplied: func(current Snapshot) proto.Message {
			return &agentv1.LiveActionResult{Situation: buildSituation(overseer, call.actions, current)}
		},
	}), nil
}

// liveBatchPlan is a batch of live actions prepared on the call's snapshot
// as the earlier actions leave it; see prepareLiveBatch.
type liveBatchPlan struct {
	// actions, names, and guards follow the batch's order. Each guard
	// reads a state as the earlier actions are foreseen to leave it.
	actions []liveAction
	names   []string
	guards  []DependencyGuard
	// targets and effects are those of every action, in order, each
	// action's effects after its numbered headline.
	targets []string
	effects []string
	// always is set when an action asks even without a broadcast.
	always bool
}

// prepareLiveBatch validates and describes each action of requests on the
// snapshot of live as the earlier actions are foreseen to leave it (see
// afterLive). It refuses the batch at the first action that cannot be
// foreseen or prepared.
func prepareLiveBatch(live liveBuilder, requests []*agentv1.PerformLiveActionRequest) (liveBatchPlan, error) {
	plan := liveBatchPlan{
		actions: make([]liveAction, len(requests)),
		names:   make([]string, len(requests)),
		guards:  make([]DependencyGuard, len(requests)),
	}
	// foreseen maps a state to the one the actions prepared so far are
	// foreseen to leave. hackChanged is whether they change the hack App
	// shows players or move the players away from it; hackUnknown, whether
	// the state no longer tells which hack players then see.
	foreseen := func(s Snapshot) Snapshot { return s }
	hackChanged, hackUnknown := false, false
	for index, single := range requests {
		if err := liveBatchOrderError(index, len(requests), single, hackChanged, hackUnknown); err != nil {
			return liveBatchPlan{}, err
		}
		action, err := live.prepare(single)
		if err != nil {
			return liveBatchPlan{}, batchActionError(index, len(requests), "", err)
		}
		plan.actions[index], plan.names[index], plan.guards[index] = action, action.name, action.guard.Through(foreseen)
		before := foreseen
		foreseen = func(s Snapshot) Snapshot { return afterLive(before(s), single) }
		next := afterLive(live.snapshot, single)
		changed, unknown := hackAfter(live.snapshot, next, single)
		hackChanged, hackUnknown = hackChanged || changed, hackUnknown || unknown
		live.snapshot = next
		plan.targets = append(plan.targets, action.targets...)
		plan.effects = append(plan.effects, fmt.Sprintf("Действие %d: %s", index+1, action.headline))
		plan.effects = append(plan.effects, action.effects...)
		plan.always = plan.always || action.always
	}
	return plan, nil
}

// liveBatchOrderError refuses single, the action at index of a batch of
// count actions, when what it depends on cannot be foreseen after the
// actions before it: a broadcast start or end that is not the last action,
// or an action that depends on a hack the earlier ones change or leave
// unknown (hackChanged, hackUnknown; see hackAfter).
func liveBatchOrderError(index, count int, single *agentv1.PerformLiveActionRequest, hackChanged, hackUnknown bool) error {
	if index < count-1 && changesBroadcast(single) {
		return batchActionError(index, count, "", Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
			"запуск или конец трансляции должен быть последним действием вызова: что после него увидят игроки, "+
				"заранее неизвестно. Ничего не изменено."))
	}
	if hackAction, terminalChange := hackDependence(single); (hackChanged && hackAction) || (hackUnknown && terminalChange) {
		return batchActionError(index, count, "", Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
			"оно зависит от взлома, который изменит предыдущее действие, а каким он станет, заранее неизвестно. "+
				"Передайте это действие отдельным вызовом. Ничего не изменено."))
	}
	return nil
}

// afterLive returns s as request is foreseen to leave it, for describing
// and guarding the later actions of a batch (FR-034):
//   - a decided player request no longer waits; approving a navigation or
//     «НАЗАД» request moves the players along the «НАЗАД» route;
//   - showing or clearing a terminal moves them, cancels the waiting player
//     requests, and drops the route;
//   - a forced hack success solves the puzzle;
//   - the controller, the characters' holders, and the players' names change
//     as the coordinator changes them.
//
// Nothing else is foreseen. What players would see of a device change is
// App's to compute, so a later action that an earlier device change affects
// stops when it applies; the hack players see after a move or a hack reset
// is unknown (see hackAfter).
func afterLive(s Snapshot, request *agentv1.PerformLiveActionRequest) Snapshot {
	switch action := request.GetAction().(type) {
	case *agentv1.PerformLiveActionRequest_DecidePlayerRequest:
		requestID := strings.TrimSpace(action.DecidePlayerRequest.GetRequestId())
		var navigation *domain.MasterPendingTerminalNavigation
		if s.Coordination != nil && s.Coordination.PendingTerminalNavigation != nil &&
			s.Coordination.PendingTerminalNavigation.RequestID == requestID {
			navigation = s.Coordination.PendingTerminalNavigation
		}
		s = withoutDecidedRequest(s, requestID)
		if navigation == nil || action.DecidePlayerRequest.GetDecision() != agentv1.RequestDecision_REQUEST_DECISION_APPROVE {
			return s
		}
		route := slices.Clone(s.ReturnRoute)
		if navigation.Direction == domain.TerminalNavigationReturn {
			route = route[:max(len(route)-1, 0)]
		} else {
			route = append(route, navigation.SourceTerminalID)
		}
		s = shownTerminal(s, navigation.TargetTerminalID)
		s.ReturnRoute = route
	case *agentv1.PerformLiveActionRequest_ActivateTerminal:
		s = shownTerminal(s, strings.TrimSpace(action.ActivateTerminal.GetTerminalId()))
		s = withoutWaitingRequests(s)
	case *agentv1.PerformLiveActionRequest_ClearTerminal:
		s = withoutWaitingRequests(shownTerminal(s, ""))
	case *agentv1.PerformLiveActionRequest_ForceHackSuccess:
		if s.PuzzleID != "" {
			s.PuzzleStage = PuzzleSolved
		}
	case *agentv1.PerformLiveActionRequest_SetController:
		s = withPlayers(s, func(players *players) {
			players.control(domain.LogicalSessionID(strings.TrimSpace(action.SetController.GetLogicalSessionId())))
		})
	case *agentv1.PerformLiveActionRequest_AssignCharacter:
		s = withPlayers(s, func(players *players) {
			players.claim(domain.CharacterID(strings.TrimSpace(action.AssignCharacter.GetCharacterId())),
				domain.LogicalSessionID(strings.TrimSpace(action.AssignCharacter.GetLogicalSessionId())), true)
		})
	case *agentv1.PerformLiveActionRequest_ReleaseCharacter:
		s = withPlayers(s, func(players *players) {
			players.release(domain.LogicalSessionID(strings.TrimSpace(action.ReleaseCharacter.GetLogicalSessionId())))
		})
	case *agentv1.PerformLiveActionRequest_MoveCharacter:
		s = withPlayers(s, func(players *players) {
			players.claim(domain.CharacterID(strings.TrimSpace(action.MoveCharacter.GetCharacterId())),
				domain.LogicalSessionID(strings.TrimSpace(action.MoveCharacter.GetDestinationSessionId())), false)
		})
	case *agentv1.PerformLiveActionRequest_RenameLogicalSession:
		id := domain.LogicalSessionID(strings.TrimSpace(action.RenameLogicalSession.GetLogicalSessionId()))
		if name, err := controlservice.CheckRenameLogicalSession(s.Coordination, id, action.RenameLogicalSession.GetFallbackName()); err == nil {
			s = withPlayers(s, func(players *players) { players.rename(id, name) })
		}
	}
	return s
}

// players is the coordination state of a snapshot that afterLive changes
// for the player actions, as the coordinator changes it.
type players struct {
	state *domain.MasterCoordinationState
}

// withPlayers returns s with its players changed by change.
func withPlayers(s Snapshot, change func(*players)) Snapshot {
	s.Coordination = domain.CloneMasterCoordinationState(s.Coordination)
	if s.Coordination != nil {
		change(&players{state: s.Coordination})
	}
	return s
}

func (p *players) controller() domain.LogicalSessionID {
	if p.state.Broadcast == nil || p.state.Broadcast.ControllerSessionID == nil {
		return ""
	}
	return *p.state.Broadcast.ControllerSessionID
}

// control makes id, or nobody for "", the controller; the previous one
// observes.
func (p *players) control(id domain.LogicalSessionID) {
	if p.state.Broadcast == nil {
		return
	}
	for index := range p.state.Sessions {
		session := &p.state.Sessions[index]
		switch {
		case session.ID == id:
			session.Role = domain.PlayerRoleActive
		case session.Role == domain.PlayerRoleActive:
			session.Role = domain.PlayerRoleObserver
		}
	}
	p.state.Broadcast.ControllerSessionID = nil
	if id != "" {
		p.state.Broadcast.ControllerSessionID = &id
	}
}

// claim gives character id to holder: its previous holder loses it, and
// control with it. The holder observes, or, with mayControl, controls when
// nobody does and it is connected, as an assignment does.
func (p *players) claim(id domain.CharacterID, holder domain.LogicalSessionID, mayControl bool) {
	name := string(id)
	for index := range p.state.Roster {
		if entry := &p.state.Roster[index]; entry.ID == id {
			name, entry.ClaimedBySessionID = entry.Name, &holder
		}
	}
	controller := p.controller()
	for index := range p.state.Sessions {
		session := &p.state.Sessions[index]
		switch {
		case session.ID == holder:
			session.Character = &domain.PlayerCharacter{ID: id, Name: name}
			session.Role = domain.PlayerRoleObserver
			if mayControl && controller == "" && session.Connected {
				controller = holder
			}
		case session.Character != nil && session.Character.ID == id:
			session.Character, session.Role = nil, domain.PlayerRoleUnassigned
			if session.ID == controller {
				controller = ""
			}
		}
	}
	p.control(controller)
}

// release frees the character of id, which loses control with it.
func (p *players) release(id domain.LogicalSessionID) {
	controller := p.controller()
	for index := range p.state.Sessions {
		session := &p.state.Sessions[index]
		if session.ID != id || session.Character == nil {
			continue
		}
		for entry := range p.state.Roster {
			if p.state.Roster[entry].ID == session.Character.ID {
				p.state.Roster[entry].ClaimedBySessionID = nil
			}
		}
		session.Character, session.Role = nil, domain.PlayerRoleUnassigned
		if id == controller {
			controller = ""
		}
	}
	p.control(controller)
}

func (p *players) rename(id domain.LogicalSessionID, name string) {
	for index := range p.state.Sessions {
		if p.state.Sessions[index].ID == id {
			p.state.Sessions[index].FallbackName = name
		}
	}
}

// withoutDecidedRequest returns s without the waiting player request
// requestID.
func withoutDecidedRequest(s Snapshot, requestID string) Snapshot {
	s.Coordination = domain.CloneMasterCoordinationState(s.Coordination)
	if s.Coordination == nil {
		return s
	}
	if pending := s.Coordination.PendingCommandExecution; pending != nil && pending.RequestID == requestID {
		s.Coordination.PendingCommandExecution = nil
	}
	if pending := s.Coordination.PendingTerminalNavigation; pending != nil && pending.RequestID == requestID {
		s.Coordination.PendingTerminalNavigation = nil
	}
	return s
}

// withoutWaitingRequests returns s as the coordinator leaves it when the GM
// shows or clears a terminal: no player request waits and «НАЗАД» returns
// nowhere.
func withoutWaitingRequests(s Snapshot) Snapshot {
	s.Coordination = domain.CloneMasterCoordinationState(s.Coordination)
	if s.Coordination != nil {
		s.Coordination.PendingCommandExecution = nil
		s.Coordination.PendingTerminalNavigation = nil
		s.Coordination.PendingSwitch = nil
	}
	s.ReturnRoute = nil
	return s
}

// shownTerminal returns s with the players on terminal id, or none for "",
// and no hack known there.
func shownTerminal(s Snapshot, id string) Snapshot {
	s.Coordination = domain.CloneMasterCoordinationState(s.Coordination)
	if s.Coordination == nil || s.Coordination.Broadcast == nil {
		return s
	}
	s.Coordination.Broadcast.ActiveTerminalID = nil
	if id != "" {
		s.Coordination.Broadcast.ActiveTerminalID = &id
	}
	s.Coordination.TerminalNavigationNotice = nil
	s.PuzzleID, s.PuzzleStage = "", PuzzleInProgress
	return s
}

// changesBroadcast reports whether request starts or ends the broadcast,
// which afterLive does not foresee: a new broadcast's ID and terminal are
// App's, and no terminal is shown after one ends.
func changesBroadcast(request *agentv1.PerformLiveActionRequest) bool {
	switch request.GetAction().(type) {
	case *agentv1.PerformLiveActionRequest_StartBroadcast, *agentv1.PerformLiveActionRequest_StopBroadcast:
		return true
	}
	return false
}

// hackDependence reports whether request depends on the hack players see:
// hackAction when it reads the hack App shows them, as a hack action does,
// and terminalChange when it keeps or discards the hack the state names,
// as a terminal change does.
func hackDependence(request *agentv1.PerformLiveActionRequest) (hackAction, terminalChange bool) {
	switch request.GetAction().(type) {
	case *agentv1.PerformLiveActionRequest_ResetFailedHack, *agentv1.PerformLiveActionRequest_ForceHackSuccess:
		return true, false
	case *agentv1.PerformLiveActionRequest_ActivateTerminal, *agentv1.PerformLiveActionRequest_ClearTerminal:
		return false, true
	}
	return false, false
}

// hackAfter reports what request, which leaves before as after, leaves
// known of the hack players see. changed: the hack App shows them is no
// longer the one a later hack action would be described on. unknown: the
// state no longer tells which hack they see, after a move or a reset that
// starts a new puzzle. A forced success is foreseen (afterLive).
func hackAfter(before, after Snapshot, request *agentv1.PerformLiveActionRequest) (changed, unknown bool) {
	switch request.GetAction().(type) {
	case *agentv1.PerformLiveActionRequest_ResetFailedHack:
		return true, true
	case *agentv1.PerformLiveActionRequest_ForceHackSuccess:
		return true, false
	}
	// A cleared screen shows no hack, so nothing about it is unknown.
	moved := after.ActiveTerminalID() != before.ActiveTerminalID()
	return moved, moved && after.ActiveTerminalID() != ""
}

// liveBatch splits a call with then into one request per action, in order.
func liveBatch(request *agentv1.PerformLiveActionRequest) []*agentv1.PerformLiveActionRequest {
	first := proto.CloneOf(request)
	first.Then = nil
	requests := []*agentv1.PerformLiveActionRequest{first}
	for _, next := range request.GetThen() {
		single := &agentv1.PerformLiveActionRequest{}
		source := next.ProtoReflect()
		if field := source.WhichOneof(source.Descriptor().Oneofs().ByName("action")); field != nil {
			target := single.ProtoReflect()
			target.Set(target.Descriptor().Fields().ByName(field.Name()), source.Get(field))
		}
		requests = append(requests, single)
	}
	return requests
}

// applyLiveBatch applies the confirmed actions of a batch in order. The
// first applies on current, where the batch's guard held. Before each later
// one, its own guard is checked on a fresh snapshot in which the facility
// and session revisions the earlier actions advanced read as before them,
// so only a change someone else made fails it. The action is then prepared
// again on that snapshot, at those revisions, and applied only when it
// describes exactly what the GM confirmed, what players would see included.
// An action that fails, or that the earlier ones made impossible or
// changed, stops the batch: the
// earlier actions stay applied, and the result reports how many did, as a
// CONFIRMED outcome that did not apply in full (FR-036).
func applyLiveBatch(
	ctx context.Context, overseer Overseer, call *Call,
	requests []*agentv1.PerformLiveActionRequest, actions []liveAction, current Snapshot, basis *Basis,
) (answer proto.Message, _ error) {
	base := call.Snapshot
	batch := &liveBatchRun{
		overseer: overseer, call: call, requests: requests, actions: actions, basis: basis, base: base,
		chain: batchRevisions{facility: base.FacilityRevision(), session: base.SessionRevision},
	}
	defer batch.recoverPanic(&answer)
	for index, action := range actions {
		if index > 0 {
			var stopped *agentv1.LiveActionResult
			if action, current, stopped = batch.recheck(ctx, index, action); stopped != nil {
				return stopped, nil
			}
		}
		result, err := action.run(ctx, current)
		if err != nil {
			return batch.refused(ctx, index, action, err)
		}
		batch.record(action, result)
	}
	return batch.finished(), nil
}

// liveBatchRun is the state of applyLiveBatch: the batch it applies and what
// its applied actions have changed so far.
type liveBatchRun struct {
	overseer Overseer
	call     *Call
	requests []*agentv1.PerformLiveActionRequest
	actions  []liveAction
	basis    *Basis
	// base is the call's snapshot, on which the batch's guards were
	// captured.
	base Snapshot
	// chain holds the revisions the applied actions reached.
	chain   batchRevisions
	effects []string
	last    *agentv1.LiveActionResult
	// facility is the newest facility result of the applied actions.
	facility *privatev1.FacilityOperationResult
	applied  int
}

// recoverPanic ends a batch that panicked after an action applied; defer
// it directly. A later action that panics stops the batch like one that
// fails, or the result and its record would deny the changes that stay
// (SC-008). A panic before anything applied ends the call as any panic
// does. One after every action applied can only come from reading the
// situation, so the result goes without it.
func (r *liveBatchRun) recoverPanic(answer *proto.Message) {
	if r.applied == 0 || recover() == nil {
		return
	}
	if r.applied == len(r.actions) {
		r.last.FacilityResult = r.facility
		r.last.Outcome = &agentv1.ActionOutcome{Effects: r.effects}
		r.last.AppliedActions = uint32(r.applied)
		r.last.Situation = nil
		*answer = r.last
		return
	}
	// The panic may have come from reading the situation, so the
	// result goes without it.
	*answer = stoppedBatch(r.applied, r.actions, r.effects, r.facility, errPanicked)
}

// recheck checks action, the later action at index, before it applies: its
// own guard on a fresh snapshot in which the revisions the earlier actions
// advanced read as before them, and its description prepared again on that
// snapshot against the one the GM confirmed. It returns the action as it
// will apply and the snapshot it applies on, or the result of the batch
// stopped before it.
func (r *liveBatchRun) recheck(ctx context.Context, index int, action liveAction) (liveAction, Snapshot, *agentv1.LiveActionResult) {
	if ctx.Err() != nil {
		// The request ended, access stopped, or the application
		// quits (FR-007).
		return action, Snapshot{}, r.stopped(index, errBatchStopped())
	}
	current := r.overseer.Snapshot()
	if !holdsSafely(action.guard, r.chain.view(r.base, current)) {
		return action, current, r.stopped(index, errGuardStale())
	}
	live := liveBuilder{overseer: r.overseer, snapshot: current, correlationID: r.call.CorrelationID, basis: r.basis}
	again, err := live.prepare(rebasedLive(r.requests[index], current))
	if err != nil {
		return action, current, r.stopped(index, err)
	}
	if !slices.Equal(action.confirmedLines(), again.confirmedLines()) {
		// An earlier action of the batch changed what this one
		// changes or what players would see, so the GM confirmed
		// another change (FR-034, FR-036).
		return action, current, r.stopped(index, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			"после предыдущих действий оно изменило бы другое: %s. Само оно не применено.", strings.Join(again.effects, "; ")))
	}
	// The result reports the action as it applied: the request a
	// terminal change cancels is the one that waits now.
	action.run, action.effects = again.run, again.effects
	return action, current, nil
}

// refused ends the batch at action, the one at index, which App refused
// with err: the first refuses the call, and a later one stops the batch.
func (r *liveBatchRun) refused(ctx context.Context, index int, action liveAction, err error) (proto.Message, error) {
	if index == 0 {
		return nil, batchActionError(0, len(r.actions), action.headline, err)
	}
	if ctx.Err() != nil {
		// App refused it because the request ended or access stopped
		// while it waited for the Overseer's command lock (FR-007).
		// That is the stop, not a closed session.
		err = errBatchStopped()
	}
	return r.stopped(index, err), nil
}

// stopped is the result of the batch stopped at the action at index by
// err; see partialBatch.
func (r *liveBatchRun) stopped(index int, err error) *agentv1.LiveActionResult {
	return partialBatch(r.overseer, r.call, index, r.actions, r.effects, r.facility, err)
}

// record takes result, what action applied.
func (r *liveBatchRun) record(action liveAction, result *agentv1.LiveActionResult) {
	// Counted before anything else can fail: the change is in App.
	r.effects = append(r.effects, action.effects...)
	r.last = result
	r.applied++
	if result.GetFacilityResult() != nil {
		r.facility = result.GetFacilityResult()
	}
	var saved func() uint64
	if action.savesSession {
		saved = func() uint64 { return r.overseer.Snapshot().SessionRevision }
	}
	r.chain.advance(result, saved)
}

// finished is the result of a batch whose every action applied.
func (r *liveBatchRun) finished() *agentv1.LiveActionResult {
	r.last.FacilityResult = r.facility
	r.last.Outcome = &agentv1.ActionOutcome{Effects: r.effects}
	r.last.AppliedActions = uint32(len(r.actions))
	r.last.Situation = buildSituation(r.overseer, r.call.actions, r.overseer.Snapshot())
	return r.last
}

// errBatchStopped refuses the rest of a batch once its request ends, access
// stops, or the application quits.
func errBatchStopped() error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
		"запрос Claude отменён, доступ для Claude выключен или приложение закрывается, поэтому оно не применено.")
}

// partialBatch is the result of a batch that stopped at action index after
// the earlier ones applied. Its error is never STALE, which would end the
// confirmation STALE although the GM confirmed and changes applied.
func partialBatch(
	overseer Overseer, call *Call, index int, actions []liveAction, effects []string,
	facility *privatev1.FacilityOperationResult, err error,
) *agentv1.LiveActionResult {
	result := stoppedBatch(index, actions, effects, facility, err)
	result.Situation = buildSituation(overseer, call.actions, overseer.Snapshot())
	return result
}

// stoppedBatch is partialBatch without the situation, which reads state.
func stoppedBatch(
	index int, actions []liveAction, effects []string, facility *privatev1.FacilityOperationResult, err error,
) *agentv1.LiveActionResult {
	detail := proto.CloneOf(agentErrorOf(batchActionError(index, len(actions), actions[index].headline, err)))
	// Its earlier actions applied, so the refusal's «nothing changed» is
	// about this action alone (SC-008).
	detail.Message = thisActionOnly.Replace(detail.GetMessage())
	if detail.GetCode() == agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE {
		detail.Code = agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED
	}
	applied := "Действие 1 применено, его изменения остались"
	if index > 1 {
		applied = fmt.Sprintf("Действия 1–%d применены, их изменения остались", index)
	}
	detail.Message += " " + applied + "; следующие не применены."
	return &agentv1.LiveActionResult{
		Outcome:        &agentv1.ActionOutcome{Effects: effects, Error: detail},
		FacilityResult: facility,
		AppliedActions: uint32(index),
	}
}

// thisActionOnly rewords a refusal's «nothing changed» for one action of a
// batch whose earlier actions applied.
var thisActionOnly = strings.NewReplacer(
	"Ничего не изменено", "Само оно не применено", "ничего не изменено", "само оно не применено",
	"Ничего не применено", "Само оно не применено", "ничего не применено", "само оно не применено",
)

// batchActionError names the action of a batch that err refused.
func batchActionError(index, count int, headline string, err error) error {
	detail := proto.CloneOf(agentErrorOf(err))
	subject := fmt.Sprintf("Действие %d из %d", index+1, count)
	if headline != "" {
		subject += " (" + Quote(headline) + ")"
	}
	detail.Message = subject + ": " + detail.GetMessage()
	return Refuse(detail)
}

// batchRevisions are the facility and session revisions a batch's own
// applied actions have reached.
type batchRevisions struct {
	facility, session uint64
}

// advance takes the revisions an applied action reached: those its facility
// result reports, and otherwise, for an action that saves the session
// without reporting it (savedSession is not nil), the session revision read
// right after it. Every other action leaves the session as it was, so a
// save someone else makes meanwhile still fails a later guard.
// simplified: a session change someone else saves between a saving action
// and that read counts as the batch's own; the later action still applies
// only when its effect lines are the confirmed ones. Have App report the
// revision of every save if that window matters.
func (r *batchRevisions) advance(result *agentv1.LiveActionResult, savedSession func() uint64) {
	facility := result.GetFacilityResult()
	if facility != nil && facility.GetOk() {
		if revision := facility.GetResultingFacilityRevision(); revision != 0 {
			r.facility = revision
		}
		if revision := facility.GetSessionRevision(); revision != 0 {
			r.session = revision
			return
		}
	}
	if savedSession != nil {
		r.session = savedSession()
	}
}

// view is current as a guard captured on base reads it, for a later action
// of the batch: the facility and session revisions its earlier actions
// reached read as base's. Any other value, a revision someone else advanced
// included, reads as it is.
func (r batchRevisions) view(base, current Snapshot) Snapshot {
	view := current
	if current.Session != nil && current.Session.Facility != nil && r.facility == current.FacilityRevision() {
		session := *current.Session
		facility := *current.Session.Facility
		facility.Revision = base.FacilityRevision()
		session.Facility = &facility
		view.Session = &session
	}
	if r.session == current.SessionRevision {
		view.SessionRevision = base.SessionRevision
	}
	return view
}

// rebasedLive returns request with the facility and session revisions it was
// based on moved to current's. Its guard held on the batch's view of
// current, so they differ from the call's only by the batch's own changes.
func rebasedLive(request *agentv1.PerformLiveActionRequest, current Snapshot) *agentv1.PerformLiveActionRequest {
	request = proto.CloneOf(request)
	m := request.ProtoReflect()
	field := m.WhichOneof(m.Descriptor().Oneofs().ByName("action"))
	if field == nil {
		return request
	}
	action := m.Mutable(field).Message()
	for name, revision := range map[protoreflect.Name]uint64{
		"based_on_facility_revision": current.FacilityRevision(),
		"based_on_session_revision":  current.SessionRevision,
	} {
		if fd := action.Descriptor().Fields().ByName(name); fd != nil {
			action.Set(fd, protoreflect.ValueOfUint64(revision))
		}
	}
	return request
}

// liveAction is one prepared live action.
type liveAction struct {
	// name and targets are the agent.request record's action and IDs.
	name    string
	targets []string
	// headline and effects are the Russian confirmation text.
	headline string
	effects  []string
	// waiting are the lines of effects that name what waits for the GM's
	// decision when the action is described. A request may arrive or be
	// decided until the GM confirms (FR-029), and laterRequestEffect says
	// the one then waiting is cancelled, so a batch does not compare them.
	waiting []string
	guard   DependencyGuard
	// always is set for rules D and E, which ask even without a broadcast.
	always bool
	// savesSession is set for an action that can save the session without
	// reporting its revision: a command-state reset, or a decision, which
	// records the command's state.
	savesSession bool
	// run makes the App calls, with the call's context. current is the
	// snapshot the guard holds on.
	run func(ctx context.Context, current Snapshot) (*agentv1.LiveActionResult, error)
}

// confirmedLines are the effect lines a batch compares before it applies a
// later action: all but those naming what waits for the GM's decision.
func (a liveAction) confirmedLines() []string {
	return slices.DeleteFunc(slices.Clone(a.effects), func(line string) bool { return slices.Contains(a.waiting, line) })
}

// liveBuilder prepares the live actions of one call.
type liveBuilder struct {
	overseer      Overseer
	snapshot      Snapshot
	correlationID string
	// basis, when set, is what the actions apply on without asking the GM
	// (rule C). Its zero value, and a nil basis, always hold. The actions'
	// run functions read it when they run, so a handler sets it once it has
	// decided not to ask.
	basis *Basis
}

// decided returns the basis the actions apply on.
func (b liveBuilder) decided() Basis {
	if b.basis == nil {
		return Basis{}
	}
	return *b.basis
}

func (b liveBuilder) prepare(request *agentv1.PerformLiveActionRequest) (liveAction, error) {
	if request.GetAction() == nil {
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
			"Укажите ровно одно действие, например runDeviceTransition или decidePlayerRequest.")
	}
	if b.snapshot.Session == nil {
		return liveAction{}, errNoSession()
	}
	switch action := request.GetAction().(type) {
	case *agentv1.PerformLiveActionRequest_StartBroadcast:
		return b.startBroadcast()
	case *agentv1.PerformLiveActionRequest_StopBroadcast:
		return b.stopBroadcast()
	case *agentv1.PerformLiveActionRequest_ActivateTerminal:
		return b.activateTerminal(action.ActivateTerminal)
	case *agentv1.PerformLiveActionRequest_ClearTerminal:
		return b.clearTerminal(action.ClearTerminal)
	case *agentv1.PerformLiveActionRequest_DecidePlayerRequest:
		return b.decidePlayerRequest(action.DecidePlayerRequest)
	case *agentv1.PerformLiveActionRequest_RunDeviceTransition:
		return b.runDeviceTransition(action.RunDeviceTransition)
	case *agentv1.PerformLiveActionRequest_ForceDeviceState:
		return b.forceDeviceState(action.ForceDeviceState)
	case *agentv1.PerformLiveActionRequest_SetFaultActive:
		return b.setFaultActive(action.SetFaultActive)
	case *agentv1.PerformLiveActionRequest_ResetDevice:
		return b.resetDevice(action.ResetDevice)
	case *agentv1.PerformLiveActionRequest_ResetScene:
		return b.resetScene(action.ResetScene)
	case *agentv1.PerformLiveActionRequest_ResetCommandState:
		return b.resetCommandState(action.ResetCommandState)
	case *agentv1.PerformLiveActionRequest_ResetFailedHack:
		return b.resetFailedHack(action.ResetFailedHack)
	case *agentv1.PerformLiveActionRequest_ForceHackSuccess:
		return b.forceHackSuccess()
	case *agentv1.PerformLiveActionRequest_SetController:
		return b.setController(action.SetController)
	case *agentv1.PerformLiveActionRequest_AssignCharacter:
		return b.assignCharacter(action.AssignCharacter)
	case *agentv1.PerformLiveActionRequest_ReleaseCharacter:
		return b.releaseCharacter(action.ReleaseCharacter)
	case *agentv1.PerformLiveActionRequest_MoveCharacter:
		return b.moveCharacter(action.MoveCharacter)
	case *agentv1.PerformLiveActionRequest_RenameLogicalSession:
		return b.renameLogicalSession(action.RenameLogicalSession)
	default:
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, "Неизвестное действие.")
	}
}

// ─── Broadcast and active terminal ───────────────────────────────────────

func (b liveBuilder) startBroadcast() (liveAction, error) {
	switch {
	case b.snapshot.Broadcasting():
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING,
			"Трансляция уже идёт. Закончить её можно действием stop_broadcast.")
	case b.snapshot.Coordination == nil || b.snapshot.Coordination.PlayerConfig == nil ||
		b.snapshot.Coordination.PlayerConfig.Status != playerConfigLoaded:
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_PLAYER_CONFIG, "%s", startHint(b.snapshot))
	}
	return liveAction{
		name:     "start_broadcast",
		headline: "Начать трансляцию",
		effects: []string{
			EffectLine("Трансляция", "не идёт", "идёт"),
			"Игроки смогут подключиться и выбрать персонажей",
		},
		guard:  BroadcastGuard(b.snapshot).And(BroadcastSourceGuard(b.snapshot)),
		always: true,
		run: func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			result := b.overseer.StartBroadcast(ctx)
			if result.OK {
				return &agentv1.LiveActionResult{}, nil
			}
			if b.overseer.Snapshot().Broadcasting() {
				return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING,
					"Трансляция уже идёт. Ответ Смотрителя: %s", result.Error)
			}
			return nil, errAppRefused(result.Error)
		},
	}, nil
}

// stopBroadcast, activateTerminal, and clearTerminal refuse before asking
// when no broadcast runs: the coordinator refuses them then, and one applied
// without asking could otherwise meet a broadcast the GM started meanwhile
// (rule C).
func (b liveBuilder) stopBroadcast() (liveAction, error) {
	if !b.snapshot.Broadcasting() {
		return liveAction{}, errNoBroadcast("заканчивать нечего")
	}
	effects := []string{EffectLine("Трансляция", "идёт", "не идёт")}
	if id := b.snapshot.ActiveTerminalID(); id != "" {
		effects = append(effects, "Игроки перестанут видеть терминал "+Quote(terminalName(b.snapshot, id)))
	}
	effects = append(effects, waitingDecisionEffects(b.snapshot)...)
	effects = append(effects, laterRequestEffect, "История действий игроков очистится")
	return liveAction{
		name:     "stop_broadcast",
		headline: "Закончить трансляцию",
		effects:  effects,
		waiting:  waitingDecisionEffects(b.snapshot),
		guard:    BroadcastGuard(b.snapshot),
		run: func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.EndBroadcast(ctx), true)
		},
	}, nil
}

func (b liveBuilder) activateTerminal(request *agentv1.ActivateTerminal) (liveAction, error) {
	if !b.snapshot.Broadcasting() {
		return liveAction{}, errNoBroadcast("игроки видят терминал только во время трансляции")
	}
	id := strings.TrimSpace(request.GetTerminalId())
	if id == "" {
		return liveAction{}, errMissingArgument("terminalId")
	}
	terminal := terminalByID(b.snapshot.Session, id)
	if terminal == nil {
		return liveAction{}, errTerminalNotFound(id)
	}
	choice, chosen := progressChoice(request.GetOnExistingProgress())
	if !chosen && leavesUnfinishedHack(b.snapshot, id) {
		return liveAction{}, errProgressChoiceNeeded(liveNothingChanged)
	}
	target := Quote(terminal.Name)
	effects := []string{
		EffectLine("Активный терминал", b.activeTerminalLabel(), target),
		"Игроки увидят терминал " + target,
	}
	effects = append(effects, b.progressEffects(id, choice)...)
	effects = append(effects, b.terminalChangeEffects()...)
	return liveAction{
		name:     "activate_terminal",
		targets:  []string{id},
		headline: "Показать игрокам терминал " + target,
		effects:  effects,
		waiting:  waitingDecisionEffects(b.snapshot),
		guard:    b.terminalChangeGuard(id),
		run: func(ctx context.Context, current Snapshot) (*agentv1.LiveActionResult, error) {
			return b.terminalSwitchResult(ctx, current, b.overseer.RequestTerminalActivation(ctx, id), choice, chosen)
		},
	}, nil
}

func (b liveBuilder) clearTerminal(request *agentv1.ClearTerminal) (liveAction, error) {
	if !b.snapshot.Broadcasting() {
		return liveAction{}, errNoBroadcast("игроки видят терминал только во время трансляции")
	}
	choice, chosen := progressChoice(request.GetOnExistingProgress())
	if !chosen && leavesUnfinishedHack(b.snapshot, "") {
		return liveAction{}, errProgressChoiceNeeded(liveNothingChanged)
	}
	effects := []string{
		EffectLine("Активный терминал", b.activeTerminalLabel(), "нет"),
		"Игроки не увидят ни одного терминала",
	}
	effects = append(effects, b.progressEffects("", choice)...)
	effects = append(effects, b.terminalChangeEffects()...)
	return liveAction{
		name:     "clear_terminal",
		headline: "Убрать терминал с экранов игроков",
		effects:  effects,
		waiting:  waitingDecisionEffects(b.snapshot),
		guard:    b.terminalChangeGuard(""),
		run: func(ctx context.Context, current Snapshot) (*agentv1.LiveActionResult, error) {
			return b.terminalSwitchResult(ctx, current, b.overseer.RequestTerminalClear(ctx), choice, chosen)
		},
	}, nil
}

// laterRequestEffect says that ending the broadcast or showing or clearing a
// terminal cancels the player request that waits when the GM confirms. The
// confirmation stays valid when a request arrives or is decided meanwhile
// (FR-029), so it says so whether or not one waits when Claude asks.
const laterRequestEffect = "Запрос игрока, который будет ждать решения в момент подтверждения: отменится"

// terminalChangeEffects describes what showing or clearing a terminal drops,
// as the coordinator's activation and clear do even when they then ask the
// GM about an unfinished hack: whatever waits for the GM's decision and the
// route the players' «НАЗАД» returns along.
func (b liveBuilder) terminalChangeEffects() []string {
	effects := append(waitingDecisionEffects(b.snapshot), laterRequestEffect)
	return append(effects, returnRouteEffects(b.snapshot)...)
}

// waitingDecisionEffects names what waits for the GM's decision in s, which
// ending the broadcast or showing or clearing a terminal cancels: the
// player's request, a command by its command and a «НАЗАД» return by the
// terminal it returns to, and the GM's own terminal change that waits for
// the decision about the unfinished hack.
func waitingDecisionEffects(s Snapshot) []string {
	if s.Coordination == nil {
		return nil
	}
	const cancelled = "отменён"
	var effects []string
	if pending := s.Coordination.PendingCommandExecution; pending != nil {
		effects = append(effects, EffectLine("Запрос игрока "+Quote(pending.CommandName), "ждёт решения", cancelled))
	}
	if pending := s.Coordination.PendingTerminalNavigation; pending != nil {
		subject := "Запрос игрока " + Quote(pending.CommandName)
		if pending.Direction == domain.TerminalNavigationReturn {
			subject = "Возврат «НАЗАД» к терминалу " + returnTarget(s, pending)
		}
		effects = append(effects, EffectLine(subject, "ждёт решения", cancelled))
	}
	if pending := s.Coordination.PendingSwitch; pending != nil {
		if pending.TargetTerminalID == nil {
			effects = append(effects, EffectLine("Снятие терминала с экранов", "ждёт решения о взломе", "отменено"))
		} else {
			effects = append(effects, EffectLine("Смена терминала на "+Quote(terminalName(s, *pending.TargetTerminalID)),
				"ждёт решения о взломе", "отменена"))
		}
	}
	return effects
}

// returnTarget names, quoted, the terminal a player's «НАЗАД» return request
// returns to. A return is not a command of its own: the route it follows may
// be the terminal group's order, which names no command, and one along an
// authored transition names the command the players left that terminal by.
func returnTarget(s Snapshot, pending *domain.MasterPendingTerminalNavigation) string {
	if s.Session != nil {
		if terminal := terminalByID(s.Session, pending.TargetTerminalID); terminal != nil {
			return Quote(terminal.Name)
		}
	}
	return Quote(cmp.Or(pending.TargetTerminalName, pending.TargetTerminalID))
}

// returnRouteEffects describes the players' «НАЗАД» route in s, which showing
// or clearing a terminal drops, or nothing when «НАЗАД» returns nowhere.
func returnRouteEffects(s Snapshot) []string {
	route := s.ReturnRoute
	if len(route) == 0 {
		return nil
	}
	names := make([]string, 0, len(route))
	for _, id := range slices.Backward(route) {
		names = append(names, Quote(terminalName(s, id)))
	}
	before := "к терминалу " + names[0]
	if len(names) > 1 {
		before = "к терминалам " + strings.Join(names, ", ")
	}
	return []string{EffectLine("Возврат «НАЗАД»", before, "нет")}
}

// terminalChangeGuard is the guard of showing terminal targetID or, for "",
// clearing the screen: the broadcast and its active terminal, the «НАЗАД»
// route the confirmation names, and the unfinished hack it names or leaving
// none. A choice about a hack covers only the puzzle the GM was shown: one
// that ended, or a new puzzle the GM starts meanwhile, withdraws the change
// (FR-036). A change asked without a choice leaves no hack, or it is refused
// before asking.
func (b liveBuilder) terminalChangeGuard(targetID string) DependencyGuard {
	guard := BroadcastGuard(b.snapshot).And(ReturnRouteGuard(b.snapshot))
	if leavesUnfinishedHack(b.snapshot, targetID) {
		return guard.And(HackGuard(b.snapshot))
	}
	return guard.And(UnfinishedHackGuard(b.snapshot, targetID))
}

// activeTerminalLabel names the active terminal in an effect line.
func (b liveBuilder) activeTerminalLabel() string {
	if id := b.snapshot.ActiveTerminalID(); id != "" {
		return Quote(terminalName(b.snapshot, id))
	}
	return "нет"
}

// progressChoice maps on_existing_progress to the coordinator's decision
// about an unfinished hack. chosen is false when the call makes no choice.
func progressChoice(choice agentv1.ProgressChoice) (decision domain.TerminalSwitchChoice, chosen bool) {
	switch choice {
	case agentv1.ProgressChoice_PROGRESS_CHOICE_PRESERVE:
		return domain.TerminalSwitchPreserve, true
	case agentv1.ProgressChoice_PROGRESS_CHOICE_DISCARD:
		return domain.TerminalSwitchDiscard, true
	default:
		return "", false
	}
}

// errProgressChoiceNeeded refuses a terminal change without
// on_existing_progress that leaves an unfinished hack, saying what it
// changed: nothing when refused before asking.
func errProgressChoiceNeeded(changed string) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
		"На активном терминале незаконченный взлом. %s Повторите с on_existing_progress: "+
			"PROGRESS_CHOICE_PRESERVE, чтобы сохранить его, или PROGRESS_CHOICE_DISCARD, чтобы сбросить.", changed)
}

// progressEffects describes what happens to an unfinished hack of the active
// terminal when the players leave it for targetID ("" clears the screen) and
// the call chose decision for it.
func (b liveBuilder) progressEffects(targetID string, decision domain.TerminalSwitchChoice) []string {
	if !leavesUnfinishedHack(b.snapshot, targetID) {
		return nil
	}
	subject := "Незавершённый взлом терминала " + Quote(terminalName(b.snapshot, b.snapshot.ActiveTerminalID()))
	if decision == domain.TerminalSwitchDiscard {
		return []string{subject + ": сбросится"}
	}
	return []string{subject + ": сохранится"}
}

// terminalSwitchResult finishes an activation or clear. When App asks about
// the active terminal's unfinished hack, it resolves the switch with the
// call's decision. A call without one is asked only while the change leaves
// no unfinished hack, and its guard held that on current, so App asks it only
// about a puzzle that started after that check: it cancels the switch and
// refuses, naming what the change already dropped in current. A switch whose
// decision App refused because ctx ended is cancelled too, so the GM is not
// left with a question nobody asked.
func (b liveBuilder) terminalSwitchResult(
	ctx context.Context, current Snapshot, result LiveResult, decision domain.TerminalSwitchChoice, chosen bool,
) (*agentv1.LiveActionResult, error) {
	if !result.OK || result.SwitchID == "" {
		return b.commandResult(result, true)
	}
	// Cancelling the switch withdraws the asking App call's question, so it
	// runs even after ctx ended.
	cancelSwitch := func() {
		b.overseer.ResolveTerminalSwitch(context.WithoutCancel(ctx), result.SwitchID, domain.TerminalSwitchCancel)
	}
	if chosen {
		resolved := b.overseer.ResolveTerminalSwitch(ctx, result.SwitchID, decision)
		if !resolved.OK && ctx.Err() != nil {
			cancelSwitch()
		}
		return b.commandResult(resolved, true)
	}
	cancelSwitch()
	changed := liveNothingChanged
	if dropped := append(waitingDecisionEffects(current), returnRouteEffects(current)...); len(dropped) > 0 {
		// The coordinator drops them in the same commit that asks about the
		// hack, so the cancelled switch does not bring them back.
		changed = "Активный терминал не изменился, но смена терминала уже сбросила: " + strings.Join(dropped, "; ") + "."
	}
	return nil, errProgressChoiceNeeded(changed)
}

// ─── Player requests ─────────────────────────────────────────────────────

func (b liveBuilder) decidePlayerRequest(request *agentv1.DecidePlayerRequest) (liveAction, error) {
	id := strings.TrimSpace(request.GetRequestId())
	if id == "" {
		return liveAction{}, errMissingArgument("requestId")
	}
	var approve bool
	switch request.GetDecision() {
	case agentv1.RequestDecision_REQUEST_DECISION_APPROVE:
		approve = true
	case agentv1.RequestDecision_REQUEST_DECISION_REJECT:
	default:
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
			"Укажите decision: REQUEST_DECISION_APPROVE или REQUEST_DECISION_REJECT.")
	}
	if !b.snapshot.Broadcasting() {
		return liveAction{}, errNoBroadcast("ожидающих запросов игроков нет")
	}
	verb, pick := "Отклонить", (*agentv1.DecisionEffects).GetOnReject
	if approve {
		verb, pick = "Одобрить", (*agentv1.DecisionEffects).GetOnApprove
	}
	action := liveAction{name: "decide_player_request", targets: []string{id}, guard: RequestGuard(b.snapshot, id), savesSession: true}
	coordination := b.snapshot.Coordination
	if pending := coordination.PendingCommandExecution; pending != nil && pending.RequestID == id {
		action.headline = verb + " запрос " + Quote(pending.CommandName)
		action.effects = pick(commandDecisionEffects(b.overseer, b.snapshot, pending))
		decision := domain.CommandExecutionReject
		if approve {
			decision = domain.CommandExecutionApprove
		}
		action.run = func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.ResolveCommandExecution(ctx, id, decision), true)
		}
		return action, nil
	}
	if pending := coordination.PendingTerminalNavigation; pending != nil && pending.RequestID == id {
		action.headline = verb + " запрос " + Quote(pending.CommandName)
		if pending.Direction == domain.TerminalNavigationReturn {
			action.headline = verb + " возврат «НАЗАД» к терминалу " + returnTarget(b.snapshot, pending)
		}
		target := pending.TargetTerminalID
		action.effects = pick(terminalChangeEffects(b.snapshot, pending.SourceTerminalID, &target, true))
		decision := domain.TerminalNavigationReject
		if approve {
			decision = domain.TerminalNavigationApprove
		}
		action.run = func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.ResolveTerminalNavigation(ctx, id, decision), true)
		}
		return action, nil
	}
	return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
		"Запрос %q не ждёт решения ведущего. Ожидающие запросы — в get_situation.", id)
}

// ─── Devices and faults ──────────────────────────────────────────────────

func (b liveBuilder) runDeviceTransition(request *agentv1.RunDeviceTransition) (liveAction, error) {
	deviceID, transitionID := strings.TrimSpace(request.GetDeviceId()), strings.TrimSpace(request.GetTransitionId())
	switch {
	case deviceID == "":
		return liveAction{}, errMissingArgument("deviceId")
	case transitionID == "":
		return liveAction{}, errMissingArgument("transitionId")
	}
	if err := checkBasedOnDocument(request.BasedOnDocument, b.snapshot); err != nil {
		return liveAction{}, err
	}
	device, err := b.device(deviceID)
	if err != nil {
		return liveAction{}, err
	}
	transition := transitionByID(*device, transitionID)
	if transition == nil {
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
			"У устройства %q нет перехода %q.", deviceID, transitionID)
	}
	if err := b.checkFacilityRevision(request.GetBasedOnFacilityRevision()); err != nil {
		return liveAction{}, err
	}
	if transition.SourceStateID != device.CurrentStateID {
		return liveAction{}, Refuse(&agentv1.AgentError{
			Code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
			Message: facilityFailureMessages[domain.FacilityFailureInvalidTransition] +
				" Сейчас устройство " + Quote(device.Name) + " в состоянии " + Quote(deviceState(*device, device.CurrentStateID)) + ".",
		})
	}
	guard := FacilityGuard(b.snapshot.Document, request.GetBasedOnFacilityRevision())
	activeID, active := b.activeTerminal()
	return liveAction{
		name:     "run_device_transition",
		targets:  []string{deviceID, transitionID},
		headline: "Выполнить переход " + Quote(transition.Name) + " устройства " + Quote(device.Name),
		effects: transitionEffects(b.overseer, b.snapshot, activeID, active,
			[]domain.FacilityTransitionRequest{{DeviceID: deviceID, TransitionID: transitionID}}),
		guard: guard,
		run: func(ctx context.Context, current Snapshot) (*agentv1.LiveActionResult, error) {
			revisions := guard.AppRevisions(current)
			return facilityPlayResult(b.overseer.ApplyFacilityDeviceTransition(ctx, FacilityPlay{
				DeviceID: deviceID, TransitionID: transitionID,
				ExpectedFacilityRevision: revisions.Facility, CorrelationID: b.correlationID, ExpectedDocument: revisions.Document,
				Basis: b.decided(),
			}))
		},
	}, nil
}

func (b liveBuilder) forceDeviceState(request *agentv1.ForceDeviceState) (liveAction, error) {
	deviceID, stateID := strings.TrimSpace(request.GetDeviceId()), strings.TrimSpace(request.GetStateId())
	switch {
	case deviceID == "":
		return liveAction{}, errMissingArgument("deviceId")
	case stateID == "":
		return liveAction{}, errMissingArgument("stateId")
	}
	if err := checkBasedOnDocument(request.BasedOnDocument, b.snapshot); err != nil {
		return liveAction{}, err
	}
	device, err := b.device(deviceID)
	if err != nil {
		return liveAction{}, err
	}
	if !slices.ContainsFunc(device.States, func(state domain.FacilityDeviceState) bool { return state.ID == stateID }) {
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
			"У устройства %q нет состояния %q.", deviceID, stateID)
	}
	if err := b.checkFacilityRevision(request.GetBasedOnFacilityRevision()); err != nil {
		return liveAction{}, err
	}
	target := deviceState(*device, stateID)
	var effects []string
	if stateID == device.CurrentStateID {
		effects = []string{"Устройство " + Quote(device.Name) + " уже в состоянии " + Quote(target) + "; ничего не изменится"}
	} else {
		effects = []string{EffectLine(device.Name, deviceState(*device, device.CurrentStateID), target)}
		activeID, active := b.activeTerminal()
		effects = appendPreviewLines(effects, b.overseer, b.snapshot, activeID, active, &privatev1.PreviewFacilityRequest{
			Preview: &privatev1.PreviewFacilityRequest_DeviceState{DeviceState: &privatev1.PreviewFacilityDeviceState{
				DeviceId: deviceID, StateId: stateID,
			}},
		})
	}
	guard := FacilityGuard(b.snapshot.Document, request.GetBasedOnFacilityRevision())
	return liveAction{
		name:     "force_device_state",
		targets:  []string{deviceID, stateID},
		headline: "Перевести устройство " + Quote(device.Name) + " в состояние " + Quote(target),
		effects:  effects,
		guard:    guard,
		run: func(ctx context.Context, current Snapshot) (*agentv1.LiveActionResult, error) {
			revisions := guard.AppRevisions(current)
			return facilityPlayResult(b.overseer.ForceFacilityDeviceState(ctx, FacilityPlay{
				DeviceID: deviceID, StateID: stateID,
				ExpectedFacilityRevision: revisions.Facility, CorrelationID: b.correlationID, ExpectedDocument: revisions.Document,
				Basis: b.decided(),
			}))
		},
	}, nil
}

func (b liveBuilder) setFaultActive(request *agentv1.SetFaultActive) (liveAction, error) {
	conditionID := strings.TrimSpace(request.GetConditionId())
	if conditionID == "" {
		return liveAction{}, errMissingArgument("conditionId")
	}
	if err := checkBasedOnDocument(request.BasedOnDocument, b.snapshot); err != nil {
		return liveAction{}, err
	}
	facility, err := b.facility()
	if err != nil {
		return liveAction{}, err
	}
	condition := conditionByID(facility, conditionID)
	if condition == nil {
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, "Неисправности %q нет в объекте.", conditionID)
	}
	if err := b.checkFacilityRevision(request.GetBasedOnFacilityRevision()); err != nil {
		return liveAction{}, err
	}
	active := request.GetActive()
	subject := liveConditionWord + Quote(condition.Name)
	var effects []string
	if condition.CurrentActive == active {
		effects = []string{subject + " уже " + faultState(active) + "; ничего не изменится"}
	} else {
		effects = []string{EffectLine(subject, faultState(condition.CurrentActive), faultState(active))}
		activeID, terminal := b.activeTerminal()
		effects = appendPreviewLines(effects, b.overseer, b.snapshot, activeID, terminal, &privatev1.PreviewFacilityRequest{
			Preview: &privatev1.PreviewFacilityRequest_Condition{Condition: &privatev1.PreviewFacilityCondition{
				ConditionId: conditionID, Active: active,
			}},
		})
	}
	verb := "Выключить"
	if active {
		verb = "Включить"
	}
	guard := FacilityGuard(b.snapshot.Document, request.GetBasedOnFacilityRevision())
	return liveAction{
		name:     "set_fault_active",
		targets:  []string{conditionID},
		headline: verb + " неисправность " + Quote(condition.Name),
		effects:  effects,
		guard:    guard,
		run: func(ctx context.Context, current Snapshot) (*agentv1.LiveActionResult, error) {
			revisions := guard.AppRevisions(current)
			return facilityPlayResult(b.overseer.SetFacilityConditionActive(ctx, FacilityPlay{
				ConditionID: conditionID, Active: active,
				ExpectedFacilityRevision: revisions.Facility, CorrelationID: b.correlationID, ExpectedDocument: revisions.Document,
				Basis: b.decided(),
			}))
		},
	}, nil
}

func (b liveBuilder) resetDevice(request *agentv1.ResetDevice) (liveAction, error) {
	deviceID := strings.TrimSpace(request.GetDeviceId())
	if deviceID == "" {
		return liveAction{}, errMissingArgument("deviceId")
	}
	if err := checkBasedOnDocument(request.BasedOnDocument, b.snapshot); err != nil {
		return liveAction{}, err
	}
	device, err := b.device(deviceID)
	if err != nil {
		return liveAction{}, err
	}
	if err := b.checkFacilityRevision(request.GetBasedOnFacilityRevision()); err != nil {
		return liveAction{}, err
	}
	effects := deviceResetEffects(b.snapshot.Session.Facility, *device)
	if len(effects) == 0 {
		effects = []string{"Устройство " + Quote(device.Name) + " уже в начальном состоянии; ничего не изменится"}
	} else {
		_, active := b.activeTerminal()
		var executed map[string]domain.CommandExecutionState
		if active != nil {
			executed = active.CommandStates
		}
		effects = appendCandidateLines(effects, b.snapshot, active, resetFacility(b.snapshot.Session.Facility, deviceID), executed)
	}
	guard := FacilityGuard(b.snapshot.Document, request.GetBasedOnFacilityRevision())
	return liveAction{
		name:     "reset_device",
		targets:  []string{deviceID},
		headline: "Вернуть устройство " + Quote(device.Name) + " в начальное состояние",
		effects:  effects,
		guard:    guard,
		always:   true,
		run: func(ctx context.Context, current Snapshot) (*agentv1.LiveActionResult, error) {
			revisions := guard.AppRevisions(current)
			return facilityPlayResult(b.overseer.ResetFacilityDevice(ctx, FacilityPlay{
				DeviceID: deviceID, ExpectedFacilityRevision: revisions.Facility,
				CorrelationID: b.correlationID, ExpectedDocument: revisions.Document,
			}))
		},
	}, nil
}

func (b liveBuilder) resetScene(request *agentv1.ResetScene) (liveAction, error) {
	if err := checkBasedOnDocument(request.BasedOnDocument, b.snapshot); err != nil {
		return liveAction{}, err
	}
	facility, err := b.facility()
	if err != nil {
		return liveAction{}, err
	}
	basedSession, basedFacility := request.GetBasedOnSessionRevision(), request.GetBasedOnFacilityRevision()
	if basedSession != b.snapshot.SessionRevision {
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			"Сессия изменилась после чтения: сброс опирается на ревизию сессии %d, а текущая — %d. "+
				"Ничего не изменено. Перечитайте состояние и повторите.", basedSession, b.snapshot.SessionRevision)
	}
	if err := b.checkFacilityRevision(basedFacility); err != nil {
		return liveAction{}, err
	}
	var effects []string
	for _, device := range facility.Devices {
		effects = append(effects, deviceResetEffects(facility, device)...)
	}
	for _, condition := range facility.Conditions {
		if condition.Device == nil && condition.CurrentActive != condition.InitialActive {
			effects = append(effects, EffectLine(liveConditionWord+Quote(condition.Name),
				faultState(condition.CurrentActive), faultState(condition.InitialActive)))
		}
	}
	for _, terminal := range b.snapshot.Session.Terminals {
		for _, commandID := range slices.Sorted(maps.Keys(terminal.CommandStates)) {
			effects = append(effects, commandResetEffect(terminal, commandID))
		}
	}
	if len(effects) == 0 {
		effects = []string{"Объект уже в начальном состоянии; ничего не изменится"}
	} else {
		// A scene reset also clears every executed command.
		_, active := b.activeTerminal()
		effects = appendCandidateLines(effects, b.snapshot, active, resetFacility(facility, ""), nil)
	}
	guard := SceneGuard(b.snapshot.Document, basedSession, basedFacility)
	return liveAction{
		name:     "reset_scene",
		headline: "Вернуть весь объект в начальное состояние",
		effects:  effects,
		guard:    guard,
		always:   true,
		run: func(ctx context.Context, current Snapshot) (*agentv1.LiveActionResult, error) {
			revisions := guard.AppRevisions(current)
			return facilityPlayResult(b.overseer.ResetScene(ctx, SceneReset{
				ExpectedSessionRevision: revisions.Session, ExpectedFacilityRevision: revisions.Facility,
				CorrelationID: b.correlationID, ExpectedDocument: revisions.Document,
			}))
		},
	}, nil
}

// resetFacility returns a copy of facility in which deviceID and the faults
// scoped to it, or every device and fault when deviceID is "", are back at
// their starting values: what App's device or scene reset leaves.
func resetFacility(facility *domain.Facility, deviceID string) *domain.Facility {
	reset := domain.CloneFacility(facility)
	for index := range reset.Devices {
		if device := &reset.Devices[index]; deviceID == "" || device.ID == deviceID {
			device.CurrentStateID = device.InitialStateID
		}
	}
	for index := range reset.Conditions {
		condition := &reset.Conditions[index]
		if deviceID == "" || (condition.Device != nil && condition.Device.DeviceID == deviceID) {
			condition.CurrentActive = condition.InitialActive
		}
	}
	return reset
}

// deviceResetEffects describes how a reset returns device and its faults to
// their starting values; it is empty when they are already there.
func deviceResetEffects(facility *domain.Facility, device domain.FacilityDevice) []string {
	var effects []string
	if device.CurrentStateID != device.InitialStateID {
		effects = append(effects, EffectLine(device.Name,
			deviceState(device, device.CurrentStateID), deviceState(device, device.InitialStateID)))
	}
	for _, condition := range facility.Conditions {
		if condition.Device != nil && condition.Device.DeviceID == device.ID && condition.CurrentActive != condition.InitialActive {
			effects = append(effects, EffectLine(liveConditionWord+Quote(condition.Name),
				faultState(condition.CurrentActive), faultState(condition.InitialActive)))
		}
	}
	return effects
}

// ─── Commands and hacking ────────────────────────────────────────────────

func (b liveBuilder) resetCommandState(request *agentv1.ResetCommandState) (liveAction, error) {
	terminalID, commandID := strings.TrimSpace(request.GetTerminalId()), strings.TrimSpace(request.GetCommandId())
	switch {
	case terminalID == "":
		return liveAction{}, errMissingArgument("terminalId")
	case commandID == "":
		return liveAction{}, errMissingArgument("commandId")
	}
	terminal := terminalByID(b.snapshot.Session, terminalID)
	if terminal == nil {
		return liveAction{}, errTerminalNotFound(terminalID)
	}
	command := findNode(&terminal.Root, commandID)
	if command == nil || command.Type != domain.NodeCommand {
		return liveAction{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
			"На терминале %q нет команды %q.", terminalID, commandID)
	}
	subject := "команду " + Quote(command.Name) + liveOfTerminalWord + Quote(terminal.Name)
	effects := []string{commandResetEffect(*terminal, commandID)}
	if _, executed := terminal.CommandStates[commandID]; !executed {
		effects = []string{"Команда " + Quote(command.Name) + liveOfTerminalWord + Quote(terminal.Name) + " не выполнена; ничего не изменится"}
	} else if _, active := b.activeTerminal(); active != nil && active.ID == terminalID {
		// Players of the active terminal see the command's name and the
		// entry text it changed go back (FR-034).
		executed := maps.Clone(active.CommandStates)
		delete(executed, commandID)
		effects = appendCandidateLines(effects, b.snapshot, active, b.snapshot.Session.Facility, executed)
	}
	guard := CommandStateGuard(b.snapshot, terminalID, commandID)
	return liveAction{
		name:         "reset_command_state",
		savesSession: true,
		targets:      []string{terminalID, commandID},
		headline:     "Сбросить " + subject,
		effects:      effects,
		guard:        guard,
		always:       true,
		run: func(ctx context.Context, current Snapshot) (*agentv1.LiveActionResult, error) {
			document := guard.AppRevisions(current).Document
			return b.commandResult(b.overseer.ResetCommandState(ctx, terminalID, commandID, document), false)
		},
	}, nil
}

// commandResetEffect describes how a reset clears the execution of commandID.
func commandResetEffect(terminal domain.Terminal, commandID string) string {
	name := commandID
	if command := findNode(&terminal.Root, commandID); command != nil {
		name = command.Name
	}
	return EffectLine("Команда "+Quote(name)+liveOfTerminalWord+Quote(terminal.Name), "выполнена", "не выполнена")
}

func (b liveBuilder) resetFailedHack(request *agentv1.ResetFailedHack) (liveAction, error) {
	terminalID := strings.TrimSpace(request.GetTerminalId())
	if terminalID == "" {
		return liveAction{}, errMissingArgument("terminalId")
	}
	if !b.snapshot.Broadcasting() {
		return liveAction{}, errNoBroadcast("взлом не идёт")
	}
	terminal := terminalByID(b.snapshot.Session, terminalID)
	if terminal == nil {
		return liveAction{}, errTerminalNotFound(terminalID)
	}
	name := Quote(terminal.Name)
	activeID, hack := b.activeHack()
	switch {
	case activeID != terminalID:
		return liveAction{}, errNothingToHack("Игроки сейчас не видят терминал %s: блокировку взлома снимают только "+
			"на терминале, который они видят.", name)
	case hack == nil:
		return liveAction{}, errNothingToHack("На терминале %s нет взлома: снимать нечего.", name)
	case hack.Solved:
		return liveAction{}, errNothingToHack("Взлом терминала %s уже успешен: снимать нечего.", name)
	case !hack.Failed:
		return liveAction{}, errNothingToHack("Взлом терминала %s ещё идёт, осталось попыток %d из %d: блокировки нет.",
			name, hack.AttemptsLeft, hack.AttemptsMax)
	}
	return liveAction{
		name:     "reset_failed_hack",
		targets:  []string{terminalID},
		headline: "Снять блокировку взлома терминала " + name,
		effects: []string{
			EffectLine("Взлом терминала "+name, "заблокирован", "новая головоломка"),
			"Игроки смогут снова взломать терминал " + name,
		},
		guard:  HackGuard(b.snapshot),
		always: true,
		run: func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.ResetFailedHack(ctx, terminalID, b.snapshot.Hack()), true)
		},
	}, nil
}

func (b liveBuilder) forceHackSuccess() (liveAction, error) {
	if !b.snapshot.Broadcasting() {
		return liveAction{}, errNoBroadcast("взлом не идёт")
	}
	activeID, hack := b.activeHack()
	if activeID == "" {
		return liveAction{}, errNothingToHack("Игроки сейчас не видят ни одного терминала: засчитывать нечего.")
	}
	name := Quote(terminalName(b.snapshot, activeID))
	switch {
	case hack == nil:
		return liveAction{}, errNothingToHack("На терминале %s нет взлома: засчитывать нечего.", name)
	case hack.Solved:
		return liveAction{}, errNothingToHack("Взлом терминала %s уже успешен.", name)
	case hack.Failed:
		return liveAction{}, errNothingToHack("Взлом терминала %s заблокирован: засчитать его нельзя. "+
			"Снять блокировку можно действием reset_failed_hack.", name)
	}
	return liveAction{
		name:     "force_hack_success",
		headline: "Засчитать взлом терминала " + name,
		effects: []string{
			// A guess spends an attempt but leaves the confirmation waiting,
			// so the line names the stage only: an attempt count could be
			// untrue by the time the GM confirms (FR-034).
			EffectLine("Взлом терминала "+name, "идёт", "успешен"),
			"Игроки получат доступ к терминалу " + name,
		},
		guard: HackGuard(b.snapshot),
		run: func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.ForceHackSuccess(ctx, b.snapshot.Hack()), true)
		},
	}, nil
}

// activeHack returns the terminal the players see and its hacking progress,
// as get_situation reports them and as the Overseer's «ВЗЛОМ УСПЕШЕН» and
// «НОВАЯ ГОЛОВОЛОМКА» follow them, also when no player holds a character: no
// progress when no puzzle runs there.
func (b liveBuilder) activeHack() (string, *HackView) {
	id := b.snapshot.ActiveTerminalID()
	if id == "" {
		return "", nil
	}
	view := b.overseer.PlayView()
	if view.TerminalID != id {
		return id, nil
	}
	return id, view.Hack
}

// errNothingToHack refuses a hacking action that has nothing to act on,
// before the GM is asked.
func errNothingToHack(format string, args ...any) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
		format+" Ничего не изменено; состояние взлома — в get_situation.", args...)
}

// ─── Players and characters ──────────────────────────────────────────────

// The player and character actions check the coordinator's preconditions
// before they look their IDs up, in the coordinator's order, so that without
// a broadcast every call reads NO_BROADCAST, whatever its IDs. Their effects
// name each change of control in the words of set_controller, as the
// coordinator applies it: the first character of a connected player becomes
// control when nobody controls, releasing or moving the controller's
// character ends control without handing it to anyone, and a player who gets
// a character without control becomes an observer.

func (b liveBuilder) setController(request *agentv1.SetController) (liveAction, error) {
	id, err := sessionArgument("logicalSessionId", request.GetLogicalSessionId())
	if err != nil {
		return liveAction{}, err
	}
	if err := b.refuseClaim(controlservice.CheckSetActiveController(b.snapshot.Coordination, id)); err != nil {
		return liveAction{}, err
	}
	session, err := b.logicalSession(id)
	if err != nil {
		return liveAction{}, err
	}
	name := Quote(b.playerName(session))
	previous := b.snapshot.ControllerSessionID()
	if previous == session.ID {
		// The coordinator applies nothing, so there is nothing to confirm.
		return liveAction{}, errClaimRefused("Игрок %s уже управляющий.", name)
	}
	ids := []domain.LogicalSessionID{session.ID}
	effects := []string{EffectLine(liveControllerWord, "нет", name)}
	if previous != "" {
		ids = append(ids, previous)
		if before := b.sessionByID(previous); before != nil {
			effects = []string{
				EffectLine(liveControllerWord, Quote(b.playerName(*before)), name),
				Quote(b.playerName(*before)) + liveBecomesObserver,
			}
		}
	}
	return liveAction{
		name:     "set_controller",
		targets:  []string{string(session.ID)},
		headline: "Передать управление игроку " + name,
		effects:  effects,
		guard:    SessionsGuard(b.snapshot, ids...),
		run: func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.SetActiveController(ctx, session.ID), true)
		},
	}, nil
}

func (b liveBuilder) assignCharacter(request *agentv1.AssignCharacter) (liveAction, error) {
	sessionID, err := sessionArgument("logicalSessionId", request.GetLogicalSessionId())
	if err != nil {
		return liveAction{}, err
	}
	characterID, err := characterArgument(request.GetCharacterId())
	if err != nil {
		return liveAction{}, err
	}
	if err := b.refuseClaim(controlservice.CheckAssignCharacter(b.snapshot.Coordination, sessionID, characterID)); err != nil {
		return liveAction{}, err
	}
	session, err := b.logicalSession(sessionID)
	if err != nil {
		return liveAction{}, err
	}
	character, err := b.character(characterID)
	if err != nil {
		return liveAction{}, err
	}
	player := Quote(b.playerLabel(session))
	effects := []string{EffectLine(livePlayerWord+player, liveNoCharacter, Quote(character.Name))}
	if b.snapshot.ControllerSessionID() == "" && session.Connected {
		effects = append(effects, EffectLine(liveControllerWord, "нет", player))
	} else {
		effects = append(effects, player+liveBecomesObserver)
	}
	return liveAction{
		name:     "assign_character",
		targets:  []string{string(session.ID), string(character.ID)},
		headline: "Назначить персонажа " + Quote(character.Name) + " игроку " + player,
		effects:  effects,
		// The character is free only while nobody else picks it.
		guard: SessionsGuard(b.snapshot, session.ID).And(ClaimGuard(b.snapshot, character.ID)),
		run: func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.AssignCharacter(ctx, session.ID, character.ID), true)
		},
	}, nil
}

func (b liveBuilder) releaseCharacter(request *agentv1.ReleaseCharacter) (liveAction, error) {
	id, err := sessionArgument("logicalSessionId", request.GetLogicalSessionId())
	if err != nil {
		return liveAction{}, err
	}
	if err := b.refuseClaim(controlservice.CheckReleaseCharacter(b.snapshot.Coordination, id)); err != nil {
		return liveAction{}, err
	}
	session, err := b.logicalSession(id)
	if err != nil {
		return liveAction{}, err
	}
	player := Quote(b.playerLabel(session))
	headline := "Освободить персонажа игрока " + player
	effects := []string{EffectLine(livePlayerWord+player, "с персонажем", liveNoCharacter)}
	if name, ok := b.characterName(session); ok {
		headline = "Освободить персонажа " + Quote(name)
		effects = []string{EffectLine(livePlayerWord+player, Quote(name), liveNoCharacter)}
	}
	if session.ID == b.snapshot.ControllerSessionID() {
		effects = append(effects, EffectLine(liveControllerWord, Quote(b.playerName(session)), "нет"))
	}
	return liveAction{
		name:     "release_character",
		targets:  []string{string(session.ID)},
		headline: headline,
		effects:  effects,
		guard:    SessionsGuard(b.snapshot, session.ID),
		run: func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.ReleaseCharacter(ctx, session.ID), true)
		},
	}, nil
}

func (b liveBuilder) moveCharacter(request *agentv1.MoveCharacter) (liveAction, error) {
	characterID, err := characterArgument(request.GetCharacterId())
	if err != nil {
		return liveAction{}, err
	}
	destinationID, err := sessionArgument("destinationSessionId", request.GetDestinationSessionId())
	if err != nil {
		return liveAction{}, err
	}
	if err := b.refuseClaim(controlservice.CheckMoveCharacter(b.snapshot.Coordination, characterID, destinationID)); err != nil {
		return liveAction{}, err
	}
	character, err := b.character(characterID)
	if err != nil {
		return liveAction{}, err
	}
	destination, err := b.logicalSession(destinationID)
	if err != nil {
		return liveAction{}, err
	}
	ids := []domain.LogicalSessionID{destination.ID}
	from, to := "не назначен", Quote(b.playerLabel(destination))
	var control []string
	if holder := character.ClaimedBySessionID; holder != nil {
		ids = append(ids, *holder)
		if session := b.sessionByID(*holder); session != nil {
			from = "игрок " + Quote(b.playerLabel(*session))
			if session.ID == b.snapshot.ControllerSessionID() {
				control = append(control, EffectLine(liveControllerWord, Quote(b.playerName(*session)), "нет"))
			}
		}
	}
	effects := []string{EffectLine("Персонаж "+Quote(character.Name), from, "игрок "+to)}
	effects = append(effects, control...)
	effects = append(effects, to+liveBecomesObserver)
	return liveAction{
		name:     "move_character",
		targets:  []string{string(character.ID), string(destination.ID)},
		headline: "Перенести персонажа " + Quote(character.Name) + " к игроку " + to,
		effects:  effects,
		// The move takes the character from whoever holds it when App
		// applies it, so it must be the holder described.
		guard: SessionsGuard(b.snapshot, ids...).And(ClaimGuard(b.snapshot, character.ID)),
		run: func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.MoveCharacter(ctx, character.ID, destination.ID), true)
		},
	}, nil
}

func (b liveBuilder) renameLogicalSession(request *agentv1.RenameLogicalSession) (liveAction, error) {
	id, err := sessionArgument("logicalSessionId", request.GetLogicalSessionId())
	if err != nil {
		return liveAction{}, err
	}
	name, err := controlservice.CheckRenameLogicalSession(b.snapshot.Coordination, id, request.GetFallbackName())
	if err != nil {
		return liveAction{}, b.refuseRename(err, request.GetFallbackName())
	}
	session, err := b.logicalSession(id)
	if err != nil {
		return liveAction{}, err
	}
	if session.FallbackName == name {
		// The coordinator applies nothing, so there is nothing to confirm.
		return liveAction{}, errClaimRefused("Игрок %s (логическая сессия %q) уже носит имя %s.",
			Quote(b.playerName(session)), session.ID, Quote(name))
	}
	before := Quote(b.playerLabel(session))
	effects := []string{EffectLine("Игрок", before, Quote(name))}
	if character, ok := b.characterName(session); ok {
		effects = append(effects, "Пока у игрока персонаж "+Quote(character)+", игроки видят имя персонажа")
	}
	return liveAction{
		name:     "rename_logical_session",
		targets:  []string{string(session.ID)},
		headline: "Переименовать игрока " + before,
		effects:  effects,
		// The name must stay free: the coordinator refuses it once another
		// player goes by it.
		guard: SessionsGuard(b.snapshot, session.ID).And(FallbackNameGuard(b.snapshot, session.ID, name)),
		run: func(ctx context.Context, _ Snapshot) (*agentv1.LiveActionResult, error) {
			return b.commandResult(b.overseer.RenameLogicalSession(ctx, session.ID, name, b.decided()), false)
		},
	}, nil
}

// ─── Lookups and results ─────────────────────────────────────────────────

func (b liveBuilder) facility() (*domain.Facility, error) {
	if b.snapshot.Session.Facility == nil {
		return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, "В сессии нет объекта с устройствами.")
	}
	return b.snapshot.Session.Facility, nil
}

func (b liveBuilder) device(deviceID string) (*domain.FacilityDevice, error) {
	facility, err := b.facility()
	if err != nil {
		return nil, err
	}
	device := deviceByID(facility, deviceID)
	if device == nil {
		return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, "Устройства %q нет в объекте.", deviceID)
	}
	return device, nil
}

// checkFacilityRevision refuses an action based on another facility
// revision, as App would, before the GM is asked.
func (b liveBuilder) checkFacilityRevision(based uint64) error {
	if current := b.snapshot.FacilityRevision(); based != current {
		return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			"Объект изменился после чтения: действие опирается на ревизию объекта %d, а текущая — %d. "+
				"Ничего не изменено. Перечитайте состояние и повторите.", based, current)
	}
	return nil
}

// activeTerminal returns the terminal players see, whose view the device
// effects describe, or "" and nil.
func (b liveBuilder) activeTerminal() (string, *domain.Terminal) {
	id := b.snapshot.ActiveTerminalID()
	if id == "" {
		return "", nil
	}
	return id, terminalByID(b.snapshot.Session, id)
}

func (b liveBuilder) sessionByID(id domain.LogicalSessionID) *domain.MasterSessionEntry {
	if b.snapshot.Coordination == nil {
		return nil
	}
	for index := range b.snapshot.Coordination.Sessions {
		if b.snapshot.Coordination.Sessions[index].ID == id {
			return &b.snapshot.Coordination.Sessions[index]
		}
	}
	return nil
}

// sessionArgument returns the logical session ID of the argument name, or
// refuses a blank one, as App does before the coordinator is asked.
func sessionArgument(name, raw string) (domain.LogicalSessionID, error) {
	id := domain.LogicalSessionID(strings.TrimSpace(raw))
	if id == "" {
		return "", errMissingArgument(name)
	}
	return id, nil
}

// characterArgument returns the character ID argument, or refuses a blank
// one, as App does before the coordinator is asked.
func characterArgument(raw string) (domain.CharacterID, error) {
	id := domain.CharacterID(strings.TrimSpace(raw))
	if id == "" {
		return "", errMissingArgument("characterId")
	}
	return id, nil
}

func (b liveBuilder) logicalSession(id domain.LogicalSessionID) (domain.MasterSessionEntry, error) {
	session := b.sessionByID(id)
	if session == nil {
		return domain.MasterSessionEntry{}, errUnknownPlayer(id)
	}
	return *session, nil
}

func (b liveBuilder) character(id domain.CharacterID) (domain.MasterRosterEntry, error) {
	if b.snapshot.Coordination != nil {
		for _, entry := range b.snapshot.Coordination.Roster {
			if entry.ID == id {
				return entry, nil
			}
		}
	}
	return domain.MasterRosterEntry{}, errUnknownCharacter(id)
}

func errUnknownPlayer(id domain.LogicalSessionID) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
		"Игрока (логической сессии) %q нет. Игроки — в list_characters.", id)
}

func errUnknownCharacter(id domain.CharacterID) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
		"Персонажа %q нет в player-config. Персонажи — в list_characters.", id)
}

// refuseClaim turns the coordinator's refusal of a claim or control change,
// which its own preconditions give for the call's snapshot, into the refusal
// Claude gets at once, naming the player or character it is about (step 1 of
// the order of a confirmed call): asking would only have the GM confirm a
// change App then refuses (FR-036). A nil err gives nil.
func (b liveBuilder) refuseClaim(err error) error {
	var refusal *controlservice.ClaimRefusal
	if !errors.As(err, &refusal) {
		return err
	}
	switch refusal.Reason {
	case controlservice.ClaimNoBroadcast:
		return errNoBroadcast("у игроков нет ни персонажей, ни управляющего")
	case controlservice.ClaimUnknownCharacter:
		return errUnknownCharacter(refusal.CharacterID)
	case controlservice.ClaimCharacterClaimed:
		character, holder := b.claimedCharacter(refusal.CharacterID)
		return errClaimRefused("Персонаж %s уже у %s: назначить можно только свободного персонажа, "+
			"а перенести занятого — действием move_character.", character, holder)
	}
	// The remaining reasons are about a session the check found in the
	// snapshot.
	session := b.sessionByID(refusal.SessionID)
	if session == nil {
		return errUnknownPlayer(refusal.SessionID)
	}
	player := Quote(b.playerLabel(*session))
	switch refusal.Reason {
	case controlservice.ClaimSessionHasCharacter:
		held := "персонаж"
		if name, ok := b.characterName(*session); ok {
			held += " " + Quote(name)
		}
		return errClaimRefused("У игрока %s уже есть %s, а персонажа получает только игрок без персонажа. "+
			"Освободить персонажа можно действием release_character.", player, held)
	case controlservice.ClaimSessionHasNoCharacter:
		return errClaimRefused("У игрока %s нет персонажа. Назначить персонажа можно действием assign_character.", player)
	case controlservice.ClaimSessionDisconnected:
		return errClaimRefused("Игрок %s не подключён, а управлять может только подключённый игрок.",
			Quote(b.playerName(*session)))
	default:
		return errAppRefused(refusal.Error())
	}
}

// refuseRename turns the coordinator's refusal of a rename to fallbackName,
// which its own check gives for the call's snapshot, into the refusal Claude
// gets at once (step 1 of the order of a confirmed call): a name over the cap
// is LIMIT_EXCEEDED naming the limit (FR-022), and a name another player goes
// by names that player. A nil err gives nil.
func (b liveBuilder) refuseRename(err error, fallbackName string) error {
	var refusal *controlservice.RenameRefusal
	if !errors.As(err, &refusal) {
		return err
	}
	switch refusal.Reason {
	case controlservice.RenameBlankName:
		return errMissingArgument("fallbackName")
	case controlservice.RenameNameTooLong:
		return limitExceeded("fallbackName", "Имя игрока длиной %d символов, а можно не больше %d. Сократите fallbackName; ничего не изменено.",
			utf8.RuneCountInString(strings.TrimSpace(fallbackName)), controlservice.MaxFallbackNameRunes)
	case controlservice.RenameUnknownSession:
		return errUnknownPlayer(refusal.SessionID)
	case controlservice.RenameNameInUse:
		holder := "другой игрок"
		if other := b.sessionByID(refusal.SessionID); other != nil {
			if character, ok := b.characterName(*other); ok {
				holder += " с персонажем " + Quote(character)
			}
		}
		return errClaimRefused("Имя %s уже носит %s (логическая сессия %q), а имена игроков не повторяются.",
			Quote(refusal.Name), holder, refusal.SessionID)
	default:
		return errAppRefused(refusal.Error())
	}
}

// errClaimRefused refuses a claim or control change the coordinator would
// refuse, before the GM is asked.
func errClaimRefused(format string, args ...any) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
		format+" Ничего не изменено; игроки и персонажи — в list_characters.", args...)
}

// claimedCharacter names character id, quoted, and the player who holds it:
// «игрока „…“», or «другого игрока» when the snapshot does not say who.
func (b liveBuilder) claimedCharacter(id domain.CharacterID) (character, holder string) {
	character, holder = Quote(string(id)), "другого игрока"
	entry, err := b.character(id)
	if err != nil {
		return character, holder
	}
	character = Quote(entry.Name)
	if entry.ClaimedBySessionID != nil {
		if session := b.sessionByID(*entry.ClaimedBySessionID); session != nil {
			holder = "игрока " + Quote(b.playerLabel(*session))
		}
	}
	return character, holder
}

// characterName returns the name of session's character as the roster has
// it, if it has one.
func (b liveBuilder) characterName(session domain.MasterSessionEntry) (string, bool) {
	if session.Character == nil {
		return "", false
	}
	if _, name := characterOf(b.snapshot, session.ID); name != "" {
		return name, true
	}
	return session.Character.Name, true
}

// playerName names a player as the others see them: by character, else by
// the name they chose, else by ID.
func (b liveBuilder) playerName(session domain.MasterSessionEntry) string {
	if name, ok := b.characterName(session); ok {
		return name
	}
	return b.playerLabel(session)
}

// playerLabel names a player by the name they chose, or by ID.
func (b liveBuilder) playerLabel(session domain.MasterSessionEntry) string {
	if session.FallbackName != "" {
		return session.FallbackName
	}
	return string(session.ID)
}

// commandResult maps App's answer to a coordination command. A refusal of an
// action that needs a broadcast reads NO_BROADCAST when none runs, and one
// decided on a document that is no longer open reads STALE.
func (b liveBuilder) commandResult(result LiveResult, needsBroadcast bool) (*agentv1.LiveActionResult, error) {
	if result.Stale {
		return nil, errGuardStale()
	}
	// App answers OK for a decision even when the request was no longer
	// current, for example because the GM decided it first. The facility
	// result then names why. Other facility failures, such as the declined
	// transitions of a reject, belong to a decision that did apply.
	if result.OK && result.Facility != nil && decisionNotApplied(result.Facility.Failure) {
		return facilityPlayResult(*result.Facility)
	}
	if result.OK {
		return &agentv1.LiveActionResult{FacilityResult: facilityOperationToProto(result.Facility)}, nil
	}
	if needsBroadcast && !b.overseer.Snapshot().Broadcasting() {
		return nil, errNoBroadcast("ответ Смотрителя: " + result.Error)
	}
	return nil, errAppRefused(result.Error)
}

// decisionNotApplied reports whether a player-request decision's facility
// failure means the decision itself did not apply: the coordinator answers a
// request that is no longer current with one of these codes.
func decisionNotApplied(failure domain.FacilityFailureCode) bool {
	switch failure {
	case domain.FacilityFailureDuplicate, domain.FacilityFailureStaleRevision, domain.FacilityFailureRuntimeContextEnded:
		return true
	default:
		return false
	}
}

// facilityPlayResult maps App's answer to a play-card change or a scene
// reset, with the Overseer's message for its failure.
func facilityPlayResult(result domain.FacilityOperationResult) (*agentv1.LiveActionResult, error) {
	if !result.OK {
		issues := make([]*privatev1.FacilityIssue, len(result.Issues))
		for index, issue := range result.Issues {
			issues[index] = facilityIssueToProto(issue)
		}
		return nil, facilityFailure(facilityFailureCodeToProto(result.Failure), issues)
	}
	return &agentv1.LiveActionResult{FacilityResult: facilityOperationToProto(&result)}, nil
}

// facilityOperationToProto maps a facility operation to its private
// contract form without the session, which get_session_overview reads.
func facilityOperationToProto(result *domain.FacilityOperationResult) *privatev1.FacilityOperationResult {
	if result == nil {
		return nil
	}
	converted := &privatev1.FacilityOperationResult{
		Ok: result.OK, Changed: result.Changed, CorrelationId: result.CorrelationID,
		Failure: facilityFailureCodeToProto(result.Failure), SessionRevision: result.SessionRevision,
		PreviousFacilityRevision: result.PreviousFacilityRevision, ResultingFacilityRevision: result.ResultingFacilityRevision,
		AffectedDeviceIds: slices.Clone(result.AffectedDeviceIDs), AffectedConditionIds: slices.Clone(result.AffectedConditionIDs),
		AuthoringRevision: result.AuthoringRevision,
	}
	for _, issue := range result.Issues {
		converted.Issues = append(converted.Issues, facilityIssueToProto(issue))
	}
	for _, command := range result.ResetCommands {
		converted.ResetCommands = append(converted.ResetCommands, &privatev1.CommandReference{
			TerminalId: command.TerminalID, CommandId: command.CommandID,
		})
	}
	return converted
}

func errMissingArgument(name string) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, "Укажите %s.", name)
}

func errNoBroadcast(detail string) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_BROADCAST,
		"Трансляция не идёт, а это действие возможно только во время трансляции: %s. "+
			"Начать её можно действием start_broadcast.", detail)
}

func errAppRefused(reason string) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
		"Смотритель отклонил действие; ничего не изменено. Причина: %s", reason)
}
