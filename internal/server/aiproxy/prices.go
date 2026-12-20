package aiproxy

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/httpx"
)

// Price is USD per 1M tokens.
type Price struct {
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

// Cost is the USD cost of one request. in is the non-cache input token count;
// cache creation is billed at 1.25x and cache reads at 0.1x the input price.
func Cost(p Price, in, out, cacheRead, cacheCreate int64) float64 {
	const m = 1e6
	return (float64(in)*p.Input + float64(out)*p.Output +
		float64(cacheRead)*p.Input*0.1 + float64(cacheCreate)*p.Input*1.25) / m
}

// lookupPrice finds the price for a request: the exact alias the client asked
// for, else the exact upstream model, else zero.
func lookupPrice(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, alias, model string) Price {
	for _, name := range []string{alias, model} {
		if name == "" {
			continue
		}
		var p Price
		err := q.QueryRowContext(ctx, `SELECT input_price, output_price FROM ai_prices WHERE model=?`, name).Scan(&p.Input, &p.Output)
		if err == nil {
			return p
		}
	}
	return Price{}
}

type priceJSON struct {
	Model  string  `json:"model"`
	Input  float64 `json:"input"`
	Output float64 `json:"output"`
}

func (a *api) listPrices(w http.ResponseWriter, r *http.Request) {
	rows, err := a.d.DB.SQL.QueryContext(r.Context(), `SELECT model, input_price, output_price FROM ai_prices ORDER BY model`)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	defer rows.Close()
	out := []priceJSON{}
	for rows.Next() {
		var p priceJSON
		if err := rows.Scan(&p.Model, &p.Input, &p.Output); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		out = append(out, p)
	}
	httpx.JSON(w, 200, out)
}

func priceModel(r *http.Request) (string, bool) {
	m, err := url.PathUnescape(chi.URLParam(r, "model"))
	m = strings.TrimSpace(m)
	return m, err == nil && len(m) >= 1 && len(m) <= 200
}

func (a *api) putPrice(w http.ResponseWriter, r *http.Request) {
	model, ok := priceModel(r)
	if !ok {
		httpx.Error(w, 400, "model must be 1-200 characters")
		return
	}
	var in struct {
		Input  float64 `json:"input"`
		Output float64 `json:"output"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, "invalid body")
		return
	}
	if in.Input < 0 || in.Output < 0 {
		httpx.Error(w, 400, "prices must be >= 0")
		return
	}
	if _, err := a.d.DB.SQL.ExecContext(r.Context(),
		`INSERT INTO ai_prices(model, input_price, output_price) VALUES(?,?,?)
		 ON CONFLICT(model) DO UPDATE SET input_price=excluded.input_price, output_price=excluded.output_price`,
		model, in.Input, in.Output); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.JSON(w, 200, priceJSON{Model: model, Input: in.Input, Output: in.Output})
}

func (a *api) deletePrice(w http.ResponseWriter, r *http.Request) {
	model, ok := priceModel(r)
	if !ok {
		httpx.Error(w, 400, "model must be 1-200 characters")
		return
	}
	if _, err := a.d.DB.SQL.ExecContext(r.Context(), `DELETE FROM ai_prices WHERE model=?`, model); err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.Error(w, 500, err.Error())
		return
	}
	w.WriteHeader(204)
}
