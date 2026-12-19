package cmd

import (
	"os"
	"os/exec"
	"path/filepath"

	"github.com/johannSo/ai-head/internal/protocol"
)

// detectHarnesses is a placeholder until the adapters (Task 14) provide
// adapter.Detect.
func detectHarnesses() []protocol.Harness {
	home, _ := os.UserHomeDir()
	probes := []struct {
		h    protocol.Harness
		bin  string
		dirs []string
	}{
		{protocol.ClaudeCode, "claude", []string{filepath.Join(home, ".claude")}},
		{protocol.Codex, "codex", []string{filepath.Join(home, ".codex")}},
		{protocol.OpenCode, "opencode", []string{filepath.Join(home, ".config", "opencode")}},
	}
	var found []protocol.Harness
	for _, p := range probes {
		ok := false
		if _, err := exec.LookPath(p.bin); err == nil {
			ok = true
		}
		for _, d := range p.dirs {
			if st, err := os.Stat(d); err == nil && st.IsDir() {
				ok = true
			}
		}
		if ok {
			found = append(found, p.h)
		}
	}
	return found
}
