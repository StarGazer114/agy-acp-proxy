package acp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// MinimalGatewayAgentName is the workspace-scoped custom agent name used when
	// `minimal_system_prompt` is enabled. Because it lives strictly inside the proxy's
	// isolated `gateway_workspace_dir`, normal interactive `agy` sessions are untouched.
	MinimalGatewayAgentName = "agy-pure-gateway"
)

const minimalGatewayAgentMarkdown = `---
name: agy-pure-gateway
description: Minimal stateless API gateway agent with all built-in tools disabled
tools: []
mainAgent: true
subagent: false
---
`

// EnsureMinimalGatewayAgent creates/updates `<gatewayWorkspaceDir>/.agents/agents/agy-pure-gateway/agent.md`
// so `agy acp --include-default-customizations=false --agent agy-pure-gateway` starts without any
// built-in coding/workspace tools or default customizations.
func EnsureMinimalGatewayAgent(gatewayWorkspaceDir string) (agentName string, agentFile string, err error) {
	dir := strings.TrimSpace(gatewayWorkspaceDir)
	if dir == "" {
		return "", "", fmt.Errorf("gateway workspace directory must not be empty")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", fmt.Errorf("resolve gateway workspace %s: %w", dir, err)
	}
	agentDir := filepath.Join(absDir, ".agents", "agents", MinimalGatewayAgentName)
	if err := os.MkdirAll(agentDir, 0755); err != nil {
		return "", "", fmt.Errorf("create minimal gateway agent dir %s: %w", agentDir, err)
	}
	agentFile = filepath.Join(agentDir, "agent.md")
	if err := os.WriteFile(agentFile, []byte(minimalGatewayAgentMarkdown), 0644); err != nil {
		return "", "", fmt.Errorf("write minimal gateway agent %s: %w", agentFile, err)
	}
	return MinimalGatewayAgentName, agentFile, nil
}

// AppendMinimalACPArgs appends `--include-default-customizations=false` and `--agent <agentName>`
// to extraArgs without duplicating flags if the user already specified them manually.
func AppendMinimalACPArgs(extraArgs []string, agentName string) []string {
	out := make([]string, 0, len(extraArgs)+3)
	hasIncludeDefault := false
	hasAgent := false
	for _, a := range extraArgs {
		out = append(out, a)
		trimmed := strings.TrimSpace(a)
		if trimmed == "--include-default-customizations" || strings.HasPrefix(trimmed, "--include-default-customizations=") {
			hasIncludeDefault = true
		}
		if trimmed == "--agent" || strings.HasPrefix(trimmed, "--agent=") {
			hasAgent = true
		}
	}
	if !hasIncludeDefault {
		out = append(out, "--include-default-customizations=false")
	}
	if !hasAgent && strings.TrimSpace(agentName) != "" {
		out = append(out, "--agent", strings.TrimSpace(agentName))
	}
	return out
}
