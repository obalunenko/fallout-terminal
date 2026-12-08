package agent

import (
	"context"
	"slices"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/live"
)

// recentActionsLimit is how many of the latest player actions the situation
// holds (Scenario 3.1).
const recentActionsLimit = 50

// playerConfigLoaded is the coordination's player-configuration status once
// a roster is installed.
const playerConfigLoaded = "loaded"

// PlayView is what the players of the running broadcast see on the active
// terminal beyond the Snapshot: the terminal's menu as the coordinator
// projects it, the players' navigation, and the hacking progress. It never
// holds a hacking answer, a candidate word, or the hacking log (FR-012).
type PlayView struct {
	// TerminalID is the terminal the view shows, or "" when no terminal is
	// active.
	TerminalID string
	// Tree is the terminal's menu as players see it. It is empty when no
	// player is assigned to see the terminal.
	Tree domain.ContentNode
	// Nav is the players' navigation in Tree.
	Nav domain.NavState
	// Hack is the hacking progress of the terminal as the Overseer shows
	// it, whether or not a player is assigned, or nil when no puzzle runs.
	Hack *HackView
}

// HackView is the hacking progress App shows the Overseer, without the
// puzzle's words, answer, or log.
type HackView struct {
	Level        int
	AttemptsMax  int
	AttemptsLeft int
	Solved       bool
	Failed       bool
}

// GetSituation returns the get_situation handler (contracts/agent-tools.md
// #7): the active terminal and what its players see, the hacking stage
// without the answer, the controller and observers, the decisions waiting
// for the GM with what each choice would change, the device states, the
// active device and terminal faults, and the 50 latest player actions. Without a broadcast it says what is needed to
// start one. It never changes state.
func GetSituation(overseer Overseer) Handler {
	return func(_ context.Context, call *Call) (Reply, error) {
		return Immediate(buildSituation(overseer, call.actions, call.Snapshot)), nil
	}
}

// buildSituation builds the GameSituation of snapshot.
func buildSituation(overseer Overseer, history *actionHistory, snapshot Snapshot) *agentv1.GameSituation {
	history.observe(snapshot)
	situation := &agentv1.GameSituation{
		Revisions:        snapshot.Revisions(),
		BroadcastRunning: snapshot.Broadcasting(),
		Devices:          deviceSituations(snapshot.Session),
		TerminalFaults:   terminalFaultSituations(snapshot.Session),
	}
	if !situation.BroadcastRunning {
		situation.StartHint = startHint(snapshot)
		return situation
	}
	activeID := snapshot.ActiveTerminalID()
	situation.ActiveTerminalId = activeID
	var active *domain.Terminal
	if snapshot.Session != nil && activeID != "" {
		active = terminalByID(snapshot.Session, activeID)
		if group, ok := domain.TerminalGroupFor(domain.EnsureTerminalGroups(*snapshot.Session), activeID); ok {
			situation.ActiveGroupId = group.ID
		}
	}
	if active != nil {
		situation.ActiveTerminalName = active.Name
	}
	view := overseer.PlayView()
	if view.TerminalID != activeID {
		view = PlayView{}
	}
	situation.MenuPath, situation.OpenNodeId, situation.OpenNodeName = navigationOf(view)
	situation.Hacking = hackingSituation(view.Hack, active, snapshot.PuzzleID)
	situation.Controller, situation.Observers = playerSituations(snapshot)
	situation.Pending = pendingDecisions(overseer, snapshot)
	recent := history.recent(snapshot.BroadcastID(), recentActionsLimit)
	situation.RecentActions = playerActions(recent.entries, snapshot)
	situation.LastSequence = recent.lastSequence
	return situation
}

// startHint says why no broadcast runs and what starts one.
func startHint(snapshot Snapshot) string {
	switch {
	case snapshot.Session == nil:
		return "Трансляция не идёт: сессия не открыта. Откройте или создайте сессию (open_session, create_session " +
			"или Смотритель), загрузите player-config и начните трансляцию."
	case snapshot.Coordination == nil || snapshot.Coordination.PlayerConfig == nil ||
		snapshot.Coordination.PlayerConfig.Status != playerConfigLoaded:
		return "Трансляция не идёт и не может начаться: player-config не загружен. Откройте или создайте его " +
			"(open_player_config, create_player_config или Смотритель)."
	default:
		return "Трансляция не идёт. Начать её можно через perform_live_action с действием start_broadcast " +
			"(ведущий подтвердит) или кнопкой «НАЧАТЬ ТРАНСЛЯЦИЮ» в Смотрителе."
	}
}

