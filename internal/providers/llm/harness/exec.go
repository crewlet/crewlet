package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// termGrace is how long a terminated harness has to exit before it is killed,
// and how long the end of a call waits for its harness's group and for every
// holder of its output to let go.
//
// The timeout has already fired, so this decides only whether the tree gets to
// flush. Five seconds lets a Node runtime run its exit handlers and close its
// sockets, yet keeps a wedged child from holding the seat's concurrency slot
// through much of the next call. The sandbox uses the same figure.
//
// Every provider [New] builds carries it as [Provider.termGrace], given to
// every child this package starts, so the suite can witness a kill without
// waiting it out.
const termGrace = 5 * time.Second

// stderrTail is how many lines of a failed child's stderr are reported.
//
// A harness that crashes on startup prints a stack trace; the first line names
// the failure and the rest names the vendor's own internals. Fifty lines
// carries a real Node or Rust trace intact while keeping one bad provider out
// of the log budget for every other seat. Same figure the MCP supervisor uses.
const stderrTail = 50

// invocation is one harness call, fully resolved.
//
// Its env is the child's WHOLE environment, from [buildEnv]. That, its outDir
// and its grace are required: a run without one is refused ([childrun.Start]).
type invocation struct {
	binary  harnessprofile.Binary
	args    []string
	stdin   string
	dir     string
	env     []string
	timeout time.Duration

	// outDir is where the child's output files are made ([childrun.Spec.OutDir]):
	// the call's directory for a call and what runs inside it, the workspace's
	// captures directory for a child no call owns.
	outDir string
	// setting names what an operator sets to move outDir —
	// providers.llm.<key>.state_dir — for an error that has to say it.
	setting string
	// credential is a child handed or printing a credential, captured in
	// memory on linux ([childrun.Spec.InMemory]).
	credential bool

	// grace is how long a child signalled to stop has before it is killed —
	// the provider's [Provider.termGrace].
	grace time.Duration

	// onLine, when set, receives each COMPLETE line of stdout as the child
	// writes it, before the call returns. Nil reads stdout only once the
	// child is done.
	//
	// Called from the capture's reader — one goroutine, in
	// order, and run does not return until it has finished, so it never runs
	// concurrently with the caller's own use of the result.
	onLine func(string)

	// lineStream is a stdout of JSONL events: the profile's output for a
	// text function, its route's for a run with tools. A line stream that
	// ends inside an event is refused ([childrun.Result.CutLine]), and a whole last
	// event written without its line break is read as a line.
	lineStream bool

	// readToEnd reads stdout to its end, every line delivered past
	// [childrun.MaxOutput] too, keeping as much from its start: a run whose
	// record is its stdout, read as it goes. Otherwise stdout is one answer,
	// ended there.
	readToEnd bool

	// clock bounds the child by stretches of model work — see [stretch].
	// Nil: timeout bounds the whole run, as one stretch nothing pauses.
	clock *stretch

	// stop ends the run when it is closed: whoever asked for it is done with
	// it. The child is stopped the way a timeout stops it — its group
	// signalled, a grace, then killed — and the result says so
	// ([rawResult.stopped]). Nil never closes.
	stop <-chan struct{}

	// failOn are sentinels which, written on stderr, mean the harness is
	// running without the confinement its profile gave it: the first line
	// carrying one stops the run at once — see
	// [harnessprofile.Profile.FailureMarkers].
	failOn []string

	// spent, where set, has the run's log followed, and the run ended at the
	// first line of it that says the plan is spent.
	spent *spentLog

	// box is where the child runs, nil for this machine.
	box *boxedRun

	// hooks and janitor are the provider's: the suite's seams, and where a
	// capture something still holds at the end goes.
	hooks   *runHooks
	janitor *childrun.Janitor
}

// runHooks are the suite's seams in a run: its child's own, and what [run] was
// asked for. Nil is the platform.
type runHooks struct {
	childrun.Hooks

	// limited is told each child's arguments and how long it is given.
	limited func(args []string, limit time.Duration)
}

