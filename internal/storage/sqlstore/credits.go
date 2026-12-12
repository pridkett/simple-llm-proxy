package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

// AudioCreditTotals sums, per upstream account, the completed audio attempts in
// final accounting records created at or after since (ADR 027). The LIKE filter
// only narrows the scan; each record is decoded before it counts.
func (s *Storage) AudioCreditTotals(ctx context.Context, since time.Time) (map[string]storage.AudioCreditTotal, error) {
	query := `SELECT record_json FROM request_accounting WHERE created_at >= ? AND state = 'final' AND record_json LIKE ?`
	if s.dialect == SQLite {
		query = `SELECT record_json FROM request_accounting WHERE created_at >= datetime(?) AND state = 'final' AND record_json LIKE ?`
	}
	rows, err := s.db.QueryContext(ctx, s.bind(query), since.UTC(), `%"account":"%`)
	if err != nil {
		return nil, fmt.Errorf("reading audio credits: %w", err)
	}
	defer rows.Close()
	totals := map[string]storage.AudioCreditTotal{}
	usd := map[string]*big.Rat{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("reading audio credits: %w", err)
		}
		var record accounting.Record
		if json.Unmarshal([]byte(data), &record) != nil {
			continue
		}
		for _, a := range record.Attempts {
			u := a.AudioGeneration
			if u == nil || u.Account == "" || a.Status != "completed" {
				continue
			}
			t := totals[u.Account]
			t.Calls++
			if u.CharacterCost != nil && *u.CharacterCost >= 0 {
				t.CreditedCalls++
				t.Credits += *u.CharacterCost
			}
			if a.Cost.Amount != nil {
				if amount, ok := new(big.Rat).SetString(*a.Cost.Amount); ok {
					t.PricedCalls++
					if usd[u.Account] == nil {
						usd[u.Account] = new(big.Rat)
					}
					usd[u.Account].Add(usd[u.Account], amount)
				}
			}
			totals[u.Account] = t
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading audio credits: %w", err)
	}
	for account, t := range totals {
		t.EstimatedUSD = "0"
		if sum := usd[account]; sum != nil {
			t.EstimatedUSD = decimalString(sum)
		}
		totals[account] = t
	}
	return totals, nil
}

// decimalString formats an exact decimal sum without trailing zeros.
func decimalString(r *big.Rat) string {
	s := strings.TrimRight(r.FloatString(12), "0")
	return strings.TrimSuffix(s, ".")
}
