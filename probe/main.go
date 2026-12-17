// Command probe checks assumptions of sbx-gha against the real Docker cloud sandboxes service.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"time"
)

type check func(ctx context.Context, rep *Report) error

var checks = map[string]check{
	"basics":           checkBasics,
	"lifecycle":        checkLifecycle,
	"unattended-start": checkUnattendedStart,
	"listing":          checkListing,
	"unattended-check": checkUnattendedCheck,
	"cleanup":          checkCleanup,
	"kit-combos":       checkKitCombos,
	"custom-kit":       checkCustomKit,
	"docker":           checkDocker,
	"mixins":           checkMixins,
	"network":          checkNetwork,
	"concurrency":      checkConcurrency,
	"runner":           checkRunner,
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: probe <check>")
		os.Exit(2)
	}
	name := os.Args[1]
	run, ok := checks[name]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown check %q\n", name)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 40*time.Minute)
	defer cancel()

	rep := newReport(name)
	err := run(ctx, rep)
	if err != nil {
		rep.Set("fatal_error", describeErr(err))
	}
	if writeErr := rep.Write(); writeErr != nil {
		fmt.Fprintln(os.Stderr, "write report:", writeErr)
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "check failed:", describeErr(err))
		os.Exit(1)
	}
}
