package executor

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// MaxCodexSocketPath is the longest socket path a Codex run is started with.
const MaxCodexSocketPath = maxCodexSocketPath

// ClaudeAutoPolls is how often a run's script polls the question of its harness's mode, at most.
const ClaudeAutoPolls = claudeAutoPolls

// ClearOf is the last command box was handed that removes a prior run's files, its wrapper
// ([Paths.Launch]) among them: a launch's later steps clear a file of their own by name too
// ([ClearedPaths]). It fails t where there was none.
func ClearOf(t testing.TB, box *sandbox.FakeSandbox) string {
	t.Helper()
	launch := shellword.Quote(PathsFor(box).Launch())
	for _, e := range slices.Backward(box.Execs()) {
		if gone, _ := ClearedPaths(e.Command); slices.Contains(gone, launch) {
			return e.Command
		}
	}
	t.Fatal("the box was handed no clear of a prior run's files")
	return ""
}

// ClearedPaths is the quoted paths a clear removes, each whatever a run left
// there ([clearLaunchFiles]), run alone or within a command
// ([Runner.ClearArtifacts]); false where cmd holds no such clear.
func ClearedPaths(cmd string) ([]string, bool) {
	_, list, ok := strings.Cut(cmd, "cl=0; clo=; for f in ")
	if !ok {
		return nil, false
	}
	list, _, ok = strings.Cut(list, "; do ")
	return strings.Fields(list), ok
}

// GoneFunction is the script text defining `gone` ([goneFunction]).
const GoneFunction = goneFunction

// CodexStartHelper is the script text starting the note helper of a Codex run in
// a session of its own, and the guard beside it ([codexStartHelper]).
func CodexStartHelper(req sandbox.RunRequest, paths Paths) string {
	return codexStartHelper(req, Session{}, paths)
}

// WriteHostProgram is [writeHostProgram] at 0700, for the stand-ins the
// external cases write.
func WriteHostProgram(t *testing.T, path, script string) {
	writeHostProgram(t, path, []byte(script), 0o700)
}

// Watcher is a loop beside a run's harness ([watcher]) that only polls, by
// [watcherPoll], and the end it is stopped with ([endFunction]) at stop.
func Watcher(pid string, stop time.Duration) string {
	start, _ := watcher(pid, "while :; do "+watcherPoll+"; done")
	return endFunction(stop) + start
}

// Bounded holds r's failure — the end of the error stream it shows, and the
// whole failure it composes — to failure bytes, and the lines of an event
// stream it reads to line bytes, and returns r.
//
// For the cases past a bound (a failure past two mebibytes, a line past
// thirty-two), which at the real figures build and redact megabytes under
// -race: each runs at a bound it can fill and sizes its writes from it, and
// [TestARunnerReadsToTheEnginesOwnBounds] holds the real figures.
func Bounded(r *Runner, failure, line int) *Runner {
	r.failureBound, r.lineBound = failure, line
	return r
}

// Clocked has r bound a pack's release and its read of an error stream
// ([sandbox.FailureReadWait]) by now rather than the wall clock
// ([releaseContext]), and returns r: a case holds the release's deadline to the
// one its rule gives exactly, however long its take ran, and a read past its
// wait without waiting.
func Clocked(r *Runner, now func() time.Time) *Runner {
	r.now = now
	return r
}

// PackReleaseFloor is the least a pack's release is given.
const PackReleaseFloor = packReleaseFloor

// HumanSize is a byte count as the notes a run's failure writes say it.
func HumanSize(n int64) string { return humanSize(n) }

// UnreadNote is the line standing where the error stream's first bytes were
// left out of what was shown.
func UnreadNote(unread int64) string { return unreadNote(unread, false) }

// MaxLineBytes is the line bound every runner New builds reads to.
const MaxLineBytes = maxLineBytes

// NoteHelperUname is what a box is asked for its note helper's build.
const NoteHelperUname = noteHelperUname

// NoHelperBuildFix is where a run refused for want of a note helper build can
// run instead.
const NoHelperBuildFix = noHelperBuildFix

// ClaudeResultModelsMax is the most models a Claude Code result's spend model
// by model is read for.
const ClaudeResultModelsMax = claudeResultModelsMax

// OpenCodeTimes is the waits a timed case runs a run's script at
// ([OpenCodeScriptTimed]); a field left zero is [OpenCode.Script]'s own.
type OpenCodeTimes struct {
	// Listen is how long the script waits for its server to listen, MCP for
	// its MCP servers to connect, Sync how often it exports a login it was
	// given, and Stop how long it gives a process of its own to go.
	Listen, MCP, Sync, Stop time.Duration
	// Call and SessionCall are how long it waits for each kind of call to its
	// own server ([openCodeBounded]), and Pass for OpenCode's own work after the
	// run ([openCodePass]).
	Call, SessionCall, Pass time.Duration
	// Clock is the command the script reads the time from, in whole seconds.
	Clock string
}

// OpenCodeScriptTimed is [OpenCode.Script] with the script run at times —
// for the cases about a wait running out, a sync coming round or a stop that
// must not wait, at lengths a test can tell apart.
func OpenCodeScriptTimed(req sandbox.RunRequest, session Session, paths Paths, times OpenCodeTimes) string {
	return openCodeScript(req, session, paths, times.orRun())
}

