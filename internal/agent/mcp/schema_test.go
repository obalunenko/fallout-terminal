package mcp

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/descriptorpb"
	_ "google.golang.org/protobuf/types/known/timestamppb"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

var update = flag.Bool("update", false, "rewrite the golden schemas in testdata/schemas")

const goldenSchemaDir = "testdata/schemas"

// catalogue lists each tool's request and result message in the order of
// contracts/agent-tools.md § Catalogue.
var catalogue = []struct {
	tool    string
	request proto.Message
	result  proto.Message
}{
	{"get_status", &agentv1.GetStatusRequest{}, &agentv1.StatusResult{}},
	{"get_session_overview", &agentv1.GetSessionOverviewRequest{}, &agentv1.SessionOverview{}},
	{"get_terminal", &agentv1.GetTerminalRequest{}, &agentv1.TerminalDetail{}},
	{"get_facility", &agentv1.GetFacilityRequest{}, &agentv1.FacilityDetail{}},
	{"preview_terminal", &agentv1.PreviewTerminalRequest{}, &agentv1.PreviewTerminalResult{}},
	{"inspect_dependencies", &agentv1.InspectDependenciesRequest{}, &agentv1.InspectDependenciesResult{}},
	{"get_situation", &agentv1.GetSituationRequest{}, &agentv1.GameSituation{}},
	{"list_player_actions", &agentv1.ListPlayerActionsRequest{}, &agentv1.PlayerActionPage{}},
	{"list_characters", &agentv1.ListCharactersRequest{}, &agentv1.CharacterList{}},
	{"wait_for_game_event", &agentv1.WaitForGameEventRequest{}, &agentv1.GameEventResult{}},
	{"check_session", &agentv1.CheckSessionRequest{}, &agentv1.SessionCheckReport{}},
	{"apply_authoring_changes", &agentv1.ApplyAuthoringChangesRequest{}, &agentv1.AuthoringChangeResult{}},
	{"replace_terminal_groups", &agentv1.ReplaceTerminalGroupsRequest{}, &agentv1.TerminalGroupsResult{}},
	{"open_session", &agentv1.OpenSessionRequest{}, &agentv1.SessionFileResult{}},
	{"create_session", &agentv1.CreateSessionRequest{}, &agentv1.SessionFileResult{}},
	{"open_player_config", &agentv1.OpenPlayerConfigRequest{}, &agentv1.PlayerConfigFileResult{}},
	{"create_player_config", &agentv1.CreatePlayerConfigRequest{}, &agentv1.PlayerConfigFileResult{}},
	{"write_handout_pack", &agentv1.WriteHandoutPackRequest{}, &agentv1.HandoutPackResult{}},
	{"perform_live_action", &agentv1.PerformLiveActionRequest{}, &agentv1.LiveActionResult{}},
	{"change_character", &agentv1.ChangeCharacterRequest{}, &agentv1.ChangeCharacterResult{}},
}

// catalogueMessages returns the distinct request and result descriptors of
// the catalogue, in catalogue order. Two result messages serve two tools each.
func catalogueMessages(t *testing.T) []protoreflect.MessageDescriptor {
	t.Helper()
	if len(catalogue) != 20 {
		t.Fatalf("catalogue has %d tools, want 20", len(catalogue))
	}
	var messages []protoreflect.MessageDescriptor
	seen := make(map[protoreflect.FullName]bool)
	for _, tool := range catalogue {
		for _, m := range []proto.Message{tool.request, tool.result} {
			md := m.ProtoReflect().Descriptor()
			if !seen[md.FullName()] {
				seen[md.FullName()] = true
				messages = append(messages, md)
			}
		}
	}
	return messages
}

func mustMessageSchema(t *testing.T, md protoreflect.MessageDescriptor) json.RawMessage {
	t.Helper()
	got, err := MessageSchema(md)
	if err != nil {
		t.Fatalf("MessageSchema(%s) error = %v", md.FullName(), err)
	}
	return got
}

