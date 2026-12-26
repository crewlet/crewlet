package iamdomain_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// heldBy is a person's document as this node's rows hold it.
func (r *writeRig) heldBy(person string) iamdomain.Person {
	r.t.Helper()
	got := r.column(`SELECT document FROM iam_people WHERE id = ?`, person)
	if len(got) != 1 {
		r.t.Fatalf("the person's row is %v", got)
	}
	held, err := iamdomain.DecodePerson([]byte(got[0]))
	if err != nil {
		r.t.Fatalf("decode: %v", err)
	}
	return held
}

// liveIDs is the ids of the credentials nothing has revoked, in order.
func liveIDs(p iamdomain.Person) string {
	var ids []string
	for _, c := range p.Credentials {
		if c.RevokedAt.IsZero() {
			ids = append(ids, c.ID)
		}
	}
	slices.Sort(ids)
	return strings.Join(ids, " ")
}

// credentialsOf gives a person one credential of each id, whose method is what
// the id opens with.
func (r *writeRig) credentialsOf(person string, ids ...string) {
	r.t.Helper()
	r.setCredentials(person, func([]iamdomain.Credential) []iamdomain.Credential {
		out := make([]iamdomain.Credential, 0, len(ids))
		for _, id := range ids {
			method, _, _ := strings.Cut(id, "-")
			c := iamdomain.Credential{V: iamdomain.DocumentVersion, ID: id,
				Method: iamdomain.CredentialMethod(method), Verifier: "stored"}
			switch c.Method {
			case iamdomain.MethodPassword:
				c.Verifier = sealedDigest(person, id, "argon")
			case iamdomain.MethodToken, iamdomain.MethodReset:
				c.ExpiresAt = fleettime.StoredDeadline(brokerAt.Add(time.Hour))
			}
			out = append(out, c)
		}
		return out
	})
}

// A REVOCATION WITHDRAWS THE CREDENTIAL IT NAMES, THE RECOVERY CODES WITH THE
// LAST AUTHENTICATOR, AND NOTHING ITS CALLER WAS NOT ADMITTED TO.
//
// What it withdrew is answered with the record, and a refusal puts nothing on
// the log. Mutations: skip what may not be withdrawn instead of refusing it, and
// the refused rows land a record; leave the codes with the last authenticator,
// and that row still holds them; take them with any authenticator, and the row
// holding a second one loses them; withdraw one again, and it is ended twice.
func TestARevocationWithdrawsWhatItNamesAndWhatStandsInForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		held     []string
		id       string
		mayProve bool
		ended    string
		left     string
		refused  bool
	}{
		{"a token, by a caller who may not prove", []string{"token-a", "password-a"},
			"token-a", false, "token-a", "password-a", false},
		{"a password, by a caller who may not prove", []string{"token-a", "password-a"},
			"password-a", false, "", "password-a token-a", true},
		{"an authenticator, by a caller who may not prove", []string{"totp-a", "recovery-a"},
			"totp-a", false, "", "recovery-a totp-a", true},
		{"the last authenticator", []string{"password-a", "totp-a", "recovery-a", "recovery-b"},
			"totp-a", true, "totp-a recovery-a recovery-b", "password-a", false},
		{"one of two authenticators", []string{"totp-a", "totp-b", "recovery-a"},
			"totp-a", true, "totp-a", "recovery-a totp-b", false},
		{"a recovery code", []string{"totp-a", "recovery-a"},
			"recovery-a", true, "recovery-a", "totp-a", false},
		{"one the person does not hold", []string{"totp-a", "recovery-a"},
			"totp-z", false, "", "recovery-a totp-a", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWriteRig(t)
			person := tokenOwner(t, rig, "jane.doe")
			rig.credentialsOf(person, tc.held...)
			before, err := rig.log.End(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var done iamdomain.CredentialRevoked
			err = rig.draining(func() (err error) {
				done, err = rig.writer.RevokeCredential(t.Context(),
					iamdomain.CredentialRevocation{PersonID: person,
						CredentialID: tc.id, MayProve: tc.mayProve,
						OpID: operationKey(), Reason: "a revocation"})
				return err
			})
			if errors.Is(err, iamdomain.ErrProofNeeded) != tc.refused ||
				(err != nil && !tc.refused) {
				t.Fatalf("RevokeCredential: %v, want refused %t", err, tc.refused)
			}
			rig.drain()
			after, err := rig.log.End(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if (after == before) != tc.refused {
				t.Errorf("the log moved from %d to %d, want refused %t", before,
					after, tc.refused)
			}
			ended := make([]string, 0, len(done.Ended))
			for _, c := range done.Ended {
				ended = append(ended, c.ID)
				if !strings.HasPrefix(c.ID, string(c.Method)+"-") {
					t.Errorf("%s is answered as a %s", c.ID, c.Method)
				}
			}
			if got := strings.Join(ended, " "); got != tc.ended {
				t.Errorf("it answers that it ended %q, want %q", got, tc.ended)
			}
			if got := liveIDs(rig.heldBy(person)); got != tc.left {
				t.Errorf("the person is left with %q, want %q", got, tc.left)
			}
			if tc.refused {
				return
			}
			if err := rig.draining(func() (err error) {
				done, err = rig.writer.RevokeCredential(t.Context(),
					iamdomain.CredentialRevocation{PersonID: person,
						CredentialID: tc.id, MayProve: tc.mayProve,
						OpID: operationKey(), Reason: "the same again"})
				return err
			}); err != nil || len(done.Ended) != 0 {
				t.Errorf("asked again it ended %v (%v), want nothing", done.Ended, err)
			}
		})
	}
}

