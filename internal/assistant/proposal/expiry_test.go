package proposal_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
)

// capErr is the most a node's measure may err by and still correct a
// proposal's clock.
const capErr = fleettime.WindowClockErr

// nodeAt is a node's clock when the fleet's true time is fleet: its own clock
// runs skew from the fleet's, and its measure of that is off by err, known
// within. Its edges are fleet-err-within and fleet-err+within.
func nodeAt(fleet time.Time, skew, err, within time.Duration) fleettime.Clock {
	return fleettime.New(func() time.Time { return fleet.Add(skew) },
		func() (time.Duration, time.Duration, bool) { return skew + err, within, true })
}

// minted is a server write proposed on c, as the store reads it back.
func minted(t *testing.T, c fleettime.Clock) assistantdomain.Proposal {
	t.Helper()
	d := draft()
	d.Clock = c
	n, err := proposal.New(d)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return stored(d, n)
}

// expiredOn reports whether p has expired on the judge's one reading, its own
// raw clock at now, failing t where the judges of it disagree: StateNow,
// Within, Lapsed, the time left a timer waits, and the store's bound.
func expiredOn(t *testing.T, p assistantdomain.Proposal, judge fleettime.Clock, now time.Time) bool {
	t.Helper()
	judge = judge.Pinned()
	expired := proposal.StateNow(p, judge, coord.LogAt(now)) == wire.ProposalExpired
	byBound := !p.ExpiresAt.Shown().After(proposal.ExpiredBy(judge)) //fixedwait:stated instants fixed clocks set
	switch {
	case proposal.Within(p, judge) == expired:
		t.Errorf("StateNow says expired %v and Within says within %v", expired, !expired)
	case proposal.Lapsed([]assistantdomain.Proposal{p}, judge, coord.LogAt(now)) != expired:
		t.Errorf("StateNow says expired %v and Lapsed disagrees", expired)
	case (proposal.ExpiresIn(p.ExpiresAt, judge) == 0) != expired:
		t.Errorf("StateNow says expired %v and %s is left to wait", expired, proposal.ExpiresIn(p.ExpiresAt, judge))
	case byBound != expired:
		t.Errorf("StateNow says expired %v and the store's bound selects it %v", expired, byBound)
	}
	return expired
}

// A PROPOSAL IS NEVER APPROVED, NOR SHOWN PROPOSED, PAST ITS LAPSE on a node
// behind, and expires at most 4·fleettime.WindowClockErr and the second it is held
// to early on a node ahead: both edges pinned with each measure off by the
// whole cap. The judge's own raw clock runs three minutes behind, so a judge
// that read it rather than the fleet's time goes red. Mutation: judge on the
// raw now, mint or judge without the cap, or round the expiry up.
func TestAProposalExpiresNeverLateAndAtMostFourCapsEarly(t *testing.T) {
	t.Parallel()
	behind := func(at time.Time, err time.Duration) (fleettime.Clock, time.Time) {
		return nodeAt(at, -3*time.Minute, err, capErr), at.Add(-3 * time.Minute)
	}
	// NEVER LATE: minted where the earliest edge is the true time, judged
	// where the latest is.
	p := minted(t, nodeAt(noon, 40*time.Minute, -capErr, capErr))
	if !p.ExpiresAt.Equal(lapseAt(noon.Add(proposal.TTL))) {
		t.Fatalf("minted at the true noon's earliest edge, it expires at %v, want %v",
			p.ExpiresAt.Shown(), noon.Add(proposal.TTL))
	}
	if c, now := behind(noon.Add(proposal.TTL-time.Nanosecond), capErr); expiredOn(t, p, c, now) {
		t.Error("expired before its lapse on a node whose latest edge is the true time")
	}
	if c, now := behind(noon.Add(proposal.TTL), capErr); !expiredOn(t, p, c, now) {
		t.Error("still proposed at its lapse: a node behind honours it late")
	}
	// AT MOST 4·CAP + 1 s EARLY: minted a hair before a second turns, at the
	// earliest edge two caps below the truth, and judged two caps above it.
	made := noon.Add(time.Second - time.Millisecond)
	early := minted(t, nodeAt(made, 40*time.Minute, capErr, capErr))
	if c, now := behind(made.Add(proposal.TTL-4*capErr-time.Second), -capErr); expiredOn(t, early, c, now) {
		t.Errorf("expired more than %s early", 4*capErr+time.Second)
	}
	if c, now := behind(noon.Add(proposal.TTL-4*capErr-time.Nanosecond), -capErr); expiredOn(t, early, c, now) {
		t.Error("expired before both measures' whole error had run")
	}
	if c, now := behind(noon.Add(proposal.TTL-4*capErr), -capErr); !expiredOn(t, early, c, now) {
		t.Error("still proposed once its lapse is within the judge's latest edge")
	}
}

