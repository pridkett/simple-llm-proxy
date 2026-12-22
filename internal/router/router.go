package router

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
	decisionprovider "github.com/pwagstro/simple_llm_proxy/internal/provider/decision"
	"github.com/pwagstro/simple_llm_proxy/internal/responsesbridge"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

// Router manages model deployments and load balancing.
type Router struct {
	mu          sync.RWMutex
	deployments map[string][]*provider.Deployment // model_name -> deployments
	strategy    Strategy
	cooldown    *CooldownManager
	backoff     *BackoffManager
	settings    config.RouterSettings
	pools       map[string]*Pool // pool name -> Pool
	modelToPool map[string]*Pool // model name -> Pool (for Route() lookup)
	sticky      *StickySessionManager
	capacity    *capacityLimiter
	budget      *PoolBudgetManager
}

// New creates a new router from config. If store is non-nil, sticky session
// persistence is enabled. Pass nil for tests or when no database is configured.
func New(cfg *config.Config, store storage.Storage) (*Router, error) {
	r := &Router{
		deployments: make(map[string][]*provider.Deployment),
		settings:    cfg.RouterSettings,
		cooldown:    NewCooldownManager(cfg.RouterSettings.CooldownTime, cfg.RouterSettings.AllowedFails),
		backoff:     NewBackoffManager(),
		pools:       make(map[string]*Pool),
		modelToPool: make(map[string]*Pool),
		sticky:      NewStickySessionManager(store),
		budget:      NewPoolBudgetManager(),
		capacity:    newCapacityLimiter(),
	}

	// Initialize strategy
	switch cfg.RouterSettings.RoutingStrategy {
	case "round-robin":
		r.strategy = NewRoundRobin()
	default:
		r.strategy = NewShuffle()
	}

	// Register deployments from config
	for _, mc := range cfg.ModelList {
		deployment, err := buildDeployment(mc, r.deployments[mc.ModelName])
		if err != nil {
			return nil, err
		}
		r.deployments[mc.ModelName] = append(r.deployments[mc.ModelName], deployment)
	}

	// Validate provider_pools: all member model_names must exist in model_list.
	// Per D-10: invalid references cause startup failure with a clear error.
	knownModels := make(map[string]bool, len(cfg.ModelList))
	for _, mc := range cfg.ModelList {
		knownModels[mc.ModelName] = true
	}
	for _, pool := range cfg.ProviderPools {
		for _, member := range pool.Members {
			if !knownModels[member.ModelName] {
				return nil, fmt.Errorf("provider_pools[%q].members: model_name %q not found in model_list",
					pool.Name, member.ModelName)
			}
		}
	}

	// Validate webhook configs: url and events must be non-empty.
	// Per D-11: invalid webhook configs cause startup failure.
	for i, wh := range cfg.Webhooks {
		if wh.URL == "" {
			return nil, fmt.Errorf("webhooks[%d]: url is required", i)
		}
		if len(wh.Events) == 0 {
			return nil, fmt.Errorf("webhooks[%d]: events is required and must not be empty", i)
		}
	}

	// Build pools from provider_pools config.
	r.pools, r.modelToPool = buildPools(cfg.ProviderPools, r.deployments, r.strategy)

	// Load budget caps from provider_pools config (0 = unlimited).
	r.budget.SetCaps(cfg.ProviderPools)

	return r, nil
}

// GetDeployment returns a healthy deployment for the given model.
func (r *Router) GetDeployment(modelName string) (*provider.Deployment, error) {
	r.mu.RLock()
	deployments, ok := r.deployments[modelName]
	r.mu.RUnlock()

	if !ok || len(deployments) == 0 {
		return nil, fmt.Errorf("model not found: %s", modelName)
	}

	// Filter out deployments in cooldown
	healthy := make([]*provider.Deployment, 0, len(deployments))
	for _, d := range deployments {
		if !r.cooldown.InCooldown(d) {
			healthy = append(healthy, d)
		}
	}

	if len(healthy) == 0 {
		// All deployments in cooldown, try the first one anyway
		return deployments[0], nil
	}

	return r.strategy.Select(healthy), nil
}

