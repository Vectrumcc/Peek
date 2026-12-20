package mcpgw

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/shellwords"
)

// Draft is a server body read from a pasted install command or config
// snippet. It only pre-fills the add form; nothing is saved.
type Draft struct {
	Name          string            `json:"name"`
	Mode          string            `json:"mode"`
	Transport     string            `json:"transport"`
	Command       string            `json:"command"`
	Args          []string          `json:"args"`
	Env           map[string]string `json:"env"`
	URL           string            `json:"url"`
	Headers       map[string]string `json:"headers"`
	Auth          string            `json:"auth"`
	OAuthClientID string            `json:"oauthClientId,omitempty"`
}

// Parsed is the result of ParseCommand. Notes are user-facing remarks about
// what was guessed, converted or ignored. Probe is set when the auth mode of
// an HTTP server is unknown until the server is asked.
type Parsed struct {
	Draft Draft    `json:"draft"`
	Notes []string `json:"notes"`
	Probe bool     `json:"-"`
}

// ErrUnrecognized is returned for input that is no known install command.
var ErrUnrecognized = errors.New("not a recognized MCP install command: paste e.g. `claude mcp add ...`, `codex mcp add ...`, a server URL, or a JSON config")

var (
	envAssign = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	headerKV  = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_|~-]+\s*:`)
)

// ParseCommand reads one MCP server from a pasted command: `claude mcp add`,
// `claude mcp add-json`, `gemini mcp add`, `codex mcp add`, `code --add-mcp`,
// a JSON config snippet, a bare server URL or a bare stdio command.
func ParseCommand(input string) (*Parsed, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, ErrUnrecognized
	}
	if strings.HasPrefix(input, "{") || strings.HasPrefix(input, `"`) {
		return parseJSONSnippet(input, "")
	}
	words, err := shellwords.Split(input)
	if err != nil {
		return nil, fmt.Errorf("can't read the command: %w", err)
	}
	if len(words) == 0 {
		return nil, ErrUnrecognized
	}
	tool := path.Base(words[0])
	sub := func(i int) string {
		if i < len(words) {
			return words[i]
		}
		return ""
	}
	switch {
	case (tool == "claude" || tool == "gemini" || tool == "qwen") && sub(1) == "mcp" && sub(2) == "add":
		return parseAddStyle(words[3:])
	case tool == "claude" && sub(1) == "mcp" && sub(2) == "add-json":
		if len(words) < 5 {
			return nil, errors.New("`claude mcp add-json` needs a name and a JSON object")
		}
		return parseJSONSnippet(words[4], words[3])
	case tool == "codex" && sub(1) == "mcp" && sub(2) == "add":
		return parseCodexAdd(words[3:])
	case strings.HasPrefix(tool, "code") || tool == "cursor":
		for i, w := range words {
			if v, ok := strings.CutPrefix(w, "--add-mcp="); ok {
				return parseJSONSnippet(v, "")
			}
			if w == "--add-mcp" && i+1 < len(words) {
				return parseJSONSnippet(words[i+1], "")
			}
		}
		return nil, ErrUnrecognized
	case len(words) == 1 && isHTTPURL(words[0]):
		return httpDraft(nameFromURL(words[0]), words[0], nil, false)
	case (tool == "claude" || tool == "codex" || tool == "gemini") && sub(1) == "mcp":
		return nil, fmt.Errorf("only `%s mcp add` commands can be pasted here", tool)
	}
	// Anything else is taken as the stdio command itself (npx -y pkg, uvx pkg, docker run ...).
	return stdioDraft(stdioName(words), words[0], words[1:], nil)
}

func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// splitHeader reads "Name: value".
func splitHeader(s string) (string, string, bool) {
	k, v, ok := strings.Cut(s, ":")
	k = strings.TrimSpace(k)
	if !ok || k == "" {
		return "", "", false
	}
	return k, strings.TrimSpace(v), true
}

// flagValue splits --flag=value; next is the value for the spaced form.
func flagValue(w string) (flag, val string, inline bool) {
	if strings.HasPrefix(w, "--") {
		if f, v, ok := strings.Cut(w, "="); ok {
			return f, v, true
		}
	}
	return w, "", false
}

