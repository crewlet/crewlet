package executor_test

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// recordFixture is one runner's own record of a session, in the shape its
// pinned release writes it (measured), with how the run's script turns the
// run's own lines of it into the lines its stream carries.
type recordFixture struct {
	// harness is the runner whose record it is; "" for the runner its row is
	// named after.
	harness string
	// path is where the record is in a box; pointed whether the script names
	// it in the box's pointer ([executor.Paths.CountRecord]).
	path    func(p executor.Paths) string
	pointed bool
	// depth is how many directories down from its root the record lies.
	depth int
	// earlier is an earlier run's lines, which open the record; request is
	// request i's lines, one of them the request.
	earlier []string
	request func(i int) []string
	// stream is what the script appends to the stream of the run's own lines;
	// nil where the collection reads the record itself.
	stream func(own []string) string
}

const fixtureSession = "0b5e0000-0000-4000-8000-000000000001"

// qwenChatRow and qwenTelemetryRow are the rows of a record named apart from its
// runner ([recordFixtures]): Qwen Code's chat file, and the file beside it that
// 0.31.0 records its requests in.
const (
	qwenChatRow      = executor.QwenCodeName + " chat"
	qwenTelemetryRow = executor.QwenCodeName + " telemetry"
)

// qwenChatLine is a line of a Qwen Code chat file: kind "response" an answered
// request's ui_telemetry line, "error" a failed attempt's, else an assistant entry.
func qwenChatLine(i int, kind string) string {
	switch kind {
	case "response", "error":
		return fmt.Sprintf(`{"uuid":"t%[1]d","type":"system","subtype":"ui_telemetry","systemPayload":{"uiEvent":{"event.name":"qwen-code.api_%[2]s","response_id":"c%[1]d"}}}`, i, kind)
	}
	return fmt.Sprintf(`{"uuid":"a%d","type":"assistant","message":{"role":"model","parts":[{"text":"step"}]}}`, i)
}

// kimiStep is the line of a Kimi Code wire log that begins a step, request i.
func kimiStep(i int) string {
	return fmt.Sprintf(`{"type":"context.append_loop_event","agentId":"main","event":{"type":"step.begin","uuid":"s%[1]d","turnId":"0","step":%[1]d},"time":1}`, i)
}

// of is the runner the fixture of row name is a record of.
func (f recordFixture) of(name string) string {
	if f.harness != "" {
		return f.harness
	}
	return name
}

func codexUsageRecord(i int) string {
	return fmt.Sprintf(`{"timestamp":"t","ordinal":%[1]d,"type":"token_usage_record","payload":{"turn_id":"t","response_id":"resp_%[1]d","usage":{"input_tokens":%[1]d,"output_tokens":1}}}`, i)
}

func copilotUsage(i int) string {
	return fmt.Sprintf(`{"type":"session.usage_record","data":{"usage":{"inputTokens":%d,"outputTokens":1}}}`, i)
}

func museEvent(i int, kind string) string {
	return fmt.Sprintf(`{"schema_version":1,"id":"e%[1]d","stream":{"kind":"session","id":"s"},"sequence":%[1]d,"payload_type":"runtime.session","payload":{"event":{"base_instructions":"b","kind":"%[2]s"},"kind":"run"}}`, i, kind)
}

// wrapEach is each line of own that keep holds, wrapped as a script's sed wraps it.
func wrapEach(own []string, keep func(string) bool, prefix string) string {
	var b strings.Builder
	for _, l := range own {
		if keep(l) {
			b.WriteString(prefix + l + "}\n")
		}
	}
	return b.String()
}

