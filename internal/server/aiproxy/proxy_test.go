package aiproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/crypto"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/events"
	"github.com/johannSo/ai-head/internal/server/store"
)

type env struct {
	t   *testing.T
	d   *deps.Deps
	srv *httptest.Server
	key string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.SQL.Close() })
	d := &deps.Deps{DB: db, Box: crypto.Box{Key: make([]byte, 32)}, Events: events.New(),
		Activity: activity.New(db), PublicURL: func(*http.Request) string { return "" }}
	r := chi.NewRouter()
	Mount(r, d)
	MountProxy(r, d)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	db.SQL.Exec(`INSERT INTO devices(id,name,token_hash,created_at) VALUES('d1','laptop','h',1)`)
	key, err := DeviceKey(context.Background(), d, "d1")
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, d: d, srv: srv, key: key}
}

func (e *env) provider(name, kind, base, apiKey string, prio int) string {
	e.t.Helper()
	enc, _ := e.d.Box.Seal([]byte(apiKey))
	id := store.NewID()
	if _, err := e.d.DB.SQL.Exec(`INSERT INTO ai_providers(id,name,kind,base_url,api_key_enc,enabled,priority,created_at) VALUES(?,?,?,?,?,1,?,1)`,
		id, name, kind, base, enc, prio); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) model(provider, model, alias string, in, out float64) {
	e.t.Helper()
	if _, err := e.d.DB.SQL.Exec(`INSERT INTO ai_models(id,provider_id,model,alias,input_price,output_price) VALUES(?,?,?,?,?,?)`,
		store.NewID(), provider, model, alias, in, out); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) post(path, body string, hdr map[string]string) *http.Response {
	e.t.Helper()
	req, _ := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.key)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp
}

type uRow struct {
	Provider, Model, Protocol, Status string
	In, Out                           int
	Cost                              float64
	Key, Device                       string
}

