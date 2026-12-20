package aiproxy

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestChatStreamInjectsIncludeUsage(t *testing.T) {
	e := newEnv(t)
	var bodies []map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		io.WriteString(w, `{}`)
	}))
	defer up.Close()
	p := e.provider("oa", "openai", up.URL, "k", 1)
	e.model(p, "gpt", "", 0, 0)
	for _, body := range []string{
		`{"model":"gpt","stream":true,"temperature":0.5,"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"gpt","stream":true,"stream_options":{"include_usage":false}}`,
		`{"model":"gpt","stream":false}`,
		`{"model":"gpt"}`,
	} {
		resp := e.post("/v1/chat/completions", body, nil)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	if len(bodies) != 4 {
		t.Fatalf("got %d upstream requests", len(bodies))
	}
	so, _ := bodies[0]["stream_options"].(map[string]any)
	msgs, _ := bodies[0]["messages"].([]any)
	if so == nil || so["include_usage"] != true || bodies[0]["temperature"] != 0.5 || len(msgs) != 1 || bodies[0]["stream"] != true {
		t.Fatalf("streamed body = %v", bodies[0])
	}
	if so, _ := bodies[1]["stream_options"].(map[string]any); so["include_usage"] != false {
		t.Fatalf("client stream_options overridden: %v", bodies[1])
	}
	for _, b := range bodies[2:] {
		if _, ok := b["stream_options"]; ok {
			t.Fatalf("non-stream got stream_options: %v", b)
		}
	}
}

func TestResponsesFailedAndIncomplete(t *testing.T) {
	e := newEnv(t)
	events := map[string]string{
		"failed":     `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"boom"},"usage":{"input_tokens":7,"output_tokens":1}}}`,
		"incomplete": `{"type":"response.incomplete","response":{"status":"incomplete","error":null,"incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":9,"output_tokens":4}}}`,
		"error":      `{"type":"error","code":"rate_limit","message":"slow down"}`,
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Model string }
		json.NewDecoder(r.Body).Decode(&b)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: x\ndata: %s\n\n", events[b.Model])
	}))
	defer up.Close()
	p := e.provider("rs", "openai", up.URL, "k", 1)
	for _, m := range []string{"failed", "incomplete", "error"} {
		e.model(p, m, "", 1, 1)
		resp := e.post("/v1/responses", `{"model":"`+m+`","stream":true}`, nil)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	rows := map[string]uRow{}
	for _, u := range e.usageRows(3) {
		rows[u.Model] = u
	}
	if u := rows["failed"]; u.Status != "error" {
		t.Fatalf("failed: %+v", u)
	}
	if u := rows["incomplete"]; u.Status != "ok" || u.In != 9 || u.Out != 4 {
		t.Fatalf("incomplete: %+v", u)
	}
	if u := rows["error"]; u.Status != "error" {
		t.Fatalf("error: %+v", u)
	}
}

func TestQueryStringForwarded(t *testing.T) {
	e := newEnv(t)
	var q string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.RawQuery
		io.WriteString(w, `{}`)
	}))
	defer up.Close()
	p := e.provider("an", "anthropic", up.URL, "k", 1)
	e.model(p, "claude", "", 0, 0)
	resp := e.post("/v1/messages?beta=true", `{"model":"claude"}`, nil)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if q != "beta=true" {
		t.Fatalf("query = %q", q)
	}
}

func TestInvalidUpstreamURLIs502(t *testing.T) {
	e := newEnv(t)
	p := e.provider("bad", "openai", "http://[::1", "k", 1) // unparseable once joined
	e.model(p, "gpt", "", 0, 0)
	resp := e.post("/v1/chat/completions", `{"model":"gpt"}`, nil)
	defer resp.Body.Close()
	var b struct {
		Error struct{ Message, Type string }
	}
	json.NewDecoder(resp.Body).Decode(&b)
	if resp.StatusCode != http.StatusBadGateway || b.Error.Message == "" || b.Error.Type != "api_error" {
		t.Fatalf("%d %+v", resp.StatusCode, b)
	}
	if u := e.usageRows(1)[0]; u.Status != "error" {
		t.Fatalf("usage %+v", u)
	}
}

func TestAnthropicCacheTokensPriced(t *testing.T) {
	e := newEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":200,\"cache_creation_input_tokens\":100,\"cache_read_input_tokens\":1000,\"output_tokens\":1}}}\n\n")
		io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":50}}\n\n")
	}))
	defer up.Close()
	p := e.provider("an", "anthropic", up.URL, "k", 1)
	e.model(p, "claude", "", 3, 15)
	resp := e.post("/v1/messages", `{"model":"claude","stream":true}`, nil)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	u := e.usageRows(1)[0]
	want := (200*3.0 + 100*3*1.25 + 1000*3*0.1 + 50*15.0) / 1e6
	if u.In != 1300 || u.Out != 50 || math.Abs(u.Cost-want) > 1e-12 {
		t.Fatalf("usage %+v, want cost %v", u, want)
	}
}

