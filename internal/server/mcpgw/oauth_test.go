package mcpgw_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

// fakeOAuth is one httptest server acting as an OAuth-protected MCP server
// (/mcp, one echo tool) and its authorization server (metadata, /register,
// /authorize, /token, /revoke).
type fakeOAuth struct {
	t    *testing.T
	ts   *httptest.Server
	base string

	mu            sync.Mutex
	noDCR         bool
	revocationURL string // overrides the advertised revocation_endpoint
	failRefresh   bool
	registers     int
	refreshes     int
	n             int
	codes         map[string]url.Values // code → authorize query
	access        map[string]bool       // valid access tokens
	refresh       map[string]bool       // valid refresh tokens
	revoked       []string
	tokenRequests []url.Values
}

func newFakeOAuth(t *testing.T) *fakeOAuth {
	f := &fakeOAuth{t: t, codes: map[string]url.Values{}, access: map[string]bool{}, refresh: map[string]bool{}}
	s := mcp.NewServer(&mcp.Implementation{Name: "oauthfake", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "echo", Description: "Echo text back"},
		func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "oauth:" + in.Text}}}, nil, nil
		})
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		f.mu.Lock()
		ok := f.access[tok]
		f.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp", scope="mcp:read"`, f.base))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		stream.ServeHTTP(w, r)
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, map[string]any{"resource": f.base + "/mcp", "authorization_servers": []string{f.base},
			"scopes_supported": []string{"mcp:read", "mcp:write"}})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		meta := map[string]any{"issuer": f.base, "authorization_endpoint": f.base + "/authorize",
			"token_endpoint": f.base + "/token", "revocation_endpoint": f.base + "/revoke",
			"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post"}}
		if !f.noDCR {
			meta["registration_endpoint"] = f.base + "/register"
		}
		if f.revocationURL != "" {
			meta["revocation_endpoint"] = f.revocationURL
		}
		writeJSON(w, 200, meta)
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		var meta map[string]any
		json.NewDecoder(r.Body).Decode(&meta)
		f.mu.Lock()
		f.registers++
		id := fmt.Sprintf("dcr-%d", f.registers)
		f.mu.Unlock()
		meta["client_id"] = id
		writeJSON(w, 201, meta)
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		f.mu.Lock()
		f.n++
		code := fmt.Sprintf("code-%d", f.n)
		f.codes[code] = q
		f.mu.Unlock()
		back, _ := url.Parse(q.Get("redirect_uri"))
		bq := back.Query()
		bq.Set("code", code)
		bq.Set("state", q.Get("state"))
		bq.Set("iss", f.base)
		back.RawQuery = bq.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		req := url.Values{}
		for k, v := range r.PostForm {
			req[k] = v
		}
		if id, secret, ok := r.BasicAuth(); ok {
			req.Set("client_id", id)
			req.Set("client_secret", secret)
		}
		f.tokenRequests = append(f.tokenRequests, req)
		fail := func(code string) { writeJSON(w, 400, map[string]any{"error": code}) }
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			aq, ok := f.codes[r.PostForm.Get("code")]
			delete(f.codes, r.PostForm.Get("code"))
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			switch {
			case !ok:
				fail("invalid_grant")
				return
			case base64.RawURLEncoding.EncodeToString(sum[:]) != aq.Get("code_challenge"):
				fail("invalid_grant")
				return
			case r.PostForm.Get("redirect_uri") != aq.Get("redirect_uri"):
				fail("invalid_grant")
				return
			case r.PostForm.Get("resource") != f.base+"/mcp":
				fail("invalid_target")
				return
			}
		case "refresh_token":
			f.refreshes++
			rt := r.PostForm.Get("refresh_token")
			if f.failRefresh || !f.refresh[rt] {
				fail("invalid_grant")
				return
			}
			delete(f.refresh, rt)
		default:
			fail("unsupported_grant_type")
			return
		}
		f.n++
		at, rt := fmt.Sprintf("at-%d", f.n), fmt.Sprintf("rt-%d", f.n)
		f.access[at], f.refresh[rt] = true, true
		writeJSON(w, 200, map[string]any{"access_token": at, "token_type": "Bearer", "refresh_token": rt, "expires_in": 3600})
	})
	mux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		f.revoked = append(f.revoked, r.PostForm.Get("token"))
		delete(f.access, r.PostForm.Get("token"))
		delete(f.refresh, r.PostForm.Get("token"))
		f.mu.Unlock()
		w.WriteHeader(200)
	})
	f.ts = httptest.NewServer(mux)
	f.base = f.ts.URL
	t.Cleanup(func() { f.ts.CloseClientConnections(); f.ts.Close() })
	return f
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (f *fakeOAuth) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeOAuth) count(p *int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return *p
}

