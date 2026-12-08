package domain

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// FindingKind is the closed category of one session-check finding.
type FindingKind string

const (
	// FindingKindValidation is an issue the Overseer's session and facility
	// validation reports.
	FindingKindValidation FindingKind = "validation"
	// FindingKindUnrecoverableBlock is a diagnostic condition that blocks
	// players and has no recovery path.
	FindingKindUnrecoverableBlock FindingKind = "unrecoverable-block"
	// FindingKindGroupMembership is a terminal outside exactly one group.
	FindingKindGroupMembership FindingKind = "group-membership"
	// FindingKindPlayerConfigMissing is a player configuration that is not
	// linked or did not resolve.
	FindingKindPlayerConfigMissing FindingKind = "player-config-missing"
	// FindingKindCharacterField is a roster entry with a missing or
	// out-of-range field.
	FindingKindCharacterField FindingKind = "character-field"
	// FindingKindUnreachedState is a device state that no authored transition
	// reaches from the initial state.
	FindingKindUnreachedState FindingKind = "unreached-state"
	// FindingKindUnusedTransition is a transition that only the Overseer's
	// play controls run.
	FindingKindUnusedTransition FindingKind = "unused-transition"
	// FindingKindEmptyContent is an empty folder, entry, or command.
	FindingKindEmptyContent FindingKind = "empty-content"
)

// findingKindOrder is the report order of the kinds: problems, then notes.
var findingKindOrder = []FindingKind{
	FindingKindValidation,
	FindingKindUnrecoverableBlock,
	FindingKindGroupMembership,
	FindingKindPlayerConfigMissing,
	FindingKindCharacterField,
	FindingKindUnreachedState,
	FindingKindUnusedTransition,
	FindingKindEmptyContent,
}

// FindingSeverity separates findings that can stop play from findings that
// are only worth a look.
type FindingSeverity string

const (
	FindingSeverityProblem FindingSeverity = "problem"
	FindingSeverityNote    FindingSeverity = "note"
)

func (kind FindingKind) severity() FindingSeverity {
	switch kind {
	case FindingKindUnreachedState, FindingKindUnusedTransition, FindingKindEmptyContent:
		return FindingSeverityNote
	default:
		return FindingSeverityProblem
	}
}

// SessionFinding is one session-check result with the IDs of the item it
// concerns. IDs that do not apply to the kind are empty.
type SessionFinding struct {
	Kind     FindingKind     `json:"kind"`
	Severity FindingSeverity `json:"severity"`
	// Message is the Russian sentence the Overseer and Claude show.
	Message      string      `json:"message"`
	TerminalID   string      `json:"terminalId,omitempty"`
	NodeID       string      `json:"nodeId,omitempty"`
	GroupID      string      `json:"groupId,omitempty"`
	DeviceID     string      `json:"deviceId,omitempty"`
	StateID      string      `json:"stateId,omitempty"`
	TransitionID string      `json:"transitionId,omitempty"`
	ConditionID  string      `json:"conditionId,omitempty"`
	CharacterID  CharacterID `json:"characterId,omitempty"`
}

// CheckSession reports what can stop play in session and what is worth a
// look before play. cfg is the player configuration loaded for the session,
// and cfgResolved says whether the session's playerConfig reference resolved
// when it was loaded.
//
// Each finding is reported once. Findings are sorted by kind, then by
// terminal, node, device, condition, and character IDs.
func CheckSession(session Session, cfg *PlayerConfig, cfgResolved bool) []SessionFinding {
	check := newSessionCheck(session)
	check.checkValidation()
	check.checkUnrecoverableBlocks()
	check.checkGroupMembership()
	check.checkPlayerConfig(cfg, cfgResolved)
	check.checkRoster(cfg)
	check.checkUnreachedStates()
	check.checkUnusedTransitions()
	check.checkEmptyContent()
	slices.SortStableFunc(check.findings, compareSessionFindings)
	return check.findings
}

type transitionKey struct {
	deviceID     string
	transitionID string
}

// sessionCheck holds one session and the lookups its analyses share. The
// analyses tolerate an invalid session: a reference that does not resolve is
// simply absent from the lookups.
type sessionCheck struct {
	session     Session
	facility    *Facility
	transitions map[transitionKey]struct{}
	programs    map[string]struct{}
	findings    []SessionFinding
}

