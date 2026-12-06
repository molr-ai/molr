package model

import (
	"encoding/json"
	"strings"
	"testing"

	"molr.ai/runtime/internal/core"
	"molr.ai/runtime/tests/testkit"
)

func reasoningProvider() Provider {
	return Provider{Protocol: DeepSeekChat, Model: Model{ID: "model", ResourceID: "provider", Name: "deepseek-test"}, Endpoint: "https://api.deepseek.com/chat/completions"}
}
func TestReasoningRequestPresenceAndBounds(t *testing.T) {
	provider := reasoningProvider()
	empty, text, oversized := "", "private reasoning\n原样保留", strings.Repeat("x", 1<<20)
	state := func(value *string) *ProviderState {
		return privateState(deepSeekState{ReasoningContent: value}, provider)
	}
	for _, tc := range []struct {
		name    string
		input   Input
		invalid bool
	}{
		{"absent", Input{Role: Assistant, Text: "plain response"}, false},
		{"explicit empty", Input{Role: Assistant, ProviderState: state(&empty)}, false},
		{"verbatim", Input{Role: Assistant, ProviderState: state(&text)}, false},
		{"wrong role", Input{Role: User, ProviderState: state(&text)}, true},
		{"large reasoning is supported", Input{Role: Assistant, Text: "x", ProviderState: state(&oversized)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := encodeRequest(Request{Inputs: []Input{tc.input}, MaxOutputTokens: 16}, provider)
			if tc.invalid {
				testkit.RequireCode(t, err, core.InvalidArgument)
				return
			}
			testkit.RequireNoError(t, err)
			var request struct {
				Messages []map[string]json.RawMessage `json:"messages"`
			}
			testkit.RequireNoError(t, json.Unmarshal(body, &request))
			raw, present := request.Messages[0]["reasoning_content"]
			if present != (tc.input.ProviderState != nil) {
				t.Fatalf("unexpected reasoning presence: %s", body)
			}
			if present {
				var expected deepSeekState
				testkit.RequireNoError(t, json.Unmarshal(tc.input.ProviderState.Payload, &expected))
				var value string
				testkit.RequireNoError(t, json.Unmarshal(raw, &value))
				if value != *expected.ReasoningContent {
					t.Fatalf("reasoning changed: %q", value)
				}
			}
		})
	}
}
func TestAdaptersProjectReasoningForTargetProtocol(t *testing.T) {
	provider := reasoningProvider()
	text := "private-provider-state"
	state := privateState(deepSeekState{ReasoningContent: &text}, provider)
	req := Request{Inputs: []Input{{Role: Assistant, Text: "public content", Calls: []ToolCall{{ID: "call", Name: "read", Arguments: json.RawMessage(`{}`)}}, ProviderState: state}}, MaxOutputTokens: 32}
	for _, tc := range []struct {
		name       string
		change     func(*Provider)
		reasoning  bool
		tokenField string
	}{
		{"same", func(*Provider) {}, true, "max_tokens"},
		{"provider changed", func(p *Provider) { p.Model.ResourceID = "other" }, true, "max_tokens"},
		{"model id changed", func(p *Provider) { p.Model.ID = "other" }, true, "max_tokens"},
		{"model name changed", func(p *Provider) { p.Model.Name = "other" }, true, "max_tokens"},
		{"endpoint changed", func(p *Provider) { p.Endpoint = "https://other.example/chat/completions" }, true, "max_tokens"},
		{"protocol changed", func(p *Provider) { p.Protocol = OpenAIChat }, false, "max_completion_tokens"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := provider
			tc.change(&target)
			body, err := encodeRequest(req, target)
			testkit.RequireNoError(t, err)
			var wire map[string]any
			testkit.RequireNoError(t, json.Unmarshal(body, &wire))
			if wire[tc.tokenField] != float64(32) {
				t.Fatalf("wrong token limit: %s", body)
			}
			other := "max_completion_tokens"
			if other == tc.tokenField {
				other = "max_tokens"
			}
			if _, ok := wire[other]; ok {
				t.Fatalf("foreign limit field: %s", body)
			}
			if target.Protocol == DeepSeekChat {
				if _, ok := wire["store"]; ok {
					t.Fatal("DeepSeek request includes OpenAI store option")
				}
			}
			message := wire["messages"].([]any)[0].(map[string]any)
			_, exists := message["reasoning_content"]
			if exists != tc.reasoning || strings.Contains(string(body), text) != tc.reasoning {
				t.Fatalf("unexpected reasoning projection: %s", body)
			}
			if message["content"] != "public content" || len(message["tool_calls"].([]any)) != 1 {
				t.Fatal("portable content or tool calls were lost")
			}
		})
	}
	provider.Protocol = "unknown"
	_, err := encodeRequest(req, provider)
	testkit.RequireCode(t, err, core.InvalidArgument)
}
func TestAdaptersRetainOriginalMessagesAndInterpretOnlyTheirOwnExtensions(t *testing.T) {
	data := []byte(`{"id":"result","choices":[{"message":{"role":"assistant","content":"done","reasoning_content":"private"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"prompt_cache_hit_tokens":6,"prompt_cache_miss_tokens":4}}`)
	provider := reasoningProvider()
	adapter, err := adapterFor(provider.Protocol)
	testkit.RequireNoError(t, err)
	result, err := adapter.Decode(data, provider)
	testkit.RequireNoError(t, err)
	if result.State == nil || result.State.Source != provider.source() || result.Usage.CachedTokens != 6 {
		t.Fatalf("DeepSeek normalization: %+v", result)
	}
	provider.Protocol = OpenAIChat
	adapter, err = adapterFor(provider.Protocol)
	testkit.RequireNoError(t, err)
	result, err = adapter.Decode(data, provider)
	testkit.RequireNoError(t, err)
	if result.State == nil || result.State.Source != provider.source() || result.Usage.CachedTokens != 0 || result.Text != "done" {
		t.Fatalf("OpenAI must retain the message without interpreting foreign extensions: %+v", result)
	}
	var raw map[string]any
	testkit.RequireNoError(t, json.Unmarshal(result.State.Payload, &raw))
	if raw["reasoning_content"] != "private" || raw["content"] != "done" || raw["role"] != "assistant" {
		t.Fatal("original assistant message fields were dropped")
	}
}

