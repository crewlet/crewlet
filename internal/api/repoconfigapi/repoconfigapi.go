// Package repoconfigapi is Settings › Access's view of the repository configs
// each seat trusts (coord.RepoConfigTrust, ADR-0214): `GET
// /setup/access/repo-config-trusts`, every seat's or one's (`?seat=`), `GET
// /setup/access/repo-config-trusts/{id}`, one, and `DELETE` of that address,
// a person's revoke.
//
// # Who decides
//
// The reads are `setup.read`, admin's, as every `/setup` read is: a trust names
// the company's repositories and what a seat lets run in its box. A revoke is
// `setup.access.write` at the step-up, as saving what a seat may do at a vendor
// is: it changes what a seat's next start loads, writes no credential, and so
// is a person's own or their assistant's for them to approve, never a seat's
// (a seat withdraws its own through `trust_repository_config`).
//
// # One address per trust
//
// A trust is named by its seat, repository key, harness and digest, and the
// repository key is a remote's host and path, so no wildcard holds it. Its
// address is the seat's id and a digest of the rest ([TrustID]): one path
// segment, so a revoke previewed before it is sent reads exactly the trust it
// removes, at the version it removes it at (its `ETag`).
//
// # A revoke is held to the version read
//
// A trust is replaced at the same address only by the seat trusting the same
// digest again after a withdrawal, so a version that moved is a decision made
// since the person read it. `If-Match` carries the version read and is
// required: `428 bad_if_match` without it, `412 version_moved` with the trust
// as it stands where it moved, `404 not_found` where it is gone. The delete is
// the store's compare-and-set at that version (coord.RepoConfigTrusts), so a
// write landing between the read and the delete loses the delete, not the
// write. A running run keeps what its harness loaded at its start; the next
// start on any node reads the store and loads nothing for a trust withdrawn.
//
// # Every revoke is audited
//
// Each call to the revoke, refused ones included (the guard's refusals among
// them, rendered through the audit as internal/api/mcpapi's gestures are), is
// one `repo_config_trust_acted`, action `revoke`, its outcome read off the
// answer the route wrote; a delete sent whose answer was lost is `unknown`,
// since it may have landed. The record names the seat and the repository as
// the trust did.
//
// # A node without the store
//
// The trusts live in the fleet's coordination store. A node that holds none,
// or a store that did not answer, answers `503 unavailable`, never an empty
// list: an empty list is a company whose seats trust nothing.
package repoconfigapi

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
)

var log = logging.Get("api.repoconfig")

// The routes, by pattern.
const (
	ListRoute   = "GET /setup/access/repo-config-trusts"
	ReadRoute   = "GET /setup/access/repo-config-trusts/{id}"
	RevokeRoute = "DELETE /setup/access/repo-config-trusts/{id}"
)

// Store is where the trusts are kept ([coord.RepoConfigTrusts]).
type Store interface {
	RepoConfigTrustsOf(ctx context.Context, seat uuid.UUID) ([]coord.RepoConfigTrust, error)
	ListRepoConfigTrusts(ctx context.Context) ([]coord.RepoConfigTrust, error)
	DeleteRepoConfigTrust(ctx context.Context, ref coord.RepoConfigTrustRef, version uint64) (bool, error)
}

// Options wire the surface.
type Options struct {
	// Store is the fleet's record of the trusts. Nil, on a node that holds
	// no fleet store, answers every route unavailable.
	Store Store

	// Org is the organization the node runs, which names each seat by its
	// handle. Nil, or a nil organization, names none: a trust is still
	// listed and revoked by its seat's id.
	Org func() *org.Organization

	// Audit is where each revoke's `repo_config_trust_acted` is published:
	// required, since a withdrawal leaves no record anywhere else.
	Audit operator.AuditPublisher

	// Guard decides each route's policy; nil is the request context's
	// principal with no org chart, which decides every verb here.
	Guard authz.Guard

	// Clock is the fleet's time every route is decided on. Required.
	Clock fleettime.Clock
}

// Service is the surface.
type Service struct {
	store Store
	org   func() *org.Organization
	audit operator.AuditPublisher
	guard authz.Guard
	clock fleettime.Clock
}

