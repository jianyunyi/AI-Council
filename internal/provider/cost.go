package provider

import (
	"math"
	"math/bits"
)

type Price struct {
	InputPerMillionMicros  int64
	OutputPerMillionMicros int64
}

var PriceTable = map[string]Price{"gpt-4o": {InputPerMillionMicros: 5000000, OutputPerMillionMicros: 15000000}, "claude-3-5-sonnet": {InputPerMillionMicros: 3000000, OutputPerMillionMicros: 15000000}, "deepseek-chat": {InputPerMillionMicros: 140000, OutputPerMillionMicros: 280000}}

func EstimateCost(model string, usage Usage) int64 {
	p, ok := PriceTable[model]
	if !ok {
		return 0
	}
	cost := func(tokens, price int64) int64 {
		if tokens < 0 || price < 0 {
			return math.MaxInt64
		}
		hi, lo := bits.Mul64(uint64(tokens), uint64(price))
		if hi >= 1000000 {
			return math.MaxInt64
		}
		value, _ := bits.Div64(hi, lo, 1000000)
		if value > math.MaxInt64 {
			return math.MaxInt64
		}
		return int64(value)
	}
	input, output := cost(usage.InputTokens, p.InputPerMillionMicros), cost(usage.OutputTokens, p.OutputPerMillionMicros)
	if output > math.MaxInt64-input {
		return math.MaxInt64
	}
	return input + output
}
