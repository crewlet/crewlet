package sandbox

import (
	"context"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
)

// What the layer asks a runner instead of its harness's name: each fact an
// optional capability of the [Runner] the manager holds for the harness
// ([Manager.RunnerFor]), never a method of [Runner] itself, so a runner that
// states none is read as the zero answer. What only the engine and a relaunch
// read ([SessionTraits]) the engine asks the executor for.

// ThreadTraits is what a runner's main-thread read can settle
// ([mainThreadReader]). The zero value reads no thread.
type ThreadTraits struct {
	// Reads says the harness's main thread is read at all: a collection
	// counts it, and a stop's or loss's read asks it receipts.
	Reads bool
	// CountsCutOff says a copy whose job the harness did not end itself is
	// still counted: false where the harness's record of the session (an
	// export the script takes as it ends) may lack what the copy holds.
	CountsCutOff bool
	// Receipts says the runner confirms a take off the job's own record:
	// its hooks' serves its thread shows, or the notes its session record
	// holds; a read of a copy holding a serve asks it its receipts
	// ([TakeReceipts]), whether or not it reads a whole thread.
	Receipts bool
	// PlacesWithResumeRead says a capture is placed at a save point only
	// where its release's resume was read ([TakenSession.ResumeRead]).
	PlacesWithResumeRead bool
	// Summaries says the runner reads its main thread's newest compaction
	// summary ([MainThreadAsk.Summary]) at every box read, whether or not it
	// counts the thread (Reads).
	Summaries bool
	// Memory says the runner carries its harness's own memory, taken at every
	// box read that is its job's last ([MemoryTaker]): no reading of the
	// thread, but stated here so the read's asker waits for it ([afterCollect]).
	Memory bool
}

// ThreadTraitsOf is runner's [ThreadTraits], zero for a runner that states
// none or a nil one.
func ThreadTraitsOf(runner Runner) ThreadTraits {
	if reader, ok := runner.(mainThreadReader); ok {
		return reader.ThreadTraits()
	}
	return ThreadTraits{}
}

// CallKeying is the key a reading of a harness's session names a bridged call
// by ([HoldingsAsk]).
type CallKeying string

const (
	// CallKeyingNone means the harness's calls carry no key a reading asks by.
	CallKeyingNone CallKeying = ""
	// CallKeyingByCallID keys by the call's own id ([BridgeCall.CallID]), valid
	// where [ValidCallID] says so.
	CallKeyingByCallID CallKeying = "call-id"
	// CallKeyingByLogPlace keys by the call's place in its round's log, beside an
	// admission place, asked with its arguments' key; never for a call a
	// person's approval held.
	CallKeyingByLogPlace CallKeying = "log-place"
)

// CallKeyings is every [CallKeying] this build knows.
var CallKeyings = []CallKeying{CallKeyingNone, CallKeyingByCallID, CallKeyingByLogPlace}

// Valid reports whether this build knows k.
func (k CallKeying) Valid() bool { return slices.Contains(CallKeyings, k) }

// Charge is the fewest bytes of a session its harness counts as one token:
// [Charge.Tokens] of n bytes is the most n bytes can count for. Zero counts
// nothing.
type Charge int64

// Tokens is n bytes at c, rounded up; zero where n or c is not above zero.
func (c Charge) Tokens(n int64) int64 {
	if n <= 0 || c <= 0 {
		return 0
	}
	return (n + int64(c) - 1) / int64(c)
}

// SessionTraits is what a relaunch reads of the harness that wrote a session
// it continues, set by the engine from that harness's runner
// (internal/sandbox/executor's SessionTraits).
type SessionTraits struct {
	// CallKeying is the key a reading of the session names a call by.
	CallKeying CallKeying
	// Charge is what a brief counts for in the harness's own estimate.
	Charge Charge
}

// notesOffExplainer is a [noteReader] that says what in a box can switch its
// harness's reading of notes off, for the warning a run that never asked for
// its notes gets ([Coordinator.warnNotesUnasked]). Optional.
type notesOffExplainer interface{ NotesOffWhy() string }

// notesOffWhy is what runner says can switch its harness's reading of notes
// off, "" where it says nothing.
func notesOffWhy(runner Runner) string {
	if explainer, ok := runner.(notesOffExplainer); ok {
		return explainer.NotesOffWhy()
	}
	return ""
}

// freshStarter is a [Runner] whose harness continues no earlier session, so
// every launch on it starts one of its own whatever session the turn or the
// box keeps ([Coordinator.continueSession]). Optional: a runner that is none
// continues what a launch hands it.
type freshStarter interface{ StartsFresh() bool }

