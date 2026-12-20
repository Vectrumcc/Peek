package cliproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const mgmt = "/v0/management"

// Client talks to the CLIProxyAPI sidecar's management API (v0, plus the v8
// read-only credentials list). It never retries: a 401/403 is returned as
// ErrUnauthorized after exactly one request.
type Client struct {
	base    string
	mgmtKey string
	hc      *http.Client
}

// New returns a client. A nil hc gets a 5 s timeout.
func New(baseURL, mgmtKey string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	return &Client{base: strings.TrimRight(baseURL, "/"), mgmtKey: mgmtKey, hc: hc}
}

// BaseURL returns the sidecar base URL (no trailing slash).
func (c *Client) BaseURL() string { return c.base }

// do sends one request. bearer is the Authorization token ("" for none).
func (c *Client) do(ctx context.Context, method, path, bearer string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %v", ErrUnreachable, urlErr(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrUnauthorized
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if resp.StatusCode/100 != 2 {
		return &StatusError{Code: resp.StatusCode, Msg: errMessage(raw)}
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("cliproxy: decode %s: %w", path, err)
		}
	}
	return nil
}

// StatusError is a non-2xx, non-auth answer.
type StatusError struct {
	Code int
	Msg  string
}

func (e *StatusError) Error() string { return fmt.Sprintf("cliproxy: HTTP %d: %s", e.Code, e.Msg) }

func errMessage(raw []byte) string {
	var e struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil {
		switch v := e.Error.(type) {
		case string:
			return v
		case map[string]any:
			if m, ok := v["message"].(string); ok {
				return m
			}
		}
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// urlErr strips the request URL (which may carry a state/key) from net errors.
func urlErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func (c *Client) m(ctx context.Context, method, path string, body, out any) error {
	if c.base == "" || c.mgmtKey == "" {
		return ErrNotConfigured
	}
	return c.do(ctx, method, mgmt+path, c.mgmtKey, body, out)
}

// Healthy checks GET /healthz (no auth).
func (c *Client) Healthy(ctx context.Context) error {
	if c.base == "" {
		return ErrNotConfigured
	}
	return c.do(ctx, http.MethodGet, "/healthz", "", nil, nil)
}

// PutClientKeys replaces the client api-keys list. An empty list is refused:
// it would leave /v1 unauthenticated.
func (c *Client) PutClientKeys(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return ErrEmptyKeys
	}
	return c.m(ctx, http.MethodPut, "/api-keys", keys, nil)
}

// --- provider API keys ---

type providerEndpoint struct{ path, field string }

var providerEndpoints = map[string]providerEndpoint{
	"claude":        {"/claude-api-key", "claude-api-key"},
	"codex":         {"/codex-api-key", "codex-api-key"},
	"gemini":        {"/gemini-api-key", "gemini-api-key"},
	"openai-compat": {"/openai-compatibility", "openai-compatibility"},
}

type wireModel struct {
	Name  string `json:"name"`
	Alias string `json:"alias,omitempty"`
}

type wireKey struct {
	APIKey  string      `json:"api-key,omitempty"`
	BaseURL string      `json:"base-url,omitempty"`
	Prefix  string      `json:"prefix,omitempty"`
	Models  []wireModel `json:"models,omitempty"`
}

type wireCompat struct {
	Name    string `json:"name"`
	BaseURL string `json:"base-url"`
	Prefix  string `json:"prefix,omitempty"`
	Entries []struct {
		APIKey string `json:"api-key"`
	} `json:"api-key-entries"`
	Models []wireModel `json:"models,omitempty"`
}

func fromWire(ms []wireModel) []Alias {
	var out []Alias
	for _, m := range ms {
		out = append(out, Alias{Name: m.Name, Alias: m.Alias})
	}
	return out
}

func toWire(as []Alias) []wireModel {
	var out []wireModel
	for _, a := range as {
		out = append(out, wireModel{Name: a.Name, Alias: a.Alias})
	}
	return out
}

func providerEP(kind string) (providerEndpoint, error) {
	ep, ok := providerEndpoints[kind]
	if !ok {
		return ep, fmt.Errorf("cliproxy: unknown provider key kind %q", kind)
	}
	return ep, nil
}

// ListProviderKeys returns the configured API-key providers of a kind (plaintext keys).
func (c *Client) ListProviderKeys(ctx context.Context, kind string) ([]ProviderKey, error) {
	ep, err := providerEP(kind)
	if err != nil {
		return nil, err
	}
	var raw map[string]json.RawMessage
	if err := c.m(ctx, http.MethodGet, ep.path, nil, &raw); err != nil {
		return nil, err
	}
	data := raw[ep.field]
	var out []ProviderKey
	if kind == "openai-compat" {
		var l []wireCompat
		if err := json.Unmarshal(data, &l); err != nil {
			return nil, err
		}
		for _, w := range l {
			pk := ProviderKey{Name: w.Name, BaseURL: w.BaseURL, Prefix: w.Prefix, Models: fromWire(w.Models)}
			if len(w.Entries) > 0 {
				pk.APIKey = w.Entries[0].APIKey
			}
			out = append(out, pk)
		}
		return out, nil
	}
	var l []wireKey
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, err
	}
	for _, w := range l {
		out = append(out, ProviderKey{BaseURL: w.BaseURL, APIKey: w.APIKey, Prefix: w.Prefix, Models: fromWire(w.Models)})
	}
	return out, nil
}

