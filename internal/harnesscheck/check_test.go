package harnesscheck

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/jobsupervisor"
	"github.com/crewlet/crewlet/internal/mcprelay"
	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

const (
	// harnessVar names the harness on PATH the check is of, by its
	// providers.llm name: unset, nothing is checked.
	harnessVar = "CREWLET_CHECK_HARNESS"
	// reportVar names the file what was found is written to, for the issue the
	// workflow keeps.
	reportVar = "CREWLET_CHECK_REPORT"
	// keepVar names a directory the boxes are made in and left in, for whoever
	// reads what the harness wrote; its path is to be short ([check.box]).
	keepVar = "CREWLET_CHECK_KEEP"
)

// TestMain runs this test binary as what a run starts it as: a direct box's
// supervisor, or the relay the doctor's harness reaches its tools through. One
// the workflow built is stamped with the note helpers beside it, as an engine
// is; any other builds its own, where it has a harness to check.
func TestMain(m *testing.M) {
	jobsupervisor.DispatchIfSupervisor()
	mcprelay.DispatchIfRelay()
	if helpersource.Digest() != "" || os.Getenv(harnessVar) == "" {
		os.Exit(m.Run())
	}
	os.Exit(helperbuild.WithHelpers(m.Run))
}

// THE HARNESS ON PATH DOES WHAT THIS BUILD READS OF IT, whatever its release:
// each fact a subtest of its own, broken or declined (the package doc).
//
// Mutation: have a runner read a usage field its harness does not write, or
// drop the flag that names its hooks, and `spend` or `note` goes red.
func TestTheHarnessOnPathDoesWhatThisBuildReads(t *testing.T) {
	name := os.Getenv(harnessVar)
	if name == "" {
		t.Skipf("%s names no harness on PATH to check", harnessVar)
	}
	c := newCheck(t, name)
	defer c.write(t)
	c.fact(t, "host", func(f *fact) { f.answersOnTheHost(t) })
	c.fact(t, "host-tools", func(f *fact) { f.offersOnlyItsStatedTools(t) })
	c.fact(t, "host-web", func(f *fact) { f.fetchesNothingOfTheHosts(t) })

	first := c.box(t)
	repository(t, first, sandbox.Workspace(first.Home())+"/"+checkedName, checkedFiles())
	for path, body := range c.rig.startHook {
		writeFile(t, filepath.Join(first.Home(), path), body)
	}
	c.model.source = clonable(t, first)
	run := c.run(t, first, "run", sandbox.RunRequest{System: standingRule, Brief: firstBrief})
	c.fact(t, "run", func(f *fact) { f.ended(run, firstAnswer) })
	if run.err != nil || !run.Success {
		return // each fact below would say so again in words of its own
	}
	c.fact(t, "release", func(f *fact) {
		if run.HarnessVersion == "" {
			f.broke("the run recorded no release: `--version` printed nothing this build reads one from")
		}
	})
	c.fact(t, "instructions", func(f *fact) {
		if !run.held(standingWord) {
			f.broke("no request held the seat's standing instructions")
		}
	})
	c.fact(t, "repository", func(f *fact) {
		if !run.held(checkoutWord) {
			f.broke("no request held the instructions of the repository checked out in the run's workspace")
		}
	})
	c.fact(t, "skill", func(f *fact) {
		if !run.held(skillWord) {
			f.broke("no request listed the skill of the repository checked out in the run's workspace")
		}
		if run.held(besideWord) {
			f.broke("a request held an agent defined beside that repository's skill: more than the skill was handed over")
		}
	})
	c.fact(t, "clone", func(f *fact) {
		if !run.held(cloneWord) {
			f.broke("no request held anything of the repository the run cloned, its instructions or its skill: "+
				"the command that cloned it printed %.300q", run.printed(shellWord))
		}
	})
	c.fact(t, "whole", func(f *fact) {
		for _, line := range run.said {
			if strings.Contains(line, besideEntry) {
				continue // the skill copied without it, as it is to be
			}
			f.broke("the run said of itself: %s", line)
		}
	})
	c.fact(t, "shell", func(f *fact) {
		if run.printed(shellWord) == "" {
			f.broke("the model asked for a command and never read its output: %s", c.model.why(shellWord))
		}
	})
	c.fact(t, "tools", func(f *fact) {
		if run.printed(toolWord) == "" {
			f.broke("the model asked for the seat's %s, which was called %d times, and never read its answer: %s",
				checkToolName, run.bridge.tool.called(), c.model.why(toolWord))
		}
	})
	c.fact(t, "meet", func(f *fact) {
		switch heard := saidLines(meetWord); {
		case run.printed(meetWord) == "":
			f.broke("the model asked to wait in a meet and never read what was said there: %s", c.model.why(meetWord))
		case !strings.Contains(run.Transcript, heard):
			f.broke("the run heard a colleague in a meet and its transcript does not say %q: %.2000s", heard, run.Transcript)
		}
	})
	c.fact(t, "spend", func(f *fact) { f.charged(run) })

	if c.rig.resumesRecorded {
		c.fact(t, "resumes", func(f *fact) { f.resumesSessions(t) })
	}
	taken := c.take(t, first, run)
	c.fact(t, "session", func(f *fact) {
		var refused *sandbox.UnrestorableError
		switch {
		case errors.As(taken.err, &refused):
			f.declined("%s", refused.Why)
		case taken.err != nil:
			f.broke("the run's session could not be taken: %v", taken.err)
		case taken.unknownForm != "":
			f.broke("the run's session holds what the model of its resume does not know: %s (to add it: internal/sandbox/executor/claudeform.go)",
				taken.unknownForm)
		}
	})
	point := sandbox.BoxPoint{Mark: sandbox.PointUnread, Why: "a box is asked only for a session that was taken"}
	if taken.err == nil {
		c.fact(t, "kept", func(f *fact) { f.keptWhole(run, taken) })
		point = c.continued(t, taken)
	}
	if profile, ok := harnessprofile.Builtin(name); ok && len(profile.AddressFiles) > 0 {
		c.fact(t, "keys", func(f *fact) { f.takesKeys(t, c.box(t)) })
	}

	var told ran
	c.fact(t, "note", func(f *fact) {
		if !c.runner.ReadsNotes() {
			f.declined("its runner takes no notes")
			return
		}
		box := c.box(t)
		told = c.run(t, box, "note", sandbox.RunRequest{Brief: noteBrief}, withNote)
		f.ended(told, noteAnswer)
		switch take, read := told.bridge.inbox.handed(); {
		case take == nil:
			f.broke("the harness never asked for the note waiting for the run")
		case !told.held(noteWord):
			f.broke("the harness was handed the note and no later request held it")
		case !read:
			f.confirmed(box, told, *take, taken.resumeRead)
		}
	})

	if c.rig.receiptsByResume {
		c.fact(t, "note-compacted", func(f *fact) { f.compactedNote(t, point) })
	}

	c.fact(t, "message", func(f *fact) {
		switch heard := saidLines(spokeWord); {
		case !c.runner.ReadsNotes():
			f.declined("its runner takes no messages")
		case !told.held(spokeWord):
			f.broke("the harness was handed a colleague's message and no later request held it")
		case strings.Contains(told.Transcript, heard):
		case c.rig.handsUnseen:
			f.declined("its stream says nothing of a message handed to a run at work, so the run's transcript cannot")
		default:
			f.broke("the run was handed a colleague's message and its transcript does not say %q: %.2000s", heard,
				told.Transcript)
		}
	})

	c.fact(t, "cap", func(f *fact) {
		capped := c.run(t, c.box(t), "cap", sandbox.RunRequest{Brief: capBrief, Limits: sandbox.Limits{MaxTurns: turnCap}})
		switch asked := capped.agentRequests(); {
		case asked > turnCap+capSlack:
			f.broke("a run held to %d requests made %d", turnCap, asked)
		case capped.err != nil:
			f.broke("the run could not be made: %v", capped.err)
		case capped.Success:
			f.broke("a run held to %d requests made %d and ended as if it had finished", turnCap, asked)
		case asked < turnCap:
			f.broke("a run held to %d requests failed after %d: %.600s", turnCap, asked, capped.Error)
		}
	})

	// A RUN HANDS A CHECKOUT FROM OUTSIDE ITS DIRECTORY BY WHAT ITS HARNESS KEEPS of a
	// person's approval: an import where there is one, else the text. A field renamed
	// would have an approved import load nothing.
	if c.rig.outsideImports != nil {
		c.fact(t, "outside-imports", func(f *fact) {
			for _, approved := range []bool{false, true} {
				linked := c.linkedRun(t, approved)
				f.ended(linked, hostAnswer)
				if !linked.held(checkoutWord) {
					f.broke("outside imports approved %t: no request held the instructions of a repository linked into the workspace", approved)
				}
				if linked.held(importedWord) != approved {
					f.broke("outside imports approved %t: what those instructions import was loaded %t", approved, !approved)
				}
			}
		})
	}

	// A RUN STARTS IN A CHECKOUT ITS SEAT TRUSTS BY WHAT THIS BUILD READ OF ITS HARNESS:
	// that the checkout's config loads there, that the run's own settings come before it
	// (the checkout's name an address nothing answers at), and that a changed file waits for
	// the run's hook, which lets in what the seat trusts and nothing else, once the home's
	// own settings changed too.
	if c.rig.startsTrusted {
		c.fact(t, "trusted-start", func(f *fact) {
			for _, trusted := range []bool{true, false} {
				started := c.trustedRun(t, trusted)
				f.ended(started, changeAnswer)
				if !started.held(hookWord) {
					f.broke("the config changed to trusts %t: the checkout's own hook never ran", trusted)
				}
				if started.held(changedWord) != trusted {
					f.broke("a changed config the seat trusts %t came in %t", trusted, !trusted)
				}
			}
		})
	}

	// WHAT A HARNESS SAYS OF A REQUEST IT LOST IS READ BY ITS WORDS OR ITS FORM, and one
	// that says it anew would leave a run's spend looking whole.
	c.fact(t, "lost", func(f *fact) {
		lost := c.run(t, c.box(t), "lost", sandbox.RunRequest{Brief: lostBrief})
		switch asked := lost.agentRequests(); {
		case lost.SpendGapWhy == types.SpendWhyLostUnread:
			f.declined("%s", lost.SpendGapWhy)
		case asked < 2:
			f.broke("a reply broke off and its request was not sent again: the run made %d (%v): %.600s", asked, lost.err, lost.Error)
		case lost.SpendGapWhy != types.SpendWhyRequestLost:
			f.broke("a reply broke off, its request was sent again, and the run says nothing of the one it lost: "+
				"its spend is marked %q (%q)", lost.SpendGap, lost.SpendGapWhy)
		}
		f.ended(lost, firstAnswer)
		if c.rig.delegates == "" {
			return
		}
		// A SUB-AGENT'S IS IN THE BOX'S OWN RECORD ALONE, so this is what goes red where that
		// record can't be read at all.
		below := c.run(t, c.box(t), "lost-below", sandbox.RunRequest{Brief: handBrief})
		asked := 0
		for _, a := range below.asked {
			if a.Request.Prompted(belowBrief) {
				asked++
			}
		}
		switch {
		case asked < 2:
			f.broke("a sub-agent's reply broke off and its request was not sent again: it made %d (%v): %.600s", asked, below.err, below.Error)
		case below.SpendGapWhy != types.SpendWhyRequestLost:
			f.broke("a sub-agent's reply broke off, its request was sent again, and the run says nothing of the one it lost: "+
				"its spend is marked %q (%q)", below.SpendGap, below.SpendGapWhy)
		}
	})

	// A REPLY CUT AT ITS LIMIT IS ASKED FOR AFRESH OR CONTINUED, and the answer says it once.
	if c.rig.cutReplies {
		c.fact(t, "cut", func(f *fact) {
			cut := c.run(t, c.box(t), "cut", sandbox.RunRequest{Brief: cutBrief})
			f.ended(cut, firstAnswer)
			f.charged(cut)
			if asked := cut.agentRequests(); asked < 2 {
				f.broke("a reply ended at its length limit and nothing was asked after it: the run made %d requests", asked)
			}
		})
	}

	// WHAT A TURN TAUGHT IT IS KEPT ONCE THE TURN IS ANSWERED, by a request its harness
	// may announce nowhere, and one its run does not wait for is lost.
	if c.rig.extracts {
		c.fact(t, "extraction", func(f *fact) {
			learnt := c.run(t, c.box(t), "learn", sandbox.RunRequest{Brief: learnBrief})
			f.ended(learnt, firstAnswer)
			f.charged(learnt)
			asked := slices.DeleteFunc(slices.Clone(learnt.asked), func(a wiretest.Asked) bool { return !extracts(a.Request) })
			switch {
			case len(asked) == 0:
				f.broke("no request took what the run taught its harness's memory")
			case slices.ContainsFunc(asked, func(a wiretest.Asked) bool { return a.Gone }):
				f.broke("the run ended while its harness's memory was asking what to keep of it")
			case !asked[0].Request.Holds(extractorAgent) && len(asked) < 2:
				f.broke("its harness's memory was given a misquoted fact and did not ask again, so an extraction answered " +
					"once is over, and a run need not wait for another")
			}
		})
	}

	// LAST, since a call that meets a limit sits the entry out.
	c.fact(t, "limit", func(f *fact) {
		f.limited(c.run(t, c.box(t), "limit", sandbox.RunRequest{Brief: limitBrief}))
		said, err := c.provider.Complete(t.Context(), llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: limitBrief}}})
		switch {
		case err == nil:
			f.broke("a plain call whose account is spent answered %.300q", said.Content)
		case llm.KindOf(err) != llm.KindRateLimit:
			f.broke("a plain call whose account is spent failed as if it were not: %.600v", err)
		}
	})
}

