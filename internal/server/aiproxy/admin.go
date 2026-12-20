package aiproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/cliproxy"
	"github.com/johannSo/ai-head/internal/server/httpx"
)

// loginProviders are the OAuth providers the sidecar can start a login for.
var loginProviders = []string{"claude", "codex", "antigravity", "kimi", "xai", "devin", "meta"}

// keyKinds are the API-key provider kinds the sidecar manages.
var keyKinds = []string{"claude", "codex", "gemini", "openai-compat"}

const badCallback = "That doesn't look like the sign-in address — copy the full address of the page that failed to load"

func (a *api) mountAdmin(r chi.Router) {
	r.Get("/api/ai/status", a.status)

	r.Get("/api/ai/accounts", a.listAccounts)
	r.Patch("/api/ai/accounts/{id}", a.patchAccount)
	r.Delete("/api/ai/accounts/{id}", a.deleteAccount)
	r.Post("/api/ai/accounts/{id}/refresh", a.refreshAccount)

	r.Post("/api/ai/login", a.login)
	r.Post("/api/ai/login/callback", a.loginCallback)
	r.Get("/api/ai/login/status", a.loginStatus)
	r.Delete("/api/ai/login/{state}", a.cancelLogin)

	r.Get("/api/ai/provider-keys", a.listProviderKeys)
	r.Post("/api/ai/provider-keys", a.createProviderKey)
	r.Delete("/api/ai/provider-keys/{id}", a.deleteProviderKey)

	r.Get("/api/ai/models", a.listModels)
	r.Get("/api/ai/aliases", a.getAliases)
	r.Put("/api/ai/aliases", a.putAliases)
}

// ready answers 503/502 itself and returns false when the sidecar can't be
// used: not configured (or setup failed), or the management key was rejected
// (then no request is made).
func (a *api) ready(w http.ResponseWriter) bool {
	st := stateOf(a.d)
	st.mu.Lock()
	rejected, setupErr := st.rejected, st.setupErr
	st.mu.Unlock()
	switch {
	case a.d.AI == nil:
		msg := "CLIProxyAPI is not configured"
		if setupErr != "" {
			msg = setupErr
		}
		httpx.Error(w, http.StatusServiceUnavailable, msg)
		return false
	case rejected:
		httpx.Error(w, http.StatusBadGateway, MgmtRejected)
		return false
	}
	return true
}

// fail maps a sidecar error to an HTTP answer.
func (a *api) fail(w http.ResponseWriter, err error) {
	var se *cliproxy.StatusError
	switch {
	case errors.Is(err, cliproxy.ErrNotConfigured), errors.Is(err, cliproxy.ErrUnreachable):
		httpx.Error(w, http.StatusServiceUnavailable, "CLIProxyAPI is unavailable")
	case errors.Is(err, cliproxy.ErrUnauthorized):
		s := stateOf(a.d)
		s.mu.Lock()
		s.rejected, s.syncErr = true, MgmtRejected
		s.mu.Unlock()
		httpx.Error(w, http.StatusBadGateway, MgmtRejected)
	case errors.As(err, &se) && se.Code == http.StatusNotFound:
		httpx.Error(w, http.StatusNotFound, "not found")
	default:
		httpx.Error(w, http.StatusBadGateway, err.Error())
	}
}

func pathParam(r *http.Request, name string) (string, bool) {
	v, err := url.PathUnescape(chi.URLParam(r, name))
	return v, err == nil && v != ""
}

func ms(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

// ---- status ----

func (a *api) status(w http.ResponseWriter, r *http.Request) {
	st := Status(a.d)
	httpx.JSON(w, 200, map[string]any{
		"configured": st.Configured, "healthy": st.Healthy, "error": st.Error,
		"lastSync": ms(st.LastSync), "accounts": st.AccountsCount,
	})
}

// ---- accounts (OAuth credentials) ----

type accountJSON struct {
	ID          string `json:"id"`
	Provider    string `json:"provider"`
	Label       string `json:"label"`
	Email       string `json:"email"`
	Status      string `json:"status"`
	Disabled    bool   `json:"disabled"`
	NeedsSignIn bool   `json:"needsSignIn"`
	ExpiresAt   any    `json:"expiresAt"`
}

func (a *api) listAccounts(w http.ResponseWriter, r *http.Request) {
	if !a.ready(w) {
		return
	}
	creds, err := a.d.AI.ListCredentials(r.Context())
	if err != nil {
		a.fail(w, err)
		return
	}
	out := make([]accountJSON, 0, len(creds))
	for _, c := range creds {
		j := accountJSON{ID: c.Name, Provider: c.Provider, Label: c.Label, Email: c.Email,
			Status: c.Status, Disabled: c.Disabled, NeedsSignIn: c.NeedsSignIn}
		if c.ExpiresAt != nil {
			j.ExpiresAt = c.ExpiresAt.UnixMilli()
		}
		out = append(out, j)
	}
	httpx.JSON(w, 200, out)
}

func (a *api) patchAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathParam(r, "id")
	var in struct {
		Disabled *bool `json:"disabled"`
	}
	if err := httpx.Decode(r, &in); err != nil || in.Disabled == nil || !ok {
		httpx.Error(w, 400, "disabled (boolean) required")
		return
	}
	if !a.ready(w) {
		return
	}
	if err := a.d.AI.SetCredentialDisabled(r.Context(), id, *in.Disabled); err != nil {
		a.fail(w, err)
		return
	}
	verb := "enabled"
	if *in.Disabled {
		verb = "disabled"
	}
	a.note(r.Context(), id, "AI account "+verb)
	httpx.JSON(w, 200, map[string]any{"id": id, "disabled": *in.Disabled})
}

