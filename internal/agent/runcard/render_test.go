package runcard

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

var update = flag.Bool("update", false, "rewrite the golden run cards in testdata")

// demoSession is sessions/demo.json, the zero-problem baseline.
func demoSession(t *testing.T) domain.Session {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "sessions", "demo.json"))
	require.NoError(t, err)
	session, err := domain.DecodeSession(raw)
	require.NoError(t, err)
	return session
}

// demoPlayers is sessions/demo-players.json, which the demo session links.
func demoPlayers(t *testing.T) domain.PlayerConfig {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "sessions", "demo-players.json"))
	require.NoError(t, err)
	config, err := domain.DecodePlayerConfig(raw)
	require.NoError(t, err)
	return config
}

// unrecoverableSession is the demo session with a fault that blocks the
// commands of the ATLAS-76 relay terminal and has no way to clear it
// (quickstart J6 step 2).
func unrecoverableSession(t *testing.T) domain.Session {
	t.Helper()
	session := demoSession(t)
	session.Facility.Conditions = append(session.Facility.Conditions, domain.DiagnosticCondition{
		ID: "relay-lockdown", Name: "Блокировка ретранслятора", Category: domain.DiagnosticConditionCategoryAuthorizationCorrupted,
		Terminal: &domain.DiagnosticTerminalScope{TerminalID: "t_demo_hack_4"}, InitialActive: true, CurrentActive: true,
		Effects: []domain.DiagnosticEffect{
			{CapabilityBlock: &domain.CapabilityBlockEffect{Capability: domain.FacilityCapabilityExecuteCommand}},
		},
	})
	require.NoError(t, domain.ValidateSession(session), "the seeded session is one the Overseer accepts")
	return session
}

// goldenInputs are the run cards kept in testdata.
func goldenInputs(t *testing.T) map[string]Input {
	t.Helper()
	players := len(demoPlayers(t).Roster)
	return map[string]Input{
		"demo": {
			Session:    demoSession(t),
			Characters: players,
			Header:     "---\ncampaign: Убежище 76\nsession: 7\ntags: [terminal, *handout*]\n---",
			Notes: []Note{
				{Title: "Последствия в мире", Markdown: "- Если гермодверь откроется, **рейдеры** узнают об убежище.\n- Тревога слышна в атриуме."},
				{Markdown: "_Секрет мастера:_ реактор на грани."},
			},
		},
		"unrecoverable": {
			Session:    unrecoverableSession(t),
			Characters: players,
		},
	}
}

func TestRenderMatchesTheGoldens(t *testing.T) {
	for name, input := range goldenInputs(t) {
		t.Run(name, func(t *testing.T) {
			got := Render(input)
			golden := filepath.Join("testdata", name+".md")
			if *update {
				require.NoError(t, os.WriteFile(golden, got, 0o600))
			}
			want, err := os.ReadFile(golden)
			require.NoError(t, err, "run go test ./internal/agent/runcard -update to create the golden")
			assert.Equal(t, string(want), string(got))
		})
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	for name, input := range goldenInputs(t) {
		t.Run(name, func(t *testing.T) {
			first := Render(input)
			encoded, err := domain.EncodeSession(input.Session)
			require.NoError(t, err)
			reopened, err := domain.DecodeSession(encoded)
			require.NoError(t, err)
			input.Session = reopened
			for range 5 {
				assert.Equal(t, string(first), string(Render(input)), "the same session always gives the same bytes")
			}
		})
	}
}

// cardSection returns the lines of card from the heading line that starts
// with heading up to, but not including, the next heading of the same or a
// higher level.
func cardSection(t *testing.T, card, heading string) string {
	t.Helper()
	lines := strings.Split(card, "\n")
	start := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, heading) })
	require.GreaterOrEqual(t, start, 0, "the card has no heading %q", heading)
	level := strings.Index(heading, " ")
	end := len(lines)
	for index := start + 1; index < len(lines); index++ {
		hashes := strings.Index(lines[index], " ")
		if strings.HasPrefix(lines[index], "#") && hashes > 0 && hashes <= level && strings.Trim(lines[index][:hashes], "#") == "" {
			end = index
			break
		}
	}
	return strings.Join(lines[start:end], "\n")
}