func TestMessageSchemaGoldens(t *testing.T) {
	messages := catalogueMessages(t)
	if *update {
		if err := os.RemoveAll(goldenSchemaDir); err != nil {
			t.Fatalf("remove goldens: %v", err)
		}
		if err := os.MkdirAll(goldenSchemaDir, 0o755); err != nil {
			t.Fatalf("create golden directory: %v", err)
		}
	}

	var wantFiles []string
	for _, md := range messages {
		name := string(md.Name()) + ".json"
		wantFiles = append(wantFiles, name)
		t.Run(string(md.Name()), func(t *testing.T) {
			checkMessageSchemaGolden(t, md, filepath.Join(goldenSchemaDir, name))
		})
	}

	entries, err := os.ReadDir(goldenSchemaDir)
	if err != nil {
		t.Fatalf("list goldens: %v", err)
	}
	var gotFiles []string
	for _, entry := range entries {
		gotFiles = append(gotFiles, entry.Name())
	}
	slices.Sort(wantFiles)
	if diff := cmp.Diff(wantFiles, gotFiles); diff != "" {
		t.Errorf("golden files mismatch (-want +got):\n%s", diff)
	}
	if len(wantFiles) != 38 {
		t.Errorf("catalogue has %d distinct messages, want 38 (20 requests, 18 results)", len(wantFiles))
	}
}

// checkMessageSchemaGolden compares the indented schema of md with the
// golden file at path, or rewrites that file when -update is set.
func checkMessageSchemaGolden(t *testing.T, md protoreflect.MessageDescriptor, path string) {
	t.Helper()
	var indented bytes.Buffer
	if err := json.Indent(&indented, mustMessageSchema(t, md), "", "  "); err != nil {
		t.Fatalf("indent schema: %v", err)
	}
	indented.WriteByte('\n')
	if *update {
		if err := os.WriteFile(path, indented.Bytes(), 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run go test -update to create it): %v", err)
	}
	if diff := cmp.Diff(string(want), indented.String()); diff != "" {
		t.Errorf("schema of %s differs from %s (-golden +derived); run go test -update after reviewing:\n%s", md.FullName(), path, diff)
	}
}

// TestSchemaCatalogueIsTheAgentCatalogue keeps the goldens tied to the tools
// the server lists: the same 20 tools in the same order, with the same
// request and result messages.
func TestSchemaCatalogueIsTheAgentCatalogue(t *testing.T) {
	type entry struct{ Request, Result protoreflect.FullName }
	var want, got []entry
	for _, tool := range agent.Catalogue() {
		want = append(want, entry{tool.Request.FullName(), tool.Result.FullName()})
	}
	for _, tool := range catalogue {
		got = append(got, entry{
			tool.request.ProtoReflect().Descriptor().FullName(),
			tool.result.ProtoReflect().Descriptor().FullName(),
		})
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("schema test catalogue differs from agent.Catalogue() (-agent +schema test):\n%s", diff)
	}
}

func TestMessageSchemaIsDeterministic(t *testing.T) {
	for _, md := range catalogueMessages(t) {
		first := mustMessageSchema(t, md)
		for range 3 {
			if again := mustMessageSchema(t, md); !bytes.Equal(first, again) {
				t.Fatalf("MessageSchema(%s) differs between calls", md.FullName())
			}
		}
	}
}

// propertyNamePattern is the Anthropic tool input property-name rule.
var propertyNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

// TestMessageSchemaShape checks the structural rules clients rely on, over
// every catalogue schema.
func TestMessageSchemaShape(t *testing.T) {
	for _, md := range catalogueMessages(t) {
		t.Run(string(md.Name()), func(t *testing.T) {
			var root map[string]any
			if err := json.Unmarshal(mustMessageSchema(t, md), &root); err != nil {
				t.Fatalf("schema is not a JSON object: %v", err)
			}
			checkMessageSchemaRoot(t, root)
			checkMessageSchemaRefs(t, root)
		})
	}
}

