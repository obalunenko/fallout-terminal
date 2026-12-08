package agent

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

// The effect lines of apply_authoring_changes (FR-034). Each names the item it
// changes with its display name and shows the state before and after: names,
// kinds, hack level, states and transitions, conditions, and texts as short
// excerpts. Names of devices, states, terminals, and programs come from the
// candidate, so a line reads as the step leaves the session.

// otherFieldsChanged ends the description of an item whose difference lies
// only in fields the agent cannot set, such as unknown JSON fields.
const otherFieldsChanged = ": изменены другие поля"

// nodeItem names node of the terminal subject, for example
// "Терминал «Пульт», запись «ЖУРНАЛ»".
func nodeItem(subject string, node domain.ContentNode) string {
	if node.ID == "root" {
		return subject + ", " + Quote(rootFolderLabel)
	}
	return subject + ", " + nodeNoun(node.Type, false) + " " + Quote(node.Name)
}

// describeNode describes how a node of the terminal subject and, after
// put_node with replace_children, its descendants change.
func (b *stepBuilder) describeNode(subject string, before, after domain.ContentNode) {
	lines := len(b.step.effects)
	b.describeNodeFields(subject, before, after)
	b.describeDescendants(subject, before, after)
	if len(b.step.effects) != lines {
		return
	}
	if reflect.DeepEqual(before, after) {
		b.effect(fmt.Sprintf("%s: %s %s без изменений", subject, nodeNoun(after.Type, false), Quote(after.Name)))
		return
	}
	b.effect(nodeItem(subject, after) + otherFieldsChanged)
}

// describeNodeFields describes the fields of one node, its children aside.
func (b *stepBuilder) describeNodeFields(subject string, before, after domain.ContentNode) {
	if before.Name != after.Name {
		b.effect(EffectLine(subject+", "+nodeNoun(after.Type, false), Quote(before.Name), Quote(after.Name)))
	}
	item := nodeItem(subject, after)
	if before.Type != after.Type {
		b.effect(EffectLine(item+": тип", nodeNoun(before.Type, false), nodeNoun(after.Type, false)))
	}
	if before.Description != after.Description {
		b.effect(textEffectLine(item+": текст", before.Description, after.Description))
	}
	if before.Text != after.Text {
		b.effect(textEffectLine(item+": текст ответа", before.Text, after.Text))
	}
	b.describeBlocks(item, before.Blocks, after.Blocks)
	b.describeBehavior(item, before, after)
	b.describeVariants(item+", название", before.FacilityNameVariants, after.FacilityNameVariants)
	b.describeStateCondition(item+": видна при", before.VisibleWhen, after.VisibleWhen)
	b.describeStateCondition(item+": доступна при", before.AvailableWhen, after.AvailableWhen)
}

// describeDescendants describes how the descendants of a folder replaced
// with replace_children change: the items it drops, which deletes them (rule
// D, set by keepChildren), the items it adds, the items it moves or reorders,
// and the fields of the items it keeps.
func (b *stepBuilder) describeDescendants(subject string, before, after domain.ContentNode) {
	if before.Type != domain.NodeFolder || after.Type != domain.NodeFolder {
		return
	}
	beforeNodes, afterNodes := nodesByID(before), nodesByID(after)
	folderName := func(nodes map[string]placedNode, id string) string {
		folder := nodes[id].node
		return folderLabel(&folder)
	}
	for _, child := range before.Children {
		walkTopmost(child, func(node domain.ContentNode) bool { _, kept := afterNodes[node.ID]; return !kept }, func(node domain.ContentNode) {
			b.effect(nodeRemovalEffect(subject, node))
		})
	}
	for _, child := range after.Children {
		walkTopmost(child, func(node domain.ContentNode) bool { _, existed := beforeNodes[node.ID]; return !existed }, func(node domain.ContentNode) {
			b.effect(fmt.Sprintf("%s: новая %s %s в %s%s", subject, nodeNoun(node.Type, false), Quote(node.Name),
				folderName(afterNodes, afterNodes[node.ID].parentID), b.nodeDetails(node)))
		})
	}
	walkContent(after, func(node domain.ContentNode) {
		old, kept := beforeNodes[node.ID]
		if !kept || node.ID == after.ID {
			return
		}
		parentID := afterNodes[node.ID].parentID
		if old.parentID != parentID {
			b.effect(fmt.Sprintf("%s: %s %s перенесена из %s в %s", subject, nodeNoun(node.Type, false), Quote(node.Name),
				folderName(beforeNodes, old.parentID), folderName(afterNodes, parentID)))
		}
		b.describeNodeFields(subject, old.node, node)
	})
	walkContent(after, func(folder domain.ContentNode) {
		previous, kept := beforeNodes[folder.ID]
		if !kept || folder.Type != domain.NodeFolder {
			return
		}
		was, now := keptOrder(previous.node.Children, folder.Children), keptOrder(folder.Children, previous.node.Children)
		if !slices.Equal(was, now) {
			b.effect(EffectLine(nodeItem(subject, folder)+": порядок пунктов", strings.Join(was, ", "), strings.Join(now, ", ")))
		}
	})
}

