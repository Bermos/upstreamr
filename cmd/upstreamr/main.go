// Command upstreamr tracks changes and issues across forks, an integration
// branch and upstream, and relays upstream work to agents over MCP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Bermos/upstreamr/internal/api"
	"github.com/Bermos/upstreamr/internal/app"
	"github.com/Bermos/upstreamr/internal/channel"
	"github.com/Bermos/upstreamr/internal/config"
	"github.com/Bermos/upstreamr/internal/store/sqlite"
)

var version = "dev"

const usage = `upstreamr — track changes and issues from fork to upstream

Usage:
  upstreamr serve   [-config upstreamr.yaml]   run API, MCP, dashboard and workers
  upstreamr migrate [-config upstreamr.yaml]   apply database migrations and exit
  upstreamr backup  [-config upstreamr.yaml] -o FILE   write a consistent database copy
  upstreamr channel [-server URL] [-token TOKEN]   stdio Claude Code channel for an agent's inbox
                    (env UPSTREAMR_URL and UPSTREAMR_TOKEN)
  upstreamr version
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "serve":
		err = serve(args)
	case "migrate":
		err = migrate(args)
	case "backup":
		err = backup(args)
	case "channel":
		err = runChannel(args)
	case "version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		slog.Error("upstreamr failed", "err", err)
		os.Exit(1)
	}
}

func loadConfig(fs *flag.FlagSet, args []string) (*config.Config, error) {
	path := fs.String("config", os.Getenv("UPSTREAMR_CONFIG"), "config file")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return config.Load(*path)
}

func openStore(ctx context.Context, cfg *config.Config) (*sqlite.DB, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	return sqlite.Open(ctx, cfg.SQLitePath())
}

func migrate(args []string) error {
	cfg, err := loadConfig(flag.NewFlagSet("migrate", flag.ExitOnError), args)
	if err != nil {
		return err
	}
	db, err := openStore(context.Background(), cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	slog.Info("database is up to date", "path", cfg.SQLitePath())
	return nil
}

func backup(args []string) error {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	out := fs.String("o", "", "output file")
	cfg, err := loadConfig(fs, args)
	if err != nil {
		return err
	}
	if *out == "" {
		return errors.New("backup: -o FILE is required")
	}
	ctx := context.Background()
	db, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.Backup(ctx, *out)
}

func serve(args []string) error {
	cfg, err := loadConfig(flag.NewFlagSet("serve", flag.ExitOnError), args)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	api.Version = version
	a, err := app.New(ctx, cfg, slog.Default())
	if err != nil {
		return err
	}
	defer a.Close()
	return a.Run(ctx)
}

func runChannel(args []string) error {
	fs := flag.NewFlagSet("channel", flag.ExitOnError)
	server := fs.String("server", os.Getenv("UPSTREAMR_URL"), "upstreamr base URL")
	token := fs.String("token", "", "agent token (prefer UPSTREAMR_TOKEN)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *token == "" {
		*token = os.Getenv("UPSTREAMR_TOKEN")
	}
	if *server == "" || *token == "" {
		return errors.New("channel: -server (or UPSTREAMR_URL) and UPSTREAMR_TOKEN are required")
	}
	// stdout carries the MCP protocol, so logs go to stderr
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sh := &channel.Shim{Server: *server, Token: *token, In: os.Stdin, Out: os.Stdout, Log: log}
	return sh.Run(ctx)
}