// orRun is t with a run's own value for each it leaves unset.
func (t OpenCodeTimes) orRun() openCodeTimes {
	run := openCodeRunTimes()
	return openCodeTimes{
		listen: cmp.Or(t.Listen, run.listen), mcp: cmp.Or(t.MCP, run.mcp),
		sync: cmp.Or(t.Sync, run.sync), stop: cmp.Or(t.Stop, run.stop),
		call: cmp.Or(t.Call, run.call), sessionCall: cmp.Or(t.SessionCall, run.sessionCall),
		pass: cmp.Or(t.Pass, run.pass), clock: cmp.Or(t.Clock, run.clock),
	}
}

// RecordStart is where the run a session record names began in its session,
// as the record says it ([parseSessionRecord]): whether it began the session,
// and the message it began after.
func RecordStart(text string) (began bool, after string) {
	start, _ := parseSessionRecord(text).runStart(OpenCode{})
	return start.Began, start.After
}

// RecordStarts is where the run a session record names began, read as h's
// archive reads it ([sessionRecord.runStart]): a message or a chat file's lines.
func RecordStarts(h Harness, text string) (sandbox.RunStart, sandbox.LinePrefix) {
	return parseSessionRecord(text).runStart(h)
}

// SessionRecordOf is the record of a run that worked in session, as
// [Runner.packNow] hands it to a pack.
func SessionRecordOf(session string) sessionRecord { return sessionRecord{id: session} }

// OpenCodeCursorTail is how much of a list answer's end a run's script reads
// its cursor from ([openCodeCursor]).
const OpenCodeCursorTail = openCodeCursorTail

// OpenCodeEndPath is the most a run's script spends after an end request
// reaches it while its harness runs, at the waits Command runs it at
// ([openCodeEndPath]).
func OpenCodeEndPath() time.Duration { return openCodeEndPath(openCodeRunTimes()) }

// OpenCodeTreeSessions is the most sessions a run's usage line lists
// ([openCodeTreeSessions]).
const OpenCodeTreeSessions = openCodeTreeSessions

// OpenCodeEndCallTags is the tags of every call a run's script makes to its own
// server that no end request ends ([openCodeEndCalls]), sorted.
func OpenCodeEndCallTags() []string {
	return slices.Sorted(maps.Keys(openCodeEndCalls(openCodeRunTimes())))
}

// HermesEndPath is the most a Hermes run's script spends after an end request
// reaches it while its client runs, at the waits Command runs it at
// ([hermesEndPath]).
func HermesEndPath() time.Duration { return hermesEndPath(hermesRunTimes()) }

// RelayStep is the job's browser relay step in the box whose paths are paths
// ([relayStep]): start, run just before the harness, and stop, once it is over.
func RelayStep(paths Paths) (start, stop string) { return relayStep(paths) }

// EndFunction is the script's `end PID [again]`, at stop ([endFunction]): for a
// case that runs a piece of a script that ends what it started.
func EndFunction(stop time.Duration) string { return endFunction(stop) }

// EndsAsItStarts are the pieces of a run's script that run harness under the end protocol,
// ended within stop after the step first: what opens it, and the launch, which leaves code
// and endedas.
func EndsAsItStarts(p Paths, harness, first string, stop time.Duration) (open, launch string) {
	return endPrologue(p, stop) + endHarness(first) + "k=no\n", launchHarness(harness, p)
}

// StepBefore is a step a script takes in the background before its harness, ended there on
// request.
func StepBefore(p Paths, command string) string {
	return endBefore(p) + awaited(command, "endbefore", p)
}

// HeldRuns is the launch of each harness that is a function of its script, by the
// function's name, running harness as its client.
func HeldRuns(p Paths, harness string) map[string]string {
	return map[string]string{
		"codexrun": "codex() { " + harness + "; }\n" + codexRun(p, 0, false, codexMemoryWait{}) +
			launchFunction(`codexrun "$@"`, "", p),
		"hermesrun": hermesHeldRun(sandbox.RunRequest{Hold: "http://127.0.0.1:1/hold"}, p, harness) +
			launchFunction(`hermesrun "$@"`, "", p),
	}
}

// RelayPrologue is the relay's variables and the functions that tell whether
// $relay is still the relay ([relayPrologue]), which a relay step's piece of
// a script runs behind.
func RelayPrologue() string { return relayPrologue() }

// EndHarness is the script's `endharness`, with first as its runner's first
// step ([endHarness]).
func EndHarness(first string) string { return endHarness(first) }

// ClaudeCodeScriptTimed is [ClaudeCode.Script] with the harness given stop to
// go once its run is asked to end, rather than [sandbox.JobStopGrace]: for the
// cases about a harness that outlives its grace, at a length a test can wait
// out.
func ClaudeCodeScriptTimed(req sandbox.RunRequest, session Session, paths Paths, configPath string,
	stop time.Duration) string {
	return claudeScript(req, session, paths, configPath, stop)
}

// ClaudeProjectDir is the project directory every Claude Code run in a box
// files its sessions under, and the archive formats each harness's run packs its
// session in: what a test reads a box's layout and a capture by.
const (
	ClaudeProjectDir      = claudeProjectDir
	ClaudeArchiveFormat   = claudeArchiveFormat
	OpenCodeArchiveFormat = openCodeArchiveFormat
	QwenArchiveFormat     = qwenArchiveFormat
	CodexArchiveFormat    = codexArchiveFormat
)

// HeldPlainMax is the most plaintext a pack beside a working harness packs
// ([heldPlainMax]): what a case sizes a session past it by.
const HeldPlainMax = heldPlainMax

