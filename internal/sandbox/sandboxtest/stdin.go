package sandboxtest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// The commands the stdin rows run: [StdinSum] says what its input was as
// POSIX cksum does, a CRC and a length, so a box's output stays a line however
// much it reads; [StdinUnread] reads none of it.
const (
	StdinSum    = "cksum"
	StdinUnread = "true"
)

// stdinBytes is more than any pipe holds (a Linux pipe's buffer grows to 1
// MiB at most), so a box that hands its input on only while a pipe has room
// is caught: the command reads it all, the copy blocks on none.
const stdinBytes = 3 << 20

// AnswerStdin answers the stdin rows' commands for the twin, whose Exec runs
// none ([sandbox.FakeSandbox.ExecFunc]): [StdinSum] reads what it is handed
// to its end, as cksum does, and [StdinUnread] reads none of it.
func AnswerStdin(_ context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	switch cmd {
	case StdinSum:
		in := opts.Stdin
		if in == nil {
			in = bytes.NewReader(nil)
		}
		got, err := io.ReadAll(in)
		if err != nil {
			// As cksum's: a read that fails is the command's exit, not the exec's.
			return sandbox.ExecResult{ExitCode: 1, Stderr: err.Error()}, nil //nolint:nilerr // the command's failure
		}
		return sandbox.ExecResult{Stdout: Cksum(got)}, nil
	case StdinUnread:
		return sandbox.ExecResult{}, nil
	}
	return sandbox.ExecResult{ExitCode: 127, Stderr: cmd + ": not found"}, nil
}

// cksumTable is POSIX cksum's CRC table: the polynomial 0x04C11DB7, most
// significant bit first, which hash/crc32's reflected tables are not.
var cksumTable = func() (t [256]uint32) {
	for i := range t {
		c := uint32(i) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04C11DB7
			} else {
				c <<= 1
			}
		}
		t[i] = c
	}
	return t
}()

// Cksum is the line POSIX cksum prints for content read on its stdin: the
// CRC of the bytes and then of their length, least significant byte first and
// no more bytes than it needs, complemented; then the length.
func Cksum(content []byte) string {
	var crc uint32
	add := func(b byte) { crc = crc<<8 ^ cksumTable[byte(crc>>24)^b] }
	for _, b := range content {
		add(b)
	}
	for n := len(content); n > 0; n >>= 8 {
		add(byte(n))
	}
	return fmt.Sprintf("%d %d\n", ^crc, len(content))
}

// AN EXEC HANDS ITS STDIN TO THE COMMAND, BYTE FOR BYTE: none, a few bytes,
// and more than any pipe holds, each read to its end by the command; a nil
// Stdin is an input already at its end, never one left open to wait on; and
// a command that reads none of a large input still ends, its exit its own.
//
// Mutation: drop Stdin in a backend (a runtime's exec without -i, a pod's
// script still on /dev/null), or copy only what one pipe holds, and a row
// goes red.
func testAnExecHandsItsStdinToTheCommand(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	ctx := t.Context()
	for _, c := range []struct {
		name string
		in   []byte
		nilt bool
	}{
		{"nil", nil, true}, {"empty", []byte{}, false}, {"a line", []byte("one line\n"), false},
		{"past a pipe", pattern(stdinBytes), false},
	} {
		var opts sandbox.ExecOptions
		if !c.nilt {
			opts.Stdin = bytes.NewReader(c.in)
		}
		res, err := box.Exec(ctx, StdinSum, opts)
		if want := Cksum(c.in); err != nil || res.ExitCode != 0 || res.Stdout != want {
			t.Errorf("%s: %s read %q (exit %d, %v: %s), want %q", c.name, StdinSum, res.Stdout, res.ExitCode, err,
				res.Stderr, want)
		}
	}
	res, err := box.Exec(ctx, StdinUnread, sandbox.ExecOptions{Stdin: bytes.NewReader(pattern(stdinBytes))})
	if err != nil || res.ExitCode != 0 {
		t.Errorf("a command reading none of its stdin = exit %d, %v (%s); want it ended, exit 0", res.ExitCode, err,
			res.Stderr)
	}
}

// A BACKGROUND JOB IS HANDED NO STDIN: it outlives the reader its caller
// holds, so a start carrying one is refused, starting nothing.
//
// Mutation: drop the refusal in a backend, and its start is taken.
func testABackgroundJobIsHandedNoStdin(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	id, err := box.StartBackground(t.Context(), StdinSum, sandbox.ExecOptions{Stdin: bytes.NewReader([]byte("x"))})
	if err == nil {
		t.Errorf("StartBackground with a stdin started job %q, want it refused", id)
	}
}
