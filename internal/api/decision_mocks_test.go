package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

func TestDecisionMockRecordAndReplay(t *testing.T) {
	f := newDecisionFixture(t)
	key, owner := f.key(t, "record", true, []string{"jev"}, nil, nil)
	other, _ := f.key(t, "other", true, []string{"jev"}, nil, nil)
	restricted, _ := f.key(t, "restricted", true, []string{"luna"}, nil, nil)
	decision := decisionBody("jev")
	systemOne := `{"model":"jev","state":"ticket","questions":{"urgent":{"type":"noul","instructions":"Urgent?"}},"session_id":"session:decision"}`

	for _, tc := range []struct{ path, endpoint, body, answer string }{
		{"/v1/decisions", "/v1/decisions", decision, `"answers":[`},
		{"/decisions", "/v1/decisions", decision, `"answers":[`},
		{"/v1/systemone", "/v1/systemone", systemOne, `"answers":{"urgent":`},
		{"/systemone", "/v1/systemone", systemOne, `"answers":{"urgent":`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			before := f.calls.Load()
			status, h, b := mockRequest(t, f.migrationFixture, key, tc.path, tc.body, "must")
			if status != http.StatusNotFound || h.Get("X-Request-Cost") != "0" || !bytes.Contains(b, []byte(`"code":"mock_miss"`)) || f.calls.Load() != before {
				t.Fatalf("strict miss: %d %v %s", status, h, b)
			}
			miss := f.log(t, h.Get("X-Request-ID"))
			if miss.MockOutcome != "required-miss" || miss.Endpoint != tc.endpoint || miss.StatusCode != http.StatusNotFound {
				t.Fatalf("strict miss log: %+v", miss)
			}

			status, h, first := mockRequest(t, f.migrationFixture, key, tc.path, tc.body, "true", "X-SLP-Mock-Retention-Minutes", "-1")
			if status != http.StatusOK || h.Get("X-SLP-Mock-Status") != "miss" || !bytes.Contains(first, []byte(tc.answer)) || !bytes.Contains(first, []byte(`"provider_extra":{"kept":true}`)) {
				t.Fatalf("record: %d %v %s", status, h, first)
			}
			source := f.log(t, h.Get("X-Request-ID"))
			if source.MockOutcome != "miss-recorded" || source.MockID == "" || source.Endpoint != tc.endpoint || source.InputTokens != 50 || source.CacheReadTokens != 30 || source.CacheWriteTokens != 20 || math.Abs(source.TotalCost-0.107) > 1e-10 {
				t.Fatalf("record log: %+v", source)
			}
			live := getAccounting(t, f.migrationFixture, h.Get("X-LLM-Accounting-ID"), key)
			if len(live.Attempts) != 1 || live.Usage.InputTokens == nil || *live.Usage.InputTokens != 100 || live.Cost.Source != "estimate" || math.Abs(accounting.Float(live.Cost.Amount)-0.107) > 1e-10 {
				t.Fatalf("live accounting: %+v", live)
			}

			replayBody := strings.Replace(tc.body, "session:decision", "session:replay", 1)
			status, h, b = mockRequest(t, f.migrationFixture, key, tc.path, replayBody, "must", "X-SLP-Mock-Fast", "true")
			if status != http.StatusOK || !bytes.Equal(first, b) || h.Get("X-SLP-Mock-Status") != "hit" || h.Get("X-SLP-Mock-ID") != source.MockID || h.Get("X-Request-Cost") != "0" || h.Get("X-LLM-Cost-USD") != "0" || f.calls.Load() != before+1 {
				t.Fatalf("replay: %d %v %s, upstream calls %d", status, h, b, f.calls.Load()-before)
			}
			hit := f.log(t, h.Get("X-Request-ID"))
			replayed := getAccounting(t, f.migrationFixture, h.Get("X-LLM-Accounting-ID"), key)
			if hit.MockOutcome != "hit" || hit.MockID != source.MockID || hit.SessionID != "session:replay" || hit.AccountingID == source.AccountingID || hit.TotalCost != 0 || hit.InputTokens != 0 || len(replayed.Attempts) != 0 || replayed.Cost.Source != "mock" {
				t.Fatalf("hit log: %+v, accounting: %+v", hit, replayed)
			}

			path := "/v1/mocks/" + source.MockID
			status, _, b = f.request(t, "GET", path, "", key, false)
			var recording storage.Recording
			if status != http.StatusOK || json.Unmarshal(b, &recording) != nil || recording.Endpoint != tc.endpoint || recording.ExpiresMS != nil || recording.Flushes != 0 || recording.Response.Body != string(first) {
				t.Fatalf("record detail: %d %s", status, b)
			}
			for _, check := range []struct {
				token string
				want  int
			}{{other, http.StatusNotFound}, {restricted, http.StatusForbidden}, {"master-only", http.StatusForbidden}} {
				status, _, b := mockRequest(t, f.migrationFixture, check.token, tc.path, tc.body, "must")
				if status != check.want || f.calls.Load() != before+1 {
					t.Fatalf("key protection: %d %s, want %d", status, b, check.want)
				}
			}
		})
	}
	if spent := f.spend.CurrentSpend(owner.ID); math.Abs(spent-4*0.107) > 1e-10 {
		t.Fatalf("key spend after four recordings and replays: %v", spent)
	}

	path := fmt.Sprintf("/admin/api-keys/%d", owner.ID)
	status, _, _ := f.request(t, "PATCH", path, `{"name":"record","allow_decisions":false}`, "", true)
	if status != http.StatusNoContent {
		t.Fatalf("disable decisions: %d", status)
	}
	status, _, body := mockRequest(t, f.migrationFixture, key, "/v1/systemone", systemOne, "must")
	if status != http.StatusForbidden || f.calls.Load() != 4 {
		t.Fatalf("replay after permission revocation: %d %s", status, body)
	}
}

