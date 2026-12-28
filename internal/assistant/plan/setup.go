// Package plan builds the plan cards a person goes through one step at a time
// with Ask Crewlet: an integration's setup plan, built by the engine
// (ADR-0183), and a goal plan of typed steps the model composes and the
// engine binds (ADR-0184).
//
// # The steps are the engine's
//
// A plan is drawn from what the setup surface answers for one integration
// (`GET /setup/integrations/{kind}`), read as the person: its guide's steps in
// order, each field a step names on Crewlet's form as a step of its own, and
// every other field a person answers after them. A step's title, where it is
// taken, the value a form step proposes, the values to copy and the vendor page
// are all read from that answer and the integration's vendor pages, never from
// a model: the model names an integration and a step id, nothing else.
//
// # Where a step stands
//
// Done is read from the setup: a field holding a value, an integration
// connected first, the company's identity seen at the vendor by a check, a
// guide step the setup marks done, or one with nothing to check the person
// said they did. The person's own moves (stopped, skipped, each step's last
// check) are kept with the conversation ([assistantdomain.PlanState]). The
// first required step not done is next; a skipped step is only ever optional.
//
// # Kinds of step
//
// A setting the engine knows the value of (a switch turned on, a region's
// default) is a form step, proposed for the person's approval. A credential,
// or a value only the person knows, is a hand-off: the drawer points at the
// field and the person saves it with the form's own button. A step at the
// vendor carries its page and the values to copy.
//
// # The agents' own steps
//
// A guide step taken per agent is read from the agents once the connection is
// done: a step for each agent the setup says is waiting, named, or done once
// one acts. An agent's step is never offered as connecting the integration.
//
// # Goal plans
//
// A goal plan's steps are typed (a change, an outside page, a screen, a
// setup) and each is bound through a [Binder] as the person before the card
// is drawn, every fault named at once. A change acts only as its own proposal,
// prepared when it is next. A step's state is computed on every read
// ([Evaluate]), and a revision keeps every step that happened ([Revise]).
package plan

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/setup"
)

// SetupRoute is where a plan's setup is read, as the person.
const SetupRoute = "GET /setup/integrations/{kind}"

// Setup is the setup surface's answer, as much of it as a plan reads.
type Setup struct {
	Kind         string              `json:"key"`
	Configured   bool                `json:"configured"`
	Requirements []setup.Requirement `json:"requirements"`
	Prepare      []setup.Step        `json:"prepare"`
	// Module is the module the integration is a connection to, nil for one of
	// this build's own, and PublicURL where its events arrive.
	Module    *Module `json:"module"`
	PublicURL string  `json:"public_url"`
	// Satisfied is the connection needing nothing more; AgentsWaiting the
	// agents with a step of their own left, Seats every agent's own setup.
	Satisfied     bool     `json:"satisfied"`
	AgentsWaiting []string `json:"agents_waiting"`
	Seats         []Seat   `json:"seats"`
}

// Seat is one agent's own setup, as much of it as a plan reads.
type Seat struct {
	Handle       string              `json:"handle"`
	Name         string              `json:"name"`
	Enrolled     bool                `json:"enrolled"`
	Satisfied    bool                `json:"satisfied"`
	Step         string              `json:"step"`
	Detail       string              `json:"detail"`
	Requirements []setup.Requirement `json:"requirements"`
	// Module is the agent's own setup at a module, nil at any other
	// integration, and PublicURL where the agent's own events arrive.
	Module    *SeatModule `json:"module"`
	PublicURL string      `json:"public_url"`
}

// acts reports an agent that acts there now. A module's form may ask nothing of
// an agent, so one is satisfied that nobody turned on.
func (s Seat) acts() bool { return s.Satisfied && (s.Module == nil || s.Enrolled) }

// SetupStepTool is the write tool a setup's change step is proposed with.
const SetupStepTool = "do_setup_step"

// Input is what a setup plan is built from.
type Input struct {
	// ID is the plan's id, which every card drawn of it keeps.
	ID    uuid.UUID
	Setup Setup
	// Values are the company's values its vendor pages are built from, as
	// the places route answers them; nil where it was not read, and then no
	// step carries a page.
	Values outside.Values
	// Vendors are the vendors whose pages the company's people may be shown
	// ([outside.Of]). With none, too, no step carries a page.
	Vendors outside.Set
	State   assistantdomain.PlanState
	// Open is the integration's setup form in Crewlet, Page its page, where a
	// setting the form does not ask (a product's switch) is turned on, and
	// Settings the page's settings, which show what a module's vendor needs of
	// Crewlet.
	Open, Page, Settings wire.Link
	// First is the page of an integration a step connects first.
	First func(kind string) wire.Link
	// Agent is one agent's row on the integration's Agents tab, named name;
	// nil where the plan has none, and then an agent's step opens Page.
	Agent func(handle, name string) wire.Link
	// AgentForm is the form of what a module asks of one agent.
	AgentForm func(handle, name string) wire.Link
	// Seat is the agent the person's goal names, nil for none, and SeatRead
	// what the engine reads of it now: the plan then carries that agent's
	// own steps to the end ([seatSteps]).
	Seat     *wire.PlanSeat
	SeatRead SeatRead
	// Proposals are the prepared changes' states, by proposal id: a seat
	// step's change is prepared as a goal plan's is.
	Proposals map[uuid.UUID]wire.ProposalState
	// Revision and Revised are the card's, 1 and nil for a plan's first.
	Revision int
	Revised  *wire.PlanRevision
}

// Name is the integration's name as people say it, its kind where no tool
// names it.
func Name(kind string) string {
	for _, tool := range integration.Tools {
		for _, s := range tool.Surfaces {
			if s.Key == kind {
				return s.Name
			}
		}
	}
	return kind
}

// step is one plan step before its state is decided.
type step struct {
	wire.PlanStep
	required bool
	done     bool
	// live is a step whose done the engine reads from the setup itself (a
	// value held, an identity seen, a sign-in held, a connection), which no
	// stored check outranks.
	live bool
	// guided is a guide step with no field, whose done the guide answers.
	guided bool
	// unconfirmed is a step its requirement's check decides, which a browser
	// run said it did and no check has confirmed since.
	unconfirmed bool
}

