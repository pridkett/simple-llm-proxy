package storage

import (
	"context"
	"fmt"
	"time"
)

// Time.Duration is used when scheduling playback and computing expiry.
const MaxMockRetentionMinutes = int64((1<<63 - 1) / time.Minute)

func MockExpiry(minutes int64, from time.Time) (*int64, error) {
	if minutes < 0 {
		return nil, nil
	}
	if minutes > MaxMockRetentionMinutes {
		return nil, fmt.Errorf("retention_minutes exceeds the supported range")
	}
	ms := from.Add(time.Duration(minutes) * time.Minute).UnixMilli()
	return &ms, nil
}

type MockInfo struct {
	ID         string `json:"id"`
	KeyID      int64  `json:"key_id"`
	Model      string `json:"model"`
	Endpoint   string `json:"endpoint"`
	RequestID  string `json:"request_id"`
	CreatedMS  int64  `json:"created_ms"`
	ExpiresMS  *int64 `json:"expires_ms"`
	DurationUS int64  `json:"duration_us"`
	Size       int    `json:"size_bytes"`
	Flushes    int    `json:"flush_count"`
}
type MockFlush struct {
	AtUS int64 `json:"at_us"`
	End  int   `json:"end"`
}
type MockResponse struct {
	ContentType string      `json:"content_type"`
	APIRevision string      `json:"api_revision,omitempty"`
	Status      int         `json:"status"`
	HeaderUS    int64       `json:"header_us"`
	Body        string      `json:"body"`
	Flushes     []MockFlush `json:"flushes,omitempty"`
}
type Recording struct {
	MockInfo
	Response MockResponse `json:"response"`
}
type MockStore interface {
	FindMock(context.Context, int64, string) (*Recording, error)
	PublishMock(context.Context, string, *Recording) (bool, error)
	PurgeMocks(context.Context) error
	LogMock(context.Context, string, string, string, bool) error
}
