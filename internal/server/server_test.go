package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agy_acp/internal/acp"
	"agy_acp/internal/config"
	"agy_acp/internal/openai"
	"agy_acp/internal/quota"
	"agy_acp/internal/session"
)

const mockArgFlag = "-test.run=^TestHelperMockACP$"

type mockPromptLog struct {
	Method       string            `json:"method"`
	SessionID    string            `json:"session_id"`
	ModelID      string            `json:"model_id,omitempty"`
	SystemAppend string            `json:"system_append,omitempty"`
	Blocks       []acp.PromptBlock `json:"blocks,omitempty"`
	Mode         string            `json:"mode,omitempty"`
	PermKind     string            `json:"perm_kind,omitempty"`
}

// TestHelperMockACP acts as a mock `agy acp` stdio server when invoked as a subprocess.
func TestHelperMockACP(t *testing.T) {
	isMock := false
	for _, a := range os.Args {
		if a == mockArgFlag {
			isMock = true
			break
		}
	}
	if !isMock {
		return
	}

	logPath := os.Getenv("MOCK_ACP_LOG")
	appendLog := func(entry mockPromptLog) {
		if logPath == "" {
			return
		}
		b, _ := json.Marshal(entry)
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err == nil {
			_, _ = f.Write(append(b, '\n'))
			_ = f.Close()
		}
	}

	sessionCounter := 0
	sessionHistory := map[string][]string{}
	sessionModes := map[string]string{}

	reader := bufio.NewReader(os.Stdin)
	writeFrame := func(v interface{}) {
		b, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}

	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var msg acp.RPCMessage
			if uErr := json.Unmarshal(trimmed, &msg); uErr == nil {
				switch msg.Method {
				case "initialize":
					initResult := map[string]interface{}{
						"protocolVersion": 1,
						"agentInfo": map[string]string{
							"name":    "Mock Antigravity ACP",
							"version": "1.5.12-test",
						},
					}
					if os.Getenv("MOCK_ACP_ENABLE_FORK") == "1" {
						initResult["agentCapabilities"] = map[string]interface{}{
							"sessionCapabilities": map[string]interface{}{
								"resume": map[string]interface{}{},
								"close":  map[string]interface{}{},
								"fork":   map[string]interface{}{},
							},
						}
					}
					writeFrame(map[string]interface{}{
						"jsonrpc": "2.0",
						"id":      msg.ID,
						"result":  initResult,
					})

				case "session/new":
					var p acp.SessionNewParams
					_ = json.Unmarshal(msg.Params, &p)
					sessionCounter++
					sid := fmt.Sprintf("mock-sess-%d-%d", os.Getpid(), sessionCounter)
					appendLog(mockPromptLog{Method: "session/new", SessionID: sid})
					writeFrame(map[string]interface{}{
						"jsonrpc": "2.0",
						"id":      msg.ID,
						"result": map[string]interface{}{
							"sessionId": sid,
							"models": map[string]interface{}{
								"currentModelId": "gemini-4-hydrogen-high",
								"availableModels": []map[string]string{
									{"modelId": "gemini-4-hydrogen-low", "name": "Gemini 4 Hydrogen (Low)"},
									{"modelId": "gemini-4-hydrogen-medium", "name": "Gemini 4 Hydrogen (Medium)"},
									{"modelId": "gemini-4-hydrogen-high", "name": "Gemini 4 Hydrogen (High)"},
									{"modelId": "gemini-4-hydrogen-xhigh", "name": "Gemini 4 Hydrogen (XHigh)"},
									{"modelId": "gemini-4-neon-low", "name": "Gemini 4 Neon (Low)"},
									{"modelId": "gemini-4-neon-medium", "name": "Gemini 4 Neon (Medium)"},
									{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon (High)"},
									{"modelId": "gemini-4-neon-xhigh", "name": "Gemini 4 Neon (XHigh)"},
									{"modelId": "gemini-4-carbon-low", "name": "Gemini 4 Carbon (Low)"},
									{"modelId": "gemini-4-carbon-medium", "name": "Gemini 4 Carbon (Medium)"},
									{"modelId": "gemini-4-carbon-high", "name": "Gemini 4 Carbon (High)"},
									{"modelId": "gemini-pro-orchestrator", "name": "Orchestrator (Carbon)"},
									{"modelId": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
									{"modelId": "claude-opus-5-5-low", "name": "Claude Opus 5.5 (Low)"},
									{"modelId": "claude-opus-5-5-medium", "name": "Claude Opus 5.5 (Medium)"},
									{"modelId": "claude-opus-5-5-high", "name": "Claude Opus 5.5 (High)"},
								},
							},
							"configOptions": []map[string]interface{}{
								{
									"id": "model",
									"options": []map[string]string{
										{"value": "gemini-4-hydrogen", "name": "Gemini 4 Hydrogen"},
										{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
										{"value": "gemini-4-carbon", "name": "Gemini 4 Carbon"},
										{"value": "gemini-pro-orchestrator", "name": "Orchestrator (Carbon)"},
										{"value": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
										{"value": "claude-opus-5-5", "name": "Claude Opus 5.5"},
									},
								},
								{
									"id": "thought_level",
									"options": []map[string]string{
										{"value": "low", "name": "Low"},
										{"value": "medium", "name": "Medium"},
										{"value": "high", "name": "High"},
										{"value": "xhigh", "name": "Extra"},
									},
								},
							},
						},
					})

				case "session/fork":
					var p acp.SessionForkParams
					_ = json.Unmarshal(msg.Params, &p)
					sessionCounter++
					sid := fmt.Sprintf("mock-fork-%d", sessionCounter)
					sessionHistory[sid] = append([]string(nil), sessionHistory[p.SessionID]...)
					forkSys := ""
					if p.Meta != nil && p.Meta.Antigravity != nil && p.Meta.Antigravity.SystemPrompt != nil {
						forkSys = p.Meta.Antigravity.SystemPrompt.Append
					}
					appendLog(mockPromptLog{Method: "session/fork", SessionID: sid, SystemAppend: forkSys})
					writeFrame(map[string]interface{}{
						"jsonrpc": "2.0",
						"id":      msg.ID,
						"result": map[string]interface{}{
							"sessionId": sid,
							"models": map[string]interface{}{
								"currentModelId": "gemini-4-hydrogen-high",
								"availableModels": []map[string]string{
									{"modelId": "gemini-4-hydrogen-low", "name": "Gemini 4 Hydrogen (Low)"},
									{"modelId": "gemini-4-hydrogen-medium", "name": "Gemini 4 Hydrogen (Medium)"},
									{"modelId": "gemini-4-hydrogen-high", "name": "Gemini 4 Hydrogen (High)"},
									{"modelId": "gemini-4-hydrogen-xhigh", "name": "Gemini 4 Hydrogen (XHigh)"},
									{"modelId": "gemini-4-neon-low", "name": "Gemini 4 Neon (Low)"},
									{"modelId": "gemini-4-neon-medium", "name": "Gemini 4 Neon (Medium)"},
									{"modelId": "gemini-4-neon-high", "name": "Gemini 4 Neon (High)"},
									{"modelId": "gemini-4-neon-xhigh", "name": "Gemini 4 Neon (XHigh)"},
									{"modelId": "gemini-4-carbon-low", "name": "Gemini 4 Carbon (Low)"},
									{"modelId": "gemini-4-carbon-medium", "name": "Gemini 4 Carbon (Medium)"},
									{"modelId": "gemini-4-carbon-high", "name": "Gemini 4 Carbon (High)"},
									{"modelId": "gemini-pro-orchestrator", "name": "Orchestrator (Carbon)"},
									{"modelId": "gemini-pro-orchestrator-neon", "name": "Orchestrator (Neon)"},
									{"modelId": "claude-opus-5-5-low", "name": "Claude Opus 5.5 (Low)"},
									{"modelId": "claude-opus-5-5-medium", "name": "Claude Opus 5.5 (Medium)"},
									{"modelId": "claude-opus-5-5-high", "name": "Claude Opus 5.5 (High)"},
								},
							},
						},
					})

				case "session/resume":
					var p acp.SessionResumeParams
					_ = json.Unmarshal(msg.Params, &p)
					resumeSys := ""
					if p.Meta != nil && p.Meta.Antigravity != nil && p.Meta.Antigravity.SystemPrompt != nil {
						resumeSys = p.Meta.Antigravity.SystemPrompt.Append
					}
					appendLog(mockPromptLog{Method: "session/resume", SessionID: p.SessionID, SystemAppend: resumeSys})
					writeFrame(map[string]interface{}{
						"jsonrpc": "2.0",
						"id":      msg.ID,
						"result": map[string]interface{}{
							"sessionId": p.SessionID,
							"models": map[string]interface{}{
								"currentModelId":  "gemini-4-hydrogen-low",
								"availableModels": []map[string]string{},
							},
							"configOptions": []interface{}{},
						},
					})

				case "session/set_model":
					var p acp.SetModelParams
					_ = json.Unmarshal(msg.Params, &p)
					appendLog(mockPromptLog{Method: "session/set_model", SessionID: p.SessionID, ModelID: p.ModelID})
					writeFrame(map[string]interface{}{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]interface{}{}})

				case "session/set_config_option":
					var p acp.SetConfigOptionParams
					_ = json.Unmarshal(msg.Params, &p)
					if p.ConfigID == "mode" {
						sessionModes[p.SessionID] = p.Value
					}
					writeFrame(map[string]interface{}{
						"jsonrpc": "2.0",
						"id":      msg.ID,
						"result":  map[string]interface{}{"configOptions": []interface{}{}},
					})

				case "session/close":
					writeFrame(map[string]interface{}{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]interface{}{}})

				case "session/prompt":
					var p acp.SessionPromptParams
					_ = json.Unmarshal(msg.Params, &p)
					appendLog(mockPromptLog{
						Method:    "session/prompt",
						SessionID: p.SessionID,
						Blocks:    p.Prompt,
						Mode:      sessionModes[p.SessionID],
					})

					var incomingText strings.Builder
					for _, b := range p.Prompt {
						incomingText.WriteString(b.Text)
					}
					promptStr := incomingText.String()
					sessionHistory[p.SessionID] = append(sessionHistory[p.SessionID], promptStr)

					if homeDir := os.Getenv("HOME"); homeDir != "" {
						if failBytes, fErr := os.ReadFile(filepath.Join(homeDir, ".mock-fail-429")); fErr == nil {
							mode429 := strings.TrimSpace(string(failBytes))
							if mode429 == "mid-stream" {
								writeFrame(map[string]interface{}{
									"jsonrpc": "2.0",
									"method":  "session/update",
									"params": map[string]interface{}{
										"sessionId": p.SessionID,
										"update": map[string]interface{}{
											"sessionUpdate": "agent_message_chunk",
											"content":       map[string]string{"type": "text", "text": "partial "},
										},
									},
								})
							}
							writeFrame(map[string]interface{}{
								"jsonrpc": "2.0",
								"id":      msg.ID,
								"error": map[string]interface{}{
									"code":    -32001,
									"message": "HTTP 429 RESOURCE_EXHAUSTED: quota exceeded for this account",
								},
							})
							continue
						}
					}

					// Test permission callback on special trigger.
					if strings.Contains(promptStr, "TRIGGER_PERM") {
						writeFrame(map[string]interface{}{
							"jsonrpc": "2.0",
							"id":      9001,
							"method":  "session/request_permission",
							"params": map[string]interface{}{
								"sessionId": p.SessionID,
								"options": []map[string]string{
									{"optionId": "allow_once", "name": "Allow", "kind": "allow_once"},
									{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
								},
							},
						})
						permLine, _ := reader.ReadBytes('\n')
						var permResp struct {
							Result acp.PermissionResponseResult `json:"result"`
						}
						_ = json.Unmarshal(bytes.TrimSpace(permLine), &permResp)
						appendLog(mockPromptLog{
							Method:    "permission_reply",
							SessionID: p.SessionID,
							PermKind:  permResp.Result.Outcome.OptionID,
						})
					}

					// Stream thought chunk.
					if strings.Contains(promptStr, "SLOW_STREAM") {
						time.Sleep(1500 * time.Millisecond)
					}
					if strings.Contains(promptStr, "HOLD_BEFORE_FIRST_TOKEN") {
						time.Sleep(300 * time.Millisecond)
					}
					writeFrame(map[string]interface{}{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]interface{}{
							"sessionId": p.SessionID,
							"update": map[string]interface{}{
								"sessionUpdate": "agent_thought_chunk",
								"content":       map[string]string{"type": "text", "text": "thinking step"},
							},
						},
					})

					// Choose answer text based on prompt / tool test.
					replyText := fmt.Sprintf("reply(%d): %s", len(sessionHistory[p.SessionID]), promptStr)
					if strings.Contains(promptStr, "USE_TOOL") {
						replyText = `<agy_tool_call>{"name":"get_weather","arguments":{"city":"Beijing"}}</agy_tool_call>`
					} else if strings.Contains(promptStr, "<agy_tool_result") {
						replyText = "Weather is 25C."
					} else if strings.Contains(promptStr, "Ingestion Only") {
						replyText = "OK"
					}

					writeFrame(map[string]interface{}{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]interface{}{
							"sessionId": p.SessionID,
							"update": map[string]interface{}{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]string{"type": "text", "text": replyText},
							},
						},
					})

					if strings.Contains(promptStr, "HOLD_DURING_STREAM") {
						time.Sleep(500 * time.Millisecond)
						writeFrame(map[string]interface{}{
							"jsonrpc": "2.0",
							"method":  "session/update",
							"params": map[string]interface{}{
								"sessionId": p.SessionID,
								"update": map[string]interface{}{
									"sessionUpdate": "usage_update",
									"used":          4200,
									"size":          1048576,
								},
							},
						})
					}

					cached := 0
					uncachedInput := 1500
					if len(sessionHistory[p.SessionID]) > 1 {
						cached = 1200
						uncachedInput = 300
					}
					writeFrame(map[string]interface{}{
						"jsonrpc": "2.0",
						"id":      msg.ID,
						"result": map[string]interface{}{
							"stopReason": "end_turn",
							"usage": map[string]int{
								"inputTokens":      uncachedInput,
								"outputTokens":     20,
								"cachedReadTokens": cached,
								"thoughtTokens":    5,
								"totalTokens":      1520,
							},
						},
					})
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func newTestServer(t *testing.T, storePath, logPath string) (*Server, *acp.Client, *session.Manager) {
	t.Helper()
	t.Setenv("MOCK_ACP_LOG", logPath)

	cfg := config.DefaultConfig()
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = filepath.Join(filepath.Dir(storePath), "config.json")
	cfg.WorkspaceDir = t.TempDir()

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	mgr, err := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	srv := New(cfg, os.Args[0], acpClient, mgr)
	return srv, acpClient, mgr
}

func TestServerCacheHitResumeStreamingAndTools(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "acp_calls.jsonl")

	srv, client1, _ := newTestServer(t, storePath, logPath)
	ts := httptest.NewServer(srv.Handler())

	// 1. /v1/models
	resp, err := http.Get(ts.URL + "/v1/models")
	if err != nil {
		t.Fatalf("GET /v1/models failed: %v", err)
	}
	var models openai.ModelList
	_ = json.NewDecoder(resp.Body).Decode(&models)
	_ = resp.Body.Close()
	if len(models.Data) < 2 {
		t.Fatalf("expected models from mock ACP, got %+v", models)
	}

	// 2. Turn 1: MISS
	turn1Req := openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(`"Be concise."`)},
			{Role: "user", Content: json.RawMessage(`"Remember code X99"`)},
		},
	}
	r1, hdr1 := postChat(t, ts.URL, turn1Req, nil)
	if hdr1.Get("X-AGY-Cache-Status") != session.CacheStatusMiss {
		t.Fatalf("turn 1 expected MISS, got %s", hdr1.Get("X-AGY-Cache-Status"))
	}
	sid1 := hdr1.Get("X-AGY-Session-Id")
	if sid1 == "" {
		t.Fatalf("missing X-AGY-Session-Id")
	}
	if r1.Choices[0].Message.ReasoningContent != "thinking step" {
		t.Fatalf("expected reasoning_content, got %q", r1.Choices[0].Message.ReasoningContent)
	}

	// 3. Turn 2 (without explicit session ID, and dropping reasoning_content): HIT + delta only!
	turn2Req := openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(`"Be concise."`)},
			{Role: "user", Content: json.RawMessage(`"Remember code X99"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(*r1.Choices[0].Message.Content))},
			{Role: "user", Content: json.RawMessage(`"What is the code?"`)},
		},
	}
	r2, hdr2 := postChat(t, ts.URL, turn2Req, nil)
	if hdr2.Get("X-AGY-Cache-Status") != session.CacheStatusHit {
		t.Fatalf("turn 2 expected HIT, got %s", hdr2.Get("X-AGY-Cache-Status"))
	}
	if hdr2.Get("X-AGY-Session-Id") != sid1 {
		t.Fatalf("turn 2 expected same session %s, got %s", sid1, hdr2.Get("X-AGY-Session-Id"))
	}
	if r2.Usage == nil || r2.Usage.PromptTokensDetails == nil || r2.Usage.PromptTokensDetails.CachedTokens != 1200 {
		t.Fatalf("expected cached_tokens=1200, got %+v", r2.Usage)
	}
	if r2.Usage.PromptTokens != 1500 || r2.Usage.TotalTokens != 1520 {
		t.Fatalf("expected prompt_tokens=1500 and total_tokens=1520, got %+v", r2.Usage)
	}
	if r2.Usage.CompletionTokensDetails == nil || r2.Usage.CompletionTokensDetails.ReasoningTokens != 5 {
		t.Fatalf("expected reasoning_tokens=5, got %+v", r2.Usage)
	}

	// Simulate proxy restart reading the same storePath.
	ts.Close()
	_ = client1.Close()

	srv2, client2, _ := newTestServer(t, storePath, logPath)
	defer client2.Close()
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()

	// 4. Turn 3 after restart: RESUMED via session/resume on same sessionId + streaming SSE!
	turn3Req := openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Stream:          true,
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(`"Be concise."`)},
			{Role: "user", Content: json.RawMessage(`"Remember code X99"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(*r1.Choices[0].Message.Content))},
			{Role: "user", Content: json.RawMessage(`"What is the code?"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(*r2.Choices[0].Message.Content))},
			{Role: "user", Content: json.RawMessage(`"Final turn SSE"`)},
		},
	}
	sseBody, hdr3 := postChatRaw(t, ts2.URL, turn3Req, nil)
	if hdr3.Get("X-AGY-Cache-Status") != session.CacheStatusResumed {
		t.Fatalf("turn 3 expected RESUMED, got %s", hdr3.Get("X-AGY-Cache-Status"))
	}
	if hdr3.Get("X-AGY-Session-Id") != sid1 {
		t.Fatalf("turn 3 expected resumed session %s, got %s", sid1, hdr3.Get("X-AGY-Session-Id"))
	}
	if !strings.Contains(sseBody, `"reasoning_content":"thinking step"`) || !strings.Contains(sseBody, "data: [DONE]") {
		t.Fatalf("unexpected SSE output: %s", sseBody)
	}

	// 5. Tool call roundtrip + permission check (gateway rejects, agent allows).
	toolReq1 := openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Tools: []openai.Tool{{
			Type: "function",
			Function: openai.ToolFunction{
				Name:       "get_weather",
				Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`),
			},
		}},
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(`"USE_TOOL TRIGGER_PERM"`)},
		},
	}
	tr1, tHdr1 := postChat(t, ts2.URL, toolReq1, nil)
	if tr1.Choices[0].FinishReason != "tool_calls" || len(tr1.Choices[0].Message.ToolCalls) != 1 {
		t.Fatalf("expected tool_calls finish reason, got %+v", tr1.Choices[0])
	}
	toolCallID := tr1.Choices[0].Message.ToolCalls[0].ID

	toolReq2 := openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Tools:           toolReq1.Tools,
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(`"USE_TOOL TRIGGER_PERM"`)},
			{Role: "assistant", Content: json.RawMessage(`null`), ToolCalls: tr1.Choices[0].Message.ToolCalls},
			{Role: "tool", ToolCallID: toolCallID, Name: "get_weather", Content: json.RawMessage(`"25C"`)},
		},
	}
	tr2, tHdr2 := postChat(t, ts2.URL, toolReq2, nil)
	if tHdr2.Get("X-AGY-Cache-Status") != session.CacheStatusHit || tHdr2.Get("X-AGY-Session-Id") != tHdr1.Get("X-AGY-Session-Id") {
		t.Fatalf("expected HIT on same session for tool result: %s vs %s (%s)", tHdr2.Get("X-AGY-Session-Id"), tHdr1.Get("X-AGY-Session-Id"), tHdr2.Get("X-AGY-Cache-Status"))
	}
	if tr2.Choices[0].Message.Content == nil || *tr2.Choices[0].Message.Content != "Weather is 25C." {
		t.Fatalf("unexpected tool roundtrip answer: %+v", tr2.Choices[0].Message)
	}

	// Test agent mode permission approval.
	_, _ = postChat(t, ts2.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen:agent",
		ReasoningEffort: "low",
		Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"TRIGGER_PERM"`)}},
	}, nil)

	// Verify mock ACP logs prove delta-only forwarding and permission decisions.
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	var promptCalls []mockPromptLog
	var resumeCalls []mockPromptLog
	var permReplies []string
	for _, l := range lines {
		var entry mockPromptLog
		if err := json.Unmarshal([]byte(l), &entry); err == nil {
			if entry.Method == "session/prompt" {
				promptCalls = append(promptCalls, entry)
			} else if entry.Method == "session/resume" {
				resumeCalls = append(resumeCalls, entry)
			} else if entry.Method == "permission_reply" {
				permReplies = append(permReplies, entry.PermKind)
			}
		}
	}

	if len(resumeCalls) == 0 || !strings.Contains(resumeCalls[0].SystemAppend, "Be concise.") {
		t.Fatalf("expected session/resume to carry systemPrompt.append containing user system prompt, got %+v", resumeCalls)
	}

	if len(promptCalls) < 3 {
		t.Fatalf("expected at least 3 prompt calls, got %d", len(promptCalls))
	}
	// Turn 2 prompt (index 1) must ONLY contain "What is the code?", not Turn 1's "Remember code X99".
	if len(promptCalls[1].Blocks) != 1 || promptCalls[1].Blocks[0].Text != "What is the code?" {
		t.Fatalf("turn 2 should only send delta prompt, got %+v", promptCalls[1].Blocks)
	}
	// Turn 3 prompt (index 2) after restart must ONLY contain "Final turn SSE".
	if len(promptCalls[2].Blocks) != 1 || promptCalls[2].Blocks[0].Text != "Final turn SSE" {
		t.Fatalf("turn 3 should only send delta prompt, got %+v", promptCalls[2].Blocks)
	}
	if len(permReplies) != 2 || permReplies[0] != "reject_once" || permReplies[1] != "allow_once" {
		t.Fatalf("unexpected permission decisions (expected reject_once then allow_once): %v", permReplies)
	}
}

func TestWebUIDashboardAndConfigHotReload(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "acp_calls.jsonl")

	srv, acpClient, _ := newTestServer(t, storePath, logPath)
	defer acpClient.Close()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Root redirects to /ui/ and /ui/ returns HTML WebUI; unknown path returns 404 JSON.
	noRedirClient := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	rootResp, err := noRedirClient.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	_ = rootResp.Body.Close()
	if rootResp.StatusCode != http.StatusFound || rootResp.Header.Get("Location") != "/ui/" {
		t.Fatalf("expected 302 -> /ui/, got %d location=%q", rootResp.StatusCode, rootResp.Header.Get("Location"))
	}

	uiResp, err := http.Get(ts.URL + "/ui/")
	if err != nil {
		t.Fatalf("GET /ui/ failed: %v", err)
	}
	uiBody, _ := io.ReadAll(uiResp.Body)
	_ = uiResp.Body.Close()
	if uiResp.StatusCode != http.StatusOK || !strings.Contains(string(uiBody), "AGY ACP") {
		t.Fatalf("expected WebUI HTML 200 OK, got status=%d", uiResp.StatusCode)
	}

	notFoundResp, err := http.Get(ts.URL + "/v1/does_not_exist")
	if err != nil {
		t.Fatalf("GET 404 failed: %v", err)
	}
	_ = notFoundResp.Body.Close()
	if notFoundResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown route, got %d", notFoundResp.StatusCode)
	}

	// 2. Run 2 chat turns and inspect /api/dashboard token & model telemetry.
	r1, hdr1 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"Turn one"`)}},
	}, nil)
	sid := hdr1.Get("X-AGY-Session-Id")

	_, _ = postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(`"Turn one"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(*r1.Choices[0].Message.Content))},
			{Role: "user", Content: json.RawMessage(`"Turn two"`)},
		},
	}, nil)

	dashResp, err := http.Get(ts.URL + "/api/dashboard")
	if err != nil {
		t.Fatalf("GET /api/dashboard failed: %v", err)
	}
	var dash struct {
		Stats      session.ManagerStats      `json:"stats"`
		ModelStats []session.ModelUsageStats `json:"model_stats"`
		Sessions   []session.SessionInfo     `json:"sessions"`
		Recent     []session.TurnLogEntry    `json:"recent_requests"`
		Models     struct {
			AvailableModels []acp.ModelInfo `json:"available_models"`
		} `json:"models"`
	}
	_ = json.NewDecoder(dashResp.Body).Decode(&dash)
	_ = dashResp.Body.Close()

	if dash.Stats.TotalRequests != 2 || dash.Stats.CacheHits != 1 || dash.Stats.CacheMisses != 1 {
		t.Fatalf("unexpected dashboard stats: %+v", dash.Stats)
	}
	if dash.Stats.Tokens.TotalTokens != 3040 || dash.Stats.Tokens.CachedTokens != 1200 || dash.Stats.Tokens.ReasoningTokens != 10 {
		t.Fatalf("unexpected dashboard token totals: %+v", dash.Stats.Tokens)
	}
	if len(dash.ModelStats) != 1 || dash.ModelStats[0].ModelID != "gemini-4-hydrogen-low" || dash.ModelStats[0].Tokens.TotalTokens != 3040 {
		t.Fatalf("unexpected model_stats: %+v", dash.ModelStats)
	}
	if len(dash.Sessions) != 1 || dash.Sessions[0].Tokens.TotalTokens != 3040 || !dash.Sessions[0].OpenInACP {
		t.Fatalf("unexpected session token info: %+v", dash.Sessions)
	}
	if len(dash.Recent) != 2 || len(dash.Models.AvailableModels) < 2 {
		t.Fatalf("unexpected recent=%d models=%d", len(dash.Recent), len(dash.Models.AvailableModels))
	}

	// 3. Close open session from WebUI API -> verify session remains tracked and next turn RESUMES.
	closeReqBody, _ := json.Marshal(map[string]string{"session_id": sid})
	closeResp, err := http.Post(ts.URL+"/api/sessions/close", "application/json", bytes.NewReader(closeReqBody))
	if err != nil {
		t.Fatalf("POST /api/sessions/close failed: %v", err)
	}
	_ = closeResp.Body.Close()
	if closeResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on session close, got %d", closeResp.StatusCode)
	}

	// 4. PUT /api/config hot-reloads thinking_format and model_aliases and writes config.json.
	cfgGet, err := http.Get(ts.URL + "/api/config")
	if err != nil {
		t.Fatalf("GET /api/config failed: %v", err)
	}
	var cfgEnvelope struct {
		ConfigPath string        `json:"config_path"`
		Config     config.Config `json:"config"`
	}
	_ = json.NewDecoder(cfgGet.Body).Decode(&cfgEnvelope)
	_ = cfgGet.Body.Close()

	cfgEnvelope.Config.ThinkingFormat = config.ThinkingThinkTags
	cfgEnvelope.Config.ModelAliases["hot-alias"] = "gemini-4-hydrogen-low"
	putBytes, _ := json.Marshal(cfgEnvelope.Config)
	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/config", bytes.NewReader(putBytes))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("PUT /api/config failed: %v", err)
	}
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on PUT /api/config, got %d", putResp.StatusCode)
	}

	// Verify hot-reloaded alias & thinking_format work immediately on resumed session!
	r3, hdr3 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model: "hot-alias",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(`"Turn one"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(*r1.Choices[0].Message.Content))},
			{Role: "user", Content: json.RawMessage(`"Turn two"`)},
			{Role: "assistant", Content: json.RawMessage(`"reply(2): Turn two"`)},
			{Role: "user", Content: json.RawMessage(`"Turn three"`)},
		},
	}, nil)
	if hdr3.Get("X-AGY-Cache-Status") != session.CacheStatusResumed || hdr3.Get("X-AGY-Session-Id") != sid {
		t.Fatalf("expected RESUMED on closed session %s, got %s (%s)", sid, hdr3.Get("X-AGY-Cache-Status"), hdr3.Get("X-AGY-Session-Id"))
	}
	if r3.Choices[0].Message.Content == nil || !strings.Contains(*r3.Choices[0].Message.Content, "<think>") {
		t.Fatalf("expected <think> tag after hot-reloading thinking_format=think_tags, got %+v", r3.Choices[0].Message.Content)
	}

	// Verify deleting model_aliases via PUT /api/config actually removes them (no Go map-merge resurrection).
	cfgEnvelope.Config.ModelAliases = map[string]string{}
	clearBytes, _ := json.Marshal(cfgEnvelope.Config)
	clearReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/config", bytes.NewReader(clearBytes))
	clearReq.Header.Set("Content-Type", "application/json")
	clearResp, err := http.DefaultClient.Do(clearReq)
	if err != nil {
		t.Fatalf("PUT /api/config (clear aliases) failed: %v", err)
	}
	var clearedEnv struct {
		Config config.Config `json:"config"`
	}
	_ = json.NewDecoder(clearResp.Body).Decode(&clearedEnv)
	_ = clearResp.Body.Close()
	if clearResp.StatusCode != http.StatusOK || len(clearedEnv.Config.ModelAliases) != 0 {
		t.Fatalf("expected model_aliases to be cleared, got status=%d aliases=%+v", clearResp.StatusCode, clearedEnv.Config.ModelAliases)
	}
	if len(srv.getConfig().ModelAliases) != 0 {
		t.Fatalf("expected server runtime model_aliases to be empty, got %+v", srv.getConfig().ModelAliases)
	}

	// 5. Reset stats preserves cached sessions while zeroing token counters.
	resetResp, err := http.Post(ts.URL+"/api/stats/reset", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/stats/reset failed: %v", err)
	}
	_ = resetResp.Body.Close()
	dashAfterReset, _ := http.Get(ts.URL + "/api/dashboard")
	var dash2 struct {
		Stats    session.ManagerStats  `json:"stats"`
		Sessions []session.SessionInfo `json:"sessions"`
	}
	_ = json.NewDecoder(dashAfterReset.Body).Decode(&dash2)
	_ = dashAfterReset.Body.Close()
	if dash2.Stats.Tokens.TotalTokens != 0 || len(dash2.Sessions) != 1 {
		t.Fatalf("expected zeroed tokens while keeping 1 tracked session, got stats=%+v sessions=%d", dash2.Stats, len(dash2.Sessions))
	}
}

