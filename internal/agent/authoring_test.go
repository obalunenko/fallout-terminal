package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	persistencev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/persistence/v1"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
)

func registerAuthoringTools(t *testing.T, h *serviceHarness) {
	t.Helper()
	h.register(t, "apply_authoring_changes", ApplyAuthoringChanges(h.overseer))
	h.register(t, "replace_terminal_groups", ReplaceTerminalGroups(h.overseer))
}

func authoringHarness(t *testing.T, snapshot Snapshot) *serviceHarness {
	t.Helper()
	h := newServiceHarness(t)
	h.overseer.set(snapshot)
	registerAuthoringTools(t, h)
	registerReadTools(t, h)
	return h
}

func step(based uint64, label string, changes ...*agentv1.AuthoringChange) *agentv1.ApplyAuthoringChangesRequest {
	return &agentv1.ApplyAuthoringChangesRequest{BasedOnAuthoringRevision: based, Label: label, Changes: changes}
}

func putTerminal(id, name string, hackLevel int32, intro string) *agentv1.AuthoringChange {
	return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutTerminal{PutTerminal: &agentv1.PutTerminal{
		Terminal: &agentv1.TerminalSettings{Id: id, Name: name, HackLevel: hackLevel, IntroText: intro},
	}}}
}

func putNode(t *testing.T, terminalID, parentID string, index *uint32, node domain.ContentNode) *agentv1.AuthoringChange {
	t.Helper()
	persisted, err := sessionservice.ContentNodeToProto(node)
	require.NoError(t, err)
	return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutNode{PutNode: &agentv1.PutNode{
		TerminalId: terminalID, ParentId: parentID, Index: index, Node: persisted,
	}}}
}

func putDevice(device *persistencev1.FacilityDevice) *agentv1.AuthoringChange {
	return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutDevice{PutDevice: &agentv1.PutDevice{Device: device}}}
}

func deleteNode(terminalID, nodeID string) *agentv1.AuthoringChange {
	return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_DeleteNode{DeleteNode: &agentv1.DeleteNode{
		TerminalId: terminalID, NodeId: nodeID,
	}}}
}

// medCabinet is the J2 device: «Аптечный шкаф» moves between «Заперт» and
// «Открыт» both ways.
func medCabinet() *persistencev1.FacilityDevice {
	return &persistencev1.FacilityDevice{
		Id: "med-cabinet", Name: "Аптечный шкаф", Kind: persistencev1.FacilityDeviceKind_FACILITY_DEVICE_KIND_CUSTOM,
		CustomKind: new("cabinet"), InitialStateId: "locked",
		States: []*persistencev1.FacilityDeviceState{{Id: "locked", Name: "Заперт"}, {Id: "unlocked", Name: "Открыт"}},
		Transitions: []*persistencev1.FacilityDeviceTransition{
			{Id: "unlock", Name: "Открыть", SourceStateId: "locked", DestinationStateId: "unlocked"},
			{Id: "lock", Name: "Закрыть", SourceStateId: "unlocked", DestinationStateId: "locked"},
		},
	}
}

// longStateCabinet is medCabinet whose «Открыт» state has a 300-byte ID.
func longStateCabinet() *persistencev1.FacilityDevice {
	device := medCabinet()
	long := strings.Repeat("s", 300)
	device.States[1].Id = long
	device.Transitions[0].DestinationStateId = long
	device.Transitions[1].SourceStateId = long
	return device
}

func medCabinetDomain() domain.FacilityDevice {
	return domain.FacilityDevice{
		ID: "med-cabinet", Name: "Аптечный шкаф", Kind: domain.FacilityDeviceKindCustom, CustomKind: "cabinet",
		InitialStateID: "locked", CurrentStateID: "locked",
		States: []domain.FacilityDeviceState{{ID: "locked", Name: "Заперт"}, {ID: "unlocked", Name: "Открыт"}},
		Transitions: []domain.FacilityDeviceTransition{
			{ID: "unlock", Name: "Открыть", SourceStateID: "locked", DestinationStateID: "unlocked"},
			{ID: "lock", Name: "Закрыть", SourceStateID: "unlocked", DestinationStateID: "locked"},
		},
	}
}

// liftBlock is a fault effect that blocks commands.
func liftBlock() domain.DiagnosticEffect {
	return domain.DiagnosticEffect{CapabilityBlock: &domain.CapabilityBlockEffect{Capability: domain.FacilityCapabilityExecuteCommand}}
}

func findDomainNode(node *domain.ContentNode, id string) *domain.ContentNode {
	if node.ID == id {
		return node
	}
	for index := range node.Children {
		if found := findDomainNode(&node.Children[index], id); found != nil {
			return found
		}
	}
	return nil
}

func terminalOf(session *domain.Session, id string) *domain.Terminal {
	for index := range session.Terminals {
		if session.Terminals[index].ID == id {
			return &session.Terminals[index]
		}
	}
	return nil
}

func encodedSession(t *testing.T, session domain.Session) string {
	t.Helper()
	encoded, err := domain.EncodeSession(session)
	require.NoError(t, err)
	return string(encoded)
}

// confirmCall makes a call through the MRTR dialog path, answers its
// confirmation with decision, and returns the dialog message and the final
// result.
func (h *serviceHarness) confirmCall(t *testing.T, tool, arguments string, decision Decision) (string, Complete) {
	t.Helper()
	first := h.call(t, tool, arguments, dialogOnly)
	require.NotNil(t, first.InputRequired, "the call must ask for confirmation")
	result, err := h.svc.CallTool(t.Context(), ToolCall{
		Tool: tool, Arguments: json.RawMessage(arguments), Capabilities: dialogOnly,
		Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: decision},
	})
	require.NoError(t, err)
	require.NotNil(t, result.Complete)
	return first.InputRequired.Message, *result.Complete
}

func TestApplyAuthoringChangesSavesThePayloadTheOverseerWouldSave(t *testing.T) {
	tests := map[string]struct {
		seed    func(*domain.Session)
		changes func(t *testing.T) []*agentv1.AuthoringChange
		expect  func(*domain.Session)
		deletes bool
		effect  string
	}{
		"put_terminal creates a terminal": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{putTerminal("t_med", "Терминал медотсека", 2, "МЕДОТСЕК 76")}
			},
			expect: func(session *domain.Session) {
				session.Terminals = append(session.Terminals, domain.Terminal{
					ID: "t_med", Name: "Терминал медотсека", HackLevel: 2, IntroText: "МЕДОТСЕК 76",
					Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}},
				})
				*session = domain.EnsureTerminalGroups(*session)
			},
			effect: "Новый терминал «Терминал медотсека»",
		},
		"put_terminal changes settings": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{putTerminal("t_demo_hack_2", "Терминал лифта", 3, "ЛИФТ Г-2")}
			},
			expect: func(session *domain.Session) {
				terminal := terminalOf(session, "t_demo_hack_2")
				terminal.Name, terminal.HackLevel, terminal.IntroText = "Терминал лифта", 3, "ЛИФТ Г-2"
			},
			effect: "«Терминал грузового лифта — нижний машинный зал» → «Терминал лифта»",
		},
		"delete_terminal": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_DeleteTerminal{
					DeleteTerminal: &agentv1.DeleteTerminal{TerminalId: "t_demo_hack_2"},
				}}}
			},
			expect: func(session *domain.Session) {
				session.Terminals = slices.DeleteFunc(session.Terminals, func(terminal domain.Terminal) bool {
					return terminal.ID == "t_demo_hack_2"
				})
				session.TerminalGroups = slices.DeleteFunc(session.TerminalGroups, func(group domain.TerminalGroup) bool {
					return group.ID == "vault-76-freight-lift"
				})
			},
			deletes: true,
			effect:  "Удалить терминал «Терминал грузового лифта — нижний машинный зал»",
		},
		"put_node adds an entry at a position": {
			changes: func(t *testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{putNode(t, "t_demo1", "n_folder_directives", new(uint32(0)), domain.ContentNode{
					ID: "n_entry_med", Type: domain.NodeEntry, Name: "ЖУРНАЛ ГЛАВВРАЧА", Description: "Запись 1.",
				})}
			},
			expect: func(session *domain.Session) {
				folder := findDomainNode(&terminalOf(session, "t_demo1").Root, "n_folder_directives")
				folder.Children = slices.Insert(folder.Children, 0, domain.ContentNode{
					ID: "n_entry_med", Type: domain.NodeEntry, Name: "ЖУРНАЛ ГЛАВВРАЧА", Description: "Запись 1.",
				})
			},
			effect: "новая запись «ЖУРНАЛ ГЛАВВРАЧА»",
		},
		"put_node replaces a node in place": {
			changes: func(t *testing.T) []*agentv1.AuthoringChange {
				node := *findDomainNode(&terminalOf(new(demoSession(t)), "t_demo2").Root, "n2_entry_channel")
				node.Name = "КАНАЛ СВЯЗИ"
				return []*agentv1.AuthoringChange{putNode(t, "t_demo2", "", nil, node)}
			},
			expect: func(session *domain.Session) {
				findDomainNode(&terminalOf(session, "t_demo2").Root, "n2_entry_channel").Name = "КАНАЛ СВЯЗИ"
			},
			effect: "→ «КАНАЛ СВЯЗИ»",
		},
		"delete_node": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{deleteNode("t_demo2", "n2_cmd_trace")}
			},
			expect: func(session *domain.Session) {
				root := &terminalOf(session, "t_demo2").Root
				root.Children = slices.DeleteFunc(root.Children, func(node domain.ContentNode) bool { return node.ID == "n2_cmd_trace" })
			},
			deletes: true,
			effect:  "удалить команду",
		},
		"put_device creates a device": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{putDevice(medCabinet())}
			},
			expect: func(session *domain.Session) {
				session.Facility.Devices = append(session.Facility.Devices, medCabinetDomain())
			},
			effect: "Новое устройство «Аптечный шкаф»",
		},
		"put_device changes a device and keeps its current state": {
			changes: func(t *testing.T) []*agentv1.AuthoringChange {
				device := persistedDemo(t, demoSnapshot(t)).GetFacility().GetDevices()[5]
				device.Name = "Реактор Убежища 76 (РБ-2)"
				device.CurrentStateId = "scrammed"
				return []*agentv1.AuthoringChange{putDevice(device)}
			},
			expect: func(session *domain.Session) {
				session.Facility.Devices[5].Name = "Реактор Убежища 76 (РБ-2)"
			},
			effect: "«Реактор Убежища 76» → «Реактор Убежища 76 (РБ-2)»",
		},
		"delete_device": {
			seed: func(session *domain.Session) {
				session.Facility.Devices = append(session.Facility.Devices, medCabinetDomain())
			},
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_DeleteDevice{
					DeleteDevice: &agentv1.DeleteDevice{DeviceId: "med-cabinet"},
				}}}
			},
			expect: func(session *domain.Session) {
				session.Facility.Devices = session.Facility.Devices[:len(session.Facility.Devices)-1]
			},
			deletes: true,
			effect:  "Удалить устройство «Аптечный шкаф»",
		},
		"put_condition creates a fault": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_PutCondition{PutCondition: &agentv1.PutCondition{
					Condition: &persistencev1.DiagnosticCondition{
						Id: "lift-offline", Name: "Лифт не отвечает",
						Category: persistencev1.DiagnosticConditionCategory_DIAGNOSTIC_CONDITION_CATEGORY_OFFLINE,
						Scope: &persistencev1.DiagnosticCondition_Device{Device: &persistencev1.DiagnosticDeviceScope{
							DeviceId: "freight-elevator",
						}},
						InitialActive: true, CurrentActive: false,
						Effects: []*persistencev1.DiagnosticEffect{{Effect: &persistencev1.DiagnosticEffect_CapabilityBlock{
							CapabilityBlock: &persistencev1.CapabilityBlockEffect{
								Capability: persistencev1.FacilityCapability_FACILITY_CAPABILITY_EXECUTE_COMMAND,
							},
						}}},
					},
				}}}}
			},
			expect: func(session *domain.Session) {
				session.Facility.Conditions = append(session.Facility.Conditions, domain.DiagnosticCondition{
					ID: "lift-offline", Name: "Лифт не отвечает", Category: domain.DiagnosticConditionCategoryOffline,
					Device: &domain.DiagnosticDeviceScope{DeviceID: "freight-elevator"}, InitialActive: true, CurrentActive: true,
					Effects: []domain.DiagnosticEffect{liftBlock()},
				})
			},
			effect: "Новая неисправность «Лифт не отвечает»",
		},
		"delete_condition": {
			seed: func(session *domain.Session) {
				session.Facility.Conditions = append(session.Facility.Conditions, domain.DiagnosticCondition{
					ID: "lift-offline", Name: "Лифт не отвечает", Category: domain.DiagnosticConditionCategoryOffline,
					Device:  &domain.DiagnosticDeviceScope{DeviceID: "freight-elevator"},
					Effects: []domain.DiagnosticEffect{liftBlock()},
				})
			},
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_DeleteCondition{
					DeleteCondition: &agentv1.DeleteCondition{ConditionId: "lift-offline"},
				}}}
			},
			expect: func(session *domain.Session) {
				session.Facility.Conditions = session.Facility.Conditions[:len(session.Facility.Conditions)-1]
			},
			deletes: true,
			effect:  "Удалить неисправность «Лифт не отвечает»",
		},
		"put_recovery_program creates a program": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_PutRecoveryProgram{
					PutRecoveryProgram: &agentv1.PutRecoveryProgram{Program: &persistencev1.RecoveryProgram{
						Id: "lift-recovery", Name: "Возврат лифта",
						Transitions: []*persistencev1.FacilityTransitionRequest{{DeviceId: "freight-elevator", TransitionId: "lower"}},
					}},
				}}}
			},
			expect: func(session *domain.Session) {
				session.Facility.RecoveryPrograms = append(session.Facility.RecoveryPrograms, domain.RecoveryProgram{
					ID: "lift-recovery", Name: "Возврат лифта",
					Transitions: []domain.FacilityTransitionRequest{{DeviceID: "freight-elevator", TransitionID: "lower"}},
				})
			},
			effect: "Новая программа восстановления «Возврат лифта»",
		},
		"delete_recovery_program": {
			seed: func(session *domain.Session) {
				session.Facility.RecoveryPrograms = append(session.Facility.RecoveryPrograms, domain.RecoveryProgram{
					ID: "lift-recovery", Name: "Возврат лифта",
					Transitions: []domain.FacilityTransitionRequest{{DeviceID: "freight-elevator", TransitionID: "lower"}},
				})
			},
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{{Change: &agentv1.AuthoringChange_DeleteRecoveryProgram{
					DeleteRecoveryProgram: &agentv1.DeleteRecoveryProgram{ProgramId: "lift-recovery"},
				}}}
			},
			expect: func(session *domain.Session) {
				session.Facility.RecoveryPrograms = session.Facility.RecoveryPrograms[:len(session.Facility.RecoveryPrograms)-1]
			},
			deletes: true,
			effect:  "Удалить программу восстановления «Возврат лифта»",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			snapshot := demoSnapshot(t)
			if tt.seed != nil {
				tt.seed(snapshot.Session)
				require.NoError(t, domain.ValidateSession(*snapshot.Session), "the seed must be valid")
			}
			want := domain.CloneSession(*snapshot.Session)
			tt.expect(&want)
			h := authoringHarness(t, snapshot)
			arguments := argsOf(t, step(snapshot.AuthoringRevision, "Шаг", tt.changes(t)...))

			var complete Complete
			if tt.deletes {
				var message string
				message, complete = h.confirmCall(t, "apply_authoring_changes", arguments, DecisionConfirm)
				assert.Contains(t, message, tt.effect, "the confirmation describes the change")
			} else {
				complete = h.complete(t, "apply_authoring_changes", arguments)
			}

			require.False(t, complete.IsError(), "%v", complete.Error)
			outcome := outcomeOf(t, complete.Result)
			assert.True(t, outcome.GetApplied())
			wantConfirmation := agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED
			if tt.deletes {
				wantConfirmation = agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED
			}
			assert.Equal(t, wantConfirmation, outcome.GetConfirmation())
			assert.True(t, slices.ContainsFunc(outcome.GetEffects(), func(line string) bool {
				return strings.Contains(line, tt.effect)
			}), "effects %q must name %q", outcome.GetEffects(), tt.effect)

			saves := h.overseer.savedSessions()
			require.Len(t, saves, 1, "one step is one save")
			assert.Equal(t, snapshot.AuthoringRevision, saves[0].ExpectedAuthoringRevision)
			assert.Equal(t, "Шаг", saves[0].Label)
			assert.NotEmpty(t, saves[0].CorrelationID)
			assert.Equal(t, encodedSession(t, want), encodedSession(t, saves[0].Session))

			result, ok := complete.Result.(*agentv1.AuthoringChangeResult)
			require.True(t, ok)
			assert.Equal(t, snapshot.AuthoringRevision+1, result.GetRevisions().GetAuthoringRevision(),
				"the result reports the revision after the step")
		})
	}
}