// OpenCodeSaveRoom defines the shell functions an OpenCode save reads its box's
// room and its need by ([openCodeSaveRoom]): what a case feeds memory lines.
var OpenCodeSaveRoom = openCodeSaveRoom

// OpenCodeStops is a run's script's stops ([openCodeStops]) beside the end they
// stop with ([endFunction]) at stop, and OpenCodeExporter its login exporter
// ([openCodeExporter]) at sync into file: a case about stopping the exporter
// runs the two alone, since a run of the whole script cannot choose the
// instant it is stopped.
func OpenCodeStops(stop time.Duration) string { return endFunction(stop) + openCodeStops(Paths{}) }

// OpenCodeExporter is [OpenCodeStops]' other half.
func OpenCodeExporter(sync time.Duration, file string) string {
	return openCodeExporter(sync, file)
}

// OpenCodeBounded is a run's script's calls to its own server
// ([openCodeBounded]) at times, for a case that runs an exporter's.
func OpenCodeBounded(paths Paths, times OpenCodeTimes) string {
	return openCodeBounded(paths, times.orRun())
}

// JSONStringify is how a run's script spells a server name it looks for in an
// OpenCode answer.
func JSONStringify(s string) string { return jsonStringify(s) }

// ClaudeHookContext is what Claude Code puts after an event's name before a
// hook's additional context, and ClaudeNoteEvents the events a run's notes are
// taken at — what a test holds the instruction and the measured placements to.
const ClaudeHookContext = claudeHookContext

var ClaudeNoteEvents = []string{claudeEventToolBatch, claudeEventFinish}

// The sentences a malformed archive is said in ([MalformedArchiveError.Why]),
// one for each way an archive is not what its format describes.
const (
	WhyNotGzip   = whyNotGzip
	WhyCorrupt   = whyCorrupt
	WhyCutShort  = whyCutShort
	WhyNotTar    = whyNotTar
	WhyNotExport = whyNotExport
)

// ReadTranscriptWithin is [ReadTranscript] held to bounds: the cases about a
// bound run at one they can fill — a page of three entries, a read budget of a
// few kibibytes — and leave the engine's own to
// [TestTheTranscriptBoundsAreTheEnginesOwn].
func ReadTranscriptWithin(ctx context.Context, harness string, format int,
	open func(context.Context) (io.ReadCloser, error), from int,
	bounds TranscriptBounds) (Transcript, error) {
	return readTranscript(ctx, harness, format, open, from, ReadByPerson, bounds, TranscriptFilter{})
}

// ReadTranscriptFiltered is [ReadTranscriptAs] for a seat, held to bounds:
// for the cases about a filter at a bound they can fill.
func ReadTranscriptFiltered(ctx context.Context, harness string, format int,
	open func(context.Context) (io.ReadCloser, error), from int, bounds TranscriptBounds,
	filter TranscriptFilter) (Transcript, error) {
	return readTranscript(ctx, harness, format, open, from, ReadBySeat, bounds, filter)
}

// SparseBomb is a gzipped tar whose one member is named as a session's
// transcript and is a sparse file declaring size bytes, every one of them a
// hole: a few blocks of archive that hand their reader size bytes the archive
// does not hold ([sparseMember]).
func SparseBomb(t *testing.T, size int64) []byte { return sparseBomb(t, size) }

// TranscriptReadsHeld is how many of the process's [TranscriptReadsAtOnce]
// slots reads hold now: what a case reads to see a slot taken before an
// archive opens and given back only once it is closed.
func TranscriptReadsHeld() int { return len(transcriptReads) }

// SeatTranscriptReadsHeld is how many of the seats' [SeatTranscriptReadsAtOnce]
// slots reads hold now.
func SeatTranscriptReadsHeld() int { return len(seatTranscriptReads) }

// HoldingsReadsHeld is how many of the readings' [HoldingsReadsAtOnce] slots
// are held.
func HoldingsReadsHeld() int { return len(holdingsReads) }

// The Crewlet trailers' keys, for the cases that read a commit's trailers.
const (
	SeatTrailer     = seatTrailer
	RunTrailer      = runTrailer
	WorkItemTrailer = workItemTrailer
)

// AttributionHook is the hook a run asking for a is handed in the hooks
// directory hooks, byte for byte, or the refusal its start would answer.
func AttributionHook(a sandbox.CommitAttribution, hooks string) ([]byte, error) {
	trailers, err := attributionTrailers(a)
	if err != nil {
		return nil, err
	}
	return attributionHook(trailers, hooks), nil
}

// HooksParameter is the GIT_CONFIG_PARAMETERS item a run's wrapper points git
// at the hooks directory hooks with ([hooksParameter]).
func HooksParameter(hooks string) string { return hooksParameter(hooks) }

// ClaudeNoProxyHolder stands in a run's settings for its NO_PROXY list until
// the script merges it ([claudeNoProxyHolder]).
const ClaudeNoProxyHolder = claudeNoProxyHolder

// ClaudeSkillsFloor, ClaudeNotesFloor and ClaudeSettingsPinFloor are the
// oldest Claude Code releases a run is started with its skills' plugin, and the
// settings that keep its hook on, with its notes' hooks, and with its settings'
// pinned copy ([claudeSkillsFloor], [claudeNotesFloor],
// [claudeSettingsPinFloor]).
const (
	ClaudeSkillsFloor      = claudeSkillsFloor
	ClaudeNotesFloor       = claudeNotesFloor
	ClaudeSettingsPinFloor = claudeSettingsPinFloor
	ClaudeAddressHolder    = claudeAddressHolder
)

