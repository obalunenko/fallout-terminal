package agent

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	persistencev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/persistence/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
)

// checkAttempts bounds how often the overview re-reads the check until it
// reflects the same session revision as the snapshot.
const checkAttempts = 3

func errNoSession() error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION,
		"Сессия не открыта. Откройте или создайте сессию в Смотрителе или через open_session и create_session.")
}

func errTerminalNotFound(terminalID string) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, "Терминала с ID %q нет в сессии.", terminalID)
}

// persistedSession returns session in its session JSON form. The canonical
// session is always valid, so a failure is internal.
func persistedSession(session domain.Session) (*persistencev1.Session, error) {
	persisted, err := sessionservice.SessionToProto(session)
	if err != nil {
		return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL, "Не удалось прочитать сессию.")
	}
	return persisted, nil
}

// GetSessionOverview returns the get_session_overview handler
// (contracts/agent-tools.md #2): the open session's terminals with their
// menu nodes, groups, devices with their states, transitions, and bindings,
// conditions with their recovery paths, recovery programs, and the roster's
// characters, each with the IDs later calls address (FR-015); the revisions;
// and the results of App.CheckSession for the same session revision. It
// carries names and IDs only, never authored texts, so it stays small. It
// never changes state.
func GetSessionOverview(overseer Overseer) Handler {
	return func(_ context.Context, call *Call) (Reply, error) {
		check, snapshot := checkedSnapshot(overseer, call.Snapshot)
		if snapshot.Session == nil {
			return Reply{}, errNoSession()
		}
		session := *snapshot.Session
		persisted, err := persistedSession(session)
		if err != nil {
			return Reply{}, err
		}
		groups := domain.EnsureTerminalGroups(session).TerminalGroups
		overview := &agentv1.SessionOverview{
			Revisions:             snapshot.Revisions(),
			Name:                  session.Name,
			PlayerConfigReference: session.PlayerConfig,
			TerminalGroups:        terminalGroupsToProto(groups),
		}
		for _, terminal := range session.Terminals {
			overview.Terminals = append(overview.Terminals, terminalSummary(terminal, groups))
		}
		if facility := session.Facility; facility != nil {
			addOverviewFacility(overview, session.Terminals, facility, persisted.GetFacility())
		}
		overview.Characters = overviewCharacters(snapshot.Coordination)
		for _, finding := range append(check.Problems, check.Notes...) {
			overview.Validation = append(overview.Validation, findingIssue(finding))
		}
		return Immediate(overview), nil
	}
}

// addOverviewFacility adds facility, the open session's facility, and
// persisted, its session JSON form, to overview: the devices with the menu
// nodes bound to them among terminals, the faults, and the recovery
// programs with theirs, with the fault and program counts.
func addOverviewFacility(
	overview *agentv1.SessionOverview, terminals []domain.Terminal, facility *domain.Facility, persisted *persistencev1.Facility,
) {
	bindings := indexBindings(terminals)
	for index, device := range facility.Devices {
		summary := deviceSummary(device, persisted.GetDevices()[index], facility)
		summary.Bindings = bindings.devices[device.ID]
		overview.Devices = append(overview.Devices, summary)
	}
	for index, condition := range facility.Conditions {
		overview.Conditions = append(overview.Conditions, conditionSummary(condition, persisted.GetConditions()[index]))
	}
	for _, program := range persisted.GetRecoveryPrograms() {
		overview.RecoveryPrograms = append(overview.RecoveryPrograms, &agentv1.RecoveryProgramSummary{
			Id: program.GetId(), Name: program.GetName(), Transitions: program.GetTransitions(),
			Bindings: bindings.programs[program.GetId()],
		})
	}
	overview.ConditionCount = uint32(len(facility.Conditions))
	overview.RecoveryProgramCount = uint32(len(facility.RecoveryPrograms))
}

// overviewCharacters lists the roster's characters of coordination for the
// overview, or nil without a coordination state.
func overviewCharacters(coordination *domain.MasterCoordinationState) []*agentv1.CharacterSummary {
	if coordination == nil {
		return nil
	}
	var characters []*agentv1.CharacterSummary
	for _, character := range coordination.Roster {
		characters = append(characters, &agentv1.CharacterSummary{
			Id: string(character.ID), DisplayName: character.Name,
		})
	}
	return characters
}