// Build is the plan in.
func Build(in Input) wire.PlanCard {
	kind, name := in.Setup.Kind, in.Setup.Name()
	if in.Setup.Module != nil {
		in.Setup = in.Setup.worded()
	}
	reqs := map[string]setup.Requirement{}
	for _, r := range in.Setup.Requirements {
		reqs[r.Field] = r
	}
	guide := slices.Clone(in.Setup.Prepare)
	if in.Setup.Module != nil {
		guide = moduleGuide(in.Setup)
	}
	setup.MarkDone(guide, in.Setup.Requirements)
	claimed := map[string]bool{}
	// THE AGENTS ARE READ ONCE THE CONNECTION IS DONE: a step taken per agent
	// is then each waiting agent's own, or done once one acts and none waits.
	agents := in.Setup.Configured && in.Setup.Satisfied && len(in.Setup.Seats) > 0
	acting := slices.ContainsFunc(in.Setup.Seats, Seat.acts)
	expanded := false
	// THE PERSON'S SEAT GOAL takes the place of the guide's steps for every
	// agent, and reads its own state ([seatSteps]).
	var seatOn, seatInvite, seatReady *step
	var seatBefore, seatAfter []step
	if in.Seat != nil {
		where := name
		if i := slices.IndexFunc(guide, func(g setup.Step) bool { return g.ID == InviteAgentsStep }); i >= 0 &&
			guide[i].Where != "" {
			where = guide[i].Where
		}
		seatOn, seatInvite, seatReady = seatSteps(in, name, where)
		seatBefore, seatAfter = ownSteps(in)
	}
	var steps []step
	for _, g := range guide {
		switch {
		case seatOn != nil && g.ID == AgentsOnStep:
			steps, seatOn = append(append(append(steps, seatBefore...), *seatOn), seatAfter...), nil
			continue
		case seatInvite != nil && g.ID == InviteAgentsStep:
			steps, seatInvite = append(steps, *seatInvite), nil
			continue
		}
		if g.PerAgent && agents && len(in.Setup.AgentsWaiting) > 0 {
			if !expanded {
				steps, expanded = append(steps, agentSteps(in, name)...), true
			}
			continue
		}
		if len(g.Asks) > 0 {
			for _, field := range g.Asks {
				r, ok := reqs[field]
				if !ok || claimed[field] || !r.Asked(in.Setup.Requirements, nil) {
					continue
				}
				claimed[field] = true
				s := fieldStep(in, r, name)
				if len(g.Asks) == 1 && g.Title != "" {
					s.Title, s.Text = g.Title, g.Text.String()
				}
				steps = append(steps, s)
			}
			continue
		}
		// BY WHERE THE STEP CAME FROM, never by the place it names: that is the
		// module's title, which its author chose too.
		words := in.Setup.words(g.ID)
		s := step{PlanStep: wire.PlanStep{ID: guideID(g), Title: titleOf(g), Where: g.Where,
			Says: sentences(words), Text: textOf(g)},
			required: !g.Optional && !unneeded(g, reqs, in.Setup.Requirements),
			guided:   !in.Setup.announced(g.ID), done: g.Done}
		if g.PerAgent && agents && acting {
			s.done, s.live = true, true
		}
		switch {
		case g.Needs != "":
			s.Kind, s.Where, s.guided = wire.PlanFirst, setup.Here, false
			s.done, s.live = g.Connected != nil && *g.Connected, g.Connected != nil
			if in.First != nil {
				first := in.First(string(g.Needs))
				s.Open = &first
			}
		case len(words) == 0 && (g.Where == setup.Here || (g.Where == "" && !atVendor(g))):
			s.Kind, s.Where = wire.PlanCrewlet, setup.Here
			if in.Page.Href != "" {
				page := in.Page
				s.Open = &page
			}
		default:
			s.Kind = wire.PlanOutside
			links := append(g.Text.URLs(), linksOf(words)...)
			s.Outside = pageOf(in, kind, links)
			s.Browser = BrowserOf(in.Vendors, s.Outside, uploadOf(g, reqs))
			if s.Browser != nil {
				s.Browser.Field = s.Browser.Upload
			}
			if s.Outside == nil || len(links) > 1 || in.Setup.announced(g.ID) {
				s.Open, s.Copy = in.shownAt(g.ID)
			}
			// The company's identity this step adds at the vendor, found by
			// the page both name.
			for _, r := range in.Setup.Requirements {
				if r.Kind == setup.KindAddIdentity && r.Identity != nil && !claimed[r.Field] &&
					sharesPage(r.Identity.Where.URLs(), g.Text.URLs()) {
					claimed[r.Field] = true
					s.ID, s.Field, s.Label, s.guided = r.Field, r.Field, r.Label, false
					s.Copy = identityCopy(r.Identity)
					s.done, s.live = r.Identity.State == "present", r.Identity.State != "unknown"
				}
			}
		}
		steps = append(steps, s)
	}
	for _, r := range in.Setup.Requirements {
		// A MODULE'S GUIDE ASKS every box that has to be filled ([moduleGuide]).
		if in.Setup.Module != nil || claimed[r.Field] || !asked(r, in.Setup.Requirements) {
			continue
		}
		steps = append(steps, fieldStep(in, r, name))
	}
	for _, s := range []*step{seatOn, seatInvite, seatReady} {
		if s != nil {
			steps = append(steps, *s)
		}
	}
	var open *wire.Link
	if in.Open.Href != "" {
		open = &in.Open
	}
	card := wire.PlanCard{PlanID: in.ID, Source: wire.PlanFromSetup, Setup: wire.PlanSetupIntegration,
		Kind: kind, Title: "Set up " + name, From: "From " + name + "'s own setup",
		Revision: max(in.Revision, 1), Revised: in.Revised, Open: open, Steps: decide(steps, in.State),
		Stopped: in.State.Stopped, Seat: in.Seat}
	if in.Seat != nil {
		card.Title, card.From = "Set up "+name+" for "+in.Seat.Name, "From "+name+"'s own setup and your goal"
		card.Goal = seatGoal(in, name)
	} else {
		card.Goal = setupGoal(card, name)
	}
	return card
}

// shownAt is where Crewlet shows a guide step the vendor page on the card is not
// enough for, with every link the step holds, and what a person copies from there:
// the setup form, or the settings for what a module's vendor needs of Crewlet.
func (in Input) shownAt(step string) (*wire.Link, []wire.PlanCopy) {
	at, copied := in.Open, []wire.PlanCopy(nil)
	if in.Setup.announced(step) {
		at, copied = in.Settings, address(in.Setup.PublicURL)
	}
	if at.Href == "" {
		return nil, copied
	}
	return &at, copied
}

