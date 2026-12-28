package evals

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// Rig is one assistant: a real [assistant.Service] over this package's
// stand-ins (or the App's own dispatcher and delegations), a person, and a
// conversation of theirs. Suites wrap it in assistanttest.Rig; an evaluation
// case runs on it directly.
type Rig struct {
	Svc   *assistant.Service
	Clock *Clock
	// Log is the assistant log's clock the service reads: Clock's own,
	// which stamped every proposal Store keeps, until it is made to fail.
	Log          *LogClock
	Store        *Store
	Model        *Model
	Dispatcher   *Dispatcher
	Revoker      *Revoker
	Audit        *Audit
	Person       iam.Principal
	Conversation uuid.UUID
	// Files is the store the rig's service keeps files in, nil for none.
	Files assistant.Files
	// sessions is where the rig's turns serve their tools to the scripted
	// model's harness, removed by Close.
	sessions *toolsession.Host

	mu sync.Mutex
	// reported are the browser calls [Rig.ReportBrowser] has answered: the
	// rig's store never settles a browser call, as the tab's report does.
	reported map[uuid.UUID]bool
}

// RigOptions vary one rig.
type RigOptions struct {
	Rounds []Round
	// Titles are the rounds a conversation's title is written by. They are never
	// among Rounds, since a title is asked for in the background and would take the
	// next turn's round; without any, a conversation keeps its first question's.
	Titles  []Round
	Tools   []catalog.Tool
	Handler func(exec.Request) exec.Response
	Budget  Budget
	Models  *Models
	Off     bool
	// Company replaces the rig's company, for a suite about one the
	// assistant cannot run on.
	Company assistant.Company
	// Acts are the writes the rig's person may propose.
	Acts []string
	// Catalogue replaces the fixed Tools: catalog.Curated offers each
	// person the curated table as a running node does.
	Catalogue assistant.Catalogue
	// Person replaces grace, who holds Worklet on the seat grace.
	Person *iam.Principal
	// Dispatcher and Revoker replace the recording fakes with the real
	// grant machinery (internal/api/auth's Dispatcher and Delegations), for
	// a suite that drives the App's own handler; the rig's Dispatcher and
	// Revoker are then nil, and its questions carry a grant derived through
	// the App's guard ([Rig.AskWith]).
	Dispatcher exec.Dispatcher
	Revoker    assistant.Revoker
	// Node is the rig's node id; empty is "node-a".
	Node string
	// Store is shared with another rig, for a suite about two nodes of one
	// fleet reading one replicated estate; nil is a store of the rig's own.
	Store *Store
	// Remote and Rate are the rig's fleet half and the fleet's turn
	// counter; nil serves this node's own turns and counts them here.
	Remote assistant.Remote
	Rate   assistant.TurnRate
	// Files is the assistant's file store: attachments and the files a
	// draft change names; nil keeps none.
	Files assistant.Files
	// Instructions are the person's own instructions; nil keeps none.
	Instructions assistant.Instructions
	// Checks are what a plan's checks read with; nil binds nothing.
	Checks assistant.CheckReads
	// Images is whether the rig's own model takes images.
	Images bool
	// Search is a model whose harness has a search-only run, so search_web
	// is offered.
	Search bool
	// Boxed is a node that makes a box for each run ([Models.Boxed]).
	Boxed func(run llm.Provider, box *assistant.Box) llm.Provider
	// OwnURLs are the deployment's own addresses ([assistant.Deps.OwnURLs]).
	OwnURLs []string
	// Hold is the company's hold ([assistant.Deps.Hold]); nil holds nothing.
	Hold assistant.Hold
}