// checkMessageSchemaRoot checks that root is a plain, described object
// schema, with no combinator, reference, or $schema at the top.
func checkMessageSchemaRoot(t *testing.T, root map[string]any) {
	t.Helper()
	if root["type"] != "object" {
		t.Errorf("root type = %v, want object", root["type"])
	}
	for _, combinator := range []string{"oneOf", "anyOf", "allOf", "not", "$ref", "$schema"} {
		if _, ok := root[combinator]; ok {
			t.Errorf("root has %q, want a plain object root", combinator)
		}
	}
	if description, _ := root["description"].(string); description == "" {
		t.Error("root has no description; the leading proto comment is missing")
	}
}

// checkMessageSchemaRefs checks every schema object nested in root: its
// property names follow the client rules, each $ref resolves to a $defs
// entry, and each $defs entry is referenced.
func checkMessageSchemaRefs(t *testing.T, root map[string]any) {
	t.Helper()
	defs, _ := root["$defs"].(map[string]any)
	referenced := make(map[string]bool)
	walkSchema(root, func(node map[string]any) {
		checkMessageSchemaPropertyNames(t, node)
		ref, ok := node["$ref"].(string)
		if !ok || ref == "#" {
			return
		}
		name, ok := strings.CutPrefix(ref, "#/$defs/")
		if _, exists := defs[name]; !ok || !exists {
			t.Errorf("$ref %q does not resolve to a $defs entry", ref)
		}
		referenced[name] = true
	})
	for name := range defs {
		if !referenced[name] {
			t.Errorf("$defs entry %q is never referenced", name)
		}
	}
}

// checkMessageSchemaPropertyNames checks that the property names of the
// schema object node follow propertyNamePattern and lowerCamelCase.
func checkMessageSchemaPropertyNames(t *testing.T, node map[string]any) {
	t.Helper()
	props, ok := node["properties"].(map[string]any)
	if !ok {
		return
	}
	for name := range props {
		if !propertyNamePattern.MatchString(name) {
			t.Errorf("property name %q breaks %s", name, propertyNamePattern)
		}
		if strings.Contains(name, "_") {
			t.Errorf("property name %q is not lowerCamelCase", name)
		}
	}
}

// walkSchema calls visit for every schema object nested in node.
func walkSchema(node any, visit func(map[string]any)) {
	switch node := node.(type) {
	case map[string]any:
		visit(node)
		for _, child := range node {
			walkSchema(child, visit)
		}
	case []any:
		for _, child := range node {
			walkSchema(child, visit)
		}
	}
}

// TestAgentDescriptorSetMatchesCompiledDescriptors fails when the embedded
// descriptor set and the generated Go code come from different proto sources.
func TestAgentDescriptorSetMatchesCompiledDescriptors(t *testing.T) {
	var set descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(agentDescriptorSet, &set); err != nil {
		t.Fatalf("decode agent descriptor set: %v", err)
	}
	agentFile := agentv1.File_fallout_terminal_agent_v1_agent_proto.Path()
	var paths []string
	for _, file := range set.GetFile() {
		paths = append(paths, file.GetName())
		if file.GetSourceCodeInfo() == nil {
			t.Errorf("%s has no source info", file.GetName())
		}
		compiled, err := protoregistry.GlobalFiles.FindFileByPath(file.GetName())
		if err != nil {
			t.Errorf("%s is not compiled into the binary: %v", file.GetName(), err)
			continue
		}
		embedded := proto.CloneOf(file)
		embedded.SourceCodeInfo = nil
		if diff := cmp.Diff(protodesc.ToFileDescriptorProto(compiled), embedded, protocmp.Transform()); diff != "" {
			t.Errorf("%s in agent_descriptors.binpb differs from the generated Go code; run task proto:generate (-compiled +embedded):\n%s", file.GetName(), diff)
		}
	}
	if !slices.Contains(paths, agentFile) {
		t.Errorf("agent descriptor set files = %v, want %s among them", paths, agentFile)
	}
}

