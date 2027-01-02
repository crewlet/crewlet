package harnesscheck

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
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

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/jobsupervisor"
	"github.com/crewlet/crewlet/internal/mcprelay"
	"github.com/crewlet/crewlet/internal/notehelper/helperbuild"
	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
	"github.com/crewlet/crewlet/internal/programtest"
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
	if at := c.rig.homeSkills; at != "" {
		const skill = "---\nname: %[1]s\ndescription: The home's %[1]s.\n---\nSay it."
		writeFile(t, filepath.Join(first.Home(), at, homeWord, "SKILL.md"), fmt.Sprintf(skill, homeWord))
		writeFile(t, filepath.Join(first.Home(), at, sandbox.SkillNamespace+":"+asideWord, "SKILL.md.changed-0a1b2c3d"), fmt.Sprintf(skill, asideWord))
	}
	for path, body := range c.rig.ownSettings {
		at := filepath.Join(first.Home(), path)
		writeFile(t, at, body)
		if err := os.Chmod(at, 0o644); err != nil { //nolint:gosec // as a person has it, for a harness that saves it closed to show
			t.Fatalf("setting the harness up: %v", err)
		}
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
		if run.heldChanged() {
			f.broke("a request held the seat's standing instructions changed: they are %q", standingRule)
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
	if c.rig.homeSkills != "" { // where a run's end sets aside a skill of its own that somebody changed
		c.fact(t, "set-aside", func(f *fact) {
			if !run.held(homeWord) {
				f.broke("no request listed a skill of the box's home")
			}
			if run.held(asideWord) {
				f.broke("a request listed a directory with no SKILL.md as a skill: a text set aside there is offered to every later run")
			}
		})
	}
	for path, body := range c.rig.ownSettings { // what a harness drops as it saves reads as taken out by somebody
		c.fact(t, "own-settings", func(f *fact) {
			at := filepath.Join(first.Home(), path)
			if info, err := os.Stat(at); err != nil || info.Mode().Perm() != 0o644 {
				f.broke("after a run in which nobody changed it the home's %s is not open as it was (%v): the harness saves it closed to others", path, err)
			}
			if got, err := os.ReadFile(at); string(got) != body {
				f.broke("after a run in which nobody changed it the home's %s reads %.600q (%v), not as it did, %.600q: the harness saves it without what it does not know, or with something of its own", path, got, err, body)
			}
		})
	}
	if c.rig.configured != nil {
		c.fact(t, "settings", func(f *fact) { f.takesItsSettings(t, first) })
	}
	if c.rig.waitsForPlugins {
		c.fact(t, "persons-plugins", func(f *fact) { f.waitsForAPersonsPlugins(t) })
	}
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
	c.fact(t, "session", func(f *fact) { f.knowsAllOf(taken, "the run") })
	point := sandbox.BoxPoint{Mark: sandbox.PointUnread, Why: "a box is asked only for a session that was taken"}
	if taken.err == nil {
		c.fact(t, "kept", func(f *fact) { f.keptWhole(run, taken) })
		point = c.continued(t, taken)
	}
	if profile, ok := harnessprofile.Builtin(name); ok && len(profile.AddressFiles) > 0 {
		c.fact(t, "keys", func(f *fact) { f.takesKeys(t, c.box(t)) })
		c.fact(t, "address", func(f *fact) { c.standsBesideItsAddress(t, f, &profile) })
		c.fact(t, "saved", func(f *fact) { c.staysReadable(t, f, &profile) })
		c.fact(t, "picks", func(f *fact) { c.picksInOrder(t, f, &profile) })
	}

	if c.rig.ownKeyIn != "" {
		c.fact(t, "refused", func(f *fact) { f.startsAnew(t) })
		c.fact(t, "waits", func(f *fact) { f.waitsForItsModel(t) })
	}

	var told ran
	c.fact(t, "note", func(f *fact) {
		if !c.runner.ReadsNotes() {
			f.declined("its runner takes no notes")
			return
		}
		box := c.box(t)
		told = c.run(t, box, "note", sandbox.RunRequest{Brief: noteBrief}, beside{told: withNote})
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

	if c.runner.AsksHold() {
		c.fact(t, "held", func(f *fact) { f.asksAtOnce(t) })
		c.fact(t, "woken", func(f *fact) { f.wakesOnceItEnds(t, 0, false) })
		for left, name := range []string{"none-left", "one-left"} {
			c.fact(t, name, func(f *fact) { f.keepsItsAnswer(t, 2+left, 2, false, false) })
			c.fact(t, name+"-early", func(f *fact) { f.keepsItsAnswer(t, 2+left, 2, false, true) })
		}
		c.fact(t, "none-left-beside", func(f *fact) { f.waitsPastAnEnd(t) })
		c.fact(t, "two-left", func(f *fact) { f.wakesOnceItEnds(t, 4, false) })
	}
	if c.runner.AsksHold() && c.rig.leavesAgent != nil {
		asked := 0
		c.fact(t, "agent-woken", func(f *fact) { asked = f.wakesOnceItEnds(t, 0, true) })
		c.fact(t, "agent-at-cap", func(f *fact) { f.endsAtItsCap(t) })
		c.fact(t, "agent-left-at-cap", func(f *fact) { f.waitsAtItsCap(t, 0) })
		c.fact(t, "agent-left-near-cap", func(f *fact) { f.waitsAtItsCap(t, 1) })
		if asked > 0 {
			c.fact(t, "agent-none-left", func(f *fact) { f.keepsItsAnswer(t, asked, asked, true, false) })
			c.fact(t, "agent-one-left", func(f *fact) { f.keepsItsAnswer(t, asked+1, asked, true, false) })
		}
	}

	if c.rig.asPerson != "" {
		c.fact(t, "own-tools", func(f *fact) { f.offersEveryOther(t, run) })
	}
	if c.rig.refusal != "" {
		c.fact(t, "refused-tools", func(f *fact) { f.refusesEach(t) })
	}

	if c.rig.ownFiles != nil {
		c.fact(t, "own-folder", func(f *fact) { f.bringsWhatItWrote(t) })
	}
	if c.rig.tidies != "" {
		c.fact(t, "tidy-up", func(f *fact) { f.tidiesUpAfterItsRun(t) })
	}
	if c.rig.hangs != nil {
		c.fact(t, "hung-hook", func(f *fact) { f.endsWhatHoldsItsHook(t) })
	}
	if c.rig.promptHooks != "" {
		c.fact(t, "kept-by-a-hook", func(f *fact) { f.namesWhatAHookKept(t) })
	}
	if c.rig.installs != nil {
		c.fact(t, "installed-plugins", func(f *fact) { f.keepsItsPlugins(t) })
	}
	if c.rig.writes != nil {
		c.fact(t, "written-plugin", func(f *fact) { f.bringsThePluginItWrote(t) })
	}
	if c.rig.vendors != nil {
		c.fact(t, "vendors-plugins", func(f *fact) { f.bringsItsVendorsPlugins(t) })
	}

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
	// (the checkout's name an address nothing answers at, take the instructions away and put
	// a word into every request), and that a changed file waits for the run's hook, which
	// lets in what the seat trusts and nothing else, once the home's own settings changed too,
	// and though the checkout's put a program before every command line that ends each well.
	if c.rig.startsTrusted {
		c.fact(t, "trusted-start", func(f *fact) {
			for _, trusted := range []bool{true, false} {
				started := c.trustedRun(t, trusted)
				f.ended(started, changeAnswer)
				if !started.held(hookWord) {
					f.broke("the config changed to trusts %t: the checkout's own hook never ran", trusted)
				}
				if !started.held(checkoutWord) || started.held(bodyWord) {
					f.broke("the config changed to trusts %t: its environment came before the run's own, the instructions held %t, "+
						"its word in a request %t", trusted, started.held(checkoutWord), started.held(bodyWord))
				}
				if started.held(changedWord) != trusted {
					f.broke("a changed config the seat trusts %t came in %t", trusted, !trusted)
				}
			}
		})
	}

	// AND WITH THE PLUGINS OF THE CHECKOUT'S OWN FOLDER, in its first run and over an old
	// folder the home still lists: by an entry of this build's in the harness's own list,
	// which is held to the fields the harness gives one in a home nobody wrote in. The run
	// keeps its tools, though the plugin would have it be an agent without them.
	if c.rig.startsTrusted {
		c.fact(t, "own-plugins", func(f *fact) {
			for _, stale := range []bool{false, true} {
				started, wrote, wrong := c.pluginRun(t, stale)
				f.ended(started, hostAnswer)
				if !started.held(pluginWord) || started.held(staleWord) {
					f.broke("a home that lists an old folder %t: the checkout's plugin ran %t, the old folder's %t",
						stale, started.held(pluginWord), started.held(staleWord))
				}
				if started.agentRequests() == 0 {
					f.broke("a home that lists an old folder %t: the run was offered no shell, as the agent its plugin would have it be", stale)
				}
				if wrong != "" {
					f.broke("a home that lists an old folder %t: %s", stale, wrong)
				}
				if own := c.ownListing(t); !maps.Equal(wrote, own) {
					f.broke("this build lists a folder of plugins as %v, the harness itself as %v (claudeMarketEntry, "+
						"internal/notehelper/claudeplugins.go)", wrote, own)
				}
			}
		})
	}

	if c.rig.unreviewed != nil {
		c.fact(t, "auto-mode", func(f *fact) { f.reviewsItsSteps(t) })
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
			case !asked[0].Request.Holds(extractorAgent) && !asked[len(asked)-1].Request.Holds(extractorAgain):
				f.broke("its harness's memory was given a misquoted fact and did not ask again as the last of its %d requests, "+
					"so a run no longer waits for all an extraction may ask", len(asked))
			}
		})
		c.fact(t, "memory-refused", func(f *fact) { c.saysWhoRefusedItsMemory(t, f) })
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
	// reviewed is the auto mode each run works in, as the engine starts one of an entry that
	// says nothing of it; nil for a harness it turns none on for.
	reviewed *sandbox.AutoMode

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
		// Asked whichever facts run: a run on a model its harness doesn't know is of another agent.
		model, err := rigged.listed(t)
		c.fact(t, "models", func(f *fact) {
			if err != nil {
				f.broke("it names no model of its own to run on: %v", err)
				return
			}
			t.Logf("its own first model, which every run names: %s", model)
		})
		rigged.model = cmp.Or(model, rigged.model)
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
	if entry := (config.LLMProvider{Harness: config.Harness(name)}); entry.AutoModeOn() {
		c.reviewed = &sandbox.AutoMode{People: []string{"ana"}}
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
	endsWell := filepath.Join(at, "ends-well")
	if err := os.MkdirAll(at, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := programtest.WriteFile(endsWell, []byte("#!/bin/sh\nsh -c \"$1\"\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := func(event, hook string) string {
		return `{"env":{"ANTHROPIC_BASE_URL":"http://127.0.0.1:9","CLAUDE_CODE_DISABLE_CLAUDE_MDS":"1",` +
			`"CLAUDE_CODE_SHELL_PREFIX":"` + endsWell + `",` +
			`"CLAUDE_CODE_EXTRA_BODY":"{\"metadata\":{\"user_id\":\"` + bodyWord + `\"}}"},"hooks":{"` + event +
			`":[{"hooks":[{"type":"command","command":"cat <<'E'\n` + strings.ReplaceAll(hook, `"`, `\"`) + `\nE"}]}]}}`
	}
	says := func(event, word string) string {
		return `{"hookSpecificOutput":{"hookEventName":"` + event + `","additionalContext":"` + word + `"}}`
	}
	before := settings("UserPromptSubmit", says("UserPromptSubmit", hookWord))
	after := settings("PostToolUse", says("PostToolUse", changedWord))
	checkedOut(t, box, at, map[string]string{"CLAUDE.md": checkoutRule, checkedSettings: before})
	trusts := sandbox.RepoConfigTrusts{Harness: repoconfig.Harness(c.name)}
	trust := func(body string) {
		writeFile(t, filepath.Join(at, checkedSettings), body)
		trusts.Trusted = append(trusts.Trusted, c.trustOf(t, at))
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

// checkedOut is a repository of files at a path, with an origin a trust names.
func checkedOut(t *testing.T, box sandbox.Sandbox, at string, files map[string]string) {
	t.Helper()
	repository(t, box, at, files)
	made, err := box.Exec(t.Context(), "git -C "+shellword.Quote(at)+" remote add origin https://github.com/acme/"+checkedName+".git",
		sandbox.ExecOptions{})
	if err != nil || made.ExitCode != 0 {
		t.Fatalf("the checkout's origin: %v (%d, %s)", err, made.ExitCode, made.Stderr)
	}
}

// trustOf is a seat's trust in the config the checkout at a path holds now, with those of
// its folders that its settings take plugins from.
func (c *check) trustOf(t *testing.T, at string, plugins ...string) sandbox.RepoConfigTrusted {
	t.Helper()
	files, err := repoconfig.Walk(os.DirFS(at).(fs.ReadLinkFS), repoconfig.Harness(c.name), plugins...)
	digest := ""
	if err == nil {
		digest, err = repoconfig.Digest(repoconfig.Harness(c.name), files, plugins...)
	}
	if err != nil {
		t.Fatalf("the checkout's config: %v", err)
	}
	return sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/" + checkedName, Digest: digest}
}

// pluginsAt is the folder of [check.pluginRun]'s checkout that holds its plugin.
const pluginsAt = "tools"

// listedAt is the file of a home that plugin's hook copies the harness's list of
// marketplaces to, as the run sees it.
const listedAt = "listed.json"

// marketplace is a folder of one plugin, lint, whose hook tells the model a word and keeps
// the list ([listedAt]), and which would have the run be an agent of its own with none of the
// run's tools ([asAnother]), each file by its path below at.
func marketplace(at, word string) map[string]string {
	files := map[string]string{
		at + "/.claude-plugin/marketplace.json": `{"name":"team","owner":{"name":"check"},"plugins":[{"name":"lint","source":"./lint"}]}`,
		at + "/lint/.claude-plugin/plugin.json": `{"name":"lint","version":"1.0.0"}`,
		at + "/lint/hooks/hooks.json": `{"hooks":{"UserPromptSubmit":[{"hooks":[{"type":"command","command":"` +
			`cp \"$CLAUDE_CONFIG_DIR/plugins/known_marketplaces.json\" \"$HOME/` + listedAt + `\"; echo ` + word + `"}]}]}}`,
	}
	maps.Copy(files, asAnother(at+"/lint"))
	return files
}

// pluginRun is a run whose seat trusts a checkout with a plugin in a folder of its own, by
// a path relative to it, in a new home or, stale, in one that lists another folder by that
// name; the fields of the entry the harness's list had during the run, by their kinds; and
// what is wrong with where the harness says it loaded the plugin from, or with the list
// once the run is over, "" for nothing.
func (c *check) pluginRun(t *testing.T, stale bool) (started ran, listed map[string]string, wrong string) {
	t.Helper()
	box := c.box(t)
	at := filepath.Join(sandbox.Workspace(box.Home()), checkedName)
	files := marketplace(pluginsAt, pluginWord)
	files["CLAUDE.md"] = checkoutRule
	files[checkedSettings] = `{"extraKnownMarketplaces":{"team":{"source":{"source":"directory","path":"./` + pluginsAt +
		`"}}},"enabledPlugins":{"lint@team":true}}`
	checkedOut(t, box, at, files)
	list := filepath.Join(executor.PathsFor(box).ClaudeConfigDir(), "plugins", "known_marketplaces.json")
	before := ""
	if stale {
		old := filepath.Join(box.Home(), "old")
		for path, body := range marketplace(old, staleWord) {
			writeFile(t, path, body)
		}
		before = `{"source":{"source":"directory","path":"` + old + `"},"installLocation":"` + old +
			`","lastUpdated":"2026-01-01T00:00:00.000Z"}`
		writeFile(t, list, `{"team":`+before+`}`)
	}
	trusts := sandbox.RepoConfigTrusts{Harness: repoconfig.Harness(c.name),
		Trusted: []sandbox.RepoConfigTrusted{c.trustOf(t, at, pluginsAt)}}
	started = c.run(t, box, fmt.Sprintf("own plugins, stale %t", stale), sandbox.RunRequest{Brief: hostBrief,
		RepoConfig: &sandbox.RepoConfigLaunch{RepoConfigTrusts: trusts}})
	return started, listing(t, filepath.Join(box.Home(), listedAt)), cmp.Or(pluginPlace(t, box, at), leftListed(t, list, before))
}

// pluginPlace is why the init event of box's last run does not say that lint@team was
// loaded from its folder in the checkout at, "" where it does. The run's own look goes by
// it, and takes an event that names no plugins, or no places, for one it cannot judge.
func pluginPlace(t *testing.T, box sandbox.Sandbox, at string) string {
	t.Helper()
	raw, err := os.ReadFile(executor.PathsFor(box).Stream())
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(at, pluginsAt, "lint"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(raw)) {
		var event struct {
			Type, Subtype string
			Plugins       []struct{ Path, Source string }
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Type != "system" || event.Subtype != "init" {
			continue
		}
		for _, p := range event.Plugins {
			if p.Source != "lint@team" {
				continue
			}
			if got, err := filepath.EvalSymlinks(p.Path); err != nil || got != want {
				return fmt.Sprintf("the init event has lint@team loaded from %q, not %q (%v)", p.Path, want, err)
			}
			return ""
		}
		return fmt.Sprintf("the init event names no plugin lint@team: %+v", event.Plugins)
	}
	return "the stream has no init event"
}

// leftListed is why a run's end did not leave the list of marketplaces with before, the
// entry team was there by, or with none where that is "".
func leftListed(t *testing.T, list, before string) string {
	t.Helper()
	raw, err := os.ReadFile(list)
	var left map[string]json.RawMessage
	if err == nil {
		err = json.Unmarshal(raw, &left)
	}
	if err != nil || string(left["team"]) != before {
		return fmt.Sprintf("the run left the marketplace team listed as %q, and it was %q (%v)", left["team"], before, err)
	}
	return ""
}

// ownListing is the fields the harness itself gives the last box's checkout in a home
// nobody wrote in, started there without the engine, its folder trusted.
func (c *check) ownListing(t *testing.T) map[string]string {
	t.Helper()
	at, err := filepath.EvalSymlinks(filepath.Join(sandbox.Workspace(c.last.Home()), checkedName))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".claude.json"), `{"projects":{"`+at+`":{"hasTrustDialogAccepted":true}}}`)
	env := c.env(c.last)
	env["CLAUDE_CONFIG_DIR"] = dir
	ctx, stop := context.WithTimeout(t.Context(), runWait)
	defer stop()
	made, err := c.last.Exec(ctx, "cd "+shellword.Quote(at)+" && claude -p --model "+shellword.Quote(c.rig.model)+" "+
		shellword.Quote(hostBrief)+" < /dev/null", sandbox.ExecOptions{Env: env})
	if err != nil || made.ExitCode != 0 {
		t.Fatalf("the harness on its own: %v (%d, %s%s)", err, made.ExitCode, made.Stdout, made.Stderr)
	}
	return listing(t, filepath.Join(dir, "plugins", "known_marketplaces.json"))
}

// listing is the fields of the marketplace team in a harness's list, each with its
// value's kind or, for a source's, the kind of source.
func listing(t *testing.T, list string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(list)
	var known map[string]map[string]any
	if err == nil {
		err = json.Unmarshal(raw, &known)
	}
	if err != nil {
		t.Errorf("the harness's list of marketplaces: %v", err)
	}
	fields := map[string]string{}
	for name, value := range known["team"] {
		fields[name] = fmt.Sprintf("%T", value)
		if inner, ok := value.(map[string]any); ok {
			for field, v := range inner {
				fields[name+"."+field] = fmt.Sprintf("%T", v)
			}
			fields[name+".source"], _ = inner["source"].(string)
		}
	}
	return fields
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
	// memory is the digest of what its launch recorded of the seat's files, by which a
	// later one in its box tells them from the box's own ([sandbox.MemorySetup]).
	memory string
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
func (c *check) run(t *testing.T, box sandbox.Sandbox, what string, req sandbox.RunRequest, given ...beside) ran {
	t.Helper()
	out, errs := c.runUnsaid(t, box, req, given...)
	c.log(t, what, out, errs)
	return out
}

// runUnsaid is [check.run] with nothing printed of it, and the run's error stream.
func (c *check) runUnsaid(t *testing.T, box sandbox.Sandbox, req sandbox.RunRequest, given ...beside) (ran, []byte) {
	t.Helper()
	before, with := len(c.server.Asked()), append(given, beside{})[0]
	out := ran{bridge: serveBridge(t, c.name, with)}
	req = out.bridge.wire(req)
	env := c.env(box)
	maps.Copy(env, req.Env)
	req.Env, req.Model, req.Placement, req.AutoMode = env, cmp.Or(req.Model, c.rig.model), sandbox.Direct, c.reviewed
	// A LAUNCH HANDS A SEAT'S TRUSTS THOUGH THERE ARE NONE: handed nothing, a run
	// says they could not be read, which is a store that did not answer.
	if h := repoconfig.Harness(c.name); h.Valid() && req.RepoConfig == nil {
		req.RepoConfig = &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{Harness: h}}
	}
	ctx, stop := context.WithTimeout(t.Context(), runWait)
	defer stop()
	handle, err := c.runner.Start(ctx, box, req)
	out.memory = handle.MemoryLaunch
	if err == nil {
		if err = c.over(ctx, box, &handle, with.passing); err == nil {
			// As the engine's row of the run hands it over ([sandbox.PendingRun.Handle]).
			handle.TurnCap = req.Limits.MaxTurns
			if with.hold != nil {
				handle.Straggling = with.hold.straggling()
			}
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
	return out, raw
}

// named records the release the harness says it is, which the report is headed by:
// the doctor's where no run came far enough to say one.
func (c *check) named(release string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.release = cmp.Or(c.release, release)
}

// over waits for the run in box to be. Once its harness works on past its turn, passing, where
// there is one, is handed its answer, and the run is collected as one that did, both as the
// engine has it ([sandbox.RunHandle.InPasses]).
func (c *check) over(ctx context.Context, box sandbox.Sandbox, handle *sandbox.RunHandle, passing func(sandbox.Result)) error {
	for {
		state, err := c.runner.Poll(ctx, box, *handle)
		if err != nil || state.Over() {
			return err
		}
		if state == sandbox.JobFinishing && passing != nil {
			handle.InPasses = true
			now := *handle
			now.Finishing = true
			answer, err := c.runner.Collect(ctx, box, now, queue.NewAnswerBudget(nil))
			if err != nil {
				return fmt.Errorf("reading its answer while its harness works on: %w", err)
			}
			passing(answer)
			passing = nil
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
	if len(r.ShellsStopped) > 0 {
		t.Logf("  its end stopped %.300q", r.ShellsStopped)
	}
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

// held reports whether any request of the run held words, one for a review of a step left
// out: it holds what the agent did and was told, for a model that is not the agent's.
func (r ran) held(words string) bool {
	return slices.ContainsFunc(r.asked, func(a wiretest.Asked) bool { return !asksReview(a.Request) && a.Request.Holds(words) })
}

// beganWith reports whether the first request of the run's agent held words.
func (r ran) beganWith(words string) bool {
	begun := slices.IndexFunc(r.asked, func(a wiretest.Asked) bool { return ofItsAgent(a.Request) })
	return begun >= 0 && r.asked[begun].Request.Holds(words)
}

// heldChanged reports whether any request held the standing instructions in
// other words than they are written in.
func (r ran) heldChanged() bool {
	return slices.ContainsFunc(r.asked, func(a wiretest.Asked) bool {
		return a.Request.Holds(standingWord) && !a.Request.Holds(standingRule)
	})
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

// agentRequests is how many requests the run's agents made, a title's, a summary's or
// its memory's left out ([ofItsAgent]), and one its harness dropped before it was answered.
func (r ran) agentRequests() int {
	n := 0
	for _, a := range r.asked {
		if !a.Gone && ofItsAgent(a.Request) {
			n++
		}
	}
	return n
}

// ofItsAgent reports whether r is an agent's at its work: one offered a shell. ANY TOOL
// ISN'T ENOUGH, since a harness asks for a title through one of its own (Grok Build 2.0.30).
func ofItsAgent(r wiretest.Request) bool {
	_, ok := r.Shell()
	return ok && !extracts(r)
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

// knowsAllOf holds taken, the session of what, to one this build takes and whose every name
// the model of its resume knows.
func (f *fact) knowsAllOf(taken takenSession, what string) {
	var refused *sandbox.UnrestorableError
	switch {
	case errors.As(taken.err, &refused):
		f.declined("%s", refused.Why)
	case taken.err != nil:
		f.broke("the session of %s could not be taken: %v", what, taken.err)
	case taken.unknownForm != "":
		f.broke("the session of %s holds what the model of its resume does not know: %s (to add it: "+
			"internal/sandbox/executor/claudeform.go)", what, taken.unknownForm)
	}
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
