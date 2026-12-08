package runcard

import (
	"fmt"
	"slices"
	"strings"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

// Input is what one run card shows: the session and the size of its player
// configuration's roster, generated into Russian sections, and the header
// and notes Claude supplies, kept verbatim.
type Input struct {
	// Session is the canonical session the card describes.
	Session domain.Session
	// Characters is the number of characters in the linked player
	// configuration.
	Characters int
	// Header precedes the generated part verbatim, for example the YAML front
	// matter a campaign requires.
	Header string
	// Notes follow the generated part verbatim, in order.
	Notes []Note
}

// Note is one section of the GM's notes.
type Note struct {
	// Title heads the note as «## Title»; an empty title adds no heading.
	Title string
	// Markdown is the note's body.
	Markdown string
}

// Render returns the run card of input (contracts/run-card.md). It walks the
// session in its authored order and reads no clock, map order, or file, so
// the same input always yields the same bytes. Generated text escapes the
// Markdown emphasis characters of display names; the header and notes are
// written exactly as given.
func Render(input Input) []byte {
	card := newCard(input.Session)
	var b strings.Builder
	if input.Header != "" {
		writeBlock(&b, input.Header)
		b.WriteString("\n")
	}
	card.writeTitle(&b, input.Characters)
	card.writeTerminals(&b)
	card.writeFacility(&b)
	b.WriteString("## Запасной вариант без приложения или сети\n\n")
	b.WriteString("- Зачитать записи вслух по этой карточке; решения мастера применять вручную по разделу «Команды».\n")
	for _, note := range input.Notes {
		b.WriteString("\n")
		if note.Title != "" {
			b.WriteString("## " + note.Title + "\n\n")
		}
		writeBlock(&b, note.Markdown)
	}
	return []byte(b.String())
}

// writeBlock writes text verbatim and ends it with a newline when it has
// none.
func writeBlock(b *strings.Builder, text string) {
	b.WriteString(text)
	if !strings.HasSuffix(text, "\n") {
		b.WriteString("\n")
	}
}

// recoveryProgramLabel precedes the name of a recovery program.
const recoveryProgramLabel = "программа "

// card holds the session and the lookups its sections share.
type card struct {
	session  domain.Session
	facility domain.Facility
	// incoming lists, per terminal, the authored transitions that lead to it.
	incoming map[string][]route
}

// route is one authored terminal transition.
type route struct {
	source  domain.Terminal
	command domain.ContentNode
}

func newCard(session domain.Session) card {
	c := card{session: session, incoming: make(map[string][]route)}
	if session.Facility != nil {
		c.facility = *session.Facility
	}
	for _, terminal := range session.Terminals {
		walkCommands(terminal.Root, func(command domain.ContentNode) {
			if transition := command.TerminalTransition; transition != nil {
				c.incoming[transition.TargetTerminalID] = append(c.incoming[transition.TargetTerminalID], route{source: terminal, command: command})
			}
		})
	}
	return c
}

// walkCommands calls visit for every command under node, in menu order.
func walkCommands(node domain.ContentNode, visit func(domain.ContentNode)) {
	if node.Type == domain.NodeCommand {
		visit(node)
	}
	for _, child := range node.Children {
		walkCommands(child, visit)
	}
}

func (c card) writeTitle(b *strings.Builder, characterCount int) {
	b.WriteString("# Карточка показа: " + inline(c.session.Name) + "\n\n")
	b.WriteString("> Только для мастера. Не показывайте игрокам.\n\n")
	b.WriteString("## Запуск\n\n")
	link := "не связан"
	if c.session.PlayerConfig != "" {
		link = code(c.session.PlayerConfig)
	}
	b.WriteString("- Player-config: " + link + " — " + characters(characterCount) + "\n")
	b.WriteString("- Трансляция: «Начать трансляцию», затем «Сделать активным» для стартового терминала\n")
	b.WriteString("- Адрес для игроков: локальный адрес из верхней панели Overseer\n")
	b.WriteString("- Управляющий: первый подключившийся игрок с персонажем; передача — «СДЕЛАТЬ УПРАВЛЯЮЩИМ»\n\n")
}

func (c card) writeTerminals(b *strings.Builder) {
	b.WriteString("## Терминалы\n\n")
	if len(c.session.Terminals) == 0 {
		b.WriteString("Терминалов нет.\n\n")
	}
	for _, terminal := range c.session.Terminals {
		group := "группа не задана"
		if snapshot, ok := domain.TerminalGroupFor(c.session, terminal.ID); ok {
			group = "группа «" + inline(snapshot.Name) + "»"
		}
		fmt.Fprintf(b, "### %s (%s) — %s, взлом %d\n\n", inline(terminal.Name), code(terminal.ID), group, terminal.HackLevel)
		b.WriteString("- Как попасть: " + c.arrival(terminal.ID) + "\n")

		var decisions, routes []string
		walkCommands(terminal.Root, func(command domain.ContentNode) {
			decisions = append(decisions, c.decision(terminal, command))
			if transition := command.TerminalTransition; transition != nil {
				target := quote(c.terminalName(transition.TargetTerminalID))
				routes = append(routes, quote(command.Name)+" → "+target+"; возврат: «НАЗАД» в корне меню "+target)
			}
		})
		writeList(b, "Команды, требующие решения мастера", decisions)
		writeList(b, "Переходы", routes)
		b.WriteString("\n")
	}
}

// arrival says how players reach terminalID: the GM can activate any
// terminal, and the authored transitions that lead to it take players there
// too.
func (c card) arrival(terminalID string) string {
	ways := []string{"активирует мастер"}
	for _, route := range c.incoming[terminalID] {
		ways = append(ways, "переход из „"+inline(route.source.Name)+"“ командой „"+inline(route.command.Name)+"“")
	}
	return strings.Join(ways, "; ")
}

// ordinaryConfirmationText is the request an ordinary command shows the GM,
// as the coordinator words it (internal/control commandConfirmationText).
const ordinaryConfirmationText = "Выполнить команду?"

// decision describes one command that waits for the GM: what the players'
// request shows and every effect of its approval. Every command waits, an
// ordinary one too, whose approval only shows its output.
func (c card) decision(terminal domain.Terminal, command domain.ContentNode) string {
	line := named(command.Name, command.ID) + " — запрос: "
	if command.StateChange == nil && command.TerminalTransition == nil {
		return line + quote(ordinaryConfirmationText) + "; после одобрения: ничего, кроме вывода команды"
	}
	var effects []string
	if change := command.StateChange; change != nil {
		line += quote(change.ConfirmationText)
		if change.CompletedName != "" {
			effects = append(effects, "пункт станет "+quote(change.CompletedName))
		}
		if content := change.EntryContentChange; content != nil {
			effects = append(effects, c.entryChange(terminal, *content))
		}
		if action := change.FacilityAction; action != nil {
			effects = append(effects, c.facilityAction(*action)...)
		}
	}
	if transition := command.TerminalTransition; transition != nil {
		target := c.terminalName(transition.TargetTerminalID)
		line += "переход на терминал " + quote(target)
		effects = append(effects, "игроки перейдут на терминал "+named(target, transition.TargetTerminalID))
	}
	if len(effects) == 0 {
		effects = append(effects, "ничего не меняется")
	}
	return line + "; после одобрения: " + strings.Join(effects, "; ")
}

func (c card) entryChange(terminal domain.Terminal, content domain.EntryContentChange) string {
	if entry, ok := entryWithBlock(terminal.Root, content.BlockID); ok {
		return "запись " + quote(entry.Name) + ": текст станет " + quote(content.CompletedText)
	}
	return "блок " + code(content.BlockID) + ": текст станет " + quote(content.CompletedText)
}

// entryWithBlock returns the entry under node that holds block blockID.
func entryWithBlock(node domain.ContentNode, blockID string) (domain.ContentNode, bool) {
	if node.Type == domain.NodeEntry {
		for _, block := range node.Blocks {
			if block.ID == blockID {
				return node, true
			}
		}
	}
	for _, child := range node.Children {
		if entry, ok := entryWithBlock(child, blockID); ok {
			return entry, true
		}
	}
	return domain.ContentNode{}, false
}

// facilityAction describes the device transitions a command's approval runs,
// directly or through a recovery program, with the faults they set or clear.
func (c card) facilityAction(action domain.FacilityActionConfig) []string {
	var effects []string
	if action.Transitions != nil {
		for _, request := range action.Transitions.Transitions {
			effects = append(effects, c.transitionEffects(request)...)
		}
	}
	if id := action.RecoveryProgramID; id != nil {
		program, ok := c.program(*id)
		if !ok {
			return append(effects, recoveryProgramLabel+code(*id))
		}
		var steps []string
		for _, request := range program.Transitions {
			steps = append(steps, c.transitionEffects(request)...)
		}
		effects = append(effects, recoveryProgramLabel+named(program.Name, program.ID)+": "+strings.Join(steps, ", "))
	}
	return effects
}

// transitionEffects describes one device transition and the faults it sets
// or clears.
func (c card) transitionEffects(request domain.FacilityTransitionRequest) []string {
	device, ok := c.device(request.DeviceID)
	if !ok {
		return []string{"устройство " + code(request.DeviceID) + ": переход " + code(request.TransitionID)}
	}
	transition, ok := transitionOf(device, request.TransitionID)
	if !ok {
		return []string{quote(device.Name) + ": переход " + code(request.TransitionID)}
	}
	effects := []string{quote(device.Name) + ": " + quote(stateName(device, transition.SourceStateID)) + " → " +
		quote(stateName(device, transition.DestinationStateID)) + " (" + code(transition.ID) + ")"}
	for _, effect := range transition.ConditionEffects {
		change := "снимется"
		if effect.Active {
			change = "возникнет"
		}
		effects = append(effects, "неисправность "+quote(c.conditionName(effect.ConditionID))+" "+change)
	}
	return effects
}

func (c card) writeFacility(b *strings.Builder) {
	b.WriteString("## Объект\n\n")
	if len(c.facility.Devices) == 0 {
		b.WriteString("Устройств нет.\n\n")
	}
	for _, device := range c.facility.Devices {
		fmt.Fprintf(b, "### %s (%s) — %s\n\n", inline(device.Name), code(device.ID), kindName(device))
		states := make([]string, 0, len(device.States))
		for _, state := range device.States {
			states = append(states, named(state.Name, state.ID))
		}
		b.WriteString("- Состояния: " + strings.Join(states, ", ") + ", начальное — " + quote(stateName(device, device.InitialStateID)) + "\n")
		transitions := make([]string, 0, len(device.Transitions))
		for _, transition := range device.Transitions {
			transitions = append(transitions, c.deviceTransition(device, transition))
		}
		writeList(b, "Переходы", transitions)
		b.WriteString("\n")
	}
	b.WriteString("### Неисправности\n\n")
	if len(c.facility.Conditions) == 0 {
		b.WriteString("Неисправностей нет.\n\n")
		return
	}
	for _, condition := range c.facility.Conditions {
		b.WriteString("- " + c.fault(condition) + "\n")
	}
	b.WriteString("\n")
}

// deviceTransition describes one transition: its states, its preconditions,
// and what runs it.
func (c card) deviceTransition(device domain.FacilityDevice, transition domain.FacilityDeviceTransition) string {
	conditions := make([]string, 0, len(transition.Preconditions))
	for _, precondition := range transition.Preconditions {
		conditions = append(conditions, c.stateEquality(precondition))
	}
	runners := c.runners(device.ID, transition.ID)
	return named(transition.Name, transition.ID) + ": " + quote(stateName(device, transition.SourceStateID)) + " → " +
		quote(stateName(device, transition.DestinationStateID)) + "; условия: " + joinOr(conditions, "нет") +
		"; запускают: " + joinOr(runners, "только мастер вручную")
}

func (c card) stateEquality(equality domain.FacilityStateEquality) string {
	device, ok := c.device(equality.DeviceID)
	if !ok {
		return code(equality.DeviceID) + " — " + code(equality.StateID)
	}
	return quote(device.Name) + " — " + quote(stateName(device, equality.StateID))
}

// runners lists the commands, recovery programs, and fault recoveries that
// run the transition transitionID of device deviceID.
func (c card) runners(deviceID, transitionID string) []string {
	runs := func(request domain.FacilityTransitionRequest) bool {
		return request.DeviceID == deviceID && request.TransitionID == transitionID
	}
	runners := c.commandRunners(runs)
	for _, program := range c.facility.RecoveryPrograms {
		if slices.ContainsFunc(program.Transitions, runs) {
			runners = append(runners, recoveryProgramLabel+named(program.Name, program.ID))
		}
	}
	for _, condition := range c.facility.Conditions {
		if slices.ContainsFunc(condition.Recovery, recoveryRuns(runs)) {
			runners = append(runners, "восстановление "+quote(condition.Name))
		}
	}
	return runners
}

// commandRunners lists, terminal by terminal, the commands whose facility
// action runs a transition that runs matches.
func (c card) commandRunners(runs func(domain.FacilityTransitionRequest) bool) []string {
	programs := make(map[string]domain.RecoveryProgram, len(c.facility.RecoveryPrograms))
	for _, program := range c.facility.RecoveryPrograms {
		programs[program.ID] = program
	}
	var runners []string
	for _, terminal := range c.session.Terminals {
		walkCommands(terminal.Root, func(command domain.ContentNode) {
			if runner, ok := commandRunner(terminal.Name, command, programs, runs); ok {
				runners = append(runners, runner)
			}
		})
	}
	return runners
}

// commandRunner describes command of the terminal terminalName when its
// facility action runs a transition that runs matches, directly or through
// one of programs.
func commandRunner(
	terminalName string,
	command domain.ContentNode,
	programs map[string]domain.RecoveryProgram,
	runs func(domain.FacilityTransitionRequest) bool,
) (string, bool) {
	if command.StateChange == nil || command.StateChange.FacilityAction == nil {
		return "", false
	}
	action := command.StateChange.FacilityAction
	runner := "команда " + quote(command.Name) + " на " + quote(terminalName)
	switch {
	case action.Transitions != nil && slices.ContainsFunc(action.Transitions.Transitions, runs):
		return runner, true
	case action.RecoveryProgramID != nil:
		// A command that runs a recovery program runs its transitions too
		// (FR-043).
		if program, ok := programs[*action.RecoveryProgramID]; ok && slices.ContainsFunc(program.Transitions, runs) {
			return runner + " (программа " + quote(program.Name) + ")", true
		}
	}
	return "", false
}

// recoveryRuns returns the predicate that tells whether a fault recovery runs
// a transition that runs matches.
func recoveryRuns(runs func(domain.FacilityTransitionRequest) bool) func(domain.DiagnosticRecoveryReference) bool {
	return func(recovery domain.DiagnosticRecoveryReference) bool {
		return recovery.Transition != nil && runs(*recovery.Transition)
	}
}

// fault describes one diagnostic condition: what it blocks and how it
// clears. A condition that blocks players and has no recovery path that
// exists is a dead end, the UNRECOVERABLE_BLOCK of the session check.
func (c card) fault(condition domain.DiagnosticCondition) string {
	var capabilities, paths []string
	for _, effect := range condition.Effects {
		if block := effect.CapabilityBlock; block != nil {
			capabilities = append(capabilities, capabilityName(block.Capability))
		}
		if path := effect.DiagnosticPath; path != nil {
			paths = append(paths, "показывает пункт "+quote(c.nodeName(path.TerminalID, path.NodeID))+" на "+quote(c.terminalName(path.TerminalID)))
		}
	}
	fields := []string{"ничего не блокирует"}
	if len(capabilities) > 0 {
		fields[0] = "блокирует " + strings.Join(capabilities, ", ") + c.faultScope(condition)
	}
	fields = append(fields, paths...)

	var recoveries []string
	for _, recovery := range condition.Recovery {
		if path, ok := c.recoveryPath(recovery); ok {
			recoveries = append(recoveries, path)
		}
	}
	switch {
	case len(recoveries) > 0:
		fields = append(fields, "восстановление: "+strings.Join(recoveries, ", "))
	case len(capabilities) > 0:
		fields = append(fields, "восстановление: нет — тупик")
	default:
		fields = append(fields, "восстановление: нет")
	}
	return named(condition.Name, condition.ID) + ": " + strings.Join(fields, "; ")
}

// faultScope names where a condition's blocks apply, as the coordinator
// applies them: on its own terminal, or on every terminal whose content
// refers to its device (see domain.ContentReferencesDevice).
func (c card) faultScope(condition domain.DiagnosticCondition) string {
	switch {
	case condition.Terminal != nil:
		return " на терминале " + quote(c.terminalName(condition.Terminal.TerminalID))
	case condition.Device != nil:
		name := condition.Device.DeviceID
		if device, ok := c.device(condition.Device.DeviceID); ok {
			name = device.Name
		}
		var terminals []string
		for _, terminal := range c.session.Terminals {
			if domain.ContentReferencesDevice(terminal.Root, &c.facility, condition.Device.DeviceID) {
				terminals = append(terminals, quote(terminal.Name))
			}
		}
		related := " связано с устройством " + quote(name)
		switch len(terminals) {
		case 0:
			return " ни на одном терминале: ни одно меню не" + related
		case 1:
			return " на терминале " + terminals[0] + " (его меню" + related + ")"
		default:
			return " на терминалах " + strings.Join(terminals, ", ") + " (их меню" + related + ")"
		}
	}
	return ""
}

// recoveryPath describes a recovery reference that resolves, as the session
// check resolves it. ok is false for one that names nothing that exists.
func (c card) recoveryPath(recovery domain.DiagnosticRecoveryReference) (string, bool) {
	switch {
	case recovery.Transition != nil:
		device, ok := c.device(recovery.Transition.DeviceID)
		if !ok {
			return "", false
		}
		transition, ok := transitionOf(device, recovery.Transition.TransitionID)
		if !ok {
			return "", false
		}
		return "переход " + named(transition.Name, transition.ID) + " устройства " + quote(device.Name), true
	case recovery.RecoveryProgramID != nil:
		program, ok := c.program(*recovery.RecoveryProgramID)
		if !ok {
			return "", false
		}
		return recoveryProgramLabel + named(program.Name, program.ID), true
	case recovery.PrivateOverseerAction != nil && *recovery.PrivateOverseerAction:
		return "вручную мастером в Overseer", true
	default:
		return "", false
	}
}

func (c card) terminalName(id string) string {
	for _, terminal := range c.session.Terminals {
		if terminal.ID == id {
			return terminal.Name
		}
	}
	return id
}

func (c card) nodeName(terminalID, nodeID string) string {
	for _, terminal := range c.session.Terminals {
		if terminal.ID != terminalID {
			continue
		}
		if node, ok := findNode(terminal.Root, nodeID); ok {
			return node.Name
		}
	}
	return nodeID
}

func findNode(node domain.ContentNode, id string) (domain.ContentNode, bool) {
	if node.ID == id {
		return node, true
	}
	for _, child := range node.Children {
		if found, ok := findNode(child, id); ok {
			return found, true
		}
	}
	return domain.ContentNode{}, false
}

func (c card) device(id string) (domain.FacilityDevice, bool) {
	for _, device := range c.facility.Devices {
		if device.ID == id {
			return device, true
		}
	}
	return domain.FacilityDevice{}, false
}

func (c card) program(id string) (domain.RecoveryProgram, bool) {
	for _, program := range c.facility.RecoveryPrograms {
		if program.ID == id {
			return program, true
		}
	}
	return domain.RecoveryProgram{}, false
}

func (c card) conditionName(id string) string {
	for _, condition := range c.facility.Conditions {
		if condition.ID == id {
			return condition.Name
		}
	}
	return id
}

func transitionOf(device domain.FacilityDevice, id string) (domain.FacilityDeviceTransition, bool) {
	for _, transition := range device.Transitions {
		if transition.ID == id {
			return transition, true
		}
	}
	return domain.FacilityDeviceTransition{}, false
}

func stateName(device domain.FacilityDevice, id string) string {
	for _, state := range device.States {
		if state.ID == id {
			return state.Name
		}
	}
	return id
}

// kindNames are the Overseer's device kinds («ТИП»), in lower case.
var kindNames = map[domain.FacilityDeviceKind]string{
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

func kindName(device domain.FacilityDevice) string {
	if name, ok := kindNames[device.Kind]; ok {
		return name
	}
	if device.Kind == domain.FacilityDeviceKindCustom && device.CustomKind != "" {
		return inline(device.CustomKind)
	}
	return "другой"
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

func capabilityName(capability domain.FacilityCapability) string {
	if name, ok := capabilityNames[capability]; ok {
		return name
	}
	return code(string(capability))
}

// writeList writes label with its items as a nested list, or with «нет»
// when there are none.
func writeList(b *strings.Builder, label string, items []string) {
	if len(items) == 0 {
		b.WriteString("- " + label + ": нет\n")
		return
	}
	b.WriteString("- " + label + ":\n")
	for _, item := range items {
		b.WriteString("  - " + item + "\n")
	}
}

func joinOr(items []string, none string) string {
	if len(items) == 0 {
		return none
	}
	return strings.Join(items, ", ")
}

// characters names a number of characters with the Russian plural form.
func characters(count int) string {
	form := "персонажей"
	switch tens, ones := count%100, count%10; {
	case tens >= 11 && tens <= 14:
	case ones == 1:
		form = "персонаж"
	case ones >= 2 && ones <= 4:
		form = "персонажа"
	}
	return fmt.Sprintf("%d %s", count, form)
}

// named is a display name in Russian quotes with its identifier.
func named(name, id string) string {
	return quote(name) + " (" + code(id) + ")"
}

func quote(text string) string {
	return "«" + inline(text) + "»"
}

// emphasis escapes the characters that would start Markdown emphasis or a
// code span inside generated text, and the backslash that escapes them.
var emphasis = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `_`, `\_`, "`", "\\`", `~`, `\~`)

// inline makes text safe inside one generated line: it escapes emphasis and
// folds line breaks into spaces, so authored text never breaks the card's
// structure.
func inline(text string) string {
	text = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(text)
	return emphasis.Replace(text)
}

// code returns text as a Markdown code span. A fence longer than any run of
// backticks in text keeps the span closed.
func code(text string) string {
	text = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(text)
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", longest+1)
	if longest == 0 {
		return fence + text + fence
	}
	return fence + " " + text + " " + fence
}
