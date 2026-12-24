// Package harness adapts the hub's desired state to the config files and
// CLIs of the supported coding harnesses (Claude Code, Codex, OpenCode).
//
// Adapters only ever touch what the caller says they own: MCP entries named
// in `owned`, AI-proxy settings carrying a peek_key_ token, and (Codex) the
// peek marker blocks. Everything else in a harness config is foreign and is
// preserved; a desired item that collides with a foreign one is reported as a
// *ConflictError and skipped.
package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/johannSo/Peek/internal/protocol"
)

// Runner executes an external command with stdin (nil = none) and returns
// its combined output. Secrets go through stdin, never argv.
type Runner func(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)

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
	// partial success. A foreign entry identical to the desired one is taken
	// over instead (MCPPlan.Adopt) and is not listed in written either. Other failures are joined into err alongside it
	// (use errors.As to find the conflict).
	ApplyMCP(entries []protocol.MCPEntry, owned []string) (written []string, err error)
	// SetAIProxy points the harness at the hub's AI proxy; nil removes what
	// we set. Foreign proxy settings yield &ConflictError{Names:
	// []string{AIProxyItem}} and are left untouched.
	SetAIProxy(cfg *protocol.AIProxyConfig) error
	// MCPNeedsCLI reports whether ApplyMCP runs the harness CLI (so it
	// cannot work while the harness is not installed).
	MCPNeedsCLI() bool
	// PlanMCP reports what ApplyMCP(entries, owned) would do, without
	// writing anything. It applies the same ownership rules.
	PlanMCP(entries []protocol.MCPEntry, owned []string) (MCPPlan, error)
	// ConfigFiles lists the files the adapter may change (directly or via
	// the harness CLI): the union of MCPFiles and AIProxyFiles.
	ConfigFiles() []string
	// MCPFiles lists the files ApplyMCP may change.
	MCPFiles() []string
	// AIProxyFiles lists the files SetAIProxy may change.
	AIProxyFiles() []string
	// ListMCP returns all current MCP entries, ours and foreign.
	ListMCP() (map[string]protocol.MCPEntry, error)
	// CurrentAIProxy returns the AI-proxy settings we (a peek_key_ token)
	// have in the harness config, or nil if there are none, they are the
	// user's own, or they are inconsistent.
	CurrentAIProxy() (*protocol.AIProxyConfig, error)
	// SecureFiles drops group/other permissions from the config files that
	// hold a secret we manage: MCP entries in mcp with env or headers, and
	// the AI-proxy key when aiProxy is set. Contents are never changed.
	SecureFiles(mcp []protocol.MCPEntry, aiProxy bool) error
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
const ourKeyPrefix = "peek_key_"

func isOurKey(s string) bool { return strings.HasPrefix(s, ourKeyPrefix) }

// All returns the adapters in protocol.AllHarnesses order.
func All(env Env) []Adapter {
	return []Adapter{NewClaude(env), NewCodex(env), NewOpenCode(env)}
}

// RunTimeout bounds each harness CLI invocation of the default runner.
const RunTimeout = 60 * time.Second

// Default builds an Env for the real machine. It fails if the home
// directory is unknown rather than guessing one.
func Default() (Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Env{}, fmt.Errorf("locate home directory: %w", err)
	}
	return Env{Home: home, Getenv: os.Getenv, LookPath: exec.LookPath, Run: execRunner}, nil
}

func execRunner(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, RunTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Never echo the full argv: it may carry secrets (MCP env/headers).
		what := name
		if len(args) > 1 {
			what += " " + args[0] + " " + args[1]
		}
		return out, fmt.Errorf("%s: %w: %s", what, err, truncate(strings.TrimSpace(string(out)), 300))
	}
	return out, nil
}

// truncate shortens s to at most n bytes without splitting a UTF-8 rune.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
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

func (e Env) run(stdin []byte, name string, args ...string) ([]byte, error) {
	if e.Run == nil {
		return nil, errors.New("no command runner configured")
	}
	return e.Run(context.Background(), stdin, name, args...)
}

// tighten drops group/other permissions of an existing file (symlinks are
// followed). A missing file is fine.
func tighten(path string) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if mode := st.Mode().Perm(); mode&0o077 != 0 {
		return os.Chmod(path, mode&^0o077)
	}
	return nil
}

