// Command incus-mcp is an MCP server for Incus: reads of instances, storage, networks, images,
// projects and the cluster, and changes as a plan and then one apply.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/androsmeda/incus-mcp/internal/audit"
	"github.com/androsmeda/incus-mcp/internal/config"
	"github.com/androsmeda/incus-mcp/internal/connect"
	"github.com/androsmeda/incus-mcp/internal/serve"
	"github.com/androsmeda/incus-mcp/internal/tools"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		fmt.Println(version)
		return
	}
	// Logs go to stderr: on stdio, stdout belongs to the protocol.
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if err := run(log); err != nil {
		log.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.FromEnv(os.Getenv)
	if err != nil {
		return err
	}
	srv, where, err := connect.Open(cfg)
	if err != nil {
		return err
	}
	log.Info("connected", "incus", where, "tools", cfg.Tools, "write", cfg.Write, "delete", cfg.Delete, "exec", cfg.Exec)

	deps := &tools.Deps{Srv: srv, Cfg: cfg}
	if cfg.Tools == config.ToolsAll {
		if deps.Audit, err = audit.Open(cfg.StateDir); err != nil {
			return err
		}
		log.Info("audit log", "path", deps.Audit.Path())
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "incus-mcp", Version: version}, nil)
	tools.Register(s, deps)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cfg.HTTP {
		return serve.HTTP(ctx, s, cfg, log)
	}
	return serve.Stdio(ctx, s)
}
