package api_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/costmap"
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/gemini"
)

func configureGemini(cfg *config.Config) {
	d := cfg.ModelList[0]
	d.ModelName = "flash"
	d.LiteLLMParams.Model = "gemini/wire-flash"
	d.LiteLLMParams.ExtraHeaders = map[string]string{"X-Gateway": "gateway-only"}
	for _, key := range []string{"google-A", "google-B"} {
		d.LiteLLMParams.APIKey = key
		cfg.ModelList = append(cfg.ModelList, d)
	}
	cfg.RouterSettings.RoutingStrategy = "round-robin"
}

func TestGeminiInteractionLifecycle(t *testing.T) {
	const terminal = `{"id":"g1","status":"completed","usage":{"total_input_tokens":5,"total_output_tokens":7,"total_thought_tokens":3,"total_tokens":15},"steps":[]}`
	const events = "id: 1\nevent: interaction.created\ndata: {\"interaction\":{\"id\":\"g1\",\"status\":\"in_progress\"}}\n\n"
	var initialCredential atomic.Value
	var calls atomic.Int32
	f := newConfiguredMigrationFixture(t, nil, configureGemini, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		credential := r.Header.Get("x-goog-api-key")
		first := initialCredential.Load()
		if (credential != "google-A" && credential != "google-B") || first != nil && first != credential {
			t.Errorf("wrong deployment credential")
		}
		if r.Header.Get("Authorization") != "" || r.URL.Query().Has("key") || r.Header.Get("Cookie") != "" || r.Header.Get("X-Gateway") != "gateway-only" {
			t.Error("wrong credential or header forwarding")
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/interactions":
			var obj map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
				t.Error(err)
			}
			if obj["previous_interaction_id"] != nil {
				if string(obj["previous_interaction_id"]) != `"g1"` || string(obj["model"]) != `"wire-flash"` {
					t.Error("bad continuation", obj)
				}
				fmt.Fprint(w, `{"id":"g2","status":"completed"}`)
				return
			}
			if string(obj["agent"]) != `"wire-flash"` || string(obj["background"]) != "true" || string(obj["stream"]) != "true" || string(obj["tools"]) != `[{"type":"google_search"}]` || r.Header.Get("Api-Revision") != "2026-05-20" {
				t.Errorf("agent fields or revision lost: %s", obj)
			}
			initialCredential.Store(credential)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, events)
		case r.URL.Path == "/v1/interactions/g1" && r.Method == "DELETE":
			w.WriteHeader(204)
		case r.URL.Path == "/v1/interactions/g1/cancel" && r.Method == "POST":
			fmt.Fprint(w, `{"id":"g1","status":"cancelled"}`)
		case r.URL.Path == "/v1/interactions/g1" && r.Method == "GET":
			if r.URL.Query().Get("stream") == "true" {
				if r.URL.Query().Get("last_event_id") != "1" {
					t.Error("resume cursor lost")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "id: 2\nevent: interaction.completed\ndata: {\"interaction\":%s}\n\n", terminal)
			} else {
				fmt.Fprint(w, terminal)
			}
		default:
			t.Errorf("unexpected upstream %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
	team := f.create(t, "/admin/teams", `{"name":"gemini"}`)
	app := f.create(t, "/admin/applications", fmt.Sprintf(`{"name":"gemini","team_id":%.0f}`, team["id"]))
	keys := fmt.Sprintf("/admin/applications/%.0f/keys", app["id"])
	key := f.create(t, keys, `{"name":"owner","allowed_models":["flash"]}`)["key"].(string)
	other := f.create(t, keys, `{"name":"other","allowed_models":["flash"]}`)["key"].(string)
	blocked := f.create(t, keys, `{"name":"blocked","allowed_models":["openai"]}`)["key"].(string)
	req, _ := http.NewRequest("POST", f.url+"/v1beta/interactions?key=do-not-forward", strings.NewReader(`{"agent":"flash","input":"research","stream":true,"background":true,"tools":[{"type":"google_search"}]}`))
	req.Header.Set("x-goog-api-key", key)
	req.Header.Set("Api-Revision", "2026-05-20")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 200 || string(data) != events {
		t.Fatalf("stream create %d %s %v", resp.StatusCode, data, err)
	}
	continuation := `{"model":"flash","previous_interaction_id":"g1","input":"continue"}`
	for _, tc := range []struct {
		method, path, body, key string
		status                  int
	}{
		{"GET", "/interactions/g1", "", other, 404}, {"POST", "/interactions/g1/cancel", "", other, 404}, {"DELETE", "/interactions/g1", "", other, 404}, {"POST", "/interactions", continuation, other, 404},
		{"POST", "/interactions", `{"model":"flash"}`, blocked, 403}, {"POST", "/interactions", `{"model":"flash"}`, "", 401},
	} {
		status, _, data := f.request(t, tc.method, "/v1beta"+tc.path, tc.body, tc.key, false)
		if status != tc.status || !strings.Contains(string(data), fmt.Sprintf(`"code":%d`, status)) {
			t.Errorf("%s %s => %d %s", tc.method, tc.path, status, data)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("unauthorized request reached Google")
	}
	status, h, data := f.request(t, "GET", "/v1beta/interactions/g1?stream=true&last_event_id=1", "", key, false)
	if status != 200 || !strings.Contains(string(data), "id: 2") {
		t.Fatalf("resume: %d %s", status, data)
	}
	if row := f.log(t, h.Get("X-Request-ID")); row.InputTokens != 5 || row.OutputTokens != 10 || !row.IsStreaming {
		t.Errorf("resume usage %+v", row)
	}
	status, h, data = f.request(t, "GET", "/v1beta/interactions/g1", "", key, false)
	if status != 200 || string(data) != terminal || f.log(t, h.Get("X-Request-ID")).UsageKnown {
		t.Fatal("repeat poll altered or charged", status, string(data))
	}
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/interactions", continuation, 200}, {"POST", "/interactions/g1/cancel", "", 200}, {"DELETE", "/interactions/g1", "", 204}, {"GET", "/interactions/g1", "", 404},
	} {
		status, _, data := f.request(t, tc.method, "/v1beta"+tc.path, tc.body, key, false)
		if status != tc.status {
			t.Errorf("%s %s => %d %s", tc.method, tc.path, status, data)
		}
	}
}

func TestGeminiModelMethods(t *testing.T) {
	const result = `{"candidates":[],"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":4,"thoughtsTokenCount":2,"totalTokenCount":12}}`
	cm := costmap.New()
	cm.SetCustomSpec("flash", costmap.ModelSpec{InputCostPerToken: 0.01, OutputCostPerToken: 0.02})
	f := newConfiguredMigrationFixture(t, cm, configureGemini, func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1/models/wire-flash")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("key") {
			t.Error("client query key forwarded")
		}
		raw, _ := io.ReadAll(r.Body)
		switch path {
		case "":
			fmt.Fprint(w, `{"name":"models/wire-flash","version":"1"}`)
		case ":generateContent":
			if !strings.Contains(string(raw), `"thoughtSignature":"abc"`) {
				t.Error("native part lost")
			}
			fmt.Fprint(w, result)
		case ":streamGenerateContent":
			if r.URL.Query().Get("alt") == "sse" {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: %s\n\n", result)
			} else {
				fmt.Fprintf(w, "[ %s ]", result)
			}
		case ":countTokens", ":batchEmbedContents", ":embedContent":
			if !strings.Contains(string(raw), `"model":"models/wire-flash"`) {
				t.Errorf("unresolved nested model %s", raw)
			}
			fmt.Fprint(w, `{"ok":true}`)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
		}
	})
	for _, tc := range []struct{ method, path, body, want string }{
		{"GET", "/models", "", "models/flash"}, {"GET", "/models/flash", "", `"version":"1"`},
		{"POST", "/models/flash:generateContent", `{"contents":[{"parts":[{"thoughtSignature":"abc"}]}]}`, result},
		{"POST", "/models/flash:streamGenerateContent?alt=sse", `{"contents":[]}`, "data: " + result + "\n\n"},
		{"POST", "/models/flash:streamGenerateContent", `{"contents":[]}`, "[ " + result + " ]"},
		{"POST", "/models/flash:countTokens", `{"generateContentRequest":{"model":"models/flash","contents":[]}}`, "ok"},
		{"POST", "/models/flash:embedContent", `{"model":"models/flash","content":{}}`, "ok"},
		{"POST", "/models/flash:batchEmbedContents", `{"requests":[{"model":"models/flash","content":{}}]}`, "ok"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			path := "/v1beta" + tc.path
			sep := "?"
			if strings.Contains(path, "?") {
				sep = "&"
			}
			status, h, body := f.request(t, tc.method, path+sep+"key=master-only", tc.body, "", false)
			if status != 200 || !strings.Contains(string(body), tc.want) {
				t.Fatalf("%d %s", status, body)
			}
			if tc.path == "/models" && strings.Contains(string(body), "openai") {
				t.Error("non-Gemini model visible")
			}
			if strings.Contains(tc.path, "enerateContent") {
				if row := f.log(t, h.Get("X-Request-ID")); row.InputTokens != 6 || row.OutputTokens != 6 {
					t.Error("usage missing", row)
				}
			}
		})
	}
	stream, _ := accountingResponse(t, f, "/v1beta/models/flash:streamGenerateContent?alt=sse", `{"contents":[]}`, "master-only", false)
	if got := stream.Trailer.Get("x-litellm-response-cost"); got != "0.18" {
		t.Errorf("stream cost trailer = %q", got)
	}
	status, _, body := f.request(t, "POST", "/v1beta/models/flash:batchEmbedContents", `{"requests":[{"model":"models/private"}]}`, "master-only", false)
	if status != 400 || !strings.Contains(string(body), "INVALID_ARGUMENT") {
		t.Fatalf("nested model: %d %s", status, body)
	}
}

func TestGeminiPreservesUpstreamRejection(t *testing.T) {
	const rejection = `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"quota","details":[{"reason":"quota"}]}}`
	var attempts atomic.Int32
	f := newConfiguredMigrationFixture(t, nil, configureGemini, func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(429)
		fmt.Fprint(w, rejection)
	})
	status, h, body := f.request(t, "POST", "/v1beta/interactions", `{"model":"flash","input":"hello"}`, "master-only", false)
	if status != 429 || string(body) != rejection || h.Get("Retry-After") != "2" || attempts.Load() != 1 {
		t.Fatalf("rejection: %d %s, attempts %d", status, body, attempts.Load())
	}
}
