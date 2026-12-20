// Package httpx holds small JSON request/response helpers.
package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// JSON writes v as JSON with the given status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Error writes {"error": msg}.
func Error(w http.ResponseWriter, status int, msg string) {
	JSON(w, status, map[string]string{"error": msg})
}

// Decode reads a JSON body (max 1 MiB), rejecting unknown fields and trailing data.
func Decode(r *http.Request, v any) error { return DecodeLimit(r, v, 1<<20) }

// DecodeLimit is Decode with a caller-chosen size limit.
func DecodeLimit(r *http.Request, v any, limit int64) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("unexpected trailing data")
	}
	return nil
}

// ErrCrossHostRedirect is returned by SameHostRedirect.
var ErrCrossHostRedirect = errors.New("refusing to follow a redirect to another host")

// SameHostRedirect is an http.Client CheckRedirect that refuses redirects to
// another host (or downgrade https to http), so per-request credentials (API
// keys, custom headers) are never re-sent to a third party.
func SameHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	first := via[0].URL
	if req.URL.Host != first.Host || (first.Scheme == "https" && req.URL.Scheme != "https") {
		return ErrCrossHostRedirect
	}
	return nil
}
