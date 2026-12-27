package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// THE HELPER IS A BOX'S END OF A RUN, and gives none to a box that has a network,
// which it finds out for itself. Whichever this machine is, the run is the
// engine's: its child ran, or no child did and the engine says why.
//
// Mutation: have box-run do nothing, or be named otherwise than [boxrun.Command]
// names it.
func TestABoxsRunIsCarriedByTheHelper(t *testing.T) {
	t.Parallel()
	open := false
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range interfaces {
		open = open || i.Flags&net.FlagUp != 0 && i.Flags&net.FlagLoopback == 0
	}
	// This binary, as the helper, with the arguments that it is started with.
	helper := "#!/bin/sh\nNOTEHELPER_TEST_ARGS=\"[\\\"$1\\\",\\\"$2\\\"]\"\nexport NOTEHELPER_TEST_ARGS\nexec '" + os.Args[0] + "'\n"
	at := filepath.Join(t.TempDir(), "helper")
	box, err := boxrun.Open(t.Context(), func(ctx context.Context, _ []string, stdin io.Reader, stdout, stderr io.Writer) error {
		argv := boxrun.Command(at)
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		in, err := cmd.StdinPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			return err
		}
		go func() { _, _ = io.Copy(in, stdin) }()
		return cmd.Wait()
	}, func(string) ([]byte, error) { return []byte(helper), nil }, nil)
	if open {
		if err == nil || !strings.Contains(err.Error(), "network") {
			t.Fatalf("a box with a network is there for a run: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	out, err := box.Run(t.Context(), boxrun.Job{Child: childrun.Spec{
		Binary: "/bin/sh", Args: []string{"-c", "cat; echo $SAID"}, Env: []string{"SAID=in the box"}, Dir: t.TempDir(),
		Stdin: strings.NewReader("on stdin, "), Grace: time.Second,
	}})
	if err != nil || out.Stdout != "on stdin, in the box\n" {
		t.Fatalf("the run came back as %+v, %v", out, err)
	}
}

// A HARNESS IN A BOX REACHES ITS TOOLS BY THE HELPER, both ways and to the last
// answer: the harness's end of stdin is told on, not taken for the end of all.
//
// Mutation: hand mcp-relay its socket by another flag.
func TestTheHelperRelaysToTheToolSocket(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	asked := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			asked <- err.Error()
			return
		}
		defer func() { _ = conn.Close() }()
		all, _ := io.ReadAll(bufio.NewReader(conn))
		asked <- string(all)
		_, _ = io.WriteString(conn, "answered")
	}()
	code, stdout, stderr := fire(t, []string{"-adapter", "mcp-relay", "-socket", socket}, "asked", museEnv)
	_ = ln.Close() // for a relay that never came
	if got := <-asked; code != exitDone || stdout != "answered" || got != "asked" || stderr != "" {
		t.Errorf("the relay ended with %d, the engine heard %q and the harness %q: %s", code, got, stdout, stderr)
	}
}

// A HARNESS THAT ENDS IS NOT KEPT WAITING BY ITS TOOL SERVER: told to go as harnesses tell
// one, by a signal, the relay goes, though the engine's end and the harness's still stand.
// Each answer of a run in a box would else take the time that the harness gives it.
//
// Mutation: have mcp-relay take no notice of its context, which is what has the signals.
func TestARelayGoesWhenItIsToldTo(t *testing.T) {
	t.Parallel()
	for _, told := range []os.Signal{syscall.SIGINT, syscall.SIGTERM} {
		socket := filepath.Join(t.TempDir(), "s")
		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		relay := exec.CommandContext(t.Context(), os.Args[0])
		relay.Env = append(os.Environ(), `NOTEHELPER_TEST_ARGS=["-adapter","mcp-relay","-socket","`+socket+`"]`)
		if _, err = relay.StdinPipe(); err == nil {
			err = relay.Start()
		}
		if err != nil {
			t.Fatal(err)
		}
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if err := relay.Process.Signal(told); err != nil {
			t.Fatal(err)
		}
		gone := make(chan error, 1)
		go func() { gone <- relay.Wait() }()
		select {
		case err := <-gone:
			if err != nil {
				t.Errorf("told by %s, it went with %v", told, err)
			}
		case <-time.After(20 * time.Second): //fixedwait:liveness
			t.Errorf("told by %s, it stayed", told)
		}
	}
}

// ITS COMMAND LINE IS ALL THAT IT READS, so what is missing there is said.
func TestARelayWithoutASocketSaysSo(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"-socket", "s.sock"}} {
		code, stdout, stderr := fire(t, append([]string{"-adapter", "mcp-relay"}, args...), "", museEnv)
		if code != exitUsage || stdout != "" || !strings.Contains(stderr, "-socket") {
			t.Errorf("mcp-relay %v ended with %d, %q and %q", args, code, stdout, stderr)
		}
	}
	var said bytes.Buffer
	gone := filepath.Join(t.TempDir(), "gone")
	if code, _ := runOnce(t.Context(), []string{"-adapter", "mcp-relay", "-socket", gone}, museEnv, strings.NewReader(""), io.Discard, &said); code != exitError || !strings.Contains(said.String(), gone) {
		t.Errorf("a socket that is gone ended it with %d and %q", code, &said)
	}
}
