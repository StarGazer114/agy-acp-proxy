package config

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	ModeGateway = "gateway"
	ModeAgent   = "agent"

	ThinkingReasoningContent = "reasoning_content"
	ThinkingThinkTags        = "think_tags"
	ThinkingNone             = "none"

	DefaultConfigFileName   = "config.json"
)

var DefaultGatewayWorkspace = filepath.Join(os.TempDir(), "agy-acp-gateway-workspace")

// Config holds all runtime configuration options for agy-acp-proxy.
type Config struct {
	ListenAddr                  string            `json:"listen_addr"`
	APIKey                      string            `json:"api_key"`
	CORSAllowOrigin             string            `json:"cors_allow_origin"`
	WebUIEnabled                bool              `json:"webui_enabled"`
	WebUIBasePath               string            `json:"webui_base_path"`
	WebUIRequireAPIKey          bool              `json:"webui_require_api_key"`
	AgyBin                      string            `json:"agy_bin"`
	AgyExtraArgs                []string          `json:"agy_extra_args"`
	IsolatedDataDir             string            `json:"isolated_data_dir"`
	AutoFailover                bool              `json:"auto_failover"`
	AutoFailoverCooldownSeconds int               `json:"auto_failover_cooldown_seconds"`
	MinimalSystemPrompt         bool              `json:"minimal_system_prompt"`
	DefaultMode                 string            `json:"default_mode"`
	ThinkingFormat              string            `json:"thinking_format"`
	DefaultModel                string            `json:"default_model"`
	ModelAliases                map[string]string `json:"model_aliases"`
	StreamIncludeUsageByDefault bool              `json:"stream_include_usage_by_default"`
	WorkspaceDir                string            `json:"workspace_dir"`
	GatewayWorkspaceDir         string            `json:"gateway_workspace_dir"`
	SessionStorePath            string            `json:"session_store_path"`
	ForkCheckpoints             bool              `json:"fork_checkpoints"`
	CheckpointDepth             int               `json:"checkpoint_depth"`
	RPWarmRegen                 bool              `json:"rp_warm_regen"`
	RPTailEditContinuity        bool              `json:"rp_tail_edit_continuity"`
	RPSystemDriftDelta          bool              `json:"rp_system_drift_delta"`
	MaxOpenSessions             int               `json:"max_open_sessions"`
	IdleCloseTTLSeconds         int               `json:"idle_close_ttl_seconds"`
	SessionPersistTTLSeconds    int               `json:"session_persist_ttl_seconds"`
	JanitorIntervalSeconds      int               `json:"janitor_interval_seconds"`
	RecentRequestsLimit         int               `json:"recent_requests_limit"`
	RequestTimeoutSeconds       int               `json:"request_timeout_seconds"`
	PromptChunkMaxBytes         int               `json:"prompt_chunk_max_bytes"`
	SSEHeartbeatSeconds         int               `json:"sse_heartbeat_seconds"`
	QuotaCacheTTLSeconds        int               `json:"quota_cache_ttl_seconds"`
	Debug                       bool              `json:"debug"`

	// ConfigFilePath records the resolved JSON config path used at startup (or target for saving).
	ConfigFilePath string `json:"-"`
}

// DefaultConfig returns a Config populated with sensible defaults for every field.
func DefaultConfig() Config {
	return Config{
		ListenAddr:                  "127.0.0.1:8080",
		APIKey:                      "",
		CORSAllowOrigin:             "*",
		WebUIEnabled:                true,
		WebUIBasePath:               "/ui",
		WebUIRequireAPIKey:          true,
		AgyBin:                      "",
		AgyExtraArgs:                []string{},
		IsolatedDataDir:             "./agy-isolated",
		AutoFailover:                false,
		AutoFailoverCooldownSeconds: 300,
		MinimalSystemPrompt:         false,
		DefaultMode:                 ModeGateway,
		ThinkingFormat:              ThinkingReasoningContent,
		DefaultModel:                "",
		ModelAliases:                map[string]string{},
		StreamIncludeUsageByDefault: true,
		WorkspaceDir:                "",
		GatewayWorkspaceDir:         DefaultGatewayWorkspace,
		SessionStorePath:            "./sessions.json",
		ForkCheckpoints:             true,
		CheckpointDepth:             5,
		RPWarmRegen:                 false,
		RPTailEditContinuity:        false,
		RPSystemDriftDelta:          false,
		MaxOpenSessions:             64,
		IdleCloseTTLSeconds:         1800,
		SessionPersistTTLSeconds:    86400,
		JanitorIntervalSeconds:      60,
		RecentRequestsLimit:         2000,
		RequestTimeoutSeconds:       600,
		PromptChunkMaxBytes:         153600,
		SSEHeartbeatSeconds:         15,
		QuotaCacheTTLSeconds:        60,
		Debug:                       false,
		ConfigFilePath:              "./" + DefaultConfigFileName,
	}
}

