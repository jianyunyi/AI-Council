# Council limits

- Each Workflow deliberation creates an independent mutex-protected budget in context. Engine stages share it; standalone stages create their own.
- Every Generate goes through the common budget entry, including invalid output, responses containing both error and Usage, and Judge repair. Negative/overflow usage fails closed.
- For a decoded 2xx response with no text, OpenAI Responses, OpenAI-compatible chat, Anthropic and DeepSeek return the request ID and reported usage alongside `ErrInvalidOutput`. The shared budget records that usage before returning the error.
- Exact limits allow the current response but prevent the next call. Overshoot prevents a plan. Calls already admitted may complete; limits are based on known usage rather than reserved cost.
- Unknown model prices can estimate zero; combine cost and Token caps. MeteredProvider preserves larger supplied cost and estimates known usage even on errors. Price arithmetic saturates instead of wrapping.
- Quorum 0 requires all proposals. Positive quorum counts successful proposal seats and preserves original aliases. Failed proposer seats are excluded from reviewers; zero independent peer reviews fails.
- `cmd/council-server/limits_config.go` validates COUNCIL_QUORUM, COUNCIL_MAX_INPUT_TOKENS, COUNCIL_MAX_OUTPUT_TOKENS and COUNCIL_MAX_COST_MICROS before opening the DB. Both environment and account factories receive the same limits.
- Web decorative controls are not effective policy; MaxRounds does not implement iteration. One Provider without an independent reviewer cannot produce a reviewed plan.
