package handler

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/costmap"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/router"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

// Models handles GET /v1/models requests.
func Models(r *router.Router) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		models := r.ListModels()

		data := make([]model.ModelInfo, 0, len(models))
		for _, name := range models {
			if !issuedKeyAllowsModel(req, name) {
				continue
			}
			info := model.ModelInfo{
				ID:      name,
				Object:  "model",
				Created: time.Now().Unix(),
				OwnedBy: "simple-llm-proxy",
			}
			deps, _ := r.DecisionDeployments(name)
			for _, d := range deps {
				info.DecisionDeployments = append(info.DecisionDeployments, d.Decision)
			}
			data = append(data, info)
		}

		resp := model.ModelsResponse{
			Object: "list",
			Data:   data,
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp) //nolint:errcheck
	}
}

// ModelDetail handles GET /v1/models/{model} requests.
// Returns model detail with cost information from the cost map when available.
func ModelDetail(r *router.Router, cm *costmap.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		modelName, ok := modelNameFromRequest(w, req)
		if !ok {
			return
		}
		if !issuedKeyAllowsModel(req, modelName) {
			model.WriteError(w, model.ErrModelNotFound(modelName))
			return
		}

		// Find the model in the router's current status.
		var found *router.ModelStatusInfo
		for _, s := range r.GetStatus() {
			s := s
			if s.ModelName == modelName {
				found = &s
				break
			}
		}
		if found == nil {
			model.WriteError(w, model.ErrModelNotFound(modelName))
			return
		}

		// Build candidate actual model strings for cost map lookup.
		// Try "provider/actual_model" first (canonical LiteLLM format), then bare "actual_model".
		var candidates []string
		seen := make(map[string]bool)
		for _, dep := range found.Deployments {
			if dep.ProviderName != "" && dep.ActualModel != "" {
				k := dep.ProviderName + "/" + dep.ActualModel
				if !seen[k] {
					candidates = append(candidates, k)
					seen[k] = true
				}
			}
			if dep.ActualModel != "" && !seen[dep.ActualModel] {
				candidates = append(candidates, dep.ActualModel)
				seen[dep.ActualModel] = true
			}
		}

		resp := buildModelDetailResponse(modelName, cm, candidates)
		deps, _ := r.DecisionDeployments(modelName)
		for _, d := range deps {
			resp.DecisionDeployments = append(resp.DecisionDeployments, d.Decision)
		}
		if len(resp.DecisionDeployments) > 0 {
			// Exact prices are per deployment and endpoint, never generic chat costs.
			resp.Costs = model.CostsInfo{Mode: "decision", Source: "config"}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp) //nolint:errcheck
	}
}

func issuedKeyAllowsModel(req *http.Request, model string) bool {
	key := middleware.APIKeyFromContext(req.Context())
	return key == nil || key.Key.IssuerID == "" || slices.Contains(key.AllowedModels, model)
}