// checkedSnapshot returns App's session check together with a snapshot of
// the session revision it checked, re-reading both a few times when a change
// lands between them.
func checkedSnapshot(overseer Overseer, snapshot Snapshot) (SessionCheck, Snapshot) {
	var check SessionCheck
	for range checkAttempts {
		check = overseer.CheckSession()
		if !check.OK || (check.SessionRevision == snapshot.SessionRevision && check.AuthoringRevision == snapshot.AuthoringRevision) {
			break
		}
		snapshot = overseer.Snapshot()
	}
	return check, snapshot
}

func terminalSummary(terminal domain.Terminal, groups []domain.TerminalGroup) *agentv1.TerminalSummary {
	summary := &agentv1.TerminalSummary{
		Id: terminal.ID, Name: terminal.Name, HackLevel: int32(terminal.HackLevel),
		ExecutedCommandCount: uint32(len(terminal.CommandStates)),
	}
	for _, group := range groups {
		if slices.Contains(group.TerminalIDs, terminal.ID) {
			summary.GroupId = group.ID
			break
		}
	}
	summary.Nodes = menuNodes(terminal.Root)
	// The counts leave out the root folder, which comes first.
	for _, node := range summary.Nodes[1:] {
		switch node.GetKind() {
		case agentv1.MenuNodeKind_MENU_NODE_KIND_FOLDER:
			summary.FolderCount++
		case agentv1.MenuNodeKind_MENU_NODE_KIND_ENTRY:
			summary.EntryCount++
		case agentv1.MenuNodeKind_MENU_NODE_KIND_COMMAND:
			summary.CommandCount++
		}
	}
	return summary
}

var menuNodeKinds = map[string]agentv1.MenuNodeKind{
	domain.NodeFolder:  agentv1.MenuNodeKind_MENU_NODE_KIND_FOLDER,
	domain.NodeEntry:   agentv1.MenuNodeKind_MENU_NODE_KIND_ENTRY,
	domain.NodeCommand: agentv1.MenuNodeKind_MENU_NODE_KIND_COMMAND,
}

var commandModes = map[domain.CommandBehavior]agentv1.CommandMode{
	domain.CommandBehaviorOrdinary:           agentv1.CommandMode_COMMAND_MODE_ORDINARY,
	domain.CommandBehaviorStateChange:        agentv1.CommandMode_COMMAND_MODE_STATE_CHANGE,
	domain.CommandBehaviorTerminalTransition: agentv1.CommandMode_COMMAND_MODE_TERMINAL_TRANSITION,
}

// menuNodes lists root and its descendants without their texts, each parent
// before its children and siblings in order.
func menuNodes(root domain.ContentNode) []*agentv1.MenuNodeSummary {
	var nodes []*agentv1.MenuNodeSummary
	var visit func(node domain.ContentNode, parentID string)
	visit = func(node domain.ContentNode, parentID string) {
		summary := &agentv1.MenuNodeSummary{
			Id: node.ID, ParentId: parentID, Kind: menuNodeKinds[node.Type], Name: node.Name,
		}
		if node.Type == domain.NodeCommand {
			summary.CommandMode = commandModes[node.Behavior()]
			if node.TerminalTransition != nil {
				summary.TargetTerminalId = node.TerminalTransition.TargetTerminalID
			}
		}
		for _, block := range node.Blocks {
			summary.BlockIds = append(summary.BlockIds, block.ID)
		}
		nodes = append(nodes, summary)
		for _, child := range node.Children {
			visit(child, node.ID)
		}
	}
	visit(root, "")
	return nodes
}