// ReleaseAtLeast reports whether a Claude Code release is at or after floor,
// as every gate on the engine's side reads one ([releaseAtLeast]).
func ReleaseAtLeast(version, floor string) bool { return releaseAtLeast(version, floor) }

// SkippedLine, handed to [StreamRequest] as a line, is one past the stream's
// bound ([MaxLineBytes]) rather than a line read.
const SkippedLine = "\x00a line past the stream's bound"

// StreamRequest is what h's decoder reads off a stream of lines of the newest
// request of the session its run worked in ([contextReader]): the measure, and
// where there is none, why, and whether that is a reading that failed, as the
// collection logs it at warning.
func StreamRequest(h Harness, lines ...string) (sandbox.RequestMeasure, string, bool) {
	dec := h.Events()
	for _, line := range lines {
		if line == SkippedLine {
			dec.Skipped(LongLine{Size: int64(maxLineBytes) + 1, Bound: maxLineBytes})
			continue
		}
		dec.Line([]byte(line))
	}
	reader, ok := dec.(contextReader)
	if !ok {
		return sandbox.RequestMeasure{}, "the harness's decoder reads no request", false
	}
	read := reader.request()
	return read.measure, read.why, read.failed
}

// FollowedNames is how many message ids an OpenCode decoder holds while a live
// reading follows it ([openCodeEvents.named]): first read before the reading
// first takes its entries, and the rest after, counted before it takes them
// again.
func FollowedNames(first string, rest ...string) int {
	d := &openCodeEvents{}
	d.Line([]byte(first))
	_ = d.Entries(false)
	for _, line := range rest {
		d.Line([]byte(line))
	}
	return d.named.len()
}

// OpenCodeContextPages and OpenCodeContextBytes are the most pages, and bytes
// in all, a run's script asks of its session's message list; and
// OpenCodeContextEvent the type of the lines it prints them in.
const (
	OpenCodeContextPages = openCodeContextPages
	OpenCodeContextBytes = openCodeContextBytes
	OpenCodeContextEvent = openCodeContextEvent
)

// ClaudeConfirmsATake is Claude Code's case of the note contract's confirm path
// (TestANoteServedIsConfirmedOffItsJobsOwnRecord): its hooks' records name the
// takes asked, each event held to its type.
func ClaudeConfirmsATake(t *testing.T) {
	t.Run("a hook record names only the takes it was asked", hookRecordNamesOnlyTheTakesItWasAsked)
	t.Run("a hook's event is held to its type", hooksEventIsHeldToItsType)
}

// RunnerNamed is a runner driving the harness this build names name.
func RunnerNamed(name string) *Runner { return New(harnessNamed(name)) }

// ReadQwenSession is the transcript a Qwen Code chat file reads as
// ([transcriptBuilder.qwenSession]), held to bounds.
func ReadQwenSession(ctx context.Context, raw []byte, bounds TranscriptBounds) (Transcript, error) {
	b := newTranscriptBuilder(0, bounds, TranscriptFilter{})
	if err := b.qwenSession(ctx, bytes.NewReader(raw)); err != nil && !errors.Is(err, errTranscriptPage) {
		return Transcript{}, err
	}
	return Transcript{Entries: b.entries, Places: b.places, From: b.from, Next: b.next, Cut: b.cut}, nil
}

// MeterCount is the count h's take meters archive at, release the box's word
// on the release that wrote it ([carrier.meter]).
func MeterCount(h Harness, release string, archive io.Reader) *sandbox.ResumedCount {
	read, _ := h.(carrier).meter(context.Background(), archive, "", release, new(passBudget))
	return read.count
}

// ClaudeBoxBytes is the most a resumed Claude Code run adds to its session
// beside its brief before its first request ([claudeBoxBytes]).
const ClaudeBoxBytes = claudeBoxBytes

// QwenReminderBytes is the bytes a Qwen Code box point hands over beside the
// brief at least: its dated reminder ([qwenReminderBytes]).
const QwenReminderBytes = qwenReminderBytes

// QwenClearsAt is the tool answers' size past which Qwen Code clears the
// oldest at its first request ([qwenClearsAt]), and QwenSyntheticFailureBytes
// the failure it hands an unanswered call ([qwenSyntheticFailureBytes]).
const (
	QwenClearsAt              = qwenClearsAt
	QwenSyntheticFailureBytes = qwenSyntheticFailureBytes
)

// EachLine is [eachLine], for the cases of a line past a bound the suite
// lowers.
func EachLine(r io.Reader, dec Decoder, bound int) error { return eachLine(r, dec, bound) }

// CollectedCount is what [Runner.Collect] counts of stream, read whole through
// its own reading of an event stream.
func CollectedCount(r *Runner, stream []byte) (sandbox.RequestCount, error) {
	events := r.newEventReading(false)
	read, err := r.decodeLines(bytes.NewReader(stream), &events, func() bool { return true })
	return sandbox.RequestCount{Requests: read.requests, Main: read.main, InFlight: read.inFlight, Undecided: read.undecided}, err
}

// RecordReadBytes is the most one read of a record's live count takes.
const RecordReadBytes = recordReadBytes

