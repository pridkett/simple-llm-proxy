// Package mcp exposes registered MCP servers through an authenticated HTTP relay.
package mcp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"
	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/auth"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/keystore"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

const tokenPrefix = "sk-mcp-"

type registration struct {
	config.MCPServer
	binding string
	path    string
}

type gateway struct {
	servers      map[string]registration
	keys         storage.Storage
	connections  storage.MCPStore
	oauthStore   storage.MCPOAuthStore
	clientOAuth  *auth.MCPOAuth
	oauth        oauthState
	limiter      *keystore.RateLimiter
	credentials  cipher.AEAD
	sessions     cipher.AEAD
	managedSlots chan struct{}
	transport    http.RoundTripper
}

func Register(mux chi.Router, cfg *config.Config, store storage.Storage, sm *scs.SessionManager, limiter *keystore.RateLimiter, provider *auth.OIDCProvider) {
	// Expose an empty list in the dashboard when the registry is disabled.
	if store == nil {
		return
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.ResponseHeaderTimeout = 30 * time.Second
	transport.MaxResponseHeaderBytes = 64 << 10
	g := newGateway(cfg, store, limiter, transport)
	if cfg.MCP.GatewayOAuth && provider != nil {
		g.clientOAuth = provider.MCP
	}
	g.register(mux, sm, cfg.LocalAdmin)
}

func (g *gateway) register(mux chi.Router, sm *scs.SessionManager, localAdmin config.LocalAdminSettings) {
	if g.clientOAuth != nil {
		mux.Get(gatewayMetadataPrefix+"/mcp/{server}", func(w http.ResponseWriter, r *http.Request) {
			server, ok := g.servers[chi.URLParam(r, "server")]
			if !ok || len(server.AllowedUserIDs) == 0 {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, http.StatusOK, g.clientOAuth.Metadata(server.path, auth.MCPGatewayScope))
		})
	}
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		mux.MethodFunc(method, "/mcp/{server}", g.relay)
	}
	mux.Route("/api/mcp/connections", func(r chi.Router) {
		r.Use(middleware.BrowserAuth(g.keys, sm, localAdmin)...)
		r.Use(http.NewCrossOriginProtection().Handler)
		r.Get("/", g.list)
		r.Get("/{server}", g.connection)
		r.Put("/{server}", g.saveKey)
		r.Delete("/{server}", g.disconnect)
		r.Post("/{server}/token", g.mintToken)
		r.Delete("/{server}/token", g.revokeToken)
	})
	mux.Route("/api/mcp/oauth", func(r chi.Router) { g.registerOAuth(r, sm) })
}

func newGateway(cfg *config.Config, store storage.Storage, limiter *keystore.RateLimiter, transport http.RoundTripper) *gateway {
	connections, _ := store.(storage.MCPStore)
	oauthStore, _ := store.(storage.MCPOAuthStore)
	var sessionKey [32]byte
	rand.Read(sessionKey[:])
	g := &gateway{
		servers: make(map[string]registration, len(cfg.MCP.Servers)),
		keys:    store, connections: connections, limiter: limiter, oauthStore: oauthStore,
		oauth:       oauthState{pending: make(map[string]pendingOAuth)},
		credentials: newAEAD(cfg.MCP.CredentialKey), sessions: newAEAD(sessionKey),
		transport: transport, managedSlots: make(chan struct{}, 4),
	}
	for name, server := range cfg.MCP.Servers {
		// Reusing an alias for another resource, header, or identity namespace
		// must not reuse the previous registration's personal credentials.
		binding := digest(strings.Join([]string{name, server.URL, server.Scope, server.Header, cfg.OIDCSettings.IssuerURL}, "\x00"))
		if server.Container != nil {
			settings, _ := json.Marshal(server.Container)
			binding = digest(binding + string(settings))
		}
		if server.OAuth != nil {
			settings, _ := json.Marshal(server.OAuth)
			binding = digest(binding + string(settings))
		}
		g.servers[name] = registration{MCPServer: server, binding: binding, path: "/mcp/" + name}
	}
	return g
}

func newAEAD(key [32]byte) cipher.AEAD {
	block, _ := aes.NewCipher(key[:]) // AES-256 uses a fixed 32-byte key.
	aead, _ := cipher.NewGCMWithRandomNonce(block)
	return aead
}

func digest(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}

type admission struct {
	actor      string
	credential string
	generation string
}

