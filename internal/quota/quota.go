package quota

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultEndpoint is the upstream Antigravity Cloud Code backend URL used by `agy`.
	DefaultEndpoint = "https://daily-cloudcode-pa.googleapis.com"

	// DefaultUserAgent mimics the `agy` CLI user agent when calling v1internal quota APIs.
	DefaultUserAgent = "antigravity/1.5.21 linux/amd64"
)

// DefaultTokenPath returns the local `agy` OAuth token file path, overridable via AGY_OAUTH_TOKEN_PATH.
// For agy v1.6+, the unified token filename (`antigravity-oauth-token-unified`) is preferred when present.
func DefaultTokenPath() string {
	if p := strings.TrimSpace(os.Getenv("AGY_OAUTH_TOKEN_PATH")); p != "" {
		return p
	}
	return resolveDefaultTokenPathInDir(defaultTokenDir())
}

func defaultTokenDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "/root"
	}
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

func resolveDefaultTokenPathInDir(dir string) string {
	unified := filepath.Join(dir, "antigravity-oauth-token-unified")
	legacy := filepath.Join(dir, "antigravity-oauth-token")

	uInfo, uErr := os.Stat(unified)
	lInfo, lErr := os.Stat(legacy)
	switch {
	case uErr == nil && lErr == nil:
		if !uInfo.ModTime().Before(lInfo.ModTime()) {
			return unified
		}
		return legacy
	case uErr == nil:
		return unified
	case lErr == nil:
		return legacy
	default:
		return unified
	}
}

// AccountInfo describes subscription tier and identity metadata without exposing raw OAuth tokens.
type AccountInfo struct {
	Email           string `json:"email,omitempty"`
	AuthMethod      string `json:"auth_method,omitempty"`
	TokenExpiry     string `json:"token_expiry,omitempty"`
	TokenExpired    bool   `json:"token_expired"`
	TierID          string `json:"tier_id,omitempty"`
	TierName        string `json:"tier_name,omitempty"`
	TierDescription string `json:"tier_description,omitempty"`
	UpgradeURI      string `json:"upgrade_uri,omitempty"`
	UpgradeText     string `json:"upgrade_text,omitempty"`
	HasProject      bool   `json:"has_project"`
}

// CreditItem describes an optional AI credit balance entry returned by Antigravity.
type CreditItem struct {
	CreditType                 string `json:"credit_type,omitempty"`
	CreditAmount               string `json:"credit_amount,omitempty"`
	MinimumCreditAmountForUse  string `json:"minimum_credit_amount_for_usage,omitempty"`
}

// QuotaBucket represents a single rate-limit window (e.g. weekly or 5-hour) within a quota group.
type QuotaBucket struct {
	BucketID          string  `json:"bucket_id,omitempty"`
	DisplayName       string  `json:"display_name,omitempty"`
	Window            string  `json:"window,omitempty"`
	RemainingFraction float64 `json:"remaining_fraction"`
	RemainingPercent  float64 `json:"remaining_percent"`
	ResetTime         string  `json:"reset_time,omitempty"`
	Description       string  `json:"description,omitempty"`
}

// QuotaGroup represents a model group quota summary from `retrieveUserQuotaSummary`.
type QuotaGroup struct {
	DisplayName string        `json:"display_name"`
	Description string        `json:"description,omitempty"`
	Buckets     []QuotaBucket `json:"buckets"`
}

// ModelQuota represents per-model quota information merged from `retrieveUserQuota` and `fetchAvailableModels`.
type ModelQuota struct {
	ModelID           string  `json:"model_id"`
	DisplayName       string  `json:"display_name,omitempty"`
	RemainingFraction float64 `json:"remaining_fraction"`
	RemainingPercent  float64 `json:"remaining_percent"`
	ResetTime         string  `json:"reset_time,omitempty"`
	TokenType         string  `json:"token_type,omitempty"`
	Recommended       bool    `json:"recommended,omitempty"`
}

