package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	persistencev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/persistence/v1"
	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
)

// demoSession returns the shipped demo session, the J2 baseline.
func demoSession(t *testing.T) domain.Session {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "sessions", "demo.json"))
	require.NoError(t, err)
	session, err := domain.DecodeSession(raw)
	require.NoError(t, err)
	return session
}

// demoSnapshot is the demo session open with no broadcast running.
func demoSnapshot(t *testing.T) Snapshot {
	t.Helper()
	session := demoSession(t)
	return Snapshot{
		Session:           &session,
		SessionRevision:   30,
		AuthoringRevision: 9,
		Coordination:      &domain.MasterCoordinationState{Revision: 70},
	}
}

// broadcastSnapshot is demoSnapshot with a broadcast showing activeTerminalID.
func broadcastSnapshot(t *testing.T, activeTerminalID string) Snapshot {
	t.Helper()
	snapshot := demoSnapshot(t)
	snapshot.Coordination.Broadcast = &domain.MasterBroadcastState{ID: "b-7", ActiveTerminalID: &activeTerminalID}
	return snapshot
}

// argsOf encodes a tool request as the JSON arguments Claude sends.
func argsOf(t *testing.T, request proto.Message) string {
	t.Helper()
	encoded, err := protojson.Marshal(request)
	require.NoError(t, err)
	return string(encoded)
}

// persistedDemo returns the demo snapshot's session in its session JSON form.
func persistedDemo(t *testing.T, snapshot Snapshot) *persistencev1.Session {
	t.Helper()
	persisted, err := sessionservice.SessionToProto(*snapshot.Session)
	require.NoError(t, err)
	return persisted
}

func registerReadTools(t *testing.T, h *serviceHarness) {
	t.Helper()
	h.register(t, "get_session_overview", GetSessionOverview(h.overseer))
	h.register(t, "get_terminal", GetTerminal)
	h.register(t, "get_facility", GetFacility)
	h.register(t, "preview_terminal", PreviewTerminal(h.overseer))
	h.register(t, "inspect_dependencies", InspectDependencies(h.overseer))
}

func TestGetSessionOverviewReportsEveryIdentifierTheRevisionsAndTheCheck(t *testing.T) {
	h := newServiceHarness(t)
	snapshot := demoSnapshot(t)
	h.overseer.set(snapshot)
	h.overseer.check = SessionCheck{
		OK: true, SessionRevision: snapshot.SessionRevision, AuthoringRevision: snapshot.AuthoringRevision,
		Problems: []domain.SessionFinding{{
			Kind: domain.FindingKindUnrecoverableBlock, Severity: domain.FindingSeverityProblem,
			Message:     "Неисправность «Дверь обесточена» блокирует игроков, но путь восстановления не задан — тупик.",
			ConditionID: "door-offline", DeviceID: "vault-door-main",
		}},
		Notes: []domain.SessionFinding{{
			Kind: domain.FindingKindEmptyContent, Severity: domain.FindingSeverityNote,
			Message: "Пустая папка «АРХИВ».", TerminalID: "t_demo2", NodeID: "n2_folder_diagnostics",
		}},
	}
	registerReadTools(t, h)

	complete := h.complete(t, "get_session_overview", `{}`)
	require.False(t, complete.IsError(), "%v", complete.Error)
	overview, ok := complete.Result.(*agentv1.SessionOverview)
	require.True(t, ok)

	session := snapshot.Session
	if diff := cmp.Diff(snapshot.Revisions(), overview.GetRevisions(), protocmp.Transform()); diff != "" {
		t.Errorf("revisions mismatch (-want +got):\n%s", diff)
	}
	assert.Equal(t, session.Name, overview.GetName())
	assert.Equal(t, session.PlayerConfig, overview.GetPlayerConfigReference())

	require.Len(t, overview.GetTerminals(), len(session.Terminals))
	for index, terminal := range session.Terminals {
		summary := overview.GetTerminals()[index]
		group, found := domain.TerminalGroupFor(*session, terminal.ID)
		require.True(t, found)
		assert.Equal(t, terminal.ID, summary.GetId())
		assert.Equal(t, terminal.Name, summary.GetName())
		assert.Equal(t, group.ID, summary.GetGroupId())
		assert.Equal(t, int32(terminal.HackLevel), summary.GetHackLevel())
		assert.Equal(t, uint32(len(terminal.CommandStates)), summary.GetExecutedCommandCount())
		assert.Positive(t, summary.GetFolderCount()+summary.GetEntryCount()+summary.GetCommandCount(), terminal.ID)
	}
	summary := overview.GetTerminals()[0]
	assert.Equal(t, []uint32{4, 6, 6}, []uint32{summary.GetFolderCount(), summary.GetEntryCount(), summary.GetCommandCount()},
		"t_demo1 has 4 folders below its root folder, 6 entries, and 6 commands")
	assert.Equal(t, uint32(2), summary.GetExecutedCommandCount())

	var groupIDs []string
	for _, group := range overview.GetTerminalGroups() {
		groupIDs = append(groupIDs, group.GetId())
	}
	assert.Equal(t, []string{
		"vault-76-overseer-console", "vault-76-greenhouse", "vault-76-freight-lift", "vault-76-outer-security", "atlas-76-relay",
	}, groupIDs)

	require.Len(t, overview.GetDevices(), len(session.Facility.Devices))
	reactor := overview.GetDevices()[5]
	assert.Equal(t, "reactor-main", reactor.GetId())
	assert.Equal(t, "Реактор Убежища 76", reactor.GetName())
	assert.Equal(t, persistencev1.FacilityDeviceKind_FACILITY_DEVICE_KIND_REACTOR, reactor.GetKind())
	assert.Equal(t, "scrammed", reactor.GetInitialStateId())
	assert.Equal(t, "standby", reactor.GetCurrentStateId())
	assert.Equal(t, uint32(3), reactor.GetStateCount())
	assert.Equal(t, uint32(len(session.Facility.Devices[5].Transitions)), reactor.GetTransitionCount())
	door := overview.GetDevices()[1]
	assert.Equal(t, "vault-door-main", door.GetId())
	assert.Equal(t, uint32(0), door.GetActiveFaultCount(), "door-offline starts inactive")
	assert.Equal(t, uint32(len(session.Facility.Conditions)), overview.GetConditionCount())
	assert.Equal(t, uint32(len(session.Facility.RecoveryPrograms)), overview.GetRecoveryProgramCount())

	want := []*agentv1.ValidationIssue{
		{
			Code:       "unrecoverable-block",
			Message:    "Неисправность «Дверь обесточена» блокирует игроков, но путь восстановления не задан — тупик.",
			EntityKind: "condition", EntityId: "door-offline",
		},
		{
			Code: "empty-content", Message: "Пустая папка «АРХИВ».",
			TerminalId: "t_demo2", NodeId: "n2_folder_diagnostics",
		},
	}
	if diff := cmp.Diff(want, overview.GetValidation(), protocmp.Transform()); diff != "" {
		t.Errorf("validation mismatch (-want +got):\n%s", diff)
	}
}

