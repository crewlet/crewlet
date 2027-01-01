package executor_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// probeCount runs the count plugin under node with options (JSON) and the
// server's events (JSON), answering what the record it names holds.
func probeCount(t *testing.T, options, events string) string {
	t.Helper()
	node := nodeForNotes(t)
	cmd := exec.CommandContext(t.Context(), node, "opencode_count_probe.mjs", "opencode_count.js", options, events) //nolint:gosec // the probe under test
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the probe: %v\n%s", err, out)
	}
	var got struct {
		File string `json:"file"`
	}
	if err = json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the probe's report: %v\n%s", err, out)
	}
	return got.File
}

// AN OPENCODE COUNT PLUGIN COUNTS EACH ANSWERED REQUEST AND KEEPS A COUNTER,
// NEVER A RECORD: driven under node with the events OpenCode's server hands it,
// it keeps one line, {"started":true,"requests":N,"undecided":0}, written as it
// loads and rewritten whole on each `session.usage.updated`, every session's,
// holding no word the events carry, one line after 502 requests as after two;
// any other event counts nothing; and a plugin handed no file writes nowhere.
//
// Mutation: count another event, append a line a request, write no line as it
// loads, or write where no file is named, and a check goes red.
func TestAnOpenCodeCountPluginCountsEachAnsweredRequestInACounter(t *testing.T) {
	t.Parallel()
	counter := func(n int) string { return fmt.Sprintf(`{"started":true,"requests":%d,"undecided":0}`+"\n", n) }
	usage := func(session string) string {
		return `{"type":"session.usage.updated","data":{"sessionID":"` + session + `","text":"a word of the session's"}}`
	}
	events := `[{"type":"session.step.started","data":{"sessionID":"ses_a"}},` + usage("ses_a") + `,` +
		`{"type":"session.retry.scheduled","data":{"sessionID":"ses_a"}},` + usage("ses_b") + `]`
	options := func() string {
		raw, _ := json.Marshal(map[string]string{"file": filepath.Join(t.TempDir(), "count.json")})
		return string(raw)
	}
	if got := probeCount(t, options(), events); got != counter(2) {
		t.Errorf("the counter holds %q after two answered requests", got)
	}
	many := make([]string, 502)
	for i := range many {
		many[i] = usage("ses_c")
	}
	if got := probeCount(t, options(), "["+strings.Join(many, ",")+"]"); got != counter(502) {
		t.Errorf("after 502 the counter holds %q, want 502 in one line", got)
	}
	if got := probeCount(t, options(), `[]`); got != counter(0) {
		t.Errorf("a plugin loaded with no request yet holds %q, want its counter started at 0", got)
	}
	if got := probeCount(t, `{}`, events); got != "" {
		t.Errorf("a plugin handed no file recorded %q", got)
	}
}

// AN OPENCODE COUNT PLUGIN THAT CANNOT WRITE ITS COUNTER ENDS THE SERVER, saying
// so and marking it beside the counter for the run's script: a count it
// cannot keep would let the run go on uncounted.
//
// Mutation: swallow the failed write, or leave no mark, and a check goes red.
func TestAnOpenCodeCountPluginThatCannotWriteEndsTheServer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "count.json.next"), 0o700); err != nil {
		t.Fatal(err)
	}
	options, _ := json.Marshal(map[string]string{"file": filepath.Join(dir, "count.json")})
	cmd := exec.CommandContext(t.Context(), nodeForNotes(t), "opencode_count_probe.mjs", "opencode_count.js", //nolint:gosec // the probe under test
		string(options), `[]`)
	out, err := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); err == nil || code != 2 || !strings.Contains(string(out), "could not be written") {
		t.Fatalf("a plugin that cannot write its counter left its server exiting %d (%v): %s", code, err, out)
	}
	if mark, err := os.ReadFile(filepath.Join(dir, "count.json.lost")); err != nil ||
		!strings.Contains(string(mark), "could not be written") {
		t.Errorf("the plugin left no mark beside its counter for the run's script (%v): %q", err, mark)
	}
}

