package storage

import (
	"context"
	"errors"
	"time"
)

// Storage defines the interface for persistence.
type Storage interface {
	// Initialize sets up the storage (creates tables, etc).
	Initialize(ctx context.Context) error

	// Close closes the storage connection.
	Close() error

	// LogRequest logs a request for usage tracking.
	LogRequest(ctx context.Context, log *RequestLog) error

	// GetLogs returns paginated request logs ordered by most recent first.
	// Returns the logs, total count, and any error.
	// The filters parameter allows optional filtering by model, team, or application.
	GetLogs(ctx context.Context, limit, offset int, filters LogsFilter) ([]*RequestLog, int, error)

	// DeleteOldRequestLogs removes usage_logs rows with request_time older than cutoff.
	// Deletion is performed in batches of 1,000 rows to limit database lock duration.
	// Returns the total number of rows deleted.
	DeleteOldRequestLogs(ctx context.Context, cutoff time.Time) (int64, error)

	// GetLogByID returns the full RequestLog for the given request_id.
	// Returns (nil, nil) when no log exists with that request_id.
	GetLogByID(ctx context.Context, requestID string) (*RequestLog, error)

	// GetLogsMeta returns distinct values for all filter dimensions.
	// Used to populate dashboard filter dropdowns.
	GetLogsMeta(ctx context.Context) (*LogsMeta, error)

	// UpsertCostMapKey sets a cost map key override for the given proxy model name.
	// Clears any existing CustomSpec for that model.
	UpsertCostMapKey(ctx context.Context, modelName, costMapKey string) error

	// UpsertCustomCostSpec stores a custom cost spec (JSON-encoded ModelSpec) for the given
	// proxy model name. Clears any existing CostMapKey for that model.
	UpsertCustomCostSpec(ctx context.Context, modelName, specJSON string) error

	// GetCostOverride returns the override for the given proxy model name.
	// Returns (nil, nil) if no override exists.
	GetCostOverride(ctx context.Context, modelName string) (*CostOverride, error)

	// DeleteCostOverride removes any cost override (key or custom spec) for the given
	// proxy model name. A no-op if no override exists.
	DeleteCostOverride(ctx context.Context, modelName string) error

	// ListCostOverrides returns all stored cost overrides ordered by model name.
	ListCostOverrides(ctx context.Context) ([]*CostOverride, error)

	// --- Identity CRUD ---

	// UpsertUser creates or updates a user record. The user.ID field must be the
	// OIDC sub claim — the stable identity from PocketID. On update, created_at is
	// preserved and last_seen is refreshed.
	UpsertUser(ctx context.Context, user *User) error

	// GetUser returns the user with the given id (OIDC sub claim).
	// Returns (nil, nil) if no user exists with that id.
	GetUser(ctx context.Context, id string) (*User, error)

	// ListUsers returns all users ordered by email.
	ListUsers(ctx context.Context) ([]*User, error)

	// CreateTeam creates a new team with the given name.
	CreateTeam(ctx context.Context, name string) (*Team, error)

	// DeleteTeam deletes the team with the given id.
	// ON DELETE CASCADE removes all team_members and applications for this team.
	DeleteTeam(ctx context.Context, id int64) error

	// ListTeams returns all teams ordered by name.
	ListTeams(ctx context.Context) ([]*Team, error)

	// AddTeamMember adds a user to a team with the given role.
	// Role must be one of "admin", "member", or "viewer".
	AddTeamMember(ctx context.Context, teamID int64, userID string, role string) error

	// RemoveTeamMember removes a user from a team.
	RemoveTeamMember(ctx context.Context, teamID int64, userID string) error

	// UpdateTeamMemberRole updates the role of a team member.
	// Role must be one of "admin", "member", or "viewer".
	UpdateTeamMemberRole(ctx context.Context, teamID int64, userID string, role string) error

	// ListTeamMembers returns all members of a team, joined with user info.
	ListTeamMembers(ctx context.Context, teamID int64) ([]*TeamMember, error)

	// ListMyTeams returns all teams the given user belongs to, joined with team info.
	ListMyTeams(ctx context.Context, userID string) ([]*TeamMember, error)

	// CreateApplication creates a new application scoped to the given team.
	CreateApplication(ctx context.Context, teamID int64, name string) (*Application, error)

	// DeleteApplication deletes the application with the given id.
	DeleteApplication(ctx context.Context, id int64) error

	// ListApplications returns all applications for the given team, ordered by name.
	ListApplications(ctx context.Context, teamID int64) ([]*Application, error)

	// CleanExpiredSessions deletes all sessions whose expiry time is in the past.
	// Should be called periodically (e.g., every hour) to prevent unbounded growth.
	CleanExpiredSessions(ctx context.Context) error

	// --- API Key CRUD ---

	// CreateAPIKey creates a new API key for the given application.
	// keyPrefix is the first 8 hex chars (display only). keyHash is SHA-256 hex (lookup).
	// allowedModels is stored in key_allowed_models; empty slice = all models allowed.
	// Returns the created key record (full plaintext key is NOT stored or returned here).
	// Without options, the key has no expiration or decision permission.
	CreateAPIKey(ctx context.Context, appID int64, name, keyPrefix, keyHash string, maxRPM, maxRPD *int, maxBudget, softBudget *float64, allowedModels []string, options ...APIKeyOptions) (*APIKey, error)

	// GetAPIKeyByHash looks up a key by its SHA-256 hash. Returns (nil, nil) if not found.
	GetAPIKeyByHash(ctx context.Context, keyHash string) (*APIKey, error)

	// ListAPIKeys returns all keys for an application, ordered by created_at DESC.
	ListAPIKeys(ctx context.Context, appID int64) ([]*APIKey, error)

	// RevokeAPIKey marks the key with the given id as inactive (is_active = FALSE).
	// Does not delete the key record — revoked keys remain visible in ListAPIKeys.
	RevokeAPIKey(ctx context.Context, id int64) error

	// GetAPIKeyByID looks up a key by its numeric ID. Returns (nil, nil) if not found.
	GetAPIKeyByID(ctx context.Context, id int64) (*APIKey, error)

	// ListUserAccessibleKeys returns all active API keys the given user has access to
	// via team membership, enriched with team and application names.
	ListUserAccessibleKeys(ctx context.Context, userID string) ([]*AccessibleKey, error)

	// GetKeyAllowedModels returns the model names in the allowlist for the given key.
	// Returns an empty slice if no allowlist entries exist (all models allowed).
	GetKeyAllowedModels(ctx context.Context, keyID int64) ([]string, error)

	// UpdateKeyAllowedModels replaces the allowlist for the given key.
	// An empty slice means all models are allowed (no restriction).
	UpdateKeyAllowedModels(ctx context.Context, keyID int64, models []string) error

	// UpdateAPIKey updates the mutable fields of a key and replaces its allowed
	// model list atomically. Key hash, prefix, and is_active are never changed here.
	// Omitted expiration and decision options keep their current values.
	// Returns ErrInactiveAPIKey if the key cannot be edited.
	UpdateAPIKey(ctx context.Context, keyID int64, name string, maxRPM, maxRPD *int, maxBudget, softBudget *float64, allowedModels []string, options ...APIKeyOptions) error

	// RecordKeySpend adds the given cost to usage_logs for the given key.
	// This is a direct INSERT — the spend accumulator (in-memory) is the hot-path; this is the flush mechanism.
	RecordKeySpend(ctx context.Context, keyID int64, cost float64) error

	// GetKeySpendTotals returns the total cost per api_key_id from usage_logs.
	// Used at startup to initialize the in-memory spend accumulator.
	GetKeySpendTotals(ctx context.Context) (map[int64]float64, error)

	// FlushKeySpend inserts a synthetic usage_log flush entry for the key's accumulated spend.
	FlushKeySpend(ctx context.Context, keyID int64, total float64) error

	// GetSpendSummary returns aggregated spend per key for the given date range and optional filters.
	// Flush rows (model='_flush') are excluded. Only active keys are returned.
	// Used by the /admin/spend dashboard endpoint.
	GetSpendSummary(ctx context.Context, from, to time.Time, filters SpendFilters) ([]SpendRow, error)

	// GetModelSpend returns aggregated spend grouped by model name for the given date range and filters.
	// Flush rows (model='_flush') are excluded. Only spend attributed to active keys is included.
	GetModelSpend(ctx context.Context, from, to time.Time, filters SpendFilters) ([]ModelSpendRow, error)

	// GetDailySpend returns aggregated spend grouped by calendar day for the given date range and filters.
	// Flush rows (model='_flush') are excluded. Only spend attributed to active keys is included.
	// Days with zero spend are not returned — the caller fills gaps if needed.
	GetDailySpend(ctx context.Context, from, to time.Time, filters SpendFilters) ([]DailySpendRow, error)

	// --- Sticky Session CRUD ---

	// GetStickySession returns the deployment_key for the given session_key and pool.
	// Returns ("", nil) if no session exists or if expired (last_used_at > 1 hour ago).
	GetStickySession(ctx context.Context, sessionKey, poolName string) (string, error)

	// UpsertStickySession creates or updates a sticky session mapping.
	UpsertStickySession(ctx context.Context, sessionKey, poolName, deploymentKey string) error

	// DeleteExpiredStickySessions removes sessions where last_used_at < cutoff.
	DeleteExpiredStickySessions(ctx context.Context, cutoff time.Time) (int64, error)

	// BulkUpsertStickySessions writes multiple sessions in a single transaction.
	BulkUpsertStickySessions(ctx context.Context, sessions []StickySession) error

	// --- Pool Budget State ---

	// GetPoolBudgetState returns all pool budget rows. Used at startup to initialize PoolBudgetManager.
	GetPoolBudgetState(ctx context.Context) ([]PoolBudgetRow, error)

	// UpsertPoolBudgetState creates or updates the budget state for a pool.
	// Uses an upsert on the pool_name primary key.
	UpsertPoolBudgetState(ctx context.Context, poolName string, spendToday float64, resetDate string) error

	// --- Webhook Subscriptions ---

	// ListWebhookSubscriptions returns all webhook subscriptions ordered by created_at DESC.
	ListWebhookSubscriptions(ctx context.Context) ([]*WebhookSubscription, error)

	// CreateWebhookSubscription inserts a new webhook subscription and returns it with assigned ID.
	CreateWebhookSubscription(ctx context.Context, sub *WebhookSubscription) (*WebhookSubscription, error)

	// UpdateWebhookSubscription modifies url, events, secret, and enabled fields of an existing subscription.
	UpdateWebhookSubscription(ctx context.Context, sub *WebhookSubscription) error

	// DeleteWebhookSubscription removes a webhook subscription by ID. No error for non-existent ID.
	DeleteWebhookSubscription(ctx context.Context, id int64) error

	// GetEnabledWebhooksByEvent returns only enabled subscriptions whose events array contains the given event type.
	GetEnabledWebhooksByEvent(ctx context.Context, eventType string) ([]*WebhookSubscription, error)

	// --- Notification Events ---

	// InsertNotificationEvent inserts a routing event and returns its new row ID.
	InsertNotificationEvent(ctx context.Context, eventType string, payload string) (int64, error)

	// ListNotificationEvents returns paginated notification events with total count.
	// When eventType is non-empty, results are filtered to that event type.
	ListNotificationEvents(ctx context.Context, limit, offset int, eventType string) ([]*NotificationEvent, int, error)

	// DeleteOldNotificationEvents removes events older than the given cutoff and returns the count deleted.
	// CASCADE will also delete associated webhook_deliveries rows.
	DeleteOldNotificationEvents(ctx context.Context, olderThan time.Time) (int64, error)

	// --- Webhook Deliveries ---

	// InsertWebhookDelivery creates a delivery record. subscriptionID is nil for YAML webhook deliveries.
	InsertWebhookDelivery(ctx context.Context, subscriptionID *int64, eventID int64) (int64, error)

	// UpdateWebhookDeliveryStatus updates status, response_code, attempt_count, and sets last_attempt_at to now.
	UpdateWebhookDeliveryStatus(ctx context.Context, id int64, status string, responseCode int, attemptCount int) error

	// --- Responses API Background Jobs (ADR 010) ---

	// CreateResponsesJob inserts a new background job row.
	CreateResponsesJob(ctx context.Context, job *ResponsesJob) error

	// GetResponsesJob returns the job with the given id (the upstream response_id).
	// Returns (nil, nil) if no job exists with that id.
	GetResponsesJob(ctx context.Context, id string) (*ResponsesJob, error)

	// UpdateResponsesJob updates a job's status, response, and error state.
	// completedAt is nil unless status is terminal.
	UpdateResponsesJob(ctx context.Context, id, status string, responseJSON, errorJSON *string, completedAt *time.Time) error

	// ListPendingResponsesJobs returns all jobs not yet in a terminal status,
	// used by the background worker to resume polling after a restart.
	ListPendingResponsesJobs(ctx context.Context) ([]*ResponsesJob, error)
}