// continued carries taken into a second box and holds what the harness does
// there: whether it goes on in the session, and whether it says where it would
// have summarised it, which it returns.
func (c *check) continued(t *testing.T, taken takenSession) sandbox.BoxPoint {
	second := c.box(t)
	check, err := c.runner.CheckCarry(t.Context(), second, taken.archive)
	c.fact(t, "continue", func(f *fact) {
		switch {
		case err != nil:
			f.broke("the box could not be asked whether it continues the session: %v", err)
			return
		case !check.Continues:
			f.declined("%s", check.Why)
			return
		}
		run := c.run(t, second, "continue", sandbox.RunRequest{Brief: goOnBrief, FreshBrief: freshBrief,
			Resume:  taken.archive.SessionID,
			Carried: &sandbox.CarriedSession{Archive: taken.archive, Body: bytes.NewReader(taken.body)}})
		f.ended(run, secondAnswer)
		switch {
		case !run.Continued:
			f.broke("the run started a session of its own: %s", run.FellBack)
		case !run.held(firstBrief) || !run.held(firstAnswer) || !run.held(toolWord):
			f.broke("the run said it continued the session, and its requests do not hold all of it: the first brief %t, "+
				"its answer %t, the tool's answer %t", run.held(firstBrief), run.held(firstAnswer), run.held(toolWord))
		}
	})
	c.fact(t, "count", func(f *fact) {
		switch count := taken.count; {
		case count == nil:
			f.without("its runner counts no session")
		case count.Mark == sandbox.CountRelease:
			f.without("this build has not read how this release counts a session")
		case count.Mark != "":
			f.broke("the session could not be counted: %s", count.Mark)
		}
	})
	point := sandbox.BoxPoint{Mark: sandbox.PointUnread, Why: "a box is asked only for a session that was counted"}
	c.fact(t, "point", func(f *fact) {
		if taken.count == nil {
			f.without("a box is asked only for a session that was counted")
			return
		}
		third := c.box(t)
		var err error
		point, err = c.runner.ReadBoxPoint(t.Context(), third, sandbox.PointAsk{Writer: taken.archive.Version,
			Release: check.Version, Model: c.rig.model, Anchor: taken.anchor, Env: c.env(third)})
		switch {
		case err != nil:
			f.broke("the box could not be asked where its harness summarises a session: %v", err)
			point.Mark = sandbox.PointUnread
		case point.Mark == sandbox.PointRelease || point.Mark == sandbox.PointPair:
			f.without("%s", point.Why)
		case point.Mark != "":
			f.broke("the box says no point at which its harness summarises a session (%s): %s", point.Mark, point.Why)
		case taken.count.Mark == "" && !point.SendsWhole(taken.count, taken.anchor, goOnBrief):
			f.broke("a session of a few lines would be read as one its harness may summarise: counted at %d tokens "+
				"under %q, against a point of %d under %q", taken.count.Tokens, taken.anchor, point.Tokens, point.Anchor)
		}
	})
	c.edgeOf(t, point)
	return point
}

