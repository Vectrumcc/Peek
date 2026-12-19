package skills

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"strings"
	"testing"
)

func TestPackDeterministic(t *testing.T) {
	files := map[string]File{
		"SKILL.md":       {Data: []byte("---\nname: a\n---\n"), Mode: 0o644},
		"scripts/run.sh": {Data: []byte("#!/bin/sh\n"), Mode: 0o755},
		"b.txt":          {Data: []byte("b"), Mode: 0o600},
	}
	a, ha, err := Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	b, hb, _ := Pack(files)
	if ha != hb || !bytes.Equal(a, b) {
		t.Fatal("pack not deterministic")
	}
	back, err := Unpack(a)
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != 3 || back["scripts/run.sh"].Mode != 0o755 || back["b.txt"].Mode != 0o644 || string(back["b.txt"].Data) != "b" {
		t.Fatalf("roundtrip = %+v", back)
	}
	files["b.txt"] = File{Data: []byte("c")}
	if _, hc, _ := Pack(files); hc == ha {
		t.Fatal("hash must change with content")
	}
}

func tarGz(t *testing.T, hdrs ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, h := range hdrs {
		h := h
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		tw.Write(make([]byte, h.Size))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestUnpackRejectsTraversal(t *testing.T) {
	for name, h := range map[string]tar.Header{
		"dotdot":   {Name: "../evil", Mode: 0o644},
		"nested":   {Name: "a/../../evil", Mode: 0o644},
		"absolute": {Name: "/etc/passwd", Mode: 0o644},
	} {
		if _, err := Unpack(tarGz(t, h)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	got, err := Unpack(tarGz(t, tar.Header{Name: "ok", Mode: 0o644},
		tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		tar.Header{Name: "hl", Typeflag: tar.TypeLink, Linkname: "ok"}))
	if err != nil || len(got) != 1 {
		t.Errorf("links must be skipped: %v %v", got, err)
	}
	if _, err := Unpack(tarGz(t, tar.Header{Name: "big", Size: MaxTotalBytes + 1, Mode: 0o644})); err == nil {
		t.Error("oversize: expected error")
	}
	many := make([]tar.Header, MaxFiles+1)
	for i := range many {
		many[i] = tar.Header{Name: strings.Repeat("a", 1) + string(rune('A'+i%26)) + "/" + strings.Repeat("x", i/26+1), Mode: 0o644}
	}
	if _, err := Unpack(tarGz(t, many...)); err == nil {
		t.Error("too many files: expected error")
	}
}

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
