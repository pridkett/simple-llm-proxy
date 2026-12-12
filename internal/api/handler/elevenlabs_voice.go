package handler

import (
	"context"
	"net/http"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// VoiceChangerVariants are the upstream suffixes of /voice-changer/{voice_id}.
var VoiceChangerVariants = []string{"", "/stream"}

var voiceChangerFields = map[string]bool{
	"voice_settings": true, "seed": true, "remove_background_noise": true, "file_format": true,
	"voice_changer_mode": true, "pitch_shift_semitones": true, "accent_strength": true,
	"melody_strength": true, "cadence_strength": true, "target_accent": true,
}

// VoiceChanger proxies POST /v1/voice-changer/{voice_id}{variant} with a
// streamed audio upload. Its cost stays unknown (ADR 025 §4).
func (h Media) VoiceChanger(variant string) http.HandlerFunc {
	route := elevenLabsRoute(config.ElevenLabsVoiceChanger, variant == "/stream")
	return func(w http.ResponseWriter, req *http.Request) {
		voice, err := elevenLabsVoice(req)
		if err != nil {
			model.WriteError(w, model.ErrBadRequest(err.Error()))
			return
		}
		query, err := elevenLabsQuery(req, "output_format", "enable_logging")
		if err != nil {
			model.WriteError(w, model.ErrBadRequest(err.Error()))
			return
		}
		upload, perr := readElevenLabsUpload(w, req, "audio", voiceChangerFields)
		if perr != nil {
			model.WriteError(w, perr)
			return
		}
		var response *http.Response
		h.route(w, req, upload.alias, upload.sessionID, route, func(ctx context.Context, d *provider.Deployment) error {
			response, err = sendElevenLabsUpload(ctx, d, upload, provider.AudioRequest{
				Path: "/voice-changer/" + voice + variant, Query: query, Expect: provider.AudioBinary,
			})
			accounting.ObserveAudioGeneration(ctx, elevenLabsUsage(config.ElevenLabsVoiceChanger, d, response))
			return err
		}, func(ctx context.Context, _ string) (int, bool, error) {
			return deliverElevenLabs(ctx, w, response, "character-cost", "request-id")
		})
	}
}
