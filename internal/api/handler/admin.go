package handler

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/router"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
	"github.com/pwagstro/simple_llm_proxy/internal/storage/database"
)

type adminStatusResponse struct {
	Status         string                   `json:"status"`
	UptimeSeconds  int64                    `json:"uptime_seconds"`
	Models         []router.ModelStatusInfo `json:"models"`
	Pools          []router.PoolStatusInfo  `json:"pools"`
	RouterSettings routerSettingsJSON       `json:"router_settings"`
}

// routerSettingsJSON is a JSON-friendly version of RouterSettings.
type routerSettingsJSON struct {
	RoutingStrategy string `json:"routing_strategy"`
	NumRetries      int    `json:"num_retries"`
	AllowedFails    int    `json:"allowed_fails"`
	CooldownTime    string `json:"cooldown_time"`
}

// AdminStatus handles GET /admin/status.
func AdminStatus(r *router.Router, startTime time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		settings := r.Settings()
		resp := adminStatusResponse{
			Status:        "healthy",
			UptimeSeconds: int64(time.Now().Sub(startTime.Round(0)).Seconds()),
			Models:        r.GetStatus(),
			Pools:         r.GetPoolStatus(),
			RouterSettings: routerSettingsJSON{
				RoutingStrategy: settings.RoutingStrategy,
				NumRetries:      settings.NumRetries,
				AllowedFails:    settings.AllowedFails,
				CooldownTime:    settings.CooldownTime.String(),
			},
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}
}

// configModelEntry is a sanitized model config for the API response.
type configModelEntry struct {
	Decision    *config.DecisionConfig `json:"decision,omitempty"`
	ModelName   string                 `json:"model_name"`
	Provider    string                 `json:"provider"`
	ActualModel string                 `json:"actual_model"`
	APIKeySet   bool                   `json:"api_key_set"`
	APIBase     string                 `json:"api_base,omitempty"`
	RPM         int                    `json:"rpm,omitempty"`
	TPM         int                    `json:"tpm,omitempty"`
}

type adminConfigResponse struct {
	ModelList       []configModelEntry `json:"model_list"`
	RouterSettings  routerSettingsJSON `json:"router_settings"`
	GeneralSettings struct {
		MasterKeySet bool   `json:"master_key_set"`
		DatabaseURL  string `json:"database_url"`
		Port         int    `json:"port"`
	} `json:"general_settings"`
}

// AdminConfig handles GET /admin/config.
// Secrets (API keys, master key) are never returned.
// getCfg is called on each request so the response reflects the latest reloaded config.
func AdminConfig(getCfg func() *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		cfg := getCfg()
		models := make([]configModelEntry, 0, len(cfg.ModelList))
		for _, mc := range cfg.ModelList {
			parsed := config.ParseModelString(mc.LiteLLMParams.Model)
			models = append(models, configModelEntry{
				ModelName:   mc.ModelName,
				Decision:    mc.Decision,
				Provider:    parsed.Provider,
				ActualModel: parsed.ModelName,
				APIKeySet:   mc.LiteLLMParams.APIKey != "",
				APIBase:     mc.LiteLLMParams.APIBase,
				RPM:         mc.RPM,
				TPM:         mc.TPM,
			})
		}

		settings := cfg.RouterSettings
		resp := adminConfigResponse{
			ModelList: models,
			RouterSettings: routerSettingsJSON{
				RoutingStrategy: settings.RoutingStrategy,
				NumRetries:      settings.NumRetries,
				AllowedFails:    settings.AllowedFails,
				CooldownTime:    settings.CooldownTime.String(),
			},
		}
		resp.GeneralSettings.MasterKeySet = cfg.GeneralSettings.MasterKey != ""
		resp.GeneralSettings.DatabaseURL = database.RedactedURL(cfg.GeneralSettings.DatabaseURL)
		resp.GeneralSettings.Port = cfg.GeneralSettings.Port

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}
}

type reloadResponse struct {
	Status string `json:"status"`
}

// AdminReload handles POST /admin/reload.
// It re-reads the config file and updates the router with the new configuration.
// Note: changes to master_key, port, and database_url require a server restart.
func AdminReload(reloader *config.Reloader, r *router.Router) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		_, err := reloader.ReloadWithApply(r.Reload)
		if err != nil {
			model.WriteError(w, model.ErrInternalServer("failed to reload config", err))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reloadResponse{Status: "ok"})
	}
}

type logEntry struct {
	MockOutcome  string `json:"mock_outcome,omitempty"`
	MockID       string `json:"mock_id,omitempty"`
	MockFast     bool   `json:"mock_fast,omitempty"`
	AccountingID string `json:"accounting_id,omitempty"`
	CostSource   string `json:"cost_source,omitempty"`
	CostKnown    *bool  `json:"cost_known"`
	CostCoverage string `json:"cost_coverage,omitempty"`

	RequestID     string    `json:"request_id"`
	SessionID     string    `json:"session_id"`
	ClientUserID  string    `json:"client_user_id"`
	Model         string    `json:"model"`
	Provider      string    `json:"provider"`
	Endpoint      string    `json:"endpoint"`
	InputTokens   int       `json:"prompt_tokens"`     // JSON key kept for frontend compatibility
	OutputTokens  int       `json:"completion_tokens"` // JSON key kept for frontend compatibility
	TotalTokens   int       `json:"total_tokens"`
	UsageKnown    bool      `json:"usage_known"`
	TotalCost     float64   `json:"total_cost"`
	StatusCode    int       `json:"status_code"`
	LatencyMS     int64     `json:"latency_ms"`
	TTFTMs        *int64    `json:"ttft_ms"`
	RequestTime   time.Time `json:"request_time"`
	IsStreaming   bool      `json:"is_streaming"`
	DeploymentKey string    `json:"deployment_key"`
	APIKeyID      *int64    `json:"api_key_id"`
	KeyName       string    `json:"key_name"`
	AppName       string    `json:"app_name"`
	TeamName      string    `json:"team_name"`
}