// Watched is a live count read as the turn caps' watch reads it: where it
// reads the event stream, the stream's count off one reading of it, advanced
// for the count to the stream's end at each read and kept across reads, beside
// what it reads of the box.
type Watched struct {
	runner  *Runner
	count   sandbox.Counter
	reading sandbox.LiveReading
}

// Watch is c, r's live count of a job, read as the watch reads it.
func Watch(r *Runner, c sandbox.Counter) *Watched {
	return &Watched{runner: r, count: c, reading: r.Follow(sandbox.RunHandle{}, redact.NewStageBuffers(1))}
}

// Read is one read of the count in b.
func (w *Watched) Read(ctx context.Context, b sandbox.Sandbox) (sandbox.RequestCount, error) {
	var stream sandbox.RequestCount
	if streamed, _ := w.count.Sources(); streamed {
		for reads := 0; ; reads++ {
			if err := w.reading.Advance(ctx, b, true); err != nil {
				return stream, err
			}
			c := w.reading.Count()
			stream = c.RequestCount
			if c.Behind == 0 {
				break
			}
			if reads > 1<<12 {
				return stream, errors.New("the reading never caught up with its stream")
			}
		}
	}
	return w.count.Read(ctx, b, stream)
}

// CountingBy is r's live count of a job read as the watch reads it, each read
// of a record taking at most readBytes.
func CountingBy(r *Runner, readBytes int64) *Watched {
	c := r.Count(sandbox.RunHandle{})
	switch c := c.(type) {
	case boxOnly:
		switch part := c.part.(type) {
		case *recordCount:
			part.readBytes = readBytes
		case *codexThreadsCount:
			part.root.readBytes = readBytes
		}
	case agentsBeside:
		c.record.readBytes = readBytes
	}
	return Watch(r, c)
}

// RecordCounted reports whether h is counted live off its harness's own
// record of the session rather than its stream.
func RecordCounted(h Harness) bool {
	_, one := h.(recordCounted)
	_, agents := h.(agentsRecorded)
	return one || agents
}

// CounterKept reports whether h is counted live off a counter its run keeps
// ([countersKept]).
func CounterKept(h Harness) bool {
	_, ok := h.(countersKept)
	return ok
}

// CodexRolloutKinds is the rollout lines a Codex run's script appends.
const CodexRolloutKinds = codexRolloutKinds

// MuseTraceNeedle is how a Muse Code run's script picks its traces out.
const MuseTraceNeedle = museTraceNeedle

// CollectedRecordCount is what r's collection counts off its harness's records
// in box beside a stream that counts none of them ([agentsRecorded]), and
// whether one changed while it was read; none for a harness counted off its
// stream.
func CollectedRecordCount(ctx context.Context, r *Runner, box sandbox.Sandbox) (sandbox.RequestCount, bool, error) {
	if !countedBeside(r.harness) {
		return sandbox.RequestCount{}, false, nil
	}
	got, err := r.collectedRecords(ctx, box, sandbox.RequestCount{}, 0)
	return got.count, got.unread == sandbox.WithheldChanged, err
}

// StoreCounted reports whether h is counted off its session store, asked
// through the box.
func StoreCounted(h Harness) bool {
	_, ok := h.(storeCounted)
	return ok
}

// CheckoutSkipLogs is the skip log of every runner that hands its checkouts
// ([checkoutHolder]), by its harness's name.
func CheckoutSkipLogs(p Paths) map[string]string {
	logs := map[string]string{}
	for _, h := range Registered() {
		if c, ok := h.(checkoutHolder); ok {
			logs[h.Name()] = c.checkoutHome(p).skipped()
		}
	}
	return logs
}

// keptHarness is a harness counted also off one counter its run keeps
// ([countersKept]), named in the work directory.
type keptHarness struct {
	Harness
	name string
}

func (k keptHarness) keptCounters() []keptCounter { return []keptCounter{testCounter(k.name)} }

// testCounter is a counter kept at its name in the work directory.
type testCounter string

func (t testCounter) counterPath(p Paths) string { return p.WorkDir() + "/" + string(t) }
func (testCounter) unarmed(turnCap int) string {
	return fmt.Sprintf("this run had a cap of %d and nothing counted its requests", turnCap)
}

// WithKeptCounter is h counted also off a counter kept at name in the work
// directory, beside its stream.
func WithKeptCounter(h Harness, name string) Harness { return keptHarness{Harness: h, name: name} }

// HeldAlone is the heap *reading alone keeps alive, for the checkpoint
// benchmarks: what a forced collection frees once it is let go, the node's
// sets of stage buffers and the box kept, since a reading uses those and does
// not hold them. reading is a pointer so it stays live until let go here.
func HeldAlone(reading *sandbox.LiveReading, sets *redact.StageBuffers, box sandbox.Sandbox) uint64 {
	var with, without runtime.MemStats
	collectTwice()
	runtime.ReadMemStats(&with)
	*reading = nil
	collectTwice()
	runtime.ReadMemStats(&without)
	runtime.KeepAlive(sets)
	runtime.KeepAlive(box)
	return with.HeapAlloc - min(with.HeapAlloc, without.HeapAlloc)
}

// collectTwice collects twice: a pool's objects go only at the second
// collection, so one would count a pool's leavings as the reading's.
func collectTwice() {
	runtime.GC()
	runtime.GC()
}