// navigationOf returns the names of the menu path below the root, as the
// players see them, and the open entry or command.
func navigationOf(view PlayView) (path []string, openID, openName string) {
	if view.TerminalID == "" {
		return nil, "", ""
	}
	tree := view.Tree
	for _, id := range view.Nav.Path {
		if id == tree.ID {
			continue
		}
		if node := findNode(&tree, id); node != nil {
			path = append(path, node.Name)
		}
	}
	switch {
	case view.Nav.ViewEntryID != nil:
		openID = *view.Nav.ViewEntryID
	case view.Nav.CommandNodeID != nil:
		openID = *view.Nav.CommandNodeID
	}
	if openID != "" {
		if node := findNode(&tree, openID); node != nil {
			openName = node.Name
		}
	}
	return path, openID, openName
}

// hackingSituation reports the hacking stage of the active terminal. It
// carries the puzzle's generation ID and never its words or answer.
func hackingSituation(hack *HackView, active *domain.Terminal, puzzleID string) *agentv1.HackingSituation {
	situation := &agentv1.HackingSituation{Stage: agentv1.HackingStage_HACKING_STAGE_NONE}
	if active != nil {
		situation.Level = int32(active.HackLevel)
	}
	if hack == nil {
		return situation
	}
	situation.Level = int32(hack.Level)
	situation.AttemptsMax = int32(hack.AttemptsMax)
	situation.AttemptsLeft = int32(hack.AttemptsLeft)
	situation.PuzzleId = puzzleID
	switch {
	case hack.Solved:
		situation.Stage = agentv1.HackingStage_HACKING_STAGE_SOLVED
	case hack.Failed:
		situation.Stage = agentv1.HackingStage_HACKING_STAGE_LOCKED_OUT
	default:
		situation.Stage = agentv1.HackingStage_HACKING_STAGE_IN_PROGRESS
	}
	return situation
}

// playerSituations returns the controller and the other logical sessions of
// the broadcast with their current character names.
func playerSituations(snapshot Snapshot) (*agentv1.PlayerSituation, []*agentv1.PlayerSituation) {
	if snapshot.Coordination == nil {
		return nil, nil
	}
	controllerID := snapshot.ControllerSessionID()
	var controller *agentv1.PlayerSituation
	var observers []*agentv1.PlayerSituation
	for _, session := range snapshot.Coordination.Sessions {
		player := &agentv1.PlayerSituation{
			LogicalSessionId: string(session.ID), Connected: session.Connected, Session: logicalSessionState(session),
		}
		player.CharacterId, player.CharacterName = characterOf(snapshot, session.ID)
		if controllerID != "" && session.ID == controllerID {
			controller = player
			continue
		}
		observers = append(observers, player)
	}
	return controller, observers
}

// logicalSessionState is the private contract form of session, as the
// Overseer's coordination state carries it.
func logicalSessionState(session domain.MasterSessionEntry) *privatev1.LogicalSessionState {
	state := &privatev1.LogicalSessionState{
		LogicalSessionId: string(session.ID), FallbackName: session.FallbackName, Connected: session.Connected,
		Role: playerRole(session.Role),
	}
	if session.Connected {
		state.ActiveStreams = 1
	}
	if session.Character != nil {
		id := string(session.Character.ID)
		state.CharacterId = &id
	}
	return state
}