// demoPlayersRoster is the roster of sessions/demo-players.json as the
// coordinator projects it.
func demoPlayersRoster(t *testing.T) []domain.MasterRosterEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "sessions", "demo-players.json"))
	require.NoError(t, err)
	config, err := domain.DecodePlayerConfig(raw)
	require.NoError(t, err)
	roster := make([]domain.MasterRosterEntry, 0, len(config.Roster))
	for _, character := range config.Roster {
		roster = append(roster, domain.MasterRosterEntry{
			ID: character.ID, Name: character.Name, Intelligence: character.Intelligence,
			HackerPerkAvailable: character.HackerPerkAvailable,
		})
	}
	return roster
}

// overviewOf returns the get_session_overview result for snapshot.
func overviewOf(t *testing.T, snapshot Snapshot) *agentv1.SessionOverview {
	t.Helper()
	h := newServiceHarness(t)
	h.overseer.set(snapshot)
	registerReadTools(t, h)
	complete := h.complete(t, "get_session_overview", `{}`)
	require.False(t, complete.IsError(), "%v", complete.Error)
	overview, ok := complete.Result.(*agentv1.SessionOverview)
	require.True(t, ok)
	return overview
}

func TestGetSessionOverviewProjectsMenusFacilityAndCharactersWithTheirIdentifiers(t *testing.T) {
	snapshot := demoSnapshot(t)
	snapshot.Coordination.Roster = demoPlayersRoster(t)

	overview := overviewOf(t, snapshot)

	const (
		folder  = agentv1.MenuNodeKind_MENU_NODE_KIND_FOLDER
		entry   = agentv1.MenuNodeKind_MENU_NODE_KIND_ENTRY
		command = agentv1.MenuNodeKind_MENU_NODE_KIND_COMMAND
	)
	terminal := overview.GetTerminals()[1]
	require.Equal(t, "t_demo2", terminal.GetId())
	wantNodes := []*agentv1.MenuNodeSummary{
		{Id: "root", Kind: folder, Name: "ROOT"},
		{
			Id: "n2_entry_channel", ParentId: "root", Kind: entry, Name: "КАНАЛ СМОТРИТЕЛЯ 76/ОМЕГА",
			BlockIds: []string{"b2_network_status", "b2_channel_note"},
		},
		{Id: "n2_folder_diagnostics", ParentId: "root", Kind: folder, Name: "СЕТЕВАЯ ДИАГНОСТИКА"},
		{Id: "n2_diag_network", ParentId: "n2_folder_diagnostics", Kind: entry, Name: "КАНАЛ ИЗОЛИРОВАН"},
		{
			Id: "n2_cmd_network_recovery", ParentId: "root", Kind: command, Name: "Запустить СЕТЬ-76",
			CommandMode: agentv1.CommandMode_COMMAND_MODE_STATE_CHANGE,
		},
		{
			Id: "n2_cmd_trace", ParentId: "root", Kind: command, Name: "Проследить последний пакет",
			CommandMode: agentv1.CommandMode_COMMAND_MODE_ORDINARY,
		},
		{
			Id: "n2_cmd_return", ParentId: "root", Kind: command, Name: "Вернуться к локальному пульту",
			CommandMode: agentv1.CommandMode_COMMAND_MODE_TERMINAL_TRANSITION, TargetTerminalId: "t_demo1",
		},
	}
	if diff := cmp.Diff(wantNodes, terminal.GetNodes(), protocmp.Transform()); diff != "" {
		t.Errorf("t_demo2 menu mismatch (-want +got):\n%s", diff)
	}
	assert.Equal(t, []uint32{1, 2, 3}, []uint32{terminal.GetFolderCount(), terminal.GetEntryCount(), terminal.GetCommandCount()},
		"the counts still leave out the root folder")

	// The backup grid carries a binding of every kind.
	grid := overview.GetDevices()[0]
	require.Equal(t, "power-grid-main", grid.GetId())
	wantStates := []*persistencev1.FacilityDeviceState{{Id: "offline", Name: "Нет питания"}, {Id: "online", Name: "В работе"}}
	if diff := cmp.Diff(wantStates, grid.GetStates(), protocmp.Transform()); diff != "" {
		t.Errorf("power-grid-main states mismatch (-want +got):\n%s", diff)
	}
	wantTransitions := []*agentv1.DeviceTransitionSummary{
		{Id: "restore", Name: "Запустить резервную сеть", SourceStateId: "offline", DestinationStateId: "online", Recovery: true},
		{Id: "shutdown", Name: "Отключить резервную сеть", SourceStateId: "online", DestinationStateId: "offline"},
	}
	if diff := cmp.Diff(wantTransitions, grid.GetTransitions(), protocmp.Transform()); diff != "" {
		t.Errorf("power-grid-main transitions mismatch (-want +got):\n%s", diff)
	}
	wantBindings := []*agentv1.FacilityBinding{
		{
			Kind:       privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_ENTRY_CONTENT_VARIANT,
			TerminalId: "t_demo1", NodeId: "n_entry_facility_status", BlockId: "b_grid_status", StateId: "online",
		},
		{
			Kind:       privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_VISIBILITY,
			TerminalId: "t_demo1", NodeId: "n_folder_diagnostics", StateId: "offline",
		},
		{
			Kind:       privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_NAME_VARIANT,
			TerminalId: "t_demo1", NodeId: "n_cmd_prime_grid", StateId: "online",
		},
		{
			Kind:       privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_COMMAND_ACTION,
			TerminalId: "t_demo1", NodeId: "n_cmd_prime_grid", TransitionId: "restore",
		},
		{
			Kind:       privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_AVAILABILITY,
			TerminalId: "t_demo1", NodeId: "n_cmd_open_evacuation", StateId: "online",
		},
	}
	if diff := cmp.Diff(wantBindings, grid.GetBindings(), protocmp.Transform()); diff != "" {
		t.Errorf("power-grid-main bindings mismatch (-want +got):\n%s", diff)
	}

	require.Len(t, overview.GetConditions(), len(snapshot.Session.Facility.Conditions))
	wantConditions := []*agentv1.ConditionSummary{
		{
			Id: "network-isolated", Name: "Закрытый канал изолирован", TerminalId: "t_demo2",
			Recovery: []*persistencev1.DiagnosticRecoveryReference{
				{Recovery: &persistencev1.DiagnosticRecoveryReference_RecoveryProgramId{RecoveryProgramId: "network-recovery-76"}},
				{Recovery: &persistencev1.DiagnosticRecoveryReference_PrivateOverseerAction{PrivateOverseerAction: true}},
			},
		},
		{
			Id: "air-spore-bloom", Name: "Споровое загрязнение воздушного контура", DeviceId: "ventilation-main",
			Recovery: []*persistencev1.DiagnosticRecoveryReference{
				{Recovery: &persistencev1.DiagnosticRecoveryReference_Transition{Transition: &persistencev1.FacilityTransitionRequest{
					DeviceId: "ventilation-main", TransitionId: "purge",
				}}},
				{Recovery: &persistencev1.DiagnosticRecoveryReference_RecoveryProgramId{RecoveryProgramId: "air-recovery-76"}},
				{Recovery: &persistencev1.DiagnosticRecoveryReference_PrivateOverseerAction{PrivateOverseerAction: true}},
			},
		},
	}
	gotConditions := []*agentv1.ConditionSummary{overview.GetConditions()[2], overview.GetConditions()[6]}
	if diff := cmp.Diff(wantConditions, gotConditions, protocmp.Transform()); diff != "" {
		t.Errorf("conditions mismatch (-want +got):\n%s", diff)
	}

	wantPrograms := []*agentv1.RecoveryProgramSummary{
		{
			Id: "network-recovery-76", Name: "СЕТЬ-76",
			Transitions: []*persistencev1.FacilityTransitionRequest{
				{DeviceId: "network-overseer", TransitionId: "connect"},
				{DeviceId: "security-turret", TransitionId: "track"},
			},
			Bindings: []*agentv1.FacilityBinding{{
				Kind:       privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_COMMAND_ACTION,
				TerminalId: "t_demo2", NodeId: "n2_cmd_network_recovery",
			}},
		},
		{
			Id: "air-recovery-76", Name: "ВОЗДУХ-76",
			Transitions: []*persistencev1.FacilityTransitionRequest{{DeviceId: "ventilation-main", TransitionId: "purge"}},
			Bindings: []*agentv1.FacilityBinding{{
				Kind:       privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_COMMAND_ACTION,
				TerminalId: "t_demo1", NodeId: "n_cmd_air_recovery",
			}},
		},
	}
	if diff := cmp.Diff(wantPrograms, overview.GetRecoveryPrograms(), protocmp.Transform()); diff != "" {
		t.Errorf("recovery programs mismatch (-want +got):\n%s", diff)
	}

	wantCharacters := []*agentv1.CharacterSummary{
		{Id: "demo_scout", DisplayName: "Пайпер Райт"},
		{Id: "demo_technician", DisplayName: "Ник Валентайн"},
		{Id: "demo_medic", DisplayName: "Кюри"},
		{Id: "demo_guard", DisplayName: "Престон Гарви"},
	}
	if diff := cmp.Diff(wantCharacters, overview.GetCharacters(), protocmp.Transform()); diff != "" {
		t.Errorf("characters mismatch (-want +got):\n%s", diff)
	}
	assert.Equal(t, snapshot.RosterDigest(), overview.GetRevisions().GetRosterDigest(),
		"the revisions name the roster the characters come from")
}

