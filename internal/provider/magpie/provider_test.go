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

func TestGenerateUsesMagpieResponsesGateway(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v1/responses", r.URL.Path)
		require.Equal(t, "Bearer gateway-key", r.Header.Get("Authorization"))
		var request struct {
			Model string `json:"model"`
			Input []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"input"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		require.Equal(t, "openai/gpt-4o", request.Model)
		require.Len(t, request.Input, 1)
		require.Equal(t, "user", request.Input[0].Role)
		require.Equal(t, "say hello", request.Input[0].Content)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_magpie_1","output":[{"content":[{"text":"hello"}]}],"usage":{"input_tokens":2,"output_tokens":1}}`))
	}))
	defer server.Close()

	p := New(Config{APIKey: "gateway-key", BaseURL: server.URL + "/v1", Model: "openai/gpt-4o"})
	require.Equal(t, "magpie", p.Name())
	response, err := p.Generate(context.Background(), provider.Request{
		Messages: []provider.Message{{Role: "user", Content: "say hello"}},
	})
	require.NoError(t, err)
	require.Equal(t, "hello", string(response.Content))
	require.Equal(t, "resp_magpie_1", response.ProviderRequestID)
	require.Equal(t, int64(2), response.Usage.InputTokens)
	require.Equal(t, int64(1), response.Usage.OutputTokens)
}

func TestDefaultBaseURLIsMagpieLoopback(t *testing.T) {
	require.Equal(t, "http://127.0.0.1:3425/v1", DefaultBaseURL)
}
