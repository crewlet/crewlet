package boxrun

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

// A CALLER MAY NOT CARE WHERE ITS CHILD RAN: what a run in a box says of it is
// what a run on this machine says.
func TestAChildInABoxIsTheSameChild(t *testing.T) {
	t.Setenv("OF_THE_BOX", "the box's own")
	t.Setenv("OF_BOTH", "the box's")
	for role, stdin := range map[string]string{"echo": "a question", "fail": "", "die": "", "flood": "", "env": ""} {
		t.Run(role, func(t *testing.T) {
			spec := func(heard *[2]said) childrun.Spec {
				c := childOf(t, role, "OF_THE_BOX=the box's own", "OF_BOTH=the run's")
				if stdin != "" {
					c.Stdin = strings.NewReader(stdin)
				}
				c.Err = childrun.Stream{Kind: childrun.ReadToEnd, Keep: childrun.MaxOutput, OnLine: heard[1].line}
				return c
			}
			var here, there [2]said
			child := spec(&here)
			want, err := childrun.Run(t.Context(), child)
			if err != nil {
				t.Fatal(err)
			}
			again := spec(&there)
			again.Dir = child.Dir
			// What the box has already, the run doesn't tell it.
			again.Env = again.Env[1:]
			got, err := openAndRun(t.Context(), aBox(""), aHelper, Job{Child: again})
			if err != nil {
				t.Fatal(err)
			}
			if want.Cut != nil {
				// Where a flood is noticed is a matter of the moment.
				if got.Cut == nil || got.Cut.Why != want.Cut.Why || got.Cut.Stream != want.Cut.Stream ||
					!errors.Is(got.Cause, got.Cut) || got.Exited || len(got.Stdout) != len(want.Stdout) {
					t.Errorf("in a box it ended with %+v, caused by %v, exited %v, with %d bytes kept, and on this machine with %+v and %d bytes",
						got.Cut, got.Cause, got.Exited, len(got.Stdout), want.Cut, len(want.Stdout))
				}
				return
			}
			if !reflect.DeepEqual(got.Result, *want) {
				t.Errorf("in a box it ended as\n%+v\nand on this machine as\n%+v", got.Result, *want)
			}
			if !reflect.DeepEqual(here, there) {
				t.Errorf("in a box its lines were %q, and on this machine %q", there, here)
			}
		})
	}
}

// eachShell runs a case with a box's first command in each shell that an image may
// have for its sh, the command to put the helper at its argument.
func eachShell(t *testing.T, of func(t *testing.T, command func(ctx context.Context, at string) *exec.Cmd)) {
	for _, name := range []string{"dash", "bash", "busybox", "mksh"} {
		t.Run(name, func(t *testing.T) {
			shell := prereqtest.OnPath(t, name, "a box's first command runs in its image's sh, which may be "+name, "install "+name)
			tools := "/usr/bin:/bin"
			if name == "busybox" {
				// An image whose shell it is has no other tools.
				tools = t.TempDir()
				for _, tool := range []string{"uname", "head", "chmod"} {
					if err := os.Symlink(shell, filepath.Join(tools, tool)); err != nil {
						t.Fatal(err)
					}
				}
			}
			of(t, func(ctx context.Context, at string) *exec.Cmd {
				cmd := exec.CommandContext(ctx, shell)
				cmd.Args = append([]string{"sh"}, Command(at)[1:]...)
				cmd.Env = []string{"PATH=" + tools, standIn + "=box", procgrouptest.GORACE + "=" + procgrouptest.StandInRaceOptions()}
				return cmd
			})
		})
	}
}

// helperOf is a script of these lines as a helper, and behind them bytes that no
// shell gets to.
func helperOf(lines string) []byte {
	helper := []byte("#!/bin/sh\n" + lines + "\nexit\n")
	for i := range 3 << 20 {
		helper = append(helper, byte(i*i>>8))
	}
	return helper
}

// EVERY IMAGE'S SHELL TAKES THE HELPER WHOLE AND BECOMES IT, and the run behind it is
// not lost on the way.
func TestEveryShellBecomesItsHelper(t *testing.T) {
	helper := helperOf("exec '" + os.Args[0] + "' \"$@\"")
	eachShell(t, func(t *testing.T, command func(context.Context, string) *exec.Cmd) {
		at, machine := filepath.Join(t.TempDir(), "helper"), ""
		child := childOf(t, "echo")
		child.Stdin = strings.NewReader("a question")
		out, err := openAndRun(t.Context(), func(ctx context.Context, _ []string, stdin io.Reader, stdout, stderr io.Writer) error {
			cmd := command(ctx, at)
			cmd.Stdout, cmd.Stderr = stdout, stderr
			in, err := cmd.StdinPipe()
			if err != nil {
				return err
			}
			if err := cmd.Start(); err != nil {
				return err
			}
			go func() { _, _ = io.Copy(in, stdin) }()
			return cmd.Wait()
		}, func(uname string) ([]byte, error) {
			machine = uname
			return helper, nil
		}, Job{Child: child})
		if err != nil || out.Stdout != "a question" {
			t.Fatalf("it became %+v, %v", out, err)
		}
		if got, err := os.ReadFile(at); err != nil || !bytes.Equal(got, helper) {
			t.Errorf("its helper is %d bytes of %d, %v", len(got), len(helper), err)
		}
		if kernel, arch, two := strings.Cut(machine, " "); !two || kernel == "" || arch == "" {
			t.Errorf("it said that its machine is %q", machine)
		}
	})
}

