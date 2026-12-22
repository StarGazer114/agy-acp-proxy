package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func defaultWorkspaceForProbe() string {
	if d := strings.TrimSpace(os.TempDir()); d != "" {
		return d
	}
	return "/tmp"
}

// Client manages a multiplexed JSON-RPC 2.0 stdio connection to a local `agy acp` process.
type Client struct {
	binPath      string
	baseArgs     []string
	workDir      string
	isolatedHome string
	subprocEnv   []string
	isAgyCLI     bool
	debug        bool
	reloadMu     sync.Mutex
	connMu     sync.Mutex
	writeMu    sync.Mutex
	stateMu    sync.RWMutex
	nextID     int64
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	doneCh     chan struct{}
	connected    bool
	agentInfo    AgentInfo
	catalog      ModelCatalog
	supportsFork bool

	pendingMu sync.Mutex
	pending   map[string]chan RPCMessage

	updatesMu sync.RWMutex
	updates   map[string]func(SessionUpdatePayload)

	policyMu       sync.RWMutex
	sessionModes   map[string]string
	deleteHookMu   sync.RWMutex
	deleteHook     func(ctx context.Context, sessionIDs []string) error
	stderrRingMu   sync.Mutex
	stderrRing     []string
	closing        bool
}

// NewAgyClient constructs an ACP client targeting `<binPath> acp [extraArgs...]`.
func NewAgyClient(binPath string, extraArgs []string, debug bool) *Client {
	args := make([]string, 0, 1+len(extraArgs))
	args = append(args, "acp")
	args = append(args, extraArgs...)
	c := NewCustomClient(binPath, args, debug)
	c.isAgyCLI = true
	return c
}

// NewCustomClient constructs an ACP client with explicit command arguments (useful for tests).
func NewCustomClient(binPath string, args []string, debug bool) *Client {
	copied := make([]string, len(args))
	copy(copied, args)
	return &Client{
		binPath:      binPath,
		baseArgs:     copied,
		debug:        debug,
		pending:      map[string]chan RPCMessage{},
		updates:      map[string]func(SessionUpdatePayload){},
		sessionModes: map[string]string{},
	}
}

// SetWorkDir sets the working directory for the `agy acp` subprocess and model probe sessions.
func (c *Client) SetWorkDir(dir string) {
	c.connMu.Lock()
	c.workDir = strings.TrimSpace(dir)
	c.connMu.Unlock()
}

// SetIsolatedHome configures the isolated HOME directory and environment passed to `agy` subprocesses.
func (c *Client) SetIsolatedHome(homeDir string, env []string) {
	c.connMu.Lock()
	c.isolatedHome = strings.TrimSpace(homeDir)
	if len(env) > 0 {
		c.subprocEnv = append([]string(nil), env...)
	} else {
		c.subprocEnv = nil
	}
	c.connMu.Unlock()
}

// IsAuthRequiredError reports whether an ACP RPC error indicates no account is signed in.
func IsAuthRequiredError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "authentication required") || strings.Contains(msg, "(-32000)")
}

// IsQuotaExhaustedError reports whether an ACP error indicates an upstream HTTP 429 / quota / rate-limit exhaustion.
func IsQuotaExhaustedError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if IsAuthRequiredError(err) {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"resource_exhausted",
		"resource exhausted",
		"too many requests",
		"quota exceeded",
		"quota exhausted",
		"quota limit",
		"insufficient quota",
		"out of quota",
		"usage limit",
		"weekly limit",
		"5-hour limit",
		"5h limit",
		"rate limit",
		"ratelimit",
		"capacity exhausted",
		"model_capacity_exhausted",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return containsIsolatedCode429(msg)
}

func containsIsolatedCode429(s string) bool {
	for i := 0; i <= len(s)-3; i++ {
		if s[i] == '4' && s[i+1] == '2' && s[i+2] == '9' {
			prevIsDigit := i > 0 && s[i-1] >= '0' && s[i-1] <= '9'
			nextIsDigit := i+3 < len(s) && s[i+3] >= '0' && s[i+3] <= '9'
			if !prevIsDigit && !nextIsDigit {
				return true
			}
		}
	}
	return false
}

