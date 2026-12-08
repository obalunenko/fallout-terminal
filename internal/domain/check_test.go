package domain

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/stretchr/testify/require"
)

// ignoreFindingMessage compares findings by kind, severity, and item IDs; the
// tests check the Russian messages separately by substring.
var ignoreFindingMessage = cmpopts.IgnoreFields(SessionFinding{}, "Message")

func TestCheckSessionBaselineHasNoFindings(t *testing.T) {
	t.Parallel()

	session := checkSession(nil)
	require.NoError(t, ValidateSession(session), "the check baseline must pass validation")

	require.Empty(t, CheckSession(session, checkPlayers(nil), true))
}

func TestCheckSessionReportsEachSeededFindingOnce(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		session     Session
		cfg         *PlayerConfig
		cfgResolved bool
		want        []SessionFinding
		// wantMessages holds one substring per wanted finding, in order.
		wantMessages []string
	}{
		{
			name:        "validation rejection",
			session:     checkSession(func(session *Session) { session.Terminals[1].HackLevel = 9 }),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{
				{Kind: FindingKindValidation, Severity: FindingSeverityProblem},
			},
			wantMessages: []string{"hackLevel"},
		},
		{
			name: "blocking condition without recovery",
			session: checkSession(func(session *Session) {
				session.Facility.Conditions[0].Recovery = nil
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindUnrecoverableBlock, Severity: FindingSeverityProblem,
				DeviceID: "door", ConditionID: "jam",
			}},
			wantMessages: []string{"Заклинило"},
		},
		{
			name: "diagnostic path without recovery on a terminal",
			session: checkSession(func(session *Session) {
				session.Facility.Conditions[0].Device = nil
				session.Facility.Conditions[0].Terminal = &DiagnosticTerminalScope{TerminalID: "t1"}
				session.Facility.Conditions[0].Effects = []DiagnosticEffect{
					{DiagnosticPath: &DiagnosticPathEffect{TerminalID: "t1", NodeID: "diag"}},
				}
				session.Facility.Conditions[0].Recovery = nil
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			// A diagnostic path only shows a node: it blocks nothing (T227).
			want: nil,
		},
		{
			name: "terminal in no group",
			session: checkSession(func(session *Session) {
				session.TerminalGroups = session.TerminalGroups[:1]
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindGroupMembership, Severity: FindingSeverityProblem, TerminalID: "t2",
			}},
			wantMessages: []string{"Шлюз"},
		},
		{
			name: "terminal in two groups",
			session: checkSession(func(session *Session) {
				session.TerminalGroups[1].TerminalIDs = []string{"t2", "t1"}
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindGroupMembership, Severity: FindingSeverityProblem,
				TerminalID: "t1", GroupID: "g2",
			}},
			wantMessages: []string{"Группа шлюза"},
		},
		{
			name: "session without terminal groups",
			session: checkSession(func(session *Session) {
				session.TerminalGroups = nil
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{
				{Kind: FindingKindGroupMembership, Severity: FindingSeverityProblem, TerminalID: "t1"},
				{Kind: FindingKindGroupMembership, Severity: FindingSeverityProblem, TerminalID: "t2"},
			},
			wantMessages: []string{"Пульт", "Шлюз"},
		},
		{
			name:    "player config not linked",
			session: checkSession(func(session *Session) { session.PlayerConfig = "" }),
			want: []SessionFinding{
				{Kind: FindingKindPlayerConfigMissing, Severity: FindingSeverityProblem},
			},
			wantMessages: []string{"игрок"},
		},
		{
			name:    "player config reference did not resolve",
			session: checkSession(nil),
			want: []SessionFinding{
				{Kind: FindingKindPlayerConfigMissing, Severity: FindingSeverityProblem},
			},
			wantMessages: []string{"players.json"},
		},
		{
			name:    "character without a name",
			session: checkSession(nil),
			cfg: checkPlayers(func(cfg *PlayerConfig) {
				cfg.Roster[0].Name = "  "
			}),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindCharacterField, Severity: FindingSeverityProblem, CharacterID: "scout",
			}},
			wantMessages: []string{"имя"},
		},
		{
			name:    "character intelligence out of range",
			session: checkSession(nil),
			cfg: checkPlayers(func(cfg *PlayerConfig) {
				cfg.Roster[1].Intelligence = 11
			}),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindCharacterField, Severity: FindingSeverityProblem, CharacterID: "medic",
			}},
			wantMessages: []string{"Кюри"},
		},
		{
			name:    "character name over the limit",
			session: checkSession(nil),
			cfg: checkPlayers(func(cfg *PlayerConfig) {
				cfg.Roster[1].Name = strings.Repeat("я", MaxCharacterNameRunes+1)
			}),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindCharacterField, Severity: FindingSeverityProblem, CharacterID: "medic",
			}},
			wantMessages: []string{"имя длиннее 80 символов"},
		},
		{
			name:    "duplicate character ID",
			session: checkSession(nil),
			cfg: checkPlayers(func(cfg *PlayerConfig) {
				cfg.Roster = append(cfg.Roster, CharacterRosterEntry{ID: "scout", Name: "Престон", Intelligence: 6})
			}),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindCharacterField, Severity: FindingSeverityProblem, CharacterID: "scout",
			}},
			wantMessages: []string{"Престон"},
		},
		{
			name: "state no transition reaches",
			session: checkSession(func(session *Session) {
				door := &session.Facility.Devices[0]
				door.States = append(door.States, FacilityDeviceState{ID: "broken", Name: "Сломана"})
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindUnreachedState, Severity: FindingSeverityNote,
				DeviceID: "door", StateID: "broken",
			}},
			wantMessages: []string{"Сломана"},
		},
		{
			name: "transition nothing runs",
			session: checkSession(func(session *Session) {
				door := &session.Facility.Devices[0]
				door.Transitions = append(door.Transitions, FacilityDeviceTransition{
					ID: "slam", Name: "Захлопнуть", SourceStateID: "open", DestinationStateID: "sealed",
				})
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindUnusedTransition, Severity: FindingSeverityNote,
				DeviceID: "door", TransitionID: "slam",
			}},
			wantMessages: []string{"Захлопнуть"},
		},
		{
			name: "empty folder",
			session: checkSession(func(session *Session) {
				session.Terminals[0].Root.Children[0].Children = []ContentNode{}
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindEmptyContent, Severity: FindingSeverityNote, TerminalID: "t1", NodeID: "logs",
			}},
			wantMessages: []string{"Журналы"},
		},
		{
			name: "entry with only empty blocks",
			session: checkSession(func(session *Session) {
				session.Terminals[0].Root.Children[2].Blocks = []EntryContentBlock{
					{ID: "b_diag", InitialText: " "},
					{ID: "b_diag_more"},
				}
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindEmptyContent, Severity: FindingSeverityNote, TerminalID: "t1", NodeID: "diag",
			}},
			wantMessages: []string{"Диагностика"},
		},
		{
			name: "command with no result and no action",
			session: checkSession(func(session *Session) {
				session.Terminals[1].Root.Children[0].Text = ""
			}),
			cfg:         checkPlayers(nil),
			cfgResolved: true,
			want: []SessionFinding{{
				Kind: FindingKindEmptyContent, Severity: FindingSeverityNote, TerminalID: "t2", NodeID: "status",
			}},
			wantMessages: []string{"Статус"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := CheckSession(test.session, test.cfg, test.cfgResolved)

			require.Empty(t, cmp.Diff(test.want, got, ignoreFindingMessage), "CheckSession() findings (-want +got)")
			require.Len(t, test.wantMessages, len(got))
			for index, finding := range got {
				require.Contains(t, finding.Message, test.wantMessages[index], "finding %d message", index)
			}
		})
	}
}

