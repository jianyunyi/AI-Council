package main

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	councilengine "github.com/aicouncil/aicouncil/internal/council"
	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/stretchr/testify/require"
)

func TestCouncilLimitsConfigDefaultsAndValues(t *testing.T) {
	getenv := func(string) string { return "" }
	limits, err := councilLimitsFromEnv(getenv)
	require.NoError(t, err)
	require.Equal(t, councilengine.Limits{Timeout: 2 * time.Minute}, limits)
	values := map[string]string{"COUNCIL_QUORUM": "2", "COUNCIL_MAX_INPUT_TOKENS": "100", "COUNCIL_MAX_OUTPUT_TOKENS": "200", "COUNCIL_MAX_COST_MICROS": strconv.FormatInt(math.MaxInt64, 10)}
	limits, err = councilLimitsFromEnv(func(key string) string { return values[key] })
	require.NoError(t, err)
	require.Equal(t, councilengine.Limits{Quorum: 2, MaxInputTokens: 100, MaxOutputTokens: 200, MaxCostMicros: math.MaxInt64, Timeout: 2 * time.Minute}, limits)
}

func TestCouncilLimitsConfigRejectsInvalidValues(t *testing.T) {
	for _, key := range []string{"COUNCIL_QUORUM", "COUNCIL_MAX_INPUT_TOKENS", "COUNCIL_MAX_OUTPUT_TOKENS", "COUNCIL_MAX_COST_MICROS"} {
		for _, value := range []string{"-1", "1.2", "NaN", "9223372036854775808", " "} {
			t.Run(key+"/"+value, func(t *testing.T) {
				_, err := councilLimitsFromEnv(func(name string) string {
					if name == key {
						return value
					}
					return ""
				})
				require.ErrorContains(t, err, key)
			})
		}
	}
}

type limitsRoundTripper func(*http.Request) (*http.Response, error)

func (f limitsRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestBothWorkflowFactoriesEnforceConfiguredLimits(t *testing.T) {
	for _, key := range []string{"OPENAI_API_KEY", "DEEPSEEK_API_KEY", "ANTHROPIC_API_KEY"} {
		t.Setenv(key, "")
	}
	t.Setenv("OPENAI_API_KEY", "test-key")
	t.Setenv("OPENAI_MODEL", "gpt-4o")
	original := http.DefaultClient
	t.Cleanup(func() { http.DefaultClient = original })
	http.DefaultClient = &http.Client{Transport: limitsRoundTripper(func(req *http.Request) (*http.Response, error) {
		body := `{"output":[{"content":[{"text":"{}"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header), Request: req}, nil
	})}
	for _, test := range []struct {
		name   string
		limits councilengine.Limits
		want   error
	}{
		{"quorum", councilengine.Limits{Quorum: 2}, councilengine.ErrQuorumNotMet},
		{"input", councilengine.Limits{MaxInputTokens: 1}, councilengine.ErrBudgetExceeded},
		{"output", councilengine.Limits{MaxOutputTokens: 1}, councilengine.ErrBudgetExceeded},
		{"cost", councilengine.Limits{MaxCostMicros: 1}, councilengine.ErrBudgetExceeded},
	} {
		for _, factory := range []string{"environment", "account"} {
			t.Run(fmt.Sprintf("%s/%s", factory, test.name), func(t *testing.T) {
				var workflow *councilengine.Workflow
				if factory == "environment" {
					workflow = configuredWorkflow(nil, test.limits)
				} else {
					workflow = configuredWorkflowFor(map[string]modelCredential{"openai": {Key: "test-key", Model: "gpt-4o"}}, nil, test.limits)
				}
				require.NotNil(t, workflow)
				if test.name == "quorum" {
					_, err := workflow.Engine.Propose(context.Background(), schema.TaskBrief{}, workflow.Proposers)
					require.ErrorIs(t, err, test.want)
					return
				}
				// A single review seat can make two calls; the shared stage budget must stop the second.
				_, err := workflow.Engine.Review(context.Background(), []councilengine.Generated[schema.Proposal]{{Seat: councilengine.Seat{ID: "p1"}}, {Seat: councilengine.Seat{ID: "p2"}}}, []councilengine.Seat{{ID: "reviewer", Provider: "openai", Model: "gpt-4o"}})
				require.ErrorIs(t, err, test.want)
			})
		}
	}
}
