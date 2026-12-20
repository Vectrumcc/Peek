package mcpgw

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"github.com/johannSo/ai-head/internal/server/httpx"
	"github.com/johannSo/ai-head/internal/version"
)

// OAuth timing knobs; package vars so tests can shorten them.
var (
	OAuthDiscoveryTimeout = 10 * time.Second // each discovery/registration request
	OAuthTokenTimeout     = 15 * time.Second // code exchange and refresh
	OAuthRevokeTimeout    = 5 * time.Second  // best-effort revocation on disconnect
)

// ErrNeedsReauth means the server's OAuth sign-in is missing or no longer
// valid; only the owner can fix it (Connect on the MCP server page).
var ErrNeedsReauth = errors.New("OAuth sign-in needed: connect this server again on its MCP server page")

// Endpoints come from metadata a remote server controls, so every OAuth
// request (discovery, registration, token, revocation) dials through
// publicTransport: like oauthex's discovery transport it refuses private,
// link-local, CGNAT, multicast and unspecified addresses (loopback stays
// allowed, as in oauthex, for local development) at dial time, so a
// hostname resolving to an internal address is refused too.
var publicTransport = sync.OnceValue(func() http.RoundTripper {
	base := http.DefaultTransport.(*http.Transport)
	if proxyConfigured(base) {
		return base // the dial goes to the proxy; it decides
	}
	t := base.Clone()
	t.DialContext = (&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				host = address
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return fmt.Errorf("refusing non-IP dial address %q", host)
			}
			return checkPublicIP(ip)
		},
	}).DialContext
	return t
})

func proxyConfigured(t *http.Transport) bool {
	if t.Proxy == nil {
		return false
	}
	req, err := http.NewRequest(http.MethodGet, "https://proxy-check.invalid", nil)
	if err != nil {
		return false
	}
	u, err := t.Proxy(req)
	return err == nil && u != nil
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// checkPublicIP refuses addresses an OAuth request must not reach: private
// (RFC 1918 / ULA), link-local (incl. cloud metadata 169.254.169.254),
// CGNAT, multicast, unspecified. Loopback is allowed.
func checkPublicIP(ip netip.Addr) error {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || cgnat.Contains(ip) {
		return fmt.Errorf("refusing OAuth request to non-public address %s", ip)
	}
	return nil
}

// safeEndpoint reports whether an endpoint from remote metadata may be
// called: https or loopback, and no literal non-public IP.
func safeEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Hostname()
	ip, ipErr := netip.ParseAddr(host)
	loopback := strings.EqualFold(host, "localhost") || ipErr == nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return false
	}
	return ipErr != nil || checkPublicIP(ip) == nil
}

// discoveryClient is used for metadata and registration requests. oauthex
// keeps its own redirect checks (CheckRedirect is unset).
func discoveryClient() *http.Client {
	return &http.Client{Timeout: OAuthDiscoveryTimeout, Transport: publicTransport()}
}

// tokenClient talks to token and revocation endpoints; never follows a
// redirect to another host (the request carries the client secret/tokens).
func tokenClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: publicTransport(), CheckRedirect: httpx.SameHostRedirect}
}

// discovered is what the hub learned about a server's authorization setup.
type discovered struct {
	resource string   // RFC 8707 resource indicator (PRM resource, else the server URL)
	scopes   []string // from the 401 challenge, else PRM scopes_supported
	asm      *oauthex.AuthServerMeta
}

// discover runs MCP authorization discovery for serverURL: an
// unauthenticated initialize for the 401 challenge, RFC 9728 protected
// resource metadata (challenge URL, then well-known), RFC 8414 / OIDC
// authorization server metadata.
func discover(ctx context.Context, serverURL string) (*discovered, error) {
	challenges := probe(ctx, serverURL)
	prm, err := resourceMetadata(ctx, challenges, serverURL)
	if err != nil {
		return nil, err
	}
	issuer := prm.AuthorizationServers[0]
	asm, err := auth.GetAuthServerMetadata(ctx, issuer, discoveryClient())
	if err != nil {
		return nil, fmt.Errorf("authorization server metadata: %w", err)
	}
	if asm == nil {
		// 2025-03-26 servers without metadata: fixed endpoints on the issuer.
		base := strings.TrimRight(issuer, "/")
		asm = &oauthex.AuthServerMeta{Issuer: issuer, AuthorizationEndpoint: base + "/authorize",
			TokenEndpoint: base + "/token", RegistrationEndpoint: base + "/register"}
	}
	if m := asm.CodeChallengeMethodsSupported; len(m) > 0 && !slices.Contains(m, "S256") {
		return nil, fmt.Errorf("authorization server %s does not support PKCE S256", asm.Issuer)
	}
	if asm.AuthorizationEndpoint == "" || asm.TokenEndpoint == "" {
		return nil, fmt.Errorf("authorization server %s metadata lacks endpoints", asm.Issuer)
	}
	for _, e := range []struct{ name, url string }{
		{"token_endpoint", asm.TokenEndpoint}, {"registration_endpoint", asm.RegistrationEndpoint},
	} {
		if e.url != "" && !safeEndpoint(e.url) {
			return nil, fmt.Errorf("authorization server %s: %s %q is not https or points at a non-public address",
				asm.Issuer, e.name, e.url)
		}
	}
	// Revocation is best effort: an unsafe endpoint is simply not used.
	if !safeEndpoint(asm.RevocationEndpoint) {
		asm.RevocationEndpoint = ""
	}
	d := &discovered{resource: prm.Resource, asm: asm}
	if d.scopes = challengeScopes(challenges); len(d.scopes) == 0 {
		d.scopes = prm.ScopesSupported
	}
	return d, nil
}

