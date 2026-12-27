package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// itsFile is the settings file at path, and the node it is of.
func itsFile(t *testing.T, path string) (file *settingsfile.File, node string) {
	t.Helper()
	file, err := settingsfile.Read(path)
	if err == nil {
		node, err = nodeOfFile(file)
	}
	if err != nil {
		t.Fatal(err)
	}
	return file, node
}

// changesFile changes the settings file at path as its node's own process does before that goes down for it, with the one
// from that it holds become to, and is what it held. more says what else is known of the change.
func changesFile(t *testing.T, path, from, to string, more ...func(*settingsfile.Asked)) (was string) {
	t.Helper()
	file, node := itsFile(t, path)
	was = string(file.Text())
	if strings.Count(was, from) != 1 {
		t.Fatalf("the file doesn't hold %q once:\n%s", from, was)
	}
	asked := settingsfile.Asked{By: "ada@example.test", ByKind: iam.ActorHuman, OperatorID: "op-1", At: time.Now().UTC(),
		Settings: []string{"node.labels"}}
	for _, says := range more {
		says(&asked)
	}
	if err := file.Make(node, file.Text(), []byte(strings.Replace(was, from, to, 1)), asked); err != nil {
		t.Fatal(err)
	}
	return was
}

// toBeKept is a change that takes somebody to keep it.
func toBeKept(asked *settingsfile.Asked) { asked.NeedsKeeping = true }

// theChange is what became of the last change of the file at path, and what that holds.
func theChange(t *testing.T, path string) (*settingsfile.Change, string) {
	t.Helper()
	file, node := itsFile(t, path)
	change, err := file.Change(node)
	if err != nil || change == nil {
		t.Fatalf("the change of the file reads as %+v (%v)", change, err)
	}
	return change, string(file.Text())
}

