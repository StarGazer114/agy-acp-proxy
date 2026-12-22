package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"agy_acp/internal/accounts"
	"agy_acp/internal/acp"
	"agy_acp/internal/bridge"
	"agy_acp/internal/config"
	"agy_acp/internal/openai"
	"agy_acp/internal/quota"
	"agy_acp/internal/session"
	"agy_acp/internal/webui"
)

// Server exposes OpenAI-compatible HTTP endpoints, telemetry APIs, and an embedded WebUI
// backed by a local `agy acp` process.
type Server struct {
	cfgMu        sync.RWMutex
	cfg          config.Config
	agyBin       string
	acpClient    *acp.Client
	sessionMgr   *session.Manager
	accountMgr   *accounts.Manager
	quotaFetcher *quota.Fetcher
	multiQuota   *quota.MultiFetcher
	failover     *failoverTracker
	liveTracker  *liveSessionTracker
	startedAt    time.Time
	uiHandler    http.Handler
	mux          *http.ServeMux
}

// New constructs a configured HTTP Server ready to bind and serve.
func New(cfg config.Config, agyBin string, acpClient *acp.Client, sessionMgr *session.Manager) *Server {
	cfg.Normalize()
	s := &Server{
		cfg:         cfg,
		agyBin:      agyBin,
		acpClient:   acpClient,
		sessionMgr:  sessionMgr,
		failover:    newFailoverTracker(),
		liveTracker: newLiveSessionTracker(),
		startedAt:   time.Now().UTC(),
		mux:         http.NewServeMux(),
	}
	s.quotaFetcher = quota.NewFetcher(quota.DefaultEndpoint, quota.DefaultTokenPath(), func(ctx context.Context) error {
		_, err := s.acpClient.ListModels(ctx)
		return err
	})
	if strings.TrimSpace(agyBin) != "" {
		s.quotaFetcher.SetAgyBinary(agyBin)
	}
	if cfg.WebUIEnabled {
		s.uiHandler = webui.NewHandler(cfg.WebUIBasePath)
	}
	s.routes()
	return s
}

// SetQuotaFetcher overrides the quota fetcher implementation (primarily for tests).
func (s *Server) SetQuotaFetcher(f *quota.Fetcher) {
	s.quotaFetcher = f
}

func (s *Server) getConfig() config.Config {
	s.cfgMu.RLock()
	cfg := s.cfg
	if cfg.ModelAliases != nil {
		aliasesCopy := make(map[string]string, len(cfg.ModelAliases))
		for k, v := range cfg.ModelAliases {
			aliasesCopy[k] = v
		}
		cfg.ModelAliases = aliasesCopy
	}
	if cfg.AgyExtraArgs != nil {
		argsCopy := make([]string, len(cfg.AgyExtraArgs))
		copy(argsCopy, cfg.AgyExtraArgs)
		cfg.AgyExtraArgs = argsCopy
	}
	s.cfgMu.RUnlock()
	return cfg
}

func (s *Server) routes() {
	s.mux.HandleFunc("/healthz", s.handleHealthz)
	s.mux.HandleFunc("/v1/models", s.handleModels)
	s.mux.HandleFunc("/models", s.handleModels)
	s.mux.HandleFunc("/v1/chat/completions", s.handleChatCompletions)
	s.mux.HandleFunc("/chat/completions", s.handleChatCompletions)
	s.mux.HandleFunc("/v1/sessions", s.handleSessions)
	s.mux.HandleFunc("/sessions", s.handleSessions)

	s.mux.HandleFunc("/api/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("/api/auth/logout", s.handleAuthLogout)
	s.mux.HandleFunc("/api/auth/api-key", s.handleAuthAPIKey)
	s.mux.HandleFunc("/api/dashboard", s.handleDashboard)
	s.mux.HandleFunc("/api/live-sessions", s.handleLiveSessions)
	s.mux.HandleFunc("/api/quota", s.handleQuota)
	s.mux.HandleFunc("/api/account/reload", s.handleAccountReload)
	s.mux.HandleFunc("/api/accounts", s.handleAccountsList)
	s.mux.HandleFunc("/api/accounts/login/start", s.handleAccountLoginStart)
	s.mux.HandleFunc("/api/accounts/login/complete", s.handleAccountLoginComplete)
	s.mux.HandleFunc("/api/accounts/login/cancel", s.handleAccountLoginCancel)
	s.mux.HandleFunc("/api/accounts/switch", s.handleAccountSwitch)
	s.mux.HandleFunc("/api/accounts/update", s.handleAccountUpdate)
	s.mux.HandleFunc("/api/accounts/remove", s.handleAccountRemove)
	s.mux.HandleFunc("/api/sessions/close", s.handleSessionClose)
	s.mux.HandleFunc("/api/stats/reset", s.handleStatsReset)
	s.mux.HandleFunc("/api/config", s.handleConfig)

	if s.cfg.WebUIEnabled && s.uiHandler != nil {
		s.mux.HandleFunc(s.cfg.WebUIBasePath+"/login", s.handleUILogin)
		s.mux.Handle(s.cfg.WebUIBasePath, s.uiHandler)
		s.mux.Handle(s.cfg.WebUIBasePath+"/", s.uiHandler)
	}
	s.mux.HandleFunc("/", s.handleRoot)
}

const authCookieName = "agy_acp_auth"

// Handler returns the root HTTP handler wrapped with CORS, panic recovery, and optional Bearer/Cookie auth.
func (s *Server) Handler() http.Handler {
	return s.withMiddleware(s.mux)
}

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[http] panic recovered on %s %s: %v", r.Method, r.URL.Path, rec)
				writeOpenAIError(w, http.StatusInternalServerError, "internal server error", "server_error", "internal_error")
			}
		}()

		cfg := s.getConfig()
		w.Header().Set("Access-Control-Allow-Origin", cfg.CORSAllowOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-API-Key, X-Session-Id, X-AGY-Mode, X-AGY-Cwd, X-AGY-Thinking-Format")
		w.Header().Set("Access-Control-Expose-Headers", "X-AGY-Session-Id, X-AGY-Cache-Status, X-AGY-Cached-Messages, X-AGY-Mode, X-AGY-Prompt-Chunks, X-AGY-Routed-Model, X-AGY-Reasoning-Effort, X-AGY-Account-Id, X-AGY-Failover-Count")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		if cfg.APIKey != "" && !isAlwaysPublicAuthEndpoint(r.URL.Path, cfg) {
			if !checkRequestAuth(r, cfg.APIKey) {
				if handleUnauthorizedRequest(w, r, cfg) {
					return
				}
			}
		}

		next.ServeHTTP(w, r)
	})
}

func isAlwaysPublicAuthEndpoint(path string, cfg config.Config) bool {
	if path == "/api/auth/login" || path == "/api/auth/logout" {
		return true
	}
	if cfg.WebUIEnabled && path == cfg.WebUIBasePath+"/login" {
		return true
	}
	return false
}

