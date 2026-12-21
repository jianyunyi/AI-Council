package council

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/aicouncil/aicouncil/internal/app/aimodel"
	"github.com/aicouncil/aicouncil/internal/app/group"
	"github.com/aicouncil/aicouncil/internal/council/schema"
	"github.com/aicouncil/aicouncil/internal/provider"
	"github.com/aicouncil/aicouncil/internal/provider/anthropic"
	"github.com/aicouncil/aicouncil/internal/provider/deepseek"
	"github.com/aicouncil/aicouncil/internal/provider/magpie"
	"github.com/aicouncil/aicouncil/internal/provider/openai"
	"github.com/aicouncil/aicouncil/internal/storage/sqlite"
)

// groupProviderAdapter implements group.ProviderInvoker over the REAL
// profile -> provider mechanism (WIRING W6 of the P6 plan): the same one
// the council factory in cmd/council-server uses for role-assigned seats.
// An AI model's registry entry names a provider profile; the profile's
// owner + provider type come from the profile record, its API key is
// decrypted via providerkeys.Service.Secret, and the provider is built by
// the per-type constructors and wrapped in the cost meter. The Quick
// draft's providerForProfile helper does not exist and nothing here
// invents a parallel mechanism.
type groupProviderAdapter struct{ a *API }

func modelProviderRequest(ctx context.Context, view *aimodel.View, providerName string, req group.InvokeRequest, messages []provider.Message) (context.Context, context.CancelFunc, provider.Request, error) {
	result := provider.Request{Model: view.Model, Messages: messages, Temperature: req.Temperature}
	if err := aimodel.ValidateDefaultParams(view.DefaultParams); err != nil {
		return ctx, func() {}, provider.Request{}, fmt.Errorf("stored AI model parameters: %w", err)
	}
	number := func(key string) (float64, bool) {
		value, ok := view.DefaultParams[key]
		if !ok {
			return 0, false
		}
		return value.(float64), true
	}
	// InvokeRequest.Temperature is the pipeline fallback (currently 0.2).
	// A configured model default wins, including an explicitly configured zero.
	if temperature, ok := number("temperature"); ok {
		result.Temperature = temperature
		result.TemperatureSet = true
	}
	if maxTokens, ok := number("max_output_tokens"); ok {
		result.MaxOutputTokens = int64(maxTokens)
	}
	timeout := time.Duration(0)
	if timeoutMS, ok := number("timeout_ms"); ok {
		timeout = time.Duration(timeoutMS) * time.Millisecond
	}
	if effort, ok := view.DefaultParams["reasoning_effort"]; ok {
		value := effort.(string)
		if providerName != "openai" && providerName != "magpie" {
			return ctx, func() {}, provider.Request{}, &provider.UnsupportedCapabilityError{Provider: providerName, Capability: "reasoning_effort"}
		}
		result.ReasoningEffort = value
	}
	if providerName == "magpie" && result.MaxOutputTokens > 0 {
		// Magpie's local contract does not establish support for Responses output
		// limits; do not silently claim a model default took effect.
		return ctx, func() {}, provider.Request{}, &provider.UnsupportedCapabilityError{Provider: providerName, Capability: "max_output_tokens"}
	}
	if timeout > 0 {
		callCtx, cancel := context.WithTimeout(ctx, timeout)
		return callCtx, cancel, result, nil
	}
	return ctx, func() {}, result, nil
}