func (a *api) deleteAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathParam(r, "id")
	if !ok {
		httpx.Error(w, 400, "invalid account id")
		return
	}
	if !a.ready(w) {
		return
	}
	if err := a.d.AI.DeleteCredential(r.Context(), id); err != nil {
		a.fail(w, err)
		return
	}
	a.note(r.Context(), id, "AI account removed")
	refreshAccounts(r.Context(), a.d)
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) refreshAccount(w http.ResponseWriter, r *http.Request) {
	id, ok := pathParam(r, "id")
	if !ok {
		httpx.Error(w, 400, "invalid account id")
		return
	}
	if !a.ready(w) {
		return
	}
	if err := a.d.AI.RefreshCredential(r.Context(), id); err != nil {
		a.fail(w, err)
		return
	}
	a.note(r.Context(), id, "AI account refreshed")
	httpx.JSON(w, 200, map[string]any{"id": id, "status": "refreshed"})
}

// ---- OAuth login ----

func (a *api) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider string `json:"provider"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if !slices.Contains(loginProviders, in.Provider) {
		httpx.Error(w, 400, "unknown provider; one of: "+strings.Join(loginProviders, ", "))
		return
	}
	if !a.ready(w) {
		return
	}
	u, state, err := a.d.AI.AuthURL(r.Context(), in.Provider)
	if err != nil {
		a.fail(w, err)
		return
	}
	a.note(r.Context(), in.Provider, "AI sign-in started")
	httpx.JSON(w, 200, map[string]string{"url": u, "state": state})
}

func (a *api) loginCallback(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Provider    string `json:"provider"`
		State       string `json:"state"`
		RedirectURL string `json:"redirectUrl"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if !slices.Contains(loginProviders, in.Provider) {
		httpx.Error(w, 400, "unknown provider")
		return
	}
	in.State, in.RedirectURL = strings.TrimSpace(in.State), strings.TrimSpace(in.RedirectURL)
	u, err := url.Parse(in.RedirectURL)
	if in.State == "" || err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		(u.Query().Get("code") == "" && u.Query().Get("error") == "") {
		httpx.Error(w, 400, badCallback)
		return
	}
	if !a.ready(w) {
		return
	}
	ctx := r.Context()
	if err := a.d.AI.SubmitCallback(ctx, in.Provider, in.State, in.RedirectURL); err != nil {
		a.fail(w, err)
		return
	}
	status := "wait"
	if s, _, err := a.d.AI.AuthStatus(ctx, in.State); err == nil {
		status = s
	}
	if status == "ok" {
		a.note(ctx, in.Provider, "AI account signed in")
		refreshAccounts(ctx, a.d)
	}
	httpx.JSON(w, 200, map[string]string{"status": status})
}

func (a *api) loginStatus(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		httpx.Error(w, 400, "state required")
		return
	}
	if !a.ready(w) {
		return
	}
	status, msg, err := a.d.AI.AuthStatus(r.Context(), state)
	if err != nil {
		a.fail(w, err)
		return
	}
	if status == "ok" {
		refreshAccounts(r.Context(), a.d)
	}
	httpx.JSON(w, 200, map[string]string{"status": status, "error": msg})
}

func (a *api) cancelLogin(w http.ResponseWriter, r *http.Request) {
	state, ok := pathParam(r, "state")
	if !ok {
		httpx.Error(w, 400, "state required")
		return
	}
	if !a.ready(w) {
		return
	}
	if err := a.d.AI.CancelAuth(r.Context(), state); err != nil {
		a.fail(w, err)
		return
	}
	a.note(r.Context(), "sign-in", "AI sign-in cancelled")
	w.WriteHeader(http.StatusNoContent)
}