// The SC-002 step: a terminal with ten menu items, a device with two
// transitions, and commands that run them, applied as one step.
func TestApplyAuthoringChangesAppliesTheWholeJ2StepAtOnce(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)
	changes := []*agentv1.AuthoringChange{putDevice(medCabinet()), putTerminal("t_med", "Терминал медотсека", 1, "МЕДОТСЕК")}
	changes = append(changes, j2MenuChanges(t)...)

	complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Медотсек", changes...)))

	require.False(t, complete.IsError(), "%v", complete.Error)
	saves := h.overseer.savedSessions()
	require.Len(t, saves, 1)
	terminal := terminalOf(&saves[0].Session, "t_med")
	require.NotNil(t, terminal)
	items := 0
	walkNodes(&terminal.Root, func(node *domain.ContentNode) {
		if node.ID != "root" {
			items++
		}
	})
	assert.GreaterOrEqual(t, items, 10)
	unlock := findDomainNode(&terminal.Root, "n_med_unlock")
	require.NotNil(t, unlock)
	assert.Equal(t, []domain.FacilityTransitionRequest{{DeviceID: "med-cabinet", TransitionID: "unlock"}},
		unlock.StateChange.FacilityAction.Transitions.Transitions)
	assert.Len(t, outcomeOf(t, complete.Result).GetEffects(), len(changes)+1,
		"one effect line per change and one for the new terminal's group")
}

// j2MenuChanges are the J2 menu: a log folder with three entries, a patient
// folder with five cards, and the unlock and lock commands.
func j2MenuChanges(t *testing.T) []*agentv1.AuthoringChange {
	t.Helper()
	command := func(id, name, transition string) domain.ContentNode {
		return domain.ContentNode{
			ID: id, Type: domain.NodeCommand, Name: name, Text: name + ": выполнено",
			StateChange: &domain.StateChangeConfig{
				CompletedName: name + " — выполнено", ConfirmationText: name + "?",
				FacilityAction: &domain.FacilityActionConfig{Transitions: &domain.FacilityTransitionList{
					Transitions: []domain.FacilityTransitionRequest{{DeviceID: "med-cabinet", TransitionID: transition}},
				}},
			},
		}
	}
	log := domain.ContentNode{ID: "n_med_log", Type: domain.NodeFolder, Name: "ЖУРНАЛ ГЛАВВРАЧА"}
	for index := range 3 {
		log.Children = append(log.Children, domain.ContentNode{
			ID: "n_med_log_" + strconv.Itoa(index+1), Type: domain.NodeEntry, Name: "ЗАПИСЬ " + strconv.Itoa(index+1),
			Description: "Запись главврача.",
		})
	}
	patients := domain.ContentNode{ID: "n_med_patients", Type: domain.NodeFolder, Name: "КАРТЫ ПАЦИЕНТОВ"}
	for index := range 5 {
		patients.Children = append(patients.Children, domain.ContentNode{
			ID: "n_med_patient_" + strconv.Itoa(index+1), Type: domain.NodeEntry, Name: "КАРТА " + strconv.Itoa(index+1),
			Description: "Карта пациента.",
		})
	}
	return []*agentv1.AuthoringChange{
		putNode(t, "t_med", "", nil, log),
		putNode(t, "t_med", "", nil, patients),
		putNode(t, "t_med", "", nil, command("n_med_unlock", "Разблокировать аптечный шкаф", "unlock")),
		putNode(t, "t_med", "", nil, command("n_med_lock", "Заблокировать аптечный шкаф", "lock")),
	}
}

func walkNodes(node *domain.ContentNode, visit func(*domain.ContentNode)) {
	visit(node)
	for index := range node.Children {
		walkNodes(&node.Children[index], visit)
	}
}

