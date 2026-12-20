// Package protocol defines the wire types shared by the hub server and the CLI.
package protocol

type Harness string

const (
	ClaudeCode Harness = "claude-code"
	Codex      Harness = "codex"
	OpenCode   Harness = "opencode"
)

var AllHarnesses = []Harness{ClaudeCode, Codex, OpenCode}

type DeviceCodeResponse struct {
	DeviceCode              string `json:"deviceCode"`
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete"`
	Interval                int    `json:"interval"`
	ExpiresIn               int    `json:"expiresIn"`
}

type DeviceTokenRequest struct {
	DeviceCode string    `json:"deviceCode"`
	Hostname   string    `json:"hostname"`
	OS         string    `json:"os"`
	Arch       string    `json:"arch"`
	CLIVersion string    `json:"cliVersion"`
	Harnesses  []Harness `json:"harnesses"`
}

type DeviceTokenResponse struct {
	// Status is one of pending|approved|denied|expired.
	Status     string `json:"status"`
	Token      string `json:"token,omitempty"`
	DeviceID   string `json:"deviceId,omitempty"`
	DeviceName string `json:"deviceName,omitempty"`
	// Relinked is true when the token belongs to an existing device that was
	// reconnected instead of a new one.
	Relinked bool `json:"relinked,omitempty"`
}

type DesiredState struct {
	// Revision is the hex SHA-256 of the canonical JSON of Harnesses.
	Revision         string                   `json:"revision"`
	LatestCLIVersion string                   `json:"latestCliVersion"`
	Harnesses        map[Harness]HarnessState `json:"harnesses"`
}

type HarnessState struct {
	Skills  []SkillRef     `json:"skills"`
	MCP     []MCPEntry     `json:"mcp"`
	AIProxy *AIProxyConfig `json:"aiProxy,omitempty"`
}

type SkillRef struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
	URL  string `json:"url"` // absolute
}

type MCPEntry struct {
	Name string `json:"name"`
	Type string `json:"type"` // stdio|http

	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`

	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

type AIProxyConfig struct {
	BaseURL string `json:"baseUrl"` // hub root, no /v1
	APIKey  string `json:"apiKey"`
}

type SyncReport struct {
	Revision   string       `json:"revision"`
	OK         bool         `json:"ok"`
	Harnesses  []Harness    `json:"harnesses"`
	CLIVersion string       `json:"cliVersion"`
	Results    []ItemResult `json:"results"`
}

type ItemResult struct {
	Harness Harness `json:"harness"`
	Kind    string  `json:"kind"` // skill|mcp|aiproxy
	Name    string  `json:"name"`
	// Action: installed|updated|removed|unchanged|skipped|conflict|error
	Action  string `json:"action"`
	Message string `json:"message,omitempty"`
}

type ImportRequest struct {
	Skills []ImportSkill `json:"skills"`
	MCPs   []ImportMCP   `json:"mcps"`
}

type ImportSkill struct {
	Name  string `json:"name"`
	TarGz []byte `json:"tarGz"`
}

type ImportMCP struct {
	Harness Harness  `json:"harness"`
	Entry   MCPEntry `json:"entry"`
}

type ImportResult struct {
	SkillsCreated []string `json:"skillsCreated"`
	MCPsCreated   []string `json:"mcpsCreated"`
	Skipped       []string `json:"skipped"`
}
