package playbooks

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"unicode"

	"github.com/google/go-cmp/cmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
)

const (
	testVersion = "2.1.0"
	// maxFileSize and maxSkillSize are the Claude Code skill limits, read
	// as decimal kilobytes so the check is never looser than the client.
	maxFileSize  = 100_000
	maxSkillSize = 400_000
)

var wantSkillNames = []string{
	"build-terminal-pack",
	"design-facility-scenario",
	"rehearse-session",
	"run-live-game",
}

func mustNew(t *testing.T, version string) *Manifest {
	t.Helper()
	m, err := New(version)
	if err != nil {
		t.Fatalf("New(%q) error = %v", version, err)
	}
	return m
}

// snapshot captures everything the manifest serves, for comparisons.
type snapshot struct {
	Skills  []Skill
	Content map[string]string
}

func takeSnapshot(t *testing.T, m *Manifest) snapshot {
	t.Helper()
	s := snapshot{Skills: m.Skills(), Content: make(map[string]string)}
	for _, skill := range s.Skills {
		for _, file := range skill.Files {
			content, ok := m.Lookup(file.URI)
			if !ok {
				t.Fatalf("Lookup(%q) found nothing for a manifest file", file.URI)
			}
			s.Content[file.URI] = content
		}
	}
	return s
}

func TestManifestListsTheFourPlaybooks(t *testing.T) {
	m := mustNew(t, testVersion)
	var names []string
	for _, skill := range m.Skills() {
		names = append(names, skill.Name)
		if want := "skill://" + skill.Name + "/SKILL.md"; skill.URI != want {
			t.Errorf("skill %q URI = %q, want %q", skill.Name, skill.URI, want)
		}
		checkPlaybookFileURIs(t, skill)
		got, ok := m.Skill(skill.URI)
		if !ok {
			t.Errorf("Skill(%q) found nothing", skill.URI)
		} else if diff := cmp.Diff(skill, got); diff != "" {
			t.Errorf("Skill(%q) mismatch (-Skills() +Skill()):\n%s", skill.URI, diff)
		}
	}
	if diff := cmp.Diff(wantSkillNames, names); diff != "" {
		t.Errorf("skill names mismatch (-want +got):\n%s", diff)
	}
}

// checkPlaybookFileURIs checks that skill lists its SKILL.md first and then
// only Markdown references under its own references directory.
func checkPlaybookFileURIs(t *testing.T, skill Skill) {
	t.Helper()
	if len(skill.Files) == 0 || skill.Files[0].URI != skill.URI {
		t.Errorf("skill %q files = %v, want SKILL.md first", skill.Name, skill.Files)
	}
	for _, file := range skill.Files[1:] {
		if !strings.HasPrefix(file.URI, "skill://"+skill.Name+"/references/") || path.Ext(file.URI) != ".md" {
			t.Errorf("skill %q reference URI = %q, want skill://%s/references/<file>.md", skill.Name, file.URI, skill.Name)
		}
	}
}

// Validation item 1 of contracts/playbooks.md.
func TestManifestIsDeterministicAndMatchesServedBytes(t *testing.T) {
	first := takeSnapshot(t, mustNew(t, testVersion))
	second := takeSnapshot(t, mustNew(t, testVersion))
	if diff := cmp.Diff(first, second); diff != "" {
		t.Fatalf("two manifests for one version differ (-first +second):\n%s", diff)
	}

	for _, skill := range first.Skills {
		for _, file := range skill.Files {
			content := first.Content[file.URI]
			sum := sha256.Sum256([]byte(content))
			if want := "sha256:" + hex.EncodeToString(sum[:]); file.Digest != want {
				t.Errorf("%s digest = %s, want %s", file.URI, file.Digest, want)
			}
			if file.Size != len(content) {
				t.Errorf("%s size = %d, want %d", file.URI, file.Size, len(content))
			}
		}
	}
}

// Validation item 2 of contracts/playbooks.md.
func TestPlaybookSizesStayWithinClaudeCodeLimits(t *testing.T) {
	for _, skill := range mustNew(t, testVersion).Skills() {
		total := 0
		for _, file := range skill.Files {
			if file.Size > maxFileSize {
				t.Errorf("%s is %d bytes, want at most %d", file.URI, file.Size, maxFileSize)
			}
			total += file.Size
		}
		if total > maxSkillSize {
			t.Errorf("skill %q is %d bytes, want at most %d", skill.Name, total, maxSkillSize)
		}
	}
}