func TestApplyAuthoringChangesRefusesAnInvalidStepWithTheOverseerWording(t *testing.T) {
	t.Run("transition to a state that does not exist", func(t *testing.T) {
		snapshot := demoSnapshot(t)
		h := authoringHarness(t, snapshot)
		device := medCabinet()
		device.Transitions[0].DestinationStateId = "missing"

		complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Шкаф", putDevice(device))))

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
		assert.Empty(t, h.overseer.savedSessions(), "an invalid step saves nothing")
		require.NotEmpty(t, complete.Error.GetIssues())
		issue := complete.Error.GetIssues()[0]
		assert.Equal(t, "validation", issue.GetCode())
		assert.True(t, strings.HasPrefix(issue.GetMessage(), "Смотритель отклонит сессию: "), issue.GetMessage())
		assert.Contains(t, issue.GetMessage(), "missing")
		assert.Equal(t, "device", issue.GetEntityKind())
		assert.Equal(t, "med-cabinet", issue.GetEntityId())
		result, ok := complete.Result.(*agentv1.AuthoringChangeResult)
		require.True(t, ok)
		assert.Equal(t, complete.Error.GetIssues(), result.GetValidation(), "the result lists the issues too")
		assert.False(t, outcomeOf(t, complete.Result).GetApplied())
	})

	t.Run("an entry with a blank name names its terminal and node", func(t *testing.T) {
		snapshot := demoSnapshot(t)
		h := authoringHarness(t, snapshot)

		complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Запись",
			putNode(t, "t_demo2", "", nil, domain.ContentNode{ID: "n2_blank", Type: domain.NodeEntry, Name: "", Description: "x"}),
		)))

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
		require.NotEmpty(t, complete.Error.GetIssues())
		issue := complete.Error.GetIssues()[0]
		assert.Equal(t, "t_demo2", issue.GetTerminalId())
		assert.Equal(t, "n2_blank", issue.GetNodeId())
	})

	t.Run("deleting a referenced device is refused before asking", func(t *testing.T) {
		snapshot := demoSnapshot(t)
		h := authoringHarness(t, snapshot)

		result := h.call(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Дверь",
			&agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_DeleteDevice{
				DeleteDevice: &agentv1.DeleteDevice{DeviceId: "vault-door-main"},
			}},
		)), dialogOnly)

		require.NotNil(t, result.Complete, "invalid input never asks")
		complete := *result.Complete
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
		require.NotEmpty(t, complete.Error.GetFacilityIssues())
		assert.Equal(t, "device", complete.Error.GetFacilityIssues()[0].GetEntityKind())
		assert.Equal(t, "vault-door-main", complete.Error.GetFacilityIssues()[0].GetEntityId())
		var messages []string
		for _, issue := range complete.Error.GetIssues() {
			messages = append(messages, issue.GetMessage())
		}
		assert.Contains(t, messages,
			"Правка противоречит текущим данным локации. Проверьте связанные элементы и повторите. "+
				"Затронуто: устройство «Гермодверь Убежища 76».")
		assert.Empty(t, h.overseer.savedSessions())
	})

	t.Run("an App refusal keeps the App's issues", func(t *testing.T) {
		snapshot := demoSnapshot(t)
		h := authoringHarness(t, snapshot)
		h.overseer.saveResult = func(save AuthoringSave) domain.FacilityOperationResult {
			return domain.FacilityOperationResult{
				CorrelationID: save.CorrelationID, Failure: domain.FacilityFailureInvalidConfiguration,
				Issues: []domain.FacilityIssue{{
					Code: domain.FacilityFailureInvalidConfiguration, EntityKind: "terminal-transition",
				}},
			}
		}

		complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Лифт",
			putTerminal("t_demo_hack_2", "Терминал лифта", 2, ""),
		)))

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
		require.Len(t, complete.Error.GetFacilityIssues(), 1)
		assert.Equal(t, "terminal-transition", complete.Error.GetFacilityIssues()[0].GetEntityKind())
		require.Len(t, complete.Error.GetIssues(), 1)
		assert.Equal(t,
			"Настройка локации не прошла проверку. Исправьте последнюю правку или отмените её кнопкой «Отменить».",
			complete.Error.GetIssues()[0].GetMessage())
	})

	t.Run("an unknown target is refused whole", func(t *testing.T) {
		snapshot := demoSnapshot(t)
		h := authoringHarness(t, snapshot)

		complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Шаг",
			putTerminal("t_med", "Медотсек", 0, ""),
			deleteNode("t_demo2", "n2_missing"),
		)))

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, complete.Error.GetCode())
		assert.Contains(t, complete.Error.GetMessage(), "n2_missing")
		assert.Empty(t, h.overseer.savedSessions(), "nothing of the step is saved")
	})
}

// TestApplyAuthoringChangesRefusesANewTransitionAcrossGroupsBeforeAsking
// covers FR-017: App refuses a new terminal transition that leads to a
// terminal of another group, and a terminal the step creates gets a group of
// its own. The step is refused before the GM is asked, with the source
// terminal and command as the issue's target, and nothing is saved.
func TestApplyAuthoringChangesRefusesANewTransitionAcrossGroupsBeforeAsking(t *testing.T) {
	// The players see t_demo1, so a new command there would ask (rule A).
	snapshot := broadcastSnapshot(t, "t_demo1")
	h := authoringHarness(t, snapshot)
	transition := domain.ContentNode{
		ID: "n_to_med", Type: domain.NodeCommand, Name: "Открыть медотсек",
		TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "t_med"},
	}

	result := h.call(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Медотсек",
		putTerminal("t_med", "Медотсек", 0, ""),
		putNode(t, "t_demo1", "n_folder_actions", nil, transition),
	)), dialogOnly)

	require.NotNil(t, result.Complete, "a step App would refuse never asks")
	complete := *result.Complete
	require.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
	require.Len(t, complete.Error.GetIssues(), 1)
	issue := complete.Error.GetIssues()[0]
	assert.Equal(t, "t_demo1", issue.GetTerminalId(), "the issue targets the source terminal")
	assert.Equal(t, "n_to_med", issue.GetNodeId(), "the issue targets the command")
	assert.Equal(t, "terminal-transition", issue.GetEntityKind())
	assert.True(t, strings.HasPrefix(issue.GetMessage(), facilityFailureMessages[domain.FacilityFailureInvalidConfiguration]),
		"the issue keeps the Overseer's wording: %s", issue.GetMessage())
	assert.Contains(t, issue.GetMessage(), Quote("Открыть медотсек"))
	assert.Contains(t, issue.GetMessage(), Quote("Медотсек"))
	require.Len(t, complete.Error.GetFacilityIssues(), 1)
	assert.Equal(t, "terminal-transition", complete.Error.GetFacilityIssues()[0].GetEntityKind())
	assert.Empty(t, h.overseer.savedSessions(), "nothing is saved")
	assert.Empty(t, h.sink.events(recordConfirmation), "the GM is never asked")
}

// TestApplyAuthoringChangesLogsOnlySafeTargetIDs covers FR-057: Claude
// chooses the IDs of new items, so a step can name an item with any text.
// Its agent.request record keeps a valid ID and never the text.
func TestApplyAuthoringChangesLogsOnlySafeTargetIDs(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)
	const freeText = "засада у шлюза, пароль ВОЛТ"

	complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Медотсек",
		putTerminal("t_med", "Медотсек", 0, ""),
		putTerminal(freeText, "", 0, ""),
	)))

	require.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
	requests := h.sink.events(recordRequest)
	require.Len(t, requests, 1)
	assert.Equal(t, []string{"t_med", "<invalid-id>"}, requests[0].fields["target_ids"])
	for _, record := range h.sink.all() {
		assert.NotContains(t, fmt.Sprint(record.fields), "засада", "%s carries the free text", record.event)
	}
}

func TestApplyAuthoringChangesRefusesAStaleStepWithTheCurrentRevisionAndTheChangedItems(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)
	read := h.complete(t, "get_session_overview", `{}`)
	require.False(t, read.IsError())

	// The GM renames a terminal and an entry in the Overseer meanwhile.
	edited := domain.CloneSession(*snapshot.Session)
	terminalOf(&edited, "t_demo2").Name = "Аварийный пульт"
	findDomainNode(&terminalOf(&edited, "t_demo1").Root, "n_entry_vault_parameters").Name = "ПРОТОКОЛ"
	current := snapshot
	current.Session = &edited
	current.SessionRevision++
	current.AuthoringRevision++
	h.overseer.set(current)

	complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Пульт",
		putTerminal("t_demo2", "Пульт смотрителя", 5, ""),
	)))

	require.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
	assert.Contains(t, complete.Error.GetMessage(), "10", "the refusal names the current authoring revision")
	assert.Empty(t, h.overseer.savedSessions())
	result, ok := complete.Result.(*agentv1.AuthoringChangeResult)
	require.True(t, ok)
	assert.Equal(t, current.AuthoringRevision, result.GetRevisions().GetAuthoringRevision())
	type item struct{ terminal, node string }
	var changed []item
	for _, issue := range complete.Error.GetIssues() {
		changed = append(changed, item{issue.GetTerminalId(), issue.GetNodeId()})
	}
	assert.ElementsMatch(t, []item{{"t_demo2", ""}, {"t_demo1", "n_entry_vault_parameters"}}, changed,
		"the refusal lists exactly the changed items")

	t.Run("stale at the App", func(t *testing.T) {
		h.overseer.saveResult = func(save AuthoringSave) domain.FacilityOperationResult {
			return domain.FacilityOperationResult{
				CorrelationID: save.CorrelationID, Failure: domain.FacilityFailureStaleRevision,
				AuthoringRevision: current.AuthoringRevision + 1, Session: current.Session,
			}
		}
		complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(current.AuthoringRevision, "Пульт",
			putTerminal("t_demo2", "Пульт смотрителя", 5, ""),
		)))
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
	})
}

// TestConfirmedStepsGoneStaleListTheChangedItems covers T121 (FR-019): a
// step or a group replacement whose state changed while the GM was asked
// ends STALE with the current revision and the changed items, as a refusal
// before asking does.
func TestConfirmedStepsGoneStaleListTheChangedItems(t *testing.T) {
	snapshot := demoSnapshot(t)
	type item struct{ terminal, kind, id string }
	itemsOf := func(issues []*agentv1.ValidationIssue) []item {
		var items []item
		for _, issue := range issues {
			items = append(items, item{issue.GetTerminalId(), issue.GetEntityKind(), issue.GetEntityId()})
		}
		return items
	}
	confirmAfter := func(t *testing.T, tool, arguments string, change func(*domain.Session)) (Snapshot, Complete) {
		t.Helper()
		h := authoringHarness(t, snapshot)
		first := h.call(t, tool, arguments, dialogOnly)
		require.NotNil(t, first.InputRequired, "%s asks", tool)
		// The GM edits the session in the Overseer meanwhile.
		edited := domain.CloneSession(*snapshot.Session)
		change(&edited)
		current := snapshot
		current.Session = &edited
		current.SessionRevision++
		current.AuthoringRevision++
		h.overseer.set(current)

		result, err := h.svc.CallTool(t.Context(), ToolCall{
			Tool: tool, Arguments: json.RawMessage(arguments), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
		})
		require.NoError(t, err)
		require.NotNil(t, result.Complete)
		complete := *result.Complete
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcomeOf(t, complete.Result).GetConfirmation())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
		assert.Empty(t, h.overseer.savedSessions())
		assert.Empty(t, h.overseer.recordedGroupCalls())
		return current, complete
	}

	t.Run("apply_authoring_changes", func(t *testing.T) {
		arguments := argsOf(t, step(snapshot.AuthoringRevision, "Удаление", deleteNode("t_demo2", "n2_cmd_trace")))

		current, complete := confirmAfter(t, "apply_authoring_changes", arguments, func(session *domain.Session) {
			terminalOf(session, "t_demo1").Name = "Аварийный пульт"
		})

		assert.Contains(t, complete.Error.GetMessage(), strconv.FormatUint(current.AuthoringRevision, 10),
			"the refusal names the current authoring revision")
		assert.Equal(t, []item{{terminal: "t_demo1"}}, itemsOf(complete.Error.GetIssues()), "the refusal lists the changed items")
	})

	t.Run("replace_terminal_groups", func(t *testing.T) {
		arguments := argsOf(t, groupsRequest(snapshot.SessionRevision, mergedDemoGroups()...))

		current, complete := confirmAfter(t, "replace_terminal_groups", arguments, func(session *domain.Session) {
			*session = domain.EnsureTerminalGroups(*session)
			session.TerminalGroups[1].Name = "Оранжерея"
		})

		assert.Contains(t, complete.Error.GetMessage(), strconv.FormatUint(current.SessionRevision, 10),
			"the refusal names the current session revision")
		assert.Equal(t, []item{{kind: terminalGroupKind, id: "vault-76-greenhouse"}}, itemsOf(complete.Error.GetIssues()),
			"the refusal lists the changed groups")
	})
}

