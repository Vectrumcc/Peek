package cliproxy

import (
	"errors"
	"time"
)

// Sentinel errors returned by the client.
var (
	// ErrNotConfigured: no base URL or management key was given; no request is made.
	ErrNotConfigured = errors.New("cliproxy: not configured")
	// ErrUnauthorized: management answered 401/403. The client never retries
	// (5 failures ban the hub's IP for 30 minutes).
	ErrUnauthorized = errors.New("cliproxy: management key rejected")
	// ErrUnreachable: dial error or timeout.
	ErrUnreachable = errors.New("cliproxy: sidecar unreachable")
	// ErrEmptyKeys: refusing to PUT an empty client key list (would open /v1).
	ErrEmptyKeys = errors.New("cliproxy: client key list must not be empty")
)

// Alias maps an upstream model Name to a client-visible Alias. Fork (OAuth
// aliases only) lists the alias in addition to the original id.
type Alias struct {
	Name  string `json:"name"`
	Alias string `json:"alias"`
	Fork  bool   `json:"fork,omitempty"`
}

// ProviderKey is an upstream API-key provider entry. Name is only used by
// openai-compat.
type ProviderKey struct {
	Name    string
	BaseURL string
	APIKey  string
	Models  []Alias
	Prefix  string
}

// Credential is an OAuth credential file known to the sidecar.
type Credential struct {
	Name        string     `json:"name"`
	Provider    string     `json:"provider"`
	Label       string     `json:"label"`
	Email       string     `json:"email"`
	Status      string     `json:"status"`
	Disabled    bool       `json:"disabled"`
	NeedsSignIn bool       `json:"needsSignIn"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
}

// UsageRecord is one popped usage-queue record. The wire record's `source`
// field (raw upstream key / email) is deliberately not represented.
type UsageRecord struct {
	RequestID           string
	ExecutionID         string
	Provider            string
	Model               string
	Alias               string
	APIKey              string
	Endpoint            string // e.g. "POST /v1/chat/completions"
	Timestamp           time.Time
	LatencyMS           int64
	Failed              bool
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	ReasoningTokens     int64
}

// Model is an entry of GET /v1/models.
type Model struct {
	ID      string `json:"id"`
	OwnedBy string `json:"ownedBy"`
}
