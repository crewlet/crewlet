package placement

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/coord"
)

// What the seats of these cases need and their nodes lack.
var (
	docker = CellThing.Named("container")
	direct = CellThing.Named("direct")
	claude = ProgramThing.Named("claude")
	codex  = ProgramThing.Named("codex")
	npx    = ProgramThing.Named("npx")
	signed = SignInThing.Named("coder")
	spare  = SignInThing.Named("spare")

	// coder works on either of two models, which run alike.
	coder = Needs{Work: [][]Way{{{In: []Thing{docker, claude}, SignIn: signed}, {In: []Thing{docker, claude}, SignIn: spare}}},
		Tools: []Thing{npx}}

	// either works on a plan beside the engine or on a key in a container, as an LLM fleet's members do.
	either = Needs{Work: [][]Way{{{In: []Thing{direct}, SignIn: signed}, {In: []Thing{docker}, SignIn: spare}}}}

	// calls goes on from codex to claude where it is not signed in, and not where codex is not there.
	calls = Needs{Work: [][]Way{{{In: []Thing{codex}, SignIn: signed}, {In: []Thing{codex, claude}, SignIn: spare}}}}
)

// A NODE SERVES A SEAT AS WELL AS THE WORST OF WHAT IT LACKS LETS IT: what the work runs in
// comes before a sign-in, and that before a tool server's program. ONE WAY OF DOING A PART OF THE
// WORK IS ENOUGH, AND ONLY A WHOLE ONE: the program of one model and the sign-in of another are
// none. What the seat does not need weighs nothing.
//
// Mutations: judge a tool's program like the work's; want every way; count what two ways have
// between them; take a part with no way for one that goes none; go by the best part, or the first;
// leave the seat's placement out.
func TestANodeServesASeatAsTheWorstOfWhatItLacksLets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		needs Needs
		lacks []Thing
		want  Fit
	}{
		{"everything is there", coder, nil, Whole},
		{"what the seat doesn't need is missing", coder, []Thing{ProgramThing.Named("uvx"), CellThing.Named("direct")}, Whole},
		{"a seat that needs nothing", Needs{}, []Thing{docker, claude, npx, signed}, Whole},
		{"a tool server's program is missing", coder, []Thing{npx}, Short},
		{"one sign-in of two", coder, []Thing{signed}, Whole},
		{"both sign-ins, and a tool server's program", coder, []Thing{npx, signed, spare}, Unsigned},
		{"one way's cell", either, []Thing{docker}, Whole},
		{"one way's cell, and another's sign-in", either, []Thing{docker, signed}, Unsigned},
		{"both ways' cells", either, []Thing{docker, direct}, Unfit},
		{"the sign-in of one phase's model of two", Needs{Work: [][]Way{{{SignIn: spare}}, {{SignIn: signed}}}}, []Thing{signed}, Unsigned},
		{"the sign-in of the other", Needs{Work: [][]Way{{{SignIn: spare}}, {{SignIn: signed}}}}, []Thing{spare}, Unsigned},
		{"the program of one phase, and the sign-in of another", Needs{Work: [][]Way{{{SignIn: spare}}, {{In: []Thing{codex}}}}},
			[]Thing{spare, codex}, Unfit},
		{"a part that goes no way", Needs{Work: [][]Way{{}}}, []Thing{signed}, Whole},
		{"a model that the agent signs in itself", Needs{Work: [][]Way{{{In: []Thing{claude}}}}}, []Thing{signed, spare}, Whole},
		{"the cell", coder, []Thing{docker}, Unfit},
		{"one of the two that its work runs in, and a sign-in", coder, []Thing{signed, spare, claude}, Unfit},
	} {
		if got := (NodeProfile{ID: "n1", Lacks: tc.lacks}).Fit(Seat{Handle: "x", Needs: tc.needs}); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := (NodeProfile{ID: "n1"}).Fit(Seat{Handle: "x", Placement: SeatPlacement{Node: "n2"}}); got != Unfit {
		t.Errorf("a node that the seat's placement leaves out serves it as %v", got)
	}
}

