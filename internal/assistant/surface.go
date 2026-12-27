package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/redact"
)

// THE ASSISTANT'S OWN SURFACE: the tools one turn offers. Never the agent
// runtime's tools.Surface (a seat's): every call is the person's own request
// through the API's one handler chain (ADR-0050).
//   - A READ is sent through the turn's read grant and shaped by [catalog.Shape]
//     into cards and model text: the ONE place an answer is redacted, fenced
//     and cut; the model is handed what it returns and nothing else.
//   - A WRITE or PAGE ACTION is never sent: its preview reads the object as the
//     person, [proposal.New] binds the change to its digest and revision, and
//     the loop suspends, the call unanswered, until the person decides (ADR-0051).
//   - A DOCS call sends nothing: the API reference, fence markers defused.
//   - A NAVIGATION builds an in-app link, its `permitted` asked by the record's
//     own read through the grant, or by the person's grants for a bare screen.

// errGrantEnded ends a turn whose read grant the guard no longer accepts: a
// 401 answered to the turn's own grant is the session ending, a sign-out or a
// revocation, never a refusal of the one request.
var errGrantEnded = errors.New("assistant: the turn's grant was refused")

// surface is one turn's tool surface.
type surface struct {
	t      *turn
	byName map[string]catalog.Tool
	defs   []llm.ToolDef
	// names resolves the arguments a tool declares as naming a seat, a
	// unit, a project or a space ([catalog.Tool.Names]), through the turn's
	// own grant, before a read is sent or a write is previewed, and holds
	// the call to its schema in the same pass, every fault of both in one
	// refusal ([catalog.Resolver.Prepare]).
	names *catalog.Resolver

	mu sync.Mutex
	// reads are the answers this segment's reads were given, by the call
	// ([readKey]): THE SAME READ IS NEVER SENT OR DRAWN TWICE IN ONE
	// SEGMENT. A model that asks again is handed what it was told, and the
	// person is not shown the same card a second time. A segment is one run
	// of the loop, so a turn resumed after an approval reads afresh.
	reads map[string]earlierRead
}

// earlierRead is what a read was answered, and the box that holds the file it names
// ([turnBox.run]), 0 where it names none.
type earlierRead struct {
	model string
	box   int64
}

var (
	_ toolloop.Surface  = (*surface)(nil)
	_ toolloop.Refuser  = (*surface)(nil)
	_ toolloop.Detacher = (*surface)(nil)
)

// newSurface offers tools in the catalogue's order.
func newSurface(t *turn, tools []catalog.Tool) *surface {
	s := &surface{t: t, byName: map[string]catalog.Tool{}, reads: map[string]earlierRead{},
		names: catalog.NewResolver(func(ctx context.Context, r exec.Request) (exec.Response, error) {
			// A DIRECTORY is decoded for its names and never handed on.
			r.ReadLimit = exec.PreviewMaxResponseBytes
			return t.svc.dispatcher.Do(ctx, t.read, r)
		})}
	for _, tool := range tools {
		if _, dup := s.byName[tool.Name]; dup {
			continue
		}
		s.byName[tool.Name] = tool
		s.defs = append(s.defs, llm.ToolDef{Name: tool.Name, Description: tool.Description,
			Parameters: tool.Parameters})
	}
	return s
}

// ToolDefs is every tool the turn offers, in a stable order so the rendered
// catalogue is byte-identical from round to round and the prompt cache holds.
func (s *surface) ToolDefs() []llm.ToolDef { return s.defs }

// Phase names the loop for telemetry.
func (s *surface) Phase() string { return "assistant" }

// AnnotationsOf is a tool's hints as its kind states them, which a harness reads
// to decide what may run beside what: a read, the docs and a navigation only
// read, and a change is proposed, so it destroys nothing until the person
// approves it.
func (s *surface) AnnotationsOf(name string) mcp.Annotations {
	tool, ok := s.byName[name]
	if !ok {
		return mcp.Annotations{}
	}
	switch tool.Kind {
	case catalog.KindRead, catalog.KindDocs, catalog.KindNavigate, catalog.KindOutside, catalog.KindPlan,
		catalog.KindBrief, catalog.KindRecall:
		return mcp.Annotations{ReadOnly: mcp.Yes, Destructive: mcp.No}
	}
	return mcp.Annotations{ReadOnly: mcp.No, Destructive: mcp.No}
}

// Detached reports a tool whose call may park the turn: a change waiting on
// the person's approval. Such a call runs alone ([toolloop.Detacher]), since a
// parked turn waits on one decision.
func (s *surface) Detached(name string) bool {
	switch s.byName[name].Kind {
	case catalog.KindWrite, catalog.KindPageAction, catalog.KindBrowser:
		return true
	}
	return false
}

// Admit binds one call to run once. The turn keeps its own record of its
// steps in the order they run, so nothing is fixed here.
func (s *surface) Admit(string, map[string]any) toolloop.Admitted { return s.Execute }

// DigestOf is no identity: the turn keeps no call log a later segment is
// seeded from, so a call's record has none to carry.
func (s *surface) DigestOf(string, map[string]any) string { return "" }

// Execute carries out one call.
func (s *surface) Execute(ctx context.Context, call llm.ToolCall) (toolloop.ToolResult, error) {
	tool, offered := s.byName[call.Name]
	if !offered {
		return failed(mcp.RefusalNotFound, fmt.Sprintf("There is no tool named %q here. Use only the tools "+
			"you are offered.", call.Name)), nil
	}
	if !s.t.spend(tool) {
		return s.refuseBefore(ctx, tool, call.Arguments, "Not run", fmt.Errorf("%w: a turn "+
			"makes at most %d calls of %s; answer from what you have read",
			catalog.ErrInvalidArguments, tool.PerTurn, tool.Name)), nil
	}
	switch tool.Kind {
	case catalog.KindRead:
		if s.t.briefing() {
			return s.briefRead(ctx, tool, call.Arguments)
		}
		return s.read(ctx, tool, call.Arguments)
	case catalog.KindWrite, catalog.KindPageAction:
		return s.propose(ctx, tool, call.Arguments)
	case catalog.KindNavigate:
		return s.navigate(ctx, tool, call.Arguments)
	case catalog.KindOutside:
		return s.openOutside(ctx, tool, call.Arguments)
	case catalog.KindPlan:
		return s.plan(ctx, tool, call.Arguments)
	case catalog.KindDocs:
		return s.docs(ctx, tool, call.Arguments)
	case catalog.KindBrief:
		return s.answerBrief(ctx, tool, call.Arguments)
	case catalog.KindBrowser:
		return s.browse(ctx, tool, call.Arguments)
	case catalog.KindRecall:
		return s.recall(ctx, tool, call.Arguments)
	}
	return failed(mcp.RefusalInternalError, "This tool cannot be used here."), nil
}

