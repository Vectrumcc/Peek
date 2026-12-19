package mcpgw

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/deps"
)

// Errors returned by Manager for servers it will not connect to.
var (
	ErrNotFound = errors.New("mcp server not found")
	ErrDisabled = errors.New("mcp server is disabled")
	ErrLocal    = errors.New("local mcp servers run on devices")
)

// Manager owns the hub-side connections to remote MCP servers. Upstreams are
// connected lazily on first use and reconnected with backoff after failures.
// Tool lists are cached in memory and persisted in mcp_servers.tools_cache.
type Manager struct {
	d      *deps.Deps
	ctx    context.Context // cancelled by Close; parent of background work
	cancel context.CancelFunc
	wg     sync.WaitGroup // background work

	mu        sync.Mutex
	closed    bool
	ups       map[string]*upstream
	listeners []func(serverID string)
}

// NewManager creates a manager reading mcp_servers from d.DB. Close it on shutdown.
func NewManager(d *deps.Deps) *Manager {
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{d: d, ctx: ctx, cancel: cancel, ups: map[string]*upstream{}}
}

// OnToolsChanged registers fn, called (synchronously, must not block) with a
// server ID whenever that server's tool list, disabled tools or availability
// may have changed.
func (m *Manager) OnToolsChanged(fn func(serverID string)) {
	m.mu.Lock()
	m.listeners = append(m.listeners, fn)
	m.mu.Unlock()
}

// NotifyToolsChanged fires the OnToolsChanged listeners for serverID.
func (m *Manager) NotifyToolsChanged(serverID string) { m.fire(serverID) }

func (m *Manager) fire(id string) {
	m.mu.Lock()
	ls := append([]func(string){}, m.listeners...)
	m.mu.Unlock()
	for _, fn := range ls {
		fn(id)
	}
}

// Tools returns the server's tools: the cached list if one is known (in memory
// or persisted with status ok), otherwise fetched from the upstream.
func (m *Manager) Tools(ctx context.Context, serverID string) ([]*mcp.Tool, error) {
	u, err := m.get(ctx, serverID)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	tools := u.tools
	u.mu.Unlock()
	if tools != nil {
		return tools, nil
	}
	return u.refresh(ctx)
}

// Refresh fetches the tool list from the upstream now, ignoring any cache and
// any running reconnect backoff (used by the UI's test button).
func (m *Manager) Refresh(ctx context.Context, serverID string) ([]*mcp.Tool, error) {
	u, err := m.get(ctx, serverID)
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	u.retryAt = time.Time{}
	u.mu.Unlock()
	return u.refresh(ctx)
}

// Call invokes tool on the server with raw JSON arguments.
func (m *Manager) Call(ctx context.Context, serverID, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	u, err := m.get(ctx, serverID)
	if err != nil {
		return nil, err
	}
	return u.call(ctx, tool, args)
}

// Connected reports whether the server currently has a live session.
func (m *Manager) Connected(serverID string) bool {
	m.mu.Lock()
	u := m.ups[serverID]
	m.mu.Unlock()
	return u != nil && u.connected()
}

// Reload drops the server's connection and in-memory state so the next use
// reads the stored config again, fires OnToolsChanged, and refreshes the tool
// list in the background if the server is enabled and remote. Call it after
// any change to the server row (including delete).
func (m *Manager) Reload(serverID string) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	u := m.ups[serverID]
	delete(m.ups, serverID)
	m.mu.Unlock()
	if u != nil {
		if !m.bg(func(context.Context) { u.close() }) {
			u.close()
		}
	}
	m.fire(serverID)
	m.bg(func(ctx context.Context) { m.Refresh(ctx, serverID) })
}

// Close stops all upstreams and waits for background work.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	ups := m.ups
	m.ups = nil
	m.mu.Unlock()
	m.cancel()
	var wg sync.WaitGroup
	for _, u := range ups {
		wg.Go(u.close)
	}
	wg.Wait()
	m.wg.Wait()
}

// bg runs f in a tracked goroutine; false if the manager is closed.
func (m *Manager) bg(f func(ctx context.Context)) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	m.wg.Go(func() { f(m.ctx) })
	return true
}

func (m *Manager) closeSession(cs *mcp.ClientSession) {
	if !m.bg(func(context.Context) { cs.Close() }) {
		cs.Close()
	}
}

// get returns the upstream for serverID, loading its config on first use.
func (m *Manager) get(ctx context.Context, id string) (*upstream, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if u := m.ups[id]; u != nil {
		m.mu.Unlock()
		return u, nil
	}
	m.mu.Unlock()

	u, err := m.load(ctx, id)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	if cur := m.ups[id]; cur != nil {
		return cur, nil
	}
	m.ups[id] = u
	return u, nil
}

func (m *Manager) load(ctx context.Context, id string) (*upstream, error) {
	var (
		cfg                                            serverConfig
		mode, args, envEnc, hdrEnc, cache, st, lastErr string
		enabled                                        bool
	)
	err := m.d.DB.SQL.QueryRowContext(ctx, `SELECT name, mode, transport, command, args, env_enc, url, headers_enc,
 enabled, tools_cache, status, last_error FROM mcp_servers WHERE id=?`, id).
		Scan(&cfg.Name, &mode, &cfg.Transport, &cfg.Command, &args, &envEnc, &cfg.URL, &hdrEnc, &enabled, &cache, &st, &lastErr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	if mode == ModeLocal {
		return nil, ErrLocal
	}
	if !enabled {
		return nil, ErrDisabled
	}
	cfg.ID = id
	json.Unmarshal([]byte(args), &cfg.Args)
	if cfg.Env, err = openMap(m.d, envEnc); err != nil {
		return nil, err
	}
	if cfg.Headers, err = openMap(m.d, hdrEnc); err != nil {
		return nil, err
	}
	u := &upstream{m: m, cfg: cfg, status: normStatus(st), statusMsg: lastErr, cacheJSON: cache}
	if u.status == StatusOK {
		var tools []*mcp.Tool
		if json.Unmarshal([]byte(cache), &tools) == nil {
			u.tools = tools
		}
	}
	return u, nil
}

func (m *Manager) saveStatus(id, status, msg string) {
	m.d.DB.SQL.ExecContext(context.Background(),
		`UPDATE mcp_servers SET status=?, last_error=? WHERE id=?`, status, msg, id)
}

func (m *Manager) saveTools(id, raw string) {
	m.d.DB.SQL.ExecContext(context.Background(), `UPDATE mcp_servers SET tools_cache=? WHERE id=?`, raw, id)
}

func (m *Manager) logError(name, msg string) {
	m.d.Activity.Add(context.Background(), activity.KindMCP, name, "MCP server error: "+msg, nil)
}

func openMap(d *deps.Deps, enc string) (map[string]string, error) {
	m := map[string]string{}
	if strings.TrimSpace(enc) == "" {
		return m, nil
	}
	if err := d.Box.OpenJSON(enc, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func sealMap(d *deps.Deps, m map[string]string) (string, error) {
	if len(m) == 0 {
		return "", nil
	}
	return d.Box.SealJSON(m)
}