func TestGetSessionOverviewNamesEveryIdentifierOfTheSession(t *testing.T) {
	demo := demoSnapshot(t)
	demo.Coordination.Roster = demoPlayersRoster(t)
	tests := map[string]Snapshot{
		"demo session with the demo roster": demo,
		"session without facility or roster": {
			Session: &domain.Session{Version: 1, Name: "Без объекта", Terminals: []domain.Terminal{{
				ID: "t1", Name: "ТЕРМИНАЛ", Root: domain.ContentNode{
					ID: "root", Type: domain.NodeFolder, Name: "ROOT",
					Children: []domain.ContentNode{{ID: "n1", Type: domain.NodeEntry, Name: "ЗАПИСЬ", Description: "Текст."}},
				},
			}}},
			SessionRevision: 1, AuthoringRevision: 1,
		},
	}
	for name, snapshot := range tests {
		t.Run(name, func(t *testing.T) {
			overview := overviewOf(t, snapshot)

			var roster []domain.MasterRosterEntry
			if snapshot.Coordination != nil {
				roster = snapshot.Coordination.Roster
			}
			want := sessionIdentifiers(*snapshot.Session, roster)
			require.NotEmpty(t, want)
			assert.ElementsMatch(t, want, overviewIdentifiers(overview))
			assert.ElementsMatch(t, reportedBindings(t, *snapshot.Session), overviewBindings(overview),
				"the bindings are the menu references inspect_dependencies reports")
		})
	}
}

