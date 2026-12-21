package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/aicouncil/aicouncil/internal/observability/metrics"
)

type metricsProvider struct{}

type failedUsageProvider struct{}

func (failedUsageProvider) Name() string { return "openai" }
func (failedUsageProvider) Generate(context.Context, Request) (Response, error) {
	return Response{Usage: Usage{InputTokens: 10, OutputTokens: 5}}, errors.New("failed after reporting usage")
}

func TestMeteredProviderCountsReportedUsageOnFailure(t *testing.T) {
	response, err := WithCostMeter(failedUsageProvider{}).Generate(context.Background(), Request{Model: "gpt-4o"})
	if err == nil {
		t.Fatal("provider error must be preserved")
	}
	if response.Usage.EstimatedCostMicros != 125 {
		t.Fatalf("cost=%d, want 125", response.Usage.EstimatedCostMicros)
	}
}

func (metricsProvider) Name() string { return "openai" }
func (metricsProvider) Generate(context.Context, Request) (Response, error) {
	return Response{Usage: Usage{InputTokens: 10, OutputTokens: 5}}, nil
}

func TestMeteredProviderRecordsCallsCostAndRetries(t *testing.T) {
	collector := metrics.New()
	p := WithCostMeter(metricsProvider{}, collector)
	ctx := WithRetryCallback(context.Background(), func() { collector.ProviderRetries.Add(1) })
	RecordRetry(ctx)
	response, err := p.Generate(ctx, Request{Model: "gpt-4o"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Usage.EstimatedCostMicros == 0 {
		t.Fatal("expected price-table cost estimate")
	}
	recorder := httptest.NewRecorder()
	collector.Handler(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, want := range []string{"aicouncil_provider_calls_total 1", "aicouncil_provider_retries_total 1", "aicouncil_provider_estimated_cost_micros_total " + strconv.FormatInt(response.Usage.EstimatedCostMicros, 10)} {
		if !strings.Contains(recorder.Body.String(), want) {
			t.Errorf("missing metric %q in output:\n%s", want, recorder.Body.String())
		}
	}
}
