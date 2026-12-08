package agent

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/live"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
)

// rootFolderLabel names a terminal's root folder in Russian copy, as the
// Overseer does (ROOT_FOLDER_LABEL in overseer.js).
const rootFolderLabel = "ГЛАВНОЕ МЕНЮ"

// ApplyAuthoringChanges returns the apply_authoring_changes handler
// (contracts/agent-tools.md #12). It builds a candidate from the canonical
// session, applies the changes in order, checks it with the Overseer's
// validation, and saves it as one step through the port's SaveAuthoring
// under an AUTHORING guard, so a step applies whole or not at all (FR-017,
// FR-018). A stale based_on_authoring_revision is refused with the current
// revision and the changed items (FR-019).
//
// The step waits for the GM when it deletes anything (rule D) or, during a
// broadcast, when it changes the active terminal's player view (rule A,
// research R8). Otherwise it applies at once on a ViewBasis, so a step whose
// view's inputs move before App saves it is decided again (FR-033).
func ApplyAuthoringChanges(overseer Overseer) Handler {
	return func(ctx context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.ApplyAuthoringChangesRequest)
		call.Action = "apply_authoring_changes"
		label, err := authoringStepLabel(call, request)
		if err != nil {
			return Reply{}, err
		}
		snapshot := call.Snapshot
		based := request.GetBasedOnAuthoringRevision()

		canonical := *snapshot.Session
		step, err := buildAuthoringStep(canonical, request.GetChanges())
		if err != nil {
			return Reply{}, err
		}
		call.TargetIDs = step.targets
		removed := removedTerminals(canonical, step.candidate)
		rejection, err := authoringStepRejection(snapshot, canonical, step.candidate, removed)
		switch {
		case err != nil:
			return Reply{}, err
		case rejection != nil:
			return Immediate(rejection), nil
		}

		guard := AuthoringGuard(based)
		if len(removed) > 0 {
			guard = guard.And(liveRemovalGuard(removed))
		}
		save := func(ctx context.Context, current Snapshot, basis Basis) (proto.Message, error) {
			result := overseer.SaveAuthoring(ctx, AuthoringSave{
				Session:                   step.candidate,
				ExpectedAuthoringRevision: guard.AppRevisions(current).Authoring,
				CorrelationID:             call.CorrelationID,
				Label:                     label,
				Basis:                     basis,
			})
			return authoringResult(call, based, result, step, canonical)
		}
		if authoringStepWaitsForGM(snapshot, canonical, step) {
			return NeedConfirmation(Confirmation{
				Headline: "Применить шаг " + Quote(label),
				Effects:  step.effects,
				Guard:    guard,
				Apply: func(ctx context.Context, current Snapshot) (proto.Message, error) {
					return save(ctx, current, Basis{})
				},
				Stale: func(current Snapshot) error {
					return staleAuthoringConfirmation(call, based, removed, current)
				},
			}), nil
		}
		// It applies at once because the player view stays as it is. App
		// refuses it when that view's inputs moved before it saves, and the
		// step is decided again: it may now ask the GM.
		basis := ViewBasis(snapshot)
		result, err := save(ctx, snapshot, basis)
		switch {
		case basis.Moved():
			return Reply{}, errDecideAgain
		case err != nil:
			return Reply{}, err
		}
		return Immediate(result), nil
	}
}

// authoringStepLabel returns the label of a step that may be built: one
// with a session, at least one change and a label, based on the current
// authoring revision. It refuses any other step.
func authoringStepLabel(call *Call, request *agentv1.ApplyAuthoringChangesRequest) (string, error) {
	snapshot := call.Snapshot
	if snapshot.Session == nil {
		return "", errNoSession()
	}
	label := strings.TrimSpace(request.GetLabel())
	switch {
	case len(request.GetChanges()) == 0:
		return "", Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, "В шаге нет ни одного изменения.")
	case label == "":
		return "", Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
			"Укажите label: короткую подпись шага для «ОТМЕНИТЬ: CLAUDE: …».")
	}
	if based := request.GetBasedOnAuthoringRevision(); based != snapshot.AuthoringRevision {
		return "", staleStep(call, based, snapshot.AuthoringRevision, snapshot.Session)
	}
	return label, nil
}

// authoringStepRejection returns the REJECTED result of a candidate the
// step may not save, or nil when nothing stands in its way: removed
// terminals the broadcast keeps or commands still use, and the Overseer's
// validation of candidate.
func authoringStepRejection(
	snapshot Snapshot, canonical, candidate domain.Session, removed []string,
) (*agentv1.AuthoringChangeResult, error) {
	live := liveTerminalIssues(snapshot, removed)
	referenced := referencedRemovalIssues(canonical, candidate, removed)
	rejected, err := checkAuthoringCandidate(canonical, candidate)
	switch {
	case err != nil:
		return nil, err
	case len(referenced) > 0:
		// The Overseer refuses these before its validation, in its own
		// words, which replace the validator's (FR-017).
		return rejectedStep(append(live, referenced...), nil), nil
	case rejected != nil || len(live) > 0:
		// Every problem the step has, the live terminals first (FR-017).
		return rejectedStep(append(live, rejected.GetValidation()...), rejected.GetFacilityIssues()), nil
	}
	return nil, nil
}

// authoringStepWaitsForGM reports whether step waits for the GM: when it
// deletes anything (rule D) or, during a broadcast, when it changes the
// active terminal's player view (rule A).
func authoringStepWaitsForGM(snapshot Snapshot, canonical domain.Session, step authoringStep) bool {
	if step.deletes {
		return true
	}
	return snapshot.Broadcasting() && activeViewChanged(canonical, step.candidate, snapshot.ActiveTerminalID())
}

// staleAuthoringConfirmation refuses a waiting step whose guard no longer
// holds in current.
func staleAuthoringConfirmation(call *Call, based uint64, removed []string, current Snapshot) error {
	live := liveTerminalIssues(current, removed)
	if len(live) == 0 {
		return staleStep(call, based, current.AuthoringRevision, current.Session)
	}
	// The GM showed a terminal the step removes; the step can never apply,
	// so rereading would not help.
	var messages []string
	for _, issue := range live {
		messages = append(messages, issue.GetMessage())
	}
	return Refuse(&agentv1.AgentError{
		Code:    agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		Message: strings.Join(messages, " ") + " Ничего не сохранено.",
		Issues:  live,
	})
}

// authoringStep is a step applied to a candidate session.
type authoringStep struct {
	// candidate is the canonical session with the changes applied, its
	// terminal groups and command states merged as App merges them.
	candidate domain.Session
	// effects describe every change, one line or more per change (FR-034).
	effects []string
	// deletes is true when the step removes a terminal, node, entry block,
	// state-dependent name or text, transition or recovery program assigned
	// to a command, device state or transition, device, fault or one of its
	// recovery paths, or recovery program or one of its steps (rule D).
	deletes bool
	// targets are the IDs the step touches, for the agent.request record.
	targets []string
}

// stepBuilder applies the changes of one step, in order, to a candidate.
type stepBuilder struct {
	step  authoringStep
	index int
}

func buildAuthoringStep(canonical domain.Session, changes []*agentv1.AuthoringChange) (authoringStep, error) {
	b := &stepBuilder{step: authoringStep{candidate: domain.CloneSession(canonical)}}
	for index, change := range changes {
		b.index = index
		if err := b.apply(change); err != nil {
			return authoringStep{}, err
		}
	}
	finishCandidate(&b.step.candidate)
	// App's save merges the groups as finishCandidate does, so the step
	// creates, shrinks, or removes the groups it shows (FR-034).
	b.step.effects = append(b.step.effects, describeGroupChanges(canonical, b.step.candidate,
		domain.EnsureTerminalGroups(canonical).TerminalGroups, b.step.candidate.TerminalGroups)...)
	return b.step, nil
}

// invalid refuses the current change as malformed.
func (b *stepBuilder) invalid(format string, args ...any) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
		"Изменение %d: %s Ничего не применено.", b.index+1, fmt.Sprintf(format, args...))
}

