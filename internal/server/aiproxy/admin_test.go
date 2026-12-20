package aiproxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeSidecar is a stateful fake of the CLIProxyAPI management API and
// /v1/models. mgmt counts management requests.
type fakeSidecar struct {
	*httptest.Server
	mu      sync.Mutex
	mgmt    int
	lists   map[string]json.RawMessage // path -> stored PUT body
	log     []string
	status  int // management answer status; 0 = normal
	authSt  string
	deleted []string
}

func newFakeSidecar(t *testing.T) *fakeSidecar {
	f := &fakeSidecar{lists: map[string]json.RawMessage{}, authSt: "ok"}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p := r.URL.Path
		if p == "/healthz" {
			io.WriteString(w, `{"status":"ok"}`)
			return
		}
		if p == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"claude-x","owned_by":"anthropic"},{"id":"gpt-y","owned_by":"openai"}]}`)
			return
		}
		f.mgmt++
		f.log = append(f.log, r.Method+" "+p)
		if f.status != 0 {
			w.WriteHeader(f.status)
			io.WriteString(w, `{"error":"nope"}`)
			return
		}
		p = strings.TrimPrefix(strings.TrimPrefix(p, "/v0/management"), "/v8/management")
		switch {
		case p == "/credentials":
			io.WriteString(w, `{"files":[{"name":"claude-a@b.json","provider":"claude","email":"a@b","label":"A","status":"active","access_token_expires_at":"2026-12-31T00:00:00Z"}]}`)
		case p == "/auth-files" && r.Method == "DELETE":
			f.deleted = append(f.deleted, r.URL.Query().Get("name"))
			io.WriteString(w, `{"status":"ok"}`)
		case strings.HasPrefix(p, "/auth-files"):
			io.WriteString(w, `{"status":"ok"}`)
		case p == "/anthropic-auth-url":
			io.WriteString(w, `{"url":"https://claude.ai/oauth?x=1","state":"st1"}`)
		case p == "/get-auth-status":
			io.WriteString(w, `{"status":"`+f.authSt+`"}`)
		case p == "/oauth-callback", p == "/oauth-session":
			io.WriteString(w, `{"status":"ok"}`)
		default: // list endpoints: claude-api-key, oauth-model-alias, ...
			field := strings.TrimPrefix(p, "/")
			if r.Method == "PUT" {
				b, _ := io.ReadAll(r.Body)
				f.lists[p] = b
				io.WriteString(w, `{"status":"ok"}`)
				return
			}
			body := f.lists[p]
			if body == nil {
				body = json.RawMessage("null")
			}
			io.WriteString(w, `{"`+field+`":`+string(body)+`}`)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSidecar) mgmtCount() int { f.mu.Lock(); defer f.mu.Unlock(); return f.mgmt }

func TestAdminStatusAndAccounts(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)

	code, m, _ := e.api("GET", "/api/ai/status", "")
	if code != 200 || m["configured"] != true || m["healthy"] != false || m["error"] != "" || m["lastSync"] != nil {
		t.Fatalf("%d %v", code, m)
	}
	code, _, l := e.api("GET", "/api/ai/accounts", "")
	if code != 200 || len(l) != 1 {
		t.Fatalf("%d %v", code, l)
	}
	a := l[0].(map[string]any)
	if a["id"] != "claude-a@b.json" || a["provider"] != "claude" || a["email"] != "a@b" || a["expiresAt"].(float64) <= 0 || a["disabled"] != false {
		t.Fatalf("%v", a)
	}
	if code, m, _ := e.api("PATCH", "/api/ai/accounts/claude-a@b.json", `{"disabled":true}`); code != 200 || m["disabled"] != true {
		t.Fatalf("%d %v", code, m)
	}
	if code, _, _ := e.api("PATCH", "/api/ai/accounts/x", `{}`); code != 400 {
		t.Fatalf("patch without disabled: %d", code)
	}
	if code, _, _ := e.api("POST", "/api/ai/accounts/claude-a@b.json/refresh", ""); code != 200 {
		t.Fatal(code)
	}
	if code, _, _ := e.api("DELETE", "/api/ai/accounts/claude-a@b.json", ""); code != 204 {
		t.Fatal(code)
	}
	if len(f.deleted) != 1 || f.deleted[0] != "claude-a@b.json" {
		t.Fatalf("%v", f.deleted)
	}
	if n := Status(e.d).AccountsCount; n != 1 { // fake still lists one credential
		t.Fatalf("accounts count not refreshed: %d", n)
	}
	var n int
	e.d.DB.SQL.QueryRow(`SELECT COUNT(*) FROM activity WHERE kind='ai'`).Scan(&n)
	if n != 3 {
		t.Fatalf("activity entries %d, want 3 (disable, refresh, delete)", n)
	}
}

func TestLoginFlow(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)

	code, m, _ := e.api("POST", "/api/ai/login", `{"provider":"claude"}`)
	if code != 200 || m["state"] != "st1" || !strings.HasPrefix(m["url"].(string), "https://claude.ai/") {
		t.Fatalf("%d %v", code, m)
	}
	code, m, _ = e.api("POST", "/api/ai/login/callback", `{"provider":"claude","state":"st1","redirectUrl":"http://localhost:54545/callback?code=abc&state=st1"}`)
	if code != 200 || m["status"] != "ok" {
		t.Fatalf("%d %v", code, m)
	}
	code, m, _ = e.api("POST", "/api/ai/login/callback", `{"provider":"claude","state":"st1","redirectUrl":"http://localhost:1/callback?error=access_denied"}`)
	if code != 200 {
		t.Fatalf("error param must be accepted: %d %v", code, m)
	}
	code, m, _ = e.api("GET", "/api/ai/login/status?state=st1", "")
	if code != 200 || m["status"] != "ok" || m["error"] != "" {
		t.Fatalf("%d %v", code, m)
	}
	if code, _, _ := e.api("DELETE", "/api/ai/login/st1", ""); code != 204 {
		t.Fatal(code)
	}
}

func TestLoginCallbackRejectsGarbage(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)
	for _, u := range []string{"", "hello", "http://localhost:1/callback", "http://localhost:1/callback?state=x", "/callback?code=1", "ftp://h/?code=1"} {
		b, _ := json.Marshal(map[string]string{"provider": "claude", "state": "st1", "redirectUrl": u})
		code, m, _ := e.api("POST", "/api/ai/login/callback", string(b))
		if code != 400 || !strings.Contains(m["error"].(string), "doesn't look like the sign-in address") {
			t.Fatalf("%q: %d %v", u, code, m)
		}
	}
	if n := f.mgmtCount(); n != 0 {
		t.Fatalf("sidecar contacted %d times", n)
	}
}

func TestLoginUnknownProvider400(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)
	if code, _, _ := e.api("POST", "/api/ai/login", `{"provider":"nope"}`); code != 400 {
		t.Fatal(code)
	}
	if code, _, _ := e.api("POST", "/api/ai/login/callback", `{"provider":"nope","state":"s","redirectUrl":"http://x/?code=1"}`); code != 400 {
		t.Fatal(code)
	}
	if f.mgmtCount() != 0 {
		t.Fatal("sidecar contacted")
	}
}

func TestProviderKeys(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)

	code, m, _ := e.api("POST", "/api/ai/provider-keys", `{"kind":"claude","apiKey":"sk-ant-secret1234","models":[{"name":"claude-opus","alias":" opus "},{"name":""}]}`)
	if code != 201 || m["keyMasked"] != "••••1234" || m["kind"] != "claude" {
		t.Fatalf("%d %v", code, m)
	}
	id := m["id"].(string)
	if !strings.HasPrefix(id, "claude-") || len(id) != len("claude-")+12 {
		t.Fatalf("id %q", id)
	}
	code, m, _ = e.api("POST", "/api/ai/provider-keys", `{"kind":"openai-compat","name":"or","baseUrl":"https://openrouter.ai/api/v1/","apiKey":"sk-or-zzzz9999"}`)
	if code != 201 || m["baseUrl"] != "https://openrouter.ai/api/v1" || m["name"] != "or" {
		t.Fatalf("%d %v", code, m)
	}
	id2 := m["id"].(string)

	// A second key of the same kind keeps the first (read-modify-write).
	if code, _, _ := e.api("POST", "/api/ai/provider-keys", `{"kind":"claude","apiKey":"sk-ant-other5678"}`); code != 201 {
		t.Fatal(code)
	}
	_, _, l := e.api("GET", "/api/ai/provider-keys", "")
	if len(l) != 3 {
		t.Fatalf("%v", l)
	}
	first := l[0].(map[string]any)
	ms := first["models"].([]any)
	if first["id"] != id || len(ms) != 1 || ms[0].(map[string]any)["alias"] != "opus" {
		t.Fatalf("%v", first)
	}

	for _, body := range []string{
		`{"kind":"bogus","apiKey":"k"}`,
		`{"kind":"claude"}`,
		`{"kind":"openai-compat","apiKey":"k","baseUrl":"https://x"}`,
		`{"kind":"openai-compat","apiKey":"k","name":"n"}`,
		`{"kind":"openai-compat","apiKey":"k","name":"n","baseUrl":"ftp://x"}`,
		`{"kind":"claude","apiKey":"k","baseUrl":"nope"}`,
	} {
		if code, _, _ := e.api("POST", "/api/ai/provider-keys", body); code != 400 {
			t.Fatalf("%s: %d", body, code)
		}
	}

	if code, _, _ := e.api("DELETE", "/api/ai/provider-keys/"+id2, ""); code != 204 {
		t.Fatal(code)
	}
	if code, _, _ := e.api("DELETE", "/api/ai/provider-keys/"+id2, ""); code != 404 {
		t.Fatalf("second delete: %d", code)
	}
	if code, _, _ := e.api("DELETE", "/api/ai/provider-keys/garbage", ""); code != 404 {
		t.Fatal(code)
	}
	_, _, l = e.api("GET", "/api/ai/provider-keys", "")
	if len(l) != 2 {
		t.Fatalf("%v", l)
	}
}

func TestProviderKeysNeverReturnPlaintext(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)
	const secret = "sk-ant-PLAINTEXT-SECRET-1234"
	for _, req := range [][2]string{
		{"POST", `{"kind":"claude","apiKey":"` + secret + `"}`},
		{"GET", ""},
	} {
		httpReq, _ := http.NewRequest(req[0], e.srv.URL+"/api/ai/provider-keys", strings.NewReader(req[1]))
		resp, err := http.DefaultClient.Do(httpReq)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(raw), secret) || !strings.Contains(string(raw), "••••1234") {
			t.Fatalf("%s: %s", req[0], raw)
		}
	}
	var n int
	e.d.DB.SQL.QueryRow(`SELECT COUNT(*) FROM activity WHERE message LIKE ? OR subject LIKE ?`, "%"+secret+"%", "%"+secret+"%").Scan(&n)
	if n != 0 {
		t.Fatal("secret in activity")
	}
}

func TestModelsWithPrices(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)
	e.d.DB.SQL.Exec(`INSERT INTO ai_prices(model,input_price,output_price) VALUES('claude-x',3,15)
		ON CONFLICT(model) DO UPDATE SET input_price=3, output_price=15`)
	e.d.DB.SQL.Exec(`DELETE FROM ai_prices WHERE model='gpt-y'`)
	code, _, l := e.api("GET", "/api/ai/models", "")
	if code != 200 || len(l) != 2 {
		t.Fatalf("%d %v", code, l)
	}
	byID := map[string]map[string]any{}
	for _, x := range l {
		x := x.(map[string]any)
		byID[x["id"].(string)] = x
	}
	p := byID["claude-x"]["price"].(map[string]any)
	if p["input"].(float64) != 3 || p["output"].(float64) != 15 || byID["claude-x"]["ownedBy"] != "anthropic" {
		t.Fatalf("%v", byID["claude-x"])
	}
	if byID["gpt-y"]["price"] != nil {
		t.Fatalf("%v", byID["gpt-y"])
	}
}

func TestAliases(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)
	code, m, _ := e.api("PUT", "/api/ai/aliases", `{"claude":[{"name":" claude-opus-4 ","alias":" opus ","fork":true},{"name":"","alias":"x"},{"name":"y","alias":""}],"codex":[]}`)
	if code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	if _, has := m["codex"]; has || len(m["claude"].([]any)) != 1 {
		t.Fatalf("%v", m)
	}
	code, m, _ = e.api("GET", "/api/ai/aliases", "")
	c := m["claude"].([]any)[0].(map[string]any)
	if code != 200 || c["name"] != "claude-opus-4" || c["alias"] != "opus" || c["fork"] != true {
		t.Fatalf("%d %v", code, m)
	}
}

func TestAliasesForkDefaultsToTrue(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)
	code, m, _ := e.api("PUT", "/api/ai/aliases", `{"claude":[{"name":"a","alias":"x"},{"name":"b","alias":"y","fork":false},{"name":"c","alias":"z","fork":true}]}`)
	if code != 200 {
		t.Fatalf("%d %v", code, m)
	}
	code, m, _ = e.api("GET", "/api/ai/aliases", "")
	l := m["claude"].([]any)
	fork := func(i int) any { return l[i].(map[string]any)["fork"] }
	if code != 200 || len(l) != 3 || fork(0) != true || fork(1) != nil || fork(2) != true {
		t.Fatalf("%d %v", code, m)
	}
}

func TestAliasesDuplicate400(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)
	code, _, _ := e.api("PUT", "/api/ai/aliases", `{"claude":[{"name":"a","alias":"x"},{"name":"b","alias":" X "}]}`)
	if code != 400 {
		t.Fatal(code)
	}
	// Same alias in different channels is fine.
	code, _, _ = e.api("PUT", "/api/ai/aliases", `{"claude":[{"name":"a","alias":"x"}],"codex":[{"name":"b","alias":"x"}]}`)
	if code != 200 {
		t.Fatal(code)
	}
}

func TestAdminSidecarDown503(t *testing.T) {
	e := newEnv(t) // d.AI nil: not configured
	for _, r := range [][2]string{{"GET", "/api/ai/accounts"}, {"GET", "/api/ai/provider-keys"}, {"GET", "/api/ai/models"}, {"GET", "/api/ai/aliases"}} {
		if code, m, _ := e.api(r[0], r[1], ""); code != 503 || m["error"] == nil {
			t.Fatalf("%v: %d %v", r, code, m)
		}
	}
	// Configured but unreachable.
	f := newFakeSidecar(t)
	e.useSidecar(f.URL)
	f.Close()
	for _, r := range [][2]string{{"GET", "/api/ai/accounts"}, {"GET", "/api/ai/provider-keys"}, {"GET", "/api/ai/models"}, {"GET", "/api/ai/aliases"}, {"POST", "/api/ai/login"}} {
		body := ""
		if r[1] == "/api/ai/login" {
			body = `{"provider":"claude"}`
		}
		if code, _, _ := e.api(r[0], r[1], body); code != 503 {
			t.Fatalf("%v: %d", r, code)
		}
	}
}

func TestAdminUnauthorized502(t *testing.T) {
	e := newEnv(t)
	f := newFakeSidecar(t)
	f.status = 401
	e.useSidecar(f.URL)
	code, m, _ := e.api("GET", "/api/ai/accounts", "")
	if code != 502 || m["error"] != MgmtRejected {
		t.Fatalf("%d %v", code, m)
	}
	if n := f.mgmtCount(); n != 1 {
		t.Fatalf("requests %d", n)
	}
	// Latched: more admin calls make no request and the status shows it.
	for _, r := range [][2]string{{"GET", "/api/ai/accounts"}, {"GET", "/api/ai/aliases"}, {"GET", "/api/ai/provider-keys"}, {"DELETE", "/api/ai/accounts/x"}} {
		code, m, _ := e.api(r[0], r[1], "")
		if code != 502 || m["error"] != MgmtRejected {
			t.Fatalf("%v: %d %v", r, code, m)
		}
	}
	if n := f.mgmtCount(); n != 1 {
		t.Fatalf("latched calls contacted the sidecar: %d", n)
	}
	_, m, _ = e.api("GET", "/api/ai/status", "")
	if m["error"] != MgmtRejected || m["healthy"] != false || m["configured"] != true {
		t.Fatalf("%v", m)
	}
}

func TestStatusReportsSetupError(t *testing.T) {
	e := newEnv(t) // d.AI nil, as after a failed setupSidecar
	SetSetupError(e.d, "sidecar setup failed: write config: boom")
	_, m, _ := e.api("GET", "/api/ai/status", "")
	if m["configured"] != true || m["healthy"] != false || m["error"] != "sidecar setup failed: write config: boom" {
		t.Fatalf("%v", m)
	}
	if code, m, _ := e.api("GET", "/api/ai/accounts", ""); code != 503 || m["error"] != "sidecar setup failed: write config: boom" {
		t.Fatalf("%d %v", code, m)
	}
}
