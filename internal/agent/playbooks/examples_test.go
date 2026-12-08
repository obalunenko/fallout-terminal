package playbooks

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// The playbook example format of validation item 5 of contracts/playbooks.md.
// Every ```json fence is an example: its info string names the tool and the
// expected outcome, «ok» or an AgentErrorCode without its prefix, such as
// «REJECTED». Values in double braces are placeholders that Claude, and the
// example-execution test, fill from live state.
var (
	exampleFencePattern = regexp.MustCompile("^```json tool=([a-z_]+) expect=([A-Z_]+|ok)$")
	placeholderPattern  = regexp.MustCompile(`\{\{([A-Za-z]+)\}\}`)
)

// placeholderSamples are stand-ins for the placeholders the playbooks
// define. They have each placeholder's JSON type, so a block with them in
// place parses as its tool's request.
var placeholderSamples = map[string]string{
	"dir":               "/campaign",
	"authoringRevision": "1",
	"sessionRevision":   "1",
	"facilityRevision":  "1",
	"document":          "1",
	"lastSequence":      "1",
	"broadcastId":       "broadcast-1",
	"requestId":         "request-1",
}

type example struct {
	location  string
	tool      string
	expect    string
	arguments string
}

// examplesOf returns the examples of one playbook file. A ```json fence
// without a valid info string or without its closing fence is an error.
func examplesOf(uri, content string) ([]example, error) {
	var (
		examples []example
		open     *example
		body     strings.Builder
	)
	for number, line := range strings.Split(content, "\n") {
		location := fmt.Sprintf("%s:%d", uri, number+1)
		switch {
		case open != nil && line == "```":
			open.arguments = body.String()
			examples = append(examples, *open)
			open = nil
		case open != nil:
			body.WriteString(line + "\n")
		case strings.HasPrefix(line, "```json"):
			match := exampleFencePattern.FindStringSubmatch(line)
			if match == nil {
				return nil, fmt.Errorf("%s: a json fence must read ```json tool=<tool> expect=<ok|CODE>, got %q", location, line)
			}
			open = &example{location: location, tool: match[1], expect: match[2]}
			body.Reset()
		}
	}
	if open != nil {
		return nil, fmt.Errorf("%s: the json fence is never closed", open.location)
	}
	return examples, nil
}

// The part of validation item 5 that needs no running application: every
// example names a catalogue tool, expects «ok» or a real error code, uses
// only the defined placeholders, and parses under strict protojson as that
// tool's request. The root test TestPlaybookExamplesPassTheShippingValidation
// runs each example against the demo session.
func TestPlaybookExamplesParseAsToolRequests(t *testing.T) {
	requests := make(map[string]protoreflect.FullName)
	for _, tool := range agent.Catalogue() {
		requests[tool.Name] = tool.Request.FullName()
	}
	snapshot := takeSnapshot(t, mustNew(t, testVersion))
	total := 0
	for _, skill := range snapshot.Skills {
		count := 0
		for _, file := range skill.Files {
			examples, err := examplesOf(file.URI, snapshot.Content[file.URI])
			if err != nil {
				t.Error(err)
				continue
			}
			for _, example := range examples {
				count++
				checkExample(t, example, requests)
			}
		}
		if count == 0 {
			t.Errorf("playbook %q has no example", skill.Name)
		}
		total += count
	}
	t.Logf("checked %d playbook examples", total)
}

func checkExample(t *testing.T, example example, requests map[string]protoreflect.FullName) {
	t.Helper()
	request, ok := requests[example.tool]
	if !ok {
		t.Errorf("%s: tool %q is not in the catalogue", example.location, example.tool)
		return
	}
	if code, ok := agentv1.AgentErrorCode_value["AGENT_ERROR_CODE_"+example.expect]; example.expect != "ok" &&
		(!ok || code == int32(agentv1.AgentErrorCode_AGENT_ERROR_CODE_UNSPECIFIED)) {
		t.Errorf("%s: expect=%s is neither ok nor an AgentErrorCode", example.location, example.expect)
	}
	arguments := placeholderPattern.ReplaceAllStringFunc(example.arguments, func(placeholder string) string {
		name := placeholderPattern.FindStringSubmatch(placeholder)[1]
		sample, ok := placeholderSamples[name]
		if !ok {
			t.Errorf("%s: unknown placeholder %s", example.location, placeholder)
		}
		return sample
	})
	messageType, err := protoregistry.GlobalTypes.FindMessageByName(request)
	if err != nil {
		t.Fatalf("%s: request type %s: %v", example.location, request, err)
	}
	message := messageType.New().Interface()
	if err := (protojson.UnmarshalOptions{DiscardUnknown: false}).Unmarshal([]byte(arguments), message); err != nil {
		t.Errorf("%s: %s arguments do not parse as %s: %v", example.location, example.tool, request, err)
	}
}

func TestExamplesOf(t *testing.T) {
	content := "# Заголовок\n\n```json tool=get_status expect=ok\n{}\n```\n\n```text\nне пример\n```\n\n" +
		"```json tool=apply_authoring_changes expect=REJECTED\n{\n  \"label\": \"Шаг\"\n}\n```\n"
	got, err := examplesOf("skill://alpha/SKILL.md", content)
	if err != nil {
		t.Fatalf("examplesOf() error = %v", err)
	}
	want := []example{
		{location: "skill://alpha/SKILL.md:3", tool: "get_status", expect: "ok", arguments: "{}\n"},
		{location: "skill://alpha/SKILL.md:11", tool: "apply_authoring_changes", expect: "REJECTED", arguments: "{\n  \"label\": \"Шаг\"\n}\n"},
	}
	if diff := cmp.Diff(want, got, cmp.AllowUnexported(example{})); diff != "" {
		t.Errorf("examplesOf() mismatch (-want +got):\n%s", diff)
	}

	for name, malformed := range map[string]string{
		"plain json fence": "```json\n{}\n```\n",
		"missing expect":   "```json tool=get_status\n{}\n```\n",
		"unknown key":      "```json tool=get_status expect=ok mode=fast\n{}\n```\n",
		"unclosed fence":   "```json tool=get_status expect=ok\n{}\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := examplesOf("skill://alpha/SKILL.md", malformed); err == nil {
				t.Fatal("examplesOf() error = nil, want a refusal")
			}
		})
	}
}
