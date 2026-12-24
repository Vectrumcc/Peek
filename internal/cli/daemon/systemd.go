package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"time"
)

// UnitName is the systemd user unit.
const UnitName = "peek.service"

// ErrSystemdUnavailable means systemctl is not installed.
var ErrSystemdUnavailable = errors.New("systemctl not found")

// Systemd manages the peek systemd user unit. All outside access goes
// through its fields so tests never touch the real systemd.
type Systemd struct {
	// UnitDir is the user unit directory (~/.config/systemd/user).
	UnitDir  string
	LookPath func(string) (string, error)
	Run      func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Logf reports non-fatal problems; nil discards them.
	Logf func(format string, args ...any)
	// Getenv reads the installing shell's environment, which is captured into
	// the unit; nil captures nothing.
	Getenv func(string) string
}

// CapturedEnv lists the variables copied from the installing shell into the
// unit. A systemd user manager has neither the login PATH (~/.local/bin,
// nvm, …) nor the harness location overrides.
var CapturedEnv = []string{"PATH", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME"}

// EnvVar is one Environment= assignment of the unit.
type EnvVar struct{ Name, Value string }

// captureEnv reads CapturedEnv via getenv, skipping unset or unrepresentable values.
func captureEnv(getenv func(string) string) []EnvVar {
	if getenv == nil {
		return nil
	}
	var out []EnvVar
	for _, k := range CapturedEnv {
		v := getenv(k)
		if v == "" || strings.ContainsAny(v, "\n\r\x00") {
			continue
		}
		out = append(out, EnvVar{k, v})
	}
	return out
}

// NewSystemd returns a Systemd for the real machine.
func NewSystemd() *Systemd {
	s := &Systemd{LookPath: exec.LookPath, Run: runCmd, Getenv: os.Getenv, Logf: func(f string, a ...any) {
		fmt.Fprintf(os.Stderr, f+"\n", a...)
	}}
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

// UnitFile renders the unit for the binary at binPath with the given
// environment.
func UnitFile(binPath string, env []EnvVar) string {
	var envLines strings.Builder
	for _, e := range env {
		envLines.WriteString("Environment=" + quoteEnv(e.Name+"="+e.Value) + "\n")
	}
	return fmt.Sprintf(`[Unit]
Description=Peek sync daemon
After=network-online.target
Wants=network-online.target

[Service]
%sExecStart=%s daemon
Restart=always
RestartSec=5
RestartPreventExitStatus=3

[Install]
WantedBy=default.target
`, envLines.String(), quoteExec(binPath))
}

// quoteEnv renders one Environment= assignment as a double-quoted word:
// specifiers (%) are doubled and backslashes/quotes are C-escaped.
func quoteEnv(kv string) string {
	kv = strings.ReplaceAll(kv, "%", "%%")
	kv = strings.ReplaceAll(kv, `\`, `\\`)
	kv = strings.ReplaceAll(kv, `"`, `\"`)
	return `"` + kv + `"`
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
	if err := writeAtomic(s.UnitPath(), []byte(UnitFile(binPath, captureEnv(s.Getenv)))); err != nil {
		return err
	}
	if _, err := s.LookPath("systemctl"); err != nil {
		return ErrSystemdUnavailable
	}
	if _, err := s.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return err
	}
	if _, err := s.Run(ctx, "systemctl", "--user", "enable", "--now", UnitName); err != nil {
		return err
	}
	// A daemon that was already running keeps its old credentials until restarted.
	_, err := s.Run(ctx, "systemctl", "--user", "restart", UnitName)
	return err
}

// Lingering reports whether systemd keeps the user's services running
// without a login session. When in doubt it says no.
func (s *Systemd) Lingering(ctx context.Context) bool {
	u, err := user.Current()
	if err != nil {
		return false
	}
	out, err := s.Run(ctx, "loginctl", "show-user", u.Username, "--property=Linger", "--value")
	return err == nil && strings.TrimSpace(string(out)) == "yes"
}

// EnableLinger keeps the user's services running without a login session.
func (s *Systemd) EnableLinger(ctx context.Context) error {
	u, err := user.Current()
	if err != nil {
		return err
	}
	_, err = s.Run(ctx, "loginctl", "enable-linger", u.Username)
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
		if _, err := s.Run(ctx, "systemctl", "--user", "disable", "--now", UnitName); err != nil && s.Logf != nil {
			s.Logf("warning: could not stop/disable %s: %v", UnitName, err)
		}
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
