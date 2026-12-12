package config

import (
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
)

// ElevenLabs operations a deployment can serve (ADR 025). Each alias serves one.
const (
	ElevenLabsSoundGeneration     = "sound_generation"
	ElevenLabsMusic               = "music"
	ElevenLabsTextToSpeech        = "text_to_speech"
	ElevenLabsSpeechToText        = "speech_to_text"
	ElevenLabsSpeechToTextLive    = "speech_to_text_realtime"
	ElevenLabsVoiceChanger        = "voice_changer"
	ElevenLabsVoiceDesign         = "voice_design"
	elevenLabsRealtimeAgentPrefix = "eleven_realtime_"
)

// ElevenLabsOperations lists the accepted values of a deployment's operation field.
var ElevenLabsOperations = []string{
	ElevenLabsSoundGeneration, ElevenLabsMusic, ElevenLabsTextToSpeech, ElevenLabsSpeechToText,
	ElevenLabsSpeechToTextLive, ElevenLabsVoiceChanger, ElevenLabsVoiceDesign,
}

// Upstream paths, below the API base, of the fixed-path generation operations.
const (
	ElevenLabsSoundPath = "/sound-generation"
	ElevenLabsMusicPath = "/music"
)

// InferElevenLabsOperation maps a known ElevenLabs model family to its operation.
// It returns "" for a model it cannot place, including realtime agent models.
func InferElevenLabsOperation(model string) string {
	family := func(prefix string) bool { return strings.HasPrefix(model, prefix) && model != prefix }
	switch {
	case family("eleven_text_to_sound_"):
		return ElevenLabsSoundGeneration
	case family("music_"):
		return ElevenLabsMusic
	case family("scribe_") && (strings.HasSuffix(model, "_live") || strings.HasSuffix(model, "_realtime")):
		return ElevenLabsSpeechToTextLive
	case family("scribe_"):
		return ElevenLabsSpeechToText
	case family("eleven_voice_changer_") || (family("eleven_") && strings.Contains(model, "_sts_")):
		return ElevenLabsVoiceChanger
	case family("eleven_") && strings.Contains(model, "_ttv_"):
		return ElevenLabsVoiceDesign
	case strings.HasPrefix(model, elevenLabsRealtimeAgentPrefix):
		return ""
	case family("eleven_"):
		return ElevenLabsTextToSpeech
	default:
		return ""
	}
}

// ElevenLabsOperation is the deployment's explicit operation, or the one inferred
// from its model. It is "" for non-ElevenLabs deployments.
func (mc ModelConfig) ElevenLabsOperation() string {
	parsed := ParseModelString(mc.LiteLLMParams.Model)
	if parsed.Provider != "elevenlabs" {
		return ""
	}
	if mc.Operation != "" {
		return mc.Operation
	}
	return InferElevenLabsOperation(parsed.ModelName)
}

func (mc ModelConfig) ValidateAudio() error {
	parsed := ParseModelString(mc.LiteLLMParams.Model)
	if parsed.Provider != "elevenlabs" {
		if mc.Operation != "" {
			return fmt.Errorf("operation requires an ElevenLabs model")
		}
		if mc.CostPerCredit != nil {
			return fmt.Errorf("cost_per_credit requires an ElevenLabs model")
		}
		// OpenAI speech is priced per input character and transcription per
		// second of audio (ADR 026). An OpenAI model is one or the other.
		rates := []struct {
			name  string
			value *float64
		}{{"audio_cost_per_second", mc.AudioCostPerSecond}, {"cost_per_character", mc.CostPerCharacter}}
		for _, rate := range rates {
			if rate.value == nil {
				continue
			}
			if parsed.Provider != "openai" {
				return fmt.Errorf("%s requires an ElevenLabs or OpenAI model", rate.name)
			}
			if err := validAudioRate(rate.name, *rate.value); err != nil {
				return err
			}
		}
		if mc.AudioCostPerSecond != nil && mc.CostPerCharacter != nil {
			return fmt.Errorf("an OpenAI deployment sets either audio_cost_per_second or cost_per_character, not both")
		}
		return nil
	}
	if mc.Operation != "" && !slices.Contains(ElevenLabsOperations, mc.Operation) {
		return fmt.Errorf("unknown ElevenLabs operation %q; use one of %s", mc.Operation, strings.Join(ElevenLabsOperations, ", "))
	}
	operation := mc.ElevenLabsOperation()
	if operation == "" {
		if strings.HasPrefix(parsed.ModelName, elevenLabsRealtimeAgentPrefix) {
			return fmt.Errorf("ElevenLabs realtime agent models are not supported (see ADR 025)")
		}
		return fmt.Errorf("cannot infer the ElevenLabs operation for model %q; set operation to one of %s",
			parsed.ModelName, strings.Join(ElevenLabsOperations, ", "))
	}
	if mc.Decision != nil || mc.TPM != 0 {
		return fmt.Errorf("ElevenLabs deployments cannot use decision or token limits")
	}
	if strings.TrimSpace(mc.LiteLLMParams.APIKey) == "" {
		return fmt.Errorf("ElevenLabs api_key is required")
	}
	if base := mc.LiteLLMParams.APIBase; base != "" {
		u, err := url.Parse(base)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
			u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(base, "#") {
			return fmt.Errorf("ElevenLabs api_base must be an HTTP(S) URL without credentials, a query, or a fragment")
		}
	}
	// Every operation can report credits (ADR 027).
	if mc.CostPerCredit != nil {
		if err := validAudioRate("cost_per_credit", *mc.CostPerCredit); err != nil {
			return err
		}
	}
	for _, rate := range []struct {
		name       string
		value      *float64
		operations []string
	}{
		{"audio_cost_per_second", mc.AudioCostPerSecond, []string{ElevenLabsSoundGeneration, ElevenLabsMusic, ElevenLabsSpeechToText, ElevenLabsSpeechToTextLive}},
		{"cost_per_character", mc.CostPerCharacter, []string{ElevenLabsTextToSpeech}},
	} {
		if rate.value == nil {
			continue
		}
		if !slices.Contains(rate.operations, operation) {
			return fmt.Errorf("%s does not apply to the ElevenLabs %s operation", rate.name, operation)
		}
		if err := validAudioRate(rate.name, *rate.value); err != nil {
			return err
		}
	}
	return nil
}

func validAudioRate(name string, value float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return fmt.Errorf("%s must be finite and nonnegative", name)
	}
	return nil
}
