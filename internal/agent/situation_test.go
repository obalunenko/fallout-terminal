package agent

import (
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

// evacuationRequest is the controller's pending request to run «Открыть
// выход и подать сигнал» on «t_demo1», which opens the vault door and sounds
// the evacuation alarm.
func evacuationRequest() *domain.MasterPendingCommandExecution {
	return &domain.MasterPendingCommandExecution{
		RequestID: "r-open", BroadcastID: "b-1", TerminalID: "t_demo1", CommandID: "n_cmd_open_evacuation",
		CommandName: "Открыть выход и подать сигнал", Mode: domain.CommandApprovalModeStateChange,
		ConfirmationText: "Открыть гермодверь и включить сигнал последней эвакуации?",
		FacilityAction: &domain.PendingFacilityAction{
			ExpectedFacilityRevision: 0,
			TransitionRequests: []domain.FacilityTransitionRequest{
				{DeviceID: "vault-door-main", TransitionID: "open"},
				{DeviceID: "evacuation-alarm", TransitionID: "sound-evacuation"},
			},
		},
	}
}

// directivesView is «t_demo1» with the controller in «ДИРЕКТИВЫ VAULT-TEC»
// reading «СВОДКА ЭВАКУАЦИИ».
func directivesView(t *testing.T, snapshot Snapshot) PlayView {
	t.Helper()
	entry := "n_entry_vault_shutdown"
	return PlayView{
		TerminalID: "t_demo1",
		Tree:       domain.CloneContentNode(snapshot.Session.Terminals[0].Root),
		Nav:        domain.NavState{Path: []string{"root", "n_folder_directives"}, Mode: "entry", ViewEntryID: &entry},
	}
}

func situationOf(t *testing.T, h *serviceHarness) *agentv1.GameSituation {
	t.Helper()
	complete := h.complete(t, "get_situation", `{}`)
	require.False(t, complete.IsError(), "%v", complete.Error)
	situation, ok := complete.Result.(*agentv1.GameSituation)
	require.True(t, ok)
	return situation
}

func TestGetSituationMatchesTheCoordinationState(t *testing.T) {
	h := newGameHarness(t)
	snapshot := withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) {
		state.PendingCommandExecution = evacuationRequest()
	})
	h.publish(snapshot)
	h.overseer.setPlay(directivesView(t, snapshot))
	opened := "Выход уже открыт"
	h.overseer.preview = &privatev1.PreviewFacilityResult{Ok: true, Differences: []*privatev1.PreviewDifference{{
		Kind: privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_NAME_CHANGED, NodeId: "n_cmd_open_evacuation",
		Before: new("Открыть выход и подать сигнал"), After: &opened,
	}}}
	event := activity("player.action.outcome", "navigation-entry")
	event.NodeID = "n_entry_vault_shutdown"
	h.svc.OnActivity(event)

	situation := situationOf(t, h)

	controller := "c-1"
	observer := "c-2"
	want := &agentv1.GameSituation{
		Revisions:          snapshot.Revisions(),
		BroadcastRunning:   true,
		ActiveTerminalId:   "t_demo1",
		ActiveTerminalName: "Терминал смотрителя — Убежище 76",
		ActiveGroupId:      "vault-76-overseer-console",
		MenuPath:           []string{"ДИРЕКТИВЫ VAULT-TEC"},
		OpenNodeId:         "n_entry_vault_shutdown",
		OpenNodeName:       "СВОДКА ЭВАКУАЦИИ",
		Hacking:            &agentv1.HackingSituation{Stage: agentv1.HackingStage_HACKING_STAGE_NONE},
		Controller: &agentv1.PlayerSituation{
			LogicalSessionId: "ls-1", CharacterId: "c-1", CharacterName: "Нора", Connected: true,
			Session: &privatev1.LogicalSessionState{
				LogicalSessionId: "ls-1", FallbackName: "Игрок 1", Connected: true, ActiveStreams: 1,
				CharacterId: &controller, Role: playerv1.PlayerRole_PLAYER_ROLE_ACTIVE,
			},
		},
		Observers: []*agentv1.PlayerSituation{{
			LogicalSessionId: "ls-2", CharacterId: "c-2", CharacterName: "Ирма", Connected: true,
			Session: &privatev1.LogicalSessionState{
				LogicalSessionId: "ls-2", FallbackName: "Игрок 2", Connected: true, ActiveStreams: 1,
				CharacterId: &observer, Role: playerv1.PlayerRole_PLAYER_ROLE_OBSERVER,
			},
		}},
		Pending: []*agentv1.PendingDecision{{
			Request: &agentv1.PendingDecision_CommandExecution{CommandExecution: &privatev1.PendingCommandExecution{
				RequestId: "r-open", BroadcastId: "b-1", TerminalId: "t_demo1", CommandId: "n_cmd_open_evacuation",
				CommandName: "Открыть выход и подать сигнал", CommandMode: "state-change",
				ConfirmationText: "Открыть гермодверь и включить сигнал последней эвакуации?",
				FacilityAction: &privatev1.PendingFacilityActionSummary{
					DeviceIds: []string{"vault-door-main", "evacuation-alarm"},
				},
			}},
			Effects: &agentv1.DecisionEffects{
				OnApprove: []string{
					"Команда «Открыть выход и подать сигнал»: не выполнена → выполнена",
					"Запись «СВОДКА ЭВАКУАЦИИ»: текст сменится на «Последняя группа получила зелёный сигнал. Гермодверь открыта, наружный маршрут отмечен маяками.»",
					"Гермодверь Убежища 76: Заперта → Открыта",
					"Сигнал эвакуации: Тишина → Эвакуация",
					"Игроки увидят: пункт «Открыть выход и подать сигнал» → «Выход уже открыт»",
					"Игроки увидят вывод команды: «Гермодверь открывается; в атриуме звучит сигнал эвакуации.»",
				},
				OnReject: []string{
					"Команда «Открыть выход и подать сигнал» не выполнится, её состояние не изменится",
					"Устройства не изменятся",
					"Игроки увидят отказ Смотрителя",
				},
			},
		}},
		LastSequence: 1,
		// The demo's terminal faults: the closed channel starts isolated,
		// and the relay archive is damaged in play (US3/AC1).
		TerminalFaults: []*agentv1.TerminalFaultSituation{
			{
				TerminalId: "t_demo2", TerminalName: "Терминал смотрителя — аварийный удалённый доступ",
				ActiveConditionIds: []string{"network-isolated"},
			},
			{
				TerminalId: "t_demo_hack_4", TerminalName: "Терминал ретранслятора — станция АТЛАС-76",
				ActiveConditionIds: []string{"relay-storage-damaged"},
			},
		},
	}
	for _, device := range snapshot.Session.Facility.Devices {
		want.Devices = append(want.Devices, &agentv1.DeviceSituation{
			DeviceId: device.ID, DeviceName: device.Name, StateId: device.CurrentStateID,
			StateName: deviceStateName(device, device.CurrentStateID), ActiveConditionIds: activeConditions(snapshot.Session.Facility, device.ID),
		})
	}
	ignoreActions := protocmp.IgnoreFields(&agentv1.GameSituation{}, "recent_actions")
	assert.Empty(t, cmp.Diff(want, situation, protocmp.Transform(), ignoreActions))
	require.Len(t, situation.GetRecentActions(), 1)
	assert.Equal(t, "СВОДКА ЭВАКУАЦИИ", situation.GetRecentActions()[0].GetNodeName())

	previews := h.overseer.previewRequests
	require.Len(t, previews, 2, "each device transition is previewed on the active terminal")
	for index, target := range []*privatev1.PreviewFacilityDeviceState{
		{DeviceId: "vault-door-main", StateId: "open"},
		{DeviceId: "evacuation-alarm", StateId: "evacuation"},
	} {
		assert.Equal(t, "t_demo1", previews[index].GetTerminalId())
		assert.Equal(t, snapshot.FacilityRevision(), previews[index].GetExpectedFacilityRevision())
		assert.Empty(t, cmp.Diff(target, previews[index].GetDeviceState(), protocmp.Transform()))
	}
}

