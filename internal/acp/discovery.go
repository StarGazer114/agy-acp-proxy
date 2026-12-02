package acp

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// DiscoverAgyBinary locates an executable local `agy` binary without bundling one.
// Search order: configured path -> $PATH -> $HOME/.local/bin/agy -> /root/.local/bin/agy
// -> /home/*/.local/bin/agy -> /usr/local/bin/agy.
func DiscoverAgyBinary(configured string) (string, error) {
	if trimmed := strings.TrimSpace(configured); trimmed != "" {
		resolved, err := validateExecutable(trimmed)
		if err != nil {
			return "", fmt.Errorf("configured agy binary %q is invalid: %w", trimmed, err)
		}
		return resolved, nil
	}

	if found, err := exec.LookPath("agy"); err == nil {
		if resolved, err := validateExecutable(found); err == nil {
			return resolved, nil
		}
	}

	var candidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".local", "bin", "agy"))
	}
	candidates = append(candidates, "/root/.local/bin/agy")

	if matches, err := filepath.Glob("/home/*/.local/bin/agy"); err == nil {
		sort.Strings(matches)
		candidates = append(candidates, matches...)
	}
	candidates = append(candidates, "/usr/local/bin/agy")

	seen := map[string]bool{}
	for _, candidate := range candidates {
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		if resolved, err := validateExecutable(candidate); err == nil {
			return resolved, nil
		}
	}

	return "", fmt.Errorf("local agy binary not found in PATH, ~/.local/bin/agy, /root/.local/bin/agy, /home/*/.local/bin/agy, or /usr/local/bin/agy; set --agy-bin or AGY_BIN")
}

func validateExecutable(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", fmt.Errorf("path is a directory")
	}
	if info.Mode()&0111 == 0 {
		return "", fmt.Errorf("file is not executable")
	}
	return abs, nil
}