// unneeded reports whether g makes a value for a field the setup does not
// need (a token only one answer asks for), so the setup works without it.
func unneeded(g setup.Step, reqs map[string]setup.Requirement, all []setup.Requirement) bool {
	r, ok := reqs[g.Yields]
	return ok && !r.Kind.AtVendor() && !r.Needed(all)
}

// agentSteps are a step for each agent the setup says is waiting, taken on its
// row of the Agents tab, or on the form where its own box is unanswered (a
// pasted token).
func agentSteps(in Input, name string) []step {
	seats := map[string]Seat{}
	for _, s := range in.Setup.Seats {
		seats[s.Handle] = s
	}
	out := make([]step, 0, len(in.Setup.AgentsWaiting))
	for _, handle := range in.Setup.AgentsWaiting {
		seat := seats[handle]
		who := seat.Name
		if who == "" {
			who = handle
		}
		title := "Finish " + who + "'s setup on " + name
		switch seat.Step {
		case "create_app":
			title = "Create " + who + "'s app on " + name
		case "install_app":
			title = "Install " + who + "'s app on " + name
		}
		open := in.Page
		if in.Agent != nil {
			open = in.Agent(handle, seat.Name)
		}
		if slices.ContainsFunc(seat.Requirements, func(r setup.Requirement) bool {
			return r.Required && r.Asked(seat.Requirements, nil) && !held(r)
		}) {
			open = in.Open
			if seat.Module != nil && in.AgentForm != nil {
				open = in.AgentForm(handle, seat.Name) // the company's form has no box of an agent's
			}
		}
		s := step{PlanStep: wire.PlanStep{ID: "seat-" + handle, Title: title, Where: setup.Here,
			Kind: wire.PlanCrewlet, Text: seat.Detail}, required: true, live: true}
		if open.Href != "" {
			s.Open = &open
		}
		out = append(out, s)
	}
	return out
}

// asked reports whether r is a field a person answers on its own, outside a
// guide step: shown on the form as all of it is answered now, or a sign-in or
// address at the vendor.
func asked(r setup.Requirement, all []setup.Requirement) bool {
	return !r.Hidden && !r.Mintable && r.PrintedBy == "" && r.Group == "" && r.Asked(all, nil) &&
		(r.Required || r.Connect || r.Kind.AtVendor())
}

// fieldStep is r's own step.
func fieldStep(in Input, r setup.Requirement, name string) step {
	s := step{PlanStep: wire.PlanStep{ID: r.Field, Title: r.Label, Where: setup.Here, Field: r.Field,
		Label: r.Label, Text: r.Hint.String()}, required: r.Required || r.Connect, done: held(r), live: true}
	open := in.Open
	if r.Hidden {
		open = in.Page
	}
	if open.Href != "" {
		s.Open = &open
	}
	switch {
	case r.Kind == setup.KindAddIdentity:
		s.Kind, s.Where, s.Open = wire.PlanOutside, name, nil
		if r.Identity != nil {
			s.Copy = identityCopy(r.Identity)
			s.Outside = pageOf(in, in.Setup.Kind, r.Identity.Where.URLs())
			s.Browser = BrowserOf(in.Vendors, s.Outside, "")
			s.done, s.live = r.Identity.State == "present", r.Identity.State != "unknown"
		}
	case r.Kind == setup.KindConsent:
		s.Kind, s.live = wire.PlanCrewlet, r.Resolved != nil
	case r.Kind == setup.KindRedirect:
		// NOTHING THE ENGINE CAN SEE: an address registered at the vendor.
		s.Kind, s.live = wire.PlanCrewlet, false
	case r.Kind != setup.KindSecret && !r.Mintable && valueOf(r) != "":
		s.Kind, s.Value, s.ValueSaid = wire.PlanChangeStep, valueOf(r), said(r, valueOf(r))
		s.Change = &wire.PlanChange{Tool: SetupStepTool, Summary: r.Label + ": " + s.ValueSaid}
	default:
		s.Kind = wire.PlanHandOff
	}
	return s
}

// valueOf is the value the engine proposes for r: on for a switch, else the
// setting's own default; "" where only the person knows it.
func valueOf(r setup.Requirement) string {
	if r.Kind == setup.KindToggle {
		return "true"
	}
	return r.Default
}

// said is value in the form's words.
func said(r setup.Requirement, value string) string {
	if r.Kind == setup.KindToggle {
		if value == "true" {
			return "On"
		}
		return "Off"
	}
	for _, c := range r.Choices {
		if c.Value == value {
			return c.Label
		}
	}
	return value
}

// held reports whether r holds a value this engine can read.
func held(r setup.Requirement) bool {
	return r.Present && (r.Resolved == nil || *r.Resolved)
}

// identityCopy are the values a person copies to add an identity.
func identityCopy(id *setup.IdentityStep) []wire.PlanCopy {
	out := []wire.PlanCopy{{Label: "Email to invite", Value: id.Email}}
	if id.Role.Name != "" {
		out = append(out, wire.PlanCopy{Label: "Permission to give", Value: id.Role.Name})
	}
	return out
}

// pageOf is the company's vendor page the first of urls that names one opens
// ([outside.Vendor.Parse]), else the vendor's home; nil where the vendor has
// no pages or the company's values were not read.
func pageOf(in Input, kind string, urls []string) *wire.OpenOutsideCard {
	v, ok := in.Vendors.Vendor(kind)
	if !ok || in.Values == nil {
		return nil
	}
	pages := v.Built(in.Values)
	if len(pages) == 0 {
		return nil
	}
	page := pages[0]
	for _, u := range urls {
		if l, ok := v.Parse(u, in.Values); ok && l.URL != pages[0].URL {
			page = l
			break
		}
	}
	return card(v, page, in.Values)
}

// card is link as the vendor page card draws it, nil for an address the
// vendor does not serve or the company's values do not configure.
func card(v outside.Vendor, link outside.Link, values outside.Values) *wire.OpenOutsideCard {
	if !v.Allows(link.URL, values) {
		return nil
	}
	return &wire.OpenOutsideCard{Integration: link.Kind, Place: link.Place, Root: link.Root, Path: link.Path,
		Declared: link.Declared, Label: slices.Clone(link.Label), URL: link.URL, Host: link.Host}
}