// A SHELL ANSWERS FOR ITS HELPER ONCE IT IS WHOLE: what the engine says next is not
// the shell's to read, and a head may read ahead of what it was asked for.
//
// Mutation: have the box's first command say that it has the helper before it has.
func TestAShellAnswersForAWholeHelper(t *testing.T) {
	helper := helperOf("exit 0")
	eachShell(t, func(t *testing.T, command func(context.Context, string) *exec.Cmd) {
		dir := t.TempDir()
		at := filepath.Join(dir, "helper")
		cmd := command(t.Context(), at)
		// A FILE, which holds all that was said by the time it is read.
		said, err := os.Create(filepath.Join(dir, "said"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = said.Close() }()
		cmd.Stdout = said
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		half := len(helper) / 2
		_, _ = fmt.Fprintln(in, len(helper))
		_, _ = in.Write(helper[:half])
		for {
			// Past whatever it says before it, once a part of the helper is there.
			if part, err := os.Stat(at); err == nil && part.Size() > 0 {
				break
			}
			time.Sleep(time.Millisecond) //fixedwait:liveness
		}
		if soon, err := os.ReadFile(said.Name()); err != nil || strings.Contains(string(soon), handed) {
			t.Errorf("with half of its helper it said %q, %v", soon, err)
		}
		_, _ = in.Write(helper[half:])
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("its helper ended with %v", err)
		}
		if all, err := os.ReadFile(said.Name()); err != nil || !strings.HasSuffix(string(all), "\n"+handed+"\n") {
			t.Errorf("with all of it, it said %q, %v", all, err)
		}
	})
}

// A MACHINE THAT NO HELPER IS BUILT FOR is said in the words of whoever looked.
func TestABoxWithoutAHelperIsSaid(t *testing.T) {
	none := errors.New("there is no build for it")
	out, err := openAndRun(t.Context(), aBox(""), func(uname string) ([]byte, error) {
		if uname != aMachine {
			t.Errorf("the box said %q", uname)
		}
		return nil, none
	}, Job{Child: childOf(t, "echo")})
	if out != nil || !errors.Is(err, none) {
		t.Errorf("it ran %+v, %v", out, err)
	}
}

// THE PROOF COMES BEFORE THE RUN: a box that still has a network is told nothing,
// its credentials least of all.
func TestABoxWithANetworkIsToldNothing(t *testing.T) {
	const secret = "the-key-of-the-run"
	run := func(ctx context.Context, t *testing.T, open string) (out *Outcome, heard bool, err error) {
		var mu sync.Mutex
		var told bytes.Buffer
		job := Job{Child: childOf(t, "echo", "KEY="+secret)}
		out, err = openAndRun(ctx, func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
			return aBox(open)(ctx, argv, readerFunc(func(p []byte) (int, error) {
				n, err := stdin.Read(p)
				mu.Lock()
				defer mu.Unlock()
				told.Write(p[:n])
				return n, err
			}), stdout, stderr)
		}, aHelper, job)
		mu.Lock()
		defer mu.Unlock()
		return out, strings.Contains(told.String(), secret), err
	}
	if out, heard, err := run(t.Context(), t, ""); err != nil || !out.Exited || !heard {
		t.Errorf("a closed box ran %+v, %v, and was told its key: %v", out, err, heard)
	}
	synctest.Test(t, func(t *testing.T) {
		// NOTHING WILL CLOSE ITS NETWORK, so it is given up at once and not once its time is up.
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		out, heard, err := run(ctx, t, "up in it beside the loopback: eth0")
		if !errors.Is(err, ErrOpen) || !strings.Contains(err.Error(), "eth0") || heard || ctx.Err() != nil {
			t.Errorf("an open box answered %+v, %v, and was told its key: %v", out, err, heard)
		}
	})
}

// shortDir is a directory in which a socket's path is within every system's bound.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "bx") //nolint:usetesting // t.TempDir is named for the test, past a socket path's bound
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestAnInterfaceThatIsUpIsANetwork(t *testing.T) {
	lo := net.Interface{Name: "lo", Flags: net.FlagUp | net.FlagLoopback}
	for want, has := range map[string][]net.Interface{
		"":              {lo, {Name: "tunl0", Flags: net.FlagPointToPoint}},
		"eth0, docker1": {lo, {Name: "eth0", Flags: net.FlagUp}, {Name: "docker1", Flags: net.FlagUp | net.FlagRunning}},
	} {
		if got := openOf(has); (got == "") != (want == "") || !strings.HasSuffix(got, want) {
			t.Errorf("%v is %q, want %q", has, got, want)
		}
	}
}

// answering stands at a socket of the engine's, and has each call answered.
func answering(t *testing.T, answer func(*net.UnixConn)) Address {
	t.Helper()
	at := Address{Network: "unix", Address: filepath.Join(shortDir(t), "s")}
	ln, err := net.Listen(at.Network, at.Address)
	if err != nil {
		t.Fatal(err)
	}
	var calls sync.WaitGroup
	t.Cleanup(func() {
		_ = ln.Close()
		calls.Wait()
	})
	calls.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
			calls.Go(func() {
				defer func() { _ = conn.Close() }()
				answer(conn.(*net.UnixConn))
			})
		}
	})
	return at
}

