package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
)

// WHERE A GOAL PLAN'S DOWNLOADED FILE GOES (ADR-0186): to the first later
// step whose page takes that vendor's file, as the engine reads the page's
// own setup as the person, never as a step's words say.

// identityAction is the row action of [cards.ScreenAgentAction] that opens an
// agent's identity sheet.
const identityAction = "identity"

// identityStep is the integration and agent whose identity sheet link opens.
func identityStep(link *wire.Link) (kind, handle string, ok bool) {
	if link == nil {
		return "", "", false
	}
	screen, params, matched := cards.ScreenOf(link.Href)
	if !matched || screen != cards.ScreenAgentAction || params["action"] != identityAction {
		return "", "", false
	}
	return params["kind"], params["handle"], params["kind"] != "" && params["handle"] != ""
}

// formStep is the connection to a module and the agent whose form there link opens.
func formStep(link *wire.Link) (kind, handle string, ok bool) {
	if link == nil {
		return "", "", false
	}
	screen, params, matched := cards.ScreenOf(link.Href)
	if !matched || screen != cards.ScreenAgentForm {
		return "", "", false
	}
	return params["kind"], params["handle"], true
}

// seatForm is what kind, a connection to a module, holds of handle's own setup there,
// as the setup route answers it through read, and the box of its form that takes a
// file, "" for none.
func (s *Service) seatForm(ctx context.Context, read exec.Grant, kind, handle string) (seat plan.Seat, file string) {
	answer, ok := s.setupOf(ctx, read, kind)
	if !ok {
		return plan.Seat{}, ""
	}
	i := slices.IndexFunc(answer.Seats, func(seat plan.Seat) bool { return seat.Handle == handle })
	if i < 0 || answer.Seats[i].Module == nil {
		return plan.Seat{}, ""
	}
	return answer.Seats[i], plan.TakesFile(answer.Seats[i].Requirements)
}

// identityLane is the lane whose identity an agent's identity sheet at kind
// sets: the integration's own.
func identityLane(kind string) seataccess.Lane { return seataccess.Lane(kind) }

// seatIdentity is handle's identity at kind as the access route answers it
// through read; nil where the route, the seat or its identity is not there.
func (s *Service) seatIdentity(ctx context.Context, read exec.Grant, kind, handle string) *seataccess.IdentityAnswer {
	_, id := s.seatIdentityOf(ctx, read, kind, handle)
	return id
}

// seatIdentityOf is handle's name and its identity at kind, as
// [Service.seatIdentity] reads them.
func (s *Service) seatIdentityOf(ctx context.Context, read exec.Grant, kind, handle string) (string,
	*seataccess.IdentityAnswer) {
	resp, err := s.dispatcher.Do(ctx, read, catalog.AccessRead(kind))
	if err != nil || resp.Status != http.StatusOK {
		return "", nil
	}
	var answer seataccess.Answer
	if json.Unmarshal(resp.Body, &answer) != nil {
		return "", nil
	}
	for _, seat := range answer.Seats {
		if seat.Handle == handle {
			return seat.Name, seat.Lanes[identityLane(kind)].Identity
		}
	}
	return "", nil
}

// setupOf is kind's setup as its route answers it through read.
func (s *Service) setupOf(ctx context.Context, read exec.Grant, kind string) (plan.Setup, bool) {
	var answer plan.Setup
	resp, err := s.dispatcher.Do(ctx, read, catalog.SetupRead(kind))
	return answer, err == nil && resp.Status == http.StatusOK && json.Unmarshal(resp.Body, &answer) == nil
}

// setupFileField is the field of kind's setup form that takes a file the
// person hands over (a secret with a file type), "" for none.
func (s *Service) setupFileField(ctx context.Context, read exec.Grant, kind string) string {
	answer, ok := s.setupOf(ctx, read, kind)
	if !ok {
		return ""
	}
	for _, r := range answer.Requirements {
		if r.Kind == setup.KindSecret && r.Shape.Accept() != "" {
			return r.Field
		}
	}
	return ""
}