// BrowserOf is how an outside step at page is worked in the person's desktop
// browser: the page's host and the vendor's own allowlist, never a model's
// (ADR-0186), or a site's one host (ADR-0187); upload is the step whose field
// takes what the step downloads. Nil for a step with no page.
func BrowserOf(vendors outside.Set, page *wire.OpenOutsideCard, upload string) *wire.PlanBrowser {
	if page == nil {
		return nil
	}
	// A SITE THE PERSON NAMED is its one host; a vendor's page is the vendor's.
	if page.Site {
		return &wire.PlanBrowser{Sites: []string{page.Label[0]}, URL: page.URL}
	}
	v, ok := vendors.Vendor(page.Integration)
	if !ok || page.Host == "" {
		return nil
	}
	return &wire.PlanBrowser{Sites: v.Sites(page.Host, wire.BrowserMaxSites), URL: page.URL, Upload: upload}
}

// uploadOf is the field g makes the value of where that field takes a file
// the person hands over (App Store Connect's .p8 key): the step the file a
// browser download brings goes to. "" for none.
func uploadOf(g setup.Step, reqs map[string]setup.Requirement) string {
	r, ok := reqs[g.Yields]
	if !ok || r.Shape.Accept() == "" || r.Kind != setup.KindSecret {
		return ""
	}
	return r.Field
}

// sharesPage reports whether two texts link one page.
func sharesPage(a, b []string) bool {
	return slices.ContainsFunc(a, func(u string) bool { return slices.Contains(b, u) })
}

// atVendor reports whether g, a step naming no place, is taken at the vendor:
// it links a vendor page, or makes the value a field holds there (a token),
// and asks for nothing on Crewlet's form.
func atVendor(g setup.Step) bool {
	return len(g.Asks) == 0 && (len(g.Text.URLs()) > 0 || g.Yields != "")
}

// guideID is a guide step's id in a plan: the one its guide declares, kept
// apart from the requirements' field ids.
func guideID(g setup.Step) string { return "guide-" + g.ID }

// titleOf is a guide step's heading, or its words where the guide gives none.
func titleOf(g setup.Step) string {
	if g.Title != "" {
		return g.Title
	}
	return g.Text.String()
}

// textOf is a guide step's words under its heading, "" where they are the
// heading ([titleOf]).
func textOf(g setup.Step) string {
	if g.Title == "" {
		return ""
	}
	return g.Text.String()
}

// decide gives each step its state, in order, from the setup and the
// person's moves.
func decide(steps []step, state assistantdomain.PlanState) []wire.PlanStep {
	// A GUIDE STEP IS DONE ONCE A STEP AFTER IT IS: the steps run in order.
	// THE LIVE SETUP WINS: a stored check decides only a step the engine
	// cannot see (an identity not yet looked at, a guide step with no field).
	// A BROWSER RUN'S VALIDATED END counts as the person's word does, except
	// on a step its requirement's check decides: there it is done in the
	// browser, not confirmed, until a check after it says done (ADR-0186).
	later := false
	for i := len(steps) - 1; i >= 0; i-- {
		s := &steps[i]
		c, checked := state.Checks[s.ID]
		if checked && !s.live && ((s.Field != "" && c.Outcome == wire.PlanCheckDone) ||
			(s.Field == "" && c.Outcome == wire.PlanCheckAttested)) {
			s.done = true
		}
		if r, ok := state.Runs[s.ID]; ok && s.Browser != nil {
			s.Run = &r
			switch {
			case s.live || s.done:
			case s.Field != "" && checked && checkedSince(c.At, r.At) && c.Outcome == wire.PlanCheckUnchecked:
				// NOTHING CREWLET RUNS CAN ANSWER: the run's word is all there is.
				s.done = r.Outcome.Finished()
			case s.Field != "":
				// A READ THAT DID NOT HAPPEN keeps it checking, never done on the run's word.
				s.unconfirmed = r.Outcome.Finished() && (!checked || !checkedSince(c.At, r.At) ||
					c.Outcome == wire.PlanCheckUnread)
			default:
				s.done = r.Outcome.Finished()
			}
		}
		if s.guided && s.required && later {
			s.done = true
		}
		later = later || (s.done && s.required)
	}
	out := make([]wire.PlanStep, 0, len(steps))
	next := false
	for _, s := range steps {
		if c, ok := state.Checks[s.ID]; ok {
			s.Check = &c
		}
		// A FIELD AT THE VENDOR is seen done by its requirement's own check;
		// every other step is the person's to do, or to say done.
		if s.Kind == wire.PlanOutside && s.Field != "" {
			s.Watch = wire.PlanWatchCheck
		}
		switch {
		case s.done:
			s.State = wire.PlanDone
		case !s.required && state.Skips(s.ID):
			s.State = wire.PlanSkipped
		case !s.required:
			s.State = wire.PlanOptional
		case s.unconfirmed:
			// DONE IN THE BROWSER, NOT CONFIRMED: current, until its check reads it.
			s.State, next = wire.PlanChecking, true
		case s.Check != nil && s.Check.Outcome == wire.PlanCheckMissing:
			s.State, next = wire.PlanFailed, true
		case !next:
			s.State, next = wire.PlanNext, true
		default:
			s.State = wire.PlanWaiting
		}
		out = append(out, s.PlanStep)
	}
	return out
}

// askAfter is [wire.PlanWatchAskAfter] as the model is told it.
func askAfter() string {
	return fmt.Sprintf("%d minutes", int(wire.PlanWatchAskAfter/time.Minute))
}

// RunStands reports whether a step's latest browser run finished it and no
// check since reads it missing: what the run did stands until a check
// refutes it, so the step is never run again meanwhile (ADR-0186).
func RunStands(s wire.PlanStep) bool {
	return s.Run != nil && s.Run.Outcome.Finished() && !Refuted(s)
}

// Refuted reports whether a check after a step's finished browser run reads
// the step missing: the dashboard runs it again, once, then asks the person.
func Refuted(s wire.PlanStep) bool {
	return s.Run != nil && s.Run.Outcome.Finished() && s.Check != nil &&
		s.Check.Outcome == wire.PlanCheckMissing && checkedSince(s.Check.At, s.Run.At)
}

