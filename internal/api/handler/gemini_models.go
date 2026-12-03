package handler

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"

	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/router"
)

// GeminiModels lists the proxy's configured aliases in Google's ListModels shape.
func (h Media) GeminiModels(w http.ResponseWriter, req *http.Request) {
	q := req.URL.Query()
	size := 50
	if v := q.Get("pageSize"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			model.WriteGeminiError(w, model.ErrBadRequest("invalid pageSize"))
			return
		}
		if n > 0 {
			size = min(n, 1000)
		}
	}
	ck := middleware.APIKeyFromContext(req.Context())
	type entry struct {
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
	}
	page := struct {
		Models []entry `json:"models"`
		Next   string  `json:"nextPageToken,omitempty"`
	}{Models: []entry{}}
	// GetStatus sorts aliases so the last alias is a stable pagination cursor.
	for _, m := range h.Router.GetStatus() {
		if m.ModelName <= q.Get("pageToken") || ck != nil && len(ck.AllowedModels) > 0 && !slices.Contains(ck.AllowedModels, m.ModelName) {
			continue
		}
		if !slices.ContainsFunc(m.Deployments, func(d router.DeploymentInfoItem) bool { return d.ProviderName == "gemini" && d.Decision == nil }) {
			continue
		}
		if len(page.Models) == size {
			page.Next = page.Models[size-1].DisplayName
			break
		}
		page.Models = append(page.Models, entry{"models/" + m.ModelName, m.ModelName})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	json.NewEncoder(w).Encode(page)
}