// uploadOf is where step's page takes a file kind's vendor gives, as read
// through read: an agent's identity sheet whose hand-in is a file, kind's setup form
// with a file field, or an agent's own form at a module with one.
func (s *Service) uploadOf(ctx context.Context, read exec.Grant, kind string, step wire.PlanStep) (
	plan.FileTarget, bool) {
	if step.Kind == wire.PlanSetup && step.Integration == kind {
		field := s.setupFileField(ctx, read, kind)
		return plan.FileTarget{Field: field}, field != ""
	}
	if step.Kind != wire.PlanCrewlet || step.Open == nil {
		return plan.FileTarget{}, false
	}
	if at, handle, ok := identityStep(step.Open); ok {
		name, id := s.seatIdentityOf(ctx, read, kind, handle)
		if at != kind || id == nil || id.Guide == nil || id.Guide.Back.Kind != seataccess.BackFile {
			return plan.FileTarget{}, false
		}
		lane := identityLane(kind)
		if name == "" {
			name = handle
		}
		return plan.FileTarget{Identity: &wire.PlanBrowserIdentity{Seat: handle, Agent: name,
			Lane: string(lane), LaneName: seataccess.LaneName(lane)}}, true
	}
	if at, handle, ok := formStep(step.Open); ok && at == kind {
		_, field := s.seatForm(ctx, read, kind, handle)
		return plan.FileTarget{Field: field, Seat: handle}, field != ""
	}
	if screen, params, ok := cards.ScreenOf(step.Open.Href); ok && screen == "integration-setup" &&
		params["kind"] == kind {
		field := s.setupFileField(ctx, read, kind)
		return plan.FileTarget{Field: field}, field != ""
	}
	return plan.FileTarget{}, false
}

// readyFacts are a goal plan's crewlet steps whose page's outcome is in place
// now, read through read: an agent's identity sheet whose identity works and,
// where a browser run made the file that step takes, is not the one kept when
// that run ended (a routine check of the old key never stands for the new); or an
// agent's own form at a module, once the agent is on and its setup stands.
func (s *Service) readyFacts(ctx context.Context, read exec.Grant, card wire.PlanCard,
	state assistantdomain.PlanState) map[string]bool {

	out := map[string]bool{}
	for _, step := range card.Steps {
		if step.Kind != wire.PlanCrewlet {
			continue
		}
		if kind, handle, ok := formStep(step.Open); ok {
			seat, _ := s.seatForm(ctx, read, kind, handle)
			// A KEY PUT IN PLACE OF ANOTHER looks the same from here, so then
			// the person says it is done.
			if replaces, _ := replacedBy(card, state, step.ID); seat.Module != nil && replaces == "" {
				out[step.ID] = seat.Enrolled && seat.Satisfied
			}
			continue
		}
		kind, handle, ok := identityStep(step.Open)
		if !ok {
			continue
		}
		id := s.seatIdentity(ctx, read, kind, handle)
		// AN IDENTITY THAT WORKS is the step done, one replacing an older key
		// at the vendor or whose role the vendor shows nobody included.
		ready := id != nil && id.Status.Works()
		if replaces, made := replacedBy(card, state, step.ID); ready && made {
			ready = id.ID != replaces
		}
		out[step.ID] = ready
	}
	return out
}

// replacedBy is the identity a done browser run found kept on step id's page
// when it made the file that page takes, and whether such a run ended: only
// another identity kept there is the new one, whenever it was last checked.
func replacedBy(card wire.PlanCard, state assistantdomain.PlanState, id string) (string, bool) {
	for _, s := range card.Steps {
		if s.Browser == nil || s.Browser.Upload != id {
			continue
		}
		if r, ok := state.Runs[s.ID]; ok && r.Outcome == wire.PlanRunDone {
			return r.Replaces, true
		}
	}
	return "", false
}

// keptBy is the identity kept on page now, where page is an agent's identity
// sheet, read through read, or the agent whose form at a module it is, where that
// stands already; "" for none or any other page.
func (s *Service) keptBy(ctx context.Context, read exec.Grant, page *wire.Link) string {
	if kind, handle, ok := formStep(page); ok {
		if seat, _ := s.seatForm(ctx, read, kind, handle); seat.Enrolled && seat.Satisfied {
			return handle
		}
		return ""
	}
	kind, handle, ok := identityStep(page)
	if !ok {
		return ""
	}
	if id := s.seatIdentity(ctx, read, kind, handle); id != nil {
		return id.ID
	}
	return ""
}

// planAsked is what a question says about the conversation's active plan:
// asked from the desktop app, bound to one of its steps, where the files its
// steps downloaded are now, and how far its words move the plan ([reachOf]).
type planAsked struct {
	desktop, bound bool
	held           []wire.HeldFile
	boundary       provenance.Boundary
	reach          func(*wire.PlanCard) moveReach
}

