package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestMCPConfiguration(t *testing.T) {
	t.Setenv("TEST_MCP_SHARED_KEY", "a-secret")
	t.Setenv("TEST_MCP_CREDENTIAL_KEY", base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	const valid = `
oidc_settings:
  issuer_url: https://identity.example.test
mcp:
  credential_key: os.environ/TEST_MCP_CREDENTIAL_KEY
  servers:
    personal:
      url: https://personal.example.test/mcp
      credential_scope: user
      allowed_user_ids: [subject]
    shared:
      url: https://shared.example.test/mcp
      credential_scope: shared
      credential_header: x-api-key
      shared_key: os.environ/TEST_MCP_SHARED_KEY
      allowed_app_key_ids: [42]
`
	cfg, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MCP.Servers["shared"].Header != "X-Api-Key" ||
		cfg.MCP.Servers["shared"].SharedKey != "a-secret" ||
		cfg.MCP.Servers["personal"].Header != "Authorization" ||
		cfg.MCP.CredentialKey[0] != 'k' {
		t.Fatal("MCP defaults or environment expansion were not applied")
	}
	for _, test := range []struct{ original, replacement string }{
		{"https://shared.example.test/mcp", "http://shared.example.test/mcp"},
		{"https://shared.example.test/mcp", "https://name:secret@shared.example.test/mcp"},
		{"https://shared.example.test/mcp", "https://shared.example.test/mcp?key=secret"},
		{"x-api-key", "Mcp-Session-Id"},
		{"os.environ/TEST_MCP_SHARED_KEY", "inline-secret"},
		{"allowed_user_ids: [subject]", "allowed_app_key_ids: [42]"},
		{"allowed_user_ids: [subject]", "allowed_usr_ids: [subject]"},
		{"allowed_app_key_ids: [42]", "allowed_app_key_ids: [0]"},
	} {
		t.Run(test.replacement, func(t *testing.T) {
			input := strings.Replace(valid, test.original, test.replacement, 1)
			if _, err := Parse([]byte(input)); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("expected a redacted validation error, got %v", err)
			}
		})
	}
}

func TestMCPContainerRegistration(t *testing.T) {
	const settings = `mcp:
  servers:
    time:
      container:
        image: example/time@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
        command: [/usr/bin/time-server]
      credential_scope: none
`
	if _, err := Parse([]byte(settings)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ from, to string }{
		{"example/time@sha256:" + strings.Repeat("a", 64), "example/time:latest"},
		{"example/time@", "--option@"},
		{"/usr/bin/time-server", "relative"},
		{"credential_scope:", "url: https://example.org/mcp\n      credential_scope:"},
		{"credential_scope:", "credential_header: X-Api-Key\n      credential_scope:"},
		{"command:", "privileged: true\n        command:"},
	} {
		if _, err := Parse([]byte(strings.Replace(settings, tc.from, tc.to, 1))); err == nil {
			t.Errorf("accepted invalid registration with %q", tc.to)
		}
	}
}

func TestGatewayOAuthRequiresOIDC(t *testing.T) {
	const cfg = `mcp: {gateway_oauth: true}
oidc_settings: {issuer_url: https://identity.example.org, redirect_url: https://proxy.example.org/auth/callback, client_id: browser}
`
	parsed, err := Parse([]byte(cfg))
	if err != nil || !parsed.MCP.GatewayOAuth || parsed.MCP.Management.OAuth {
		t.Fatalf("gateway-only OAuth config: %v", err)
	}
	for _, setting := range []string{"https://identity.example.org", "https://proxy.example.org/auth/callback", "browser"} {
		if _, err := Parse([]byte(strings.Replace(cfg, setting, "''", 1))); err == nil {
			t.Errorf("accepted missing %s", setting)
		}
	}
}