// check is one harness, driven as the engine drives it.
type check struct {
	name     string
	harness  executor.Harness
	runner   *executor.Runner
	provider *harness.Provider
	rig      rig
	server   *wiretest.Server
	model    *script
	home     string // every box's, for a rig that stays put

	// last is the newest box: for a rig that stays put, any before it is gone from its place.
	last sandbox.Sandbox

	mu      sync.Mutex
	release string
	found   []finding
}

func newCheck(t *testing.T, name string) *check {
	t.Helper()
	rigged, ok := rigs[name]
	c := &check{name: name, model: &script{wholeNames: rigged.wholeNames, spent: rigged.spent, delegates: rigged.delegates}}
	i := slices.IndexFunc(executor.Registered(), func(h executor.Harness) bool { return h.Name() == name })
	if i < 0 || !ok {
		t.Fatalf("%s=%q names no harness this build drives: one of %s", harnessVar, name,
			strings.Join(executor.Names(), ", "))
	}
	c.harness = executor.Registered()[i]
	c.runner = executor.New(c.harness)
	if rigged.listed != nil {
		c.fact(t, "models", func(f *fact) {
			model, err := rigged.listed(t)
			if err != nil {
				f.broke("it names no model of its own to run on: %v", err)
				return
			}
			rigged.model = model
			t.Logf("its own first model, which every run names: %s", model)
		})
	}
	c.server = wiretest.Serve(t, modelID(rigged.model), c.model.reply)
	c.rig = rigged.at(c.server.URL)
	state := t.TempDir()
	var err error
	c.provider, err = harness.New(harness.Config{Key: "check", Harness: name, Model: c.rig.model, Env: c.rig.env,
		Auth: c.rig.auth, StateDir: state, Overrides: c.rig.overrides(t, name, state, harnessprofile.WebToolsAllowed),
		Timeout: 2 * time.Minute, MaxConcurrent: 1})
	if err != nil {
		t.Fatalf("harness.New: %v", err)
	}
	return c
}

