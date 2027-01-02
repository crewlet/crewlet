package executor_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// sessionsPlay is what a play of the sessions plugin left (opencode_sessions_probe.mjs).
type sessionsPlay struct {
	// Whose is whose each session asked about is, "" where nothing was said yet.
	Whose []string `json:"whose"`
	// Kept is the lines it keeps in the end, and Passed those of OpenCode's own work after the
	// run, whose state Words is, each as it came.
	Kept   string   `json:"kept"`
	Passed string   `json:"passed"`
	Words  []string `json:"words"`
	// Sent is each request as the plugin left it.
	Sent []struct {
		Tools  map[string]any `json:"tools"`
		System []struct {
			Text string `json:"text"`
		} `json:"system"`
	} `json:"sent"`
}

// playSessions plays steps, each a JSON object, over the sessions plugin in a run whose
// session is ses_main and which is told what to do in the files told.
func playSessions(t *testing.T, told []string, steps ...string) sessionsPlay {
	t.Helper()
	dir := t.TempDir()
	options, _ := json.Marshal(map[string]any{"file": filepath.Join(dir, "spent"), "pass": filepath.Join(dir, "pass"), "tools": "crewlet_",
		"told": append([]string{}, told...)})
	play := "[" + strings.Join(steps, ",") + "]"
	cmd := exec.CommandContext(t.Context(), nodeForNotes(t), "opencode_sessions_probe.mjs", string(options), play) //nolint:gosec // the probe under test
	cmd.Env = append(os.Environ(), "CREWLET_RUN_SESSION=ses_main")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the probe: %v\n%s", err, out)
	}
	var got sessionsPlay
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the probe's report: %v\n%s", err, out)
	}
	return got
}

// askWhose is [playSessions] where nothing else is asked of it.
func askWhose(t *testing.T, steps ...string) (whose []string, kept string) {
	t.Helper()
	play := playSessions(t, nil, steps...)
	return play.Whose, play.Kept
}

// sessionIs is the probe's step that has OpenCode answer of session id, under parent where
// one is named.
func sessionIs(id, parent string) string {
	if parent == "" {
		return fmt.Sprintf(`{"is":{"id":%q}}`, id)
	}
	return fmt.Sprintf(`{"is":{"id":%q,"parentID":%q}}`, id, parent)
}

// tidyIs is the probe's step that has OpenCode answer of session id as one it opened for its
// memory's daily tidy-up, marks being its mark's value.
func tidyIs(id, marks string) string {
	return fmt.Sprintf(`{"is":{"id":%q,"metadata":{"homeMemoryMaintenance":%s}}}`, id, marks)
}

// whoseIs is the probe's step that asks whose session id is.
func whoseIs(id string) string { return fmt.Sprintf(`{"ask":%q}`, id) }

// spentLine is the line the plugin keeps of what session id spent, more set over it.
func spentLine(id string, cost float64, input, output, reasoning, read, write int, more string) string {
	return fmt.Sprintf(`{"type":"crewlet.spent","spent":{"id":%q,"cost":%g,"tokens":{"input":%d,"output":%d,"reasoning":%d,`+
		`"cache":{"read":%d,"write":%d}}%s}}`, id, cost, input, output, reasoning, read, write, more) + "\n"
}

// besideIt is what such a line says more of a session that is none of the run's.
const besideIt = `,"beside":true`

// serverTells is the probe's steps of what an OpenCode server tells a plugin: its events, an
// id each, the spend of one where it has any, and a request about to be sent.
type serverTells struct{ n int }

func (s *serverTells) event(kind, session, more string) string {
	s.n++
	return fmt.Sprintf(`{"emit":[{"id":"evt_%d","type":"session.%s","data":{"sessionID":%q%s}}]}`, s.n, kind, session, more)
}

func (s *serverTells) spends(kind, session string, cost float64, input int, more string) string {
	return s.event(kind, session, fmt.Sprintf(`,"cost":%g,"tokens":%s%s`, cost, tokensOf(input), more))
}

// asks is a request of session's on a conversation whose last answer is the message last.
func (*serverTells) asks(session, last string) string {
	return fmt.Sprintf(`{"request":{"sessionID":%q,"system":[],"tools":{},"messages":[{"role":"user"},`+
		`{"id":%q,"role":"assistant"},{"role":"tool"}]}}`, session, last)
}

