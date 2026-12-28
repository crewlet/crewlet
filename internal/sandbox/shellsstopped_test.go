package sandbox

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// A RUN'S STOPPED SHELLS ARE NAMED WITHIN A BOUND: at most five, each one line
// of at most 200 characters, the rest counted. A command may be a whole
// heredoc, and the report reaches the next turn's prompt.
//
// Mutation: keep a sixth name, or a command's second line, or cut past 200,
// and a case below reads it.
func TestTheShellsARunStoppedAreNamedWithinABound(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 300)
	heredoc := "cat > notes.md <<'EOF'\n" + strings.Repeat("a line of notes\n", 500) + "EOF"
	for _, tc := range []struct {
		name  string
		in    []string
		want  []string
		more  int
		check func(t *testing.T, kept []string)
	}{
		{name: "six names keep five and count one", in: []string{"a", "b", "c", "d", "e", "f"},
			want: []string{"a", "b", "c", "d", "e"}, more: 1},
		{name: "a heredoc is its first line", in: []string{heredoc}, want: []string{"cat > notes.md <<'EOF'…"}},
		{name: "one line of exactly 200 stays whole", in: []string{long[:200]}, want: []string{long[:200]}},
		{name: "a longer line is cut to 200", in: []string{long + "\nmore"}, check: func(t *testing.T, kept []string) {
			if len(kept) != 1 || utf8.RuneCountInString(kept[0]) != MaxShellNameRunes ||
				!strings.HasSuffix(kept[0], "…") || strings.Contains(kept[0], "\n") {
				t.Errorf("kept %q; want one line of %d characters ending in an ellipsis", kept, MaxShellNameRunes)
			}
		}},
		{name: "a cut splits no character", in: []string{strings.Repeat("é", 250)}, check: func(t *testing.T, kept []string) {
			if !utf8.ValidString(kept[0]) || utf8.RuneCountInString(kept[0]) != MaxShellNameRunes {
				t.Errorf("kept %q; want %d whole characters", kept, MaxShellNameRunes)
			}
		}},
		{name: "none is nothing", in: nil, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kept, more := BoundShells(tc.in)
			if tc.check != nil {
				tc.check(t, kept)
				return
			}
			if !slices.Equal(kept, tc.want) || more != tc.more {
				t.Errorf("BoundShells kept %q and %d more; want %q and %d", kept, more, tc.want, tc.more)
			}
		})
	}
}

// A SHELL'S NAME NEVER KEEPS A CREDENTIAL: the name reaches the next turn's
// prompt and the run's record, so each is redacted whole, as the report is,
// before its first line is taken and cut: a token in a name, one the
// 200-character cut falls in, and one on a later line are none of them kept,
// not even in part.
//
// Mutation: redact after the cut, and the straddling token's head is kept;
// redact nothing, and the first is.
func TestAShellsNameNeverKeepsACredential(t *testing.T) {
	t.Parallel()
	token := "ghp_" + strings.Repeat("Zz9", 12)
	for _, tc := range []struct{ name, in string }{
		{"in the name", "curl -H 'Authorization: token " + token + "' https://example.com"},
		{"straddling the cut", strings.Repeat("a", MaxShellNameRunes-10) + " " + token},
		{"on a later line", "echo start\nexport GH_TOKEN=" + token},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kept, _ := BoundShells([]string{tc.in})
			if len(kept) != 1 || strings.Contains(kept[0], token[:8]) {
				t.Errorf("BoundShells kept %q; want no part of the token", kept)
			}
		})
	}
}

// A RUN THAT ENDED ON ITS OWN OVER SHELLS IT LEFT IN THE BACKGROUND SAYS SO,
// UNMARKED: its report names them as stopped with it, their results not in its
// answer, while the run stays a success with no sub-agent or spend mark and
// nothing counted, since the answer is the main agent's whole.
//
// Mutation: drop the report's line, or mark the run, and it reads so.
func TestARunWhoseBackgroundShellsEndedWithItSaysSoUnmarked(t *testing.T) {
	t.Parallel()
	meter := &countedMeter{}
	rig := newCoordRigWith(t, func(o *CoordinatorOptions) { o.Collects = meter })
	rig.launch("t1")
	rig.runner.Finish(Result{Success: true, Text: "fixed the flake", InputTokens: 9000, OutputTokens: 700,
		ShellsStopped: []string{"sleep 100000", "npm run dev"}, ShellsStoppedMore: 2})
	payload, ev := rig.completion("t1")
	if err := rig.coordinator.OnCompleted(t.Context(), payload, ev); err != nil {
		t.Fatalf("OnCompleted: %v", err)
	}
	resumed := rig.resumer.calls()
	want := `Shells it left running in the background were stopped with the run before they finished, ` +
		`so their results are not in its answer: "sleep 100000", "npm run dev" (and 2 more).`
	if len(resumed) != 1 || !resumed[0].Success || !strings.Contains(resumed[0].Answer, want) {
		t.Fatalf("the turn resumed on %+v; want a success whose report says %q", resumed, want)
	}
	if recs := rig.collected(); len(recs) != 1 || recs[0].SubagentGap != "" || recs[0].SpendGap != "" || recs[0].Failed {
		t.Errorf("published %+v; want one record, unmarked and not failed", recs)
	}
	meter.mu.Lock()
	defer meter.mu.Unlock()
	if len(meter.subs) != 0 || len(meter.gaps) != 0 {
		t.Errorf("the meter counted sub-agent gaps %v and spend gaps %v; want none", meter.subs, meter.gaps)
	}
}

