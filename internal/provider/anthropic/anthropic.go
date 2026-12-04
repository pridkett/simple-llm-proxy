package anthropic

import (
	"bytes"
	"context"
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

const (
	defaultBaseURL   = "https://api.anthropic.com/v1"
	anthropicVersion = "2023-06-01"
	defaultMaxTokens = 4096
)

// Provider implements the Anthropic provider.
type Provider struct {
	apiKey        string
	baseURL       string
	client        *http.Client
	extraHeaders  map[string]string
	promptCaching bool
}

// New creates a new Anthropic provider.
func New(opts provider.ProviderOptions) provider.Provider {
	baseURL := defaultBaseURL
	if opts.APIBase != "" {
		baseURL = strings.TrimSuffix(opts.APIBase, "/")
	}
	return &Provider{
		apiKey:        opts.APIKey,
		baseURL:       baseURL,
		client:        &http.Client{},
		extraHeaders:  opts.ExtraHeaders,
		promptCaching: opts.AnthropicPromptCaching,
	}
}

func (p *Provider) Name() string {
	return "anthropic"
}

func (p *Provider) SupportsEmbeddings() bool {
	return false
}

// Anthropic request/response types

type anthropicRequest struct {
	anthropicParameters
	Messages []anthropicMessage `json:"messages"`
	System   string             `json:"system,omitempty"`
	Tools    []anthropicTool    `json:"tools,omitempty"`
}

type anthropicParameters struct {
	ToolChoice   map[string]any           `json:"tool_choice,omitempty"`
	OutputConfig map[string]any           `json:"output_config,omitempty"`
	Thinking     *model.AnthropicThinking `json:"thinking,omitempty"`
	Model        string                   `json:"model"`
	MaxTokens    int                      `json:"max_tokens"`
	Temperature  *float64                 `json:"temperature,omitempty"`
	TopP         *float64                 `json:"top_p,omitempty"`
	StopSeq      []string                 `json:"stop_sequences,omitempty"`
	Stream       bool                     `json:"stream,omitempty"`
	CacheControl *anthropicCacheControl   `json:"cache_control,omitempty"`
}

type anthropicCacheControl struct {
	Type string `json:"type"`
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // string or []anthropicContent
}

type anthropicContent struct {
	Type      string         `json:"type"`
	Text      string         `json:"text,omitempty"`
	ID        string         `json:"id,omitempty"`
	Name      string         `json:"name,omitempty"`
	Input     any            `json:"input,omitempty"`
	ToolUseID string         `json:"tool_use_id,omitempty"`
	Content   string         `json:"content,omitempty"`
	Source    map[string]any `json:"source,omitempty"`
}

type anthropicTool struct {
	Strict      *bool  `json:"strict,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputSchema any    `json:"input_schema"`
}

type anthropicResponse struct {
	ID           string             `json:"id"`
	Type         string             `json:"type"`
	Role         string             `json:"role"`
	Content      []anthropicContent `json:"content"`
	Model        string             `json:"model"`
	StopReason   string             `json:"stop_reason"`
	StopSequence string             `json:"stop_sequence,omitempty"`
	Usage        anthropicUsage     `json:"usage"`
}

type anthropicUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

type anthropicStreamEvent struct {
	Error        *model.ErrorDetail `json:"error,omitempty"`
	Type         string             `json:"type"`
	Index        int                `json:"index,omitempty"`
	Delta        *anthropicDelta    `json:"delta,omitempty"`
	ContentBlock *anthropicContent  `json:"content_block,omitempty"`
	Message      *anthropicResponse `json:"message,omitempty"`
	Usage        *anthropicUsage    `json:"usage,omitempty"`
}

type anthropicDelta struct {
	Type         string  `json:"type,omitempty"`
	Text         string  `json:"text,omitempty"`
	StopReason   string  `json:"stop_reason,omitempty"`
	StopSequence *string `json:"stop_sequence,omitempty"`
	PartialJSON  string  `json:"partial_json,omitempty"`
}

type anthropicError struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (p *Provider) messagesRequest(ctx context.Context, req *model.ChatCompletionRequest, stream bool) (*http.Request, error) {
	anthReq, err := p.translateRequest(req)
	if err != nil {
		return nil, err
	}

	anthReq.Stream = stream
	var payload any = anthReq
	if options := req.AnthropicOptions; options != nil && options.ToolHistory != nil {
		payload = struct {
			anthropicParameters
			*model.AnthropicToolHistory
		}{anthReq.anthropicParameters, options.ToolHistory}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshaling request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", p.baseURL+"/messages", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	for name, value := range p.extraHeaders {
		httpReq.Header.Set(name, value)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", p.apiKey)
	httpReq.Header.Set("anthropic-version", anthropicVersion)

	if options := req.AnthropicOptions; options != nil && options.ToolHistory != nil && options.ToolHistory.Beta != "" {
		beta := options.ToolHistory.Beta
		configured := httpReq.Header.Get("anthropic-beta")
		if configured != "" {
			beta = configured + "," + beta
		}
		httpReq.Header.Set("anthropic-beta", beta)
	}
	if stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	}
	return httpReq, nil
}

func (p *Provider) ChatCompletion(ctx context.Context, req *model.ChatCompletionRequest) (*model.ChatCompletionResponse, error) {
	httpReq, err := p.messagesRequest(ctx, req, false)
	if err != nil {
		return nil, err
	}
	resp, err := provider.Do(p.client, httpReq)
	if err != nil {
		return nil, fmt.Errorf("making request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	accounting.ObserveJSON(ctx, respBody)
	if err != nil {
		return nil, fmt.Errorf("reading response: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return nil, provider.NewHTTPError(p.Name(), resp.StatusCode, resp.Header, respBody)
	}

	var anthResp anthropicResponse
	if err := json.Unmarshal(respBody, &anthResp); err != nil {
		return nil, fmt.Errorf("unmarshaling response: %w", err)
	}

	return p.translateResponse(&anthResp, req.Model), nil
}

func (p *Provider) ChatCompletionStream(ctx context.Context, req *model.ChatCompletionRequest) (provider.Stream, error) {
	httpReq, err := p.messagesRequest(ctx, req, true)
	if err != nil {
		return nil, err
	}
	resp, err := provider.Do(p.client, httpReq)
	if err != nil {
		return nil, fmt.Errorf("making request: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(resp.Body)
		accounting.ObserveJSON(ctx, respBody)
		return nil, provider.NewHTTPError(p.Name(), resp.StatusCode, resp.Header, respBody)
	}

	chunks := make(chan *model.StreamChunk)
	errs := make(chan error, 1)

	go func() {
		defer close(chunks)
		defer resp.Body.Close()

		reader := provider.NewSSEReader(resp.Body)
		toolIndices := make(map[int]int)
		responseID := fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())

		var inputTokens int      // accumulated from message_start event
		var cacheReadTokens int  // accumulated from message_start event
		var cacheWriteTokens int // accumulated from message_start event

		for {
			_, data, err := reader.Next()
			if err != nil {
				if ctx.Err() != nil {
					errs <- ctx.Err()
				} else if err == io.EOF {
					errs <- io.ErrUnexpectedEOF
				} else {
					errs <- err
				}
				return
			}
			accounting.ObserveJSON(ctx, data)
			var event anthropicStreamEvent
			if err := json.Unmarshal(data, &event); err != nil {
				errs <- fmt.Errorf("anthropic stream: %w", err)
				return
			}
			if event.Type == "message_stop" {
				return
			}
			if event.Type == "error" {
				errs <- fmt.Errorf("anthropic stream error: %s", data)
				return
			}

			chunk := p.translateStreamEvent(&event, responseID, req.Model, &inputTokens, &cacheReadTokens, &cacheWriteTokens, toolIndices)
			if chunk != nil {
				select {
				case chunks <- chunk:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	return provider.NewStream(chunks, errs, func() { resp.Body.Close() }), nil
}

func (p *Provider) Embeddings(ctx context.Context, req *model.EmbeddingsRequest) (*model.EmbeddingsResponse, error) {
	return nil, fmt.Errorf("anthropic does not support embeddings")
}

func (p *Provider) translateRequest(req *model.ChatCompletionRequest) (*anthropicRequest, error) {
	anthReq := &anthropicRequest{anthropicParameters: anthropicParameters{
		Model:       req.Model,
		Temperature: req.Temperature,
		TopP:        req.TopP,
		StopSeq:     req.Stop,
	}}
	if p.promptCaching {
		anthReq.CacheControl = &anthropicCacheControl{Type: "ephemeral"}
	}

	// Handle max_tokens - Anthropic requires it
	if req.MaxTokens != nil {
		anthReq.MaxTokens = *req.MaxTokens
	} else if req.MaxCompletionTokens != nil {
		anthReq.MaxTokens = *req.MaxCompletionTokens
	} else {
		anthReq.MaxTokens = defaultMaxTokens
	}

	// Extract system message and convert messages
	hasTools := len(req.Tools) > 0
	for _, msg := range req.Messages {
		hasTools = hasTools || len(msg.ToolCalls) > 0 || msg.Role == "tool"
		if msg.Role == "system" {
			content := extractTextContent(msg.Content)
			if anthReq.System != "" {
				anthReq.System += "\n\n"
			}
			anthReq.System += content
		} else {
			anthMsg := anthropicMessage{
				Role:    mapRole(msg.Role),
				Content: convertContent(msg),
			}
			anthReq.Messages = append(anthReq.Messages, anthMsg)
		}
	}

	// Convert tools if present
	if len(req.Tools) > 0 {
		for _, tool := range req.Tools {
			if tool.Type == "function" {
				anthReq.Tools = append(anthReq.Tools, anthropicTool{
					Name:        tool.Function.Name,
					Description: tool.Function.Description,
					InputSchema: tool.Function.Parameters,
					Strict:      tool.Function.Strict,
				})
			}
		}
	}

	if len(anthReq.Tools) > 0 || (req.AnthropicOptions != nil && req.AnthropicOptions.ToolHistory != nil && req.ToolChoice != nil) {
		choice := map[string]any{"type": "auto"}
		switch v := req.ToolChoice.(type) {
		case string:
			switch v {
			case "auto", "none":
				choice["type"] = v
			case "required":
				choice["type"] = "any"
			default:
				return nil, model.ErrBadRequest("unsupported tool_choice")
			}
		case map[string]any:
			function, ok := v["function"].(map[string]any)
			name, _ := function["name"].(string)
			if !ok || name == "" {
				return nil, model.ErrBadRequest("tool_choice requires a function name")
			}
			choice["type"] = "tool"
			choice["name"] = name
		}
		if req.ParallelToolCalls != nil {
			choice["disable_parallel_tool_use"] = !*req.ParallelToolCalls
		}
		anthReq.ToolChoice = choice
	}
	if format := req.ResponseFormat; format != nil && format.Type != "text" {
		var schema struct {
			Schema json.RawMessage `json:"schema"`
		}
		if format.Type != "json_schema" || json.Unmarshal(format.JSONSchema, &schema) != nil || len(schema.Schema) == 0 || string(schema.Schema) == "null" {
			return nil, model.ErrBadRequest("Anthropic structured output requires response_format.json_schema.schema")
		}
		anthReq.OutputConfig = map[string]any{"format": map[string]any{"type": "json_schema", "schema": schema.Schema}}
	}

	if options := req.AnthropicOptions; options != nil {
		// Tool continuations need signed reasoning blocks, which the proxy cannot replay.
		if !hasTools && options.ToolHistory == nil {
			anthReq.Thinking = options.Thinking
		}
		if options.Effort != "" {
			if anthReq.OutputConfig == nil {
				anthReq.OutputConfig = map[string]any{}
			}
			anthReq.OutputConfig["effort"] = options.Effort
		}
	}

	return anthReq, nil
}

func (p *Provider) translateResponse(resp *anthropicResponse, requestModel string) *model.ChatCompletionResponse {
	var content string
	var toolCalls []model.ToolCall

	for _, c := range resp.Content {
		switch c.Type {
		case "text":
			content += c.Text
		case "tool_use":
			inputJSON, _ := json.Marshal(c.Input)
			toolCalls = append(toolCalls, model.ToolCall{
				ID:   c.ID,
				Type: "function",
				Function: model.FunctionCall{
					Name:      c.Name,
					Arguments: string(inputJSON),
				},
			})
		}
	}

	return &model.ChatCompletionResponse{
		ID:      resp.ID,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   requestModel,
		Choices: []model.Choice{
			{
				Index: 0,
				Message: &model.Message{
					Role:      "assistant",
					Content:   content,
					ToolCalls: toolCalls,
				},
				FinishReason: mapStopReason(resp.StopReason),
				StopSequence: optionalStopSequence(resp.StopReason, resp.StopSequence),
			},
		},
		Usage: &model.Usage{
			PromptTokens:     resp.Usage.InputTokens,
			CompletionTokens: resp.Usage.OutputTokens,
			TotalTokens:      resp.Usage.InputTokens + resp.Usage.OutputTokens,
			CacheReadTokens:  resp.Usage.CacheReadInputTokens,     // Anthropic cache read hits
			CacheWriteTokens: resp.Usage.CacheCreationInputTokens, // Anthropic cache writes
		},
	}
}

// translateStreamEvent converts an Anthropic SSE event to an OpenAI StreamChunk.
// inputTokens is a pointer to the accumulated input token count from message_start;
// cacheReadTokens and cacheWriteTokens are pointers to cache token counts from message_start.
// All three pointers are updated in-place when processing message_start and read when processing message_delta.
func (p *Provider) translateStreamEvent(event *anthropicStreamEvent, id, requestModel string, inputTokens *int, cacheReadTokens *int, cacheWriteTokens *int, toolIndices ...map[int]int) *model.StreamChunk {
	toolIndex := event.Index
	if len(toolIndices) > 0 {
		if event.Type == "content_block_start" && event.ContentBlock != nil && event.ContentBlock.Type == "tool_use" {
			toolIndices[0][event.Index] = len(toolIndices[0])
		}
		if n, ok := toolIndices[0][event.Index]; ok {
			toolIndex = n
		}
	}
	toolChunk := func(call model.ToolCall) *model.StreamChunk {
		call.Index = &toolIndex
		return &model.StreamChunk{ID: id, Object: "chat.completion.chunk", Created: time.Now().Unix(), Model: requestModel, Choices: []model.Choice{{Index: 0, Delta: &model.Delta{ToolCalls: []model.ToolCall{call}}}}}
	}
	switch event.Type {
	case "content_block_start":
		if block := event.ContentBlock; block != nil && block.Type == "tool_use" {
			return toolChunk(model.ToolCall{ID: block.ID, Type: "function", Function: model.FunctionCall{Name: block.Name}})
		}
	case "content_block_delta":
		if event.Delta != nil && event.Delta.Type == "input_json_delta" {
			return toolChunk(model.ToolCall{Function: model.FunctionCall{Arguments: event.Delta.PartialJSON}})
		}
		if event.Delta != nil && event.Delta.Text != "" {
			return &model.StreamChunk{
				ID:      id,
				Object:  "chat.completion.chunk",
				Created: time.Now().Unix(),
				Model:   requestModel,
				Choices: []model.Choice{
					{
						Index: 0,
						Delta: &model.Delta{
							Content: event.Delta.Text,
						},
					},
				},
			}
		}
	case "message_start":
		// Extract input token count and cache token counts for later use in message_delta.
		if event.Message != nil && inputTokens != nil {
			*inputTokens = event.Message.Usage.InputTokens
			if cacheReadTokens != nil {
				*cacheReadTokens = event.Message.Usage.CacheReadInputTokens
			}
			if cacheWriteTokens != nil {
				*cacheWriteTokens = event.Message.Usage.CacheCreationInputTokens
			}
		}
		return &model.StreamChunk{
			ID:      id,
			Object:  "chat.completion.chunk",
			Created: time.Now().Unix(),
			Model:   requestModel,
			Choices: []model.Choice{
				{
					Index: 0,
					Delta: &model.Delta{
						Role: "assistant",
					},
				},
			},
		}
	case "message_delta":
		if event.Delta != nil && event.Delta.StopReason != "" {
			outputTokens := 0
			if event.Usage != nil {
				outputTokens = event.Usage.OutputTokens
			}
			// Populate Usage when token counts are available.
			// input tokens and cache tokens were captured from the preceding message_start event.
			var usage *model.Usage
			in := 0
			if inputTokens != nil {
				in = *inputTokens
			}
			cr := 0
			if cacheReadTokens != nil {
				cr = *cacheReadTokens
			}
			cw := 0
			if cacheWriteTokens != nil {
				cw = *cacheWriteTokens
			}
			if outputTokens > 0 || in > 0 {
				usage = &model.Usage{
					PromptTokens:     in,
					CompletionTokens: outputTokens,
					TotalTokens:      in + outputTokens,
					CacheReadTokens:  cr, // from message_start event
					CacheWriteTokens: cw, // from message_start event
				}
			}
			return &model.StreamChunk{
				ID:      id,
				Object:  "chat.completion.chunk",
				Created: time.Now().Unix(),
				Model:   requestModel,
				Choices: []model.Choice{
					{
						Index:        0,
						Delta:        &model.Delta{},
						FinishReason: mapStopReason(event.Delta.StopReason),
						StopSequence: event.Delta.StopSequence,
					},
				},
				Usage: usage,
			}
		}
	}
	return nil
}

func extractTextContent(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var text string
		for _, part := range c {
			if m, ok := part.(map[string]any); ok {
				if t, ok := m["type"].(string); ok && t == "text" {
					if txt, ok := m["text"].(string); ok {
						text += txt
					}
				}
			}
		}
		return text
	}
	return ""
}

func convertContent(msg model.Message) any {
	// Handle tool results
	if msg.Role == "tool" && msg.ToolCallID != "" {
		return []anthropicContent{
			{
				Type:      "tool_result",
				ToolUseID: msg.ToolCallID,
				Content:   extractTextContent(msg.Content),
			},
		}
	}

	// Handle assistant messages with tool calls
	if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
		var content []anthropicContent
		text := extractTextContent(msg.Content)
		if text != "" {
			content = append(content, anthropicContent{
				Type: "text",
				Text: text,
			})
		}
		for _, tc := range msg.ToolCalls {
			var input any
			json.Unmarshal([]byte(tc.Function.Arguments), &input)
			content = append(content, anthropicContent{
				Type:  "tool_use",
				ID:    tc.ID,
				Name:  tc.Function.Name,
				Input: input,
			})
		}
		return content
	}

	// Preserve multimodal user content for both inbound API formats.
	if data, err := json.Marshal(msg.Content); err == nil {
		var parts []model.ContentPart
		if json.Unmarshal(data, &parts) == nil && len(parts) > 0 {
			content := make([]anthropicContent, 0, len(parts))
			for _, part := range parts {
				switch part.Type {
				case "text":
					content = append(content, anthropicContent{Type: "text", Text: part.Text})
				case "image_url":
					if part.ImageURL == nil {
						continue
					}
					source := map[string]any{"type": "url", "url": part.ImageURL.URL}
					if strings.HasPrefix(part.ImageURL.URL, "data:") {
						prefix, data, ok := strings.Cut(strings.TrimPrefix(part.ImageURL.URL, "data:"), ";base64,")
						if ok {
							source = map[string]any{"type": "base64", "media_type": prefix, "data": data}
						}
					}
					content = append(content, anthropicContent{Type: "image", Source: source})
				}
			}
			return content
		}
	}
	// Simple text content
	return extractTextContent(msg.Content)
}

func mapRole(role string) string {
	switch role {
	case "tool":
		return "user"
	default:
		return role
	}
}

func optionalStopSequence(reason, sequence string) *string {
	if reason != "stop_sequence" {
		return nil
	}
	return &sequence
}

func mapStopReason(reason string) string {
	switch reason {
	case "end_turn":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	default:
		return reason
	}
}

func init() {
	provider.Register("anthropic", func(opts provider.ProviderOptions) provider.Provider {
		return New(opts)
	})
}