// TestConfirmationsWithdrawnByAStateChangeCarryTheCurrentState covers T130
// (US4/AC4, FR-019): a waiting authoring step or group replacement withdrawn
// through OnState, because the GM changed what it depends on, answers with
// the current state: the changed items, or the current groups.
func TestConfirmationsWithdrawnByAStateChangeCarryTheCurrentState(t *testing.T) {
	snapshot := demoSnapshot(t)
	withdrawAfter := func(t *testing.T, tool, arguments string, change func(*domain.Session)) (Snapshot, Complete) {
		t.Helper()
		h := authoringHarness(t, snapshot)
		first := h.call(t, tool, arguments, dialogOnly)
		require.NotNil(t, first.InputRequired, "%s asks", tool)
		edited := domain.CloneSession(*snapshot.Session)
		change(&edited)
		current := snapshot
		current.Session = &edited
		current.SessionRevision++
		current.AuthoringRevision++
		h.overseer.set(current)
		h.svc.OnState(current)

		result, err := h.svc.CallTool(t.Context(), ToolCall{
			Tool: tool, Arguments: json.RawMessage(arguments), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
		})
		require.NoError(t, err)
		require.NotNil(t, result.Complete)
		complete := *result.Complete
		assert.False(t, complete.IsError(), "a withdrawal is the GM's outcome, not an error")
		outcome := outcomeOf(t, complete.Result)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, outcome.GetConfirmation())
		assert.False(t, outcome.GetApplied())
		assert.Empty(t, h.overseer.savedSessions())
		assert.Empty(t, h.overseer.recordedGroupCalls())
		return current, complete
	}

	t.Run("apply_authoring_changes lists the changed items", func(t *testing.T) {
		arguments := argsOf(t, step(snapshot.AuthoringRevision, "Удаление", deleteNode("t_demo2", "n2_cmd_trace")))

		current, complete := withdrawAfter(t, "apply_authoring_changes", arguments, func(session *domain.Session) {
			terminalOf(session, "t_demo1").Name = "Аварийный пульт"
		})

		result, ok := complete.Result.(*agentv1.AuthoringChangeResult)
		require.True(t, ok, "result = %T", complete.Result)
		assert.Empty(t, result.GetValidation(), "changed items are not validation problems of the step")
		reason := result.GetOutcome().GetError()
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, reason.GetCode(), "the withdrawal says why")
		var terminals []string
		for _, issue := range reason.GetIssues() {
			terminals = append(terminals, issue.GetTerminalId())
		}
		assert.Equal(t, []string{"t_demo1"}, terminals, "the withdrawal names what changed")
		assert.Equal(t, current.AuthoringRevision, result.GetRevisions().GetAuthoringRevision())
	})

	t.Run("replace_terminal_groups returns the current groups", func(t *testing.T) {
		arguments := argsOf(t, groupsRequest(snapshot.SessionRevision, mergedDemoGroups()...))

		current, complete := withdrawAfter(t, "replace_terminal_groups", arguments, func(session *domain.Session) {
			*session = domain.EnsureTerminalGroups(*session)
			session.TerminalGroups[1].Name = "Оранжерея"
		})

		result, ok := complete.Result.(*agentv1.TerminalGroupsResult)
		require.True(t, ok, "result = %T", complete.Result)
		assert.Empty(t, cmp.Diff(terminalGroupsToProto(current.Session.TerminalGroups), result.GetTerminalGroups(), protocmp.Transform()),
			"the withdrawal carries the groups as they are now")
		reason := result.GetOutcome().GetError()
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, reason.GetCode(), "the withdrawal says why")
		require.Len(t, reason.GetIssues(), 1, "the withdrawal names the changed group")
		assert.Equal(t, "vault-76-greenhouse", reason.GetIssues()[0].GetEntityId())
		assert.Equal(t, current.SessionRevision, result.GetRevisions().GetSessionRevision())
	})
}

func TestApplyAuthoringChangesEnforcesTheSizeLimits(t *testing.T) {
	snapshot := demoSnapshot(t)
	bigSnapshot := demoSnapshot(t)
	for index := len(bigSnapshot.Session.Terminals); index < domain.MaxTerminals; index++ {
		id := "t_bulk_" + strconv.Itoa(index)
		bigSnapshot.Session.Terminals = append(bigSnapshot.Session.Terminals, domain.Terminal{
			ID: id, Name: id, Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT"},
		})
	}
	*bigSnapshot.Session = domain.EnsureTerminalGroups(*bigSnapshot.Session)
	deep := domain.ContentNode{ID: "n_deep_0", Type: domain.NodeFolder, Name: "0"}
	for depth := 1; depth < domain.MaxNodeDepth; depth++ {
		deep = domain.ContentNode{
			ID: "n_deep_" + strconv.Itoa(depth), Type: domain.NodeFolder, Name: strconv.Itoa(depth), Children: []domain.ContentNode{deep},
		}
	}
	many := make([]*agentv1.AuthoringChange, maxChangesPerStep+1)
	for index := range many {
		many[index] = putTerminal("t_demo2", "Пульт", 5, "")
	}
	tests := map[string]struct {
		snapshot  Snapshot
		request   *agentv1.ApplyAuthoringChangesRequest
		wantLimit string
	}{
		"changes per step": {snapshot: snapshot, request: step(snapshot.AuthoringRevision, "Шаг", many...), wantLimit: "changes"},
		"label": {
			snapshot:  snapshot,
			request:   step(snapshot.AuthoringRevision, strings.Repeat("ш", maxLabelRunes+1), putTerminal("t_demo2", "Пульт", 5, "")),
			wantLimit: "label",
		},
		"terminal count": {
			snapshot:  bigSnapshot,
			request:   step(bigSnapshot.AuthoringRevision, "Ещё", putTerminal("t_one_more", "Ещё один", 0, "")),
			wantLimit: "MaxTerminals",
		},
		"node depth": {
			snapshot:  snapshot,
			request:   step(snapshot.AuthoringRevision, "Глубоко", putNode(t, "t_demo2", "", nil, deep)),
			wantLimit: "MaxNodeDepth",
		},
		"name bytes": {
			snapshot:  snapshot,
			request:   step(snapshot.AuthoringRevision, "Имя", putTerminal("t_demo2", strings.Repeat("я", 129), 5, "")),
			wantLimit: "name",
		},
		"intro bytes": {
			snapshot:  snapshot,
			request:   step(snapshot.AuthoringRevision, "Приветствие", putTerminal("t_demo2", "Пульт", 5, strings.Repeat("a", 64<<10+1))),
			wantLimit: "intro",
		},
		"body bytes": {
			snapshot: snapshot,
			request: step(snapshot.AuthoringRevision, "Текст", putNode(t, "t_demo2", "", nil, domain.ContentNode{
				ID: "n2_huge", Type: domain.NodeEntry, Name: "ОГРОМНО", Description: strings.Repeat("a", 1<<20+1),
			})),
			wantLimit: "body",
		},
		"node ID bytes": {
			snapshot: snapshot,
			request: step(snapshot.AuthoringRevision, "Запись", putNode(t, "t_demo2", "", nil, domain.ContentNode{
				ID: strings.Repeat("n", 300), Type: domain.NodeEntry, Name: "ЗАПИСЬ",
			})),
			wantLimit: "id",
		},
		"facility state ID bytes": {
			snapshot:  snapshot,
			request:   step(snapshot.AuthoringRevision, "Шкаф", putDevice(longStateCabinet())),
			wantLimit: "id",
		},
		"facility name bytes": {
			snapshot: snapshot,
			request: step(snapshot.AuthoringRevision, "Шкаф", putDevice(func() *persistencev1.FacilityDevice {
				device := medCabinet()
				device.CustomKind = new(strings.Repeat("k", 300))
				return device
			}())),
			wantLimit: "name",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := authoringHarness(t, tt.snapshot)

			complete := h.complete(t, "apply_authoring_changes", argsOf(t, tt.request))

			require.True(t, complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_LIMIT_EXCEEDED, complete.Error.GetCode(), complete.Error.GetMessage())
			assert.Equal(t, tt.wantLimit, complete.Error.GetLimit())
			assert.Empty(t, h.overseer.savedSessions())
		})
	}
}

func TestApplyAuthoringChangesToAPreFeatureSessionSavesOnlyTheChangedItems(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "session", "testdata", "pre-agent-session.json"))
	require.NoError(t, err)
	session, err := domain.DecodeSession(raw)
	require.NoError(t, err)
	snapshot := Snapshot{Session: &session, SessionRevision: 4, AuthoringRevision: 2}
	h := authoringHarness(t, snapshot)
	log := *findDomainNode(&terminalOf(&session, "t81_gate").Root, "n81_log")
	log.Description = "Смена приняла пост в 07:00."

	complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(snapshot.AuthoringRevision, "Журнал",
		putNode(t, "t81_gate", "", nil, log),
	)))

	require.False(t, complete.IsError(), "%v", complete.Error)
	saves := h.overseer.savedSessions()
	require.Len(t, saves, 1)
	want := domain.CloneSession(session)
	findDomainNode(&terminalOf(&want, "t81_gate").Root, "n81_log").Description = "Смена приняла пост в 07:00."
	saved := encodedSession(t, saves[0].Session)
	assert.Equal(t, encodedSession(t, want), saved, "only the edited entry differs")
	for _, unknown := range []string{`"campaignNotes"`, `"legacyTheme": "amber"`, `"legacyColor": "green"`, `"legacyColor": "red"`, `"maintenanceLog"`} {
		assert.Contains(t, saved, unknown, "unknown fields stay")
	}
}