// parseAddStyle reads the arguments after `claude|gemini mcp add`:
// [options] <name> <commandOrUrl> [args...], or [options] <name> -- <command> [args...].
func parseAddStyle(ws []string) (*Parsed, error) {
	var (
		transport, clientID string
		pos, rest           []string
		dashdash            bool
		notes               = []string{}
		env                 = map[string]string{}
		headers             = map[string]string{}
	)
	for i := 0; i < len(ws); i++ {
		w := ws[i]
		if w == "--" {
			rest, dashdash = ws[i+1:], true
			break
		}
		// Name and command seen: the rest are the command's own args. After a
		// URL there are no args, so options may still follow it.
		if len(pos) >= 2 && !isHTTPURL(pos[1]) {
			rest = ws[i:]
			break
		}
		if !strings.HasPrefix(w, "-") || w == "-" {
			pos = append(pos, w)
			continue
		}
		f, v, inline := flagValue(w)
		next := func() string {
			if inline {
				return v
			}
			if i+1 < len(ws) {
				i++
				return ws[i]
			}
			return ""
		}
		switch f {
		case "-t", "--transport":
			transport = strings.ToLower(next())
		case "-e", "--env":
			for first := true; ; first = false {
				var kv string
				if first {
					kv = next()
				} else if !inline && i+1 < len(ws) && envAssign.MatchString(ws[i+1]) {
					i++
					kv = ws[i]
				} else {
					break
				}
				if k, val, ok := strings.Cut(kv, "="); ok && k != "" {
					env[k] = val
				}
			}
		case "-H", "--header":
			for first := true; ; first = false {
				var h string
				if first {
					h = next()
				} else if !inline && i+1 < len(ws) && headerKV.MatchString(ws[i+1]) {
					i++
					h = ws[i]
				} else {
					break
				}
				if k, val, ok := splitHeader(h); ok {
					headers[k] = val
				}
			}
		case "--client-id":
			clientID = next()
		case "-s", "--scope", "--callback-port", "--timeout", "--description", "--include-tools", "--exclude-tools":
			next() // harness-side settings with no meaning on the hub
		case "--client-secret":
			notes = append(notes, "Enter the OAuth client secret below; the command prompts for it instead of carrying it.")
		case "--trust":
		default:
			notes = append(notes, fmt.Sprintf("Ignored option %s.", f))
		}
	}
	if len(pos) == 0 {
		return nil, errors.New("the command has no server name")
	}
	name := pos[0]
	var target string
	var args []string
	switch {
	case dashdash && len(pos) == 1 && len(rest) > 0:
		target, args = rest[0], rest[1:]
	case len(pos) >= 2:
		target, args = pos[1], rest
		if isHTTPURL(target) && len(pos) > 2 {
			notes = append(notes, fmt.Sprintf("Ignored extra arguments after the URL: %s.", strings.Join(pos[2:], " ")))
		}
	default:
		return nil, errors.New("the command has no server URL or command")
	}
	if transport == "" && isHTTPURL(target) {
		transport = "http"
	}
	switch transport {
	case "http", "streamable-http", "sse":
		p, err := httpDraft(name, target, headers, transport == "sse")
		if err != nil {
			return nil, err
		}
		if clientID != "" {
			p.Draft.Auth, p.Draft.OAuthClientID, p.Probe = AuthOAuth, clientID, false
		}
		if len(env) > 0 {
			notes = append(notes, "Ignored environment variables: they only apply to stdio servers.")
		}
		p.Notes = append(notes, p.Notes...)
		return p, nil
	case "", "stdio":
		p, err := stdioDraft(name, target, args, env)
		if err != nil {
			return nil, err
		}
		if len(headers) > 0 {
			notes = append(notes, "Ignored headers: they only apply to HTTP servers.")
		}
		p.Notes = append(notes, p.Notes...)
		return p, nil
	default:
		return nil, fmt.Errorf("unknown transport %q", transport)
	}
}