// sessionIdentifiers lists every identifier of session and roster, each
// qualified by its kind and owner.
func sessionIdentifiers(session domain.Session, roster []domain.MasterRosterEntry) []string {
	var ids []string
	for _, terminal := range session.Terminals {
		ids = append(ids, "terminal/"+terminal.ID)
		walkNodes(&terminal.Root, func(node *domain.ContentNode) {
			ids = append(ids, "node/"+terminal.ID+"/"+node.ID)
			for _, block := range node.Blocks {
				ids = append(ids, "block/"+terminal.ID+"/"+block.ID)
			}
		})
	}
	for _, group := range domain.EnsureTerminalGroups(session).TerminalGroups {
		ids = append(ids, "group/"+group.ID)
	}
	if facility := session.Facility; facility != nil {
		ids = append(ids, sessionFacilityIdentifiers(facility)...)
	}
	for _, character := range roster {
		ids = append(ids, "character/"+string(character.ID))
	}
	return ids
}

// sessionFacilityIdentifiers lists every identifier of facility in the form
// of sessionIdentifiers.
func sessionFacilityIdentifiers(facility *domain.Facility) []string {
	var ids []string
	for _, device := range facility.Devices {
		ids = append(ids, "device/"+device.ID)
		for _, state := range device.States {
			ids = append(ids, "state/"+device.ID+"/"+state.ID)
		}
		for _, transition := range device.Transitions {
			ids = append(ids, "transition/"+device.ID+"/"+transition.ID)
		}
	}
	for _, condition := range facility.Conditions {
		ids = append(ids, "condition/"+condition.ID)
	}
	for _, program := range facility.RecoveryPrograms {
		ids = append(ids, "program/"+program.ID)
	}
	return ids
}

// overviewIdentifiers lists every identifier overview names, in the form of
// sessionIdentifiers.
func overviewIdentifiers(overview *agentv1.SessionOverview) []string {
	var ids []string
	for _, terminal := range overview.GetTerminals() {
		ids = append(ids, "terminal/"+terminal.GetId())
		for _, node := range terminal.GetNodes() {
			ids = append(ids, "node/"+terminal.GetId()+"/"+node.GetId())
			for _, block := range node.GetBlockIds() {
				ids = append(ids, "block/"+terminal.GetId()+"/"+block)
			}
		}
	}
	for _, group := range overview.GetTerminalGroups() {
		ids = append(ids, "group/"+group.GetId())
	}
	for _, device := range overview.GetDevices() {
		ids = append(ids, "device/"+device.GetId())
		for _, state := range device.GetStates() {
			ids = append(ids, "state/"+device.GetId()+"/"+state.GetId())
		}
		for _, transition := range device.GetTransitions() {
			ids = append(ids, "transition/"+device.GetId()+"/"+transition.GetId())
		}
	}
	for _, condition := range overview.GetConditions() {
		ids = append(ids, "condition/"+condition.GetId())
	}
	for _, program := range overview.GetRecoveryPrograms() {
		ids = append(ids, "program/"+program.GetId())
	}
	for _, character := range overview.GetCharacters() {
		ids = append(ids, "character/"+character.GetId())
	}
	return ids
}

// reportedBindings lists, from the facility dependency reports that
// inspect_dependencies serves, every reference a menu node or entry block
// makes to a device state, a device transition, or a recovery program.
func reportedBindings(t *testing.T, session domain.Session) []string {
	t.Helper()
	if session.Facility == nil {
		return nil
	}
	menuKinds := []domain.FacilityDependencyKind{
		domain.FacilityDependencyKindCommandAction, domain.FacilityDependencyKindNameVariant,
		domain.FacilityDependencyKindEntryContentVariant, domain.FacilityDependencyKindVisibility,
		domain.FacilityDependencyKindAvailability,
	}
	var bindings []string
	collect := func(target domain.FacilityEntityReference, qualified string) {
		report, issues := domain.BuildFacilityDependencyReport(session, target)
		require.Empty(t, issues, qualified)
		for _, dependency := range report.Dependencies {
			if !slices.Contains(menuKinds, dependency.Kind) || dependency.TargetID != target.EntityID {
				continue
			}
			bindings = append(bindings, fmt.Sprintf("%s %s/%s -> %s", dependency.Kind, *dependency.TerminalID, dependency.SourceID, qualified))
		}
	}
	for _, device := range session.Facility.Devices {
		for _, state := range device.States {
			collect(domain.FacilityEntityReference{
				Kind: domain.FacilityEntityKindDeviceState, EntityID: state.ID, OwnerID: new(device.ID),
			}, device.ID+"/"+state.ID)
		}
		for _, transition := range device.Transitions {
			collect(domain.FacilityEntityReference{
				Kind: domain.FacilityEntityKindDeviceTransition, EntityID: transition.ID, OwnerID: new(device.ID),
			}, device.ID+"/"+transition.ID)
		}
	}
	for _, program := range session.Facility.RecoveryPrograms {
		collect(domain.FacilityEntityReference{Kind: domain.FacilityEntityKindRecoveryProgram, EntityID: program.ID}, program.ID)
	}
	return bindings
}