func TestApplyAuthoringChangesAsksDuringABroadcastOnlyWhenTheActiveViewChanges(t *testing.T) {
	visibleEntry := func(t *testing.T) *agentv1.AuthoringChange {
		node := *findDomainNode(&terminalOf(new(demoSession(t)), "t_demo1").Root, "n_entry_vault_parameters")
		node.Name = "ПРОТОКОЛ ВОЗРОЖДЕНИЯ 76"
		return putNode(t, "t_demo1", "n_folder_directives", nil, node)
	}
	tests := map[string]struct {
		changes func(t *testing.T) []*agentv1.AuthoringChange
		visible bool
	}{
		"an entry of another terminal": {
			changes: func(t *testing.T) []*agentv1.AuthoringChange {
				node := *findDomainNode(&terminalOf(new(demoSession(t)), "t_demo2").Root, "n2_entry_channel")
				node.Name = "КАНАЛ СВЯЗИ"
				return []*agentv1.AuthoringChange{putNode(t, "t_demo2", "", nil, node)}
			},
		},
		"a new terminal": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{putTerminal("t_med", "Медотсек", 1, "")}
			},
		},
		"a new unused device": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{putDevice(medCabinet())}
			},
		},
		"an entry the active terminal hides in the current device state": {
			changes: func(t *testing.T) []*agentv1.AuthoringChange {
				node := *findDomainNode(&terminalOf(new(demoSession(t)), "t_demo1").Root, "n_entry_open_route")
				node.Name = "МАРШРУТ ОТКРЫТ"
				node.Description = "Маршрут к станции открыт."
				parent := ""
				for _, folder := range terminalOf(new(demoSession(t)), "t_demo1").Root.Children {
					if findDomainNode(&folder, "n_entry_open_route") != nil {
						parent = folder.ID
					}
				}
				return []*agentv1.AuthoringChange{putNode(t, "t_demo1", parent, nil, node)}
			},
		},
		"a visible entry of the active terminal": {
			changes: func(t *testing.T) []*agentv1.AuthoringChange { return []*agentv1.AuthoringChange{visibleEntry(t)} },
			visible: true,
		},
		"the active terminal's intro text": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				session := demoSnapshot(t).Session
				terminal := terminalOf(session, "t_demo1")
				return []*agentv1.AuthoringChange{putTerminal("t_demo1", terminal.Name, int32(terminal.HackLevel), "НОВОЕ ПРИВЕТСТВИЕ")}
			},
			visible: true,
		},
		"the active terminal's hack level": {
			changes: func(*testing.T) []*agentv1.AuthoringChange {
				session := demoSnapshot(t).Session
				terminal := terminalOf(session, "t_demo1")
				return []*agentv1.AuthoringChange{putTerminal("t_demo1", terminal.Name, 3, terminal.IntroText)}
			},
			visible: true,
		},
		"a step with one visible change": {
			changes: func(t *testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{putTerminal("t_med", "Медотсек", 1, ""), visibleEntry(t)}
			},
			visible: true,
		},
		// T202: players read a command's output when they run it, as they
		// read an entry's text when they open it.
		"the output text of a visible command of the active terminal": {
			changes: func(t *testing.T) []*agentv1.AuthoringChange {
				return []*agentv1.AuthoringChange{commandOutput(t, "n_cmd_ordinary_1", "ТЕМПЕРАТУРА: −40°C")}
			},
			visible: true,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			snapshot := broadcastSnapshot(t, "t_demo1")
			h := authoringHarness(t, snapshot)
			arguments := argsOf(t, step(snapshot.AuthoringRevision, "Во время игры", tt.changes(t)...))

			first := h.call(t, "apply_authoring_changes", arguments, dialogOnly)

			if !tt.visible {
				require.NotNil(t, first.Complete, "an edit players cannot see now applies at once")
				require.False(t, first.Complete.IsError(), "%v", first.Complete.Error)
				assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED,
					outcomeOf(t, first.Complete.Result).GetConfirmation())
				assert.Len(t, h.overseer.savedSessions(), 1)
				return
			}
			require.NotNil(t, first.InputRequired, "an edit players see now waits for the GM")
			assert.Empty(t, h.overseer.savedSessions(), "nothing applies before the GM confirms")
			for _, line := range outcomeLinesOf(t, tt.changes(t)) {
				assert.Contains(t, first.InputRequired.Message, line, "the confirmation describes every change")
			}
		})
	}

	t.Run("the authored text of an executed command", func(t *testing.T) {
		snapshot := broadcastSnapshot(t, "t_demo1")
		terminal := terminalOf(snapshot.Session, "t_demo1")
		command := findDomainNode(&terminal.Root, "n_cmd_1")
		terminal.CommandStates = map[string]domain.CommandExecutionState{"n_cmd_1": {
			CompletedName:      command.StateChange.CompletedName,
			ResultText:         command.Text,
			EntryContentChange: command.StateChange.EntryContentChange,
		}}
		h := authoringHarness(t, snapshot)
		arguments := argsOf(t, step(snapshot.AuthoringRevision, "Текст", commandOutput(t, "n_cmd_1", "Новый текст ответа.")))

		first := h.call(t, "apply_authoring_changes", arguments, dialogOnly)

		require.NotNil(t, first.Complete, "players read the frozen result, so the edit applies at once")
		require.False(t, first.Complete.IsError(), "%v", first.Complete.Error)
		assert.Len(t, h.overseer.savedSessions(), 1)
	})

	t.Run("confirmed, the step applies once", func(t *testing.T) {
		snapshot := broadcastSnapshot(t, "t_demo1")
		h := authoringHarness(t, snapshot)

		message, complete := h.confirmCall(t, "apply_authoring_changes",
			argsOf(t, step(snapshot.AuthoringRevision, "Протокол", visibleEntry(t))), DecisionConfirm)

		assert.Contains(t, message, "«ПРОТОКОЛ ВОЗРОЖДЕНИЯ» → «ПРОТОКОЛ ВОЗРОЖДЕНИЯ 76»")
		require.False(t, complete.IsError(), "%v", complete.Error)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcomeOf(t, complete.Result).GetConfirmation())
		assert.Len(t, h.overseer.savedSessions(), 1)
	})
}

// commandOutput returns a put_node change that sets the output text of the
// demo command id in the actions folder of t_demo1.
func commandOutput(t *testing.T, id, text string) *agentv1.AuthoringChange {
	t.Helper()
	node := *findDomainNode(&terminalOf(new(demoSession(t)), "t_demo1").Root, id)
	node.Text = text
	return putNode(t, "t_demo1", "n_folder_actions", nil, node)
}

// outcomeLinesOf returns a substring each change's effect line contains: the
// node or terminal display name it changes.
func outcomeLinesOf(t *testing.T, changes []*agentv1.AuthoringChange) []string {
	t.Helper()
	var lines []string
	for _, change := range changes {
		switch c := change.GetChange().(type) {
		case *agentv1.AuthoringChange_PutTerminal:
			lines = append(lines, c.PutTerminal.GetTerminal().GetName())
		case *agentv1.AuthoringChange_PutNode:
			lines = append(lines, c.PutNode.GetNode().GetName())
		}
	}
	return lines
}

// T206 (contracts/agent-tools.md § Order of a confirmed call, step 1;
// FR-017): during a broadcast, a step that removes a terminal the broadcast
// keeps is refused at once with the Overseer's reason and that terminal as
// the target. The GM is never asked to confirm a step App would refuse.
func TestApplyAuthoringChangesRefusesRemovingALiveTerminalBeforeAsking(t *testing.T) {
	deleteTerminal := func(id string) *agentv1.AuthoringChange {
		return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_DeleteTerminal{
			DeleteTerminal: &agentv1.DeleteTerminal{TerminalId: id},
		}}
	}
	tests := map[string]struct {
		live       func(*Snapshot)
		terminalID string
	}{
		"the active terminal": {terminalID: "t_demo1"},
		"a terminal whose progress a switch preserved": {
			live:       func(s *Snapshot) { s.RuntimeTerminals = []string{"t_demo1", "t_demo_hack_2"} },
			terminalID: "t_demo_hack_2",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			snapshot := broadcastSnapshot(t, "t_demo1")
			if tt.live != nil {
				tt.live(&snapshot)
			}
			h := authoringHarness(t, snapshot)

			result := h.call(t, "apply_authoring_changes",
				argsOf(t, step(snapshot.AuthoringRevision, "Удаление", deleteTerminal(tt.terminalID))), dialogOnly)

			require.NotNil(t, result.Complete, "nothing is asked")
			require.True(t, result.Complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, result.Complete.Error.GetCode())
			// Every problem of the step, the live terminal first (FR-017):
			// removing t_demo1 also leaves t_demo2's return command without
			// its target.
			issues := result.Complete.Error.GetIssues()
			require.NotEmpty(t, issues)
			assert.Equal(t, tt.terminalID, issues[0].GetTerminalId())
			assert.Contains(t, issues[0].GetMessage(), "АКТИВНЫЙ ИЛИ СОХРАНЁННЫЙ ТЕРМИНАЛ НЕЛЬЗЯ УДАЛИТЬ")
			assert.Contains(t, issues[0].GetMessage(), terminalOf(snapshot.Session, tt.terminalID).Name)
			assert.Empty(t, h.overseer.savedSessions())
		})
	}

	t.Run("the active terminal reports the step's other problems too", func(t *testing.T) {
		snapshot := broadcastSnapshot(t, "t_demo1")
		h := authoringHarness(t, snapshot)

		complete := h.complete(t, "apply_authoring_changes",
			argsOf(t, step(snapshot.AuthoringRevision, "Удаление", deleteTerminal("t_demo1"))))

		issues := complete.Error.GetIssues()
		require.Len(t, issues, 2)
		assert.Contains(t, issues[0].GetMessage(), "АКТИВНЫЙ ИЛИ СОХРАНЁННЫЙ ТЕРМИНАЛ НЕЛЬЗЯ УДАЛИТЬ")
		// T229: in the Overseer's words, on the terminal being deleted.
		assert.Equal(t, "t_demo1", issues[1].GetTerminalId())
		assert.Contains(t, issues[1].GetMessage(), "ТЕРМИНАЛ ИСПОЛЬЗУЕТСЯ КОМАНДАМИ ПЕРЕХОДА: ")
		assert.Contains(t, issues[1].GetMessage(), "Вернуться к локальному пульту", "names the return command that would lose its target")
	})

	// Independent check of Phase 20: App refuses only terminals with a
	// runtime, and the Overseer only the active one and a waiting switch's
	// source, so a terminal on the «НАЗАД» route alone may go.
	t.Run("a terminal only on the «НАЗАД» route still asks", func(t *testing.T) {
		snapshot := broadcastSnapshot(t, "t_demo1")
		snapshot.ReturnRoute = []string{"t_demo_hack_2"}
		h := authoringHarness(t, snapshot)

		result := h.call(t, "apply_authoring_changes",
			argsOf(t, step(snapshot.AuthoringRevision, "Удаление", deleteTerminal("t_demo_hack_2"))), dialogOnly)

		require.NotNil(t, result.InputRequired, "a deletion always asks")
	})

	// Independent check of Phase 20 (FR-037): the GM showing the terminal
	// while its deletion waits withdraws the deletion, which App would
	// refuse.
	t.Run("withdrawn when the terminal goes live meanwhile", func(t *testing.T) {
		snapshot := broadcastSnapshot(t, "t_demo1")
		h := authoringHarness(t, snapshot)
		asked := h.call(t, "apply_authoring_changes",
			argsOf(t, step(snapshot.AuthoringRevision, "Удаление", deleteTerminal("t_demo_hack_2"))), dialogOnly)
		require.NotNil(t, asked.InputRequired)

		shown := broadcastSnapshot(t, "t_demo_hack_2")
		h.overseer.set(shown)
		h.svc.OnState(shown)

		p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
		assert.Empty(t, h.overseer.savedSessions())
		// Code review: the authoring revision did not change, so the reason
		// is the live terminal, not a session to reread.
		reason := outcomeOf(t, h.svc.resultOf(p).Result).GetError()
		assert.Contains(t, reason.GetMessage(), liveTerminalMessage+": «")
		assert.NotContains(t, reason.GetMessage(), "Перечитайте")
		require.Len(t, reason.GetIssues(), 1)
		assert.Equal(t, "t_demo_hack_2", reason.GetIssues()[0].GetTerminalId())
	})

	// Second code review: a state read while the session closes can show
	// the broadcast without the session; the withdrawal still names the
	// terminal instead of failing.
	t.Run("withdrawn while the session closes", func(t *testing.T) {
		snapshot := broadcastSnapshot(t, "t_demo1")
		h := authoringHarness(t, snapshot)
		asked := h.call(t, "apply_authoring_changes",
			argsOf(t, step(snapshot.AuthoringRevision, "Удаление", deleteTerminal("t_demo_hack_2"))), dialogOnly)
		require.NotNil(t, asked.InputRequired)

		closing := broadcastSnapshot(t, "t_demo_hack_2")
		closing.Session = nil
		h.overseer.set(closing)
		h.svc.OnState(closing)

		p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
		reason := outcomeOf(t, h.svc.resultOf(p).Result).GetError()
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, reason.GetCode())
		assert.Contains(t, reason.GetMessage(), liveTerminalMessage+": «t_demo_hack_2».")
	})
}

