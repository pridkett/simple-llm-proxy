package anthropic

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pwagstro/simple_llm_proxy/internal/model"
)

const (
	referenceBeta = "mid-conversation-tool-changes-2026-07-01"
	inlineBeta    = "inline-tools-2026-09-15"
)

// Only these beta tokens can be selected by an inbound Messages request.
func toolBeta(headers []string) string {
	selected := ""
	for _, header := range headers {
		for _, field := range strings.Split(header, ",") {
			switch strings.TrimSpace(field) {
			case inlineBeta:
				return inlineBeta
			case referenceBeta:
				selected = referenceBeta
			}
		}
	}
	return selected
}

func validClientTool(tool Tool) bool {
	var schema map[string]json.RawMessage
	return (tool.Type == "" || tool.Type == "custom") && strings.TrimSpace(tool.Name) != "" &&
		json.Unmarshal(tool.InputSchema, &schema) == nil && string(schema["type"]) == `"object"`
}

func (r *Request) toolHistory(names map[string]bool, headers []string) (*model.AnthropicToolHistory, error) {
	needed := false
	for _, tool := range r.Tools {
		needed = needed || (tool.DeferLoading != nil && *tool.DeferLoading)
	}
	beta := toolBeta(headers)
	for i, msg := range r.Messages {
		if msg.Role != "system" {
			continue
		}
		if i == 0 || beta == "" {
			return nil, fmt.Errorf("messages[%d]: mid-conversation system messages require a preceding turn and a supported anthropic-beta tool-change header", i)
		}
		var blocks []json.RawMessage
		if json.Unmarshal(msg.Content, &blocks) != nil || len(blocks) == 0 {
			return nil, fmt.Errorf("messages[%d]: expected a nonempty array of system blocks", i)
		}
		for j, raw := range blocks {
			if err := validateSystemBlock(raw, names, beta); err != nil {
				return nil, fmt.Errorf("messages[%d].content[%d]: %w", i, j, err)
			}
		}
		needed = true
	}
	if !needed {
		return nil, nil
	}
	return &model.AnthropicToolHistory{Beta: beta, System: r.System, Messages: r.Messages, Tools: r.Tools}, nil
}

func validateSystemBlock(raw json.RawMessage, names map[string]bool, beta string) error {
	var block struct {
		Type string  `json:"type"`
		Text *string `json:"text,omitempty"`
		Tool *struct {
			Type       string `json:"type"`
			Name       string `json:"name,omitempty"`
			Definition *Tool  `json:"definition,omitempty"`
		} `json:"tool,omitempty"`
		CacheControl json.RawMessage `json:"cache_control,omitempty"`
	}
	if err := strictDecode(raw, &block); err != nil {
		return err
	}
	if block.Type == "text" && block.Text != nil && block.Tool == nil {
		return nil
	}
	tool := block.Tool
	if tool == nil || block.Text != nil || (block.Type != "tool_removal" && block.Type != "tool_addition") {
		return fmt.Errorf("expected text, tool_removal, or tool_addition")
	}
	switch tool.Type {
	case "tool_reference":
		if tool.Definition == nil && names[tool.Name] {
			return nil
		}
		return fmt.Errorf("tool_reference requires the name of a previously defined tool")
	case "tool_definition":
		if beta != inlineBeta || block.Type != "tool_addition" || tool.Name != "" || tool.Definition == nil || !validClientTool(*tool.Definition) {
			return fmt.Errorf("inline definitions require tool_addition, a named client tool with object input_schema, and %s", inlineBeta)
		}
		names[tool.Definition.Name] = true
		return nil
	default:
		return fmt.Errorf("unsupported tool change target %q", tool.Type)
	}
}
