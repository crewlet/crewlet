package executor_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// tidyLine is what the sessions plugin keeps of a tidy-up's session, input tokens spent so
// far, more set over it.
func tidyLine(input int, more string) string {
	return spentLine("ses_tidy", 0.25, input, 1, 0, 0, 0, besideIt+more)
}

// tidyUp puts what the sessions plugin says of a tidy-up into work, the work directory of a run:
// how it goes, and what it has spent.
func tidyUp(t *testing.T, work, word, spent string) {
	t.Helper()
	for name, text := range tidyFiles(word, spent) {
		// Moved into place whole, as the plugin does.
		if err := os.WriteFile(filepath.Join(work, name+".next"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(work, name+".next"), filepath.Join(work, name)); err != nil {
			t.Fatal(err)
		}
	}
}

// tidyFiles is those files by their names.
func tidyFiles(word, spent string) map[string]string {
	p := executor.Paths{Home: "/h"}
	name := strings.TrimPrefix(p.OpenCodePass(), p.WorkDir()+"/")
	return map[string]string{name: word + "\n", name + ".spent": spent}
}

// heldForTidyUp starts a run whose tidy-up is at work, a request of its under way, and waits
// until the script says that it has only that left, and no more that its harness is over.
func heldForTidyUp(t *testing.T, o scriptOpts) *scriptJob {
	t.Helper()
	o.inWorkDir = tidyFiles("working", tidyLine(7, `,"unsaid":true`))
	j := startScript(t, o)
	j.await("the run's answer to stand and its tidy-up to go on", func() bool {
		_, marked := os.Stat(j.paths.Finishing())
		_, over := os.Stat(j.paths.Done())
		return marked == nil && errors.Is(over, fs.ErrNotExist)
	})
	return j
}

// hourOn moves a clocked script an hour on from where its wait for a tidy-up began: read
// once as that does, and again in it.
func hourOn(j *scriptJob) {
	j.t.Helper()
	reads := func() int { return strings.Count(readIn(j.t, j.dir, "clock-reads"), "\n") }
	held := reads()
	j.await("the script to wait for the tidy-up", func() bool { return reads() >= held+2 })
	writeClock(j.t, j.dir, clockStart+3600)
}

// passesEnded is how the run's passes ended, as its box says it.
func passesEnded(t *testing.T, j *scriptJob) string {
	t.Helper()
	return readIn(t, j.paths.WorkDir(), filepath.Base(j.paths.PassesEnded()))
}

// tidied is that record of a tidy-up that ended how.
func tidied(how sandbox.PassOutcome) string {
	return `{"v":1,"passes":[{"pass":"memory","outcome":"` + string(how) + `"}]}` + "\n"
}

// A RUN'S SERVER IS HELD FOR OPENCODE'S TIDY-UP OF ITS MEMORY, ITS ANSWER OUT BEFORE. Once the
// answer stands, its spend and its session kept, the job is finishing and not over, for an hour
// at most; over again as the tidy-up is, which is recorded. What the run's own spent is said
// once more by then, and what the tidy-up did comes after all else: beside the answer, it
// would have that go out marked as cut.
//
// Mutations, each red: stop the server with the client; leave the job over as it waits; hold it
// before its session is packed, or its spend is said; say the tidy-up's with the run's, or
// never; leave the job finishing once it is over.
func TestAnOpenCodeRunsServerIsHeldForItsTidyUp(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		j := heldForTidyUp(t, scriptOpts{shell: sh})
		if mark := readIn(t, j.paths.WorkDir(), "finishing"); mark != `{"v":1,"code":0,"passes":["memory"],"bound_s":3630}`+"\n" {
			t.Errorf("the job's mark is %q", mark)
		}
		if _, err := os.Stat(j.paths.SessionCapture()); err != nil || strings.Count(readIn(t, j.dir, "sessions-listed"), "\n") != 1 {
			t.Errorf("as its answer goes out its session is packed (%v) and its server was asked for the run's sessions %q, want once", err,
				readIn(t, j.dir, "sessions-listed"))
		}
		tidyUp(t, j.paths.WorkDir(), "done", tidyLine(1000, ""))
		run := j.wait()
		if over := readIn(t, j.paths.WorkDir(), filepath.Base(j.paths.Done())); run.code != 0 || over != "harness-over\n" {
			t.Errorf("exit %d, its end marked %q, want 0 and the harness over:\n%s", run.code, over, run.stderr)
		}
		if got := passesEnded(t, j); got != tidied(sandbox.PassDone) {
			t.Errorf("its passes are recorded as %q", got)
		}
		own, after, said := strings.Cut(run.stdout, tidyLine(1000, ""))
		if !said || strings.Count(own, `{"type":"crewlet.usage"`) != 2 || strings.Contains(own+after, "ses_tidy") || strings.Contains(after, "crewlet.usage") {
			t.Errorf("the tidy-up's spend is not said once, after the run's own, which is said twice:\n%s", run.stdout)
		}
		if res := (executor.OpenCode{}).Parse([]byte(run.stdout)); res.InputTokens != 51+1000 || res.OutputTokens != 5+1 || res.CostUSD != 0.75 {
			t.Errorf("in the end it is charged %d in, %d out, $%v; want the run's 51, 5 and 0.5 with the tidy-up's 1000, 1 and 0.25",
				res.InputTokens, res.OutputTokens, res.CostUSD)
		}
		assertServerStopped(t, run)
		j.assertGroupGone()
	})
}

