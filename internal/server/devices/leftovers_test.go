package devices_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/johannSo/ai-head/internal/protocol"
)

func TestDeviceCodeRateLimited(t *testing.T) {
	e := newEnv(t)
	for i := range 10 {
		if r, b := e.do("POST", "/api/device/code", `{}`, nil, false); r.StatusCode != 200 {
			t.Fatalf("request %d = %d %s", i+1, r.StatusCode, b)
		}
	}
	r, _ := e.do("POST", "/api/device/code", `{}`, nil, false)
	if r.StatusCode != 429 || r.Header.Get("Retry-After") == "" {
		t.Fatalf("11th = %d retry-after %q, want 429 with Retry-After", r.StatusCode, r.Header.Get("Retry-After"))
	}
}

func TestDeviceCodeVerificationURIIsActivateRoute(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	if !strings.HasSuffix(dc.VerificationURI, "/activate") ||
		!strings.HasSuffix(dc.VerificationURIComplete, "/activate?code="+dc.UserCode) {
		t.Fatalf("uris = %q %q", dc.VerificationURI, dc.VerificationURIComplete)
	}
}

func TestApproveAcceptsCodeWithoutHyphenAndLowercase(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	typed := strings.ToLower(strings.ReplaceAll(dc.UserCode, "-", ""))
	if r := e.approve(typed, "laptop"); r.StatusCode != 204 {
		t.Fatalf("approve %q = %d", typed, r.StatusCode)
	}
}

// openStream opens /api/agent/events with token and reads the first event.
func (e *env) openStream(token string) (*bufio.Reader, func()) {
	e.t.Helper()
	req, _ := http.NewRequest("GET", e.ts.URL+"/api/agent/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	br := bufio.NewReader(resp.Body)
	if line, _ := br.ReadString('\n'); !strings.HasPrefix(line, "event: state-changed") {
		e.t.Fatalf("first line = %q", line)
	}
	return br, func() { resp.Body.Close() }
}

// waitEOF reports whether the stream ends within d.
func waitEOF(br *bufio.Reader, d time.Duration) bool {
	done := make(chan bool, 1)
	go func() {
		for {
			if _, err := br.ReadString('\n'); err != nil {
				done <- true
				return
			}
		}
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func (e *env) linkedDevice() protocol.DeviceTokenResponse {
	dc := e.requestCode()
	e.approve(dc.UserCode, "laptop")
	return e.poll(dc.DeviceCode)
}

func TestRevokeEndsStream(t *testing.T) {
	e := newEnv(t)
	tr := e.linkedDevice()
	br, closeBody := e.openStream(tr.Token)
	defer closeBody()
	if r, _ := e.do("DELETE", "/api/devices/"+tr.DeviceID, "", nil, true); r.StatusCode != 204 {
		t.Fatalf("delete = %d", r.StatusCode)
	}
	if !waitEOF(br, time.Second) {
		t.Fatal("stream still open 1s after revoke")
	}
}

func TestRelinkEndsStreamOfOldToken(t *testing.T) {
	e := newEnv(t)
	first := e.linkedDevice()
	br, closeBody := e.openStream(first.Token)
	defer closeBody()

	dc := e.requestRelinkCode(first.Token)
	e.approve(dc.UserCode, "laptop")
	second := e.poll(dc.DeviceCode)
	if !second.Relinked {
		t.Fatalf("not relinked: %+v", second)
	}
	if !waitEOF(br, time.Second) {
		t.Fatal("stream opened with the rotated-away token is still open")
	}
	// A stream with the new token stays open through a notify.
	br2, closeBody2 := e.openStream(second.Token)
	defer closeBody2()
	e.s.Events.Notify(second.DeviceID)
	for { // skip the rest of the first event, then expect a second one
		line, err := br2.ReadString('\n')
		if err != nil {
			t.Fatalf("new-token stream ended after notify: %v", err)
		}
		if strings.HasPrefix(line, "event: state-changed") {
			break
		}
	}
}

func TestPatchValidatesBeforeWriting(t *testing.T) {
	e := newEnv(t)
	tr := e.linkedDevice()
	path := "/api/devices/" + tr.DeviceID
	// A valid new name with a bad profile must not rename the device.
	r, _ := e.do("PATCH", path, `{"name":"renamed","profileId":"nope"}`, nil, true)
	if r.StatusCode != 400 {
		t.Fatalf("bad profile = %d, want 400", r.StatusCode)
	}
	var name string
	e.s.DB.SQL.QueryRow(`SELECT name FROM devices WHERE id=?`, tr.DeviceID).Scan(&name)
	if name != "laptop" {
		t.Fatalf("name = %q, written despite the failed patch", name)
	}
	r, b := e.do("PATCH", path, `{"name":"  "}`, nil, true)
	if r.StatusCode != 400 || !strings.Contains(b, "name required") {
		t.Fatalf("blank name = %d %s", r.StatusCode, b)
	}
	r, b = e.do("PATCH", path, `{"name":" renamed "}`, nil, true)
	var d struct{ Name string }
	json.Unmarshal([]byte(b), &d)
	if r.StatusCode != 200 || d.Name != "renamed" {
		t.Fatalf("rename = %d %s", r.StatusCode, b)
	}
}