// PatchModelMapping handles PATCH /v1/models/{model}/cost_map_key.
// Sets a cost map key override for the given proxy model name.
// The model need not exist in the router (supports novel/unmapped models per ADR 002).
func PatchModelMapping(cm *costmap.Manager, store storage.Storage) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		modelName, ok := modelNameFromRequest(w, req)
		if !ok {
			return
		}

		var body struct {
			CostMapKey string `json:"cost_map_key"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			model.WriteError(w, model.ErrBadRequest("Request body must be valid JSON: "+err.Error()))
			return
		}
		if body.CostMapKey == "" {
			model.WriteError(w, model.ErrBadRequest("cost_map_key must not be empty"))
			return
		}

		if err := store.UpsertCostMapKey(req.Context(), modelName, body.CostMapKey); err != nil {
			model.WriteError(w, model.ErrInternalServer("Failed to save cost map key", err))
			return
		}
		cm.SetOverrideKey(modelName, body.CostMapKey)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{ //nolint:errcheck
			"model":        modelName,
			"cost_map_key": body.CostMapKey,
		})
	}
}

// PatchModelCosts handles PATCH /v1/models/{model}/costs.
// Sets a fully custom cost spec for the given proxy model name.
// The model need not exist in the router (supports novel/unmapped models per ADR 002).
func PatchModelCosts(cm *costmap.Manager, store storage.Storage) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		modelName, ok := modelNameFromRequest(w, req)
		if !ok {
			return
		}

		var spec costmap.ModelSpec
		if err := json.NewDecoder(req.Body).Decode(&spec); err != nil {
			model.WriteError(w, model.ErrBadRequest("Request body must be valid JSON: "+err.Error()))
			return
		}

		specJSON, err := json.Marshal(spec)
		if err != nil {
			model.WriteError(w, model.ErrInternalServer("Failed to encode cost spec", err))
			return
		}
		if err := store.UpsertCustomCostSpec(req.Context(), modelName, string(specJSON)); err != nil {
			model.WriteError(w, model.ErrInternalServer("Failed to save custom cost spec", err))
			return
		}
		cm.SetCustomSpec(modelName, spec)

		resp := buildModelDetailResponse(modelName, cm, nil)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp) //nolint:errcheck
	}
}

// DeleteModelCosts handles DELETE /v1/models/{model}/costs.
// Removes any cost override (key or custom spec) for the given proxy model name,
// reverting to auto-detection behaviour.
func DeleteModelCosts(cm *costmap.Manager, store storage.Storage) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		modelName, ok := modelNameFromRequest(w, req)
		if !ok {
			return
		}

		if err := store.DeleteCostOverride(req.Context(), modelName); err != nil {
			model.WriteError(w, model.ErrInternalServer("Failed to delete cost override", err))
			return
		}
		cm.ClearOverride(modelName)

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"model": modelName, "status": "cleared"}) //nolint:errcheck
	}
}

// chi routes against RawPath when present, otherwise the already-decoded Path.
// Decode only raw parameters so literal percent sequences in names stay intact.
func modelNameFromRequest(w http.ResponseWriter, req *http.Request) (string, bool) {
	name := chi.URLParam(req, "model")
	if req.URL.RawPath == "" {
		return name, true
	}
	name, err := url.PathUnescape(name)
	if err != nil {
		model.WriteError(w, model.ErrBadRequest("Invalid model name encoding"))
		return "", false
	}
	return name, true
}

// buildModelDetailResponse constructs a ModelDetailResponse for the given model name,
// resolving cost data from the cost map using the provided candidate actual model strings.
func buildModelDetailResponse(modelName string, cm *costmap.Manager, candidates []string) model.ModelDetailResponse {
	result := costmap.EffectiveSpecResult{}
	if cm != nil {
		result = cm.GetEffectiveSpec(modelName, candidates)
	}
	costs := model.CostsInfo{}
	if result.Found {
		s := result.Spec
		costs = model.CostsInfo{
			MaxTokens:                       s.MaxTokens,
			MaxInputTokens:                  s.MaxInputTokens,
			MaxOutputTokens:                 s.MaxOutputTokens,
			InputCostPerToken:               s.InputCostPerToken,
			OutputCostPerToken:              s.OutputCostPerToken,
			OutputCostPerImageToken:         s.OutputCostPerImageToken,
			CacheReadInputTokenCost:         s.CacheReadInputTokenCost,
			CacheCreationInputTokenCost:     s.CacheCreationInputTokenCost,
			LiteLLMProvider:                 s.LiteLLMProvider,
			Mode:                            s.Mode,
			SupportsFunctionCalling:         s.SupportsFunctionCalling,
			SupportsParallelFunctionCalling: s.SupportsParallelFunctionCalling,
			SupportsVision:                  s.SupportsVision,
			Source:                          result.Source,
			CostMapKey:                      result.Key,
		}
	}
	return model.ModelDetailResponse{
		ID:      modelName,
		Object:  "model",
		Created: time.Now().Unix(),
		OwnedBy: "simple-llm-proxy",
		Costs:   costs,
	}
}
