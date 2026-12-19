package aiproxy

import (
	"context"
	"strings"
)

// Protocols (usage.protocol values).
const (
	ProtoChat      = "openai-chat"
	ProtoResponses = "openai-responses"
	ProtoAnthropic = "anthropic"
)

// kindFor maps an endpoint protocol to the provider kind serving it.
func kindFor(protocol string) string {
	if protocol == ProtoAnthropic {
		return KindAnthropic
	}
	return KindOpenAI
}

// candidate is one provider/model pair able to serve a request.
type candidate struct {
	ProviderID, ProviderName, Kind, BaseURL, APIKey string
	Model                                           string // upstream model name
	InputPrice, OutputPrice                         float64
}

func defaultBaseURL(kind string) string {
	if kind == KindAnthropic {
		return "https://api.anthropic.com/v1"
	}
	return "https://api.openai.com/v1"
}

// candidates returns the enabled providers of the endpoint's kind that serve
// the requested model name (alias or model), ordered by priority.
func (a *api) candidates(ctx context.Context, protocol, requested string) ([]candidate, error) {
	if requested == "" {
		return nil, nil
	}
	rows, err := a.d.DB.SQL.QueryContext(ctx,
		`SELECT p.id,p.name,p.kind,p.base_url,p.api_key_enc,m.model,m.input_price,m.output_price
		 FROM ai_models m JOIN ai_providers p ON p.id=m.provider_id
		 WHERE p.enabled=1 AND p.kind=? AND (m.alias=? OR m.model=?)
		 ORDER BY p.priority, p.name, m.id`, kindFor(protocol), requested, requested)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []candidate
	for rows.Next() {
		var c candidate
		var enc string
		if err := rows.Scan(&c.ProviderID, &c.ProviderName, &c.Kind, &c.BaseURL, &enc, &c.Model, &c.InputPrice, &c.OutputPrice); err != nil {
			return nil, err
		}
		if enc != "" {
			b, err := a.d.Box.Open(enc)
			if err != nil {
				return nil, err
			}
			c.APIKey = string(b)
		}
		c.BaseURL = strings.TrimRight(c.BaseURL, "/")
		if c.BaseURL == "" {
			c.BaseURL = defaultBaseURL(c.Kind)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