// child is the seams of the child a run starts.
func (h *runHooks) child() *childrun.Hooks {
	if h == nil {
		return nil
	}
	return &h.Hooks
}

// starting tells the suite of a command about to start on the operator's
// terminal ([Provider.runInCredentialHome]), which no run of a child is.
func (h *runHooks) starting(cmd *exec.Cmd) {
	if h != nil && h.Starting != nil {
		h.Starting(cmd)
	}
}

// errHostStopped is the cause a run's context is cancelled with when whoever
// asked for the run closed [invocation.stop].
var errHostStopped = errors.New("the run was stopped by the engine")

// failureMarkerError is the cause a run's context is cancelled with when the
// harness wrote one of [invocation.failOn] on stderr.
type failureMarkerError struct{ line string }

func (e *failureMarkerError) Error() string {
	return "the harness reported its confinement failed to load: " + e.line
}

// markerWatch is the line callback of a stderr read for failure markers: it
// calls stop with the first line carrying one of the markers, once. Every
// line is delivered to it, past what the stream keeps too, so a marker
// written late in a long stderr still stops the run.
func markerWatch(markers []string, stop func(line string)) func(string) {
	var once sync.Once
	return func(line string) {
		for _, m := range markers {
			if strings.Contains(line, m) {
				once.Do(func() { stop(strings.TrimSpace(line)) })
				return
			}
		}
	}
}

// rawResult is what a child produced, and what the engine ended it for.
type rawResult struct {
	childrun.Result

	// timedOut reports that the wall-clock cap fired, which is a different
	// fact from the context the caller passed being cancelled.
	timedOut bool

	// stopped reports a child stopped because [invocation.stop] closed
	// before it exited — whoever asked for the run ended it.
	stopped bool

	// failureMarker is the stderr line that carried one of
	// [invocation.failOn], which stopped the run; "" for none.
	failureMarker string

	// spentLine is the line of the harness's log that said its plan is spent, by
	// which the run was ended; "" for none, and for a run that ended by itself.
	spentLine string

	// record is the harness's record's own reports of how the run ended, one
	// a line, where its profile reads one there ([recordEvents]); "" otherwise.
	record string
}

// answered reports whether the run ended on an answer, said being its model's
// last words: the harness did not report it failed, and what it printed was
// read whole. An answer of nothing is none here, since nothing in it shows that
// the model was reached.
func (r *rawResult) answered(said string, failed bool) bool {
	return !failed && strings.TrimSpace(said) != "" && r.Unfinished() == ""
}