func handleUnauthorizedRequest(w http.ResponseWriter, r *http.Request, cfg config.Config) bool {
	path := r.URL.Path
	if path == "/healthz" {
		if r.Method != http.MethodGet {
			writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
			return true
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"status":        "ok",
			"auth_required": true,
		})
		return true
	}

	if cfg.WebUIEnabled && r.Method == http.MethodGet && isWebUIEntryPath(path, cfg.WebUIBasePath) {
		queryKey := strings.TrimSpace(r.URL.Query().Get("api_key"))
		if queryKey == "" {
			queryKey = strings.TrimSpace(r.URL.Query().Get("key"))
		}
		if queryKey != "" && constantTimeMatch(queryKey, cfg.APIKey) {
			setAuthCookie(w, r, cfg.APIKey)
			http.Redirect(w, r, cfg.WebUIBasePath+"/", http.StatusFound)
			return true
		}
	}

	if cfg.WebUIEnabled && !cfg.WebUIRequireAPIKey {
		if path == "/" || path == cfg.WebUIBasePath || strings.HasPrefix(path, cfg.WebUIBasePath+"/") {
			return false
		}
	}

	if cfg.WebUIEnabled && cfg.WebUIRequireAPIKey && r.Method == http.MethodGet && isWebUIEntryPath(path, cfg.WebUIBasePath) {
		http.Redirect(w, r, cfg.WebUIBasePath+"/login", http.StatusFound)
		return true
	}

	writeOpenAIError(w, http.StatusUnauthorized, "invalid or missing API key", "authentication_error", "invalid_api_key")
	return true
}

func isWebUIEntryPath(path, basePath string) bool {
	return path == "/" || path == basePath || path == basePath+"/" || path == basePath+"/index.html"
}