// User represents a proxy user populated from OIDC claims.
// ID is the OIDC subject identifier (sub claim) — NOT an internal UUID.
// Using the sub claim directly avoids fragile account reconciliation.
type User struct {
	ID        string    `json:"id"` // OIDC sub claim — the stable identity from PocketID
	Email     string    `json:"email"`
	Name      string    `json:"name"`
	IsAdmin   bool      `json:"is_admin"`
	CreatedAt time.Time `json:"created_at"`
	LastSeen  time.Time `json:"last_seen"`
}

// Team represents a named group that owns applications.
type Team struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// TeamMember represents a user's membership in a team with a role.
type TeamMember struct {
	TeamID int64  `json:"team_id"`
	UserID string `json:"user_id"` // OIDC sub of the user
	Role   string `json:"role"`    // "admin", "member", or "viewer"
	// Joined fields for convenience:
	UserEmail     string     `json:"user_email"`
	UserName      string     `json:"user_name"`
	TeamName      string     `json:"team_name"`
	TeamCreatedAt *time.Time `json:"team_created_at,omitempty"`
}

// Application represents an app scoped to a team.
type Application struct {
	ID        int64     `json:"id"`
	TeamID    int64     `json:"team_id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// ErrInactiveAPIKey indicates that a revoked, expired, or missing key cannot be edited.
var ErrInactiveAPIKey = errors.New("API key is inactive")

// IssuedAPIKeyStorage revokes a key only when it belongs to the given issuer and application.
// Revoking an existing owned key is idempotent, including after it expires.
type IssuedAPIKeyStorage interface {
	RevokeIssuedAPIKey(ctx context.Context, appID int64, issuerID string, keyID int64) (bool, error)
}

// APIKeyOptions controls decision access and expiration. On update, SetExpiration
// distinguishes leaving the current deadline unchanged from clearing it.
type APIKeyOptions struct {
	AllowDecisions *bool
	ExpiresAt      *time.Time
	SetExpiration  bool
	IssuerID       string // set at creation, immutable
}

// APIKey represents a per-application API key with enforcement limits.
// Full plaintext key is NEVER stored — only the prefix (first 8 hex chars) and SHA-256 hash.
type APIKey struct {
	AllowDecisions  bool       `json:"allow_decisions"`
	ID              int64      `json:"id"`
	ApplicationID   int64      `json:"application_id"`
	TeamID          int64      `json:"-"` // populated on key-cache lookup
	AppName         string     `json:"-"` // populated on key-cache lookup
	TeamName        string     `json:"-"` // populated on key-cache lookup
	Name            string     `json:"name"`
	KeyPrefix       string     `json:"key_prefix"`  // first 8 chars after "sk-app-"
	KeyHash         string     `json:"-"`           // SHA-256 hex — never serialized to JSON
	MaxRPM          *int       `json:"max_rpm"`     // nil = unlimited
	MaxRPD          *int       `json:"max_rpd"`     // nil = unlimited
	MaxBudget       *float64   `json:"max_budget"`  // nil = unlimited (hard cap)
	SoftBudget      *float64   `json:"soft_budget"` // nil = no alert threshold
	IsActive        bool       `json:"is_active"`
	CreatedAt       time.Time  `json:"created_at"`
	ExpiresAt       *time.Time `json:"expires_at"`
	IssuerID        string     `json:"issuer_id,omitempty"`
	IssuerRevokedAt *time.Time `json:"issuer_revoked_at,omitempty"`
}

// IsUsableAt applies the expiration deadline even when the key is cached.
func (k *APIKey) IsUsableAt(now time.Time) bool {
	if !k.IsActive {
		return false
	}
	if k.ExpiresAt == nil {
		return k.IssuerID == ""
	}
	return now.Before(*k.ExpiresAt)
}

// AccessibleKey is an API key enriched with team and application context,
// returned by ListUserAccessibleKeys for the key selection UI.
type AccessibleKey struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	KeyPrefix string `json:"key_prefix"`
	AppID     int64  `json:"app_id"`
	AppName   string `json:"app_name"`
	TeamID    int64  `json:"team_id"`
	TeamName  string `json:"team_name"`
}

// APIKeyAllowedModel represents a single model entry in a key's allowlist.
type APIKeyAllowedModel struct {
	KeyID     int64  `json:"key_id"`
	ModelName string `json:"model_name"`
}

// CostOverride records a user-supplied mapping or custom spec for a proxy model name.
// Exactly one of CostMapKey or CustomSpec will be non-nil.
type CostOverride struct {
	ModelName  string
	CostMapKey *string // if set: use this key for LiteLLM cost map lookup
	CustomSpec *string // if set: JSON-encoded ModelSpec for fully custom costs
	UpdatedAt  time.Time
}

// RequestLog represents a logged request.
type RequestLog struct {
	MockOutcome  string `json:"mock_outcome,omitempty"`
	MockID       string `json:"mock_id,omitempty"`
	MockFast     bool   `json:"mock_fast,omitempty"`
	AccountingID string `json:"accounting_id,omitempty"`
	CostSource   string `json:"cost_source,omitempty"`
	CostKnown    *bool  `json:"cost_known"`
	CostCoverage string `json:"cost_coverage,omitempty"`

	UsageKnown    bool // false when the upstream omitted usage; zero tokens are then unknown
	RequestID     string
	SessionID     string // client-supplied log grouping ID; empty = ungrouped
	ClientUserID  string // client-supplied end-user ID (X-User-ID); empty = unattributed
	APIKeyID      *int64 // nil when authenticated via master key
	Model         string
	Provider      string
	Endpoint      string
	InputTokens   int
	OutputTokens  int
	TotalCost     float64
	StatusCode    int
	LatencyMS     int64
	RequestTime   time.Time
	IsStreaming   bool
	DeploymentKey string

	// New v1.2 telemetry fields. Populated by Phases 13 and 14 respectively;
	// Phase 12 stores nil/zero defaults until those phases ship.
	PoolName       string  // empty string = request not routed through a named pool
	TTFTMs         *int64  // nil = non-streaming or TTFT not yet measured
	ReqBodySnippet *string // nil = capture disabled (body_snippet_limit: 0) → SQL NULL
	// non-nil = captured snippet (empty string "" if body was empty)
	RespBodySnippet  string // empty string until Phase 13 handler instrumentation ships
	CacheReadTokens  int    // populated from usage.CacheReadTokens; 0 for non-Anthropic
	CacheWriteTokens int    // populated from usage.CacheWriteTokens; 0 for non-Anthropic

	// Enriched fields populated by GetLogs via LEFT JOIN.
	// Empty when api_key_id is NULL (master key requests).
	KeyName  string
	AppName  string
	TeamName string
}

// LogsFilter optionally narrows a GetLogs query by model, team, or application.
// All pointer fields are nil when no filter is applied.
// String fields use empty-string sentinel: empty = no filter (consistent with Model).
type LogsFilter struct {
	Mock         string
	RequestType  string // empty = all; decision or other, derived from canonical endpoint
	SessionID    string // exact match; empty = no session filter
	ClientUserID string // exact match on X-User-ID; empty = no user filter
	Model        string // empty string means no filter
	TeamID       *int64
	AppID        *int64
	// New v1.2 filter dimensions (per SCHEMA-03, D-03 through D-05):
	Provider     string     // empty string = no filter (same pattern as Model)
	PoolName     string     // empty string = no filter (same pattern as Model)
	KeyID        *int64     // nil = no filter (same pattern as TeamID/AppID)
	DateFrom     *time.Time // nil = no lower bound on request_time
	DateTo       *time.Time // nil = no inclusive upper bound on request_time
	DateBefore   *time.Time // nil = no exclusive upper bound (report drill-down)
	Unattributed string     // optional team/app/key with missing attribution
}

// LogsMeta holds distinct dimension values for filter dropdowns.
// All slice fields are initialized to empty slices (not nil) to avoid JSON null.
type LogsMeta struct {
	Teams     []LogsMetaIDName `json:"teams"`
	Apps      []LogsMetaIDName `json:"apps"`
	Keys      []LogsMetaIDName `json:"keys"`
	Providers []string         `json:"providers"`
	Models    []string         `json:"models"`
	Pools     []string         `json:"pools"`
}

// LogsMetaIDName is an id+name pair for ID-bearing filter dimensions (teams, apps, keys).
type LogsMetaIDName struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// SpendFilters optionally narrows a GetSpendSummary query to a specific team, application, or key.
// All fields are pointer types: nil means "no filter applied for this dimension".
// The handler must pass nil (not 0) for absent/unspecified IDs — see parseOptionalInt64 in
// internal/api/handler/spend.go. The SQL double-bind pattern (? IS NULL OR col = ?) is
// correct only when nil is passed, not zero.
type SpendFilters struct {
	TeamID *int64
	AppID  *int64
	KeyID  *int64
}

// ModelSpendRow is one row from GetModelSpend: spend and token totals per model name.
// New accounting rows normalize input tokens to include cached input. Historical
// rows retain their original provider semantics (ADR 012); no backfill is performed.
type ModelSpendRow struct {
	Model            string  `json:"model"`
	TotalSpend       float64 `json:"total_spend"`
	RequestCount     int64   `json:"request_count"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
}

