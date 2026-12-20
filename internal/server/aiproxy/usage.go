package aiproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/server/store"
)

const (
	maxJSONBody = 16 << 20 // largest non-stream response parsed for usage
	maxSSELine  = 1 << 20  // longer partial SSE lines are dropped
)

type usageBlock struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CacheCreation    int `json:"cache_creation_input_tokens"`
	CacheRead        int `json:"cache_read_input_tokens"`
}

type usageEvent struct {
	Type  string      `json:"type"`
	Usage *usageBlock `json:"usage"`
	// Message is Anthropic's message_start object, but a plain string in
	// Responses "error" events, so it is decoded separately.
	Message  json.RawMessage `json:"message"`
	Response *struct {
		Usage *usageBlock `json:"usage"`
	} `json:"response"`
	// Error is a top-level error object (chat/anthropic error bodies and
	// events, Responses "error" events).
	Error json.RawMessage `json:"error"`
}

// usageParser extracts token usage from a response as its bytes stream by. It
// only retains the current partial SSE line (or, for plain JSON, the body up
// to maxJSONBody).
type usageParser struct {
	sse      bool
	buf      []byte
	overflow bool
	In, Out  int // In includes cache tokens
	// Anthropic prompt-cache tokens (part of In), priced differently.
	CacheCreation, CacheRead int
	SawError                 bool // an error event/object appeared in the body
}

// Anthropic prompt-cache price multipliers relative to the input price.
const (
	cacheWriteMultiplier = 1.25
	cacheReadMultiplier  = 0.1
)

// cost prices the parsed usage (prices per 1M tokens).
func (u *usageParser) cost(inPrice, outPrice float64) float64 {
	plain := u.In - u.CacheCreation - u.CacheRead
	return (float64(plain)*inPrice +
		float64(u.CacheCreation)*inPrice*cacheWriteMultiplier +
		float64(u.CacheRead)*inPrice*cacheReadMultiplier +
		float64(u.Out)*outPrice) / 1e6
}

func (u *usageParser) Write(p []byte) {
	if !u.sse {
		if len(u.buf)+len(p) > maxJSONBody {
			u.overflow = true
			return
		}
		u.buf = append(u.buf, p...)
		return
	}
	u.buf = append(u.buf, p...)
	for {
		i := bytes.IndexByte(u.buf, '\n')
		if i < 0 {
			break
		}
		u.line(u.buf[:i])
		u.buf = u.buf[i+1:]
	}
	if len(u.buf) > maxSSELine {
		u.buf = nil
	} else if len(u.buf) == 0 {
		u.buf = nil
	}
}

// Finish processes whatever is left once the response ended.
func (u *usageParser) Finish() {
	if u.sse {
		u.line(u.buf)
	} else if !u.overflow && len(u.buf) > 0 {
		u.event(u.buf)
	}
	u.buf = nil
}

func (u *usageParser) line(l []byte) {
	l = bytes.TrimSpace(l)
	rest, ok := bytes.CutPrefix(l, []byte("data:"))
	if !ok {
		return
	}
	rest = bytes.TrimSpace(rest)
	if len(rest) == 0 || string(rest) == "[DONE]" {
		return
	}
	if !bytes.Contains(rest, []byte(`"usage"`)) && !bytes.Contains(rest, []byte(`"error"`)) &&
		!bytes.Contains(rest, []byte(`response.failed`)) {
		return
	}
	u.event(rest)
}

