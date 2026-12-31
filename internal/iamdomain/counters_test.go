package iamdomain_test

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/store"
)

// AN END IS ABOVE EVERY NUMBER GIVEN OUT BEFORE IT by a clock that wasn't ahead of its
// own, whatever these rows hold, on a node with no measure of its clock too where these
// rows applied a newer record. On rows and a log that came back from an older copy it need not
// be: whatever has a row there is below what they hold, and what has none ends with the key that
// signed it (`POST /iam/invalidate-all`).
//
// Mutations: count up from the row, and no second end is above the first; hold an
// unmeasured clock to nothing, and that node's isn't. Each end by its own: a
// suspension or a password change that counts up by one.
func TestAnEndIsAboveEveryNumberGivenOut(t *testing.T) {
	t.Parallel()
	later := brokerAt.Add(time.Minute)
	clock := func(at time.Time, measured bool) fleettime.Clock {
		return fleettime.New(func() time.Time { return at },
			func() (time.Duration, time.Duration, bool) { return 0, 0, measured })
	}
	for _, tc := range []struct {
		name, sets string
		end        func(t *testing.T, w *iamdomain.Writer, person, op string) error
	}{
		{"a suspension's, taken back", `UPDATE iam_revocation_epochs SET epoch = 0`,
			func(t *testing.T, w *iamdomain.Writer, person, op string) error {
				if _, err := w.SetStage(t.Context(), person, iam.StageSuspended, op, "a case"); err != nil {
					return err
				}
				_, err := w.SetStage(t.Context(), person, iam.StageActive, op+"-back", "a case")
				return err
			}},
		{"a password change's", `UPDATE iam_revocation_epochs SET epoch = 0`,
			func(t *testing.T, w *iamdomain.Writer, person, op string) error {
				id := uuid.Must(uuid.NewV7()).String()
				_, err := w.SetPassword(t.Context(), iamdomain.PasswordSet{PersonID: person, CredentialID: id,
					Verifier: sealedDigest(person, id, "a case"), OpID: op, Reason: "a case"})
				return err
			}},
		{"a person's", `UPDATE iam_revocation_epochs SET epoch = 0`,
			func(t *testing.T, w *iamdomain.Writer, person, op string) error {
				_, err := w.Revoke(t.Context(), person, op, "signed out everywhere")
				return err
			}},
		{"everybody's", `UPDATE iam_session_generation SET generation = 0`,
			func(t *testing.T, w *iamdomain.Writer, _, op string) error {
				_, err := w.InvalidateAll(t.Context(), op, "a case")
				return err
			}},
	} {
		// The newest record is planted: the broker stamps the rig's own on its clock.
		test := func(t *testing.T, second fleettime.Clock, newest time.Time) {
			t.Parallel()
			rig := newWriteRig(t)
			person := tokenOwner(t, rig, "jane.doe")
			endAt := func(on fleettime.Clock, op string) {
				t.Helper()
				w := rig.writer.As(principalNamed("ana.admin", iam.KindPerson, iam.AllGrants))
				w.Fleet = on
				if err := rig.draining(func() error { return tc.end(t, w, person, op) }); err != nil {
					t.Fatalf("end: %v", err)
				}
				rig.drain()
			}
			endAt(clock(brokerAt, true), "op-end-1")
			signer, cookie := openSession(t, rig, person)
			_, token, err := mintFor(t, rig, asOwner(rig, person), iamdomain.TokenMint{PersonID: person, Label: "ci"})
			if err != nil {
				t.Fatalf("mint: %v", err)
			}
			plant(t, rig, tc.sets)
			plant(t, rig, `UPDATE statelog_cursor SET newest_stored_at = ?`, store.EncodeTime(newest))
			if v := signer.Validate(t.Context(), rig.reader(t), cookie); v.Row != session.RowValid {
				t.Fatalf("before the end the session is %q (%s), want it live", v.Row, v.Detail)
			}
			if c := checked(t, rig, token); c.Answer != credential.TokenValid {
				t.Fatalf("before the end the token is %v (%s), want it valid", c.Answer, c.Detail)
			}

			endAt(second, "op-end-2")
			if v := signer.Validate(t.Context(), rig.reader(t), cookie); v.Row != session.RowEnded {
				t.Errorf("after the end the session is %q (%s), want it ended", v.Row, v.Detail)
			}
			if c := checked(t, rig, token); c.Answer != credential.TokenRefused {
				t.Errorf("after the end the token is %v (%s), want it refused", c.Answer, c.Detail)
			}
			if at := rig.counters(person); max(at.Epoch, at.Generation) != uint64(later.UnixMilli()) {
				t.Errorf("the end took %+v, want %d: the fleet's time", at, later.UnixMilli())
			}
		}
		t.Run(tc.name, func(t *testing.T) { test(t, clock(later, true), brokerAt) })
		t.Run(tc.name+" on a node with no measure, years ahead", func(t *testing.T) {
			test(t, clock(later.AddDate(3, 0, 0), false), later)
		})
	}
}

