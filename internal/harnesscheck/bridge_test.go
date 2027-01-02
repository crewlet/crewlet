package harnesscheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
)

// bridge is a real tool bridge with one run's session open on it: a tool of the
// seat's own and its real wait in a meet, and, where the run is to be told them, a
// person's note and a colleague's message waiting from its start.
type bridge struct {
	endpoint string
	tool     *checkTool
	inbox    *noteInbox
	held     bool // whether the run's box has someone to ask how it ends
}

// beside is what a run of the check's is given beside its request.
type beside struct {
	// told is the time the run asks, counted from 1, from which its inbox holds the note
	// and the message, and 0 holds nothing.
	told int
	// hold says what becomes of the work the run's agent leaves running, asked as the
	// engine is ([mcpbridge.Session.Hold]): nil for a run nobody holds.
	hold *holding
	// passing is handed the run's answer as the engine reads it where its harness works on past
	// its turn ([sandbox.JobFinishing]), once; nil where nobody asks.
	passing func(answer sandbox.Result)
}

// serveBridge opens a session for a run of harness, with what it is given beside its
// request.
func serveBridge(t *testing.T, harness string, given beside) *bridge {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	served, err := mcpbridge.New(mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "harness-check-key"), BaseURL: server.URL})
	if err != nil {
		t.Fatalf("mcpbridge.New: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle(mcpbridge.PathPrefix+"{token}", served.Handler())
	mux.Handle(mcpbridge.SteerPattern, served.SteerHandler())
	mux.Handle(mcpbridge.HoldPattern, served.HoldHandler())
	server.Config.Handler = mux

	var hold func(context.Context, sandbox.HoldReport) (mcpbridge.HoldWord, error)
	if given.hold != nil {
		hold = given.hold.answer
	}
	b := &bridge{tool: &checkTool{}, held: hold != nil, inbox: &noteInbox{harness: harness, from: given.told}}
	registry := tools.NewRegistry()
	if err = registry.Register(b.tool, tools.OriginBuiltin); err != nil {
		t.Fatalf("Register: %v", err)
	}
	for _, entry := range builtin.NewMeetTools(meetDesk{}) {
		if err = registry.RegisterWith(entry.Tool, entry.Origin, entry.Annotations); err != nil {
			t.Fatalf("Register: %v", err)
		}
	}
	seat := &org.Role{Name: "Engineer", DeclaredHandle: "dev"}
	turn := &turnctx.Turn{RunID: checkRun, Seat: seat,
		Org: &org.Organization{Name: "Nimbus", Roles: []*org.Role{seat}}}
	b.endpoint = served.Open(t.Context(), &mcpbridge.Session{
		RunID: checkRun, Launch: checkLaunch, Handle: "dev", Role: "Engineer",
		Surface: tools.NewSurface("execute", registry.Snapshot(), checkTools).ForTurn(turn),
		Ledger:  ledger{}, Steer: b.inbox, Hold: hold,
	})
	if b.endpoint == "" {
		t.Fatal("the bridge minted no endpoint for the run")
	}
	return b
}

const (
	checkRun    = "harness-check"
	checkLaunch = "harness-check-1"
	checkClock  = "harness-check-clock"
)

// wire hands req the bridge as a launch does: its server, its notes and its hold.
func (b *bridge) wire(req sandbox.RunRequest) sandbox.RunRequest {
	req.MCPServers = map[string]sandbox.MCPServer{config.ToolServerName: {
		Name: config.ToolServerName, Transport: sandbox.TransportHTTP, URL: b.endpoint,
		AlwaysLoaded: true, Tools: checkTools, CallTimeout: time.Minute,
	}}
	req.Steer = sandbox.SteerWiring{Server: config.ToolServerName, Tool: mcpbridge.SteerTool,
		URL: mcpbridge.SteerURL(b.endpoint)}
	if b.held {
		req.Hold = mcpbridge.HoldURL(b.endpoint)
	}
	return req
}

// checkTools is what the seat's server offers a run: a tool of the check's own, and
// the engine's wait in a meet.
var checkTools = []string{checkToolName, toolname.WaitInMeet}

const (
	checkMeet = "0193f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c7a"
	meetWord  = "ruff-in-the-meet"
	spokeWord = "sanderling-in-the-message"
)

// saidWords is what lead says in the meet, word in it, and saidLines how the transcript
// of a run that heard it first shows it, its empty line too.
func saidWords(word string) string { return "Keep the flag.\n\nThe word is " + word + "." }

func saidLines(word string) string {
	return "[heard 1 lead] Keep the flag.\n[heard 1 lead]\n[heard 1 lead] The word is " + word + "."
}

// meetDesk is a meet in which lead has spoken by the time the run waits in it.
type meetDesk struct{ builtin.MeetDesk }

func (meetDesk) Wait(context.Context, *turnctx.Turn, string, uuid.UUID, bool, time.Duration) (builtin.MeetHeard, error) {
	return builtin.MeetHeard{Ended: builtin.MeetHeardMessages, Messages: []builtin.MeetMessage{
		{Seq: 2, From: "lead", Text: saidWords(meetWord), At: time.Now().UTC()}}}, nil
}

// spokeText is what lead says in the meet to the run at work, as the engine hands a
// message over.
var spokeText = prompts.WakeMessage(steer.Wake{ID: spokeID, By: "lead", ByKind: iam.ActorAgent, Name: "Lead",
	Relation: steer.RelationColleague, Meet: checkMeet, Seq: 3, Label: provenance.Label{
		Source: provenance.SourceMeetMessage, Trust: provenance.TrustColleague,
		Authors: []provenance.Author{{Kind: iam.ActorAgent, Seat: "lead"}}},
	At: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC), Text: saidWords(spokeWord)},
	provenance.NewBoundary(), "")

