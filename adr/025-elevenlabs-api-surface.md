# ADR 025: Full ElevenLabs API surface

**Status:** Proposed
**Date:** 2026-12-11
**Design issue:** pridkett/simple-llm-proxy#201
**Implementation issues:** #202 (operations), #203 (text to speech), #204 (speech to text),
#205 (OpenAI-compatible audio), #206 (voice changer), #207 (voice design),
#208 (realtime WebSockets), #209 (realtime agents, declined below)

## Context

Issue #158 added an `elevenlabs` provider for two operations, sound effects
(`/v1/sound-generation`) and music (`/v1/music`). The provider picks the upstream
endpoint from the model ID prefix (`eleven_text_to_sound_*`, `music_*`), and
`ValidateAudio` rejects every other ElevenLabs model at config load. A text to
speech alias therefore stops the proxy from starting.

ElevenLabs now ships several model families, each with its own endpoint and
request shape. The figures below come from the published OpenAPI document
(`api.elevenlabs.io/openapi.json`) and the models page, checked on 2026-12-11:

| Family | Current model IDs | Upstream |
|---|---|---|
| Text to speech | `eleven_v4`, `eleven_v4_turbo`, `eleven_v3`, `eleven_v3_conversational`, `eleven_flash_v2_5`, `eleven_flash_v2`, `eleven_multilingual_v2` | `POST /v1/text-to-speech/{voice_id}` with `/stream`, `/with-timestamps` and `/stream/with-timestamps`. WebSocket `/v1/text-to-speech/{voice_id}/stream-input` |
| Speech to text | `scribe_v3`, `scribe_v2`, `scribe_v2_medical` (batch); `scribe_v3_live`, `scribe_v2_realtime` (realtime) | `POST /v1/speech-to-text` (multipart). WebSocket `/v1/speech-to-text/realtime` |
| Voice changer | `eleven_voice_changer_v2` | `POST /v1/voice-changer/{voice_id}` and `/stream`, multipart. The prompt's `/v1/speech-to-speech` path is gone from the current API |
| Voice design | `eleven_ttv_v3`, `eleven_multilingual_ttv_v2` | `POST /v1/text-to-voice/design` (JSON with base64 previews), then `POST /v1/text-to-voice` to save |
| Realtime agents | `eleven_realtime_v1_mini`, `eleven_realtime_v1_max` | `POST /v1/convai/realtime/client_secrets`. The WebSocket protocol is undocumented |
| Sound effects | `eleven_text_to_sound_v3` | `POST /v1/sound-generation` |
| Music | `music_v2_5`, `music_v2` | `POST /v1/music` |

Text limits vary by model, and `eleven_v4` is the largest at 100,000 characters per
request. Response headers such as `character-cost` and `request-id` are returned
in practice, but the API reference does not document them for text to speech.

## Decision

### 1. A deployment declares one operation

`model_list` entries gain an optional top-level `operation` field (next to
`audio_cost_per_second`). It is valid only for `elevenlabs/` models and takes one
of these values:

`sound_generation`, `music`, `text_to_speech`, `speech_to_text`,
`speech_to_text_realtime`, `voice_changer`, `voice_design`.

When `operation` is omitted, the proxy infers it from the model ID by family:

| Model ID shape | Inferred operation |
|---|---|
| `eleven_text_to_sound_*` | `sound_generation` |
| `music_*` | `music` |
| `scribe_*_live`, `scribe_*_realtime` | `speech_to_text_realtime` |
| other `scribe_*` | `speech_to_text` |
| `eleven_voice_changer_*`, `eleven_*sts_*` | `voice_changer` |
| `eleven_ttv_*`, `eleven_*_ttv_*` | `voice_design` |
| `eleven_realtime_*` | none: refused, see section 8 |
| any other `eleven_*` | `text_to_speech` |

An explicit field is more robust to new model names than prefix matching alone,
because a new family never needs a code change before it can be configured. The
inference keeps the deployed configuration, which has no `operation` field,
valid unchanged. It also keeps short configs like
`model: elevenlabs/scribe_v3` working.

Config load fails, naming the deployment, when an `operation` value is unknown,
when an operation is set on a non-ElevenLabs model, or when an ElevenLabs model
cannot be inferred and has no operation. There is no allowlist of model IDs, so
deprecated IDs (`eleven_turbo_v2_5`, `scribe_v1`, `music_v1`) still load and
ElevenLabs decides whether to serve them.

