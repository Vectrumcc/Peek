package skills

import (
	"os"
	"strings"
	"testing"
)

func TestFrontmatter(t *testing.T) {
	name, desc, err := ParseFrontmatter([]byte("---\nname: my-skill\ndescription: 'Does: things'\nextra: 1\n---\n# Body\n"))
	if err != nil || name != "my-skill" || desc != "Does: things" {
		t.Fatalf("got %q %q %v", name, desc, err)
	}
	if _, _, err := ParseFrontmatter([]byte("---\r\nname: crlf\r\n---\r\nbody")); err != nil {
		t.Fatalf("crlf: %v", err)
	}
	for _, bad := range []string{"---\nname: Bad_Name\n---\n", "---\nname: -x\n---\n", "no frontmatter", "---\nname: x\n"} {
		if _, _, err := ParseFrontmatter([]byte(bad)); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestFrontmatterMissingName(t *testing.T) {
	for _, md := range []string{"---\ndescription: x\n---\nbody", "---\n---\nbody"} {
		if _, _, err := ParseFrontmatter([]byte(md)); err == nil || !strings.Contains(err.Error(), "name") {
			t.Errorf("%q: err = %v", md, err)
		}
	}
}

func TestSetDescription(t *testing.T) {
	out, err := SetDescription([]byte("---\nname: s\nlicense: MIT\ndescription: old\n---\n# Body\n"), "new: desc")
	if err != nil {
		t.Fatal(err)
	}
	n, d, err := ParseFrontmatter(out)
	if err != nil || n != "s" || d != "new: desc" || !strings.Contains(string(out), "license: MIT") || !strings.HasSuffix(string(out), "---\n# Body\n") {
		t.Fatalf("out = %q (%q %q %v)", out, n, d, err)
	}
	out, err = SetDescription([]byte("---\nname: s\n---\nx"), "added")
	if _, d, _ := ParseFrontmatter(out); err != nil || d != "added" {
		t.Fatalf("append: %q %v", out, err)
	}
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestFrontmatterFixtures(t *testing.T) {
	for _, c := range []struct{ file, name, desc string }{
		{"colon.md", "colon-skill", "Use when: the user asks for X, or says \"do Y\""},
		{"realistic.md", "pdf-tools", "Extract text and tables from PDF files, fill forms, merge documents. Use when working with PDFs or when the user mentions forms: fill them in."},
		{"block.md", "block-skill", "First line second line"},
		{"quoted.md", "quoted-skill", "A quoted: description"},
		{"crlf_bom.md", "crlf-skill", "Windows authored"},
	} {
		n, d, err := ParseFrontmatter(fixture(t, c.file))
		if err != nil || n != c.name || d != c.desc {
			t.Errorf("%s: got %q %q %v", c.file, n, d, err)
		}
	}
}

func TestSetDescriptionTolerant(t *testing.T) {
	out, err := SetDescription(fixture(t, "colon.md"), "fresh: one")
	if err != nil {
		t.Fatal(err)
	}
	n, d, err := ParseFrontmatter(out)
	if err != nil || n != "colon-skill" || d != "fresh: one" || !strings.Contains(string(out), "license: MIT") || !strings.Contains(string(out), "# Colon") {
		t.Fatalf("out = %q (%q %q %v)", out, n, d, err)
	}
}
