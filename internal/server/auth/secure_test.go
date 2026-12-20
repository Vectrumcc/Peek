package auth

import (
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestIsSecureIgnoresUntrustedXFP(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	cases := []struct {
		name, remote, xfp string
		trusted           []netip.Prefix
		want              bool
	}{
		{"untrusted peer spoofs https", "203.0.113.9:5000", "https", trusted, false},
		{"no trusted proxies configured", "10.0.0.2:5000", "https", nil, false},
		{"trusted proxy says https", "10.0.0.2:5000", "https", trusted, true},
		{"trusted proxy says http", "10.0.0.2:5000", "http", trusted, false},
		{"trusted proxy, no header", "10.0.0.2:5000", "", trusted, false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xfp != "" {
			r.Header.Set("X-Forwarded-Proto", c.xfp)
		}
		if got := isSecure(r, c.trusted); got != c.want {
			t.Errorf("%s: isSecure = %v, want %v", c.name, got, c.want)
		}
	}
	tlsReq := httptest.NewRequest("GET", "https://hub/", nil) // sets r.TLS
	tlsReq.RemoteAddr = "203.0.113.9:5000"
	if !isSecure(tlsReq, nil) {
		t.Error("direct TLS request not secure")
	}
}