type adminLogsResponse struct {
	Logs   []logEntry `json:"logs"`
	Total  int        `json:"total"`
	Limit  int        `json:"limit"`
	Offset int        `json:"offset"`
}

// AdminLogs handles GET /admin/logs.
// Optional query params: model, team_id, app_id (for filtering).
func AdminLogs(store storage.Storage) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if store == nil {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(adminLogsResponse{Logs: []logEntry{}})
			return
		}

		limit := 50
		offset := 0
		if v := req.URL.Query().Get("limit"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
				limit = n
			}
		}
		if v := req.URL.Query().Get("offset"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				offset = n
			}
		}

		// Parse optional filter params.
		var filters storage.LogsFilter
		filters.Mock = req.URL.Query().Get("mock")
		switch filters.Mock {
		case "", "requested", "hit", "miss":
		default:
			model.WriteError(w, model.ErrBadRequest("invalid mock filter"))
			return
		}
		filters.RequestType = req.URL.Query().Get("request_type")
		if filters.RequestType != "" && filters.RequestType != "decision" && filters.RequestType != "other" {
			model.WriteError(w, model.ErrBadRequest("request_type must be decision or other"))
			return
		}
		filters.Model = req.URL.Query().Get("model")
		filters.SessionID = req.URL.Query().Get("session_id")
		filters.ClientUserID = req.URL.Query().Get("client_user_id")
		if v := req.URL.Query().Get("team_id"); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				filters.TeamID = &n
			}
		}
		if v := req.URL.Query().Get("app_id"); v != "" {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
				filters.AppID = &n
			}
		}

		// API-01: parse additional server-side filter params (per D-08)
		filters.Provider = req.URL.Query().Get("provider")
		filters.PoolName = req.URL.Query().Get("pool_name")
		if v := req.URL.Query().Get("key_id"); v != "" {
			filters.KeyID = parseOptionalInt64(v) // reuse from spend.go — handles "0" and non-numeric → nil
		}
		if v := req.URL.Query().Get("date_from"); v != "" {
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				filters.DateFrom = &t
			}
			// parse error → filter silently not applied (D-08)
		}
		if v := req.URL.Query().Get("date_to"); v != "" {
			if t, err := time.Parse(time.RFC3339, v); err == nil {
				filters.DateTo = &t
			}
		}

		if v := req.URL.Query().Get("date_before"); v != "" {
			parsed, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				model.WriteError(w, model.ErrBadRequest("date_before must be an RFC3339 timestamp"))
				return
			}
			filters.DateBefore = &parsed
		}
		filters.Unattributed = req.URL.Query().Get("unattributed")
		switch filters.Unattributed {
		case "", "team", "app", "key":
		default:
			model.WriteError(w, model.ErrBadRequest("invalid unattributed filter"))
			return
		}
		logs, total, err := store.GetLogs(req.Context(), limit, offset, filters)
		if err != nil {
			http.Error(w, `{"error":{"message":"failed to fetch logs","type":"server_error"}}`, http.StatusInternalServerError)
			return
		}

		entries := make([]logEntry, 0, len(logs))
		for _, l := range logs {
			entries = append(entries, logEntry{
				RequestID:   l.RequestID,
				MockOutcome: l.MockOutcome, MockID: l.MockID, MockFast: l.MockFast, AccountingID: l.AccountingID, CostSource: l.CostSource, CostKnown: l.CostKnown, CostCoverage: l.CostCoverage,
				SessionID:     l.SessionID,
				ClientUserID:  l.ClientUserID,
				Model:         l.Model,
				Provider:      l.Provider,
				Endpoint:      l.Endpoint,
				InputTokens:   l.InputTokens,
				OutputTokens:  l.OutputTokens,
				TotalTokens:   l.InputTokens + l.OutputTokens,
				TotalCost:     l.TotalCost,
				UsageKnown:    l.UsageKnown,
				StatusCode:    l.StatusCode,
				LatencyMS:     l.LatencyMS,
				TTFTMs:        l.TTFTMs,
				RequestTime:   l.RequestTime,
				IsStreaming:   l.IsStreaming,
				DeploymentKey: l.DeploymentKey,
				APIKeyID:      l.APIKeyID,
				KeyName:       l.KeyName,
				AppName:       l.AppName,
				TeamName:      l.TeamName,
			})
		}
		if entries == nil {
			entries = []logEntry{}
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(adminLogsResponse{
			Logs:   entries,
			Total:  total,
			Limit:  limit,
			Offset: offset,
		})
	}
}
