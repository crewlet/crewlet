package main

import (
	"bytes"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
)

// CODEX-ALIVE SAYS WHETHER THE SERVER STILL TAKES A DIAL, the fact a failed
// turn's run is decided on: one that takes it serves, so the turn failed on its
// own; one whose socket refuses it, or is gone, went with the run's work; and a
// dial that fails otherwise cannot tell either.
//
// Mutation: read a refused dial as a server that serves, or any failed dial as
// a server gone.
func TestCodexAliveSaysWhetherTheServerStillTakesADial(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	serving := filepath.Join(dir, "serving.sock")
	ln, err := net.Listen("unix", serving)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	refusing := filepath.Join(dir, "refusing.sock")
	gone, err := net.Listen("unix", refusing)
	if err != nil {
		t.Fatal(err)
	}
	gone.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = gone.Close()
	for name, c := range map[string]struct {
		socket string
		want   int
	}{
		"a server that takes it":      {serving, exitDone},
		"a socket nothing listens on": {refusing, exitLost},
		"no socket at all":            {filepath.Join(dir, "none.sock"), exitLost},
		"a dial that cannot be made":  {filepath.Join(dir, strings.Repeat("x", 200)), exitError},
	} {
		var stderr bytes.Buffer
		if got := runCodexAlive(t.Context(), flags{socket: c.socket}, nil, io.Discard, &stderr, nil); got != c.want {
			t.Errorf("%s: it exited %d (%s), want %d", name, got, stderr.String(), c.want)
		}
	}
}
