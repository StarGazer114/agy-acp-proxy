package session

import (
	"encoding/json"
	"testing"

	"agy_acp/internal/openai"
)

func TestSplitAndFingerprintNormalization(t *testing.T) {
	req1 := &openai.ChatCompletionRequest{
		Model: "gemini-4-neon-high",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(`"You are helpful."`)},
			{Role: "user", Content: json.RawMessage(`"Hello"`)},
			{
				Role:             "assistant",
				Content:          json.RawMessage(`"Hi there!"`),
				ReasoningContent: "secret internal thought",
			},
			{Role: "user", Content: json.RawMessage(`"Next question"`)},
		},
	}

	req2 := &openai.ChatCompletionRequest{
		Model: "gemini-4-neon-high",
		Messages: []openai.ChatMessage{
			{Role: "developer", Content: json.RawMessage(`[{"type":"text","text":"You are helpful."}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"Hello"}]`)},
			{
				Role:    "assistant",
				Content: json.RawMessage(`"<think>some thought</think>\n\n  Hi there!  "`),
			},
			{Role: "user", Content: json.RawMessage(`"Next question"`)},
		},
	}

	fp1, err := SplitAndFingerprint("gateway", "/tmp/gw", req1)
	if err != nil {
		t.Fatalf("fp1 error: %v", err)
	}
	fp2, err := SplitAndFingerprint("gateway", "/tmp/gw", req2)
	if err != nil {
		t.Fatalf("fp2 error: %v", err)
	}

	if fp1.SystemHash != fp2.SystemHash {
		t.Fatalf("expected identical SystemHash, got %s vs %s", fp1.SystemHash, fp2.SystemHash)
	}
	if len(fp1.Hashes) != 3 || len(fp2.Hashes) != 3 {
		t.Fatalf("expected 3 conv hashes, got %d and %d", len(fp1.Hashes), len(fp2.Hashes))
	}
	for i := range fp1.Hashes {
		if fp1.Hashes[i] != fp2.Hashes[i] {
			t.Fatalf("hash mismatch at index %d: %s != %s", i, fp1.Hashes[i], fp2.Hashes[i])
		}
	}
}

func TestCommittedAssistantHashMatchesClientHistory(t *testing.T) {
	turn1Req := &openai.ChatCompletionRequest{
		Model: "gemini-4-hydrogen-low",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(`"Remember code 42"`)},
		},
		Tools: []openai.Tool{{
			Type: "function",
			Function: openai.ToolFunction{
				Name:       "get_weather",
				Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`),
			},
		}},
		ToolChoice: json.RawMessage(`"required"`),
	}

	fp1, err := SplitAndFingerprint("gateway", "/tmp/gw", turn1Req)
	if err != nil {
		t.Fatalf("fp1 error: %v", err)
	}

	toolCalls := []openai.ToolCall{{
		ID:   "call_abc_1",
		Type: "function",
		Function: openai.FunctionCall{
			Name:      "get_weather",
			Arguments: `{"city":"Beijing"}`,
		},
	}}

	committedHead := ChainHash(fp1.Hashes[0], AssistantMessageDigest("", toolCalls))

	turn2Req := &openai.ChatCompletionRequest{
		Model: "gemini-4-hydrogen-low",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(`"Remember code 42"`)},
			{
				Role:             "assistant",
				Content:          json.RawMessage(`null`),
				ReasoningContent: "need weather",
				ToolCalls: []openai.ToolCall{{
					ID:   "call_abc_1",
					Type: "function",
					Function: openai.FunctionCall{
						Name:      "get_weather",
						Arguments: `{"city": "Beijing"}`,
					},
				}},
			},
			{
				Role:       "tool",
				ToolCallID: "call_abc_1",
				Content:    json.RawMessage(`"25C sunny"`),
			},
		},
		Tools:      turn1Req.Tools,
		ToolChoice: json.RawMessage(`"auto"`),
	}

	fp2, err := SplitAndFingerprint("gateway", "/tmp/gw", turn2Req)
	if err != nil {
		t.Fatalf("fp2 error: %v", err)
	}

	if fp2.SystemHash != fp1.SystemHash {
		t.Fatalf("tool_choice change from required->auto should not invalidate SystemHash")
	}
	if fp2.Hashes[1] != committedHead {
		t.Fatalf("expected prefix hash match on turn 2: got %s want %s", fp2.Hashes[1], committedHead)
	}
}

func TestBranchingDivergenceDetected(t *testing.T) {
	reqA := &openai.ChatCompletionRequest{
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(`"First"`)},
			{Role: "assistant", Content: json.RawMessage(`"Reply"`)},
			{Role: "user", Content: json.RawMessage(`"Follow up"`)},
		},
	}
	reqB := &openai.ChatCompletionRequest{
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(`"Edited first"`)},
			{Role: "assistant", Content: json.RawMessage(`"Reply"`)},
			{Role: "user", Content: json.RawMessage(`"Follow up"`)},
		},
	}
	fpA, _ := SplitAndFingerprint("gateway", "/tmp/gw", reqA)
	fpB, _ := SplitAndFingerprint("gateway", "/tmp/gw", reqB)
	if fpA.Hashes[1] == fpB.Hashes[1] {
		t.Fatalf("expected diverging hashes when earlier message is edited")
	}
}
