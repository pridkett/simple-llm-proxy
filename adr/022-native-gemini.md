# ADR 022 — Native Gemini REST endpoints

## Context

Gemini chat translation operates on OpenAI messages and choices. A Gemini SDK also needs native content parts, tools, event IDs, background interactions, and model-scoped RPCs. An interaction ID belongs to a Google project. Several proxy app keys and upstream Google credentials can share one model alias.

## Decision

Expose the Interactions create, get, cancel and delete operations under `/v1beta/interactions` and explicitly register the model discovery and synchronous generation, streaming, token-counting and embedding methods under `/v1beta/models`. Route through configured Gemini generation deployments. Native clients authenticate with a proxy key in the Google API key header or a bearer header. Upstream requests use deployment credentials.

Store the interaction ID, owning proxy key, alias and a fingerprint of the serving deployment and credential in the existing database. Check ownership on every resource operation and continuation. Persist the association as soon as the upstream returns an ID, including in a streamed create. Keep Google's IDs and event framing so SDK stream resumption works across proxy restarts.

## Consequences

A removed deployment or rotated credential can make an existing interaction unreachable. Model discovery exposes configured aliases within each caller's permissions. Google project administration, file management, asynchronous model batches and the Live WebSocket API have separate resource lifecycles and are outside this REST surface.

[Google Interactions API specification](https://ai.google.dev/static/api/interactions.openapi.json) · [Gemini models reference](https://ai.google.dev/api/models)
