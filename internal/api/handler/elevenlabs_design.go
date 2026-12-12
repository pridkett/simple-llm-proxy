package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/api/middleware"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// VoiceDesignPath is excluded from request body logging: it carries base64 audio.
const VoiceDesignPath = "/v1/text-to-voice/design"

// Voice design accepts reference_audio_base64.
const elevenLabsDesignBodyLimit = 8 << 20

var voiceDesignFields = map[string]bool{
	"voice_description": true, "text": true, "auto_generate_text": true, "loudness": true, "seed": true,
	"guidance_scale": true, "stream_previews": true, "should_enhance": true, "remixing_session_id": true,
	"remixing_session_iteration_id": true, "quality": true, "reference_audio_base64": true, "prompt_strength": true,
}

var voiceCreateFields = map[string]bool{
	"voice_name": true, "voice_description": true, "generated_voice_id": true, "labels": true,
	"played_not_selected_voice_ids": true,
}

// DesignVoice proxies POST /v1/text-to-voice/design. The JSON response holds
// base64 previews and is forwarded without being parsed, logged or traced.
func (h Media) DesignVoice(w http.ResponseWriter, req *http.Request) {
	query, err := elevenLabsQuery(req, "output_format")
	if err != nil {
		model.WriteError(w, model.ErrBadRequest(err.Error()))
		return
	}
	fields, alias, sessionID, perr := readElevenLabsJSON(w, req, elevenLabsDesignBodyLimit)
	if perr != nil {
		model.WriteError(w, perr)
		return
	}
	if err := allowlistFields(fields, voiceDesignFields, "voice design"); err != nil {
		model.WriteError(w, model.ErrBadRequest(err.Error()))
		return
	}
	if !nonBlankString(fields["voice_description"]) {
		model.WriteError(w, model.ErrBadRequest("voice_description is required"))
		return
	}
	h.voiceDesign(w, req, alias, sessionID, "/text-to-voice/design", query, fields, true)
}

// CreateVoice proxies POST /v1/text-to-voice, which saves a designed voice into
// the ElevenLabs account's shared library. Only the master key may do this.
func (h Media) CreateVoice(w http.ResponseWriter, req *http.Request) {
	if middleware.APIKeyFromContext(req.Context()) != nil {
		model.WriteError(w, model.ErrForbidden("saving ElevenLabs voices requires the proxy master key"))
		return
	}
	if req.URL.RawQuery != "" {
		model.WriteError(w, model.ErrBadRequest("query parameters are not supported"))
		return
	}
	fields, alias, sessionID, perr := readElevenLabsJSON(w, req, 64<<10)
	if perr != nil {
		model.WriteError(w, perr)
		return
	}
	if err := allowlistFields(fields, voiceCreateFields, "voice creation"); err != nil {
		model.WriteError(w, model.ErrBadRequest(err.Error()))
		return
	}
	for _, field := range []string{"voice_name", "voice_description", "generated_voice_id"} {
		if !nonBlankString(fields[field]) {
			model.WriteError(w, model.ErrBadRequest(field+" is required"))
			return
		}
	}
	h.voiceDesign(w, req, alias, sessionID, "/text-to-voice", nil, fields, false)
}

func (h Media) voiceDesign(w http.ResponseWriter, req *http.Request, alias, sessionID, path string, query map[string][]string,
	fields map[string]json.RawMessage, setModel bool,
) {
	var response *http.Response
	h.route(w, req, alias, sessionID, elevenLabsRoute(config.ElevenLabsVoiceDesign, false), func(ctx context.Context, d *provider.Deployment) error {
		if setModel {
			fields["model_id"], _ = json.Marshal(d.ActualModel)
		}
		body, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		response, err = d.Provider.(provider.AudioGenerationProvider).GenerateAudio(ctx, provider.AudioRequest{
			Path: path, Query: query, Body: io.NopCloser(bytes.NewReader(body)), Expect: provider.AudioJSON,
		})
		accounting.ObserveAudioGeneration(ctx, elevenLabsUsage(config.ElevenLabsVoiceDesign, d, response))
		return err
	}, func(ctx context.Context, _ string) (int, bool, error) {
		return deliverElevenLabs(ctx, w, response, "request-id")
	})
}

func nonBlankString(raw json.RawMessage) bool {
	var value string
	return json.Unmarshal(raw, &value) == nil && strings.TrimSpace(value) != ""
}