// A CALL MADE IN THE BOX IS A CALL ON THE ENGINE'S MACHINE: what is said there is
// heard here, its end too, and the answer comes back.
func TestACallMadeInTheBoxReachesTheEngine(t *testing.T) {
	to := answering(t, func(conn *net.UnixConn) {
		heard, err := io.ReadAll(conn)
		if err != nil {
			heard = []byte(err.Error())
		}
		_, _ = io.WriteString(conn, "you said "+string(heard))
	})
	at := Address{Network: "unix", Address: filepath.Join(shortDir(t), "of", "the-box")}
	out, err := openAndRun(t.Context(), aBox(""), aHelper, Job{
		Child: childOf(t, "call", callAt+"="+at.Address), Forward: []Forward{{At: at, To: to}},
	})
	if err != nil || out.Stdout != "you said hello" {
		t.Errorf("the child heard %+v, %v", out, err)
	}
}

// A WORD IS HEARD WHEN IT IS SAID, not when the run is over: somebody is watching.
func TestALineIsHeardWhileTheChildRuns(t *testing.T) {
	first := make(chan struct{})
	to := answering(t, func(conn *net.UnixConn) {
		<-first
		_, _ = conn.Write([]byte{1})
	})
	at := Address{Network: "unix", Address: filepath.Join(shortDir(t), "s")}
	var lines said
	started := false
	child := childOf(t, "steps", callAt+"="+at.Address)
	child.Started = func() { started = true }
	child.Out = childrun.Stream{Kind: childrun.ReadToEnd, Keep: childrun.MaxOutput, OnLine: func(line string) {
		lines.line(line)
		if line == "one" {
			close(first)
		}
	}}
	out, err := openAndRun(t.Context(), aBox(""), aHelper, Job{Child: child, Forward: []Forward{{At: at, To: to}}})
	if err != nil || out.ExitCode != 0 || lines.String() != "one\ntwo" || !started {
		t.Errorf("heard %q of %+v, %v, started %v", lines.String(), out, err, started)
	}
}

// deadline is a context whose time has passed once its parent is done.
type deadline struct{ context.Context }

func (d deadline) Err() error {
	if d.Context.Err() == nil {
		return nil
	}
	return context.DeadlineExceeded
}

func (d deadline) Value(any) any { return nil }

// A RUN THAT IS STOPPED IS STOPPED IN ITS BOX, with the grace, and what it said by
// then comes back with why.
func TestAStoppedRunIsStoppedInItsBox(t *testing.T) {
	why := errors.New("the person closed the question")
	for name, of := range map[string]func(context.Context) (context.Context, error){
		"stopped": func(ctx context.Context) (context.Context, error) { return ctx, why },
		"overrun": func(ctx context.Context) (context.Context, error) { return deadline{ctx}, context.DeadlineExceeded },
	} {
		t.Run(name, func(t *testing.T) {
			parent, stop := context.WithCancelCause(context.Background())
			defer stop(nil)
			ctx, cause := of(parent)
			pid, to := 0, t.TempDir()
			child := childOf(t, "stay")
			child.Grace = 300 * time.Millisecond
			child.Out = childrun.Stream{Kind: childrun.ReadToEnd, Keep: childrun.MaxOutput, OnLine: func(line string) {
				if up, ok := strings.CutPrefix(line, "up "); ok {
					pid, _ = strconv.Atoi(up)
					stop(why)
				}
			}}
			out, err := openAndRun(ctx, aBox(""), aHelper, Job{Child: child, Copies: []Copy{{At: filepath.Join(child.Dir, "last"), To: to}}})
			if err != nil {
				t.Fatal(err)
			}
			if left := filesIn(t, to); left["last"] != "asked to stop" {
				t.Errorf("of what it wrote as it was stopped the engine has %q", left)
			}
			if !errors.Is(out.Cause, cause) || out.Overran != (name == "overrun") || out.Exited || !strings.Contains(out.Stdout, "asked to stop") {
				t.Errorf("a run stopped with %v ended as %+v", cause, out)
			}
			if err := syscall.Kill(pid, 0); pid == 0 || !errors.Is(err, syscall.ESRCH) {
				t.Errorf("the child %d of a stopped run is still there: %v", pid, err)
			}
		})
	}
}

// NOTHING RUNS FOR AN ENGINE THAT IS GONE: the link cut under it ends the child.
func TestAChildDoesNotOutliveItsEngine(t *testing.T) {
	up := make(chan struct{})
	pid := 0
	child := childOf(t, "stay")
	child.Grace = 300 * time.Millisecond
	child.Out = childrun.Stream{Kind: childrun.ReadToEnd, Keep: childrun.MaxOutput, OnLine: func(line string) {
		if of, ok := strings.CutPrefix(line, "up "); ok {
			pid, _ = strconv.Atoi(of)
			close(up)
		}
	}}
	out, err := openAndRun(t.Context(), func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		cut, w := io.Pipe()
		go func() { _, _ = io.Copy(w, stdin) }()
		go func() {
			<-up
			_ = w.Close()
		}()
		// Not told by its context either.
		return aBox("")(context.WithoutCancel(ctx), argv, cut, stdout, stderr)
	}, aHelper, Job{Child: child})
	if err != nil || out.WaitErr == nil || out.ExitCode == 0 || out.Unfinished() == "" {
		t.Errorf("a run whose link was cut ended as %+v, %v", out, err)
	}
	if err := syscall.Kill(pid, 0); pid == 0 || !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the child %d of a lost engine is still there: %v", pid, err)
	}
}

