package accounting

import (
	"context"
	"encoding/json"

	"github.com/pwagstro/simple_llm_proxy/internal/model"
)

// ObserveGeminiUsage retains the native counters and maps thinking tokens into
// output and tool-use prompt tokens into input for the proxy's pricing model.
func ObserveGeminiUsage(ctx context.Context, raw json.RawMessage, interaction bool) {
	ref, ok := ctx.Value(attemptKey{}).(attemptRef)
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return
	}
	var counters map[string]json.RawMessage
	if json.Unmarshal(raw, &counters) != nil {
		return
	}
	in, out, total, cached, thought, tool := "promptTokenCount", "candidatesTokenCount", "totalTokenCount", "cachedContentTokenCount", "thoughtsTokenCount", "toolUsePromptTokenCount"
	if interaction {
		in, out, total, cached, thought, tool = "total_input_tokens", "total_output_tokens", "total_tokens", "total_cached_tokens", "total_thought_tokens", "total_tool_use_tokens"
	}
	usage := map[string]any{}
	sum := func(field, base, extra string) {
		if counters[base] == nil && counters[extra] == nil {
			return
		}
		var a, b int
		if counters[base] != nil && json.Unmarshal(counters[base], &a) != nil {
			return
		}
		if counters[extra] != nil && json.Unmarshal(counters[extra], &b) != nil {
			return
		}
		usage[field] = a + b
	}
	sum("prompt_tokens", in, tool)
	sum("completion_tokens", out, thought)
	if v := counters[total]; v != nil {
		usage["total_tokens"] = v
	}
	if v := counters[cached]; v != nil {
		usage["prompt_tokens_details"] = map[string]any{"cached_tokens": v}
	}
	if v := counters[thought]; v != nil {
		usage["completion_tokens_details"] = map[string]any{"reasoning_tokens": v}
	}
	data, _ := json.Marshal(usage)
	var u model.Usage
	if json.Unmarshal(data, &u) != nil {
		return
	}
	ref.c.mu.Lock()
	defer ref.c.mu.Unlock()
	a := &ref.c.record.Attempts[ref.index]
	mergeNative(a, raw)
	a.nativeCaptured = true
	observeUsage(a, &u)
}

// ObserveGeminiImageUsage separates image tokens from text and thinking.
// For IMAGE-only requests all candidate tokens are images when Google omits
// the modality breakdown. Thinking is separately reported in both cases.
func ObserveGeminiImageUsage(ctx context.Context, raw json.RawMessage, search bool) {
	ObserveGeminiUsage(ctx, raw, false)
	ref, ok := ctx.Value(attemptKey{}).(attemptRef)
	if !ok {
		return
	}
	var usage struct {
		Candidates *int64 `json:"candidatesTokenCount"`
		Details    []struct {
			Modality   string
			TokenCount int64
		} `json:"candidatesTokensDetails"`
	}
	if json.Unmarshal(raw, &usage) != nil || usage.Candidates == nil || *usage.Candidates < 0 {
		SkipEstimate(ctx, "missing Gemini image token counts")
		return
	}
	var images int64
	for _, detail := range usage.Details {
		if detail.Modality == "IMAGE" {
			if detail.TokenCount < 0 || detail.TokenCount > *usage.Candidates-images {
				SkipEstimate(ctx, "invalid Gemini image token counts")
				return
			}
			images += detail.TokenCount
		}
	}
	if len(usage.Details) == 0 && !search {
		images = *usage.Candidates
	}
	if search {
		SkipEstimate(ctx, "local pricing does not cover Google Search grounding")
	}
	if images == 0 {
		SkipEstimate(ctx, "missing Gemini image token breakdown")
		return
	}
	ref.c.mu.Lock()
	defer ref.c.mu.Unlock()
	a := &ref.c.record.Attempts[ref.index]
	a.Usage.OutputDetails.ImageTokens = ptr(images)
}