// run executes one invocation ([childrun.Run]) under its clock, its stop and the
// lines that end it, and says which of them did.
//
// AN ERROR MEANS NO CHILD RAN. Whatever happened to a child that did start is
// in the result: reading every error as "could not start" stopped a seat's
// fallback chain on a harness that printed a whole answer and exited 0
// ([Provider.Complete]).
func run(ctx context.Context, in invocation) (*rawResult, error) {
	// ONE CLOCK FOR EVERY RUN: a text call's is never paused, so its one
	// stretch is the whole call — see [stretch].
	clock := in.clock
	if clock == nil {
		clock = newStretch(in.timeout)
	}
	if in.hooks != nil && in.hooks.limited != nil {
		in.hooks.limited(in.args, in.timeout)
	}
	defer clock.stop()
	callCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	var marker atomic.Pointer[string]
	var onErr func(string)
	if len(in.failOn) > 0 {
		onErr = markerWatch(in.failOn, func(line string) {
			marker.Store(&line)
			cancel(&failureMarkerError{line: line})
		})
	}
	line, endLog := in.spent.follow(func() { cancel(errPlanSpent) })
	defer endLog()
	out := childrun.Stream{Kind: childrun.OneAnswer, OnLine: in.onLine}
	if in.readToEnd {
		out.Kind, out.Keep = childrun.ReadToEnd, childrun.MaxOutput
	}
	if in.lineStream {
		out.Last = childrun.LastLineEvent
	}
	var stdin io.Reader
	if in.stdin != "" {
		stdin = strings.NewReader(in.stdin)
	}
	start := childrun.Run
	if in.box != nil {
		start = in.box.run
	}
	ended, err := start(callCtx, childrun.Spec{
		Binary: string(in.binary), Args: in.args, Dir: in.dir, Env: in.env, Stdin: stdin,
		OutDir: in.outDir, Setting: in.setting, InMemory: in.credential,
		Out:   out,
		Err:   childrun.Stream{Kind: childrun.ReadToEnd, Keep: childrun.MaxOutput, OnLine: onErr},
		Grace: in.grace, Hooks: in.hooks.child(), Janitor: in.janitor,
		Started: func() {
			clock.start()
			go func() {
				// The clock running out and the caller ending the run end it
				// the way the call's context ending does, each under a cause
				// of its own, so the result can say which it was.
				select {
				case <-clock.expired():
					cancel(errStretch)
				case <-in.stop:
					cancel(errHostStopped)
				case <-callCtx.Done():
				}
			}()
		},
	})
	if err != nil {
		if in.box != nil {
			return nil, err // what became of its box: nothing was started here
		}
		return nil, fmt.Errorf("harness: starting %q: %w", in.binary, err)
	}
	res := &rawResult{
		Result: *ended,
		// The clock running out, or the caller's own deadline — both a
		// call that ran out of time rather than one somebody stopped.
		timedOut: errors.Is(ended.Cause, errStretch) || ended.Overran,
		// Only a child still running when the stop came: one that exited
		// on its own a moment before was not stopped, whatever followed.
		stopped: !ended.Exited && errors.Is(ended.Cause, errHostStopped),
	}
	if !ended.Exited && errors.Is(ended.Cause, errPlanSpent) {
		res.spentLine = *line.Load()
	}
	// AFTER THE LAST READ, which may be where the marker line was read: a
	// harness that wrote it and exited at once is read to its end only now.
	if line := marker.Load(); line != nil {
		res.failureMarker = *line
	}
	if res.Shrunk != "" {
		log.WarnContext(ctx, "harness_output_shrank", "binary", in.binary, "stream", res.Shrunk)
	}
	for _, s := range []struct {
		stream string
		held   bool
	}{{"stdout", res.HeldStdout}, {"stderr", res.HeldStderr}} {
		// NAMES THE STREAM: the caller refuses an answer on a held stdout,
		// and only this line says that a held stderr cut the diagnosis of a
		// call that otherwise answered, or that the holder escaped the
		// harness's group, so nothing could end it.
		if s.held {
			log.WarnContext(ctx, "harness_output_held", "binary", in.binary,
				"stream", s.stream, "grace", in.grace, "escaped", res.Escaped)
		}
	}
	return res, nil
}

// tail returns the last [stderrTail] lines of s, with a marker when lines
// were dropped.
//
// The depth is a constant rather than a parameter because there is one honest
// answer to "how much of a crashing harness's stderr does an operator need", and
// every caller here is reporting exactly that; a per-call number would be a
// knob nobody has a reason to set differently.
func tail(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= stderrTail {
		return strings.Join(lines, "\n")
	}
	kept := lines[len(lines)-stderrTail:]
	return fmt.Sprintf("… %d earlier lines omitted …\n%s",
		len(lines)-stderrTail, strings.Join(kept, "\n"))
}

// extract reads a harness's stdout into the answer and its token counts.
type extracted struct {
	text       string
	input      int
	output     int
	cacheRead  int
	cacheWrite int
	// reasoning is reasoning tokens a harness reports APART from output, which
	// the completion adds to the output count — see [harnessprofile.UsagePaths].
	reasoning int
	// reported is false when no usage path resolved, so the counts are
	// estimates. `crewlet llm doctor` prints which of the two a provider
	// gets, because a budget built on estimates is a different promise.
	reported bool
	// failed is the harness's own is_error flag, for a vendor that reports a
	// failure inside a successful exit.
	failed bool
	// says is what the first [harnessprofile.ErrorMatch] the run met with
	// words of its own says of the failure, and unasked whether one it met says
	// the run asked its model nothing.
	says    string
	unasked bool

	// located reports that the profile FOUND where this harness puts its
	// answer: a declared text path resolved to a string, empty or not, or the
	// output mode makes the whole of stdout the answer.
	//
	// THREE-VALUED: "the model answered with nothing" and "this profile does
	// not describe this harness's output" are different facts, and collapsing
	// them into an empty string (a fallback to stdout on empty text) rendered a
	// Claude Code telemetry envelope as the sentence an agent had spoken.
	// Set by [extract] only, so the false zero value claims nothing.
	located bool
}

