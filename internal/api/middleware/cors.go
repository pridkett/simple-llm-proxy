package middleware

import "net/http"

// CORS returns middleware that adds CORS headers for the frontend dev server.
func CORS(allowedOrigins []string) func(http.Handler) http.Handler {
	originSet := make(map[string]bool, len(allowedOrigins))
	for _, o := range allowedOrigins {
		originSet[o] = true
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin != "" && (len(originSet) == 0 || originSet[origin]) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Api-Key, X-Goog-Api-Key, X-Goog-Api-Client, Api-Revision, Last-Event-ID, Anthropic-Version, Anthropic-Beta, Anthropic-Dangerous-Direct-Browser-Access, X-Session-ID, X-Request-ID, X-LLM-Include-Accounting, X-SLP-Mock-Responses, X-SLP-Mock-Fast, X-SLP-Mock-Retention-Minutes")
				w.Header().Set("Access-Control-Expose-Headers", "X-Request-ID, X-LLM-Accounting-ID, X-LLM-Accounting-State, X-LLM-Accounting-Coverage, X-LLM-Cost-USD, X-LLM-Cost-Source, x-litellm-response-cost, x-litellm-total-tokens, character-cost, song-id, X-SLP-Mock-Status, X-SLP-Mock-ID")
				w.Header().Set("Access-Control-Max-Age", "86400")
			}

			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
