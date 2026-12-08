package agent

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	persistencev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/persistence/v1"
)

func TestViewBasisHoldsWhileThePlayerViewInputsStay(t *testing.T) {
	decided := broadcastSnapshot(t, "t_demo1")
	tests := map[string]struct {
		current func() Snapshot
		holds   bool
	}{
		"the same state":          {current: func() Snapshot { return broadcastSnapshot(t, "t_demo1") }, holds: true},
		"another active terminal": {current: func() Snapshot { return broadcastSnapshot(t, "t_demo2") }},
		// Nothing is visible then either, but the step decides again.
		"no terminal shown": {current: func() Snapshot { return demoSnapshot(t) }},
		"a device change": {current: func() Snapshot {
			s := broadcastSnapshot(t, "t_demo1")
			session := domain.CloneSession(*s.Session)
			session.Facility.Revision++
			s.Session = &session
			return s
		}},
		"an executed command of the active terminal": {current: func() Snapshot {
			s := broadcastSnapshot(t, "t_demo1")
			session := domain.CloneSession(*s.Session)
			terminal := terminalOf(&session, "t_demo1")
			terminal.CommandStates = map[string]domain.CommandExecutionState{"n_cmd_ordinary_1": {}}
			s.Session = &session
			return s
		}},
		"another document": {current: func() Snapshot {
			s := broadcastSnapshot(t, "t_demo1")
			s.Document++
			return s
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			basis := ViewBasis(decided)
			assert.Equal(t, tt.holds, basis.Holds(tt.current()))
			assert.Equal(t, !tt.holds, basis.Moved())
		})
	}
	assert.True(t, Basis{}.Holds(broadcastSnapshot(t, "t_demo2")), "the zero basis always holds")
	assert.False(t, Basis{}.Moved())
}

func TestNoBroadcastBasisHoldsUntilABroadcastStarts(t *testing.T) {
	basis := NoBroadcastBasis(withoutBroadcast(liveActionSnapshot()))
	require.True(t, basis.Holds(withoutBroadcast(liveActionSnapshot())))
	require.False(t, basis.Moved())
	require.False(t, basis.Holds(liveActionSnapshot()))
	require.True(t, basis.Moved())
}

// FR-033, constitution: Local Agent Access (Confirmation). A step that
// players could not see when it arrived must not save unconfirmed once the
// GM shows the terminal it edits before App saves it.
func TestApplyAuthoringChangesAsksWhenTheEditedTerminalGoesLiveBeforeItSaves(t *testing.T) {
	snapshot := broadcastSnapshot(t, "t_demo1")
	h := authoringHarness(t, snapshot)
	node := *findDomainNode(&terminalOf(new(demoSession(t)), "t_demo2").Root, "n2_entry_channel")
	node.Name = "КАНАЛ СВЯЗИ"
	change := putNode(t, "t_demo2", "", nil, node)
	h.overseer.changeAfterNextSnapshot(func() { h.overseer.set(broadcastSnapshot(t, "t_demo2")) })

	first := h.call(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Связь", change)), dialogOnly)

	require.NotNil(t, first.InputRequired, "the step now changes what players see, so it waits for the GM")
	for _, line := range outcomeLinesOf(t, []*agentv1.AuthoringChange{change}) {
		assert.Contains(t, first.InputRequired.Message, line)
	}
	assert.Equal(t, snapshot.AuthoringRevision, h.overseer.snapshotNow().AuthoringRevision, "nothing saved before the GM confirms")
}

func TestApplyAuthoringChangesDecidesAgainAndAppliesWhenTheViewStillStays(t *testing.T) {
	snapshot := broadcastSnapshot(t, "t_demo1")
	h := authoringHarness(t, snapshot)
	h.overseer.changeAfterNextSnapshot(func() { h.overseer.set(broadcastSnapshot(t, "t_demo2")) })

	first := h.call(t, "apply_authoring_changes",
		argsOf(t, step(snapshot.AuthoringRevision, "Медотсек", putTerminal("t_med", "Медотсек", 1, ""))), dialogOnly)

	require.NotNil(t, first.Complete, "a new terminal stays unseen on the terminal shown now")
	require.False(t, first.Complete.IsError(), "%v", first.Complete.Error)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, outcomeOf(t, first.Complete.Result).GetConfirmation())
	assert.Len(t, h.overseer.savedSessions(), 2, "App refused the first save and accepted the second")
	assert.Equal(t, snapshot.AuthoringRevision+1, h.overseer.snapshotNow().AuthoringRevision)
}

