package engine

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// founderReason is what the directory's trail records a seeded invitation as.
const founderReason = "the founder seed (api.auth.founder)"

// founderWithdrawReason is what it records withdrawing a seed no longer set.
const founderWithdrawReason = "the founder seed (api.auth.founder) no longer names it"

// founderSkew is how far ahead of this node's clock a seeded invitation's id
// may be minted: the clocks of two hosts, never a mint planned ahead. The id's
// instant is an outside one, minted by whatever runs the engine, so it is
// judged on one reading of this node's own clock with explicit allowances,
// this ahead and [statelog.MintHorizon] behind, never on fleet time (ADR-0203).
const founderSkew = 5 * time.Minute

// seedFounder issues the founder seed's invitation ([config.FounderSeed]) while
// nobody is enrolled: admin, on the seat it names, under the link whatever runs
// the engine minted. On every publish ([Engine.followCompany]) so a company
// whose seat arrives later is seeded then; the decide refuses it once anybody
// is enrolled ([iamdomain.ErrClaimed]) and writes nothing for an open copy. A
// refusal for now keeps the step pending ([pendingStep]); any other failure is
// LOGGED, not raised: the next apply or boot retries.
func (e *Engine) seedFounder(ctx context.Context, c *Company, run *followRun) {
	writer := e.IAMWriter()
	if e.boot == nil || writer == nil {
		// A node without `data` writes no directory record: a data node
		// seeds it on its own publish.
		return
	}
	e.issueFounderSeed(ctx, c, e.boot.API.Auth.Founder, writer, writer.Now, e.FleetTime(), run)
}

// issueFounderSeed is [Engine.seedFounder] for one seed, the zero seed
// withdrawing every first-person invitation. Its two writes note a refusal for
// now in run ([pendingInvitations]); a seam, so a refusal is tested against a
// real directory. The invitation's expiry is minted and judged on fleet, the
// engine's FleetTime() held to [fleettime.WindowClockErr]; now dates only the seed's
// id ([Engine.founderIDFresh]).
func (e *Engine) issueFounderSeed(ctx context.Context, c *Company, seed config.FounderSeed,
	invites invitationWriter, now func() time.Time, fleet fleettime.Clock, run *followRun) {

	if c == nil {
		return
	}
	fleet = fleet.WithinAtMost(fleettime.WindowClockErr)
	writer := pendingInvitations{invites: invites, run: run}
	e.withdrawFounderSeeds(ctx, writer, fleet, seed.InvitationID)
	if seed.IsZero() {
		return
	}
	if anybody, err := e.AnyPerson(ctx); err == nil && anybody {
		return
	}
	held, err := e.InvitationByID(ctx, seed.InvitationID)
	if err != nil {
		log.WarnContext(ctx, "founder_seed_not_issued", "invitation", seed.InvitationID,
			"error", err.Error(), "detail", "this node could not read whether the "+
				"invitation exists; the next config apply or restart retries it")
		return
	}
	if held.ID == "" && !e.founderIDFresh(ctx, seed.InvitationID, now()) {
		return
	}
	issued, err := writer.Invite(ctx, iamdomain.InviteMint{
		Email: seed.Email, Grants: []iam.Grant{iam.GrantAdmin}, Seat: seed.Seat,
		ExpiresAt: fleet.DeadlineIn(credential.EnrolmentLinkLifetime),
		OpID:      seed.InvitationID, Reason: founderReason, Unclaimed: true,
		Link: &iamdomain.InviteLink{ID: seed.InvitationID, Verifier: seed.InvitationSHA256},
	})
	switch {
	case errors.Is(err, iamdomain.ErrClaimed):
	case errors.Is(err, iamdomain.ErrOperationReused) && held.ID != "" && held.Spent(fleet):
		log.WarnContext(ctx, "founder_seed_spent", "invitation", seed.InvitationID,
			"detail", "nobody is enrolled and the seeded invitation was used or has "+
				"expired; set a new invitation in api.auth.founder and restart")
	case errors.Is(err, iamdomain.ErrOperationReused):
		log.WarnContext(ctx, "founder_seed_mismatch", "invitation", seed.InvitationID,
			"detail", "this invitation id was issued with another address, seat or "+
				"digest; set a new invitation_id beside the changed values and restart")
	case refusedForNow(err):
		// The step is pending, and says so once ([pendingStep]).
	case err != nil:
		log.WarnContext(ctx, "founder_seed_not_issued", "invitation", seed.InvitationID,
			"error", err.Error(), "detail", "the first person's invitation is not issued "+
				"yet; the next config apply or restart retries it")
	case issued.Outcome == statelog.OutcomeUnknown:
		log.WarnContext(ctx, "founder_seed_unconfirmed", "invitation", seed.InvitationID,
			"detail", "the invitation may not have landed; the next config apply or "+
				"restart asks again")
	case !issued.Position.IsZero():
		log.InfoContext(ctx, "founder_seed_issued", "invitation", issued.ID,
			"seat", seed.Seat, "expires_at", issued.ExpiresAt.Shown(), "outcome", issued.Outcome)
	}
}

