# ADR 023. Per-key response recording and management

## Protocol and matching

An application key opts in with `X-SLP-Mock-Responses: true`. The first completed successful answer is immutable until expiry or explicit deletion. `must` requires a hit and returns HTTP 404 with a mock-miss diagnostic before contacting a provider. Omitted or false selects normal generation. Invalid controls and unsupported operations fail before routing. Support Chat Completions, foreground full-history Responses, Anthropic Messages and Gemini generateContent and streamGenerateContent. [ADR 024](024-decision-response-mocks.md) extends recording to Decisions and System One. Background jobs, remote conversation handles and Gemini Interactions have independent lifecycles.

Authenticate and check the current model allowlist before lookup. Scope matches by internal application key ID, endpoint, alias, relevant protocol headers and query, and a versioned hash of the complete canonical JSON request. Preserve array order and numeric precision. Consume SLP session metadata before hashing. Master and browser sessions cannot impersonate a replay owner. Independent calls for a single key in this process wait for an in-progress recording. Across processes, a unique constraint selects the first successful publication. Racing live calls can incur their own actual costs.

## Capture and accounting

Forward live output immediately and retain a bounded copy of the client-visible protocol bytes and elapsed monotonic offsets for header commitment and flushes. Persist one complete record atomically in SQLite or PostgreSQL. Keep tool arguments, protocol identifiers, terminal events and model usage. Replay at the recorded offsets, observing cancellation, or skip sleeps with `X-SLP-Mock-Fast: true`. Oversized, interrupted and erroneous generations deliver their normal live outcome and do not become fixtures. Each replay has fresh SLP accounting and zero upstream spend. Logs distinguish hits, strict misses, recorded misses and unsuccessful recording attempts. A hit and a recorded miss identify the recording for management.

## Retention

Default lifetime is 20,160 minutes (14 days), configurable through `general_settings.mock_retention_minutes`. `X-SLP-Mock-Retention-Minutes` overrides the lifetime of a new recording. Positive minutes run from completion, zero skips storage, and any negative value retains indefinitely. Hits do not reset expiration. Reads ignore expired records immediately. A background job purges expired rows on startup and periodically, independently of log retention. Keys own their recordings even if their request logs expire.

## Managing recordings

The key's Mocks link opens a paginated list ordered newest first. Show model, endpoint, creation, duration and expiration. A log with a recording ID links to its detail. Detail includes the source request ID, stream format, payload size, number of flushes, and the recorded response for inspection. A user can change retention from the time of editing, retain indefinitely or confirm deletion of one recording. A stale detail link reports that the recording is unavailable. Keep list responses metadata-only.

Agents use the same application key at `/v1/mocks`. GET lists records with limit and offset. GET, PATCH and DELETE on `/v1/mocks/{mockID}` inspect, set retention with an integer `retention_minutes`, and remove one record. PATCH accepts a positive or negative value. DELETE handles immediate removal. Return 404 for inaccessible or expired IDs. Browser sessions use equivalent routes under `/admin/api-keys/{id}/mocks` with existing key-management permissions. Generation headers never confer management access to another key. Use the authenticated HTTP API for agent access so deployment-wide management MCP tokens do not gain access to recorded content.

## Verification

Exercise a tool call and its follow-up through OpenAI Chat Completions. Verify timed and fast streaming, exact matching, strict misses, key isolation, cancellation, first-completion behavior and expiry. Verify Responses named events, Messages tool deltas and Gemini generation through their public routes. Exercise management as the owner, an unrelated key and a browser key manager, including stale links and retention changes.