// onTrial is an engine that starts with a file changed for its node, beside a parent process, and what that file held. more
// says what else is known of the change.
func onTrial(t *testing.T, log *slog.Logger, more ...func(*settingsfile.Asked)) (start *engineStart, parent *hearsEngine,
	path, was string,
) {
	t.Helper()
	path = bootstrapForURL(t, "http://127.0.0.1:1")
	was = changesFile(t, path, "node:\n", "node:\n  labels:\n    disk: fast\n", more...)
	flags, err := parseNodeFlags("run", []string{path, "-import-company", "b.yaml"}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	parent = &hearsEngine{beside: true}
	start = &engineStart{parent: parent, flags: flags, kept: true, file: engineFile(t.Context(), flags.cfg, log)}
	t.Cleanup(start.file.end)
	start.comesBack(log)
	return start, parent, path, was
}

// portOf is the line of a settings file that has the node answer at addr.
func portOf(addr string) string { return "  port: " + addr[strings.LastIndexByte(addr, ':')+1:] + "\n" }

// followed is the engine of a start, as what that tries is followed there.
type followed struct {
	at <-chan struct{}
	// mayShut is whether a change of settings may keep everybody out, nil for one that nothing should ask of, and back
	// hears that the node is to go back.
	mayShut func(settings []string) bool
	back    func()
}

func (f followed) AtWork() <-chan struct{} { return f.at }

func (f followed) MayShutOut(_ context.Context, settings []string) bool { return f.mayShut(settings) }

func (f followed) GoBack(context.Context) { f.back() }

// atWork is a node that is, whose changes keep nobody out.
func atWork() followed {
	is := make(chan struct{})
	close(is)
	return followed{at: is, mayShut: func([]string) bool { return false }}
}

// CHANGED SETTINGS STAY ONCE THE NODE IS AT WORK WITH THEM. Until then another engine follows this one however it ends,
// and from then on its end is one like any other's. What its parent process was told since stands: whoever has the node
// go down the moment it is at work gets that.
//
// Mutations: keep them without a word to the parent process; say it before the node is at work; have it forget a stop
// or a restart that came since; or go on keeping a failure from it.
func TestChangedSettingsStayOnceTheNodeIsAtWork(t *testing.T) {
	t.Parallel()
	quiet, ada := slog.New(slog.DiscardHandler), engineparent.Stopped{By: "ada@example.test", ByKind: iam.ActorHuman}
	for name, tc := range map[string]struct {
		since         func(*engineStart)
		again, unsaid int
		stays         []engineparent.Stopped
		failed        int
	}{
		"nothing since": {again: 1, unsaid: 1, failed: 1},
		"a restart":     {since: func(s *engineStart) { s.goesDown(nil) }, again: 2, failed: 1},
		"a stop":        {since: func(s *engineStart) { s.goesDown(&ada) }, again: 1, stays: []engineparent.Stopped{ada}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start, parent, path, was := onTrial(t, quiet)
			if parent.again != 1 || !start.file.tries() {
				t.Fatalf("an engine that tries changed settings told its parent process %+v", parent)
			}
			over, cancel := context.WithCancel(t.Context())
			cancel()
			start.follow(over, followed{}, quiet) // The run ends before the node is at work.
			if is, _ := theChange(t, path); parent.unsaid != 0 || is.State != settingsfile.ChangeTrying {
				t.Fatalf("before the node is at work the change is %+v and its parent process heard %+v", is, parent)
			}
			if tc.since != nil {
				tc.since(start)
			}
			start.follow(t.Context(), atWork(), quiet)
			is, holds := theChange(t, path)
			if is.State != settingsfile.ChangeKept || holds == was || start.file.tries() {
				t.Errorf("once the node is at work the change is %+v, and the file holds\n%s", is, holds)
			}
			start.over(errors.New("the broker is lost"), quiet)
			if parent.again != tc.again || parent.unsaid != tc.unsaid || !slices.Equal(parent.stays, tc.stays) ||
				len(parent.failed) != tc.failed {
				t.Errorf("its parent process heard %+v, want %d to start it again, %d taken back, %+v to stay down and %d "+
					"failures", parent, tc.again, tc.unsaid, tc.stays, tc.failed)
			}
		})
	}
}

// WHERE A CHANGE CAN NEITHER BE MARKED AS TRIED NOR TAKEN BACK, the engine starts with the settings from before it: one
// that isn't marked would be tried again at every start, however often it fails.
//
// Mutation: start it by the file as it lies there, or do so where only the lock wasn't had.
func TestAnEngineGoesByTheOldTextWhereNothingCanBeSettled(t *testing.T) {
	t.Parallel()
	for name, keeps := range map[string]func(t *testing.T, path string){
		"a closed folder": func(t *testing.T, path string) {
			dir := filepath.Dir(path)
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		},
		"without the lock": func(t *testing.T, path string) {
			other, node := itsFile(t, path)
			if err := other.Hold(t.Context(), node); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(other.Release)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if os.Geteuid() == 0 && name == "a closed folder" {
				return // root is refused nothing in a directory
			}
			addr, elsewhere := lastingAddr(t), lastingAddr(t)
			written, err := os.ReadFile(bootstrapForURL(t, "http://"+addr))
			if err != nil {
				t.Fatal(err)
			}
			path := writeFile(t, t.TempDir(), "crewlet.yaml", string(written))
			changesFile(t, path, portOf(addr), portOf(elsewhere))
			keeps(t, path)
			asked, stops := "", errors.New("no address is bound here")
			err = runEngine([]string{path}, t.Output(), func(_ context.Context, at string) (net.Listener, error) {
				asked = at
				return nil, stops
			}, engineparent.Parent{})
			if !errors.Is(err, stops) || asked != addr {
				t.Errorf("the engine was to answer at %s (%v), want %s, where the node did before", asked, err, addr)
			}
			if is, _ := theChange(t, path); is.State != settingsfile.ChangeUntried {
				t.Errorf("the change is %+v, want it to wait for a start that can try it", is)
			}
		})
	}
}