func computeAuthCookieValue(apiKey string) string {
	mac := hmac.New(sha256.New, []byte(apiKey))
	mac.Write([]byte("agy-acp-webui-session-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func constantTimeMatch(candidate, expected string) bool {
	if expected == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

func checkRequestAuth(r *http.Request, expected string) bool {
	if expected == "" {
		return true
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(auth, "Bearer ") {
		tok := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if constantTimeMatch(tok, expected) {
			return true
		}
	}
	if xKey := strings.TrimSpace(r.Header.Get("X-API-Key")); xKey != "" {
		if constantTimeMatch(xKey, expected) {
			return true
		}
	}
	if cookie, err := r.Cookie(authCookieName); err == nil && cookie.Value != "" {
		if constantTimeMatch(cookie.Value, computeAuthCookieValue(expected)) {
			return true
		}
	}
	return false
}

func isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func setAuthCookie(w http.ResponseWriter, r *http.Request, apiKey string) {
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    computeAuthCookieValue(apiKey),
		Path:     "/",
		MaxAge:   30 * 86400,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPSRequest(r),
	})
}

func clearAuthCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) handleUILogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	cfg := s.getConfig()
	if cfg.APIKey == "" || !cfg.WebUIRequireAPIKey || checkRequestAuth(r, cfg.APIKey) {
		http.Redirect(w, r, cfg.WebUIBasePath+"/", http.StatusFound)
		return
	}
	webui.ServeLoginPage(w)
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	var body struct {
		APIKey string `json:"api_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON body: %v", err), "invalid_request_error", "invalid_json")
		return
	}
	cfg := s.getConfig()
	if cfg.APIKey != "" {
		if !constantTimeMatch(strings.TrimSpace(body.APIKey), cfg.APIKey) {
			writeOpenAIError(w, http.StatusUnauthorized, "invalid API key", "authentication_error", "invalid_api_key")
			return
		}
		setAuthCookie(w, r, cfg.APIKey)
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	clearAuthCookie(w)
	writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true})
}

func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request) {
	cfg := s.getConfig()
	if r.URL.Path == "/" {
		if cfg.WebUIEnabled {
			http.Redirect(w, r, cfg.WebUIBasePath+"/", http.StatusFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"service": "agy-acp-proxy",
			"status":  "ok",
		})
		return
	}
	writeOpenAIError(w, http.StatusNotFound, fmt.Sprintf("unknown endpoint %s", r.URL.Path), "invalid_request_error", "not_found")
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	cfg := s.getConfig()
	connected, info, catalog := s.acpClient.Status()
	activeAcctID, activeAcctEmail, isolatedDir, acctsCount, isolated := s.activeAccountSummary()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":                "ok",
		"agy_bin":               s.agyBin,
		"acp_connected":         connected,
		"agent":                 info,
		"tier":                  catalog.Tier,
		"isolated":              isolated,
		"isolated_data_dir":     isolatedDir,
		"active_account_id":     activeAcctID,
		"active_account_email":  activeAcctEmail,
		"accounts_count":        acctsCount,
		"default_mode":          cfg.DefaultMode,
		"minimal_system_prompt": cfg.MinimalSystemPrompt,
		"thinking_format":       cfg.ThinkingFormat,
		"webui_enabled":         cfg.WebUIEnabled,
		"webui_base_path":       cfg.WebUIBasePath,
		"config_path":           cfg.ConfigFilePath,
		"uptime_seconds":        int64(time.Since(s.startedAt).Seconds()),
		"stats":                 s.sessionMgr.Stats(),
	})
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	cfg := s.getConfig()
	connected, info, catalog := s.acpClient.Status()
	activeAcctID, activeAcctEmail, isolatedDir, acctsCount, isolated := s.activeAccountSummary()
	var modelWarning string
	if isolated && acctsCount == 0 {
		modelWarning = "尚未登录任何 AGY 账号，请前往「账号」页登录 Google 账号"
	} else if len(catalog.AvailableModels) == 0 {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		freshCatalog, err := s.acpClient.ListModels(ctx)
		cancel()
		if err != nil {
			if acp.IsAuthRequiredError(err) {
				modelWarning = "当前账号认证已失效，请在「账号」页重新登录"
			} else {
				modelWarning = err.Error()
			}
		} else {
			catalog = freshCatalog
			connected, info, _ = s.acpClient.Status()
		}
	}

	availableModels := catalog.AvailableModels
	if availableModels == nil {
		availableModels = []acp.ModelInfo{}
	}
	baseModels := catalog.BaseModelList
	if baseModels == nil {
		baseModels = []acp.ConfigOptionEntry{}
	}
	exposedModels := catalog.ExposedModels
	if exposedModels == nil {
		exposedModels = []acp.BaseModelSpec{}
	}
	thoughtLevels := catalog.ThoughtLevelList
	if thoughtLevels == nil {
		thoughtLevels = []acp.ConfigOptionEntry{}
	}
	defaultModel := cfg.DefaultModel
	if defaultModel == "" {
		defaultModel = catalog.DefaultBaseModelID
	}
	if defaultModel == "" {
		defaultModel = catalog.DefaultModelID
	}

	var (
		fromTime time.Time
		toTime   time.Time
		filtered bool
	)
	if rawFrom := strings.TrimSpace(r.URL.Query().Get("from")); rawFrom != "" {
		parsed, err := time.Parse(time.RFC3339Nano, rawFrom)
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid from timestamp %q (expected RFC3339)", rawFrom), "invalid_request_error", "invalid_time_range")
			return
		}
		fromTime = parsed
		filtered = true
	}
	if rawTo := strings.TrimSpace(r.URL.Query().Get("to")); rawTo != "" {
		parsed, err := time.Parse(time.RFC3339Nano, rawTo)
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid to timestamp %q (expected RFC3339)", rawTo), "invalid_request_error", "invalid_time_range")
			return
		}
		toTime = parsed
		filtered = true
	}

	var (
		dashStats      session.ManagerStats
		dashModelStats []session.ModelUsageStats
		dashRecent     []session.TurnLogEntry
	)
	if filtered {
		dashStats, dashModelStats, dashRecent = s.sessionMgr.RangeSummary(fromTime, toTime)
	} else {
		dashStats = s.sessionMgr.Stats()
		dashModelStats = s.sessionMgr.ModelStats()
		dashRecent = s.sessionMgr.RecentTurns()
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"health": map[string]interface{}{
			"status":                "ok",
			"agy_bin":               s.agyBin,
			"acp_connected":         connected,
			"agent":                 info,
			"tier":                  catalog.Tier,
			"isolated":              isolated,
			"isolated_data_dir":     isolatedDir,
			"active_account_id":     activeAcctID,
			"active_account_email":  activeAcctEmail,
			"accounts_count":        acctsCount,
			"auto_failover":         cfg.AutoFailover,
			"default_mode":          cfg.DefaultMode,
			"minimal_system_prompt": cfg.MinimalSystemPrompt,
			"thinking_format":       cfg.ThinkingFormat,
			"config_path":           cfg.ConfigFilePath,
			"uptime_seconds":        int64(time.Since(s.startedAt).Seconds()),
			"started_at":            s.startedAt,
		},
		"stats":           dashStats,
		"model_stats":     dashModelStats,
		"sessions":        s.sessionMgr.ListSessions(),
		"live_sessions":   s.liveTracker.ListVisible(),
		"recent_requests": dashRecent,
		"models": map[string]interface{}{
			"default_model":    defaultModel,
			"exposed_models":   exposedModels,
			"available_models": availableModels,
			"base_models":      baseModels,
			"thought_levels":   thoughtLevels,
			"aliases":          cfg.ModelAliases,
			"warning":          modelWarning,
		},
	})
}

func (s *Server) handleQuota(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	cfg := s.getConfig()
	force := parseBoolParam(r.URL.Query().Get("refresh"))

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	snap := s.fetchActiveAccountQuota(ctx, time.Duration(cfg.QuotaCacheTTLSeconds)*time.Second, force)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleAccountReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}

	var body struct {
		Force bool `json:"force"`
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("read request body: %v", err), "invalid_request_error", "invalid_request")
		return
	}
	if strings.TrimSpace(string(raw)) != "" {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON body: %v", err), "invalid_request_error", "invalid_json")
			return
		}
	}

	if inFlight := s.sessionMgr.InFlightCount(); inFlight > 0 && !body.Force {
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error": map[string]interface{}{
				"message": fmt.Sprintf("当前有 %d 个会话正在生成中，强制重载将中断进行中的请求", inFlight),
				"type":    "conflict_error",
				"code":    "sessions_in_flight",
			},
			"in_flight": inFlight,
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	resetSessions := s.sessionMgr.MarkAllClosedInACP()
	if s.accountMgr != nil {
		activeAcct, activeHome, activeEnv := s.accountMgr.ActiveEnv()
		if activeAcct != nil {
			s.failover.ClearAccount(activeAcct.ID)
		}
		if err := s.acpClient.SwitchHome(ctx, activeHome, activeEnv); err != nil {
			writeOpenAIError(w, http.StatusBadGateway, fmt.Sprintf("重载 ACP 进程失败: %v", err), "upstream_error", "acp_reload_failed")
			return
		}
	} else if err := s.acpClient.Reload(ctx); err != nil {
		writeOpenAIError(w, http.StatusBadGateway, fmt.Sprintf("重载 ACP 进程失败: %v", err), "upstream_error", "acp_reload_failed")
		return
	}

	var modelWarning string
	modelsCount := 0
	if s.accountMgr == nil || s.accountMgr.HasAccounts() {
		if cat, err := s.acpClient.ListModels(ctx); err != nil {
			modelWarning = err.Error()
		} else {
			modelsCount = len(cat.AvailableModels)
		}
	} else {
		modelWarning = "尚未登录任何 AGY 账号"
	}

	cfg := s.getConfig()
	connected, info, cat := s.acpClient.Status()

	var snap *quota.Snapshot
	var accountEmail string
	if s.accountMgr != nil {
		if s.multiQuota != nil {
			s.multiQuota.InvalidateAll()
		}
		qCtx, qCancel := context.WithTimeout(ctx, 15*time.Second)
		fetched := s.fetchActiveAccountQuota(qCtx, time.Duration(cfg.QuotaCacheTTLSeconds)*time.Second, true)
		qCancel()
		accountEmail = fetched.Account.Email
		snap = &fetched
	} else if s.quotaFetcher != nil {
		s.quotaFetcher.InvalidateCache()
		qCtx, qCancel := context.WithTimeout(ctx, 15*time.Second)
		fetched := s.quotaFetcher.Fetch(qCtx, time.Duration(cfg.QuotaCacheTTLSeconds)*time.Second, true)
		qCancel()
		if fetched.Account.TierName == "" && cat.Tier != nil {
			fetched.Account.TierID = cat.Tier.ID
			fetched.Account.TierName = cat.Tier.Name
		}
		accountEmail = fetched.Account.Email
		snap = &fetched
	}

	log.Printf("[account] reloaded ACP subprocess (email=%s models=%d reset_open_sessions=%d)", accountEmail, modelsCount, resetSessions)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":                  true,
		"acp_connected":       connected,
		"agent":               info,
		"tier":                cat.Tier,
		"account_email":       accountEmail,
		"models_count":        modelsCount,
		"model_warning":       modelWarning,
		"reset_open_sessions": resetSessions,
		"quota":               snap,
	})
}

func (s *Server) handleSessionClose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	var body struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.SessionID) == "" {
		writeOpenAIError(w, http.StatusBadRequest, "session_id is required", "invalid_request_error", "missing_session_id")
		return
	}
	sid := strings.TrimSpace(body.SessionID)
	if !s.sessionMgr.CloseOpenSession(r.Context(), sid) {
		writeOpenAIError(w, http.StatusConflict, fmt.Sprintf("session %q not found or currently busy", sid), "invalid_request_error", "session_busy_or_missing")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"closed": sid,
	})
}

func (s *Server) handleStatsReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	s.sessionMgr.ResetStats()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"reset": true,
	})
}

func redactConfigForWebUI(cfg config.Config) config.Config {
	cfg.APIKey = ""
	return cfg
}

func (s *Server) handleAuthAPIKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	var body struct {
		OldAPIKey     string `json:"old_api_key"`
		NewAPIKey     string `json:"new_api_key"`
		ConfirmAPIKey string `json:"confirm_api_key,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON body: %v", err), "invalid_request_error", "invalid_json")
		return
	}

	oldKey := strings.TrimSpace(body.OldAPIKey)
	newKey := strings.TrimSpace(body.NewAPIKey)
	confirmKey := strings.TrimSpace(body.ConfirmAPIKey)

	if newKey == "" {
		writeOpenAIError(w, http.StatusBadRequest, "新 API Key 不能为空", "invalid_request_error", "missing_new_api_key")
		return
	}
	if confirmKey != "" && confirmKey != newKey {
		writeOpenAIError(w, http.StatusBadRequest, "两次输入的新 API Key 不一致", "invalid_request_error", "api_key_mismatch")
		return
	}

	cur := s.getConfig()
	if cur.APIKey != "" {
		if oldKey == "" {
			writeOpenAIError(w, http.StatusBadRequest, "请输入旧 API Key", "invalid_request_error", "missing_old_api_key")
			return
		}
		if !constantTimeMatch(oldKey, cur.APIKey) {
			writeOpenAIError(w, http.StatusBadRequest, "旧 API Key 不正确", "invalid_request_error", "invalid_old_api_key")
			return
		}
		if constantTimeMatch(newKey, cur.APIKey) {
			writeOpenAIError(w, http.StatusBadRequest, "新 API Key 不能与旧 API Key 相同", "invalid_request_error", "same_api_key")
			return
		}
	}

	updated := cur
	updated.APIKey = newKey
	updated.Normalize()
	if err := updated.Validate(); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_config")
		return
	}
	if err := config.Save(updated.ConfigFilePath, updated); err != nil {
		writeOpenAIError(w, http.StatusInternalServerError, fmt.Sprintf("failed to save config: %v", err), "server_error", "save_config_failed")
		return
	}

	s.cfgMu.Lock()
	s.cfg = updated
	s.cfgMu.Unlock()

	setAuthCookie(w, r, updated.APIKey)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"updated":            true,
		"api_key_configured": updated.APIKey != "",
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.getConfig()
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"config_path":        cfg.ConfigFilePath,
			"api_key_configured": cfg.APIKey != "",
			"config":             redactConfigForWebUI(cfg),
		})

	case http.MethodPut:
		cur := s.getConfig()
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("read config JSON: %v", err), "invalid_request_error", "invalid_json")
			return
		}
		var rawFields map[string]json.RawMessage
		if err := json.Unmarshal(bodyBytes, &rawFields); err != nil {
			writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid config JSON: %v", err), "invalid_request_error", "invalid_json")
			return
		}
		updated := cur
		// Go's json.Unmarshal merges into an existing non-nil map instead of replacing it.
		// Reset ModelAliases whenever the payload explicitly includes `model_aliases` so deletions persist.
		if _, hasAliases := rawFields["model_aliases"]; hasAliases {
			updated.ModelAliases = map[string]string{}
		}
		if err := json.Unmarshal(bodyBytes, &updated); err != nil {
			writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid config JSON: %v", err), "invalid_request_error", "invalid_json")
			return
		}
		// Never allow PUT /api/config to overwrite or clear api_key; use POST /api/auth/api-key instead.
		updated.APIKey = cur.APIKey
		updated.ConfigFilePath = cur.ConfigFilePath
		updated.Normalize()
		if err := updated.Validate(); err != nil {
			writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_config")
			return
		}
		if err := config.Save(updated.ConfigFilePath, updated); err != nil {
			writeOpenAIError(w, http.StatusInternalServerError, fmt.Sprintf("failed to save config: %v", err), "server_error", "save_config_failed")
			return
		}

		s.cfgMu.Lock()
		s.cfg = updated
		s.cfgMu.Unlock()

		s.sessionMgr.UpdateRuntimeConfig(
			updated.MaxOpenSessions,
			time.Duration(updated.IdleCloseTTLSeconds)*time.Second,
			time.Duration(updated.SessionPersistTTLSeconds)*time.Second,
			updated.RecentRequestsLimit,
			updated.Debug,
		)
		s.sessionMgr.SetForkCheckpoints(updated.ForkCheckpoints)
		s.sessionMgr.SetCheckpointDepth(updated.CheckpointDepth)
		s.sessionMgr.SetRPCacheOptions(session.RPCacheOptions{
			WarmRegen:          updated.RPWarmRegen,
			TailEditContinuity: updated.RPTailEditContinuity,
			SystemDriftDelta:   updated.RPSystemDriftDelta,
		})

		restartRequired := updated.ListenAddr != cur.ListenAddr ||
			updated.AgyBin != cur.AgyBin ||
			updated.IsolatedDataDir != cur.IsolatedDataDir ||
			!equalStringSlices(updated.AgyExtraArgs, cur.AgyExtraArgs) ||
			updated.MinimalSystemPrompt != cur.MinimalSystemPrompt ||
			updated.GatewayWorkspaceDir != cur.GatewayWorkspaceDir ||
			updated.WebUIEnabled != cur.WebUIEnabled ||
			updated.WebUIBasePath != cur.WebUIBasePath ||
			updated.SessionStorePath != cur.SessionStorePath

		writeJSON(w, http.StatusOK, map[string]interface{}{
			"saved":              true,
			"config_path":        updated.ConfigFilePath,
			"api_key_configured": updated.APIKey != "",
			"restart_required":   restartRequired,
			"config":             redactConfigForWebUI(updated),
		})

	default:
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
	}
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	if !s.requireActiveAccount(w) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	catalog, err := s.acpClient.ListModels(ctx)
	if err != nil {
		if acp.IsAuthRequiredError(err) {
			writeOpenAIError(w, http.StatusServiceUnavailable, "isolated agy account authentication required; sign in via WebUI", "authentication_error", "account_not_logged_in")
			return
		}
		writeOpenAIError(w, http.StatusBadGateway, fmt.Sprintf("failed to query local agy models: %v", err), "api_error", "upstream_error")
		return
	}

	cfg := s.getConfig()
	now := time.Now().Unix()
	seen := map[string]bool{}
	var models []openai.ModelObject

	addModel := func(id, owner string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		models = append(models, openai.ModelObject{
			ID:      id,
			Object:  "model",
			Created: now,
			OwnedBy: owner,
		})
	}

	for _, m := range catalog.ExposedModels {
		addModel(m.ID, "antigravity")
	}

	var aliasNames []string
	for alias := range cfg.ModelAliases {
		aliasNames = append(aliasNames, alias)
	}
	sort.Strings(aliasNames)
	for _, alias := range aliasNames {
		addModel(alias, "antigravity-alias")
	}

	writeJSON(w, http.StatusOK, openai.ModelList{
		Object: "list",
		Data:   models,
	})
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"stats":    s.sessionMgr.Stats(),
			"sessions": s.sessionMgr.ListSessions(),
		})
	case http.MethodDelete:
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id != "" {
			if !s.sessionMgr.DeleteSession(r.Context(), id) {
				writeOpenAIError(w, http.StatusNotFound, fmt.Sprintf("session %q not found", id), "invalid_request_error", "session_not_found")
				return
			}
			writeJSON(w, http.StatusOK, map[string]interface{}{"deleted": id})
			return
		}
		cleared := s.sessionMgr.ClearAll(r.Context())
		writeJSON(w, http.StatusOK, map[string]interface{}{"cleared": cleared})
	default:
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
	}
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	if !s.requireActiveAccount(w) {
		return
	}

	start := time.Now()
	cfg := s.getConfig()

	var req openai.ChatCompletionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON body: %v", err), "invalid_request_error", "invalid_json")
		return
	}
	if len(req.Messages) == 0 {
		writeOpenAIError(w, http.StatusBadRequest, "messages must not be empty", "invalid_request_error", "missing_messages")
		return
	}

	thinkingFormat := resolveThinkingFormat(cfg, r)
	if !config.IsValidThinkingFormat(thinkingFormat) {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid thinking format %q", thinkingFormat), "invalid_request_error", "invalid_thinking_format")
		return
	}

	reqTimeout := time.Duration(cfg.RequestTimeoutSeconds) * time.Second
	ctx, cancel := context.WithTimeout(r.Context(), reqTimeout)
	defer cancel()

	catalog, err := s.acpClient.ListModels(ctx)
	if err != nil {
		if acp.IsAuthRequiredError(err) {
			writeOpenAIError(w, http.StatusServiceUnavailable, "isolated agy account authentication required; sign in via WebUI", "authentication_error", "account_not_logged_in")
			return
		}
		writeOpenAIError(w, http.StatusBadGateway, fmt.Sprintf("failed to query local agy models: %v", err), "api_error", "upstream_error")
		return
	}

	routed, routeErr := resolveModelRoute(cfg, r, &req, catalog)
	if routeErr != nil {
		writeOpenAIError(w, routeErr.Status, routeErr.Message, "invalid_request_error", routeErr.Code)
		return
	}
	mode := routed.Mode

	cwd, err := cfg.ResolveWorkspace(mode, r.Header.Get("X-AGY-Cwd"))
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_workspace")
		return
	}

	fp, err := session.SplitAndFingerprintWithOptions(mode, cwd, &req, cfg.MinimalSystemPrompt)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "invalid_messages")
		return
	}

	explicitKey := resolveExplicitSessionKey(r, &req)
	triedAccounts := map[string]bool{}
	failoverCount := 0

	turn, err := s.acquireTurnWithFailover(ctx, fp, explicitKey, routed, triedAccounts, &failoverCount)
	if err != nil {
		if acp.IsQuotaExhaustedError(err) {
			writeOpenAIError(w, http.StatusTooManyRequests, fmt.Sprintf("quota exhausted: %v", err), "rate_limit_error", "quota_exhausted")
			return
		}
		writeOpenAIError(w, http.StatusBadGateway, fmt.Sprintf("failed to route agy session: %v", err), "api_error", "acp_route_error")
		return
	}

	blocks, err := bridge.FormatMessagesToPromptBlocks(turn.DeltaMessages, turn.IsFullReplay)
	if err != nil {
		s.sessionMgr.AbortTurn(turn, false)
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("failed to encode messages: %v", err), "invalid_request_error", "invalid_content")
		return
	}

	promptChunks := bridge.ChunkPromptBlocks(blocks, cfg.PromptChunkMaxBytes)

	responseModel := strings.TrimSpace(req.Model)
	if responseModel == "" {
		responseModel = routed.BaseModelID
	}
	if responseModel == "" {
		responseModel = turn.ModelID
	}

	if req.Stream {
		setChatResponseHeaders(w, turn, mode, routed, len(promptChunks), failoverCount)
		s.executeStreaming(ctx, w, cfg, &req, fp, explicitKey, routed, turn, promptChunks, responseModel, thinkingFormat, triedAccounts, start)
		return
	}
	s.executeNonStreaming(ctx, w, cfg, &req, fp, explicitKey, routed, mode, turn, promptChunks, responseModel, thinkingFormat, triedAccounts, failoverCount, start)
}

