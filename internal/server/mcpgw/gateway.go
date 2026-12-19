package mcpgw

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/assign"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/version"
)

// Gateway knobs; package vars so tests can shorten them.
var (
	// GatewayListTimeout bounds how long building a view waits for one
	// upstream's tool list; a slower upstream is served from its persisted
	// tools_cache (or skipped) so it cannot hold up the others.
	GatewayListTimeout = 10 * time.Second
	// GatewayRetryInterval is the minimum time between background rebuilds
	// of a view that is missing an upstream's tools, triggered by tools/list.
	GatewayRetryInterval = 30 * time.Second
	// GatewaySessionTimeout closes gateway sessions that send no request
	// for this long (clients re-initialize on the resulting 404).
	GatewaySessionTimeout = time.Hour
	// lastUsedEvery throttles writes of clients.last_used_at.
	lastUsedEvery = time.Minute
)

// ClientTokenPrefix prefixes manual client tokens (stored hashed in clients).
const ClientTokenPrefix = "aih_cli_"

// toolSep joins server and tool names in gateway tool names.
const toolSep = "__"

// owner identifies a gateway view: one device+harness or one client.
type owner struct {
	kind    string // OwnerDevice | OwnerClient
	id      string
	harness protocol.Harness // devices only
}

func (o owner) key() string {
	if o.kind == OwnerDevice {
		return o.kind + ":" + o.id + ":" + string(o.harness)
	}
	return o.kind + ":" + o.id
}

// grant is one upstream server served to an owner.
type grant struct {
	id, name string
	hidden   map[string]bool // disabled tools (server-level ∪ client-level)
	cache    string          // persisted tools_cache
}

// errGone means the view's owner no longer exists (device revoked, client deleted).
var errGone = errors.New("gateway owner gone")

// route is a tool registered on a view's server.
type route struct {
	serverID, server, tool string
	sig                    string // server ID + JSON of the registered tool, for change detection
}

// view is the cached go-sdk server for one owner. Its tool set is rebuilt in
// the background whenever something it depends on changes.
type view struct {
	owner owner
	srv   *mcp.Server

	mu         sync.Mutex
	label      string           // owner name for activity
	refs       map[string]bool  // server IDs the owner references (served or not)
	tools      map[string]route // registered tool name → route
	incomplete bool             // an upstream's tools were unavailable at last build
	lastRetry  time.Time        // last rebuild (paces tools/list-triggered retries)
	running    bool             // a rebuild loop is active
	again      bool             // another rebuild was requested while running
	ready      chan struct{}    // closed once the first build finished (or the view is gone)
	readyDone  bool             // ready is closed
	gone       bool             // owner deleted; view dropped
}

// Gateway is the aggregated MCP endpoint (/mcp). It authenticates the bearer
// token, picks the owner's view and serves it over streamable HTTP.
type Gateway struct {
	d *deps.Deps
	m *Manager
	h http.Handler

	mu       sync.Mutex
	views    map[string]*view
	lastUsed map[string]time.Time // client ID → last last_used_at write
}

type ownerKey struct{}

// NewGateway creates the gateway on top of the shared manager and subscribes
// to device notifications and upstream tool changes. Background work runs on
// the manager, so closing the manager stops it.
func NewGateway(d *deps.Deps, m *Manager) *Gateway {
	g := &Gateway{d: d, m: m, views: map[string]*view{}, lastUsed: map[string]time.Time{}}
	stream := mcp.NewStreamableHTTPHandler(g.getServer, &mcp.StreamableHTTPOptions{
		SessionTimeout: GatewaySessionTimeout,
		// Auth is a bearer token, not ambient credentials, so DNS rebinding
		// buys an attacker nothing; the check would break a reverse proxy
		// on the same host that forwards the public Host header.
		DisableLocalhostProtection: true,
	})
	// The go-sdk bearer middleware binds each session to the token's owner
	// (UserID) so a session ID cannot be used with another owner's token.
	verify := func(ctx context.Context, _ string, _ *http.Request) (*auth.TokenInfo, error) {
		o, ok := ctx.Value(ownerKey{}).(owner)
		if !ok {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{UserID: o.key()}, nil
	}
	g.h = auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(stream)
	m.OnToolsChanged(g.serverChanged)
	d.Events.OnNotify(g.deviceChanged)
	return g
}

// ServeHTTP authenticates the request and hands it to the streamable handler.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	o, err := g.authenticate(r)
	if err != nil {
		if errors.Is(err, ErrBadToken) {
			challenge := "Bearer"
			if r.Header.Get("Authorization") != "" {
				challenge = `Bearer error="invalid_token"`
			}
			w.Header().Set("WWW-Authenticate", challenge)
			http.Error(w, "invalid or missing gateway token", http.StatusUnauthorized)
			return
		}
		log.Printf("mcp gateway: auth: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if o.kind == OwnerClient {
		g.touchClient(o.id)
	}
	g.h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ownerKey{}, o)))
}