// tightenIf tightens files when cond holds.
func tightenIf(cond bool, files ...string) error {
	if !cond {
		return nil
	}
	var errs []error
	for _, f := range files {
		errs = append(errs, tighten(f))
	}
	return errors.Join(errs...)
}

func anySecret(entries []protocol.MCPEntry) bool {
	return slices.ContainsFunc(entries, hasSecret)
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// mcpPlan is the outcome of comparing desired entries with the current ones.
type mcpPlan struct {
	upsert    []protocol.MCPEntry
	adopt     []protocol.MCPEntry
	remove    []string
	conflicts []string
}

// MCPPlan is what ApplyMCP would do: names to add or change, the user's own
// entries that already match and are taken over, owned names to remove, and
// desired names skipped as foreign.
type MCPPlan struct {
	Upsert    []string
	Adopt     []string
	Remove    []string
	Conflicts []string
}

func (p mcpPlan) export() MCPPlan {
	out := MCPPlan{Remove: p.remove, Conflicts: p.conflicts}
	for _, e := range p.upsert {
		out.Upsert = append(out.Upsert, e.Name)
	}
	for _, e := range p.adopt {
		out.Adopt = append(out.Adopt, e.Name)
	}
	return out
}

// planMCP decides what ApplyMCP does. foreign reports names that exist but
// are not ours; current holds every existing entry for the equality check.
// exact returns a foreign entry that can be taken over without losing
// anything: one made only of fields we model.
func planMCP(current map[string]protocol.MCPEntry, entries []protocol.MCPEntry, owned []string, foreign func(string) bool, exact func(string) (protocol.MCPEntry, bool)) mcpPlan {
	var p mcpPlan
	wanted := map[string]bool{}
	for _, e := range entries {
		wanted[e.Name] = true
		cur, exists := current[e.Name]
		switch {
		case foreign(e.Name):
			if mine, ok := exact(e.Name); ok && sameEntry(mine, e) {
				p.adopt = append(p.adopt, e)
			} else {
				p.conflicts = append(p.conflicts, e.Name)
			}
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

// exactIn is the exact func for formats whose current map also holds the
// foreign entries; names lists the entries made only of modelled fields.
func exactIn(current map[string]protocol.MCPEntry, names map[string]bool) func(string) (protocol.MCPEntry, bool) {
	return func(n string) (protocol.MCPEntry, bool) {
		e, ok := current[n]
		return e, ok && names[n]
	}
}

// onlyFields reports whether m has no keys besides fields and those in
// defaults, which must hold the given value (one that changes nothing).
func onlyFields(m map[string]any, defaults map[string]any, fields ...string) bool {
	for k, v := range m {
		if d, ok := defaults[k]; ok && v == d {
			continue
		}
		if !slices.Contains(fields, k) {
			return false
		}
	}
	return len(m) > 0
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

// known drops entries whose shape was not understood (empty Type).
func known(all map[string]protocol.MCPEntry) map[string]protocol.MCPEntry {
	out := make(map[string]protocol.MCPEntry, len(all))
	for n, e := range all {
		if e.Type != "" {
			out[n] = e
		}
	}
	return out
}

// looseObject decodes raw as a JSON object; ok is false if it is not one.
func looseObject(raw []byte) (m map[string]any, ok bool) {
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, false
	}
	return m, true
}

// looseString returns strings as-is and other scalars formatted; "" for
// anything else.
func looseString(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case bool, float64, int64, int, uint64:
		return fmt.Sprint(v)
	}
	return ""
}

// looseStrings accepts a list of scalars or a single string.
func looseStrings(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			out = append(out, looseString(x))
		}
		return out
	}
	return nil
}

// looseStringMap keeps the scalar values of an object, formatted.
func looseStringMap(v any) map[string]string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, x := range m {
		if s := looseString(x); s != "" || x == "" {
			out[k] = s
		}
	}
	return out
}

func checkType(e protocol.MCPEntry) error {
	switch e.Type {
	case "stdio", "http":
		return nil
	}
	return fmt.Errorf("mcp %s: unsupported type %q", e.Name, e.Type)
}