func deviceSummary(device domain.FacilityDevice, persisted *persistencev1.FacilityDevice, facility *domain.Facility) *agentv1.DeviceSummary {
	summary := &agentv1.DeviceSummary{
		Id: device.ID, Name: device.Name, Kind: persisted.GetKind(),
		InitialStateId: device.InitialStateID, CurrentStateId: device.CurrentStateID,
		StateCount: uint32(len(device.States)), TransitionCount: uint32(len(device.Transitions)),
		States: persisted.GetStates(),
	}
	for _, transition := range device.Transitions {
		summary.Transitions = append(summary.Transitions, &agentv1.DeviceTransitionSummary{
			Id: transition.ID, Name: transition.Name,
			SourceStateId: transition.SourceStateID, DestinationStateId: transition.DestinationStateID,
			Recovery: transition.Recovery,
		})
	}
	for _, condition := range facility.Conditions {
		if condition.CurrentActive && condition.Device != nil && condition.Device.DeviceID == device.ID {
			summary.ActiveFaultCount++
		}
	}
	return summary
}

func conditionSummary(condition domain.DiagnosticCondition, persisted *persistencev1.DiagnosticCondition) *agentv1.ConditionSummary {
	summary := &agentv1.ConditionSummary{Id: condition.ID, Name: condition.Name, Recovery: persisted.GetRecovery()}
	switch {
	case condition.Device != nil:
		summary.DeviceId = condition.Device.DeviceID
	case condition.Terminal != nil:
		summary.TerminalId = condition.Terminal.TerminalID
	}
	return summary
}

// bindingIndex holds, in session order, the menu nodes that refer to each
// device and to each recovery program.
type bindingIndex struct {
	devices  map[string][]*agentv1.FacilityBinding
	programs map[string][]*agentv1.FacilityBinding
}

// indexBindings collects every reference a menu node makes to the facility:
// its display rules and command transitions by device, and its command's
// recovery program by program. They are the menu references
// App.InspectFacilityDependencies reports, under the same kinds.
func indexBindings(terminals []domain.Terminal) bindingIndex {
	index := bindingIndex{
		devices:  make(map[string][]*agentv1.FacilityBinding),
		programs: make(map[string][]*agentv1.FacilityBinding),
	}
	for _, terminal := range terminals {
		walkContent(terminal.Root, func(node domain.ContentNode) {
			index.addDisplayRules(terminal.ID, node)
			index.addCommandAction(terminal.ID, node)
		})
	}
	return index
}

// addDisplayRules adds the display rules of node, a menu node of the
// terminal terminalID, by device: its name variants, its visibility and
// availability, and its blocks' text variants, in that order.
func (b *bindingIndex) addDisplayRules(terminalID string, node domain.ContentNode) {
	rule := func(kind privatev1.FacilityDependencyKind, blockID string, when domain.FacilityStateEquality) {
		b.devices[when.DeviceID] = append(b.devices[when.DeviceID], &agentv1.FacilityBinding{
			Kind: kind, TerminalId: terminalID, NodeId: node.ID, BlockId: blockID, StateId: when.StateID,
		})
	}
	for _, variant := range node.FacilityNameVariants {
		rule(privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_NAME_VARIANT, "", variant.When)
	}
	if node.VisibleWhen != nil {
		rule(privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_VISIBILITY, "", *node.VisibleWhen)
	}
	if node.AvailableWhen != nil {
		rule(privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_AVAILABILITY, "", *node.AvailableWhen)
	}
	for _, block := range node.Blocks {
		for _, variant := range block.FacilityTextVariants {
			rule(privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_ENTRY_CONTENT_VARIANT, block.ID, variant.When)
		}
	}
}

// addCommandAction adds the facility action of the command node, a menu
// node of the terminal terminalID, when it has one: its transitions by
// device and its recovery program by program.
func (b *bindingIndex) addCommandAction(terminalID string, node domain.ContentNode) {
	if node.StateChange == nil || node.StateChange.FacilityAction == nil {
		return
	}
	action := node.StateChange.FacilityAction
	if action.Transitions != nil {
		for _, request := range action.Transitions.Transitions {
			b.devices[request.DeviceID] = append(b.devices[request.DeviceID], &agentv1.FacilityBinding{
				Kind:       privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_COMMAND_ACTION,
				TerminalId: terminalID, NodeId: node.ID, TransitionId: request.TransitionID,
			})
		}
	}
	if programID := action.RecoveryProgramID; programID != nil {
		b.programs[*programID] = append(b.programs[*programID], &agentv1.FacilityBinding{
			Kind:       privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_COMMAND_ACTION,
			TerminalId: terminalID, NodeId: node.ID,
		})
	}
}

