package router

import (
	"strings"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/config"
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/elevenlabs"
	_ "github.com/pwagstro/simple_llm_proxy/internal/provider/openai"
)

func TestElevenLabsAliasesServeOneOperation(t *testing.T) {
	deployment := func(model, operation string) config.ModelConfig {
		return config.ModelConfig{ModelName: "voice", Operation: operation, LiteLLMParams: config.LiteLLMParams{
			Model: "elevenlabs/" + model, APIKey: "server-key",
		}}
	}
	for _, tc := range []struct {
		name   string
		models []config.ModelConfig
		ok     bool
	}{
		{"same inferred operation", []config.ModelConfig{deployment("eleven_v4", ""), deployment("eleven_flash_v2_5", "")}, true},
		{"explicit matches inferred", []config.ModelConfig{deployment("eleven_v4", ""), deployment("new_voice", config.ElevenLabsTextToSpeech)}, true},
		{"speech and transcription", []config.ModelConfig{deployment("eleven_v4", ""), deployment("scribe_v3", "")}, false},
		{"explicit override differs", []config.ModelConfig{deployment("eleven_v4", ""), deployment("eleven_v3", config.ElevenLabsVoiceDesign)}, false},
		{"other provider", []config.ModelConfig{deployment("eleven_v4", ""), {ModelName: "voice", LiteLLMParams: config.LiteLLMParams{Model: "openai/gpt-4o-mini-tts", APIKey: "k"}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.ModelList = tc.models
			r, err := New(cfg, nil)
			if tc.ok {
				if err != nil {
					t.Fatal(err)
				}
				r.Close()
				return
			}
			if err == nil || !strings.Contains(err.Error(), "cannot mix ElevenLabs audio operations or providers") {
				t.Fatalf("New() error = %v", err)
			}
		})
	}
}
