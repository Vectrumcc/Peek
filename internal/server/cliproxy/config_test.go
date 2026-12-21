package cliproxy

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteConfigIfMissing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cp")
	w, err := WriteConfigIfMissing(dir, "mgmt-secret", "peek_key_internal")
	if err != nil || !w {
		t.Fatalf("written=%v err=%v", w, err)
	}
	p := filepath.Join(dir, "config.yaml")
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v err %v", st.Mode(), err)
	}
	for _, d := range []string{dir, filepath.Join(dir, "auths")} {
		if s, err := os.Stat(d); err != nil || s.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", d, s, err)
		}
	}
	b, _ := os.ReadFile(p)
	for _, want := range []string{"usage-statistics-enabled: true", "disable-control-panel: true", `"mgmt-secret"`,
		"api-keys:\n  - \"peek_key_internal\"", `auth-dir: "/cliproxy/auths"`, "port: 8317", "allow-remote: true"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("config missing %q:\n%s", want, b)
		}
	}
	w, err = WriteConfigIfMissing(dir, "other", "other")
	if err != nil || w {
		t.Fatalf("second: written=%v err=%v", w, err)
	}
	b2, _ := os.ReadFile(p)
	if !bytes.Equal(b, b2) {
		t.Fatal("config overwritten")
	}
}
