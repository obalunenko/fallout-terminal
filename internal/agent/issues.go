package agent

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

// facilityFailureMessages are the Overseer's Russian messages for facility
// failure codes, the facilityFailureMessages table of
// frontend/overseer/src/overseer.js. TestFacilityFailureMessagesMatchTheOverseer
// keeps the two in step, so Claude reads the wording the GM reads (FR-017).
var facilityFailureMessages = map[domain.FacilityFailureCode]string{
	domain.FacilityFailureMissingReference:     "Ссылка ведёт на удалённый элемент локации. Выберите существующий элемент и повторите.",
	domain.FacilityFailureInvalidTransition:    "Переход недоступен из текущего состояния устройства. Выберите другой переход или переведите устройство вручную.",
	domain.FacilityFailurePreconditionFailed:   "Предусловие перехода не выполнено. Сначала переведите нужное устройство в требуемое состояние.",
	domain.FacilityFailureStaleRevision:        "Локация изменилась, пока выполнялся запрос. Проверьте новое состояние и повторите.",
	domain.FacilityFailureConflict:             "Правка противоречит текущим данным локации. Проверьте связанные элементы и повторите.",
	domain.FacilityFailureDuplicate:            "Этот запрос уже выполнен. Повторять его не нужно.",
	domain.FacilityFailureInvalidConfiguration: "Настройка локации не прошла проверку. Исправьте последнюю правку или отмените её кнопкой «Отменить».",
	domain.FacilityFailurePersistenceFailed:    "Не удалось записать файл сессии. Проверьте, что диск доступен и файл не защищён от записи, затем повторите.",
	domain.FacilityFailureRuntimeContextEnded:  "Сессия закрылась до сохранения. Откройте её снова и повторите.",
	domain.FacilityFailureRejected:             "Смотритель отклонил запрос. Повторять его не нужно.",
}

// facilityGeneralMessage is the Overseer's message for a facility failure
// without a code of its own (OVERSEER_ERROR_MESSAGES.facility.general).
const facilityGeneralMessage = "Не удалось изменить локацию. Повторите попытку. Если ошибка повторится, сохраните журнал."

// validationPrefix starts every session-validation message, as the
// Overseer's «ПРОВЕРИТЬ СЕССИЮ» report words it.
const validationPrefix = "Смотритель отклонит сессию: "

// facilityIssueMessage returns the Overseer's message for one facility
// issue: the code's message and, when sessions hold the entity, «Затронуто:»
// with its display name, as overseerErrorMessage in overseer.js does.
// sessions are searched in order, so the candidate names entities a step
// adds and the canonical session names those it removes.
func facilityIssueMessage(issue domain.FacilityIssue, sessions ...*domain.Session) string {
	message, ok := facilityFailureMessages[issue.Code]
	if !ok {
		message = facilityGeneralMessage
	}
	for _, session := range sessions {
		if entity := facilityIssueEntityPhrase(issue, session); entity != "" {
			return message + " Затронуто: " + entity + "."
		}
	}
	return message
}

// facilityIssueEntityPhrase names the entity of a facility issue the way the
// author knows it, or returns "" when session has no such entity
// (facilityIssueEntityPhrase in overseer.js).
func facilityIssueEntityPhrase(issue domain.FacilityIssue, session *domain.Session) string {
	if session == nil || session.Facility == nil || issue.EntityID == nil {
		return ""
	}
	facility := session.Facility
	id := *issue.EntityID
	switch issue.EntityKind {
	case string(domain.FacilityEntityKindDevice):
		if device := deviceByID(facility, id); device != nil {
			return "устройство " + Quote(device.Name)
		}
	case string(domain.FacilityEntityKindDeviceState):
		return facilityIssueStatePhrase(facilityIssueOwner(issue, facility), id)
	case string(domain.FacilityEntityKindDeviceTransition):
		return facilityIssueTransitionPhrase(facilityIssueOwner(issue, facility), id)
	case string(domain.FacilityEntityKindCondition):
		return facilityIssueConditionPhrase(facility, id)
	case string(domain.FacilityEntityKindRecoveryProgram):
		return facilityIssueProgramPhrase(facility, id)
	}
	return ""
}

// facilityIssueOwner returns the device of facility that issue names as the
// owner of its state or transition, or nil.
func facilityIssueOwner(issue domain.FacilityIssue, facility *domain.Facility) *domain.FacilityDevice {
	if issue.ReferenceKind != nil && *issue.ReferenceKind == "owner" && issue.ReferenceID != nil {
		return deviceByID(facility, *issue.ReferenceID)
	}
	return nil
}

