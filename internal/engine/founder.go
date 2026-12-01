package engine

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// founderReason is what the directory's trail records a seeded invitation as.
const founderReason = "the founder seed (api.auth.founder)"

// seedFounder issues the founder seed's invitation ([config.FounderSeed]) while
// nobody is enrolled: admin, on the seat it names, under the link whatever runs
// the engine minted. On every publish ([Engine.followCompany]) so a company
// whose seat arrives later is seeded then; the decide refuses it once anybody
// is enrolled ([iamdomain.ErrClaimed]) and writes nothing for an open copy. A
// failure is LOGGED, not raised: the next apply or boot retries.
func (e *Engine) seedFounder(ctx context.Context, c *Company) {
	if e.boot == nil || c == nil || e.boot.API.Auth.Founder.IsZero() {
		return
	}
	writer := e.IAMWriter()
	if writer == nil {
		// A node without `data` writes no directory record: a data node
		// seeds it on its own publish.
		return
	}
	if anybody, err := e.AnyPerson(ctx); err == nil && anybody {
		return
	}
	seed := e.boot.API.Auth.Founder
	issued, err := writer.Invite(ctx, iamdomain.InviteMint{
		Email: seed.Email, Grants: []iam.Grant{iam.GrantAdmin}, Seat: seed.Seat,
		ExpiresAt: writer.Now().Add(credential.EnrolmentLinkLifetime),
		OpID:      seed.InvitationID, Reason: founderReason, Unclaimed: true,
		Link: &iamdomain.InviteLink{ID: seed.InvitationID, Verifier: seed.InvitationSHA256},
	})
	switch {
	case errors.Is(err, iamdomain.ErrClaimed):
	case errors.Is(err, iamdomain.ErrOperationReused):
		log.WarnContext(ctx, "founder_seed_spent", "invitation", seed.InvitationID,
			"error", err.Error(), "detail", "nobody is enrolled and the seeded invitation "+
				"was used or has expired; set a new invitation in api.auth.founder and restart")
	case err != nil:
		log.WarnContext(ctx, "founder_seed_not_issued", "invitation", seed.InvitationID,
			"error", err.Error(), "detail", "the first person's invitation is not issued "+
				"yet; the next config apply or restart retries it")
	case !issued.Position.IsZero():
		log.InfoContext(ctx, "founder_seed_issued", "invitation", issued.ID,
			"seat", seed.Seat, "expires_at", issued.ExpiresAt)
	}
}