func TestApplyAuthoringChangesDeletionsAlwaysNeedConfirmation(t *testing.T) {
	snapshot := demoSnapshot(t)
	arguments := argsOf(t, step(snapshot.AuthoringRevision, "Удаление", deleteNode("t_demo2", "n2_cmd_trace")))

	t.Run("declined", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		message, complete := h.confirmCall(t, "apply_authoring_changes", arguments, DecisionDecline)
		assert.Contains(t, message, "Терминал смотрителя — аварийный удалённый доступ")
		require.False(t, complete.IsError())
		outcome := outcomeOf(t, complete.Result)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcome.GetConfirmation())
		assert.False(t, outcome.GetApplied())
		assert.Empty(t, h.overseer.savedSessions())
	})

	t.Run("confirmed after the session changed", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		first := h.call(t, "apply_authoring_changes", arguments, dialogOnly)
		require.NotNil(t, first.InputRequired)
		changed := snapshot
		changed.AuthoringRevision++
		h.overseer.set(changed)
		result, err := h.svc.CallTool(t.Context(), ToolCall{
			Tool: "apply_authoring_changes", Arguments: json.RawMessage(arguments), Capabilities: dialogOnly,
			Continuation: &Continuation{ConfirmationID: first.InputRequired.ConfirmationID, Decision: DecisionConfirm},
		})
		require.NoError(t, err)
		require.True(t, result.Complete.IsError())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE, outcomeOf(t, result.Complete.Result).GetConfirmation())
		assert.Empty(t, h.overseer.savedSessions())
	})

	t.Run("a client without dialogs or tasks", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		complete := h.complete(t, "apply_authoring_changes", arguments)
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_CONFIRMATION_UNSUPPORTED, complete.Error.GetCode())
		assert.Empty(t, h.overseer.savedSessions())
	})
}

// A put that drops part of an item deletes that part, so it waits for the
// GM like a delete_* change (FR-033, rule D); a put that keeps every part
// applies at once outside a broadcast.
func TestApplyAuthoringChangesDroppingPartOfAnItemIsADeletion(t *testing.T) {
	putCondition := func(condition *persistencev1.DiagnosticCondition) *agentv1.AuthoringChange {
		return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutCondition{PutCondition: &agentv1.PutCondition{Condition: condition}}}
	}
	putProgram := func(program *persistencev1.RecoveryProgram) *agentv1.AuthoringChange {
		return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_PutRecoveryProgram{
			PutRecoveryProgram: &agentv1.PutRecoveryProgram{Program: program},
		}}
	}
	channel := func(t *testing.T) domain.ContentNode {
		return domain.CloneContentNode(*findDomainNode(&terminalOf(new(demoSession(t)), "t_demo2").Root, "n2_entry_channel"))
	}
	// evacuation opens the vault door and sounds the alarm, and is named
	// «Выход уже открыт» once the door is open.
	evacuation := func(t *testing.T) domain.ContentNode {
		return domain.CloneContentNode(*findDomainNode(&terminalOf(new(demoSession(t)), "t_demo1").Root, "n_cmd_open_evacuation"))
	}
	// airRecovery runs the recovery program «air-recovery-76».
	airRecovery := func(t *testing.T) domain.ContentNode {
		return domain.CloneContentNode(*findDomainNode(&terminalOf(new(demoSession(t)), "t_demo1").Root, "n_cmd_air_recovery"))
	}
	command := func(t *testing.T, terminalID, id string) domain.ContentNode {
		return domain.CloneContentNode(*findDomainNode(&terminalOf(new(demoSession(t)), terminalID).Root, id))
	}
	assignments := func(node *domain.ContentNode) *[]domain.FacilityTransitionRequest {
		return &node.StateChange.FacilityAction.Transitions.Transitions
	}
	tests := map[string]struct {
		change func(t *testing.T) *agentv1.AuthoringChange
		// session, when set, edits the open session first.
		session func(*domain.Session)
		deletes bool
		effect  string
	}{
		"put_condition dropping a recovery path": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				fault := persistedDemoCondition(t, "door-offline")
				fault.Recovery = fault.GetRecovery()[:1]
				return putCondition(fault)
			},
			deletes: true,
			effect:  "удалить путь восстановления",
		},
		"put_condition keeping its recovery paths": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				fault := persistedDemoCondition(t, "door-offline")
				fault.Name = "Контроллер гермодвери молчит"
				return putCondition(fault)
			},
		},
		"put_recovery_program dropping a transition": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				recovery := persistedDemoRecoveryProgram(t, "network-recovery-76")
				recovery.Transitions = recovery.GetTransitions()[:1]
				return putProgram(recovery)
			},
			deletes: true,
			effect:  "удалить шаг",
		},
		"put_recovery_program keeping its transitions": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				recovery := persistedDemoRecoveryProgram(t, "network-recovery-76")
				recovery.Name = "СЕТЬ-76/Б"
				return putProgram(recovery)
			},
		},
		"put_node dropping an entry block": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := channel(t)
				node.Blocks = slices.DeleteFunc(node.Blocks, func(block domain.EntryContentBlock) bool { return block.ID == "b2_channel_note" })
				return putNode(t, "t_demo2", "", nil, node)
			},
			deletes: true,
			effect:  "удалить блок 2: «УДАЛЁННОЕ ЗЕРКАЛО",
		},
		"put_node keeping its entry blocks": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := channel(t)
				node.Name = "КАНАЛ СВЯЗИ"
				return putNode(t, "t_demo2", "", nil, node)
			},
		},
		"put_node dropping a state-dependent name": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := evacuation(t)
				node.FacilityNameVariants = nil
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
			deletes: true,
			effect:  "«Выход уже открыт» → нет",
		},
		"put_node adding a state-dependent name": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := evacuation(t)
				node.FacilityNameVariants = append(node.FacilityNameVariants, domain.FacilityTextVariant{
					When: domain.FacilityStateEquality{DeviceID: "vault-door-main", StateID: "sealed"}, Text: "Открыть выход",
				})
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
		},
		"put_node dropping a state-dependent text": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := channel(t)
				node.Blocks[0].FacilityTextVariants = nil
				return putNode(t, "t_demo2", "", nil, node)
			},
			deletes: true,
			effect:  "«СЛУЖЕБНАЯ СЕТЬ: СОЕДИНЕНИЕ ВОССТАНОВЛЕНО» → нет",
		},
		"put_node adding a state-dependent text": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := channel(t)
				node.Blocks[1].FacilityTextVariants = append(node.Blocks[1].FacilityTextVariants, domain.FacilityTextVariant{
					When: domain.FacilityStateEquality{DeviceID: "network-overseer", StateID: "connected"}, Text: "Ретрансляторы снова на связи.",
				})
				return putNode(t, "t_demo2", "", nil, node)
			},
		},
		"put_node dropping a transition assignment": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := evacuation(t)
				*assignments(&node) = (*assignments(&node))[:1]
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
			deletes: true,
			effect:  "переход «Подать сигнал эвакуации» устройства «Сигнал эвакуации» →",
		},
		"put_node adding a transition assignment": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := evacuation(t)
				*assignments(&node) = append(*assignments(&node), domain.FacilityTransitionRequest{DeviceID: "robot-pod-atrium", TransitionID: "deploy"})
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
		},
		"put_node dropping its recovery program": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := airRecovery(t)
				node.StateChange.FacilityAction = &domain.FacilityActionConfig{Transitions: &domain.FacilityTransitionList{
					Transitions: []domain.FacilityTransitionRequest{{DeviceID: "ventilation-main", TransitionID: "purge"}},
				}}
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
			deletes: true,
			effect:  "программа восстановления «ВОЗДУХ-76» →",
		},
		"put_condition dropping an effect": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				fault := persistedDemoCondition(t, "door-offline")
				fault.Effects = fault.GetEffects()[:1]
				return putCondition(fault)
			},
			deletes: true,
			effect:  "последствия: блокирует выполнение команд; показывает пункт",
		},
		"put_condition adding an effect": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				fault := persistedDemoCondition(t, "door-offline")
				fault.Effects = append(fault.Effects, &persistencev1.DiagnosticEffect{
					Effect: &persistencev1.DiagnosticEffect_DisplayInstability{DisplayInstability: &persistencev1.DisplayInstabilityEffect{}},
				})
				return putCondition(fault)
			},
		},
		"put_node dropping its entry-content change": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := evacuation(t)
				node.StateChange.EntryContentChange = nil
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
			deletes: true,
			effect:  "блок после выполнения: блок «b_vault_shutdown_body»",
		},
		"put_node moving its entry-content change to another block": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := evacuation(t)
				node.StateChange.EntryContentChange.BlockID = "b_vault_alarm_status"
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
			deletes: true,
			effect:  "блок после выполнения: блок «b_vault_shutdown_body»",
		},
		"put_node rewriting its entry-content change": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := evacuation(t)
				node.StateChange.EntryContentChange.CompletedText = "ВЫХОД ОТКРЫТ"
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
		},
		"put_node adding an entry-content change": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := airRecovery(t)
				node.StateChange.EntryContentChange = &domain.EntryContentChange{
					BlockID: "b_vault_alarm_status", CompletedText: "ВОЗДУХ ОЧИЩЕН",
				}
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
		},
		"put_node dropping its terminal transition": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := command(t, "t_demo1", "n_cmd_state_change_1")
				node.TerminalTransition = nil
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
			deletes: true,
			effect:  "действие: переход на терминал",
		},
		"put_node retargeting its terminal transition": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := command(t, "t_demo1", "n_cmd_state_change_1")
				node.TerminalTransition = &domain.TerminalTransitionConfig{TargetTerminalID: "t_demo_hack_1"}
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
			// App refuses a new transition into another group, so the new
			// target shares the console's group.
			session: func(session *domain.Session) {
				session.TerminalGroups = []domain.TerminalGroup{
					{ID: "vault-76-overseer-console", Name: "Пульт", TerminalIDs: []string{"t_demo1", "t_demo2", "t_demo_hack_1"}},
					{ID: "vault-76-freight-lift", Name: "Лифт", TerminalIDs: []string{"t_demo_hack_2"}},
					{ID: "vault-76-outer-security", Name: "Пост", TerminalIDs: []string{"t_demo_hack_3"}},
					{ID: "atlas-76-relay", Name: "Ретранслятор", TerminalIDs: []string{"t_demo_hack_4"}},
				}
			},
			deletes: true,
			effect:  "действие: переход на терминал «Терминал смотрителя — аварийный удалённый доступ» → переход на терминал",
		},
		"put_node adding a terminal transition": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := command(t, "t_demo2", "n2_cmd_trace")
				node.TerminalTransition = &domain.TerminalTransitionConfig{TargetTerminalID: "t_demo1"}
				return putNode(t, "t_demo2", "", nil, node)
			},
		},
		"put_node dropping its visibility rule": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := command(t, "t_demo1", "n_entry_open_route")
				node.VisibleWhen = nil
				return putNode(t, "t_demo1", "n_folder_directives", nil, node)
			},
			deletes: true,
			effect:  "видна при: «Гермодверь Убежища 76» = «Открыта» → всегда",
		},
		"put_node changing its visibility rule": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := command(t, "t_demo1", "n_entry_open_route")
				node.VisibleWhen = &domain.FacilityStateEquality{DeviceID: "vault-door-main", StateID: "sealed"}
				return putNode(t, "t_demo1", "n_folder_directives", nil, node)
			},
		},
		"put_node adding a visibility rule": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := channel(t)
				node.VisibleWhen = &domain.FacilityStateEquality{DeviceID: "network-overseer", StateID: "connected"}
				return putNode(t, "t_demo2", "", nil, node)
			},
		},
		"put_node dropping its availability rule": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := evacuation(t)
				node.AvailableWhen = nil
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
			deletes: true,
			effect:  "доступна при: «Резервная сеть Убежища 76» = «В работе» → всегда",
		},
		"put_node adding an availability rule": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				node := command(t, "t_demo1", "n_cmd_1")
				node.AvailableWhen = &domain.FacilityStateEquality{DeviceID: "power-grid-main", StateID: "online"}
				return putNode(t, "t_demo1", "n_folder_actions", nil, node)
			},
		},
		"put_device dropping a transition's precondition": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				return putDemoVaultDoorOpening(t, func(transition *persistencev1.FacilityDeviceTransition) { transition.Preconditions = nil })
			},
			deletes: true,
			effect:  "переход «Открыть гермодверь»: условия: «Резервная сеть Убежища 76» = «В работе» → нет",
		},
		"put_device replacing a precondition with one on another device": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				return putDemoVaultDoorOpening(t, func(transition *persistencev1.FacilityDeviceTransition) {
					transition.Preconditions = []*persistencev1.FacilityStateEquality{
						{DeviceId: "network-overseer", StateId: "connected"},
					}
				})
			},
			deletes: true,
			effect:  "→ «Служебная сеть Смотрителя» = «Подключена»",
		},
		"put_device adding a transition precondition": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				return putDemoVaultDoorOpening(t, func(transition *persistencev1.FacilityDeviceTransition) {
					transition.Preconditions = append(transition.Preconditions,
						&persistencev1.FacilityStateEquality{DeviceId: "network-overseer", StateId: "connected"})
				})
			},
		},
		"put_device changing the state a precondition needs": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				return putDemoVaultDoorOpening(t, func(transition *persistencev1.FacilityDeviceTransition) {
					transition.Preconditions[0].StateId = "offline"
				})
			},
		},
		"put_device dropping a transition's fault effect": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				return putDemoVaultDoorOpening(t, func(transition *persistencev1.FacilityDeviceTransition) { transition.ConditionEffects = nil })
			},
			deletes: true,
			effect:  "переход «Открыть гермодверь»: неисправности: выключает «Контроллер гермодвери не отвечает» → нет",
		},
		"put_device adding a transition fault effect": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				return putDemoVaultDoorOpening(t, func(transition *persistencev1.FacilityDeviceTransition) {
					transition.ConditionEffects = append(transition.ConditionEffects,
						&persistencev1.FacilityConditionEffect{ConditionId: "network-isolated"})
				})
			},
		},
		"put_device turning a transition's fault effect on": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				return putDemoVaultDoorOpening(t, func(transition *persistencev1.FacilityDeviceTransition) {
					transition.ConditionEffects[0].Active = true
				})
			},
			// The opening no longer clears the fault, so the fault's
			// recovery path through it goes, as in the Overseer (T237).
			deletes: true,
			effect:  "Неисправность «Контроллер гермодвери не отвечает»: удалить путь восстановления — ",
		},
		"put_node replacing a folder's children without one": {
			change: func(t *testing.T) *agentv1.AuthoringChange {
				folder := domain.CloneContentNode(*findDomainNode(&terminalOf(new(demoSession(t)), "t_demo1").Root, "n_folder_directives"))
				folder.Children = folder.Children[1:]
				change := putNode(t, "t_demo1", "", nil, folder)
				change.GetPutNode().ReplaceChildren = true
				return change
			},
			deletes: true,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			snapshot := demoSnapshot(t)
			if tt.session != nil {
				tt.session(snapshot.Session)
			}
			h := authoringHarness(t, snapshot)
			arguments := argsOf(t, step(snapshot.AuthoringRevision, "Правка", tt.change(t)))

			first := h.call(t, "apply_authoring_changes", arguments, dialogOnly)

			if !tt.deletes {
				require.NotNil(t, first.Complete, "a put that keeps every part applies at once")
				require.False(t, first.Complete.IsError(), "%v", first.Complete.Error)
				assert.Len(t, h.overseer.savedSessions(), 1)
				return
			}
			require.NotNil(t, first.InputRequired, "a put that drops a part waits for the GM; got %+v", first.Complete)
			assert.Contains(t, first.InputRequired.Message, tt.effect, "the confirmation names what is dropped")
			assert.Empty(t, h.overseer.savedSessions(), "nothing applies before the GM confirms")
		})
	}
}