func TestApplyAuthoringChangesRefusesAStepWhoseBasisKeepsMoving(t *testing.T) {
	snapshot := broadcastSnapshot(t, "t_demo1")
	h := authoringHarness(t, snapshot)
	var stop atomic.Bool
	active := "t_demo1"
	var flip func()
	flip = func() {
		if stop.Load() {
			return
		}
		if active == "t_demo1" {
			active = "t_demo2"
		} else {
			active = "t_demo1"
		}
		h.overseer.set(broadcastSnapshot(t, active))
		h.overseer.changeAfterNextSnapshot(flip)
	}
	h.overseer.changeAfterNextSnapshot(flip)

	first := h.call(t, "apply_authoring_changes",
		argsOf(t, step(snapshot.AuthoringRevision, "Медотсек", putTerminal("t_med", "Медотсек", 1, ""))), dialogOnly)
	stop.Store(true)

	require.NotNil(t, first.Complete)
	require.NotNil(t, first.Complete.Error)
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, first.Complete.Error.GetCode())
	assert.Contains(t, first.Complete.Error.GetMessage(), "Ничего не изменено")
	assert.Len(t, h.overseer.savedSessions(), maxDecisions, "App refused every save")
	assert.Equal(t, snapshot.AuthoringRevision, h.overseer.snapshotNow().AuthoringRevision)
}

// Rule C: an action that applies at once because no broadcast runs asks the
// GM when a broadcast starts before App applies it.
func TestPerformLiveActionAsksWhenABroadcastStartsBeforeItApplies(t *testing.T) {
	tests := map[string]string{
		"run_device_transition":  `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"open","basedOnFacilityRevision":"7"}}`,
		"force_device_state":     `{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"}}`,
		"set_fault_active":       `{"setFaultActive":{"conditionId":"door-jam","active":true,"basedOnFacilityRevision":"7"}}`,
		"rename_logical_session": `{"renameLogicalSession":{"logicalSessionId":"ls-3","fallbackName":"Наблюдатель"}}`,
		"a batch": `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"open","basedOnFacilityRevision":"7"},` +
			`"then":[{"forceDeviceState":{"deviceId":"turret","stateId":"alert","basedOnFacilityRevision":"7"}}]}`,
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			quiet := withoutBroadcast(liveActionSnapshot())
			h := liveHarness(t, quiet)
			h.overseer.changeAfterNextSnapshot(func() { h.overseer.set(liveActionSnapshot()) })

			first := h.call(t, "perform_live_action", args, dialogOnly)

			require.NotNil(t, first.InputRequired, "during the broadcast that started, the action waits for the GM")
			assert.Len(t, h.overseer.recordedLiveCalls(), 1, "App refused the one call it got, before applying it")
		})
	}
}

func TestPerformLiveActionAppliesAtOnceWhileNoBroadcastStarts(t *testing.T) {
	const args = `{"runDeviceTransition":{"deviceId":"vault-door","transitionId":"open","basedOnFacilityRevision":"7"}}`
	h := liveHarness(t, withoutBroadcast(liveActionSnapshot()))

	first := h.call(t, "perform_live_action", args, dialogOnly)

	require.NotNil(t, first.Complete)
	require.False(t, first.Complete.IsError(), "%v", first.Complete.Error)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, outcomeOf(t, first.Complete.Result).GetConfirmation())
	assert.Len(t, h.overseer.recordedLiveCalls(), 1)
}

// T225, FR-034: resetting an executed command of the terminal players see
// names what they will see change.
func TestResetCommandStateDescribesWhatPlayersOfTheActiveTerminalWillSee(t *testing.T) {
	snapshot := liveActionSnapshot()
	require.Equal(t, "t-gate", snapshot.ActiveTerminalID())
	h := liveHarness(t, snapshot)

	first := h.call(t, "perform_live_action", `{"resetCommandState":{"terminalId":"t-gate","commandId":"cmd-open"}}`, dialogOnly)

	require.NotNil(t, first.InputRequired)
	assert.Contains(t, first.InputRequired.Message, "выполнена → не выполнена")
	assert.Contains(t, first.InputRequired.Message, playersSeePrefix)
	assert.Contains(t, first.InputRequired.Message, "Гермодверь открыта")
	assert.Contains(t, first.InputRequired.Message, "Открыть гермодверь")
}