func newSessionCheck(session Session) *sessionCheck {
	facility := session.Facility
	if facility == nil {
		facility = &Facility{}
	}
	check := &sessionCheck{
		session:     session,
		facility:    facility,
		transitions: make(map[transitionKey]struct{}),
		programs:    make(map[string]struct{}, len(facility.RecoveryPrograms)),
	}
	for _, device := range facility.Devices {
		for _, transition := range device.Transitions {
			check.transitions[transitionKey{deviceID: device.ID, transitionID: transition.ID}] = struct{}{}
		}
	}
	for _, program := range facility.RecoveryPrograms {
		check.programs[program.ID] = struct{}{}
	}
	return check
}

func (check *sessionCheck) report(finding SessionFinding) {
	finding.Severity = finding.Kind.severity()
	check.findings = append(check.findings, finding)
}

func (check *sessionCheck) checkValidation() {
	if err := ValidateSession(withExactGroupMembership(check.session)); err != nil {
		check.report(SessionFinding{
			Kind:    FindingKindValidation,
			Message: "Смотритель отклонит сессию: " + err.Error(),
		})
	}
}

// withExactGroupMembership returns session with each terminal in exactly one
// group: repeated memberships are dropped and a terminal in no group gets a
// group of its own. Validation then leaves terminal membership to the
// GROUP_MEMBERSHIP findings, so each such terminal is reported once.
func withExactGroupMembership(session Session) Session {
	if len(session.TerminalGroups) == 0 {
		// Validation accepts the legacy shape without groups.
		return session
	}
	assigned := make(map[string]struct{}, len(session.Terminals))
	groups := make([]TerminalGroup, 0, len(session.TerminalGroups))
	for _, group := range session.TerminalGroups {
		members := make([]string, 0, len(group.TerminalIDs))
		for _, terminalID := range group.TerminalIDs {
			if _, repeated := assigned[terminalID]; !repeated {
				assigned[terminalID] = struct{}{}
				members = append(members, terminalID)
			}
		}
		// A group emptied here held only repeated memberships. An authored
		// empty group stays for validation to reject.
		if len(members) == 0 && len(group.TerminalIDs) != 0 {
			continue
		}
		group.TerminalIDs = members
		groups = append(groups, group)
	}
	session.TerminalGroups = groups
	return EnsureTerminalGroups(session)
}

func (check *sessionCheck) checkUnrecoverableBlocks() {
	for _, condition := range check.facility.Conditions {
		if !blocksPlayers(condition) || slices.ContainsFunc(condition.Recovery, check.resolves) {
			continue
		}
		finding := SessionFinding{
			Kind:        FindingKindUnrecoverableBlock,
			ConditionID: condition.ID,
			Message: fmt.Sprintf("Неисправность «%s» блокирует игроков, но путь восстановления не задан — тупик.",
				displayName(condition.Name, condition.ID)),
		}
		if condition.Device != nil {
			finding.DeviceID = condition.Device.DeviceID
		}
		if condition.Terminal != nil {
			finding.TerminalID = condition.Terminal.TerminalID
		}
		check.report(finding)
	}
}

// blocksPlayers reports whether condition blocks a capability: a command,
// an entry, or a transition (FR-047). A diagnostic path only shows a node,
// so a condition with nothing else never stops play.
func blocksPlayers(condition DiagnosticCondition) bool {
	return slices.ContainsFunc(condition.Effects, func(effect DiagnosticEffect) bool {
		return effect.CapabilityBlock != nil
	})
}

// resolves reports whether recovery names a recovery path that exists. The
// Overseer's private recovery always exists.
func (check *sessionCheck) resolves(recovery DiagnosticRecoveryReference) bool {
	switch {
	case recovery.Transition != nil:
		_, exists := check.transitions[transitionKey{
			deviceID: recovery.Transition.DeviceID, transitionID: recovery.Transition.TransitionID,
		}]
		return exists
	case recovery.RecoveryProgramID != nil:
		_, exists := check.programs[*recovery.RecoveryProgramID]
		return exists
	default:
		return recovery.PrivateOverseerAction != nil && *recovery.PrivateOverseerAction
	}
}

func (check *sessionCheck) checkGroupMembership() {
	memberships := make(map[string][]TerminalGroup, len(check.session.Terminals))
	for _, group := range check.session.TerminalGroups {
		for _, terminalID := range group.TerminalIDs {
			memberships[terminalID] = append(memberships[terminalID], group)
		}
	}
	checked := make(map[string]struct{}, len(check.session.Terminals))
	for _, terminal := range check.session.Terminals {
		if _, done := checked[terminal.ID]; done {
			continue
		}
		checked[terminal.ID] = struct{}{}
		groups := memberships[terminal.ID]
		name := displayName(terminal.Name, terminal.ID)
		switch {
		case len(groups) == 0:
			check.report(SessionFinding{
				Kind:       FindingKindGroupMembership,
				TerminalID: terminal.ID,
				Message:    fmt.Sprintf("Терминал «%s» не входит ни в одну группу.", name),
			})
		case len(groups) > 1:
			names := make([]string, len(groups))
			for index, group := range groups {
				names[index] = "«" + displayName(group.Name, group.ID) + "»"
			}
			// The finding names the first group that repeats the membership.
			check.report(SessionFinding{
				Kind:       FindingKindGroupMembership,
				TerminalID: terminal.ID,
				GroupID:    groups[1].ID,
				Message: fmt.Sprintf("Терминал «%s» должен входить ровно в одну группу, а указан в группах %s.",
					name, strings.Join(names, ", ")),
			})
		}
	}
}

