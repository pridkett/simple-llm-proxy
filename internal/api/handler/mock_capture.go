package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

// Capture client-visible bytes while the normal writer continues to stream to the caller.
type mockWriter struct {
	http.ResponseWriter
	start    time.Time
	status   int
	headerUS int64
	body     bytes.Buffer
	flushes  []storage.MockFlush
	disabled bool
}

const maxMockBytes = 8 << 20
const maxMockFlushes = 65536

func (w *mockWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *mockWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		w.headerUS = time.Since(w.start).Microseconds()
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *mockWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	if err != nil || n != len(p) || len(p) > maxMockBytes-w.body.Len() {
		w.disabled = true
	}
	if !w.disabled {
		w.body.Write(p)
	}
	return n, err
}
func (w *mockWriter) Flush() { _ = w.FlushError() }
func (w *mockWriter) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err != nil || len(w.flushes) >= maxMockFlushes {
		w.disabled = true
	}
	if !w.disabled {
		w.flushes = append(w.flushes, storage.MockFlush{AtUS: time.Since(w.start).Microseconds(), End: w.body.Len()})
	}
	return err
}

func waitMock(ctx context.Context, start time.Time, us int64, fast bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay := time.Until(start.Add(time.Duration(us) * time.Microsecond)); !fast && delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

func replayMock(ctx context.Context, w http.ResponseWriter, r *storage.Recording, start time.Time, fast bool, inline bool, account *accounting.Record) error {
	p := r.Response
	if err := waitMock(ctx, start, p.HeaderUS, fast); err != nil {
		return err
	}
	w.Header().Set("Content-Type", p.ContentType)
	if p.APIRevision != "" {
		w.Header().Set("Api-Revision", p.APIRevision)
	}
	w.Header().Set("Cache-Control", "no-store")
	if len(p.Flushes) > 0 {
		w.Header().Set("X-Accel-Buffering", "no")
	}
	setAccountingHeaders(w, account)
	w.WriteHeader(p.Status)
	offset := 0
	write := func(end int) error {
		if end < offset || end > len(p.Body) {
			return fmt.Errorf("invalid mock flush offset")
		}
		data := p.Body[offset:end]
		offset = end
		if data == "" {
			return nil
		}
		if inline {
			data = replaceMockAccounting(data, account)
		}
		_, err := fmt.Fprint(w, data)
		return err
	}
	for _, f := range p.Flushes {
		if err := waitMock(ctx, start, f.AtUS, fast); err != nil {
			return err
		}
		if err := write(f.End); err != nil {
			return err
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			return err
		}
	}
	if err := waitMock(ctx, start, r.DurationUS, fast); err != nil {
		return err
	}
	return write(len(p.Body))
}

// Only replace SLP's top-level inline accounting object. Tool arguments and quoted
// model output containing the same field name remain ordinary recorded content.
func replaceMockAccounting(data string, account *accounting.Record) string {
	if !strings.Contains(data, `"proxy_accounting"`) {
		return data
	}
	lines := strings.Split(data, "\n")
	for i, line := range lines {
		payload, isEvent := strings.CutPrefix(line, "data: ")
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(payload), &obj) != nil || obj["proxy_accounting"] == nil {
			continue
		}
		obj["proxy_accounting"], _ = json.Marshal(account)
		b, _ := json.Marshal(obj)
		lines[i] = string(b)
		if isEvent {
			lines[i] = "data: " + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}
