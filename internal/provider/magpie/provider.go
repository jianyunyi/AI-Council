package magpie

import (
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
	return p.inner.Generate(ctx, req)
}
