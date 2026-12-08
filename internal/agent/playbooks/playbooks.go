package playbooks

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

//go:embed skills
var embedded embed.FS

const (
	skillsRoot    = "skills"
	skillFileName = "SKILL.md"
	referencesDir = "references"
	uriScheme     = "skill://"
	digestPrefix  = "sha256:"

	// versionPlaceholder stands for metadata.application-version in the
	// embedded SKILL.md files. The manifest replaces it with the running
	// application version, so a version change also changes every SKILL.md
	// digest and clients review the playbooks again (FR-052).
	versionPlaceholder = "{{application-version}}"

	frontmatterDelimiter = "---\n"
)

var (
	// skillNamePattern is the skills-extension rule for skill names.
	skillNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	// versionPattern limits application versions to characters that are safe
	// inside a double-quoted YAML scalar, such as "2.0.0-rc.1" or "development".
	versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]*$`)
	// frontmatterKeyPattern limits frontmatter keys to the YAML subset parsed here.
	frontmatterKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// Skill is one playbook, served as a server skill.
type Skill struct {
	// Name is the skill directory name, which equals Frontmatter.Name.
	Name string
	// URI addresses the skill's SKILL.md: skill://<name>/SKILL.md.
	URI string
	// Frontmatter is the parsed SKILL.md frontmatter, including the
	// application version the manifest was built for.
	Frontmatter Frontmatter
	// Files lists SKILL.md first, then the reference files in name order.
	Files []File
}

// Frontmatter is the YAML frontmatter of a SKILL.md file. The parser refuses
// any key it does not know, so every field the file declares is kept.
type Frontmatter struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Metadata    Metadata `json:"metadata"`
}

// Metadata is the metadata mapping of a SKILL.md frontmatter.
type Metadata struct {
	ApplicationVersion string `json:"application-version"`
}

// File is one served file of a skill.
type File struct {
	// URI is skill://<name>/SKILL.md or skill://<name>/references/<file>.md.
	URI string
	// Digest is "sha256:" followed by the lowercase hex SHA-256 of the
	// served content.
	Digest string
	// Size is the length of the served content in bytes.
	Size int
}

// Manifest is the immutable catalogue of the embedded playbooks for one
// application version. It is safe for concurrent use.
type Manifest struct {
	skills     []Skill
	skillByURI map[string]int
	content    map[string]string
}

// New builds the manifest of the embedded playbooks for applicationVersion,
// which fills metadata.application-version in every SKILL.md.
func New(applicationVersion string) (*Manifest, error) {
	skills, err := fs.Sub(embedded, skillsRoot)
	if err != nil {
		return nil, fmt.Errorf("open embedded playbooks: %w", err)
	}
	return build(skills, applicationVersion)
}

// Skills returns the playbooks in name order.
func (m *Manifest) Skills() []Skill {
	skills := make([]Skill, len(m.skills))
	for i, skill := range m.skills {
		skill.Files = slices.Clone(skill.Files)
		skills[i] = skill
	}
	return skills
}

// Skill returns the playbook whose SKILL.md has the given URI.
func (m *Manifest) Skill(uri string) (Skill, bool) {
	i, ok := m.skillByURI[uri]
	if !ok {
		return Skill{}, false
	}
	skill := m.skills[i]
	skill.Files = slices.Clone(skill.Files)
	return skill, true
}

// Lookup returns the served content of the playbook file with the given URI.
// Its SHA-256 and length match the file's manifest entry.
func (m *Manifest) Lookup(uri string) (string, bool) {
	content, ok := m.content[uri]
	return content, ok
}

// build reads one directory per skill from fsys.
func build(fsys fs.FS, applicationVersion string) (*Manifest, error) {
	if !versionPattern.MatchString(applicationVersion) {
		return nil, fmt.Errorf("application version %q is not a plain version identifier", applicationVersion)
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("list playbooks: %w", err)
	}
	m := &Manifest{
		skillByURI: make(map[string]int),
		content:    make(map[string]string),
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			return nil, fmt.Errorf("unexpected file %q outside a playbook directory", entry.Name())
		}
		if err := m.addSkill(fsys, entry.Name(), applicationVersion); err != nil {
			return nil, fmt.Errorf("playbook %q: %w", entry.Name(), err)
		}
	}
	if len(m.skills) == 0 {
		return nil, errors.New("no playbooks embedded")
	}
	return m, nil
}

func (m *Manifest) addSkill(fsys fs.FS, name, applicationVersion string) error {
	if !skillNamePattern.MatchString(name) || len(name) > 64 {
		return errors.New("directory name is not a valid skill name")
	}
	raw, err := fs.ReadFile(fsys, path.Join(name, skillFileName))
	if err != nil {
		return fmt.Errorf("read %s: %w", skillFileName, err)
	}
	content, frontmatter, err := renderSkillFile(string(raw), applicationVersion)
	if err != nil {
		return fmt.Errorf("%s: %w", skillFileName, err)
	}
	if frontmatter.Name != name {
		return fmt.Errorf("frontmatter name %q differs from the directory name", frontmatter.Name)
	}

	skill := Skill{
		Name:        name,
		URI:         uriScheme + name + "/" + skillFileName,
		Frontmatter: frontmatter,
	}
	m.addFile(&skill, skill.URI, content)

	// WalkDir visits entries in lexical order, so references are sorted.
	err = fs.WalkDir(fsys, name, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative := strings.TrimPrefix(p, name+"/")
		switch {
		case p == name, relative == skillFileName, d.IsDir() && relative == referencesDir:
			return nil
		case d.IsDir(), path.Dir(relative) != referencesDir, path.Ext(relative) != ".md":
			return fmt.Errorf("unexpected entry %q: a playbook holds only %s and %s/*.md", relative, skillFileName, referencesDir)
		}
		reference, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		m.addFile(&skill, uriScheme+name+"/"+relative, string(reference))
		return nil
	})
	if err != nil {
		return err
	}

	m.skillByURI[skill.URI] = len(m.skills)
	m.skills = append(m.skills, skill)
	return nil
}

func (m *Manifest) addFile(skill *Skill, uri, content string) {
	sum := sha256.Sum256([]byte(content))
	skill.Files = append(skill.Files, File{
		URI:    uri,
		Digest: digestPrefix + hex.EncodeToString(sum[:]),
		Size:   len(content),
	})
	m.content[uri] = content
}

// renderSkillFile fills the application version into the frontmatter of a
// SKILL.md file and returns the served content and its parsed frontmatter.
// The version is substituted only inside the frontmatter, never in the body.
func renderSkillFile(raw, applicationVersion string) (string, Frontmatter, error) {
	rest, ok := strings.CutPrefix(raw, frontmatterDelimiter)
	if !ok {
		return "", Frontmatter{}, errors.New("missing frontmatter")
	}
	frontmatter, body, ok := strings.Cut(rest, "\n"+frontmatterDelimiter)
	if !ok {
		return "", Frontmatter{}, errors.New("unterminated frontmatter")
	}
	if strings.Count(frontmatter, versionPlaceholder) != 1 {
		return "", Frontmatter{}, fmt.Errorf("frontmatter must contain %s exactly once", versionPlaceholder)
	}
	frontmatter = strings.Replace(frontmatter, versionPlaceholder, applicationVersion, 1)
	parsed, err := parseFrontmatter(frontmatter)
	if err != nil {
		return "", Frontmatter{}, err
	}
	if parsed.Metadata.ApplicationVersion != applicationVersion {
		return "", Frontmatter{}, fmt.Errorf("%s must be the value of metadata.application-version", versionPlaceholder)
	}
	return frontmatterDelimiter + frontmatter + "\n" + frontmatterDelimiter + body, parsed, nil
}

// parseFrontmatter parses the small YAML subset SKILL.md frontmatter uses:
// top-level "key: scalar" entries and the "metadata" mapping indented by two
// spaces. Scalars are plain, or double-quoted without escapes, and are
// limited to forms that every YAML parser reads as the same string.
func parseFrontmatter(text string) (Frontmatter, error) {
	var (
		frontmatter Frontmatter
		inMetadata  bool
		seen        = make(map[string]bool)
	)
	for i, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		qualified, value, err := parseQualifiedFrontmatterEntry(line, inMetadata)
		if err != nil {
			return Frontmatter{}, fmt.Errorf("frontmatter line %d: %w", i+1, err)
		}
		if seen[qualified] {
			return Frontmatter{}, fmt.Errorf("frontmatter line %d: duplicate key %q", i+1, qualified)
		}
		seen[qualified] = true

		inMetadata = false
		switch {
		case qualified == "metadata" && value == nil:
			inMetadata = true
		case value == nil:
			return Frontmatter{}, fmt.Errorf("frontmatter line %d: key %q has no value", i+1, qualified)
		case qualified == "name":
			frontmatter.Name = *value
		case qualified == "description":
			frontmatter.Description = *value
		case qualified == "metadata.application-version":
			frontmatter.Metadata.ApplicationVersion = *value
			inMetadata = true
		default:
			return Frontmatter{}, fmt.Errorf("frontmatter line %d: unknown key %q", i+1, qualified)
		}
	}
	for _, required := range []string{"name", "description", "metadata.application-version"} {
		if !seen[required] {
			return Frontmatter{}, fmt.Errorf("frontmatter lacks %q", required)
		}
	}
	return frontmatter, nil
}

// parseQualifiedFrontmatterEntry parses a non-empty frontmatter line into its
// qualified key and value: a line indented by two spaces is an entry of the
// metadata mapping, allowed only while inMetadata, and its key is prefixed
// with "metadata.".
func parseQualifiedFrontmatterEntry(line string, inMetadata bool) (string, *string, error) {
	indented := strings.HasPrefix(line, "  ")
	key, value, err := parseFrontmatterEntry(strings.TrimPrefix(line, "  "))
	if err != nil {
		return "", nil, err
	}
	if indented && !inMetadata {
		return "", nil, errors.New("unexpected indentation")
	}
	if indented {
		key = "metadata." + key
	}
	return key, value, nil
}

// parseFrontmatterEntry splits "key: scalar" or "key:" (a mapping start, with
// a nil value).
func parseFrontmatterEntry(line string) (string, *string, error) {
	key, rest, ok := strings.Cut(line, ":")
	if !ok || !frontmatterKeyPattern.MatchString(key) {
		return "", nil, errors.New(`want "key: value" with a lowercase key`)
	}
	if rest == "" {
		return key, nil, nil
	}
	raw, ok := strings.CutPrefix(rest, " ")
	if !ok {
		return "", nil, fmt.Errorf("key %q: want a space after the colon", key)
	}
	value, err := parseScalar(raw)
	if err != nil {
		return "", nil, fmt.Errorf("key %q: %w", key, err)
	}
	return key, &value, nil
}

func parseScalar(raw string) (string, error) {
	if raw == "" || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\t\r") {
		return "", errors.New("value must be non-empty without surrounding whitespace or tabs")
	}
	if inner, ok := strings.CutPrefix(raw, `"`); ok {
		inner, ok = strings.CutSuffix(inner, `"`)
		if !ok || strings.ContainsAny(inner, `"\`) {
			return "", errors.New("a double-quoted value must close its quote and contain no quote or backslash")
		}
		return inner, nil
	}
	// These characters would start a YAML structure or a non-string node.
	if strings.ContainsRune("-?:,[]{}#&*!|>'\"%@`", rune(raw[0])) {
		return "", fmt.Errorf("a plain value must not start with %q", raw[0])
	}
	if strings.Contains(raw, ": ") || strings.Contains(raw, " #") || strings.HasSuffix(raw, ":") {
		return "", errors.New(`a plain value must not contain ": " or " #" or end with ":"; quote it`)
	}
	return raw, nil
}
