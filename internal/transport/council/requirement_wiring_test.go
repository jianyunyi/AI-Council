package council

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/aicouncil/aicouncil/internal/app/aimodel"
	"github.com/aicouncil/aicouncil/internal/app/group"
	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/provider"
	"github.com/aicouncil/aicouncil/internal/security/providerkeys"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
	"github.com/stretchr/testify/require"
)

type rewriteProviderRoundTripper struct{ target string }

func (r rewriteProviderRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	target, err := url.Parse(r.target)
	if err != nil {
		return nil, err
	}
	copy := req.Clone(req.Context())
	copy.URL.Scheme, copy.URL.Host = target.Scheme, target.Host
	copy.Host = target.Host
	return http.DefaultTransport.RoundTrip(copy)
}

func TestGroupProviderAdapterSendsVersionedSchemasAndModelDefaults(t *testing.T) {
	received := make(chan map[string]any, 3)
	providerServer := newJSONProviderTestServer(t, received)
	defer providerServer.Close()

	previous := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: rewriteProviderRoundTripper{target: providerServer.URL}}
	t.Cleanup(func() { http.DefaultClient = previous })

	params := []byte(`{"temperature":0.8,"max_output_tokens":321,"timeout_ms":12000,"reasoning_effort":"high"}`)
	adapter, profileID := newWiringAdapter(t, "openai", params)

	_, err := adapter.Generate(context.Background(), group.InvokeRequest{
		OwnerID: "owner", AIModelID: "model-1", Messages: []group.InvokeMessage{{Role: "user", Content: "propose"}},
		JSONMode: true, Temperature: 0.2,
	})
	require.NoError(t, err)
	payload := <-received
	require.Equal(t, "gpt-test", payload["model"])
	require.Equal(t, 0.8, payload["temperature"], "the configured model default must be sent instead of being dropped")
	require.Equal(t, float64(321), payload["max_output_tokens"])
	require.Equal(t, map[string]any{"effort": "high"}, payload["reasoning"])
	format := payload["text"].(map[string]any)["format"].(map[string]any)
	require.Equal(t, "json_schema", format["type"])
	require.Equal(t, schema.ExecutionPlanV1SchemaName, format["name"])
	require.Equal(t, true, format["strict"])
	assertSchemaShape(t, format["schema"], schema.ExecutionPlanV1JSONSchema())

	// A configured zero is still an override, not an absent/default value.
	require.NoError(t, adapter.a.db.Model(&sqlite.AIModelRecord{}).Where("id = ?", "model-1").
		Update("default_params_json", []byte(`{"temperature":0}`)).Error)
	_, err = adapter.Generate(context.Background(), group.InvokeRequest{
		OwnerID: "owner", AIModelID: "model-1", Messages: []group.InvokeMessage{{Role: "user", Content: "propose again"}},
		JSONMode: true, Temperature: 0.2,
	})
	require.NoError(t, err)
	payload = <-received
	value, present := payload["temperature"]
	require.True(t, present)
	require.Equal(t, float64(0), value)

	_, err = adapter.GenerateForProfile(context.Background(), profileID, "gpt-redteam", group.InvokeRequest{
		OwnerID: "owner", Messages: []group.InvokeMessage{{Role: "user", Content: "red team"}}, JSONMode: true,
	})
	require.NoError(t, err)
	payload = <-received
	require.Equal(t, "gpt-redteam", payload["model"])
	require.Equal(t, []any{map[string]any{"role": "user", "content": "red team"}}, payload["input"])
	format = payload["text"].(map[string]any)["format"].(map[string]any)
	require.Equal(t, schema.RedTeamReportV1SchemaName, format["name"])
	require.Equal(t, true, format["strict"])
	assertSchemaShape(t, format["schema"], schema.RedTeamReportV1JSONSchema())

	for _, tc := range []struct {
		purpose, name string
		schemaJSON    []byte
		fields        []string
	}{
		{group.PurposePropose, schema.ExecutionPlanV1SchemaName, schema.ExecutionPlanV1JSONSchema(), []string{"version", "patches", "commands", "verification_commands", "acceptance", "recovery"}},
		{group.PurposeProposeRepair, schema.ExecutionPlanV1SchemaName, schema.ExecutionPlanV1JSONSchema(), []string{"version", "patches", "commands", "verification_commands", "acceptance", "recovery"}},
		{group.PurposeReview, schema.GroupReviewV1SchemaName, schema.GroupReviewV1JSONSchema(), []string{"verdict", "rationale"}},
		{group.PurposeResult, schema.GroupResultV1SchemaName, schema.GroupResultV1JSONSchema(), []string{"summary_md", "acceptance_report"}},
	} {
		t.Run(tc.purpose, func(t *testing.T) {
			_, err := adapter.Generate(context.Background(), group.InvokeRequest{
				OwnerID: "owner", AIModelID: "model-1", Purpose: tc.purpose,
				Messages: []group.InvokeMessage{{Role: "user", Content: tc.purpose}}, JSONMode: true,
			})
			require.NoError(t, err)
			payload := <-received
			format := payload["text"].(map[string]any)["format"].(map[string]any)
			require.Equal(t, tc.name, format["name"])
			require.Equal(t, "json_schema", format["type"])
			require.Equal(t, true, format["strict"])
			assertSchemaShape(t, format["schema"], tc.schemaJSON)
			properties := format["schema"].(map[string]any)["properties"].(map[string]any)
			fields := make([]string, 0, len(properties))
			for field := range properties {
				fields = append(fields, field)
			}
			require.ElementsMatch(t, tc.fields, fields)
		})
	}

	_, err = adapter.Generate(context.Background(), group.InvokeRequest{
		OwnerID: "owner", AIModelID: "model-1", Purpose: "unknown", JSONMode: true,
	})
	require.ErrorContains(t, err, `unsupported group JSON invocation purpose "unknown"`)
	select {
	case <-received:
		t.Fatal("unknown JSON purposes must fail before HTTP")
	default:
	}
}

