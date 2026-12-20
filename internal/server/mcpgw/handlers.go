package mcpgw

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/assign"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/server/store"
)

// Server modes, transports and statuses.
const (
	ModeRemote = "remote"
	ModeLocal  = "local"

	TransportStdio = "stdio"
	TransportHTTP  = "http"

	StatusOK          = "ok"
	StatusError       = "error"
	StatusUnknown     = "unknown"
	StatusNeedsReauth = "needs_reauth" // OAuth sign-in missing or no longer valid
)

// Masked replaces secret values (env, headers) in API responses. Sending it
// back in a PATCH keeps the stored value (also for oauthClientSecret).
const Masked = "••••"

// ReservedName is the gateway entry written into harnesses; no MCP server may use it.
const ReservedName = "aihead"

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)

// Name validation errors (their messages double as import skip reasons).
var (
	ErrInvalidName  = errors.New("invalid name")
	ErrReservedName = errors.New("reserved name")
)

// CheckName validates an MCP server name.
func CheckName(name string) error {
	if !nameRe.MatchString(name) {
		return ErrInvalidName
	}
	if name == ReservedName {
		return ErrReservedName
	}
	return nil
}

// Slugify turns an arbitrary key into a server name candidate: lowercase,
// invalid characters → '-', dashes collapsed and trimmed, at most 48 chars.
func Slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 48 {
		out = strings.TrimRight(out[:48], "-")
	}
	return out
}

func normStatus(s string) string {
	if s == "" {
		return StatusUnknown
	}
	return s
}

// record is a decrypted mcp_servers row.
type record struct {
	ID, Name, Mode, Transport, Command, URL string
	Auth                                    string // none|headers|oauth
	Args                                    []string
	Env, Headers                            map[string]string
	Enabled                                 bool
	DisabledTools                           []string
	ToolsCache                              string
	ToolsError                              string // non-empty when disabled_tools is unreadable
	Status, LastError                       string
	CreatedAt, UpdatedAt                    int64
}

// ToolInfo is a tool as listed in the API.
type ToolInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// UsedBy counts the consumers of a server.
type UsedBy struct {
	Devices int `json:"devices"`
	Clients int `json:"clients"`
}

// ServerJSON is the API representation of an MCP server (secrets masked).
type ServerJSON struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Mode          string            `json:"mode"`
	Transport     string            `json:"transport"`
	Command       string            `json:"command"`
	Args          []string          `json:"args"`
	Env           map[string]string `json:"env"`
	URL           string            `json:"url"`
	Headers       map[string]string `json:"headers"`
	Auth          string            `json:"auth"`
	OAuth         *OAuthJSON        `json:"oauth"` // null unless auth=oauth
	Enabled       bool              `json:"enabled"`
	DisabledTools []string          `json:"disabledTools"`
	// ToolsError is set when the stored disabled-tools list is corrupt: the
	// gateway does not serve the server until the list is saved again.
	ToolsError string     `json:"toolsError"`
	Tools      []ToolInfo `json:"tools"`
	Status     string     `json:"status"`
	LastError  string     `json:"lastError"`
	UsedBy     UsedBy     `json:"usedBy"`
	CreatedAt  int64      `json:"createdAt"`
	UpdatedAt  int64      `json:"updatedAt"`
}

// OAuthJSON is the OAuth sign-in state of a server (no secrets).
type OAuthJSON struct {
	Status          string `json:"status"` // disconnected|connected|needs_reauth
	ClientID        string `json:"clientId"`
	ManualClient    bool   `json:"manualClient"`
	HasClientSecret bool   `json:"hasClientSecret"`
	Scopes          string `json:"scopes"`
	RedirectURI     string `json:"redirectUri"` // the callback the next sign-in uses
	ExpiresAt       *int64 `json:"expiresAt"`   // access token expiry, unix ms
}

type handler struct {
	d *deps.Deps
	m *Manager
}