// PoolSummary aggregates individual model quotas into shared model family pools (e.g. Gemini / Claude).
type PoolSummary struct {
	PoolName          string   `json:"pool_name"`
	RemainingFraction float64  `json:"remaining_fraction"`
	RemainingPercent  float64  `json:"remaining_percent"`
	ResetTime         string   `json:"reset_time,omitempty"`
	Models            []string `json:"models"`
}

// Snapshot is the complete JSON payload returned by `/api/quota`.
type Snapshot struct {
	Available       bool          `json:"available"`
	Error           string        `json:"error,omitempty"`
	FetchedAt       time.Time     `json:"fetched_at"`
	FromCache       bool          `json:"from_cache"`
	CacheTTLSeconds int           `json:"cache_ttl_seconds"`
	Account         AccountInfo   `json:"account"`
	Credits         []CreditItem  `json:"credits"`
	Groups          []QuotaGroup  `json:"groups"`
	Pools           []PoolSummary `json:"pools"`
	Models          []ModelQuota  `json:"models"`
	Description     string        `json:"description,omitempty"`
	Warnings        []string      `json:"warnings,omitempty"`
}

// Fetcher reads the local `agy` OAuth token and queries Cloud Code v1internal endpoints with TTL caching.
type Fetcher struct {
	endpoint    string
	tokenPath   string
	isolatedDir string
	dynamicPath bool
	agyBin      string
	subprocEnv  []string
	userAgent   string
	httpClient  *http.Client
	refreshFn   func(context.Context) error

	mu       sync.Mutex
	cached   *Snapshot
	cachedAt time.Time
}

// SetIsolatedEnv binds this Fetcher strictly to an isolated account HOME directory
// so neither token reads nor `agy usage --json` ever touch the host environment.
func (f *Fetcher) SetIsolatedEnv(homeDir string, env []string) {
	dir := filepath.Join(strings.TrimSpace(homeDir), ".gemini", "antigravity-cli")
	f.mu.Lock()
	f.isolatedDir = dir
	f.tokenPath = resolveDefaultTokenPathInDir(dir)
	f.dynamicPath = false
	if len(env) > 0 {
		f.subprocEnv = append([]string(nil), env...)
	} else {
		f.subprocEnv = nil
	}
	f.cached = nil
	f.cachedAt = time.Time{}
	f.mu.Unlock()
}

// InvalidateCache clears the cached quota snapshot so the next Fetch reads fresh data.
func (f *Fetcher) InvalidateCache() {
	f.mu.Lock()
	f.cached = nil
	f.cachedAt = time.Time{}
	f.mu.Unlock()
}

// SetAgyBinary configures the local `agy` executable so quota queries can use `agy usage --json`
// directly (which includes both Gemini and Claude weekly + 5h limits).
func (f *Fetcher) SetAgyBinary(binPath string) {
	f.mu.Lock()
	f.agyBin = strings.TrimSpace(binPath)
	f.mu.Unlock()
}

// NewFetcher creates a quota Fetcher targeting endpoint using tokenPath and optional token refresh callback.
func NewFetcher(endpoint, tokenPath string, refreshFn func(context.Context) error) *Fetcher {
	ep := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if ep == "" {
		ep = DefaultEndpoint
	}
	tp := strings.TrimSpace(tokenPath)
	dynamic := false
	if tp == "" {
		tp = DefaultTokenPath()
		dynamic = strings.TrimSpace(os.Getenv("AGY_OAUTH_TOKEN_PATH")) == ""
	}
	return &Fetcher{
		endpoint:    ep,
		tokenPath:   tp,
		dynamicPath: dynamic,
		userAgent:   DefaultUserAgent,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
		refreshFn: refreshFn,
	}
}

type localTokenFile struct {
	Token struct {
		AccessToken string `json:"access_token"`
		Expiry      string `json:"expiry"`
	} `json:"token"`
	AuthMethod string `json:"auth_method"`
	Email      string `json:"id_token_email"`
}