// founderIDFresh reports whether a seeded invitation's id was minted within
// the operation keys' horizon of now: an id older than the ledger keeps, or
// ahead of this clock, is refused before it is issued.
func (e *Engine) founderIDFresh(ctx context.Context, id string, now time.Time) bool {
	key, err := uuid.Parse(id)
	if err != nil {
		return false
	}
	sec, nsec := key.Time().UnixTime()
	minted := time.Unix(sec, nsec).UTC()
	if minted.Before(now.Add(-statelog.MintHorizon)) || minted.After(now.Add(founderSkew)) {
		log.WarnContext(ctx, "founder_seed_refused", "invitation", id, "minted_at", minted,
			"detail", "the invitation id was minted too long ago or ahead of this "+
				"node's clock; mint a new one when the seed is set")
		return false
	}
	return true
}

// withdrawFounderSeeds cancels every open first-person invitation the seed no
// longer names, keep aside, so a rotated or removed seed leaves no link that
// still redeems as the company's first administrator.
func (e *Engine) withdrawFounderSeeds(ctx context.Context, writer invitationWriter,
	fleet fleettime.Clock, keep string) {

	reader := e.IAM()
	if reader == nil {
		return
	}
	q := iamdomain.InvitationsQuery{Fleet: fleet}
	for {
		page, err := reader.Invitations(ctx, q)
		if err != nil {
			log.WarnContext(ctx, "founder_seed_withdraw_failed", "error", err.Error(),
				"detail", "an earlier seed's invitation may still be open; the next "+
					"config apply or restart retries it")
			return
		}
		for _, row := range page.Invitations {
			if !row.FirstPerson || row.ID == keep {
				continue
			}
			op := statelog.DeriveOpID(row.CreatedAt, "withdraw_founder_seed", row.ID)
			_, err = writer.CancelInvitation(ctx, row.ID, op, founderWithdrawReason)
			switch {
			case refusedForNow(err):
				// The step is pending, and says so once ([pendingStep]).
				continue
			case err != nil:
				log.WarnContext(ctx, "founder_seed_withdraw_failed", "invitation", row.ID,
					"error", err.Error(), "detail", "the next config apply or restart retries it")
				continue
			}
			log.InfoContext(ctx, "founder_seed_withdrawn", "invitation", row.ID)
		}
		if page.Next == "" {
			return
		}
		q.After = page.Next
	}
}

// invitationWriter is the directory's two writes the founder seed makes,
// declared by their consumer.
type invitationWriter interface {
	Invite(ctx context.Context, in iamdomain.InviteMint) (iamdomain.InviteIssued, error)
	CancelInvitation(ctx context.Context, id, opID, reason string) (statelog.Result, error)
}

// pendingInvitations notes a refusal for now of a seed's invitation, or of the
// withdrawal of an earlier one, in the step's run ([followRun.note]). The next
// run sends the same operation: the seed's invitation id, a retry finding its
// own ([iamdomain.Writer.Invite]), and the withdrawal's id derived from the
// invitation it cancels.
type pendingInvitations struct {
	invites invitationWriter
	run     *followRun
}

func (r pendingInvitations) Invite(ctx context.Context, in iamdomain.InviteMint) (
	iamdomain.InviteIssued, error) {

	issued, err := r.invites.Invite(ctx, in)
	return issued, r.run.note(err)
}

func (r pendingInvitations) CancelInvitation(ctx context.Context, id, opID, reason string) (
	statelog.Result, error) {

	result, err := r.invites.CancelInvitation(ctx, id, opID, reason)
	return result, r.run.note(err)
}
