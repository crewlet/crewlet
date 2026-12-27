package plan

import (
	"cmp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// Module is what a plan reads of the module a connection is to.
type Module struct {
	Name  string `json:"name"`
	Title string `json:"title"`

	// Announce is what a person does at the vendor for its events to arrive,
	// once the connection is made.
	Announce []setup.Step `json:"announce"`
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
		return module.ConnectionName(s.Module.Title, s.Module.Name, s.Kind)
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
// in what order: first what its boxes are filled with, then the boxes, then what
// the vendor needs of Crewlet, which there is once the connection is made, and
// the agents last.
func moduleGuide(s Setup) []setup.Step {
	guide := atVendorOf(s.Module, s.Prepare)
	form := setup.Step{ID: "form"}
	for _, r := range s.Requirements {
		if toFill(r, s.Requirements) {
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
	guide = append(guide, form)
	guide = append(guide, atVendorOf(s.Module, s.Module.Announce)...)
	return append(guide, setup.Step{ID: AgentsOnStep, Title: "Turn agents on", Where: setup.Here, PerAgent: true,
		Text: vendortext.Plain("Choose on the Agents tab who uses it."), Optional: len(s.Seats) == 0})
}

// toFill reports a box of a module's form that somebody has to fill. ONE WITH A
// DEFAULT IS NO STEP: the default holds, and the form shows it beside the rest.
func toFill(r setup.Requirement, all []setup.Requirement) bool {
	return r.Required && asked(r, all)
}

// atVendorOf are steps of a module's file, each at the vendor: the file has no
// other place to send anybody.
func atVendorOf(m *Module, steps []setup.Step) []setup.Step {
	out := slices.Clone(steps)
	for i := range out {
		out[i].Where = m.Title
	}
	return out
}

// announced reports whether step is one the vendor's events wait for: nothing
// the setup answers says whether it was taken, a later step done included.
func (s Setup) announced(step string) bool {
	return s.Module != nil && slices.ContainsFunc(s.Module.Announce, func(g setup.Step) bool { return g.ID == step })
}

// authored reports whether step of the guide is one a module's file words. BY WHERE THE
// STEP CAME FROM, never by the place it names: that is the module's title, which its
// author chose too.
func (s Setup) authored(step string) bool {
	return s.announced(step) ||
		s.Module != nil && slices.ContainsFunc(s.Prepare, func(g setup.Step) bool { return g.ID == step })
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
	for _, g := range atVendorOf(in.Setup.Module, own.Module.Steps) {
		before = append(before, step{PlanStep: wire.PlanStep{ID: ownStepID(*in.Seat, g.ID), Title: titleOf(g),
			Authored: true, Where: g.Where, Kind: wire.PlanOutside, Open: &form}, required: true, guided: true})
	}
	for _, r := range own.Requirements {
		if !toFill(r, own.Requirements) {
			continue
		}
		s := fieldStep(in, r, in.Setup.Name())
		s.ID, s.Title, s.Open = ownStepID(*in.Seat, r.Field), r.Label+" for "+in.Seat.Name, &form
		before = append(before, s)
	}
	for _, g := range atVendorOf(in.Setup.Module, own.Module.Announce) {
		after = append(after, step{PlanStep: wire.PlanStep{ID: ownStepID(*in.Seat, g.ID), Title: titleOf(g),
			Authored: true, Where: g.Where, Kind: wire.PlanOutside, Copy: address(own.PublicURL), Open: &row}, required: true})
	}
	return before, after
}
