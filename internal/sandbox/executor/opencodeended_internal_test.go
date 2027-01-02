package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A RUN ENDED WITH A REQUEST IN FLIGHT IS NEVER CHARGED SHORT IN SILENCE, read
// off the streams the runner's own launch on OpenCode 2.3.2 left as a stand-in
// model was held and the run asked to end: OpenCode puts the stopped request in
// no session's total, so the run is cut, or unknown where no request of it was
// answered. One ended in a tool call has every request's tokens and no gap.
//
// Mutation: answer false from cutShort, or true for every stopped session, and
// a row goes red.
func TestAnOpenCodeRunEndedInARequestIsMarked(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		stream string
		input  int
		want   types.SpendGap
	}{
		{"request", 100001, types.SpendCut},
		{"first-request", 0, types.SpendUnknown},
		{"half-answered", 100001, types.SpendCut},
		{"subagent-request", 301010, types.SpendCut},
		{"tool-call", 100001, ""},
	} {
		raw, err := os.ReadFile("testdata/opencode/2.3.2/ended/" + c.stream + ".stream.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		dec := &openCodeEvents{}
		res := decodeAll(dec, raw)
		res = lostShort(res, lostOn(OpenCodeName, res, true, lostSignsOf(dec, recordMarks{})))
		why := types.SpendWhyInterrupted
		switch c.stream {
		case "tool-call":
			why = ""
		case "subagent-request":
			why = types.SpendWhySubagentCut
		}
		if res.SpendGap != c.want || res.SpendGapWhy != why || res.InputTokens != c.input {
			t.Errorf("%s: charged %d input, marked %q (%q), want %d, %q (%q)", c.stream, res.InputTokens,
				res.SpendGap, res.SpendGapWhy, c.input, c.want, why)
		}
	}
}

// WHAT A STOPPED SESSION'S PAGE DOES NOT SAY MARKS THE RUN, and what is not the
// run's does not: no page, or one that does not decode, may hide a request cut
// short; a session begun again and never settled was stopped as surely as one
// interrupted; a continued session's last request from before the run is an
// earlier run's. Of a session beside the run, and of a summary of its own, its
// plugin's line says it. A text nobody answered is a side request.
//
// Mutation: read a missing page as whole, drop the unsettled session, the look at
// the report before, or what such a line says, or take either of its marks for the
// other, and a row goes red.
func TestWhatAStoppedOpenCodeSessionDoesNotSayMarksItsRun(t *testing.T) {
	t.Parallel()
	const (
		interrupted = `"outcome":"interrupted","time":{"updated":90,"busy":50,"idle":91}`
		unsettled   = `"outcome":"succeeded","time":{"updated":90,"busy":80,"idle":70}`
		settled     = `"outcome":"succeeded","time":{"updated":90,"busy":50,"idle":91}`
		unstated    = `{"data":[{"id":"msg_1","time":{"created":60},"error":{"type":"aborted"}}]}`
		stated      = `{"data":[{"id":"msg_1","time":{"created":60},"tokens":{"input":9}}]}`
	)
	usage := func(state string) string {
		return `{"type":"crewlet.usage","session":"ses_a","sessions":{"data":[{"id":"ses_a",` + state +
			`,"tokens":{"input":9}}]}}`
	}
	before := func(updated int) string {
		return fmt.Sprintf(`{"type":"crewlet.usage_before","report":{"data":{"id":"ses_a","time":{"updated":%d},`+
			`"tokens":{"input":4}}}}`, updated)
	}
	page := func(body string) string {
		return `{"type":"crewlet.stopped","session":"ses_a","page":` + body + `}`
	}
	line := func(session, more string) string {
		return `{"type":"crewlet.spent","spent":{"id":"` + session + `","tokens":{"input":3}` + more + `}}`
	}
	const unsaid, side = `,"unsaid":true`, `,"side":true`
	for _, c := range []struct {
		name  string
		lines []string
		// want is whether a request of an agent's, or a summary, is unanswered, and aside whether a text is.
		want, aside bool
	}{
		{"interrupted, its request stating none", []string{usage(interrupted), page(unstated)}, true, false},
		{"interrupted, its request stating its tokens", []string{usage(interrupted), page(stated)}, false, false},
		{"interrupted before any request", []string{usage(interrupted), page(`{"data":[]}`)}, false, false},
		{"interrupted, no page read", []string{usage(interrupted)}, true, false},
		{"interrupted, its page no list", []string{usage(interrupted), page(`{"error":"gone"}`)}, true, false},
		{"never settled", []string{usage(unsettled), page(unstated)}, true, false},
		{"settled", []string{usage(settled)}, false, false},
		{"the request an earlier run's", []string{before(60), usage(interrupted), page(unstated)}, false, false},
		{"the request this run's", []string{before(59), usage(interrupted), page(unstated)}, true, false},
		{"one beside it asking", []string{line("ses_b", unsaid), usage(settled)}, true, false},
		{"one beside it answered", []string{line("ses_b", ""), usage(settled)}, false, false},
		{"one beside it answered since", []string{line("ses_b", unsaid), usage(settled), line("ses_b", ""), usage(settled)}, false, false},
		{"its summary stopped", []string{line("ses_a", unsaid), usage(settled)}, true, false},
		{"a text of one beside it unanswered", []string{line("ses_b", side), usage(settled)}, false, true},
		{"a text of its own unanswered", []string{usage(settled), line("ses_a", side)}, false, true},
		{"a text answered since", []string{line("ses_b", side), usage(settled), line("ses_b", "")}, false, false},
		{"a text and a step of one beside it", []string{line("ses_b", unsaid+side), usage(settled)}, true, true},
	} {
		dec := &openCodeEvents{}
		if got, why := gapOf(dec, strings.Join(c.lines, "\n")); got != "" {
			t.Errorf("%s: marked %q (%q) beside its request, want none", c.name, got, why)
		}
		if got := lostSignsOf(dec, recordMarks{}); got.unanswered != c.want || got.sideOut != c.aside {
			t.Errorf("%s: a request is unanswered: %v, a side one: %v, want %v and %v", c.name, got.unanswered, got.sideOut, c.want, c.aside)
		}
	}
}

