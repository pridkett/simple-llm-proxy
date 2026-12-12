package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// Text to speech accepts eleven_v4's 100,000-character limit plus settings.
const elevenLabsSpeechBodyLimit = 512 << 10

var (
	elevenLabsVoiceID      = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)
	elevenLabsOutputFormat = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
)

// TextToSpeechVariants are the upstream suffixes of /text-to-speech/{voice_id}.
var TextToSpeechVariants = []string{"", "/stream", "/with-timestamps", "/stream/with-timestamps"}

var textToSpeechFields = map[string]bool{
	"text": true, "voice_settings": true, "language_code": true, "seed": true,
	"previous_text": true, "next_text": true, "previous_request_ids": true, "next_request_ids": true,
	"pronunciation_dictionary_locators": true, "apply_text_normalization": true,
	"apply_language_text_normalization": true, "use_pvc_as_ivc": true, "audio_effects": true,
}

func elevenLabsRoute(operation string, stream bool) mediaRoute {
	return mediaRoute{
		providerName:        "elevenlabs",
		operation:           operation,
		stream:              stream,
		stopOnUpstreamError: true,
		eligible: func(d *provider.Deployment) bool {
			_, supported := d.Provider.(provider.AudioGenerationProvider)
			return supported && d.Operation == operation
		},
	}
}

// elevenLabsVoice reads the {voice_id} path parameter as an opaque token, so it
// cannot change the upstream path.
func elevenLabsVoice(req *http.Request) (string, error) {
	voice := chi.URLParam(req, "voice_id")
	if !elevenLabsVoiceID.MatchString(voice) {
		return "", errors.New("voice_id must be 1-64 letters or digits")
	}
	return voice, nil
}

// elevenLabsQuery allowlists query parameters forwarded to ElevenLabs.
func elevenLabsQuery(req *http.Request, allowed ...string) (url.Values, error) {
	query, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil {
		return nil, errors.New("invalid query string")
	}
	for name, values := range query {
		known := false
		for _, a := range allowed {
			known = known || a == name
		}
		if !known {
			return nil, fmt.Errorf("unsupported query parameter %q", name)
		}
		if len(values) != 1 {
			return nil, fmt.Errorf("query parameter %q must appear once", name)
		}
		switch value := values[0]; name {
		case "output_format":
			if !elevenLabsOutputFormat.MatchString(value) {
				return nil, errors.New("output_format must be an ElevenLabs output format name")
			}
		case "enable_logging":
			if value != "true" && value != "false" {
				return nil, errors.New("enable_logging must be true or false")
			}
		}
	}
	return query, nil
}

// readElevenLabsJSON decodes a size-limited JSON object, consumes proxy session
// fields, and resolves the alias from "model". The proxy sets model_id itself.
func readElevenLabsJSON(w http.ResponseWriter, req *http.Request, limit int64) (map[string]json.RawMessage, string, string, *model.ProxyError) {
	if header := req.Header.Get("Content-Type"); header != "" {
		if contentType, _, err := mime.ParseMediaType(header); err != nil || contentType != "application/json" {
			return nil, "", "", model.ErrBadRequest("expected application/json")
		}
	}
	req.Body = http.MaxBytesReader(w, req.Body, limit)
	var fields map[string]json.RawMessage
	sessionID, err := decodeSessionRequest(req, &fields, true)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, "", "", &model.ProxyError{StatusCode: http.StatusRequestEntityTooLarge, Message: "audio request exceeds size limit", Type: "invalid_request_error"}
		}
		return nil, "", "", model.ErrBadRequest(err.Error())
	}
	alias, err := mediaModel(fields["model"])
	if err != nil {
		return nil, "", "", model.ErrBadRequest(err.Error())
	}
	delete(fields, "model")
	return fields, alias, sessionID, nil
}

func allowlistFields(fields map[string]json.RawMessage, allowed map[string]bool, kind string) error {
	for field := range fields {
		if !allowed[field] {
			return fmt.Errorf("unsupported %s field %q", kind, field)
		}
	}
	return nil
}