// GetDeploymentWithRetry attempts to get a deployment, retrying on failure.
func (r *Router) GetDeploymentWithRetry(modelName string, tried map[*provider.Deployment]bool) (*provider.Deployment, error) {
	r.mu.RLock()
	deployments, ok := r.deployments[modelName]
	r.mu.RUnlock()

	if !ok || len(deployments) == 0 {
		return nil, fmt.Errorf("model not found: %s", modelName)
	}

	// Filter out deployments in cooldown, backoff, or already tried
	healthy := make([]*provider.Deployment, 0, len(deployments))
	for _, d := range deployments {
		if !r.cooldown.InCooldown(d) && !r.backoff.InBackoff(d.DeploymentKey()) && !tried[d] {
			healthy = append(healthy, d)
		}
	}

	if len(healthy) == 0 {
		return nil, fmt.Errorf("no healthy deployment available for %s", modelName)
	}

	return r.strategy.Select(healthy), nil
}

// GetDeploymentByKey returns the deployment for modelName whose DeploymentKey()
// matches deploymentKey, regardless of cooldown/backoff state. Used by the
// Responses API poll/cancel/background-worker paths (ADR 010) to re-resolve
// the exact deployment a background job was originally routed to.
func (r *Router) GetDeploymentByKey(modelName, deploymentKey string) (*provider.Deployment, error) {
	r.mu.RLock()
	deployments := r.deployments[modelName]
	r.mu.RUnlock()

	for _, d := range deployments {
		if d.DeploymentKey() == deploymentKey {
			return d, nil
		}
	}
	return nil, fmt.Errorf("no deployment found for model %q with key %q", modelName, deploymentKey)
}

// ReportSuccess reports a successful request.
// Resets both cooldown and backoff state for the deployment.
func (r *Router) ReportSuccess(d *provider.Deployment) {
	r.cooldown.ReportSuccess(d)
	r.backoff.Reset(d.DeploymentKey())
}

// ReportFailure reports a failed request.
func (r *Router) ReportFailure(d *provider.Deployment) {
	r.cooldown.ReportFailure(d)
}

// ReportRateLimit records a 429 response for a deployment.
// Applies full-jitter exponential backoff; does NOT trigger cooldown.
func (r *Router) ReportRateLimit(d *provider.Deployment, retryAfter time.Duration) {
	r.backoff.ReportRateLimit(d.DeploymentKey(), retryAfter)
}

// ListModels returns all available model names.
func (r *Router) ListModels() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	models := make([]string, 0, len(r.deployments))
	for name := range r.deployments {
		models = append(models, name)
	}
	return models
}

// NumRetries returns the configured number of retries.
func (r *Router) NumRetries() int {
	return r.settings.NumRetries
}

// Settings returns the router settings.
func (r *Router) Settings() config.RouterSettings {
	return r.settings
}

// ModelStatusInfo holds status information for a model and all its deployments.
type ModelStatusInfo struct {
	ModelName          string               `json:"model_name"`
	TotalDeployments   int                  `json:"total_deployments"`
	HealthyDeployments int                  `json:"healthy_deployments"`
	Deployments        []DeploymentInfoItem `json:"deployments"`
}

// DeploymentInfoItem holds status information for a single deployment.
type DeploymentInfoItem struct {
	Decision      *config.DecisionConfig `json:"decision,omitempty"`
	ProviderName  string                 `json:"provider"`
	ActualModel   string                 `json:"actual_model"`
	APIBase       string                 `json:"api_base,omitempty"`
	Status        string                 `json:"status"` // "healthy", "cooldown", or "backoff"
	FailureCount  int                    `json:"failure_count"`
	CooldownUntil *time.Time             `json:"cooldown_until,omitempty"`
	RPM           int                    `json:"rpm,omitempty"`
	TPM           int                    `json:"tpm,omitempty"`
	CurrentRPM    int                    `json:"current_rpm"`
	CurrentTPM    int                    `json:"current_tpm"`
}

// PoolStatusInfo holds status information for a single provider pool.
type PoolStatusInfo struct {
	Name        string                   `json:"name"`
	Strategy    string                   `json:"strategy"`
	BudgetSpent float64                  `json:"budget_spent"`
	BudgetCap   float64                  `json:"budget_cap"` // 0 = unlimited
	Deployments []PoolDeploymentInfoItem `json:"deployments"`
}

