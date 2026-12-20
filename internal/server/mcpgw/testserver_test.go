package mcpgw_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/johannSo/ai-head/internal/server"
)

// stdioFake is the path of the built testdata/stdiofake binary.
var stdioFake string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mcpgw-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	stdioFake = filepath.Join(dir, "stdiofake")
	cmd := exec.Command("go", "build", "-o", stdioFake, "./testdata/stdiofake")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build stdiofake:", err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type echoIn struct {
	Text string `json:"text"`
}

// httpUpstream starts an in-process streamable-HTTP MCP server with one tool
// (echo). Requests without the Authorization header wantAuth get 401. Create
// it before newEnv so the manager (and its SSE stream) closes first.
func httpUpstream(t *testing.T, wantAuth string) string {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{Name: "httpfake", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "echo", Description: "Echo text back"},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "http:" + in.Text}}}, nil, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != wantAuth {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { ts.CloseClientConnections(); ts.Close() })
	return ts.URL + "/mcp"
}

type env struct {
	t      *testing.T
	s      *server.Server
	ts     *httptest.Server
	cookie *http.Cookie
}

func newEnv(t *testing.T) *env {
	t.Helper()
	s, err := server.New(server.Config{DataDir: t.TempDir(), DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.MCP.Close(); s.DB.SQL.Close() })
	e := &env{t: t, s: s, ts: ts}
	resp, _ := e.do("POST", "/api/setup", `{"username":"owner","password":"supersecret","setupCode":"`+s.SetupCode()+`"}`)
	for _, c := range resp.Cookies() {
		if c.Name == "aihead_session" {
			e.cookie = c
		}
	}
	if e.cookie == nil {
		t.Fatal("no session cookie")
	}
	return e
}

func (e *env) do(method, path, body string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if e.cookie != nil {
		req.AddCookie(e.cookie)
		req.Header.Set("X-Requested-With", "aihead")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// json performs a request, asserts the status and decodes the body into out (if non-nil).
func (e *env) json(method, path, body string, want int, out any) string {
	e.t.Helper()
	resp, b := e.do(method, path, body)
	if resp.StatusCode != want {
		e.t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, want, b)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(b), out); err != nil {
			e.t.Fatalf("decode %s: %v", b, err)
		}
	}
	return b
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.s.DB.SQL.Exec(q, args...); err != nil {
		e.t.Fatal(err)
	}
}

// addServer inserts an mcp_servers row directly (no manager reload) and returns its id.
func (e *env) addServer(name, transport, command string, args []string, envs map[string]string, url string, headers map[string]string) string {
	e.t.Helper()
	seal := func(m map[string]string) string {
		if len(m) == 0 {
			return ""
		}
		s, err := e.s.Box.SealJSON(m)
		if err != nil {
			e.t.Fatal(err)
		}
		return s
	}
	a, _ := json.Marshal(append([]string{}, args...))
	id := "mcp-" + name
	e.exec(`INSERT INTO mcp_servers(id,name,mode,transport,command,args,env_enc,url,headers_enc,created_at,updated_at)
VALUES(?,?,'remote',?,?,?,?,?,?,1,1)`, id, name, transport, command, string(a), seal(envs), url, seal(headers))
	return id
}

func (e *env) status(id string) (status, lastErr string) {
	e.t.Helper()
	if err := e.s.DB.SQL.QueryRow(`SELECT status, last_error FROM mcp_servers WHERE id=?`, id).Scan(&status, &lastErr); err != nil {
		e.t.Fatal(err)
	}
	return
}

func resultText(t *testing.T, r *mcp.CallToolResult) string {
	t.Helper()
	if r == nil || len(r.Content) == 0 {
		t.Fatalf("empty result %+v", r)
	}
	tc, ok := r.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content %T", r.Content[0])
	}
	return tc.Text
}
