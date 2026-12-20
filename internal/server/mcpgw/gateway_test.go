package mcpgw_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server/mcpgw"
)

// bearerRT adds an Authorization header to every request.
type bearerRT string

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// gwClient connects a go-sdk client to the gateway with the given token.
// changed (if non-nil) receives a value on each tools/list_changed.
func (e *env) gwClient(token string, changed chan<- struct{}) *mcp.ClientSession {
	e.t.Helper()
	opts := &mcp.ClientOptions{}
	if changed != nil {
		opts.ToolListChangedHandler = func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		}
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, opts)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cs, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: e.ts.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearerRT(token)}}, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { cs.Close() })
	return cs
}

func listTools(t *testing.T, cs *mcp.ClientSession) []*mcp.Tool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res.Tools
}

func names(t *testing.T, cs *mcp.ClientSession) string {
	t.Helper()
	return strings.Join(toolNames(listTools(t, cs)), ",")
}

type clientJSON struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CreatedAt  int64  `json:"createdAt"`
	LastUsedAt *int64 `json:"lastUsedAt"`
	Servers    []struct {
		MCPID         string   `json:"mcpId"`
		Name          string   `json:"name"`
		DisabledTools []string `json:"disabledTools"`
	} `json:"servers"`
	URL   string `json:"url"`
	Token string `json:"token"`
}

type access struct {
	MCPID         string   `json:"mcpId"`
	DisabledTools []string `json:"disabledTools"`
}

func (e *env) newClient(name string, servers ...access) clientJSON {
	e.t.Helper()
	var c clientJSON
	e.json("POST", "/api/clients", jsonStr(map[string]any{"name": name, "servers": servers}), 201, &c)
	if !strings.HasPrefix(c.Token, "aih_cli_") {
		e.t.Fatalf("token = %q", c.Token)
	}
	return c
}

// twoServers creates a stdio upstream "fake" (echo, add, getenv, grow) and an
// HTTP upstream "web" (echo).
func (e *env) twoServers(t *testing.T, webURL string) (fake, web string) {
	fake = e.addServer("fake", "stdio", stdioFake, nil, nil, "", nil)
	web = e.addServer("web", "http", "", nil, nil, webURL, map[string]string{"Authorization": "Bearer up"})
	return
}

func TestClientSeesOnlyAllowedTools(t *testing.T) {
	url := httpUpstream(t, "Bearer up")
	e := newEnv(t)
	fake, _ := e.twoServers(t, url)
	local := e.addServer("loc", "stdio", stdioFake, nil, nil, "", nil)
	e.exec(`UPDATE mcp_servers SET mode='local' WHERE id=?`, local)
	off := e.addServer("off", "stdio", stdioFake, nil, nil, "", nil)

	c := e.newClient("Laptop script", access{MCPID: fake})
	cs := e.gwClient(c.Token, nil)
	if got := names(t, cs); got != "fake__add,fake__echo,fake__getenv,fake__grow" {
		t.Fatalf("tools = %s", got)
	}

	// Local-mode servers cannot be granted; disabled ones are not served.
	e.json("PUT", "/api/clients/"+c.ID+"/access", jsonStr(map[string]any{"servers": []access{{MCPID: local}}}), 400, nil)
	e.json("PUT", "/api/clients/"+c.ID+"/access", jsonStr(map[string]any{"servers": []access{{MCPID: fake}, {MCPID: off}}}), 200, nil)
	e.exec(`UPDATE mcp_servers SET enabled=0 WHERE id=?`, off)
	e.s.MCP.Reload(off)
	cs2 := e.gwClient(c.Token, nil)
	if got := names(t, cs2); strings.Contains(got, "off__") || !strings.Contains(got, "fake__echo") {
		t.Fatalf("tools = %s", got)
	}
}

func TestToolNamesPrefixed(t *testing.T) {
	url := httpUpstream(t, "Bearer up")
	e := newEnv(t)
	fake, web := e.twoServers(t, url)
	c := e.newClient("both", access{MCPID: fake}, access{MCPID: web})
	tools := listTools(t, e.gwClient(c.Token, nil))
	if got := strings.Join(toolNames(tools), ","); got != "fake__add,fake__echo,fake__getenv,fake__grow,web__echo" {
		t.Fatalf("tools = %s", got)
	}
	for _, tl := range tools {
		if tl.Name == "fake__echo" {
			if tl.Description != "Echo text back" {
				t.Fatalf("description = %q", tl.Description)
			}
			schema, _ := json.Marshal(tl.InputSchema)
			if !strings.Contains(string(schema), `"text"`) {
				t.Fatalf("input schema = %s", schema)
			}
		}
	}
}

