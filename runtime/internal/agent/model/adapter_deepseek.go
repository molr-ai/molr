package model

import (
	"encoding/json"
	"molr.ai/runtime/internal/core"
)

// DeepSeek uses max_tokens and requires reasoning_content to be replayed on
// subsequent tool turns: https://api-docs.deepseek.com/guides/thinking_mode/
type deepSeekState struct {
	ReasoningContent *string `json:"reasoning_content,omitempty"`
}
type deepSeekMessage struct {
	wireMessage
	deepSeekState
}

func (reasoningChatAdapter) Decode(data []byte, provider Provider) (completion, error) {
	result, message, err := decodeChat(data)
	if err != nil {
		return result, err
	}
	var state deepSeekState
	if json.Unmarshal(message, &state) != nil {
		return completion{}, core.NewError(core.Unavailable, "invalid DeepSeek reasoning state")
	}
	result.State = privateState(message, provider)
	var usage struct {
		Usage struct {
			Hit  *int64 `json:"prompt_cache_hit_tokens"`
			Miss *int64 `json:"prompt_cache_miss_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &usage) != nil {
		return completion{}, core.NewError(core.Unavailable, "invalid DeepSeek usage")
	}
	if hit := usage.Usage.Hit; hit != nil {
		if *hit < 0 || *hit > result.Usage.InputTokens || (usage.Usage.Miss != nil && *usage.Usage.Miss != result.Usage.InputTokens-*hit) {
			return completion{}, core.NewError(core.Unavailable, "invalid cache usage")
		}
		result.Usage.CachedTokens = *hit
	}
	return result, nil
}