func TestCheckSessionCountsEveryAuthoredRecoveryPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		seed func(*Session)
	}{
		{
			name: "recovery transition",
			seed: nil,
		},
		{
			name: "recovery program",
			seed: func(session *Session) {
				session.Facility.Devices[0].Transitions[1].Recovery = true
				session.Facility.Conditions[0].Recovery = []DiagnosticRecoveryReference{
					{RecoveryProgramID: new("reseal")},
				}
			},
		},
		{
			name: "private Overseer recovery",
			seed: func(session *Session) {
				session.Facility.Conditions[0].Recovery = []DiagnosticRecoveryReference{
					{PrivateOverseerAction: new(true)},
				}
			},
		},
		{
			name: "condition that blocks nothing",
			seed: func(session *Session) {
				session.Facility.Conditions[0].Effects = []DiagnosticEffect{
					{DisplayInstability: &DisplayInstabilityEffect{}},
				}
				session.Facility.Conditions[0].Recovery = nil
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			session := checkSession(test.seed)
			require.NoError(t, ValidateSession(session))

			require.Empty(t, CheckSession(session, checkPlayers(nil), true))
		})
	}
}

func TestCheckSessionOrdersFindingsDeterministically(t *testing.T) {
	t.Parallel()

	seed := func(session *Session) {
		session.Terminals[1].HackLevel = 9
		session.TerminalGroups = session.TerminalGroups[:1]
		session.PlayerConfig = ""
		session.Terminals[0].Root.Children[0].Children = []ContentNode{}
		session.Terminals[1].Root.Children[0].Text = ""
		door := &session.Facility.Devices[0]
		door.States = append(door.States, FacilityDeviceState{ID: "broken", Name: "Сломана"})
		door.Transitions = append(door.Transitions, FacilityDeviceTransition{
			ID: "slam", Name: "Захлопнуть", SourceStateID: "open", DestinationStateID: "sealed",
		})
		session.Facility.Conditions[0].Recovery = nil
	}
	session := checkSession(seed)
	cfg := checkPlayers(func(cfg *PlayerConfig) {
		cfg.Roster[0].Name = ""
		cfg.Roster[1].Intelligence = 0
	})
	before := CloneSession(session)

	got := CheckSession(session, cfg, false)

	want := []SessionFinding{
		{Kind: FindingKindValidation, Severity: FindingSeverityProblem},
		{Kind: FindingKindUnrecoverableBlock, Severity: FindingSeverityProblem, DeviceID: "door", ConditionID: "jam"},
		{Kind: FindingKindGroupMembership, Severity: FindingSeverityProblem, TerminalID: "t2"},
		{Kind: FindingKindPlayerConfigMissing, Severity: FindingSeverityProblem},
		{Kind: FindingKindCharacterField, Severity: FindingSeverityProblem, CharacterID: "medic"},
		{Kind: FindingKindCharacterField, Severity: FindingSeverityProblem, CharacterID: "scout"},
		{Kind: FindingKindUnreachedState, Severity: FindingSeverityNote, DeviceID: "door", StateID: "broken"},
		{Kind: FindingKindUnusedTransition, Severity: FindingSeverityNote, DeviceID: "door", TransitionID: "slam"},
		{Kind: FindingKindEmptyContent, Severity: FindingSeverityNote, TerminalID: "t1", NodeID: "logs"},
		{Kind: FindingKindEmptyContent, Severity: FindingSeverityNote, TerminalID: "t2", NodeID: "status"},
	}
	require.Empty(t, cmp.Diff(want, got, ignoreFindingMessage), "CheckSession() order (-want +got)")
	require.Empty(t, cmp.Diff(before, session), "CheckSession() must not change the session")
	require.Empty(t, cmp.Diff(got, CheckSession(session, cfg, false)), "a repeated check must be identical")

	reordered := CloneSession(session)
	slices.Reverse(reordered.Terminals)
	slices.Reverse(reordered.Facility.Devices[0].States)
	slices.Reverse(reordered.Facility.Devices[0].Transitions)
	reorderedCfg := checkPlayers(func(cfg *PlayerConfig) {
		cfg.Roster[0].Name = ""
		cfg.Roster[1].Intelligence = 0
		slices.Reverse(cfg.Roster)
	})
	require.Empty(t, cmp.Diff(want, CheckSession(reordered, reorderedCfg, false), ignoreFindingMessage),
		"authored order must not change the report order (-want +got)")
}

