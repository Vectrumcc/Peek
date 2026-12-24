package devices_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/server"
)

type env struct {
	t      *testing.T
	s      *server.Server
	ts     *httptest.Server
	cookie *http.Cookie
}

func newEnv(t *testing.T) *env {
	t.Helper()
	s, err := server.New(server.Config{
		DataDir: t.TempDir(),
		DistFS:  fstest.MapFS{"index.html": {Data: []byte("spa")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(func() { ts.Close(); s.DB.SQL.Close() })
	e := &env{t: t, s: s, ts: ts}
	resp, _ := e.do("POST", "/api/setup", `{"username":"owner","password":"supersecret","setupCode":"`+s.SetupCode()+`"}`, nil, false)
	for _, c := range resp.Cookies() {
		if c.Name == "peek_session" {
			e.cookie = c
		}
	}
	if e.cookie == nil {
		t.Fatal("no session cookie")
	}
	return e
}

// do sends a request; session adds the owner cookie and CSRF header.
func (e *env) do(method, path, body string, hdr map[string]string, session bool) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if session {
		req.AddCookie(e.cookie)
		req.Header.Set("X-Requested-With", "peek")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *env) requestCode() protocol.DeviceCodeResponse {
	e.t.Helper()
	resp, b := e.do("POST", "/api/device/code", `{"hostname":"box","os":"linux","arch":"amd64","cliVersion":"1.2.3","harnesses":["claude-code","codex"]}`, nil, false)
	if resp.StatusCode != 200 {
		e.t.Fatalf("code = %d %s", resp.StatusCode, b)
	}
	var dc protocol.DeviceCodeResponse
	if err := json.Unmarshal([]byte(b), &dc); err != nil {
		e.t.Fatal(err)
	}
	return dc
}

func (e *env) poll(deviceCode string) protocol.DeviceTokenResponse {
	e.t.Helper()
	resp, b := e.do("POST", "/api/device/token", `{"deviceCode":"`+deviceCode+`"}`, nil, false)
	if resp.StatusCode != 200 {
		e.t.Fatalf("token = %d %s", resp.StatusCode, b)
	}
	var tr protocol.DeviceTokenResponse
	if err := json.Unmarshal([]byte(b), &tr); err != nil {
		e.t.Fatal(err)
	}
	return tr
}

func (e *env) approve(userCode, name string) *http.Response {
	resp, _ := e.do("POST", "/api/device/approve", `{"userCode":"`+userCode+`","name":"`+name+`","profileId":""}`, nil, true)
	return resp
}

func TestDeviceFlowHappyPath(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	if len(dc.UserCode) != 9 || dc.UserCode[4] != '-' || strings.Trim(strings.ReplaceAll(dc.UserCode, "-", ""), "BCDFGHJKLMNPQRSTVWXZ") != "" {
		t.Fatalf("user code %q", dc.UserCode)
	}
	if dc.Interval != 5 || dc.ExpiresIn != 600 || !strings.HasSuffix(dc.VerificationURIComplete, "code="+dc.UserCode) {
		t.Fatalf("response %+v", dc)
	}
	if tr := e.poll(dc.DeviceCode); tr.Status != "pending" {
		t.Fatalf("status = %s", tr.Status)
	}
	// pending info for the approval screen
	_, b := e.do("GET", "/api/device/pending/"+dc.UserCode, "", nil, true)
	var p struct {
		UserCode, Status, Hostname, OS, Arch string
		Harnesses                            []string
		ExpiresAt                            int64
	}
	if err := json.Unmarshal([]byte(b), &p); err != nil {
		t.Fatal(err)
	}
	if p.Status != "pending" || p.Hostname != "box" || p.OS != "linux" || p.Arch != "amd64" || len(p.Harnesses) != 2 || p.ExpiresAt == 0 {
		t.Fatalf("pending = %s", b)
	}
	if r := e.approve(dc.UserCode, ""); r.StatusCode != 204 {
		t.Fatalf("approve = %d", r.StatusCode)
	}
	tr := e.poll(dc.DeviceCode)
	if tr.Status != "approved" || !strings.HasPrefix(tr.Token, "peek_dev_") || tr.DeviceID == "" || tr.DeviceName != "box" {
		t.Fatalf("token resp = %+v", tr)
	}
	// device token authenticates against the device group
	if r, _ := e.do("GET", "/api/devices/"+tr.DeviceID, "", nil, true); r.StatusCode != 200 {
		t.Fatalf("get device = %d", r.StatusCode)
	}
	_, b = e.do("GET", "/api/devices", "", nil, true)
	var list []map[string]any
	json.Unmarshal([]byte(b), &list)
	if len(list) != 1 || list[0]["hostname"] != "box" || list[0]["cliVersion"] != "1.2.3" || list[0]["online"] != false {
		t.Fatalf("list = %s", b)
	}
}

func TestDeviceFlowDenied(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	if r, _ := e.do("POST", "/api/device/deny", `{"userCode":"`+dc.UserCode+`"}`, nil, true); r.StatusCode != 204 {
		t.Fatalf("deny = %d", r.StatusCode)
	}
	if tr := e.poll(dc.DeviceCode); tr.Status != "denied" || tr.Token != "" {
		t.Fatalf("resp = %+v", tr)
	}
	if r := e.approve(dc.UserCode, "x"); r.StatusCode != 409 {
		t.Fatalf("approve after deny = %d", r.StatusCode)
	}
}

func TestDeviceFlowExpired(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	if _, err := e.s.DB.SQL.Exec(`UPDATE device_codes SET expires_at=1`); err != nil {
		t.Fatal(err)
	}
	if tr := e.poll(dc.DeviceCode); tr.Status != "expired" {
		t.Fatalf("status = %s", tr.Status)
	}
	if r := e.approve(dc.UserCode, "x"); r.StatusCode != 409 {
		t.Fatalf("approve expired = %d", r.StatusCode)
	}
	if tr := e.poll("unknown-code"); tr.Status != "expired" {
		t.Fatalf("unknown = %s", tr.Status)
	}
}

func TestTokenReturnedOnce(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	e.approve(dc.UserCode, "laptop")
	first := e.poll(dc.DeviceCode)
	if first.Token == "" || first.DeviceName != "laptop" {
		t.Fatalf("first = %+v", first)
	}
	if again := e.poll(dc.DeviceCode); again.Status != "expired" || again.Token != "" {
		t.Fatalf("second = %+v", again)
	}
	var n int
	e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM devices`).Scan(&n)
	if n != 1 {
		t.Fatalf("devices = %d", n)
	}
}

func TestRevokedDevice401(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	e.approve(dc.UserCode, "laptop")
	tr := e.poll(dc.DeviceCode)
	bearer := map[string]string{"Authorization": "Bearer " + tr.Token}

	// The agent route group is mounted by Task 7; exercise RequireDevice via a
	// temporary probe handler through the server's exported hook.
	if r, _ := e.do("GET", "/api/agent/state", "", bearer, false); r.StatusCode != 200 {
		t.Fatalf("authed ping = %d", r.StatusCode)
	}
	if r, _ := e.do("GET", "/api/agent/state", "", map[string]string{"Authorization": "Bearer peek_dev_bogus"}, false); r.StatusCode != 401 {
		t.Fatalf("bogus = %d", r.StatusCode)
	}
	if r, _ := e.do("GET", "/api/agent/state", "", nil, false); r.StatusCode != 401 {
		t.Fatalf("no auth = %d", r.StatusCode)
	}
	if _, err := e.s.DB.SQL.Exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect) VALUES('a','device',?,'codex','skill','s','include')`, tr.DeviceID); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.do("DELETE", "/api/devices/"+tr.DeviceID, "", nil, true); r.StatusCode != 204 {
		t.Fatalf("delete = %d", r.StatusCode)
	}
	if r, _ := e.do("GET", "/api/agent/state", "", bearer, false); r.StatusCode != 401 {
		t.Fatalf("revoked = %d", r.StatusCode)
	}
	var n int
	e.s.DB.SQL.QueryRow(`SELECT COUNT(*) FROM assignments WHERE scope_id=?`, tr.DeviceID).Scan(&n)
	if n != 0 {
		t.Fatal("assignments not deleted")
	}
}

func TestPatchDeviceNotifiesOnProfileChange(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	e.approve(dc.UserCode, "laptop")
	tr := e.poll(dc.DeviceCode)
	e.s.DB.SQL.Exec(`INSERT INTO profiles(id,name,created_at) VALUES('p1','work',1)`)
	ch, cancel := e.s.Events.Subscribe(tr.DeviceID)
	defer cancel()
	if r, b := e.do("PATCH", "/api/devices/"+tr.DeviceID, `{"name":"renamed","profileId":"p1"}`, nil, true); r.StatusCode != 200 || !strings.Contains(b, `"profileId":"p1"`) || !strings.Contains(b, `"online":true`) {
		t.Fatalf("patch = %d %s", r.StatusCode, b)
	}
	select {
	case <-ch:
	default:
		t.Fatal("no notify after profile change")
	}
	if r, _ := e.do("PATCH", "/api/devices/"+tr.DeviceID, `{"profileId":"nope"}`, nil, true); r.StatusCode != 400 {
		t.Fatalf("bad profile = %d", r.StatusCode)
	}
	if r, b := e.do("PATCH", "/api/devices/"+tr.DeviceID, `{"profileId":""}`, nil, true); r.StatusCode != 200 || !strings.Contains(b, `"profileId":null`) {
		t.Fatalf("clear = %d %s", r.StatusCode, b)
	}
	if r, _ := e.do("POST", "/api/devices/"+tr.DeviceID+"/sync", "", nil, true); r.StatusCode != 202 {
		t.Fatalf("sync = %d", r.StatusCode)
	}
	select {
	case <-ch:
	default:
		t.Fatal("no notify after sync")
	}
	_, b := e.do("GET", "/api/activity?kind=device", "", nil, true)
	if !strings.Contains(b, "renamed") || !strings.Contains(b, "approved") {
		t.Fatalf("activity = %s", b)
	}
}

func TestDeviceRoutesRequireSession(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/api/devices", "/api/device/pending/AAAA-BBBB"} {
		if r, _ := e.do("GET", p, "", nil, false); r.StatusCode != 401 {
			t.Fatalf("%s = %d", p, r.StatusCode)
		}
	}
	if r, _ := e.do("POST", "/api/device/approve", `{}`, nil, false); r.StatusCode != 401 {
		t.Fatalf("approve = %d", r.StatusCode)
	}
}

func (e *env) requestRelinkCode(prev string) protocol.DeviceCodeResponse {
	e.t.Helper()
	resp, b := e.do("POST", "/api/device/code", `{"hostname":"box2","os":"linux","arch":"arm64","cliVersion":"2.0.0","harnesses":["codex"],"previousToken":"`+prev+`"}`, nil, false)
	if resp.StatusCode != 200 {
		e.t.Fatalf("code = %d %s", resp.StatusCode, b)
	}
	var dc protocol.DeviceCodeResponse
	json.Unmarshal([]byte(b), &dc)
	return dc
}

func (e *env) count(q string, args ...any) int {
	var n int
	e.s.DB.SQL.QueryRow(q, args...).Scan(&n)
	return n
}

func TestRelinkReusesDevice(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	e.approve(dc.UserCode, "laptop")
	first := e.poll(dc.DeviceCode)
	if first.Relinked {
		t.Fatal("first login marked relinked")
	}
	if _, err := e.s.DB.SQL.Exec(`INSERT INTO assignments(id,scope_kind,scope_id,harness,item_kind,item_id,effect) VALUES('a','device',?,'codex','skill','s','include')`, first.DeviceID); err != nil {
		t.Fatal(err)
	}

	dc2 := e.requestRelinkCode(first.Token)
	_, b := e.do("GET", "/api/device/pending/"+dc2.UserCode, "", nil, true)
	var p struct {
		RelinkDevice *struct{ ID, Name string }
	}
	json.Unmarshal([]byte(b), &p)
	if p.RelinkDevice == nil || p.RelinkDevice.ID != first.DeviceID || p.RelinkDevice.Name != "laptop" {
		t.Fatalf("pending = %s", b)
	}
	// a plain code reports no relink
	_, b = e.do("GET", "/api/device/pending/"+e.requestCode().UserCode, "", nil, true)
	if !strings.Contains(b, `"relinkDevice":null`) {
		t.Fatalf("plain pending = %s", b)
	}

	if r := e.approve(dc2.UserCode, "laptop"); r.StatusCode != 204 {
		t.Fatalf("approve = %d", r.StatusCode)
	}
	second := e.poll(dc2.DeviceCode)
	if second.Status != "approved" || !second.Relinked || second.DeviceID != first.DeviceID || second.DeviceName != "laptop" {
		t.Fatalf("relink resp = %+v", second)
	}
	if second.Token == first.Token || !strings.HasPrefix(second.Token, "peek_dev_") {
		t.Fatalf("token not rotated: %q", second.Token)
	}
	if n := e.count(`SELECT COUNT(*) FROM devices WHERE revoked=0`); n != 1 {
		t.Fatalf("devices = %d, want 1", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM assignments WHERE scope_id=?`, first.DeviceID); n != 1 {
		t.Fatalf("assignments = %d, want 1", n)
	}
	if r, _ := e.do("GET", "/api/agent/state", "", map[string]string{"Authorization": "Bearer " + first.Token}, false); r.StatusCode != 401 {
		t.Fatalf("old token = %d, want 401", r.StatusCode)
	}
	if r, _ := e.do("GET", "/api/agent/state", "", map[string]string{"Authorization": "Bearer " + second.Token}, false); r.StatusCode != 200 {
		t.Fatalf("new token = %d, want 200", r.StatusCode)
	}
	// machine info refreshed
	var host, arch, ver string
	e.s.DB.SQL.QueryRow(`SELECT hostname, arch, cli_version FROM devices WHERE id=?`, first.DeviceID).Scan(&host, &arch, &ver)
	if host != "box2" || arch != "arm64" || ver != "2.0.0" {
		t.Fatalf("info = %s %s %s", host, arch, ver)
	}
	if n := e.count(`SELECT COUNT(*) FROM activity WHERE message='device re-linked'`); n != 1 {
		t.Fatalf("re-link activity entries = %d", n)
	}
	// the code is single-use
	if again := e.poll(dc2.DeviceCode); again.Status != "expired" {
		t.Fatalf("second poll = %+v", again)
	}
}

func TestRelinkRevokedTokenCreatesNew(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	e.approve(dc.UserCode, "laptop")
	first := e.poll(dc.DeviceCode)
	if r, _ := e.do("DELETE", "/api/devices/"+first.DeviceID, "", nil, true); r.StatusCode != 204 {
		t.Fatalf("delete = %d", r.StatusCode)
	}

	dc2 := e.requestRelinkCode(first.Token)
	_, b := e.do("GET", "/api/device/pending/"+dc2.UserCode, "", nil, true)
	if !strings.Contains(b, `"relinkDevice":null`) {
		t.Fatalf("pending = %s", b)
	}
	e.approve(dc2.UserCode, "")
	second := e.poll(dc2.DeviceCode)
	if second.Status != "approved" || second.Relinked || second.DeviceID == first.DeviceID {
		t.Fatalf("resp = %+v", second)
	}
	if n := e.count(`SELECT COUNT(*) FROM devices WHERE revoked=0`); n != 1 {
		t.Fatalf("devices = %d", n)
	}
}

func TestRelinkRenameByApprover(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	e.approve(dc.UserCode, "laptop")
	first := e.poll(dc.DeviceCode)
	dc2 := e.requestRelinkCode(first.Token)
	e.approve(dc2.UserCode, "workstation")
	second := e.poll(dc2.DeviceCode)
	if second.DeviceName != "workstation" || second.DeviceID != first.DeviceID {
		t.Fatalf("resp = %+v", second)
	}
}

func TestPendingNamesTheConnectedDevice(t *testing.T) {
	e := newEnv(t)
	dc := e.requestCode()
	deviceID := func() string {
		t.Helper()
		_, b := e.do("GET", "/api/device/pending/"+dc.UserCode, "", nil, true)
		var p struct {
			DeviceID string `json:"deviceId"`
		}
		if err := json.Unmarshal([]byte(b), &p); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
		return p.DeviceID
	}
	e.approve(dc.UserCode, "box")
	if id := deviceID(); id != "" {
		t.Fatalf("device %q before the CLI connected", id)
	}
	tok := e.poll(dc.DeviceCode)
	if id := deviceID(); id == "" || id != tok.DeviceID {
		t.Fatalf("got %q, want %q", id, tok.DeviceID)
	}

	// "Sync now" tells whether the device is there to hear it.
	sync := func() string {
		t.Helper()
		resp, b := e.do("POST", "/api/devices/"+tok.DeviceID+"/sync", "", nil, true)
		if resp.StatusCode != 202 {
			t.Fatalf("%d %s", resp.StatusCode, b)
		}
		return strings.TrimSpace(b)
	}
	if b := sync(); b != `{"connected":false}` {
		t.Errorf("offline: %s", b)
	}
	_, cancel := e.s.Events.Subscribe(tok.DeviceID)
	defer cancel()
	if b := sync(); b != `{"connected":true}` {
		t.Errorf("connected: %s", b)
	}
}
