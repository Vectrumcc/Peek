// Package devices implements the device-code login flow and device management.
//
// It must not import auth (auth.RequireDevice imports this package for the
// Device type and token lookup).
package devices

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/johannSo/Peek/internal/protocol"
	"github.com/johannSo/Peek/internal/server/activity"
	"github.com/johannSo/Peek/internal/server/crypto"
	"github.com/johannSo/Peek/internal/server/events"
	"github.com/johannSo/Peek/internal/server/store"
)

const (
	userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"
	CodeTTL          = 10 * time.Minute
	PollInterval     = 5 // seconds
	touchEvery       = time.Minute
	onlineWindow     = 2 * time.Minute
)

var (
	ErrNotFound     = errors.New("not found")
	ErrNotPending   = errors.New("code is not pending")
	ErrBadProfile   = errors.New("profile does not exist")
	ErrNameRequired = errors.New("name required")
)

// Device is the JSON shape of GET /api/devices[/{id}].
type Device struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Hostname   string          `json:"hostname"`
	OS         string          `json:"os"`
	Arch       string          `json:"arch"`
	CLIVersion string          `json:"cliVersion"`
	Harnesses  []string        `json:"harnesses"`
	ProfileID  *string         `json:"profileId"`
	LastSeenAt *int64          `json:"lastSeenAt"`
	LastSyncAt *int64          `json:"lastSyncAt"`
	LastSyncOK *bool           `json:"lastSyncOk"`
	LastReport json.RawMessage `json:"lastReport"`
	Online     bool            `json:"online"`
}

// CodeInfo is the CLI info captured when a device code is requested.
type CodeInfo struct {
	Hostname   string   `json:"hostname"`
	OS         string   `json:"os"`
	Arch       string   `json:"arch"`
	CLIVersion string   `json:"cliVersion"`
	Harnesses  []string `json:"harnesses"`
	// PreviousToken is the device token of an earlier login on this machine;
	// when valid, approving the code reconnects that device.
	PreviousToken string `json:"previousToken,omitempty"`
}

// Relink names the existing device a pending code would reconnect.
type Relink struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Pending is the JSON shape of GET /api/device/pending/{userCode}.
type Pending struct {
	UserCode  string   `json:"userCode"`
	Status    string   `json:"status"`
	Hostname  string   `json:"hostname"`
	OS        string   `json:"os"`
	Arch      string   `json:"arch"`
	Harnesses []string `json:"harnesses"`
	ExpiresAt int64    `json:"expiresAt"`
	// RelinkDevice is set when approving reconnects an existing device.
	RelinkDevice *Relink `json:"relinkDevice"`
	// DeviceID is the device this code created or reconnected, "" until the
	// CLI has picked up the approval.
	DeviceID string `json:"deviceId"`
}

type Service struct {
	db       *store.DB
	hub      *events.Hub
	activity *activity.Log
}

func NewService(db *store.DB, hub *events.Hub, log *activity.Log) *Service {
	return &Service{db: db, hub: hub, activity: log}
}

func cleanHarnesses(in []string) []string {
	out := []string{}
	for _, h := range in {
		for _, k := range protocol.AllHarnesses {
			if string(k) == h {
				out = append(out, h)
			}
		}
	}
	return out
}

// NewUserCode returns a random XXXX-XXXX code from the user-code alphabet.
func NewUserCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	var sb strings.Builder
	for i, v := range b {
		if i == 4 {
			sb.WriteByte('-')
		}
		sb.WriteByte(userCodeAlphabet[int(v)%len(userCodeAlphabet)])
	}
	return sb.String(), nil
}

// CreateCode starts a device flow and returns the secret device code and the
// user code. The CLI info is kept for the approval screen.
func (s *Service) CreateCode(ctx context.Context, info CodeInfo) (deviceCode, userCode string, err error) {
	now := time.Now()
	s.db.SQL.ExecContext(ctx, `DELETE FROM device_codes WHERE expires_at < ? AND device_id IS NULL`, now.Add(-24*time.Hour).UnixMilli())
	hs, _ := json.Marshal(cleanHarnesses(info.Harnesses))
	var relink any
	if info.PreviousToken != "" {
		if prev, err := s.Authenticate(ctx, info.PreviousToken); err == nil {
			relink = prev.ID
		} else if !errors.Is(err, ErrNotFound) {
			return "", "", err
		}
	}
	deviceCode = crypto.NewToken("peek_dc_")
	for range 10 {
		userCode, err = NewUserCode()
		if err != nil {
			return "", "", err
		}
		_, err = s.db.SQL.ExecContext(ctx,
			`INSERT INTO device_codes(device_code_hash, user_code, status, expires_at, created_at, hostname, os, arch, cli_version, harnesses, relink_device_id)
			 VALUES(?,?,'pending',?,?,?,?,?,?,?,?)`,
			crypto.HashToken(deviceCode), userCode, now.Add(CodeTTL).UnixMilli(), now.UnixMilli(),
			info.Hostname, info.OS, info.Arch, info.CLIVersion, string(hs), relink)
		if err == nil {
			return deviceCode, userCode, nil
		}
		if !store.IsUnique(err) {
			return "", "", err
		}
	}
	return "", "", err
}

