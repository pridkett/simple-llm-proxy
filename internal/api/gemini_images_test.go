package api_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/costmap"
)

func configureGeminiImages(cfg *config.Config) {
	configureGemini(cfg)
	for i := range cfg.ModelList {
		d := &cfg.ModelList[i]
		if d.ModelName == "flash" {
			d.ModelName = "banana"
			d.LiteLLMParams.Model = "gemini/gemini-3-pro-image"
			d.LiteLLMParams.APIBase += "beta"
		}
	}
}

const imageResult = `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"thought":true,"inlineData":{"mimeType":"image/png","data":"eA=="}},{"text":"intermediate"},{"inlineData":{"mimeType":"image/png","data":"aW1hZ2U="},"thoughtSignature":"private"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1120,"thoughtsTokenCount":5,"totalTokenCount":1135,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":1120}]}}`

func TestGeminiImagesGeneration(t *testing.T) {
	cm := costmap.New()
	cm.SetCustomSpec("banana", costmap.ModelSpec{InputCostPerToken: 0.000002, OutputCostPerToken: 0.000012, OutputCostPerImageToken: 0.00012})
	f := newConfiguredMigrationFixture(t, cm, configureGeminiImages, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.RequestURI() != "/v1beta/models/gemini-3-pro-image:generateContent" || !strings.HasPrefix(r.Header.Get("X-Goog-Api-Key"), "google-") || r.Header.Get("Authorization") != "" || r.Header.Get("X-Gateway") != "gateway-only" {
			t.Error("unexpected Gemini target or credentials", r.URL)
		}
		var obj map[string]any
		if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
			t.Error(err)
		}
		got, _ := json.Marshal(obj)
		want := `{"contents":[{"parts":[{"text":"draw a pear"}],"role":"user"}],"generationConfig":{"imageConfig":{"aspectRatio":"3:2","imageSize":"1K"},"responseModalities":["IMAGE"]}}`
		if string(got) != want {
			t.Errorf("unexpected payload %s", got)
		}
		fmt.Fprint(w, imageResult)
	})
	status, h, body := f.request(t, "POST", "/v1/images/generations", `{"model":"banana","prompt":"draw a pear","n":1,"response_format":"b64_json","size":"1536x1024","session_id":"my-session"}`, "master-only", false)
	var result struct {
		Created int64
		Data    []map[string]string
		Usage   struct {
			Tokens int `json:"output_tokens"`
		}
	}
	if status != 200 || json.Unmarshal(body, &result) != nil || result.Created == 0 || len(result.Data) != 1 || result.Data[0]["b64_json"] != "aW1hZ2U=" || bytes.Contains(body, []byte("private")) || result.Usage.Tokens != 1125 || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d body=%s", status, body)
	}
	row := f.log(t, h.Get("X-Request-ID"))
	if row.Provider != "gemini" || row.SessionID != "my-session" || row.InputTokens != 10 || row.OutputTokens != 1125 || row.IsStreaming {
		t.Errorf("log=%+v", row)
	}
	rec := getAccounting(t, f, h.Get("X-LLM-Accounting-ID"), "master-only")
	if rec.Cost.Amount == nil || *rec.Cost.Amount != "0.13448" || h.Get(accounting.ResponseCostHeader) != "0.13448" || rec.Usage.OutputDetails.ImageTokens == nil || *rec.Usage.OutputDetails.ImageTokens != 1120 || !bytes.Contains(rec.Attempts[0].NativeUsage, []byte("candidatesTokensDetails")) {
		t.Errorf("incorrect image accounting %+v", rec)
	}
}

func TestGeminiImagesEdit(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n")
	encoded := base64.StdEncoding.EncodeToString(png)
	f := newConfiguredMigrationFixture(t, nil, configureGeminiImages, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if bytes.Count(raw, []byte(`"inlineData":{"mimeType":"image/png","data":"`+encoded+`"}`)) != 2 || !bytes.Contains(raw, []byte(`"aspectRatio":"16:9","imageSize":"4K"`)) || !bytes.Contains(raw, []byte(`"tools":[{"googleSearch":{}}]`)) {
			t.Error("bad image edit", string(raw))
		}
		w.Header().Set(accounting.ResponseCostHeader, "0.24")
		fmt.Fprint(w, strings.Replace(imageResult, `"finishReason"`, `"groundingMetadata":{"webSearchQueries":["pear"]},"finishReason"`, 1))
	})
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	for k, v := range map[string]string{"model": "banana", "prompt": "edit", "google_search": "true", "aspect_ratio": "16:9", "image_size": "4K", "n": "1"} {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		part, err := mw.CreateFormFile("image[]", "test.png")
		if err != nil {
			t.Fatal(err)
		}
		part.Write(png)
	}
	mw.Close()
	url := `{"image_url":"data:image/png;base64,` + encoded + `"}`
	payload := `{"model":"banana","prompt":"edit","google_search":true,"aspect_ratio":"16:9","image_size":"4K","images":[` + url + "," + url + `]}`
	for _, request := range []struct{ input, contentType string }{{form.String(), mw.FormDataContentType()}, {payload, "application/json"}} {
		resp, body := requestMedia(t, f, "/v1/images/edits", request.input, request.contentType, "master-only")
		if resp.StatusCode != 200 || !bytes.Contains(body, []byte(`"grounding_metadata":{"webSearchQueries":["pear"]}`)) || resp.Header.Get(accounting.ResponseCostHeader) != "0.24" {
			t.Errorf("edit failed %d %s", resp.StatusCode, body)
		}
	}
}

