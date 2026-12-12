package server

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"agy_acp/internal/acp"
	"agy_acp/internal/openai"
	"agy_acp/internal/session"
)

const (
	livePhaseWaiting   = "waiting"
	livePhaseThinking  = "thinking"
	livePhaseAnswering = "answering"
	livePhaseCompleted = "completed"
	livePhaseError     = "error"

	livePromptMaxRunes        = 4000
	liveProgressThrottle      = 400 * time.Millisecond
	liveSSEHeartbeatInterval  = 15 * time.Second
	defaultLiveRetentionTTL   = 5 * time.Minute
)

// LiveSession represents an active generating turn or the most recently completed turn
// (retained for up to 5 minutes until the next request arrives).
type LiveSession struct {
	RunID                  string    `json:"run_id"`
	SessionID              string    `json:"session_id"`
	ModelID                string    `json:"model_id"`
	RoutedModelID          string    `json:"routed_model_id,omitempty"`
	ReasoningEffort        string    `json:"reasoning_effort"`
	ReasoningEffortAuto    bool      `json:"reasoning_effort_auto,omitempty"`
	Phase                  string    `json:"phase"`
	Completed              bool      `json:"completed"`
	LastUserPrompt         string    `json:"last_user_prompt"`
	ContextUsedTokens      int       `json:"context_used_tokens"`
	ContextWindowSize      int       `json:"context_window_size"`
	ContextEstimatedTokens int       `json:"context_estimated_tokens"`
	TotalMessages          int       `json:"total_messages"`
	CacheStatus            string    `json:"cache_status"`
	MatchedMessages        int       `json:"matched_messages"`
	CacheHitRate           *float64  `json:"cache_hit_rate,omitempty"`
	CacheHitRateSource     string    `json:"cache_hit_rate_source"`
	TTFTMs                 int64     `json:"ttft_ms"`
	TotalLatencyMs         int64     `json:"total_latency_ms,omitempty"`
	StartedAt              time.Time `json:"started_at"`
	FirstTokenAt           time.Time `json:"first_token_at"`
	FinishedAt             time.Time `json:"finished_at,omitempty"`
	OutputChars            int       `json:"output_chars"`
	ThoughtChars           int       `json:"thought_chars"`
	Stream                 bool      `json:"stream"`
}

type liveFinishResult struct {
	Usage        *acp.ACPUsage
	TotalLatency time.Duration
	Failed       bool
}

type liveSessionEntry struct {
	data          LiveSession
	firstTokenSet bool
	lastBroadcast time.Time
}

type liveSessionsPayload struct {
	Sessions []LiveSession `json:"sessions"`
}

type liveSessionTracker struct {
	mu              sync.RWMutex
	entries         map[string]*liveSessionEntry
	lastCompleted   *LiveSession
	expireTimer     *time.Timer
	retentionTTL    time.Duration
	subscribers     map[uint64]chan []byte
	nextRunSeq      uint64
	nextSubID       uint64
}

func newLiveSessionTracker() *liveSessionTracker {
	return &liveSessionTracker{
		entries:      make(map[string]*liveSessionEntry),
		retentionTTL: defaultLiveRetentionTTL,
		subscribers:  make(map[uint64]chan []byte),
	}
}

func (t *liveSessionTracker) setRetentionTTL(d time.Duration) {
	t.mu.Lock()
	if d > 0 {
		t.retentionTTL = d
	}
	t.mu.Unlock()
}

func (t *liveSessionTracker) nextRunID() string {
	seq := atomic.AddUint64(&t.nextRunSeq, 1)
	return fmt.Sprintf("live-%d-%d", time.Now().UnixNano(), seq)
}

// Register records an active turn immediately in `waiting` state (before first token arrives),
// replacing any retained completed snapshot and broadcasting right away so users can see
// that the request reached the proxy and hit cache even while upstream is still prefilling.
func (t *liveSessionTracker) Register(initial LiveSession) string {
	if initial.RunID == "" {
		initial.RunID = t.nextRunID()
	}
	if initial.Phase == "" {
		initial.Phase = livePhaseWaiting
	}
	now := time.Now()
	t.mu.Lock()
	t.clearCompletedLocked()
	t.entries[initial.RunID] = &liveSessionEntry{
		data:          initial,
		firstTokenSet: false,
		lastBroadcast: now,
	}
	payload := t.encodeSnapshotLocked(now)
	subs := t.snapshotSubscribersLocked()
	t.mu.Unlock()

	deliverLivePayload(subs, payload)
	return initial.RunID
}