// notFound refuses the current change for an unknown target.
func (b *stepBuilder) notFound(format string, args ...any) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
		"Изменение %d: %s Ничего не применено.", b.index+1, fmt.Sprintf(format, args...))
}

func (b *stepBuilder) effect(line string) {
	b.step.effects = append(b.step.effects, line)
}

func (b *stepBuilder) target(id string) {
	if id != "" && !slices.Contains(b.step.targets, id) {
		b.step.targets = append(b.step.targets, id)
	}
}

func (b *stepBuilder) apply(change *agentv1.AuthoringChange) error {
	switch c := change.GetChange().(type) {
	case *agentv1.AuthoringChange_PutTerminal:
		return b.putTerminal(c.PutTerminal.GetTerminal())
	case *agentv1.AuthoringChange_DeleteTerminal:
		return b.deleteTerminal(c.DeleteTerminal.GetTerminalId())
	case *agentv1.AuthoringChange_PutNode:
		return b.putNode(c.PutNode)
	case *agentv1.AuthoringChange_DeleteNode:
		return b.deleteNode(c.DeleteNode.GetTerminalId(), c.DeleteNode.GetNodeId())
	case *agentv1.AuthoringChange_PutDevice:
		return b.putDevice(c.PutDevice)
	case *agentv1.AuthoringChange_DeleteDevice:
		return b.deleteDevice(c.DeleteDevice.GetDeviceId())
	case *agentv1.AuthoringChange_PutCondition:
		return b.putCondition(c.PutCondition)
	case *agentv1.AuthoringChange_DeleteCondition:
		return b.deleteCondition(c.DeleteCondition.GetConditionId())
	case *agentv1.AuthoringChange_PutRecoveryProgram:
		return b.putRecoveryProgram(c.PutRecoveryProgram)
	case *agentv1.AuthoringChange_DeleteRecoveryProgram:
		return b.deleteRecoveryProgram(c.DeleteRecoveryProgram.GetProgramId())
	default:
		return b.invalid("задайте ровно одно поле изменения.")
	}
}

func (b *stepBuilder) putTerminal(settings *agentv1.TerminalSettings) error {
	if settings == nil || strings.TrimSpace(settings.GetId()) == "" {
		return b.invalid("укажите terminal.id.")
	}
	id := settings.GetId()
	b.target(id)
	candidate := &b.step.candidate
	terminal := terminalByID(candidate, id)
	if terminal == nil {
		candidate.Terminals = append(candidate.Terminals, domain.Terminal{
			ID: id, Name: settings.GetName(), HackLevel: int(settings.GetHackLevel()), IntroText: settings.GetIntroText(),
			Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}},
		})
		b.effect("Новый терминал " + Quote(settings.GetName()))
		return nil
	}
	subject := "Терминал " + Quote(terminal.Name)
	changed := false
	if terminal.Name != settings.GetName() {
		b.effect(EffectLine("Терминал", Quote(terminal.Name), Quote(settings.GetName())))
		changed = true
	}
	if terminal.HackLevel != int(settings.GetHackLevel()) {
		b.effect(EffectLine(subject+": уровень взлома", strconv.Itoa(terminal.HackLevel), strconv.Itoa(int(settings.GetHackLevel()))))
		changed = true
	}
	if terminal.IntroText != settings.GetIntroText() {
		b.effect(textEffectLine(subject+": текст приветствия", terminal.IntroText, settings.GetIntroText()))
		changed = true
	}
	if !changed {
		b.effect(subject + ": настройки без изменений")
	}
	terminal.Name, terminal.HackLevel, terminal.IntroText = settings.GetName(), int(settings.GetHackLevel()), settings.GetIntroText()
	return nil
}

// authoringNoTerminalFormat refuses a change to a terminal the candidate
// does not have, given its ID.
const authoringNoTerminalFormat = "терминала с ID %q нет."

func (b *stepBuilder) deleteTerminal(id string) error {
	candidate := &b.step.candidate
	terminal := terminalByID(candidate, id)
	if terminal == nil {
		return b.notFound(authoringNoTerminalFormat, id)
	}
	b.target(id)
	b.effect("Удалить терминал " + Quote(terminal.Name) + " со всем содержимым")
	b.step.deletes = true
	candidate.Terminals = slices.DeleteFunc(candidate.Terminals, func(terminal domain.Terminal) bool { return terminal.ID == id })
	return nil
}

// nodeNouns are the Russian names of the node types: nominative, then
// accusative.
var nodeNouns = map[string][2]string{
	domain.NodeFolder:  {"папка", "папку"},
	domain.NodeEntry:   {"запись", "запись"},
	domain.NodeCommand: {"команда", "команду"},
}

func nodeNoun(nodeType string, accusative bool) string {
	nouns, ok := nodeNouns[nodeType]
	if !ok {
		return "пункт"
	}
	if accusative {
		return nouns[1]
	}
	return nouns[0]
}

func folderLabel(folder *domain.ContentNode) string {
	if folder.ID == "root" {
		return Quote(rootFolderLabel)
	}
	return Quote(folder.Name)
}

func (b *stepBuilder) putNode(change *agentv1.PutNode) error {
	terminal, err := b.putNodeTerminal(change.GetTerminalId())
	if err != nil {
		return err
	}
	if change.GetNode() == nil || strings.TrimSpace(change.GetNode().GetId()) == "" {
		return b.invalid("укажите node.id.")
	}
	id := change.GetNode().GetId()
	b.target(terminal.ID)
	b.target(id)
	existing, parent, position := locateNode(&terminal.Root, id, nil)
	var template domain.ContentNode
	if existing != nil {
		template = domain.CloneContentNode(*existing)
	}
	node, err := sessionservice.ContentNodeFromProto(change.GetNode(), template)
	if err != nil {
		return b.invalid("узел %q не разобран: %v.", id, err)
	}
	if existing != nil {
		if err := b.keepChildren(existing, &node, change.GetReplaceChildren()); err != nil {
			return err
		}
	}
	switch {
	case id == "root":
		if change.GetParentId() != "" || change.Index != nil || node.Type != domain.NodeFolder {
			return b.invalid("корневую папку можно только изменить на месте, она остаётся папкой.")
		}
		b.describeNode(authoringTerminalSubject(terminal), *existing, node)
		terminal.Root = node
		return nil
	case existing == nil:
		return b.putNewNode(change, terminal, node)
	default:
		return b.putExistingNode(change, terminal, existing, parent, position, node)
	}
}

// authoringTerminalSubject names terminal at the start of an effect line,
// for example "Терминал «Пульт»".
func authoringTerminalSubject(terminal *domain.Terminal) string {
	return "Терминал " + Quote(terminal.Name)
}

// putNodeTerminal returns the candidate's terminal id that put_node changes.
func (b *stepBuilder) putNodeTerminal(id string) (*domain.Terminal, error) {
	if terminal := terminalByID(&b.step.candidate, id); terminal != nil {
		return terminal, nil
	}
	if strings.TrimSpace(id) == "" {
		return nil, b.invalid("укажите terminal_id.")
	}
	return nil, b.notFound(authoringNoTerminalFormat, id)
}

// putNodeDestination returns the folder of terminal that put_node puts its
// node in: the root folder unless parent_id names another. existing is the
// node put_node replaces, nil for a new one; a folder cannot go inside
// itself.
func (b *stepBuilder) putNodeDestination(
	change *agentv1.PutNode, terminal *domain.Terminal, existing *domain.ContentNode,
) (*domain.ContentNode, error) {
	id := change.GetNode().GetId()
	parentID := change.GetParentId()
	if parentID == "" {
		parentID = "root"
	}
	if existing != nil && (parentID == id || findNode(existing, parentID) != nil) {
		return nil, b.invalid("папку %q нельзя перенести в неё саму.", id)
	}
	target := findNode(&terminal.Root, parentID)
	switch {
	case target == nil:
		return nil, b.notFound("папки %q нет в терминале %q.", parentID, terminal.ID)
	case target.Type != domain.NodeFolder:
		return nil, b.invalid("узел %q не папка, в него нельзя положить пункт.", parentID)
	}
	return target, nil
}

