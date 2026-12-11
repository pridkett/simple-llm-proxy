package api_test

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

func TestElevenLabsVoiceChanger(t *testing.T) {
	var calls atomic.Int32
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		cfg.ModelList = append(cfg.ModelList, elevenLabsDeployment(cfg, "changer", "eleven_voice_changer_v2"))
	}, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/voice-changer/Voice123" && r.URL.Path != "/v1/voice-changer/Voice123/stream" {
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			return
		}
		file, header, err := r.FormFile("audio")
		if err != nil {
			t.Error(err)
			return
		}
		audio, _ := io.ReadAll(file)
		if fmt.Sprint(r.MultipartForm.Value) != "map[model_id:[eleven_voice_changer_v2] pitch_shift_semitones:[-2] voice_changer_mode:[singing]]" ||
			string(audio) != "RIFFvoice" || header.Filename != "take.wav" || r.URL.Query().Get("output_format") != "mp3_44100_128" {
			t.Errorf("voice changer request: %s %v %q %s", r.URL, r.MultipartForm.Value, audio, header.Filename)
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		fmt.Fprint(w, "changed")
	})
	build := func(fileField string, extra ...string) (string, string) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("model", "changer")
		_ = mw.WriteField("voice_changer_mode", "singing")
		_ = mw.WriteField("pitch_shift_semitones", "-2")
		for i := 0; i+1 < len(extra); i += 2 {
			_ = mw.WriteField(extra[i], extra[i+1])
		}
		part, _ := mw.CreateFormFile(fileField, "take.wav")
		_, _ = part.Write([]byte("RIFFvoice"))
		_ = mw.Close()
		return body.String(), mw.FormDataContentType()
	}
	for _, tc := range []struct {
		name, path, field string
		extra             []string
	}{
		{"file under the STT field name", "/v1/voice-changer/Voice123", "file", nil},
		{"client model_id", "/v1/voice-changer/Voice123", "audio", []string{"model_id", "eleven_english_sts_v2"}},
		{"unknown field", "/v1/voice-changer/Voice123", "audio", []string{"source_url", "https://example.com"}},
		{"voice with punctuation", "/v1/voice-changer/Voice.123", "audio", nil},
		{"deprecated latency query", "/v1/voice-changer/Voice123?optimize_streaming_latency=1", "audio", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := build(tc.field, tc.extra...)
			if resp, data := requestMedia(t, f, tc.path, body, contentType, "master-only"); resp.StatusCode != 400 {
				t.Errorf("status = %d %s", resp.StatusCode, data)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatal("rejected requests reached upstream")
	}
	for _, path := range []string{"/v1/voice-changer/Voice123", "/v1/voice-changer/Voice123/stream"} {
		body, contentType := build("audio")
		resp, data := requestMedia(t, f, path+"?output_format=mp3_44100_128", body, contentType, "master-only")
		if resp.StatusCode != 200 || string(data) != "changed" {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, data)
		}
		record := getAccounting(t, f, resp.Header.Get("X-LLM-Accounting-ID"), "master-only")
		if usage := record.Attempts[0].AudioGeneration; usage == nil || usage.Operation != "voice_changer" ||
			record.Cost.Amount != nil || record.Coverage != "unknown" {
			t.Fatalf("voice changer accounting: %+v / %+v", record.Cost, record.Attempts[0])
		}
	}
	// Neither rate has a billing basis in the response.
	for _, rate := range []string{"audio_cost_per_second", "cost_per_character"} {
		_, err := config.Parse([]byte(fmt.Sprintf(`
model_list:
  - model_name: changer
    %s: 0.01
    litellm_params: {model: elevenlabs/eleven_voice_changer_v2, api_key: key}
`, rate)))
		if err == nil {
			t.Errorf("%s accepted for the voice changer", rate)
		}
	}
}