// nodeRemovalEffect describes removing node, with everything inside it,
// from the terminal subject.
func nodeRemovalEffect(subject string, node domain.ContentNode) string {
	line := fmt.Sprintf("%s: удалить %s %s", subject, nodeNoun(node.Type, true), Quote(node.Name))
	if count := countDescendants(node); count != 0 {
		line += fmt.Sprintf(" со всем содержимым (пунктов внутри: %d)", count)
	}
	return line
}

// walkTopmost calls visit for each node below and including node that
// matches, but not for the descendants of a match.
func walkTopmost(node domain.ContentNode, match func(domain.ContentNode) bool, visit func(domain.ContentNode)) {
	if match(node) {
		visit(node)
		return
	}
	for _, child := range node.Children {
		walkTopmost(child, match, visit)
	}
}

// keptOrder lists, in order, the quoted names of the children that others
// holds too.
func keptOrder(children, others []domain.ContentNode) []string {
	var names []string
	for _, child := range children {
		if slices.ContainsFunc(others, func(other domain.ContentNode) bool { return other.ID == child.ID }) {
			names = append(names, Quote(child.Name))
		}
	}
	return names
}

// describeBlocks describes the text blocks of an entry, numbered as the
// entry shows them. Dropping a block deletes it (rule D).
func (b *stepBuilder) describeBlocks(item string, before, after []domain.EntryContentBlock) {
	position := func(blocks []domain.EntryContentBlock, id string) int {
		return slices.IndexFunc(blocks, func(block domain.EntryContentBlock) bool { return block.ID == id })
	}
	for index, block := range after {
		previous := position(before, block.ID)
		if previous < 0 {
			b.effect(fmt.Sprintf("%s: новый блок %d: %s", item, index+1, textExcerpt(block.InitialText)))
			continue
		}
		label := fmt.Sprintf("%s, блок %d", item, index+1)
		if old := before[previous]; old.InitialText != block.InitialText {
			b.effect(textEffectLine(label, old.InitialText, block.InitialText))
		}
		b.describeVariants(label+", вариант", before[previous].FacilityTextVariants, block.FacilityTextVariants)
	}
	for index, block := range before {
		if position(after, block.ID) < 0 {
			b.effect(fmt.Sprintf("%s: удалить блок %d: %s", item, index+1, textExcerpt(block.InitialText)))
			b.step.deletes = true
		}
	}
	var was, now []string
	for _, block := range after {
		if previous := position(before, block.ID); previous >= 0 {
			now = append(now, strconv.Itoa(previous+1))
		}
	}
	for index, block := range before {
		if position(after, block.ID) >= 0 {
			was = append(was, strconv.Itoa(index+1))
		}
	}
	if !slices.Equal(was, now) {
		b.effect(EffectLine(item+": порядок блоков", strings.Join(was, ", "), strings.Join(now, ", ")))
	}
}

// describeVariants describes the state-dependent texts of a name or a block,
// matched by the state they show under. A variant that leaves one state of
// a device while a new one appears on another state of that device was
// moved, as the Overseer edits a «ПРАВИЛО» in place: it changes and deletes
// nothing. Dropping any other variant deletes it (rule D).
func (b *stepBuilder) describeVariants(label string, before, after []domain.FacilityTextVariant) {
	when := func(variants []domain.FacilityTextVariant, equality domain.FacilityStateEquality) int {
		return slices.IndexFunc(variants, func(variant domain.FacilityTextVariant) bool {
			return variant.When.DeviceID == equality.DeviceID && variant.When.StateID == equality.StateID
		})
	}
	var dropped []domain.FacilityTextVariant
	for _, variant := range before {
		if when(after, variant.When) < 0 {
			dropped = append(dropped, variant)
		}
	}
	for _, variant := range after {
		subject := label + " при " + b.stateEquality(variant.When)
		if previous := when(before, variant.When); previous >= 0 {
			if before[previous].Text != variant.Text {
				b.effect(textEffectLine(subject, before[previous].Text, variant.Text))
			}
			continue
		}
		moved := slices.IndexFunc(dropped, func(old domain.FacilityTextVariant) bool {
			return old.When.DeviceID == variant.When.DeviceID
		})
		if moved < 0 {
			b.effect(EffectLine(subject, "нет", textExcerpt(variant.Text)))
			continue
		}
		old := dropped[moved]
		dropped = slices.Delete(dropped, moved, moved+1)
		b.effect(EffectLine(label+" "+textExcerpt(old.Text)+": показывается при", b.stateEquality(old.When), b.stateEquality(variant.When)))
		if old.Text != variant.Text {
			b.effect(textEffectLine(subject, old.Text, variant.Text))
		}
	}
	for _, variant := range dropped {
		b.effect(EffectLine(label+" при "+b.stateEquality(variant.When), textExcerpt(variant.Text), "нет"))
		b.step.deletes = true
	}
}