// putNewNode adds node, which terminal does not have yet, to the folder
// put_node names.
func (b *stepBuilder) putNewNode(change *agentv1.PutNode, terminal *domain.Terminal, node domain.ContentNode) error {
	target, err := b.putNodeDestination(change, terminal, nil)
	if err != nil {
		return err
	}
	if err := b.insertNode(target, node, change.Index); err != nil {
		return err
	}
	b.effect(fmt.Sprintf("%s: %s %s в %s%s", authoringTerminalSubject(terminal), "новая "+nodeNoun(node.Type, false),
		Quote(node.Name), folderLabel(target), b.nodeDetails(node)))
	return nil
}

// putExistingNode replaces existing, at position among the children of
// parent, with node, and moves it when put_node names another folder or a
// position.
func (b *stepBuilder) putExistingNode(
	change *agentv1.PutNode, terminal *domain.Terminal, existing, parent *domain.ContentNode, position int, node domain.ContentNode,
) error {
	target, err := b.putNodeDestination(change, terminal, existing)
	if err != nil {
		return err
	}
	subject := authoringTerminalSubject(terminal)
	b.describeNode(subject, *existing, node)
	parentID := target.ID
	if parent.ID == parentID && change.Index == nil {
		parent.Children[position] = node
		return nil
	}
	from := folderLabel(parent)
	parent.Children = slices.Delete(parent.Children, position, position+1)
	// Taking the node out shifts the nodes after it, so the folder is found
	// again.
	target = findNode(&terminal.Root, parentID)
	if err := b.insertNode(target, node, change.Index); err != nil {
		return err
	}
	noun := nodeNoun(node.Type, false)
	switch {
	case from != folderLabel(target):
		b.effect(fmt.Sprintf("%s: %s %s перенесена из %s в %s", subject, noun, Quote(node.Name), from, folderLabel(target)))
	case change.Index != nil && int(*change.Index) != position:
		b.effect(fmt.Sprintf("%s: %s %s перемещена на позицию %d в %s", subject, noun, Quote(node.Name), *change.Index+1, from))
	}
	return nil
}

// keepChildren gives a replaced folder its current children unless
// replaceChildren asks for the new ones. Dropping descendants counts as a
// deletion.
func (b *stepBuilder) keepChildren(existing, node *domain.ContentNode, replaceChildren bool) error {
	if existing.Type != domain.NodeFolder {
		return nil
	}
	if node.Type != domain.NodeFolder {
		if len(existing.Children) != 0 {
			return b.invalid("папка %q не пуста: чтобы сделать её другим пунктом, сначала удалите её содержимое.", existing.ID)
		}
		return nil
	}
	if !replaceChildren {
		if len(node.Children) != 0 {
			return b.invalid("папка %q уже есть: чтобы заменить её содержимое, задайте replace_children.", existing.ID)
		}
		node.Children = existing.Children
		return nil
	}
	kept := make(map[string]bool)
	for _, child := range node.Children {
		walkContent(child, func(descendant domain.ContentNode) { kept[descendant.ID] = true })
	}
	for _, child := range existing.Children {
		walkContent(child, func(descendant domain.ContentNode) {
			if !kept[descendant.ID] {
				b.step.deletes = true
			}
		})
	}
	return nil
}

func (b *stepBuilder) insertNode(folder *domain.ContentNode, node domain.ContentNode, index *uint32) error {
	if index == nil {
		folder.Children = append(folder.Children, node)
		return nil
	}
	if int(*index) > len(folder.Children) {
		return b.invalid("позиция %d вне папки %q из %d пунктов.", *index, folder.ID, len(folder.Children))
	}
	folder.Children = slices.Insert(folder.Children, int(*index), node)
	return nil
}

func (b *stepBuilder) deleteNode(terminalID, nodeID string) error {
	terminal := terminalByID(&b.step.candidate, terminalID)
	if terminal == nil {
		return b.notFound(authoringNoTerminalFormat, terminalID)
	}
	if nodeID == "root" {
		return b.invalid("главное меню терминала удалить нельзя.")
	}
	node, parent, position := locateNode(&terminal.Root, nodeID, nil)
	if node == nil {
		return b.notFound("пункта %q нет в терминале %q.", nodeID, terminalID)
	}
	b.target(terminalID)
	b.target(nodeID)
	b.effect(nodeRemovalEffect(authoringTerminalSubject(terminal), *node))
	b.step.deletes = true
	parent.Children = slices.Delete(parent.Children, position, position+1)
	return nil
}

// facility returns the candidate's facility, creating an empty one for a
// session without a facility.
func (b *stepBuilder) facility() *domain.Facility {
	candidate := &b.step.candidate
	if candidate.Facility == nil {
		candidate.Facility = &domain.Facility{
			Devices: []domain.FacilityDevice{}, Conditions: []domain.DiagnosticCondition{}, RecoveryPrograms: []domain.RecoveryProgram{},
		}
	}
	return candidate.Facility
}

func (b *stepBuilder) putDevice(change *agentv1.PutDevice) error {
	if change.GetDevice() == nil || strings.TrimSpace(change.GetDevice().GetId()) == "" {
		return b.invalid("укажите device.id.")
	}
	facility := b.facility()
	id := change.GetDevice().GetId()
	b.target(id)
	existing := deviceByID(facility, id)
	var template domain.FacilityDevice
	if existing != nil {
		template = *existing
	}
	device, err := sessionservice.FacilityDeviceFromProto(change.GetDevice(), template)
	if err != nil {
		return b.invalid("устройство %q не разобрано: %v.", id, err)
	}
	if existing == nil {
		// A new device starts in its initial state, as App saves it.
		device.CurrentStateID = device.InitialStateID
		facility.Devices = append(facility.Devices, device)
		b.effect(describeNewDevice(device))
		return nil
	}
	// The current state is live: an authoring save never changes it.
	device.CurrentStateID = existing.CurrentStateID
	b.describeDeviceChange(*existing, device)
	// A transition that stops clearing a fault takes the fault's recovery
	// paths through it along, as the Overseer's fault dialog does when it
	// edits that effect (FR-016). A path whose transition the device drops
	// still names it, which validation refuses, as in the Overseer's device
	// dialog.
	b.pruneRecoveryLost(func() { *existing = device }, func(was, now recoveryStanding) bool {
		return now.resolves && was.clears && !now.clears
	})
	return nil
}

func (b *stepBuilder) deleteDevice(id string) error {
	facility := b.step.candidate.Facility
	device := deviceByID(facility, id)
	if device == nil {
		return b.notFound("устройства с ID %q нет.", id)
	}
	b.target(id)
	b.effect("Удалить устройство " + Quote(device.Name))
	b.step.deletes = true
	facility.Devices = slices.DeleteFunc(facility.Devices, func(device domain.FacilityDevice) bool { return device.ID == id })
	return nil
}

func (b *stepBuilder) putCondition(change *agentv1.PutCondition) error {
	if change.GetCondition() == nil || strings.TrimSpace(change.GetCondition().GetId()) == "" {
		return b.invalid("укажите condition.id.")
	}
	facility := b.facility()
	id := change.GetCondition().GetId()
	b.target(id)
	index := slices.IndexFunc(facility.Conditions, func(condition domain.DiagnosticCondition) bool { return condition.ID == id })
	var template domain.DiagnosticCondition
	if index >= 0 {
		template = facility.Conditions[index]
	}
	condition, err := sessionservice.DiagnosticConditionFromProto(change.GetCondition(), template)
	if err != nil {
		return b.invalid("неисправность %q не разобрана: %v.", id, err)
	}
	if index < 0 {
		// A new fault starts at its initial value, as App saves it.
		condition.CurrentActive = condition.InitialActive
		facility.Conditions = append(facility.Conditions, condition)
		b.effect("Новая неисправность " + Quote(condition.Name))
		return nil
	}
	// Whether the fault is active is live: an authoring save never changes it.
	condition.CurrentActive = template.CurrentActive
	b.describeConditionChange(template, condition)
	facility.Conditions[index] = condition
	return nil
}

