package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

// ADR 027: the credits ElevenLabs reports are priced ahead of local evidence.
func TestElevenLabsCreditPricing(t *testing.T) {
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		credit, character, second := 0.0002, 0.001, 0.0025
		narrator := elevenLabsDeployment(cfg, "narrator", "eleven_flash_v2_5")
		narrator.CostPerCredit, narrator.CostPerCharacter = &credit, &character
		sfx := elevenLabsDeployment(cfg, "sfx", "eleven_text_to_sound_v3")
		sfx.CostPerCredit, sfx.AudioCostPerSecond = &credit, &second
		cfg.ModelList = append(cfg.ModelList, narrator, sfx)
	}, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/text-to-speech/Credited":
			// Flash is discounted: 11 characters bill 6 credits.
			w.Header().Set("character-cost", "6")
		case "/v1/sound-generation":
			w.Header().Set("character-cost", "100")
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		fmt.Fprint(w, "mp3")
	})
	fingerprint := regexp.MustCompile(`^el_[0-9a-f]{12}$`)
	var accounts []string
	for _, tc := range []struct {
		name, path, body, header        string
		unit, quantity, amount, warning string
	}{
		{"reported credits", "/v1/text-to-speech/Credited", `{"model":"narrator","text":"Hello there"}`, "6", "credit", "6", "0.0012", ""},
		{"no credits reported", "/v1/text-to-speech/Silent", `{"model":"narrator","text":"Hello there"}`, "", "character", "11", "0.011", "ElevenLabs reported no credits; priced from local evidence"},
		{"credits outrank duration", "/v1/sound-generation", `{"model":"sfx","text":"rain","duration_seconds":2.5}`, "100", "credit", "100", "0.02", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := requestMedia(t, f, tc.path, tc.body, "application/json", "master-only")
			if resp.StatusCode != http.StatusOK || resp.Header.Get("character-cost") != tc.header {
				t.Fatalf("status %d, character-cost %q", resp.StatusCode, resp.Header.Get("character-cost"))
			}
			record := getAccounting(t, f, resp.Header.Get("X-LLM-Accounting-ID"), "master-only")
			a := record.Attempts[0]
			basis := a.Cost.AudioBasis
			if basis == nil || basis.Unit != tc.unit || basis.Quantity != tc.quantity || basis.Rate != map[string]string{"credit": "0.0002", "character": "0.001"}[tc.unit] ||
				record.Cost.Amount == nil || *record.Cost.Amount != tc.amount || record.Cost.Source != "estimate" {
				t.Fatalf("cost %+v, basis %+v", record.Cost, basis)
			}
			usage := a.AudioGeneration
			if usage == nil || !fingerprint.MatchString(usage.Account) || usage.USDPerCredit == nil || *usage.USDPerCredit != "0.0002" {
				t.Fatalf("evidence %+v", usage)
			}
			accounts = append(accounts, usage.Account)
			hasWarning := false
			for _, w := range a.Warnings {
				hasWarning = hasWarning || w == tc.warning
			}
			if tc.warning != "" && !hasWarning {
				t.Errorf("warnings %v lack %q", a.Warnings, tc.warning)
			}
		})
	}
	for _, account := range accounts {
		if account != accounts[0] {
			t.Errorf("deployments sharing one credential report different accounts: %v", accounts)
		}
	}
}

