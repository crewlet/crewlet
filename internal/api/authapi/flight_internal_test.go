package authapi

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/oidc"
	"github.com/crewlet/crewlet/internal/runtoken"
)

// measuredAt is a node's flight clock when the fleet's true time is at: its
// clock runs skew from the fleet's, measured exactly, within 2 s.
func measuredAt(at time.Time, skew time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return at.Add(skew) },
		func() (time.Duration, time.Duration, bool) { return skew, 2 * time.Second, true }).
		WithinAtMost(flightClockErr)
}

// A FLIGHT ANOTHER NODE BEGAN IS NEVER LOST EARLY on a node whose clock runs
// ahead of the fleet's by more than its whole lifetime, nor read as begun in
// the future on a node behind; and it is lost once the fleet is surely past
// its lifetime, or when it began further ahead than oidc.Skew allows. The
// flight is its holder's, stamped at the beginning node's latest and aged at
// the returning node's earliest (ADR-0203).
//
// Mutation: drop the Older check or the future guard, or age the flight on
// the node's own clock, and this is red.
func TestAFlightAnotherNodeBeganIsNeverLostEarly(t *testing.T) {
	t.Parallel()
	fs, err := newFlights(runtoken.Material{ActiveID: "k1",
		Keys: []runtoken.KeyMaterial{{ID: "k1", Material: "a-fixture-signing-key"}}})
	if err != nil {
		t.Fatal(err)
	}
	truth := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	sealAt := func(began fleettime.Clock) string {
		t.Helper()
		v, err := fs.seal(flight{Purpose: purposeSignIn, State: "s", Nonce: "n", Verifier: "v",
			Began: began.Started()})
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cookie := sealAt(measuredAt(truth, -3*time.Minute))
	late := 2 * (2*time.Second + 2*time.Second)
	for name, tc := range map[string]struct {
		judge fleettime.Clock
		lost  bool
	}{
		"at its lifetime, on a node 40 minutes ahead": {judge: measuredAt(truth.Add(flightLifetime), 40*time.Minute)},
		"as it began, on a node 40 minutes behind":    {judge: measuredAt(truth, -40*time.Minute)},
		"surely past its lifetime, on a node ahead": {judge: measuredAt(truth.Add(flightLifetime+late),
			40*time.Minute), lost: true},
		"begun further ahead than the skew": {judge: measuredAt(truth.Add(-oidc.Skew-late), 0), lost: true},
	} {
		_, err := fs.open(cookie, tc.judge)
		if lost := errors.Is(err, errFlightLost); lost != tc.lost || (err != nil && !lost) {
			t.Errorf("%s: open = %v, want lost %v", name, err, tc.lost)
		}
	}
}

// A RENEWAL REACHES THE FLIGHTS' SEAL AND THE REQUESTS' KEYS that are built
// already, once, as the node starts: a sign-in under way as the fleet's keys are
// renewed ends as it would have, the next one is sealed under the new key, and
// what signs an invitation's request is among the keys that are published.
func TestARenewalReachesASignInThroughTheIssuer(t *testing.T) {
	t.Parallel()
	k1 := runtoken.KeyMaterial{ID: "k1", Material: "a-fixture-signing-key"}
	k2 := runtoken.KeyMaterial{ID: "k2", Material: "another-fixture-signing-key"}
	live := keyring.NewLive(runtoken.Material{ActiveID: "k1", Keys: []runtoken.KeyMaterial{k1}})
	fs, err := newFlights(live)
	if err != nil {
		t.Fatal(err)
	}
	requests, err := keyring.Derive(live, deriveRequestKeys)
	if err != nil {
		t.Fatal(err)
	}
	node := fleettime.New(nil, nil)
	sealed := func() string {
		t.Helper()
		v, sealErr := fs.seal(flight{Purpose: purposeSignIn, State: "s", Nonce: "n", Verifier: "v",
			Began: node.Started()})
		if sealErr != nil {
			t.Fatal(sealErr)
		}
		return v
	}
	before, signedBefore := sealed(), requests.Get()

	live.Replace(runtoken.Material{ActiveID: "k2", Keys: []runtoken.KeyMaterial{k1, k2}})
	after, signedAfter := sealed(), requests.Get()
	for name, cookie := range map[string]string{"before": before, "after": after} {
		if _, openErr := fs.open(cookie, node); openErr != nil {
			t.Errorf("a flight sealed %s the renewal: %v", name, openErr)
		}
	}
	if tag, _, _ := strings.Cut(after, "."); tag != runtoken.KeyTag(flightDomain, "k2") {
		t.Errorf("after the renewal a flight is sealed under the key tagged %q, want k2's", tag)
	}
	if signedAfter.active.ID == signedBefore.active.ID {
		t.Error("after the renewal an invitation's request is signed with the key that signed before it")
	}
	for name, id := range map[string]string{"the old key": signedBefore.active.ID, "the new key": signedAfter.active.ID} {
		if !strings.Contains(string(signedAfter.set), id) {
			t.Errorf("after the renewal the published keys lack %s", name)
		}
	}
}

// A FLIGHT SAYS WHERE ITS START IS ITS NODE'S OWN CLOCK'S, which nothing the issuer
// dated may be refused against. Mutation: leave Undated out of what oidc is handed.
func TestAFlightSaysWhetherItsStartIsDated(t *testing.T) {
	t.Parallel()
	node := fleettime.New(nil, nil)
	dated, err := node.Happened(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if (flight{Began: node.Started(), Stamped: dated}).protocol().Undated {
		t.Error("a start on a measure reads as undated")
	}
	if !(flight{Began: node.Started()}).protocol().Undated {
		t.Error("a start on no measure reads as dated")
	}
}

// A NOTICE'S MARK IS KEPT FOR THE LONGEST SIGN-IN: two flights, each honoured as
// late as the clocks of the nodes it starts and ends on allow, twice the error at
// each end. Mutation: lengthen a flight and leave the mark's time as it was.
func TestAMarkIsKeptForTheLongestSignIn(t *testing.T) {
	t.Parallel()
	if longest := 2 * (flightLifetime + 4*flightClockErr); coord.SignInUnderWay < longest {
		t.Errorf("coord.SignInUnderWay is %v, and a sign-in held for its code may take %v",
			coord.SignInUnderWay, longest)
	}
}

// A FACTOR FLIGHT NAMES EVERYTHING ITS SESSION IS PROVED BY: the person, the
// link the issuer vouched for and where their counters stood when it did. One
// that leaves any out, a flight of an older build among them, is a sign-in to
// start again. Mutation: drop any part of the condition and its row is taken.
func TestAFactorFlightNamesEverythingItsSessionIsProvedBy(t *testing.T) {
	t.Parallel()
	whole := flight{Purpose: purposeFactor, Person: "p", Link: "blind", Vouched: &iamdomain.Counters{}}
	if !whole.provesFactor() {
		t.Error("a whole factor flight was refused")
	}
	for name, without := range map[string]func(*flight){
		"another purpose":   func(f *flight) { f.Purpose = purposeSignIn },
		"no person":         func(f *flight) { f.Person = "" },
		"no link":           func(f *flight) { f.Link = "" },
		"no telling whence": func(f *flight) { f.Vouched = nil },
	} {
		f := whole
		without(&f)
		if f.provesFactor() {
			t.Errorf("a flight with %s was taken", name)
		}
	}
}

// THE LOG'S EVENT NAMES WHAT IS WRONG, wrapped or not: this node's clock or its room for
// exchanges is not an issuer nobody can reach. Mutation: leave one to the last event.
func TestAnUnavailableIssuerIsLoggedAsWhatIsWrong(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]string{
		oidc.ErrUndated:     "api_issuer_token_undated",
		oidc.ErrBusy:        "api_issuer_exchanges_full",
		oidc.ErrUnusable:    "api_issuer_unusable",
		oidc.ErrUnreachable: "api_issuer_unreachable",
	} {
		level, event := unavailableEvent(fmt.Errorf("a read: %w", err))
		if event != want || (level == slog.LevelError) != errors.Is(err, oidc.ErrUnusable) {
			t.Errorf("%v is logged as %s at %s, want %s", err, event, level, want)
		}
	}
}