func (b *stepBuilder) deleteCondition(id string) error {
	facility := b.step.candidate.Facility
	index := -1
	if facility != nil {
		index = slices.IndexFunc(facility.Conditions, func(condition domain.DiagnosticCondition) bool { return condition.ID == id })
	}
	if index < 0 {
		return b.notFound("неисправности с ID %q нет.", id)
	}
	b.target(id)
	b.effect("Удалить неисправность " + Quote(facility.Conditions[index].Name))
	b.step.deletes = true
	facility.Conditions = slices.Delete(facility.Conditions, index, index+1)
	return nil
}

func (b *stepBuilder) putRecoveryProgram(change *agentv1.PutRecoveryProgram) error {
	if change.GetProgram() == nil || strings.TrimSpace(change.GetProgram().GetId()) == "" {
		return b.invalid("укажите program.id.")
	}
	facility := b.facility()
	id := change.GetProgram().GetId()
	b.target(id)
	index := slices.IndexFunc(facility.RecoveryPrograms, func(program domain.RecoveryProgram) bool { return program.ID == id })
	var template domain.RecoveryProgram
	if index >= 0 {
		template = facility.RecoveryPrograms[index]
	}
	program, err := sessionservice.RecoveryProgramFromProto(change.GetProgram(), template)
	if err != nil {
		return b.invalid("программа восстановления %q не разобрана: %v.", id, err)
	}
	if index < 0 {
		facility.RecoveryPrograms = append(facility.RecoveryPrograms, program)
		b.effect("Новая программа восстановления " + Quote(program.Name))
		return nil
	}
	b.describeProgramChange(template, program)
	b.pruneRecovery(func() { facility.RecoveryPrograms[index] = program })
	return nil
}

func (b *stepBuilder) deleteRecoveryProgram(id string) error {
	facility := b.step.candidate.Facility
	index := -1
	if facility != nil {
		index = slices.IndexFunc(facility.RecoveryPrograms, func(program domain.RecoveryProgram) bool { return program.ID == id })
	}
	if index < 0 {
		return b.notFound("программы восстановления с ID %q нет.", id)
	}
	b.target(id)
	b.effect("Удалить программу восстановления " + Quote(facility.RecoveryPrograms[index].Name))
	b.step.deletes = true
	b.pruneRecovery(func() { facility.RecoveryPrograms = slices.Delete(facility.RecoveryPrograms, index, index+1) })
	return nil
}

// pruneRecovery runs edit on the candidate's facility, then drops every
// fault recovery path that the edit stopped resolving or clearing its
// fault, as the Overseer's recovery-program editor does
// (pruneFacilityRecovery in overseer.js, FR-017). Each dropped path is
// described, and dropping it deletes part of a fault (rule D).
func (b *stepBuilder) pruneRecovery(edit func()) {
	b.pruneRecoveryLost(edit, func(was, now recoveryStanding) bool {
		return (was.resolves && !now.resolves) || (was.clears && !now.clears)
	})
}

// pruneRecoveryLost is pruneRecovery for the paths lost reports, given each
// path's standing before and after edit.
func (b *stepBuilder) pruneRecoveryLost(edit func(), lost func(was, now recoveryStanding) bool) {
	facility := b.step.candidate.Facility
	before := make(map[string][]recoveryStanding, len(facility.Conditions))
	// The paths are named before the edit, which may remove what they name.
	phrases := make(map[string][]string, len(facility.Conditions))
	for _, condition := range facility.Conditions {
		before[condition.ID] = recoveryStandings(facility, condition)
		for _, recovery := range condition.Recovery {
			phrases[condition.ID] = append(phrases[condition.ID], b.recoveryPhrase(recovery))
		}
	}
	edit()
	for index := range facility.Conditions {
		condition := &facility.Conditions[index]
		was := before[condition.ID]
		if len(was) != len(condition.Recovery) {
			continue
		}
		now := recoveryStandings(facility, *condition)
		kept := make([]domain.DiagnosticRecoveryReference, 0, len(condition.Recovery))
		for position, recovery := range condition.Recovery {
			if lost(was[position], now[position]) {
				b.effect("Неисправность " + Quote(condition.Name) + ": удалить путь восстановления — " + phrases[condition.ID][position])
				b.step.deletes = true
				continue
			}
			kept = append(kept, recovery)
		}
		condition.Recovery = kept
	}
}

// recoveryStanding is whether one recovery path of a fault names what
// exists and clears the fault.
type recoveryStanding struct{ resolves, clears bool }

// recoveryStandings mirrors facilityRecoveryStanding in overseer.js for
// every recovery path of condition.
func recoveryStandings(facility *domain.Facility, condition domain.DiagnosticCondition) []recoveryStanding {
	standings := make([]recoveryStanding, len(condition.Recovery))
	for index, recovery := range condition.Recovery {
		switch {
		case recovery.Transition != nil:
			standings[index] = recoveryStanding{
				resolves: requestedTransition(facility, *recovery.Transition) != nil,
				clears:   transitionClears(facility, *recovery.Transition, condition.ID),
			}
		case recovery.RecoveryProgramID == nil:
			standings[index] = recoveryStanding{resolves: true, clears: true}
		default:
			standings[index] = programRecoveryStanding(facility, *recovery.RecoveryProgramID, condition.ID)
		}
	}
	return standings
}

// programRecoveryStanding is the standing of the recovery path that runs
// the program programID to clear the fault conditionID: it resolves when
// every step requests an existing recovery transition, and clears when a
// step clears the fault. A missing program does neither.
func programRecoveryStanding(facility *domain.Facility, programID, conditionID string) recoveryStanding {
	program := slices.IndexFunc(facility.RecoveryPrograms, func(program domain.RecoveryProgram) bool {
		return program.ID == programID
	})
	if program < 0 {
		return recoveryStanding{}
	}
	requests := facility.RecoveryPrograms[program].Transitions
	return recoveryStanding{
		resolves: !slices.ContainsFunc(requests, func(request domain.FacilityTransitionRequest) bool {
			found := requestedTransition(facility, request)
			return found == nil || !found.Recovery
		}),
		clears: slices.ContainsFunc(requests, func(request domain.FacilityTransitionRequest) bool {
			return transitionClears(facility, request, conditionID)
		}),
	}
}

// requestedTransition returns the device transition of facility that
// request names, or nil.
func requestedTransition(facility *domain.Facility, request domain.FacilityTransitionRequest) *domain.FacilityDeviceTransition {
	for _, device := range facility.Devices {
		if device.ID != request.DeviceID {
			continue
		}
		for index := range device.Transitions {
			if device.Transitions[index].ID == request.TransitionID {
				return &device.Transitions[index]
			}
		}
	}
	return nil
}

// transitionClears reports whether the transition request names exists and
// switches the fault conditionID off.
func transitionClears(facility *domain.Facility, request domain.FacilityTransitionRequest, conditionID string) bool {
	found := requestedTransition(facility, request)
	return found != nil && slices.ContainsFunc(found.ConditionEffects, func(effect domain.FacilityConditionEffect) bool {
		return effect.ConditionID == conditionID && !effect.Active
	})
}

