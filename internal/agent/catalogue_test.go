package agent

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// contractTools is the order and payload pairing of
// specs/043-overseer-mcp-server/contracts/agent-tools.md § Catalogue.
var contractTools = []struct {
	name    string
	request protoreflect.FullName
	result  protoreflect.FullName
}{
	{"get_status", "fallout.terminal.agent.v1.GetStatusRequest", "fallout.terminal.agent.v1.StatusResult"},
	{"get_session_overview", "fallout.terminal.agent.v1.GetSessionOverviewRequest", "fallout.terminal.agent.v1.SessionOverview"},
	{"get_terminal", "fallout.terminal.agent.v1.GetTerminalRequest", "fallout.terminal.agent.v1.TerminalDetail"},
	{"get_facility", "fallout.terminal.agent.v1.GetFacilityRequest", "fallout.terminal.agent.v1.FacilityDetail"},
	{"preview_terminal", "fallout.terminal.agent.v1.PreviewTerminalRequest", "fallout.terminal.agent.v1.PreviewTerminalResult"},
	{"inspect_dependencies", "fallout.terminal.agent.v1.InspectDependenciesRequest", "fallout.terminal.agent.v1.InspectDependenciesResult"},
	{"get_situation", "fallout.terminal.agent.v1.GetSituationRequest", "fallout.terminal.agent.v1.GameSituation"},
	{"list_player_actions", "fallout.terminal.agent.v1.ListPlayerActionsRequest", "fallout.terminal.agent.v1.PlayerActionPage"},
	{"list_characters", "fallout.terminal.agent.v1.ListCharactersRequest", "fallout.terminal.agent.v1.CharacterList"},
	{"wait_for_game_event", "fallout.terminal.agent.v1.WaitForGameEventRequest", "fallout.terminal.agent.v1.GameEventResult"},
	{"check_session", "fallout.terminal.agent.v1.CheckSessionRequest", "fallout.terminal.agent.v1.SessionCheckReport"},
	{"apply_authoring_changes", "fallout.terminal.agent.v1.ApplyAuthoringChangesRequest", "fallout.terminal.agent.v1.AuthoringChangeResult"},
	{"replace_terminal_groups", "fallout.terminal.agent.v1.ReplaceTerminalGroupsRequest", "fallout.terminal.agent.v1.TerminalGroupsResult"},
	{"open_session", "fallout.terminal.agent.v1.OpenSessionRequest", "fallout.terminal.agent.v1.SessionFileResult"},
	{"create_session", "fallout.terminal.agent.v1.CreateSessionRequest", "fallout.terminal.agent.v1.SessionFileResult"},
	{"open_player_config", "fallout.terminal.agent.v1.OpenPlayerConfigRequest", "fallout.terminal.agent.v1.PlayerConfigFileResult"},
	{"create_player_config", "fallout.terminal.agent.v1.CreatePlayerConfigRequest", "fallout.terminal.agent.v1.PlayerConfigFileResult"},
	{"write_handout_pack", "fallout.terminal.agent.v1.WriteHandoutPackRequest", "fallout.terminal.agent.v1.HandoutPackResult"},
	{"perform_live_action", "fallout.terminal.agent.v1.PerformLiveActionRequest", "fallout.terminal.agent.v1.LiveActionResult"},
	{"change_character", "fallout.terminal.agent.v1.ChangeCharacterRequest", "fallout.terminal.agent.v1.ChangeCharacterResult"},
}

func TestCatalogueOrderAndPayloads(t *testing.T) {
	tools := Catalogue()
	require.Len(t, tools, len(contractTools))
	for i, want := range contractTools {
		assert.Equal(t, want.name, tools[i].Name, "position %d", i+1)
		assert.Equal(t, want.request, tools[i].Request.FullName(), want.name)
		assert.Equal(t, want.result, tools[i].Result.FullName(), want.name)
	}
}

func TestCatalogueDescriptions(t *testing.T) {
	for _, tool := range Catalogue() {
		t.Run(tool.Name, func(t *testing.T) {
			assert.NotEmpty(t, tool.Title)
			assert.True(t, hasCyrillic(tool.Title), "title must be Russian")
			assert.LessOrEqual(t, utf8.RuneCountInString(tool.Description), maxDescriptionRunes)
			assert.True(t, hasCyrillic(tool.Description), "description must be Russian")
			if len(tool.Rules) == 0 {
				assert.Contains(t, tool.Description, "Подтверждение не требуется")
				return
			}
			assert.Contains(t, tool.Description, "Подтверждение ведущего")
			for _, rule := range tool.Rules {
				assert.Contains(t, tool.Description, "(правило "+string(rule)+")")
			}
		})
	}
}

func hasCyrillic(text string) bool {
	return strings.IndexFunc(text, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) }) >= 0
}

