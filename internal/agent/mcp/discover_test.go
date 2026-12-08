package mcp

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
)

func TestDiscover(t *testing.T) {
	h := newHarness(t)
	res := h.call(t, "server/discover", nil, capsNone).result(t)

	delete(res, "instructions")
	want := map[string]any{
		"resultType":        "complete",
		"supportedVersions": []any{ProtocolVersion},
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": true},
			"resources": map[string]any{},
			"extensions": map[string]any{
				extensionSkills: map[string]any{},
				extensionTasks:  map[string]any{},
			},
		},
		"ttlMs":      float64(3600000),
		"cacheScope": "public",
		"_meta": map[string]any{
			metaServerInfo: map[string]any{"name": "fallout-terminal", "version": harnessVersion},
		},
	}
	if diff := cmp.Diff(want, res); diff != "" {
		t.Errorf("server/discover result (-want +got):\n%s", diff)
	}
}

func TestDiscoverInstructions(t *testing.T) {
	h := newHarness(t)
	text, ok := h.call(t, "server/discover", nil, capsNone).result(t)["instructions"].(string)
	if !ok {
		t.Fatal("instructions is not a string")
	}
	if n := utf8.RuneCountInString(text); n > 3000 {
		t.Errorf("instructions are %d characters, want at most 3000", n)
	}
	if !strings.ContainsFunc(text, func(r rune) bool { return unicode.Is(unicode.Cyrillic, r) }) {
		t.Error("instructions are not Russian")
	}
	for _, skill := range h.manifest.Skills() {
		if !strings.Contains(text, skill.Name) {
			t.Errorf("instructions do not name playbook %q", skill.Name)
		}
	}
	if !strings.Contains(text, "Подтверждение") {
		t.Error("instructions do not state the confirmation rule")
	}
	// T124: an unknown task handle sends Claude back to the current state.
	if !slices.ContainsFunc(strings.Split(text, "\n"), func(line string) bool {
		return strings.Contains(line, "taskId") && strings.Contains(line, "неизвест") &&
			strings.Contains(line, "get_situation") && strings.Contains(line, "get_status")
	}) {
		t.Error("instructions do not tell Claude to read the state again when a taskId is unknown")
	}

	catalogue := make(map[string]bool)
	for _, tool := range agent.Catalogue() {
		catalogue[tool.Name] = true
		if !strings.Contains(text, tool.Name) {
			t.Errorf("instructions do not place tool %q in an area", tool.Name)
		}
	}
	for _, name := range regexp.MustCompile(`\b[a-z]+(?:_[a-z]+)+\b`).FindAllString(text, -1) {
		if !catalogue[name] {
			t.Errorf("instructions name %q, which is not a catalogue tool", name)
		}
	}
}