func TestDisabledToolHidden(t *testing.T) {
	e := newEnv(t)
	fake := e.addServer("fake", "stdio", stdioFake, nil, nil, "", nil)
	e.json("PUT", "/api/mcp/"+fake+"/tools", `{"disabledTools":["add"]}`, 200, nil)
	c := e.newClient("c", access{MCPID: fake, DisabledTools: []string{"getenv"}})
	cs := e.gwClient(c.Token, nil)
	if got := names(t, cs); got != "fake__echo,fake__grow" {
		t.Fatalf("tools = %s", got)
	}
	ctx := context.Background()
	for _, tool := range []string{"fake__add", "fake__getenv", "fake__nope", "nope"} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"name": "PATH"}})
		if err == nil && !res.IsError {
			t.Fatalf("%s: call allowed: %+v", tool, res)
		}
	}
}

func TestCallRoutesToUpstream(t *testing.T) {
	url := httpUpstream(t, "Bearer up")
	e := newEnv(t)
	fake, web := e.twoServers(t, url)
	c := e.newClient("router", access{MCPID: fake}, access{MCPID: web})
	cs := e.gwClient(c.Token, nil)
	ctx := context.Background()
	call := func(name string, args any) string {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatalf("%s: %+v", name, res.Content)
		}
		return resultText(t, res)
	}
	if got := call("fake__echo", map[string]any{"text": "hi"}); got != "hi" {
		t.Fatalf("fake__echo = %q", got)
	}
	if got := call("web__echo", map[string]any{"text": "hi"}); got != "http:hi" {
		t.Fatalf("web__echo = %q", got)
	}
	if got := call("fake__add", map[string]any{"a": 2, "b": 3}); got != "5" {
		t.Fatalf("fake__add = %q", got)
	}

	var page struct {
		Items []struct {
			Kind string `json:"kind"`
			Meta struct {
				Server     string `json:"server"`
				Tool       string `json:"tool"`
				Owner      string `json:"owner"`
				DurationMs *int64 `json:"durationMs"`
				OK         bool   `json:"ok"`
			} `json:"meta"`
		} `json:"items"`
	}
	e.json("GET", "/api/activity?kind=mcp-call", "", 200, &page)
	logs := page.Items
	if len(logs) != 3 {
		t.Fatalf("activity = %+v", logs)
	}
	l := logs[2] // oldest first call
	if l.Meta.Server != "fake" || l.Meta.Tool != "echo" || l.Meta.Owner != "router" || l.Meta.DurationMs == nil || !l.Meta.OK {
		t.Fatalf("activity meta = %+v", l.Meta)
	}

	var got clientJSON
	e.json("GET", "/api/clients/"+c.ID, "", 200, &got)
	if got.LastUsedAt == nil || *got.LastUsedAt == 0 {
		t.Fatalf("lastUsedAt not set: %+v", got)
	}
}

func waitChanged(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("no tools/list_changed notification")
	}
}

func TestAccessChangeEmitsListChanged(t *testing.T) {
	url := httpUpstream(t, "Bearer up")
	e := newEnv(t)
	fake, web := e.twoServers(t, url)
	c := e.newClient("c", access{MCPID: fake})
	changed := make(chan struct{}, 1)
	cs := e.gwClient(c.Token, changed)
	if got := names(t, cs); strings.Contains(got, "web__") {
		t.Fatalf("tools = %s", got)
	}

	// Client access change.
	e.json("PUT", "/api/clients/"+c.ID+"/access",
		jsonStr(map[string]any{"servers": []access{{MCPID: fake, DisabledTools: []string{"grow"}}, {MCPID: web}}}), 200, nil)
	waitChanged(t, changed)
	if got := names(t, cs); got != "fake__add,fake__echo,fake__getenv,web__echo" {
		t.Fatalf("after access change: %s", got)
	}

	// Server-level tool toggle.
	e.json("PUT", "/api/mcp/"+web+"/tools", `{"disabledTools":["echo"]}`, 200, nil)
	waitChanged(t, changed)
	if got := names(t, cs); got != "fake__add,fake__echo,fake__getenv" {
		t.Fatalf("after tool toggle: %s", got)
	}
}

