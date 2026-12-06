package acp

import (
	"encoding/json"
	"strings"
)

// RPCError represents a JSON-RPC 2.0 error payload.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// RPCMessage is a generic incoming or outgoing JSON-RPC 2.0 frame.
type RPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// InitializeParams is sent on the initial ACP handshake.
type InitializeParams struct {
	ProtocolVersion    int                    `json:"protocolVersion"`
	ClientCapabilities map[string]interface{} `json:"clientCapabilities"`
}

// AgentInfo identifies the connected local ACP server.
type AgentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// InitializeResult is returned by `initialize`.
type InitializeResult struct {
	ProtocolVersion   int                    `json:"protocolVersion"`
	AgentInfo         AgentInfo              `json:"agentInfo"`
	AgentCapabilities map[string]interface{} `json:"agentCapabilities,omitempty"`
}

// SystemPromptMeta configures custom system instructions via `_meta.antigravity.systemPrompt`.
type SystemPromptMeta struct {
	Append string `json:"append,omitempty"`
}

// AntigravityConfigMeta holds Antigravity-specific session metadata.
type AntigravityConfigMeta struct {
	SystemPrompt *SystemPromptMeta `json:"systemPrompt,omitempty"`
}

// SessionMeta wraps vendor metadata on `session/new`.
type SessionMeta struct {
	Antigravity *AntigravityConfigMeta `json:"antigravity,omitempty"`
}

// SessionNewParams creates a new ACP session.
type SessionNewParams struct {
	Cwd        string        `json:"cwd"`
	MCPServers []interface{} `json:"mcpServers"`
	Meta       *SessionMeta  `json:"_meta,omitempty"`
}

// SessionResumeParams resumes an existing persisted ACP session.
type SessionResumeParams struct {
	SessionID  string        `json:"sessionId"`
	Cwd        string        `json:"cwd"`
	MCPServers []interface{} `json:"mcpServers"`
}

// SessionForkParams forks an existing ACP session into a new branch at its current state.
type SessionForkParams struct {
	SessionID  string        `json:"sessionId"`
	Cwd        string        `json:"cwd"`
	MCPServers []interface{} `json:"mcpServers"`
}

// ModelInfo describes a model advertised by `agy acp`.
type ModelInfo struct {
	ModelID string `json:"modelId"`
	Name    string `json:"name"`
}

// ModelsState holds available models and current selection.
type ModelsState struct {
	AvailableModels []ModelInfo `json:"availableModels"`
	CurrentModelID  string      `json:"currentModelId"`
}

// ConfigOptionEntry represents one selectable value inside a ConfigOption.
type ConfigOptionEntry struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ConfigOption describes a configurable session parameter (model, thought_level, mode).
type ConfigOption struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	Category     string              `json:"category"`
	Type         string              `json:"type"`
	CurrentValue string              `json:"currentValue"`
	Options      []ConfigOptionEntry `json:"options"`
}

// TierInfo describes the Antigravity subscription tier advertised on session creation.
type TierInfo struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	UpgradeURI string `json:"upgradeUri,omitempty"`
}

// ModeInfo describes an available ACP execution mode (default, accept-edits, auto, plan).
type ModeInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ModesState holds available ACP modes and the currently selected mode.
type ModesState struct {
	CurrentModeID  string     `json:"currentModeId"`
	AvailableModes []ModeInfo `json:"availableModes"`
}

// SessionNewResultMeta captures `_meta.antigravity` returned by `session/new` / `session/resume`.
type SessionNewResultMeta struct {
	Antigravity *struct {
		Tier *TierInfo `json:"tier,omitempty"`
	} `json:"antigravity,omitempty"`
}

// SessionNewResult is returned by `session/new` and `session/resume`.
type SessionNewResult struct {
	SessionID     string                `json:"sessionId"`
	Models        ModelsState           `json:"models"`
	Modes         *ModesState           `json:"modes,omitempty"`
	ConfigOptions []ConfigOption        `json:"configOptions"`
	Meta          *SessionNewResultMeta `json:"_meta,omitempty"`
}

// SetModelParams switches the active model for a session.
type SetModelParams struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

// SetConfigOptionParams updates a session config option such as `thought_level` or `mode`.
type SetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

// SetConfigOptionResult returns updated session config options.
type SetConfigOptionResult struct {
	ConfigOptions []ConfigOption `json:"configOptions"`
}

// SessionIDParams identifies a session for close or cancel.
type SessionIDParams struct {
	SessionID string `json:"sessionId"`
}

// PromptBlock represents one block in `session/prompt`.
type PromptBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
}

