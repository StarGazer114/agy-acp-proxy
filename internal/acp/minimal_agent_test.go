package acp

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEnsureMinimalGatewayAgent(t *testing.T) {
	gwDir := t.TempDir()
	name, path, err := EnsureMinimalGatewayAgent(gwDir)
	if err != nil {
		t.Fatalf("EnsureMinimalGatewayAgent failed: %v", err)
	}
	if name != MinimalGatewayAgentName {
		t.Fatalf("expected agent name %q, got %q", MinimalGatewayAgentName, name)
	}
	wantPath := filepath.Join(gwDir, ".agents", "agents", MinimalGatewayAgentName, "agent.md")
	if path != wantPath {
		t.Fatalf("expected path %q, got %q", wantPath, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read generated agent.md: %v", err)
	}
	content := string(data)
	for _, mustContain := range []string{"name: agy-pure-gateway", "tools: []", "mainAgent: true", "subagent: false"} {
		if !strings.Contains(content, mustContain) {
			t.Fatalf("expected agent.md to contain %q, got:\n%s", mustContain, content)
		}
	}
}

func TestAppendMinimalACPArgs(t *testing.T) {
	got := AppendMinimalACPArgs([]string{"--disable-telemetry"}, MinimalGatewayAgentName)
	want := []string{"--disable-telemetry", "--include-default-customizations=false", "--agent", MinimalGatewayAgentName}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("AppendMinimalACPArgs got %v, want %v", got, want)
	}

	// Should not duplicate user-provided flags.
	already := []string{"--include-default-customizations=true", "--agent=custom"}
	got2 := AppendMinimalACPArgs(already, MinimalGatewayAgentName)
	if !reflect.DeepEqual(got2, already) {
		t.Fatalf("expected existing flags preserved without duplicates, got %v", got2)
	}
}