func (s *Server) currentActiveAccountID() string {
	if s.accountMgr == nil {
		return ""
	}
	acct, _, _ := s.accountMgr.ActiveEnv()
	if acct == nil {
		return ""
	}
	return acct.ID
}

func setChatResponseHeaders(w http.ResponseWriter, turn *session.RoutedTurn, mode string, routed routedModelTarget, promptChunksCount, failoverCount int) {
	w.Header().Set("X-AGY-Session-Id", turn.Record.SessionID)
	w.Header().Set("X-AGY-Cache-Status", turn.CacheStatus)
	w.Header().Set("X-AGY-Cached-Messages", fmt.Sprintf("%d/%d", turn.MatchedCount, turn.TotalCount))
	w.Header().Set("X-AGY-Mode", mode)
	w.Header().Set("X-AGY-Prompt-Chunks", fmt.Sprintf("%d", promptChunksCount))
	w.Header().Set("X-AGY-Routed-Model", routed.UpstreamModelID)
	if routed.ResolvedEffort != "" {
		w.Header().Set("X-AGY-Reasoning-Effort", routed.ResolvedEffort)
	}
	if turn.Record.AccountID != "" {
		w.Header().Set("X-AGY-Account-Id", turn.Record.AccountID)
	}
	if failoverCount > 0 {
		w.Header().Set("X-AGY-Failover-Count", fmt.Sprintf("%d", failoverCount))
	}
}