func hasGeminiDirFlag(args []string) bool {
	for _, a := range args {
		if a == "--gemini-dir" || a == "--gemini_dir" ||
			strings.HasPrefix(a, "--gemini-dir=") || strings.HasPrefix(a, "--gemini_dir=") {
			return true
		}
	}
	return false
}

func (c *Client) probeWorkspace() string {
	c.connMu.Lock()
	dir := c.workDir
	c.connMu.Unlock()
	if dir != "" {
		return dir
	}
	return defaultWorkspaceForProbe()
}

// EnsureConnected starts `agy acp` and completes the `initialize` handshake if not already connected.
func (c *Client) EnsureConnected(ctx context.Context) error {
	c.connMu.Lock()
	defer c.connMu.Unlock()

	if c.isAliveLocked() {
		return nil
	}
	if c.closing {
		return fmt.Errorf("acp client is shutting down")
	}
	return c.startLocked(ctx)
}

func (c *Client) isAliveLocked() bool {
	if !c.connected || c.doneCh == nil {
		return false
	}
	select {
	case <-c.doneCh:
		c.connected = false
		return false
	default:
		return true
	}
}

func (c *Client) startLocked(ctx context.Context) error {
	args := append([]string(nil), c.baseArgs...)
	if c.isAgyCLI && c.isolatedHome != "" && !hasGeminiDirFlag(args) {
		args = append(args, "--gemini-dir", filepath.Join(c.isolatedHome, ".gemini"))
	}
	cmd := exec.Command(c.binPath, args...)
	if c.workDir != "" {
		cmd.Dir = c.workDir
	}
	if len(c.subprocEnv) > 0 {
		cmd.Env = append([]string(nil), c.subprocEnv...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("open acp stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return fmt.Errorf("open acp stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return fmt.Errorf("open acp stderr: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s %v: %w", c.binPath, c.baseArgs, err)
	}

	c.cmd = cmd
	c.writeMu.Lock()
	c.stdin = stdin
	c.writeMu.Unlock()
	c.doneCh = make(chan struct{})
	c.connected = true

	go c.readStderr(stderr)
	go c.readLoop(stdout, cmd, c.doneCh)

	initParams := InitializeParams{
		ProtocolVersion:    1,
		ClientCapabilities: map[string]interface{}{},
	}
	var initRes InitializeResult
	if err := c.call(ctx, "initialize", initParams, &initRes); err != nil {
		c.terminateLocked()
		return fmt.Errorf("acp initialize failed (%s): %w", c.recentStderr(), err)
	}

	c.stateMu.Lock()
	c.agentInfo = initRes.AgentInfo
	c.supportsFork = detectForkCapability(initRes.AgentCapabilities)
	c.stateMu.Unlock()

	if c.debug {
		log.Printf("[acp] connected: %s %s (protocol v%d)", initRes.AgentInfo.Name, initRes.AgentInfo.Version, initRes.ProtocolVersion)
	}
	return nil
}

func (c *Client) terminateLocked() {
	c.connected = false
	c.writeMu.Lock()
	stdin := c.stdin
	c.stdin = nil
	c.writeMu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
}

// Reload terminates the current `agy acp` subprocess, clears cached account/model state,
// and starts a fresh subprocess so newly switched CLI OAuth credentials take effect immediately.
func (c *Client) Reload(ctx context.Context) error {
	c.reloadMu.Lock()
	defer c.reloadMu.Unlock()
	return c.reloadLocked(ctx)
}

// SwitchHome updates the isolated HOME/environment for the `agy acp` subprocess and restarts it.
func (c *Client) SwitchHome(ctx context.Context, homeDir string, env []string) error {
	c.reloadMu.Lock()
	defer c.reloadMu.Unlock()

	c.connMu.Lock()
	c.isolatedHome = strings.TrimSpace(homeDir)
	if len(env) > 0 {
		c.subprocEnv = append([]string(nil), env...)
	} else {
		c.subprocEnv = nil
	}
	c.connMu.Unlock()

	return c.reloadLocked(ctx)
}

func (c *Client) reloadLocked(ctx context.Context) error {
	c.connMu.Lock()
	if c.closing {
		c.connMu.Unlock()
		return fmt.Errorf("acp client is shutting down")
	}
	oldCmd := c.cmd
	oldDoneCh := c.doneCh
	c.writeMu.Lock()
	oldStdin := c.stdin
	c.stdin = nil
	c.writeMu.Unlock()
	c.cmd = nil
	c.doneCh = nil
	c.connected = false
	c.connMu.Unlock()

	if oldStdin != nil {
		_ = oldStdin.Close()
	}

	if oldCmd != nil && oldCmd.Process != nil && oldDoneCh != nil {
		select {
		case <-oldDoneCh:
		case <-time.After(2 * time.Second):
			_ = oldCmd.Process.Kill()
			<-oldDoneCh
		}
	}

	c.policyMu.Lock()
	c.sessionModes = map[string]string{}
	c.policyMu.Unlock()

	c.stateMu.Lock()
	c.catalog = ModelCatalog{}
	c.agentInfo = AgentInfo{}
	c.supportsFork = false
	c.stateMu.Unlock()

	c.stderrRingMu.Lock()
	c.stderrRing = nil
	c.stderrRingMu.Unlock()

	c.connMu.Lock()
	defer c.connMu.Unlock()
	if c.closing {
		return fmt.Errorf("acp client is shutting down")
	}
	if c.isAliveLocked() {
		return nil
	}
	return c.startLocked(ctx)
}

// Close terminates the underlying ACP process and fails any pending requests.
func (c *Client) Close() error {
	c.connMu.Lock()
	c.closing = true
	doneCh := c.doneCh
	cmd := c.cmd
	c.writeMu.Lock()
	stdin := c.stdin
	c.stdin = nil
	c.writeMu.Unlock()
	c.connected = false
	c.connMu.Unlock()

	if stdin != nil {
		_ = stdin.Close()
	}

	if cmd != nil && cmd.Process != nil && doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-doneCh
		}
	}
	return nil
}

