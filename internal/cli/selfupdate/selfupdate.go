// Package selfupdate replaces the running aihead binary with the build the
// hub serves.
package selfupdate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/johannSo/ai-head/internal/version"
)

// ExePath locates the binary to replace: the running executable with
// symlinks resolved. Tests replace it with a temp file.
var ExePath = func() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// Arch is the architecture requested from the hub.
var Arch = runtime.GOARCH

// Downloader fetches the CLI binary (*hubclient.Client).
type Downloader interface {
	DownloadBinary(ctx context.Context, arch string) ([]byte, error)
}

var elfMagic = []byte("\x7fELF")

// Apply writes data next to the executable as <exe>.new (mode 0755) and
// renames it over the executable. The data must look like an ELF binary.
func Apply(data []byte) error {
	if len(data) == 0 {
		return errors.New("downloaded binary is empty")
	}
	if !bytes.HasPrefix(data, elfMagic) {
		return errors.New("downloaded file is not an ELF binary")
	}
	exe, err := ExePath()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	tmp := exe + ".new"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Chmod(0o755) // umask-proof
	}
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %w", tmp, werr)
	}
	if err := os.Rename(tmp, exe); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace %s: %w", exe, err)
	}
	return nil
}

// Update downloads the hub's binary and applies it when latest is newer than
// the running version. It reports whether the binary was replaced.
func Update(ctx context.Context, dl Downloader, latest string) (bool, error) {
	if !Newer(version.Version, latest) {
		return false, nil
	}
	data, err := dl.DownloadBinary(ctx, Arch)
	if err != nil {
		return false, fmt.Errorf("download update: %w", err)
	}
	if err := Apply(data); err != nil {
		return false, err
	}
	return true, nil
}

// Newer reports whether latest is a newer version than current. A leading
// "v" is ignored; "dev", dev builds ("X.Y.Z-dev...", e.g. 0.0.0-dev+abc123),
// empty or unparsable versions never update. A pre-release is older than its
// release.
func Newer(current, latest string) bool {
	c, ok1 := parse(current)
	l, ok2 := parse(latest)
	if !ok1 || !ok2 {
		return false
	}
	for i := range c.nums {
		if l.nums[i] != c.nums[i] {
			return l.nums[i] > c.nums[i]
		}
	}
	return c.pre && !l.pre
}

type ver struct {
	nums [3]int
	pre  bool
}

func parse(s string) (ver, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if s == "" || s == "dev" {
		return ver{}, false
	}
	var v ver
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		if strings.HasPrefix(s[i+1:], "dev") {
			return ver{}, false
		}
		v.pre = true
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		return ver{}, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return ver{}, false
		}
		v.nums[i] = n
	}
	return v, true
}
