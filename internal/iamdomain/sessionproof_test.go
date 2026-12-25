package iamdomain_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// proved is the proof of person's password, given one here if they hold none:
// what a session whose case is not about its proof opens on.
func (r *writeRig) proved(person string) iamdomain.SessionProof {
	r.t.Helper()
	id := "password-" + person
	r.setCredentials(person, func(held []iamdomain.Credential) []iamdomain.Credential {
		for _, c := range held {
			if c.Method == iamdomain.MethodPassword && c.RevokedAt.IsZero() {
				id = c.ID
				return held
			}
		}
		return append(held, iamdomain.Credential{V: iamdomain.DocumentVersion, ID: id,
			Method: iamdomain.MethodPassword, Verifier: sealedDigest(person, id, "argon")})
	})
	return iamdomain.SessionProof{Password: id}
}

// setCredentials rewrites one person's credentials and applies the record.
func (r *writeRig) setCredentials(person string,
	form func([]iamdomain.Credential) []iamdomain.Credential) {

	r.t.Helper()
	if err := r.draining(func() error {
		_, err := r.writer.SetCredentials(r.t.Context(), iamdomain.CredentialSet{
			PersonID: person, OpID: operationKey(), Reason: "a case's credentials",
			Apply: func(held []iamdomain.Credential) ([]iamdomain.Credential, error) {
				return form(slices.Clone(held)), nil
			},
		})
		return err
	}); err != nil {
		r.t.Fatalf("set the credentials of %s: %v", person, err)
	}
	r.drain()
}

