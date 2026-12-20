package mcpgw

import (
	"context"
	"crypto/rand"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"

	"github.com/johannSo/ai-head/internal/server/activity"
	"github.com/johannSo/ai-head/internal/server/deps"
	"github.com/johannSo/ai-head/internal/server/httpx"
)

// CallbackPath is the single fixed OAuth redirect path of the hub.
const CallbackPath = "/api/mcp/oauth/callback"

// MountOAuthCallback registers the OAuth callback; mount it on the public
// (no session) router: the provider redirects the browser here.
func MountOAuthCallback(r chi.Router, d *deps.Deps, m *Manager) {
	h := handler{d: d, m: m}
	r.Get(CallbackPath, h.oauthCallback)
}

// oauthTarget loads a server that can use OAuth sign-in, answering the
// request itself (and returning nil) when it cannot.
func (h handler) oauthTarget(w http.ResponseWriter, r *http.Request) *record {
	rec, err := h.load(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		h.fail(w, err)
		return nil
	}
	if rec.Mode != ModeRemote || rec.Transport != TransportHTTP || rec.Auth != AuthOAuth {
		httpx.Error(w, 409, `OAuth sign-in needs a remote HTTP server with auth "oauth"`)
		return nil
	}
	return rec
}

// oauthStart discovers the server's authorization server, resolves the
// client (owner-entered, stored registration or a new one) and returns the
// authorize URL for the browser.
func (h handler) oauthStart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rec := h.oauthTarget(w, r)
	if rec == nil {
		return
	}
	st, err := loadOAuth(ctx, h.d, rec.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	redirectURI := h.callbackURL(r)
	disc, err := discover(ctx, rec.URL)
	if err != nil {
		httpx.Error(w, 502, "OAuth discovery failed: "+err.Error())
		return
	}
	asm := disc.asm
	reuse := !st.ManualClient && st.ClientID != "" && issuersEqual(st.Issuer, asm.Issuer) && st.RedirectURI == redirectURI
	if !st.ManualClient && !reuse {
		reg, err := registerClient(ctx, asm, redirectURI)
		if errors.Is(err, errNoRegistration) {
			httpx.Error(w, 422, err.Error())
			return
		} else if err != nil {
			httpx.Error(w, 502, "OAuth client registration failed: "+err.Error())
			return
		}
		st.ClientID, st.ClientSecret = reg.ClientID, reg.ClientSecret
	}
	st.Issuer, st.AuthEndpoint, st.TokenEndpoint = asm.Issuer, asm.AuthorizationEndpoint, asm.TokenEndpoint
	st.RevocationEndpoint, st.RedirectURI, st.Resource = asm.RevocationEndpoint, redirectURI, disc.resource
	if err := saveOAuthConfig(ctx, h.d, h.d.DB.SQL, st); err != nil {
		h.fail(w, err)
		return
	}

	conf := st.config()
	if conf.Scopes = strings.Fields(st.Scopes); len(conf.Scopes) == 0 {
		conf.Scopes = disc.scopes
	}
	verifier, state := oauth2.GenerateVerifier(), rand.Text()
	returnTo := ""
	if base := strings.TrimRight(h.d.PublicURL(r), "/"); !strings.HasPrefix(redirectURI, base+"/") {
		returnTo = base // the callback runs on a loopback address: send the browser back to the hub's own
	}
	if err := insertPending(ctx, h.d, state, pendingSignIn{ServerID: rec.ID, Verifier: verifier,
		RedirectURI: redirectURI, ReturnTo: returnTo, CreatedAt: time.Now()}); err != nil {
		h.fail(w, err)
		return
	}
	authURL := conf.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("resource", st.Resource))
	httpx.JSON(w, 200, map[string]string{"url": authURL, "redirectUri": redirectURI})
}

const expiredPage = "This sign-in link expired or was already used. Start again from the MCP server page."