// Mount registers the MCP server routes; mount behind RequireSession + CSRF.
// m is the process-wide Manager (shared with the gateway).
func Mount(r chi.Router, d *deps.Deps, m *Manager) {
	h := handler{d: d, m: m}
	r.Get("/api/mcp", h.list)
	r.Post("/api/mcp", h.create)
	r.Post("/api/mcp/import-json", h.importJSON)
	r.Post("/api/mcp/parse-command", h.parseCommand)
	r.Get("/api/mcp/{id}", h.get)
	r.Patch("/api/mcp/{id}", h.patch)
	r.Delete("/api/mcp/{id}", h.delete)
	r.Post("/api/mcp/{id}/test", h.test)
	r.Put("/api/mcp/{id}/tools", h.putTools)
	r.Post("/api/mcp/servers/{id}/oauth/start", h.oauthStart)
	r.Post("/api/mcp/servers/{id}/oauth/complete", h.oauthComplete)
	r.Delete("/api/mcp/servers/{id}/oauth", h.oauthDisconnect)
}

const selectCols = `id, name, mode, transport, command, args, env_enc, url, headers_enc, auth, enabled, disabled_tools,
 tools_cache, status, last_error, created_at, updated_at`

type rowScanner interface{ Scan(...any) error }

func (h handler) scan(r rowScanner) (*record, error) {
	var rec record
	var args, envEnc, hdrEnc, disabled string
	if err := r.Scan(&rec.ID, &rec.Name, &rec.Mode, &rec.Transport, &rec.Command, &args, &envEnc, &rec.URL, &hdrEnc,
		&rec.Auth, &rec.Enabled, &disabled, &rec.ToolsCache, &rec.Status, &rec.LastError, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
		return nil, err
	}
	json.Unmarshal([]byte(args), &rec.Args)
	var err error
	if rec.DisabledTools, err = parseToolList(disabled); err != nil {
		rec.DisabledTools = nil
		rec.ToolsError = "stored disabled tools list is unreadable: " + err.Error()
	}
	if rec.Env, err = openMap(h.d, envEnc); err != nil {
		return nil, err
	}
	if rec.Headers, err = openMap(h.d, hdrEnc); err != nil {
		return nil, err
	}
	return &rec, nil
}