// checkTool is a tool of the seat's, whose answer is a word the model was never
// told, so a request holding it is one the call reached the tool and came back.
type checkTool struct {
	mu    sync.Mutex
	calls int
}

const (
	checkToolName = "read_check_word"
	toolWord      = "heron-over-the-tool"
)

func (c *checkTool) Name() string        { return checkToolName }
func (c *checkTool) Description() string { return "Answers the check's word." }
func (c *checkTool) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{"why": map[string]any{"type": "string"}}}
}

func (c *checkTool) Call(context.Context, map[string]any) (tools.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	return tools.Result{Output: toolWord}, nil
}

func (c *checkTool) called() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// noteInbox is a run's inbox holding a person's note and lead's message, or
// nothing, handed the way its harness takes one: in the answer to the first hook
// that asks, or to the poll of its plugin.
type noteInbox struct {
	harness string
	// from is the hook that is handed it, counted from 1, and 0 holds nothing. A
	// plugin's poll has it at once.
	from int

	mu    sync.Mutex
	hooks int
	// take is the serve as the job's record keeps it, none until a hook or a
	// poll took the note, and read a plugin's word that its model has it.
	take *sandbox.AskedTake
	read bool
}

const (
	noteID   = "6f1f4c1e-6f0a-4f0e-9d3b-2f7a3c5d8e10"
	spokeID  = "6f1f4c1e-6f0a-4f0e-9d3b-2f7a3c5d8e11"
	noteTake = "5e2d1c0b-9a87-4f65-b432-10fedcba9876"
	noteWord = "plover-in-the-note"
	noteText = "## A note from ada, sent while this turn was running\n\nThe word is " + noteWord + "."
)

func (i *noteInbox) Take(_ context.Context, event string, _ *sandbox.NoteCall) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.hooks++; i.from == 0 || i.hooks < i.from || i.take != nil {
		return ""
	}
	answer := executor.HookAnswer(i.harness, event, noteTake, []executor.HookNote{{By: "ada", Message: noteText},
		{Writers: []string{"Lead"}, Message: spokeText}})
	if answer == "" {
		return ""
	}
	boundary := types.SteerBoundaryToolBatch
	if event == mcpbridge.SteerEventFinish {
		boundary = types.SteerBoundaryFinish
	}
	i.serve(sandbox.AskedTake{Take: noteTake, Boundary: boundary})
	return answer
}

// serve keeps take as handed now.
func (i *noteInbox) serve(take sandbox.AskedTake) {
	take.At = incarnation.Instant{At: time.Now().UTC(), Clock: checkClock}
	i.take = &take
}

func (i *noteInbox) Wait(_ context.Context, after int) ([]mcpbridge.SteerNote, <-chan struct{}) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.from == 0 || after > 0 {
		return nil, make(chan struct{})
	}
	inbox := executor.InboxID(i.harness, checkLaunch, noteID)
	i.serve(sandbox.AskedTake{Take: inbox, Boundary: types.SteerBoundaryStep, Digest: executor.ItemDigest(noteText)})
	return []mcpbridge.SteerNote{{Seq: 1, ID: noteID, Message: noteText, Inbox: inbox},
		{Seq: 2, ID: spokeID, Message: spokeText, Inbox: executor.InboxID(i.harness, checkLaunch, spokeID)}}, make(chan struct{})
}

func (i *noteInbox) Due(context.Context) (bool, <-chan struct{}) { return false, make(chan struct{}) }

func (i *noteInbox) Read(_ context.Context, ids []string, _ map[string]time.Time) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.read = i.read || slices.Contains(ids, noteID)
	return nil
}
func (i *noteInbox) Again(context.Context, []string) (map[string]string, []string, error) {
	return nil, nil, nil
}
func (i *noteInbox) Cancelled(context.Context, sandbox.NoteCall) {}
func (i *noteInbox) Folded(context.Context, []string)            {}
func (i *noteInbox) Close()                                      {}

// handed is the serve of the note, nil where the harness never asked for it,
// and whether its plugin said its model has it.
func (i *noteInbox) handed() (*sandbox.AskedTake, bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.take, i.read
}

// ledger takes every call and keeps none: what the check reads of a call is
// what the model was handed.
type ledger struct{}

func (ledger) Begin(context.Context, string, mcpbridge.Begun) error    { return nil }
func (ledger) Record(context.Context, string, mcpbridge.Call) error    { return nil }
func (ledger) Withdraw(context.Context, string, mcpbridge.Begun) error { return nil }