// Load resolves configuration from JSON file, environment variables, and CLI flags.
// Auto-discovery checks --config / AGY_CONFIG, then ./config.json, then <exe_dir>/config.json.
// Precedence: CLI flags > environment variables > config file > defaults.
func Load(args []string) (Config, error) {
	cfg := DefaultConfig()

	explicitPath := strings.TrimSpace(os.Getenv("AGY_CONFIG"))
	if p := peekConfigFlag(args); p != "" {
		explicitPath = p
	}

	if explicitPath != "" {
		if err := loadJSONFile(explicitPath, &cfg); err != nil {
			return cfg, err
		}
		cfg.ConfigFilePath = explicitPath
	} else if discovered := discoverDefaultConfigFile(); discovered != "" {
		if err := loadJSONFile(discovered, &cfg); err != nil {
			return cfg, err
		}
		cfg.ConfigFilePath = discovered
	}

	applyEnv(&cfg)

	if err := parseFlags(args, &cfg); err != nil {
		return cfg, err
	}

	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func discoverDefaultConfigFile() string {
	local := "./" + DefaultConfigFileName
	if info, err := os.Stat(local); err == nil && !info.IsDir() {
		return local
	}
	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), DefaultConfigFileName)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

func peekConfigFlag(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--config" || arg == "-config" {
			if i+1 < len(args) {
				return args[i+1]
			}
		} else if strings.HasPrefix(arg, "--config=") {
			return strings.TrimPrefix(arg, "--config=")
		} else if strings.HasPrefix(arg, "-config=") {
			return strings.TrimPrefix(arg, "-config=")
		}
	}
	return ""
}

func loadJSONFile(path string, cfg *Config) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config file %s: %w", path, err)
	}
	cleaned := stripJSONComments(data)
	if err := json.Unmarshal(cleaned, cfg); err != nil {
		return fmt.Errorf("parse config file %s: %w", path, err)
	}
	return nil
}

// Save atomically writes cfg as formatted JSON to path.
func Save(path string, cfg Config) error {
	if strings.TrimSpace(path) == "" {
		return fmt.Errorf("config save path must not be empty")
	}
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create config directory %s: %w", dir, err)
		}
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// stripJSONComments removes `// ...` and `/* ... */` comments outside JSON string literals.
func stripJSONComments(src []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(src))
	inString := false
	escaped := false

	for i := 0; i < len(src); i++ {
		c := src[i]
		if inString {
			out.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}

		if c == '"' {
			inString = true
			out.WriteByte(c)
			continue
		}

		if c == '/' && i+1 < len(src) {
			next := src[i+1]
			if next == '/' {
				i += 2
				for i < len(src) && src[i] != '\n' {
					i++
				}
				if i < len(src) {
					out.WriteByte('\n')
				}
				continue
			}
			if next == '*' {
				i += 2
				for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
					if src[i] == '\n' {
						out.WriteByte('\n')
					}
					i++
				}
				i++ // skip closing '/'
				continue
			}
		}

		out.WriteByte(c)
	}
	return out.Bytes()
}

