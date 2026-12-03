package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"aegisvision/backend/internal/agent"
	"aegisvision/backend/internal/platform/logger"
	"aegisvision/backend/internal/version"
)

type agentFileConfig struct {
	NodeID           string `yaml:"node_id"`
	IPAddr           string `yaml:"ip_addr"`
	IngestAddr       string `yaml:"ingest_addr"`
	AgentToken       string `yaml:"agent_token"`
	RuntimeAddr      string `yaml:"runtime_addr"`
	OperatorCacheDir string `yaml:"operator_cache_dir"`
	MaxVideoStreams  int    `yaml:"max_video_streams"`
	BufferDBPath     string `yaml:"buffer_db_path"`
	LogLevel         string `yaml:"log_level"`
}

func main() {
	cfgPath := flag.String("config", "", "Path to agent.yaml configuration file")
	showVersion := flag.Bool("version", false, "Print version information and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Current("aegis-agent"))
		return
	}

	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "compute-node"
	}

	cfg := agentFileConfig{
		NodeID:           hostname,
		IPAddr:           "127.0.0.1",
		IngestAddr:       "127.0.0.1:9090",
		RuntimeAddr:      "127.0.0.1:50051",
		OperatorCacheDir: "./data/operators",
		MaxVideoStreams:  16,
		BufferDBPath:     "./data/agent-buffer.sqlite",
		LogLevel:         "info",
	}

	if *cfgPath != "" {
		raw, err := os.ReadFile(*cfgPath) // #nosec G304 -- config path explicitly provided by operator
		if err != nil {
			logger.New(logger.Options{Service: "aegis-agent"}).Error("read agent config failed", "err", err)
			os.Exit(1)
		}
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			logger.New(logger.Options{Service: "aegis-agent"}).Error("parse agent config failed", "err", err)
			os.Exit(1)
		}
	}

	if v := os.Getenv("AEGIS_NODE_ID"); v != "" {
		cfg.NodeID = v
	}
	if v := os.Getenv("AEGIS_INGEST_ADDR"); v != "" {
		cfg.IngestAddr = v
	}
	if v := os.Getenv("AEGIS_AGENT_TOKEN"); v != "" {
		cfg.AgentToken = v
	}
	if v := os.Getenv("AEGIS_RUNTIME_ADDR"); v != "" {
		cfg.RuntimeAddr = v
	}
	if v := os.Getenv("AEGIS_OPERATOR_CACHE_DIR"); v != "" {
		cfg.OperatorCacheDir = v
	}
	if v := os.Getenv("AEGIS_BUFFER_DB_PATH"); v != "" {
		cfg.BufferDBPath = v
	}

	log := logger.New(logger.Options{
		Service:    "aegis-agent",
		InstanceID: cfg.NodeID,
		Level:      cfg.LogLevel,
		Format:     "json",
	})

	buf, err := agent.NewLocalBuffer(cfg.BufferDBPath)
	if err != nil {
		log.Error("init local sqlite buffer failed", "path", cfg.BufferDBPath, "err", err)
		os.Exit(1)
	}
	defer func() { _ = buf.Close() }()

	opCache, err := agent.NewOperatorCache(cfg.OperatorCacheDir)
	if err != nil {
		log.Error("init operator cache failed", "dir", cfg.OperatorCacheDir, "err", err)
		os.Exit(1)
	}

	rtClient := agent.NewUnifiedRuntimeClient(cfg.RuntimeAddr, opCache, log)
	defer rtClient.Close()

	ver := version.Current("aegis-agent")
	na := agent.NewNodeAgent(agent.NodeAgentDeps{
		NodeID:            cfg.NodeID,
		Hostname:          hostname,
		IPAddr:            cfg.IPAddr,
		IngestAddr:        cfg.IngestAddr,
		AgentToken:        cfg.AgentToken,
		AgentVersion:      ver.Version,
		MaxStreams:        cfg.MaxVideoStreams,
		HeartbeatInterval: 5 * time.Second,
		RuntimeClient:     rtClient,
		Buffer:            buf,
		NodeUpdaterURL:    os.Getenv("AEGIS_NODE_UPDATER_URL"),
		NodeUpdaterToken:  os.Getenv("AEGIS_NODE_UPDATER_TOKEN"),
		NodeUpgradeDir:    os.Getenv("AEGIS_NODE_UPGRADE_DIR"),
		Logger:            log,
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log.Info("aegis-agent starting",
		"version", ver.Version,
		"git_commit", ver.GitCommit,
		"node_id", cfg.NodeID,
		"ingest_addr", cfg.IngestAddr,
		"runtime_addr", cfg.RuntimeAddr,
	)
	if err := na.Run(ctx); err != nil {
		log.Error("aegis-agent exited with error", "err", err)
		os.Exit(1)
	}
	log.Info("aegis-agent stopped cleanly")
}