// findingIssue maps one session-check finding to the validation issue the
// overview lists, with the finding's most specific item as its target.
func findingIssue(finding domain.SessionFinding) *agentv1.ValidationIssue {
	issue := &agentv1.ValidationIssue{
		Code: string(finding.Kind), Message: finding.Message, TerminalId: finding.TerminalID, NodeId: finding.NodeID,
	}
	switch {
	case finding.ConditionID != "":
		issue.EntityKind, issue.EntityId = string(domain.FacilityEntityKindCondition), finding.ConditionID
	case finding.TransitionID != "":
		issue.EntityKind, issue.EntityId = string(domain.FacilityEntityKindDeviceTransition), finding.TransitionID
	case finding.StateID != "":
		issue.EntityKind, issue.EntityId = string(domain.FacilityEntityKindDeviceState), finding.StateID
	case finding.DeviceID != "":
		issue.EntityKind, issue.EntityId = string(domain.FacilityEntityKindDevice), finding.DeviceID
	case finding.GroupID != "":
		issue.EntityKind, issue.EntityId = "terminal-group", finding.GroupID
	case finding.CharacterID != "":
		issue.EntityKind, issue.EntityId = "character", string(finding.CharacterID)
	}
	return issue
}

func terminalGroupsToProto(groups []domain.TerminalGroup) []*persistencev1.TerminalGroup {
	result := make([]*persistencev1.TerminalGroup, len(groups))
	for index, group := range groups {
		result[index] = &persistencev1.TerminalGroup{
			Id: group.ID, Name: group.Name, TerminalIds: append([]string(nil), group.TerminalIDs...),
		}
	}
	return result
}

func terminalGroupsFromProto(groups []*persistencev1.TerminalGroup) []domain.TerminalGroup {
	result := make([]domain.TerminalGroup, len(groups))
	for index, group := range groups {
		result[index] = domain.TerminalGroup{
			ID: group.GetId(), Name: group.GetName(), TerminalIDs: append([]string{}, group.GetTerminalIds()...),
		}
	}
	return result
}

// GetTerminal is the get_terminal handler (contracts/agent-tools.md #3): one
// terminal of the canonical session with its whole menu tree, in session
// JSON form. It never changes state.
func GetTerminal(_ context.Context, call *Call) (Reply, error) {
	request := call.Request.(*agentv1.GetTerminalRequest)
	session := call.Snapshot.Session
	if session == nil {
		return Reply{}, errNoSession()
	}
	terminalID := request.GetTerminalId()
	if strings.TrimSpace(terminalID) == "" {
		return Reply{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, "Укажите terminal_id.")
	}
	persisted, err := persistedSession(*session)
	if err != nil {
		return Reply{}, err
	}
	for index, terminal := range session.Terminals {
		if terminal.ID != terminalID {
			continue
		}
		detail := &agentv1.TerminalDetail{Revisions: call.Snapshot.Revisions(), Terminal: persisted.GetTerminals()[index]}
		if group, ok := domain.TerminalGroupFor(domain.EnsureTerminalGroups(*session), terminalID); ok {
			detail.GroupId = group.ID
		}
		return Immediate(detail), nil
	}
	return Reply{}, errTerminalNotFound(terminalID)
}

// GetFacility is the get_facility handler (contracts/agent-tools.md #4): the
// canonical facility with its devices, faults, and recovery programs, in
// session JSON form. It never changes state.
func GetFacility(_ context.Context, call *Call) (Reply, error) {
	session := call.Snapshot.Session
	if session == nil {
		return Reply{}, errNoSession()
	}
	persisted, err := persistedSession(*session)
	if err != nil {
		return Reply{}, err
	}
	facility := persisted.GetFacility()
	if facility == nil {
		facility = &persistencev1.Facility{}
	}
	return Immediate(&agentv1.FacilityDetail{Revisions: call.Snapshot.Revisions(), Facility: facility}), nil
}

