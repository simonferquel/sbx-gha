package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/simonferquel/sbx-gha/internal/config"
	"github.com/simonferquel/sbx-gha/internal/controller"
)

func runController(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("sbx-gha run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { printUsage(stderr) }
	path := flags.String("config", "", "path of the configuration file")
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
	logger := slog.New(controller.NewRedactingHandler(slog.NewTextHandler(stderr, nil), redactor))
	deps, err := controller.Connect(cfg, creds, controller.BuildInfo{Version: version, Commit: commit}, logger)
	if err != nil {
		fmt.Fprintf(stderr, "%s\n", redactor.String(err.Error()))
		return 1
	}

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
