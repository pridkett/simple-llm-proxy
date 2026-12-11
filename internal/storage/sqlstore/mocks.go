package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

const MockSchema = `
CREATE TABLE IF NOT EXISTS response_mocks (
 id TEXT PRIMARY KEY, api_key_id BIGINT NOT NULL REFERENCES api_keys(id) ON DELETE CASCADE,
 fingerprint TEXT NOT NULL, model TEXT NOT NULL, endpoint TEXT NOT NULL, request_id TEXT NOT NULL,
 created_ms BIGINT NOT NULL, expires_ms BIGINT, duration_us BIGINT NOT NULL,
 size_bytes INTEGER NOT NULL, flush_count INTEGER NOT NULL, payload TEXT NOT NULL,
 UNIQUE(api_key_id, fingerprint)
);
CREATE INDEX IF NOT EXISTS idx_mocks_owner ON response_mocks(api_key_id, created_ms DESC, id);
CREATE INDEX IF NOT EXISTS idx_mocks_expiry ON response_mocks(expires_ms) WHERE expires_ms IS NOT NULL;
CREATE TABLE IF NOT EXISTS mock_calls (
 accounting_id TEXT PRIMARY KEY REFERENCES request_accounting(id) ON DELETE CASCADE,
 outcome TEXT NOT NULL, mock_id TEXT NOT NULL, fast BOOLEAN NOT NULL
);`

// MockOrderIndex matches the newest-first listing order, which breaks
// same-millisecond ties by the time-ordered recording ID.
const MockOrderIndex = `DROP INDEX IF EXISTS idx_mocks_owner;
CREATE INDEX idx_mocks_owner ON response_mocks(api_key_id, created_ms DESC, id DESC);`

const mockColumns = "id,api_key_id,model,endpoint,request_id,created_ms,expires_ms,duration_us,size_bytes,flush_count"
const liveMock = "(expires_ms IS NULL OR expires_ms > ?)"

func scanMock(row *sql.Row) (*storage.Recording, error) {
	var r storage.Recording
	var payload string
	err := row.Scan(&r.ID, &r.KeyID, &r.Model, &r.Endpoint, &r.RequestID, &r.CreatedMS, &r.ExpiresMS, &r.DurationUS, &r.Size, &r.Flushes, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(payload), &r.Response); err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Storage) FindMock(ctx context.Context, owner int64, fingerprint string) (*storage.Recording, error) {
	return scanMock(s.db.QueryRowContext(ctx, s.bind("SELECT "+mockColumns+",payload FROM response_mocks WHERE api_key_id=? AND fingerprint=? AND "+liveMock), owner, fingerprint, time.Now().UnixMilli()))
}

func (s *Storage) PublishMock(ctx context.Context, fingerprint string, r *storage.Recording) (bool, error) {
	payload, err := json.Marshal(r.Response)
	if err != nil {
		return false, err
	}
	result, err := s.db.ExecContext(ctx, s.bind(`INSERT INTO response_mocks (`+mockColumns+`,fingerprint,payload)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(api_key_id,fingerprint) DO UPDATE SET
 id=excluded.id, model=excluded.model, endpoint=excluded.endpoint, request_id=excluded.request_id,
 created_ms=excluded.created_ms, expires_ms=excluded.expires_ms, duration_us=excluded.duration_us,
 size_bytes=excluded.size_bytes, flush_count=excluded.flush_count, payload=excluded.payload
 WHERE response_mocks.expires_ms <= excluded.created_ms`), r.ID, r.KeyID, r.Model, r.Endpoint, r.RequestID, r.CreatedMS, r.ExpiresMS, r.DurationUS, r.Size, r.Flushes, fingerprint, string(payload))
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}

func (s *Storage) PurgeMocks(ctx context.Context) error {
	now := time.Now().UnixMilli()
	for {
		result, err := s.db.ExecContext(ctx, s.bind(`DELETE FROM response_mocks WHERE expires_ms <= ? AND id IN (SELECT id FROM response_mocks WHERE expires_ms <= ? LIMIT 500)`), now, now)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
	}
}

func (s *Storage) LogMock(ctx context.Context, accountingID, outcome, id string, fast bool) error {
	_, err := s.db.ExecContext(ctx, s.bind("INSERT INTO mock_calls(accounting_id,outcome,mock_id,fast) VALUES(?,?,?,?)"), accountingID, outcome, id, fast)
	return err
}