func (s *Server) acquireTurnWithFailover(
	ctx context.Context,
	fp *session.RequestFingerprint,
	explicitKey string,
	routed routedModelTarget,
	triedAccounts map[string]bool,
	failoverCount *int,
) (*session.RoutedTurn, error) {
	for {
		// Pass empty reasoningEffort downstream because routed.UpstreamModelID already encodes
		// the exact upstream thinking-level variant (or direct non-thinking model).
		turn, err := s.sessionMgr.AcquireAndRoute(ctx, fp, explicitKey, routed.UpstreamModelID, "")
		if err == nil {
			return turn, nil
		}
		if !acp.IsQuotaExhaustedError(err) {
			return nil, err
		}
		outcome, foErr := s.tryAutoFailover(ctx, s.currentActiveAccountID(), routed.BaseModelID, err, triedAccounts)
		if foErr != nil {
			log.Printf("[failover] route retry failover error: %v", foErr)
			return nil, err
		}
		if outcome == nil {
			return nil, err
		}
		if failoverCount != nil {
			*failoverCount = *failoverCount + 1
		}
	}
}

func (s *Server) ingestPrefixChunks(ctx context.Context, sessionID string, prefixChunks [][]acp.PromptBlock) error {
	total := len(prefixChunks) + 1
	for i, chunk := range prefixChunks {
		if _, err := s.acpClient.PromptStream(ctx, sessionID, chunk, nil); err != nil {
			return fmt.Errorf("ingest chunk %d/%d: %w", i+1, total, err)
		}
	}
	return nil
}