// describeStateCondition describes the device state a node is visible or
// available in. Dropping the rule deletes it (rule D); changing the state it
// names does not.
func (b *stepBuilder) describeStateCondition(label string, before, after *domain.FacilityStateEquality) {
	if reflect.DeepEqual(before, after) {
		return
	}
	if before != nil && after == nil {
		b.step.deletes = true
	}
	phrase := func(equality *domain.FacilityStateEquality) string {
		if equality == nil {
			return "всегда"
		}
		return b.stateEquality(*equality)
	}
	b.effect(EffectLine(label, phrase(before), phrase(after)))
}

// stateEquality names a device state, for example
// "«Гермодверь Убежища 76» = «Открыта»".
func (b *stepBuilder) stateEquality(equality domain.FacilityStateEquality) string {
	device := deviceByID(b.step.candidate.Facility, equality.DeviceID)
	if device == nil {
		return Quote(equality.DeviceID) + " = " + Quote(equality.StateID)
	}
	return Quote(device.Name) + " = " + stateName(*device, equality.StateID)
}

// describeBehavior describes what a command does when it runs: its kind, and
// for a state change its request, its name and block after it ran, and its
// action on the facility. Dropping a transition assigned to the command, the
// recovery program it runs, the terminal it leads to, or the block it
// changes deletes that assignment (rule D).
func (b *stepBuilder) describeBehavior(item string, before, after domain.ContentNode) {
	if was, now := b.behaviorPhrase(before), b.behaviorPhrase(after); was != now {
		b.effect(EffectLine(item+": действие", was, now))
	}
	if dropsAssignment(facilityAction(before), facilityAction(after)) ||
		dropsTerminalTransition(before.TerminalTransition, after.TerminalTransition) ||
		dropsEntryContentChange(entryContentChange(before), entryContentChange(after)) {
		b.step.deletes = true
	}
	old, next := before.StateChange, after.StateChange
	if old == nil || next == nil {
		return
	}
	if old.CompletedName != next.CompletedName {
		b.effect(EffectLine(item+": название после выполнения", Quote(old.CompletedName), Quote(next.CompletedName)))
	}
	if old.ConfirmationText != next.ConfirmationText {
		b.effect(textEffectLine(item+": текст запроса", old.ConfirmationText, next.ConfirmationText))
	}
	switch {
	case old.EntryContentChange != nil && next.EntryContentChange != nil &&
		old.EntryContentChange.BlockID == next.EntryContentChange.BlockID:
		if old.EntryContentChange.CompletedText != next.EntryContentChange.CompletedText {
			b.effect(textEffectLine(item+": текст блока "+Quote(next.EntryContentChange.BlockID)+" после выполнения",
				old.EntryContentChange.CompletedText, next.EntryContentChange.CompletedText))
		}
	case !reflect.DeepEqual(old.EntryContentChange, next.EntryContentChange):
		b.effect(EffectLine(item+": блок после выполнения", entryChangePhrase(old.EntryContentChange), entryChangePhrase(next.EntryContentChange)))
	}
	if !reflect.DeepEqual(old.FacilityAction, next.FacilityAction) {
		b.effect(EffectLine(item+": действие на объекте", b.facilityActionPhrase(old.FacilityAction), b.facilityActionPhrase(next.FacilityAction)))
	}
}

func (b *stepBuilder) behaviorPhrase(node domain.ContentNode) string {
	switch node.Behavior() {
	case domain.CommandBehaviorStateChange:
		return "меняет состояние"
	case domain.CommandBehaviorTerminalTransition:
		return "переход на терминал " + Quote(b.terminalName(node.TerminalTransition.TargetTerminalID))
	case domain.CommandBehaviorInvalid:
		return "неверная"
	default:
		return "обычная"
	}
}

// facilityAction returns the action node runs on the facility, or nil.
func facilityAction(node domain.ContentNode) *domain.FacilityActionConfig {
	if node.StateChange == nil {
		return nil
	}
	return node.StateChange.FacilityAction
}

