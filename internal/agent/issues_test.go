package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

// overseerFailureEntry matches one line of the facilityFailureMessages table
// in overseer.js: `'code': 'message',` or `code: 'message',`.
var overseerFailureEntry = regexp.MustCompile(`^'?([a-z-]+)'?: '([^']*)',$`)

// TestFacilityFailureMessagesMatchTheOverseer keeps the agent's failure
// messages identical to the Overseer's, so Claude reads the wording the GM
// reads (FR-017).
func TestFacilityFailureMessagesMatchTheOverseer(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "..", "frontend", "overseer", "src", "overseer.js"))
	require.NoError(t, err)
	text := string(source)
	start := strings.Index(text, "const facilityFailureMessages = Object.freeze({")
	require.GreaterOrEqual(t, start, 0, "overseer.js has no facilityFailureMessages table")
	end := strings.Index(text[start:], "});")
	require.Positive(t, end)

	overseer := make(map[domain.FacilityFailureCode]string)
	for _, line := range strings.Split(text[start:start+end], "\n")[1:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		match := overseerFailureEntry.FindStringSubmatch(line)
		require.NotNil(t, match, "unexpected table line %q", line)
		overseer[domain.FacilityFailureCode(match[1])] = match[2]
	}
	assert.Equal(t, overseer, facilityFailureMessages)
	assert.Contains(t, text, "general: '"+facilityGeneralMessage+"'")
	assert.Contains(t, text, "general: '"+terminalGroupsFailure+"'")
	assert.Contains(t, text, "const ROOT_FOLDER_LABEL = '"+rootFolderLabel+"';")
}

func TestFacilityIssueMessageNamesTheEntityAsTheOverseerDoes(t *testing.T) {
	session := demoSession(t)
	tests := map[string]struct {
		issue domain.FacilityIssue
		want  string
	}{
		"device": {
			issue: domain.FacilityIssue{Code: domain.FacilityFailureConflict, EntityKind: "device", EntityID: new("vault-door-main")},
			want:  "Правка противоречит текущим данным локации. Проверьте связанные элементы и повторите. Затронуто: устройство «Гермодверь Убежища 76».",
		},
		"device state": {
			issue: domain.FacilityIssue{
				Code: domain.FacilityFailureConflict, EntityKind: "device-state", EntityID: new("open"),
				ReferenceKind: new("owner"), ReferenceID: new("vault-door-main"),
			},
			want: "Правка противоречит текущим данным локации. Проверьте связанные элементы и повторите. " +
				"Затронуто: состояние «Открыта» устройства «Гермодверь Убежища 76».",
		},
		"unknown entity": {
			issue: domain.FacilityIssue{Code: domain.FacilityFailureMissingReference, EntityKind: "device", EntityID: new("gone")},
			want:  "Ссылка ведёт на удалённый элемент локации. Выберите существующий элемент и повторите.",
		},
		"unknown code": {
			issue: domain.FacilityIssue{Code: "unexpected", EntityKind: "session"},
			want:  facilityGeneralMessage,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, facilityIssueMessage(tt.issue, &session))
		})
	}
}

func TestFacilityIssueToProtoMapsEveryCode(t *testing.T) {
	for code := range facilityFailureMessages {
		issue := facilityIssueToProto(domain.FacilityIssue{Code: code, EntityKind: "device", EntityID: new("d")})
		assert.NotEqual(t, privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_UNSPECIFIED, issue.GetCode(), code)
		assert.Equal(t, code, facilityFailureFromProto(issue.GetCode()), "the mapping round-trips")
		assert.Equal(t, "d", issue.GetEntityId())
	}
}

