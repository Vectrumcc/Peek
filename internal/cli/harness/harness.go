// Package harness adapts the hub's desired state to the config files and
// CLIs of the supported coding harnesses (Claude Code, Codex, OpenCode).
//
// Adapters only ever touch what the caller says they own: MCP entries named
// in `owned`, AI-proxy settings carrying an aih_key_ token, and (Codex) the
// aihead marker blocks. Everything else in a harness config is foreign and is
// preserved; a desired item that collides with a foreign one is reported as a
// *ConflictError and skipped.
package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/johannSo/ai-head/internal/protocol"
)

// Runner executes an external command and returns its combined output.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// Env is everything an adapter reads from the machine, injectable for tests.
type Env struct {
	Home     string
	Getenv   func(string) string
	LookPath func(string) (string, error)
	Run      Runner
}

// Adapter manages one harness.
type Adapter interface {
	ID() protocol.Harness
	// Detect reports whether the harness binary is on PATH or its config
	// dir exists.
	Detect() bool
	// SkillsDir is the directory our skill copies go into (<dir>/<name>).
	SkillsDir() string
	// ApplyMCP upserts every entry in entries and removes the names in owned
	// that are not in entries. Entries not named in owned are never touched.
	//
	// written lists the entries actually added or changed; entries that
	// already matched are left alone and not listed (so unchanged = entries
	// - written - conflicts). An entry whose name already exists as a
	// foreign entry is skipped and reported in a *ConflictError; the other
	// items are still applied, so callers treat a lone *ConflictError as
	// partial success. Other failures are joined into err alongside it
	// (use errors.As to find the conflict).
	ApplyMCP(entries []protocol.MCPEntry, owned []string) (written []string, err error)
	// SetAIProxy points the harness at the hub's AI proxy; nil removes what
	// we set. Foreign proxy settings yield &ConflictError{Names:
	// []string{AIProxyItem}} and are left untouched.
	SetAIProxy(cfg *protocol.AIProxyConfig) error
	// ConfigFiles lists the files the adapter may change (directly or via
	// the harness CLI), for backup before the first write.
	ConfigFiles() []string
	// ListMCP returns all current MCP entries, ours and foreign.
	ListMCP() (map[string]protocol.MCPEntry, error)
}

// AIProxyItem is the conflict name SetAIProxy reports.
const AIProxyItem = "aiproxy"

// ConflictError reports desired items skipped because a foreign entry with
// the same name (or foreign AI-proxy settings) exists.
type ConflictError struct {
	Names []string
}

func (e *ConflictError) Error() string {
	return "left foreign entries untouched: " + strings.Join(e.Names, ", ")
}

// ourKeyPrefix marks AI-proxy keys issued by the hub; settings holding any
// other token belong to the user.
const ourKeyPrefix = "aih_key_"

func isOurKey(s string) bool { return strings.HasPrefix(s, ourKeyPrefix) }

// All returns the adapters in protocol.AllHarnesses order.
func All(env Env) []Adapter {
	return []Adapter{NewClaude(env), NewCodex(env), NewOpenCode(env)}
}

// RunTimeout bounds each harness CLI invocation of the default runner.
const RunTimeout = 60 * time.Second

// Default builds an Env for the real machine.
func Default() Env {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return Env{Home: home, Getenv: os.Getenv, LookPath: exec.LookPath, Run: execRunner}
}

func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, RunTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		// Never echo the full argv: it may carry secrets (MCP env/headers).
		what := name
		if len(args) > 1 {
			what += " " + args[0] + " " + args[1]
		}
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		return out, fmt.Errorf("%s: %w: %s", what, err, msg)
	}
	return out, nil
}

func (e Env) getenv(k string) string {
	if e.Getenv == nil {
		return ""
	}
	return e.Getenv(k)
}

func (e Env) onPath(bin string) bool {
	if e.LookPath == nil {
		return false
	}
	_, err := e.LookPath(bin)
	return err == nil
}

func (e Env) run(name string, args ...string) ([]byte, error) {
	if e.Run == nil {
		return nil, errors.New("no command runner configured")
	}
	return e.Run(context.Background(), name, args...)
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// mcpPlan is the outcome of comparing desired entries with the current ones.
type mcpPlan struct {
	upsert    []protocol.MCPEntry
	remove    []string
	conflicts []string
}

// planMCP decides what ApplyMCP does. foreign reports names that exist but
// are not ours; current holds every existing entry for the equality check.
func planMCP(current map[string]protocol.MCPEntry, entries []protocol.MCPEntry, owned []string, foreign func(string) bool) mcpPlan {
	var p mcpPlan
	wanted := map[string]bool{}
	for _, e := range entries {
		wanted[e.Name] = true
		cur, exists := current[e.Name]
		switch {
		case foreign(e.Name):
			p.conflicts = append(p.conflicts, e.Name)
		case exists && sameEntry(cur, e):
		default:
			p.upsert = append(p.upsert, e)
		}
	}
	for _, n := range owned {
		if _, exists := current[n]; exists && !wanted[n] && !slices.Contains(p.remove, n) {
			p.remove = append(p.remove, n)
		}
	}
	return p
}

// ownedForeign is the foreign test for formats without structural
// ownership: an existing entry is foreign unless the manifest owns it.
func ownedForeign(current map[string]protocol.MCPEntry, owned []string) func(string) bool {
	return func(n string) bool {
		_, exists := current[n]
		return exists && !slices.Contains(owned, n)
	}
}

// finish turns per-item failures and conflicts into ApplyMCP's error.
func finish(errs []error, conflicts []string) error {
	if len(conflicts) > 0 {
		errs = append(errs, &ConflictError{Names: conflicts})
	}
	return errors.Join(errs...)
}

func sameEntry(a, b protocol.MCPEntry) bool {
	norm := func(e protocol.MCPEntry) protocol.MCPEntry {
		e.Name = ""
		if len(e.Args) == 0 {
			e.Args = nil
		}
		if len(e.Env) == 0 {
			e.Env = nil
		}
		if len(e.Headers) == 0 {
			e.Headers = nil
		}
		return e
	}
	return reflect.DeepEqual(norm(a), norm(b))
}

func checkType(e protocol.MCPEntry) error {
	switch e.Type {
	case "stdio", "http":
		return nil
	}
	return fmt.Errorf("mcp %s: unsupported type %q", e.Name, e.Type)
}
