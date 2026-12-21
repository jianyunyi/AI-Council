package provider

import (
	"context"
	"errors"
	"fmt"
)

var (
	ErrUnauthorized          = errors.New("provider unauthorized")
	ErrRateLimited           = errors.New("provider rate limited")
	ErrInvalidOutput         = errors.New("provider invalid output")
	ErrUnsupportedCapability = errors.New("provider unsupported capability")
)

// UnsupportedCapabilityError reports an explicitly requested feature that an
// adapter cannot safely provide. Callers can use errors.Is with
// ErrUnsupportedCapability or errors.As to inspect the provider and capability.
type UnsupportedCapabilityError struct {
	Provider   string
	Capability string
}

func (e *UnsupportedCapabilityError) Error() string {
	return fmt.Sprintf("%s: unsupported capability: %s", e.Provider, e.Capability)
}

func (e *UnsupportedCapabilityError) Unwrap() error { return ErrUnsupportedCapability }

type APIError struct {
	Provider string
	Status   int
	Kind     error
	Message  string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s: status %d: %s", e.Provider, e.Status, e.Message)
}

func (e *APIError) Unwrap() error { return e.Kind }

type Message struct {
	Role    string
	Content string
}

type Usage struct {
	InputTokens         int64
	OutputTokens        int64
	EstimatedCostMicros int64
}

type Request struct {
	Model          string
	Messages       []Message
	JSONSchema     []byte
	JSONSchemaName string
	Temperature    float64
	// TemperatureSet distinguishes an explicit zero from the provider default.
	// Nonzero Temperature remains explicit for existing callers.
	TemperatureSet  bool
	MaxOutputTokens int64
	ReasoningEffort string
}

type Response struct {
	Content           []byte
	Usage             Usage
	ProviderRequestID string
}

type ModelProvider interface {
	Name() string
	Generate(context.Context, Request) (Response, error)
}
