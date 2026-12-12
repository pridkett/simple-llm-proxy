package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// OpenAI speech formats with an exact ElevenLabs equivalent (ADR 025 §6).
// OpenAI's pcm is 24 kHz signed 16-bit little-endian, as is pcm_24000.
var openAISpeechFormats = map[string]string{"mp3": "mp3_44100_128", "opus": "opus_48000_128", "pcm": "pcm_24000"}

// Translated transcripts are buffered to build the OpenAI response shape.
const openAITranscriptLimit = 32 << 20

// openAIToElevenLabs serves an OpenAI audio request with an ElevenLabs alias.
func (h Media) openAIToElevenLabs(w http.ResponseWriter, req *http.Request, path string, input mediaBody) {
	if path == "/audio/speech" {
		h.openAISpeech(w, req, input)
	} else {
		h.openAITranscription(w, req, input)
	}
}

func (h Media) openAISpeech(w http.ResponseWriter, req *http.Request, input mediaBody) {
	if input.fields == nil {
		model.WriteError(w, model.ErrBadRequest("expected application/json"))
		return
	}
	fields := map[string]json.RawMessage{}
	query := url.Values{"output_format": {openAISpeechFormats["mp3"]}}
	var voice string
	for name, raw := range input.fields {
		switch name {
		case "model":
		case "input":
			fields["text"] = raw
		case "voice":
			if json.Unmarshal(raw, &voice) != nil || !elevenLabsVoiceID.MatchString(voice) {
				model.WriteError(w, model.ErrBadRequest("voice must be an ElevenLabs voice ID for ElevenLabs aliases"))
				return
			}
		case "response_format":
			var format string
			_ = json.Unmarshal(raw, &format)
			mapped, ok := openAISpeechFormats[format]
			if !ok {
				model.WriteError(w, model.ErrBadRequest("ElevenLabs aliases support response_format mp3, opus or pcm"))
				return
			}
			query.Set("output_format", mapped)
		case "speed":
			var speed float64
			if json.Unmarshal(raw, &speed) != nil || speed < 0.7 || speed > 1.2 {
				model.WriteError(w, model.ErrBadRequest("ElevenLabs aliases support speed from 0.7 to 1.2"))
				return
			}
			fields["voice_settings"], _ = json.Marshal(map[string]float64{"speed": speed})
		default:
			model.WriteError(w, model.ErrBadRequest(fmt.Sprintf("%s is not supported for ElevenLabs aliases", name)))
			return
		}
	}
	if voice == "" {
		model.WriteError(w, model.ErrBadRequest("voice is required"))
		return
	}
	h.speak(w, req, speechCall{alias: input.model, sessionID: input.sessionID, voice: voice, query: query, fields: fields})
}

func (h Media) openAITranscription(w http.ResponseWriter, req *http.Request, input mediaBody) {
	form := input.form
	if form == nil {
		model.WriteError(w, model.ErrBadRequest("expected multipart/form-data"))
		return
	}
	if len(form.File) != 1 || len(form.File["file"]) != 1 {
		model.WriteError(w, model.ErrBadRequest("exactly one file is required"))
		return
	}
	file := form.File["file"][0]
	format := "json"
	var fields []uploadField
	for name, values := range form.Value {
		if len(values) != 1 {
			model.WriteError(w, model.ErrBadRequest(fmt.Sprintf("%s must appear once", name)))
			return
		}
		switch name {
		case "model":
		case "language":
			fields = append(fields, uploadField{"language_code", values[0]})
		case "temperature":
			fields = append(fields, uploadField{"temperature", values[0]})
		case "response_format":
			if format = values[0]; format != "json" && format != "text" {
				model.WriteError(w, model.ErrBadRequest("ElevenLabs aliases support response_format json or text"))
				return
			}
		default:
			model.WriteError(w, model.ErrBadRequest(fmt.Sprintf("%s is not supported for ElevenLabs aliases", name)))
			return
		}
	}
	sort.Slice(fields, func(i, j int) bool { return fields[i].name < fields[j].name })

	var response *http.Response
	h.route(w, req, input.model, input.sessionID, elevenLabsRoute(config.ElevenLabsSpeechToText, false), func(ctx context.Context, d *provider.Deployment) error {
		reader, writer := io.Pipe()
		mw := multipart.NewWriter(writer)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = writer.CloseWithError(writeTranscriptionForm(mw, fields, d.ActualModel, file))
		}()
		var err error
		response, err = d.Provider.(provider.AudioGenerationProvider).GenerateAudio(ctx, provider.AudioRequest{
			Path: "/speech-to-text", ContentType: mw.FormDataContentType(), Body: reader, Expect: provider.AudioJSON,
		})
		_ = reader.Close()
		<-done
		usage := elevenLabsUsage(config.ElevenLabsSpeechToText, d, response)
		if err == nil {
			usage.USDPerSecond = formatRate(d.AudioCostPerSecond)
		}
		accounting.ObserveAudioGeneration(ctx, usage)
		return err
	}, func(ctx context.Context, _ string) (int, bool, error) {
		return deliverOpenAITranscript(ctx, w, response, format)
	})
}

func writeTranscriptionForm(mw *multipart.Writer, fields []uploadField, modelID string, header *multipart.FileHeader) error {
	for _, field := range append(fields, uploadField{"model_id", modelID}) {
		if err := mw.WriteField(field.name, field.value); err != nil {
			return err
		}
	}
	part, err := mw.CreateFormFile("file", uploadFileName(header.Filename))
	if err != nil {
		return err
	}
	file, err := header.Open()
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := io.Copy(part, file); err != nil {
		return err
	}
	return mw.Close()
}

// deliverOpenAITranscript reshapes an ElevenLabs transcript into OpenAI's json
// or text response. Words, speakers and other ElevenLabs detail are dropped.
func deliverOpenAITranscript(ctx context.Context, w http.ResponseWriter, response *http.Response, format string) (int, bool, error) {
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, openAITranscriptLimit+1))
	var parsed struct {
		Text     *string  `json:"text"`
		Duration *float64 `json:"audio_duration_secs"`
	}
	if err == nil && len(data) > openAITranscriptLimit {
		err = fmt.Errorf("ElevenLabs transcript exceeds %d bytes", openAITranscriptLimit)
	}
	if err == nil && (json.Unmarshal(data, &parsed) != nil || parsed.Text == nil) {
		err = fmt.Errorf("ElevenLabs returned a transcript without text")
	}
	if err != nil {
		model.WriteError(w, model.ErrProviderError("elevenlabs", err))
		return http.StatusBadGateway, false, err
	}
	if parsed.Duration != nil && *parsed.Duration >= 0 && *parsed.Duration < 1e12 {
		observeAudioDuration(ctx, int64(*parsed.Duration*1000+0.5))
	}
	w.Header().Set("Cache-Control", "no-store")
	callAccountingFromContext(ctx).prepareResponseCost(true)
	if format == "text" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, err = io.WriteString(w, *parsed.Text)
		return http.StatusOK, true, err
	}
	body, _ := json.Marshal(map[string]string{"text": *parsed.Text})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(body)
	return http.StatusOK, true, err
}
