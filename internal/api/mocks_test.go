package api_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

func mockKeys(t *testing.T, f *migrationFixture) (string, string) {
	t.Helper()
	team := f.create(t, "/admin/teams", `{"name":"mock team"}`)
	app := f.create(t, "/admin/applications", fmt.Sprintf(`{"name":"test","team_id":%.0f}`, team["id"]))
	path := fmt.Sprintf("/admin/applications/%.0f/keys", app["id"])
	return f.create(t, path, `{"name":"recorder"}`)["key"].(string), f.create(t, path, `{"name":"other"}`)["key"].(string)
}
func mockRequest(t *testing.T, f *migrationFixture, key, path, body, mode string, headers ...string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest("POST", f.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-SLP-Mock-Responses", mode)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, b
}
func TestPerKeyMockReplay(t *testing.T) {
	f := newMigrationFixture(t)
	key, other := mockKeys(t, f)
	const path = "/v1/chat/completions"
	for _, stream := range []bool{false, true} {
		body := fmt.Sprintf(`{"model":"openai","messages":[{"role":"user","content":"hello"}],"stream":%t}`, stream)
		status, h, first := mockRequest(t, f, key, path, body, "true")
		if status != 200 || h.Get("X-SLP-Mock-Status") != "miss" {
			t.Fatalf("record %d %s", status, first)
		}
		source := f.log(t, h.Get("X-Request-ID"))
		if source.MockOutcome != "miss-recorded" || source.MockID == "" {
			t.Fatalf("source log %+v", source)
		}
		for _, fast := range []string{"true", "false"} {
			status, h, replay := mockRequest(t, f, key, path, strings.Replace(body, `"messages":`, `"session_id":"new","messages":`, 1), "must", "X-SLP-Mock-Fast", fast)
			if status != 200 || !bytes.Equal(replay, first) || h.Get("X-SLP-Mock-ID") != source.MockID || h.Get("X-LLM-Cost-USD") != "0" {
				t.Fatalf("replay %d %v %s", status, h, replay)
			}
			rec := getAccounting(t, f, h.Get("X-LLM-Accounting-ID"), key)
			if len(rec.Attempts) != 0 || rec.Cost.Source != "mock" {
				t.Fatal(rec)
			}
		}
		if status, _, _ := mockRequest(t, f, other, path, body, "must"); status != 404 {
			t.Fatalf("other key: %d", status)
		}
		changed := strings.Replace(body, "hello", "changed", 1)
		if status, _, _ := mockRequest(t, f, key, path, changed, "true", "X-SLP-Mock-Retention-Minutes", "0"); status != 200 {
			t.Fatal(status)
		}
		if status, _, b := mockRequest(t, f, key, path, changed, "must"); status != 404 || !bytes.Contains(b, []byte("mock_miss")) {
			t.Fatalf("retention zero %d %s", status, b)
		}
	}
	rows, total, err := f.store.GetLogs(context.Background(), 10, 0, storage.LogsFilter{Mock: "hit"})
	if err != nil || total != 4 || len(rows) != 4 {
		t.Fatalf("hit filter %d %v", total, err)
	}
	if n := len(f.captured); n != 4 {
		t.Fatalf("upstream calls %d", n)
	}
}
func TestNativeMockProtocols(t *testing.T) {
	f := newConfiguredMigrationFixture(t, nil, configureGemini, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.HasSuffix(r.URL.Path, "/responses"):
			fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\"}}\n\n")
		case strings.HasSuffix(r.URL.Path, "streamGenerateContent"):
			fmt.Fprint(w, "data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\n")
		default:
			fmt.Fprint(w, "data: {\"id\":\"c\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	})
	key, _ := mockKeys(t, f)
	for _, tc := range []struct{ path, body string }{
		{"/v1/responses", `{"model":"openai","input":"hi","stream":true}`},
		{"/v1/messages", `{"model":"openai","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"stream":true}`},
		{"/v1beta/models/flash:streamGenerateContent?alt=sse", `{"contents":[{"parts":[{"text":"hi"}]}]}`},
	} {
		status, _, first := mockRequest(t, f, key, tc.path, tc.body, "true")
		if status != 200 {
			t.Fatalf("%s record %d %s", tc.path, status, first)
		}
		status, h, replay := mockRequest(t, f, key, tc.path, tc.body, "must")
		if status != 200 || !bytes.Equal(first, replay) || h.Get("X-SLP-Mock-Status") != "hit" {
			t.Fatalf("%s replay %d %s", tc.path, status, replay)
		}
	}
}
func TestOpenAISDKMockAgent(t *testing.T) {
	python := os.Getenv("OPENAI_TEST_PYTHON")
	if python == "" {
		t.Skip("set OPENAI_TEST_PYTHON to a Python interpreter with the openai SDK")
	}
	var calls atomic.Int32
	f := newMigrationFixtureWithCostMap(t, nil, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 2 {
			t.Error("unexpected upstream call")
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		chunk := func(delta, finish string) {
			fmt.Fprintf(w, "data: {\"id\":\"c\",\"object\":\"chat.completion.chunk\",\"model\":\"openai\",\"created\":1,\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%s}]}\n\n", delta, finish)
			w.(http.Flusher).Flush()
		}
		if bytes.Contains(b, []byte(`"role":"tool"`)) {
			chunk(`{"content":"answer 42"}`, `"stop"`)
		} else {
			chunk(`{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"double","arguments":"{\"n\":"}}]}`, "null")
			chunk(`{"tool_calls":[{"index":0,"function":{"arguments":"21}"}}]}`, `"tool_calls"`)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	key, _ := mockKeys(t, f)
	cmd := exec.Command(python, "testdata/mock_agent.py", f.url, key)
	if output, err := cmd.CombinedOutput(); err != nil {
		rows, _, _ := f.store.GetLogs(context.Background(), 20, 0, storage.LogsFilter{})
		for _, row := range rows {
			t.Log(row.MockOutcome, row.StatusCode, row.MockID)
		}
		t.Fatalf("%v: %s", err, output)
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}
