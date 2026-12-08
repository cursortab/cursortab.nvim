// Command cursortab is the completion server of cursortab.nvim.
//
// Each Neovim starts its own server as a job and talks msgpack-RPC with it
// over stdin and stdout. The server runs one session and exits when Neovim
// closes its stdin.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"cursortab/logger"
)

// Version is the cursortab server version. It is updated automatically by the release workflow.
var Version = "0.8.1" // AUTO-UPDATED by release workflow

// logMaxAge is how long the log of a Neovim that exited is kept.
const logMaxAge = 7 * 24 * time.Hour

func main() {
	version := flag.Bool("version", false, "print the version and exit")
	logPath := flag.String("log", "", "log file, in the state directory")
	flag.Parse()
	if *version {
		fmt.Println(Version)
		return
	}
	if err := run(*logPath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run serves the session of the editor on stdin and stdout, logging to
// logPath. The directory of the log is the state directory.
func run(logPath string) error {
	if logPath == "" {
		return errors.New("missing -log")
	}
	logPath, err := filepath.Abs(logPath)
	if err != nil {
		return err
	}
	stateDir := filepath.Dir(logPath)
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return fmt.Errorf("creating the state directory: %w", err)
	}
	f, err := os.OpenFile(logPath, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("opening the log file: %w", err)
	}
	ll := logger.NewLimitedLogger(f, logger.LogLevelInfo)
	defer ll.Close()
	pruneLogs(stateDir, logPath)

	// Only RPC messages go to stdout: anything else that writes to stdout
	// goes to stderr instead.
	rpcOut := os.Stdout
	os.Stdout = os.Stderr
	// A write to the editor after it exited fails instead of killing the
	// server, which still delivers pending metrics. Notify, unlike Ignore,
	// leaves the default SIGPIPE behavior to child processes such as git.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)

	logger.Info("server %s started (PID %d)", Version, os.Getpid())
	s, err := newSession(os.Stdin, rpcOut, loadOrCreateDeviceID(stateDir), logPath)
	if err != nil {
		return err
	}
	// Neovim stops the job with a termination signal, which would otherwise
	// kill the server before it delivers pending metrics.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		logger.Info("received %v", <-stop)
		s.end()
		os.Exit(0)
	}()
	err = s.serve()
	logger.Info("server stopped")
	return err
}

// pruneLogs removes the logs in stateDir of Neovims that exited and did not
// write them for logMaxAge. A log is named after the PID of its Neovim.
func pruneLogs(stateDir, own string) {
	paths, _ := filepath.Glob(filepath.Join(stateDir, "cursortab-*.log"))
	for _, path := range paths {
		if path == own {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "cursortab-"), ".log"))
		if err == nil && processRunning(pid) {
			continue
		}
		info, err := os.Stat(path)
		if err == nil && time.Since(info.ModTime()) > logMaxAge {
			os.Remove(path)
		}
	}
}

var logLevels = []string{"trace", "debug", "info", "warn", "error"}

// validateEnum checks that value is one of the valid options for the named field.
func validateEnum(value, field string, valid []string) error {
	if slices.Contains(valid, value) {
		return nil
	}
	return fmt.Errorf("invalid %s %q: must be one of %s", field, value, strings.Join(valid, ", "))
}