type oauthJSON struct {
	Auth  string `json:"auth"`
	OAuth *struct {
		Status          string `json:"status"`
		ClientID        string `json:"clientId"`
		ManualClient    bool   `json:"manualClient"`
		HasClientSecret bool   `json:"hasClientSecret"`
		Scopes          string `json:"scopes"`
		RedirectURI     string `json:"redirectUri"`
		ExpiresAt       *int64 `json:"expiresAt"`
	} `json:"oauth"`
	Status string `json:"status"`
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// oauthServer creates an auth=oauth server named name pointing at f.
func (e *env) oauthServer(f *fakeOAuth, name string, extra map[string]any) string {
	e.t.Helper()
	body := map[string]any{"name": name, "transport": "http", "url": f.base + "/mcp", "auth": "oauth"}
	for k, v := range extra {
		body[k] = v
	}
	var s mcpJSON
	e.json("POST", "/api/mcp", jsonStr(body), 201, &s)
	return s.ID
}

type startResp struct {
	URL         string `json:"url"`
	RedirectURI string `json:"redirectUri"`
}

func (e *env) oauthStart(id string) startResp {
	e.t.Helper()
	var st startResp
	e.json("POST", "/api/mcp/servers/"+id+"/oauth/start", "", 200, &st)
	return st
}

// authorize follows the authorize URL at the fake and returns the callback
// URL the provider sends the browser to.
func (e *env) authorize(authURL string) string {
	e.t.Helper()
	resp, err := noRedirect.Get(authURL)
	if err != nil {
		e.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		e.t.Fatalf("authorize = %d", resp.StatusCode)
	}
	return resp.Header.Get("Location")
}

// callback opens the callback URL like a browser (no session) and returns
// the response status, Location and body.
func (e *env) callback(cb string) (int, string, string) {
	e.t.Helper()
	resp, err := noRedirect.Get(cb)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Location"), string(b)
}

// connect runs the whole sign-in and returns the callback URL used.
func (e *env) connect(id string) string {
	e.t.Helper()
	cb := e.authorize(e.oauthStart(id).URL)
	code, loc, body := e.callback(cb)
	if code != http.StatusFound || loc != "/mcp-servers/"+id+"?oauth=connected" {
		e.t.Fatalf("callback = %d %q %s", code, loc, body)
	}
	return cb
}

func (e *env) tokenEnc(id string) string {
	e.t.Helper()
	var enc string
	if err := e.s.DB.SQL.QueryRow(`SELECT token_enc FROM mcp_oauth WHERE server_id=?`, id).Scan(&enc); err != nil {
		e.t.Fatal(err)
	}
	return enc
}

func (e *env) storedToken(id string) *oauth2.Token {
	e.t.Helper()
	enc := e.tokenEnc(id)
	if enc == "" {
		return nil
	}
	var tok oauth2.Token
	if err := e.s.Box.OpenJSON(enc, &tok); err != nil {
		e.t.Fatal(err)
	}
	return &tok
}

func (e *env) oauthGet(id string) oauthJSON {
	e.t.Helper()
	var o oauthJSON
	e.json("GET", "/api/mcp/"+id, "", 200, &o)
	return o
}

func TestOAuthStartRegistersAndBuildsURL(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)

	st := e.oauthStart(id)
	wantRedirect := e.ts.URL + "/api/mcp/oauth/callback"
	if st.RedirectURI != wantRedirect {
		t.Fatalf("redirectUri = %q, want %q", st.RedirectURI, wantRedirect)
	}
	u, err := url.Parse(st.URL)
	if err != nil || !strings.HasPrefix(st.URL, f.base+"/authorize?") {
		t.Fatalf("url = %q", st.URL)
	}
	q := u.Query()
	for k, want := range map[string]string{"code_challenge_method": "S256", "resource": f.base + "/mcp",
		"redirect_uri": wantRedirect, "client_id": "dcr-1", "response_type": "code", "scope": "mcp:read"} {
		if q.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, q.Get(k), want)
		}
	}
	if q.Get("state") == "" || q.Get("code_challenge") == "" {
		t.Fatalf("state/code_challenge missing: %v", q)
	}
	if n := f.count(&f.registers); n != 1 {
		t.Fatalf("registers = %d", n)
	}

	st2 := e.oauthStart(id)
	u2, _ := url.Parse(st2.URL)
	if n := f.count(&f.registers); n != 1 {
		t.Fatalf("second start registered again: %d", n)
	}
	if u2.Query().Get("client_id") != "dcr-1" || u2.Query().Get("state") == q.Get("state") {
		t.Fatalf("second url = %v", u2.Query())
	}
	if o := e.oauthGet(id); o.Auth != "oauth" || o.OAuth == nil || o.OAuth.Status != "disconnected" ||
		o.OAuth.RedirectURI != wantRedirect || o.OAuth.ClientID != "dcr-1" || o.OAuth.ManualClient {
		t.Fatalf("server = %+v %+v", o, o.OAuth)
	}
}

