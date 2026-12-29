package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// museReleases are the releases whose records (testdata/muse/<release>/notices-*.jsonl) the
// notices are read off: the newest Muse Code this was measured on, and the first.
var museReleases = []string{"1.5.5", "1.4.25"}

// museLines is release's recorded lines of a kind (notices-<kind>.jsonl).
func museLines(t *testing.T, release, kind string) []string {
	t.Helper()
	lines := strings.SplitAfter(readFixture(t, "muse/"+release+"/notices-"+kind+".jsonl"), "\n")
	return lines[:len(lines)-1]
}

// museBox is a run of release's whose main agent answered with a sub-agent at work: its
// Stop hook's flags, both records, each with the lines it goes on with, and the sub-agent.
type museBox struct {
	f           flags
	main, child string
	agent, own  []string
	sub         heldWork
}

// The lines of museBox's records its sub-agent's end is in: its result, Muse's notice of it,
// that notice handed over, and the request that held it; and its own newest request, and
// its end.
const (
	museSubResult = iota + 6
	museSubQueued
	museSubDrained
	museSubTold
	museOwnRequest = 1
	museOwnEnd     = 2
)

func newMuseBox(t *testing.T, release string) museBox {
	t.Helper()
	ids := map[string][2]string{
		"1.5.5":  {"01a2bf78-8a33-75d1-8716-db21ea21c89c", "01a2bf78-8abd-7621-8933-f96f7bd866f6"},
		"1.4.25": {"01a2bf78-efd7-7e22-95e6-34d2f76b4e91", "01a2bf78-f000-7270-9dd7-dcdf7d7b82e1"},
	}[release]
	dir := t.TempDir()
	b := museBox{f: hookFlags(t, dir), main: filepath.Join(dir, "session.jsonl"),
		child: filepath.Join(dir, "subagent", ids[1], "session.jsonl"),
		agent: museLines(t, release, "agent"), own: museLines(t, release, "child"),
		sub: heldWork{ID: ids[0], Kind: "subagent", Name: "check-brief-left: work beside your caller until you are stopped"}}
	b.f.pointer, b.f.childLines = filepath.Join(dir, "count-record"), filepath.Join(dir, "child-lines")
	write(t, b.f.config, "{}")
	write(t, b.f.pointer, b.main+"\n0\n")
	write(t, b.f.childLines, "")
	write(t, b.main, strings.Join(b.agent[:museSubResult], ""))
	write(t, b.child, strings.Join(b.own[:museOwnRequest], ""))
	return b
}

// museMade is how many requests a museBox's agents made as its main agent came to rest.
const museMade = 3

// museShellLeft is the shell the 1.5.5 record of one (notices-shell.jsonl) is of, at work
// from the line that says so until its end's, with Muse's notice of it before that.
var museShellLeft = heldWork{ID: "01a2bf6a-83b4-71d1-a453-65e6b21dcd17", Kind: "shell",
	Name: "n=0; until [ -e '/tmp/left/gate' ] || [ \"$n\" -ge 600 ]; do sleep 0.1; n=$((n + 1)); done; : > '/tmp/left/over'"}

// The lines of that record the shell's end is in: Muse's notice of it, its own end, and the
// request that held it.
const (
	museShellQueued = 4
	museShellEnd    = 5
	museShellTold   = 7
)

// ends has b's sub-agent end as Muse records it: its own record's end, its result, and
// Muse's notice of it.
func (b museBox) ends(t *testing.T) {
	t.Helper()
	grow(t, b.child, b.own[museOwnEnd])
	grow(t, b.main, b.agent[museSubResult], b.agent[museSubQueued])
}