// authenticate resolves the bearer token to an owner (ErrBadToken if unknown).
func (g *Gateway) authenticate(r *http.Request) (owner, error) {
	scheme, tok, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	tok = strings.TrimSpace(tok)
	if !strings.EqualFold(scheme, "bearer") || tok == "" {
		return owner{}, ErrBadToken
	}
	ctx := r.Context()
	switch {
	case strings.HasPrefix(tok, ClientTokenPrefix):
		var id string
		err := g.d.DB.SQL.QueryRowContext(ctx, `SELECT id FROM clients WHERE token_hash=?`, crypto.HashToken(tok)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return owner{}, ErrBadToken
		}
		return owner{kind: OwnerClient, id: id}, err
	case strings.HasPrefix(tok, "aih_mcp_"):
		kind, id, h, err := LookupToken(ctx, g.d, tok)
		if err != nil {
			return owner{}, err
		}
		switch kind {
		case OwnerDevice:
			return owner{kind: kind, id: id, harness: h}, nil
		case OwnerClient:
			return owner{kind: kind, id: id}, nil
		}
	}
	return owner{}, ErrBadToken
}

// touchClient records client use, at most once per lastUsedEvery.
func (g *Gateway) touchClient(id string) {
	now := time.Now()
	g.mu.Lock()
	if now.Sub(g.lastUsed[id]) < lastUsedEvery {
		g.mu.Unlock()
		return
	}
	g.lastUsed[id] = now
	g.mu.Unlock()
	g.d.DB.SQL.ExecContext(context.Background(), `UPDATE clients SET last_used_at=? WHERE id=?`, now.UnixMilli(), id)
}

// getServer returns the owner's cached view server, building it on first
// use. Only the initial build is waited for: later rebuilds may take up to
// GatewayListTimeout when an upstream hangs, and go-sdk calls getServer for
// every request without a session ID, so waiting for them would stall calls
// to healthy servers. Calls re-check access themselves (see forward) and tool
// list changes reach sessions via notifications/tools/list_changed.
func (g *Gateway) getServer(r *http.Request) *mcp.Server {
	o, ok := r.Context().Value(ownerKey{}).(owner)
	if !ok {
		return nil
	}
	g.mu.Lock()
	v := g.views[o.key()]
	if v == nil {
		v = g.newView(o)
		g.views[o.key()] = v
		g.mu.Unlock()
		g.invalidate(v)
	} else {
		g.mu.Unlock()
	}
	if !v.waitReady(r.Context()) {
		return nil
	}
	return v.srv
}

func (g *Gateway) newView(o owner) *view {
	v := &view{owner: o, tools: map[string]route{}, refs: map[string]bool{}, ready: make(chan struct{})}
	v.srv = mcp.NewServer(&mcp.Implementation{Name: "aihead", Version: version.Version}, &mcp.ServerOptions{
		// Advertise tools (with list_changed) even while the view is empty.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{ListChanged: true}},
	})
	v.srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				g.retryIncomplete(v)
			}
			return next(ctx, method, req)
		}
	})
	return v
}

// waitReady waits for the view's first build; false if ctx ended first or
// the owner is gone.
func (v *view) waitReady(ctx context.Context) bool {
	select {
	case <-v.ready:
	case <-ctx.Done():
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return !v.gone
}

// markReadyLocked closes ready once.
func (v *view) markReadyLocked() {
	if !v.readyDone {
		v.readyDone = true
		close(v.ready)
	}
}

// invalidate requests a rebuild of v; rebuilds are coalesced and run one at a
// time in the background.
func (g *Gateway) invalidate(v *view) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.gone {
		return
	}
	if v.running {
		v.again = true
		return
	}
	v.running = true
	if !g.m.bg(func(ctx context.Context) { g.rebuildLoop(ctx, v) }) {
		v.running = false // manager closed
		v.gone = true
		v.markReadyLocked()
	}
}