func TestPassthroughProviderFallback(t *testing.T) {
	e := newEnv(t)
	var hit, model string
	mk := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b struct{ Model string }
			json.NewDecoder(r.Body).Decode(&b)
			hit, model = name, b.Model
			io.WriteString(w, `{"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
		}))
	}
	listed, pass1, pass2, anth := mk("listed"), mk("pass1"), mk("pass2"), mk("anth")
	defer listed.Close()
	defer pass1.Close()
	defer pass2.Close()
	defer anth.Close()
	pl := e.provider("listed", "openai", listed.URL, "k", 1)
	e.model(pl, "gpt-known", "", 1, 1)

	// No pass-through provider yet: unknown model is a 404.
	resp := e.post("/v1/chat/completions", `{"model":"gpt-other"}`, nil)
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("status %d", resp.StatusCode)
	}

	code, m, _ := e.api("POST", "/api/ai/providers", `{"name":"p2","kind":"openai","baseUrl":"`+pass2.URL+`","priority":5,"passthrough":true}`)
	if code != 201 || m["passthrough"] != true {
		t.Fatalf("create %d %v", code, m)
	}
	code, m, _ = e.api("POST", "/api/ai/providers", `{"name":"p1","kind":"openai","baseUrl":"`+pass1.URL+`","priority":2,"passthrough":true}`)
	if code != 201 {
		t.Fatalf("create %d %v", code, m)
	}
	p1 := m["id"].(string)
	e.api("POST", "/api/ai/providers", `{"name":"an","kind":"anthropic","baseUrl":"`+anth.URL+`","priority":0,"passthrough":true}`)
	if code, m, _ := e.api("POST", "/api/ai/providers", `{"name":"plain","kind":"openai"}`); code != 201 || m["passthrough"] != false {
		t.Fatalf("default passthrough: %v", m)
	}

	resp = e.post("/v1/chat/completions", `{"model":"gpt-other"}`, nil)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || hit != "pass1" || model != "gpt-other" {
		t.Fatalf("status %d hit %s model %s", resp.StatusCode, hit, model)
	}
	// A listed model never goes to pass-through providers.
	resp = e.post("/v1/chat/completions", `{"model":"gpt-known"}`, nil)
	resp.Body.Close()
	if hit != "listed" {
		t.Fatalf("hit %s", hit)
	}
	for _, u := range e.usageRows(2) {
		if u.Model == "gpt-other" && (u.Cost != 0 || u.In != 10 || u.Provider != p1) {
			t.Fatalf("passthrough usage %+v", u)
		}
	}

	// Patch off: next pass-through provider by priority.
	if code, m, _ := e.api("PATCH", "/api/ai/providers/"+p1, `{"passthrough":false}`); code != 200 || m["passthrough"] != false {
		t.Fatalf("patch %d %v", code, m)
	}
	resp = e.post("/v1/chat/completions", `{"model":"gpt-other"}`, nil)
	resp.Body.Close()
	if hit != "pass2" {
		t.Fatalf("hit %s", hit)
	}
	_, _, list := e.api("GET", "/api/ai/providers", "")
	if len(list) != 5 {
		t.Fatalf("list %v", list)
	}
}

func TestCrossHostRedirectNotFollowed(t *testing.T) {
	e := newEnv(t)
	var leaked bool
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = true
		io.WriteString(w, `{}`)
	}))
	defer evil.Close()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+"/messages", http.StatusTemporaryRedirect)
	}))
	defer up.Close()
	p := e.provider("an", "anthropic", up.URL, "sk-secret", 1)
	e.model(p, "claude", "", 0, 0)
	resp := e.post("/v1/messages", `{"model":"claude"}`, nil)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if leaked || resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("leaked=%v status=%d", leaked, resp.StatusCode)
	}
}

func TestDeleteKeyNotifiesDevice(t *testing.T) {
	e := newEnv(t)
	ch, unsub := e.d.Events.Subscribe("d1")
	defer unsub()
	var id string
	if err := e.d.DB.SQL.QueryRow(`SELECT id FROM ai_keys WHERE device_id='d1'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := e.api("DELETE", "/api/ai/keys/"+id, ""); code != 204 {
		t.Fatalf("delete %d", code)
	}
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("device not notified")
	}
}