// A LOST BOX IS AN ERROR ONLY WHERE NOTHING RAN, and says how it went in both.
func TestABoxThatDiesIsSaid(t *testing.T) {
	died := errors.New("exit status 137")
	for name, asks := range map[string]bool{"before it was given its run": false, "with its run": true} {
		t.Run(name, func(t *testing.T) {
			child := childOf(t, "echo")
			out, err := openAndRun(t.Context(), boxOf(func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer) error {
				if asks {
					if err := begin(ctx, newBoxEnd(stdin, stdout)); err != nil {
						t.Error(err)
					}
				}
				_, _ = io.WriteString(stderr, strings.Repeat("x", maxSaid)+"\nout of memory\n")
				return died
			}), aHelper, Job{Child: child, Keep: child.Dir, KeepBytes: 1 << 20})
			if asks {
				if err != nil {
					t.Fatalf("a run that may have been under way is no run: %v", err)
				}
				if err = out.WaitErr; err == nil || out.Kept != nil || out.Unkept != err.Error() {
					t.Errorf("what it held came back as %q, lost for %q", out.Kept, out.Unkept)
				}
			}
			if !errors.Is(err, died) || !strings.Contains(err.Error(), "out of memory") {
				t.Errorf("it is said as %v", err)
			}
		})
	}
}

// NEITHER END WAITS FOR THE OTHER FOR GOOD: one that says nothing is given up,
// whether it never spoke or fell silent, and its command has ended by then.
func TestASilentPeerIsGivenUp(t *testing.T) {
	silent := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	synctest.Test(t, func(t *testing.T) {
		ended := false
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		_, err := Open(ctx, func(ctx context.Context, _ []string, _ io.Reader, _, _ io.Writer) error {
			defer func() { ended = true }()
			return silent(ctx)
		}, aHelper, nil)
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "nothing was heard of it") || !ended {
			t.Errorf("a box that never spoke was given up with %v, its command ended: %v", err, ended)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		from := time.Now()
		froze := make(chan struct{})
		out, err := openAndRun(t.Context(), boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
			err := begin(ctx, newBoxEnd(readerFunc(func(p []byte) (int, error) {
				n, err := stdin.Read(p)
				if closed(froze) {
					return 0, silent(ctx)
				}
				return n, err
			}), writerFunc(func(p []byte) (int, error) {
				// Its own ping is no word of it either.
				if closed(froze) {
					return 0, silent(ctx)
				}
				return stdout.Write(p)
			})))
			if err != nil {
				return err
			}
			close(froze)
			return silent(ctx)
		}), aHelper, Job{Child: childOf(t, "echo")})
		if waited := time.Since(from); err != nil || out.WaitErr == nil || waited != pingAfter+pingWithin {
			t.Errorf("a box that fell silent was given up after %s as %+v, %v", waited, out, err)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		from := time.Now()
		never, w := io.Pipe()
		defer func() { _ = w.Close() }()
		err := do(t.Context(), never, io.Discard, finds(""))
		if waited := time.Since(from); err == nil || waited != pingAfter+pingWithin {
			t.Errorf("an engine that never spoke was given up after %s with %v", waited, err)
		}
	})
}