func (g *Gateway) rebuildLoop(ctx context.Context, v *view) {
	for {
		gone := g.rebuild(ctx, v)
		v.mu.Lock()
		if gone {
			v.gone = true
		}
		v.markReadyLocked()
		if v.gone || !v.again {
			v.running = false
			v.mu.Unlock()
			if gone {
				g.drop(v)
			}
			return
		}
		v.again = false
		v.mu.Unlock()
	}
}

// drop removes a view whose owner is gone and ends its sessions.
func (g *Gateway) drop(v *view) {
	g.mu.Lock()
	if g.views[v.owner.key()] == v {
		delete(g.views, v.owner.key())
	}
	g.mu.Unlock()
	closeSessions(v.srv)
}

func closeSessions(s *mcp.Server) {
	for ss := range s.Sessions() {
		go ss.Close() // Close waits for in-flight requests
	}
}

// retryIncomplete rebuilds a view that is missing some upstream's tools, at
// most once per GatewayRetryInterval, so recovered upstreams show up.
func (g *Gateway) retryIncomplete(v *view) {
	v.mu.Lock()
	retry := v.incomplete && time.Since(v.lastRetry) >= GatewayRetryInterval
	if retry {
		v.lastRetry = time.Now()
	}
	v.mu.Unlock()
	if retry {
		g.invalidate(v)
	}
}

// rebuild recomputes the view's tool set and applies the difference to its
// server (go-sdk then sends notifications/tools/list_changed). It reports
// whether the owner is gone.
func (g *Gateway) rebuild(ctx context.Context, v *view) (gone bool) {
	label, grants, refs, err := g.grants(ctx, v.owner)
	if errors.Is(err, errGone) {
		g.apply(v, map[string]route{}, nil)
		return true
	}
	if err != nil {
		log.Printf("mcp gateway: view %s: %v", v.owner.key(), err)
		v.mu.Lock()
		v.incomplete = true
		v.mu.Unlock()
		return false
	}
	tools, incomplete := g.collect(ctx, grants)
	routes := map[string]route{}
	defs := map[string]*mcp.Tool{}
	for i, gr := range grants {
		for _, t := range tools[i] {
			if t == nil || gr.hidden[t.Name] {
				continue
			}
			def, ok := exposeTool(t, gr.name+toolSep+t.Name)
			if !ok {
				log.Printf("mcp gateway: %s: skipping tool %q: input schema is not an object", gr.name, t.Name)
				continue
			}
			sig, _ := json.Marshal(def)
			routes[def.Name] = route{serverID: gr.id, server: gr.name, tool: t.Name, sig: gr.id + "\x00" + string(sig)}
			defs[def.Name] = def
		}
	}
	v.mu.Lock()
	v.label, v.refs, v.incomplete, v.lastRetry = label, refs, incomplete, time.Now()
	v.mu.Unlock()
	g.apply(v, routes, defs)
	return false
}

// apply makes the server's tools match routes.
func (g *Gateway) apply(v *view, routes map[string]route, defs map[string]*mcp.Tool) {
	v.mu.Lock()
	old := v.tools
	v.mu.Unlock()
	var removed []string
	for name := range old {
		if _, ok := routes[name]; !ok {
			removed = append(removed, name)
		}
	}
	if len(removed) > 0 {
		v.srv.RemoveTools(removed...)
	}
	for name, rt := range routes {
		if prev, ok := old[name]; ok && prev.sig == rt.sig {
			continue
		}
		if err := addTool(v.srv, defs[name], g.forward(v, rt)); err != nil {
			log.Printf("mcp gateway: %s: skipping tool %q: %v", rt.server, rt.tool, err)
			delete(routes, name)
			v.srv.RemoveTools(name) // drop a previous version, if any
		}
	}
	v.mu.Lock()
	v.tools = routes
	v.mu.Unlock()
}

// addTool is Server.AddTool, turning its panics on tool definitions it
// rejects (upstream data we do not control) into errors.
func addTool(s *mcp.Server, t *mcp.Tool, h mcp.ToolHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	s.AddTool(t, h)
	return nil
}

// exposeTool copies an upstream tool under its gateway name, keeping its
// description, schemas, title and annotations. ok is false for tools whose
// input schema go-sdk would reject.
func exposeTool(t *mcp.Tool, name string) (*mcp.Tool, bool) {
	c := *t
	c.Name = name
	if c.InputSchema == nil {
		c.InputSchema = json.RawMessage(`{"type":"object"}`)
		return &c, true
	}
	raw, err := json.Marshal(c.InputSchema)
	if err != nil {
		return nil, false
	}
	var s struct {
		Type any `json:"type"`
	}
	if json.Unmarshal(raw, &s) != nil || s.Type != "object" {
		return nil, false
	}
	return &c, true
}

