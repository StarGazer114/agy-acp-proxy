package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agy_acp/internal/accounts"
	"agy_acp/internal/acp"
	"agy_acp/internal/openai"
	"agy_acp/internal/quota"
)

func TestIsQuotaExhaustedError(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{context.Canceled, false},
		{context.DeadlineExceeded, false},
		{errors.New("acp session/new error (-32000): Authentication required"), false},
		{errors.New("acp session/prompt error (-32001): HTTP 429 RESOURCE_EXHAUSTED: quota exceeded"), true},
		{errors.New("acp session/prompt error (-32001): status 429 Too Many Requests"), true},
		{errors.New("acp session/prompt error (-32001): weekly limit reached"), true},
		{errors.New("acp session/prompt error (-32001): rate limit exceeded"), true},
		{errors.New("acp session/prompt error (-32001): model_capacity_exhausted"), true},
		{errors.New("acp session/prompt error (-32001): session-14290 not found"), false},
		{errors.New("acp session/prompt error (-32001): internal server error 500"), false},
	}
	for _, tc := range cases {
		if got := acp.IsQuotaExhaustedError(tc.err); got != tc.want {
			t.Errorf("IsQuotaExhaustedError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestSnapshotFamilyRemainingPct(t *testing.T) {
	snap := quota.Snapshot{
		Available: true,
		Groups: []quota.QuotaGroup{
			{
				DisplayName: "Gemini Models",
				Buckets: []quota.QuotaBucket{
					{BucketID: "1p-weekly", Window: "weekly", RemainingPercent: 80},
					{BucketID: "1p-5h", Window: "5h", RemainingPercent: 15},
				},
			},
			{
				DisplayName: "Claude / GPT Models",
				Buckets: []quota.QuotaBucket{
					{BucketID: "3p-weekly", Window: "weekly", RemainingPercent: 60},
					{BucketID: "3p-5h", Window: "5h", RemainingPercent: 0},
				},
			},
		},
	}

	if fam := modelQuotaFamily("gemini-4-hydrogen"); fam != "gemini" {
		t.Fatalf("expected gemini family, got %q", fam)
	}
	if fam := modelQuotaFamily("claude-opus-5-5"); fam != "claude" {
		t.Fatalf("expected claude family, got %q", fam)
	}

	gemPct, gemOK := snapshotFamilyRemainingPct(snap, "gemini", "gemini-4-hydrogen")
	if !gemOK || gemPct != 15 {
		t.Fatalf("expected gemini min remaining 15%%, got (%v, %v)", gemPct, gemOK)
	}
	claPct, claOK := snapshotFamilyRemainingPct(snap, "claude", "claude-opus-5-5")
	if !claOK || claPct != 0 {
		t.Fatalf("expected claude min remaining 0%%, got (%v, %v)", claPct, claOK)
	}
}

func TestServerAutoFailoverOn429NonStreamingAndStreaming(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")
	logPath := filepath.Join(tmpDir, "mock.jsonl")
	isoDir := filepath.Join(tmpDir, "agy-isolated")

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	acctMgr, err := accounts.NewManager(isoDir, exe)
	if err != nil {
		t.Fatalf("accounts.NewManager: %v", err)
	}
	defer acctMgr.Close()
	acctMgr.SetCommandArgs([]string{mockAccountLoginFlag, "--", "srv-login"}, []string{mockAccountLoginFlag, "--", "srv-logout"})

	srv, client, _ := newTestServer(t, storePath, logPath)
	defer client.Close()
	_, guestHome, guestEnv := acctMgr.ActiveEnv()
	client.SetIsolatedHome(guestHome, guestEnv)
	srv.SetAccountManager(acctMgr)

	// Per-account mock quotas:
	//   a@example.com -> Gemini 0% (exhausted)
	//   b@example.com -> Gemini 20%
	//   c@example.com -> Gemini 85% (highest remaining -> should be chosen first!)
	mockQuotaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		gemFrac := 0.5
		switch {
		case strings.Contains(auth, "tok-a@example.com"):
			gemFrac = 0.0
		case strings.Contains(auth, "tok-b@example.com"):
			gemFrac = 0.20
		case strings.Contains(auth, "tok-c@example.com"):
			gemFrac = 0.85
		}
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`))
		case "/v1internal:retrieveUserQuotaSummary":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"groups": []map[string]interface{}{
					{
						"displayName": "Gemini Models",
						"buckets": []map[string]interface{}{
							{"bucketId": "gemini-weekly", "window": "weekly", "remainingFraction": gemFrac},
							{"bucketId": "gemini-5h", "window": "5h", "remainingFraction": gemFrac},
						},
					},
				},
			})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer mockQuotaSrv.Close()
	srv.SetMultiQuotaFetcher(quota.NewMultiFetcher(mockQuotaSrv.URL, ""))

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	loginViaAPI := func(code, label string, activate bool) string {
		t.Helper()
		sResp, err := http.Post(ts.URL+"/api/accounts/login/start", "application/json", nil)
		if err != nil {
			t.Fatalf("login/start failed: %v", err)
		}
		sBody, _ := io.ReadAll(sResp.Body)
		_ = sResp.Body.Close()
		var startOut struct {
			FlowID string `json:"flow_id"`
		}
		if err := json.Unmarshal(sBody, &startOut); err != nil || startOut.FlowID == "" {
			t.Fatalf("bad login/start payload: %s", string(sBody))
		}
		reqPayload, _ := json.Marshal(map[string]interface{}{
			"flow_id":     startOut.FlowID,
			"code_or_url": code,
			"label":       label,
			"activate":    activate,
		})
		cResp, err := http.Post(ts.URL+"/api/accounts/login/complete", "application/json", bytes.NewReader(reqPayload))
		if err != nil {
			t.Fatalf("login/complete failed: %v", err)
		}
		cBody, _ := io.ReadAll(cResp.Body)
		_ = cResp.Body.Close()
		var compOut struct {
			OK      bool             `json:"ok"`
			Account accounts.Account `json:"account"`
		}
		if err := json.Unmarshal(cBody, &compOut); err != nil || !compOut.OK {
			t.Fatalf("bad login/complete payload: %s", string(cBody))
		}
		return compOut.Account.ID
	}

	acctA := loginViaAPI("code:a@example.com", "Account A", true)
	acctB := loginViaAPI("code:b@example.com", "Account B", false)
	acctC := loginViaAPI("code:c@example.com", "Account C", false)

	// Mark Account A's isolated HOME to simulate 429 RESOURCE_EXHAUSTED on prompt.
	_, homeA, _ := acctMgr.Get(acctA)
	if err := os.WriteFile(filepath.Join(homeA, ".mock-fail-429"), []byte("1"), 0600); err != nil {
		t.Fatalf("write mock 429 marker for A: %v", err)
	}

	// 1. With auto_failover=false (default), request on Account A must return HTTP 429 and NOT switch accounts.
	reqBody, _ := json.Marshal(openai.ChatCompletionRequest{
		Model: "gemini-4-hydrogen",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON("turn 1"))},
		},
	})
	resp429, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST chat failed: %v", err)
	}
	b429, _ := io.ReadAll(resp429.Body)
	_ = resp429.Body.Close()
	if resp429.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(b429), "quota_exhausted") {
		t.Fatalf("expected 429 quota_exhausted when auto_failover=false, got %d: %s", resp429.StatusCode, string(b429))
	}
	if _, activeID := acctMgr.List(); activeID != acctA {
		t.Fatalf("expected active account to remain %s when auto_failover=false, got %s", acctA, activeID)
	}

	// 2. Enable auto_failover via hot PUT /api/config.
	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/config", strings.NewReader(`{"auto_failover":true,"auto_failover_cooldown_seconds":120}`))
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("PUT /api/config failed: %v", err)
	}
	putBody, _ := io.ReadAll(putResp.Body)
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/config status %d: %s", putResp.StatusCode, string(putBody))
	}

	// 3. Non-streaming multi-turn request hits 429 on A -> automatically switches to C (85% > 20%) and replays full history.
	chatResp, chatHdr := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model: "gemini-4-hydrogen",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON("context line 1"))},
			{Role: "assistant", Content: json.RawMessage(mustJSON("previous reply"))},
			{Role: "user", Content: json.RawMessage(mustJSON("context line 2"))},
		},
	}, nil)
	if chatHdr.Get("X-AGY-Account-Id") != acctC {
		t.Fatalf("expected failover to highest-quota account C (%s), got header %q", acctC, chatHdr.Get("X-AGY-Account-Id"))
	}
	if chatHdr.Get("X-AGY-Failover-Count") != "1" {
		t.Fatalf("expected X-AGY-Failover-Count=1, got %q", chatHdr.Get("X-AGY-Failover-Count"))
	}
	if chatHdr.Get("X-AGY-Cache-Status") != "MISS" {
		t.Fatalf("expected clean full-replay MISS on new account C, got %q", chatHdr.Get("X-AGY-Cache-Status"))
	}
	if chatResp.Choices[0].Message.Content == nil ||
		!strings.Contains(*chatResp.Choices[0].Message.Content, "context line 1") ||
		!strings.Contains(*chatResp.Choices[0].Message.Content, "context line 2") {
		t.Fatalf("expected full conversation replay on C, got: %v", chatResp.Choices[0].Message.Content)
	}

	// Verify /api/accounts reports auto_failover=true, cooldown on A, and recent_failovers entry.
	aResp, err := http.Get(ts.URL + "/api/accounts")
	if err != nil {
		t.Fatalf("GET /api/accounts failed: %v", err)
	}
	aBody, _ := io.ReadAll(aResp.Body)
	_ = aResp.Body.Close()
	var aOut struct {
		AutoFailover    bool                  `json:"auto_failover"`
		ActiveAccountID string                `json:"active_account_id"`
		RecentFailovers []FailoverEvent       `json:"recent_failovers"`
		Accounts        []accountItemResponse `json:"accounts"`
	}
	if err := json.Unmarshal(aBody, &aOut); err != nil {
		t.Fatalf("unmarshal /api/accounts: %v", err)
	}
	if !aOut.AutoFailover || aOut.ActiveAccountID != acctC || len(aOut.RecentFailovers) != 1 {
		t.Fatalf("unexpected /api/accounts failover state: %+v", aOut)
	}
	foundCooldownA := false
	for _, item := range aOut.Accounts {
		if item.ID == acctA && !item.Cooldowns["gemini"].IsZero() {
			foundCooldownA = true
		}
	}
	if !foundCooldownA {
		t.Fatalf("expected gemini cooldown on exhausted account A, got accounts=%+v", aOut.Accounts)
	}

	// 4. Streaming SSE 429 Auto-Failover: now mark C as 429 -> streaming request transparently fails over to B!
	_, homeC, _ := acctMgr.Get(acctC)
	if err := os.WriteFile(filepath.Join(homeC, ".mock-fail-429"), []byte("1"), 0600); err != nil {
		t.Fatalf("write mock 429 marker for C: %v", err)
	}

	streamPayload, _ := json.Marshal(openai.ChatCompletionRequest{
		Model:  "gemini-4-hydrogen",
		Stream: true,
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON("stream failover hello"))},
		},
	})
	sResp, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", bytes.NewReader(streamPayload))
	if err != nil {
		t.Fatalf("POST streaming chat failed: %v", err)
	}
	defer sResp.Body.Close()
	if sResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 SSE status, got %d", sResp.StatusCode)
	}
	var streamedText strings.Builder
	roleChunks := 0
	sawDone := false
	scanner := bufio.NewScanner(sResp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			sawDone = true
			break
		}
		var chunk openai.ChatCompletionChunk
		if err := json.Unmarshal([]byte(data), &chunk); err == nil && len(chunk.Choices) > 0 {
			if chunk.Choices[0].Delta.Role == "assistant" {
				roleChunks++
			}
			if chunk.Choices[0].Delta.Content != nil {
				streamedText.WriteString(*chunk.Choices[0].Delta.Content)
			}
		}
	}
	if !sawDone {
		t.Fatalf("expected SSE [DONE] sentinel")
	}
	if roleChunks != 1 {
		t.Fatalf("expected exactly 1 assistant role delta across streaming failover, got %d", roleChunks)
	}
	if !strings.Contains(streamedText.String(), "stream failover hello") {
		t.Fatalf("expected streamed content from failover account B, got %q", streamedText.String())
	}
	if _, activeID := acctMgr.List(); activeID != acctB {
		t.Fatalf("expected active account switched to B (%s), got %s", acctB, activeID)
	}

	// 5. All accounts exhausted (mark B as 429 too) -> returns HTTP 429 quota_exhausted cleanly.
	_, homeB, _ := acctMgr.Get(acctB)
	if err := os.WriteFile(filepath.Join(homeB, ".mock-fail-429"), []byte("1"), 0600); err != nil {
		t.Fatalf("write mock 429 marker for B: %v", err)
	}
	respAll429, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST chat (all exhausted) failed: %v", err)
	}
	bAll429, _ := io.ReadAll(respAll429.Body)
	_ = respAll429.Body.Close()
	if respAll429.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(bAll429), "quota_exhausted") {
		t.Fatalf("expected 429 when all accounts exhausted, got %d: %s", respAll429.StatusCode, string(bAll429))
	}

	// 6. Mid-stream 429 after partial output must NOT retry or duplicate output.
	_ = os.Remove(filepath.Join(homeA, ".mock-fail-429"))
	srv.failover.ClearAccount(acctA)
	if err := os.WriteFile(filepath.Join(homeB, ".mock-fail-429"), []byte("mid-stream"), 0600); err != nil {
		t.Fatalf("write mid-stream marker for B: %v", err)
	}
	midResp, err := http.Post(ts.URL+"/v1/chat/completions", "application/json", bytes.NewReader(streamPayload))
	if err != nil {
		t.Fatalf("POST mid-stream chat failed: %v", err)
	}
	midBody, _ := io.ReadAll(midResp.Body)
	_ = midResp.Body.Close()
	midStr := string(midBody)
	if !strings.Contains(midStr, `"partial "`) || !strings.Contains(midStr, `"quota_exhausted"`) {
		t.Fatalf("expected partial output followed by quota_exhausted error without retry, got: %s", midStr)
	}
	if _, activeID := acctMgr.List(); activeID != acctB {
		t.Fatalf("expected mid-stream 429 NOT to switch away from B (%s), got %s", acctB, activeID)
	}
}