// PreviewTerminal returns the preview_terminal handler
// (contracts/agent-tools.md #5): what players see on one terminal now, from
// App.DescribePresentation, and under a chosen device state or fault, from
// App.PreviewFacility. The based-on revisions are passed through; a variant
// the request bases on no revision reads those of the current view, so both
// views reflect one session revision, which the result's revisions name. It
// never changes the players' screens or the session (FR-021).
func PreviewTerminal(overseer Overseer) Handler {
	return func(_ context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.PreviewTerminalRequest)
		terminalID, err := previewTerminalID(call.Snapshot.Session, request)
		if err != nil {
			return Reply{}, err
		}
		presentation := overseer.DescribePresentation(request.GetBasedOnAuthoringRevision())
		if !presentation.GetOk() {
			return Reply{}, facilityFailure(presentation.GetFailure(), nil)
		}
		read, ok := snapshotOfRead(overseer, call.Snapshot, reflectsPresentation(presentation))
		if !ok {
			return Reply{}, errReadMoved()
		}
		result := &agentv1.PreviewTerminalResult{Revisions: read.Revisions(), Current: presentedTerminal(presentation, terminalID)}
		if result.Current == nil {
			return Reply{}, errTerminalNotFound(terminalID)
		}
		previewRequest, ok := previewFacilityRequest(request, presentation, terminalID)
		if !ok {
			return Immediate(result), nil
		}
		preview := overseer.PreviewFacility(previewRequest)
		if !preview.GetOk() {
			return Reply{}, facilityFailure(preview.GetFailure(), preview.GetIssues())
		}
		result.Preview = preview
		return Immediate(result), nil
	}
}

// previewTerminalID returns the terminal a preview_terminal request names,
// refusing a call without an open session, without a terminal ID, or with
// one session does not hold.
func previewTerminalID(session *domain.Session, request *agentv1.PreviewTerminalRequest) (string, error) {
	if session == nil {
		return "", errNoSession()
	}
	terminalID := request.GetTerminalId()
	if strings.TrimSpace(terminalID) == "" {
		return "", Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, "Укажите terminal_id.")
	}
	if terminalByID(session, terminalID) == nil {
		return "", errTerminalNotFound(terminalID)
	}
	return terminalID, nil
}

// reflectsPresentation reports whether a snapshot has the session,
// authoring, and facility revisions App described presentation at.
func reflectsPresentation(presentation *privatev1.DescribePresentationResult) func(Snapshot) bool {
	return func(s Snapshot) bool {
		return s.SessionRevision == presentation.GetSessionRevision() &&
			s.AuthoringRevision == presentation.GetAuthoringRevision() &&
			s.FacilityRevision() == presentation.GetFacilityRevision()
	}
}

// presentedTerminal returns the view of the terminal terminalID that
// presentation describes, the last one when it describes several, or nil.
func presentedTerminal(presentation *privatev1.DescribePresentationResult, terminalID string) *privatev1.TerminalPresentation {
	var current *privatev1.TerminalPresentation
	for _, terminal := range presentation.GetTerminals() {
		if terminal.GetTerminalId() == terminalID {
			current = terminal
		}
	}
	return current
}

// previewFacilityRequest builds the App.PreviewFacility request of the
// variant request chooses for the terminal terminalID, at the revisions of
// presentation unless request bases it on another facility revision. ok is
// false when request chooses no variant.
func previewFacilityRequest(
	request *agentv1.PreviewTerminalRequest, presentation *privatev1.DescribePresentationResult, terminalID string,
) (previewRequest *privatev1.PreviewFacilityRequest, ok bool) {
	previewRequest = &privatev1.PreviewFacilityRequest{
		ExpectedFacilityRevision:  cmp.Or(request.GetBasedOnFacilityRevision(), presentation.GetFacilityRevision()),
		TerminalId:                terminalID,
		ExpectedAuthoringRevision: presentation.GetAuthoringRevision(),
	}
	switch variant := request.GetVariant().(type) {
	case nil:
		return nil, false
	case *agentv1.PreviewTerminalRequest_DeviceState:
		previewRequest.Preview = &privatev1.PreviewFacilityRequest_DeviceState{DeviceState: variant.DeviceState}
	case *agentv1.PreviewTerminalRequest_Condition:
		previewRequest.Preview = &privatev1.PreviewFacilityRequest_Condition{Condition: variant.Condition}
	}
	return previewRequest, true
}

