package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"agy_acp/internal/bridge"
	"agy_acp/internal/openai"
)

// RequestFingerprint holds normalized prompts, system hashes, and cumulative chain hashes
// for every conversation message in an OpenAI `/v1/chat/completions` request.
type RequestFingerprint struct {
	Mode                   string
	Cwd                    string
	UserSystemPrompt       string
	FullSystemInstructions string
	SystemHash             string
	ToolsEnabled           bool
	ConvMessages           []openai.ChatMessage
	Hashes                 []string
	// ConvHashes chains message digests independently of SystemHash so RP/writing clients
	// with dynamic Lorebook/World-Info system prompts can still match a warm session.
	ConvHashes []string
}

// SplitAndFingerprint splits leading system/developer messages from conversation turns,
// builds the effective system instructions, and computes cumulative SHA-256 chain hashes.
func SplitAndFingerprint(mode, cwd string, req *openai.ChatCompletionRequest) (*RequestFingerprint, error) {
	return SplitAndFingerprintWithOptions(mode, cwd, req, false)
}

// SplitAndFingerprintWithOptions works like SplitAndFingerprint and optionally omits the
// gateway anti-tool rules block when minimalSystemPrompt is enabled on the ACP process.
func SplitAndFingerprintWithOptions(mode, cwd string, req *openai.ChatCompletionRequest, minimalSystemPrompt bool) (*RequestFingerprint, error) {
	if req == nil || len(req.Messages) == 0 {
		return nil, fmt.Errorf("messages must not be empty")
	}

	var sysParts []string
	splitIdx := 0
	for splitIdx < len(req.Messages) {
		role := strings.ToLower(strings.TrimSpace(req.Messages[splitIdx].Role))
		if role != "system" && role != "developer" {
			break
		}
		if txt := strings.TrimSpace(req.Messages[splitIdx].ExtractPlainText()); txt != "" {
			sysParts = append(sysParts, txt)
		}
		splitIdx++
	}

	if splitIdx >= len(req.Messages) {
		return nil, fmt.Errorf("messages must contain at least one non-system conversation message")
	}

	userSystem := strings.Join(sysParts, "\n\n")
	conv := make([]openai.ChatMessage, len(req.Messages)-splitIdx)
	copy(conv, req.Messages[splitIdx:])

	toolsEnabled := len(req.Tools) > 0 && !bridge.IsToolChoiceNone(req.ToolChoice)
	var activeTools []openai.Tool
	if toolsEnabled {
		activeTools = req.Tools
	}
	fullSystem := bridge.BuildSystemInstructionsWithOptions(mode, userSystem, activeTools, req.ToolChoice, minimalSystemPrompt)
	sysHash := computeSystemHash(mode, cwd, userSystem, activeTools, minimalSystemPrompt)

	hashes := make([]string, len(conv))
	convHashes := make([]string, len(conv))
	prev := sysHash
	prevConv := computeConvRootHash(mode, cwd, activeTools, minimalSystemPrompt)
	for i := range conv {
		digest := canonicalMessageDigest(conv[i])
		prev = ChainHash(prev, digest)
		hashes[i] = prev
		prevConv = ChainHash(prevConv, digest)
		convHashes[i] = prevConv
	}

	return &RequestFingerprint{
		Mode:                   mode,
		Cwd:                    cwd,
		UserSystemPrompt:       userSystem,
		FullSystemInstructions: fullSystem,
		SystemHash:             sysHash,
		ToolsEnabled:           toolsEnabled,
		ConvMessages:           conv,
		Hashes:                 hashes,
		ConvHashes:             convHashes,
	}, nil
}

// ChainHash computes SHA-256(prevHash + "\n" + canonicalDigest).
func ChainHash(prevHash, canonicalDigest string) string {
	h := sha256.New()
	h.Write([]byte(prevHash))
	h.Write([]byte{'\n'})
	h.Write([]byte(canonicalDigest))
	return hex.EncodeToString(h.Sum(nil))
}

// AssistantMessageDigest returns the canonical message digest for a completed assistant reply,
// matching what `canonicalMessageDigest` produces when the client sends it back next turn.
func AssistantMessageDigest(contentText string, toolCalls []openai.ToolCall) string {
	var rawContent json.RawMessage
	if trimmed := strings.TrimSpace(contentText); trimmed != "" {
		rawContent, _ = json.Marshal(trimmed)
	}
	msg := openai.ChatMessage{
		Role:      "assistant",
		Content:   rawContent,
		ToolCalls: toolCalls,
	}
	return canonicalMessageDigest(msg)
}

func computeSystemHash(mode, cwd, userSystem string, tools []openai.Tool, minimalSystemPrompt bool) string {
	type canonTool struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
	}
	canonTools := make([]canonTool, 0, len(tools))
	for _, t := range tools {
		params := compactJSONRaw(t.Function.Parameters)
		canonTools = append(canonTools, canonTool{
			Name:        strings.TrimSpace(t.Function.Name),
			Description: strings.TrimSpace(t.Function.Description),
			Parameters:  params,
		})
	}
	payload := struct {
		Mode                string      `json:"mode"`
		Cwd                 string      `json:"cwd"`
		MinimalSystemPrompt bool        `json:"minimal_system_prompt,omitempty"`
		System              string      `json:"system"`
		Tools               []canonTool `json:"tools,omitempty"`
	}{
		Mode:                mode,
		Cwd:                 cwd,
		MinimalSystemPrompt: minimalSystemPrompt,
		System:              normalizeSystemForHash(userSystem),
		Tools:               canonTools,
	}
	b, _ := json.Marshal(payload)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func computeConvRootHash(mode, cwd string, tools []openai.Tool, minimalSystemPrompt bool) string {
	return computeSystemHash(mode, cwd, "__conv_root__", tools, minimalSystemPrompt)
}

