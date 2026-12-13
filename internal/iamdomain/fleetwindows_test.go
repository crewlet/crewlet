package iamdomain_test

import (
	"slices"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE IDENTITY WINDOWS ARE JUDGED ON THE FLEET'S TIME, NEVER EARLY (ADR-0203).
//
// Each window here is minted by a node three minutes behind, stamped at the
// fleet's latest, and judged by a node whose clock runs further ahead than the
// window is long, its measure saying so: at the window's length on the fleet's
// time the window still holds, and once the fleet is surely past it, it reads
// passed. The judge's raw clock alone would close every one at once.

// windowWithin is how wide every node's measure of the fleet's time is here,
// windowAhead how far the judging node's own clock runs ahead, more than any
// window below is long.
const (
	windowWithin = 2 * time.Second
	windowAhead  = 2 * time.Hour
)

// windowLate is how far past a window's length the fleet is surely past it:
// the minter's latest and the judge's earliest each a measure's width out.
const windowLate = 2 * (windowWithin + windowWithin)

// measuredAt is the fleet's time on a node whose own clock reads skew past it
// at the fleet instant at, measured to within windowWithin.
func measuredAt(at time.Time, skew time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return at.Add(skew) },
		func() (time.Duration, time.Duration, bool) { return skew, windowWithin, true })
}

// mintedFor is a window of life opened at brokerAt by a node three minutes
// behind, stamped at the fleet's latest as every mint is.
func mintedFor(life time.Duration) fleettime.Deadline {
	return measuredAt(brokerAt, -3*time.Minute).DeadlineIn(life)
}

// judgedAt is the judging node's fleet time at d past brokerAt.
func judgedAt(d time.Duration) fleettime.Clock { return measuredAt(brokerAt.Add(d), windowAhead) }

// Mutation: let ResetRow.Opens ignore the expiry and the late half goes red;
// judge it at the fleet's latest and the held half does.
func TestAResetLinkAnotherNodeIssuedNeverClosesEarly(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	owner := tokenOwner(t, rig, "sam.doe")
	life := credential.ResetLinkLifetime
	link, secret := issueResetUntil(t, rig, owner, mintedFor(life))
	row, err := rig.resetRow(t, link)
	if err != nil {
		t.Fatal(err)
	}
	if !row.Opens(secret, judgedAt(life)) {
		t.Errorf("a node %s ahead refused a reset link at its %s on the fleet's time",
			windowAhead, life)
	}
	if row.Opens(secret, judgedAt(life+windowLate)) {
		t.Errorf("a reset link opened once the fleet was surely past its %s", life)
	}
}

// Mutation: judge the first link's row at the fleet's latest and the held half
// goes red.
func TestAFirstPasswordLinkAnotherNodeMintedNeverClosesEarly(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	key := operationKey()
	person, err := iamdomain.CreatedPersonID(key)
	if err != nil {
		t.Fatal(err)
	}
	life := credential.EnrolmentLinkLifetime
	created, err := rig.create(iamdomain.Creation{
		PersonID: person, Kind: iam.KindPerson, Stage: iam.StageActive,
		Name: "Omar Ops", Email: "omar@example.com", Login: "omar.ops",
		Seat: rig.vacantSeat("ops-lead"), LinkExpiresAt: mintedFor(life),
		OpID: key, Reason: "a hire",
	})
	if err != nil || created.Outcome != statelog.OutcomeApplied || created.Link == nil {
		t.Fatalf("the create answered %+v (%v), want applied with a first link",
			created, err)
	}
	rig.drain()
	row, err := rig.resetRow(t, created.Link.Credential)
	if err != nil {
		t.Fatal(err)
	}
	if !row.Opens(created.Link.Secret, judgedAt(life)) {
		t.Errorf("a node %s ahead refused a first password link at its %s on the "+
			"fleet's time", windowAhead, life)
	}
	if row.Opens(created.Link.Secret, judgedAt(life+windowLate)) {
		t.Errorf("a first password link opened once the fleet was surely past its %s", life)
	}
}