func (check *sessionCheck) checkPlayerConfig(cfg *PlayerConfig, cfgResolved bool) {
	reference := strings.TrimSpace(check.session.PlayerConfig)
	var message string
	switch {
	case reference == "":
		message = "Сессия не связана с файлом игроков."
	case !cfgResolved || cfg == nil:
		message = fmt.Sprintf("Файл игроков «%s» не найден или не загружен.", reference)
	default:
		return
	}
	check.report(SessionFinding{Kind: FindingKindPlayerConfigMissing, Message: message})
}

func (check *sessionCheck) checkRoster(cfg *PlayerConfig) {
	if cfg == nil {
		return
	}
	seen := make(map[CharacterID]struct{}, len(cfg.Roster))
	for _, entry := range cfg.Roster {
		var faults []string
		switch {
		case isBlank(string(entry.ID)):
			faults = append(faults, "не указан идентификатор")
		case len(entry.ID) > maxNameBytes:
			faults = append(faults, fmt.Sprintf("идентификатор длиннее %d байт", maxNameBytes))
		}
		switch {
		case isBlank(entry.Name):
			faults = append(faults, "не указано имя")
		case utf8.RuneCountInString(entry.Name) > MaxCharacterNameRunes:
			faults = append(faults, fmt.Sprintf("имя длиннее %d символов", MaxCharacterNameRunes))
		}
		if ValidateCharacterIntelligence(entry.Intelligence) != nil {
			faults = append(faults, fmt.Sprintf("интеллект %d вне диапазона 1–10", entry.Intelligence))
		}
		if _, duplicate := seen[entry.ID]; duplicate {
			faults = append(faults, "идентификатор уже занят другим персонажем")
		}
		seen[entry.ID] = struct{}{}
		if len(faults) == 0 {
			continue
		}
		check.report(SessionFinding{
			Kind:        FindingKindCharacterField,
			CharacterID: entry.ID,
			Message: fmt.Sprintf("Персонаж «%s»: %s.",
				displayName(entry.Name, string(entry.ID)), strings.Join(faults, "; ")),
		})
	}
}

func (check *sessionCheck) checkUnreachedStates() {
	for _, device := range check.facility.Devices {
		reached := reachableStates(device)
		for _, state := range device.States {
			if reached[state.ID] {
				continue
			}
			check.report(SessionFinding{
				Kind:     FindingKindUnreachedState,
				DeviceID: device.ID,
				StateID:  state.ID,
				Message: fmt.Sprintf("Состояние «%s» устройства «%s» не достигается переходами из начального — только принудительной сменой.",
					displayName(state.Name, state.ID), displayName(device.Name, device.ID)),
			})
		}
	}
}

// reachableStates returns the states that chains of authored transitions
// reach from the device's initial state, including the initial state.
func reachableStates(device FacilityDevice) map[string]bool {
	next := make(map[string][]string, len(device.States))
	for _, transition := range device.Transitions {
		next[transition.SourceStateID] = append(next[transition.SourceStateID], transition.DestinationStateID)
	}
	reached := map[string]bool{device.InitialStateID: true}
	queue := []string{device.InitialStateID}
	for len(queue) > 0 {
		state := queue[0]
		queue = queue[1:]
		for _, destination := range next[state] {
			if !reached[destination] {
				reached[destination] = true
				queue = append(queue, destination)
			}
		}
	}
	return reached
}

func (check *sessionCheck) checkUnusedTransitions() {
	run := check.runTransitions()
	for _, device := range check.facility.Devices {
		for _, transition := range device.Transitions {
			if _, exists := run[transitionKey{deviceID: device.ID, transitionID: transition.ID}]; exists {
				continue
			}
			check.report(SessionFinding{
				Kind:         FindingKindUnusedTransition,
				DeviceID:     device.ID,
				TransitionID: transition.ID,
				Message: fmt.Sprintf("Переход «%s» устройства «%s» не запускают ни команды, ни программы, ни пути восстановления — только Смотритель вручную.",
					displayName(transition.Name, transition.ID), displayName(device.Name, device.ID)),
			})
		}
	}
}

