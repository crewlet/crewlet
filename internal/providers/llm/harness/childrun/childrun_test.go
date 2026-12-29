package childrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// standInSpec is a stand-in that plays role, both its streams kept, its output
// and its working directory of the case's.
func standInSpec(t *testing.T, role string) Spec {
	t.Helper()
	keep := Stream{Kind: ReadToEnd, Keep: MaxOutput}
	return Spec{
		Binary: os.Args[0], Args: []string{"-test.run=NoSuchTest"}, Dir: t.TempDir(), Env: standInEnv(role),
		OutDir: t.TempDir(), Setting: testSetting, Out: keep, Err: keep, Grace: 100 * time.Millisecond,
	}
}

// next is the next line a child writes.
func next(t *testing.T, lines <-chan string) string {
	t.Helper()
	select {
	case line := <-lines:
		return line
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("the child wrote no line")
		return ""
	}
}

// A CHILD MISSING WHAT IT NEEDS IS NOT STARTED, and the refusal names it. A nil
// environment is this process's own to os/exec: a caller that forgot to build
// one would hand a harness the engine's keyring, its Tier A tokens and every
// provider key. A zero WaitDelay is no bound at all, so a child that ignored
// SIGTERM would hold its call open for ever. And a file made in no directory
// named is made in whichever one this process stands. Each refusal has to come
// before the fork, so the proof is that the child never ran.
//
// Mutation: drop one of the three refusals.
func TestAChildMissingWhatItNeedsIsNotStarted(t *testing.T) {
	t.Parallel()
	for missing, tc := range map[string]struct {
		without func(*Spec)
		said    string
	}{
		"its environment":       {func(s *Spec) { s.Env = nil }, "no environment"},
		"its grace":             {func(s *Spec) { s.Grace = 0 }, "termination grace"},
		"where its output goes": {func(s *Spec) { s.OutDir = "" }, "no directory"},
	} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			ran := filepath.Join(t.TempDir(), "ran")
			spec := Spec{
				Binary: "/bin/sh", Args: []string{"-c", `: > "$0"`, ran}, Dir: t.TempDir(), Env: []string{},
				OutDir: t.TempDir(), Setting: testSetting, Grace: 100 * time.Millisecond,
			}
			if _, err := Run(t.Context(), spec); err != nil {
				t.Fatalf("with nothing missing it did not run: %v", err)
			}
			if err := os.Remove(ran); err != nil {
				t.Fatalf("with nothing missing it left no trace: %v", err)
			}
			tc.without(&spec)
			if _, err := Run(t.Context(), spec); err == nil || !strings.Contains(err.Error(), tc.said) {
				t.Errorf("err = %v, want a refusal that says %q", err, tc.said)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("the child ran before the refusal")
			}
		})
	}
}