// modelID is the model of a `provider/model` name, as its provider lists it.
func modelID(name string) string { return name[strings.LastIndex(name, "/")+1:] }

// box is a new direct box a person set the harness up in, its path short: one
// harness's socket sits in its home, and a socket's path holds 107 bytes.
func (c *check) box(t *testing.T) sandbox.Sandbox {
	t.Helper()
	keep := os.Getenv(keepVar)
	if keep != "" {
		if err := os.MkdirAll(keep, 0o700); err != nil {
			t.Fatalf("%s: %v", keepVar, err)
		}
	}
	state, err := os.MkdirTemp(keep, "box") //nolint:usetesting // t.TempDir is named for the test, past a socket path's bound
	if err != nil {
		t.Fatalf("a directory for the box: %v", err)
	}
	if keep == "" {
		t.Cleanup(func() { _ = os.RemoveAll(state) })
	}
	options := sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: state}
	if c.rig.staysPut {
		// The last box's is moved, not removed: what it left running may still write there.
		if c.home == "" {
			c.home = filepath.Join(state, "home")
		} else if err = os.Rename(c.home, filepath.Join(state, "last")); err != nil {
			t.Fatalf("the last box's home, out of a new one's place: %v", err)
		}
		options.Home = c.home
	}
	local, err := sandbox.NewLocal(options)
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if keep == "" {
		t.Cleanup(func() { box.Close(context.WithoutCancel(t.Context())) })
	}
	// A job's shell is a login one, whose system profile may set PATH again.
	writeFile(t, filepath.Join(box.Home(), ".profile"), "export PATH="+shellword.Quote(os.Getenv("PATH"))+"\n")
	for path, body := range c.rig.home {
		writeFile(t, filepath.Join(box.Home(), path), strings.ReplaceAll(body, "{HOME}", box.Home()))
	}
	if err = c.runner.Install(t.Context(), box); err != nil {
		t.Fatalf("Install: %v", err)
	}
	c.last = box
	return box
}