// A HELD MUSE CODE RUN GOES ON ONCE MUSE HAS AN END TO TELL ITS AGENT: Muse queues a notice
// of each and starts a run on it once its Stop hook returned, so the hook lets go of it then
// and says nothing itself, or its agent hears of it twice in one request. The work is listed
// until that notice, and nothing is once it was handed over, or a request was made since.
// With too few steps for that run, what the hook would let go for is untold. A look that
// begins there and one that has read all along say the same.
//
// Mutations, each red: let go of nothing; let go at an end, before its notice; list an ended
// piece no more while its notice is still to come; take a notice handed over for one that
// waits; read a notice of a shell's as none, or of a sub-agent's; leave a notice out of what
// is untold.
func TestAHeldMuseRunGoesOnOnceMuseHasAnEndToTellItsAgent(t *testing.T) {
	t.Parallel()
	const nothing, working, lets = "nothing", "the work", "to let go"
	for _, tc := range []struct {
		release, kind string
		work          *heldWork
		says          []string // past each line of the record
	}{
		{release: "1.5.5", kind: "agent", says: []string{nothing, working, working, working, working, working, working, lets, nothing, nothing, nothing}},
		{release: "1.4.25", kind: "agent", says: []string{nothing, working, working, working, working, working, working, lets, nothing, nothing, nothing}},
		// A shell's notice comes before its own end.
		{release: "1.5.5", kind: "shell", work: &museShellLeft, says: []string{nothing, nothing, working, working, lets, lets, nothing, nothing}},
	} {
		t.Run(tc.kind+", "+tc.release, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			main, pointer := filepath.Join(dir, "session.jsonl"), filepath.Join(dir, "count-record")
			write(t, pointer, main+"\n0\n")
			write(t, main, "")
			work := newMuseBox(t, tc.release).sub
			if tc.work != nil {
				work = *tc.work
			}
			reading := newMuseWatch(pointer)
			for i, line := range museLines(t, tc.release, tc.kind) {
				grow(t, main, line)
				for name, w := range map[string]*museWatch{"one that has read all along": reading, "one that begins there": newMuseWatch(pointer)} {
					got, err := w.asked(t.Context())
					said := nothing
					switch {
					case errors.Is(err, errHookLets):
						said = lets
					case err != nil:
						t.Fatal(err)
					case reflect.DeepEqual(got, []heldWork{work}):
						said = working
					case len(got) > 0:
						t.Errorf("past line %d, %s is %+v, want %+v or nothing", i, name, got, work)
					}
					if said != tc.says[i] {
						t.Errorf("past line %d, %s says %s, want %s", i, name, said, tc.says[i])
					}
					few, err := w.short(t.Context())
					untold := slices.ContainsFunc(few, func(p heldWork) bool { return p.ID == work.ID && p.untold })
					if err != nil || said == lets && !untold || said == nothing && untold {
						t.Errorf("past line %d, where it says %s, %s has the end untold with too few steps: %v (%v)", i, said, name,
							untold, err)
					}
				}
			}
		})
	}
}

// AN END MUSE QUEUES NO NOTICE OF IS SAID BY THE ENGINE, and only once it can be late no
// more: it is listed for as long as Muse may still be about to queue one, a shell's by its
// own end and a sub-agent's by its result or its own record, and reported untold from then
// on. A request of the main agent's made since held whatever Muse had to say.
//
// Mutations, each red: report it untold at once; list it for good; drop it, or a shell's
// alone; keep it past the main agent's next request; read a sub-agent's end off its result
// alone.
func TestAMuseEndWithNoNoticeIsLeftToTheEngine(t *testing.T) {
	t.Parallel()
	// left is what b's main agent left at work, how it ends, and a request made since.
	type left struct {
		work heldWork
		ends func()
		told string
	}
	for name, tc := range map[string]struct {
		releases []string
		leaves   func(t *testing.T, b museBox) left
	}{
		"a sub-agent's result": {museReleases, func(t *testing.T, b museBox) left {
			return left{b.sub, func() { grow(t, b.main, b.agent[museSubResult]) }, b.agent[museSubTold]}
		}},
		"a sub-agent's own record": {museReleases, func(t *testing.T, b museBox) left {
			return left{b.sub, func() { grow(t, b.child, b.own[museOwnRequest], b.own[museOwnEnd]) }, b.agent[museSubTold]}
		}},
		"a shell's end": {museReleases[:1], func(t *testing.T, b museBox) left {
			lines := museLines(t, museReleases[0], "shell")
			write(t, b.main, strings.Join(lines[:museShellQueued], ""))
			return left{museShellLeft, func() { grow(t, b.main, lines[museShellEnd]) }, lines[museShellTold]}
		}},
	} {
		for _, release := range tc.releases {
			t.Run(name+", "+release, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					b := newMuseBox(t, release)
					l := tc.leaves(t, b)
					w := newMuseWatch(b.f.pointer)
					looks := func(when string, untold bool) {
						t.Helper()
						want := l.work
						want.untold = untold
						if got, err := w.asked(t.Context()); err != nil || !reflect.DeepEqual(got, []heldWork{want}) {
							t.Errorf("%s the look is %+v (%v), want %+v", when, got, err, want)
						}
					}
					looks("while it works,", false)
					l.ends()
					looks("as it ended,", false)
					time.Sleep(museNoticeWait - time.Millisecond)
					looks("with its notice still to come,", false)
					time.Sleep(time.Millisecond)
					looks("past the time for one,", true)
					grow(t, b.main, l.told)
					if got, err := w.asked(t.Context()); err != nil || len(got) != 0 {
						t.Errorf("past a request the look is %+v (%v), want nothing", got, err)
					}
				})
			})
		}
	}
}

