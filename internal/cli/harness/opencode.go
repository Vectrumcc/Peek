package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/johannSo/Peek/internal/protocol"
)

// openCode manages OpenCode v2. Config is JSONC edited with hujson patches;
// MCP servers live under mcp.servers.<name>, the AI proxy under
// providers.{anthropic,openai}.settings.{baseURL,apiKey} (keys verified
// against the v2 schema and the opencode 2.6.3 binary).
type openCode struct{ env Env }

// NewOpenCode returns the OpenCode adapter.
func NewOpenCode(env Env) Adapter { return &openCode{env: env} }

const openCodeSchema = "https://opencode.ai/config.json"

// openCodeProxyProviders are the built-in providers pointed at the hub.
var openCodeProxyProviders = []string{"anthropic", "openai"}

func (o *openCode) ID() protocol.Harness { return protocol.OpenCode }

// dir is $XDG_CONFIG_HOME/opencode, else ~/.config/opencode.
func (o *openCode) dir() string {
	if x := o.env.getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "opencode")
	}
	return filepath.Join(o.env.Home, ".config", "opencode")
}

func (o *openCode) Detect() bool { return o.env.onPath("opencode") || dirExists(o.dir()) }

func (o *openCode) SkillsDir() string { return filepath.Join(o.dir(), "skills") }

// configFile is opencode.jsonc if it exists, else opencode.json.
func (o *openCode) configFile() string {
	jsonc := filepath.Join(o.dir(), "opencode.jsonc")
	if _, err := os.Stat(jsonc); err == nil {
		return jsonc
	}
	return filepath.Join(o.dir(), "opencode.json")
}

func (o *openCode) ConfigFiles() []string  { return []string{o.configFile()} }
func (o *openCode) MCPFiles() []string     { return o.ConfigFiles() }
func (o *openCode) AIProxyFiles() []string { return o.ConfigFiles() }
func (o *openCode) MCPNeedsCLI() bool      { return false }

// openCodeMCP is the v2 mcp.servers.<n> shape we write. Reading is lenient
// (decodeOpenCodeMCP) because user entries may use fields we do not model,
// such as an oauth object.
type openCodeMCP struct {
	Type        string            `json:"type"`
	Command     []string          `json:"command,omitempty"`
	Environment map[string]string `json:"environment,omitempty"`
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	OAuth       *bool             `json:"oauth,omitempty"`
}

func (o *openCode) load() (*jsonDoc, string, error) {
	path := o.configFile()
	data, _, exists, err := readConfig(path)
	if err != nil {
		return nil, path, err
	}
	if !exists {
		data = []byte("{\n  \"$schema\": \"" + openCodeSchema + "\"\n}\n")
	}
	doc, err := parseJSONDoc(data)
	if err != nil {
		return nil, path, fmt.Errorf("parse %s: %w", path, err)
	}
	return doc, path, nil
}

// entries returns one entry per key of mcp.servers and, separately, per
// deprecated mcp.<n> key. Values are decoded leniently: a shape we do not
// understand keeps an empty Type, so the name still counts as taken and is
// never overwritten. exact names the servers that use no field we do not
// model.
func (o *openCode) entries(doc *jsonDoc) (servers, legacy map[string]protocol.MCPEntry, exact map[string]bool, err error) {
	servers, legacy, exact = map[string]protocol.MCPEntry{}, map[string]protocol.MCPEntry{}, map[string]bool{}
	var raw map[string]json.RawMessage
	if _, err := doc.get([]string{"mcp", "servers"}, &raw); err != nil {
		return nil, nil, nil, err
	}
	for name, r := range raw {
		servers[name] = decodeOpenCodeMCP(name, r)
		m, _ := looseObject(r)
		exact[name] = onlyFields(m, map[string]any{"enabled": true, "oauth": false}, "type", "command", "environment", "url", "headers")
	}
	raw = nil
	if _, err := doc.get([]string{"mcp"}, &raw); err != nil {
		return nil, nil, nil, err
	}
	for name, r := range raw {
		if name == "servers" || name == "timeout" {
			continue
		}
		legacy[name] = decodeOpenCodeMCP(name, r)
	}
	return servers, legacy, exact, nil
}

func decodeOpenCodeMCP(name string, r json.RawMessage) protocol.MCPEntry {
	m, _ := looseObject(r)
	switch looseString(m["type"]) {
	case "local":
		e := protocol.MCPEntry{Name: name, Type: "stdio", Env: looseStringMap(m["environment"])}
		if cmd := looseStrings(m["command"]); len(cmd) > 0 {
			e.Command, e.Args = cmd[0], cmd[1:]
		}
		return e
	case "remote":
		return protocol.MCPEntry{Name: name, Type: "http", URL: looseString(m["url"]), Headers: looseStringMap(m["headers"])}
	}
	return protocol.MCPEntry{Name: name}
}

func openCodeMCPFor(e protocol.MCPEntry) openCodeMCP {
	if e.Type == "http" {
		no := false
		return openCodeMCP{Type: "remote", URL: e.URL, Headers: e.Headers, OAuth: &no}
	}
	return openCodeMCP{Type: "local", Command: append([]string{e.Command}, e.Args...), Environment: e.Env}
}

