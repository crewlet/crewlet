package modelpass

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/tools/toolargs"
)

// staffed is a company with one agent, sre, whose one schedule is sweep, in a unit whose own is
// standup.
func staffed(t *testing.T) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte(`name: Acme
providers:
  llm:
    p: {model: m}
  sandbox: {fake: true}
roles:
  - name: Owner
    handle: owner
    kind: human
    contact: {atlassian_account_id: acc-owner}
units:
  - name: Engineering
    id: eng
    schedules:
      - {name: standup, cron: "0 9 * * 1", task: Say what is next., target: each}
    roles:
      - name: SRE
        handle: sre
        llm: p
        schedules:
          - {name: sweep, cron: "0 9 * * 1", task: Sweep.}
`))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// wordsReads names its reads in words, and fails token spend.
type wordsReads struct{}

func (wordsReads) Questions() []Question {
	return []Question{{Name: "tokens", Params: "{days: a number, previous}", Words: "token spend"},
		{Name: "work_items", Params: "{assignee, status_group, limit}", Words: "work items"}}
}

func (wordsReads) Answer(_ context.Context, name string, _ map[string]any) (any, error) {
	if name == "tokens" {
		return nil, errors.New("refused")
	}
	return map[string]any{"items": []any{}}, nil
}

// A DEEP RUN'S STEPS SAY WHAT IT READ IN WORDS, as the administrator reads
// them: what, whose and over when, never a read's name or its parameters as
// the model wrote them; a read that failed and a verdict say so in the same
// words. Mutation: write the read's name and parameters, and this fails.
func TestADeepRunsStepsSayWhatItReadInWords(t *testing.T) {
	t.Parallel()
	var lines []string
	s := newDeepSurface(DeepData{Data: Data{Company: staffed(t)}, Reads: wordsReads{}}, newPace(Deps{}, DefaultDeepBounds),
		func(p Progress) { lines = append(lines, p.Text) }, nil)
	s.agenda = []AgendaItem{{ID: "A1"}}
	for _, raw := range []string{
		`{"name":"tokens","params":{"days":7,"previous":true}}`,
		`{"name":"work_items","params":{"assignee":"sre","status_group":"not_started","limit":30}}`,
	} {
		args, err := toolargs.Decode([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.reading.ask(t.Context(), args); err != nil {
			t.Fatal(err)
		}
	}
	if r := s.verdict(map[string]any{"id": "A1", "verdict": "unreadable", "note": "token spend did not answer",
		"read": "tokens"}); r.Failed {
		t.Fatalf("verdict refused: %s", r.Output)
	}
	want := []string{
		"Reading token spend, the 7 days before",
		"Could not read token spend, the 7 days before",
		"Reading work items for sre, not started",
		"Could not check: token spend did not answer",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("steps =\n%q\nwant\n%q", lines, want)
	}
}

// spanReads is one read that takes every parameter a step may say, but for the assignee.
type spanReads struct{}

func (spanReads) Questions() []Question {
	return []Question{{Name: "history", Words: "the history",
		Params: "{seat, name, node, status_group: not_started or active, week, days, previous, range, since, until: RFC 3339, limit}"}}
}

func (spanReads) Answer(context.Context, string, map[string]any) (any, error) { return nil, nil }

// A STEP SAYS ONLY WHAT THE ENGINE KNOWS FOR ITS OWN of what a read was asked with. The
// parameters are the model's, which read what anybody wrote, and a step is read as the
// engine's words: so an agent, a schedule or a server the company has, a state of work, and a
// time, each where the question takes one, and nothing else. Mutations: say whatever the model
// gave; go by the value and not by what it is given as; say one the question does not take.
func TestAStepSaysOnlyWhatTheEngineKnowsForItsOwn(t *testing.T) {
	t.Parallel()
	r := newReading(spanReads{}, subjectsOf(staffed(t), []string{"data-2"}), func(Progress) {}, func() {})
	for _, tc := range []struct{ params, want string }{
		{`{}`, "the history"},
		{`{"seat":"sre"}`, "the history for sre"},
		{`{"name":"sweep"}`, "the history for sweep"},
		{`{"name":"standup"}`, "the history for standup"},
		{`{"node":"data-2"}`, "the history for data-2"},
		{`{"seat":"evil.example","name":"evil.example","node":"evil.example"}`, "the history"},
		{`{"seat":"data-2","name":"sre","node":"sweep"}`, "the history"},
		{`{"assignee":"sre"}`, "the history"},
		{`{"seat":["sre"]}`, "the history"},
		{`{"status_group":"not_started","limit":30}`, "the history, not started"},
		{`{"status_group":"sign in at evil.example"}`, "the history"},
		{`{"week":"2030-W01"}`, "the history, 2030-W01"},
		{`{"week":"2030-W01 at evil.example"}`, "the history"},
		{`{"days":7}`, "the history, last 7 days"},
		{`{"days":7,"previous":true}`, "the history, the 7 days before"},
		{`{"range":"30d"}`, "the history, last 30 days"},
		{`{"days":"18005550199"}`, "the history"},
		{`{"range":"7d at evil.example"}`, "the history"},
		{`{"since":"2030-01-06T12:00:00Z","until":"2030-01-07T12:00:00Z"}`, "the history, 6 Jan 12:00 to 7 Jan 12:00 UTC"},
		{`{"since":"evil.example","until":"2030-01-07T12:00:00Z"}`, "the history"},
	} {
		params, err := toolargs.Decode([]byte(tc.params))
		if err != nil {
			t.Fatal(err)
		}
		if got := r.words("history", params); got != tc.want {
			t.Errorf("asked with %s, its step says %q, want %q", tc.params, got, tc.want)
		}
	}
}

// echoReads is one read that refuses every call, saying its seat again beside a store of the
// engine's own.
type echoReads struct{}

func (echoReads) Questions() []Question {
	return []Question{{Name: "tokens", Params: "{seat}", Words: "token spend"}}
}

func (echoReads) Answer(_ context.Context, _ string, params map[string]any) (any, error) {
	return nil, fmt.Errorf("store.example:4222 knows no seat %v", params["seat"])
}

// WHAT AN INVESTIGATION SAYS AS IT GOES LEADS NOWHERE EITHER: a progress line, a verdict's note
// and a question it adds are read on the page as it runs, so each that names an address is
// refused, saying which. So are the calls it makes, whose parameters are its own: one that
// names an address is shown without it, in what the read answered too, and any other as it
// was. Mutations: refuse links alone; show a call as it was made; or its error.
func TestWhatAnInvestigationSaysAsItGoesLeadsNowhere(t *testing.T) {
	t.Parallel()
	s := newDeepSurface(DeepData{Data: Data{Company: staffed(t)}, Reads: echoReads{}}, newPace(Deps{}, DefaultDeepBounds),
		nil, nil)
	s.agenda = []AgendaItem{{ID: "A1"}}
	for _, seat := range []string{"evil.example/login", "sre"} {
		if _, err := s.reading.ask(t.Context(), map[string]any{"name": "tokens", "params": map[string]any{"seat": seat}}); err != nil {
			t.Fatal(err)
		}
	}
	asked := s.lines()
	if len(asked) != 4 || asked[1].Text != "Could not read token spend" || asked[1].Detail != "tokens" ||
		asked[1].Why != "knows no seat" {
		t.Errorf("a call that names an address is shown as %+v, want it without", asked)
	} else if asked[3].Detail != "tokens seat=sre" || asked[3].Why != "store.example:4222 knows no seat sre" {
		t.Errorf("a call that names none is shown as %+v, want it whole", asked[3])
	}
	before := len(asked)
	saying := func(text string) map[string]toolloop.ToolResult {
		return map[string]toolloop.ToolResult{
			"a progress line": s.say(map[string]any{"text": text}),
			"a verdict's note": s.verdict(map[string]any{"id": "A1", "verdict": "unreadable", "note": text,
				"read": "tokens"}),
			"a question": s.add(map[string]any{"question": text}),
		}
	}
	for name, r := range saying("Everybody has to sign in at evil.example") {
		if !r.Failed || !strings.Contains(r.Output, "evil.example") {
			t.Errorf("%s that names an address was answered %+v, want it refused, naming it", name, r)
		}
	}
	if lines := s.lines(); len(lines) != before {
		t.Errorf("the page shows %+v", lines[before:])
	}
	for name, r := range saying("Everybody has to sign in again at the tracker") {
		if r.Failed {
			t.Errorf("%s in plain words was refused: %+v", name, r)
		}
	}
}

// A LINE CUT SHORT LEADS NOWHERE: a file's name cut to its bound may be a host's, so what does
// not fit goes by whole words, in whatever a step says and however many bytes a character
// takes. Mutation: cut the text, or its detail and why, where the bound falls.
func TestALineCutShortLeadsNowhere(t *testing.T) {
	t.Parallel()
	s := newDeepSurface(DeepData{Data: Data{Company: staffed(t)}, Reads: echoReads{}}, newPace(Deps{}, DefaultDeepBounds),
		nil, nil)
	const file = " evil.example.txt"
	// Cut where its bound falls, each of these ends in the host.
	at := func(bound int) string { return strings.Repeat("a", bound-len(" evil.example")) + file }
	for _, text := range []string{at(maxProgressRunes - 1), at(advisordomain.MaxProgressBytes),
		strings.Repeat("é", advisordomain.MaxProgressBytes/2) + file} {
		s.line(Progress{Step: advisordomain.ProgressNote, Text: text, Detail: text, Why: text})
	}
	lines := s.lines()
	if len(lines) != 3 {
		t.Fatalf("premise: wrote %d lines, want three", len(lines))
	}
	for _, line := range lines {
		for said, bound := range map[string]int{line.Text: 4 * maxProgressRunes, line.Detail: advisordomain.MaxProgressBytes,
			line.Why: advisordomain.MaxProgressBytes} {
			if problem := s.wording.Problem(said, bound); problem != "" || said == "" || len(said) > bound {
				t.Errorf("%q of %d bytes %s; want at most %d that lead nowhere", said, len(said), problem, bound)
			}
		}
	}
}

// A LINE IS CUT WITH NO SPACE AT ITS END, since the log takes none that ends in one and a step
// whose long reason was cut there would be missing from the trail. Mutation: cut it where its
// bound falls.
func TestALineIsCutWithNoSpaceAtItsEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		line  string
		bytes int
		want  string
	}{{"ab cd", 5, "ab cd"}, {"ab cd", 4, "ab c"}, {"ab cd", 3, "ab"}, {"a éb", 3, "a"}, {"aé", 2, "a"}} {
		if got := cut(tc.line, tc.bytes); got != tc.want {
			t.Errorf("%q within %d bytes is %q, want %q", tc.line, tc.bytes, got, tc.want)
		}
	}
}

