package magpie

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aicouncil/aicouncil/internal/provider"
	"github.com/stretchr/testify/require"
)

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Exercise the HTTP request contract entirely in process, without a gateway or
// a listening socket. These fixtures do not certify real Magpie capabilities.
func testClient(handler http.Handler) *http.Client {
	return &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		return recorder.Result(), nil
	})}
}

func TestGenerateUsesMagpieResponsesGateway(t *testing.T) {
	client := testClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v1/responses", r.URL.Path)
		require.Equal(t, "Bearer gateway-key", r.Header.Get("Authorization"))
		var request struct {
			Model string `json:"model"`
			Input []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"input"`
			Reasoning struct {
				Effort string `json:"effort"`
			} `json:"reasoning"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		require.Equal(t, "openai/gpt-4o", request.Model)
		require.Len(t, request.Input, 1)
		require.Equal(t, "user", request.Input[0].Role)
		require.Equal(t, "say hello", request.Input[0].Content)
		require.Equal(t, "medium", request.Reasoning.Effort)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_magpie_1","output":[{"content":[{"text":"hello"}]}],"usage":{"input_tokens":2,"output_tokens":1}}`))
	}))

	p := New(Config{APIKey: "gateway-key", BaseURL: "http://magpie.invalid/v1", Model: "openai/gpt-4o", HTTPClient: client})
	require.Equal(t, "magpie", p.Name())
	response, err := p.Generate(context.Background(), provider.Request{
		Messages:        []provider.Message{{Role: "user", Content: "say hello"}},
		ReasoningEffort: "medium",
	})
	require.NoError(t, err)
	require.Equal(t, "hello", string(response.Content))
	require.Equal(t, "resp_magpie_1", response.ProviderRequestID)
	require.Equal(t, int64(2), response.Usage.InputTokens)
	require.Equal(t, int64(1), response.Usage.OutputTokens)
}

func TestGenerateRejectsUnverifiedJSONSchemaCapabilityBeforeHTTP(t *testing.T) {
	for _, schema := range []string{`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`, `null`, `invalid-json`} {
		t.Run(schema, func(t *testing.T) {
			requests := 0
			client := testClient(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
			p := New(Config{APIKey: "gateway-key", BaseURL: "http://magpie.invalid/v1", Model: "openai/gpt-4o", HTTPClient: client})
			response, err := p.Generate(context.Background(), provider.Request{
				Messages:   []provider.Message{{Role: "user", Content: "return json"}},
				JSONSchema: []byte(schema),
			})
			require.ErrorIs(t, err, provider.ErrUnsupportedCapability)
			var unsupported *provider.UnsupportedCapabilityError
			require.ErrorAs(t, err, &unsupported)
			require.Equal(t, "magpie", unsupported.Provider)
			require.Equal(t, "json_schema", unsupported.Capability)
			require.Zero(t, requests, "unsupported capability must not reach the HTTP transport")
			require.Equal(t, provider.Response{}, response)
		})
	}
}

func TestGenerateDoesNotSendEmptyJSONSchema(t *testing.T) {
	for _, schema := range []string{"", "  \n\t"} {
		t.Run(schema, func(t *testing.T) {
			requests := 0
			client := testClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				var request map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				_, present := request["text"]
				require.False(t, present)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"resp_no_schema","output":[{"content":[{"text":"ok"}]}]}`))
			}))
			p := New(Config{APIKey: "gateway-key", BaseURL: "http://magpie.invalid/v1", Model: "openai/gpt-4o", HTTPClient: client})
			_, err := p.Generate(context.Background(), provider.Request{
				Messages:   []provider.Message{{Role: "user", Content: "hello"}},
				JSONSchema: []byte(schema),
			})
			require.NoError(t, err)
			require.Equal(t, 1, requests)
		})
	}
}

func TestDefaultBaseURLIsMagpieLoopback(t *testing.T) {
	require.Equal(t, "http://127.0.0.1:3425/v1", DefaultBaseURL)
}