func applyEnv(cfg *Config) {
	if v := strings.TrimSpace(os.Getenv("AGY_LISTEN")); v != "" {
		cfg.ListenAddr = v
	}
	if v, ok := os.LookupEnv("AGY_API_KEY"); ok {
		cfg.APIKey = strings.TrimSpace(v)
	}
	if v := strings.TrimSpace(os.Getenv("AGY_CORS_ORIGIN")); v != "" {
		cfg.CORSAllowOrigin = v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_WEBUI")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.WebUIEnabled = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_WEBUI_PATH")); v != "" {
		cfg.WebUIBasePath = v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_WEBUI_REQUIRE_KEY")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.WebUIRequireAPIKey = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_BIN")); v != "" {
		cfg.AgyBin = v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_ISOLATED_DATA_DIR")); v != "" {
		cfg.IsolatedDataDir = v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_AUTO_FAILOVER")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.AutoFailover = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_AUTO_FAILOVER_COOLDOWN_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.AutoFailoverCooldownSeconds = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_MINIMAL_SYSTEM_PROMPT")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.MinimalSystemPrompt = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_MODE")); v != "" {
		cfg.DefaultMode = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("AGY_THINKING_FORMAT")); v != "" {
		cfg.ThinkingFormat = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("AGY_DEFAULT_MODEL")); v != "" {
		cfg.DefaultModel = v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_WORKSPACE")); v != "" {
		cfg.WorkspaceDir = v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_GATEWAY_WORKSPACE")); v != "" {
		cfg.GatewayWorkspaceDir = v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_SESSION_STORE")); v != "" {
		cfg.SessionStorePath = v
	}
	if v := strings.TrimSpace(os.Getenv("AGY_FORK_CHECKPOINTS")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.ForkCheckpoints = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_CHECKPOINT_DEPTH")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.CheckpointDepth = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_RP_WARM_REGEN")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.RPWarmRegen = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_RP_TAIL_EDIT_CONTINUITY")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.RPTailEditContinuity = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_RP_SYSTEM_DRIFT_DELTA")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.RPSystemDriftDelta = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_PROMPT_CHUNK_MAX_BYTES")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.PromptChunkMaxBytes = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_SSE_HEARTBEAT_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.SSEHeartbeatSeconds = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_QUOTA_CACHE_TTL_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.QuotaCacheTTLSeconds = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGY_DEBUG")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.Debug = b
		}
	}
}

func parseFlags(args []string, cfg *Config) error {
	fs := flag.NewFlagSet("agy-acp-proxy", flag.ContinueOnError)
	var configFile string
	fs.StringVar(&configFile, "config", "", "Path to JSON config file")
	fs.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "HTTP listen address")
	fs.StringVar(&cfg.APIKey, "api-key", cfg.APIKey, "Optional Bearer API key")
	fs.BoolVar(&cfg.WebUIEnabled, "webui", cfg.WebUIEnabled, "Enable embedded WebUI dashboard")
	fs.StringVar(&cfg.WebUIBasePath, "webui-path", cfg.WebUIBasePath, "WebUI URL base path")
	fs.BoolVar(&cfg.WebUIRequireAPIKey, "webui-require-key", cfg.WebUIRequireAPIKey, "Require API key to access WebUI when api_key is configured")
	fs.StringVar(&cfg.AgyBin, "agy-bin", cfg.AgyBin, "Path to local agy binary")
	fs.StringVar(&cfg.IsolatedDataDir, "isolated-data-dir", cfg.IsolatedDataDir, "Directory for isolated agy runtime homes and multi-account store")
	fs.BoolVar(&cfg.AutoFailover, "auto-failover", cfg.AutoFailover, "Automatically fail over to another isolated account with remaining quota on 429 / quota exhaustion")
	fs.IntVar(&cfg.AutoFailoverCooldownSeconds, "auto-failover-cooldown", cfg.AutoFailoverCooldownSeconds, "Cooldown seconds after an account hits 429 before retrying that model family")
	fs.BoolVar(&cfg.MinimalSystemPrompt, "minimal-system-prompt", cfg.MinimalSystemPrompt, "Use isolated zero-tool custom ACP agent to cut built-in system prompt tokens by ~70% without affecting normal agy usage")
	fs.StringVar(&cfg.DefaultMode, "mode", cfg.DefaultMode, "Default mode: gateway or agent")
	fs.StringVar(&cfg.ThinkingFormat, "thinking-format", cfg.ThinkingFormat, "Thinking format: reasoning_content, think_tags, or none")
	fs.StringVar(&cfg.DefaultModel, "default-model", cfg.DefaultModel, "Default model ID when client omits or aliases")
	fs.StringVar(&cfg.WorkspaceDir, "workspace", cfg.WorkspaceDir, "Workspace directory for agent mode")
	fs.StringVar(&cfg.SessionStorePath, "session-store", cfg.SessionStorePath, "Path to session cache store JSON")
	fs.BoolVar(&cfg.ForkCheckpoints, "fork-checkpoints", cfg.ForkCheckpoints, "Keep copy-on-write session/fork checkpoints so regenerations and edits hit prefix cache")
	fs.IntVar(&cfg.CheckpointDepth, "checkpoint-depth", cfg.CheckpointDepth, "Number of ancestor checkpoints retained per conversation (1-20)")
	fs.BoolVar(&cfg.RPWarmRegen, "rp-warm-regen", cfg.RPWarmRegen, "Opt-in: reuse hot session for up to 3 regenerations (preserves KV cache, leaves rejected drafts in server history)")
	fs.BoolVar(&cfg.RPTailEditContinuity, "rp-tail-edit-continuity", cfg.RPTailEditContinuity, "Opt-in: reuse hot session when minor edits (<=35%) are made to the last assistant reply")
	fs.BoolVar(&cfg.RPSystemDriftDelta, "rp-system-drift-delta", cfg.RPSystemDriftDelta, "Opt-in: reuse hot session on dynamic Lorebook/system changes via line-level diff")
	fs.IntVar(&cfg.MaxOpenSessions, "max-open-sessions", cfg.MaxOpenSessions, "Maximum concurrent open ACP sessions")
	fs.IntVar(&cfg.IdleCloseTTLSeconds, "idle-close-ttl", cfg.IdleCloseTTLSeconds, "Idle seconds before calling session/close")
	fs.IntVar(&cfg.SessionPersistTTLSeconds, "session-persist-ttl", cfg.SessionPersistTTLSeconds, "Seconds to retain persisted session fingerprints")
	fs.IntVar(&cfg.RequestTimeoutSeconds, "request-timeout", cfg.RequestTimeoutSeconds, "Per-request timeout in seconds")
	fs.IntVar(&cfg.PromptChunkMaxBytes, "prompt-chunk-max-bytes", cfg.PromptChunkMaxBytes, "Max UTF-8 text bytes per session/prompt turn before chunked ingestion (0 disables)")
	fs.IntVar(&cfg.SSEHeartbeatSeconds, "sse-heartbeat-seconds", cfg.SSEHeartbeatSeconds, "SSE keepalive comment interval in seconds (0 disables)")
	fs.IntVar(&cfg.QuotaCacheTTLSeconds, "quota-cache-ttl", cfg.QuotaCacheTTLSeconds, "Quota API cache TTL in seconds")
	fs.BoolVar(&cfg.Debug, "debug", cfg.Debug, "Enable debug logging")

	return fs.Parse(args)
}