// facilityIssueStatePhrase names the state id of owner, or returns "" when
// owner is nil or has no such state.
func facilityIssueStatePhrase(owner *domain.FacilityDevice, id string) string {
	if owner == nil {
		return ""
	}
	for _, state := range owner.States {
		if state.ID == id {
			return "состояние " + Quote(state.Name) + " устройства " + Quote(owner.Name)
		}
	}
	return ""
}

// facilityIssueTransitionPhrase names the transition id of owner, or
// returns "" when owner is nil or has no such transition.
func facilityIssueTransitionPhrase(owner *domain.FacilityDevice, id string) string {
	if owner == nil {
		return ""
	}
	for _, transition := range owner.Transitions {
		if transition.ID == id {
			return "переход " + Quote(transition.Name) + " устройства " + Quote(owner.Name)
		}
	}
	return ""
}

// facilityIssueConditionPhrase names the fault id of facility, or returns
// "" when facility has none.
func facilityIssueConditionPhrase(facility *domain.Facility, id string) string {
	for _, condition := range facility.Conditions {
		if condition.ID == id {
			return "неисправность " + Quote(condition.Name)
		}
	}
	return ""
}

// facilityIssueProgramPhrase names the recovery program id of facility, or
// returns "" when facility has none.
func facilityIssueProgramPhrase(facility *domain.Facility, id string) string {
	for _, program := range facility.RecoveryPrograms {
		if program.ID == id {
			return "программа восстановления " + Quote(program.Name)
		}
	}
	return ""
}

func deviceByID(facility *domain.Facility, id string) *domain.FacilityDevice {
	if facility == nil {
		return nil
	}
	for index := range facility.Devices {
		if facility.Devices[index].ID == id {
			return &facility.Devices[index]
		}
	}
	return nil
}

// facilityFailureCodeToProto maps a facility failure code to its private
// contract value. The domain codes are the enum value names in kebab case.
func facilityFailureCodeToProto(code domain.FacilityFailureCode) privatev1.FacilityFailureCode {
	name := "FACILITY_FAILURE_CODE_" + strings.ToUpper(strings.ReplaceAll(string(code), "-", "_"))
	return privatev1.FacilityFailureCode(privatev1.FacilityFailureCode_value[name])
}

// facilityIssueToProto maps a facility issue to its private contract form.
func facilityIssueToProto(issue domain.FacilityIssue) *privatev1.FacilityIssue {
	result := &privatev1.FacilityIssue{
		Code:       facilityFailureCodeToProto(issue.Code),
		EntityKind: issue.EntityKind,
	}
	if issue.EntityID != nil {
		result.EntityId = new(*issue.EntityID)
	}
	if issue.ReferenceKind != nil {
		result.ReferenceKind = new(*issue.ReferenceKind)
	}
	if issue.ReferenceID != nil {
		result.ReferenceId = new(*issue.ReferenceID)
	}
	return result
}

// facilityValidationIssue maps a facility issue to the validation issue
// Claude reads, with the Overseer's message and the issue's entity as its
// target.
func facilityValidationIssue(issue domain.FacilityIssue, sessions ...*domain.Session) *agentv1.ValidationIssue {
	result := &agentv1.ValidationIssue{
		Code:       string(issue.Code),
		Message:    facilityIssueMessage(issue, sessions...),
		EntityKind: issue.EntityKind,
	}
	if issue.EntityID != nil {
		result.EntityId = *issue.EntityID
	}
	return result
}

// validationPath matches the leading path of a domain.ValidateSession error:
// a terminal with the child indexes down to a node, or a facility list item.
var validationPath = regexp.MustCompile(
	`^(?:terminals\[(\d+)\](?:\.(root(?:\.children\[\d+\])*))?|facility\.(devices|conditions|recoveryPrograms)\[(\d+)\])`,
)

var childIndex = regexp.MustCompile(`\[(\d+)\]`)

// sessionValidationIssue maps a domain.ValidateSession error on session to
// the validation issue Claude reads: the «ПРОВЕРИТЬ СЕССИЮ» wording, and the
// terminal, node, or facility entity the error's path names.
func sessionValidationIssue(err error, session domain.Session) *agentv1.ValidationIssue {
	issue := &agentv1.ValidationIssue{Code: string(domain.FindingKindValidation), Message: validationPrefix + err.Error()}
	match := validationPath.FindStringSubmatch(err.Error())
	switch {
	case match == nil:
	case match[1] != "":
		setValidationTerminalTarget(issue, session, match[1], match[2])
	default:
		setValidationFacilityTarget(issue, session.Facility, match[3], match[4])
	}
	return issue
}