func TestOAuthCallbackStoresTokenAndConnects(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)
	// Without a token the upstream is never dialled.
	if st, _ := e.waitStatus(id, "needs_reauth"); st != "needs_reauth" {
		t.Fatalf("status before sign-in = %q", st)
	}
	e.connect(id)

	o := e.oauthGet(id)
	if o.OAuth == nil || o.OAuth.Status != "connected" || o.OAuth.ExpiresAt == nil {
		t.Fatalf("oauth = %+v", o.OAuth)
	}
	enc := e.tokenEnc(id)
	if enc == "" || strings.Contains(enc, "at-") || strings.Contains(enc, "rt-") {
		t.Fatalf("token_enc = %q", enc)
	}
	if tok := e.storedToken(id); tok.AccessToken == "" || tok.RefreshToken == "" {
		t.Fatalf("stored token = %+v", tok)
	}
	c := e.newClient("c", access{MCPID: id})
	cs := e.gwClient(c.Token, nil)
	if got := names(t, cs); got != "linear__echo" {
		t.Fatalf("tools = %s", got)
	}
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "linear__echo", Arguments: map[string]any{"text": "hi"}})
	if err != nil || resultText(t, res) != "oauth:hi" {
		t.Fatalf("call = %+v %v", res, err)
	}
	if st, _ := e.status(id); st != "ok" {
		t.Fatalf("status = %q", st)
	}
}

// waitStatus polls the server status until it equals want (or times out).
func (e *env) waitStatus(id, want string) (string, string) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, le := e.status(id)
		if st == want || time.Now().After(deadline) {
			return st, le
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOAuthCallbackStateSingleUse(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)
	cb := e.connect(id)
	before := e.tokenEnc(id)

	code, _, body := e.callback(cb)
	if code != 400 || !strings.Contains(body, "This sign-in link expired or was already used. Start again from the MCP server page.") {
		t.Fatalf("replay = %d %s", code, body)
	}
	if e.tokenEnc(id) != before {
		t.Fatal("token changed by replay")
	}
}

func TestOAuthCallbackExpiredState(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)
	cb := e.authorize(e.oauthStart(id).URL)
	e.exec(`UPDATE mcp_oauth_pending SET created_at=?`, time.Now().Add(-11*time.Minute).UnixMilli())

	code, _, body := e.callback(cb)
	if code != 400 || !strings.Contains(body, "expired") {
		t.Fatalf("callback = %d %s", code, body)
	}
	if e.tokenEnc(id) != "" || len(f.tokenRequests) != 0 {
		t.Fatal("token stored for expired state")
	}
}