// Status returns connection status, server info, and cached model catalog snapshot.
func (c *Client) Status() (bool, AgentInfo, ModelCatalog) {
	c.connMu.Lock()
	alive := c.isAliveLocked()
	c.connMu.Unlock()

	c.stateMu.RLock()
	info := c.agentInfo
	cat := c.cloneCatalogLocked()
	c.stateMu.RUnlock()
	return alive, info, cat
}

func (c *Client) cloneCatalogLocked() ModelCatalog {
	out := ModelCatalog{
		DefaultModelID:     c.catalog.DefaultModelID,
		DefaultBaseModelID: c.catalog.DefaultBaseModelID,
		BaseModels:         map[string]bool{},
		ThoughtLevels:      map[string]bool{},
		BaseSpecs:          map[string]BaseModelSpec{},
		VariantToBase:      map[string]VariantRef{},
	}
	if c.catalog.Tier != nil {
		tierCopy := *c.catalog.Tier
		out.Tier = &tierCopy
	}
	if len(c.catalog.AvailableModels) > 0 {
		out.AvailableModels = make([]ModelInfo, len(c.catalog.AvailableModels))
		copy(out.AvailableModels, c.catalog.AvailableModels)
	}
	if len(c.catalog.BaseModelList) > 0 {
		out.BaseModelList = make([]ConfigOptionEntry, len(c.catalog.BaseModelList))
		copy(out.BaseModelList, c.catalog.BaseModelList)
	}
	if len(c.catalog.ThoughtLevelList) > 0 {
		out.ThoughtLevelList = make([]ConfigOptionEntry, len(c.catalog.ThoughtLevelList))
		copy(out.ThoughtLevelList, c.catalog.ThoughtLevelList)
	}
	for k, v := range c.catalog.BaseModels {
		out.BaseModels[k] = v
	}
	for k, v := range c.catalog.ThoughtLevels {
		out.ThoughtLevels[k] = v
	}
	if len(c.catalog.ExposedModels) > 0 {
		out.ExposedModels = make([]BaseModelSpec, len(c.catalog.ExposedModels))
		for i, sp := range c.catalog.ExposedModels {
			out.ExposedModels[i] = cloneBaseModelSpec(sp)
		}
	}
	for k, sp := range c.catalog.BaseSpecs {
		out.BaseSpecs[k] = cloneBaseModelSpec(sp)
	}
	for k, ref := range c.catalog.VariantToBase {
		out.VariantToBase[k] = ref
	}
	return out
}

