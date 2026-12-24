package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/johannSo/Peek/internal/protocol"
)

// claude manages Claude Code. MCP entries go through `claude mcp` (user
// scope) because ~/.claude.json is live state Claude rewrites at any time;
// we only read it. The AI proxy lives in ~/.claude/settings.json.
type claude struct{ env Env }

// NewClaude returns the Claude Code adapter.
func NewClaude(env Env) Adapter { return &claude{env: env} }

func (c *claude) ID() protocol.Harness { return protocol.ClaudeCode }

func (c *claude) dir() string { return filepath.Join(c.env.Home, ".claude") }

func (c *claude) Detect() bool {
	if d := c.env.getenv("CLAUDE_CONFIG_DIR"); d != "" && dirExists(d) {
		return true
	}
	return c.env.onPath("claude") || dirExists(c.dir())
}

// SkillsDir stays under ~/.claude even with CLAUDE_CONFIG_DIR set.
func (c *claude) SkillsDir() string { return filepath.Join(c.dir(), "skills") }

// settingsFile is $CLAUDE_CONFIG_DIR/settings.json, else ~/.claude/settings.json.
func (c *claude) settingsFile() string {
	if d := c.env.getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, "settings.json")
	}
	return filepath.Join(c.dir(), "settings.json")
}

// stateFile is where Claude keeps user-scope MCP servers.
func (c *claude) stateFile() string {
	if d := c.env.getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return filepath.Join(d, ".claude.json")
	}
	return filepath.Join(c.env.Home, ".claude.json")
}

func (c *claude) ConfigFiles() []string  { return []string{c.settingsFile(), c.stateFile()} }
func (c *claude) MCPFiles() []string     { return []string{c.stateFile()} }
func (c *claude) AIProxyFiles() []string { return []string{c.settingsFile()} }
func (c *claude) MCPNeedsCLI() bool      { return true }