// normalizeCode maps what a user typed (any case, hyphen optional, stray
// spaces) to the stored XXXX-XXXX form. Input of any other length is returned
// upper-cased and matches nothing.
func normalizeCode(c string) string {
	c = strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\t", "").Replace(c))
	if len(c) == 8 {
		return c[:4] + "-" + c[4:]
	}
	return c
}

// GetPending returns the approval-screen info for a user code.
func (s *Service) GetPending(ctx context.Context, userCode string) (*Pending, error) {
	var p Pending
	var hs string
	var rid, rname sql.NullString
	err := s.db.SQL.QueryRowContext(ctx,
		`SELECT c.user_code, c.status, c.hostname, c.os, c.arch, c.harnesses, c.expires_at, COALESCE(c.device_id,''), d.id, d.name
		 FROM device_codes c LEFT JOIN devices d ON d.id=c.relink_device_id AND d.revoked=0
		 WHERE c.user_code=?`,
		normalizeCode(userCode)).Scan(&p.UserCode, &p.Status, &p.Hostname, &p.OS, &p.Arch, &hs, &p.ExpiresAt, &p.DeviceID, &rid, &rname)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if (p.Status == "pending" || p.Status == "approved") && p.ExpiresAt < time.Now().UnixMilli() {
		p.Status = "expired"
	}
	if p.Status == "consumed" {
		p.Status = "approved"
	}
	p.Harnesses = []string{}
	json.Unmarshal([]byte(hs), &p.Harnesses)
	if rid.Valid {
		p.RelinkDevice = &Relink{ID: rid.String, Name: rname.String}
	}
	return &p, nil
}

// decide moves a pending, unexpired code to status.
func (s *Service) decide(ctx context.Context, userCode, status, name, profileID string) (*Pending, error) {
	p, err := s.GetPending(ctx, userCode)
	if err != nil {
		return nil, err
	}
	var prof any
	if profileID != "" {
		var n int
		if err := s.db.SQL.QueryRowContext(ctx, `SELECT COUNT(*) FROM profiles WHERE id=?`, profileID).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, ErrBadProfile
		}
		prof = profileID
	}
	res, err := s.db.SQL.ExecContext(ctx,
		`UPDATE device_codes SET status=?, name=?, profile_id=? WHERE user_code=? AND status='pending' AND expires_at>?`,
		status, strings.TrimSpace(name), prof, p.UserCode, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotPending
	}
	return p, nil
}

func (s *Service) Approve(ctx context.Context, userCode, name, profileID string) error {
	p, err := s.decide(ctx, userCode, "approved", name, profileID)
	if err != nil {
		return err
	}
	subj := strings.TrimSpace(name)
	if subj == "" {
		subj = p.Hostname
	}
	s.activity.Add(ctx, activity.KindDevice, subj, "Device approved", map[string]any{"userCode": p.UserCode})
	return nil
}

func (s *Service) Deny(ctx context.Context, userCode string) error {
	p, err := s.decide(ctx, userCode, "denied", "", "")
	if err != nil {
		return err
	}
	s.activity.Add(ctx, activity.KindDevice, p.Hostname, "Device denied", map[string]any{"userCode": p.UserCode})
	return nil
}