// T226, FR-017: deleting a recovery program that only a fault's recovery
// path names drops that path, as the Overseer's program editor does, and
// the confirmation says so.
func TestDeleteRecoveryProgramDropsTheRecoveryPathsItLeavesUnresolved(t *testing.T) {
	snapshot := demoSnapshot(t)
	facility := snapshot.Session.Facility
	program := slices.IndexFunc(facility.RecoveryPrograms, func(p domain.RecoveryProgram) bool { return p.ID == "air-recovery-76" })
	require.GreaterOrEqual(t, program, 0)
	facility.RecoveryPrograms = append(facility.RecoveryPrograms, domain.RecoveryProgram{
		ID: "air-copy", Name: "Копия", Transitions: slices.Clone(facility.RecoveryPrograms[program].Transitions),
	})
	fault := slices.IndexFunc(facility.Conditions, func(c domain.DiagnosticCondition) bool { return c.ID == "air-spore-bloom" })
	require.GreaterOrEqual(t, fault, 0)
	copyID := "air-copy"
	recoveries := len(facility.Conditions[fault].Recovery)
	facility.Conditions[fault].Recovery = append(facility.Conditions[fault].Recovery, domain.DiagnosticRecoveryReference{RecoveryProgramID: &copyID})
	h := authoringHarness(t, snapshot)
	change := &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_DeleteRecoveryProgram{
		DeleteRecoveryProgram: &agentv1.DeleteRecoveryProgram{ProgramId: "air-copy"},
	}}

	message, complete := h.confirmCall(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Программы", change)), DecisionConfirm)

	assert.Contains(t, message, "Удалить программу восстановления «Копия»")
	assert.Contains(t, message, ": удалить путь восстановления — программа восстановления «Копия»")
	require.Nil(t, complete.Error, "%v", complete.Error)
	saves := h.overseer.savedSessions()
	require.Len(t, saves, 1)
	saved := saves[0].Session.Facility
	savedFault := saved.Conditions[slices.IndexFunc(saved.Conditions, func(c domain.DiagnosticCondition) bool { return c.ID == "air-spore-bloom" })]
	assert.Len(t, savedFault.Recovery, recoveries, "only the path that named the program is dropped")
}

// T229, FR-017: removing an entry block a command changes is refused before
// asking, in the Overseer's words, on the entry that holds it.
func TestApplyAuthoringChangesRefusesRemovingABlockACommandChanges(t *testing.T) {
	snapshot := demoSnapshot(t)
	var entry *domain.ContentNode
	var terminalID string
	for index := range snapshot.Session.Terminals {
		terminal := &snapshot.Session.Terminals[index]
		owners := map[string]bool{}
		visitNodes(terminal.Root, func(node domain.ContentNode) {
			if node.StateChange != nil && node.StateChange.EntryContentChange != nil {
				owners[node.StateChange.EntryContentChange.BlockID] = true
			}
		})
		walkNodes(&terminal.Root, func(node *domain.ContentNode) {
			if entry == nil && slices.ContainsFunc(node.Blocks, func(block domain.EntryContentBlock) bool { return owners[block.ID] }) {
				entry, terminalID = node, terminal.ID
			}
		})
	}
	require.NotNil(t, entry, "the demo has an entry block a command changes")
	h := authoringHarness(t, snapshot)
	change := &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_DeleteNode{
		DeleteNode: &agentv1.DeleteNode{TerminalId: terminalID, NodeId: entry.ID},
	}}

	complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Удаление", change)))

	require.NotNil(t, complete.Error)
	issues := complete.Error.GetIssues()
	require.Len(t, issues, 1)
	assert.Contains(t, issues[0].GetMessage(), "НЕЛЬЗЯ УДАЛИТЬ: БЛОК ИЗМЕНЯЕТСЯ КОМАНДОЙ: ")
	assert.Equal(t, entry.ID, issues[0].GetNodeId())
	assert.Empty(t, h.overseer.savedSessions())
}