func TestDeviceHarnessViewFollowsAssignments(t *testing.T) {
	url := httpUpstream(t, "Bearer up")
	e := newEnv(t)
	fake, web := e.twoServers(t, url)
	e.exec(`INSERT INTO devices(id,name,token_hash,harnesses,created_at) VALUES('dev1','laptop','th','["claude-code","codex"]',1)`)
	assignJSON := func(h protocol.Harness, id, effect string) {
		e.json("PUT", "/api/devices/dev1/assignments", jsonStr(map[string]any{"harness": h, "itemKind": "mcp",
			"itemId": id, "effect": effect}), 204, nil)
	}
	assignJSON(protocol.ClaudeCode, fake, "include")
	assignJSON(protocol.Codex, web, "include")

	ctx := context.Background()
	tokCC, err := mcpgw.TokenFor(ctx, e.s.Deps, mcpgw.OwnerDevice, "dev1", protocol.ClaudeCode)
	if err != nil {
		t.Fatal(err)
	}
	tokCX, _ := mcpgw.TokenFor(ctx, e.s.Deps, mcpgw.OwnerDevice, "dev1", protocol.Codex)
	changed := make(chan struct{}, 1)
	cc := e.gwClient(tokCC, changed)
	if got := names(t, cc); got != "fake__add,fake__echo,fake__getenv,fake__grow" {
		t.Fatalf("claude-code tools = %s", got)
	}
	if got := names(t, e.gwClient(tokCX, nil)); got != "web__echo" {
		t.Fatalf("codex tools = %s", got)
	}

	assignJSON(protocol.ClaudeCode, web, "include")
	waitChanged(t, changed)
	if got := names(t, cc); !strings.Contains(got, "web__echo") {
		t.Fatalf("after assignment: %s", got)
	}
	res, err := cc.CallTool(ctx, &mcp.CallToolParams{Name: "web__echo", Arguments: map[string]any{"text": "x"}})
	if err != nil || resultText(t, res) != "http:x" {
		t.Fatalf("call = %+v %v", res, err)
	}
}

func TestHangingUpstreamDoesNotBlockOthers(t *testing.T) {
	setVar(t, &mcpgw.GatewayListTimeout, 500*time.Millisecond)
	e := newEnv(t)
	fake := e.addServer("fake", "stdio", stdioFake, nil, nil, "", nil)
	hang := e.addServer("hang", "stdio", stdioFake, nil, map[string]string{"STDIOFAKE_HANG_LIST": "1"}, "", nil)
	hang2 := e.addServer("hang2", "stdio", stdioFake, nil, map[string]string{"STDIOFAKE_HANG_LIST": "1"}, "", nil)
	// hang2 has a persisted (stale) tool list, used while the upstream hangs.
	e.exec(`UPDATE mcp_servers SET tools_cache=?, status='error' WHERE id=?`,
		`[{"name":"cached","description":"from cache","inputSchema":{"type":"object"}},{"name":"bad","inputSchema":{"type":"string"}}]`, hang2)
	c := e.newClient("c", access{MCPID: hang}, access{MCPID: fake}, access{MCPID: hang2})

	start := time.Now()
	cs := e.gwClient(c.Token, nil)
	got := names(t, cs)
	if el := time.Since(start); el > 5*time.Second {
		t.Fatalf("listing took %s", el)
	}
	if got != "fake__add,fake__echo,fake__getenv,fake__grow,hang2__cached" {
		t.Fatalf("tools = %s", got)
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "fake__echo", Arguments: map[string]any{"text": "ok"}})
	if err != nil || resultText(t, res) != "ok" {
		t.Fatalf("call = %+v %v", res, err)
	}
	// The status names the deadline that actually fired (the gateway's).
	if st, le := e.status(hang); st != "error" || !strings.Contains(le, "caller deadline") {
		t.Fatalf("hang status = %q %q", st, le)
	}
}

