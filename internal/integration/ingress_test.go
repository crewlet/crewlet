package integration_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/integration"
)

// EVERY SURFACE SAYS WHO KEEPS ITS ADDRESS CURRENT.
//
// The value decides whether a moved public base URL repairs itself on the
// next tick or sits there as the only warning an operator gets, so a new
// surface that falls through to a default nobody chose is the failure this
// pins: an operator-owned address classified as engine-owned reports a
// healthy integration over deliveries that go nowhere.
func TestEverySurfaceDeclaresWhoOwnsItsAddress(t *testing.T) {
	want := map[integration.Kind]integration.Ingress{
		integration.KindJira:        integration.IngressEngine,
		integration.KindConfluence:  integration.IngressEngine,
		integration.KindAtlassian:   integration.IngressNone,
		integration.KindGoogleCloud: integration.IngressNone,
		integration.KindSSH:         integration.IngressNone,
		integration.KindMetaAds:     integration.IngressNone,
	}
	for _, kind := range integration.Kinds {
		expect, listed := want[kind]
		if !listed {
			t.Errorf("%s: a new surface has no declared ingress owner; decide "+
				"whether a pass registers its address, a person does, or it "+
				"has none, and say so here", kind)
			continue
		}
		if got := kind.Ingress(); got != expect {
			t.Errorf("%s: ingress is %q, want %q", kind, got, expect)
		}
	}
}

// ONLY A SURFACE WHOSE DELIVERIES BECOME WORK IS ASKED FOR A PARSER: one that
// only takes credentials sends nothing, and judged as ingesting it would read
// as broken for ever on its integration's page.
//
// Mutation: take a kind out of Ingests' list, and it is asked for a parser.
func TestOnlyASurfaceThatSendsWorkIngests(t *testing.T) {
	sends := []integration.Kind{integration.KindJira, integration.KindConfluence}
	for _, kind := range integration.Kinds {
		if got, want := kind.Ingests(), slices.Contains(sends, kind); got != want {
			t.Errorf("%s: ingests is %v, want %v", kind, got, want)
		}
	}
}

// A ROW WITHOUT A PHASE IS NOT A REPORT.
//
// The setup write stamps an address that a person pasted before any pass ran,
// which leaves a row carrying that one fact. Read as a report it renders an empty
// phase as the integration's status, which is a dashboard card with no state
// on it at all.
func TestAnAddressOnlyRowHasNotBeenObserved(t *testing.T) {
	stamped := integration.State{
		Kind:     "lounge",
		Endpoint: "https://example.com",
	}
	if stamped.Observed() {
		t.Error("a row carrying only an address reported itself as observed")
	}
	reported := stamped
	reported.Report = integration.Report{Phase: integration.PhaseReady}
	if !reported.Observed() {
		t.Error("a row carrying a phase reported itself as unobserved")
	}
	// A DISCONNECT IS AN OBSERVATION TOO: the phase is derived rather than
	// stored for the first pass, and a card must not go blank between the
	// press and that pass.
	going := stamped
	going.Disconnecting = true
	if !going.Observed() {
		t.Error("a surface being torn down reported itself as unobserved")
	}
}