var recordFixtures = map[string]recordFixture{
	executor.CodexName: {
		path: func(p executor.Paths) string {
			return p.CodexSessions() + "/2026/11/25/rollout-2026-11-25T00-00-00-01a20286-faf2-7490-a21d-7f1215273287.jsonl"
		},
		pointed: true, depth: 3,
		earlier: []string{codexUsageRecord(91), codexUsageRecord(92)},
		request: func(i int) []string {
			return []string{fmt.Sprintf(`{"timestamp":"t","ordinal":%d,"type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{}"}}`, 1000+i),
				codexUsageRecord(i)}
		},
		stream: func(own []string) string {
			kept := regexp.MustCompile(executor.CodexRolloutKinds)
			return wrapEach(own, func(l string) bool { return kept.MatchString(l) }, `{"type":"crewlet.rollout","line":`)
		},
	},

	executor.CopilotName: {
		path: func(p executor.Paths) string {
			return p.CopilotHome() + "/session-state/" + fixtureSession + "/events.jsonl"
		},
		pointed: true, depth: 1,
		earlier: []string{copilotUsage(91), copilotUsage(92)},
		request: func(i int) []string {
			return []string{fmt.Sprintf(`{"type":"assistant.turn_start","data":{"turnId":"%d"}}`, i), copilotUsage(i)}
		},
		stream: func(own []string) string {
			var b strings.Builder
			b.WriteString(`{"type":"crewlet.usage"}` + "\n")
			for _, l := range own {
				if strings.HasPrefix(l, `{"type":"session.usage_record"`) {
					b.WriteString(l + "\n")
				}
			}
			return b.String()
		},
	},
	executor.MuseName: {
		path: func(p executor.Paths) string {
			return p.MuseSessions() + "/2026/11/25/" + fixtureSession + "/session.jsonl"
		},
		pointed: true, depth: 4,
		earlier: []string{museEvent(91, "model_input_trace_recorded"), museEvent(92, "model_input_trace_recorded")},
		request: func(i int) []string {
			return []string{museEvent(10*i, "model_input_trace_recorded"), museEvent(10*i+1, "model_completed")}
		},
		stream: func(own []string) string {
			return wrapEach(own, func(l string) bool { return strings.Contains(l, executor.MuseTraceNeedle) },
				`{"payload_type":"crewlet.muse_trace","line":`)
		},
	},
	executor.KimiName: {
		path: func(p executor.Paths) string {
			return p.KimiSessions() + "/wd_workspace_1/session_" + fixtureSession + "/agents/main/wire.jsonl"
		},
		pointed: true, depth: 4,
		earlier: []string{kimiStep(91), kimiStep(92)},
		request: func(i int) []string {
			return []string{kimiStep(i), fmt.Sprintf(`{"type":"usage.record","agentId":"main","usageScope":"turn","usage":{"inputOther":%d,"output":7}}`, i)}
		},
		stream: func(own []string) string {
			return `{"type":"crewlet.usage"}` + "\n" + strings.Join(own, "\n") + "\n"
		},
	},
	qwenChatRow: {
		harness: executor.QwenCodeName,
		path: func(p executor.Paths) string {
			return p.QwenDir() + "/projects/-tmp-sb-work-proj/chats/" + fixtureSession + ".jsonl"
		},
		pointed: true, depth: 2,
		earlier: []string{qwenChatLine(91, "response"), qwenChatLine(92, "response")},
		request: func(i int) []string {
			return []string{qwenChatLine(i, "response"), qwenChatLine(i, "assistant")}
		},
	},
	qwenTelemetryRow: {
		harness: executor.QwenCodeName,
		path: func(p executor.Paths) string {
			return p.QwenDir() + "/projects/-tmp-sb-work-proj/chats/" + fixtureSession + ".telemetry.json"
		},
		pointed: true, depth: 2,
		earlier: []string{qwenChatLine(91, "response"), qwenChatLine(92, "response")},
		request: func(i int) []string { return []string{qwenChatLine(i, "response")} },
	},
}

