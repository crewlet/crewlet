//go:build unix

package executor

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// museSubagentRun is a measured run of testdata/muse/1.4.25/subagent (its
// measured.txt): its records and stream, the subagents it started, and what
// the stand-in model answered and served.
type museSubagentRun struct {
	name     string
	children int
	answered int
	in, out  int
}

var museSubagentRuns = []museSubagentRun{
	{name: "two", children: 2, answered: 14, in: 311105, out: 377},
	{name: "two-cap3", children: 2, answered: 12, in: 309078, out: 363},
	{name: "workflow", children: 1, answered: 9, in: 306045, out: 342},
}

const museSubagentSession = "0b5e0000-0000-4000-8000-0000000027a2"

// museSubagentFixture is testdata/muse/1.4.25/subagent/<name>, gunzipped where
// it is gzipped.
func museSubagentFixture(t *testing.T, name string) []byte {
	t.Helper()
	return museRecorded(t, "1.4.25/subagent/"+name)
}

// museRecorded is testdata/muse/<name>, gunzipped where it is gzipped.
func museRecorded(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "muse", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(name, ".gz") {
		return raw
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// museSubagentRecords is run's records by path in a box of paths p: the main
// thread's session.jsonl and each subagent's below it.
func museSubagentRecords(t *testing.T, p Paths, run museSubagentRun) map[string][]byte {
	t.Helper()
	dir := museSubagentDir(p)
	records := map[string][]byte{dir + "/session.jsonl": museSubagentFixture(t, run.name+".session.jsonl.gz")}
	for i := 1; i <= run.children; i++ {
		records[fmt.Sprintf("%s/subagent/01a2702%d-0000-7000-8000-000000000000/session.jsonl", dir, i)] =
			museSubagentFixture(t, fmt.Sprintf("%s.child%d.jsonl.gz", run.name, i))
	}
	return records
}

func museSubagentDir(p Paths) string { return p.MuseSessions() + "/2026/12/16/" + museSubagentSession }

// writeLines writes the first n lines of each record (all of them for n < 0).
func writeLines(t *testing.T, records map[string][]byte, n func(path string) int) {
	t.Helper()
	for path, body := range records {
		lines := bytes.SplitAfter(body, []byte("\n"))
		if k := n(path); k >= 0 {
			lines = lines[:min(k, len(lines))]
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, bytes.Join(lines, nil), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// museSubagentsCounted is run collected and counted live in a real box, its
// records holding earlier's lines as its harness started (a continued
// session's earlier run's), the rest written as it ran: the collection's
// decoder over the stream and what the script's parts added to it, and the
// live count off the pointer and the names the script wrote.
func museSubagentsCounted(t *testing.T, run museSubagentRun, earlierOf func(p Paths, records map[string][]byte) map[string]int) (*museEvents, sandbox.RequestCount) {
	t.Helper()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { box.Close(t.Context()) })
	p := PathsFor(box)
	if err := os.MkdirAll(p.WorkDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	records := museSubagentRecords(t, p, run)
	earlier := map[string]int{}
	if earlierOf != nil {
		earlier = earlierOf(p, records)
	}
	continued := "no"
	if len(earlier) > 0 {
		continued = "yes"
		writeLines(t, records, func(path string) int { return earlier[path] })
	}
	head := "s=" + museSubagentSession + "\nk=" + continued + "\n"
	childrenBefore, children := museChildUsage(p)
	tracesBefore, traces := museTraces(p)
	// THE LAUNCH'S COUNTS, carried to the end as the one script carries them.
	head += string(runSh(t, head+childrenBefore+tracesBefore+`printf 'mb=%s\n' "$mb"`+"\n"))
	writeLines(t, records, func(string) int { return -1 })

	main := museSubagentDir(p) + "/session.jsonl"
	if err := os.WriteFile(p.CountRecord(), []byte(main+"\n"+strconv.Itoa(earlier[main])+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runSh(t, unreadRecordShell+museChildrenNamed(p)+"musechildren "+shellword.Quote(museSubagentDir(p))+"\n")
	live, err := NewMuse().Count(sandbox.RunHandle{}).Read(t.Context(), box, sandbox.RequestCount{})
	if err != nil {
		t.Fatalf("the live count: %v", err)
	}

	added := recordsAdded(t, runSh(t, head+traces+children))
	return museDecoded(t, append(museSubagentFixture(t, run.name+".stream.jsonl"), added...)), live
}

// A MUSE RUN COUNTS EVERY SUBAGENT'S REQUESTS, a workflow's agents' too, live
// and at its collection by one rule, each record's traces: as many as the model
// answered in each measured run, where the main thread's record alone holds 3.
// The charge stays what the model served, each request charged once.
//
// Mutation: drop the children's traces from the script's grep or the decoder,
// or sum the main thread's record alone live, and a row counts 3.
func TestAMuseRunCountsEverySubagentsRequests(t *testing.T) {
	t.Parallel()
	for _, run := range museSubagentRuns {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			dec, live := museSubagentsCounted(t, run, nil)
			if dec.Requests() != run.answered || live.Requests != run.answered {
				t.Errorf("collection counts %d, live %+v; want the %d the model answered", dec.Requests(), live,
					run.answered)
			}
			res := dec.Result()
			if res.Turns != run.answered || !res.Success {
				t.Errorf("result turns %d, success %v (%q); want %d and a success", res.Turns, res.Success, res.Error,
					run.answered)
			}
			if res.SubagentGap != "" || res.SpendGap != "" {
				t.Errorf("a run whose subagents all ended is marked %q, spend %q", res.SubagentGap, res.SpendGap)
			}
			if in := res.InputTokens; in != run.in || res.OutputTokens != run.out {
				t.Errorf("charged %d in, %d out; want what the model served, %d and %d", in, res.OutputTokens,
					run.in, run.out)
			}
		})
	}
}

// A SUBAGENT'S EARLIER LINES COUNT NEITHER LIVE NOR AT COLLECTION: a continued
// session's records hold an earlier run's requests, which both counts leave
// out by the lines each record held as the run began, so the two agree.
//
// Mutation: name each record with no lines before it, or look the lines up
// apart from the collection's lookup, and the live count is past the
// collection's.
func TestAMuseSubagentsEarlierLinesCountNeitherLiveNorCollected(t *testing.T) {
	t.Parallel()
	run := museSubagentRuns[0]
	before := 0
	dec, live := museSubagentsCounted(t, run, func(_ Paths, records map[string][]byte) map[string]int {
		held := map[string]int{}
		for path, body := range records {
			lines := bytes.SplitAfter(body, []byte("\n"))
			held[path] = len(lines) / 2
			before += bytes.Count(bytes.Join(lines[:held[path]], nil), []byte(museTraceNeedle))
		}
		return held
	})
	if before == 0 {
		t.Fatal("the premise: the earlier lines hold no request")
	}
	if want := run.answered - before; dec.Requests() != want || live.Requests != want {
		t.Errorf("collection counts %d, live %+v; want the %d this run made", dec.Requests(), live, want)
	}
}

// A SUBAGENT'S RECORD IS COUNTED LIVE ONLY UNDER ITS RUN'S SESSION: the names
// the script writes, which the run can write too, are held to the main
// thread's session directory's subagent tree, every part of the path clean,
// and to a session.jsonl.
//
// Mutation: read any path the names give, or hold them to the sessions' root
// alone, and a row counts its file's request.
func TestAMuseSubagentRecordNamedOutsideItsSessionCountsNothing(t *testing.T) {
	t.Parallel()
	trace := museTrace(1) + "\n"
	b := sandbox.NewFakeSandbox("box-1")
	dir := museSubagentDir(PathsFor(b))
	for why, c := range map[string]struct {
		line string
		want int
	}{
		"its own":                    {"0 " + dir + "/subagent/t1/session.jsonl", 2},
		"another session's":          {"0 " + filepath.Dir(dir) + "/other/subagent/t1/session.jsonl", 1},
		"climbing out of the tree":   {"0 " + dir + "/subagent/../session.jsonl", 1},
		"staying in a part":          {"0 " + dir + "/subagent/./t1/session.jsonl", 1},
		"of another name":            {"0 " + dir + "/subagent/t1/other.jsonl", 1},
		"the subagent tree itself":   {"0 " + dir + "/subagent/session.jsonl", 1},
		"with no lines before it":    {dir + "/subagent/t1/session.jsonl", 1},
		"with a negative line count": {"-1 " + dir + "/subagent/t1/session.jsonl", 1},
	} {
		b := sandbox.NewFakeSandbox("box-1")
		p := PathsFor(b)
		b.Put(dir+"/session.jsonl", trace)
		b.Put(p.CountRecord(), dir+"/session.jsonl\n0\n")
		named := c.line[strings.LastIndex(c.line, " ")+1:]
		b.Put(named, trace)
		b.Put(filepath.Clean(named), trace)
		b.Put(p.MuseChildRecords(), c.line+"\n")
		got, err := NewMuse().Count(sandbox.RunHandle{}).Read(t.Context(), b, sandbox.RequestCount{})
		if err != nil || got.Requests != c.want {
			t.Errorf("a record named %s (%q) counts %+v (%v), want %d", why, c.line, got, err, c.want)
		}
	}
}

// A MUSE SUBAGENT WHOSE ANSWER CANNOT HAVE REACHED THE MAIN THREAD IS CUT: one
// whose records the script added end on no terminal (an end, a deadline or a
// kill cut it), or on a terminal after the main thread's last request, which
// Muse hands a finished child's result in, so the run's answer is not its
// whole work and its charge is short; a stream the script added no records to
// cannot say. Every measured child ended before the main's last request.
//
// Mutation: read a child's end off any terminal, skip the main's last request,
// or mark no gap where the mark is missing, and a row goes red.
func TestAMuseSubagentWhoseAnswerCannotHaveReachedTheMainIsCut(t *testing.T) {
	t.Parallel()
	run := museSubagentRuns[0]
	var requests [][]byte
	for _, line := range bytes.SplitAfter(museSubagentFixture(t, run.name+".session.jsonl.gz"), []byte("\n")) {
		if bytes.Contains(line, []byte(museTraceNeedle)) {
			requests = append(requests, slices.Concat([]byte(`{"payload_type":"`+museTraceEvent+`","line":`),
				bytes.TrimSpace(line), []byte("}\n")))
		}
	}
	stream := slices.Concat(append([][]byte{museSubagentFixture(t, run.name+".stream.jsonl")}, requests...)...)
	mark := []byte(`{"payload_type":"` + museChildMark + `"}` + "\n")
	first, whole := museSubagentFixture(t, run.name+".child1.jsonl.gz"), museSubagentFixture(t, run.name+".child2.jsonl.gz")
	var working []byte
	for _, line := range bytes.SplitAfter(whole, []byte("\n")) {
		if !bytes.Contains(line, []byte(museTerminalNeedle)) {
			working = append(working, line...)
		}
	}
	dec := museDecoded(t, slices.Concat(stream, mark, first, working))
	if spend, why := dec.spendGap(); dec.Result().SubagentGap != types.SubagentCut || spend != types.SpendCut ||
		why != types.SpendWhySubagentCut {
		t.Errorf("a run whose subagent had no terminal is marked %q, spend %q (%q); want both cut",
			dec.Result().SubagentGap, spend, why)
	}
	if res := museDecoded(t, slices.Concat(stream, mark, first, whole)).Result(); res.SubagentGap != "" {
		t.Errorf("a run whose subagents ended before its main's last request is marked %q", res.SubagentGap)
	}
	// ENDED AFTER THE MAIN'S LAST REQUEST: its answer was never handed over,
	// though every request it made was answered and charged.
	early := slices.Concat(museSubagentFixture(t, run.name+".stream.jsonl"), requests[0])
	late := museDecoded(t, slices.Concat(early, mark, first, whole))
	if spend, _ := late.spendGap(); late.Result().SubagentGap != types.SubagentCut || spend != "" {
		t.Errorf("a run whose subagents ended after its main's last request is marked %q, spend %q; want cut, "+
			"its charge whole", late.Result().SubagentGap, spend)
	}
	// WOKEN AGAIN after its terminal, a subagent works anew: its last record says.
	lines := bytes.SplitAfter(whole, []byte("\n"))
	again := slices.Concat(whole, lines[slices.IndexFunc(lines, func(l []byte) bool {
		return bytes.Contains(l, []byte(museTraceNeedle))
	})])
	if res := museDecoded(t, slices.Concat(stream, mark, first, again)).Result(); res.SubagentGap != types.SubagentCut {
		t.Errorf("a run whose subagent worked again after its terminal is marked %q, want cut", res.SubagentGap)
	}
	if res := museDecoded(t, stream).Result(); res.SubagentGap != types.SubagentUnknown {
		t.Errorf("a run whose script added no records is marked %q, want unknown", res.SubagentGap)
	}
}

// A SUBAGENT'S TRACE PAST THE READ BOUND STILL COUNTS at its collection, as a
// main thread's does: its kind is at an end of the line.
//
// Mutation: drop the case of a long subagent line that shows the trace.
func TestAMuseSubagentsLongTraceStillCounts(t *testing.T) {
	t.Parallel()
	const bound = 4 << 10
	long := strings.Replace(museTrace(1), `"base_instructions":"b"`,
		`"base_instructions":"`+strings.Repeat("x", 3*bound)+`"`, 1)
	stream := `{"payload_type":"` + museChildMark + `"}` + "\n" + long + "\n"
	dec := &museEvents{}
	if err := eachLine(strings.NewReader(stream), dec, bound); err != nil {
		t.Fatal(err)
	}
	if dec.Requests() != 1 || dec.undecided != 0 {
		t.Fatalf("a long subagent trace counts %d (%d undecided), want 1", dec.Requests(), dec.undecided)
	}
}

// museTrace is a session record's trace line, request i's.
func museTrace(i int) string {
	return fmt.Sprintf(`{"schema_version":1,"id":"e%d","stream":{"kind":"session","id":"s"},"payload_type":"runtime.session",`+
		`"payload":{"event":{"base_instructions":"b","kind":"%s"},"kind":"run"}}`, i, museTraceKind)
}

// museMeasuredRun is the stream of measured run name (testdata/muse/1.4.25/
// subagent) as its script leaves it: Muse's own lines, the main thread's lines
// the script adds ([museTraceEvent]), up to the first keep of them, then the
// mark and each child's lines.
func museMeasuredRun(t *testing.T, name string, keep int, children ...string) []byte {
	t.Helper()
	main := [][]byte{museSubagentFixture(t, name+".stream.jsonl")}
	for _, line := range bytes.SplitAfter(museSubagentFixture(t, name+".session.jsonl.gz"), []byte("\n")) {
		if len(main) > keep || !slices.ContainsFunc([]string{museTraceNeedle, museBoundNeedle, museStopNeedle},
			func(n string) bool { return bytes.Contains(line, []byte(n)) }) {
			continue
		}
		main = append(main, slices.Concat([]byte(`{"payload_type":"`+museTraceEvent+`","line":`), bytes.TrimSpace(line),
			[]byte("}\n")))
	}
	main = append(main, []byte(`{"payload_type":"`+museChildMark+`"}`+"\n"))
	for _, c := range children {
		main = append(main, museSubagentFixture(t, c))
	}
	return slices.Concat(main...)
}

// A MUSE SUBAGENT ITS MAIN AGENT STOPPED ITSELF IS NOT CUT, an outside stop
// always is: subagent_cancel records the main agent's own stop of the child,
// whose terminal is then no cut even after the main thread's last request,
// while an end request over a working child records none, and that child's
// `cancelled` terminal, after the main thread's last request, is cut. Each
// child cancelled mid-request leaves the charge short (measured on 1.4.25).
//
// Mutation: ignore the main agent's own stop, or read any cancelled terminal
// as one, and a row goes red.
func TestAMuseSubagentItsMainStoppedItselfIsNotCut(t *testing.T) {
	t.Parallel()
	// UP TO THE STOP alone: the main thread's later requests left out, as a
	// main agent that stopped its child as its last act leaves them.
	for keep, why := range map[int]string{100: "whole", 4: "ending at its stop"} {
		dec := museDecoded(t, museMeasuredRun(t, "cancel", keep, "cancel.child1.jsonl.gz"))
		spend, _ := dec.spendGap()
		if dec.Result().SubagentGap != "" || spend != types.SpendCut {
			t.Errorf("a run whose main stopped its child (%s) is marked %q, spend %q; want unmarked, its charge "+
				"short of the request the stop cut", why, dec.Result().SubagentGap, spend)
		}
	}
	// THE SCRIPT ADDS THE STOP AND THE BINDING it reads them by.
	home := museScriptHome(t, map[string]string{"/.local/share/muse/sessions/2026/12/16/" + museSubagentSession +
		"/session.jsonl": string(museSubagentFixture(t, "cancel.session.jsonl.gz"))})
	_, after := museTraces(home)
	added := runSh(t, "s="+museSubagentSession+"\nmb=0\n"+after)
	if bytes.Count(added, []byte(museStopNeedle)) != 4 || bytes.Count(added, []byte(museBoundNeedle)) != 1 {
		t.Errorf("the script added %d stops and %d bindings of the main thread's, want 4 and 1",
			bytes.Count(added, []byte(museStopNeedle)), bytes.Count(added, []byte(museBoundNeedle)))
	}
	dec := museDecoded(t, museMeasuredRun(t, "ended", 100, "ended.child1.jsonl.gz"))
	// ITS SPEND SHORT, unknown as an ended run's is: Muse prints no run.usage.
	if spend, why := dec.spendGap(); dec.Result().SubagentGap != types.SubagentCut || !spend.Gapped() ||
		why != types.SpendWhySubagentCut {
		t.Errorf("a run ended over its working child is marked %q, spend %q (%q); want it cut, its spend short",
			dec.Result().SubagentGap, spend, why)
	}
}

// museRun is a recorded run's session records: its main thread's, and each child's.
type museRun struct {
	main     []byte
	children [][]byte
}

// museRunOf is run name of testdata/muse, as spelling has its records.
func museRunOf(t *testing.T, spelling museSpelling, name string, children int) museRun {
	t.Helper()
	run := museRun{main: spelling.of(t, museRecorded(t, name+".session.jsonl.gz"))}
	for i := 1; i <= children; i++ {
		run.children = append(run.children, spelling.of(t, museRecorded(t, fmt.Sprintf("%s.child%d.jsonl.gz", name, i))))
	}
	return run
}

// museHeldAt is whether the script's judge finds run held open by a background
// shell alone, its records as they stood at the main thread's first k lines (a
// child's, to the instant of the last of those), plus extra on the main
// thread's, the judge run under awk.
func museHeldAt(t *testing.T, awk boxAwk, run museRun, k int, extra string) bool {
	t.Helper()
	main := bytes.SplitAfter(run.main, []byte("\n"))
	upTo := museRecordedAt(main[k-1])
	dir := "/.local/share/muse/sessions/2026/12/16/" + museSubagentSession
	files := map[string]string{dir + "/session.jsonl": string(bytes.Join(main[:k], nil)) + extra}
	for i, child := range run.children {
		var kept []byte
		for _, line := range bytes.SplitAfter(child, []byte("\n")) {
			if len(line) > 0 && museRecordedAt(line) <= upTo {
				kept = append(kept, line...)
			}
		}
		files[fmt.Sprintf("%s/subagent/c%d/session.jsonl", dir, i+1)] = string(kept)
	}
	p := museScriptHome(t, files)
	if err := os.WriteFile(p.CountRecord(), []byte(p.Home+dir+"/session.jsonl\n0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(runSh(t, awk.with(museHeldOpen(p)+"if museheld > /dev/null; then echo held; else echo open; fi\n")))) == "held"
}

// museStreamAt is run name's stream as its script would leave it, its records
// as they stood at the main thread's first k lines ([museHeldAt]).
func museStreamAt(t *testing.T, name string, children, k int) []byte {
	t.Helper()
	main := bytes.SplitAfter(museSubagentFixture(t, name+".session.jsonl.gz"), []byte("\n"))[:k]
	upTo := museRecordedAt(main[k-1])
	out := [][]byte{museSubagentFixture(t, name+".stream.jsonl")}
	for _, line := range main {
		if slices.ContainsFunc([]string{museTraceNeedle, museBoundNeedle, museStopNeedle},
			func(n string) bool { return bytes.Contains(line, []byte(n)) }) {
			out = append(out, slices.Concat([]byte(`{"payload_type":"`+museTraceEvent+`","line":`), bytes.TrimSpace(line),
				[]byte("}\n")))
		}
	}
	out = append(out, []byte(`{"payload_type":"`+museChildMark+`"}`+"\n"))
	for i := 1; i <= children; i++ {
		for _, line := range bytes.SplitAfter(museSubagentFixture(t, fmt.Sprintf("%s.child%d.jsonl.gz", name, i)), []byte("\n")) {
			if len(line) > 0 && museRecordedAt(line) <= upTo {
				out = append(out, line)
			}
		}
	}
	return slices.Concat(out...)
}

// museRecordedAt is a session line's recorded_at.
func museRecordedAt(line []byte) int64 {
	var r struct {
		RecordedAt int64 `json:"recorded_at"`
	}
	_ = json.Unmarshal(line, &r)
	return r.RecordedAt
}

// A MUSE RUN HELD OPEN BY A BACKGROUND SHELL ALONE IS ENDED, AND NEVER CUT: the
// script's judge holds exactly once the main thread's last run has ended after
// every child's and a shell the model ran in the background alone still works
// (measured on 1.4.25: `sleep 100000`, alone and beside a child), never while
// a child works, its result not yet taken, or the main thread works again, nor
// once the shell has ended, under every awk a box may carry and in either
// spelling of a tool's words; and at every point it holds, the run's records
// read as no cut.
//
// Mutation: drop the judge's check of the children, of the main thread's last
// request, or of a working shell, and a point holds that must not; read one
// spelling alone, and the other's hold is missed.
func TestAMuseRunHeldOpenByABackgroundShellAloneIsEndedNeverCut(t *testing.T) {
	t.Parallel()
	forEachBoxAwk(t, func(t *testing.T, awk boxAwk) {
		for _, spelling := range museSpellings {
			museHeldOpenRuns(t, awk, spelling)
		}
	})
}

// museHeldOpenRuns is [TestAMuseRunHeldOpenByABackgroundShellAloneIsEndedNeverCut]
// under awk, of the runs in spelling. A second spelling is tried from the main thread's final
// terminal on: before it, no shell is asked after.
func museHeldOpenRuns(t *testing.T, awk boxAwk, spelling museSpelling) {
	t.Helper()
	for _, run := range []struct {
		name     string
		children int
	}{{"shalone", 0}, {"shchild", 1}, {"mgap", 1}} {
		main := bytes.SplitAfter(museSubagentFixture(t, run.name+".session.jsonl.gz"), []byte("\n"))
		main = main[:len(main)-1] // the empty piece after the last line break
		final := -1
		for i, l := range main {
			if bytes.Contains(l, []byte(`"payload_type":"runtime.session"`)) && bytes.Contains(l, []byte(museTerminalNeedle)) {
				final = i
			}
		}
		recorded, first := museRunOf(t, spelling, "1.4.25/subagent/"+run.name, run.children), 1
		if spelling != museSpellings[0] {
			first = final
		}
		for k := first; k <= len(main); k++ {
			held := museHeldAt(t, awk, recorded, k, "")
			// HELD from the main thread's final terminal until the shell's end,
			// the file's last line.
			if want := k > final && k < len(main); held != want {
				t.Errorf("%s, %s, at its main thread's first %d lines: held %v, want %v", run.name, spelling.name, k,
					held, want)
			}
			if !held {
				continue
			}
			dec := museDecoded(t, museStreamAt(t, run.name, run.children, k))
			if spend, _ := dec.spendGap(); dec.Result().SubagentGap != "" || spend != "" {
				t.Errorf("%s held open at %d lines reads marked %q, spend %q; want neither", run.name, k,
					dec.Result().SubagentGap, spend)
			}
		}
		// THE MAIN THREAD WORKING AGAIN past its terminal is no hold.
		again := strings.Replace(string(main[slices.IndexFunc(main, func(l []byte) bool {
			return bytes.Contains(l, []byte(museTraceNeedle))
		})]), `"recorded_at":`, `"recorded_at":9`, 1)
		if museHeldAt(t, awk, recorded, len(main)-1, again) {
			t.Errorf("%s, %s, whose main thread works again past its terminal is held", run.name, spelling.name)
		}
	}
}

// A CHILD OF AN EARLIER RUN HOLDS NO RUN OPEN: a child a killed run left with
// no terminal has no lines past the run's launch ([Paths.MuseChildLines]),
// so it is no child of this run, and a run its background shell alone holds
// open is ended all the same; the same child with lines of this run holds it.
//
// Mutation: judge every child's lines, and the earlier run's child keeps a
// continued run open to its deadline.
func TestAMuseChildOfAnEarlierRunHoldsNoRunOpen(t *testing.T) {
	t.Parallel()
	main := bytes.SplitAfter(museSubagentFixture(t, "shalone.session.jsonl.gz"), []byte("\n"))
	main = main[:len(main)-2] // up to the shell's end, its last line
	trace := slices.IndexFunc(main, func(l []byte) bool { return bytes.Contains(l, []byte(museTraceNeedle)) })
	dir := "/.local/share/muse/sessions/2026/12/16/" + museSubagentSession
	for _, tc := range []struct {
		name   string
		before string
		held   bool
	}{{"its lines all before the launch", "1", true}, {"a line of this run", "0", false}} {
		child := dir + "/subagent/old/session.jsonl"
		p := museScriptHome(t, map[string]string{dir + "/session.jsonl": string(bytes.Join(main, nil)), child: string(main[trace])})
		if err := os.WriteFile(p.CountRecord(), []byte(p.Home+dir+"/session.jsonl\n0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.MuseChildLines(), []byte("       "+tc.before+" "+p.Home+child+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		held := strings.TrimSpace(string(runSh(t, museHeldOpen(p)+"if museheld > /dev/null; then echo held; else echo open; fi\n"))) == "held"
		if held != tc.held {
			t.Errorf("a run beside a child with %s: held %v, want %v", tc.name, held, tc.held)
		}
	}
}

// A MUSE RUN THE ENGINE ENDED IS ENDED ONCE IT REPORTED, NEVER BEFORE: the
// hook marks the end before Muse ends its turn, with Muse's stdout size then,
// so museshells ends Muse at the first poll after a terminal, completed or
// failed, stands past that size, whatever run Muse started after it, never on
// a model's words quoting one nor on an earlier run's terminal (one exec may
// hold several runs); and one that never reports, as Muse waiting on a
// sub-agent, or a mark that holds no size, [museEndGrace] polls on.
//
// Mutations: an end at once on the mark (the report cut, the answer lost); no
// grace (a Muse that never reports never ended); any terminal in the file
// read as the report (the later run ended at once); the newest run record
// read as the report (a run started after it waits out the grace).
func TestAMuseRunTheEngineEndedIsEndedOnceItReported(t *testing.T) {
	t.Parallel()
	grace, err := strconv.Atoi(museEndGrace)
	if err != nil {
		t.Fatal(err)
	}
	completed := `{"payload_type":"run.terminal.completed","payload":{"text":"done"}}`
	failed := `{"payload_type":"run.terminal.failed","payload":{"reason":"no"}}`
	// AN EARLIER RUN, reported, before the one the engine ended started.
	earlier := `{"payload_type":"run.usage","payload":{}}` + "\n" + completed + "\n" +
		`{"payload_type":"run.lifecycle.started","payload":{}}`
	// A RUN MUSE STARTED OF ITS OWN once the ended run reported.
	woken := completed + "\n" + `{"payload_type":"run.model.configured","payload":{}}` + "\n" +
		`{"payload_type":"run.lifecycle.started","payload":{}}`
	for name, c := range map[string]struct {
		earlier string
		at      int
		record  string
		unsized bool
		want    string
	}{
		"completed at the second poll":           {at: 2, record: completed, want: "ended at 2"},
		"failed at the first poll":               {at: 1, record: failed, want: "ended at 1"},
		"never reported":                         {want: fmt.Sprintf("ended at %d", grace)},
		"never reported after an earlier run's":  {earlier: earlier, want: fmt.Sprintf("ended at %d", grace)},
		"reported at the third after an earlier": {earlier: earlier, at: 3, record: completed, want: "ended at 3"},
		"reported, then a run of Muse's own":     {at: 1, record: woken, want: "ended at 1"},
		"reported past a mark with no size":      {at: 1, record: completed, unsized: true, want: fmt.Sprintf("ended at %d", grace)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := museScriptHome(t, nil)
			quoted := `{"payload_type":"run.output.delta","payload":{"text":"\"payload_type\":\"run.terminal.completed\""}}`
			// THE MARK BEFORE THE QUOTE, which no report is wherever it stands.
			before := strings.TrimPrefix(c.earlier+"\n", "\n")
			if err := os.WriteFile(p.Result(), []byte(before+quoted+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			size := strconv.Itoa(len(before))
			if c.unsized {
				size = "-"
			}
			if err := os.WriteFile(p.HoldEnded(), []byte(size+"\nchosen\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			// THE POLLS COUNTED BY sleep ITSELF: no poll waits on the clock.
			out := runSh(t, museHeldOpen(p)+`museheld() { return 1; }
polls=0
sleep() { polls=$((polls + 1)); [ "$polls" != `+strconv.Itoa(c.at)+` ] || printf '%s\n' `+shellword.Quote(c.record)+` >> `+shellword.Quote(p.Result())+`; [ "$polls" -lt 100 ] || endhalted=1; }
end() { echo "ended at $polls"; endhalted=1; }
harness=$$; museshells; [ "$polls" -lt 100 ] || echo never ended
`)
			if got := strings.TrimSpace(string(out)); got != c.want {
				t.Errorf("museshells once the engine ended the run: %q, want %q", got, c.want)
			}
		})
	}
}

// A MUSE RUN IS ENDED ON TWO POLLS THAT AGREE, NEVER ON ONE: the judge must
// hold on two polls running, over the same lines, so a read between a
// child's end and the main thread's next request, or of a half-written
// record, never ends Muse; a poll that does not hold starts the count again.
//
// Mutation: end on the first hold, or keep the last hold across one that
// failed, and Muse is ended a poll early.
func TestAMuseRunIsEndedOnTwoPollsThatAgree(t *testing.T) {
	t.Parallel()
	p := museScriptHome(t, nil)
	// THE POLL COUNT IN A FILE: museheld runs in a command substitution.
	polls := shellword.Quote(filepath.Join(p.WorkDir(), "polls"))
	out := runSh(t, museHeldOpen(p)+`museheld() { n=$(( $(cat `+polls+` 2> /dev/null || echo 0) + 1 )); echo "$n" > `+polls+`; case $n in 1) echo a;; 2) return 1;; *) echo a;; esac; }
end() { echo "ended at $(cat `+polls+`)"; endhalted=1; }
harness=$$; museshells
`)
	if got := strings.TrimSpace(string(out)); got != "ended at 4" {
		t.Errorf("museshells over a hold, a miss and two holds: %q, want it ended at the fourth poll", got)
	}
}
