package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"agy_acp/internal/accounts"
	"agy_acp/internal/acp"
	"agy_acp/internal/config"
	"agy_acp/internal/server"
	"agy_acp/internal/session"
)

func main() {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		log.Fatalf("configuration error: %v", err)
	}
	log.Printf("loaded config target: %s", cfg.ConfigFilePath)

	agyBin, err := acp.DiscoverAgyBinary(cfg.AgyBin)
	if err != nil {
		log.Fatalf("failed to locate local agy binary: %v", err)
	}
	log.Printf("using local agy binary: %s", agyBin)

	isolatedDir, err := cfg.ResolveIsolatedDataDir()
	if err != nil {
		log.Fatalf("failed to resolve isolated_data_dir: %v", err)
	}
	accountMgr, err := accounts.NewManager(isolatedDir, agyBin)
	if err != nil {
		log.Fatalf("failed to initialize isolated accounts manager: %v", err)
	}
	activeAcct, activeHome, activeEnv := accountMgr.ActiveEnv()
	if activeAcct != nil {
		log.Printf("isolated agy instance ready: dir=%s active_account=%s (%s)", isolatedDir, activeAcct.Email, activeAcct.ID)
	} else {
		log.Printf("isolated agy instance ready: dir=%s (no account signed in yet; sign in via WebUI)", isolatedDir)
	}

	extraArgs := cfg.AgyExtraArgs
	var acpWorkDir string
	if cfg.MinimalSystemPrompt {
		gwDir, err := cfg.ResolveWorkspace(config.ModeGateway, "")
		if err != nil {
			log.Fatalf("failed to prepare gateway workspace for minimal system prompt: %v", err)
		}
		agentName, agentFile, err := acp.EnsureMinimalGatewayAgent(gwDir)
		if err != nil {
			log.Fatalf("failed to create minimal gateway agent definition: %v", err)
		}
		extraArgs = acp.AppendMinimalACPArgs(extraArgs, agentName)
		acpWorkDir = gwDir
		log.Printf("minimal system prompt enabled: agent=%s (%s)", agentName, agentFile)
	}

	acpClient := acp.NewAgyClient(agyBin, extraArgs, cfg.Debug)
	acpClient.SetIsolatedHome(activeHome, activeEnv)
	if acpWorkDir != "" {
		acpClient.SetWorkDir(acpWorkDir)
	}
	initCtx, initCancel := context.WithTimeout(context.Background(), 20*time.Second)
	if err := acpClient.EnsureConnected(initCtx); err != nil {
		log.Printf("warning: initial agy acp connection check failed (will retry on first request): %v", err)
	} else {
		_, info, _ := acpClient.Status()
		log.Printf("connected to %s %s", info.Name, info.Version)
	}
	initCancel()

	sessionMgr, err := session.NewManager(
		acpClient,
		cfg.SessionStorePath,
		cfg.MaxOpenSessions,
		time.Duration(cfg.IdleCloseTTLSeconds)*time.Second,
		time.Duration(cfg.SessionPersistTTLSeconds)*time.Second,
		cfg.Debug,
	)
	if err != nil {
		log.Fatalf("failed to initialize session manager: %v", err)
	}
	sessionMgr.UpdateRuntimeConfig(
		cfg.MaxOpenSessions,
		time.Duration(cfg.IdleCloseTTLSeconds)*time.Second,
		time.Duration(cfg.SessionPersistTTLSeconds)*time.Second,
		cfg.RecentRequestsLimit,
		cfg.Debug,
	)
	sessionMgr.SetForkCheckpoints(cfg.ForkCheckpoints)
	sessionMgr.SetCheckpointDepth(cfg.CheckpointDepth)
	sessionMgr.SetRPCacheOptions(session.RPCacheOptions{
		WarmRegen:          cfg.RPWarmRegen,
		TailEditContinuity: cfg.RPTailEditContinuity,
		SystemDriftDelta:   cfg.RPSystemDriftDelta,
	})
	if activeAcct != nil {
		sessionMgr.SetActiveAccount(activeAcct.ID)
	}
	sessionMgr.SetAccountEnvResolver(func(accountID string) ([]string, bool) {
		_, env, ok := accountMgr.AccountEnv(accountID)
		return env, ok
	})

	janitorCtx, janitorCancel := context.WithCancel(context.Background())
	sessionMgr.StartJanitor(janitorCtx, time.Duration(cfg.JanitorIntervalSeconds)*time.Second)

	srv := server.New(cfg, agyBin, acpClient, sessionMgr)
	srv.SetAccountManager(accountMgr)
	httpServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		sig := <-sigCh
		log.Printf("received signal %s, shutting down...", sig)
		janitorCancel()

		shutCtx, shutCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutCancel()

		_ = httpServer.Shutdown(shutCtx)
		accountMgr.Close()
		sessionMgr.Shutdown(shutCtx)
		_ = acpClient.Close()
	}()

	log.Printf("agy-acp-proxy listening on http://%s (mode=%s, thinking=%s, session_store=%s)",
		cfg.ListenAddr, cfg.DefaultMode, cfg.ThinkingFormat, cfg.SessionStorePath)
	if cfg.WebUIEnabled {
		log.Printf("WebUI available at http://%s%s/", cfg.ListenAddr, cfg.WebUIBasePath)
	}
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("http server error: %v", err)
	}
}