// AN ENGINE THAT DIDN'T GET TO WORK WITH CHANGED SETTINGS ISN'T ONE THAT FAILED: the next one starts at once, with those
// the node had before and what kept this one from it on the record. A node that is told to go down first has proven
// nothing either. What it was to import is imported once.
//
// Mutations: tell the parent process of the failure, which waits before the next one then; drop why; keep the change of
// one that was told to go down; have the next one import the company again, or never.
func TestAnEngineThatFailsWithChangedSettingsIsFollowedByOneWithTheOld(t *testing.T) {
	t.Parallel()
	quiet, taken := slog.New(slog.DiscardHandler), errors.New("address already in use")
	const importing = "-import-company=b.yaml"
	for name, tc := range map[string]struct {
		before func(*engineStart)
		err    error
		why    string
		again  int
		next   []string
	}{
		"it can't start": {err: taken, why: taken.Error(), again: 1, next: []string{importing}},
		"it can't once the company is in": {before: func(s *engineStart) {
			s.imported = true
			s.comesBack(quiet)
		}, err: taken, why: taken.Error(), again: 2},
		"it is told to stop": {before: func(s *engineStart) {
			s.signals = &interrupts{}
			s.signals.asked.Store(true)
		}, err: taken, why: "told to go down before it was at work", again: 1, next: []string{importing}},
		"it is told to restart": {before: func(s *engineStart) { s.goesDown(nil) },
			why: "told to go down before it was at work", again: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start, parent, path, was := onTrial(t, quiet)
			if tc.before != nil {
				tc.before(start)
			}
			start.over(tc.err, quiet)
			start.file.end()
			if parent.again != tc.again || parent.unsaid != 0 || len(parent.failed) != 0 {
				t.Errorf("its parent process heard %+v, want %d times that another is to follow", parent, tc.again)
			}
			if want := append([]string{"-config=" + path}, tc.next...); !slices.Equal(parent.next, want) {
				t.Errorf("the next one is started with %q, want %q", parent.next, want)
			}
			next := engineFile(t.Context(), start.flags.cfg, quiet)
			t.Cleanup(next.end)
			if next.tries() {
				t.Error("the next one tries the same again")
			}
			is, holds := theChange(t, path)
			if is.State != settingsfile.ChangePutBack || !strings.Contains(is.Why, tc.why) || holds != was {
				t.Errorf("the next one finds the change as %+v, want it put back as %q, and the file holds\n%s", is, tc.why,
					holds)
			}
			if read, err := next.tierA(); err != nil || len(read.boot.Node.Labels) != 0 {
				t.Errorf("the next one goes by %+v (%v)", read.boot, err)
			}
		})
	}
}