func TestOAuthCallbackIssuerMismatch(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)
	cb, _ := url.Parse(e.authorize(e.oauthStart(id).URL))
	q := cb.Query()
	q.Set("iss", "https://evil.example")
	cb.RawQuery = q.Encode()

	if code, _, body := e.callback(cb.String()); code != 400 {
		t.Fatalf("callback = %d %s", code, body)
	}
	if e.tokenEnc(id) != "" || len(f.tokenRequests) != 0 {
		t.Fatal("token stored despite issuer mismatch")
	}
}

func TestOAuthCallbackProviderError(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)
	cb, _ := url.Parse(e.authorize(e.oauthStart(id).URL))
	q := cb.Query()
	q.Del("code")
	q.Set("error", "access_denied")
	cb.RawQuery = q.Encode()

	code, loc, _ := e.callback(cb.String())
	if code != http.StatusFound || !strings.HasPrefix(loc, "/mcp-servers/"+id+"?oauth=error&message=") ||
		!strings.Contains(loc, "access_denied") {
		t.Fatalf("callback = %d %q", code, loc)
	}
	if e.tokenEnc(id) != "" {
		t.Fatal("token stored after provider error")
	}
}

// expireToken rewrites the stored token as expired and reloads the upstream.
func (e *env) expireToken(id string) {
	e.t.Helper()
	tok := e.storedToken(id)
	tok.Expiry = time.Now().Add(-time.Hour)
	enc, err := e.s.Box.SealJSON(tok)
	if err != nil {
		e.t.Fatal(err)
	}
	e.exec(`UPDATE mcp_oauth SET token_enc=? WHERE server_id=?`, enc, id)
	e.s.MCP.Reload(id)
}

func TestOAuthRefreshPersists(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)
	e.connect(id)
	old := e.storedToken(id)
	e.expireToken(id)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := e.s.MCP.Call(ctx, id, "echo", json.RawMessage(`{"text":"x"}`))
	if err != nil || resultText(t, res) != "oauth:x" {
		t.Fatalf("call = %+v %v", res, err)
	}
	if n := f.count(&f.refreshes); n != 1 {
		t.Fatalf("refreshes = %d", n)
	}
	tok := e.storedToken(id)
	if tok.AccessToken == old.AccessToken || tok.RefreshToken == old.RefreshToken || !tok.Valid() {
		t.Fatalf("stored token not updated: %+v (old %+v)", tok, old)
	}
	if o := e.oauthGet(id); o.OAuth.Status != "connected" {
		t.Fatalf("oauth status = %q", o.OAuth.Status)
	}
}

func TestOAuthInvalidGrantNeedsReauth(t *testing.T) {
	f := newFakeOAuth(t)
	web := httpUpstream(t, "Bearer up")
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)
	webID := e.addServer("web", "http", "", nil, nil, web, map[string]string{"Authorization": "Bearer up"})
	e.connect(id)
	c := e.newClient("c", access{MCPID: id}, access{MCPID: webID})
	cs := e.gwClient(c.Token, nil)
	if got := names(t, cs); got != "linear__echo,web__echo" {
		t.Fatalf("tools = %s", got)
	}

	f.set(func() { f.failRefresh = true })
	e.expireToken(id)

	start := time.Now()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "linear__echo", Arguments: map[string]any{"text": "x"}})
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("call took %s", el)
	}
	if err == nil && !res.IsError {
		t.Fatalf("call succeeded: %+v", res)
	}
	if st, le := e.waitStatus(id, "needs_reauth"); st != "needs_reauth" {
		t.Fatalf("status = %q %q", st, le)
	}
	if n := f.count(&f.refreshes); n == 0 {
		t.Fatal("refresh never attempted")
	}
	if o := e.oauthGet(id); o.OAuth.Status != "needs_reauth" {
		t.Fatalf("oauth status = %q", o.OAuth.Status)
	}
	res, err = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "web__echo", Arguments: map[string]any{"text": "ok"}})
	if err != nil || resultText(t, res) != "http:ok" {
		t.Fatalf("web call = %+v %v", res, err)
	}
	// Once sign-in is needed the token endpoint is not hammered.
	refreshes := f.count(&f.refreshes)
	start = time.Now()
	cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "linear__echo", Arguments: map[string]any{"text": "x"}})
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("second call took %s", el)
	}
	if n := f.count(&f.refreshes); n != refreshes {
		t.Fatalf("refreshes %d → %d", refreshes, n)
	}
}