// checkedSince reports whether a check made at checkAt came after a run that
// ended at runAt (both RFC 3339); a time that does not parse is never after.
func checkedSince(checkAt, runAt string) bool {
	c, err := time.Parse(time.RFC3339, checkAt)
	if err != nil {
		return false
	}
	r, err := time.Parse(time.RFC3339, runAt)
	return err == nil && c.After(r)
}

// Step is the step of plan id names, false for none.
func Step(plan wire.PlanCard, id string) (wire.PlanStep, bool) {
	i := slices.IndexFunc(plan.Steps, func(s wire.PlanStep) bool { return s.ID == id })
	if i < 0 {
		return wire.PlanStep{}, false
	}
	return plan.Steps[i], true
}

// Said is plan as the model reads it: each step's id, title, where and state,
// a change's proposal, how the step is verified and its last check, never a
// value to copy. A goal plan's titles, its steps' where and verify are its
// author's words, so a plan written after outside text labels the turn it is
// told to; what a module's file words is fenced under b ([Authored]).
func Said(plan wire.PlanCard, b provenance.Boundary) string {
	var out strings.Builder
	out.WriteString(plan.Title)
	if plan.Revision > 1 {
		out.WriteString(", revision " + strconv.Itoa(plan.Revision))
	}
	out.WriteString(":")
	for i, s := range plan.Steps {
		out.WriteString("\n" + strconv.Itoa(i+1) + ". [" + s.ID + "] " + s.Title + " (" + s.Where + ", " +
			string(s.Kind) + "): " + string(s.State))
		if s.Change != nil && s.Change.ProposalState != "" {
			out.WriteString("; its proposal is " + string(s.Change.ProposalState))
		}
		if s.State == wire.PlanDone && s.Run != nil && s.Run.Outcome == wire.PlanRunAlready {
			out.WriteString("; its browser run found it already so")
		}
		if s.Verify != "" {
			out.WriteString("; verified when: " + s.Verify)
		}
		if s.Check != nil && s.Check.Said != "" && !s.Check.Authored {
			out.WriteString("; last check: " + s.Check.Said)
		}
		if len(s.Says) > 0 {
			out.WriteString("\nWhat it asks, in the words of whoever wrote the integration:\n" + Listed(b, s.Says))
		}
		if s.Check != nil && s.Check.Said != "" && s.Check.Authored {
			out.WriteString("\nIts last check, in words the integration's author wrote:\n" + Authored(b, s.Check.Said))
		}
	}
	if g := plan.Goal; g != nil {
		out.WriteString("\nIts goal, as the engine reads it now: " + g.Said)
		switch {
		case g.Met:
			out.WriteString(", which holds.")
		case g.Blocks != "":
			out.WriteString(", which does not hold yet: " + g.Blocks)
		default:
			out.WriteString(", which does not hold yet.")
		}
	}
	if plan.Seat != nil {
		out.WriteString("\nThe company reader (Crewlet's read-only account) and " + plan.Seat.Name + "'s own " +
			"account are two identities, each invited on its own: say which one you mean.")
	}
	if plan.Stopped {
		out.WriteString("\nThe person stopped this plan.")
	}
	return out.String()
}

// Current is the step of plan the person is on: the first next, failed or
// checking one; false where none is (stopped, or every step done).
func Current(plan wire.PlanCard) (wire.PlanStep, bool) {
	if plan.Stopped {
		return wire.PlanStep{}, false
	}
	for _, s := range plan.Steps {
		switch s.State {
		case wire.PlanNext, wire.PlanFailed, wire.PlanChecking:
			return s, true
		}
	}
	return wire.PlanStep{}, false
}

// Asked is what a question says about where the person works the plan from:
// the desktop app, whose browser can work its outside steps, and where the
// files its browser steps downloaded are now, by the step whose page takes
// each.
type Asked struct {
	Desktop bool
	Held    map[string]wire.HeldFileWhere
	// Move is the tool that makes the person's own moves on the plan from
	// the chat where this turn is offered it, "" where it is not (a question
	// the plan asked, or one outside text reached): what the model is told to
	// do in place of naming a press.
	Move string
	// SamePlan holds Move to going on with, checking or stopping the plan the
	// person started, never a step that waits for their press: outside text
	// reached the conversation, so every other move is their press on the card.
	SamePlan bool
}