// deviceStateName is the name of the device's state stateID.
func deviceStateName(device domain.FacilityDevice, stateID string) string {
	for _, state := range device.States {
		if state.ID == stateID {
			return state.Name
		}
	}
	return ""
}

// activeConditions lists the active faults of deviceID in facility order.
func activeConditions(facility *domain.Facility, deviceID string) []string {
	var ids []string
	for _, condition := range facility.Conditions {
		if condition.CurrentActive && condition.Device != nil && condition.Device.DeviceID == deviceID {
			ids = append(ids, condition.ID)
		}
	}
	return ids
}

func TestGetSituationDescribesEveryKindOfPendingDecision(t *testing.T) {
	target := "t_demo2"
	cases := map[string]struct {
		edit func(*domain.MasterCoordinationState)
		want *agentv1.DecisionEffects
	}{
		"an ordinary command": {
			edit: func(state *domain.MasterCoordinationState) {
				state.PendingCommandExecution = &domain.MasterPendingCommandExecution{
					RequestID: "r-1", BroadcastID: "b-1", TerminalID: "t_demo1", CommandID: "n_cmd_ordinary_1",
					CommandName: "Проверить наружные датчики", Mode: domain.CommandApprovalModeOrdinary,
					ConfirmationText: "Выполнить команду?",
				}
			},
			want: &agentv1.DecisionEffects{
				OnApprove: []string{
					"Команда «Проверить наружные датчики» выполнится, её состояние не изменится",
					"Игроки увидят вывод команды: «" + commandText(t, "t_demo1", "n_cmd_ordinary_1") + "»",
				},
				OnReject: []string{
					"Команда «Проверить наружные датчики» не выполнится, её состояние не изменится",
					"Игроки увидят отказ Смотрителя",
				},
			},
		},
		"a state-changing command without a facility action": {
			edit: func(state *domain.MasterCoordinationState) {
				state.PendingCommandExecution = &domain.MasterPendingCommandExecution{
					RequestID: "r-3", BroadcastID: "b-1", TerminalID: "t_demo1", CommandID: "n_cmd_1",
					CommandName: "Активировать маршрут выхода", Mode: domain.CommandApprovalModeStateChange,
					ConfirmationText: "Подать питание на коридор и указатели Дня Возрождения?",
				}
			},
			want: &agentv1.DecisionEffects{
				OnApprove: []string{
					"Команда «Активировать маршрут выхода»: не выполнена → выполнена",
					"Пункт меню «Активировать маршрут выхода»: станет «Маршрут выхода активирован»",
					"Запись «СВОДКА ЭВАКУАЦИИ»: текст сменится на «МАРШРУТ ВЫХОДА: ОСВЕЩЁН // УКАЗАТЕЛИ АКТИВНЫ»",
					"Игроки увидят вывод команды: «Маршрут к гермодвери освещён. Указатели Vault Boy получают питание.»",
				},
				OnReject: []string{
					"Команда «Активировать маршрут выхода» не выполнится, её состояние не изменится",
					"Игроки увидят отказ Смотрителя",
				},
			},
		},
		"a terminal navigation": {
			edit: func(state *domain.MasterCoordinationState) {
				state.PendingTerminalNavigation = &domain.MasterPendingTerminalNavigation{
					RequestID: "r-2", BroadcastID: "b-1", Direction: domain.TerminalNavigationForward,
					SourceTerminalID: "t_demo1", SourceTerminalName: "Терминал смотрителя — Убежище 76",
					CommandID: "n_cmd_state_change_1", CommandName: "Открыть аварийный канал этого пульта",
					TargetTerminalID: "t_demo2", TargetTerminalName: "Терминал смотрителя — аварийный удалённый доступ",
					RouteDepth: 1,
				}
			},
			want: &agentv1.DecisionEffects{
				OnApprove: []string{
					"Активный терминал: «Терминал смотрителя — Убежище 76» → «Терминал смотрителя — аварийный удалённый доступ»",
					"Игроки увидят терминал «Терминал смотрителя — аварийный удалённый доступ»",
				},
				OnReject: []string{
					"Игроки останутся на терминале «Терминал смотрителя — Убежище 76»",
					"Игроки увидят отказ Смотрителя",
				},
			},
		},
		"a terminal switch": {
			edit: func(state *domain.MasterCoordinationState) {
				state.PendingSwitch = &domain.MasterPendingSwitch{
					SwitchID: "s-1", BroadcastID: "b-1", SourceTerminalID: "t_demo1", TargetTerminalID: &target,
				}
			},
			want: &agentv1.DecisionEffects{
				OnApprove: []string{
					"Активный терминал: «Терминал смотрителя — Убежище 76» → «Терминал смотрителя — аварийный удалённый доступ»",
					"Игроки увидят терминал «Терминал смотрителя — аварийный удалённый доступ»",
					"Незавершённый взлом терминала «Терминал смотрителя — Убежище 76»: сохранится или сбросится, как выберет ведущий",
				},
				OnReject: []string{"Активный терминал не изменится: «Терминал смотрителя — Убежище 76»"},
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newGameHarness(t)
			h.publish(withCoordination(gameSnapshot(t), tc.edit))

			pending := situationOf(t, h).GetPending()

			require.Len(t, pending, 1)
			assert.Empty(t, cmp.Diff(tc.want, pending[0].GetEffects(), protocmp.Transform()))
		})
	}
}

