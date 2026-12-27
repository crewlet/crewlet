package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/live"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/tracing"
)

// The reasons a turn's context ends, read back with context.Cause.
var (
	errStopped     = errors.New("assistant: the person stopped the turn")
	errTurnTimeout = errors.New("assistant: the turn ran past its time")
	errDraining    = errors.New("assistant: this node is shutting down")
	errGrantEnding = errors.New("assistant: the turn's grant is about to end")
)

// turn is one segment of one turn, running on this node.
type turn struct {
	svc          *Service
	person       iam.Principal
	by           iam.Actor
	conversation uuid.UUID
	id           uuid.UUID
	// key is the operation every record of this segment is published under,
	// or derived, for a segment no request's key names (one an approval
	// resumed), the operation derived from what it is about.
	key      string
	derived  *Derivation
	log      *live.Log
	read     exec.Grant
	page     *wire.PageContext
	acts     []string
	boundary provenance.Boundary
	started  time.Time

	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}

	mu sync.Mutex
	// seenAddresses are the addresses a page read may go to ([turn.see]).
	seenAddresses map[string]bool
	// meter is the running segment's budget meter, which a web search's
	// tokens are charged to.
	meter Meter
	// steps, cards and messages count what the turn has written across its
	// segments, so a resumed segment's ids continue its first one's.
	steps, cards, messages int
	// finished counts the steps that have ENDED, which is what a status
	// frame's steps_done says. Not the newest step's index: the harness
	// calls tools in parallel, so steps end out of order, and the index of
	// the one that ended last counted backwards (2, then 1) on screen.
	finished int
	// replies are this segment's answer messages, one per round that wrote
	// prose, in order; the last may be a round still being written.
	// narrated is how many of the loop's narrations they hold.
	replies  []*reply
	narrated int
	// anchor is the turn's newest assistant message, the one a card shown
	// now hangs on: uuid.Nil until the turn has one ([turn.emitCard]).
	// anchored is the outside source it was recorded under.
	anchor   uuid.UUID
	anchored provenance.Source
	// apps are the apps the turn has read through, across its segments
	// ([turn.used]).
	apps map[string]struct{}
	// freed says the person's running turn was given back ([turn.freeSlot]).
	freed bool
	// ended is the state the segment ended in, set once its end is told:
	// what a Stop that waited for it answers ([Service.stopRunner]).
	ended wire.TurnState
	audit []types.AssistantAuditStep
	shown bool
	// outside is the source of the last answer this turn read that somebody
	// the company cannot vouch for wrote (D25). pageRead is the page's source
	// once the turn has read a web or browser page, kept for the rest of the
	// turn and its resumed segments whatever it reads after: what holds its
	// proposals to the person's subject ([turn.onSubject]). A proposal names
	// the page, else outside ([turn.taint]). told is a plan's taint the turn
	// is told, its words shaped by such text in an earlier turn: a label only,
	// named on a proposal where the turn read none, and never the subject
	// rule, which holds only what the turn itself read.
	outside, pageRead, told provenance.Source
	// linked are the integrations this segment's cards link ([turn.linkedByLocked]).
	linked map[string]bool
	// drewPage and prepared are a vendor page drawn and a change prepared in
	// this segment, planned a plan drawn in the turn ([turn.cardsOfStepLocked]).
	drewPage, prepared, planned bool
	// calls counts this segment's calls of each tool a turn bounds (Tool.PerTurn).
	calls map[string]int
	// subjects are the records the person asked about: the page's selection and
	// resources, and the task keys their question names (ADR-0151).
	subjects []string
	// question is the person's own question for this turn, the only words
	// that may ask for a place to open by itself ([askedToOpen]); "" where a
	// card offered it ([suggested]); opened is whether a card already did.
	// plansOwn is a question the plan asked in the engine's words (a step's
	// run, [wire.TurnAsked]), recorded on the turn's row: question is then "",
	// and the turn moves no plan.
	question string
	opened   bool
	plansOwn bool
	model    string
	provider string
	// fleet is the LLM fleet's decision record of provider, where one
	// picked the model ([fleetDecided]).
	fleet types.FleetDecision
	// attachments are the images the question carried, which the turn
	// hands to its model.
	attachments []StoredFile
	// brief is a brief turn's own state ([wire.TurnBrief], brief.go).
	brief briefState
	// afterPark are frames told only once the park record has landed: a
	// screen read the page answers at once, whose report resumes only a
	// parked turn.
	afterPark []wire.Frame
	// browser is the plan step the turn works in the person's desktop
	// browser, nil for none or once it is over (ADR-0186); browserCalls the
	// calls it made of it across segments ([BrowserCallsPerTurn]).
	browser      *browserScope
	browserCalls int
	// activePlan is the conversation's active plan, nil for none: its
	// current step's links are never shown again ([turn.planCarries]).
	activePlan *wire.PlanCard
	// desktop is a question asked from the desktop app, whose browser works
	// a plan step from its button ([wire.TurnRequest.DesktopBrowser]).
	desktop bool
	// typed is a segment answering the person's own typed question: never a
	// plan step's question the engine words, a question a card offered, a
	// bound run or a brief, and never a resumed segment, which an approval
	// started (ADR-0186).
	typed bool
	// runs is the one plan this turn started at once ([turn.claimStart]).
	runs uuid.UUID
	// held are where the files the conversation's plan steps downloaded are
	// now ([wire.TurnRequest.HeldFiles]).
	held []wire.HeldFile
	// desktopOpen offers browser_open, and origin is the engine's own host,
	// which it never opens ([wire.TurnRequest.DesktopOpen]).
	desktopOpen bool
	origin      string
	// desktopUseTab offers browser_use_tab ([wire.TurnRequest.DesktopUseTab]),
	// and desktopTabs names the tabs the turn's browser calls work in
	// ([wire.TurnRequest.DesktopTabs]), which tabs holds.
	desktopUseTab, desktopTabs bool
	tabs                       runTabs
	// opening is the address browser_open asked to use, which the app's
	// allowed scope opens at ([openedScope]); declined is the person said no
	// to a site in this turn, its question closed unanswered, or the plan its
	// step ran on took no more browser, after which neither browser_open nor
	// browser_use_tab is offered again.
	opening  string
	declined bool
	// box is the turn's side of its runs' boxes, nil for a turn that needs none, and own
	// the calls that its harness made of its own tools there, by their ids, as the steps
	// that [turn.onProgress] draws of them (box.go). ownTools are those tools' names,
	// across the turn's segments.
	box      *turnBox
	own      map[string]*ownStep
	ownTools []string
	// moves is plan_move offered on the turn's first segment ([reachOf]);
	// the plan's wording names it only as far as the turn's reach, which
	// narrows once the turn reads outside text itself.
	moves bool
}

