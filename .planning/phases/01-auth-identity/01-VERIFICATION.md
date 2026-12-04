---
phase: 01-auth-identity
status: passed
---

# Auth and identity acceptance

The April 1, 2026 test used a running proxy, PocketID, and separate admin and member accounts. The tester completed login, refresh, cookie removal, admin user listing, team membership changes, and team-scoped application creation and deletion. The backend enforced access controls. The tester filed the remaining member-facing team UI defects in #47. [Live browser results](https://github.com/pridkett/simple-llm-proxy/issues/41#issuecomment-4171974291)

The follow-up login verified the S256 PKCE implementation against PocketID. The login handler sends the challenge and the callback exchanges the code with its verifier. [PKCE verification](https://github.com/pridkett/simple-llm-proxy/issues/41#issuecomment-4174299776)

The non-admin team fixes shipped in #56. The current team view loads the signed-in member’s teams through the scoped endpoint and gates management actions on administrator status. [Member-access follow-up](https://github.com/pridkett/simple-llm-proxy/issues/47)
