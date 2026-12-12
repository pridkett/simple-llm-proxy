package api_test

import (
	"fmt"
	"net/http"
	"regexp"
	"testing"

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
