package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
)

func sha256Digest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// wantSkillEntry is the skills-extension entry of the manifest skill at uri.
func wantSkillEntry(t *testing.T, h *harness, uri string) map[string]any {
	t.Helper()
	skill, ok := h.manifest.Skill(uri)
	if !ok {
		t.Fatalf("manifest has no skill %q", uri)
	}
	var resources []any
	for _, file := range skill.Files {
		resources = append(resources, map[string]any{"uri": file.URI, "digest": file.Digest, "size": float64(file.Size)})
	}
	return map[string]any{
		"uri": skill.URI,
		"frontmatter": map[string]any{
			"name":        skill.Frontmatter.Name,
			"description": skill.Frontmatter.Description,
			"metadata":    map[string]any{"application-version": harnessVersion},
		},
		"resources": resources,
	}
}

func TestListSkills(t *testing.T) {
	h := newHarness(t)
	res := h.call(t, "skills/list", nil, capsSkills).result(t)
	if res["ttlMs"] != float64(3600000) || res["cacheScope"] != "public" || res["resultType"] != "complete" {
		t.Errorf("skills/list caching = %v %v %v, want complete 3600000 public", res["resultType"], res["ttlMs"], res["cacheScope"])
	}

	var want []any
	for _, name := range []string{"build-terminal-pack", "design-facility-scenario", "rehearse-session", "run-live-game"} {
		want = append(want, wantSkillEntry(t, h, "skill://"+name+"/SKILL.md"))
	}
	if diff := cmp.Diff(want, res["skills"]); diff != "" {
		t.Errorf("skills (-want +got):\n%s", diff)
	}

	// Every listed digest and size describes the bytes resources/read serves.
	for _, entry := range res["skills"].([]any) {
		for _, r := range entry.(map[string]any)["resources"].([]any) {
			file := r.(map[string]any)
			uri := file["uri"].(string)
			read := h.call(t, "resources/read", map[string]any{"uri": uri}, capsNone).result(t)
			text := dig(t, read, "contents").([]any)[0].(map[string]any)["text"].(string)
			if sha256Digest(text) != file["digest"] || float64(len(text)) != file["size"] {
				t.Errorf("%s: served content does not match its digest and size", uri)
			}
		}
	}
}

func TestGetSkill(t *testing.T) {
	h := newHarness(t)
	const uri = "skill://run-live-game/SKILL.md"
	res := h.call(t, "skills/get", map[string]any{"uri": uri}, capsSkills).result(t)
	if res["ttlMs"] != float64(3600000) || res["cacheScope"] != "public" {
		t.Errorf("skills/get caching = %v %v, want 3600000 public", res["ttlMs"], res["cacheScope"])
	}
	if diff := cmp.Diff(wantSkillEntry(t, h, uri), res["skill"]); diff != "" {
		t.Errorf("skill (-want +got):\n%s", diff)
	}

	for _, unknown := range []string{"skill://run-live-game", "skill://nope/SKILL.md", "skill://build-terminal-pack/references/examples.md", ""} {
		h.call(t, "skills/get", map[string]any{"uri": unknown}, capsSkills).rpcError(t, http.StatusOK, codeInvalidParams)
	}
}

// TestSkillsRequireTheExtension covers T126 (contracts/mcp-endpoint.md §
// Methods): a client that does not declare the skills extension never
// receives its methods. resources/* are core methods and serve every client.
func TestSkillsRequireTheExtension(t *testing.T) {
	h := newHarness(t)
	const uri = "skill://run-live-game/SKILL.md"
	for method, params := range map[string]map[string]any{"skills/list": nil, "skills/get": {"uri": uri}} {
		for _, caps := range []map[string]any{capsNone, capsTasks, capsElicitation} {
			errObj := h.call(t, method, params, caps).rpcError(t, http.StatusBadRequest, codeMissingCapability)
			want := map[string]any{"requiredCapabilities": map[string]any{"extensions": map[string]any{extensionSkills: map[string]any{}}}}
			if diff := cmp.Diff(want, errObj["data"]); diff != "" {
				t.Errorf("%s data (-want +got):\n%s", method, diff)
			}
		}
		h.call(t, method, params, capsSkills).result(t)
	}
	h.call(t, "resources/list", nil, capsNone).result(t)
	h.call(t, "resources/read", map[string]any{"uri": uri}, capsNone).result(t)
}

func TestListResources(t *testing.T) {
	h := newHarness(t)
	res := h.call(t, "resources/list", nil, capsNone).result(t)
	if res["ttlMs"] != float64(3600000) || res["cacheScope"] != "public" {
		t.Errorf("resources/list caching = %v %v, want 3600000 public", res["ttlMs"], res["cacheScope"])
	}

	var want []any
	for _, skill := range h.manifest.Skills() {
		for _, file := range skill.Files {
			r := map[string]any{"uri": file.URI, "mimeType": "text/markdown", "size": float64(file.Size)}
			if file.URI == skill.URI {
				r["name"] = skill.Name
				r["description"] = skill.Frontmatter.Description
			} else {
				r["name"] = file.URI[len("skill://"):]
			}
			want = append(want, r)
		}
	}
	if diff := cmp.Diff(want, res["resources"]); diff != "" {
		t.Errorf("resources (-want +got):\n%s", diff)
	}
}

// TestListsWithoutPlaybooksAreEmptyArrays covers the MCP schema of the list
// results: with no playbook files, resources/list and skills/list answer an
// empty array, never null.
func TestListsWithoutPlaybooksAreEmptyArrays(t *testing.T) {
	h := &Handler{playbooks: &playbooks.Manifest{}}
	tests := map[string]struct {
		list  func() (result, error)
		field string
	}{
		"resources/list": {list: func() (result, error) { return h.listResources(t.Context(), nil) }, field: "resources"},
		"skills/list": {
			list:  func() (result, error) { return h.listSkills(t.Context(), &request{meta: requestMeta{skills: true}}) },
			field: "skills",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			res, err := tt.list()
			require.NoError(t, err)
			encoded, err := json.Marshal(res)
			require.NoError(t, err)
			var decoded map[string]any
			require.NoError(t, json.Unmarshal(encoded, &decoded))
			assert.Equal(t, []any{}, decoded[tt.field], "%s %s", name, encoded)
		})
	}
}

func TestReadResource(t *testing.T) {
	h := newHarness(t)
	const uri = "skill://rehearse-session/SKILL.md"
	content, ok := h.manifest.Lookup(uri)
	if !ok {
		t.Fatalf("manifest has no %s", uri)
	}
	res := h.call(t, "resources/read", map[string]any{"uri": uri}, capsNone).result(t)
	want := []any{map[string]any{"uri": uri, "mimeType": "text/markdown", "text": content}}
	if diff := cmp.Diff(want, res["contents"]); diff != "" {
		t.Errorf("contents (-want +got):\n%s", diff)
	}

	for _, unknown := range []string{"skill://rehearse-session/missing.md", "file:///etc/passwd", "skill://../SKILL.md"} {
		errObj := h.call(t, "resources/read", map[string]any{"uri": unknown}, capsNone).rpcError(t, http.StatusOK, codeInvalidParams)
		// SEP-2164: the refusal names the requested URI.
		if diff := cmp.Diff(map[string]any{"uri": unknown}, errObj["data"]); diff != "" {
			t.Errorf("error data for %s (-want +got):\n%s", unknown, diff)
		}
	}
}
