package auth_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/johannSo/ai-head/internal/server"
)

// setupCodes maps a test server URL to its first-run setup code.
var setupCodes sync.Map

// setupBody is creds plus the server's setup code.
func setupBody(ts *httptest.Server) string {
	c, _ := setupCodes.Load(ts.URL)
	return creds2(c.(string))
}

func loopback() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")} }

func newSrv(t *testing.T) *httptest.Server { return newSrvWith(t, server.Config{}) }

func newSrvWith(t *testing.T, cfg server.Config) *httptest.Server {
	t.Helper()
	cfg.DataDir = t.TempDir()
	cfg.DistFS = fstest.MapFS{"index.html": {Data: []byte("<html>SPA</html>")}}
	s, err := server.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	setupCodes.Store(ts.URL, s.SetupCode())
	t.Cleanup(func() { ts.Close(); s.DB.SQL.Close() })
	return ts
}

func do(t *testing.T, method, url, body string, hdr map[string]string, cookies ...*http.Cookie) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var xrw = map[string]string{"X-Requested-With": "aihead"}

const creds = `{"username":"owner","password":"supersecret"}`

func sessionCookie(resp *http.Response) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == "aihead_session" {
			return c
		}
	}
	return nil
}

func TestSetupOnlyOnce(t *testing.T) {
	ts := newSrv(t)
	_, b := do(t, "GET", ts.URL+"/api/setup/status", "", nil)
	if !strings.Contains(b, `"needsSetup":true`) {
		t.Fatalf("status = %s", b)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil); r.StatusCode != 201 {
		t.Fatalf("first setup = %d", r.StatusCode)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil); r.StatusCode != 409 {
		t.Fatalf("second setup = %d, want 409", r.StatusCode)
	}
	_, b = do(t, "GET", ts.URL+"/api/setup/status", "", nil)
	if !strings.Contains(b, `"needsSetup":false`) {
		t.Fatalf("status = %s", b)
	}
}

func TestSetupShortPassword(t *testing.T) {
	ts := newSrv(t)
	if r, _ := do(t, "POST", ts.URL+"/api/setup", `{"username":"o","password":"short","setupCode":"`+code0(ts)+`"}`, nil); r.StatusCode != 400 {
		t.Fatalf("got %d", r.StatusCode)
	}
}

func TestSetupBlankUsername(t *testing.T) {
	ts := newSrv(t)
	r, b := do(t, "POST", ts.URL+"/api/setup", `{"username":"  ","password":"supersecret","setupCode":"`+code0(ts)+`"}`, nil)
	if r.StatusCode != 400 || !strings.Contains(b, "username required") {
		t.Fatalf("got %d %s", r.StatusCode, b)
	}
}

func TestLoginLogoutMe(t *testing.T) {
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil)
	if r, _ := do(t, "GET", ts.URL+"/api/auth/me", "", nil); r.StatusCode != 401 {
		t.Fatalf("me without cookie = %d", r.StatusCode)
	}
	resp, _ := do(t, "POST", ts.URL+"/api/auth/login", creds, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("login = %d", resp.StatusCode)
	}
	c := sessionCookie(resp)
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Secure {
		t.Fatalf("bad cookie %+v", c)
	}
	if c.MaxAge != 30*24*3600 {
		t.Fatalf("maxAge = %d", c.MaxAge)
	}
	r, b := do(t, "GET", ts.URL+"/api/auth/me", "", nil, c)
	if r.StatusCode != 200 || !strings.Contains(b, `"username":"owner"`) {
		t.Fatalf("me = %d %s", r.StatusCode, b)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/auth/logout", "", xrw, c); r.StatusCode != 204 {
		t.Fatalf("logout = %d", r.StatusCode)
	}
	if r, _ := do(t, "GET", ts.URL+"/api/auth/me", "", nil, c); r.StatusCode != 401 {
		t.Fatalf("me after logout = %d", r.StatusCode)
	}
}

func TestSecureCookieBehindProxy(t *testing.T) {
	// The test client connects from 127.0.0.1, which is a trusted proxy here.
	ts := newSrvWith(t, server.Config{TrustedProxies: loopback()})
	do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil)
	resp, _ := do(t, "POST", ts.URL+"/api/auth/login", creds, map[string]string{"X-Forwarded-Proto": "https"})
	if c := sessionCookie(resp); c == nil || !c.Secure {
		t.Fatalf("cookie not secure: %+v", c)
	}
}

