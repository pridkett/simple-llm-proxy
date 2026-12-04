# ADR 024 — Record and replay decision responses

## Context

[ADR 023](023-response-mocks.md) defines per-application-key response recording,
replay, and management. Decisions and System One share a synchronous handler
with decision-specific permissions, deployment selection, and pricing. The
handler translates between public formats and provider dialects before writing
the reply.

## Decision

Apply the ADR 023 controls to `POST /v1/decisions`, `POST /v1/systemone`, and
their unversioned aliases. Requests are matched by application key and the
existing fingerprint, which includes the exact public path and the canonical
JSON request after proxy session fields are consumed. The two public formats
and their aliases each have their own recordings. Logs and recording metadata
use the canonical `/v1` endpoint for filtering.

Run authentication, key limits, `allow_decisions`, request validation, the
current model allowlist, and decision alias checks before lookup. A hit or
strict miss returns before deployment compatibility checks and routing. This
keeps replay independent of provider availability and deployment rate or pool
budget limits. A miss in `true` mode follows normal decision routing, including
compatible deployment selection and configured decision pricing.

Record the successful client-visible JSON after answer validation and
translation. Preserve its answers, provider extensions, and usage verbatim.
Treat the reply as one synchronous body and use the standard replay delay and
fast-mode control. Store only a complete successful reply within the existing
capture limit. Retention, management, and ownership follow ADR 023.

Use the shared accounting record to link each mock outcome to its decision log.
On a live recording attempt, use the configured decision price including any
flat fee and cache rates. Keep the decision log's breakdown of uncached,
cache-read, cache-write, and output tokens. A hit or strict miss has fresh mock
accounting, `X-Request-Cost: 0`, and zero upstream usage and spend. The recorded
usage inside the replayed JSON still describes the original reply.

## Verification

Exercise record and replay through both public formats and the aliases. Check
exact response bytes, path and key isolation, session-independent matching,
permission and allowlist enforcement, strict misses, decision log and management
linkage, and zero replay cost. Verify that live misses retain configured pricing
and that failed upstream replies never become recordings.