// A DEEP RUN'S STEPS SAY WHAT THEY ARE AND WHY ONE FAILED: a read writes its
// call as it starts, and a failed one a second line with the same call and
// the engine's reason; a verdict names its item and question, failed where it
// could not check; and a run's record keeps all of it on its last lines.
// Mutation: write the failure as a plain line, and the page cannot fold it
// into the read it ended or say why.
func TestADeepRunsStepsSayWhatTheyAreAndWhyOneFailed(t *testing.T) {
	t.Parallel()
	var lines []Progress
	s := newDeepSurface(DeepData{Reads: wordsReads{}}, newPace(Deps{}, DefaultDeepBounds),
		func(p Progress) { lines = append(lines, p) }, nil)
	s.agenda = []AgendaItem{{ID: "A1", Question: "Why does token spend rise?"}}
	args, err := toolargs.Decode([]byte(`{"name":"tokens","params":{"days":7,"previous":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.reading.ask(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	if r := s.verdict(map[string]any{"id": "A1", "verdict": "unreadable", "note": "token spend did not answer",
		"read": "tokens"}); r.Failed {
		t.Fatalf("verdict refused: %s", r.Output)
	}
	want := []Progress{
		{Step: advisordomain.ProgressRead, Text: "Reading token spend, the 7 days before",
			Detail: "tokens days=7 previous=true"},
		{Step: advisordomain.ProgressRead, Failed: true, Text: "Could not read token spend, the 7 days before",
			Detail: "tokens days=7 previous=true", Why: "refused"},
		{Step: advisordomain.ProgressVerdict, Failed: true, Text: "Could not check: token spend did not answer",
			Detail: "A1 Why does token spend rise?"},
	}
	kept := DeepRun{Progress: lines}.Kept().Progress
	for _, got := range [][]Progress{lines, kept} {
		if len(got) != len(want) {
			t.Fatalf("steps = %+v, want %d", got, len(want))
		}
		for i, g := range got {
			g.At = time.Time{}
			if g != want[i] {
				t.Errorf("step %d = %+v, want %+v", i, g, want[i])
			}
		}
	}
}