// Assemble builds a rig over o. Its person is grace, holding Worklet, on
// the human seat grace, unless o names another; o.Company is required. The
// one construction every suite (through assistanttest.NewRig) and every
// evaluation case share, so a case runs on exactly the service a suite does.
func Assemble(o RigOptions) (*Rig, error) {
	if o.Company == nil {
		return nil, errors.New("evals: RigOptions.Company is required")
	}
	clock := NewClock()
	store := o.Store
	if store == nil {
		store = NewStore(clock.Now)
	}
	node := o.Node
	if node == "" {
		node = "node-a"
	}
	r := &Rig{Clock: clock, Log: &LogClock{now: clock.Now}, Store: store, Model: NewModel(o.Rounds...),
		Audit: &Audit{}, Person: Person("grace", "grace", iam.GrantWorklet),
		Conversation: ID("conversation/one"),
	}
	if o.Person != nil {
		r.Person = *o.Person
	}
	dispatcher := o.Dispatcher
	if dispatcher == nil {
		r.Dispatcher = &Dispatcher{Handler: o.Handler}
		dispatcher = r.Dispatcher
	}
	revoker := o.Revoker
	if revoker == nil {
		r.Revoker = &Revoker{}
		revoker = r.Revoker
	}
	models := Models{Provider: r.Model, Title: NewModel(o.Titles...), Key: "assistant",
		Images: o.Images, Search: o.Search, Boxed: o.Boxed}
	if o.Models != nil {
		models = *o.Models
	}
	files := o.Files
	r.Files = files
	var offered assistant.Catalogue = Catalogue(o.Tools)
	if o.Catalogue != nil {
		offered = o.Catalogue
	}
	sessions, err := toolsession.NewHost()
	if err != nil {
		return nil, err
	}
	r.sessions = sessions
	svc, err := assistant.New(assistant.Deps{
		Sessions: sessions, Node: node, Incarnation: node + ":boot-1",
		Company: o.Company, Remote: o.Remote, Rate: o.Rate, Files: files,
		Instructions: o.Instructions, Checks: o.Checks, OwnURLs: o.OwnURLs,
		Acts:   func(context.Context, iam.Principal) ([]string, error) { return o.Acts, nil },
		Models: models, Budget: o.Budget, Catalogue: offered,
		Transcripts: r.Store, Records: r.Store, Dispatcher: dispatcher, Revoker: revoker,
		Audit: r.Audit, Metrics: Metrics{}, Now: clock.Now, Clock: fleettime.New(clock.Now, nil),
		LogClock: r.Log, Hold: o.Hold,
	})
	if err != nil {
		_ = sessions.Close()
		return nil, err
	}
	r.Svc = svc
	r.Store.Seed(r.Person.ID, r.Conversation, "")
	return r, nil
}

// Close stops every turn the rig's service runs, within ten seconds of its
// own: a run whose ctx was cancelled (a suite that ended, an operator's
// interrupt) still stops its turns, so the shutdown is detached from ctx's
// cancellation and keeps only its values.
func (r *Rig) Close(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := r.Svc.Close(ctx)
	if r.sessions != nil {
		err = errors.Join(err, r.sessions.Close())
	}
	return err
}

// Grant is a fresh read grant for one question, valid for five minutes, with
// a sentinel token planted to prove it never reaches anything.
func (r *Rig) Grant(name string) Grant {
	return Grant{GrantID: ID("grant/" + name), ExpiresAt: r.Clock.Now().Add(5 * time.Minute),
		Token: "cwl_ast_SENTINEL_" + name}
}

// Ask starts a turn of the rig's person under key name, on a fake read grant.
func (r *Rig) Ask(name, text string, page *wire.PageContext) (wire.TurnAccepted, error) {
	return r.AskWith(name, text, page, r.Grant(name))
}

// AskWith starts a turn of the rig's person under key name on the read grant
// given: a real one derived through the App's guard, when the rig sends
// through the App's own dispatcher.
func (r *Rig) AskWith(name, text string, page *wire.PageContext, read exec.Grant) (
	wire.TurnAccepted, error) {

	return r.Svc.Start(context.Background(), assistant.TurnStart{Person: r.Person,
		Conversation: r.Conversation, Key: Key(name), Input: text, Page: page, Read: read})
}

// Brief asks for a brief ([wire.TurnBrief]) of page under key name, on a fake
// read grant.
func (r *Rig) Brief(name, text string, page *wire.PageContext) (wire.TurnAccepted, error) {
	return r.Svc.Start(context.Background(), assistant.TurnStart{Person: r.Person,
		Conversation: r.Conversation, Key: Key(name), Input: text, Page: page,
		Read: r.Grant(name), Mode: wire.TurnBrief})
}

// ReportBrowser hands turn the tab's report of the browser call it waits on
// (ADR-0186), as the person's tab reports it, and answers the seq its
// continuation streams after.
func (r *Rig) ReportBrowser(ctx context.Context, turn uuid.UUID, state wire.ProposalState,
	report *wire.BrowserReport, failure *wire.Failure) (uint64, error) {

	r.mu.Lock()
	var p assistantdomain.Proposal
	for _, c := range r.Store.Proposals() {
		if !r.reported[c.ID] && c.Turn == turn && c.Scope == wire.ScopeBrowser {
			p = c
		}
	}
	if p.ID == uuid.Nil || p.Card.Proposal == nil {
		r.mu.Unlock()
		return 0, fmt.Errorf("turn %s waits on no browser call", turn)
	}
	if r.reported == nil {
		r.reported = map[uuid.UUID]bool{}
	}
	r.reported[p.ID] = true
	r.mu.Unlock()
	card := p.Card
	settled := *card.Proposal
	settled.State = state
	card.Proposal = &settled
	resumed, err := r.Svc.Resume(iam.WithPrincipal(ctx, r.Person), approval.Resumption{
		Owner: r.Person.ID, Conversation: r.Conversation, Turn: turn, Proposal: p.ID,
		Read: r.Grant("report-" + p.ID.String()), State: state, ClientReported: true,
		Browser: report, Failure: failure, Card: card})
	if err != nil {
		return 0, err
	}
	return resumed.AfterSeq, nil
}