// commandText is the output text of an authored demo command.
func commandText(t *testing.T, terminalID, nodeID string) string {
	t.Helper()
	session := demoSession(t)
	node := findNode(&terminalByID(&session, terminalID).Root, nodeID)
	require.NotNil(t, node)
	return node.Text
}

func TestGetSituationHoldsTheFiftyLatestActions(t *testing.T) {
	h := newGameHarness(t)
	for range 60 {
		h.svc.OnActivity(activity("player.action.outcome", "navigation-enter"))
	}

	situation := situationOf(t, h)

	assert.Equal(t, uint64(60), situation.GetLastSequence())
	want := []uint64{}
	for sequence := uint64(11); sequence <= 60; sequence++ {
		want = append(want, sequence)
	}
	assert.Equal(t, want, sequencesOf(situation.GetRecentActions()), "the 50 latest actions, newest last")
}

func TestGetSituationNeverHoldsAHackingAnswer(t *testing.T) {
	h := newGameHarness(t)
	snapshot := gameSnapshot(t)
	hacked := withCoordination(snapshot, func(state *domain.MasterCoordinationState) {
		active := "t_demo_hack_1"
		state.Broadcast.ActiveTerminalID = &active
	})
	hacked.PuzzleID = "puzzle-9"
	h.publish(hacked)
	h.overseer.setPlay(PlayView{
		TerminalID: "t_demo_hack_1",
		Tree:       domain.CloneContentNode(terminalByID(hacked.Session, "t_demo_hack_1").Root),
		Nav:        domain.NavState{Path: []string{"root"}, Mode: "hack"},
		Hack:       &HackView{Level: 1, AttemptsMax: 4, AttemptsLeft: 3},
	})

	situation := situationOf(t, h)

	want := &agentv1.HackingSituation{
		Stage: agentv1.HackingStage_HACKING_STAGE_IN_PROGRESS, Level: 1, AttemptsLeft: 3, AttemptsMax: 4, PuzzleId: "puzzle-9",
	}
	assert.Empty(t, cmp.Diff(want, situation.GetHacking(), protocmp.Transform()))
	fields := situation.GetHacking().ProtoReflect().Descriptor().Fields()
	var names []string
	for index := range fields.Len() {
		names = append(names, string(fields.Get(index).Name()))
	}
	assert.Equal(t, []string{"stage", "level", "attempts_left", "attempts_max", "puzzle_id"}, names,
		"the hacking situation has no field for words, an answer, or a candidate")

	for _, tc := range []struct {
		hack *HackView
		want agentv1.HackingStage
	}{
		{&HackView{Level: 1, AttemptsMax: 4, AttemptsLeft: 4, Solved: true}, agentv1.HackingStage_HACKING_STAGE_SOLVED},
		{&HackView{Level: 1, AttemptsMax: 4, Failed: true}, agentv1.HackingStage_HACKING_STAGE_LOCKED_OUT},
		{nil, agentv1.HackingStage_HACKING_STAGE_NONE},
	} {
		view := h.overseer.PlayView()
		view.Hack = tc.hack
		h.overseer.setPlay(view)
		assert.Equal(t, tc.want, situationOf(t, h).GetHacking().GetStage())
	}
}

