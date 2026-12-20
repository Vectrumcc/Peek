package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// UnitName is the systemd user unit.
const UnitName = "aihead.service"

// ErrSystemdUnavailable means systemctl is not installed.
var ErrSystemdUnavailable = errors.New("systemctl not found")

// Systemd manages the aihead systemd user unit. All outside access goes
// through its fields so tests never touch the real systemd.
type Systemd struct {
	// UnitDir is the user unit directory (~/.config/systemd/user).
	UnitDir  string
	LookPath func(string) (string, error)
	Run      func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// NewSystemd returns a Systemd for the real machine.
func NewSystemd() *Systemd {
	s := &Systemd{LookPath: exec.LookPath, Run: runCmd}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		s.UnitDir = filepath.Join(x, "systemd", "user")
	} else if h, err := os.UserHomeDir(); err == nil {
		s.UnitDir = filepath.Join(h, ".config", "systemd", "user")
	}
	return s
}

func runCmd(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// UnitPath is where the unit file lives.
func (s *Systemd) UnitPath() string { return filepath.Join(s.UnitDir, UnitName) }

// UnitFile renders the unit for the binary at binPath.
func UnitFile(binPath string) string {
	return fmt.Sprintf(`[Unit]
Description=ai-head sync daemon
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s daemon
Restart=always
RestartSec=5
RestartPreventExitStatus=3

[Install]
WantedBy=default.target
`, quoteExec(binPath))
}

// quoteExec quotes a path for ExecStart= when it needs it.
func quoteExec(p string) string {
	p = strings.ReplaceAll(p, "%", "%%")
	p = strings.ReplaceAll(p, "$", "$$")
	if !strings.ContainsAny(p, " \t\"'\\") {
		return p
	}
	p = strings.ReplaceAll(p, `\`, `\\`)
	p = strings.ReplaceAll(p, `"`, `\"`)
	return `"` + p + `"`
}

// Install writes the unit file, reloads systemd and enables+starts the
// unit. The file is written even when systemctl is missing
// (ErrSystemdUnavailable) so it can be installed by hand.
func (s *Systemd) Install(ctx context.Context, binPath string) error {
	if s.UnitDir == "" {
		return errors.New("cannot locate the systemd user unit directory")
	}
	if !filepath.IsAbs(binPath) {
		return fmt.Errorf("binary path %q is not absolute", binPath)
	}
	if err := os.MkdirAll(s.UnitDir, 0o755); err != nil {
		return err
	}
	if err := writeAtomic(s.UnitPath(), []byte(UnitFile(binPath))); err != nil {
		return err
	}
	if _, err := s.LookPath("systemctl"); err != nil {
		return ErrSystemdUnavailable
	}
	if _, err := s.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	_, err := s.Run(ctx, "systemctl", "--user", "enable", "--now", UnitName)
	return err
}

// Uninstall stops and disables the unit and removes its file. Without a unit
// file it does nothing.
func (s *Systemd) Uninstall(ctx context.Context) error {
	if s.UnitDir == "" {
		return nil
	}
	if _, err := os.Stat(s.UnitPath()); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_, haveCtl := s.LookPath("systemctl")
	if haveCtl == nil {
		// Best effort: the unit may already be stopped or never enabled.
		_, _ = s.Run(ctx, "systemctl", "--user", "disable", "--now", UnitName)
	}
	if err := os.Remove(s.UnitPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if haveCtl == nil {
		_, _ = s.Run(ctx, "systemctl", "--user", "daemon-reload")
	}
	return nil
}

func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".unit-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
