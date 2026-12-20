package mcpgw_test

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johannSo/ai-head/internal/server/mcpgw"
)

func toolNames(ts []*mcp.Tool) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Name)
	}
	slices.Sort(out)
	return out
}

// setVar overrides a package timing var for one test.
func setVar(t *testing.T, p *time.Duration, v time.Duration) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func TestStdioToolsAndCall(t *testing.T) {
	e := newEnv(t)
	t.Setenv("STDIOFAKE_CONTAINER", "from-container")
	t.Setenv("AIHEAD_TEST_SECRET", "hub-only")
	id := e.addServer("fake", "stdio", stdioFake, nil, map[string]string{"FAKE_SECRET": "s3cret"}, "", nil)
	m := e.s.MCP
	changed := make(chan string, 8)
	m.OnToolsChanged(func(id string) { changed <- id })
	ctx := context.Background()

	tools, err := m.Tools(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(toolNames(tools), ","); got != "add,echo,getenv,grow" {
		t.Fatalf("tools = %s", got)
	}
	if st, le := e.status(id); st != "ok" || le != "" {
		t.Fatalf("status = %q %q", st, le)
	}
	var cache []map[string]any
	var raw string
	e.s.DB.SQL.QueryRow(`SELECT tools_cache FROM mcp_servers WHERE id=?`, id).Scan(&raw)
	if err := json.Unmarshal([]byte(raw), &cache); err != nil || len(cache) != 4 || cache[0]["inputSchema"] == nil {
		t.Fatalf("tools_cache = %s", raw)
	}

	call := func(tool, args string) string {
		t.Helper()
		r, err := m.Call(ctx, id, tool, json.RawMessage(args))
		if err != nil {
			t.Fatalf("call %s: %v", tool, err)
		}
		return resultText(t, r)
	}
	if got := call("add", `{"a":2,"b":3}`); got != "5" {
		t.Fatalf("add = %q", got)
	}
	if got := call("getenv", `{"name":"FAKE_SECRET"}`); got != "s3cret" {
		t.Fatalf("server env = %q", got)
	}
	if got := call("getenv", `{"name":"STDIOFAKE_CONTAINER"}`); got != "from-container" {
		t.Fatalf("container env = %q", got)
	}
	if got := call("getenv", `{"name":"AIHEAD_TEST_SECRET"}`); got != "" {
		t.Fatalf("hub AIHEAD_* env leaked to the child: %q", got)
	}

	// Upstream tools/list_changed → cache refreshed → OnToolsChanged fired.
	for len(changed) > 0 {
		<-changed // from the first fetch (persisted cache was empty)
	}
	call("grow", `{}`)
	select {
	case got := <-changed:
		if got != id {
			t.Fatalf("changed id = %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnToolsChanged not fired after list_changed")
	}
	tools, _ = m.Tools(ctx, id)
	if !slices.Contains(toolNames(tools), "extra") {
		t.Fatalf("tools after grow = %v", toolNames(tools))
	}
	e.s.DB.SQL.QueryRow(`SELECT tools_cache FROM mcp_servers WHERE id=?`, id).Scan(&raw)
	if !strings.Contains(raw, `"extra"`) {
		t.Fatalf("tools_cache not refreshed: %s", raw)
	}
}

func TestToolsServedFromPersistedCache(t *testing.T) {
	e := newEnv(t)
	// A command that cannot start: tools must come from the persisted cache.
	id := e.addServer("cached", "stdio", "/nonexistent/aihead-test", nil, nil, "", nil)
	e.exec(`UPDATE mcp_servers SET status='ok', tools_cache=? WHERE id=?`,
		`[{"name":"t1","description":"d","inputSchema":{"type":"object"}}]`, id)
	tools, err := e.s.MCP.Tools(context.Background(), id)
	if err != nil || len(tools) != 1 || tools[0].Name != "t1" {
		t.Fatalf("tools=%v err=%v", toolNames(tools), err)
	}
}

func TestLocalAndDisabledNeverConnect(t *testing.T) {
	e := newEnv(t)
	id := e.addServer("loc", "stdio", stdioFake, nil, nil, "", nil)
	e.exec(`UPDATE mcp_servers SET mode='local' WHERE id=?`, id)
	if _, err := e.s.MCP.Tools(context.Background(), id); err != mcpgw.ErrLocal {
		t.Fatalf("local err = %v", err)
	}
	id2 := e.addServer("off", "stdio", stdioFake, nil, nil, "", nil)
	e.exec(`UPDATE mcp_servers SET enabled=0 WHERE id=?`, id2)
	if _, err := e.s.MCP.Call(context.Background(), id2, "echo", nil); err != mcpgw.ErrDisabled {
		t.Fatalf("disabled err = %v", err)
	}
	if _, err := e.s.MCP.Tools(context.Background(), "nope"); err != mcpgw.ErrNotFound {
		t.Fatalf("missing err = %v", err)
	}
}

func TestHTTPUpstreamWithHeader(t *testing.T) {
	url := httpUpstream(t, "Bearer up-secret")
	e := newEnv(t)
	good := e.addServer("web", "http", "", nil, nil, url, map[string]string{"Authorization": "Bearer up-secret"})
	bad := e.addServer("web-noauth", "http", "", nil, nil, url, nil)
	ctx := context.Background()

	tools, err := e.s.MCP.Tools(ctx, good)
	if err != nil || strings.Join(toolNames(tools), ",") != "echo" {
		t.Fatalf("tools=%v err=%v", toolNames(tools), err)
	}
	r, err := e.s.MCP.Call(ctx, good, "echo", json.RawMessage(`{"text":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := resultText(t, r); got != "http:hi" {
		t.Fatalf("echo = %q", got)
	}

	if _, err := e.s.MCP.Tools(ctx, bad); err == nil {
		t.Fatal("expected error without Authorization header")
	}
	if st, le := e.status(bad); st != "error" || le == "" {
		t.Fatalf("status = %q %q", st, le)
	}
}

func TestUpstreamCrashReconnects(t *testing.T) {
	setVar(t, &mcpgw.BackoffMin, time.Second)
	e := newEnv(t)
	t.Setenv("STDIOFAKE_CRASH_AFTER", "1")
	id := e.addServer("crashy", "stdio", stdioFake, nil, nil, "", nil)
	m := e.s.MCP
	ctx := context.Background()
	echo := func() (string, error) {
		r, err := m.Call(ctx, id, "echo", json.RawMessage(`{"text":"x"}`))
		if err != nil {
			return "", err
		}
		return resultText(t, r), nil
	}
	if got, err := echo(); err != nil || got != "x" {
		t.Fatalf("first call = %q %v", got, err)
	}
	if _, err := echo(); err == nil {
		t.Fatal("second call should fail: upstream crashed")
	}
	if st, le := e.status(id); st != "error" || le == "" {
		t.Fatalf("status after crash = %q %q", st, le)
	}
	// Within the backoff window the manager does not respawn.
	if _, err := echo(); err == nil || !strings.Contains(err.Error(), "retrying") {
		t.Fatalf("call during backoff: err=%v", err)
	}
	// After the backoff it reconnects (poll: timing under load varies).
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := echo()
		if err == nil && got == "x" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no reconnect after backoff: %q %v", got, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st, _ := e.status(id); st != "ok" {
		t.Fatalf("status after reconnect = %q", st)
	}
}

func TestListToolsTimeout(t *testing.T) {
	setVar(t, &mcpgw.ListTimeout, 500*time.Millisecond)
	e := newEnv(t)
	hang := e.addServer("hang", "stdio", stdioFake, nil, map[string]string{"STDIOFAKE_HANG_LIST": "1"}, "", nil)
	ok := e.addServer("fine", "stdio", stdioFake, nil, nil, "", nil)
	ctx := context.Background()

	done := make(chan error, 1)
	start := time.Now()
	go func() { _, err := e.s.MCP.Tools(ctx, hang); done <- err }()
	// A hanging upstream must not block other servers.
	if tools, err := e.s.MCP.Tools(ctx, ok); err != nil || len(tools) != 4 {
		t.Fatalf("healthy server: %v %v", toolNames(tools), err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if el := time.Since(start); el > 3*time.Second {
			t.Fatalf("timeout took %v", el)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Tools on hanging upstream did not time out")
	}
	if st, le := e.status(hang); st != "error" || !strings.Contains(le, "timed out") {
		t.Fatalf("status = %q %q", st, le)
	}
}

func TestIdleStdioStopped(t *testing.T) {
	setVar(t, &mcpgw.IdleTimeout, 200*time.Millisecond)
	e := newEnv(t)
	id := e.addServer("idle", "stdio", stdioFake, nil, nil, "", nil)
	ctx := context.Background()
	if _, err := e.s.MCP.Call(ctx, id, "echo", json.RawMessage(`{"text":"a"}`)); err != nil {
		t.Fatal(err)
	}
	if !e.s.MCP.Connected(id) {
		t.Fatal("should be connected after call")
	}
	deadline := time.Now().Add(3 * time.Second)
	for e.s.MCP.Connected(id) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if e.s.MCP.Connected(id) {
		t.Fatal("idle stdio upstream not stopped")
	}
	// Next use transparently reconnects.
	if _, err := e.s.MCP.Call(ctx, id, "echo", json.RawMessage(`{"text":"b"}`)); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(id); st == "error" {
		t.Fatal("idle stop must not mark the server as errored")
	}
}

// holdListener accepts TCP connections and never answers; it counts them.
func holdListener(t *testing.T) (url string, conns func() int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		for _, c := range held {
			c.Close()
		}
		mu.Unlock()
	})
	return "http://" + ln.Addr().String() + "/mcp", func() int { mu.Lock(); defer mu.Unlock(); return len(held) }
}

func TestHangingConnectBacksOff(t *testing.T) {
	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
	}{
		{"own timeout", func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }},
		{"caller deadline", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 300*time.Millisecond)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setVar(t, &mcpgw.ConnectTimeout, 300*time.Millisecond)
			e := newEnv(t)
			url, conns := holdListener(t) // after newEnv: its connections close before the manager shuts down
			id := e.addServer("hang", "http", "", nil, nil, url, nil)
			m := e.s.MCP

			ctx, cancel := tc.ctx()
			if _, err := m.Tools(ctx, id); err == nil || !strings.Contains(err.Error(), "timed out") {
				t.Fatalf("first call: %v", err)
			}
			cancel()
			dialed := conns() // one connect attempt may open more than one connection
			if dialed == 0 {
				t.Fatal("first call never dialed")
			}
			if st, le := e.status(id); st != "error" || !strings.Contains(le, "timed out") {
				t.Fatalf("status = %q %q", st, le)
			}
			// Later requests fail at once, without another connect attempt.
			for i := 0; i < 5; i++ {
				start := time.Now()
				_, err := m.Tools(context.Background(), id)
				if err == nil || !strings.Contains(err.Error(), "retrying in") {
					t.Fatalf("call %d during backoff: %v", i, err)
				}
				if el := time.Since(start); el > 100*time.Millisecond {
					t.Fatalf("call %d during backoff took %v", i, el)
				}
			}
			if n := conns(); n != dialed {
				t.Fatalf("%d connections after %d: every request rebuilt the connection", n, dialed)
			}
			// The UI's test button ignores the backoff and tries again.
			ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			if _, err := m.Refresh(ctx, id); err == nil {
				t.Fatal("refresh against a hanging upstream succeeded")
			}
			if n := conns(); n <= dialed {
				t.Fatalf("refresh did not try again (%d connections)", n)
			}
		})
	}
}