// fixtureRecord is fixture's record of made requests, the request line of
// request long grown past [countLineBound] in its middle (0 for none), and
// the run's own lines of it.
func fixtureRecord(fixture recordFixture, made, long int) (string, []string) {
	var own []string
	for i := 1; i <= made; i++ {
		lines := fixture.request(i)
		if i == long {
			last := lines[len(lines)-1]
			lines[len(lines)-1] = last[:len(last)/2] + strings.Repeat("x", 3*countLineBound) + last[len(last)/2:]
		}
		own = append(own, lines...)
	}
	all := append(append([]string{}, fixture.earlier...), own...)
	return strings.Join(all, "\n") + "\n", own
}

// pointTo names path in b's pointer, with fixture's earlier lines.
func pointTo(b *sandbox.FakeSandbox, fixture recordFixture, path string) {
	b.Put(executor.PathsFor(b).CountRecord(), path+"\n"+strconv.Itoa(len(fixture.earlier))+"\n")
}

// recordBox is a box for runner with fixture's record, of record, at its
// place, pointed at where the script names it.
func recordBox(t *testing.T, runner *executor.Runner, fixture recordFixture) *sandbox.FakeSandbox {
	t.Helper()
	b := box(t, runner)
	p := executor.PathsFor(b)
	if fixture.pointed {
		pointTo(b, fixture, fixture.path(p))
	}
	return b
}

// EVERY RUNNER IS COUNTED LIVE: off its stream, held to a stream of requests
// ([requestStreams]), or, where its stream shows its requests only once its
// harness exits, off the harness's own record of the session, held to a
// record of requests ([recordFixtures]), off a counter its run keeps
// ([TestAnOpenCodeRunIsCountedByTheLargerOfItsStreamAndCounter]), or off its
// session store ([TestAHermesRunIsCountedOffItsSessionStore]). A runner
// neither counts nothing while it runs, and fails.
//
// Mutation: answer no count for a runner, or count one off its stream that
// shows its requests only at its end, and its row fails.
func TestEveryRunnerIsCountedLive(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		if executor.New(h).Count(sandbox.RunHandle{TurnCap: 3}) == nil {
			t.Errorf("%s answers no live count", h.Name())
			continue
		}
		recorded := false
		for name, f := range recordFixtures {
			recorded = recorded || f.of(name) == h.Name()
		}
		switch {
		case executor.StoreCounted(h):
		case executor.CounterKept(h) && !executor.RecordCounted(h):
			// COUNTED OFF ITS COUNTER beside its stream, which its own test holds
			// to its requests.
		case executor.RecordCounted(h) && !recorded:
			t.Errorf("%s is counted off its own record and has no record of requests to hold its count to", h.Name())
		case !executor.RecordCounted(h) && recorded:
			t.Errorf("%s has a record of requests and is counted off its stream, which shows its requests only "+
				"once it exits", h.Name())
		}
	}
}