// KeptAlone is [HeldAlone] for a reading demoted to its count: the heap *kept
// alone keeps alive, the box kept.
func KeptAlone(kept *sandbox.KeptCount, box sandbox.Sandbox) uint64 {
	var with, without runtime.MemStats
	collectTwice()
	runtime.ReadMemStats(&with)
	*kept = nil
	collectTwice()
	runtime.ReadMemStats(&without)
	runtime.KeepAlive(box)
	return with.HeapAlloc - min(with.HeapAlloc, without.HeapAlloc)
}

// HermesCharged is what a Hermes run whose stream is stdout is charged, as its
// collection charges it ([hermesEvents.runSpend]) on the decoder's result.
func HermesCharged(stdout []byte) sandbox.Result {
	dec := &hermesEvents{}
	res := decodeAll(dec, stdout)
	spent, _ := dec.runSpend()
	return spent.on(res)
}

// OpenCodeUnanswered reports whether stdout, an OpenCode run's, says a request
// had no answer as it ended.
func OpenCodeUnanswered(stdout []byte) bool {
	dec := &openCodeEvents{}
	decodeAll(dec, stdout)
	return dec.unanswered()
}

// HermesCarryScript is the carry script a Hermes run's box holds.
var HermesCarryScript = hermesCarryScript

// RecordsDueMark and RecordsReadMark are the lines a script that reads its
// run's records writes before its harness starts and once it has read them.
const (
	RecordsDueMark  = recordsDueMark
	RecordsReadMark = recordsReadMark
)

// LostMeasured is a release a runner's lost requests are read on.
func LostMeasured(name string) string { return lostMeasured(name) }

// CodexLogUnformed is what a run says of a server's log that is not JSON.
const CodexLogUnformed = codexLogUnformed

// LostRequestMark is the line that says a run's harness lost a model request.
const LostRequestMark = lostRequestMark

// LostUnreadMark is the line that says a run's record of its requests was not read.
const LostUnreadMark = lostUnreadMark

// LostHeardMark is the line that says a run's record told of a request sent again.
const LostHeardMark = lostHeardMark

// HermesHooksStandIn is the Python a probe of the plugin loads it under: every
// function a hook was given is kept, and call runs them all in the order they came,
// answering with the first that says something, as Hermes does (0.23.3 and 1.1.1,
// hermes_cli/plugins_dispatch.py and model_tools.py).
const HermesHooksStandIn = `hooks = {}
class Ctx:
    def register_hook(self, name, fn, **kw):
        hooks.setdefault(name, []).append(fn)
def call(name, **kw):
    said = [fn(**kw) for fn in hooks[name]]
    return next((r for r in said if r is not None), None)
`

// NoneSentMark is the line that says a run sent its model no request.
const NoneSentMark = noneSentMark

// DroppedMark is the line that says a reply was dropped for a newer message.
const DroppedMark = droppedMark

// SideMark, SideUnreadMark and RecallLogMissingMark say a side request was given
// up, could not be told on the box's release, or left no log to tell it by.
const (
	SideMark             = sideMark
	SideUnreadMark       = sideUnreadMark
	RecallLogMissingMark = recallLogMissingMark
)

// QwenNamed is the parts of Qwen Code's script that name the file session's
// requests are recorded in ([qwenPointer]), from what the session holds as its
// harness starts ("yes" to continued where it goes on in one) to its end.
func QwenNamed(p Paths, session, continued string) (before, after string) {
	start, stop := qwenPointer(p)
	return "s=" + shellword.Quote(session) + " k=" + continued + "\n" + qwenOwn(p) + "\n" + chatRunStartFrom() + "\n" + qwenRequestsFrom() +
		start, stop
}

// QwenRecallParts are the parts of Qwen Code's script that keep its debug log and
// read it with the session's chat file.
func QwenRecallParts(p Paths) (start, read string) {
	return qwenRecallStart(p), qwenOwn(p) + "\n" + qwenLost() + qwenRecallRead()
}

// ClaudeMemoryEvent is the type of the line that says a run's memory selector ran.
const ClaudeMemoryEvent = claudeMemoryEvent

// ClaudeMemorySeen is where a run's script notes its memory selector's traces.
func (p Paths) ClaudeMemorySeen() string { return p.claudeMemorySeen() }

// ClaudeMemoryLooks is where a run's selector watcher keeps its looks.
func (p Paths) ClaudeMemoryLooks() string { return p.claudeMemoryLooks() }

// ClaudeClear is the clear of every file and directory a Claude Code run
// leaves of its own ([Runner.ClearArtifacts]), run alone.
func (p Paths) ClaudeClear() string {
	return "(" + clearLaunchFiles(p.WorkDir(), append(ClaudeCode{}.artifactFiles(p), ClaudeCode{}.artifactDirs(p)...)...) + ")"
}

// ClaudeMemoryIndex is where Claude Code keeps the seat's memory index.
func (p Paths) ClaudeMemoryIndex() string { return p.claudeMemoryDir() + "/" + claudeMemoryIndex }

// MemoryAnnounced is where a launch names its harness's memory directory for
// the run's script ([Paths.memoryAnnounced]).
func (p Paths) MemoryAnnounced() string { return p.memoryAnnounced() }

// UnansweredMark is the line that says a request had no answer when its run ended.
const UnansweredMark = unansweredMark

// UnreadRecordShell is what a script reads its run's records through.
const UnreadRecordShell = unreadRecordShell