func (s *Server) executeStreaming(
	ctx context.Context,
	w http.ResponseWriter,
	cfg config.Config,
	req *openai.ChatCompletionRequest,
	fp *session.RequestFingerprint,
	explicitKey string,
	routed routedModelTarget,
	turn *session.RoutedTurn,
	promptChunks [][]acp.PromptBlock,
	responseModel string,
	thinkingFormat string,
	triedAccounts map[string]bool,
	start time.Time,
) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.sessionMgr.AbortTurn(turn, false)
		writeOpenAIError(w, http.StatusInternalServerError, "streaming unsupported by response writer", "server_error", "stream_unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	completionID := newCompletionID()
	created := time.Now().Unix()

	var (
		sseMu     sync.Mutex
		sseClosed bool
		lastWrite = time.Now()
	)

	writeSSE := func(frame string) {
		sseMu.Lock()
		if !sseClosed {
			_, _ = fmt.Fprint(w, frame)
			flusher.Flush()
			lastWrite = time.Now()
		}
		sseMu.Unlock()
	}

	var (
		hbStopOnce sync.Once
		hbStopCh   = make(chan struct{})
		hbDoneCh   = make(chan struct{})
	)
	hbInterval := time.Duration(cfg.SSEHeartbeatSeconds) * time.Second
	if hbInterval > 0 {
		go func() {
			defer close(hbDoneCh)
			tickEvery := 250 * time.Millisecond
			if hbInterval < tickEvery {
				tickEvery = hbInterval
			}
			ticker := time.NewTicker(tickEvery)
			defer ticker.Stop()
			for {
				select {
				case <-hbStopCh:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					sseMu.Lock()
					shouldPing := !sseClosed && time.Since(lastWrite) >= hbInterval
					if shouldPing {
						_, _ = fmt.Fprint(w, ": keepalive\n\n")
						flusher.Flush()
						lastWrite = time.Now()
					}
					sseMu.Unlock()
				}
			}
		}()
	} else {
		close(hbDoneCh)
	}

	stopHeartbeat := func() {
		hbStopOnce.Do(func() {
			sseMu.Lock()
			sseClosed = true
			sseMu.Unlock()
			close(hbStopCh)
			<-hbDoneCh
		})
	}
	defer stopHeartbeat()

	emitChunk := func(choices []openai.ChunkChoice, usage *openai.Usage) {
		chunk := openai.ChatCompletionChunk{
			ID:      completionID,
			Object:  "chat.completion.chunk",
			Created: created,
			Model:   responseModel,
			Choices: choices,
			Usage:   usage,
		}
		b, _ := json.Marshal(chunk)
		writeSSE(fmt.Sprintf("data: %s\n\n", b))
	}

	emitDelta := func(delta openai.Delta, finishReason *string) {
		emitChunk([]openai.ChunkChoice{{
			Index:        0,
			Delta:        delta,
			FinishReason: finishReason,
		}}, nil)
	}

	writeStreamErr := func(err error) {
		errType := "api_error"
		errCode := "stream_error"
		if acp.IsQuotaExhaustedError(err) {
			errType = "rate_limit_error"
			errCode = "quota_exhausted"
		}
		errPayload, _ := json.Marshal(openai.ErrorResponse{
			Error: openai.ErrorDetail{
				Message: err.Error(),
				Type:    errType,
				Code:    errCode,
			},
		})
		stopHeartbeat()
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", errPayload)
		flusher.Flush()
	}

	emitDelta(openai.Delta{Role: "assistant"}, nil)
	emittedAnyOutput := false

	for {
		liveMeta := buildInitialLiveSession(req, routed, turn, start)
		runID := s.liveTracker.Register(liveMeta)

		if err := ctx.Err(); err != nil {
			elapsed := time.Since(start)
			s.liveTracker.Finish(runID, &liveFinishResult{TotalLatency: elapsed, Failed: true})
			// Prompt was never sent to ACP yet, so keep the warm session intact (invalidate=false).
			s.sessionMgr.AbortTurnWithError(turn, false, true, elapsed, err)
			return
		}

		var attemptErr error
		if len(promptChunks) > 1 {
			if err := s.ingestPrefixChunks(ctx, turn.Record.SessionID, promptChunks[:len(promptChunks)-1]); err != nil {
				attemptErr = err
			}
		}

		var contentBuf strings.Builder
		var collectedToolCalls []openai.ToolCall
		toolIndex := 0
		thinkOpened := false
		thinkClosed := false

		closeThinkIfNeeded := func() {
			if thinkingFormat == config.ThinkingThinkTags && thinkOpened && !thinkClosed {
				tag := "\n</think>\n\n"
				emitDelta(openai.Delta{Content: &tag}, nil)
				thinkClosed = true
			}
		}

		emitText := func(txt string) {
			if txt == "" {
				return
			}
			emittedAnyOutput = true
			closeThinkIfNeeded()
			contentBuf.WriteString(txt)
			emitDelta(openai.Delta{Content: &txt}, nil)
		}

		emitToolCall := func(tc openai.ToolCall) {
			emittedAnyOutput = true
			closeThinkIfNeeded()
			idx := toolIndex
			toolIndex++
			collectedToolCalls = append(collectedToolCalls, tc)

			deltaTC := tc
			deltaTC.Index = &idx
			emitDelta(openai.Delta{ToolCalls: []openai.ToolCall{deltaTC}}, nil)
		}

		var toolParser *bridge.ToolStreamParser
		if turn.Fingerprint.ToolsEnabled {
			toolParser = bridge.NewToolStreamParser(emitText, emitToolCall)
		}

		var res *acp.SessionPromptResult
		if attemptErr == nil {
			finalBlocks := promptChunks[len(promptChunks)-1]
			res, attemptErr = s.acpClient.PromptStream(ctx, turn.Record.SessionID, finalBlocks, func(u acp.SessionUpdatePayload) {
				switch u.SessionUpdate {
				case "agent_thought_chunk":
					txt := u.ExtractText()
					if txt == "" {
						return
					}
					s.liveTracker.RecordChunk(runID, livePhaseThinking, utf8.RuneCountInString(txt), time.Now())
					switch thinkingFormat {
					case config.ThinkingReasoningContent:
						emittedAnyOutput = true
						emitDelta(openai.Delta{ReasoningContent: &txt}, nil)
					case config.ThinkingThinkTags:
						emittedAnyOutput = true
						if !thinkOpened {
							open := "<think>\n"
							emitDelta(openai.Delta{Content: &open}, nil)
							thinkOpened = true
						}
						emitDelta(openai.Delta{Content: &txt}, nil)
					}
				case "agent_message_chunk":
					txt := u.ExtractText()
					if txt == "" {
						return
					}
					s.liveTracker.RecordChunk(runID, livePhaseAnswering, utf8.RuneCountInString(txt), time.Now())
					if toolParser != nil {
						toolParser.Feed(txt)
					} else {
						emitText(txt)
					}
				case "usage_update":
					if u.Used > 0 {
						turn.ContextUsed = u.Used
					}
					if u.Size > 0 {
						turn.ContextWindowSize = u.Size
					}
					s.liveTracker.UpdateContextUsage(runID, u.Used, u.Size)
				}
			})
		}

		if attemptErr != nil {
			elapsed := time.Since(start)
			failedAcctID := turn.Record.AccountID
			if failedAcctID == "" {
				failedAcctID = s.currentActiveAccountID()
			}
			s.liveTracker.Finish(runID, &liveFinishResult{TotalLatency: elapsed, Failed: true})
			s.sessionMgr.AbortTurnWithError(turn, true, true, elapsed, attemptErr)

			// Only fail over transparently if no content/thought/tool chunks have been emitted to the client yet.
			if !emittedAnyOutput && acp.IsQuotaExhaustedError(attemptErr) {
				outcome, foErr := s.tryAutoFailover(ctx, failedAcctID, routed.BaseModelID, attemptErr, triedAccounts)
				if foErr != nil {
					log.Printf("[failover] streaming failover error: %v", foErr)
				} else if outcome != nil {
					nextTurn, routeErr := s.acquireTurnWithFailover(ctx, fp, explicitKey, routed, triedAccounts, nil)
					if routeErr != nil {
						writeStreamErr(routeErr)
						log.Printf("[chat] failover re-route failed model=%s stream=true err=%v (%s)",
							routed.UpstreamModelID, routeErr, time.Since(start).Round(time.Millisecond))
						return
					}
					nextBlocks, encErr := bridge.FormatMessagesToPromptBlocks(nextTurn.DeltaMessages, nextTurn.IsFullReplay)
					if encErr != nil {
						s.sessionMgr.AbortTurn(nextTurn, false)
						writeStreamErr(encErr)
						return
					}
					turn = nextTurn
					promptChunks = bridge.ChunkPromptBlocks(nextBlocks, cfg.PromptChunkMaxBytes)
					continue
				}
			}

			writeStreamErr(attemptErr)
			log.Printf("[chat] %s session=%s matched=%d/%d chunks=%d model=%s stream=true err=%v (%s)",
				turn.CacheStatus, turn.Record.SessionID, turn.MatchedCount, turn.TotalCount, len(promptChunks), turn.ModelID, attemptErr, elapsed.Round(time.Millisecond))
			return
		}

		if toolParser != nil {
			toolParser.Flush()
		}
		closeThinkIfNeeded()

		finishReason := mapFinishReason(res.StopReason, len(collectedToolCalls) > 0)
		emitDelta(openai.Delta{}, &finishReason)

		elapsed := time.Since(start)
		s.liveTracker.Finish(runID, &liveFinishResult{Usage: res.Usage, TotalLatency: elapsed})
		s.sessionMgr.CommitTurnWithUsage(turn, contentBuf.String(), collectedToolCalls, res.Usage, true, finishReason, elapsed)

		includeUsage := cfg.StreamIncludeUsageByDefault
		if req.StreamOptions != nil {
			includeUsage = req.StreamOptions.IncludeUsage
		}
		usage := mapUsage(res.Usage)
		if usage != nil && includeUsage {
			emitChunk([]openai.ChunkChoice{}, usage)
		}

		stopHeartbeat()
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()

		log.Printf("[chat] %s session=%s matched=%d/%d chunks=%d model=%s stream=true latency=%s",
			turn.CacheStatus, turn.Record.SessionID, turn.MatchedCount, turn.TotalCount, len(promptChunks), turn.ModelID, elapsed.Round(time.Millisecond))
		return
	}
}