// setValidationTerminalTarget targets issue at the terminal of session with
// the index terminalIndex and, when nodePath is not empty, at the menu node
// its child indexes lead to. An index past the session's items drops that
// part of the target: the terminal, or only the node.
func setValidationTerminalTarget(issue *agentv1.ValidationIssue, session domain.Session, terminalIndex, nodePath string) {
	index, _ := strconv.Atoi(terminalIndex)
	if index >= len(session.Terminals) {
		return
	}
	terminal := session.Terminals[index]
	issue.TerminalId = terminal.ID
	if nodePath == "" {
		return
	}
	node := &terminal.Root
	for _, step := range childIndex.FindAllStringSubmatch(nodePath, -1) {
		child, _ := strconv.Atoi(step[1])
		if child >= len(node.Children) {
			return
		}
		node = &node.Children[child]
	}
	issue.NodeId = node.ID
}

// setValidationFacilityTarget targets issue at the item with the index
// itemIndex in the facility list named list, when facility holds it.
func setValidationFacilityTarget(issue *agentv1.ValidationIssue, facility *domain.Facility, list, itemIndex string) {
	index, _ := strconv.Atoi(itemIndex)
	if facility == nil {
		return
	}
	switch list {
	case "devices":
		if index < len(facility.Devices) {
			issue.EntityKind, issue.EntityId = string(domain.FacilityEntityKindDevice), facility.Devices[index].ID
		}
	case "conditions":
		if index < len(facility.Conditions) {
			issue.EntityKind, issue.EntityId = string(domain.FacilityEntityKindCondition), facility.Conditions[index].ID
		}
	case "recoveryPrograms":
		if index < len(facility.RecoveryPrograms) {
			issue.EntityKind, issue.EntityId = string(domain.FacilityEntityKindRecoveryProgram), facility.RecoveryPrograms[index].ID
		}
	}
}

// lengthError matches a domain validation error for a value longer than its
// cap, and captures the value's path.
var lengthError = regexp.MustCompile(`^(\S+) exceeds \d+ (?:bytes|characters)$`)

// domainLimit names the domain cap a domain.ValidateSession or
// domain.ValidatePlayerConfig error reports, for LIMIT_EXCEEDED
// (contracts/agent-tools.md § Size limits). The domain reports its caps as
// text only, so the error's form tells a count from a length, and a length
// error's path names the field whose cap it is. ok is false for an error
// that is not about a cap.
func domainLimit(err error) (limit string, ok bool) {
	if err == nil {
		return "", false
	}
	text := err.Error()
	if match := lengthError.FindStringSubmatch(text); match != nil {
		return lengthLimit(match[1]), true
	}
	switch {
	case !strings.Contains(text, " exceeds "):
		return "", false
	case strings.HasPrefix(text, "terminals exceeds limit"):
		return "MaxTerminals", true
	case strings.HasPrefix(text, "roster exceeds limit"):
		return "MaxRosterEntries", true
	case strings.Contains(text, " exceeds node limit "):
		return "MaxNodes", true
	case strings.Contains(text, " exceeds depth limit "):
		return "MaxNodeDepth", true
	case strings.Contains(text, " exceeds limit "), strings.Contains(text, " exceeds facility "):
		// One list of facility items, or all of them together, is too long.
		return "facility", true
	default:
		// An entry's composed text.
		return "body", true
	}
}

// lengthLimit names the cap of the value at path, a domain validation path
// such as terminals[0].root.children[2].id, by the field it ends in.
func lengthLimit(path string) string {
	field := path[strings.LastIndex(path, ".")+1:]
	field, _, _ = strings.Cut(field, "[")
	switch {
	case field == "introText":
		return "intro"
	case field == "id" || strings.HasSuffix(field, "Id") || strings.HasSuffix(field, "Ids"):
		return "id"
	case field == "name" || strings.HasSuffix(field, "Name") || field == "customKind" || field == "customCategory",
		strings.Contains(path, "NameVariants["):
		return "name"
	default:
		return "body"
	}
}

// limitMessages are the Russian names of the domain caps.
var limitMessages = map[string]string{
	"MaxTerminals":     fmt.Sprintf("в сессии может быть не больше %d терминалов", domain.MaxTerminals),
	"MaxNodes":         fmt.Sprintf("в терминале может быть не больше %d пунктов меню", domain.MaxNodes),
	"MaxNodeDepth":     fmt.Sprintf("меню может быть не глубже %d уровней", domain.MaxNodeDepth),
	"MaxRosterEntries": fmt.Sprintf("в player-config может быть не больше %d персонажей", domain.MaxRosterEntries),
	"intro":            "текст приветствия слишком длинный",
	"id":               "идентификатор слишком длинный",
	"name":             "название слишком длинное",
	"facility":         "в объекте слишком много элементов",
	"body":             "текст слишком длинный",
}