// ---- provider keys ----

type modelAlias struct {
	Name  string `json:"name"`
	Alias string `json:"alias"`
	Fork  bool   `json:"fork,omitempty"`
}

type providerKeyJSON struct {
	ID        string       `json:"id"`
	Kind      string       `json:"kind"`
	Name      string       `json:"name"`
	BaseURL   string       `json:"baseUrl"`
	KeyMasked string       `json:"keyMasked"`
	Models    []modelAlias `json:"models"`
}

func providerKeyID(kind string, k cliproxy.ProviderKey) string {
	sum := sha256.Sum256([]byte(k.BaseURL + "\n" + k.APIKey))
	return kind + "-" + hex.EncodeToString(sum[:])[:12]
}

func maskKey(k string) string {
	if len(k) <= 4 {
		return "••••"
	}
	return "••••" + k[len(k)-4:]
}

func providerKeyView(kind string, k cliproxy.ProviderKey) providerKeyJSON {
	ms := make([]modelAlias, 0, len(k.Models))
	for _, m := range k.Models {
		ms = append(ms, modelAlias{Name: m.Name, Alias: m.Alias})
	}
	return providerKeyJSON{ID: providerKeyID(kind, k), Kind: kind, Name: k.Name, BaseURL: k.BaseURL,
		KeyMasked: maskKey(k.APIKey), Models: ms}
}

func (a *api) listProviderKeys(w http.ResponseWriter, r *http.Request) {
	if !a.ready(w) {
		return
	}
	out := []providerKeyJSON{}
	for _, kind := range keyKinds {
		keys, err := a.d.AI.ListProviderKeys(r.Context(), kind)
		if err != nil {
			a.fail(w, err)
			return
		}
		for _, k := range keys {
			out = append(out, providerKeyView(kind, k))
		}
	}
	httpx.JSON(w, 200, out)
}