func TestSecureCookieIgnoresXFPFromUntrustedPeer(t *testing.T) {
	ts := newSrv(t) // no trusted proxies
	do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil)
	resp, _ := do(t, "POST", ts.URL+"/api/auth/login", creds, map[string]string{"X-Forwarded-Proto": "https"})
	if c := sessionCookie(resp); c == nil || c.Secure {
		t.Fatalf("cookie secure on spoofed header: %+v", c)
	}
}

func TestLoginTrimsUsername(t *testing.T) {
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil)
	r, b := do(t, "POST", ts.URL+"/api/auth/login", `{"username":"  owner ","password":"supersecret"}`, nil)
	if r.StatusCode != 200 || !strings.Contains(b, `"owner"`) {
		t.Fatalf("login = %d %s", r.StatusCode, b)
	}
}

func TestLoginConcurrentBadBurst(t *testing.T) {
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil)
	var wg sync.WaitGroup
	var n401, n429 atomic.Int32
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := do(t, "POST", ts.URL+"/api/auth/login", `{"username":"owner","password":"wrongwrong"}`, nil)
			switch r.StatusCode {
			case 401:
				n401.Add(1)
			case 429:
				n429.Add(1)
			}
		}()
	}
	wg.Wait()
	if n401.Load() != 10 || n429.Load() != 10 {
		t.Fatalf("401s=%d 429s=%d, want exactly 10 of each", n401.Load(), n429.Load())
	}
}

func TestWrongPassword401(t *testing.T) {
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil)
	r, b := do(t, "POST", ts.URL+"/api/auth/login", `{"username":"owner","password":"nope-nope"}`, nil)
	if r.StatusCode != 401 || !strings.Contains(b, `"error"`) {
		t.Fatalf("got %d %s", r.StatusCode, b)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/auth/login", `{"username":"ghost","password":"nope-nope"}`, nil); r.StatusCode != 401 {
		t.Fatalf("unknown user = %d", r.StatusCode)
	}
}

func TestCSRFHeaderRequired(t *testing.T) {
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil)
	resp, _ := do(t, "POST", ts.URL+"/api/auth/login", creds, nil)
	c := sessionCookie(resp)
	if r, _ := do(t, "POST", ts.URL+"/api/auth/logout", "", nil, c); r.StatusCode != 403 {
		t.Fatalf("no header = %d, want 403", r.StatusCode)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/auth/logout", "", xrw, c); r.StatusCode != 204 {
		t.Fatalf("with header = %d", r.StatusCode)
	}
}

func TestChangePassword(t *testing.T) {
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil)
	resp, _ := do(t, "POST", ts.URL+"/api/auth/login", creds, nil)
	c := sessionCookie(resp)
	if r, _ := do(t, "POST", ts.URL+"/api/auth/password", `{"currentPassword":"wrongwrong","newPassword":"anotherpass"}`, xrw, c); r.StatusCode != 403 {
		t.Fatalf("wrong current = %d", r.StatusCode)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/auth/password", `{"currentPassword":"supersecret","newPassword":"anotherpass"}`, xrw, c); r.StatusCode != 204 {
		t.Fatalf("change = %d", r.StatusCode)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/auth/login", creds, nil); r.StatusCode != 401 {
		t.Fatalf("old password still works: %d", r.StatusCode)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/auth/login", `{"username":"owner","password":"anotherpass"}`, nil); r.StatusCode != 200 {
		t.Fatalf("new password = %d", r.StatusCode)
	}
}

func TestLoginRateLimit(t *testing.T) {
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil)
	bad := `{"username":"owner","password":"wrongwrong"}`
	for i := 0; i < 10; i++ {
		if r, _ := do(t, "POST", ts.URL+"/api/auth/login", bad, nil); r.StatusCode != 401 {
			t.Fatalf("attempt %d = %d", i, r.StatusCode)
		}
	}
	if r, _ := do(t, "POST", ts.URL+"/api/auth/login", bad, nil); r.StatusCode != 429 {
		t.Fatalf("11th = %d, want 429", r.StatusCode)
	}
	// Even correct credentials are blocked while limited.
	if r, _ := do(t, "POST", ts.URL+"/api/auth/login", creds, nil); r.StatusCode != 429 {
		t.Fatalf("correct while limited = %d", r.StatusCode)
	}
}