// RecordChunk transitions the turn from `waiting` to `thinking`/`answering` on the first
// non-empty chunk (locking TTFT and broadcasting immediately), and updates live output thereafter.
func (t *liveSessionTracker) RecordChunk(runID, phase string, deltaRunes int, now time.Time) {
	if runID == "" || deltaRunes <= 0 {
		return
	}
	t.mu.Lock()
	entry, ok := t.entries[runID]
	if !ok {
		t.mu.Unlock()
		return
	}

	firstToken := !entry.firstTokenSet
	phaseChanged := entry.data.Phase != phase
	if firstToken {
		entry.firstTokenSet = true
		entry.data.FirstTokenAt = now.UTC()
		ttft := now.Sub(entry.data.StartedAt).Milliseconds()
		if ttft < 0 {
			ttft = 0
		}
		entry.data.TTFTMs = ttft
	}
	entry.data.Phase = phase
	if phase == livePhaseThinking {
		entry.data.ThoughtChars += deltaRunes
	} else {
		entry.data.OutputChars += deltaRunes
	}

	shouldBroadcast := firstToken || phaseChanged || now.Sub(entry.lastBroadcast) >= liveProgressThrottle
	var payload []byte
	var subs []chan []byte
	if shouldBroadcast {
		entry.lastBroadcast = now
		payload = t.encodeSnapshotLocked(now)
		subs = t.snapshotSubscribersLocked()
	}
	t.mu.Unlock()

	if shouldBroadcast {
		deliverLivePayload(subs, payload)
	}
}

// UpdateContextUsage refreshes exact upstream context usage/window tokens reported via `usage_update`.
func (t *liveSessionTracker) UpdateContextUsage(runID string, used, size int) {
	if runID == "" || (used <= 0 && size <= 0) {
		return
	}
	t.mu.Lock()
	entry, ok := t.entries[runID]
	if !ok {
		t.mu.Unlock()
		return
	}
	changed := false
	if used > 0 && entry.data.ContextUsedTokens != used {
		entry.data.ContextUsedTokens = used
		changed = true
	}
	if size > 0 && entry.data.ContextWindowSize != size {
		entry.data.ContextWindowSize = size
		changed = true
	}
	now := time.Now()
	var payload []byte
	var subs []chan []byte
	if changed {
		entry.lastBroadcast = now
		payload = t.encodeSnapshotLocked(now)
		subs = t.snapshotSubscribersLocked()
	}
	t.mu.Unlock()

	if changed {
		deliverLivePayload(subs, payload)
	}
}

// Finish completes the turn and retains its final snapshot (including `error` if canceled/failed)
// for `retentionTTL` (default 5m) until either a new request arrives or the TTL elapses.
func (t *liveSessionTracker) Finish(runID string, result *liveFinishResult) {
	if runID == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	entry, ok := t.entries[runID]
	if !ok {
		t.mu.Unlock()
		return
	}
	finalData := entry.data
	delete(t.entries, runID)

	finalData.Completed = true
	finalData.FinishedAt = now.UTC()
	if result != nil && result.Failed {
		finalData.Phase = livePhaseError
	} else {
		finalData.Phase = livePhaseCompleted
	}
	if result != nil && result.TotalLatency > 0 {
		finalData.TotalLatencyMs = result.TotalLatency.Milliseconds()
	} else {
		dur := now.Sub(finalData.StartedAt).Milliseconds()
		if dur < 0 {
			dur = 0
		}
		finalData.TotalLatencyMs = dur
	}
	if result != nil && result.Usage != nil {
		tk := session.TokensFromACPUsage(result.Usage)
		if tk.PromptTokens > 0 {
			pct := roundOneDecimal(float64(tk.CachedTokens) * 100.0 / float64(tk.PromptTokens))
			finalData.CacheHitRate = &pct
			finalData.CacheHitRateSource = "actual"
		}
		if finalData.ContextUsedTokens <= 0 && tk.TotalTokens > 0 {
			finalData.ContextUsedTokens = int(tk.TotalTokens)
		}
	}

	if len(t.entries) == 0 {
		t.setCompletedLocked(finalData)
	}
	payload := t.encodeSnapshotLocked(now)
	subs := t.snapshotSubscribersLocked()
	t.mu.Unlock()

	deliverLivePayload(subs, payload)
}

func (t *liveSessionTracker) clearCompletedLocked() {
	t.lastCompleted = nil
	if t.expireTimer != nil {
		t.expireTimer.Stop()
		t.expireTimer = nil
	}
}