// MovePlan makes move on the conversation's active plan, as its card's button
// makes it (a choice of mode on the revision the card shows), and answers the
// plan as it then stands.
func (r *Rig) MovePlan(ctx context.Context, name string, move assistant.PlanMove, step string,
	mode wire.PlanMode) (wire.PlanCard, error) {

	card, err := r.activePlanCard(ctx)
	if err != nil {
		return wire.PlanCard{}, err
	}
	if move != assistant.PlanChooseMode {
		return r.Svc.Plan(ctx, r.Person, card, r.Grant(name), move, step, mode, Key(name))
	}
	shown, err := r.Svc.Plan(ctx, r.Person, card, r.Grant(name+"-read"), assistant.PlanRead, "", "", "")
	if err != nil {
		return wire.PlanCard{}, err
	}
	return r.Svc.ChooseMode(ctx, r.Person, card, r.Grant(name), mode, shown.Revision, Key(name))
}

// ActivePlan is the id of the conversation's active plan, uuid.Nil for none.
func (r *Rig) ActivePlan(ctx context.Context) (uuid.UUID, error) {
	t, err := r.Store.Transcript(ctx, r.Person.ID, r.Conversation)
	if err != nil {
		return uuid.Nil, err
	}
	return plan.Active(t), nil
}

// activePlanCard is the card that drew the conversation's active plan last.
func (r *Rig) activePlanCard(ctx context.Context) (assistantdomain.Card, error) {
	t, err := r.Store.Transcript(ctx, r.Person.ID, r.Conversation)
	if err != nil {
		return assistantdomain.Card{}, err
	}
	id := plan.Active(t)
	for i := len(t.Cards) - 1; i >= 0; i-- {
		if p := t.Cards[i].Card.Plan; p != nil && p.PlanID == id {
			return t.Cards[i], nil
		}
	}
	return assistantdomain.Card{}, errors.New("the conversation has no plan")
}

// Collector is a stream as a suite reads it, refusing a frame the protocol
// would.
type Collector struct {
	mu     sync.Mutex
	frames []wire.Frame
}

var _ assistant.FrameWriter = (*Collector)(nil)

// Frame implements [assistant.FrameWriter].
func (c *Collector) Frame(fr wire.Frame) error {
	if err := fr.Validate(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frames = append(c.frames, fr)
	return nil
}

// Keepalive implements [assistant.FrameWriter].
func (c *Collector) Keepalive() error { return nil }

// Frames is every frame drawn.
func (c *Collector) Frames() []wire.Frame {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]wire.Frame(nil), c.frames...)
}

// Await reads a turn's stream from after seq after until it ends, or fails
// when it has not ended within patience or ctx ends first.
func (r *Rig) Await(ctx context.Context, turn uuid.UUID, after uint64, patience time.Duration) (
	[]wire.Frame, error) {

	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	frames, err := r.Read(ctx, turn, after)
	if err != nil && ctx.Err() != nil {
		return nil, fmt.Errorf("the stream never ended within %s", patience)
	}
	return frames, err
}

// Read reads a turn's stream from after seq after until it ends, or fails
// once ctx ends first.
func (r *Rig) Read(ctx context.Context, turn uuid.UUID, after uint64) ([]wire.Frame, error) {
	c := &Collector{}
	if err := r.Svc.Stream(ctx, r.Person.ID, r.Conversation, turn, after, c); err != nil {
		return nil, fmt.Errorf("stream: %w", err)
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("the stream never ended: %w", context.Cause(ctx))
	}
	return c.Frames(), nil
}

// Last is the final frame of kind in frames, or nil.
func Last(frames []wire.Frame, kind wire.EventKind) *wire.Frame {
	for i := len(frames) - 1; i >= 0; i-- {
		if frames[i].Kind == kind {
			return &frames[i]
		}
	}
	return nil
}
