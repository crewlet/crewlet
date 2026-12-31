package assistant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/live"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/costlimit"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/incarnation"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/toolsession"
	"github.com/crewlet/crewlet/internal/words"
)

// Deps is what a [Service] is built from. Every field whose doc gives no
// meaning to its zero value is REQUIRED, and an unset one is refused by name:
// the assistant runs beside an engine that holds all of them, so a missing one
// is a wiring mistake a narrower assistant would hide.
type Deps struct {
	// Node is this node's id, recorded on every turn it runs.
	Node string
	// Incarnation is this process, Node and its boot as its presence lease
	// names it (incarnation.New), recorded on every turn it runs: what
	// a stop from another node is addressed to (assistantdomain.NewTurn).
	Incarnation string

	Company Company
	// Acts is the authority table's verdict on which writes a person may
	// propose (internal/api/operator's Server.Acts): the act verbs it can
	// admit them to before any object is named.
	Acts        func(ctx context.Context, p iam.Principal) ([]string, error)
	Models      Models
	Budget      Budget
	Catalogue   Catalogue
	Transcripts Transcripts
	Records     Records
	Dispatcher  exec.Dispatcher
	Revoker     Revoker
	Audit       AuditPublisher
	Metrics     Metrics

	// Remote follows and stops turns running on other nodes; nil serves
	// this node's own.
	Remote Remote
	// Rate counts a person's turn starts across the fleet; nil counts them
	// on this node alone.
	Rate TurnRate
	// Instructions reads each person's own instructions; nil keeps none, as
	// on a node with no coordination store.
	Instructions Instructions

	// Files keeps a conversation's files, the images a person attaches, and
	// answers whether a file a draft change names is the person's. Nil keeps
	// none: a question takes no attachment, and every draft change naming a
	// file is refused.
	Files Files

	// Sessions is where a turn serves its tools to its model's harness, as the
	// one MCP server `crewlet` (ADR-0049): this process's tool-session host.
	Sessions *toolsession.Host

	// Checks are what a plan's checks read with; nil binds nothing.
	Checks CheckReads

	// Hold is the company's hold ([Hold], ADR-0205); nil holds nothing, as
	// on a node with no coordination store.
	Hold Hold

	// OwnURLs are the addresses this deployment is reached at (the person's,
	// the public listener's and the artifact origin's, a template included),
	// whose hosts browser_open never opens beside the host a question was
	// asked on (ADR-0187).
	OwnURLs []string

	// Clock is the fleet's time a proposal's expiry is minted and judged on
	// (internal/assistant/proposal, ADR-0203): the engine's FleetTime().
	Clock fleettime.Clock

	// LogClock is the assistant log's clock, the one the windows that age
	// what that log stamped are judged on (a browser call's claim and report,
	// a write's unknown; coord.LogReading): the engine's assistant log.
	LogClock LogClock

	// Now is injectable so a test pins every instant.
	Now func() time.Time
}

// Service runs a node's Dashboard Assistant turns: it starts them, streams
// them, stops them and answers a person's conversations.
type Service struct {
	node         string
	incarnation  string
	company      Company
	checks       CheckReads
	ownHosts     ownHosts
	acts         func(ctx context.Context, p iam.Principal) ([]string, error)
	models       Models
	budget       Budget
	catalogue    Catalogue
	transcripts  Transcripts
	records      Records
	dispatcher   exec.Dispatcher
	revoker      Revoker
	audit        AuditPublisher
	metrics      Metrics
	remote       Remote
	rate         TurnRate
	files        Files
	instructions Instructions
	sessions     *toolsession.Host
	hold         Hold
	clock        fleettime.Clock
	logClock     LogClock
	now          func() time.Time
	log          *slog.Logger

	hub     *live.Hub
	limiter *costlimit.Limiter
	// opens is the stream-open rate ([StreamOpensPerMinute]).
	opens *costlimit.Limiter

	// base is every turn's parent context, cancelled with errDraining when
	// the node stops.
	base   context.Context
	cancel context.CancelCauseFunc

	mu       sync.Mutex
	decliner Decliner
	// attempts are the turn starts in flight here ([Service.Start]).
	attempts map[uuid.UUID]*attempt
	turns    map[uuid.UUID]*turn
	running  map[uuid.UUID]int
	streams  int
	// streaming counts each person's open streams ([StreamsPerPerson]).
	streaming map[uuid.UUID]int
	closed    bool
	// boxFiles is what the boxes of the conversations here left (box.go).
	boxFiles boxFiles
	titlesWG sync.WaitGroup
	reaperWG sync.WaitGroup
	// admissions counts the starts and resumes admitted and not yet either
	// running or given up: what Close waits for before it gathers the
	// runners, so a start that passed its admission just before Close is
	// never missed.
	admissions sync.WaitGroup
}

// turnNamespace is the UUIDv5 namespace a turn's id is derived in from the
// operation it was asked under, so a retry of one question is one turn.
var turnNamespace = uuid.MustParse("3f9d6a1c-8e2b-5c47-a1d9-6b0e4f2c8a73")