// AN INVITATION IS OPEN UNTIL THE FLEET IS SURELY PAST IT, in Go and in SQL:
// the row's own predicate, the seat claims and the listing all read it on the
// same edge, the fleet's earliest.
//
// Mutation: bound openInvitation by the fleet's latest and the SQL halves go
// red; judge InvitationRow.Spent there and the Go half does.
func TestAnInvitationAnotherNodeIssuedNeverLapsesEarly(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	life := time.Hour
	issued := issueOnto(t, rig, "lena@example.com", "support-lead", mintedFor(life).Shown())
	rig.drain()
	reader := rig.reader(t)
	for _, at := range []struct {
		name string
		d    time.Duration
		open bool
	}{
		{"at its length on the fleet's time", life, true},
		{"once the fleet is surely past it", life + windowLate, false},
	} {
		fleet := judgedAt(at.d)
		row, err := rig.invitationRow(t, issued.ID)
		if err != nil {
			t.Fatal(err)
		}
		if row.Spent(fleet) == at.open {
			t.Errorf("%s the invitation reads spent %v, want %v", at.name,
				row.Spent(fleet), !at.open)
		}
		claims, err := reader.SeatClaims(t.Context(), fleet)
		if err != nil {
			t.Fatal(err)
		}
		claimed := slices.ContainsFunc(claims.Invitations, func(c iamdomain.SeatInvitation) bool {
			return c.Invitation == issued.ID
		})
		if claimed != at.open {
			t.Errorf("%s the seat claims hold the invitation %v, want %v", at.name,
				claimed, at.open)
		}
		page, err := reader.Invitations(t.Context(), iamdomain.InvitationsQuery{
			Fleet: fleet, Limit: iamdomain.MaxPageSize})
		if err != nil {
			t.Fatal(err)
		}
		listed := slices.ContainsFunc(page.Invitations, func(r iamdomain.InvitationRow) bool {
			return r.ID == issued.ID
		})
		if listed != at.open {
			t.Errorf("%s the open listing holds the invitation %v, want %v", at.name,
				listed, at.open)
		}
	}
}

// erringAt is the fleet's time on a node whose clock runs windowAhead past
// it, measured to within within and erring by err: it reads the fleet instant
// at as at+err.
func erringAt(at time.Time, err, within time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return at.Add(windowAhead) },
		func() (time.Duration, time.Duration, bool) { return windowAhead - err, within, true })
}

// windowJudge is one identity window's own predicate: whether a window ending
// at d still holds on c.
type windowJudge struct {
	name  string
	holds func(d fleettime.Deadline, c fleettime.Clock) bool
}

// windowJudges is every row predicate an identity window is judged by here.
func windowJudges() []windowJudge {
	const id, secret = "reset-1", "a-secret"
	return []windowJudge{
		{"a reset link", func(d fleettime.Deadline, c fleettime.Clock) bool {
			return iamdomain.ResetRow{ID: id, Kind: iam.KindPerson, Stage: iam.StageActive,
				Verifier: credential.ResetVerifier(id, secret), ExpiresAt: d}.Opens(secret, c)
		}},
		{"an invitation", func(d fleettime.Deadline, c fleettime.Clock) bool {
			return !iamdomain.InvitationRow{ExpiresAt: d}.Spent(c)
		}},
		{"a listed credential", func(d fleettime.Deadline, c fleettime.Clock) bool {
			return !iamdomain.CredentialRow{ExpiresAt: d}.Revoked(c)
		}},
		{"a session", func(d fleettime.Deadline, c fleettime.Clock) bool {
			return iamdomain.SessionRecord{ExpiresAt: d}.Live(c)
		}},
	}
}