func TestGetSituationWithoutABroadcastSaysHowToStartOne(t *testing.T) {
	noBroadcast := func(t *testing.T) Snapshot {
		return withCoordination(gameSnapshot(t), func(state *domain.MasterCoordinationState) { state.Broadcast = nil })
	}
	cases := map[string]struct {
		snapshot func(*testing.T) Snapshot
		hint     string
	}{
		"ready to start": {
			snapshot: noBroadcast,
			hint:     "start_broadcast",
		},
		"no player configuration": {
			snapshot: func(t *testing.T) Snapshot {
				return withCoordination(noBroadcast(t), func(state *domain.MasterCoordinationState) { state.PlayerConfig = nil })
			},
			hint: "open_player_config",
		},
		"no session": {
			snapshot: func(t *testing.T) Snapshot {
				snapshot := noBroadcast(t)
				snapshot.Session = nil
				return snapshot
			},
			hint: "open_session",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newGameHarness(t)
			h.svc.OnActivity(activity("player.connected", ""))
			h.publish(tc.snapshot(t))

			complete := h.complete(t, "get_situation", `{}`)

			require.False(t, complete.IsError(), "no broadcast is guidance, not an error")
			situation := complete.Result.(*agentv1.GameSituation)
			assert.False(t, situation.GetBroadcastRunning())
			assert.Contains(t, situation.GetStartHint(), tc.hint)
			assert.Empty(t, situation.GetRecentActions())
			assert.Empty(t, situation.GetActiveTerminalId())
			assert.Nil(t, situation.GetController())
			assert.Zero(t, situation.GetLastSequence())
		})
	}
}