// dropsAssignment reports whether after no longer requests a transition, or
// no longer runs the recovery program, that before did.
func dropsAssignment(before, after *domain.FacilityActionConfig) bool {
	if before == nil {
		return false
	}
	if program := before.RecoveryProgramID; program != nil &&
		(after == nil || after.RecoveryProgramID == nil || *after.RecoveryProgramID != *program) {
		return true
	}
	if before.Transitions == nil {
		return false
	}
	var kept []domain.FacilityTransitionRequest
	if after != nil && after.Transitions != nil {
		kept = after.Transitions.Transitions
	}
	for _, request := range before.Transitions.Transitions {
		if !slices.ContainsFunc(kept, func(other domain.FacilityTransitionRequest) bool { return sameTransitionRequest(other, request) }) {
			return true
		}
	}
	return false
}

// dropsTerminalTransition reports whether after no longer leads to the
// terminal before led to.
func dropsTerminalTransition(before, after *domain.TerminalTransitionConfig) bool {
	return before != nil && (after == nil || after.TargetTerminalID != before.TargetTerminalID)
}

// entryContentChange returns the block change node makes once it ran, or nil.
func entryContentChange(node domain.ContentNode) *domain.EntryContentChange {
	if node.StateChange == nil {
		return nil
	}
	return node.StateChange.EntryContentChange
}

// dropsEntryContentChange reports whether after no longer changes the block
// before changed. A new text for the same block keeps the change.
func dropsEntryContentChange(before, after *domain.EntryContentChange) bool {
	return before != nil && (after == nil || after.BlockID != before.BlockID)
}

// sameTransitionRequest reports whether a and b request the same transition
// of the same device.
func sameTransitionRequest(a, b domain.FacilityTransitionRequest) bool {
	return a.DeviceID == b.DeviceID && a.TransitionID == b.TransitionID
}

func entryChangePhrase(change *domain.EntryContentChange) string {
	if change == nil {
		return "нет"
	}
	return "блок " + Quote(change.BlockID) + ": " + textExcerpt(change.CompletedText)
}

func (b *stepBuilder) facilityActionPhrase(action *domain.FacilityActionConfig) string {
	var parts []string
	if action != nil && action.Transitions != nil {
		for _, request := range action.Transitions.Transitions {
			parts = append(parts, b.transitionName(request))
		}
	}
	if action != nil && action.RecoveryProgramID != nil {
		parts = append(parts, "программа восстановления "+Quote(b.programName(*action.RecoveryProgramID)))
	}
	if len(parts) == 0 {
		return "нет"
	}
	return strings.Join(parts, ", ")
}

// nodeDetails describes what a new node holds or runs.
func (b *stepBuilder) nodeDetails(node domain.ContentNode) string {
	var details []string
	if count := countDescendants(node); count != 0 {
		details = append(details, fmt.Sprintf("пунктов внутри: %d", count))
	}
	if node.StateChange != nil && node.StateChange.FacilityAction != nil {
		action := node.StateChange.FacilityAction
		if action.Transitions != nil {
			for _, request := range action.Transitions.Transitions {
				details = append(details, b.transitionPhrase(request))
			}
		}
		if action.RecoveryProgramID != nil {
			details = append(details, "запускает программу восстановления "+Quote(b.programName(*action.RecoveryProgramID)))
		}
	}
	if node.TerminalTransition != nil {
		details = append(details, "переводит игроков на терминал "+Quote(b.terminalName(node.TerminalTransition.TargetTerminalID)))
	}
	if len(details) == 0 {
		return ""
	}
	return " (" + strings.Join(details, "; ") + ")"
}

// transitionPhrase describes running a requested device transition, with
// its endpoints when the device has it.
func (b *stepBuilder) transitionPhrase(request domain.FacilityTransitionRequest) string {
	if device := deviceByID(b.step.candidate.Facility, request.DeviceID); device != nil {
		for _, transition := range device.Transitions {
			if transition.ID == request.TransitionID {
				return fmt.Sprintf("запускает переход %s устройства %s: %s → %s", Quote(transition.Name), Quote(device.Name),
					stateName(*device, transition.SourceStateID), stateName(*device, transition.DestinationStateID))
			}
		}
	}
	// Without the transition, transitionName names it by its ID.
	return "запускает " + b.transitionName(request)
}

// transitionName names a requested device transition, for example
// "переход «Открыть» устройства «Гермодверь Убежища 76»". A missing device
// or transition goes by its ID.
func (b *stepBuilder) transitionName(request domain.FacilityTransitionRequest) string {
	name, deviceName := request.TransitionID, request.DeviceID
	if device := deviceByID(b.step.candidate.Facility, request.DeviceID); device != nil {
		deviceName = device.Name
		for _, transition := range device.Transitions {
			if transition.ID == request.TransitionID {
				name = transition.Name
			}
		}
	}
	return "переход " + Quote(name) + " устройства " + Quote(deviceName)
}

