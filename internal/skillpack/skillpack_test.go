package skillpack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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
