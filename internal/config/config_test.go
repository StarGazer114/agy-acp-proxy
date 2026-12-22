package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadUnifiedJSONCAndPrecedence(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.json")

	raw := `{
  // Comment outside string
  "listen_addr": "0.0.0.0:9090",
  "webui_enabled": true,
  "webui_base_path": "dashboard/",
  "default_mode": "agent", /* block comment */
  "model_aliases": {
    "fast": "gemini-4-hydrogen-low"
  },
  "gateway_workspace_dir": "https://example.com//not-a-comment"
}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}

	t.Setenv("AGY_MODE", "gateway")
	cfg, err := Load([]string{"--config", cfgPath, "--thinking-format", "think_tags"})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if cfg.ListenAddr != "0.0.0.0:9090" {
		t.Fatalf("expected listen_addr 0.0.0.0:9090, got %s", cfg.ListenAddr)
	}
	if cfg.WebUIBasePath != "/dashboard" {
		t.Fatalf("expected normalized WebUIBasePath /dashboard, got %s", cfg.WebUIBasePath)
	}
	if !cfg.WebUIRequireAPIKey {
		t.Fatalf("expected default WebUIRequireAPIKey=true")
	}
	if cfg.DefaultMode != ModeGateway {
		t.Fatalf("expected env AGY_MODE=gateway to override file, got %s", cfg.DefaultMode)
	}
	if cfg.ThinkingFormat != ThinkingThinkTags {
		t.Fatalf("expected flag --thinking-format=think_tags, got %s", cfg.ThinkingFormat)
	}
	if cfg.GatewayWorkspaceDir != "https://example.com//not-a-comment" {
		t.Fatalf("comment stripper altered string literal: %q", cfg.GatewayWorkspaceDir)
	}
	if cfg.ModelAliases["fast"] != "gemini-4-hydrogen-low" {
		t.Fatalf("unexpected model_aliases: %+v", cfg.ModelAliases)
	}
}

func TestSaveAndReloadConfig(t *testing.T) {
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "nested", "config.json")

	cfg := DefaultConfig()
	cfg.ListenAddr = "127.0.0.1:18888"
	cfg.DefaultModel = "gemini-4-neon-high"
	cfg.ModelAliases["alias-a"] = "gemini-4-carbon-low"

	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	reloaded, err := Load([]string{"--config", cfgPath})
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if reloaded.ListenAddr != cfg.ListenAddr || reloaded.DefaultModel != cfg.DefaultModel || reloaded.ModelAliases["alias-a"] != "gemini-4-carbon-low" {
		t.Fatalf("reloaded mismatch: %+v", reloaded)
	}
}

func TestValidateRejectsReservedWebUIPath(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WebUIBasePath = "/v1"
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected error for reserved webui_base_path /v1")
	}
}

func TestNewUpgradeConfigDefaultsRoundTripAndValidation(t *testing.T) {
	def := DefaultConfig()
	if def.PromptChunkMaxBytes != 153600 {
		t.Fatalf("expected default PromptChunkMaxBytes=153600, got %d", def.PromptChunkMaxBytes)
	}
	if def.SSEHeartbeatSeconds != 15 {
		t.Fatalf("expected default SSEHeartbeatSeconds=15, got %d", def.SSEHeartbeatSeconds)
	}
	if def.QuotaCacheTTLSeconds != 60 {
		t.Fatalf("expected default QuotaCacheTTLSeconds=60, got %d", def.QuotaCacheTTLSeconds)
	}

	// Zero explicitly disables chunking and SSE heartbeat without Normalize overwriting them.
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "zero.json")
	cfg := DefaultConfig()
	cfg.PromptChunkMaxBytes = 0
	cfg.SSEHeartbeatSeconds = 0
	cfg.QuotaCacheTTLSeconds = 5
	if err := Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save zero config failed: %v", err)
	}
	reloaded, err := Load([]string{"--config", cfgPath})
	if err != nil {
		t.Fatalf("Load zero config failed: %v", err)
	}
	if reloaded.PromptChunkMaxBytes != 0 || reloaded.SSEHeartbeatSeconds != 0 || reloaded.QuotaCacheTTLSeconds != 5 {
		t.Fatalf("expected zero-disable fields preserved, got chunk=%d hb=%d quota=%d",
			reloaded.PromptChunkMaxBytes, reloaded.SSEHeartbeatSeconds, reloaded.QuotaCacheTTLSeconds)
	}

	// Valid lower boundary 4096.
	c4096 := DefaultConfig()
	c4096.PromptChunkMaxBytes = 4096
	if err := c4096.Validate(); err != nil {
		t.Fatalf("expected 4096 to be valid, got %v", err)
	}

	// Invalid boundaries.
	invalidChunk := DefaultConfig()
	invalidChunk.PromptChunkMaxBytes = 4095
	if err := invalidChunk.Validate(); err == nil {
		t.Fatalf("expected error for prompt_chunk_max_bytes=4095")
	}

	negChunk := DefaultConfig()
	negChunk.PromptChunkMaxBytes = -1
	if err := negChunk.Validate(); err == nil {
		t.Fatalf("expected error for negative prompt_chunk_max_bytes")
	}

	negHB := DefaultConfig()
	negHB.SSEHeartbeatSeconds = -1
	if err := negHB.Validate(); err == nil {
		t.Fatalf("expected error for negative sse_heartbeat_seconds")
	}

	lowQuota := DefaultConfig()
	lowQuota.QuotaCacheTTLSeconds = 4
	if err := lowQuota.Validate(); err == nil {
		t.Fatalf("expected error for quota_cache_ttl_seconds=4")
	}
}

func TestAutoFailoverConfigDefaultsAndValidation(t *testing.T) {
	def := DefaultConfig()
	if def.AutoFailover {
		t.Fatalf("expected AutoFailover to default to false")
	}
	if def.AutoFailoverCooldownSeconds != 300 {
		t.Fatalf("expected AutoFailoverCooldownSeconds=300, got %d", def.AutoFailoverCooldownSeconds)
	}

	t.Setenv("AGY_AUTO_FAILOVER", "true")
	t.Setenv("AGY_AUTO_FAILOVER_COOLDOWN_SECONDS", "90")
	cfg, err := Load([]string{"--auto-failover-cooldown", "45"})
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !cfg.AutoFailover || cfg.AutoFailoverCooldownSeconds != 45 {
		t.Fatalf("unexpected auto_failover config: enabled=%v cooldown=%d", cfg.AutoFailover, cfg.AutoFailoverCooldownSeconds)
	}

	invalid := DefaultConfig()
	invalid.AutoFailoverCooldownSeconds = 5
	if err := invalid.Validate(); err == nil {
		t.Fatalf("expected error for auto_failover_cooldown_seconds=5")
	}
}