// DailySpendRow is one row from GetDailySpend: daily spend totals for time-series charts.
type DailySpendRow struct {
	Day          string  `json:"day"` // YYYY-MM-DD
	TotalSpend   float64 `json:"total_spend"`
	RequestCount int64   `json:"request_count"`
}

// StickySession represents a client-to-deployment mapping for session affinity.
// The session key is typically the SHA-256 hash of the API key.
type StickySession struct {
	SessionKey    string
	PoolName      string
	DeploymentKey string
	LastUsedAt    time.Time
}

// SpendRow is one row from GetSpendSummary: per-key spend with JOIN-resolved names.
type SpendRow struct {
	KeyID      int64    `json:"key_id"`
	KeyName    string   `json:"key_name"`
	AppID      int64    `json:"app_id"`
	AppName    string   `json:"app_name"`
	TeamID     int64    `json:"team_id"`
	TeamName   string   `json:"team_name"`
	TotalSpend float64  `json:"total_spend"`
	MaxBudget  *float64 `json:"max_budget"`  // nil = unlimited (hard cap)
	SoftBudget *float64 `json:"soft_budget"` // nil = no soft alert threshold
}

// PoolBudgetRow represents a row from the pool_budget_state table.
// Used to persist and restore per-pool daily spend accumulators.
type PoolBudgetRow struct {
	PoolName   string  `json:"pool_name"`
	SpendToday float64 `json:"spend_today"`
	ResetDate  string  `json:"reset_date"` // "2006-01-02" UTC
}

