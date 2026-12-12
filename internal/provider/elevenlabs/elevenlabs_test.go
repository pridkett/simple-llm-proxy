package elevenlabs

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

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

func TestCreditSubscription(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/user/subscription" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		switch r.Header.Get("xi-api-key") {
		case "good":
			fmt.Fprint(w, `{"tier":"creator","status":"active","character_count":41200,"character_limit":100000,
				"next_character_count_reset_unix":1797724800,"character_refresh_period":"monthly_period",
				"current_overage":{"amount":"0","currency":"usd"},"voice_limit":30}`)
		case "restricted":
			w.WriteHeader(http.StatusUnauthorized)
		case "moved":
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		default:
			fmt.Fprint(w, `{"tier":"creator"}`)
		}
	}))
	defer upstream.Close()
	meter := func(key string) provider.CreditMeterProvider {
		p, err := provider.Get("elevenlabs", provider.ProviderOptions{APIBase: upstream.URL + "/v1", APIKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return p.(provider.CreditMeterProvider)
	}
	sub, err := meter("good").CreditSubscription(context.Background())
	if err != nil || sub.Tier != "creator" || sub.Status != "active" || sub.Used != 41200 || sub.Limit != 100000 ||
		sub.ResetsAt == nil || !sub.ResetsAt.Equal(time.Unix(1797724800, 0)) || sub.RefreshPeriod != "monthly_period" ||
		sub.Overage == nil || sub.Overage.Currency != "usd" {
		t.Fatalf("subscription = %+v, %v", sub, err)
	}
	for key, want := range map[string]string{"restricted": "user read access", "moved": "HTTP 302", "partial": "lacks its credit counts"} {
		if _, err := meter(key).CreditSubscription(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error = %v, want %q", key, err, want)
		}
	}
}

func TestListVoicesFailures(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("xi-api-key") == "moved" {
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
			return
		}
		fmt.Fprint(w, `{"detail":"not a voice list"}`)
	}))
	defer upstream.Close()
	for _, tc := range []struct{ base, key, want string }{
		{upstream.URL + "/v1", "moved", "redirect"},
		{upstream.URL + "/v1", "malformed", "unreadable"},
		{upstream.URL + "/gateway", "any", "ending in /v1"},
	} {
		p, err := provider.Get("elevenlabs", provider.ProviderOptions{APIBase: tc.base, APIKey: tc.key})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.(provider.VoiceListProvider).ListVoices(context.Background(), nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", tc.key, err, tc.want)
		}
	}
}
