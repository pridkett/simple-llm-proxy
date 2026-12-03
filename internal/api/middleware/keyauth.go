package middleware

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/keystore"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

type contextKeyAPIKey struct{}

// APIKeyFromContext returns the CachedKey injected by KeyAuth middleware.
// Returns nil if the request was authenticated via master key or no key middleware was applied.
func APIKeyFromContext(ctx context.Context) *keystore.CachedKey {
	ck, _ := ctx.Value(contextKeyAPIKey{}).(*keystore.CachedKey)
	return ck
}

// KeyAuth replaces Auth() on /v1/*. It accepts:
//   - Master key (string match) — full bypass, no enforcement, no context injection.
//   - Per-app key (sk-app-... format) — validated via cache, rate limits and budget enforced.
//
// Per D-05: master key bypasses ALL enforcement (rate limits, budgets, model restrictions).
// Per D-06: CachedKey is injected into context so downstream handlers can read key config
// for model allowlist enforcement and cost attribution without extra DB calls.
func KeyAuth(masterKey string, store storage.Storage, cache *keystore.Cache, rl *keystore.RateLimiter, sa *keystore.SpendAccumulator) func(http.Handler) http.Handler {
	return keyAuth(masterKey, store, cache, rl, sa, false)
}

// KeyAuthReadOnly authenticates active keys without consuming generation quotas or
// enforcing spend caps, so clients can retrieve accounting after exhausting them.
func KeyAuthReadOnly(masterKey string, store storage.Storage, cache *keystore.Cache) func(http.Handler) http.Handler {
	return keyAuth(masterKey, store, cache, nil, nil, true)
}
func keyAuth(masterKey string, store storage.Storage, cache *keystore.Cache, rl *keystore.RateLimiter, sa *keystore.SpendAccumulator, readOnly bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if r.URL.Path == "/v1/messages" && r.Header.Get("Authorization") == "" {
				token = r.Header.Get("x-api-key")
			}
			if model.IsGeminiPath(r.URL.Path) && r.Header.Get("Authorization") == "" {
				token = r.Header.Get("x-goog-api-key")
				if token == "" {
					token = r.URL.Query().Get("key")
				}
			}
			writeError := func(w http.ResponseWriter, err *model.ProxyError) { model.WriteRequestError(w, r, err) }
			if token == "" {
				writeError(w, model.ErrUnauthorized("missing API key"))
				return
			}
			if strings.HasPrefix(token, config.KeyIssuerTokenPrefix) {
				writeError(w, model.ErrUnauthorized("invalid API key"))
				return
			}

			// Master key: bypass all enforcement (admin/testing credential)
			if masterKey != "" && token == masterKey {
				next.ServeHTTP(w, r)
				return
			}

			// Per-app key path
			ctx := r.Context()
			ck, err := cache.Get(ctx, token, store)
			if err != nil {
				writeError(w, model.ErrInternal("key lookup failed"))
				return
			}
			if ck == nil {
				writeError(w, model.ErrUnauthorized("invalid API key"))
				return
			}
			if !ck.Key.IsUsableAt(time.Now()) {
				writeError(w, model.ErrUnauthorized("API key has been revoked"))
				return
			}
			if ck.Key.IssuerID != "" && len(ck.AllowedModels) == 0 {
				writeError(w, model.ErrForbidden("issued app keys require a model allowlist"))
				return
			}

			if readOnly {
				ctx = context.WithValue(ctx, contextKeyAPIKey{}, ck)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
			// Rate limit checks (RPM then RPD)
			if ck.Key.MaxRPM != nil {
				if !rl.CheckAndIncrementRPM(ck.Key.ID, *ck.Key.MaxRPM) {
					writeError(w, model.ErrRateLimited("rate limit exceeded: requests per minute"))
					return
				}
			}
			if ck.Key.MaxRPD != nil {
				if !rl.CheckAndIncrementRPD(ck.Key.ID, *ck.Key.MaxRPD) {
					writeError(w, model.ErrRateLimited("rate limit exceeded: requests per day"))
					return
				}
			}

			// Hard budget check
			if ck.Key.MaxBudget != nil {
				if sa.CurrentSpend(ck.Key.ID) >= *ck.Key.MaxBudget {
					writeError(w, model.ErrBudgetExceeded("hard budget limit exceeded for this API key"))
					return
				}
			}

			// Inject key into context for downstream enforcement (model allowlist) and cost attribution
			ctx = context.WithValue(ctx, contextKeyAPIKey{}, ck)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RejectIssuedKeys protects configuration mutations from delegated model credentials.
func RejectIssuedKeys(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key := APIKeyFromContext(r.Context()); key != nil && key.Key.IssuerID != "" {
			model.WriteError(w, model.ErrForbidden("issued app keys cannot change model configuration"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
