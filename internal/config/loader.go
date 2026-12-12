package config

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// envVarPattern matches os.environ/VAR_NAME patterns.
var envVarPattern = regexp.MustCompile(`^os\.environ/(\w+)$`)

// Load reads and parses a config file from the given path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config file: %w", err)
	}

	return Parse(data)
}

// Parse parses config from YAML bytes.
func Parse(data []byte) (*Config, error) {
	// Start with defaults
	cfg := Defaults()

	// Use a raw map for initial parsing to handle custom types
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing yaml: %w", err)
	}

	// Process model_list
	if modelList, ok := raw["model_list"].([]any); ok {
		cfg.ModelList = make([]ModelConfig, 0, len(modelList))
		for i, item := range modelList {
			model, err := parseModelConfig(item)
			if err != nil {
				return nil, fmt.Errorf("parsing model_list[%d]: %w", i, err)
			}
			cfg.ModelList = append(cfg.ModelList, model)
		}
	}

	// Process router_settings
	if rs, ok := raw["router_settings"].(map[string]any); ok {
		if v, ok := rs["routing_strategy"].(string); ok {
			cfg.RouterSettings.RoutingStrategy = v
		}
		if v, ok := rs["num_retries"].(int); ok {
			cfg.RouterSettings.NumRetries = v
		}
		if v, ok := rs["allowed_fails"].(int); ok {
			cfg.RouterSettings.AllowedFails = v
		}
		if v, ok := rs["cooldown_time"].(string); ok {
			d, err := time.ParseDuration(v)
			if err != nil {
				return nil, fmt.Errorf("parsing cooldown_time: %w", err)
			}
			cfg.RouterSettings.CooldownTime = d
		}
	}

	// Process general_settings
	if gs, ok := raw["general_settings"].(map[string]any); ok {
		if v, ok := gs["master_key"].(string); ok {
			cfg.GeneralSettings.MasterKey = expandEnvVar(v)
		}
		if v, ok := gs["database_url"].(string); ok {
			cfg.GeneralSettings.DatabaseURL = expandEnvVar(v)
		}
		if v, ok := gs["port"].(int); ok {
			cfg.GeneralSettings.Port = v
		}
		if v, exists := gs["write_timeout"]; exists {
			value, _ := v.(string)
			timeout, err := time.ParseDuration(value)
			if err != nil || timeout <= 0 {
				return nil, fmt.Errorf("general_settings.write_timeout must be a positive duration such as 5m")
			}
			cfg.GeneralSettings.WriteTimeout = timeout
		}
		if v, ok := gs["body_snippet_limit"].(int); ok {
			cfg.GeneralSettings.BodySnippetLimit = v
		}
		if raw, exists := gs["mock_retention_minutes"]; exists {
			minutes, ok := raw.(int)
			if !ok || int64(minutes) > int64((1<<63-1)/time.Minute) {
				return nil, fmt.Errorf("mock_retention_minutes must be an integer in the supported range")
			}
			cfg.GeneralSettings.MockRetentionMinutes = int64(minutes)
		}
		if v, ok := gs["log_retention_days"].(int); ok {
			cfg.GeneralSettings.LogRetentionDays = v
		}
	}

	if gs, ok := raw["general_settings"].(map[string]any); ok {
		if v, ok := gs["frontend_dir"].(string); ok {
			cfg.GeneralSettings.FrontendDir = expandEnvVar(v)
		}
	}

	// Process log_settings
	if ls, ok := raw["log_settings"].(map[string]any); ok {
		if v, ok := ls["level"].(string); ok {
			cfg.LogSettings.Level = v
		}
		if v, ok := ls["format"].(string); ok {
			cfg.LogSettings.Format = v
		}
		if v, ok := ls["file_path"].(string); ok {
			cfg.LogSettings.FilePath = expandEnvVar(v)
		}
		if v, ok := ls["max_size_mb"].(int); ok {
			cfg.LogSettings.MaxSizeMB = v
		}
		if v, ok := ls["max_backups"].(int); ok {
			cfg.LogSettings.MaxBackups = v
		}
		if v, ok := ls["max_age_days"].(int); ok {
			cfg.LogSettings.MaxAgeDays = v
		}
		if v, ok := ls["compress"].(bool); ok {
			cfg.LogSettings.Compress = v
		}
	}

	// Process oidc_settings
	if os, ok := raw["oidc_settings"].(map[string]any); ok {
		if v, ok := os["issuer_url"].(string); ok {
			cfg.OIDCSettings.IssuerURL = expandEnvVar(v)
		}
		if v, ok := os["client_id"].(string); ok {
			cfg.OIDCSettings.ClientID = expandEnvVar(v)
		}
		if v, ok := os["client_secret"].(string); ok {
			cfg.OIDCSettings.ClientSecret = expandEnvVar(v)
		}
		if v, ok := os["redirect_url"].(string); ok {
			cfg.OIDCSettings.RedirectURL = expandEnvVar(v)
		}
		if v, ok := os["admin_group"].(string); ok {
			cfg.OIDCSettings.AdminGroup = v
		}
		if v, ok := os["dev_mode"].(bool); ok {
			cfg.OIDCSettings.DevMode = v
		}
	}

	if value, exists := raw["local_admin"]; exists {
		settings, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("local_admin must be a mapping")
		}
		if value, exists := settings["enabled"]; exists {
			enabled, ok := value.(bool)
			if !ok {
				return nil, fmt.Errorf("local_admin.enabled must be a boolean")
			}
			cfg.LocalAdmin.Enabled = enabled
		}
		if value, exists := settings["name"]; exists {
			name, ok := value.(string)
			if !ok || strings.TrimSpace(name) == "" {
				return nil, fmt.Errorf("local_admin.name must be a nonempty string")
			}
			cfg.LocalAdmin.Name = strings.TrimSpace(name)
		}
		if cfg.LocalAdmin.Enabled && cfg.OIDCSettings.IssuerURL != "" {
			return nil, fmt.Errorf("local_admin.enabled cannot be used with oidc_settings.issuer_url")
		}
	}

	if value, ok := raw["key_issuers"]; ok {
		if err := parseKeyIssuers(value, cfg); err != nil {
			return nil, err
		}
	}
	if value, ok := raw["mcp"]; ok {
		if err := parseMCPSettings(value, cfg); err != nil {
			return nil, err
		}
	}

	// Process otel_settings
	if os, ok := raw["otel_settings"].(map[string]any); ok {
		if v, ok := os["enabled"].(bool); ok {
			cfg.OTelSettings.Enabled = v
		}
		if v, ok := os["service_name"].(string); ok {
			cfg.OTelSettings.ServiceName = v
		}
		if v, exists := os["langfuse_compat"]; exists {
			b, ok := v.(bool)
			if !ok {
				return nil, fmt.Errorf("otel_settings.langfuse_compat must be a boolean")
			}
			cfg.OTelSettings.LangfuseCompat = b
		}
		if v, exists := os["sampling_ratio"]; exists {
			switch n := v.(type) {
			case float64:
				cfg.OTelSettings.SamplingRatio = n
			case int:
				cfg.OTelSettings.SamplingRatio = float64(n)
			default:
				return nil, fmt.Errorf("otel_settings.sampling_ratio must be a number")
			}
		}
		if v, exists := os["message_capture"]; exists {
			if err := parseOTelMessageCapture(v, &cfg.OTelSettings.MessageCapture); err != nil {
				return nil, err
			}
		}
		if v, exists := os["trusted_traceparent_cidrs"]; exists {
			prefixes, err := parseTrustedTraceparentCIDRs(v)
			if err != nil {
				return nil, err
			}
			cfg.OTelSettings.TrustedTraceparentCIDRs = prefixes
		}
		if e, ok := os["exporter"].(map[string]any); ok {
			if v, ok := e["protocol"].(string); ok {
				cfg.OTelSettings.Exporter.Protocol = v
			}
			if v, ok := e["endpoint"].(string); ok {
				cfg.OTelSettings.Exporter.Endpoint = expandEnvVar(v)
			}
			if v, ok := e["insecure"].(bool); ok {
				cfg.OTelSettings.Exporter.Insecure = v
			}
			if headers, ok := e["headers"].(map[string]any); ok {
				cfg.OTelSettings.Exporter.Headers = make(map[string]string, len(headers))
				for key, value := range headers {
					v, ok := value.(string)
					if !ok {
						return nil, fmt.Errorf("otel_settings.exporter.headers.%s must be a string", key)
					}
					cfg.OTelSettings.Exporter.Headers[key] = expandEnvVar(v)
				}
			}
		}
	}

	// Process provider_pools
	if pools, ok := raw["provider_pools"].([]any); ok {
		cfg.ProviderPools = make([]ProviderPool, 0, len(pools))
		for i, item := range pools {
			pool, err := parseProviderPool(item)
			if err != nil {
				return nil, fmt.Errorf("parsing provider_pools[%d]: %w", i, err)
			}
			cfg.ProviderPools = append(cfg.ProviderPools, pool)
		}
	}

	// Process webhooks
	if webhooks, ok := raw["webhooks"].([]any); ok {
		cfg.Webhooks = make([]WebhookConfig, 0, len(webhooks))
		for i, item := range webhooks {
			wh, err := parseWebhookConfig(item)
			if err != nil {
				return nil, fmt.Errorf("parsing webhooks[%d]: %w", i, err)
			}
			cfg.Webhooks = append(cfg.Webhooks, wh)
		}
	}

	return cfg, nil
}