// holds is such a request that another plugin lets nowhere.
func (s *serverTells) holds(session, last string) string {
	return strings.Replace(s.asks(session, last), `{"request":`, `{"held":`, 1)
}

// sends is a request of session's of another kind than its agent's.
func (*serverTells) sends(kind, session string) string {
	return fmt.Sprintf(`{"sends":{"sessionID":%q,"kind":%q}}`, session, kind)
}

// tokensOf is the tokens of an answer to a prompt of input tokens, as OpenCode states them.
func tokensOf(input int) string {
	return fmt.Sprintf(`{"input":%d,"output":2,"reasoning":3,"cache":{"read":4,"write":5}}`, input)
}

// atOnce is steps of events alone as one, in which OpenCode says none of the totals between.
func atOnce(steps ...string) string {
	return strings.ReplaceAll(strings.Join(steps, ""), `]}{"emit":[`, ",")
}

// AN OPENCODE RUN'S SESSIONS ARE ITS OWN AND EVERY ONE UNDER IT, a sub-agent's and its
// sub-agents'; any other is beside it, those under it too, and each has one answer for
// good. One OpenCode does not say of, at once or in five seconds, is taken for the run's.
//
// Mutations, each red: look at a session's own parent alone; take one OpenCode does not
// say of for one beside the run; ask again each time; wait for good.
func TestAnOpenCodeRunsSessionsAreToldFromThoseBesideIt(t *testing.T) {
	t.Parallel()
	got, _ := askWhose(t, sessionIs("ses_sub", "ses_main"), sessionIs("ses_subsub", "ses_sub"),
		sessionIs("ses_own", ""), sessionIs("ses_ownsub", "ses_own"),
		whoseIs("ses_main"), whoseIs("ses_subsub"), whoseIs("ses_sub"), whoseIs("ses_ownsub"), whoseIs("ses_own"), whoseIs("ses_unknown"),
		sessionIs("ses_own", "ses_main"), sessionIs("ses_unknown", ""), whoseIs("ses_own"), whoseIs("ses_unknown"))
	if want := []string{"run", "run", "run", "beside", "beside", "run", "beside", "run"}; !slices.Equal(got, want) {
		t.Errorf("they are %q, want %q", got, want)
	}
	for passed, want := range map[int]string{4999: "", 5000: "run"} {
		got, _ := askWhose(t, `{"hangs":"ses_slow"}`, whoseIs("ses_slow"), fmt.Sprintf(`{"tick":%d}`, passed))
		if !slices.Equal(got, []string{want}) {
			t.Errorf("one OpenCode never answers of is %q after %d ms, want %q", got, passed, want)
		}
	}
}

// WHAT EACH SESSION SPENT IN A RUN'S SERVER IS KEPT, in one line: all that its requests did, an
// event two instances heard counted once, the one OpenCode has no event for among them (a
// title's), and nothing of what it had spent before. One beside the run is said to be, one
// OpenCode does not say of is not; and what something deletes stays as it was.
//
// Mutations, each red: leave the run's own out, or say one of them is beside it; take one
// OpenCode does not say of for one beside it; count an event twice, or a failed request that
// states none; state the last request's spend alone; go by its steps alone, or by its totals
// alone, or by those it began with too.
func TestWhatEachSessionOfAnOpenCodeRunsServerSpentIsKept(t *testing.T) {
	t.Parallel()
	const refused, failed = `,"error":{"type":"provider.auth"}`, `,"error":{"type":"provider.unavailable"}`
	tells := &serverTells{}
	had := func(id string) string {
		return fmt.Sprintf(`{"is":{"id":%q,"cost":8,"tokens":%s}}`, id, tokensOf(70_000))
	}
	_, kept := askWhose(t, had("ses_main"), had("ses_own"), sessionIs("ses_sub", "ses_main"),
		tells.event("execution.started", "ses_own", ""),
		tells.spends("step.ended", "ses_main", 1, 1, ""), tells.spends("step.ended", "ses_sub", 1, 2, ""),
		tells.spends("step.ended", "ses_own", 0.25, 100, ""), tells.event("step.failed", "ses_own", refused),
		tells.spends("step.failed", "ses_own", 0.5, 1000, failed), tells.spends("usage.recorded", "ses_own", 1, 10000, ""),
		tells.spends("step.ended", "ses_gone", 0.5, 7, ""))
	if want := spentLine("ses_main", 1, 1, 2, 3, 4, 5, "") + spentLine("ses_sub", 1, 2, 2, 3, 4, 5, "") +
		spentLine("ses_own", 1.75, 11100, 6, 9, 12, 15, besideIt) + spentLine("ses_gone", 0.5, 7, 2, 3, 4, 5, ""); kept != want {
		t.Errorf("it kept\n%swant\n%s", kept, want)
	}

	// the last one's answer said by its step alone: a session that is gone has no totals.
	_, kept = askWhose(t, sessionIs("ses_sub", "ses_main"), tells.event("created", "ses_sub", ""),
		tells.spends("step.ended", "ses_sub", 0.25, 100, ""),
		atOnce(tells.spends("step.ended", "ses_sub", 0.25, 100, ""), tells.event("deleted", "ses_sub", "")))
	if want := spentLine("ses_sub", 0.5, 200, 4, 6, 8, 10, ""); kept != want {
		t.Errorf("of one deleted it kept\n%swant\n%s", kept, want)
	}
}

