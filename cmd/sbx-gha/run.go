package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/controller"
	"github.com/simonferquel/sbx-gha/internal/metrics"
)

var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

func runController(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("sbx-gha run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { printUsage(stderr) }
	path := flags.String("config", "", "path of the configuration file")
	logFormat := flags.String("log-format", "text", "log format: text or json")
	logLevel := flags.String("log-level", "info", "log level: debug, info, warn or error")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *path == "" || flags.NArg() > 0 {
		fmt.Fprint(stderr, "run takes --config <path> and no other argument\n\n")
		printUsage(stderr)
		return 2
	}
	level, err := parseLogFlags(*logFormat, *logLevel)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n\n", err)
		printUsage(stderr)
		return 2
	}

	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	creds, err := controller.LoadCredentials(cfg, os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}

	redactor := controller.NewRedactor(creds.Secrets()...)
	logger := newLogger(stderr, *logFormat, level, redactor)
	httpListener, err := listenHTTP(cfg.Controller.ListenAddress)
	if err != nil {
		fmt.Fprintf(stderr, "start the HTTP server: %v\n", err)
		return 1
	}
	if httpListener != nil {
		defer httpListener.Close()
	}
	deps, err := controller.Connect(cfg, creds, controller.BuildInfo{Version: version, Commit: commit}, logger)
	if err != nil {
		fmt.Fprintf(stderr, "%s\n", redactor.String(err.Error()))
		return 1
	}

	deps.HTTPListener = httpListener
	deps.Metrics = metrics.New(version, commit)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	go cancelOnSignal(cancel, signals, stderr, os.Exit)

	controller.Run(ctx, cfg, deps)
	return 0
}

// cancelOnSignal cancels on the first signal, and exits at once with a failure code on the second.
func cancelOnSignal(cancel context.CancelFunc, signals <-chan os.Signal, stderr io.Writer, exit func(int)) {
	<-signals
	cancel()
	<-signals
	fmt.Fprint(stderr, "second signal received, exiting without cleanup\n")
	exit(1)
}

func parseLogFlags(format, level string) (slog.Level, error) {
	if format != "text" && format != "json" {
		return 0, fmt.Errorf("--log-format must be text or json, got %q", format)
	}
	parsed, ok := logLevels[level]
	if !ok {
		return 0, fmt.Errorf("--log-level must be debug, info, warn or error, got %q", level)
	}
	return parsed, nil
}

// newLogger writes logs in the given format, and redacts the secrets whichever format is chosen.
func newLogger(w io.Writer, format string, level slog.Level, redactor controller.Redactor) *slog.Logger {
	options := &slog.HandlerOptions{Level: level}
	var handler slog.Handler = slog.NewTextHandler(w, options)
	if format == "json" {
		handler = slog.NewJSONHandler(w, options)
	}
	return slog.New(controller.NewRedactingHandler(handler, redactor))
}

// listenHTTP binds the address of the HTTP endpoints. It binds nothing when the address is empty.
func listenHTTP(address string) (net.Listener, error) {
	if address == "" {
		return nil, nil
	}
	return net.Listen("tcp", address)
}
