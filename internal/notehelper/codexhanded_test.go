package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// boundaries is each fence's own, which no case can know.
var boundaries = regexp.MustCompile(`untrusted:[A-Z2-7]{16}`)

// handedOver is what the next message says of the run's results, each fence's
// boundary left out, kept in the file at path.
func handedOver(t *testing.T, s settled, path string) string {
	t.Helper()
	said, err := s.hand(path)
	if err != nil {
		t.Fatal(err)
	}
	return boundaries.ReplaceAllString(said, "untrusted")
}

// answeredBy is what a message says of a sub-agent that did what did says with text.
func answeredBy(name, did, text string) string {
	return "Sub-agent " + name + " " + did + ":\n[untrusted source=executor trust=external authors=unknown]\n" + text + "\n[/untrusted]"
}

// A MESSAGE HANDS OVER WHAT EACH SUB-AGENT ANSWERED, AS ITS OWN ROLLOUT SAYS (0.171.0
// and 0.180.0), fenced as its words: its text, its error where it failed, or that it
// answered nothing or was stopped by no agent of the run's; a result the run's rollout
// holds for its next request is only pointed at.
//
// Mutations, each red: hand an older task's result; give a failure for an answer; say
// again what the rollout holds; hand it unfenced; or take what stopped it at one task
// for what stopped it at the next.
func TestAMessageHandsOverWhatEachSubAgentAnswered(t *testing.T) {
	t.Parallel()
	refused := `{"error":{"message":"the stand-in refuses","type":"invalid_request_error","code":"bad"}}`
	says := func(run string, spawned map[string]loadedThread) string {
		s, err := readSettled("run", run, 0, spawned, nil)
		if err != nil {
			t.Fatal(err)
		}
		return handedOver(t, s, filepath.Join(t.TempDir(), "handed"))
	}
	for _, tc := range []struct {
		release, name string
		stood         int
		want          string
	}{
		{"0.180.0", "v2-atend", 25, answeredBy("/root/kid", "answered", "kid-result")},
		{"0.171.0", "v2-atend", 27, answeredBy("/root/kid", "answered", "kid-result")},
		{"0.180.0", "v2-atend", 36, "The result of /root/kid is above."},
		{"0.180.0", "v2-again", 47, answeredBy("/root/kid", "answered", "kid-second")},
		{"0.180.0", "v2-failed", 24, answeredBy("/root/kid", "failed", refused)},
		{"0.180.0", "v2-empty", 25, "Sub-agent /root/kid ended without an answer."},
		{"0.180.0", "v2-interrupt", 26, "Sub-agent /root/kid was stopped before it finished."},
		{"0.180.0", "v2-interrupt", 34, ""},
		{"0.180.0", "v2-listed", 25, answeredBy("/root/kid", "answered", "kid-result") + "\n\n" +
			answeredBy("/root/kid/deep", "answered", "deep-result")},
		{"0.180.0", "v2-during", 32, ""},
	} {
		run, spawned := settleFixture(t, tc.release, tc.name)
		standsAt(t, run, tc.stood)
		if got := says(run, spawned); got != tc.want {
			t.Errorf("%s %s at %d lines: the next message says\n%s\nwant\n%s", tc.release, tc.name, tc.stood, got, tc.want)
		}
	}

	// ITS CALLER STOPPED IT AND GAVE IT MORE, at which something else did.
	run, spawned := settleFixture(t, "0.180.0", "v2-interrupt-again")
	standsAt(t, run, 44)
	for _, kid := range spawned {
		lines, done := contents(t, kid.Path), `"type":"task_complete"`
		at := strings.LastIndex(lines, done)
		if at < 0 {
			t.Fatal("the recorded sub-agent finished no task")
		}
		write(t, kid.Path, lines[:at]+`"type":"turn_aborted"`+lines[at+len(done):])
	}
	if got, want := says(run, spawned), "Sub-agent /root/kid was stopped before it finished."; got != want {
		t.Errorf("stopped again, by no agent of the run's: the next message says\n%s\nwant\n%s", got, want)
	}
}

