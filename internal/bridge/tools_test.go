package bridge

import (
	"encoding/json"
	"strings"
	"testing"

	"agy_acp/internal/openai"
)

func TestToolStreamParserChunkBoundaries(t *testing.T) {
	input := `Checking weather now. <div class="ok">a < b</div> ` +
		`<agy_tool_call>{"name": "get_weather", "arguments": {"city": "Shanghai", "unit": "c"}}</agy_tool_call>` +
		` and <agy_tool_call>{"name": "get_time", "arguments": "{\"tz\":\"Asia/Shanghai\"}"}</agy_tool_call> done.`

	var textOut strings.Builder
	var calls []openai.ToolCall

	parser := NewToolStreamParser(
		func(s string) { textOut.WriteString(s) },
		func(tc openai.ToolCall) { calls = append(calls, tc) },
	)

	// Feed 1 byte at a time to stress-test split tag matching.
	for i := 0; i < len(input); i++ {
		parser.Feed(input[i : i+1])
	}
	parser.Flush()

	wantText := `Checking weather now. <div class="ok">a < b</div>  and  done.`
	if textOut.String() != wantText {
		t.Fatalf("unexpected text output:\ngot:  %q\nwant: %q", textOut.String(), wantText)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 tool calls, got %d", len(calls))
	}
	if calls[0].Function.Name != "get_weather" || calls[0].Function.Arguments != `{"city":"Shanghai","unit":"c"}` {
		t.Fatalf("unexpected first tool call: %+v", calls[0])
	}
	if calls[1].Function.Name != "get_time" || calls[1].Function.Arguments != `{"tz":"Asia/Shanghai"}` {
		t.Fatalf("unexpected second tool call: %+v", calls[1])
	}
}

func TestToolStreamParserUnclosedFallback(t *testing.T) {
	var textOut strings.Builder
	var calls []openai.ToolCall
	parser := NewToolStreamParser(
		func(s string) { textOut.WriteString(s) },
		func(tc openai.ToolCall) { calls = append(calls, tc) },
	)

	parser.Feed("Hello <agy_tool_call>{\"name\":\"broken\"")
	parser.Flush()

	if len(calls) != 0 {
		t.Fatalf("expected 0 tool calls on unclosed tag, got %d", len(calls))
	}
	if !strings.Contains(textOut.String(), "<agy_tool_call>") {
		t.Fatalf("expected unclosed tag flushed as text, got %q", textOut.String())
	}
}

func TestFormatMessagesToPromptBlocksImageAndToolResult(t *testing.T) {
	msgs := []openai.ChatMessage{
		{
			Role: "user",
			Content: json.RawMessage(`[
				{"type":"text","text":"Describe this:"},
				{"type":"image_url","image_url":{"url":"data:image/png;base64,QUJD"}}
			]`),
		},
	}
	blocks, err := FormatMessagesToPromptBlocks(msgs, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(blocks) != 2 || blocks[0].Type != "text" || blocks[1].Type != "image" || blocks[1].MimeType != "image/png" || blocks[1].Data != "QUJD" {
		t.Fatalf("unexpected blocks: %+v", blocks)
	}

	toolMsgs := []openai.ChatMessage{
		{
			Role:       "tool",
			ToolCallID: "call_1",
			Name:       "get_weather",
			Content:    json.RawMessage(`"22C"`),
		},
	}
	toolBlocks, err := FormatMessagesToPromptBlocks(toolMsgs, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(toolBlocks) != 1 || !strings.Contains(toolBlocks[0].Text, "<agy_tool_result") || !strings.Contains(toolBlocks[0].Text, "22C") {
		t.Fatalf("unexpected tool blocks: %+v", toolBlocks)
	}
}