func TestCheckSessionReportsNoProblemsForTheDemo(t *testing.T) {
	t.Parallel()

	rawSession, err := os.ReadFile(filepath.Join("..", "..", "sessions", "demo.json"))
	require.NoError(t, err)
	session, err := DecodeSession(rawSession)
	require.NoError(t, err)
	rawPlayers, err := os.ReadFile(filepath.Join("..", "..", "sessions", "demo-players.json"))
	require.NoError(t, err)
	players, err := DecodePlayerConfig(rawPlayers)
	require.NoError(t, err)

	findings := CheckSession(session, &players, true)

	for _, finding := range findings {
		require.Equal(t, FindingSeverityNote, finding.Severity, "demo problem: %#v", finding)
		require.NotEmpty(t, finding.Message)
	}
}

// checkSession returns a fresh valid session with no findings, changed by seed.
func checkSession(seed func(*Session)) Session {
	session := Session{
		Version:      1,
		Name:         "Проверка",
		PlayerConfig: "players.json",
		Terminals: []Terminal{
			{
				ID: "t1", Name: "Пульт", HackLevel: 1,
				Root: ContentNode{ID: "root", Type: NodeFolder, Name: "ROOT", Children: []ContentNode{
					{ID: "logs", Type: NodeFolder, Name: "Журналы", Children: []ContentNode{
						{ID: "log", Type: NodeEntry, Name: "Запись", Description: "Смена сдана."},
					}},
					{
						ID: "open", Type: NodeCommand, Name: "Открыть дверь", Text: "Дверь открыта.",
						StateChange: &StateChangeConfig{
							CompletedName: "Дверь открыта", ConfirmationText: "Открыть дверь?",
							FacilityAction: &FacilityActionConfig{Transitions: &FacilityTransitionList{
								Transitions: []FacilityTransitionRequest{{DeviceID: "door", TransitionID: "open"}},
							}},
						},
					},
					{ID: "diag", Type: NodeEntry, Name: "Диагностика", Blocks: []EntryContentBlock{
						{ID: "b_diag", InitialText: "Привод заклинило."},
						{ID: "b_diag_more", FacilityTextVariants: []FacilityTextVariant{
							{When: FacilityStateEquality{DeviceID: "door", StateID: "open"}, Text: "Привод свободен."},
						}},
					}},
				}},
			},
			{
				ID: "t2", Name: "Шлюз",
				Root: ContentNode{ID: "root", Type: NodeFolder, Name: "ROOT", Children: []ContentNode{
					{ID: "status", Type: NodeCommand, Name: "Статус", Text: "Давление в норме."},
				}},
			},
		},
		TerminalGroups: []TerminalGroup{
			{ID: "g1", Name: "Группа пульта", TerminalIDs: []string{"t1"}},
			{ID: "g2", Name: "Группа шлюза", TerminalIDs: []string{"t2"}},
		},
		Facility: &Facility{
			Revision: 1,
			Devices: []FacilityDevice{{
				ID: "door", Name: "Гермодверь", Kind: FacilityDeviceKindDoor,
				InitialStateID: "sealed", CurrentStateID: "sealed",
				States: []FacilityDeviceState{{ID: "sealed", Name: "Заперта"}, {ID: "open", Name: "Открыта"}},
				Transitions: []FacilityDeviceTransition{
					{
						ID: "open", Name: "Открыть", SourceStateID: "sealed", DestinationStateID: "open", Recovery: true,
						ConditionEffects: []FacilityConditionEffect{{ConditionID: "jam", Active: false}},
					},
					{ID: "seal", Name: "Запереть", SourceStateID: "open", DestinationStateID: "sealed"},
				},
			}},
			Conditions: []DiagnosticCondition{{
				ID: "jam", Name: "Заклинило", Category: DiagnosticConditionCategoryOffline,
				Device: &DiagnosticDeviceScope{DeviceID: "door"},
				Effects: []DiagnosticEffect{
					{CapabilityBlock: &CapabilityBlockEffect{Capability: FacilityCapabilityExecuteCommand}},
					{DiagnosticPath: &DiagnosticPathEffect{TerminalID: "t1", NodeID: "diag"}},
				},
				Recovery: []DiagnosticRecoveryReference{
					{Transition: &FacilityTransitionRequest{DeviceID: "door", TransitionID: "open"}},
				},
			}},
			RecoveryPrograms: []RecoveryProgram{{
				ID: "reseal", Name: "Перезапуск шлюза",
				Transitions: []FacilityTransitionRequest{{DeviceID: "door", TransitionID: "seal"}},
			}},
		},
	}
	if seed != nil {
		seed(&session)
	}
	return session
}

// checkPlayers returns a fresh valid player configuration, changed by seed.
func checkPlayers(seed func(*PlayerConfig)) *PlayerConfig {
	cfg := &PlayerConfig{Version: 1, Name: "Игроки", Roster: []CharacterRosterEntry{
		{ID: "scout", Name: "Пайпер", Intelligence: 7},
		{ID: "medic", Name: "Кюри", Intelligence: 10, HackerPerkAvailable: true},
	}}
	if seed != nil {
		seed(cfg)
	}
	return cfg
}
