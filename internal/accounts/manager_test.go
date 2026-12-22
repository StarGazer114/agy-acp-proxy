package accounts

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const mockLoginFlag = "-test.run=^TestHelperMockAgyLogin$"

// TestHelperMockAgyLogin acts as a fake `agy` CLI subprocess for login/logout tests.
func TestHelperMockAgyLogin(t *testing.T) {
	isHelper := false
	mode := ""
	for _, a := range os.Args {
		if a == mockLoginFlag {
			isHelper = true
		}
		if a == "mock-login" || a == "mock-logout" {
			mode = a
		}
	}
	if !isHelper || mode == "" {
		return
	}

	home := os.Getenv("HOME")
	if mode == "mock-logout" {
		_ = os.Remove(filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified"))
		os.Exit(0)
	}

	// mock-login: print official-style Google OAuth URL and wait for one line on stdin.
	fmt.Println("Open this URL in a browser to sign in with Google:")
	fmt.Println("")
	fmt.Printf("%s\n", "  https://accounts.google.com/o/oauth2/auth?client_id=test&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&state=mockstate")
	fmt.Println("")
	fmt.Println("Paste the authorization code (or full callback URL) and press Enter:")

	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	code := strings.TrimSpace(line)
	if err != nil && code == "" {
		fmt.Fprintln(os.Stderr, "Error: login cancelled: no authorization code was entered")
		os.Exit(1)
	}
	if strings.HasPrefix(code, "fail") {
		fmt.Fprintln(os.Stderr, "Error: invalid authorization code")
		os.Exit(1)
	}

	// Encode email in mock code as "code:<email>" or default to alice@example.com.
	email := "alice@example.com"
	if strings.HasPrefix(code, "code:") {
		email = strings.TrimPrefix(code, "code:")
	}

	tokDir := filepath.Join(home, ".gemini", "antigravity-cli")
	_ = os.MkdirAll(tokDir, 0700)
	payload := map[string]interface{}{
		"token": map[string]string{
			"access_token":  "secret-access-" + email,
			"refresh_token": "secret-refresh-" + email,
			"token_type":    "Bearer",
			"expiry":        time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		},
		"auth_method":    "consumer",
		"unified":        true,
		"id_token_email": email,
	}
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(tokDir, "antigravity-oauth-token-unified"), raw, 0600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Signed in successfully.")
	os.Exit(0)
}

func TestBuildIsolatedEnvIsolationAndProxyPreservation(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:7890")
	t.Setenv("AGY_OAUTH_TOKEN_PATH", "/host/should-be-stripped")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/run/user/1000/bus")
	t.Setenv("GEMINI_API_KEY", "host-secret-key")

	isoHome := filepath.Join(t.TempDir(), "acct-home")
	env := BuildIsolatedEnv(isoHome)
	envMap := map[string]string{}
	for _, kv := range env {
		idx := strings.IndexByte(kv, '=')
		if idx > 0 {
			envMap[kv[:idx]] = kv[idx+1:]
		}
	}

	if envMap["HOME"] != isoHome {
		t.Fatalf("expected HOME=%q, got %q", isoHome, envMap["HOME"])
	}
	if envMap["XDG_CONFIG_HOME"] != filepath.Join(isoHome, ".config") {
		t.Fatalf("unexpected XDG_CONFIG_HOME=%q", envMap["XDG_CONFIG_HOME"])
	}
	if envMap["HTTP_PROXY"] != "http://127.0.0.1:7890" {
		t.Fatalf("expected HTTP_PROXY preserved, got %q", envMap["HTTP_PROXY"])
	}
	if envMap["DBUS_SESSION_BUS_ADDRESS"] != "" {
		t.Fatalf("expected empty DBUS_SESSION_BUS_ADDRESS, got %q", envMap["DBUS_SESSION_BUS_ADDRESS"])
	}
	if _, exists := envMap["AGY_OAUTH_TOKEN_PATH"]; exists {
		t.Fatalf("expected AGY_OAUTH_TOKEN_PATH stripped from isolated env")
	}
	if _, exists := envMap["GEMINI_API_KEY"]; exists {
		t.Fatalf("expected GEMINI_API_KEY stripped from isolated env")
	}
}

func TestManagerMultiAccountLoginDedupSwitchAndRemove(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}

	dataDir := filepath.Join(t.TempDir(), "agy-isolated")
	mgr, err := NewManager(dataDir, exe)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	defer mgr.Close()
	mgr.SetCommandArgs([]string{mockLoginFlag, "--", "mock-login"}, []string{mockLoginFlag, "--", "mock-logout"})

	// Initially empty -> falls back to guest-home.
	acct0, home0, _ := mgr.ActiveEnv()
	if acct0 != nil || home0 != mgr.GuestHome() {
		t.Fatalf("expected nil active account and guest-home initially, got acct=%v home=%q", acct0, home0)
	}

	// 1. Start and cancel a login flow -> staging dir cleaned up.
	cancelFlow, err := mgr.StartLogin(context.Background())
	if err != nil {
		t.Fatalf("StartLogin (cancel) failed: %v", err)
	}
	if !strings.HasPrefix(cancelFlow.AuthURL, "https://accounts.google.com/o/oauth2/auth?") {
		t.Fatalf("unexpected auth URL: %q", cancelFlow.AuthURL)
	}
	if !mgr.CancelLogin(cancelFlow.FlowID) {
		t.Fatalf("expected CancelLogin to return true")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "staging-login", cancelFlow.FlowID)); !os.IsNotExist(err) {
		t.Fatalf("expected staging dir cleaned after cancel")
	}

	// 2. Login first account (alice@example.com).
	f1, err := mgr.StartLogin(context.Background())
	if err != nil {
		t.Fatalf("StartLogin #1 failed: %v", err)
	}
	a1, isNew1, err := mgr.CompleteLogin(context.Background(), f1.FlowID, "code:alice@example.com", "Main Pro")
	if err != nil {
		t.Fatalf("CompleteLogin #1 failed: %v", err)
	}
	if !isNew1 || a1.Email != "alice@example.com" || a1.Label != "Main Pro" {
		t.Fatalf("unexpected account #1: isNew=%v acct=%+v", isNew1, a1)
	}

	// Drop a fake conversation file in alice's isolated home to verify re-login preserves it.
	a1Home, _, ok := mgr.AccountEnv(a1.ID)
	if !ok {
		t.Fatalf("AccountEnv for alice missing")
	}
	convMarker := filepath.Join(a1Home, ".gemini", "antigravity-cli", "conversations", "keep-me.pb")
	_ = os.MkdirAll(filepath.Dir(convMarker), 0700)
	_ = os.WriteFile(convMarker, []byte("history"), 0600)

	// 3. Re-login same email (case-insensitive) -> updates in place, keeps ID and conversations.
	f1b, err := mgr.StartLogin(context.Background())
	if err != nil {
		t.Fatalf("StartLogin #1b failed: %v", err)
	}
	a1b, isNew1b, err := mgr.CompleteLogin(context.Background(), f1b.FlowID, "code:ALICE@example.com", "Main Pro Updated")
	if err != nil {
		t.Fatalf("CompleteLogin #1b failed: %v", err)
	}
	if isNew1b || a1b.ID != a1.ID || a1b.Label != "Main Pro Updated" {
		t.Fatalf("expected in-place update for duplicate email, got isNew=%v acct=%+v", isNew1b, a1b)
	}
	if _, err := os.Stat(convMarker); err != nil {
		t.Fatalf("expected conversation file preserved on re-login: %v", err)
	}

	// 4. Login second account (bob@example.com).
	f2, err := mgr.StartLogin(context.Background())
	if err != nil {
		t.Fatalf("StartLogin #2 failed: %v", err)
	}
	a2, isNew2, err := mgr.CompleteLogin(context.Background(), f2.FlowID, "code:bob@example.com", "Backup")
	if err != nil {
		t.Fatalf("CompleteLogin #2 failed: %v", err)
	}
	if !isNew2 || a2.ID == a1.ID || a2.Email != "bob@example.com" {
		t.Fatalf("unexpected account #2: isNew=%v acct=%+v", isNew2, a2)
	}

	// Verify accounts.json never leaks raw OAuth tokens.
	storeBytes, err := os.ReadFile(filepath.Join(dataDir, "accounts.json"))
	if err != nil {
		t.Fatalf("read accounts.json: %v", err)
	}
	if strings.Contains(string(storeBytes), "secret-access-") || strings.Contains(string(storeBytes), "secret-refresh-") {
		t.Fatalf("accounts.json leaked raw OAuth token material!")
	}

	// 5. Switch active account to Bob, then delete Bob -> falls back to Alice.
	if _, _, _, err := mgr.SetActive(a2.ID); err != nil {
		t.Fatalf("SetActive bob failed: %v", err)
	}
	wasActive, nextAcct, _, _, err := mgr.Remove(context.Background(), a2.ID)
	if err != nil {
		t.Fatalf("Remove bob failed: %v", err)
	}
	if !wasActive || nextAcct == nil || nextAcct.ID != a1.ID {
		t.Fatalf("expected fallback to alice after removing active bob, got wasActive=%v next=%+v", wasActive, nextAcct)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "accounts", a2.ID)); !os.IsNotExist(err) {
		t.Fatalf("expected bob isolated directory removed")
	}
}
