package session_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// A SESSION WHOSE SIGN-IN NO MEASURE DATED SAYS SO IN ITS OWN BEARER, beside whatever
// else it says, on every node and through every re-issue; one that was dated is byte
// for byte what it was without the attribute. Attributes out of their order, doubled
// or unknown are no bearer.
//
// Mutations: leave the attribute out of the payload, or of what is minted; take it
// anywhere among the others.
func TestASessionNoMeasureDatedSaysSoInItsOwnBearer(t *testing.T) {
	t.Parallel()
	rig := newSignedIn(t)
	for n := range 8 {
		restricted, undated, issuer := n&1 != 0, n&2 != 0, n&4 != 0
		cookie, err := rig.signer.Mint(session.Mint{
			Lineage: rig.lineage, Person: personID, Epoch: 3, Generation: 1, StartPosition: startPos,
			SignedInAt:        fleettime.StoredStarted(rig.clock.now()),
			AbsoluteExpiresAt: fleettime.StoredDeadline(rig.clock.now().Add(absolute)),
			EnrolmentOnly:     restricted, Undated: undated, Issuer: issuer,
		})
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, attr := range []struct {
			name string
			held bool
		}{{"enrol", restricted}, {"undated", undated}, {"issuer", issuer}} {
			if attr.held {
				want = append(want, attr.name)
			}
		}
		parts := strings.Split(cookie, ".")
		if got := parts[10 : len(parts)-1]; !slices.Equal(got, want) {
			t.Errorf("the bearer carries %v, want %v", got, want)
		}
		b := rig.signer.Validate(t.Context(), rig.dir, cookie).Bearer
		if b.EnrolmentOnly != restricted || b.Undated != undated || b.Issuer != issuer {
			t.Errorf("a bearer of %v reads %+v", want, b)
		}
		payload := parts[:len(parts)-1]
		resign := func(attrs ...string) session.Validation {
			raw := strings.Join(append(append(slices.Clone(payload), attrs...), "mac"), ".")
			return rig.signer.Validate(t.Context(), rig.dir,
				resignForDomain(t, raw, session.SigningDomain, "k2", "the-active-key-material"))
		}
		for _, more := range []string{"enrol", "undated", "issuer", "unknown"} {
			rank := func(name string) int { return slices.Index([]string{"enrol", "undated", "issuer"}, name) }
			fits := rank(more) >= 0 && (len(want) == 0 || rank(more) > rank(want[len(want)-1]))
			if got := resign(more).Row; (got == session.RowMalformed) == fits {
				t.Errorf("%v and then %q landed on %q, want it read: %v", want, more, got, fits)
			}
		}
	}

	undated, err := rig.signer.Mint(session.Mint{
		Lineage: rig.lineage, Person: personID, Epoch: 3, Generation: 1, StartPosition: startPos,
		SignedInAt:        fleettime.StoredStarted(rig.clock.now()),
		AbsoluteExpiresAt: fleettime.StoredDeadline(rig.clock.now().Add(absolute)), Undated: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	rig.clock.advance(session.ReissueAfter + time.Minute)
	got := rig.signer.Validate(t.Context(), rig.dir, undated)
	if got.Reissue == "" {
		t.Fatalf("no re-issue past the throttle (%s: %s)", got.Row, got.Detail)
	}
	if again := rig.signer.Validate(t.Context(), rig.dir, got.Reissue); !again.Bearer.Undated {
		t.Error("the re-issued bearer forgot that nothing dated its sign-in")
	}
}
