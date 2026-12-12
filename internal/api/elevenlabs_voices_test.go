package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

// ADR 025 §10: application keys can find a voice_id without seeing account data.
func TestElevenLabsVoices(t *testing.T) {
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		other := elevenLabsDeployment(cfg, "other-narrator", "eleven_v4")
		other.LiteLLMParams.APIKey = "other-account-key"
		restricted := elevenLabsDeployment(cfg, "restricted", "eleven_v4")
		restricted.LiteLLMParams.APIKey = "restricted-key"
		cfg.ModelList = append(cfg.ModelList, elevenLabsDeployment(cfg, "narrator", "eleven_v4"),
			elevenLabsDeployment(cfg, "changer", "eleven_voice_changer_v2"),
			elevenLabsDeployment(cfg, "game-sfx", "eleven_text_to_sound_v3"), other, restricted)
	}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v2/voices" || r.Header.Get("Authorization") != "" || r.URL.Query().Has("model") {
			t.Errorf("unexpected upstream request %s %s", r.Method, r.URL)
		}
		switch {
		case r.Header.Get("xi-api-key") == "restricted-key":
			w.WriteHeader(http.StatusUnauthorized)
			return
		case r.URL.Query().Get("voice_type") == "bogus":
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		fmt.Fprintf(w, `{"voices":[{"voice_id":"Voice123","name":%q,"category":"premade","description":"Warm",
			"labels":{"accent":"british"},"preview_url":"https://example.com/v.mp3",
			"verified_languages":[{"language":"en","model_id":"eleven_v4"}],
			"samples":[{"sample_id":"private-sample"}],"sharing":{"whitelisted_emails":["private@example.com"]},
			"permission_on_resource":"admin"}],"has_more":true,"next_page_token":"next","total_count":12}`,
			r.Header.Get("xi-api-key")+"?"+r.URL.RawQuery)
	})
	team := f.create(t, "/admin/teams", `{"name":"voices"}`)
	app := f.create(t, "/admin/applications", fmt.Sprintf(`{"name":"voices","team_id":%.0f}`, team["id"]))
	newKey := func(models string) string {
		return f.create(t, fmt.Sprintf("/admin/applications/%.0f/keys", app["id"]), `{"name":"k","allowed_models":[`+models+`]}`)["key"].(string)
	}
	// Two aliases of one account are not ambiguous.
	voiceKey, sfxKey, changerKey := newKey(`"narrator","changer"`), newKey(`"game-sfx"`), newKey(`"changer"`)

	for _, tc := range []struct {
		name, query, key string
		status           int
		want             string // the upstream credential and query, or part of the error
	}{
		{"no key", "", "", 401, ""},
		{"no voice model", "", sfxKey, 403, "no ElevenLabs"},
		{"model not allowed", "?model=other-narrator", voiceKey, 403, "model not allowed"},
		{"not a voice model", "?model=game-sfx", "master-only", 404, "game-sfx"},
		{"several accounts", "", "master-only", 400, "changer, narrator, other-narrator, restricted"},
		{"one account", "", voiceKey, 200, "elevenlabs-server-key?"},
		{"voice changer", "", changerKey, 200, "elevenlabs-server-key?"},
		{"named account", "?model=other-narrator", "master-only", 200, "other-account-key?"},
		{"search", "?search=old+man&language=en&language=fr&page_size=5", voiceKey, 200, "elevenlabs-server-key?language=en&language=fr&page_size=5&search=old+man"},
		{"unknown parameter", "?xi_api_key=x", voiceKey, 400, "unsupported query parameter"},
		{"repeated parameter", "?search=a&search=b", voiceKey, 400, "too many times"},
		{"page size", "?page_size=101", voiceKey, 400, "page_size"},
		{"upstream validation", "?voice_type=bogus", voiceKey, 422, "HTTP 422"},
		{"upstream permission", "?model=restricted", "master-only", 502, "voices read access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := f.request(t, "GET", "/v2/voices"+tc.query, "", tc.key, false)
			if status != tc.status {
				t.Fatalf("status %d, want %d: %s", status, tc.status, body)
			}
			if status != http.StatusOK {
				if !strings.Contains(string(body), tc.want) {
					t.Errorf("error %s lacks %q", body, tc.want)
				}
				return
			}
			if strings.Contains(string(body), "private") || strings.Contains(string(body), "permission_on_resource") {
				t.Errorf("account details exposed: %s", body)
			}
			var page struct {
				Voices []struct {
					VoiceID string            `json:"voice_id"`
					Name    string            `json:"name"`
					Labels  map[string]string `json:"labels"`
				} `json:"voices"`
				HasMore bool   `json:"has_more"`
				Next    string `json:"next_page_token"`
				Total   int    `json:"total_count"`
			}
			if err := json.Unmarshal(body, &page); err != nil || len(page.Voices) != 1 || !page.HasMore || page.Next != "next" || page.Total != 12 {
				t.Fatalf("page %s (%v)", body, err)
			}
			if v := page.Voices[0]; v.VoiceID != "Voice123" || v.Name != tc.want || v.Labels["accent"] != "british" {
				t.Errorf("voice %+v, want name %q", v, tc.want)
			}
		})
	}
}