func (ad groupProviderAdapter) Generate(ctx context.Context, req group.InvokeRequest) (group.InvokeResult, error) {
	a := ad.a
	if a.aiModels == nil || a.db == nil {
		return group.InvokeResult{}, errors.New("ai model registry is not available on this server")
	}
	view, err := a.aiModels.Get(ctx, req.AIModelID, aimodel.OwnerScope(group.AIModelOwnerID(req.OwnerID)))
	if err != nil {
		return group.InvokeResult{}, fmt.Errorf("resolve ai model %s: %w", req.AIModelID, err)
	}
	if a.providerKeys == nil {
		return group.InvokeResult{}, errors.New("provider keys are not configured on this server (PROVIDER_KEY_ENCRYPTION_KEY is unset)")
	}
	var profile sqlite.ProviderProfileRecord
	if err := a.db.WithContext(ctx).Where("id = ? AND owner_user_id = ?", view.ProviderProfileID, group.AIModelOwnerID(req.OwnerID)).First(&profile).Error; err != nil {
		return group.InvokeResult{}, fmt.Errorf("load provider profile %s: %w", view.ProviderProfileID, err)
	}
	secret, err := a.providerKeys.Secret(ctx, profile.OwnerUserID, profile.ID)
	if err != nil {
		return group.InvokeResult{}, fmt.Errorf("decrypt provider key: %w", err)
	}
	var p provider.ModelProvider
	switch profile.Provider {
	case "openai":
		p = openai.New(openai.Config{APIKey: secret, Model: view.Model})
	case "deepseek":
		p = deepseek.New(deepseek.Config{APIKey: secret, Model: view.Model})
	case "anthropic":
		p = anthropic.New(anthropic.Config{APIKey: secret, Model: view.Model})
	case "magpie":
		p = magpie.New(magpie.Config{APIKey: secret, BaseURL: a.magpieBaseURL, Model: view.Model})
	default:
		return group.InvokeResult{}, fmt.Errorf("unsupported provider %q", profile.Provider)
	}
	p = provider.WithCostMeter(p, a.Metrics())

	msgs := make([]provider.Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		msgs = append(msgs, provider.Message{Role: m.Role, Content: m.Content})
	}
	callCtx, cancel, preq, err := modelProviderRequest(ctx, view, profile.Provider, req, msgs)
	defer cancel()
	if err != nil {
		return group.InvokeResult{}, err
	}
	if req.JSONMode {
		switch req.Purpose {
		case "", group.PurposePropose, group.PurposeProposeRepair:
			// Empty purpose preserves the original direct-adapter plan contract.
			// Service invocations always provide an explicit purpose.
			preq.JSONSchema = schema.ExecutionPlanV1JSONSchema()
			preq.JSONSchemaName = schema.ExecutionPlanV1SchemaName
		case group.PurposeReview:
			preq.JSONSchema = schema.GroupReviewV1JSONSchema()
			preq.JSONSchemaName = schema.GroupReviewV1SchemaName
		case group.PurposeResult:
			preq.JSONSchema = schema.GroupResultV1JSONSchema()
			preq.JSONSchemaName = schema.GroupResultV1SchemaName
		default:
			return group.InvokeResult{}, fmt.Errorf("unsupported group JSON invocation purpose %q", req.Purpose)
		}
	}
	resp, err := p.Generate(callCtx, preq)
	if err != nil {
		return group.InvokeResult{}, err
	}
	return group.InvokeResult{
		Content:           string(resp.Content),
		InputTokens:       resp.Usage.InputTokens,
		OutputTokens:      resp.Usage.OutputTokens,
		ProviderRequestID: resp.ProviderRequestID,
	}, nil
}

// GenerateForProfile implements group.ProfileProviderInvoker (P8): a
// red-team seat names a provider profile + model directly (Part A role
// assignment), which may not be a registered AI model, so Generate's
// AIModelID lookup cannot serve it. The construction is identical to
// Generate's — profile record, decrypted secret, per-type provider,
// cost meter — with the seat's model instead of the registry's.
func (ad groupProviderAdapter) GenerateForProfile(ctx context.Context, profileID, model string, req group.InvokeRequest) (group.InvokeResult, error) {
	a := ad.a
	if a.db == nil {
		return group.InvokeResult{}, errors.New("storage is not available on this server")
	}
	if a.providerKeys == nil {
		return group.InvokeResult{}, errors.New("provider keys are not configured on this server (PROVIDER_KEY_ENCRYPTION_KEY is unset)")
	}
	var profile sqlite.ProviderProfileRecord
	if err := a.db.WithContext(ctx).Where("id = ? AND owner_user_id = ?", profileID, group.AIModelOwnerID(req.OwnerID)).First(&profile).Error; err != nil {
		return group.InvokeResult{}, fmt.Errorf("load provider profile %s: %w", profileID, err)
	}
	secret, err := a.providerKeys.Secret(ctx, profile.OwnerUserID, profile.ID)
	if err != nil {
		return group.InvokeResult{}, fmt.Errorf("decrypt provider key: %w", err)
	}
	var p provider.ModelProvider
	switch profile.Provider {
	case "openai":
		p = openai.New(openai.Config{APIKey: secret, Model: model})
	case "deepseek":
		p = deepseek.New(deepseek.Config{APIKey: secret, Model: model})
	case "anthropic":
		p = anthropic.New(anthropic.Config{APIKey: secret, Model: model})
	case "magpie":
		p = magpie.New(magpie.Config{APIKey: secret, BaseURL: a.magpieBaseURL, Model: model})
	default:
		return group.InvokeResult{}, fmt.Errorf("unsupported provider %q", profile.Provider)
	}
	p = provider.WithCostMeter(p, a.Metrics())

	msgs := make([]provider.Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		msgs = append(msgs, provider.Message{Role: m.Role, Content: m.Content})
	}
	preq := provider.Request{Model: model, Messages: msgs, Temperature: req.Temperature}
	if req.JSONMode {
		preq.JSONSchema = schema.RedTeamReportV1JSONSchema()
		preq.JSONSchemaName = schema.RedTeamReportV1SchemaName
	}
	resp, err := p.Generate(ctx, preq)
	if err != nil {
		return group.InvokeResult{}, err
	}
	return group.InvokeResult{
		Content:           string(resp.Content),
		InputTokens:       resp.Usage.InputTokens,
		OutputTokens:      resp.Usage.OutputTokens,
		ProviderRequestID: resp.ProviderRequestID,
	}, nil
}