// WHAT ENDED A RUN IS SAID, so a caller tells a harness that finished from one
// that was stopped, and a stop from a deadline. One that exited by itself has
// no cause, and its exit code and both its streams are its own. One whose
// context ended carries that context's cause, or that its deadline passed.
//
// Mutation: take a child that was ended for one that exited, or say of every
// context that ended that it overran.
func TestWhatEndedARunIsSaid(t *testing.T) {
	t.Parallel()
	t.Run("it exited", func(t *testing.T) {
		t.Parallel()
		spec := standInSpec(t, "fail")
		res, err := Run(t.Context(), spec)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if !res.Exited || res.Cause != nil || res.Overran || res.ExitCode != 3 || res.Unfinished() != "" {
			t.Errorf("exited %v, cause %v, overran %v, code %d, unfinished %q: want one that exited 3 by itself",
				res.Exited, res.Cause, res.Overran, res.ExitCode, res.Unfinished())
		}
		dir, err := filepath.EvalSymlinks(spec.Dir)
		if err != nil {
			t.Fatal(err)
		}
		if res.Stdout != dir+"\n" || res.Stderr != "it went wrong\n" {
			t.Errorf("stdout %q and stderr %q, want what it wrote on each, from %s", res.Stdout, res.Stderr, dir)
		}
	})
	stopped := errors.New("the case stopped it")
	for name, tc := range map[string]struct {
		// ending is a context, and what ends it.
		ending  func(context.Context) (context.Context, func())
		cause   error
		overran bool
	}{
		"it was stopped": {func(ctx context.Context) (context.Context, func()) {
			ctx, stop := context.WithCancelCause(ctx)
			return ctx, func() { stop(stopped) }
		}, stopped, false},
		"its deadline passed": {func(ctx context.Context) (context.Context, func()) {
			late := &lateContext{Context: ctx, passed: make(chan struct{})}
			return late, func() { close(late.passed) }
		}, context.DeadlineExceeded, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, end := tc.ending(t.Context())
			end = sync.OnceFunc(end)
			defer end()
			spec := standInSpec(t, "stay")
			spec.Err.OnLine = func(string) { end() }
			res, err := Run(ctx, spec)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if res.Exited || !errors.Is(res.Cause, tc.cause) || res.Overran != tc.overran || res.ExitCode != -1 {
				t.Errorf("exited %v, cause %v, overran %v, code %d: want one ended by %v (overran %v)",
					res.Exited, res.Cause, res.Overran, res.ExitCode, tc.cause, tc.overran)
			}
		})
	}
}

// WHICH CAME FIRST IS SAID, HOWEVER LATE A RUN LOOKS: a busy machine gets to a run only
// once its child is gone and its context has ended, and a caller still tells one that was
// stopped from one that had finished. Many times over, since a guess is right half the time.
//
// Mutation: go by which of the two Run finds first.
func TestWhichCameFirstIsSaidHoweverLateARunLooks(t *testing.T) {
	t.Parallel()
	stopped := errors.New("the case stopped it")
	for name, tc := range map[string]struct {
		role   string
		exited bool
	}{"it was stopped": {"echo", false}, "it had finished": {"fail", true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for range 12 {
				ctx, stop := context.WithCancelCause(t.Context())
				gone := make(chan struct{})
				spec := standInSpec(t, tc.role)
				spec.Hooks = &Hooks{waited: func() { close(gone) }}
				// A pipe that nobody writes to, so echo stays.
				in, held, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				spec.Stdin = in
				spec.Started = func() {
					if !tc.exited {
						stop(stopped)
					}
					<-gone
					stop(stopped)
				}
				res, err := Run(ctx, spec)
				_, _ = in.Close(), held.Close()
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				if res.Exited != tc.exited || !errors.Is(res.Cause, stopped) {
					t.Fatalf("exited %v with cause %v, want exited %v", res.Exited, res.Cause, tc.exited)
				}
			}
		})
	}
}

