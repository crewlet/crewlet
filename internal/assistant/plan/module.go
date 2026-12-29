package plan

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// Module is what a plan reads of the module a connection is to.
type Module struct {
	Name  string `json:"name"`
	Title string `json:"title"`

	// Product is the one of the module's products it is to, empty for the module itself.
	Product string `json:"product"`

	// Announce is what a person does at the vendor for its events to arrive,
	// once the connection is made.
	Announce []setup.Step `json:"announce"`

	// CanBe is what the company has not made the app that it could be ([usesStep]).
	CanBe []config.Use `json:"can_be"`
}

// SeatModule is what a plan reads of one agent's own setup at a module.
type SeatModule struct {
	// Steps is what a person does at the vendor before the agent's form, and
	// Announce for the agent's own events to arrive, once it is on.
	Steps    []setup.Step `json:"steps"`
	Announce []setup.Step `json:"announce"`
}

// Name is what the integration is called: its own name as people say it, or for
// a connection to a module the module's.
func (s Setup) Name() string {
	if s.Module != nil {
		return module.ConnectionName(s.Module.Title, module.Ref{Installed: s.Module.Name, Product: s.Module.Product}, s.Kind)
	}
	return Name(s.Kind)
}

// worded is s, a connection to a module, with every place its words leave for an
// answer filled by what the form holds. The page fills them as they are typed; a
// plan is read beside no form, so what nobody answered yet goes by what the form
// calls it.
func (s Setup) worded() Setup {
	m := *s.Module
	s.Prepare, m.Announce = filledIn(s.Prepare, s.Requirements), filledIn(m.Announce, s.Requirements)
	s.Module, s.Requirements = &m, helped(s.Requirements)
	s.Seats = slices.Clone(s.Seats)
	for i := range s.Seats {
		seat := &s.Seats[i]
		if seat.Module != nil {
			seat.Module = &SeatModule{Steps: filledIn(seat.Module.Steps, seat.Requirements),
				Announce: filledIn(seat.Module.Announce, seat.Requirements)}
			seat.Requirements = helped(seat.Requirements)
		}
	}
	return s
}

// filledIn are steps with their words filled from form.
func filledIn(steps []setup.Step, form []setup.Requirement) []setup.Step {
	out := slices.Clone(steps)
	for i := range out {
		out[i].Text = filled(out[i].Text, form)
	}
	return out
}

// helped is form with the help under each box filled from the form.
func helped(form []setup.Requirement) []setup.Requirement {
	out := slices.Clone(form)
	for i := range out {
		out[i].Hint = filled(out[i].Hint, form)
	}
	return out
}

// filled is text with each place filled by what form holds there: a box's answer
// or its default, or what else the choice made in it stands for. ITS LINKS ARE THE
// FORM'S TO OPEN: a plan shows the words alone, so nobody follows one from here.
func filled(text vendortext.Text, form []setup.Requirement) vendortext.Text {
	return module.Words(text, func(place string, _ bool) (string, bool) {
		field, further, _ := strings.Cut(place, ".")
		i := slices.IndexFunc(form, func(r setup.Requirement) bool { return r.Field == field })
		if i < 0 {
			return "", false
		}
		r, held := form[i], ""
		switch {
		case r.Kind == setup.KindSecret:
		case setup.IsReference(r.Stored):
			held = r.Effective
		default:
			held = cmp.Or(strings.TrimSpace(r.Stored), r.Default)
		}
		if further != "" {
			chosen := held
			held = ""
			for _, c := range r.Choices {
				if c.Value == chosen {
					held = c.With[further]
				}
			}
		}
		return cmp.Or(held, "the "+r.Noun()), true
	})
}