func TestSessionValidationIssueTargets(t *testing.T) {
	session := demoSession(t)
	tests := map[string]struct {
		err                        string
		terminal, node, kind, item string
	}{
		"terminal setting": {err: "terminals[1].hackLevel must be between 0 and 5", terminal: "t_demo2"},
		"root folder":      {err: "terminals[0].root must be folder root", terminal: "t_demo1", node: "root"},
		"nested node": {
			err: "terminals[0].root.children[0].children[0].name must not be blank", terminal: "t_demo1", node: "n_entry_vault_parameters",
		},
		"device":           {err: "facility.devices[1].states must contain at least one state", kind: "device", item: "vault-door-main"},
		"condition":        {err: "facility.conditions[0].effects must contain at least one effect", kind: "condition", item: "door-offline"},
		"recovery program": {err: "facility.recoveryPrograms[1].transitions must not be empty", kind: "recovery-program", item: "air-recovery-76"},
		"out of range":     {err: "terminals[99].name must not be blank"},
		"session":          {err: "name must not be blank"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			issue := sessionValidationIssue(errors.New(tt.err), session)
			assert.Equal(t, "validation", issue.GetCode())
			assert.Equal(t, validationPrefix+tt.err, issue.GetMessage())
			assert.Equal(t, tt.terminal, issue.GetTerminalId())
			assert.Equal(t, tt.node, issue.GetNodeId())
			assert.Equal(t, tt.kind, issue.GetEntityKind())
			assert.Equal(t, tt.item, issue.GetEntityId())
		})
	}
}

// TestDomainLimitNamesTheCapOfEachValidationError covers FR-022: each cap
// the domain reports is named for what it caps. An ID, a name, or a text
// inside the facility is a length, not a count of facility items.
func TestDomainLimitNamesTheCapOfEachValidationError(t *testing.T) {
	tests := map[string]struct {
		text string
		want string
	}{
		"session name":            {text: "name exceeds 256 bytes", want: "name"},
		"terminal count":          {text: "terminals exceeds limit 1000", want: "MaxTerminals"},
		"node count":              {text: "terminals[0].root exceeds node limit 100000", want: "MaxNodes"},
		"node depth":              {text: "terminals[0].root.children[0] exceeds depth limit 64", want: "MaxNodeDepth"},
		"node ID":                 {text: "terminals[0].root.children[2].id exceeds 256 bytes", want: "id"},
		"group member":            {text: "terminalGroups[0].terminalIds[1] exceeds 256 bytes", want: "id"},
		"transition target":       {text: "terminals[0].root.children[1].terminalTransition.targetTerminalId exceeds 256 bytes", want: "id"},
		"facility state ID":       {text: "facility.devices[0].states[1].id exceeds 256 bytes", want: "id"},
		"facility state field":    {text: "facility.devices[0].initialStateId exceeds 256 bytes", want: "id"},
		"intro":                   {text: "terminals[0].introText exceeds 65536 bytes", want: "intro"},
		"node name":               {text: "terminals[0].root.children[0].name exceeds 256 bytes", want: "name"},
		"completed name":          {text: "terminals[0].root.children[0].stateChange.completedName exceeds 256 bytes", want: "name"},
		"facility custom kind":    {text: "facility.devices[0].customKind exceeds 256 bytes", want: "name"},
		"facility name variant":   {text: "terminals[0].root.children[0].facilityNameVariants[0].text exceeds 256 bytes", want: "name"},
		"facility text variant":   {text: "terminals[0].root.children[0].blocks[0].facilityTextVariants[0].text exceeds 1048576 bytes", want: "body"},
		"facility record text":    {text: "facility.conditions[0].effects[0].recordSubstitution.replacementText exceeds 1048576 bytes", want: "body"},
		"entry text":              {text: "terminals[0].root.children[0].description exceeds 1048576 bytes", want: "body"},
		"composed entry text":     {text: "terminals[0].root.children[0].blocks initial composed text exceeds 1048576 bytes", want: "body"},
		"facility list":           {text: "facility.devices exceeds limit 1000", want: "facility"},
		"facility items":          {text: "facility.devices[0] exceeds facility item limit 100000", want: "facility"},
		"facility references":     {text: "facility.conditions[0].recovery[0] exceeds facility reference limit 100000", want: "facility"},
		"character name in runes": {text: "roster[0].name exceeds 80 characters", want: "name"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			limit, ok := domainLimit(errors.New(tt.text))

			require.True(t, ok)
			assert.Equal(t, tt.want, limit)
			assert.NotEmpty(t, limitMessages[limit], "the limit has a Russian name")
		})
	}
	for _, text := range []string{"name must not be blank", "terminals[0].root.children[0].id duplicates \"n\""} {
		_, ok := domainLimit(errors.New(text))
		assert.False(t, ok, "%q is not about a cap", text)
	}
	_, ok := domainLimit(nil)
	assert.False(t, ok)
}