// SessionPromptParams submits user/delta content to an ACP session.
type SessionPromptParams struct {
	SessionID string        `json:"sessionId"`
	Prompt    []PromptBlock `json:"prompt"`
}

// ACPUsage holds token metrics reported by `agy acp`.
type ACPUsage struct {
	InputTokens       int `json:"inputTokens"`
	OutputTokens      int `json:"outputTokens"`
	CachedReadTokens  int `json:"cachedReadTokens"`
	CachedWriteTokens int `json:"cachedWriteTokens"`
	ThoughtTokens     int `json:"thoughtTokens"`
	TotalTokens       int `json:"totalTokens"`
}

// SessionPromptResult completes a `session/prompt` request.
type SessionPromptResult struct {
	StopReason string    `json:"stopReason"`
	Usage      *ACPUsage `json:"usage,omitempty"`
}

// SessionUpdatePayload represents an incremental `session/update` notification body.
type SessionUpdatePayload struct {
	SessionUpdate string          `json:"sessionUpdate"`
	Content       json.RawMessage `json:"content,omitempty"`
	ConfigOptions []ConfigOption  `json:"configOptions,omitempty"`
	Used          int             `json:"used,omitempty"`
	Size          int             `json:"size,omitempty"`
	Title         string          `json:"title,omitempty"`
}

// ExtractText extracts text from an update's `content` field whether encoded as
// `{"type":"text","text":"..."}` or as a raw JSON string.
func (u *SessionUpdatePayload) ExtractText() string {
	if len(u.Content) == 0 {
		return ""
	}
	var block struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(u.Content, &block); err == nil && (block.Text != "" || block.Type == "text") {
		return block.Text
	}
	var str string
	if err := json.Unmarshal(u.Content, &str); err == nil {
		return str
	}
	return ""
}

// SessionUpdateParams wraps an asynchronous `session/update` notification.
type SessionUpdateParams struct {
	SessionID string               `json:"sessionId"`
	Update    SessionUpdatePayload `json:"update"`
}

// PermissionOption describes one choice in `session/request_permission`.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// PermissionRequestParams is sent by the agent to ask permission for a tool action.
type PermissionRequestParams struct {
	SessionID string             `json:"sessionId"`
	Options   []PermissionOption `json:"options"`
}

// PermissionOutcome wraps the selected permission option or cancellation.
type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

// PermissionResponseResult is sent back to the agent in response to `session/request_permission`.
type PermissionResponseResult struct {
	Outcome PermissionOutcome `json:"outcome"`
}

// ModelCatalog caches model IDs, base config options, and tier metadata reported by `agy acp`.
type ModelCatalog struct {
	AvailableModels  []ModelInfo
	BaseModelList    []ConfigOptionEntry
	BaseModels       map[string]bool
	ThoughtLevelList []ConfigOptionEntry
	ThoughtLevels    map[string]bool
	DefaultModelID   string
	Tier             *TierInfo
}

// UpdateFromSession builds/refreshes a ModelCatalog from a session creation result.
func (mc *ModelCatalog) UpdateFromSession(res *SessionNewResult) {
	if res == nil {
		return
	}
	if len(res.Models.AvailableModels) > 0 {
		copied := make([]ModelInfo, len(res.Models.AvailableModels))
		copy(copied, res.Models.AvailableModels)
		mc.AvailableModels = copied
	}
	if res.Models.CurrentModelID != "" && mc.DefaultModelID == "" {
		mc.DefaultModelID = res.Models.CurrentModelID
	}
	if res.Meta != nil && res.Meta.Antigravity != nil && res.Meta.Antigravity.Tier != nil {
		tierCopy := *res.Meta.Antigravity.Tier
		mc.Tier = &tierCopy
	}
	if mc.BaseModels == nil {
		mc.BaseModels = map[string]bool{}
	}
	if mc.ThoughtLevels == nil {
		mc.ThoughtLevels = map[string]bool{}
	}
	for _, opt := range res.ConfigOptions {
		if opt.ID == "model" {
			if len(opt.Options) > 0 {
				copied := make([]ConfigOptionEntry, len(opt.Options))
				copy(copied, opt.Options)
				mc.BaseModelList = copied
			}
			for _, entry := range opt.Options {
				mc.BaseModels[entry.Value] = true
			}
		} else if opt.ID == "thought_level" {
			if len(opt.Options) > 0 {
				copied := make([]ConfigOptionEntry, len(opt.Options))
				copy(copied, opt.Options)
				mc.ThoughtLevelList = copied
			}
			for _, entry := range opt.Options {
				mc.ThoughtLevels[strings.ToLower(entry.Value)] = true
			}
		}
	}
}