func parseModelConfig(item any) (ModelConfig, error) {
	m, ok := item.(map[string]any)
	if !ok {
		return ModelConfig{}, fmt.Errorf("expected map, got %T", item)
	}

	mc := ModelConfig{}
	for field, target := range map[string]**float64{
		"audio_cost_per_second": &mc.AudioCostPerSecond,
		"cost_per_character":    &mc.CostPerCharacter,
		"cost_per_credit":       &mc.CostPerCredit,
	} {
		if value, exists := m[field]; exists {
			var rate float64
			switch value := value.(type) {
			case int:
				rate = float64(value)
			case float64:
				rate = value
			default:
				return mc, fmt.Errorf("%s must be a number", field)
			}
			*target = &rate
		}
	}
	if value, exists := m["operation"]; exists {
		operation, ok := value.(string)
		if !ok || strings.TrimSpace(operation) == "" {
			return mc, fmt.Errorf("operation must be a non-empty string")
		}
		mc.Operation = operation
	}
	if value, exists := m["cost_policy"]; exists {
		policy, ok := value.(string)
		if !ok || (policy != "prefer_upstream" && policy != "estimate_only" && policy != "require_upstream") {
			return mc, fmt.Errorf("cost_policy must be prefer_upstream, estimate_only, or require_upstream")
		}
		mc.CostPolicy = policy
	}
	if value, exists := m["decision"]; exists {
		if _, ok := value.(map[string]any); !ok {
			return mc, fmt.Errorf("decision must be a map")
		}
		data, err := yaml.Marshal(value)
		if err != nil {
			return mc, err
		}
		var d DecisionConfig
		// Reject misspelled capability/pricing fields instead of silently enabling defaults.
		dec := yaml.NewDecoder(strings.NewReader(string(data)))
		dec.KnownFields(true)
		if err := dec.Decode(&d); err != nil {
			return mc, fmt.Errorf("decision: %w", err)
		}
		// Like extra_headers, top-level string values may come from the environment.
		for key, value := range d.ExtraBody {
			if text, ok := value.(string); ok {
				d.ExtraBody[key] = expandEnvVar(text)
			}
		}
		mc.Decision, err = NormalizeDecision(&d)
		if err != nil {
			return mc, err
		}
	}

	if v, ok := m["model_name"].(string); ok {
		mc.ModelName = v
	} else {
		return mc, fmt.Errorf("model_name is required")
	}

	if params, ok := m["litellm_params"].(map[string]any); ok {
		if v, ok := params["model"].(string); ok {
			mc.LiteLLMParams.Model = v
		}
		if v, ok := params["api_key"].(string); ok {
			mc.LiteLLMParams.APIKey = expandEnvVar(v)
		}
		if v, ok := params["api_base"].(string); ok {
			mc.LiteLLMParams.APIBase = expandEnvVar(v)
		}

		// Parse extra_headers — additional HTTP headers for provider requests.
		// Values support os.environ/VAR expansion for secrets.
		if eh, ok := params["extra_headers"].(map[string]any); ok {
			mc.LiteLLMParams.ExtraHeaders = make(map[string]string, len(eh))
			for k, v := range eh {
				if s, ok := v.(string); ok {
					mc.LiteLLMParams.ExtraHeaders[k] = expandEnvVar(s)
				}
			}
		}

		// Parse extra_params — provider-specific configuration (e.g., Gemini
		// safety_settings, MiniMax xml_tool_calls). Stored as raw map and
		// interpreted by the router when building ProviderOptions.
		if ep, ok := params["extra_params"].(map[string]any); ok {
			mc.LiteLLMParams.ExtraParams = ep
		}
	}

	if v, ok := m["rpm"].(int); ok {
		mc.RPM = v
	}
	if v, ok := m["tpm"].(int); ok {
		mc.TPM = v
	}

	return mc, mc.ValidateAudio()
}