func cloneBaseModelSpec(sp BaseModelSpec) BaseModelSpec {
	cp := BaseModelSpec{
		ID:            sp.ID,
		Name:          sp.Name,
		DirectModelID: sp.DirectModelID,
	}
	if len(sp.Variants) > 0 {
		cp.Variants = make(map[string]string, len(sp.Variants))
		for k, v := range sp.Variants {
			cp.Variants[k] = v
		}
	}
	if len(sp.SupportedLevels) > 0 {
		cp.SupportedLevels = make([]string, len(sp.SupportedLevels))
		copy(cp.SupportedLevels, sp.SupportedLevels)
	}
	return cp
}

// ListModels returns available models from cache, probing a transient ACP session if empty.
func (c *Client) ListModels(ctx context.Context) (ModelCatalog, error) {
	if err := c.EnsureConnected(ctx); err != nil {
		return ModelCatalog{}, err
	}
	c.stateMu.RLock()
	hasModels := len(c.catalog.AvailableModels) > 0
	cat := c.cloneCatalogLocked()
	c.stateMu.RUnlock()
	if hasModels {
		return cat, nil
	}

	res, err := c.NewSession(ctx, c.probeWorkspace(), "", "gateway")
	if err != nil {
		return ModelCatalog{}, err
	}
	// Close transient probe session cleanly on a detached short timeout and delete it from CLI storage.
	probeSID := res.SessionID
	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = c.CloseSession(closeCtx, probeSID)
	cancel()
	if probeSID != "" {
		go func(sid string) {
			delCtx, delCancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer delCancel()
			_ = c.DeletePersistedSessions(delCtx, []string{sid})
		}(probeSID)
	}

	c.stateMu.RLock()
	cat = c.cloneCatalogLocked()
	c.stateMu.RUnlock()
	return cat, nil
}

// SetSessionPolicy records whether a session runs in `gateway` or `agent` mode for permission callbacks.
func (c *Client) SetSessionPolicy(sessionID, mode string) {
	c.policyMu.Lock()
	c.sessionModes[sessionID] = mode
	c.policyMu.Unlock()
}

func (c *Client) deleteSessionPolicy(sessionID string) {
	c.policyMu.Lock()
	delete(c.sessionModes, sessionID)
	c.policyMu.Unlock()
}

func (c *Client) getSessionPolicy(sessionID string) string {
	c.policyMu.RLock()
	mode := c.sessionModes[sessionID]
	c.policyMu.RUnlock()
	if mode == "" {
		return "gateway"
	}
	return mode
}

func buildSystemPromptMeta(systemPrompt string) *SessionMeta {
	if strings.TrimSpace(systemPrompt) == "" {
		return nil
	}
	return &SessionMeta{
		Antigravity: &AntigravityConfigMeta{
			SystemPrompt: &SystemPromptMeta{
				Append: systemPrompt,
			},
		},
	}
}

// NewSession calls `session/new` and records its mode policy and model catalog.
func (c *Client) NewSession(ctx context.Context, cwd, systemPrompt, mode string) (*SessionNewResult, error) {
	if err := c.EnsureConnected(ctx); err != nil {
		return nil, err
	}
	params := SessionNewParams{
		Cwd:        cwd,
		MCPServers: []interface{}{},
		Meta:       buildSystemPromptMeta(systemPrompt),
	}
	var res SessionNewResult
	if err := c.call(ctx, "session/new", params, &res); err != nil {
		return nil, err
	}
	c.SetSessionPolicy(res.SessionID, mode)
	c.stateMu.Lock()
	c.catalog.UpdateFromSession(&res)
	c.stateMu.Unlock()
	return &res, nil
}

// ResumeSession calls `session/resume` to reactivate an existing persisted session,
// re-applying `_meta.antigravity.systemPrompt.append` so upstream keeps the exact
// system prompt and Prompt KV Cache prefix intact across restarts/idle closes.
func (c *Client) ResumeSession(ctx context.Context, sessionID, cwd, systemPrompt, mode string) (*SessionNewResult, error) {
	if err := c.EnsureConnected(ctx); err != nil {
		return nil, err
	}
	params := SessionResumeParams{
		SessionID:  sessionID,
		Cwd:        cwd,
		MCPServers: []interface{}{},
		Meta:       buildSystemPromptMeta(systemPrompt),
	}
	var res SessionNewResult
	if err := c.call(ctx, "session/resume", params, &res); err != nil {
		return nil, err
	}
	c.SetSessionPolicy(res.SessionID, mode)
	c.stateMu.Lock()
	c.catalog.UpdateFromSession(&res)
	c.stateMu.Unlock()
	return &res, nil
}