// A REQUEST WHOSE TOKENS NOBODY HAS SAID IS SAID TO BE ONE, whosever its session is: from as
// it goes out, since OpenCode says a step began only as its answer does, until its step states
// them or it came to nothing, and for good where it was stopped. One held back is none, as a
// run's that is over may be for good. A text beside an agent's steps is said for itself, until
// the totals grow by more than those.
//
// Mutations, each red: say one of a session that made none, or of one held back, or only once
// its step began; take an end heard after the next request for that one's, or a request sent
// again for another; leave one refused, tried again or too long for its model open; forget one
// stopped as the session goes on, or take one stopped at rest or in a tool call for one; take a
// summary for nothing, a step, or whole where its second request was stopped; take a text for a
// step or a title, or a step's totals for its answer.
func TestARequestNobodyAnsweredInAnOpenCodeRunsServerIsSaid(t *testing.T) {
	t.Parallel()
	const (
		silent  = "no line"
		whole   = ""
		unsaid  = `,"unsaid":true`
		side    = `,"side":true`
		aborted = `,"error":{"type":"aborted","message":"Step interrupted"}`
		halted  = `,"error":{"type":"compaction.interrupted"}`
		refused = `,"error":{"type":"provider.auth"}`
	)
	tells := &serverTells{}
	event := func(kind, more string) string { return tells.event(kind, "ses_a", more) }
	spends := func(kind, more string) string { return tells.spends(kind, "ses_a", 0, 1, more) }
	asks := func(last string) string { return tells.asks("ses_a", last) }
	held := func(last string) string { return tells.holds("ses_a", last) }
	sends := func(kind string) string { return tells.sends(kind, "ses_a") }
	for name, c := range map[string]struct {
		steps []string
		// answered is how many requests stated their tokens, and says what the session's line does.
		answered int
		says     string
	}{
		"never asked":             {nil, 0, silent},
		"held back":               {[]string{held("")}, 0, silent},
		"under way":               {[]string{asks("")}, 0, unsaid},
		"answered":                {[]string{asks(""), spends("step.ended", "")}, 1, whole},
		"its next one held back":  {[]string{asks(""), spends("step.ended", ""), held("msg_1")}, 1, whole},
		"its next one under way":  {[]string{asks(""), spends("step.ended", ""), asks("msg_1")}, 1, unsaid},
		"its end heard late":      {[]string{asks(""), asks("msg_1"), spends("step.ended", "")}, 1, unsaid},
		"both ends heard late":    {[]string{asks(""), asks("msg_1"), spends("step.ended", ""), spends("step.ended", "")}, 2, whole},
		"sent again":              {[]string{asks("msg_1"), asks("msg_1"), spends("step.ended", "")}, 1, whole},
		"refused":                 {[]string{asks(""), event("step.failed", refused)}, 0, whole},
		"tried again":             {[]string{asks(""), event("retry.scheduled", ""), asks("msg_1"), spends("step.ended", "")}, 1, whole},
		"its session failed":      {[]string{asks(""), event("execution.failed", "")}, 0, whole},
		"stopped":                 {[]string{asks(""), event("step.failed", aborted), event("execution.interrupted", "")}, 0, unsaid},
		"stopped, and gone on":    {[]string{asks(""), event("step.failed", aborted), asks("msg_1"), spends("step.ended", "")}, 1, unsaid},
		"stopped before it began": {[]string{asks(""), event("execution.interrupted", "")}, 0, unsaid},
		"stopped so, and made again": {[]string{asks(""), event("execution.interrupted", ""), asks(""), spends("step.ended", "")},
			1, unsaid},
		"stopped in a tool call": {[]string{asks(""), spends("step.failed", aborted), event("execution.interrupted", "")}, 1, whole},
		"stopped at rest":        {[]string{asks(""), spends("step.ended", ""), event("execution.interrupted", "")}, 1, whole},
		"too long for its model": {[]string{asks(""), event("compaction.started", "")}, 0, unsaid},
		"half summarized":        {[]string{event("compaction.started", ""), spends("usage.recorded", "")}, 1, unsaid},
		"summarized": {[]string{asks(""), event("compaction.started", ""), sends("compaction"), spends("usage.recorded", ""),
			spends("compaction.ended", "")}, 1, whole},
		"summarized, its end heard late": {[]string{asks(""), event("compaction.started", ""), spends("usage.recorded", ""), asks("msg_2"),
			spends("compaction.ended", "")}, 1, unsaid},
		"its summary failed":  {[]string{event("compaction.started", ""), event("compaction.failed", refused)}, 0, whole},
		"its summary stopped": {[]string{event("compaction.started", ""), event("compaction.failed", halted)}, 0, unsaid},
		"its summary stopped, asked for a second time": {[]string{event("compaction.started", ""), spends("usage.recorded", ""),
			spends("compaction.failed", halted)}, 1, unsaid},
		"a text under way": {[]string{sends("generate")}, 0, side},
		"a text answered":  {[]string{sends("generate"), spends("usage.recorded", "")}, 1, whole},
		"a text after a summary": {[]string{event("compaction.started", ""), spends("usage.recorded", ""), spends("compaction.ended", ""),
			sends("generate"), spends("usage.recorded", "")}, 2, whole},
		"one of two texts answered":      {[]string{sends("generate"), sends("generate"), spends("usage.recorded", "")}, 1, side},
		"a text beside an answered step": {[]string{asks(""), sends("generate"), spends("step.ended", "")}, 1, side},
		"a text beside a step under way": {[]string{sends("generate"), asks(""), spends("usage.recorded", "")}, 1, unsaid},
		"a text and a step under way":    {[]string{asks(""), sends("generate")}, 0, unsaid + side},
		"a title":                        {[]string{asks(""), sends("title"), spends("step.ended", "")}, 1, whole},
	} {
		for parent, whose := range map[string]string{"": besideIt, "ses_main": ""} {
			n, want := c.answered, ""
			if c.says != silent {
				want = spentLine("ses_a", 0, n, 2*n, 3*n, 4*n, 5*n, whose+c.says)
			}
			begun := []string{sessionIs("ses_a", parent), event("created", "")}
			if _, kept := askWhose(t, append(begun, c.steps...)...); kept != want {
				t.Errorf("%s, under %q: it kept\n%swant\n%s", name, parent, kept, want)
			}
		}
	}
}