// refuseBefore records a call refused before anything was sent, and answers
// the model why.
func (s *surface) refuseBefore(ctx context.Context, tool catalog.Tool, args map[string]any, summary string,
	err error) toolloop.ToolResult {

	message := s.recordRefusal(ctx, tool, args, summary, err.Error())
	return failed(mcp.Classify(mcp.RefusalInvalid, err), "Refused before anything was sent: "+message)
}

// Refused records a call the tool loop answered without running it (a reply
// the model wrote in a form that could not be read, arguments that did not
// parse, a call after the one that stopped its round), so the person sees
// the step the model asked for and that it did not run, never a turn that
// asked for nothing. A call naming no tool this turn offers has no step to
// draw; the loop has already answered or re-asked it.
func (s *surface) Refused(ctx context.Context, call llm.ToolCall, reason string) {
	if tool, offered := s.byName[call.Name]; offered {
		s.recordRefusal(ctx, tool, call.Arguments, "Not run", reason)
	}
}

// recordRefusal records one step refused as written, before anything was
// sent, and returns the reason as the step shows it.
func (s *surface) recordRefusal(ctx context.Context, tool catalog.Tool, args map[string]any,
	summary, reason string) string {

	message := redact.Secrets(reason)
	step := s.t.stepStart(tool, args, s.cardOptions(ctx), nil, "")
	s.t.stepEnd(ctx, step, wire.StepRefused, summary, &wire.Refusal{Code: cards.CodeInvalidCall,
		Message: message}, 0, 0)
	return message
}

// read sends one read tool's request and shapes its answer.
func (s *surface) read(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	prepared, err := s.names.Prepare(ctx, tool, args)
	if err != nil {
		return s.refuseBefore(ctx, tool, args, "Not sent", err), nil
	}
	args = prepared
	req, err := tool.Request(args)
	if err != nil {
		return s.refuseBefore(ctx, tool, args, "Not sent", err), nil
	}
	if tool.Name == catalog.FetchWebPageToolName && !s.t.seen(catalog.Args(args).String("url")) {
		// SAID TO THE PERSON TOO: the step says why the page was not read.
		step := s.t.stepStart(tool, args, s.cardOptions(ctx), nil, "")
		s.t.stepEnd(ctx, step, wire.StepRefused, "Not sent", &wire.Refusal{
			Code: cards.CodeInvalidCall, Message: composedAddress, Said: composedAddress}, 0, 0)
		return failed(mcp.Classify(mcp.RefusalInvalid, errComposedAddress),
			"Refused before anything was sent: "+composedAddress), nil
	}
	key := readKey(tool, req)
	if earlier, done := s.answered(key); done {
		return toolloop.ToolResult{Output: alreadyRead + earlier}, nil
	}
	route, _ := tool.RouteOf(req)
	shown, _ := tool.StepRequest(req)
	step := s.t.stepStart(tool, args, s.cardOptions(ctx), shown, patternOf(route))
	if tool.Name == catalog.SearchWebToolName {
		req.Spend = s.t.searchSpend()
	}
	o := s.cardOptions(ctx)
	if o.Whole = s.t.box.taking(ctx); o.Whole != nil {
		req.ReadLimit = exec.PreviewMaxResponseBytes
	}
	resp, err := s.t.svc.dispatcher.Do(ctx, s.t.read, req)
	if err != nil {
		return s.unsent(ctx, step, tool, route, err)
	}
	if resp.Status == http.StatusUnauthorized {
		s.t.stepEnd(ctx, step, wire.StepFailed, "Signed out", nil, resp.Status, len(resp.Body))
		return toolloop.ToolResult{}, errGrantEnded
	}
	apps := tool.AppsFor(args)
	shaped, err := catalog.Shape(tool, args, resp, s.t.boundary, s.t.svc.now(), o)
	if err != nil {
		s.t.stepEnd(ctx, step, wire.StepFailed, "Could not be read", nil, resp.Status, len(resp.Body))
		s.t.svc.log.ErrorContext(ctx, "assistant_step_unreadable", "turn", s.t.id,
			"tool", tool.Name, "route", route, "error", redact.Secrets(err.Error()))
		return failed(mcp.Classify(mcp.RefusalInternalError, err),
			"The answer could not be read. Tell the person it failed."), nil
	}
	if shaped.Refusal != nil {
		state := wire.StepRefused
		if resp.Status >= http.StatusInternalServerError {
			state = wire.StepFailed
		}
		refusal := *shaped.Refusal
		s.t.stepEnd(ctx, step, state, refusalSummary(resp.Status), &refusal, resp.Status, len(resp.Body))
	} else {
		summary := answerSummary(shaped.Cards)
		if shaped.Empty {
			summary = noMatches
		}
		s.t.stepEnd(ctx, step, wire.StepDone, summary, nil, resp.Status, len(resp.Body))
		if tool.Fence {
			s.t.tainted(shaped.Source, shaped.Trust)
		}
		s.t.seeAnswer(tool, resp.Body)
		s.t.used(appNames(apps))
	}
	briefing := s.t.briefing()
	if !briefing {
		// A BRIEF'S READS DRAW NO CARD: the run chip shows each read, and
		// the brief card is the whole answer.
		for _, card := range shaped.Cards {
			s.t.emitCard(ctx, card, appNames(apps))
		}
	}
	if shaped.Refusal != nil {
		return failed(routeClass(resp.Status, shaped.Refusal.Code), shaped.Model), nil
	}
	if briefing {
		s.t.readForBrief(shaped.Model)
	}
	s.remember(key, shaped)
	return toolloop.ToolResult{Output: shaped.Model}, nil
}

