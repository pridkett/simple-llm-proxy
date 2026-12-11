package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

func TestElevenLabsVoiceDesign(t *testing.T) {
	const preview = `{"previews":[{"audio_base_64":"UFJFVklFV0FVRElP","generated_voice_id":"gen_1","media_type":"audio/mpeg","duration_secs":4.2}],"text":"Hello"}`
	var calls atomic.Int32
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		cfg.GeneralSettings.BodySnippetLimit = 4096
		cfg.ModelList = append(cfg.ModelList, elevenLabsDeployment(cfg, "designer", "eleven_ttv_v3"))
	}, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var fields map[string]any
		_ = json.NewDecoder(r.Body).Decode(&fields)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/text-to-voice/design":
			if fields["model_id"] != "eleven_ttv_v3" || fields["reference_audio_base64"] != "UkVGRVJFTkNFQVVESU8=" || fields["model"] != nil {
				t.Errorf("design request: %v", fields)
			}
			fmt.Fprint(w, preview)
		case "/v1/text-to-voice":
			if fields["model_id"] != nil || fields["generated_voice_id"] != "gen_1" || fields["voice_name"] != "Ranger" {
				t.Errorf("create request: %v", fields)
			}
			fmt.Fprint(w, `{"voice_id":"NewVoice1","name":"Ranger"}`)
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
	})
	team := f.create(t, "/admin/teams", `{"name":"design"}`)
	app := f.create(t, "/admin/applications", fmt.Sprintf(`{"name":"design","team_id":%.0f}`, team["id"]))
	key := f.create(t, fmt.Sprintf("/admin/applications/%.0f/keys", app["id"]), `{"name":"designer","allowed_models":["designer"]}`)["key"].(string)

	const design = `{"model":"designer","voice_description":"A weathered forest ranger with a low, calm voice","reference_audio_base64":"UkVGRVJFTkNFQVVESU8="}`
	const create = `{"model":"designer","voice_name":"Ranger","voice_description":"A weathered forest ranger with a low, calm voice","generated_voice_id":"gen_1"}`
	for _, tc := range []struct {
		name, path, input, key string
		status                 int
	}{
		{"missing description", "/v1/text-to-voice/design", `{"model":"designer"}`, key, 400},
		{"client model_id", "/v1/text-to-voice/design", strings.Replace(design, `"model":"designer"`, `"model":"designer","model_id":"eleven_ttv_v3"`, 1), key, 400},
		{"unknown field", "/v1/text-to-voice/design", strings.Replace(design, `"model":"designer"`, `"model":"designer","voice_id":"x"`, 1), key, 400},
		{"app key saving a voice", "/v1/text-to-voice", create, key, 403},
		{"save without generated voice", "/v1/text-to-voice", `{"model":"designer","voice_name":"Ranger","voice_description":"A weathered ranger with a calm voice"}`, "master-only", 400},
		{"save with a query", "/v1/text-to-voice?output_format=mp3_44100_128", create, "master-only", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, _, body := f.request(t, http.MethodPost, tc.path, tc.input, tc.key, false); status != tc.status {
				t.Errorf("status = %d, want %d: %s", status, tc.status, body)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatal("rejected requests reached upstream")
	}

	resp, body := requestMedia(t, f, "/v1/text-to-voice/design?output_format=mp3_44100_128", design, "application/json", key)
	if resp.StatusCode != 200 || string(body) != preview {
		t.Fatalf("design: %d %s", resp.StatusCode, body)
	}
	record := getAccounting(t, f, resp.Header.Get("X-LLM-Accounting-ID"), key)
	if usage := record.Attempts[0].AudioGeneration; usage == nil || usage.Operation != "voice_design" || record.Cost.Amount != nil {
		t.Fatalf("design accounting: %+v", record)
	}
	log := f.log(t, resp.Header.Get("X-Request-ID"))
	if dump := fmt.Sprintf("%+v %v", log, deref(log.ReqBodySnippet)); strings.Contains(dump, "UkVGRVJFTkNF") || strings.Contains(dump, "UFJFVklFVw") {
		t.Fatalf("base64 audio reached the request log: %s", dump)
	}

	if status, _, body := f.request(t, http.MethodPost, "/v1/text-to-voice", create, "master-only", false); status != 200 || !strings.Contains(string(body), "NewVoice1") {
		t.Fatalf("create: %d %s", status, body)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