func (t *liveSessionTracker) setCompletedLocked(snap LiveSession) {
	t.clearCompletedLocked()
	cp := cloneLiveSession(snap)
	t.lastCompleted = &cp
	ttl := t.retentionTTL
	if ttl <= 0 {
		ttl = defaultLiveRetentionTTL
	}
	expectedRunID := cp.RunID
	t.expireTimer = time.AfterFunc(ttl, func() {
		t.expireCompletedIfMatch(expectedRunID)
	})
}

func (t *liveSessionTracker) expireCompletedIfMatch(runID string) {
	t.mu.Lock()
	if t.lastCompleted == nil || t.lastCompleted.RunID != runID {
		t.mu.Unlock()
		return
	}
	t.clearCompletedLocked()
	payload := t.encodeSnapshotLocked(time.Now())
	subs := t.snapshotSubscribersLocked()
	t.mu.Unlock()

	deliverLivePayload(subs, payload)
}

// ListVisible returns currently generating sessions, or the most recently completed session
// if no active session is generating and it is still within the 5-minute retention window.
func (t *liveSessionTracker) ListVisible() []LiveSession {
	t.mu.RLock()
	out := t.listVisibleLocked(time.Now())
	t.mu.RUnlock()
	return out
}

func (t *liveSessionTracker) listVisibleLocked(now time.Time) []LiveSession {
	out := make([]LiveSession, 0, len(t.entries))
	for _, entry := range t.entries {
		out = append(out, cloneLiveSession(entry.data))
	}
	if len(out) > 0 {
		sort.Slice(out, func(i, j int) bool {
			if !out[i].StartedAt.Equal(out[j].StartedAt) {
				return out[i].StartedAt.After(out[j].StartedAt)
			}
			return out[i].RunID > out[j].RunID
		})
		return out
	}

	if t.lastCompleted != nil {
		ttl := t.retentionTTL
		if ttl <= 0 {
			ttl = defaultLiveRetentionTTL
		}
		if !t.lastCompleted.FinishedAt.IsZero() && now.Sub(t.lastCompleted.FinishedAt) < ttl {
			return []LiveSession{cloneLiveSession(*t.lastCompleted)}
		}
	}
	return []LiveSession{}
}

func cloneLiveSession(src LiveSession) LiveSession {
	cp := src
	if src.CacheHitRate != nil {
		v := *src.CacheHitRate
		cp.CacheHitRate = &v
	}
	return cp
}

func (t *liveSessionTracker) encodeSnapshotLocked(now time.Time) []byte {
	b, _ := json.Marshal(liveSessionsPayload{
		Sessions: t.listVisibleLocked(now),
	})
	return b
}

func (t *liveSessionTracker) snapshotSubscribersLocked() []chan []byte {
	if len(t.subscribers) == 0 {
		return nil
	}
	subs := make([]chan []byte, 0, len(t.subscribers))
	for _, ch := range t.subscribers {
		subs = append(subs, ch)
	}
	return subs
}

func (t *liveSessionTracker) Subscribe() (initial []byte, ch chan []byte, unsubscribe func()) {
	ch = make(chan []byte, 1)
	t.mu.Lock()
	t.nextSubID++
	id := t.nextSubID
	t.subscribers[id] = ch
	initial = t.encodeSnapshotLocked(time.Now())
	t.mu.Unlock()

	unsubscribe = func() {
		t.mu.Lock()
		delete(t.subscribers, id)
		t.mu.Unlock()
	}
	return initial, ch, unsubscribe
}

func deliverLivePayload(subs []chan []byte, payload []byte) {
	for _, ch := range subs {
		select {
		case ch <- payload:
		default:
			// Drop stale unread snapshot so slow clients always receive the latest state.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- payload:
			default:
			}
		}
	}
}