func rawStatus(t *testing.T, e *env, token string) *http.Response {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"x","version":"1"}}}`
	req, _ := http.NewRequest("POST", e.ts.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestBadToken401(t *testing.T) {
	e := newEnv(t)
	fake := e.addServer("fake", "stdio", stdioFake, nil, nil, "", nil)
	c := e.newClient("c", access{MCPID: fake})
	for _, tok := range []string{"", "aih_cli_nope", "aih_mcp_nope", "aih_dev_nope", "garbage"} {
		resp := rawStatus(t, e, tok)
		if resp.StatusCode != 401 || !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Bearer") {
			t.Fatalf("token %q: %d %q", tok, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
	}
	if resp := rawStatus(t, e, c.Token); resp.StatusCode != 200 {
		t.Fatalf("good token: %d", resp.StatusCode)
	}
	// The session cookie is no substitute for a bearer token.
	req, _ := http.NewRequest("POST", e.ts.URL+"/mcp/", strings.NewReader(`{}`))
	req.AddCookie(e.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("cookie only: %d", resp.StatusCode)
	}
}

func TestRotateInvalidatesOldToken(t *testing.T) {
	e := newEnv(t)
	fake := e.addServer("fake", "stdio", stdioFake, nil, nil, "", nil)
	c := e.newClient("c", access{MCPID: fake})
	cs := e.gwClient(c.Token, nil)
	listTools(t, cs)

	var rot struct {
		Token string `json:"token"`
	}
	e.json("POST", "/api/clients/"+c.ID+"/rotate", "", 200, &rot)
	if rot.Token == c.Token || !strings.HasPrefix(rot.Token, "aih_cli_") {
		t.Fatalf("rotated token = %q", rot.Token)
	}
	if resp := rawStatus(t, e, c.Token); resp.StatusCode != 401 {
		t.Fatalf("old token: %d", resp.StatusCode)
	}
	// The open session authenticated with the old token is cut off too.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := cs.ListTools(ctx, nil); err == nil {
		t.Fatal("old session still works")
	}
	if got := names(t, e.gwClient(rot.Token, nil)); !slices.Contains(strings.Split(got, ","), "fake__echo") {
		t.Fatalf("new token tools = %s", got)
	}
}

// legacySession performs a 2025-06-18 initialize handshake over raw HTTP (the
// stateful, session-ID path used by current harnesses) and opens the
// standalone GET stream. It returns a channel of SSE data lines from it.
func legacySession(t *testing.T, e *env, token string) (sessionID string, events <-chan string) {
	t.Helper()
	post := func(sid, body string) *http.Response {
		req, _ := http.NewRequest("POST", e.ts.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		if sid != "" {
			req.Header.Set("Mcp-Session-Id", sid)
			req.Header.Set("MCP-Protocol-Version", "2025-06-18")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	resp := post("", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"legacy","version":"1"}}}`)
	sessionID = resp.Header.Get("Mcp-Session-Id")
	if resp.StatusCode != 200 || sessionID == "" {
		t.Fatalf("initialize: %d session %q", resp.StatusCode, sessionID)
	}
	if resp := post(sessionID, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); resp.StatusCode != 202 {
		t.Fatalf("initialized: %d", resp.StatusCode)
	}
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", e.ts.URL+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Mcp-Session-Id", sessionID)
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	get, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if get.StatusCode != 200 {
		t.Fatalf("GET stream: %d", get.StatusCode)
	}
	ch := make(chan string, 16)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(get.Body)
		for sc.Scan() {
			if data, ok := strings.CutPrefix(sc.Text(), "data:"); ok {
				ch <- strings.TrimSpace(data)
			}
		}
	}()
	t.Cleanup(func() { cancel(); get.Body.Close() })
	return sessionID, ch
}

func TestAccessChangeEmitsListChangedLegacySession(t *testing.T) {
	url := httpUpstream(t, "Bearer up")
	e := newEnv(t)
	fake, web := e.twoServers(t, url)
	c := e.newClient("c", access{MCPID: fake})
	_, events := legacySession(t, e, c.Token)

	e.json("PUT", "/api/clients/"+c.ID+"/access", jsonStr(map[string]any{"servers": []access{{MCPID: web}}}), 200, nil)
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("stream closed")
			}
			if strings.Contains(ev, "notifications/tools/list_changed") {
				return
			}
		case <-timeout:
			t.Fatal("no tools/list_changed on the session's GET stream")
		}
	}
}

func TestSessionBoundToOwner(t *testing.T) {
	e := newEnv(t)
	fake := e.addServer("fake", "stdio", stdioFake, nil, nil, "", nil)
	a := e.newClient("a", access{MCPID: fake})
	b := e.newClient("b")
	sid, _ := legacySession(t, e, a.Token)
	// Client b's valid token cannot drive client a's session.
	req, _ := http.NewRequest("POST", e.ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+b.Token)
	req.Header.Set("Mcp-Session-Id", sid)
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-owner session use: %d", resp.StatusCode)
	}
}