// extract pulls the answer and the usage out of one harness's stdout.
func extract(p harnessprofile.Profile, stdout string) extracted {
	switch p.EffectiveOutput() {
	case harnessprofile.OutputText:
		// Located by definition: a text profile declares that stdout IS
		// the answer, so there is no path that could fail to resolve.
		return extracted{text: strings.TrimSpace(stdout), located: true}
	case harnessprofile.OutputJSONL:
		return extractStream(p, stdout)
	default:
		return extractObject(p, stdout)
	}
}

// extractObject reads one JSON document.
//
// A harness that printed a banner before its JSON is common enough to handle
// here: the outermost braces are tried when the whole of stdout does not
// parse, which costs nothing and saves an operator an override.
func extractObject(p harnessprofile.Profile, stdout string) extracted {
	doc, ok := decodeObject(strings.TrimSpace(stdout))
	if !ok {
		if bare, found := outermostObject(stdout); found {
			doc, ok = decodeObject(bare)
		}
	}
	if !ok {
		// Not JSON at all: the harness printed prose, which is still an
		// answer. Reporting an unparseable-output error here would fail
		// a turn over a vendor's banner.
		//
		// LOCATED, unlike the resolved-nothing case below: there was no
		// document to look inside, so the whole reply is the answer on
		// the same reading a text profile takes, and in a run the harness
		// reported failed its account of why ([ownWords]).
		return extracted{text: strings.TrimSpace(stdout), located: true}
	}
	text, located := firstString(doc, p.TextPaths)
	out := extracted{text: text, located: located}
	out.failed = firstBool(doc, p.ErrorPaths)
	out.errorMatched(p, doc)
	out.input, out.reported = firstInt(doc, p.Usage.Input)
	if got, ok := firstInt(doc, p.Usage.Output); ok {
		out.output, out.reported = got, true
	}
	out.cacheRead, _ = firstInt(doc, p.Usage.CacheRead)
	out.cacheWrite, _ = firstInt(doc, p.Usage.CacheWrite)
	out.reasoning, _ = firstInt(doc, p.Usage.Reasoning)
	return out
}

// outermostObject returns the span from the first '{' to the last '}'.
func outermostObject(reply string) (string, bool) {
	start := strings.IndexByte(reply, '{')
	end := strings.LastIndexByte(reply, '}')
	if start < 0 || end <= start {
		return "", false
	}
	return reply[start : end+1], true
}

// extractStream reads a JSONL event stream.
//
// Text CONCATENATES in stream order — an event stream spells one answer
// across several events — while usage figures take the LAST value found,
// because a stream reports a running total and the final one is the total.
func extractStream(p harnessprofile.Profile, stdout string) extracted {
	e := streamExtractor{p: p}
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if doc, ok := decodeObject(line); ok {
			e.event(doc)
		}
	}
	return e.result()
}

// streamExtractor is [extractStream] one event at a time: what a JSONL stream
// says about its answer, its failure flag and its usage, read as the lines
// arrive — by the extraction of a finished stdout, and by a run whose record is
// read while it goes ([recordReader]), so the two cannot read one stream two
// ways.
type streamExtractor struct {
	p    harnessprofile.Profile
	out  extracted
	text strings.Builder
}

