package elevenlabs

import (
	"regexp"
	"strings"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

func TestCreditAccountFingerprint(t *testing.T) {
	account := func(base, key string) string {
		p, err := provider.Get("elevenlabs", provider.ProviderOptions{APIBase: base, APIKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return p.(provider.CreditAccountProvider).CreditAccount()
	}
	a := account("", "sk_secret_value")
	if !regexp.MustCompile(`^el_[0-9a-f]{12}$`).MatchString(a) || strings.Contains(a, "secret") {
		t.Fatalf("fingerprint %q", a)
	}
	if account("https://api.elevenlabs.io/v1/", "sk_secret_value") != a {
		t.Error("the default base URL, spelled out, is the same account")
	}
	if account("", "sk_other_value") == a || account("https://api.eu.residency.elevenlabs.io/v1", "sk_secret_value") == a {
		t.Error("a different key or base URL must be a different account")
	}
}
