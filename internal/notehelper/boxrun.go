package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/crewlet/crewlet/internal/mcprelay"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
)

// A BOX WITH NO NETWORK carries one harness run of the engine's own calls, and
// this is what stands in it: box-run, the box's end of the run
// ([boxrun.Do]), and mcp-relay, the one MCP server its harness starts, which on
// the engine's host is the engine's own binary. Neither reads the environment,
// and neither knows which harness it serves.

// runBoxRun does the run that the engine hands over on stdin, and says on stdout
// what became of it.
func runBoxRun(ctx context.Context, _ flags, stdin io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	if err := boxrun.Do(ctx, stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "notehelper: box-run:", err)
		return exitError
	}
	return exitDone
}

// runMCPRelay relays between the harness and -socket, the engine's tool session as
// the box has it.
func runMCPRelay(ctx context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	if !filepath.IsAbs(f.socket) {
		fmt.Fprintln(stderr, "notehelper: mcp-relay takes -socket, the absolute path of the engine's tool socket")
		return exitUsage
	}
	if mcprelay.Run(ctx, []string{f.socket}, stdin, stdout, stderr) != nil {
		return exitError // which it said on stderr
	}
	return exitDone
}