// New builds the service.
func New(d Deps) (*Service, error) {
	var missing []string
	for name, absent := range map[string]bool{
		"Node": strings.TrimSpace(d.Node) == "", "Company": d.Company == nil,
		"Acts":   d.Acts == nil,
		"Models": d.Models == nil, "Budget": d.Budget == nil,
		"Catalogue":   d.Catalogue == nil,
		"Transcripts": d.Transcripts == nil, "Records": d.Records == nil,
		"Dispatcher": d.Dispatcher == nil, "Revoker": d.Revoker == nil,
		"Audit": d.Audit == nil, "Metrics": d.Metrics == nil,
		"Sessions": d.Sessions == nil, "Clock": d.Clock.IsZero(), "LogClock": d.LogClock == nil,
	} {
		if absent {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("assistant: Deps.%s required: the assistant runs beside an "+
			"engine that holds every one of them", strings.Join(missing, ", Deps."))
	}
	if node, _, ok := incarnation.Split(d.Incarnation); !ok || node != d.Node {
		return nil, fmt.Errorf("assistant: Deps.Incarnation %q is not a boot of node %q: a turn "+
			"records the process that runs it", d.Incarnation, d.Node)
	}
	now := d.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	base, cancel := context.WithCancelCause(context.Background())
	var tap live.Tap
	if d.Remote != nil {
		tap = d.Remote.Publish
	}
	s := &Service{
		node: d.Node, incarnation: d.Incarnation, company: d.Company, checks: d.Checks, acts: d.Acts,
		models: d.Models, budget: d.Budget,
		catalogue: d.Catalogue, transcripts: d.Transcripts,
		records: d.Records, dispatcher: d.Dispatcher, revoker: d.Revoker, audit: d.Audit,
		metrics: d.Metrics, remote: d.Remote, rate: d.Rate, files: d.Files,
		instructions: d.Instructions, sessions: d.Sessions, hold: d.Hold, clock: d.Clock, logClock: d.LogClock, now: now,
		log: logging.Get("assistant"),
		hub: live.NewHub(now, proposal.TTL, tap),
		limiter: costlimit.New(costlimit.Rates{
			PrincipalRate: TurnsPerMinute / 60.0, PrincipalBurst: TurnBurst,
			ScopeRate: NodeTurnsPerSecond, ScopeBurst: NodeTurnBurst,
		}, now),
		opens: costlimit.New(costlimit.Rates{
			PrincipalRate: StreamOpensPerMinute / 60.0, PrincipalBurst: StreamOpenBurst,
			ScopeRate: NodeStreamOpensPerSecond, ScopeBurst: NodeStreamOpenBurst,
		}, now),
		base: base, cancel: cancel,
		turns: map[uuid.UUID]*turn{}, running: map[uuid.UUID]int{},
		streaming: map[uuid.UUID]int{}, attempts: map[uuid.UUID]*attempt{},
	}
	// AN OWN ADDRESS THAT NAMES NO HOST is one browser_open cannot keep from
	// opening, so it is said rather than dropped in silence.
	var dropped []string
	s.ownHosts, dropped = ownHostsOf(d.OwnURLs)
	for _, raw := range dropped {
		s.log.Warn("assistant_own_url_unread", "url", redact.Secrets(raw),
			"detail", "names no host, so browser_open does not know it as the engine's own")
	}
	s.reaperWG.Add(1)
	go s.reapLoop()
	return s, nil
}

// turnRateScope is the costlimit scope every turn start is taken from.
const turnRateScope = "assistant.turn"

// offeredTools is what a turn of person may call: the catalogue's offer, or a
// brief's reads, with the web where the company reads it and its own
// conversation's earlier messages.
func (s *Service) offeredTools(person iam.Principal, acts []string, briefing bool) []catalog.Tool {

	offered := s.catalogue.Offered(person, acts)
	var tools []catalog.Tool
	if briefing {
		tools = briefTools(offered)
	} else {
		tools = append(s.withWeb(offered), catalog.RecallTool())
	}
	return tools
}

// withWeb is tools with the web reads: a page by its address always, and a
// search where the model's harness has a search-only run.
func (s *Service) withWeb(tools []catalog.Tool) []catalog.Tool {
	tools = append(slices.Clone(tools), catalog.FetchWebPageTool())
	if s.models.Searches() {
		tools = append(tools, catalog.SearchWebTool())
	}
	return tools
}

// ReadsImages reports whether a question's images are handed to its model:
// the assigned model's run takes them ([Models.ReadsImages]).
func (s *Service) ReadsImages() bool { return s.models.ReadsImages() }

// Expect has the node make ready for a question that is on its way ([Models.Expect]).
func (s *Service) Expect() { s.models.Expect() }

// instructionsOf is the person's own layer for this turn. An unreadable one is
// none, logged without its words: a style preference never stops an answer.
func (s *Service) instructionsOf(ctx context.Context, p iam.Principal) config.AssistantInstructions {
	if s.instructions == nil {
		return config.AssistantInstructions{}
	}
	in, err := s.instructions(ctx, p)
	if err != nil {
		s.log.WarnContext(ctx, "assistant_instructions_unread", "seat", p.Seat,
			"error", redact.Secrets(err.Error()))
		return config.AssistantInstructions{}
	}
	return in
}

// imagesOf are the bytes of the files a question carried, as its model is
// handed them, or none where the model takes no image.
func (s *Service) imagesOf(ctx context.Context, p iam.Principal, conversation uuid.UUID,
	files []StoredFile) ([]llm.Image, error) {

	if len(files) == 0 || !s.ReadsImages() {
		return nil, nil
	}
	out := make([]llm.Image, 0, len(files))
	for _, f := range files {
		stored, data, err := s.files.Open(ctx, p.ID, conversation, f.FileID)
		if err != nil {
			return nil, fmt.Errorf("assistant: attachment %s: %w", f.FileID, err)
		}
		out = append(out, llm.Image{MediaType: stored.MediaType, Data: data})
	}
	return out, nil
}

// Eligible says whether p may use the assistant on this node now, and the
// first reason not, in the order `/viewer` reports them: the company assigns
// it no model, its model is one no helper can run on, or p is not a person
// signed in through their own browser. The authority table's own verdict is
// the HTTP surface's, which holds the chart.
func (s *Service) Eligible(p iam.Principal) (bool, wire.ViewerReason) {
	c, _ := s.company()
	if c == nil || !c.Assistant.On() {
		return false, wire.ViewerNoModel
	}
	if _, err := c.AssistantModel(); err != nil {
		return false, wire.ViewerModelProblem
	}
	if iam.SignedInPerson(p) != "" {
		return false, wire.ViewerNotAPerson
	}
	return true, ""
}

// vendors are the vendors whose pages the company's people may be shown.
func (s *Service) vendors() outside.Set {
	c, _ := s.company()
	return outside.Of(c)
}

// AssignedModel is the model the company assigns Ask Crewlet, as anybody is
// shown it, or nil where it assigns none: the entry's key, and the model it
// names where that is written out rather than a reference to resolve.
func (s *Service) AssignedModel() *wire.ViewerModel {
	c, _ := s.company()
	if c == nil || !c.Assistant.On() {
		return nil
	}
	m := &wire.ViewerModel{Key: c.Assistant.Model, Label: c.Assistant.Model}
	if entry, ok := c.Providers.LLM[m.Key]; ok && entry.Model != "" &&
		len(envref.Names(entry.Model)) == 0 {
		m.Label = entry.Model
	}
	return m
}

// eligible is [Service.Eligible] as an error.
func (s *Service) eligible(p iam.Principal) error {
	if ok, reason := s.Eligible(p); !ok {
		detail := iam.SignedInPerson(p)
		if detail == "" {
			detail = string(reason)
		}
		return &NotAvailable{Reason: reason, Detail: detail}
	}
	return nil
}

// TurnStart is one question.
type TurnStart struct {
	// Person is the resolved person asking.
	Person       iam.Principal
	Conversation uuid.UUID
	// Key is the request's Idempotency-Key, scoped to the person: the same
	// key is the same turn.
	Key   string
	Input string
	// Page is the validated page context, nil when the person removed it.
	Page *wire.PageContext
	// Read is the read grant derived from THIS request.
	Read exec.Grant
	// Attachments are files the person uploaded to the conversation for
	// this question ([wire.TurnRequest.Attachments]).
	Attachments []uuid.UUID
	// Mode is what the question asks for ([wire.TurnRequest.Mode]); empty
	// is [wire.TurnAsk].
	Mode wire.TurnMode
	// Browser works one outside plan step in the person's desktop browser
	// ([wire.TurnRequest.Browser]); Input is then empty.
	Browser *wire.BrowserRequest
	// PlanStep asks about one step of a plan in the engine's words
	// ([wire.TurnRequest.PlanStep]); Input is then empty.
	PlanStep *wire.PlanStepRequest
	// DesktopBrowser is the person asking from the desktop app, whose
	// browser works a plan step from its button: words only, never a tool
	// ([wire.TurnRequest.DesktopBrowser]).
	DesktopBrowser bool
	// HeldFiles are where the files the conversation's plan steps downloaded
	// are now ([wire.TurnRequest.HeldFiles]): words only.
	HeldFiles []wire.HeldFile
	// DesktopOpen offers browser_open ([wire.TurnRequest.DesktopOpen]), and
	// Origin is the host the question was asked on, the engine's own, which
	// browser_open never opens.
	DesktopOpen bool
	Origin      string
	// DesktopUseTab offers browser_use_tab ([wire.TurnRequest.DesktopUseTab]),
	// and DesktopTabs browser_tabs and a tab on each browser call
	// ([wire.TurnRequest.DesktopTabs]).
	DesktopUseTab, DesktopTabs bool
	// BrowserContext is the desktop browser as the question found it
	// ([wire.TurnRequest.BrowserContext]).
	BrowserContext *wire.BrowserContext
}

// TurnID is the turn a question asked under the operation key starts: the
// same key is always the same turn, so a retry of one question is one turn,
// and the HTTP surface can derive the turn's grant before the turn exists.
func TurnID(key string) uuid.UUID { return uuid.NewSHA1(turnNamespace, []byte(key)) }

// StreamPath is where a client reads a turn of a conversation.
func StreamPath(conversation, turn uuid.UUID) string {
	return "/assistant/conversations/" + conversation.String() + "/stream?turn=" + turn.String()
}

// Start starts a turn and answers where to read it. Nothing is spent and
// nothing is recorded until the person may use the assistant, their load
// allows another turn, the company's windows have room and a model chain
// resolves.
//
// ONE ATTEMPT AT A TIME PER TURN: a start under a key whose first attempt is
// still in flight on this node (a client retrying on its own timeout) waits
// for that attempt and answers what it answered, rather than running a second
// loop for one turn. Its own read grant is ended unused.
func (s *Service) Start(ctx context.Context, ts TurnStart) (wire.TurnAccepted, error) {
	id := TurnID(ts.Key)
	s.mu.Lock()
	if first, ok := s.attempts[id]; ok {
		s.mu.Unlock()
		if ts.Read != nil {
			s.revoker.Revoke(ts.Read.ID())
		}
		select {
		case <-first.done:
			return first.accepted, first.err
		case <-ctx.Done():
			return wire.TurnAccepted{}, fmt.Errorf("assistant: wait for the first "+
				"attempt at turn %s: %w", id, ctx.Err())
		}
	}
	a := &attempt{done: make(chan struct{})}
	s.attempts[id] = a
	s.mu.Unlock()
	a.accepted, a.err = s.start(ctx, ts)
	s.mu.Lock()
	delete(s.attempts, id)
	s.mu.Unlock()
	close(a.done)
	return a.accepted, a.err
}

// attempt is one start of a turn in flight on this node, and what it
// answered once done is closed.
type attempt struct {
	done     chan struct{}
	accepted wire.TurnAccepted
	err      error
}

// start is one attempt at [Service.Start].
func (s *Service) start(ctx context.Context, ts TurnStart) (wire.TurnAccepted, error) {
	// A GRANT NO RUNNER TAKES IS ENDED HERE: every return below that starts
	// nothing (a retry answered with the turn it already started, a refusal,
	// a failure) leaves the grant derived for this request revoked rather
	// than live for its five minutes.
	started := false
	defer func() {
		if !started {
			if ts.Read != nil {
				s.revoker.Revoke(ts.Read.ID())
			}
		}
	}()
	if err := s.eligible(ts.Person); err != nil {
		return wire.TurnAccepted{}, err
	}
	input := strings.TrimSpace(ts.Input)
	if err := wire.ValidateHeldFiles(ts.HeldFiles); err != nil {
		return wire.TurnAccepted{}, invalid("held_files: %v", err)
	}
	// A PLAN'S OWN REQUEST (a step in the browser, or a question about a
	// step) is worded by the engine from the step it names.
	byPlan := ts.Browser != nil || ts.PlanStep != nil
	switch {
	case ts.Browser != nil && ts.PlanStep != nil:
		return wire.TurnAccepted{}, invalid("a turn works a plan step in the browser or asks " +
			"about one, never both: send browser or plan_step")
	case byPlan && (input != "" || len(ts.Attachments) > 0 ||
		(ts.Mode != "" && ts.Mode != wire.TurnAsk) || ts.BrowserContext != nil):
		return wire.TurnAccepted{}, invalid("browser and plan_step ask their question in the " +
			"engine's words: send no input.text, attachments, mode or browser_context with them")
	case byPlan && ts.Read == nil:
		return wire.TurnAccepted{}, errors.New("assistant: a turn needs the read grant " +
			"derived from the request that asked it")
	case byPlan:
	case input == "":
		return wire.TurnAccepted{}, invalid("input.text is empty: ask a question")
	case utf8.RuneCountInString(input) > wire.InputMaxRunes:
		return wire.TurnAccepted{}, invalid("input.text is %d characters and the most a "+
			"question may be is %d", utf8.RuneCountInString(input), wire.InputMaxRunes)
	case ts.Read == nil:
		return wire.TurnAccepted{}, errors.New("assistant: a turn needs the read grant " +
			"derived from the request that asked it")
	}
	page, err := admitPage(ts.Page)
	if err != nil {
		return wire.TurnAccepted{}, invalid("page_context: %v", err)
	}
	if ts.Mode == "" {
		ts.Mode = wire.TurnAsk
	}
	switch {
	case !ts.Mode.Valid():
		return wire.TurnAccepted{}, invalid("mode %q is not one of %s", ts.Mode,
			words.Or(wire.TurnModes))
	case ts.Mode == wire.TurnBrief && page == nil:
		return wire.TurnAccepted{}, invalid("mode brief needs the page_context it briefs")
	case ts.Mode == wire.TurnBrief && len(ts.Attachments) > 0:
		return wire.TurnAccepted{}, invalid("mode brief takes no attachments")
	case ts.Mode == wire.TurnBrief && ts.BrowserContext != nil:
		return wire.TurnAccepted{}, invalid("mode brief briefs the dashboard's page: send no " +
			"browser_context")
	}
	desktop, err := admitBrowser(ts.BrowserContext, func(key string) bool { return s.ownHost(key, ts.Origin) })
	if err != nil {
		return wire.TurnAccepted{}, invalid("browser_context: %v", err)
	}
	briefing := ts.Mode == wire.TurnBrief
	// A BROWSER STEP IS BOUND BEFORE ANYTHING IS RECORDED, from the plan as
	// the person reads it now: the request names a card, a step and a scope,
	// and the engine decides the rest (ADR-0186).
	var browser *browserScope
	if ts.Browser != nil {
		if browser, err = s.bindBrowser(ctx, ts.Person, ts.Conversation, ts.Read, *ts.Browser, ts.Key); err != nil {
			return wire.TurnAccepted{}, err
		}
		input = browserQuestion
		ts.Input = input
	}
	var asked *planAsk
	if ts.PlanStep != nil {
		if asked, err = s.bindPlanStep(ctx, ts.Person, ts.Conversation, ts.Read, *ts.PlanStep); err != nil {
			return wire.TurnAccepted{}, err
		}
		input = wire.PlanAskQuestions()[asked.act]
		ts.Input = input
	}
	input = redact.Secrets(input)
	ts.Page = page
	attached, attachErr := s.attachmentsOf(ctx, ts)
	if attachErr != nil {
		return wire.TurnAccepted{}, attachErr
	}
	id := TurnID(ts.Key)
	accepted := wire.TurnAccepted{TurnID: id, StreamURL: StreamPath(ts.Conversation, id)}

	// THE SAME KEY IS THE SAME TURN: a retry whose first attempt landed
	// answers the turn it started, wherever it is now.
	if s.runningHere(id) {
		return accepted, nil
	}
	switch _, turnErr := s.transcripts.Turn(ctx, ts.Person.ID, id); {
	case turnErr == nil:
		return accepted, nil
	case !errors.Is(turnErr, assistantdomain.ErrNotFound):
		return wire.TurnAccepted{}, s.readFailure(turnErr)
	}
	// A MODEL KNOWN UNUSABLE REFUSES THE QUESTION HERE, before anything is
	// recorded or counted, in the words a failed round would have used
	// ([Service.ModelNotice] is the same reading for `/viewer`). After the
	// retry check above, so a retry of a question that already started is
	// answered with its turn whatever the model's state now.
	if refusal := s.modelRefusal(ctx, ts.Person); refusal != nil {
		return wire.TurnAccepted{}, refusal
	}

	history, err := s.transcripts.Transcript(ctx, ts.Person.ID, ts.Conversation)
	if err != nil {
		return wire.TurnAccepted{}, s.readFailure(err)
	}
	// A PARKED TURN WAITS ON ITS CARDS, NOT ON THE CONVERSATION: a new
	// question is taken, and the parked turn is closed superseded just
	// before this one opens (its proposals stay approvable until they
	// expire). A turn that is running holds the conversation.
	var past *assistantdomain.Turn
	if current, lapseErr := s.lapseOpen(ctx, ts.Person.ID, history, s.logReading(ctx)); lapseErr != nil {
		return wire.TurnAccepted{}, lapseErr
	} else if open := history.Conversation.OpenTurn; current && open != uuid.Nil {
		row, parked := parkedIn(history, open)
		if !parked {
			return wire.TurnAccepted{}, ErrTurnRunning
		}
		past = &row
	}
	acts, err := s.acts(ctx, ts.Person)
	if err != nil {
		return wire.TurnAccepted{}, fmt.Errorf("assistant: the writes the person may "+
			"propose: %w", err)
	}
	if err = s.admit(ctx, ts.Person); err != nil {
		return wire.TurnAccepted{}, err
	}
	defer s.admissions.Done()
	admitted := true
	defer func() {
		if admitted {
			s.unadmit(ts.Person.ID)
		}
	}()

	// A HELD COMPANY STARTS NO TURN, before any spend (ADR-0205).
	if err = s.refuseHeld(); err != nil {
		return wire.TurnAccepted{}, err
	}
	meter, err := s.budget.Meter(ctx, ts.Person)
	if err != nil {
		return wire.TurnAccepted{}, fmt.Errorf("assistant: the turn's budget meter: %w", err)
	}
	if refusal := budgetRefusal(ctx, meter); refusal != nil {
		return wire.TurnAccepted{}, refusal
	}
	purpose := types.AuxAssistantTurn
	if briefing {
		purpose = types.AuxAssistantBrief
	}
	use := auxspend.Use{Stage: types.AuxStageOperator, Purpose: purpose, TurnID: id.String()}
	// A BRIEF NEEDS NO BOX: a few reads and one card.
	var box *turnBox
	if !briefing {
		box = newTurnBox(&s.boxFiles)
	}
	provider, key, err := s.models.Model(ctx, ts.Person, use, box.offered())
	if err != nil {
		return wire.TurnAccepted{}, &Unavailable{Cause: err}
	}

	if past != nil {
		if supersedeErr := s.supersede(ctx, ts.Person, ts.Key, *past); supersedeErr != nil {
			return wire.TurnAccepted{}, supersedeErr
		}
	}
	t := s.newTurn(ts.Person, ts.Conversation, id, ts.Key, ts.Read, ts.Page, acts)
	t.in(box)
	t.decidedBy(provider)
	t.subjects = subjectsOf(ts.Input, ts.Page)
	if browser != nil {
		// THE STEP'S INTEGRATION is what the person asked about: a change a
		// page read leads to is held to it.
		t.workOn(browser)
		if browser.Integration != "" {
			t.subjects = append(t.subjects, browser.Integration)
		}
		// THE STEP'S WORDS ARE THE PLAN'S, its author's: the plan's taint
		// labels the run, as it labels every turn it is told to.
		t.toldOf(browser.Taint)
	}
	offered := suggestedIn(history.Cards)
	t.desktop = ts.DesktopBrowser
	// THE PLAN'S OWN QUESTION IS NEVER THE PERSON'S: it opens no place,
	// gives no value as theirs and moves no plan (ADR-0186).
	t.plansOwn = byPlan
	if !byPlan {
		t.question = offered.ownQuestion(ts.Input)
	}
	t.typed = browser == nil && asked == nil && !briefing && offered.own(ts.Input)
	// A PLAN STEP'S RUN ASKS FOR NO OTHER SITE, EVER: desktop_open beside a
	// browser binding is not taken, whatever the client sent, or the run's
	// later segments would be offered browser_open.
	t.desktopOpen, t.origin = ts.DesktopOpen && browser == nil, ts.Origin
	t.desktopUseTab = ts.DesktopUseTab && browser == nil && !briefing
	t.desktopTabs = ts.DesktopTabs && !briefing
	// THE PAGE THE PERSON ADDED IS A PAGE READ, from the first round: every
	// rule for a turn that read a page's text holds before any tool is
	// offered, and rides every park ([turn.pageRead]).
	if desktop != nil && desktop.Page != nil {
		t.readAnswer(provenance.SourceBrowserPage, provenance.TrustExternal)
	}
	t.seePerson(personsOwn(history, offered), t.question, ts.Page)
	t.brief.on = briefing
	var chip *wire.PageChip
	if ts.Page != nil {
		chip = &wire.PageChip{Title: ts.Page.Title, Screen: ts.Page.Screen}
	}
	// THE FRAME LOG OPENS BEFORE THE ROW SAYS THE TURN RUNS HERE: a stream
	// that reads the row running on this node then always finds its log,
	// and is never answered from the transcript as a turn whose runner died
	// ([Service.answerFromTranscript]), which would close a live turn
	// interrupted.
	s.openStream(t, history.Conversation, false, 0)
	abandon := func() {
		t.cancel(nil)
		s.hub.Forget(id)
	}
	var bound *wire.TurnBrowser
	if browser != nil {
		bound = &wire.TurnBrowser{PlanID: browser.Plan, Step: browser.Step}
	}
	// THE PLAN'S OWN QUESTION IS RECORDED AS THE PLAN'S, so no later read
	// takes it for the person's words (ADR-0186).
	var plansOwn *wire.TurnAsked
	if asked != nil {
		plansOwn = &wire.TurnAsked{PlanID: asked.planID, Step: asked.stepID, Act: asked.act}
	}
	if _, openErr := s.records.OpenTurn(ctx, t.write().Step("open"), assistantdomain.NewTurn{
		Conversation: ts.Conversation, Turn: id,
		Node: s.node, Incarnation: s.incarnation,
		PromptVersion: t.promptVersion(), Model: provider.Model(), ProviderKey: key, TraceID: traceOf(ctx),
		Page: chip, Browser: bound, Asked: plansOwn,
	}); errors.Is(openErr, assistantdomain.ErrTurnOpen) {
		// THE SAME KEY IS THE SAME TURN, decided by the record: an attempt
		// that raced its first one (on another node) starts nothing.
		abandon()
		return accepted, nil
	} else if openErr != nil {
		abandon()
		return wire.TurnAccepted{}, s.writeFailure(openErr)
	}
	t.messages = 1
	if recordErr := s.records.RecordMessage(ctx, t.write().Step("message", "question"), id,
		assistantdomain.NewMessage{ID: assistantdomain.MessageID(id, 1), Role: wire.RoleUser,
			Text: input, Page: chip, Attachments: refsOf(attached)}); recordErr != nil {
		s.log.WarnContext(ctx, "assistant_record_failed", "turn", id, "record", "question",
			"error", redact.Secrets(recordErr.Error()))
	}
	// A CONVERSATION IS NAMED BY ITS FIRST QUESTION AT ONCE, whatever its
	// first turn then does: stopped, failed or parked on a change, it is
	// still the conversation that question started, and the history lists
	// it by that question rather than as one more untitled entry. A title
	// the model writes once a first answer completes replaces it
	// ([Service.title]).
	if history.Conversation.Title == "" {
		title := conversationTitle(input)
		if briefing {
			title = briefTitle(ts.Page)
		}
		t.record(ctx, "title", func(ctx context.Context, w Write) error {
			return s.records.TitleConversation(ctx, w.Step("title", "question"), ts.Conversation,
				title, wire.TitleByModel)
		})
	}

	c, organization := s.company()
	tools := append(runTools(s.offeredTools(ts.Person, acts, briefing), browser.stepBound()),
		browserTools(browser, t.desktopTabs)...)
	// A SITE OUTSIDE A PLAN STEP is asked for only from the desktop app whose
	// browser takes one, and never on a turn a plan step bound.
	if ts.DesktopOpen && browser == nil && !briefing {
		tools = append(tools, catalog.OpenTool())
	}
	// THE PAGE IN FRONT is asked for on the same terms, where the app takes it.
	if t.desktopUseTab {
		tools = append(tools, catalog.UseTabTool())
	}
	earlier := historyEntries(history, ts.Person)
	if browser != nil {
		earlier = withoutRuns(earlier, browser.Earlier)
	}
	summary := summaryOf(history, ts.Person)
	// WORDS WRITTEN AFTER OUTSIDE TEXT, carried in the history the prompt
	// is handed, label the turn as its own reads would, before any gate
	// that holds a move to the person's own words reads it (ADR-0186).
	t.toldOf(historyTaint(earlier, summary))
	t.used(historyApps(earlier, summary))
	if summary != nil {
		t.used(summary.Apps)
	}
	t.attachments = attached
	images, err := s.imagesOf(ctx, ts.Person, ts.Conversation, attached)
	if err != nil {
		return wire.TurnAccepted{}, s.readFailure(err)
	}
	in := promptInput{Person: ts.Person, Apps: iam.Expand(ts.Person.Grants), Now: s.now(),
		History: earlier, Summary: summary, Page: ts.Page, Boundary: t.boundary, Question: input,
		Proposes: proposes(tools), HandsOver: handOverTool(tools),
		Attachments: refsOf(attached), ReadsImages: len(images) > 0,
		Desktop: browserNowBlock(desktop, t.desktopUseTab, t.boundary)}
	if browser != nil {
		in.Browser = browserBlock(browser, t.boundary)
		if browser.Refusal != "" {
			t.readAnswer(provenance.SourceAPIAnswer, refusalTrust)
		}
		// THE LAST RUN'S ROWS NAME THE PAGE'S CONTROLS, fenced as the site's.
		if len(browser.Rows) > 0 {
			t.readAnswer(provenance.SourceBrowserPage, earlierActsTrust)
		}
	}
	if c != nil {
		in.Company, in.Zone = c.Name, c.Location()
		in.CompanyInstructions = c.Assistant.Instructions
	}
	if !briefing {
		told := ledgerOf(history, ts.Person).told(in.Zone)
		in.Ledger = told.block
		t.used(told.apps)
		var active *wire.PlanCard
		in.Plan, active = s.planNow(ctx, ts.Read, history, planAsked{desktop: ts.DesktopBrowser,
			bound: browser != nil, held: ts.HeldFiles, boundary: t.boundary, reach: t.reach})
		if asked != nil {
			in.Plan += "\n\n" + planAskBlock(asked)
		}
		t.onPlan(active)
		// A PLAN WRITTEN AFTER OUTSIDE TEXT labels every turn it is told to:
		// its titles and verify are its author's words, which the text may
		// have shaped (ADR-0186).
		if active != nil {
			t.toldOf(active.Taint)
		}
		// A PLAN MOVES FROM THE CHAT ONLY AT THE PERSON'S OWN TYPED QUESTION, on
		// its first segment: every move while no outside text reached the
		// conversation or shaped the plan, and after it only going on with,
		// checking or stopping the plan they started (ADR-0186, [reachOf]).
		reach := t.reach(active)
		if reach == reachAll && offersReopen(active) {
			tools = append(tools, catalog.ReopenTool())
		}
		if t.moves = reach != reachNone && offersMoves(active); t.moves {
			tools = append(tools, catalog.MoveTool())
		}
	}
	in.Instructions = s.instructionsOf(ctx, ts.Person)
	if organization != nil {
		if seat := organization.SeatByHandle(ts.Person.Seat); seat != nil {
			in.Name = seat.Name
		}
	}

	run := loopRun{messages: buildMessages(in), images: images, provider: provider, key: key,
		meter: meter,
		tools: tools, steps: MaxRounds, timeout: TurnTimeout,
		fresh: history.Conversation.Title == "", question: input}
	if desktop != nil && desktop.Page != nil {
		run.added = desktop.Site
	}
	if briefing {
		run.messages = buildBriefMessages(in)
		run.meter = &briefMeter{inner: meter}
		// THE ANSWER'S ROUNDS ARE KEPT: reads run in the first rounds, and
		// the answer and its one retry each have one of their own after
		// them ([BriefReadRounds]).
		reads := min(run.steps, BriefReadRounds)
		t.mu.Lock()
		t.brief.readRounds = reads
		t.mu.Unlock()
		run.rounds = reads + BriefAnswerAttempts
		run.terminate = []string{catalog.AnswerBriefTool}
	}
	admitted, started = false, true
	s.track(t)
	go t.run(run) //nolint:contextcheck // the turn's own lifetime (t.ctx, under the service's base), never the request's: a turn outlives the POST that started it
	return accepted, nil
}

// parkedIn is the conversation's turn id when it is parked on a proposal.
func parkedIn(t assistantdomain.Transcript, id uuid.UUID) (assistantdomain.Turn, bool) {
	for _, row := range t.Turns {
		if row.ID == id {
			return row, row.State == wire.TurnWaitingForApproval
		}
	}
	return assistantdomain.Turn{}, false
}

// supersede closes a parked turn the person asked past, under the asking
// request's operation (a retried question records it once), and tells its
// stream it ended. It withdraws nothing: the proposals it waited on stay
// approvable until they expire, and one approved later is applied and shown
// on its card without resuming the loop ([Service.Resume]). A turn an
// approval resumed a moment before is running again, and holds the
// conversation.
func (s *Service) supersede(ctx context.Context, p iam.Principal, key string,
	row assistantdomain.Turn) error {

	// READ BEFORE THE CLOSE, which drops the parked record: the last seq its
	// segment told, which the closing frames number after.
	var floor uint64
	keep, keepErr := s.parkedLoop(ctx, p.ID, row.ID)
	if keepErr == nil {
		floor = keep.Seq
	}
	err := s.records.CloseTurn(ctx, Write{Owner: p.ID, By: iam.ActorFor(p), Key: key,
		Steps: []string{"supersede"}}, row.ID, assistantdomain.TurnEnd{
		State: wire.TurnSuperseded, Steps: row.Steps})
	var moved *assistantdomain.TurnMoved
	switch {
	case errors.As(err, &moved) && moved.State.Final():
		// Another end landed first (a second question, its expiry): the
		// conversation is free either way.
		return nil
	case err != nil:
		return s.writeFailure(err)
	}
	row.State = wire.TurnSuperseded
	if _, err := s.tell(p, row, s.continuing(ctx, p.ID, row.ID, floor), nil); err != nil {
		s.log.WarnContext(ctx, "assistant_superseded_untold", "turn", row.ID,
			"error", redact.Secrets(err.Error()),
			"detail", "the turn is closed; a stream of it reads the transcript")
	}
	return nil
}

// newTurn builds a segment's runner state.
func (s *Service) newTurn(p iam.Principal, conversation, id uuid.UUID, key string,
	read exec.Grant, page *wire.PageContext, acts []string) *turn {

	ctx, cancel := context.WithCancelCause(s.base)
	return &turn{svc: s, person: p, by: iam.ActorFor(p), conversation: conversation, id: id,
		key: key, read: read, page: page, acts: acts, boundary: provenance.NewBoundary(),
		started: s.now(), ctx: ctx, cancel: cancel, done: make(chan struct{})}
}

// openStream opens the segment's frame log and writes its opening frames,
// answering the seq a client that drew everything before it reads after.
func (s *Service) openStream(t *turn, c assistantdomain.Conversation, resumed bool,
	floor uint64) uint64 {
	t.log = s.hub.Open(t.person.ID, t.conversation, t.id, floor)
	after := t.log.Last()
	t.emit(wire.Frame{Kind: wire.EventConversation, Conversation: &wire.ConversationEvent{
		Title: c.Title, CreatedAt: c.CreatedAt, Resumed: resumed}})
	if !resumed {
		used := &wire.PageContextEvent{Used: t.page != nil}
		if t.page != nil {
			used.Page = &wire.PageChip{Title: t.page.Title, Screen: t.page.Screen}
		}
		t.emit(wire.Frame{Kind: wire.EventPageContext, PageContext: used})
	}
	t.emit(wire.Frame{Kind: wire.EventStatus, Status: &wire.StatusEvent{
		State: wire.StatusThinking, StepsDone: t.steps}})
	return after
}

// proposalStates are t's proposals' states, by id.
func proposalStates(t assistantdomain.Transcript) map[uuid.UUID]wire.ProposalState {
	out := make(map[uuid.UUID]wire.ProposalState, len(t.Proposals))
	for _, p := range t.Proposals {
		out[p.ID] = p.State
	}
	return out
}

// historyEntries is a conversation's messages as the next turn re-reads them
// for reader, each answer with its cards' one-line summaries: a message or a
// card built from an app the reader no longer holds is its notice, so the
// model is never handed what the reader may no longer read.
func historyEntries(t assistantdomain.Transcript, reader iam.Principal) []historyEntry {
	summaries := map[uuid.UUID][]string{}
	apps := map[uuid.UUID][]string{}
	runs := map[uuid.UUID]bool{}
	for _, row := range t.Turns {
		runs[row.ID] = row.Browser != nil
	}
	for _, c := range t.Cards {
		card, visible := cards.Visible(c.Apps, c.Card, reader)
		if card.Plan != nil {
			// WHERE THE PERSON TOOK IT, not the card as first drawn.
			p := *card.Plan
			p.Stopped = t.Plans[p.PlanID].Stopped
			if p.Source == wire.PlanFromGoal {
				p = plan.Evaluate(p, t.Plans[p.PlanID], plan.Facts{Proposals: proposalStates(t)})
			}
			card.Plan = &p
		}
		summaries[c.Message] = append(summaries[c.Message], cardSummary(card))
		if visible {
			apps[c.Message] = append(apps[c.Message], c.Apps...)
		}
	}
	plans := plansOwnTurns(t)
	out := make([]historyEntry, 0, len(t.Messages))
	for _, m := range t.Messages {
		m = shownMessage(m, reader)
		out = append(out, historyEntry{Turn: m.Turn, Role: m.Role, Text: m.Text, Cards: summaries[m.ID],
			Apps: append(slices.Clone(m.Apps), apps[m.ID]...), Run: runs[m.Turn], Outside: m.Outside,
			PlansOwn: m.Role == wire.RoleUser && plans[m.Turn]})
	}
	return out
}

// plansOwnTurns are the turns of t whose question the plan asked in the
// engine's words, never the person: a step's run in the browser, and a
// plan's question about a step ([wire.TurnAsked]).
func plansOwnTurns(t assistantdomain.Transcript) map[uuid.UUID]bool {
	out := map[uuid.UUID]bool{}
	for _, row := range t.Turns {
		if row.Browser != nil || row.Asked != nil {
			out[row.ID] = true
		}
	}
	return out
}

// personsOwn are the messages the person wrote themselves in t: never a
// question the plan asked in the engine's words ([plansOwnTurns]), nor one a
// card offered them, which offered names ([suggested]).
func personsOwn(t assistantdomain.Transcript, offered suggested) []assistantdomain.Message {
	plans := plansOwnTurns(t)
	return slices.DeleteFunc(slices.Clone(t.Messages), func(m assistantdomain.Message) bool {
		return m.Role != wire.RoleUser || plans[m.Turn] || !offered.own(m.Text)
	})
}

// historyApps are the apps of the history a turn's prompt carries past its
// summary ([historyWindow]): what the turn knows before it reads anything.
func historyApps(entries []historyEntry, summary *historySummary) []string {
	from := 0
	if summary != nil {
		from = summary.Through
	}
	var out []string
	for _, e := range historyWindow(entries, from).Shown {
		out = append(out, e.Apps...)
	}
	return out
}

// offers reports whether tools hold the tool named name.
func offers(tools []catalog.Tool, name string) bool {
	return slices.ContainsFunc(tools, func(t catalog.Tool) bool { return t.Name == name })
}

// proposes reports whether tools hold a change the turn may propose.
func proposes(tools []catalog.Tool) bool {
	return slices.ContainsFunc(tools, func(t catalog.Tool) bool {
		return t.Kind == catalog.KindWrite || t.Kind == catalog.KindPageAction
	})
}

// budgetRefusal is the refusal a meter holds before any round, or nil.
func budgetRefusal(ctx context.Context, meter toolloop.BudgetMeter) error {
	err := toolloop.Refusal(ctx, meter)
	if err == nil {
		return nil
	}
	var b *toolloop.BudgetError
	if errors.As(err, &b) {
		return &BudgetRefused{Scope: b.Scope, Window: b.Window, Used: b.Used, Limit: b.Limit,
			ResetsAt: b.ResetsAt}
	}
	return &BudgetRefused{}
}

// admit takes one turn for p from their running allowance and the turn rate,
// or answers why not. A caller admitted calls s.admissions.Done once its
// runner is tracked or it gave up.
func (s *Service) admit(ctx context.Context, p iam.Principal) error {
	if err := s.admitHere(p); err != nil {
		return err
	}
	// THE FLEET'S COUNT, outside the lock: it is a round trip to the
	// coordination store, and no other person's start waits on it.
	if err := s.admitAcrossTheFleet(ctx, turnRateScope, p.ID, TurnsPerMinute,
		turnRateReason); err != nil {
		s.unadmit(p.ID)
		s.admissions.Done()
		return err
	}
	return nil
}

// admitHere takes one turn for p from this node's running allowance and
// turn rate.
func (s *Service) admitHere(p iam.Principal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.roomLocked(p); err != nil {
		return err
	}
	if refused := s.limiter.Take(turnRateScope, p.ID.String(), 1); refused != nil {
		return &Busy{RetryAfter: refused.RetryAfter, Reason: turnRateReason}
	}
	s.running[p.ID]++
	s.admissions.Add(1)
	return nil
}

// roomLocked refuses p a running turn on a draining node or past
// [RunningTurnsPerPerson].
func (s *Service) roomLocked(p iam.Principal) error {
	if s.closed {
		return &Unavailable{Cause: errDraining}
	}
	if s.running[p.ID] >= RunningTurnsPerPerson {
		return &Busy{RetryAfter: 5 * time.Second, Reason: fmt.Sprintf(
			"%d turns are running for this person; wait for one to finish",
			RunningTurnsPerPerson)}
	}
	return nil
}

// admitResume takes one running turn for p from this node's allowance alone:
// the turn rate counts questions, and a resume answers a decision.
func (s *Service) admitResume(p iam.Principal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.roomLocked(p); err != nil {
		return err
	}
	s.running[p.ID]++
	s.admissions.Add(1)
	return nil
}

// turnRateReason is what a person past their turn rate is told, on this node
// or across the fleet alike.
const turnRateReason = "too many questions in a short time; wait a moment"

// unadmit gives back a turn [Service.admit] took for a start that failed
// before its runner began.
func (s *Service) unadmit(person uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[person]--; s.running[person] <= 0 {
		delete(s.running, person)
	}
}

// track registers a runner about to start.
func (s *Service) track(t *turn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turns[t.id] = t
}

// release forgets a runner that ended and gives its person their turn back.
func (s *Service) release(t *turn) {
	s.mu.Lock()
	if s.turns[t.id] == t {
		delete(s.turns, t.id)
	}
	s.mu.Unlock()
	t.freeSlot()
	t.cancel(nil)
}

// runningHere reports whether this node runs turn id now.
func (s *Service) runningHere(id uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.turns[id]
	return ok
}

// liveHere reports whether this node runs turn id, or has a start of it in
// flight.
func (s *Service) liveHere(id uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, running := s.turns[id]
	_, starting := s.attempts[id]
	return running || starting
}

// local is the runner of turn id on this node, if it is the owner's.
func (s *Service) local(owner, id uuid.UUID) (*turn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.turns[id]
	if !ok || t.person.ID != owner {
		return nil, false
	}
	return t, true
}

// Stop stops one of the owner's turns: a running one is cancelled where it
// runs, and a parked one is closed stopped (its proposal can then no longer
// resume it). A turn already over answers the state it ended in.
//
// key is the operation the Stop was asked under (its Idempotency-Key, scoped
// to the person), which a parked turn's close and the declines of what it
// waited on are published under, so a retried Stop records nothing twice.
func (s *Service) Stop(ctx context.Context, owner, turnID uuid.UUID, key string) (wire.StopAnswer, error) {
	row, err := s.transcripts.Turn(ctx, owner, turnID)
	if err != nil {
		return wire.StopAnswer{}, s.readFailure(err)
	}
	p, how := iam.From(ctx)
	if row.State == wire.TurnWaitingForApproval && (how != iam.Resolved || p.ID != owner) {
		return wire.StopAnswer{}, errors.New("assistant: a parked turn is stopped by " +
			"its owner's own request")
	}
	return s.stopRow(ctx, p, row, Write{Owner: owner, By: iam.ActorFor(p), Key: key,
		Steps: []string{"stop"}})
}

// stopRow stops row as [Service.Stop] does, a parked turn's close and its
// declines published as w. p is the person asking, whose own request the
// caller has established for a parked turn.
func (s *Service) stopRow(ctx context.Context, p iam.Principal, row assistantdomain.Turn,
	w Write) (wire.StopAnswer, error) {

	owner, turnID, key := w.Owner, row.ID, w.Key
	// THE ROW DECIDES FIRST: a runner that has just parked or ended its turn
	// is still tearing down on this node for a moment after its record
	// landed, and cancelling it then stops nothing while the turn stays
	// parked. Only a turn the record still says runs is a runner's to stop, and
	// only one of the process it names: a runner that parked the turn here tears
	// down while another node, which resumed it, runs it already.
	switch {
	case row.State.Final():
		return wire.StopAnswer{State: row.State}, nil
	case row.State == wire.TurnWaitingForApproval:
		err := s.records.CloseTurn(ctx, w, turnID, assistantdomain.TurnEnd{
			State: wire.TurnStopped, Steps: row.Steps})
		var moved *assistantdomain.TurnMoved
		switch {
		case errors.As(err, &moved):
			return wire.StopAnswer{State: moved.State}, nil
		case err != nil:
			return wire.StopAnswer{}, s.writeFailure(err)
		}
		s.revoker.RevokeTurn(turnID)
		s.declineParked(ctx, p, row, key)
		if t, err := s.transcripts.Transcript(ctx, owner, row.Conversation); err == nil {
			s.settleWaiting(ctx, w, waitingSteps(t, turnID), wire.ProposalDeclined, nil, "", nil)
		} else {
			s.log.WarnContext(ctx, "assistant_stop_steps_unsettled", "turn", turnID,
				"error", redact.Secrets(err.Error()),
				"detail", "the turn is stopped; its waiting step reads as waiting on a reload")
		}
		return wire.StopAnswer{State: wire.TurnStopped}, nil
	}
	if t, ok := s.local(owner, turnID); ok && row.Incarnation == s.incarnation {
		return wire.StopAnswer{State: s.stopRunner(ctx, t)}, nil
	}
	if s.remote != nil {
		state, reach, err := s.remote.Stop(ctx, owner, turnID, row.Incarnation)
		switch {
		case errors.Is(err, ErrNotFound):
			return wire.StopAnswer{}, err
		case err != nil:
			return wire.StopAnswer{}, &Unavailable{Cause: err}
		case reach == live.ReachServed:
			return wire.StopAnswer{State: state}, nil
		case reach == live.ReachGone:
			// THE RUNNER DIED WITH THE TURN: there is nothing to stop,
			// and the turn is closed interrupted, once, as a stream of
			// it would close it.
			state, _, err := s.closeInterrupted(ctx, owner, row)
			if err != nil {
				return wire.StopAnswer{}, err
			}
			return wire.StopAnswer{State: state}, nil
		}
	}
	return wire.StopAnswer{}, &Unavailable{Cause: fmt.Errorf(
		"turn %s runs on node %s, which this node cannot reach", turnID, row.Node)}
}

// declineParked declines every proposal a stopped parked turn waited on, so
// none of them can be approved into a turn that has ended. A decline that does
// not land is logged: the turn is closed either way, and an approval of a
// proposal whose turn ended resumes nothing.
func (s *Service) declineParked(ctx context.Context, p iam.Principal, row assistantdomain.Turn,
	key string) {
	s.mu.Lock()
	d := s.decliner
	s.mu.Unlock()
	if d == nil {
		return
	}
	if err := d.DeclineTurn(ctx, approval.Stop{Owner: p.ID, Conversation: row.Conversation,
		Turn: row.ID, By: iam.ActorFor(p), Key: key}); err != nil {
		s.log.WarnContext(ctx, "assistant_stop_decline_failed", "turn", row.ID,
			"error", redact.Secrets(err.Error()))
	}
}

// stopRunner stops a turn this node runs and waits, at most [stopWait], for
// its runner to record its end, answering the state it truly ended in: stopped,
// or what it reached first (completed, waiting for approval, failed). A runner
// that has not ended in the wait is still running, the stop asked of it, and
// that is the answer; the client reads the end on the turn's stream.
func (s *Service) stopRunner(ctx context.Context, t *turn) wire.TurnState {
	t.stop()
	select {
	case <-t.done:
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.ended
	case <-ctx.Done():
	case <-time.After(stopWait):
	}
	return wire.TurnRunning
}

// stopWait is how long a Stop waits for the runner to record its end before
// answering: long enough for the loop to notice its cancelled context, which
// ends a model call in progress (a harness is signalled at once).
const stopWait = 5 * time.Second

// Stream writes one of the owner's turns of conversation to w from after seq
// after, until the segment ends, the subscriber falls behind or ctx ends. A
// segment that has ended with nothing after seq after answers [ErrCaughtUp],
// having written nothing: the client holds all of it.
//
// A turn this node runs (or ran in the last [live.EndedRetention]) is served
// from its frame log; frames the log no longer holds are answered with a
// snapshot of the transcript. A turn running elsewhere is followed through
// [Remote]; with none, or when no node answers for it, the transcript is the
// answer, and a turn whose runner this node was is closed interrupted.
func (s *Service) Stream(ctx context.Context, owner, conversation, turnID uuid.UUID, after uint64,
	w FrameWriter) error {

	// THE PERSON'S STREAMS ARE BOUNDED BEFORE ANYTHING IS READ: each one
	// holds a goroutine and a frame buffer for as long as its turn runs, and
	// one of an ended turn unseals the transcript to answer it.
	if err := s.streamOpened(ctx, owner); err != nil {
		return err
	}
	defer s.streamClosed(owner)
	row, err := s.transcripts.Turn(ctx, owner, turnID)
	if err != nil {
		return s.readFailure(err)
	}
	if row.Conversation != conversation {
		return fmt.Errorf("%w: turn %s is not in conversation %s", ErrNotFound, turnID, conversation)
	}
	l, node := s.streamSource(ctx, owner, row, after)
	if l != nil {
		return s.follow(ctx, owner, row, l, after, w)
	}
	gone := false
	if node != "" {
		reach, err := s.remote.Follow(ctx, owner, turnID, node, after, w)
		if err != nil || reach == live.ReachServed {
			return err
		}
		// Only the record's own runner gone ends the turn with it.
		gone = reach == live.ReachGone && node == row.Node
	}
	return s.answerFromTranscript(ctx, owner, row, after, w, gone)
}

// follow serves a stream from this node's frame log.
func (s *Service) follow(ctx context.Context, owner uuid.UUID, row assistantdomain.Turn,
	l *live.Log, after uint64, w FrameWriter) error {

	replay, sub, gap := l.Subscribe(after)
	defer sub.Cancel()
	replay, err := s.filled(ctx, owner, row, after, replay, gap)
	if err != nil {
		return err
	}
	for _, f := range replay {
		if err := w.Frame(f); err != nil {
			return err
		}
	}
	// WHETHER THIS STREAM HAS SAID ANYTHING: a subscription the ended log
	// closed before a single write is a client that already holds the whole
	// segment (it resumed after the `done`), told so rather than answered an
	// empty stream it would read as a drop ([live.ErrCaughtUp]). One closed
	// for falling behind is not: its client resumes from where it is.
	wrote := len(replay) > 0
	keepalive := time.NewTicker(wire.KeepaliveSeconds * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-keepalive.C:
			if err := w.Keepalive(); err != nil {
				return err
			}
			wrote = true
		case f, open := <-sub.C():
			if !open {
				if !wrote && !sub.Overflowed() {
					return live.ErrCaughtUp
				}
				return nil
			}
			if err := w.Frame(f); err != nil {
				return err
			}
			wrote = true
		}
	}
}

