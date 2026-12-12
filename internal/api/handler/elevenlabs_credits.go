package handler

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
	"github.com/pwagstro/simple_llm_proxy/internal/router"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

// creditStore sums the credits the proxy recorded per upstream account.
type creditStore interface {
	AudioCreditTotals(context.Context, time.Time) (map[string]storage.AudioCreditTotal, error)
}

// subscriptionTimeout bounds each account's live meter read.
const subscriptionTimeout = 10 * time.Second

// creditFallbackWindow is the proxy window used when the account's period is unknown.
const creditFallbackDays = 30

type creditAccountReport struct {
	Account      string                    `json:"account"`
	Models       []string                  `json:"models"`
	Subscription *creditSubscriptionReport `json:"subscription,omitempty"`
	Error        string                    `json:"error,omitempty"`
	Proxy        creditProxyReport         `json:"proxy"`
}

type creditSubscriptionReport struct {
	Tier             string                  `json:"tier"`
	Status           string                  `json:"status"`
	CreditsUsed      int64                   `json:"credits_used"`
	CreditsLimit     int64                   `json:"credits_limit"`
	CreditsRemaining int64                   `json:"credits_remaining"`
	PeriodStart      *time.Time              `json:"period_start,omitempty"`
	PeriodResetsAt   *time.Time              `json:"period_resets_at,omitempty"`
	RefreshPeriod    string                  `json:"refresh_period,omitempty"`
	CurrentOverage   *provider.CreditOverage `json:"current_overage,omitempty"`
}

type creditProxyReport struct {
	Since time.Time `json:"since"`
	storage.AudioCreditTotal
	// ShareOfUsed is the proxy's credits over the account's credits used.
	ShareOfUsed *float64 `json:"share_of_used,omitempty"`
	// RecordsComplete is false when retention has deleted part of the window.
	RecordsComplete bool `json:"records_complete"`
}

// AdminElevenLabsCredits reconciles each ElevenLabs account's credit meter with
// the credits the proxy recorded for it this period (ADR 027).
func AdminElevenLabsCredits(r *router.Router, store storage.Storage, getCfg func() *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if user := middleware.UserFromContext(req.Context()); user == nil || !user.IsAdmin {
			model.WriteError(w, model.ErrForbidden("admin required"))
			return
		}
		meters := map[string]provider.CreditMeterProvider{}
		models := map[string][]string{}
		for _, d := range r.Deployments() {
			meter, ok := d.Provider.(provider.CreditMeterProvider)
			if !ok {
				continue
			}
			account := meter.CreditAccount()
			meters[account] = meter
			if !slices.Contains(models[account], d.ModelName) {
				models[account] = append(models[account], d.ModelName)
			}
		}

		reports := make([]creditAccountReport, 0, len(meters))
		for account := range meters {
			sort.Strings(models[account])
			reports = append(reports, creditAccountReport{Account: account, Models: models[account]})
		}
		sort.Slice(reports, func(i, j int) bool { return reports[i].Account < reports[j].Account })

		var wg sync.WaitGroup
		subs := make([]*provider.CreditSubscription, len(reports))
		for i := range reports {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(req.Context(), subscriptionTimeout)
				defer cancel()
				sub, err := meters[reports[i].Account].CreditSubscription(ctx)
				if err != nil {
					reports[i].Error = err.Error()
					return
				}
				subs[i] = sub
			}(i)
		}
		wg.Wait()

		now := time.Now().UTC()
		retention := 0
		if cfg := getCfg(); cfg != nil {
			retention = cfg.GeneralSettings.LogRetentionDays
		}
		totals := map[time.Time]map[string]storage.AudioCreditTotal{}
		credits, _ := store.(creditStore)
		for i := range reports {
			report := &reports[i]
			since := now.AddDate(0, 0, -creditFallbackDays)
			if sub := subs[i]; sub != nil {
				report.Subscription = subscriptionReport(sub)
				if start := report.Subscription.PeriodStart; start != nil {
					since = *start
				}
			}
			report.Proxy.Since = since
			report.Proxy.RecordsComplete = retention <= 0 || !since.Before(now.AddDate(0, 0, -retention))
			report.Proxy.EstimatedUSD = "0"
			if credits == nil {
				continue
			}
			byAccount, cached := totals[since]
			if !cached {
				var err error
				if byAccount, err = credits.AudioCreditTotals(req.Context(), since); err != nil {
					model.WriteError(w, model.ErrInternal("failed to read recorded credits"))
					return
				}
				totals[since] = byAccount
			}
			if total, ok := byAccount[report.Account]; ok {
				report.Proxy.AudioCreditTotal = total
			}
			if sub := report.Subscription; sub != nil && sub.CreditsUsed > 0 {
				share := math.Round(float64(report.Proxy.Credits)/float64(sub.CreditsUsed)*1000) / 1000
				report.Proxy.ShareOfUsed = &share
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"accounts": reports, "generated_at": now})
	}
}

// subscriptionReport derives the period start, which ElevenLabs doesn't
// report, from the next reset and the refresh period (one month by default).
func subscriptionReport(sub *provider.CreditSubscription) *creditSubscriptionReport {
	report := &creditSubscriptionReport{
		Tier: sub.Tier, Status: sub.Status, CreditsUsed: sub.Used, CreditsLimit: sub.Limit,
		CreditsRemaining: max(0, sub.Limit-sub.Used), PeriodResetsAt: sub.ResetsAt,
		RefreshPeriod: sub.RefreshPeriod, CurrentOverage: sub.Overage,
	}
	if sub.ResetsAt != nil {
		months := map[string]int{"3_month_period": 3, "6_month_period": 6, "annual_period": 12}[sub.RefreshPeriod]
		if months == 0 {
			months = 1
		}
		start := sub.ResetsAt.AddDate(0, -months, 0)
		report.PeriodStart = &start
	}
	return report
}
