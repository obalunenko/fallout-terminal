package mcp

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

// agentDescriptorSet is fallout.terminal.agent.v1 and its imports as a
// FileDescriptorSet with source info, written by scripts/proto-generate.sh.
// protoc-gen-go strips source info from the descriptors it compiles into Go,
// so the leading proto comments that become schema descriptions are read from
// here. scripts/proto-check.sh fails when the file is stale.
//
//go:embed agent_descriptors.binpb
var agentDescriptorSet []byte

// agentComments indexes agentDescriptorSet once, on first use.
var agentComments = sync.OnceValues(func() (commentIndex, error) {
	var set descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(agentDescriptorSet, &set); err != nil {
		return commentIndex{}, fmt.Errorf("decode agent descriptor set: %w", err)
	}
	files, err := protodesc.NewFiles(&set)
	if err != nil {
		return commentIndex{}, fmt.Errorf("resolve agent descriptor set: %w", err)
	}
	return commentIndex{files: files}, nil
})

// commentIndex finds the leading comment of a descriptor by its full name in
// a descriptor registry that kept source info.
type commentIndex struct {
	files *protoregistry.Files
}

// leading returns the cleaned leading comment of the element named like d, or
// "" when the index does not know it.
func (c commentIndex) leading(d protoreflect.Descriptor) string {
	if c.files == nil {
		return ""
	}
	found, err := c.files.FindDescriptorByName(d.FullName())
	if err != nil {
		return ""
	}
	return cleanComment(found.ParentFile().SourceLocations().ByDescriptor(found).LeadingComments)
}

// cleanComment turns a proto comment into description text: soft-wrapped
// comment lines join into one paragraph, and blank lines separate paragraphs.
func cleanComment(raw string) string {
	var paragraphs, lines []string
	flush := func() {
		if len(lines) > 0 {
			paragraphs = append(paragraphs, strings.Join(lines, " "))
			lines = nil
		}
	}
	for line := range strings.SplitSeq(raw, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			flush()
			continue
		}
		lines = append(lines, line)
	}
	flush()
	return strings.Join(paragraphs, "\n\n")
}

// MessageSchema derives the JSON Schema 2020-12 document that describes the
// ProtoJSON form of md, for a tool's inputSchema or outputSchema (research
// R6):
//
//   - the root is a plain "type": "object" with no combinators, as Claude Code
//     requires, and omits "$schema" because MCP defaults to 2020-12;
//   - properties use the lowerCamelCase ProtoJSON names, in declaration order,
//     and every object refuses additional properties, as ProtoJSON decoding
//     refuses unknown fields;
//   - enums are string enum lists without *_UNSPECIFIED;
//   - oneof members are separate optional properties, and the object
//     description says «Ровно одно из» them;
//   - 64-bit integers are decimal strings;
//   - every other message and enum is a "$defs" entry named by its full name
//     and referenced with "$ref", which also expresses recursion;
//   - leading proto comments become descriptions.
//
// The output is deterministic. Well-known types are refused, because their
// ProtoJSON forms are special and no agent message uses them.
func MessageSchema(md protoreflect.MessageDescriptor) (json.RawMessage, error) {
	comments, err := agentComments()
	if err != nil {
		return nil, err
	}
	return deriveSchema(md, comments)
}