func (a *api) createProviderKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind    string       `json:"kind"`
		Name    string       `json:"name"`
		BaseURL string       `json:"baseUrl"`
		APIKey  string       `json:"apiKey"`
		Models  []modelAlias `json:"models"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	in.Name, in.BaseURL = strings.TrimSpace(in.Name), strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	in.APIKey = strings.TrimSpace(in.APIKey)
	switch {
	case !slices.Contains(keyKinds, in.Kind):
		httpx.Error(w, 400, "kind must be one of: "+strings.Join(keyKinds, ", "))
		return
	case in.APIKey == "":
		httpx.Error(w, 400, "apiKey required")
		return
	case !validBaseURL(in.BaseURL):
		httpx.Error(w, 400, "baseUrl must be an http(s) URL")
		return
	case in.Kind == "openai-compat" && (in.Name == "" || in.BaseURL == ""):
		httpx.Error(w, 400, "name and baseUrl required for openai-compat")
		return
	}
	pk := cliproxy.ProviderKey{Name: in.Name, BaseURL: in.BaseURL, APIKey: in.APIKey}
	if in.Kind != "openai-compat" {
		pk.Name = ""
	}
	for _, m := range in.Models {
		if n := strings.TrimSpace(m.Name); n != "" {
			pk.Models = append(pk.Models, cliproxy.Alias{Name: n, Alias: strings.TrimSpace(m.Alias)})
		}
	}
	if !a.ready(w) {
		return
	}
	ctx := r.Context()
	s := stateOf(a.d)
	s.adminMu.Lock()
	keys, err := a.d.AI.ListProviderKeys(ctx, in.Kind)
	if err == nil {
		id := providerKeyID(in.Kind, pk)
		replaced := false
		for i, k := range keys {
			if providerKeyID(in.Kind, k) == id {
				pk.Prefix = k.Prefix
				keys[i], replaced = pk, true
			}
		}
		if !replaced {
			keys = append(keys, pk)
		}
		err = a.d.AI.PutProviderKeys(ctx, in.Kind, keys)
	}
	s.adminMu.Unlock()
	if err != nil {
		a.fail(w, err)
		return
	}
	subject := in.Name
	if subject == "" {
		subject = in.Kind
	}
	a.note(ctx, subject, "AI provider key added ("+in.Kind+")")
	refreshAccounts(ctx, a.d)
	httpx.JSON(w, 201, providerKeyView(in.Kind, pk))
}

func (a *api) deleteProviderKey(w http.ResponseWriter, r *http.Request) {
	id, ok := pathParam(r, "id")
	kind := ""
	for _, k := range keyKinds {
		if strings.HasPrefix(id, k+"-") {
			kind = k
		}
	}
	if !ok || kind == "" {
		httpx.Error(w, 404, "provider key not found")
		return
	}
	if !a.ready(w) {
		return
	}
	ctx := r.Context()
	s := stateOf(a.d)
	s.adminMu.Lock()
	keys, err := a.d.AI.ListProviderKeys(ctx, kind)
	found, name := false, ""
	if err == nil {
		kept := keys[:0:0]
		for _, k := range keys {
			if providerKeyID(kind, k) == id {
				found, name = true, k.Name
				continue
			}
			kept = append(kept, k)
		}
		if found {
			err = a.d.AI.PutProviderKeys(ctx, kind, kept)
		}
	}
	s.adminMu.Unlock()
	switch {
	case err != nil:
		a.fail(w, err)
		return
	case !found:
		httpx.Error(w, 404, "provider key not found")
		return
	}
	if name == "" {
		name = kind
	}
	a.note(ctx, name, "AI provider key removed ("+kind+")")
	refreshAccounts(ctx, a.d)
	w.WriteHeader(http.StatusNoContent)
}

// ---- models ----

func (a *api) listModels(w http.ResponseWriter, r *http.Request) {
	if !a.ready(w) {
		return
	}
	ctx := r.Context()
	internal, err := cliproxy.Secret(ctx, a.d.DB, a.d.Box, "internal_key")
	if err != nil {
		httpx.Error(w, 500, "internal key unavailable")
		return
	}
	models, err := a.d.AI.Models(ctx, internal)
	if errors.Is(err, cliproxy.ErrUnauthorized) {
		// /v1/models uses the client key, not the management key: no latch.
		httpx.Error(w, http.StatusBadGateway, "CLIProxyAPI rejected the hub's internal key; key sync is pending")
		return
	} else if err != nil {
		a.fail(w, err)
		return
	}
	prices, err := a.priceMap(ctx)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(models))
	for _, m := range models {
		var price any
		if p, ok := prices[m.ID]; ok {
			price = p
		}
		out = append(out, map[string]any{"id": m.ID, "ownedBy": m.OwnedBy, "price": price})
	}
	httpx.JSON(w, 200, out)
}

func (a *api) priceMap(ctx context.Context) (map[string]Price, error) {
	rows, err := a.d.DB.SQL.QueryContext(ctx, `SELECT model, input_price, output_price FROM ai_prices`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Price{}
	for rows.Next() {
		var m string
		var p Price
		if err := rows.Scan(&m, &p.Input, &p.Output); err != nil {
			return nil, err
		}
		out[m] = p
	}
	return out, rows.Err()
}

// ---- aliases ----

func (a *api) getAliases(w http.ResponseWriter, r *http.Request) {
	if !a.ready(w) {
		return
	}
	al, err := a.d.AI.GetAliases(r.Context())
	if err != nil {
		a.fail(w, err)
		return
	}
	httpx.JSON(w, 200, aliasView(al))
}

func aliasView(al map[string][]cliproxy.Alias) map[string][]modelAlias {
	out := make(map[string][]modelAlias, len(al))
	for ch, l := range al {
		v := make([]modelAlias, 0, len(l))
		for _, x := range l {
			v = append(v, modelAlias{Name: x.Name, Alias: x.Alias, Fork: x.Fork})
		}
		out[ch] = v
	}
	return out
}

// aliasIn is one row of PUT /api/ai/aliases. A missing fork means true: without
// it the alias would replace the upstream model id (reference §2.5), so
// replacing has to be asked for with an explicit "fork": false.
type aliasIn struct {
	Name  string `json:"name"`
	Alias string `json:"alias"`
	Fork  *bool  `json:"fork"`
}

func (a *api) putAliases(w http.ResponseWriter, r *http.Request) {
	var in map[string][]aliasIn
	if err := httpx.Decode(r, &in); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	clean := map[string][]cliproxy.Alias{}
	for ch, l := range in {
		ch = strings.TrimSpace(ch)
		seen := map[string]bool{}
		for _, x := range l {
			name, alias := strings.TrimSpace(x.Name), strings.TrimSpace(x.Alias)
			if ch == "" || name == "" || alias == "" {
				continue
			}
			if k := strings.ToLower(alias); seen[k] {
				httpx.Error(w, 400, "alias "+alias+" is used twice in "+ch)
				return
			} else {
				seen[k] = true
			}
			clean[ch] = append(clean[ch], cliproxy.Alias{Name: name, Alias: alias, Fork: x.Fork == nil || *x.Fork})
		}
	}
	if !a.ready(w) {
		return
	}
	if err := a.d.AI.PutAliases(r.Context(), clean); err != nil {
		a.fail(w, err)
		return
	}
	a.note(r.Context(), "aliases", "AI model aliases updated")
	httpx.JSON(w, 200, aliasView(clean))
}
