package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"

	"cursortab/buffer"
	"cursortab/scenario"
)

// recordWindsurfCmd records Windsurf cassettes from the Windsurf language
// server of a running Neovim that has the Codeium extension and cursortab
// loaded.
//
// Usage:
//
//	# In a terminal, start nvim with a listening socket:
//	nvim --listen /tmp/nvim-eval.sock
//	# (make sure Codeium/Windsurf is installed and running in that nvim)
//
//	# In another terminal:
//	just eval-record-windsurf /tmp/nvim-eval.sock --missing
//
// The runs go through the engine and the Windsurf provider as in replay,
// with the port and API key of the language server that the plugin reports,
// so the recorded requests are those replay sends, accepts included.
func recordWindsurfCmd(args []string) error {
	fs := flag.NewFlagSet("record-windsurf", flag.ContinueOnError)
	var (
		dir    = fs.String("scenarios", "eval/scenarios", "directory of .txtar scenario fixtures")
		sock   = fs.String("nvim", "", "path to a running nvim listen socket (required; start nvim with --listen <path>)")
		target = fs.String("target", "windsurf", "target name to write cassettes under")
		sel    = selectionFlags(fs)
	)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *sock == "" {
		*sock = os.Getenv("NVIM")
	}
	if *sock == "" {
		return fmt.Errorf("--nvim <socket> required (or set $NVIM). Start nvim with: nvim --listen /tmp/nvim-eval.sock")
	}

	scenarios, err := loadScenarios(*dir)
	if err != nil {
		return err
	}

	n, closeNvim, err := dialNvim(*sock)
	if err != nil {
		return fmt.Errorf("connect nvim: %w", err)
	}
	defer closeNvim()

	server := buffer.New(n, 0)
	info, err := server.GetWindsurfInfo()
	if err != nil {
		return fmt.Errorf("get windsurf info: %w", err)
	}
	if !info.Healthy {
		return fmt.Errorf("windsurf server not healthy (is the Codeium extension running?)")
	}

	selected, skipped, undeclared := sel.apply(scenarios, *target)
	return recordRuns(selected, *target, nil, scenario.Config{
		Transport:    http.DefaultTransport,
		WindsurfInfo: server,
	}, skipped, undeclared)
}