func (h handler) load(ctx context.Context, id string) (*record, error) {
	rec, err := h.scan(h.d.DB.SQL.QueryRowContext(ctx, `SELECT `+selectCols+` FROM mcp_servers WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return rec, err
}

func maskMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k := range m {
		out[k] = Masked
	}
	return out
}

// callbackURL is the OAuth redirect URI of this hub. Providers only accept
// https or a loopback http address, so a hub reached over plain http on a
// LAN address uses http://127.0.0.1:<its port> instead. That address reaches
// the hub when the browser runs on the hub's machine; from any other machine
// the owner pastes the address the browser ended on into the server page
// (POST .../oauth/complete).
func (h handler) callbackURL(r *http.Request) string {
	return loopbackCallback(strings.TrimRight(h.d.PublicURL(r), "/")) + CallbackPath
}

func loopbackCallback(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || isLoopbackHost(u.Hostname()) {
		return base
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	return "http://" + net.JoinHostPort("127.0.0.1", port) + strings.TrimRight(u.Path, "/")
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func (h handler) toJSON(r *http.Request, rec *record) (*ServerJSON, error) {
	ctx := r.Context()
	out := &ServerJSON{ID: rec.ID, Name: rec.Name, Mode: rec.Mode, Transport: rec.Transport, Command: rec.Command,
		Args: rec.Args, Env: maskMap(rec.Env), URL: rec.URL, Headers: maskMap(rec.Headers), Auth: rec.Auth,
		Enabled:       rec.Enabled,
		DisabledTools: rec.DisabledTools, ToolsError: rec.ToolsError, Tools: []ToolInfo{}, Status: normStatus(rec.Status), LastError: rec.LastError,
		CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt}
	if out.Args == nil {
		out.Args = []string{}
	}
	if out.DisabledTools == nil {
		out.DisabledTools = []string{}
	}
	var tools []ToolInfo
	if json.Unmarshal([]byte(rec.ToolsCache), &tools) == nil && tools != nil {
		out.Tools = tools
	}
	if rec.Auth == AuthOAuth {
		st, err := loadOAuth(ctx, h.d, rec.ID)
		if err != nil {
			return nil, err
		}
		out.OAuth = &OAuthJSON{Status: st.status(), ClientID: st.ClientID, ManualClient: st.ManualClient,
			HasClientSecret: st.ClientSecret != "", Scopes: st.Scopes, RedirectURI: h.callbackURL(r)}
		if st.Token != nil && !st.Token.Expiry.IsZero() {
			ms := st.Token.Expiry.UnixMilli()
			out.OAuth.ExpiresAt = &ms
		}
	}
	devs, err := assign.DevicesWithItem(ctx, h.d.DB, assign.KindMCP, rec.ID)
	if err != nil {
		return nil, err
	}
	out.UsedBy.Devices = len(devs)
	if err := h.d.DB.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM client_mcp WHERE mcp_id=?`, rec.ID).
		Scan(&out.UsedBy.Clients); err != nil {
		return nil, err
	}
	return out, nil
}

// normalize trims fields and clears those that do not apply to the transport.
func normalize(rec *record) {
	rec.Name = strings.TrimSpace(rec.Name)
	rec.Command = strings.TrimSpace(rec.Command)
	rec.URL = strings.TrimSpace(rec.URL)
	if rec.Mode == "" {
		rec.Mode = ModeRemote
	}
	if rec.Auth = strings.TrimSpace(rec.Auth); rec.Auth == "" {
		rec.Auth = AuthHeaders
	}
	if rec.Transport == "" {
		if rec.Command != "" {
			rec.Transport = TransportStdio
		} else if rec.URL != "" {
			rec.Transport = TransportHTTP
		}
	}
	switch rec.Transport {
	case TransportStdio:
		rec.URL, rec.Headers = "", nil
	case TransportHTTP:
		rec.Command, rec.Args, rec.Env = "", nil, nil
	}
	if rec.Args == nil {
		rec.Args = []string{}
	}
}

// validate returns a user-facing problem or "".
func validate(rec *record) string {
	if err := CheckName(rec.Name); err != nil {
		if err == ErrReservedName {
			return `the name "` + ReservedName + `" is reserved for the hub gateway`
		}
		return "invalid name: use 1-48 lowercase letters, digits and dashes"
	}
	if rec.Mode != ModeRemote && rec.Mode != ModeLocal {
		return `mode must be "remote" or "local"`
	}
	switch rec.Transport {
	case TransportStdio:
		if rec.Command == "" {
			return "stdio servers need a command"
		}
	case TransportHTTP:
		u, err := url.Parse(rec.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "http servers need an http(s) URL"
		}
	case "sse":
		return "SSE transport is not supported in v1; use streamable HTTP"
	default:
		return `transport must be "stdio" or "http"`
	}
	switch rec.Auth {
	case AuthHeaders:
	case AuthNone, AuthOAuth:
		if rec.Mode != ModeRemote || rec.Transport != TransportHTTP {
			return `auth "none" and "oauth" apply only to remote (hub-side) HTTP servers`
		}
	default:
		return `auth must be "none", "headers" or "oauth"`
	}
	for k, v := range rec.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") {
			return "invalid environment variable name"
		}
		if v == Masked {
			return "env " + k + ": masked value has no stored secret"
		}
	}
	for k, v := range rec.Headers {
		if k == "" || strings.ContainsAny(k, ": \r\n") {
			return "invalid header name"
		}
		if v == Masked {
			return "header " + k + ": masked value has no stored secret"
		}
	}
	return ""
}

func isUnique(err error) bool { return store.IsUnique(err) }

var errExists = errors.New("an MCP server with this name already exists")

