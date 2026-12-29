package engine

import (
	"testing"

	"github.com/crewlet/crewlet/internal/seataccess"
)

// AN EPOCH IS NEVER CURRENT BEFORE ITS PARTIES ARE INDEXED.
//
// What reads [Engine.Registry] is armed before boot finishes and reads at once:
// the reconcile loop, and the watch that registers who the agents are at the
// connected apps. An epoch published with a nil registry panics that goroutine,
// which ends the process.
func TestAnEpochIsIndexedBeforeItIsPublished(t *testing.T) {
	t.Parallel()
	e, company := sealingEngine(t, "https://desk.example.com")
	ledger, err := e.SeatAccessLedger()
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Put(t.Context(), seataccess.Record{Kind: "desk", Handle: "ceo",
		Account: &seataccess.Account{ID: "U-ceo"}}); err != nil {
		t.Fatal(err)
	}

	e.installEpoch(t.Context(), company)

	reg := e.Registry()
	if reg == nil {
		t.Fatal("an epoch was published with no party registry, so the first reader " +
			"that registers a seat identity dereferences nil")
	}
	if _, ok := reg.ByHandle("ceo"); !ok {
		t.Fatal("the registry published with the epoch does not index that epoch's seats")
	}

	// And a reader straight after boot.
	e.startModuleAccounts(t.Context())
	t.Cleanup(e.stopModuleAccounts)
	waitFor(t, "the seat's account to reach the live registry", func() bool { return whoIs(e, "U-ceo") == "ceo" })
}

// AN APPLY'S EARLIER INDEX IS KEPT, AND ONLY FOR THE EPOCH IT WAS BUILT FROM.
//
// An apply indexes the new company before rebuilding the vendor wiring, which
// registers seat identities into it, so publishing must not rebuild the
// registry over them. A registry built from any other company is not an index
// of the one published, however alike their documents are.
func TestPublishingKeepsTheIndexBuiltForThatEpoch(t *testing.T) {
	t.Parallel()
	e, company := sealingEngine(t, "https://desk.example.com")

	e.refreshParties(t.Context(), company)
	built := e.Registry()
	if err := built.Register("desk", "U-ceo", "ceo"); err != nil {
		t.Fatalf("register: %v", err)
	}
	e.installEpoch(t.Context(), company)
	if e.Registry() != built {
		t.Fatal("publishing rebuilt the registry the apply had already indexed, dropping " +
			"the seat identities its vendor wiring registered in between")
	}
	if _, ok := e.Registry().ByExternalID("desk", "U-ceo"); !ok {
		t.Fatal("an identity registered before publishing is gone after it")
	}

	next, err := NewCompanyWith(company.Config, e.resolver())
	if err != nil {
		t.Fatalf("company: %v", err)
	}
	e.installEpoch(t.Context(), next)
	if e.Registry() == built || !e.indexes(next) {
		t.Fatal("a new epoch was published over the previous epoch's registry")
	}
}