// planNow is the conversation's active plan as it stands now, as the model
// reads it beside the question: each step's state and what the person does
// next, in the card's own words, and where a file its steps downloaded is.
// "" for no plan and for a turn bound to a step, whose own block says what it
// works.
func (s *Service) planNow(ctx context.Context, read exec.Grant, t assistantdomain.Transcript,
	asked planAsked) (string, *wire.PlanCard) {

	id := plan.Active(t)
	if asked.bound || id == uuid.Nil {
		return "", nil
	}
	card, err := s.evaluate(ctx, read, t, plan.LatestCard(t, id), t.Plans[id])
	if err != nil {
		return "", nil
	}
	// THE PLAN IS TOLD WHETHER OR NOT A STEP IS CURRENT: a plan every step of
	// which is done is still the one the person asks about, and an answer
	// about it reads the plan as it stands rather than an earlier answer.
	at := askedOf(asked.desktop, asked.held, card)
	if offersMoves(&card) {
		at = withMoves(at, asked.reach(&card))
	}
	next := plan.Next(card, at)
	if next == "" && !card.Stopped {
		next = "No step is current: every step the plan needs is done."
	}
	if next != "" {
		next = "\n" + next
	}
	where := ""
	if asked.desktop {
		where = " The person asks from the Crewlet desktop app."
	}
	return "The plan on the card as it stands now, which replaces its earlier states in this " +
		"conversation: " + plan.Said(card, asked.boundary) + next + where + heldSaid(card, asked.held), &card
}

// heldSaid is where the files card's steps downloaded are now, as the
// person's tab says the desktop app holds them, in the words the step shows;
// "" for none. A file is named by the step it is for, never by its own name,
// which is the site's.
func heldSaid(card wire.PlanCard, held []wire.HeldFile) string {
	var b strings.Builder
	for _, f := range held {
		if f.PlanID != card.PlanID {
			continue
		}
		i := slices.IndexFunc(card.Steps, func(s wire.PlanStep) bool { return s.ID == f.Step })
		if i < 0 {
			continue
		}
		step := card.Steps[i].Title
		switch f.Where {
		case wire.HeldInApp:
			fmt.Fprintf(&b, "\nThe file a browser step downloaded for step “%s” is held by the "+
				"Crewlet app for that step until %s; the app also saved a copy in their Downloads "+
				"folder as it arrived, where it could.", step, f.Until.UTC().Format(time.RFC3339))
		case wire.HeldInDownloads:
			fmt.Fprintf(&b, "\nThe file a browser step downloaded for step “%s” is in the "+
				"person's Downloads folder; they choose it from there on the page that step opens.",
				step)
		}
	}
	return b.String()
}

// onPlan notes the conversation's active plan as the turn began: its pages
// are linked already, and its current step's are never linked again.
func (t *turn) onPlan(card *wire.PlanCard) {
	if card == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.activePlan = card
	t.linkedByLocked(wire.Card{Type: wire.CardPlan, Plan: card})
}

// planCarries is what the person does on the active plan's current step,
// in the card's own words ([plan.Next]), where that step already links target
// (a vendor page's address, or a screen's); "" otherwise.
func (t *turn) planCarries(target string) string {
	t.mu.Lock()
	card := t.activePlan
	t.mu.Unlock()
	if card == nil {
		return ""
	}
	s, ok := plan.Current(*card)
	switch {
	case !ok:
		return ""
	case s.Outside != nil && s.Outside.URL == target, s.Open != nil && s.Open.Href == target,
		s.Change != nil && s.Change.Screen != nil && s.Change.Screen.Href == target:
		return plan.Next(*card, t.asked(*card))
	}
	return ""
}

// onThePlan answers a link the active plan's current step already carries:
// no card is drawn, so the model is told that nothing new is on screen and
// which of the step's buttons to name, never a card to point at.
func (s *surface) onThePlan(ctx context.Context, step stepClock, next string, status, size int) toolloop.ToolResult {
	s.t.stepEnd(ctx, step, wire.StepDone, "Already on the plan", nil, status, size)
	return toolloop.ToolResult{Output: "No card is shown for it, and none is on screen: the " +
		"plan's current step carries it. " + next + " Name that button; never point at a " +
		"link or a card."}
}