// alreadyRead leads the answer to a read the segment has made already.
const alreadyRead = "You already made this exact read in this turn, and its card is " +
	"shown to the person above, so it was not sent or drawn again. What it answered: "

// readKey is a read's identity within a segment: its tool and the request it
// sends, which the tool built from the resolved arguments, so two spellings
// of one call (a seat's name and its handle) are one read.
func readKey(tool catalog.Tool, req exec.Request) string {
	return tool.Name + " " + req.Method + " " + req.Path + "?" + req.Query.Encode()
}

// answered is what an earlier read with key answered, and whether there was
// one: not one that names a file of a box that is gone.
func (s *surface) answered(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	earlier, ok := s.reads[key]
	return earlier.model, ok && (earlier.box == 0 || earlier.box == s.t.box.run.Load())
}

// remember keeps a read's answer for the rest of the segment. Only an
// answer: a refusal or a failure may be asked again.
func (s *surface) remember(key string, answer catalog.Result) {
	of := earlierRead{model: answer.Model}
	if answer.Whole != "" {
		of.box = s.t.box.run.Load()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads[key] = of
}

// cardOptions are what a read's card and a step's label are told beyond the
// answer: each seat's name, from the seat directory the turn reads through its
// own grant, read only when a card has a seat to name; each chat room as the
// turn says it, read only when a call names one by its id; and the company's
// clock, which every instant the model reads is said on.
func (s *surface) cardOptions(ctx context.Context) cards.Options {
	o := cards.Options{SeatName: func(handle string) (string, bool) {
		return s.names.SeatName(ctx, handle)
	}, Room: func(ref string) (cards.Room, bool) {
		return s.names.Room(ctx, ref)
	}}
	if c, _ := s.t.svc.company(); c != nil {
		o.Zone = c.Location()
	}
	return o
}

// docs answers a [catalog.KindDocs] call: nothing is sent, and the step says
// what was looked up.
func (s *surface) docs(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	if err := tool.Check(args); err != nil {
		return s.refuseBefore(ctx, tool, args, "Not looked up", err), nil
	}
	answer, err := tool.Docs(args)
	if err != nil {
		return s.refuseBefore(ctx, tool, args, "Not found", err), nil
	}
	step := s.t.stepStart(tool, args, s.cardOptions(ctx), nil, "")
	s.t.stepEnd(ctx, step, wire.StepDone, "Looked up", nil, 0, len(answer))
	return toolloop.ToolResult{Output: provenance.Neutralise(s.t.boundary, answer)}, nil
}

// unsent ends a step whose request could not be sent at all: the turn's own
// cancellation, or a dispatcher that could not build it.
func (s *surface) unsent(ctx context.Context, step stepClock, tool catalog.Tool, route string,
	err error) (toolloop.ToolResult, error) {

	if ctx.Err() != nil {
		s.t.stepEnd(ctx, step, wire.StepStopped, "Stopped", nil, 0, 0)
		return toolloop.ToolResult{}, context.Cause(ctx)
	}
	s.t.stepEnd(ctx, step, wire.StepFailed, "Could not be sent", nil, 0, 0)
	s.t.svc.log.ErrorContext(ctx, "assistant_step_not_sent", "turn", s.t.id,
		"tool", tool.Name, "route", route, "error", redact.Secrets(err.Error()))
	return failed(mcp.Classify(mcp.RefusalInternalError, err), "The request could not be "+
		"sent. Tell the person it failed; do not retry it."), nil
}

// propose turns a write or a page action into a proposal the person approves,
// and suspends the loop on it.
func (s *surface) propose(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	return s.proposeFor(ctx, tool, args, nil)
}

// proposeFor is [surface.propose], for a plan's change step where hooks is
// set: the proposal it prepares is recorded as the step's, and a preview that
// finds nothing to change records the step as already so.
func (s *surface) proposeFor(ctx context.Context, tool catalog.Tool, args map[string]any,
	hooks *planStepHooks) (toolloop.ToolResult, error) {

	scope := wire.ScopeServer
	pageRevision := ""
	immediate, reads := false, false
	if tool.Kind == catalog.KindPageAction {
		scope = wire.ScopePage
		action, err := catalog.PageActionFor(tool, args, s.t.page)
		if err == nil {
			pageRevision = s.t.page.RevisionFor(action.ID)
		}
		if err == nil && action.ID == catalog.DraftSet {
			err = s.t.draftChange(ctx, args)
		}
		if err != nil {
			return s.refuseBefore(ctx, tool, args, "Not proposed", err), nil
		}
		immediate = action.Confirm == wire.ConfirmNone
		reads = action.Confirm == wire.ConfirmRead
	}
	prepared, err := s.names.Prepare(ctx, tool, args)
	if err != nil {
		return s.refuseBefore(ctx, tool, args, "Not proposed", err), nil
	}
	args = prepared
	step := s.t.stepStart(tool, args, s.cardOptions(ctx), nil, "")
	// A PREVIEW'S READ is decoded and diffed, never handed to the model, so
	// it reads to the preview's bound rather than a step's.
	read := func(ctx context.Context, r exec.Request) (exec.Response, error) {
		r.ReadLimit = exec.PreviewMaxResponseBytes
		return s.t.svc.dispatcher.Do(ctx, s.t.read, r)
	}
	if tool.Name == catalog.DoSetupStepTool {
		// THE PLAN AS ITS CARD DRAWS IT: where the person took it.
		t, terr := s.t.svc.transcripts.Transcript(ctx, s.t.person.ID, s.t.conversation)
		if terr != nil {
			s.t.stepEnd(ctx, step, wire.StepFailed, "Not proposed", nil, 0, 0)
			return toolloop.ToolResult{}, terr
		}
		// A CALL THAT NAMES NONE is the preview's to refuse.
		kind, _ := catalog.PlanCall(args)
		ctx = plan.WithState(ctx, plan.Latest(t, kind))
	}
	preview, err := tool.Preview(ctx, read, s.t.svc.now(), args)
	if errors.Is(err, proposal.ErrNoChange) {
		return s.alreadySo(ctx, step, hooks, err)
	}
	if err == nil && !s.t.onSubject(scope, preview) {
		err = fmt.Errorf("%w: this turn read a web page, so it prepares changes only to "+
			"what the person asked about (%s), never to %s; ask the person to name it",
			catalog.ErrInvalidArguments, s.t.subjectWords(), orNothing(preview.Target))
	}
	if err == nil && tool.Kind == catalog.KindPageAction && s.t.page != nil &&
		catalog.Args(args).String("action") == catalog.DraftSet {
		preview.Changes = draftRows(preview.Changes, s.t.page.Draft)
	}
	var drafted assistantdomain.NewProposal
	if err == nil {
		drafted, err = s.t.draft(tool, scope, preview, pageRevision)
	}
	// NEVER THE SAME CHANGE TWICE: a plan step's change is the plan's own to
	// prepare again (its Do it again), so only a change outside one is held
	// to this conversation's earlier proposals.
	if err == nil && scope == wire.ScopeServer && hooks == nil {
		if err = s.twinOf(ctx, drafted, preview.Creates); errors.Is(err, proposal.ErrNoChange) {
			return s.alreadySo(ctx, step, nil, err)
		}
	}
	if err == nil {
		err = s.t.svc.records.CreateProposal(ctx,
			s.t.write().Step("proposal", strconv.Itoa(step.Index)), drafted)
	}
	if err == nil && hooks != nil {
		err = hooks.prepared(ctx, drafted.Proposal)
	}
	if err == nil && (immediate || reads) {
		return s.applyAtOnce(ctx, step, drafted, reads)
	}
	if err == nil {
		s.t.stepEnd(ctx, step, wire.StepWaiting, "Waiting for approval", nil, 0, 0)
		s.t.emitCard(ctx, drafted.Card, appNames(tool.Apps))
		return toolloop.ToolResult{Output: "Proposed; the person decides whether to " +
			"approve it. Nothing has changed yet.", Suspend: true}, nil
	}
	return s.unprepared(ctx, step, tool, err)
}

// twinOf refuses drafted where this conversation holds a proposal of the
// same change (the same tool, target and request): one still waiting on the
// person, or whose outcome is not known, is named, and where drafted creates
// a record ([proposal.Preview.Creates]), one applied within its lifetime is
// already so. Each is read as it stands now ([proposal.StateNow]), so a card
// that expired unanswered holds nothing back; an action or a call applied
// before may rightly be taken again, and is a new card. nil where there is
// none.
func (s *surface) twinOf(ctx context.Context, drafted assistantdomain.NewProposal, creates bool) error {
	t, err := s.t.svc.transcripts.Transcript(ctx, s.t.person.ID, s.t.conversation)
	if err != nil {
		return err
	}
	fleet, onLog := s.t.svc.clock.Pinned(), s.t.svc.logReading(ctx)
	for _, p := range slices.Backward(t.Proposals) {
		if p.Scope != wire.ScopeServer || p.Tool != drafted.Tool || p.Path != drafted.Path ||
			p.RequestDigest != drafted.RequestDigest || p.ID == drafted.Proposal {
			continue
		}
		title := "the same change"
		if c := p.Card.Proposal; c != nil && c.Title != "" {
			title = "“" + oneLine(c.Title) + "”"
		}
		switch proposal.StateNow(p, fleet, onLog) {
		case wire.ProposalProposed, wire.ProposalApproved, wire.ProposalExecuting, wire.ProposalApplying,
			wire.ProposalUnknown:
			return fmt.Errorf("%w: the same change is already proposed in this conversation as %s, "+
				"and it waits on the person's decision on its card; point them to it rather than "+
				"proposing it again", catalog.ErrInvalidArguments, title)
		case wire.ProposalApplied:
			if creates && proposal.Within(p, fleet) {
				return fmt.Errorf("%w: the person approved %s earlier in this conversation, and "+
					"it was applied", proposal.ErrNoChange, title)
			}
		}
	}
	return nil
}

// unprepared ends a write's step whose change could not be prepared: NO CARD,
// because nothing was proposed, and the reason on the step and in the model's
// result, so the model can read why and prepare a change that can apply. A
// card drawn for it would read as a proposal the engine rejected, when the
// change never reached the person at all.
//
// The route's own refusal of the preview's read ([catalog.PreviewRefusal]: a
// 403, a 404 under a PATCH or a DELETE) is the step's refusal in the route's
// words; a call refused as written is the step's refusal as
// `invalid_input`; a read that could not be had (a body over a step's read,
// no JSON) is a failed step naming why. Only a failure of the engine's own
// (the proposal's record) is logged and told to the person as a failure.
func (s *surface) unprepared(ctx context.Context, step stepClock, tool catalog.Tool,
	err error) (toolloop.ToolResult, error) {

	var refused *catalog.PreviewRefusal
	switch {
	case ctx.Err() != nil:
		s.t.stepEnd(ctx, step, wire.StepStopped, "Stopped", nil, 0, 0)
		return toolloop.ToolResult{}, context.Cause(ctx)
	case errors.As(err, &refused):
		refusal := refused.Refusal
		refusal.Message = redact.Secrets(refusal.Message)
		refusal.Hint = redact.Secrets(refusal.Hint)
		refusal.Detail = redact.Secrets(refusal.Detail)
		s.t.stepEnd(ctx, step, wire.StepRefused, "Not proposed", &refusal, refused.Status, 0)
		return failed(routeClass(refused.Status, refusal.Code),
			"The change could not be prepared, so nothing was proposed: "+
				refusalSentence(refusal)), nil
	case errors.Is(err, proposal.ErrInvalid), errors.Is(err, proposal.ErrTooLarge),
		errors.Is(err, catalog.ErrInvalidArguments):
		message := redact.Secrets(err.Error())
		s.t.stepEnd(ctx, step, wire.StepRefused, "Not proposed", &wire.Refusal{
			Code: cards.CodeInvalidCall, Message: message}, 0, 0)
		return failed(mcp.Classify(mcp.RefusalInvalid, err),
			"The change could not be prepared: "+message), nil
	case errors.Is(err, catalog.ErrPreviewRead):
		message := redact.Secrets(err.Error())
		s.t.stepEnd(ctx, step, wire.StepFailed, "Could not be prepared", &wire.Refusal{
			Code: cards.CodePreviewUnreadable, Message: message}, 0, 0)
		return failed(mcp.Classify(mcp.RefusalUnavailable, err),
			"The change could not be prepared, so nothing was proposed: "+message), nil
	}
	s.t.stepEnd(ctx, step, wire.StepFailed, "Could not be prepared", nil, 0, 0)
	s.t.svc.log.ErrorContext(ctx, "assistant_proposal_failed", "turn", s.t.id,
		"tool", tool.Name, "error", redact.Secrets(err.Error()))
	return failed(mcp.Classify(mcp.RefusalInternalError, err),
		"The change could not be prepared. Tell the person it failed."), nil
}

// refusalSentence is a route's refusal as the model reads it: its words, its
// code and the hint that says what to do instead.
func refusalSentence(r wire.Refusal) string {
	out := r.ForModel() + " (" + r.Code + ")."
	if r.Hint != "" {
		out += " " + r.Hint
	}
	return out
}

// applyAtOnce hands a `confirm: none` page action (a pure view change, D11)
// straight to the page: the turn approves the proposal it just recorded, sends
// the action frame, and carries on without parking. The page claims and
// applies it and shows its Undo receipt; its report settles the proposal and
// resumes nothing (approval's immediate). No proposal card is shown: the
// receipt is the page's.
//
// A `confirm: read` action ([catalog.ReadScreen]) is sent the same way and
// PARKS: the page's report carries the screen as it is now, which the
// resumed turn reads.
func (s *surface) applyAtOnce(ctx context.Context, step stepClock,
	drafted assistantdomain.NewProposal, reads bool) (toolloop.ToolResult, error) {

	if err := s.t.svc.records.ApproveProposal(ctx,
		s.t.write().Step("proposal", strconv.Itoa(step.Index), "approve"),
		drafted.Proposal); err != nil {
		s.t.stepEnd(ctx, step, wire.StepFailed, "Could not be applied", nil, 0, 0)
		s.t.svc.log.ErrorContext(ctx, "assistant_page_action_unapproved", "turn", s.t.id,
			"proposal", drafted.Proposal, "error", redact.Secrets(err.Error()))
		return failed(mcp.Classify(mcp.RefusalInternalError, err), "The change to the "+
			"screen could not be applied. Tell the person it failed."), nil
	}
	confirm := wire.ConfirmNone
	if reads {
		confirm = wire.ConfirmRead
	}
	action := proposal.PageAction(drafted.Proposal, drafted.Path, drafted.SourceRevision,
		drafted.Body, confirm)
	waiting, asked := "Reading your screen", "Asked the person's screen for what it shows now."
	if drafted.Scope == wire.ScopeBrowser {
		action = proposal.BrowserAction(drafted.Proposal, drafted.Path, drafted.SourceRevision,
			drafted.Body)
		waiting, asked = "Waiting for your browser", "Asked the person's browser; the turn "+
			"waits for its answer."
	}
	if reads {
		s.t.mu.Lock()
		s.t.afterPark = append(s.t.afterPark, wire.Frame{Kind: wire.EventAction, Action: &action})
		s.t.mu.Unlock()
		s.t.stepEnd(ctx, step, wire.StepWaiting, waiting, nil, 0, 0)
		return toolloop.ToolResult{Output: asked, Suspend: true}, nil
	}
	s.t.emit(wire.Frame{Kind: wire.EventAction, Action: &action})
	s.t.stepEnd(ctx, step, wire.StepDone, "Applied on your screen", nil, 0, 0)
	return toolloop.ToolResult{Output: "Applied on the person's screen at once; they can " +
		"undo it there. Nothing was saved."}, nil
}

// draft is the proposal a write's preview becomes: bound by [proposal.New]
// to its digest and revision, with the page's own revision for a page action,
// and the outside source the turn read before proposing.
func (t *turn) draft(tool catalog.Tool, scope wire.ProposalScope, preview proposal.Preview,
	pageRevision string) (assistantdomain.NewProposal, error) {

	// A WRITE ON THE ROUTE ITS CALL NAMES is decided by that route's verb,
	// which its preview names; every other write executes as its tool's own.
	act := tool.Act
	if tool.Routed {
		act = preview.Act
	}
	return proposal.New(proposal.Draft{Owner: t.person.ID, Conversation: t.conversation,
		Turn: t.id, Tool: tool.Name, Act: act, Scope: scope, Preview: preview,
		ChangesVisibility: tool.ChangesVisibility, PageRevision: pageRevision,
		Taint: t.taint(), Clock: t.svc.clock})
}

// navigate builds an open in app link, asking whether the person may open it
// by sending the record's own read through the grant (an answer is permitted,
// and a refusal and an absence are both "not permitted", never told apart), or
// by their grants for a screen that names no record.
func (s *surface) navigate(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	prepared, err := s.names.Prepare(ctx, tool, args)
	if err != nil {
		return s.refuseBefore(ctx, tool, args, "Not opened", err), nil
	}
	args = prepared
	link, probe, err := catalog.Open(args)
	if err != nil {
		return s.refuseBefore(ctx, tool, args, "Not opened", err), nil
	}
	var request *wire.StepRequest
	pattern := ""
	if probe != nil {
		request, pattern = &wire.StepRequest{Method: probe.Method, Route: link.Screen}, link.Screen
		if shown, ok := tool.StepRequest(*probe); ok {
			route, _ := tool.RouteOf(*probe)
			request, pattern = shown, patternOf(route)
		}
	}
	step := s.t.stepStart(tool, args, s.cardOptions(ctx), request, pattern)
	permitted, status, size := cards.MayOpen(link.Screen, s.t.person), 0, 0
	// THE MODEL READS THE TABLE'S OWN WORDS for the link; the card may be
	// named by the record, which is somebody's words and stays off the model.
	said, integration := link.Label, ""
	if probe != nil {
		resp, err := s.t.svc.dispatcher.Do(ctx, s.t.read, *probe)
		switch {
		case err != nil && ctx.Err() != nil:
			s.t.stepEnd(ctx, step, wire.StepStopped, "Stopped", nil, 0, 0)
			return toolloop.ToolResult{}, context.Cause(ctx)
		case err != nil:
			permitted = false
		case resp.Status == http.StatusUnauthorized:
			s.t.stepEnd(ctx, step, wire.StepFailed, "Signed out", nil, resp.Status, 0)
			return toolloop.ToolResult{}, errGrantEnded
		default:
			// THE SCREEN'S APP AND THE RECORD'S OWN READ, both: an admin's page
			// naming a seat anybody may read is still an admin's page.
			permitted = permitted && cards.Permitted(resp.Status)
			status, size = resp.Status, len(resp.Body)
			if label, of := catalog.Opened(link.Screen, catalog.LinkParams(args), resp.Body); permitted && label != "" {
				link.Label, integration = label, of
			}
		}
	}
	summary := "Ready to open"
	if !permitted {
		summary = "Not permitted"
	}
	card := cards.OpenInApp(link, permitted)
	names, setup := cards.Names(link.Screen, catalog.LinkParams(args))
	if permitted && s.t.openedAsked(append(names, link.Label, integration), setup) {
		card.OpenInApp.Asked = true
	}
	if next := s.t.planCarries(link.Href); permitted && !card.OpenInApp.Asked && next != "" {
		return s.onThePlan(ctx, step, next, status, size), nil
	}
	s.t.stepEnd(ctx, step, wire.StepDone, summary, nil, status, size)
	s.t.emitCard(ctx, card, nil)
	if !permitted {
		return toolloop.ToolResult{Output: "The person may not open that, or it does not " +
			"exist. Say you cannot open it for them."}, nil
	}
	if card.OpenInApp.Asked {
		return toolloop.ToolResult{Output: "The person asked for " + said + ", so their " +
			"dashboard opens it now; say it is open. It does not answer their question: " +
			"still state in your reply the facts they asked for."}, nil
	}
	// A LINK IS NOT AN ANSWER: the model is told so where it reads that the
	// link was shown, since "I've added a link above" was once a whole reply
	// to a question the turn had read the facts for.
	return toolloop.ToolResult{Output: "A link to " + said + " is shown to the " +
		"person under this reply. It does not answer their question: still state in your " +
		"reply the facts they asked for."}, nil
}

// openOutside answers an open_outside call: a vendor page built from the
// closed set and the company's values, read as the person, or the vendor's
// home where they may not read them. The model reads its words and host only.
func (s *surface) openOutside(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	vendor, place, which, err := catalog.OutsideCall(s.t.svc.vendors(), args)
	if err != nil {
		return s.refuseBefore(ctx, tool, args, "Not opened", err), nil
	}
	// THE VENDOR'S DEFAULTS BUILD ONLY ITS HOME ([catalog.BuildOutside]).
	values, why := outside.Values{}, ""
	var request *wire.StepRequest
	pattern := ""
	var probe *exec.Request
	if catalog.TakesValues(vendor, place) {
		req, reqErr := tool.Request(args)
		if reqErr != nil {
			return s.refuseBefore(ctx, tool, args, "Not opened", reqErr), nil
		}
		probe = &req
		route, _ := tool.RouteOf(req)
		request, _ = tool.StepRequest(req)
		pattern = patternOf(route)
	}
	step := s.t.stepStart(tool, args, s.cardOptions(ctx), request, pattern)
	status, size := 0, 0
	if probe != nil {
		resp, readErr := s.t.svc.dispatcher.Do(ctx, s.t.read, *probe)
		switch {
		case readErr != nil && ctx.Err() != nil:
			s.t.stepEnd(ctx, step, wire.StepStopped, "Stopped", nil, 0, 0)
			return toolloop.ToolResult{}, context.Cause(ctx)
		case readErr == nil && resp.Status == http.StatusUnauthorized:
			s.t.stepEnd(ctx, step, wire.StepFailed, "Signed out", nil, resp.Status, 0)
			return toolloop.ToolResult{}, errGrantEnded
		case readErr == nil && cards.Permitted(resp.Status):
			status, size = resp.Status, len(resp.Body)
			if got, decodeErr := catalog.PlacesValues(resp.Body); decodeErr == nil {
				values = got
			}
		case readErr == nil && resp.Status == http.StatusForbidden:
			why = "the person may not read this integration's settings"
		default:
			why = "this integration's settings could not be read just now"
		}
	}
	var missed string
	values, which, missed = s.atlasPick(ctx, vendor, place, values, which)
	if why == "" {
		why = missed
	}
	link, fallback, err := catalog.BuildOutside(vendor, place, values, which)
	if err != nil {
		s.t.stepEnd(ctx, step, wire.StepRefused, "Not opened", &wire.Refusal{Code: cards.CodeInvalidCall,
			Message: redact.Secrets(err.Error())}, status, size)
		return failed(mcp.Classify(mcp.RefusalInvalid, err), "Refused: "+err.Error()), nil
	}
	if why == "" {
		why = fallback
	}
	if next := s.t.planCarries(link.URL); next != "" {
		return s.onThePlan(ctx, step, next, status, size), nil
	}
	s.t.stepEnd(ctx, step, wire.StepDone, "Ready to open", nil, status, size)
	s.t.emitCard(ctx, catalog.OutsideCard(link), nil)
	said := "A card opening " + catalog.OutsideSaid(link) + " in a new tab is shown to the person under this reply"
	if catalog.FellBack(place, link) {
		said += ", in place of the page you asked for, because " + why +
			"; say in one sentence that this page has no link, and name it as the vendor does"
	}
	return toolloop.ToolResult{Output: said + ". Never write its address or the way to it (menus, " +
		"tabs, clicks). Say in your reply what to do on that page."}, nil
}

// atlasPick is values with the atlas's entry for which added where t's root
// takes a value the atlas holds, as its entry spells it. A pick neither holds
// is kept and refused where the company holds others, and dropped, with why,
// where it holds none, so the vendor's home opens.
func (s *surface) atlasPick(ctx context.Context, vendor outside.Vendor, t outside.Target,
	values outside.Values, which string) (outside.Values, string, string) {

	param := catalog.AtlasParam(vendor, t)
	if param == "" || slices.ContainsFunc(values[param], func(v string) bool { return strings.EqualFold(v, which) }) {
		return values, which, ""
	}
	held := ""
	for _, key := range s.names.AtlasKeys(ctx, which, atlas.Kind(vendor.Params[param].AtlasKind)) {
		if v, ok := vendor.AtlasValue(param, values, key); ok && which != "" && strings.EqualFold(v, which) {
			held = v
		}
	}
	switch {
	case held != "":
		values[param], which = append(values[param], held), held
	case len(values[param]) == 0:
		return values, "", "the atlas holds no entry for that " + param
	}
	return values, which, ""
}

// startPlan answers a start_setup_plan call: the integration's setup and its
// vendor pages read as the person, built into a plan card the engine draws.
// The model reads each step's id, title, where and state, nothing to copy.
func (s *surface) startPlan(ctx context.Context, tool catalog.Tool, args map[string]any) (toolloop.ToolResult, error) {
	req, err := tool.Request(args)
	if err != nil {
		return s.refuseBefore(ctx, tool, args, "Not started", err), nil
	}
	kind, _ := catalog.PlanCall(args)
	route, _ := tool.RouteOf(req)
	request, _ := tool.StepRequest(req)
	step := s.t.stepStart(tool, args, s.cardOptions(ctx), request, patternOf(route))
	resp, err := s.t.svc.dispatcher.Do(ctx, s.t.read, req)
	switch {
	case err != nil:
		return s.unsent(ctx, step, tool, route, err)
	case resp.Status == http.StatusUnauthorized:
		s.t.stepEnd(ctx, step, wire.StepFailed, "Signed out", nil, resp.Status, 0)
		return toolloop.ToolResult{}, errGrantEnded
	case !cards.Permitted(resp.Status):
		refusal := exec.RefusalOf(resp)
		s.t.stepEnd(ctx, step, wire.StepRefused, "Not started", &refusal, resp.Status, 0)
		return failed(routeClass(resp.Status, refusal.Code), "Refused, so no plan is shown: "+
			setupUnread(kind, resp)+". Say so."), nil
	}
	var setup plan.Setup
	if err = json.Unmarshal(resp.Body, &setup); err != nil {
		s.t.stepEnd(ctx, step, wire.StepFailed, "Not started", nil, resp.Status, len(resp.Body))
		return failed(mcp.Classify(mcp.RefusalInvalid, err), "Refused: the setup answered "+
			"nothing a plan reads."), nil
	}
	in := catalog.PlanInput(setup)
	in.ID = uuid.New()
	in.Vendors = s.t.svc.vendors()
	if places := catalog.PlacesRead(in.Vendors, kind); places != nil {
		got, placesErr := s.t.svc.dispatcher.Do(ctx, s.t.read, *places)
		if placesErr == nil && cards.Permitted(got.Status) {
			in.Values, _ = catalog.PlacesValues(got.Body)
		}
	}
	a := catalog.Args(args)
	if agent := a.String("agent"); agent != "" {
		seat, bindErr := s.t.svc.bindSeat(ctx, s.t.read, setup, agent, a.String("access"))
		if bindErr != nil {
			return s.notPlanned(ctx, step, "Not started", bindErr)
		}
		in.Seat, in.SeatRead = &seat, s.t.svc.readSeat(ctx, s.t.read, setup, seat)
	}
	t, err := s.t.svc.transcripts.Transcript(ctx, s.t.person.ID, s.t.conversation)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	in.Proposals = proposalStates(t)
	// A SEAT GOAL NAMED ON THE ACTIVE PLAN OF THE SAME INTEGRATION REVISES IT:
	// the person sees why it grew ("Updated after:"), and the steps it adds
	// after their choice wait for their press (ADR-0186).
	prev, revising := s.revisedSetup(ctx, t, kind, in.Seat)
	var changed []string
	reason := ""
	if revising {
		in.ID, in.State, in.Revision = prev.PlanID, t.Plans[prev.PlanID], prev.Revision+1
		reason = "your goal for " + in.Seat.Name + " on " + setup.Name()
		in.Revised = &wire.PlanRevision{Reason: reason}
	}
	built := plan.Build(in)
	// THE MODEL NAMED THE GOAL: a turn that read outside text labels the plan,
	// as a goal plan it composed would be (ADR-0184), and keeps an earlier label.
	if in.Seat != nil {
		built.Taint = s.t.taint()
	}
	if revising && built.Taint == "" {
		built.Taint = prev.Taint
	}
	if revising {
		built.Revised = plan.Revised(prev, built, reason)
		in.Revised = built.Revised
		changed = plan.ChangedSince(prev, built)
		// A STEP THE REVISION REPLACED takes its waiting proposal with it,
		// before the revision is drawn: no card applies the old goal's change.
		if err = s.withdrawReplaced(ctx, t, plan.DroppedProposals(built.Revised, in.State)); err != nil {
			return s.notWithdrawn(ctx, step, "Not updated", err)
		}
	}
	ran := ""
	if revising {
		if a.Bool("run") {
			ran = "\nA revision keeps the way the person chose to work the plan."
		}
		built = s.drawPlan(ctx, step, "Plan updated", withStored(built, in.State), true, changed)
	} else {
		// A NEW PLAN THE PERSON ASKED ASK CREWLET TO DO starts before its card
		// is drawn, so the card the person first sees runs it.
		state, said, runErr := s.runAsked(ctx, args, built)
		if runErr != nil {
			return s.notPlanned(ctx, step, "Not started", runErr)
		}
		built = withStored(built, state)
		if said != "" {
			ran = "\n" + said
		}
		s.t.stepEnd(ctx, step, wire.StepDone, "Plan ready", nil, resp.Status, len(resp.Body))
		s.t.emitCard(ctx, wire.Card{Type: wire.CardPlan, Plan: &built}, nil)
		s.t.onPlan(&built)
	}
	return toolloop.ToolResult{Output: "A plan card is shown to the person. " + plan.Said(built, s.t.boundary) +
		"\n" + plan.Next(built, s.t.asked(built)) + ran + "\nSay in a sentence or two where the " +
		"setup stands and its next step by its title; never list, add or change its steps. Propose " +
		"a form step's setting with do_setup_step and a seat step's change with do_plan_step, each " +
		"once it is the plan's current step."}, nil
}

// revisedSetup is the conversation's active plan where it is a setup plan of
// kind, running, that seat would change: the plan a seat goal named on it
// revises; false where it starts a new plan.
func (s *surface) revisedSetup(ctx context.Context, t assistantdomain.Transcript, kind string,
	seat *wire.PlanSeat) (wire.PlanCard, bool) {

	if seat == nil {
		return wire.PlanCard{}, false
	}
	prev := plan.LatestCard(t, plan.Active(t))
	switch {
	case prev.Source != wire.PlanFromSetup || prev.Kind != kind || t.Plans[prev.PlanID].Stopped:
		return wire.PlanCard{}, false
	case prev.Seat != nil && *prev.Seat == *seat:
		return wire.PlanCard{}, false
	}
	evaluated, err := s.t.svc.evaluate(ctx, s.t.read, t, prev, t.Plans[prev.PlanID])
	if err != nil {
		return wire.PlanCard{}, false
	}
	return evaluated, true
}

// failed is a call that failed, as the model reads it, carrying its class in
// cause (an [mcp.Refusal], or one beneath the error that decided it through
// [mcp.Classify]). The model reads only the sentence; the class is for a
// caller that dispatches through this surface with no model behind it, the
// same contract every first-party tool keeps ([toolloop.ToolResult.Cause]).
func failed(cause error, output string) toolloop.ToolResult {
	return toolloop.ToolResult{Output: output, Failed: true, Cause: cause}
}

// routeClass is a route's refusal as a refusal class: the route's own code
// where the API spells it as a class (the operator surface answers each class
// with the code of the same name), else the class its status means. A status
// that is no refusal (a read whose body was not the envelope) is the node's
// own failure.
func routeClass(status int, code string) mcp.Refusal {
	if class := mcp.Refusal(code); class.Valid() {
		return class
	}
	switch {
	case status == http.StatusNotFound:
		return mcp.RefusalNotFound
	case status == http.StatusForbidden:
		return mcp.RefusalForbidden
	case status == http.StatusConflict:
		return mcp.RefusalConflict
	case status == http.StatusServiceUnavailable:
		return mcp.RefusalUnavailable
	case status >= http.StatusBadRequest && status < http.StatusInternalServerError:
		return mcp.RefusalInvalid
	}
	return mcp.RefusalInternalError
}

// appNames is a tool's apps as a card is recorded with them.
func appNames(apps []iam.Grant) []string {
	out := make([]string, 0, len(apps))
	for _, app := range apps {
		out = append(out, string(app))
	}
	return out
}

// outsideTrust reports whether a read's answer was fenced at a trust that says
// somebody the company cannot vouch for wrote it: a proposal made after one
// names its source (D25). A comparison and never a decision: the answer's
// trust was decided where it was fenced.
func outsideTrust(trust provenance.Trust) bool {
	return trust == provenance.TrustExternal || trust == provenance.TrustPage
}

// refusalSummary is a refused step's outcome in a few words.
func refusalSummary(status int) string {
	switch status {
	case http.StatusForbidden:
		return "Not permitted"
	case http.StatusNotFound:
		return "Not found"
	case http.StatusTooManyRequests:
		return "Too many requests"
	}
	if status >= http.StatusInternalServerError {
		return "Unavailable"
	}
	return "Refused"
}

// answerSummary is a read step's outcome in a few words, from its cards.
func answerSummary(shown []wire.Card) string {
	for _, c := range shown {
		switch c.Type {
		case wire.CardTable:
			if c.Table.RowCount == 1 {
				return "1 row"
			}
			return fmt.Sprintf("%d rows", c.Table.RowCount)
		case wire.CardEntity:
			if n := len(c.Entity.Items); n > 0 {
				return fmt.Sprintf("%d items", n)
			}
			return "1 record"
		case wire.CardNotice:
			return "See the notice"
		case wire.CardOversize:
			return "Too large to show"
		}
	}
	return "Done"
}

// noMatches is the step's summary of a read whose answer held nothing, which
// draws no card (catalog.Shape): the run chip is where the person sees it.
const noMatches = "No matches"

// stepClock is when a step started, for its duration.
type stepClock struct {
	wire.StepEvent
	started time.Time
	// pattern is the route pattern the step's request matched, what the
	// audit record keeps in place of the path it was sent to.
	pattern string
}

// patternOf is a catalogue route's path pattern, without the method it opens
// with ("GET /worklet/{id}" is "/worklet/{id}").
func patternOf(route string) string {
	_, path, _ := strings.Cut(route, " ")
	return path
}