// event reads one decoded line.
func (e *streamExtractor) event(doc map[string]any) {
	p, out := e.p, &e.out
	if chunk, ok := textOf(p, doc); ok {
		// LOCATED ON THE FIRST EVENT THAT CARRIES THE PATH, even when that
		// event's text is empty: a stream spells one answer across many
		// events and an empty fragment is an ordinary part of one. What
		// matters is whether this profile recognises the stream's shape at
		// all.
		out.located = true
		if chunk != "" {
			if e.text.Len() > 0 {
				e.text.WriteString("\n")
			}
			e.text.WriteString(chunk)
		}
	}
	if firstBool(doc, p.ErrorPaths) {
		out.failed = true
	}
	out.errorMatched(p, doc)
	if got, ok := firstInt(doc, p.Usage.Input); ok {
		out.input, out.reported = got, true
	}
	if got, ok := firstInt(doc, p.Usage.Output); ok {
		out.output, out.reported = got, true
	}
	if got, ok := firstInt(doc, p.Usage.CacheRead); ok {
		out.cacheRead = got
	}
	if got, ok := firstInt(doc, p.Usage.CacheWrite); ok {
		out.cacheWrite = got
	}
	if got, ok := firstInt(doc, p.Usage.Reasoning); ok {
		out.reasoning = got
	}
}

// result is what the stream said, so far.
func (e *streamExtractor) result() extracted {
	out := e.out
	out.text = strings.TrimSpace(e.text.String())
	return out
}

// usageOutcome is what [extracted.applyUsageReport] made of a usage report.
//
// THREE WAYS TO TAKE NOTHING, and only one of them is silent. No report to read
// is a profile that reads none, or a report the place that obtains it already
// failed to get and said so. A report that arrived and could not be read is
// different: the harness did its part and this profile no longer describes what it
// printed — a release that renamed `data.tokens` — so every call is charged an
// estimate, and nothing would say why if this did not.
type usageOutcome int

const (
	// usageNoReport: the profile reads no report, or none arrived.
	usageNoReport usageOutcome = iota
	// usageApplied: both prompt counts came from the report.
	usageApplied
	// usageUndecodable: the report is not one JSON object.
	usageUndecodable
	// usageUnresolved: it decodes, and usage.input and usage.output do not
	// both resolve in it.
	usageUnresolved
)

// unreadable reports whether a report arrived and none of it was taken.
func (o usageOutcome) unreadable() bool {
	return o == usageUndecodable || o == usageUnresolved
}

// String is the reason a warning names.
func (o usageOutcome) String() string {
	switch o {
	case usageApplied:
		return "applied"
	case usageUndecodable:
		return "the report is not one JSON object"
	case usageUnresolved:
		return "usage.input and usage.output do not both resolve in it"
	default:
		return "no report"
	}
}

// applyUsageReport overlays a vendor's SEPARATE usage report on what stdout
// said, for a profile whose harness writes one or prints one to a usage command
// ([harnessprofile.Profile.UsageFileArgs], [harnessprofile.Profile.UsageArgs]),
// and says what it made of it.
//
// BOTH PROMPT COUNTS COME FROM THE FILE OR NEITHER DOES: a partial overlay
// would pair one source's input with another's output, and the sum is what a
// budget is charged. The cache figures are exempt: a provider that caches
// nothing reports neither, and zero is true. Taking nothing leaves the counts
// to stdout, or to the estimate.
func (e *extracted) applyUsageReport(p harnessprofile.Profile, raw string) usageOutcome {
	if !p.ReadsUsageReport() || strings.TrimSpace(raw) == "" {
		return usageNoReport
	}
	doc, ok := decodeObject(strings.TrimSpace(raw))
	if !ok {
		return usageUndecodable
	}
	input, gotInput := firstInt(doc, p.Usage.Input)
	output, gotOutput := firstInt(doc, p.Usage.Output)
	if !gotInput || !gotOutput {
		// The report exists but this profile cannot read both counts
		// out of it, which is drift rather than a zero-token call —
		// better left to what stdout said than charging a real output
		// count against a prompt this build read as zero.
		return usageUnresolved
	}
	e.input, e.output, e.reported = input, output, true
	e.cacheRead, _ = firstInt(doc, p.Usage.CacheRead)
	e.cacheWrite, _ = firstInt(doc, p.Usage.CacheWrite)
	e.reasoning, _ = firstInt(doc, p.Usage.Reasoning)
	return usageApplied
}