// moduleGuide is the guide a plan takes a connection to a module through. The
// module's file says what is done at the vendor and what the form asks, never
// in what order: first what its boxes are filled with, then the boxes, then the
// sign-in, which goes out as the app that was saved, then what the vendor needs of
// Crewlet, which there is once the connection is made, and the agents last.
func moduleGuide(s Setup) []setup.Step {
	guide := first(s.Prepare)
	for _, at := range s.Module.atVendor(vendorStep, "Prepare the connection", besides(s.Prepare)) {
		at.Yields = TakesFile(s.Requirements)
		guide = append(guide, at)
	}
	form, signIn := setup.Step{ID: "form"}, []setup.Step(nil)
	for _, r := range s.Requirements {
		switch {
		case r.Kind == setup.KindRedirect:
			guide = append(guide, setup.Step{ID: "redirect", Asks: []string{r.Field}})
		case !toFill(r, s.Requirements):
		case r.Kind == setup.KindConsent:
			signIn = append(signIn, setup.Step{ID: "sign-in", Asks: []string{r.Field}})
		default:
			form.Asks = append(form.Asks, r.Field)
		}
	}
	if len(form.Asks) == 0 {
		// NOTHING TO FILL IN: which module it is, the one thing its form writes
		// unasked, makes the connection.
		form.Title = "Connect " + s.Name()
		for _, r := range s.Requirements {
			if r.Hidden {
				form.Asks = append(form.Asks, r.Field)
			}
		}
	}
	guide = append(append(guide, form), signIn...)
	guide = append(guide, s.Module.atVendor(eventsStep, "Let its events reach Crewlet", s.Module.Announce)...)
	return append(guide, setup.Step{ID: AgentsOnStep, Title: "Turn agents on", Where: setup.Here, PerAgent: true,
		Text: vendortext.Plain("Choose on the Agents tab who uses it."), Optional: len(s.Seats) == 0})
}

// toFill reports a box of a module's form that somebody has to fill. ONE WITH A
// DEFAULT IS NO STEP: the default holds, and the form shows it beside the rest.
func toFill(r setup.Requirement, all []setup.Requirement) bool {
	return r.Required && asked(r, all)
}

// A module's own steps in a guide: what its file has done at the vendor before a
// form is filled, and once there is something for the vendor to send events to.
const (
	vendorStep = "setup"
	eventsStep = "events"
)

// first are the steps of a form's guide that connect something else, which a product of a
// module rests on, and besides the ones that the module's file has.
func first(guide []setup.Step) []setup.Step {
	return slices.DeleteFunc(slices.Clone(guide), func(g setup.Step) bool { return g.Needs == "" })
}

func besides(guide []setup.Step) []setup.Step {
	return slices.DeleteFunc(slices.Clone(guide), func(g setup.Step) bool { return g.Needs != "" })
}

// atVendor is what a module's file has done at its vendor in one go, called title, or
// none where the file has nothing done there. ONE STEP, HOWEVER MANY SENTENCES: they
// are said of one page after the other, so whoever takes them, a run in the person's
// browser included, goes on where the last one left off.
func (m *Module) atVendor(id, title string, words []setup.Step) []setup.Step {
	if len(words) == 0 {
		return nil
	}
	return []setup.Step{{ID: id, Title: title, Where: m.Title}}
}

// words are the steps of a module's file that the guide's step takes, none for a
// step of the engine's own.
func (s Setup) words(step string) []setup.Step {
	switch {
	case s.Module == nil:
		return nil
	case step == vendorStep:
		return besides(s.Prepare)
	case step == eventsStep:
		return s.Module.Announce
	}
	return nil
}

// announced reports whether step is the one the vendor's events wait for: nothing
// the setup answers says whether it was taken, a later step done included.
func (s Setup) announced(step string) bool { return s.Module != nil && step == eventsStep }

// UsesStep is the step a module's plan ends with ([usesStep]).
const UsesStep = "uses"

// usesStep ends the plan of an app that could be the company's chat, its work tracker or its
// knowledge base with the one question of which it is to be: optional, since connecting an app
// moves none of them. False where nothing is left to choose, and on the plan of one agent's
// access, which is about that agent.
func usesStep(in Input, name string) (step, bool) {
	if in.Setup.Module == nil || in.Seat != nil || len(in.Setup.Module.CanBe) == 0 {
		return step{}, false
	}
	jobs := make([]string, len(in.Setup.Module.CanBe))
	for i, use := range in.Setup.Module.CanBe {
		jobs[i] = use.As
	}
	s := step{PlanStep: wire.PlanStep{ID: UsesStep, Kind: wire.PlanCrewlet, Where: setup.Here,
		Title: "Choose what your company uses " + name + " for",
		Text:  "It can be your company's " + either(jobs) + ". Nothing changes until you choose."}}
	if in.Settings.Href != "" {
		s.Open = &in.Settings
	}
	return s, true
}