// filled is a log's frames after seq after as a stream is handed them: where
// the log no longer holds every frame after it (gap), a snapshot of the
// transcript first, then the frames numbered past the snapshot.
//
// THE SNAPSHOT IS NUMBERED JUST BELOW THE FIRST FRAME KEPT, never after
// after: a peer reads a replay a page at a time and asks again after the last
// frame it drew, and a snapshot filling its page alone would otherwise leave
// that ask in the gap, answered by another snapshot for every frame evicted.
func (s *Service) filled(ctx context.Context, owner uuid.UUID, row assistantdomain.Turn,
	after uint64, frames []wire.Frame, gap bool) ([]wire.Frame, error) {

	if !gap {
		return frames, nil
	}
	if len(frames) > 0 {
		// A gap is a first frame past after+1, so this never runs below after.
		after = frames[0].Seq - 2
	}
	snap, err := s.snapshot(ctx, owner, row, after)
	if err != nil {
		return nil, err
	}
	frames = slices.DeleteFunc(frames, func(f wire.Frame) bool { return f.Seq <= snap.Seq })
	return append([]wire.Frame{snap}, frames...), nil
}

// answerFromTranscript answers a stream no live log serves: a snapshot of what
// the transcript holds of the turn, then how it ended. A turn still open whose
// runner was this node, or whose runner the fleet found gone, died with it,
// and is closed interrupted once ([Service.closeInterrupted]).
func (s *Service) answerFromTranscript(ctx context.Context, owner uuid.UUID,
	row assistantdomain.Turn, after uint64, w FrameWriter, gone bool) error {

	snap, err := s.snapshot(ctx, owner, row, after)
	if err != nil {
		return err
	}
	if frameErr := w.Frame(snap); frameErr != nil {
		return frameErr
	}
	state := row.State
	var failure *wire.ErrorEvent
	switch {
	case state == wire.TurnRunning && row.Node == s.node && s.liveHere(row.ID):
		// A RUNNER OF THIS NODE HOLDS IT (starting, or between its log
		// and its track): the snapshot is what it can say now, and the
		// client asks again.
		return nil
	case state == wire.TurnRunning && (row.Node == s.node || gone):
		state, failure, err = s.closeInterrupted(ctx, owner, row)
		if err != nil {
			return err
		}
	case state == wire.TurnRunning:
		// Running on another node this one cannot follow: the snapshot is
		// what it can say, and the client asks again.
		return nil
	}
	seq := snap.Seq
	if failure != nil {
		seq++
		if err := w.Frame(frameAt(row, seq, s.now(), wire.Frame{Kind: wire.EventError,
			Error: failure})); err != nil {
			return err
		}
	}
	seq++
	return w.Frame(frameAt(row, seq, s.now(), wire.Frame{Kind: wire.EventDone,
		Done: &wire.DoneEvent{State: state, Steps: row.Steps, TraceID: row.TraceID}}))
}

