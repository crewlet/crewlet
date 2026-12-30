package seataccess_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
)

// named is a harness whose vendor calls level r7 and entry p1 by names of their own.
func named() *harness {
	h := newHarness()
	h.v.Levels[robots] = []seataccess.Level{{ID: "r7", Name: "Release manager", Note: "It ships."}, {ID: "r8", Name: "Reader"}}
	h.v.Scope[robots] = []string{"p1", "p2"}
	h.v.ScopeNames = map[seataccess.Lane]map[string]string{robots: {"p1": "Storefront", "p2": "Back office"}}
	return h
}

// known is what the records of h name in an offer that lists nothing.
func (h *harness) known(t *testing.T) seataccess.Options {
	t.Helper()
	unread := []seataccess.Options{{Lane: robots, Levelled: true, Scoped: true}}
	return seataccess.NamedFrom(&config.Company{}, unread, map[string]seataccess.Record{"sre": h.record(t)})[0]
}

// WHAT IS GONE AT THE VENDOR KEEPS THE NAME IT HAD LAST: a level and an entry that an agent
// has and the vendor offers no more are refused by name, in that sync and in each one after it,
// and the record goes on naming them.
//
// Mutation: read the offer without the records' names, and both the refusal and the record have ids.
func TestWhatIsGoneAtTheVendorKeepsItsLastName(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		gone    func(*harness)
		refused string
	}{
		"a level": {func(h *harness) { h.v.Levels[robots] = h.v.Levels[robots][1:] }, `the access "Release manager"`},
		"an entry": {func(h *harness) {
			h.v.Scope[robots], h.v.ScopeNames = []string{"p2"}, map[seataccess.Lane]map[string]string{robots: {"p2": "Back office"}}
		}, "Storefront is outside"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := named()
			c := company(&config.RoleConnection{Enabled: yes(), Level: "r7", Scope: []string{"p1"}})
			h.sync(t, c, nil)
			tc.gone(h)
			for range 2 {
				h.sync(t, c, nil)
				lane := h.record(t).Lanes[robots]
				if lane.Sync == nil || lane.Sync.Error == nil || !strings.Contains(lane.Sync.Error.Said, tc.refused) {
					t.Fatalf("the sync ended as %+v, want it refused for %q", lane.Sync, tc.refused)
				}
				if w := lane.Words; w == nil || w.Level == nil || w.Level.Name != "Release manager" || w.ScopeNames["p1"] != "Storefront" {
					t.Fatalf("the record names %+v, want what the vendor called them last", w)
				}
			}
		})
	}
}

// AN UNREAD OFFER HAS THE NAMES CREWLET KNEW LAST, for reading alone: the row has them, and a
// level that is only remembered is offered to nobody and still asks a step-up.
//
// Mutation: put a remembered level among those on offer, and it is judged as if it had been read.
func TestAnUnreadOfferHasTheNamesKnownLast(t *testing.T) {
	t.Parallel()
	h := named()
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "r7", Scope: []string{"p1"}}), nil)
	offer := h.known(t)
	if got := offer.LevelName("r7"); got != "Release manager" {
		t.Errorf("the level reads %q", got)
	}
	if got := offer.ScopeName("p1"); got != "Storefront" {
		t.Errorf("the entry reads %q", got)
	}
	if level, entry := offer.LevelName("r9"), offer.ScopeName("p9"); level != "r9" || entry != "p9" {
		t.Errorf("what nobody ever named reads %q and %q, want the ids", level, entry)
	}
	if len(offer.Levels) != 0 || len(offer.Scope) != 0 {
		t.Errorf("it offers %+v and %v, want nothing to choose", offer.Levels, offer.Scope)
	}
	if !seataccess.AsksStepUp(offer, seataccess.Desired{}, seataccess.Desired{Enabled: true, Level: "r7"}) {
		t.Error("turning an agent on at a level that is only remembered asks no step-up")
	}
}

// WHAT AN OFFER LISTS IS CALLED WHAT THE OFFER CALLS IT, an entry that has no name of its own
// any more included, and of two records the one looked at later names what the offer does not list.
//
// Mutation: let a record's name replace the offer's, or take the records by their handles.
func TestTheNewestNameIsTaken(t *testing.T) {
	t.Parallel()
	names := func(ago time.Duration, level, entry string) seataccess.Record {
		return seataccess.Record{Lanes: map[seataccess.Lane]seataccess.LaneRecord{robots: {ObservedAt: at.Add(-ago),
			Words: &seataccess.GrantWords{Level: &seataccess.Level{ID: "r7", Name: level},
				ScopeNames: map[string]string{"p1": entry}}}}}
	}
	records := map[string]seataccess.Record{
		"ada": names(2*time.Hour, "Shipper", "Shop"), "ben": names(time.Hour, "Release manager", "Storefront"),
		"cy": names(3*time.Hour, "Old hand", "Stall"),
	}
	for name, tc := range map[string]struct {
		offer        seataccess.Options
		level, entry string
	}{
		"nothing listed": {seataccess.Options{Lane: robots}, "Release manager", "Storefront"},
		"both listed": {seataccess.Options{Lane: robots, Levels: []seataccess.Level{{ID: "r7", Name: "Releaser"}},
			Scope: []string{"p1"}, ScopeNames: map[string]string{"p1": "Shop front"}}, "Releaser", "Shop front"},
		"listed by its id": {seataccess.Options{Lane: robots, Scope: []string{"p1"}}, "Release manager", "p1"},
		"of the document's list": {seataccess.Options{Lane: robots, Scope: []string{"p1"}, ScopeDocument: true},
			"Release manager", "Storefront"},
	} {
		before := len(tc.offer.ScopeNames)
		got := seataccess.NamedFrom(&config.Company{}, []seataccess.Options{tc.offer}, records)[0]
		if level, entry := got.LevelName("r7"), got.ScopeName("p1"); level != tc.level || entry != tc.entry {
			t.Errorf("%s: they read %q and %q, want %q and %q", name, level, entry, tc.level, tc.entry)
		}
		if len(tc.offer.ScopeNames) != before || len(tc.offer.UnlistedLevels) != 0 {
			t.Errorf("%s: the offer handed in was changed: %+v", name, tc.offer)
		}
	}
}