// New builds the surface, refusing a missing dependency by name.
func New(opts Options) (*Service, error) {
	switch {
	case opts.Audit == nil:
		return nil, errors.New("repoconfigapi: Options.Audit is required: every revoke is audited")
	case opts.Clock.IsZero():
		return nil, errors.New("repoconfigapi: Options.Clock is required: a route is decided on the " +
			"fleet's time; pass the engine's FleetTime()")
	}
	guard := opts.Guard
	if guard == nil {
		guard = authz.ContextGuard(authz.NoChart{}, opts.Clock)
	}
	seats := opts.Org
	if seats == nil {
		seats = func() *org.Organization { return nil }
	}
	return &Service{store: opts.Store, org: seats, audit: opts.Audit, guard: guard, clock: opts.Clock}, nil
}

// Routes registers the surface, every route through [authz.Router].
func (s *Service) Routes(mux authz.Mux) error {
	reads := authz.NewRouter(mux, s.guard, s.clock)
	read := authz.Policy{Action: authz.ActionSetupRead}
	revokes := authz.NewRouter(mux, s.guard, s.clock).Refusing(s.refusedAudited)
	return errors.Join(
		reads.Handle(ListRoute, read, http.HandlerFunc(s.serveList)),
		reads.Handle(ReadRoute, read, http.HandlerFunc(s.serveRead)),
		revokes.Handle(RevokeRoute, authz.Policy{Action: authz.ActionSetupAccessWrite},
			s.audited(s.serveRevoke)))
}

// Trust is one trust as the routes answer it: the record, its address, its
// store version and its seat's handle ("" for a seat the organization no
// longer names, whose trusts the sweep removes).
type Trust struct {
	ID      string `json:"id"`
	Handle  string `json:"handle"`
	Version uint64 `json:"version"`
	coord.RepoConfigTrust
}

// ListAnswer is what the listing answers.
type ListAnswer struct {
	// Trusts are in the store's order (coord.SortRepoConfigTrusts). Always
	// a list.
	Trusts []Trust `json:"trusts"`
}

// RevokeAnswer is what a revoke answers: the trust as it was removed.
type RevokeAnswer struct {
	Revoked Trust `json:"revoked"`
}

// TrustID is the address of the trust ref names: its seat's id and the head
// of a digest of its repository key, harness and digest, each prefixed by its
// length so no two names share one.
func TrustID(ref coord.RepoConfigTrustRef) string {
	h := sha256.New()
	for _, part := range []string{ref.RepoKey, string(ref.Harness), ref.Digest} {
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(part))))
		h.Write([]byte(part))
	}
	return ref.Seat.String() + "." + hex.EncodeToString(h.Sum(nil)[:16])
}

// seatOfID is the seat an address names, false for one no trust could have.
func seatOfID(id string) (uuid.UUID, bool) {
	head, rest, ok := strings.Cut(id, ".")
	seat, err := uuid.Parse(head)
	if !ok || err != nil || seat == uuid.Nil || seat.String() != head || len(rest) != 32 {
		return uuid.Nil, false
	}
	_, err = hex.DecodeString(rest)
	return seat, err == nil && strings.ToLower(rest) == rest
}

// unavailableRetrySeconds is the wait a store that did not answer asks for:
// the coordination store's leader election, the likeliest reason.
var unavailableRetrySeconds = httpjson.RetrySeconds(statelog.ElectionRetryHint)

// serveList answers every trust, or the one seat's `?seat=` names by its id.
func (s *Service) serveList(w http.ResponseWriter, r *http.Request) {
	if !s.held(w) {
		return
	}
	ctx := r.Context()
	var trusts []coord.RepoConfigTrust
	var err error
	if raw := r.URL.Query().Get("seat"); raw != "" {
		seat, perr := uuid.Parse(raw)
		if perr != nil || seat == uuid.Nil {
			httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidQuery, httpjson.Detail{
				"detail": "seat is an agent seat's id (its agent_id), and " + strconv.Quote(raw) + " is not one"})
			return
		}
		trusts, err = s.store.RepoConfigTrustsOf(ctx, seat)
	} else {
		trusts, err = s.store.ListRepoConfigTrusts(ctx)
	}
	if err != nil {
		s.unread(w, r, err)
		return
	}
	out := ListAnswer{Trusts: make([]Trust, 0, len(trusts))}
	o := s.org()
	for _, t := range trusts {
		out.Trusts = append(out.Trusts, answered(o, t))
	}
	httpjson.Write(w, http.StatusOK, out)
}

