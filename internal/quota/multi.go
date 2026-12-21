package quota

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// AccountTarget identifies an isolated account profile to query quota for.
type AccountTarget struct {
	ID      string
	HomeDir string
	Env     []string
}

// MultiFetcher manages per-account isolated quota Fetchers with independent TTL caches.
type MultiFetcher struct {
	endpoint string
	agyBin   string

	mu       sync.Mutex
	fetchers map[string]*Fetcher
}

// NewMultiFetcher creates a MultiFetcher targeting endpoint and using agyBin for CLI quota queries.
func NewMultiFetcher(endpoint, agyBin string) *MultiFetcher {
	ep := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if ep == "" {
		ep = DefaultEndpoint
	}
	return &MultiFetcher{
		endpoint: ep,
		agyBin:   strings.TrimSpace(agyBin),
		fetchers: map[string]*Fetcher{},
	}
}

func (m *MultiFetcher) getOrCreate(target AccountTarget) *Fetcher {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f, ok := m.fetchers[target.ID]; ok {
		// Re-bind if homeDir changed.
		expectedDir := filepath.Join(strings.TrimSpace(target.HomeDir), ".gemini", "antigravity-cli")
		f.mu.Lock()
		same := f.isolatedDir == expectedDir
		f.mu.Unlock()
		if same {
			return f
		}
	}
	tokenPath := resolveDefaultTokenPathInDir(filepath.Join(strings.TrimSpace(target.HomeDir), ".gemini", "antigravity-cli"))
	f := NewFetcher(m.endpoint, tokenPath, nil)
	if m.agyBin != "" {
		f.SetAgyBinary(m.agyBin)
	}
	f.SetIsolatedEnv(target.HomeDir, target.Env)
	m.fetchers[target.ID] = f
	return f
}

// FetchForAccount returns the quota snapshot for a single isolated account.
func (m *MultiFetcher) FetchForAccount(ctx context.Context, target AccountTarget, ttl time.Duration, forceRefresh bool) Snapshot {
	if strings.TrimSpace(target.ID) == "" || strings.TrimSpace(target.HomeDir) == "" {
		snap := emptySnapshot(int(ttl.Seconds()))
		snap.Error = "尚未登录任何 AGY 账号"
		return snap
	}
	f := m.getOrCreate(target)
	return f.Fetch(ctx, ttl, forceRefresh)
}

// FetchAll fetches quota snapshots for all supplied targets with bounded concurrency.
func (m *MultiFetcher) FetchAll(ctx context.Context, targets []AccountTarget, ttl time.Duration, forceRefresh bool) map[string]Snapshot {
	out := make(map[string]Snapshot, len(targets))
	if len(targets) == 0 {
		return out
	}

	const maxConcurrency = 4
	sem := make(chan struct{}, maxConcurrency)
	var (
		wg    sync.WaitGroup
		outMu sync.Mutex
	)
	for _, t := range targets {
		target := t
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			snap := m.FetchForAccount(ctx, target, ttl, forceRefresh)
			outMu.Lock()
			out[target.ID] = snap
			outMu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// InvalidateAccount clears cached quota data for one account.
func (m *MultiFetcher) InvalidateAccount(accountID string) {
	m.mu.Lock()
	f := m.fetchers[accountID]
	m.mu.Unlock()
	if f != nil {
		f.InvalidateCache()
	}
}

// RemoveAccount removes the cached fetcher for a deleted account.
func (m *MultiFetcher) RemoveAccount(accountID string) {
	m.mu.Lock()
	delete(m.fetchers, accountID)
	m.mu.Unlock()
}

// InvalidateAll clears cached quota data across all accounts.
func (m *MultiFetcher) InvalidateAll() {
	m.mu.Lock()
	list := make([]*Fetcher, 0, len(m.fetchers))
	for _, f := range m.fetchers {
		list = append(list, f)
	}
	m.mu.Unlock()
	for _, f := range list {
		f.InvalidateCache()
	}
}
