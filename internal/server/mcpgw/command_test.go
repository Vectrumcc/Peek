package mcpgw

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseCommand(t *testing.T) {
	cases := []struct {
		in    string
		want  Draft
		probe bool
	}{
		{
			in:    "claude mcp add --transport http sentry https://mcp.sentry.dev/mcp",
			want:  Draft{Name: "sentry", Transport: "http", URL: "https://mcp.sentry.dev/mcp", Auth: AuthNone},
			probe: true,
		},
		{
			in:   `claude mcp add --transport http github https://api.githubcopilot.com/mcp -H "Authorization: Bearer ghp_x"`,
			want: Draft{Name: "github", Transport: "http", URL: "https://api.githubcopilot.com/mcp", Auth: AuthHeaders, Headers: map[string]string{"Authorization": "Bearer ghp_x"}},
		},
		{
			in:   "claude mcp add --transport stdio --env AIRTABLE_API_KEY=YOUR_KEY airtable -- npx -y airtable-mcp-server",
			want: Draft{Name: "airtable", Transport: "stdio", Command: "npx", Args: []string{"-y", "airtable-mcp-server"}, Env: map[string]string{"AIRTABLE_API_KEY": "YOUR_KEY"}, Auth: AuthHeaders},
		},
		{
			in:   "claude mcp add -e A=1 B=2 -s user my_server npx -y pkg --flag",
			want: Draft{Name: "my-server", Transport: "stdio", Command: "npx", Args: []string{"-y", "pkg", "--flag"}, Env: map[string]string{"A": "1", "B": "2"}, Auth: AuthHeaders},
		},
		{
			in:   "claude mcp add --transport http --client-id abc --client-secret notion https://mcp.notion.com/mcp",
			want: Draft{Name: "notion", Transport: "http", URL: "https://mcp.notion.com/mcp", Auth: AuthOAuth, OAuthClientID: "abc"},
		},
		{
			in:    "claude mcp add --transport sse linear https://mcp.linear.app/sse",
			want:  Draft{Name: "linear", Transport: "http", URL: "https://mcp.linear.app/mcp", Auth: AuthNone},
			probe: true,
		},
		{
			in:   `claude mcp add-json weather '{"type":"stdio","command":"/path/to/weather-cli","args":["--api-key","abc123"],"env":{"CACHE_DIR":"/tmp"}}'`,
			want: Draft{Name: "weather", Transport: "stdio", Command: "/path/to/weather-cli", Args: []string{"--api-key", "abc123"}, Env: map[string]string{"CACHE_DIR": "/tmp"}, Auth: AuthHeaders},
		},
		{
			in:    "gemini mcp add -t http context7 https://mcp.context7.com/mcp",
			want:  Draft{Name: "context7", Transport: "http", URL: "https://mcp.context7.com/mcp", Auth: AuthNone},
			probe: true,
		},
		{
			in:   "codex mcp add context7 --env K=V -- npx -y @upstash/context7-mcp",
			want: Draft{Name: "context7", Transport: "stdio", Command: "npx", Args: []string{"-y", "@upstash/context7-mcp"}, Env: map[string]string{"K": "V"}, Auth: AuthHeaders},
		},
		{
			in:   "codex mcp add figma --url https://mcp.figma.com/mcp --bearer-token-env-var FIGMA_TOKEN",
			want: Draft{Name: "figma", Transport: "http", URL: "https://mcp.figma.com/mcp", Auth: AuthHeaders, Headers: map[string]string{"Authorization": "Bearer "}},
		},
		{
			in:   `code --add-mcp '{"name":"my-server","command":"uvx","args":["mcp-server-fetch"]}'`,
			want: Draft{Name: "my-server", Transport: "stdio", Command: "uvx", Args: []string{"mcp-server-fetch"}, Auth: AuthHeaders},
		},
		{
			in:    "https://mcp.sentry.dev/mcp",
			want:  Draft{Name: "sentry", Transport: "http", URL: "https://mcp.sentry.dev/mcp", Auth: AuthNone},
			probe: true,
		},
		{
			in:   "npx -y @modelcontextprotocol/server-github",
			want: Draft{Name: "github", Transport: "stdio", Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-github"}, Auth: AuthHeaders},
		},
		{
			in:   "npx @playwright/mcp@latest",
			want: Draft{Name: "playwright", Transport: "stdio", Command: "npx", Args: []string{"@playwright/mcp@latest"}, Auth: AuthHeaders},
		},
		{
			in:   `{"mcpServers":{"fetch":{"command":"uvx","args":["mcp-server-fetch"]}}}`,
			want: Draft{Name: "fetch", Transport: "stdio", Command: "uvx", Args: []string{"mcp-server-fetch"}, Auth: AuthHeaders},
		},
		{
			in:   `"gh": {"type": "http", "url": "https://api.githubcopilot.com/mcp/", "headers": {"Authorization": "Bearer x"}},`,
			want: Draft{Name: "gh", Transport: "http", URL: "https://api.githubcopilot.com/mcp/", Auth: AuthHeaders, Headers: map[string]string{"Authorization": "Bearer x"}},
		},
		{
			in:   `{"mcp":{"fs":{"type":"local","command":["npx","-y","@modelcontextprotocol/server-filesystem","/tmp"],"environment":{"A":"b"}}}}`,
			want: Draft{Name: "fs", Transport: "stdio", Command: "npx", Args: []string{"-y", "@modelcontextprotocol/server-filesystem", "/tmp"}, Env: map[string]string{"A": "b"}, Auth: AuthHeaders},
		},
		{
			in:    `{"serverUrl":"https://mcp.deepwiki.com/mcp"}`,
			want:  Draft{Name: "deepwiki", Transport: "http", URL: "https://mcp.deepwiki.com/mcp", Auth: AuthNone},
			probe: true,
		},
		{
			in:   "claude mcp add \\\n  --transport stdio \\\n  db -- docker run -i --rm ghcr.io/org/db-mcp:1.2",
			want: Draft{Name: "db", Transport: "stdio", Command: "docker", Args: []string{"run", "-i", "--rm", "ghcr.io/org/db-mcp:1.2"}, Auth: AuthHeaders},
		},
	}
	for _, c := range cases {
		p, err := ParseCommand(c.in)
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		w := c.want
		w.Mode = ModeRemote
		if w.Args == nil {
			w.Args = []string{}
		}
		if w.Env == nil {
			w.Env = map[string]string{}
		}
		if w.Headers == nil {
			w.Headers = map[string]string{}
		}
		if !reflect.DeepEqual(p.Draft, w) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.in, p.Draft, w)
		}
		if p.Probe != c.probe {
			t.Errorf("%s: probe = %v, want %v", c.in, p.Probe, c.probe)
		}
		if p.Notes == nil {
			t.Errorf("%s: notes is nil", c.in)
		}
	}
}

func TestParseCommandNotes(t *testing.T) {
	p, err := ParseCommand("claude mcp add --transport sse linear https://mcp.linear.app/sse")
	if err != nil || len(p.Notes) == 0 || !strings.Contains(p.Notes[0], "/mcp") {
		t.Fatalf("sse note missing: %+v %v", p, err)
	}
	p, err = ParseCommand("claude mcp add --transport http --client-secret x https://x.example.com/mcp")
	if err != nil || len(p.Notes) == 0 || !strings.Contains(p.Notes[0], "client secret") {
		t.Fatalf("client-secret note missing: %+v %v", p, err)
	}
}

func TestParseCommandErrors(t *testing.T) {
	for _, in := range []string{
		"",
		"claude mcp list",
		"claude mcp add --transport http",
		`{"mcpServers":{"a":{"command":"x"},"b":{"command":"y"}}}`,
		`{"mcpServers":{}}`,
		"{not json",
		"claude mcp add 'unterminated",
		"claude mcp add --transport ws x wss://x",
	} {
		if _, err := ParseCommand(in); err == nil {
			t.Errorf("%q: expected an error", in)
		}
	}
}