// serveRead answers the trust the path names, its version as the `ETag`.
func (s *Service) serveRead(w http.ResponseWriter, r *http.Request) {
	if !s.held(w) {
		return
	}
	t, ok := s.find(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	w.Header().Set("ETag", strconv.Quote(strconv.FormatUint(t.Version, 10)))
	httpjson.Write(w, http.StatusOK, t)
}

// serveRevoke removes the trust the path names at the version If-Match
// carries.
func (s *Service) serveRevoke(w http.ResponseWriter, r *http.Request, c *call) {
	if !s.held(w) {
		return
	}
	version, ok := ifMatch(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	t, ok := s.find(w, r, r.PathValue("id"))
	if !ok {
		return
	}
	c.rec.RepoKey, c.rec.Repo, c.rec.Commit = t.RepoKey, t.Repo, t.Commit
	c.rec.Harness, c.rec.Digest = string(t.Harness), t.Digest
	removed, err := s.store.DeleteRepoConfigTrust(ctx, t.Ref(), version)
	if err != nil {
		c.unanswered = true
		log.WarnContext(ctx, "repo_config_trust_revoke_unanswered", "seat", t.Seat, "repo_key", t.RepoKey,
			"digest", t.Digest, "error", err.Error())
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, unavailableRetrySeconds, httpjson.Detail{
			"detail": "the coordination store did not answer the revoke, so it may or may not have " +
				"landed; read the trust again before revoking it again"})
		return
	}
	if !removed {
		// THE STORE'S COMPARE-AND-SET decides, never this read: the trust is
		// at another version, read before or moved since, or gone.
		now, found, err := s.lookup(ctx, t.Seat, r.PathValue("id"))
		switch {
		case err != nil:
			s.unread(w, r, err)
		case !found:
			gone(w, r.PathValue("id"))
		default:
			moved(w, version, &now)
		}
		return
	}
	httpjson.Write(w, http.StatusOK, RevokeAnswer{Revoked: t})
}

// held reports whether the node holds the store, answering the refusal where
// it does not.
func (s *Service) held(w http.ResponseWriter) bool {
	if s.store != nil {
		return true
	}
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, unavailableRetrySeconds, httpjson.Detail{
		"detail": "this node holds no coordination store to read seats' trusted repository configs " +
			"from; ask through a node that serves the dashboard"})
	return false
}

// find is the trust id names, answering the refusal where there is none or the
// store did not answer.
func (s *Service) find(w http.ResponseWriter, r *http.Request, id string) (Trust, bool) {
	seat, ok := seatOfID(id)
	if !ok {
		gone(w, id)
		return Trust{}, false
	}
	t, found, err := s.lookup(r.Context(), seat, id)
	switch {
	case err != nil:
		s.unread(w, r, err)
		return Trust{}, false
	case !found:
		gone(w, id)
		return Trust{}, false
	}
	return t, true
}

// lookup is the trust of seat at id, as the routes answer it.
func (s *Service) lookup(ctx context.Context, seat uuid.UUID, id string) (Trust, bool, error) {
	trusts, err := s.store.RepoConfigTrustsOf(ctx, seat)
	if err != nil {
		return Trust{}, false, err
	}
	for _, t := range trusts {
		if TrustID(t.Ref()) == id {
			return answered(s.org(), t), true, nil
		}
	}
	return Trust{}, false, nil
}

// answered is t as the routes answer it.
func answered(o *org.Organization, t coord.RepoConfigTrust) Trust {
	return Trust{ID: TrustID(t.Ref()), Handle: handleOf(o, t.Seat), Version: t.Version, RepoConfigTrust: t}
}