// Fetch returns a quota Snapshot from cache if fresh, otherwise fetches live data from upstream.
func (f *Fetcher) Fetch(ctx context.Context, ttl time.Duration, forceRefresh bool) Snapshot {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	ttlSec := int(ttl.Seconds())

	f.mu.Lock()
	if !forceRefresh && f.cached != nil && time.Since(f.cachedAt) < ttl {
		snap := cloneSnapshot(*f.cached)
		snap.FromCache = true
		snap.CacheTTLSeconds = ttlSec
		f.mu.Unlock()
		return snap
	}
	f.mu.Unlock()

	snap := f.fetchLive(ctx, ttlSec)

	f.mu.Lock()
	if snap.Available {
		copied := cloneSnapshot(snap)
		f.cached = &copied
		f.cachedAt = time.Now()
	} else if forceRefresh || f.cached == nil {
		// Clear stale cache only if there wasn't one or caller explicitly requested refresh.
		if forceRefresh {
			f.cached = nil
		}
	}
	f.mu.Unlock()

	return snap
}

func (f *Fetcher) activeTokenPath() string {
	f.mu.Lock()
	isoDir := f.isolatedDir
	dyn := f.dynamicPath
	tp := f.tokenPath
	f.mu.Unlock()

	if isoDir != "" {
		return resolveDefaultTokenPathInDir(isoDir)
	}
	if dyn {
		return DefaultTokenPath()
	}
	if _, err := os.Stat(tp); err == nil {
		return tp
	}
	base := filepath.Base(tp)
	dir := filepath.Dir(tp)
	if base == "antigravity-oauth-token" {
		alt := filepath.Join(dir, "antigravity-oauth-token-unified")
		if _, err := os.Stat(alt); err == nil {
			return alt
		}
	} else if base == "antigravity-oauth-token-unified" {
		alt := filepath.Join(dir, "antigravity-oauth-token")
		if _, err := os.Stat(alt); err == nil {
			return alt
		}
	}
	return tp
}

func (f *Fetcher) readTokenFile() (*localTokenFile, bool, error) {
	path := f.activeTokenPath()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	var tf localTokenFile
	if err := json.Unmarshal(raw, &tf); err != nil {
		return nil, false, fmt.Errorf("parse token file: %w", err)
	}
	if strings.TrimSpace(tf.Token.AccessToken) == "" {
		return nil, false, fmt.Errorf("oauth token file has no access_token")
	}
	expired := false
	if expStr := strings.TrimSpace(tf.Token.Expiry); expStr != "" {
		if t, err := parseFlexibleTime(expStr); err == nil {
			expired = !time.Now().Before(t)
		}
	}
	return &tf, expired, nil
}

func parseFlexibleTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

func emptySnapshot(ttlSec int) Snapshot {
	return Snapshot{
		FetchedAt:       time.Now().UTC(),
		CacheTTLSeconds: ttlSec,
		Credits:         []CreditItem{},
		Groups:          []QuotaGroup{},
		Pools:           []PoolSummary{},
		Models:          []ModelQuota{},
		Warnings:        []string{},
	}
}