// AN IDENTITY WINDOW IS HONOURED AT MOST FOUR CAPS LATE, AND NEVER EARLY: the
// minter's measure and the judge's each err by the whole of
// [fleettime.WindowClockErr], the minter's high and the judge's low, and the window
// still ends by four caps past its length; erring the other way, it holds to
// its length.
func TestAnIdentityWindowIsHonouredAtMostFourCapsLate(t *testing.T) {
	t.Parallel()
	const life, most = time.Hour, fleettime.WindowClockErr
	late := erringAt(brokerAt, most, most).DeadlineIn(life)
	early := erringAt(brokerAt, -most, most).DeadlineIn(life)
	for _, j := range windowJudges() {
		if !j.holds(late, erringAt(brokerAt.Add(life+4*most-time.Millisecond), -most, most)) {
			t.Errorf("%s ended before four caps past its %s, both measures erring by the cap", j.name, life)
		}
		if j.holds(late, erringAt(brokerAt.Add(life+4*most), -most, most)) {
			t.Errorf("%s held four caps past its %s, both measures erring by the cap", j.name, life)
		}
		if !j.holds(early, erringAt(brokerAt.Add(life-time.Millisecond), most, most)) {
			t.Errorf("%s ended before its %s on the fleet's time", j.name, life)
		}
	}
}

// A MEASURE WIDER THAN THE CAP COUNTS AS NONE: a judge whose clock runs
// windowAhead past the fleet's, measured exactly but to within a nanosecond
// more than [fleettime.WindowClockErr], reads its raw clock, so a window of an hour
// has passed at its start; at the cap the measure corrects it. Every row
// predicate, the SQL bound the listings read by, and the writer's own stamp.
//
// Mutation: drop the cap from any predicate, from openBound or from NewWriter
// and its half goes red.
func TestAMeasureWiderThanTheCapJudgesAnIdentityWindowOnTheRawClock(t *testing.T) {
	t.Parallel()
	const life, most = time.Hour, fleettime.WindowClockErr
	window := fleettime.StoredDeadline(brokerAt.Add(life))
	capped, wide := erringAt(brokerAt, 0, most), erringAt(brokerAt, 0, most+time.Nanosecond)
	for _, j := range windowJudges() {
		if !j.holds(window, capped) {
			t.Errorf("%s did not hold on a measure at the cap", j.name)
		}
		if j.holds(window, wide) {
			t.Errorf("%s held on a measure past the cap, as if it corrected a clock %s ahead",
				j.name, windowAhead)
		}
	}

	rig := newWriteRig(t)
	issued := issueOnto(t, rig, "lena@example.com", "support-lead", brokerAt.Add(life))
	rig.drain()
	for _, tc := range []struct {
		name  string
		fleet fleettime.Clock
		open  bool
	}{{"at the cap", capped, true}, {"past the cap", wide, false}} {
		page, err := rig.reader(t).Invitations(t.Context(), iamdomain.InvitationsQuery{
			Fleet: tc.fleet, Limit: iamdomain.MaxPageSize})
		if err != nil {
			t.Fatal(err)
		}
		if listed := slices.ContainsFunc(page.Invitations, func(r iamdomain.InvitationRow) bool {
			return r.ID == issued.ID
		}); listed != tc.open {
			t.Errorf("on a measure %s the open listing holds the invitation %v, want %v",
				tc.name, listed, tc.open)
		}
	}

	owner := tokenOwner(t, rig, "jane.doe")
	deps := rig.nodeDeps
	deps.Fleet = wide
	node, err := iamdomain.NewWriter(deps)
	if err != nil {
		t.Fatal(err)
	}
	minted, _, err := mintFor(t, rig, asOwnerOf(node, owner), iamdomain.TokenMint{
		PersonID: owner, Lifetime: life})
	if err != nil {
		t.Fatal(err)
	}
	if want := fleettime.StoredDeadline(brokerAt.Add(windowAhead + life)); !minted.ExpiresAt.Equal(want) {
		t.Errorf("a writer on a measure past the cap stamped %s, want its raw clock's %s",
			minted.ExpiresAt.Shown(), want.Shown())
	}
}
