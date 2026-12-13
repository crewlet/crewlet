package iamapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// THE INVITATIONS THIS ESTATE HOLDS: listed, and withdrawn.
//
// # A listing that never carries a link
//
// What an administrator needs of an outstanding invitation is who it was sent
// to, what it offers, who sent it and until when — and the one thing they may
// not have is the link, which the issue showed once and the estate keeps only
// a verifier of. So a row here is those facts and its state, and the link is
// re-issued rather than read back: cancel the invitation and invite again.

// invitationState is where one invitation stands, which a screen sorts and
// labels by.
type invitationState string

const (
	// invitationOpen is redeemable now: not redeemed, deadline ahead.
	invitationOpen invitationState = "open"

	// invitationExpired aged out unredeemed; the sweep collects it.
	invitationExpired invitationState = "expired"

	// invitationRedeemed created somebody — [invitationView.Person].
	invitationRedeemed invitationState = "redeemed"
)

// stateOf is one invitation's state on fleet — the predicates
// [iamdomain.InvitationRow.Spent] folds into one, redeemed told apart here for
// an administrator, who is entitled to know whom it created.
func stateOf(row iamdomain.InvitationRow, fleet fleettime.Clock) invitationState {
	switch {
	case !row.RedeemedAt.IsZero():
		return invitationRedeemed
	case row.Spent(fleet):
		return invitationExpired
	}
	return invitationOpen
}

// invitationView is one invitation as this surface renders it.
//
// NO LINK, NO SECRET, NO VERIFIER — the view type is what makes their absence
// structural, as [credentialView]'s is for a credential's.
type invitationView struct {
	ID string `json:"id"`

	// Email is the address, opened with this node's keyring for this one
	// answer; Sealed reports one this keyring cannot open, for
	// [personView.Sealed]'s reason.
	Email  string `json:"email,omitempty"`
	Sealed bool   `json:"sealed,omitempty"`

	// Seat is the handle of the human seat redeeming it binds, and which it
	// holds while it is open. Empty only on an invitation issued before
	// every invitation named a seat, which no longer redeems.
	Seat string `json:"seat,omitempty"`

	Grants    []iam.Grant `json:"grants"`
	InvitedBy string      `json:"invited_by,omitempty"`

	CreatedAt  time.Time          `json:"created_at,omitzero"`
	ExpiresAt  fleettime.Deadline `json:"expires_at,omitzero"`
	RedeemedAt time.Time          `json:"redeemed_at,omitzero"`

	// Person is who a redemption created, and empty until one did.
	Person string `json:"person,omitempty"`

	State invitationState `json:"state"`
}

// GetInvitations is `GET /iam/invitations`: the OPEN invitations, paged as
// `GET /iam/people` pages, and with `?all=true` the expired and redeemed ones
// this estate still holds as well.
func (s *Service) GetInvitations(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	q := iamdomain.InvitationsQuery{
		After: query.Get("after"), All: query.Get("all") == "true", Fleet: s.fleet,
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeBadParams,
				map[string]string{"detail": "limit must be a number."})
			return
		}
		q.Limit = limit
	}
	page, err := s.directory.Invitations(r.Context(), q)
	if err != nil {
		s.unavailable(w, r, "read the invitations", err)
		return
	}
	out := make([]invitationView, 0, len(page.Invitations))
	for _, row := range page.Invitations {
		view := invitationView{
			ID: row.ID, Seat: row.Seat, Grants: row.Grants,
			InvitedBy: row.InvitedBy, CreatedAt: row.CreatedAt,
			ExpiresAt: row.ExpiresAt, RedeemedAt: row.RedeemedAt,
			Person: row.Person, State: stateOf(row, s.fleet),
		}
		if view.Grants == nil {
			view.Grants = []iam.Grant{}
		}
		view.Email, view.Sealed = s.openInvitation(r, row.ID, row.Sealed)
		out = append(out, view)
	}
	httpjson.Write(w, http.StatusOK, map[string]any{
		"invitations": out,
		"next":        page.Next,
		"position":    page.At.String(),
	})
}

// openInvitation opens an invitation's address for this one answer, and
// reports one this node's keyring cannot open as sealed — for [Service.open]'s
// reason, as the invitation's own, since there is no person to bind it to.
// The invitation listing and the seat listing both open one through it, so
// the two cannot disagree about whether an address opens.
func (s *Service) openInvitation(r *http.Request, id, sealed string) (
	string, bool) {

	if sealed == "" {
		return "", false
	}
	email, err := s.opener.OpenInvitation(id, sealed)
	if err != nil {
		log.WarnContext(r.Context(), "api_iam_unseal_failed",
			"invitation", id, "error", err)
		return "", true
	}
	return email, false
}

// DeleteInvitation is `DELETE /iam/invitations/{id}`: an invitation nobody has
// redeemed, withdrawn: its link opens nothing from now on, exactly as an id
// nobody issued, and the address and the seat it held are free.
//
// A REDEEMED ONE IS 409 `stale`, NAMING WHOM IT CREATED: the link is spent,
// and removing that person undoes it. `stale` because the caller acted on a
// reading the redemption overtook (read the directory again), in a sentence of
// the surface's own, because the domain's error is written for a log and the
// dashboard shows a detail verbatim. An id the estate does not hold is 404.
func (s *Service) DeleteInvitation(w http.ResponseWriter, r *http.Request) {
	writer, ok := s.writerFor(r.Context())
	if !ok {
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
		return
	}
	id := r.PathValue("id")
	op, ok := s.opIDFor(w, r, "invitations-cancel", nil)
	if !ok {
		return
	}
	reason := reasonOr(r.URL.Query().Get("reason"),
		byCaller(r.Context(), "cancelled"))
	cancelled, err := writer.CancelInvitation(r.Context(), id, op.id, reason)
	var redeemed *iamdomain.InvitationRedeemed
	switch {
	case errors.Is(err, iamdomain.ErrNoInvitation):
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeNotFound,
			map[string]string{"detail": "There's no invitation with that id. " +
				"It may have been cancelled, used or expired."})
		return
	case errors.As(err, &redeemed):
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeStale,
			httpjson.Detail{"detail": "This invitation was already used. " +
				"Remove the person instead if they shouldn't have access.",
				"person": redeemed.Person, "id": id})
		return
	}
	if err == nil && ownLanding(cancelled) {
		s.audit.Emit(r.Context(), types.IAMInvitationCancelled{
			Invitation: id, By: callerName(r.Context()),
			OperatorID: callerOperator(r.Context()), Reason: reason,
		})
	}
	if err == nil && landed(cancelled) {
		s.withdrawMail(r.Context(), id)
	}
	s.answerWrite(w, r, op.key, cancelled, err, map[string]any{"id": id})
}

// withdrawMail takes a cancelled invitation's mail off the queue where this
// node sets a mail hook, so a link that no longer opens is not sent. A mail
// the hook already took is past recall; a withdrawal that fails is logged,
// and the link it carries answers 410 like any cancelled one.
func (s *Service) withdrawMail(ctx context.Context, id string) {
	if s.mail == nil {
		return
	}
	if err := s.mail.WithdrawInvitation(ctx, id); err != nil {
		log.WarnContext(ctx, "iam_invitation_mail_kept", "invitation", id, "error", err.Error())
	}
}