// Next is what the person does now on plan, in the card's own words, as the
// model names it: the current step and the one button to press on it, in the
// mode they chose ([wire.PlanMode]). A plan the desktop browser can work asks
// first how to work it and starts at the person's press on one of the two
// ways, showing no step's button before it. Once they chose [wire.PlanAuto],
// the dashboard works each step it can by itself (ADR-0186), so what is said
// is what the plan is doing or waiting for, and a press only where a step
// needs one. "" where nothing is current.
func Next(plan wire.PlanCard, at Asked) string {
	s, ok := Current(plan)
	if !ok {
		return ""
	}
	quote := func(label string) string { return "“" + label + "”" }
	browsable := at.Desktop && slices.ContainsFunc(plan.Steps, func(s wire.PlanStep) bool {
		return s.Browser != nil
	})
	if browsable && !plan.Mode.Valid() {
		return fmt.Sprintf("The person is on step “%s” (%s), and has not started the plan yet: "+
			"the card asks first how to work it, %s or %s, and their choice of one starts it, "+
			"showing no step's button until then.", s.Title, s.Where, quote(wire.PlanLabelAuto),
			quote(wire.PlanLabelGuide)) + movesSaid(at)
	}
	identity := KeyIdentity(plan, s.ID)
	if browsable && plan.Mode == wire.PlanAuto {
		if act, ok := running(s, at, identity); ok {
			return fmt.Sprintf("The plan is running: the person chose %s, so the dashboard "+
				"works each step in turn by itself. Now on step “%s” (%s): %s.",
				quote(wire.PlanLabelAuto), s.Title, s.Where, act) + movesSaid(at)
		}
	}
	open, page := "", " from the page the step links"
	if s.Open != nil {
		open = quote(wire.PlanLabelOpen + " " + s.Open.Label)
	}
	if s.Outside == nil {
		page = ""
		if open != "" {
			page = ", with the links " + open + " shows"
		}
	}
	// SEEN, NEVER SAID: a step Crewlet checks or reads is never the person's
	// word, so their press of "I've done it" is named only where neither is.
	seen := s.Watch.Valid() || s.Field != "" || s.CheckSpec != nil
	var act string
	switch {
	case Refuted(s):
		act = "it was done in the person's browser, but Crewlet's check since reads it missing: " +
			"they do it again at " + s.Where + ", then press " + quote(wire.PlanLabelCheck+" again") +
			" on it"
	case s.Kind == wire.PlanOutside && s.Run != nil && s.Run.Outcome.Finished() && seen:
		act = "it was done in the person's browser and is not confirmed yet: the plan confirms it with " +
			"its own check by itself, with nothing for them to press"
	case s.Kind == wire.PlanOutside && browsable && s.Browser != nil:
		act = "offer first to do it in their browser (" + quote(wire.PlanLabelAuto) + " on the card); " +
			"otherwise, do it at " + s.Where + " from the page the step links"
		if seen {
			act += "; the plan checks it on its own either way, with nothing for them to press"
		} else {
			act += ", then press " + quote(wire.PlanLabelDone)
		}
	case s.Kind == wire.PlanOutside && seen:
		act = "do it at " + s.Where + page + "; the plan checks it on its own, with nothing for them to press"
	case s.Kind == wire.PlanOutside:
		act = "do it at " + s.Where + page + ", then press " + quote(wire.PlanLabelDone)
	case s.Kind == wire.PlanHandOff:
		act = "press " + quote(wire.PlanLabelShowField) + ", paste the value there and save it with " +
			"the form's own button"
	case s.Kind == wire.PlanCheckStep:
		act = "press " + quote(wire.PlanLabelCheck)
	case s.Kind == wire.PlanChangeStep && form(s):
		act = "press " + quote(wire.PlanLabelDoIt) + " and approve the change"
	case s.Kind == wire.PlanChangeStep && s.Change != nil && s.Change.ProposalState == wire.ProposalProposed:
		act = "approve its change with " + quote(wire.PlanLabelApprove)
	case s.Kind == wire.PlanChangeStep:
		act = "press " + quote(wire.PlanLabelPrepare)
	case s.Kind == wire.PlanWait:
		act = "nothing: it comes back on its own"
	case s.Kind == wire.PlanCrewlet && s.Field != "":
		// A SIGN-IN OR A VALUE AT THE VENDOR IS THE PERSON'S, checked by the plan.
		act = "finish it on its own page (" + firstNonEmptyText(open, "the setup form") + "), a sign-in " +
			"or a value only they give; then " + quote(wire.PlanLabelCheck) + " reads it, and the plan " +
			"checks it on its own"
	case seen:
		act = "nothing to press: the plan reads it from what is set up now"
		if open != "" {
			act += "; " + open + " shows it"
		}
	case s.Kind == wire.PlanCrewlet && plan.Seat != nil && s.ID == SeatStepsOf(*plan.Seat).On:
		then := "then name the level with start_setup_plan's access"
		if plan.Seat != nil && plan.Seat.Level != "" {
			then = "then propose set_seat_access with the entries they choose"
		}
		act = "ask the person the one choice the step names, in one question with at most three " +
			"options and the closest one recommended, " + then
	case open != "" && s.Kind == wire.PlanCrewlet:
		act = "press " + open + ", do it there, then " + quote(wire.PlanLabelDone)
	case open != "":
		act = "press " + open + " and do it there"
	default:
		act = "do it, then press " + quote(wire.PlanLabelDone)
	}
	said := fmt.Sprintf("The person is on step “%s” (%s): %s.", s.Title, s.Where, act)
	said += movesSaid(at)
	if identity != nil {
		// A CREDENTIAL IS THE PERSON'S PRESS: asked to do it for them, the
		// model names that press and why, and still helps with the rest.
		said += " The step hands over a key, which only the person's own press saves and you " +
			"never handle: asked to do it for them, name that press and why, and help with the rest."
	}
	return said
}

// movesSaid is what the model is told of the person's moves on the plan
// where the chat makes them ([Asked.Move]): asked in their own words, it makes
// the move, never naming a press for it; "" where it may not.
func movesSaid(at Asked) string {
	const said = " first, before any read, and never name a press for it."
	switch {
	case at.Move == "":
		return ""
	case at.SamePlan:
		return " Asked in the person's own words to do, retry or check the step, or to stop the " +
			"plan, call " + at.Move + said + " Text from outside the company reached this " +
			"conversation, so every other move, and a step that waits for their press, is theirs " +
			"on the card: name the press."
	}
	return " Asked in the person's own words to do, retry, check or skip the step, to stop the " +
		"plan or to change how it is worked, call " + at.Move + said
}

// KeyIdentity is the agent's identity whose key a browser step of plan
// downloads for step to save, nil where step saves none: a key is a
// credential, saved only at the person's own press (ADR-0186).
func KeyIdentity(plan wire.PlanCard, step string) *wire.PlanBrowserIdentity {
	var identity *wire.PlanBrowserIdentity
	for _, from := range plan.Steps {
		if from.Browser != nil && from.Browser.Upload == step && from.Browser.Identity != nil {
			identity = from.Browser.Identity
		}
	}
	return identity
}

