package provider_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/aicouncil/aicouncil/internal/provider"
	"github.com/aicouncil/aicouncil/internal/provider/anthropic"
	"github.com/aicouncil/aicouncil/internal/provider/deepseek"
	"github.com/aicouncil/aicouncil/internal/provider/magpie"
	"github.com/aicouncil/aicouncil/internal/provider/openai"
	"github.com/stretchr/testify/require"
)

func TestAdaptersMapOutputParametersAndExplicitZeroTemperature(t *testing.T) {
	for _, tc := range []struct {
		name, tokenField, body string
		new                    func(*http.Client) provider.ModelProvider
	}{
		{"openai", "max_output_tokens", `{"output":[{"content":[{"text":"{}"}]}]}`, func(c *http.Client) provider.ModelProvider {
			return openai.New(openai.Config{HTTPClient: c})
		}},
		{"deepseek", "max_tokens", `{"choices":[{"message":{"content":"{}"}}]}`, func(c *http.Client) provider.ModelProvider {
			return deepseek.New(deepseek.Config{HTTPClient: c})
		}},
		{"anthropic", "max_tokens", `{"content":[{"text":"{}"}]}`, func(c *http.Client) provider.ModelProvider {
			return anthropic.New(anthropic.Config{HTTPClient: c})
		}},
		{"magpie", "", `{"output":[{"content":[{"text":"{}"}]}]}`, func(c *http.Client) provider.ModelProvider {
			return magpie.New(magpie.Config{HTTPClient: c})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := contractClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&payload))
				if tc.tokenField != "" {
					require.Equal(t, float64(1234), payload[tc.tokenField])
				}
				value, present := payload["temperature"]
				require.True(t, present, "an explicitly configured zero must be serialized")
				require.Equal(t, float64(0), value)
				if tc.name == "openai" || tc.name == "magpie" {
					require.Equal(t, map[string]any{"effort": "high"}, payload["reasoning"])
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			req := provider.Request{Temperature: 0, TemperatureSet: true}
			if tc.tokenField != "" {
				req.MaxOutputTokens = 1234
			}
			if tc.name == "openai" || tc.name == "magpie" {
				req.ReasoningEffort = "high"
			}
			_, err := tc.new(client).Generate(context.Background(), req)
			require.NoError(t, err)
		})
	}
}

func TestAdaptersRejectUnsupportedCapabilitiesBeforeHTTP(t *testing.T) {
	constructors := map[string]func(*http.Client) provider.ModelProvider{
		"deepseek":  func(c *http.Client) provider.ModelProvider { return deepseek.New(deepseek.Config{HTTPClient: c}) },
		"anthropic": func(c *http.Client) provider.ModelProvider { return anthropic.New(anthropic.Config{HTTPClient: c}) },
		"magpie":    func(c *http.Client) provider.ModelProvider { return magpie.New(magpie.Config{HTTPClient: c}) },
	}
	for name, newProvider := range constructors {
		for _, tc := range []struct {
			capability string
			request    provider.Request
		}{
			{"json_schema", provider.Request{JSONSchema: []byte(`{"type":"object"}`)}},
			{"reasoning_effort", provider.Request{ReasoningEffort: "high"}},
			{"max_output_tokens", provider.Request{MaxOutputTokens: 100}},
		} {
			if tc.capability == "reasoning_effort" && name == "magpie" {
				continue
			}
			if tc.capability == "max_output_tokens" && name != "magpie" {
				continue
			}
			t.Run(name+"/"+tc.capability, func(t *testing.T) {
				requests := 0
				client := contractClient(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
				_, err := newProvider(client).Generate(context.Background(), tc.request)
				require.ErrorIs(t, err, provider.ErrUnsupportedCapability)
				var unsupported *provider.UnsupportedCapabilityError
				require.ErrorAs(t, err, &unsupported)
				require.Equal(t, name, unsupported.Provider)
				require.Equal(t, tc.capability, unsupported.Capability)
				require.Zero(t, requests)
			})
		}
	}
}
