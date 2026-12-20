package aiproxy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/server/store"
)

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

func TestKeysAPI(t *testing.T) {
	e := newEnv(t)
	// Secret shown once, prefix listed, device key present.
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
	e.do("POST", "/v1/chat/completions", `{"model":"unknown"}`, e.bearer()).Body.Close()
	var last *int64
	e.d.DB.SQL.QueryRow(`SELECT last_used_at FROM ai_keys WHERE device_id='d1'`).Scan(&last)
	if last == nil {
		t.Fatal("last_used_at not set")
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