// WHATEVER RUNS IN THE BOX MAY SPEAK FOR ITS END, so a part is taken once, within
// its bound, and only where it was asked for.
func TestWhatABoxSaysIsTakenOnceAndWithinItsBound(t *testing.T) {
	var lines said
	started, stood, to := 0, "", t.TempDir()
	child := childOf(t, "echo")
	child.Started = func() { started++ }
	child.Out.OnLine = lines.line
	line := func(text string) io.Reader {
		var b bytes.Buffer
		if err := writeLine(&b, stdoutLine, text); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	out, err := openAndRun(t.Context(), boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
		b := newBoxEnd(stdin, stdout)
		if err := begin(ctx, b); err != nil {
			return err
		}
		for _, says := range []struct {
			path  string
			body  io.Reader
			taken bool
		}{
			{pathStarted, nil, true},
			{pathStarted, nil, true},
			{pathLines, line("first"), true},
			{pathLines, line("second"), false},
			{pathOutput + "stdout", strings.NewReader("the answer"), true},
			{pathOutput + "stdout", strings.NewReader("another"), false},
			{pathOutput + "elsewhere", strings.NewReader("x"), false},
			{pathOutput + "stderr", io.LimitReader(zeros{}, childrun.MaxOutput+1), false},
			{pathCopy + "0?name=a.jsonl&from=0", strings.NewReader("one"), true},
			{pathCopy + "0?name=a.jsonl&from=3", strings.NewReader(", two"), true},
			{pathCopy + "0?name=a.jsonl&from=3", strings.NewReader("again"), false},
			{pathCopy + "0?name=b.jsonl&from=1", strings.NewReader("x"), false},
			{pathCopy + "0?name=a.jsonl&from=-1", strings.NewReader("x"), false},
			{pathCopy + "0?name=a.jsonl", strings.NewReader("x"), false},
			{pathCopy + "0?name=..%2Fa.jsonl&from=0", strings.NewReader("x"), false},
			{pathCopy + "0?name=under%2Fa.jsonl&from=0", strings.NewReader("x"), false},
			{pathCopy + "0?name=a.txt&from=0", strings.NewReader("x"), false},
			{pathCopy + "1?name=..&from=0", strings.NewReader("x"), false},
			{pathCopy + "1?name=.&from=0", strings.NewReader("x"), false},
			{pathCopy + "1?name=login&from=0", strings.NewReader("the first"), true},
			{pathCopy + "1?name=login&from=0", inTwo("a", "new", func() { stood = standing(filepath.Join(to, "logins")) }), true},
			{pathCopy + "1?name=login&from=4", strings.NewReader("x"), false},
			{pathCopy + "2?name=a.jsonl&from=0", strings.NewReader("x"), false},
			{pathPut, nil, false},
			{pathForward + "0", strings.NewReader("x"), false},
			{pathKept, strings.NewReader("x"), false},
			{pathEnd, strings.NewReader(`{"exited":true}`), true},
			{pathEnd, strings.NewReader(`{"exit_code":7}`), false},
			{pathOutput + "stderr", strings.NewReader("too late"), false},
			{pathCopy + "1?name=login&from=0", strings.NewReader("too late"), false},
		} {
			if err := b.send(ctx, says.path, says.body); (err == nil) != says.taken {
				t.Errorf("%s was answered %v, want it taken: %v", says.path, err, says.taken)
			}
		}
		if err := b.read(ctx, pathJob, &jobMessage{}); err == nil {
			t.Error("the run was handed over twice")
		}
		return nil
	}), aHelper, Job{Child: child, Copies: []Copy{
		{At: "/a/box/*.jsonl", To: filepath.Join(to, "records"), Grows: true}, {At: "/a/box/*", To: filepath.Join(to, "logins")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Stdout != "the answer" || out.Stderr != "" || out.ExitCode != 0 || out.Kept != nil || out.Cause != nil ||
		lines.String() != "first" || started != 1 {
		t.Errorf("it was taken as %+v, lines %q, started %d times", out, lines.String(), started)
	}
	if got, want := filesIn(t, to), map[string]string{"records/a.jsonl": "one, two", "logins/login": "anew"}; !maps.Equal(got, want) {
		t.Errorf("its files were kept as %q, want %q", got, want)
	}
	if stood != "the first" {
		t.Errorf("with half of the next login here, the engine read %q", stood)
	}
}

// inTwo reads one part and then, once between has returned, the other.
func inTwo(first, second string, between func()) io.Reader {
	return io.MultiReader(strings.NewReader(first), readerFunc(func([]byte) (int, error) {
		between()
		return 0, io.EOF
	}), strings.NewReader(second))
}

// standing is the login in dir once the next one is on its way there.
func standing(dir string) string {
	for range 5000 {
		if next, err := filepath.Glob(filepath.Join(dir, ".*login")); err != nil || len(next) > 0 {
			break
		}
		time.Sleep(time.Millisecond) //fixedwait:liveness
	}
	text, _ := os.ReadFile(filepath.Join(dir, "login"))
	return string(text)
}

// filesIn is the text of every file below dir, by its path there, but one that is
// just being replaced.
func filesIn(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(dir, func(name string, d os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		text, err := os.ReadFile(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		files[filepath.ToSlash(strings.TrimPrefix(name, dir+string(filepath.Separator)))] = string(text)
		return err
	}); err != nil {
		t.Error(err)
	}
	return files
}

// WHAT A BOX HOLDS GOES WITH IT, so what the engine reads of it is there while the
// child runs: a login that was renewed, a line that was added.
func TestAFileIsCopiedOutAsItChanges(t *testing.T) {
	box, to := t.TempDir(), t.TempDir()
	changed := make(chan struct{}, 1)
	told := func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	}
	at := Address{Network: "unix", Address: filepath.Join(shortDir(t), "s")}
	step := answering(t, func(conn *net.UnixConn) {
		record := ""
		for i := range 2 {
			record += fmt.Sprintf("request %d\n", i)
			want := map[string]string{"login": fmt.Sprintf("login %d", i), "run-1.record": record}
			for limit := time.After(20 * time.Second); !maps.Equal(filesIn(t, to), want); { //fixedwait:liveness
				select {
				case <-changed:
				case <-limit:
					t.Errorf("while the child waited, the engine had %q, want %q", filesIn(t, to), want)
					return
				}
			}
			_, _ = conn.Write([]byte{1})
		}
	})
	if err := os.WriteFile(filepath.Join(box, "login"), []byte("the engine's own"), 0o600); err != nil {
		t.Fatal(err)
	}
	child := childOf(t, "renews", callAt+"="+at.Address)
	child.Dir = box
	out, err := openAndRun(t.Context(), aBox(""), aHelper, Job{Child: child, Forward: []Forward{{At: at, To: step}}, Copies: []Copy{
		{At: filepath.Join(box, "login"), To: to, Changed: told},
		{At: filepath.Join(box, "*.record"), To: to, Grows: true, Changed: told},
	}})
	if err != nil || out.ExitCode != 0 {
		t.Fatalf("it ended as %+v, %v", out, err)
	}
	if got, want := filesIn(t, to), map[string]string{"login": "login 2", "run-1.record": "request 0\nrequest 1\nrequest 2\n"}; !maps.Equal(got, want) {
		t.Errorf("at its end the engine had %q, want %q", got, want)
	}
}

// THE ONE LINK IS REFUSED TO NOBODY WHILE IT STANDS. net/http asks for a second one where a
// request comes in the moment that the first is still on its way to those who share it, and
// one refused then would fail over a link that is there.
func TestAQuestionWaitsForTheOneLinkWhileItStands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dial := newBoxEnd(strings.NewReader(""), io.Discard).client.Transport.(*http.Transport).DialContext
		link, err := dial(t.Context(), "tcp", "engine:80")
		if err != nil {
			t.Fatal(err)
		}
		second := make(chan error, 1)
		go func() {
			_, err := dial(t.Context(), "tcp", "engine:80")
			second <- err
		}()
		synctest.Wait()
		select {
		case err := <-second:
			t.Fatalf("while the link stood, another was answered with %v", err)
		default:
		}
		_ = link.Close()
		if err := <-second; err == nil || err.Error() != "the engine is gone" {
			t.Errorf("once the link was gone, another was answered with %v", err)
		}
	})
}

