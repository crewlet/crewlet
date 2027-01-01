package placement

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/coord"
)

// Thing is something of a node's machine that a seat's work may need, as a presence row
// writes it: its [ThingKind], a colon and its name. One of a kind this build does not know is
// a later build's, which no seat it weighs needs.
type Thing string

// ThingKind is what sort of [Thing] one is.
type ThingKind string

const (
	// CellThing is a cell an executor's box is made in, by its `run_in`.
	CellThing ThingKind = "cell"

	// ProgramThing is a program the engine starts on its own host, found on its PATH: a
	// model's harness for a phase that runs there, or what a tool server starts with.
	ProgramThing ThingKind = "program"

	// BoxProgramThing is a harness that a run starts in a direct box, which has a login
	// shell's PATH ahead of the engine's: what the engine finds is there too, and more may be.
	BoxProgramThing ThingKind = "box-program"

	// SignInThing is what signs a `providers.llm` entry's harness in, by the entry's key.
	SignInThing ThingKind = "sign-in"
)

// thingKinds is the vocabulary.
var thingKinds = []ThingKind{CellThing, ProgramThing, BoxProgramThing, SignInThing}

// Valid reports whether k is a kind this build knows.
func (k ThingKind) Valid() bool { return slices.Contains(thingKinds, k) }

// Named is the thing of that kind called name.
func (k ThingKind) Named(name string) Thing { return Thing(string(k) + ":" + name) }

// Kind is what sort of thing t is.
func (t Thing) Kind() ThingKind {
	kind, _, _ := strings.Cut(string(t), ":")
	return ThingKind(kind)
}

// Name is what t is called among its kind.
func (t Thing) Name() string {
	_, name, _ := strings.Cut(string(t), ":")
	return name
}

// Needs is what a seat's work needs of the machine it runs on. Worked out from the company
// alone, so that every node weighs the seat alike. The zero value needs nothing.
type Needs struct {
	// Work is each part of its work by the ways it can be done, of which a node needs one: on
	// each member of an LLM fleet, or on a model and then on each that stands in for it. A part
	// with no way to do it needs nothing.
	Work [][]Way

	// Tools are the programs its tool servers start with. It works without one, with fewer
	// tools.
	Tools []Thing
}

// Way is all that one way of doing a part of a seat's work needs.
type Way struct {
	// In is the cell and the programs it runs in. A node without one of them cannot do it so.
	In []Thing

	// SignIn is what signs its model in, "" where that is not the node's part. On a node
	// without it, every turn done so is refused.
	SignIn Thing
}

// Equal reports whether n and o are the same needs, as one company works them out twice.
func (n Needs) Equal(o Needs) bool {
	same := func(a, b []Way) bool { return slices.EqualFunc(a, b, Way.Equal) }
	return slices.EqualFunc(n.Work, o.Work, same) && slices.Equal(n.Tools, o.Tools)
}

// Equal reports whether w and o need the same.
func (w Way) Equal(o Way) bool { return w.SignIn == o.SignIn && slices.Equal(w.In, o.In) }

// KeptBy is what of In a machine without lacks has not got, nothing where it can do the work so.
func (w Way) KeptBy(lacks []Thing) []Thing { return among(w.In, lacks) }

// missing is all that a machine without lacks has not got of what the way needs.
func (w Way) missing(lacks []Thing) []Thing {
	return among(append(slices.Clone(w.In), w.SignIn), lacks)
}

// fit is how well a machine without lacks does the work so.
func (w Way) fit(lacks []Thing) Fit {
	switch {
	case len(w.KeptBy(lacks)) > 0:
		return Unfit
	case slices.Contains(lacks, w.SignIn):
		return Unsigned
	}
	return Whole
}

// Fit is how well a node serves a seat, the less the better.
type Fit uint8

const (
	// Whole is a node with everything the seat is set up with.
	Whole Fit = iota

	// Short is one without a program that a tool server of the seat's starts with.
	Short

	// Unsigned is one where nothing signs in a model that a part of the seat's work could run on
	// there. It KEEPS a seat it holds, which may be nobody's to serve better, and takes one only
	// where no node is signed in for it ([Plan.homes]).
	Unsigned

	// Unfit is one that cannot run the seat: the seat's placement leaves it out, or a part of its
	// work runs there in none of the ways it can be done.
	Unfit
)

// Fit is how well n serves the seat by what its row says. THE ONE QUESTION everybody asks who
// says where an agent may run (the sweep, the fleet's page, the alarms, a node's removal): two
// that judged it apart would send an agent where the other says it cannot be.
func (n NodeProfile) Fit(s Seat) Fit {
	if !s.Placement.Matches(n.ID, n.Labels) {
		return Unfit
	}
	return s.Needs.fit(n.Lacks)
}

// fit is how well a machine without lacks meets the needs: as well as the part of the work it
// serves worst.
//
// A WAY COUNTS WHOLE. A machine with the program of one model and the sign-in of another can do
// the work on neither.
func (n Needs) fit(lacks []Thing) Fit {
	if len(lacks) == 0 {
		return Whole
	}
	fit := Whole
	if len(among(n.Tools, lacks)) > 0 {
		fit = Short
	}
	for _, part := range n.Work {
		fit = max(fit, served(part, lacks))
	}
	return fit
}

