package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"agy_acp/internal/accounts"
	"agy_acp/internal/quota"
)

type accountItemResponse struct {
	accounts.Account
	Active    bool                 `json:"active"`
	Quota     *quota.Snapshot      `json:"quota,omitempty"`
	Cooldowns map[string]time.Time `json:"cooldowns,omitempty"`
}

// SetAccountManager enables host-isolated multi-account management on the server.
func (s *Server) SetAccountManager(mgr *accounts.Manager) {
	s.accountMgr = mgr
	if mgr != nil {
		if s.multiQuota == nil {
			s.multiQuota = quota.NewMultiFetcher(quota.DefaultEndpoint, s.agyBin)
		}
		if acct, _, _ := mgr.ActiveEnv(); acct != nil {
			s.sessionMgr.SetActiveAccount(acct.ID)
		} else {
			s.sessionMgr.SetActiveAccount("")
		}
		s.sessionMgr.SetAccountEnvResolver(func(accountID string) ([]string, bool) {
			_, env, ok := mgr.AccountEnv(accountID)
			return env, ok
		})
	}
}

// SetMultiQuotaFetcher overrides the multi-account quota fetcher (primarily for tests).
func (s *Server) SetMultiQuotaFetcher(mf *quota.MultiFetcher) {
	s.multiQuota = mf
}

func (s *Server) activeAccountSummary() (id, email, dataDir string, count int, isolated bool) {
	if s.accountMgr == nil {
		return "", "", "", 0, false
	}
	list, activeID := s.accountMgr.List()
	for _, a := range list {
		if a.ID == activeID {
			email = a.Email
			break
		}
	}
	return activeID, email, s.accountMgr.DataDir(), len(list), true
}

func (s *Server) fetchActiveAccountQuota(ctx context.Context, ttl time.Duration, force bool) quota.Snapshot {
	if s.accountMgr == nil {
		if s.quotaFetcher == nil {
			return quota.Snapshot{Available: false, Error: "quota fetcher not initialized", FetchedAt: time.Now().UTC()}
		}
		snap := s.quotaFetcher.Fetch(ctx, ttl, force)
		if snap.Account.TierName == "" {
			_, _, cat := s.acpClient.Status()
			if cat.Tier != nil {
				snap.Account.TierID = cat.Tier.ID
				snap.Account.TierName = cat.Tier.Name
			}
		}
		return snap
	}

	acct, home, env := s.accountMgr.ActiveEnv()
	if acct == nil {
		return quota.Snapshot{
			Available: false,
			Error:     "尚未登录任何 AGY 账号，请前往「账号管理」登录 Google 账号",
			FetchedAt: time.Now().UTC(),
		}
	}
	if s.multiQuota == nil {
		s.multiQuota = quota.NewMultiFetcher(quota.DefaultEndpoint, s.agyBin)
	}
	snap := s.multiQuota.FetchForAccount(ctx, quota.AccountTarget{
		ID:      acct.ID,
		HomeDir: home,
		Env:     env,
	}, ttl, force)

	if snap.Account.Email == "" {
		snap.Account.Email = acct.Email
	}
	if snap.Account.TierName == "" {
		_, _, cat := s.acpClient.Status()
		if cat.Tier != nil {
			snap.Account.TierID = cat.Tier.ID
			snap.Account.TierName = cat.Tier.Name
		} else if acct.TierName != "" {
			snap.Account.TierID = acct.TierID
			snap.Account.TierName = acct.TierName
		}
	}
	if snap.Account.TierName != "" {
		s.accountMgr.UpdateTier(acct.ID, snap.Account.TierID, snap.Account.TierName)
	}
	return snap
}

func (s *Server) requireActiveAccount(w http.ResponseWriter) bool {
	if s.accountMgr == nil {
		return true
	}
	if s.accountMgr.HasAccounts() {
		return true
	}
	writeOpenAIError(
		w,
		http.StatusServiceUnavailable,
		"no agy account is signed in to the isolated instance; open WebUI to sign in with Google",
		"authentication_error",
		"account_not_logged_in",
	)
	return false
}