// A NODE THAT ISN'T AT WORK IN TIME GOES BACK TO ITS OLD SETTINGS, whatever its start is at by then, and one that is stays
// as it is.
//
// Mutations: never look at the clock; look at it once the node is at work; end nothing where the time is over before there
// is a run to end; or lose what the engine itself ended with.
func TestANodeThatIsNotAtWorkInTimeGoesBack(t *testing.T) {
	t.Parallel()
	hung := errors.New("the store didn't open")
	for name, tc := range map[string]struct {
		// runs is that there is a run to end from the start, and works that the node gets to work within the time.
		runs, works bool
		// ends is what the run ends with once it is told to, nil for the lateness itself.
		ends error
		why  string
	}{
		"the start goes on":           {runs: true, why: errLate.Error()},
		"it fails as it is ended":     {runs: true, ends: hung, why: errLate.Error() + ": " + hung.Error()},
		"there is no run to end yet":  {why: errLate.Error()},
		"the node is at work by then": {runs: true, works: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				quiet := slog.New(slog.DiscardHandler)
				start, parent, path, was := onTrial(t, quiet)
				var ended atomic.Int32
				if tc.runs {
					start.file.endBy(func() { ended.Add(1) })
				}
				time.Sleep(engine.NodeReturnWait() - time.Second)
				synctest.Wait()
				if err := start.file.lateness(); err != nil || ended.Load() != 0 {
					t.Fatalf("with a second left the run was ended %d times: %v", ended.Load(), err)
				}
				if tc.works {
					start.follow(t.Context(), atWork(), quiet)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if !tc.runs {
					start.file.endBy(func() { ended.Add(1) })
				}
				if tc.works {
					if err := start.file.lateness(); err != nil || ended.Load() != 0 {
						t.Errorf("a node at work was ended %d times: %v", ended.Load(), err)
					}
					return
				}
				err := start.file.lateness()
				if err == nil || ended.Load() != 1 {
					t.Fatalf("once the time is over the run was ended %d times: %v", ended.Load(), err)
				}
				if tc.ends != nil {
					err = tc.ends
				}
				start.over(err, quiet)
				start.file.end()
				if len(parent.failed) != 0 || parent.unsaid != 0 {
					t.Errorf("its parent process heard %+v", parent)
				}
				next := engineFile(t.Context(), start.flags.cfg, quiet)
				defer next.end()
				if is, holds := theChange(t, path); is.State != settingsfile.ChangePutBack || is.Why != tc.why || holds != was {
					t.Errorf("the next one finds the change as %+v, want %q, and the file holds\n%s", is, tc.why, holds)
				}
			})
		})
	}
}

// A CHANGE THAT MAY SHUT EVERYBODY OUT STAYS ONCE SOMEBODY HAS IT KEPT, and not as the node is at work with it: until when
// they can is said, and counts from there. Where nobody has by then, the node is to go back, and it is still not too late
// until it does. However the engine ends before that, the next one goes by the old settings, and says why. That it may is
// said as the change is made, and stands, or only once the node is at work with it: it was stopped, and is alone by now.
//
// Mutations: keep it as the node is at work, or never; count the time from the start; end the run as the time for getting to
// work is over; go back once it was kept, before the time is over, or more than once; refuse it once that is over; tell the
// parent process of a failure that the next one doesn't share; go by what was said as it was made alone, or by what is so
// now; ask of other settings than it changed.
func TestAChangeThatMayShutEverybodyOutWaitsForSomebody(t *testing.T) {
	t.Parallel()
	for _, saidAsMade := range []bool{true, false} {
		t.Run(fmt.Sprintf("said as it was made: %v", saidAsMade), func(t *testing.T) {
			t.Parallel()
			waitsForSomebody(t, saidAsMade)
		})
	}
}

