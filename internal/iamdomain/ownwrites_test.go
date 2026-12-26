package iamdomain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT SOMEBODY DOES TO HOW THEY PROVE WHO THEY ARE REPLACES WHAT IT NAMES AND
// NOTHING ELSE, AND IS REFUSED BY WHAT THEY HOLD IN THE RECORD'S SNAPSHOT.
//
// A refusal puts nothing on the log. Mutations: leave out the first-factor rule,
// or read a revoked factor as held, and its rows land or are refused the other
// way round; give codes without an authenticator, or count a revoked one; append
// without taking the old one away, and two are held; compare no password id, or
// a revoked one's, and a change proved by a password that is gone lands.
func TestWhatSomebodyChangesOfTheirOwnProofReplacesWhatItNames(t *testing.T) {
	t.Parallel()
	enrol := func(first bool) func(*writeRig, string) (statelog.Result, error) {
		return func(r *writeRig, person string) (statelog.Result, error) {
			return r.writer.EnrolAuthenticator(r.t.Context(), iamdomain.AuthenticatorEnrolment{
				PersonID: person, CredentialID: "totp-new", SealedSeed: "sealed", Step: 7,
				FirstFactor: first, OpID: operationKey(), Reason: "an enrolment"})
		}
	}
	codes := func(r *writeRig, person string) (statelog.Result, error) {
		return r.writer.ReplaceRecoveryCodes(r.t.Context(), iamdomain.RecoveryCodes{
			PersonID: person, CredentialID: "recovery-new", Verifiers: []string{"hash"},
			OpID: operationKey(), Reason: "new codes"})
	}
	password := func(r *writeRig, person string) (statelog.Result, error) {
		ended, err := r.writer.ChangeOwnPassword(r.t.Context(), iamdomain.OwnPassword{
			PersonID: person, Proved: "password-a", CredentialID: "password-new",
			Verifier: sealedDigest(person, "password-new", "argon"),
			OpID:     operationKey(), Reason: "a change"})
		return ended.Result, err
	}
	for _, tc := range []struct {
		name    string
		held    []string
		revoked string // one of held, withdrawn before the write
		write   func(*writeRig, string) (statelog.Result, error)
		refused error
		left    string
	}{
		{name: "a first authenticator", held: []string{"password-a"}, write: enrol(true),
			left: "password-a totp-new"},
		{name: "a first one over an authenticator", held: []string{"password-a", "totp-a"},
			write: enrol(true), refused: iamdomain.ErrFactorHeld, left: "password-a totp-a"},
		{name: "a first one over recovery codes", held: []string{"password-a", "recovery-a"},
			write: enrol(true), refused: iamdomain.ErrFactorHeld, left: "password-a recovery-a"},
		{name: "a first one after a revoked one", held: []string{"password-a", "totp-a"},
			revoked: "totp-a", write: enrol(true), left: "password-a totp-new"},
		{name: "an authenticator in place of one", held: []string{"password-a", "totp-a", "recovery-a"},
			write: enrol(false), left: "password-a recovery-a totp-new"},
		{name: "codes beside an authenticator", held: []string{"password-a", "totp-a", "recovery-a"},
			write: codes, left: "password-a recovery-new totp-a"},
		{name: "codes with no authenticator", held: []string{"password-a"},
			write: codes, refused: iamdomain.ErrNoAuthenticator, left: "password-a"},
		{name: "codes beside a revoked authenticator", held: []string{"password-a", "totp-a"},
			revoked: "totp-a", write: codes, refused: iamdomain.ErrNoAuthenticator, left: "password-a"},
		{name: "a password proved", held: []string{"password-a", "totp-a"},
			write: password, left: "password-new totp-a"},
		{name: "a password replaced since", held: []string{"password-b", "totp-a"},
			write: password, refused: iamdomain.ErrPasswordMoved, left: "password-b totp-a"},
		{name: "a password revoked since", held: []string{"password-a", "totp-a"},
			revoked: "password-a", write: password, refused: iamdomain.ErrPasswordMoved, left: "totp-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWriteRig(t)
			person := tokenOwner(t, rig, "jane.doe")
			rig.credentialsOf(person, tc.held...)
			if tc.revoked != "" {
				rig.setCredentials(person, func(held []iamdomain.Credential) []iamdomain.Credential {
					for i := range held {
						if held[i].ID == tc.revoked {
							held[i].RevokedAt = brokerAt.Add(-time.Minute)
						}
					}
					return held
				})
			}
			before, err := rig.log.End(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			err = rig.draining(func() error {
				_, err := tc.write(rig, person)
				return err
			})
			if !errors.Is(err, tc.refused) || (err != nil && tc.refused == nil) {
				t.Fatalf("the write answered %v, want %v", err, tc.refused)
			}
			rig.drain()
			after, err := rig.log.End(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if (after == before) != (tc.refused != nil) {
				t.Errorf("the log moved from %d to %d, refused with %v", before, after, tc.refused)
			}
			if got := liveIDs(rig.heldBy(person)); got != tc.left {
				t.Errorf("the person is left with %q, want %q", got, tc.left)
			}
		})
	}
}
