package httputil

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aicouncil/aicouncil/internal/provider"
)

func TestDoJSONReadsSuccessfulResponseBeyondErrorSummaryLimit(t *testing.T) {
	content := strings.Repeat("model output ", 1024)
	client := &http.Client{Transport: retryTestTransport(func(*http.Request) (*http.Response, error) {
		body := `{"content":"` + content + `"}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	var output struct {
		Content string `json:"content"`
	}
	if err := DoJSON(context.Background(), client, http.MethodPost, "https://provider.invalid", "synthetic-token", nil, &output, "openai"); err != nil {
		t.Fatal(err)
	}
	if output.Content != content {
		t.Fatal("successful model response was truncated")
	}
}

func TestDoJSONRejectsOversizedSuccessfulResponse(t *testing.T) {
	client := &http.Client{Transport: retryTestTransport(func(*http.Request) (*http.Response, error) {
		body := `{"content":"` + strings.Repeat("a", 16<<20) + `"}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	var output map[string]any
	err := DoJSON(context.Background(), client, http.MethodPost, "https://provider.invalid", "synthetic-token", nil, &output, "openai")
	if err == nil || !strings.Contains(err.Error(), "response exceeds maximum size") {
		t.Fatalf("expected an explicit response size error, got %v", err)
	}
}

func TestDoJSONKeepsErrorResponseBoundedAndRedacted(t *testing.T) {
	client := &http.Client{Transport: retryTestTransport(func(*http.Request) (*http.Response, error) {
		body := `{"api_key":"synthetic-secret","message":"` + strings.Repeat("error ", 2048) + `"}`
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	var output map[string]any
	err := DoJSON(context.Background(), client, http.MethodPost, "https://provider.invalid", "synthetic-token", nil, &output, "openai")
	var apiError *provider.APIError
	if !errors.As(err, &apiError) || !errors.Is(err, provider.ErrUnauthorized) {
		t.Fatalf("expected an authentication API error, got %v", err)
	}
	if strings.Contains(apiError.Message, "synthetic-secret") || !strings.Contains(apiError.Message, "[REDACTED]") {
		t.Fatal("provider error response was not redacted")
	}
	if len(apiError.Message) > maxErrorBody+len("…") {
		t.Fatal("provider error response exceeded the summary limit")
	}
}
