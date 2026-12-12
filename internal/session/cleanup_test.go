package session

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"agy_acp/internal/acp"
)

func TestSessionCleanupSyncsCLIDeletion(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")

	var (
		mu      sync.Mutex
		deleted []string
	)
	client := acp.NewCustomClient("noop", nil, false)
	client.SetDeletePersistedHook(func(ctx context.Context, ids []string) error {
		mu.Lock()
		deleted = append(deleted, ids...)
		mu.Unlock()
		return nil
	})
	takeDeleted := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := append([]string(nil), deleted...)
		sort.Strings(out)
		deleted = nil
		return out
	}

	mgr, err := NewManager(client, storePath, 16, 10*time.Minute, 1*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	now := time.Now().UTC()
	mgr.mu.Lock()
	// 1. Expired closed session (> persistTTL) -> must be removed & deleted from CLI.
	mgr.sessions["sess-expired-closed"] = &SessionRecord{
		SessionID:  "sess-expired-closed",
		MsgHashes:  []string{"h1"},
		OpenInACP:  false,
		LastUsedAt: now.Add(-2 * time.Hour),
	}
	// 2. Expired open session (> persistTTL) -> must be closed, removed & deleted from CLI.
	mgr.sessions["sess-expired-open"] = &SessionRecord{
		SessionID:  "sess-expired-open",
		MsgHashes:  []string{"h1"},
		OpenInACP:  true,
		LastUsedAt: now.Add(-2 * time.Hour),
	}
	// 3. Idle open session (> idleCloseTTL, < persistTTL) -> must ONLY close in ACP, NEVER delete from CLI!
	mgr.sessions["sess-idle-keep"] = &SessionRecord{
		SessionID:  "sess-idle-keep",
		MsgHashes:  []string{"h1"},
		OpenInACP:  true,
		LastUsedAt: now.Add(-20 * time.Minute),
	}
	// 4. Fresh session -> untouched.
	mgr.sessions["sess-fresh"] = &SessionRecord{
		SessionID:  "sess-fresh",
		MsgHashes:  []string{"h1"},
		OpenInACP:  true,
		LastUsedAt: now.Add(-1 * time.Minute),
	}
	mgr.mu.Unlock()

	mgr.runCleanupPass(context.Background())

	gotExpired := takeDeleted()
	wantExpired := []string{"sess-expired-closed", "sess-expired-open"}
	if !reflect.DeepEqual(gotExpired, wantExpired) {
		t.Fatalf("runCleanupPass CLI deleted mismatch: got %v, want %v", gotExpired, wantExpired)
	}
	if _, ok := mgr.sessions["sess-idle-keep"]; !ok || mgr.sessions["sess-idle-keep"].OpenInACP {
		t.Fatalf("idle session should stay tracked with OpenInACP=false, got %+v", mgr.sessions["sess-idle-keep"])
	}

	// Manual DeleteSession must also delete from CLI.
	if !mgr.DeleteSession(context.Background(), "sess-idle-keep") {
		t.Fatalf("DeleteSession returned false for sess-idle-keep")
	}
	if got := takeDeleted(); !reflect.DeepEqual(got, []string{"sess-idle-keep"}) {
		t.Fatalf("DeleteSession CLI deleted mismatch: got %v, want [sess-idle-keep]", got)
	}

	// ClearAll must delete all remaining tracked sessions from CLI (open or closed).
	mgr.mu.Lock()
	mgr.sessions["sess-closed-rem"] = &SessionRecord{
		SessionID:  "sess-closed-rem",
		MsgHashes:  []string{"h1"},
		OpenInACP:  false,
		LastUsedAt: now,
	}
	mgr.mu.Unlock()

	cleared := mgr.ClearAll(context.Background())
	if cleared != 2 {
		t.Fatalf("ClearAll expected 2, got %d", cleared)
	}
	if got := takeDeleted(); !reflect.DeepEqual(got, []string{"sess-closed-rem", "sess-fresh"}) {
		t.Fatalf("ClearAll CLI deleted mismatch: got %v, want [sess-closed-rem sess-fresh]", got)
	}
}

func TestLoadStoreCleansExpiredSessionsFromCLI(t *testing.T) {
	tmpDir := t.TempDir()
	storePath := filepath.Join(tmpDir, "sessions.json")

	now := time.Now().UTC()
	seed := `{
  "version": 2,
  "sessions": [
    {"session_id": "boot-expired-1", "msg_hashes": ["h1"], "last_used_at": "` + now.Add(-48*time.Hour).Format(time.RFC3339) + `"},
    {"session_id": "boot-fresh-1", "msg_hashes": ["h1"], "last_used_at": "` + now.Add(-5*time.Minute).Format(time.RFC3339) + `"}
  ]
}`
	if err := os.WriteFile(storePath, []byte(seed), 0600); err != nil {
		t.Fatalf("write seed: %v", err)
	}

	doneCh := make(chan []string, 1)
	client := acp.NewCustomClient("noop", nil, false)
	client.SetDeletePersistedHook(func(ctx context.Context, ids []string) error {
		doneCh <- append([]string(nil), ids...)
		return nil
	})

	mgr, err := NewManager(client, storePath, 16, 10*time.Minute, 24*time.Hour, false)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if len(mgr.ListSessions()) != 1 || mgr.ListSessions()[0].SessionID != "boot-fresh-1" {
		t.Fatalf("unexpected loaded sessions: %+v", mgr.ListSessions())
	}

	select {
	case got := <-doneCh:
		if !reflect.DeepEqual(got, []string{"boot-expired-1"}) {
			t.Fatalf("loadStore CLI deleted mismatch: got %v, want [boot-expired-1]", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for loadStore async CLI cleanup")
	}
}
