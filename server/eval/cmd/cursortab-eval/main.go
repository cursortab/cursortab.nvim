// cursortab-eval runs the cursortab evaluation harness.
//
// Subcommands:
//
//	run              Replay cassettes through the engine and report quality.
//	record           Hit real provider APIs and capture responses as cassettes.
//	record-copilot   Record Copilot cassettes by driving a running Neovim.
//	record-windsurf  Record Windsurf cassettes by driving a running Neovim.
//
// Cassettes live in a directory next to each scenario .txtar, one
// <target>.ndjson per target holding the interactions of every cursor
// position.
// Recording is the only time this tool touches the network: run is fully
// offline and deterministic.
package main

import (
	"fmt"
	"os"

	"cursortab/logger"
)

func main() {
	// The harness runs hundreds of engines and reports their errors in the
	// report, so engine logs would only drown it.
	logger.SetLevel(logger.LogLevelOff)

	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	sub := os.Args[1]
	args := os.Args[2:]
	var err error
	switch sub {
	case "run":
		err = runCmd(args)
	case "record":
		err = recordCmd(args)
	case "record-copilot":
		err = recordCopilotCmd(args)
	case "record-windsurf":
		err = recordWindsurfCmd(args)
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", sub)
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `cursortab-eval - cursortab provider evaluation harness

USAGE:
  cursortab-eval <command> [flags]

COMMANDS:
  run              Replay cassettes and emit quality reports
  record           Hit real provider APIs and capture cassettes (HTTP targets)
  record-copilot   Drive an external nvim session to capture Copilot NES cassettes
  record-windsurf  Drive an external nvim session to capture Windsurf cassettes
  help             Show this help

Run "cursortab-eval <command> --help" for command-specific flags.`)
}