// served is how well a machine without lacks serves a part of the work: as the way that goes best
// there.
func served(part []Way, lacks []Thing) Fit {
	if len(part) == 0 {
		return Whole
	}
	best := Unfit
	for _, w := range part {
		best = min(best, w.fit(lacks))
	}
	return best
}

// nearest is the ways of a part that a machine without lacks comes closest to: of those that go best
// there, none that misses all that another does and more. What one of them misses is enough to put there.
func nearest(part []Way, lacks []Thing) []Way {
	best := served(part, lacks)
	return slices.DeleteFunc(slices.Clone(part), func(w Way) bool {
		all := w.missing(lacks)
		return w.fit(lacks) > best || slices.ContainsFunc(part, func(o Way) bool {
			less := o.missing(lacks)
			return len(less) < len(all) && len(among(less, all)) == len(less)
		})
	})
}

// Missing is what the seat misses on a machine without lacks, what matters most first: nothing of a
// part of its work that goes there one way, and of any other what each of the ways that come closest
// to it ([nearest]) does.
func (n Needs) Missing(lacks []Thing) []Thing {
	in, signIns := n.short(lacks)
	return inOrder(in, signIns, among(n.Tools, lacks))
}

// KeptBy is the part of it that keeps the seat from that machine: what its work runs in where a
// part of it runs in no way there, else what keeps one from being signed in. What only leaves it
// short of a tool is none.
func (n Needs) KeptBy(lacks []Thing) []Thing {
	in, signIns := n.short(lacks)
	if len(in) > 0 {
		return inOrder(in)
	}
	return inOrder(signIns)
}

// short is what the seat's work misses on a machine without lacks, of the ways that come closest to it:
// of what they run in, and of what signs them in.
func (n Needs) short(lacks []Thing) (in, signIns []Thing) {
	for _, part := range n.Work {
		for _, w := range nearest(part, lacks) {
			in, signIns = append(in, w.KeptBy(lacks)...), append(signIns, among([]Thing{w.SignIn}, lacks)...)
		}
	}
	return in, signIns
}

// gains is what the seat works with on a machine without there that one without here has not got: of a
// part of its work that goes better there, what the ways that go best there need, and its tools.
func (n Needs) gains(here, there []Thing) []Thing {
	var in, signIns []Thing
	for _, part := range n.Work {
		best := served(part, there)
		if best >= served(part, here) {
			continue
		}
		for _, w := range part {
			if w.fit(there) == best {
				in, signIns = append(in, w.KeptBy(here)...), append(signIns, among([]Thing{w.SignIn}, here)...)
			}
		}
	}
	tools := slices.DeleteFunc(among(n.Tools, here), func(t Thing) bool { return slices.Contains(there, t) })
	return inOrder(in, signIns, tools)
}

// among is those of things that lacks names.
func among(things, lacks []Thing) (out []Thing) {
	for _, t := range things {
		if slices.Contains(lacks, t) {
			out = append(out, t)
		}
	}
	return out
}

// inOrder is the lists one after the other, each by name, and everything once.
func inOrder(lists ...[]Thing) []Thing {
	var out []Thing
	seen := map[Thing]struct{}{}
	for _, list := range lists {
		for _, t := range slices.Sorted(slices.Values(list)) {
			if _, twice := seen[t]; !twice {
				seen[t] = struct{}{}
				out = append(out, t)
			}
		}
	}
	return out
}

// MaxLacksBytes is how many bytes of its row a node says what it lacks in, which
// [coord.MaxLeaseMetaBytes] counts in: room for some eighty models that nothing signs in.
const MaxLacksBytes = 2 << 10

// Lacking is what a machine lacks of what the seats need, as its row says it
// ([NodeProfile.Lacks]). has is asked once of each thing.
//
// EVERY WAY'S, also where the work goes another: a row says what the machine is without, and what
// comes of that for a seat is for whoever reads it ([Needs.Missing]).
//
// WHAT KEEPS A SEAT AWAY COMES FIRST, then the sign-ins, and then what only leaves a seat short of
// a tool: a row has room for so many, and one that is cut counts as there.
func Lacking(seats []Seat, has func(Thing) bool) []Thing {
	var in, signIns, tools []Thing
	for _, s := range seats {
		tools = append(tools, s.Needs.Tools...)
		for _, w := range slices.Concat(s.Needs.Work...) {
			if in = append(in, w.In...); w.SignIn != "" {
				signIns = append(signIns, w.SignIn)
			}
		}
	}
	out := slices.DeleteFunc(inOrder(in, signIns, tools), has)
	kept, bytes := 0, 0
	for _, t := range out {
		// As the store writes it, which can take six bytes for one.
		raw, err := coord.EncodeLeaseRecord(t)
		if bytes += len(raw) + len(","); err != nil || bytes > MaxLacksBytes {
			break
		}
		kept++
	}
	return slices.Clip(out[:kept])
}

// lacksFromMeta is what a row says its node lacks. Anything that is no list of names is nothing
// said, and a node that says nothing lacks nothing: it is dealt seats as every node is, and one
// it then cannot start falls to another ([NodeProfile.Failed]).
func lacksFromMeta(raw any) []Thing {
	switch v := raw.(type) {
	case []Thing:
		return slices.Clone(v)
	case []any:
		out := make([]Thing, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, Thing(s))
			}
		}
		return slices.Clip(out)
	}
	return nil
}