// listAfter returns the nested list lines that follow the line starting with
// label inside section.
func listAfter(t *testing.T, section, label string) string {
	t.Helper()
	lines := strings.Split(section, "\n")
	start := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, label) })
	require.GreaterOrEqual(t, start, 0, "no %q in\n%s", label, section)
	var items []string
	for _, line := range lines[start+1:] {
		if !strings.HasPrefix(line, "  ") {
			break
		}
		items = append(items, line)
	}
	return strings.Join(items, "\n")
}

// TestRenderCoversEveryDecisionTransitionAndFault measures SC-005: the card
// lists 100% of the session's decision commands, terminal transitions,
// device transitions, and faults, each in its own section. Every command
// waits for the GM's decision in play, an ordinary one too: the coordinator
// holds it as a pending command execution until the GM approves it.
func TestRenderCoversEveryDecisionTransitionAndFault(t *testing.T) {
	for name, input := range goldenInputs(t) {
		t.Run(name, func(t *testing.T) {
			card := string(Render(input))
			session := input.Session
			terminals := cardSection(t, card, "## Терминалы")
			var counts cardCommandCounts
			for _, terminal := range session.Terminals {
				assertCardListsTerminalCommands(t, session, terminals, terminal, &counts)
			}
			assert.Positive(t, counts.decisions)
			assert.Positive(t, counts.ordinary)
			assert.Positive(t, counts.transitions)

			assertCardListsFacility(t, card, session)
		})
	}
}

// cardCommandCounts counts the commands a run card lists: every decision
// command, the ordinary ones among them, and those with a terminal
// transition.
type cardCommandCounts struct {
	decisions, ordinary, transitions int
}

// assertCardListsTerminalCommands checks that the section of terminal among
// terminals, the card's terminal sections, lists exactly the terminal's
// commands, each with its request and effects, and its terminal transitions,
// and adds them to counts.
func assertCardListsTerminalCommands(t *testing.T, session domain.Session, terminals string, terminal domain.Terminal, counts *cardCommandCounts) {
	t.Helper()
	section := cardSection(t, terminals, "### "+inline(terminal.Name)+" ("+code(terminal.ID)+")")
	commands := listAfter(t, section, "- Команды, требующие решения мастера:")
	routes := listAfter(t, section, "- Переходы:")
	listed := 0
	walkCommands(terminal.Root, func(command domain.ContentNode) {
		counts.decisions++
		listed++
		line := lineWith(t, commands, "  - "+named(command.Name, command.ID))
		if command.StateChange == nil && command.TerminalTransition == nil {
			counts.ordinary++
			assert.Equal(t, "  - "+named(command.Name, command.ID)+
				" — запрос: «Выполнить команду?»; после одобрения: ничего, кроме вывода команды", line)
			return
		}
		if command.StateChange != nil {
			assertCardStateChangeLine(t, line, command)
		}
		if transition := command.TerminalTransition; transition != nil {
			counts.transitions++
			target := terminalNamed(session, transition.TargetTerminalID)
			lineWith(t, routes, "  - «"+inline(command.Name)+"» → «"+inline(target)+"»; возврат: ")
		}
	})
	assert.Len(t, slices.DeleteFunc(strings.Split(commands, "\n"), func(line string) bool {
		return !strings.HasPrefix(line, "  - ")
	}), listed, "%s lists exactly its commands", terminal.ID)
}

// assertCardStateChangeLine checks that line, the card's line of command,
// quotes the confirmation of its state change and names every transition and
// the recovery program of its facility action.
func assertCardStateChangeLine(t *testing.T, line string, command domain.ContentNode) {
	t.Helper()
	change := command.StateChange
	assert.Contains(t, line, "запрос: «"+inline(change.ConfirmationText)+"»")
	if action := change.FacilityAction; action != nil && action.Transitions != nil {
		for _, request := range action.Transitions.Transitions {
			assert.Contains(t, line, code(request.TransitionID), "every effect of %s", command.ID)
		}
	}
	if action := change.FacilityAction; action != nil && action.RecoveryProgramID != nil {
		assert.Contains(t, line, code(*action.RecoveryProgramID))
	}
}

