package api_test

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

const transcript = `{"language_code":"en","text":"patient reports","words":[{"text":"patient","start":0.1,"end":0.5,"type":"word"},{"nested":{"a":[1,2,{"b":"}"}]}}],"transcription_id":"tr_1","audio_duration_secs":12.345}`

func TestElevenLabsSpeechToText(t *testing.T) {
	var calls atomic.Int32
	firstChunk := make(chan struct{})
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		rate := 0.0001
		scribe := elevenLabsDeployment(cfg, "scribe", "scribe_v2_medical")
		scribe.AudioCostPerSecond = &rate
		cfg.ModelList = append(cfg.ModelList, scribe, elevenLabsDeployment(cfg, "narrator", "eleven_v4"))
	}, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/speech-to-text" || r.Header.Get("Xi-Api-Key") != "elevenlabs-server-key" {
			t.Errorf("upstream request %s with wrong credentials", r.URL)
		}
		reader, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		fields := map[string][]string{}
		var audio []byte
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if part.FormName() == "file" {
				head := make([]byte, 4)
				if _, err := io.ReadFull(part, head); err == nil && string(head) == "RIFF" {
					select {
					case firstChunk <- struct{}{}:
					default:
					}
				}
				rest, err := io.ReadAll(part)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				audio = append(head, rest...)
				continue
			}
			value, _ := io.ReadAll(part)
			fields[part.FormName()] = append(fields[part.FormName()], string(value))
		}
		if fmt.Sprint(fields) != "map[keyterms:[aspirin metformin] language_code:[en] model_id:[scribe_v2_medical]]" ||
			string(audio) != "RIFF-first-half-second-half" {
			t.Errorf("upstream form = %v, audio = %q", fields, audio)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("request-id", "stt_req")
		fmt.Fprint(w, transcript)
	})

	team := f.create(t, "/admin/teams", `{"name":"clinic"}`)
	app := f.create(t, "/admin/applications", fmt.Sprintf(`{"name":"clinic","team_id":%.0f}`, team["id"]))
	key := f.create(t, fmt.Sprintf("/admin/applications/%.0f/keys", app["id"]), `{"name":"scribe","allowed_models":["scribe"]}`)["key"].(string)

	build := func(fields [][2]string, file string) (string, string) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		for _, field := range fields {
			_ = mw.WriteField(field[0], field[1])
		}
		if file != "" {
			part, _ := mw.CreateFormFile("file", "visit.wav")
			_, _ = part.Write([]byte(file))
		}
		_ = mw.Close()
		return body.String(), mw.FormDataContentType()
	}
	for _, tc := range []struct {
		name   string
		fields [][2]string
		query  string
		status int
	}{
		{"URL source", [][2]string{{"model", "scribe"}, {"cloud_storage_url", "https://example.com/a.wav"}}, "", 400},
		{"webhook delivery", [][2]string{{"model", "scribe"}, {"webhook", "true"}}, "", 400},
		{"speaker library", [][2]string{{"model", "scribe"}, {"use_speaker_library", "true"}}, "", 400},
		{"single-use token", [][2]string{{"model", "scribe"}}, "?token=abc", 400},
		{"alias for another operation", [][2]string{{"model", "narrator"}}, "", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := build(tc.fields, "RIFF")
			if resp, data := requestMedia(t, f, "/v1/speech-to-text"+tc.query, body, contentType, key); resp.StatusCode != tc.status {
				t.Errorf("status = %d, want %d: %s", resp.StatusCode, tc.status, data)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatal("rejected uploads reached upstream")
	}

	// Stream the file: the upstream must see its first bytes while the client
	// is still uploading, so the proxy cannot be buffering the whole file.
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		for _, field := range [][2]string{{"model", "scribe"}, {"session_id", "visit-7"}, {"language_code", "en"}, {"keyterms", "aspirin"}, {"keyterms", "metformin"}} {
			_ = mw.WriteField(field[0], field[1])
		}
		part, _ := mw.CreateFormFile("file", "visit.wav")
		_, _ = part.Write([]byte("RIFF-first-half-"))
		select {
		case <-firstChunk:
		case <-time.After(5 * time.Second):
			pw.CloseWithError(fmt.Errorf("upstream never saw the first chunk"))
			return
		}
		_, _ = part.Write([]byte("second-half"))
		pw.CloseWithError(mw.Close())
	}()
	req, _ := http.NewRequest(http.MethodPost, f.url+"/v1/speech-to-text", pr)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(data) != transcript || resp.Header.Get("request-id") != "stt_req" ||
		resp.Trailer.Get(accounting.ResponseCostHeader) != "0.0012345" {
		t.Fatalf("transcription: %d %v %s trailer=%v", resp.StatusCode, resp.Header, data, resp.Trailer)
	}
	record := getAccounting(t, f, resp.Header.Get("X-LLM-Accounting-ID"), key)
	usage := record.Attempts[0].AudioGeneration
	if usage == nil || usage.Operation != "speech_to_text" || usage.AudioDurationMS == nil || *usage.AudioDurationMS != 12345 ||
		usage.RequestID != "stt_req" || record.Cost.Amount == nil || *record.Cost.Amount != "0.0012345" {
		t.Fatalf("transcription accounting: %+v / %+v", record.Cost, usage)
	}
	log := f.log(t, resp.Header.Get("X-Request-ID"))
	if log.SessionID != "visit-7" || log.RespBodySnippet != "" || (log.ReqBodySnippet != nil && *log.ReqBodySnippet != "") ||
		strings.Contains(fmt.Sprintf("%+v", log), "patient") {
		t.Fatalf("transcription leaked into the request log: %+v", log)
	}

	// A field after the file reaches the upstream mid-stream and is rejected.
	body, contentType := build([][2]string{{"model", "scribe"}}, "RIFF-first-half-second-half")
	body = strings.Replace(body, "--"+strings.TrimPrefix(contentType, "multipart/form-data; boundary=")+"--",
		"--"+strings.TrimPrefix(contentType, "multipart/form-data; boundary=")+"\r\nContent-Disposition: form-data; name=\"language_code\"\r\n\r\nen\r\n--"+
			strings.TrimPrefix(contentType, "multipart/form-data; boundary=")+"--", 1)
	if resp, data := requestMedia(t, f, "/v1/speech-to-text", body, contentType, key); resp.StatusCode != 400 ||
		!strings.Contains(string(data), "text fields must come before the file part") {
		t.Fatalf("trailing field: %d %s", resp.StatusCode, data)
	}
}

func TestElevenLabsSpeechToTextUpstreamFailure(t *testing.T) {
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		cfg.ModelList = append(cfg.ModelList, elevenLabsDeployment(cfg, "scribe", "scribe_v3"))
	}, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"detail":"invalid xi-api-key elevenlabs-server-key"}`)
	})
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("model", "scribe")
	part, _ := mw.CreateFormFile("file", "a.wav")
	_, _ = part.Write([]byte("RIFF"))
	_ = mw.Close()
	resp, data := requestMedia(t, f, "/v1/speech-to-text", body.String(), mw.FormDataContentType(), "master-only")
	if resp.StatusCode != 502 || strings.Contains(string(data), "elevenlabs-server-key") || !strings.Contains(string(data), "credential") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, data)
	}
}
