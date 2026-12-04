package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
)

const toolChangeRequest = `{"model":"anthropic","max_tokens":128,"stream":false,
"tool_choice":{"type":"tool","name":"new"},
"system":[{"type":"text","text":"Use tools carefully."}],
"tools":[{"name":"old","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}},
{"name":"later","input_schema":{"type":"object"},"defer_loading":true}],
"messages":[{"role":"user","content":"check"},{"role":"assistant","content":[{"type":"tool_use","id":"call","name":"old","input":{}}]},
{"role":"user","content":[{"type":"tool_result","tool_use_id":"call","content":"failed","is_error":true}]},
{"role":"system","content":[{"type":"tool_removal","tool":{"type":"tool_reference","name":"old"}},
{"type":"tool_addition","tool":{"type":"tool_reference","name":"later"}}]},
{"role":"user","content":"continue"},
{"role":"system","content":[{"type":"text","text":"Use the revised schema."},
{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"old","input_schema":{"type":"object","properties":{"x":{"type":"integer"}}}}}},
{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"name":"new","input_schema":{"type":"object"}}}}]}]}`

func TestMessagesNativeToolHistory(t *testing.T) {
	const inline = "inline-tools-2026-09-15"
	const reference = "mid-conversation-tool-changes-2026-07-01"
	short := `{"model":"anthropic","max_tokens":20,"messages":[{"role":"user","content":"go"},{"role":"system","content":[{"type":"tool_removal","tool":{"type":"tool_reference","name":"old"}}]}],"tools":[{"name":"old","input_schema":{"type":"object"}}]}`
	type capture struct {
		body map[string]any
		beta string
	}
	seen := make(chan capture, 10)
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		for i := range cfg.ModelList {
			if cfg.ModelList[i].ModelName == "anthropic" {
				cfg.ModelList[i].LiteLLMParams.ExtraHeaders = map[string]string{"anthropic-beta": "operator-beta"}
			}
		}
	}, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		seen <- capture{body, r.Header.Get("anthropic-beta")}
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{}}\n\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		fmt.Fprint(w, `{"id":"msg","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
	})
	for _, tc := range []struct {
		name, body, beta, forwarded string
		status                      int
	}{
		{"inline", toolChangeRequest, "unrelated," + inline, inline, 200},
		{"stream", strings.Replace(toolChangeRequest, `"stream":false`, `"stream":true`, 1), inline, inline, 200},
		{"reference", short, reference, reference, 200},
		{"missing beta", short, "unrelated", "", 400},
		{"wrong inline beta", toolChangeRequest, reference, "", 400},
		{"unknown reference", strings.Replace(short, `"name":"old"`, `"name":"missing"`, 1), reference, "", 400},
		{"invalid reference field", strings.Replace(short, `"type":"tool_reference"`, `"type":"tool_reference","extra":true`, 1), reference, "", 400},
		{"invalid inline schema", strings.Replace(toolChangeRequest, `"name":"new","input_schema":{"type":"object"}`, `"name":"new","input_schema":{"type":"array"}`, 1), inline, "", 400},
		{"inline removal", strings.Replace(toolChangeRequest, `"type":"tool_addition","tool":{"type":"tool_definition"`, `"type":"tool_removal","tool":{"type":"tool_definition"`, 1), inline, "", 400},
		{"changes in user turn", strings.Replace(short, `"role":"system"`, `"role":"user"`, 1), reference, "", 400},
		{"unsupported", strings.Replace(toolChangeRequest, `"model":"anthropic"`, `"model":"openai"`, 1), inline, "", 400},
		{"unsupported deferred only", `{"model":"openai","max_tokens":3,"messages":[{"role":"user","content":"go"}],"tools":[{"name":"later","defer_loading":true,"input_schema":{"type":"object"}}]}`, inline, "", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _, data := messagesRequest(t, f, tc.body, "master-only", tc.beta)
			if status != tc.status {
				t.Fatalf("status %d: %s", status, data)
			}
			if status == 400 {
				if !strings.Contains(string(data), `"type":"invalid_request_error"`) || len(seen) != 0 {
					t.Fatalf("unexpected upstream call or error: %s", data)
				}
				if strings.HasPrefix(tc.name, "unsupported") && !strings.Contains(string(data), "native Anthropic") {
					t.Fatal(string(data))
				}
				return
			}
			got := <-seen
			var want map[string]any
			if err := json.Unmarshal([]byte(tc.body), &want); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"system", "messages", "tools", "tool_choice"} {
				if key == "tool_choice" && want[key] == nil {
					continue
				}
				if !reflect.DeepEqual(want[key], got.body[key]) {
					t.Fatalf("%s changed: got %v, want %v", key, got.body[key], want[key])
				}
			}
			if got.beta != "operator-beta,"+tc.forwarded || got.body["model"] != "wire-anthropic" {
				t.Fatal(got)
			}
			if want["stream"] == true && !strings.Contains(string(data), "event: message_stop") {
				t.Fatal(string(data))
			}
		})
	}
}

func TestMessagesToolChangesFailover(t *testing.T) {
	paths := make(chan string, 2)
	f := newConfiguredMigrationFixture(t, nil, func(cfg *config.Config) {
		// The first round-robin selection is member 1, which fails upstream.
		cfg.ProviderPools = []config.ProviderPool{{Name: "mixed", Strategy: "round-robin", Members: []config.PoolMember{{ModelName: "openai"}, {ModelName: "anthropic"}}}}
	}, func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		http.Error(w, "unavailable", 503)
	})
	status, _, body := messagesRequest(t, f, toolChangeRequest, "master-only", "inline-tools-2026-09-15")
	if status != 400 || !strings.Contains(string(body), "native Anthropic") || len(paths) != 1 {
		t.Fatalf("status %d, upstream calls %d: %s", status, len(paths), body)
	}
	if path := <-paths; path != "/v1/messages" {
		t.Fatalf("unexpected upstream path %s", path)
	}
}