// TestAgentDescriptorSetDescribesEveryAgentElement keeps every agent.v1
// element documented, because its leading comment is what Claude reads.
func TestAgentDescriptorSetDescribesEveryAgentElement(t *testing.T) {
	comments, err := agentComments()
	if err != nil {
		t.Fatalf("index agent comments: %v", err)
	}
	file := agentv1.File_fallout_terminal_agent_v1_agent_proto
	for i := range file.Enums().Len() {
		ed := file.Enums().Get(i)
		checkAgentElementCommented(t, comments, ed)
		for j := range ed.Values().Len() {
			checkAgentElementCommented(t, comments, ed.Values().Get(j))
		}
	}
	for i := range file.Messages().Len() {
		checkAgentMessageCommented(t, comments, file.Messages().Get(i))
	}
}

// checkAgentElementCommented reports d when comments has no leading comment
// for it.
func checkAgentElementCommented(t *testing.T, comments commentIndex, d protoreflect.Descriptor) {
	t.Helper()
	if comments.leading(d) == "" {
		t.Errorf("%s has no leading comment", d.FullName())
	}
}

// checkAgentMessageCommented checks that md, its fields, and its oneofs that
// are not synthetic have leading comments, and that md declares no nested
// types the check would miss.
func checkAgentMessageCommented(t *testing.T, comments commentIndex, md protoreflect.MessageDescriptor) {
	t.Helper()
	checkAgentElementCommented(t, comments, md)
	for j := range md.Fields().Len() {
		checkAgentElementCommented(t, comments, md.Fields().Get(j))
	}
	for j := range md.Oneofs().Len() {
		if od := md.Oneofs().Get(j); !od.IsSynthetic() {
			checkAgentElementCommented(t, comments, od)
		}
	}
	if md.Messages().Len() > 0 || md.Enums().Len() > 0 {
		t.Errorf("%s declares nested types; extend this check to cover them", md.FullName())
	}
}

func TestCleanComment(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{raw: "", want: ""},
		{raw: " Одна строка.\n", want: "Одна строка."},
		{raw: " Первая строка\n продолжается.\n", want: "Первая строка продолжается."},
		{raw: " Абзац один.\n\n Абзац два.\n", want: "Абзац один.\n\nАбзац два."},
		{raw: "\n\n  Отступы  \n\n\n", want: "Отступы"},
	}
	for _, tt := range tests {
		if got := cleanComment(tt.raw); got != tt.want {
			t.Errorf("cleanComment(%q) = %q, want %q", tt.raw, got, tt.want)
		}
	}
}