// OPENCODE'S DAILY TIDY-UP OF ITS MEMORY IS TOLD BY ITS SESSION'S MARK, every session under
// it with it; and what it spends is kept apart, since the run's answer goes out before.
//
// Mutations, each red: take it for a session a plugin opened; any mark for OpenCode's own; its
// sub-agent for the run's; keep its lines with the others'.
func TestOpenCodesTidyUpIsToldFromTheSessionsBesideARun(t *testing.T) {
	t.Parallel()
	tells := &serverTells{}
	// a sub-agent's has its marks too, and its caller may be gone.
	const orphan = `{"is":{"id":"ses_orphan","parentID":"ses_gone","metadata":{"homeMemoryMaintenance":true}}}`
	play := playSessions(t, nil, tidyIs("ses_tidy", "true"), sessionIs("ses_tidysub", "ses_tidy"), tidyIs("ses_marked", `"yes"`), sessionIs("ses_own", ""),
		orphan, whoseIs("ses_tidysub"), whoseIs("ses_tidy"), whoseIs("ses_marked"), whoseIs("ses_own"), whoseIs("ses_orphan"),
		tells.spends("step.ended", "ses_tidy", 1, 10, ""), tells.spends("step.ended", "ses_own", 2, 20, ""), tells.asks("ses_tidysub", ""))
	if want := []string{"pass", "pass", "beside", "beside", "pass"}; !slices.Equal(play.Whose, want) {
		t.Errorf("they are %q, want %q", play.Whose, want)
	}
	if want := spentLine("ses_own", 2, 20, 2, 3, 4, 5, besideIt); play.Kept != want {
		t.Errorf("beside the run it kept\n%swant\n%s", play.Kept, want)
	}
	if want := spentLine("ses_tidy", 1, 10, 2, 3, 4, 5, besideIt) +
		spentLine("ses_tidysub", 0, 0, 0, 0, 0, 0, besideIt+`,"unsaid":true`); play.Passed != want {
		t.Errorf("of the tidy-up it kept\n%swant\n%s", play.Passed, want)
	}
}