// closeInterrupted closes a running turn whose runner died with it, and answers
// the state it is in now and the error a stream shows for it. A close that
// did not land is the caller's error to surface ([Service.writeFailure]),
// never an "interrupted" the record does not say: the client asks again, and
// the next attempt closes it.
//
// EXACTLY ONCE across the fleet: the close is published under an operation
// every node derives alike from the turn ([Derivation]), and the state log
// arbitrates the turn's end, so of two nodes noticing at once one records it
// and the other reads the state it landed in ([assistantdomain.TurnMoved]).
func (s *Service) closeInterrupted(ctx context.Context, owner uuid.UUID,
	row assistantdomain.Turn) (wire.TurnState, *wire.ErrorEvent, error) {

	state, err := s.closeDerived(ctx, derivedWrite(owner, row, "assistant_interrupt"), row.ID, assistantdomain.TurnEnd{
		State: wire.TurnInterrupted, Steps: row.Steps, ErrorCode: string(wire.ErrorTurnInterrupted)})
	if err != nil {
		return "", nil, err
	}
	if state != wire.TurnInterrupted {
		return state, nil, nil
	}
	return state, &wire.ErrorEvent{Code: wire.ErrorTurnInterrupted, Retryable: true,
		Message: wire.ErrorTurnInterrupted.Sentence()}, nil
}