// ruleFixture exercises every mapping rule on synthetic descriptors that have
// no comments.
const ruleFixture = `
name: "rules.proto"
package: "rules.v1"
syntax: "proto3"
dependency: "google/protobuf/timestamp.proto"
enum_type {
  name: "Color"
  value { name: "COLOR_UNSPECIFIED" number: 0 }
  value { name: "COLOR_RED" number: 1 }
  value { name: "COLOR_GREEN" number: 2 }
}
enum_type {
  name: "Empty"
  value { name: "EMPTY_UNSPECIFIED" number: 0 }
}
message_type {
  name: "Scalars"
  field { name: "flag" number: 1 label: LABEL_OPTIONAL type: TYPE_BOOL json_name: "flag" }
  field { name: "text" number: 2 label: LABEL_OPTIONAL type: TYPE_STRING json_name: "text" }
  field { name: "blob" number: 3 label: LABEL_OPTIONAL type: TYPE_BYTES json_name: "blob" }
  field { name: "i32" number: 4 label: LABEL_OPTIONAL type: TYPE_INT32 json_name: "i32" }
  field { name: "s32" number: 5 label: LABEL_OPTIONAL type: TYPE_SINT32 json_name: "s32" }
  field { name: "sf32" number: 6 label: LABEL_OPTIONAL type: TYPE_SFIXED32 json_name: "sf32" }
  field { name: "u32" number: 7 label: LABEL_OPTIONAL type: TYPE_UINT32 json_name: "u32" }
  field { name: "f32" number: 8 label: LABEL_OPTIONAL type: TYPE_FIXED32 json_name: "f32" }
  field { name: "i64" number: 9 label: LABEL_OPTIONAL type: TYPE_INT64 json_name: "i64" }
  field { name: "s64" number: 10 label: LABEL_OPTIONAL type: TYPE_SINT64 json_name: "s64" }
  field { name: "sf64" number: 11 label: LABEL_OPTIONAL type: TYPE_SFIXED64 json_name: "sf64" }
  field { name: "u64" number: 12 label: LABEL_OPTIONAL type: TYPE_UINT64 json_name: "u64" }
  field { name: "f64" number: 13 label: LABEL_OPTIONAL type: TYPE_FIXED64 json_name: "f64" }
  field { name: "real" number: 14 label: LABEL_OPTIONAL type: TYPE_DOUBLE json_name: "real" }
  field { name: "small_real" number: 15 label: LABEL_OPTIONAL type: TYPE_FLOAT json_name: "smallReal" }
  field { name: "color" number: 16 label: LABEL_OPTIONAL type: TYPE_ENUM type_name: ".rules.v1.Color" json_name: "color" }
}
message_type {
  name: "Shapes"
  field { name: "tags" number: 1 label: LABEL_REPEATED type: TYPE_STRING json_name: "tags" }
  field { name: "colors" number: 2 label: LABEL_REPEATED type: TYPE_ENUM type_name: ".rules.v1.Color" json_name: "colors" }
  field { name: "by_name" number: 3 label: LABEL_REPEATED type: TYPE_MESSAGE type_name: ".rules.v1.Shapes.ByNameEntry" json_name: "byName" }
  field { name: "by_number" number: 4 label: LABEL_REPEATED type: TYPE_MESSAGE type_name: ".rules.v1.Shapes.ByNumberEntry" json_name: "byNumber" }
  field { name: "by_unsigned" number: 5 label: LABEL_REPEATED type: TYPE_MESSAGE type_name: ".rules.v1.Shapes.ByUnsignedEntry" json_name: "byUnsigned" }
  field { name: "by_flag" number: 6 label: LABEL_REPEATED type: TYPE_MESSAGE type_name: ".rules.v1.Shapes.ByFlagEntry" json_name: "byFlag" }
  field { name: "maybe" number: 7 label: LABEL_OPTIONAL type: TYPE_STRING json_name: "maybe" oneof_index: 1 proto3_optional: true }
  field { name: "left" number: 8 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".rules.v1.Node" json_name: "left" oneof_index: 0 }
  field { name: "right_side" number: 9 label: LABEL_OPTIONAL type: TYPE_STRING json_name: "rightSide" oneof_index: 0 }
  field { name: "self" number: 10 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".rules.v1.Shapes" json_name: "self" }
  field { name: "custom" number: 11 label: LABEL_OPTIONAL type: TYPE_STRING json_name: "renamed" }
  nested_type {
    name: "ByNameEntry"
    field { name: "key" number: 1 label: LABEL_OPTIONAL type: TYPE_STRING json_name: "key" }
    field { name: "value" number: 2 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".rules.v1.Node" json_name: "value" }
    options { map_entry: true }
  }
  nested_type {
    name: "ByNumberEntry"
    field { name: "key" number: 1 label: LABEL_OPTIONAL type: TYPE_INT64 json_name: "key" }
    field { name: "value" number: 2 label: LABEL_OPTIONAL type: TYPE_UINT64 json_name: "value" }
    options { map_entry: true }
  }
  nested_type {
    name: "ByUnsignedEntry"
    field { name: "key" number: 1 label: LABEL_OPTIONAL type: TYPE_UINT32 json_name: "key" }
    field { name: "value" number: 2 label: LABEL_OPTIONAL type: TYPE_ENUM type_name: ".rules.v1.Color" json_name: "value" }
    options { map_entry: true }
  }
  nested_type {
    name: "ByFlagEntry"
    field { name: "key" number: 1 label: LABEL_OPTIONAL type: TYPE_BOOL json_name: "key" }
    field { name: "value" number: 2 label: LABEL_OPTIONAL type: TYPE_BOOL json_name: "value" }
    options { map_entry: true }
  }
  oneof_decl { name: "side" }
  oneof_decl { name: "_maybe" }
}
message_type {
  name: "Node"
  field { name: "children" number: 1 label: LABEL_REPEATED type: TYPE_MESSAGE type_name: ".rules.v1.Node" json_name: "children" }
  field { name: "owner" number: 2 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".rules.v1.Shapes" json_name: "owner" }
}
message_type {
  name: "WithTimestamp"
  field { name: "at" number: 1 label: LABEL_OPTIONAL type: TYPE_MESSAGE type_name: ".google.protobuf.Timestamp" json_name: "at" }
}
message_type {
  name: "WithEmptyEnum"
  field { name: "e" number: 1 label: LABEL_OPTIONAL type: TYPE_ENUM type_name: ".rules.v1.Empty" json_name: "e" }
}
`