func TestCatalogueContractColumns(t *testing.T) {
	readIdempotent := Annotations{ReadOnly: true, Idempotent: true}
	read := Annotations{ReadOnly: true}
	destructive := Annotations{Destructive: true}
	tests := map[string]struct {
		annotations Annotations
		rules       []ConfirmationRule
		guards      []GuardKind
		longOp      LongOpMode
	}{
		"get_status":           {annotations: readIdempotent},
		"get_session_overview": {annotations: readIdempotent},
		"get_terminal":         {annotations: readIdempotent},
		"get_facility":         {annotations: readIdempotent},
		"preview_terminal":     {annotations: readIdempotent},
		"inspect_dependencies": {annotations: readIdempotent},
		"get_situation":        {annotations: read},
		"list_player_actions":  {annotations: readIdempotent},
		"list_characters":      {annotations: readIdempotent},
		"wait_for_game_event":  {annotations: read, longOp: LongOpAlways},
		"check_session":        {annotations: readIdempotent, longOp: LongOpAlways},
		"apply_authoring_changes": {
			annotations: destructive, rules: []ConfirmationRule{RuleA, RuleD},
			guards: []GuardKind{GuardAuthoring}, longOp: LongOpWhenConfirmed,
		},
		"replace_terminal_groups": {
			annotations: destructive, rules: []ConfirmationRule{RuleB, RuleD},
			guards: []GuardKind{GuardGroups}, longOp: LongOpWhenConfirmed,
		},
		// open_session replaces the open session; the create tools and the
		// pack overwrite an existing file.
		"open_session": {
			annotations: destructive, rules: []ConfirmationRule{RuleF}, guards: []GuardKind{GuardAuthoring}, longOp: LongOpWhenConfirmed,
		},
		"create_session": {
			annotations: destructive, rules: []ConfirmationRule{RuleF, RuleG}, guards: []GuardKind{GuardAuthoring, GuardFile},
			longOp: LongOpWhenConfirmed,
		},
		"open_player_config": {guards: []GuardKind{GuardAuthoring}},
		"create_player_config": {
			annotations: destructive, rules: []ConfirmationRule{RuleG}, guards: []GuardKind{GuardAuthoring, GuardFile},
			longOp: LongOpWhenConfirmed,
		},
		"write_handout_pack": {
			annotations: destructive, rules: []ConfirmationRule{RuleG}, guards: []GuardKind{GuardAuthoring, GuardFile},
			longOp: LongOpWhenConfirmed,
		},
		"perform_live_action": {
			annotations: destructive, rules: []ConfirmationRule{RuleC, RuleD, RuleE},
			guards: []GuardKind{
				GuardBroadcast, GuardRequest, GuardFacility, GuardScene, GuardCommandState, GuardHack, GuardSessions,
			},
			longOp: LongOpWhenConfirmed,
		},
		"change_character": {
			annotations: destructive, rules: []ConfirmationRule{RuleD},
			guards: []GuardKind{GuardRoster}, longOp: LongOpWhenConfirmed,
		},
	}
	tools := Catalogue()
	require.Len(t, tests, len(tools))
	for _, tool := range tools {
		want, ok := tests[tool.Name]
		require.True(t, ok, tool.Name)
		assert.Equal(t, want.annotations, tool.Annotations, tool.Name)
		assert.Equal(t, want.rules, tool.Rules, tool.Name)
		assert.Equal(t, want.guards, tool.Guards, tool.Name)
		assert.Equal(t, want.longOp, tool.LongOp, tool.Name)
	}
}

func TestCatalogueMaxResultSizeMeta(t *testing.T) {
	for _, tool := range Catalogue() {
		switch tool.Name {
		case "get_terminal", "get_facility":
			assert.Equal(t, map[string]any{MetaMaxResultSizeChars: 200000}, tool.Meta, tool.Name)
		default:
			assert.Empty(t, tool.Meta, tool.Name)
		}
	}
}

func TestCatalogueReturnsCopies(t *testing.T) {
	tools := Catalogue()
	tools[2].Meta[MetaMaxResultSizeChars] = 1
	tools[11].Rules[0] = RuleG

	fresh := Catalogue()
	assert.Equal(t, 200000, fresh[2].Meta[MetaMaxResultSizeChars])
	assert.Equal(t, RuleA, fresh[11].Rules[0])
}

// TestWaitForGameEventDescribesTheBroadcastEnd covers data-model.md §
// PlayerActionHistory: the result of a broadcast's end carries one page of
// its actions with more, and the actions no result handed over are reported
// once, as a count in undeliveredActions, never all returned.
func TestWaitForGameEventDescribesTheBroadcastEnd(t *testing.T) {
	tool, ok := lookupTool("wait_for_game_event")
	require.True(t, ok)

	assert.NotContains(t, tool.Description, "все её действия", "the end returns one page, not every action")
	assert.Contains(t, tool.Description, "одну страницу")
	assert.Contains(t, tool.Description, "more")
	assert.Contains(t, tool.Description, "undeliveredActions")
	assert.Contains(t, tool.Description, "один раз")
}
