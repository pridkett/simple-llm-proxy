package api_test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

func TestElevenLabsRealtimeSockets(t *testing.T) {
	var credentialLeaks, upgrades atomic.Int32
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		perSecond, perCharacter := 0.0001, 0.001
		live := elevenLabsDeployment(cfg, "live", "scribe_v3_live")
		live.AudioCostPerSecond = &perSecond
		voice := elevenLabsDeployment(cfg, "voice", "eleven_flash_v2_5")
		voice.CostPerCharacter = &perCharacter
		cfg.ModelList = append(cfg.ModelList, live, voice)
	}, func(w http.ResponseWriter, r *http.Request) {
		upgrades.Add(1)
		query := r.URL.Query()
		switch r.URL.Path {
		case "/v1/speech-to-text/realtime":
			if query.Get("model_id") != "scribe_v3_live" || query.Get("audio_format") != "pcm_16000" || query.Get("model") != "" {
				t.Errorf("speech to text query: %s", r.URL.RawQuery)
			}
		case "/v1/text-to-speech/Voice123/stream-input":
			if query.Get("model_id") != "eleven_flash_v2_5" || query.Get("output_format") != "pcm_24000" {
				t.Errorf("text to speech query: %s", r.URL.RawQuery)
			}
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
		if r.Header.Get("Xi-Api-Key") != "elevenlabs-server-key" || r.Header.Get("Authorization") != "" {
			t.Error("upstream socket used unexpected credentials")
		}
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if strings.Contains(string(data), "xi_api_key") || strings.Contains(string(data), "authorization") {
				credentialLeaks.Add(1)
			}
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"message_type":"committed_transcript","text":"ok"}`))
		}
	})
	team := f.create(t, "/admin/teams", `{"name":"live"}`)
	app := f.create(t, "/admin/applications", fmt.Sprintf(`{"name":"live","team_id":%.0f}`, team["id"]))
	keyPath := fmt.Sprintf("/admin/applications/%.0f/keys", app["id"])
	key := f.create(t, keyPath, `{"name":"live","allowed_models":["live","voice"]}`)["key"].(string)
	capped := f.create(t, keyPath, `{"name":"capped","allowed_models":["live"],"max_budget":1}`)["key"].(string)

	for _, tc := range []struct {
		name, path, key string
		status          int
	}{
		{"single-use token", "/v1/speech-to-text/realtime?model=live&token=abc", key, 400},
		{"client model_id", "/v1/speech-to-text/realtime?model=live&model_id=scribe_v2_realtime", key, 400},
		{"missing model", "/v1/speech-to-text/realtime", key, 400},
		{"bad audio format", "/v1/speech-to-text/realtime?model=live&audio_format=pcm%2F..", key, 400},
		{"spend-capped key", "/v1/speech-to-text/realtime?model=live", capped, 403},
		{"wrong operation", "/v1/speech-to-text/realtime?model=voice", key, 503},
		{"voice with punctuation", "/v1/text-to-speech/Voice-1/stream-input?model=voice", key, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, resp, err := dialMedia(t, f, tc.path, tc.key)
			if err == nil {
				conn.Close()
			}
			if resp == nil || resp.StatusCode != tc.status {
				t.Fatalf("dial: %v %v", resp, err)
			}
		})
	}
	if upgrades.Load() != 0 {
		t.Fatal("rejected sockets reached upstream")
	}

	second := base64.StdEncoding.EncodeToString(make([]byte, 32000)) // 1 s of 16 kHz PCM16
	for _, tc := range []struct {
		name, path string
		messages   []string
		check      func(*accounting.AudioGenerationUsage, *accounting.Record) bool
	}{
		{"speech to text", "/v1/speech-to-text/realtime?model=live&audio_format=pcm_16000", []string{
			fmt.Sprintf(`{"message_type":"input_audio_chunk","audio_base_64":%q,"commit":false,"sample_rate":16000}`, second),
			fmt.Sprintf(`{"message_type":"input_audio_chunk","audio_base_64":%q,"commit":true,"sample_rate":16000}`, second),
		}, func(u *accounting.AudioGenerationUsage, r *accounting.Record) bool {
			return u.AudioDurationMS != nil && *u.AudioDurationMS == 2000 && r.Cost.Amount != nil && *r.Cost.Amount == "0.0002"
		}},
		{"text to speech", "/v1/text-to-speech/Voice123/stream-input?model=voice&output_format=pcm_24000", []string{
			`{"text":" ","voice_settings":{"speed":1}}`, `{"text":"Hello world "}`, `{"text":""}`,
		}, func(u *accounting.AudioGenerationUsage, r *accounting.Record) bool {
			return u.InputCharacters != nil && *u.InputCharacters == 11 && r.Cost.Amount != nil && *r.Cost.Amount == "0.011"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, resp, err := dialMedia(t, f, tc.path, key)
			if err != nil {
				t.Fatalf("dial: %v %v", resp, err)
			}
			for _, message := range tc.messages {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
					t.Fatal(err)
				}
				if _, reply, err := conn.ReadMessage(); err != nil || !strings.Contains(string(reply), "committed_transcript") {
					t.Fatalf("reply = %s, %v", reply, err)
				}
			}
			_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
			conn.Close()
			record := finalAccounting(t, f, resp.Header.Get("X-LLM-Accounting-ID"), key)
			if usage := record.Attempts[0].AudioGeneration; usage == nil || !tc.check(usage, record) {
				t.Fatalf("accounting: %+v / %+v", record.Cost, record.Attempts[0].AudioGeneration)
			}
		})
	}

	// A credential inside a message closes the session before it reaches ElevenLabs.
	conn, _, err := dialMedia(t, f, "/v1/text-to-speech/Voice123/stream-input?model=voice&output_format=pcm_24000", key)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"text":" ","xi_api_key":"someone-elses-key"}`))
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, err = conn.ReadMessage()
	var closeErr *websocket.CloseError
	if !errors.As(err, &closeErr) || closeErr.Code != websocket.ClosePolicyViolation || credentialLeaks.Load() != 0 {
		t.Fatalf("credential message: err=%v leaks=%d", err, credentialLeaks.Load())
	}
}

func finalAccounting(t *testing.T, f *migrationFixture, id, key string) *accounting.Record {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		record := getAccounting(t, f, id, key)
		if record.State == "final" || time.Now().After(deadline) {
			return record
		}
		time.Sleep(10 * time.Millisecond)
	}
}
