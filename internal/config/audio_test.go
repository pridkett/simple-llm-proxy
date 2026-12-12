package config

import (
	"strings"
	"testing"
)

func TestElevenLabsAudioConfig(t *testing.T) {
	t.Setenv("TEST_ELEVENLABS_KEY", "server-key")
	const model = `
model_list:
  - model_name: game-sfx
    audio_cost_per_second: 0.0025
    litellm_params:
      model: elevenlabs/eleven_text_to_sound_v3
      api_key: os.environ/TEST_ELEVENLABS_KEY
`
	cfg, err := Parse([]byte(model))
	if err != nil {
		t.Fatal(err)
	}
	d := cfg.ModelList[0]
	if d.LiteLLMParams.APIKey != "server-key" || d.AudioCostPerSecond == nil || *d.AudioCostPerSecond != 0.0025 {
		t.Fatal("ElevenLabs deployment did not load its credential and estimate")
	}
	for _, tc := range []struct{ name, from, to, message string }{
		{"negative rate", "0.0025", "-0.01", "finite and nonnegative"},
		{"unresolved credential", "os.environ/TEST_ELEVENLABS_KEY", "os.environ/UNSET_TEST_ELEVENLABS_KEY", "api_key is required"},
		{"uninferable model", "eleven_text_to_sound_v3", "custom_voice_model", "set operation to one of"},
		{"realtime agent model", "eleven_text_to_sound_v3", "eleven_realtime_v1_mini", "realtime agent models are not supported"},
		{"unknown operation", "audio_cost_per_second: 0.0025", "operation: dubbing", `unknown ElevenLabs operation "dubbing"`},
		{"empty operation", "audio_cost_per_second: 0.0025", "operation: ''", "operation must be a non-empty string"},
		{"rate on text to speech", "eleven_text_to_sound_v3", "eleven_v4", "does not apply to the ElevenLabs text_to_speech operation"},
		{"character rate on sound", "audio_cost_per_second: 0.0025", "cost_per_character: 0.001", "cost_per_character does not apply to the ElevenLabs sound_generation operation"},
		{"character rate on another provider", "audio_cost_per_second: 0.0025\n    litellm_params:\n      model: elevenlabs/", "cost_per_character: 0.001\n    litellm_params:\n      model: anthropic/", "cost_per_character requires an ElevenLabs or OpenAI model"},
		{"negative OpenAI character rate", "audio_cost_per_second: 0.0025\n    litellm_params:\n      model: elevenlabs/", "cost_per_character: -0.001\n    litellm_params:\n      model: openai/", "finite and nonnegative"},
		{"non-audio provider", "elevenlabs/", "anthropic/", "audio_cost_per_second requires an ElevenLabs or OpenAI model"},
		{"both rates on OpenAI", "audio_cost_per_second: 0.0025\n    litellm_params:\n      model: elevenlabs/", "audio_cost_per_second: 0.0025\n    cost_per_character: 0.001\n    litellm_params:\n      model: openai/", "not both"},
		{"operation on non-audio provider", "audio_cost_per_second: 0.0025\n    litellm_params:\n      model: elevenlabs/", "operation: music\n    litellm_params:\n      model: openai/", "operation requires an ElevenLabs model"},
		{"credit rate on another provider", "audio_cost_per_second: 0.0025\n    litellm_params:\n      model: elevenlabs/", "cost_per_credit: 0.0002\n    litellm_params:\n      model: openai/", "cost_per_credit requires an ElevenLabs model"},
		{"negative credit rate", "audio_cost_per_second: 0.0025", "cost_per_credit: -0.0002", "cost_per_credit must be finite and nonnegative"},
		{"credit rate as text", "audio_cost_per_second: 0.0025", "cost_per_credit: cheap", "cost_per_credit must be a number"},
		{"credential in base URL", "api_key:", "api_base: https://user:secret@example.com/v1\n      api_key:", "without credentials"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(strings.Replace(model, tc.from, tc.to, 1)))
			if err == nil || !strings.Contains(err.Error(), tc.message) || strings.Contains(err.Error(), "user:secret") {
				t.Fatalf("validation error = %v, want %q", err, tc.message)
			}
		})
	}
}

// Credits are reported by every operation, so cost_per_credit fits each one
// and combines with the local fallback rates (ADR 027).
func TestElevenLabsCreditRate(t *testing.T) {
	t.Setenv("TEST_ELEVENLABS_KEY", "server-key")
	cfg, err := Parse([]byte(`
model_list:
  - model_name: narrator
    cost_per_credit: 0.00022
    cost_per_character: 0.0002
    litellm_params: {model: elevenlabs/eleven_v3, api_key: os.environ/TEST_ELEVENLABS_KEY}
  - model_name: changer
    cost_per_credit: 0.00022
    litellm_params: {model: elevenlabs/eleven_multilingual_sts_v2, api_key: os.environ/TEST_ELEVENLABS_KEY}
  - model_name: scribe
    cost_per_credit: 0
    audio_cost_per_second: 0.0001
    litellm_params: {model: elevenlabs/scribe_v3, api_key: os.environ/TEST_ELEVENLABS_KEY}
`))
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []float64{0.00022, 0.00022, 0} {
		if rate := cfg.ModelList[i].CostPerCredit; rate == nil || *rate != want {
			t.Errorf("%s cost_per_credit = %v, want %v", cfg.ModelList[i].ModelName, rate, want)
		}
	}
}