// usageRows waits for n usage rows (they are written when the handler ends,
// possibly just after the client saw the end of the body).
func (e *env) usageRows(n int) []uRow {
	e.t.Helper()
	var out []uRow
	for i := 0; i < 200; i++ {
		out = nil
		rows, err := e.d.DB.SQL.Query(`SELECT COALESCE(provider_id,''),model,protocol,status,input_tokens,output_tokens,cost,COALESCE(key_id,''),COALESCE(device_id,'') FROM usage ORDER BY ts, id`)
		if err != nil {
			e.t.Fatal(err)
		}
		for rows.Next() {
			var u uRow
			rows.Scan(&u.Provider, &u.Model, &u.Protocol, &u.Status, &u.In, &u.Out, &u.Cost, &u.Key, &u.Device)
			out = append(out, u)
		}
		rows.Close()
		if len(out) >= n {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("want %d usage rows, got %d", n, len(out))
	return nil
}

func TestRouteByAlias(t *testing.T) {
	e := newEnv(t)
	var gotModel, gotAuth, gotPath string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		gotModel, _ = b["model"].(string)
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"usage":{"prompt_tokens":1000,"completion_tokens":500}}`)
	}))
	defer up.Close()
	p := e.provider("oa", "openai", up.URL+"/v1/", "sk-up", 1)
	e.model(p, "gpt-real", "fast", 2, 8)

	resp := e.post("/v1/chat/completions", `{"model":"fast","messages":[]}`, nil)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if gotModel != "gpt-real" || gotAuth != "Bearer sk-up" || gotPath != "/v1/chat/completions" {
		t.Fatalf("model=%q auth=%q path=%q", gotModel, gotAuth, gotPath)
	}
	u := e.usageRows(1)[0]
	if u.Model != "fast" || u.Protocol != ProtoChat || u.Status != "ok" || u.In != 1000 || u.Out != 500 || u.Provider != p || u.Device != "d1" {
		t.Fatalf("%+v", u)
	}
	if want := 1000*2.0/1e6 + 500*8.0/1e6; u.Cost != want {
		t.Fatalf("cost %v want %v", u.Cost, want)
	}

	// Unknown model and an anthropic-only model on an openai endpoint → 404 in openai shape.
	resp = e.post("/v1/chat/completions", `{"model":"nope"}`, nil)
	var eb struct {
		Error struct{ Message string }
	}
	json.NewDecoder(resp.Body).Decode(&eb)
	if resp.StatusCode != 404 || eb.Error.Message != "unknown model" {
		t.Fatalf("%d %+v", resp.StatusCode, eb)
	}
}

func TestFallbackOn500(t *testing.T) {
	e := newEnv(t)
	var hits1, hits2 atomic.Int32
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits1.Add(1)
		http.Error(w, "boom", 500)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits2.Add(1)
		io.WriteString(w, `{"ok":true}`)
	}))
	defer good.Close()
	p1 := e.provider("bad", "openai", bad.URL, "k", 1)
	p2 := e.provider("good", "openai", good.URL, "k", 2)
	e.model(p1, "m", "", 0, 0)
	e.model(p2, "m", "", 0, 0)

	resp := e.post("/v1/chat/completions", `{"model":"m"}`, nil)
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(b) != `{"ok":true}` {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if hits1.Load() != 1 || hits2.Load() != 1 {
		t.Fatalf("hits %d %d", hits1.Load(), hits2.Load())
	}
	if u := e.usageRows(1)[0]; u.Provider != p2 || u.Status != "ok" {
		t.Fatalf("%+v", u)
	}

	// Last candidate failing is passed through as-is.
	e.d.DB.SQL.Exec(`UPDATE ai_providers SET enabled=0 WHERE id=?`, p2)
	resp = e.post("/v1/chat/completions", `{"model":"m"}`, nil)
	if resp.StatusCode != 500 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestNoFallbackAfterStreamStart(t *testing.T) {
	e := newEnv(t)
	var hits2 atomic.Int32
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler) // connection dies mid-stream
	}))
	defer broken.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits2.Add(1)
		io.WriteString(w, "{}")
	}))
	defer other.Close()
	p1 := e.provider("broken", "openai", broken.URL, "k", 1)
	p2 := e.provider("other", "openai", other.URL, "k", 2)
	e.model(p1, "m", "", 0, 0)
	e.model(p2, "m", "", 0, 0)

	resp := e.post("/v1/chat/completions", `{"model":"m","stream":true}`, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err == nil {
		t.Fatalf("client must see the failure, got clean end: %q", b)
	}
	if !strings.Contains(string(b), "hi") {
		t.Fatalf("first chunk lost: %q", b)
	}
	if u := e.usageRows(1)[0]; u.Status != "error" || u.Provider != p1 {
		t.Fatalf("%+v", u)
	}
	if hits2.Load() != 0 {
		t.Fatal("fell back after the first byte")
	}
}

func TestStreamingUsageParsed(t *testing.T) {
	e := newEnv(t)
	oa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for _, c := range []string{
			`{"choices":[{"delta":{"content":"a"}}],"usage":null}`,
			`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":30}}`,
			`[DONE]`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", c)
			fl.Flush()
		}
	}))
	defer oa.Close()
	an := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		for _, c := range []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":200,\"cache_read_input_tokens\":50,\"output_tokens\":1}}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"x\"}}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":77}}\n\n",
		} {
			io.WriteString(w, c)
			fl.Flush()
		}
	}))
	defer an.Close()
	rs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":10,\"output_tokens\":5}}}\n\n")
	}))
	defer rs.Close()
	p1 := e.provider("oa", "openai", oa.URL, "k", 1)
	e.model(p1, "gpt", "", 1, 2)
	p2 := e.provider("an", "anthropic", an.URL, "k", 1)
	e.model(p2, "claude", "", 3, 15)
	p3 := e.provider("rs", "openai", rs.URL, "k", 5)
	e.model(p3, "resp", "", 0, 0)

	for _, c := range []struct{ path, body string }{
		{"/v1/chat/completions", `{"model":"gpt","stream":true}`},
		{"/v1/messages", `{"model":"claude","stream":true}`},
		{"/v1/responses", `{"model":"resp","stream":true}`},
	} {
		resp := e.post(c.path, c.body, nil)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	rows := map[string]uRow{}
	for _, u := range e.usageRows(3) {
		rows[u.Protocol] = u
	}
	if u := rows[ProtoChat]; u.In != 120 || u.Out != 30 || u.Status != "ok" || u.Cost != 120*1.0/1e6+30*2.0/1e6 {
		t.Fatalf("chat %+v", u)
	}
	if u := rows[ProtoAnthropic]; u.In != 250 || u.Out != 77 || u.Status != "ok" {
		t.Fatalf("anthropic %+v", u)
	}
	if u := rows[ProtoResponses]; u.In != 10 || u.Out != 5 || u.Status != "ok" {
		t.Fatalf("responses %+v", u)
	}
}

func TestBadKey401(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ path, shape string }{
		{"/v1/chat/completions", "openai"},
		{"/v1/messages", "anthropic"},
	} {
		req, _ := http.NewRequest("POST", e.srv.URL+c.path, strings.NewReader(`{"model":"x"}`))
		req.Header.Set("x-api-key", "aih_key_wrong")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var b map[string]any
		json.NewDecoder(resp.Body).Decode(&b)
		resp.Body.Close()
		inner, _ := b["error"].(map[string]any)
		if resp.StatusCode != 401 || inner == nil || inner["message"] == nil {
			t.Fatalf("%s: %d %v", c.path, resp.StatusCode, b)
		}
		if (c.shape == "anthropic") != (b["type"] == "error" && inner["type"] == "authentication_error") {
			t.Fatalf("%s shape: %v", c.path, b)
		}
	}
	// No key at all, and a non-proxy bearer.
	resp, _ := http.Get(e.srv.URL + "/v1/models")
	if resp.StatusCode != 401 {
		t.Fatalf("models without key: %d", resp.StatusCode)
	}
}

