package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agy_acp/internal/acp"
	"agy_acp/internal/config"
	"agy_acp/internal/openai"
	"agy_acp/internal/session"
)

func TestLiveSessionTrackerLifecycleRetentionAndExpiry(t *testing.T) {
	tr := newLiveSessionTracker()
	tr.setRetentionTTL(120 * time.Millisecond)

	initial, ch, unsub := tr.Subscribe()
	defer unsub()

	var snap liveSessionsPayload
	if err := json.Unmarshal(initial, &snap); err != nil || len(snap.Sessions) != 0 {
		t.Fatalf("expected empty initial snapshot, got %s (err=%v)", string(initial), err)
	}

	started := time.Now().Add(-250 * time.Millisecond)
	runID := tr.Register(LiveSession{
		SessionID:       "sess-1",
		ModelID:         "gemini-4-neon",
		ReasoningEffort: "high",
		LastUserPrompt:  "你好，请写一首诗",
		CacheStatus:     session.CacheStatusHit,
		TotalMessages:   4,
		StartedAt:       started,
	})

	// Immediately after Register (before first chunk), session MUST appear in `waiting` phase.
	if got := tr.ListVisible(); len(got) != 1 || got[0].Phase != livePhaseWaiting || got[0].Completed {
		t.Fatalf("expected 1 waiting session right after Register, got %+v", got)
	}
	select {
	case msg := <-ch:
		var p liveSessionsPayload
		if err := json.Unmarshal(msg, &p); err != nil || len(p.Sessions) != 1 || p.Sessions[0].Phase != livePhaseWaiting {
			t.Fatalf("expected immediate waiting broadcast on Register, got %s (err=%v)", string(msg), err)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for Register waiting broadcast")
	}

	// First chunk marks generating=true, locks TTFT, and immediately broadcasts.
	tr.RecordChunk(runID, livePhaseThinking, 12, started.Add(180*time.Millisecond))
	select {
	case msg := <-ch:
		var p liveSessionsPayload
		if err := json.Unmarshal(msg, &p); err != nil || len(p.Sessions) != 1 {
			t.Fatalf("expected 1 generating session on first chunk, got %s (err=%v)", string(msg), err)
		}
		ls := p.Sessions[0]
		if ls.Phase != livePhaseThinking || ls.Completed || ls.TTFTMs != 180 || ls.ThoughtChars != 12 {
			t.Fatalf("unexpected first chunk live session: %+v", ls)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for first-token broadcast")
	}

	// Phase transition thinking -> answering broadcasts immediately.
	tr.RecordChunk(runID, livePhaseAnswering, 20, started.Add(220*time.Millisecond))
	select {
	case msg := <-ch:
		var p liveSessionsPayload
		_ = json.Unmarshal(msg, &p)
		if len(p.Sessions) != 1 || p.Sessions[0].Phase != livePhaseAnswering || p.Sessions[0].OutputChars != 20 {
			t.Fatalf("unexpected answering snapshot: %+v", p.Sessions)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for phase-change broadcast")
	}

	// Context usage update broadcasts immediately while generating.
	tr.UpdateContextUsage(runID, 51200, 1048576)
	select {
	case msg := <-ch:
		var p liveSessionsPayload
		_ = json.Unmarshal(msg, &p)
		if len(p.Sessions) != 1 || p.Sessions[0].ContextUsedTokens != 51200 || p.Sessions[0].ContextWindowSize != 1048576 {
			t.Fatalf("unexpected usage_update snapshot: %+v", p.Sessions)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for usage_update broadcast")
	}

	// Finish retains completed session snapshot with exact actual cache hit rate & total latency.
	tr.Finish(runID, &liveFinishResult{
		Usage: &acp.ACPUsage{
			InputTokens:      300,
			CachedReadTokens: 1200,
			OutputTokens:     20,
			TotalTokens:      1520,
		},
		TotalLatency: 900 * time.Millisecond,
	})
	select {
	case msg := <-ch:
		var p liveSessionsPayload
		_ = json.Unmarshal(msg, &p)
		if len(p.Sessions) != 1 || !p.Sessions[0].Completed || p.Sessions[0].Phase != livePhaseCompleted {
			t.Fatalf("expected retained completed session after Finish, got %+v", p.Sessions)
		}
		if p.Sessions[0].CacheHitRate == nil || *p.Sessions[0].CacheHitRate != 80.0 {
			t.Fatalf("expected actual cache_hit_rate=80.0%%, got %+v", p.Sessions[0].CacheHitRate)
		}
		if p.Sessions[0].TotalLatencyMs != 900 {
			t.Fatalf("expected TotalLatencyMs=900, got %d", p.Sessions[0].TotalLatencyMs)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for Finish retained broadcast")
	}

	// Next request arriving before retention TTL replaces the retained completed session immediately in `waiting` state!
	runID2 := tr.Register(LiveSession{
		SessionID:       "sess-2",
		ModelID:         "gemini-4-carbon",
		ReasoningEffort: "medium",
		LastUserPrompt:  "第二个问题",
		CacheStatus:     session.CacheStatusMiss,
		TotalMessages:   1,
		StartedAt:       time.Now(),
	})
	select {
	case msg := <-ch:
		var p liveSessionsPayload
		_ = json.Unmarshal(msg, &p)
		if len(p.Sessions) != 1 || p.Sessions[0].SessionID != "sess-2" || p.Sessions[0].Phase != livePhaseWaiting || p.Sessions[0].Completed {
			t.Fatalf("expected new waiting sess-2 to replace completed sess-1 immediately, got %+v", p.Sessions)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for waiting replacement broadcast")
	}
	tr.RecordChunk(runID2, livePhaseAnswering, 8, time.Now())
	select {
	case msg := <-ch:
		var p liveSessionsPayload
		_ = json.Unmarshal(msg, &p)
		if len(p.Sessions) != 1 || p.Sessions[0].SessionID != "sess-2" || p.Sessions[0].Phase != livePhaseAnswering {
			t.Fatalf("expected sess-2 answering broadcast, got %+v", p.Sessions)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for sess-2 answering broadcast")
	}

	// Finish second request and wait past retentionTTL -> must auto-expire and broadcast empty list!
	tr.Finish(runID2, &liveFinishResult{TotalLatency: 300 * time.Millisecond})
	// Drain the retained completed broadcast for sess-2.
	select {
	case msg := <-ch:
		var p liveSessionsPayload
		_ = json.Unmarshal(msg, &p)
		if len(p.Sessions) != 1 || p.Sessions[0].SessionID != "sess-2" || !p.Sessions[0].Completed {
			t.Fatalf("expected retained completed sess-2, got %+v", p.Sessions)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for sess-2 completion broadcast")
	}

	// Wait for retentionTTL expiry broadcast ([]).
	select {
	case msg := <-ch:
		var p liveSessionsPayload
		_ = json.Unmarshal(msg, &p)
		if len(p.Sessions) != 0 {
			t.Fatalf("expected empty snapshot after retention TTL expiry, got %+v", p.Sessions)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("timed out waiting for retention TTL auto-hide broadcast")
	}
	if got := tr.ListVisible(); len(got) != 0 {
		t.Fatalf("expected 0 visible sessions after expiry, got %+v", got)
	}
}

func TestServerLiveSessionsEndToEndAndAuth(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "acp_calls.jsonl")
	t.Setenv("MOCK_ACP_LOG", logPath)

	cfg := config.DefaultConfig()
	cfg.APIKey = "sk-live-secret"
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
	srv.liveTracker.setRetentionTTL(2 * time.Second)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Unauthenticated /api/live-sessions must return 401 when APIKey is configured.
	unauthResp, err := http.Get(ts.URL + "/api/live-sessions")
	if err != nil {
		t.Fatalf("unauth GET /api/live-sessions failed: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauth /api/live-sessions, got %d", unauthResp.StatusCode)
	}

	getLiveJSON := func() []LiveSession {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/live-sessions", nil)
		req.Header.Set("Authorization", "Bearer sk-live-secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /api/live-sessions: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/live-sessions status=%d", resp.StatusCode)
		}
		var payload liveSessionsPayload
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
			t.Fatalf("decode /api/live-sessions: %v", err)
		}
		return payload.Sessions
	}

	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/live-sessions?stream=1", nil)
	sseReq.Header.Set("Authorization", "Bearer sk-live-secret")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE /api/live-sessions?stream=1 failed: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK {
		t.Fatalf("SSE status=%d", sseResp.StatusCode)
	}

	sseEvents := make(chan []LiveSession, 32)
	go func() {
		scanner := bufio.NewScanner(sseResp.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var p liveSessionsPayload
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &p); err == nil {
					sseEvents <- p.Sessions
				}
			}
		}
	}()

	select {
	case initSess := <-sseEvents:
		if len(initSess) != 0 {
			t.Fatalf("expected empty initial SSE snapshot, got %+v", initSess)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for initial SSE snapshot")
	}

	// 2. Turn 1 (MISS): hold before first token, then hold during stream.
	turn1Prompt := "HOLD_BEFORE_FIRST_TOKEN HOLD_DURING_STREAM 请帮我总结这段剧情"
	turn1Body, _ := json.Marshal(openai.ChatCompletionRequest{
		Model:           "gemini-4-neon",
		ReasoningEffort: "high",
		Stream:          true,
		Messages:        []openai.ChatMessage{{Role: "user", Content: json.RawMessage(mustJSON(turn1Prompt))}},
	})
	turn1Done := make(chan error, 1)
	var turn1Reply string
	go func() {
		r, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader(turn1Body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer sk-live-secret")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			turn1Done <- err
			return
		}
		defer resp.Body.Close()
		var content strings.Builder
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data: ") && line != "data: [DONE]" {
				var chunk openai.ChatCompletionChunk
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &chunk) == nil && len(chunk.Choices) > 0 && chunk.Choices[0].Delta.Content != nil {
					content.WriteString(*chunk.Choices[0].Delta.Content)
				}
			}
		}
		turn1Reply = content.String()
		turn1Done <- nil
	}()

	// During pre-first-token wait (~120ms), live list must ALREADY show the request in `waiting` state!
	time.Sleep(100 * time.Millisecond)
	before := getLiveJSON()
	if len(before) != 1 || before[0].Phase != livePhaseWaiting || before[0].Completed {
		t.Fatalf("expected 1 waiting session during pre-first-token hold, got %+v", before)
	}

	var seenLive *LiveSession
	deadline := time.After(3 * time.Second)
	for seenLive == nil {
		select {
		case list := <-sseEvents:
			if len(list) == 1 && !list[0].Completed && list[0].Phase != livePhaseWaiting {
				cp := list[0]
				seenLive = &cp
			}
		case <-deadline:
			t.Fatalf("timed out waiting for live generating SSE event on Turn 1")
		}
	}

	if seenLive.ModelID != "gemini-4-neon" || seenLive.RoutedModelID != "gemini-4-neon-high" || seenLive.ReasoningEffort != "high" {
		t.Fatalf("unexpected model/effort in live session: %+v", seenLive)
	}
	if !strings.Contains(seenLive.LastUserPrompt, "请帮我总结这段剧情") {
		t.Fatalf("unexpected LastUserPrompt: %q", seenLive.LastUserPrompt)
	}
	if seenLive.TTFTMs < 200 {
		t.Fatalf("expected TTFTMs >= 200ms due to HOLD_BEFORE_FIRST_TOKEN, got %d", seenLive.TTFTMs)
	}

	// Wait for Turn 1 completion -> live bar must RETAIN Turn 1 as completed (not hide immediately)!
	if err := <-turn1Done; err != nil {
		t.Fatalf("Turn 1 failed: %v", err)
	}
	var retainedTurn1 *LiveSession
	retainDeadline := time.After(2 * time.Second)
	for retainedTurn1 == nil {
		select {
		case list := <-sseEvents:
			if len(list) == 1 && list[0].Completed {
				cp := list[0]
				retainedTurn1 = &cp
			}
		case <-retainDeadline:
			t.Fatalf("timed out waiting for retained completed SSE snapshot after Turn 1")
		}
	}
	if retainedTurn1.Phase != livePhaseCompleted || retainedTurn1.ContextUsedTokens != 4200 || retainedTurn1.TotalLatencyMs <= 0 {
		t.Fatalf("unexpected retained Turn 1 snapshot: %+v", retainedTurn1)
	}
	if after := getLiveJSON(); len(after) != 1 || !after[0].Completed {
		t.Fatalf("expected 1 retained completed session after Turn 1, got %+v", after)
	}

	// 3. Turn 2 (HIT) arrives -> replaces retained Turn 1 immediately with live Turn 2, then retains Turn 2 with actual 80% cache hit rate!
	turn2Body, _ := json.Marshal(openai.ChatCompletionRequest{
		Model:           "gemini-4-neon",
		ReasoningEffort: "auto",
		Stream:          true,
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON(turn1Prompt))},
			{Role: "assistant", Content: json.RawMessage(mustJSON(turn1Reply))},
			{Role: "user", Content: json.RawMessage(`"HOLD_DURING_STREAM 继续写下一段"`)},
		},
	})
	turn2Done := make(chan error, 1)
	go func() {
		r, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader(turn2Body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer sk-live-secret")
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			turn2Done <- err
			return
		}
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
		}
		turn2Done <- nil
	}()

	var seenTurn2 *LiveSession
	deadline2 := time.After(3 * time.Second)
	for seenTurn2 == nil {
		select {
		case list := <-sseEvents:
			if len(list) == 1 && !list[0].Completed && strings.Contains(list[0].LastUserPrompt, "继续写下一段") {
				cp := list[0]
				seenTurn2 = &cp
			}
		case <-deadline2:
			t.Fatalf("timed out waiting for live generating SSE event on Turn 2")
		}
	}
	if seenTurn2.CacheStatus != session.CacheStatusHit || seenTurn2.ContextUsedTokens != 4200 || seenTurn2.ContextWindowSize != 1048576 {
		t.Fatalf("unexpected Turn 2 live session: %+v", seenTurn2)
	}
	if seenTurn2.ReasoningEffort != "medium" || !seenTurn2.ReasoningEffortAuto {
		t.Fatalf("expected Turn 2 auto reasoning effort -> medium (auto), got %q auto=%v", seenTurn2.ReasoningEffort, seenTurn2.ReasoningEffortAuto)
	}

	if err := <-turn2Done; err != nil {
		t.Fatalf("Turn 2 failed: %v", err)
	}

	// Verify Turn 2 is retained as completed with actual 80.0% cache hit rate, then auto-hides after retentionTTL.
	var retainedTurn2 *LiveSession
	ret2Deadline := time.After(2 * time.Second)
	for retainedTurn2 == nil {
		select {
		case list := <-sseEvents:
			if len(list) == 1 && list[0].Completed && strings.Contains(list[0].LastUserPrompt, "继续写下一段") {
				cp := list[0]
				retainedTurn2 = &cp
			}
		case <-ret2Deadline:
			t.Fatalf("timed out waiting for retained completed Turn 2 snapshot")
		}
	}
	if retainedTurn2.CacheHitRate == nil || *retainedTurn2.CacheHitRate != 80.0 {
		t.Fatalf("expected Turn 2 completed actual cache_hit_rate=80.0%%, got %+v", retainedTurn2.CacheHitRate)
	}

	// Wait for 2s test retention TTL to expire -> must hide automatically!
	expired := false
	expDeadline := time.After(4 * time.Second)
	for !expired {
		select {
		case list := <-sseEvents:
			if len(list) == 0 {
				expired = true
			}
		case <-expDeadline:
			t.Fatalf("timed out waiting for Turn 2 retention expiry auto-hide")
		}
	}
	if afterExp := getLiveJSON(); len(afterExp) != 0 {
		t.Fatalf("expected 0 visible sessions after expiry, got %+v", afterExp)
	}
}