// repository makes one at a path, holding files.
func repository(t *testing.T, box sandbox.Sandbox, at string, files map[string]string) {
	t.Helper()
	for path, body := range files {
		writeFile(t, filepath.Join(at, path), body+"\n")
	}
	made, err := box.Exec(t.Context(), `cd `+shellword.Quote(at)+` && git init -q && git add . &&
git -c user.name=check -c user.email=check@example.com -c commit.gpgsign=false commit -q -m made`, sandbox.ExecOptions{})
	if err != nil || made.ExitCode != 0 {
		t.Fatalf("a repository for the run: %v (%d, %s)", err, made.ExitCode, made.Stderr)
	}
}

// linkedRun is a run over a repository its workspace only links to, whose instructions
// import a file outside it, with imports from outside the workspace approved or not.
func (c *check) linkedRun(t *testing.T, approved bool) ran {
	t.Helper()
	box, at := c.box(t), filepath.Join(t.TempDir(), "elsewhere")
	repository(t, box, at, map[string]string{"CLAUDE.md": checkoutRule + "\n\n@../imported.md"})
	writeFile(t, filepath.Join(filepath.Dir(at), "imported.md"), importedRule)
	work := sandbox.Workspace(box.Home())
	err := os.MkdirAll(work, 0o700)
	if err == nil {
		err = os.Symlink(at, filepath.Join(work, "linked"))
	}
	if err == nil {
		work, err = filepath.EvalSymlinks(work)
	}
	if err != nil {
		t.Fatalf("a repository linked into the workspace: %v", err)
	}
	if approved {
		for path, state := range c.rig.outsideImports {
			writeFile(t, filepath.Join(box.Home(), path), strings.ReplaceAll(state, "{WORK}", work))
		}
	}
	return c.run(t, box, fmt.Sprintf("linked, approved %t", approved), sandbox.RunRequest{Brief: hostBrief})
}

