package openai

import (
	"encoding/json"
	"strings"
)

// ReasoningConfig supports object-style reasoning settings such as `{"effort": "high"}`.
type ReasoningConfig struct {
	Effort string `json:"effort,omitempty"`
}

// ChatCompletionRequest represents an OpenAI `/v1/chat/completions` request payload.
type ChatCompletionRequest struct {
	Model           string            `json:"model"`
	Messages        []ChatMessage     `json:"messages"`
	Stream          bool              `json:"stream,omitempty"`
	StreamOptions   *StreamOptions    `json:"stream_options,omitempty"`
	Tools           []Tool            `json:"tools,omitempty"`
	ToolChoice      json.RawMessage   `json:"tool_choice,omitempty"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
	Reasoning       *ReasoningConfig  `json:"reasoning,omitempty"`
	PromptCacheKey  string            `json:"prompt_cache_key,omitempty"`
	User            string            `json:"user,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
	Temperature     *float64          `json:"temperature,omitempty"`
	MaxTokens       *int              `json:"max_tokens,omitempty"`
}

// StreamOptions configures SSE streaming options such as usage reporting.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage,omitempty"`
}

// ImageURL describes an image reference inside a multi-part content array.
type ImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// ContentPart describes one item in an OpenAI array-style message `content`.
type ContentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// ChatMessage represents a single OpenAI conversation message.
type ChatMessage struct {
	Role             string          `json:"role"`
	Content          json.RawMessage `json:"content,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	Name             string          `json:"name,omitempty"`
	ToolCalls        []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
}

// ExtractContentParts parses Content whether encoded as a string, null, or []ContentPart.
func (m *ChatMessage) ExtractContentParts() ([]ContentPart, error) {
	trimmed := strings.TrimSpace(string(m.Content))
	if trimmed == "" || trimmed == "null" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var text string
		if err := json.Unmarshal([]byte(trimmed), &text); err != nil {
			return nil, err
		}
		if text == "" {
			return nil, nil
		}
		return []ContentPart{{Type: "text", Text: text}}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var parts []ContentPart
		if err := json.Unmarshal([]byte(trimmed), &parts); err != nil {
			return nil, err
		}
		return parts, nil
	}
	return []ContentPart{{Type: "text", Text: trimmed}}, nil
}

// ExtractPlainText concatenates all text parts in Content.
func (m *ChatMessage) ExtractPlainText() string {
	parts, err := m.ExtractContentParts()
	if err != nil {
		return string(m.Content)
	}
	var sb strings.Builder
	for _, p := range parts {
		if p.Type == "text" || p.Type == "input_text" || p.Type == "" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// Tool defines an OpenAI function tool specification.
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction describes a callable tool's name, description, and JSON schema parameters.
type ToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// FunctionCall holds the tool name and JSON-encoded arguments string.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolCall represents an assistant tool invocation in response messages or SSE deltas.
type ToolCall struct {
	Index    *int         `json:"index,omitempty"`
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// PromptTokensDetails breaks down cached prompt tokens.
type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

// CompletionTokensDetails breaks down reasoning tokens in completion.
type CompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

// Usage reports OpenAI-standard token accounting.
type Usage struct {
	PromptTokens            int                      `json:"prompt_tokens"`
	CompletionTokens        int                      `json:"completion_tokens"`
	TotalTokens             int                      `json:"total_tokens"`
	PromptTokensDetails     *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
}

// ResponseMessage is the assistant message returned in a non-streaming response.
type ResponseMessage struct {
	Role             string     `json:"role"`
	Content          *string    `json:"content"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
}

// Choice represents a single completion choice in a non-streaming response.
type Choice struct {
	Index        int             `json:"index"`
	Message      ResponseMessage `json:"message"`
	FinishReason string          `json:"finish_reason"`
}

// ChatCompletionResponse is a standard non-streaming OpenAI chat completion response.
type ChatCompletionResponse struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   *Usage   `json:"usage,omitempty"`
}

// Delta holds incremental updates in an SSE chat completion chunk.
type Delta struct {
	Role             string     `json:"role,omitempty"`
	Content          *string    `json:"content,omitempty"`
	ReasoningContent *string    `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
}

// ChunkChoice represents a single choice inside an SSE chunk.
type ChunkChoice struct {
	Index        int     `json:"index"`
	Delta        Delta   `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

// ChatCompletionChunk represents one SSE `data:` frame for `/v1/chat/completions`.
type ChatCompletionChunk struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []ChunkChoice `json:"choices"`
	Usage   *Usage        `json:"usage,omitempty"`
}

// ModelObject describes an available model returned by `/v1/models`.
type ModelObject struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

// ModelList wraps the OpenAI `/v1/models` response.
type ModelList struct {
	Object string        `json:"object"`
	Data   []ModelObject `json:"data"`
}

// ErrorDetail formats an OpenAI-compatible error object.
type ErrorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
}

// ErrorResponse wraps ErrorDetail for HTTP error responses.
type ErrorResponse struct {
	Error ErrorDetail `json:"error"`
}