func playerRole(role domain.PlayerRole) playerv1.PlayerRole {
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

// deviceSituations lists every device of the session's facility with its
// current state and active faults, in facility order.
func deviceSituations(session *domain.Session) []*agentv1.DeviceSituation {
	if session == nil || session.Facility == nil {
		return nil
	}
	facility := session.Facility
	devices := make([]*agentv1.DeviceSituation, 0, len(facility.Devices))
	for _, device := range facility.Devices {
		situation := &agentv1.DeviceSituation{
			DeviceId: device.ID, DeviceName: device.Name, StateId: device.CurrentStateID,
			StateName: deviceState(device, device.CurrentStateID),
		}
		for _, condition := range facility.Conditions {
			if condition.CurrentActive && condition.Device != nil && condition.Device.DeviceID == device.ID {
				situation.ActiveConditionIds = append(situation.ActiveConditionIds, condition.ID)
			}
		}
		devices = append(devices, situation)
	}
	return devices
}

// terminalFaultSituations lists the terminals with active faults, in
// session order, each with its active faults in facility order.
func terminalFaultSituations(session *domain.Session) []*agentv1.TerminalFaultSituation {
	if session == nil || session.Facility == nil {
		return nil
	}
	var faults []*agentv1.TerminalFaultSituation
	for _, terminal := range session.Terminals {
		var active []string
		for _, condition := range session.Facility.Conditions {
			if condition.CurrentActive && condition.Terminal != nil && condition.Terminal.TerminalID == terminal.ID {
				active = append(active, condition.ID)
			}
		}
		if len(active) != 0 {
			faults = append(faults, &agentv1.TerminalFaultSituation{
				TerminalId: terminal.ID, TerminalName: terminal.Name, ActiveConditionIds: active,
			})
		}
	}
	return faults
}

// deviceState is the name of device's state stateID, or stateID when the
// device has no such state.
func deviceState(device domain.FacilityDevice, stateID string) string {
	for _, state := range device.States {
		if state.ID == stateID {
			return state.Name
		}
	}
	return stateID
}

// pendingDecisions lists the requests waiting for the GM in the order the
// Overseer shows them, each with what approving and rejecting would change
// (FR-032).
func pendingDecisions(overseer Overseer, snapshot Snapshot) []*agentv1.PendingDecision {
	state := snapshot.Coordination
	if state == nil {
		return nil
	}
	var decisions []*agentv1.PendingDecision
	if pending := state.PendingCommandExecution; pending != nil {
		decisions = append(decisions, &agentv1.PendingDecision{
			Request: &agentv1.PendingDecision_CommandExecution{CommandExecution: pendingCommandExecution(pending)},
			Effects: commandDecisionEffects(overseer, snapshot, pending),
		})
	}
	if pending := state.PendingTerminalNavigation; pending != nil {
		decisions = append(decisions, &agentv1.PendingDecision{
			Request: &agentv1.PendingDecision_TerminalNavigation{TerminalNavigation: pendingTerminalNavigation(pending)},
			Effects: terminalChangeEffects(snapshot, pending.SourceTerminalID, &pending.TargetTerminalID, true),
		})
	}
	if pending := state.PendingSwitch; pending != nil {
		decisions = append(decisions, &agentv1.PendingDecision{
			Request: &agentv1.PendingDecision_TerminalSwitch{TerminalSwitch: pendingTerminalSwitch(snapshot, pending)},
			Effects: terminalChangeEffects(snapshot, pending.SourceTerminalID, pending.TargetTerminalID, false),
		})
	}
	return decisions
}

func pendingCommandExecution(pending *domain.MasterPendingCommandExecution) *privatev1.PendingCommandExecution {
	request := &privatev1.PendingCommandExecution{
		RequestId: pending.RequestID, BroadcastId: string(pending.BroadcastID), TerminalId: pending.TerminalID,
		CommandId: pending.CommandID, CommandName: pending.CommandName, ConfirmationText: pending.ConfirmationText,
		CommandMode: string(pending.Mode),
	}
	if action := pending.FacilityAction; action != nil {
		summary := &privatev1.PendingFacilityActionSummary{
			ExpectedFacilityRevision: action.ExpectedFacilityRevision,
			ConditionIds:             slices.Clone(action.AffectedConditionIDs),
			RecoveryProgramId:        action.RecoveryProgramID,
		}
		for _, transition := range action.TransitionRequests {
			summary.DeviceIds = append(summary.DeviceIds, transition.DeviceID)
		}
		request.FacilityAction = summary
	}
	return request
}

func pendingTerminalNavigation(pending *domain.MasterPendingTerminalNavigation) *privatev1.PendingTerminalNavigation {
	direction := playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_UNSPECIFIED
	switch pending.Direction {
	case domain.TerminalNavigationForward:
		direction = playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_FORWARD
	case domain.TerminalNavigationReturn:
		direction = playerv1.TerminalNavigationDirection_TERMINAL_NAVIGATION_DIRECTION_RETURN
	}
	return &privatev1.PendingTerminalNavigation{
		RequestId: pending.RequestID, BroadcastId: string(pending.BroadcastID), Direction: direction,
		SourceTerminalId: pending.SourceTerminalID, SourceTerminalName: pending.SourceTerminalName,
		CommandId: pending.CommandID, CommandName: pending.CommandName,
		TargetTerminalId: pending.TargetTerminalID, TargetTerminalName: pending.TargetTerminalName,
		RouteDepth: pending.RouteDepth,
	}
}

func pendingTerminalSwitch(snapshot Snapshot, pending *domain.MasterPendingSwitch) *privatev1.PendingTerminalSwitch {
	request := &privatev1.PendingTerminalSwitch{
		SwitchId: string(pending.SwitchID), BroadcastId: string(pending.BroadcastID),
		SourceTerminalId: pending.SourceTerminalID, TargetTerminalId: pending.TargetTerminalID,
	}
	if pending.TargetTerminalID != nil {
		request.TerminalId = *pending.TargetTerminalID
		request.TerminalName = terminalName(snapshot, *pending.TargetTerminalID)
	}
	return request
}

// terminalName is the name of terminalID in the session, or terminalID.
func terminalName(snapshot Snapshot, terminalID string) string {
	if snapshot.Session != nil {
		if terminal := terminalByID(snapshot.Session, terminalID); terminal != nil {
			return terminal.Name
		}
	}
	return terminalID
}

// commandDecisionEffects describes what approving and rejecting a player's
// command request would change (FR-032): the command state and menu name
// from the authored command, each device transition and fault change of its
// facility action from the authored facility, and what the players of the
// terminal would see, from App.PreviewFacility. The coordinator decides the
// outcome; these lines only describe the paths it takes.
func commandDecisionEffects(overseer Overseer, snapshot Snapshot, pending *domain.MasterPendingCommandExecution) *agentv1.DecisionEffects {
	subject := "Команда " + Quote(pending.CommandName)
	var terminal *domain.Terminal
	var command *domain.ContentNode
	if snapshot.Session != nil {
		if terminal = terminalByID(snapshot.Session, pending.TerminalID); terminal != nil {
			command = findNode(&terminal.Root, pending.CommandID)
		}
	}
	effects := &agentv1.DecisionEffects{}
	if pending.Mode == domain.CommandApprovalModeStateChange {
		effects.OnApprove = append(effects.OnApprove, EffectLine(subject, "не выполнена", "выполнена"))
		if command != nil && command.StateChange != nil {
			effects.OnApprove = append(effects.OnApprove, stateChangeEffects(terminal, command, pending.CommandName)...)
		}
		effects.OnApprove = append(effects.OnApprove, facilityEffects(overseer, snapshot, terminal, pending)...)
	} else {
		effects.OnApprove = append(effects.OnApprove, subject+" выполнится, её состояние не изменится")
	}
	if command != nil && command.Text != "" {
		effects.OnApprove = append(effects.OnApprove, "Игроки увидят вывод команды: "+Quote(command.Text))
	}
	effects.OnReject = append(effects.OnReject, subject+" не выполнится, её состояние не изменится")
	if pending.FacilityAction != nil {
		effects.OnReject = append(effects.OnReject, "Устройства не изменятся")
	}
	effects.OnReject = append(effects.OnReject, "Игроки увидят отказ Смотрителя")
	return effects
}

// stateChangeEffects describes the authored presentation change of a
// state-changing command's first execution: its completed menu name, which
// shows only when no facility name variant names the command, and the entry
// block it rewrites.
func stateChangeEffects(terminal *domain.Terminal, command *domain.ContentNode, displayed string) []string {
	var lines []string
	change := command.StateChange
	if change.CompletedName != "" && change.CompletedName != displayed && len(command.FacilityNameVariants) == 0 {
		lines = append(lines, "Пункт меню "+Quote(displayed)+": станет "+Quote(change.CompletedName))
	}
	if content := change.EntryContentChange; content != nil {
		if entry := entryWithBlock(terminal.Root, content.BlockID); entry != nil {
			lines = append(lines, "Запись "+Quote(entry.Name)+": текст сменится на "+Quote(content.CompletedText))
		}
	}
	return lines
}

// entryWithBlock returns the entry of root that holds block blockID.
func entryWithBlock(root domain.ContentNode, blockID string) *domain.ContentNode {
	var found *domain.ContentNode
	walkContent(root, func(node domain.ContentNode) {
		if found != nil || node.Type != domain.NodeEntry {
			return
		}
		for _, block := range node.Blocks {
			if block.ID == blockID {
				found = &node
				return
			}
		}
	})
	return found
}

// facilityEffects describes the device transitions and fault changes of the
// request's facility action, then what the terminal's players would see once
// each device is in its new state.
func facilityEffects(overseer Overseer, snapshot Snapshot, terminal *domain.Terminal, pending *domain.MasterPendingCommandExecution) []string {
	action := pending.FacilityAction
	if action == nil || snapshot.Session == nil || snapshot.Session.Facility == nil {
		return nil
	}
	facility := snapshot.Session.Facility
	var lines []string
	requests := action.TransitionRequests
	if program := action.RecoveryProgramID; program != nil {
		if recovery := recoveryProgramByID(facility, *program); recovery != nil {
			lines = append(lines, "Выполнится программа восстановления "+Quote(recovery.Name))
		}
		if len(requests) == 0 {
			requests, _ = domain.ExpandRecoveryProgram(facility, *program)
		}
	}
	return append(lines, transitionEffects(overseer, snapshot, pending.TerminalID, terminal, requests)...)
}

// transitionEffects describes each device transition of requests with the
// fault changes it makes, then what the players of terminalID would see once
// each device is in its new state. An empty terminalID describes no view.
func transitionEffects(
	overseer Overseer, snapshot Snapshot, terminalID string, terminal *domain.Terminal,
	requests []domain.FacilityTransitionRequest,
) []string {
	if snapshot.Session == nil || snapshot.Session.Facility == nil {
		return nil
	}
	facility := snapshot.Session.Facility
	var lines []string
	var targets []*privatev1.PreviewFacilityDeviceState
	for _, request := range requests {
		device := deviceByID(facility, request.DeviceID)
		if device == nil {
			continue
		}
		transition := transitionByID(*device, request.TransitionID)
		if transition == nil {
			continue
		}
		lines = append(lines, EffectLine(device.Name,
			deviceState(*device, device.CurrentStateID), deviceState(*device, transition.DestinationStateID)))
		for _, effect := range transition.ConditionEffects {
			condition := conditionByID(facility, effect.ConditionID)
			if condition == nil || condition.CurrentActive == effect.Active {
				continue
			}
			lines = append(lines, EffectLine("Неисправность "+Quote(condition.Name),
				faultState(condition.CurrentActive), faultState(effect.Active)))
		}
		targets = append(targets, &privatev1.PreviewFacilityDeviceState{
			DeviceId: device.ID, StateId: transition.DestinationStateID,
		})
	}
	for _, target := range targets {
		lines = appendPreviewLines(lines, overseer, snapshot, terminalID, terminal, &privatev1.PreviewFacilityRequest{
			Preview: &privatev1.PreviewFacilityRequest_DeviceState{DeviceState: target},
		})
	}
	return lines
}

// appendPreviewLines appends to lines what the players of terminalID would
// see under the override of request, as App.PreviewFacility reports it,
// leaving out lines already there. It fills the request's revision and
// terminal. An empty terminalID or a refused preview adds nothing.
func appendPreviewLines(
	lines []string, overseer Overseer, snapshot Snapshot, terminalID string, terminal *domain.Terminal,
	request *privatev1.PreviewFacilityRequest,
) []string {
	if terminalID == "" {
		return lines
	}
	request.ExpectedFacilityRevision = snapshot.FacilityRevision()
	request.TerminalId = terminalID
	preview := overseer.PreviewFacility(request)
	if !preview.GetOk() {
		return lines
	}
	for _, difference := range preview.GetDifferences() {
		if line := differenceLine(difference, terminal); line != "" && !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	return lines
}

// playersSeePrefix starts an effect line that says what players of the
// active terminal would see change.
const playersSeePrefix = "Игроки увидят: "

// previewKinds maps the differences live.CandidateDifferences lists to the
// kinds of the Overseer's preview, which differenceLine describes.
var previewKinds = map[live.PreviewDifferenceKind]privatev1.PreviewDifferenceKind{
	live.PreviewDifferenceNameChanged:        privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_NAME_CHANGED,
	live.PreviewDifferenceTextChanged:        privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_TEXT_CHANGED,
	live.PreviewDifferenceAppears:            privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_APPEARS,
	live.PreviewDifferenceDisappears:         privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_DISAPPEARS,
	live.PreviewDifferenceBecomesAvailable:   privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_BECOMES_AVAILABLE,
	live.PreviewDifferenceBecomesUnavailable: privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_BECOMES_UNAVAILABLE,
}

// appendCandidateLines adds what players of terminal would see change if
// the facility became after and the terminal's executed commands
// afterCommands: the lines appendPreviewLines adds for one device state or
// fault, for a change of several at once, such as a reset.
func appendCandidateLines(
	lines []string, snapshot Snapshot, terminal *domain.Terminal,
	after *domain.Facility, afterCommands map[string]domain.CommandExecutionState,
) []string {
	if terminal == nil || snapshot.Session == nil {
		return lines
	}
	for _, difference := range live.CandidateDifferences(*terminal, snapshot.Session.Facility, after, afterCommands) {
		line := differenceLine(&privatev1.PreviewDifference{
			Kind: previewKinds[difference.Kind], NodeId: difference.NodeID,
			Before: difference.Before, After: difference.After,
		}, terminal)
		if line != "" && !slices.Contains(lines, line) {
			lines = append(lines, line)
		}
	}
	return lines
}

func faultState(active bool) string {
	if active {
		return "активна"
	}
	return "не активна"
}

// differenceLine describes one change of the players' view that
// App.PreviewFacility reports, with the names players would see.
func differenceLine(difference *privatev1.PreviewDifference, terminal *domain.Terminal) string {
	name := difference.GetNodeId()
	if terminal != nil {
		if node := findNode(&terminal.Root, name); node != nil {
			name = node.Name
		}
	}
	const prefix = playersSeePrefix
	const item = "пункт "
	switch difference.GetKind() {
	case privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_NAME_CHANGED:
		return prefix + item + Quote(difference.GetBefore()) + " → " + Quote(difference.GetAfter())
	case privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_TEXT_CHANGED:
		return prefix + "в записи " + Quote(name) + " текст → " + Quote(difference.GetAfter())
	case privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_APPEARS:
		return prefix + "появится пункт " + Quote(difference.GetAfter())
	case privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_DISAPPEARS:
		return prefix + "пропадёт пункт " + Quote(difference.GetBefore())
	case privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_BECOMES_AVAILABLE:
		return prefix + item + Quote(name) + " станет доступен"
	case privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_BECOMES_UNAVAILABLE:
		return prefix + item + Quote(name) + " станет недоступен"
	default:
		return ""
	}
}

// terminalChangeEffects describes what approving and rejecting a change of
// the active terminal would change: a player's terminal navigation request,
// or the Overseer's pending switch, whose approval keeps or discards the
// unfinished hack as the GM chooses. A nil target clears the players'
// screen.
func terminalChangeEffects(snapshot Snapshot, sourceID string, targetID *string, playerRequest bool) *agentv1.DecisionEffects {
	source := Quote(terminalName(snapshot, sourceID))
	effects := &agentv1.DecisionEffects{}
	if targetID == nil || *targetID == "" {
		effects.OnApprove = append(effects.OnApprove,
			EffectLine("Активный терминал", source, "нет"), "Игроки не увидят ни одного терминала")
	} else {
		target := Quote(terminalName(snapshot, *targetID))
		effects.OnApprove = append(effects.OnApprove,
			EffectLine("Активный терминал", source, target), "Игроки увидят терминал "+target)
	}
	if !playerRequest {
		effects.OnApprove = append(effects.OnApprove,
			"Незавершённый взлом терминала "+source+": сохранится или сбросится, как выберет ведущий")
		effects.OnReject = append(effects.OnReject, "Активный терминал не изменится: "+source)
		return effects
	}
	effects.OnReject = append(effects.OnReject, "Игроки останутся на терминале "+source, "Игроки увидят отказ Смотрителя")
	return effects
}

func transitionByID(device domain.FacilityDevice, id string) *domain.FacilityDeviceTransition {
	for index := range device.Transitions {
		if device.Transitions[index].ID == id {
			return &device.Transitions[index]
		}
	}
	return nil
}

func conditionByID(facility *domain.Facility, id string) *domain.DiagnosticCondition {
	for index := range facility.Conditions {
		if facility.Conditions[index].ID == id {
			return &facility.Conditions[index]
		}
	}
	return nil
}

func recoveryProgramByID(facility *domain.Facility, id string) *domain.RecoveryProgram {
	for index := range facility.RecoveryPrograms {
		if facility.RecoveryPrograms[index].ID == id {
			return &facility.RecoveryPrograms[index]
		}
	}
	return nil
}
