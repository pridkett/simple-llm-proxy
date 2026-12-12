# ADR 027: Price ElevenLabs calls from reported credits

**Status:** Proposed
**Date:** 2026-12-11
**Design issue:** pridkett/simple-llm-proxy#228
**Implementation issues:** #229 (credit pricing), #230 (reconciliation)

## Context

ElevenLabs bills every API product in **credits**. Each plan includes a monthly
credit allowance, and usage beyond it is billed as overage. Some models cost
less than one credit per character through the API (Flash and Turbo cost 0.5 to
1), so characters or seconds of audio don't map to credits in a fixed way.

ElevenLabs reports what a call consumed in a `character-cost` response header.
It's documented on text to speech and sound effects, and observed on music and
the voice changer. Since [ADR 025](025-elevenlabs-api-surface.md), the proxy
records this as `audio_generation.character_cost` and returns the header to
clients, but it never prices it. Dollar estimates come only from local
evidence:

- `cost_per_character` × the characters the proxy counted (text to speech);
- `audio_cost_per_second` × the requested or measured duration (sound, music,
  speech to text).

Those rates are the operator's guesses at ElevenLabs' credit arithmetic, and
they drift whenever a model's multiplier or a plan's discount changes. There is
also no way to compare the proxy's figures with the account's own credit meter,
which ElevenLabs exposes at `GET /v1/user/subscription`.

## Decision

### 1. A per-credit rate prices the credits ElevenLabs reports

ElevenLabs deployments accept an optional `cost_per_credit` (USD per credit),
for every operation. It must be finite and nonnegative, and other providers
reject it. Like the other audio rates it's never built in, because a credit's
price depends on the plan: the plan price divided by its included credits, or
the overage rate.

```yaml
- model_name: narrator
  cost_per_credit: 0.00022        # Creator: $22 / 100,000 credits
  cost_per_character: 0.00022     # optional fallback when no credits are reported
  litellm_params: {model: elevenlabs/eleven_v3, api_key: os.environ/ELEVENLABS_API_KEY}
```

After an upstream success, the attempt records `estimated_usd_per_credit` with
its evidence.

### 2. Reported credits come before local estimates

The audio estimate uses the first basis that has both a rate and evidence:

1. **credits**: `character_cost` × `cost_per_credit`;
2. **seconds**: measured (or requested) duration × `audio_cost_per_second`;
3. **characters**: `input_characters` × `cost_per_character`.

Credits come first because they are ElevenLabs' own count of what it billed.
The result is still an *estimate* (`cost.source: "estimate"`), not an upstream
cost, because the dollar rate is the operator's. `cost_policy` behaves as in
[ADR 017](017-usage-cost-reporting.md): `require_upstream` still leaves the cost
unknown.

When `cost_per_credit` is set but ElevenLabs reported no credits (for example
on speech to text, voice design or the realtime sockets), the attempt records
the warning `ElevenLabs reported no credits; priced from local evidence` (or
`...; cost is unknown`) and falls back as above.

### 3. Every audio estimate names its basis

Each attempt's `cost.audio_basis` records how its audio estimate was computed
(the record-level cost aggregates attempts and carries no basis):

```json
"audio_basis": {"unit": "credit", "quantity": "1234", "rate": "0.00022", "amount": "0.27148"}
```

`unit` is `credit`, `second` or `character`. `quantity` is a decimal string, so
durations keep millisecond precision. The field applies to OpenAI audio
([ADR 026](026-openai-audio-metering.md)) as well. Token `components` are
unchanged, because audio quantities aren't tokens.

### 4. Each call records which ElevenLabs account served it

`audio_generation.account` holds a stable fingerprint of the credential that
served the attempt: `el_` followed by the first 12 hex digits of
SHA-256(effective API base URL + NUL + `api_key`). The effective base applies the
default, so an omitted `api_base` and the spelled-out default are one account. It identifies the account without
revealing or allowing recovery of the key, it survives config reloads, and it
separates two deployments that share a model and base URL but use different
keys (which `deployment_key` cannot).

### 5. Reconciliation against the account's credit meter

`GET /admin/elevenlabs/credits` (admin session, like `/admin/spend`) returns one entry
per distinct ElevenLabs account among the configured deployments:

```json
{"accounts": [{
  "account": "el_3f9a0c1b2d4e",
  "models": ["narrator", "scribe"],
  "subscription": {
    "tier": "creator", "status": "active",
    "credits_used": 41200, "credits_limit": 100000, "credits_remaining": 58800,
    "period_start": "2026-11-20T00:00:00Z", "period_resets_at": "2026-12-20T00:00:00Z",
    "refresh_period": "monthly_period", "current_overage": {"amount": "0", "currency": "usd"}
  },
  "proxy": {
    "since": "2026-11-20T00:00:00Z", "calls": 812, "credits": 39880,
    "estimated_usd": "8.7736", "share_of_used": 0.968, "records_complete": true
  }
}]}
```

- The subscription is read live with the deployment's own credential. ElevenLabs
  has no period-start field, so `period_start` is `next_character_count_reset_unix`
  minus `character_refresh_period` (one, three, six or twelve months; one month
  when absent).
- `proxy` sums `character_cost` from completed attempts tagged with that account
  since `period_start`, read from the stored accounting records.
  `records_complete` is false when request-log retention has already deleted
  part of the period, so a low share isn't mistaken for usage outside the proxy.
- A credential that may not read its subscription, or any other upstream
  failure, yields an `error` string for that account only. Other accounts still
  report, and the proxy totals are returned regardless.
- The admin dashboard shows a card per account: a usage bar, the reset date,
  the proxy's share and its estimated spend.

`share_of_used` well below 1 means the account is also used outside the proxy
(the ElevenLabs web app, another integration), or the period predates
`account` tagging. Above 1 means the meter lags or the period start estimate is
off.

## Consequences

- Dollar estimates for text to speech, sound effects, music and the voice
  changer track ElevenLabs' actual billing once `cost_per_credit` is set, with
  no per-model multipliers to maintain.
- Existing configs behave exactly as before. Records written before this change
  lack `account`, so reconciliation leaves them out, and they show no
  `audio_basis`.
- Reconciliation scans the period's ElevenLabs accounting records on request.
  That suits self-hosted volumes. A materialized credit ledger can replace it
  if volume grows.
- Operators should give the proxy its own ElevenLabs API key, so the account
  meter and the proxy's share can be read without other traffic mixed in.

## References

- [ADR 017](017-usage-cost-reporting.md), usage and cost reporting
- [ADR 025](025-elevenlabs-api-surface.md), ElevenLabs API surface
- [ADR 026](026-openai-audio-metering.md), OpenAI audio metering
- ElevenLabs API: `character-cost` response header; `GET /v1/user/subscription`
