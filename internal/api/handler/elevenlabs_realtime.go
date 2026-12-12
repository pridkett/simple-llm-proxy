package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/gorilla/websocket"
	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/config"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// Query parameters forwarded on each realtime socket. Credentials (token,
// authorization, single_use_token) and model_id are never accepted.
var (
	textToSpeechSocketQuery = map[string]bool{
		"language_code": true, "enable_logging": true, "output_format": true, "inactivity_timeout": true,
		"sync_alignment": true, "auto_mode": true, "apply_text_normalization": true, "seed": true,
		"enable_ssml_parsing": true,
	}
	speechToTextSocketQuery = map[string]bool{
		"audio_format": true, "num_channels": true, "use_multi_channel": true, "language_code": true,
		"secondary_languages": true, "commit_strategy": true, "vad_threshold": true, "vad_silence_threshold_secs": true,
		"min_speech_duration_ms": true, "min_silence_duration_ms": true, "include_timestamps": true,
		"include_language_detection": true, "keyterms": true, "no_verbatim": true, "multilang_mode": true,
		"diarize": true, "infer_speaker_names": true, "entity_detection": true, "entity_redaction": true,
		"entity_redaction_mode": true, "transcript_edit": true, "filter_background_audio": true,
		"keepalive_interval_ms": true, "enable_logging": true,
	}
)

// SpeechToTextRealtime relays GET /v1/speech-to-text/realtime.
func (h Media) SpeechToTextRealtime(w http.ResponseWriter, req *http.Request) {
	h.elevenLabsSocket(w, req, config.ElevenLabsSpeechToTextLive, "/speech-to-text/realtime", speechToTextSocketQuery)
}

// TextToSpeechRealtime relays GET /v1/text-to-speech/{voice_id}/stream-input.
func (h Media) TextToSpeechRealtime(w http.ResponseWriter, req *http.Request) {
	voice, err := elevenLabsVoice(req)
	if err != nil {
		model.WriteError(w, model.ErrBadRequest(err.Error()))
		return
	}
	h.elevenLabsSocket(w, req, config.ElevenLabsTextToSpeech, "/text-to-speech/"+voice+"/stream-input", textToSpeechSocketQuery)
}

func (h Media) elevenLabsSocket(w http.ResponseWriter, req *http.Request, operation, path string, allowed map[string]bool) {
	if perr := realtimeUpgradeError(req); perr != nil {
		model.WriteError(w, perr)
		return
	}
	alias, query, err := elevenLabsSocketQuery(req, allowed)
	if err != nil {
		model.WriteError(w, model.ErrBadRequest(err.Error()))
		return
	}
	meter, err := newSocketMeter(operation, query)
	if err != nil {
		model.WriteError(w, model.ErrBadRequest(err.Error()))
		return
	}
	route := elevenLabsRoute(operation, true)
	route.realtime = true
	var upstream *websocket.Conn
	h.route(w, req, alias, req.Header.Get("X-Session-ID"), route, func(ctx context.Context, d *provider.Deployment) error {
		realtime, ok := d.Provider.(provider.AudioRealtimeProvider)
		if !ok {
			return fmt.Errorf("deployment does not support realtime audio")
		}
		upstreamQuery := url.Values{"model_id": {d.ActualModel}}
		for name, values := range query {
			upstreamQuery[name] = values
		}
		upstream, err = realtime.ConnectAudio(ctx, path, upstreamQuery)
		usage := accounting.AudioGenerationUsage{Operation: operation, Account: creditAccount(d)}
		if err == nil {
			usage.USDPerSecond, usage.USDPerCharacter = formatRate(d.AudioCostPerSecond), formatRate(d.CostPerCharacter)
			// Sockets report no credits; the rate makes that visible as a warning.
			usage.USDPerCredit = formatRate(d.CostPerCredit)
		}
		accounting.ObserveAudioGeneration(ctx, usage)
		return err
	}, func(ctx context.Context, _ string) (int, bool, error) {
		defer upstream.Close()
		// The upgrader writes the handshake directly, so pass the proxy's
		// accounting and routing headers explicitly.
		upgrader := websocket.Upgrader{HandshakeTimeout: realtimeWriteTimeout}
		client, err := upgrader.Upgrade(w, req, w.Header())
		if err != nil {
			return 0, true, err
		}
		defer client.Close()
		err = relayWebSocket(ctx, client, upstream, meter.clientEvent, func([]byte) {}, func(context.Context) {})
		meter.record(ctx)
		return http.StatusSwitchingProtocols, true, err
	})
}