func (s *Server) handleAccountsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	if s.accountMgr == nil {
		writeOpenAIError(w, http.StatusNotImplemented, "isolated account manager is not enabled", "server_error", "accounts_disabled")
		return
	}

	list, activeID := s.accountMgr.List()
	withQuota := parseBoolParam(r.URL.Query().Get("with_quota"))
	force := parseBoolParam(r.URL.Query().Get("refresh"))

	var quotas map[string]quota.Snapshot
	if withQuota && len(list) > 0 {
		if s.multiQuota == nil {
			s.multiQuota = quota.NewMultiFetcher(quota.DefaultEndpoint, s.agyBin)
		}
		targets := make([]quota.AccountTarget, 0, len(list))
		for _, acct := range list {
			if home, env, ok := s.accountMgr.AccountEnv(acct.ID); ok {
				targets = append(targets, quota.AccountTarget{
					ID:      acct.ID,
					HomeDir: home,
					Env:     env,
				})
			}
		}
		cfg := s.getConfig()
		qCtx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		quotas = s.multiQuota.FetchAll(qCtx, targets, time.Duration(cfg.QuotaCacheTTLSeconds)*time.Second, force)
		cancel()
	}

	now := time.Now().UTC()
	items := make([]accountItemResponse, 0, len(list))
	for _, acct := range list {
		item := accountItemResponse{
			Account:   acct,
			Active:    acct.ID == activeID,
			Cooldowns: s.failover.ActiveCooldowns(acct.ID, now),
		}
		if quotas != nil {
			if snap, ok := quotas[acct.ID]; ok {
				if snap.Account.Email == "" {
					snap.Account.Email = acct.Email
				}
				if snap.Account.TierName == "" && acct.TierName != "" {
					snap.Account.TierID = acct.TierID
					snap.Account.TierName = acct.TierName
				}
				if snap.Account.TierName != "" {
					s.accountMgr.UpdateTier(acct.ID, snap.Account.TierID, snap.Account.TierName)
					item.TierID = snap.Account.TierID
					item.TierName = snap.Account.TierName
				}
				copied := snap
				item.Quota = &copied
			}
		}
		items = append(items, item)
	}

	cfg := s.getConfig()
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"isolated":                       true,
		"isolated_data_dir":              s.accountMgr.DataDir(),
		"active_account_id":              activeID,
		"auto_failover":                  cfg.AutoFailover,
		"auto_failover_cooldown_seconds": cfg.AutoFailoverCooldownSeconds,
		"recent_failovers":               s.failover.RecentEvents(),
		"accounts":                       items,
	})
}

func (s *Server) handleAccountLoginStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	if s.accountMgr == nil {
		writeOpenAIError(w, http.StatusNotImplemented, "isolated account manager is not enabled", "server_error", "accounts_disabled")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()

	info, err := s.accountMgr.StartLogin(ctx)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, fmt.Sprintf("启动 agy 登录失败: %v", err), "upstream_error", "login_start_failed")
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleAccountLoginComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	if s.accountMgr == nil {
		writeOpenAIError(w, http.StatusNotImplemented, "isolated account manager is not enabled", "server_error", "accounts_disabled")
		return
	}

	var body struct {
		FlowID    string `json:"flow_id"`
		CodeOrURL string `json:"code_or_url"`
		Label     string `json:"label"`
		Activate  *bool  `json:"activate"`
		Force     bool   `json:"force"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16384)).Decode(&body); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON body: %v", err), "invalid_request_error", "invalid_json")
		return
	}

	hadAccounts := s.accountMgr.HasAccounts()
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()

	acct, isNew, err := s.accountMgr.CompleteLogin(ctx, body.FlowID, body.CodeOrURL, body.Label)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, err.Error(), "invalid_request_error", "login_complete_failed")
		return
	}

	if s.multiQuota != nil {
		s.multiQuota.InvalidateAccount(acct.ID)
	}
	s.failover.ClearAccount(acct.ID)

	wantActivate := !hadAccounts
	if body.Activate != nil {
		wantActivate = *body.Activate
	}

	_, activeID := s.accountMgr.List()
	activated := false
	var switchWarn string
	var snap *quota.Snapshot

	if wantActivate || activeID == acct.ID {
		if inFlight := s.sessionMgr.InFlightCount(); inFlight > 0 && !body.Force && hadAccounts {
			switchWarn = fmt.Sprintf("账号已登录并入库，但当前有 %d 个会话正在生成中，暂未自动切换", inFlight)
		} else {
			res, sErr := s.activateIsolatedAccount(ctx, acct.ID)
			if sErr != nil {
				switchWarn = fmt.Sprintf("账号已登录但切换 ACP 失败: %v", sErr)
			} else {
				activated = true
				snap = res.Quota
				if res.Tier != nil {
					acct.TierID = res.Tier.ID
					acct.TierName = res.Tier.Name
				}
			}
		}
	}

	if snap == nil {
		if home, env, ok := s.accountMgr.AccountEnv(acct.ID); ok {
			if s.multiQuota == nil {
				s.multiQuota = quota.NewMultiFetcher(quota.DefaultEndpoint, s.agyBin)
			}
			cfg := s.getConfig()
			qCtx, qCancel := context.WithTimeout(ctx, 15*time.Second)
			fetched := s.multiQuota.FetchForAccount(qCtx, quota.AccountTarget{ID: acct.ID, HomeDir: home, Env: env}, time.Duration(cfg.QuotaCacheTTLSeconds)*time.Second, true)
			qCancel()
			if fetched.Account.TierName != "" {
				s.accountMgr.UpdateTier(acct.ID, fetched.Account.TierID, fetched.Account.TierName)
				acct.TierID = fetched.Account.TierID
				acct.TierName = fetched.Account.TierName
			}
			snap = &fetched
		}
	}

	log.Printf("[accounts] login completed: id=%s email=%s is_new=%v activated=%v", acct.ID, acct.Email, isNew, activated)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":        true,
		"is_new":    isNew,
		"activated": activated,
		"warning":   switchWarn,
		"account":   acct,
		"quota":     snap,
	})
}

func (s *Server) handleAccountLoginCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	if s.accountMgr == nil {
		writeOpenAIError(w, http.StatusNotImplemented, "isolated account manager is not enabled", "server_error", "accounts_disabled")
		return
	}
	var body struct {
		FlowID string `json:"flow_id"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	cancelled := s.accountMgr.CancelLogin(body.FlowID)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":        true,
		"cancelled": cancelled,
	})
}

