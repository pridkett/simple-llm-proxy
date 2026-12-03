package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/pwagstro/simple_llm_proxy/internal/accounting"
	"github.com/pwagstro/simple_llm_proxy/internal/model"
	"github.com/pwagstro/simple_llm_proxy/internal/storage"
)

type interactionMetadata struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Usage  json.RawMessage `json:"usage"`
}

func (c *geminiCall) deliver(ctx context.Context, w http.ResponseWriter, resp *http.Response) (int, bool, error) {
	defer resp.Body.Close()
	for _, k := range []string{"Content-Type", "Api-Revision", "X-Goog-Request-ID"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	fail := func(err error) (int, bool, error) {
		pe := model.ErrInternal("could not process Gemini response")
		model.WriteGeminiError(w, pe)
		return pe.StatusCode, false, err
	}
	if c.operation == "deleteInteraction" {
		if err := c.db.DeleteGeminiInteraction(ctx, c.owner, c.id); err != nil {
			return fail(err)
		}
	}
	observeModel := func(data []byte) error {
		var chunk struct {
			Usage json.RawMessage `json:"usageMetadata"`
		}
		if json.Unmarshal(data, &chunk) == nil {
			accounting.ObserveGeminiUsage(ctx, chunk.Usage, false)
		}
		return nil
	}
	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	callAccountingFromContext(ctx).prepareResponseCost(contentType == "text/event-stream" || c.operation == "streamGenerateContent")
	if contentType == "text/event-stream" {
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(resp.StatusCode)
		_ = http.NewResponseController(w).Flush()
		observe := observeModel
		if c.isInteraction() {
			observe = func(data []byte) error {
				var event struct {
					Interaction *interactionMetadata `json:"interaction"`
				}
				if json.Unmarshal(data, &event) == nil && event.Interaction != nil {
					return c.observeInteraction(ctx, *event.Interaction)
				}
				return nil
			}
		}
		return resp.StatusCode, true, copyMediaEvents(mediaFlushWriter{w}, resp.Body, observe)
	}
	if c.operation == "streamGenerateContent" {
		// Without alt=sse Google streams a JSON array. Tee the original bytes
		// while decoding one element at a time for cumulative usage.
		w.WriteHeader(resp.StatusCode)
		reader := io.TeeReader(resp.Body, mediaFlushWriter{w})
		decoder := json.NewDecoder(reader)
		_, err := decoder.Token()
		for err == nil && decoder.More() {
			var chunk json.RawMessage
			if err = decoder.Decode(&chunk); err == nil {
				observeModel(chunk)
			}
		}
		if err == nil {
			_, err = decoder.Token()
		}
		if err == nil {
			_, err = io.Copy(io.Discard, reader)
		}
		return resp.StatusCode, true, err
	}
	if c.isInteraction() && c.operation != "deleteInteraction" || c.operation == "getModel" {
		const limit = 256 << 20
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || len(body) > limit {
			return fail(fmt.Errorf("failed to read Gemini response within size limit"))
		}
		if c.operation == "getModel" {
			var info map[string]json.RawMessage
			if json.Unmarshal(body, &info) != nil || info == nil {
				return fail(fmt.Errorf("invalid model metadata"))
			}
			info["name"], _ = json.Marshal("models/" + c.alias)
			body, _ = json.Marshal(info)
		} else if len(body) > 0 {
			var i interactionMetadata
			if err := json.Unmarshal(body, &i); err != nil {
				return fail(err)
			}
			if err := c.observeInteraction(ctx, i); err != nil {
				return fail(err)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, err = w.Write(body)
		return resp.StatusCode, false, err
	}
	w.WriteHeader(resp.StatusCode)
	err := copyMediaJSON(w, resp.Body, observeModel)
	return resp.StatusCode, false, err
}

func (c *geminiCall) observeInteraction(ctx context.Context, i interactionMetadata) error {
	if c.operation == "createInteraction" && c.store && c.id == "" && i.ID != "" {
		if !geminiResourceID(i.ID) {
			return fmt.Errorf("invalid upstream interaction ID")
		}
		if err := c.db.SaveGeminiInteraction(ctx, storage.GeminiInteraction{ID: i.ID, Owner: c.owner, Alias: c.alias, Model: c.deployment.ActualModel, Credential: geminiCredential(c.deployment)}); err != nil {
			return err
		}
		c.id = i.ID
	}
	if len(i.Usage) == 0 || string(i.Usage) == "null" {
		return nil
	}
	switch i.Status {
	case "queued", "in_progress":
		return nil
	}
	if c.store {
		ok, err := c.db.ClaimGeminiUsage(ctx, c.owner, c.id)
		if err != nil || !ok {
			return err
		}
	}
	accounting.ObserveGeminiUsage(ctx, i.Usage, true)
	return nil
}