func (u *usageParser) event(b []byte) {
	var ev usageEvent
	if json.Unmarshal(b, &ev) != nil {
		return
	}
	// Responses API: response.failed carries its error inside "response";
	// response.incomplete (e.g. max_output_tokens) is a normal end whose
	// usage is still recorded.
	if ev.Type == "error" || ev.Type == "response.failed" || (len(ev.Error) > 0 && string(ev.Error) != "null") {
		u.SawError = true
	}
	blk := ev.Usage
	if blk == nil && len(ev.Message) > 0 && ev.Message[0] == '{' {
		var m struct {
			Usage *usageBlock `json:"usage"`
		}
		if json.Unmarshal(ev.Message, &m) == nil {
			blk = m.Usage
		}
	}
	if blk == nil && ev.Response != nil {
		blk = ev.Response.Usage
	}
	if blk == nil {
		return
	}
	// Anthropic reports cache tokens separately from input_tokens; count them
	// as input. OpenAI's prompt_tokens already includes cached tokens.
	if in := blk.PromptTokens + blk.InputTokens + blk.CacheCreation + blk.CacheRead; in > 0 {
		u.In, u.CacheCreation, u.CacheRead = in, blk.CacheCreation, blk.CacheRead
	}
	if out := blk.CompletionTokens + blk.OutputTokens; out > 0 {
		u.Out = out
	}
}

// usageRec is one proxied request, ready to be stored.
type usageRec struct {
	KeyID, DeviceID, ProviderID, Model, Protocol, Status string
	In, Out                                              int
	Cost                                                 float64
	Latency                                              time.Duration
}

func (a *api) record(ctx context.Context, u usageRec) {
	ctx = context.WithoutCancel(ctx)
	var dev, prov any
	if u.DeviceID != "" {
		dev = u.DeviceID
	}
	if u.ProviderID != "" {
		prov = u.ProviderID
	}
	a.d.DB.SQL.ExecContext(ctx,
		`INSERT INTO usage(id,ts,key_id,device_id,provider_id,model,protocol,status,input_tokens,output_tokens,cost,latency_ms)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		store.NewID(), time.Now().UnixMilli(), u.KeyID, dev, prov, u.Model, u.Protocol, u.Status,
		u.In, u.Out, u.Cost, u.Latency.Milliseconds())
}

// ---- GET /api/ai/usage ----

type usageRow struct {
	Key          string  `json:"key"`
	Requests     int     `json:"requests"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	Cost         float64 `json:"cost"`
	Errors       int     `json:"errors"`
}

func (a *api) usage(w http.ResponseWriter, r *http.Request) {
	days := 7
	if s := r.URL.Query().Get("days"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 3650 {
			httpx.Error(w, 400, "days must be 1..3650")
			return
		}
		days = n
	}
	var keyExpr, order string
	switch g := r.URL.Query().Get("groupBy"); g {
	case "", "day":
		keyExpr, order = `strftime('%Y-%m-%d', u.ts/1000, 'unixepoch')`, `1 ASC`
	case "model":
		keyExpr, order = `u.model`, `cost DESC, requests DESC, 1`
	case "device":
		keyExpr = `COALESCE(d.name, CASE WHEN COALESCE(u.device_id,'')='' THEN 'manual' ELSE 'deleted device' END)`
		order = `cost DESC, requests DESC, 1`
	default:
		httpx.Error(w, 400, "groupBy must be day, model or device")
		return
	}
	since := time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	rows, err := a.d.DB.SQL.QueryContext(r.Context(),
		`SELECT `+keyExpr+` AS k, COUNT(*) AS requests, COALESCE(SUM(u.input_tokens),0), COALESCE(SUM(u.output_tokens),0),
		        COALESCE(SUM(u.cost),0) AS cost, COALESCE(SUM(u.status='error'),0)
		 FROM usage u LEFT JOIN devices d ON d.id=u.device_id
		 WHERE u.ts>=? GROUP BY k ORDER BY `+order, since)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []usageRow{}
	tot := usageRow{Key: "total"}
	for rows.Next() {
		var x usageRow
		if err := rows.Scan(&x.Key, &x.Requests, &x.InputTokens, &x.OutputTokens, &x.Cost, &x.Errors); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		out = append(out, x)
		tot.Requests += x.Requests
		tot.InputTokens += x.InputTokens
		tot.OutputTokens += x.OutputTokens
		tot.Cost += x.Cost
		tot.Errors += x.Errors
	}
	httpx.JSON(w, 200, map[string]any{"rows": out, "totals": tot})
}