// finishCandidate merges the candidate's terminal groups and command states
// as App's authoring save does: groups keep their canonical members that
// still exist and every new terminal gets a group of its own, and the state
// of a removed command is dropped.
func finishCandidate(candidate *domain.Session) {
	terminalIDs := make(map[string]bool, len(candidate.Terminals))
	for _, terminal := range candidate.Terminals {
		terminalIDs[terminal.ID] = true
	}
	groups := make([]domain.TerminalGroup, 0, len(candidate.TerminalGroups))
	for _, group := range candidate.TerminalGroups {
		group.TerminalIDs = slices.DeleteFunc(slices.Clone(group.TerminalIDs), func(id string) bool { return !terminalIDs[id] })
		if len(group.TerminalIDs) != 0 {
			groups = append(groups, group)
		}
	}
	candidate.TerminalGroups = groups
	*candidate = domain.EnsureTerminalGroups(*candidate)
	for index := range candidate.Terminals {
		terminal := &candidate.Terminals[index]
		for commandID := range terminal.CommandStates {
			if findNode(&terminal.Root, commandID) == nil {
				delete(terminal.CommandStates, commandID)
			}
		}
		if len(terminal.CommandStates) == 0 {
			terminal.CommandStates = nil
		}
	}
}

// checkAuthoringCandidate runs the Overseer's validation on candidate before
// anything is saved or asked: domain caps refuse the step with
// LIMIT_EXCEEDED, and other problems return a REJECTED result with each
// issue in the Overseer's wording and with its target (FR-017, FR-022). A
// valid candidate also passes App's check of new terminal transitions
// between groups.
func checkAuthoringCandidate(canonical, candidate domain.Session) (*agentv1.AuthoringChangeResult, error) {
	err := domain.ValidateSession(candidate)
	if err == nil {
		if transition, crosses := sessionservice.FindCrossGroupTransition(candidate, canonical); crosses {
			return crossGroupRefusal(transition, candidate), nil
		}
		return nil, nil
	}
	if limit, ok := domainLimit(err); ok {
		return nil, Refuse(&agentv1.AgentError{
			Code:    agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED,
			Message: "Шаг превышает предел сессии: " + limitMessages[limit] + ". Ничего не сохранено.",
			Limit:   limit,
		})
	}
	var validation []*agentv1.ValidationIssue
	var facilityIssues []*privatev1.FacilityIssue
	for _, issue := range domain.ValidateFacilityAuthoringCandidate(canonical, candidate) {
		if issue.Code == domain.FacilityFailureConflict {
			validation = append(validation, facilityValidationIssue(issue, &candidate, &canonical))
			facilityIssues = append(facilityIssues, facilityIssueToProto(issue))
		}
	}
	validation = append(validation, sessionValidationIssue(err, candidate))
	return rejectedStep(validation, facilityIssues), nil
}

// crossGroupRefusal is App's refusal of a step that adds a terminal
// transition into another group, with the command that makes it as the
// issue's target. A terminal the step creates has a group of its own.
func crossGroupRefusal(transition sessionservice.CrossGroupTransition, candidate domain.Session) *agentv1.AuthoringChangeResult {
	appIssue := domain.FacilityIssue{
		Code: domain.FacilityFailureInvalidConfiguration, EntityKind: sessionservice.CrossGroupTransitionEntity,
	}
	issue := facilityValidationIssue(appIssue)
	issue.TerminalId, issue.NodeId = transition.TerminalID, transition.CommandID
	source, target := transition.TerminalID, transition.TargetTerminalID
	command := transition.CommandID
	if terminal := terminalByID(&candidate, transition.TerminalID); terminal != nil {
		source = terminal.Name
		if node := findNode(&terminal.Root, transition.CommandID); node != nil {
			command = node.Name
		}
	}
	if terminal := terminalByID(&candidate, transition.TargetTerminalID); terminal != nil {
		target = terminal.Name
	}
	issue.Message += fmt.Sprintf(" Затронуто: переход команды %s терминала %s на терминал %s из другой группы.",
		Quote(command), Quote(source), Quote(target))
	return rejectedStep([]*agentv1.ValidationIssue{issue}, []*privatev1.FacilityIssue{facilityIssueToProto(appIssue)})
}

// liveTerminalMessage is the Overseer's refusal to delete a terminal the
// broadcast still shows or keeps.
const liveTerminalMessage = "АКТИВНЫЙ ИЛИ СОХРАНЁННЫЙ ТЕРМИНАЛ НЕЛЬЗЯ УДАЛИТЬ"

// liveTerminalIDs are the terminals the running broadcast of s keeps, which
// no step may remove: the active terminal and the source of a waiting
// switch, which the Overseer refuses to delete, and every terminal with a
// runtime, which App refuses to remove. None without a broadcast.
func liveTerminalIDs(s Snapshot) []string {
	if !s.Broadcasting() {
		return nil
	}
	live := append(slices.Clone(s.RuntimeTerminals), s.ActiveTerminalID())
	if pending := s.Coordination.PendingSwitch; pending != nil {
		live = append(live, pending.SourceTerminalID)
	}
	return live
}

// removedTerminals lists, sorted, the terminals of canonical that candidate
// no longer has.
func removedTerminals(canonical, candidate domain.Session) []string {
	var removed []string
	for _, terminal := range canonical.Terminals {
		if terminalByID(&candidate, terminal.ID) == nil {
			removed = append(removed, terminal.ID)
		}
	}
	slices.Sort(removed)
	return removed
}

// liveTerminalIssues refuses, before anything is asked, the removal of a
// terminal the running broadcast keeps (liveTerminalIDs), in the Overseer's
// wording with that terminal as the target. App refuses such a step only
// after the GM confirmed it, with its generic reason.
func liveTerminalIssues(snapshot Snapshot, removed []string) []*agentv1.ValidationIssue {
	var issues []*agentv1.ValidationIssue
	for _, id := range removed {
		if !slices.Contains(liveTerminalIDs(snapshot), id) {
			continue
		}
		name := id
		if snapshot.Session != nil {
			if terminal := terminalByID(snapshot.Session, id); terminal != nil {
				name = terminal.Name
			}
		}
		issues = append(issues, &agentv1.ValidationIssue{
			Code:       string(domain.FacilityFailureInvalidConfiguration),
			Message:    liveTerminalMessage + ": " + Quote(name) + ".",
			TerminalId: id,
		})
	}
	return issues
}

// referencedRemovalIssues refuses, before anything is asked and in the
// Overseer's wording, what the Overseer refuses to delete while a command
// of candidate still uses it (FR-017): a terminal that terminal-transition
// commands lead to, and an entry block that a command changes.
func referencedRemovalIssues(canonical, candidate domain.Session, removed []string) []*agentv1.ValidationIssue {
	var issues []*agentv1.ValidationIssue
	for _, id := range removed {
		var inbound []string
		for _, source := range candidate.Terminals {
			visitNodes(source.Root, func(node domain.ContentNode) {
				if node.TerminalTransition != nil && node.TerminalTransition.TargetTerminalID == id {
					inbound = append(inbound, source.Name+": "+node.Name)
				}
			})
		}
		if len(inbound) > 0 {
			issues = append(issues, &agentv1.ValidationIssue{
				Code:       string(domain.FacilityFailureInvalidConfiguration),
				Message:    "ТЕРМИНАЛ ИСПОЛЬЗУЕТСЯ КОМАНДАМИ ПЕРЕХОДА: " + strings.Join(inbound, ", "),
				TerminalId: id,
			})
		}
	}
	for _, terminal := range candidate.Terminals {
		if before := terminalByID(&canonical, terminal.ID); before != nil {
			issues = append(issues, blockRemovalIssues(*before, terminal)...)
		}
	}
	return append(issues, programRemovalIssues(canonical, candidate)...)
}