// elevenLabsUsage collects upstream billing metadata common to every operation.
// elevenLabsUsage starts an attempt's audio evidence: the serving account, and
// after an upstream success the reported credits and the credit rate (ADR 027).
func elevenLabsUsage(operation string, d *provider.Deployment, response *http.Response) accounting.AudioGenerationUsage {
	usage := accounting.AudioGenerationUsage{Operation: operation, Account: creditAccount(d)}
	if response != nil {
		usage.USDPerCredit = formatRate(d.CostPerCredit)
		if cost, err := strconv.ParseInt(response.Header.Get("character-cost"), 10, 64); err == nil && cost >= 0 {
			usage.CharacterCost = &cost
		}
		if id := response.Header.Get("request-id"); len(id) <= 128 {
			usage.RequestID = id
		}
	}
	return usage
}

func creditAccount(d *provider.Deployment) string {
	if account, ok := d.Provider.(provider.CreditAccountProvider); ok {
		return account.CreditAccount()
	}
	return ""
}

func formatRate(rate *float64) *string {
	if rate == nil {
		return nil
	}
	value := strconv.FormatFloat(*rate, 'f', -1, 64)
	return &value
}

// deliverElevenLabs streams an upstream body to the client unchanged, flushing
// each read. Audio, base64 JSON and timestamp chunks are not inspected.
func deliverElevenLabs(ctx context.Context, w http.ResponseWriter, response *http.Response, headers ...string) (int, bool, error) {
	defer response.Body.Close()
	for _, name := range append([]string{"Content-Type", "Content-Disposition"}, headers...) {
		if value := response.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	callAccountingFromContext(ctx).prepareResponseCost(true)
	w.WriteHeader(response.StatusCode)
	_ = http.NewResponseController(w).Flush()
	_, err := io.Copy(mediaFlushWriter{w}, response.Body)
	return response.StatusCode, true, err
}

// speechCall is one validated text to speech request.
type speechCall struct {
	alias, sessionID, voice, variant string
	query                            url.Values
	fields                           map[string]json.RawMessage
}

// TextToSpeech proxies POST /v1/text-to-speech/{voice_id}{variant}.
func (h Media) TextToSpeech(variant string) http.HandlerFunc {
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
		fields, alias, sessionID, perr := readElevenLabsJSON(w, req, elevenLabsSpeechBodyLimit)
		if perr != nil {
			model.WriteError(w, perr)
			return
		}
		if err := allowlistFields(fields, textToSpeechFields, "text to speech"); err != nil {
			model.WriteError(w, model.ErrBadRequest(err.Error()))
			return
		}
		h.speak(w, req, speechCall{alias: alias, sessionID: sessionID, voice: voice, variant: variant, query: query, fields: fields})
	}
}

// speak sends a validated text to speech call to a text_to_speech deployment.
func (h Media) speak(w http.ResponseWriter, req *http.Request, call speechCall) {
	var text string
	if json.Unmarshal(call.fields["text"], &text) != nil || strings.TrimSpace(text) == "" {
		model.WriteError(w, model.ErrBadRequest("text is required"))
		return
	}
	characters := int64(utf8.RuneCountInString(text))
	expect := provider.AudioBinary
	switch call.variant {
	case "/with-timestamps":
		expect = provider.AudioJSON
	case "/stream/with-timestamps":
		expect = provider.AudioJSONStream
	}
	route := elevenLabsRoute(config.ElevenLabsTextToSpeech, strings.HasPrefix(call.variant, "/stream"))
	var response *http.Response
	h.route(w, req, call.alias, call.sessionID, route, func(ctx context.Context, d *provider.Deployment) error {
		call.fields["model_id"], _ = json.Marshal(d.ActualModel)
		body, err := json.Marshal(call.fields)
		if err != nil {
			return err
		}
		// A reader without GetBody prevents transport replay of this POST.
		response, err = d.Provider.(provider.AudioGenerationProvider).GenerateAudio(ctx, provider.AudioRequest{
			Path: "/text-to-speech/" + call.voice + call.variant, Query: call.query, Body: io.NopCloser(bytes.NewReader(body)), Expect: expect,
		})
		usage := elevenLabsUsage(config.ElevenLabsTextToSpeech, d, response)
		usage.InputCharacters = &characters
		if err == nil {
			usage.USDPerCharacter = formatRate(d.CostPerCharacter)
		}
		accounting.ObserveAudioGeneration(ctx, usage)
		return err
	}, func(ctx context.Context, _ string) (int, bool, error) {
		return deliverElevenLabs(ctx, w, response, "character-cost", "request-id")
	})
}