func (f *Fetcher) fetchLive(ctx context.Context, ttlSec int) Snapshot {
	snap := emptySnapshot(ttlSec)

	f.mu.Lock()
	agyBin := f.agyBin
	f.mu.Unlock()

	if agyBin != "" {
		if cliSnap, err := f.fetchViaCLI(ctx, agyBin, ttlSec); err == nil {
			if tf, expired, rErr := f.readTokenFile(); rErr == nil {
				cliSnap.Account.Email = strings.TrimSpace(tf.Email)
				cliSnap.Account.AuthMethod = strings.TrimSpace(tf.AuthMethod)
				cliSnap.Account.TokenExpiry = strings.TrimSpace(tf.Token.Expiry)
				cliSnap.Account.TokenExpired = expired
			}
			return cliSnap
		}
	}

	tf, expired, err := f.readTokenFile()
	if err != nil {
		snap.Error = fmt.Sprintf("无法读取 agy 认证凭证 (%s): %v", filepath.Base(f.activeTokenPath()), err)
		return snap
	}

	refreshed := false
	if expired && f.refreshFn != nil {
		if rErr := f.refreshFn(ctx); rErr == nil {
			refreshed = true
			if updated, exp2, err2 := f.readTokenFile(); err2 == nil {
				tf = updated
				expired = exp2
			}
		}
	}

	snap.Account.Email = strings.TrimSpace(tf.Email)
	snap.Account.AuthMethod = strings.TrimSpace(tf.AuthMethod)
	snap.Account.TokenExpiry = strings.TrimSpace(tf.Token.Expiry)
	snap.Account.TokenExpired = expired

	loadPayload := map[string]interface{}{
		"metadata": map[string]interface{}{
			"ideType": "ANTIGRAVITY",
		},
	}

	var loadRes loadCodeAssistResponse
	status, err := f.postJSON(ctx, tf.Token.AccessToken, "loadCodeAssist", loadPayload, &loadRes)
	if status == http.StatusUnauthorized && !refreshed && f.refreshFn != nil {
		if rErr := f.refreshFn(ctx); rErr == nil {
			refreshed = true
			if updated, exp2, err2 := f.readTokenFile(); err2 == nil {
				tf = updated
				snap.Account.TokenExpiry = strings.TrimSpace(tf.Token.Expiry)
				snap.Account.TokenExpired = exp2
				status, err = f.postJSON(ctx, tf.Token.AccessToken, "loadCodeAssist", loadPayload, &loadRes)
			}
		}
	}
	if err != nil {
		snap.Error = fmt.Sprintf("查询账号等级失败: %v", err)
		return snap
	}

	tier := selectEffectiveTier(loadRes.PaidTier, loadRes.CurrentTier)
	if tier != nil {
		snap.Account.TierID = tier.ID
		snap.Account.TierName = tier.Name
		snap.Account.TierDescription = tier.Description
		snap.Account.UpgradeURI = tier.UpgradeSubscriptionURI
		snap.Account.UpgradeText = tier.UpgradeSubscriptionText
	}
	project := strings.TrimSpace(loadRes.CloudAICompanionProject)
	snap.Account.HasProject = project != ""

	credits := collectCredits(loadRes)
	if len(credits) > 0 {
		snap.Credits = credits
	}

	projBody := map[string]interface{}{}
	if project != "" {
		projBody["project"] = project
	}

	var (
		wg         sync.WaitGroup
		summaryRes retrieveQuotaSummaryResponse
		summaryErr error
		quotaRes   retrieveUserQuotaResponse
		quotaErr   error
		modelsRes  fetchAvailableModelsResponse
		modelsErr  error
	)

	wg.Add(3)
	go func() {
		defer wg.Done()
		_, summaryErr = f.postJSON(ctx, tf.Token.AccessToken, "retrieveUserQuotaSummary", projBody, &summaryRes)
	}()
	go func() {
		defer wg.Done()
		_, quotaErr = f.postJSON(ctx, tf.Token.AccessToken, "retrieveUserQuota", projBody, &quotaRes)
	}()
	go func() {
		defer wg.Done()
		_, modelsErr = f.postJSON(ctx, tf.Token.AccessToken, "fetchAvailableModels", projBody, &modelsRes)
	}()
	wg.Wait()

	if summaryErr != nil {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("retrieveUserQuotaSummary: %v", summaryErr))
	} else {
		snap.Description = summaryRes.Description
		for _, g := range summaryRes.Groups {
			qg := QuotaGroup{
				DisplayName: g.DisplayName,
				Description: g.Description,
				Buckets:     make([]QuotaBucket, 0, len(g.Buckets)),
			}
			for _, b := range g.Buckets {
				qg.Buckets = append(qg.Buckets, QuotaBucket{
					BucketID:          b.BucketID,
					DisplayName:       b.DisplayName,
					Window:            b.Window,
					RemainingFraction: b.RemainingFraction,
					RemainingPercent:  roundPercent(b.RemainingFraction),
					ResetTime:         b.ResetTime,
					Description:       b.Description,
				})
			}
			snap.Groups = append(snap.Groups, qg)
		}
	}

	if quotaErr != nil {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("retrieveUserQuota: %v", quotaErr))
	}
	if modelsErr != nil {
		snap.Warnings = append(snap.Warnings, fmt.Sprintf("fetchAvailableModels: %v", modelsErr))
	}

	if summaryErr != nil && quotaErr != nil && modelsErr != nil {
		snap.Error = "所有额度查询接口均返回错误: " + strings.Join(snap.Warnings, "; ")
		return snap
	}

	snap.Models = mergeModelQuotas(quotaRes.Buckets, modelsRes.Models)
	snap.Pools = aggregateModelPools(snap.Models)
	snap.Available = true
	return snap
}