var (
	volatileSystemMetaLineRe = regexp.MustCompile(`(?im)^\s*(?:current\s+(?:local\s+)?(?:date|time|datetime)|the\s+current\s+(?:local\s+)?time\s+is|today(?:'s)?\s+date|date|message\s+count|turn|chat\s+id|session\s+id|当前(?:本地)?(?:时间|日期)|现在时间|对话轮数)\s*[:：].*$`)
	htmlCommentRe            = regexp.MustCompile(`(?s)<!--.*?-->`)
)

// normalizeSystemForHash normalizes line endings and strips volatile clock/date/counter lines
// injected by RP/chat clients so ticking metadata does not invalidate the entire session cache.
func normalizeSystemForHash(s string) string {
	norm := normalizeMultilineText(s)
	norm = volatileSystemMetaLineRe.ReplaceAllString(norm, "")
	return strings.TrimSpace(norm)
}

func normalizeMultilineText(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

type canonPart struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	URL  string `json:"url,omitempty"`
}

type canonToolCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type canonMsg struct {
	Role       string          `json:"role"`
	Name       string          `json:"name,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Parts      []canonPart     `json:"parts,omitempty"`
	ToolCalls  []canonToolCall `json:"tool_calls,omitempty"`
}

// canonicalMessageDigest creates a deterministic representation of a ChatMessage.
// For assistant messages it intentionally ignores `reasoning_content` and strips leading
// `<think>...</think>` blocks so clients that drop or keep thinking still hit cache.
func canonicalMessageDigest(msg openai.ChatMessage) string {
	role := strings.ToLower(strings.TrimSpace(msg.Role))
	parts, err := msg.ExtractContentParts()

	var normParts []canonPart
	if err == nil {
		for _, p := range parts {
			switch p.Type {
			case "image_url":
				if p.ImageURL != nil && strings.TrimSpace(p.ImageURL.URL) != "" {
					urlSum := sha256.Sum256([]byte(strings.TrimSpace(p.ImageURL.URL)))
					normParts = append(normParts, canonPart{
						Type: "image_url",
						URL:  hex.EncodeToString(urlSum[:]),
					})
				}
			default:
				txt := p.Text
				if role == "assistant" {
					txt = StripThinkBlocks(txt)
				}
				txt = htmlCommentRe.ReplaceAllString(txt, "")
				txt = normalizeMultilineText(txt)
				if txt != "" {
					normParts = append(normParts, canonPart{
						Type: "text",
						Text: txt,
					})
				}
			}
		}
	} else if raw := strings.TrimSpace(string(msg.Content)); raw != "" && raw != "null" {
		normParts = append(normParts, canonPart{Type: "text", Text: raw})
	}

	var normCalls []canonToolCall
	for _, tc := range msg.ToolCalls {
		normCalls = append(normCalls, canonToolCall{
			Name:      strings.TrimSpace(tc.Function.Name),
			Arguments: normalizeJSONString(tc.Function.Arguments),
		})
	}

	cm := canonMsg{
		Role:       role,
		Name:       strings.TrimSpace(msg.Name),
		ToolCallID: strings.TrimSpace(msg.ToolCallID),
		Parts:      normParts,
		ToolCalls:  normCalls,
	}
	b, _ := json.Marshal(cm)
	return string(b)
}

// StripThinkBlocks removes leading `<think>...</think>`, `<thinking>...</thinking>`,
// `<thought>...</thought>`, and `<reasoning>...</reasoning>` blocks commonly prepended to assistant replies.
func StripThinkBlocks(s string) string {
	cur := s
	tagPairs := [][2]string{
		{"<think>", "</think>"},
		{"<thinking>", "</thinking>"},
		{"<thought>", "</thought>"},
		{"<reasoning>", "</reasoning>"},
	}
	for {
		trimmed := strings.TrimSpace(cur)
		lower := strings.ToLower(trimmed)
		matched := false
		for _, pair := range tagPairs {
			if strings.HasPrefix(lower, pair[0]) {
				endIdx := strings.Index(lower, pair[1])
				if endIdx >= 0 {
					cur = trimmed[endIdx+len(pair[1]):]
					matched = true
					break
				}
			}
		}
		if !matched {
			break
		}
	}
	return strings.TrimSpace(cur)
}

func compactJSONRaw(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var parsed interface{}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return json.RawMessage(trimmed)
	}
	b, err := json.Marshal(parsed)
	if err != nil {
		return json.RawMessage(trimmed)
	}
	return json.RawMessage(b)
}

func normalizeJSONString(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return "{}"
	}
	var parsed interface{}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return trimmed
	}
	b, err := json.Marshal(parsed)
	if err != nil {
		return trimmed
	}
	return string(b)
}
