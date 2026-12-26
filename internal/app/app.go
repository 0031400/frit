// Package app wires the CLI to the server, client, and embedded Web UI.
package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"frit/internal/client"
	"frit/internal/config"
	"frit/internal/server"
	"frit/internal/web"
)

const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

// Build metadata injected at link time via -ldflags "-X frit/internal/app.Version=...".
var (
	Version = "dev"
	Commit  = ""
	Date    = ""
)

const usageText = `frit - TCP tunnel with AES-256-GCM encryption and JWT Web UI

Usage:
  frit server -c <config.json>
  frit client -c <config.json>
  frit version
  frit help

Commands:
  server    Run the tunnel server
  client    Run the tunnel client
  version   Print version information
  help      Show this help message

Flags:
  -c <file> Path to JSON configuration file
`

// Run executes one CLI invocation and returns the process exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return ExitUsage
	}

	mode := args[0]
	switch mode {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return ExitOK
	case "version", "-v", "--version":
		if Commit != "" && Date != "" {
			fmt.Fprintf(stdout, "frit %s (%s, %s)\n", Version, Commit, Date)
		} else if Commit != "" {
			fmt.Fprintf(stdout, "frit %s (%s)\n", Version, Commit)
		} else {
			fmt.Fprintf(stdout, "frit %s\n", Version)
		}
		return ExitOK
	case "server", "client":
	default:
		fmt.Fprintf(stderr, "frit: unknown command %q\n\n", mode)
		fmt.Fprint(stderr, usageText)
		return ExitUsage
	}

	fs := flag.NewFlagSet("frit "+mode, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	configPath := fs.String("c", "", "configuration file")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usageText)
			return ExitOK
		}
		fmt.Fprint(stderr, usageText)
		return ExitUsage
	}
	if *configPath == "" || fs.NArg() > 0 {
		fmt.Fprintf(stderr, "frit %s: -c <config file> is required and takes no other arguments\n\n", mode)
		fmt.Fprint(stderr, usageText)
		return ExitUsage
	}

	switch mode {
	case "server":
		cfg, err := config.LoadServer(*configPath)
		if err != nil {
			fmt.Fprintf(stderr, "config error: %v\n", err)
			return ExitUsage
		}
		logger := newLogger(stderr, cfg.Debug)
		srv := server.New(*cfg, logger)
		var webSrv *web.Server
		if cfg.Web != nil && cfg.Web.Listen != "" {
			webSrv = web.NewForServer(*cfg.Web, srv, logger)
		}
		if err := runWithWeb(ctx, srv.Run, webSrv); err != nil {
			fmt.Fprintf(stderr, "server error: %v\n", err)
			return ExitError
		}
	case "client":
		cfg, err := config.LoadClient(*configPath)
		if err != nil {
			fmt.Fprintf(stderr, "config error: %v\n", err)
			return ExitUsage
		}
		logger := newLogger(stderr, cfg.Debug)
		cli := client.New(*cfg, logger)
		var webSrv *web.Server
		if cfg.Web != nil && cfg.Web.Listen != "" {
			webSrv = web.NewForClient(*cfg.Web, cli, logger)
		}
		if err := runWithWeb(ctx, cli.Run, webSrv); err != nil {
			fmt.Fprintf(stderr, "client error: %v\n", err)
			return ExitError
		}
	}
	return ExitOK
}

func runWithWeb(ctx context.Context, mainRun func(context.Context) error, webSrv *web.Server) error {
	if webSrv == nil {
		return mainRun(ctx)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := mainRun(runCtx); err != nil {
			errCh <- err
			cancel()
		}
	}()
	go func() {
		defer wg.Done()
		if err := webSrv.Run(runCtx); err != nil {
			errCh <- err
			cancel()
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			return err
		}
	}
	return nil
}

// Main runs the CLI with signal handling and the process standard streams.
func Main(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		stop()
	}()
	return Run(ctx, args, os.Stdout, os.Stderr)
}

func newLogger(w io.Writer, debug bool) *slog.Logger {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	handler := slog.NewTextHandler(w, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && len(groups) == 0 {
				a.Value = slog.StringValue(a.Value.Time().Format("2006-01-02 15:04:05"))
			}
			return a
		},
	})
	return slog.New(handler)
}