func buildInitialLiveSession(
	req *openai.ChatCompletionRequest,
	routed routedModelTarget,
	turn *session.RoutedTurn,
	startedAt time.Time,
) LiveSession {
	displayModel := strings.TrimSpace(routed.BaseModelID)
	if displayModel == "" {
		displayModel = strings.TrimSpace(req.Model)
	}
	if displayModel == "" {
		displayModel = turn.ModelID
	}

	ls := LiveSession{
		SessionID:              turn.Record.SessionID,
		ModelID:                displayModel,
		RoutedModelID:          routed.UpstreamModelID,
		ReasoningEffort:        routed.ResolvedEffort,
		ReasoningEffortAuto:    routed.UsedAuto,
		LastUserPrompt:         extractLastUserPrompt(req.Messages),
		ContextUsedTokens:      turn.Record.LastContextUsed,
		ContextWindowSize:      turn.Record.ContextWindowSize,
		ContextEstimatedTokens: estimateRequestContextTokens(req),
		TotalMessages:          turn.TotalCount,
		CacheStatus:            turn.CacheStatus,
		MatchedMessages:        turn.MatchedCount,
		StartedAt:              startedAt.UTC(),
		Stream:                 req.Stream,
	}

	switch turn.CacheStatus {
	case session.CacheStatusMiss:
		zero := 0.0
		ls.CacheHitRate = &zero
		ls.CacheHitRateSource = "miss"
	case session.CacheStatusForked:
		ls.CacheHitRateSource = "forked"
	default: // HIT or RESUMED
		if turn.Record.LastTurnPromptTokens > 0 {
			pct := roundOneDecimal(float64(turn.Record.LastTurnCachedTokens) * 100.0 / float64(turn.Record.LastTurnPromptTokens))
			ls.CacheHitRate = &pct
			ls.CacheHitRateSource = "last_turn"
		} else if turn.Record.Tokens.PromptTokens > 0 {
			pct := roundOneDecimal(float64(turn.Record.Tokens.CachedTokens) * 100.0 / float64(turn.Record.Tokens.PromptTokens))
			ls.CacheHitRate = &pct
			ls.CacheHitRateSource = "session"
		} else {
			ls.CacheHitRateSource = "pending"
		}
	}

	return ls
}

func roundOneDecimal(v float64) float64 {
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return math.Round(v*10) / 10
}

func extractLastUserPrompt(msgs []openai.ChatMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(msgs[i].Role), "user") {
			txt := compactPromptPreview(msgs[i].ExtractPlainText())
			if txt != "" {
				return txt
			}
		}
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if txt := compactPromptPreview(msgs[i].ExtractPlainText()); txt != "" {
			return txt
		}
	}
	return ""
}

func compactPromptPreview(raw string) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(lines))
	blankStreak := 0
	for _, line := range lines {
		t := strings.TrimRight(line, " \t")
		if strings.TrimSpace(t) == "" {
			if len(cleaned) == 0 {
				continue
			}
			blankStreak++
			if blankStreak <= 1 {
				cleaned = append(cleaned, "")
			}
			continue
		}
		blankStreak = 0
		cleaned = append(cleaned, t)
	}
	for len(cleaned) > 0 && cleaned[len(cleaned)-1] == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}
	joined := strings.Join(cleaned, "\n")
	if utf8.RuneCountInString(joined) <= livePromptMaxRunes {
		return joined
	}
	runes := []rune(joined)
	return string(runes[:livePromptMaxRunes]) + "…"
}

func estimateRequestContextTokens(req *openai.ChatCompletionRequest) int {
	if req == nil {
		return 0
	}
	var asciiBytes, nonASCIIRunes int
	for i := range req.Messages {
		txt := req.Messages[i].ExtractPlainText()
		for _, r := range txt {
			if r < 128 {
				asciiBytes++
			} else {
				nonASCIIRunes++
			}
		}
	}
	// Heuristic: ~4 ASCII chars/token, ~1.5 CJK/non-ASCII runes/token, plus small per-message overhead.
	est := asciiBytes/4 + (nonASCIIRunes*2+2)/3 + len(req.Messages)*4
	if est < 1 && len(req.Messages) > 0 {
		est = 1
	}
	return est
}

func (s *Server) handleLiveSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}

	wantsSSE := strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream") ||
		r.URL.Query().Get("stream") == "1" ||
		strings.EqualFold(r.URL.Query().Get("stream"), "true")

	if !wantsSSE {
		writeJSON(w, http.StatusOK, liveSessionsPayload{
			Sessions: s.liveTracker.ListVisible(),
		})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeOpenAIError(w, http.StatusInternalServerError, "streaming unsupported by response writer", "server_error", "stream_unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	initial, ch, unsubscribe := s.liveTracker.Subscribe()
	defer unsubscribe()

	_, _ = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", initial)
	flusher.Flush()

	heartbeat := time.NewTicker(liveSSEHeartbeatInterval)
	defer heartbeat.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case payload := <-ch:
			_, _ = fmt.Fprintf(w, "event: snapshot\ndata: %s\n\n", payload)
			flusher.Flush()
		case <-heartbeat.C:
			_, _ = fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		}
	}
}
