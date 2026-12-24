package devices

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/server/deps"
	"github.com/johannSo/Peek/internal/server/httpx"
	"github.com/johannSo/Peek/internal/server/ratelimit"
)

// codeRequestsPerMin caps POST /api/device/code per client IP.
const codeRequestsPerMin = 10

type ctxKey struct{}

// FromContext returns the device set by auth.RequireDevice.
func FromContext(ctx context.Context) *Device {
	d, _ := ctx.Value(ctxKey{}).(*Device)
	return d
}

// WithDevice stores d in ctx (used by auth.RequireDevice).
func WithDevice(ctx context.Context, d *Device) context.Context {
	return context.WithValue(ctx, ctxKey{}, d)
}

// NewServiceFor builds the Service for the shared deps.
func NewServiceFor(d *deps.Deps) *Service { return NewService(d.DB, d.Events, d.Activity) }

func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.Error(w, 404, "not found")
	case errors.Is(err, ErrNotPending):
		httpx.Error(w, 409, "code is not pending (already decided or expired)")
	case errors.Is(err, ErrBadProfile), errors.Is(err, ErrNameRequired):
		httpx.Error(w, 400, err.Error())
	default:
		httpx.Error(w, 500, "internal error")
	}
}

// MountPublic registers POST /api/device/code and /api/device/token (no auth).
func MountPublic(r chi.Router, d *deps.Deps) {
	svc := NewServiceFor(d)
	codeLimit := ratelimit.New(codeRequestsPerMin, time.Minute) // every request counts
	r.Post("/api/device/code", func(w http.ResponseWriter, req *http.Request) {
		if !codeLimit.Reserve(deps.ClientIP(req, d.Cfg.TrustedProxies)) {
			w.Header().Set("Retry-After", "60")
			httpx.Error(w, 429, "too many requests")
			return
		}
		var info CodeInfo
		if err := httpx.Decode(req, &info); err != nil && !errors.Is(err, io.EOF) {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		deviceCode, userCode, err := svc.CreateCode(req.Context(), info)
		if err != nil {
			httpx.Error(w, 500, "internal error")
			return
		}
		base := d.PublicURL(req)
		httpx.JSON(w, 200, protocol.DeviceCodeResponse{
			DeviceCode:              deviceCode,
			UserCode:                userCode,
			VerificationURI:         base + "/activate",
			VerificationURIComplete: base + "/activate?code=" + userCode,
			Interval:                PollInterval,
			ExpiresIn:               int(CodeTTL.Seconds()),
		})
	})
	r.Post("/api/device/token", func(w http.ResponseWriter, req *http.Request) {
		var tr protocol.DeviceTokenRequest
		if err := httpx.Decode(req, &tr); err != nil {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		resp, err := svc.Poll(req.Context(), tr)
		if err != nil {
			httpx.Error(w, 500, "internal error")
			return
		}
		httpx.JSON(w, 200, resp)
	})
}

// MountSession registers the device-approval and device-management routes;
// mount behind RequireSession + CSRF.
func MountSession(r chi.Router, d *deps.Deps) {
	svc := NewServiceFor(d)
	r.Get("/api/device/pending/{userCode}", func(w http.ResponseWriter, req *http.Request) {
		p, err := svc.GetPending(req.Context(), chi.URLParam(req, "userCode"))
		if err != nil {
			fail(w, err)
			return
		}
		httpx.JSON(w, 200, p)
	})
	r.Post("/api/device/approve", func(w http.ResponseWriter, req *http.Request) {
		var b struct {
			UserCode  string `json:"userCode"`
			Name      string `json:"name"`
			ProfileID string `json:"profileId"`
		}
		if err := httpx.Decode(req, &b); err != nil {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		if err := svc.Approve(req.Context(), b.UserCode, b.Name, b.ProfileID); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	r.Post("/api/device/deny", func(w http.ResponseWriter, req *http.Request) {
		var b struct {
			UserCode string `json:"userCode"`
		}
		if err := httpx.Decode(req, &b); err != nil {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		if err := svc.Deny(req.Context(), b.UserCode); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	r.Get("/api/devices", func(w http.ResponseWriter, req *http.Request) {
		ds, err := svc.List(req.Context())
		if err != nil {
			fail(w, err)
			return
		}
		httpx.JSON(w, 200, ds)
	})
	r.Get("/api/devices/{id}", func(w http.ResponseWriter, req *http.Request) {
		dev, err := svc.Get(req.Context(), chi.URLParam(req, "id"))
		if err != nil {
			fail(w, err)
			return
		}
		httpx.JSON(w, 200, dev)
	})
	r.Patch("/api/devices/{id}", func(w http.ResponseWriter, req *http.Request) {
		var p Patch
		if err := httpx.Decode(req, &p); err != nil {
			httpx.Error(w, 400, "invalid request body")
			return
		}
		dev, err := svc.Update(req.Context(), chi.URLParam(req, "id"), p)
		if err != nil {
			fail(w, err)
			return
		}
		httpx.JSON(w, 200, dev)
	})
	r.Delete("/api/devices/{id}", func(w http.ResponseWriter, req *http.Request) {
		if err := svc.Revoke(req.Context(), chi.URLParam(req, "id")); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	r.Post("/api/devices/{id}/sync", func(w http.ResponseWriter, req *http.Request) {
		id := chi.URLParam(req, "id")
		if _, err := svc.Get(req.Context(), id); err != nil {
			fail(w, err)
			return
		}
		// Without a live stream the notification goes nowhere; the device
		// syncs when it connects again.
		connected := d.Events.Online(id)
		d.Events.Notify(id)
		httpx.JSON(w, http.StatusAccepted, map[string]bool{"connected": connected})
	})
}