func TestOAuthNoDCRNeedsManualClient(t *testing.T) {
	f := newFakeOAuth(t)
	f.noDCR = true
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)

	b := e.json("POST", "/api/mcp/servers/"+id+"/oauth/start", "", 422, nil)
	if !strings.Contains(b, "This server doesn't support automatic registration. Enter a client ID (and secret) from the provider.") {
		t.Fatalf("body = %s", b)
	}
	e.json("PATCH", "/api/mcp/"+id, `{"oauthClientId":"manual-id"}`, 200, nil)
	st := e.oauthStart(id)
	u, _ := url.Parse(st.URL)
	if u.Query().Get("client_id") != "manual-id" {
		t.Fatalf("url = %s", st.URL)
	}
	if n := f.count(&f.registers); n != 0 {
		t.Fatalf("registers = %d", n)
	}
	if o := e.oauthGet(id); !o.OAuth.ManualClient || o.OAuth.ClientID != "manual-id" {
		t.Fatalf("oauth = %+v", o.OAuth)
	}
}

func TestOAuthDisconnectRevokes(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	id := e.oauthServer(f, "linear", nil)
	e.connect(id)
	tok := e.storedToken(id)

	var o oauthJSON
	e.json("DELETE", "/api/mcp/servers/"+id+"/oauth", "", 200, &o)
	if o.OAuth == nil || o.OAuth.Status != "disconnected" || o.OAuth.ExpiresAt != nil {
		t.Fatalf("oauth = %+v", o.OAuth)
	}
	f.mu.Lock()
	revoked := strings.Join(f.revoked, ",")
	f.mu.Unlock()
	if !strings.Contains(revoked, tok.RefreshToken) {
		t.Fatalf("revoked = %q, want %s", revoked, tok.RefreshToken)
	}
	if e.tokenEnc(id) != "" {
		t.Fatal("token kept")
	}
	if st, _ := e.waitStatus(id, "needs_reauth"); st != "needs_reauth" {
		t.Fatalf("status = %q", st)
	}
}

func TestServerJSONNeverLeaksSecrets(t *testing.T) {
	f := newFakeOAuth(t)
	e := newEnv(t)
	const secret = "s3cret-client-value"
	id := e.oauthServer(f, "linear", map[string]any{"oauthClientId": "manual-id", "oauthClientSecret": secret,
		"oauthScopes": "mcp:read mcp:write"})
	// The owner's scopes win over the challenge's.
	if u, _ := url.Parse(e.oauthStart(id).URL); u.Query().Get("scope") != "mcp:read mcp:write" {
		t.Fatalf("scope = %q", u.Query().Get("scope"))
	}
	e.connect(id)
	tok := e.storedToken(id)

	o := e.oauthGet(id)
	if !o.OAuth.HasClientSecret || !o.OAuth.ManualClient || o.OAuth.Scopes != "mcp:read mcp:write" {
		t.Fatalf("oauth = %+v", o.OAuth)
	}
	// A manual client's secret is used at the token endpoint.
	f.mu.Lock()
	sent := f.tokenRequests[0]
	f.mu.Unlock()
	if sent.Get("client_secret") != secret {
		t.Fatalf("token request = %v", sent)
	}
	// A masked secret round trip keeps the stored secret.
	e.json("PATCH", "/api/mcp/"+id, jsonStr(map[string]any{"oauthClientSecret": mask, "name": "linear2"}), 200, nil)
	if o := e.oauthGet(id); !o.OAuth.HasClientSecret {
		t.Fatal("masked round trip dropped the secret")
	}
	if e.tokenEnc(id) == "" {
		t.Fatal("unchanged client dropped the token")
	}
	for _, path := range []string{"/api/mcp", "/api/mcp/" + id, "/api/activity"} {
		_, body := e.do("GET", path, "")
		for _, s := range []string{secret, tok.AccessToken, tok.RefreshToken} {
			if strings.Contains(body, s) {
				t.Fatalf("%s leaks %q: %s", path, s, body)
			}
		}
	}
	// Clearing the client secret is explicit.
	e.json("PATCH", "/api/mcp/"+id, `{"oauthClientSecret":""}`, 200, nil)
	if o := e.oauthGet(id); o.OAuth.HasClientSecret {
		t.Fatal("secret not cleared")
	}
}

