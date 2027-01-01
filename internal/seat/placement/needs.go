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
	// Runs are the cells and programs its work runs in. A node without one of them cannot
	// run it.
	Runs []Thing

	// SignIns are the sign-ins its models use, in groups of which a node needs one each: the
	// entries that one of its calls may go on to, whichever of them answers. On a node without,
	// every turn of that work is refused.
	SignIns [][]Thing

	// Tools are the programs its tool servers start with. It works without one, with fewer
	// tools.
	Tools []Thing
}

// Equal reports whether n and o are the same needs, as one company works them out twice.
func (n Needs) Equal(o Needs) bool {
	return slices.Equal(n.Runs, o.Runs) && slices.EqualFunc(n.SignIns, o.SignIns, slices.Equal) && slices.Equal(n.Tools, o.Tools)
}

// Fit is how well a node serves a seat, the less the better.
type Fit uint8

const (
	// Whole is a node with everything the seat is set up with.
	Whole Fit = iota

	// Short is one without a program that a tool server of the seat's starts with.
	Short

	// Unsigned is one where nothing signs in a model the seat's work needs. It KEEPS a seat
	// it holds, which may be nobody's to serve better, and takes one only where no node is
	// signed in for it ([Plan.homes]).
	Unsigned

	// Unfit is one that cannot run the seat: the seat's placement leaves it out, or it has
	// not got a cell or a program the seat's work runs in.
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

// fit is how well a machine without lacks meets the needs.
func (n Needs) fit(lacks []Thing) Fit {
	switch {
	case len(lacks) == 0:
		return Whole
	case len(among(n.Runs, lacks)) > 0:
		return Unfit
	case len(n.unsigned(lacks)) > 0:
		return Unsigned
	case len(among(n.Tools, lacks)) > 0:
		return Short
	}
	return Whole
}

// hasNone reports whether a machine without lacks has none of group, which names something.
func hasNone(group, lacks []Thing) bool {
	return len(group) > 0 && !slices.ContainsFunc(group, func(t Thing) bool { return !slices.Contains(lacks, t) })
}

// Missing is what of the needs a machine without lacks has not got, what matters most first:
// every sign-in of a group it has none of, and none of a group it has one of.
func (n Needs) Missing(lacks []Thing) []Thing {
	return inOrder(among(n.Runs, lacks), n.unsigned(lacks), among(n.Tools, lacks))
}

// KeptBy is the part of it that keeps the seat from that machine: what its work runs in, else the
// sign-ins. What only leaves it short of a tool is none.
func (n Needs) KeptBy(lacks []Thing) []Thing {
	if runs := among(n.Runs, lacks); len(runs) > 0 {
		return inOrder(runs)
	}
	return inOrder(n.unsigned(lacks))
}

// unsigned is every sign-in of the groups that a machine without lacks has none of.
func (n Needs) unsigned(lacks []Thing) (out []Thing) {
	for _, group := range n.SignIns {
		if hasNone(group, lacks) {
			out = append(out, group...)
		}
	}
	return out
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
// WHAT KEEPS A SEAT AWAY COMES FIRST, then the sign-ins, and then what only leaves a seat short of
// a tool: a row has room for so many, and one that is cut counts as there.
func Lacking(seats []Seat, has func(Thing) bool) []Thing {
	var runs, signIns, tools []Thing
	for _, s := range seats {
		runs, tools = append(runs, s.Needs.Runs...), append(tools, s.Needs.Tools...)
		signIns = append(signIns, slices.Concat(s.Needs.SignIns...)...)
	}
	out := slices.DeleteFunc(inOrder(runs, signIns, tools), has)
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