func (s *Server) executeNonStreaming(
	ctx context.Context,
	w http.ResponseWriter,
	cfg config.Config,
	req *openai.ChatCompletionRequest,
	fp *session.RequestFingerprint,
	explicitKey string,
	routed routedModelTarget,
	mode string,
	turn *session.RoutedTurn,
	promptChunks [][]acp.PromptBlock,
	responseModel string,
	thinkingFormat string,
	triedAccounts map[string]bool,
	failoverCount int,
	start time.Time,
) {
	for {
		liveMeta := buildInitialLiveSession(req, routed, turn, start)
		runID := s.liveTracker.Register(liveMeta)

		if err := ctx.Err(); err != nil {
			elapsed := time.Since(start)
			s.liveTracker.Finish(runID, &liveFinishResult{TotalLatency: elapsed, Failed: true})
			// Prompt was never sent to ACP yet, so keep the warm session intact (invalidate=false).
			s.sessionMgr.AbortTurnWithError(turn, false, false, elapsed, err)
			setChatResponseHeaders(w, turn, mode, routed, len(promptChunks), failoverCount)
			writeOpenAIError(w, http.StatusRequestTimeout, fmt.Sprintf("request canceled before prompt send: %v", err), "invalid_request_error", "request_canceled")
			return
		}

		var attemptErr error
		if len(promptChunks) > 1 {
			if err := s.ingestPrefixChunks(ctx, turn.Record.SessionID, promptChunks[:len(promptChunks)-1]); err != nil {
				attemptErr = err
			}
		}

		var thoughtBuf strings.Builder
		var contentBuf strings.Builder
		var collectedToolCalls []openai.ToolCall

		var toolParser *bridge.ToolStreamParser
		if turn.Fingerprint.ToolsEnabled {
			toolParser = bridge.NewToolStreamParser(
				func(txt string) { contentBuf.WriteString(txt) },
				func(tc openai.ToolCall) { collectedToolCalls = append(collectedToolCalls, tc) },
			)
		}

		var res *acp.SessionPromptResult
		if attemptErr == nil {
			finalBlocks := promptChunks[len(promptChunks)-1]
			res, attemptErr = s.acpClient.PromptStream(ctx, turn.Record.SessionID, finalBlocks, func(u acp.SessionUpdatePayload) {
				switch u.SessionUpdate {
				case "agent_thought_chunk":
					if txt := u.ExtractText(); txt != "" {
						s.liveTracker.RecordChunk(runID, livePhaseThinking, utf8.RuneCountInString(txt), time.Now())
						thoughtBuf.WriteString(txt)
					}
				case "agent_message_chunk":
					txt := u.ExtractText()
					if txt == "" {
						return
					}
					s.liveTracker.RecordChunk(runID, livePhaseAnswering, utf8.RuneCountInString(txt), time.Now())
					if toolParser != nil {
						toolParser.Feed(txt)
					} else {
						contentBuf.WriteString(txt)
					}
				case "usage_update":
					if u.Used > 0 {
						turn.ContextUsed = u.Used
					}
					if u.Size > 0 {
						turn.ContextWindowSize = u.Size
					}
					s.liveTracker.UpdateContextUsage(runID, u.Used, u.Size)
				}
			})
		}

		if attemptErr != nil {
			elapsed := time.Since(start)
			failedAcctID := turn.Record.AccountID
			if failedAcctID == "" {
				failedAcctID = s.currentActiveAccountID()
			}
			s.liveTracker.Finish(runID, &liveFinishResult{TotalLatency: elapsed, Failed: true})
			s.sessionMgr.AbortTurnWithError(turn, true, false, elapsed, attemptErr)

			if acp.IsQuotaExhaustedError(attemptErr) {
				outcome, foErr := s.tryAutoFailover(ctx, failedAcctID, routed.BaseModelID, attemptErr, triedAccounts)
				if foErr != nil {
					log.Printf("[failover] non-streaming failover error: %v", foErr)
				} else if outcome != nil {
					failoverCount++
					nextTurn, routeErr := s.acquireTurnWithFailover(ctx, fp, explicitKey, routed, triedAccounts, &failoverCount)
					if routeErr != nil {
						if acp.IsQuotaExhaustedError(routeErr) {
							writeOpenAIError(w, http.StatusTooManyRequests, fmt.Sprintf("quota exhausted: %v", routeErr), "rate_limit_error", "quota_exhausted")
						} else {
							writeOpenAIError(w, http.StatusBadGateway, fmt.Sprintf("failed to route agy session after failover: %v", routeErr), "api_error", "acp_route_error")
						}
						return
					}
					nextBlocks, encErr := bridge.FormatMessagesToPromptBlocks(nextTurn.DeltaMessages, nextTurn.IsFullReplay)
					if encErr != nil {
						s.sessionMgr.AbortTurn(nextTurn, false)
						writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("failed to encode messages: %v", encErr), "invalid_request_error", "invalid_content")
						return
					}
					turn = nextTurn
					promptChunks = bridge.ChunkPromptBlocks(nextBlocks, cfg.PromptChunkMaxBytes)
					continue
				}
				setChatResponseHeaders(w, turn, mode, routed, len(promptChunks), failoverCount)
				writeOpenAIError(w, http.StatusTooManyRequests, fmt.Sprintf("agy prompt failed (quota exhausted): %v", attemptErr), "rate_limit_error", "quota_exhausted")
				log.Printf("[chat] %s session=%s matched=%d/%d chunks=%d model=%s stream=false err=%v (%s)",
					turn.CacheStatus, turn.Record.SessionID, turn.MatchedCount, turn.TotalCount, len(promptChunks), turn.ModelID, attemptErr, elapsed.Round(time.Millisecond))
				return
			}

			setChatResponseHeaders(w, turn, mode, routed, len(promptChunks), failoverCount)
			writeOpenAIError(w, http.StatusBadGateway, fmt.Sprintf("agy prompt failed: %v", attemptErr), "api_error", "upstream_error")
			log.Printf("[chat] %s session=%s matched=%d/%d chunks=%d model=%s stream=false err=%v (%s)",
				turn.CacheStatus, turn.Record.SessionID, turn.MatchedCount, turn.TotalCount, len(promptChunks), turn.ModelID, attemptErr, elapsed.Round(time.Millisecond))
			return
		}

		if toolParser != nil {
			toolParser.Flush()
		}

		rawAnswer := contentBuf.String()
		finishReason := mapFinishReason(res.StopReason, len(collectedToolCalls) > 0)
		elapsed := time.Since(start)
		s.liveTracker.Finish(runID, &liveFinishResult{Usage: res.Usage, TotalLatency: elapsed})
		s.sessionMgr.CommitTurnWithUsage(turn, rawAnswer, collectedToolCalls, res.Usage, false, finishReason, elapsed)

		msg := openai.ResponseMessage{
			Role:      "assistant",
			ToolCalls: collectedToolCalls,
		}

		finalText := rawAnswer
		if thinkingFormat == config.ThinkingThinkTags && thoughtBuf.Len() > 0 {
			if finalText != "" {
				finalText = "<think>\n" + thoughtBuf.String() + "\n</think>\n\n" + finalText
			} else {
				finalText = "<think>\n" + thoughtBuf.String() + "\n</think>"
			}
		} else if thinkingFormat == config.ThinkingReasoningContent && thoughtBuf.Len() > 0 {
			msg.ReasoningContent = thoughtBuf.String()
		}

		if finalText != "" || len(collectedToolCalls) == 0 {
			msg.Content = &finalText
		}

		resp := openai.ChatCompletionResponse{
			ID:      newCompletionID(),
			Object:  "chat.completion",
			Created: time.Now().Unix(),
			Model:   responseModel,
			Choices: []openai.Choice{{
				Index:        0,
				Message:      msg,
				FinishReason: finishReason,
			}},
			Usage: mapUsage(res.Usage),
		}

		setChatResponseHeaders(w, turn, mode, routed, len(promptChunks), failoverCount)
		writeJSON(w, http.StatusOK, resp)
		log.Printf("[chat] %s session=%s matched=%d/%d chunks=%d model=%s stream=false latency=%s",
			turn.CacheStatus, turn.Record.SessionID, turn.MatchedCount, turn.TotalCount, len(promptChunks), turn.ModelID, elapsed.Round(time.Millisecond))
		return
	}
}