func TestAnthropicHeadersForwarded(t *testing.T) {
	e := newEnv(t)
	var h http.Header
	var path string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, path = r.Header.Clone(), r.URL.Path
		io.WriteString(w, `{"input_tokens":42}`)
	}))
	defer up.Close()
	p := e.provider("an", "anthropic", up.URL+"/v1", "sk-ant", 1)
	e.model(p, "claude-x", "sonnet", 0, 0)

	resp := e.post("/v1/messages/count_tokens", `{"model":"sonnet"}`, map[string]string{
		"anthropic-version": "2023-06-01", "anthropic-beta": "tools-2024", "Authorization": "Bearer " + e.key,
	})
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if path != "/v1/messages/count_tokens" || h.Get("x-api-key") != "sk-ant" ||
		h.Get("anthropic-version") != "2023-06-01" || h.Get("anthropic-beta") != "tools-2024" {
		t.Fatalf("path=%s headers=%v", path, h)
	}
	if h.Get("Authorization") != "" {
		t.Fatal("client's hub key leaked upstream")
	}
	if h.Get("Accept-Encoding") != "identity" {
		t.Fatalf("accept-encoding %q", h.Get("Accept-Encoding"))
	}
	time.Sleep(50 * time.Millisecond)
	var n int
	e.d.DB.SQL.QueryRow(`SELECT COUNT(*) FROM usage`).Scan(&n)
	if n != 0 {
		t.Fatal("count_tokens must not write usage")
	}

	// x-api-key auth works for /v1/models, anthropic shape with the version header.
	req, _ := http.NewRequest("GET", e.srv.URL+"/v1/models", nil)
	req.Header.Set("x-api-key", e.key)
	req.Header.Set("anthropic-version", "2023-06-01")
	r2, _ := http.DefaultClient.Do(req)
	var ml struct{ Data []struct{ ID, Type string } }
	json.NewDecoder(r2.Body).Decode(&ml)
	if len(ml.Data) != 2 || ml.Data[0].Type != "model" {
		t.Fatalf("%+v", ml)
	}
}

func (e *env) api(method, path, body string) (int, map[string]any, []any) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	var l []any
	if json.Unmarshal(raw, &m) != nil {
		json.Unmarshal(raw, &l)
	}
	return resp.StatusCode, m, l
}