// overviewBindings lists the bindings of overview in the form of
// reportedBindings, where a text variant's source is its entry block.
func overviewBindings(overview *agentv1.SessionOverview) []string {
	format := func(binding *agentv1.FacilityBinding, qualified string) string {
		kind := strings.TrimPrefix(binding.GetKind().String(), "FACILITY_DEPENDENCY_KIND_")
		source := binding.GetNodeId()
		if binding.GetBlockId() != "" {
			source = binding.GetBlockId()
		}
		return fmt.Sprintf("%s %s/%s -> %s", strings.ReplaceAll(strings.ToLower(kind), "_", "-"), binding.GetTerminalId(), source, qualified)
	}
	var bindings []string
	for _, device := range overview.GetDevices() {
		for _, binding := range device.GetBindings() {
			target := binding.GetStateId()
			if binding.GetTransitionId() != "" {
				target = binding.GetTransitionId()
			}
			bindings = append(bindings, format(binding, device.GetId()+"/"+target))
		}
	}
	for _, program := range overview.GetRecoveryPrograms() {
		for _, binding := range program.GetBindings() {
			bindings = append(bindings, format(binding, program.GetId()))
		}
	}
	return bindings
}

// overviewSizeLimit bounds the encoded demo overview. get_session_overview
// declares no maxResultSizeChars, so the overview carries names and IDs only
// and leaves every authored text to get_terminal and get_facility.
const overviewSizeLimit = 32 << 10

func TestGetSessionOverviewOfTheDemoStaysCompact(t *testing.T) {
	snapshot := demoSnapshot(t)
	snapshot.Coordination.Roster = demoPlayersRoster(t)
	overview := overviewOf(t, snapshot)

	// The MCP adapter sends the compact ProtoJSON text.
	encoded, err := protojson.Marshal(overview)
	require.NoError(t, err)
	var compact bytes.Buffer
	require.NoError(t, json.Compact(&compact, encoded))

	t.Logf("demo overview: %d bytes, %d characters", compact.Len(), utf8.RuneCount(compact.Bytes()))
	assert.Less(t, compact.Len(), overviewSizeLimit)
}

func TestGetTerminalAndGetFacilityMatchTheCanonicalSnapshot(t *testing.T) {
	h := newServiceHarness(t)
	snapshot := demoSnapshot(t)
	h.overseer.set(snapshot)
	registerReadTools(t, h)
	persisted := persistedDemo(t, snapshot)

	for index, terminal := range snapshot.Session.Terminals {
		complete := h.complete(t, "get_terminal", argsOf(t, &agentv1.GetTerminalRequest{TerminalId: terminal.ID}))
		require.False(t, complete.IsError(), "%s: %v", terminal.ID, complete.Error)
		detail, ok := complete.Result.(*agentv1.TerminalDetail)
		require.True(t, ok)
		group, _ := domain.TerminalGroupFor(*snapshot.Session, terminal.ID)
		want := &agentv1.TerminalDetail{
			Revisions: snapshot.Revisions(), Terminal: persisted.GetTerminals()[index], GroupId: group.ID,
		}
		if diff := cmp.Diff(want, detail, protocmp.Transform()); diff != "" {
			t.Errorf("get_terminal %s mismatch (-want +got):\n%s", terminal.ID, diff)
		}
	}

	complete := h.complete(t, "get_facility", `{}`)
	require.False(t, complete.IsError(), "%v", complete.Error)
	want := &agentv1.FacilityDetail{Revisions: snapshot.Revisions(), Facility: persisted.GetFacility()}
	if diff := cmp.Diff(want, complete.Result, protocmp.Transform()); diff != "" {
		t.Errorf("get_facility mismatch (-want +got):\n%s", diff)
	}

	missing := h.complete(t, "get_terminal", `{"terminalId":"t_missing"}`)
	require.True(t, missing.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, missing.Error.GetCode())
	assert.Contains(t, missing.Error.GetMessage(), "t_missing")
	blank := h.complete(t, "get_terminal", `{}`)
	require.True(t, blank.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, blank.Error.GetCode())
}

func TestGetFacilityOfASessionWithoutFacilityIsEmpty(t *testing.T) {
	h := newServiceHarness(t)
	h.overseer.set(Snapshot{
		Session:         &domain.Session{Version: 1, Name: "Без объекта", Terminals: []domain.Terminal{}},
		SessionRevision: 1, AuthoringRevision: 1,
	})
	registerReadTools(t, h)

	complete := h.complete(t, "get_facility", `{}`)
	require.False(t, complete.IsError(), "%v", complete.Error)
	detail, ok := complete.Result.(*agentv1.FacilityDetail)
	require.True(t, ok)
	assert.Empty(t, detail.GetFacility().GetDevices())
}

func demoPresentation(snapshot Snapshot) *privatev1.DescribePresentationResult {
	return &privatev1.DescribePresentationResult{
		Ok: true, SessionRevision: snapshot.SessionRevision, FacilityRevision: snapshot.FacilityRevision(),
		AuthoringRevision: snapshot.AuthoringRevision,
		Terminals: []*privatev1.TerminalPresentation{
			{TerminalId: "t_demo1", Nodes: []*privatev1.NodePresentation{{NodeId: "root", PlayerName: "ROOT", Visible: true}}},
			{TerminalId: "t_demo2", Nodes: []*privatev1.NodePresentation{
				{NodeId: "root", PlayerName: "ROOT", Visible: true},
				{NodeId: "n2_folder_diagnostics", PlayerName: "СЕТЕВАЯ ДИАГНОСТИКА"},
			}},
		},
	}
}

