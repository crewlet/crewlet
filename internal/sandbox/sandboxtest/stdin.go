package sandboxtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// The commands the exec rows run: [StdinSum] says what its input was as
// POSIX cksum does, a CRC and a length, so a box's output stays a line however
// much it reads; [StdinUnread] reads none of it; [EnvSaid] says its
// $CREWLET_ROW, [EnvSum] what cksum says of that and then of its input, and
// [EnvSumFailed] that too, then why on stderr, its last command's exit 3.
const (
	StdinSum     = "cksum"
	StdinUnread  = "true"
	EnvSaid      = `printf '%s' "$CREWLET_ROW"`
	EnvSum       = `printf '%s' "$CREWLET_ROW" | cksum; cksum`
	EnvSumFailed = EnvSum + `; echo why >&2; (exit 3)`
)

// stdinBytes is more than any pipe holds (a Linux pipe's buffer grows to 1
// MiB at most), so a box that hands its input on only while a pipe has room
// is caught: the command reads it all, the copy blocks on none.
const stdinBytes = 3 << 20

// AnswerExec answers the exec rows' commands for the twin, whose Exec runs
// none ([sandbox.FakeSandbox.ExecFunc]): [StdinSum] reads what it is handed
// to its end, as cksum does, [StdinUnread] reads none of it, and [EnvSaid],
// [EnvSum] and [EnvSumFailed] say their environment's row. A comment before one
// is a shell's to pass over.
func AnswerExec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if comment, rest, more := strings.Cut(cmd, "\n"); more && strings.HasPrefix(comment, "#") {
		cmd = rest
	}
	switch cmd {
	case EnvSumFailed:
		res, err := AnswerExec(ctx, EnvSum, opts)
		res.ExitCode, res.Stderr = 3, "why\n"
		return res, err
	case EnvSaid:
		return sandbox.ExecResult{Stdout: opts.Env["CREWLET_ROW"]}, nil
	case StdinSum, EnvSum:
		in := opts.Stdin
		if in == nil {
			in = bytes.NewReader(nil)
		}
		got, err := io.ReadAll(in)
		if err != nil {
			// As cksum's: a read that fails is the command's exit, not the exec's.
			return sandbox.ExecResult{ExitCode: 1, Stderr: err.Error()}, nil //nolint:nilerr // the command's failure
		}
		said := Cksum(got)
		if cmd == EnvSum {
			said = Cksum([]byte(opts.Env["CREWLET_ROW"])) + said
		}
		return sandbox.ExecResult{Stdout: said}, nil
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

// stalled is an input that hands nothing on until its test ends, its first
// Read signalled on reading, as a source whose writer is held up elsewhere.
type stalled struct {
	reading chan struct{}
	once    sync.Once
	end     <-chan struct{}
}

func newStalled(t *testing.T) *stalled {
	end := make(chan struct{})
	t.Cleanup(func() { close(end) })
	return &stalled{reading: make(chan struct{}), end: end}
}

func (s *stalled) Read([]byte) (int, error) {
	s.once.Do(func() { close(s.reading) })
	<-s.end
	return 0, io.EOF
}

// AN EXEC IS NEVER HELD BY AN INPUT THAT STALLS: a command that ends without
// reading it returns at its end, one that reads it ends at its timeout (exit
// 124) or its caller's cancel, and each returns while the input still stalls.
//
// Mutation: have the exec wait for its input's copy (os/exec's own Stdin, a
// release that waits on the Read in flight), and a row never returns.
func testAnExecIsNeverHeldByAnInputThatStalls(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	res, err := box.Exec(t.Context(), StdinUnread, sandbox.ExecOptions{Stdin: newStalled(t)})
	if err != nil || res.ExitCode != 0 {
		t.Errorf("a command that read none of a stalled input = exit %d, %v (%s); want it ended, exit 0",
			res.ExitCode, err, res.Stderr)
	}
	res, err = box.Exec(t.Context(), StdinSum, sandbox.ExecOptions{Stdin: newStalled(t), TimeoutSec: 0.5})
	if err != nil || res.ExitCode != 124 {
		t.Errorf("a command reading a stalled input past its timeout = exit %d, %v (%s); want exit 124",
			res.ExitCode, err, res.Stderr)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in := newStalled(t)
	go func() {
		<-in.reading
		cancel()
	}()
	if _, err := box.Exec(ctx, StdinSum, sandbox.ExecOptions{Stdin: in}); !errors.Is(err, context.Canceled) {
		t.Errorf("a command reading a stalled input, its caller cancelling = %v, want the cancel", err)
	}
}

// errBroken is what an input that fails part way fails with.
var errBroken = errors.New("the input's source broke")

// AN EXEC WHOSE INPUT FAILS IS AN ERROR, naming the source's own: the command
// sees only an early end, which it cannot tell from the input's own.
//
// Mutation: answer the command's exit alone, and the truncated input passes
// as whole.
func testAnExecWhoseInputFailsIsAnError(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	in := io.MultiReader(bytes.NewReader([]byte("part of it\n")), iotest.ErrReader(errBroken))
	res, err := box.Exec(t.Context(), StdinSum, sandbox.ExecOptions{Stdin: in})
	if !errors.Is(err, errBroken) {
		t.Errorf("a command whose input broke = exit %d, %v (%s); want the source's error", res.ExitCode, err,
			res.Stderr)
	}
}

// EXECS AT ONCE EACH RUN IN THEIR OWN ENVIRONMENT: a backend that hands a
// command its environment through anything shared between execs (a file) hands
// one another's.
//
// Mutation: write a container box's execs one env file, and a row reads
// another's.
func testExecsAtOnceEachRunInTheirOwnEnvironment(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	const execs = 16
	var wg sync.WaitGroup
	for i := range execs {
		wg.Go(func() {
			want := "row-" + strconv.Itoa(i)
			res, err := box.Exec(t.Context(), EnvSaid, sandbox.ExecOptions{Env: map[string]string{"CREWLET_ROW": want}})
			if err != nil || res.ExitCode != 0 || res.Stdout != want {
				t.Errorf("an exec among %d at once said %q (exit %d, %v: %s), want its own %q", execs, res.Stdout,
					res.ExitCode, err, res.Stderr, want)
			}
		})
	}
	wg.Wait()
}

// A COMMAND IS HANDED A VALUE BYTE FOR BYTE, and its own input beside it: a key of
// several lines, what a value ends in, bytes that are no text.
//
// Mutation: drop a value that holds a line break, or cut what it ends in.
func testACommandIsHandedAValueByteForByte(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	for name, value := range map[string]string{
		"a key":           "-----BEGIN KEY-----\nMIIE\nqwer==\n-----END KEY-----\n",
		"line breaks":     "\n\r\n x \n\n",
		"a shell's words": "it's \"$HOME\" `id` $(id) \\n \\",
		"no text":         "\x01\x81\x88\xfe\xff",
	} {
		for form, in := range map[string][]byte{"with no input": nil, "beside an input": []byte("\x00own\ninput")} {
			opts := sandbox.ExecOptions{Env: map[string]string{"CREWLET_ROW": value}}
			if in != nil {
				opts.Stdin = bytes.NewReader(in)
			}
			res, err := box.Exec(t.Context(), EnvSum, opts)
			if want := Cksum([]byte(value)) + Cksum(in); err != nil || res.ExitCode != 0 || res.Stdout != want {
				t.Errorf("%s %s: the command's sums are %q (exit %d, %v: %s), want %q", name, form, res.Stdout,
					res.ExitCode, err, res.Stderr, want)
			}
		}
	}
}

// A COMMAND RUNS WHATEVER ITS LENGTH: one no argument holds, Linux taking under
// 128 KiB of one, runs as a short one does, with its environment, its input or none,
// and its last command's exit.
//
// Mutations, each red: hand a backend's shell every command as its argument; leave a
// long one's exit to whatever its frame ends in.
func testACommandRunsWhateverItsLength(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	const row = "it's\na row\n"
	for _, size := range []int{len(EnvSumFailed), 128<<10 - 1, 128 << 10, 512 << 10} {
		cmd := EnvSumFailed
		if comment := size - len(cmd); comment > 0 {
			cmd = "#" + strings.Repeat("h", comment-2) + "\n" + cmd
		}
		for form, in := range map[string][]byte{"with no input": nil, "beside an input": []byte("\x00own\ninput")} {
			opts := sandbox.ExecOptions{Env: map[string]string{"CREWLET_ROW": row}}
			if in != nil {
				opts.Stdin = bytes.NewReader(in)
			}
			res, err := box.Exec(t.Context(), cmd, opts)
			if want := Cksum([]byte(row)) + Cksum(in); err != nil || res.ExitCode != 3 || res.Stdout != want || res.Stderr != "why\n" {
				t.Errorf("a command of %d bytes %s said %q and %.200q (exit %d, %v), want %q, why and exit 3", len(cmd),
					form, res.Stdout, res.Stderr, res.ExitCode, err, want)
			}
		}
	}
}
