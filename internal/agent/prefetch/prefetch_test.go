package prefetch_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/worklet"
)

// ── the fixture ──

func company(t *testing.T) (*org.Organization, *org.Role) {
	t.Helper()
	o := &org.Organization{Name: "Nimbus", Units: []*org.Unit{{
		Name: "Engineering", Lead: "lead",
		Roles: []*org.Role{
			{Name: "Tech Lead", DeclaredHandle: "lead"},
			{Name: "Ana Lind", DeclaredHandle: "ana", Kind: org.KindHuman},
		},
	}}}
	o.Normalize()
	return o, o.Role("lead")
}

// triageScaffold stands in for the guidance an integration's prompt wraps
// around a message before the executor sees it — the part of the task no
// relevance judgement may read.
const triageScaffold = "## Triage — decide BEFORE replying\n\"@PM open a ticket for @SWE\" → addressee = PM"

// theAsk is what the fixture turn was asked.
const theAsk = "fix the login redirect loop on staging"

func request(t *testing.T) prefetch.Request {
	t.Helper()
	o, seat := company(t)
	return prefetch.Request{
		Seat: seat, Org: o,
		Task: triageScaffold + "\n\n**Message:** " + theAsk,
		Ask:  prefetch.PlainAsk(theAsk),
		Senders: []prefetch.Subject{
			{ExternalID: "U1", Platform: "chat", Name: "Ana Ruiz"},
		},
	}
}

func fetch(t *testing.T, src prefetch.Sources, r prefetch.Request) prefetch.Blocks {
	t.Helper()
	return prefetch.New(src).Fetch(t.Context(), r)
}

// ── every block degrades, and most of them to nothing ──

// A NIL SOURCE IS A SUPPORTED CONFIGURATION, not a degraded one: a company
// with no Worklet tracker or no chat transport has exactly this, and a turn
// must still start.
func TestTheZeroSourcesRenderNothingAndDoNotPanic(t *testing.T) {
	t.Parallel()
	blocks := fetch(t, prefetch.Sources{}, request(t))
	if !blocks.Empty() {
		t.Fatalf("blocks = %+v, want all empty", blocks)
	}
}

func TestASeatlessRequestRendersNothing(t *testing.T) {
	t.Parallel()
	blocks := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Asks: &ownAsks{open: map[string]int{"ana": 1}}}, prefetch.Request{})
	if !blocks.Empty() {
		t.Fatalf("blocks = %+v, want all empty", blocks)
	}
}

// A SOURCE THAT RAISES COSTS ITS BLOCK, never the turn.
func TestEveryStoreFailureCostsOnlyItsOwnBlock(t *testing.T) {
	t.Parallel()
	r := request(t)
	r.Senders = append(r.Senders, prefetch.Subject{Handle: "ana", Name: "Ana Lind"})
	blocks := fetch(t, prefetch.Sources{Fleet: fleettime.New(nil, nil),
		Asks: failingAsks{},
		// A CHAT SURFACE THAT REFUSES is the same class of failure, and
		// on a trigger with no thread it must render nothing at all
		// rather than a hint: a seat woken by a webhook told its thread
		// could not be read goes looking for a thread that never
		// existed.
		Threads: &threads{refuse: true},
	}, r)
	if !blocks.Empty() {
		t.Fatalf("blocks = %+v, want all empty", blocks)
	}
}

// failingAsks is a tracker that cannot be read.
type failingAsks struct{}

func (failingAsks) OwnAsks(context.Context, string, string, int, time.Time) (worklet.OwnAsks, error) {
	return worklet.OwnAsks{}, errors.New("the tracker is unhappy")
}
