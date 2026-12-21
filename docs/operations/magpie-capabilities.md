# Magpie provider protocol and capability boundary

## What Magpie's upstream documentation says

Magpie documents a local gateway at `127.0.0.1:3425`. `GET /api/hello` returns its name and version. The documented API routes include OpenAI Chat Completions (`/v1/chat/completions`), OpenAI Responses (`/v1/responses`), Anthropic Messages (`/v1/messages`), Gemini `generateContent` / `streamGenerateContent`, and the model catalog (`/v1/models`). OpenAI clients use a base URL ending in `/v1`. See Magpie's [integration guide](https://github.com/yetone/magpie/blob/main/docs/integrating.md).

The integration guide says requests pass through when the source vendor speaks the requested API and are translated otherwise, including streaming, tool calls, images, and reasoning. It describes reasoning as using the API's native request field, including `reasoning.effort` for OpenAI Responses. The model catalog may report supported reasoning levels and `max_output_tokens` metadata. Magpie's [reference documentation](https://github.com/yetone/magpie/blob/main/docs/reference.md) also describes the local gateway as speaking OpenAI Responses and translating APIs.

These are upstream documentation claims. They establish that Responses and its documented reasoning field are intended protocol features; they are not evidence from a live gateway instance.

## What this adapter sends and accepts

The adapter defaults to `http://127.0.0.1:3425/v1` and sends `POST /v1/responses` with a bearer Gateway Key, the configured `provider/model` identifier, and an `input` message array. The shared OpenAI Responses implementation maps a non-empty reasoning effort to `reasoning: {"effort":"…"}`. The Magpie adapter now allows this documented field, and an in-process HTTP fixture checks the serialized request.

A fixture exercises the repository's request and response handling only. It does not start Magpie, validate a live gateway response, or prove that every upstream model/provider accepts the requested reasoning level.

The upstream documents inspected here do not specify request-side support for `text.format` / `json_schema`. The catalog's `max_output_tokens` value is model metadata; the docs inspected here do not establish how a request-side `max_output_tokens` limit is handled across the gateway's pass-through and translation paths. The adapter therefore rejects both nonblank JSON Schemas and explicit output-token limits before making an HTTP request, rather than silently assuming support. The errors are `*provider.UnsupportedCapabilityError` values and can be identified with `errors.Is(err, provider.ErrUnsupportedCapability)`; capabilities are `json_schema` and `max_output_tokens`.

Group proposal and red-team calls require versioned `execution_plan_v1` and `red_team_report_v1` JSON Schemas. Because Magpie schema support is not documented or live-verified, those schema-dependent group calls cannot currently use Magpie. DeepSeek and Anthropic also reject strict JSON Schema requests; DeepSeek JSON-object mode is not schema enforcement.

## Live-gateway verification status

The in-process fixtures use a fake HTTP transport and deliberately make no live-compatibility claim. An unauthenticated `GET http://127.0.0.1:3425/api/hello` probe during this review could not connect because nothing was listening on the default loopback port. No Gateway Key, user credential, paid service, or model-generation request was used. A real round trip remains unverified until a local Magpie gateway is available for an explicitly authorized test.