func newJSONProviderTestServer(t *testing.T, received chan<- map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		data, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var payload map[string]any
		if err := json.Unmarshal(data, &payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		received <- payload
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_test","output":[{"content":[{"text":"{}"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
}

func newWiringAdapter(t *testing.T, providerName string, params []byte) (groupProviderAdapter, string) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "council.db"))
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = pool.Close() })
	keys, err := providerkeys.New(db, bytes.Repeat([]byte{4}, 32))
	require.NoError(t, err)
	profile, err := keys.Create(context.Background(), "owner", providerName, "gpt-test", "sk-test")
	require.NoError(t, err)
	require.NoError(t, db.Create(&sqlite.AIModelRecord{
		ID: "model-1", ProviderProfileID: profile.ID, Model: "gpt-test", Handle: "gpt-test",
		DisplayName: "Test", DefaultParamsJSON: params, Status: "active", CreatedBy: "owner",
	}).Error)
	api := NewPersistentAPI(db).WithProviderKeys(keys)
	api.aiModels = aimodel.NewService(sqlite.NewAIModelRepo(db), profileLookupAdapter{db: db}, modelListerAdapter{db: db}, nil, nil)
	return groupProviderAdapter{a: api}, profile.ID
}

type wiringRoundTripper func(*http.Request) (*http.Response, error)

func (f wiringRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestGroupProviderAdapterAppliesModelTimeoutToHTTPRequest(t *testing.T) {
	adapter, _ := newWiringAdapter(t, "openai", []byte(`{"timeout_ms":1000}`))
	var deadline time.Time
	previous := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: wiringRoundTripper(func(req *http.Request) (*http.Response, error) {
		var present bool
		deadline, present = req.Context().Deadline()
		require.True(t, present, "the provider HTTP request must carry the model timeout")
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	t.Cleanup(func() { http.DefaultClient = previous })
	start := time.Now()
	_, err := adapter.Generate(context.Background(), group.InvokeRequest{OwnerID: "owner", AIModelID: "model-1"})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.WithinDuration(t, start.Add(time.Second), deadline, 250*time.Millisecond)
	require.Less(t, time.Since(start), 3*time.Second)
}

func TestGroupProviderAdapterRejectsUnsupportedSettingsBeforeHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, providerName, params, capability string
		jsonMode                               bool
	}{
		{"magpie schema", "magpie", `{}`, "json_schema", true},
		{"magpie tokens", "magpie", `{"max_output_tokens":321}`, "max_output_tokens", false},
		{"deepseek schema", "deepseek", `{}`, "json_schema", true},
		{"anthropic schema", "anthropic", `{}`, "json_schema", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter, _ := newWiringAdapter(t, tc.providerName, []byte(tc.params))
			requests := 0
			previous := http.DefaultClient
			http.DefaultClient = &http.Client{Transport: wiringRoundTripper(func(*http.Request) (*http.Response, error) {
				requests++
				return nil, errors.New("unexpected HTTP request")
			})}
			t.Cleanup(func() { http.DefaultClient = previous })
			_, err := adapter.Generate(context.Background(), group.InvokeRequest{OwnerID: "owner", AIModelID: "model-1", JSONMode: tc.jsonMode})
			require.ErrorIs(t, err, provider.ErrUnsupportedCapability)
			var unsupported *provider.UnsupportedCapabilityError
			require.ErrorAs(t, err, &unsupported)
			require.Equal(t, tc.providerName, unsupported.Provider)
			require.Equal(t, tc.capability, unsupported.Capability)
			require.Zero(t, requests)
		})
	}
}

