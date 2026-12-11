package iamapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// AuditRow is one entry of the identity estate's own trail, as `GET /iam/audit`
// answers it (exported for the suites that hold a reader of the answer to it).
//
// THE CREDENTIAL BESIDE THE ACTOR: `operator_id` is what the actor acted
// through — `pat:<id>` for a machine token acting as its owner,
// `session:<lineage>` for one of their browser sessions — and absent where the
// entry names none ([iamdomain.HistoryRow.OperatorID]). A token acts as its
// owner, so without it the actor alone read a token's gesture as the owner's.
type AuditRow struct {
	ID         string                 `json:"id"`
	Class      iamdomain.HistoryClass `json:"class"`
	ObjectKind string                 `json:"object_kind"`
	ObjectID   string                 `json:"object_id,omitempty"`
	Person     string                 `json:"person,omitempty"`
	Login      string                 `json:"login,omitempty"`
	Op         iamdomain.OpKind       `json:"op"`
	Actor      string                 `json:"actor,omitempty"`
	ActorKind  iam.Kind               `json:"actor_kind,omitempty"`
	OperatorID string                 `json:"operator_id,omitempty"`
	Reason     string                 `json:"reason,omitempty"`
	Summary    string                 `json:"summary,omitempty"`
	At         time.Time              `json:"at,omitzero"`
	Position   uint64                 `json:"position"`
}

// GetAudit is `GET /iam/audit`.
//
// # It pages by POSITION and never by time
//
// Two nodes' clocks are compared nowhere in this engine, so `since` is a
// position. A caller holding a timestamp passes `at=` instead and the route
// resolves it ONCE, against the rows' own instants, into a position — after
// which every page is a comparison between numbers the applier wrote.
//
// THE ANSWER CARRIES THE NODE'S OWN POSITION, so a reader can tell a quiet
// directory from a lagging node. Without it an empty page is ambiguous in the
// one direction that matters: nothing happened, or this node has not seen it.
func (s *Service) GetAudit(w http.ResponseWriter, r *http.Request) {
	// THE AUDIT LOG'S, refused while it is withheld; every record is still
	// written, so giving it back shows the whole trail (ADR-0209).
	if !s.admitAuditLog(w, r) {
		return
	}
	query := r.URL.Query()
	q := iamdomain.HistoryQuery{
		Person: query.Get("person"),
		Op:     iamdomain.OpKind(query.Get("event")),
	}
	if q.Op != "" && !q.Op.Valid() {
		httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeBadParams,
			map[string]string{"detail": strconv.Quote(string(q.Op)) +
				" isn't an event the identity log records."})
		return
	}
	for _, field := range []struct {
		name string
		into *uint64
	}{{"since", &q.Since}, {"before", &q.Before}} {
		raw := query.Get(field.name)
		if raw == "" {
			continue
		}
		value, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeBadParams,
				map[string]string{"detail": field.name + " takes a log " +
					"position, not a time. Use at= to start from a time."})
			return
		}
		*field.into = value
	}
	if raw := query.Get("at"); raw != "" {
		at, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeBadParams,
				map[string]string{"detail": "at must be an RFC 3339 time, " +
					"like 2026-10-15T09:00:00Z."})
			return
		}
		resolved, err := s.directory.PositionAt(r.Context(), at)
		if err != nil {
			s.unavailable(w, r, "resolve an instant to a position", err)
			return
		}
		q.Since = resolved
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
	page, err := s.directory.History(r.Context(), q)
	if err != nil {
		s.unavailable(w, r, "read the identity trail", err)
		return
	}
	events := make([]AuditRow, 0, len(page.Entries))
	for _, row := range page.Entries {
		events = append(events, AuditRow{
			ID: row.ID, Class: row.Class, ObjectKind: row.ObjectKind,
			ObjectID: row.ObjectID, Person: row.PersonID, Login: row.Login,
			Op:    row.Op,
			Actor: row.Actor, ActorKind: row.ActorKind,
			OperatorID: row.OperatorID, Reason: row.Reason,
			Summary: row.Summary, At: row.At, Position: row.Version,
		})
	}
	httpjson.Write(w, http.StatusOK, map[string]any{
		"events":   events,
		"next":     page.Next,
		"position": page.At.String(),
	})
}

// withheldUnreadRetrySeconds is how long a caller waits on a node that has
// not read the limits record yet: the health tick's five seconds, as a query
// answers a coordination store it could not reach.
const withheldUnreadRetrySeconds = 5

// admitAuditLog reports whether the audit log may be read, answering the
// refusal where it may not: `409 feature_withheld` while it is withheld, 503
// before this node has read whether it is.
func (s *Service) admitAuditLog(w http.ResponseWriter, r *http.Request) bool {
	if s.withheld == nil {
		return true
	}
	err := s.withheld(coord.FeatureAuditLog)
	var refused *coord.FeatureWithheldError
	switch {
	case err == nil:
		return true
	case errors.As(err, &refused):
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeFeatureWithheld, refused.Detail())
	default:
		log.WarnContext(r.Context(), "api_iam_audit_unread", "error", err)
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, withheldUnreadRetrySeconds,
			httpjson.Detail{"detail": "this node has not yet read whether the audit log is " +
				"part of this company's plan; ask again in a moment"})
	}
	return false
}