// usageSource names the profile field a usage report came through, for the
// warning an unreadable one logs. The two are exclusive
// ([harnessprofile.Profile.Validate]).
func usageSource(p harnessprofile.Profile) string {
	if len(p.UsageFileArgs) > 0 {
		return "usage_file_args"
	}
	return "usage_args"
}

// textOf reads the assistant's text out of ONE line of a jsonl stream,
// honouring the profile's event filter.
//
// A line whose discriminator is not one this profile calls text is not a
// missing path — it is an event about something else, and it must not even
// count as "located": a stream that spliced a tool's output into the reply
// and then repeated the reply would look, to every frame downstream, exactly
// like a model that had said all of it.
func textOf(p harnessprofile.Profile, doc map[string]any) (string, bool) {
	if len(p.EventTypePath) == 0 {
		return firstString(doc, p.TextPaths)
	}
	kind, ok := lookup(doc, p.EventTypePath)
	if !ok {
		return "", false
	}
	name, isString := kind.(string)
	if !isString || !slices.Contains(p.TextEvents, name) {
		return "", false
	}
	return firstString(doc, p.TextPaths)
}

// classifyFailureEvents is the [harnessprofile.MarkerScopeEvents] scope: each
// stdout line decoded, only the harness's own failure events kept, and each
// sentinel compared by EQUALITY with the string at the marker path in one.
//
// NEVER A SUBSTRING SEARCH: OpenCode 2 prints a tool call's arguments as the
// model's own raw JSON, so a model can put any sentinel on stdout on a healthy
// call. It cannot change the type of the event its words arrive in, nor reach
// the marker path of a failure-type event. A line that does not decode, has no
// discriminator, or whose class is not a string is no failure report.
//
// Limit markers before auth markers, as the text scopes do. The operator is
// shown the matched event's whole line.
func classifyFailureEvents(p harnessprofile.Profile, stdout string) (markerHit, bool) {
	type failure struct{ class, line string }
	var failures []failure
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimSpace(line)
		doc, ok := decodeObject(line)
		if !ok {
			continue
		}
		kind, _ := lookup(doc, p.EventTypePath)
		if name, isString := kind.(string); !isString || !slices.Contains(p.MarkerEvents, name) {
			continue
		}
		value, _ := lookup(doc, p.MarkerPath)
		if class, isString := value.(string); isString {
			failures = append(failures, failure{class: class, line: line})
		}
	}
	for _, marker := range p.LimitMarkers {
		for _, f := range failures {
			if f.class == marker.Sentinel {
				return markerHit{Kind: llm.KindRateLimit, Said: f.line, Source: sourceEvent}, true
			}
		}
	}
	for _, marker := range p.AuthMarkers {
		for _, f := range failures {
			if f.class == marker.Sentinel {
				return markerHit{Kind: llm.KindAuth, Said: f.line, Source: sourceEvent}, true
			}
		}
	}
	return markerHit{}, false
}

// limitEventHit is one decoded event of stdout or the record (in) read as the
// harness's own structured limit report ([harnessprofile.LimitEvent]), when it
// meets every condition of one looked for there: the vendor's sentence is the
// string at the event's said path, or the whole line where it names none, and
// the reset is read from that sentence as of the run's end, in its zone.
// [classifyEvents] walks both.
func limitEventHit(
	p harnessprofile.Profile, in harnessprofile.EventSource, doc map[string]any, line string, out harnessOutput,
) (markerHit, bool) {
	for _, event := range p.LimitEvents {
		if event.In != in || !matches(doc, event.Match) {
			continue
		}
		said := line
		if text, found := textAt(doc, event.SaidPath); found {
			said = text
		}
		return markerHit{Kind: llm.KindRateLimit, Reset: resetAt(said, event.Reset, out.at, out.zone),
			Said: said, Source: sourceEvent}, true
	}
	return markerHit{}, false
}

func decodeObject(s string) (map[string]any, bool) {
	if s == "" || s[0] != '{' {
		return nil, false
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(s), &doc); err != nil {
		return nil, false
	}
	return doc, true
}

