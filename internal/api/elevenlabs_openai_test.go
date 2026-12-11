package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

func TestOpenAIAudioServesElevenLabsAliases(t *testing.T) {
	var calls atomic.Int32
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		rate := 0.001
		scribe := elevenLabsDeployment(cfg, "scribe", "scribe_v3")
		scribe.AudioCostPerSecond = &rate
		cfg.ModelList = append(cfg.ModelList, elevenLabsDeployment(cfg, "narrator", "eleven_flash_v2_5"), scribe)
	}, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/v1/text-to-speech/Voice123":
			var fields map[string]any
			_ = json.NewDecoder(r.Body).Decode(&fields)
			if r.URL.RawQuery != "output_format=pcm_24000" || fields["text"] != "Hello there" || fields["model_id"] != "eleven_flash_v2_5" ||
				fmt.Sprint(fields["voice_settings"]) != "map[speed:1.1]" || len(fields) != 3 {
				t.Errorf("speech request: %s %v", r.URL, fields)
			}
			w.Header().Set("Content-Type", "audio/pcm")
			fmt.Fprint(w, "pcm-bytes")
		case "/v1/speech-to-text":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
			}
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			audio, _ := io.ReadAll(file)
			if fmt.Sprint(r.MultipartForm.Value) != "map[language_code:[en] model_id:[scribe_v3] temperature:[0.2]]" || string(audio) != "RIFF" {
				t.Errorf("transcription form: %v %q", r.MultipartForm.Value, audio)
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"text":"hello world","words":[{"text":"hello"}],"audio_duration_secs":2.5}`)
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
	})

	for _, tc := range []struct{ name, input string }{
		{"instructions", `{"model":"narrator","input":"hi","voice":"Voice123","instructions":"cheerful"}`},
		{"sse stream", `{"model":"narrator","input":"hi","voice":"Voice123","stream_format":"sse"}`},
		{"wav format", `{"model":"narrator","input":"hi","voice":"Voice123","response_format":"wav"}`},
		{"speed out of range", `{"model":"narrator","input":"hi","voice":"Voice123","speed":2}`},
		{"voice name with punctuation", `{"model":"narrator","input":"hi","voice":"en-US/alloy"}`},
		{"missing voice", `{"model":"narrator","input":"hi"}`},
		{"missing input", `{"model":"narrator","voice":"Voice123"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, _, body := f.request(t, http.MethodPost, "/v1/audio/speech", tc.input, "master-only", false); status != 400 {
				t.Errorf("status = %d: %s", status, body)
			}
		})
	}
	transcription := func(fields map[string]string) (string, string) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		for _, name := range []string{"model", "language", "temperature", "response_format", "prompt", "timestamp_granularities[]"} {
			if value, ok := fields[name]; ok {
				_ = mw.WriteField(name, value)
			}
		}
		part, _ := mw.CreateFormFile("file", "a.wav")
		_, _ = part.Write([]byte("RIFF"))
		_ = mw.Close()
		return body.String(), mw.FormDataContentType()
	}
	for _, fields := range []map[string]string{
		{"model": "scribe", "prompt": "medical terms"},
		{"model": "scribe", "timestamp_granularities[]": "word"},
		{"model": "scribe", "response_format": "verbose_json"},
	} {
		body, contentType := transcription(fields)
		if resp, data := requestMedia(t, f, "/v1/audio/transcriptions", body, contentType, "master-only"); resp.StatusCode != 400 {
			t.Errorf("%v: status = %d %s", fields, resp.StatusCode, data)
		}
	}
	body, contentType := transcription(map[string]string{"model": "scribe"})
	if resp, data := requestMedia(t, f, "/v1/audio/translations", body, contentType, "master-only"); resp.StatusCode != 503 {
		t.Errorf("translations: status = %d %s", resp.StatusCode, data)
	}
	if calls.Load() != 0 {
		t.Fatal("rejected requests reached upstream")
	}

	resp, audio := requestMedia(t, f, "/v1/audio/speech", `{"model":"narrator","input":"Hello there","voice":"Voice123","response_format":"pcm","speed":1.1}`, "application/json", "master-only")
	if resp.StatusCode != 200 || string(audio) != "pcm-bytes" || resp.Header.Get("Content-Type") != "audio/pcm" {
		t.Fatalf("speech: %d %v %q", resp.StatusCode, resp.Header, audio)
	}
	record := getAccounting(t, f, resp.Header.Get("X-LLM-Accounting-ID"), "master-only")
	if usage := record.Attempts[0].AudioGeneration; usage == nil || usage.Operation != "text_to_speech" || *usage.InputCharacters != 11 {
		t.Fatalf("speech accounting: %+v", record.Attempts[0])
	}

	for _, tc := range []struct{ format, contentType, want string }{
		{"text", "text/plain; charset=utf-8", "hello world"},
		{"", "application/json", `{"text":"hello world"}`},
	} {
		fields := map[string]string{"model": "scribe", "language": "en", "temperature": "0.2"}
		if tc.format != "" {
			fields["response_format"] = tc.format
		}
		body, contentType := transcription(fields)
		resp, data := requestMedia(t, f, "/v1/audio/transcriptions", body, contentType, "master-only")
		if resp.StatusCode != 200 || string(data) != tc.want || resp.Header.Get("Content-Type") != tc.contentType {
			t.Fatalf("transcription %q: %d %v %s", tc.format, resp.StatusCode, resp.Header, data)
		}
		record := getAccounting(t, f, resp.Header.Get("X-LLM-Accounting-ID"), "master-only")
		usage := record.Attempts[0].AudioGeneration
		if usage == nil || usage.AudioDurationMS == nil || *usage.AudioDurationMS != 2500 || record.Cost.Amount == nil || *record.Cost.Amount != "0.0025" {
			t.Fatalf("transcription accounting: %+v / %+v", record.Cost, usage)
		}
	}
}