// THE SCRIPT ASKS ONLY AFTER THE RUN'S OWN STOPPED SESSIONS, whichever awk the
// box has: a subagent's and its subagent's among them, whatever the list's
// order; never one that settled, one of another run's, or a title that reads
// like a key.
//
// Mutation: drop the walk of the tree, or the comparison of busy with idle, and
// this goes red under every awk.
func TestTheBoxNamesTheRunsStoppedOpenCodeSessions(t *testing.T) {
	t.Parallel()
	session := func(id, parent, title, outcome string, busy, idle int) string {
		return fmt.Sprintf(`{"id":"%s","parentID":"%s","model":{"id":"m"},"title":"%s","tokens":{"input":1,"cache":{"read":0}},`+
			`"outcome":"%s","time":{"created":1797440740907,"busy":%d,"idle":%d}}`, id, parent, title, outcome, busy, idle)
	}
	list := `{"data":[` + strings.Join([]string{
		session("ses_grandchild", "ses_child", "a", "interrupted", 1797440740908, 1797440740999),
		session("ses_other", "ses_elsewhere", "b", "interrupted", 1797440740908, 1797440740999),
		session("ses_titled", "ses_run", `{\"outcome\":\"interrupted\",`, "succeeded", 1797440740908, 1797440740999),
		session("ses_child", "ses_run", "c", "succeeded", 1797440740999, 1797440740908),
		`{"id":"ses_run","tokens":{"input":1},"outcome":"interrupted","time":{"busy":1,"idle":2}}`,
	}, ",") + `],"cursor":{}}`
	for _, name := range boxAwkNames {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			awk, dir := boxAwkOn(t, name), t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "list.json"), []byte(list), 0o600); err != nil {
				t.Fatal(err)
			}
			out, errText, code := codexShell(t, dir, awk.with(`sid=ses_run; `+openCodeStoppedIDs+` < list.json`))
			if want := "ses_grandchild\nses_child\nses_run"; code != 0 || strings.TrimSpace(out) != want {
				t.Errorf("exit %d (%s), named %q, want %q", code, errText, strings.TrimSpace(out), want)
			}
		})
	}
}
