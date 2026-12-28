package llm

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/provenance"
)

// ToolHost is the engine's side of a call that offers tools: the phase's live
// tool surface, which the backend serves to its harness as ONE MCP server for
// the length of the call, and where the backend reports what the harness did.
//
// Implemented by the tool loop (internal/agent/toolloop), which holds every gate
// a call is subject to behind it. A backend connects its harness to it, reports
// what the harness's record shows, and stops the harness when asked.
//
// The host sees only the calls the harness makes to it, not the model's
// requests between them, their prose or their cost; those are in the harness's
// own record, which only the backend reads ([ToolHost.Observe], [ToolHost.Spent]);
// a record showing no requests is reported once, at the end, as one.
type ToolHost interface {
	// Serve opens the host to ONE HARNESS run: the stdio server the harness is to
	// start as its MCP server, and what to call when the run is over.
	Serve(ctx context.Context, opts ServeOptions) (Served, error)

	// Observe reports one model request of the run, as the harness's own record
	// shows it, in order. A request may be reported again as more of it is
	// read (its calls, its usage): the host keys it by [Turn.ID].
	Observe(Turn)

	// Spent reports tokens the run has spent, as the backend learns them:
	// each request's usage where the harness's record carries it while the run
	// goes, and — when the run is over, on EVERY outcome, a failure, a
	// timeout or a run the host ended included — whatever it spent that was
	// not already reported. The sum of what one run reports is its cost.
	// It answers the label of the budget day the host charged u in, empty
	// where it charged it in none, so a record of the run can name the
	// days its spend counted in.
	Spent(Usage) (day string)

	// Done is closed when the host needs the run to END — the phase
	// finished, parked, stopped, ran out of rounds, or is pausing for a
	// person's note. The backend stops its harness.
	Done() <-chan struct{}

	// Halted reports a state no other member of a fallback chain may
	// continue: the phase finished, parked or was stopped. A chain asks it
	// before trying its next member.
	Halted() bool

	// Pending is what the phase did since its caller last read it — the
	// requests the host was told of and the calls it ran, as assistant and
	// tool messages — for a backend that continues a call another member of
	// a chain began, so the work it already did is shown rather than done
	// again.
	Pending() []Message
}

// ServeOptions is what a backend tells the host about the harness it is about to
// run, because the host decides with it.
type ServeOptions struct {
	// ToolTimeout is how long the harness waits for one call before it gives up
	// on it and tells the model it failed. A call still running near it is
	// answered by the host first (the run ends, and the next one is handed
	// the call's result), because a harness that gives up on a call the engine
	// is still running sends the model to do it again.
	ToolTimeout time.Duration

	// RecordsCallsLate says the harness's record shows a response's calls only
	// once they have run (OpenCode; the reader tells a later
	// release's earlier record no sooner): a call always reaches the host
	// before the record of the response that asked for it. The host
	// places such a call at once and joins it to its response when the
	// record arrives, rather than holding the call for a record that cannot
	// come until the call is answered.
	RecordsCallsLate bool

	// CallIDMeta is the key of a call's `_meta` the harness hands the server
	// its own id for the call under — the id its record names the call by
	// ([TurnCall.ID]), which is how the host joins a call to the request
	// that asked for it. Empty: the harness sends none, and a call is joined by
	// its name and arguments. Read under this key alone, so a harness that puts
	// something else in `_meta` is never read as naming a call.
	CallIDMeta string

	// ObservesRequests says the backend will report the run's model
	// requests ([ToolHost.Observe]) as they happen. Without it the host
	// counts the whole run as one request.
	ObservesRequests bool

	// RecordsAnswers says that the record shows what the harness's own tools
	// answered ([TurnCall.Answer]). The host then keeps a call to one as it keeps
	// a call to a tool of its own: on the record, and in the conversation that the
	// next run is handed. Without it such a call is known by its name alone, and
	// neither holds it.
	RecordsAnswers bool

	// Concurrency is which of one response's calls the harness makes without
	// waiting for the one before it to be answered. The host holds a call
	// that must run alone — one that ends or parks the phase — until the
	// response's other calls have run, and it waits only for calls the harness
	// could be making beside it: a harness that makes the next call once this
	// one is answered sends none while it is held.
	Concurrency CallConcurrency

	// OnCall is told when the first call of a stretch starts and when the
	// last one in flight ends — busy true, then false — so a backend can
	// stop the clock that bounds the model's own working time while the
	// engine's tools run, and look at the harness's login while it waits.
	OnCall func(busy bool)

	// Own is tools of the backend's, which the host offers this run alone, beside
	// the phase's: what stands in for a tool of the harness's own the backend
	// switched off. The host decides, counts and records their calls as it does
	// the phase's, and hands none to the phase's surface. One whose name a tool of
	// the phase's has is left out: the phase's stands.
	Own []BackendTool
}