// realtimeUpgradeError enforces a WebSocket upgrade from the proxy's own origin.
func realtimeUpgradeError(req *http.Request) *model.ProxyError {
	if !websocket.IsWebSocketUpgrade(req) {
		return model.ErrBadRequest("WebSocket upgrade required")
	}
	if origin := req.Header.Get("Origin"); origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(parsed.Host, req.Host) {
			return model.ErrForbidden("WebSocket origin must match the proxy host")
		}
	}
	return nil
}

func elevenLabsSocketQuery(req *http.Request, allowed map[string]bool) (string, url.Values, error) {
	query, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil || len(query["model"]) != 1 || strings.TrimSpace(query.Get("model")) == "" {
		return "", nil, fmt.Errorf("exactly one model query parameter is required")
	}
	alias := query.Get("model")
	delete(query, "model")
	for name, values := range query {
		if !allowed[name] {
			return "", nil, fmt.Errorf("unsupported query parameter %q", name)
		}
		for _, value := range values {
			if len(value) > 1024 {
				return "", nil, fmt.Errorf("query parameter %q is too long", name)
			}
		}
		if (name == "output_format" || name == "audio_format") && (len(values) != 1 || !elevenLabsOutputFormat.MatchString(values[0])) {
			return "", nil, fmt.Errorf("%s must be a single ElevenLabs format name", name)
		}
	}
	return alias, query, nil
}

// socketMeter measures realtime usage from client messages: text code points
// for text to speech, and decoded audio bytes for speech to text.
type socketMeter struct {
	operation      string
	bytesPerSecond int64
	characters     atomic.Int64
	audioBytes     atomic.Int64
}

func newSocketMeter(operation string, query url.Values) (*socketMeter, error) {
	m := &socketMeter{operation: operation}
	if operation != config.ElevenLabsSpeechToTextLive {
		return m, nil
	}
	format := query.Get("audio_format")
	if format == "" {
		format = "pcm_16000"
	}
	channels := int64(1)
	if value := query.Get("num_channels"); value != "" {
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil || n < 1 || n > 32 {
			return nil, fmt.Errorf("num_channels must be an integer from 1 to 32")
		}
		channels = n
	}
	// PCM is 16-bit; the companded formats use one byte per sample. Unknown
	// formats are forwarded, and their duration stays unknown.
	codec, rate, _ := strings.Cut(format, "_")
	if hz, err := strconv.ParseInt(rate, 10, 64); err == nil && hz > 0 && hz <= 192000 {
		switch codec {
		case "pcm":
			m.bytesPerSecond = 2 * hz * channels
		case "ulaw", "alaw":
			m.bytesPerSecond = hz * channels
		}
	}
	return m, nil
}

// clientEvent refuses credentials in messages and meters accepted input.
func (m *socketMeter) clientEvent(data []byte) ([]byte, error) {
	var message map[string]json.RawMessage
	if json.Unmarshal(data, &message) != nil || message == nil {
		return nil, errRealtimeEvent
	}
	for field := range message {
		switch strings.ToLower(strings.ReplaceAll(field, "_", "-")) {
		case "xi-api-key", "authorization", "token", "single-use-token":
			return nil, errRealtimeEvent
		}
	}
	if m.operation == config.ElevenLabsTextToSpeech {
		var text string
		if json.Unmarshal(message["text"], &text) == nil {
			m.characters.Add(int64(utf8.RuneCountInString(strings.TrimSpace(text))))
		}
		return data, nil
	}
	var audio string
	if json.Unmarshal(message["audio_base_64"], &audio) == nil {
		padding := len(audio) - len(strings.TrimRight(audio, "="))
		m.audioBytes.Add(int64(len(audio)/4*3 - padding))
	}
	return data, nil
}

// record adds the measured input to the attempt's accounting evidence.
func (m *socketMeter) record(ctx context.Context) {
	usage := accounting.AudioGenerationUsageFrom(ctx)
	if usage == nil {
		return
	}
	if m.operation == config.ElevenLabsTextToSpeech {
		characters := m.characters.Load()
		usage.InputCharacters = &characters
	} else if m.bytesPerSecond > 0 {
		millis := m.audioBytes.Load() * 1000 / m.bytesPerSecond
		usage.AudioDurationMS = &millis
	}
	accounting.ObserveAudioGeneration(ctx, *usage)
}