// WebhookSubscription represents a DB-stored webhook (UI-created).
// YAML-defined webhooks are held in memory and never written to webhook_subscriptions.
type WebhookSubscription struct {
	ID        int64     `json:"id"`
	URL       string    `json:"url"`
	Events    []string  `json:"events"` // JSON-decoded from TEXT column
	Secret    string    `json:"-"`      // never serialize to API response
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
}

// ResponsesJob represents a background OpenAI Responses API job tracked in
// responses_jobs (ADR 010 D-03). ID is the upstream response_id, used directly
// as the primary key. RequestJSON/ResponseJSON/ErrorJSON are raw JSON blobs —
// the proxy stores/forwards the upstream shape rather than fully modeling it.
type ResponsesJob struct {
	AccountingID  string
	SessionID     string // log attribution retained across background polling
	ClientUserID  string // X-User-ID retained across background polling
	ID            string
	APIKeyID      *int64 // nil when authenticated via master key
	DeploymentKey string // provider:model:api_base — re-resolves the deployment for polling
	ModelName     string
	PoolName      string // empty string = request not routed through a named pool
	Status        string // queued|in_progress|completed|failed|cancelled|incomplete
	RequestJSON   string
	ResponseJSON  *string
	ErrorJSON     *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	CompletedAt   *time.Time
}

// NotificationEvent represents a routing event in the notification feed.
// Retained for 30 days; older events are pruned by DeleteOldNotificationEvents.
type NotificationEvent struct {
	ID        int64     `json:"id"`
	EventType string    `json:"event_type"`
	Payload   string    `json:"payload"` // raw JSON string
	CreatedAt time.Time `json:"created_at"`
}

// AudioCreditTotal sums one upstream account's completed audio attempts
// (ADR 027). EstimatedUSD adds each attempt's selected cost where it is known.
type AudioCreditTotal struct {
	Calls         int64  `json:"calls"`
	CreditedCalls int64  `json:"credited_calls"`
	Credits       int64  `json:"credits"`
	PricedCalls   int64  `json:"priced_calls"`
	EstimatedUSD  string `json:"estimated_usd"`
}