func (b *stepBuilder) programName(id string) string {
	if facility := b.step.candidate.Facility; facility != nil {
		for _, program := range facility.RecoveryPrograms {
			if program.ID == id {
				return program.Name
			}
		}
	}
	return id
}

func (b *stepBuilder) terminalName(id string) string {
	if terminal := terminalByID(&b.step.candidate, id); terminal != nil {
		return terminal.Name
	}
	return id
}

func (b *stepBuilder) nodeName(terminalID, nodeID string) string {
	if terminal := terminalByID(&b.step.candidate, terminalID); terminal != nil {
		if node := findNode(&terminal.Root, nodeID); node != nil {
			return node.Name
		}
	}
	return nodeID
}

func stateName(device domain.FacilityDevice, stateID string) string {
	for _, state := range device.States {
		if state.ID == stateID {
			return Quote(state.Name)
		}
	}
	return Quote(stateID)
}

func describeNewDevice(device domain.FacilityDevice) string {
	states := make([]string, len(device.States))
	for index, state := range device.States {
		states[index] = Quote(state.Name)
	}
	line := "Новое устройство " + Quote(device.Name) + ": состояния " + strings.Join(states, ", ")
	if len(device.Transitions) != 0 {
		transitions := make([]string, len(device.Transitions))
		for index, transition := range device.Transitions {
			transitions[index] = fmt.Sprintf("%s (%s → %s)", Quote(transition.Name),
				stateName(device, transition.SourceStateID), stateName(device, transition.DestinationStateID))
		}
		line += "; переходы " + strings.Join(transitions, ", ")
	}
	return line
}

// deviceKinds are the Overseer's device kinds («ТИП»), in lower case.
var deviceKinds = map[domain.FacilityDeviceKind]string{
	domain.FacilityDeviceKindDoor:           "дверь",
	domain.FacilityDeviceKindTurret:         "турель",
	domain.FacilityDeviceKindPowerGrid:      "электросеть",
	domain.FacilityDeviceKindReactor:        "реактор",
	domain.FacilityDeviceKindVentilation:    "вентиляция",
	domain.FacilityDeviceKindAlarm:          "сигнализация",
	domain.FacilityDeviceKindRobotPod:       "роботехническая капсула",
	domain.FacilityDeviceKindElevator:       "лифт",
	domain.FacilityDeviceKindNetworkSegment: "сегмент сети",
}

func deviceKind(device domain.FacilityDevice) string {
	if name, ok := deviceKinds[device.Kind]; ok {
		return name
	}
	if device.CustomKind != "" {
		return "другой " + Quote(device.CustomKind)
	}
	return "другой"
}

// endpoints names where a transition leads, for example
// "из «Заперта» в «Открыта»".
func endpoints(device domain.FacilityDevice, transition domain.FacilityDeviceTransition) string {
	return "из " + stateName(device, transition.SourceStateID) + " в " + stateName(device, transition.DestinationStateID)
}

// describeDeviceChange describes how a device changes. Removing a state or a
// transition deletes it (rule D). The current state is live and never
// changes here.
func (b *stepBuilder) describeDeviceChange(before, after domain.FacilityDevice) {
	subject := "Устройство " + Quote(after.Name)
	lines := len(b.step.effects)
	if before.Name != after.Name {
		b.effect(EffectLine("Устройство", Quote(before.Name), Quote(after.Name)))
	}
	if before.Kind != after.Kind || before.CustomKind != after.CustomKind {
		b.effect(EffectLine(subject+": тип", deviceKind(before), deviceKind(after)))
	}
	if before.InitialStateID != after.InitialStateID {
		b.effect(EffectLine(subject+": начальное состояние", stateName(before, before.InitialStateID), stateName(after, after.InitialStateID)))
	}
	b.describeDeviceStates(subject, before, after)
	b.describeDeviceTransitions(subject, before, after)
	b.describeRemainingChange(subject, lines, before, after)
}

// describeDeviceStates describes the states a device of subject adds,
// renames, or removes. Removing a state deletes it (rule D).
func (b *stepBuilder) describeDeviceStates(subject string, before, after domain.FacilityDevice) {
	for _, state := range after.States {
		index := slices.IndexFunc(before.States, func(old domain.FacilityDeviceState) bool { return old.ID == state.ID })
		switch {
		case index < 0:
			b.effect(subject + ": новое состояние " + Quote(state.Name))
		case before.States[index].Name != state.Name:
			b.effect(EffectLine(subject+", состояние", Quote(before.States[index].Name), Quote(state.Name)))
		}
	}
	for _, state := range before.States {
		if !slices.ContainsFunc(after.States, func(next domain.FacilityDeviceState) bool { return next.ID == state.ID }) {
			b.effect(subject + ": удалить состояние " + Quote(state.Name))
			b.step.deletes = true
		}
	}
}

