package mcp

import (
	"context"
	"strings"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
)

const (
	markdownMIME = "text/markdown"
	skillScheme  = "skill://"
)

// skillEntry is a skills-extension skill entry: the SKILL.md URI, its
// frontmatter verbatim, and every file of the skill with its digest and size.
type skillEntry struct {
	URI         string                 `json:"uri"`
	Frontmatter playbooks.Frontmatter  `json:"frontmatter"`
	Resources   []skillResourceSummary `json:"resources"`
}

type skillResourceSummary struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

type listSkillsResult struct {
	resultBase
	Skills []skillEntry `json:"skills"`
	cacheable
}

type getSkillResult struct {
	resultBase
	Skill skillEntry `json:"skill"`
	cacheable
}

// resource is MCP's Resource for one playbook file.
type resource struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType"`
	Size        int    `json:"size"`
}

type listResourcesResult struct {
	resultBase
	Resources []resource `json:"resources"`
	cacheable
}

type readResourceResult struct {
	resultBase
	Contents []textResourceContents `json:"contents"`
	cacheable
}

type textResourceContents struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType"`
	Text     string `json:"text"`
}

type uriParams struct {
	URI string `json:"uri"`
}

func skillEntryOf(skill playbooks.Skill) skillEntry {
	resources := make([]skillResourceSummary, len(skill.Files))
	for i, file := range skill.Files {
		resources[i] = skillResourceSummary{URI: file.URI, Digest: file.Digest, Size: file.Size}
	}
	return skillEntry{URI: skill.URI, Frontmatter: skill.Frontmatter, Resources: resources}
}

// listSkills runs skills/list: the four playbooks in name order. Like
// skills/get, it serves only clients that declare the skills extension;
// resources/list and resources/read serve every client.
func (h *Handler) listSkills(_ context.Context, req *request) (result, error) {
	if !req.meta.skills {
		return nil, missingExtension(extensionSkills)
	}
	skills := h.playbooks.Skills()
	entries := make([]skillEntry, len(skills))
	for i, skill := range skills {
		entries[i] = skillEntryOf(skill)
	}
	return &listSkillsResult{ResultType: resultComplete, Skills: entries, cacheable: publicCache()}, nil
}

// getSkill runs skills/get for the URI of a playbook's SKILL.md.
func (h *Handler) getSkill(_ context.Context, req *request) (result, error) {
	if !req.meta.skills {
		return nil, missingExtension(extensionSkills)
	}
	var params uriParams
	if err := decodeParams(req, &params); err != nil {
		return nil, err
	}
	skill, ok := h.playbooks.Skill(params.URI)
	if !ok {
		return nil, invalidParams("Invalid params: unknown skill")
	}
	return &getSkillResult{ResultType: resultComplete, Skill: skillEntryOf(skill), cacheable: publicCache()}, nil
}

// listResources runs resources/list: only the playbook files. A SKILL.md is
// named and described by its frontmatter; a reference file by its path.
func (h *Handler) listResources(context.Context, *request) (result, error) {
	// Never nil: MCP requires the resources array even when it is empty.
	resources := []resource{}
	for _, skill := range h.playbooks.Skills() {
		for _, file := range skill.Files {
			r := resource{URI: file.URI, Name: strings.TrimPrefix(file.URI, skillScheme), MIMEType: markdownMIME, Size: file.Size}
			if file.URI == skill.URI {
				r.Name = skill.Frontmatter.Name
				r.Description = skill.Frontmatter.Description
			}
			resources = append(resources, r)
		}
	}
	return &listResourcesResult{ResultType: resultComplete, Resources: resources, cacheable: publicCache()}, nil
}

// readResource runs resources/read for a manifest URI.
func (h *Handler) readResource(_ context.Context, req *request) (result, error) {
	var params uriParams
	if err := decodeParams(req, &params); err != nil {
		return nil, err
	}
	content, ok := h.playbooks.Lookup(params.URI)
	if !ok {
		refusal := invalidParams("Invalid params: unknown resource")
		refusal.Data = map[string]string{"uri": params.URI} // SEP-2164
		return nil, refusal
	}
	return &readResourceResult{
		ResultType: resultComplete,
		Contents:   []textResourceContents{{URI: params.URI, MIMEType: markdownMIME, Text: content}},
		cacheable:  publicCache(),
	}, nil
}