// assertCardListsFacility checks that the card's facility section lists every
// device transition and every fault of session.
func assertCardListsFacility(t *testing.T, card string, session domain.Session) {
	t.Helper()
	facility := cardSection(t, card, "## Объект")
	for _, device := range session.Facility.Devices {
		section := cardSection(t, facility, "### "+inline(device.Name)+" ("+code(device.ID)+")")
		for _, transition := range device.Transitions {
			lineWith(t, listAfter(t, section, "- Переходы:"), "  - "+named(transition.Name, transition.ID)+": ")
		}
	}
	faults := cardSection(t, facility, "### Неисправности")
	for _, condition := range session.Facility.Conditions {
		lineWith(t, faults, "- "+named(condition.Name, condition.ID)+": ")
	}
}

// lineWith returns the one line of text that starts with prefix.
func lineWith(t *testing.T, text, prefix string) string {
	t.Helper()
	var found []string
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			found = append(found, line)
		}
	}
	require.Len(t, found, 1, "want one line starting with %q in\n%s", prefix, text)
	return found[0]
}

func terminalNamed(session domain.Session, id string) string {
	for _, terminal := range session.Terminals {
		if terminal.ID == id {
			return terminal.Name
		}
	}
	return id
}

// TestRenderMarksExactlyTheUnrecoverableBlocksAsDeadEnds checks the card
// against check_session: a fault is «нет — тупик» exactly when the session
// check reports it as UNRECOVERABLE_BLOCK.
func TestRenderMarksExactlyTheUnrecoverableBlocksAsDeadEnds(t *testing.T) {
	players := demoPlayers(t)
	for name, input := range goldenInputs(t) {
		t.Run(name, func(t *testing.T) {
			card := string(Render(input))
			var unrecoverable []string
			for _, finding := range domain.CheckSession(input.Session, &players, true) {
				if finding.Kind == domain.FindingKindUnrecoverableBlock {
					unrecoverable = append(unrecoverable, finding.ConditionID)
				}
			}
			faults := cardSection(t, cardSection(t, card, "## Объект"), "### Неисправности")
			var marked []string
			for _, condition := range input.Session.Facility.Conditions {
				line := lineWith(t, faults, "- "+named(condition.Name, condition.ID)+": ")
				if strings.HasSuffix(line, "восстановление: нет — тупик") {
					marked = append(marked, condition.ID)
				}
			}
			assert.Equal(t, unrecoverable, marked)
		})
	}
	assert.NotContains(t, string(Render(goldenInputs(t)["demo"])), "тупик", "the demo has no dead end")
	assert.Contains(t, string(Render(goldenInputs(t)["unrecoverable"])),
		"- «Блокировка ретранслятора» (`relay-lockdown`): блокирует выполнение команд на терминале «Терминал ретранслятора — станция АТЛАС-76»; восстановление: нет — тупик")
}

// T217 (FR-043): a device fault's line names the terminals the coordinator
// applies its blocks to, those whose content refers to the device, a command
// that runs a recovery program on it included, and says so when none does.
func TestRenderNamesTheTerminalsADeviceFaultBlocks(t *testing.T) {
	program := "pump-recovery"
	twoStates := []domain.FacilityDeviceState{{ID: "off", Name: "Выключен"}, {ID: "on", Name: "Работает"}}
	blocks := func(capability domain.FacilityCapability) []domain.DiagnosticEffect {
		return []domain.DiagnosticEffect{{CapabilityBlock: &domain.CapabilityBlockEffect{Capability: capability}}}
	}
	session := domain.Session{
		Terminals: []domain.Terminal{
			{ID: "t-pumps", Name: "Насосная", Root: domain.ContentNode{
				ID: "root", Type: domain.NodeFolder, Name: "root", Children: []domain.ContentNode{{
					ID: "cmd-restart", Type: domain.NodeCommand, Name: "Перезапуск",
					StateChange: &domain.StateChangeConfig{
						CompletedName:  "Перезапущено",
						FacilityAction: &domain.FacilityActionConfig{RecoveryProgramID: &program},
					},
				}},
			}},
			{ID: "t-store", Name: "Склад", Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "root"}},
		},
		Facility: &domain.Facility{
			Devices: []domain.FacilityDevice{
				{
					ID: "pump", Name: "Насос", InitialStateID: "off", CurrentStateID: "off", States: twoStates,
					Transitions: []domain.FacilityDeviceTransition{{ID: "start", Name: "Пуск", SourceStateID: "off", DestinationStateID: "on"}},
				},
				{ID: "valve", Name: "Клапан", InitialStateID: "off", CurrentStateID: "off", States: twoStates},
			},
			RecoveryPrograms: []domain.RecoveryProgram{{
				ID: program, Name: "НАСОС", Transitions: []domain.FacilityTransitionRequest{{DeviceID: "pump", TransitionID: "start"}},
			}},
			Conditions: []domain.DiagnosticCondition{
				{
					ID: "pump-dry", Name: "Сухой ход", Device: &domain.DiagnosticDeviceScope{DeviceID: "pump"},
					Effects: blocks(domain.FacilityCapabilityExecuteCommand),
				},
				{
					ID: "valve-stuck", Name: "Заклинило", Device: &domain.DiagnosticDeviceScope{DeviceID: "valve"},
					Effects: blocks(domain.FacilityCapabilityExecuteCommand),
				},
			},
		},
	}

	card := string(Render(Input{Session: session}))

	assert.Contains(t, card, "- «Сухой ход» (`pump-dry`): блокирует выполнение команд на терминале «Насосная» (его меню связано с устройством «Насос»);")
	assert.Contains(t, card, "- «Заклинило» (`valve-stuck`): блокирует выполнение команд ни на одном терминале: ни одно меню не связано с устройством «Клапан»;")
}