// Poll implements POST /api/device/token. On the first poll after approval it
// creates the device and returns its token exactly once.
func (s *Service) Poll(ctx context.Context, req protocol.DeviceTokenRequest) (protocol.DeviceTokenResponse, error) {
	expired := protocol.DeviceTokenResponse{Status: "expired"}
	hash := crypto.HashToken(req.DeviceCode)
	var status, name, hostname, osName, arch, cliVersion, hs string
	var profile, relinkID sql.NullString
	var expiresAt int64
	err := s.db.SQL.QueryRowContext(ctx,
		`SELECT status, name, profile_id, hostname, os, arch, cli_version, harnesses, expires_at, relink_device_id FROM device_codes WHERE device_code_hash=?`,
		hash).Scan(&status, &name, &profile, &hostname, &osName, &arch, &cliVersion, &hs, &expiresAt, &relinkID)
	if errors.Is(err, sql.ErrNoRows) {
		return expired, nil
	}
	if err != nil {
		return expired, err
	}
	switch {
	case status == "denied":
		return protocol.DeviceTokenResponse{Status: "denied"}, nil
	case status == "consumed", expiresAt < time.Now().UnixMilli():
		return expired, nil
	case status == "pending":
		return protocol.DeviceTokenResponse{Status: "pending"}, nil
	}

	// Approved: claim the code (only one poll wins), then create the device.
	tx, err := s.db.SQL.BeginTx(ctx, nil)
	if err != nil {
		return expired, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`UPDATE device_codes SET status='consumed' WHERE device_code_hash=? AND status='approved' AND expires_at>?`,
		hash, time.Now().UnixMilli())
	if err != nil {
		return expired, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return expired, nil
	}
	pick := func(fromReq, fromCode string) string {
		if fromReq != "" {
			return fromReq
		}
		return fromCode
	}
	hostname, osName, arch, cliVersion = pick(req.Hostname, hostname), pick(req.OS, osName), pick(req.Arch, arch), pick(req.CLIVersion, cliVersion)
	harnesses := []string{}
	json.Unmarshal([]byte(hs), &harnesses)
	if len(req.Harnesses) > 0 {
		harnesses = harnesses[:0]
		for _, h := range req.Harnesses {
			harnesses = append(harnesses, string(h))
		}
		harnesses = cleanHarnesses(harnesses)
	}
	hj, _ := json.Marshal(harnesses)
	if relinkID.Valid {
		resp, ok, err := s.relink(ctx, tx, relinkID.String, hash, name, hostname, osName, arch, cliVersion, string(hj))
		if err != nil {
			return expired, err
		}
		if ok {
			if err := tx.Commit(); err != nil {
				return expired, err
			}
			s.activity.Add(ctx, activity.KindDevice, resp.DeviceName, "device re-linked", map[string]any{"deviceId": resp.DeviceID})
			s.hub.Notify(resp.DeviceID)
			return resp, nil
		}
		// The device is gone (revoked meanwhile): fall through to a new one.
	}
	if name == "" {
		name = hostname
	}
	if name == "" {
		name = "device"
	}
	id, token := store.NewID(), crypto.NewToken("peek_dev_")
	var prof any
	if profile.Valid {
		prof = profile.String
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO devices(id, name, hostname, os, arch, cli_version, harnesses, token_hash, profile_id, created_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?)`,
		id, name, hostname, osName, arch, cliVersion, string(hj), crypto.HashToken(token), prof, time.Now().UnixMilli()); err != nil {
		return expired, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE device_codes SET device_id=? WHERE device_code_hash=?`, id, hash); err != nil {
		return expired, err
	}
	if err := tx.Commit(); err != nil {
		return expired, err
	}
	return protocol.DeviceTokenResponse{Status: "approved", Token: token, DeviceID: id, DeviceName: name}, nil
}

// relink rotates the token of an existing device and refreshes its machine
// info. The name changes only if the approver entered one. ok is false when
// the device no longer exists.
func (s *Service) relink(ctx context.Context, tx *sql.Tx, id, codeHash, name, hostname, osName, arch, cliVersion, harnesses string) (protocol.DeviceTokenResponse, bool, error) {
	var cur string
	err := tx.QueryRowContext(ctx, `SELECT name FROM devices WHERE id=? AND revoked=0`, id).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.DeviceTokenResponse{}, false, nil
	}
	if err != nil {
		return protocol.DeviceTokenResponse{}, false, err
	}
	if name == "" {
		name = cur
	}
	token := crypto.NewToken("peek_dev_")
	if _, err := tx.ExecContext(ctx,
		`UPDATE devices SET token_hash=?, name=?, hostname=?, os=?, arch=?, cli_version=?, harnesses=? WHERE id=?`,
		crypto.HashToken(token), name, hostname, osName, arch, cliVersion, harnesses, id); err != nil {
		return protocol.DeviceTokenResponse{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE device_codes SET device_id=? WHERE device_code_hash=?`, id, codeHash); err != nil {
		return protocol.DeviceTokenResponse{}, false, err
	}
	return protocol.DeviceTokenResponse{Status: "approved", Token: token, DeviceID: id, DeviceName: name, Relinked: true}, true, nil
}