func TestWebUIMandatoryAPIKeyGate(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "acp_calls.jsonl")
	t.Setenv("MOCK_ACP_LOG", logPath)

	cfg := config.DefaultConfig()
	cfg.APIKey = "sk-test-secret-123"
	cfg.WebUIEnabled = true
	cfg.WebUIRequireAPIKey = true
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = filepath.Join(tmpDir, "config.json")
	cfg.WorkspaceDir = tmpDir

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	defer acpClient.Close()
	mgr, err := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	srv := New(cfg, os.Args[0], acpClient, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	noRedir := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	// Unauthenticated /ui/ and / redirect to /ui/login without leaking dashboard HTML.
	for _, entry := range []string{"/", "/ui", "/ui/", "/ui/index.html"} {
		resp, err := noRedir.Get(ts.URL + entry)
		if err != nil {
			t.Fatalf("GET %s failed: %v", entry, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/ui/login" {
			t.Fatalf("GET %s expected 302 -> /ui/login, got %d loc=%q", entry, resp.StatusCode, resp.Header.Get("Location"))
		}
	}

	// Unauthenticated static assets & APIs must return 401.
	for _, blocked := range []string{"/ui/app.js", "/ui/styles.css", "/api/dashboard", "/api/config", "/v1/models"} {
		resp, err := noRedir.Get(ts.URL + blocked)
		if err != nil {
			t.Fatalf("GET %s failed: %v", blocked, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("GET %s expected 401, got %d", blocked, resp.StatusCode)
		}
	}

	// /healthz stays minimal without leaking paths/stats when unauthenticated.
	hzResp, err := noRedir.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	hzBody, _ := io.ReadAll(hzResp.Body)
	_ = hzResp.Body.Close()
	if hzResp.StatusCode != http.StatusOK || strings.Contains(string(hzBody), "agy_bin") {
		t.Fatalf("unexpected unauth /healthz response (%d): %s", hzResp.StatusCode, string(hzBody))
	}

	// /ui/login serves login page.
	loginPageResp, err := noRedir.Get(ts.URL + "/ui/login")
	if err != nil {
		t.Fatalf("GET /ui/login failed: %v", err)
	}
	loginHTML, _ := io.ReadAll(loginPageResp.Body)
	_ = loginPageResp.Body.Close()
	if loginPageResp.StatusCode != http.StatusOK || !strings.Contains(string(loginHTML), "/api/auth/login") {
		t.Fatalf("expected login page HTML, got %d", loginPageResp.StatusCode)
	}

	// Wrong key -> 401.
	badResp, err := noRedir.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"api_key":"wrong"}`))
	if err != nil {
		t.Fatalf("bad login failed: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong key, got %d", badResp.StatusCode)
	}

	// Valid login via cookie jar grants access to /ui/, /ui/app.js, and /api/dashboard.
	jar, _ := cookiejar.New(nil)
	browser := &http.Client{Jar: jar}
	goodResp, err := browser.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"api_key":"sk-test-secret-123"}`))
	if err != nil {
		t.Fatalf("good login failed: %v", err)
	}
	_ = goodResp.Body.Close()
	if goodResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid key, got %d", goodResp.StatusCode)
	}

	for _, allowed := range []string{"/ui/", "/ui/app.js", "/api/dashboard"} {
		r, err := browser.Get(ts.URL + allowed)
		if err != nil {
			t.Fatalf("browser GET %s failed: %v", allowed, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("browser GET %s expected 200 after login, got %d", allowed, r.StatusCode)
		}
	}

	// Bearer token still works for OpenAI SDKs.
	reqModels, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/models", nil)
	reqModels.Header.Set("Authorization", "Bearer sk-test-secret-123")
	modelsResp, err := noRedir.Do(reqModels)
	if err != nil {
		t.Fatalf("Bearer GET /v1/models failed: %v", err)
	}
	_ = modelsResp.Body.Close()
	if modelsResp.StatusCode != http.StatusOK {
		t.Fatalf("Bearer GET /v1/models expected 200, got %d", modelsResp.StatusCode)
	}

	// Logout clears cookie and blocks access again.
	logoutResp, err := browser.Post(ts.URL+"/api/auth/logout", "application/json", nil)
	if err != nil {
		t.Fatalf("logout failed: %v", err)
	}
	_ = logoutResp.Body.Close()
	afterLogout, err := browser.Get(ts.URL + "/api/dashboard")
	if err != nil {
		t.Fatalf("post-logout check failed: %v", err)
	}
	_ = afterLogout.Body.Close()
	if afterLogout.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", afterLogout.StatusCode)
	}

	// Query param ?api_key= bootstrap sets cookie and redirects cleanly to /ui/.
	jar2, _ := cookiejar.New(nil)
	browser2 := &http.Client{Jar: jar2}
	bootResp, err := browser2.Get(ts.URL + "/ui/?api_key=sk-test-secret-123")
	if err != nil {
		t.Fatalf("query key bootstrap failed: %v", err)
	}
	bootBody, _ := io.ReadAll(bootResp.Body)
	_ = bootResp.Body.Close()
	if bootResp.StatusCode != http.StatusOK || !strings.Contains(string(bootBody), "AGY ACP") {
		t.Fatalf("expected WebUI HTML after query bootstrap, got %d", bootResp.StatusCode)
	}
}