// Validation item 3 of contracts/playbooks.md.
func TestPlaybookFrontmatter(t *testing.T) {
	m := mustNew(t, testVersion)
	for _, skill := range m.Skills() {
		t.Run(skill.Name, func(t *testing.T) {
			fm := skill.Frontmatter
			if fm.Name != skill.Name {
				t.Errorf("frontmatter name = %q, want the directory name %q", fm.Name, skill.Name)
			}
			if fm.Metadata.ApplicationVersion != testVersion {
				t.Errorf("metadata.application-version = %q, want %q", fm.Metadata.ApplicationVersion, testVersion)
			}
			if !mostlyCyrillic(fm.Description) {
				t.Errorf("description = %q, want non-empty Russian text", fm.Description)
			}

			checkServedPlaybookFrontmatter(t, m, skill)
		})
	}
}

// checkServedPlaybookFrontmatter checks that the SKILL.md m serves for skill
// carries the manifest's frontmatter, version included, and no version
// placeholder.
func checkServedPlaybookFrontmatter(t *testing.T, m *Manifest, skill Skill) {
	t.Helper()
	content, _ := m.Lookup(skill.URI)
	reparsed, err := parseServedFrontmatter(content)
	if err != nil {
		t.Fatalf("served SKILL.md frontmatter: %v", err)
	}
	if diff := cmp.Diff(skill.Frontmatter, reparsed); diff != "" {
		t.Errorf("served frontmatter mismatch (-manifest +served):\n%s", diff)
	}
	if strings.Contains(content, versionPlaceholder) {
		t.Errorf("served SKILL.md still contains %s", versionPlaceholder)
	}
}

// parseServedFrontmatter parses the frontmatter of served SKILL.md content.
func parseServedFrontmatter(content string) (Frontmatter, error) {
	rest, _ := strings.CutPrefix(content, frontmatterDelimiter)
	frontmatter, _, _ := strings.Cut(rest, "\n"+frontmatterDelimiter)
	return parseFrontmatter(frontmatter)
}

// mostlyCyrillic reports whether s has letters and most of them are Cyrillic.
func mostlyCyrillic(s string) bool {
	letters, cyrillic := 0, 0
	for _, r := range s {
		if unicode.IsLetter(r) {
			letters++
			if unicode.Is(unicode.Cyrillic, r) {
				cyrillic++
			}
		}
	}
	return letters > 0 && cyrillic*2 > letters
}

// FR-052: a version change changes the digests, so clients review the
// playbooks again.
func TestDigestsChangeWithApplicationVersion(t *testing.T) {
	older := mustNew(t, "2.1.0").Skills()
	newer := mustNew(t, "2.1.1").Skills()
	if len(older) != len(newer) {
		t.Fatalf("skill counts differ: %d and %d", len(older), len(newer))
	}
	for i := range older {
		before, after := older[i].Files[0], newer[i].Files[0]
		if before.URI != after.URI {
			t.Fatalf("skill order changed: %q and %q", before.URI, after.URI)
		}
		if before.Digest == after.Digest {
			t.Errorf("%s digest %s did not change with the application version", before.URI, before.Digest)
		}
		if newer[i].Frontmatter.Metadata.ApplicationVersion != "2.1.1" {
			t.Errorf("%s application version = %q, want 2.1.1", after.URI, newer[i].Frontmatter.Metadata.ApplicationVersion)
		}
	}
}

