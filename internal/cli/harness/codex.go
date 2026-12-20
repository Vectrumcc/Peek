// Verified against the real Codex CLI 0.179.0 (@openai/codex, 2026-12-20) with
// CODEX_HOME and HOME in a temp dir: `codex mcp list`, `codex mcp get <name>`
// and `codex features list` load the file we write, listing both MCP servers
// with their headers/env; a wrong wire_api or an unknown model_provider makes
// the same commands fail, so the model_provider block is really read. Facts
// that shaped the output:
//   - model_provider must be a top-level key before any table; after a table
//     it silently becomes a key of that table. Hence the separate top block.
//   - wire_api = "responses" is the only accepted value ("chat" is rejected).
//   - the provider key goes in http_headers (static Authorization header);
//     env_key / experimental_bearer_token would need the secret in the
//     environment or are marked experimental. Unknown keys are ignored, not
//     rejected, so a clean load alone does not prove a key is understood.
// TestCodexGoldenFullConfig pins the exact bytes.

package harness

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pelletier/go-toml/v2"

	"github.com/johannSo/ai-head/internal/protocol"
)

// Codex config.toml is never round-tripped: everything we own lives in
// marker blocks, the rest of the file is kept byte for byte. The top block
// holds the top-level model_provider key (TOML needs it before any table),
// the bottom block our [mcp_servers.*] and [model_providers.aihead] tables.
const (
	codexBegin       = "# >>> aihead managed (do not edit) >>>"
	codexEnd         = "# <<< aihead managed <<<"
	codexProviderID  = "aihead"
	codexAuthPrefix  = "Bearer "
	codexWireAPI     = "responses"
	codexProxySuffix = "/v1"
)

type codex struct{ env Env }

// NewCodex returns the Codex adapter.
func NewCodex(env Env) Adapter { return &codex{env: env} }

func (c *codex) ID() protocol.Harness { return protocol.Codex }

// home is $CODEX_HOME, else ~/.codex.
func (c *codex) home() string {
	if d := c.env.getenv("CODEX_HOME"); d != "" {
		return d
	}
	return filepath.Join(c.env.Home, ".codex")
}

func (c *codex) Detect() bool {
	return c.env.onPath("codex") || dirExists(c.home()) || dirExists(filepath.Join(c.env.Home, ".codex"))
}

func (c *codex) SkillsDir() string      { return filepath.Join(c.home(), "skills") }
func (c *codex) configFile() string     { return filepath.Join(c.home(), "config.toml") }
func (c *codex) ConfigFiles() []string  { return []string{c.configFile()} }
func (c *codex) MCPFiles() []string     { return c.ConfigFiles() }
func (c *codex) AIProxyFiles() []string { return c.ConfigFiles() }
func (c *codex) MCPNeedsCLI() bool      { return false }

// codexFile is config.toml split into the user's part and our model.
type codexFile struct {
	user    string         // file content without our blocks, byte for byte
	foreign map[string]any // user part, parsed
	mcp     map[string]protocol.MCPEntry
	proxy   *protocol.AIProxyConfig
	// dirty is set when load had to drop our proxy because the user now
	// configures their own; the file must be rewritten to stay valid.
	dirty bool
}

// codexTable is the shape of [mcp_servers.<n>] and [model_providers.<n>].
type codexTable struct {
	Name        string            `toml:"name"`
	BaseURL     string            `toml:"base_url"`
	WireAPI     string            `toml:"wire_api"`
	Command     string            `toml:"command"`
	Args        []string          `toml:"args"`
	Env         map[string]string `toml:"env"`
	URL         string            `toml:"url"`
	HTTPHeaders map[string]string `toml:"http_headers"`
}

type codexManaged struct {
	ModelProvider  string                `toml:"model_provider"`
	MCPServers     map[string]codexTable `toml:"mcp_servers"`
	ModelProviders map[string]codexTable `toml:"model_providers"`
}