// BackendTool is one tool a backend answers itself. It only reads, and reaches
// nothing of the phase's.
type BackendTool struct {
	Def ToolDef
	// Run answers one call: what the model reads, somebody else's words in it
	// fenced under b, and why it failed, nil for a call that did what it was
	// asked. The cause carries its class (an mcp.Refusal), which the host records
	// for a reader that is not the model.
	Run func(ctx context.Context, b provenance.Boundary, args map[string]any) (output string, cause error)
}

// CallConcurrency is which of one model response's calls a harness makes without
// waiting for the one before it to be answered — a fact about the harness's own
// loop, measured per harness and declared by its profile.
type CallConcurrency string

const (
	// CallsAtOnce is a harness that may make any of a response's calls beside
	// another. The zero value, because it is the safe assumption about a
	// harness that does not say: a host that waits for a call that never comes
	// waits a moment, and one that runs a call that must run alone before a
	// call beside it arrives runs the two in the wrong order.
	CallsAtOnce CallConcurrency = ""

	// CallsReadOnlyAtOnce is a harness that makes calls to tools annotated
	// read-only beside each other and makes any other call alone, once the
	// call before it is answered.
	CallsReadOnlyAtOnce CallConcurrency = "read_only"

	// CallsInTurn is a harness that makes one call at a time, each once the last
	// is answered.
	CallsInTurn CallConcurrency = "in_turn"
)

// Valid reports whether c is one of the three.
func (c CallConcurrency) Valid() bool {
	return c == CallsAtOnce || c == CallsReadOnlyAtOnce || c == CallsInTurn
}

// Served is one harness run's connection to the host.
type Served struct {
	// Command and Args are the stdio server the harness is to start.
	Command string
	Args    []string

	// Release ends the run's connection — no new call, every call running
	// on it returned — and answers whether the harness ever reached the tools
	// (listed them). A run that never did had no tools, which is the harness
	// or its configuration failing rather than a model that called none.
	Release func() (connected bool)
}

// Turn is one model request of a harness run, as the harness's own record shows it.
type Turn struct {
	// ID is the harness's own id for the request, which the host keys it by.
	ID string

	// Text is the visible prose of the response.
	Text string

	// Calls are the calls the response asked for, in order — the host's
	// tools and the harness's own (its web search, its fetch) alike.
	Calls []TurnCall

	// Model is the model that answered, where the record names one.
	Model string

	// Stop is why the response ended, where the record says.
	Stop StopReason

	// Usage is what the request cost, where the record carries it per
	// request; nil where it does not. Reported through [ToolHost.Spent] as
	// well — this is the record's copy, for the round.
	Usage *Usage

	// Seen is when the record last showed the request: the instant the
	// backend read its latest event, on the backend's clock. Zero where the
	// backend cannot say.
	//
	// It dates the request's answer. A record may close a request only when
	// the run ends (a harness that shows calls late, whose last request no
	// later event follows), so the host is told of it after everything the
	// run's end waited for; dated by when it was told, the round would count
	// that wait as the model's time.
	Seen time.Time
}

// TurnCall is one call a model request asked for.
type TurnCall struct {
	// ID is the harness's id for the call. Some harnesses hand it to the server with
	// the call, which is how a call the host ran is joined to the request
	// that asked for it.
	ID string

	// Name is the tool the model named. For one of the host's tools it is
	// the host's own name for it, whatever prefix the harness showed the model
	// (`mcp__crewlet__…`, `crewlet_…`) — the backend knows its harness's
	// spelling, and the host matches on the name it offered.
	Name      string
	Arguments map[string]any

	// ArgumentsError is why the arguments the model wrote, as the harness's
	// record shows them, are not an object — empty when they are, or when
	// the record shows none. A harness may hand its server something else for
	// arguments that are not an object (Claude Code hands it an array's
	// elements as one: `["a","b"]` arrives as `{"0":"a","1":"b"}`), and the
	// record is the one place the engine can see that the model never wrote
	// what the server received: the host answers such a call as one whose
	// arguments did not parse rather than running it.
	ArgumentsError string

	// Host marks a call to one of the host's tools. Every other call is the
	// harness's own — its web search, its fetch — which it runs itself and the
	// host never sees.
	Host bool

	// Answer is what a call of the harness's own was answered, nil until its
	// record shows it ([ServeOptions.RecordsAnswers]). Never set on a call of the
	// host's, which gave the answer itself.
	Answer *CallAnswer
}

// CallAnswer is what one of the harness's own tools answered its model.
type CallAnswer struct {
	// Text is the answer, cut to what the backend keeps of one, and Bytes the size
	// of the whole.
	Text  string
	Bytes int

	// Failed marks a tool that reported failure.
	Failed bool
}

// Usage is tokens spent, on the [Completion] rule: Input is the WHOLE prompt,
// cache included, and CacheRead and CacheWrite break it down.
type Usage struct {
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int

	// Estimated marks a count the backend worked out rather than read,
	// for a harness that reports none.
	Estimated bool
}

// Total is the figure a budget is charged.
func (u Usage) Total() int { return u.Input + u.Output }