// callbackPage answers the browser with a short HTML page.
func callbackPage(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><title>MCP sign-in</title></head>` +
		`<body style="font-family:system-ui,sans-serif;max-width:36rem;margin:4rem auto;padding:0 1rem">` +
		`<h1 style="font-size:1.25rem">MCP sign-in</h1><p>` + html.EscapeString(msg) + `</p>` +
		`<p><a href="/mcp-servers">MCP servers</a></p></body></html>`))
}

// backToServer redirects the browser to the server page with an outcome
// (?oauth=connected or ?oauth=error&message=…). base is the hub address to
// return to ("" for this origin).
func backToServer(w http.ResponseWriter, r *http.Request, base, id, outcome, msg string) {
	loc := base + "/mcp-servers/" + url.PathEscape(id) + "?oauth=" + outcome
	if msg != "" {
		loc += "&message=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, loc, http.StatusFound)
}

const hubTrouble = "Something went wrong on the hub. Start again from the MCP server page."

// signIn is the outcome of finishing a sign-in. rec is nil when the state
// was unknown or expired (nothing to go back to); msg is empty on success.
type signIn struct {
	rec      *record
	returnTo string
	status   int // HTTP status for a failure
	msg      string
}

// finishSignIn completes a sign-in from the provider's answer: single-use
// state, issuer check, code exchange, token stored sealed, upstream
// reconnected. wantID, if set, is the server the answer must belong to.
func (h handler) finishSignIn(ctx context.Context, q url.Values, wantID string) signIn {
	p, err := takePending(ctx, h.d, q.Get("state"))
	if err != nil {
		return signIn{status: 500, msg: hubTrouble}
	}
	if p == nil || time.Since(p.CreatedAt) > PendingTTL || wantID != "" && p.ServerID != wantID {
		return signIn{status: 400, msg: expiredPage}
	}
	rec, err := h.load(ctx, p.ServerID)
	if err != nil {
		return signIn{status: 400, msg: expiredPage} // server deleted meanwhile
	}
	st, err := loadOAuth(ctx, h.d, rec.ID)
	if err != nil {
		return signIn{status: 500, msg: hubTrouble}
	}
	if iss := q.Get("iss"); iss != "" && !issuersEqual(iss, st.Issuer) {
		return signIn{status: 400, msg: "The sign-in answer came from an unexpected authorization server. Start again from the MCP server page."}
	}
	fail := func(msg string) signIn {
		h.d.Activity.Add(ctx, activity.KindMCP, rec.Name, "MCP OAuth sign-in failed: "+msg, map[string]any{"mcpId": rec.ID})
		return signIn{rec: rec, returnTo: p.ReturnTo, status: 400, msg: msg}
	}
	if e := q.Get("error"); e != "" {
		msg := e
		if desc := q.Get("error_description"); desc != "" {
			msg += ": " + desc
		}
		return fail(msg)
	}
	code := q.Get("code")
	if code == "" {
		return fail("the provider sent no authorization code")
	}
	conf := st.config()
	conf.RedirectURL = p.RedirectURI
	xctx, cancel := context.WithTimeout(ctx, OAuthTokenTimeout)
	defer cancel()
	xctx = context.WithValue(xctx, oauth2.HTTPClient, tokenClient(OAuthTokenTimeout))
	tok, err := conf.Exchange(xctx, code, oauth2.VerifierOption(p.Verifier),
		oauth2.SetAuthURLParam("resource", st.Resource))
	if err != nil {
		msg := "token exchange failed"
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.ErrorCode != "" {
			msg += " (" + re.ErrorCode + ")"
		}
		return fail(msg)
	}
	if err := storeToken(ctx, h.d, h.d.DB.SQL, rec.ID, tok, OAuthConnected); err != nil {
		return signIn{status: 500, msg: hubTrouble}
	}
	h.d.DB.SQL.ExecContext(ctx, `UPDATE mcp_servers SET status=?, last_error='' WHERE id=?`, StatusUnknown, rec.ID)
	h.d.Activity.Add(ctx, activity.KindMCP, rec.Name, "MCP server signed in with OAuth", map[string]any{"mcpId": rec.ID})
	h.m.Reload(rec.ID)
	return signIn{rec: rec, returnTo: p.ReturnTo}
}

// oauthCallback is where the provider sends the browser.
func (h handler) oauthCallback(w http.ResponseWriter, r *http.Request) {
	res := h.finishSignIn(r.Context(), r.URL.Query(), "")
	switch {
	case res.msg == "":
		backToServer(w, r, res.returnTo, res.rec.ID, "connected", "")
	case res.rec == nil:
		callbackPage(w, res.status, res.msg)
	default:
		backToServer(w, r, res.returnTo, res.rec.ID, "error", res.msg)
	}
}

// oauthComplete finishes a sign-in from the address the browser ended on,
// pasted by the owner when the loopback callback could not load (browser on
// another machine than the hub).
func (h handler) oauthComplete(w http.ResponseWriter, r *http.Request) {
	rec := h.oauthTarget(w, r)
	if rec == nil {
		return
	}
	var b struct {
		URL string `json:"url"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, "invalid request body")
		return
	}
	raw := strings.TrimSpace(b.URL)
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		raw = raw[i+1:]
	}
	raw, _, _ = strings.Cut(raw, "#")
	q, err := url.ParseQuery(raw)
	if err != nil || q.Get("state") == "" {
		httpx.Error(w, 400, "paste the whole address from the browser, including ?code=...&state=...")
		return
	}
	res := h.finishSignIn(r.Context(), q, rec.ID)
	if res.msg != "" {
		httpx.Error(w, res.status, res.msg)
		return
	}
	h.respond(w, r, 200, res.rec)
}

// oauthDisconnect revokes (best effort) and forgets the server's tokens.
func (h handler) oauthDisconnect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rec := h.oauthTarget(w, r)
	if rec == nil {
		return
	}
	st, err := loadOAuth(ctx, h.d, rec.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	if st.Token != nil {
		revoke(ctx, st)
		if err := storeToken(ctx, h.d, h.d.DB.SQL, rec.ID, nil, OAuthDisconnected); err != nil {
			h.fail(w, err)
			return
		}
		h.d.Activity.Add(ctx, activity.KindMCP, rec.Name, "MCP server signed out of OAuth", map[string]any{"mcpId": rec.ID})
	}
	h.m.Reload(rec.ID)
	h.respond(w, r, 200, rec)
}