func parseProviderPool(item any) (ProviderPool, error) {
	m, ok := item.(map[string]any)
	if !ok {
		return ProviderPool{}, fmt.Errorf("expected map, got %T", item)
	}

	pool := ProviderPool{}
	if v, exists := m["enabled"]; exists {
		enabled, ok := v.(bool)
		if !ok {
			return pool, fmt.Errorf("enabled must be a boolean")
		}
		pool.Enabled = &enabled
	}

	if v, ok := m["name"].(string); ok {
		pool.Name = v
	} else {
		return pool, fmt.Errorf("name is required")
	}

	if v, ok := m["strategy"].(string); ok {
		pool.Strategy = v
	}

	if v, ok := m["budget_cap_daily"].(float64); ok {
		pool.BudgetCapDaily = v
	}

	if members, ok := m["members"].([]any); ok {
		pool.Members = make([]PoolMember, 0, len(members))
		for i, memberItem := range members {
			mm, ok := memberItem.(map[string]any)
			if !ok {
				return pool, fmt.Errorf("members[%d]: expected map, got %T", i, memberItem)
			}
			member := PoolMember{Weight: 1} // default weight per D-07 discretion
			if v, ok := mm["model_name"].(string); ok {
				member.ModelName = v
			} else {
				return pool, fmt.Errorf("members[%d]: model_name is required", i)
			}
			if v, ok := mm["weight"].(int); ok {
				member.Weight = v
			}
			pool.Members = append(pool.Members, member)
		}
	}

	return pool, nil
}

