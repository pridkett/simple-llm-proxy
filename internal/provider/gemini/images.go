package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

// GenerateImage uses the deployment's credentials and safety settings. Only
// inline image bytes are accepted, so no user-supplied URL is dereferenced.
func (p *Provider) GenerateImage(ctx context.Context, actual string, in provider.ImageRequest) (*http.Response, error) {
	actual = strings.TrimPrefix(actual, "models/")
	if actual == "" || actual == "." || actual == ".." || strings.ContainsAny(actual, "/\\%?#:") {
		return nil, model.ErrBadRequest("invalid configured Gemini model name")
	}
	parts := []geminiPart{{Text: in.Prompt}}
	for _, image := range in.Images {
		parts = append(parts, geminiPart{InlineData: &inlineImage{MIMEType: http.DetectContentType(image), Data: image}})
	}
	generation := &geminiGenerationConfig{ResponseModalities: []string{"IMAGE"}}
	// The original Flash Image accepts aspectRatio but has no resolution selector.
	if strings.HasPrefix(actual, "gemini-2.5-flash-image") {
		if in.ImageSize != "" && in.ImageSize != "1K" {
			return nil, model.ErrBadRequest("Gemini 2.5 Flash Image only supports 1K")
		}
		in.ImageSize = ""
	}
	if in.AspectRatio != "" || in.ImageSize != "" {
		generation.ImageConfig = &imageConfig{AspectRatio: in.AspectRatio, ImageSize: in.ImageSize}
	}
	payload := geminiRequest{
		Contents:         []geminiContent{{Role: "user", Parts: parts}},
		GenerationConfig: generation,
		SafetySettings:   p.safetySettings,
	}
	if in.GoogleSearch {
		generation.ResponseModalities = []string{"TEXT", "IMAGE"}
		payload.Tools = []geminiTool{{GoogleSearch: &struct{}{}}}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	path := "/models/" + url.PathEscape(actual) + ":generateContent"
	return p.ForwardGemini(ctx, http.MethodPost, path, nil, nil, bytes.NewReader(body))
}

type inlineImage struct {
	MIMEType string `json:"mimeType"`
	Data     []byte `json:"data"`
}

type imageConfig struct {
	AspectRatio string `json:"aspectRatio,omitempty"`
	ImageSize   string `json:"imageSize,omitempty"`
}
