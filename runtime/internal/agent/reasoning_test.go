package agent

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"molr.ai/runtime/internal/agent/model"
	"molr.ai/runtime/internal/im/conversation"
	"molr.ai/runtime/tests/testkit"
)

func TestDeepSeekContinuesFromCheckpointAcrossModelSwitch(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	f, _ := makeLoopFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []map[string]any }
		testkit.RequireNoError(t, json.NewDecoder(r.Body).Decode(&req))
		want := []struct{ answer, reasoning string }{
			{"legacy answer", ""},
			{"previous model answer", "previous reasoning"},
		}
		var matched int
		for _, msg := range req.Messages {
			if msg["role"] == "assistant" && matched < len(want) {
				if msg["content"] != want[matched].answer || msg["reasoning_content"] != want[matched].reasoning {
					t.Errorf("incorrect checkpoint replay: %v", msg)
				}
				matched++
			}
		}
		if matched != len(want) {
			t.Errorf("lost saved responses: %d", matched)
		}
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r","choices":[{"message":{"role":"assistant","content":"done","reasoning_content":"new reasoning"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`))
	}), model.DeepSeekChat)
	ctx := testkit.Context(t)
	inputs := []model.Input{
		{Role: model.Assistant, Text: "legacy answer"},
		{Role: model.Assistant, Text: "previous model answer", ProviderState: &model.ProviderState{
			Source:  model.StateSource{Protocol: model.OpenAIChat, ModelID: "former", ResourceID: "old-provider"},
			Payload: json.RawMessage(`{"reasoning_content":"previous reasoning"}`),
		}},
	}
	data, err := json.Marshal(privateContext{Inputs: inputs})
	testkit.RequireNoError(t, err)
	checkpoint := Checkpoint{OwnerID: f.Owner.OwnerID, AssistantID: f.Turn.Event.AssistantID, ExecutionID: "previous", Sequence: 1, Context: data, LastEventID: "previous-event", SavedAt: time.Now()}
	testkit.RequireNoError(t, f.Checkpoints.Save(ctx, checkpoint, 0))
	_, err = f.Restart().Handle(ctx, f.Turn)
	testkit.RequireNoError(t, err)
	if requests.Load() == 0 {
		t.Fatal("restored context did not reach the target model")
	}
	saved, err := f.Checkpoints.Load(ctx, f.Owner.OwnerID, f.Turn.Event.AssistantID)
	testkit.RequireNoError(t, err)
	state, err := decodeState(saved)
	testkit.RequireNoError(t, err)
	if len(state.Inputs) < 2 || state.Inputs[0].ProviderState != nil || state.Inputs[1].ProviderState.Source != inputs[1].ProviderState.Source {
		t.Fatal("request projection changed stored history")
	}
}

func TestAgentPreservesReasoningAcrossToolsCacheAndRestart(t *testing.T) {
	// Keep this long fixture lifetime serial: its context has a fixed deadline.
	// Include an explicitly empty value: it must not turn into an absent field.
	reasoning := []string{"private reasoning\n读取消息", "", "private final reasoning", "reminder reasoning", "next event reasoning", "next reminder reasoning"}
	var requests atomic.Int64
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []map[string]any `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		step := int(requests.Add(1))
		index := 0
		for _, message := range request.Messages {
			if message["role"] != "assistant" {
				continue
			}
			value, present := message["reasoning_content"]
			if index >= len(reasoning) || !present || value != reasoning[index] {
				t.Errorf("request %d lost reasoning on assistant message %d: %#v", step, index, message)
				http.Error(w, "reasoning_content must be passed back", 400)
				return
			}
			index++
		}
		if index != step-1 {
			t.Errorf("request %d has %d prior assistant messages", step, index)
		}
		message := map[string]any{"role": "assistant", "content": "private completion", "reasoning_content": "next event reasoning"}
		finish := "stop"
		if step <= len(reasoning) {
			message["reasoning_content"] = reasoning[step-1]
		}
		if step <= 2 {
			message["content"] = nil
			message["tool_calls"] = []any{map[string]any{"id": []string{"read-1", "read-2"}[step-1], "type": "function", "function": map[string]any{"name": "conversation_read", "arguments": `{"conversation_id":"chat","limit":10}`}}}
			finish = "tool_calls"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "completion", "choices": []any{map[string]any{"message": message, "finish_reason": finish}}, "usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 3}})
	})
	f, db := makeLoopFixture(t, handler, model.DeepSeekChat)
	ctx := testkit.Context(t)
	out, err := f.Runtime.Handle(ctx, f.Turn)
	testkit.RequireNoError(t, err)
	if out.Status.State != Idle || requests.Load() != 4 {
		t.Fatalf("unexpected outcome: %+v calls=%d", out.Status, requests.Load())
	}
	// A new event after a restart must preserve every assistant message, including the final one.
	turn := f.Turn
	turn.Event.ID = "next-event"
	turn.Principal.ExecutionID = "next-run"
	_, err = f.Restart().Handle(ctx, turn)
	testkit.RequireNoError(t, err)
	if requests.Load() != 6 {
		t.Fatalf("requests=%d, want 6", requests.Load())
	}
	page, err := conversation.NewRepository(db).Messages(ctx, f.Owner.OwnerID, conversation.MessageQuery{ConversationID: "chat"})
	testkit.RequireNoError(t, err)
	if len(page.Items) != 1 || f.VisibleMessageCount() != 0 {
		t.Fatal("private reasoning leaked into the conversation")
	}
}