// snapshot is the turn as the transcript holds it, numbered after seq after,
// cut to one frame ([fitSnapshot]).
func (s *Service) snapshot(ctx context.Context, owner uuid.UUID, row assistantdomain.Turn,
	after uint64) (wire.Frame, error) {

	written, err := s.transcripts.TurnTranscript(ctx, owner, row.ID)
	if err != nil {
		return wire.Frame{}, s.readFailure(err)
	}
	snap := &wire.SnapshotEvent{Messages: make([]wire.Message, 0, len(written.Messages)),
		Steps: make([]wire.StepEvent, 0, len(written.Steps)),
		Cards: make([]wire.CardEvent, 0, len(written.Cards))}
	for _, m := range written.Messages {
		snap.Messages = append(snap.Messages, m.Wire())
	}
	for _, st := range written.Steps {
		st.TurnID = row.ID
		snap.Steps = append(snap.Steps, st)
	}
	for _, c := range written.Cards {
		snap.Cards = append(snap.Cards, c.Event())
	}
	return fitSnapshot(frameAt(row, after+1, s.now(), wire.Frame{Kind: wire.EventSnapshot,
		Snapshot: snap}))
}

// frameAt stamps a frame's head for a stream no frame log numbers.
func frameAt(row assistantdomain.Turn, seq uint64, at time.Time, f wire.Frame) wire.Frame {
	f.V, f.ConversationID, f.TurnID, f.Seq, f.At = wire.ProtocolVersion, row.Conversation,
		row.ID, seq, at.UTC()
	return f
}