func TestPreviewTerminalReturnsTheAppPresentationAndPreviewWithoutChangingState(t *testing.T) {
	h := newServiceHarness(t)
	snapshot := demoSnapshot(t)
	h.overseer.set(snapshot)
	presentation := demoPresentation(snapshot)
	h.overseer.presentation = presentation
	preview := &privatev1.PreviewFacilityResult{
		Ok: true, FacilityRevision: snapshot.FacilityRevision(),
		Differences: []*privatev1.PreviewDifference{{
			Kind: privatev1.PreviewDifferenceKind_PREVIEW_DIFFERENCE_KIND_APPEARS, NodeId: "n2_folder_diagnostics",
			After: new("СЕТЕВАЯ ДИАГНОСТИКА"),
		}},
	}
	h.overseer.preview = preview
	registerReadTools(t, h)

	current := h.complete(t, "preview_terminal", argsOf(t, &agentv1.PreviewTerminalRequest{
		TerminalId: "t_demo2", BasedOnAuthoringRevision: snapshot.AuthoringRevision,
	}))
	require.False(t, current.IsError(), "%v", current.Error)
	want := &agentv1.PreviewTerminalResult{Revisions: snapshot.Revisions(), Current: presentation.GetTerminals()[1]}
	if diff := cmp.Diff(want, current.Result, protocmp.Transform()); diff != "" {
		t.Errorf("current view mismatch (-want +got):\n%s", diff)
	}
	assert.Empty(t, h.overseer.previewRequests, "no variant asks for no preview")

	variant := h.complete(t, "preview_terminal", argsOf(t, &agentv1.PreviewTerminalRequest{
		TerminalId: "t_demo2", BasedOnAuthoringRevision: snapshot.AuthoringRevision,
		BasedOnFacilityRevision: snapshot.FacilityRevision(),
		Variant: &agentv1.PreviewTerminalRequest_DeviceState{DeviceState: &privatev1.PreviewFacilityDeviceState{
			DeviceId: "network-overseer", StateId: "connected",
		}},
	}))
	require.False(t, variant.IsError(), "%v", variant.Error)
	want.Preview = preview
	if diff := cmp.Diff(want, variant.Result, protocmp.Transform()); diff != "" {
		t.Errorf("preview mismatch (-want +got):\n%s", diff)
	}
	wantRequest := &privatev1.PreviewFacilityRequest{
		ExpectedFacilityRevision: snapshot.FacilityRevision(), TerminalId: "t_demo2",
		ExpectedAuthoringRevision: snapshot.AuthoringRevision,
		Preview: &privatev1.PreviewFacilityRequest_DeviceState{DeviceState: &privatev1.PreviewFacilityDeviceState{
			DeviceId: "network-overseer", StateId: "connected",
		}},
	}
	require.Len(t, h.overseer.previewRequests, 1)
	if diff := cmp.Diff(wantRequest, h.overseer.previewRequests[0], protocmp.Transform()); diff != "" {
		t.Errorf("App preview request mismatch (-want +got):\n%s", diff)
	}
	assert.Equal(t, []uint64{snapshot.AuthoringRevision, snapshot.AuthoringRevision}, h.overseer.presentationRequests,
		"the authoring revision is passed through to App.DescribePresentation")

	assert.Empty(t, h.overseer.savedSessions(), "a preview saves nothing")
	assert.Equal(t, snapshot, h.overseer.Snapshot(), "a preview changes no state")
}

// TestPreviewTerminalKeepsOnlyTheHackingCountersTheOverseerShows covers
// FR-012 at the agent's boundary: whatever puzzle a player view of App
// carries, the result keeps only the counters the Overseer shows.
func TestPreviewTerminalKeepsOnlyTheHackingCountersTheOverseerShows(t *testing.T) {
	h := newServiceHarness(t)
	snapshot := demoSnapshot(t)
	h.overseer.set(snapshot)
	h.overseer.presentation = demoPresentation(snapshot)
	view := func() *playerv1.LiveTerminal {
		return &playerv1.LiveTerminal{
			TerminalId: "t_demo2", HackLevel: 5,
			Hacking: &playerv1.PublicHackState{
				Level: 5, WordLength: 8, AttemptsMax: 4, AttemptsLeft: 3,
				Log: []string{"> TERMINAL", "> Отказ в доступе", "> 2/8 правильно."},
				Columns: []*playerv1.PublicHackColumn{{
					Addresses: []string{"0xC38F"}, Text: "#TERMINAL!",
					Words: []*playerv1.PublicHackWord{{Id: "w-1", Start: 1, Length: 8}},
				}},
				Patterns: []*playerv1.PublicHackPattern{{PatternId: "p-1", Row: 3, Start: 1, End: 4}},
			},
			ControllerPresentation: &playerv1.ControllerTerminalPresentation{
				ContextKey: "hack",
				Presentation: &playerv1.ControllerTerminalPresentation_Hacking{Hacking: &playerv1.HackingPreview{
					Target: &playerv1.HackingPreview_TargetId{TargetId: "w-1"},
				}},
			},
		}
	}
	h.overseer.preview = &privatev1.PreviewFacilityResult{
		Ok: true, FacilityRevision: snapshot.FacilityRevision(), Terminal: view(), Current: view(),
	}
	registerReadTools(t, h)

	complete := h.complete(t, "preview_terminal", argsOf(t, &agentv1.PreviewTerminalRequest{
		TerminalId: "t_demo2", BasedOnFacilityRevision: snapshot.FacilityRevision(),
		Variant: &agentv1.PreviewTerminalRequest_DeviceState{DeviceState: &privatev1.PreviewFacilityDeviceState{
			DeviceId: "network-overseer", StateId: "connected",
		}},
	}))

	require.False(t, complete.IsError(), "%v", complete.Error)
	preview := complete.Result.(*agentv1.PreviewTerminalResult).GetPreview()
	want := &playerv1.LiveTerminal{
		TerminalId: "t_demo2", HackLevel: 5,
		Hacking:                &playerv1.PublicHackState{Level: 5, AttemptsMax: 4, AttemptsLeft: 3},
		ControllerPresentation: &playerv1.ControllerTerminalPresentation{ContextKey: "hack"},
	}
	for name, got := range map[string]*playerv1.LiveTerminal{"preview": preview.GetTerminal(), "current": preview.GetCurrent()} {
		assert.Empty(t, cmp.Diff(want, got, protocmp.Transform()), "%s view (-want +got)", name)
	}
}

