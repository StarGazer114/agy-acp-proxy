package server

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"agy_acp/internal/accounts"
	"agy_acp/internal/quota"
)

const (
	maxFailoverEvents          = 20
	defaultInFlightWaitLimit   = 10 * time.Second
	failoverQuotaProbeTimeout  = 8 * time.Second
	failoverInFlightPollPeriod = 100 * time.Millisecond
)

// FailoverEvent records one automatic account switch triggered by a 429 / quota exhaustion error.
type FailoverEvent struct {
	Timestamp time.Time `json:"timestamp"`
	FromID    string    `json:"from_account_id"`
	FromEmail string    `json:"from_email,omitempty"`
	ToID      string    `json:"to_account_id"`
	ToEmail   string    `json:"to_email,omitempty"`
	ModelID   string    `json:"model_id"`
	Family    string    `json:"family"`
	Reason    string    `json:"reason,omitempty"`
}

type cooldownKey struct {
	AccountID string
	Family    string
}

type failoverTracker struct {
	mu                sync.Mutex
	switchMu          sync.Mutex
	cooldowns         map[cooldownKey]time.Time
	events            []FailoverEvent
	inFlightWaitLimit time.Duration
}

func newFailoverTracker() *failoverTracker {
	return &failoverTracker{
		cooldowns:         map[cooldownKey]time.Time{},
		events:            []FailoverEvent{},
		inFlightWaitLimit: defaultInFlightWaitLimit,
	}
}

func (f *failoverTracker) MarkCooldown(accountID, family string, dur time.Duration) {
	if accountID == "" || dur <= 0 {
		return
	}
	if family == "" {
		family = "other"
	}
	until := time.Now().UTC().Add(dur)
	f.mu.Lock()
	key := cooldownKey{AccountID: accountID, Family: family}
	if prev, ok := f.cooldowns[key]; !ok || until.After(prev) {
		f.cooldowns[key] = until
	}
	f.mu.Unlock()
}

func (f *failoverTracker) ClearAccount(accountID string) {
	if accountID == "" {
		return
	}
	f.mu.Lock()
	for k := range f.cooldowns {
		if k.AccountID == accountID {
			delete(f.cooldowns, k)
		}
	}
	f.mu.Unlock()
}

func (f *failoverTracker) IsCoolingDown(accountID, family string, now time.Time) bool {
	if accountID == "" {
		return false
	}
	if family == "" {
		family = "other"
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	key := cooldownKey{AccountID: accountID, Family: family}
	until, ok := f.cooldowns[key]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(f.cooldowns, key)
		return false
	}
	return true
}

func (f *failoverTracker) ActiveCooldowns(accountID string, now time.Time) map[string]time.Time {
	if accountID == "" {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out map[string]time.Time
	for k, until := range f.cooldowns {
		if !now.Before(until) {
			delete(f.cooldowns, k)
			continue
		}
		if k.AccountID == accountID {
			if out == nil {
				out = map[string]time.Time{}
			}
			out[k.Family] = until
		}
	}
	return out
}

func (f *failoverTracker) RecordEvent(ev FailoverEvent) {
	f.mu.Lock()
	f.events = append([]FailoverEvent{ev}, f.events...)
	if len(f.events) > maxFailoverEvents {
		f.events = f.events[:maxFailoverEvents]
	}
	f.mu.Unlock()
}

func (f *failoverTracker) RecentEvents() []FailoverEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.events) == 0 {
		return []FailoverEvent{}
	}
	out := make([]FailoverEvent, len(f.events))
	copy(out, f.events)
	return out
}

// modelQuotaFamily maps a model ID to its Antigravity shared quota pool family ("gemini", "claude", or "other").
func modelQuotaFamily(modelID string) string {
	lower := strings.ToLower(strings.TrimSpace(modelID))
	switch {
	case strings.Contains(lower, "gemini"):
		return "gemini"
	case strings.Contains(lower, "claude") || strings.Contains(lower, "anthropic") || strings.Contains(lower, "gpt"):
		return "claude"
	default:
		return "other"
	}
}

