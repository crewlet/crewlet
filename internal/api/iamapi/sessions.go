package iamapi

import (
	"context"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/words"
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

// KeysWait is the longest that [Service.PostInvalidateAll] waits for every server to go by the company's new key, and endWait for everybody's end
// to land after that: as long as the command line waits for any other answer.
const (
	KeysWait = 10 * time.Second
	endWait  = 30 * time.Second
)

// olderKeysUnread is what an administrator is told where nobody can tell whether each server goes by a new key.
const olderKeysUnread = "Some older sessions may still work, because this server couldn't give the company a new key. " +
	"Do this once more in a minute. If it says the same then, the server's log says why."

// olderKeysCount is what they are told while a server doesn't.
func olderKeysCount(waits []fleetkeys.Waiting) string {
	said := make([]words.Said, len(waits))
	for i, w := range waits {
		said[i] = words.Said(w.String())
	}
	return "Some older sessions may still work until every server goes by the company's new key: " + words.And(said) +
		". Do this once more after that."
}

// PostInvalidateAll is `POST /iam/invalidate-all`, the restore runbook's last step, and what to do where somebody else may have a key of the
// company's: admin's, with a person present and a recent proof, stated on the authority table's row and again on the record
// ([iamdomain.ErrTokenRefused] for a machine token).
//
// WHAT A KEY SIGNED ENDS BY ANOTHER KEY ([Keys.SignOut]), a session above all: one from after the backup that the company came back from too,
// and one that somebody made with a key that got out, whatever numbers either carries. WHAT HAS A ROW ENDS BY THE COMPANY'S ONE NUMBER, a
// machine token or a link, without anybody's row being read. The key goes first, so that a token which somebody got through such a session
// ends too.
//
// Where a server doesn't go by the new key yet, or nobody can tell, the number moves all the same, and the answer says to do it once more. A
// CALLER THAT LEAVES COSTS NOTHING: the wait can outlast a proxy or somebody's patience, and they asked for the end.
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
	older := s.endsOlderKeys(ctx, op.id)
	ending, stop := context.WithTimeout(ctx, endWait)
	defer stop()
	ended, err := writer.InvalidateAll(ending, op.id, reason)
	bumped := ended.Result
	if err == nil && ownLanding(bumped) {
		log.WarnContext(r.Context(), "iam_generation_bumped",
			"by", iam.ActorFor(principal).Name,
			"position", bumped.Position.String(), "older_keys_accepted", older != nil,
			"detail", "Everyone in this company is now signed out.")
	}
	if err != nil || !landed(bumped) {
		older = nil // What to do is in the refusal, or in the answer that nobody knows. A retry finds out about the key too.
	}
	s.answerWrite(w, r, opID, bumped, err, older)
}

// endsOlderKeys has nothing count any more that a key of the company's signed for a person before op was asked for, and answers what the answer
// says where that isn't so on every server yet, nil where it is.
func (s *Service) endsOlderKeys(ctx context.Context, op string) map[string]any {
	ctx, stop := context.WithTimeout(ctx, KeysWait)
	defer stop()
	waits, err := s.keys.SignOut(ctx, op)
	switch {
	case err != nil:
		log.WarnContext(ctx, "iam_older_keys_not_ended", "op_id", op, "error", err)
		return map[string]any{"older_keys_accepted": true, "detail": olderKeysUnread}
	case len(waits) > 0:
		return map[string]any{"older_keys_accepted": true, "waits_for": waits, "detail": olderKeysCount(waits)}
	}
	return nil
}