func TestManifestWithReferences(t *testing.T) {
	fsys := fstest.MapFS{
		"alpha/SKILL.md":              {Data: []byte(skillFile("alpha", "Используй, когда нужна альфа."))},
		"alpha/references/zeta.md":    {Data: []byte("# Зета\n")},
		"alpha/references/content.md": {Data: []byte("# Содержимое {{application-version}}\n")},
		"beta/SKILL.md":               {Data: []byte(skillFile("beta", "Используй, когда нужна бета."))},
	}
	m, err := build(fsys, "development")
	if err != nil {
		t.Fatalf("build() error = %v", err)
	}
	want := []Skill{
		{
			Name: "alpha",
			URI:  "skill://alpha/SKILL.md",
			Frontmatter: Frontmatter{
				Name:        "alpha",
				Description: "Используй, когда нужна альфа.",
				Metadata:    Metadata{ApplicationVersion: "development"},
			},
			Files: []File{
				fileEntry("skill://alpha/SKILL.md", renderedSkillFile("alpha", "Используй, когда нужна альфа.", "development")),
				fileEntry("skill://alpha/references/content.md", "# Содержимое {{application-version}}\n"),
				fileEntry("skill://alpha/references/zeta.md", "# Зета\n"),
			},
		},
		{
			Name: "beta",
			URI:  "skill://beta/SKILL.md",
			Frontmatter: Frontmatter{
				Name:        "beta",
				Description: "Используй, когда нужна бета.",
				Metadata:    Metadata{ApplicationVersion: "development"},
			},
			Files: []File{
				fileEntry("skill://beta/SKILL.md", renderedSkillFile("beta", "Используй, когда нужна бета.", "development")),
			},
		},
	}
	if diff := cmp.Diff(want, m.Skills()); diff != "" {
		t.Errorf("Skills() mismatch (-want +got):\n%s", diff)
	}
	if got, ok := m.Lookup("skill://alpha/references/content.md"); !ok || got != "# Содержимое {{application-version}}\n" {
		t.Errorf("Lookup(reference) = (%q, %t); the version is filled only into the frontmatter", got, ok)
	}
	for _, uri := range []string{"skill://alpha/references/missing.md", "skill://gamma/SKILL.md", "alpha/SKILL.md", ""} {
		if _, ok := m.Lookup(uri); ok {
			t.Errorf("Lookup(%q) found content, want nothing", uri)
		}
	}
	if _, ok := m.Skill("skill://alpha/references/zeta.md"); ok {
		t.Error("Skill(reference URI) found a skill, want nothing")
	}
}

func TestSkillsReturnsCopies(t *testing.T) {
	m := mustNew(t, testVersion)
	skills := m.Skills()
	skills[0].Files[0].Digest = "changed"
	skills[0].Name = "changed"
	if got := m.Skills()[0]; got.Name == "changed" || got.Files[0].Digest == "changed" {
		t.Error("changing the result of Skills() changed the manifest")
	}
}

func skillFile(name, description string) string {
	return "---\nname: " + name + "\ndescription: " + description +
		"\nmetadata:\n  application-version: \"{{application-version}}\"\n---\n\n# Заголовок\n"
}

func renderedSkillFile(name, description, version string) string {
	return strings.Replace(skillFile(name, description), versionPlaceholder, version, 1)
}

func fileEntry(uri, content string) File {
	sum := sha256.Sum256([]byte(content))
	return File{URI: uri, Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: len(content)}
}

func TestBuildRefusesInvalidPlaybooks(t *testing.T) {
	valid := skillFile("alpha", "Используй, когда нужна альфа.")
	tests := []struct {
		name    string
		fsys    fs.FS
		version string
	}{
		{name: "no playbooks", fsys: fstest.MapFS{}},
		{name: "file at the root", fsys: fstest.MapFS{"README.md": {Data: []byte("x")}}},
		{name: "missing SKILL.md", fsys: fstest.MapFS{"alpha/references/a.md": {Data: []byte("x")}}},
		{name: "invalid directory name", fsys: fstest.MapFS{"Alpha/SKILL.md": {Data: []byte(skillFile("Alpha", "Используй."))}}},
		{name: "name differs from directory", fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte(skillFile("beta", "Используй."))}}},
		{name: "unexpected top-level file", fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte(valid)}, "alpha/notes.md": {Data: []byte("x")}}},
		{name: "non-markdown reference", fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte(valid)}, "alpha/references/a.txt": {Data: []byte("x")}}},
		{name: "nested reference directory", fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte(valid)}, "alpha/references/deep/a.md": {Data: []byte("x")}}},
		{name: "other directory", fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte(valid)}, "alpha/scripts/a.md": {Data: []byte("x")}}},
		{name: "missing frontmatter", fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte("# Альфа\n")}}},
		{name: "unterminated frontmatter", fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte("---\nname: alpha\n")}}},
		{
			name: "hard-coded version",
			fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte(strings.Replace(valid, versionPlaceholder, "1.0.0", 1))}},
		},
		{
			name: "placeholder outside application-version",
			fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte(
				"---\nname: alpha\ndescription: \"{{application-version}}\"\nmetadata:\n  application-version: \"1.0.0\"\n---\n")}},
		},
		{name: "version with a quote", fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte(valid)}}, version: `1.0"`},
		{name: "blank version", fsys: fstest.MapFS{"alpha/SKILL.md": {Data: []byte(valid)}}, version: " "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			version := tt.version
			if version == "" {
				version = testVersion
			}
			if _, err := build(tt.fsys, version); err == nil {
				t.Fatal("build() error = nil, want a refusal")
			}
		})
	}
}

