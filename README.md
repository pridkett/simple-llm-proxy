# Simple LLM Proxy

[Project site and quickstart](https://pridkett.github.io/simple-llm-proxy/)

A lightweight, self-hosted LLM gateway for homelabbers, developers, and
hobbyists. Run it at home to store upstream provider credentials once and issue
each app its own proxy key. Run it on your laptop to see which model providers
your agents call, track tokens and cost, and switch deployments behind a stable
model alias.

The Go service supports OpenAI-compatible chat completions and
Anthropic-compatible Messages, with routing to providers including OpenAI,
OpenRouter, Anthropic, and Ollama. SQLite can store usage logs locally. Every
proxy feature is available without a paid tier. Hosted providers still bill
for model usage.

For the LiteLLM replacement checklist, tested behavior, limitations, and staged OpenWebUI cutover, see [the pilot guide](deploy/openwebui-pilot/README.md).

Per-request usage and cost provenance, upstream reports, streaming accounting, and
client examples are documented in [Request accounting](docs/accounting.md).

## Features

- **OpenAI-compatible API** - Chat completions, streamed tools, and embeddings
- **Audio and images** - OpenAI and Gemini image generation and editing, OpenAI speech, transcription and Realtime, plus ElevenLabs text to speech, speech to text, sound effects, music, and voice tools, with per-deployment audio pricing
- **Multi-provider support** - Route requests to OpenAI, OpenRouter, Anthropic, and Ollama
- **Automatic message translation** - Converts OpenAI format to Anthropic format transparently
- **Streaming support** - Full SSE streaming for both providers
- **Load balancing** - Simple shuffle or round-robin routing strategies
- **Failover & retries** - Automatic retry with cooldown for failed deployments
- **LiteLLM-compatible config** - Uses familiar `model_list` YAML format with `os.environ/` expansion
- **Usage & Cost** - Calls, tokens, dollar spend, time-series reporting, and request drill-down; see [the reporting guide](docs/usage-reporting.md).
- **Usage logging** - SQLite-based request tracking
- **App keys** - Per-app keys with model restrictions, revocation, and usage attribution; OIDC protects administration
- **Decision models** - Decisions and System One APIs for OpenAI, Gemini, Ollama, Jev, Granite Switch, Clef, and compatible Laya/Ollaya servers, with multimodal input, explicit key permissions, cost tracking, and log filters. See [the decision model guide](docs/decision-models.md).
- **MCP gateway** - Proxy registered HTTPS MCP servers or run selected offline stdio tools in isolated containers with per-caller admission. See the [MCP gateway guide](docs/mcp.md).
- **Management MCP server** - Query usage and cost, look up teams and applications, and create app keys from an MCP client. See the [management MCP guide](docs/management-mcp.md).
- **OpenAPI specification** - Dynamic OpenAPI 3.0 spec available at `/openapi.json`

## Installation

### From Source

```bash
git clone https://github.com/pridkett/simple-llm-proxy.git
cd simple-llm-proxy
just build
```

### Dependencies

- Go 1.25.4+
- No CGO required (uses pure Go SQLite)

## Quick Start

1. **Create a config file:**

```bash
cp config.yaml.example config.yaml
```

2. **Set environment variables:**

```bash
export PROXY_MASTER_KEY=your-secret-key
export OPENAI_API_KEY=sk-...
export ANTHROPIC_API_KEY=sk-ant-...
```

3. **Run the proxy:**

```bash
just run
# or
./bin/proxy -config config.yaml
```

4. **Test it:**

```bash
# Health check
curl http://localhost:8080/health

# List models
curl -H "Authorization: Bearer your-secret-key" http://localhost:8080/v1/models

# Chat completion
curl -X POST http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer your-secret-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4",
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

### Local UI without OIDC

For development on your machine, add this block to your proxy config and leave
`oidc_settings.issuer_url` unset:

```yaml
local_admin:
  enabled: true
  name: Local Admin  # Optional display name
```

Run `go run ./cmd/proxy -config config.local.yaml` with the path to your config.
Build the frontend with `cd frontend && npm ci && npm run build` and open
`http://127.0.0.1:8080`. For live frontend development, run `npm run dev` in
`frontend` and open `http://localhost:5173`. Vite expects the backend on port 8080.
The UI opens as the local administrator without a sign-in prompt. The profile
is supplied by the server for local requests and has no database account.

The setting defaults to off. To disable it, remove the block or set
`enabled: false` and restart the proxy. While enabled, the proxy listens only
on `127.0.0.1`. Anyone who can access that local listener can administer the
proxy, including through the management MCP endpoint at
`http://127.0.0.1:8080/api/v1/mcp`. Keep both servers on your machine and avoid
exposing them through a reverse proxy or tunnel. Calls to `/v1/*` still require
the master key or an app key. Personal upstream MCP access requires OIDC.

## Configuration

The proxy uses a subset of LiteLLM’s YAML configuration format. Configure explicit client-facing model aliases; this does not import every LiteLLM feature or wildcard route:

```yaml
model_list:
  # OpenAI models
  - model_name: gpt-4                    # User-facing name
    litellm_params:
      model: openai/gpt-4                # provider/model format
      api_key: os.environ/OPENAI_API_KEY # Env var expansion
    rpm: 100                             # Optional rate limit

  # Anthropic models
  - model_name: claude-3-sonnet
    litellm_params:
      model: anthropic/claude-3-5-sonnet-20240620
      api_key: os.environ/ANTHROPIC_API_KEY
    rpm: 50

router_settings:
  routing_strategy: simple-shuffle       # or "round-robin"
  num_retries: 2
  allowed_fails: 3
  cooldown_time: 30s

general_settings:
  master_key: os.environ/PROXY_MASTER_KEY
  database_url: ./proxy.db               # SQLite path, or a PostgreSQL URL
  port: 8080
```

Set `general_settings.write_timeout` to a positive duration such as `5m` if
model loading or generation needs more time. It defaults to `2m` and applies
server-wide from the end of request headers through the last response write,
including streamed responses. Restart the proxy after changing it. Clients and
reverse proxies can enforce shorter deadlines of their own.

### Upstream request headers

Set `litellm_params.extra_headers` on a model entry to send headers such as
`User-Agent` to an upstream gateway. Anthropic and Gemini apply these headers to
both streaming and non-streaming requests. Their provider-set headers take
precedence, including `Content-Type`, Anthropic's `x-api-key` and
`anthropic-version`, and Gemini's `x-goog-api-key`.

### Environment Variable Expansion

Use `os.environ/VAR_NAME` syntax to reference environment variables:

```yaml
api_key: os.environ/OPENAI_API_KEY
master_key: os.environ/PROXY_MASTER_KEY
```

### PostgreSQL storage

SQLite remains the default. To use PostgreSQL 17 or newer, create a dedicated
database owned by the proxy's database role and configure:

```yaml
general_settings:
  database_url: os.environ/PROXY_DATABASE_URL
```

Set `PROXY_DATABASE_URL` in the proxy process's environment, for example
`postgresql://proxy:URL_ENCODED_PASSWORD@postgres.home:5432/llm_proxy?sslmode=verify-full`.
Configure a trusted CA with `sslrootcert` when required. Both `postgres://` and
`postgresql://` are accepted. The role needs schema creation/migration permissions;
tables and indexes are created automatically at startup. Connection and migration
failures stop startup. Storage changes require a restart.

PostgreSQL stores the same data as SQLite, including login sessions, usage logs,
configured body snippets, and background Responses jobs. It uses a pool of up
to 10 connections per process, with 5 idle connections and a 30-minute connection
lifetime. Keep this within the database's connection budget. For an encrypted
home-network connection, prefer `sslmode=verify-full`; `sslmode=disable` is an
explicit option for trusted development networks. Keep database credentials in
your environment/secret manager and include them in container environment
configuration if using Docker.

**Switching backends does not copy data.** Back up the SQLite database and stop
the proxy before changing the URL. PostgreSQL starts empty: sign in again and
recreate teams, applications, and API keys. If you need existing identities,
keys, history, or pending jobs, keep SQLite until you have a separately verified
data-import process. No automatic importer is provided. Verify login, key
creation, a request log, and spend after cutover. To roll back, stop the proxy,
restore the SQLite URL, and restart; PostgreSQL-only writes will not be copied
back. Operate and test PostgreSQL backups/restores separately from proxy backups.

PostgreSQL allows concurrent database operations and independent database
management. It does **not** yet make running multiple proxy replicas safe:
budgets, rate limits, caches, and worker coordination still have process-local
state. Full request/response archival is also separate from existing bounded
snippets. See [ADR 014](adr/014-postgresql-storage.md) for the design and limits.

To run integration tests against a dedicated PostgreSQL test database:

```sh
TEST_POSTGRES_URL='postgresql://proxy_test:password@localhost:5432/proxy_test?sslmode=disable' go test -race ./...
```

Tests create and remove isolated schemas within that database. CI runs them
against PostgreSQL 17; local runs skip PostgreSQL integration tests when the
variable is unset.

### OpenTelemetry traces

Tracing is disabled by default. To export HTTP and LLM operation spans to an
OTLP collector, add:

```yaml
otel_settings:
  enabled: true
  service_name: simple-llm-proxy
  sampling_ratio: 1.0                 # 0.0–1.0; parent-based sampling
  exporter:
    protocol: http                    # http or grpc
    endpoint: https://collector.example.com:4318
    headers:
      Authorization: os.environ/OTEL_AUTH_HEADER
```

For OTLP/HTTP, a bare host endpoint sends to `/v1/traces`; an endpoint with a
path uses that path as-is. OTLP/gRPC endpoints use a host URL without a path.
For a local plaintext collector, use an `http://` endpoint and set
`insecure: true`. Header values support `os.environ/VAR_NAME` expansion.
Only model calls are traced: `/v1/chat/completions`, `/v1/messages`,
`/v1/responses`, `/v1/embeddings`, the decision routes, and their `/admin`
mirrors. Health checks, model listings, the admin UI, and other routes create
no spans.
The child LLM span covers retries and records failed attempts as events.
Spans follow the [OpenTelemetry GenAI semantic conventions](https://github.com/open-telemetry/semantic-conventions-genai)
(`gen_ai.*`), which Langfuse and other GenAI-aware backends read directly.
The exporter sends metadata by default. For requests authenticated with an
application key, both spans include `llmproxy.team`, `llmproxy.team_id`,
`llmproxy.application`, `llmproxy.application_id`, `llmproxy.api_key_name`, and
`llmproxy.api_key_id`. Filter by `llmproxy.api_key_id` to distinguish keys with
the same name. It is the numeric ID in the proxy's key detail URL, exported as
text, and is unique within the proxy database. Use `application_id` to
distinguish same-named applications across teams. Authentication headers, key
prefixes, and stored key hashes are excluded from attribution.

Set `otel_settings.langfuse_compat: true` (restart required) when exporting to
Langfuse to add the Langfuse-only extras that have no GenAI equivalent: the same
key metadata as filterable `langfuse.trace.metadata.{team,application,api_key}_{name,id}`,
and the captured input and output copied onto the HTTP span as
`langfuse.observation.input`/`output`, which Langfuse v4 shows as trace-level
input and output. Without it, Langfuse still shows content on each generation.

When a model request includes a valid session ID, its HTTP and model spans
share `gen_ai.conversation.id`, which Langfuse uses as the session ID. For application keys,
the exported value is `app:<application_id>:<sha256 of the UTF-8 session ID>`
using lowercase hex. Keys for the same application share the namespace.
Send `X-User-ID` to attribute a model request to the calling application's
end user. The trimmed value is exported unchanged as `user.id` on the HTTP
and model spans. Values longer than 256 bytes or
containing control characters are ignored. The same value is stored with the
request log, shown as "User ID" under Attribution on the Logs page, and
filterable there or through `GET /admin/logs?client_user_id=<id>` (exact match,
works with tracing disabled). Any key holder can set it, so treat it as
attribution, not identity. For OpenWebUI, add `"X-User-ID": "{{USER_ID}}"`
next to `"X-Session-ID": "{{CHAT_ID}}"` in the connection headers.
Use `llmproxy.request_id` to join traces to proxy logs.

#### Capture test messages

Add `message_capture` under `otel_settings` to capture content for specific
application IDs. The empty allowlist is the default. Authenticate with a key
from one of the listed applications.

```yaml
otel_settings:
  enabled: true
  sampling_ratio: 1.0
  exporter:
    protocol: http
    endpoint: https://your-langfuse-host/api/public/otel/v1/traces
    headers:
      Authorization: os.environ/OTEL_AUTH_HEADER
  langfuse_compat: true
  message_capture:
    application_ids: [42]
    decision_application_ids: [57]
    max_bytes: 1048576
```

For Langfuse, use a Basic authorization header built from the project public
and secret keys. Chat Completions, Anthropic Messages, and Responses creation
capture structured inputs and outputs on recording model spans as
`gen_ai.input.messages`, `gen_ai.system_instructions`, and
`gen_ai.output.messages`.
Streams are assembled into messages with tool call IDs, arguments, and results.
Background Responses creation captures the response available at submission.
Decisions and System One capture questions, input or state, and returned answers
as `langfuse.observation.input` and `output`, since they are not chat messages
and have no GenAI equivalent. `application_ids` covers all supported
capture routes. Add IDs to `decision_application_ids` to opt those applications
in for Decisions and System One only. Both lists use the same byte limit and
decision capture omits media payloads.

`max_bytes` bounds the serialized capture per direction, with a default of
1 MiB and an allowed range of 1 KiB–4 MiB. Each field is capped at a quarter of
that budget to leave room for later messages. A model span carries up to about
twice `max_bytes` (input and output). With `langfuse_compat`, the HTTP span
carries another copy. Size the trace backend's span and request limits to match. The `llmproxy.capture.*_truncated` and
`llmproxy.capture.output_partial` attributes flag clipped data or interrupted
output. Message capture removes binary and reasoning content. Capture masks
recognized credential patterns and fields. Free text can still contain source code or
unrecognized secrets. Enable capture on dedicated test applications and send
it only to a destination approved for that data. Reloading with both allowlists
empty stops new content capture.

#### Join a harness trace

For a test harness or local relay that connects directly to the proxy, add its
socket peer CIDRs to `otel_settings` and restart the proxy. The list is empty
by default.

```yaml
otel_settings:
  trusted_traceparent_cidrs: ["127.0.0.1/32", "::1/128"]
```

Start an `agent.run` span in the harness, inject its W3C `traceparent` on
each LLM request, and export the harness span to the same destination as the
proxy spans. The proxy starts each HTTP span under the supplied parent and
applies its existing parent-based sampling. For session filtering, also tag
the harness span with the same exported `gen_ai.conversation.id` described
above and send the original `X-Session-ID` on each request.

Trust applies to the immediate connection, using the socket IP. A trusted
reverse proxy or relay should remove externally supplied trace headers and
inject only the harness context it intends to forward.

### Multiple Deployments

You can configure multiple deployments for the same model name for load balancing:

```yaml
model_list:
  - model_name: gpt-4
    litellm_params:
      model: openai/gpt-4
      api_key: os.environ/OPENAI_API_KEY_1

  - model_name: gpt-4
    litellm_params:
      model: openai/gpt-4
      api_key: os.environ/OPENAI_API_KEY_2
```

## API Endpoints

| Method | Path | Description |
|--------|------|-------------|
| GET | `/health` | Health check (no auth required) |
| GET | `/openapi.json` | OpenAPI 3.0 specification (no auth required) |
| GET | `/v1/models` | List available models |
| POST | `/v1/chat/completions` | Chat completions (streaming supported) |
| POST | `/v1/messages` | Anthropic-compatible Messages to any configured chat model (streaming supported) |
| POST | `/v1/embeddings` | Generate embeddings (compatible providers) |
| POST | `/v1/responses` | OpenAI Responses to any configured chat model (streaming supported); background jobs and built-in tools on OpenAI deployments |
| POST | `/v1/images/generations`, `/v1/images/edits` | OpenAI and Gemini image generation and editing |
| POST | `/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/audio/translations` | OpenAI speech, file transcription, and file translation |
| POST | `/v1/sound-generation`, `/v1/music` | ElevenLabs sound effect and music file generation |
| POST | `/v1/text-to-speech/{voice_id}` (+ `/stream`, `/with-timestamps`, `/stream/with-timestamps`) | ElevenLabs text to speech |
| POST | `/v1/speech-to-text` | ElevenLabs batch transcription (streamed multipart upload) |
| POST | `/v1/voice-changer/{voice_id}` (+ `/stream`) | ElevenLabs voice changer (streamed multipart upload) |
| POST | `/v1/text-to-voice/design`, `/v1/text-to-voice` | ElevenLabs voice design previews; saving a voice requires the master key |
| GET | `/v2/voices` | Search the ElevenLabs voices a key can use |
| GET | `/v1/realtime`, `/v1/realtime/translations` | OpenAI Realtime WebSocket upgrade |
| GET | `/v1/speech-to-text/realtime`, `/v1/text-to-speech/{voice_id}/stream-input` | ElevenLabs realtime transcription and text-input speech WebSockets |
| POST | `/v1/realtime/calls`, `/v1/realtime/client_secrets` | OpenAI WebRTC setup for the proxy master key |

### Authentication

All `/v1/*` endpoints accept authentication via bearer token. `/v1/messages` also accepts proxy keys in `x-api-key` for Anthropic SDK compatibility. An explicit `Authorization` header takes precedence:

```bash
curl -H "Authorization: Bearer your-app-key" http://localhost:8080/v1/models
```

### Gemini images with the OpenAI SDK

To use Nano Banana Pro, add a dedicated alias to `model_list` and set
`GEMINI_API_KEY` on the proxy. Give the caller's proxy key access to the alias.
If an alias also has an OpenAI media deployment, the Images endpoints keep
using the existing OpenAI route.

```yaml
- model_name: nano-banana-pro
  litellm_params:
    model: gemini/gemini-3-pro-image
    api_key: os.environ/GEMINI_API_KEY
```

Keep your existing OpenAI client's proxy base URL and proxy key. Both
`images.generate` and `images.edit` return a single image in `data[0].b64_json`.
The proxy uses Gemini's native [generateContent API](https://ai.google.dev/api/generate-content).

```python
import base64
from pathlib import Path

result = client.images.generate(
    model="nano-banana-pro",
    prompt="A watercolor of Pittsburgh's three rivers at sunrise",
    size="1024x1024",
)
path = Path(f"rivers.{result.output_format}")
path.write_bytes(base64.b64decode(result.data[0].b64_json))

with path.open("rb") as source:
    edited = client.images.edit(
        model="nano-banana-pro",
        image=source,
        prompt="Keep the composition and change the season to winter",
        extra_body={"aspect_ratio": "16:9", "image_size": "2K"},
    )
Path(f"winter.{edited.output_format}").write_bytes(
    base64.b64decode(edited.data[0].b64_json)
)
```

- Supply a prompt and optionally `n=1`, `response_format="b64_json"`, and
  `size`. Omit `size` or use `auto` for Gemini defaults. Square sizes of
  1024, 2048 and 4096 pixels select 1K, 2K and 4K. The OpenAI landscape
  and portrait sizes `1536x1024` and `1024x1536` select 1K at 3:2 and 2:3.
  [Gemini's pixel dimensions](https://ai.google.dev/gemini-api/docs/image-generation)
  depend on the model and can differ from the requested size.
- For more control, use `aspect_ratio` and/or `image_size` (1K, 2K, 4K)
  in place of an explicit size. The original Gemini 2.5 Flash Image supports
  only 1K. On supported models, `google_search=true` enables grounding.
  The response includes `grounding_metadata` when available. Follow
  [Google's grounding display requirements](https://ai.google.dev/gemini-api/docs/google-search).
- Edits accept up to 14 PNG, JPEG or WebP references totaling 14 MiB.
  Upload multipart `image` or `image[]` files, or send JSON
  `"images":[{"image_url":"data:image/png;base64,..."}]`.
  Remote URLs, file IDs, masks, streaming, forced output formats and
  non-default quality, moderation or background options return HTTP 400.
- Accounting retains native Gemini usage. Image output uses the cost map's
  `output_cost_per_image_token` rate. Thinking uses `output_cost_per_token`.
  Without sufficient usage or rates, or with Google Search enabled, local
  cost is unknown. The usual upstream cost policy still applies.

### OpenAI images, audio, and Realtime

Configure native OpenAI aliases in `model_list` with an OpenAI API key. The
[example config](config.yaml.example) includes media and Realtime aliases. Use
the alias in `model` for Images, Audio, and Chat Completions. Dedicated image
edits and file transcription accept multipart uploads. Speech can return binary
audio, and upstream SSE is forwarded as it arrives.

OpenAI audio has no token price in the cost map, so set a rate on the
deployment to meter it ([ADR 026](adr/026-openai-audio-metering.md)).
`cost_per_character` prices `/v1/audio/speech` by the Unicode code points in
`input`. `audio_cost_per_second` prices `/v1/audio/transcriptions` and
`/v1/audio/translations` by the duration OpenAI reports: `usage.seconds` in
`json` responses, or `duration` in `verbose_json`. A deployment sets one of the
two. Transcripts requested as `text`, `srt` or `vtt`, streamed transcripts, and
token-only usage carry no duration, so their cost stays unknown. Token-billed
models such as `gpt-4o-mini-tts` and `gpt-4o-transcribe` can use these rates as
an approximation of OpenAI's per-minute estimates.

```yaml
- model_name: tts
  cost_per_character: 0.000015    # tts-1: $15 per million characters
  litellm_params: {model: openai/tts-1, api_key: os.environ/OPENAI_API_KEY}
- model_name: whisper
  audio_cost_per_second: 0.0001   # whisper-1: $0.006 per minute
  litellm_params: {model: openai/whisper-1, api_key: os.environ/OPENAI_API_KEY}
```

Check current prices on OpenAI's pricing page; the proxy never builds them in.
JSON transcripts send their estimate in the `X-Request-Cost` trailer, because
the duration is known only after the body is read.

For the Responses image tool, use a supported OpenAI chat model alias as the
top-level `model`. Set the tool's model to its OpenAI ID, for example
`"tools":[{"type":"image_generation","model":"gpt-image-2.6-sunburst"}]`.

Open a WebSocket with a proxy bearer key and `?model=<alias>`. Use
`/v1/realtime?intent=transcription&model=<alias>` for live transcription and
`/v1/realtime/translations?model=<alias>` for live translation. The proxy uses
the selected deployment for the lifetime of the socket. WebRTC setup uses the
master key from a trusted backend. Set `session.model` to the alias in the
JSON client-secret request or the multipart call request, where `sdp` holds
the offer. The media flows directly between the peer and OpenAI.

Realtime sessions require a key and pool without spend caps. WebSocket
admission counts once against request limits, and reported token totals are
recorded when the socket closes. Use `X-LLM-Accounting-ID` to retrieve
accounting after native media requests. The proxy records cost as unknown
when neither upstream cost nor applicable local rates are available.

### ElevenLabs audio

Each ElevenLabs deployment serves one operation: `sound_generation`, `music`,
`text_to_speech`, `speech_to_text`, `speech_to_text_realtime`, `voice_changer`,
or `voice_design`. The proxy infers it from known model families, such as
`eleven_text_to_sound_*`, `music_*`, `scribe_*` and `eleven_v4`. For a model it
doesn't recognize, set `operation` on the `model_list` entry. An alias can't mix
operations. Realtime agent models (`eleven_realtime_*`) aren't supported; see
[ADR 025](adr/025-elevenlabs-api-surface.md).

Enable the ElevenLabs deployments in [the example config](config.yaml.example)
and set `ELEVENLABS_API_KEY` in the proxy's environment. Issue each agent run
an expiring app key with `allowed_models` set to the sound or music aliases it
needs. Use the proxy app key as the bearer token.

```sh
curl --fail-with-body -D sfx.headers -o rain.mp3 \
  -H "Authorization: Bearer $APP_KEY" -H 'Content-Type: application/json' \
  "$PROXY_URL/v1/sound-generation?output_format=mp3_44100_128" \
  -d '{"model":"game-sfx","text":"soft rain on a tent","duration_seconds":5,"loop":true}'

curl --fail-with-body -D music.headers -o forest.mp3 \
  -H "Authorization: Bearer $APP_KEY" -H 'Content-Type: application/json' \
  "$PROXY_URL/v1/music?output_format=mp3_44100_128" \
  -d '{"model":"game-music","prompt":"quiet forest exploration music","music_length_ms":20000,"force_instrumental":true}'
```

Sound effects require `text` and `duration_seconds` from 0.5 to 30. The proxy
rounds sound duration to the nearest millisecond. The optional fields are `loop`
and `prompt_influence`. Music requires `prompt` and an integer `music_length_ms`
from 3,000 to 600,000, subject to the selected model and account limits.
`force_instrumental` is optional. The proxy sets `model_id` from the alias and
accepts `output_format` as a query parameter. Long generations may require
raising `general_settings.write_timeout`.

Read the final record using the response's `X-LLM-Accounting-ID`. Each attempt
records the requested duration and, when available, the sound effect's
`character-cost` or the music generation's `song-id`. Set a deployment's optional
`audio_cost_per_second` to estimate USD from the requested duration. Without a
rate, the dollar cost is unknown and does not count toward a spend cap.
Configured estimates count toward existing spend caps after completion, so
use request limits and an upstream credit quota to bound usage independently.
See [accounting details](docs/accounting.md).

#### Pricing by credits

ElevenLabs bills in credits and reports the credits each call consumed in its
`character-cost` response header. Set `cost_per_credit` on any ElevenLabs
deployment to price those credits ([ADR 027](adr/027-elevenlabs-credit-pricing.md)).
Work the rate out from your plan: the plan price divided by its monthly
credits, or your overage rate.

```yaml
- model_name: narrator
  cost_per_credit: 0.00022       # e.g. $22 / 100,000 credits
  cost_per_character: 0.00022    # optional fallback when no credits are reported
  litellm_params: {model: elevenlabs/eleven_flash_v2_5, api_key: os.environ/ELEVENLABS_API_KEY}
```

Reported credits come first, because they already include model multipliers
and API discounts. A Flash call for 11 characters may bill 6 credits. When a
response carries no credits (speech to text, voice design, the realtime sockets),
the estimate falls back to `audio_cost_per_second`, then `cost_per_character`,
and the attempt records the warning `ElevenLabs reported no credits`. Each attempt's
`cost.audio_basis` in the final record shows the unit (`credit`, `second` or `character`),
quantity, rate and amount behind the estimate. `audio_generation.account` names
the ElevenLabs account that served the call with a fingerprint such as
`el_3f9a0c1b2d4e`, which can't reveal the key.

#### Reconciling credits

The admin dashboard has an **ElevenLabs Credits** card, and
`GET /admin/elevenlabs/credits` (admin session) returns the same report. For
each ElevenLabs account among the configured deployments, it reads the
account's live credit meter with that deployment's key and sets it next to what
the proxy recorded for that account in the same period:

```json
{"account": "el_3f9a0c1b2d4e", "models": ["narrator", "sfx"],
 "subscription": {"tier": "creator", "credits_used": 41200, "credits_limit": 100000,
                  "credits_remaining": 58800, "period_start": "2026-11-20T00:00:00Z",
                  "period_resets_at": "2026-12-20T00:00:00Z"},
 "proxy": {"since": "2026-11-20T00:00:00Z", "calls": 812, "credited_calls": 800,
           "credits": 39880, "estimated_usd": "8.7736", "share_of_used": 0.968,
           "records_complete": true}}
```

- `share_of_used` well below 1 means the account is also used outside the
  proxy (the ElevenLabs app, another integration). Give the proxy its own
  ElevenLabs key to keep the comparison clean.
- `records_complete` is false when `general_settings.log_retention_days` is
  shorter than the period, so older records are gone and the share is
  understated.
- ElevenLabs doesn't report when a period began, so `period_start` is the next
  reset minus the account's refresh period.
- A key that may not read its subscription reports an `error` for that account
  only. Grant it user read access in ElevenLabs to see the meter.

#### Text to speech

Text to speech mirrors ElevenLabs' native API. Put the voice ID in the path and a
`text_to_speech` alias in `model`:

```sh
curl --fail-with-body -o line.mp3 \
  -H "Authorization: Bearer $APP_KEY" -H 'Content-Type: application/json' \
  "$PROXY_URL/v1/text-to-speech/JBFqnCBsd6RMkjVDRZzb?output_format=mp3_44100_128" \
  -d '{"model":"narrator","text":"The forest went quiet."}'
```

`/stream` returns audio as it is generated. `/with-timestamps` returns JSON with
base64 audio and character alignment, and `/stream/with-timestamps` streams those
JSON chunks. The voice ID must be 1 to 64 letters or digits. The request body
accepts `text`, `voice_settings`, `language_code`, `seed`, `previous_text`,
`next_text`, `previous_request_ids`, `next_request_ids`,
`pronunciation_dictionary_locators`, `apply_text_normalization`,
`apply_language_text_normalization`, `use_pvc_as_ivc` and `audio_effects`, up to
512 KiB in total, which covers `eleven_v4`'s 100,000-character limit. Other fields,
including `model_id`, are rejected. The query string accepts `output_format` and
`enable_logging`. The deprecated `optimize_streaming_latency` is rejected.

Each attempt records `input_characters`, the number of Unicode code points in
`text`, together with ElevenLabs' `character-cost` and `request-id` headers when
it returns them. Set a deployment's optional `cost_per_character` to estimate USD
as `input_characters` × rate. Mock recording (`X-SLP-Mock-Responses`) isn't
available on ElevenLabs routes.

#### Finding a voice

`GET /v2/voices` searches the voices in the ElevenLabs account, so a client with
only an application key can find a `voice_id`:

```sh
curl --fail-with-body -H "Authorization: Bearer $APP_KEY" \
  "$PROXY_URL/v2/voices?search=narrator&gender=female&page_size=20"
```

It takes ElevenLabs' `search`, `page_size` (1 to 100), `next_page_token`, `sort`,
`sort_direction`, `voice_type`, `category`, `gender`, `age`, `accent`, `language`,
`use_cases` and `include_total_count`. `language` and `use_cases` may repeat. Each
voice has its `voice_id`, `name`, `category`, `description`, `labels`,
`preview_url` and `verified_languages`. Samples, sharing and permission details
are left out.

The key must be allowed a `text_to_speech` or `voice_changer` alias. If its
aliases use more than one ElevenLabs account, add `model=<alias>` to pick one.
The account's ElevenLabs key needs read access to voices. Requests count toward
the key's rate limits, but record no usage. The public Voice Library isn't
searched; add a library voice to the account first.

#### Speech to text

Send a multipart form with a `speech_to_text` alias in `model`. Text fields must
come before the `file` part:

```sh
curl --fail-with-body -H "Authorization: Bearer $APP_KEY" \
  -F model=scribe -F language_code=en -F diarize=true -F file=@visit.m4a \
  "$PROXY_URL/v1/speech-to-text"
```

The proxy streams the file to ElevenLabs as it arrives. It doesn't buffer the
upload in memory or on disk, and it caps each request at 1 GiB. Because the upload
can be sent only once, a failed attempt isn't retried on another deployment.
`source_url` and the deprecated `cloud_storage_url` are rejected, because they
make ElevenLabs fetch arbitrary URLs. `webhook`, `webhook_id`,
`webhook_metadata` and `use_speaker_library` are rejected too, as are
`model_id` and unknown fields. The query string accepts `enable_logging`.

The JSON transcript is returned unchanged. The proxy reads only
`audio_duration_secs`, records it as `audio_duration_ms`, and prices it with the
deployment's optional `audio_cost_per_second`. Transcripts never reach request
logs or OpenTelemetry content capture, and multipart request bodies are excluded
from `body_snippet_limit` logging, because models such as `scribe_v2_medical`
may process PHI. A large upload must finish within
`general_settings.write_timeout`.

#### Voice changer

Send a `voice_changer` alias in `model` and the recording in the `audio` part,
after the text fields:

```sh
curl --fail-with-body -o changed.mp3 -H "Authorization: Bearer $APP_KEY" \
  -F model=changer -F voice_changer_mode=speech -F audio=@take.wav \
  "$PROXY_URL/v1/voice-changer/JBFqnCBsd6RMkjVDRZzb?output_format=mp3_44100_128"
```

The upload has the same streaming, size and single-attempt rules as speech to
text, and the voice ID has the same rules as text to speech. Accepted fields are
`voice_settings` (a JSON string), `seed`, `remove_background_noise`,
`file_format`, `voice_changer_mode`, `pitch_shift_semitones`, `accent_strength`,
`melody_strength`, `cadence_strength` and `target_accent`. `/stream` returns
audio as it is converted. ElevenLabs' response carries no billing basis, so the
proxy records `character_cost` and `request_id` when they're present and leaves
the cost unknown. Neither rate field can be set on a voice changer deployment.

#### Voice design

`POST /v1/text-to-voice/design` takes a `voice_design` alias in `model` and a
`voice_description`. It returns ElevenLabs' JSON with base64 audio previews and a
`generated_voice_id` for each. Accepted fields are `voice_description`, `text`,
`auto_generate_text`, `loudness`, `seed`, `guidance_scale`, `stream_previews`,
`should_enhance`, `remixing_session_id`, `remixing_session_iteration_id`,
`quality`, `reference_audio_base64` and `prompt_strength`, up to 8 MiB. The
proxy forwards the previews without parsing them and leaves this route's request
body out of request logs.

To keep a preview, `POST /v1/text-to-voice` with `model`, `voice_name`,
`voice_description`, `generated_voice_id` and optional `labels`. Saving a voice
changes the ElevenLabs account's shared voice library, so this route requires the
proxy master key and returns 403 for application keys. The saved `voice_id` can
then be used with text to speech. Voice design costs are recorded as unknown.

#### Realtime WebSockets

Open `/v1/speech-to-text/realtime?model=<alias>` with a `speech_to_text_realtime`
alias such as `elevenlabs/scribe_v3_live`, or
`/v1/text-to-speech/{voice_id}/stream-input?model=<alias>` with a
`text_to_speech` alias. Authenticate the upgrade with the proxy bearer key, then
exchange ElevenLabs' native messages. The proxy adds `model_id` and the
credential header, and forwards only ElevenLabs' documented session parameters
(for example `audio_format`, `commit_strategy`, `output_format`,
`inactivity_timeout`). It rejects `token`, `single_use_token`, `authorization`
and `model_id`. A message containing `xi_api_key`, `authorization` or a token
closes the session with a policy violation before it reaches ElevenLabs.

These sockets follow the OpenAI Realtime rules: the key and pool must not have a
spend cap, and a session lasts at most 65 minutes. ElevenLabs reports no usage
on either socket, so the proxy measures it. Text input counts the code points of
each `text` message, excluding the leading and trailing whitespace the protocol
requires, and `cost_per_character` prices it. Transcription converts decoded
`audio_base_64` bytes into `audio_duration_ms` using `audio_format` and
`num_channels`, and `audio_cost_per_second` prices it. Unrecognized audio
formats leave the duration unknown. ElevenLabs realtime agent models
(`eleven_realtime_*`) aren't supported; see
[ADR 025](adr/025-elevenlabs-api-surface.md).

#### OpenAI-compatible speech and transcription

OpenAI SDK clients can use ElevenLabs aliases on `/v1/audio/speech` and
`/v1/audio/transcriptions`. The proxy translates requests where the mapping is
exact and rejects the rest with 400:

| OpenAI field | ElevenLabs equivalent | Not supported |
|---|---|---|
| speech `input` | `text` | `instructions`, `stream_format` |
| speech `voice` | path voice ID, which must be an ElevenLabs voice ID such as `JBFqnCBsd6RMkjVDRZzb` | OpenAI voice names |
| speech `response_format` `mp3`, `opus`, `pcm` | `mp3_44100_128`, `opus_48000_128`, `pcm_24000` | `wav`, `aac`, `flac` |
| speech `speed` 0.7 to 1.2 | `voice_settings.speed` | speeds outside 0.7 to 1.2 |
| transcription `file`, `language`, `temperature` | `file`, `language_code`, `temperature` | `prompt`, `stream`, `timestamp_granularities[]`, `include[]`, `chunking_strategy` |
| transcription `response_format` `json`, `text` | `{"text": ...}` or plain text | `verbose_json`, `srt`, `vtt`, `diarized_json` |

Translated transcription keeps the OpenAI route's 32 MiB upload limit. Use the
native `/v1/speech-to-text` for larger files, word timestamps or diarization.
`/v1/audio/translations` stays OpenAI-only. Accounting and pricing are the same
as on the native routes.

### Mock responses

Send `X-SLP-Mock-Responses: true` with an application key to record the first
successful answer and replay it on identical requests. Use `must` to return
404 on a miss without contacting a provider. `X-SLP-Mock-Status` identifies a
hit or miss. On hits, `X-SLP-Mock-ID` identifies the recording. Streaming
replays follow the original flush timing. Add `X-SLP-Mock-Fast: true` to
skip waits. Usage inside the model response is preserved and replay costs $0.

Chat Completions, foreground full-history Responses, Anthropic Messages, Gemini
generateContent and streamGenerateContent, Decisions, and System One support
recording. The default lifetime is 14 days. Set `general_settings.mock_retention_minutes`
or override it for new recordings with `X-SLP-Mock-Retention-Minutes`.
Negative values retain indefinitely and zero skips storage. Recordings are
limited to 8 MiB and 65,536 flushes. The Logs page has a response mocking
filter and shows the outcome for each request.

Administrators can select **Browse mock recordings** on a key or **Open mock
recording** in an expanded request log. Agents can use these HTTP endpoints
with the same application bearer key used for generation.

| Method | Path | Result |
| --- | --- | --- |
| GET | `/v1/mocks?limit=25&offset=0` | Newest first. Returns `mocks` metadata and `has_more`. Maximum page size is 100. |
| GET | `/v1/mocks/{mockID}` | Metadata, recorded response body, header timing and flush offsets. |
| PATCH | `/v1/mocks/{mockID}` | Set `{"retention_minutes":60}` for one hour from now or `{"retention_minutes":-1}` to keep indefinitely. Returns 204. |
| DELETE | `/v1/mocks/{mockID}` | Remove one recording. Returns 204. |

List metadata uses Unix milliseconds for creation and expiration. A null
expiration means indefinite retention. Timing offsets are microseconds from
request start, and each flush ends at a byte offset in the UTF-8 response.
An expired, deleted or inaccessible recording returns 404. The next generation
with `must` then misses, while `true` can record a new response. The management
API stays accessible to an active key that has exhausted its generation budget.

### Streaming

Request streaming by setting `"stream": true`:

```bash
curl -X POST http://localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer your-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4",
    "messages": [{"role": "user", "content": "Count to 10"}],
    "stream": true
  }'
```

### Anthropic Messages API

Use `POST /v1/messages` with any configured `model_name`. The requested name
selects the existing route, so an Anthropic SDK can call OpenAI, OpenRouter,
Ollama, Anthropic, or another registered chat provider through the same endpoint.
Application key permissions, rate limits, budgets, failover, session logging,
and cost tracking apply as they do for chat completions.

```bash
curl -N http://localhost:8080/v1/messages \
  -H "x-api-key: your-app-key" \
  -H "anthropic-version: 2023-06-01" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4",
    "max_tokens": 128,
    "system": "Be concise.",
    "messages": [{"role": "user", "content": "Count to 10"}],
    "stream": true
  }'
```

With the Python `anthropic` SDK, set `base_url` to the proxy root, without `/v1`:

```python
from anthropic import Anthropic

client = Anthropic(api_key="your-app-key", base_url="http://localhost:8080")
with client.messages.stream(
    model="gpt-4",  # Any configured proxy model_name
    max_tokens=128,
    messages=[{"role": "user", "content": "Hello!"}],
) as stream:
    for text in stream.text_stream:
        print(text, end="", flush=True)
    message = stream.get_final_message()
    print(message.usage)
```

Use `client.messages.create(...)` for a non-streaming Message response.
Streaming returns named Anthropic events, including incremental text and tool
JSON deltas, and ends with `message_stop`. An upstream failure emits an `error`
event. Responses use the requested model alias; `X-Provider-Used` identifies
the actual deployment. `request-id` and `X-Request-ID` carry the same correlation ID.

Supported portable fields include string or text-block system prompts, text,
base64/URL user images, client tool schemas, assistant `tool_use`, user
`tool_result` with string/text content, `tool_choice` (`auto`, `any`, `tool`,
`none`), `disable_parallel_tool_use`, `max_tokens`, `temperature`, `top_p`,
`stop_sequences`, and `metadata.user_id`. Tool errors are conveyed to the model
with a `Tool error:` prefix. Vision and tool use require a capable target model.

Native Anthropic deployments receive `output_config.effort` and, when the
request contains neither tools nor tool history, `thinking` mode, budget, and
display settings. Claude model support varies. The portable translator skips assistant
thinking history and returns text and tool calls. It accepts
`thinking.block_binding` and `eager_input_streaming` for client compatibility.

On native Anthropic deployments, Messages requests can retain the initial
client tool list (including `defer_loading`) and change tools in ordered
`role: "system"` turns. Send `anthropic-beta: inline-tools-2026-09-15` for
inline definitions, same-name schema replacements, or references. Reference
changes also accept `mid-conversation-tool-changes-2026-07-01`. The proxy
forwards the selected tool beta alongside operator-configured headers and
preserves earlier tool calls and results. A selected non-Anthropic deployment,
including a failover target, returns an Anthropic HTTP 400 before dispatch.
Native deployments enforce model-specific beta support.

Unsupported fields and content types return HTTP 400, including `top_k`,
server tools and documents. Token counting,
batches, and files endpoints are not implemented. Cache-control hints are
accepted but do not guarantee provider caching. A matched `stop_sequence` is
returned only when the upstream reports it. Other providers may report
`end_turn` instead. Usage comes from the upstream, so initial streaming usage
may be zero until final counts arrive. If the upstream omits usage, response
counts are zero and stored usage remains unknown. See
[ADR 014](adr/014-anthropic-messages-api.md) for the design and plan.

### Native Gemini API

Configure a Gemini deployment under `model_list`. The proxy uses `GEMINI_API_KEY` to reach Google. Clients authenticate to the proxy with their own proxy key.

```yaml
model_list:
  - model_name: flash
    litellm_params:
      model: gemini/gemini-3.8-flash
      api_key: os.environ/GEMINI_API_KEY
```

Create an interaction using the configured alias. Add `"stream": true` for native Gemini events, or `"background": true` for a job you can poll by ID.

```bash
curl https://hostname/v1beta/interactions \
  -H "x-goog-api-key: $PROXY_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"model":"flash","input":"Explain why the sky is blue."}'
```

With Google's Python SDK, set the base URL to the proxy root.

```python
import os
from google import genai

client = genai.Client(
    api_key=os.environ["PROXY_API_KEY"],
    http_options={"base_url": "https://hostname", "api_version": "v1beta"},
)
first = client.interactions.create(model="flash", input="Name a planet with rings.")
reply = client.interactions.create(
    model="flash", previous_interaction_id=first.id, input="What are its rings made of?"
)
print(reply.output_text)
```

| Method and path | Purpose |
| --- | --- |
| `POST /v1beta/interactions` | Create, stream, or continue a model or agent interaction. For an agent, use its configured alias in `agent`. |
| `GET /v1beta/interactions/{id}` | Retrieve or poll. Use `stream=true&last_event_id=...` to resume a stream. |
| `POST /v1beta/interactions/{id}/cancel` | Cancel a running background interaction. |
| `DELETE /v1beta/interactions/{id}` | Delete a stored interaction. |
| `GET /v1beta/models`, `GET /v1beta/models/{alias}` | List visible Gemini aliases or retrieve upstream model metadata. |
| `POST /v1beta/models/{alias}:generateContent`, `:streamGenerateContent` | Generate native content, including multimodal parts and tools. Use `?alt=sse` for SSE. |
| `POST /v1beta/models/{alias}:countTokens`, `:embedContent`, `:batchEmbedContents` | Count tokens or generate embeddings with a capable model. |

Use the creating proxy key for subsequent interaction calls. The proxy saves the routing association in SQLite or PostgreSQL. Google's credential and API base must remain configured to retrieve the interaction after a restart. An optional `litellm_params.api_base` points to a versioned upstream, such as `https://generativelanguage.googleapis.com/v1beta`.

The proxy records usage when it receives it from Google. For background interactions, polling or resuming through completion records the final usage. Repeated reads of a completed interaction do not charge its tokens again.

### OpenAI Responses API

Use `POST /v1/responses` with any configured `model_name`. OpenAI and MiniMax
deployments receive the request unchanged. Every other chat provider (Anthropic,
Gemini, Ollama, vLLM, OpenRouter) is reached by translating the request to a
chat completion and the reply, including the event stream, back to Responses
shape ([ADR 020](adr/020-responses-chat-translation.md)). A Responses-only
client such as the Codex CLI can therefore use a Claude or local model.

```bash
curl -N http://localhost:8080/v1/responses \
  -H "Authorization: Bearer your-app-key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "claude-sonnet",
    "instructions": "Be concise.",
    "input": "Count to 10",
    "stream": true
  }'
```

Translated routes carry text, images by URL or data URL, function tools,
`tool_choice`, `text.format`, `reasoning.effort`, `max_output_tokens`,
`temperature`, and `top_p`. They are stateless, so these return HTTP 400:
`background`, `previous_response_id`, `conversation`, built-in tools such as
`web_search` or `image_generation`, file inputs, and `item_reference` items.
Send the full conversation in `input` instead. Reasoning items in `input` are
dropped, and translated responses cannot be fetched by id afterwards.

#### Responses-only models from chat and Messages clients

Some OpenAI models are published only on the Responses API. Put `responses/`
after the provider in the model string and `/v1/chat/completions` and
`/v1/messages` requests for that alias are sent upstream as Responses calls:

```yaml
model_list:
  - model_name: gpt-5-pro
    litellm_params:
      model: openai/responses/gpt-5-pro
      api_key: os.environ/OPENAI_API_KEY
```

The prefix works for providers with a native Responses API (OpenAI, MiniMax);
any other provider fails at config load. Requests are sent with `store: false`.
`n` greater than 1, `stop`, and the legacy `functions` fields return HTTP 400
because the Responses API cannot express them; note that Messages
`stop_sequences` map to `stop`. Reasoning and built-in tool output items are
dropped from the chat reply. `/v1/responses` on the same alias is still a
passthrough.

### OpenAPI Specification

The proxy serves a dynamic OpenAPI 3.0 specification at `/openapi.json`:

```bash
curl http://localhost:8080/openapi.json | jq .
```

The spec describes the API surface; consult the pilot guide for compatibility boundaries. You can use it with tools like Swagger UI or import it into API clients.

## Supported Providers

### OpenAI

Supported paths:
- Chat completions (`/v1/chat/completions`)
- Embeddings (`/v1/embeddings`)
- Streaming

### Anthropic

Supported paths:
- Chat completions (automatically translated from OpenAI format)
- Streaming
- Tool/function calling

The proxy automatically:
- Extracts system messages into Anthropic's `system` parameter
- Sets `max_tokens` default (4096) when not specified
- Translates tool calls between formats
- Converts stop reasons (`end_turn` → `stop`, etc.)

OpenRouter and Ollama use their OpenAI-compatible endpoints. Ollama `api_base` must include `/v1`. Anthropic requests are translated: common chat and tools are supported, but arbitrary provider-specific options are not passed through.

#### Automatic prompt caching

Opt in for each `anthropic/` deployment that supports top-level `cache_control`.
Use your actual Claude model ID in `litellm_params.model`.

```yaml
model_list:
  - model_name: claude-chat
    litellm_params:
      model: anthropic/claude-sonnet-5
      api_key: os.environ/ANTHROPIC_API_KEY
      extra_params:
        anthropic_prompt_caching: true
```

The setting defaults to `false`. When enabled, the proxy sends
`"cache_control": {"type": "ephemeral"}` to Anthropic for streaming and
non-streaming chat, including OpenAI-compatible requests from Open WebUI.
Anthropic places the breakpoint and uses its default five-minute lifetime.
Cache writes are billed, and the minimum cacheable prefix length depends on
the model. See [Anthropic's prompt caching documentation](https://platform.claude.com/docs/en/build-with-claude/prompt-caching).

To verify, start a chat with a prompt above the model's minimum length and
send a follow-up within five minutes. Keep the system prompt, tool definitions,
and earlier turns stable. In the proxy's Logs, expand the requests and check
**Tokens & Cost** for **Cache Write** on the first request and **Cache Read**
on the follow-up.

## Load Balancing

### Routing Strategies

**simple-shuffle** (default): Randomly selects from healthy deployments.

**round-robin**: Cycles through deployments in order.

Deployment `rpm` limits count upstream attempts in a process-local minute window. Chat and embedding `tpm` limits reserve estimated input plus maximum output and reconcile reported usage. Estimates are conservative for text and are not tokenizer or multimodal accounting. Quotas are not shared across proxy replicas; Responses TPM reservations are not covered by this migration.

### Cooldown

When a deployment fails `allowed_fails` times, it enters cooldown for `cooldown_time` and won't receive requests until the cooldown expires.

## Development

```bash
# Run tests
just test

# Run tests with coverage
just test-coverage

# Format code
just fmt

# Build for all platforms
just build-all
```

## Project Structure

```
simple_llm_proxy/
├── cmd/proxy/main.go           # Application entry point
├── internal/
│   ├── api/
│   │   ├── handler/            # HTTP request handlers
│   │   ├── middleware/         # Auth, logging, recovery
│   │   └── router.go           # Chi router setup
│   ├── config/                 # YAML config parsing
│   ├── model/                  # Request/response types
│   ├── openapi/                # OpenAPI 3.0 spec builder
│   ├── provider/
│   │   ├── openai/             # OpenAI provider
│   │   └── anthropic/          # Anthropic provider
│   ├── router/                 # Load balancing logic
│   └── storage/sqlite/         # SQLite storage
├── config.yaml.example
├── justfile
└── go.mod
```

## License

MIT

## Team administration

The interface follows your browser's light or dark color preference automatically,
including changes while the page is open.

Use **Teams** to create a team by name, then manage its applications, API keys,
and members in one workspace. Creating an application automatically creates a
**Default** API key and displays it once for copying. Keys allow all models with
no rate or budget limits unless you set them in key settings. Administrators can
set, change, or clear an active key’s expiration. The workspace displays dates
in the browser’s time zone. At its deadline, a key is revoked and cannot be
reactivated. The management API accepts a future RFC3339 `expires_at` with
millisecond precision, or `null` to clear it. Omitting the field on an update
keeps the current deadline.

Breadcrumbs and shareable URLs preserve your location within a team. Existing
`/#/applications` and `/#/keys?team_id=...&app_id=...` links redirect into the
workspace. If first-key creation fails, the application remains available and
the form offers a retry without creating another application. Team, application,
key, and membership changes in the browser remain restricted to system
administrators.

### Headless app key issuance

Create an application in **Teams** and add a `key_issuers` entry in
[the example config](config.yaml.example). An issuer is bound to one
application ID, a model allowlist, and a maximum lifetime. Generate its token
with `ISSUER_TOKEN="sk-issuer-$(openssl rand -hex 32)"` and provision it to the
proxy's configured environment variable and the trusted framework. Give each
agent only the app key minted for its run.

The framework calls `POST /v1/key-issuance/keys` with the issuer bearer token
and a name, future RFC3339 `expires_at`, and a nonempty `allowed_models` subset.
The response contains the stable `id` for attribution and the plaintext
`key` once. For example, to request a 15-minute key using `jq`:

```sh
payload=$(jq -n --arg run "$RUN_ID" '{
  name: $run,
  expires_at: (now + 900 | todateiso8601),
  allowed_models: ["game-sfx", "game-music"],
  max_rpm: 5
}')
issued=$(printf 'Authorization: Bearer %s\n' "$ISSUER_TOKEN" |
  curl --fail --silent --show-error -H @- -H 'Content-Type: application/json' \
    --data "$payload" "$PROXY_URL/v1/key-issuance/keys")
key_id=$(printf '%s' "$issued" | jq -er .id)
app_key=$(printf '%s' "$issued" | jq -er .key)
unset issued
```

Store `key_id` alongside the run ID for usage attribution and pass `app_key`
to the agent for model calls. Revoke the key at the end of the run:

```sh
printf 'Authorization: Bearer %s\n' "$ISSUER_TOKEN" |
  curl --fail --silent --show-error -H @- -X DELETE \
    "$PROXY_URL/v1/key-issuance/keys/$key_id"
```

An issuer can revoke only keys it created for its configured application.
Repeated revocations return `204`. Issuance and revocation log the issuer,
application, and key IDs. Issued keys are checked against shared storage on
each request, so revocation takes effect on subsequent requests across replicas.

Configured `max_rpm`, `max_rpd`, and `max_budget` are per-key ceilings and
defaults. Requests can supply tighter limits and an optional `soft_budget`.
Granting `allow_decisions: true` on a request requires the issuer to allow it
as well. Rotate the issuer credential by changing its secret and restarting
the proxy, or reload the config to switch to a different environment variable
already available to the process. Keep the issuer ID and application ID to
retain access to revocation. Removing an issuer disables future issuance but
its existing app keys remain usable until revoked or expired. Issued keys
require a deadline and a model allowlist to authenticate.

## Session logs

Group requests from a story playthrough, conversation, or agent run by sending
one unique session ID on every related request. Chat completions, embeddings,
and Responses requests (including streams and background jobs) support:

```python
client.chat.completions.create(
    model="your-model",
    messages=[{"role": "user", "content": "Continue the story"}],
    extra_body={"session_id": "thecanyon:playthrough-123"},
)
```

You can instead send `X-Session-ID: thecanyon:playthrough-123` or use LiteLLM's
`litellm_session_id` at the top level or inside `metadata`. `metadata.session_id`
is also accepted. Precedence is header, top-level `session_id`, top-level
`litellm_session_id`, `metadata.session_id`, then `metadata.litellm_session_id`;
blank and null values are skipped. IDs must be strings of at most 256 UTF-8 bytes without
control characters; surrounding whitespace is trimmed. Invalid values return 400.
Session fields are consumed by the proxy; other metadata is preserved upstream.

In **Logs**, expand a request and click **Session ID** under **Attribution** to
view all retained requests with that ID across dates, models, providers, and
keys. The individual requests remain expandable and paginated. You can also
paste an exact ID into the session filter, combine it with existing filters,
and share the `/#/logs?session_id=...` URL. **Clear session** removes only the
session filter; **Clear Filters** resets everything. The admin API accepts
`GET /admin/logs?session_id=...` and includes `session_id` in list and detail
responses.

Session IDs are stored independently of request body capture. Existing logs
remain ungrouped; sessions obey the normal log retention policy. Use globally
unique IDs (for example, an application prefix plus a UUID): reusing an ID
combines its requests, even across keys. Session attribution does not change
routing affinity or infer sessions from `user`, message contents, or
`previous_response_id`; clients must supply the ID on every request.

## License

Licensed under the [BSD 3-Clause License](LICENSE).