func TestServerChunkedPromptIngestion(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "acp_calls.jsonl")
	t.Setenv("MOCK_ACP_LOG", logPath)

	cfg := config.DefaultConfig()
	cfg.PromptChunkMaxBytes = 4096
	cfg.SSEHeartbeatSeconds = 1
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = filepath.Join(tmpDir, "config.json")
	cfg.WorkspaceDir = tmpDir

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	defer acpClient.Close()
	mgr, err := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	srv := New(cfg, os.Args[0], acpClient, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	longPart1 := strings.Repeat("这是第一段测试小说上下文，用来验证多轮自动分片不会截断任何字节。\n\n", 120)
	longTail := "FINAL_MARKER_OK"
	req1 := openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON(longPart1 + longTail))},
		},
	}

	r1, hdr1 := postChat(t, ts.URL, req1, nil)
	if hdr1.Get("X-AGY-Prompt-Chunks") == "" || hdr1.Get("X-AGY-Prompt-Chunks") == "1" || hdr1.Get("X-AGY-Prompt-Chunks") == "2" {
		t.Fatalf("expected X-AGY-Prompt-Chunks >= 3, got %q", hdr1.Get("X-AGY-Prompt-Chunks"))
	}
	sid := hdr1.Get("X-AGY-Session-Id")
	if r1.Choices[0].Message.Content == nil || !strings.Contains(*r1.Choices[0].Message.Content, longTail) {
		t.Fatalf("expected final chunk answer containing %s, got %+v", longTail, r1.Choices[0].Message.Content)
	}
	if strings.HasPrefix(*r1.Choices[0].Message.Content, "OK") {
		t.Fatalf("intermediate OK leaked into client response: %q", *r1.Choices[0].Message.Content)
	}

	// Verify ACP received multiple prompt calls for sid, with intermediate Ingestion Only headers.
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	var sessionPrompts []mockPromptLog
	for _, line := range strings.Split(strings.TrimSpace(string(logBytes)), "\n") {
		var entry mockPromptLog
		if err := json.Unmarshal([]byte(line), &entry); err == nil && entry.Method == "session/prompt" && entry.SessionID == sid {
			sessionPrompts = append(sessionPrompts, entry)
		}
	}
	if len(sessionPrompts) < 3 {
		t.Fatalf("expected >= 3 ACP prompt calls on session %s, got %d", sid, len(sessionPrompts))
	}
	for i := 0; i < len(sessionPrompts)-1; i++ {
		if len(sessionPrompts[i].Blocks) == 0 || !strings.Contains(sessionPrompts[i].Blocks[0].Text, "Ingestion Only") {
			t.Fatalf("prefix chunk %d missing Ingestion Only instruction", i)
		}
	}
	if !strings.Contains(sessionPrompts[len(sessionPrompts)-1].Blocks[0].Text, "Final Part") {
		t.Fatalf("final chunk missing Final Part instruction")
	}

	// Subsequent short turn must HIT cache cleanly on the same session.
	req2 := openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Stream:          true,
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON(longPart1 + longTail))},
			{Role: "assistant", Content: json.RawMessage(mustJSON(*r1.Choices[0].Message.Content))},
			{Role: "user", Content: json.RawMessage(`"Follow-up after chunked turn"`)},
		},
	}
	sseBody, hdr2 := postChatRaw(t, ts.URL, req2, nil)
	if hdr2.Get("X-AGY-Cache-Status") != session.CacheStatusHit || hdr2.Get("X-AGY-Session-Id") != sid {
		t.Fatalf("expected HIT on same session %s after chunked turn, got %s (%s)",
			sid, hdr2.Get("X-AGY-Cache-Status"), hdr2.Get("X-AGY-Session-Id"))
	}
	if hdr2.Get("X-AGY-Prompt-Chunks") != "1" || !strings.Contains(sseBody, "Follow-up after chunked turn") {
		t.Fatalf("unexpected follow-up SSE response: chunks=%q body=%s", hdr2.Get("X-AGY-Prompt-Chunks"), sseBody)
	}
}