// programRemovalIssues refuses deleting a recovery program a command runs,
// as the Overseer's removeFacilityProgram does, naming the commands. A
// command the same step points elsewhere or deletes no longer counts, as the
// Overseer allows deleting the command and then the program.
func programRemovalIssues(canonical, candidate domain.Session) []*agentv1.ValidationIssue {
	if canonical.Facility == nil {
		return nil
	}
	kept := make(map[string]bool)
	if candidate.Facility != nil {
		for _, program := range candidate.Facility.RecoveryPrograms {
			kept[program.ID] = true
		}
	}
	present := make(map[string]string)
	for _, terminal := range candidate.Terminals {
		visitNodes(terminal.Root, func(node domain.ContentNode) { present[terminal.ID+"/"+node.ID] = commandRecoveryProgramID(node) })
	}
	var issues []*agentv1.ValidationIssue
	for _, program := range canonical.Facility.RecoveryPrograms {
		if kept[program.ID] {
			continue
		}
		commands := recoveryProgramCommandNames(canonical, present, program.ID)
		if len(commands) == 0 {
			continue
		}
		issues = append(issues, &agentv1.ValidationIssue{
			Code: string(domain.FacilityFailureInvalidConfiguration),
			Message: "Программа " + Quote(program.Name) + " используется: " + strings.Join(commands, "; ") +
				". Сначала измените связанные команды.",
			EntityKind: string(domain.FacilityEntityKindRecoveryProgram), EntityId: program.ID,
		})
	}
	return issues
}

// commandRecoveryProgramID returns the ID of the recovery program node runs
// on the facility, or "" when it runs none.
func commandRecoveryProgramID(node domain.ContentNode) string {
	if action := facilityAction(node); action != nil && action.RecoveryProgramID != nil {
		return *action.RecoveryProgramID
	}
	return ""
}

// recoveryProgramCommandNames names the commands of canonical that run the
// recovery program programID and still do in the candidate, whose commands
// present maps by terminal and node ID to the program they run.
func recoveryProgramCommandNames(canonical domain.Session, present map[string]string, programID string) []string {
	var commands []string
	for _, terminal := range canonical.Terminals {
		visitNodes(terminal.Root, func(node domain.ContentNode) {
			if commandRecoveryProgramID(node) != programID {
				return
			}
			if now, ok := present[terminal.ID+"/"+node.ID]; !ok || now != programID {
				return
			}
			commands = append(commands, node.Name)
		})
	}
	return commands
}

// blockRemovalIssues refuses removing an entry block a command changes, as
// the Overseer's targetingCommandsWithinNode and entryBlockDeletionError do:
// one issue for each removed node, or for each entry that loses blocks,
// naming the commands of the current terminal that change them by their
// effective name. A command the same step points at another block, or
// deletes on its own, no longer counts, as the Overseer allows deleting the
// command first; one removed inside the deleted node still does, as the
// Overseer looks it up before that deletion.
func blockRemovalIssues(before, after domain.Terminal) []*agentv1.ValidationIssue {
	check := newBlockRemovalCheck(before, after)
	check.walk(before.Root)
	return check.issues
}

// blockRemovalCheck collects the blockRemovalIssues of one terminal.
type blockRemovalCheck struct {
	// before is the terminal as it was.
	before domain.Terminal
	// present and kept hold the IDs of the nodes and blocks the terminal
	// still has.
	present, kept map[string]bool
	// owners lists, by block ID, the commands of before that change the
	// block and still count.
	owners map[string][]domain.ContentNode
	issues []*agentv1.ValidationIssue
}

// newBlockRemovalCheck prepares the check of the terminal before against
// after, the same terminal once the step applies.
func newBlockRemovalCheck(before, after domain.Terminal) *blockRemovalCheck {
	check := &blockRemovalCheck{
		before:  before,
		present: make(map[string]bool),
		kept:    make(map[string]bool),
		owners:  make(map[string][]domain.ContentNode),
	}
	targets := make(map[string]string)
	visitNodes(after.Root, func(node domain.ContentNode) {
		check.present[node.ID] = true
		for _, block := range node.Blocks {
			check.kept[block.ID] = true
		}
		if change := entryContentChange(node); change != nil {
			targets[node.ID] = change.BlockID
		}
	})
	visitNodes(before.Root, func(node domain.ContentNode) {
		change := entryContentChange(node)
		if change == nil {
			return
		}
		if target, ok := targets[node.ID]; check.present[node.ID] && (!ok || target != change.BlockID) {
			return
		}
		check.owners[change.BlockID] = append(check.owners[change.BlockID], node)
	})
	return check
}

// walk checks node and, while the step keeps it, its children. A removed
// node is checked with every node inside it, which go with it.
func (c *blockRemovalCheck) walk(node domain.ContentNode) {
	if !c.present[node.ID] {
		var removed []domain.ContentNode
		within := make(map[string]bool)
		visitNodes(node, func(inner domain.ContentNode) {
			removed = append(removed, inner)
			within[inner.ID] = true
		})
		c.refuse(node.ID, removed, within)
		return
	}
	c.refuse(node.ID, []domain.ContentNode{node}, nil)
	for _, child := range node.Children {
		c.walk(child)
	}
}

// refuse reports the commands that change the removed blocks of holders,
// which are removed with the node nodeID when within names them.
func (c *blockRemovalCheck) refuse(nodeID string, holders []domain.ContentNode, within map[string]bool) {
	var commands []domain.ContentNode
	for _, holder := range holders {
		for _, block := range holder.Blocks {
			if !c.kept[block.ID] {
				commands = append(commands, c.owners[block.ID]...)
			}
		}
	}
	var names []string
	seen := make(map[string]bool)
	for _, command := range commands {
		if (c.present[command.ID] || within[command.ID]) && !seen[command.ID] {
			seen[command.ID] = true
			names = append(names, effectiveNodeName(c.before, command))
		}
	}
	if len(names) == 0 {
		return
	}
	c.issues = append(c.issues, &agentv1.ValidationIssue{
		Code: string(domain.FacilityFailureInvalidConfiguration),
		Message: "НЕЛЬЗЯ УДАЛИТЬ: БЛОК ИЗМЕНЯЕТСЯ КОМАНДОЙ: " + strings.Join(names, ", ") +
			". СНАЧАЛА СБРОСЬТЕ, ПЕРЕНАЗНАЧЬТЕ ИЛИ УДАЛИТЕ КОМАНДУ.",
		TerminalId: c.before.ID, NodeId: nodeID,
	})
}

// effectiveNodeName mirrors effectiveNodeName in overseer.js: an executed
// command goes by its completed name.
func effectiveNodeName(terminal domain.Terminal, node domain.ContentNode) string {
	if state, ok := terminal.CommandStates[node.ID]; ok && state.CompletedName != "" {
		return state.CompletedName
	}
	return node.Name
}

// visitNodes calls visit for node and every node below it.
func visitNodes(node domain.ContentNode, visit func(domain.ContentNode)) {
	visit(node)
	for _, child := range node.Children {
		visitNodes(child, visit)
	}
}

// liveRemovalGuard holds while no terminal of removed is one the broadcast
// keeps: the GM showing one while the step waits withdraws the step, which
// App would refuse (FR-037).
func liveRemovalGuard(removed []string) DependencyGuard {
	fingerprint := func(s Snapshot) string {
		live := liveTerminalIDs(s)
		var kept []string
		for _, id := range removed {
			if slices.Contains(live, id) {
				kept = append(kept, id)
			}
		}
		return strings.Join(kept, ",")
	}
	return DependencyGuard{kind: GuardAuthoring, expect: "", fingerprint: fingerprint}
}

func rejectedStep(validation []*agentv1.ValidationIssue, facilityIssues []*privatev1.FacilityIssue) *agentv1.AuthoringChangeResult {
	return &agentv1.AuthoringChangeResult{
		Outcome: &agentv1.ActionOutcome{Error: &agentv1.AgentError{
			Code:           agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
			Message:        "Проверка Смотрителя отклонила шаг; ничего не сохранено. Причины — в issues.",
			Issues:         validation,
			FacilityIssues: facilityIssues,
		}},
		Validation:     validation,
		FacilityIssues: facilityIssues,
	}
}

