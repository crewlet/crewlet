package iamapi

import (
	"context"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// sessionView is one session as the directory renders it.
//
// THE LINEAGE AND NOTHING DERIVED FROM THE COOKIE. A lineage is in every
// audit row and is not a secret; a bearer is, and a listing carrying anything
// a session could be resumed from would make this the surface worth
// attacking.
type sessionView struct {
	Lineage   string    `json:"lineage"`
	Person    string    `json:"person"`
	Epoch     uint64    `json:"epoch"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	EndedWhy  string    `json:"ended_reason,omitempty"`
	Live      bool      `json:"live"`

	// EnrolmentOnly is a session opened on a password alone where a second
	// factor is required, which may do nothing but enrol one.
	EnrolmentOnly bool `json:"enrolment_only,omitempty"`

	// UserAgent is the browser that opened the session and Remote the
	// address it opened from, so a person can tell which session to end;
	// absent where the session's start named none.
	UserAgent string `json:"user_agent,omitempty"`
	Remote    string `json:"remote,omitempty"`
}

// GetSessions is `GET /iam/people/{id}/sessions`.
func (s *Service) GetSessions(w http.ResponseWriter, r *http.Request) {
	held, err := s.directory.Sessions(r.Context(), r.PathValue("id"))
	if err != nil {
		s.unavailable(w, r, "read a person's sessions", err)
		return
	}
	out := make([]sessionView, 0, len(held))
	for _, row := range held {
		out = append(out, sessionView{
			Lineage: row.Lineage, Person: row.PersonID, Epoch: row.Epoch,
			CreatedAt: row.CreatedAt, ExpiresAt: row.ExpiresAt.Shown(),
			EndedAt: row.EndedAt, EndedWhy: row.EndedWhy,
			Live: row.Live(s.fleet), EnrolmentOnly: row.EnrolmentOnly,
			UserAgent: row.UserAgent, Remote: row.Remote,
		})
	}
	httpjson.Write(w, http.StatusOK, map[string]any{"sessions": out})
}

// DeleteSessions is `DELETE /iam/people/{id}/sessions`.
//
// One record, not N deletes: it bumps the person's REVOCATION EPOCH, which every
// bearer carries as minted, so one write ends every session and token, even
// those minted on nodes this one never spoke to. Individual deletes would race
// a session opening mid-sweep and miss what was minted between first and last.
//
// The proofs are the table's, not this route's (internal/authz, `selfRecency`):
// the person themselves is asked none (the first thing they do on finding an
// intruder), an administrator ending somebody else's is asked `step_up`.
func (s *Service) DeleteSessions(w http.ResponseWriter, r *http.Request) {
	writer, ok := s.writerFor(r.Context())
	if !ok {
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
		return
	}
	id := r.PathValue("id")
	reason := reasonOr(r.URL.Query().Get("reason"),
		byCaller(r.Context(), "every session ended"))
	op, ok := s.opIDFor(w, r, "sessions-revoke", nil)
	if !ok {
		return
	}
	opID := op.key
	revoked, err := writer.Revoke(r.Context(), id, op.id, reason)
	if err == nil && ownLanding(revoked) {
		log.InfoContext(r.Context(), "iam_sessions_revoked",
			"person", id, "position", revoked.Position.String())
		// SOMEBODY ENDING THEIR OWN is a sign-out everywhere; anybody
		// else ending them is a revocation, and the trail says which
		// because the second is the row an investigation looks for.
		why := types.EndRevoked
		if principal, how := iam.From(r.Context()); how == iam.Resolved &&
			principal.ID.String() == id {
			why = types.EndLogoutAll
		}
		s.audit.Emit(r.Context(), types.IAMSessionEnded{
			Person: id, Reason: why, By: callerName(r.Context()),
			OperatorID: callerOperator(r.Context()),
		})
	}
	s.answerWrite(w, r, opID, revoked, err, map[string]any{"id": id})
}

// MeasureWait is the longest [Service.PostInvalidateAll] waits for this node to
// measure its clock against the fleet's: three beats (statelog.PositionHeartbeat
// apart), since a data node measures first at its third, two after it started, and
// one may be missed.
const MeasureWait = 3 * statelog.PositionHeartbeat

// unmeasuredEnd is what an administrator is told about an end by a server that had
// not measured its clock ([iamdomain.Ended.Unmeasured]), this one or the one that made
// it for this one. ONLY SESSIONS: a token from after the backup has no row left.
const unmeasuredEnd = "The server that made this change hadn't measured its clock yet. " +
	"If the company was just restored from a backup, sessions from after that backup " +
	"may still work. Do this once more in a minute."

// unknownEnd is what an administrator is told about an end that some try under this
// operation made, maybe this one ([statelog.Result.Collapsed]): its record doesn't say
// whether whoever made it had measured its clock.
const unknownEnd = "A try under this operation id made this change, and whether the server " +
	"had measured its clock then isn't known. If the company was just restored from a " +
	"backup, do this once more under a new operation id."

// PostInvalidateAll is `POST /iam/invalidate-all`, the restore runbook's last step: admin's, with a
// person present and a recent proof, stated on the authority table's row and again on the record
// ([iamdomain.ErrTokenRefused] for a machine token).
//
// A backup taken before a revocation brings the rows it ended back, so an old cookie or token would
// work again. The company's one number is the only one that can go forward without reading anybody's
// row, and both carry it.
//
// IT WAITS FOR THIS NODE'S CLOCK first, which that number comes from: right after a restore the node
// has just started, and its rows and its log hold nothing newer than the backup. Without a measure it
// ends everything too, and says so, as it says of a repeat that it can't tell. A CALLER THAT LEAVES
// COSTS NOTHING: the wait can outlast a proxy or somebody's patience, and they asked for the end.
func (s *Service) PostInvalidateAll(w http.ResponseWriter, r *http.Request) {
	writer, ok := s.writerFor(r.Context())
	if !ok {
		httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
		return
	}
	principal, _ := iam.From(r.Context())
	reason := reasonOr(r.URL.Query().Get("reason"),
		"everyone in the company was signed out")
	op, ok := s.opIDFor(w, r, "sessions-invalidate", nil)
	if !ok {
		return
	}
	opID := op.key
	ctx := context.WithoutCancel(r.Context())
	waiting, stop := context.WithTimeout(ctx, MeasureWait)
	s.fleet.AwaitNumbers(waiting)
	stop()
	ending, stop := context.WithTimeout(ctx, MeasureWait)
	defer stop()
	ended, err := writer.InvalidateAll(ending, op.id, reason)
	bumped := ended.Result
	if err == nil && ownLanding(bumped) {
		log.WarnContext(r.Context(), "iam_generation_bumped",
			"by", iam.ActorFor(principal).Name,
			"position", bumped.Position.String(), "clock_unmeasured", ended.Unmeasured,
			"detail", "Everyone in this company is now signed out.")
	}
	var extra map[string]any
	switch {
	case err != nil || !landed(bumped):
	case bumped.Collapsed:
		extra = map[string]any{"clock_unknown": true, "detail": unknownEnd}
	case ended.Unmeasured:
		extra = map[string]any{"clock_unmeasured": true, "detail": unmeasuredEnd}
	}
	s.answerWrite(w, r, opID, bumped, err, extra)
}