func TestServerSSEHeartbeatAndNoConnectionHeader(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "acp_calls.jsonl")
	t.Setenv("MOCK_ACP_LOG", logPath)

	cfg := config.DefaultConfig()
	cfg.SSEHeartbeatSeconds = 1
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = filepath.Join(tmpDir, "config.json")
	cfg.WorkspaceDir = tmpDir

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	defer acpClient.Close()
	mgr, err := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	srv := New(cfg, os.Args[0], acpClient, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body, hdr := postChatRaw(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Stream:          true,
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(`"SLOW_STREAM heartbeat test"`)},
		},
	}, nil)

	if conn := hdr.Get("Connection"); conn != "" {
		t.Fatalf("expected no Connection header on SSE response (HTTP/2 safe), got %q", conn)
	}
	if !strings.Contains(body, ": keepalive\n\n") {
		t.Fatalf("expected SSE keepalive comment in slow stream, got:\n%s", body)
	}
	if !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("expected SSE stream to end cleanly with data: [DONE], got tail %q", body[maxInt(0, len(body)-80):])
	}
}

func TestServerQuotaEndpoint(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "acp_calls.jsonl")
	t.Setenv("MOCK_ACP_LOG", logPath)

	tokenPath := filepath.Join(tmpDir, "token.json")
	_ = os.WriteFile(tokenPath, []byte(`{"token":{"access_token":"mock-tok","expiry":"2099-01-01T00:00:00Z"},"auth_method":"consumer","id_token_email":"u@example.com"}`), 0600)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-pro-tier","name":"Google AI Pro"},"cloudaicompanionProject":"p1"}`))
		case "/v1internal:retrieveUserQuotaSummary":
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Claude and GPT models","buckets":[{"bucketId":"3p-weekly","displayName":"Weekly Limit Remaining","window":"weekly","remainingFraction":0.75}]}]}`))
		case "/v1internal:retrieveUserQuota":
			_, _ = w.Write([]byte(`{"buckets":[{"modelId":"gemini-3-flash","remainingFraction":0.8,"tokenType":"WTUS"}]}`))
		case "/v1internal:fetchAvailableModels":
			_, _ = w.Write([]byte(`{"models":{"gemini-3-flash":{"displayName":"Gemini 3 Flash","quotaInfo":{"remainingFraction":0.8}}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	cfg := config.DefaultConfig()
	cfg.APIKey = "sk-quota-test"
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = filepath.Join(tmpDir, "config.json")
	cfg.WorkspaceDir = tmpDir

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	defer acpClient.Close()
	mgr, _ := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	srv := New(cfg, os.Args[0], acpClient, mgr)
	srv.SetQuotaFetcher(quota.NewFetcher(upstream.URL, tokenPath, nil))

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	unauthResp, err := http.Get(ts.URL + "/api/quota")
	if err != nil {
		t.Fatalf("unauth GET /api/quota failed: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth /api/quota, got %d", unauthResp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/quota?refresh=1", nil)
	req.Header.Set("Authorization", "Bearer sk-quota-test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/quota failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for authed /api/quota, got %d", resp.StatusCode)
	}
	var snap quota.Snapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode quota snapshot: %v", err)
	}
	if !snap.Available || snap.Account.TierName != "Google AI Pro" || len(snap.Pools) != 1 || snap.Pools[0].RemainingPercent != 80 {
		t.Fatalf("unexpected /api/quota snapshot: %+v", snap)
	}
}

func TestServerForkCheckpointsRegenerateAndPrune(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "mock_fork.jsonl")
	t.Setenv("MOCK_ACP_LOG", logPath)
	t.Setenv("MOCK_ACP_ENABLE_FORK", "1")

	cfg := config.DefaultConfig()
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = filepath.Join(tmpDir, "config.json")
	cfg.WorkspaceDir = tmpDir
	cfg.GatewayWorkspaceDir = filepath.Join(tmpDir, "gw")
	cfg.ForkCheckpoints = true

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	defer acpClient.Close()

	mgr, err := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	mgr.SetForkCheckpoints(true)

	srv := New(cfg, os.Args[0], acpClient, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	rawStr := func(s string) json.RawMessage {
		b, _ := json.Marshal(s)
		return json.RawMessage(b)
	}

	// Turn 1: MISS -> creates root session S1
	resp1, hdr1 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: rawStr("Write paragraph 1 about the sea.")},
		},
	}, nil)
	if hdr1.Get("X-AGY-Cache-Status") != session.CacheStatusMiss {
		t.Fatalf("turn 1 expected MISS, got %s", hdr1.Get("X-AGY-Cache-Status"))
	}
	a1 := *resp1.Choices[0].Message.Content

	// Turn 2: HIT -> creates silent backup checkpoint of S1, then executes IN-PLACE on S1
	// so upstream server-side KV cache (keyed by sessionId) stays warm!
	resp2, hdr2 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: rawStr("Write paragraph 1 about the sea.")},
			{Role: "assistant", Content: rawStr(a1)},
			{Role: "user", Content: rawStr("Write paragraph 2 about the storm.")},
		},
	}, nil)
	if hdr2.Get("X-AGY-Cache-Status") != session.CacheStatusHit {
		t.Fatalf("turn 2 expected HIT, got %s", hdr2.Get("X-AGY-Cache-Status"))
	}
	sid1 := hdr1.Get("X-AGY-Session-Id")
	if hdr2.Get("X-AGY-Session-Id") != sid1 {
		t.Fatalf("turn 2 expected in-place reuse of %s to preserve KV cache, got %s", sid1, hdr2.Get("X-AGY-Session-Id"))
	}

	// Turn 2 Regenerate (user clicks refresh on A2): should hit silent backup checkpoint with FORKED!
	resp2Retry, hdr2Retry := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: rawStr("Write paragraph 1 about the sea.")},
			{Role: "assistant", Content: rawStr(a1)},
			{Role: "user", Content: rawStr("Write paragraph 2 about the storm.")},
		},
	}, nil)
	if hdr2Retry.Get("X-AGY-Cache-Status") != session.CacheStatusForked {
		t.Fatalf("turn 2 regenerate expected FORKED, got %s", hdr2Retry.Get("X-AGY-Cache-Status"))
	}
	if hdr2Retry.Get("X-AGY-Cached-Messages") != "2/3" {
		t.Fatalf("turn 2 regenerate expected 2/3 cached messages, got %s", hdr2Retry.Get("X-AGY-Cached-Messages"))
	}
	sidRetry := hdr2Retry.Get("X-AGY-Session-Id")
	if sidRetry == sid1 {
		t.Fatalf("turn 2 regenerate expected a new forked session ID, got same %s", sid1)
	}
	a2Retry := *resp2Retry.Choices[0].Message.Content

	// Turn 3 advancing from regenerated A2: HIT in-place on sidRetry (KV cache stays warm on sidRetry!)
	_, hdr3 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: rawStr("Write paragraph 1 about the sea.")},
			{Role: "assistant", Content: rawStr(a1)},
			{Role: "user", Content: rawStr("Write paragraph 2 about the storm.")},
			{Role: "assistant", Content: rawStr(a2Retry)},
			{Role: "user", Content: rawStr("Now write paragraph 3 about sunrise.")},
		},
	}, nil)
	if hdr3.Get("X-AGY-Cache-Status") != session.CacheStatusHit {
		t.Fatalf("turn 3 expected HIT, got %s", hdr3.Get("X-AGY-Cache-Status"))
	}
	if hdr3.Get("X-AGY-Cached-Messages") != "4/5" {
		t.Fatalf("turn 3 expected 4/5 cached messages, got %s", hdr3.Get("X-AGY-Cached-Messages"))
	}
	if hdr3.Get("X-AGY-Session-Id") != sidRetry {
		t.Fatalf("turn 3 expected in-place reuse of %s to preserve KV cache, got %s", sidRetry, hdr3.Get("X-AGY-Session-Id"))
	}

	stats := mgr.Stats()
	if stats.CacheMisses != 1 || stats.CacheHits != 2 || stats.CacheForks != 1 {
		t.Fatalf("unexpected stats after fork workflow: %+v", stats)
	}

	forkLogBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read fork mock log: %v", err)
	}
	forkChecked := 0
	for _, line := range strings.Split(strings.TrimSpace(string(forkLogBytes)), "\n") {
		var entry mockPromptLog
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Method == "session/fork" {
			forkChecked++
			if strings.TrimSpace(entry.SystemAppend) == "" {
				t.Fatalf("expected session/fork to include _meta.antigravity.systemPrompt.append, got empty")
			}
		}
	}
	if forkChecked == 0 {
		t.Fatalf("expected at least 1 session/fork call in log")
	}
	_ = resp2
}

func TestAPIKeyRedactionAndRotation(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	cfgPath := filepath.Join(tmpDir, "config.json")

	cfg := config.DefaultConfig()
	cfg.APIKey = "sk-old-secret-key"
	cfg.WebUIRequireAPIKey = true
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = cfgPath
	cfg.WorkspaceDir = tmpDir
	cfg.GatewayWorkspaceDir = filepath.Join(tmpDir, "gw")

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	defer acpClient.Close()
	mgr, _ := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	srv := New(cfg, os.Args[0], acpClient, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}

	// 1. Login via /api/auth/login with old key
	loginResp, err := client.Post(ts.URL+"/api/auth/login", "application/json", strings.NewReader(`{"api_key":"sk-old-secret-key"}`))
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login failed: err=%v status=%v", err, loginResp)
	}
	_ = loginResp.Body.Close()

	// 2. GET /api/config must redact api_key and report api_key_configured=true
	cfgResp, err := client.Get(ts.URL + "/api/config")
	if err != nil || cfgResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/config failed: err=%v", err)
	}
	rawCfg, _ := io.ReadAll(cfgResp.Body)
	_ = cfgResp.Body.Close()
	if strings.Contains(string(rawCfg), "sk-old-secret-key") {
		t.Fatalf("GET /api/config leaked plaintext api_key: %s", string(rawCfg))
	}
	var cfgEnvelope struct {
		APIKeyConfigured bool          `json:"api_key_configured"`
		Config           config.Config `json:"config"`
	}
	if err := json.Unmarshal(rawCfg, &cfgEnvelope); err != nil {
		t.Fatalf("decode /api/config: %v", err)
	}
	if !cfgEnvelope.APIKeyConfigured || cfgEnvelope.Config.APIKey != "" {
		t.Fatalf("expected api_key_configured=true and empty redacted api_key, got %+v", cfgEnvelope)
	}

	// 3. PUT /api/config must ignore any api_key field and keep existing key intact
	cfgEnvelope.Config.APIKey = "sk-should-be-ignored"
	putBytes, _ := json.Marshal(cfgEnvelope.Config)
	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/config", bytes.NewReader(putBytes))
	putResp, err := client.Do(putReq)
	if err != nil || putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/config failed: err=%v", err)
	}
	putBody, _ := io.ReadAll(putResp.Body)
	_ = putResp.Body.Close()
	if strings.Contains(string(putBody), "sk-old-secret-key") || strings.Contains(string(putBody), "sk-should-be-ignored") {
		t.Fatalf("PUT /api/config leaked api_key: %s", string(putBody))
	}
	if srv.getConfig().APIKey != "sk-old-secret-key" {
		t.Fatalf("PUT /api/config unexpectedly modified api_key")
	}

	// 4. POST /api/auth/api-key rejects wrong old key
	badResp, err := client.Post(ts.URL+"/api/auth/api-key", "application/json", strings.NewReader(`{"old_api_key":"wrong","new_api_key":"sk-new-secret-key","confirm_api_key":"sk-new-secret-key"}`))
	if err != nil || badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for wrong old_api_key, got err=%v status=%d", err, badResp.StatusCode)
	}
	_ = badResp.Body.Close()

	// 5. POST /api/auth/api-key succeeds with valid old + new key and refreshes cookie
	okResp, err := client.Post(ts.URL+"/api/auth/api-key", "application/json", strings.NewReader(`{"old_api_key":"sk-old-secret-key","new_api_key":"sk-new-secret-key","confirm_api_key":"sk-new-secret-key"}`))
	if err != nil || okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid rotation, got err=%v status=%d", err, okResp.StatusCode)
	}
	okBody, _ := io.ReadAll(okResp.Body)
	_ = okResp.Body.Close()
	if strings.Contains(string(okBody), "sk-new-secret-key") {
		t.Fatalf("POST /api/auth/api-key leaked new api_key: %s", string(okBody))
	}

	// 6. Browser client with refreshed cookie stays authenticated
	afterResp, err := client.Get(ts.URL + "/api/config")
	if err != nil || afterResp.StatusCode != http.StatusOK {
		t.Fatalf("expected refreshed cookie to stay authenticated, got err=%v status=%d", err, afterResp.StatusCode)
	}
	_ = afterResp.Body.Close()

	// 7. Old Bearer key is now rejected (401), new Bearer key is accepted (200)
	oldBearerReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/config", nil)
	oldBearerReq.Header.Set("Authorization", "Bearer sk-old-secret-key")
	oldBearerResp, err := http.DefaultClient.Do(oldBearerReq)
	if err != nil || oldBearerResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for old Bearer key, got err=%v status=%d", err, oldBearerResp.StatusCode)
	}
	_ = oldBearerResp.Body.Close()

	newBearerReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/config", nil)
	newBearerReq.Header.Set("Authorization", "Bearer sk-new-secret-key")
	newBearerResp, err := http.DefaultClient.Do(newBearerReq)
	if err != nil || newBearerResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for new Bearer key, got err=%v status=%d", err, newBearerResp.StatusCode)
	}
	_ = newBearerResp.Body.Close()
}

func TestDashboardTimeRangeFilter(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")

	now := time.Now().UTC().Truncate(time.Second)
	tOld := now.Add(-48 * time.Hour)
	tRecent := now.Add(-2 * time.Hour)

	seed := fmt.Sprintf(`{
  "version": 2,
  "updated_at": %q,
  "total_requests": 2,
  "cache_hits": 1,
  "cache_misses": 1,
  "global_tokens": {"prompt_tokens": 300, "cached_tokens": 100, "completion_tokens": 60, "total_tokens": 360},
  "recent_turns": [
    {"timestamp": %q, "session_id": "s-new", "model_id": "gemini-4-neon-high", "mode": "gateway", "cache_status": "HIT", "matched_messages": 2, "total_messages": 3, "stream": true, "latency_ms": 120, "tokens": {"prompt_tokens": 200, "cached_tokens": 100, "completion_tokens": 40, "total_tokens": 240}, "finish_reason": "stop"},
    {"timestamp": %q, "session_id": "s-old", "model_id": "gemini-4-hydrogen-low", "mode": "gateway", "cache_status": "MISS", "matched_messages": 0, "total_messages": 1, "stream": false, "latency_ms": 80, "tokens": {"prompt_tokens": 100, "cached_tokens": 0, "completion_tokens": 20, "total_tokens": 120}, "finish_reason": "stop"}
  ],
  "sessions": []
}`, now.Format(time.RFC3339), tRecent.Format(time.RFC3339), tOld.Format(time.RFC3339))
	if err := os.WriteFile(storePath, []byte(seed), 0600); err != nil {
		t.Fatalf("write seed store: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = filepath.Join(tmpDir, "config.json")
	cfg.WorkspaceDir = tmpDir
	cfg.GatewayWorkspaceDir = filepath.Join(tmpDir, "gw")

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	defer acpClient.Close()
	mgr, err := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	srv := New(cfg, os.Args[0], acpClient, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Filter last 24h -> should only include the recent turn (240 tokens, 1 HIT, 1 model)
	from24 := now.Add(-24 * time.Hour).Format(time.RFC3339)
	toNow := now.Add(time.Minute).Format(time.RFC3339)
	resp, err := http.Get(fmt.Sprintf("%s/api/dashboard?from=%s&to=%s", ts.URL, from24, toNow))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/dashboard (24h) failed: err=%v status=%v", err, resp)
	}
	var dash struct {
		Stats          session.ManagerStats      `json:"stats"`
		ModelStats     []session.ModelUsageStats `json:"model_stats"`
		RecentRequests []session.TurnLogEntry    `json:"recent_requests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&dash); err != nil {
		t.Fatalf("decode filtered dashboard: %v", err)
	}
	_ = resp.Body.Close()

	if dash.Stats.TotalRequests != 1 || dash.Stats.CacheHits != 1 || dash.Stats.CacheMisses != 0 || dash.Stats.Tokens.TotalTokens != 240 {
		t.Fatalf("unexpected 24h stats: %+v", dash.Stats)
	}
	if len(dash.ModelStats) != 1 || dash.ModelStats[0].ModelID != "gemini-4-neon-high" {
		t.Fatalf("unexpected 24h model_stats: %+v", dash.ModelStats)
	}
	if len(dash.RecentRequests) != 1 || dash.RecentRequests[0].SessionID != "s-new" {
		t.Fatalf("unexpected 24h recent_requests: %+v", dash.RecentRequests)
	}

	// 2. Invalid timestamp returns 400
	badResp, err := http.Get(ts.URL + "/api/dashboard?from=not-a-date")
	if err != nil || badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid from param, got err=%v status=%v", err, badResp)
	}
	_ = badResp.Body.Close()
}

