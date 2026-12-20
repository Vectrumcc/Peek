package selfupdate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/johannSo/ai-head/internal/version"
)

func useExe(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "aihead")
	if err := os.WriteFile(exe, []byte("\x7fELFold"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := ExePath
	ExePath = func() (string, error) { return exe, nil }
	t.Cleanup(func() { ExePath = old })
	return exe
}

func TestSelfUpdateReplacesBinary(t *testing.T) {
	exe := useExe(t)
	if err := Apply([]byte("\x7fELFnew")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(exe)
	if string(b) != "\x7fELFnew" {
		t.Fatalf("exe = %q", b)
	}
	st, _ := os.Stat(exe)
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v", st.Mode())
	}
	if _, err := os.Stat(exe + ".new"); !os.IsNotExist(err) {
		t.Fatal(".new left behind")
	}
}

func TestApplyRejectsBadData(t *testing.T) {
	exe := useExe(t)
	for _, d := range [][]byte{nil, []byte("<html>not found</html>")} {
		if err := Apply(d); err == nil {
			t.Fatalf("Apply(%q) succeeded", d)
		}
	}
	if b, _ := os.ReadFile(exe); string(b) != "\x7fELFold" {
		t.Fatal("exe was modified")
	}
}

type fakeDL struct {
	data  []byte
	calls int
	arch  string
}

func (f *fakeDL) DownloadBinary(_ context.Context, arch string) ([]byte, error) {
	f.calls++
	f.arch = arch
	return f.data, nil
}

func TestUpdate(t *testing.T) {
	exe := useExe(t)
	oldV := version.Version
	t.Cleanup(func() { version.Version = oldV })
	dl := &fakeDL{data: []byte("\x7fELFv2")}

	version.Version = "dev"
	if ok, err := Update(context.Background(), dl, "v2.0.0"); ok || err != nil || dl.calls != 0 {
		t.Fatalf("dev: %v %v %d", ok, err, dl.calls)
	}
	version.Version = "v1.0.0"
	if ok, _ := Update(context.Background(), dl, "v1.0.0"); ok || dl.calls != 0 {
		t.Fatal("same version updated")
	}
	ok, err := Update(context.Background(), dl, "v1.1.0")
	if err != nil || !ok || dl.arch != Arch {
		t.Fatalf("update: %v %v arch=%s", ok, err, dl.arch)
	}
	if b, _ := os.ReadFile(exe); string(b) != "\x7fELFv2" {
		t.Fatalf("exe = %q", b)
	}
}

func TestNewer(t *testing.T) {
	cases := []struct {
		cur, latest string
		want        bool
	}{
		{"1.0.0", "1.0.1", true}, {"v1.0.0", "v1.0.0", false}, {"1.2.0", "1.10.0", true},
		{"2.0.0", "1.9.9", false}, {"dev", "1.0.0", false}, {"1.0.0", "dev", false},
		{"1.0.0", "", false}, {"1.0.0", "garbage", false}, {"1.0", "1.0.1", true},
		{"1.0.0-rc1", "1.0.0", true}, {"1.0.0", "1.0.0-rc1", false},
		{"0.0.0-dev+abc123", "0.2.0", false}, {"0.1.0", "0.0.0-dev+abc123", false},
	}
	for _, c := range cases {
		if got := Newer(c.cur, c.latest); got != c.want {
			t.Errorf("Newer(%q,%q)=%v want %v", c.cur, c.latest, got, c.want)
		}
	}
}