// numbering is a fleet's two counters as one rule moves them, over one log.
type numbering struct {
	next                func(last uint64) uint64
	epochs, generations []uint64 // by log position, what the rows hold
	bearers             []session.Bearer
	invalidated         uint64
	endedAt             map[int]uint64 // by bearer, where its row was stamped
}

// WHAT A NUMBER ANSWERS NEVER DEPENDS ON ITS SIZE: every node at every position
// answers every session as it does where each end counts up by one. The clocks run ahead, behind and unmeasured,
// ends lie milliseconds or months apart, and a session is opened from rows that are some records behind.
//
// Mutation: cut a number to 32 bits, which holds seven weeks of milliseconds.
func TestTheNumbersAnswerAsACountDoes(t *testing.T) {
	t.Parallel()
	const histories, records = 3000, 14
	var ended, valid int
	for seed := range uint64(histories) {
		r := rand.New(rand.NewPCG(seed, 11))
		at := brokerAt
		clocks := make([]fleettime.Clock, 3)
		for i := range clocks {
			skew := time.Duration(r.IntN(7200)-3600) * time.Second
			within, measured := time.Duration(r.IntN(5000))*time.Millisecond, r.IntN(4) > 0
			clocks[i] = fleettime.New(func() time.Time { return at.Add(skew) },
				func() (time.Duration, time.Duration, bool) { return skew, within, measured })
		}
		var node int
		rules := []*numbering{
			{next: func(last uint64) uint64 { return last + 1 }},
			{next: func(last uint64) uint64 { return clocks[node].NumberPast(last, time.Time{}) }},
		}
		for _, n := range rules {
			n.epochs, n.generations, n.endedAt = []uint64{0}, []uint64{0}, map[int]uint64{}
		}
		for position := 1; position <= records; position++ {
			at = at.Add(time.Duration(r.IntN(3)) * time.Millisecond)
			if r.IntN(4) == 0 {
				at = at.AddDate(0, r.IntN(5), 0)
			}
			node = r.IntN(len(clocks))
			kind, behind := r.IntN(4), r.IntN(min(position, 4))
			for _, n := range rules {
				n.record(kind, position, behind)
			}
		}
		for applied := range records + 1 {
			for i := range rules[0].bearers {
				count, number := rules[0].answers(i, applied), rules[1].answers(i, applied)
				if count != number {
					t.Fatalf("history %d: rows through %d answer session %d %q, and a count %q", seed, applied, i, number, count)
				}
				switch number {
				case session.RowEnded:
					ended++
				case session.RowValid:
					valid++
				}
			}
		}
	}
	if ended == 0 || valid == 0 {
		t.Errorf("%d answers ended a session and %d let one stand, want both", ended, valid)
	}
}

// record appends one record: an end of the person's sessions, one of everybody's,
// or a session opened from rows that are behind records short of the log's end.
// An end is arbitrated, so it is always decided on the counter's newest value.
func (n *numbering) record(kind, position, behind int) {
	epoch, generation := n.epochs[position-1], n.generations[position-1]
	switch kind {
	case 0:
		previous := epoch
		epoch = n.next(epoch)
		for i, b := range n.bearers {
			if n.endedAt[i] == 0 && b.Epoch >= previous && b.Epoch < epoch && b.StartPosition >= n.invalidated {
				n.endedAt[i] = uint64(position)
			}
		}
	case 1:
		generation = n.next(generation)
		n.invalidated = uint64(position)
	default:
		n.bearers = append(n.bearers, session.Bearer{Person: "jane", StartPosition: uint64(position),
			Epoch: n.epochs[position-1-behind], Generation: n.generations[position-1-behind]})
	}
	n.epochs, n.generations = append(n.epochs, epoch), append(n.generations, generation)
}

// answers is the row a node whose rows stand at applied puts bearer i on.
func (n *numbering) answers(i, applied int) session.Row {
	b, through := n.bearers[i], uint64(applied)
	identity := session.Identity{Applied: through, Generation: n.generations[applied],
		Person: session.PersonRow{Found: true, Stage: iam.StageActive, Epoch: n.epochs[applied]}}
	if b.StartPosition <= through {
		stamped := n.endedAt[i]
		identity.Session = session.LineageRow{Found: true, Epoch: b.Epoch, Ended: stamped > 0 && stamped <= through}
	}
	return session.Standing(b, identity, nil).Row
}
