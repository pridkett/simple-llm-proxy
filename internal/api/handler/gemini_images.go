package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/provider"
)

func (h Media) openAIToGeminiImages(w http.ResponseWriter, req *http.Request, path string, input mediaBody) {
	in, err := geminiImageRequest(input, path == "/images/edits")
	if err != nil {
		model.WriteError(w, model.ErrBadRequest(err.Error()))
		return
	}
	// Reserve Nano Banana Pro's image tokens for TPM admission. Actual
	// Gemini usage reconciles this estimate when the request completes.
	outputTokens := 1120
	if in.ImageSize == "4K" {
		outputTokens = 2000
	}
	route := mediaRoute{
		providerName:        "gemini",
		operation:           "gemini.images",
		stopOnUpstreamError: true,
		estimatedTokens:     len(in.Prompt) + len(in.Images)*560 + outputTokens,
		eligible: func(d *provider.Deployment) bool {
			_, ok := d.Provider.(provider.ImageGenerationProvider)
			return ok && d.ModelName == input.model && d.Decision == nil
		},
	}
	var response *http.Response
	h.route(w, req, input.model, input.sessionID, route, func(ctx context.Context, d *provider.Deployment) error {
		response, err = d.Provider.(provider.ImageGenerationProvider).GenerateImage(ctx, d.ActualModel, in)
		if err != nil {
			// Preserve status and retry delay, but return an OpenAI error envelope.
			pe := model.ErrProviderError("gemini", err)
			pe.RawBody = nil
			return pe
		}
		return nil
	}, func(ctx context.Context, _ string) (int, bool, error) {
		return deliverGeminiImage(ctx, w, response, in.GoogleSearch)
	})
}

type geminiImageResponse struct {
	Usage          json.RawMessage `json:"usageMetadata"`
	PromptFeedback struct{ BlockReason string }
	Candidates     []struct {
		FinishReason      string
		GroundingMetadata json.RawMessage
		Content           struct {
			Parts []struct {
				Thought    bool
				InlineData *struct {
					MimeType string
					Data     string
				}
			}
		}
	}
}

func deliverGeminiImage(ctx context.Context, w http.ResponseWriter, resp *http.Response, search bool) (int, bool, error) {
	defer resp.Body.Close()
	w.Header().Set("Cache-Control", "no-store")
	fail := func(pe *model.ProxyError) (int, bool, error) {
		model.WriteError(w, pe)
		return pe.StatusCode, false, pe
	}
	const limit = 64 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var result geminiImageResponse
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil {
		return fail(model.ErrProviderError("gemini", fmt.Errorf("invalid or oversized image response")))
	}
	accounting.ObserveGeminiImageUsage(ctx, result.Usage, search)
	blocked := &model.ProxyError{StatusCode: 400, Type: "invalid_request_error", Code: "content_policy_violation", Message: "Gemini blocked the image request"}
	if result.PromptFeedback.BlockReason != "" {
		return fail(blocked)
	}
	for _, candidate := range result.Candidates {
		switch candidate.FinishReason {
		case "SAFETY", "IMAGE_SAFETY", "BLOCKLIST", "PROHIBITED_CONTENT", "IMAGE_PROHIBITED_CONTENT", "RECITATION", "IMAGE_RECITATION":
			return fail(blocked)
		case "", "STOP":
		default:
			continue
		}
		for _, part := range candidate.Content.Parts {
			image := part.InlineData
			if part.Thought || image == nil || !strings.HasPrefix(image.MimeType, "image/") {
				continue
			}
			n, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(image.Data)))
			if err != nil || n == 0 {
				return fail(model.ErrProviderError("gemini", fmt.Errorf("invalid image data")))
			}
			out := map[string]any{
				"created":       time.Now().Unix(),
				"data":          []map[string]string{{"b64_json": image.Data}},
				"output_format": strings.TrimPrefix(image.MimeType, "image/"),
			}
			if search && len(candidate.GroundingMetadata) > 0 {
				out["grounding_metadata"] = candidate.GroundingMetadata
			}
			record := accounting.FromContext(ctx).Snapshot(false)
			if u := record.Usage; u.InputTokens != nil && u.OutputTokens != nil {
				out["usage"] = map[string]any{"input_tokens": u.InputTokens, "output_tokens": u.OutputTokens, "total_tokens": u.TotalTokens, "output_tokens_details": u.OutputDetails}
			}
			if record.Cost.Amount != nil {
				w.Header().Set(accounting.ResponseCostHeader, *record.Cost.Amount)
			}
			w.Header().Set("Content-Type", "application/json")
			err = json.NewEncoder(w).Encode(out)
			return http.StatusOK, false, err
		}
	}
	return fail(model.ErrProviderError("gemini", fmt.Errorf("no final image in Gemini response")))
}
