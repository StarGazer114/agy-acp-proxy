package bridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"agy_acp/internal/acp"
	"agy_acp/internal/config"
	"agy_acp/internal/openai"
)

const (
	toolCallOpenTag  = "<agy_tool_call>"
	toolCallCloseTag = "</agy_tool_call>"
)

// IsToolChoiceNone reports whether tool_choice explicitly disables tool calling (`"none"`).
func IsToolChoiceNone(raw json.RawMessage) bool {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.EqualFold(strings.TrimSpace(s), "none")
	}
	return false
}

// BuildSystemInstructions constructs the session system prompt for `agy` combining mode rules,
// user-supplied system/developer prompts, and OpenAI function-calling schema instructions.
func BuildSystemInstructions(mode, userSystemPrompt string, tools []openai.Tool, toolChoice json.RawMessage) string {
	return BuildSystemInstructionsWithOptions(mode, userSystemPrompt, tools, toolChoice, false)
}

// BuildSystemInstructionsWithOptions builds session system instructions with optional omission
// of `[API Gateway Mode Rules]` (used when `minimal_system_prompt` already disables all built-in tools).
func BuildSystemInstructionsWithOptions(mode, userSystemPrompt string, tools []openai.Tool, toolChoice json.RawMessage, skipGatewayRules bool) string {
	var sections []string

	if mode == config.ModeGateway && !skipGatewayRules {
		sections = append(sections, strings.TrimSpace(`
[API Gateway Mode Rules]
You are operating strictly as a stateless OpenAI-compatible LLM API endpoint, NOT as a local coding agent.
- Do NOT call any built-in Antigravity, IDE, shell, or workspace tools (such as run_command, read_file, write_file, edit_file, search_web, or subagent tools).
- Answer directly using your knowledge and the conversation context provided by the client.
`))
	}

	if trimmed := strings.TrimSpace(userSystemPrompt); trimmed != "" {
		sections = append(sections, trimmed)
	}

	if len(tools) > 0 && !IsToolChoiceNone(toolChoice) {
		sections = append(sections, buildToolProtocolPrompt(tools, toolChoice))
	}

	return strings.Join(sections, "\n\n")
}