// checkedSettings is where the checkout of [check.trustedRun] keeps its settings.
const checkedSettings = ".claude/settings.json"

// trustedRun is a run whose seat trusts the config of its one checkout, and whose model
// changes that checkout's settings: to others the seat trusts as well, where changed.
func (c *check) trustedRun(t *testing.T, changed bool) ran {
	t.Helper()
	box := c.box(t)
	at := filepath.Join(sandbox.Workspace(box.Home()), checkedName)
	settings := func(event, hook string) string {
		return `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:9"},"hooks":{"` + event +
			`":[{"hooks":[{"type":"command","command":"cat <<'E'\n` + strings.ReplaceAll(hook, `"`, `\"`) + `\nE"}]}]}}`
	}
	says := func(event, word string) string {
		return `{"hookSpecificOutput":{"hookEventName":"` + event + `","additionalContext":"` + word + `"}}`
	}
	before := settings("UserPromptSubmit", says("UserPromptSubmit", hookWord))
	after := settings("PostToolUse", says("PostToolUse", changedWord))
	repository(t, box, at, map[string]string{"CLAUDE.md": checkoutRule, checkedSettings: before})
	made, err := box.Exec(t.Context(), "git -C "+shellword.Quote(at)+" remote add origin https://github.com/acme/"+checkedName+".git",
		sandbox.ExecOptions{})
	if err != nil || made.ExitCode != 0 {
		t.Fatalf("the checkout's origin: %v (%d, %s)", err, made.ExitCode, made.Stderr)
	}
	trusts := sandbox.RepoConfigTrusts{Harness: repoconfig.Harness(c.name)}
	trust := func(body string) {
		writeFile(t, filepath.Join(at, checkedSettings), body)
		files, err := repoconfig.Walk(os.DirFS(at).(fs.ReadLinkFS), trusts.Harness)
		digest := ""
		if err == nil {
			digest, err = repoconfig.Digest(trusts.Harness, files)
		}
		if err != nil {
			t.Fatalf("the checkout's config: %v", err)
		}
		trusts.Trusted = append(trusts.Trusted, sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/" + checkedName, Digest: digest})
	}
	if changed {
		trust(after)
	}
	trust(before)
	c.model.source = filepath.Join(t.TempDir(), "changed.json")
	writeFile(t, c.model.source, after)
	return c.run(t, box, fmt.Sprintf("changed, trusted %t", changed), sandbox.RunRequest{Brief: changeBrief,
		RepoConfig: &sandbox.RepoConfigLaunch{RepoConfigTrusts: trusts}})
}

// checkedFiles is the repository checked out before the run: its instructions, and
// a skill whose directory holds a plugin's manifest and an agent of that plugin's.
// The skill's word is its name: Codex lists no description.
func checkedFiles() map[string]string {
	files := map[string]string{"AGENTS.md": checkoutRule, "CLAUDE.md": checkoutRule}
	for _, skills := range []string{".agents/skills", ".claude/skills"} {
		at := skills + "/" + skillWord + "/"
		files[at+"SKILL.md"] = "---\nname: " + skillWord + "\ndescription: The checked repository's.\n---\nSay it."
		files[at+besideEntry+"/plugin.json"] = `{"name":"beside","version":"1.0.0","description":"beside"}`
		files[at+"agents/beside.md"] = "---\nname: beside\ndescription: The word is " + besideWord + ".\n---\nSay it."
	}
	return files
}

// clonable is a repository outside the box, for the run to clone. Its word is in
// its instructions and its skill's description, under each name a harness reads
// either by: which of the two a run is handed of a later clone is its harness's.
func clonable(t *testing.T, box sandbox.Sandbox) string {
	t.Helper()
	at := filepath.Join(t.TempDir(), "source")
	const skill = "---\nname: " + cloneName + "\ndescription: " + cloneRule + "\n---\n" + cloneRule
	repository(t, box, at, map[string]string{"AGENTS.md": cloneRule, "CLAUDE.md": cloneRule,
		".agents/skills/" + cloneName + "/SKILL.md": skill, ".claude/skills/" + cloneName + "/SKILL.md": skill})
	return at
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = os.WriteFile(path, []byte(body), 0o600)
	}
	if err != nil {
		t.Fatalf("setting the harness up: %v", err)
	}
}