// A MEASURE ERRING PAST fleettime.WindowClockErr NEVER STRETCHES A PROPOSAL'S
// WINDOW: within the cap and objstore.AssumedClockSkew, the mint and the judge
// both read their own clocks (here true), so the proposal waits its whole TTL
// rather than up to four such errors less. Mutation: mint, judge or bound
// without the cap and the early instant reads expired.
func TestAMeasurePastTheCapNeverStretchesAProposalsWindow(t *testing.T) {
	t.Parallel()
	wide := 3 * capErr
	made := noon.Add(time.Second - time.Millisecond)
	p := minted(t, nodeAt(made, 0, wide, wide))
	if !p.ExpiresAt.Equal(lapseAt(noon.Add(proposal.TTL))) {
		t.Fatalf("minted on a measure past the cap, it expires at %v, want %v on the raw clock",
			p.ExpiresAt.Shown(), noon.Add(proposal.TTL))
	}
	judge := func(at time.Time) bool { return expiredOn(t, p, nodeAt(at, 0, -wide, wide), at) }
	if judge(made.Add(proposal.TTL - 4*capErr - time.Second)) {
		t.Errorf("expired %s early on a measure the cap refuses", 4*capErr+time.Second)
	}
	if judge(noon.Add(proposal.TTL - time.Nanosecond)) {
		t.Error("expired before its lapse on true raw clocks")
	}
	if !judge(noon.Add(proposal.TTL)) {
		t.Error("still proposed at its lapse on true raw clocks")
	}
}

// A DRAFT ON NO CLOCK IS REFUSED, naming the field: an expiry minted on a
// clock nobody built would be the wall clock's, the fleet's correction lost.
func TestADraftOnNoClockIsRefused(t *testing.T) {
	t.Parallel()
	d := draft()
	d.Clock = fleettime.Clock{}
	if _, err := proposal.New(d); !errors.Is(err, proposal.ErrInvalid) ||
		!strings.Contains(err.Error(), "Draft.Clock") {
		t.Errorf("a draft with no clock answered %v, want ErrInvalid naming Draft.Clock", err)
	}
}

// THE DIGEST'S BYTES ARE THE EXPIRY'S SECOND, unchanged by its retype to a
// Lapse: a proposal recorded by an earlier build verifies on this one. Golden:
// the digest is a literal, computed apart from this package.
func TestAProposalsDigestBindsTheSecondItShows(t *testing.T) {
	t.Parallel()
	const golden = "sha256:682d4f68f07a910b2cc1547c1dda1c75925fb2d3b86e55d942bd0c77665b2b40"
	for _, expires := range []time.Time{noon.Add(proposal.TTL), noon.Add(proposal.TTL + 999*time.Millisecond)} {
		got, err := proposal.Digest(proposal.Fields{
			Owner:        uuid.MustParse("00000000-0000-4000-8000-000000000001"),
			Conversation: uuid.MustParse("00000000-0000-4000-8000-000000000002"),
			Turn:         uuid.MustParse("00000000-0000-4000-8000-000000000003"),
			Proposal:     uuid.MustParse("00000000-0000-4000-8000-000000000004"),
			Scope:        wire.ScopeServer, Tool: "create_task", Act: "create_work_item",
			RequestDigest: strings.Repeat("a", 64), SourceRevision: "task:ENG-1@3",
			ExpiresAt: lapseAt(expires),
		})
		if err != nil || got != golden {
			t.Errorf("expiring %v, the digest is %q, %v; want %q", expires, got, err, golden)
		}
	}
}