// InspectDependencies returns the inspect_dependencies handler
// (contracts/agent-tools.md #6): every reference to one facility entity, from
// App.InspectFacilityDependencies at the current revisions, which the
// result's revisions name. It never changes state.
func InspectDependencies(overseer Overseer) Handler {
	return func(_ context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.InspectDependenciesRequest)
		snapshot := call.Snapshot
		if snapshot.Session == nil {
			return Reply{}, errNoSession()
		}
		if request.GetTarget() == nil {
			return Reply{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, "Укажите target: вид и ID объекта.")
		}
		inspected := overseer.InspectFacilityDependencies(&privatev1.InspectFacilityDependenciesRequest{
			Target:                   request.GetTarget(),
			ExpectedSessionRevision:  snapshot.SessionRevision,
			ExpectedFacilityRevision: snapshot.FacilityRevision(),
		})
		if !inspected.GetOk() {
			return Reply{}, facilityFailure(inspected.GetFailure(), inspected.GetIssues())
		}
		// App verified the session and facility revisions, which two copies
		// of a session share; the document open before and after the read
		// tells them apart.
		if overseer.Snapshot().Document != snapshot.Document {
			return Reply{}, errReadMoved()
		}
		return Immediate(&agentv1.InspectDependenciesResult{Revisions: snapshot.Revisions(), Report: inspected.GetReport()}), nil
	}
}

// snapshotOfRead returns the snapshot whose revisions an App read reflects:
// snapshot, taken before the read, when reflects holds for it, or a fresh
// one when a change landed before the read. It reads at most checkAttempts
// fresh snapshots and reports false when none reflects the read.
func snapshotOfRead(overseer Overseer, snapshot Snapshot, reflects func(Snapshot) bool) (Snapshot, bool) {
	for range checkAttempts {
		if reflects(snapshot) {
			return snapshot, true
		}
		snapshot = overseer.Snapshot()
	}
	return snapshot, reflects(snapshot)
}

// errReadMoved refuses a read whose state kept changing while App read it,
// so no revisions describe it.
func errReadMoved() error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		"Сессия менялась во время чтения. Ничего не изменено; повторите вызов.")
}

// facilityFailure maps a refused App read to an AgentError with the
// Overseer's message for its code.
func facilityFailure(code privatev1.FacilityFailureCode, issues []*privatev1.FacilityIssue) error {
	failure := facilityFailureFromProto(code)
	message, ok := facilityFailureMessages[failure]
	if !ok {
		message = facilityGeneralMessage
	}
	detail := &agentv1.AgentError{Message: message, FacilityIssues: issues}
	switch failure {
	case domain.FacilityFailureStaleRevision:
		detail.Code = agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE
		detail.Message += " Перечитайте ревизии и повторите."
	case domain.FacilityFailureDuplicate:
		// The same decision or play already happened, for example the GM
		// decided this request in the Overseer first.
		detail.Code = agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE
	case domain.FacilityFailureMissingReference:
		detail.Code = agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND
	case domain.FacilityFailureRuntimeContextEnded:
		detail.Code = agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION
	case domain.FacilityFailureInvalidConfiguration:
		detail.Code = agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT
	case domain.FacilityFailurePersistenceFailed:
		detail.Code = agentv1.AgentErrorCode_AGENT_ERROR_CODE_INTERNAL
	default:
		detail.Code = agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED
	}
	return Refuse(detail)
}

func facilityFailureFromProto(code privatev1.FacilityFailureCode) domain.FacilityFailureCode {
	name := strings.TrimPrefix(code.String(), "FACILITY_FAILURE_CODE_")
	return domain.FacilityFailureCode(strings.ReplaceAll(strings.ToLower(name), "_", "-"))
}

func terminalByID(session *domain.Session, terminalID string) *domain.Terminal {
	for index := range session.Terminals {
		if session.Terminals[index].ID == terminalID {
			return &session.Terminals[index]
		}
	}
	return nil
}

// walkContent calls visit for node and each of its descendants, parents
// first.
func walkContent(node domain.ContentNode, visit func(domain.ContentNode)) {
	visit(node)
	for _, child := range node.Children {
		walkContent(child, visit)
	}
}