func (g *gateway) authorize(w http.ResponseWriter, r *http.Request, server registration) (admission, bool) {
	var caller admission
	var userID string
	token, ok := bearer(r)
	if !ok {
		g.unauthorized(w, server)
		return caller, false
	}
	if !strings.HasPrefix(token, "sk-app-") {
		caller, userID, ok = g.authorizeUser(w, r, server, token)
		if !ok {
			return caller, false
		}
	} else {
		key, err := g.keys.GetAPIKeyByHash(r.Context(), digest(token))
		if err != nil {
			fail(w, 500, "storage_error", "Could not check MCP access.")
			return caller, false
		}
		if key == nil || !key.IsUsableAt(time.Now()) {
			g.unauthorized(w, server)
			return caller, false
		}
		if server.Scope == "user" || !slices.Contains(server.AllowedAppKeyIDs, key.ID) {
			fail(w, 403, "access_denied", "This application key is not granted access to the server.")
			return caller, false
		}
		if (key.MaxRPM != nil && !g.limiter.CheckAndIncrementRPM(key.ID, *key.MaxRPM)) ||
			(key.MaxRPD != nil && !g.limiter.CheckAndIncrementRPD(key.ID, *key.MaxRPD)) {
			fail(w, 429, "rate_limit_exceeded", "Application key request limit exceeded.")
			return caller, false
		}
		caller.actor = "key:" + strconv.FormatInt(key.ID, 10)
		caller.generation = digest(token)
	}
	if server.OAuth != nil {
		if g.oauthStore == nil {
			fail(w, 503, "storage_unavailable", "MCP connection storage is unavailable.")
			return caller, false
		}
		token, generation, err := g.oauthAccessToken(r.Context(), server, oauthOwner(server, userID))
		if err != nil {
			if errors.Is(err, errOAuthConnect) {
				fail(w, 403, "connection_required", "Connect the upstream OAuth account in MCP Connections.")
			} else {
				fail(w, 502, "oauth_refresh_failed", "Could not obtain an upstream OAuth access token.")
			}
			return caller, false
		}
		caller.credential = token
		caller.generation = digest(caller.generation + generation)
	} else if server.Scope == "shared" {
		caller.credential = server.SharedKey
		caller.generation = digest(caller.generation + server.SharedKey)
	}
	return caller, true
}

func (g *gateway) authorizeUser(w http.ResponseWriter, r *http.Request, server registration, token string) (admission, string, bool) {
	var caller admission
	var userID string
	var connection *storage.MCPConnection
	var err error
	if strings.HasPrefix(token, tokenPrefix) {
		if g.connections != nil {
			connection, err = g.connections.GetMCPConnectionByToken(r.Context(), server.binding, digest(token), time.Now().Unix())
		}
		if err != nil {
			fail(w, 500, "storage_error", "Could not check MCP access.")
			return caller, "", false
		}
		if connection == nil {
			g.unauthorized(w, server)
			return caller, "", false
		}
		userID = connection.UserID
		caller.generation = digest(token)
	} else {
		if !g.offersOAuth(server) {
			g.unauthorized(w, server)
			return caller, "", false
		}
		subject, scopes, valid := g.clientOAuth.VerifyResource(r.Context(), token, server.path)
		if !valid {
			g.unauthorized(w, server)
			return caller, "", false
		}
		if !slices.Contains(scopes, auth.MCPGatewayScope) {
			w.Header().Set("WWW-Authenticate", g.challenge(server)+`, error="insufficient_scope"`)
			fail(w, 403, "insufficient_scope", "Gateway invocation scope is required.")
			return caller, "", false
		}
		userID = subject
		// A refreshed access token can resume this subject's upstream session.
		caller.generation = digest("oauth:" + subject)
	}
	if !slices.Contains(server.AllowedUserIDs, userID) {
		fail(w, 403, "access_denied", "This user is not granted access to the server.")
		return caller, "", false
	}
	caller.actor = "user:" + userID
	if server.Scope == "user" && server.OAuth == nil {
		if connection == nil && g.connections != nil {
			connection, err = g.connections.GetMCPConnection(r.Context(), server.binding, userID)
			if err != nil {
				fail(w, 500, "storage_error", "Could not check MCP connection.")
				return caller, "", false
			}
		}
		if connection == nil || len(connection.Ciphertext) == 0 {
			fail(w, 403, "connection_required", "Connect your upstream account in MCP Connections.")
			return caller, "", false
		}
		key, err := g.credentials.Open(nil, nil, connection.Ciphertext, credentialBinding(server, userID))
		if err != nil {
			fail(w, 403, "connection_required", "Replace your upstream key in MCP Connections.")
			return caller, "", false
		}
		caller.credential = string(key)
		caller.generation = digest(caller.generation + string(connection.Ciphertext))
	}
	return caller, userID, true
}

func credentialBinding(server registration, userID string) []byte {
	return []byte(server.binding + "\x00" + userID)
}

func bearer(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	var encoded string
	var bytes int
	switch {
	case strings.HasPrefix(token, "sk-app-"):
		encoded, bytes = strings.TrimPrefix(token, "sk-app-"), 24
	case strings.HasPrefix(token, tokenPrefix):
		encoded, bytes = strings.TrimPrefix(token, tokenPrefix), 32
	default:
		return token, len(token) <= 16<<10 && strings.Count(token, ".") == 2
	}
	if len(encoded) != bytes*2 {
		return "", false
	}
	_, err := hex.DecodeString(encoded)
	return token, err == nil
}

const gatewayMetadataPrefix = "/.well-known/oauth-protected-resource"

func (g *gateway) offersOAuth(server registration) bool {
	return g.clientOAuth != nil && len(server.AllowedUserIDs) > 0
}

func (g *gateway) challenge(server registration) string {
	if g.offersOAuth(server) {
		return fmt.Sprintf("Bearer resource_metadata=%q, scope=%q", g.clientOAuth.Origin+gatewayMetadataPrefix+server.path, auth.MCPGatewayScope)
	}
	return `Bearer realm="mcp"`
}

func (g *gateway) unauthorized(w http.ResponseWriter, server registration) {
	w.Header().Set("WWW-Authenticate", g.challenge(server))
	fail(w, 401, "invalid_gateway_token", "A valid MCP gateway or application bearer token is required.")
}

func fail(w http.ResponseWriter, status int, code, message string) {
	body := map[string]string{"code": code, "message": message}
	if code == "connection_required" {
		body["setup_url"] = "/#/mcp"
	}
	writeJSON(w, status, map[string]any{"error": body})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