// A RUN THAT ITS OUTPUT ENDED SAYS SO, HOWEVER FAST ITS CHILD GOES: here the kill returns
// only once the child is gone and the run has looked at what ended it, and it was ended for
// its [Cut] all the same.
//
// Mutation: kill the child before the call is cancelled, or before it is noted that the
// engine ends it.
func TestARunItsOutputEndedSaysSoHoweverFastItsChildGoes(t *testing.T) {
	t.Parallel()
	looked := make(chan struct{})
	spec := standInSpec(t, "stay")
	spec.Hooks = &Hooks{
		Reserve: noRoom,
		// Asked for as the end begins, after the run has looked. This one never comes.
		Deadline: func(time.Time) <-chan time.Time {
			close(looked)
			return nil
		},
		kill: func(pid int) error {
			err := procgroup.Kill(pid)
			<-looked
			return err
		},
	}
	res, err := Run(t.Context(), spec)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Exited || res.Cut == nil || !errors.Is(res.Cause, res.Cut) {
		t.Errorf("exited %v, cut %v, cause %v: want one that its output ended", res.Exited, res.Cut, res.Cause)
	}

	// The call's own end notes it too, as fast as it gets a turn. Without one:
	spec = standInSpec(t, "stay")
	spec.Hooks = &Hooks{Reserve: noRoom}
	child, err := Start(t.Context(), spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer child.Close()
	<-child.Exited()
	if !child.ended.Load() {
		t.Error("a child that its output ended is taken for one that exited by itself")
	}
}

// noRoom refuses a stream more room once its child has written, which ends the run.
func noRoom(_ *os.File, off, _ int64) error {
	if off > 0 {
		return errors.New("no room")
	}
	return nil
}

// ONLY A RUN THAT ITS OUTPUT ENDED IS NEVER ASKED TO GO, WHICHEVER END OF IT IS FIRST: the
// engine's own kill is held here until the child is gone, so what ended it is what os/exec
// does on the cancellation. A stopped run and one past its deadline are asked, and have
// their grace. All of it holds of a child whose group cannot be read too, which is reached
// alone.
//
// Mutation: ask every child (SIGTERM), or none; or go by the cause for the group alone.
func TestOnlyARunItsOutputEndedIsNotAskedToGo(t *testing.T) {
	t.Parallel()
	stopped := errors.New("the case stopped it")
	for name, asked := range map[string]bool{"its output": false, "a stop": true, "its deadline": true} {
		for _, unread := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, its group unread %v", name, unread), func(t *testing.T) {
				t.Parallel()
				late := &lateContext{Context: t.Context(), passed: make(chan struct{})}
				ctx, stop := context.WithCancelCause(late)
				defer stop(nil)
				gone := make(chan struct{})
				spec := standInSpec(t, "leave")
				// Longer than the case waits for anything, so it is never what ends the child.
				spec.Grace = time.Minute
				spec.Hooks = &Hooks{waited: func() { close(gone) }}
				if unread {
					spec.Hooks.Current = func(leader procgroup.Leader) (bool, error) {
						select {
						case <-gone:
							return leader.Current()
						default:
							return false, errors.New("the process table could not be read")
						}
					}
				}
				switch name {
				case "a stop":
					spec.Err.OnLine = func(string) { stop(stopped) }
				case "its deadline":
					pass := sync.OnceFunc(func() { close(late.passed) })
					spec.Err.OnLine = func(string) { pass() }
				default:
					spec.Hooks.Reserve = noRoom
					spec.Hooks.cancelled = func() {
						select {
						case <-gone:
						case <-time.After(30 * time.Second): //fixedwait:liveness
							t.Error("the cancelled call left its child running")
						}
					}
				}
				res, err := Run(ctx, spec)
				if err != nil {
					t.Fatalf("Run: %v", err)
				}
				said, code := "up\n", -1
				if asked {
					said, code = "up\nasked to stop\n", 0
				}
				if res.Stderr != said || res.ExitCode != code || (res.Cut == nil) != asked {
					t.Errorf("it said %q and exited %d, cut %v: want %q and %d", res.Stderr, res.ExitCode, res.Cut, said, code)
				}
			})
		}
	}
}

// A RUN THAT PASSES ITS BOUND IN ITS GRACE HAS NONE LEFT: it was asked to go, writes on
// instead, and is killed there and then.
//
// Mutation: leave the kill to the call's cancellation, which is spent by then.
func TestARunThatPassesItsBoundInItsGraceIsKilledAtOnce(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancelCause(t.Context())
	defer stop(nil)
	asked := make(chan struct{})
	told := sync.OnceFunc(func() { close(asked) })
	var killed atomic.Bool
	spec := standInSpec(t, "stay")
	spec.Grace = time.Minute
	spec.Err.OnLine = func(line string) {
		if line == "asked to stop" {
			told()
			return
		}
		stop(errors.New("the case stopped it"))
	}
	spec.Hooks = &Hooks{
		Reserve: func(f *os.File, off, n int64) error {
			select {
			case <-asked:
				return noRoom(f, off, n)
			default:
				return nil
			}
		},
		kill: func(pid int) error {
			killed.Store(true)
			return procgroup.Kill(pid)
		},
	}
	res, err := Run(ctx, spec)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !killed.Load() {
		t.Error("it was left to the end of its grace")
	}
	if res.Cut == nil || res.ExitCode != -1 {
		t.Errorf("cut %v, code %d: want one that its output ended", res.Cut, res.ExitCode)
	}
}