// PutProviderKeys replaces the whole list of a kind.
func (c *Client) PutProviderKeys(ctx context.Context, kind string, keys []ProviderKey) error {
	ep, err := providerEP(kind)
	if err != nil {
		return err
	}
	if kind == "openai-compat" {
		l := make([]wireCompat, 0, len(keys))
		for _, k := range keys {
			w := wireCompat{Name: k.Name, BaseURL: k.BaseURL, Prefix: k.Prefix, Models: toWire(k.Models)}
			w.Entries = append(w.Entries, struct {
				APIKey string `json:"api-key"`
			}{k.APIKey})
			l = append(l, w)
		}
		return c.m(ctx, http.MethodPut, ep.path, l, nil)
	}
	l := make([]wireKey, 0, len(keys))
	for _, k := range keys {
		l = append(l, wireKey{APIKey: k.APIKey, BaseURL: k.BaseURL, Prefix: k.Prefix, Models: toWire(k.Models)})
	}
	return c.m(ctx, http.MethodPut, ep.path, l, nil)
}

// --- OAuth login ---

var authURLPaths = map[string]string{
	"claude":      "/anthropic-auth-url",
	"codex":       "/codex-auth-url",
	"antigravity": "/antigravity-auth-url",
	"kimi":        "/kimi-auth-url",
	"xai":         "/xai-auth-url",
	"devin":       "/devin-auth-url",
	"meta":        "/meta-auth-url",
}

// AuthURL starts an OAuth login and returns the authorize URL and the state.
// is_webui is never sent.
func (c *Client) AuthURL(ctx context.Context, provider string) (authURL, state string, err error) {
	p, ok := authURLPaths[provider]
	if !ok {
		return "", "", fmt.Errorf("cliproxy: unsupported OAuth provider %q", provider)
	}
	var r struct {
		URL   string `json:"url"`
		State string `json:"state"`
	}
	if err := c.m(ctx, http.MethodGet, p, nil, &r); err != nil {
		return "", "", err
	}
	if r.URL == "" || r.State == "" {
		return "", "", errors.New("cliproxy: auth-url response missing url/state")
	}
	return r.URL, r.State, nil
}

// SubmitCallback hands the pasted loopback URL to the pending login session.
func (c *Client) SubmitCallback(ctx context.Context, provider, state, redirectURL string) error {
	body := map[string]string{"provider": provider, "redirect_url": redirectURL}
	if state != "" {
		body["state"] = state
	}
	return c.m(ctx, http.MethodPost, "/oauth-callback", body, nil)
}

// AuthStatus polls a login session. status is wait, ok or error.
func (c *Client) AuthStatus(ctx context.Context, state string) (status, msg string, err error) {
	var r struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := c.m(ctx, http.MethodGet, "/get-auth-status?state="+url.QueryEscape(state), nil, &r); err != nil {
		var se *StatusError
		if errors.As(err, &se) && se.Code == http.StatusBadRequest {
			return "error", se.Msg, nil
		}
		return "", "", err
	}
	switch r.Status {
	case "wait", "ok":
		return r.Status, "", nil
	default:
		return "error", r.Error, nil
	}
}

// CancelAuth drops a pending login session.
func (c *Client) CancelAuth(ctx context.Context, state string) error {
	return c.m(ctx, http.MethodDelete, "/oauth-session?state="+url.QueryEscape(state), nil, nil)
}

// --- credentials ---

type wireCredential struct {
	Name        string `json:"name"`
	Provider    string `json:"provider"`
	Label       string `json:"label"`
	Email       string `json:"email"`
	Status      string `json:"status"`
	Disabled    bool   `json:"disabled"`
	NeedsSignIn bool   `json:"requires_sign_in"`
	ExpiresAt   string `json:"access_token_expires_at"`
}

// ListCredentials lists OAuth credentials. It uses the v8 read-only list (the
// v0 list lacks expiry and requires_sign_in) and falls back to v0 on 404. The
// container path in the wire entries is never decoded.
func (c *Client) ListCredentials(ctx context.Context) ([]Credential, error) {
	var r struct {
		Files []wireCredential `json:"files"`
	}
	err := c.do0(ctx, "/v8/management/credentials", &r)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		err = c.m(ctx, http.MethodGet, "/auth-files", nil, &r)
	}
	if err != nil {
		return nil, err
	}
	out := make([]Credential, 0, len(r.Files))
	for _, w := range r.Files {
		cr := Credential{Name: w.Name, Provider: w.Provider, Label: w.Label, Email: w.Email,
			Status: w.Status, Disabled: w.Disabled, NeedsSignIn: w.NeedsSignIn}
		if t, err := time.Parse(time.RFC3339, w.ExpiresAt); err == nil {
			cr.ExpiresAt = &t
		}
		out = append(out, cr)
	}
	return out, nil
}