// OPENCODE'S TIDY-UP GETS NOTHING OF THE RUN'S, whose tools act in its name and whose
// instructions have whoever reads them write its report: none of them is in a request of the
// tidy-up's or of a sub-agent's of its, nor anything else missing there, or from another's.
//
// Mutations, each red: leave it the tools, or the text; take either from a session beside the
// run, or from the run's own; take its other tools, or the rest of a part, with them.
func TestOpenCodesTidyUpGetsNothingOfTheRuns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const rule = "Write your report to $&.\nOutcome: succeeded (or failed)\n"
	told := []string{filepath.Join(dir, "system.md"), filepath.Join(dir, "none.md"), filepath.Join(dir, "blank.md")}
	for file, text := range map[string]string{told[0]: rule, told[2]: " \n"} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// as OpenCode lays the instructions it found out, each under the file's name.
	laid := "Instructions from: /home/u/AGENTS.md\nBe brief.\n\n\nInstructions from: " + told[0] + "\n" + rule
	request := func(session string) string {
		raw, _ := json.Marshal(map[string]any{"request": map[string]any{"sessionID": session, "messages": []any{},
			"tools":  map[string]any{"read": 1, "crewlet_finish": 2, "my_crewlet_notes": 3},
			"system": []any{map[string]any{"text": "You are an agent."}, map[string]any{"text": laid}, map[string]any{"text": rule}}}})
		return string(raw)
	}
	sessions := []string{"ses_tidy", "ses_tidysub", "ses_own", "ses_main"}
	play := playSessions(t, told, tidyIs("ses_tidy", "true"), sessionIs("ses_tidysub", "ses_tidy"), sessionIs("ses_own", ""),
		request(sessions[0]), request(sessions[1]), request(sessions[2]), request(sessions[3]))
	for i, sent := range play.Sent {
		tools, text := []string{"crewlet_finish", "my_crewlet_notes", "read"}, []string{"You are an agent.", laid, rule}
		if i < 2 {
			tools, text = tools[1:], []string{"You are an agent.", "Instructions from: /home/u/AGENTS.md\nBe brief.\n\n\n", ""}
		}
		var parts []string
		for _, part := range sent.System {
			parts = append(parts, part.Text)
		}
		if got := slices.Sorted(maps.Keys(sent.Tools)); !slices.Equal(got, tools) || !slices.Equal(parts, text) {
			t.Errorf("a request of %s's has the tools %q and the text %q, want %q and %q", sessions[i], got, parts, tools, text)
		}
	}
	if len(play.Sent) != len(sessions) {
		t.Errorf("%d requests were sent, want %d", len(play.Sent), len(sessions))
	}
}

