package iamdomain_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// A SECOND FACTOR IS USED ONCE, AND ONLY WHILE IT STANDS: the record that says
// a code was used is refused where its snapshot holds the step or the code as
// used, where the credential was replaced or revoked since the check, and where
// the person may no longer act, with nothing published. The CONTROLS are the
// next step and another code of the set. Mutation: drop any arm of
// [iamdomain.FactorSpend.Of] and its row is recorded.
func TestASecondFactorIsUsedOnceAndOnlyWhileItStands(t *testing.T) {
	t.Parallel()
	revoke := func(id string) func(*writeRig, string) {
		return func(rig *writeRig, p string) {
			rig.setCredentials(p, func(held []iamdomain.Credential) []iamdomain.Credential {
				for i := range held {
					if held[i].ID == id {
						held[i].RevokedAt = brokerAt
					}
				}
				return held
			})
		}
	}
	for _, tc := range []struct {
		name  string
		since func(*writeRig, string)
		use   iamdomain.FactorSpend
		want  error
		left  int
	}{
		{name: "the next step", use: iamdomain.FactorSpend{Credential: "app", Step: 8}},
		{name: "a step used already", use: iamdomain.FactorSpend{Credential: "app", Step: 7},
			want: iamdomain.ErrFactorSpent},
		{name: "an app replaced since", use: iamdomain.FactorSpend{Credential: "app", Step: 8},
			since: revoke("app"), want: iamdomain.ErrFactorSpent},
		{name: "an app the person never held", use: iamdomain.FactorSpend{Credential: "other", Step: 8},
			want: iamdomain.ErrFactorSpent},
		{name: "a recovery code", use: iamdomain.FactorSpend{Credential: "codes", Verifier: "two"}, left: 2},
		{name: "a recovery code used already", use: iamdomain.FactorSpend{Credential: "codes", Verifier: "used"},
			want: iamdomain.ErrFactorSpent},
		{name: "a set of codes replaced since", use: iamdomain.FactorSpend{Credential: "codes", Verifier: "two"},
			since: revoke("codes"), want: iamdomain.ErrFactorSpent},
		{name: "a person suspended since", use: iamdomain.FactorSpend{Credential: "app", Step: 8},
			since: func(rig *writeRig, p string) {
				rig.does(func() error {
					_, err := rig.writer.SetStage(rig.t.Context(), p, iam.StageSuspended, operationKey(), "on leave")
					return err
				})
			}, want: iamdomain.ErrProofOver},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWriteRig(t)
			person := enrolForSessions(t, rig)
			rig.setCredentials(person, func(held []iamdomain.Credential) []iamdomain.Credential {
				return append(held, iamdomain.TOTPCredential("app", "sealed", 7),
					iamdomain.RecoveryCredential("codes", []string{"one", "two", "three"}))
			})
			if tc.since != nil {
				tc.since(rig, person)
			}
			end, err := rig.log.End(t.Context())
			if err != nil {
				t.Fatalf("read the log's end: %v", err)
			}
			tc.use.PersonID, tc.use.OpID, tc.use.Reason = person, operationKey(), "a sign-in"
			var spent iamdomain.FactorSpent
			err = rig.draining(func() (err error) {
				spent, err = rig.writer.SpendSecondFactor(t.Context(), tc.use)
				return err
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("recording the use answered %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				if after, err := rig.log.End(t.Context()); err != nil || after != end {
					t.Errorf("a refused use took the log from %d to %d (%v)", end, after, err)
				}
				return
			}
			if spent.Remaining != tc.left {
				t.Errorf("answered %d codes left, want %d", spent.Remaining, tc.left)
			}
			rig.drain()
			again := tc.use
			again.OpID = operationKey()
			if err := rig.draining(func() error {
				_, err := rig.writer.SpendSecondFactor(t.Context(), again)
				return err
			}); !errors.Is(err, iamdomain.ErrFactorSpent) {
				t.Errorf("the same use recorded twice answered %v, want %v", err, iamdomain.ErrFactorSpent)
			}
		})
	}
}

// A CREDENTIAL'S CARRIED FIELDS SURVIVE A USE: the record rewrites the one field
// a use changes and keeps the rest, a field a newer build wrote among them, and
// never the row it read. Mutation: write through the map the decide read and the
// first credential changes; rebuild it from the known fields and the unknown one
// goes.
func TestAUseChangesOneFieldOfACopy(t *testing.T) {
	t.Parallel()
	app := iamdomain.TOTPCredential("app", "sealed", 7)
	app.Extra["from_a_newer_build"] = []byte(`"kept"`)
	person := iamdomain.Person{Stage: iam.StageActive, Credentials: []iamdomain.Credential{app}}
	held, _, err := iamdomain.FactorSpend{Credential: "app", Step: 9}.Of(person)
	if err != nil {
		t.Fatal(err)
	}
	if got := held[0]; got.LastStep() != 9 || string(got.Extra["from_a_newer_build"]) != `"kept"` {
		t.Errorf("the record holds step %d and %v, want 9 and every other field", got.LastStep(), got.Extra)
	}
	if got := person.Credentials[0].LastStep(); got != 7 {
		t.Errorf("the row the decide read now says step %d, want 7", got)
	}
	codes := iamdomain.RecoveryCredential("codes", []string{"one", "two"})
	if got := codes.RecoveryVerifiers(); !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("the codes read back as %v", got)
	}
}