// A TIDY-UP THAT IS NOT OVER IS CUT, and recorded so: an hour on, as the engine asks the job to
// end, or as the job is torn down; or it went with its server, and crashed. What it spent is
// said all the same, short where a request was under way.
//
// Mutations, each red: wait for good; not hear the end request; record nothing as the job is
// torn down; go on waiting for a server that is gone, or call that cut; drop what it spent.
func TestATidyUpThatOutlastsItsOpenCodeRunIsCut(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for name, c := range map[string]struct {
			clocked bool
			stop    func(j *scriptJob)
			ended   sandbox.PassOutcome
			code    int
		}{
			"an hour on":        {true, hourOn, sandbox.PassCut, 0},
			"asked to end":      {false, func(j *scriptJob) { j.signalScript(syscall.SIGUSR1) }, sandbox.PassCut, 0},
			"torn down":         {false, func(j *scriptJob) { j.signalScript(syscall.SIGTERM) }, sandbox.PassCut, 143},
			"its server killed": {false, func(j *scriptJob) { killServer(t, j) }, sandbox.PassCrashed, 0},
		} {
			j := heldForTidyUp(t, scriptOpts{shell: sh, clocked: c.clocked})
			c.stop(j)
			run := j.waitWithin(promptEnd, name+", it waited for the tidy-up all the same")
			if got := passesEnded(t, j); run.code != c.code || got != tidied(c.ended) {
				t.Errorf("%s: exit %d, its passes recorded as %q; want %d and %q\n%s", name, run.code, got, c.code, tidied(c.ended), run.stderr)
			}
			if res := (executor.OpenCode{}).Parse([]byte(run.stdout)); res.InputTokens != 51+7 || !executor.OpenCodeUnanswered([]byte(run.stdout)) {
				t.Errorf("%s: charged %d in, a request unanswered %v; want the run's 51 with the tidy-up's 7, and one:\n%s", name,
					res.InputTokens, executor.OpenCodeUnanswered([]byte(run.stdout)), run.stdout)
			}
			j.assertGroupGone()
		}
	})
}

// killServer kills the run's server under it.
func killServer(t *testing.T, j *scriptJob) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readIn(t, j.dir, "serve.pid")))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

// THE SHELLS A RUN LEFT END AS ITS HOLD BEGINS, not with the tidy-up an hour on, and quietly,
// since OpenCode tells an agent of one that ended and the run's would go on from it. A run
// that isn't held leaves them to its server's end.
//
// Mutations, each red: leave them running; end them so that OpenCode tells; end them in a run
// that isn't held.
func TestTheShellsAnOpenCodeRunLeftEndAsItIsHeld(t *testing.T) {
	t.Parallel()
	forEachShell(t, func(t *testing.T, sh boxShell) {
		left := scriptOpts{shell: sh, env: []string{"FAKE_OVER=msg_last"}}
		j := heldForTidyUp(t, left)
		tidyUp(t, j.paths.WorkDir(), "done", tidyLine(1000, ""))
		if run := j.wait(); run.code != 0 || readIn(t, run.dir, "jobs-ended") != "--param id=sh_1 --param quiet=true\n" {
			t.Errorf("exit %d, and these were ended: %q, want the one shell left, quietly\n%s", run.code, readIn(t, run.dir, "jobs-ended"), run.stderr)
		}
		if run := runScript(t, left); run.code != 0 || readIn(t, run.dir, "jobs-ended") != "" {
			t.Errorf("exit %d with nothing to hold for, and these were ended: %q\n%s", run.code, readIn(t, run.dir, "jobs-ended"), run.stderr)
		}
	})
}

