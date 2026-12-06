package agent

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	persistencev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/persistence/v1"
)

// Every effect line of a step names what changed with its state before and
// after (FR-034): names, kinds, hack level, states and transitions, and
// texts as short excerpts.
func TestApplyAuthoringChangesDescribesEveryChangeBeforeAndAfter(t *testing.T) {
	const (
		console   = "Терминал «Терминал смотрителя — Убежище 76»"
		emergency = "Терминал «Терминал смотрителя — аварийный удалённый доступ»"
		channel   = emergency + ", запись «КАНАЛ СМОТРИТЕЛЯ 76/ОМЕГА»"
		trace     = emergency + ", команда «Проследить последний пакет»"
		evacuate  = console + ", команда «Открыть выход и подать сигнал»"
		lift      = "Устройство «Грузовой лифт Г-2»"
		fault     = "Неисправность «Контроллер гермодвери не отвечает»"
		network   = "Программа восстановления «СЕТЬ-76»"
		doorOpen  = "переход «Открыть гермодверь» устройства «Гермодверь Убежища 76»"
		alarm     = "переход «Подать сигнал эвакуации» устройства «Сигнал эвакуации»"
		connect   = "переход «Восстановить служебную сеть» устройства «Служебная сеть Смотрителя»"
		track     = "переход «Включить сопровождение» устройства «Турель внешнего поста»"
	)
	node := func(t *testing.T, terminalID, id string) domain.ContentNode {
		t.Helper()
		return domain.CloneContentNode(*findDomainNode(&terminalOf(new(demoSession(t)), terminalID).Root, id))
	}
	facility := func(t *testing.T) *persistencev1.Facility {
		t.Helper()
		return persistedDemo(t, demoSnapshot(t)).GetFacility()
	}
	device := func(t *testing.T, id string) *persistencev1.FacilityDevice {
		t.Helper()
		index := slices.IndexFunc(facility(t).GetDevices(), func(device *persistencev1.FacilityDevice) bool { return device.GetId() == id })
		require.GreaterOrEqual(t, index, 0)
		return facility(t).GetDevices()[index]
	}
	intro := "ROBCO TERMLINK // УБЕЖИЩЕ 76\nЦЕНТРАЛЬНЫЙ ПУЛЬТ СМОТРИТЕЛЯ\nДЕНЬ ВОЗРОЖДЕНИЯ // 06:42"
	tests := map[string]struct {
		change func(t *testing.T) *agentv1.AuthoringChange
		want   []string
	}{
		"terminal intro text": {
			change: func(*testing.T) *agentv1.AuthoringChange {
				return putTerminal("t_demo1", "Терминал смотрителя — Убежище 76", 0,
					"ROBCO TERMLINK // УБЕЖИЩЕ 76\nЦЕНТРАЛЬНЫЙ ПУЛЬТ СМОТРИТЕЛЯ\nДЕНЬ ВОЗРОЖДЕНИЯ // 07:15")
			},
			want: []string{console + ": текст приветствия: «…// 06:42» → «…// 07:15»"},
		},
		"terminal hack level": {
			change: func(*testing.T) *agentv1.AuthoringChange {
				return putTerminal("t_demo1", "Терминал смотрителя — Убежище 76", 2, intro)
			},
			want: []string{console + ": уровень взлома: 0 → 2"},
		},
		"entry block text": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				entry := node(t, "t_demo2", "n2_entry_channel")
				entry.Blocks[0].InitialText = "СЛУЖЕБНАЯ СЕТЬ: ОТКЛЮЧЕНА"
				return putNode(t, "t_demo2", "", nil, entry)
			},
			want: []string{channel + ", блок 1: «СЛУЖЕБНАЯ СЕТЬ: ИЗОЛИРОВАНА» → «СЛУЖЕБНАЯ СЕТЬ: ОТКЛЮЧЕНА»"},
		},
		"entry block variant text": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				entry := node(t, "t_demo2", "n2_entry_channel")
				entry.Blocks[0].FacilityTextVariants[0].Text = "СЛУЖЕБНАЯ СЕТЬ: НА СВЯЗИ"
				return putNode(t, "t_demo2", "", nil, entry)
			},
			want: []string{channel + ", блок 1, вариант при «Служебная сеть Смотрителя» = «Подключена»: " +
				"«СЛУЖЕБНАЯ СЕТЬ: СОЕДИНЕНИЕ ВОССТАНОВЛЕНО» → «СЛУЖЕБНАЯ СЕТЬ: НА СВЯЗИ»"},
		},
		"new entry block": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				entry := node(t, "t_demo2", "n2_entry_channel")
				entry.Blocks = append(entry.Blocks, domain.EntryContentBlock{ID: "b2_check", InitialText: "ПРОВЕРКА КАНАЛА"})
				return putNode(t, "t_demo2", "", nil, entry)
			},
			want: []string{channel + ": новый блок 3: «ПРОВЕРКА КАНАЛА»"},
		},
		"command text": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				command := node(t, "t_demo2", "n2_cmd_trace")
				command.Text = "ИСТОЧНИК: РС-05 / НАСОСНАЯ СТАНЦИЯ\nУЧЁТНАЯ ЗАПИСЬ: УДАЛЕНА\nМАРШРУТ: УБЕЖИЩЕ 76 → АТЛАС → РС-04"
				return putNode(t, "t_demo2", "", nil, command)
			},
			want: []string{trace + ": текст ответа: «…РС-04 / НАСОСНАЯ СТАНЦИЯ⏎УЧЁТНАЯ ЗАПИСЬ:…» → «…РС-05 / НАСОСНАЯ СТАНЦИЯ⏎УЧЁТНАЯ ЗАПИСЬ:…»"},
		},
		"command behavior": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				command := node(t, "t_demo2", "n2_cmd_trace")
				command.TerminalTransition = &domain.TerminalTransitionConfig{TargetTerminalID: "t_demo1"}
				return putNode(t, "t_demo2", "", nil, command)
			},
			want: []string{trace + ": действие: обычная → переход на терминал «Терминал смотрителя — Убежище 76»"},
		},
		"command state change": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				command := node(t, "t_demo1", "n_cmd_open_evacuation")
				command.StateChange.CompletedName = "Выход распахнут"
				command.StateChange.ConfirmationText = "Открыть гермодверь и включить сигнал эвакуации?"
				transitions := command.StateChange.FacilityAction.Transitions
				transitions.Transitions = append(transitions.Transitions, domain.FacilityTransitionRequest{DeviceID: "robot-pod-atrium", TransitionID: "deploy"})
				return putNode(t, "t_demo1", "n_folder_actions", nil, command)
			},
			want: []string{
				evacuate + ": название после выполнения: «Выход открыт» → «Выход распахнут»",
				evacuate + ": текст запроса: «…сигнал последней эвакуации?» → «…сигнал эвакуации?»",
				evacuate + ": действие на объекте: " + doorOpen + ", " + alarm + " → " + doorOpen + ", " + alarm +
					", переход «Отправить курьера» устройства «Пост мистера Помощника в атриуме»",
			},
		},
		"command availability and name variant": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				command := node(t, "t_demo1", "n_cmd_open_evacuation")
				command.AvailableWhen = &domain.FacilityStateEquality{DeviceID: "power-grid-main", StateID: "offline"}
				command.FacilityNameVariants[0].Text = "Выход открыт"
				return putNode(t, "t_demo1", "n_folder_actions", nil, command)
			},
			want: []string{
				evacuate + ": доступна при: «Резервная сеть Убежища 76» = «В работе» → «Резервная сеть Убежища 76» = «Нет питания»",
				evacuate + ", название при «Гермодверь Убежища 76» = «Открыта»: «Выход уже открыт» → «Выход открыт»",
			},
		},
		"device kind, initial state, and renames": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				elevator := device(t, "freight-elevator")
				elevator.Kind = persistencev1.FacilityDeviceKind_FACILITY_DEVICE_KIND_CUSTOM
				elevator.CustomKind = new("lift")
				elevator.InitialStateId = "upper"
				elevator.GetStates()[1].Name = "Верхний ярус"
				elevator.GetTransitions()[0].Name = "Поднять"
				return putDevice(elevator)
			},
			want: []string{
				lift + ": тип: лифт → другой «lift»",
				lift + ": начальное состояние: «Нижний уровень» → «Верхний ярус»",
				lift + ", состояние: «Верхний уровень» → «Верхний ярус»",
				lift + ", переход: «Поднять кабину» → «Поднять»",
			},
		},
		"device states and transitions added and moved": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				elevator := device(t, "freight-elevator")
				elevator.States = append(elevator.States, &persistencev1.FacilityDeviceState{Id: "service", Name: "Обслуживание"})
				elevator.Transitions = append(elevator.Transitions, &persistencev1.FacilityDeviceTransition{
					Id: "to-service", Name: "На обслуживание", SourceStateId: "lower", DestinationStateId: "service",
				})
				elevator.GetTransitions()[0].SourceStateId = "service"
				return putDevice(elevator)
			},
			want: []string{
				lift + ": новое состояние «Обслуживание»",
				lift + ": новый переход «На обслуживание» (из «Нижний уровень» в «Обслуживание»)",
				lift + ", переход «Поднять кабину»: из «Нижний уровень» в «Верхний уровень» → из «Обслуживание» в «Верхний уровень»",
			},
		},
		"fault": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				index := slices.IndexFunc(facility(t).GetConditions(), func(condition *persistencev1.DiagnosticCondition) bool {
					return condition.GetId() == "door-offline"
				})
				condition := facility(t).GetConditions()[index]
				condition.Category = persistencev1.DiagnosticConditionCategory_DIAGNOSTIC_CONDITION_CATEGORY_UNPOWERED
				condition.InitialActive = true
				condition.Effects = append(condition.Effects, &persistencev1.DiagnosticEffect{
					Effect: &persistencev1.DiagnosticEffect_DisplayInstability{DisplayInstability: &persistencev1.DisplayInstabilityEffect{}},
				})
				condition.Recovery = append(condition.Recovery, &persistencev1.DiagnosticRecoveryReference{
					Recovery: &persistencev1.DiagnosticRecoveryReference_RecoveryProgramId{RecoveryProgramId: "network-recovery-76"},
				})
				return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutCondition{PutCondition: &agentv1.PutCondition{Condition: condition}}}
			},
			want: []string{
				fault + ": категория: не в сети → обесточено",
				fault + ": в начале игры и после сброса: исправно → неисправность активна",
				fault + ": последствия: блокирует выполнение команд; показывает пункт «ПРИВОД ГЕРМОДВЕРИ НЕ ОТВЕЧАЕТ» " +
					"на терминале «Терминал смотрителя — Убежище 76» → блокирует выполнение команд; показывает пункт " +
					"«ПРИВОД ГЕРМОДВЕРИ НЕ ОТВЕЧАЕТ» на терминале «Терминал смотрителя — Убежище 76»; искажает экран",
				fault + ": новый путь восстановления — программа восстановления «СЕТЬ-76»",
			},
		},
		"recovery program step added": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				program := facility(t).GetRecoveryPrograms()[0]
				program.Transitions = append(program.Transitions, &persistencev1.FacilityTransitionRequest{
					DeviceId: "ventilation-main", TransitionId: "purge",
				})
				return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutRecoveryProgram{
					PutRecoveryProgram: &agentv1.PutRecoveryProgram{Program: program},
				}}
			},
			want: []string{network + ": новый шаг — переход «Продуть воздушный контур» устройства «Контур вентиляции теплицы»"},
		},
		"recovery program steps reordered": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				program := facility(t).GetRecoveryPrograms()[0]
				slices.Reverse(program.Transitions)
				return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutRecoveryProgram{
					PutRecoveryProgram: &agentv1.PutRecoveryProgram{Program: program},
				}}
			},
			want: []string{network + ": порядок шагов: " + connect + ", " + track + " → " + track + ", " + connect},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			snapshot := demoSnapshot(t)
			h := authoringHarness(t, snapshot)

			complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Правка", tt.change(t))))

			require.False(t, complete.IsError(), "%v", complete.Error)
			effects := outcomeOf(t, complete.Result).GetEffects()
			assert.ElementsMatch(t, tt.want, effects, "every change is one line with its state before and after")
			for _, line := range effects {
				assert.NotRegexp(t, `(изменена|изменено|изменён|изменены)$`, line, "no line hides what changed")
			}
		})
	}
}