// A RUN WITH NO CAP GOES ON WHERE ITS COUNT CANNOT BE WRITTEN: nothing is judged
// on it, so a full disk costs the count, never the run, and no mark is left for
// the script to fail it on.
//
// Mutation: end the server whatever the cap, or leave the mark, and it goes red.
func TestAnUncappedOpenCodeRunOutlivesACountItCannotWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "count.json.next"), 0o700); err != nil {
		t.Fatal(err)
	}
	options, _ := json.Marshal(map[string]any{"file": filepath.Join(dir, "count.json"), "capped": false})
	out, err := exec.CommandContext(t.Context(), nodeForNotes(t), "opencode_count_probe.mjs", "opencode_count.js", //nolint:gosec // the probe under test
		string(options), `[{"type":"session.usage.updated"},{"type":"session.usage.updated"}]`).CombinedOutput()
	if err != nil || strings.Count(string(out), "could not be written") != 1 {
		t.Errorf("an uncapped run's server ended %v, saying %q; want it to go on, saying so once", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "count.json.lost")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an uncapped run left the mark that fails one (%v)", err)
	}
}

// AN OPENCODE SERVER'S INSTANCES KEEP ONE COUNT: a server running several
// instances sets the plugin up once for each, maybe from the module evaluated
// again, and each subscription hears its own location's events. Every
// answered request is counted once in the one counter: one instance's count
// never overwrites another's, and a second delivery of one event, as two
// instances of one location both hear it, is dropped by its id. An event
// without an id is counted by each subscription that hears it: an overcount,
// which can only end a capped run early.
//
// Mutation: keep a count per instance, or drop no copy by its id, and a
// check goes red.
func TestAnOpenCodeServersInstancesKeepOneCount(t *testing.T) {
	t.Parallel()
	counter := func(n int) string { return fmt.Sprintf(`{"started":true,"requests":%d,"undecided":0}`+"\n", n) }
	usage := func(id string) string {
		if id == "" {
			return `{"type":"session.usage.updated","data":{"sessionID":"ses_a"}}`
		}
		return `{"id":"` + id + `","type":"session.usage.updated","data":{"sessionID":"ses_a"}}`
	}
	list := func(events ...string) string { return "[" + strings.Join(events, ",") + "]" }
	options := func() string {
		raw, _ := json.Marshal(map[string]string{"file": filepath.Join(t.TempDir(), "count.json")})
		return string(raw)
	}
	for _, c := range []struct {
		name, instances string
		want            int
	}{
		{"two locations, each its own requests",
			"[" + list(usage("evt_a1"), usage("evt_a2")) + "," + list(usage("evt_b1"), usage("evt_b2"), usage("evt_b3")) + "]", 5},
		{"one location heard by two instances",
			"[" + list(usage("evt_1"), usage("evt_2"), usage("evt_3")) + "," + list(usage("evt_1"), usage("evt_2"), usage("evt_3")) + "]", 3},
		{"events without an id, heard twice",
			"[" + list(usage(""), usage("")) + "," + list(usage(""), usage("")) + "]", 4},
	} {
		if got := probeCount(t, options(), c.instances); got != counter(c.want) {
			t.Errorf("%s: the counter holds %q, want %d", c.name, got, c.want)
		}
	}
}

