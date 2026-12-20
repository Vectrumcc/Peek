// Package hubclient talks to the ai-head hub from the CLI.
package hubclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/johannSo/ai-head/internal/cli/config"
	"github.com/johannSo/ai-head/internal/protocol"
	"github.com/johannSo/ai-head/internal/version"
)

// ErrUnauthorized is returned when the hub answers 401.
var ErrUnauthorized = errors.New("unauthorized: device token rejected by hub")

// HTTPError is a non-2xx answer from the hub.
type HTTPError struct {
	Status  int
	Message string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("hub returned %d: %s", e.Status, e.Message)
}

const (
	requestTimeout  = 30 * time.Second
	downloadTimeout = 5 * time.Minute
)

// Client is a hub API client.
type Client struct {
	base     *url.URL
	token    string
	initErr  error
	api      *http.Client
	download *http.Client
	stream   *http.Client
}

// NormalizeServer trims trailing slashes and defaults the scheme to http://.
func NormalizeServer(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	return strings.TrimRight(s, "/")
}

// New builds a client. A bad server URL or CA file is reported by the first
// request, so New itself never fails.
func New(cfg config.Config) *Client {
	c := &Client{token: cfg.Token}
	u, err := url.Parse(NormalizeServer(cfg.Server))
	if err != nil || u.Host == "" {
		c.initErr = fmt.Errorf("invalid server URL %q", cfg.Server)
	} else {
		c.base = u
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	if cfg.CAFile != "" {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		pem, err := os.ReadFile(cfg.CAFile)
		switch {
		case err != nil:
			c.initErr = fmt.Errorf("read CA file: %w", err)
		case !pool.AppendCertsFromPEM(pem):
			c.initErr = fmt.Errorf("no certificates found in %s", cfg.CAFile)
		default:
			tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		}
	}
	c.api = &http.Client{Transport: tr, Timeout: requestTimeout}
	c.download = &http.Client{Transport: tr, Timeout: downloadTimeout}
	c.stream = &http.Client{Transport: tr}
	return c
}

func (c *Client) resolve(p string) (string, error) {
	if c.initErr != nil {
		return "", c.initErr
	}
	return c.base.String() + p, nil
}

func (c *Client) newRequest(ctx context.Context, method, target string, body any, auth bool) (*http.Request, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "aihead/"+version.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth && c.token != "" {
		// Never leak the device token to another origin.
		if u, err := url.Parse(target); err == nil && u.Scheme == c.base.Scheme && u.Host == c.base.Host {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
	}
	return req, nil
}

func checkStatus(resp *http.Response) error {
	if resp.StatusCode/100 == 2 {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	msg := strings.TrimSpace(string(b))
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		msg = e.Error
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return &HTTPError{Status: resp.StatusCode, Message: msg}
}

func (c *Client) do(ctx context.Context, hc *http.Client, method, path string, in, out any, auth bool) error {
	target, err := c.resolve(path)
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, method, target, in, auth)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	if err := checkStatus(resp); err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// DeviceCodeInfo is the optional device description sent with a code request.
type DeviceCodeInfo struct {
	Hostname   string             `json:"hostname,omitempty"`
	OS         string             `json:"os,omitempty"`
	Arch       string             `json:"arch,omitempty"`
	CLIVersion string             `json:"cliVersion,omitempty"`
	Harnesses  []protocol.Harness `json:"harnesses,omitempty"`
	// PreviousToken re-links the existing device of an earlier login.
	PreviousToken string `json:"previousToken,omitempty"`
}

// DeviceCode starts the device flow.
func (c *Client) DeviceCode(ctx context.Context, info DeviceCodeInfo) (protocol.DeviceCodeResponse, error) {
	var out protocol.DeviceCodeResponse
	err := c.do(ctx, c.api, http.MethodPost, "/api/device/code", info, &out, false)
	return out, err
}

// DeviceToken polls the device flow.
func (c *Client) DeviceToken(ctx context.Context, req protocol.DeviceTokenRequest) (protocol.DeviceTokenResponse, error) {
	var out protocol.DeviceTokenResponse
	err := c.do(ctx, c.api, http.MethodPost, "/api/device/token", req, &out, false)
	return out, err
}

// State fetches the desired state for this device.
func (c *Client) State(ctx context.Context) (protocol.DesiredState, error) {
	var out protocol.DesiredState
	err := c.do(ctx, c.api, http.MethodGet, "/api/agent/state", nil, &out, true)
	return out, err
}

// Report posts a sync report.
func (c *Client) Report(ctx context.Context, r protocol.SyncReport) error {
	return c.do(ctx, c.api, http.MethodPost, "/api/agent/report", r, nil, true)
}

// Import uploads locally found skills and MCP entries.
func (c *Client) Import(ctx context.Context, r protocol.ImportRequest) (protocol.ImportResult, error) {
	var out protocol.ImportResult
	err := c.do(ctx, c.download, http.MethodPost, "/api/agent/import", r, &out, true)
	return out, err
}

func (c *Client) getBytes(ctx context.Context, target string, auth bool) ([]byte, error) {
	req, err := c.newRequest(ctx, http.MethodGet, target, nil, auth)
	if err != nil {
		return nil, err
	}
	resp, err := c.download.Do(req)
	if err != nil {
		return nil, err
	}
	if err := checkStatus(resp); err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// DownloadSkill fetches a skill tarball from an absolute URL.
//
// Only the path and query of skillURL are used: they are joined onto the
// configured server, because the hub's public URL may name another host than
// the one this device logged in with (and the device token is only ever sent
// to the configured server).
func (c *Client) DownloadSkill(ctx context.Context, skillURL string) ([]byte, error) {
	u, err := url.Parse(skillURL)
	if err != nil {
		return nil, fmt.Errorf("invalid skill URL: %w", err)
	}
	p := u.EscapedPath()
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	target, err := c.resolve(p)
	if err != nil {
		return nil, err
	}
	return c.getBytes(ctx, target, true)
}

// DownloadBinary fetches the CLI binary for a Linux arch (amd64|arm64).
func (c *Client) DownloadBinary(ctx context.Context, arch string) ([]byte, error) {
	target, err := c.resolve("/dl/aihead-linux-" + url.PathEscape(arch))
	if err != nil {
		return nil, err
	}
	return c.getBytes(ctx, target, false)
}

// Events reads the SSE stream, calling onEvent with each event name. It
// returns ctx.Err() when ctx is done, or an error when the stream ends.
func (c *Client) Events(ctx context.Context, onEvent func(name string)) error {
	target, err := c.resolve("/api/agent/events")
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodGet, target, nil, true)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.stream.Do(req)
	if err != nil {
		return ctxOr(ctx, err)
	}
	if err := checkStatus(resp); err != nil {
		return err
	}
	defer resp.Body.Close()

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	name, hasData := "", false
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if name != "" || hasData {
				if name == "" {
					name = "message"
				}
				onEvent(name)
			}
			name, hasData = "", false
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			hasData = true
		}
	}
	if err := sc.Err(); err != nil {
		return ctxOr(ctx, err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("event stream closed: %w", io.EOF)
}

func ctxOr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
