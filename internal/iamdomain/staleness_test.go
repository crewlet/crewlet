package iamdomain_test

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// A VOUCH STATES BOTH FACTS, the lag and a deferral covering that person's
// bucket, and Resolve reads the same two. Lag alone misses a caught-up node
// holding that person's newer record; any deferral at all would refuse every
// bound credential for a whole rolling upgrade. This case holds the LAG half
// and the deferral half's control (a node that retained nothing covers
// nobody); the deferral half needs a real applier: internal/engine's
// TestARetainedRecordCoversExactlyItsPersonsBucket.
func TestAVouchIsTheLagAndNoDeferralWhereNothingIsRetained(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	someone := uuid.Must(uuid.NewV7()).String()
	enrolSarah(t, rig, someone)
	reader, err := iamdomain.NewReader(iamdomain.ReaderOptions{
		DB:  rig.db.Reader(),
		Lag: func() time.Duration { return 90 * time.Second },
	})
	if err != nil {
		t.Fatalf("build the reader: %v", err)
	}
	for _, tc := range []struct{ login, holder string }{
		{"sarah.chen", someone},
		{"nobody.at.all", ""},
	} {
		seen, vouch, err := reader.PersonByLoginVouched(t.Context(), tc.login)
		if err != nil {
			t.Fatalf("PersonByLoginVouched(%s): %v", tc.login, err)
		}
		if seen.ID != tc.holder {
			t.Errorf("%s resolved to %q, want %q", tc.login, seen.ID, tc.holder)
		}
		if vouch.Lag != 90*time.Second {
			t.Errorf("%s: lag %s, want the applier's 90s", tc.login, vouch.Lag)
		}
		if vouch.Deferred {
			t.Errorf("%s: a deferral on a node that retained nothing", tc.login)
		}
	}
	// AND RESOLVE READS THE SAME TWO, so a token and a cookie are never told
	// different things about one person.
	identity, err := reader.Resolve(t.Context(), "no-such-lineage", someone)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if identity.Lag != 90*time.Second || identity.Deferred {
		t.Errorf("Resolve answered lag %s deferred %v, want 90s and false",
			identity.Lag, identity.Deferred)
	}
}

// THE LAG IS READ BEFORE THE ROWS IT VOUCHES FOR, in every read a caller decides
// on. The copy here catches up as its lag is asked: rows read after hold the
// record it just applied, and rows read before would be vouched for as current
// without it. Mutation: read the lag after the snapshot in any of them, and
// its case answers what was true before that record at a lag of nothing.
func TestALagNeverVouchesForRowsReadBeforeIt(t *testing.T) {
	t.Parallel()
	type read func(*iamdomain.Reader) (lag time.Duration, caughtUp bool, err error)
	narrowed := func(grants []iam.Grant) bool {
		return slices.Equal(grants, []iam.Grant{iam.GrantDoclet})
	}
	narrow := func(rig *writeRig, person string) {
		if err := rig.draining(func() error {
			_, err := rig.writer.UpdatePerson(rig.t.Context(), iamdomain.PersonUpdate{
				PersonID: person, OpID: operationKey(), Reason: "stepped back",
				Apply: func(p iamdomain.Person) (iamdomain.Person, error) {
					p.Grants = []iam.Grant{iam.GrantDoclet}
					return p, nil
				},
			})
			return err
		}); err != nil {
			rig.t.Fatalf("narrow the person's grants: %v", err)
		}
	}
	wall := time.Now().UTC()
	for name, setUp := range map[string]func(t *testing.T, rig *writeRig, person string) (func(), read){
		"a session by its bearer": func(t *testing.T, rig *writeRig, person string) (func(), read) {
			lineage := rig.openSession(person, wall.Add(24*time.Hour))
			return func() { rig.closeSession(person, lineage, "logout") },
				func(r *iamdomain.Reader) (time.Duration, bool, error) {
					identity, err := r.Resolve(t.Context(), lineage, person)
					return identity.Lag, identity.Session.Ended, err
				}
		},
		"a session by its name": func(t *testing.T, rig *writeRig, person string) (func(), read) {
			lineage := rig.openSession(person, wall.Add(24*time.Hour))
			end, err := rig.end(t.Context())
			if err != nil {
				t.Fatalf("read the log's end: %v", err)
			}
			return func() { rig.closeSession(person, lineage, "logout") },
				func(r *iamdomain.Reader) (time.Duration, bool, error) {
					held, err := r.SessionStanding(t.Context(), lineage, end)
					return held.Vouch.Lag, held.Owner == person && !held.EndedAt.IsZero(), err
				}
		},
		"a login's row": func(t *testing.T, rig *writeRig, person string) (func(), read) {
			return func() { narrow(rig, person) },
				func(r *iamdomain.Reader) (time.Duration, bool, error) {
					seen, vouch, err := r.PersonByLoginVouched(t.Context(), "sarah.chen")
					return vouch.Lag, narrowed(seen.Grants), err
				}
		},
		"a seat's holder": func(t *testing.T, rig *writeRig, person string) (func(), read) {
			return func() { narrow(rig, person) },
				func(r *iamdomain.Reader) (time.Duration, bool, error) {
					holder, held, err := r.Requester(t.Context(), "sarah-chen")
					return holder.Vouch.Lag, held && narrowed(holder.Grants), err
				}
		},
		"a machine token": func(t *testing.T, rig *writeRig, person string) (func(), read) {
			_, token, err := mintFor(t, rig, asOwner(rig, person), iamdomain.TokenMint{PersonID: person})
			if err != nil {
				t.Fatalf("mint: %v", err)
			}
			return func() { narrow(rig, person) },
				func(r *iamdomain.Reader) (time.Duration, bool, error) {
					row, err := r.MachineToken(t.Context(), token.ID)
					return row.Lag, narrowed(row.Owner.Grants), err
				}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWriteRig(t)
			person := uuid.Must(uuid.NewV7()).String()
			enrolSarah(t, rig, person)
			catchUp, read := setUp(t, rig, person)
			var once sync.Once
			reader, err := iamdomain.NewReader(iamdomain.ReaderOptions{
				DB: rig.db.Reader(), Reached: rig.waiter.Reached,
				Lag: func() time.Duration { once.Do(catchUp); return 0 },
			})
			if err != nil {
				t.Fatalf("build the reader: %v", err)
			}
			if lag, caughtUp, err := read(reader); err != nil || lag != 0 || !caughtUp {
				t.Errorf("read at a lag of %s, holding the record applied by then = %v (%v), want it held",
					lag, caughtUp, err)
			}
		})
	}
}