// A COMMAND ITS AGENT LOOKED AT, STOPPED OR WAITED FOR IS LISTED AS THAT ONE COMMAND, while it
// runs and no longer: each such call answers under a task of its own, and one taken for a
// command holds the run for something that never ends. Recorded on both releases: of three
// commands left the agent looked at the first, stopped the second and waited for the third,
// so nobody has that one's end to tell it, though its own record of it came past its agent's
// next request.
//
// Mutations, each red: take each task for a command; have an end the agent waited for to tell.
func TestAMuseCommandItsAgentLookedAtIsListedOnce(t *testing.T) {
	t.Parallel()
	// The lines of the record (notices-looked.jsonl) of the third's own end and the request
	// that follows it, and the first of the run's end.
	const thirdEnds, asks, over = 14, 16, 18
	for _, release := range museReleases {
		lines := museLines(t, release, "looked")
		late := slices.Clone(lines[:over])
		copy(late[thirdEnds:], lines[thirdEnds+1:asks+1])
		late[asks] = lines[thirdEnds]
		for name, read := range map[string][]string{"as recorded": lines[:over], "an end written late": late} {
			dir := t.TempDir()
			main, pointer := filepath.Join(dir, "session.jsonl"), filepath.Join(dir, "count-record")
			write(t, pointer, main+"\n0\n")
			write(t, main, strings.Join(read, ""))
			w := newMuseWatch(pointer)
			got, err := w.asked(t.Context())
			if err != nil || len(got) != 1 || !strings.Contains(lines[0], got[0].ID) || !strings.HasPrefix(got[0].Name, "sh -c 'echo $PPID' > ") {
				t.Errorf("%s, %s: at rest the look is %+v (%v), want the first command alone", release, name, got, err)
			}
			grow(t, main, lines[over:]...)
			if got, err := w.look(t.Context()); err != nil || len(got) != 0 {
				t.Errorf("%s, %s: past its end the look is %+v (%v), want nothing", release, name, got, err)
			}
		}
	}
}

// A NOTICE MUSE STARTS NO RUN ON LETS NO HOOK GO: its agent would be told of nothing, and
// the run end beside what still works.
//
// Mutation: let go for any notice.
func TestAMuseNoticeThatStartsNoRunLetsNothingGo(t *testing.T) {
	t.Parallel()
	for _, release := range museReleases {
		b := newMuseBox(t, release)
		w := newMuseWatch(b.f.pointer)
		grow(t, b.main, strings.Replace(b.agent[museSubQueued], museSubEnded, "another", 1))
		if got, err := w.asked(t.Context()); err != nil || len(w.inbox) != 1 || !reflect.DeepEqual(got, []heldWork{b.sub}) {
			t.Errorf("%s: with %d notices waiting the look is %+v (%v), want one, and the sub-agent still at work", release,
				len(w.inbox), got, err)
		}
	}
}