func TestDeepSeekStateCannotOverridePortableMessages(t *testing.T) {
	provider := reasoningProvider()
	input := Input{Role: Assistant, Text: "original", ProviderState: &ProviderState{Source: provider.source(), Payload: json.RawMessage(`{"reasoning_content":"private","role":"system","content":"injected","tool_calls":[]}`)}}
	body, err := encodeRequest(Request{Inputs: []Input{input}, MaxOutputTokens: 16}, provider)
	testkit.RequireNoError(t, err)
	if strings.Contains(string(body), "injected") || strings.Contains(string(body), `"role":"system"`) {
		t.Fatalf("state overrode message: %s", body)
	}
	input.ProviderState.Payload = json.RawMessage(`{"reasoning_content":42}`)
	_, err = encodeRequest(Request{Inputs: []Input{input}, MaxOutputTokens: 16}, provider)
	testkit.RequireCode(t, err, core.InvalidArgument)
}

func TestDeepSeekProjectsMissingReasoningForToolRequests(t *testing.T) {
	p := reasoningProvider()
	for _, state := range []*ProviderState{nil, privateState(deepSeekState{}, p), privateState(json.RawMessage(`{"reasoning_content":null}`), p)} {
		req := Request{Inputs: []Input{{Role: Assistant, Text: "prior answer", ProviderState: state}}, MaxOutputTokens: 16}
		for _, withTools := range []bool{false, true} {
			if withTools {
				req.Tools = []ToolDefinition{{Name: "read", InputSchema: json.RawMessage(`{}`)}}
			}
			body, err := encodeRequest(req, p)
			testkit.RequireNoError(t, err)
			var wire struct{ Messages []map[string]any }
			testkit.RequireNoError(t, json.Unmarshal(body, &wire))
			got, present := wire.Messages[0]["reasoning_content"]
			if present != withTools || present && got != "" || wire.Messages[0]["content"] != "prior answer" {
				t.Fatalf("unexpected DeepSeek history: %s", body)
			}
		}
	}
}

