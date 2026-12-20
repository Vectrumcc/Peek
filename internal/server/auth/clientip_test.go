package auth_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"

	"github.com/johannSo/ai-head/internal/server"
	"github.com/johannSo/ai-head/internal/server/auth"
	"github.com/johannSo/ai-head/internal/server/deps"
)

func TestClientIP(t *testing.T) {
	trusted, bad := deps.ParseTrustedProxies(" 172.18.0.0/16, 10.0.0.5 ,nonsense")
	if len(trusted) != 2 || len(bad) != 1 {
		t.Fatalf("parsed %v bad %v", trusted, bad)
	}
	cases := []struct{ remote, xff, want string }{
		{"203.0.113.9:1234", "1.2.3.4", "203.0.113.9"},      // untrusted peer: XFF ignored
		{"172.18.0.3:1234", "1.2.3.4", "1.2.3.4"},           // trusted proxy
		{"172.18.0.3:1234", "6.6.6.6, 1.2.3.4", "1.2.3.4"},  // spoofed left part ignored
		{"172.18.0.3:1234", "1.2.3.4, 10.0.0.5", "1.2.3.4"}, // chained trusted proxies skipped
		{"172.18.0.3:1234", "", "172.18.0.3"},               // no header
		{"172.18.0.3:1234", "garbage", "172.18.0.3"},        // malformed
		{"[::ffff:172.18.0.3]:1234", "1.2.3.4", "1.2.3.4"},  // v4-mapped peer
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if got := auth.ClientIP(r, trusted); got != c.want {
			t.Errorf("%s / %q = %s, want %s", c.remote, c.xff, got, c.want)
		}
	}
}

func TestLoginRateLimitPerClientBehindTrustedProxy(t *testing.T) {
	trusted, _ := deps.ParseTrustedProxies("127.0.0.1")
	s, err := server.New(server.Config{DataDir: t.TempDir(), TrustedProxies: trusted,
		DistFS: fstest.MapFS{"index.html": {Data: []byte("spa")}}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.DB.SQL.Close() })
	do(t, "POST", ts.URL+"/api/setup", `{"username":"owner","password":"supersecret","setupCode":"`+s.SetupCode()+`"}`, nil)
	bad := `{"username":"owner","password":"wrongwrong"}`
	attacker := map[string]string{"X-Forwarded-For": "198.51.100.7"}
	for i := 0; i < 11; i++ {
		do(t, "POST", ts.URL+"/api/auth/login", bad, attacker)
	}
	if r, _ := do(t, "POST", ts.URL+"/api/auth/login", bad, attacker); r.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("attacker not limited: %d", r.StatusCode)
	}
	owner := map[string]string{"X-Forwarded-For": "192.0.2.1"}
	if r, _ := do(t, "POST", ts.URL+"/api/auth/login", creds, owner); r.StatusCode != http.StatusOK {
		t.Fatalf("owner locked out by another client: %d", r.StatusCode)
	}
}