// lookup walks one path into a decoded document.
func lookup(doc map[string]any, path harnessprofile.Path) (any, bool) {
	var current any = doc
	for _, step := range path {
		next, ok := child(current, step)
		if !ok {
			return nil, false
		}
		current = next
	}
	return current, true
}

// child is one step of a path: an object's member by key, or an array's
// element by decimal index.
func child(node any, step string) (any, bool) {
	switch n := node.(type) {
	case map[string]any:
		next, ok := n[step]
		return next, ok
	case []any:
		idx, err := strconv.Atoi(step)
		if err != nil || idx < 0 || idx >= len(n) {
			return nil, false
		}
		return n[idx], true
	default:
		return nil, false
	}
}

// members is every value of an object or an array, for a
// [harnessprofile.PathEvery] step; nothing else has members.
func members(node any) []any {
	switch n := node.(type) {
	case map[string]any:
		out := make([]any, 0, len(n))
		for _, v := range n {
			out = append(out, v)
		}
		return out
	case []any:
		return n
	default:
		return nil
	}
}

// firstString reads the answer out of a decoded document, and reports whether
// any declared path RESOLVED at all.
//
// The bool differs from a non-empty return: a path resolving to "" means the
// harness answered with nothing, one resolving to nothing means the profile no
// longer describes the harness; collapsing them hands telemetry back as the
// model's words ([extracted.located]).
//
// A resolved-but-empty path does NOT stop the walk: `text_paths` is a list so
// a vendor that moved a field needs no override, and an empty first path falls
// through to the next. The first NON-EMPTY hit wins; an all-empty walk still
// reports located.
func firstString(doc map[string]any, paths []harnessprofile.Path) (string, bool) {
	located := false
	for _, path := range paths {
		v, ok := lookup(doc, path)
		if !ok {
			continue
		}
		s, isString := v.(string)
		if !isString {
			continue
		}
		located = true
		if s != "" {
			return s, true
		}
	}
	return "", located
}

func firstBool(doc map[string]any, paths []harnessprofile.Path) bool {
	for _, path := range paths {
		v, ok := lookup(doc, path)
		if !ok {
			continue
		}
		if b, isBool := v.(bool); isBool {
			return b
		}
	}
	return false
}

// firstInt reads a token count: the first path that resolves to one wins.
func firstInt(doc map[string]any, paths []harnessprofile.Path) (int, bool) {
	for _, path := range paths {
		if n, ok := countAt(doc, path); ok {
			return n, true
		}
	}
	return 0, false
}

// countAt reads the count one path names. At a [harnessprofile.PathEvery] step it
// is the SUM of the count the rest of the path names under every member, and it
// resolves when at least one member's does: a member without the count (a model
// a call never billed) adds nothing, and a path no member resolves is a profile
// that no longer describes its harness, which the caller turns into an estimate
// rather than a zero.
func countAt(node any, path harnessprofile.Path) (int, bool) {
	for i, step := range path {
		if step == harnessprofile.PathEvery {
			sum, found := 0, false
			for _, member := range members(node) {
				if n, ok := countAt(member, path[i+1:]); ok {
					sum, found = sum+n, true
				}
			}
			return sum, found
		}
		next, ok := child(node, step)
		if !ok {
			return 0, false
		}
		node = next
	}
	return asCount(node)
}

// asCount reads one count, accepting the float64 every JSON number decodes to
// as well as a string, which some harnesses emit for large counts.
func asCount(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case json.Number:
		if parsed, err := n.Int64(); err == nil {
			return int(parsed), true
		}
	case string:
		if parsed, err := strconv.Atoi(n); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

// errorMatched marks the run failed where doc is a line one of the profile's
// [harnessprofile.Profile.ErrorMatch] picks out, keeping the first words one
// of them says.
func (e *extracted) errorMatched(p harnessprofile.Profile, doc map[string]any) {
	for _, m := range p.ErrorMatch {
		if matches(doc, m.Match) {
			e.failed, e.unasked = true, e.unasked || m.Unasked
			if e.says == "" {
				e.says = m.Says
			}
		}
	}
}