// SupportsFork reports whether the connected ACP server advertised `sessionCapabilities.fork`.
func (c *Client) SupportsFork() bool {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	return c.supportsFork
}

func detectForkCapability(caps map[string]interface{}) bool {
	if len(caps) == 0 {
		return false
	}
	for _, key := range []string{"sessionCapabilities", "session_capabilities"} {
		raw, ok := caps[key]
		if !ok || raw == nil {
			continue
		}
		m, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		if v, exists := m["fork"]; exists && v != nil {
			if b, isBool := v.(bool); isBool {
				return b
			}
			return true
		}
	}
	return false
}

// ForkSession calls `session/fork` to branch an existing session (open or closed) into a new session ID,
// re-applying `_meta.antigravity.systemPrompt.append` so forked branches preserve the system prompt.
func (c *Client) ForkSession(ctx context.Context, sessionID, cwd, systemPrompt, mode string) (*SessionNewResult, error) {
	if err := c.EnsureConnected(ctx); err != nil {
		return nil, err
	}
	params := SessionForkParams{
		SessionID:  sessionID,
		Cwd:        cwd,
		MCPServers: []interface{}{},
		Meta:       buildSystemPromptMeta(systemPrompt),
	}
	var res SessionNewResult
	if err := c.call(ctx, "session/fork", params, &res); err != nil {
		return nil, err
	}
	c.SetSessionPolicy(res.SessionID, mode)
	c.stateMu.Lock()
	c.catalog.UpdateFromSession(&res)
	c.stateMu.Unlock()
	return &res, nil
}

// CloseSession closes an open session on the ACP server.
func (c *Client) CloseSession(ctx context.Context, sessionID string) error {
	c.deleteSessionPolicy(sessionID)
	c.connMu.Lock()
	alive := c.isAliveLocked()
	c.connMu.Unlock()
	if !alive {
		return nil
	}
	var ignored interface{}
	return c.call(ctx, "session/close", SessionIDParams{SessionID: sessionID}, &ignored)
}

// SetDeletePersistedHook overrides persisted CLI conversation deletion (primarily for tests).
func (c *Client) SetDeletePersistedHook(fn func(ctx context.Context, sessionIDs []string) error) {
	c.deleteHookMu.Lock()
	c.deleteHook = fn
	c.deleteHookMu.Unlock()
}

// DeletePersistedSessions permanently deletes the specified gateway-owned conversation IDs
// from the currently configured isolated `agy` storage via `agy conversations clean --yes <id...>`.
func (c *Client) DeletePersistedSessions(ctx context.Context, sessionIDs []string) error {
	c.connMu.Lock()
	env := append([]string(nil), c.subprocEnv...)
	c.connMu.Unlock()
	return c.DeletePersistedSessionsWithEnv(ctx, env, sessionIDs)
}

// DeletePersistedSessionsWithEnv permanently deletes gateway-owned conversation IDs
// inside a specific isolated account environment.
func (c *Client) DeletePersistedSessionsWithEnv(ctx context.Context, env []string, sessionIDs []string) error {
	unique := make([]string, 0, len(sessionIDs))
	seen := make(map[string]bool, len(sessionIDs))
	for _, raw := range sessionIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return nil
	}

	c.deleteHookMu.RLock()
	hook := c.deleteHook
	c.deleteHookMu.RUnlock()
	if hook != nil {
		return hook(ctx, unique)
	}
	if !c.isAgyCLI || strings.TrimSpace(c.binPath) == "" {
		return nil
	}

	// Fast path: delete all IDs in a single CLI invocation.
	if err := c.runCleanCommand(ctx, unique, env); err == nil {
		return nil
	} else if len(unique) == 1 {
		if isConversationNotFoundErr(err) {
			return nil
		}
		return err
	}

	// Fallback: `agy conversations clean` aborts the whole batch if any single ID is already gone;
	// retry individually so every remaining existing conversation is still cleaned up.
	var firstErr error
	for _, id := range unique {
		if err := c.runCleanCommand(ctx, []string{id}, env); err != nil && !isConversationNotFoundErr(err) {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (c *Client) runCleanCommand(ctx context.Context, ids []string, env []string) error {
	args := make([]string, 0, 3+len(ids))
	args = append(args, "conversations", "clean", "--yes")
	args = append(args, ids...)
	cmd := exec.CommandContext(ctx, c.binPath, args...)
	if len(env) > 0 {
		cmd.Env = append([]string(nil), env...)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("agy conversations clean failed: %w (%s)", err, msg)
		}
		return fmt.Errorf("agy conversations clean failed: %w", err)
	}
	return nil
}

func isConversationNotFoundErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "not found")
}

