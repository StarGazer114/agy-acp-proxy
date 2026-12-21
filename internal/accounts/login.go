package accounts

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	loginFlowTTL            = 10 * time.Minute
	loginURLWaitTimeout     = 15 * time.Second
	loginCompleteWaitTimeout = 35 * time.Second
	maxConcurrentLoginFlows = 3
)

var oauthURLPattern = regexp.MustCompile(`https://accounts\.google\.com/[^\s"'<>]+`)

// LoginFlowInfo describes an active WebUI OAuth login session returned to clients.
type LoginFlowInfo struct {
	FlowID    string    `json:"flow_id"`
	AuthURL   string    `json:"auth_url"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type loginFlow struct {
	id          string
	stagingHome string
	authURL     string
	createdAt   time.Time
	expiresAt   time.Time

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	doneCh chan error

	outMu    sync.Mutex
	outLines []string

	timer  *time.Timer
	closed bool
}

func (f *loginFlow) appendOutput(line string) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return
	}
	lower := strings.ToLower(trimmed)
	// Never retain lines that could contain raw token fields.
	if strings.Contains(lower, "access_token") || strings.Contains(lower, "refresh_token") || strings.Contains(lower, "bearer ") {
		return
	}
	f.outMu.Lock()
	f.outLines = append(f.outLines, trimmed)
	if len(f.outLines) > 20 {
		f.outLines = f.outLines[len(f.outLines)-20:]
	}
	f.outMu.Unlock()
}

func (f *loginFlow) recentOutput() string {
	f.outMu.Lock()
	defer f.outMu.Unlock()
	return strings.Join(f.outLines, " | ")
}

func (f *loginFlow) terminate() {
	if f.timer != nil {
		f.timer.Stop()
	}
	if f.stdin != nil {
		_ = f.stdin.Close()
	}
	if f.cmd != nil && f.cmd.Process != nil {
		_ = f.cmd.Process.Kill()
	}
	if f.doneCh != nil {
		select {
		case <-f.doneCh:
		case <-time.After(2 * time.Second):
		}
	}
	if f.stagingHome != "" {
		_ = os.RemoveAll(f.stagingHome)
	}
}

// StartLogin launches `agy login --no-browser` inside a fresh staging isolated HOME,
// waits for the Google OAuth authorization URL, and keeps the process alive awaiting the code.
func (m *Manager) StartLogin(ctx context.Context) (*LoginFlowInfo, error) {
	m.mu.RLock()
	agyBin := m.agyBin
	loginArgs := append([]string(nil), m.loginArgs...)
	m.mu.RUnlock()

	if agyBin == "" {
		return nil, fmt.Errorf("agy binary path is not configured")
	}

	m.evictExpiredFlows()

	flowID := randomHexID("login", 6)
	stagingHome := filepath.Join(m.stagingDir, flowID)
	if err := EnsureHomeDirs(stagingHome); err != nil {
		return nil, fmt.Errorf("prepare login sandbox: %w", err)
	}

	cmd := exec.Command(agyBin, loginArgs...)
	cmd.Env = BuildIsolatedEnv(stagingHome)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = os.RemoveAll(stagingHome)
		return nil, fmt.Errorf("open login stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		_ = os.RemoveAll(stagingHome)
		return nil, fmt.Errorf("open login stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = os.RemoveAll(stagingHome)
		return nil, fmt.Errorf("open login stderr: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = os.RemoveAll(stagingHome)
		return nil, fmt.Errorf("start agy login: %w", err)
	}

	now := time.Now().UTC()
	flow := &loginFlow{
		id:          flowID,
		stagingHome: stagingHome,
		createdAt:   now,
		expiresAt:   now.Add(loginFlowTTL),
		cmd:         cmd,
		stdin:       stdin,
		doneCh:      make(chan error, 1),
	}

	urlCh := make(chan string, 1)
	var urlOnce sync.Once
	scanPipe := func(r io.Reader) {
		scanner := bufio.NewScanner(r)
		buf := make([]byte, 0, 16*1024)
		scanner.Buffer(buf, 256*1024)
		for scanner.Scan() {
			line := scanner.Text()
			flow.appendOutput(line)
			if match := oauthURLPattern.FindString(line); match != "" {
				urlOnce.Do(func() {
					urlCh <- match
				})
			}
		}
	}

	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go func() {
		defer pipeWG.Done()
		scanPipe(stdout)
	}()
	go func() {
		defer pipeWG.Done()
		scanPipe(stderr)
	}()
	go func() {
		pipeWG.Wait()
		flow.doneCh <- cmd.Wait()
		close(flow.doneCh)
	}()

	waitCtx, cancel := context.WithTimeout(ctx, loginURLWaitTimeout)
	defer cancel()

	var authURL string
	select {
	case authURL = <-urlCh:
	case waitErr := <-flow.doneCh:
		flow.terminate()
		return nil, fmt.Errorf("agy login exited before providing sign-in URL (%v): %s", waitErr, flow.recentOutput())
	case <-waitCtx.Done():
		flow.terminate()
		return nil, fmt.Errorf("timed out waiting for Google sign-in URL: %s", flow.recentOutput())
	}

	flow.authURL = authURL
	flow.timer = time.AfterFunc(loginFlowTTL, func() {
		m.CancelLogin(flowID)
	})

	m.flowsMu.Lock()
	// Enforce cap by cancelling the oldest flow if too many are open.
	for len(m.flows) >= maxConcurrentLoginFlows {
		var oldestID string
		var oldestTime time.Time
		for id, existing := range m.flows {
			if oldestID == "" || existing.createdAt.Before(oldestTime) {
				oldestID = id
				oldestTime = existing.createdAt
			}
		}
		if oldestID == "" {
			break
		}
		evicted := m.flows[oldestID]
		delete(m.flows, oldestID)
		go evicted.terminate()
	}
	m.flows[flowID] = flow
	m.flowsMu.Unlock()

	return &LoginFlowInfo{
		FlowID:    flow.id,
		AuthURL:   flow.authURL,
		CreatedAt: flow.createdAt,
		ExpiresAt: flow.expiresAt,
	}, nil
}

// CompleteLogin feeds the pasted authorization code or callback URL to the waiting `agy login`
// subprocess, validates the resulting isolated credential file, and registers or refreshes the account.
func (m *Manager) CompleteLogin(ctx context.Context, flowID, codeOrURL, label string) (*Account, bool, error) {
	id := strings.TrimSpace(flowID)
	code := strings.TrimSpace(codeOrURL)
	if id == "" {
		return nil, false, fmt.Errorf("flow_id is required")
	}
	if code == "" {
		return nil, false, fmt.Errorf("请粘贴授权码或完整回调 URL")
	}

	m.flowsMu.Lock()
	flow, ok := m.flows[id]
	if ok {
		delete(m.flows, id)
	}
	m.flowsMu.Unlock()

	if !ok || flow == nil {
		return nil, false, fmt.Errorf("登录会话不存在或已过期，请重新获取登录链接")
	}
	if flow.timer != nil {
		flow.timer.Stop()
	}

	// Ensure staging cleanup if we exit on error.
	keepStaging := false
	defer func() {
		if !keepStaging {
			flow.terminate()
		}
	}()

	if _, err := io.WriteString(flow.stdin, code+"\n"); err != nil {
		return nil, false, fmt.Errorf("发送授权码到 agy login 失败: %w", err)
	}
	_ = flow.stdin.Close()
	flow.stdin = nil

	waitCtx, cancel := context.WithTimeout(ctx, loginCompleteWaitTimeout)
	defer cancel()

	select {
	case runErr := <-flow.doneCh:
		if runErr != nil {
			detail := strings.TrimSpace(flow.recentOutput())
			if detail != "" {
				return nil, false, fmt.Errorf("agy login 认证失败: %s", detail)
			}
			return nil, false, fmt.Errorf("agy login 认证失败: %w", runErr)
		}
	case <-waitCtx.Done():
		return nil, false, fmt.Errorf("等待 agy login 完成超时，请检查网络连接或代理设置")
	}

	meta, err := ReadTokenMetadata(flow.stagingHome)
	if err != nil {
		return nil, false, fmt.Errorf("登录完成但未找到有效凭证: %w", err)
	}

	email := strings.TrimSpace(meta.Email)
	if email == "" {
		email = "unknown-" + randomHexID("user", 3)
	}

	acct, isNew, err := m.commitAuthenticatedStaging(flow.stagingHome, meta, email, strings.TrimSpace(label))
	if err != nil {
		return nil, false, err
	}
	if isNew {
		keepStaging = true
	}
	return acct, isNew, nil
}

func (m *Manager) commitAuthenticatedStaging(stagingHome string, meta TokenMeta, email, label string) (*Account, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Deduplicate by email (case-insensitive): refresh credentials in place while keeping existing conversations.
	for _, existing := range m.accounts {
		if strings.EqualFold(existing.Email, email) {
			destHome := m.accountHomePath(existing.ID)
			if err := EnsureHomeDirs(destHome); err != nil {
				return nil, false, err
			}
			if err := syncAuthFiles(stagingHome, destHome); err != nil {
				return nil, false, fmt.Errorf("update credentials for %s: %w", email, err)
			}
			existing.AuthMethod = meta.AuthMethod
			if label != "" {
				existing.Label = label
			}
			if m.activeAccountID == "" {
				m.activeAccountID = existing.ID
				existing.LastUsedAt = time.Now().UTC()
			}
			if err := m.saveStoreLocked(); err != nil {
				return nil, false, err
			}
			cp := *existing
			return &cp, false, nil
		}
	}

	newID := randomHexID("acct", 4)
	for _, exists := m.byID[newID]; exists; _, exists = m.byID[newID] {
		newID = randomHexID("acct", 4)
	}
	destHome := m.accountHomePath(newID)
	if err := moveDirOrCopy(stagingHome, destHome); err != nil {
		return nil, false, fmt.Errorf("store isolated account directory: %w", err)
	}
	if err := EnsureHomeDirs(destHome); err != nil {
		return nil, false, err
	}

	now := time.Now().UTC()
	acct := &Account{
		ID:         newID,
		Email:      email,
		Label:      label,
		AuthMethod: meta.AuthMethod,
		CreatedAt:  now,
	}
	if m.activeAccountID == "" {
		m.activeAccountID = newID
		acct.LastUsedAt = now
	}
	m.accounts = append(m.accounts, acct)
	m.byID[newID] = acct
	if err := m.saveStoreLocked(); err != nil {
		return nil, false, err
	}
	cp := *acct
	return &cp, true, nil
}

func syncAuthFiles(srcHome, dstHome string) error {
	srcDir := filepath.Join(srcHome, ".gemini", "antigravity-cli")
	dstDir := filepath.Join(dstHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(dstDir, 0700); err != nil {
		return err
	}
	candidates := []string{
		"antigravity-oauth-token-unified",
		"antigravity-oauth-token-unified-session",
		"antigravity-oauth-token",
	}
	copied := 0
	for _, name := range candidates {
		srcPath := filepath.Join(srcDir, name)
		info, err := os.Stat(srcPath)
		if err != nil || info.IsDir() {
			continue
		}
		if err := copyFileAtomic(srcPath, filepath.Join(dstDir, name), 0600); err != nil {
			return err
		}
		copied++
	}
	if copied == 0 {
		return fmt.Errorf("no oauth token files found in staging directory")
	}
	return nil
}

// CancelLogin terminates a pending login subprocess and removes its staging directory.
func (m *Manager) CancelLogin(flowID string) bool {
	id := strings.TrimSpace(flowID)
	if id == "" {
		return false
	}
	m.flowsMu.Lock()
	flow, ok := m.flows[id]
	if ok {
		delete(m.flows, id)
	}
	m.flowsMu.Unlock()
	if !ok || flow == nil {
		return false
	}
	flow.terminate()
	return true
}

func (m *Manager) evictExpiredFlows() {
	now := time.Now().UTC()
	m.flowsMu.Lock()
	var expired []*loginFlow
	for id, f := range m.flows {
		if now.After(f.expiresAt) {
			expired = append(expired, f)
			delete(m.flows, id)
		}
	}
	m.flowsMu.Unlock()
	for _, f := range expired {
		f.terminate()
	}
}
