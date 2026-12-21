package accounts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const storeVersion = 1

// Account holds non-secret metadata for one isolated agy Google account profile.
type Account struct {
	ID         string    `json:"id"`
	Email      string    `json:"email"`
	Label      string    `json:"label,omitempty"`
	AuthMethod string    `json:"auth_method,omitempty"`
	TierID     string    `json:"tier_id,omitempty"`
	TierName   string    `json:"tier_name,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitempty"`
}

type storeState struct {
	Version         int        `json:"version"`
	ActiveAccountID string     `json:"active_account_id"`
	Accounts        []*Account `json:"accounts"`
}

// Manager manages the host-isolated agy data directory, per-account isolated HOME folders,
// active account selection, and WebUI OAuth login flows.
// It never reads or modifies the host user's ~/.gemini/antigravity-cli directory.
type Manager struct {
	dataDir     string
	accountsDir string
	guestHome   string
	stagingDir  string
	storePath   string

	agyBin     string
	loginArgs  []string
	logoutArgs []string

	mu              sync.RWMutex
	activeAccountID string
	accounts        []*Account
	byID            map[string]*Account

	flowsMu sync.Mutex
	flows   map[string]*loginFlow
}

// NewManager initializes the isolated directory layout and loads persisted account metadata.
func NewManager(dataDir, agyBin string) (*Manager, error) {
	absDir, err := filepath.Abs(strings.TrimSpace(dataDir))
	if err != nil || absDir == "" {
		return nil, fmt.Errorf("invalid isolated data dir %q: %w", dataDir, err)
	}

	m := &Manager{
		dataDir:     absDir,
		accountsDir: filepath.Join(absDir, "accounts"),
		guestHome:   filepath.Join(absDir, "guest-home"),
		stagingDir:  filepath.Join(absDir, "staging-login"),
		storePath:   filepath.Join(absDir, "accounts.json"),
		agyBin:      strings.TrimSpace(agyBin),
		loginArgs:   []string{"login", "--no-browser"},
		logoutArgs:  []string{"logout"},
		byID:        map[string]*Account{},
		flows:       map[string]*loginFlow{},
	}

	for _, dir := range []string{m.dataDir, m.accountsDir, m.stagingDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, fmt.Errorf("create isolated directory %s: %w", dir, err)
		}
		_ = os.Chmod(dir, 0700)
	}
	if err := EnsureHomeDirs(m.guestHome); err != nil {
		return nil, err
	}

	// Clean any leftover staging directories from previous runs.
	m.cleanupStaleStagingDirs()

	if err := m.loadStore(); err != nil {
		return nil, err
	}
	return m, nil
}

// SetCommandArgs overrides the login/logout CLI arguments (primarily for unit tests).
func (m *Manager) SetCommandArgs(loginArgs, logoutArgs []string) {
	m.mu.Lock()
	if len(loginArgs) > 0 {
		m.loginArgs = append([]string(nil), loginArgs...)
	}
	if len(logoutArgs) > 0 {
		m.logoutArgs = append([]string(nil), logoutArgs...)
	}
	m.mu.Unlock()
}

// DataDir returns the absolute isolated root directory path.
func (m *Manager) DataDir() string {
	return m.dataDir
}

// GuestHome returns the empty isolated HOME directory used when no account is logged in.
func (m *Manager) GuestHome() string {
	return m.guestHome
}

func (m *Manager) accountHomePath(id string) string {
	return filepath.Join(m.accountsDir, id)
}

func (m *Manager) cleanupStaleStagingDirs() {
	entries, err := os.ReadDir(m.stagingDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		_ = os.RemoveAll(filepath.Join(m.stagingDir, entry.Name()))
	}
}

func (m *Manager) loadStore() error {
	raw, err := os.ReadFile(m.storePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read accounts store %s: %w", m.storePath, err)
	}

	var st storeState
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("parse accounts store %s: %w", m.storePath, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.accounts = make([]*Account, 0, len(st.Accounts))
	m.byID = make(map[string]*Account, len(st.Accounts))
	for _, acct := range st.Accounts {
		if acct == nil || strings.TrimSpace(acct.ID) == "" {
			continue
		}
		id := strings.TrimSpace(acct.ID)
		home := m.accountHomePath(id)
		if info, statErr := os.Stat(home); statErr != nil || !info.IsDir() {
			continue
		}
		_ = EnsureHomeDirs(home)
		cp := *acct
		cp.ID = id
		m.accounts = append(m.accounts, &cp)
		m.byID[id] = &cp
	}

	if _, ok := m.byID[st.ActiveAccountID]; ok {
		m.activeAccountID = st.ActiveAccountID
	} else if len(m.accounts) > 0 {
		m.activeAccountID = m.accounts[0].ID
	} else {
		m.activeAccountID = ""
	}
	return nil
}

func (m *Manager) saveStoreLocked() error {
	st := storeState{
		Version:         storeVersion,
		ActiveAccountID: m.activeAccountID,
		Accounts:        make([]*Account, 0, len(m.accounts)),
	}
	for _, a := range m.accounts {
		cp := *a
		st.Accounts = append(st.Accounts, &cp)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := m.storePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, m.storePath)
}

// HasAccounts reports whether at least one isolated account is registered.
func (m *Manager) HasAccounts() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.accounts) > 0
}

// ActiveEnv returns the active account (or nil if none logged in), its isolated HOME directory,
// and the isolated subprocess environment slice.
func (m *Manager) ActiveEnv() (*Account, string, []string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.activeAccountID != "" {
		if acct, ok := m.byID[m.activeAccountID]; ok {
			cp := *acct
			home := m.accountHomePath(acct.ID)
			return &cp, home, BuildIsolatedEnv(home)
		}
	}
	return nil, m.guestHome, BuildIsolatedEnv(m.guestHome)
}