func TestRenderKeepsTheHeaderAndNotesVerbatimAndInOrder(t *testing.T) {
	input := goldenInputs(t)["demo"]
	card := string(Render(input))

	assert.True(t, strings.HasPrefix(card, input.Header+"\n\n# Карточка показа: "), "the header comes first, verbatim")
	first := strings.Index(card, "## Последствия в мире\n\n"+input.Notes[0].Markdown+"\n")
	second := strings.Index(card, "\n"+input.Notes[1].Markdown+"\n")
	fallback := strings.Index(card, "## Запасной вариант без приложения или сети")
	assert.Positive(t, fallback)
	assert.Greater(t, first, fallback, "notes follow the generated part")
	assert.Greater(t, second, first, "notes keep their order")
	assert.True(t, strings.HasSuffix(card, input.Notes[1].Markdown+"\n"))
}

func TestRenderEscapesGeneratedNames(t *testing.T) {
	session := domain.Session{
		Version: 1, Name: "Склад *А*",
		Terminals: []domain.Terminal{{
			ID: "t`1", Name: "Пульт_главный", Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{{
				ID: "go", Type: domain.NodeCommand, Name: "Открыть ~шлюз~",
				StateChange: &domain.StateChangeConfig{CompletedName: "Шлюз\nоткрыт", ConfirmationText: "Точно\\открыть?"},
			}}},
		}},
	}

	card := string(Render(Input{Session: session, Characters: 1, Header: "*как есть*", Notes: []Note{{Title: "_как есть_", Markdown: "**как есть**"}}}))

	assert.Contains(t, card, "# Карточка показа: Склад \\*А\\*\n")
	assert.Contains(t, card, "### Пульт\\_главный (`` t`1 ``) — группа не задана, взлом 0\n")
	assert.Contains(t, card, "  - «Открыть \\~шлюз\\~» (`go`) — запрос: «Точно\\\\открыть?»; после одобрения: пункт станет «Шлюз открыт»\n")
	assert.True(t, strings.HasPrefix(card, "*как есть*\n\n"))
	assert.True(t, strings.HasSuffix(card, "## _как есть_\n\n**как есть**\n"))
	assert.Contains(t, card, "- Player-config: не связан — 1 персонаж\n")
	assert.Contains(t, card, "## Объект\n\nУстройств нет.\n\n### Неисправности\n\nНеисправностей нет.\n")
}

func TestCharactersUseRussianPlurals(t *testing.T) {
	tests := map[int]string{
		0: "0 персонажей", 1: "1 персонаж", 2: "2 персонажа", 4: "4 персонажа", 5: "5 персонажей",
		11: "11 персонажей", 12: "12 персонажей", 21: "21 персонаж", 22: "22 персонажа", 111: "111 персонажей",
	}
	for count, want := range tests {
		assert.Equal(t, want, characters(count))
	}
}

