package openai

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

func TestGenerateMapsJSONSchemaToResponsesTextFormat(t *testing.T) {
	requests := 0
	client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		requests++
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v1/responses", r.URL.Path)
		require.Equal(t, "Bearer api-key", r.Header.Get("Authorization"))
		var request map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		require.Equal(t, "gpt-request", request["model"])
		require.Equal(t, []any{map[string]any{"role": "user", "content": "return json"}}, request["input"])
		require.Equal(t, 0.25, request["temperature"])
		require.Equal(t, map[string]any{
			"format": map[string]any{
				"type": "json_schema",
				"name": "aicouncil_response",
				"schema": map[string]any{
					"type":                 "object",
					"properties":           map[string]any{"answer": map[string]any{"type": "string"}},
					"required":             []any{"answer"},
					"additionalProperties": false,
				},
				"strict": true,
			},
		}, request["text"])
		_, hasChatFormat := request["response_format"]
		require.False(t, hasChatFormat)
		recorder := httptest.NewRecorder()
		recorder.Header().Set("Content-Type", "application/json")
		_, _ = recorder.WriteString(`{"id":"resp_schema","output":[{"content":[{"text":"{\"answer\":\"ok\"}"}]}]}`)
		return recorder.Result(), nil
	})}
	p := New(Config{APIKey: "api-key", BaseURL: "https://openai.invalid/v1", Model: "gpt-default", HTTPClient: client})
	response, err := p.Generate(context.Background(), provider.Request{
		Model:       "gpt-request",
		Messages:    []provider.Message{{Role: "user", Content: "return json"}},
		Temperature: 0.25,
		JSONSchema:  []byte(`{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}`),
	})
	require.NoError(t, err)
	require.JSONEq(t, `{"answer":"ok"}`, string(response.Content))
	require.Equal(t, 1, requests)
}

func TestGenerateDoesNotSendEmptyJSONSchema(t *testing.T) {
	for _, schema := range []string{"", "  \n\t"} {
		t.Run(schema, func(t *testing.T) {
			client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
				var request map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				_, present := request["text"]
				require.False(t, present)
				recorder := httptest.NewRecorder()
				_, _ = recorder.WriteString(`{"id":"resp_no_schema","output":[{"content":[{"text":"ok"}]}]}`)
				return recorder.Result(), nil
			})}
			p := New(Config{APIKey: "api-key", BaseURL: "https://openai.invalid/v1", HTTPClient: client})
			_, err := p.Generate(context.Background(), provider.Request{JSONSchema: []byte(schema)})
			require.NoError(t, err)
		})
	}
}