// asked is what this turn's question says about where the person works card
// from, and the move tool while it may move card ([plan.Asked]).
func (t *turn) asked(card wire.PlanCard) plan.Asked {
	at := askedOf(t.desktop, t.held, card)
	if t.moves {
		at = withMoves(at, t.reach(&card))
	}
	return at
}

// reach is how far this turn's question moves card's plan from the chat
// ([reachOf]), as the turn stands now.
func (t *turn) reach(card *wire.PlanCard) moveReach {
	return reachOf(t.typed, t.readOutside(), t.taint(), card)
}

// askedOf is [plan.Asked] for card, from the app and the held files a
// question reported: only card's own files count.
func askedOf(desktop bool, held []wire.HeldFile, card wire.PlanCard) plan.Asked {
	at := plan.Asked{Desktop: desktop, Held: map[string]wire.HeldFileWhere{}}
	for _, f := range held {
		if f.PlanID == card.PlanID {
			at.Held[f.Step] = f.Where
		}
	}
	return at
}

// write is the record caller for this segment, with no step yet.
func (t *turn) write() Write {
	return Write{Owner: t.person.ID, By: t.by, Key: t.key, Derived: t.derived}
}

// emit appends one frame to the turn's log. A frame the log refuses is a
// fault in the code that built it, logged, and never sent half-formed.
func (t *turn) emit(f wire.Frame) {
	if _, err := t.log.Append(f); err != nil && !errors.Is(err, live.ErrEnded) {
		t.svc.log.Error("assistant_frame_refused", "turn", t.id, "kind", string(f.Kind),
			"error", err)
	}
}

// firstOutput records how long the person waited for the first thing the
// drawer shows: a step or a word.
func (t *turn) firstOutput() {
	t.mu.Lock()
	shown := t.shown
	t.shown = true
	t.mu.Unlock()
	if !shown {
		t.svc.metrics.Observe(metrics.AssistantFirstOutputLatency, t.svc.now().Sub(t.started), nil)
	}
}