type httpStatusError struct {
	Status int
	Body   string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body)
}

type agyUsageCLIOutput struct {
	Status  string `json:"status"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Description string `json:"description"`
			Groups      []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				Buckets     []struct {
					ID                string  `json:"id"`
					Name              string  `json:"name"`
					Description       string  `json:"description"`
					Window            string  `json:"window"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func (f *Fetcher) fetchViaCLI(ctx context.Context, agyBin string, ttlSec int) (Snapshot, error) {
	cmd := exec.CommandContext(ctx, agyBin, "usage", "--json")
	f.mu.Lock()
	if len(f.subprocEnv) > 0 {
		cmd.Env = append([]string(nil), f.subprocEnv...)
	}
	f.mu.Unlock()
	out, err := cmd.Output()
	if err != nil {
		return Snapshot{}, fmt.Errorf("agy usage --json failed: %w", err)
	}
	snap, err := ParseCLIUsageJSON(out)
	if err != nil {
		return Snapshot{}, err
	}
	snap.CacheTTLSeconds = ttlSec
	return snap, nil
}

// ParseCLIUsageJSON parses the JSON output of `agy usage --json` into a normalized Snapshot.
func ParseCLIUsageJSON(raw []byte) (Snapshot, error) {
	trimmed := bytes.TrimSpace(raw)
	if idx := bytes.IndexByte(trimmed, '{'); idx > 0 {
		trimmed = trimmed[idx:]
	}
	var parsed agyUsageCLIOutput
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return Snapshot{}, fmt.Errorf("decode agy usage JSON: %w", err)
	}
	if len(parsed.Command.Data.Groups) == 0 {
		return Snapshot{}, fmt.Errorf("agy usage returned no quota groups")
	}

	snap := emptySnapshot(0)
	snap.Available = true
	snap.Description = parsed.Command.Data.Description
	snap.Groups = make([]QuotaGroup, 0, len(parsed.Command.Data.Groups))
	for _, g := range parsed.Command.Data.Groups {
		qg := QuotaGroup{
			DisplayName: g.Name,
			Description: g.Description,
			Buckets:     make([]QuotaBucket, 0, len(g.Buckets)),
		}
		for _, b := range g.Buckets {
			qg.Buckets = append(qg.Buckets, QuotaBucket{
				BucketID:          b.ID,
				DisplayName:       b.Name,
				Window:            b.Window,
				RemainingFraction: b.RemainingFraction,
				RemainingPercent:  roundPercent(b.RemainingFraction),
				ResetTime:         normalizeResetTime(b.ResetTime),
				Description:       b.Description,
			})
		}
		snap.Groups = append(snap.Groups, qg)
	}
	return snap, nil
}

func normalizeResetTime(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil && t.Year() <= 1971 {
		return ""
	}
	return s
}

func (f *Fetcher) postJSON(ctx context.Context, accessToken, method string, payload interface{}, out interface{}) (int, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	url := fmt.Sprintf("%s/v1internal:%s", f.endpoint, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", f.userAgent)

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := extractUpstreamError(respBytes)
		return resp.StatusCode, &httpStatusError{Status: resp.StatusCode, Body: msg}
	}
	if out != nil && len(bytes.TrimSpace(respBytes)) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return resp.StatusCode, fmt.Errorf("decode %s: %w", method, err)
		}
	}
	return resp.StatusCode, nil
}