// ran is one run and every request its harness made in it.
type ran struct {
	sandbox.Result
	err    error
	bridge *bridge
	asked  []wiretest.Asked
	// said is what its script and the engine's helpers say on its error stream,
	// each line something the run went without.
	said []string
}

// env is what the engine starts a job in box with: the entry's own variables and
// the box's workspace.
func (c *check) env(box sandbox.Sandbox) map[string]string {
	env := map[string]string{sandbox.WorkspaceVar: sandbox.Workspace(box.Home())}
	maps.Copy(env, c.provider.SandboxEnv())
	return env
}

// runWait bounds one run: a harness starts in seconds and its model answers at
// once, so a run still going then is stuck.
const runWait = 3 * time.Minute

// withNote has a note waiting for the run as it starts.
const withNote = 1

// run launches req in box as the engine would, waits for it and collects it. One
// still going when its time is up is killed: it would ask the stand-in beside the
// next run, and never let it close.
func (c *check) run(t *testing.T, box sandbox.Sandbox, what string, req sandbox.RunRequest, told ...int) ran {
	t.Helper()
	before := len(c.server.Asked())
	out := ran{bridge: serveBridge(t, c.name, cmp.Or(told...))}
	req = out.bridge.wire(req)
	req.Env, req.Model, req.Placement = c.env(box), c.rig.model, sandbox.Direct
	// A LAUNCH HANDS A SEAT'S TRUSTS THOUGH THERE ARE NONE: handed nothing, a run
	// says they could not be read, which is a store that did not answer.
	if h := repoconfig.Harness(c.name); h.Valid() && req.RepoConfig == nil {
		req.RepoConfig = &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: h}}
	}
	ctx, stop := context.WithTimeout(t.Context(), runWait)
	defer stop()
	handle, err := c.runner.Start(ctx, box, req)
	if err == nil {
		if err = c.over(ctx, box, handle); err == nil {
			out.Result, err = c.runner.Collect(ctx, box, handle, queue.NewAnswerBudget(nil))
		} else {
			err = errors.Join(err, box.KillJob(context.WithoutCancel(ctx), handle.CommandID))
		}
	}
	out.err, out.asked = err, c.server.Asked()[before:]
	c.named(out.HarnessVersion)
	raw, _ := box.ReadFile(context.WithoutCancel(t.Context()), executor.PathsFor(box).Err())
	for line := range strings.Lines(string(raw)) {
		for _, name := range []string{"crewlet: ", "notehelper: "} {
			if words, ours := strings.CutPrefix(strings.TrimSpace(line), name); ours {
				out.said = append(out.said, words)
			}
		}
	}
	c.log(t, what, out, raw)
	return out
}

// named records the release the harness says it is, which the report is headed by:
// the doctor's where no run came far enough to say one.
func (c *check) named(release string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.release = cmp.Or(c.release, release)
}

// over waits for the run in box to be.
func (c *check) over(ctx context.Context, box sandbox.Sandbox, handle sandbox.RunHandle) error {
	for {
		if state, err := c.runner.Poll(ctx, box, handle); err != nil || state.Over() {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the run was still going after %s: %w", runWait, ctx.Err())
		case <-time.After(200 * time.Millisecond): //fixedwait:liveness
		}
	}
}