// WHAT SOMEBODY CHANGED AT THE VENDOR IS NAMED TOO, once the vendor is silent: a look that finds
// another level and another entry there records what they are called, though it writes no grant.
// Once the vendor has what Crewlet set again, there is nothing beside the grant to name.
//
// Mutation: record the names in a writing sync alone, or keep them once they are of nothing.
func TestAChangeAtTheVendorIsNamedOnceItIsSilent(t *testing.T) {
	t.Parallel()
	h := named()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "r7", Scope: []string{"p1"}})
	h.sync(t, c, nil)
	if shown := h.record(t).Lanes[robots].Shown; shown != nil {
		t.Fatalf("in sync, the record names %+v beside the grant", shown)
	}
	if err := h.v.Mutate("sre", func(a *seataccesstest.Account) { a.Level[robots], a.Scope[robots] = "r8", []string{"p1", "p2"} }); err != nil {
		t.Fatal(err)
	}
	if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{Vendor: h.v, Fleet: fleettime.New(func() time.Time { return at }, nil),
		Open: seataccess.OpenInput{Config: c}, Ledger: h.ledger, Now: func() time.Time { return at }}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	shown := h.record(t).Lanes[robots].Shown
	if shown == nil || shown.Level == nil || shown.Level.ID != "r8" || len(shown.ScopeNames) != 1 {
		t.Fatalf("after the change, the record names %+v beside the grant, want level r8 and entry p2 alone", shown)
	}
	offer := h.known(t)
	if level, entry := offer.LevelName("r8"), offer.ScopeName("p2"); level != "Reader" || entry != "Back office" {
		t.Errorf("what the vendor shows reads %q and %q", level, entry)
	}
	h.sync(t, c, nil)
	if shown := h.record(t).Lanes[robots].Shown; shown != nil {
		t.Errorf("restored, the record still names %+v beside the grant", shown)
	}
}

// WHAT AN AGENT THAT IS TURNED OFF HAS AT THE VENDOR KEEPS ITS NAME, though its sync reads no
// offer: nothing is chosen for one that is off.
//
// Mutation: name what is shown by the offer this sync read alone, and the level is an id again.
func TestTurningAnAgentOffKeepsTheNamesOfWhatItHas(t *testing.T) {
	t.Parallel()
	h := named()
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "r7", Scope: []string{"p1"}}), nil)
	if err := h.v.Mutate("sre", func(a *seataccesstest.Account) { a.Level[robots] = "r8" }); err != nil {
		t.Fatal(err)
	}
	h.v.Refuse[seataccess.OpLevel] = &seataccess.Refusal{Said: "not today", Actor: seataccess.ByYou}
	h.sync(t, company(&config.RoleConnection{Enabled: yes(), Level: "r7", Scope: []string{"p1"}}), nil)
	h.sync(t, company(&config.RoleConnection{Enabled: no(), Level: "r7", Scope: []string{"p1"}}), nil)
	lane := h.record(t).Lanes[robots]
	if lane.Observed.Enabled || lane.Observed.Level != "r8" {
		t.Fatalf("turned off, it has %+v at the vendor, want an account that is off at r8", lane.Observed)
	}
	if got := h.known(t).LevelName("r8"); got != "Reader" {
		t.Errorf("its level there reads %q", got)
	}
}

// narrow is a ledger with no room for what a record names beside the grant.
type narrow struct{ *seataccesstest.Ledger }

func (l narrow) Put(ctx context.Context, rec seataccess.Record) error {
	if rec.Lanes[robots].Shown != nil {
		return fmt.Errorf("%w: a name too many", coord.ErrValueTooLarge)
	}
	return l.Ledger.Put(ctx, rec)
}

// A NAME IS NEVER WORTH THE RECORD: one that fits its ledger only without the names of what the
// vendor showed is kept without them, and nothing else of it is lost.
//
// Mutation: leave them in, and the agent's row says that its record outgrew the ledger.
func TestNamesOfWhatWasShownGoFirst(t *testing.T) {
	t.Parallel()
	h := named()
	c := company(&config.RoleConnection{Enabled: yes(), Level: "r7", Scope: []string{"p1"}})
	h.sync(t, c, nil)
	if err := h.v.Mutate("sre", func(a *seataccesstest.Account) { a.Level[robots] = "r8" }); err != nil {
		t.Fatal(err)
	}
	h.v.Refuse[seataccess.OpLevel] = &seataccess.Refusal{Said: "not today", Actor: seataccess.ByYou}
	if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{Vendor: h.v, Fleet: fleettime.New(func() time.Time { return at }, nil),
		Open: seataccess.OpenInput{Config: c}, Ledger: narrow{h.ledger}, Sink: h.sink, Now: func() time.Time { return at }}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	lane := h.record(t).Lanes[robots]
	if lane.Sync == nil || lane.Sync.Error == nil || lane.Sync.Error.Said != "not today" || lane.Observed.Level != "r8" {
		t.Errorf("the record holds %+v and %+v, want what the vendor said and showed", lane.Sync, lane.Observed)
	}
	if lane.Words == nil || lane.Words.Level == nil || lane.Words.Level.Name != "Release manager" {
		t.Errorf("the grant is named %+v", lane.Words)
	}
}