func (h handler) insert(ctx context.Context, rec *record) error {
	envEnc, err := sealMap(h.d, rec.Env)
	if err != nil {
		return err
	}
	hdrEnc, err := sealMap(h.d, rec.Headers)
	if err != nil {
		return err
	}
	args, _ := json.Marshal(rec.Args)
	now := time.Now().UnixMilli()
	rec.ID, rec.CreatedAt, rec.UpdatedAt, rec.Status = store.NewID(), now, now, StatusUnknown
	_, err = h.d.DB.SQL.ExecContext(ctx, `INSERT INTO mcp_servers(id,name,mode,transport,command,args,env_enc,url,
 headers_enc,auth,enabled,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		rec.ID, rec.Name, rec.Mode, rec.Transport, rec.Command, string(args), envEnc, rec.URL, hdrEnc, rec.Auth,
		rec.Enabled, rec.Status, now, now)
	if isUnique(err) {
		return errExists
	}
	return err
}

func (h handler) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.Error(w, 404, "not found")
	case errors.Is(err, errExists):
		httpx.Error(w, 409, err.Error())
	default:
		httpx.Error(w, 500, "internal error")
	}
}

func (h handler) respond(w http.ResponseWriter, r *http.Request, status int, rec *record) {
	out, err := h.toJSON(r, rec)
	if err != nil {
		h.fail(w, err)
		return
	}
	httpx.JSON(w, status, out)
}

func (h handler) list(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rows, err := h.d.DB.SQL.QueryContext(ctx, `SELECT `+selectCols+` FROM mcp_servers ORDER BY name`)
	if err != nil {
		h.fail(w, err)
		return
	}
	var recs []*record
	for rows.Next() {
		rec, err := h.scan(rows)
		if err != nil {
			rows.Close()
			h.fail(w, err)
			return
		}
		recs = append(recs, rec)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		h.fail(w, err)
		return
	}
	out := []*ServerJSON{}
	for _, rec := range recs {
		j, err := h.toJSON(r, rec)
		if err != nil {
			h.fail(w, err)
			return
		}
		out = append(out, j)
	}
	httpx.JSON(w, 200, out)
}

func (h handler) get(w http.ResponseWriter, r *http.Request) {
	rec, err := h.load(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	h.respond(w, r, 200, rec)
}

type serverBody struct {
	Name      string            `json:"name"`
	Mode      string            `json:"mode"`
	Transport string            `json:"transport"`
	Command   string            `json:"command"`
	Args      []string          `json:"args"`
	Env       map[string]string `json:"env"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers"`
	Auth      string            `json:"auth"`
	Enabled   *bool             `json:"enabled"`
	// OAuth client entered by the owner (optional; empty = registration).
	OAuthClientID     string `json:"oauthClientId"`
	OAuthClientSecret string `json:"oauthClientSecret"`
	OAuthScopes       string `json:"oauthScopes"`
}

// oauthInput is the owner-entered OAuth client of a create/patch body
// (nil field = unchanged).
type oauthInput struct {
	ClientID, ClientSecret, Scopes *string
}

func (in oauthInput) empty() bool {
	return in.ClientID == nil && in.ClientSecret == nil && in.Scopes == nil
}

// apply merges in onto st and returns a user-facing problem or "". A client
// ID equal to the registered one keeps the registration; the secret
// round-trips masked and only belongs to an owner-entered client.
func (in oauthInput) apply(st *oauthState) string {
	if in.ClientID != nil {
		switch id := strings.TrimSpace(*in.ClientID); {
		case id == "":
			if st.ManualClient {
				st.ClientID, st.ClientSecret, st.ManualClient = "", "", false
			}
		case id != st.ClientID:
			st.ClientID, st.ClientSecret, st.ManualClient = id, "", true
		}
	}
	if in.ClientSecret != nil {
		switch v := *in.ClientSecret; {
		case v == Masked:
			if st.ClientSecret == "" {
				return "oauthClientSecret: masked value has no stored secret"
			}
		case !st.ManualClient:
			if v != "" {
				return "oauthClientSecret needs an oauthClientId"
			}
		default:
			st.ClientSecret = v
		}
	}
	if in.Scopes != nil {
		st.Scopes = strings.Join(strings.Fields(*in.Scopes), " ")
	}
	return ""
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (h handler) create(w http.ResponseWriter, r *http.Request) {
	var b serverBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	rec := &record{Name: b.Name, Mode: b.Mode, Transport: b.Transport, Command: b.Command, Args: b.Args,
		Env: b.Env, URL: b.URL, Headers: b.Headers, Auth: b.Auth, Enabled: b.Enabled == nil || *b.Enabled}
	normalize(rec)
	if msg := validate(rec); msg != "" {
		httpx.Error(w, 400, msg)
		return
	}
	in := oauthInput{optional(b.OAuthClientID), optional(b.OAuthClientSecret), optional(b.OAuthScopes)}
	st := &oauthState{}
	if msg := in.apply(st); msg != "" {
		httpx.Error(w, 400, msg)
		return
	}
	if err := h.insert(r.Context(), rec); err != nil {
		h.fail(w, err)
		return
	}
	if rec.Auth == AuthOAuth || !in.empty() {
		st.ServerID = rec.ID
		if err := saveOAuthConfig(r.Context(), h.d, h.d.DB.SQL, st); err != nil {
			h.fail(w, err)
			return
		}
	}
	h.d.Activity.Add(r.Context(), activity.KindMCP, rec.Name, "MCP server created", map[string]any{"mcpId": rec.ID})
	h.m.Reload(rec.ID)
	h.respond(w, r, 201, rec)
}

// mergeSecrets applies a sent secret map onto the stored one: masked values
// keep the stored value, keys absent from sent are deleted.
func mergeSecrets(stored, sent map[string]string) map[string]string {
	out := make(map[string]string, len(sent))
	for k, v := range sent {
		if old, ok := stored[k]; ok && v == Masked {
			v = old
		}
		out[k] = v // an unmatched masked value is left for validate to reject
	}
	return out
}

type patchBody struct {
	Name      *string           `json:"name"`
	Mode      *string           `json:"mode"`
	Transport *string           `json:"transport"`
	Command   *string           `json:"command"`
	Args      *[]string         `json:"args"`
	Env       map[string]string `json:"env"`
	URL       *string           `json:"url"`
	Headers   map[string]string `json:"headers"`
	Auth      *string           `json:"auth"`
	Enabled   *bool             `json:"enabled"`

	OAuthClientID     *string `json:"oauthClientId"`
	OAuthClientSecret *string `json:"oauthClientSecret"`
	OAuthScopes       *string `json:"oauthScopes"`
}

// connKey is the part of a record that affects how the hub connects.
func connKey(rec *record) string {
	b, _ := json.Marshal([]any{rec.Mode, rec.Transport, rec.Command, rec.Args, rec.Env, rec.URL, rec.Headers, rec.Auth})
	return string(b)
}

func (h handler) patch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var b patchBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	rec, err := h.load(ctx, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	normalize(rec) // so before/after compare like with like
	before, beforeURL := connKey(rec), rec.URL
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&rec.Name, b.Name)
	set(&rec.Mode, b.Mode)
	set(&rec.Transport, b.Transport)
	set(&rec.Command, b.Command)
	set(&rec.URL, b.URL)
	if b.Args != nil {
		rec.Args = *b.Args
	}
	if b.Env != nil {
		rec.Env = mergeSecrets(rec.Env, b.Env)
	}
	if b.Headers != nil {
		rec.Headers = mergeSecrets(rec.Headers, b.Headers)
	}
	if b.Enabled != nil {
		rec.Enabled = *b.Enabled
	}
	if b.Auth != nil {
		rec.Auth = *b.Auth
	} else if rec.Mode != ModeRemote || rec.Transport != TransportHTTP {
		rec.Auth = AuthHeaders // the only mode left for stdio/local servers
	}
	normalize(rec)
	if msg := validate(rec); msg != "" {
		httpx.Error(w, 400, msg)
		return
	}
	in := oauthInput{b.OAuthClientID, b.OAuthClientSecret, b.OAuthScopes}
	st, err := loadOAuth(ctx, h.d, rec.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	oldClient := st.ClientID + "\x00" + st.ClientSecret
	if msg := in.apply(st); msg != "" {
		httpx.Error(w, 400, msg)
		return
	}
	// A token belongs to its client and resource: a new one needs a new sign-in.
	dropToken := st.Token != nil && (st.ClientID+"\x00"+st.ClientSecret != oldClient || rec.URL != beforeURL)
	envEnc, err := sealMap(h.d, rec.Env)
	if err != nil {
		h.fail(w, err)
		return
	}
	hdrEnc, err := sealMap(h.d, rec.Headers)
	if err != nil {
		h.fail(w, err)
		return
	}
	args, _ := json.Marshal(rec.Args)
	rec.UpdatedAt = time.Now().UnixMilli()
	q := `UPDATE mcp_servers SET name=?, mode=?, transport=?, command=?, args=?, env_enc=?, url=?, headers_enc=?,
 auth=?, enabled=?, updated_at=?`
	qargs := []any{rec.Name, rec.Mode, rec.Transport, rec.Command, string(args), envEnc, rec.URL, hdrEnc,
		rec.Auth, rec.Enabled, rec.UpdatedAt}
	if connKey(rec) != before || dropToken {
		// The cached tools/status describe the old config. Otherwise leave
		// them alone: the manager may have updated them since we read the row.
		rec.Status, rec.LastError, rec.ToolsCache = StatusUnknown, "", "[]"
		q += `, status=?, last_error=?, tools_cache=?`
		qargs = append(qargs, rec.Status, rec.LastError, rec.ToolsCache)
	}
	tx, err := h.d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, q+` WHERE id=?`, append(qargs, rec.ID)...)
	if isUnique(err) {
		err = errExists
	}
	if err == nil && (rec.Auth == AuthOAuth || !in.empty()) {
		err = saveOAuthConfig(ctx, h.d, tx, st)
	}
	if err == nil && dropToken {
		err = storeToken(ctx, h.d, tx, rec.ID, nil, OAuthDisconnected)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	h.m.Reload(rec.ID)
	assign.NotifyItem(ctx, h.d, assign.KindMCP, rec.ID)
	h.d.Activity.Add(ctx, activity.KindMCP, rec.Name, "MCP server updated", map[string]any{"mcpId": rec.ID})
	h.respond(w, r, 200, rec)
}

func (h handler) delete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rec, err := h.load(ctx, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	// Collect devices while the assignment rows still identify them; notify
	// after commit so they see the server gone.
	devs, err := assign.DevicesWithItem(ctx, h.d.DB, assign.KindMCP, rec.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	tx, err := h.d.DB.SQL.BeginTx(ctx, nil)
	if err != nil {
		h.fail(w, err)
		return
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM assignments WHERE item_kind='mcp' AND item_id=?`,
		`DELETE FROM client_mcp WHERE mcp_id=?`,
		`DELETE FROM mcp_oauth_pending WHERE server_id=?`,
		`DELETE FROM mcp_servers WHERE id=?`,
	} {
		if _, err := tx.ExecContext(ctx, q, rec.ID); err != nil {
			h.fail(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		h.fail(w, err)
		return
	}
	for _, dev := range devs {
		h.d.Events.Notify(dev)
	}
	h.m.Reload(rec.ID)
	h.d.Activity.Add(ctx, activity.KindMCP, rec.Name, "MCP server deleted", map[string]any{"mcpId": rec.ID})
	w.WriteHeader(204)
}

func (h handler) test(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rec, err := h.load(ctx, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	if rec.Mode == ModeLocal {
		httpx.Error(w, 409, "local servers run on devices")
		return
	}
	if !rec.Enabled {
		httpx.Error(w, 409, "server is disabled")
		return
	}
	tools, err := h.m.Refresh(ctx, rec.ID)
	if err != nil {
		// A transition into status=error is already logged by the manager;
		// log here only when the server was failing before.
		if normStatus(rec.Status) == StatusError {
			h.d.Activity.Add(ctx, activity.KindMCP, rec.Name, "MCP server test failed: "+err.Error(), map[string]any{"mcpId": rec.ID})
		}
		httpx.Error(w, 502, err.Error())
		return
	}
	out := make([]ToolInfo, 0, len(tools))
	for _, t := range tools {
		out = append(out, ToolInfo{Name: t.Name, Description: t.Description})
	}
	h.d.Activity.Add(ctx, activity.KindMCP, rec.Name, "MCP server test ok", map[string]any{"mcpId": rec.ID, "tools": len(out)})
	httpx.JSON(w, 200, map[string]any{"tools": out})
}

func (h handler) putTools(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var b struct {
		DisabledTools []string `json:"disabledTools"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	rec, err := h.load(ctx, chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	dis := []string{}
	for _, t := range b.DisabledTools {
		if t = strings.TrimSpace(t); t != "" {
			dis = append(dis, t)
		}
	}
	sort.Strings(dis)
	dis = slices.Compact(dis)
	raw, _ := json.Marshal(dis)
	rec.UpdatedAt = time.Now().UnixMilli()
	if _, err := h.d.DB.SQL.ExecContext(ctx, `UPDATE mcp_servers SET disabled_tools=?, updated_at=? WHERE id=?`,
		string(raw), rec.UpdatedAt, rec.ID); err != nil {
		h.fail(w, err)
		return
	}
	rec.DisabledTools, rec.ToolsError = dis, ""
	h.m.NotifyToolsChanged(rec.ID)
	h.respond(w, r, 200, rec)
}

// importEntry is one server in a Claude-style mcpServers JSON.
type importEntry struct {
	Type    string            `json:"type"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type skippedEntry struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type renamedEntry struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (h handler) importJSON(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var b struct {
		JSON string `json:"json"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(b.JSON), &top); err != nil || top == nil {
		httpx.Error(w, 400, `expected a JSON object: {"mcpServers":{...}} or a map of servers`)
		return
	}
	entries := top
	if raw, ok := top["mcpServers"]; ok {
		entries = nil
		if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
			httpx.Error(w, 400, `"mcpServers" must be an object`)
			return
		}
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	res := struct {
		Created []*ServerJSON  `json:"created"`
		Skipped []skippedEntry `json:"skipped"`
		Renamed []renamedEntry `json:"renamed"`
	}{Created: []*ServerJSON{}, Skipped: []skippedEntry{}, Renamed: []renamedEntry{}}
	skip := func(name, reason string) { res.Skipped = append(res.Skipped, skippedEntry{name, reason}) }

	for _, key := range keys {
		var e importEntry
		if err := json.Unmarshal(entries[key], &e); err != nil {
			skip(key, "invalid entry")
			continue
		}
		if strings.EqualFold(e.Type, "sse") {
			skip(key, "SSE transport is not supported in v1; use streamable HTTP")
			continue
		}
		rec := &record{Mode: ModeRemote, Enabled: true, Command: e.Command, Args: e.Args, Env: e.Env,
			URL: e.URL, Headers: e.Headers}
		switch {
		case strings.TrimSpace(e.Command) != "":
			rec.Transport = TransportStdio
		case strings.TrimSpace(e.URL) != "":
			rec.Transport = TransportHTTP
		default:
			skip(key, "missing command or url")
			continue
		}
		rec.Name = Slugify(key)
		if err := CheckName(rec.Name); err != nil {
			skip(key, err.Error())
			continue
		}
		normalize(rec)
		if msg := validate(rec); msg != "" {
			skip(key, msg)
			continue
		}
		if err := h.insert(ctx, rec); errors.Is(err, errExists) {
			skip(key, "exists")
			continue
		} else if err != nil {
			h.fail(w, err)
			return
		}
		if rec.Name != key {
			res.Renamed = append(res.Renamed, renamedEntry{From: key, To: rec.Name})
		}
		h.m.Reload(rec.ID)
		j, err := h.toJSON(r, rec)
		if err != nil {
			h.fail(w, err)
			return
		}
		res.Created = append(res.Created, j)
	}
	if len(res.Created) > 0 {
		names := make([]string, 0, len(res.Created))
		for _, c := range res.Created {
			names = append(names, c.Name)
		}
		h.d.Activity.Add(ctx, activity.KindMCP, strings.Join(names, ", "), "MCP servers imported from JSON",
			map[string]any{"created": len(res.Created), "skipped": len(res.Skipped)})
	}
	httpx.JSON(w, 200, res)
}