// describeDeviceTransitions describes the transitions a device of subject
// adds, changes, or removes. Removing a transition deletes it (rule D).
func (b *stepBuilder) describeDeviceTransitions(subject string, before, after domain.FacilityDevice) {
	for _, transition := range after.Transitions {
		index := slices.IndexFunc(before.Transitions, func(old domain.FacilityDeviceTransition) bool { return old.ID == transition.ID })
		if index < 0 {
			b.effect(fmt.Sprintf("%s: новый переход %s (%s)", subject, Quote(transition.Name), endpoints(after, transition)))
			continue
		}
		b.describeTransitionChange(subject, before, after, before.Transitions[index], transition)
	}
	for _, transition := range before.Transitions {
		if !slices.ContainsFunc(after.Transitions, func(next domain.FacilityDeviceTransition) bool { return next.ID == transition.ID }) {
			b.effect(subject + ": удалить переход " + Quote(transition.Name))
			b.step.deletes = true
		}
	}
}

// describeRemainingChange ends the description of the item subject, which
// was before and is after, when no effect line since lines describes it:
// the item is unchanged, or it changes only in fields the agent cannot set.
func (b *stepBuilder) describeRemainingChange(subject string, lines int, before, after any) {
	if len(b.step.effects) != lines {
		return
	}
	if reflect.DeepEqual(before, after) {
		b.effect(subject + ": без изменений")
		return
	}
	b.effect(subject + otherFieldsChanged)
}

// describeTransitionChange describes how a transition changes. Dropping its
// precondition on a device or its effect on a fault deletes it (rule D);
// changing the state a precondition needs, or whether an effect switches
// its fault on or off, does not.
func (b *stepBuilder) describeTransitionChange(subject string, beforeDevice, afterDevice domain.FacilityDevice, before, after domain.FacilityDeviceTransition) {
	if before.Name != after.Name {
		b.effect(EffectLine(subject+", переход", Quote(before.Name), Quote(after.Name)))
	}
	item := subject + ", переход " + Quote(after.Name)
	if before.SourceStateID != after.SourceStateID || before.DestinationStateID != after.DestinationStateID {
		b.effect(EffectLine(item, endpoints(beforeDevice, before), endpoints(afterDevice, after)))
	}
	if !reflect.DeepEqual(before.Preconditions, after.Preconditions) {
		b.effect(EffectLine(item+": условия", b.equalitiesPhrase(before.Preconditions), b.equalitiesPhrase(after.Preconditions)))
		if dropsPrecondition(before.Preconditions, after.Preconditions) {
			b.step.deletes = true
		}
	}
	if !reflect.DeepEqual(before.ConditionEffects, after.ConditionEffects) {
		b.effect(EffectLine(item+": неисправности", b.conditionEffectsPhrase(before.ConditionEffects), b.conditionEffectsPhrase(after.ConditionEffects)))
		if dropsConditionEffect(before.ConditionEffects, after.ConditionEffects) {
			b.step.deletes = true
		}
	}
	if before.Recovery != after.Recovery {
		b.effect(EffectLine(item+": восстанавливает после неисправности", yesNo(before.Recovery), yesNo(after.Recovery)))
	}
}

// dropsPrecondition reports whether after no longer constrains a device that
// a precondition of before constrained.
func dropsPrecondition(before, after []domain.FacilityStateEquality) bool {
	return slices.ContainsFunc(before, func(precondition domain.FacilityStateEquality) bool {
		return !slices.ContainsFunc(after, func(kept domain.FacilityStateEquality) bool { return kept.DeviceID == precondition.DeviceID })
	})
}

// dropsConditionEffect reports whether after no longer affects a fault that
// an effect of before affected.
func dropsConditionEffect(before, after []domain.FacilityConditionEffect) bool {
	return slices.ContainsFunc(before, func(effect domain.FacilityConditionEffect) bool {
		return !slices.ContainsFunc(after, func(kept domain.FacilityConditionEffect) bool { return kept.ConditionID == effect.ConditionID })
	})
}

func (b *stepBuilder) equalitiesPhrase(equalities []domain.FacilityStateEquality) string {
	if len(equalities) == 0 {
		return "нет"
	}
	parts := make([]string, len(equalities))
	for index, equality := range equalities {
		parts[index] = b.stateEquality(equality)
	}
	return strings.Join(parts, ", ")
}

