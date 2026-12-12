# ADR 026: Meter OpenAI text to speech and speech to text

**Status:** Proposed
**Date:** 2026-12-11
**Design issue:** pridkett/simple-llm-proxy#220
**Implementation issues:** #221 (speech), #222 (transcription and translation)

## Context

The proxy already forwards OpenAI's audio endpoints, `/v1/audio/speech`,
`/v1/audio/transcriptions` and `/v1/audio/translations`, as native passthrough
routes (`handler.Media.HTTP`). Routing, failover, key model restrictions and
upload spooling all work, and the routes have tests.

None of these calls has a cost. `Media.route` calls `accounting.SkipEstimate`
for every OpenAI media attempt, because the cost map only prices tokens. The
rate fields added for ElevenLabs in [ADR 025](025-elevenlabs-api-surface.md),
`cost_per_character` and `audio_cost_per_second`, fail config load on any
non-ElevenLabs model. So `tts-1` and `whisper-1` traffic is recorded with an
unknown cost, and budgets and spend reports never see it.

OpenAI bills its audio models in three ways:

| Models | Billing basis | What the proxy can observe |
|---|---|---|
| `tts-1`, `tts-1-hd` | input characters | the request's `input` string |
| `whisper-1` | seconds of input audio | `usage: {"type":"duration","seconds":N}` in `json` responses; top-level `duration` in `verbose_json` |
| `gpt-4o-mini-tts`, `gpt-4o-transcribe`, `gpt-4o-mini-transcribe` | text and audio tokens, with separate audio-token rates | `usage` tokens, only in JSON or SSE responses |

## Decision

### 1. Rates are per deployment, as in ADR 025

`cost_per_character` and `audio_cost_per_second` become valid on `openai/`
deployments. They are never built in and never read from the cost map. LiteLLM's
map lists some audio rates, but `costmap.ModelSpec` carries only token rates, and
audio-token rates differ from text-token rates for the same model.

A deployment serves one model, and an OpenAI audio model is either speech or
transcription, so one deployment may not set both rates. The fields keep the
existing finite and nonnegative checks. `operation` stays ElevenLabs-only: for
OpenAI, the request path picks the endpoint.

### 2. Speech is priced by input characters

For `/v1/audio/speech`, the proxy counts the Unicode code points of the
request's `input` string, as it does for ElevenLabs. After an upstream success it
records `audio_generation` evidence (`operation: "speech"`, `input_characters`).
When the serving deployment sets `cost_per_character`, it also records
`estimated_usd_per_character`. The estimate is
`input_characters × cost_per_character`.

The count is known before any audio is sent, so streamed audio and
`stream_format: "sse"` responses are priced the same way.

### 3. Transcription and translation are priced by billed duration

For `/v1/audio/transcriptions` and `/v1/audio/translations`, the proxy records
`audio_generation` evidence (`operation: "transcription"` or `"translation"`)
after an upstream success. When the deployment sets `audio_cost_per_second`, it
also records `estimated_usd_per_second`.

The duration comes from the upstream JSON response, read within the existing
8 MiB inspection limit:

1. `usage.seconds` when `usage.type` is `"duration"`;
2. otherwise the top-level `duration` number, from `verbose_json`.

The proxy keeps `audio_duration_ms`, and the estimate is
`audio_duration_ms / 1000 × audio_cost_per_second`. It never decodes the
uploaded audio to measure it. If the response carries no duration (`text`,
`srt`, `vtt`, SSE streams, token-only usage), the cost stays unknown, as in
[ADR 017](017-usage-cost-reporting.md).

### 4. Token-billed audio models are approximated or unknown

Exact token pricing for `gpt-4o-mini-tts` and `gpt-4o-*-transcribe` would need
audio-token rates in the cost model, and is out of scope. Operators can set
`cost_per_character` (speech) or `audio_cost_per_second` (transcription) to
OpenAI's published per-minute estimates. Without a rate, upstream token usage is
still kept as native usage evidence.

### 5. ElevenLabs aliases are unchanged

OpenAI-shaped requests to ElevenLabs aliases keep going through the ADR 025
bridge and its pricing.

## Consequences

- Speech and `whisper-1` spend counts toward key and pool budgets once an
  operator sets a rate. Configs that set no rate behave exactly as before.
- Configs that set a rate on an OpenAI chat model now load, but the rate has no
  effect there, because chat routes never record audio evidence.
- Transcripts in `text`, `srt` or `vtt` format have no billable evidence. Clients
  that need metered transcription should ask for `json` or `verbose_json`.
- Token-billed audio models are estimated, not reconciled. A later ADR can add
  audio-token rates to the cost model.

## References

- [ADR 017](017-usage-cost-reporting.md), usage and cost reporting
- [ADR 025](025-elevenlabs-api-surface.md), ElevenLabs API surface and audio evidence
- OpenAI API reference: Audio (`createSpeech`, `createTranscription`, `createTranslation`)