// RecordParts is the parts of h's script that read what the run of session
// spent off its own records: before its harness starts, and once it exits.
func RecordParts(t *testing.T, h Harness, p Paths, session string) (before, after string) {
	before, after = recordParts(t, h, p, session)
	if h.Name() == ClaudeCodeName || h.Name() == QwenCodeName {
		return before, after // its script owes its stream no reading of a record
	}
	return before + recordsDue(), after
}

// CodexMetaLine is the line Codex opens the rollout of thread with, one of session's.
func CodexMetaLine(session, thread string) string {
	return `{"timestamp":"2026-12-16T22:19:32.293Z","ordinal":0,"type":"session_meta","payload":{"session_id":"` + session +
		`","id":"` + thread + `","timestamp":"2026-12-16T22:19:32.289Z"}}` + "\n"
}

func recordParts(t *testing.T, h Harness, p Paths, session string) (before, after string) {
	t.Helper()
	q := shellword.Quote
	s := "s=" + q(session) + "\n"
	switch h.Name() {
	case ClaudeCodeName:
		// The release as `claude --version` prints it, the newest read or
		// crrelease's where a case sets one, so no case runs the machine's claude.
		return s + "claude() { echo \"${crrelease:-2.1.330} (Claude Code)\"; }\n" + claudeRelease +
				"printf 'id %s\\n' \"$s\" > " + q(p.SessionRecord()) + "\n" + claudeTotalsRead +
				claudeMemorySelected(p) + claudeTotalsBefore(p),
			"claudeended() {\n" + claudeEndedRead(p) + "\n}\nclaudeended\n"
	case CodexName:
		// The record, as the launch writes it before the run: a sub-agent's
		// rollout older than it is an earlier run's ([codexSpawned]).
		return "sid=" + q(session) + " tid= before=0 r=\nprintf 'id %s\\n' \"$sid\" > " + q(p.SessionRecord()) + "\n" +
			codexRunStart(p, session), codexFinish(p) + "finish\n"
	case CopilotName:
		return "ev=" + q(p.CopilotHome()+"/"+copilotSessionState+"/"+session+"/events.jsonl") + "\n" +
			copilotJournalAtLaunch(), copilotUsage()
	case GrokName:
		return s + "printf 'id %s\\n' \"$s\" > " + q(p.SessionRecord()) + "\n" + grokRunStart(p), grokDaemonUsage(p)
	case HermesName:
		return "", hermesRecordLines(p)
	case KimiName:
		return s + kimiLinesBefore(p), kimiUsage(p)
	case MuseName:
		childrenBefore, children := museChildUsage(p)
		tracesBefore, traces := museTraces(p)
		return s + childrenBefore + tracesBefore, traces + children
	case QwenCodeName:
		return s + qwenOwn(p) + "\n" + chatRunStartFrom() + "\n" + qwenRequestsFrom(), qwenOwn(p) + "\n" + qwenLost()
	}
	t.Fatalf("%s reads no record by its script", h.Name())
	return "", ""
}

// OverConditions is each runner's [overWatch] condition judged by its stream
// alone, by harness.
func OverConditions(p Paths) map[string]string {
	defs, cond := GrokWatch(p)
	return map[string]string{ClaudeCodeName: claudeOver(p), Copilot{}.Name(): copilotOver(p), Grok{}.Name(): defs + cond}
}

// GrokWatch is Grok Build's [overWatch] condition apart from the functions it
// calls: a case acts between their definition, which takes the log's size at
// the launch, and a look.
func GrokWatch(p Paths) (defs, cond string) {
	return grokAgents(p) + grokTurns(p) + sinceShell(openCodeClock), grokOver(p)
}

// GrokOverStores puts a main session's store whose agent has answered its
// sub-agent's end, heard.sqlite, and one whose agent has yet to, owed.sqlite, in
// dir, with the helper p's run has, and answers the node runtime it runs on.
func GrokOverStores(t *testing.T, p Paths, dir string) string {
	t.Helper()
	untar(t, grokFixture(t, "over.session.tgz"), dir)
	if err := os.WriteFile(p.GrokHelper(), grokHelperScript, 0o600); err != nil {
		t.Fatal(err)
	}
	return grokNodeRuntime(t)
}

// GrokCaptureJob puts in p's memory-v2 a workspace's database holding one
// capture job of status, on the node of runtime (GrokOverStores).
func GrokCaptureJob(t *testing.T, p Paths, runtime, status string) {
	t.Helper()
	grokMemoryDB(t, runtime+"/build/node/bin/node",
		p.GrokHome()+"/memory-v2/workspaces/box-0a1b2c3d", true,
		"INSERT INTO capture_sessions(session_id, safe_session) VALUES ('s', 's')", "INSERT INTO capture_jobs(job_id, session_id, "+
			"from_turn, through_turn, status) VALUES ('cap_1', 's', 0, 0, '"+status+"')")
}

// PutOnSignal is a script's traps for a signal before its harness's
// ([putOnSignal]).
func PutOnSignal(put string) string { return putOnSignal(put) }

// OverScript is a script that runs harness as a runner's does, ended under
// [overWatch] once over holds, its status and what the watch made of it printed.
func OverScript(p Paths, harness, over string) string {
	watch, after := overWatch(p, over, overInterrupt)
	return endPrologue(p, sandbox.JobStopGrace) + endHarness("") + "k=no\n" + launchWatched(harness, watch, p) + after +
		`echo "code $code over ${over:-no}"` + "\n"
}