// A LIVE COUNT OFF A HARNESS'S OWN RECORD IS ITS COLLECTION'S COUNT, HOWEVER
// THE RECORD ARRIVES: for every runner counted off its record, the record read
// as it grows (split mid-line, and inside a line past the bound), a few bytes a
// read, and after a rewrite that shrank it, ends on exactly what its collection
// counts of the lines its script appends of the same record, or of the record
// itself, an earlier run's lines left out; no read's count is below the one before; and a read takes
// only the bytes the record grew by.
//
// Mutation: count an earlier run's lines, judge a line past the bound
// otherwise than the collection, keep no partial line between reads, let a
// shrink lower the count, or read the record from its start each time, and a
// runner's row fails.
func TestALiveRecordCountIsItsCollectionsCountHoweverTheRecordArrives(t *testing.T) {
	t.Parallel()
	const made = 6
	for name, fixture := range recordFixtures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.Bounded(executor.New(harnessNamed(t, fixture.of(name))), sandbox.MaxFailureBytes, countLineBound)
			record, own := fixtureRecord(fixture, made, 2)
			b := recordBox(t, runner, fixture)
			at := fixture.path(executor.PathsFor(b))
			var want sandbox.RequestCount
			var err error
			if fixture.stream != nil {
				want, err = executor.CollectedCount(runner, []byte(fixture.stream(own)))
			} else {
				b.Put(at, record)
				want, _, err = executor.CollectedRecordCount(t.Context(), runner, b)
			}
			if err != nil {
				t.Fatalf("the collection's count: %v", err)
			}
			if want.Requests < made-1 {
				t.Fatalf("the premise: the collection counts %+v of a record of %d requests", want, made)
			}
			read := recordReader(t, b)

			t.Run("as it grows", func(t *testing.T) {
				c := executor.CountingBy(runner, executor.RecordReadBytes)
				var got sandbox.RequestCount
				for end := 0; end < len(record); end += 97 {
					b.Put(at, record[:end])
					got = read(c, got, "grown to "+strconv.Itoa(end))
				}
				b.Put(at, record)
				if got = read(c, got, "whole"); got != want {
					t.Fatalf("read as it grew: %+v; the collection counts %+v", got, want)
				}
			})
			t.Run("a few bytes a read", func(t *testing.T) {
				c := executor.CountingBy(runner, 61)
				b.Put(at, record)
				var got sandbox.RequestCount
				for range len(record)/61 + 1 {
					got = read(c, got, "a read")
				}
				if got != want {
					t.Fatalf("read 61 bytes at a time: %+v; the collection counts %+v", got, want)
				}
			})
			t.Run("a read takes what grew", func(t *testing.T) {
				c := executor.CountingBy(runner, executor.RecordReadBytes)
				b.Put(at, record)
				got := read(c, sandbox.RequestCount{}, "whole")
				grew := fixture.request(made + 1)[0] + "\n"
				before := b.Delivered()
				b.Put(at, record+grew)
				read(c, got, "grown")
				if took := b.Delivered() - before; took != int64(len(grew)) {
					t.Fatalf("a read after the record grew %d bytes took %d of its %d", len(grew), took,
						len(record+grew))
				}
			})
			t.Run("rewritten shorter", func(t *testing.T) {
				c := executor.CountingBy(runner, executor.RecordReadBytes)
				b.Put(at, record)
				before := read(c, sandbox.RequestCount{}, "whole")
				b.Put(at, record[:len(record)/4])
				read(c, before, "shrunk")
				b.Put(at, record)
				if got := read(c, before, "written again"); got != want {
					t.Fatalf("read again after a shrink: %+v; the collection counts %+v", got, want)
				}
			})
		})
	}
}

// recordReader is one read of a count of b, failing the case where the count
// went down.
func recordReader(t *testing.T, b *sandbox.FakeSandbox) func(*executor.Watched, sandbox.RequestCount, string) sandbox.RequestCount {
	return func(c *executor.Watched, last sandbox.RequestCount, what string) sandbox.RequestCount {
		t.Helper()
		got, err := c.Read(t.Context(), b)
		if err != nil {
			t.Fatalf("%s: Read: %v", what, err)
		}
		if got.Requests < last.Requests || got.Undecided < last.Undecided {
			t.Fatalf("%s: the count went from %+v down to %+v", what, last, got)
		}
		return got
	}
}

// harnessNamed is the registered harness named name.
func harnessNamed(t *testing.T, name string) executor.Harness {
	t.Helper()
	for _, h := range executor.Registered() {
		if h.Name() == name {
			return h
		}
	}
	t.Fatalf("no harness %s is registered", name)
	return nil
}

