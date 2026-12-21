package quota

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func writeMockTokenFile(t *testing.T, path, accessToken, refreshToken, expiry string) {
	t.Helper()
	payload := map[string]interface{}{
		"token": map[string]string{
			"access_token":  accessToken,
			"refresh_token": refreshToken,
			"token_type":    "Bearer",
			"expiry":        expiry,
		},
		"auth_method":    "consumer",
		"id_token_email": "tester@example.com",
	}
	b, _ := json.Marshal(payload)
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatalf("write mock token file: %v", err)
	}
}

func TestFetcherQuotaAggregationCacheRefreshAndSecretSafety(t *testing.T) {
	tmpDir := t.TempDir()
	tokenPath := filepath.Join(tmpDir, "antigravity-oauth-token")
	const secretAccess = "mock-access-token-xyz"
	const secretAccessNew = "mock-access-token-refreshed"
	const secretRefresh = "mock-refresh-token-abc"

	writeMockTokenFile(t, tokenPath, secretAccess, secretRefresh, time.Now().Add(30*time.Minute).UTC().Format(time.RFC3339))

	var loadCalls int32
	var summaryCalls int32
	var requireRefreshedToken int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		expected := "Bearer " + secretAccess
		if atomic.LoadInt32(&requireRefreshedToken) == 1 {
			expected = "Bearer " + secretAccessNew
		}
		if auth != expected {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"unauthorized"}}`))
			return
		}

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1internal:loadCodeAssist":
			atomic.AddInt32(&loadCalls, 1)
			_, _ = w.Write([]byte(`{
				"currentTier": {"id": "free-tier", "name": "Antigravity"},
				"paidTier": {
					"id": "g1-pro-tier",
					"name": "Google AI Pro",
					"description": "Google AI Pro",
					"upgradeSubscriptionUri": "https://antigravity.google/g1-upgrade"
				},
				"cloudaicompanionProject": "proj-123"
			}`))
		case "/v1internal:retrieveUserQuotaSummary":
			atomic.AddInt32(&summaryCalls, 1)
			_, _ = w.Write([]byte(`{
				"groups": [{
					"displayName": "Claude and GPT models",
					"description": "Models within this group: Claude Opus 5.5, Claude Sonnet 5.5",
					"buckets": [
						{"bucketId": "3p-weekly", "displayName": "Weekly Limit Remaining", "window": "weekly", "remainingFraction": 0.5, "resetTime": "2026-12-08T16:40:32Z", "description": "6 days"},
						{"bucketId": "3p-5h", "displayName": "Five Hour Limit Remaining", "window": "5h", "remainingFraction": 1}
					]
				}],
				"description": "Quota summary desc"
			}`))
		case "/v1internal:retrieveUserQuota":
			_, _ = w.Write([]byte(`{
				"buckets": [
					{"modelId": "claude-opus-5-5-high", "remainingFraction": 1, "resetTime": "2026-12-02T21:20:15Z", "tokenType": "WTUS"},
					{"modelId": "gemini-3-flash", "remainingFraction": 0.5627274, "resetTime": "2026-12-02T18:18:30Z", "tokenType": "WTUS"}
				]
			}`))
		case "/v1internal:fetchAvailableModels":
			_, _ = w.Write([]byte(`{
				"models": {
					"claude-opus-5-5-high": {"displayName": "Claude Opus 5.5 (High)", "recommended": true, "quotaInfo": {"remainingFraction": 1, "resetTime": "2026-12-02T21:20:15Z"}},
					"gemini-3-flash": {"displayName": "Gemini 3 Flash", "recommended": true, "quotaInfo": {"remainingFraction": 0.5627274, "resetTime": "2026-12-02T18:18:30Z"}}
				}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var refreshCalls int32
	fetcher := NewFetcher(srv.URL, tokenPath, func(ctx context.Context) error {
		atomic.AddInt32(&refreshCalls, 1)
		writeMockTokenFile(t, tokenPath, secretAccessNew, secretRefresh, time.Now().Add(1*time.Hour).UTC().Format(time.RFC3339))
		return nil
	})

	// 1. Live fetch.
	snap := fetcher.Fetch(context.Background(), 60*time.Second, false)
	if !snap.Available || snap.FromCache {
		t.Fatalf("expected live available snapshot, got %+v", snap)
	}
	if snap.Account.TierName != "Google AI Pro" || snap.Account.Email != "tester@example.com" || !snap.Account.HasProject {
		t.Fatalf("unexpected account info: %+v", snap.Account)
	}
	if len(snap.Groups) != 1 || len(snap.Groups[0].Buckets) != 2 || snap.Groups[0].Buckets[0].RemainingPercent != 50 {
		t.Fatalf("unexpected groups: %+v", snap.Groups)
	}
	if len(snap.Pools) != 2 || snap.Pools[0].PoolName != "Gemini 模型额度池" || snap.Pools[0].RemainingPercent != 56.3 {
		t.Fatalf("unexpected pools: %+v", snap.Pools)
	}

	// Ensure serialized JSON never leaks raw access/refresh tokens.
	rawJSON, _ := json.Marshal(snap)
	if strings.Contains(string(rawJSON), secretAccess) || strings.Contains(string(rawJSON), secretRefresh) {
		t.Fatalf("snapshot JSON leaked OAuth token material!")
	}

	// 2. Cached hit (no new upstream HTTP calls).
	snapCached := fetcher.Fetch(context.Background(), 60*time.Second, false)
	if !snapCached.FromCache || atomic.LoadInt32(&loadCalls) != 1 || atomic.LoadInt32(&summaryCalls) != 1 {
		t.Fatalf("expected cached hit without upstream calls, fromCache=%v load=%d summary=%d",
			snapCached.FromCache, loadCalls, summaryCalls)
	}

	// 3. Force refresh with 401 triggers refreshFn once and succeeds.
	atomic.StoreInt32(&requireRefreshedToken, 1)
	snapRefreshed := fetcher.Fetch(context.Background(), 60*time.Second, true)
	if !snapRefreshed.Available || snapRefreshed.FromCache {
		t.Fatalf("expected refreshed live snapshot, got %+v", snapRefreshed)
	}
	if atomic.LoadInt32(&refreshCalls) != 1 {
		t.Fatalf("expected refreshFn called once, got %d", refreshCalls)
	}
}