// A SESSION OPENS ONLY WHILE WHAT WAS PROVED FOR IT HOLDS, judged in the
// snapshot its epoch is read from. The CONTROLS are what changes nothing
// about the proof: a digest rewritten in place, a second factor the issuer's
// sign-in was not asked. Mutation: leave the judgement out of OpenSession and
// every refused case opens.
func TestASessionOpensOnlyWhileWhatWasProvedForItHolds(t *testing.T) {
	t.Parallel()
	const app, codes, link = "the-app", "the-codes", "issuer-blind"
	password := func(p string) iamdomain.SessionProof {
		return iamdomain.SessionProof{Password: "password-" + p}
	}
	with := func(factor string) func(string) iamdomain.SessionProof {
		return func(p string) iamdomain.SessionProof {
			return iamdomain.SessionProof{Password: "password-" + p, Factor: factor}
		}
	}
	issued := func(factor string) func(string) iamdomain.SessionProof {
		return func(string) iamdomain.SessionProof {
			return iamdomain.SessionProof{Issuer: link, VouchedAt: &iamdomain.Counters{}, Factor: factor}
		}
	}
	// PAST EVERY COUNTER, so only what a row is about can end it.
	later := &iamdomain.Counters{Epoch: 99, Generation: 99}
	continued := func(string) iamdomain.SessionProof {
		return iamdomain.SessionProof{Continues: &iamdomain.Counters{}, Factor: app}
	}
	enrolled := func(id string, method iamdomain.CredentialMethod) func(*writeRig, string) {
		return func(rig *writeRig, p string) {
			rig.setCredentials(p, func(held []iamdomain.Credential) []iamdomain.Credential {
				return append(held, iamdomain.Credential{V: iamdomain.DocumentVersion, ID: id,
					Method: method, Verifier: "sealed"})
			})
		}
	}
	revoked := func(id string) func(*writeRig, string) {
		return func(rig *writeRig, p string) {
			rig.setCredentials(p, func(held []iamdomain.Credential) []iamdomain.Credential {
				for i, c := range held {
					if c.ID == id || c.ID == id+p {
						held[i].RevokedAt = brokerAt
					}
				}
				return held
			})
		}
	}
	linked := func(issuer string) func(*writeRig, string) {
		return func(rig *writeRig, p string) {
			rig.does(func() error {
				_, err := rig.writer.SetIssuerLink(rig.t.Context(), iamdomain.IssuerLinkEdit{
					PersonID: p, Issuer: issuer, OpID: operationKey(), Reason: "a case's link"})
				return err
			})
		}
	}
	reset := func(rig *writeRig, p string) {
		if err := setPassword(rig.t, rig, p, "argon-new", nil); err != nil {
			rig.t.Fatalf("reset the password: %v", err)
		}
		rig.drain()
	}
	revokedEverywhere := func(rig *writeRig, p string) {
		rig.does(func() error {
			_, err := rig.writer.Revoke(rig.t.Context(), p, operationKey(), "signed out everywhere")
			return err
		})
	}
	invalidated := func(rig *writeRig, _ string) {
		rig.does(func() error {
			_, err := rig.writer.InvalidateAll(rig.t.Context(), operationKey(), "a restore's last step")
			return err
		})
	}
	suspended := func(rig *writeRig, p string) {
		rig.does(func() error {
			_, err := rig.writer.SetStage(rig.t.Context(), p, iam.StageSuspended, operationKey(), "on leave")
			return err
		})
	}
	withApp := []func(*writeRig, string){enrolled(app, iamdomain.MethodTOTP)}
	withLink := []func(*writeRig, string){linked(link)}
	withBoth := []func(*writeRig, string){linked(link), enrolled(app, iamdomain.MethodTOTP)}
	for _, tc := range []struct {
		name   string
		before []func(*writeRig, string)
		proof  func(person string) iamdomain.SessionProof
		since  func(*writeRig, string)
		over   bool
	}{
		{name: "a password", proof: password},
		{name: "a password whose digest was rewritten", proof: password, since: func(rig *writeRig, p string) {
			rig.setCredentials(p, func(held []iamdomain.Credential) []iamdomain.Credential {
				for i := range held {
					held[i].Verifier = sealedDigest(p, held[i].ID, "argon-rewritten")
				}
				return held
			})
		}},
		{name: "a password, signed out everywhere since", proof: password, since: revokedEverywhere},
		{name: "a password that was replaced", proof: password, since: reset, over: true},
		{name: "a password that was revoked", proof: password, since: revoked("password-"), over: true},
		{name: "a password alone, an app set up since", proof: password,
			since: enrolled(app, iamdomain.MethodTOTP), over: true},
		{name: "a password alone, recovery codes held since", proof: password,
			since: enrolled(codes, iamdomain.MethodRecovery), over: true},
		{name: "a password alone, the app revoked", proof: password,
			before: []func(*writeRig, string){enrolled(app, iamdomain.MethodTOTP)}, since: revoked(app)},
		{name: "a password and the app", proof: with(app),
			before: []func(*writeRig, string){enrolled(app, iamdomain.MethodTOTP)}},
		{name: "a password and a recovery code beside the app", proof: with(codes),
			before: []func(*writeRig, string){enrolled(app, iamdomain.MethodTOTP),
				enrolled(codes, iamdomain.MethodRecovery)}},
		{name: "a password and an app that was replaced", proof: with(app),
			before: []func(*writeRig, string){enrolled(app, iamdomain.MethodTOTP)},
			since: func(rig *writeRig, p string) {
				revoked(app)(rig, p)
				enrolled("another-app", iamdomain.MethodTOTP)(rig, p)
			}, over: true},
		{name: "a password named as the factor too", proof: func(p string) iamdomain.SessionProof {
			return iamdomain.SessionProof{Password: "password-" + p, Factor: "password-" + p}
		}, over: true},
		{name: "a password and the app, the password replaced", proof: with(app), before: withApp,
			since: reset, over: true},
		{name: "a person suspended since", proof: password, since: suspended, over: true},
		{name: "a person suspended since, vouched for by the issuer", proof: func(string) iamdomain.SessionProof {
			return iamdomain.SessionProof{Issuer: link, VouchedAt: later}
		}, before: withLink, since: suspended, over: true},
		{name: "a person suspended since, carrying a session on", proof: func(string) iamdomain.SessionProof {
			return iamdomain.SessionProof{Continues: later, Factor: app}
		}, before: withApp, since: suspended, over: true},
		{name: "an issuer link", proof: issued(""), before: withLink},
		{name: "an issuer link, an app nobody asked for", proof: issued(""), before: withBoth},
		{name: "an issuer link and an app", proof: issued(app), before: withBoth},
		{name: "an issuer link and an app revoked since", proof: issued(app), before: withBoth,
			since: revoked(app), over: true},
		{name: "an issuer link moved to another account", proof: issued(""), before: withLink,
			since: linked("another-blind"), over: true},
		{name: "an issuer link moved, its app the same", proof: issued(app), before: withBoth,
			since: linked("another-blind"), over: true},
		{name: "an issuer link, signed out everywhere since", proof: issued(""), before: withLink,
			since: revokedEverywhere, over: true},
		{name: "an issuer link, every session ended since", proof: issued(""), before: withLink,
			since: invalidated, over: true},
		{name: "an issuer link and an app, signed out everywhere since", proof: issued(app), before: withBoth,
			since: revokedEverywhere, over: true},
		{name: "a session continued", proof: continued, before: withApp},
		{name: "a session continued, signed out everywhere since", proof: continued, before: withApp,
			since: revokedEverywhere, over: true},
		{name: "a session continued, every session ended since", proof: continued, before: withApp,
			since: invalidated, over: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWriteRig(t)
			person := enrolForSessions(t, rig)
			rig.proved(person)
			for _, set := range tc.before {
				set(rig, person)
			}
			if tc.since != nil {
				tc.since(rig, person)
			}
			end, err := rig.log.End(t.Context())
			if err != nil {
				t.Fatalf("read the log's end: %v", err)
			}
			err = rig.opens(person, tc.proof(person))
			if !tc.over {
				if err != nil {
					t.Errorf("the session was refused: %v", err)
				}
				return
			}
			if !errors.Is(err, iamdomain.ErrProofOver) {
				t.Errorf("the session was answered %v, want %v", err, iamdomain.ErrProofOver)
			}
			if after, err := rig.log.End(t.Context()); err != nil || after != end {
				t.Errorf("a refused session took the log from %d to %d (%v)", end, after, err)
			}
		})
	}
}