// A POINTER OUTSIDE ITS RECORD'S PLACE COUNTS NOTHING: a run's script names its
// record in the box's pointer, which the run can write too, so the count reads
// the file it names only where it is the harness's own record's place (under
// its root, at its depth, by its name, its path already clean), whatever that
// file holds; a pointer refused leaves the run to its collection.
//
// Mutation: read any file the pointer names, or hold it to the root alone, and
// a row counts the requests its file holds.
func TestAPointerOutsideItsRecordsPlaceCountsNothing(t *testing.T) {
	t.Parallel()
	for name, fixture := range recordFixtures {
		if !fixture.pointed {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.New(harnessNamed(t, fixture.of(name)))
			record, _ := fixtureRecord(fixture, 4, 0)
			valid := recordBox(t, runner, fixture)
			valid.Put(fixture.path(executor.PathsFor(valid)), record)
			if got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{})).Read(t.Context(), valid); err != nil || got.Requests != 4 {
				t.Fatalf("the premise: the record at its place counts %+v (%v), want 4", got, err)
			}
			at := fixture.path(executor.PathsFor(valid))
			dir, base := filepath.Dir(at), filepath.Base(at)
			root := dir
			for range fixture.depth {
				root = filepath.Dir(root)
			}
			named := map[string]string{
				"outside the home's record root": executor.PathsFor(valid).WorkDir() + "/" + base,
				"climbing out of it":             dir + "/../../" + base,
				"a level deeper":                 dir + "/x/" + base,
				"under another name":             dir + "/other.jsonl",
				"relative":                       strings.TrimPrefix(at, "/"),
			}
			if fixture.depth > 0 {
				// AT ITS OWN DEPTH, each directory a climb: out of the root.
				named["climbing out at its own depth"] = root + strings.Repeat("/..", fixture.depth) + "/" + base
			}
			for why, named := range named {
				b := recordBox(t, runner, fixture)
				b.Put(named, record)
				pointTo(b, fixture, named)
				if got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{})).Read(t.Context(), b); err != nil || got.Requests != 0 {
					t.Errorf("a pointer %s (%s) counts %+v (%v), want nothing", why, named, got, err)
				}
			}
			b := recordBox(t, runner, fixture)
			b.Put(at, record)
			b.Put(executor.PathsFor(b).CountRecord(), at+"\n-1\n")
			if got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{})).Read(t.Context(), b); err != nil || got.Requests != 0 {
				t.Errorf("a pointer with a negative line count counts %+v (%v), want nothing", got, err)
			}
		})
	}
}

// A COPILOT JOURNAL'S CHECKPOINTS ARE NO REQUESTS: a rotation copies the
// session's earlier records into a new head as checkpoints, which the
// collection's usage records never include, so a live count reading the new
// head counts none of them, a compaction's start included.
//
// Mutation: count a checkpoint, and the count takes the copies too.
func TestACopilotJournalsCheckpointsAreNoRequests(t *testing.T) {
	t.Parallel()
	fixture := recordFixtures[executor.CopilotName]
	runner := executor.New(executor.Copilot{})
	b := recordBox(t, runner, fixture)
	record, _ := fixtureRecord(fixture, 2, 0)
	record += `{"type":"session.compaction_start","checkpoint":true,"data":{}}` + "\n" +
		`{"type":"session.usage_record","checkpoint":true,"data":{"usage":{"inputTokens":1,"outputTokens":1}}}` + "\n"
	b.Put(fixture.path(executor.PathsFor(b)), record)
	if got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{})).Read(t.Context(), b); err != nil || got.Requests != 2 {
		t.Fatalf("a journal of two requests and two checkpoints counts %+v (%v), want the two", got, err)
	}
}

