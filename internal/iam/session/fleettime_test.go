package session_test

import (
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// edges is a node's fleet time: its clock reads the fleet's own, its measure
// erring by err either side.
type edges struct {
	mu  sync.Mutex
	at  time.Time
	err time.Duration
}

// clock is e as a node's fleet time.
func (e *edges) clock() fleettime.Clock {
	return fleettime.New(func() time.Time {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.at
	}, func() (time.Duration, time.Duration, bool) {
		e.mu.Lock()
		defer e.mu.Unlock()
		return 0, e.err, true
	})
}

// reads sets the edges to the fleet's time at, erring by err either side.
func (e *edges) reads(at time.Time, err time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.at, e.err = at, err
}

// A DEADLINE ANOTHER NODE SIGNED IS NEVER READ AS PASSED EARLY: the signing
// node stamps the session's deadlines at the latest the fleet's time can be,
// the validating node judges them at the earliest, so the two measures'
// errors lengthen a deadline and never shorten it (ADR-0203). Both the idle
// deadline and the absolute one, each the first to pass in its own case.
// Mutation: judge at the latest, or stamp at the earliest, and the session
// is ended inside its window.
func TestADeadlineAnotherNodeSignedIsNeverReadAsPassedEarly(t *testing.T) {
	t.Parallel()
	fleet := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		limits session.Limits
		window time.Duration
	}{
		{"the idle deadline", session.Limits{Lifetime: absolute, Idle: 15 * time.Minute}, 15 * time.Minute},
		{"the absolute deadline", session.Limits{Lifetime: time.Hour, Idle: 2 * time.Hour}, time.Hour},
	} {
		limits := func() session.Limits { return tc.limits }
		signing, judging := &edges{}, &edges{}
		signing.reads(fleet, 3*time.Second)
		signer, err := session.New(session.Options{Material: keyring(), Clock: signing.clock(), Limits: limits})
		if err != nil {
			t.Fatalf("%s: build the signing node's signer: %v", tc.name, err)
		}
		judge, err := session.New(session.Options{Material: keyring(), Clock: judging.clock(), Limits: limits})
		if err != nil {
			t.Fatalf("%s: build the judging node's signer: %v", tc.name, err)
		}
		signedIn := signer.Clock().Started()
		cookie, err := signer.Mint(session.Mint{
			Lineage: uuid.Must(uuid.NewV7()), Person: personID, Epoch: 3, Generation: 1, StartPosition: startPos,
			SignedInAt: signedIn, AbsoluteExpiresAt: signedIn.Deadline(tc.limits.Lifetime),
		})
		if err != nil {
			t.Fatalf("%s: mint: %v", tc.name, err)
		}
		dir := &directory{identity: session.Identity{
			Applied: startPos, Generation: 1,
			Session: session.LineageRow{Found: true, Epoch: 3},
			Person:  session.PersonRow{Found: true, Epoch: 3, Stage: iam.StageActive, Login: "sarah.chen"},
		}}
		// Inside what the two measures' errors allow, which is late by the
		// fleet's time and never early: a second past the window, judged by
		// a node erring a second (the signer's latest stamp keeps it in), and
		// the window's end, judged by one erring 5 s (its earliest keeps it in).
		for _, at := range []struct{ at, err time.Duration }{{tc.window + time.Second, time.Second},
			{tc.window, 5 * time.Second}} {
			judging.reads(fleet.Add(at.at), at.err)
			if got := judge.Validate(t.Context(), dir, cookie); got.Row != session.RowValid {
				t.Errorf("%s: a session %s into a %s window, judged erring %s, was ended: %s (%s)", tc.name,
					at.at, tc.window, at.err, got.Row, got.Detail)
			}
		}
		// Once the judge's earliest passes the signer's latest plus the window.
		judging.reads(fleet.Add(tc.window+6*time.Second), 0)
		if got := judge.Validate(t.Context(), dir, cookie); got.Row != session.RowEnded {
			t.Errorf("%s: a session past its window on every clock was served: %s", tc.name, got.Row)
		}
	}
}

// A MEASURE WIDER THAN THE CAP COUNTS AS NONE: a session of an hour, judged at
// its start by a node two hours ahead, measured exactly but to within a
// nanosecond more than [fleettime.WindowClockErr], reads ended on the raw clock; at
// the cap the measure corrects it and the session stands.
//
// Mutation: build the signer on the clock as handed, and this is red.
func TestASessionIsJudgedOnTheRawClockPastTheMeasuresCap(t *testing.T) {
	t.Parallel()
	fleet := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	const ahead = 2 * time.Hour
	limits := func() session.Limits { return session.Limits{Lifetime: time.Hour, Idle: ahead} }
	signer, err := session.New(session.Options{Material: keyring(), Limits: limits,
		Clock: fleettime.New(func() time.Time { return fleet }, nil)})
	if err != nil {
		t.Fatal(err)
	}
	signedIn := signer.Clock().Started()
	cookie, err := signer.Mint(session.Mint{
		Lineage: uuid.Must(uuid.NewV7()), Person: personID, Epoch: 3, Generation: 1, StartPosition: startPos,
		SignedInAt: signedIn, AbsoluteExpiresAt: signedIn.Deadline(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := &directory{identity: session.Identity{
		Applied: startPos, Generation: 1,
		Session: session.LineageRow{Found: true, Epoch: 3},
		Person:  session.PersonRow{Found: true, Epoch: 3, Stage: iam.StageActive, Login: "sarah.chen"},
	}}
	for _, tc := range []struct {
		within time.Duration
		want   session.Row
	}{{fleettime.WindowClockErr, session.RowValid}, {fleettime.WindowClockErr + time.Nanosecond, session.RowEnded}} {
		judge, err := session.New(session.Options{Material: keyring(), Limits: limits,
			Clock: fleettime.New(func() time.Time { return fleet.Add(ahead) },
				func() (time.Duration, time.Duration, bool) { return ahead, tc.within, true })})
		if err != nil {
			t.Fatal(err)
		}
		if got := judge.Validate(t.Context(), dir, cookie); got.Row != tc.want {
			t.Errorf("a session at its start, judged on a measure within %s, is %s (%s), want %s",
				tc.within, got.Row, got.Detail, tc.want)
		}
	}
}