// parseCodexAdd reads the arguments after `codex mcp add`:
// <name> [--env K=V]... (--url <url> [--bearer-token-env-var VAR] | -- <command> [args...]).
func parseCodexAdd(ws []string) (*Parsed, error) {
	var (
		name, rawURL, bearerVar string
		rest                    []string
		notes                   = []string{}
		env                     = map[string]string{}
	)
	for i := 0; i < len(ws); i++ {
		w := ws[i]
		if w == "--" {
			rest = ws[i+1:]
			break
		}
		f, v, inline := flagValue(w)
		next := func() string {
			if inline {
				return v
			}
			if i+1 < len(ws) {
				i++
				return ws[i]
			}
			return ""
		}
		switch {
		case f == "--env" || f == "-e":
			if k, val, ok := strings.Cut(next(), "="); ok && k != "" {
				env[k] = val
			}
		case f == "--url":
			rawURL = next()
		case f == "--bearer-token-env-var":
			bearerVar = next()
		case strings.HasPrefix(w, "-"):
			notes = append(notes, fmt.Sprintf("Ignored option %s.", f))
		case name == "":
			name = w
		default:
			rest = ws[i:] // codex also takes the command without "--"
			i = len(ws)
		}
	}
	if name == "" {
		return nil, errors.New("the command has no server name")
	}
	if rawURL != "" {
		p, err := httpDraft(name, rawURL, nil, false)
		if err != nil {
			return nil, err
		}
		if bearerVar != "" {
			p.Draft.Auth, p.Probe = AuthHeaders, false
			p.Draft.Headers["Authorization"] = "Bearer "
			notes = append(notes, fmt.Sprintf("Codex reads the bearer token from $%s. Paste the token after \"Bearer \" in the Authorization header.", bearerVar))
		}
		p.Notes = append(notes, p.Notes...)
		return p, nil
	}
	if len(rest) == 0 {
		return nil, errors.New("the command has no --url and no command after --")
	}
	p, err := stdioDraft(name, rest[0], rest[1:], env)
	if err != nil {
		return nil, err
	}
	p.Notes = append(notes, p.Notes...)
	return p, nil
}

func httpDraft(name, rawURL string, headers map[string]string, sse bool) (*Parsed, error) {
	if !isHTTPURL(rawURL) {
		return nil, fmt.Errorf("%q is not an http(s) URL", rawURL)
	}
	p := &Parsed{Draft: Draft{Name: Slugify(name), Mode: ModeRemote, Transport: TransportHTTP, URL: rawURL,
		Args: []string{}, Env: map[string]string{}, Headers: map[string]string{}}, Notes: []string{}}
	if sse {
		if u, err := url.Parse(rawURL); err == nil && strings.HasSuffix(u.Path, "/sse") {
			u.Path = strings.TrimSuffix(u.Path, "/sse") + "/mcp"
			p.Draft.URL = u.String()
			p.Notes = append(p.Notes, "SSE isn't supported, so the URL was changed from /sse to /mcp, where most servers offer streamable HTTP. Check it with Test after saving.")
		} else {
			p.Notes = append(p.Notes, "SSE isn't supported; the URL is used as a streamable HTTP endpoint. Check it with Test after saving.")
		}
	}
	for k, v := range headers {
		p.Draft.Headers[k] = v
	}
	if len(p.Draft.Headers) > 0 {
		p.Draft.Auth = AuthHeaders
	} else {
		p.Draft.Auth, p.Probe = AuthNone, true
	}
	return p, nil
}

func stdioDraft(name, command string, args []string, env map[string]string) (*Parsed, error) {
	if command == "" || strings.HasPrefix(command, "-") {
		return nil, ErrUnrecognized
	}
	if args == nil {
		args = []string{}
	}
	if env == nil {
		env = map[string]string{}
	}
	return &Parsed{Draft: Draft{Name: Slugify(name), Mode: ModeRemote, Transport: TransportStdio, Command: command,
		Args: append([]string{}, args...), Env: env, Headers: map[string]string{}, Auth: AuthHeaders}, Notes: []string{}}, nil
}

// snippetEntry is one server in the JSON shapes harnesses use: Claude/Cursor
// (command/args/env, type+url+headers), VS Code (servers, type), Windsurf
// (serverUrl), Gemini (httpUrl) and OpenCode (command array, environment,
// type local/remote).
type snippetEntry struct {
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	Command     json.RawMessage   `json:"command"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	Environment map[string]string `json:"environment"`
	URL         string            `json:"url"`
	ServerURL   string            `json:"serverUrl"`
	HTTPURL     string            `json:"httpUrl"`
	Headers     map[string]string `json:"headers"`
}

func (e *snippetEntry) isServer() bool {
	return len(e.Command) > 0 || e.URL != "" || e.ServerURL != "" || e.HTTPURL != ""
}

func parseJSONSnippet(raw, name string) (*Parsed, error) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, `"`) { // `"name": {...}` copied out of a bigger file
		raw = "{" + strings.TrimSuffix(raw, ",") + "}"
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &top); err != nil {
		return nil, errors.New("can't read the JSON: " + err.Error())
	}
	var e snippetEntry
	if json.Unmarshal([]byte(raw), &e) == nil && e.isServer() {
		if name == "" {
			name = e.Name
		}
		return snippetDraft(name, &e)
	}
	entries := top
	for _, k := range []string{"mcpServers", "servers", "mcp", "mcp_servers"} {
		if v, ok := top[k]; ok {
			entries = nil
			if err := json.Unmarshal(v, &entries); err != nil {
				return nil, fmt.Errorf("%q must be an object of servers", k)
			}
			break
		}
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	switch {
	case len(keys) == 0:
		return nil, errors.New("the JSON has no MCP server in it")
	case len(keys) > 1:
		return nil, fmt.Errorf("the JSON has %d servers (%s); use Paste JSON to import several at once", len(keys), strings.Join(keys, ", "))
	}
	if err := json.Unmarshal(entries[keys[0]], &e); err != nil || !e.isServer() {
		return nil, fmt.Errorf("%q has no command or url", keys[0])
	}
	if name == "" {
		name = keys[0]
	}
	return snippetDraft(name, &e)
}