// AccountEnv returns the isolated HOME directory and env slice for accountID.
func (m *Manager) AccountEnv(accountID string) (string, []string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.byID[accountID]; !ok {
		return "", nil, false
	}
	home := m.accountHomePath(accountID)
	return home, BuildIsolatedEnv(home), true
}

// Get returns a copy of the Account record and its isolated home directory.
func (m *Manager) Get(accountID string) (*Account, string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	acct, ok := m.byID[accountID]
	if !ok {
		return nil, "", false
	}
	cp := *acct
	return &cp, m.accountHomePath(acct.ID), true
}

// List returns copies of all registered accounts and the active account ID.
func (m *Manager) List() ([]Account, string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Account, 0, len(m.accounts))
	for _, a := range m.accounts {
		out = append(out, *a)
	}
	return out, m.activeAccountID
}

// SetActive sets accountID as the active account and returns its metadata and isolated environment.
func (m *Manager) SetActive(accountID string) (*Account, string, []string, error) {
	id := strings.TrimSpace(accountID)
	m.mu.Lock()
	defer m.mu.Unlock()

	acct, ok := m.byID[id]
	if !ok {
		return nil, "", nil, fmt.Errorf("account %q not found", id)
	}
	home := m.accountHomePath(id)
	if err := EnsureHomeDirs(home); err != nil {
		return nil, "", nil, err
	}
	m.activeAccountID = id
	acct.LastUsedAt = time.Now().UTC()
	if err := m.saveStoreLocked(); err != nil {
		return nil, "", nil, err
	}
	cp := *acct
	return &cp, home, BuildIsolatedEnv(home), nil
}

// UpdateLabel updates the user-defined display label for accountID.
func (m *Manager) UpdateLabel(accountID, label string) (*Account, error) {
	id := strings.TrimSpace(accountID)
	m.mu.Lock()
	defer m.mu.Unlock()

	acct, ok := m.byID[id]
	if !ok {
		return nil, fmt.Errorf("account %q not found", id)
	}
	acct.Label = strings.TrimSpace(label)
	if err := m.saveStoreLocked(); err != nil {
		return nil, err
	}
	cp := *acct
	return &cp, nil
}

// UpdateTier caches the discovered subscription tier on the account metadata.
func (m *Manager) UpdateTier(accountID, tierID, tierName string) {
	id := strings.TrimSpace(accountID)
	tierID = strings.TrimSpace(tierID)
	tierName = strings.TrimSpace(tierName)
	if id == "" || (tierID == "" && tierName == "") {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	acct, ok := m.byID[id]
	if !ok {
		return
	}
	if acct.TierID == tierID && acct.TierName == tierName {
		return
	}
	if tierID != "" {
		acct.TierID = tierID
	}
	if tierName != "" {
		acct.TierName = tierName
	}
	_ = m.saveStoreLocked()
}

// Remove signs out (best-effort) and permanently deletes an isolated account profile.
// Returns whether the removed account was active, along with the next active account/home/env.
func (m *Manager) Remove(ctx context.Context, accountID string) (bool, *Account, string, []string, error) {
	id := strings.TrimSpace(accountID)
	m.mu.Lock()
	idx := -1
	for i, a := range m.accounts {
		if a.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return false, nil, "", nil, fmt.Errorf("account %q not found", id)
	}
	home := m.accountHomePath(id)
	wasActive := m.activeAccountID == id
	m.accounts = append(m.accounts[:idx], m.accounts[idx+1:]...)
	delete(m.byID, id)

	var nextAcct *Account
	var nextHome string
	if wasActive {
		if len(m.accounts) > 0 {
			m.activeAccountID = m.accounts[0].ID
			m.accounts[0].LastUsedAt = time.Now().UTC()
			cp := *m.accounts[0]
			nextAcct = &cp
			nextHome = m.accountHomePath(cp.ID)
		} else {
			m.activeAccountID = ""
			nextHome = m.guestHome
		}
	} else if m.activeAccountID != "" {
		if cur, ok := m.byID[m.activeAccountID]; ok {
			cp := *cur
			nextAcct = &cp
			nextHome = m.accountHomePath(cp.ID)
		}
	} else {
		nextHome = m.guestHome
	}

	agyBin := m.agyBin
	logoutArgs := append([]string(nil), m.logoutArgs...)
	if err := m.saveStoreLocked(); err != nil {
		m.mu.Unlock()
		return wasActive, nil, "", nil, err
	}
	m.mu.Unlock()

	// Best-effort isolated logout before removing files.
	if agyBin != "" && len(logoutArgs) > 0 {
		logoutCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		cmd := exec.CommandContext(logoutCtx, agyBin, logoutArgs...)
		cmd.Env = BuildIsolatedEnv(home)
		_ = cmd.Run()
		cancel()
	}
	_ = os.RemoveAll(home)

	return wasActive, nextAcct, nextHome, BuildIsolatedEnv(nextHome), nil
}

// Close cancels all in-flight OAuth login subprocesses and removes their staging directories.
func (m *Manager) Close() {
	m.flowsMu.Lock()
	ids := make([]string, 0, len(m.flows))
	for id := range m.flows {
		ids = append(ids, id)
	}
	m.flowsMu.Unlock()
	for _, id := range ids {
		m.CancelLogin(id)
	}
}

func randomHexID(prefix string, numBytes int) string {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(b)
}

func moveDirOrCopy(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyDirRecursive(src, dst); err != nil {
		return err
	}
	return os.RemoveAll(src)
}

func copyDirRecursive(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		return copyFileAtomic(path, target, info.Mode().Perm())
	})
}

func copyFileAtomic(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