// Normalize cleans strings, initializes nil slices/maps, and normalizes WebUI path formatting.
func (c *Config) Normalize() {
	c.ListenAddr = strings.TrimSpace(c.ListenAddr)
	c.APIKey = strings.TrimSpace(c.APIKey)
	c.CORSAllowOrigin = strings.TrimSpace(c.CORSAllowOrigin)
	if c.CORSAllowOrigin == "" {
		c.CORSAllowOrigin = "*"
	}
	c.WebUIBasePath = normalizeWebUIPath(c.WebUIBasePath)
	c.AgyBin = strings.TrimSpace(c.AgyBin)
	if c.AgyExtraArgs == nil {
		c.AgyExtraArgs = []string{}
	}
	c.IsolatedDataDir = strings.TrimSpace(c.IsolatedDataDir)
	if c.IsolatedDataDir == "" {
		c.IsolatedDataDir = "./agy-isolated"
	}
	if c.AutoFailoverCooldownSeconds <= 0 {
		c.AutoFailoverCooldownSeconds = 300
	}
	c.DefaultMode = strings.ToLower(strings.TrimSpace(c.DefaultMode))
	c.ThinkingFormat = strings.ToLower(strings.TrimSpace(c.ThinkingFormat))
	c.DefaultModel = strings.TrimSpace(c.DefaultModel)
	if c.ModelAliases == nil {
		c.ModelAliases = map[string]string{}
	}
	c.WorkspaceDir = strings.TrimSpace(c.WorkspaceDir)
	c.GatewayWorkspaceDir = strings.TrimSpace(c.GatewayWorkspaceDir)
	if c.GatewayWorkspaceDir == "" {
		c.GatewayWorkspaceDir = DefaultGatewayWorkspace
	}
	c.SessionStorePath = strings.TrimSpace(c.SessionStorePath)
	if c.CheckpointDepth <= 0 {
		c.CheckpointDepth = 5
	}
	if c.CheckpointDepth > 20 {
		c.CheckpointDepth = 20
	}
	if c.ConfigFilePath == "" {
		c.ConfigFilePath = "./" + DefaultConfigFileName
	}
}

func normalizeWebUIPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "/ui"
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if trimmed == "" {
		return "/"
	}
	return trimmed
}