// SetModel calls `session/set_model`.
func (c *Client) SetModel(ctx context.Context, sessionID, modelID string) error {
	var ignored interface{}
	return c.call(ctx, "session/set_model", SetModelParams{
		SessionID: sessionID,
		ModelID:   modelID,
	}, &ignored)
}

// SetConfigOption calls `session/set_config_option`.
func (c *Client) SetConfigOption(ctx context.Context, sessionID, configID, value string) (*SetConfigOptionResult, error) {
	var res SetConfigOptionResult
	if err := c.call(ctx, "session/set_config_option", SetConfigOptionParams{
		SessionID: sessionID,
		ConfigID:  configID,
		Value:     value,
	}, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ApplyModelAndConfig applies ACP mode, model selection, and reasoning effort to an active session.
func (c *Client) ApplyModelAndConfig(ctx context.Context, sessionID, requestedModel, reasoningEffort, mode string) error {
	c.SetSessionPolicy(sessionID, mode)

	targetACPMode := "default"
	if mode == "agent" {
		targetACPMode = "auto"
	}
	if _, err := c.SetConfigOption(ctx, sessionID, "mode", targetACPMode); err != nil && c.debug {
		log.Printf("[acp] warning: failed to set mode=%s on %s: %v", targetACPMode, sessionID, err)
	}

	c.stateMu.RLock()
	spec, hasSpec := c.catalog.BaseSpecs[requestedModel]
	_, isVariant := c.catalog.VariantToBase[requestedModel]
	isBaseModel := c.catalog.BaseModels[requestedModel]
	c.stateMu.RUnlock()

	// If requestedModel is a concrete upstream model (either a thinking-level variant or a direct
	// non-variant model), select it directly via `session/set_model`.
	useBaseConfigOption := isBaseModel && !isVariant && (!hasSpec || spec.DirectModelID == "")

	if requestedModel != "" {
		if useBaseConfigOption {
			if _, err := c.SetConfigOption(ctx, sessionID, "model", requestedModel); err != nil {
				return fmt.Errorf("set base model %q: %w", requestedModel, err)
			}
		} else {
			if err := c.SetModel(ctx, sessionID, requestedModel); err != nil {
				return fmt.Errorf("set model %q: %w", requestedModel, err)
			}
		}
	}

	if effort := strings.ToLower(strings.TrimSpace(reasoningEffort)); effort != "" {
		if _, err := c.SetConfigOption(ctx, sessionID, "thought_level", effort); err != nil {
			return fmt.Errorf("set thought_level %q: %w", effort, err)
		}
	}
	return nil
}

// PromptStream submits `session/prompt`, delivers incremental `session/update` notifications to onUpdate,
// and cancels upstream generation if ctx is cancelled.
func (c *Client) PromptStream(ctx context.Context, sessionID string, blocks []PromptBlock, onUpdate func(SessionUpdatePayload)) (*SessionPromptResult, error) {
	if err := c.EnsureConnected(ctx); err != nil {
		return nil, err
	}

	if onUpdate != nil {
		c.updatesMu.Lock()
		c.updates[sessionID] = onUpdate
		c.updatesMu.Unlock()
		defer func() {
			c.updatesMu.Lock()
			delete(c.updates, sessionID)
			c.updatesMu.Unlock()
		}()
	}

	reqID := strconv.FormatInt(atomic.AddInt64(&c.nextID, 1), 10)
	respCh := make(chan RPCMessage, 1)
	c.pendingMu.Lock()
	c.pending[reqID] = respCh
	c.pendingMu.Unlock()
	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, reqID)
		c.pendingMu.Unlock()
	}()

	req := RPCMessage{
		JSONRPC: "2.0",
		ID:      json.RawMessage(reqID),
		Method:  "session/prompt",
	}
	rawParams, err := json.Marshal(SessionPromptParams{
		SessionID: sessionID,
		Prompt:    blocks,
	})
	if err != nil {
		return nil, err
	}
	req.Params = rawParams

	if err := c.sendMessage(req); err != nil {
		return nil, err
	}

	select {
	case msg, ok := <-respCh:
		if !ok {
			return nil, fmt.Errorf("acp connection closed during prompt (%s)", c.recentStderr())
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("acp session/prompt error (%d): %s", msg.Error.Code, msg.Error.Message)
		}
		var res SessionPromptResult
		if len(msg.Result) > 0 {
			if err := json.Unmarshal(msg.Result, &res); err != nil {
				return nil, fmt.Errorf("decode session/prompt result: %w", err)
			}
		}
		return &res, nil

	case <-ctx.Done():
		_ = c.notify("session/cancel", SessionIDParams{SessionID: sessionID})
		select {
		case <-respCh:
		case <-time.After(3 * time.Second):
		}
		return nil, ctx.Err()
	}
}