// AN OPENCODE COMPACTION'S SUMMARY IS NO STEP: the usage its session updates
// between the compaction's start and its end, a refused summary's second attempt
// included, is spend, while a step beside it in another session still counts, and
// so does each of the session's own once it has ended, failed, or stepped again
// without either heard. Two instances that both hear it count as one does.
//
// Mutation: count what a compacting session updates, hold back another
// session's, never leave the compaction, or take a second delivery of its start
// for a new one, and a check goes red.
func TestAnOpenCodeCompactionIsNoStep(t *testing.T) {
	t.Parallel()
	const step, usage = "step.started", "usage.updated"
	const start, end, fail = "compaction.started", "compaction.ended", "compaction.failed"
	stream := func(events ...string) string {
		out := make([]string, len(events))
		for i, ev := range events {
			session, kind, _ := strings.Cut(ev, " ")
			out[i] = fmt.Sprintf(`{"id":"evt_%d","type":"session.%s","data":{"sessionID":"ses_%s"}}`, i, kind, session)
		}
		return "[" + strings.Join(out, ",") + "]"
	}
	compacted := stream("a "+step, "a "+usage, "a "+start, "a "+usage, "a "+usage, "a "+end, "a "+step, "a "+usage)
	for _, c := range []struct {
		name, events string
		want         int
	}{
		{"a compaction of two attempts between two steps", compacted, 2},
		{"one that ended, no step's start heard after it", stream("a "+start, "a "+usage, "a "+end, "a "+usage), 1},
		{"one that failed", stream("a "+usage, "a "+start, "a "+usage, "a "+fail, "a "+usage), 2},
		{"another session's steps beside it", stream("a "+start, "b "+usage, "a "+usage, "b "+usage, "a "+end), 2},
		{"its end never heard", stream("a "+start, "a "+usage, "a "+step, "a "+usage), 1},
		{"heard by two instances", "[" + compacted + "," + compacted + "]", 2},
		{"its start heard again once it ended", "[" + stream("a "+start, "a "+usage, "a "+end) + "," +
			stream("a "+start, "b "+usage, "b "+usage, "a "+usage) + "]", 1},
	} {
		options, _ := json.Marshal(map[string]string{"file": filepath.Join(t.TempDir(), "count.json")})
		if got, want := probeCount(t, string(options), c.events), fmt.Sprintf(`{"started":true,"requests":%d,"undecided":0}`+"\n", c.want); got != want {
			t.Errorf("%s: the counter holds %q, want %q", c.name, got, want)
		}
	}
}

// ANY SESSION'S USE OF THE WEB IS MARKED, A SUBAGENT'S TOO, which the run's own stream leaves out: by each of
// OpenCode's tools for it and by Code Mode's `fetch`, as each driven release's server says a call (recorded with its
// stream, testdata/opencode/<release>/web). No other call marks it, nor what else Code Mode calls.
//
// Mutations, each red: hear no `fetch` of Code Mode's; hear no tool by its name; mark at any call, or at any of
// Code Mode's.
func TestAnOpenCodeRunsUseOfTheWebIsMarked(t *testing.T) {
	t.Parallel()
	for release, webs := range map[string][]string{"2.3.2": {"execute", "webfetch", "websearch"}, "2.7.0": {"execute", "websearch"}} {
		at := "testdata/opencode/" + release + "/web/subagent."
		stream, events := readAtPath(t, at+"stream.jsonl"), readAtPath(t, at+"events.jsonl")
		for _, mark := range []string{`"tool":"websearch"`, `"tool":"webfetch"`, `"tool":"fetch"`} {
			if strings.Contains(stream, mark) {
				t.Errorf("%s: the run's own stream says %s, so it proves nothing of a subagent's", release, mark)
			}
		}
		calls, tools := map[string][]string{}, map[string]string{} // the events of each call, and its tool
		for line := range strings.Lines(events) {
			var event struct {
				Data struct{ ID, Name string }
			}
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			calls[event.Data.ID] = append(calls[event.Data.ID], line)
			if event.Data.Name != "" {
				tools[event.Data.ID] = event.Data.Name
			}
		}
		var marked []string
		for id, lines := range calls {
			dir := t.TempDir()
			options, _ := json.Marshal(map[string]string{"file": filepath.Join(dir, "count.json"), "web": filepath.Join(dir, "web")})
			probeCount(t, string(options), "["+strings.Join(lines, ",")+"]")
			if _, err := os.Stat(filepath.Join(dir, "web")); err == nil {
				marked = append(marked, tools[id])
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		}
		if slices.Sort(marked); !slices.Equal(marked, webs) || len(calls) != len(webs)+2 { // the subagent's own and a shell's
			t.Errorf("%s: of %d calls those of %q are marked as reading the web, want %q", release, len(calls), marked, webs)
		}
	}
}

// readAtPath is the file at path.
func readAtPath(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path) //nolint:gosec // a fixture
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