func extractUpstreamError(b []byte) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &parsed); err == nil && parsed.Error.Message != "" {
		return parsed.Error.Message
	}
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

func isUnauthorizedErr(err error) bool {
	var stErr *httpStatusError
	return errors.As(err, &stErr) && stErr.Status == http.StatusUnauthorized
}

type tierPayload struct {
	ID                      string            `json:"id"`
	Name                    string            `json:"name"`
	Description             string            `json:"description"`
	UpgradeSubscriptionURI  string            `json:"upgradeSubscriptionUri"`
	UpgradeSubscriptionText string            `json:"upgradeSubscriptionText"`
	AvailableCredits        []creditPayload   `json:"availableCredits"`
}

type creditPayload struct {
	CreditType                string `json:"creditType"`
	CreditAmount              string `json:"creditAmount"`
	MinimumCreditAmountForUse string `json:"minimumCreditAmountForUsage"`
}

type loadCodeAssistResponse struct {
	CurrentTier             *tierPayload    `json:"currentTier"`
	PaidTier                *tierPayload    `json:"paidTier"`
	CloudAICompanionProject string          `json:"cloudaicompanionProject"`
	AvailableCredits        []creditPayload `json:"availableCredits"`
}

type summaryBucketPayload struct {
	BucketID          string  `json:"bucketId"`
	DisplayName       string  `json:"displayName"`
	Window            string  `json:"window"`
	ResetTime         string  `json:"resetTime"`
	Description       string  `json:"description"`
	RemainingFraction float64 `json:"remainingFraction"`
}

type summaryGroupPayload struct {
	DisplayName string                 `json:"displayName"`
	Description string                 `json:"description"`
	Buckets     []summaryBucketPayload `json:"buckets"`
}

type retrieveQuotaSummaryResponse struct {
	Groups      []summaryGroupPayload `json:"groups"`
	Description string                `json:"description"`
}

type modelBucketPayload struct {
	ModelID           string  `json:"modelId"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime"`
	TokenType         string  `json:"tokenType"`
}

type retrieveUserQuotaResponse struct {
	Buckets []modelBucketPayload `json:"buckets"`
}

type availableModelQuotaInfo struct {
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime"`
}

type availableModelPayload struct {
	DisplayName string                   `json:"displayName"`
	Model       string                   `json:"model"`
	Recommended bool                     `json:"recommended"`
	QuotaInfo   *availableModelQuotaInfo `json:"quotaInfo"`
}

type fetchAvailableModelsResponse struct {
	Models map[string]availableModelPayload `json:"models"`
}

func selectEffectiveTier(paid, current *tierPayload) *tierPayload {
	if paid != nil && (paid.ID != "" || paid.Name != "") {
		return paid
	}
	return current
}

func collectCredits(res loadCodeAssistResponse) []CreditItem {
	var raw []creditPayload
	if res.PaidTier != nil && len(res.PaidTier.AvailableCredits) > 0 {
		raw = res.PaidTier.AvailableCredits
	} else if len(res.AvailableCredits) > 0 {
		raw = res.AvailableCredits
	} else if res.CurrentTier != nil && len(res.CurrentTier.AvailableCredits) > 0 {
		raw = res.CurrentTier.AvailableCredits
	}
	if len(raw) == 0 {
		return nil
	}
	out := make([]CreditItem, 0, len(raw))
	for _, c := range raw {
		out = append(out, CreditItem{
			CreditType:                c.CreditType,
			CreditAmount:              c.CreditAmount,
			MinimumCreditAmountForUse: c.MinimumCreditAmountForUse,
		})
	}
	return out
}