func waitsForSomebody(t *testing.T, saidAsMade bool) {
	const starts, never = 3 * time.Minute, -time.Second
	lost := errors.New("the broker is lost")
	for name, tc := range map[string]struct {
		// keeps is how long the node is at work before somebody has it keep the change, and ends how long it runs.
		keeps, ends time.Duration
		// down is that it is told to go down then, and err what it fails with otherwise.
		down bool
		err  error
		why  string
	}{
		"nobody does":                       {keeps: never, ends: 2 * engine.NodeReturnWait(), down: true, why: errUnkept.Error()},
		"somebody does at once":             {ends: 2 * engine.NodeReturnWait(), err: lost},
		"somebody does in time":             {keeps: engine.NodeReturnWait() - time.Second, ends: 2 * engine.NodeReturnWait(), err: lost},
		"somebody does as it is to go back": {keeps: engine.NodeReturnWait() + time.Second, ends: 2 * engine.NodeReturnWait(), err: lost},
		"it is told to go down before": {keeps: never, ends: time.Minute, down: true,
			why: "the node was told to go down before anybody had it keep that"},
		"it fails before":              {keeps: never, ends: time.Minute, err: lost, why: lost.Error()},
		"it fails as it is to go back": {keeps: never, ends: 2 * engine.NodeReturnWait(), err: lost, why: lost.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				quiet := slog.New(slog.DiscardHandler)
				start, parent, path, was := onTrial(t, quiet, func(asked *settingsfile.Asked) { asked.NeedsKeeping = saidAsMade })
				var back atomic.Int32
				node := atWork()
				node.back = func() { back.Add(1) }
				node.mayShut = func(settings []string) bool { return !saidAsMade && slices.Equal(settings, []string{"node.labels"}) }
				start.file.endBy(func() {
					t.Error("the time for getting to work ends the run of a node that is at work")
					go start.file.end() // Or what ends such a run by force ends this process.
				})
				time.Sleep(starts)
				run, over := context.WithCancel(t.Context())
				defer over()
				go start.follow(run, node, quiet)
				synctest.Wait()
				began := time.Now()
				is, err := start.file.at.Change(start.file.node)
				if err != nil || is.State != settingsfile.ChangeTrying || !is.KeepBy.Equal(began.Add(engine.NodeReturnWait())) ||
					parent.unsaid != 0 {
					t.Fatalf("at work with it, the change is %+v (%v), and its parent process heard %+v", is, err, parent)
				}
				// goes is that the node is told to go back, once the time is over and never before.
				goes := func(at time.Duration, kept bool) {
					t.Helper()
					time.Sleep(time.Until(began.Add(at)))
					synctest.Wait()
					want := int32(0)
					if at >= engine.NodeReturnWait() && !kept {
						want = 1
					}
					if back.Load() != want {
						t.Errorf("after %v at work the node was told %d times to go back, want %d", at, back.Load(), want)
					}
				}
				late := tc.keeps > engine.NodeReturnWait()
				if tc.keeps != never {
					goes(tc.keeps, false)
					for range 2 {
						if err := start.keep(); err != nil || start.file.tries() || parent.unsaid != 1 {
							t.Fatalf("somebody has it kept: %v, and its parent process heard %+v", err, parent)
						}
					}
					goes(tc.ends, !late)
				} else {
					goes(min(tc.ends, engine.NodeReturnWait()-time.Second), false)
					goes(tc.ends, false)
				}
				over()
				if tc.down {
					start.goesDown(nil)
				}
				start.over(tc.err, quiet)
				start.file.end()
				if failed := len(parent.failed); (failed > 0) != (tc.keeps != never) {
					t.Errorf("its parent process heard of %d failures", failed)
				}
				next := engineFile(t.Context(), start.flags.cfg, quiet)
				defer next.end()
				state, holds := settingsfile.ChangePutBack, was
				if tc.keeps != never {
					state, holds = settingsfile.ChangeKept, strings.Replace(was, "node:\n", "node:\n  labels:\n    disk: fast\n", 1)
				}
				if is, now := theChange(t, path); is.State != state || is.Why != tc.why || now != holds {
					t.Errorf("the next one finds the change as %+v, want %s for %q, and the file holds\n%s", is, state, tc.why, now)
				}
			})
		})
	}
}

// SOMEBODY MAY HAVE THE NODE KEEP IT WHILE IT IS STILL READ WHO ELSE TAKES REQUESTS. From then on it waits for nobody, nothing says
// that it does, and the node stays.
//
// Mutation: say that it waits, whatever became of it meanwhile.
func TestAChangeKeptBeforeItWaitsForSomebody(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		said := &lockedBuffer{}
		log := slog.New(slog.NewTextHandler(said, nil))
		start, _, path, _ := onTrial(t, log)
		node := atWork()
		node.mayShut = func([]string) bool {
			if err := start.keep(); err != nil {
				t.Errorf("somebody has the node keep it: %v", err)
			}
			return true
		}
		node.back = func() { t.Error("the node goes back from a change that it keeps") }
		start.follow(t.Context(), node, log)
		if is, _ := theChange(t, path); is.State != settingsfile.ChangeKept || strings.Contains(said.String(), "awaits_keeping") {
			t.Errorf("the change is %+v, and the node said\n%s", is, said)
		}
	})
}