func resolveThinkingFormat(cfg config.Config, r *http.Request) string {
	if hdr := strings.ToLower(strings.TrimSpace(r.Header.Get("X-AGY-Thinking-Format"))); hdr != "" {
		return hdr
	}
	return cfg.ThinkingFormat
}

func resolveExplicitSessionKey(r *http.Request, req *openai.ChatCompletionRequest) string {
	if k := strings.TrimSpace(r.Header.Get("X-Session-Id")); k != "" {
		return k
	}
	if k := strings.TrimSpace(req.PromptCacheKey); k != "" {
		return k
	}
	if req.Metadata != nil {
		if k := strings.TrimSpace(req.Metadata["session_id"]); k != "" {
			return k
		}
	}
	return ""
}

func mapFinishReason(acpStop string, hasToolCalls bool) string {
	if hasToolCalls {
		return "tool_calls"
	}
	if strings.EqualFold(acpStop, "max_tokens") {
		return "length"
	}
	return "stop"
}

func mapUsage(u *acp.ACPUsage) *openai.Usage {
	if u == nil {
		return nil
	}
	tk := session.TokensFromACPUsage(u)
	out := &openai.Usage{
		PromptTokens:     int(tk.PromptTokens),
		CompletionTokens: int(tk.CompletionTokens),
		TotalTokens:      int(tk.TotalTokens),
	}
	if tk.CachedTokens > 0 {
		out.PromptTokensDetails = &openai.PromptTokensDetails{
			CachedTokens: int(tk.CachedTokens),
		}
	}
	if tk.ReasoningTokens > 0 {
		out.CompletionTokensDetails = &openai.CompletionTokensDetails{
			ReasoningTokens: int(tk.ReasoningTokens),
		}
	}
	return out
}

func newCompletionID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "chatcmpl-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
}

func writeJSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOpenAIError(w http.ResponseWriter, status int, msg, errType, code string) {
	writeJSON(w, status, openai.ErrorResponse{
		Error: openai.ErrorDetail{
			Message: msg,
			Type:    errType,
			Code:    code,
		},
	})
}