// taskKey is a task's key as a person writes it in a question (ENG-41).
var taskKey = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[0-9]+\b`)
})

// subjectsOf are the records a question and its page name.
func subjectsOf(question string, page *wire.PageContext) []string {
	out := taskKey().FindAllString(question, -1)
	if page != nil {
		if page.Selection != nil {
			out = append(out, page.Selection.ID)
		}
		for _, r := range page.Resources {
			out = append(out, r.ID)
		}
	}
	return out
}

// onSubject reports whether a proposal stays on what the person asked about,
// as a turn that has read a web page must for the rest of the turn: a change to
// the page itself, or one whose target is a record they named.
func (t *turn) onSubject(scope wire.ProposalScope, p proposal.Preview) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pageRead == "" || scope == wire.ScopePage || scope == wire.ScopeBrowser {
		return true
	}
	return p.Target != "" && slices.ContainsFunc(t.subjects, func(s string) bool {
		return strings.EqualFold(s, p.Target)
	})
}

// subjectWords are the turn's subjects as a refusal names them.
func (t *turn) subjectWords() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.subjects) == 0 {
		return "no record"
	}
	return strings.Join(t.subjects, ", ")
}

// orNothing is s, or words for none.
func orNothing(s string) string {
	if s == "" {
		return "a new record"
	}
	return s
}

// spend counts one call of tool, and reports whether the turn may still make it.
func (t *turn) spend(tool catalog.Tool) bool {
	if tool.PerTurn == 0 {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.calls == nil {
		t.calls = map[string]int{}
	}
	if t.calls[tool.Name] >= tool.PerTurn {
		return false
	}
	t.calls[tool.Name]++
	return true
}

// tainted notes an answer from surface src that, at its trust, somebody
// outside the company wrote.
func (t *turn) tainted(src provenance.Source, trust provenance.Trust) {
	if !outsideTrust(trust) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.readLocked(src)
}

// readLocked notes src as the newest outside source the turn read, and as the
// page it read when src is a page's ([turn.pageRead]).
func (t *turn) readLocked(src provenance.Source) {
	t.outside = src
	if src == provenance.SourceWebPage || src == provenance.SourceBrowserPage {
		t.pageRead = src
	}
}

// readAnswer notes an answer the turn's model is handed outside a step, a
// resumed segment's decision ([resultOf]): from src, at the trust it is fenced
// at, tainting the turn exactly as a step's read does.
func (t *turn) readAnswer(src provenance.Source, trust provenance.Trust) {
	t.tainted(src, trust)
}

// taintedBy carries the taint the turn's earlier segment parked with
// ([parked.Outside], [parked.PageRead]) onto this one: the loop it continues
// still holds the answers that tainted it, so a proposal it makes is named and
// held to the subject as the earlier segment's would have been.
func (t *turn) taintedBy(outside, page provenance.Source) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if page != "" {
		t.pageRead = page
	}
	if outside != "" {
		t.readLocked(outside)
	}
}

// taint is the outside source a proposal made now names: what the turn read
// ([turn.readOutside]), else a plan's taint it was told; "" for none.
func (t *turn) taint() provenance.Source {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.taintLocked()
}

// taintLocked is [turn.taint] under t.mu.
func (t *turn) taintLocked() provenance.Source {
	return cmp.Or(t.pageRead, t.outside, t.told)
}

// readOutside is the outside source the turn itself read: the page, once it
// has read one, else the newest outside answer; "" for none.
func (t *turn) readOutside() provenance.Source {
	t.mu.Lock()
	defer t.mu.Unlock()
	return cmp.Or(t.pageRead, t.outside)
}

// toldOf labels the turn with the taint of a plan it is told or names: its
// words were shaped by outside text in an earlier turn. A label only
// ([turn.told]).
func (t *turn) toldOf(source provenance.Source) {
	if source == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.told = source
}

// stepStart opens one tool step: numbered, labelled from the call's safe
// fields by its descriptor, the records it names said as o says them (a room
// the call names by its id, [catalog.Tool.Room]), and shown as running. req is
// the request the step shows (the path it was sent to,
// [catalog.Tool.StepRequest]) and pattern the route pattern it matched, which
// is all the turn's audit record keeps of it: the person reads their own
// request, and the company-wide trail never carries a path value (a task's
// key, a page's id).
func (t *turn) stepStart(tool catalog.Tool, args map[string]any, o cards.Options,
	req *wire.StepRequest, pattern string) stepClock {

	return t.stepStartAs(tool.StepLabel(args, o), tool, req, pattern)
}

// stepStartAs is [turn.stepStart] under label, where the step's words are
// more than its tool's label can know (a browser call naming the page's
// control).
func (t *turn) stepStartAs(label string, tool catalog.Tool, req *wire.StepRequest,
	pattern string) stepClock {

	t.mu.Lock()
	t.steps++
	index := t.steps
	finished := t.finished
	t.mu.Unlock()
	label = oneLine(redact.Secrets(label))
	step := stepClock{started: t.svc.now(), pattern: pattern, StepEvent: wire.StepEvent{
		StepID: assistantdomain.StepID(t.id, index), TurnID: t.id, Index: index, Tool: tool.Name,
		Label: label, Request: req, State: wire.StepRunning,
	}}
	step.StartedAt = step.started.UTC()
	t.firstOutput()
	t.emit(wire.Frame{Kind: wire.EventStatus, Status: &wire.StatusEvent{
		State: wire.StatusWorking, StepsDone: finished}})
	ev := step.StepEvent
	t.emit(wire.Frame{Kind: wire.EventStep, Step: &ev})
	return step
}

// stepEnd closes a step in its final state: shown, recorded in the
// transcript, counted and kept for the turn's audit record. status and bytes
// are the route's answer, zero for a step that sent nothing.
//
// A STEP'S REFUSAL IS SHOWN IN THE PERSON'S WORDS ([cards.AskedRefusal], the
// step being the assistant's own request): whatever the route or the
// assistant's own check said is the model's, and the caller hands it to the
// model on its own channel.
func (t *turn) stepEnd(ctx context.Context, step stepClock, state wire.StepState, summary string,
	refusal *wire.Refusal, status, bytes int) {

	ev := step.StepEvent
	ev.State, ev.Summary = state, summary
	if refusal != nil {
		shown := cards.AskedRefusal(*refusal, status)
		ev.Refusal = &shown
	}
	ev.DurationMS = t.svc.now().Sub(step.started).Milliseconds()
	t.emit(wire.Frame{Kind: wire.EventStep, Step: &ev})
	t.mu.Lock()
	t.finished++
	finished := t.finished
	t.mu.Unlock()
	t.emit(wire.Frame{Kind: wire.EventStatus, Status: &wire.StatusEvent{
		State: wire.StatusThinking, StepsDone: finished}})
	t.record(ctx, "step", func(ctx context.Context, w Write) error {
		return t.svc.records.RecordStep(ctx, w.Step("step", strconv.Itoa(ev.Index)), t.id, ev)
	})
	t.svc.metrics.Add(metrics.AssistantSteps, 1, metrics.Attrs{"state": string(state)})
	audit := types.AssistantAuditStep{Tool: ev.Tool, Outcome: string(state), Status: status,
		Bytes: bytes}
	if ev.Request != nil {
		audit.Method, audit.Route = ev.Request.Method, step.pattern
	}
	if refusal != nil {
		audit.Refusal = refusal.Code
	}
	t.mu.Lock()
	t.audit = append(t.audit, audit)
	t.mu.Unlock()
}

// pageAdded records the page the person added on site as the turn's first
// step: the person sees what went with the question, and the transcript says
// the turn read a page, so an answer recalled from it later keeps that taint
// ([writtenAfter]).
func (t *turn) pageAdded(ctx context.Context, site string) {
	step := t.stepStartAs("Read the browser page you added", catalog.Tool{Name: catalog.BrowserPageStep},
		nil, "")
	t.stepEnd(ctx, step, wire.StepDone, site, nil, 0, 0)
}

// emitCard shows one card under the turn's newest assistant message (the
// round that asked for it, or the last one that wrote prose before it) and
// records it with the apps a reader must hold to be shown it again.
//
// EVERY CARD'S MESSAGE IS IN THE TRANSCRIPT: a turn whose rounds have written
// no prose yet opens an empty answer for its first card to hang on, drawn and
// recorded, so a reload places the card where it was drawn live rather than
// dropping it.
func (t *turn) emitCard(ctx context.Context, card wire.Card, apps []string) {
	_ = t.drawCard(ctx, card, apps)
}

// drawCard is [turn.emitCard], answering whether the transcript recorded the
// card: nil once a reload reads it, the failure (already logged) otherwise.
func (t *turn) drawCard(ctx context.Context, card wire.Card, apps []string) error {
	if err := card.Validate(); err != nil {
		t.svc.log.ErrorContext(ctx, "assistant_card_refused", "turn", t.id,
			"type", string(card.Type), "error", err)
		return err
	}
	t.mu.Lock()
	t.cards++
	n := t.cards
	t.linkedByLocked(card)
	t.cardsOfStepLocked(card)
	// A CARD DRAWN AFTER OUTSIDE TEXT the anchor's answer was recorded
	// before hangs on a new answer recorded under it, so the history that
	// carries the card names that text ([historyTaint]).
	message, opened, outside := t.anchor, false, t.taintLocked()
	if message == uuid.Nil || t.anchored != outside {
		t.messages++
		message, opened = assistantdomain.MessageID(t.id, t.messages), true
		t.anchor, t.anchored = message, outside
	}
	t.mu.Unlock()
	if opened {
		t.emit(wire.Frame{Kind: wire.EventDelta, Delta: &wire.DeltaEvent{MessageID: message}})
		t.recordReply(ctx, message, "", outside)
	}
	id := assistantdomain.CardID(t.id, n)
	if card.Type == wire.CardTable && card.Table != nil {
		// EVERY TABLE IS DOWNLOADABLE, from here alone: the card's id is
		// minted here, and the export routes read this stored card again as
		// its owner, with every column the drawer leaves out.
		table := *card.Table
		table.Exports = wire.ExportsOf(id)
		card.Table = &table
	}
	ev := wire.CardEvent{CardID: id, MessageID: message, Card: card}
	t.emit(wire.Frame{Kind: wire.EventCard, Card: &ev})
	var recorded error
	t.record(ctx, "card", func(ctx context.Context, w Write) error {
		recorded = t.svc.records.RecordCard(ctx, w.Step("card", strconv.Itoa(n)), t.id, ev, apps)
		return recorded
	})
	return recorded
}

// record writes one transcript record on a context that outlives the turn's
// own, since what it records already happened. A record that fails is logged
// and never fails the turn: the person saw it live, and only a reload will
// miss it.
func (t *turn) record(ctx context.Context, what string, write func(context.Context, Write) error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := write(ctx, t.write()); err != nil {
		t.svc.log.WarnContext(ctx, "assistant_record_failed", "turn", t.id, "record", what,
			"error", redact.Secrets(err.Error()),
			"detail", "the person saw it live; the transcript a reload reads is missing it")
	}
}

// recordTimeout bounds one transcript record: the state log's own resolve
// budget for a write, and well inside a turn.
const recordTimeout = 10 * time.Second

// reply is one round's answer message as the person was drawn it.
type reply struct {
	round int
	id    uuid.UUID
	// drawn is the text its deltas have drawn on the person's screen, and
	// committed says its round has ended and drawn is its prose.
	drawn     string
	committed bool
}

// onProgress draws the segment's answer as the loop writes it, ONE MESSAGE PER
// ROUND, in order, so each round's prose sits above the cards its calls showed
// and the final round's below them, live and on a reload alike. A committed
// round's prose is recorded as its own message the moment it commits.
//
// ONE RULE FOR EVERY CHANGE ([llm.Reconcile]), per message: the text a round's
// message should hold is computed whole from the snapshot (committed prose, or
// while written what is settled, [settledView]), and the frame sent is the tail
// taking the drawn text there, or a restart carrying the whole where the drawn
// text is no prefix. A failover or retraction empties a partial and the screen
// is redrawn; a round ending with no prose withdraws what it drew.
func (t *turn) onProgress(res toolloop.Result) {
	t.mu.Lock()
	if t.brief.on {
		// A BRIEF'S PROSE IS NEVER ITS ANSWER: the brief card is, and
		// whatever the model writes around its calls is neither drawn nor
		// recorded.
		if res.Model != "" {
			t.model = res.Model
		}
		if res.ProviderKey != "" {
			t.provider = res.ProviderKey
		}
		t.mu.Unlock()
		return
	}
	var deltas []wire.DeltaEvent
	var commits []reply
	outside := t.taintLocked()
	for ; t.narrated < len(res.Narration); t.narrated++ {
		n := res.Narration[t.narrated]
		r := t.replyLocked(n.Round)
		deltas = r.draw(deltas, strings.TrimSpace(redact.Secrets(n.Content)))
		r.committed = true
		if r.drawn != "" {
			t.anchor, t.anchored = r.id, outside
			commits = append(commits, *r)
		}
	}
	if live := t.liveLocked(); live != nil && (res.Partial == nil || res.Partial.Round != live.round) {
		// THE ROUND ENDED WITH NO PROSE, or the loop moved past it: what it
		// drew is withdrawn, and its message is never recorded.
		deltas = live.draw(deltas, "")
		t.replies = t.replies[:len(t.replies)-1]
	}
	if res.Partial != nil {
		if view := settledView(res.Partial); view != "" || t.liveLocked() != nil {
			deltas = t.replyLocked(res.Partial.Round).draw(deltas, view)
		}
	}
	if res.Model != "" {
		t.model = res.Model
	}
	if res.ProviderKey != "" {
		t.provider = res.ProviderKey
	}
	t.mu.Unlock()
	for _, d := range deltas {
		t.firstOutput()
		t.emit(wire.Frame{Kind: wire.EventDelta, Delta: &d})
	}
	for _, r := range commits {
		t.recordReply(t.ctx, r.id, r.drawn, outside)
	}
	t.ownSteps(res)
}

// replyLocked is the message of round: the round being written, or a new
// message after every one the turn has, under t.mu.
func (t *turn) replyLocked(round int) *reply {
	if live := t.liveLocked(); live != nil && live.round == round {
		return live
	}
	t.messages++
	r := &reply{round: round, id: assistantdomain.MessageID(t.id, t.messages)}
	t.replies = append(t.replies, r)
	return r
}

// liveLocked is the reply of the round being written, or nil, under t.mu.
func (t *turn) liveLocked() *reply {
	if n := len(t.replies); n > 0 && !t.replies[n-1].committed {
		return t.replies[n-1]
	}
	return nil
}

// draw appends the frame that takes r's drawn text to want, if any.
func (r *reply) draw(deltas []wire.DeltaEvent, want string) []wire.DeltaEvent {
	tail, restart := llm.Reconcile(r.drawn, want)
	r.drawn = want
	if tail == "" && !restart {
		return deltas
	}
	return append(deltas, wire.DeltaEvent{MessageID: r.id, Text: tail, Restart: restart})
}

// recordReply records one of the turn's answer messages, cut to
// [MessageMaxBytes], as written after outside, the turn's taint when it was.
func (t *turn) recordReply(ctx context.Context, id uuid.UUID, text string, outside provenance.Source) {
	if len(text) > MessageMaxBytes {
		text = textcut.Within(text, MessageMaxBytes)
	}
	apps := t.appsNow()
	t.record(ctx, "answer", func(ctx context.Context, w Write) error {
		return t.svc.records.RecordMessage(ctx, w.Step("message", id.String()), t.id,
			assistantdomain.NewMessage{ID: id, Role: wire.RoleAssistant, Text: text, Apps: apps,
				Outside: outside})
	})
}

// settledView is the part of a round being written that may be shown now: the
// prefix [redact.Settled] says no later text can change the redaction of,
// redacted and trimmed as the round's narration will be. So a credential is
// never on screen before the end that would redact it arrives, and the view is
// always a prefix of the prose the round commits.
func settledView(p *toolloop.Partial) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(redact.Secrets(p.Content[:redact.Settled(p.Content)]))
}

// answerText is the segment's committed prose, its rounds a paragraph apart:
// what a new conversation is titled after.
func (t *turn) answerText() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	parts := make([]string, 0, len(t.replies))
	for _, r := range t.replies {
		if r.committed && r.drawn != "" {
			parts = append(parts, r.drawn)
		}
	}
	return strings.Join(parts, "\n\n")
}

// fence is checked by the loop before every round and every call: a stopped
// turn, a draining node and a grant about to end each stop it before anything
// more is sent.
func (t *turn) fence() error {
	if cause := context.Cause(t.ctx); cause != nil {
		return cause
	}
	if t.read != nil && t.read.Expires().Sub(t.svc.now()) < GrantMargin {
		return errGrantEnding
	}
	return nil
}

// freeSlot gives the person's running turn back, once.
func (t *turn) freeSlot() {
	t.mu.Lock()
	freed := t.freed
	t.freed = true
	t.mu.Unlock()
	if !freed {
		t.svc.unadmit(t.person.ID)
	}
}

// stop ends the turn as the person asked.
func (t *turn) stop() { t.cancel(errStopped) }

// loopRun is what a segment runs: its starting conversation and what it runs
// on.
type loopRun struct {
	messages []llm.Message
	// images are the question's attachments, handed to the model beside
	// every round of the question's own segment. A segment an approval
	// resumes carries none: the model read them in the segment it answers.
	images   []llm.Image
	provider llm.Provider
	key      string
	meter    Meter
	tools    []catalog.Tool
	steps    int
	// rounds is the loop's whole round budget where the segment sets its
	// own (a brief: its reads, then its answer and retry), and steps and
	// the answer's round where it is zero.
	rounds  int
	timeout time.Duration
	// fresh is a first segment, whose conversation may be titled after it.
	fresh bool
	// added is the site of the page the person added to the question, "" for
	// none, which the segment records as its first step ([turn.pageAdded]).
	added string
	// terminate are the tools whose success ends the loop: a brief's
	// answer ([toolloop.Config.TerminateAfter]).
	terminate []string
	question  string
	// decision is the engine's words for the decision a resumed segment
	// answers its parked call with ([resultOf]), and screen the screen the
	// decision was made from, empty when the decision carried none.
	decision, screen string
}

// maxRounds is the segment's round budget: its own where it sets one, else a
// round for each step and one for the answer.
func (r loopRun) maxRounds() int {
	if r.rounds > 0 {
		return r.rounds
	}
	return r.steps + 1
}

// run drives one segment to its end, on its own goroutine.
func (t *turn) run(r loopRun) {
	defer close(t.done)
	defer t.svc.release(t)
	// THE SEGMENT'S CLOCK: its expiry ends the segment as timed out.
	ctx, cancel := context.WithTimeoutCause(t.ctx, r.timeout, errTurnTimeout)
	defer cancel()
	ctx = llm.WithSeat(ctx, assistantHome(t.person.ID))
	ctx, span := tracing.Start(ctx, "assistant", "assistant.turn",
		attribute.String("conversation_id", t.conversation.String()),
		attribute.String("turn_id", t.id.String()),
		attribute.String("prompt_version", t.promptVersion()))
	defer span.End()

	t.mu.Lock()
	t.meter = r.meter
	t.mu.Unlock()
	if r.added != "" {
		t.pageAdded(ctx, r.added)
	}
	surface := newSurface(t, r.tools)
	progress := &toolloop.Progress{}
	res, err := toolloop.Run(ctx, toolloop.Config{
		Provider: r.provider, ProviderKey: r.key, Surface: surface, Messages: r.messages,
		Images: r.images,
		Host:   t.svc.sessions, ServerTitle: "Ask Crewlet",
		MaxRounds: r.maxRounds(), AllowSuspend: true, Budget: r.meter,
		TerminateAfter: r.terminate, Review: t.review(),
		Fence: t.fence, OnProgress: t.onProgress, Progress: progress,
		// STREAMED, so a round's prose reaches the drawer while it is
		// written, through the harness's token stream where it has one. A harness
		// that cannot stream never sends a fragment, and its round arrives
		// whole when it commits, as before.
		StreamPartials: true,
		// The assistant's prompt is its whole instruction: it replaces a
		// harness's own coding-agent prompt rather than running under it.
		OwnPrompt: true,
	})
	if res == nil {
		snap := progress.Snapshot()
		res = &snap
	}
	t.onProgress(*res)
	end := t.conclude(ctx, res, err)
	span.SetAttributes(attribute.String("outcome", string(end.State)),
		attribute.Int("steps", end.Steps))
	if end.State == wire.TurnFailed {
		tracing.Fail(span, err)
	}
	if r.fresh && end.State == wire.TurnCompleted && !t.briefing() {
		t.svc.title(ctx, t, r.question, t.answerText(), r.meter)
	}
	if end.State == wire.TurnCompleted && !t.briefing() {
		t.svc.summarize(ctx, t, r.meter)
	}
}

// conclude ends the segment: it records the answer, parks or closes the turn,
// tells the stream how it ended, and leaves its audit record.
func (t *turn) conclude(ctx context.Context, res *toolloop.Result, err error) assistantdomain.TurnEnd {
	state, failure := t.outcome(ctx, res, err)
	end := assistantdomain.TurnEnd{State: state, Steps: t.stepCount(),
		InputTokens: int64(res.InputTokens), OutputTokens: int64(res.OutputTokens),
		CacheRead: int64(res.CacheRead)}
	if failure != nil {
		end.ErrorCode = string(failure.Code)
	}

	// The answer the done frame names is the turn's newest message, every
	// round's prose already recorded as it committed.
	var answer *uuid.UUID
	t.mu.Lock()
	if t.anchor != uuid.Nil {
		id := t.anchor
		answer = &id
	}
	t.mu.Unlock()

	if state == wire.TurnWaitingForApproval {
		if parkErr := t.park(ctx, res); parkErr != nil {
			t.svc.log.ErrorContext(ctx, "assistant_park_failed", "turn", t.id,
				"error", redact.Secrets(parkErr.Error()))
			state, failure = wire.TurnFailed, &wire.ErrorEvent{Code: wire.ErrorInternal,
				Message: "The change could not be held for your approval. Ask again."}
			end.State, end.ErrorCode = state, string(failure.Code)
		}
	}
	t.mu.Lock()
	held := t.afterPark
	t.afterPark = nil
	t.mu.Unlock()
	settled := true
	if state != wire.TurnWaitingForApproval {
		settled = t.closeOnce(ctx, end)
	} else {
		for _, f := range held {
			t.emit(f)
		}
		t.emit(wire.Frame{Kind: wire.EventStatus, Status: &wire.StatusEvent{
			State: wire.StatusWaitingForApproval, StepsDone: end.Steps}})
	}
	if t.read != nil {
		t.svc.revoker.Revoke(t.read.ID())
	}
	if failure != nil {
		t.emit(wire.Frame{Kind: wire.EventError, Error: failure})
	}
	// THE PERSON'S RUNNING TURN IS GIVEN BACK BEFORE THE STREAM HEARS THE
	// END: a client that reads done and asks at once is never refused
	// assistant_busy by a runner still tearing down (its audit record, a
	// close it retries).
	t.freeSlot()
	duration := t.svc.now().Sub(t.started)
	t.emit(wire.Frame{Kind: wire.EventDone, Done: &wire.DoneEvent{State: state,
		DurationMS: duration.Milliseconds(), Steps: end.Steps, MessageID: answer,
		TraceID: tracing.TraceOf(ctx).TraceID}})
	t.log.End()
	t.mu.Lock()
	t.ended = state
	t.mu.Unlock()
	if !settled {
		// AFTER THE STREAM HAS ITS END: the person is told at once, and
		// the record is retried behind it ([turn.settle]).
		t.settle(ctx, end)
	}

	attrs := metrics.Attrs{"outcome": string(state)}
	t.svc.metrics.Add(metrics.AssistantTurns, 1, attrs)
	t.svc.metrics.Observe(metrics.AssistantTurnDuration, duration, attrs)
	t.publishAudit(ctx, state, end.ErrorCode, duration)
	ended := []any{"turn", t.id, "conversation", t.conversation, "state", string(state),
		"error_code", end.ErrorCode, "steps", end.Steps, "duration_ms", duration.Milliseconds(),
		"input_tokens", end.InputTokens, "output_tokens", end.OutputTokens}
	if end.ErrorCode == string(wire.ErrorBriefInvalid) && err != nil {
		// A BRIEF THAT COULD NOT BE WRITTEN SAYS WHY where the turn's end is
		// read: the last refusal's reason, or the brief's own cap.
		ended = append(ended, "reason", redact.Secrets(err.Error()))
	}
	t.svc.log.InfoContext(ctx, "assistant_turn_ended", ended...)
	return end
}

// outcome is how a segment ended, and the turn-level failure the person reads,
// if any.
func (t *turn) outcome(ctx context.Context, res *toolloop.Result, err error) (wire.TurnState, *wire.ErrorEvent) {
	cause := context.Cause(ctx)
	switch {
	case err == nil && res.Suspended:
		return wire.TurnWaitingForApproval, nil
	case err == nil && res.ExhaustedRounds:
		return wire.TurnFailed, &wire.ErrorEvent{Code: wire.ErrorStepLimit,
			Message:   wire.ErrorStepLimit.Sentence(),
			Retryable: true}
	case err == nil:
		return wire.TurnCompleted, nil
	case errors.Is(err, errStopped) || errors.Is(cause, errStopped):
		return wire.TurnStopped, nil
	case errors.Is(err, errBriefInvalid):
		return wire.TurnFailed, &wire.ErrorEvent{Code: wire.ErrorBriefInvalid,
			Message: wire.ErrorBriefInvalid.Sentence(), Retryable: true}
	case errors.Is(err, toolloop.ErrBudgetExhausted):
		failure := &wire.ErrorEvent{Code: wire.ErrorBudgetExhausted,
			Message: wire.ErrorBudgetExhausted.Sentence()}
		var budget *toolloop.BudgetError
		if errors.As(err, &budget) && budget.Scope == BriefBudgetScope {
			// THE BRIEF'S OWN CAP, not a window: nothing the company or the
			// person set is spent, and a narrower question answers.
			return wire.TurnFailed, &wire.ErrorEvent{Code: wire.ErrorBriefInvalid,
				Message: "The brief read more than a brief may. Ask about one thing on " +
					"this page instead.", Retryable: true}
		}
		if errors.As(err, &budget) {
			if budget.Scope == PersonBudgetScope {
				failure.Message = "Your own Ask Crewlet budget for this window is spent."
			}
			// BOTH WAYS BACK, in a person's words: the window turning over,
			// and the ceiling raised, which the remedy beside it opens
			// (ADR-0060). The reset's instant rides as the wait, never as a
			// timestamp in the sentence a person reads.
			failure.Hint = "It comes back when the window resets, or as soon as the " +
				"ceiling is raised."
			if !budget.ResetsAt.IsZero() {
				failure.RetryAfterSeconds = max(int((budget.ResetsAt.Sub(t.svc.now())+
					time.Second-1)/time.Second), 1)
			}
			if remedy := budgetRemedy(budget.Scope); !remedy.IsZero() {
				failure.Remedy = &remedy
			}
		}
		return wire.TurnBudgetExhausted, failure
	case errors.Is(err, errGrantEnded) || errors.Is(err, errGrantEnding):
		return wire.TurnFailed, &wire.ErrorEvent{Code: wire.ErrorGrantEnded,
			Message: wire.ErrorGrantEnded.Sentence(),
			Hint:    "Sign in again, then ask again.", Retryable: true}
	case errors.Is(err, errDraining) || errors.Is(cause, errDraining):
		return wire.TurnInterrupted, &wire.ErrorEvent{Code: wire.ErrorTurnInterrupted,
			Message:   wire.ErrorTurnInterrupted.Sentence(),
			Retryable: true}
	case errors.Is(cause, errTurnTimeout):
		return wire.TurnFailed, &wire.ErrorEvent{Code: wire.ErrorTurnTimeout,
			Message:   wire.ErrorTurnTimeout.Sentence(),
			Retryable: true}
	}
	if problem, ok := modelProblemOf(err, t.person.Can(iam.GrantAdmin)); ok {
		return wire.TurnFailed, problem.event(t.svc.now())
	}
	t.svc.log.ErrorContext(ctx, "assistant_turn_failed", "turn", t.id,
		"error", redact.Secrets(err.Error()))
	return wire.TurnFailed, &wire.ErrorEvent{Code: wire.ErrorInternal,
		Message: wire.ErrorInternal.Sentence()}
}

// stepCount is how many steps the turn has taken.
func (t *turn) stepCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.steps
}

// parked is what a segment that suspended on a proposal keeps of its loop, so
// the approval that resumes it, on any node, continues the same conversation
// with the call answered.
type parked struct {
	V        int           `json:"v"`
	Messages []llm.Message `json:"messages"`
	// PendingCall and PendingTool are the call the loop suspended on,
	// unanswered.
	PendingCall string `json:"pending_call"`
	PendingTool string `json:"pending_tool"`
	// Steps, Cards and Messages are what the turn has written so far, so a
	// resumed segment's ids continue its first one's.
	Steps    int    `json:"steps"`
	Cards    int    `json:"cards"`
	Count    int    `json:"message_count"`
	Boundary string `json:"boundary"`
	// Anchor is the turn's newest assistant message, which a resumed
	// segment's first cards hang on; empty for none. Anchored is the
	// outside source it was recorded under.
	Anchor   string `json:"anchor,omitempty"`
	Anchored string `json:"anchored,omitempty"`
	// Apps are the apps the loop read through: a person who no longer
	// holds one is never handed its answers back ([Service.Carries]).
	Apps []string `json:"apps,omitempty"`
	// Seq is the newest seq the parking segment told, its closing frames
	// counted ([parkedTail]): what the segment an approval opens continues
	// after where no node of the fleet remembers more.
	Seq uint64 `json:"seq"`
	// Subjects are the turn's records asked about, which a web-tainted segment
	// proposes on alone.
	Subjects []string `json:"subjects,omitempty"`
	// Planned is a plan the turn drew before it parked, so a resumed
	// segment's answer is never asked for one again.
	Planned bool `json:"planned,omitempty"`
	// Page is the page context the segment ran on: what a resumed segment
	// runs on when its decision carried none. A decision that carries one
	// replaces it ([Service.Resume]).
	Page *wire.PageContext `json:"page,omitempty"`
	// Outside is the source of the last answer the segment read that
	// somebody the company cannot vouch for wrote, and PageRead the page's
	// source once the turn has read a page ([turn.pageRead]), each empty for
	// none: the loop a resumed segment continues still holds those answers
	// ([turn.taintedBy]).
	Outside  string `json:"outside,omitempty"`
	PageRead string `json:"page_read,omitempty"`
	// Told is a plan's taint the segment was told ([turn.told]), a label only.
	Told string `json:"told,omitempty"`
	// Browser is the plan step the turn works in the person's browser,
	// which a resumed segment keeps working, and BrowserCalls the calls the
	// turn has made of it so far.
	Browser      *browserScope `json:"browser,omitempty"`
	BrowserCalls int           `json:"browser_calls,omitempty"`
	// DesktopOpen and Origin keep browser_open offered, and the engine's own
	// host refused, across a resumed segment ([turn.desktopOpen]).
	DesktopOpen bool   `json:"desktop_open,omitempty"`
	Origin      string `json:"origin,omitempty"`
	// DesktopUseTab keeps browser_use_tab offered across a resumed segment,
	// DesktopTabs the tabs named, and Tabs the tabs the turn was shown.
	DesktopUseTab bool    `json:"desktop_use_tab,omitempty"`
	DesktopTabs   bool    `json:"desktop_tabs,omitempty"`
	Tabs          runTabs `json:"tabs,omitzero"`
	// Opening is the address a browser_open the segment parked on asked to
	// use, and Declined that the person said no to a site in this turn.
	Opening  string `json:"opening,omitempty"`
	Declined bool   `json:"declined,omitempty"`
	// OwnTools are the harness's own tools that the loop holds calls of ([ownCut]).
	OwnTools []string `json:"own_tools,omitempty"`
}

// parkedTail is how many frames a segment tells after its park record has
// landed: the waiting status and the done frame ([turn.conclude]).
const parkedTail = 2

// parkedVersion is the parked loop's format. A reshape takes a new number.
const parkedVersion = 1

// park records the suspended loop beside the turn.
func (t *turn) park(ctx context.Context, res *toolloop.Result) error {
	t.mu.Lock()
	keep := parked{V: parkedVersion, Messages: spentReads(res.Messages, t.tabs.Reads), PendingCall: res.PendingToolCallID,
		PendingTool: res.PendingToolName, Steps: t.steps, Cards: t.cards, Count: t.messages,
		Boundary: string(t.boundary), Seq: t.log.Last() + parkedTail + uint64(len(t.afterPark)),
		Page: t.page, Outside: string(t.outside), PageRead: string(t.pageRead),
		Told: string(t.told), Subjects: t.subjects,
		Planned: t.planned,
		Browser: t.browser, BrowserCalls: t.browserCalls, DesktopOpen: t.desktopOpen,
		Origin: t.origin, Opening: t.opening, Declined: t.declined, DesktopUseTab: t.desktopUseTab,
		DesktopTabs: t.desktopTabs, Tabs: t.tabs, OwnTools: t.ownTools}
	if t.anchor != uuid.Nil {
		keep.Anchor, keep.Anchored = t.anchor.String(), string(t.anchored)
	}
	for app := range t.apps {
		keep.Apps = append(keep.Apps, app)
	}
	slices.Sort(keep.Apps)
	t.mu.Unlock()
	raw, err := json.Marshal(keep)
	if err == nil && len(raw) > ParkedMaxBytes {
		keep.Messages = ownCut(keep.Messages, keep.OwnTools)
		raw, err = json.Marshal(keep)
	}
	if err != nil {
		return fmt.Errorf("encode the parked loop: %w", err)
	}
	if len(raw) > ParkedMaxBytes {
		return fmt.Errorf("the parked loop is %d bytes, over the %d a turn may park",
			len(raw), ParkedMaxBytes)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	return t.svc.records.ParkTurn(ctx, t.write().Step("park"), t.id, raw, keep.Steps)
}

// publishAudit leaves the segment's runtime audit record: who, which steps on
// which routes and how each ended, never an argument or an answer.
func (t *turn) publishAudit(ctx context.Context, state wire.TurnState, code string,
	duration time.Duration) {

	t.mu.Lock()
	steps := append([]types.AssistantAuditStep(nil), t.audit...)
	model, provider, decision := t.model, t.provider, t.fleet
	t.mu.Unlock()
	data := types.NewAssistantTurnCompleted(types.AssistantTurnCompleted{
		ActorName: t.by.Name, ActorKind: string(t.by.Kind), OperatorID: t.by.OperatorID,
		ConversationID: t.conversation.String(), TurnID: t.id.String(), State: string(state),
		ErrorCode: code, PromptVersion: t.promptVersion(), Model: model, ProviderKey: provider,
		FleetDecision: decision, DurationMS: duration.Milliseconds(), Steps: steps,
		OutsideUnlinked: t.outsideUnlinked(state), PlanMissed: t.planMissedAt(state),
	})
	ev := events.NewFrom(data, tracing.TraceOf(ctx))
	ev.Source = types.OperatorSource
	publish, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := t.svc.audit.Publish(publish, topics.Event(ev.Type), ev); err != nil {
		t.svc.log.ErrorContext(ctx, "assistant_audit_not_published", "turn", t.id,
			"error", err, "detail", "the turn ran and its answer was shown; only its "+
				"runtime audit record is missing from this node's event log")
	}
}

// decidedBy stamps t with the LLM fleet's decision record of the model it
// runs on, where one picked it.
func (t *turn) decidedBy(provider llm.Provider) {
	if d, ok := provider.(fleetDecided); ok {
		t.fleet = d.FleetDecision()
	}
}