func TestGroupProviderAdapterAllowsDocumentedMagpieReasoningEffort(t *testing.T) {
	adapter, _ := newWiringAdapter(t, "magpie", []byte(`{"reasoning_effort":"high"}`))
	previous := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: wiringRoundTripper(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, http.MethodPost, req.Method)
		require.Equal(t, "/v1/responses", req.URL.Path)
		require.Equal(t, "Bearer sk-test", req.Header.Get("Authorization"))
		var payload struct {
			Model string `json:"model"`
			Input []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"input"`
			Reasoning struct {
				Effort string `json:"effort"`
			} `json:"reasoning"`
		}
		require.NoError(t, json.NewDecoder(req.Body).Decode(&payload))
		require.Equal(t, "gpt-test", payload.Model)
		require.Equal(t, "high", payload.Reasoning.Effort)
		require.Len(t, payload.Input, 1)
		require.Equal(t, "question", payload.Input[0].Content)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":"resp_magpie_wire","output":[{"content":[{"text":"answer"}]}]}`))),
			Request:    req,
		}, nil
	})}
	t.Cleanup(func() { http.DefaultClient = previous })

	result, err := adapter.Generate(context.Background(), group.InvokeRequest{
		OwnerID: "owner", AIModelID: "model-1", Messages: []group.InvokeMessage{{Role: "user", Content: "question"}},
	})
	require.NoError(t, err)
	require.Equal(t, "answer", result.Content)
}

func TestModelProviderRequestValidatesStoredDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"unknown", "unknown", float64(1)},
		{"temperature type", "temperature", "0.5"},
		{"temperature low", "temperature", -0.1},
		{"temperature high", "temperature", 2.1},
		{"temperature NaN", "temperature", math.NaN()},
		{"temperature infinite", "temperature", math.Inf(1)},
		{"tokens fraction", "max_output_tokens", 1.5},
		{"tokens low", "max_output_tokens", float64(0)},
		{"tokens high", "max_output_tokens", float64(200001)},
		{"tokens infinite", "max_output_tokens", math.Inf(-1)},
		{"timeout fraction", "timeout_ms", 1000.5},
		{"timeout low", "timeout_ms", float64(999)},
		{"timeout high", "timeout_ms", float64(600001)},
		{"timeout NaN", "timeout_ms", math.NaN()},
		{"reasoning effort", "reasoning_effort", "extreme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, cancel, _, err := modelProviderRequest(context.Background(), &aimodel.View{
				DefaultParams: map[string]any{tc.key: tc.value},
			}, "openai", group.InvokeRequest{}, nil)
			defer cancel()
			require.ErrorContains(t, err, "stored AI model parameters")
		})
	}
}

func TestModelProviderRequestKeepsFallbackAndEarlierCallerDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	parentDeadline, _ := ctx.Deadline()
	callCtx, cancelCall, request, err := modelProviderRequest(ctx, &aimodel.View{
		DefaultParams: map[string]any{"timeout_ms": float64(12000)},
	}, "openai", group.InvokeRequest{Temperature: 0.2}, nil)
	defer cancelCall()
	require.NoError(t, err)
	require.Equal(t, 0.2, request.Temperature)
	deadline, present := callCtx.Deadline()
	require.True(t, present)
	require.Equal(t, parentDeadline, deadline)
}

func assertSchemaShape(t *testing.T, got any, want []byte) {
	t.Helper()
	var expected any
	require.NoError(t, json.Unmarshal(want, &expected))
	require.Equal(t, expected, got)
	root := got.(map[string]any)
	require.Equal(t, false, root["additionalProperties"])
}
