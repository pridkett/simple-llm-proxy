package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// VoicesPath mirrors ElevenLabs' voice search, which only exists under /v2.
const VoicesPath = "/v2/voices"

const voicesTimeout = 30 * time.Second

// voiceQueryFields are the forwarded search parameters; true marks a repeatable one.
var voiceQueryFields = map[string]bool{
	"search": false, "page_size": false, "next_page_token": false, "sort": false, "sort_direction": false,
	"voice_type": false, "category": false, "gender": false, "age": false, "accent": false,
	"language": true, "use_cases": true, "include_total_count": false,
}

// Voices searches the voices of the ElevenLabs account behind the caller's
// aliases (ADR 025 §10). It costs no credits, so nothing is accounted.
func (h Media) Voices(w http.ResponseWriter, req *http.Request) {
	query, alias, err := voicesQuery(req)
	if err != nil {
		model.WriteError(w, model.ErrBadRequest(err.Error()))
		return
	}
	lister, perr := h.voiceLister(req, alias)
	if perr != nil {
		model.WriteError(w, perr)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), voicesTimeout)
	defer cancel()
	page, err := lister.ListVoices(ctx, query)
	if err != nil {
		model.WriteError(w, model.ErrProviderError("elevenlabs", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(page)
}

func voicesQuery(req *http.Request) (url.Values, string, error) {
	query, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil {
		return nil, "", errors.New("invalid query string")
	}
	alias := ""
	if values, ok := query["model"]; ok {
		if len(values) != 1 || values[0] == "" {
			return nil, "", errors.New("model must name one alias")
		}
		alias = values[0]
		delete(query, "model")
	}
	for name, values := range query {
		repeatable, known := voiceQueryFields[name]
		if !known {
			return nil, "", fmt.Errorf("unsupported query parameter %q", name)
		}
		if len(values) > 1 && !repeatable || len(values) > 20 {
			return nil, "", fmt.Errorf("query parameter %q appears too many times", name)
		}
		for _, value := range values {
			if len(value) > 1024 {
				return nil, "", fmt.Errorf("query parameter %q is too long", name)
			}
		}
	}
	if query.Has("page_size") {
		if n, err := strconv.Atoi(query.Get("page_size")); err != nil || n < 1 || n > 100 {
			return nil, "", errors.New("page_size must be between 1 and 100")
		}
	}
	return query, alias, nil
}

// voiceLister picks the account to search: the named alias's, or the only one
// behind the aliases this key may use.
func (h Media) voiceLister(req *http.Request, alias string) (provider.VoiceListProvider, *model.ProxyError) {
	key := middleware.APIKeyFromContext(req.Context())
	allowed := func(name string) bool {
		return key == nil || len(key.AllowedModels) == 0 || slices.Contains(key.AllowedModels, name)
	}
	if alias != "" && !allowed(alias) {
		return nil, model.ErrForbidden("model not allowed: " + alias)
	}
	found := map[string]provider.VoiceListProvider{} // by alias
	for _, d := range h.Router.Deployments() {
		lister, ok := d.Provider.(provider.VoiceListProvider)
		if !ok || d.Operation != config.ElevenLabsTextToSpeech && d.Operation != config.ElevenLabsVoiceChanger {
			continue
		}
		if alias != "" && d.ModelName != alias || !allowed(d.ModelName) || found[d.ModelName] != nil {
			continue
		}
		found[d.ModelName] = lister
	}
	if alias != "" {
		if found[alias] == nil {
			return nil, model.ErrNotFound("no ElevenLabs text_to_speech or voice_changer model named " + alias)
		}
		return found[alias], nil
	}
	var chosen provider.VoiceListProvider
	names := make([]string, 0, len(found))
	accounts := map[string]bool{}
	for name, lister := range found {
		names = append(names, name)
		accounts[lister.CreditAccount()] = true
		chosen = lister
	}
	slices.Sort(names)
	switch len(accounts) {
	case 0:
		return nil, model.ErrForbidden("this key has no ElevenLabs text_to_speech or voice_changer model")
	case 1:
		return chosen, nil
	default:
		return nil, model.ErrBadRequest("these models use different ElevenLabs accounts; add model=<alias> to pick one: " + strings.Join(names, ", "))
	}
}