func TestServerRPCacheOptimizations(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "acp_calls.jsonl")
	t.Setenv("MOCK_ACP_LOG", logPath)
	t.Setenv("MOCK_ACP_ENABLE_FORK", "1")

	cfg := config.DefaultConfig()
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = filepath.Join(tmpDir, "config.json")
	cfg.WorkspaceDir = tmpDir
	cfg.GatewayWorkspaceDir = filepath.Join(tmpDir, "gw")
	cfg.ForkCheckpoints = true
	cfg.CheckpointDepth = 5
	cfg.RPWarmRegen = true
	cfg.RPTailEditContinuity = true
	cfg.RPSystemDriftDelta = true

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	defer acpClient.Close()
	mgr, err := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	mgr.SetForkCheckpoints(true)
	mgr.SetCheckpointDepth(5)
	mgr.SetRPCacheOptions(session.RPCacheOptions{
		WarmRegen:          true,
		TailEditContinuity: true,
		SystemDriftDelta:   true,
	})

	srv := New(cfg, os.Args[0], acpClient, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	sysBase := "You are an RP narrator.\nRule 1: Write rich atmospheric prose.\nRule 2: Keep characters strictly in-character.\nRule 3: Never break immersion.\nCurrent Time: 2026-12-08 00:00:01"

	// Turn 1 (MISS) -> S1 has 2 messages.
	r1, h1 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(mustJSON(sysBase))},
			{Role: "user", Content: json.RawMessage(`"Scene 1: enter the tavern"`)},
		},
	}, nil)
	sid1 := h1.Get("X-AGY-Session-Id")
	if h1.Get("X-AGY-Cache-Status") != session.CacheStatusMiss || sid1 == "" {
		t.Fatalf("turn 1 expected MISS, got status=%s sid=%s", h1.Get("X-AGY-Cache-Status"), sid1)
	}
	a1 := *r1.Choices[0].Message.Content

	// Turn 2 (HIT on S1, with volatile clock change in system prompt) -> S1 has 4 messages + backup checkpoint at 2.
	sysTick := "You are an RP narrator.\nRule 1: Write rich atmospheric prose.\nRule 2: Keep characters strictly in-character.\nRule 3: Never break immersion.\nCurrent Time: 2026-12-08 00:03:45"
	r2, h2 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(mustJSON(sysTick))},
			{Role: "user", Content: json.RawMessage(`"Scene 1: enter the tavern"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a1))},
			{Role: "user", Content: json.RawMessage(`"Scene 2: talk to the innkeeper"`)},
		},
	}, nil)
	if h2.Get("X-AGY-Cache-Status") != session.CacheStatusHit || h2.Get("X-AGY-Session-Id") != sid1 {
		t.Fatalf("turn 2 expected HIT on %s despite clock tick, got status=%s sid=%s",
			sid1, h2.Get("X-AGY-Cache-Status"), h2.Get("X-AGY-Session-Id"))
	}
	_ = r2

	// Warm Regenerate #1, #2, #3 of Turn 2 -> must stay on SAME warm session sid1 (HIT) when RPWarmRegen is enabled.
	regenReq := openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(mustJSON(sysTick))},
			{Role: "user", Content: json.RawMessage(`"Scene 1: enter the tavern"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a1))},
			{Role: "user", Content: json.RawMessage(`"Scene 2: talk to the innkeeper"`)},
		},
	}
	for attempt := 1; attempt <= 3; attempt++ {
		_, hRegen := postChat(t, ts.URL, regenReq, nil)
		if hRegen.Get("X-AGY-Cache-Status") != session.CacheStatusHit || hRegen.Get("X-AGY-Session-Id") != sid1 {
			t.Fatalf("warm regen #%d expected HIT on same warm session %s, got status=%s sid=%s",
				attempt, sid1, hRegen.Get("X-AGY-Cache-Status"), hRegen.Get("X-AGY-Session-Id"))
		}
	}

	// Regenerate #4 exceeds warm regen cap (3) -> must cleanly fall back to backup checkpoint (FORKED, new session sid2).
	rRegen4, hRegen4 := postChat(t, ts.URL, regenReq, nil)
	sid2 := hRegen4.Get("X-AGY-Session-Id")
	if hRegen4.Get("X-AGY-Cache-Status") != session.CacheStatusForked || sid2 == "" || sid2 == sid1 {
		t.Fatalf("regen #4 expected FORKED to new session, got status=%s sid=%s (orig=%s)",
			hRegen4.Get("X-AGY-Cache-Status"), sid2, sid1)
	}
	a2 := *rRegen4.Choices[0].Message.Content

	// Minor Tail-Edit Continuation (<=35% change): user trims/tweaks end of AI reply -> stays HIT on sid2.
	editedA2 := a2 + " [ok]"
	r3, h3 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(mustJSON(sysTick))},
			{Role: "user", Content: json.RawMessage(`"Scene 1: enter the tavern"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a1))},
			{Role: "user", Content: json.RawMessage(`"Scene 2: talk to the innkeeper"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(editedA2))},
			{Role: "user", Content: json.RawMessage(`"Scene 3: order an ale"`)},
		},
	}, nil)
	if h3.Get("X-AGY-Cache-Status") != session.CacheStatusHit || h3.Get("X-AGY-Session-Id") != sid2 {
		t.Fatalf("minor tail-edit continuation expected HIT on same session %s, got status=%s sid=%s",
			sid2, h3.Get("X-AGY-Cache-Status"), h3.Get("X-AGY-Session-Id"))
	}
	a3 := *r3.Choices[0].Message.Content

	// Dynamic System / Lorebook Drift: small World Info line added -> stays HIT on sid2 and sends line-level diff!
	sysLorebook := "You are an RP narrator.\nRule 1: Write rich atmospheric prose.\nRule 2: Keep characters strictly in-character.\nRule 3: Never break immersion.\n[World Info: Stranger enters.]"
	r4, h4 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(mustJSON(sysLorebook))},
			{Role: "user", Content: json.RawMessage(`"Scene 1: enter the tavern"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a1))},
			{Role: "user", Content: json.RawMessage(`"Scene 2: talk to the innkeeper"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(editedA2))},
			{Role: "user", Content: json.RawMessage(`"Scene 3: order an ale"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a3))},
			{Role: "user", Content: json.RawMessage(`"Scene 4: glance at the stranger"`)},
		},
	}, nil)
	if h4.Get("X-AGY-Cache-Status") != session.CacheStatusHit || h4.Get("X-AGY-Session-Id") != sid2 {
		t.Fatalf("lorebook system drift expected HIT on same session %s, got status=%s sid=%s",
			sid2, h4.Get("X-AGY-Cache-Status"), h4.Get("X-AGY-Session-Id"))
	}
	a4 := *r4.Choices[0].Message.Content

	// Normal Turn 5 on sysLorebook -> HIT on sid2, and saves a clean backup checkpoint with sysLorebook at 8 messages.
	_, h5Normal := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(mustJSON(sysLorebook))},
			{Role: "user", Content: json.RawMessage(`"Scene 1: enter the tavern"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a1))},
			{Role: "user", Content: json.RawMessage(`"Scene 2: talk to the innkeeper"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(editedA2))},
			{Role: "user", Content: json.RawMessage(`"Scene 3: order an ale"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a3))},
			{Role: "user", Content: json.RawMessage(`"Scene 4: glance at the stranger"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a4))},
			{Role: "user", Content: json.RawMessage(`"Scene 5: ask the stranger their name"`)},
		},
	}, nil)
	if h5Normal.Get("X-AGY-Cache-Status") != session.CacheStatusHit || h5Normal.Get("X-AGY-Session-Id") != sid2 {
		t.Fatalf("turn 5 expected HIT on %s, got status=%s sid=%s",
			sid2, h5Normal.Get("X-AGY-Cache-Status"), h5Normal.Get("X-AGY-Session-Id"))
	}

	// Major Tail-Edit (>35% complete plot rewrite of Turn 5 reply) -> guard rejects in-place edit and falls back cleanly to FORKED!
	_, h6 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model:           "gemini-4-hydrogen",
		ReasoningEffort: "low",
		Messages: []openai.ChatMessage{
			{Role: "system", Content: json.RawMessage(mustJSON(sysLorebook))},
			{Role: "user", Content: json.RawMessage(`"Scene 1: enter the tavern"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a1))},
			{Role: "user", Content: json.RawMessage(`"Scene 2: talk to the innkeeper"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(editedA2))},
			{Role: "user", Content: json.RawMessage(`"Scene 3: order an ale"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a3))},
			{Role: "user", Content: json.RawMessage(`"Scene 4: glance at the stranger"`)},
			{Role: "assistant", Content: json.RawMessage(mustJSON(a4))},
			{Role: "user", Content: json.RawMessage(`"Scene 5: ask the stranger their name"`)},
			{Role: "assistant", Content: json.RawMessage(`"COMPLETELY REWRITTEN ALTERNATE TIMELINE WHERE EVERYONE LEAVES THE CITY IMMEDIATELY"`)},
			{Role: "user", Content: json.RawMessage(`"Scene 6: board the airship"`)},
		},
	}, nil)
	if h6.Get("X-AGY-Cache-Status") != session.CacheStatusForked {
		t.Fatalf("major >35%% tail rewrite should fall back to clean FORKED, got status=%s sid=%s",
			h6.Get("X-AGY-Cache-Status"), h6.Get("X-AGY-Session-Id"))
	}

	// Inspect mock ACP prompt log to verify synthetic markers including line-level diff marker.
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	logText := string(logBytes)
	for _, marker := range []string{"[Revision Request]", "[Continuity Note]", "[Updated World/System Entries]"} {
		if !strings.Contains(logText, marker) {
			t.Fatalf("expected mock ACP prompt log to contain %q", marker)
		}
	}
}