// running is what the dashboard does on step s of a plan the person started
// with [wire.PlanAuto], said for the model: the step it works by
// itself, or the press it waits on, which only a hold asks (a step the
// model's reopen or a later revision made current, never a plan's taint:
// their choice took the plan as they saw it, ADR-0186). False where s is the
// person's own to do in either mode (a value to paste, a step only their word
// finishes).
func running(s wire.PlanStep, at Asked, identity *wire.PlanBrowserIdentity) (string, bool) {
	quote := func(label string) string { return "“" + label + "”" }
	resume := "; where the step offers " + quote(wire.PlanLabelContinue) + " or " +
		quote(wire.PlanLabelRetry) + " instead (it was stopped, refused, or the page was opened " +
		"again), that one press picks it up"
	held := "you made it current again, or a revision changed it after the person chose " +
		quote(wire.PlanLabelAuto) + ", so it starts only at their own word"
	waits := "press " + quote(wire.PlanLabelContinue) + " on it: " + held
	if at.Move != "" {
		// THE CHAT MAKES THE PERSON'S RESUME (a key's save aside): the
		// model is told the move, never a press for it ([movesSaid]), save
		// on a held step once outside text reached the conversation.
		resume = "; where it was stopped, refused, or the page was opened again, it waits for the " +
			"person's word, and asked to go on, you make the resume move with " + at.Move
		if !at.SamePlan {
			waits = "it waits for the person's word (" + held + "): asked to go on, make the resume " +
				"move with " + at.Move
		}
	}
	switch {
	case s.AwaitsPress && s.Kind == wire.PlanOutside && s.Browser != nil:
		return waits + ", and the app then asks them to allow it", true
	case s.AwaitsPress && identity != nil && at.Held[s.ID] == wire.HeldInApp:
		return "press " + quote(wire.PlanLabelContinue) + " on it: " + held + ", which saves the key the browser step downloaded as " + identity.Agent +
			"'s " + identity.LaneName + " identity. You never see or handle the key", true
	case Refuted(s) && (s.Run.Attempt < wire.PlanRunsByItself || PressedSinceRun(s)):
		return "its browser run ended done, but Crewlet's check since reads it missing, so the " +
			"dashboard runs it once more in the person's browser by itself, to find out why: the run " +
			"reads the page before it adds anything, and ends saying what blocks the step" + resume, true
	case Refuted(s):
		// ONE CONCRETE BLOCKER, never a generic choice: the last run looked for
		// why, and its words in the conversation say what it found.
		again := "; their own answer in the chat is how they choose"
		if at.Move != "" {
			again = "; asked to do it or try again, make the resume move with " + at.Move +
				", which runs it once more in their browser"
		}
		return "its browser runs ended done, but Crewlet's check since the last still reads it " +
			"missing, and the last run looked for why: tell the person in a sentence or two the one " +
			"thing that blocks it, from what that run found, and what fixes it, the fix you can make " +
			"for them first" + again + "; the plan keeps checking and goes on once it reads done", true
	case s.Kind == wire.PlanOutside && s.Run != nil && s.Run.Outcome.Finished():
		return "its browser run did it, and the dashboard confirms it by itself with the step's own " +
			"check, run again while the vendor applies it; still unconfirmed after " + askAfter() +
			", it asks you to ask the person one question with the recommended option, and keeps " +
			"checking: nothing for the person to press", true
	case s.Kind == wire.PlanOutside && s.Browser != nil:
		return "the dashboard works it in the person's desktop browser by itself, with nothing to " +
			"press: the app asks them to allow the step and every risky action in it, and they " +
			"sign in themselves" + resume, true
	case identity != nil && at.Held[s.ID] == wire.HeldInApp:
		return "the dashboard saves the key the browser step downloaded as " + identity.Agent +
			"'s " + identity.LaneName + " identity by itself, asking the person to confirm it is " +
			"them where Crewlet needs that; nothing to press, and you never see or handle the " +
			"key: asked to do it for them, say the plan saves it, and still help with the rest " +
			"of the request" + resume, true
	case identity != nil && s.Kind == wire.PlanCrewlet:
		// NO KEY THE APP HOLDS: the running card says it cannot save one and
		// offers the identity's Open alone, never the person's word for it.
		offers := "nothing to press"
		if s.Open != nil {
			offers = quote(wire.PlanLabelOpen+" "+s.Open.Label) + " alone"
		}
		return "the app holds no key from the browser step, so the dashboard cannot save it: the " +
			"step says so and offers " + offers + ", where the person adds the key on " +
			identity.Agent + "'s " + identity.LaneName + " identity themselves (choosing it from " +
			"their Downloads where it went there), and the plan reads the step done once that " +
			"identity works. You never see or handle the key: asked to do it for them, name that " +
			"press and say so in one sentence, and still help with the rest of the request", true
	case s.Watch.Valid() && s.Kind == wire.PlanCheckStep:
		return "nothing to press: the plan checks it on its own every so often and moves on " +
			"once it is done", true
	case s.Kind == wire.PlanOutside && s.Watch.Valid():
		return "nothing to press yet: " + firstNonEmptyText(s.Text, "the step waits on the vendor") +
			"; the dashboard reads it again on its own and starts its browser step once it can", true
	case s.Kind == wire.PlanCrewlet && s.Watch.Valid():
		return "nothing to press: the dashboard reads it from what is set up now and moves on once " +
			"it is done", true
	case s.Kind == wire.PlanCrewlet && s.Field != "":
		// A SIGN-IN OR A VALUE AT THE VENDOR waits on the person, and says why.
		return "it waits on the person alone, since it is a sign-in or a value only they give: they " +
			"finish it on its own page (" + firstNonEmptyText(openLabel(s), "the setup form") + "), and " +
			"the plan checks it and goes on by itself", true
	case s.Kind == wire.PlanCrewlet:
		// A STEP THAT NEEDS CHOICES IS ASK CREWLET'S: the runner asks for it.
		return "the dashboard asks you to do it from the person's goal: prepare its change for their " +
			"approval, or, where the goal does not settle a choice, ask one question with at most " +
			"three options and the closest one recommended, then go on by itself; nothing is the " +
			"person's to press but their approval", true
	case s.Kind == wire.PlanFirst:
		return "nothing to press here: it is connected on its own page (" + firstNonEmptyText(
			openLabel(s), "the step's link") + "), which the person does there, and the plan reads it " +
			"connected and goes on by itself", true
	case s.Kind == wire.PlanHandOff:
		return "it waits on the person alone, since only they hold the value: " +
			quote(wire.PlanLabelShowField) + " opens the field, they paste it and save it with the " +
			"form's own button, and the plan reads it saved and goes on by itself", true
	case s.Kind == wire.PlanSetup:
		return "nothing to press here: that integration's own setup finishes it, and the plan reads " +
			"it done and goes on by itself", true
	case s.Kind != wire.PlanChangeStep:
		return "", false
	}
	prepared := wire.ProposalState("")
	if s.Change != nil {
		prepared = s.Change.ProposalState
	}
	switch prepared {
	case wire.ProposalProposed:
		return "approve its change with " + quote(wire.PlanLabelApprove) + ", the one press the " +
			"plan waits on", true
	case wire.ProposalApproved, wire.ProposalExecuting, wire.ProposalApplying:
		return "nothing to press: its approved change is being applied", true
	case wire.ProposalApplied:
		return "its change is applied and the dashboard reads the step again until it is done; " +
			"still not done after " + askAfter() + ", it asks you to ask the person one question " +
			"with the recommended option, and keeps reading", true
	case "":
		press, refuses := wire.PlanLabelPrepare, " (do_plan_step refuses it until then)"
		if form(s) {
			press, refuses = wire.PlanLabelDoIt, ""
		}
		if s.AwaitsPress {
			return "press " + quote(press) + " on it: you made it current again, or a revision " +
				"changed it after the person chose " + quote(wire.PlanLabelAuto) + ", so its change " +
				"is prepared only at their press" + refuses + ", then approved with " +
				quote(wire.PlanLabelApprove), true
		}
		return "Ask Crewlet prepares its change by itself, which the person then approves with " +
			quote(wire.PlanLabelApprove) + "; where the step offers " + quote(press) + " instead, " +
			"that press prepares it", true
	}
	// A CHANGE THAT WENT NOWHERE is prepared again only at the person's press.
	if form(s) {
		return "press " + quote(wire.PlanLabelDoIt) + " to fill it in again and approve the change", true
	}
	return "press " + quote(wire.PlanLabelPrepare) + " to prepare its change again", true
}