func TestDecisionMockLiveRoutingAndFailures(t *testing.T) {
	f := newDecisionFixture(t)
	key, _ := f.key(t, "record", true, nil, nil, nil)
	const path = "/v1/decisions"
	call := func(body, mode string) (int, http.Header, []byte) {
		return mockRequest(t, f.migrationFixture, key, path, body, mode, "X-SLP-Mock-Fast", "true")
	}

	status, _, first := call(decisionBody("budgeted"), "true")
	if status != http.StatusOK {
		t.Fatalf("record from pool: %d %s", status, first)
	}
	status, h, replay := call(decisionBody("budgeted"), "must")
	if status != http.StatusOK || !bytes.Equal(replay, first) || f.calls.Load() != 1 || h.Get("X-Request-Cost") != "0" || math.Abs(f.router.BudgetManager().CurrentSpend("capped")-0.107) > 1e-10 {
		t.Fatalf("replay from exhausted pool: %d %v %s", status, h, replay)
	}
	changed := strings.Replace(decisionBody("budgeted"), "ticket", "new ticket", 1)
	status, _, body := call(changed, "true")
	if status != http.StatusTooManyRequests || f.calls.Load() != 1 {
		t.Fatalf("live miss from exhausted pool: %d %s", status, body)
	}

	status, h, body = call(decisionBody("error422"), "true")
	if status != http.StatusUnprocessableEntity || f.calls.Load() != 2 {
		t.Fatalf("upstream failure: %d %s", status, body)
	}
	failed := f.log(t, h.Get("X-Request-ID"))
	if failed.MockOutcome != "miss-incomplete" || failed.MockID != "" || failed.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("failure log: %+v", failed)
	}
	status, _, body = call(decisionBody("error422"), "must")
	if status != http.StatusNotFound || !bytes.Contains(body, []byte("mock_miss")) || f.calls.Load() != 2 {
		t.Fatalf("strict miss after failure: %d %s", status, body)
	}

	status, h, body = call(decisionBody("unknown"), "true")
	if status != http.StatusOK || h.Get("X-Request-Cost") != "" || h.Get("X-LLM-Cost-USD") != "0.01" || h.Get("X-LLM-Accounting-Coverage") != "partial" {
		t.Fatalf("live response with only a flat fee: %d %v %s", status, h, body)
	}
	partial := f.log(t, h.Get("X-Request-ID"))
	if partial.MockOutcome != "miss-recorded" || partial.UsageKnown || partial.TotalCost != 0.01 {
		t.Fatalf("flat-fee record log: %+v", partial)
	}
}