// probe sends an unauthenticated initialize and returns the challenges of a
// 401/403 answer (none for any other outcome).
func probe(ctx context.Context, serverURL string) []oauthex.Challenge {
	status, hdr, err := probeStatus(ctx, serverURL)
	if err != nil || status != http.StatusUnauthorized && status != http.StatusForbidden {
		return nil
	}
	cs, _ := oauthex.ParseWWWAuthenticate(hdr.Values("WWW-Authenticate"))
	return cs
}

// probeStatus sends an unauthenticated initialize and returns the answer's
// status and headers.
func probeStatus(ctx context.Context, serverURL string) (int, http.Header, error) {
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18",`+
		`"capabilities":{},"clientInfo":{"name":"aihead","version":%q}}}`, version.Version)
	ctx, cancel := context.WithTimeout(ctx, OAuthDiscoveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := headerClient(nil).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, resp.Header, nil
}

func challengeParam(cs []oauthex.Challenge, key string) string {
	for _, c := range cs {
		if c.Scheme == "bearer" && c.Params[key] != "" {
			return c.Params[key]
		}
	}
	for _, c := range cs {
		if c.Params[key] != "" {
			return c.Params[key]
		}
	}
	return ""
}

func challengeScopes(cs []oauthex.Challenge) []string {
	return strings.Fields(challengeParam(cs, "scope"))
}

// resourceMetadata fetches the protected resource metadata, falling back to
// the 2025-03-26 convention (the server's origin is the issuer).
func resourceMetadata(ctx context.Context, cs []oauthex.Challenge, serverURL string) (*oauthex.ProtectedResourceMetadata, error) {
	type candidate struct{ url, resource string }
	var cands []candidate
	if u := challengeParam(cs, "resource_metadata"); u != "" {
		cands = append(cands, candidate{u, serverURL})
	}
	su, err := url.Parse(serverURL)
	if err != nil {
		return nil, err
	}
	origin := *su
	origin.Path, origin.RawPath, origin.RawQuery, origin.Fragment = "", "", "", ""
	wk := origin
	wk.Path = "/.well-known/oauth-protected-resource/" + strings.TrimLeft(su.Path, "/")
	cands = append(cands, candidate{wk.String(), serverURL})
	wk.Path = "/.well-known/oauth-protected-resource"
	cands = append(cands, candidate{wk.String(), origin.String()})
	for _, c := range cands {
		prm, err := oauthex.GetProtectedResourceMetadata(ctx, c.url, c.resource, discoveryClient())
		if err != nil || prm == nil {
			continue
		}
		if len(prm.AuthorizationServers) == 0 {
			return nil, errors.New("protected resource metadata lists no authorization server")
		}
		return prm, nil
	}
	return &oauthex.ProtectedResourceMetadata{Resource: canonicalResource(serverURL),
		AuthorizationServers: []string{origin.String()}}, nil
}

// canonicalResource is the server URL as an RFC 8707 resource: lowercase
// scheme and host, no fragment.
func canonicalResource(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.Scheme, u.Host, u.Fragment = strings.ToLower(u.Scheme), strings.ToLower(u.Host), ""
	return u.String()
}

// errNoRegistration is answered with 422: the owner must enter a client.
var errNoRegistration = errors.New("This server doesn't support automatic registration. Enter a client ID (and secret) from the provider.")

// registerClient performs RFC 7591 dynamic client registration.
func registerClient(ctx context.Context, asm *oauthex.AuthServerMeta, redirectURI string) (*oauthex.ClientRegistrationResponse, error) {
	if asm.RegistrationEndpoint == "" {
		return nil, errNoRegistration
	}
	method := "none"
	if sup := asm.TokenEndpointAuthMethodsSupported; len(sup) > 0 && !slices.Contains(sup, "none") {
		method = "client_secret_basic"
		if slices.Contains(sup, "client_secret_post") {
			method = "client_secret_post"
		}
	}
	return oauthex.RegisterClient(ctx, asm.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
		RedirectURIs:            []string{redirectURI},
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: method,
		ClientName:              "ai-head",
	}, discoveryClient())
}

func issuersEqual(a, b string) bool { return strings.TrimRight(a, "/") == strings.TrimRight(b, "/") }