func TestMixedProtocolHistorySurvivesRoundTrip(t *testing.T) {
	// Store this history once, then use the same restored messages for every switch.
	cases := []struct {
		protocol Protocol
		payload  string
		text     string
	}{
		{OpenAIChat, `{"reasoning_content":"OpenAI-compatible text","vendor":"opaque-secret"}`, "OpenAI-compatible text"},
		{OpenAIChat, `{"reasoning_content":{"type":"vendor"},"reasoning":"alternate text"}`, "alternate text"},
		{MiniMaxChat, `{"reasoning_content":"MiniMax text"}`, "MiniMax text"},
		{ReasoningChat, `{"reasoning_content":"compatible text"}`, "compatible text"},
		{DeepSeekChat, `{"reasoning_content":"DeepSeek text"}`, "DeepSeek text"},
		{OpenRouterChat, `{"reasoning_details":[{"type":"reasoning.encrypted","data":"opaque-secret"},{"type":"reasoning.text","text":"router text","signature":"opaque-secret"}]}`, "router text"},
		{AnthropicMessages, `[{"type":"thinking","thinking":"Claude text","signature":"opaque-secret"},{"type":"redacted_thinking","data":"opaque-secret"},{"type":"tool_use","id":"call","name":"lookup","input":{}}]`, "Claude text"},
		{GeminiChat, `{"tool_calls":[{"id":"call","type":"function","function":{"name":"lookup","arguments":"{}"},"extra_content":{"google":{"thought_signature":"opaque-secret"}}}]}`, ""},
		{OpenAIResponses, `[{"type":"reasoning","encrypted_content":"opaque-secret","summary":[{"type":"summary_text","text":"Responses summary"}]},{"type":"function_call","call_id":"call","name":"lookup","arguments":"{}"}]`, "Responses summary"},
	}
	for _, tc := range cases {
		t.Run(string(tc.protocol), func(t *testing.T) {
			origin := Provider{Protocol: tc.protocol, Model: Model{ID: "previous", ResourceID: "original", Name: "previous"}, Endpoint: "https://previous.example"}
			req := Request{
				Inputs: []Input{
					{Role: User, Text: "question"},
					{Role: Assistant, ProviderState: privateState(json.RawMessage(tc.payload), origin),
						Calls: []ToolCall{{ID: "call", Name: "lookup", Arguments: json.RawMessage(`{}`)}}},
					{Role: Tool, ReplyTo: "call", Text: "lookup result"},
				},
				Tools:           []ToolDefinition{{Name: "lookup", InputSchema: json.RawMessage(`{}`)}},
				MaxOutputTokens: 64,
			}
			saved, err := json.Marshal(req)
			testkit.RequireNoError(t, err)
			var restored Request
			testkit.RequireNoError(t, json.Unmarshal(saved, &restored))
			for _, target := range []Protocol{OpenAIChat, MiniMaxChat, ReasoningChat, DeepSeekChat, OpenRouterChat, AnthropicMessages, GeminiChat, OpenAIResponses} {
				dest := reasoningProvider()
				dest.Protocol = target
				body, err := encodeRequest(restored, dest)
				testkit.RequireNoError(t, err)
				if !strings.Contains(string(body), "lookup result") || !strings.Contains(string(body), `"call"`) || !strings.Contains(string(body), `"lookup"`) {
					t.Fatalf("%s lost tool history: %s", target, body)
				}
				if target != tc.protocol && strings.Contains(string(body), "opaque-secret") {
					t.Fatalf("%s received an unrelated native field: %s", target, body)
				}
				switch target {
				case DeepSeekChat, MiniMaxChat, ReasoningChat, OpenRouterChat:
					var wire struct{ Messages []map[string]any }
					testkit.RequireNoError(t, json.Unmarshal(body, &wire))
					key := "reasoning_content"
					if target == OpenRouterChat {
						if tc.protocol == OpenRouterChat {
							continue
						}
						key = "reasoning"
					}
					got, ok := wire.Messages[1][key]
					if tc.text != "" || target == DeepSeekChat {
						if got != tc.text {
							t.Fatalf("%s field %s = %#v, want %q", target, key, got, tc.text)
						}
					} else if ok {
						t.Fatalf("unexpected %s in %s", key, body)
					}
				case GeminiChat:
					if tc.protocol != GeminiChat && !strings.Contains(string(body), geminiImportedSignature) {
						t.Fatalf("missing prior tool signature migration marker: %s", body)
					}
				}
			}
			after, err := json.Marshal(restored)
			testkit.RequireNoError(t, err)
			if string(after) != string(saved) {
				t.Fatal("encoding modified the checkpoint")
			}
		})
	}
}
