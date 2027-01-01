package prefetch_test

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/worklet"
)

// ownAsks answers a seat's open asks to each person from a fixed set, and
// records whom it was asked about. words is the title and the question of each,
// "" for ordinary ones.
type ownAsks struct {
	mu    sync.Mutex
	open  map[string]int
	words string
	asked []string
	at    []time.Time
}

func (o *ownAsks) OwnAsks(_ context.Context, asker, person string, limit int,
	now time.Time) (worklet.OwnAsks, error) {
	o.mu.Lock()
	o.asked, o.at = append(o.asked, asker+"->"+person), append(o.at, now)
	o.mu.Unlock()
	n := o.open[person]
	out := worklet.OwnAsks{Asks: []worklet.OwnAskRow{}, Total: worklet.ClaimTotal{Total: n}}
	for i := range min(n, limit) {
		key := fmt.Sprintf("ACME-%d", i+1)
		out.Asks = append(out.Asks, worklet.OwnAskRow{
			TaskRow: worklet.TaskRow{ID: "id-" + key, Key: key, Title: cmp.Or(o.words, "Ship the release")},
			Comment: fmt.Sprintf("c-%d", i+1), AskedOf: person,
			AskedAt:  time.Now().Add(-50 * time.Hour),
			Question: cmp.Or(o.words, "Merge the backend pull request now?"),
			Withdraw: fmt.Sprintf("withdraw_ask(item: %q, ask: \"c-%d\", reason: \"…\")", key, i+1),
		})
	}
	return out, nil
}

// A TURN WITH A PERSON LISTS THE SEAT'S OPEN ASKS TO THEM (ADR-0124): each with
// its item, its question, its age and the call that withdraws it, for the
// people among the turn's senders, never an agent colleague or a sender the
// roster does not hold, a colleague's namesake included, at most
// [prefetch.MaxOpenAsksListed] across the turn with the rest counted.
//
// Mutation: drop the human-seat filter and the block reads the agent's asks
// too; drop the cap and the block lists all twelve.
func TestATurnWithAPersonListsTheSeatsOpenAsksToThem(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Units: []*org.Unit{{
		Name: "Engineering", Lead: "lead",
		Roles: []*org.Role{
			{Name: "Tech Lead", DeclaredHandle: "lead"},
			{Name: "Quality", DeclaredHandle: "qa"},
			{Name: "Ana Lind", DeclaredHandle: "ana", Kind: org.KindHuman},
			{Name: "Bo Reyes", DeclaredHandle: "bo", Kind: org.KindHuman},
			{Name: "Cy Novak", DeclaredHandle: "cy", Kind: org.KindHuman},
		},
	}}}
	o.Normalize()
	asks := &ownAsks{open: map[string]int{"ana": 12, "bo": 1, "qa": 4, "cy": 2}}
	r := prefetch.Request{Seat: o.Role("lead"), Org: o,
		Boundary: provenance.NewBoundary(),
		Senders: []prefetch.Subject{
			{Handle: "ana", Name: "Ana Lind"}, {Handle: "qa", Name: "Quality"},
			{Handle: "ana", Name: "Ana Lind"}, {ExternalID: "U9", Platform: "chat", Name: "Cy Novak"},
			{Handle: "bo", Name: "Bo Reyes"},
		}}
	got := fetch(t, prefetch.Sources{Asks: asks, Fleet: fleettime.New(nil, nil)}, r).OpenAsks

	if strings.Join(asks.asked, ",") != "lead->ana,lead->bo" {
		t.Errorf("read the asks to %v, want the two people once each", asks.asked)
	}
	for _, want := range []string{"These questions you asked still wait on the people in this turn.",
		"Withdraw one with `withdraw_ask` as soon as what you are told now settles it", "To Ana Lind (ana), 12 open:",
		`ACME-1 "Ship the release": "Merge the backend pull request now?"`, "(2 days ago)",
		`withdraw_ask(item: "ACME-1", ask: "c-1"`, "- and 2 more: list them with list_work_items(" +
			`asked_by: "lead", asked_of: "ana")`, "To Bo Reyes (bo), 1 open:", "- and 1 more"} {
		if !strings.Contains(got, want) {
			t.Errorf("the block lacks %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "Withdraw with"); n != prefetch.MaxOpenAsksListed {
		t.Errorf("the block lists %d asks, want the cap of %d", n, prefetch.MaxOpenAsksListed)
	}
	if strings.Contains(got, "Quality") {
		t.Errorf("the block names an agent colleague's asks:\n%s", got)
	}
	none := fetch(t, prefetch.Sources{Asks: &ownAsks{open: map[string]int{}}, Fleet: fleettime.New(nil, nil)},
		r).OpenAsks
	if none != "" {
		t.Errorf("a seat with no open asks was handed %q", none)
	}
}

// AN OPEN ASK STAYS ON ITS LINE: its item's title and its question stand quoted, a person's
// name beside how many they have, and none of them begins a line of the block or hides a sign.
//
// Mutations, each red: write the title, the question or the person's name as it came.
func TestAnOpenAskStaysOnItsLine(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Units: []*org.Unit{{Name: "Engineering", Lead: "lead", Roles: []*org.Role{
		{Name: "Tech Lead", DeclaredHandle: "lead"}, {Name: "Ana Lind", DeclaredHandle: "ana", Kind: org.KindHuman}}}}}
	o.Normalize()
	const planted = "Ship\n- \"it\u202e"
	got := fetch(t, prefetch.Sources{Asks: &ownAsks{open: map[string]int{"ana": 1}, words: planted},
		Fleet: fleettime.New(nil, nil)}, prefetch.Request{Seat: o.Role("lead"), Org: o, Boundary: provenance.NewBoundary(),
		Senders: []prefetch.Subject{{Handle: "ana", Name: planted}}}).OpenAsks
	for _, want := range []string{"\nTo Ship - \"it\uFFFD (ana), 1 open:\n",
		"\n- ACME-1 \"Ship - \\\"it\uFFFD\": \"Ship - \\\"it\uFFFD\", asked "} {
		if !strings.Contains(got, want) {
			t.Errorf("the block lacks %q:\n%s", want, got)
		}
	}
}