// A RESULT IS HANDED OVER ONCE, AND HEARD ONCE THE MODEL HAS ANSWERED SINCE: the turn
// that got it and failed leaves it undelivered and is no reason for another, a
// response since is its hearing, or, of a provider that states none, the turn's own
// end on no failure; and the sub-agent's next task is a new end, to hand over again.
//
// Mutations, each red: hand it at every look; take the hand-over itself, or a turn
// that failed, for a hearing; count responses alone; or take one end's hearing for
// the next one's.
func TestAResultIsHandedOverOnceAndHeardOnceAnswered(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	handed, brief := filepath.Join(dir, "handed"), filepath.Join(dir, "follow-up")
	first := []string{settleStarted(), settleResponse(), settleDone(t, "main-first")}
	failed := `{"timestamp":"t","ordinal":2,"type":"event_msg","payload":{"type":"task_complete","turn_id":"t2",` +
		`"last_agent_message":null,"error":{"message":"refused"}}}`
	kid := []string{settleStarted(), settleDone(t, "K-1")}
	again := slices.Concat(kid, []string{settleStarted(), settleDone(t, "K-2")})
	for _, step := range []struct {
		name     string
		run, kid []string
		say      string // the brief's result, "" for no brief
		owed     bool
	}{
		{"the run's first turn over", first, kid, "K-1", true},
		{"looked at again", first, kid, "", true},
		{"the turn that got it failed", slices.Concat(first, []string{settleStarted(), failed}), kid, "", true},
		{"the turn that got it answered, no response stated", slices.Concat(first, []string{settleStarted(), settleDone(t, "main-with")}),
			kid, "", false},
		{"a response of it", slices.Concat(first, []string{settleStarted(), settleResponse()}), kid, "", false},
		{"given more work since", slices.Concat(first, []string{settleStarted(), settleResponse(), settleDone(t, "main-with")}), again, "K-2", true},
	} {
		run, spawned := settleRollouts(t, []settleRollout{{thread: "run", lines: step.run}, {thread: "kid", parent: "run", lines: step.kid}})
		s, err := readSettled("run", run, 0, spawned, nil)
		if err == nil {
			s.handed, err = readHandedEnds(handed)
		}
		if err == nil {
			err = s.followUp(brief, handed)
		}
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		want := ""
		if step.say != "" {
			want = "Your sub-agents have finished.\n\n" + answeredBy("kid", "answered", step.say) +
				"\n\nGive your final answer to the task, including what they found.\n"
		}
		if got := boundaries.ReplaceAllString(contents(t, brief), "untrusted"); got != want {
			t.Errorf("%s: its next turn is told %q, want %q", step.name, got, want)
		}
		if owed := len(s.undelivered()) == 1; owed != step.owed {
			t.Errorf("%s: undelivered %v, want %v", step.name, owed, step.owed)
		}
	}
}

// RESULTS PAST WHAT ONE MESSAGE HOLDS ARE EACH CUT TO THE SAME LENGTH, SAID SO: the
// shorter ones whole, no character split, and all of them within the bound.
//
// Mutations, each red: hand them whole; cut each to an equal part of the bound, the
// short ones' room left unused; cut inside a character; or say nothing of it.
func TestResultsPastWhatOneMessageHoldsAreCutAlike(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", handedBytes/2)
	rollouts := []settleRollout{{thread: "run", lines: []string{settleStarted(), settleResponse(), settleDone(t, "done")}}}
	for id, text := range map[string]string{"a": "short", "b": long, "c": long + "c"} {
		rollouts = append(rollouts, settleRollout{thread: id, parent: "run", lines: []string{settleStarted(), settleDone(t, text)}})
	}
	run, spawned := settleRollouts(t, rollouts)
	s, err := readSettled("run", run, 0, spawned, nil)
	if err != nil {
		t.Fatal(err)
	}
	share := (handedBytes - len("short")) / 2
	part := long[:share-share%2]
	const cut = "answered, at more length than fits here; its start"
	want := strings.Join([]string{answeredBy("a", "answered", "short"), answeredBy("b", cut, part), answeredBy("c", cut, part)}, "\n\n")
	if got := handedOver(t, s, filepath.Join(t.TempDir(), "handed")); got != want {
		t.Errorf("the next message says %d bytes, want %d of three results, two of them cut to %d", len(got), len(want), len(part))
	}
}

// WHAT CANNOT BE KEPT AS HANDED OVER IS NOT SAID, and a brief that cannot be written
// is no turn: either way the run is left without the turn, its result undelivered.
//
// Mutation: say the results though the file was not written.
func TestWhatCannotBeKeptAsHandedOverIsNotSaid(t *testing.T) {
	t.Parallel()
	run, spawned := settleRollouts(t, []settleRollout{{thread: "run", lines: []string{settleStarted(), settleDone(t, "done")}},
		{thread: "kid", parent: "run", lines: []string{settleStarted(), settleDone(t, "K")}}})
	s, err := readSettled("run", run, 0, spawned, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if said, err := s.hand(dir); err == nil || said != "" {
		t.Errorf("with no file to keep it in it says %q (%v)", said, err)
	}
	blocked := filepath.Join(dir, "follow-up")
	if err := os.MkdirAll(filepath.Join(blocked, "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.followUp(blocked, filepath.Join(dir, "handed")); err == nil {
		t.Error("a brief it could not write is said to be written")
	}
	broken := filepath.Join(dir, "broken")
	write(t, broken, "not what it wrote")
	if _, err := readHandedEnds(broken); err == nil {
		t.Error("a file it cannot read is taken for none")
	}
}

// settleStarted is a task's start.
func settleStarted() string {
	return fmt.Sprintf(`{"timestamp":"%s","ordinal":1,"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		"2026-12-29T12:00:00.000Z")
}
