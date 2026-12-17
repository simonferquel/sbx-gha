package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/simonferquel/sbx-gha/internal/config"
)

func runConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "validate" {
		fmt.Fprint(stderr, "config needs the subcommand validate\n\n")
		printUsage(stderr)
		return 2
	}

	flags := flag.NewFlagSet("sbx-gha config validate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { printUsage(stderr) }
	path := flags.String("config", "", "path of the configuration file")
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *path == "" || flags.NArg() > 0 {
		fmt.Fprint(stderr, "config validate takes --config <path> and no other argument\n\n")
		printUsage(stderr)
		return 2
	}

	if _, err := config.Load(*path); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "%s: configuration is valid\n", *path)
	return 0
}