// A MUSE CODE RUN THE ENGINE ENDED IS GIVEN NO FURTHER TURN: Muse starts a run on an end once
// its Stop hook returned, past the engine's end, and past the cap where fewer steps are left
// than that takes. So an end with no steps for its turn is told to the engine as one its
// agent has not heard of, the run's end is marked, and every request made after that is
// refused, whichever agent's. Steps are counted at each look, since a sub-agent at work
// spends them while the hook holds. With steps enough the hook lets go and nothing is.
//
// Mutations, each red: let go whatever steps are left; count them once, as the hook starts;
// leave an end untold with too few; mark no end that left one; refuse nothing, or the main
// agent's alone; refuse a run with steps left its turn.
func TestAMuseRunTheEngineEndedIsGivenNoFurtherTurn(t *testing.T) {
	t.Parallel()
	const over = `{"do":"end","why":"finished"}`
	for name, tc := range map[string]struct {
		left   int    // the steps left as its agent came to rest, -1 for no cap
		spends bool   // its sub-agent makes one more request before it ends
		ends   string // when that is
		told   []bool // the engine's reports: whether each has the sub-agent as untold, not at work
		over   bool
	}{
		"an end while it holds, one step left":               {left: 1, ends: "later", told: []bool{false, true}, over: true},
		"an end while it holds, its steps spent meanwhile":   {left: 2, spends: true, ends: "later", told: []bool{false, true}, over: true},
		"an end while it holds, two steps left":              {left: 2, ends: "later", told: []bool{false}},
		"an end while it holds, two left of three":           {left: 3, spends: true, ends: "later", told: []bool{false}},
		"an end while it holds, no cap":                      {left: -1, ends: "later", told: []bool{false}},
		"an end as it answered, no step left":                {left: 0, ends: "before", told: []bool{true}, over: true},
		"an end as it answered, two steps left":              {left: 2, ends: "before"},
		"an end that crossed the engine's word, no cap":      {left: -1, ends: "with it", told: []bool{false}, over: true},
		"an end that crossed the engine's word, a step left": {left: 1, ends: "with it", told: []bool{false}, over: true},
	} {
		for _, release := range museReleases {
			t.Run(name+", "+release, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					b, rig := newMuseBox(t, release), &stopRig{}
					if tc.left >= 0 {
						b.f.limit = museMade + tc.left
					}
					e := &bubbleEngine{answers: []engineAnswer{told(over)}}
					switch tc.ends {
					case "before":
						b.ends(t)
					case "later":
						e.answers = []engineAnswer{told(`{"do":"hold","wait_seconds":300}`), told(over)}
						if tc.spends {
							time.AfterFunc(30*time.Second, func() { grow(t, b.child, b.own[museOwnRequest]) })
						}
						time.AfterFunc(time.Minute, func() { b.ends(t) })
					case "with it":
						e.as = sync.OnceFunc(func() { b.ends(t) })
					}
					start := time.Now()
					if out, _ := fireOn(t.Context(), museHook, b.f, rig.ask(e), museStop, museHoldEnv); out != "" {
						t.Errorf("the hook answered %q, want nothing: Muse tells its agent itself", out)
					}
					if took := time.Since(start); took > time.Minute+10*time.Second {
						t.Errorf("the hook let go %v in, want within a look of the end", took)
					}
					var want, got []holdReport
					for _, untold := range tc.told {
						r := holdReport{Work: []heldWork{b.sub}, Tells: true}
						if untold {
							r = holdReport{Work: []heldWork{}, Untold: []string{b.sub.ID}, Tells: true}
						}
						want = append(want, r)
					}
					for _, try := range e.all() {
						got = append(got, withoutSteps(try.report))
					}
					if !reflect.DeepEqual(got, want) {
						t.Errorf("the engine was told %+v, want %+v", got, want)
					}
					if _, err := os.Stat(b.f.ended); (err == nil) != tc.over {
						t.Errorf("the run's end is marked: %v, want %v", err == nil, tc.over)
					}
					if began := []int{0}; tc.over == reflect.DeepEqual(rig.beats, began) {
						t.Errorf("the hook began the beats %v; want one of the turn Muse opens only where it may", rig.beats)
					}
					for _, thread := range []string{"the main agent's", "a sub-agent's"} {
						want := ""
						if tc.over {
							want = `{"decision":"block","reason":"crewlet: the run is over"}`
						}
						if out := b.asks(t, thread); out != want {
							t.Errorf("%s next request was answered %q, want %q", thread, out, want)
						}
					}
				})
			})
		}
	}
}

// asks is what b's hook before a request answers one of thread's, its input read to the end:
// one Muse Code still writes as the hook ends would fail the hook, and let the request go.
func (b museBox) asks(t *testing.T, thread string) string {
	t.Helper()
	in := strings.NewReader(`{"hook_event_name":"PreLLMCall","messages":["` + strings.Repeat("x", 1<<20) + `"]}`)
	var out bytes.Buffer
	env := func(name string) string {
		if name == "MUSE_THREAD_ID" {
			return thread
		}
		return "the main agent's"
	}
	if code := museHook(t.Context(), flags{config: b.f.config, ended: b.f.ended}, in, &out, io.Discard, env, hookAsk); code != exitDone {
		t.Errorf("the hook before %s request exited %d, want %d", thread, code, exitDone)
	}
	if in.Len() > 0 {
		t.Errorf("the hook before %s request left %d bytes of its input", thread, in.Len())
	}
	return out.String()
}