func parseWebhookConfig(item any) (WebhookConfig, error) {
	m, ok := item.(map[string]any)
	if !ok {
		return WebhookConfig{}, fmt.Errorf("expected map, got %T", item)
	}

	wh := WebhookConfig{}

	if v, ok := m["url"].(string); ok {
		wh.URL = v
	}

	if events, ok := m["events"].([]any); ok {
		wh.Events = make([]string, 0, len(events))
		for _, e := range events {
			if s, ok := e.(string); ok {
				wh.Events = append(wh.Events, s)
			}
		}
	}

	if v, ok := m["secret"].(string); ok {
		wh.Secret = expandEnvVar(v) // D-08: apply os.environ/VAR expansion to secret
	}

	if v, ok := m["enabled"].(bool); ok {
		wh.Enabled = v
	}

	return wh, nil
}

// expandEnvVar expands os.environ/VAR_NAME patterns to actual values.
func expandEnvVar(s string) string {
	matches := envVarPattern.FindStringSubmatch(s)
	if len(matches) == 2 {
		return os.Getenv(matches[1])
	}
	return s
}

// ParseModelString parses a "provider/model" or "provider/responses/model" string.
func ParseModelString(s string) ParsedModel {
	parts := strings.SplitN(s, "/", 2)
	if len(parts) == 2 {
		name, viaResponses := strings.CutPrefix(parts[1], "responses/")
		return ParsedModel{
			Provider:     parts[0],
			ModelName:    name,
			ViaResponses: viaResponses && name != "",
		}
	}
	// Default to openai if no provider specified
	return ParsedModel{
		Provider:  "openai",
		ModelName: s,
	}
}
