package mcp

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/pwagstro/simple_llm_proxy/internal/auth"
	"golang.org/x/oauth2"
)

const gatewayOrigin = "https://gateway.example.test"

type clientIssuer struct {
	url      string
	signer   jose.Signer
	verifier *auth.MCPOAuth
}

func newClientIssuer(t *testing.T) clientIssuer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		origin := "https://" + r.Host
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]string{"issuer": origin, "jwks_uri": origin + "/keys"})
		case "/keys":
			json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: pub, KeyID: "test"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(idp.Close)
	ctx := context.WithValue(t.Context(), oauth2.HTTPClient, idp.Client())
	provider, err := auth.NewOIDCProvider(ctx, idp.URL, "browser", "", gatewayOrigin+"/auth/callback", "")
	must(t, err)
	verifier, err := auth.NewMCPOAuth(ctx, provider.Provider, idp.URL, gatewayOrigin+"/auth/callback")
	must(t, err)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: priv}, new(jose.SignerOptions).WithType("at+jwt").WithHeader("kid", "test"))
	must(t, err)
	return clientIssuer{idp.URL, signer, verifier}
}

func (i clientIssuer) token(t *testing.T, subject, path, scope string) string {
	t.Helper()
	raw, err := jwt.Signed(i.signer).Claims(jwt.Claims{Issuer: i.url, Subject: subject, Audience: jwt.Audience{gatewayOrigin + path}, Expiry: jwt.NewNumericDate(time.Now().Add(time.Hour))}).Claims(map[string]any{"scope": scope}).Serialize()
	must(t, err)
	return raw
}