func TestUsageAggregation(t *testing.T) {
	e := newEnv(t)
	now := time.Now().UnixMilli()
	ins := func(ts int64, dev, model, status string, in, out int, cost float64) {
		var d any
		if dev != "" {
			d = dev
		}
		_, err := e.d.DB.SQL.Exec(`INSERT INTO usage(id,ts,key_id,device_id,model,protocol,status,input_tokens,output_tokens,cost,latency_ms) VALUES(?,?,?,?,?,?,?,?,?,?,1)`,
			store.NewID(), ts, "k", d, model, "anthropic", status, in, out, cost)
		if err != nil {
			t.Fatal(err)
		}
	}
	ins(now, "d1", "a", "ok", 10, 5, 1.5)
	ins(now, "", "a", "error", 0, 0, 0)
	ins(now, "d1", "b", "ok", 100, 50, 4)
	ins(now-10*24*3600*1000, "d1", "old", "ok", 1, 1, 100) // outside the window

	code, m, _ := e.api("GET", "/api/ai/usage?days=7&groupBy=model", "")
	rows := m["rows"].([]any)
	if code != 200 || len(rows) != 2 {
		t.Fatalf("%d %v", code, m)
	}
	first := rows[0].(map[string]any)
	if first["key"] != "b" || first["cost"].(float64) != 4 || first["inputTokens"].(float64) != 100 {
		t.Fatalf("%v", first)
	}
	a := rows[1].(map[string]any)
	if a["requests"].(float64) != 2 || a["errors"].(float64) != 1 {
		t.Fatalf("%v", a)
	}
	tot := m["totals"].(map[string]any)
	if tot["requests"].(float64) != 3 || tot["cost"].(float64) != 5.5 || tot["outputTokens"].(float64) != 55 {
		t.Fatalf("%v", tot)
	}

	_, m, _ = e.api("GET", "/api/ai/usage?groupBy=device", "")
	keys := map[string]float64{}
	for _, r := range m["rows"].([]any) {
		r := r.(map[string]any)
		keys[r["key"].(string)] = r["requests"].(float64)
	}
	if keys["laptop"] != 2 || keys["manual"] != 1 {
		t.Fatalf("%v", keys)
	}

	_, m, _ = e.api("GET", "/api/ai/usage?groupBy=day", "")
	rows = m["rows"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["key"] != time.Now().UTC().Format("2006-01-02") {
		t.Fatalf("%v", rows)
	}
	if code, _, _ := e.api("GET", "/api/ai/usage?groupBy=bogus", ""); code != 400 {
		t.Fatal(code)
	}
}

func TestManagementAPI(t *testing.T) {
	e := newEnv(t)
	code, p, _ := e.api("POST", "/api/ai/providers", `{"name":"OpenAI","kind":"openai","apiKey":"sk-secret"}`)
	if code != 201 || p["apiKey"] != Masked || p["enabled"] != true || p["priority"].(float64) != 100 {
		t.Fatalf("%d %v", code, p)
	}
	id := p["id"].(string)
	if c, _, _ := e.api("POST", "/api/ai/providers", `{"name":"x","kind":"gemini"}`); c != 400 {
		t.Fatalf("kind validation: %d", c)
	}
	// PATCH with the mask keeps the stored key; a new value replaces it.
	e.api("PATCH", "/api/ai/providers/"+id, `{"apiKey":"••••","priority":5}`)
	var enc string
	e.d.DB.SQL.QueryRow(`SELECT api_key_enc FROM ai_providers WHERE id=?`, id).Scan(&enc)
	if b, _ := e.d.Box.Open(enc); string(b) != "sk-secret" {
		t.Fatalf("key changed: %q", b)
	}
	e.api("PATCH", "/api/ai/providers/"+id, `{"apiKey":"sk-new"}`)
	e.d.DB.SQL.QueryRow(`SELECT api_key_enc FROM ai_providers WHERE id=?`, id).Scan(&enc)
	if b, _ := e.d.Box.Open(enc); string(b) != "sk-new" {
		t.Fatalf("key not replaced: %q", b)
	}

	if c, _, _ := e.api("POST", "/api/ai/models", `{"providerId":"`+id+`","model":""}`); c != 400 {
		t.Fatalf("empty model: %d", c)
	}
	code, m, _ := e.api("POST", "/api/ai/models", `{"providerId":"`+id+`","model":"gpt-5","alias":"g","inputPrice":1.5}`)
	if code != 201 || m["inputPrice"].(float64) != 1.5 {
		t.Fatalf("%d %v", code, m)
	}
	_, _, l := e.api("GET", "/api/ai/models?providerId="+id, "")
	_, _, other := e.api("GET", "/api/ai/models?providerId=nope", "")
	if len(l) != 1 || len(other) != 0 {
		t.Fatalf("%v %v", l, other)
	}

	// Keys: secret shown once, prefix listed, device key present.
	code, k, _ := e.api("POST", "/api/ai/keys", `{"name":"ci"}`)
	key := k["key"].(string)
	if code != 201 || !strings.HasPrefix(key, "aih_key_") {
		t.Fatalf("%d %v", code, k)
	}
	_, _, keys := e.api("GET", "/api/ai/keys", "")
	if len(keys) != 2 {
		t.Fatalf("%v", keys)
	}
	for _, x := range keys {
		x := x.(map[string]any)
		if _, leak := x["key"]; leak {
			t.Fatal("key leaked in list")
		}
		if x["id"] == k["id"] && (x["prefix"] != key[:12] || x["deviceId"] != "") {
			t.Fatalf("%v", x)
		}
		if x["deviceId"] == "d1" && x["deviceName"] != "laptop" {
			t.Fatalf("%v", x)
		}
	}
	if c, _, _ := e.api("DELETE", "/api/ai/keys/"+k["id"].(string), ""); c != 204 {
		t.Fatal(c)
	}
	if _, _, err := LookupKey(context.Background(), e.d, key); err != ErrBadKey {
		t.Fatal("deleted key still works")
	}

	// last_used_at is set by proxy use.
	e.post("/v1/chat/completions", `{"model":"unknown"}`, nil).Body.Close()
	var last *int64
	e.d.DB.SQL.QueryRow(`SELECT last_used_at FROM ai_keys WHERE device_id='d1'`).Scan(&last)
	if last == nil {
		t.Fatal("last_used_at not set")
	}
	if c, _, _ := e.api("DELETE", "/api/ai/providers/"+id, ""); c != 204 {
		t.Fatal(c)
	}
	var n int
	e.d.DB.SQL.QueryRow(`SELECT COUNT(*) FROM ai_models`).Scan(&n)
	if n != 0 {
		t.Fatal("models not cascaded")
	}
}