// A REVOCATION COLLAPSED ONTO ANOTHER CALL'S RECORD SAYS NOTHING OF WHAT IT
// ENDED, though its own rule ran: what it formed is not what landed. Two calls
// under one key decide from one snapshot, and the broker answers the second as
// the first's duplicate. The CONTROL is that first call, which names the token.
// Mutation: answer what the rule formed whatever the result, and both name it.
func TestARevocationCollapsedOntoAnotherNamesNothingItEnded(t *testing.T) {
	t.Parallel()
	racing := &raceOnOneKey{arrived: make(chan struct{}),
		second: make(chan struct{}), landed: make(chan struct{}), n: -1000}
	rig := newWriteRigWith(t, func(log statelog.Appender) statelog.Appender {
		racing.Appender = log
		return racing
	})
	person := tokenOwner(t, rig, "jane.doe")
	rig.credentialsOf(person, "token-a")
	// THE RACE IS THE NEXT TWO APPENDS, whatever the setup took.
	racing.mu.Lock()
	racing.n = 0
	racing.mu.Unlock()
	in := iamdomain.CredentialRevocation{PersonID: person, CredentialID: "token-a",
		OpID: operationKey(), Reason: "a revocation"}
	var (
		first, again       iamdomain.CredentialRevoked
		firstErr, againErr error
	)
	_ = rig.draining(func() error {
		done := make(chan struct{})
		go func() {
			defer close(done)
			first, firstErr = rig.writer.RevokeCredential(t.Context(), in)
		}()
		<-racing.arrived
		again, againErr = rig.writer.RevokeCredential(t.Context(), in)
		racing.release()
		<-done
		return nil
	})
	if firstErr != nil || first.Collapsed || len(first.Ended) != 1 {
		t.Fatalf("the first call answered %+v (%v), want the token ended", first, firstErr)
	}
	if againErr != nil || !again.Collapsed || len(again.Ended) != 0 {
		t.Errorf("the second call answered %+v (%v), want it collapsed, naming nothing",
			again, againErr)
	}
}