// WHAT LIES BESIDE THE FILE SAYS WHETHER A CHANGE STAYS. One that can't be settled isn't kept, whoever says so, and can be
// once that is put right; one that is settled is, though not all of that could be written down.
//
// Mutations: take either for the other; forget the one that couldn't be settled.
func TestOnlyAChangeThatIsSettledIsKept(t *testing.T) {
	t.Parallel()
	quiet := slog.New(slog.DiscardHandler)
	beside := func(path, suffix string) string {
		return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+"@cli-test"+suffix)
	}
	for name, tc := range map[string]struct {
		asked func(*settingsfile.Asked)
		// works has the node be at work with the change.
		works func(*engineStart)
	}{
		"somebody says so": {toBeKept, func(s *engineStart) { s.file.isAtWork() }},
		"it is at work":    {func(*settingsfile.Asked) {}, func(s *engineStart) { s.follow(t.Context(), atWork(), quiet) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			start, parent, path, _ := onTrial(t, quiet, tc.asked)
			record := beside(path, ".change")
			known, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Dir(record), filepath.Base(record), "{")
			tc.works(start)
			if err := start.keep(); err == nil || !start.file.tries() || parent.unsaid != 0 {
				t.Errorf("where what is known of the change can't be read, it is kept (%v), and its parent process heard %+v", err, parent)
			}
			writeFile(t, filepath.Dir(record), filepath.Base(record), string(known))
			// Nothing can be written in the place of a folder that holds something.
			if err := os.MkdirAll(filepath.Join(beside(path, ".change-next"), "held"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := start.keep(); err != nil || start.file.tries() || parent.unsaid != 1 {
				t.Errorf("once that is put right, it isn't kept: %v, and its parent process heard %+v", err, parent)
			}
			if is, _ := theChange(t, path); is.State != settingsfile.ChangeKept {
				t.Errorf("the change is %+v", is)
			}
		})
	}
}

// hangsEnv names the file that the process of [TestAStartThatHangsOnTrialIsEnded] starts with, which is this test in
// another one, and watchedEnv is set where the engine watches its own stop there.
const (
	hangsEnv   = "CREWLET_CLI_TEST_HANGS_WITH"
	watchedEnv = "CREWLET_CLI_TEST_WATCHES_ITS_STOP"
)

// leftAlone is what that process says once the engine watches its stop no more.
const leftAlone = "the engine's stop was left to the engine"

// A START THAT HANGS ON ITS CHANGED SETTINGS IS ENDED BY FORCE once it was told to end and doesn't, or the node would
// never come back from them. BUT NOT WHILE THE ENGINE WATCHES ITS OWN STOP, which may wait for a copy of a database, and
// which leaves word where it hangs: ended from here, that would be lost.
//
// Mutations: wait for it; never ask whether the engine watches its stop; or leave the process alone once it doesn't any more.
func TestAStartThatHangsOnTrialIsEnded(t *testing.T) {
	if path := os.Getenv(hangsEnv); path != "" {
		synctest.Test(t, func(t *testing.T) {
			file := engineFile(t.Context(), configFlags{bootstrap: &path}, slog.New(slog.NewTextHandler(os.Stderr, nil)))
			watched, limit := 0*time.Second, engine.StopLimit(seat.SeatLeaseTTL)
			if os.Getenv(watchedEnv) != "" {
				watched = 3 * limit
			}
			file.endBy(func() {
				if watched == 0 {
					return
				}
				began := time.Now()
				file.closes(func() bool { return time.Since(began) < watched })
				time.AfterFunc(watched, func() { fmt.Fprintln(os.Stderr, leftAlone) })
			})
			time.Sleep(engine.NodeReturnWait() + watched + 2*limit)
		})
		return // It was never ended, and passes.
	}
	t.Parallel()
	for name, watched := range map[string]bool{"no stop of the engine's": false, "a stop that the engine watches": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := bootstrapForURL(t, "http://127.0.0.1:1")
			was := changesFile(t, path, "node:\n", "node:\n  labels:\n    disk: fast\n")
			child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestAStartThatHangsOnTrialIsEnded$")
			child.Env = append(os.Environ(), hangsEnv+"="+path)
			if watched {
				child.Env = append(child.Env, watchedEnv+"=1")
			}
			said, err := child.CombinedOutput()
			if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != seat.WatchdogExitCode ||
				strings.Contains(string(said), leftAlone) != watched {
				t.Fatalf("it ended with %v, want status %d, and after the engine's own watch where there is one; it said\n%s",
					err, seat.WatchdogExitCode, said)
			}
			next := engineFile(t.Context(), configFlags{bootstrap: &path}, slog.New(slog.DiscardHandler))
			defer next.end()
			if is, holds := theChange(t, path); is.State != settingsfile.ChangePutBack || holds != was {
				t.Errorf("the next one finds the change as %+v, and the file holds\n%s", is, holds)
			}
		})
	}
}

