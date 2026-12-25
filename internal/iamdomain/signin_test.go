package iamdomain_test

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A SIGN-IN IS TOLD WHICH KEYS PASSWORDS ARE UNDER, WHOEVER IT NAMES.
//
// A node that lacks one of them answers every refusal alike, so the keys come
// with nobody, an address and a login; and only a password somebody could sign
// in with today counts, or one person who left would hold every wrong password
// on that node at "can't check" for good: a suspended person's and a revoked one
// drop out.
//
// Mutations: read the keys only once a person is found and the unknown login
// carries none; drop the stage or the revocation from the statement and k0 stays.
func TestASignInIsToldWhichKeysPasswordsAreUnder(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	join := func(address, key string) string {
		t.Helper()
		seat := rig.vacantSeat(seatOf(address))
		issued, err := inviteFor(t, rig, address, seat)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := redeemAs(t, rig, issued, address, issued.Secret, seat); err != nil {
			t.Fatal(err)
		}
		rig.drain()
		person := rig.column(`SELECT person_id FROM iam_invites WHERE id = ?`, issued.ID)[0]
		if key != "k1" {
			setPasswordUnder(t, rig, person, "pw-"+key, key)
		}
		return person
	}
	sarah := join("sarah.chen@example.com", "k1")
	gone := join("pat.lee@example.com", "k0")

	keys := func(what, login, blind, want string, under ...string) {
		t.Helper()
		found, err := reader.SignIn(t.Context(), login, blind)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if found.Person.ID != want || !slices.Equal(found.PasswordKeys, under) {
			t.Errorf("%s resolved %q with the keys %v, want %q and %v", what,
				found.Person.ID, found.PasswordKeys, want, under)
		}
	}
	keys("a login", "sarah.chen", "", sarah, "k0", "k1")
	keys("an address", "", blindOf(t, "sarah.chen@example.com"), sarah, "k0", "k1")
	keys("a login nobody holds", "nobody.at.all", "", "", "k0", "k1")
	keys("nothing typed that could be looked up", "", "", "", "k0", "k1")
	// A NAME TWO ROWS HOLD IS AN ERROR, AND SAYS WHICH ALL THE SAME, or that name
	// would be refused unlike every other.
	exec(t, rig, `UPDATE iam_people SET login = 'sarah.chen'`)
	if found, err := reader.SignIn(t.Context(), "sarah.chen", ""); err == nil ||
		found.Person.ID != "" || !slices.Equal(found.PasswordKeys, []string{"k0", "k1"}) {
		t.Errorf("a login on two rows resolved %q with the keys %v and %v", found.Person.ID,
			found.PasswordKeys, err)
	}
	exec(t, rig, `UPDATE iam_people SET login = 'pat.lee' WHERE id = ?`, gone)

	if err := rig.draining(func() error {
		_, err := rig.writer.UpdatePerson(t.Context(), iamdomain.PersonUpdate{
			PersonID: gone, OpID: operationKey(), Reason: "revoked their password",
			Apply: func(p iamdomain.Person) (iamdomain.Person, error) {
				for i := range p.Credentials {
					p.Credentials[i].RevokedAt = brokerAt
				}
				return p, nil
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	keys("with that password revoked", "sarah.chen", "", sarah, "k1")

	setPasswordUnder(t, rig, gone, "pw-again", "k0")
	keys("with one set again", "sarah.chen", "", sarah, "k0", "k1")
	if err := rig.draining(func() error {
		_, err := rig.writer.SetStage(t.Context(), gone, iam.StageSuspended,
			operationKey(), "left")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	keys("with its holder suspended", "sarah.chen", "", sarah, "k1")
}

// WHICH KEYS PASSWORDS ARE UNDER IS READ ONCE FOR EACH RECORD APPLIED, never for each
// try: a stranger's tries write nothing here, and the read is a row per person. The
// rows are changed behind the reader's back, so only a second read could notice; the
// next record applied is one. Mutation: read them at every sign-in and the first
// answer names k9.
func TestPasswordKeysAreReadOncePerRecordApplied(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	person := tokenOwner(t, rig, "jane.doe")
	setPasswordUnder(t, rig, person, "pw", "k0")
	under := func() []string {
		t.Helper()
		found, err := reader.SignIn(t.Context(), "nobody.here", "")
		if err != nil {
			t.Fatal(err)
		}
		return found.PasswordKeys
	}
	if got := under(); !slices.Equal(got, []string{"k0"}) {
		t.Fatalf("passwords are under %v, want k0", got)
	}
	moved := sealedUnder(t, person, "pw", "k9")
	exec(t, rig, `UPDATE iam_credentials SET verifier = ? WHERE id = 'pw'`, moved)
	if got := under(); !slices.Equal(got, []string{"k0"}) {
		t.Errorf("a second try at one checkpoint read the rows again: %v", got)
	}
	tokenOwner(t, rig, "sam.lee")
	rig.drain()
	if got := under(); !slices.Equal(got, []string{"k9"}) {
		t.Errorf("after another record applied passwords are under %v, want k9", got)
	}
}

// setPasswordUnder sets a person's password sealed under one keyring key.
func setPasswordUnder(t *testing.T, rig *writeRig, person, id, key string) {
	t.Helper()
	sealed := sealedUnder(t, person, id, key)
	if err := rig.draining(func() error {
		_, err := nodeWriter(rig).SetPassword(t.Context(), iamdomain.PasswordSet{
			PersonID: person, CredentialID: id, Verifier: sealed,
			OpID: operationKey(), Reason: "set a password",
		})
		return err
	}); err != nil {
		t.Fatalf("set a password under %s: %v", key, err)
	}
	rig.drain()
}

// exec changes this node's rows behind the applier's back, moving no checkpoint.
func exec(t *testing.T, rig *writeRig, statement string, args ...any) {
	t.Helper()
	if err := rig.db.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), statement, args...)
		return err
	}); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// sealedUnder is a digest sealed as one credential's under one keyring key.
func sealedUnder(t *testing.T, person, id, key string) string {
	t.Helper()
	sealer, err := iamdomain.NewSealer(testCipher(t, secrets.Keyring{ActiveID: key,
		Keys: map[string][]byte{key: []byte(strings.Repeat("0", 32))}}))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealer.SealCredential(person, id, iamdomain.FieldPassword, "argon")
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// A PASSWORD'S DIGEST REACHES NO RECORD UNSEALED, whichever write carries it, and
// a set names the credential it was sealed as. The CONTROL is the same set,
// sealed. Mutation: accept any non-empty verifier and the digest is published.
func TestAPasswordIsRefusedUnlessItsDigestIsSealed(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	owner := tokenOwner(t, rig, "jane.doe")
	before, err := rig.end(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	set := func(id, verifier string) error {
		return rig.draining(func() error {
			_, err := nodeWriter(rig).SetPassword(t.Context(), iamdomain.PasswordSet{
				PersonID: owner, CredentialID: id, Verifier: verifier,
				OpID: operationKey(), Reason: "set a password",
			})
			return err
		})
	}
	redeem := func() (statelog.Result, error) {
		person := uuid.Must(uuid.NewV7()).String()
		password := aPassword(person)
		password.Verifier = "argon"
		return nodeWriter(rig).Redeem(t.Context(), iamdomain.Redemption{
			PersonID: person, Stage: iam.StageActive, Name: "Sam",
			Email: "sam@example.com", Login: "sam.example", Password: password,
			Invitation: uuid.Must(uuid.NewV7()).String(), InvitationSecret: "s",
			Seat: "sam-desk", OpID: operationKey(), Reason: "redeemed",
		})
	}
	bare := func(held []iamdomain.Credential) ([]iamdomain.Credential, error) {
		password := aPassword(owner)
		password.Verifier = "argon"
		return append(held, password), nil
	}
	_, replaced := nodeWriter(rig).SetCredentials(t.Context(), iamdomain.CredentialSet{
		PersonID: owner, OpID: operationKey(), Reason: "re-hashed", Apply: bare,
	})
	_, updated := rig.writer.UpdatePerson(t.Context(), iamdomain.PersonUpdate{
		PersonID: owner, OpID: operationKey(), Reason: "edited",
		Apply: func(p iamdomain.Person) (_ iamdomain.Person, err error) {
			p.Credentials, err = bare(p.Credentials)
			return p, err
		},
	})
	_, redeemed := redeem()
	for what, err := range map[string]error{
		"a replaced set with a bare digest": replaced,
		"an edit with a bare digest":        updated,
		"a set of a bare digest":            set("pw", "argon"),
		"a set naming no credential":        set("", sealedDigest(owner, "pw", "argon")),
		"a redemption with a bare digest":   redeemed,
	} {
		if err == nil {
			t.Errorf("%s was accepted", what)
		}
	}
	if redeemed == nil || !strings.Contains(redeemed.Error(), "sealed digest") {
		t.Errorf("a redemption with a bare digest = %v, want it refused for the digest", redeemed)
	}
	if after, _ := rig.end(t.Context()); after != before {
		t.Errorf("the refused passwords published %d records", after-before)
	}
	if err := set("pw", sealedDigest(owner, "pw", "argon")); err != nil {
		t.Errorf("a sealed password was refused: %v", err)
	}
}