func (o *openCode) ListMCP() (map[string]protocol.MCPEntry, error) {
	doc, path, err := o.load()
	if err != nil {
		return nil, err
	}
	servers, legacy, _, err := o.entries(doc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for name, e := range legacy {
		if _, ok := servers[name]; !ok {
			servers[name] = e
		}
	}
	return known(servers), nil
}

func (o *openCode) plan(entries []protocol.MCPEntry, owned []string) (*jsonDoc, string, mcpPlan, error) {
	doc, path, err := o.load()
	if err != nil {
		return nil, "", mcpPlan{}, err
	}
	servers, legacy, exact, err := o.entries(doc)
	if err != nil {
		return nil, "", mcpPlan{}, fmt.Errorf("%s: %w", path, err)
	}
	ownedSet := ownedForeign(servers, owned)
	foreign := func(n string) bool {
		_, isLegacy := legacy[n]
		return ownedSet(n) || isLegacy // we never write the deprecated shape
	}
	for n := range legacy {
		delete(exact, n) // the deprecated copy would stay behind
	}
	return doc, path, planMCP(servers, entries, owned, foreign, exactIn(servers, exact)), nil
}

func (o *openCode) PlanMCP(entries []protocol.MCPEntry, owned []string) (MCPPlan, error) {
	_, _, p, err := o.plan(entries, owned)
	return p.export(), err
}

func (o *openCode) ApplyMCP(entries []protocol.MCPEntry, owned []string) ([]string, error) {
	doc, path, p, err := o.plan(entries, owned)
	if err != nil {
		return nil, err
	}
	var errs []error
	var written []string
	for _, name := range p.remove {
		if err := doc.remove("mcp", "servers", name); err != nil {
			errs = append(errs, fmt.Errorf("remove mcp %s: %w", name, err))
		}
	}
	for _, e := range p.upsert {
		if err := checkType(e); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := doc.set([]string{"mcp", "servers", e.Name}, openCodeMCPFor(e)); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		written = append(written, e.Name)
	}
	if len(p.remove) > 0 || len(written) > 0 {
		secret := false
		for _, e := range p.upsert {
			secret = secret || hasSecret(e)
		}
		if err := writeConfig(path, ensureNewline(doc.bytes()), 0o600, secret); err != nil {
			return nil, err
		}
	}
	return written, finish(errs, p.conflicts)
}

func (o *openCode) SetAIProxy(cfg *protocol.AIProxyConfig) error {
	doc, path, err := o.load()
	if err != nil {
		return err
	}
	settings := func(p string) []string { return []string{"providers", p, "settings"} }
	changed := false
	if cfg == nil {
		for _, p := range openCodeProxyProviders {
			if !isOurKey(doc.getString(append(settings(p), "apiKey")...)) {
				continue
			}
			for _, step := range []func() error{
				func() error { return doc.remove(append(settings(p), "baseURL")...) },
				func() error { return doc.remove(append(settings(p), "apiKey")...) },
				func() error { return doc.removeIfEmpty(settings(p)...) },
				func() error { return doc.removeIfEmpty("providers", p) },
				func() error { return doc.removeIfEmpty("providers") },
			} {
				if err := step(); err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
			}
			changed = true
		}
	} else {
		want := map[string]string{"baseURL": cfg.BaseURL + "/v1", "apiKey": cfg.APIKey}
		for _, p := range openCodeProxyProviders {
			base, key := doc.getString(append(settings(p), "baseURL")...), doc.getString(append(settings(p), "apiKey")...)
			if (base != "" || key != "") && !isOurKey(key) {
				return &ConflictError{Names: []string{AIProxyItem}}
			}
		}
		for _, p := range openCodeProxyProviders {
			for _, k := range []string{"baseURL", "apiKey"} {
				if doc.getString(append(settings(p), k)...) == want[k] {
					continue
				}
				if err := doc.set(append(settings(p), k), want[k]); err != nil {
					return fmt.Errorf("%s: %w", path, err)
				}
				changed = true
			}
		}
	}
	if !changed {
		return nil
	}
	return writeConfig(path, ensureNewline(doc.bytes()), 0o600, cfg != nil)
}

func (o *openCode) CurrentAIProxy() (*protocol.AIProxyConfig, error) {
	doc, _, err := o.load()
	if err != nil {
		return nil, err
	}
	var cur *protocol.AIProxyConfig
	for _, p := range openCodeProxyProviders {
		key := doc.getString("providers", p, "settings", "apiKey")
		base := strings.TrimSuffix(doc.getString("providers", p, "settings", "baseURL"), "/v1")
		if !isOurKey(key) {
			return nil, nil
		}
		next := &protocol.AIProxyConfig{BaseURL: base, APIKey: key}
		if cur != nil && *cur != *next {
			return nil, nil // providers disagree: report as out of date
		}
		cur = next
	}
	return cur, nil
}

func (o *openCode) SecureFiles(mcp []protocol.MCPEntry, aiProxy bool) error {
	return tightenIf(anySecret(mcp) || aiProxy, o.configFile())
}