// claudeMCP is an mcpServers entry as `claude mcp add-json` takes it.
type claudeMCP struct {
	Type    string            `json:"type,omitempty"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

func (c *claude) ListMCP() (map[string]protocol.MCPEntry, error) {
	all, _, err := c.servers()
	return known(all), err
}

// servers returns one entry per mcpServers key, decoded leniently; entries
// it cannot make sense of keep an empty Type so they still count as taken.
// exact names the entries that use no field we do not model.
func (c *claude) servers() (all map[string]protocol.MCPEntry, exact map[string]bool, err error) {
	data, _, exists, err := readConfig(c.stateFile())
	if err != nil || !exists {
		return map[string]protocol.MCPEntry{}, nil, err
	}
	doc, err := parseJSONDoc(data)
	if err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", c.stateFile(), err)
	}
	var raw map[string]json.RawMessage
	if _, err := doc.get([]string{"mcpServers"}, &raw); err != nil {
		return nil, nil, fmt.Errorf("parse %s: %w", c.stateFile(), err)
	}
	out := make(map[string]protocol.MCPEntry, len(raw))
	exact = map[string]bool{}
	for name, r := range raw {
		m, _ := looseObject(r)
		e := protocol.MCPEntry{
			Name: name, Type: looseString(m["type"]),
			Command: looseString(m["command"]), Args: looseStrings(m["args"]), Env: looseStringMap(m["env"]),
			URL: looseString(m["url"]), Headers: looseStringMap(m["headers"]),
		}
		if e.Type == "" && e.Command != "" {
			e.Type = "stdio" // Claude omits the type for stdio servers
		}
		out[name] = e
		exact[name] = onlyFields(m, nil, "type", "command", "args", "env", "url", "headers")
	}
	return out, exact, nil
}

func (c *claude) plan(entries []protocol.MCPEntry, owned []string) (map[string]protocol.MCPEntry, mcpPlan, error) {
	current, exact, err := c.servers()
	if err != nil {
		return nil, mcpPlan{}, err
	}
	return current, planMCP(current, entries, owned, ownedForeign(current, owned), exactIn(current, exact)), nil
}

func (c *claude) PlanMCP(entries []protocol.MCPEntry, owned []string) (MCPPlan, error) {
	_, p, err := c.plan(entries, owned)
	return p.export(), err
}

func (c *claude) ApplyMCP(entries []protocol.MCPEntry, owned []string) ([]string, error) {
	current, p, err := c.plan(entries, owned)
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, name := range p.remove {
		if _, err := c.env.run(nil, "claude", "mcp", "remove", "--scope", "user", name); err != nil {
			errs = append(errs, fmt.Errorf("remove mcp %s: %w", name, err))
		}
	}
	var written []string
	for _, e := range p.upsert {
		if err := checkType(e); err != nil {
			errs = append(errs, err)
			continue
		}
		body, err := json.Marshal(claudeMCPFor(e))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if _, exists := current[e.Name]; exists {
			// add-json fails on existing names; a failed remove surfaces
			// as the add error below.
			_, _ = c.env.run(nil, "claude", "mcp", "remove", "--scope", "user", e.Name)
		}
		// "-" makes add-json read the JSON from stdin, keeping MCP secrets
		// out of argv (visible to other local users via /proc).
		if _, err := c.env.run(body, "claude", "mcp", "add-json", "--scope", "user", e.Name, "-"); err != nil {
			errs = append(errs, fmt.Errorf("add mcp %s: %w", e.Name, err))
			continue
		}
		written = append(written, e.Name)
	}
	return written, finish(errs, p.conflicts)
}

func claudeMCPFor(e protocol.MCPEntry) claudeMCP {
	if e.Type == "http" {
		return claudeMCP{Type: "http", URL: e.URL, Headers: e.Headers}
	}
	return claudeMCP{Type: "stdio", Command: e.Command, Args: e.Args, Env: e.Env}
}

func (c *claude) SetAIProxy(cfg *protocol.AIProxyConfig) error {
	path := c.settingsFile()
	data, _, _, err := readConfig(path)
	if err != nil {
		return err
	}
	doc, err := parseJSONDoc(data)
	if err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	base := doc.getString("env", "ANTHROPIC_BASE_URL")
	token := doc.getString("env", "ANTHROPIC_AUTH_TOKEN")
	if cfg == nil {
		if !isOurKey(token) {
			return nil
		}
		if err := doc.remove("env", "ANTHROPIC_BASE_URL"); err != nil {
			return err
		}
		if err := doc.remove("env", "ANTHROPIC_AUTH_TOKEN"); err != nil {
			return err
		}
		if err := doc.removeIfEmpty("env"); err != nil {
			return err
		}
	} else {
		if (base != "" || token != "") && !isOurKey(token) {
			return &ConflictError{Names: []string{AIProxyItem}}
		}
		if base == cfg.BaseURL && token == cfg.APIKey {
			return nil
		}
		if err := doc.set([]string{"env", "ANTHROPIC_BASE_URL"}, cfg.BaseURL); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if err := doc.set([]string{"env", "ANTHROPIC_AUTH_TOKEN"}, cfg.APIKey); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return writeConfig(path, ensureNewline(doc.bytes()), 0o600, cfg != nil) // holds the peek_key_ token
}

func ensureNewline(b []byte) []byte {
	if len(b) > 0 && b[len(b)-1] != '\n' {
		return append(b, '\n')
	}
	return b
}

func (c *claude) CurrentAIProxy() (*protocol.AIProxyConfig, error) {
	data, _, _, err := readConfig(c.settingsFile())
	if err != nil {
		return nil, err
	}
	doc, err := parseJSONDoc(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", c.settingsFile(), err)
	}
	token := doc.getString("env", "ANTHROPIC_AUTH_TOKEN")
	if !isOurKey(token) {
		return nil, nil
	}
	return &protocol.AIProxyConfig{BaseURL: doc.getString("env", "ANTHROPIC_BASE_URL"), APIKey: token}, nil
}

func (c *claude) SecureFiles(mcp []protocol.MCPEntry, aiProxy bool) error {
	return errors.Join(tightenIf(anySecret(mcp), c.stateFile()), tightenIf(aiProxy, c.settingsFile()))
}