func ruleFile(t *testing.T) protoreflect.FileDescriptor {
	t.Helper()
	var fdp descriptorpb.FileDescriptorProto
	if err := prototext.Unmarshal([]byte(ruleFixture), &fdp); err != nil {
		t.Fatalf("parse rule fixture: %v", err)
	}
	file, err := protodesc.NewFile(&fdp, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatalf("build rule fixture: %v", err)
	}
	return file
}

func TestMessageSchemaRules(t *testing.T) {
	file := ruleFile(t)
	tests := []struct {
		message string
		want    string
	}{
		{
			message: "Scalars",
			want: `{
				"type": "object",
				"properties": {
					"flag": {"type": "boolean"},
					"text": {"type": "string"},
					"blob": {"type": "string", "contentEncoding": "base64"},
					"i32": {"type": "integer"},
					"s32": {"type": "integer"},
					"sf32": {"type": "integer"},
					"u32": {"type": "integer", "minimum": 0},
					"f32": {"type": "integer", "minimum": 0},
					"i64": {"type": "string", "pattern": "^-?[0-9]+$"},
					"s64": {"type": "string", "pattern": "^-?[0-9]+$"},
					"sf64": {"type": "string", "pattern": "^-?[0-9]+$"},
					"u64": {"type": "string", "pattern": "^[0-9]+$"},
					"f64": {"type": "string", "pattern": "^[0-9]+$"},
					"real": {"type": "number"},
					"smallReal": {"type": "number"},
					"color": {"$ref": "#/$defs/rules.v1.Color"}
				},
				"additionalProperties": false,
				"$defs": {
					"rules.v1.Color": {"type": "string", "enum": ["COLOR_RED", "COLOR_GREEN"]}
				}
			}`,
		},
		{
			message: "Shapes",
			want: `{
				"type": "object",
				"description": "Ровно одно из: left, rightSide.",
				"properties": {
					"tags": {"type": "array", "items": {"type": "string"}},
					"colors": {"type": "array", "items": {"$ref": "#/$defs/rules.v1.Color"}},
					"byName": {"type": "object", "additionalProperties": {"$ref": "#/$defs/rules.v1.Node"}},
					"byNumber": {
						"type": "object",
						"propertyNames": {"pattern": "^-?[0-9]+$"},
						"additionalProperties": {"type": "string", "pattern": "^[0-9]+$"}
					},
					"byUnsigned": {
						"type": "object",
						"propertyNames": {"pattern": "^[0-9]+$"},
						"additionalProperties": {"$ref": "#/$defs/rules.v1.Color"}
					},
					"byFlag": {
						"type": "object",
						"propertyNames": {"enum": ["false", "true"]},
						"additionalProperties": {"type": "boolean"}
					},
					"maybe": {"type": "string"},
					"left": {"$ref": "#/$defs/rules.v1.Node"},
					"rightSide": {"type": "string"},
					"self": {"$ref": "#"},
					"renamed": {"type": "string"}
				},
				"additionalProperties": false,
				"$defs": {
					"rules.v1.Color": {"type": "string", "enum": ["COLOR_RED", "COLOR_GREEN"]},
					"rules.v1.Node": {
						"type": "object",
						"properties": {
							"children": {"type": "array", "items": {"$ref": "#/$defs/rules.v1.Node"}},
							"owner": {"$ref": "#"}
						},
						"additionalProperties": false
					}
				}
			}`,
		},
		{
			message: "Node",
			want: `{
				"type": "object",
				"properties": {
					"children": {"type": "array", "items": {"$ref": "#"}},
					"owner": {"$ref": "#/$defs/rules.v1.Shapes"}
				},
				"additionalProperties": false,
				"$defs": {
					"rules.v1.Color": {"type": "string", "enum": ["COLOR_RED", "COLOR_GREEN"]},
					"rules.v1.Shapes": {
						"type": "object",
						"description": "Ровно одно из: left, rightSide.",
						"properties": {
							"tags": {"type": "array", "items": {"type": "string"}},
							"colors": {"type": "array", "items": {"$ref": "#/$defs/rules.v1.Color"}},
							"byName": {"type": "object", "additionalProperties": {"$ref": "#"}},
							"byNumber": {
								"type": "object",
								"propertyNames": {"pattern": "^-?[0-9]+$"},
								"additionalProperties": {"type": "string", "pattern": "^[0-9]+$"}
							},
							"byUnsigned": {
								"type": "object",
								"propertyNames": {"pattern": "^[0-9]+$"},
								"additionalProperties": {"$ref": "#/$defs/rules.v1.Color"}
							},
							"byFlag": {
								"type": "object",
								"propertyNames": {"enum": ["false", "true"]},
								"additionalProperties": {"type": "boolean"}
							},
							"maybe": {"type": "string"},
							"left": {"$ref": "#"},
							"rightSide": {"type": "string"},
							"self": {"$ref": "#/$defs/rules.v1.Shapes"},
							"renamed": {"type": "string"}
						},
						"additionalProperties": false
					}
				}
			}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.message, func(t *testing.T) {
			md := file.Messages().ByName(protoreflect.Name(tt.message))
			got, err := deriveSchema(md, commentIndex{})
			if err != nil {
				t.Fatalf("deriveSchema(%s) error = %v", tt.message, err)
			}
			var gotValue, wantValue any
			if err := json.Unmarshal(got, &gotValue); err != nil {
				t.Fatalf("derived schema is not JSON: %v", err)
			}
			if err := json.Unmarshal([]byte(tt.want), &wantValue); err != nil {
				t.Fatalf("expected schema is not JSON: %v", err)
			}
			if diff := cmp.Diff(wantValue, gotValue); diff != "" {
				t.Errorf("deriveSchema(%s) mismatch (-want +got):\n%s", tt.message, diff)
			}
		})
	}
}

func TestMessageSchemaRefusals(t *testing.T) {
	file := ruleFile(t)
	for _, message := range []string{"WithTimestamp", "WithEmptyEnum"} {
		t.Run(message, func(t *testing.T) {
			md := file.Messages().ByName(protoreflect.Name(message))
			if got, err := deriveSchema(md, commentIndex{}); err == nil {
				t.Fatalf("deriveSchema(%s) = %s, want an error", message, got)
			}
		})
	}
}

func TestMessageSchemaKeepsDeclarationOrderAndReadableText(t *testing.T) {
	got := string(mustMessageSchema(t, (&agentv1.Revisions{}).ProtoReflect().Descriptor()))
	order := []string{`"sessionRevision"`, `"authoringRevision"`, `"facilityRevision"`, `"coordinationRevision"`, `"broadcastId"`, `"rosterDigest"`}
	last := -1
	for _, name := range order {
		i := strings.Index(got, name)
		if i <= last {
			t.Fatalf("property %s is out of declaration order in %s", name, got)
		}
		last = i
	}
	if strings.Contains(got, `<`) || strings.Contains(got, `>`) || strings.Contains(got, `&`) {
		t.Errorf("schema HTML-escapes its text: %s", got)
	}
}
