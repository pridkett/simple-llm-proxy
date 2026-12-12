package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

// ADR 027: only completed attempts in final records inside the window count.
func TestAudioCreditTotals(t *testing.T) {
	s := newTestStorage(t)
	ctx := context.Background()
	record := func(id string, credits int64, final bool) *accounting.Record {
		c := accounting.New(id, nil)
		actx := c.Begin(ctx, "elevenlabs", "narrator", "eleven_v3", "d", "", "", nil)
		rate := "0.0002"
		accounting.ObserveAudioGeneration(actx, accounting.AudioGenerationUsage{
			Operation: "text_to_speech", Account: "el_000000000001", CharacterCost: &credits, USDPerCredit: &rate,
		})
		accounting.EndAttempt(actx, nil)
		if err := s.PutAccounting(ctx, c.Snapshot(false)); err != nil {
			t.Fatal(err)
		}
		rec := c.Snapshot(true)
		if final {
			entry := storage.AccountingLog(rec, "narrator", "/v1/text-to-speech", time.Now())
			if _, err := s.FinalizeAccounting(ctx, rec, entry); err != nil {
				t.Fatal(err)
			}
		}
		return rec
	}
	record("recent", 6, true)
	old := record("old", 1000, true)
	record("pending", 50, false)
	if _, err := s.db.ExecContext(ctx, `UPDATE request_accounting SET created_at = datetime('now', '-40 days') WHERE id = ?`, old.ID); err != nil {
		t.Fatal(err)
	}

	totals, err := s.AudioCreditTotals(ctx, time.Now().AddDate(0, 0, -30))
	if err != nil {
		t.Fatal(err)
	}
	got := totals["el_000000000001"]
	if len(totals) != 1 || got.Calls != 1 || got.CreditedCalls != 1 || got.Credits != 6 || got.PricedCalls != 1 || got.EstimatedUSD != "0.0012" {
		t.Fatalf("30-day totals = %+v", totals)
	}
	if totals, _ = s.AudioCreditTotals(ctx, time.Now().AddDate(0, 0, -60)); totals["el_000000000001"].Credits != 1006 {
		t.Fatalf("60-day totals = %+v", totals)
	}
	if totals, _ = s.AudioCreditTotals(ctx, time.Now().Add(time.Hour)); len(totals) != 0 {
		t.Fatalf("future window = %+v", totals)
	}
}