// A PERSON THESE ROWS DO NOT HOLD IS NO VERDICT: they may be on the log already
// and not here, so the node is behind; one who was REMOVED is told apart, and a
// Tier A token's session, which is no person's, opens on no row at all.
// Mutation: answer a missing row as a proof that is over and somebody just
// created is refused for good; read a token's row as a person's and no token
// signs in.
func TestASessionForNobodyTheseRowsHoldSaysWhichNobody(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	var refused *statelog.Unavailable
	err := rig.opens(uuid.NewString(), iamdomain.SessionProof{Password: "theirs"})
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonBehind {
		t.Errorf("a session for somebody these rows don't hold answered %v, want %s",
			err, statelog.ReasonBehind)
	}

	person := enrolForSessions(t, rig)
	proof := rig.proved(person)
	rig.does(func() error {
		_, err := rig.writer.Remove(t.Context(), person, operationKey(), "left")
		return err
	})
	refused = nil
	if err := rig.opens(person, proof); !errors.As(err, &refused) ||
		refused.Reason != statelog.ReasonDeleted {
		t.Errorf("a session for a removed person answered %v, want %s", err, statelog.ReasonDeleted)
	}

	if err := rig.opens(iam.TokenLogin("deploy"), iamdomain.SessionProof{Token: true}); err != nil {
		t.Errorf("a Tier A token's session was refused: %v", err)
	}
}

// A SESSION STATES THE ONE THING PROVED FOR IT: nothing, two things, a person's
// proof for a token's login or a token's for a person's is a caller's mistake,
// refused before anything is read. Mutation: drop a case of validate and that
// session opens.
func TestASessionStatesTheOneThingProvedForIt(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	password := rig.proved(person).Password
	for name, asked := range map[string]struct {
		person string
		proof  iamdomain.SessionProof
	}{
		"nothing":        {person, iamdomain.SessionProof{}},
		"a factor alone": {person, iamdomain.SessionProof{Factor: "the-app"}},
		"a password and a link": {person, iamdomain.SessionProof{Password: password, Issuer: "issuer-blind",
			VouchedAt: &iamdomain.Counters{}}},
		"a link vouched for no telling when": {person, iamdomain.SessionProof{Issuer: "issuer-blind"}},
		"a password vouched for": {person, iamdomain.SessionProof{Password: password,
			VouchedAt: &iamdomain.Counters{}}},
		"a token for a person":       {person, iamdomain.SessionProof{Token: true}},
		"a password for a token":     {iam.TokenLogin("deploy"), iamdomain.SessionProof{Password: password}},
		"a token with a factor":      {iam.TokenLogin("deploy"), iamdomain.SessionProof{Token: true, Factor: "the-app"}},
		"a session without a factor": {person, iamdomain.SessionProof{Continues: &iamdomain.Counters{}}},
	} {
		if err := rig.opens(asked.person, asked.proof); !errors.Is(err, iamdomain.ErrProofUnstated) {
			t.Errorf("a session proved by %s answered %v, want %v", name, err, iamdomain.ErrProofUnstated)
		}
	}
}

