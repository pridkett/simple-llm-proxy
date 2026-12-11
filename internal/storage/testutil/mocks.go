package testutil

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

func MockContract(t *testing.T, ctx context.Context, s storage.Storage) {
	t.Helper()
	db := s.(storage.MockStore)
	team, err := s.CreateTeam(ctx, "mock")
	if err != nil {
		t.Fatal(err)
	}
	app, err := s.CreateApplication(ctx, team.ID, "mock")
	if err != nil {
		t.Fatal(err)
	}
	key, err := s.CreateAPIKey(ctx, app.ID, "mock", "prefix", "mock-hash", nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	past := now - 1000
	r := storage.Recording{MockInfo: storage.MockInfo{ID: "old", KeyID: key.ID, CreatedMS: past - 1000, ExpiresMS: &past}}
	publish := func(hash string, want bool) {
		t.Helper()
		won, err := db.PublishMock(ctx, hash, &r)
		if err != nil || won != want {
			t.Fatalf("publish: won=%v err=%v", won, err)
		}
	}
	publish("same", true)
	if got, err := db.FindMock(ctx, key.ID, "same"); err != nil || got != nil {
		t.Fatal("expired record visible", err)
	}
	r.ID = "purge"
	publish("different", true)
	r.ID = "winner"
	r.CreatedMS = now
	r.ExpiresMS = nil
	publish("same", true)
	r.ID = "loser"
	publish("same", false)
	if err := db.PurgeMocks(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.(interface{ DB() *sql.DB }).DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM response_mocks").Scan(&count); err != nil || count != 1 {
		t.Fatalf("purge: count=%d err=%v", count, err)
	}
	if got, err := db.FindMock(ctx, key.ID, "same"); err != nil || got == nil || got.ID != "winner" {
		t.Fatal("lost first retained answer", err)
	}
	manage := s.(storage.MockManagement)
	items, err := manage.ListMocks(ctx, key.ID, 10, 0)
	if err != nil || len(items) != 1 || items[0].ID != "winner" {
		t.Fatalf("list: %v %v", items, err)
	}
	if changed, err := manage.DeleteMock(ctx, key.ID+1, "winner"); err != nil || changed {
		t.Fatal("foreign key deleted recording", err)
	}
	expires := time.Now().Add(time.Hour).UnixMilli()
	if changed, err := manage.SetMockExpiry(ctx, key.ID, "winner", &expires); err != nil || !changed {
		t.Fatal("retention update failed", err)
	}
	got, err := manage.GetMock(ctx, key.ID, "winner")
	if err != nil || got == nil || got.ExpiresMS == nil || *got.ExpiresMS != expires {
		t.Fatal("retention mismatch", err)
	}
	if changed, err := manage.DeleteMock(ctx, key.ID, "winner"); err != nil || !changed {
		t.Fatal("delete failed", err)
	}

	// Recordings published in the same millisecond list newest first by their
	// time-ordered IDs (#214).
	r.CreatedMS = now
	var published []string
	for _, hash := range []string{"tie-a", "tie-b", "tie-c"} {
		r.ID = uuid.Must(uuid.NewV7()).String()
		published = append(published, r.ID)
		publish(hash, true)
	}
	for offset, want := range []string{published[2], published[1], published[0]} {
		items, err := manage.ListMocks(ctx, key.ID, 1, offset)
		if err != nil || len(items) != 1 || items[0].ID != want {
			t.Fatalf("same-millisecond page %d: %v %v, want %s", offset, items, err, want)
		}
	}

}