// persistedDemoCondition returns the fault id of the persisted demo session.
func persistedDemoCondition(t *testing.T, id string) *persistencev1.DiagnosticCondition {
	t.Helper()
	for _, condition := range persistedDemo(t, demoSnapshot(t)).GetFacility().GetConditions() {
		if condition.GetId() == id {
			return condition
		}
	}
	t.Fatalf("no condition %q", id)
	return nil
}

// persistedDemoRecoveryProgram returns the recovery program id of the
// persisted demo session.
func persistedDemoRecoveryProgram(t *testing.T, id string) *persistencev1.RecoveryProgram {
	t.Helper()
	for _, program := range persistedDemo(t, demoSnapshot(t)).GetFacility().GetRecoveryPrograms() {
		if program.GetId() == id {
			return program
		}
	}
	t.Fatalf("no recovery program %q", id)
	return nil
}

// putDemoVaultDoorOpening puts the demo vault door with its «Открыть
// гермодверь» edited by changed. The opening needs the backup grid «В
// работе» and clears the fault «Контроллер гермодвери не отвечает».
func putDemoVaultDoorOpening(t *testing.T, changed func(*persistencev1.FacilityDeviceTransition)) *agentv1.AuthoringChange {
	t.Helper()
	device := persistedDemo(t, demoSnapshot(t)).GetFacility().GetDevices()[1]
	require.Equal(t, "vault-door-main", device.GetId())
	for _, transition := range device.GetTransitions() {
		if transition.GetId() == "open" {
			changed(transition)
		}
	}
	return putDevice(device)
}

func TestApplyAuthoringChangesRefusesAMalformedStep(t *testing.T) {
	snapshot := demoSnapshot(t)
	tests := map[string]*agentv1.ApplyAuthoringChangesRequest{
		"no changes":   step(snapshot.AuthoringRevision, "Пусто"),
		"blank label":  step(snapshot.AuthoringRevision, "  ", putTerminal("t_med", "Медотсек", 0, "")),
		"empty change": step(snapshot.AuthoringRevision, "Шаг", &agentv1.AuthoringChange{}),
		"node without a terminal": step(snapshot.AuthoringRevision, "Шаг", &agentv1.AuthoringChange{
			Change: &agentv1.AuthoringChange_PutNode{PutNode: &agentv1.PutNode{
				Node: &persistencev1.ContentNode{Id: "n", Name: "N"},
			}},
		}),
		"deleting the root folder": step(snapshot.AuthoringRevision, "Шаг", deleteNode("t_demo2", "root")),
		"moving a folder into itself": step(snapshot.AuthoringRevision, "Шаг", putNode(t, "t_demo1", "n_folder_directives", nil, domain.ContentNode{
			ID: "n_folder_directives", Type: domain.NodeFolder, Name: "ДИРЕКТИВЫ",
		})),
	}
	for name, request := range tests {
		t.Run(name, func(t *testing.T) {
			h := authoringHarness(t, snapshot)
			complete := h.complete(t, "apply_authoring_changes", argsOf(t, request))
			require.True(t, complete.IsError())
			assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, complete.Error.GetCode(), complete.Error.GetMessage())
			assert.Empty(t, h.overseer.savedSessions())
		})
	}

	t.Run("no session", func(t *testing.T) {
		h := authoringHarness(t, Snapshot{})
		complete := h.complete(t, "apply_authoring_changes", argsOf(t, step(0, "Шаг", putTerminal("t_med", "Медотсек", 0, ""))))
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION, complete.Error.GetCode())
	})
}

func groupsRequest(sessionRevision uint64, groups ...*persistencev1.TerminalGroup) *agentv1.ReplaceTerminalGroupsRequest {
	return &agentv1.ReplaceTerminalGroupsRequest{BasedOnSessionRevision: sessionRevision, TerminalGroups: groups}
}

// renamedDemoGroups renames the greenhouse group and keeps every group.
func renamedDemoGroups() []*persistencev1.TerminalGroup {
	return []*persistencev1.TerminalGroup{
		{Id: "vault-76-overseer-console", Name: "Центральный терминал Смотрителя 76", TerminalIds: []string{"t_demo1", "t_demo2"}},
		{Id: "vault-76-greenhouse", Name: "Теплица", TerminalIds: []string{"t_demo_hack_1"}},
		{Id: "vault-76-freight-lift", Name: "Терминал грузового лифта Г-2", TerminalIds: []string{"t_demo_hack_2"}},
		{Id: "vault-76-outer-security", Name: "Терминал внешнего поста 76", TerminalIds: []string{"t_demo_hack_3"}},
		{Id: "atlas-76-relay", Name: "Терминал ретранслятора АТЛАС-76", TerminalIds: []string{"t_demo_hack_4"}},
	}
}

// mergedDemoGroups joins the freight lift into the greenhouse group, which
// removes the freight lift's own group.
func mergedDemoGroups() []*persistencev1.TerminalGroup {
	return []*persistencev1.TerminalGroup{
		{Id: "vault-76-overseer-console", Name: "Пульт смотрителя", TerminalIds: []string{"t_demo1", "t_demo2"}},
		{Id: "vault-76-greenhouse", Name: "Теплица и лифт", TerminalIds: []string{"t_demo_hack_1", "t_demo_hack_2"}},
		{Id: "vault-76-outer-security", Name: "Внешняя охрана", TerminalIds: []string{"t_demo_hack_3"}},
		{Id: "atlas-76-relay", Name: "АТЛАС-76", TerminalIds: []string{"t_demo_hack_4"}},
	}
}

func TestReplaceTerminalGroupsAppliesAtOnceOutsideABroadcast(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)

	complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, renamedDemoGroups()...)))

	require.False(t, complete.IsError(), "%v", complete.Error)
	outcome := outcomeOf(t, complete.Result)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_NOT_REQUIRED, outcome.GetConfirmation())
	assert.True(t, outcome.GetApplied())
	assert.Contains(t, outcome.GetEffects(), "Группа: «Терминал теплицы 76» → «Теплица»")
	calls := h.overseer.recordedGroupCalls()
	require.Len(t, calls, 1)
	assert.Equal(t, snapshot.SessionRevision, calls[0].sessionRevision)
	assert.Equal(t, snapshot.CoordinationRevision(), calls[0].coordinationRevision)
	assert.Len(t, calls[0].groups, 5)
	result, ok := complete.Result.(*agentv1.TerminalGroupsResult)
	require.True(t, ok)
	assert.Len(t, result.GetTerminalGroups(), 5)
}

// TestReplaceTerminalGroupsDescribesAReorder covers FR-034 for the group
// order the Overseer lists: a replacement that only reorders the groups
// describes the order before and after, with the groups' names.
func TestReplaceTerminalGroupsDescribesAReorder(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)
	groups := renamedDemoGroups()
	groups[1].Name = "Терминал теплицы 76"
	groups[0], groups[1] = groups[1], groups[0]

	complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, groups...)))

	require.False(t, complete.IsError(), "%v", complete.Error)
	assert.Equal(t, []string{
		"Порядок групп: «Центральный терминал Смотрителя 76», «Терминал теплицы 76», «Терминал грузового лифта Г-2», " +
			"«Терминал внешнего поста 76», «Терминал ретранслятора АТЛАС-76» → «Терминал теплицы 76», " +
			"«Центральный терминал Смотрителя 76», «Терминал грузового лифта Г-2», «Терминал внешнего поста 76», " +
			"«Терминал ретранслятора АТЛАС-76»",
	}, outcomeOf(t, complete.Result).GetEffects())
}