func (c *Client) call(ctx context.Context, method string, params interface{}, out interface{}) error {
	reqID := strconv.FormatInt(atomic.AddInt64(&c.nextID, 1), 10)
	respCh := make(chan RPCMessage, 1)

	c.pendingMu.Lock()
	c.pending[reqID] = respCh
	c.pendingMu.Unlock()
	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, reqID)
		c.pendingMu.Unlock()
	}()

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}

	if err := c.sendMessage(RPCMessage{
		JSONRPC: "2.0",
		ID:      json.RawMessage(reqID),
		Method:  method,
		Params:  rawParams,
	}); err != nil {
		return err
	}

	select {
	case msg, ok := <-respCh:
		if !ok {
			return fmt.Errorf("acp connection closed while waiting for %s (%s)", method, c.recentStderr())
		}
		if msg.Error != nil {
			return fmt.Errorf("acp %s error (%d): %s", method, msg.Error.Code, msg.Error.Message)
		}
		if out != nil && len(msg.Result) > 0 {
			if err := json.Unmarshal(msg.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) notify(method string, params interface{}) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	return c.sendMessage(RPCMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	})
}

func (c *Client) sendMessage(msg RPCMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.stdin == nil {
		return fmt.Errorf("acp stdin not available")
	}
	if c.debug && msg.Method != "" {
		log.Printf("[acp ->] %s", string(data))
	}
	if _, err := c.stdin.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write acp stdin: %w", err)
	}
	return nil
}

func (c *Client) readLoop(stdout io.ReadCloser, cmd *exec.Cmd, doneCh chan struct{}) {
	defer func() {
		_ = stdout.Close()
		_ = cmd.Wait()
		c.failAllPending()
		c.connMu.Lock()
		if c.doneCh == doneCh {
			c.connected = false
		}
		c.connMu.Unlock()
		close(doneCh)
	}()

	reader := bufio.NewReaderSize(stdout, 64*1024)
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			if c.debug {
				log.Printf("[acp <-] %s", truncateForLog(trimmed, 600))
			}
			var msg RPCMessage
			if uErr := json.Unmarshal(trimmed, &msg); uErr != nil {
				if c.debug {
					log.Printf("[acp] invalid json frame: %v", uErr)
				}
			} else {
				c.dispatchMessage(msg)
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && c.debug {
				log.Printf("[acp] stdout read ended: %v", err)
			}
			return
		}
	}
}