// A RUN WHOSE FILES CANNOT BE FOLLOWED IS ENDED, and says why: the engine would go on
// reading them as though nothing more had come.
func TestAFileThatCannotBeCopiedEndsItsRun(t *testing.T) {
	taken := filepath.Join(t.TempDir(), "taken")
	if err := os.WriteFile(taken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, of := range map[string]struct {
		copy Copy
		says func(b *boxEnd, path string) error
		why  string
	}{
		"too large": {Copy{At: "/a/box/*.jsonl", To: t.TempDir(), Grows: true}, func(b *boxEnd, path string) error {
			if err := b.send(context.Background(), path+"?name=a.jsonl&from=0", strings.NewReader("some")); err != nil {
				return err
			}
			return b.send(context.Background(), path+"?name=b.jsonl&from=0", io.LimitReader(zeros{}, childrun.MaxOutput-3))
		}, "*.jsonl could not be followed (it holds more than 33554432 bytes)"},
		"too many": {Copy{At: "/a/box/*.jsonl", To: t.TempDir(), Grows: true}, func(b *boxEnd, path string) (err error) {
			for i := 0; i <= maxCopies && err == nil; i++ {
				err = b.send(context.Background(), fmt.Sprintf("%s?name=%d.jsonl&from=0", path, i), nil)
			}
			return err
		}, "*.jsonl could not be followed (there are more than 64 of it)"},
		"no room": {Copy{At: "/a/box/login", To: filepath.Join(taken, "below")}, func(b *boxEnd, path string) error {
			return b.send(context.Background(), path+"?name=login&from=0", strings.NewReader("renewed"))
		}, "login could not be followed (mkdir " + taken + ": not a directory)"},
	} {
		// Its child may have ended by itself when its last file came.
		for _, end := range []string{`{"stopped":true}`, `{"exited":true}`} {
			t.Run(name+" "+end, func(t *testing.T) {
				out, err := openAndRun(t.Context(), boxOf(func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
					b := newBoxEnd(stdin, stdout)
					if err := begin(ctx, b); err != nil {
						return err
					}
					if err := of.says(b, pathCopy+"0"); err == nil {
						t.Error("it was taken")
					}
					// The box is told to stop, as by a person.
					asking, cancel := context.WithTimeout(ctx, 20*time.Second)
					defer cancel()
					stop, err := b.ask(asking, http.MethodGet, pathStop, nil)
					if err != nil {
						return err
					}
					return errors.Join(stop.Close(), b.send(ctx, pathEnd, strings.NewReader(end)))
				}), aHelper, Job{Child: childOf(t, "echo"), Copies: []Copy{of.copy}})
				if err != nil {
					t.Fatal(err)
				}
				if why := out.Unfinished(); out.Cut == nil || !strings.Contains(why, of.why) || !errors.Is(out.Cause, out.Cut) {
					t.Errorf("it ended as %+v, caused by %v, want %q", out.Cut, out.Cause, of.why)
				}
			})
		}
	}
}

