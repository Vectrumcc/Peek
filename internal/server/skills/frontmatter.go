package skills

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidName reports whether s is a valid skill name slug.
func ValidName(s string) bool { return slugRe.MatchString(s) }

// splitFrontmatter returns the frontmatter text between the leading --- lines
// and the rest. It tolerates a BOM, leading blank lines, CRLF and trailing
// whitespace after the delimiters.
func splitFrontmatter(md []byte) (fm, body []byte, err error) {
	s := strings.ReplaceAll(string(bytes.TrimPrefix(md, []byte("\xef\xbb\xbf"))), "\r\n", "\n")
	lines := strings.Split(s, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	if start >= len(lines) || strings.TrimRight(lines[start], " \t") != "---" {
		return nil, nil, errors.New("SKILL.md has no frontmatter")
	}
	for k := start + 1; k < len(lines); k++ {
		if strings.TrimRight(lines[k], " \t") == "---" {
			fm := strings.Join(lines[start+1:k], "\n")
			if fm != "" {
				fm += "\n"
			}
			return []byte(fm), []byte(strings.Join(lines[k+1:], "\n")), nil
		}
	}
	return nil, nil, errors.New("SKILL.md frontmatter is not closed")
}

type topKey struct {
	key        string
	start, end int // line range [start,end) including continuation lines
	value      string
}

func isIndented(l string) bool { return strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t") }

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// lineKeys is the tolerant extractor: top-level "key: value" lines with the
// rest of the line taken verbatim, indented continuation lines and block
// scalars (> and |) supported.
func lineKeys(fm string) []topKey {
	lines := strings.Split(fm, "\n")
	var out []topKey
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		k, v, ok := strings.Cut(l, ":")
		if !ok || isIndented(l) || strings.TrimSpace(k) == "" || strings.HasPrefix(k, "#") {
			continue
		}
		v = strings.TrimSpace(v)
		j := i + 1
		var cont []string
		for j < len(lines) && (isIndented(lines[j]) || strings.TrimSpace(lines[j]) == "") {
			cont = append(cont, strings.TrimSpace(lines[j]))
			j++
		}
		for len(cont) > 0 && cont[len(cont)-1] == "" { // trailing blanks are not ours
			cont = cont[:len(cont)-1]
			j--
		}
		var val string
		switch {
		case strings.HasPrefix(v, ">"):
			val = strings.Join(cont, " ")
		case strings.HasPrefix(v, "|"):
			val = strings.Join(cont, "\n")
		default:
			parts := []string{}
			if v != "" {
				parts = append(parts, v)
			}
			for _, c := range cont {
				if c != "" {
					parts = append(parts, c)
				}
			}
			val = unquote(strings.Join(parts, " "))
		}
		out = append(out, topKey{key: strings.TrimSpace(k), start: i, end: j, value: strings.TrimSpace(val)})
		i = j - 1
	}
	return out
}

// ParseFrontmatter extracts name and description from SKILL.md. Strict YAML
// is tried first; on failure a tolerant line-based extractor is used (real
// skills often have unquoted colons in their description).
func ParseFrontmatter(skillMD []byte) (name, description string, err error) {
	fm, _, err := splitFrontmatter(skillMD)
	if err != nil {
		return "", "", err
	}
	var v struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if yerr := yaml.Unmarshal(fm, &v); yerr != nil {
		v.Name, v.Description = "", ""
		for _, k := range lineKeys(string(fm)) {
			switch k.key {
			case "name":
				v.Name = k.value
			case "description":
				v.Description = k.value
			}
		}
	}
	v.Name = strings.TrimSpace(v.Name)
	if v.Name == "" {
		return "", "", errors.New("frontmatter is missing name")
	}
	if !ValidName(v.Name) {
		return "", "", fmt.Errorf("invalid skill name %q", v.Name)
	}
	return v.Name, strings.TrimSpace(v.Description), nil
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
		return setDescriptionLines(fm, body, description)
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

// setDescriptionLines is the SetDescription fallback for frontmatter that is
// not valid YAML: it drops the old description lines and appends a quoted one.
func setDescriptionLines(fm, body []byte, description string) ([]byte, error) {
	lines := strings.Split(string(fm), "\n")
	drop := map[int]bool{}
	for _, k := range lineKeys(string(fm)) {
		if k.key == "description" {
			for n := k.start; n < k.end; n++ {
				drop[n] = true
			}
		}
	}
	var b strings.Builder
	b.WriteString("---\n")
	for n, l := range lines {
		if drop[n] || (n == len(lines)-1 && l == "") {
			continue
		}
		b.WriteString(l + "\n")
	}
	d, err := yaml.Marshal(map[string]string{"description": description})
	if err != nil {
		return nil, err
	}
	b.Write(d)
	b.WriteString("---\n")
	b.Write(body)
	return []byte(b.String()), nil
}