// `crewlet run` LEAVES ITS ENGINE'S STOP TO THE ENGINE, by [engine.Options.Closes]: read from the source, since only a
// stop that hangs in a whole node shows it.
//
// Mutation: hand the engine anything else, or nothing.
func TestRunLeavesTheEnginesStopToTheEngine(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	handed := false
	ast.Inspect(file, func(n ast.Node) bool {
		if set, ok := n.(*ast.AssignStmt); ok && len(set.Lhs) == len(set.Rhs) {
			for i, to := range set.Lhs {
				handed = handed || types.ExprString(to) == "opts.Closes" && types.ExprString(set.Rhs[i]) == "start.file.closes"
			}
		}
		return true
	})
	if !handed {
		t.Error("runEngine doesn't have its engine say that it watches its own stop, so one that hangs on changed " +
			"settings is ended before it leaves word of where")
	}
}

// WHAT STANDS IN FOR AN ENGINE GOES BY SETTINGS THAT ONE GOT TO WORK WITH: it is there to answer, and changed ones may be
// what keeps an engine from it. It tries nothing itself.
//
// Mutations: go by the file as it lies there; try the change, or take back one that nothing was started with yet; leave
// the one that failed for the next engine.
func TestWhatStandsInForAnEngineGoesByProvenSettings(t *testing.T) {
	t.Parallel()
	quiet := slog.New(slog.DiscardHandler)
	for name, tc := range map[string]struct {
		failed bool
		is     settingsfile.ChangeState
	}{
		"a change nothing was started with yet":       {is: settingsfile.ChangeUntried},
		"a change that an engine didn't come up with": {failed: true, is: settingsfile.ChangePutBack},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			addr, elsewhere := lastingAddr(t), lastingAddr(t)
			path := bootstrapForURL(t, "http://"+addr)
			was := changesFile(t, path, portOf(addr), portOf(elsewhere))
			flags, err := parseNodeFlags("run", []string{path}, t.Output())
			if err != nil {
				t.Fatal(err)
			}
			if tc.failed {
				engineFile(t.Context(), flags.cfg, quiet).end()
			}
			c, err := standIn(t.Context(), flags, engineparent.Waiting{Stopped: &engineparent.Stopped{
				By: "ada@example.test", ByKind: iam.ActorHuman}}, bindTCP, quiet)
			t.Cleanup(func() { c.leave(false) })
			if err != nil {
				t.Fatal(err)
			}
			if at := c.listeners.api.addr(); at != addr {
				t.Errorf("it answers at %s, want %s, where the node did", at, addr)
			}
			is, holds := theChange(t, path)
			if is.State != tc.is || (holds == was) != tc.failed {
				t.Errorf("it leaves the change as %+v, want it %s, and the file holds\n%s", is, tc.is, holds)
			}
			if moved, err := c.file.moved(); err != nil || moved != nil {
				t.Errorf("it finds the file to be another (%v) than what it goes by", err)
			}
		})
	}
}