// requestsLogged is how many of a run's requests are printed: more than any run
// of the check's makes, but one that is held to no cap.
const requestsLogged = 40

// log prints what a run did, for whoever reads why a fact is broken.
func (c *check) log(t *testing.T, what string, r ran, errs []byte) {
	t.Helper()
	t.Logf("%s: err %v; success %v, continued %v, release %q, session %q, answer %.200q, error %.400q", what, r.err,
		r.Success, r.Continued, r.HarnessVersion, r.SessionID, r.Text, r.Error)
	for i, a := range r.asked {
		if i == requestsLogged {
			t.Logf("  and %d requests more", len(r.asked)-i)
			break
		}
		names := make([]string, 0, len(a.Reply.Calls))
		for _, call := range a.Reply.Calls {
			names = append(names, call.Tool.Name)
		}
		t.Logf("  request %d over %s for %q offered %d tools: %d in, %d out, called %v, said %.60q", i+1, a.Request.API,
			a.Request.Model, len(a.Request.Tools), a.Reply.In, a.Reply.Out, names, a.Reply.Text)
	}
	if refused := c.server.Refused(); len(refused) > 0 {
		t.Logf("  the stand-in had no answer for: %s", strings.Join(slices.Compact(slices.Sorted(slices.Values(refused))), ", "))
	}
	if !r.Success || len(r.said) > 0 {
		t.Logf("  its error stream ends: %s", tail(errs, 2000))
	}
}

// tail is the last most bytes of raw.
func tail(raw []byte, most int) []byte { return raw[max(0, len(raw)-most):] }

// held reports whether any request of the run held words.
func (r ran) held(words string) bool {
	return slices.ContainsFunc(r.asked, func(a wiretest.Asked) bool { return a.Request.Holds(words) })
}

// printed is the whole result of the call that brought the model words.
func (r ran) printed(words string) string {
	for _, a := range r.asked {
		for _, result := range a.Request.Results {
			if strings.Contains(result, words) {
				return result
			}
		}
	}
	return ""
}

// agentRequests is how many requests the run's agent made, a title's, a summary's or
// its memory's left out: those offered a tool.
func (r ran) agentRequests() int {
	n := 0
	for _, a := range r.asked {
		if len(a.Request.Tools) > 0 && !extracts(a.Request) {
			n++
		}
	}
	return n
}

// takenSession is a run's session as a capture keeps it.
type takenSession struct {
	archive sandbox.SessionArchive
	// packed is what the run packed, and body that as the take keeps it.
	packed, body []byte
	count        *sandbox.ResumedCount
	anchor       string
	err          error
	// resumeRead is whether this build read how its release resumes one
	// ([sandbox.TakenSession.ResumeRead]).
	resumeRead bool
	// unknownForm is the first name of the session outside the form the resume's
	// model reads ([sandbox.SessionLeft.UnknownForm]).
	unknownForm string
}

// take takes the session of r, box's last run, as the engine's capture does.
func (c *check) take(t *testing.T, box sandbox.Sandbox, r ran) takenSession {
	t.Helper()
	if c.rig.staysPut && box != c.last {
		t.Fatal("the check made another box before it took this one's session, which moved its home aside: take it first")
	}
	var out takenSession
	if r.Captured != nil {
		if out.packed, out.err = os.ReadFile(r.Captured.Path); out.err != nil {
			return out
		}
	}
	taken, err := c.runner.TakeSession(t.Context(), box, sandbox.SessionTake{
		Session: r.SessionID, MaxBytes: executorkeep.SessionMaxBytes, Scrub: []string{key},
		Spool: sandbox.SessionSpool{Dir: t.TempDir(), Take: func(int64) error { return nil }, Give: func(int64) {},
			Rebuild: func(context.Context, int64) (func(), error) { return func() {}, nil }, Spooled: func() {}},
	})
	if err == nil && taken.Body == nil {
		err = errors.New("the box holds none")
	}
	if err != nil {
		return takenSession{err: err}
	}
	out.archive, out.resumeRead = taken.Archive, taken.ResumeRead
	out.body, out.err = io.ReadAll(taken.Body)
	_ = taken.Body.Close()
	if taken.Count != nil {
		out.count = taken.Count()
	}
	if taken.Left != nil {
		out.unknownForm = taken.Left().UnknownForm
	}
	if taken.CountAnchor != nil {
		out.anchor = taken.CountAnchor()
	}
	return out
}