// WHAT IS MISSING IS SAID BY NAME, for a person to put there, and no more than that: of a part
// of the work nothing where one way goes, and else what would do, which is never another way's too.
//
// And of that, WHAT KEEPS THE SEAT FROM THE MACHINE is what its work runs in, else the sign-ins: one who
// installs a tool server's program because the seat runs nowhere would see it go on so.
//
// Mutations: name what another way misses beside the one that goes; name a way that misses more than
// another does, or runs nowhere beside one that only isn't signed in; name what the seat does not
// need; say one twice; say that a tool keeps it away, or a sign-in beside a cell.
func TestWhatASeatMissesIsNamed(t *testing.T) {
	t.Parallel()
	twice := Needs{Work: [][]Way{{{In: []Thing{npx}}}}, Tools: []Thing{npx}}
	for _, tc := range []struct {
		needs  Needs
		lacks  []Thing
		want   []Thing
		keptBy []Thing
	}{
		{coder, nil, nil, nil},
		{coder, []Thing{ProgramThing.Named("uvx"), signed}, nil, nil},
		{coder, []Thing{npx}, []Thing{npx}, nil},
		{coder, []Thing{npx, spare, signed}, []Thing{signed, spare, npx}, []Thing{signed, spare}},
		{coder, []Thing{npx, spare, signed, docker, claude}, []Thing{docker, claude, signed, spare, npx}, []Thing{docker, claude}},
		{twice, []Thing{npx}, []Thing{npx}, []Thing{npx}},
		{either, []Thing{docker}, nil, nil},
		{either, []Thing{docker, signed}, []Thing{signed}, []Thing{signed}},
		{either, []Thing{docker, direct, signed}, []Thing{docker, direct, signed}, []Thing{docker, direct}},
		{calls, []Thing{codex, claude}, []Thing{codex}, []Thing{codex}},
		{calls, []Thing{codex, signed}, []Thing{codex}, []Thing{codex}},
		{calls, []Thing{claude, signed}, []Thing{signed}, []Thing{signed}},
	} {
		if got := tc.needs.Missing(tc.lacks); !slices.Equal(got, tc.want) {
			t.Errorf("of %v it misses %v, want %v", tc.lacks, got, tc.want)
		}
		if got := tc.needs.KeptBy(tc.lacks); !slices.Equal(got, tc.keptBy) {
			t.Errorf("%v keeps it away by %v, want %v", tc.lacks, got, tc.keptBy)
		}
	}
}