// revoke revokes the token at the RFC 7009 endpoint (refresh token first),
// best effort.
func revoke(ctx context.Context, st *oauthState) {
	if st.RevocationEndpoint == "" || st.Token == nil || !safeEndpoint(st.RevocationEndpoint) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, OAuthRevokeTimeout)
	defer cancel()
	c := tokenClient(OAuthRevokeTimeout)
	for _, t := range []struct{ tok, hint string }{
		{st.Token.RefreshToken, "refresh_token"}, {st.Token.AccessToken, "access_token"},
	} {
		if t.tok == "" {
			continue
		}
		form := url.Values{"token": {t.tok}, "token_type_hint": {t.hint}}
		if st.ClientSecret == "" {
			form.Set("client_id", st.ClientID)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, st.RevocationEndpoint, strings.NewReader(form.Encode()))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if st.ClientSecret != "" {
			req.SetBasicAuth(url.QueryEscape(st.ClientID), url.QueryEscape(st.ClientSecret))
		}
		resp, err := c.Do(req)
		if err != nil {
			return
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
	}
}

// oauthHandler implements auth.OAuthHandler for one upstream. It never
// prompts: a missing, expired or rejected sign-in flags the server as
// needing re-authorization and fails the request at once.
type oauthHandler struct {
	m    *Manager
	id   string
	conf *oauth2.Config

	mu     sync.Mutex
	src    oauth2.TokenSource // refreshing source; nil without a token
	last   *oauth2.Token      // last token seen (to detect refreshes)
	enc    string             // its stored ciphertext
	reauth string             // non-empty once sign-in is needed: why
}

func newOAuthHandler(m *Manager, st *oauthState) *oauthHandler {
	h := &oauthHandler{m: m, id: st.ServerID, conf: st.config(), enc: st.TokenEnc}
	switch {
	case st.Token == nil:
		h.reauth = "not signed in"
	case st.Status == OAuthNeedsReauth:
		h.reauth = "the sign-in expired or was revoked"
	default:
		// Refreshes outlive any one request: bind them to the manager.
		ctx := context.WithValue(m.ctx, oauth2.HTTPClient, tokenClient(OAuthTokenTimeout))
		h.last, h.src = st.Token, h.conf.TokenSource(ctx, st.Token)
	}
	return h
}

// needsReauth returns why sign-in is needed, or "".
func (h *oauthHandler) needsReauth() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reauth
}

// flag records that sign-in is needed and persists it (unless the stored
// token was replaced meanwhile).
func (h *oauthHandler) flag(reason string) {
	h.mu.Lock()
	if h.reauth != "" {
		h.mu.Unlock()
		return
	}
	h.reauth = reason
	enc := h.enc
	h.mu.Unlock()
	markNeedsReauth(context.Background(), h.m.d, h.id, enc)
}

// TokenSource implements auth.OAuthHandler.
func (h *oauthHandler) TokenSource(context.Context) (oauth2.TokenSource, error) {
	if r := h.needsReauth(); r != "" {
		return nil, fmt.Errorf("%w (%s)", ErrNeedsReauth, r)
	}
	return h, nil
}

// Token returns a valid access token, refreshing (and persisting the
// refreshed token) when needed.
func (h *oauthHandler) Token() (*oauth2.Token, error) {
	h.mu.Lock()
	src, last, reauth := h.src, h.last, h.reauth
	h.mu.Unlock()
	if reauth != "" || src == nil {
		return nil, fmt.Errorf("%w (%s)", ErrNeedsReauth, reauth)
	}
	if !last.Valid() && last.RefreshToken == "" {
		h.flag("the access token expired and there is no refresh token")
		return nil, ErrNeedsReauth
	}
	tok, err := src.Token()
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) {
			// invalid_grant or any other answer from the token endpoint:
			// the refresh token is no good. Not the description: it is
			// provider text.
			why := re.ErrorCode
			if why == "" && re.Response != nil {
				why = fmt.Sprintf("HTTP %d", re.Response.StatusCode)
			}
			h.flag("token refresh failed: " + why)
			return nil, ErrNeedsReauth
		}
		return nil, err // network trouble: retry later
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if tok.AccessToken != h.last.AccessToken || tok.RefreshToken != h.last.RefreshToken {
		h.last = tok
		if enc, ok, err := swapToken(context.Background(), h.m.d, h.id, h.enc, tok); err == nil && ok {
			h.enc = enc
		}
	}
	return tok, nil
}

// Authorize implements auth.OAuthHandler: the server rejected our token. A
// human has to sign in again, so fail instead of starting a flow.
func (h *oauthHandler) Authorize(_ context.Context, _ *http.Request, resp *http.Response) error {
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	cs, _ := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if resp.StatusCode == http.StatusForbidden && challengeParam(cs, "error") != "insufficient_scope" {
		return fmt.Errorf("the server refused access (HTTP 403)")
	}
	reason := "the server rejected the access token"
	if resp.StatusCode == http.StatusForbidden {
		reason = "the server needs more scopes"
	}
	h.flag(reason)
	return fmt.Errorf("%w (%s)", ErrNeedsReauth, reason)
}
