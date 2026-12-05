package model

import (
	"encoding/json"
	"strings"

	"molr.ai/runtime/internal/core"
)

// portableReasoning extracts only text a backend actually returned. Signatures
// and encrypted blocks retain their native representation in the checkpoint.
func portableReasoning(state *ProviderState) (*string, error) {
	if state == nil {
		return nil, nil
	}
	var parts []string
	switch state.Source.Protocol {
	case AnthropicMessages:
		var blocks []anthropicBlock
		if json.Unmarshal(state.Payload, &blocks) != nil {
			return nil, core.Invalid("provider_state", "invalid Anthropic content blocks")
		}
		for _, block := range blocks {
			if block.Type == "thinking" && block.Thinking != nil {
				parts = append(parts, *block.Thinking)
			}
		}
	case OpenAIResponses:
		var items []struct {
			Type    string
			Summary []struct{ Type, Text string }
		}
		if json.Unmarshal(state.Payload, &items) != nil {
			return nil, core.Invalid("provider_state", "invalid Responses output")
		}
		for _, item := range items {
			if item.Type == "reasoning" {
				for _, summary := range item.Summary {
					if summary.Type == "summary_text" {
						parts = append(parts, summary.Text)
					}
				}
			}
		}
	case OpenRouterChat:
		var message struct {
			Reasoning *string
			Details   []struct{ Type, Text, Summary string } `json:"reasoning_details"`
		}
		if json.Unmarshal(state.Payload, &message) != nil {
			return nil, core.Invalid("provider_state", "invalid OpenRouter reasoning")
		}
		if message.Reasoning != nil && *message.Reasoning != "" {
			return message.Reasoning, nil
		}
		for _, detail := range message.Details {
			switch detail.Type {
			case "reasoning.text":
				parts = append(parts, detail.Text)
			case "reasoning.summary":
				parts = append(parts, detail.Summary)
			}
		}
		if len(parts) == 0 {
			return message.Reasoning, nil
		}
	default:
		var message struct {
			ReasoningContent json.RawMessage `json:"reasoning_content"`
			Reasoning        json.RawMessage `json:"reasoning"`
		}
		if json.Unmarshal(state.Payload, &message) != nil {
			return nil, core.Invalid("provider_state", "invalid chat message")
		}
		// Generic Chat Completions accepts arbitrary vendor extensions. Only
		// recognized string fields have meaning in a text-reasoning request.
		var text *string
		if len(message.ReasoningContent) > 0 {
			err := json.Unmarshal(message.ReasoningContent, &text)
			if err == nil && text != nil {
				return text, nil
			}
			switch state.Source.Protocol {
			case DeepSeekChat, ReasoningChat, MiniMaxChat:
				if err != nil {
					return nil, core.Invalid("provider_state", "invalid chat reasoning content")
				}
			}
		}
		if json.Unmarshal(message.Reasoning, &text) == nil {
			return text, nil
		}
	}
	if len(parts) == 0 {
		return nil, nil
	}
	text := strings.Join(parts, "\n")
	return &text, nil
}

// ReplayedReasoning returns the reasoning contribution of this input to a
// request using the target protocol, for context usage estimates.
func ReplayedReasoning(in Input, target Protocol) (*string, error) {
	if target == GeminiChat {
		return continuationEstimate(in, target)
	}
	state := in.ProviderState
	if state == nil {
		return nil, nil
	}
	var encoded any
	switch target {
	case OpenAIResponses:
		if state.Source.Protocol != target {
			return nil, nil
		}
		var items []json.RawMessage
		if json.Unmarshal(state.Payload, &items) != nil {
			return nil, core.Invalid("provider_state", "invalid Responses state")
		}
		var reasoning []json.RawMessage
		for _, raw := range items {
			var item struct{ Type string }
			if json.Unmarshal(raw, &item) != nil {
				return nil, core.Invalid("provider_state", "invalid Responses item")
			}
			if item.Type == "reasoning" {
				reasoning = append(reasoning, raw)
			}
		}
		if len(reasoning) == 0 {
			return nil, nil
		}
		encoded = reasoning
	case OpenRouterChat:
		replay, err := openRouterReplay(state)
		if err != nil || len(replay.Details) == 0 {
			return replay.Reasoning, err
		}
		encoded = replay.Details
	case AnthropicMessages:
		if state.Source.Protocol == target {
			return continuationEstimate(in, target)
		}
		return nil, nil
	case DeepSeekChat, ReasoningChat, MiniMaxChat:
		return portableReasoning(state)
	default:
		return nil, nil
	}
	data, err := json.Marshal(encoded)
	text := string(data)
	return &text, err
}
