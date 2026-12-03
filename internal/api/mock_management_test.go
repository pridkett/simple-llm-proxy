package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

func TestManageMockRecordings(t *testing.T) {
	f := newMigrationFixture(t)
	key, other := mockKeys(t, f)
	const chat = "/v1/chat/completions"
	const body = `{"model":"openai","messages":[{"role":"user","content":"hello"}]}`
	record := func(payload string) *storage.RequestLog {
		status, h, b := mockRequest(t, f, key, chat, payload, "true", "X-SLP-Mock-Retention-Minutes", "-7")
		if status != 200 {
			t.Fatalf("record: %d %s", status, b)
		}
		return f.log(t, h.Get("X-Request-ID"))
	}
	first := record(body)
	second := record(strings.Replace(body, "hello", "world", 1))
	root := "/v1/mocks"
	admin := fmt.Sprintf("/admin/api-keys/%d/mocks", *first.APIKeyID)
	request := func(method, path, payload, token string, browser bool, want int) []byte {
		t.Helper()
		status, headers, b := f.request(t, method, path, payload, token, browser)
		if status != want {
			t.Fatalf("%s %s => %d %s; want %d", method, path, status, b, want)
		}
		if status == 200 && headers.Get("Cache-Control") != "no-store" {
			t.Fatal("sensitive response cacheable")
		}
		return b
	}
	for i, log := range []*storage.RequestLog{second, first} {
		b := request("GET", fmt.Sprintf("%s?limit=1&offset=%d", root, i), "", key, false, 200)
		var page struct {
			Mocks []storage.MockInfo
			More  bool `json:"has_more"`
		}
		if json.Unmarshal(b, &page) != nil || len(page.Mocks) != 1 || page.Mocks[0].ID != log.MockID || page.More != (i == 0) || bytes.Contains(b, []byte(`"body"`)) {
			t.Fatal(string(b))
		}
	}
	path := root + "/" + first.MockID
	adminPath := admin + "/" + first.MockID
	detail := func() storage.Recording {
		var r storage.Recording
		if err := json.Unmarshal(request("GET", path, "", key, false, 200), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := detail()
	if r.ExpiresMS != nil || r.ID != first.MockID || !strings.Contains(r.Response.Body, "hello") {
		t.Fatal(r)
	}
	request("GET", adminPath, "", "", true, 200)
	request("GET", adminPath, "", key, false, 401)
	request("GET", root, "", "master-only", false, 403)
	request("GET", root+"?limit=0", "", key, false, 400)
	for _, method := range []string{"GET", "PATCH", "DELETE"} {
		request(method, path, `{"retention_minutes":5}`, other, false, 404)
	}
	for _, invalid := range []string{`{}`, `{"retention_minutes":0}`, `{"retention_minutes":2.5}`, `{"retention_minutes":1}{}`} {
		request("PATCH", path, invalid, key, false, 400)
	}
	start := time.Now()
	request("PATCH", adminPath, `{"retention_minutes":5}`, "", true, 204)
	r = detail()
	if r.ExpiresMS == nil || *r.ExpiresMS < start.Add(5*time.Minute).UnixMilli() || *r.ExpiresMS > time.Now().Add(5*time.Minute).UnixMilli() {
		t.Fatal(r.ExpiresMS)
	}
	request("PATCH", path, `{"retention_minutes":-1}`, key, false, 204)
	if detail().ExpiresMS != nil {
		t.Fatal("expected indefinite retention")
	}
	request("DELETE", path, "", key, false, 204)
	request("GET", adminPath, "", "", true, 404)
	if status, _, _ := mockRequest(t, f, key, chat, body, "must"); status != 404 {
		t.Fatal("deleted recording replayed")
	}
	if err := f.store.UpsertUser(context.Background(), &storage.User{ID: "test-admin", Email: "admin@example.test", Name: "Reader", IsAdmin: false}); err != nil {
		t.Fatal(err)
	}
	request("GET", admin, "", "", true, 403)
}