// askUses is what the model is told of [usesStep] once every step before it is done, and ""
// on a plan without it or one that was stopped: the choices, and the settings that make them.
func askUses(card wire.PlanCard) string {
	s, ok := Step(card, UsesStep)
	if !ok || card.Stopped || s.State != wire.PlanOptional || !SetupDone(card) {
		return ""
	}
	return "Every step the plan needs is done, and one question is left: “" + s.Title + "”. " + s.Text +
		" Ask it now, once and as one question, with leaving everything as it is among its " +
		"options. For what they choose, propose PATCH /config with its setting (tracker.backend, " +
		"knowledge.backend, chat.backend) as " + strconv.Quote(card.Kind) + "."
}

// either is words as a sentence offers them: "a", "a or b", "a, b or c".
func either(words []string) string {
	last := len(words) - 1
	if last == 0 {
		return words[0]
	}
	return strings.Join(words[:last], ", ") + " or " + words[last]
}

// sentences are what words say, and linksOf the pages they link.
func sentences(words []setup.Step) []string {
	var out []string
	for _, w := range words {
		out = append(out, w.Text.String())
	}
	return out
}

func linksOf(words []setup.Step) []string {
	var out []string
	for _, w := range words {
		out = append(out, w.Text.URLs()...)
	}
	return out
}

// TakesFile is the box of form that a file made at the vendor goes to: the one
// secret somebody has to fill that comes as a file, "" for none or several, where
// nothing says which one a download is.
func TakesFile(form []setup.Requirement) string {
	field := ""
	for _, r := range form {
		if toFill(r, form) && r.Kind == setup.KindSecret && r.Shape.Accept() != "" {
			if field != "" {
				return ""
			}
			field = r.Field
		}
	}
	return field
}

// address is the address of Crewlet's own a person gives the vendor, to copy;
// none where this deployment has no public one.
func address(url string) []wire.PlanCopy {
	if url == "" {
		return nil
	}
	return []wire.PlanCopy{{Label: "Address", Value: url}}
}

// ownSteps are what the goal's agent needs of its own at a module: before it is
// on, what is done at the vendor and each box of its form that has to be filled,
// whose save turns it on too; and after, what its own events wait for.
func ownSteps(in Input) (before, after []step) {
	i := slices.IndexFunc(in.Setup.Seats, func(s Seat) bool { return s.Handle == in.Seat.Handle })
	if in.Setup.Module == nil || i < 0 || in.Setup.Seats[i].Module == nil {
		return nil, nil
	}
	own := in.Setup.Seats[i]
	form, row := in.Page, in.Page
	if in.AgentForm != nil {
		form = in.AgentForm(own.Handle, in.Seat.Name)
	}
	if in.Agent != nil {
		row = in.Agent(own.Handle, in.Seat.Name)
	}
	who := in.Seat.Name
	for _, g := range in.Setup.Module.atVendor(vendorStep, "Prepare "+who, own.Module.Steps) {
		s := ownStep(in, g, own.Module.Steps, &form)
		if field := TakesFile(own.Requirements); field != "" && s.Browser != nil {
			s.Browser.Upload, s.Browser.Field, s.Browser.Seat = ownStepID(*in.Seat, field), field, own.Handle
		}
		s.guided = true
		before = append(before, s)
	}
	for _, r := range own.Requirements {
		if !toFill(r, own.Requirements) {
			continue
		}
		s := fieldStep(in, r)
		s.ID, s.Title, s.Open = ownStepID(*in.Seat, r.Field), r.Label+" for "+who, &form
		before = append(before, s)
	}
	for _, g := range in.Setup.Module.atVendor(eventsStep, "Let "+who+"'s events reach Crewlet", own.Module.Announce) {
		s := ownStep(in, g, own.Module.Announce, &row)
		s.Open, s.Copy = &row, address(own.PublicURL)
		after = append(after, s)
	}
	return before, after
}

// ownStep is g as the goal's agent takes it: worked at the page its words link, with
// the page of Crewlet's that shows them all where that one is not enough.
func ownStep(in Input, g setup.Step, words []setup.Step, shown *wire.Link) step {
	links := linksOf(words)
	s := step{PlanStep: wire.PlanStep{ID: ownStepID(*in.Seat, g.ID), Title: g.Title, Says: sentences(words),
		Where: g.Where, Kind: wire.PlanOutside, Outside: pageOf(in, in.Setup.Kind, links)}, required: true}
	s.Browser = BrowserOf(in.Vendors, s.Outside, "")
	if s.Outside == nil || len(links) > 1 {
		s.Open = shown
	}
	return s
}