// TestDomainLimitNamesTheCapOfRealValidationErrors covers FR-022 against the
// domain's own wording: each case breaks one cap of a valid session or player
// configuration, and domainLimit must name that cap from the error
// domain.ValidateSession or domain.ValidatePlayerConfig really returns, so a
// change of the domain's wording fails here instead of mislabelling a limit.
func TestDomainLimitNamesTheCapOfRealValidationErrors(t *testing.T) {
	// The domain's byte caps of names and IDs, intro texts, and bodies.
	const (
		nameBytes  = 256
		introBytes = 64 << 10
		bodyBytes  = 1 << 20
	)
	over := func(limit int) string { return strings.Repeat("a", limit+1) }
	base := demoSession(t)
	require.NoError(t, domain.ValidateSession(base), "the demo session is valid")
	session := func(edit func(s *domain.Session)) error {
		s := domain.CloneSession(base)
		edit(&s)
		return domain.ValidateSession(s)
	}
	config := func(edit func(c *domain.PlayerConfig)) error {
		c := domain.PlayerConfig{Version: 1, Name: "Отряд", Roster: []domain.CharacterRosterEntry{{ID: "c-1", Name: "Нора", Intelligence: 5}}}
		require.NoError(t, domain.ValidatePlayerConfig(c), "the configuration is valid")
		edit(&c)
		return domain.ValidatePlayerConfig(c)
	}
	isCommand := func(n *domain.ContentNode) bool { return n.Type == domain.NodeCommand }
	appendNode := func(s *domain.Session, child domain.ContentNode) {
		s.Terminals[0].Root.Children = append(s.Terminals[0].Root.Children, child)
	}

	tests := map[string]struct {
		err  func(t *testing.T) error
		want string
	}{
		"session name": {want: "name", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Name = over(nameBytes) })
		}},
		"terminal count": {want: "MaxTerminals", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Terminals = padPastCap(s.Terminals, domain.MaxTerminals) })
		}},
		"terminal ID": {want: "id", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Terminals[0].ID = over(nameBytes) })
		}},
		"terminal name": {want: "name", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Terminals[0].Name = over(nameBytes) })
		}},
		"intro": {want: "intro", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Terminals[0].IntroText = over(introBytes) })
		}},
		"node count": {want: "MaxNodes", err: func(*testing.T) error {
			return session(func(s *domain.Session) {
				children := make([]domain.ContentNode, domain.MaxNodes)
				for index := range children {
					children[index] = domain.ContentNode{ID: fmt.Sprintf("n%d", index), Name: "Запись", Type: domain.NodeEntry}
				}
				s.Terminals[0].Root.Children = children
			})
		}},
		"node depth": {want: "MaxNodeDepth", err: func(*testing.T) error {
			return session(func(s *domain.Session) {
				// The root is depth one, so the last of these folders is one
				// level too deep.
				deepest := domain.ContentNode{ID: "deep-64", Name: "Папка", Type: domain.NodeFolder, Children: []domain.ContentNode{}}
				for depth := domain.MaxNodeDepth - 1; depth > 0; depth-- {
					deepest = domain.ContentNode{
						ID: fmt.Sprintf("deep-%d", depth), Name: "Папка", Type: domain.NodeFolder, Children: []domain.ContentNode{deepest},
					}
				}
				appendNode(s, deepest)
			})
		}},
		"node ID": {want: "id", err: func(t *testing.T) error {
			return session(func(s *domain.Session) { capCaseNode(t, s, isCommand).ID = over(nameBytes) })
		}},
		"node name": {want: "name", err: func(t *testing.T) error {
			return session(func(s *domain.Session) { capCaseNode(t, s, isCommand).Name = over(nameBytes) })
		}},
		"command text": {want: "body", err: func(t *testing.T) error {
			return session(func(s *domain.Session) { capCaseNode(t, s, isCommand).Text = over(bodyBytes) })
		}},
		"completed name": {want: "name", err: func(t *testing.T) error {
			return session(func(s *domain.Session) {
				capCaseNode(t, s, func(n *domain.ContentNode) bool { return n.StateChange != nil }).StateChange.CompletedName = over(nameBytes)
			})
		}},
		"confirmation text": {want: "body", err: func(t *testing.T) error {
			return session(func(s *domain.Session) {
				capCaseNode(t, s, func(n *domain.ContentNode) bool { return n.StateChange != nil }).StateChange.ConfirmationText = over(bodyBytes)
			})
		}},
		"transition target": {want: "id", err: func(t *testing.T) error {
			return session(func(s *domain.Session) {
				capCaseNode(t, s, func(n *domain.ContentNode) bool { return n.TerminalTransition != nil }).TerminalTransition.TargetTerminalID = over(domain.MaxTerminalIDBytes)
			})
		}},
		"entry text": {want: "body", err: func(*testing.T) error {
			return session(func(s *domain.Session) {
				appendNode(s, domain.ContentNode{ID: "long-entry", Name: "Запись", Type: domain.NodeEntry, Description: over(bodyBytes)})
			})
		}},
		"entry block": {want: "body", err: func(t *testing.T) error {
			return session(func(s *domain.Session) {
				capCaseNode(t, s, func(n *domain.ContentNode) bool { return len(n.Blocks) > 0 }).Blocks[0].InitialText = over(bodyBytes)
			})
		}},
		"composed entry text": {want: "body", err: func(*testing.T) error {
			return session(func(s *domain.Session) {
				half := strings.Repeat("a", bodyBytes/2)
				appendNode(s, domain.ContentNode{ID: "long-blocks", Name: "Запись", Type: domain.NodeEntry, Blocks: []domain.EntryContentBlock{
					{ID: "long-1", InitialText: half}, {ID: "long-2", InitialText: half},
				}})
			})
		}},
		"group ID": {want: "id", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.TerminalGroups[0].ID = over(nameBytes) })
		}},
		"group name": {want: "name", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.TerminalGroups[0].Name = over(nameBytes) })
		}},
		"group member": {want: "id", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.TerminalGroups[0].TerminalIDs[0] = over(nameBytes) })
		}},
		"facility devices": {want: "facility", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Facility.Devices = padPastCap(s.Facility.Devices, 1000) })
		}},
		"device states": {want: "facility", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Facility.Devices[0] = capCaseBulkDevice(0, 1001) })
		}},
		"facility items": {want: "facility", err: func(*testing.T) error {
			return session(func(s *domain.Session) {
				for index := range 100 {
					s.Facility.Devices = append(s.Facility.Devices, capCaseBulkDevice(index, 1000))
				}
			})
		}},
		"device ID": {want: "id", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Facility.Devices[0].ID = over(nameBytes) })
		}},
		"device name": {want: "name", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Facility.Devices[0].Name = over(nameBytes) })
		}},
		"device state ID": {want: "id", err: func(*testing.T) error {
			return session(func(s *domain.Session) { s.Facility.Devices[0].States[0].ID = over(nameBytes) })
		}},
		"device custom kind": {want: "name", err: func(*testing.T) error {
			return session(func(s *domain.Session) {
				s.Facility.Devices[0].Kind = domain.FacilityDeviceKindCustom
				s.Facility.Devices[0].CustomKind = over(nameBytes)
			})
		}},
		"facility name variant": {want: "name", err: func(t *testing.T) error {
			return session(func(s *domain.Session) {
				capCaseNode(t, s, func(n *domain.ContentNode) bool { return len(n.FacilityNameVariants) > 0 }).FacilityNameVariants[0].Text = over(nameBytes)
			})
		}},
		"facility name variants": {want: "facility", err: func(t *testing.T) error {
			return session(func(s *domain.Session) {
				named := capCaseNode(t, s, func(n *domain.ContentNode) bool { return len(n.FacilityNameVariants) > 0 })
				named.FacilityNameVariants = padPastCap(named.FacilityNameVariants, 1000)
			})
		}},
		"facility text variant": {want: "body", err: func(t *testing.T) error {
			return session(func(s *domain.Session) {
				hasVariants := func(block domain.EntryContentBlock) bool { return len(block.FacilityTextVariants) > 0 }
				entry := capCaseNode(t, s, func(n *domain.ContentNode) bool { return slices.ContainsFunc(n.Blocks, hasVariants) })
				entry.Blocks[slices.IndexFunc(entry.Blocks, hasVariants)].FacilityTextVariants[0].Text = over(bodyBytes)
			})
		}},
		"record substitution": {want: "body", err: func(t *testing.T) error {
			return session(func(s *domain.Session) { capCaseRecordSubstitution(t, s).ReplacementText = over(bodyBytes) })
		}},
		"player-config name": {want: "name", err: func(*testing.T) error {
			return config(func(c *domain.PlayerConfig) { c.Name = over(nameBytes) })
		}},
		"roster count": {want: "MaxRosterEntries", err: func(*testing.T) error {
			return config(func(c *domain.PlayerConfig) {
				for len(c.Roster) <= domain.MaxRosterEntries {
					c.Roster = append(c.Roster, domain.CharacterRosterEntry{
						ID: domain.CharacterID(fmt.Sprintf("c-%d", len(c.Roster)+1)), Name: "Нора", Intelligence: 5,
					})
				}
			})
		}},
		"character ID": {want: "id", err: func(*testing.T) error {
			return config(func(c *domain.PlayerConfig) { c.Roster[0].ID = domain.CharacterID(over(nameBytes)) })
		}},
		"character name": {want: "name", err: func(*testing.T) error {
			return config(func(c *domain.PlayerConfig) {
				c.Roster[0].Name = strings.Repeat("я", domain.MaxCharacterNameRunes+1)
			})
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := tt.err(t)
			require.Error(t, err, "the input exceeds a cap")

			limit, ok := domainLimit(err)

			require.True(t, ok, "%q is about a cap", err)
			assert.Equal(t, tt.want, limit, "the limit of %q", err)
			assert.NotEmpty(t, limitMessages[limit], "the limit has a Russian name")
		})
	}
}