// A QWEN CODE RUN IS COUNTED BY THE LARGER OF ITS STREAM AND ITS CHAT FILE,
// live and at its collection alike: the stream's usage shows no compression's
// side requests, the chat file an api_response line for every answered
// request, side ones included, and a failed attempt's api_error line counts
// nothing. Each is a lower bound, so the larger never counts a request the
// run did not make.
//
// Mutation: count the stream alone, the chat file alone, their sum, or a
// failed attempt's line, and a row goes red.
func TestAQwenRunIsCountedByTheLargerOfItsStreamAndChatFile(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.QwenCode{})
	chat := recordFixtures[qwenChatRow]
	for _, c := range []struct {
		name           string
		streamed, chat int
		want           int
	}{
		{"a compression's side requests the stream never shows", 2, 3, 3},
		{"a chat file not yet named", 4, 0, 4},
	} {
		b := recordBox(t, runner, chat)
		p := executor.PathsFor(b)
		if c.chat > 0 {
			record, _ := fixtureRecord(chat, c.chat, 0)
			b.Put(chat.path(p), record+qwenChatLine(99, "error")+"\n")
		} else {
			b.Put(p.CountRecord(), "")
		}
		b.Put(executor.QwenCode{}.Output(p).Stdout, requestStreams[executor.QwenCodeName](c.streamed))
		if got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{})).Read(t.Context(), b); err != nil || got.Requests != c.want {
			t.Errorf("%s: the live count reads %+v (%v), want %d", c.name, got, err, c.want)
		}
		b.Put(p.Findings(), "Outcome: succeeded")
		b.Put(p.ExitCode(), "0")
		for turnCap, past := range map[int]bool{c.want: false, c.want - 1: true} {
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: turnCap}, queue.NewAnswerBudget(nil))
			if err != nil || res.TurnCapExceeded != past {
				t.Errorf("%s: collected under a cap of %d as exceeded %v (%v), want %v", c.name, turnCap,
					res.TurnCapExceeded, err, past)
			}
		}
	}
}

// A QWEN CODE RUN IN ITS PASSES IS JUDGED BY ITS TURN (ADR-2865): by the exit
// status its marker states and the requests its stream shows, both written
// before the passes began. Neither the end the engine asks of them, which the box
// records and the wrapper's exit status shows, nor their own requests, which the
// chat file counts beside the turn's, fails the run it answered. A turn past its
// cap by its own stream fails, and so does a run ended on request with no passes,
// whose session alone is one cut off.
//
// Mutation: fail a run in its passes on its job's end or its wrapper's status,
// judge its cap by the chat file's count, or call its session cut off for the
// request that ended its passes, and a case goes red.
func TestAQwenRunInItsPassesIsJudgedByItsTurn(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.QwenCode{})
	chat := recordFixtures[qwenChatRow]
	const steps = 2
	for _, c := range []struct {
		name     string
		handle   sandbox.RunHandle
		ended    string
		success  bool
		exceeded bool
	}{
		{name: "its answer, read as they run", success: true,
			handle: sandbox.RunHandle{TurnCap: steps, InPasses: true, Finishing: true}},
		{name: "asked to end them", ended: "asked", success: true,
			handle: sandbox.RunHandle{TurnCap: steps, InPasses: true}},
		{name: "killed as it outlived the request", ended: "killed", success: true,
			handle: sandbox.RunHandle{TurnCap: steps, InPasses: true}},
		{name: "past its cap in its turn", ended: "asked", exceeded: true,
			handle: sandbox.RunHandle{TurnCap: steps - 1, InPasses: true}},
		{name: "asked to end with no passes", ended: "asked", handle: sandbox.RunHandle{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := recordBox(t, runner, chat)
			p := executor.PathsFor(b)
			record, _ := fixtureRecord(chat, steps+3, 0)
			b.Put(chat.path(p), record)
			b.Put(executor.QwenCode{}.Output(p).Stdout, requestStreams[executor.QwenCodeName](steps))
			b.Put(p.Findings(), "Outcome: succeeded")
			b.Put(p.Finishing(), `{"v":1,"code":0,"passes":["memory"],"bound_s":300}`)
			if c.ended != "" {
				b.Put(p.JobEnded(), c.ended)
				b.Put(p.ExitCode(), "143")
			}
			res, err := runner.Collect(t.Context(), b, c.handle, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if res.Success != c.success || res.TurnCapExceeded != c.exceeded || c.success && res.Error != "" {
				t.Errorf("collected success %v, past its cap %v, saying %q; want %v, %v", res.Success,
					res.TurnCapExceeded, res.Error, c.success, c.exceeded)
			}
			if res.JobEnd != sandbox.JobEnd(c.ended) || res.ScriptFinished != (c.ended != "") ||
				res.HarnessCutOff != (c.ended != "" && !c.handle.InPasses) {
				t.Errorf("the job's end reads %q, its script finished %v, its session cut off %v; want the box's "+
					"record of each", res.JobEnd, res.ScriptFinished, res.HarnessCutOff)
			}
		})
	}
}

