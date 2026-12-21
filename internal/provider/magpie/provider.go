package magpie

import (
	"bytes"
	"context"
	"net/http"

	"github.com/aicouncil/aicouncil/internal/provider"
	"github.com/aicouncil/aicouncil/internal/provider/openai"
)

// DefaultBaseURL is Magpie's default local OpenAI-compatible gateway endpoint.
const DefaultBaseURL = "http://127.0.0.1:3425/v1"

type Config struct {
	APIKey     string
	BaseURL    string
	Model      string
	HTTPClient *http.Client
}

type Provider struct {
	inner *openai.Provider
}

func New(cfg Config) *Provider {
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	return &Provider{inner: openai.New(openai.Config{
		APIKey:       cfg.APIKey,
		BaseURL:      cfg.BaseURL,
		Model:        cfg.Model,
		HTTPClient:   cfg.HTTPClient,
		ProviderName: "magpie",
	})}
}

func (p *Provider) Name() string { return "magpie" }

func (p *Provider) Generate(ctx context.Context, req provider.Request) (provider.Response, error) {
	if req.MaxOutputTokens != 0 {
		return provider.Response{}, &provider.UnsupportedCapabilityError{Provider: p.Name(), Capability: "max_output_tokens"}
	}
	// Magpie's integration docs list Responses and say reasoning is translated
	// through each API's native field (reasoning.effort for Responses). They do
	// not establish support for text.format JSON Schema options, so reject those
	// explicitly rather than assuming every OpenAI-compatible gateway supports it.
	if len(bytes.TrimSpace(req.JSONSchema)) != 0 {
		return provider.Response{}, &provider.UnsupportedCapabilityError{Provider: p.Name(), Capability: "json_schema"}
	}
	return p.inner.Generate(ctx, req)
}