func TestSPAFallback(t *testing.T) {
	ts := newSrv(t)
	r, b := do(t, "GET", ts.URL+"/devices/abc", "", nil)
	if r.StatusCode != 200 || !strings.Contains(b, "SPA") {
		t.Fatalf("spa = %d %s", r.StatusCode, b)
	}
	r, b = do(t, "GET", ts.URL+"/api/nope", "", nil)
	if r.StatusCode != 404 || !strings.Contains(b, `"error"`) || !strings.Contains(r.Header.Get("Content-Type"), "json") {
		t.Fatalf("api 404 = %d %s", r.StatusCode, b)
	}
	r, b = do(t, "GET", ts.URL+"/api/version", "", nil)
	if r.StatusCode != 200 || !strings.Contains(b, `"version"`) {
		t.Fatalf("version = %d %s", r.StatusCode, b)
	}
}

func TestSPAMissingIndex(t *testing.T) {
	s, err := server.New(server.Config{DataDir: t.TempDir(), DistFS: fstest.MapFS{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.SQL.Close()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/devices", nil))
	if !strings.Contains(rec.Body.String(), "UI not built") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestSPAStaticAssetImmutable(t *testing.T) {
	s, err := server.New(server.Config{DataDir: t.TempDir(), DistFS: fstest.MapFS{
		"index.html":    {Data: []byte("idx")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.SQL.Close()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/assets/app.js", nil))
	if rec.Body.String() != "console.log(1)" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("asset: %q %v", rec.Body.String(), rec.Header())
	}
}

func TestSetupRequiresCode(t *testing.T) {
	ts := newSrv(t)
	c, _ := setupCodes.Load(ts.URL)
	code := c.(string)
	if len(code) != 9 || code[4] != '-' {
		t.Fatalf("code %q", code)
	}
	_, b := do(t, "GET", ts.URL+"/api/setup/status", "", nil)
	if !strings.Contains(b, `"needsSetup":true`) || !strings.Contains(b, `"codeRequired":true`) {
		t.Fatalf("status = %s", b)
	}
	for name, body := range map[string]string{
		"missing": creds2(""),
		"wrong":   creds2("BBBB-BBBB"),
	} {
		r, b := do(t, "POST", ts.URL+"/api/setup", body, nil)
		if r.StatusCode != 403 || !strings.Contains(b, "invalid setup code") {
			t.Fatalf("%s: %d %s", name, r.StatusCode, b)
		}
	}
	// hyphenless, lowercase is accepted
	hyphenless := strings.ToLower(strings.ReplaceAll(code, "-", ""))
	if r, b := do(t, "POST", ts.URL+"/api/setup", creds2(hyphenless), nil); r.StatusCode != 201 {
		t.Fatalf("right code = %d %s", r.StatusCode, b)
	}
}

func TestSetupRightCodeWithHyphen(t *testing.T) {
	ts := newSrv(t)
	if r, b := do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil); r.StatusCode != 201 {
		t.Fatalf("setup = %d %s", r.StatusCode, b)
	}
}

func TestSetupCodeLimiter(t *testing.T) {
	ts := newSrv(t)
	for i := 0; i < 5; i++ {
		if r, _ := do(t, "POST", ts.URL+"/api/setup", creds2("BBBB-BBBB"), nil); r.StatusCode != 403 {
			t.Fatalf("attempt %d = %d", i, r.StatusCode)
		}
	}
	if r, _ := do(t, "POST", ts.URL+"/api/setup", creds2("BBBB-BBBB"), nil); r.StatusCode != 429 {
		t.Fatalf("6th wrong = %d, want 429", r.StatusCode)
	}
	// even the right code is refused while limited
	if r, _ := do(t, "POST", ts.URL+"/api/setup", setupBody(ts), nil); r.StatusCode != 429 {
		t.Fatalf("right code while limited = %d", r.StatusCode)
	}
}

func code0(ts *httptest.Server) string {
	c, _ := setupCodes.Load(ts.URL)
	return c.(string)
}

func creds2(code string) string {
	return `{"username":"owner","password":"supersecret","setupCode":"` + code + `"}`
}
