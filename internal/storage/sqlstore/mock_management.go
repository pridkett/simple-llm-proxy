package sqlstore

import (
	"context"
	"database/sql"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

func (s *Storage) ListMocks(ctx context.Context, owner int64, limit, offset int) ([]storage.MockInfo, error) {
	rows, err := s.db.QueryContext(ctx, s.bind("SELECT "+mockColumns+" FROM response_mocks WHERE api_key_id=? AND "+liveMock+" ORDER BY created_ms DESC,id DESC LIMIT ? OFFSET ?"), owner, time.Now().UnixMilli(), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []storage.MockInfo{}
	for rows.Next() {
		var r storage.MockInfo
		if err := rows.Scan(&r.ID, &r.KeyID, &r.Model, &r.Endpoint, &r.RequestID, &r.CreatedMS, &r.ExpiresMS, &r.DurationUS, &r.Size, &r.Flushes); err != nil {
			return nil, err
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func (s *Storage) GetMock(ctx context.Context, owner int64, id string) (*storage.Recording, error) {
	return scanMock(s.db.QueryRowContext(ctx, s.bind("SELECT "+mockColumns+",payload FROM response_mocks WHERE api_key_id=? AND id=? AND "+liveMock), owner, id, time.Now().UnixMilli()))
}

func (s *Storage) SetMockExpiry(ctx context.Context, owner int64, id string, expires *int64) (bool, error) {
	return mockChanged(s.db.ExecContext(ctx, s.bind("UPDATE response_mocks SET expires_ms=? WHERE api_key_id=? AND id=? AND "+liveMock), expires, owner, id, time.Now().UnixMilli()))
}

func (s *Storage) DeleteMock(ctx context.Context, owner int64, id string) (bool, error) {
	return mockChanged(s.db.ExecContext(ctx, s.bind("DELETE FROM response_mocks WHERE api_key_id=? AND id=? AND "+liveMock), owner, id, time.Now().UnixMilli()))
}
func mockChanged(result sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n == 1, err
}