// A ROW SAYS FIRST WHAT KEEPS A SEAT AWAY, AND NO MORE THAN IT HAS ROOM FOR: with every tool's
// program of a large company missing, the container cell and the sign-ins are still said. Two
// readings of one machine are the same row, however the company lists its seats.
//
// Mutations: list them as the seats come; cut nothing; count a name by its own bytes; ask of one thing again;
// list only what some seat misses, or a sign-in that is no node's part.
func TestARowSaysFirstWhatKeepsASeatAway(t *testing.T) {
	t.Parallel()
	nothing := func(Thing) bool { return false }
	const tools = 300
	many := Seat{Handle: "many"}
	for i := range tools {
		many.Needs.Tools = append(many.Needs.Tools, ProgramThing.Named(fmt.Sprintf("tool-%03d", i)))
	}
	seats := []Seat{many, {Handle: "x", Needs: coder}, {Handle: "y", Needs: coder}}
	got := Lacking(seats, nothing)
	if len(got) < 5 || !slices.Equal(got[:5], []Thing{docker, claude, signed, spare, npx}) {
		t.Errorf("of %d things a machine lacks, its row says %d: %v", tools+5, len(got), got)
	}
	// The list's two brackets, and no comma behind the last.
	const most = MaxLacksBytes + 1
	if size := rowBytes(t, got); size > most || size <= most-len(`"program:tool-000",`) {
		t.Errorf("what it says takes %d bytes of the row, want as many of the things as %d has room for", size, most)
	}
	slices.Reverse(seats)
	if again := Lacking(seats, nothing); !slices.Equal(again, got) {
		t.Errorf("with the seats the other way round it says %v, and %v before", again, got)
	}

	var long Way
	for i := range 20 {
		long.In = append(long.In, ProgramThing.Named(fmt.Sprintf("%02d-%s", i, strings.Repeat(`"`, 200))))
	}
	said := Lacking([]Seat{{Handle: "long", Needs: Needs{Work: [][]Way{{long}}}}}, nothing)
	if size := rowBytes(t, said); len(said) == 0 || size > most {
		t.Errorf("of names of 200 quotes it says %d, in %d bytes of the row; want some, in at most %d", len(said), size, most)
	}

	// What another way stands in for is said too, for whoever asks which way goes here.
	if got := Lacking([]Seat{{Needs: either}}, func(t Thing) bool { return t != docker }); !slices.Equal(got, []Thing{docker}) {
		t.Errorf("a machine without containers, for a seat that works without one, lacks %v", got)
	}

	asked := map[Thing]int{}
	if got := Lacking(seats, func(t Thing) bool { asked[t]++; return t != npx }); !slices.Equal(got, []Thing{npx}) {
		t.Errorf("a machine without npx lacks %v", got)
	}
	if often := slices.Max(slices.Collect(maps.Values(asked))); len(asked) != tools+5 || often != 1 {
		t.Errorf("it is asked of %d things, one of them %d times", len(asked), often)
	}
}

// rowBytes is how many bytes of a row things takes.
func rowBytes(t *testing.T, things []Thing) int {
	t.Helper()
	raw, err := coord.EncodeLeaseRecord(things)
	if err != nil {
		t.Fatal(err)
	}
	return len(raw)
}

// WHAT A PEER'S ROW SAYS IT LACKS IS READ NAME BY NAME, and a row that says it in no way this
// build reads lacks nothing: it is dealt seats as every node is, rather than none for good.
//
// Mutations: read a list that is no list as everything missing; drop a list for one entry of it.
func TestWhatANodeLacksReadsOffItsRow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		raw  string
		want []Thing
	}{
		"a list":               {`{"seats_lack": ["cell:container", "program:npx"]}`, []Thing{docker, npx}},
		"one that is no name":  {`{"seats_lack": ["cell:container", 7, null]}`, []Thing{docker}},
		"a later build's kind": {`{"seats_lack": ["gpu:any"]}`, []Thing{"gpu:any"}},
		"a name":               {`{"seats_lack": "cell:container"}`, nil},
		"nothing":              {`{}`, nil},
	} {
		var meta map[string]any
		if err := json.Unmarshal([]byte(tc.raw), &meta); err != nil {
			t.Fatal(err)
		}
		if got := FromMeta("n1", meta).Lacks; !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	later := FromMeta("n1", map[string]any{LacksKey: []any{"gpu:any"}})
	if got := later.Fit(Seat{Handle: "x", Needs: coder}); got != Whole {
		t.Errorf("a node that lacks what only a later build knows serves the seat as %v", got)
	}
}

// A THING READS BACK as what it was named, whatever is in the name: a tool server may start
// with a path, and a path may hold a colon.
func TestAThingReadsBackAsItWasNamed(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"claude", "/opt/tools/run:me", ""} {
		for _, kind := range thingKinds {
			if got := kind.Named(name); got.Kind() != kind || got.Name() != name || !got.Kind().Valid() {
				t.Errorf("%q of kind %q reads back as %q of kind %q", name, kind, got.Name(), got.Kind())
			}
		}
	}
	if Thing("gpu:any").Kind().Valid() {
		t.Error("a kind of a later build's is taken for one of this build's")
	}
}