// authoringResult maps App's answer to one saved step to the tool result.
func authoringResult(
	call *Call, based uint64, result domain.FacilityOperationResult, step authoringStep, canonical domain.Session,
) (proto.Message, error) {
	if result.OK {
		return &agentv1.AuthoringChangeResult{Outcome: &agentv1.ActionOutcome{Effects: step.effects}}, nil
	}
	message := facilityIssueMessage(domain.FacilityIssue{Code: result.Failure})
	switch result.Failure {
	case domain.FacilityFailureStaleRevision:
		return nil, staleStep(call, based, result.AuthoringRevision, result.Session)
	case domain.FacilityFailurePersistenceFailed:
		return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_PERSISTENCE_FAILED, "%s", message)
	case domain.FacilityFailureRuntimeContextEnded:
		return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION, "%s", message)
	}
	issues := result.Issues
	if len(issues) == 0 {
		issues = []domain.FacilityIssue{{Code: result.Failure}}
	}
	validation := make([]*agentv1.ValidationIssue, len(issues))
	facilityIssues := make([]*privatev1.FacilityIssue, len(issues))
	for index, issue := range issues {
		validation[index] = facilityValidationIssue(issue, &step.candidate, &canonical)
		facilityIssues[index] = facilityIssueToProto(issue)
	}
	return rejectedStep(validation, facilityIssues), nil
}

// staleStep refuses a step based on an older authoring revision with the
// current revision and the items that changed since (FR-019).
func staleStep(call *Call, based, current uint64, currentSession *domain.Session) error {
	basedSession := call.SessionAt(based)
	changed := changedItems(basedSession, currentSession)
	summary := "Ревизия, на которую опирается шаг, уже неизвестна, поэтому изменения не перечислены."
	if basedSession != nil {
		summary = fmt.Sprintf("Изменилось элементов: %d, они перечислены в issues.", len(changed))
	}
	return Refuse(&agentv1.AgentError{
		Code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		Message: fmt.Sprintf("Сессия изменилась после чтения: шаг опирается на ревизию %d, а текущая ревизия "+
			"авторского содержимого — %d. Ничего не сохранено. %s Перечитайте и повторите.", based, current, summary),
		Issues: changed,
	})
}

// activeViewChanged reports whether candidate changes what players of the
// active terminal see now (FR-033, research R8).
func activeViewChanged(canonical, candidate domain.Session, activeTerminalID string) bool {
	if activeTerminalID == "" {
		return false
	}
	before, beforeOK := playerViewOf(canonical, activeTerminalID)
	after, afterOK := playerViewOf(candidate, activeTerminalID)
	return beforeOK != afterOK || !reflect.DeepEqual(before, after)
}

// playerView is what players of one terminal see now: the intro text, the
// hacking level, and every node they can reach, with its player name,
// availability, and texts, a command's output included.
type playerView struct {
	introText string
	hackLevel int
	nodes     []viewNode
}

type viewNode struct {
	id, parentID, nodeType string
	name, description      string
	// text is a command's output as players read it after running it: the
	// frozen result of an executed state change, or the authored text.
	text      string
	available bool
	blocks    []string
}

// playerViewOf computes the player view of terminalID from
// live.ExplainSession, the source of the Overseer's «Предпросмотр» and of the
// player projection. ok is false when session has no such terminal.
func playerViewOf(session domain.Session, terminalID string) (view playerView, ok bool) {
	terminal := terminalByID(&session, terminalID)
	if terminal == nil {
		return playerView{}, false
	}
	single := session
	single.Terminals = []domain.Terminal{*terminal}
	explained := make(map[string]live.NodeExplanation)
	for _, explanation := range live.ExplainSession(single) {
		for _, node := range explanation.Nodes {
			explained[node.NodeID] = node
		}
	}
	view = playerView{introText: terminal.IntroText, hackLevel: terminal.HackLevel}
	var visit func(node domain.ContentNode, parentID string)
	visit = func(node domain.ContentNode, parentID string) {
		explanation, found := explained[node.ID]
		if !found || !explanation.Visible {
			return
		}
		view.nodes = append(view.nodes, viewNodeOf(terminal, node, parentID, explanation))
		for _, child := range node.Children {
			visit(child, node.ID)
		}
	}
	visit(terminal.Root, "")
	return view, true
}

// viewNodeOf is node of terminal, in the folder parentID, as players reach
// it given its explanation.
func viewNodeOf(terminal *domain.Terminal, node domain.ContentNode, parentID string, explanation live.NodeExplanation) viewNode {
	reached := viewNode{
		id: node.ID, parentID: parentID, nodeType: node.Type, name: explanation.PlayerName,
		description: node.Description, available: explanation.Available == nil || *explanation.Available,
	}
	if node.Type == domain.NodeCommand {
		reached.text = node.Text
		if state, executed := terminal.CommandStates[node.ID]; executed {
			reached.text = state.ResultText
		}
	}
	for _, block := range explanation.Blocks {
		reached.blocks = append(reached.blocks, block.PlayerText)
	}
	return reached
}

// locateNode finds the node id below node and returns it with its parent and
// its position among the parent's children. node itself has parent nil.
func locateNode(node *domain.ContentNode, id string, parent *domain.ContentNode) (found, foundParent *domain.ContentNode, position int) {
	if node.ID == id {
		return node, parent, slices.IndexFunc(parentChildren(parent), func(child domain.ContentNode) bool { return child.ID == id })
	}
	for index := range node.Children {
		if found, foundParent, position = locateNode(&node.Children[index], id, node); found != nil {
			return found, foundParent, position
		}
	}
	return nil, nil, -1
}

func parentChildren(parent *domain.ContentNode) []domain.ContentNode {
	if parent == nil {
		return nil
	}
	return parent.Children
}

func findNode(node *domain.ContentNode, id string) *domain.ContentNode {
	found, _, _ := locateNode(node, id, nil)
	return found
}

func countDescendants(node domain.ContentNode) int {
	count := 0
	for _, child := range node.Children {
		walkContent(child, func(domain.ContentNode) { count++ })
	}
	return count
}

// sameNode reports whether two nodes are equal apart from their children.
func sameNode(a, b domain.ContentNode) bool {
	a.Children, b.Children = nil, nil
	return reflect.DeepEqual(a, b)
}

// terminalGroupsFailure is the Overseer's message for a refused group
// replacement (OVERSEER_ERROR_MESSAGES['terminal-groups'].general).
const terminalGroupsFailure = "Не удалось изменить группы терминалов. Повторите попытку. Если ошибка повторится, сохраните журнал."