func TestPreviewTerminalReportsAppRefusals(t *testing.T) {
	snapshot := demoSnapshot(t)
	tests := map[string]struct {
		presentation *privatev1.DescribePresentationResult
		preview      *privatev1.PreviewFacilityResult
		terminalID   string
		variant      bool
		wantCode     agentv1.AgentErrorCode
	}{
		"stale authoring revision": {
			presentation: &privatev1.DescribePresentationResult{
				Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_STALE_REVISION,
			},
			terminalID: "t_demo2",
			wantCode:   agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		},
		"unknown terminal": {
			presentation: demoPresentation(snapshot),
			terminalID:   "t_missing",
			wantCode:     agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
		},
		"stale facility revision": {
			presentation: demoPresentation(snapshot),
			preview: &privatev1.PreviewFacilityResult{
				Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_STALE_REVISION,
				Issues: []*privatev1.FacilityIssue{{
					Code: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_STALE_REVISION, EntityKind: "session",
				}},
			},
			terminalID: "t_demo2",
			variant:    true,
			wantCode:   agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		},
		"unknown device state": {
			presentation: demoPresentation(snapshot),
			preview: &privatev1.PreviewFacilityResult{
				Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE,
				Issues: []*privatev1.FacilityIssue{{
					Code: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE, EntityKind: "device-state",
				}},
			},
			terminalID: "t_demo2",
			variant:    true,
			wantCode:   agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newServiceHarness(t)
			h.overseer.set(snapshot)
			h.overseer.presentation = tt.presentation
			h.overseer.preview = tt.preview
			registerReadTools(t, h)
			request := &agentv1.PreviewTerminalRequest{TerminalId: tt.terminalID}
			if tt.variant {
				request.Variant = &agentv1.PreviewTerminalRequest_Condition{Condition: &privatev1.PreviewFacilityCondition{
					ConditionId: "network-isolated", Active: true,
				}}
			}

			complete := h.complete(t, "preview_terminal", argsOf(t, request))

			require.True(t, complete.IsError())
			assert.Equal(t, tt.wantCode, complete.Error.GetCode())
			result, ok := complete.Result.(*agentv1.PreviewTerminalResult)
			require.True(t, ok)
			assert.Equal(t, tt.wantCode, result.GetError().GetCode(), "the result carries the error too")
			if tt.preview != nil {
				if diff := cmp.Diff(tt.preview.GetIssues(), result.GetError().GetFacilityIssues(), protocmp.Transform()); diff != "" {
					t.Errorf("facility issues mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func TestInspectDependenciesReturnsTheAppReportAgainstTheCurrentRevisions(t *testing.T) {
	h := newServiceHarness(t)
	snapshot := demoSnapshot(t)
	h.overseer.set(snapshot)
	target := &privatev1.FacilityEntityReference{
		Kind: privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE, EntityId: "vault-door-main",
	}
	report := &privatev1.FacilityDependencyReport{
		Target: target,
		Dependencies: []*privatev1.FacilityDependency{{
			Kind:     privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_COMMAND_ACTION,
			SourceId: "n_cmd_open_evacuation", TargetId: "vault-door-main", Property: "transitions", TerminalId: new("t_demo1"),
		}},
	}
	h.overseer.dependencies = &privatev1.InspectFacilityDependenciesResult{
		Ok: true, SessionRevision: snapshot.SessionRevision, FacilityRevision: snapshot.FacilityRevision(), Report: report,
	}
	registerReadTools(t, h)

	complete := h.complete(t, "inspect_dependencies", argsOf(t, &agentv1.InspectDependenciesRequest{Target: target}))

	require.False(t, complete.IsError(), "%v", complete.Error)
	want := &agentv1.InspectDependenciesResult{Revisions: snapshot.Revisions(), Report: report}
	if diff := cmp.Diff(want, complete.Result, protocmp.Transform()); diff != "" {
		t.Errorf("inspect_dependencies mismatch (-want +got):\n%s", diff)
	}
	wantRequest := &privatev1.InspectFacilityDependenciesRequest{
		Target: target, ExpectedSessionRevision: snapshot.SessionRevision, ExpectedFacilityRevision: snapshot.FacilityRevision(),
	}
	require.Len(t, h.overseer.dependencyRequests, 1)
	if diff := cmp.Diff(wantRequest, h.overseer.dependencyRequests[0], protocmp.Transform()); diff != "" {
		t.Errorf("App inspection request mismatch (-want +got):\n%s", diff)
	}
	assert.Empty(t, h.overseer.savedSessions())
	assert.Equal(t, snapshot, h.overseer.Snapshot(), "an inspection changes no state")

	h.overseer.dependencies = &privatev1.InspectFacilityDependenciesResult{
		Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE,
		Issues: []*privatev1.FacilityIssue{{
			Code: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE, EntityKind: "device",
			EntityId: new("vault-door-missing"),
		}},
	}
	missing := h.complete(t, "inspect_dependencies", `{"target":{"kind":"FACILITY_ENTITY_KIND_DEVICE","entityId":"vault-door-missing"}}`)
	require.True(t, missing.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND, missing.Error.GetCode())

	noTarget := h.complete(t, "inspect_dependencies", `{}`)
	require.True(t, noTarget.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, noTarget.Error.GetCode())
}

// TestPreviewTerminalReportsTheRevisionsOfItsRead: the revisions of a
// preview are those of the session App read, not those of a change that
// lands right after, and the preview of a variant reads the revisions of
// the current view when the request names none.
func TestPreviewTerminalReportsTheRevisionsOfItsRead(t *testing.T) {
	snapshot := demoSnapshot(t)
	edited := authoringEdit(snapshot)

	t.Run("a change after the read", func(t *testing.T) {
		h := newServiceHarness(t)
		h.overseer.set(snapshot)
		h.overseer.presentation = demoPresentation(snapshot)
		h.overseer.preview = &privatev1.PreviewFacilityResult{Ok: true, FacilityRevision: snapshot.FacilityRevision()}
		h.overseer.afterRead = func() { h.overseer.set(edited) }
		registerReadTools(t, h)

		complete := h.complete(t, "preview_terminal", argsOf(t, &agentv1.PreviewTerminalRequest{
			TerminalId: "t_demo2",
			Variant: &agentv1.PreviewTerminalRequest_DeviceState{DeviceState: &privatev1.PreviewFacilityDeviceState{
				DeviceId: "network-overseer", StateId: "connected",
			}},
		}))

		require.False(t, complete.IsError(), "%v", complete.Error)
		assert.Empty(t, cmp.Diff(snapshot.Revisions(), complete.Result.(*agentv1.PreviewTerminalResult).GetRevisions(),
			protocmp.Transform()), "the revisions of the read (-want +got)")
		require.Len(t, h.overseer.previewRequests, 1)
		assert.Equal(t, snapshot.AuthoringRevision, h.overseer.previewRequests[0].GetExpectedAuthoringRevision(),
			"the variant reads the current view's authoring revision")
		assert.Equal(t, snapshot.FacilityRevision(), h.overseer.previewRequests[0].GetExpectedFacilityRevision(),
			"the variant reads the current view's facility revision")
	})

	t.Run("a change before the read", func(t *testing.T) {
		h := newServiceHarness(t)
		h.overseer.set(snapshot)
		// App reads an edit that landed after the call's snapshot, which the
		// snapshots after the read show.
		h.overseer.presentation = demoPresentation(edited)
		h.overseer.afterRead = func() { h.overseer.set(edited) }
		registerReadTools(t, h)

		complete := h.complete(t, "preview_terminal", argsOf(t, &agentv1.PreviewTerminalRequest{TerminalId: "t_demo2"}))

		require.False(t, complete.IsError(), "%v", complete.Error)
		assert.Empty(t, cmp.Diff(edited.Revisions(), complete.Result.(*agentv1.PreviewTerminalResult).GetRevisions(),
			protocmp.Transform()), "the revisions of the read (-want +got)")
	})

	t.Run("a read no snapshot shows", func(t *testing.T) {
		h := newServiceHarness(t)
		h.overseer.set(snapshot)
		h.overseer.presentation = demoPresentation(edited)
		registerReadTools(t, h)

		complete := h.complete(t, "preview_terminal", argsOf(t, &agentv1.PreviewTerminalRequest{TerminalId: "t_demo2"}))

		require.True(t, complete.IsError())
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE, complete.Error.GetCode())
	})
}

// TestInspectDependenciesReportsTheRevisionsOfItsRead: the revisions of an
// inspection are those App verified, not those of a change that lands right
// after; another document opened during the read refuses it as STALE.
func TestInspectDependenciesReportsTheRevisionsOfItsRead(t *testing.T) {
	snapshot := demoSnapshot(t)
	snapshot.Document = 4
	target := &privatev1.FacilityEntityReference{
		Kind: privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE, EntityId: "vault-door-main",
	}
	played := snapshot
	played.SessionRevision++
	changes := map[string]struct {
		after Snapshot
		code  agentv1.AgentErrorCode
	}{
		"play on the same document": {after: played},
		"another document":          {after: openCopy(snapshot), code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE},
	}
	for name, tt := range changes {
		t.Run(name, func(t *testing.T) {
			h := newServiceHarness(t)
			h.overseer.set(snapshot)
			h.overseer.dependencies = &privatev1.InspectFacilityDependenciesResult{
				Ok: true, SessionRevision: snapshot.SessionRevision, FacilityRevision: snapshot.FacilityRevision(),
				Report: &privatev1.FacilityDependencyReport{Target: target},
			}
			h.overseer.afterRead = func() { h.overseer.set(tt.after) }
			registerReadTools(t, h)

			complete := h.complete(t, "inspect_dependencies", argsOf(t, &agentv1.InspectDependenciesRequest{Target: target}))

			if tt.code != agentv1.AgentErrorCode_AGENT_ERROR_CODE_UNSPECIFIED {
				require.True(t, complete.IsError())
				assert.Equal(t, tt.code, complete.Error.GetCode())
				return
			}
			require.False(t, complete.IsError(), "%v", complete.Error)
			assert.Empty(t, cmp.Diff(snapshot.Revisions(), complete.Result.(*agentv1.InspectDependenciesResult).GetRevisions(),
				protocmp.Transform()), "the revisions App verified (-want +got)")
		})
	}
}

func TestReadToolsWithoutASessionReportNoSession(t *testing.T) {
	h := newServiceHarness(t)
	h.overseer.set(Snapshot{})
	registerReadTools(t, h)
	calls := map[string]string{
		"get_session_overview": `{}`,
		"get_terminal":         `{"terminalId":"t_demo1"}`,
		"get_facility":         `{}`,
		"preview_terminal":     `{"terminalId":"t_demo1"}`,
		"inspect_dependencies": `{"target":{"kind":"FACILITY_ENTITY_KIND_DEVICE","entityId":"vault-door-main"}}`,
	}
	for tool, arguments := range calls {
		complete := h.complete(t, tool, arguments)
		require.True(t, complete.IsError(), tool)
		assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION, complete.Error.GetCode(), tool)
	}
	assert.Empty(t, h.overseer.presentationRequests)
	assert.Empty(t, h.overseer.dependencyRequests)
}