// ONLY A RUN WHOSE ANSWER STANDS IS HELD FOR A TIDY-UP. One that failed, or is asked to end,
// records it as cut; one whose tidy-up was over before it holds for nothing; and one that had
// none says nothing of any. What a tidy-up spent is charged in each.
//
// Mutations, each red: hold a failed run, or one asked to end; leave its tidy-up's spend out;
// hold for one that is over; record one that never was.
func TestAnOpenCodeRunIsHeldForATidyUpAtWorkAlone(t *testing.T) {
	t.Parallel()
	asked := func(j *scriptJob) {
		j.await("the run to start", func() bool {
			_, err := os.Stat(filepath.Join(j.dir, "refreshed"))
			return err == nil
		})
		j.signalScript(syscall.SIGUSR1)
	}
	forEachShell(t, func(t *testing.T, sh boxShell) {
		for name, c := range map[string]struct {
			word, ended string
			env         []string
			stop        func(j *scriptJob)
			code        int
		}{
			"a failed run": {"working", tidied(sandbox.PassCut), []string{"FAKE_RUN_EXIT=3"}, nil, 3},
			// Its client ends well, or its exit alone would keep it from being held.
			"one asked to end":   {"working", tidied(sandbox.PassCut), []string{"FAKE_RUN_UNTIL=interrupted", "FAKE_RUN_TERM_EXIT=0"}, asked, 0},
			"its tidy-up over":   {"done", tidied(sandbox.PassDone), nil, nil, 0},
			"its tidy-up failed": {"crashed", tidied(sandbox.PassCrashed), nil, nil, 0},
			"none":               {"", "", nil, nil, 0},
		} {
			o, spent := scriptOpts{shell: sh, env: c.env, times: &executor.OpenCodeTimes{Sync: time.Hour}}, 51
			if c.word != "" {
				o.inWorkDir, spent = tidyFiles(c.word, tidyLine(7, "")), 51+7
			}
			j := startScript(t, o)
			if c.stop != nil {
				c.stop(j)
			}
			run := j.waitWithin(promptEnd, name+" was held")
			if _, err := os.Stat(j.paths.Finishing()); err == nil || run.code != c.code || passesEnded(t, j) != c.ended {
				t.Errorf("%s: exit %d, marked as finishing %v, its passes recorded as %q; want %d, unmarked and %q\n%s", name, run.code,
					err == nil, passesEnded(t, j), c.code, c.ended, run.stderr)
			}
			if res := (executor.OpenCode{}).Parse([]byte(run.stdout)); res.InputTokens != spent {
				t.Errorf("%s: it is charged %d in, want %d:\n%s", name, res.InputTokens, spent, run.stdout)
			}
		}
	})
}

// THE ENGINE WAITS FOR A TIDY-UP AS LONG AS ITS SCRIPT DOES, and for what the script says after
// it: past the runner's bound the engine cuts the job itself.
//
// Mutation: bound the runner's wait by the script's alone.
func TestTheEngineOutwaitsAnOpenCodeRunsTidyUp(t *testing.T) {
	t.Parallel()
	if got := executor.New(executor.OpenCode{}).PassBound(); got != time.Hour+30*time.Second {
		t.Errorf("the engine waits %s for a tidy-up its script gives an hour", got)
	}
}

// WHAT IS STILL OUT AS A RUN'S ANSWER IS READ LEAVES ITS SPEND WHOLE: its server lives on for
// the tidy-up, and the read at the job's end says whether it was answered.
//
// Mutations, each red: mark the answer's read for a text still out, or for any other request;
// or the last read for neither.
func TestAnAnswerReadWhileATidyUpRunsIsNotShort(t *testing.T) {
	t.Parallel()
	for more, why := range map[string]types.SpendGapWhy{
		`,"unsaid":true`: types.SpendWhyInterrupted,
		`,"side":true`:   types.SpendWhySideUnanswered,
	} {
		runner := executor.NewOpenCode()
		b := box(t, runner)
		p := paths(b)
		b.Put(executor.OpenCode{}.Output(p).Stdout, `{"type":"step_start","part":{"messageID":"msg_1"}}`+"\n"+
			`{"type":"text","part":{"text":"done"}}`+"\n"+`{"type":"crewlet.usage","session":"ses_run","sessions":{"data":[`+
			`{"id":"ses_run","tokens":{"input":100,"output":20}}]}}`+"\n"+tidyLine(7, more))
		b.Put(p.Finishing(), `{"v":1,"code":0,"passes":["memory"],"bound_s":3630}`)
		for _, c := range []struct {
			handle sandbox.RunHandle
			code   string
			why    types.SpendGapWhy
		}{
			{handle: sandbox.RunHandle{InPasses: true, Finishing: true}},
			{handle: sandbox.RunHandle{InPasses: true}, code: "0", why: why},
		} {
			b.Put(p.ExitCode(), c.code)
			res, err := runner.Collect(t.Context(), b, c.handle, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if res.InputTokens != 107 || res.SpendGapWhy != c.why || (res.SpendGap == types.SpendCut) != (c.why != "") {
				t.Errorf("%s, finishing %v: charged %d, marked %q (%q); want 107, and %q", more, c.handle.Finishing,
					res.InputTokens, res.SpendGap, res.SpendGapWhy, c.why)
			}
		}
	}
}
