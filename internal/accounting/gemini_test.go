package accounting

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/pwagstro/simple_llm_proxy/internal/costmap"
)

func TestGeminiImagePricing(t *testing.T) {
	const imageOnly = `{"promptTokenCount":10,"candidatesTokenCount":1120,"thoughtsTokenCount":5}`
	const standard = `{"input_cost_per_token":0.000002,"output_cost_per_token":0.000012`
	for _, tc := range []struct {
		name, usage, extraRate string
		search                 bool
		want                   string
	}{
		{"image only", imageOnly, `,"output_cost_per_image_token":0.00012`, false, "0.13448"},
		{"missing image rate", imageOnly, "", false, ""},
		{"search charges unknown", imageOnly, `,"output_cost_per_image_token":0.00012`, true, ""},
		{"inconsistent", `{"promptTokenCount":1,"candidatesTokenCount":1,"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":2}]}`, `,"output_cost_per_image_token":0.00012`, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var spec costmap.ModelSpec
			if err := json.Unmarshal([]byte(standard+tc.extraRate+"}"), &spec); err != nil {
				t.Fatal(err)
			}
			cm := costmap.New()
			cm.SetCustomSpec("banana", spec)
			c := New("request", nil)
			ctx := c.Begin(context.Background(), "gemini", "banana", "gemini-3-pro-image", "key", "", "", cm)
			ObserveGeminiImageUsage(ctx, json.RawMessage(tc.usage), tc.search)
			EndAttempt(ctx, nil)
			rec := c.Snapshot(true)
			if rec.Usage.OutputTokens == nil || tc.want == "" && rec.Cost.Amount != nil || tc.want != "" && (rec.Cost.Amount == nil || *rec.Cost.Amount != tc.want) {
				t.Fatalf("unexpected record %+v", rec)
			}
		})
	}
}