// ReplaceTerminalGroups returns the replace_terminal_groups handler
// (contracts/agent-tools.md #13). It checks the complete group set with the
// Overseer's validation and calls App.ReplaceTerminalGroups with the
// based-on session revision and the current coordination revision under a
// GROUPS guard, retrying when only the coordination revision moved on
// (research R7). It waits for the GM when the replacement removes a group,
// which deletes it (rule D), and during a broadcast always (rule B), because
// groups shape the navigation the controller can request.
func ReplaceTerminalGroups(overseer Overseer) Handler {
	return func(ctx context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.ReplaceTerminalGroupsRequest)
		call.Action = "replace_terminal_groups"
		groups, err := requestedTerminalGroups(call, request)
		if err != nil {
			return Reply{}, err
		}
		snapshot := call.Snapshot
		based := request.GetBasedOnSessionRevision()
		session := *snapshot.Session
		current := domain.EnsureTerminalGroups(session).TerminalGroups
		for _, group := range groups {
			call.TargetIDs = append(call.TargetIDs, group.ID)
		}
		effects := describeGroupChanges(session, session, current, groups)
		if len(effects) == 0 {
			effects = []string{"Группы терминалов без изменений"}
		}
		replacer := terminalGroupsReplacer{
			overseer: overseer,
			call:     call,
			based:    based,
			guard:    GroupsGuard(snapshot.Document, based),
			groups:   groups,
			effects:  effects,
		}
		if removesGroup(current, groups) || snapshot.Broadcasting() {
			// A confirmed replacement rests on its guard alone.
			return NeedConfirmation(Confirmation{
				Headline: "Заменить группы терминалов",
				Effects:  effects,
				Guard:    replacer.guard,
				Apply: func(ctx context.Context, current Snapshot) (proto.Message, error) {
					return replacer.replace(ctx, current, Basis{})
				},
				Stale: replacer.stale,
				// A withdrawn or stale replacement returns the groups as they
				// are now (US4/AC4).
				Unapplied: unappliedTerminalGroups,
			}), nil
		}
		// A replacement applied without asking rests on no broadcast (rule B).
		basis := NoBroadcastBasis(snapshot)
		result, err := replacer.replace(ctx, snapshot, basis)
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

// requestedTerminalGroups returns the groups of a replacement that may be
// applied: one with a session, based on the current document and session
// revision, whose groups pass the Overseer's validation. It refuses any
// other replacement.
func requestedTerminalGroups(call *Call, request *agentv1.ReplaceTerminalGroupsRequest) ([]domain.TerminalGroup, error) {
	snapshot := call.Snapshot
	if snapshot.Session == nil {
		return nil, errNoSession()
	}
	if err := checkBasedOnDocument(request.BasedOnDocument, snapshot); err != nil {
		return nil, err
	}
	if based := request.GetBasedOnSessionRevision(); based != snapshot.SessionRevision {
		return nil, staleGroups(call, based, snapshot)
	}
	groups := terminalGroupsFromProto(request.GetTerminalGroups())
	if _, err := domain.ValidateTerminalGroupReplacement(*snapshot.Session, groups); err != nil {
		return nil, Refuse(&agentv1.AgentError{
			Code:    agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
			Message: terminalGroupsFailure + " Причина: " + err.Error(),
			Issues:  []*agentv1.ValidationIssue{{Code: "terminal-groups", Message: err.Error()}},
		})
	}
	return groups, nil
}

// terminalGroupsReplacer applies one replace_terminal_groups call through
// App.
type terminalGroupsReplacer struct {
	overseer Overseer
	call     *Call
	// based is the session revision the replacement rests on.
	based uint64
	guard DependencyGuard
	// groups replace the session's groups, as effects describe.
	groups  []domain.TerminalGroup
	effects []string
}

// stale refuses the replacement when current no longer holds its guard.
func (r terminalGroupsReplacer) stale(current Snapshot) error {
	return staleGroups(r.call, r.based, current)
}

// replace calls App.ReplaceTerminalGroups with the revisions the guard
// holds in current and with basis, retrying when only the coordination
// revision moved on (research R7).
func (r terminalGroupsReplacer) replace(ctx context.Context, current Snapshot, basis Basis) (proto.Message, error) {
	revisions := r.guard.AppRevisions(current)
	replacement, err := RetryCoordination(r.guard, r.overseer.Snapshot, func(coordinationRevision uint64) (TerminalGroupsReplacement, error) {
		return r.overseer.ReplaceTerminalGroups(ctx, r.groups, revisions.Document, revisions.Session, coordinationRevision, basis)
	})
	if err != nil {
		if latest := r.overseer.Snapshot(); !r.guard.Holds(latest) {
			return nil, r.stale(latest)
		}
		return nil, err
	}
	if !replacement.OK {
		return nil, Refuse(&agentv1.AgentError{
			Code:    agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
			Message: terminalGroupsFailure + " Причина: " + replacement.Error,
		})
	}
	result := &agentv1.TerminalGroupsResult{
		Outcome:        &agentv1.ActionOutcome{Effects: r.effects},
		TerminalGroups: terminalGroupsToProto(r.groups),
	}
	if replacement.Session != nil {
		result.TerminalGroups = terminalGroupsToProto(domain.EnsureTerminalGroups(*replacement.Session).TerminalGroups)
	}
	return result, nil
}

// unappliedTerminalGroups returns the groups as they are in current, or nil
// without a session.
func unappliedTerminalGroups(current Snapshot) proto.Message {
	if current.Session == nil {
		return nil
	}
	groups := domain.EnsureTerminalGroups(*current.Session).TerminalGroups
	return &agentv1.TerminalGroupsResult{TerminalGroups: terminalGroupsToProto(groups)}
}

// staleGroups refuses a replacement based on an older session revision with
// the current revision and the groups that changed since (FR-019).
func staleGroups(call *Call, based uint64, current Snapshot) error {
	basedSession := call.SessionAtSessionRevision(based)
	changed := changedGroups(basedSession, current.Session)
	var summary string
	switch {
	case basedSession == nil:
		summary = "Ревизия, на которую опирается замена, уже неизвестна, поэтому изменившиеся группы не перечислены."
	case len(changed) == 0:
		summary = "Группы с тех пор не менялись: повторите замену с текущей ревизией."
	default:
		summary = fmt.Sprintf("Изменилось групп: %d, они перечислены в issues.", len(changed))
	}
	return Refuse(&agentv1.AgentError{
		Code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		Message: fmt.Sprintf("Сессия изменилась после чтения: замена опирается на ревизию %d, а текущая ревизия сессии — %d. "+
			"Ничего не изменено. %s Перечитайте группы и повторите.", based, current.SessionRevision, summary),
		Issues: changed,
	})
}

// removesGroup reports whether next leaves out a group of current.
func removesGroup(current, next []domain.TerminalGroup) bool {
	return slices.ContainsFunc(current, func(old domain.TerminalGroup) bool {
		return !slices.ContainsFunc(next, func(kept domain.TerminalGroup) bool { return kept.ID == old.ID })
	})
}

// describeGroupChanges describes, with display names, how the groups next
// of after differ from the groups current of before: the groups it
// creates, renames, or removes, those whose terminals change, and the order
// of the groups both keep, as the Overseer lists them. It names
// a terminal as the session of its side does, so a removed terminal keeps
// its name. It is empty when the groups are the same.
func describeGroupChanges(before, after domain.Session, current, next []domain.TerminalGroup) []string {
	var effects []string
	for _, group := range next {
		index := slices.IndexFunc(current, func(old domain.TerminalGroup) bool { return old.ID == group.ID })
		if index < 0 {
			effects = append(effects, "Новая группа "+Quote(group.Name)+": "+groupTerminalNames(after, group))
			continue
		}
		old := current[index]
		if old.Name != group.Name {
			effects = append(effects, EffectLine("Группа", Quote(old.Name), Quote(group.Name)))
		}
		if !slices.Equal(old.TerminalIDs, group.TerminalIDs) {
			effects = append(effects, EffectLine("Группа "+Quote(group.Name)+", терминалы",
				groupTerminalNames(before, old), groupTerminalNames(after, group)))
		}
	}
	for _, group := range current {
		if !slices.ContainsFunc(next, func(kept domain.TerminalGroup) bool { return kept.ID == group.ID }) {
			effects = append(effects, "Удалить группу "+Quote(group.Name))
		}
	}
	if !slices.Equal(groupOrder(current, next), groupOrder(next, current)) {
		effects = append(effects, EffectLine("Порядок групп", groupNames(current), groupNames(next)))
	}
	return effects
}

// groupTerminalNames lists the quoted names of the terminals of group, in
// its order, as session names them; a terminal session lacks goes by its ID.
func groupTerminalNames(session domain.Session, group domain.TerminalGroup) string {
	quoted := make([]string, len(group.TerminalIDs))
	for index, id := range group.TerminalIDs {
		name := id
		if terminal := terminalByID(&session, id); terminal != nil {
			name = terminal.Name
		}
		quoted[index] = Quote(name)
	}
	return strings.Join(quoted, ", ")
}

// groupOrder returns the IDs of the groups that are in both groups and
// others, in the order of groups.
func groupOrder(groups, others []domain.TerminalGroup) []string {
	var ids []string
	for _, group := range groups {
		if slices.ContainsFunc(others, func(other domain.TerminalGroup) bool { return other.ID == group.ID }) {
			ids = append(ids, group.ID)
		}
	}
	return ids
}

// groupNames lists the quoted names of groups in their order.
func groupNames(groups []domain.TerminalGroup) string {
	quoted := make([]string, len(groups))
	for index, group := range groups {
		quoted[index] = Quote(group.Name)
	}
	return strings.Join(quoted, ", ")
}