func TestParseFrontmatter(t *testing.T) {
	want := Frontmatter{
		Name:        "alpha",
		Description: "Используй, когда нужна альфа — и только тогда.",
		Metadata:    Metadata{ApplicationVersion: "2.0.0-rc.1"},
	}
	got, err := parseFrontmatter("name: alpha\ndescription: Используй, когда нужна альфа — и только тогда.\nmetadata:\n  application-version: \"2.0.0-rc.1\"\n")
	if err != nil {
		t.Fatalf("parseFrontmatter() error = %v", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("parseFrontmatter() mismatch (-want +got):\n%s", diff)
	}

	refused := map[string]string{
		"unknown key":            "name: a\ndescription: b\nlicense: c\nmetadata:\n  application-version: v\n",
		"unknown metadata key":   "name: a\ndescription: b\nmetadata:\n  application-version: v\n  author: x\n",
		"duplicate key":          "name: a\nname: b\ndescription: b\nmetadata:\n  application-version: v\n",
		"missing name":           "description: b\nmetadata:\n  application-version: v\n",
		"missing description":    "name: a\nmetadata:\n  application-version: v\n",
		"missing version":        "name: a\ndescription: b\nmetadata:\n",
		"stray indentation":      "name: a\n  description: b\nmetadata:\n  application-version: v\n",
		"deep indentation":       "name: a\ndescription: b\nmetadata:\n    application-version: v\n",
		"colon space in plain":   "name: a\ndescription: см: ниже\nmetadata:\n  application-version: v\n",
		"comment in plain":       "name: a\ndescription: b #c\nmetadata:\n  application-version: v\n",
		"indicator start":        "name: a\ndescription: >\nmetadata:\n  application-version: v\n",
		"single quotes":          "name: a\ndescription: 'b'\nmetadata:\n  application-version: v\n",
		"unclosed double quote":  "name: a\ndescription: \"b\nmetadata:\n  application-version: v\n",
		"escape in double quote": "name: a\ndescription: \"b\\n\"\nmetadata:\n  application-version: v\n",
		"no space after colon":   "name:a\ndescription: b\nmetadata:\n  application-version: v\n",
		"empty name value":       "name:\ndescription: b\nmetadata:\n  application-version: v\n",
		"trailing space":         "name: a \ndescription: b\nmetadata:\n  application-version: v\n",
		"tab":                    "name: a\tb\ndescription: b\nmetadata:\n  application-version: v\n",
		"list item":              "name: a\ndescription: b\n- c\nmetadata:\n  application-version: v\n",
	}
	for name, text := range refused {
		t.Run(name, func(t *testing.T) {
			if got, err := parseFrontmatter(text); err == nil {
				t.Fatalf("parseFrontmatter(%q) = %+v, want an error", text, got)
			}
		})
	}
}

// The FR-051 sentences the playbooks must carry verbatim.
const (
	// visibilityRule tells Claude where GM secrets belong. Every SKILL.md
	// carries it.
	visibilityRule = "Всё содержимое сессии видно в браузерах игроков, поэтому секреты ведущего пиши только в заметки карточки ведущего"
	// playerCharacterRule is validation item 6 of contracts/playbooks.md.
	playerCharacterRule = "Никогда не пиши реплики, мысли, чувства, решения или действия персонажей игроков"
)

var (
	// fencedBlockPattern matches a fenced code block, whose text is code
	// rather than prose.
	fencedBlockPattern = regexp.MustCompile("(?ms)^```.*?^```[ \t]*$")
	// inlineCodePattern matches an inline code span.
	inlineCodePattern = regexp.MustCompile("`[^`\n]+`")
	// snakeCasePattern matches a snake_case word, the form of every tool name.
	snakeCasePattern = regexp.MustCompile(`[a-z][a-z0-9]*(?:_[a-z0-9]+)+`)
)

// catalogueTools returns the names of the 20 catalogue tools and the verbs
// they start with, such as "get" and "apply".
func catalogueTools() (names, verbs map[string]bool) {
	names, verbs = make(map[string]bool), make(map[string]bool)
	for _, tool := range agent.Catalogue() {
		names[tool.Name] = true
		verb, _, _ := strings.Cut(tool.Name, "_")
		verbs[verb] = true
	}
	return names, verbs
}

// toolLikeNames returns the snake_case words in the inline code spans of
// content that start with a catalogue verb, such as `get_situation` or a
// misspelled `get_situations`. Identifiers like `t_demo1` do not start with
// a verb and are left alone.
func toolLikeNames(content string, verbs map[string]bool) []string {
	var found []string
	prose := fencedBlockPattern.ReplaceAllString(content, "")
	for _, span := range inlineCodePattern.FindAllString(prose, -1) {
		for _, word := range snakeCasePattern.FindAllString(span, -1) {
			verb, _, _ := strings.Cut(word, "_")
			if verbs[verb] {
				found = append(found, word)
			}
		}
	}
	return found
}

// Validation item 4 of contracts/playbooks.md (FR-050): the playbooks name
// only tools the catalogue offers.
func TestPlaybooksNameOnlyCatalogueTools(t *testing.T) {
	names, verbs := catalogueTools()
	snapshot := takeSnapshot(t, mustNew(t, testVersion))
	named := 0
	for uri, content := range snapshot.Content {
		for _, word := range toolLikeNames(content, verbs) {
			named++
			if !names[word] {
				t.Errorf("%s names `%s`, which is not a catalogue tool", uri, word)
			}
		}
	}
	if named == 0 {
		t.Error("the playbooks name no tool in backticks")
	}
}

func TestToolLikeNames(t *testing.T) {
	_, verbs := catalogueTools()
	content := "Вызови `get_status`, потом `get_situations` и `create_terminal`.\n" +
		"ID `t_demo1`, поле `basedOnAuthoringRevision`, путь `effects.onApprove`.\n" +
		"```json tool=get_status expect=ok\n{\"note\": \"`open_files`\"}\n```\n" +
		"Ещё `perform_live_action` с `decidePlayerRequest`.\n"
	want := []string{"get_status", "get_situations", "create_terminal", "perform_live_action"}
	if diff := cmp.Diff(want, toolLikeNames(content, verbs)); diff != "" {
		t.Errorf("toolLikeNames() mismatch (-want +got):\n%s", diff)
	}
}

// FR-051: every playbook says that session content reaches the players'
// browsers, so GM secrets go only into the run card notes.
func TestPlaybooksSaySessionContentReachesThePlayers(t *testing.T) {
	m := mustNew(t, testVersion)
	for _, skill := range m.Skills() {
		content, _ := m.Lookup(skill.URI)
		if !strings.Contains(content, visibilityRule) {
			t.Errorf("%s lacks the FR-051 sentence %q", skill.URI, visibilityRule)
		}
	}
}

// Validation item 6 of contracts/playbooks.md (FR-051).
func TestRunLiveGameForbidsWritingForPlayerCharacters(t *testing.T) {
	m := mustNew(t, testVersion)
	content, ok := m.Lookup("skill://run-live-game/SKILL.md")
	if !ok {
		t.Fatal("run-live-game has no SKILL.md")
	}
	if !strings.Contains(content, playerCharacterRule) {
		t.Errorf("run-live-game SKILL.md lacks the FR-051 rule %q", playerCharacterRule)
	}
}