// A RUN THE ENGINE ENDED, OR LOST, NAMES NO SHELL: its report says it was cut
// short, which ended them, whether the engine ended it (asked to end in its
// box, or at its turn's wall-clock cap) or its host took it down.
//
// Mutation: drop the gate on an engine's end, or on a lost run's report, and
// its report names them.
func TestARunTheEngineEndedNamesNoShellItStopped(t *testing.T) {
	t.Parallel()
	shells := []string{"sleep 100000"}
	for _, tc := range []struct {
		name  string
		said  string
		stage func(t *testing.T, rig *coordRig) error
	}{
		{name: "asked to end in its box", said: "engine ended the run", stage: func(t *testing.T, rig *coordRig) error {
			rig.launch("t1")
			rig.runner.Finish(Result{Text: "half done", JobEnd: JobEndAsked, ShellsStopped: shells})
			return rig.complete("t1")
		}},
		// AT ITS CAP, STILL WORKING: the engine ends it, the box then saying
		// what it had done by then.
		{name: "at its wall-clock cap", said: "wall-clock cap", stage: func(t *testing.T, rig *coordRig) error {
			rig.launchUntil("t1", rig.now.Add(-time.Minute))
			rig.runner.EndsAs(Result{Text: "half done", ShellsStopped: shells})
			return rig.complete("t1")
		}},
		{name: "lost with its host", said: "half done", stage: func(t *testing.T, rig *coordRig) error {
			return loseAndClaim(t, rig, Result{Text: "half done", ShellsStopped: shells})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCoordRig(t)
			if err := tc.stage(t, rig); err != nil {
				t.Fatalf("OnCompleted: %v", err)
			}
			resumed := rig.resumer.calls()
			if len(resumed) != 1 || strings.Contains(resumed[0].Answer, "sleep 100000") ||
				!strings.Contains(resumed[0].Answer, tc.said) {
				t.Errorf("the turn resumed on %s; want one report naming no shell, saying %q", fmt.Sprint(resumed), tc.said)
			}
		})
	}
}

// complete fires turnID's completion and collects it.
func (r *coordRig) complete(turnID string) error {
	payload, ev := r.completion(turnID)
	return r.coordinator.OnCompleted(r.t.Context(), payload, ev)
}