func TestGeminiImagesRejectUnsupported(t *testing.T) {
	f := newConfiguredMigrationFixture(t, nil, configureGeminiImages, func(w http.ResponseWriter, r *http.Request) { t.Error("invalid request reached upstream") })
	for _, extra := range []string{`"n":2`, `"stream":true`, `"response_format":"url"`, `"aspect_ratio":"bad"`, `"quality":"high"`, `"image_size":"large"`, `"size":"1024x1024","image_size":"4K"`, `"tools":[]`, `"mask":{}`} {
		status, _, body := f.request(t, "POST", "/v1/images/generations", `{"model":"banana","prompt":"draw",`+extra+"}", "master-only", false)
		if status != 400 || !bytes.Contains(body, []byte("invalid_request_error")) {
			t.Errorf("%s: %d %s", extra, status, body)
		}
	}
	for _, images := range []string{`[]`, `[{"image_url":"https://example.org/img.png"}]`, `[{"image_url":"data:image/png;base64,aW1hZ2U="}]`, `[{"file_id":"file-123"}]`} {
		status, _, body := f.request(t, "POST", "/v1/images/edits", `{"model":"banana","prompt":"edit","images":`+images+"}", "master-only", false)
		if status != 400 {
			t.Errorf("%s: %d %s", images, status, body)
		}
	}
	team := f.create(t, "/admin/teams", `{"name":"image"}`)
	app := f.create(t, "/admin/applications", fmt.Sprintf(`{"name":"image","team_id":%.0f}`, team["id"]))
	key := f.create(t, fmt.Sprintf("/admin/applications/%.0f/keys", app["id"]), `{"name":"blocked","allowed_models":["openai"]}`)["key"].(string)
	status, _, _ := f.request(t, "POST", "/v1/images/generations", `{"model":"banana","prompt":"draw"}`, key, false)
	if status != 403 {
		t.Error("restricted key got", status)
	}
}

func TestGeminiImagesErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body       string
		upstream, status int
		want             string
	}{
		{"blocked", `{"promptFeedback":{"blockReason":"SAFETY"}}`, 200, 400, "content_policy_violation"},
		{"filtered", `{"candidates":[{"finishReason":"IMAGE_SAFETY"}]}`, 200, 400, "content_policy_violation"},
		{"no image", `{"candidates":[{"content":{"parts":[{"text":"sorry"}]}}]}`, 200, 502, "provider_error"},
		{"malformed", `{`, 200, 502, "provider_error"},
		{"bad data", `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"??"}}]}}]}`, 200, 502, "provider_error"},
		{"rate limit", `{"error":{"code":429,"message":"slow down"}}`, 429, 429, "rate_limit_error"},
		{"unavailable", `{"error":{"code":503,"message":"offline"}}`, 503, 503, "server_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			f := newConfiguredMigrationFixture(t, nil, configureGeminiImages, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "5")
				w.WriteHeader(tc.upstream)
				fmt.Fprint(w, tc.body)
			})
			status, h, body := f.request(t, "POST", "/v1/images/generations", `{"model":"banana","prompt":"draw"}`, "master-only", false)
			if calls.Load() != 1 || status != tc.status || !bytes.Contains(body, []byte(tc.want)) || tc.status == 429 && h.Get("Retry-After") != "5" {
				t.Fatalf("%d calls, %d %s", calls.Load(), status, body)
			}
		})
	}
}

func TestGeminiImagesRoutingAndFlashSize(t *testing.T) {
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		d := cfg.ModelList[0]
		d.LiteLLMParams.Model = "gemini/gemini-2.5-flash-image"
		cfg.ModelList = append(cfg.ModelList, d) // existing OpenAI alias takes precedence
		d.ModelName = "flash-image"
		cfg.ModelList = append(cfg.ModelList, d)
	}, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1/images/generations":
			if !bytes.Contains(body, []byte(`"model":"wire-openai"`)) {
				t.Error(string(body))
			}
			fmt.Fprint(w, `{"data":[{"b64_json":"eA=="}]}`)
		case "/v1/models/gemini-2.5-flash-image:generateContent":
			if bytes.Contains(body, []byte("imageSize")) || !bytes.Contains(body, []byte(`"aspectRatio":"1:1"`)) {
				t.Error(string(body))
			}
			fmt.Fprint(w, imageResult)
		default:
			t.Error(r.URL.Path)
		}
	})
	for _, tc := range []struct {
		alias, size string
		status      int
	}{
		{"openai", "1024x1024", 200},
		{"flash-image", "1024x1024", 200},
		{"flash-image", "2048x2048", 400},
	} {
		status, _, body := f.request(t, "POST", "/v1/images/generations", fmt.Sprintf(`{"model":%q,"prompt":"draw","size":%q}`, tc.alias, tc.size), "master-only", false)
		if status != tc.status {
			t.Errorf("%s %s: %d %s", tc.alias, tc.size, status, body)
		}
	}
}
