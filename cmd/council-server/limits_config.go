package main

import (
	"fmt"
	"strconv"
	"time"

	councilengine "github.com/aicouncil/aicouncil/internal/council"
)

func councilLimitsFromEnv(getenv func(string) string) (councilengine.Limits, error) {
	limits := councilengine.Limits{Timeout: 2 * time.Minute}
	for _, field := range []struct {
		key    string
		target *int64
	}{
		{"COUNCIL_MAX_INPUT_TOKENS", &limits.MaxInputTokens},
		{"COUNCIL_MAX_OUTPUT_TOKENS", &limits.MaxOutputTokens},
		{"COUNCIL_MAX_COST_MICROS", &limits.MaxCostMicros},
	} {
		value := getenv(field.key)
		if value == "" {
			continue
		}
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil || parsed < 0 {
			return councilengine.Limits{}, fmt.Errorf("%s must be a nonnegative 64-bit integer", field.key)
		}
		*field.target = parsed
	}
	if value := getenv("COUNCIL_QUORUM"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 0 {
			return councilengine.Limits{}, fmt.Errorf("COUNCIL_QUORUM must be a nonnegative integer")
		}
		limits.Quorum = parsed
	}
	return limits, nil
}