// collect fetches each grant's tools concurrently, each bounded by
// GatewayListTimeout. A failing or slow upstream falls back to its persisted
// tools_cache (or contributes nothing); incomplete reports such a fallback.
func (g *Gateway) collect(ctx context.Context, grants []grant) (tools [][]*mcp.Tool, incomplete bool) {
	type result struct {
		i     int
		tools []*mcp.Tool
		err   error
	}
	ch := make(chan result, len(grants))
	for i, gr := range grants {
		go func() {
			c, cancel := context.WithTimeout(ctx, GatewayListTimeout)
			defer cancel()
			ts, err := g.m.Tools(c, gr.id)
			ch <- result{i, ts, err}
		}()
	}
	tools = make([][]*mcp.Tool, len(grants))
	got := make([]bool, len(grants))
	// Do not trust every upstream to honour ctx: stop waiting shortly after
	// the per-server timeout regardless.
	deadline := time.NewTimer(GatewayListTimeout + GatewayListTimeout/10 + 50*time.Millisecond)
	defer deadline.Stop()
wait:
	for range grants {
		select {
		case r := <-ch:
			got[r.i] = true
			if r.err != nil {
				log.Printf("mcp gateway: %s: tools/list: %v (serving cached tools)", grants[r.i].name, r.err)
				tools[r.i] = cachedTools(grants[r.i].name, grants[r.i].cache)
				incomplete = true
				continue
			}
			tools[r.i] = r.tools
		case <-deadline.C:
			break wait
		}
	}
	for i, ok := range got {
		if !ok {
			log.Printf("mcp gateway: %s: tools/list did not return (serving cached tools)", grants[i].name)
			tools[i] = cachedTools(grants[i].name, grants[i].cache)
			incomplete = true
		}
	}
	return tools, incomplete
}

func cachedTools(server, raw string) []*mcp.Tool {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var ts []*mcp.Tool
	if err := json.Unmarshal([]byte(raw), &ts); err != nil {
		log.Printf("mcp gateway: %s: unreadable tools_cache: %v", server, err)
		return nil
	}
	return ts
}

// parseToolList decodes a disabled_tools column ("" = none).
func parseToolList(raw string) ([]string, error) {
	var ts []string
	if strings.TrimSpace(raw) == "" {
		return ts, nil
	}
	err := json.Unmarshal([]byte(raw), &ts)
	return ts, err
}

// forward returns the handler of one gateway tool: it re-checks access
// against the database (so a revoked tool is rejected even before the view
// is rebuilt), calls the upstream and logs the call.
func (g *Gateway) forward(v *view, rt route) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		label, ok, err := g.permitted(ctx, v.owner, rt.serverID, rt.tool)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams,
				Message: fmt.Sprintf("tool %q is not available", req.Params.Name)}
		}
		start := time.Now()
		res, err := g.m.Call(ctx, rt.serverID, rt.tool, req.Params.Arguments)
		success := err == nil && res != nil && !res.IsError
		g.d.Activity.Add(context.WithoutCancel(ctx), activity.KindMCPCall, rt.server+toolSep+rt.tool, callMessage(success),
			map[string]any{"server": rt.server, "tool": rt.tool, "owner": label,
				"durationMs": time.Since(start).Milliseconds(), "ok": success})
		if err != nil {
			return &mcp.CallToolResult{IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "aihead gateway: " + err.Error()}}}, nil
		}
		return res, nil
	}
}

func callMessage(ok bool) string {
	if ok {
		return "MCP tool call"
	}
	return "MCP tool call failed"
}

// permitted reports whether the owner may currently call tool on serverID.
func (g *Gateway) permitted(ctx context.Context, o owner, serverID, tool string) (label string, ok bool, err error) {
	label, grants, _, err := g.grants(ctx, o)
	if errors.Is(err, errGone) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	for _, gr := range grants {
		if gr.id == serverID {
			return label, !gr.hidden[tool], nil
		}
	}
	return label, false, nil
}