// form reports a setup form's own change step, filled on the form and
// proposed with do_setup_step; any other change (a seat goal's) is prepared
// as a goal plan's is.
func form(s wire.PlanStep) bool {
	return s.Kind == wire.PlanChangeStep && s.Change != nil && s.Change.Tool == SetupStepTool
}

// firstNonEmptyText is text, or otherwise where it has none.
func firstNonEmptyText(text, otherwise string) string {
	if strings.TrimSpace(text) != "" {
		return strings.TrimSuffix(strings.TrimSpace(text), ".")
	}
	return otherwise
}

// openLabel is a step's Open as the card labels it, "" for none.
func openLabel(s wire.PlanStep) string {
	if s.Open == nil {
		return ""
	}
	return "“" + wire.PlanLabelOpen + " " + s.Open.Label + "”"
}

// stateKey carries a plan's state into a step's preview.
type stateKey struct{}

// WithState is ctx carrying state, where the person took the plan whose step
// is previewed: the state the plan's card is drawn with.
func WithState(ctx context.Context, state assistantdomain.PlanState) context.Context {
	return context.WithValue(ctx, stateKey{}, state)
}

// StateFrom is the plan state ctx carries, the zero state where none.
func StateFrom(ctx context.Context) assistantdomain.PlanState {
	state, _ := ctx.Value(stateKey{}).(assistantdomain.PlanState)
	return state
}

// Latest is where the person took the conversation's latest setup plan of
// kind: the state kept for that plan, the zero state for none.
func Latest(t assistantdomain.Transcript, kind string) assistantdomain.PlanState {
	for i := len(t.Cards) - 1; i >= 0; i-- {
		p := t.Cards[i].Card.Plan
		if p != nil && p.Source == wire.PlanFromSetup && p.Kind == kind {
			return t.Plans[p.PlanID]
		}
	}
	return assistantdomain.PlanState{}
}

// Active is the conversation's active plan: the plan of its newest plan card,
// uuid.Nil for none. Every other plan of it is replaced, and its card offers
// nothing to do (the drawer's `activePlanOf` draws by the same rule).
func Active(t assistantdomain.Transcript) uuid.UUID {
	for i := len(t.Cards) - 1; i >= 0; i-- {
		if p := t.Cards[i].Card.Plan; p != nil {
			return p.PlanID
		}
	}
	return uuid.Nil
}

// LatestCard is the latest revision of plan id drawn in t, the zero card for
// none.
func LatestCard(t assistantdomain.Transcript, id uuid.UUID) wire.PlanCard {
	var latest wire.PlanCard
	for _, c := range t.Cards {
		if p := c.Card.Plan; p != nil && p.PlanID == id && p.Revision >= latest.Revision {
			latest = *p
		}
	}
	return latest
}

// Retired are the step ids an earlier revision of plan id drawn in t named
// and its latest revision no longer does: a revision never names one again
// ([Revise]).
func Retired(t assistantdomain.Transcript, id uuid.UUID) []string {
	latest := LatestCard(t, id)
	var out []string
	for _, c := range t.Cards {
		p := c.Card.Plan
		if p == nil || p.PlanID != id {
			continue
		}
		for _, s := range p.Steps {
			if _, now := Step(latest, s.ID); !now && !slices.Contains(out, s.ID) {
				out = append(out, s.ID)
			}
		}
	}
	return out
}

// LatestGoal is the latest revision of id's goal plan drawn in t, or of the
// latest goal plan drawn where id is ""; the zero card for none.
func LatestGoal(t assistantdomain.Transcript, id string) wire.PlanCard {
	if id == "" {
		for i := len(t.Cards) - 1; i >= 0; i-- {
			if p := t.Cards[i].Card.Plan; p != nil && p.Source == wire.PlanFromGoal {
				return LatestCard(t, p.PlanID)
			}
		}
		return wire.PlanCard{}
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return wire.PlanCard{}
	}
	if latest := LatestCard(t, parsed); latest.Source == wire.PlanFromGoal {
		return latest
	}
	return wire.PlanCard{}
}

// LatestPreparable is the latest revision of the plan id names whose change
// steps do_plan_step prepares, or of the conversation's active one where id
// is "": a goal plan, or a setup plan carrying an agent's goal, whose seat
// step's change is prepared as a goal plan's is. The zero card for none.
func LatestPreparable(t assistantdomain.Transcript, id string) wire.PlanCard {
	if latest := LatestGoal(t, id); latest.Revision > 0 && id != "" {
		return latest
	}
	pick := Active(t)
	if id != "" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return wire.PlanCard{}
		}
		pick = parsed
	}
	latest := LatestCard(t, pick)
	if latest.Source == wire.PlanFromGoal || (latest.Source == wire.PlanFromSetup && latest.Seat != nil) {
		return latest
	}
	if id == "" {
		return LatestGoal(t, "")
	}
	return wire.PlanCard{}
}

// SetupDone reports whether a setup plan has every step it needs done.
func SetupDone(setup wire.PlanCard) bool {
	return !slices.ContainsFunc(setup.Steps, func(s wire.PlanStep) bool {
		return s.State != wire.PlanDone && s.State != wire.PlanOptional && s.State != wire.PlanSkipped
	})
}
