package auth_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/johannSo/ai-head/internal/server"
)

func newSrv(t *testing.T) *httptest.Server {
	t.Helper()
	s, err := server.New(server.Config{
		DataDir: t.TempDir(),
		DistFS:  fstest.MapFS{"index.html": {Data: []byte("<html>SPA</html>")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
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
	if r, _ := do(t, "POST", ts.URL+"/api/setup", creds, nil); r.StatusCode != 201 {
		t.Fatalf("first setup = %d", r.StatusCode)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/setup", creds, nil); r.StatusCode != 409 {
		t.Fatalf("second setup = %d, want 409", r.StatusCode)
	}
	_, b = do(t, "GET", ts.URL+"/api/setup/status", "", nil)
	if !strings.Contains(b, `"needsSetup":false`) {
		t.Fatalf("status = %s", b)
	}
}

func TestSetupShortPassword(t *testing.T) {
	ts := newSrv(t)
	if r, _ := do(t, "POST", ts.URL+"/api/setup", `{"username":"o","password":"short"}`, nil); r.StatusCode != 400 {
		t.Fatalf("got %d", r.StatusCode)
	}
}

func TestLoginLogoutMe(t *testing.T) {
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", creds, nil)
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
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", creds, nil)
	resp, _ := do(t, "POST", ts.URL+"/api/auth/login", creds, map[string]string{"X-Forwarded-Proto": "https"})
	if c := sessionCookie(resp); c == nil || !c.Secure {
		t.Fatalf("cookie not secure: %+v", c)
	}
}

func TestWrongPassword401(t *testing.T) {
	ts := newSrv(t)
	do(t, "POST", ts.URL+"/api/setup", creds, nil)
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
	do(t, "POST", ts.URL+"/api/setup", creds, nil)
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
	do(t, "POST", ts.URL+"/api/setup", creds, nil)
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
	do(t, "POST", ts.URL+"/api/setup", creds, nil)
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