func TestServerModelExposureAndStrictThinkingRouting(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "acp_calls.jsonl")
	t.Setenv("MOCK_ACP_LOG", logPath)

	cfg := config.DefaultConfig()
	cfg.SessionStorePath = storePath
	cfg.ConfigFilePath = filepath.Join(tmpDir, "config.json")
	cfg.WorkspaceDir = tmpDir
	cfg.GatewayWorkspaceDir = filepath.Join(tmpDir, "gw")
	cfg.ModelAliases = map[string]string{
		"gpt-4o":   "gemini-4-neon",
		"fast-low": "gemini-4-hydrogen-low",
	}

	acpClient := acp.NewCustomClient(os.Args[0], []string{mockArgFlag}, false)
	defer acpClient.Close()
	mgr, err := session.NewManager(acpClient, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	srv := New(cfg, os.Args[0], acpClient, mgr)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. GET /v1/models must ONLY expose base models + aliases, never thinking-level variants.
	resp, err := http.Get(ts.URL + "/v1/models")
	if err != nil {
		t.Fatalf("GET /v1/models failed: %v", err)
	}
	var list openai.ModelList
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		t.Fatalf("decode /v1/models: %v", err)
	}
	_ = resp.Body.Close()

	exposedSet := map[string]bool{}
	for _, m := range list.Data {
		exposedSet[m.ID] = true
	}
	for _, want := range []string{
		"gemini-4-hydrogen",
		"gemini-4-neon",
		"gemini-4-carbon",
		"gemini-pro-orchestrator",
		"gemini-pro-orchestrator-neon",
		"claude-opus-5-5",
		"gpt-4o",
		"fast-low",
	} {
		if !exposedSet[want] {
			t.Fatalf("expected /v1/models to expose %q, got %+v", want, list.Data)
		}
	}
	for _, hidden := range []string{
		"gemini-4-hydrogen-low",
		"gemini-4-hydrogen-medium",
		"gemini-4-hydrogen-high",
		"gemini-4-hydrogen-xhigh",
		"gemini-4-neon-high",
		"gemini-4-neon-xhigh",
		"gemini-4-carbon-medium",
		"claude-opus-5-5-high",
	} {
		if exposedSet[hidden] {
			t.Fatalf("/v1/models must NOT expose thinking-level variant %q", hidden)
		}
	}

	// 2. Auto thinking level (omitted & explicit "auto") routes thinking models to upstream `medium`
	//    and non-thinking models directly to themselves.
	casesOK := []struct {
		name           string
		req            openai.ChatCompletionRequest
		wantRouted     string
		wantEffort     string
		wantRespModel  string
	}{
		{
			name: "omitted effort -> medium",
			req: openai.ChatCompletionRequest{
				Model:    "gemini-4-neon",
				Messages: []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-auto-omit"`)}},
			},
			wantRouted:    "gemini-4-neon-medium",
			wantEffort:    "medium",
			wantRespModel: "gemini-4-neon",
		},
		{
			name: "explicit auto -> medium",
			req: openai.ChatCompletionRequest{
				Model:           "gemini-4-carbon",
				ReasoningEffort: "auto",
				Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-auto-explicit"`)}},
			},
			wantRouted:    "gemini-4-carbon-medium",
			wantEffort:    "medium",
			wantRespModel: "gemini-4-carbon",
		},
		{
			name: "explicit xhigh on neon -> neon-xhigh",
			req: openai.ChatCompletionRequest{
				Model:           "gemini-4-neon",
				ReasoningEffort: "xhigh",
				Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-xhigh"`)}},
			},
			wantRouted:    "gemini-4-neon-xhigh",
			wantEffort:    "xhigh",
			wantRespModel: "gemini-4-neon",
		},
		{
			name: "object-style reasoning.effort high on claude",
			req: openai.ChatCompletionRequest{
				Model:     "claude-opus-5-5",
				Reasoning: &openai.ReasoningConfig{Effort: "HIGH"},
				Messages:  []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-obj-effort"`)}},
			},
			wantRouted:    "claude-opus-5-5-high",
			wantEffort:    "high",
			wantRespModel: "claude-opus-5-5",
		},
		{
			name: "non-thinking orchestrator with omitted effort -> direct",
			req: openai.ChatCompletionRequest{
				Model:    "gemini-pro-orchestrator-neon",
				Messages: []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-orch-omit"`)}},
			},
			wantRouted:    "gemini-pro-orchestrator-neon",
			wantEffort:    "",
			wantRespModel: "gemini-pro-orchestrator-neon",
		},
		{
			name: "non-thinking orchestrator with auto -> direct",
			req: openai.ChatCompletionRequest{
				Model:           "gemini-pro-orchestrator",
				ReasoningEffort: "auto",
				Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-orch-auto"`)}},
			},
			wantRouted:    "gemini-pro-orchestrator",
			wantEffort:    "",
			wantRespModel: "gemini-pro-orchestrator",
		},
		{
			name: "alias to base model with auto -> medium",
			req: openai.ChatCompletionRequest{
				Model:    "gpt-4o",
				Messages: []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-alias-auto"`)}},
			},
			wantRouted:    "gemini-4-neon-medium",
			wantEffort:    "medium",
			wantRespModel: "gpt-4o",
		},
		{
			name: "alias to base model with xhigh -> xhigh",
			req: openai.ChatCompletionRequest{
				Model:           "gpt-4o",
				ReasoningEffort: "xhigh",
				Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-alias-xhigh"`)}},
			},
			wantRouted:    "gemini-4-neon-xhigh",
			wantEffort:    "xhigh",
			wantRespModel: "gpt-4o",
		},
		{
			name: "alias to fixed variant with auto -> honors configured variant",
			req: openai.ChatCompletionRequest{
				Model:    "fast-low",
				Messages: []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-alias-fixed"`)}},
			},
			wantRouted:    "gemini-4-hydrogen-low",
			wantEffort:    "low",
			wantRespModel: "fast-low",
		},
		{
			name: "omitted model uses default base model with auto -> medium",
			req: openai.ChatCompletionRequest{
				Messages: []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"case-default-model"`)}},
			},
			wantRouted:    "gemini-4-hydrogen-medium",
			wantEffort:    "medium",
			wantRespModel: "gemini-4-hydrogen",
		},
	}

	for _, tc := range casesOK {
		t.Run(tc.name, func(t *testing.T) {
			r, hdr := postChat(t, ts.URL, tc.req, nil)
			if hdr.Get("X-AGY-Routed-Model") != tc.wantRouted {
				t.Fatalf("X-AGY-Routed-Model got %q, want %q", hdr.Get("X-AGY-Routed-Model"), tc.wantRouted)
			}
			if hdr.Get("X-AGY-Reasoning-Effort") != tc.wantEffort {
				t.Fatalf("X-AGY-Reasoning-Effort got %q, want %q", hdr.Get("X-AGY-Reasoning-Effort"), tc.wantEffort)
			}
			if r.Model != tc.wantRespModel {
				t.Fatalf("response model got %q, want %q", r.Model, tc.wantRespModel)
			}
		})
	}

	// Verify upstream ACP `session/set_model` actually received the exact routed variant IDs.
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mock log: %v", err)
	}
	seenSetModels := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(logBytes)), "\n") {
		var entry mockPromptLog
		if err := json.Unmarshal([]byte(line), &entry); err == nil && entry.Method == "session/set_model" {
			seenSetModels[entry.ModelID] = true
		}
	}
	for _, wantUpstream := range []string{
		"gemini-4-neon-medium",
		"gemini-4-carbon-medium",
		"gemini-4-neon-xhigh",
		"claude-opus-5-5-high",
		"gemini-pro-orchestrator-neon",
		"gemini-4-hydrogen-medium",
	} {
		if !seenSetModels[wantUpstream] {
			t.Fatalf("expected upstream session/set_model(%q), got set_models=%v", wantUpstream, seenSetModels)
		}
	}

	// 3. Strict rejection cases (must all return HTTP 400 with explicit error codes).
	casesErr := []struct {
		name     string
		req      openai.ChatCompletionRequest
		wantCode string
	}{
		{
			name: "direct request to variant model rejected",
			req: openai.ChatCompletionRequest{
				Model:    "gemini-4-neon-high",
				Messages: []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"err-variant"`)}},
			},
			wantCode: "variant_model_not_exposed",
		},
		{
			name: "unsupported xhigh on carbon rejected",
			req: openai.ChatCompletionRequest{
				Model:           "gemini-4-carbon",
				ReasoningEffort: "xhigh",
				Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"err-carbon-xhigh"`)}},
			},
			wantCode: "unsupported_reasoning_effort",
		},
		{
			name: "unsupported none on neon rejected",
			req: openai.ChatCompletionRequest{
				Model:           "gemini-4-neon",
				ReasoningEffort: "none",
				Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"err-neon-none"`)}},
			},
			wantCode: "unsupported_reasoning_effort",
		},
		{
			name: "unsupported minimal on claude rejected",
			req: openai.ChatCompletionRequest{
				Model:           "claude-opus-5-5",
				ReasoningEffort: "minimal",
				Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"err-claude-minimal"`)}},
			},
			wantCode: "unsupported_reasoning_effort",
		},
		{
			name: "explicit thinking level on non-thinking orchestrator rejected",
			req: openai.ChatCompletionRequest{
				Model:           "gemini-pro-orchestrator-neon",
				ReasoningEffort: "low",
				Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"err-orch-low"`)}},
			},
			wantCode: "unsupported_reasoning_effort",
		},
		{
			name: "unknown model rejected",
			req: openai.ChatCompletionRequest{
				Model:    "nonexistent-model",
				Messages: []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"err-unknown"`)}},
			},
			wantCode: "model_not_found",
		},
		{
			name: "conflicting reasoning_effort and reasoning.effort rejected",
			req: openai.ChatCompletionRequest{
				Model:           "gemini-4-neon",
				ReasoningEffort: "low",
				Reasoning:       &openai.ReasoningConfig{Effort: "high"},
				Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(`"err-conflict"`)}},
			},
			wantCode: "conflicting_reasoning_effort",
		},
	}

	for _, tc := range casesErr {
		t.Run(tc.name, func(t *testing.T) {
			errResp := postChatExpectError(t, ts.URL, tc.req, http.StatusBadRequest)
			if errResp.Error.Code != tc.wantCode {
				t.Fatalf("error code got %q, want %q (msg=%q)", errResp.Error.Code, tc.wantCode, errResp.Error.Message)
			}
		})
	}
}

func postChatExpectError(t *testing.T, baseURL string, req openai.ChatCompletionRequest, wantStatus int) openai.ErrorResponse {
	t.Helper()
	b, _ := json.Marshal(req)
	resp, err := http.Post(baseURL+"/v1/chat/completions", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("POST /v1/chat/completions failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("expected status %d, got %d: %s", wantStatus, resp.StatusCode, string(body))
	}
	var out openai.ErrorResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode error response JSON failed: %v\nbody: %s", err, string(body))
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func postChat(t *testing.T, baseURL string, req openai.ChatCompletionRequest, headers map[string]string) (openai.ChatCompletionResponse, http.Header) {
	t.Helper()
	raw, hdr := postChatRaw(t, baseURL, req, headers)
	var out openai.ChatCompletionResponse
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode response JSON failed: %v\nbody: %s", err, raw)
	}
	return out, hdr
}

func postChatRaw(t *testing.T, baseURL string, req openai.ChatCompletionRequest, headers map[string]string) (string, http.Header) {
	t.Helper()
	b, _ := json.Marshal(req)
	httpReq, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatalf("POST /v1/chat/completions failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", resp.StatusCode, string(body))
	}
	return string(body), resp.Header
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestAccountReloadEndpoint(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "mock.jsonl")

	srv, client, mgr := newTestServer(t, storePath, logPath)
	defer client.Close()
	srv.SetQuotaFetcher(nil)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Run an initial chat turn so an ACP subprocess is running and a session is open in ACP.
	r1, h1 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model: "gemini-4-hydrogen",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON("before reload"))},
		},
	}, nil)
	if len(r1.Choices) == 0 || r1.Choices[0].Message.Content == nil || *r1.Choices[0].Message.Content == "" {
		t.Fatalf("expected assistant reply before reload")
	}
	sid1 := h1.Get("X-AGY-Session-Id")
	if sid1 == "" {
		t.Fatalf("expected session id header before reload")
	}
	if stats := mgr.Stats(); stats.OpenSessions != 1 {
		t.Fatalf("expected 1 open session before reload, got %d", stats.OpenSessions)
	}

	// 2. Method guard: GET /api/account/reload returns 405.
	getResp, err := http.Get(ts.URL + "/api/account/reload")
	if err != nil {
		t.Fatalf("GET /api/account/reload failed: %v", err)
	}
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /api/account/reload, got %d", getResp.StatusCode)
	}

	// 3. POST /api/account/reload restarts the ACP subprocess and marks open sessions closed.
	reloadResp, err := http.Post(ts.URL+"/api/account/reload", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST /api/account/reload failed: %v", err)
	}
	reloadBody, _ := io.ReadAll(reloadResp.Body)
	_ = reloadResp.Body.Close()
	if reloadResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for POST /api/account/reload, got %d: %s", reloadResp.StatusCode, string(reloadBody))
	}

	var reloadRes struct {
		OK                bool `json:"ok"`
		ACPConnected      bool `json:"acp_connected"`
		ModelsCount       int  `json:"models_count"`
		ResetOpenSessions int  `json:"reset_open_sessions"`
	}
	if err := json.Unmarshal(reloadBody, &reloadRes); err != nil {
		t.Fatalf("decode reload response: %v (%s)", err, string(reloadBody))
	}
	if !reloadRes.OK || !reloadRes.ACPConnected || reloadRes.ModelsCount == 0 {
		t.Fatalf("unexpected reload response: %+v", reloadRes)
	}
	if reloadRes.ResetOpenSessions != 1 {
		t.Fatalf("expected reset_open_sessions=1, got %d", reloadRes.ResetOpenSessions)
	}
	if stats := mgr.Stats(); stats.OpenSessions != 0 {
		t.Fatalf("expected 0 open sessions immediately after reload, got %d", stats.OpenSessions)
	}

	// 4. Subsequent turn on the same conversation cleanly resumes (or recreates) on the fresh subprocess.
	r2, h2 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model: "gemini-4-hydrogen",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON("before reload"))},
			{Role: "assistant", Content: json.RawMessage(mustJSON(*r1.Choices[0].Message.Content))},
			{Role: "user", Content: json.RawMessage(mustJSON("after reload"))},
		},
	}, nil)
	if len(r2.Choices) == 0 || r2.Choices[0].Message.Content == nil || !strings.Contains(*r2.Choices[0].Message.Content, "after reload") {
		t.Fatalf("unexpected reply after reload: %+v", r2)
	}
	if status := h2.Get("X-AGY-Cache-Status"); status != "RESUMED" && status != "MISS" {
		t.Fatalf("expected RESUMED or MISS after subprocess reload, got %q", status)
	}
}