// snapshotFamilyRemainingPct returns the minimum remaining percentage across matching quota windows
// (e.g. both weekly and 5h buckets) for the requested model family.
func snapshotFamilyRemainingPct(snap quota.Snapshot, family, modelID string) (float64, bool) {
	if !snap.Available {
		return 0, false
	}

	found := false
	minPct := 100.0
	record := func(pct float64) {
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		if !found || pct < minPct {
			minPct = pct
			found = true
		}
	}

	for _, g := range snap.Groups {
		gName := strings.ToLower(g.DisplayName)
		for _, b := range g.Buckets {
			bID := strings.ToLower(b.BucketID)
			match := false
			switch family {
			case "gemini":
				match = strings.Contains(gName, "gemini") || strings.HasPrefix(bID, "1p-") || strings.Contains(bID, "gemini")
			case "claude":
				match = strings.Contains(gName, "claude") || strings.Contains(gName, "gpt") || strings.HasPrefix(bID, "3p-") || strings.Contains(bID, "claude")
			default:
				match = true
			}
			if match {
				record(b.RemainingPercent)
			}
		}
	}
	if found {
		return minPct, true
	}

	for _, p := range snap.Pools {
		pName := strings.ToLower(p.PoolName)
		if family == "other" || strings.Contains(pName, family) {
			record(p.RemainingPercent)
		}
	}
	if found {
		return minPct, true
	}

	lowerModel := strings.ToLower(strings.TrimSpace(modelID))
	for _, m := range snap.Models {
		mID := strings.ToLower(m.ModelID)
		if (lowerModel != "" && (mID == lowerModel || strings.HasPrefix(mID, lowerModel))) ||
			(family != "other" && strings.Contains(mID, family)) {
			record(m.RemainingPercent)
		}
	}
	if found {
		return minPct, true
	}

	return 0, false
}

type failoverOutcome struct {
	FromAccountID string
	FromEmail     string
	ToAccountID   string
	ToEmail       string
	ReusedActive  bool
	KnownQuota    bool
	RemainingPct  float64
}

type failoverCandidate struct {
	account      accounts.Account
	origIndex    int
	knownQuota   bool
	remainingPct float64
}

func (s *Server) waitForOtherInFlightClear(ctx context.Context) bool {
	if s.sessionMgr.InFlightCount() == 0 {
		return true
	}
	limit := s.failover.inFlightWaitLimit
	if limit <= 0 {
		limit = defaultInFlightWaitLimit
	}
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	ticker := time.NewTicker(failoverInFlightPollPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return s.sessionMgr.InFlightCount() == 0
		case <-ticker.C:
			if s.sessionMgr.InFlightCount() == 0 {
				return true
			}
		}
	}
}

