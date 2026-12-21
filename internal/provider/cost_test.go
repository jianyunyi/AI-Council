package provider

import (
	"github.com/stretchr/testify/require"
	"math"
	"testing"
)

func TestEstimateCostUsesModelPriceTable(t *testing.T) {
	require.Equal(t, int64(25), EstimateCost("gpt-4o", Usage{InputTokens: 2, OutputTokens: 1}))
	require.Zero(t, EstimateCost("unknown", Usage{InputTokens: 100}))
}

func TestEstimateCostSaturatesInsteadOfWrapping(t *testing.T) {
	require.Equal(t, int64(math.MaxInt64), EstimateCost("gpt-4o", Usage{InputTokens: math.MaxInt64}))
	require.Equal(t, int64(math.MaxInt64), EstimateCost("gpt-4o", Usage{InputTokens: math.MaxInt64 / 8, OutputTokens: math.MaxInt64 / 8}))
}
