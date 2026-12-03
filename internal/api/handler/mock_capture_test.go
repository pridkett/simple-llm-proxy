package handler

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

func TestMockTimingAndCancellation(t *testing.T) {
	start := time.Now()
	if err := waitMock(context.Background(), start, 15000, false); err != nil || time.Since(start) < 15*time.Millisecond {
		t.Fatal("timed replay returned early", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitMock(ctx, time.Now(), 60000000, true); err != nil {
		t.Fatal("fast playback waited", err)
	}
	cancel()
	if err := waitMock(ctx, time.Now(), 60000000, false); err == nil {
		t.Fatal("cancellation ignored")
	}
	w := mockWriter{ResponseWriter: httptest.NewRecorder(), start: start}
	w.Write([]byte("first"))
	w.Flush()
	w.Write([]byte("second"))
	w.Flush()
	if len(w.flushes) != 2 || w.flushes[0].End != 5 || w.flushes[1].End != 11 || w.flushes[0].AtUS > w.flushes[1].AtUS {
		t.Fatal(w.flushes)
	}
}
