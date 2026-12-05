package model

import (
	"encoding/json"
	"molr.ai/runtime/internal/core"
	"net/http"
)

// The same explicit header contract is used by inference and catalog discovery.
func SetProviderHeaders(h http.Header, protocol Protocol, secret core.Secret) {
	if protocol == AnthropicMessages {
		h.Set("anthropic-version", "2023-06-01")
		if !secret.Empty() {
			h.Set("x-api-key", secret.Reveal())
		}
	} else if !secret.Empty() {
		h.Set("Authorization", "Bearer "+secret.Reveal())
	}
}

// Compatible vendors may require reasoning_content on tool continuations without
// DeepSeek's requirement that every assistant message contain that field.
type reasoningChatAdapter struct{ splitThinking bool }

func (a reasoningChatAdapter) Encode(req Request, p Provider) ([]byte, error) {
	base, tools, err := chatInputs(req)
	if err != nil {
		return nil, err
	}
	base, err = mediaMessages(req, p, base)
	if err != nil {
		return nil, err
	}
	messages := make([]deepSeekMessage, 0, len(base))
	for _, msg := range chatMessageLayout(base) {
		item := deepSeekMessage{wireMessage: msg}
		if msg.sourceIndex >= 0 {
			item.ReasoningContent, err = portableReasoning(req.Inputs[msg.sourceIndex].ProviderState)
			if err != nil {
				return nil, err
			}
		}
		if p.Protocol == DeepSeekChat && len(tools) > 0 && msg.Role == Assistant && item.ReasoningContent == nil {
			// DeepSeek requires a string on every historical assistant turn with tools.
			// A turn without portable reasoning stays empty in the request projection.
			item.ReasoningContent = new(string)
		}
		messages = append(messages, item)
	}
	return json.Marshal(chatRequest[deepSeekMessage]{ReasoningSplit: a.splitThinking, Model: p.Model.Name, Messages: messages, Tools: tools, Stream: true, StreamOptions: &chatStreamOptions{IncludeUsage: true}, MaxTokens: req.MaxOutputTokens})
}

type googleExtraContent struct {
	Google struct {
		ThoughtSignature string `json:"thought_signature,omitempty"`
	} `json:"google"`
}
type geminiChatAdapter struct{}
type geminiMessage struct {
	wireMessage
	ExtraContent *googleExtraContent `json:"extra_content,omitempty"`
}

func (geminiChatAdapter) Encode(req Request, p Provider) ([]byte, error) {
	base, tools, err := chatInputs(req)
	if err != nil {
		return nil, err
	}
	base, err = mediaMessages(req, p, base)
	if err != nil {
		return nil, err
	}
	messages := make([]geminiMessage, 0, len(base))
	for _, msg := range chatMessageLayout(base) {
		item := geminiMessage{wireMessage: msg}
		if msg.sourceIndex >= 0 {
			in := req.Inputs[msg.sourceIndex]
			extra, signatures, err := geminiContinuation(in)
			if err != nil {
				return nil, err
			}
			item.ExtraContent = extra
			for i, signature := range signatures {
				item.Calls[i].ExtraContent = signature
			}
		}
		messages = append(messages, item)
	}
	return json.Marshal(chatRequest[geminiMessage]{Model: p.Model.Name, Messages: messages, Tools: tools, Stream: true, StreamOptions: &chatStreamOptions{IncludeUsage: true}, MaxCompletionTokens: req.MaxOutputTokens})
}
func (geminiChatAdapter) Decode(data []byte, p Provider) (completion, error) {
	result, raw, err := decodeChat(data)
	if err != nil {
		return result, err
	}
	var state geminiMessage
	if json.Unmarshal(raw, &state) != nil {
		return completion{}, core.NewError(core.Unavailable, "invalid Gemini continuation state")
	}
	result.State = privateState(raw, p)
	return result, nil
}

// Gemini specifies a migration marker for imported tool calls without a signature.
// Parallel calls attach the marker to the first call only.
const geminiImportedSignature = "skip_thought_signature_validator"

func geminiContinuation(in Input) (*googleExtraContent, []*googleExtraContent, error) {
	if in.ProviderState == nil || in.ProviderState.Source.Protocol != GeminiChat {
		if len(in.Calls) == 0 {
			return nil, nil, nil
		}
		var extra googleExtraContent
		extra.Google.ThoughtSignature = geminiImportedSignature
		return nil, []*googleExtraContent{&extra}, nil
	}
	var state geminiMessage
	if json.Unmarshal(in.ProviderState.Payload, &state) != nil {
		return nil, nil, core.Invalid("provider_state", "invalid Gemini continuation state")
	}
	signatures := make([]*googleExtraContent, len(in.Calls))
	for i, call := range in.Calls {
		for _, previous := range state.Calls {
			if previous.ID == call.ID && previous.Function.Name == call.Name && previous.Function.Arguments == string(call.Arguments) {
				signatures[i] = previous.ExtraContent
				break
			}
		}
	}
	return state.ExtraContent, signatures, nil
}

func continuationEstimate(in Input, protocol Protocol) (*string, error) {
	var payload any
	if protocol == AnthropicMessages {
		var blocks []anthropicBlock
		if json.Unmarshal(in.ProviderState.Payload, &blocks) != nil {
			return nil, core.Invalid("provider_state", "invalid Anthropic continuation state")
		}
		var thinking []anthropicBlock
		for _, block := range blocks {
			if block.Type == "thinking" || block.Type == "redacted_thinking" {
				thinking = append(thinking, block)
			}
		}
		if len(thinking) == 0 {
			return nil, nil
		}
		payload = thinking
	} else {
		extra, calls, err := geminiContinuation(in)
		if err != nil {
			return nil, err
		}
		var signatures []string
		if extra != nil {
			signatures = append(signatures, extra.Google.ThoughtSignature)
		}
		for _, signature := range calls {
			if signature != nil {
				signatures = append(signatures, signature.Google.ThoughtSignature)
			}
		}
		if len(signatures) == 0 {
			return nil, nil
		}
		payload = signatures
	}
	encoded, _ := json.Marshal(payload)
	text := string(encoded)
	return &text, nil
}