The router invariant stays as it is: one alias cannot mix ElevenLabs operations,
or ElevenLabs with another provider. Each native route only selects
deployments whose operation matches it.

### 2. Native routes mirror the upstream paths

| Proxy route | Operation | Request | Response |
|---|---|---|---|
| `POST /v1/sound-generation` | `sound_generation` | JSON (unchanged) | audio |
| `POST /v1/music` | `music` | JSON (unchanged) | audio |
| `POST /v1/text-to-speech/{voice_id}` and `/stream` | `text_to_speech` | JSON | audio |
| `POST /v1/text-to-speech/{voice_id}/with-timestamps` and `/stream/with-timestamps` | `text_to_speech` | JSON | JSON, or a stream of JSON chunks |
| `POST /v1/speech-to-text` | `speech_to_text` | multipart | JSON |
| `POST /v1/voice-changer/{voice_id}` and `/stream` | `voice_changer` | multipart | audio |
| `POST /v1/text-to-voice/design` | `voice_design` | JSON | JSON |
| `POST /v1/text-to-voice` | `voice_design` | JSON, **master key only** | JSON |
| `GET /v1/text-to-speech/{voice_id}/stream-input` | `text_to_speech` | WebSocket | WebSocket |
| `GET /v1/speech-to-text/realtime` | `speech_to_text_realtime` | WebSocket | WebSocket |

This follows the existing sound and music routes and the native Gemini approach
in [ADR 022](022-native-gemini.md). Shared conventions:

- **Model selection.** As on the existing routes, the client names a proxy alias in
  `model`: a JSON field, a multipart field, or, for WebSockets, a query
  parameter. The proxy sets `model_id` to the serving deployment's model.
  A client-supplied `model_id` is rejected, so a key can't reach a model outside its
  `allowed_models`.
- **`voice_id`** is an opaque path token matching `^[A-Za-z0-9]{1,64}$`. Anything
  else returns 400 before routing, so the value can't change the upstream path.