// SessionSearcher is a [Runner] whose harness searches the sessions its own
// store holds beside the one it runs in (Hermes Agent's session_search, Qwen
// Code's dream), so a launch hands it the seat's other sessions
// ([RunRequest.Searched]). Optional, and EXPORTED so a runner asserts it
// implements it: a renamed method would hand no runner any.
type SessionSearcher interface {
	// SessionSearch is which of them a run launched now with memory
	// ([RunRequest.Memory]) and env, the variables its seat and its entry set,
	// searches, false where the harness searches none. continuing is the session
	// the run goes on with, "" where it starts one.
	SessionSearch(memory *HarnessMemory, env map[string]string, continuing string, now time.Time) (SessionSearch, bool)

	// TakesSearched reports whether the harness searches archive, by its
	// harness, format and writer. The entry it ran under never binds it: a
	// searched session is read, never resumed, so it sends no call on any route
	// ([EntryContinues]).
	TakesSearched(archive SessionArchive) bool

	// LearnedSessions is, for a harness with a use for each session once, when
	// each session mem says it has used already had been kept then, of those
	// kept at since or later, mem read in room; nil for any other harness.
	LearnedSessions(ctx context.Context, mem *HarnessMemory, room MemoryRoom, since time.Time) (map[string]time.Time,
		error)
}

// SessionSearch is which of the seat's other sessions one run searches
// ([SessionSearcher]): the zero value, every one.
type SessionSearch struct {
	// Kept is when a session must have been kept ([keptAt]), zero for any.
	Kept executorkeep.SearchedKept

	// Fewest is how many the run must be handed for the harness to search at
	// all: where fewer can be, it is handed none.
	Fewest int

	// None is why this run searches none, "" where it does: a launch then
	// reads nothing.
	None string

	// ForLater is a harness that writes notes for the seat's later turns out of
	// what it is handed. NO SESSION THAT HOLDS AN EMAIL IS HANDED TO IT, whoever
	// the run works for: each of those turns reads the notes, whether it may see
	// the email or not.
	ForLater bool
}

// launchRouter is a [Runner] whose harness was measured to send a resumed
// session's calls on the route its launch hands it ([EntryContinues]).
// Optional: a runner that is none continues a session only under the entry it
// ran under.
type launchRouter interface{ ResumesOnLaunchRoute() bool }

// resumesOnLaunchRoute reports whether runner's harness was measured so.
func resumesOnLaunchRoute(runner Runner) bool {
	router, ok := runner.(launchRouter)
	return ok && router.ResumesOnLaunchRoute()
}

// startsFresh reports whether runner continues no earlier session.
func startsFresh(runner Runner) bool {
	starter, ok := runner.(freshStarter)
	return ok && starter.StartsFresh()
}

// ResumeRefuser is a [Runner] whose script refuses to resume a session a run
// continues and starts one of its own ([Result.FellBackRefusal]), under the
// one loss ResumeRefusal names ("" where it refuses none), so the run carries
// [RunRequest.RefusedBrief] told under it. FellBackRefusal is the box's word
// on it, off the job's record of its session, written before its harness
// starts. Optional, and EXPORTED so a runner asserts it implements it: a
// renamed method would hand a refused session's model the restore's words.
type ResumeRefuser interface {
	ResumeRefusal() executorkeep.Loss
	FellBackRefusal(ctx context.Context, box Sandbox) (executorkeep.Loss, error)
}

// refuser is runner as a [ResumeRefuser] that refuses, nil where it refuses
// none.
func refuser(runner Runner) ResumeRefuser {
	if r, ok := runner.(ResumeRefuser); ok && r.ResumeRefusal() != "" {
		return r
	}
	return nil
}

// telemetryExporter is a [Runner] whose harness exports its run's OTLP to
// the engine's receiver by the environment the run is started with
// ([withTelemetry]). Optional: a runner that is none is handed none of
// Crewlet's telemetry, so its model's shell holds none of it either.
type telemetryExporter interface{ ExportsTelemetry() bool }

// exportsTelemetry reports whether runner's harness exports its run's OTLP to
// the engine's receiver.
func exportsTelemetry(runner Runner) bool {
	exporter, ok := runner.(telemetryExporter)
	return ok && exporter.ExportsTelemetry()
}

// MCPDeferrer is a [Runner] whose harness hides every MCP server's tools
// behind a search of its own once a run's servers list DefersMCPAt of them in
// all, its bridge's among them, which a browser would bring a run to
// ([EnsureBrowser]). Optional: a runner that is none sends what it is handed.
// EXPORTED so a runner asserts it implements it, as [CallIdentifier] is: a
// renamed method would read as a harness that hides none, and a browser would
// hide a run's own tools without a word.
type MCPDeferrer interface{ DefersMCPAt() int }

// defersMCPAt is how many MCP tools make runner's harness hide them all, 0 for
// a runner that states none.
func defersMCPAt(runner Runner) int {
	if deferrer, ok := runner.(MCPDeferrer); ok {
		return deferrer.DefersMCPAt()
	}
	return 0
}
