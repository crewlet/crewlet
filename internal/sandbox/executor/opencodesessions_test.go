package executor_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// askWhose plays steps, each a JSON object, over the sessions plugin in a run whose
// session is ses_main (opencode_sessions_probe.mjs): whose each session asked about is, ""
// where nothing was said yet, and the lines it keeps in the end.
func askWhose(t *testing.T, steps ...string) ([]string, string) {
	t.Helper()
	options, _ := json.Marshal(map[string]string{"file": filepath.Join(t.TempDir(), "spent")})
	play := "[" + strings.Join(steps, ",") + "]"
	cmd := exec.CommandContext(t.Context(), nodeForNotes(t), "opencode_sessions_probe.mjs", string(options), play) //nolint:gosec // the probe under test
	cmd.Env = append(os.Environ(), "CREWLET_RUN_SESSION=ses_main")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the probe: %v\n%s", err, out)
	}
	var got struct {
		Whose []string `json:"whose"`
		Kept  string   `json:"kept"`
	}
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the probe's report: %v\n%s", err, out)
	}
	return got.Whose, got.Kept
}

// sessionIs is the probe's step that has OpenCode answer of session id, under parent where
// one is named.
func sessionIs(id, parent string) string {
	if parent == "" {
		return fmt.Sprintf(`{"is":{"id":%q}}`, id)
	}
	return fmt.Sprintf(`{"is":{"id":%q,"parentID":%q}}`, id, parent)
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

// EVERY OPENCODE RUN LOADS THE PLUGIN THAT TELLS ITS SESSIONS FROM OTHERS, before its
// other plugins, which ask it, its lines where the run's script looks for them.
//
// Mutations, each red: write it for a run with a cap alone; name it last; hand it another
// file.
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
			Package string            `json:"package"`
			Options map[string]string `json:"options"`
		}
		named := slices.IndexFunc(cfg.Plugins, func(entry json.RawMessage) bool { return json.Unmarshal(entry, &first) == nil })
		if named < 0 || first.Package != p.OpenCodeSessionsPlugin() || first.Options["file"] != p.OpenCodeSpent() {
			t.Errorf("%s: the first plugin of its own is %+v, want %s keeping its lines at %s:\n%s", name, first,
				p.OpenCodeSessionsPlugin(), p.OpenCodeSpent(), raw)
		}
		if written, err := b.ReadFile(t.Context(), p.OpenCodeSessionsPlugin()+"/index.js"); err != nil || !bytes.Equal(written, source) {
			t.Errorf("%s: the plugin in the box is not opencode_sessions.js (%v)", name, err)
		}
	}
}