func TestOAuthAuthValidation(t *testing.T) {
	e := newEnv(t)
	e.json("POST", "/api/mcp", `{"name":"s","command":"/bin/true","auth":"oauth"}`, 400, nil)
	e.json("POST", "/api/mcp", `{"name":"l","mode":"local","url":"https://x.example/mcp","auth":"oauth"}`, 400, nil)
	e.json("POST", "/api/mcp", `{"name":"h","url":"https://x.example/mcp","auth":"bogus"}`, 400, nil)
	var s oauthJSON
	e.json("POST", "/api/mcp", `{"name":"plain","url":"https://x.example/mcp"}`, 201, &s)
	if s.Auth != "headers" || s.OAuth != nil {
		t.Fatalf("default = %+v", s)
	}
	var stdio mcpJSON
	e.json("POST", "/api/mcp", `{"name":"st","command":"/bin/true"}`, 201, &stdio)
	e.json("POST", "/api/mcp/servers/"+stdio.ID+"/oauth/start", "", 409, nil)
}

// Auth "none" sends no stored headers.
func TestAuthNoneSendsNoHeaders(t *testing.T) {
	url := httpUpstream(t, "")
	e := newEnv(t)
	var s mcpJSON
	e.json("POST", "/api/mcp", jsonStr(map[string]any{"name": "open", "url": url, "auth": "none",
		"headers": map[string]string{"Authorization": "Bearer up"}}), 201, &s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := e.s.MCP.Refresh(ctx, s.ID); err != nil {
		t.Fatal(err)
	}
}

// A revocation_endpoint from remote metadata that is plain http on a
// non-loopback host or a non-public literal IP is never called: tokens are
// not posted to internal hosts. Disconnect still clears the token.
func TestOAuthUnsafeRevocationEndpointNotCalled(t *testing.T) {
	for _, rev := range []string{"http://10.0.0.5/revoke", "https://169.254.169.254/revoke", "http://revoke.example.test/revoke"} {
		t.Run(rev, func(t *testing.T) {
			f := newFakeOAuth(t)
			f.revocationURL = rev
			e := newEnv(t)
			id := e.oauthServer(f, "linear", nil)
			e.connect(id)
			var stored string
			e.s.DB.SQL.QueryRow(`SELECT COALESCE(revocation_endpoint,'') FROM mcp_oauth WHERE server_id=?`, id).Scan(&stored)
			if stored != "" {
				t.Fatalf("stored revocation_endpoint = %q", stored)
			}
			// Even a stored unsafe endpoint (older row) is not called.
			e.exec(`UPDATE mcp_oauth SET revocation_endpoint=? WHERE server_id=?`, rev, id)
			start := time.Now()
			e.json("DELETE", "/api/mcp/servers/"+id+"/oauth", "", 200, nil)
			if el := time.Since(start); el > time.Second {
				t.Fatalf("disconnect took %s (endpoint dialled?)", el)
			}
			if e.tokenEnc(id) != "" {
				t.Fatal("token kept")
			}
			if n := len(f.revoked); n != 0 {
				t.Fatalf("revoked = %v", f.revoked)
			}
		})
	}
}