func (c *Client) do0(ctx context.Context, path string, out any) error {
	if c.base == "" || c.mgmtKey == "" {
		return ErrNotConfigured
	}
	return c.do(ctx, http.MethodGet, path, c.mgmtKey, nil, out)
}

func (c *Client) DeleteCredential(ctx context.Context, name string) error {
	return c.m(ctx, http.MethodDelete, "/auth-files?name="+url.QueryEscape(name), nil, nil)
}

func (c *Client) SetCredentialDisabled(ctx context.Context, name string, disabled bool) error {
	return c.m(ctx, http.MethodPatch, "/auth-files/status", map[string]any{"name": name, "disabled": disabled}, nil)
}

func (c *Client) RefreshCredential(ctx context.Context, name string) error {
	return c.m(ctx, http.MethodPost, "/auth-files/refresh", map[string]string{"name": name}, nil)
}

// --- aliases ---

// GetAliases returns the OAuth model aliases by channel.
func (c *Client) GetAliases(ctx context.Context) (map[string][]Alias, error) {
	var r struct {
		A map[string][]Alias `json:"oauth-model-alias"`
	}
	if err := c.m(ctx, http.MethodGet, "/oauth-model-alias", nil, &r); err != nil {
		return nil, err
	}
	if r.A == nil {
		r.A = map[string][]Alias{}
	}
	return r.A, nil
}

// PutAliases replaces all OAuth model aliases.
func (c *Client) PutAliases(ctx context.Context, a map[string][]Alias) error {
	if a == nil {
		a = map[string][]Alias{}
	}
	return c.m(ctx, http.MethodPut, "/oauth-model-alias", a, nil)
}

// --- usage ---

// wireUsage decodes only what we keep; `source` is intentionally absent.
type wireUsage struct {
	Timestamp time.Time `json:"timestamp"`
	LatencyMS int64     `json:"latency_ms"`
	Tokens    struct {
		Input         int64 `json:"input_tokens"`
		Output        int64 `json:"output_tokens"`
		Reasoning     int64 `json:"reasoning_tokens"`
		CacheRead     int64 `json:"cache_read_tokens"`
		CacheCreation int64 `json:"cache_creation_tokens"`
	} `json:"tokens"`
	// Breakdown is the v2 accounting block. For Claude records tokens.input_tokens
	// semantics vary, so when quality is "complete" the breakdown is authoritative
	// for the input / cache split (reference section 2.6).
	Breakdown *struct {
		Quality string `json:"quality"`
		Input   struct {
			Uncached   int64 `json:"uncached_tokens"`
			CacheRead  int64 `json:"cache_read_tokens"`
			CacheWrite int64 `json:"cache_write_tokens"`
		} `json:"input"`
	} `json:"token_breakdown"`
	Failed bool `json:"failed"`
	Fail   struct {
		StateOnly bool `json:"state_only"`
	} `json:"fail"`
	Provider    string `json:"provider"`
	Model       string `json:"model"`
	Alias       string `json:"alias"`
	APIKey      string `json:"api_key"`
	Endpoint    string `json:"endpoint"`
	RequestID   string `json:"request_id"`
	ExecutionID string `json:"execution_id"`
}

// PopUsage destructively pops up to n usage records (oldest first). Records that
// are credential-health updates (fail.state_only) are dropped.
func (c *Client) PopUsage(ctx context.Context, n int) ([]UsageRecord, error) {
	if n <= 0 {
		return nil, nil
	}
	var raw []wireUsage
	if err := c.m(ctx, http.MethodGet, "/usage-queue?count="+strconv.Itoa(n), nil, &raw); err != nil {
		return nil, err
	}
	out := make([]UsageRecord, 0, len(raw))
	for _, w := range raw {
		if w.Fail.StateOnly {
			continue
		}
		rec := UsageRecord{
			RequestID: w.RequestID, ExecutionID: w.ExecutionID, Provider: w.Provider, Model: w.Model, Alias: w.Alias, APIKey: w.APIKey,
			Endpoint: w.Endpoint, Timestamp: w.Timestamp, LatencyMS: w.LatencyMS, Failed: w.Failed,
			InputTokens: w.Tokens.Input, OutputTokens: w.Tokens.Output, CacheReadTokens: w.Tokens.CacheRead,
			CacheCreationTokens: w.Tokens.CacheCreation, ReasoningTokens: w.Tokens.Reasoning,
		}
		if b := w.Breakdown; b != nil && b.Quality == "complete" {
			rec.InputTokens, rec.CacheReadTokens, rec.CacheCreationTokens = b.Input.Uncached, b.Input.CacheRead, b.Input.CacheWrite
		}
		out = append(out, rec)
	}
	return out, nil
}

// Models lists GET /v1/models as seen by clientKey.
func (c *Client) Models(ctx context.Context, clientKey string) ([]Model, error) {
	if c.base == "" {
		return nil, ErrNotConfigured
	}
	var r struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/models", clientKey, nil, &r); err != nil {
		return nil, err
	}
	out := make([]Model, 0, len(r.Data))
	for _, d := range r.Data {
		out = append(out, Model{ID: d.ID, OwnedBy: d.OwnedBy})
	}
	return out, nil
}