// capCaseNode returns the first node of s that match accepts.
func capCaseNode(t *testing.T, s *domain.Session, match func(*domain.ContentNode) bool) *domain.ContentNode {
	t.Helper()
	var find func(*domain.ContentNode) *domain.ContentNode
	find = func(n *domain.ContentNode) *domain.ContentNode {
		if match(n) {
			return n
		}
		for index := range n.Children {
			if found := find(&n.Children[index]); found != nil {
				return found
			}
		}
		return nil
	}
	for index := range s.Terminals {
		if found := find(&s.Terminals[index].Root); found != nil {
			return found
		}
	}
	require.FailNow(t, "the demo session has no such node")
	return nil
}

// capCaseRecordSubstitution returns the first record substitution among the
// fault effects of s.
func capCaseRecordSubstitution(t *testing.T, s *domain.Session) *domain.RecordSubstitutionEffect {
	t.Helper()
	for _, condition := range s.Facility.Conditions {
		for _, effect := range condition.Effects {
			if effect.RecordSubstitution != nil {
				return effect.RecordSubstitution
			}
		}
	}
	require.FailNow(t, "the demo session has no record substitution")
	return nil
}

// capCaseBulkDevice is a valid device with count states.
func capCaseBulkDevice(index, count int) domain.FacilityDevice {
	states := make([]domain.FacilityDeviceState, count)
	for state := range states {
		states[state] = domain.FacilityDeviceState{ID: fmt.Sprintf("s%d", state), Name: fmt.Sprintf("Состояние %d", state)}
	}
	return domain.FacilityDevice{
		ID: fmt.Sprintf("bulk-%d", index), Name: fmt.Sprintf("Устройство %d", index), Kind: domain.FacilityDeviceKindDoor,
		InitialStateID: "s0", CurrentStateID: "s0", States: states,
	}
}

// padPastCap appends copies of the first of items until they number more
// than limit, one past a domain cap.
func padPastCap[T any](items []T, limit int) []T {
	for len(items) <= limit {
		items = append(items, items[0])
	}
	return items
}