// streamOpenScope is the costlimit scope every stream open is taken from.
const streamOpenScope = "assistant.stream"

// streamOpened takes one of owner's open streams ([StreamsPerPerson]) and one
// stream open from their rate, on this node and on the fleet's counter, or
// answers why not; it keeps the active streams gauge.
func (s *Service) streamOpened(ctx context.Context, owner uuid.UUID) error {
	if err := s.takeStream(owner); err != nil {
		return err
	}
	if err := s.admitAcrossTheFleet(ctx, streamOpenScope, owner, StreamOpensPerMinute,
		streamRateReason); err != nil {
		s.streamClosed(owner)
		return err
	}
	return nil
}

// takeStream takes one of owner's open streams on this node.
func (s *Service) takeStream(owner uuid.UUID) error {
	s.mu.Lock()
	if s.streaming[owner] >= StreamsPerPerson {
		s.mu.Unlock()
		return &Busy{RetryAfter: 5 * time.Second, Reason: fmt.Sprintf(
			"%d streams are open for this person; close one", StreamsPerPerson)}
	}
	if refused := s.opens.Take(streamOpenScope, owner.String(), 1); refused != nil {
		s.mu.Unlock()
		return &Busy{RetryAfter: refused.RetryAfter, Reason: streamRateReason}
	}
	s.streaming[owner]++
	s.streams++
	n := s.streams
	s.mu.Unlock()
	s.metrics.Set(metrics.AssistantStreamsActive, float64(n), nil)
	return nil
}