- **Field allowlists.** Each route accepts the fields in the current API reference
  and rejects anything else with 400. A new upstream field needs a one-line
  change; it is never forwarded silently. Fields that would make ElevenLabs act on
  the proxy's behalf are rejected:
  - `source_url` and `cloud_storage_url` (ElevenLabs fetches arbitrary URLs,
    including YouTube);
  - `webhook`, `webhook_id` and `webhook_metadata` (they deliver results outside
    the proxy and its accounting);
  - `use_speaker_library` (reads the account's stored speakers).
- **Query parameters.** `output_format` (`[a-z0-9_]{1,64}`, checked loosely
  because the enum grows) and `enable_logging` (`true` or `false`) are passed
  through where the upstream accepts them. The deprecated
  `optimize_streaming_latency` is rejected, as are any `token`, `authorization` or
  `single_use_token` parameters.
- **Size limits.** JSON bodies are capped at 64 KiB, except text to speech at
  512 KiB (100,000 characters of UTF-8 plus settings) and voice design at 8 MiB
  (it accepts `reference_audio_base64`). Multipart uploads are capped at 1 GiB per
  request.
- **Accounting ID.** Every route returns `X-LLM-Accounting-ID`, and binary
  responses also report the cost in the `X-Request-Cost` trailer.

### 3. Multipart uploads are streamed, never spooled

The container has 256 MiB of memory and a read-only root, with `/tmp` on tmpfs,
which is also memory. `ParseMultipartForm` would spool a large upload into that
tmpfs. The speech to text and voice changer routes instead read the client's
multipart stream part by part.

- Text fields must come before the file part. This is the order curl, requests,
  httpx and the ElevenLabs SDKs produce. Text fields share a 64 KiB budget, and
  the proxy reads them before routing so it can check the alias and the key.
- The proxy then opens a pipe to the selected upstream. It writes the allowlisted
  text fields and `model_id`, then copies the file part through a
  `MaxBytesReader`. Exactly one file part is required, and a field after the file
  aborts the upload with 400.
- The client body can be read only once, so the attempt uses
  `StopOnUpstreamError`. Its body is a plain reader without `GetBody`, so neither
  the router nor `net/http` can replay it. Failover is still possible before
  dispatch, for example when a deployment is cooling down or a pool budget is
  exhausted.

The OpenAI-compatible `/v1/audio/transcriptions` route (section 6) keeps that
route's existing 32 MiB `ParseMultipartForm` behaviour, which matches OpenAI's
own 25 MB limit.

### 4. Accounting and cost estimates

`accounting.AudioGenerationUsage` (JSON `audio_generation`) gains these optional
evidence fields:

- `operation`: the ElevenLabs operation;
- `input_characters`: Unicode code points of the text submitted for speech;
- `audio_duration_ms`: input audio length as reported by speech to text
  (`audio_duration_secs`), or as measured from realtime PCM chunks;
- `request_id`: the upstream `request-id` header, when present;
- `estimated_usd_per_character`.

`character_cost` and `song_id` keep their current meaning. `character_cost` is
now taken from any operation whose response has the header.

Prices are per deployment and are never built in:

- `audio_cost_per_second` (existing) applies to `sound_generation` and `music`
  (requested duration), and to `speech_to_text` and `speech_to_text_realtime`
  (measured input duration).
- `cost_per_character` (new) applies to `text_to_speech`. It multiplies
  `input_characters`, which the proxy counts itself and doesn't take from an
  undocumented header.
- Voice changer and voice design have no measurable billing basis in their
  responses. Their cost stays unknown, and the deployment rejects both rate
  fields.

Setting a rate on an operation it doesn't apply to fails config load. Without a
rate, cost is unknown and stays unknown, as in
[ADR 017](017-usage-cost-reporting.md). An estimate is recorded only after an
upstream success that carries the evidence it needs.

### 5. Upstream safety

The provider keeps refusing redirects and mapping 401 and 403 to the credential
error. Upstream error bodies never reach the client. It checks the response
content type against each operation:

- audio responses must be `audio/*` or `application/octet-stream`;
- JSON responses must be `application/json`;
- streamed timestamp responses may also be `application/x-ndjson` or
  `text/event-stream`.

The `xi-api-key` header is set only on the upstream request. The client's
`xi-api-key` and `Authorization` headers are never forwarded. A WebSocket
`xi-api-key` or `authorization` field in a client message is a policy violation
that closes the session.

### 6. OpenAI-compatible translation

`/v1/audio/speech` and `/v1/audio/transcriptions` serve ElevenLabs aliases as
well as OpenAI ones. The router's no-mixing rule makes an alias all-ElevenLabs or
all-OpenAI, so the handler picks the translation from the alias's deployments.

| OpenAI speech | ElevenLabs text to speech |
|---|---|
| `input` | `text` |
| `voice` | path `voice_id` (an ElevenLabs voice ID, not `alloy` and the like) |
| `response_format` `mp3`, `opus`, `pcm` | `output_format` `mp3_44100_128`, `opus_48000_128`, `pcm_24000` |
| `speed` (0.7–1.2) | `voice_settings.speed` |
| `instructions`, `stream_format`, formats `wav`, `aac`, `flac`, speed outside 0.7–1.2 | rejected with 400 |

| OpenAI transcription | ElevenLabs speech to text |
|---|---|
| `file` | `file` |
| `language` | `language_code` |
| `temperature` | `temperature` |
| `response_format` `json` (default), `text` | `{"text": ...}` or `text/plain` built from the response `text` |
| `prompt`, `stream`, `timestamp_granularities`, `include`, `chunking_strategy`, formats `verbose_json`, `srt`, `vtt`, `diarized_json` | rejected with 400 |

`/v1/audio/translations` stays OpenAI-only, because ElevenLabs has no
speech translation endpoint. Accounting and pricing match the native routes.
The mapping covers what OpenAI SDK clients use most and rejects the rest
explicitly rather than approximating it.

### 7. Voice design and saving voices

`POST /v1/text-to-voice/design` is proxied with its allowlist (including
`reference_audio_base64`). The proxy streams the response JSON, which holds the
base64 previews, to the client without parsing it. It is not sent to
`accounting.ObserveJSON`, the access log or a span.

`POST /v1/text-to-voice` saves a generated voice into the ElevenLabs account. That
changes the account's voice library, which all applications share, so it
requires the proxy master key and returns 403 to application keys and browser
sessions. Voice remixing, voice deletion and `/v1/text-to-voice/{id}/stream` are
outside this surface. Voice listing was too, until section 10 added it.

### 8. Realtime

**Speech to text and text to speech WebSockets** use a relay generalized from the
OpenAI Realtime relay (`media.Realtime`). They keep its controls: Origin check,
65-minute ceiling, 32 MiB frame limit, keys with a spend cap refused, and pools
with a spend cap refused. The client names its alias with `?model=`. The proxy
adds `model_id` and the credential header and forwards only allowlisted query
parameters (for example `audio_format`, `language_code`, `commit_strategy`,
`include_timestamps`, `inactivity_timeout`, `sync_alignment`, `auto_mode`,
`output_format`).

Accounting is measured in the relay:

- For speech to text, the relay adds up decoded `audio_base_64` bytes from
  `input_audio_chunk` messages and converts them to milliseconds using the
  negotiated `audio_format`.
- For text to speech, it counts the code points of `text` in client messages.

**Realtime agents** (`eleven_realtime_v1_mini`, `eleven_realtime_v1_max`) are
declined for now (#209, closed as won't-do). The model page calls them
"OpenAI-compatible", and `POST /v1/convai/realtime/client_secrets` takes an
OpenAI-style session config. The WebSocket endpoint, its event set and its auth
are not in the published API reference or AsyncAPI pages, though. They also sit
inside the ElevenAgents platform, where conversations, conversation groups and
tools are account resources. Fronting an undocumented protocol whose sessions
create account-side resources would break the proxy's rule that every route is
verifiable and owned by the calling key. `eleven_realtime_*` models are refused
at config load with an error that points at this ADR. Reconsider once
ElevenLabs documents the socket. The OpenAI relay's `session.update` handling
might then be reused directly.

### 9. Mocks, telemetry and capture

- **Mocks.** [ADR 023](023-response-mocks.md) recording does not apply to any
  ElevenLabs route. The mock middleware's allowlist already returns 400 for
  `X-SLP-Mock-Responses` on these paths, and that stays. Audio bodies, multipart
  uploads and WebSockets do not fit the canonical-JSON fingerprint, and replaying
  account-mutating calls would be wrong.
- **Telemetry.** Spans follow [ADR 021](021-genai-semconv-first-telemetry.md).
  `gen_ai.operation.name` is the operation name from section 1, and
  `gen_ai.request.model` is the alias. No vendor-specific duplicate attributes are
  added. Text, audio, transcripts and base64 previews are never attached to spans.
- **Capture.** The proxy never captures ElevenLabs content, even when message
  capture is enabled. Media routes pass no response to the capture hook. This
  keeps transcripts from `scribe_v2_medical`, which may contain PHI, out of OTel
  export. A test enforces it.

### 10. Listing voices (amended 2026-12-12, #234)

Text to speech and the voice changer take a `voice_id`, and a client holding only
an application key had no way to find one. `GET /v2/voices` mirrors ElevenLabs'
voice search:

- **Access.** The key must be allowed an alias whose operation is
  `text_to_speech` or `voice_changer`. The optional `model` query parameter names
  the alias whose account is searched. Without it, the proxy uses the account
  behind the key's permitted aliases, and returns 400 if they span several. An
  alias that itself spans accounts is searched through its first deployment.
- **Response.** The envelope is ElevenLabs' (`voices`, `has_more`,
  `next_page_token`, `total_count`), but each voice is reduced to the fields
  needed to choose one. ElevenLabs also returns samples, sharing settings and
  permissions, which describe the account and not the voice, so application keys
  don't see them.
- **Query.** Search parameters are allowlisted like every other route.
- **Accounting.** Listing costs no credits. Like `/v1/models`, it counts toward
  rate limits but writes no usage record and doesn't affect deployment health.

The public Voice Library (`/v1/shared-voices`) stays out of scope, as does adding
its voices to the account, which changes state all applications share.

## Consequences

- Existing sound and music configs load and behave as before. New families need
  either a model ID the inference table recognizes or an explicit `operation`.
- ElevenLabs SDK clients pointed at the proxy must send the proxy key as a bearer
  token and use `model` (a proxy alias) instead of `model_id`. Native requests
  are otherwise unchanged.
- Long generations and uploads are bounded by `general_settings.write_timeout`.
  The reference deployment's 10-minute value covers `eleven_v4` at its 100,000
  character limit and typical uploads, but large speech to text uploads over slow
  links may need more.
- Voice changer and voice design costs are unknown until ElevenLabs reports billing
  evidence in its responses.
- Realtime agents are not available through the proxy.

## References

- [ElevenLabs models](https://elevenlabs.io/docs/overview/models)
- [ElevenLabs OpenAPI document](https://api.elevenlabs.io/openapi.json)
- [ADR 017](017-usage-cost-reporting.md), [ADR 021](021-genai-semconv-first-telemetry.md),
  [ADR 022](022-native-gemini.md), [ADR 023](023-response-mocks.md)
