package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"aegisvision/backend/internal/platform/logger"
	"aegisvision/backend/internal/updater"
	"aegisvision/backend/internal/version"
)

func main() {
	showVersion := flag.Bool("version", false, "Print version information and exit")
	addr := flag.String("addr", envOrDefault("AEGIS_UPDATER_ADDR", "0.0.0.0:18090"), "HTTP listen address")
	bundlesDir := flag.String("bundles-dir", envOrDefault("AEGIS_BUNDLES_DIR", "/opt/aegis/bundles"), "Directory storing upgrade bundles")
	stateDir := flag.String("state-dir", envOrDefault("AEGIS_STATE_DIR", "/opt/aegis/state"), "Directory storing upgrade version state")
	webRoot := flag.String("web-root", envOrDefault("AEGIS_WEB_ROOT", "/opt/aegis/web"), "Frontend releases root directory")
	upgradeScript := flag.String("upgrade-script", envOrDefault("AEGIS_UPGRADE_SCRIPT", "/opt/aegis/repo/deploy/scripts/upgrade.sh"), "Path to upgrade.sh")
	agentUpgradesDir := flag.String("agent-upgrades-dir", envOrDefault("AEGIS_AGENT_UPGRADES_DIR", "/opt/aegis/agent-upgrades"), "Directory storing staged compute-node upgrade bundles")
	agentUpgradeScript := flag.String("agent-upgrade-script", envOrDefault("AEGIS_AGENT_UPGRADE_SCRIPT", "/opt/aegis/repo/deploy/scripts/upgrade-agent.sh"), "Path to upgrade-agent.sh")
	flag.Parse()

	if *showVersion {
		fmt.Println(version.Current("aegis-updater"))
		return
	}

	log := logger.New(logger.Options{
		Service: "aegis-updater",
		Level:   envOrDefault("AEGIS_LOG_LEVEL", "info"),
		Format:  envOrDefault("AEGIS_LOG_FORMAT", "json"),
	})

	ver := version.Current("aegis-updater")
	token := strings.TrimSpace(os.Getenv("AEGIS_UPDATER_TOKEN"))
	if token == "" {
		log.Warn("AEGIS_UPDATER_TOKEN is empty; all updater API requests will be rejected")
	}

	var peerURLs []string
	if rawPeers := strings.TrimSpace(os.Getenv("AEGIS_PEER_UPDATER_URLS")); rawPeers != "" {
		for _, p := range strings.Split(rawPeers, ",") {
			if u := strings.TrimSpace(p); u != "" {
				peerURLs = append(peerURLs, u)
			}
		}
	}

	svc, err := updater.NewService(updater.Config{
		Token:              token,
		BundlesDir:         *bundlesDir,
		StateDir:           *stateDir,
		WebRoot:            *webRoot,
		UpgradeScript:      *upgradeScript,
		AgentUpgradesDir:   *agentUpgradesDir,
		AgentUpgradeScript: *agentUpgradeScript,
		EnvFile:            os.Getenv("AEGIS_ENV_FILE"),
		PeerUpdaterURLs:    peerURLs,
		Logger:             log,
	})
	if err != nil {
		log.Error("initialize updater service failed", "err", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           svc.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Warm up and continuously refresh host/Swarm telemetry snapshots in the background
	// so API queries return in <5ms without blocking on CLI calls or CPU delta sleeps.
	svc.StartTelemetryLoop(ctx, 3*time.Second)

	log.Info("aegis-updater starting",
		"version", ver.Version,
		"git_commit", ver.GitCommit,
		"addr", *addr,
		"bundles_dir", *bundlesDir,
		"upgrade_script", *upgradeScript,
	)

	errCh := make(chan error, 1)
	go func() {
		if serveErr := srv.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		log.Info("shutdown signal received; stopping aegis-updater")
	case serveErr := <-errCh:
		if serveErr != nil {
			log.Error("aegis-updater server error", "err", serveErr)
			os.Exit(1)
		}
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		log.Error("graceful shutdown failed", "err", err)
	}
	log.Info("aegis-updater stopped cleanly")
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