// TestGetSituationReportsTheActiveTerminalFaults covers US3/AC1: the
// situation reports the active faults of terminals, as it does those of
// devices, with or without a broadcast. An inactive fault is not reported.
func TestGetSituationReportsTheActiveTerminalFaults(t *testing.T) {
	for name, broadcasting := range map[string]bool{"broadcast": true, "no broadcast": false} {
		t.Run(name, func(t *testing.T) {
			h := newGameHarness(t)
			snapshot := gameSnapshot(t)
			if !broadcasting {
				snapshot = withCoordination(snapshot, func(state *domain.MasterCoordinationState) { state.Broadcast = nil })
			}
			// The demo's network-isolated starts active; also activate the
			// greenhouse display fault and clear the relay archive's.
			session := domain.CloneSession(*snapshot.Session)
			for index := range session.Facility.Conditions {
				switch condition := &session.Facility.Conditions[index]; condition.ID {
				case "greenhouse-display-unstable":
					condition.CurrentActive = true
				case "relay-storage-damaged":
					condition.CurrentActive = false
				}
			}
			snapshot.Session = &session
			h.publish(snapshot)

			situation := situationOf(t, h)

			want := []*agentv1.TerminalFaultSituation{
				{
					TerminalId: "t_demo2", TerminalName: "Терминал смотрителя — аварийный удалённый доступ",
					ActiveConditionIds: []string{"network-isolated"},
				},
				{
					TerminalId: "t_demo_hack_1", TerminalName: "Терминал агронома — теплица Убежища 76",
					ActiveConditionIds: []string{"greenhouse-display-unstable"},
				},
			}
			assert.Empty(t, cmp.Diff(want, situation.GetTerminalFaults(), protocmp.Transform()))
		})
	}
}

func TestGetSituationIsSmallAndReadOnly(t *testing.T) {
	h := newGameHarness(t)
	before := proto.CloneOf(gameSnapshot(t).Revisions())

	situation := situationOf(t, h)

	encoded, err := protojson.Marshal(situation)
	require.NoError(t, err)
	assert.Less(t, len(encoded), 25_000, "the situation fits Claude Code's default result budget")
	assert.Empty(t, cmp.Diff(before, h.overseer.Snapshot().Revisions(), protocmp.Transform()))
	assert.True(t, slices.ContainsFunc(Catalogue(), func(tool Tool) bool {
		return tool.Name == "get_situation" && tool.Annotations.ReadOnly
	}))
}