// A CHILD THAT NO CALL ENDS IS KILLED AT ITS BOUND TOO, as a harness's server is: alone, where
// its group cannot be read, since nothing else would end it.
//
// Mutation: signal the group and leave it at that.
func TestAChildWithNoCallToCancelIsKilledAtItsBound(t *testing.T) {
	t.Parallel()
	for name, current := range map[string]func(procgroup.Leader) (bool, error){
		"with its group": nil,
		"alone": func(procgroup.Leader) (bool, error) {
			return false, errors.New("the process table could not be read")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			spec := standInSpec(t, "stay")
			spec.Hooks = &Hooks{Reserve: noRoom, Current: current}
			child, err := Start(ctx, spec)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			select {
			case <-child.Exited():
			case <-time.After(30 * time.Second): //fixedwait:liveness
				t.Error("it outlived its bound")
				stop()
				<-child.Exited()
			}
			res := child.End(time.Now().Add(spec.Grace))
			child.Close()
			if res.Cut == nil || res.ExitCode != -1 || strings.Contains(res.Stderr, "asked to stop") {
				t.Errorf("cut %v, code %d, it said %q: want one that was killed", res.Cut, res.ExitCode, res.Stderr)
			}
		})
	}
}

// A CHILD THAT STAYS IS READ AND STOPPED BY HAND, as a harness's server is.
// What it has written on stderr is there while it runs; being asked to stop
// reaches it, and does not end one that will not go; killing it does; and its
// end has all that it wrote, with how waiting for it went.
//
// Mutation: ask it with SIGKILL, or kill it with SIGTERM.
func TestAChildThatStaysIsReadAndStoppedByHand(t *testing.T) {
	t.Parallel()
	lines := make(chan string, 4)
	spec := standInSpec(t, "stay")
	spec.Err.OnLine = func(line string) { lines <- line }
	child, err := Start(t.Context(), spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	up := next(t, lines)
	if got := child.StderrSoFar(); got != up+"\n" {
		t.Errorf("its stderr so far = %q, want %q", got, up+"\n")
	}
	child.Terminate("the case asked it")
	if said := next(t, lines); said != "asked to stop" {
		t.Errorf("on being asked to stop it said %q", said)
	}
	select {
	case <-child.Exited():
		t.Fatalf("it was ended by being asked to stop: %v", child.Waited())
	default:
	}
	child.Kill("the case killed it")
	select {
	case <-child.Exited():
	case <-time.After(30 * time.Second): //fixedwait:liveness
		t.Fatal("it outlived its kill")
	}
	res := child.End(time.Now().Add(spec.Grace))
	child.Close()
	var exit *exec.ExitError
	if !errors.As(child.Waited(), &exit) || res.ExitCode != -1 || res.WaitErr != nil {
		t.Errorf("waited %v, code %d, wait error %v: want one a signal ended", child.Waited(), res.ExitCode, res.WaitErr)
	}
	if want := up + "\nasked to stop\n"; res.Stderr != want {
		t.Errorf("its stderr = %q, want %q", res.Stderr, want)
	}
}

// lateContext is a context whose own deadline passes when passed closes.
type lateContext struct {
	context.Context
	passed chan struct{}
}

func (c *lateContext) Done() <-chan struct{} { return c.passed }

func (c *lateContext) Err() error {
	select {
	case <-c.passed:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