// T230, FR-033: moving a name variant to another state of its device is a
// change, so outside a broadcast it applies at once.
func TestApplyAuthoringChangesMovesAVariantToAnotherStateWithoutAsking(t *testing.T) {
	snapshot := demoSnapshot(t)
	terminal := terminalOf(snapshot.Session, "t_demo1")
	node := domain.CloneContentNode(*findDomainNode(&terminal.Root, "n_cmd_open_evacuation"))
	require.Len(t, node.FacilityNameVariants, 1)
	require.Equal(t, "open", node.FacilityNameVariants[0].When.StateID)
	node.FacilityNameVariants[0].When.StateID = "sealed"
	parent := ""
	walkNodes(&terminal.Root, func(candidate *domain.ContentNode) {
		if slices.ContainsFunc(candidate.Children, func(child domain.ContentNode) bool { return child.ID == node.ID }) {
			parent = candidate.ID
		}
	})
	if parent == terminal.Root.ID {
		parent = ""
	}
	h := authoringHarness(t, snapshot)

	first := h.call(t, "apply_authoring_changes",
		argsOf(t, step(snapshot.AuthoringRevision, "Вариант", putNode(t, "t_demo1", parent, nil, node))), dialogOnly)

	require.NotNil(t, first.Complete, "a moved variant deletes nothing")
	require.False(t, first.Complete.IsError(), "%v", first.Complete.Error)
	outcome := outcomeOf(t, first.Complete.Result)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, outcome.GetConfirmation())
	assert.Contains(t, strings.Join(outcome.GetEffects(), "\n"), "показывается при")
}

// Rule B, FR-033: a group replacement applied without asking because no
// broadcast ran waits for the GM when a broadcast starts before App applies
// it.
func TestReplaceTerminalGroupsAsksWhenABroadcastStartsBeforeItApplies(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)
	h.overseer.changeAfterNextSnapshot(func() { h.overseer.set(broadcastSnapshot(t, "t_demo_hack_3")) })

	first := h.call(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, renamedDemoGroups()...)), dialogOnly)

	require.NotNil(t, first.InputRequired, "during the broadcast that started, the replacement waits for the GM")
	assert.Len(t, h.overseer.recordedGroupCalls(), 1, "App refused the one call it got, before applying it")
	assert.Equal(t, snapshot.SessionRevision, h.overseer.snapshotNow().SessionRevision, "nothing replaced")
}

// T237, FR-016: a put_device whose transition stops clearing a fault drops
// the fault's recovery paths through it, as the Overseer's fault dialog
// does, and asks, since that deletes part of the fault (rule D).
func TestPutDeviceDropsTheRecoveryPathsAnUnclearingTransitionLeaves(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)
	devices := persistedDemo(t, snapshot).GetFacility().GetDevices()
	device := devices[slices.IndexFunc(devices, func(d *persistencev1.FacilityDevice) bool { return d.GetId() == "ventilation-main" })]
	for _, transition := range device.GetTransitions() {
		if transition.GetId() == "purge" {
			transition.ConditionEffects = nil
		}
	}

	message, complete := h.confirmCall(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Вентиляция", putDevice(device))), DecisionConfirm)

	assert.Contains(t, message, "Неисправность «Споровое загрязнение воздушного контура»: удалить путь восстановления — ")
	require.Nil(t, complete.Error, "%v", complete.Error)
	saves := h.overseer.savedSessions()
	require.Len(t, saves, 1)
	saved := saves[0].Session.Facility
	fault := saved.Conditions[slices.IndexFunc(saved.Conditions, func(c domain.DiagnosticCondition) bool { return c.ID == "air-spore-bloom" })]
	for _, recovery := range fault.Recovery {
		assert.Nil(t, recovery.Transition, "the purge no longer clears the fault, so the path through it is gone")
	}
	assert.True(t, slices.ContainsFunc(fault.Recovery, func(r domain.DiagnosticRecoveryReference) bool { return r.PrivateOverseerAction != nil }),
		"the GM's manual recovery stays")
}

