package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// speechToTextFields excludes fields that make ElevenLabs fetch URLs, deliver
// results to webhooks, or read the account's speaker library (ADR 025 §2).
var speechToTextFields = map[string]bool{
	"language_code": true, "secondary_language_codes": true, "numbers_format": true, "transcript_edit": true,
	"tag_audio_events": true, "num_speakers": true, "timestamps_granularity": true, "diarize": true,
	"diarization_threshold": true, "additional_formats": true, "file_format": true, "temperature": true,
	"seed": true, "use_multi_channel": true, "multichannel_output_style": true, "entity_detection": true,
	"no_verbatim": true, "detect_speaker_roles": true, "infer_speaker_names": true, "entity_redaction": true,
	"entity_redaction_mode": true, "keyterms": true,
}

// SpeechToText proxies POST /v1/speech-to-text with a streamed upload.
func (h Media) SpeechToText(w http.ResponseWriter, req *http.Request) {
	query, err := elevenLabsQuery(req, "enable_logging")
	if err != nil {
		model.WriteError(w, model.ErrBadRequest(err.Error()))
		return
	}
	upload, perr := readElevenLabsUpload(w, req, "file", speechToTextFields)
	if perr != nil {
		model.WriteError(w, perr)
		return
	}
	var response *http.Response
	h.route(w, req, upload.alias, upload.sessionID, elevenLabsRoute(config.ElevenLabsSpeechToText, false), func(ctx context.Context, d *provider.Deployment) error {
		response, err = sendElevenLabsUpload(ctx, d, upload, provider.AudioRequest{Path: "/speech-to-text", Query: query, Expect: provider.AudioJSON})
		usage := elevenLabsUsage(config.ElevenLabsSpeechToText, d, response)
		if err == nil {
			usage.USDPerSecond = formatRate(d.AudioCostPerSecond)
		}
		accounting.ObserveAudioGeneration(ctx, usage)
		return err
	}, func(ctx context.Context, _ string) (int, bool, error) {
		return deliverTranscription(ctx, w, response)
	})
}

// sendElevenLabsUpload streams the upload to the deployment once.
func sendElevenLabsUpload(ctx context.Context, d *provider.Deployment, upload *elevenLabsUpload, ar provider.AudioRequest) (*http.Response, error) {
	body, contentType, finish, err := upload.open(d.ActualModel)
	if err != nil {
		return nil, err
	}
	ar.Body, ar.ContentType = body, contentType
	response, err := d.Provider.(provider.AudioGenerationProvider).GenerateAudio(ctx, ar)
	if uploadErr := finish(); uploadErr != nil {
		if response != nil {
			response.Body.Close()
		}
		return nil, uploadErr
	}
	return response, err
}

// deliverTranscription forwards the JSON transcript unchanged and reads only the
// top-level audio_duration_secs for accounting. Transcripts are never captured.
func deliverTranscription(ctx context.Context, w http.ResponseWriter, response *http.Response) (int, bool, error) {
	defer response.Body.Close()
	w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
	w.Header().Set("Cache-Control", "no-store")
	if id := response.Header.Get("request-id"); id != "" {
		w.Header().Set("request-id", id)
	}
	callAccountingFromContext(ctx).prepareResponseCost(true)
	w.WriteHeader(response.StatusCode)
	output := mediaFlushWriter{w}
	if seconds, ok := topLevelNumber(io.TeeReader(response.Body, output), "audio_duration_secs"); ok && seconds >= 0 && seconds < math.MaxInt64/1000 {
		millis := int64(math.Round(seconds * 1000))
		observeAudioDuration(ctx, millis)
	}
	_, err := io.Copy(output, response.Body)
	return response.StatusCode, true, err
}

// observeAudioDuration adds a measured input duration to the attempt's evidence.
func observeAudioDuration(ctx context.Context, millis int64) {
	usage := accounting.AudioGenerationUsageFrom(ctx)
	if usage == nil {
		return
	}
	usage.AudioDurationMS = &millis
	accounting.ObserveAudioGeneration(ctx, *usage)
}

// topLevelNumber walks a JSON object token by token, so arbitrarily large word
// lists are skipped without being held in memory.
func topLevelNumber(r io.Reader, key string) (float64, bool) {
	dec := json.NewDecoder(r)
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return 0, false
	}
	var found float64
	ok := false
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return 0, false
		}
		if name == key {
			tok, err := dec.Token()
			if err != nil {
				return 0, false
			}
			if number, isNumber := tok.(json.Number); isNumber {
				found, err = number.Float64()
				ok = err == nil
			}
			continue
		}
		if err := skipJSONValue(dec); err != nil {
			return 0, false
		}
	}
	return found, ok
}

func skipJSONValue(dec *json.Decoder) error {
	depth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if delim, isDelim := tok.(json.Delim); isDelim {
			if delim == '{' || delim == '[' {
				depth++
			} else {
				depth--
			}
		}
		if depth == 0 {
			return nil
		}
		if depth < 0 {
			return errors.New("unbalanced JSON")
		}
	}
}