func (s *Server) handleAccountSwitch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	if s.accountMgr == nil {
		writeOpenAIError(w, http.StatusNotImplemented, "isolated account manager is not enabled", "server_error", "accounts_disabled")
		return
	}

	var body struct {
		AccountID string `json:"account_id"`
		Force     bool   `json:"force"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON body: %v", err), "invalid_request_error", "invalid_json")
		return
	}
	targetID := strings.TrimSpace(body.AccountID)
	if targetID == "" {
		writeOpenAIError(w, http.StatusBadRequest, "account_id is required", "invalid_request_error", "missing_account_id")
		return
	}
	if _, _, ok := s.accountMgr.Get(targetID); !ok {
		writeOpenAIError(w, http.StatusNotFound, fmt.Sprintf("account %q not found", targetID), "invalid_request_error", "account_not_found")
		return
	}

	if inFlight := s.sessionMgr.InFlightCount(); inFlight > 0 && !body.Force {
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error": map[string]interface{}{
				"message": fmt.Sprintf("当前有 %d 个会话正在生成中，强制切换账号将中断进行中的请求", inFlight),
				"type":    "conflict_error",
				"code":    "sessions_in_flight",
			},
			"in_flight": inFlight,
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()

	res, err := s.activateIsolatedAccount(ctx, targetID)
	if err != nil {
		writeOpenAIError(w, http.StatusBadGateway, fmt.Sprintf("切换账号失败: %v", err), "upstream_error", "account_switch_failed")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":                  true,
		"account":             res.Account,
		"acp_connected":       res.ACPConnected,
		"agent":               res.Agent,
		"tier":                res.Tier,
		"models_count":        res.ModelsCount,
		"model_warning":       res.ModelWarning,
		"reset_open_sessions": res.ResetOpenSessions,
		"quota":               res.Quota,
	})
}

func (s *Server) handleAccountUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	if s.accountMgr == nil {
		writeOpenAIError(w, http.StatusNotImplemented, "isolated account manager is not enabled", "server_error", "accounts_disabled")
		return
	}
	var body struct {
		AccountID string `json:"account_id"`
		Label     string `json:"label"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON body: %v", err), "invalid_request_error", "invalid_json")
		return
	}
	acct, err := s.accountMgr.UpdateLabel(body.AccountID, body.Label)
	if err != nil {
		writeOpenAIError(w, http.StatusNotFound, err.Error(), "invalid_request_error", "account_not_found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":      true,
		"account": acct,
	})
}