// AgyEnds is a script that runs harness and ends it as an Antigravity CLI run's does, its
// commands with it, once ready holds and the run's helper calls it over, and prints what the
// watch made of it.
func AgyEnds(p Paths, harness, ready string) string {
	functions, over, stop := agyOver(p)
	watch, after := overWatch(p, ready+" && "+over, stop)
	return endPrologue(p, sandbox.JobStopGrace) + endHarness("") + "k=no\n" + functions + launchWatched(harness, watch, p) + after +
		agyEnds(p) + `echo "code $code over ${over:-no}"` + "\n"
}

// ShellsStopped is the shells stream says the end of a run of h stopped.
func ShellsStopped(h Harness, stream []byte) []string {
	return shellsOf(h, strings.Split(string(stream), "\n"))
}

// SubagentGapOf is how far stream says a run of h fell short of its sub-agents.
func SubagentGapOf(h Harness, stream []byte) types.SubagentGap {
	gap, _ := subagentsOf(h, strings.Split(string(stream), "\n"))
	return gap
}

// MeasuredApart is measuredApart, for a case outside the package.
func MeasuredApart(t *testing.T) bool { return measuredApart(t) }

// RequireApart is requireApart, for a case outside the package.
func RequireApart(t testing.TB) { requireApart(t) }

// HoldHelper is holdHelper, a stand-in hold client, for a case outside the
// package; HoldHeard is holdHeard, what it logged.
func HoldHelper(t *testing.T, words ...string) (helper, log string) { return holdHelper(t, words...) }

// LocalImportsStaged is localImportsStaged, for a case outside the package.
func LocalImportsStaged(t *testing.T, box interface {
	ReadFile(context.Context, string) ([]byte, error)
}, entry string, source []byte) {
	t.Helper()
	localImportsStaged(t, box, entry, source)
}

// HoldHeard is holdHeard, for a case outside the package.
func HoldHeard(t *testing.T, log string) (started map[string]any, lines []map[string]any) {
	return holdHeard(t, log)
}

// TakeOpenings is [takeOpenings].
func TakeOpenings(report map[string]any) map[string]any { return takeOpenings(report) }

// HoldCopilotSettings holds Copilot's settings in box as a run's launch does ([holdHome]).
func HoldCopilotSettings(ctx context.Context, box sandbox.Sandbox) error {
	return holdHome(ctx, box, PathsFor(box).copilotSettings())
}

// PutBackCopilotSettings puts them back as a run's end does ([homeSettings.putBack]).
func PutBackCopilotSettings(ctx context.Context, box sandbox.Sandbox) error {
	return execOK(ctx, box, PathsFor(box).copilotSettings().putBack(), "putting Copilot's settings back")
}

// AgyScript is a new Antigravity CLI conversation's whole script ([agyScript]).
func AgyScript(p Paths) string { return agyScript(sandbox.RunRequest{}, Session{}, p) }

// QwenScript is the whole script of a Qwen Code run that starts session
// ([qwenScript]).
func QwenScript(p Paths, session string) string {
	return qwenScript(sandbox.RunRequest{Brief: "x"}, Session{ID: session}, p, sandbox.JobStopGrace)
}

// ClaudeThreads is the parts of a Claude Code run's script that name session's
// sub-agents for the live count: its `crthreads` ([claudeThreads]), and the
// watcher that keeps them named ([threadsWatch]), start and stop.
func ClaudeThreads(p Paths, session string) (define, start, stop string) {
	start, stop = threadsWatch()
	return "s=" + session + "\n" + claudeThreads(p), start, stop
}

// KimiThreads is the part of a Kimi Code run's script that names the agents of
// session, which it continues, for the live count: its `crthreads`
// ([kimiThreads]), after the lines each held already ([kimiLinesBefore]).
func KimiThreads(p Paths, session string) string {
	return "s=" + session + "\n" + kimiLinesBefore(p) + kimiThreads(p)
}

// MuseThreads is the part of a Muse Code run's script that names the subagents
// of session, which it continues, for the live count: its `musechildren`
// ([museChildrenNamed]), after the lines each held already ([museChildUsage]).
func MuseThreads(p Paths, session string) string {
	before, _ := museChildUsage(p)
	return "s=" + session + " k=yes\n" + before + museChildrenNamed(p)
}

// ClaudeAddressPin is what a Claude Code run's script writes its addresses into the settings
// named by $cs with.
func ClaudeAddressPin(configDir string, seeded bool) string {
	return claudeAddresses(configDir, seeded) + claudeAddressPin()
}

// ClaudeAWSPins is what that step writes of AWS's endpoints for routes.
var ClaudeAWSPins = claudeAWSPins

// MuseOwnHookScript is the script a run's plugin's hooks go through ([museOwnHook]).
func MuseOwnHookScript(p Paths) string { return museOwnHook(p) }

// KilledHold leaves live as a run killed while it held it does, whatever stood there held at held
// by the hold every launch makes: runs in its place, written before the run's last sign of life.
func KilledHold(t *testing.T, p Paths, live, held, runs string) {
	t.Helper()
	if out, err := exec.CommandContext(t.Context(), "sh", "-c", holdHomeShell(live, held, p.Box, "")).CombinedOutput(); err != nil { //nolint:gosec // the test's own paths
		t.Fatalf("the killed run's hold: %v (%s)", err, out)
	}
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte(runs), 0o600); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Minute)
	if err := os.Chtimes(live, before, before); err != nil {
		t.Fatal(err)
	}
}