// T238, FR-017: deleting a folder that holds an entry and the commands that
// change its blocks is refused, as the Overseer looks the commands up before
// the deletion: one issue on the folder, naming each command once, an
// executed one by its completed name.
func TestApplyAuthoringChangesRefusesDeletingAFolderWithABlockAndItsCommands(t *testing.T) {
	snapshot := demoSnapshot(t)
	terminal := terminalOf(snapshot.Session, "t_demo1")
	directives := findDomainNode(&terminal.Root, "n_folder_directives")
	actions := findDomainNode(&terminal.Root, "n_folder_actions")
	index := slices.IndexFunc(directives.Children, func(node domain.ContentNode) bool { return node.ID == "n_entry_vault_shutdown" })
	require.GreaterOrEqual(t, index, 0)
	actions.Children = append(actions.Children, directives.Children[index])
	directives.Children = slices.Delete(directives.Children, index, index+1)
	terminal.CommandStates = map[string]domain.CommandExecutionState{"n_cmd_1": {CompletedName: "МАРШРУТ ОСВЕЩЁН"}}
	h := authoringHarness(t, snapshot)

	complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Удаление", deleteNode("t_demo1", "n_folder_actions"))))

	require.NotNil(t, complete.Error)
	issues := complete.Error.GetIssues()
	require.Len(t, issues, 1)
	assert.Equal(t, "НЕЛЬЗЯ УДАЛИТЬ: БЛОК ИЗМЕНЯЕТСЯ КОМАНДОЙ: МАРШРУТ ОСВЕЩЁН, Открыть выход и подать сигнал. "+
		"СНАЧАЛА СБРОСЬТЕ, ПЕРЕНАЗНАЧЬТЕ ИЛИ УДАЛИТЕ КОМАНДУ.", issues[0].GetMessage())
	assert.Equal(t, "n_folder_actions", issues[0].GetNodeId())
	assert.Empty(t, h.overseer.savedSessions())
}

// T239, FR-017: deleting a recovery program a command runs is refused before
// validation, in the Overseer's words.
func TestApplyAuthoringChangesRefusesDeletingAProgramACommandRuns(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)
	change := &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_DeleteRecoveryProgram{
		DeleteRecoveryProgram: &agentv1.DeleteRecoveryProgram{ProgramId: "air-recovery-76"},
	}}

	complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Программы", change)))

	require.NotNil(t, complete.Error)
	issues := complete.Error.GetIssues()
	require.Len(t, issues, 1)
	assert.Equal(t, "Программа «ВОЗДУХ-76» используется: Загрузить кассету очистки воздуха. Сначала измените связанные команды.",
		issues[0].GetMessage())
	assert.Equal(t, "air-recovery-76", issues[0].GetEntityId())
	assert.Empty(t, h.overseer.savedSessions())
}

// T241, FR-017: a step that deletes a command on its own along with the
// entry block or recovery program it uses is not refused, as the Overseer
// allows deleting the command and then the block or program.
func TestApplyAuthoringChangesDeletesACommandWithWhatItUses(t *testing.T) {
	tests := map[string]*agentv1.AuthoringChange{
		"its entry": deleteNode("t_demo1", "n_entry_vault_shutdown"),
		"its recovery program": {Change: &agentv1.AuthoringChange_DeleteRecoveryProgram{
			DeleteRecoveryProgram: &agentv1.DeleteRecoveryProgram{ProgramId: "air-recovery-76"},
		}},
	}
	commands := map[string][]string{
		"its entry":            {"n_cmd_1", "n_cmd_open_evacuation"},
		"its recovery program": {"n_cmd_air_recovery"},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			snapshot := demoSnapshot(t)
			h := authoringHarness(t, snapshot)
			var changes []*agentv1.AuthoringChange
			for _, id := range commands[name] {
				changes = append(changes, deleteNode("t_demo1", id))
			}
			changes = append(changes, change)

			message, complete := h.confirmCall(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Удаление", changes...)), DecisionConfirm)

			assert.NotContains(t, message, "НЕЛЬЗЯ УДАЛИТЬ")
			require.Nil(t, complete.Error, "%v", complete.Error)
			assert.Len(t, h.overseer.savedSessions(), 1)
		})
	}
}