// A CHANGE THAT IT TAKES IS JUDGED BY THE START THAT WILL TRY IT: by the program that lies where the node's is installed, which
// may be another release than its own by now, and with the company file that one is still to import.
//
// Mutations: ask its own program, or leave the company file out.
func TestWhatStandsInForAnEngineAsksTheNextStart(t *testing.T) {
	path, program := bootstrapForURL(t, "http://"+lastingAddr(t)), filepath.Join(t.TempDir(), "crewlet")
	if err := programtest.WriteFile(program, []byte("#!/bin/sh\necho \"asked to $*\" >&2\nexit 3\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = append([]string{program}, args[1:]...)
	t.Setenv(mainProbeEnv, "1") // Were its own program asked, that would run every case here instead.
	flags, err := parseNodeFlags("run", []string{path, "-import-company", "b.yaml"}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	c, err := standIn(t.Context(), flags, engineparent.Waiting{Failure: engineparent.Failure{Error: "no broker"}, Tries: 1},
		bindTCP, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { c.leave(false) })
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.node.Change(t.Context(), engine.SettingsChange{Patch: json.RawMessage(`{"node": {"max_concurrent": 4}}`)})
	would, _ := errors.AsType[*engine.WouldNotStart](err)
	if want := "asked to engine -check -config=" + path + " -import-company=b.yaml"; would == nil || !strings.HasSuffix(would.Reason, want) {
		t.Errorf("a change is refused with %v, want what the next start answers to:\n%s", err, want)
	}
}

// A NODE COMES BACK FROM SETTINGS IT CAN'T RUN WITH, by itself and at once, and says what kept it from them; and those it
// gets to work with stay, over the restarts after it too.
//
// Mutations: start the engine by the file as it lies there; end the node with the engine that failed; never say that the
// node is at work, or take the change back all the same.
func TestANodeKeepsOnlyTheSettingsItGetsToWorkWith(t *testing.T) {
	node := runsNode(t)
	folder := filepath.Join(filepath.Dir(node.cfg), "stream")
	restarts := func(want string) {
		t.Helper()
		if said, err := node.told("restart", "-wait"); err != nil || !strings.Contains(said, "cli-test is back.") {
			t.Fatalf("the node told to restart with %s = %v, said %q", want, err, said)
		}
	}
	// Right in itself, and nothing that a start gets past: the broker is to keep its messages below a file.
	was := changesFile(t, node.cfg, folder, filepath.Join(node.company, "stream"))
	restarts("settings it can't run with")
	is, holds := theChange(t, node.cfg)
	if is.State != settingsfile.ChangePutBack || !strings.Contains(is.Why, "not a directory") || holds != was {
		t.Errorf("the change is %+v, and the file holds\n%s", is, holds)
	}
	if status, body := asks(t, node.url+"/health", ""); status != http.StatusOK {
		t.Errorf("/health = %d %v once the node is back", status, body)
	}

	changesFile(t, node.cfg, "node:\n", "node:\n  labels:\n    disk: fast\n")
	restarts("settings it runs with")
	eventually(t, "the node to keep its settings", node.alive, func() bool {
		is, _ := theChange(t, node.cfg)
		return is.State == settingsfile.ChangeKept
	})
	_, kept := theChange(t, node.cfg)
	restarts("the settings it has")
	if is, holds := theChange(t, node.cfg); is.State != settingsfile.ChangeKept || holds != kept || holds == was {
		t.Errorf("after one more restart the change is %+v, and the file holds\n%s", is, holds)
	}
	node.ends("keeps its settings")
}