// streamRateReason is what a person past their stream-open rate is told.
const streamRateReason = "too many streams opened in a short time; wait a moment"

// streamClosed gives back one of owner's open streams.
func (s *Service) streamClosed(owner uuid.UUID) {
	s.mu.Lock()
	if s.streaming[owner]--; s.streaming[owner] <= 0 {
		delete(s.streaming, owner)
	}
	s.streams--
	n := s.streams
	s.mu.Unlock()
	s.metrics.Set(metrics.AssistantStreamsActive, float64(n), nil)
}

// readFailure maps a read of the assistant's domain to what a caller acts on: a
// conversation, turn or card that is gone is [ErrNotFound], and one refused as
// written is [ErrInvalid].
//
// ANYTHING ELSE IS THE STORE'S OWN ERROR, returned as it is: a condition of
// the node (a copy behind its log, a log that refused the append, a store too
// busy to take it) or a fault. The surface tells the first in a person's words
// under its own hint, none where no wait clears it, and the second as a fault
// (internal/api/assistantapi). Told as [Unavailable], each read as "try again
// in two seconds" whatever it was.
func (s *Service) readFailure(err error) error {
	switch {
	case errors.Is(err, assistantdomain.ErrNotFound), errors.Is(err, assistantdomain.ErrPurged),
		errors.Is(err, assistantdomain.ErrErased):
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	case errors.Is(err, assistantdomain.ErrInvalid):
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return err
}

// writeFailure maps a write of the assistant's domain to what a caller acts on.
//
// A WRITE WHOSE OUTCOME NOBODY KNOWS ([ErrOutcomeUnknown]) is returned as
// itself: it may have landed, so it is no condition of the node, and the
// surface answers it as the unknown it is, naming the operation a retry sends
// again. Everything else reads as [Service.readFailure] maps it.
func (s *Service) writeFailure(err error) error {
	switch {
	case errors.Is(err, assistantdomain.ErrTurnRunning), errors.Is(err, assistantdomain.ErrTurnMoved):
		return fmt.Errorf("%w: %w", ErrTurnRunning, err)
	case errors.Is(err, ErrOutcomeUnknown):
		return err
	}
	return s.readFailure(err)
}
