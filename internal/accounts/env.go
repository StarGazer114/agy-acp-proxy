package accounts

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// EnsureHomeDirs creates the isolated HOME directory tree with strict 0700 permissions.
func EnsureHomeDirs(homeDir string) error {
	abs, err := filepath.Abs(strings.TrimSpace(homeDir))
	if err != nil || abs == "" {
		return fmt.Errorf("invalid isolated home dir %q: %w", homeDir, err)
	}
	dirs := []string{
		abs,
		filepath.Join(abs, ".gemini"),
		filepath.Join(abs, ".gemini", "antigravity-cli"),
		filepath.Join(abs, ".config"),
		filepath.Join(abs, ".cache"),
		filepath.Join(abs, ".local"),
		filepath.Join(abs, ".local", "share"),
		filepath.Join(abs, ".local", "state"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0700); err != nil {
			return fmt.Errorf("create isolated directory %s: %w", d, err)
		}
		_ = os.Chmod(d, 0700)
	}
	return nil
}

// GeminiDirInHome returns the absolute `.gemini` path inside an isolated home directory.
func GeminiDirInHome(homeDir string) string {
	abs, err := filepath.Abs(strings.TrimSpace(homeDir))
	if err != nil || abs == "" {
		abs = strings.TrimSpace(homeDir)
	}
	return filepath.Join(abs, ".gemini")
}

// BuildIsolatedEnv returns a subprocess environment slice isolated to homeDir.
// Host network proxy, locale, TLS cert, and system path variables are preserved,
// while user home, XDG directories, DBus keyring, and external credential overrides are isolated.
func BuildIsolatedEnv(homeDir string) []string {
	abs, err := filepath.Abs(strings.TrimSpace(homeDir))
	if err != nil || abs == "" {
		abs = strings.TrimSpace(homeDir)
	}

	blocked := map[string]bool{
		"HOME":                           true,
		"USERPROFILE":                    true,
		"HOMEDRIVE":                      true,
		"HOMEPATH":                       true,
		"XDG_CONFIG_HOME":                true,
		"XDG_DATA_HOME":                  true,
		"XDG_CACHE_HOME":                 true,
		"XDG_STATE_HOME":                 true,
		"DBUS_SESSION_BUS_ADDRESS":       true,
		"AGY_OAUTH_TOKEN_PATH":           true,
		"GEMINI_API_KEY":                 true,
		"GOOGLE_API_KEY":                 true,
		"GOOGLE_APPLICATION_CREDENTIALS": true,
	}

	base := os.Environ()
	out := make([]string, 0, len(base)+8)
	for _, kv := range base {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		key := strings.ToUpper(kv[:idx])
		if blocked[key] {
			continue
		}
		out = append(out, kv)
	}

	out = append(out,
		"HOME="+abs,
		"USERPROFILE="+abs,
		"XDG_CONFIG_HOME="+filepath.Join(abs, ".config"),
		"XDG_DATA_HOME="+filepath.Join(abs, ".local", "share"),
		"XDG_CACHE_HOME="+filepath.Join(abs, ".cache"),
		"XDG_STATE_HOME="+filepath.Join(abs, ".local", "state"),
		"DBUS_SESSION_BUS_ADDRESS=",
	)
	return out
}

// TokenPathInHome locates the active agy OAuth token file inside homeDir
// (preferring the v1.6+ unified filename when present and newer).
func TokenPathInHome(homeDir string) string {
	dir := filepath.Join(homeDir, ".gemini", "antigravity-cli")
	unified := filepath.Join(dir, "antigravity-oauth-token-unified")
	legacy := filepath.Join(dir, "antigravity-oauth-token")

	uInfo, uErr := os.Stat(unified)
	lInfo, lErr := os.Stat(legacy)
	switch {
	case uErr == nil && lErr == nil:
		if !uInfo.ModTime().Before(lInfo.ModTime()) {
			return unified
		}
		return legacy
	case uErr == nil:
		return unified
	case lErr == nil:
		return legacy
	default:
		return unified
	}
}

// TokenMeta holds non-secret identity metadata extracted from an isolated OAuth token file.
type TokenMeta struct {
	Email         string
	AuthMethod    string
	Expiry        string
	Expired       bool
	TokenFilePath string
}

type rawTokenFile struct {
	Token struct {
		AccessToken string `json:"access_token"`
		Expiry      string `json:"expiry"`
	} `json:"token"`
	AuthMethod string `json:"auth_method"`
	Email      string `json:"id_token_email"`
}

// ReadTokenMetadata validates that an isolated home contains an OAuth credential file
// and returns non-secret metadata without exposing raw token material.
func ReadTokenMetadata(homeDir string) (TokenMeta, error) {
	path := TokenPathInHome(homeDir)
	raw, err := os.ReadFile(path)
	if err != nil {
		return TokenMeta{}, fmt.Errorf("read token file %s: %w", filepath.Base(path), err)
	}
	var parsed rawTokenFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return TokenMeta{}, fmt.Errorf("parse token file %s: %w", filepath.Base(path), err)
	}
	if strings.TrimSpace(parsed.Token.AccessToken) == "" {
		return TokenMeta{}, fmt.Errorf("oauth token file has empty access_token")
	}
	expired := false
	expStr := strings.TrimSpace(parsed.Token.Expiry)
	if expStr != "" {
		if t, err := time.Parse(time.RFC3339Nano, expStr); err == nil {
			expired = !time.Now().Before(t)
		} else if t, err := time.Parse(time.RFC3339, expStr); err == nil {
			expired = !time.Now().Before(t)
		}
	}
	return TokenMeta{
		Email:         strings.TrimSpace(parsed.Email),
		AuthMethod:    strings.TrimSpace(parsed.AuthMethod),
		Expiry:        expStr,
		Expired:       expired,
		TokenFilePath: path,
	}, nil
}