// hangingHTTPUpstream accepts connections but never answers (so connecting
// to it hangs until the caller gives up).
func hangingHTTPUpstream(t *testing.T) string {
	t.Helper()
	stop := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(func() { close(stop); ts.CloseClientConnections(); ts.Close() })
	return ts.URL + "/mcp"
}

func TestRebuildWithHangingUpstreamDoesNotStallRequests(t *testing.T) {
	setVar(t, &mcpgw.GatewayListTimeout, 3*time.Second)
	hangURL := hangingHTTPUpstream(t)
	e := newEnv(t)
	fake := e.addServer("fake", "stdio", stdioFake, nil, nil, "", nil)
	hang := e.addServer("hang", "http", "", nil, nil, hangURL, nil)
	c := e.newClient("c", access{MCPID: fake}, access{MCPID: hang})
	cs := e.gwClient(c.Token, nil) // initial build waits once for the hanging upstream
	if got := names(t, cs); got != "fake__add,fake__echo,fake__getenv,fake__grow" {
		t.Fatalf("tools = %s", got)
	}

	// Start a rebuild; it hangs ~GatewayListTimeout on the "hang" upstream
	// (a hanging connect gets no manager backoff).
	e.s.Gateway.ClientChanged(c.ID)
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "fake__echo", Arguments: map[string]any{"text": "a"}})
	if err != nil || resultText(t, res) != "a" {
		t.Fatalf("call = %+v %v", res, err)
	}
	cs2 := e.gwClient(c.Token, nil) // new session while the rebuild is pending
	if got := names(t, cs2); !strings.Contains(got, "fake__echo") {
		t.Fatalf("new session tools = %s", got)
	}
	if resp := rawStatus(t, e, c.Token); resp.StatusCode != 200 { // legacy initialize
		t.Fatalf("initialize: %d", resp.StatusCode)
	}
	if el := time.Since(start); el > 1500*time.Millisecond {
		t.Fatalf("requests during a pending rebuild took %s", el)
	}
}

func TestRouteFollowsServerIDForIdenticalTool(t *testing.T) {
	url := httpUpstream(t, "Bearer up")
	e := newEnv(t)
	a := e.addServer("a", "stdio", stdioFake, nil, nil, "", nil)
	b := e.addServer("b", "http", "", nil, nil, url, map[string]string{"Authorization": "Bearer up"})
	c := e.newClient("c", access{MCPID: a}, access{MCPID: b})
	changed := make(chan struct{}, 1)
	cs := e.gwClient(c.Token, changed)
	call := func() string {
		t.Helper()
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "a__echo", Arguments: map[string]any{"text": "x"}})
		if err != nil {
			t.Fatal(err)
		}
		return resultText(t, res)
	}
	if got := call(); got != "x" {
		t.Fatalf("before rename: %q", got)
	}
	// "a__echo" now names server b's identical echo tool.
	e.exec(`UPDATE mcp_servers SET name='tmp' WHERE id=?`, a)
	e.exec(`UPDATE mcp_servers SET name='a' WHERE id=?`, b)
	e.s.MCP.NotifyToolsChanged(a)
	waitChanged(t, changed)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(names(t, cs), "tmp__echo") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := call(); got != "http:x" {
		t.Fatalf("after rename a__echo routed to %q, want server b", got)
	}
}

func TestCorruptDisabledToolsFailsClosed(t *testing.T) {
	e := newEnv(t)
	fake := e.addServer("fake", "stdio", stdioFake, nil, nil, "", nil)
	other := e.addServer("other", "stdio", stdioFake, nil, nil, "", nil)
	c := e.newClient("c", access{MCPID: fake}, access{MCPID: other})
	e.exec(`UPDATE client_mcp SET disabled_tools='{broken' WHERE mcp_id=?`, fake)
	cs := e.gwClient(c.Token, nil)
	if got := names(t, cs); got != "other__add,other__echo,other__getenv,other__grow" {
		t.Fatalf("tools = %s", got)
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "fake__echo", Arguments: map[string]any{"text": "x"}})
	if err == nil && !res.IsError {
		t.Fatal("call to server with unreadable disabled_tools allowed")
	}
}
