package session_test

import (
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// issuerCookie mints the rig's session again as one an issuer's sign-in
// proved, optionally one that may only enrol a second factor, as a redemption
// through the issuer opens.
func (s *signedIn) issuerCookie(restricted bool) string {
	s.t.Helper()
	cookie, err := s.signer.Mint(session.Mint{
		Lineage: s.lineage, Person: personID, Epoch: 3, Generation: 1,
		StartPosition: startPos, SignedInAt: fleettime.StoredStarted(s.clock.now()), AbsoluteExpiresAt: fleettime.StoredDeadline(s.clock.now().Add(absolute)),
		EnrolmentOnly: restricted, Issuer: true,
	})
	if err != nil {
		s.t.Fatalf("mint an issuer bearer: %v", err)
	}
	return cookie
}

// A SESSION AN ISSUER PROVED SAYS SO IN ITS OWN BEARER, WHEREVER IT IS READ, and
// every re-issue carries it on: a step-up and a second factor's enrolment are
// decided on it (ADR-0185), on nodes that may not have applied the row.
//
// The CONTROL is a password session on the same lagging node. Mutation: drop
// the attribute from the payload, or from a re-issue, and the issuer rows read
// as a password's.
func TestASessionAnIssuerProvedSaysSoInItsOwnBearer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		issuer, restricted bool
	}{
		{"an issuer's session", true, false},
		{"an issuer's session that may only enrol", true, true},
		{"a password session (the control)", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newSignedIn(t)
			cookie := rig.cookie
			if tc.issuer {
				cookie = rig.issuerCookie(tc.restricted)
			}
			rig.dir.identity.Session = session.LineageRow{}
			rig.dir.identity.Applied = startPos - 1
			rig.clock.advance(session.ReissueAfter + time.Minute)

			got := rig.signer.Validate(t.Context(), rig.dir, cookie)
			if got.Row != session.RowBehind {
				t.Fatalf("landed on %q (%s); this case is about a read the "+
					"lagging node serves", got.Row, got.Detail)
			}
			if got.Bearer.Issuer != tc.issuer || got.EnrolmentOnly() != tc.restricted {
				t.Errorf("read issuer %v, enrolment-only %v; want %v, %v",
					got.Bearer.Issuer, got.EnrolmentOnly(), tc.issuer, tc.restricted)
			}
			if got.Reissue == "" {
				t.Fatal("no re-issue past the throttle; this case needs one to read back")
			}
			again := rig.signer.Validate(t.Context(), rig.dir, got.Reissue)
			if again.Bearer.Issuer != tc.issuer || again.EnrolmentOnly() != tc.restricted {
				t.Errorf("the re-issued bearer reads issuer %v, enrolment-only %v; "+
					"want %v, %v", again.Bearer.Issuer, again.EnrolmentOnly(),
					tc.issuer, tc.restricted)
			}
		})
	}
}

// AN ISSUER'S BEARER IS A FORMAT NO OLDER BUILD SERVES AS A PASSWORD'S: the
// attribute grows the bearer by one field, last, so a build that cannot name it
// refuses the bearer as malformed rather than letting the session enrol a
// factor. Out of place, doubled or cut off, it is malformed here too.
//
// Mutation: accept the attribute anywhere, or leave it outside the signed
// payload, and a forged row validates.
func TestAnIssuersBearerIsAFormatNoOlderBuildServesAsAPasswords(t *testing.T) {
	t.Parallel()
	rig := newSignedIn(t)
	whole, both := rig.issuerCookie(false), rig.issuerCookie(true)
	if n := len(strings.Split(whole, ".")); n != 12 {
		t.Fatalf("an issuer session's bearer has %d fields, want twelve", n)
	}
	if n := len(strings.Split(both, ".")); n != 13 {
		t.Fatalf("an issuer session that may only enrol has %d fields, want thirteen", n)
	}
	// resign signs a payload as the active key would, so a refusal below is
	// the attribute's and not the signature's.
	resign := func(payload []string) string {
		cookie := strings.Join(append(append([]string{}, payload...), "mac"), ".")
		return resignForDomain(t, cookie, session.SigningDomain, "k2",
			"the-active-key-material")
	}
	payload := func(cookie string) []string {
		parts := strings.Split(cookie, ".")
		return parts[:len(parts)-1]
	}
	if got := rig.signer.Validate(t.Context(), rig.dir, resign(payload(both))); got.Row !=
		session.RowValid || !got.Bearer.Issuer || !got.EnrolmentOnly() {
		t.Fatalf("the re-signed bearer landed on %q: %s", got.Row, got.Detail)
	}
	fixed := payload(both)[:10]
	parts := strings.Split(whole, ".")
	for name, cookie := range map[string]string{
		"the attribute cut off": strings.Join(append(parts[:10:10], parts[11]), "."),
		"the attribute before the scope": resign(append(append([]string{}, fixed...),
			"issuer", "enrol")),
		"the attribute twice": resign(append(append([]string{}, fixed...),
			"issuer", "issuer")),
	} {
		got := rig.signer.Validate(t.Context(), rig.dir, cookie)
		if got.Row != session.RowMalformed {
			t.Errorf("%s: landed on %q (issuer %v), want %q", name, got.Row,
				got.Bearer.Issuer, session.RowMalformed)
		}
	}
}