// tryAutoFailover attempts to switch the isolated active account to the best backup account
// with remaining quota for modelID after failedAccountID hit a 429 / quota-exhausted error.
//
// Caller must already have aborted/released its own turn on failedAccountID so InFlightCount
// only reflects other unrelated concurrent requests.
func (s *Server) tryAutoFailover(
	ctx context.Context,
	failedAccountID string,
	modelID string,
	triggerErr error,
	tried map[string]bool,
) (*failoverOutcome, error) {
	cfg := s.getConfig()
	if !cfg.AutoFailover || s.accountMgr == nil {
		return nil, nil
	}

	family := modelQuotaFamily(modelID)
	cooldown := time.Duration(cfg.AutoFailoverCooldownSeconds) * time.Second
	if cooldown <= 0 {
		cooldown = 300 * time.Second
	}

	if failedAccountID != "" {
		tried[failedAccountID] = true
		s.failover.MarkCooldown(failedAccountID, family, cooldown)
		if s.multiQuota != nil {
			s.multiQuota.InvalidateAccount(failedAccountID)
		}
	}

	s.failover.switchMu.Lock()
	defer s.failover.switchMu.Unlock()

	now := time.Now().UTC()
	var failedEmail string
	if failedAccountID != "" {
		if a, _, ok := s.accountMgr.Get(failedAccountID); ok && a != nil {
			failedEmail = a.Email
		}
	}

	// Coalesce concurrent failovers: if another request already switched to a fresh eligible account, reuse it.
	if curAcct, _, _ := s.accountMgr.ActiveEnv(); curAcct != nil &&
		curAcct.ID != "" &&
		curAcct.ID != failedAccountID &&
		!tried[curAcct.ID] &&
		!s.failover.IsCoolingDown(curAcct.ID, family, now) {
		log.Printf("[failover] coalescing request onto already-switched active account %s (%s) for model=%s family=%s",
			curAcct.Email, curAcct.ID, modelID, family)
		return &failoverOutcome{
			FromAccountID: failedAccountID,
			FromEmail:     failedEmail,
			ToAccountID:   curAcct.ID,
			ToEmail:       curAcct.Email,
			ReusedActive:  true,
		}, nil
	}

	// Build candidate list excluding already-tried and cooled-down accounts.
	allAccounts, _ := s.accountMgr.List()
	candidates := make([]failoverCandidate, 0, len(allAccounts))
	targets := make([]quota.AccountTarget, 0, len(allAccounts))
	for idx, acct := range allAccounts {
		if tried[acct.ID] || s.failover.IsCoolingDown(acct.ID, family, now) {
			continue
		}
		candidates = append(candidates, failoverCandidate{
			account:   acct,
			origIndex: idx,
		})
		if home, env, ok := s.accountMgr.AccountEnv(acct.ID); ok {
			targets = append(targets, quota.AccountTarget{
				ID:      acct.ID,
				HomeDir: home,
				Env:     env,
			})
		}
	}
	if len(candidates) == 0 {
		log.Printf("[failover] no eligible backup accounts remaining for model=%s family=%s (failed=%s)",
			modelID, family, failedAccountID)
		return nil, nil
	}

	// Probe candidate quotas using cached TTL (fast when warm) to pick the account with highest remaining quota.
	var snaps map[string]quota.Snapshot
	if len(targets) > 0 {
		if s.multiQuota == nil {
			s.multiQuota = quota.NewMultiFetcher(quota.DefaultEndpoint, s.agyBin)
		}
		qCtx, qCancel := context.WithTimeout(ctx, failoverQuotaProbeTimeout)
		snaps = s.multiQuota.FetchAll(qCtx, targets, time.Duration(cfg.QuotaCacheTTLSeconds)*time.Second, false)
		qCancel()
	}

	eligible := make([]failoverCandidate, 0, len(candidates))
	for _, c := range candidates {
		if snaps != nil {
			if snap, ok := snaps[c.account.ID]; ok {
				if pct, known := snapshotFamilyRemainingPct(snap, family, modelID); known {
					c.knownQuota = true
					c.remainingPct = pct
					if pct <= 0 {
						// Skip candidates already confirmed at 0% remaining quota for this family.
						s.failover.MarkCooldown(c.account.ID, family, cooldown)
						continue
					}
				}
			}
		}
		eligible = append(eligible, c)
	}
	if len(eligible) == 0 {
		log.Printf("[failover] all backup accounts have 0%% remaining %s quota for model=%s", family, modelID)
		return nil, nil
	}

	// Rank: known positive quota first -> higher remaining % -> least recently used -> stable list order.
	sort.SliceStable(eligible, func(i, j int) bool {
		a, b := eligible[i], eligible[j]
		if a.knownQuota != b.knownQuota {
			return a.knownQuota
		}
		if a.knownQuota && a.remainingPct != b.remainingPct {
			return a.remainingPct > b.remainingPct
		}
		if !a.account.LastUsedAt.Equal(b.account.LastUsedAt) {
			return a.account.LastUsedAt.Before(b.account.LastUsedAt)
		}
		return a.origIndex < b.origIndex
	})

	// Protect other active in-flight streams on the old account from abrupt termination.
	if !s.waitForOtherInFlightClear(ctx) {
		log.Printf("[failover] skipped automatic switch from %s: %d other request(s) still in flight",
			failedAccountID, s.sessionMgr.InFlightCount())
		return nil, nil
	}

	best := eligible[0]
	acct, err := s.activateIsolatedAccountForFailover(ctx, best.account.ID)
	if err != nil {
		return nil, fmt.Errorf("auto-failover switch to %s failed: %w", best.account.Email, err)
	}

	reason := compactFailoverReason(triggerErr)
	s.failover.RecordEvent(FailoverEvent{
		Timestamp: time.Now().UTC(),
		FromID:    failedAccountID,
		FromEmail: failedEmail,
		ToID:      acct.ID,
		ToEmail:   acct.Email,
		ModelID:   modelID,
		Family:    family,
		Reason:    reason,
	})

	quotaDesc := "quota=unknown"
	if best.knownQuota {
		quotaDesc = fmt.Sprintf("%s_quota=%.1f%%", family, best.remainingPct)
	}
	log.Printf("[failover] 429 quota exhausted on %s (%s) -> auto-switched to %s (%s) [%s] model=%s",
		failedEmail, failedAccountID, acct.Email, acct.ID, quotaDesc, modelID)

	return &failoverOutcome{
		FromAccountID: failedAccountID,
		FromEmail:     failedEmail,
		ToAccountID:   acct.ID,
		ToEmail:       acct.Email,
		KnownQuota:    best.knownQuota,
		RemainingPct:  best.remainingPct,
	}, nil
}

// activateIsolatedAccountForFailover switches the active isolated account and restarts `agy acp`
// without blocking the retried request on a synchronous quota HTTP round-trip.
func (s *Server) activateIsolatedAccountForFailover(ctx context.Context, accountID string) (*accounts.Account, error) {
	acct, home, env, err := s.accountMgr.SetActive(accountID)
	if err != nil {
		return nil, err
	}

	s.sessionMgr.MarkAllClosedInACP()
	s.sessionMgr.SetActiveAccount(acct.ID)

	if err := s.acpClient.SwitchHome(ctx, home, env); err != nil {
		return nil, err
	}

	if cat, err := s.acpClient.ListModels(ctx); err == nil && cat.Tier != nil {
		s.accountMgr.UpdateTier(acct.ID, cat.Tier.ID, cat.Tier.Name)
		acct.TierID = cat.Tier.ID
		acct.TierName = cat.Tier.Name
	}

	return acct, nil
}

func compactFailoverReason(err error) string {
	if err == nil {
		return "quota_exhausted"
	}
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 160 {
		msg = msg[:160] + "..."
	}
	return msg
}