// A SECOND FACTOR'S RESET TAKES THE AUTHENTICATORS AND THE RECOVERY CODES AND
// LEAVES THE REST, AND ENDS NO SESSION ITSELF. Mutations: leave the recovery
// codes and they are still held; take every credential and the password goes.
func TestASecondFactorsResetLeavesEveryOtherCredential(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := tokenOwner(t, rig, "jane.doe")
	rig.credentialsOf(person, "password-a", "token-a", "totp-a", "totp-b", "recovery-a")
	rig.does(func() error {
		_, err := rig.writer.ResetSecondFactor(t.Context(), iamdomain.SecondFactorReset{
			PersonID: person, OpID: operationKey(), Reason: "a lost phone"})
		return err
	})
	if got := liveIDs(rig.heldBy(person)); got != "password-a token-a" {
		t.Errorf("the person is left with %q, want the password and the token", got)
	}
	if epoch := rig.column(`SELECT epoch FROM iam_revocation_epochs
		WHERE person_id = ?`, person); len(epoch) != 0 && epoch[0] != "0" {
		t.Errorf("the reset moved the person's epoch to %v", epoch)
	}
}

// A PASSWORD LINK REPLACES THE ONE BEFORE IT, AND REACHES ONLY SOMEBODY A RESET
// REACHES, judged in the record's own snapshot. The CONTROLS are the two links
// issued to an active person. Mutations: keep the earlier link and both open;
// drop the kind or the stage from the rule and a refused link lands.
func TestAPasswordLinkReplacesTheOneBeforeAndReachesOnlyWhomAResetReaches(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := tokenOwner(t, rig, "jane.doe")
	issue := func(w *iamdomain.Writer, to string) (id, secret string, err error) {
		t.Helper()
		id = uuid.Must(uuid.NewV7()).String()
		if secret, err = credential.NewResetSecret(); err != nil {
			t.Fatal(err)
		}
		err = rig.draining(func() error {
			_, err := w.IssuePasswordLink(t.Context(), iamdomain.PasswordLinkIssue{
				PersonID: to, CredentialID: id,
				Verifier:  credential.ResetVerifier(id, secret),
				ExpiresAt: fleettime.StoredDeadline(brokerAt.Add(time.Hour)),
				OpID:      operationKey(), Reason: "a password link",
			})
			return err
		})
		rig.drain()
		return id, secret, err
	}
	opens := func(id, secret string) bool {
		t.Helper()
		row, err := rig.resetRow(t, id)
		if err != nil {
			t.Fatal(err)
		}
		return row.Opens(secret, fleetAt(brokerAt))
	}

	first, firstSecret, err := issue(rig.writer, person)
	if err != nil || !opens(first, firstSecret) {
		t.Fatalf("the first link: %v, or it does not open", err)
	}
	second, secondSecret, err := issue(rig.writer, person)
	if err != nil || !opens(second, secondSecret) {
		t.Fatalf("the second link: %v, or it does not open", err)
	}
	if opens(first, firstSecret) {
		t.Error("the first link still opens beside the second")
	}

	rig.does(func() error {
		_, err := rig.writer.SetStage(t.Context(), person, iam.StageSuspended,
			operationKey(), "on leave")
		return err
	})
	var stage *iamdomain.ErrNotResettable
	if _, _, err = issue(rig.writer, person); !errors.As(err, &stage) ||
		stage.Stage != iam.StageSuspended {
		t.Errorf("a suspended person's link answered %v, want it refused naming the stage", err)
	}
	machine := uuid.Must(uuid.NewV7()).String()
	rig.does(func() error {
		_, err := rig.writer.Create(t.Context(), iamdomain.Creation{PersonID: machine,
			Kind: iam.KindMachine, Stage: iam.StageActive, Login: "ci:release",
			OpID: operationKey(), Reason: "a pipeline"})
		return err
	})
	if _, _, err = issue(rig.writer, machine); !errors.Is(err, iamdomain.ErrNoPassword) {
		t.Errorf("a service account's link answered %v, want %v", err, iamdomain.ErrNoPassword)
	}
}