func (c *Client) dispatchMessage(msg RPCMessage) {
	hasID := len(bytes.TrimSpace(msg.ID)) > 0 && string(bytes.TrimSpace(msg.ID)) != "null"

	// Server-to-client request (bidirectional, e.g., session/request_permission).
	if msg.Method != "" && hasID {
		go c.handleServerRequest(msg)
		return
	}

	// Notification (e.g., session/update).
	if msg.Method != "" {
		if msg.Method == "session/update" {
			var params SessionUpdateParams
			if err := json.Unmarshal(msg.Params, &params); err == nil {
				c.updatesMu.RLock()
				cb := c.updates[params.SessionID]
				c.updatesMu.RUnlock()
				if cb != nil {
					cb(params.Update)
				}
			}
		}
		return
	}

	// Response to a client request.
	if hasID {
		key := normalizeRPCID(msg.ID)
		c.pendingMu.Lock()
		ch := c.pending[key]
		c.pendingMu.Unlock()
		if ch != nil {
			select {
			case ch <- msg:
			default:
			}
		}
	}
}

func (c *Client) handleServerRequest(msg RPCMessage) {
	if msg.Method == "session/request_permission" {
		var params PermissionRequestParams
		_ = json.Unmarshal(msg.Params, &params)
		outcome := c.decidePermission(params)
		resBytes, _ := json.Marshal(PermissionResponseResult{Outcome: outcome})
		_ = c.sendMessage(RPCMessage{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Result:  resBytes,
		})
		return
	}

	_ = c.sendMessage(RPCMessage{
		JSONRPC: "2.0",
		ID:      msg.ID,
		Error: &RPCError{
			Code:    -32601,
			Message: fmt.Sprintf("method %q not implemented by proxy", msg.Method),
		},
	})
}

func (c *Client) decidePermission(params PermissionRequestParams) PermissionOutcome {
	mode := c.getSessionPolicy(params.SessionID)
	if mode == "agent" {
		for _, kind := range []string{"allow_once", "allow_always"} {
			for _, opt := range params.Options {
				if opt.Kind == kind || strings.Contains(strings.ToLower(opt.OptionID), kind) {
					return PermissionOutcome{Outcome: "selected", OptionID: opt.OptionID}
				}
			}
		}
		if len(params.Options) > 0 {
			return PermissionOutcome{Outcome: "selected", OptionID: params.Options[0].OptionID}
		}
		return PermissionOutcome{Outcome: "cancelled"}
	}

	// Gateway mode: strictly reject workspace/tool permissions.
	for _, kind := range []string{"reject_once", "reject_always"} {
		for _, opt := range params.Options {
			if opt.Kind == kind || strings.Contains(strings.ToLower(opt.OptionID), kind) {
				return PermissionOutcome{Outcome: "selected", OptionID: opt.OptionID}
			}
		}
	}
	for _, opt := range params.Options {
		lower := strings.ToLower(opt.OptionID + " " + opt.Kind + " " + opt.Name)
		if strings.Contains(lower, "reject") || strings.Contains(lower, "deny") || strings.Contains(lower, "cancel") {
			return PermissionOutcome{Outcome: "selected", OptionID: opt.OptionID}
		}
	}
	return PermissionOutcome{Outcome: "cancelled"}
}

func (c *Client) failAllPending() {
	c.pendingMu.Lock()
	for k, ch := range c.pending {
		close(ch)
		delete(c.pending, k)
	}
	c.pendingMu.Unlock()
}

func (c *Client) readStderr(stderr io.ReadCloser) {
	defer stderr.Close()
	reader := bufio.NewReaderSize(stderr, 16*1024)
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			c.stderrRingMu.Lock()
			c.stderrRing = append(c.stderrRing, trimmed)
			if len(c.stderrRing) > 12 {
				c.stderrRing = c.stderrRing[len(c.stderrRing)-12:]
			}
			c.stderrRingMu.Unlock()
			if c.debug {
				log.Printf("[agy stderr] %s", trimmed)
			}
		}
		if err != nil {
			return
		}
	}
}

func (c *Client) recentStderr() string {
	c.stderrRingMu.Lock()
	defer c.stderrRingMu.Unlock()
	if len(c.stderrRing) == 0 {
		return "no stderr"
	}
	return strings.Join(c.stderrRing, " | ")
}

func normalizeRPCID(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	var s string
	if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
		return s
	}
	return trimmed
}

func truncateForLog(b []byte, limit int) string {
	if len(b) <= limit {
		return string(b)
	}
	return string(b[:limit]) + "...(truncated)"
}