func mergeModelQuotas(buckets []modelBucketPayload, avail map[string]availableModelPayload) []ModelQuota {
	byID := map[string]*ModelQuota{}

	for _, b := range buckets {
		if b.ModelID == "" {
			continue
		}
		entry := &ModelQuota{
			ModelID:           b.ModelID,
			RemainingFraction: b.RemainingFraction,
			RemainingPercent:  roundPercent(b.RemainingFraction),
			ResetTime:         b.ResetTime,
			TokenType:         b.TokenType,
		}
		if info, ok := avail[b.ModelID]; ok {
			entry.DisplayName = info.DisplayName
			entry.Recommended = info.Recommended
			if entry.ResetTime == "" && info.QuotaInfo != nil {
				entry.ResetTime = info.QuotaInfo.ResetTime
			}
		}
		byID[b.ModelID] = entry
	}

	for id, info := range avail {
		if existing, ok := byID[id]; ok {
			if existing.DisplayName == "" {
				existing.DisplayName = info.DisplayName
			}
			if !existing.Recommended {
				existing.Recommended = info.Recommended
			}
			continue
		}
		if info.QuotaInfo == nil {
			continue
		}
		byID[id] = &ModelQuota{
			ModelID:           id,
			DisplayName:       info.DisplayName,
			RemainingFraction: info.QuotaInfo.RemainingFraction,
			RemainingPercent:  roundPercent(info.QuotaInfo.RemainingFraction),
			ResetTime:         info.QuotaInfo.ResetTime,
			Recommended:       info.Recommended,
		}
	}

	out := make([]ModelQuota, 0, len(byID))
	for _, m := range byID {
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ModelID < out[j].ModelID
	})
	return out
}

func classifyModelPool(modelID string) (name string, order int) {
	lower := strings.ToLower(modelID)
	switch {
	case strings.HasPrefix(lower, "gemini-"):
		return "Gemini 模型额度池", 1
	case strings.HasPrefix(lower, "claude-"):
		return "Claude 模型额度池", 2
	case strings.HasPrefix(lower, "tab_"):
		return "Tab / 补全预览", 3
	default:
		return "其他模型", 4
	}
}

func aggregateModelPools(models []ModelQuota) []PoolSummary {
	if len(models) == 0 {
		return []PoolSummary{}
	}
	type poolAccum struct {
		name      string
		order     int
		minFrac   float64
		resetTime string
		models    []string
	}
	acc := map[string]*poolAccum{}
	for _, m := range models {
		pname, order := classifyModelPool(m.ModelID)
		p, ok := acc[pname]
		if !ok {
			p = &poolAccum{
				name:      pname,
				order:     order,
				minFrac:   m.RemainingFraction,
				resetTime: m.ResetTime,
			}
			acc[pname] = p
		} else {
			if m.RemainingFraction < p.minFrac {
				p.minFrac = m.RemainingFraction
			}
			if m.ResetTime != "" && (p.resetTime == "" || m.ResetTime < p.resetTime) {
				p.resetTime = m.ResetTime
			}
		}
		p.models = append(p.models, m.ModelID)
	}

	list := make([]*poolAccum, 0, len(acc))
	for _, p := range acc {
		sort.Strings(p.models)
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].order != list[j].order {
			return list[i].order < list[j].order
		}
		return list[i].name < list[j].name
	})

	out := make([]PoolSummary, 0, len(list))
	for _, p := range list {
		out = append(out, PoolSummary{
			PoolName:          p.name,
			RemainingFraction: p.minFrac,
			RemainingPercent:  roundPercent(p.minFrac),
			ResetTime:         p.resetTime,
			Models:            p.models,
		})
	}
	return out
}

func roundPercent(frac float64) float64 {
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	return math.Round(frac*1000) / 10
}

func cloneSnapshot(src Snapshot) Snapshot {
	out := src
	out.Credits = append([]CreditItem{}, src.Credits...)
	out.Warnings = append([]string{}, src.Warnings...)
	out.Models = append([]ModelQuota{}, src.Models...)

	out.Groups = make([]QuotaGroup, len(src.Groups))
	for i, g := range src.Groups {
		gCopy := g
		gCopy.Buckets = append([]QuotaBucket{}, g.Buckets...)
		out.Groups[i] = gCopy
	}

	out.Pools = make([]PoolSummary, len(src.Pools))
	for i, p := range src.Pools {
		pCopy := p
		pCopy.Models = append([]string{}, p.Models...)
		out.Pools[i] = pCopy
	}
	return out
}