// A replacement that removes a group deletes it, so it waits for the GM
// even outside a broadcast (FR-033, rule D).
func TestReplaceTerminalGroupsRemovingAGroupAlwaysAsks(t *testing.T) {
	snapshot := demoSnapshot(t)
	arguments := argsOf(t, groupsRequest(snapshot.SessionRevision, mergedDemoGroups()...))

	t.Run("confirmed", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		message, complete := h.confirmCall(t, "replace_terminal_groups", arguments, DecisionConfirm)

		assert.Contains(t, message, "Удалить группу «Терминал грузового лифта Г-2»")
		require.False(t, complete.IsError(), "%v", complete.Error)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcomeOf(t, complete.Result).GetConfirmation())
		assert.Len(t, h.overseer.recordedGroupCalls(), 1)
	})

	t.Run("declined", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		_, complete := h.confirmCall(t, "replace_terminal_groups", arguments, DecisionDecline)

		require.False(t, complete.IsError())
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED, outcomeOf(t, complete.Result).GetConfirmation())
		assert.Empty(t, h.overseer.recordedGroupCalls(), "nothing changes before the GM confirms")
	})
}

// A replacement decided on one copy of a session never reaches another copy
// opened meanwhile, whose session revision restarted alike: the open
// document withdraws the waiting replacement, and the App call names the
// document it was decided on (FR-029).
func TestReplaceTerminalGroupsStaysOnItsDocument(t *testing.T) {
	snapshot := demoSnapshot(t)
	snapshot.Document = 4

	t.Run("another copy withdraws it", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		asked := h.call(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, mergedDemoGroups()...)), dialogOnly)
		require.NotNil(t, asked.InputRequired, "removing a group asks")

		copied := openCopy(snapshot)
		h.overseer.set(copied)
		h.svc.OnState(copied)

		p := h.svc.confirmation(asked.InputRequired.ConfirmationID)
		assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, h.svc.outcomeOf(p))
		assert.Empty(t, h.overseer.recordedGroupCalls(), "nothing reaches the copy")
	})

	t.Run("the App call names the document", func(t *testing.T) {
		h := authoringHarness(t, snapshot)

		complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, renamedDemoGroups()...)))

		require.False(t, complete.IsError(), "%v", complete.Error)
		calls := h.overseer.recordedGroupCalls()
		require.Len(t, calls, 1)
		assert.Equal(t, snapshot.Document, calls[0].document)
	})

	t.Run("a replacement read on another copy is stale before asking", func(t *testing.T) {
		h := authoringHarness(t, openCopy(snapshot))
		request := groupsRequest(snapshot.SessionRevision, mergedDemoGroups()...)
		request.BasedOnDocument = new(snapshot.Document)

		result := h.call(t, "replace_terminal_groups", argsOf(t, request), dialogOnly)

		require.NotNil(t, result.Complete, "a replacement read on another copy never asks")
		requireRefusal(t, *result.Complete, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE)
		assert.Contains(t, result.Complete.Error.GetMessage(), "документ")
		assert.Empty(t, h.overseer.recordedGroupCalls(), "nothing reaches the copy")
	})

	t.Run("a replacement read on the open document applies", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		request := groupsRequest(snapshot.SessionRevision, renamedDemoGroups()...)
		request.BasedOnDocument = new(snapshot.Document)

		complete := h.complete(t, "replace_terminal_groups", argsOf(t, request))

		require.False(t, complete.IsError(), "%v", complete.Error)
		require.Len(t, h.overseer.recordedGroupCalls(), 1)
		assert.Equal(t, snapshot.Document, h.overseer.recordedGroupCalls()[0].document)
		assert.Equal(t, snapshot.Document, complete.Result.(*agentv1.TerminalGroupsResult).GetRevisions().GetDocument(),
			"the result names the document it reflects")
	})

	t.Run("App's refusal on another copy is stale", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		h.overseer.groupResult = func(groupCall) (TerminalGroupsReplacement, error) {
			// The copy opened between the guard's check and App's lock.
			h.overseer.set(openCopy(snapshot))
			return TerminalGroupsReplacement{}, errors.New("the session changed after the replacement was decided")
		}

		complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, renamedDemoGroups()...)))

		require.NotNil(t, complete.Error)
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
	})
}

func TestReplaceTerminalGroupsAsksDuringABroadcast(t *testing.T) {
	snapshot := broadcastSnapshot(t, "t_demo_hack_3")
	h := authoringHarness(t, snapshot)

	message, complete := h.confirmCall(t, "replace_terminal_groups",
		argsOf(t, groupsRequest(snapshot.SessionRevision, mergedDemoGroups()...)), DecisionConfirm)

	assert.Contains(t, message, "«Теплица и лифт»")
	require.False(t, complete.IsError(), "%v", complete.Error)
	assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, outcomeOf(t, complete.Result).GetConfirmation())
	assert.Len(t, h.overseer.recordedGroupCalls(), 1)
}

func TestReplaceTerminalGroupsRetriesCoordinationOnlyStaleness(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)
	attempts := 0
	h.overseer.groupResult = func(call groupCall) (TerminalGroupsReplacement, error) {
		attempts++
		if attempts < 3 {
			// A player navigated: only the coordination revision moved on.
			h.overseer.set(navigate(h.overseer.Snapshot()))
			return TerminalGroupsReplacement{}, ErrCoordinationStale
		}
		session := domain.CloneSession(*snapshot.Session)
		return TerminalGroupsReplacement{OK: true, SessionRevision: snapshot.SessionRevision + 1, Session: &session}, nil
	}

	complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, renamedDemoGroups()...)))

	require.False(t, complete.IsError(), "%v", complete.Error)
	calls := h.overseer.recordedGroupCalls()
	require.Len(t, calls, 3)
	assert.Equal(t, []uint64{70, 71, 72}, []uint64{
		calls[0].coordinationRevision, calls[1].coordinationRevision, calls[2].coordinationRevision,
	}, "each retry passes the current coordination revision")
}

// A replacement based on an older session revision is refused with the
// current revision and the groups that changed since (FR-019).
func TestReplaceTerminalGroupsRefusesAStaleReplacementWithTheChangedGroups(t *testing.T) {
	snapshot := demoSnapshot(t)
	h := authoringHarness(t, snapshot)
	read := h.complete(t, "get_session_overview", `{}`)
	require.False(t, read.IsError())

	// The GM renames the greenhouse group in the Overseer, and a device moves.
	edited := domain.CloneSession(*snapshot.Session)
	edited.TerminalGroups[1].Name = "Теплица 76"
	edited.Facility.Revision++
	current := snapshot
	current.Session = &edited
	current.SessionRevision += 2
	current.AuthoringRevision++
	h.overseer.set(current)

	complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, renamedDemoGroups()...)))

	require.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
	assert.Contains(t, complete.Error.GetMessage(), "текущая ревизия сессии — 32", "the refusal names the current revision")
	result, ok := complete.Result.(*agentv1.TerminalGroupsResult)
	require.True(t, ok)
	assert.Equal(t, current.SessionRevision, result.GetRevisions().GetSessionRevision())
	type item struct{ code, kind, id string }
	var changed []item
	for _, issue := range complete.Error.GetIssues() {
		changed = append(changed, item{issue.GetCode(), issue.GetEntityKind(), issue.GetEntityId()})
	}
	assert.Equal(t, []item{{"changed", "terminal-group", "vault-76-greenhouse"}}, changed,
		"the refusal lists exactly the changed groups")
	assert.Empty(t, h.overseer.recordedGroupCalls())
}

func TestReplaceTerminalGroupsRefusals(t *testing.T) {
	snapshot := demoSnapshot(t)

	t.Run("stale session revision", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision-1, renamedDemoGroups()...)))
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
		assert.Empty(t, h.overseer.recordedGroupCalls())
	})

	t.Run("a terminal left out of every group", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, renamedDemoGroups()[:4]...)))
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
		assert.Empty(t, h.overseer.recordedGroupCalls())
	})

	t.Run("an App refusal", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		h.overseer.groupResult = func(groupCall) (TerminalGroupsReplacement, error) {
			return TerminalGroupsReplacement{Error: "terminal group storage is unavailable"}, nil
		}
		complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, renamedDemoGroups()...)))
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, complete.Error.GetCode())
		assert.Contains(t, complete.Error.GetMessage(), "Не удалось изменить группы терминалов")
	})

	t.Run("coordination stays stale", func(t *testing.T) {
		h := authoringHarness(t, snapshot)
		h.overseer.groupResult = func(groupCall) (TerminalGroupsReplacement, error) {
			return TerminalGroupsReplacement{}, ErrCoordinationStale
		}
		complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(snapshot.SessionRevision, renamedDemoGroups()...)))
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
		assert.Len(t, h.overseer.recordedGroupCalls(), maxCoordinationRetries+1)
	})

	t.Run("no session", func(t *testing.T) {
		h := authoringHarness(t, Snapshot{})
		complete := h.complete(t, "replace_terminal_groups", argsOf(t, groupsRequest(0, renamedDemoGroups()...)))
		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION, complete.Error.GetCode())
	})
}

// TestApplyAuthoringChangesDescribesTheGroupsAStepChanges covers FR-034 for
// the terminal groups a step changes as App's save merges them: a new
// terminal gets a group of its own, and a removed terminal shrinks its
// group or, as its last member, removes it.
func TestApplyAuthoringChangesDescribesTheGroupsAStepChanges(t *testing.T) {
	deleteTerminal := func(id string) *agentv1.AuthoringChange {
		return &agentv1.AuthoringChange{Change: &agentv1.AuthoringChange_DeleteTerminal{
			DeleteTerminal: &agentv1.DeleteTerminal{TerminalId: id},
		}}
	}
	tests := map[string]struct {
		change *agentv1.AuthoringChange
		want   string
	}{
		"a new terminal creates its group": {
			change: putTerminal("t_med", "Терминал медотсека", 1, "МЕДОТСЕК"),
			want:   "Новая группа «Терминал медотсека»: «Терминал медотсека»",
		},
		"a removed terminal shrinks its group": {
			change: deleteTerminal("t_demo2"),
			want: "Группа «Центральный терминал Смотрителя 76», терминалы: " +
				"«Терминал смотрителя — Убежище 76», «Терминал смотрителя — аварийный удалённый доступ» → " +
				"«Терминал смотрителя — Убежище 76»",
		},
		"a removed last member removes its group": {
			change: deleteTerminal("t_demo_hack_2"),
			want:   "Удалить группу «Терминал грузового лифта Г-2»",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			step, err := buildAuthoringStep(demoSession(t), []*agentv1.AuthoringChange{tt.change})

			require.NoError(t, err)
			assert.Contains(t, step.effects, tt.want)
		})
	}

	t.Run("a step that keeps the groups names none", func(t *testing.T) {
		step, err := buildAuthoringStep(demoSession(t), []*agentv1.AuthoringChange{
			putTerminal("t_demo_hack_2", "Терминал лифта", 3, "ЛИФТ Г-2"),
		})

		require.NoError(t, err)
		assert.False(t, slices.ContainsFunc(step.effects, func(line string) bool { return strings.Contains(line, "рупп") }),
			"effects %q", step.effects)
	})
}