// AN OPENCODE RUN IS COUNTED BY THE LARGER OF ITS STREAM AND ITS COUNT
// PLUGIN'S COUNTER, live and at its collection alike: the stream shows the
// main session's steps alone, the counter each request the server answered,
// a subagent's and a compaction's included. Each is a lower bound, so the
// larger never counts a request the run did not make.
//
// Mutation: count the stream alone, the counter alone, or their sum, and a row
// goes red.
func TestAnOpenCodeRunIsCountedByTheLargerOfItsStreamAndCounter(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.OpenCode{})
	for _, c := range []struct {
		name             string
		streamed, record int
		want             int
	}{
		{"a subagent's requests the stream never shows", 4, 7, 7},
		{"a counter behind the stream", 5, 2, 5},
	} {
		b := box(t, runner)
		p := executor.PathsFor(b)
		b.Put(p.OpenCodeCount(), keptLine(strconv.Itoa(c.record)))
		out := executor.OpenCode{}.Output(p)
		stream := requestStreams[executor.OpenCodeName](c.streamed)
		b.Put(out.Stdout, stream)
		if got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{})).Read(t.Context(), b); err != nil || got.Requests != c.want {
			t.Errorf("%s: the live count reads %+v (%v), want %d", c.name, got, err, c.want)
		}
		b.Put(p.Findings(), "Outcome: succeeded")
		b.Put(p.ExitCode(), "0")
		for turnCap, past := range map[int]bool{c.want: false, c.want - 1: true} {
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: turnCap}, queue.NewAnswerBudget(nil))
			if err != nil || res.TurnCapExceeded != past {
				t.Errorf("%s: collected under a cap of %d as exceeded %v (%v), want %v", c.name, turnCap,
					res.TurnCapExceeded, err, past)
			}
		}
	}
}

// A CAPPED OPENCODE RUN WHOSE COUNT PLUGIN NEVER LOADED IS NEVER JUDGED WITHIN
// ITS CAP: it wrote no counter, so nothing counted the requests the stream
// cannot show. Live, once the stream shows a request, the count
// holds a request undecided, so the watch ends the run past what its cap
// allows; collected, the run is never a success, and says why.
//
// Mutation: read no counter as a count of none, live or at collection, and a
// check goes red.
func TestACappedOpenCodeRunWhoseCountPluginNeverLoadedIsNeverJudgedWithin(t *testing.T) {
	t.Parallel()
	runner := executor.New(executor.OpenCode{})
	b := box(t, runner)
	p := executor.PathsFor(b)
	out := executor.OpenCode{}.Output(p)
	b.Put(out.Stdout, requestStreams[executor.OpenCodeName](2))
	got, err := executor.Watch(runner, runner.Count(sandbox.RunHandle{TurnCap: 2})).Read(t.Context(), b)
	if err != nil || got.Requests != 2 || got.Undecided == 0 || !got.PastCap(2) {
		t.Errorf("live: %+v (%v); want its 2 requests with one undecided, past a cap of 2", got, err)
	}
	b.Put(p.Findings(), "Outcome: succeeded")
	b.Put(p.ExitCode(), "0")
	res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: 10}, queue.NewAnswerBudget(nil))
	if err != nil || res.Success || !strings.Contains(res.Error, "never loaded") {
		t.Errorf("collected under a cap of 10: success %v, error %q (%v); want a failure saying the plugin never "+
			"loaded", res.Success, res.Error, err)
	}
	b.Put(p.OpenCodeCount(), keptLine("0"))
	if res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{TurnCap: 10}, queue.NewAnswerBudget(nil)); err != nil ||
		!res.Success {
		t.Errorf("with the plugin loaded: success %v, error %q (%v); want the success it reported", res.Success,
			res.Error, err)
	}
}