// WHAT IS TOLD OF A FILE is what it holds once nobody writes to it, or what was added
// to it, and never what the engine has already.
func TestAFileIsToldOfAsItStands(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string, how int) {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|how, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, text); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var told []string
	refused := false
	c := newCopier([]copyMessage{{At: filepath.Join(dir, "login")}, {At: filepath.Join(dir, "*.log"), Grows: true}},
		func(_ context.Context, _ int, name string, from int64, body io.Reader) error {
			text, err := io.ReadAll(body)
			told = append(told, fmt.Sprintf("%s from %d: %s", name, from, text))
			if refused && from > 0 {
				return errOutOfStep
			}
			return err
		})
	look := func(when moment, want ...string) {
		t.Helper()
		told = nil
		c.look(t.Context(), when)
		if !slices.Equal(told, want) {
			t.Errorf("it told %q, want %q", told, want)
		}
	}
	write("login", "the engine's own", os.O_TRUNC)
	write("1.log", "laid out;", os.O_TRUNC)
	look(before)
	look(during)
	write("login", "half", os.O_TRUNC)
	write("1.log", "added;", os.O_APPEND)
	look(during, "1.log from 9: added;")
	write("login", " and the rest", os.O_APPEND)
	look(during)
	look(during, "login from 0: half and the rest")
	look(during)
	// Written again as it was, it tells nobody anything.
	write("login", "half and the rest", os.O_TRUNC)
	look(during)
	look(during)
	write("login", "the last", os.O_TRUNC)
	write("2.log", "another;", os.O_TRUNC)
	write("new", "another in its place, and a longer one;", os.O_TRUNC)
	if err := os.Rename(filepath.Join(dir, "new"), filepath.Join(dir, "1.log")); err != nil {
		t.Fatal(err)
	}
	look(after, "login from 0: the last", "1.log from 0: another in its place, and a longer one;", "2.log from 0: another;")
	write("2.log", "less;", os.O_TRUNC)
	look(after, "2.log from 0: less;")
	// An engine that has not what this goes on from is told of it whole.
	refused = true
	write("2.log", "more;", os.O_APPEND)
	look(after, "2.log from 5: more;", "2.log from 0: less;more;")
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

// NOTHING OF THE CALLER'S IS CALLED ONCE RUN HAS RETURNED.
func TestAQuestionAfterTheRunIsRefused(t *testing.T) {
	called := false
	e := newEngineEnd(t.Context(), Job{Child: childrun.Spec{Started: func() { called = true }}}, jobMessage{})
	e.leave()
	w := httptest.NewRecorder()
	e.answers.ServeHTTP(w, httptest.NewRequest(http.MethodPost, pathStarted, nil))
	if called || w.Code != http.StatusGone {
		t.Errorf("it was answered %d, and the caller was told: %v", w.Code, called)
	}
}