// ADR 027 §5: each account's meter sits next to the credits the proxy recorded.
func TestElevenLabsCreditReconciliation(t *testing.T) {
	resetsAt := time.Now().UTC().AddDate(0, 0, 10).Truncate(time.Second)
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		credit := 0.0002
		narrator := elevenLabsDeployment(cfg, "narrator", "eleven_flash_v2_5")
		narrator.CostPerCredit = &credit
		sfx := elevenLabsDeployment(cfg, "sfx", "eleven_text_to_sound_v3")
		sfx.CostPerCredit = &credit
		restricted := elevenLabsDeployment(cfg, "restricted", "eleven_v3")
		restricted.LiteLLMParams.APIKey = "restricted-key"
		cfg.ModelList = append(cfg.ModelList, narrator, sfx, restricted)
	}, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/user/subscription":
			if r.Header.Get("xi-api-key") != "elevenlabs-server-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprintf(w, `{"tier":"creator","status":"active","character_count":1000,"character_limit":100000,
				"next_character_count_reset_unix":%d,"character_refresh_period":"monthly_period",
				"current_overage":{"amount":"0","currency":"usd"}}`, resetsAt.Unix())
			return
		case "/v1/text-to-speech/Voice1":
			w.Header().Set("character-cost", "6")
		case "/v1/sound-generation":
			w.Header().Set("character-cost", "100")
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		fmt.Fprint(w, "mp3")
	})
	for _, call := range []struct{ path, body string }{
		{"/v1/text-to-speech/Voice1", `{"model":"narrator","text":"Hello there"}`},
		{"/v1/sound-generation", `{"model":"sfx","text":"rain","duration_seconds":2}`},
	} {
		resp, _ := requestMedia(t, f, call.path, call.body, "application/json", "master-only")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", call.path, resp.StatusCode)
		}
		getAccounting(t, f, resp.Header.Get("X-LLM-Accounting-ID"), "master-only")
	}

	if status, _, _ := f.request(t, "GET", "/admin/elevenlabs/credits", "", "", false); status == http.StatusOK {
		t.Fatal("credits report served without an admin session")
	}
	status, _, body := f.request(t, "GET", "/admin/elevenlabs/credits", "", "", true)
	if status != http.StatusOK {
		t.Fatalf("credits report: %d %s", status, body)
	}
	var report struct {
		Accounts []struct {
			Account      string
			Models       []string
			Error        string
			Subscription *struct {
				Tier             string
				CreditsUsed      int64      `json:"credits_used"`
				CreditsRemaining int64      `json:"credits_remaining"`
				PeriodStart      *time.Time `json:"period_start"`
				PeriodResetsAt   *time.Time `json:"period_resets_at"`
			}
			Proxy struct {
				Since           time.Time
				Calls           int64
				CreditedCalls   int64 `json:"credited_calls"`
				Credits         int64
				EstimatedUSD    string   `json:"estimated_usd"`
				ShareOfUsed     *float64 `json:"share_of_used"`
				RecordsComplete bool     `json:"records_complete"`
			}
		}
	}
	if err := json.Unmarshal(body, &report); err != nil || len(report.Accounts) != 2 {
		t.Fatalf("report %s: %v", body, err)
	}
	var shared, denied = report.Accounts[0], report.Accounts[1]
	if len(shared.Models) != 2 {
		shared, denied = denied, shared
	}
	if fmt.Sprint(shared.Models) != "[narrator sfx]" || shared.Error != "" || shared.Subscription == nil ||
		shared.Subscription.Tier != "creator" || shared.Subscription.CreditsUsed != 1000 || shared.Subscription.CreditsRemaining != 99000 ||
		shared.Subscription.PeriodStart == nil || !shared.Subscription.PeriodStart.Equal(resetsAt.AddDate(0, -1, 0)) ||
		!shared.Proxy.Since.Equal(resetsAt.AddDate(0, -1, 0)) {
		t.Fatalf("shared account: %+v / %+v", shared, shared.Subscription)
	}
	if p := shared.Proxy; p.Calls != 2 || p.CreditedCalls != 2 || p.Credits != 106 || p.EstimatedUSD != "0.0212" ||
		p.ShareOfUsed == nil || *p.ShareOfUsed != 0.106 || !p.RecordsComplete {
		t.Fatalf("shared proxy totals: %+v", p)
	}
	if fmt.Sprint(denied.Models) != "[restricted]" || !strings.Contains(denied.Error, "user read access") ||
		denied.Subscription != nil || denied.Proxy.Calls != 0 || denied.Proxy.ShareOfUsed != nil {
		t.Fatalf("restricted account: %+v", denied)
	}
	if strings.Contains(string(body), "elevenlabs-server-key") || strings.Contains(string(body), "restricted-key") {
		t.Fatal("credits report exposed an API key")
	}
}