// A SESSION WAITS FOR THE WRITE THAT MADE ITS PROOF: a redemption or an
// enrolment may be durable and not applied here, and judged before it, the
// credential it set reads as one nobody holds. Mutation: drop
// [iamdomain.SessionStart.After] from the request and the session opens on rows
// below it.
func TestASessionWaitsForTheWriteThatMadeItsProof(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	proof := rig.proved(person)
	end, err := rig.log.End(t.Context())
	if err != nil {
		t.Fatalf("read the log's end: %v", err)
	}
	after := statelog.Position{Stream: iamdomain.Domain{}.Stream().Name, Seq: end + 1}
	lineage := uuid.Must(uuid.NewV7()).String()
	_, err = rig.writer.OpenSession(statelog.WithResolveBudget(t.Context(), time.Millisecond),
		iamdomain.SessionStart{
			Lineage: lineage, Person: person, Proof: proof, After: after,
			AbsoluteExpiresAt: fleettime.StoredDeadline(brokerAt.Add(time.Hour)),
			OpID:              statelog.StepOpID(lineage, "session"), NoWait: true,
		})
	var refused *statelog.Unavailable
	if !errors.As(err, &refused) || refused.Reason != statelog.ReasonBehind || refused.Position != after {
		t.Errorf("a session after a write not applied here answered %v, want %s at %v",
			err, statelog.ReasonBehind, after)
	}
}

// THE PROOF IS JUDGED WHERE THE RECORD IS DECIDED, never on an earlier read of
// its own: here the password is replaced while the write waits for this node,
// after the call began and before its decide. Mutation: judge the proof in a
// read before the publish and the session opens on a password nobody holds.
func TestAProofIsJudgedInTheSnapshotItsRecordIsDecidedIn(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := enrolForSessions(t, rig)
	proof := rig.proved(person)
	id := uuid.NewString()
	replaced, err := nodeWriter(rig).SetPassword(statelog.WithResolveBudget(t.Context(), time.Millisecond),
		iamdomain.PasswordSet{PersonID: person, CredentialID: id, Verifier: sealedDigest(person, id, "argon-new"),
			OpID: operationKey(), Reason: "set a new password from a reset link"})
	if err != nil || replaced.Outcome != statelog.OutcomePending {
		t.Fatalf("the new password answered %+v (%v), want it on the log and not applied here", replaced, err)
	}
	waits := 0
	rig.waiter.waited = func() { waits++; rig.drain() }
	lineage := uuid.Must(uuid.NewV7()).String()
	_, err = rig.writer.OpenSession(t.Context(), iamdomain.SessionStart{
		Lineage: lineage, Person: person, Proof: proof, After: replaced.Position,
		AbsoluteExpiresAt: fleettime.StoredDeadline(brokerAt.Add(time.Hour)),
		OpID:              statelog.StepOpID(lineage, "session"),
	})
	if waits == 0 {
		t.Fatal("the write never waited, so nothing moved between the call and its decide")
	}
	if !errors.Is(err, iamdomain.ErrProofOver) {
		t.Errorf("the session was answered %v, want %v", err, iamdomain.ErrProofOver)
	}
}

// opens opens one session of person's on proof.
func (r *writeRig) opens(person string, proof iamdomain.SessionProof) error {
	r.t.Helper()
	lineage := uuid.Must(uuid.NewV7()).String()
	return r.draining(func() error {
		_, err := r.writer.OpenSession(r.t.Context(), iamdomain.SessionStart{
			Lineage: lineage, Person: person, Proof: proof,
			AbsoluteExpiresAt: fleettime.StoredDeadline(brokerAt.Add(time.Hour)),
			OpID:              statelog.StepOpID(lineage, "session"),
		})
		return err
	})
}

// does runs one gesture that has to land, and applies it.
func (r *writeRig) does(gesture func() error) {
	r.t.Helper()
	if err := r.draining(gesture); err != nil {
		r.t.Fatal(err)
	}
	r.drain()
}