func (c *codex) load() (*codexFile, error) {
	path := c.configFile()
	data, _, _, err := readConfig(path)
	if err != nil {
		return nil, err
	}
	user, managed, err := splitManaged(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	f := &codexFile{user: user, foreign: map[string]any{}, mcp: map[string]protocol.MCPEntry{}}
	if err := toml.Unmarshal([]byte(user), &f.foreign); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	var m codexManaged
	if err := toml.Unmarshal([]byte(managed), &m); err != nil {
		return nil, fmt.Errorf("parse aihead block in %s: %w", path, err)
	}
	for name, t := range m.MCPServers {
		f.mcp[name] = t.entry(name)
	}
	if p, ok := m.ModelProviders[codexProviderID]; ok {
		f.proxy = &protocol.AIProxyConfig{
			BaseURL: strings.TrimSuffix(p.BaseURL, codexProxySuffix),
			APIKey:  strings.TrimPrefix(p.HTTPHeaders["Authorization"], codexAuthPrefix),
		}
		if f.proxyConflict() {
			// Keeping our block would duplicate model_provider (or the
			// aihead table) and make the whole file invalid.
			f.proxy, f.dirty = nil, true
		}
	}
	return f, nil
}

// proxyConflict reports a user-owned top-level model_provider or
// [model_providers.aihead].
func (f *codexFile) proxyConflict() bool {
	_, topLevel := f.foreign["model_provider"]
	providers, _ := f.foreign["model_providers"].(map[string]any)
	_, taken := providers[codexProviderID]
	return topLevel || taken
}

func (t codexTable) entry(name string) protocol.MCPEntry {
	if t.URL != "" {
		return protocol.MCPEntry{Name: name, Type: "http", URL: t.URL, Headers: t.HTTPHeaders}
	}
	return protocol.MCPEntry{Name: name, Type: "stdio", Command: t.Command, Args: t.Args, Env: t.Env}
}

// splitManaged removes every marker block, returning the remaining content
// and the concatenated block bodies.
func splitManaged(s string) (user, managed string, err error) {
	var u, m strings.Builder
	in := false
	for _, line := range strings.SplitAfter(s, "\n") {
		switch strings.TrimSpace(line) {
		case codexBegin:
			if in {
				return "", "", errors.New("nested aihead block")
			}
			in = true
			continue
		case codexEnd:
			if !in {
				return "", "", errors.New("aihead block end marker without begin")
			}
			in = false
			continue
		}
		if in {
			m.WriteString(line)
		} else {
			u.WriteString(line)
		}
	}
	if in {
		return "", "", errors.New("unterminated aihead block")
	}
	return u.String(), m.String(), nil
}

func (f *codexFile) foreignServers() map[string]any {
	m, _ := f.foreign["mcp_servers"].(map[string]any)
	return m
}

func (c *codex) ListMCP() (map[string]protocol.MCPEntry, error) {
	f, err := c.load()
	if err != nil {
		return nil, err
	}
	out := maps.Clone(f.mcp)
	for name, v := range f.foreignServers() {
		// Lenient: unknown or mistyped fields are skipped, the entry kept.
		t, _ := v.(map[string]any)
		switch {
		case looseString(t["url"]) != "":
			out[name] = protocol.MCPEntry{Name: name, Type: "http", URL: looseString(t["url"]),
				Headers: looseStringMap(t["http_headers"])}
		case looseString(t["command"]) != "":
			out[name] = protocol.MCPEntry{Name: name, Type: "stdio", Command: looseString(t["command"]),
				Args: looseStrings(t["args"]), Env: looseStringMap(t["env"])}
		}
	}
	return out, nil
}

func (c *codex) plan(entries []protocol.MCPEntry, owned []string) (*codexFile, mcpPlan, error) {
	f, err := c.load()
	if err != nil {
		return nil, mcpPlan{}, err
	}
	// Ownership is structural: whatever sits outside our block is foreign.
	foreign := f.foreignServers()
	return f, planMCP(f.mcp, entries, owned, func(n string) bool { _, ok := foreign[n]; return ok }), nil
}

func (c *codex) PlanMCP(entries []protocol.MCPEntry, owned []string) (MCPPlan, error) {
	_, p, err := c.plan(entries, owned)
	return p.export(), err
}

func (c *codex) ApplyMCP(entries []protocol.MCPEntry, owned []string) ([]string, error) {
	f, p, err := c.plan(entries, owned)
	if err != nil {
		return nil, err
	}
	var errs []error
	var written []string
	for _, name := range p.remove {
		delete(f.mcp, name)
	}
	for _, e := range p.upsert {
		if err := checkType(e); err != nil {
			errs = append(errs, err)
			continue
		}
		f.mcp[e.Name] = e
		written = append(written, e.Name)
	}
	if f.dirty || len(p.remove) > 0 || len(written) > 0 {
		if err := c.write(f); err != nil {
			return nil, err
		}
	}
	return written, finish(errs, p.conflicts)
}

func (c *codex) SetAIProxy(cfg *protocol.AIProxyConfig) error {
	f, err := c.load()
	if err != nil {
		return err
	}
	if cfg == nil {
		if f.proxy == nil && !f.dirty {
			return nil
		}
		f.proxy = nil
		return c.write(f)
	}
	if f.proxyConflict() {
		if f.dirty {
			if err := c.write(f); err != nil {
				return err
			}
		}
		return &ConflictError{Names: []string{AIProxyItem}}
	}
	if f.proxy != nil && *f.proxy == *cfg {
		return nil
	}
	f.proxy = cfg
	return c.write(f)
}

func (c *codex) write(f *codexFile) error {
	out := f.render()
	var check map[string]any
	if err := toml.Unmarshal([]byte(out), &check); err != nil {
		return fmt.Errorf("%s: refusing to write, result would be invalid TOML: %w", c.configFile(), err)
	}
	return writeConfig(c.configFile(), []byte(out), 0o600, f.hasSecret())
}

// hasSecret: the managed block holds the proxy key or MCP env/headers.
func (f *codexFile) hasSecret() bool {
	if f.proxy != nil {
		return true
	}
	for _, e := range f.mcp {
		if hasSecret(e) {
			return true
		}
	}
	return false
}

func (f *codexFile) render() string {
	var b strings.Builder
	if f.proxy != nil {
		b.WriteString(codexBegin + "\n")
		b.WriteString("model_provider = " + tomlString(codexProviderID) + "\n")
		b.WriteString(codexEnd + "\n")
	}
	b.WriteString(f.user)
	if len(f.mcp) == 0 && f.proxy == nil {
		return b.String()
	}
	if f.user != "" && !strings.HasSuffix(f.user, "\n") {
		b.WriteString("\n")
	}
	b.WriteString(codexBegin + "\n")
	first := true
	table := func(header string) {
		if !first {
			b.WriteString("\n")
		}
		first = false
		b.WriteString("[" + header + "]\n")
	}
	for _, name := range slices.Sorted(maps.Keys(f.mcp)) {
		e := f.mcp[name]
		table("mcp_servers." + tomlKey(name))
		if e.Type == "http" {
			b.WriteString("url = " + tomlString(e.URL) + "\n")
			if len(e.Headers) > 0 {
				b.WriteString("http_headers = " + tomlInline(e.Headers) + "\n")
			}
			continue
		}
		b.WriteString("command = " + tomlString(e.Command) + "\n")
		if len(e.Args) > 0 {
			b.WriteString("args = " + tomlArray(e.Args) + "\n")
		}
		if len(e.Env) > 0 {
			b.WriteString("env = " + tomlInline(e.Env) + "\n")
		}
	}
	if f.proxy != nil {
		table("model_providers." + codexProviderID)
		b.WriteString("name = " + tomlString(codexProviderID) + "\n")
		b.WriteString("base_url = " + tomlString(f.proxy.BaseURL+codexProxySuffix) + "\n")
		b.WriteString("wire_api = " + tomlString(codexWireAPI) + "\n")
		b.WriteString("http_headers = " + tomlInline(map[string]string{"Authorization": codexAuthPrefix + f.proxy.APIKey}) + "\n")
	}
	b.WriteString(codexEnd + "\n")
	return b.String()
}

// tomlString encodes s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f || r == utf8.RuneError {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// tomlKey returns k as a bare key when allowed, else quoted.
func tomlKey(k string) string {
	if k == "" {
		return `""`
	}
	for _, r := range k {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return tomlString(k)
		}
	}
	return k
}

func tomlArray(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = tomlString(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

func tomlInline(m map[string]string) string {
	parts := make([]string, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, tomlKey(k)+" = "+tomlString(m[k]))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

func (c *codex) CurrentAIProxy() (*protocol.AIProxyConfig, error) {
	f, err := c.load()
	if err != nil {
		return nil, err
	}
	if f.proxy == nil || !isOurKey(f.proxy.APIKey) {
		return nil, nil
	}
	return f.proxy, nil
}

func (c *codex) SecureFiles(mcp []protocol.MCPEntry, aiProxy bool) error {
	return tightenIf(anySecret(mcp) || aiProxy, c.configFile())
}