// TestRenderNamesDanglingReferencesByID renders a session the Overseer would
// reject: every reference that names nothing falls back to its identifier,
// and a recovery path that names nothing does not count as one.
func TestRenderNamesDanglingReferencesByID(t *testing.T) {
	program := "lost"
	session := domain.Session{
		Version: 1, Name: "Сломанная", PlayerConfig: "players.json",
		Terminals: []domain.Terminal{{
			ID: "t1", Name: "Пульт", Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{
				{ID: "jump", Type: domain.NodeCommand, Name: "Прыжок", TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "gone"}},
				{ID: "act", Type: domain.NodeCommand, Name: "Действие", StateChange: &domain.StateChangeConfig{
					ConfirmationText:   "Да?",
					EntryContentChange: &domain.EntryContentChange{BlockID: "nope", CompletedText: "Готово"},
					FacilityAction: &domain.FacilityActionConfig{
						Transitions: &domain.FacilityTransitionList{Transitions: []domain.FacilityTransitionRequest{
							{DeviceID: "ghost", TransitionID: "x"}, {DeviceID: "door", TransitionID: "warp"},
						}},
						RecoveryProgramID: &program,
					},
				}},
				{ID: "noop", Type: domain.NodeCommand, Name: "Пустая", StateChange: &domain.StateChangeConfig{ConfirmationText: "Ничего?"}},
			}},
		}},
		Facility: &domain.Facility{
			Devices: []domain.FacilityDevice{
				{ID: "door", Name: "Дверь", InitialStateID: "limbo", States: []domain.FacilityDeviceState{{ID: "shut", Name: "Закрыта"}},
					Transitions: []domain.FacilityDeviceTransition{{
						ID: "open", Name: "Открыть", SourceStateID: "shut", DestinationStateID: "nowhere",
						Preconditions:    []domain.FacilityStateEquality{{DeviceID: "ghost", StateID: "on"}},
						ConditionEffects: []domain.FacilityConditionEffect{{ConditionID: "phantom", Active: true}},
					}}},
				{ID: "box", Name: "Ящик", Kind: domain.FacilityDeviceKindCustom, InitialStateID: "a", States: []domain.FacilityDeviceState{{ID: "a", Name: "А"}}},
			},
			Conditions: []domain.DiagnosticCondition{{
				ID: "glitch", Name: "Сбой",
				Effects: []domain.DiagnosticEffect{
					{CapabilityBlock: &domain.CapabilityBlockEffect{Capability: "teleport"}},
					{DiagnosticPath: &domain.DiagnosticPathEffect{TerminalID: "t9", NodeID: "diag"}},
				},
				Recovery: []domain.DiagnosticRecoveryReference{
					{Transition: &domain.FacilityTransitionRequest{DeviceID: "ghost", TransitionID: "x"}},
					{Transition: &domain.FacilityTransitionRequest{DeviceID: "door", TransitionID: "warp"}},
					{RecoveryProgramID: &program},
					{PrivateOverseerAction: new(false)},
				},
			}},
		},
	}

	card := string(Render(Input{Session: session}))

	for _, want := range []string{
		"### Пульт (`t1`) — группа не задана, взлом 0\n",
		"  - «Прыжок» (`jump`) — запрос: переход на терминал «gone»; после одобрения: игроки перейдут на терминал «gone» (`gone`)\n",
		"  - «Прыжок» → «gone»; возврат: «НАЗАД» в корне меню «gone»\n",
		"  - «Действие» (`act`) — запрос: «Да?»; после одобрения: блок `nope`: текст станет «Готово»; " +
			"устройство `ghost`: переход `x`; «Дверь»: переход `warp`; программа `lost`\n",
		"  - «Пустая» (`noop`) — запрос: «Ничего?»; после одобрения: ничего не меняется\n",
		"### Дверь (`door`) — другой\n",
		"- Состояния: «Закрыта» (`shut`), начальное — «limbo»\n",
		"  - «Открыть» (`open`): «Закрыта» → «nowhere»; условия: `ghost` — `on`; запускают: только мастер вручную\n",
		"### Ящик (`box`) — другой\n",
		"- «Сбой» (`glitch`): блокирует `teleport`; показывает пункт «diag» на «t9»; восстановление: нет — тупик\n",
		"- Player-config: `players.json` — 0 персонажей\n",
	} {
		assert.Contains(t, card, want)
	}
	assert.Contains(t, string(Render(Input{Session: domain.Session{Version: 1, Name: "Пустая"}})), "## Терминалы\n\nТерминалов нет.\n")
}