// runTransitions collects the transitions that command actions, recovery
// programs, and recovery references run.
func (check *sessionCheck) runTransitions() map[transitionKey]struct{} {
	run := make(map[transitionKey]struct{})
	add := func(requests ...FacilityTransitionRequest) {
		for _, request := range requests {
			run[transitionKey{deviceID: request.DeviceID, transitionID: request.TransitionID}] = struct{}{}
		}
	}
	for index := range check.session.Terminals {
		walkContent(&check.session.Terminals[index].Root, func(node *ContentNode) {
			add(commandFacilityTransitions(node)...)
		})
	}
	for _, program := range check.facility.RecoveryPrograms {
		add(program.Transitions...)
	}
	for _, condition := range check.facility.Conditions {
		for _, recovery := range condition.Recovery {
			if recovery.Transition != nil {
				add(*recovery.Transition)
			}
		}
	}
	return run
}

// commandFacilityTransitions returns the transitions that the facility
// action of node runs directly, and nil when node has no such action.
func commandFacilityTransitions(node *ContentNode) []FacilityTransitionRequest {
	if node.StateChange == nil || node.StateChange.FacilityAction == nil || node.StateChange.FacilityAction.Transitions == nil {
		return nil
	}
	return node.StateChange.FacilityAction.Transitions.Transitions
}

func (check *sessionCheck) checkEmptyContent() {
	for terminalIndex := range check.session.Terminals {
		terminal := &check.session.Terminals[terminalIndex]
		terminalName := displayName(terminal.Name, terminal.ID)
		// The terminal root may be empty; only the nodes under it are checked.
		for childIndex := range terminal.Root.Children {
			walkContent(&terminal.Root.Children[childIndex], func(node *ContentNode) {
				if message := emptyContentMessage(node, terminalName); message != "" {
					check.report(SessionFinding{
						Kind:       FindingKindEmptyContent,
						TerminalID: terminal.ID,
						NodeID:     node.ID,
						Message:    message,
					})
				}
			})
		}
	}
}

// emptyContentMessage describes node when it shows players nothing, and
// returns "" otherwise.
func emptyContentMessage(node *ContentNode, terminalName string) string {
	name := displayName(node.Name, node.ID)
	switch {
	case node.Type == NodeFolder && len(node.Children) == 0:
		return fmt.Sprintf("Папка «%s» терминала «%s» пуста.", name, terminalName)
	case node.Type == NodeEntry && entryIsEmpty(node):
		return fmt.Sprintf("Запись «%s» терминала «%s» не содержит текста.", name, terminalName)
	case node.Type == NodeCommand && isBlank(node.Text) && node.StateChange == nil && node.TerminalTransition == nil:
		return fmt.Sprintf("Команда «%s» терминала «%s» ничего не выводит и ничего не делает.", name, terminalName)
	default:
		return ""
	}
}

// entryIsEmpty reports whether an entry has no text in its description, its
// blocks, or their state variants.
func entryIsEmpty(entry *ContentNode) bool {
	if !isBlank(entry.Description) {
		return false
	}
	for _, block := range entry.Blocks {
		if !isBlank(block.InitialText) {
			return false
		}
		for _, variant := range block.FacilityTextVariants {
			if !isBlank(variant.Text) {
				return false
			}
		}
	}
	return true
}

// walkContent calls visit for node and then for each of its descendants.
func walkContent(node *ContentNode, visit func(*ContentNode)) {
	visit(node)
	for index := range node.Children {
		walkContent(&node.Children[index], visit)
	}
}

// displayName returns the name the Overseer shows for an item, or its ID when
// the name is blank.
func displayName(name, id string) string {
	if isBlank(name) {
		return id
	}
	return name
}

func isBlank(value string) bool {
	return strings.TrimSpace(value) == ""
}

func compareSessionFindings(left, right SessionFinding) int {
	return cmp.Or(
		cmp.Compare(slices.Index(findingKindOrder, left.Kind), slices.Index(findingKindOrder, right.Kind)),
		cmp.Compare(left.TerminalID, right.TerminalID),
		cmp.Compare(left.NodeID, right.NodeID),
		cmp.Compare(left.DeviceID, right.DeviceID),
		cmp.Compare(left.ConditionID, right.ConditionID),
		cmp.Compare(left.CharacterID, right.CharacterID),
		// The remaining IDs only order findings of one item, such as two
		// unreached states of one device.
		cmp.Compare(left.StateID, right.StateID),
		cmp.Compare(left.TransitionID, right.TransitionID),
		cmp.Compare(left.GroupID, right.GroupID),
	)
}
