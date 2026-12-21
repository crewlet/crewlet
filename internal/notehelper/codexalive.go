package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"syscall"
	"time"
)

// runCodexAlive is -adapter codex-alive: run by a held run's script on a turn
// that failed, it dials the app-server's -socket once and exits 0 where the
// server takes the dial (it still serves: the turn failed on its own), 3
// ([exitLost]) where the socket refuses it or is gone (the server went, and the
// run's work with it), and 1 where it cannot tell. A dial is the fact itself,
// answered at once, where a server's process being alive is not.
func runCodexAlive(ctx context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	if f.socket == "" {
		fmt.Fprintln(stderr, "notehelper: codex-alive takes -socket, the app-server's socket")
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(ctx, aliveDialBound)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", f.socket)
	switch {
	case err == nil:
		_ = conn.Close()
		return exitDone
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(stderr, "notehelper: codex-alive: the app-server is gone: %v\n", err)
		return exitLost
	default:
		fmt.Fprintf(stderr, "notehelper: codex-alive: cannot tell whether the app-server serves: %v\n", err)
		return exitError
	}
}

// aliveDialBound only ends a pathological hang: a unix socket's connect is
// answered at once, taken or refused, and a dial it ends cannot tell, never
// reads as lost. Ten seconds is far past any connect and short of a run's wait.
const aliveDialBound = 10 * time.Second
