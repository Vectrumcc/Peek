package mcpgw

import (
	"bytes"
	"encoding/json"
	"strings"
)

// TokenPlaceholder stands in for a client token that is no longer known.
const TokenPlaceholder = "<TOKEN>"

// SnippetEntryName is the harness entry name used in a client's snippets:
// "aihead-<slug>", so a manual client never collides with the CLI-managed
// "aihead" entry.
func SnippetEntryName(clientName string) string {
	slug := Slugify(clientName)
	if slug == "" {
		slug = "client"
	}
	return strings.TrimRight(ReservedName+"-"+slug, "-")
}

// Snippets returns copy-paste configs that point a harness at the gateway.
// Keys: claude-code, codex, opencode, generic.
func Snippets(name, url, token string) map[string]string {
	auth := "Bearer " + token
	opencode := map[string]any{"mcp": map[string]any{"servers": map[string]any{name: map[string]any{
		"type": "remote", "url": url, "headers": map[string]string{"Authorization": auth}, "oauth": false,
	}}}}
	return map[string]string{
		"claude-code": "claude mcp add --scope user --transport http " + name + " " + url +
			" --header " + shellQuote("Authorization: "+auth),
		"codex": "[mcp_servers." + name + "]\n" +
			"url = " + quote(url) + "\n" +
			"http_headers = { Authorization = " + quote(auth) + " }\n",
		"opencode": indentJSON(opencode),
		"generic":  "URL: " + url + "\nHeader: Authorization: " + auth + "\n",
	}
}

// quote returns s as a JSON string, which is also a valid TOML basic string.
// HTML escaping is off so "<TOKEN>" stays readable.
func quote(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(s)
	return strings.TrimSpace(b.String())
}

func indentJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	enc.Encode(v)
	return b.String()
}

// shellQuote double-quotes s for a POSIX shell.
func shellQuote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")
	return `"` + r.Replace(s) + `"`
}