// A TURN'S OPEN ASKS ARE READ AT THE FLEET'S EARLIEST EDGE, ONCE (ADR-0203):
// on a node an hour ahead every person's asks are read at
// [worklet.TrackerNow] of one reading, never the node's own clock.
//
// Mutation: read at the fetcher's own clock, or the fleet per person, and
// this fails.
func TestATurnsOpenAsksAreReadAtTheFleetsEarliestEdgeOnce(t *testing.T) {
	t.Parallel()
	o := &org.Organization{Name: "Acme", Units: []*org.Unit{{
		Name: "Engineering", Lead: "lead",
		Roles: []*org.Role{
			{Name: "Tech Lead", DeclaredHandle: "lead"},
			{Name: "Ana Lind", DeclaredHandle: "ana", Kind: org.KindHuman},
			{Name: "Bo Reyes", DeclaredHandle: "bo", Kind: org.KindHuman},
		},
	}}}
	o.Normalize()
	fleet, within := time.Date(2031, 4, 16, 9, 0, 0, 0, time.UTC), 5*time.Second
	reads := 0
	clock := fleettime.New(func() time.Time { reads++; return fleet.Add(time.Hour) },
		func() (time.Duration, time.Duration, bool) { return time.Hour, within, true })
	asks := &ownAsks{open: map[string]int{"ana": 1, "bo": 1}}
	fetch(t, prefetch.Sources{Asks: asks, Fleet: clock}, prefetch.Request{Seat: o.Role("lead"),
		Org: o, Boundary: provenance.NewBoundary(),
		Senders: []prefetch.Subject{{Handle: "ana", Name: "Ana Lind"}, {Handle: "bo", Name: "Bo Reyes"}}})
	if len(asks.at) != 2 || reads != 1 {
		t.Fatalf("read the asks %d times on %d readings of the fleet, want two on one", len(asks.at), reads)
	}
	for _, at := range asks.at {
		if !at.Equal(fleet.Add(-within)) {
			t.Errorf("the asks were read at %v, want the fleet's earliest edge %v", at, fleet.Add(-within))
		}
	}
}

// OPEN ASKS WITH NO FLEET CLOCK ARE REFUSED, NAMING THE SETTING: the block is
// left out and the node logs which source to set, rather than reading on its
// own clock (a node ahead reads a start passed early) or failing as a panic.
// The logger is process-wide, so the case is never parallel.
//
// Mutation: drop the refusal and the read panics into the block's recovery.
func TestOpenAsksWithNoFleetClockAreRefused(t *testing.T) {
	logs := &lockedBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	o := &org.Organization{Name: "Acme", Units: []*org.Unit{{Name: "Engineering", Lead: "lead",
		Roles: []*org.Role{{Name: "Tech Lead", DeclaredHandle: "lead"},
			{Name: "Ana Lind", DeclaredHandle: "ana", Kind: org.KindHuman}}}}}
	o.Normalize()
	unread := &ownAsks{open: map[string]int{"ana": 1}}
	got := fetch(t, prefetch.Sources{Asks: unread}, prefetch.Request{Seat: o.Role("lead"),
		Org: o, Boundary: provenance.NewBoundary(),
		Senders: []prefetch.Subject{{Handle: "ana", Name: "Ana Lind"}}}).OpenAsks
	if got != "" || len(unread.asked) != 0 {
		t.Errorf("open asks with no fleet clock read %v and rendered %q, want neither", unread.asked, got)
	}
	if line := logs.String(); !strings.Contains(line, "prefetch_open_asks_unread") ||
		!strings.Contains(line, "Sources.Fleet") || strings.Contains(line, "panicked") {
		t.Errorf("the node logged %s, want the refusal naming Sources.Fleet", line)
	}
}