// A RUN'S REPORT NAMES THE JOBS ITS HARNESS STILL HOLDS AND THE WORK ITS
// HARNESS'S OWN LIMIT CUT, whatever ended the run: a pending job fires in a
// later run of the session, and a timed-out task's result is not in the
// answer. Nothing is said of a run that left neither.
//
// Mutation: drop either line, or say one for a run with none, and a case
// reads it.
func TestARunsReportNamesItsPendingJobsAndWhatItsHarnessesLimitCut(t *testing.T) {
	t.Parallel()
	text := runReport(PendingRun{}, Result{Success: true, Text: "done",
		Scheduled: []string{"*/5 * * * *: check the deploy"}, ScheduledMore: 1,
		TimedOut: []string{"sub-agent: research the flake"}})
	for _, want := range []string{
		`Jobs it scheduled with its harness were still pending as it ended, and a later run may fire those its ` +
			`harness keeps past it: "*/5 * * * *: check the deploy" (and 1 more).`,
		`Its harness's own time limit stopped work it had started before that work finished: ` +
			`"sub-agent: research the flake".`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if text := runReport(PendingRun{}, Result{Success: true, Text: "done"}); strings.Contains(text, "harness") {
		t.Errorf("a run that left nothing says:\n%s", text)
	}
}

// A RUN'S REPORT SAYS WHAT ITS HARNESS'S REVIEW REFUSED ITS AGENT, APART FROM WHAT IT NEVER
// JUDGED, AND THAT THE RUN TOOK STEPS WITH NONE: its entry has each step reviewed, so a run
// that went without says why, or its people would take what it did for reviewed. Nothing is
// said of a run that had each step reviewed and none refused.
//
// Mutation: drop a line, or say one for a run with none, and this is red.
func TestARunsReportSaysWhatItsHarnesssReviewRefusedAndMissed(t *testing.T) {
	t.Parallel()
	text := runReport(PendingRun{}, Result{Success: true, Text: "done", Review: Review{
		Refused: []string{"npm publish"}, RefusedMore: 2, Unjudged: []string{"git push"}, UnjudgedMore: 1,
		Unreviewed: "Claude Code left auto mode"}})
	for _, want := range []string{
		`Its harness's review refused it steps that nobody had asked for or allowed: "npm publish" (and 2 more).`,
		`Its harness refused it steps that its review gave no verdict on: "git push" (and 1 more).`,
		"Its entry has auto mode on, but not every step it took was reviewed first: Claude Code left auto mode.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if text := runReport(PendingRun{}, Result{Success: true, Text: "done"}); strings.Contains(text, "review") {
		t.Errorf("a run whose every step was reviewed and taken says:\n%s", text)
	}
}

// A RUN'S REPORT SAYS A PERSON'S NOTE ITS HARNESS'S OWN HOOK KEPT FROM ITS AGENT:
// the note was not delivered, which nothing else in the report says, and the
// hook that kept it, with its word, is how its sender finds why. Nothing is
// said of a run whose notes all went in.
//
// Mutation: drop the line, quote its hook again, or say it for a run with
// none: red.
func TestARunsReportSaysThePersonsNoteAHookKeptFromItsAgent(t *testing.T) {
	t.Parallel()
	text := runReport(PendingRun{}, Result{Success: true, Text: "done",
		NotesKept:     []string{`the hook "command #1" of its user settings, /home/agent/.qwen/settings.json; it said "no deploys today"`},
		NotesKeptMore: 1})
	for _, want := range []string{`A hook of its harness's own kept a person's note from its agent, so that note was not ` +
		`delivered: the hook "command #1" of its user settings, /home/agent/.qwen/settings.json; it said "no deploys today".`,
		"Hooks of its harness's own kept 1 more of a person's notes from its agent."} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
	if text := runReport(PendingRun{}, Result{Success: true, Text: "done"}); strings.Contains(text, "not delivered") {
		t.Errorf("a run whose notes all went in says:\n%s", text)
	}
}

// A RUN'S REPORT SAYS A JOB'S FIRE ITS HARNESS FOLDED INTO THE ENGINE'S NOTE, AND
// THE FIRES IT MAY HAVE DROPPED AS IT DID: the folded prompt reached the agent
// inside another turn, and a dropped fire never ran. Where the runner could not
// name every job due then, the report says others may have been dropped.
//
// Mutation: drop either line, or the words for the jobs not named, and a case
// reads it.
func TestARunsReportNamesTheScheduledFiresItsHarnessFoldedOrDropped(t *testing.T) {
	t.Parallel()
	folded := `A job it scheduled with its harness fired as the engine gave it a note, and its harness folded the job's ` +
		`prompt into the note's turn, where its agent read it: "* * * * * (recurring): CRONMARK-A tick".`
	dropped := `Its harness may have dropped the fires of other jobs due then, a one-time job's for good`
	for _, tc := range []struct {
		name   string
		result Result
		want   []string
	}{
		{"named", Result{Folded: []string{"* * * * * (recurring): CRONMARK-A tick"},
			Dropped: []string{"* * * * * (recurring): CRONMARK-B tick", "5 9 * * * (once): CRONMARK-C"}},
			[]string{folded, dropped + `: "* * * * * (recurring): CRONMARK-B tick", "5 9 * * * (once): CRONMARK-C".`}},
		{"named and not", Result{Folded: []string{"* * * * * (recurring): CRONMARK-A tick"},
			Dropped: []string{"* * * * * (recurring): CRONMARK-B tick"}, DroppedUnnamed: true},
			[]string{folded, dropped + `: "* * * * * (recurring): CRONMARK-B tick", and others it did not name.`}},
		{"none named", Result{Folded: []string{"* * * * * (recurring): CRONMARK-A tick"}, DroppedUnnamed: true},
			[]string{folded, dropped + "."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.result.Success, tc.result.Text = true, "done"
			text := runReport(PendingRun{}, tc.result)
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("the report lacks %q:\n%s", want, text)
				}
			}
		})
	}
}
