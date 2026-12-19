package skills

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"

	"gopkg.in/yaml.v3"
)

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidName reports whether s is a valid skill name slug.
func ValidName(s string) bool { return slugRe.MatchString(s) }

// splitFrontmatter returns the YAML between the leading --- lines and the rest.
func splitFrontmatter(md []byte) (fm, body []byte, err error) {
	md = bytes.TrimPrefix(md, []byte("\xef\xbb\xbf"))
	md = bytes.ReplaceAll(md, []byte("\r\n"), []byte("\n"))
	if !bytes.HasPrefix(md, []byte("---\n")) {
		return nil, nil, errors.New("SKILL.md has no frontmatter")
	}
	rest := md[4:]
	if bytes.HasPrefix(rest, []byte("---\n")) || bytes.Equal(rest, []byte("---")) {
		return nil, rest[min(4, len(rest)):], nil
	}
	i := bytes.Index(rest, []byte("\n---\n"))
	end := i + 5
	if i < 0 {
		if !bytes.HasSuffix(rest, []byte("\n---")) {
			return nil, nil, errors.New("SKILL.md frontmatter is not closed")
		}
		i = len(rest) - 4
		end = len(rest)
	}
	return rest[:i+1], rest[end:], nil
}

// ParseFrontmatter extracts name and description from SKILL.md.
func ParseFrontmatter(skillMD []byte) (name, description string, err error) {
	fm, _, err := splitFrontmatter(skillMD)
	if err != nil {
		return "", "", err
	}
	var v struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal(fm, &v); err != nil {
		return "", "", fmt.Errorf("invalid frontmatter: %w", err)
	}
	if v.Name == "" {
		return "", "", errors.New("frontmatter is missing name")
	}
	if !ValidName(v.Name) {
		return "", "", fmt.Errorf("invalid skill name %q", v.Name)
	}
	return v.Name, v.Description, nil
}

// SetDescription rewrites the description key in SKILL.md's frontmatter,
// keeping the other keys and the body.
func SetDescription(md []byte, description string) ([]byte, error) {
	fm, body, err := splitFrontmatter(md)
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(fm, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("frontmatter is not a mapping")
	}
	m := doc.Content[0]
	val := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: description}
	found := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == "description" {
			m.Content[i+1] = val
			found = true
		}
	}
	if !found {
		m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "description"}, val)
	}
	out, err := yaml.Marshal(m)
	if err != nil {
		return nil, err
	}
	return append(append([]byte("---\n"), out...), append([]byte("---\n"), body...)...), nil
}

// DefaultSkillMD generates a SKILL.md for inline-created skills.
func DefaultSkillMD(name, description string) []byte {
	fm, _ := yaml.Marshal(struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}{name, description})
	return []byte("---\n" + string(fm) + "---\n# " + name + "\n\nDescribe when and how to use this skill.\n")
}