// PoolDeploymentInfoItem holds status information for a deployment within a pool.
type PoolDeploymentInfoItem struct {
	ProviderName  string     `json:"provider"`
	ActualModel   string     `json:"actual_model"`
	Status        string     `json:"status"` // "healthy", "cooldown", or "backoff"
	FailureCount  int        `json:"failure_count"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
	Weight        int        `json:"weight"`
}

// Reload updates the router with a new configuration.
// Deployments are rebuilt from the new config and cooldown state is reset.
func (r *Router) Reload(cfg *config.Config) error {
	newDeployments := make(map[string][]*provider.Deployment)
	for _, mc := range cfg.ModelList {
		deployment, err := buildDeployment(mc, newDeployments[mc.ModelName])
		if err != nil {
			return err
		}
		newDeployments[mc.ModelName] = append(newDeployments[mc.ModelName], deployment)
	}

	// Validate provider_pools and webhooks on reload (same rules as New()).
	knownModels := make(map[string]bool, len(cfg.ModelList))
	for _, mc := range cfg.ModelList {
		knownModels[mc.ModelName] = true
	}
	for _, pool := range cfg.ProviderPools {
		for _, member := range pool.Members {
			if !knownModels[member.ModelName] {
				return fmt.Errorf("provider_pools[%q].members: model_name %q not found in model_list",
					pool.Name, member.ModelName)
			}
		}
	}
	for i, wh := range cfg.Webhooks {
		if wh.URL == "" {
			return fmt.Errorf("webhooks[%d]: url is required", i)
		}
		if len(wh.Events) == 0 {
			return fmt.Errorf("webhooks[%d]: events is required and must not be empty", i)
		}
	}

	var newStrategy Strategy
	switch cfg.RouterSettings.RoutingStrategy {
	case "round-robin":
		newStrategy = NewRoundRobin()
	default:
		newStrategy = NewShuffle()
	}

	// Build pools from provider_pools config.
	newPools, newModelToPool := buildPools(cfg.ProviderPools, newDeployments, newStrategy)

	r.mu.Lock()
	r.deployments = newDeployments
	r.settings = cfg.RouterSettings
	r.strategy = newStrategy
	r.cooldown = NewCooldownManager(cfg.RouterSettings.CooldownTime, cfg.RouterSettings.AllowedFails)
	r.pools = newPools
	r.modelToPool = newModelToPool
	r.mu.Unlock()

	// Update budget caps from new config. Do NOT create a new PoolBudgetManager —
	// the existing one must persist accumulated spend across reloads.
	r.budget.SetCaps(cfg.ProviderPools)

	return nil
}

// Start launches background goroutines for sticky session flush and cleanup.
// Must be called after New() and before serving requests.
func (r *Router) Start(ctx context.Context) {
	if r.sticky != nil {
		r.sticky.Start(ctx)
	}
}

// Close stops background goroutines (sticky session flush/cleanup) and
// performs a final flush. Safe to call multiple times.
func (r *Router) Close() {
	if r.sticky != nil {
		r.sticky.Stop()
	}
}

// BudgetManager returns the pool budget manager for handler-level spend crediting.
func (r *Router) BudgetManager() *PoolBudgetManager {
	return r.budget
}

// GetStatus returns the current status of all model deployments.
func (r *Router) GetStatus() []ModelStatusInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()

	traffic := r.capacity.recentTraffic()
	result := make([]ModelStatusInfo, 0, len(r.deployments))
	for modelName, deployments := range r.deployments {
		infos := make([]DeploymentInfoItem, 0, len(deployments))
		healthyCount := 0

		for _, d := range deployments {
			s := r.cooldown.GetStatus(d)
			counts := traffic[deploymentCapacityKey(d)]
			item := DeploymentInfoItem{
				ProviderName: d.ProviderName,
				Decision:     d.Decision,
				ActualModel:  d.ActualModel,
				APIBase:      d.APIBase,
				FailureCount: s.FailureCount,
				RPM:          d.RPM,
				TPM:          d.TPM,
				CurrentRPM:   counts.requests,
				CurrentTPM:   counts.tokens,
			}
			if s.InCooldown {
				item.Status = "cooldown"
				t := s.CooldownUntil
				item.CooldownUntil = &t
			} else if r.backoff.InBackoff(d.DeploymentKey()) {
				item.Status = "backoff"
				healthyCount++ // backoff is transient; deployment is still counted as available
			} else {
				item.Status = "healthy"
				healthyCount++
			}
			infos = append(infos, item)
		}

		result = append(result, ModelStatusInfo{
			ModelName:          modelName,
			TotalDeployments:   len(deployments),
			HealthyDeployments: healthyCount,
			Deployments:        infos,
		})
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].ModelName < result[j].ModelName
	})
	return result
}

// GetPoolStatus returns pool-level status information including budget and
// per-deployment backoff state.
func (r *Router) GetPoolStatus() []PoolStatusInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()

	result := make([]PoolStatusInfo, 0, len(r.pools))
	for _, pool := range r.pools {
		// Get budget data
		budgetSpent := r.budget.CurrentSpend(pool.Name)
		var budgetCap float64
		if capVal, ok := r.budget.GetCap(pool.Name); ok {
			budgetCap = capVal
		}

		deployments := make([]PoolDeploymentInfoItem, 0, len(pool.Members))
		for _, d := range pool.Members {
			dk := d.DeploymentKey()
			cs := r.cooldown.GetStatus(d)
			weight := 1
			if w, ok := pool.Weights[dk]; ok {
				weight = w
			}

			item := PoolDeploymentInfoItem{
				ProviderName: d.ProviderName,
				ActualModel:  d.ActualModel,
				FailureCount: cs.FailureCount,
				Weight:       weight,
			}

			// Determine status: cooldown takes priority over backoff (cooldown is more severe)
			if cs.InCooldown {
				item.Status = "cooldown"
				t := cs.CooldownUntil
				item.CooldownUntil = &t
			} else if r.backoff.InBackoff(dk) {
				item.Status = "backoff"
			} else {
				item.Status = "healthy"
			}
			deployments = append(deployments, item)
		}

		info := PoolStatusInfo{
			Name:        pool.Name,
			Strategy:    pool.Strategy.Name(),
			BudgetSpent: budgetSpent,
			BudgetCap:   budgetCap,
			Deployments: deployments,
		}
		result = append(result, info)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})
	return result
}

func buildDeployment(mc config.ModelConfig, existing []*provider.Deployment) (*provider.Deployment, error) {
	if mc.CostPolicy != "" && mc.CostPolicy != "prefer_upstream" && mc.CostPolicy != "estimate_only" && mc.CostPolicy != "require_upstream" {
		return nil, fmt.Errorf("invalid cost_policy for %s: %s", mc.ModelName, mc.CostPolicy)
	}
	if err := mc.ValidateAudio(); err != nil {
		return nil, fmt.Errorf("model %s: %w", mc.ModelName, err)
	}
	parsed := config.ParseModelString(mc.LiteLLMParams.Model)
	opts := buildProviderOptions(mc)
	decisionConfig, err := config.NormalizeDecision(mc.Decision)
	if err != nil {
		return nil, fmt.Errorf("model %s: %w", mc.ModelName, err)
	}
	var prov provider.Provider
	if decisionConfig != nil {
		prov, err = decisionprovider.New(parsed.Provider, opts, decisionConfig)
	} else {
		prov, err = provider.Get(parsed.Provider, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("getting provider for %s: %w", mc.ModelName, err)
	}
	if parsed.ViaResponses {
		if decisionConfig != nil {
			return nil, fmt.Errorf("model %s: the responses/ prefix does not apply to decision deployments", mc.ModelName)
		}
		// Chat and Messages clients reach this model through its Responses API (ADR 020).
		if prov, err = responsesbridge.ToChat(prov); err != nil {
			return nil, fmt.Errorf("model %s: %w", mc.ModelName, err)
		}
	}

	deployment := &provider.Deployment{
		ModelName:          mc.ModelName,
		CostPolicy:         mc.CostPolicy,
		AudioCostPerSecond: mc.AudioCostPerSecond,
		CostPerCharacter:   mc.CostPerCharacter,
		CostPerCredit:      mc.CostPerCredit,
		Operation:          mc.ElevenLabsOperation(),
		Decision:           decisionConfig,
		Provider:           prov,
		ProviderName:       parsed.Provider,
		ActualModel:        parsed.ModelName,
		APIKey:             mc.LiteLLMParams.APIKey,
		APIBase:            mc.LiteLLMParams.APIBase,
		RPM:                mc.RPM,
		TPM:                mc.TPM,
	}
	for _, d := range existing {
		if (d.Decision == nil) != (deployment.Decision == nil) {
			return nil, fmt.Errorf("model %q cannot mix decision and generation deployments; use separate aliases", mc.ModelName)
		}
		if d.ProviderName == "elevenlabs" || deployment.ProviderName == "elevenlabs" {
			if d.ProviderName != deployment.ProviderName || d.Operation != deployment.Operation {
				return nil, fmt.Errorf("model %q cannot mix ElevenLabs audio operations or providers; use separate aliases", mc.ModelName)
			}
		}
	}
	return deployment, nil
}

// buildProviderOptions constructs a ProviderOptions from a ModelConfig, mapping
// config-level extra_headers and extra_params to the typed provider options.
func buildProviderOptions(mc config.ModelConfig) provider.ProviderOptions {
	opts := provider.ProviderOptions{
		APIKey:       mc.LiteLLMParams.APIKey,
		APIBase:      mc.LiteLLMParams.APIBase,
		ExtraHeaders: mc.LiteLLMParams.ExtraHeaders,
	}

	ep := mc.LiteLLMParams.ExtraParams
	if ep == nil {
		return opts
	}

	// Gemini safety settings (D-16): array of {category, threshold} objects.
	if ss, ok := ep["safety_settings"].([]any); ok {
		for _, item := range ss {
			if m, ok := item.(map[string]any); ok {
				setting := provider.SafetySetting{}
				if v, ok := m["category"].(string); ok {
					setting.Category = v
				}
				if v, ok := m["threshold"].(string); ok {
					setting.Threshold = v
				}
				opts.SafetySettings = append(opts.SafetySettings, setting)
			}
		}
	}

	// MiniMax XML tool calls toggle (D-17): explicit bool override.
	if v, ok := ep["xml_tool_calls"].(bool); ok {
		opts.XMLToolCalls = &v
	}

	opts.AnthropicPromptCaching, _ = ep["anthropic_prompt_caching"].(bool)

	return opts
}

// buildPools constructs Pool instances from config ProviderPools and the
// existing deployments map. Returns the pools map and modelToPool map.
func buildPools(
	poolConfigs []config.ProviderPool,
	deployments map[string][]*provider.Deployment,
	globalStrategy Strategy,
) (map[string]*Pool, map[string]*Pool) {
	pools := make(map[string]*Pool, len(poolConfigs))
	modelToPool := make(map[string]*Pool)

	for _, pc := range poolConfigs {
		if pc.Enabled != nil && !*pc.Enabled {
			continue
		}
		// Collect member deployments and build weights map.
		var members []*provider.Deployment
		weights := make(map[string]int)

		for _, member := range pc.Members {
			deps, ok := deployments[member.ModelName]
			if !ok {
				continue // validated earlier in New()/Reload()
			}
			for _, d := range deps {
				members = append(members, d)
				w := member.Weight
				if w <= 0 {
					w = 1
				}
				weights[d.DeploymentKey()] = w
			}
		}

		// Build strategy based on pool config.
		var strat Strategy
		switch pc.Strategy {
		case "weighted-round-robin":
			strat = NewWeightedRoundRobin(weights)
		case "round-robin":
			strat = NewRoundRobin()
		default:
			// Empty or "shuffle" or any other value: use global default strategy.
			strat = globalStrategy
		}

		pool := &Pool{
			Name:     pc.Name,
			Strategy: strat,
			Members:  members,
			Weights:  weights,
		}

		// Set ModelName from first member (convention for pool identity).
		if len(pc.Members) > 0 {
			pool.ModelName = pc.Members[0].ModelName
		}

		pools[pc.Name] = pool

		// Map all unique member model names to this pool.
		for _, member := range pc.Members {
			modelToPool[member.ModelName] = pool
		}
	}

	return pools, modelToPool
}

// IsPoolFullyCooled returns true if all members of the pool are currently in cooldown.
// Used by the handler layer to detect full pool cooldown for webhook events.
func (r *Router) IsPoolFullyCooled(pool *Pool) bool {
	if pool == nil || len(pool.Members) == 0 {
		return false
	}
	for _, d := range pool.Members {
		if !r.cooldown.InCooldown(d) {
			return false
		}
	}
	return true
}

// GetPool returns the pool for a given pool name, or nil if not found.
func (r *Router) GetPool(name string) *Pool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.pools[name]
}

// GetPoolForModel returns the pool associated with a model name, or nil.
func (r *Router) GetPoolForModel(modelName string) *Pool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.modelToPool[modelName]
}

// Pools returns a snapshot of all pools (for testing/introspection).
func (r *Router) Pools() map[string]*Pool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cp := make(map[string]*Pool, len(r.pools))
	for k, v := range r.pools {
		cp[k] = v
	}
	return cp
}

// ModelToPool returns a snapshot of the model-to-pool mapping (for testing/introspection).
func (r *Router) ModelToPool() map[string]*Pool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cp := make(map[string]*Pool, len(r.modelToPool))
	for k, v := range r.modelToPool {
		cp[k] = v
	}
	return cp
}

// Deployments returns every configured deployment, in no particular order.
func (r *Router) Deployments() []*provider.Deployment {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var all []*provider.Deployment
	for _, ds := range r.deployments {
		all = append(all, ds...)
	}
	return all
}

// TranslatedImageAlias selects the native image adapter only for aliases
// without an existing OpenAI media deployment.
func (r *Router) TranslatedImageAlias(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := false
	for _, d := range r.deployments[name] {
		if d.Decision != nil {
			continue
		}
		switch d.Provider.(type) {
		case provider.MediaProvider:
			return false
		case provider.ImageGenerationProvider:
			found = true
		}
	}
	return found
}