func snippetDraft(name string, e *snippetEntry) (*Parsed, error) {
	u := e.URL
	if u == "" {
		u = e.ServerURL
	}
	if u == "" {
		u = e.HTTPURL
	}
	if u != "" {
		if name == "" {
			name = nameFromURL(u)
		}
		return httpDraft(name, u, e.Headers, strings.EqualFold(e.Type, "sse"))
	}
	var command string
	args := e.Args
	if err := json.Unmarshal(e.Command, &command); err != nil {
		var parts []string // OpenCode: "command": ["npx", "-y", "pkg"]
		if err := json.Unmarshal(e.Command, &parts); err != nil || len(parts) == 0 {
			return nil, errors.New(`"command" must be a string or a list of strings`)
		}
		command, args = parts[0], append(parts[1:], args...)
	}
	env := e.Env
	if env == nil {
		env = e.Environment
	}
	if name == "" {
		name = stdioName(append([]string{command}, args...))
	}
	return stdioDraft(name, command, args, env)
}

// nameFromURL picks a server name from a URL's host: mcp.sentry.dev → sentry.
func nameFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "server"
	}
	labels := strings.Split(u.Hostname(), ".")
	if len(labels) > 1 {
		labels = labels[:len(labels)-1] // drop the TLD
	}
	for _, l := range labels {
		switch l {
		case "mcp", "www", "api", "server", "remote", "app":
			continue
		}
		if s := Slugify(l); s != "" {
			return s
		}
	}
	return "server"
}

// stdioName picks a server name from a command line:
// npx -y @modelcontextprotocol/server-github → github, uvx mcp-server-fetch → fetch.
func stdioName(words []string) string {
	pkg := ""
	for _, w := range words[1:] {
		if strings.HasPrefix(w, "-") || strings.Contains(w, "=") {
			continue
		}
		pkg = w
		break
	}
	if pkg == "" {
		pkg = path.Base(words[0])
	}
	scope := ""
	if strings.HasPrefix(pkg, "@") {
		if s, rest, ok := strings.Cut(pkg[1:], "/"); ok {
			scope, pkg = s, rest
		}
	}
	if i := strings.LastIndexAny(pkg, "@:"); i > 0 { // version or tag
		pkg = pkg[:i]
	}
	pkg = path.Base(pkg) // ghcr.io/org/image
	name := strings.ToLower(pkg)
	for _, p := range []string{"mcp-server-", "server-", "mcp-"} {
		name = strings.TrimPrefix(name, p)
	}
	for _, s := range []string{"-mcp-server", "-mcp", "-server"} {
		name = strings.TrimSuffix(name, s)
	}
	if name == "" || name == "mcp" || name == "server" {
		name = scope
	}
	if s := Slugify(name); s != "" {
		return s
	}
	return "server"
}

// parseCommand turns a pasted install command into a draft for the add form.
// For an HTTP server without credentials it asks the server once, without
// auth, whether it wants a sign-in.
func (h handler) parseCommand(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Command string `json:"command"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	p, err := ParseCommand(b.Command)
	if err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if p.Probe {
		status, _, err := probeStatus(r.Context(), p.Draft.URL)
		switch {
		case err != nil:
			p.Notes = append(p.Notes, "Couldn't reach the server to check whether it needs a sign-in. Pick the authentication yourself.")
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			p.Draft.Auth = AuthOAuth
			p.Notes = append(p.Notes, "The server asks for a sign-in, so OAuth is selected. Sign in from the server page after adding it.")
		}
	}
	httpx.JSON(w, 200, p)
}
