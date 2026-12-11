package api_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

func TestElevenLabsTextToSpeech(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		rate := 0.00003
		voice := elevenLabsDeployment(cfg, "narrator", "eleven_v4")
		voice.CostPerCharacter = &rate
		cfg.ModelList = append(cfg.ModelList, voice, elevenLabsDeployment(cfg, "game-sfx", "eleven_text_to_sound_v3"))
	}, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Xi-Api-Key") != "elevenlabs-server-key" || r.Header.Get("Authorization") != "" {
			t.Error("upstream request used unexpected credentials")
		}
		var fields map[string]any
		if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
			t.Error(err)
		}
		text, _ := fields["text"].(string)
		if fields["model_id"] != "eleven_v4" || (text != "héllo 👋" && len(text) != 200000) ||
			fields["model"] != nil || fields["session_id"] != nil {
			t.Errorf("forwarded fields: %v", fields)
		}
		w.Header().Set("character-cost", "7")
		w.Header().Set("request-id", "req_fixture")
		switch r.URL.Path {
		case "/v1/text-to-speech/Voice123":
			if len(text) < 1000 && r.URL.RawQuery != "enable_logging=false&output_format=mp3_44100_128" {
				t.Errorf("query = %q", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "audio/mpeg")
			fmt.Fprint(w, "\x00\xffaudio")
		case "/v1/text-to-speech/Voice123/stream":
			w.Header().Set("Content-Type", "audio/mpeg")
			fmt.Fprint(w, "first")
			w.(http.Flusher).Flush()
			<-release
			fmt.Fprint(w, "second")
		case "/v1/text-to-speech/Voice123/with-timestamps":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"audio_base64":"AAAA","alignment":null}`)
		case "/v1/text-to-speech/Voice123/stream/with-timestamps":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, "{\"audio_base64\":\"AA\"}\n")
			w.(http.Flusher).Flush()
			<-release
			fmt.Fprint(w, "{\"audio_base64\":\"BB\"}\n")
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
	})

	team := f.create(t, "/admin/teams", `{"name":"voices"}`)
	app := f.create(t, "/admin/applications", fmt.Sprintf(`{"name":"voices","team_id":%.0f}`, team["id"]))
	keyPath := fmt.Sprintf("/admin/applications/%.0f/keys", app["id"])
	voiceKey := f.create(t, keyPath, `{"name":"narration","allowed_models":["narrator"]}`)["key"].(string)
	sfxKey := f.create(t, keyPath, `{"name":"sfx","allowed_models":["game-sfx"]}`)["key"].(string)
	const speech = `{"model":"narrator","text":"héllo 👋","session_id":"chapter-1"}`

	for _, tc := range []struct {
		name, path, input, key string
		status                 int
	}{
		{"no key", "/v1/text-to-speech/Voice123", speech, "", 401},
		{"model not allowed", "/v1/text-to-speech/Voice123", speech, sfxKey, 403},
		{"alias for another operation", "/v1/text-to-speech/Voice123", strings.Replace(speech, "narrator", "game-sfx", 1), sfxKey, 503},
		{"voice with punctuation", "/v1/text-to-speech/Voice-123", speech, voiceKey, 400},
		{"encoded slash in voice", "/v1/text-to-speech/Voice%2F..%2Fmodels", speech, voiceKey, 400},
		{"voice too long", "/v1/text-to-speech/" + strings.Repeat("a", 65), speech, voiceKey, 400},
		{"model_id from client", "/v1/text-to-speech/Voice123", `{"model":"narrator","text":"hi","model_id":"eleven_v3"}`, voiceKey, 400},
		{"unknown field", "/v1/text-to-speech/Voice123", `{"model":"narrator","text":"hi","voice_id":"x"}`, voiceKey, 400},
		{"missing text", "/v1/text-to-speech/Voice123", `{"model":"narrator","text":"  "}`, voiceKey, 400},
		{"deprecated latency query", "/v1/text-to-speech/Voice123?optimize_streaming_latency=3", speech, voiceKey, 400},
		{"credential query", "/v1/text-to-speech/Voice123?xi-api-key=leak", speech, voiceKey, 400},
		{"bad output format", "/v1/text-to-speech/Voice123?output_format=mp3%2F..", speech, voiceKey, 400},
		{"bad logging flag", "/v1/text-to-speech/Voice123?enable_logging=maybe", speech, voiceKey, 400},
		{"over the size limit", "/v1/text-to-speech/Voice123", `{"model":"narrator","text":"` + strings.Repeat("a", 600<<10) + `"}`, voiceKey, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, _, body := f.request(t, http.MethodPost, tc.path, tc.input, tc.key, false); status != tc.status {
				t.Errorf("status = %d, want %d: %s", status, tc.status, body)
			}
		})
	}
	req, _ := http.NewRequest(http.MethodPost, f.url+"/v1/text-to-speech/Voice123", strings.NewReader(speech))
	req.Header.Set("Authorization", "Bearer "+voiceKey)
	req.Header.Set("X-SLP-Mock-Responses", "true")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 400 {
		t.Fatalf("mock request was not refused: %v %v", resp, err)
	}
	if calls.Load() != 0 {
		t.Fatal("rejected requests reached upstream")
	}

	resp, body := requestMedia(t, f, "/v1/text-to-speech/Voice123?output_format=mp3_44100_128&enable_logging=false", speech, "application/json", voiceKey)
	if resp.StatusCode != 200 || string(body) != "\x00\xffaudio" || resp.Header.Get("character-cost") != "7" ||
		resp.Header.Get("request-id") != "req_fixture" || resp.Trailer.Get(accounting.ResponseCostHeader) != "0.00021" {
		t.Fatalf("speech: %d %v %q trailer=%v", resp.StatusCode, resp.Header, body, resp.Trailer)
	}
	record := getAccounting(t, f, resp.Header.Get("X-LLM-Accounting-ID"), voiceKey)
	usage := record.Attempts[0].AudioGeneration
	if usage == nil || usage.Operation != "text_to_speech" || usage.InputCharacters == nil || *usage.InputCharacters != 7 ||
		usage.CharacterCost == nil || *usage.CharacterCost != 7 || usage.RequestID != "req_fixture" ||
		record.Cost.Amount == nil || *record.Cost.Amount != "0.00021" || record.Cost.Source != "estimate" {
		t.Fatalf("speech accounting: %+v / %+v", record.Cost, usage)
	}
	if log := f.log(t, resp.Header.Get("X-Request-ID")); log.SessionID != "chapter-1" {
		t.Fatalf("session not attributed: %+v", log)
	}

	if resp, body := requestMedia(t, f, "/v1/text-to-speech/Voice123/with-timestamps", speech, "application/json", voiceKey); resp.StatusCode != 200 ||
		string(body) != `{"audio_base64":"AAAA","alignment":null}` || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("with-timestamps: %d %q", resp.StatusCode, body)
	}

	// Streams reach the client before the upstream finishes.
	for _, tc := range []struct{ path, first, rest string }{
		{"/v1/text-to-speech/Voice123/stream", "first", "second"},
		{"/v1/text-to-speech/Voice123/stream/with-timestamps", "{\"audio_base64\":\"AA\"}\n", "{\"audio_base64\":\"BB\"}\n"},
	} {
		req, _ := http.NewRequest(http.MethodPost, f.url+tc.path, strings.NewReader(speech))
		req.Header.Set("Authorization", "Bearer "+voiceKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %v %v", tc.path, resp, err)
		}
		reader := bufio.NewReader(resp.Body)
		first := make([]byte, len(tc.first))
		got := make(chan error, 1)
		go func() { _, err := io.ReadFull(reader, first); got <- err }()
		select {
		case err := <-got:
			if err != nil || string(first) != tc.first {
				t.Fatalf("%s first chunk = %q, %v", tc.path, first, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: first chunk was buffered", tc.path)
		}
		release <- struct{}{}
		rest, _ := io.ReadAll(reader)
		resp.Body.Close()
		if string(rest) != tc.rest {
			t.Fatalf("%s rest = %q", tc.path, rest)
		}
	}
	// eleven_v4 accepts up to 100,000 characters.
	long := `{"model":"narrator","text":"` + strings.Repeat("é", 100000) + `"}`
	if status, _, body := f.request(t, http.MethodPost, "/v1/text-to-speech/Voice123", long, voiceKey, false); status == 413 || status == 400 {
		t.Fatalf("100,000 characters rejected locally: %d %s", status, body)
	}
}

func TestElevenLabsTextToSpeechRejectsWrongContentType(t *testing.T) {
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		cfg.ModelList = append(cfg.ModelList, elevenLabsDeployment(cfg, "narrator", "eleven_flash_v2_5"))
	}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html>captive portal</html>")
	})
	status, headers, body := f.request(t, http.MethodPost, "/v1/text-to-speech/Voice123", `{"model":"narrator","text":"hi"}`, "master-only", false)
	if status != 502 || strings.Contains(string(body), "captive portal") {
		t.Fatalf("status=%d body=%s", status, body)
	}
	rec := getAccounting(t, f, headers.Get("X-LLM-Accounting-ID"), "master-only")
	if len(rec.Attempts) != 1 || rec.Attempts[0].Status != "failed" || rec.Cost.Amount != nil {
		t.Fatalf("failure accounting: %+v", rec)
	}
}