// Validate checks configuration values for correctness.
func (c *Config) Validate() error {
	if c.ListenAddr == "" {
		return fmt.Errorf("listen_addr must not be empty")
	}
	if !IsValidMode(c.DefaultMode) {
		return fmt.Errorf("invalid default_mode %q: must be gateway or agent", c.DefaultMode)
	}
	if !IsValidThinkingFormat(c.ThinkingFormat) {
		return fmt.Errorf("invalid thinking_format %q: must be reasoning_content, think_tags, or none", c.ThinkingFormat)
	}
	if c.WebUIEnabled {
		for _, reserved := range []string{"/", "/v1", "/api", "/healthz", "/models", "/chat", "/sessions"} {
			if c.WebUIBasePath == reserved || strings.HasPrefix(c.WebUIBasePath, "/v1/") || strings.HasPrefix(c.WebUIBasePath, "/api/") {
				return fmt.Errorf("invalid webui_base_path %q: conflicts with reserved API route", c.WebUIBasePath)
			}
		}
	}
	if c.MaxOpenSessions <= 0 {
		return fmt.Errorf("max_open_sessions must be positive")
	}
	if c.IdleCloseTTLSeconds <= 0 {
		return fmt.Errorf("idle_close_ttl_seconds must be positive")
	}
	if c.SessionPersistTTLSeconds <= 0 {
		return fmt.Errorf("session_persist_ttl_seconds must be positive")
	}
	if c.JanitorIntervalSeconds <= 0 {
		return fmt.Errorf("janitor_interval_seconds must be positive")
	}
	if c.RecentRequestsLimit <= 0 {
		return fmt.Errorf("recent_requests_limit must be positive")
	}
	if c.RequestTimeoutSeconds <= 0 {
		return fmt.Errorf("request_timeout_seconds must be positive")
	}
	if c.PromptChunkMaxBytes < 0 || (c.PromptChunkMaxBytes > 0 && c.PromptChunkMaxBytes < 4096) {
		return fmt.Errorf("prompt_chunk_max_bytes must be 0 (disabled) or >= 4096")
	}
	if c.SSEHeartbeatSeconds < 0 {
		return fmt.Errorf("sse_heartbeat_seconds must be non-negative")
	}
	if c.QuotaCacheTTLSeconds < 5 {
		return fmt.Errorf("quota_cache_ttl_seconds must be >= 5")
	}
	if c.AutoFailoverCooldownSeconds < 10 {
		return fmt.Errorf("auto_failover_cooldown_seconds must be >= 10")
	}
	return nil
}

// IsValidMode reports whether mode is a supported proxy mode.
func IsValidMode(mode string) bool {
	return mode == ModeGateway || mode == ModeAgent
}

// IsValidThinkingFormat reports whether format is a supported thinking output format.
func IsValidThinkingFormat(format string) bool {
	return format == ThinkingReasoningContent || format == ThinkingThinkTags || format == ThinkingNone
}

// ResolveIsolatedDataDir returns the absolute path to the isolated agy instance root directory.
// Relative paths are resolved relative to the directory containing ConfigFilePath.
func (c *Config) ResolveIsolatedDataDir() (string, error) {
	raw := strings.TrimSpace(c.IsolatedDataDir)
	if raw == "" {
		raw = "./agy-isolated"
	}
	if !filepath.IsAbs(raw) {
		cfgPath := strings.TrimSpace(c.ConfigFilePath)
		if cfgPath != "" {
			if absCfg, err := filepath.Abs(cfgPath); err == nil {
				raw = filepath.Join(filepath.Dir(absCfg), raw)
			}
		}
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve isolated_data_dir %q: %w", c.IsolatedDataDir, err)
	}
	return abs, nil
}

// ResolveWorkspace returns the workspace path for the requested mode and optional header override,
// ensuring the directory exists when using the isolated gateway workspace.
func (c *Config) ResolveWorkspace(mode, overrideCwd string) (string, error) {
	if mode == ModeGateway {
		dir := strings.TrimSpace(c.GatewayWorkspaceDir)
		if dir == "" {
			dir = DefaultGatewayWorkspace
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			return "", fmt.Errorf("create gateway workspace %s: %w", dir, err)
		}
		return dir, nil
	}
	candidate := strings.TrimSpace(overrideCwd)
	if candidate == "" {
		candidate = strings.TrimSpace(c.WorkspaceDir)
	}
	if candidate == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("determine working directory: %w", err)
		}
		return wd, nil
	}
	abs, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve workspace path %s: %w", candidate, err)
	}
	return abs, nil
}