func TestOpenAIAudioRates(t *testing.T) {
	t.Setenv("TEST_OPENAI_KEY", "server-key")
	cfg, err := Parse([]byte(`
model_list:
  - model_name: narrator
    cost_per_character: 0.000015
    litellm_params: {model: openai/tts-1, api_key: os.environ/TEST_OPENAI_KEY}
  - model_name: transcriber
    audio_cost_per_second: 0.0001
    litellm_params: {model: openai/whisper-1, api_key: os.environ/TEST_OPENAI_KEY}
`))
	if err != nil {
		t.Fatal(err)
	}
	if rate := cfg.ModelList[0].CostPerCharacter; rate == nil || *rate != 0.000015 {
		t.Fatalf("cost_per_character = %v", rate)
	}
	if rate := cfg.ModelList[1].AudioCostPerSecond; rate == nil || *rate != 0.0001 {
		t.Fatalf("audio_cost_per_second = %v", rate)
	}
}

// The deployed configuration names only the model, so it must keep loading as-is.
func TestElevenLabsExistingConfigLoadsUnchanged(t *testing.T) {
	t.Setenv("TEST_ELEVENLABS_KEY", "server-key")
	cfg, err := Parse([]byte(`
model_list:
  - model_name: elevenlabs/eleven_text_to_sound_v3
    litellm_params: {model: elevenlabs/eleven_text_to_sound_v3, api_key: os.environ/TEST_ELEVENLABS_KEY}
  - model_name: elevenlabs/music_v2_5
    litellm_params: {model: elevenlabs/music_v2_5, api_key: os.environ/TEST_ELEVENLABS_KEY}
  - model_name: elevenlabs/music_v2
    litellm_params: {model: elevenlabs/music_v2, api_key: os.environ/TEST_ELEVENLABS_KEY}
  - model_name: elevenlabs/eleven_v4
    litellm_params: {model: elevenlabs/eleven_v4, api_key: os.environ/TEST_ELEVENLABS_KEY}
  - model_name: elevenlabs/scribe_v3
    litellm_params: {model: elevenlabs/scribe_v3, api_key: os.environ/TEST_ELEVENLABS_KEY}
  - model_name: next-voice
    operation: text_to_speech
    litellm_params: {model: elevenlabs/brand_new_voice_model, api_key: os.environ/TEST_ELEVENLABS_KEY}
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{ElevenLabsSoundGeneration, ElevenLabsMusic, ElevenLabsMusic, ElevenLabsTextToSpeech, ElevenLabsSpeechToText, ElevenLabsTextToSpeech}
	for i, mc := range cfg.ModelList {
		if got := mc.ElevenLabsOperation(); got != want[i] {
			t.Errorf("%s operation = %q, want %q", mc.ModelName, got, want[i])
		}
	}
}

func TestInferElevenLabsOperation(t *testing.T) {
	for model, want := range map[string]string{
		"eleven_text_to_sound_v3":    ElevenLabsSoundGeneration,
		"eleven_text_to_sound_v2":    ElevenLabsSoundGeneration,
		"music_v2_5":                 ElevenLabsMusic,
		"music_v1":                   ElevenLabsMusic,
		"eleven_v4":                  ElevenLabsTextToSpeech,
		"eleven_v4_turbo":            ElevenLabsTextToSpeech,
		"eleven_v3_conversational":   ElevenLabsTextToSpeech,
		"eleven_flash_v2_5":          ElevenLabsTextToSpeech,
		"eleven_multilingual_v2":     ElevenLabsTextToSpeech,
		"eleven_turbo_v2_5":          ElevenLabsTextToSpeech,
		"scribe_v3":                  ElevenLabsSpeechToText,
		"scribe_v2_medical":          ElevenLabsSpeechToText,
		"scribe_v1":                  ElevenLabsSpeechToText,
		"scribe_v3_live":             ElevenLabsSpeechToTextLive,
		"scribe_v2_realtime":         ElevenLabsSpeechToTextLive,
		"eleven_voice_changer_v2":    ElevenLabsVoiceChanger,
		"eleven_multilingual_sts_v2": ElevenLabsVoiceChanger,
		"eleven_english_sts_v2":      ElevenLabsVoiceChanger,
		"eleven_ttv_v3":              ElevenLabsVoiceDesign,
		"eleven_multilingual_ttv_v2": ElevenLabsVoiceDesign,
		"eleven_realtime_v1_mini":    "",
		"eleven_realtime_v1_max":     "",
		"eleven_":                    "",
		"music_":                     "",
		"scribe_":                    "",
		"gpt-4o-mini-tts":            "",
	} {
		if got := InferElevenLabsOperation(model); got != want {
			t.Errorf("InferElevenLabsOperation(%q) = %q, want %q", model, got, want)
		}
	}
}
