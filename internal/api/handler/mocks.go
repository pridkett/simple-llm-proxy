package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

type mockContextKey struct{}
type mockCall struct {
	db           storage.MockStore
	pending      *sync.Map
	writer       *mockWriter
	mode         string
	fast         bool
	retention    int64
	digest       string
	sessionBound bool
	acc          *callAccounting
	unlock       func()
	outcome, id  string
}

func mockFrom(ctx context.Context) *mockCall {
	m, _ := ctx.Value(mockContextKey{}).(*mockCall)
	return m
}
func supportedMockPath(path string) bool {
	switch path {
	case "/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/decisions", "/decisions", "/v1/systemone", "/systemone":
		return true
	}
	modelMethod, ok := strings.CutPrefix(path, "/v1beta/models/")
	name, method, found := strings.Cut(modelMethod, ":")
	return ok && found && name != "" && !strings.Contains(name, "/") && (method == "generateContent" || method == "streamGenerateContent")
}

func MockRequests(store storage.Storage, defaultRetention func() int64) func(http.Handler) http.Handler {
	var pending sync.Map
	db, _ := store.(storage.MockStore)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			mode := req.Header.Get("X-SLP-Mock-Responses")
			fail := func(e *model.ProxyError) { model.WriteRequestError(w, req, e) }
			for _, k := range []string{"X-SLP-Mock-Responses", "X-SLP-Mock-Fast", "X-SLP-Mock-Retention-Minutes"} {
				if values := req.Header.Values(k); len(values) > 1 || (len(values) == 1 && values[0] == "") {
					fail(model.ErrBadRequest("invalid " + k))
					return
				}
			}
			if (mode == "" || mode == "false") && req.Header.Get("X-SLP-Mock-Fast") == "" && req.Header.Get("X-SLP-Mock-Retention-Minutes") == "" {
				next.ServeHTTP(w, req)
				return
			}
			if mode != "true" && mode != "must" {
				fail(model.ErrBadRequest("X-SLP-Mock-Responses must be true or must when using mock controls"))
				return
			}
			if req.Method != "POST" || !supportedMockPath(req.URL.Path) {
				fail(model.ErrBadRequest("response mocking is unsupported for this endpoint"))
				return
			}
			if middleware.APIKeyFromContext(req.Context()) == nil {
				fail(model.ErrForbidden("response mocking requires an application key"))
				return
			}
			if db == nil {
				fail(model.ErrInternal("mock storage unavailable"))
				return
			}
			speed := req.Header.Get("X-SLP-Mock-Fast")
			if speed != "" && speed != "true" && speed != "false" {
				fail(model.ErrBadRequest("X-SLP-Mock-Fast must be true or false"))
				return
			}
			minutes := defaultRetention()
			if v := req.Header.Get("X-SLP-Mock-Retention-Minutes"); v != "" {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil || n > storage.MaxMockRetentionMinutes {
					fail(model.ErrBadRequest("invalid X-SLP-Mock-Retention-Minutes"))
					return
				}
				minutes = n
			}
			writer := &mockWriter{ResponseWriter: w, start: time.Now(), disabled: true}
			m := &mockCall{db: db, pending: &pending, writer: writer, mode: mode, fast: speed == "true", retention: minutes}
			defer func() {
				if m.unlock != nil {
					m.unlock()
				}
			}()
			next.ServeHTTP(writer, req.WithContext(context.WithValue(req.Context(), mockContextKey{}, m)))
			m.finish(req.Context())
		})
	}
}

// Hash a canonical representation after proxy-only session fields have been consumed.
func (m *mockCall) fingerprint(req *http.Request, body []byte, fields map[string]json.RawMessage) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	query := req.URL.Query()
	query.Del("key")
	parts := []any{"v1", req.URL.Path, query.Encode(), value}
	for _, name := range []string{"Accept", "Api-Revision", "Last-Event-ID", "X-Goog-Api-Client", "Anthropic-Version", "Anthropic-Beta", "X-LLM-Include-Accounting"} {
		parts = append(parts, req.Header.Get(name))
	}
	b, err := json.Marshal(parts)
	if err != nil {
		return err
	}
	m.digest = fmt.Sprintf("%x", sha256.Sum256(b))
	present := func(name string) bool { v := fields[name]; return len(v) > 0 && string(v) != "null" }
	m.sessionBound = req.URL.Path == "/v1/responses" && (string(fields["background"]) == "true" || present("conversation") || present("previous_response_id"))
	return nil
}

