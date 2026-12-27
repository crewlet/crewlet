package iamdomain_test

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// EVERY LIVE SESSION OF AN ISSUER'S SIGN-IN IS LISTED, AND NO OTHER: not one opened
// another way, one closed, one past its deadline, nor one a counter ended with no word
// on its row. And an absence counts only on rows at the log's end. Mutation: leave the
// check out of the row the applier writes, a condition out of the read, or the vouch
// out, or fail on one that doesn't decode or leave it out, and a case goes red.
func TestTheSessionsAnIssuerIsAskedAboutAreTheLiveOnes(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	since := fleettime.New(func() time.Time { return time.Now().Add(-time.Minute) }, nil).Proved()
	open := func(check string, lives time.Duration) string {
		t.Helper()
		lineage := uuid.Must(uuid.NewV7()).String()
		in := iamdomain.SessionStart{Lineage: lineage, Person: person, Proof: rig.proved(person),
			AbsoluteExpiresAt: fleettime.StoredDeadline(time.Now().UTC().Add(lives)),
			OpID:              "session:" + lineage}
		if check != "" {
			in.IssuerCheck = session.IssuerCheck{ID: check, Since: since}
		}
		if err := rig.draining(func() error {
			_, err := rig.writer.OpenSession(t.Context(), in)
			return err
		}); err != nil {
			t.Fatalf("open: %v", err)
		}
		rig.drain()
		return lineage
	}
	list := func(at time.Time, past uint64) ([]iamdomain.IssuerCheckedSession, bool) {
		t.Helper()
		end, err := rig.end(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got, vouched, err := rig.reader(t).IssuerCheckedSessions(t.Context(), fleetAt(at), end+past)
		if err != nil {
			t.Fatalf("IssuerCheckedSessions: %v", err)
		}
		return got, vouched
	}
	lineages := func(rows []iamdomain.IssuerCheckedSession) []string {
		var out []string
		for _, row := range rows {
			out = append(out, row.Lineage)
		}
		return out
	}

	first, closed, short := open("check-1", 8*time.Hour), open("check-2", 8*time.Hour), open("check-3", time.Hour)
	replacement := open("check-1", 8*time.Hour)
	open("", 8*time.Hour)
	if err := rig.draining(func() error {
		_, err := rig.writer.CloseSession(t.Context(), closed, person, "signed out", "close:"+closed)
		return err
	}); err != nil {
		t.Fatalf("close: %v", err)
	}
	rig.drain()

	got, vouched := list(time.Now(), 0)
	want := []string{first, replacement, short}
	slices.Sort(want[:2])
	if !vouched || !slices.Equal(lineages(got), want) {
		t.Fatalf("listed %v (vouched %v), want %v", lineages(got), vouched, want)
	}
	for _, row := range got {
		if row.PersonID != person || !row.Check.Since.Equal(since) {
			t.Errorf("listed %+v, want %s's with the sign-in's instant", row, person)
		}
	}
	if got, _ := list(time.Now().Add(2*time.Hour), 0); !slices.Equal(lineages(got), want[:2]) {
		t.Errorf("past one's deadline: %v, want %v", lineages(got), want[:2])
	}
	if _, vouched := list(time.Now(), 1); vouched {
		t.Error("rows short of the log's end were vouched for")
	}

	// ONE THAT DOESN'T DECODE hides no other, and is listed with nothing to ask by.
	plant(t, rig, `UPDATE iam_sessions SET document = '{' WHERE lineage = ?`, short)
	if got, vouched := list(time.Now(), 0); !vouched || !slices.Equal(lineages(got), want) || !got[2].Check.IsZero() {
		t.Errorf("beside one that doesn't decode: %+v (vouched %v), want %v, the last with no check", got, vouched, want)
	}

	if err := rig.draining(func() error {
		_, err := rig.writer.InvalidateAll(t.Context(), "invalidate:1", "suite")
		return err
	}); err != nil {
		t.Fatalf("invalidate: %v", err)
	}
	rig.drain()
	if got, _ := list(time.Now(), 0); len(got) != 0 {
		t.Errorf("after every session was ended: %v", lineages(got))
	}
}