// handleOf is the handle of seat in o, "" where o names no such agent seat.
func handleOf(o *org.Organization, seat uuid.UUID) string {
	if o == nil {
		return ""
	}
	if r := o.AgentSeatByID(seat); r != nil {
		return r.Handle()
	}
	return ""
}

// unread answers a store that did not answer a read.
func (s *Service) unread(w http.ResponseWriter, r *http.Request, err error) {
	log.WarnContext(r.Context(), "repo_config_trusts_unread", "error", err.Error())
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, unavailableRetrySeconds, httpjson.Detail{
		"detail": "the coordination store did not answer, so the seats' trusted repository configs " +
			"could not be read; ask again"})
}

// gone answers an address no trust holds.
func gone(w http.ResponseWriter, id string) {
	httpjson.FailWithFields(w, http.StatusNotFound, httpjson.CodeNotFound, httpjson.Detail{
		"detail": "no seat trusts a repository config at " + strconv.Quote(id) + ": it was revoked, " +
			"withdrawn by its seat or swept; list the trusts again"})
}

// moved answers a revoke whose version the trust no longer holds, with the
// trust as it stands.
func moved(w http.ResponseWriter, read uint64, now *Trust) {
	httpjson.FailWithFields(w, http.StatusPreconditionFailed, httpjson.CodeVersionMoved, httpjson.Detail{
		"detail": "the trust is at version " + strconv.FormatUint(now.Version, 10) + ", not the " +
			strconv.FormatUint(read, 10) + " If-Match names, so it is not the trust you read (its seat " +
			"trusted it again since). Nothing was revoked; read it again and decide on that.",
		"trust": now})
}

// ifMatch is the version If-Match carries, answering the refusal where it
// carries none.
func ifMatch(w http.ResponseWriter, r *http.Request) (uint64, bool) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	version, err := strconv.ParseUint(strings.Trim(raw, `"`), 10, 64)
	if raw == "" || err != nil || version == 0 {
		httpjson.FailWithFields(w, http.StatusPreconditionRequired, httpjson.CodeBadIfMatch, httpjson.Detail{
			"detail": "If-Match must carry the trust's version as its ETag does (\"7\"), and it " +
				"carries " + strconv.Quote(raw) + ": a revoke removes the trust you read, not whatever " +
				"is there now"})
		return 0, false
	}
	return version, true
}

// call is one revoke as its audit records it: unanswered is a delete sent
// whose answer was lost, which may have landed.
type call struct {
	rec        types.RepoConfigTrustActed
	unanswered bool
}

// audited wraps the revoke so each call is one `repo_config_trust_acted`,
// its outcome read off the answer it wrote.
func (s *Service) audited(h func(http.ResponseWriter, *http.Request, *call)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := call{rec: s.record(r)}
		watched := operator.RecordAnswer(w)
		h(watched, r, &c)
		c.rec.Outcome, c.rec.Refusal = watched.Outcome()
		if c.unanswered && c.rec.Outcome == types.AuditFailed {
			c.rec.Outcome = types.AuditUnknown
		}
		operator.Audit(r.Context(), s.audit, types.NewRepoConfigTrustActed(c.rec))
	}
}

// refusedAudited renders a refusal the guard made before the revoke ran, and
// records it.
func (s *Service) refusedAudited(w http.ResponseWriter, r *http.Request, p authz.Policy, d authz.Decision) {
	rec := s.record(r)
	watched := operator.RecordAnswer(w)
	authz.EnvelopeRefusal(watched, r, p, d)
	rec.Outcome, rec.Refusal = watched.Outcome()
	operator.Audit(r.Context(), s.audit, types.NewRepoConfigTrustActed(rec))
}

// record is a revoke's audit record before its outcome: who asked, and the
// seat its address names.
func (s *Service) record(r *http.Request) types.RepoConfigTrustActed {
	by := auth.AttributionOf(r.Context())
	rec := types.RepoConfigTrustActed{ActorName: by.Name, ActorKind: string(by.Kind), OperatorID: by.OperatorID,
		Action: types.RepoConfigRevoke}
	if seat, ok := seatOfID(r.PathValue("id")); ok {
		rec.Agent, rec.AgentHandle = seat.String(), handleOf(s.org(), seat)
	}
	return rec
}