// THE FILES OF ONE RUN ARE THERE FOR THE NEXT, in another box.
func TestFilesCrossAndComeBack(t *testing.T) {
	from := t.TempDir()
	write := func(name, text string, mode os.FileMode) {
		t.Helper()
		name = filepath.Join(from, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("settings/a.json", "the first", 0o600)
	write("bin/tool", "#!/bin/sh", 0o700)
	first, err := Pack(from, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	write("settings/a.json", "the second", 0o600)
	second, err := Pack(filepath.Join(from, "settings"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	var kept []byte
	for run, want := range []string{"one more\n", "one more\none more\n"} {
		box := t.TempDir()
		home, work, to := filepath.Join(box, "home"), filepath.Join(box, "work"), t.TempDir()
		child := childOf(t, "notes")
		child.Dir = work
		job := Job{
			Child: child, Dirs: []string{work},
			Trees: []Tree{{Dir: home, Archive: first}, {Dir: filepath.Join(home, "settings"), Archive: second}},
			// What was laid out is not told of, nor what is no file.
			Copies: []Copy{{At: filepath.Join(home, "settings", "a.json"), To: to}, {At: filepath.Join(work, "p*"), To: to, Grows: true}, {At: filepath.Join(work, "absent"), To: to}},
			Keep:   work, KeepBytes: 1 << 20,
		}
		if kept != nil {
			job.Trees = append(job.Trees, Tree{Dir: work, Archive: kept})
		}
		out, err := openAndRun(t.Context(), aBox(""), aHelper, job)
		if err != nil || out.ExitCode != 0 || out.Stdout != want || out.Unkept != "" {
			t.Fatalf("run %d ended as %+v, %v", run, out, err)
		}
		if copied := filesIn(t, to); len(copied) > 0 {
			t.Errorf("run %d copied out %q", run, copied)
		}
		if text, err := os.ReadFile(filepath.Join(home, "settings", "a.json")); err != nil || string(text) != "the second" {
			t.Errorf("run %d was laid out %q, %v", run, text, err)
		}
		if info, err := os.Stat(filepath.Join(home, "bin", "tool")); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("a program was laid out as %v, %v", info, err)
		}
		if kept = out.Kept; kept == nil {
			t.Fatalf("run %d kept nothing", run)
		}
		if run == 0 {
			continue
		}
		// What the run before left, as it left it.
		info, err := os.Stat(filepath.Join(work, "shut", "unreadable"))
		if link, lerr := os.Readlink(filepath.Join(work, "dangling")); err != nil || info.Mode().Perm()&^0o400 != 0o200 || info.Size() != int64(len("still here")) || lerr != nil || link != "/nowhere/at/all" {
			t.Errorf("a file nobody may read came as %v, %v, and a link as %q, %v", info, err, link, lerr)
		}
	}
}

// A DIRECTORY THAT HOLDS TOO MUCH costs its run nothing, and is said. A file of
// holes weighs nothing in an archive, and is as large as it says.
func TestTooMuchIsNotKept(t *testing.T) {
	child := childOf(t, "echo")
	child.Stdin = strings.NewReader("an answer")
	if err := os.WriteFile(filepath.Join(child.Dir, "holes"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(child.Dir, "holes"), 3<<20); err != nil {
		t.Fatal(err)
	}
	out, err := openAndRun(t.Context(), aBox(""), aHelper, Job{Child: child, Keep: child.Dir, KeepBytes: 2 << 20})
	if err != nil || out.Stdout != "an answer" || out.Kept != nil || !strings.Contains(out.Unkept, "more than 2 MiB") {
		t.Errorf("a run that left too much ended as %+v, %v", out, err)
	}
	if archive, err := Pack(child.Dir, 4<<20); err != nil || int64(len(archive)) > maxPacked(4<<20) {
		t.Errorf("what fits was not packed: %d bytes, %v", len(archive), err)
	}
}

// A DIRECTORY LEFT EMPTY IS NOTHING KEPT, so that nobody is told of files where there are
// none, and what is laid out from nothing is a directory. A child that failed left it no
// less.
//
// Mutations: send the archive of nothing; ask for an archive in every tree.
func TestAnEmptyDirectoryIsNothingKept(t *testing.T) {
	child, work := childOf(t, "fail"), filepath.Join(t.TempDir(), "work")
	out, err := openAndRun(t.Context(), aBox(""), aHelper, Job{Child: child, Trees: []Tree{{Dir: work}}, Keep: work, KeepBytes: 1 << 20})
	if err != nil || out.ExitCode != 3 || out.Kept != nil || out.Unkept != "" {
		t.Errorf("it ended as %+v, %v", out, err)
	}
	if info, err := os.Stat(work); err != nil || !info.IsDir() {
		t.Errorf("the directory is %v, %v", info, err)
	}
}

// AN ARCHIVE WRITES BENEATH ITS DIRECTORY AND NOWHERE ELSE, whatever an earlier
// one left there.
func TestAnArchiveStaysInItsDirectory(t *testing.T) {
	outside := t.TempDir()
	packed := func(entries ...tar.Header) io.Reader {
		var b bytes.Buffer
		zip := gzip.NewWriter(&b)
		w := tar.NewWriter(zip)
		for _, h := range entries {
			if h.Typeflag == tar.TypeReg {
				h.Size = 4
			}
			h.Mode = 0o600
			if err := w.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
			if h.Typeflag == tar.TypeReg {
				_, _ = io.WriteString(w, "text")
			}
		}
		if err := errors.Join(w.Close(), zip.Close()); err != nil {
			t.Fatal(err)
		}
		return &b
	}
	for name, tc := range map[string]struct {
		entries []tar.Header
		refused bool
		file    string
	}{
		"through a link":     {[]tar.Header{{Typeflag: tar.TypeSymlink, Name: "out", Linkname: outside}, {Typeflag: tar.TypeReg, Name: "out/file"}}, false, "out/file"},
		"over a link":        {[]tar.Header{{Typeflag: tar.TypeSymlink, Name: "file", Linkname: filepath.Join(outside, "file")}, {Typeflag: tar.TypeReg, Name: "file"}}, false, "file"},
		"a folder over file": {[]tar.Header{{Typeflag: tar.TypeReg, Name: "a"}, {Typeflag: tar.TypeDir, Name: "a/"}, {Typeflag: tar.TypeReg, Name: "a/file"}}, false, "a/file"},
		"above it":           {[]tar.Header{{Typeflag: tar.TypeReg, Name: "../file"}}, true, ""},
		"from the root":      {[]tar.Header{{Typeflag: tar.TypeReg, Name: "/file"}}, true, ""},
		"a hard link":        {[]tar.Header{{Typeflag: tar.TypeLink, Name: "file", Linkname: "/etc/passwd"}}, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := unpack(dir, packed(tc.entries...)); (err != nil) != tc.refused {
				t.Fatalf("it was laid out with %v", err)
			}
			if tc.file != "" {
				if text, err := os.ReadFile(filepath.Join(dir, tc.file)); err != nil || string(text) != "text" {
					t.Errorf("its file is %q, %v", text, err)
				}
			}
			if left, err := os.ReadDir(outside); err != nil || len(left) > 0 {
				t.Errorf("it wrote %v outside, %v", left, err)
			}
		})
	}
}

// WHAT CANNOT CROSS IS REFUSED, never dropped on the way.
func TestWhatCannotCrossIsRefused(t *testing.T) {
	for want, change := range map[string]func(*Job){
		"no environment":          func(j *Job) { j.Child.Env = nil },
		"no termination grace":    func(j *Job) { j.Child.Grace = 0 },
		"the operator's terminal": func(j *Job) { j.Child.Foreground = true },
		"operator's terminal,":    func(j *Job) { j.Child.Out.Mirror = io.Discard },
		"seams of this process":   func(j *Job) { j.Child.Hooks = &childrun.Hooks{} },
		"at both ends":            func(j *Job) { j.Copies = []Copy{{At: "/work/login"}} },
		"how much of it":          func(j *Job) { j.Keep = "/work" },
	} {
		job := Job{Child: childOf(t, "echo")}
		change(&job)
		b, err := Open(t.Context(), aBox(""), aHelper, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, err := b.Run(t.Context(), job)
		if err == nil || !strings.Contains(err.Error(), want) || !closed(b.Gone()) {
			t.Errorf("want %q and no box, got %+v, %v, its box gone: %v", want, out, err, closed(b.Gone()))
		}
	}
}