// A PASSWORD LINK IS JUDGED AS IF ITS PERSON'S GRANTS WERE GIVEN TO ITS ISSUER:
// whoever issues it is shown it. The CONTROL is an issuer who may confer them.
// Mutation: leave the conferral rule out and the link is formed.
func TestAPasswordLinkIsJudgedOnWhatItsPersonHolds(t *testing.T) {
	t.Parallel()
	person := iamdomain.Person{Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantWorklet, "billing"}}
	link := iamdomain.PasswordLinkIssue{CredentialID: "a-link", Verifier: "stored"}
	errRefused := errors.New("not theirs to give")
	for _, refuse := range []error{nil, errRefused} {
		formed, err := link.On(person, brokerAt, func(before, after []iam.Grant) error {
			if len(before) != 0 || !slices.Equal(after, person.Grants) {
				t.Errorf("judged on %v becoming %v, want every grant from nothing",
					before, after)
			}
			return refuse
		})
		if !errors.Is(err, refuse) || (len(formed.Credentials) == 1) != (refuse == nil) {
			t.Errorf("a rule answering %v formed %+v, %v", refuse, formed.Credentials, err)
		}
	}
}

// AN EDIT OF A PERSON'S GRANTS CHANGES ONLY WHAT IT NAMES, on what they hold in
// its own snapshot, and a name-only one moves no grant. Mutations: ignore what is
// taken away, add a grant already held, or let a whole set lose to the change
// beside it, and a row differs.
func TestAnEditOfAPersonChangesOnlyWhatItNames(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	person := tokenOwner(t, rig, "jane.doe")
	name := "Jane Q. Doe"
	for _, tc := range []struct {
		name  string
		edit  *string
		grant iamdomain.GrantsEdit
		want  []iam.Grant
	}{
		{"the whole set", nil, iamdomain.GrantsEdit{
			Set: &[]iam.Grant{iam.GrantWorklet}},
			[]iam.Grant{iam.GrantWorklet}},
		{"one taken away and two added", nil, iamdomain.GrantsEdit{
			Remove: []iam.Grant{iam.GrantWorklet},
			Add:    []iam.Grant{iam.GrantDoclet, iam.GrantAdmin}},
			[]iam.Grant{iam.GrantDoclet, iam.GrantAdmin}},
		{"one they already hold", nil, iamdomain.GrantsEdit{
			Add: []iam.Grant{iam.GrantDoclet}},
			[]iam.Grant{iam.GrantDoclet, iam.GrantAdmin}},
		{"a name alone", &name, iamdomain.GrantsEdit{},
			[]iam.Grant{iam.GrantDoclet, iam.GrantAdmin}},
		{"the empty set", nil, iamdomain.GrantsEdit{Set: &[]iam.Grant{}}, nil},
	} {
		before := rig.heldBy(person).NameSealed
		rig.does(func() error {
			_, err := rig.writer.EditPerson(t.Context(), iamdomain.PersonEdit{
				PersonID: person, Name: tc.edit, Grants: tc.grant,
				OpID: operationKey(), Reason: "an edit"})
			return err
		})
		held := rig.heldBy(person)
		if !slices.Equal(held.Grants, tc.want) {
			t.Errorf("%s: the person holds %v, want %v", tc.name, held.Grants, tc.want)
		}
		if (held.NameSealed != before) != (tc.edit != nil) {
			t.Errorf("%s: the stored name moved %t, want %t", tc.name,
				held.NameSealed != before, tc.edit != nil)
		}
	}
	set := []iam.Grant{iam.GrantWorklet}
	if got, touched := (iamdomain.GrantsEdit{Set: &set,
		Add: []iam.Grant{iam.GrantDoclet}}).On(nil); !slices.Equal(got, set) || !touched {
		t.Errorf("a whole set beside an addition makes %v (touched %t), want %v",
			got, touched, set)
	}
	if got, touched := (iamdomain.GrantsEdit{}).On(set); !slices.Equal(got, set) || touched {
		t.Errorf("the zero edit makes %v (touched %t), want %v untouched", got, touched, set)
	}
}