func (b *stepBuilder) conditionEffectsPhrase(effects []domain.FacilityConditionEffect) string {
	if len(effects) == 0 {
		return "нет"
	}
	parts := make([]string, len(effects))
	for index, effect := range effects {
		verb := "выключает "
		if effect.Active {
			verb = "включает "
		}
		parts[index] = verb + Quote(b.conditionName(effect.ConditionID))
	}
	return strings.Join(parts, ", ")
}

func (b *stepBuilder) conditionName(id string) string {
	if facility := b.step.candidate.Facility; facility != nil {
		for _, condition := range facility.Conditions {
			if condition.ID == id {
				return condition.Name
			}
		}
	}
	return id
}

func yesNo(value bool) string {
	if value {
		return "да"
	}
	return "нет"
}

// conditionCategories are the Overseer's fault categories («КАТЕГОРИЯ»), in
// lower case.
var conditionCategories = map[domain.DiagnosticConditionCategory]string{
	domain.DiagnosticConditionCategoryOffline:                "не в сети",
	domain.DiagnosticConditionCategoryUnpowered:              "обесточено",
	domain.DiagnosticConditionCategoryNetworkIsolated:        "изолировано от сети",
	domain.DiagnosticConditionCategoryStorageDamaged:         "хранилище повреждено",
	domain.DiagnosticConditionCategoryAuthorizationCorrupted: "авторизация повреждена",
	domain.DiagnosticConditionCategoryDisplayUnstable:        "дисплей нестабилен",
}

func conditionCategory(condition domain.DiagnosticCondition) string {
	if name, ok := conditionCategories[condition.Category]; ok {
		return name
	}
	if condition.CustomCategory != "" {
		return "другая " + Quote(condition.CustomCategory)
	}
	return "другая"
}

// capabilityNames are the Overseer's blocked capabilities («ЧТО БЛОКИРУЕТ»),
// in lower case.
var capabilityNames = map[domain.FacilityCapability]string{
	domain.FacilityCapabilityExecuteCommand:     "выполнение команд",
	domain.FacilityCapabilityViewEntry:          "просмотр записей",
	domain.FacilityCapabilityHack:               "взлом",
	domain.FacilityCapabilityTerminalTransition: "переход между терминалами",
	domain.FacilityCapabilityRunRecoveryProgram: "запуск восстановления",
}

func (b *stepBuilder) conditionScope(condition domain.DiagnosticCondition) string {
	switch {
	case condition.Device != nil:
		name := condition.Device.DeviceID
		if device := deviceByID(b.step.candidate.Facility, name); device != nil {
			name = device.Name
		}
		return "устройство " + Quote(name)
	case condition.Terminal != nil:
		return "терминал " + Quote(b.terminalName(condition.Terminal.TerminalID))
	default:
		return "нигде"
	}
}

func activeAtStart(active bool) string {
	if active {
		return "неисправность активна"
	}
	return "исправно"
}

func (b *stepBuilder) effectsPhrase(effects []domain.DiagnosticEffect) string {
	if len(effects) == 0 {
		return "нет"
	}
	parts := make([]string, 0, len(effects))
	for _, effect := range effects {
		switch {
		case effect.CapabilityBlock != nil:
			name, ok := capabilityNames[effect.CapabilityBlock.Capability]
			if !ok {
				name = Quote(string(effect.CapabilityBlock.Capability))
			}
			parts = append(parts, "блокирует "+name)
		case effect.DiagnosticPath != nil:
			path := effect.DiagnosticPath
			parts = append(parts, "показывает пункт "+Quote(b.nodeName(path.TerminalID, path.NodeID))+
				" на терминале "+Quote(b.terminalName(path.TerminalID)))
		case effect.RecordSubstitution != nil:
			record := effect.RecordSubstitution
			parts = append(parts, "подменяет блок "+Quote(record.BlockID)+" на терминале "+Quote(b.terminalName(record.TerminalID))+
				" текстом "+textExcerpt(record.ReplacementText))
		case effect.DisplayInstability != nil:
			parts = append(parts, "искажает экран")
		}
	}
	return strings.Join(parts, "; ")
}

// recoveryPhrase names one way to recover from a fault.
func (b *stepBuilder) recoveryPhrase(recovery domain.DiagnosticRecoveryReference) string {
	switch {
	case recovery.Transition != nil:
		return b.transitionName(*recovery.Transition)
	case recovery.RecoveryProgramID != nil:
		return "программа восстановления " + Quote(b.programName(*recovery.RecoveryProgramID))
	default:
		return "действие ведущего"
	}
}

