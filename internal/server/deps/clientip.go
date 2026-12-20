package deps

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIP is the connection's remote address, unless that address is a
// trusted proxy: then X-Forwarded-For is walked from the right and the first
// hop that is not itself a trusted proxy is the client. X-Forwarded-For is
// client-controlled, so it is never believed from anyone else.
func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	h := remoteHost(r)
	if !IsTrusted(h, trusted) {
		return h
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		a, err := netip.ParseAddr(hop)
		if err != nil {
			return h // malformed chain: fall back to the proxy itself
		}
		if !IsTrusted(hop, trusted) {
			return a.Unmap().String()
		}
	}
	return h
}

func remoteHost(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// IsTrusted reports whether ip is inside one of the trusted proxy prefixes.
func IsTrusted(ip string, trusted []netip.Prefix) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	a = a.Unmap()
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// RequestIsHTTPS reports whether r arrived over TLS, or over a trusted proxy
// that says so with X-Forwarded-Proto: https.
func RequestIsHTTPS(r *http.Request, trusted []netip.Prefix) bool {
	return r.TLS != nil ||
		(r.Header.Get("X-Forwarded-Proto") == "https" && IsTrusted(remoteHost(r), trusted))
}