func (s *Server) handleAccountRemove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOpenAIError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error", "method_not_allowed")
		return
	}
	if s.accountMgr == nil {
		writeOpenAIError(w, http.StatusNotImplemented, "isolated account manager is not enabled", "server_error", "accounts_disabled")
		return
	}

	var body struct {
		AccountID string `json:"account_id"`
		Force     bool   `json:"force"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON body: %v", err), "invalid_request_error", "invalid_json")
		return
	}
	targetID := strings.TrimSpace(body.AccountID)
	if targetID == "" {
		writeOpenAIError(w, http.StatusBadRequest, "account_id is required", "invalid_request_error", "missing_account_id")
		return
	}

	_, activeID := s.accountMgr.List()
	if targetID == activeID {
		if inFlight := s.sessionMgr.InFlightCount(); inFlight > 0 && !body.Force {
			writeJSON(w, http.StatusConflict, map[string]interface{}{
				"error": map[string]interface{}{
					"message": fmt.Sprintf("当前有 %d 个会话正在该账号下生成中，强制删除将中断请求", inFlight),
					"type":    "conflict_error",
					"code":    "sessions_in_flight",
				},
				"in_flight": inFlight,
			})
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	wasActive, nextAcct, nextHome, nextEnv, err := s.accountMgr.Remove(ctx, targetID)
	if err != nil {
		writeOpenAIError(w, http.StatusNotFound, err.Error(), "invalid_request_error", "account_not_found")
		return
	}
	if s.multiQuota != nil {
		s.multiQuota.RemoveAccount(targetID)
	}
	s.failover.ClearAccount(targetID)
	removedSessions := s.sessionMgr.RemoveAccountSessions(targetID)

	var nextQuota *quota.Snapshot
	if wasActive {
		s.sessionMgr.MarkAllClosedInACP()
		if nextAcct != nil {
			s.sessionMgr.SetActiveAccount(nextAcct.ID)
		} else {
			s.sessionMgr.SetActiveAccount("")
		}
		if err := s.acpClient.SwitchHome(ctx, nextHome, nextEnv); err != nil {
			log.Printf("[accounts] warning: ACP switch after account removal failed: %v", err)
		} else if nextAcct != nil {
			_, _ = s.acpClient.ListModels(ctx)
			cfg := s.getConfig()
			q := s.fetchActiveAccountQuota(ctx, time.Duration(cfg.QuotaCacheTTLSeconds)*time.Second, true)
			nextQuota = &q
		}
	}

	nextID := ""
	if nextAcct != nil {
		nextID = nextAcct.ID
	}
	log.Printf("[accounts] removed account=%s was_active=%v next_active=%s removed_sessions=%d", targetID, wasActive, nextID, removedSessions)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"ok":                true,
		"removed_id":        targetID,
		"was_active":        wasActive,
		"active_account_id": nextID,
		"next_account":      nextAcct,
		"removed_sessions":  removedSessions,
		"quota":             nextQuota,
	})
}

type accountActivationResult struct {
	Account           *accounts.Account
	ACPConnected      bool
	Agent             interface{}
	Tier              *struct{ ID, Name string }
	ModelsCount       int
	ModelWarning      string
	ResetOpenSessions int
	Quota             *quota.Snapshot
}

func (s *Server) activateIsolatedAccount(ctx context.Context, accountID string) (*accountActivationResult, error) {
	acct, home, env, err := s.accountMgr.SetActive(accountID)
	if err != nil {
		return nil, err
	}
	s.failover.ClearAccount(acct.ID)

	resetSessions := s.sessionMgr.MarkAllClosedInACP()
	s.sessionMgr.SetActiveAccount(acct.ID)

	if err := s.acpClient.SwitchHome(ctx, home, env); err != nil {
		return nil, err
	}

	var modelWarning string
	modelsCount := 0
	if cat, err := s.acpClient.ListModels(ctx); err != nil {
		modelWarning = err.Error()
	} else {
		modelsCount = len(cat.AvailableModels)
	}

	connected, info, cat := s.acpClient.Status()
	var tierOut *struct{ ID, Name string }
	if cat.Tier != nil {
		tierOut = &struct{ ID, Name string }{ID: cat.Tier.ID, Name: cat.Tier.Name}
		s.accountMgr.UpdateTier(acct.ID, cat.Tier.ID, cat.Tier.Name)
		acct.TierID = cat.Tier.ID
		acct.TierName = cat.Tier.Name
	}

	cfg := s.getConfig()
	if s.multiQuota != nil {
		s.multiQuota.InvalidateAccount(acct.ID)
	}
	qCtx, qCancel := context.WithTimeout(ctx, 15*time.Second)
	snap := s.fetchActiveAccountQuota(qCtx, time.Duration(cfg.QuotaCacheTTLSeconds)*time.Second, true)
	qCancel()
	if snap.Account.TierName != "" {
		acct.TierID = snap.Account.TierID
		acct.TierName = snap.Account.TierName
	}

	log.Printf("[accounts] switched active account to %s (%s), models=%d reset_open_sessions=%d", acct.Email, acct.ID, modelsCount, resetSessions)

	return &accountActivationResult{
		Account:           acct,
		ACPConnected:      connected,
		Agent:             info,
		Tier:              tierOut,
		ModelsCount:       modelsCount,
		ModelWarning:      modelWarning,
		ResetOpenSessions: resetSessions,
		Quota:             &snap,
	}, nil
}

func parseBoolParam(raw string) bool {
	v := strings.TrimSpace(raw)
	return v == "1" || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
}