func buildToolProtocolPrompt(tools []openai.Tool, toolChoice json.RawMessage) string {
	toolsJSON, _ := json.MarshalIndent(tools, "", "  ")
	choiceRule := "Call tools only when needed; otherwise respond normally in plain text."
	if len(toolChoice) > 0 {
		var strChoice string
		if err := json.Unmarshal(toolChoice, &strChoice); err == nil {
			switch strings.ToLower(strings.TrimSpace(strChoice)) {
			case "required":
				choiceRule = "You MUST invoke at least one of the declared tools in this turn."
			case "auto":
				choiceRule = "Call tools when appropriate; otherwise respond normally."
			}
		} else {
			var objChoice struct {
				Type     string `json:"type"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			}
			if err := json.Unmarshal(toolChoice, &objChoice); err == nil && objChoice.Function.Name != "" {
				choiceRule = fmt.Sprintf("You MUST invoke the tool named %q.", objChoice.Function.Name)
			}
		}
	}

	return fmt.Sprintf(`[External Client Tool Protocol]
The API client declares the following external tools that ONLY the client can execute:
%s

Rules for invoking external tools:
1. %s
2. To invoke a tool, output ONLY the exact XML wrapper below containing a valid JSON object with "name" and "arguments":
%s{"name": "tool_name", "arguments": {"param": "value"}}%s
3. You may output multiple %s...%s blocks if calling multiple tools in parallel.
4. NEVER fabricate tool outputs or simulate <agy_tool_result>. Stop immediately after emitting tool call blocks and wait for the client to provide the results in the next message.`,
		string(toolsJSON), choiceRule, toolCallOpenTag, toolCallCloseTag, toolCallOpenTag, toolCallCloseTag)
}

// FormatMessagesToPromptBlocks converts OpenAI messages (delta or full history) into ACP prompt blocks.
func FormatMessagesToPromptBlocks(msgs []openai.ChatMessage, isFullReplay bool) ([]acp.PromptBlock, error) {
	if len(msgs) == 0 {
		return nil, fmt.Errorf("no messages to send")
	}

	// Fast path: single user message on normal turn or cache HIT keeps direct native blocks.
	if len(msgs) == 1 && strings.EqualFold(msgs[0].Role, "user") && !isFullReplay {
		blocks, err := messagePartsToACPBlocks(msgs[0])
		if err != nil {
			return nil, err
		}
		if len(blocks) == 0 {
			return []acp.PromptBlock{{Type: "text", Text: ""}}, nil
		}
		return blocks, nil
	}

	var blocks []acp.PromptBlock
	var textBuf strings.Builder
	flushText := func() {
		if textBuf.Len() > 0 {
			blocks = append(blocks, acp.PromptBlock{Type: "text", Text: textBuf.String()})
			textBuf.Reset()
		}
	}

	for i, msg := range msgs {
		if i > 0 {
			textBuf.WriteString("\n\n")
		}
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		switch role {
		case "tool":
			nameAttr := ""
			if msg.Name != "" {
				nameAttr = fmt.Sprintf(` name="%s"`, escapeAttr(msg.Name))
			}
			textBuf.WriteString(fmt.Sprintf("<agy_tool_result tool_call_id=\"%s\"%s>\n%s\n</agy_tool_result>",
				escapeAttr(msg.ToolCallID), nameAttr, msg.ExtractPlainText()))

		case "assistant":
			if len(msgs) > 1 || isFullReplay {
				textBuf.WriteString("[Assistant]\n")
			}
			if txt := strings.TrimSpace(msg.ExtractPlainText()); txt != "" {
				textBuf.WriteString(txt)
			}
			for _, tc := range msg.ToolCalls {
				if textBuf.Len() > 0 && !strings.HasSuffix(textBuf.String(), "\n") {
					textBuf.WriteString("\n")
				}
				payload := formatAssistantToolCall(tc)
				textBuf.WriteString(toolCallOpenTag)
				textBuf.WriteString(payload)
				textBuf.WriteString(toolCallCloseTag)
			}

		case "system", "developer":
			textBuf.WriteString("[System]\n")
			textBuf.WriteString(msg.ExtractPlainText())

		default: // "user" or custom
			if len(msgs) > 1 || isFullReplay {
				textBuf.WriteString("[User]\n")
			}
			msgBlocks, err := messagePartsToACPBlocks(msg)
			if err != nil {
				return nil, err
			}
			for _, b := range msgBlocks {
				if b.Type == "text" {
					textBuf.WriteString(b.Text)
				} else {
					flushText()
					blocks = append(blocks, b)
				}
			}
		}
	}

	flushText()
	if len(blocks) == 0 {
		blocks = append(blocks, acp.PromptBlock{Type: "text", Text: ""})
	}
	return blocks, nil
}

func messagePartsToACPBlocks(msg openai.ChatMessage) ([]acp.PromptBlock, error) {
	parts, err := msg.ExtractContentParts()
	if err != nil {
		return nil, err
	}
	var out []acp.PromptBlock
	for _, p := range parts {
		switch p.Type {
		case "image_url":
			if p.ImageURL == nil || p.ImageURL.URL == "" {
				continue
			}
			if mimeType, b64Data, ok := parseDataURI(p.ImageURL.URL); ok {
				out = append(out, acp.PromptBlock{
					Type:     "image",
					MimeType: mimeType,
					Data:     b64Data,
				})
			} else {
				out = append(out, acp.PromptBlock{
					Type: "text",
					Text: fmt.Sprintf("[Image URL: %s]", p.ImageURL.URL),
				})
			}
		default:
			if p.Text != "" {
				out = append(out, acp.PromptBlock{
					Type: "text",
					Text: p.Text,
				})
			}
		}
	}
	return out, nil
}

func parseDataURI(uri string) (mimeType, data string, ok bool) {
	if !strings.HasPrefix(uri, "data:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(uri, "data:")
	commaIdx := strings.Index(rest, ",")
	if commaIdx < 0 {
		return "", "", false
	}
	meta := rest[:commaIdx]
	payload := rest[commaIdx+1:]
	if !strings.HasSuffix(meta, ";base64") {
		return "", "", false
	}
	mimeType = strings.TrimSuffix(meta, ";base64")
	if mimeType == "" {
		mimeType = "image/png"
	}
	return mimeType, payload, true
}

func formatAssistantToolCall(tc openai.ToolCall) string {
	argsRaw := json.RawMessage("{}")
	trimmed := strings.TrimSpace(tc.Function.Arguments)
	if trimmed != "" && json.Valid([]byte(trimmed)) {
		argsRaw = json.RawMessage(trimmed)
	} else if trimmed != "" {
		quoted, _ := json.Marshal(trimmed)
		argsRaw = quoted
	}
	obj := struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}{
		Name:      tc.Function.Name,
		Arguments: argsRaw,
	}
	b, _ := json.Marshal(obj)
	return string(b)
}

func escapeAttr(s string) string {
	s = strings.ReplaceAll(s, `"`, `'`)
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// ToolStreamParser incrementally separates plain assistant text from `<agy_tool_call>...</agy_tool_call>`
// blocks across arbitrary chunk boundaries, emitting plain text immediately with minimal buffering.
type ToolStreamParser struct {
	inTag      bool
	buf        string
	callSeq    int
	onText     func(string)
	onToolCall func(openai.ToolCall)
}

// NewToolStreamParser creates a streaming parser for external OpenAI tool calls.
func NewToolStreamParser(onText func(string), onToolCall func(openai.ToolCall)) *ToolStreamParser {
	return &ToolStreamParser{
		onText:     onText,
		onToolCall: onToolCall,
	}
}

// Feed consumes the next chunk of model output text and invokes callbacks as text or tool calls complete.
func (p *ToolStreamParser) Feed(chunk string) {
	if chunk == "" {
		return
	}
	p.buf += chunk

	for len(p.buf) > 0 {
		if !p.inTag {
			if idx := strings.Index(p.buf, toolCallOpenTag); idx >= 0 {
				if idx > 0 && p.onText != nil {
					p.onText(p.buf[:idx])
				}
				p.buf = p.buf[idx+len(toolCallOpenTag):]
				p.inTag = true
				continue
			}

			holdLen := longestTagPrefixSuffix(p.buf, toolCallOpenTag)
			emitLen := len(p.buf) - holdLen
			if emitLen > 0 && p.onText != nil {
				p.onText(p.buf[:emitLen])
			}
			p.buf = p.buf[emitLen:]
			break
		}

		// Inside <agy_tool_call>
		if idx := strings.Index(p.buf, toolCallCloseTag); idx >= 0 {
			payload := strings.TrimSpace(p.buf[:idx])
			p.buf = p.buf[idx+len(toolCallCloseTag):]
			p.inTag = false

			if tc, ok := parseToolCallPayload(payload, &p.callSeq); ok {
				if p.onToolCall != nil {
					p.onToolCall(tc)
				}
			} else if p.onText != nil {
				p.onText(toolCallOpenTag + payload + toolCallCloseTag)
			}
			continue
		}

		break
	}
}

// Flush drains any remaining buffered text at the end of a stream.
func (p *ToolStreamParser) Flush() {
	if p.buf == "" {
		p.inTag = false
		return
	}
	if p.inTag {
		if p.onText != nil {
			p.onText(toolCallOpenTag + p.buf)
		}
		p.inTag = false
		p.buf = ""
		return
	}
	if p.onText != nil {
		p.onText(p.buf)
	}
	p.buf = ""
}

func longestTagPrefixSuffix(s, tag string) int {
	maxLen := len(tag) - 1
	if len(s) < maxLen {
		maxLen = len(s)
	}
	for k := maxLen; k >= 1; k-- {
		if strings.HasPrefix(tag, s[len(s)-k:]) {
			return k
		}
	}
	return 0
}

func parseToolCallPayload(payload string, seq *int) (openai.ToolCall, bool) {
	var raw struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal([]byte(payload), &raw); err != nil || strings.TrimSpace(raw.Name) == "" {
		return openai.ToolCall{}, false
	}

	argsStr := "{}"
	trimmedArgs := strings.TrimSpace(string(raw.Arguments))
	if trimmedArgs != "" && trimmedArgs != "null" {
		if strings.HasPrefix(trimmedArgs, "\"") {
			var inner string
			if err := json.Unmarshal([]byte(trimmedArgs), &inner); err == nil {
				argsStr = inner
			} else {
				argsStr = trimmedArgs
			}
		} else {
			var parsed interface{}
			if err := json.Unmarshal([]byte(trimmedArgs), &parsed); err == nil {
				if b, err := json.Marshal(parsed); err == nil {
					argsStr = string(b)
				}
			} else {
				argsStr = trimmedArgs
			}
		}
	}

	*seq++
	return openai.ToolCall{
		ID:   generateCallID(*seq),
		Type: "function",
		Function: openai.FunctionCall{
			Name:      strings.TrimSpace(raw.Name),
			Arguments: argsStr,
		},
	}, true
}

func generateCallID(seq int) string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err == nil {
		return fmt.Sprintf("call_%s_%d", hex.EncodeToString(b[:]), seq)
	}
	return fmt.Sprintf("call_agy_%d", seq)
}