// recoveryKey identifies a recovery reference within its fault.
func recoveryKey(recovery domain.DiagnosticRecoveryReference) string {
	switch {
	case recovery.Transition != nil:
		return "transition/" + recovery.Transition.DeviceID + "/" + recovery.Transition.TransitionID
	case recovery.RecoveryProgramID != nil:
		return "program/" + *recovery.RecoveryProgramID
	default:
		return "overseer"
	}
}

// describeConditionChange describes how a fault changes. Dropping one of its
// effects or recovery paths deletes it (rule D); an effect whose settings
// change is dropped and replaced. Whether the fault is active now is live and
// never changes here.
func (b *stepBuilder) describeConditionChange(before, after domain.DiagnosticCondition) {
	subject := "Неисправность " + Quote(after.Name)
	lines := len(b.step.effects)
	if before.Name != after.Name {
		b.effect(EffectLine("Неисправность", Quote(before.Name), Quote(after.Name)))
	}
	if was, now := conditionCategory(before), conditionCategory(after); was != now {
		b.effect(EffectLine(subject+": категория", was, now))
	}
	if was, now := b.conditionScope(before), b.conditionScope(after); was != now {
		b.effect(EffectLine(subject+": где действует", was, now))
	}
	if before.InitialActive != after.InitialActive {
		b.effect(EffectLine(subject+": в начале игры и после сброса", activeAtStart(before.InitialActive), activeAtStart(after.InitialActive)))
	}
	if !reflect.DeepEqual(before.Effects, after.Effects) {
		b.effect(EffectLine(subject+": последствия", b.effectsPhrase(before.Effects), b.effectsPhrase(after.Effects)))
		if dropsDiagnosticEffect(before.Effects, after.Effects) {
			b.step.deletes = true
		}
	}
	hasRecovery := func(recoveries []domain.DiagnosticRecoveryReference, recovery domain.DiagnosticRecoveryReference) bool {
		return slices.ContainsFunc(recoveries, func(other domain.DiagnosticRecoveryReference) bool {
			return recoveryKey(other) == recoveryKey(recovery)
		})
	}
	for _, recovery := range after.Recovery {
		if !hasRecovery(before.Recovery, recovery) {
			b.effect(subject + ": новый путь восстановления — " + b.recoveryPhrase(recovery))
		}
	}
	for _, recovery := range before.Recovery {
		if !hasRecovery(after.Recovery, recovery) {
			b.effect(subject + ": удалить путь восстановления — " + b.recoveryPhrase(recovery))
			b.step.deletes = true
		}
	}
	b.describeRemainingChange(subject, lines, before, after)
}

// dropsDiagnosticEffect reports whether after lacks an effect of before. An
// effect whose settings change counts as dropped and replaced.
func dropsDiagnosticEffect(before, after []domain.DiagnosticEffect) bool {
	return slices.ContainsFunc(before, func(effect domain.DiagnosticEffect) bool {
		return !slices.ContainsFunc(after, func(kept domain.DiagnosticEffect) bool { return reflect.DeepEqual(kept, effect) })
	})
}

// describeProgramChange describes how a recovery program changes. Dropping
// one of its steps deletes it (rule D).
func (b *stepBuilder) describeProgramChange(before, after domain.RecoveryProgram) {
	subject := "Программа восстановления " + Quote(after.Name)
	lines := len(b.step.effects)
	if before.Name != after.Name {
		b.effect(EffectLine("Программа восстановления", Quote(before.Name), Quote(after.Name)))
	}
	added, removed := false, false
	for _, request := range after.Transitions {
		if !slices.ContainsFunc(before.Transitions, func(old domain.FacilityTransitionRequest) bool { return sameTransitionRequest(old, request) }) {
			b.effect(subject + ": новый шаг — " + b.transitionName(request))
			added = true
		}
	}
	for _, request := range before.Transitions {
		if !slices.ContainsFunc(after.Transitions, func(kept domain.FacilityTransitionRequest) bool { return sameTransitionRequest(kept, request) }) {
			b.effect(subject + ": удалить шаг — " + b.transitionName(request))
			b.step.deletes = true
			removed = true
		}
	}
	if !added && !removed && !slices.EqualFunc(before.Transitions, after.Transitions, sameTransitionRequest) {
		steps := func(requests []domain.FacilityTransitionRequest) string {
			names := make([]string, len(requests))
			for index, request := range requests {
				names[index] = b.transitionName(request)
			}
			return strings.Join(names, ", ")
		}
		b.effect(EffectLine(subject+": порядок шагов", steps(before.Transitions), steps(after.Transitions)))
	}
	b.describeRemainingChange(subject, lines, before, after)
}
