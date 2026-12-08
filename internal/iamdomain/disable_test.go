package iamdomain_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// A DISABLE ENDS EVERY SESSION AND MACHINE TOKEN ITS PERSON HOLDS, TOGETHER,
// AND NOTHING REVIVES THEM: by either path that disables a member, the
// issuer's account-disabled event (a revocation, internal/api/authapi's
// IssuerEvent) and an administrator's suspension followed by a reactivation
// (ADR-0185). The control is the session and token before the disable, both
// live. Mutation: leave the epoch out of the token check, or out of the
// suspension's status record, and the token, or both, work again.
func TestADisableEndsSessionsAndTokensTogetherAndNothingRevivesThem(t *testing.T) {
	for _, c := range []struct {
		name    string
		disable func(t *testing.T, rig *writeRig, person string)
	}{
		{"the issuer's disable", func(t *testing.T, rig *writeRig, person string) {
			if _, err := rig.writer.Revoke(t.Context(), person, "op-issuer-disable",
				"the issuer disabled their account"); err != nil {
				t.Fatalf("revoke: %v", err)
			}
			rig.drain()
		}},
		{"an administrator's suspension", func(t *testing.T, rig *writeRig, person string) {
			for _, stage := range []iam.Stage{iam.StageSuspended, iam.StageActive} {
				if _, err := rig.writer.SetStage(t.Context(), person, stage,
					"op-"+string(stage), "a leave"); err != nil {
					t.Fatalf("set %s: %v", stage, err)
				}
				rig.drain()
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newWriteRig(t)
			person := tokenOwner(t, rig, "jane.doe")
			signer, cookie := openSession(t, rig, person)
			_, token, err := mintFor(t, rig, asOwner(rig, person), iamdomain.TokenMint{PersonID: person})
			if err != nil {
				t.Fatalf("mint: %v", err)
			}
			live := func() (bool, bool) {
				t.Helper()
				v := signer.Validate(t.Context(), rig.reader(t), cookie)
				return v.Row == session.RowValid, checked(t, rig, token).Answer == credential.TokenValid
			}
			if s, k := live(); !s || !k {
				t.Fatalf("before the disable the session is live: %v, the token: %v; want both", s, k)
			}
			c.disable(t, rig, person)
			if s, k := live(); s || k {
				t.Errorf("after the disable the session is live: %v, the token: %v; want neither", s, k)
			}
		})
	}
}