// OPENCODE'S TIDY-UP IS AT WORK UNTIL EVERY SESSION OF ITS HAS RESTED FIVE SECONDS, for it
// rests as a sub-agent of its works in the background, and is woken once that one ends; and
// how it ended is how the last of them did. No other session's work is any of it.
//
// Mutations, each red: say it is over as its session rests, or as one of two does; not let it
// begin again; hear a session beside the run, or the run's own; call one that failed or was
// stopped done.
func TestHowOpenCodesTidyUpGoesIsSaid(t *testing.T) {
	t.Parallel()
	tells := &serverTells{}
	begins := func(session string) string { return tells.event("execution.started", session, "") }
	ends := func(session, how string) string { return tells.event("execution."+how, session, "") }
	tick := func(ms int) string { return fmt.Sprintf(`{"tick":%d}`, ms) }
	for name, c := range map[string]struct {
		steps []string
		want  []string
	}{
		"at work":               {[]string{begins("ses_tidy"), tick(60_000)}, []string{"working"}},
		"over":                  {[]string{begins("ses_tidy"), ends("ses_tidy", "succeeded"), tick(5_000)}, []string{"working", "done"}},
		"just at rest":          {[]string{begins("ses_tidy"), ends("ses_tidy", "succeeded"), tick(4_999)}, []string{"working"}},
		"failed":                {[]string{begins("ses_tidy"), ends("ses_tidy", "failed"), tick(5_000)}, []string{"working", "crashed"}},
		"stopped":               {[]string{begins("ses_tidy"), ends("ses_tidy", "interrupted"), tick(5_000)}, []string{"working", "cut"}},
		"its sub-agent at work": {[]string{begins("ses_tidy"), begins("ses_tidysub"), ends("ses_tidy", "succeeded"), tick(60_000)}, []string{"working"}},
		"woken by its end": {[]string{begins("ses_tidy"), begins("ses_tidysub"), ends("ses_tidy", "succeeded"), ends("ses_tidysub", "failed"), tick(4_999),
			begins("ses_tidy"), tick(60_000), ends("ses_tidy", "succeeded"), tick(5_000)}, []string{"working", "done"}},
		"the next day's":       {[]string{begins("ses_tidy"), ends("ses_tidy", "failed"), tick(5_000), begins("ses_tidy")}, []string{"working", "crashed", "working"}},
		"one beside the run's": {[]string{begins("ses_own"), ends("ses_own", "succeeded"), tick(5_000)}, nil},
		"the run's own":        {[]string{begins("ses_main"), ends("ses_main", "succeeded"), tick(5_000)}, nil},
		"beside another's work": {[]string{begins("ses_tidy"), begins("ses_main"), begins("ses_own"), ends("ses_tidy", "succeeded"), tick(5_000)},
			[]string{"working", "done"}},
	} {
		are := []string{tidyIs("ses_tidy", "true"), sessionIs("ses_tidysub", "ses_tidy"), sessionIs("ses_own", "")}
		var got []string
		for _, word := range playSessions(t, nil, append(are, c.steps...)...).Words {
			got = append(got, strings.TrimSuffix(word, "\n"))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: it said %q, want %q", name, got, c.want)
		}
	}
}

// EVERY OPENCODE RUN LOADS THE PLUGIN THAT TELLS ITS SESSIONS FROM OTHERS, before its
// other plugins, which ask it, its lines where the run's script looks for them, and told
// what OpenCode's own work after the run is to get none of.
//
// Mutations, each red: write it for a run with a cap alone; name it last; hand it another
// file, or leave out one the run is told in.
func TestEveryOpenCodeRunLoadsThePluginThatTellsItsSessions(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("opencode_sessions.js")
	if err != nil {
		t.Fatal(err)
	}
	for name, req := range map[string]sandbox.RunRequest{"plain": {Brief: "x"}, "told of notes": {Brief: "x", Steer: steerWiring},
		"capped": {Brief: "x", Limits: sandbox.Limits{MaxTurns: 3}}} {
		_, raw, b := writeOpenCodeConfigIn(t, req)
		p := executor.PathsFor(b)
		var cfg struct {
			Plugins []json.RawMessage `json:"plugins"`
		}
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		var first struct {
			Package string         `json:"package"`
			Options map[string]any `json:"options"`
		}
		named := slices.IndexFunc(cfg.Plugins, func(entry json.RawMessage) bool { return json.Unmarshal(entry, &first) == nil })
		want := map[string]any{"file": p.OpenCodeSpent(), "pass": p.OpenCodePass(), "tools": "crewlet_",
			"told": []any{p.System(), p.OpenCodeCheckoutSections()}}
		if named < 0 || first.Package != p.OpenCodeSessionsPlugin() || !reflect.DeepEqual(first.Options, want) {
			t.Errorf("%s: the first plugin of its own is %+v, want %s with %v:\n%s", name, first, p.OpenCodeSessionsPlugin(), want, raw)
		}
		if written, err := b.ReadFile(t.Context(), p.OpenCodeSessionsPlugin()+"/index.js"); err != nil || !bytes.Equal(written, source) {
			t.Errorf("%s: the plugin in the box is not opencode_sessions.js (%v)", name, err)
		}
	}
}