// grants resolves what the owner may use: its display label, the served
// servers (enabled, remote mode) with their hidden tools, and every server ID
// it references (so changes to an unserved one still trigger a rebuild).
func (g *Gateway) grants(ctx context.Context, o owner) (string, []grant, map[string]bool, error) {
	db := g.d.DB.SQL
	refs := map[string]bool{}
	var grants []grant
	add := func(id, name, mode string, enabled bool, serverDisabled, clientDisabled, cache string) {
		refs[id] = true
		if mode != ModeRemote || !enabled {
			return
		}
		hidden := map[string]bool{}
		for _, raw := range []string{serverDisabled, clientDisabled} {
			ts, err := parseToolList(raw)
			if err != nil {
				// Fail closed: without a readable disabled list we cannot
				// tell which tools are allowed, so serve none of them.
				log.Printf("mcp gateway: %s: unreadable disabled_tools for %s, not serving it: %v", name, o.key(), err)
				return
			}
			for _, t := range ts {
				hidden[t] = true
			}
		}
		grants = append(grants, grant{id: id, name: name, hidden: hidden, cache: cache})
	}
	switch o.kind {
	case OwnerClient:
		var label string
		err := db.QueryRowContext(ctx, `SELECT name FROM clients WHERE id=?`, o.id).Scan(&label)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, nil, errGone
		} else if err != nil {
			return "", nil, nil, err
		}
		rows, err := db.QueryContext(ctx, `SELECT s.id, s.name, s.mode, s.enabled, s.disabled_tools, cm.disabled_tools,
 s.tools_cache FROM client_mcp cm JOIN mcp_servers s ON s.id=cm.mcp_id WHERE cm.client_id=? ORDER BY s.name`, o.id)
		if err != nil {
			return "", nil, nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, name, mode, sd, cd, cache string
			var enabled bool
			if err := rows.Scan(&id, &name, &mode, &enabled, &sd, &cd, &cache); err != nil {
				return "", nil, nil, err
			}
			add(id, name, mode, enabled, sd, cd, cache)
		}
		return label, grants, refs, rows.Err()
	case OwnerDevice:
		var name string
		err := db.QueryRowContext(ctx, `SELECT name FROM devices WHERE id=? AND revoked=0`, o.id).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, nil, errGone
		} else if err != nil {
			return "", nil, nil, err
		}
		eff, err := assign.Effective(ctx, g.d.DB, o.id)
		if errors.Is(err, assign.ErrNotFound) {
			return "", nil, nil, errGone
		} else if err != nil {
			return "", nil, nil, err
		}
		for _, it := range eff[o.harness] {
			if it.Kind != assign.KindMCP {
				continue
			}
			var sname, mode, sd, cache string
			var enabled bool
			err := db.QueryRowContext(ctx, `SELECT name, mode, enabled, disabled_tools, tools_cache FROM mcp_servers
 WHERE id=?`, it.ID).Scan(&sname, &mode, &enabled, &sd, &cache)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			} else if err != nil {
				return "", nil, nil, err
			}
			add(it.ID, sname, mode, enabled, sd, "[]", cache)
		}
		return name + " (" + string(o.harness) + ")", grants, refs, nil
	}
	return "", nil, nil, errGone
}

// each calls fn for every cached view matching pred.
func (g *Gateway) each(pred func(*view) bool, fn func(*view)) {
	g.mu.Lock()
	var vs []*view
	for _, v := range g.views {
		if pred(v) {
			vs = append(vs, v)
		}
	}
	g.mu.Unlock()
	for _, v := range vs {
		fn(v)
	}
}

// deviceChanged rebuilds the device's views ("" = every view).
func (g *Gateway) deviceChanged(deviceID string) {
	g.each(func(v *view) bool {
		return deviceID == "" || v.owner.kind == OwnerDevice && v.owner.id == deviceID
	}, g.invalidate)
}

// serverChanged rebuilds the views that reference the server.
func (g *Gateway) serverChanged(serverID string) {
	g.each(func(v *view) bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.refs[serverID]
	}, g.invalidate)
}

// ClientChanged rebuilds the client's view after its access list, name or
// existence changed. Call it after the change is committed.
func (g *Gateway) ClientChanged(clientID string) {
	g.each(func(v *view) bool { return v.owner.kind == OwnerClient && v.owner.id == clientID }, g.invalidate)
}

// EndClientSessions closes the client's open gateway sessions (after its
// token was rotated); they must re-authenticate.
func (g *Gateway) EndClientSessions(clientID string) {
	g.each(func(v *view) bool { return v.owner.kind == OwnerClient && v.owner.id == clientID },
		func(v *view) { closeSessions(v.srv) })
}

// Close ends every open gateway session (call on shutdown so long-lived SSE
// streams do not hold up http.Server.Shutdown).
func (g *Gateway) Close() {
	g.each(func(*view) bool { return true }, func(v *view) { closeSessions(v.srv) })
}