func deriveSchema(md protoreflect.MessageDescriptor, comments commentIndex) (json.RawMessage, error) {
	b := schemaBuilder{comments: comments, root: md.FullName(), defs: make(map[string]*schema)}
	root, err := b.messageSchema(md)
	if err != nil {
		return nil, fmt.Errorf("derive schema of %s: %w", md.FullName(), err)
	}
	root.Defs = b.defs
	var buf bytes.Buffer
	if err := encodeJSON(&buf, root); err != nil {
		return nil, fmt.Errorf("encode schema of %s: %w", md.FullName(), err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// schema is one JSON Schema node. The field order fixes the key order of the
// encoded JSON.
type schema struct {
	Ref             string     `json:"$ref,omitempty"`
	Type            string     `json:"type,omitempty"`
	Description     string     `json:"description,omitempty"`
	Enum            []string   `json:"enum,omitempty"`
	Pattern         string     `json:"pattern,omitempty"`
	Minimum         *int       `json:"minimum,omitempty"`
	ContentEncoding string     `json:"contentEncoding,omitempty"`
	Items           *schema    `json:"items,omitempty"`
	Properties      properties `json:"properties,omitempty"`
	PropertyNames   *schema    `json:"propertyNames,omitempty"`
	// AdditionalProperties is false for messages and the value schema for maps.
	AdditionalProperties any                `json:"additionalProperties,omitempty"`
	Defs                 map[string]*schema `json:"$defs,omitempty"`
}

// properties encodes as a JSON object that keeps the field declaration order.
type properties []property

type property struct {
	name   string
	schema *schema
}

func (ps properties) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, p := range ps {
		if i > 0 {
			buf.WriteByte(',')
		}
		if err := encodeJSON(&buf, p.name); err != nil {
			return nil, err
		}
		buf.WriteByte(':')
		if err := encodeJSON(&buf, p.schema); err != nil {
			return nil, err
		}
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// encodeJSON appends the JSON of v and a newline to buf. It leaves <, >, and &
// unescaped so descriptions stay readable.
func encodeJSON(buf *bytes.Buffer, v any) error {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

const (
	signedIntegerPattern   = `^-?[0-9]+$`
	unsignedIntegerPattern = `^[0-9]+$`
)

type schemaBuilder struct {
	comments commentIndex
	// root is the message whose schema is the document itself; a reference to
	// it is "#".
	root protoreflect.FullName
	defs map[string]*schema
}

// messageSchema returns the object schema of md's fields.
func (b *schemaBuilder) messageSchema(md protoreflect.MessageDescriptor) (*schema, error) {
	if md.ParentFile().Package() == "google.protobuf" {
		return nil, fmt.Errorf("well-known type %s has a special ProtoJSON form and is not supported", md.FullName())
	}
	s := &schema{Type: "object", AdditionalProperties: false}
	fields := md.Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		field, err := b.fieldSchema(fd)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", fd.Name(), err)
		}
		s.Properties = append(s.Properties, property{name: fd.JSONName(), schema: field})
	}

	paragraphs := []string{b.comments.leading(md)}
	oneofs := md.Oneofs()
	for i := range oneofs.Len() {
		if od := oneofs.Get(i); !od.IsSynthetic() {
			paragraphs = append(paragraphs, b.oneofNote(od))
		}
	}
	s.Description = joinParagraphs(paragraphs...)
	return s, nil
}

// oneofNote describes a oneof as the set of properties of which exactly one
// may be set.
func (b *schemaBuilder) oneofNote(od protoreflect.OneofDescriptor) string {
	members := make([]string, od.Fields().Len())
	for i := range members {
		members[i] = od.Fields().Get(i).JSONName()
	}
	note := "Ровно одно из: " + strings.Join(members, ", ") + "."
	if comment := b.comments.leading(od); comment != "" {
		note += " " + comment
	}
	return note
}

func (b *schemaBuilder) fieldSchema(fd protoreflect.FieldDescriptor) (*schema, error) {
	var (
		s   *schema
		err error
	)
	switch {
	case fd.IsMap():
		var value *schema
		value, err = b.valueSchema(fd.MapValue())
		s = &schema{Type: "object", PropertyNames: mapKeySchema(fd.MapKey()), AdditionalProperties: value}
	case fd.IsList():
		var item *schema
		item, err = b.valueSchema(fd)
		s = &schema{Type: "array", Items: item}
	default:
		s, err = b.valueSchema(fd)
	}
	if err != nil {
		return nil, err
	}
	s.Description = b.comments.leading(fd)
	return s, nil
}

// valueSchema returns a new schema for one value of fd's kind.
func (b *schemaBuilder) valueSchema(fd protoreflect.FieldDescriptor) (*schema, error) {
	switch fd.Kind() {
	case protoreflect.BoolKind:
		return &schema{Type: "boolean"}, nil
	case protoreflect.StringKind:
		return &schema{Type: "string"}, nil
	case protoreflect.BytesKind:
		return &schema{Type: "string", ContentEncoding: "base64"}, nil
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return &schema{Type: "integer"}, nil
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return &schema{Type: "integer", Minimum: new(0)}, nil
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return &schema{Type: "string", Pattern: signedIntegerPattern}, nil
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return &schema{Type: "string", Pattern: unsignedIntegerPattern}, nil
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return &schema{Type: "number"}, nil
	case protoreflect.EnumKind:
		return b.enumRef(fd.Enum())
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return b.messageRef(fd.Message())
	default:
		return nil, fmt.Errorf("unsupported field kind %v", fd.Kind())
	}
}

// mapKeySchema constrains the JSON object keys of a map field, which
// ProtoJSON writes as strings. String keys need no constraint.
func mapKeySchema(fd protoreflect.FieldDescriptor) *schema {
	switch fd.Kind() {
	case protoreflect.StringKind:
		return nil
	case protoreflect.BoolKind:
		return &schema{Enum: []string{"false", "true"}}
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind, protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return &schema{Pattern: unsignedIntegerPattern}
	default:
		return &schema{Pattern: signedIntegerPattern}
	}
}

func (b *schemaBuilder) messageRef(md protoreflect.MessageDescriptor) (*schema, error) {
	if md.FullName() == b.root {
		return &schema{Ref: "#"}, nil
	}
	name := string(md.FullName())
	if _, ok := b.defs[name]; !ok {
		// Register the entry before descending, so a recursive reference
		// finds it instead of recursing forever.
		def := new(schema)
		b.defs[name] = def
		built, err := b.messageSchema(md)
		if err != nil {
			return nil, fmt.Errorf("message %s: %w", name, err)
		}
		*def = *built
	}
	return &schema{Ref: "#/$defs/" + name}, nil
}

func (b *schemaBuilder) enumRef(ed protoreflect.EnumDescriptor) (*schema, error) {
	name := string(ed.FullName())
	if _, ok := b.defs[name]; !ok {
		var names, meanings []string
		values := ed.Values()
		for i := range values.Len() {
			value := values.Get(i)
			if strings.HasSuffix(string(value.Name()), "_UNSPECIFIED") {
				continue
			}
			names = append(names, string(value.Name()))
			if comment := b.comments.leading(value); comment != "" {
				meanings = append(meanings, string(value.Name())+" — "+comment)
			}
		}
		if len(names) == 0 {
			return nil, fmt.Errorf("enum %s has no value besides *_UNSPECIFIED", name)
		}
		b.defs[name] = &schema{
			Type:        "string",
			Description: joinParagraphs(b.comments.leading(ed), strings.Join(meanings, "\n")),
			Enum:        names,
		}
	}
	return &schema{Ref: "#/$defs/" + name}, nil
}

// joinParagraphs joins the non-empty paragraphs with blank lines.
func joinParagraphs(paragraphs ...string) string {
	var kept []string
	for _, p := range paragraphs {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n\n")
}