func handleMock(w http.ResponseWriter, req *http.Request, acc *callAccounting, stream bool) bool {
	m := mockFrom(req.Context())
	if m == nil {
		return false
	}
	if m.sessionBound {
		acc.responseStatus = 400
		model.WriteRequestError(w, req, model.ErrBadRequest("mock Responses requests require full history and foreground execution"))
		return true
	}
	m.acc = acc
	keyID := middleware.APIKeyFromContext(req.Context()).Key.ID
	key := fmt.Sprintf("%d:%s", keyID, m.digest)
	for {
		wait := make(chan struct{})
		active, loaded := m.pending.LoadOrStore(key, wait)
		if !loaded {
			m.unlock = func() { m.pending.Delete(key); close(wait) }
			break
		}
		select {
		case <-req.Context().Done():
			return true
		case <-(active.(chan struct{})):
		}
	}
	r, err := m.db.FindMock(req.Context(), keyID, m.digest)
	if err != nil {
		acc.responseStatus = 500
		model.WriteRequestError(w, req, model.ErrInternal("mock lookup failed"))
		return true
	}
	if (r != nil || m.mode == "must") && (acc.endpoint == "/v1/decisions" || acc.endpoint == "/v1/systemone") {
		w.Header().Set("X-Request-Cost", "0")
	}
	if r == nil {
		w.Header().Set("X-SLP-Mock-Status", "miss")
		if m.mode == "must" {
			m.outcome = "required-miss"
			acc.mockLocal = true
			acc.streaming = stream
			acc.responseStatus = 404
			e := model.ErrNotFound("mock_miss: no recording for this request")
			e.Code = "mock_miss"
			setAccountingHeaders(w, localMockRecord(acc))
			model.WriteRequestError(w, req, e)
			return true
		}
		m.outcome = "miss-incomplete"
		m.writer.disabled = m.retention == 0
		return false
	}
	// Waiting on a prior timed hit would serialize all replays. Release immediately.
	if m.unlock != nil {
		m.unlock()
		m.unlock = nil
	}
	m.outcome = "hit"
	m.id = r.ID
	acc.mockLocal = true
	acc.streaming = stream
	w.Header().Set("X-SLP-Mock-Status", "hit")
	w.Header().Set("X-SLP-Mock-ID", r.ID)
	acc.err = replayMock(req.Context(), w, r, m.writer.start, m.fast, acc.inline, localMockRecord(acc))
	return true
}

func localMockRecord(acc *callAccounting) *accounting.Record {
	r := acc.collector.Snapshot(true)
	zero := "0"
	var tokens int64
	r.Coverage = "complete"
	r.Cost.Source = "mock"
	r.Cost.Amount = &zero
	r.Usage = accounting.Usage{Source: "mock", InputTokens: &tokens, OutputTokens: &tokens, TotalTokens: &tokens}
	return r
}

func (m *mockCall) finish(ctx context.Context) {
	if m.acc == nil || m.outcome == "" {
		return
	}
	dbctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	w := m.writer
	if m.outcome == "miss-incomplete" && m.retention == 0 {
		m.outcome = "miss-unsaved"
	}
	if m.outcome == "miss-incomplete" && !w.disabled && m.acc.err == nil && w.status >= 200 && w.status < 300 && w.body.Len() > 0 && mockComplete(m.acc.endpoint, w.Header().Get("Content-Type"), w.body.Bytes()) {
		now := time.Now()
		expires, _ := storage.MockExpiry(m.retention, now)
		rec := &storage.Recording{
			MockInfo: storage.MockInfo{
				// Version 7 IDs increase with time, so recordings made in the
				// same millisecond still list newest first.
				ID: uuid.Must(uuid.NewV7()).String(), KeyID: middleware.APIKeyFromContext(m.acc.ctx).Key.ID,
				Model: m.acc.model, Endpoint: m.acc.endpoint, RequestID: middleware.RequestIDFromContext(m.acc.ctx),
				CreatedMS: now.UnixMilli(), ExpiresMS: expires, DurationUS: now.Sub(w.start).Microseconds(),
				Size: w.body.Len(), Flushes: len(w.flushes),
			},
			Response: storage.MockResponse{
				ContentType: w.Header().Get("Content-Type"), APIRevision: w.Header().Get("Api-Revision"),
				Status: w.status, HeaderUS: w.headerUS, Body: w.body.String(), Flushes: w.flushes,
			},
		}
		won, err := m.db.PublishMock(dbctx, m.digest, rec)
		if err != nil {
			slog.Error("publishing mock", "error", err)
		} else if won {
			m.id = rec.ID
			m.outcome = "miss-recorded"
		} else {
			m.outcome = "miss-raced"
		}
	}
	if err := m.db.LogMock(dbctx, m.acc.collector.Snapshot(false).ID, m.outcome, m.id, m.fast); err != nil {
		slog.Error("logging mock outcome", "error", err)
	}
}

func mockComplete(endpoint, contentType string, body []byte) bool {
	if !strings.HasPrefix(contentType, "text/event-stream") {
		if !json.Valid(body) {
			return false
		}
		if endpoint == "/v1/responses" {
			var r struct{ Status string }
			return json.Unmarshal(body, &r) == nil && r.Status == "completed"
		}
		return true
	}
	// Require the protocol's final success event. HTTP 200 is already committed
	// when a provider drops a stream or sends an in-band failure.
	reader := provider.NewSSEReader(bytes.NewReader(body))
	terminal := false
	for {
		_, data, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return false
		}
		if bytes.Equal(data, []byte("[DONE]")) {
			continue
		}
		var event struct {
			Type    string
			Error   json.RawMessage
			Choices []struct {
				FinishReason string `json:"finish_reason"`
			}
			Candidates     []struct{ FinishReason string }
			PromptFeedback struct{ BlockReason string }
		}
		if json.Unmarshal(data, &event) != nil || (len(event.Error) > 0 && string(event.Error) != "null") {
			return false
		}
		switch endpoint {
		case "/v1/chat/completions":
			for _, c := range event.Choices {
				terminal = terminal || c.FinishReason != ""
			}
		case "/v1/messages":
			terminal = terminal || event.Type == "message_stop"
		case "/v1/responses":
			terminal = terminal || event.Type == "response.completed"
		default:
			for _, c := range event.Candidates {
				terminal = terminal || c.FinishReason != ""
			}
			terminal = terminal || event.PromptFeedback.BlockReason != ""
		}
	}
	return terminal
}
