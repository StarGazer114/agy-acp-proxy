package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agy_acp/internal/accounts"
	"agy_acp/internal/openai"
	"agy_acp/internal/quota"
)

const mockAccountLoginFlag = "-test.run=^TestHelperMockServerLogin$"

// TestHelperMockServerLogin emulates `agy login --no-browser` and `agy logout` for server integration tests.
func TestHelperMockServerLogin(t *testing.T) {
	isHelper := false
	mode := ""
	for _, a := range os.Args {
		if a == mockAccountLoginFlag {
			isHelper = true
		}
		if a == "srv-login" || a == "srv-logout" {
			mode = a
		}
	}
	if !isHelper || mode == "" {
		return
	}

	home := os.Getenv("HOME")
	if mode == "srv-logout" {
		_ = os.Remove(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified"))
		os.Exit(0)
	}

	fmt.Println("Open this URL in a browser to sign in with Google:")
	fmt.Printf("%s\n", "  https://accounts.google.com/o/oauth2/auth?client_id=srvtest&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&state=srv1")
	fmt.Println("Paste the authorization code (or full callback URL) and press Enter:")

	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	code := strings.TrimSpace(line)
	email := "acct1@example.com"
	if strings.HasPrefix(code, "code:") {
		email = strings.TrimPrefix(code, "code:")
	}

	tokDir := filepath.Join(home, ".gemini", "antigravity-cli")
	_ = os.MkdirAll(tokDir, 0700)
	raw, _ := json.Marshal(map[string]interface{}{
		"token": map[string]string{
			"access_token":  "tok-" + email,
			"refresh_token": "ref-" + email,
			"token_type":    "Bearer",
			"expiry":        time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		},
		"auth_method":    "consumer",
		"unified":        true,
		"id_token_email": email,
	})
	_ = os.WriteFile(filepath.Join(tokDir, "antigravity-oauth-token-unified"), raw, 0600)
	os.Exit(0)
}

func TestServerIsolatedMultiAccountLifecycleAndSessionIsolation(t *testing.T) {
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

	mockQuotaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-pro-tier","name":"Google AI Pro"}}`))
		case "/v1internal:retrieveUserQuotaSummary":
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini Models","buckets":[{"bucketId":"gemini-weekly","window":"weekly","remainingFraction":0.9},{"bucketId":"gemini-5h","window":"5h","remainingFraction":0.8}]}]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer mockQuotaSrv.Close()
	srv.SetMultiQuotaFetcher(quota.NewMultiFetcher(mockQuotaSrv.URL, ""))

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Before any account is signed in, /v1/models and /v1/chat/completions return 503 account_not_logged_in.
	resp, err := http.Get(ts.URL + "/v1/models")
	if err != nil {
		t.Fatalf("GET /v1/models failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "account_not_logged_in") {
		t.Fatalf("expected 503 account_not_logged_in before login, got %d: %s", resp.StatusCode, string(body))
	}

	loginViaAPI := func(code, label string, activate bool) string {
		t.Helper()
		sResp, err := http.Post(ts.URL+"/api/accounts/login/start", "application/json", nil)
		if err != nil {
			t.Fatalf("login/start failed: %v", err)
		}
		sBody, _ := io.ReadAll(sResp.Body)
		_ = sResp.Body.Close()
		if sResp.StatusCode != http.StatusOK {
			t.Fatalf("login/start status %d: %s", sResp.StatusCode, string(sBody))
		}
		var startOut struct {
			FlowID  string `json:"flow_id"`
			AuthURL string `json:"auth_url"`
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
		if cResp.StatusCode != http.StatusOK {
			t.Fatalf("login/complete status %d: %s", cResp.StatusCode, string(cBody))
		}
		var compOut struct {
			OK      bool             `json:"ok"`
			Account accounts.Account `json:"account"`
		}
		if err := json.Unmarshal(cBody, &compOut); err != nil || !compOut.OK || compOut.Account.ID == "" {
			t.Fatalf("bad login/complete payload: %s", string(cBody))
		}
		return compOut.Account.ID
	}

	// 2. Login Account A and run turn 1.
	acctA := loginViaAPI("code:a@example.com", "Account A", true)
	rA1, hA1 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model: "gemini-4-hydrogen",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON("shared hello"))},
		},
	}, nil)
	if hA1.Get("X-AGY-Cache-Status") != "MISS" || rA1.Choices[0].Message.Content == nil {
		t.Fatalf("unexpected account A turn 1: hdr=%v", hA1)
	}
	sidA := hA1.Get("X-AGY-Session-Id")

	// 3. Login Account B (without activating) then switch to Account B.
	acctB := loginViaAPI("code:b@example.com", "Account B", false)
	swPayload, _ := json.Marshal(map[string]interface{}{"account_id": acctB})
	swResp, err := http.Post(ts.URL+"/api/accounts/switch", "application/json", bytes.NewReader(swPayload))
	if err != nil {
		t.Fatalf("switch to B failed: %v", err)
	}
	swBody, _ := io.ReadAll(swResp.Body)
	_ = swResp.Body.Close()
	if swResp.StatusCode != http.StatusOK {
		t.Fatalf("switch to B status %d: %s", swResp.StatusCode, string(swBody))
	}

	// 4. Send the exact same prefix under Account B -> must NOT match Account A's session!
	_, hB1 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model: "gemini-4-hydrogen",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON("shared hello"))},
			{Role: "assistant", Content: json.RawMessage(mustJSON(*rA1.Choices[0].Message.Content))},
			{Role: "user", Content: json.RawMessage(mustJSON("under B"))},
		},
	}, nil)
	if hB1.Get("X-AGY-Cache-Status") != "MISS" {
		t.Fatalf("expected MISS under Account B (sessions must be isolated per account), got %q", hB1.Get("X-AGY-Cache-Status"))
	}

	// 5. Switch back to Account A -> continuation should resume Account A's original session!
	swBackPayload, _ := json.Marshal(map[string]interface{}{"account_id": acctA})
	swBackResp, err := http.Post(ts.URL+"/api/accounts/switch", "application/json", bytes.NewReader(swBackPayload))
	if err != nil {
		t.Fatalf("switch back to A failed: %v", err)
	}
	_ = swBackResp.Body.Close()
	if swBackResp.StatusCode != http.StatusOK {
		t.Fatalf("switch back to A status %d", swBackResp.StatusCode)
	}

	_, hA2 := postChat(t, ts.URL, openai.ChatCompletionRequest{
		Model: "gemini-4-hydrogen",
		Messages: []openai.ChatMessage{
			{Role: "user", Content: json.RawMessage(mustJSON("shared hello"))},
			{Role: "assistant", Content: json.RawMessage(mustJSON(*rA1.Choices[0].Message.Content))},
			{Role: "user", Content: json.RawMessage(mustJSON("back on A"))},
		},
	}, nil)
	if hA2.Get("X-AGY-Cache-Status") != "RESUMED" || hA2.Get("X-AGY-Session-Id") != sidA {
		t.Fatalf("expected RESUMED on original Account A session %s, got status=%q sid=%q", sidA, hA2.Get("X-AGY-Cache-Status"), hA2.Get("X-AGY-Session-Id"))
	}

	// 6. Remove active Account A -> automatically falls back to Account B.
	rmPayload, _ := json.Marshal(map[string]interface{}{"account_id": acctA})
	rmResp, err := http.Post(ts.URL+"/api/accounts/remove", "application/json", bytes.NewReader(rmPayload))
	if err != nil {
		t.Fatalf("remove A failed: %v", err)
	}
	rmBody, _ := io.ReadAll(rmResp.Body)
	_ = rmResp.Body.Close()
	if rmResp.StatusCode != http.StatusOK {
		t.Fatalf("remove A status %d: %s", rmResp.StatusCode, string(rmBody))
	}
	var rmOut struct {
		OK              bool   `json:"ok"`
		ActiveAccountID string `json:"active_account_id"`
	}
	if err := json.Unmarshal(rmBody, &rmOut); err != nil || !rmOut.OK || rmOut.ActiveAccountID != acctB {
		t.Fatalf("expected fallback to Account B (%s), got %s", acctB, string(rmBody))
	}
}
