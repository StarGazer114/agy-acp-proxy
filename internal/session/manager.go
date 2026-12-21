package session

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"agy_acp/internal/acp"
	"agy_acp/internal/openai"
)

const (
	CacheStatusHit     = "HIT"
	CacheStatusResumed = "RESUMED"
	CacheStatusForked  = "FORKED"
	CacheStatusMiss    = "MISS"

	defaultCheckpointDepth    = 5
	defaultMaxSiblingBranches = 6
	defaultMaxInPlaceRegens   = 3
	defaultMaxTailEditRatio   = 0.35
)

// RPCacheOptions controls optional writing/RP warm-cache heuristics.
// All options default to false for strict zero-pollution context handling.
type RPCacheOptions struct {
	WarmRegen          bool // Reuse hot session_id for up to 3 consecutive regenerations (leaves rejected drafts in server history).
	TailEditContinuity bool // Reuse hot session_id when user makes minor edits (<=35%) to the last assistant reply before continuing.
	SystemDriftDelta   bool // Reuse hot session_id when dynamic Lorebook/World-Info system prompt changes, injecting a line-level diff.
}

type matchKind int

const (
	matchNone matchKind = iota
	matchExact
	matchWarmRegen
	matchTailEdit
	matchSystemDrift
)

// TokenTotals tracks cumulative prompt, cached, completion, and reasoning token usage.
type TokenTotals struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	UncachedInputTokens int64 `json:"uncached_input_tokens"`
	CachedTokens        int64 `json:"cached_tokens"`
	CachedWriteTokens   int64 `json:"cached_write_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	ReasoningTokens     int64 `json:"reasoning_tokens"`
	TotalTokens         int64 `json:"total_tokens"`
}

// TokensFromACPUsage converts an ACP usage payload into normalized OpenAI-aligned TokenTotals.
func TokensFromACPUsage(u *acp.ACPUsage) TokenTotals {
	if u == nil {
		return TokenTotals{}
	}
	promptTokens := int64(u.InputTokens)
	if u.TotalTokens == 0 || u.TotalTokens > u.InputTokens+u.OutputTokens {
		promptTokens = int64(u.InputTokens + u.CachedReadTokens + u.CachedWriteTokens)
	}
	total := int64(u.TotalTokens)
	if total == 0 {
		total = promptTokens + int64(u.OutputTokens)
	}
	return TokenTotals{
		PromptTokens:        promptTokens,
		UncachedInputTokens: int64(u.InputTokens),
		CachedTokens:        int64(u.CachedReadTokens),
		CachedWriteTokens:   int64(u.CachedWriteTokens),
		CompletionTokens:    int64(u.OutputTokens),
		ReasoningTokens:     int64(u.ThoughtTokens),
		TotalTokens:         total,
	}
}

// Add accumulates another TokenTotals into t.
func (t *TokenTotals) Add(other TokenTotals) {
	t.PromptTokens += other.PromptTokens
	t.UncachedInputTokens += other.UncachedInputTokens
	t.CachedTokens += other.CachedTokens
	t.CachedWriteTokens += other.CachedWriteTokens
	t.CompletionTokens += other.CompletionTokens
	t.ReasoningTokens += other.ReasoningTokens
	t.TotalTokens += other.TotalTokens
}

// ModelUsageStats tracks cumulative requests, cache hits, latency, and tokens per model.
type ModelUsageStats struct {
	ModelID        string      `json:"model_id"`
	Requests       int64       `json:"requests"`
	CacheHits      int64       `json:"cache_hits"`
	CacheResumes   int64       `json:"cache_resumes"`
	CacheForks     int64       `json:"cache_forks,omitempty"`
	CacheMisses    int64       `json:"cache_misses"`
	Errors         int64       `json:"errors"`
	Tokens         TokenTotals `json:"tokens"`
	TotalLatencyMs int64       `json:"total_latency_ms"`
	LastUsedAt     time.Time   `json:"last_used_at"`
}

// TurnLogEntry captures telemetry for one completed or failed completion request.
type TurnLogEntry struct {
	Timestamp       time.Time   `json:"timestamp"`
	SessionID       string      `json:"session_id"`
	AccountID       string      `json:"account_id,omitempty"`
	ModelID         string      `json:"model_id"`
	Mode            string      `json:"mode"`
	CacheStatus     string      `json:"cache_status"`
	MatchedMessages int         `json:"matched_messages"`
	TotalMessages   int         `json:"total_messages"`
	Stream          bool        `json:"stream"`
	LatencyMs       int64       `json:"latency_ms"`
	Tokens          TokenTotals `json:"tokens"`
	FinishReason    string      `json:"finish_reason,omitempty"`
	Error           string      `json:"error,omitempty"`
}

// SessionRecord stores committed conversation fingerprints and metadata for one ACP session.
type SessionRecord struct {
	SessionID       string      `json:"session_id"`
	AccountID       string      `json:"account_id,omitempty"`
	ParentSessionID string      `json:"parent_session_id,omitempty"`
	IsCheckpoint    bool        `json:"is_checkpoint,omitempty"`
	ExplicitKey     string      `json:"explicit_key,omitempty"`
	Mode            string      `json:"mode"`
	Cwd             string      `json:"cwd"`
	ModelID         string      `json:"model_id"`
	SystemPrompt    string      `json:"system_prompt,omitempty"`
	SystemHash      string      `json:"system_hash"`
	MsgHashes       []string    `json:"msg_hashes"`
	ConvHashes      []string    `json:"conv_hashes,omitempty"`
	OpenInACP       bool        `json:"-"`
	CreatedAt       time.Time   `json:"created_at"`
	LastUsedAt      time.Time   `json:"last_used_at"`
	HitCount        int64       `json:"hit_count"`
	TurnCount       int64       `json:"turn_count"`
	Tokens               TokenTotals `json:"tokens"`
	TotalLatencyMs       int64       `json:"total_latency_ms"`
	LastLatencyMs        int64       `json:"last_latency_ms"`
	LastContextUsed      int         `json:"last_context_used,omitempty"`
	ContextWindowSize    int         `json:"context_window_size,omitempty"`
	LastTurnPromptTokens int64       `json:"last_turn_prompt_tokens,omitempty"`
	LastTurnCachedTokens int64       `json:"last_turn_cached_tokens,omitempty"`

	turnMu            sync.Mutex
	inFlight          bool
	inPlaceRegens     int
	lastAssistantText string
}

// HeadHash returns the latest cumulative hash committed to this session.
func (s *SessionRecord) HeadHash() string {
	if len(s.MsgHashes) == 0 {
		return ""
	}
	return s.MsgHashes[len(s.MsgHashes)-1]
}

// RoutedTurn represents an acquired session ready to execute a single prompt turn.
type RoutedTurn struct {
	Record            *SessionRecord
	Fingerprint       *RequestFingerprint
	ExplicitKey       string
	ModelID           string
	CacheStatus       string
	MatchedCount      int
	TotalCount        int
	DeltaMessages     []openai.ChatMessage
	IsFullReplay      bool
	ContextUsed       int
	ContextWindowSize int
}

// ManagerStats tracks cache hit metrics, active session counts, and aggregate token usage.
type ManagerStats struct {
	TotalRequests    int64       `json:"total_requests"`
	CacheHits        int64       `json:"cache_hits"`
	CacheResumes     int64       `json:"cache_resumes"`
	CacheForks       int64       `json:"cache_forks"`
	CacheMisses      int64       `json:"cache_misses"`
	Errors           int64       `json:"errors"`
	OpenSessions     int         `json:"open_sessions"`
	TrackedSessions  int         `json:"tracked_sessions"`
	SessionStorePath string      `json:"session_store_path"`
	Tokens           TokenTotals `json:"tokens"`
}

type persistedStore struct {
	Version       int                         `json:"version"`
	UpdatedAt     time.Time                   `json:"updated_at"`
	TotalRequests int64                       `json:"total_requests,omitempty"`
	CacheHits     int64                       `json:"cache_hits,omitempty"`
	CacheResumes  int64                       `json:"cache_resumes,omitempty"`
	CacheForks    int64                       `json:"cache_forks,omitempty"`
	CacheMisses   int64                       `json:"cache_misses,omitempty"`
	Errors        int64                       `json:"errors,omitempty"`
	GlobalTokens  TokenTotals                 `json:"global_tokens,omitempty"`
	ModelStats    map[string]*ModelUsageStats `json:"model_stats,omitempty"`
	RecentTurns   []TurnLogEntry              `json:"recent_turns,omitempty"`
	Sessions      []*SessionRecord            `json:"sessions"`
}

// Manager routes OpenAI requests to existing `agy` ACP sessions on prefix cache hits,
// manages persistence across proxy restarts, and evicts idle sessions.
type Manager struct {
	acpClient           *acp.Client
	storePath           string
	maxOpenSessions     int
	idleCloseTTL        time.Duration
	persistTTL          time.Duration
	recentRequestsLimit int
	forkCheckpoints     bool
	checkpointDepth     int
	rpCacheOpts         RPCacheOptions
	debug               bool

	mu                 sync.RWMutex
	activeAccountID    string
	accountEnvResolver func(accountID string) ([]string, bool)
	sessions           map[string]*SessionRecord
	explicitIndex      map[string]string
	modelStats         map[string]*ModelUsageStats
	recentTurns        []TurnLogEntry
	stats              ManagerStats
}

// NewManager creates a session cache manager and loads any persisted session metadata from disk.
func NewManager(
	acpClient *acp.Client,
	storePath string,
	maxOpenSessions int,
	idleCloseTTL time.Duration,
	persistTTL time.Duration,
	debug bool,
) (*Manager, error) {
	m := &Manager{
		acpClient:           acpClient,
		storePath:           storePath,
		maxOpenSessions:     maxOpenSessions,
		idleCloseTTL:        idleCloseTTL,
		persistTTL:          persistTTL,
		recentRequestsLimit: 100,
		checkpointDepth:     defaultCheckpointDepth,
		debug:               debug,
		sessions:            map[string]*SessionRecord{},
		explicitIndex:       map[string]string{},
		modelStats:          map[string]*ModelUsageStats{},
		stats: ManagerStats{
			SessionStorePath: storePath,
		},
	}
	if err := m.loadStore(); err != nil {
		return nil, err
	}
	return m, nil
}

// SetForkCheckpoints enables or disables copy-on-write `session/fork` checkpointing.
func (m *Manager) SetForkCheckpoints(enabled bool) {
	m.mu.Lock()
	m.forkCheckpoints = enabled
	m.mu.Unlock()
}

// SetActiveAccount scopes session cache lookups and newly created sessions to accountID.
func (m *Manager) SetActiveAccount(accountID string) {
	m.mu.Lock()
	m.activeAccountID = strings.TrimSpace(accountID)
	m.mu.Unlock()
}

// ActiveAccount returns the currently active account ID used for session scoping.
func (m *Manager) ActiveAccount() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.activeAccountID
}

// SetAccountEnvResolver registers a callback returning the isolated env for a given accountID
// so persisted CLI conversation cleanup always targets the owning account's isolated home.
func (m *Manager) SetAccountEnvResolver(fn func(accountID string) ([]string, bool)) {
	m.mu.Lock()
	m.accountEnvResolver = fn
	m.mu.Unlock()
}

// RemoveAccountSessions drops all tracked session records belonging to accountID
// (used when an isolated account directory is deleted).
func (m *Manager) RemoveAccountSessions(accountID string) int {
	id := strings.TrimSpace(accountID)
	if id == "" {
		return 0
	}
	m.mu.Lock()
	removed := 0
	for sid, s := range m.sessions {
		if s.AccountID == id {
			delete(m.sessions, sid)
			if s.ExplicitKey != "" && m.explicitIndex[s.ExplicitKey] == sid {
				delete(m.explicitIndex, s.ExplicitKey)
			}
			removed++
		}
	}
	var snap persistedStore
	if removed > 0 {
		snap = m.snapshotLocked()
	}
	m.mu.Unlock()
	if removed > 0 {
		_ = m.saveSnapshot(snap)
	}
	return removed
}

// SetCheckpointDepth configures how many ancestor checkpoints to retain per conversation lineage.
func (m *Manager) SetCheckpointDepth(depth int) {
	if depth < 1 {
		depth = 1
	} else if depth > 20 {
		depth = 20
	}
	m.mu.Lock()
	m.checkpointDepth = depth
	m.mu.Unlock()
}

// SetRPCacheOptions configures optional writing/RP warm-cache heuristics.
func (m *Manager) SetRPCacheOptions(opts RPCacheOptions) {
	m.mu.Lock()
	m.rpCacheOpts = opts
	m.mu.Unlock()
}

func (m *Manager) isForkCheckpointsEnabled() bool {
	m.mu.RLock()
	enabled := m.forkCheckpoints
	m.mu.RUnlock()
	return enabled
}

// UpdateRuntimeConfig hot-reloads session pool and telemetry retention settings.
func (m *Manager) UpdateRuntimeConfig(maxOpen int, idleCloseTTL, persistTTL time.Duration, recentLimit int, debug bool) {
	m.mu.Lock()
	if maxOpen > 0 {
		m.maxOpenSessions = maxOpen
	}
	if idleCloseTTL > 0 {
		m.idleCloseTTL = idleCloseTTL
	}
	if persistTTL > 0 {
		m.persistTTL = persistTTL
	}
	if recentLimit > 0 {
		m.recentRequestsLimit = recentLimit
		if len(m.recentTurns) > recentLimit {
			m.recentTurns = append([]TurnLogEntry(nil), m.recentTurns[:recentLimit]...)
		}
	}
	m.debug = debug
	m.mu.Unlock()
}

// StartJanitor periodically closes idle open ACP sessions (`session/close`) and purges expired records.
func (m *Manager) StartJanitor(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 1 * time.Minute
	}
	ticker := time.NewTicker(interval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.runCleanupPass(ctx)
			}
		}
	}()
}

// AcquireAndRoute locates a matching cached session (by explicit key or longest prefix hash),
// resumes or creates the underlying ACP session, applies model/config, and locks the session for one turn.
func (m *Manager) AcquireAndRoute(
	ctx context.Context,
	fp *RequestFingerprint,
	explicitKey string,
	requestedModel string,
	reasoningEffort string,
) (*RoutedTurn, error) {
	candidate, matchedCount, kind := m.claimCandidate(fp, explicitKey)

	if candidate != nil {
		candidate.turnMu.Lock()
		turn, err := m.activateCandidate(ctx, candidate, matchedCount, kind, fp, explicitKey, requestedModel, reasoningEffort)
		if err == nil {
			return turn, nil
		}
		// Resume failed or invalidated; release lock and remove stale record before fallback to fresh session.
		m.releaseAndDeleteStale(candidate)
		if m.debug {
			log.Printf("[session] resume failed for %s (%v); falling back to new session", candidate.SessionID, err)
		}
	}

	return m.createFreshTurn(ctx, fp, explicitKey, requestedModel, reasoningEffort)
}

func (m *Manager) claimCandidate(fp *RequestFingerprint, explicitKey string) (*SessionRecord, int, matchKind) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Priority 1: Exact non-checkpoint prefix match (standard forward continuation).
	activeAcct := m.activeAccountID
	if explicitKey != "" {
		if sid, ok := m.explicitIndex[explicitKey]; ok {
			if s, exists := m.sessions[sid]; exists && !s.inFlight && !s.IsCheckpoint && s.AccountID == activeAcct && matchesPrefix(s, fp) {
				s.inFlight = true
				return s, len(s.MsgHashes), matchExact
			}
		}
	}

	var bestActive *SessionRecord
	bestActiveLen := 0
	var bestCkpt *SessionRecord
	bestCkptLen := 0
	for _, s := range m.sessions {
		if s.inFlight || s.AccountID != activeAcct || !matchesPrefix(s, fp) {
			continue
		}
		l := len(s.MsgHashes)
		if !s.IsCheckpoint {
			if l > bestActiveLen || (l == bestActiveLen && bestActive != nil && s.LastUsedAt.After(bestActive.LastUsedAt)) {
				bestActive = s
				bestActiveLen = l
			}
		} else {
			if l > bestCkptLen || (l == bestCkptLen && bestCkpt != nil && s.LastUsedAt.After(bestCkpt.LastUsedAt)) {
				bestCkpt = s
				bestCkptLen = l
			}
		}
	}
	if bestActive != nil {
		bestActive.inFlight = true
		return bestActive, bestActiveLen, matchExact
	}

	// Priority 2: Optional writing/RP warm-cache heuristics (each individually opt-in, default false for zero pollution).
	if m.rpCacheOpts.SystemDriftDelta {
		// 2a. Dynamic system prompt drift (e.g. Lorebook / World Info / Author's Note changed while full history [0..N-1] matches).
		var bestDrift *SessionRecord
		bestDriftLen := 0
		for _, s := range m.sessions {
			if s.inFlight || s.IsCheckpoint || s.AccountID != activeAcct || !matchesConvPrefix(s, fp) {
				continue
			}
			l := len(s.ConvHashes)
			if l > bestDriftLen || (l == bestDriftLen && bestDrift != nil && s.LastUsedAt.After(bestDrift.LastUsedAt)) {
				bestDrift = s
				bestDriftLen = l
			}
		}
		if bestDrift != nil {
			bestDrift.inFlight = true
			return bestDrift, bestDriftLen, matchSystemDrift
		}
	}

	if m.rpCacheOpts.WarmRegen {
		// 2b. Warm in-place regenerate / last-user-edit (up to defaultMaxInPlaceRegens consecutive retries).
		var bestRegen *SessionRecord
		bestRegenLen := 0
		for _, s := range m.sessions {
			if s.inFlight || s.IsCheckpoint || s.AccountID != activeAcct || !s.OpenInACP || s.inPlaceRegens >= defaultMaxInPlaceRegens {
				continue
			}
			if matchesWarmRegen(s, fp, m.rpCacheOpts.SystemDriftDelta) {
				l := len(s.MsgHashes)
				if l > bestRegenLen || (l == bestRegenLen && bestRegen != nil && s.LastUsedAt.After(bestRegen.LastUsedAt)) {
					bestRegen = s
					bestRegenLen = l
				}
			}
		}
		if bestRegen != nil {
			bestRegen.inFlight = true
			return bestRegen, len(fp.ConvMessages) - 1, matchWarmRegen
		}
	}

	if m.rpCacheOpts.TailEditContinuity {
		// 2c. Tail-edit continuation: user made minor edits (<=35%) to AI's last reply (e.g. removed OOC options) and continued.
		var bestTail *SessionRecord
		bestTailLen := 0
		for _, s := range m.sessions {
			if s.inFlight || s.IsCheckpoint || s.AccountID != activeAcct || !s.OpenInACP {
				continue
			}
			if matchesTailEdit(s, fp, m.rpCacheOpts.SystemDriftDelta) {
				l := len(s.MsgHashes)
				if l > bestTailLen || (l == bestTailLen && bestTail != nil && s.LastUsedAt.After(bestTail.LastUsedAt)) {
					bestTail = s
					bestTailLen = l
				}
			}
		}
		if bestTail != nil {
			bestTail.inFlight = true
			return bestTail, bestTailLen - 1, matchTailEdit
		}
	}

	// Priority 3: Exact checkpoint prefix match (clean `session/fork` rollback).
	if bestCkpt != nil {
		bestCkpt.inFlight = true
		return bestCkpt, bestCkptLen, matchExact
	}

	return nil, 0, matchNone
}

func matchesPrefix(s *SessionRecord, fp *RequestFingerprint) bool {
	if s.SystemHash != fp.SystemHash {
		return false
	}
	n := len(s.MsgHashes)
	if n == 0 || n >= len(fp.ConvMessages) {
		return false
	}
	return fp.Hashes[n-1] == s.HeadHash()
}

func matchesConvPrefix(s *SessionRecord, fp *RequestFingerprint) bool {
	n := len(s.ConvHashes)
	if n < 2 || n >= len(fp.ConvHashes) {
		return false
	}
	return fp.ConvHashes[n-1] == s.ConvHashes[n-1]
}

// matchesWarmRegen checks if incoming request has length N-1 (regenerating last assistant reply
// or editing the last user message) while matching all prior turns [0..N-3].
func matchesWarmRegen(s *SessionRecord, fp *RequestFingerprint, allowSystemDrift bool) bool {
	n := len(s.MsgHashes)
	if n < 4 || len(fp.ConvMessages) != n-1 {
		return false
	}
	if s.SystemHash == fp.SystemHash {
		return fp.Hashes[n-3] == s.MsgHashes[n-3]
	}
	if allowSystemDrift && len(s.ConvHashes) == n && len(fp.ConvHashes) == n-1 {
		return fp.ConvHashes[n-3] == s.ConvHashes[n-3]
	}
	return false
}

// matchesTailEdit checks if incoming request continues past length N (len > N) while matching
// [0..N-2] (meaning only the immediately preceding assistant reply at index N-1 was edited),
// and enforces a <=35% edit-ratio guard so major plot rewrites fall back cleanly to a checkpoint fork.
func matchesTailEdit(s *SessionRecord, fp *RequestFingerprint, allowSystemDrift bool) bool {
	n := len(s.MsgHashes)
	if n < 4 || len(fp.ConvMessages) <= n {
		return false
	}
	prefixMatched := false
	if s.SystemHash == fp.SystemHash {
		prefixMatched = fp.Hashes[n-2] == s.MsgHashes[n-2]
	} else if allowSystemDrift && len(s.ConvHashes) == n && len(fp.ConvHashes) > n {
		prefixMatched = fp.ConvHashes[n-2] == s.ConvHashes[n-2]
	}
	if !prefixMatched {
		return false
	}
	if s.lastAssistantText != "" {
		revised := normalizeMultilineText(StripThinkBlocks(fp.ConvMessages[n-1].ExtractPlainText()))
		if tailEditChangeRatio(s.lastAssistantText, revised) > defaultMaxTailEditRatio {
			return false
		}
	}
	return true
}

// tailEditChangeRatio estimates how much of orig changed in revised using common prefix + suffix runes.
func tailEditChangeRatio(orig, revised string) float64 {
	a := []rune(orig)
	b := []rune(revised)
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	if maxLen == 0 {
		return 0
	}
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	unchanged := prefix + suffix
	if unchanged >= maxLen {
		return 0
	}
	return float64(maxLen-unchanged) / float64(maxLen)
}

func (m *Manager) activateCandidate(
	ctx context.Context,
	s *SessionRecord,
	matchedCount int,
	kind matchKind,
	fp *RequestFingerprint,
	explicitKey string,
	requestedModel string,
	reasoningEffort string,
) (*RoutedTurn, error) {
	effectiveModel := requestedModel
	if effectiveModel == "" {
		effectiveModel = s.ModelID
	}

	if m.isForkCheckpointsEnabled() && m.acpClient.SupportsFork() {
		if s.IsCheckpoint && kind == matchExact {
			// Matched an immutable checkpoint (user regenerated or edited a prior turn):
			// fork a fresh active branch while keeping the checkpoint intact for further retries.
			turn, err := m.activateViaFork(ctx, s, matchedCount, fp, explicitKey, effectiveModel, reasoningEffort)
			if err == nil {
				return turn, nil
			}
			if m.debug {
				log.Printf("[session] fork from checkpoint %s failed (%v); falling back to in-place reuse", s.SessionID, err)
			}
		} else if !s.IsCheckpoint && kind != matchWarmRegen {
			// Normal continuation (or tail-edit / system-drift) on the active conversation session:
			// fork a silent closed backup checkpoint first, then advance IN-PLACE on `s.SessionID`
			// so upstream server-side Prompt KV Cache (keyed by sessionId) stays 100% warm!
			m.createSilentBackupCheckpoint(ctx, s, fp.FullSystemInstructions)
		}
	}

	cacheStatus := CacheStatusHit
	if !s.OpenInACP {
		if err := m.evictIfNeeded(ctx); err != nil && m.debug {
			log.Printf("[session] eviction warning: %v", err)
		}
		res, err := m.acpClient.ResumeSession(ctx, s.SessionID, s.Cwd, fp.FullSystemInstructions, s.Mode)
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		if res.SessionID != "" && res.SessionID != s.SessionID {
			delete(m.sessions, s.SessionID)
			s.SessionID = res.SessionID
			m.sessions[s.SessionID] = s
		}
		s.OpenInACP = true
		m.mu.Unlock()
		cacheStatus = CacheStatusResumed
	}

	if err := m.acpClient.ApplyModelAndConfig(ctx, s.SessionID, effectiveModel, reasoningEffort, s.Mode); err != nil {
		return nil, err
	}

	delta := buildRPDeltaMessages(kind, matchedCount, len(s.MsgHashes), s.SystemHash != fp.SystemHash, s.SystemPrompt, fp)

	m.mu.Lock()
	s.ModelID = effectiveModel
	if kind == matchWarmRegen {
		s.inPlaceRegens++
	} else {
		s.inPlaceRegens = 0
	}
	if explicitKey != "" {
		s.ExplicitKey = explicitKey
		m.explicitIndex[explicitKey] = s.SessionID
	}
	m.stats.TotalRequests++
	if cacheStatus == CacheStatusHit {
		m.stats.CacheHits++
	} else {
		m.stats.CacheResumes++
	}
	m.mu.Unlock()

	return &RoutedTurn{
		Record:        s,
		Fingerprint:   fp,
		ExplicitKey:   explicitKey,
		ModelID:       effectiveModel,
		CacheStatus:   cacheStatus,
		MatchedCount:  matchedCount,
		TotalCount:    len(fp.ConvMessages),
		DeltaMessages: delta,
		IsFullReplay:  false,
	}, nil
}

func makeSyntheticUserMessage(text string) openai.ChatMessage {
	raw, _ := json.Marshal(text)
	return openai.ChatMessage{
		Role:    "user",
		Content: raw,
	}
}

func buildSystemDriftNote(oldSys, newSys string) string {
	trimmedNew := strings.TrimSpace(newSys)
	if trimmedNew == "" {
		return ""
	}
	if diff, ok := diffSystemLines(oldSys, trimmedNew); ok {
		return "[Updated World/System Entries] Apply these newly added or updated instructions/lorebook entries going forward without acknowledging this note:\n\n" + diff
	}
	return "[Updated System/World Instructions] Apply these updated instructions/lorebook context going forward without acknowledging this note:\n\n" + trimmedNew
}

// diffSystemLines returns newly added/changed non-empty lines from newSys that were not present
// in oldSys when those additions account for <50% of newSys (avoiding re-sending full character cards).
func diffSystemLines(oldSys, newSys string) (string, bool) {
	normOld := normalizeSystemForHash(oldSys)
	normNew := normalizeSystemForHash(newSys)
	if normOld == "" || normNew == "" {
		return "", false
	}
	oldSet := make(map[string]struct{})
	for _, line := range strings.Split(normOld, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			oldSet[t] = struct{}{}
		}
	}
	var added []string
	for _, line := range strings.Split(normNew, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if _, exists := oldSet[t]; !exists {
			added = append(added, line)
		}
	}
	if len(added) == 0 {
		return "", false
	}
	diffText := strings.Join(added, "\n")
	if len(diffText)*2 >= len(normNew) {
		return "", false
	}
	return diffText, true
}

func buildRPDeltaMessages(kind matchKind, matchedCount, prevLen int, systemChanged bool, prevSystem string, fp *RequestFingerprint) []openai.ChatMessage {
	prependSystemUpdate := func(msgs []openai.ChatMessage) []openai.ChatMessage {
		if !systemChanged {
			return msgs
		}
		note := buildSystemDriftNote(prevSystem, fp.UserSystemPrompt)
		if note == "" {
			return msgs
		}
		out := make([]openai.ChatMessage, 0, len(msgs)+1)
		out = append(out, makeSyntheticUserMessage(note))
		out = append(out, msgs...)
		return out
	}

	switch kind {
	case matchWarmRegen:
		lastMsg := fp.ConvMessages[len(fp.ConvMessages)-1]
		userText := strings.TrimSpace(lastMsg.ExtractPlainText())
		note := "[Revision Request] Disregard your immediately preceding response and generate a fresh alternative reply to the user's message below. Stay fully consistent with all prior story context and instructions without mentioning this revision note.\n\n" + userText
		return prependSystemUpdate([]openai.ChatMessage{makeSyntheticUserMessage(note)})

	case matchTailEdit:
		revisedAssistant := strings.TrimSpace(fp.ConvMessages[prevLen-1].ExtractPlainText())
		out := make([]openai.ChatMessage, 0, 1+(len(fp.ConvMessages)-prevLen))
		if revisedAssistant != "" {
			note := "[Continuity Note] The user edited your immediately preceding response to the canonical version below. Treat this revised version as what actually happened and continue seamlessly without mentioning this note:\n\n" + revisedAssistant
			out = append(out, makeSyntheticUserMessage(note))
		}
		out = append(out, fp.ConvMessages[prevLen:]...)
		return prependSystemUpdate(out)

	case matchSystemDrift:
		out := make([]openai.ChatMessage, 0, 1+(len(fp.ConvMessages)-matchedCount))
		if note := buildSystemDriftNote(prevSystem, fp.UserSystemPrompt); note != "" {
			out = append(out, makeSyntheticUserMessage(note))
		}
		out = append(out, fp.ConvMessages[matchedCount:]...)
		return out

	default:
		delta := make([]openai.ChatMessage, len(fp.ConvMessages)-matchedCount)
		copy(delta, fp.ConvMessages[matchedCount:])
		return delta
	}
}

func (m *Manager) createSilentBackupCheckpoint(ctx context.Context, active *SessionRecord, systemPrompt string) {
	if active == nil || len(active.MsgHashes) == 0 {
		return
	}
	res, err := m.acpClient.ForkSession(ctx, active.SessionID, active.Cwd, systemPrompt, active.Mode)
	if err != nil || res == nil || strings.TrimSpace(res.SessionID) == "" {
		if m.debug && err != nil {
			log.Printf("[session] silent backup fork failed for %s (%v); continuing in-place", active.SessionID, err)
		}
		return
	}

	// Close the backup session in ACP immediately so it occupies zero RAM;
	// `agy acp` supports `session/fork` directly on closed sessions.
	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = m.acpClient.CloseSession(closeCtx, res.SessionID)
	cancel()

	now := time.Now().UTC()
	backup := &SessionRecord{
		SessionID:         res.SessionID,
		AccountID:         active.AccountID,
		ParentSessionID:   active.SessionID,
		IsCheckpoint:      true,
		ExplicitKey:       active.ExplicitKey,
		Mode:              active.Mode,
		Cwd:               active.Cwd,
		ModelID:           active.ModelID,
		SystemPrompt:      active.SystemPrompt,
		SystemHash:        active.SystemHash,
		MsgHashes:         append([]string(nil), active.MsgHashes...),
		ConvHashes:        append([]string(nil), active.ConvHashes...),
		LastContextUsed:   active.LastContextUsed,
		ContextWindowSize: active.ContextWindowSize,
		OpenInACP:         false,
		CreatedAt:         now,
		LastUsedAt:        now,
	}

	m.mu.Lock()
	m.sessions[backup.SessionID] = backup
	// Keep only the newest checkpointDepth backup checkpoints for this active session.
	maxDepth := m.checkpointDepth
	if maxDepth <= 0 {
		maxDepth = defaultCheckpointDepth
	}
	var backups []*SessionRecord
	for _, rec := range m.sessions {
		if rec.ParentSessionID == active.SessionID && rec.IsCheckpoint && !rec.inFlight {
			backups = append(backups, rec)
		}
	}
	var prunedIDs []string
	if len(backups) > maxDepth {
		sort.Slice(backups, func(i, j int) bool {
			return backups[i].LastUsedAt.Before(backups[j].LastUsedAt)
		})
		excess := len(backups) - maxDepth
		for i := 0; i < excess; i++ {
			prunedIDs = append(prunedIDs, backups[i].SessionID)
			delete(m.sessions, backups[i].SessionID)
		}
	}
	m.mu.Unlock()

	if len(prunedIDs) > 0 {
		m.deleteFromCLIAsyncForAccount(active.AccountID, prunedIDs)
	}
}

func (m *Manager) activateViaFork(
	ctx context.Context,
	parent *SessionRecord,
	matchedCount int,
	fp *RequestFingerprint,
	explicitKey string,
	effectiveModel string,
	reasoningEffort string,
) (*RoutedTurn, error) {
	if err := m.evictIfNeeded(ctx); err != nil && m.debug {
		log.Printf("[session] eviction warning: %v", err)
	}

	res, err := m.acpClient.ForkSession(ctx, parent.SessionID, parent.Cwd, fp.FullSystemInstructions, parent.Mode)
	if err != nil {
		return nil, err
	}
	if res == nil || strings.TrimSpace(res.SessionID) == "" {
		return nil, fmt.Errorf("session/fork returned empty sessionId")
	}

	if err := m.acpClient.ApplyModelAndConfig(ctx, res.SessionID, effectiveModel, reasoningEffort, parent.Mode); err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = m.acpClient.CloseSession(closeCtx, res.SessionID)
		cancel()
		m.deleteFromCLIAsync([]string{res.SessionID})
		return nil, err
	}

	now := time.Now().UTC()
	childExplicitKey := explicitKey
	if childExplicitKey == "" {
		childExplicitKey = parent.ExplicitKey
	}

	child := &SessionRecord{
		SessionID:         res.SessionID,
		AccountID:         parent.AccountID,
		ParentSessionID:   parent.SessionID,
		ExplicitKey:       childExplicitKey,
		Mode:              parent.Mode,
		Cwd:               parent.Cwd,
		ModelID:           effectiveModel,
		SystemPrompt:      parent.SystemPrompt,
		SystemHash:        parent.SystemHash,
		MsgHashes:         append([]string(nil), parent.MsgHashes...),
		ConvHashes:        append([]string(nil), parent.ConvHashes...),
		LastContextUsed:   parent.LastContextUsed,
		ContextWindowSize: parent.ContextWindowSize,
		OpenInACP:         true,
		CreatedAt:         now,
		LastUsedAt:        now,
		inFlight:          true,
	}
	child.turnMu.Lock()

	m.mu.Lock()
	cacheStatus := CacheStatusHit
	if parent.IsCheckpoint {
		cacheStatus = CacheStatusForked
	} else if !parent.OpenInACP {
		cacheStatus = CacheStatusResumed
	}
	parent.IsCheckpoint = true
	parent.inFlight = false

	m.sessions[child.SessionID] = child
	if childExplicitKey != "" {
		m.explicitIndex[childExplicitKey] = child.SessionID
	}
	m.stats.TotalRequests++
	switch cacheStatus {
	case CacheStatusForked:
		m.stats.CacheForks++
	case CacheStatusResumed:
		m.stats.CacheResumes++
	default:
		m.stats.CacheHits++
	}
	m.mu.Unlock()

	// Release parent checkpoint immediately; future regenerations can fork from it concurrently or sequentially.
	parent.turnMu.Unlock()

	delta := make([]openai.ChatMessage, len(fp.ConvMessages)-matchedCount)
	copy(delta, fp.ConvMessages[matchedCount:])

	return &RoutedTurn{
		Record:        child,
		Fingerprint:   fp,
		ExplicitKey:   explicitKey,
		ModelID:       effectiveModel,
		CacheStatus:   cacheStatus,
		MatchedCount:  matchedCount,
		TotalCount:    len(fp.ConvMessages),
		DeltaMessages: delta,
		IsFullReplay:  false,
	}, nil
}

func (m *Manager) releaseAndDeleteStale(s *SessionRecord) {
	removed := false
	m.mu.Lock()
	if cur, ok := m.sessions[s.SessionID]; ok && cur == s {
		delete(m.sessions, s.SessionID)
		if s.ExplicitKey != "" && m.explicitIndex[s.ExplicitKey] == s.SessionID {
			delete(m.explicitIndex, s.ExplicitKey)
		}
		removed = true
	}
	s.inFlight = false
	m.mu.Unlock()
	s.turnMu.Unlock()
	if removed {
		m.deleteFromCLIAsyncForAccount(s.AccountID, []string{s.SessionID})
	}
}

func (m *Manager) createFreshTurn(
	ctx context.Context,
	fp *RequestFingerprint,
	explicitKey string,
	requestedModel string,
	reasoningEffort string,
) (*RoutedTurn, error) {
	if err := m.evictIfNeeded(ctx); err != nil && m.debug {
		log.Printf("[session] eviction warning: %v", err)
	}

	res, err := m.acpClient.NewSession(ctx, fp.Cwd, fp.FullSystemInstructions, fp.Mode)
	if err != nil {
		return nil, err
	}

	effectiveModel := requestedModel
	if effectiveModel == "" {
		effectiveModel = res.Models.CurrentModelID
	}
	if err := m.acpClient.ApplyModelAndConfig(ctx, res.SessionID, effectiveModel, reasoningEffort, fp.Mode); err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = m.acpClient.CloseSession(closeCtx, res.SessionID)
		cancel()
		m.deleteFromCLIAsync([]string{res.SessionID})
		return nil, err
	}

	now := time.Now().UTC()
	m.mu.Lock()
	activeAcct := m.activeAccountID
	rec := &SessionRecord{
		SessionID:    res.SessionID,
		AccountID:    activeAcct,
		ExplicitKey:  explicitKey,
		Mode:         fp.Mode,
		Cwd:          fp.Cwd,
		ModelID:      effectiveModel,
		SystemPrompt: fp.UserSystemPrompt,
		SystemHash:   fp.SystemHash,
		OpenInACP:    true,
		CreatedAt:    now,
		LastUsedAt:   now,
		inFlight:     true,
	}
	rec.turnMu.Lock()

	m.sessions[rec.SessionID] = rec
	if explicitKey != "" {
		rec.ExplicitKey = explicitKey
		m.explicitIndex[explicitKey] = rec.SessionID
	}
	m.stats.TotalRequests++
	m.stats.CacheMisses++
	m.mu.Unlock()

	delta := make([]openai.ChatMessage, len(fp.ConvMessages))
	copy(delta, fp.ConvMessages)

	return &RoutedTurn{
		Record:        rec,
		Fingerprint:   fp,
		ExplicitKey:   explicitKey,
		ModelID:       effectiveModel,
		CacheStatus:   CacheStatusMiss,
		MatchedCount:  0,
		TotalCount:    len(fp.ConvMessages),
		DeltaMessages: delta,
		IsFullReplay:  len(fp.ConvMessages) > 1,
	}, nil
}

// CommitTurn records the completed turn without usage metrics (kept for backward compatibility).
func (m *Manager) CommitTurn(turn *RoutedTurn, assistantText string, toolCalls []openai.ToolCall) {
	m.CommitTurnWithUsage(turn, assistantText, toolCalls, nil, false, "stop", 0)
}

// CommitTurnWithUsage records the completed turn's hashes, token usage, latency,
// and model telemetry, persists the store to disk, and releases the session lock.
func (m *Manager) CommitTurnWithUsage(
	turn *RoutedTurn,
	assistantText string,
	toolCalls []openai.ToolCall,
	acpUsage *acp.ACPUsage,
	stream bool,
	finishReason string,
	latency time.Duration,
) {
	if turn == nil || turn.Record == nil {
		return
	}
	s := turn.Record
	now := time.Now().UTC()
	latencyMs := latency.Milliseconds()
	if latencyMs < 0 {
		latencyMs = 0
	}
	turnTokens := TokensFromACPUsage(acpUsage)

	m.mu.Lock()
	newHashes := make([]string, 0, len(turn.Fingerprint.Hashes)+1)
	newHashes = append(newHashes, turn.Fingerprint.Hashes...)

	head := newHashes[len(newHashes)-1]
	assistantDigest := AssistantMessageDigest(assistantText, toolCalls)
	newHashes = append(newHashes, ChainHash(head, assistantDigest))

	var newConvHashes []string
	if len(turn.Fingerprint.ConvHashes) > 0 {
		newConvHashes = make([]string, 0, len(turn.Fingerprint.ConvHashes)+1)
		newConvHashes = append(newConvHashes, turn.Fingerprint.ConvHashes...)
		convHead := newConvHashes[len(newConvHashes)-1]
		newConvHashes = append(newConvHashes, ChainHash(convHead, assistantDigest))
	}

	s.SystemHash = turn.Fingerprint.SystemHash
	s.SystemPrompt = turn.Fingerprint.UserSystemPrompt
	s.lastAssistantText = normalizeMultilineText(StripThinkBlocks(assistantText))
	s.MsgHashes = newHashes
	s.ConvHashes = newConvHashes
	s.LastUsedAt = now
	s.TurnCount++
	s.TotalLatencyMs += latencyMs
	s.LastLatencyMs = latencyMs
	s.Tokens.Add(turnTokens)
	if turnTokens.PromptTokens > 0 {
		s.LastTurnPromptTokens = turnTokens.PromptTokens
		s.LastTurnCachedTokens = turnTokens.CachedTokens
	}
	if turn.ContextUsed > 0 {
		s.LastContextUsed = turn.ContextUsed
	} else if turnTokens.TotalTokens > 0 {
		s.LastContextUsed = int(turnTokens.TotalTokens)
	}
	if turn.ContextWindowSize > 0 {
		s.ContextWindowSize = turn.ContextWindowSize
	}
	if turn.CacheStatus == CacheStatusHit || turn.CacheStatus == CacheStatusResumed || turn.CacheStatus == CacheStatusForked {
		s.HitCount++
	}
	s.inFlight = false

	m.stats.Tokens.Add(turnTokens)

	ms := m.getOrCreateModelStatsLocked(turn.ModelID)
	ms.Requests++
	switch turn.CacheStatus {
	case CacheStatusHit:
		ms.CacheHits++
	case CacheStatusResumed:
		ms.CacheResumes++
	case CacheStatusForked:
		ms.CacheForks++
	default:
		ms.CacheMisses++
	}
	ms.Tokens.Add(turnTokens)
	ms.TotalLatencyMs += latencyMs
	ms.LastUsedAt = now

	m.prependTurnLogLocked(TurnLogEntry{
		Timestamp:       now,
		SessionID:       s.SessionID,
		AccountID:       s.AccountID,
		ModelID:         turn.ModelID,
		Mode:            s.Mode,
		CacheStatus:     turn.CacheStatus,
		MatchedMessages: turn.MatchedCount,
		TotalMessages:   turn.TotalCount,
		Stream:          stream,
		LatencyMs:       latencyMs,
		Tokens:          turnTokens,
		FinishReason:    finishReason,
	})

	toClose, toDelete := m.pruneForkLineageLocked(s)
	snapshot := m.snapshotLocked()
	m.mu.Unlock()

	s.turnMu.Unlock()

	for _, sid := range toClose {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = m.acpClient.CloseSession(closeCtx, sid)
		cancel()
	}
	if len(toDelete) > 0 {
		m.deleteFromCLIAsyncForAccount(s.AccountID, toDelete)
	}

	if err := m.saveSnapshot(snapshot); err != nil && m.debug {
		log.Printf("[session] persist store failed: %v", err)
	}
}

func (m *Manager) pruneForkLineageLocked(committed *SessionRecord) (toClose []string, toDelete []string) {
	if committed == nil || committed.ParentSessionID == "" {
		return nil, nil
	}
	parentID := committed.ParentSessionID

	// 1. Cap sibling branches under the same checkpoint (e.g. many consecutive regenerations).
	var siblings []*SessionRecord
	for _, other := range m.sessions {
		if other.SessionID == committed.SessionID || other.ParentSessionID != parentID || other.inFlight || other.IsCheckpoint {
			continue
		}
		siblings = append(siblings, other)
	}
	if len(siblings) >= defaultMaxSiblingBranches {
		sort.Slice(siblings, func(i, j int) bool {
			return siblings[i].LastUsedAt.Before(siblings[j].LastUsedAt)
		})
		excess := len(siblings) - (defaultMaxSiblingBranches - 1)
		for i := 0; i < excess; i++ {
			victim := siblings[i]
			if victim.OpenInACP {
				toClose = append(toClose, victim.SessionID)
				victim.OpenInACP = false
			}
			toDelete = append(toDelete, victim.SessionID)
			delete(m.sessions, victim.SessionID)
			if victim.ExplicitKey != "" && m.explicitIndex[victim.ExplicitKey] == victim.SessionID {
				delete(m.explicitIndex, victim.ExplicitKey)
			}
		}
	}

	// 2. When advancing past a parent that itself had a grandparent, prune abandoned sibling branches of the parent
	//    and close the grandparent in ACP (keeping it forkable from disk until depth exceeds limit).
	if parent, ok := m.sessions[parentID]; ok && parent.ParentSessionID != "" {
		grandParentID := parent.ParentSessionID
		for sid, other := range m.sessions {
			if sid == parentID || other.ParentSessionID != grandParentID || other.inFlight {
				continue
			}
			if other.OpenInACP {
				toClose = append(toClose, sid)
				other.OpenInACP = false
			}
			toDelete = append(toDelete, sid)
			delete(m.sessions, sid)
			if other.ExplicitKey != "" && m.explicitIndex[other.ExplicitKey] == sid {
				delete(m.explicitIndex, other.ExplicitKey)
			}
		}
		if gp, ok := m.sessions[grandParentID]; ok && gp.OpenInACP && !gp.inFlight {
			gp.OpenInACP = false
			toClose = append(toClose, gp.SessionID)
		}
	}

	// 3. Enforce max ancestor checkpoint depth along the lineage chain.
	maxDepth := m.checkpointDepth
	if maxDepth <= 0 {
		maxDepth = defaultCheckpointDepth
	}
	curID := parentID
	depth := 1
	visited := map[string]bool{committed.SessionID: true}
	for curID != "" && !visited[curID] {
		visited[curID] = true
		anc, ok := m.sessions[curID]
		if !ok {
			break
		}
		nextID := anc.ParentSessionID
		if depth > maxDepth && !anc.inFlight {
			if anc.OpenInACP {
				toClose = append(toClose, anc.SessionID)
				anc.OpenInACP = false
			}
			toDelete = append(toDelete, anc.SessionID)
			delete(m.sessions, anc.SessionID)
			if anc.ExplicitKey != "" && m.explicitIndex[anc.ExplicitKey] == anc.SessionID {
				delete(m.explicitIndex, anc.ExplicitKey)
			}
		}
		depth++
		curID = nextID
	}

	return toClose, toDelete
}

// AbortTurn releases the session lock after an error without logging telemetry.
func (m *Manager) AbortTurn(turn *RoutedTurn, invalidate bool) {
	m.abortTurnInternal(turn, invalidate, false, 0, nil, false)
}

// AbortTurnWithError records a failed turn in telemetry, releases the lock, and drops invalidated sessions.
func (m *Manager) AbortTurnWithError(
	turn *RoutedTurn,
	invalidate bool,
	stream bool,
	latency time.Duration,
	err error,
) {
	m.abortTurnInternal(turn, invalidate, stream, latency, err, true)
}

func (m *Manager) abortTurnInternal(
	turn *RoutedTurn,
	invalidate bool,
	stream bool,
	latency time.Duration,
	turnErr error,
	recordTelemetry bool,
) {
	if turn == nil || turn.Record == nil {
		return
	}
	s := turn.Record
	now := time.Now().UTC()
	latencyMs := latency.Milliseconds()
	if latencyMs < 0 {
		latencyMs = 0
	}

	var closeID string
	var deleteID string
	var snapshot persistedStore

	m.mu.Lock()
	if recordTelemetry {
		m.stats.Errors++
		ms := m.getOrCreateModelStatsLocked(turn.ModelID)
		ms.Requests++
		ms.Errors++
		ms.TotalLatencyMs += latencyMs
		ms.LastUsedAt = now

		errMsg := ""
		if turnErr != nil {
			errMsg = turnErr.Error()
		}
		m.prependTurnLogLocked(TurnLogEntry{
			Timestamp:       now,
			SessionID:       s.SessionID,
			AccountID:       s.AccountID,
			ModelID:         turn.ModelID,
			Mode:            s.Mode,
			CacheStatus:     turn.CacheStatus,
			MatchedMessages: turn.MatchedCount,
			TotalMessages:   turn.TotalCount,
			Stream:          stream,
			LatencyMs:       latencyMs,
			Error:           errMsg,
		})
	}

	if invalidate || len(s.MsgHashes) == 0 {
		if s.OpenInACP {
			closeID = s.SessionID
		}
		deleteID = s.SessionID
		delete(m.sessions, s.SessionID)
		if s.ExplicitKey != "" && m.explicitIndex[s.ExplicitKey] == s.SessionID {
			delete(m.explicitIndex, s.ExplicitKey)
		}
	}
	s.inFlight = false
	if recordTelemetry {
		snapshot = m.snapshotLocked()
	}
	m.mu.Unlock()

	s.turnMu.Unlock()

	if closeID != "" {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = m.acpClient.CloseSession(closeCtx, closeID)
		cancel()
	}
	if deleteID != "" {
		m.deleteFromCLIAsyncForAccount(s.AccountID, []string{deleteID})
	}
	if recordTelemetry {
		_ = m.saveSnapshot(snapshot)
	}
}

func (m *Manager) getOrCreateModelStatsLocked(modelID string) *ModelUsageStats {
	key := strings.TrimSpace(modelID)
	if key == "" {
		key = "(default)"
	}
	ms, ok := m.modelStats[key]
	if !ok {
		ms = &ModelUsageStats{ModelID: key}
		m.modelStats[key] = ms
	}
	return ms
}

func (m *Manager) prependTurnLogLocked(entry TurnLogEntry) {
	limit := m.recentRequestsLimit
	if limit <= 0 {
		limit = 100
	}
	updated := make([]TurnLogEntry, 0, len(m.recentTurns)+1)
	updated = append(updated, entry)
	updated = append(updated, m.recentTurns...)
	if len(updated) > limit {
		updated = updated[:limit]
	}
	m.recentTurns = updated
}

func (m *Manager) evictIfNeeded(ctx context.Context) error {
	m.mu.Lock()
	var openIdle []*SessionRecord
	openCount := 0
	for _, s := range m.sessions {
		if s.OpenInACP {
			openCount++
			if !s.inFlight {
				openIdle = append(openIdle, s)
			}
		}
	}
	if openCount < m.maxOpenSessions || len(openIdle) == 0 {
		m.mu.Unlock()
		return nil
	}
	// Protect multi-turn writing/RP sessions from eviction by 1-turn utility calls (title gen, summaries).
	sort.Slice(openIdle, func(i, j int) bool {
		shortI := len(openIdle[i].MsgHashes) <= 2
		shortJ := len(openIdle[j].MsgHashes) <= 2
		if shortI != shortJ {
			return shortI
		}
		return openIdle[i].LastUsedAt.Before(openIdle[j].LastUsedAt)
	})
	victim := openIdle[0]
	victim.inFlight = true
	m.mu.Unlock()

	victim.turnMu.Lock()
	closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := m.acpClient.CloseSession(closeCtx, victim.SessionID)
	cancel()

	m.mu.Lock()
	victim.OpenInACP = false
	victim.inFlight = false
	m.mu.Unlock()
	victim.turnMu.Unlock()
	return err
}

func (m *Manager) runCleanupPass(ctx context.Context) {
	now := time.Now().UTC()
	var toClose []*SessionRecord
	expiredByAcct := map[string][]string{}

	m.mu.Lock()
	changed := false
	for sid, s := range m.sessions {
		if s.inFlight {
			continue
		}
		if now.Sub(s.LastUsedAt) > m.persistTTL {
			if s.OpenInACP {
				s.inFlight = true
				toClose = append(toClose, s)
			} else {
				delete(m.sessions, sid)
				if s.ExplicitKey != "" && m.explicitIndex[s.ExplicitKey] == sid {
					delete(m.explicitIndex, s.ExplicitKey)
				}
				expiredByAcct[s.AccountID] = append(expiredByAcct[s.AccountID], sid)
				changed = true
			}
			continue
		}
		if s.OpenInACP && now.Sub(s.LastUsedAt) > m.idleCloseTTL {
			s.inFlight = true
			toClose = append(toClose, s)
		}
	}
	var snapshot persistedStore
	if changed {
		snapshot = m.snapshotLocked()
	}
	m.mu.Unlock()

	if changed {
		_ = m.saveSnapshot(snapshot)
	}

	for _, s := range toClose {
		s.turnMu.Lock()
		closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = m.acpClient.CloseSession(closeCtx, s.SessionID)
		cancel()

		m.mu.Lock()
		s.OpenInACP = false
		s.inFlight = false
		if now.Sub(s.LastUsedAt) > m.persistTTL {
			delete(m.sessions, s.SessionID)
			if s.ExplicitKey != "" && m.explicitIndex[s.ExplicitKey] == s.SessionID {
				delete(m.explicitIndex, s.ExplicitKey)
			}
			expiredByAcct[s.AccountID] = append(expiredByAcct[s.AccountID], s.SessionID)
		}
		snap := m.snapshotLocked()
		m.mu.Unlock()
		s.turnMu.Unlock()
		_ = m.saveSnapshot(snap)
	}

	for acctID, ids := range expiredByAcct {
		m.deleteFromCLIForAccount(ctx, acctID, ids)
	}
}

// Stats returns a snapshot of cache hit statistics and tracked session counts.
func (m *Manager) Stats() ManagerStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := m.stats
	out.TrackedSessions = len(m.sessions)
	open := 0
	for _, s := range m.sessions {
		if s.OpenInACP {
			open++
		}
	}
	out.OpenSessions = open
	return out
}

// SessionInfo is a public diagnostic view of a tracked session.
type SessionInfo struct {
	SessionID       string      `json:"session_id"`
	AccountID       string      `json:"account_id,omitempty"`
	ParentSessionID string      `json:"parent_session_id,omitempty"`
	IsCheckpoint    bool        `json:"is_checkpoint,omitempty"`
	ExplicitKey     string      `json:"explicit_key,omitempty"`
	Mode            string      `json:"mode"`
	Cwd             string      `json:"cwd"`
	ModelID         string      `json:"model_id"`
	MessageCount    int         `json:"message_count"`
	OpenInACP       bool        `json:"open_in_acp"`
	HitCount        int64       `json:"hit_count"`
	TurnCount       int64       `json:"turn_count"`
	Tokens               TokenTotals `json:"tokens"`
	TotalLatencyMs       int64       `json:"total_latency_ms"`
	LastLatencyMs        int64       `json:"last_latency_ms"`
	LastContextUsed      int         `json:"last_context_used,omitempty"`
	ContextWindowSize    int         `json:"context_window_size,omitempty"`
	LastTurnPromptTokens int64       `json:"last_turn_prompt_tokens,omitempty"`
	LastTurnCachedTokens int64       `json:"last_turn_cached_tokens,omitempty"`
	CreatedAt       time.Time   `json:"created_at"`
	LastUsedAt      time.Time   `json:"last_used_at"`
}

// ListSessions returns tracked sessions sorted by most recently used.
func (m *Manager) ListSessions() []SessionInfo {
	m.mu.RLock()
	out := make([]SessionInfo, 0, len(m.sessions))
	for _, s := range m.sessions {
		out = append(out, SessionInfo{
			SessionID:       s.SessionID,
			AccountID:       s.AccountID,
			ParentSessionID: s.ParentSessionID,
			IsCheckpoint:    s.IsCheckpoint,
			ExplicitKey:     s.ExplicitKey,
			Mode:            s.Mode,
			Cwd:             s.Cwd,
			ModelID:         s.ModelID,
			MessageCount:    len(s.MsgHashes),
			OpenInACP:       s.OpenInACP,
			HitCount:        s.HitCount,
			TurnCount:       s.TurnCount,
			Tokens:               s.Tokens,
			TotalLatencyMs:       s.TotalLatencyMs,
			LastLatencyMs:        s.LastLatencyMs,
			LastContextUsed:      s.LastContextUsed,
			ContextWindowSize:    s.ContextWindowSize,
			LastTurnPromptTokens: s.LastTurnPromptTokens,
			LastTurnCachedTokens: s.LastTurnCachedTokens,
			CreatedAt:       s.CreatedAt,
			LastUsedAt:      s.LastUsedAt,
		})
	}
	m.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		return out[i].LastUsedAt.After(out[j].LastUsedAt)
	})
	return out
}

// ModelStats returns per-model telemetry sorted by total tokens descending, then requests descending.
func (m *Manager) ModelStats() []ModelUsageStats {
	m.mu.RLock()
	out := make([]ModelUsageStats, 0, len(m.modelStats))
	for _, ms := range m.modelStats {
		out = append(out, *ms)
	}
	m.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Tokens.TotalTokens != out[j].Tokens.TotalTokens {
			return out[i].Tokens.TotalTokens > out[j].Tokens.TotalTokens
		}
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		return out[i].ModelID < out[j].ModelID
	})
	return out
}

// RecentTurns returns the recent turn telemetry entries (newest first).
func (m *Manager) RecentTurns() []TurnLogEntry {
	m.mu.RLock()
	out := make([]TurnLogEntry, len(m.recentTurns))
	copy(out, m.recentTurns)
	m.mu.RUnlock()
	return out
}

// RangeSummary computes aggregate stats, per-model stats, and turn entries filtered by [from, to].
// A zero from or to leaves that bound open.
func (m *Manager) RangeSummary(from, to time.Time) (ManagerStats, []ModelUsageStats, []TurnLogEntry) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	stats := ManagerStats{
		TrackedSessions:  len(m.sessions),
		SessionStorePath: m.storePath,
	}
	for _, s := range m.sessions {
		if s.OpenInACP {
			stats.OpenSessions++
		}
	}

	modelMap := map[string]*ModelUsageStats{}
	filtered := make([]TurnLogEntry, 0, len(m.recentTurns))

	for _, r := range m.recentTurns {
		if !from.IsZero() && r.Timestamp.Before(from) {
			continue
		}
		if !to.IsZero() && r.Timestamp.After(to) {
			continue
		}
		filtered = append(filtered, r)

		key := strings.TrimSpace(r.ModelID)
		if key == "" {
			key = "(default)"
		}
		ms, ok := modelMap[key]
		if !ok {
			ms = &ModelUsageStats{ModelID: key}
			modelMap[key] = ms
		}

		stats.TotalRequests++
		ms.Requests++
		ms.TotalLatencyMs += r.LatencyMs
		if r.Timestamp.After(ms.LastUsedAt) {
			ms.LastUsedAt = r.Timestamp
		}

		if r.Error != "" {
			stats.Errors++
			ms.Errors++
			continue
		}

		stats.Tokens.Add(r.Tokens)
		ms.Tokens.Add(r.Tokens)
		switch r.CacheStatus {
		case CacheStatusHit:
			stats.CacheHits++
			ms.CacheHits++
		case CacheStatusResumed:
			stats.CacheResumes++
			ms.CacheResumes++
		case CacheStatusForked:
			stats.CacheForks++
			ms.CacheForks++
		default:
			stats.CacheMisses++
			ms.CacheMisses++
		}
	}

	modelList := make([]ModelUsageStats, 0, len(modelMap))
	for _, ms := range modelMap {
		modelList = append(modelList, *ms)
	}
	sort.Slice(modelList, func(i, j int) bool {
		if modelList[i].Tokens.TotalTokens != modelList[j].Tokens.TotalTokens {
			return modelList[i].Tokens.TotalTokens > modelList[j].Tokens.TotalTokens
		}
		if modelList[i].Requests != modelList[j].Requests {
			return modelList[i].Requests > modelList[j].Requests
		}
		return modelList[i].ModelID < modelList[j].ModelID
	})

	return stats, modelList, filtered
}

// ResetStats clears aggregate counters, per-model token totals, and recent turn logs
// without discarding cached session hash chains.
func (m *Manager) ResetStats() {
	m.mu.Lock()
	m.stats = ManagerStats{
		SessionStorePath: m.storePath,
	}
	m.modelStats = map[string]*ModelUsageStats{}
	m.recentTurns = nil
	for _, s := range m.sessions {
		s.HitCount = 0
		s.TurnCount = 0
		s.Tokens = TokenTotals{}
		s.TotalLatencyMs = 0
		s.LastLatencyMs = 0
	}
	snap := m.snapshotLocked()
	m.mu.Unlock()
	_ = m.saveSnapshot(snap)
}

// InFlightCount returns the number of sessions currently executing a turn.
func (m *Manager) InFlightCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, s := range m.sessions {
		if s.inFlight {
			n++
		}
	}
	return n
}

// MarkAllClosedInACP marks every tracked session as no longer open in the ACP subprocess
// (e.g. after restarting `agy acp` to reload OAuth credentials) so subsequent turns cleanly
// resume or fall back to fresh sessions.
func (m *Manager) MarkAllClosedInACP() int {
	m.mu.Lock()
	reset := 0
	for _, s := range m.sessions {
		if s.OpenInACP {
			s.OpenInACP = false
			reset++
		}
	}
	snap := m.snapshotLocked()
	m.mu.Unlock()

	if reset > 0 {
		_ = m.saveSnapshot(snap)
	}
	return reset
}

// CloseOpenSession closes an active session in the ACP server (`session/close`) to free RAM
// while preserving its hash chain on disk for future `session/resume`.
func (m *Manager) CloseOpenSession(ctx context.Context, sessionID string) bool {
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	if !ok {
		m.mu.Unlock()
		return false
	}
	if !s.OpenInACP {
		m.mu.Unlock()
		return true
	}
	if s.inFlight {
		m.mu.Unlock()
		return false
	}
	s.inFlight = true
	m.mu.Unlock()

	s.turnMu.Lock()
	closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_ = m.acpClient.CloseSession(closeCtx, sessionID)
	cancel()

	m.mu.Lock()
	s.OpenInACP = false
	s.inFlight = false
	snap := m.snapshotLocked()
	m.mu.Unlock()
	s.turnMu.Unlock()

	_ = m.saveSnapshot(snap)
	return true
}

// DeleteSession closes and removes one session by ID, and deletes it from `agy` CLI storage.
func (m *Manager) DeleteSession(ctx context.Context, sessionID string) bool {
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	if !ok {
		m.mu.Unlock()
		return false
	}
	delete(m.sessions, sessionID)
	if s.ExplicitKey != "" && m.explicitIndex[s.ExplicitKey] == sessionID {
		delete(m.explicitIndex, s.ExplicitKey)
	}
	needClose := s.OpenInACP
	acctID := s.AccountID
	s.OpenInACP = false
	snap := m.snapshotLocked()
	m.mu.Unlock()

	if needClose {
		closeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_ = m.acpClient.CloseSession(closeCtx, sessionID)
		cancel()
	}
	m.deleteFromCLIForAccount(ctx, acctID, []string{sessionID})
	_ = m.saveSnapshot(snap)
	return true
}

// ClearAll closes all open ACP sessions, clears the persisted session cache, and deletes all
// gateway-tracked conversation IDs from `agy` CLI storage.
func (m *Manager) ClearAll(ctx context.Context) int {
	m.mu.Lock()
	var openIDs []string
	byAcct := map[string][]string{}
	count := len(m.sessions)
	for sid, s := range m.sessions {
		byAcct[s.AccountID] = append(byAcct[s.AccountID], sid)
		if s.OpenInACP {
			openIDs = append(openIDs, sid)
		}
	}
	m.sessions = map[string]*SessionRecord{}
	m.explicitIndex = map[string]string{}
	snap := m.snapshotLocked()
	m.mu.Unlock()

	for _, sid := range openIDs {
		closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_ = m.acpClient.CloseSession(closeCtx, sid)
		cancel()
	}
	for acctID, ids := range byAcct {
		m.deleteFromCLIForAccount(ctx, acctID, ids)
	}
	_ = m.saveSnapshot(snap)
	return count
}

func (m *Manager) deleteFromCLI(ctx context.Context, sessionIDs []string) {
	m.deleteFromCLIForAccount(ctx, m.ActiveAccount(), sessionIDs)
}

func (m *Manager) deleteFromCLIForAccount(ctx context.Context, accountID string, sessionIDs []string) {
	if m.acpClient == nil || len(sessionIDs) == 0 {
		return
	}
	m.mu.RLock()
	resolver := m.accountEnvResolver
	m.mu.RUnlock()

	timeout := 15*time.Second + time.Duration(len(sessionIDs))*2*time.Second
	if timeout > 2*time.Minute {
		timeout = 2 * time.Minute
	}
	delCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if resolver != nil {
		if strings.TrimSpace(accountID) == "" {
			// Legacy host session record; never touch host CLI storage in isolated mode.
			return
		}
		env, ok := resolver(accountID)
		if !ok {
			return
		}
		if err := m.acpClient.DeletePersistedSessionsWithEnv(delCtx, env, sessionIDs); err != nil && m.debug {
			log.Printf("[session] warning: failed to delete CLI conversations %v (account=%s): %v", sessionIDs, accountID, err)
		}
		return
	}

	if err := m.acpClient.DeletePersistedSessions(delCtx, sessionIDs); err != nil && m.debug {
		log.Printf("[session] warning: failed to delete CLI conversations %v: %v", sessionIDs, err)
	}
}

func (m *Manager) deleteFromCLIAsync(sessionIDs []string) {
	m.deleteFromCLIAsyncForAccount(m.ActiveAccount(), sessionIDs)
}

func (m *Manager) deleteFromCLIAsyncForAccount(accountID string, sessionIDs []string) {
	if m.acpClient == nil || len(sessionIDs) == 0 {
		return
	}
	copied := append([]string(nil), sessionIDs...)
	go m.deleteFromCLIForAccount(context.Background(), accountID, copied)
}

// Shutdown persists all tracked sessions and closes open ACP sessions cleanly.
func (m *Manager) Shutdown(ctx context.Context) {
	m.mu.Lock()
	snap := m.snapshotLocked()
	var openIDs []string
	for sid, s := range m.sessions {
		if s.OpenInACP {
			openIDs = append(openIDs, sid)
			s.OpenInACP = false
		}
	}
	m.mu.Unlock()

	_ = m.saveSnapshot(snap)
	for _, sid := range openIDs {
		closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_ = m.acpClient.CloseSession(closeCtx, sid)
		cancel()
	}
}

func (m *Manager) loadStore() error {
	if strings.TrimSpace(m.storePath) == "" {
		return nil
	}
	data, err := os.ReadFile(m.storePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read session store %s: %w", m.storePath, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}

	var store persistedStore
	if err := json.Unmarshal(data, &store); err != nil {
		return fmt.Errorf("parse session store %s: %w", m.storePath, err)
	}

	m.stats.TotalRequests = store.TotalRequests
	m.stats.CacheHits = store.CacheHits
	m.stats.CacheResumes = store.CacheResumes
	m.stats.CacheForks = store.CacheForks
	m.stats.CacheMisses = store.CacheMisses
	m.stats.Errors = store.Errors
	m.stats.Tokens = store.GlobalTokens
	for k, ms := range store.ModelStats {
		if ms != nil && k != "" {
			copied := *ms
			m.modelStats[k] = &copied
		}
	}
	if len(store.RecentTurns) > 0 {
		limit := m.recentRequestsLimit
		if limit <= 0 || len(store.RecentTurns) <= limit {
			limit = len(store.RecentTurns)
		}
		m.recentTurns = append([]TurnLogEntry(nil), store.RecentTurns[:limit]...)
	}

	now := time.Now().UTC()
	expiredByAcct := map[string][]string{}
	expiredCount := 0
	for _, s := range store.Sessions {
		if s == nil || s.SessionID == "" || len(s.MsgHashes) == 0 {
			continue
		}
		if now.Sub(s.LastUsedAt) > m.persistTTL {
			expiredByAcct[s.AccountID] = append(expiredByAcct[s.AccountID], s.SessionID)
			expiredCount++
			continue
		}
		s.OpenInACP = false
		s.inFlight = false
		m.sessions[s.SessionID] = s
		if s.ExplicitKey != "" {
			m.explicitIndex[s.ExplicitKey] = s.SessionID
		}
	}
	if expiredCount > 0 {
		for acctID, ids := range expiredByAcct {
			m.deleteFromCLIAsyncForAccount(acctID, ids)
		}
		_ = m.saveSnapshot(m.snapshotLocked())
	}
	return nil
}

func (m *Manager) snapshotLocked() persistedStore {
	list := make([]*SessionRecord, 0, len(m.sessions))
	for _, s := range m.sessions {
		if len(s.MsgHashes) == 0 {
			continue
		}
		copied := &SessionRecord{
			SessionID:       s.SessionID,
			AccountID:       s.AccountID,
			ParentSessionID: s.ParentSessionID,
			IsCheckpoint:    s.IsCheckpoint,
			ExplicitKey:     s.ExplicitKey,
			Mode:            s.Mode,
			Cwd:             s.Cwd,
			ModelID:         s.ModelID,
			SystemPrompt:    s.SystemPrompt,
			SystemHash:      s.SystemHash,
			MsgHashes:       append([]string(nil), s.MsgHashes...),
			ConvHashes:      append([]string(nil), s.ConvHashes...),
			CreatedAt:       s.CreatedAt,
			LastUsedAt:      s.LastUsedAt,
			HitCount:        s.HitCount,
			TurnCount:       s.TurnCount,
			Tokens:               s.Tokens,
			TotalLatencyMs:       s.TotalLatencyMs,
			LastLatencyMs:        s.LastLatencyMs,
			LastContextUsed:      s.LastContextUsed,
			ContextWindowSize:    s.ContextWindowSize,
			LastTurnPromptTokens: s.LastTurnPromptTokens,
			LastTurnCachedTokens: s.LastTurnCachedTokens,
		}
		list = append(list, copied)
	}
	modelStatsCopy := make(map[string]*ModelUsageStats, len(m.modelStats))
	for k, ms := range m.modelStats {
		copied := *ms
		modelStatsCopy[k] = &copied
	}
	return persistedStore{
		Version:       2,
		UpdatedAt:     time.Now().UTC(),
		TotalRequests: m.stats.TotalRequests,
		CacheHits:     m.stats.CacheHits,
		CacheResumes:  m.stats.CacheResumes,
		CacheForks:    m.stats.CacheForks,
		CacheMisses:   m.stats.CacheMisses,
		Errors:        m.stats.Errors,
		GlobalTokens:  m.stats.Tokens,
		ModelStats:    modelStatsCopy,
		RecentTurns:   append([]TurnLogEntry(nil), m.recentTurns...),
		Sessions:      list,
	}
}

func (m *Manager) saveSnapshot(store persistedStore) error {
	if strings.TrimSpace(m.storePath) == "" {
		return nil
	}
	dir := filepath.Dir(m.storePath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		return err
	}
	tmpPath := m.storePath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmpPath, m.storePath)
}
