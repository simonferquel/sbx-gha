// Command sbx-gha runs a fleet of ephemeral GitHub Actions runners in Docker cloud sandboxes.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// Set at build time through -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("sbx-gha", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { printUsage(stderr) }

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	switch command := flags.Arg(0); command {
	case "version":
		if flags.NArg() > 1 {
			fmt.Fprintf(stderr, "version takes no arguments, got %q\n\n", flags.Args()[1:])
			break
		}
		fmt.Fprintf(stdout, "sbx-gha %s (commit %s)\n", version, commit)
		return 0
	case "config":
		return runConfig(flags.Args()[1:], stdout, stderr)
	case "run":
		return runController(flags.Args()[1:], stderr)
	default:
		if command != "" {
			fmt.Fprintf(stderr, "unknown command %q\n\n", command)
		}
	}
	printUsage(stderr)
	return 2
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, "Usage: sbx-gha <command>\n\nCommands:\n  version                          print the version and commit\n  config validate --config <path>  check a configuration file\n  run --config <path>              run the controller; also --log-format text|json and --log-level debug|info|warn|error\n")
}