func TestParseCLIUsageJSON(t *testing.T) {
	raw := []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.8082,"reset_time":"2026-12-13T12:26:21Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.7738,"reset_time":"2026-12-07T18:33:53Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.5,"reset_time":"2026-12-08T16:40:32Z"},{"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`)
	snap, err := ParseCLIUsageJSON(raw)
	if err != nil {
		t.Fatalf("ParseCLIUsageJSON failed: %v", err)
	}
	if !snap.Available || len(snap.Groups) != 2 {
		t.Fatalf("expected 2 groups, got %+v", snap)
	}
	if snap.Groups[0].Buckets[0].BucketID != "gemini-weekly" || snap.Groups[0].Buckets[0].RemainingPercent != 80.8 {
		t.Fatalf("unexpected gemini-weekly bucket: %+v", snap.Groups[0].Buckets[0])
	}
	if snap.Groups[1].Buckets[1].ResetTime != "" {
		t.Fatalf("expected epoch reset_time to be normalized to empty, got %q", snap.Groups[1].Buckets[1].ResetTime)
	}
}

func TestUnifiedTokenFallbackAndSelection(t *testing.T) {
	tmpDir := t.TempDir()
	legacyPath := filepath.Join(tmpDir, "antigravity-oauth-token")
	unifiedPath := filepath.Join(tmpDir, "antigravity-oauth-token-unified")

	// Only unified exists -> legacy path falls back to unified automatically.
	writeMockTokenFile(t, unifiedPath, "tok-unified", "ref-unified", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))

	if got := resolveDefaultTokenPathInDir(tmpDir); got != unifiedPath {
		t.Fatalf("expected unified path %q, got %q", unifiedPath, got)
	}

	f := NewFetcher("http://127.0.0.1:1", legacyPath, nil)
	tf, expired, err := f.readTokenFile()
	if err != nil {
		t.Fatalf("expected fallback read from unified file, got err: %v", err)
	}
	if expired || tf.Token.AccessToken != "tok-unified" || tf.Email != "tester@example.com" {
		t.Fatalf("unexpected token read: expired=%v email=%q", expired, tf.Email)
	}

	// Both exist -> resolveDefaultTokenPathInDir picks the more recently modified one.
	oldTime := time.Now().Add(-10 * time.Minute)
	newTime := time.Now().Add(-1 * time.Minute)
	writeMockTokenFile(t, legacyPath, "tok-legacy", "ref-legacy", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	_ = os.Chtimes(unifiedPath, oldTime, oldTime)
	_ = os.Chtimes(legacyPath, newTime, newTime)
	if got := resolveDefaultTokenPathInDir(tmpDir); got != legacyPath {
		t.Fatalf("expected newer legacy path %q, got %q", legacyPath, got)
	}

	_ = os.Chtimes(unifiedPath, time.Now(), time.Now())
	if got := resolveDefaultTokenPathInDir(tmpDir); got != unifiedPath {
		t.Fatalf("expected newer unified path %q, got %q", unifiedPath, got)
	}
}
