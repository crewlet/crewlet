package iamapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/iamapi"
	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iam/session"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// --- the rig ------------------------------------------------------------- //

var (
	alice = uuid.MustParse("018f3a9c-0000-7000-8000-0000000000a1")
	bob   = uuid.MustParse("018f3a9c-0000-7000-8000-0000000000b2")
	carol = uuid.MustParse("018f3a9c-0000-7000-8000-0000000000c3")
	at    = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)

	// ciRelease is a service account a case adds to the rig's directory.
	ciRelease = uuid.MustParse("018f3a9c-0000-7000-8000-0000000000c9")
)

// rig is the surface over a directory and a writer that record what they were
// asked.
type rig struct {
	t         *testing.T
	service   *iamapi.Service
	directory *fakeDirectory
	writer    *fakeWriter
	audit     *recordingAudit
	keys      *fakeKeys
	mux       *http.ServeMux
}

func newRig(t *testing.T, options ...func(*iamapi.Options)) *rig {
	t.Helper()
	directory := &fakeDirectory{people: map[string]iamdomain.PersonRow{
		alice.String(): {
			ID: alice.String(), Kind: iam.KindPerson, Stage: iam.StageActive,
			Login: "alice.admin", Seat: "founder",
			NameSealed: []byte("sealed-name"), EmailSealed: []byte("sealed-email"),
			Grants: []iam.Grant{iam.GrantAdmin},
		},
		bob.String(): {
			ID: bob.String(), Kind: iam.KindPerson, Stage: iam.StageActive,
			Login: "bob.sre", Seat: "sre-desk", NameSealed: []byte("sealed-name"),
			Grants: []iam.Grant{iam.GrantWorklet},
		},
	}}
	writer, keys := &fakeWriter{}, &fakeKeys{}
	audit := &recordingAudit{}
	opts := iamapi.Options{Fleet: fleettime.New(func() time.Time { return at }, nil), Keys: keys,
		Audit:     audit,
		Directory: directory,
		Authority: func(principal iam.Principal) iamapi.Writer {
			actor := iam.ActorFor(principal)
			writer.actor, writer.operator = actor.Name, actor.OperatorID
			writer.kind, writer.grants = principal.Kind, principal.Grants
			writer.principal = principal.ID.String()
			return writer
		},
		Opener:       fakeOpener{},
		ExternalBase: "https://crewlet.example.com",
		Admin:        iam.AdminServe,
		TokenIDs:     func() []string { return nil },
		// EVERY BINDING HOLDS unless a case says otherwise: the rig's
		// administrator is bound to "founder", and a report that found
		// her dangling would be a finding no case asked for.
		Bindings: func(context.Context, iamdomain.PersonRow) (bool, string, error) {
			return false, "", nil
		},
		Seats: fakeSeats{seats: []session.Seat{
			{Handle: "founder", Name: "Founder", Kind: "human"},
		}},
		Now: func() time.Time { return at },
	}
	for _, apply := range options {
		apply(&opts)
	}
	service, err := iamapi.New(opts)
	if err != nil {
		t.Fatalf("build the surface: %v", err)
	}
	mux := http.NewServeMux()
	if err := service.Routes(mux); err != nil {
		t.Fatalf("mount: %v", err)
	}
	return &rig{t: t, service: service, directory: directory,
		writer: writer, audit: audit, keys: keys, mux: mux}
}

// answered is one request's outcome.
type answered struct {
	status int
	body   map[string]any
	header http.Header
}

// as runs one request as a principal.
func (r *rig) as(p iam.Principal, method, target string, body any) answered {
	r.t.Helper()
	return r.asWith(p, method, target, body, nil)
}

// asWith is [rig.as] with the request's headers set by prepare.
func (r *rig) asWith(p iam.Principal, method, target string, body any,
	header http.Header) answered {

	r.t.Helper()
	var payload *strings.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			r.t.Fatalf("encode: %v", err)
		}
		payload = strings.NewReader(string(encoded))
	}
	var req *http.Request
	if payload == nil {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, payload)
	}
	for name, values := range header {
		for _, v := range values {
			req.Header.Add(name, v)
		}
	}
	req = req.WithContext(iam.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	result := rec.Result()
	defer result.Body.Close()
	out := answered{status: result.StatusCode, header: result.Header}
	_ = json.NewDecoder(result.Body).Decode(&out.body)
	return out
}

// principals the cases act as.
//
// EVERY ONE PROVED WHO THEY ARE A MINUTE AGO, inside both step-up windows:
// the directory's writes ask for a recent proof, and a case about a grant or
// the self path must not be refused on the age of one; the step-up has cases
// of its own.
func administrator() iam.Principal {
	return proved(iam.Principal{
		ID: alice, Login: "alice.admin", Kind: iam.KindPerson,
		Stage: iam.StageActive, Seat: "founder",
		Grants: []iam.Grant{iam.GrantAdmin},
	})
}

// staleAdministrator is the administrator a day after they last proved who
// they are: every read of the directory still answers them, and every write of
// it asks them to prove it again.
func staleAdministrator() iam.Principal {
	p := administrator()
	p.ReauthAt = reauthIn(-time.Hour)
	return p
}

// proved gives p a proof of identity a minute old, the way the guard composes
// a signed-in person's deadlines from their session.
func proved(p iam.Principal) iam.Principal {
	p.ReauthAt = reauthIn(time.Hour - time.Minute)
	return p
}

// reauthIn is a step-up ceiling d after the rig's fleet clock reads, the clock
// every route of the rig decides on.
func reauthIn(d time.Duration) fleettime.Lapse {
	return fleettime.New(func() time.Time { return at }, nil).LapseIn(d)
}

// ordinary is somebody who signed in holding EVERY APP and not admin — the
// most a caller can carry and still be nobody this surface answers about
// anybody else, so a refusal of theirs is about admin and nothing less.
func ordinary() iam.Principal {
	return proved(iam.Principal{
		ID: bob, Login: "bob.sre", Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: slices.Clone(iam.Apps),
	})
}

type fakeDirectory struct {
	people   map[string]iamdomain.PersonRow
	creds    map[string][]iamdomain.CredentialRow
	sessions []iamdomain.SessionRecord
	err      error

	// history is the trail `GET /iam/audit` pages, and trail the last
	// query it asked of it.
	history []iamdomain.HistoryRow
	trail   iamdomain.HistoryQuery

	// bindings is who the directory binds to which seat and seatInvites
	// every invitation naming one; claimsErr is a directory this node
	// could not read them from, and claimedAt the instant the surface last
	// asked them open at.
	bindings    []iamdomain.SeatBinding
	seatInvites []iamdomain.SeatInvitation
	claimsErr   error
	claimedAt   time.Time

	// alone answers [fakeDirectory.Holdings] one person to a page.
	alone bool

	// invitations is every invitation the estate holds, and invited the
	// last query `GET /iam/invitations` asked of it.
	invitations []iamdomain.InvitationRow
	invited     iamdomain.InvitationsQuery
}

// Invitations answers every invitation it holds, the open ones alone unless
// the query asks for all — the reader's own predicate, [iamdomain.InvitationRow.Spent].
func (d *fakeDirectory) Invitations(_ context.Context, q iamdomain.InvitationsQuery) (
	iamdomain.InvitationPage, error) {

	d.invited = q
	if d.err != nil {
		return iamdomain.InvitationPage{}, d.err
	}
	var out iamdomain.InvitationPage
	for _, row := range d.invitations {
		if q.All || !row.Spent(q.Fleet) {
			out.Invitations = append(out.Invitations, row)
		}
	}
	return out, nil
}

// SeatClaims answers every binding and the invitations OPEN on fleet, as the
// reader's own predicate judges them — so a surface asking on any clock but
// its own is answered about other invitations than it meant. claimedAt is
// the fleet's earliest, where an invitation is judged.
func (d *fakeDirectory) SeatClaims(_ context.Context, fleet fleettime.Clock) (
	iamdomain.SeatClaims, error) {

	d.claimedAt = fleet.DeadlinesPassedBy()
	if d.claimsErr != nil {
		return iamdomain.SeatClaims{}, d.claimsErr
	}
	out := iamdomain.SeatClaims{Bindings: d.bindings}
	for _, inv := range d.seatInvites {
		if inv.Seat != "" && !inv.ExpiresAt.Passed(fleet) {
			out.Invitations = append(out.Invitations, inv)
		}
	}
	return out, nil
}

// fakeSeats is the company a case's node runs: its human seats, or none
// running at all.
type fakeSeats struct {
	seats   []session.Seat
	missing bool
}

func (f fakeSeats) HumanSeats() ([]session.Seat, bool) { return f.seats, !f.missing }

func (d *fakeDirectory) People(_ context.Context, q iamdomain.PeopleQuery) (
	iamdomain.PeoplePage, error) {

	if d.err != nil {
		return iamdomain.PeoplePage{}, d.err
	}
	ids := make([]string, 0, len(d.people))
	for id := range d.people {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var out iamdomain.PeoplePage
	for _, id := range ids {
		row := d.people[id]
		if q.Stage != "" && row.Stage != q.Stage {
			continue
		}
		out.People = append(out.People, row)
	}
	return out, nil
}

// Holdings is the whole directory in one page, or one person to a page where
// alone is set, as a page held to its bytes comes.
func (d *fakeDirectory) Holdings(ctx context.Context, after string) (iamdomain.HoldingPage, error) {
	page, err := d.People(ctx, iamdomain.PeopleQuery{})
	if err != nil {
		return iamdomain.HoldingPage{}, err
	}
	var out iamdomain.HoldingPage
	for i, row := range page.People {
		if row.ID <= after {
			continue
		}
		held := iamdomain.PersonHolding{Person: row}
		if row.Stage == iam.StageActive {
			held.Credentials = d.creds[row.ID]
		}
		out.People = append(out.People, held)
		if d.alone && i+1 < len(page.People) {
			out.Next = row.ID
			break
		}
	}
	return out, nil
}

func (d *fakeDirectory) Person(_ context.Context, id string) (
	iamdomain.PersonRow, error) {

	if d.err != nil {
		return iamdomain.PersonRow{}, d.err
	}
	row, ok := d.people[id]
	if !ok {
		return iamdomain.PersonRow{}, iamdomain.ErrNotFound
	}
	return row, nil
}

func (d *fakeDirectory) Credentials(_ context.Context, person string) (
	[]iamdomain.CredentialRow, error) {

	if d.err != nil {
		return nil, d.err
	}
	return d.creds[person], nil
}

func (d *fakeDirectory) Sessions(context.Context, string) (
	[]iamdomain.SessionRecord, error) {

	return d.sessions, d.err
}

func (d *fakeDirectory) History(_ context.Context, q iamdomain.HistoryQuery) (
	iamdomain.HistoryPage, error) {

	d.trail = q
	return iamdomain.HistoryPage{Entries: d.history}, d.err
}

func (d *fakeDirectory) PositionAt(context.Context, time.Time) (uint64, error) {
	return 0, d.err
}

// PersonByLogin answers the rows as the reader does: nobody is the zero
// sighting, never an error.
func (d *fakeDirectory) PersonByLogin(_ context.Context, login string) (
	iamdomain.Sighting, error) {

	if d.err != nil {
		return iamdomain.Sighting{}, d.err
	}
	for _, row := range d.people {
		if row.Login == login {
			return iamdomain.Sighting{ID: row.ID, Kind: row.Kind,
				Stage: row.Stage, Login: row.Login, Seat: row.Seat}, nil
		}
	}
	return iamdomain.Sighting{}, nil
}

// fakeWriter records what the surface asked of it.
type fakeWriter struct {
	actor    string
	operator string
	kind     iam.Kind
	grants   []iam.Grant

	// principal is the id of the principal the surface handed the
	// authority — who the domain decides a person's own mint on.
	principal string

	calls   []string
	created iamdomain.Creation
	invited iamdomain.InviteMint
	updated struct {
		OpID string
		Name *string
	}
	minted iamdomain.TokenMint
	err    error

	// identity is every identity change the surface asked for.
	identity []iamdomain.IdentityEdit

	// links is every issuer link change the surface asked for.
	links []iamdomain.IssuerLinkEdit

	// reasons is the reason the last call of each kind carried.
	reasons map[string]string

	// held is the credential set a credential write's rule is run
	// against, the way the real decide runs it against the snapshot.
	held []iamdomain.Credential

	// document, when a case sets it, is the person a document write's
	// rule is run against, and what it formed afterwards.
	document *iamdomain.Person

	// rerun, when set, is a SECOND snapshot the rule is run against
	// after the first — the real decide's round after a lost race, whose
	// verdict is the one that lands.
	rerun []iamdomain.Credential

	// outcomes is what a named call answers in place of `applied`: a
	// write nothing can establish, or one durable and not yet applied
	// here.
	outcomes map[string]statelog.Outcome

	// refusals is what a named call REFUSES with — a record's own decide
	// meeting what the surface's early read could not see.
	refusals map[string]error

	// unvouched names the calls whose `unknown` this node's ledger cannot
	// vouch for.
	unvouched map[string]bool

	// collapsed names the calls the framework answers from its ledger, as
	// a retry of an operation that had already landed: applied, with
	// nothing this call's decide computed — a credential write's rule is
	// never run.
	collapsed map[string]bool

	// readBack is what the domain says of a credential such a call added, nil for
	// one that stands ([iamdomain.ErrEndedSince], [iamdomain.ErrCollapsed]).
	readBack error

	// ops is the operation id every call was asked under, by call, in
	// order.
	ops map[string][]string

	// linkClosed is a create the framework answered from its ledger whose
	// person's first password link no longer opens — the domain's
	// [iamdomain.Created.LinkClosed].
	linkClosed bool

	// linkAnyway makes Create hand a person's link back beside ANY outcome,
	// an unknown one included — a writer breaking the domain's contract, as
	// the case holding the surface to its own guard needs.
	linkAnyway bool
}

// op records the operation id one call was asked under.
func (w *fakeWriter) op(what, opID string) {
	if w.ops == nil {
		w.ops = map[string][]string{}
	}
	w.ops[what] = append(w.ops[what], opID)
}

// reason records the reason one call carried.
func (w *fakeWriter) reason(what, why string) {
	if w.reasons == nil {
		w.reasons = map[string]string{}
	}
	w.reasons[what] = why
}

func (w *fakeWriter) did(what string) (statelog.Result, error) {
	w.calls = append(w.calls, what)
	if w.err != nil {
		return statelog.Result{}, w.err
	}
	if err := w.refusals[what]; err != nil {
		return statelog.Result{}, err
	}
	outcome := statelog.OutcomeApplied
	if o, set := w.outcomes[what]; set {
		outcome = o
	}
	result := statelog.Result{Outcome: outcome}
	if outcome != statelog.OutcomeUnknown {
		result.Position = statelog.Position{Stream: "CREWLET_IAM_LOG", Seq: 7}
		result.Collapsed = w.collapsed[what]
	} else {
		result.Unvouched = w.unvouched[what]
	}
	return result, nil
}

// Create answers a created PERSON's first password link as the domain does:
// derived for real, under a fixture key, from the person the surface derived
// from the operation's key — so a case about a retry holds the surface to
// handing back the same link — and only beside an outcome somebody can confirm.
func (w *fakeWriter) Create(_ context.Context, in iamdomain.Creation) (
	iamdomain.Created, error) {

	w.created = in
	w.reason("create", in.Reason)
	w.op("create", in.OpID)
	result, err := w.did("create")
	if err != nil || in.Kind != iam.KindPerson ||
		(result.Outcome == statelog.OutcomeUnknown && !w.linkAnyway) {
		return iamdomain.Created{Result: result}, err
	}
	if result.Collapsed && w.linkClosed {
		return iamdomain.Created{Result: result, LinkClosed: true}, nil
	}
	blinder, err := fixtureBlinder()
	if err != nil {
		return iamdomain.Created{}, err
	}
	id, err := blinder.PasswordLinkID(in.PersonID)
	if err != nil {
		return iamdomain.Created{}, err
	}
	secret, err := blinder.PasswordLinkSecret(id)
	if err != nil {
		return iamdomain.Created{}, err
	}
	return iamdomain.Created{Result: result, Link: &iamdomain.PasswordLink{
		Credential: id, Secret: secret, ExpiresAt: in.LinkExpiresAt}}, nil
}

// fixtureBlinder is the company key every derivation in these cases is made
// under, the fake writer's and a case's own alike.
func fixtureBlinder() (*iamdomain.Blinder, error) {
	return iamdomain.NewBlinder([]byte(strings.Repeat("k",
		iamdomain.MinBlindKeyBytes)))
}

func (w *fakeWriter) EditPerson(_ context.Context, in iamdomain.PersonEdit) (
	statelog.Result, error) {

	w.reason("update", in.Reason)
	w.updated.Name = in.Name
	return w.update(in.OpID, func(p iamdomain.Person) (iamdomain.Person, error) {
		p.Grants, _ = in.Grants.On(p.Grants)
		return p, nil
	})
}

func (w *fakeWriter) IssuePasswordLink(_ context.Context,
	in iamdomain.PasswordLinkIssue) (statelog.Result, error) {

	w.reason("update", in.Reason)
	result, err := w.update(in.OpID, func(p iamdomain.Person) (iamdomain.Person, error) {
		return in.On(p, at, w.MayConfer)
	})
	if err == nil && result.Collapsed {
		err = w.readBack
	}
	return result, err
}

// update is one record of the person's own document.
func (w *fakeWriter) update(opID string,
	form func(iamdomain.Person) (iamdomain.Person, error)) (statelog.Result, error) {

	w.updated.OpID = opID
	w.op("update", opID)
	if w.document != nil {
		// THE DECIDE'S OWN ROUND, against the document a case set: a
		// refusal publishes nothing and comes back unwrapped.
		formed, err := form(*w.document)
		if err != nil {
			w.calls = append(w.calls, "update")
			return statelog.Result{}, err
		}
		*w.document = formed
	}
	return w.did("update")
}

func (w *fakeWriter) SetStage(_ context.Context, _ string, _ iam.Stage,
	opID, reason string) (statelog.Result, error) {

	w.reason("stage", reason)
	w.op("stage", opID)
	return w.did("stage")
}

func (w *fakeWriter) RevokeCredential(_ context.Context,
	in iamdomain.CredentialRevocation) (iamdomain.CredentialRevoked, error) {

	var ended []iamdomain.EndedCredential
	result, err := w.credentials(in.OpID,
		func(held []iamdomain.Credential) (left []iamdomain.Credential, err error) {
			left, ended, err = in.Of(held, at)
			return left, err
		})
	if err != nil || result.Collapsed || result.Outcome == statelog.OutcomeUnknown {
		return iamdomain.CredentialRevoked{Result: result}, err
	}
	return iamdomain.CredentialRevoked{Result: result, Ended: ended}, nil
}

func (w *fakeWriter) ResetSecondFactor(_ context.Context,
	in iamdomain.SecondFactorReset) (statelog.Result, error) {

	return w.credentials(in.OpID,
		func(held []iamdomain.Credential) ([]iamdomain.Credential, error) {
			return iamdomain.WithoutSecondFactor(held), nil
		})
}

// credentials is one record of the person's credential set.
func (w *fakeWriter) credentials(opID string,
	form func([]iamdomain.Credential) ([]iamdomain.Credential, error)) (
	statelog.Result, error) {

	w.op("credentials", opID)
	if !w.collapsed["credentials"] {
		held, err := form(w.held)
		if err != nil {
			return statelog.Result{}, err
		}
		w.held = held
		if w.rerun != nil {
			if w.held, err = form(w.rerun); err != nil {
				return statelog.Result{}, err
			}
		}
	}
	return w.did("credentials")
}

func (w *fakeWriter) MintToken(_ context.Context, in iamdomain.TokenMint) (
	iamdomain.TokenMinted, error) {

	w.minted = in
	w.op("mint", in.OpID)
	result, err := w.did("mint")
	if err == nil && result.Collapsed && w.readBack != nil {
		return iamdomain.TokenMinted{Result: result}, w.readBack
	}
	// The domain stamps the expiry from the lifetime, on the rig's clock.
	return iamdomain.TokenMinted{Result: result, Grants: in.Grants,
		ExpiresAt: fleettime.StoredDeadline(at.Add(in.Lifetime))}, err
}

func (w *fakeWriter) SetIdentity(_ context.Context, in iamdomain.IdentityEdit) (
	statelog.Result, error) {

	w.identity = append(w.identity, in)
	w.op("identity", in.OpID)
	return w.did("identity")
}

func (w *fakeWriter) SetIssuerLink(_ context.Context, in iamdomain.IssuerLinkEdit) (
	statelog.Result, error) {

	w.links = append(w.links, in)
	w.reason("link", in.Reason)
	w.op("link", in.OpID)
	return w.did("link")
}

func (w *fakeWriter) Invite(_ context.Context, in iamdomain.InviteMint) (
	iamdomain.InviteIssued, error) {

	w.invited = in
	w.reason("invite", in.Reason)
	w.op("invite", in.OpID)
	result, err := w.did("invite")
	// THE REAL DERIVATION, under a fixture key: the id is the operation's,
	// and a case about a retry holds the surface to handing back the same
	// one.
	blinder, berr := fixtureBlinder()
	if berr != nil {
		return iamdomain.InviteIssued{}, berr
	}
	id, derr := blinder.InvitationID(in.OpID)
	if derr != nil {
		return iamdomain.InviteIssued{}, derr
	}
	secret, serr := blinder.InvitationSecret(id)
	if serr != nil {
		return iamdomain.InviteIssued{}, serr
	}
	return iamdomain.InviteIssued{Result: result, ID: id, Secret: secret,
		ExpiresAt: in.ExpiresAt}, err
}

func (w *fakeWriter) CancelInvitation(_ context.Context, _, opID, reason string) (
	statelog.Result, error) {

	w.reason("cancel", reason)
	w.op("cancel", opID)
	return w.did("cancel")
}

// MayConfer is the record's own rule ([iamdomain.Writer.MayConfer]), over the
// grants the rig's authority handed this writer: a case about a grant the
// caller may not confer is about the surface asking it, and a fake that
// admitted everything would pass it. THROUGH [iam.Expand] on both sides, as
// the domain compares — so an admin confers every app, and a name this build
// does not know is kept where the row holds it and refused where it is added.
// REFUSED AS THE DOMAIN REFUSES: a permission the caller lacks names it, and a
// name this build does not know names none.
func (w *fakeWriter) MayConfer(before, after []iam.Grant) error {
	held := iam.Expand(before)
	caller := iam.Principal{Grants: w.grants}
	for _, g := range after {
		if slices.Contains(held, g) || caller.Can(g) {
			continue
		}
		if !g.Valid() {
			return &iamdomain.Refusal{Grants: []iam.Grant{},
				Err: fmt.Errorf("%q isn't a permission", g)}
		}
		return &iamdomain.Refusal{Grants: []iam.Grant{g},
			Err: fmt.Errorf("conferring %s needs the same grant", g)}
	}
	return nil
}

func (w *fakeWriter) Revoke(_ context.Context, _, opID, reason string) (
	statelog.Result, error) {

	w.reason("revoke", reason)
	w.op("revoke", opID)
	return w.did("revoke")
}

func (w *fakeWriter) InvalidateAll(ctx context.Context, opID, _ string) (
	iamdomain.Ended, error) {

	if err := ctx.Err(); err != nil {
		return iamdomain.Ended{}, err
	}
	w.op("invalidate", opID)
	result, err := w.did("invalidate")
	return iamdomain.Ended{Result: result}, err
}

func (w *fakeWriter) Remove(_ context.Context, _, opID, reason string) (
	statelog.Result, error) {

	w.reason("remove", reason)
	w.op("remove", opID)
	return w.did("remove")
}

// fakeKeys is the company's own keys, which say of a sign-out what a case has them say.
type fakeKeys struct {
	asked []string // for which operations
	does  func(ctx context.Context) ([]fleetkeys.Waiting, error)
}

func (k *fakeKeys) SignOut(ctx context.Context, op string) ([]fleetkeys.Waiting, error) {
	k.asked = append(k.asked, op)
	if k.does == nil {
		return nil, nil
	}
	return k.does(ctx)
}

type fakeOpener struct{}

func (fakeOpener) Open(_ string, field iamdomain.Field, sealed string) (string, error) {

	if sealed == "" {
		return "", nil
	}
	if field == iamdomain.FieldName {
		return "Opened Name", nil
	}
	return "opened@example.com", nil
}

// Holds is a ring of one key.
func (fakeOpener) Holds(keyID string) bool { return keyID == "k1" }

// OpenInvitation opens an invitation's address, and refuses one sealed under a
// key this keyring does not hold — the fixture spells it `foreign`.
func (fakeOpener) OpenInvitation(_ string, sealed string) (string, error) {
	if sealed == "foreign" {
		return "", errors.New("sealed under a key this keyring does not hold")
	}
	return "invited@example.com", nil
}

// --- what the surface guards -------------------------------------------- //

// EVERY /iam ROUTE IS GUARDED, READS INCLUDED.
//
// For the reason /secrets guards its listing: a map of who can reach a
// company and how is worth as much to an attacker as the permissions
// themselves. The control is the ordinary principal — somebody who signed in
// holding every app and not admin — because a case that only tried an
// anonymous caller would pass on a surface that admitted every authenticated
// one.
//
// THE ONE READ THAT IS EVERYBODY'S is who holds each human seat (ADR-0033's
// overview): served to that same principal, and to nobody unresolved, with
// what it masks the seat listing's own cases' subject.
func TestEveryIamReadIsGuarded(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, target := range []string{
		"/iam/people",
		"/iam/people/" + alice.String(),
		"/iam/people/" + alice.String() + "/sessions",
		"/iam/check",
		"/iam/audit",
		"/iam/invitations",
		"/iam/node-tokens",
	} {
		got := r.as(ordinary(), http.MethodGet, target, nil)
		if got.status != http.StatusForbidden {
			t.Errorf("%s answered %d to a principal holding every app and not "+
				"admin, want 403 (body %v)", target, got.status, got.body)
		} else if grants, _ := got.body[authz.DetailGrants].([]any); !slices.Equal(grants,
			[]any{string(iam.GrantAdmin)}) {
			t.Errorf("%s refused naming %v, want [admin]", target, grants)
		}
		if got := r.as(iam.Principal{}, http.MethodGet, target, nil); got.status == http.StatusOK {
			t.Errorf("%s served an unresolved principal", target)
		}
	}
	if got := r.as(ordinary(), http.MethodGet, "/iam/seats", nil); got.status != http.StatusOK {
		t.Errorf("/iam/seats answered %d to a resolved principal, want 200: "+
			"who holds each seat is everybody's overview (body %v)",
			got.status, got.body)
	}
	if got := r.as(iam.Principal{}, http.MethodGet, "/iam/seats", nil); got.status == http.StatusOK {
		t.Error("/iam/seats served an unresolved principal")
	}
}

// SOMEBODY READS THEIR OWN ROW, AND NOT ANYBODY ELSE'S.
//
// The self arm is compared on the person ID and never on a login, which is the
// one place in the authority table where that is true: the estate keys on an
// id precisely because a person changes their login, so a self check against
// a mutable name would open the wrong row the day they swapped.
func TestAPersonReadsTheirOwnRowAndNobodyElses(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	own := r.as(ordinary(), http.MethodGet, "/iam/people/"+bob.String(), nil)
	if own.status != http.StatusOK {
		t.Errorf("their own row answered %d, want 200 (body %v)",
			own.status, own.body)
	}
	other := r.as(ordinary(), http.MethodGet, "/iam/people/"+alice.String(), nil)
	if other.status != http.StatusForbidden {
		t.Errorf("somebody else's row answered %d, want 403", other.status)
	}
}

// AND EDITING YOUR OWN ROW IS NOT A SELF GESTURE.
//
// Changing your own grants is the escalation this estate exists to close, so
// "it is my own row" must not be a way in: the directory WRITE has no self
// path at all, unlike the credential mint beside it.
//
// TWO THINGS CLOSE IT INDEPENDENTLY and this pins the pair rather than either
// alone — the mount names NO object, so the self arm has nothing to compare
// against, and the verb's class is [authz.ClassAdmin], which ignores the
// object entirely. Breaking one leaves the other holding, which is the point:
// a surface where the hole needs two mistakes is one that survives a
// refactor.
func TestEditingYourOwnRowIsNotASelfGesture(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(ordinary(), http.MethodPatch, "/iam/people/"+bob.String(),
		map[string]any{"grants": []string{string(iam.GrantAdmin)}})
	if got.status != http.StatusForbidden {
		t.Errorf("editing their own grants answered %d, want 403 (body %v)",
			got.status, got.body)
	}
	if len(r.writer.calls) != 0 {
		t.Errorf("the write reached the domain: %v", r.writer.calls)
	}
}

// --- what the surface renders ------------------------------------------- //

// THE SEALED VALUES ARE OPENED FOR THE PAGE AND THE VERIFIERS ARE NOT.
func TestTheListingOpensNamesAndNeverCarriesAVerifier(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodGet, "/iam/people", nil)
	if got.status != http.StatusOK {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	encoded, _ := json.Marshal(got.body)
	if !strings.Contains(string(encoded), "Opened Name") {
		t.Errorf("the listing did not open a name: %s", encoded)
	}
	for _, forbidden := range []string{"verifier", "sealed-name", "name_sealed"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Errorf("the listing carries %q: %s", forbidden, encoded)
		}
	}
}

// A VALUE THIS NODE'S KEYRING CANNOT OPEN RENDERS AS SEALED, NOT AS A FAILURE.
//
// A key dropped from the ring before the values were moved off it, or a restore
// under a different keyring, leaves ciphertext this node cannot open for a
// person it still knows. The row is served, marked sealed — never an empty name,
// which would read as somebody who never gave one — and the listing is not taken
// down over it. The CONTROL is the person beside them, whose values open.
func TestAValueTheKeyringCannotOpenRendersAsSealed(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(o *iamapi.Options) {
		o.Opener = failingOpener{person: bob.String(),
			err: fmt.Errorf("no key k2 on this ring: %w", secrets.ErrDecrypt)}
	})
	got := r.as(administrator(), http.MethodGet, "/iam/people/"+bob.String(), nil)
	if got.status != http.StatusOK {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	if sealed, _ := got.body["sealed"].(bool); !sealed {
		t.Errorf("a value the keyring cannot open rendered unsealed: %v", got.body)
	}
	if _, ok := got.body["removed"]; ok {
		t.Errorf("a person this node holds a row for rendered as removed: %v",
			got.body)
	}
	got = r.as(administrator(), http.MethodGet, "/iam/people", nil)
	if got.status != http.StatusOK {
		t.Fatalf("the listing answered %d over one unreadable row: %v",
			got.status, got.body)
	}
}

// failingOpener opens everybody's values but one person's, which it refuses
// with err.
type failingOpener struct {
	person string
	err    error
}

func (o failingOpener) Open(person string, field iamdomain.Field,
	sealed string) (string, error) {

	if person == o.person {
		return "", o.err
	}
	return fakeOpener{}.Open(person, field, sealed)
}

func (failingOpener) OpenInvitation(id, sealed string) (string, error) {
	return fakeOpener{}.OpenInvitation(id, sealed)
}

func (failingOpener) Holds(keyID string) bool { return fakeOpener{}.Holds(keyID) }

// A READ THIS NODE COULD NOT PERFORM IS 503 AND NEVER AN EMPTY LIST.
//
// An identity estate that could not be read and a company with nobody in it
// render identically as `[]`, and the second is an answer somebody acts on.
func TestAnUnreadableEstateIs503AndNeverAnEmptyDirectory(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.directory.err = errors.New("the replicated estate is not open")
	got := r.as(administrator(), http.MethodGet, "/iam/people", nil)
	if got.status != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503 (body %v)", got.status, got.body)
	}
	if _, listed := got.body["people"]; listed {
		t.Errorf("a failed read answered with a listing: %v", got.body)
	}
}

// --- what the surface writes -------------------------------------------- //

// THE WRITER ACTS AS THE CALLER, never as the node.
//
// An identity trail whose author field is the node is not a trail, so the
// authority is asked for one writer per party and the party comes from the
// RESOLVED principal rather than from a body.
func TestAWriteIsAuthoredByTheCallerAndNotByTheNode(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
		"grants": iam.Apps,
		"login":  "dana.sre", "email": "dana@example.com", "name": "Dana",
		"seat": "platform-lead",
	})
	if got.status != http.StatusCreated {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	// A PERSON ACTING AS A SEAT AUTHORS UNDER THE SEAT'S HANDLE, which is
	// iam.ActorFor's rule: the row names who they are in the company
	// rather than which credential they were holding.
	if r.writer.actor != "founder" {
		t.Errorf("the write was authored by %q, want the caller's own seat",
			r.writer.actor)
	}
	if r.writer.kind != iam.KindPerson {
		t.Errorf("author kind %q, want person", r.writer.kind)
	}
	if !slices.Contains(r.writer.grants, iam.GrantAdmin) {
		t.Errorf("the writer carries %v, which is not the caller's own set",
			r.writer.grants)
	}
	if r.writer.created.Login != "dana.sre" {
		t.Errorf("created %+v", r.writer.created)
	}
}

// A CREATE THAT NAMES A SEAT IS ONE RECORD, the seat inside it — the
// directory decides the address, the login and the seat together, so a seat
// somebody else holds refuses the create having created nobody. The seat is
// TRIMMED, as an invitation's is (the domain looks a handle up as given), and
// so are the login and the address: a padded address would be sealed with its
// padding for good, and one of nothing but spaces would reach the domain as an
// address rather than as none.
//
// Mutation: pass the seat, the login or the address untrimmed and the record
// names the spaces.
func TestACreateNamingASeatIsOneRecord(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
		"grants": iam.Apps,
		"login":  " dana.sre ", "email": " dana@example.com\t", "seat": " founder ",
	})
	if got.status != http.StatusCreated {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	if !slices.Equal(r.writer.calls, []string{"create"}) ||
		r.writer.created.Seat != "founder" || r.writer.created.Login != "dana.sre" ||
		r.writer.created.Email != "dana@example.com" {
		t.Errorf("the create asked for %v with seat %q, login %q and address %q, "+
			"want one create carrying each, trimmed", r.writer.calls,
			r.writer.created.Seat, r.writer.created.Login, r.writer.created.Email)
	}
	if got.body["seat"] != "founder" || got.body["login"] != "dana.sre" {
		t.Errorf("the answer names seat %v and login %v, want the ones the "+
			"record carries", got.body["seat"], got.body["login"])
	}

	// AN ADDRESS OF NOTHING BUT SPACES IS NONE: it reaches the domain empty,
	// which refuses it as a person nothing can find — 400, never the 500 a
	// blind of nothing was.
	r = newRig(t)
	r.writer.refusals = map[string]error{"create": fmt.Errorf(
		"%w: a person needs an address", iamdomain.ErrNotFindable)}
	got = r.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
		"grants": iam.Apps,
		"login":  "dana.sre", "email": "   ", "seat": "founder",
	})
	if r.writer.created.Email != "" || got.status != http.StatusBadRequest {
		t.Errorf("a blank address reached the writer as %q and answered %d %v, "+
			"want it empty and a 400", r.writer.created.Email, got.status, got.body)
	}
}

// A PERSON'S CREATE HANDS OUT THEIR FIRST PASSWORD LINK, AND A SERVICE
// ACCOUNT'S HANDS OUT NONE.
//
// An administrator's create IS the enrolment: the record carries a link that
// sets the person's password, and this answer is the one place it is shown
// (the reset screen's address, credential in the fragment, an invitation's week
// long). The login is the caller's or, left out, the address's proposal, and
// the answer says which. The CONTROL is a service account: no link, no expiry.
//
// Mutation: build the link from the invitation screen, drop the link's
// expiry, or propose no login, and the person's half goes red; ask a machine
// for an expiry and the control does.
func TestAPersonsCreateHandsOutTheirFirstPasswordLink(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
		"grants": iam.Apps,
		"email":  "Dana.Ng@Example.com", "name": "Dana", "seat": "platform-lead",
	})
	if got.status != http.StatusCreated {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	if r.writer.created.Login != "dana.ng" || got.body["login"] != "dana.ng" {
		t.Errorf("a create naming no login took %q and answered %v, want the "+
			"one the address proposes", r.writer.created.Login, got.body["login"])
	}
	if want := at.Add(credential.EnrolmentLinkLifetime); !r.writer.created.LinkExpiresAt.Shown().Equal(want) {
		t.Errorf("the first link expires at %s, want an invitation's week, %s",
			r.writer.created.LinkExpiresAt.Shown(), want)
	}
	person, _ := got.body["id"].(string)
	blinder, err := fixtureBlinder()
	if err != nil {
		t.Fatal(err)
	}
	id, err := blinder.PasswordLinkID(person)
	if err != nil {
		t.Fatalf("the answer names person %q: %v", person, err)
	}
	secret, err := blinder.PasswordLinkSecret(id)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://crewlet.example.com/dashboard#/reset/" + id + "." +
		secret; got.body["url"] != want || got.body["credential"] != id {
		t.Errorf("the link is %v (credential %v), want the reset screen built "+
			"from api.external_url, %q", got.body["url"], got.body["credential"],
			want)
	}
	if got.body["kind"] != string(iam.KindPerson) || got.body["expires_at"] == nil {
		t.Errorf("the answer is %v, want the kind and the link's expiry", got.body)
	}
	if detail, _ := got.body["detail"].(string); !strings.Contains(detail,
		"Send it to them yourself (Crewlet doesn't email this link).") {
		t.Errorf("the answer says %q, want who sends the link", detail)
	}

	machine := newRig(t)
	got = machine.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
		"grants": []iam.Grant{},
		"kind":   "machine", "login": "ci:release",
	})
	if got.status != http.StatusCreated {
		t.Fatalf("a service account's create answered %d (body %v)", got.status,
			got.body)
	}
	for _, handed := range []string{"url", "credential", "expires_at"} {
		if _, ok := got.body[handed]; ok {
			t.Errorf("a service account's create handed out a %s: %v", handed,
				got.body)
		}
	}
	if !machine.writer.created.LinkExpiresAt.IsZero() {
		t.Errorf("a service account's create asked for a link expiring at %s",
			machine.writer.created.LinkExpiresAt.Shown())
	}
}

// A LOGIN THE ADDRESS CANNOT PROPOSE IS ASKED FOR BY NAME, before anything is
// published — and an absent address is left to the domain, which names the
// address rather than a login the caller could not have typed. Mutation:
// publish the empty proposal and the first row reaches the writer.
func TestALoginTheAddressCannotProposeIsAskedFor(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
		"grants": iam.Apps,
		"email":  "___@example.com", "seat": "platform-lead",
	})
	if got.status != http.StatusBadRequest || got.body["field"] != "login" {
		t.Errorf("an address proposing nothing answered %d %v, want 400 naming "+
			"login", got.status, got.body)
	}
	if len(r.writer.calls) != 0 {
		t.Errorf("a create with no login published %v", r.writer.calls)
	}

	r = newRig(t)
	r.writer.refusals = map[string]error{"create": fmt.Errorf(
		"%w: a person needs an address", iamdomain.ErrNotFindable)}
	got = r.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
		"grants": iam.Apps,
		"seat":   "platform-lead",
	})
	if got.status != http.StatusBadRequest || got.body["field"] == "login" ||
		r.writer.created.Login != "" {
		t.Errorf("a create with no address answered %d %v, proposing %q — want "+
			"the domain's refusal of the address", got.status, got.body,
			r.writer.created.Login)
	}
}

// A PERSON IS NEVER CREATED, INVITED OR LEFT WITHOUT A SEAT.
//
// A person holds a human seat while they are here (ADR-0032). A create or
// invitation naming none (spaces included) is `400 seat_required` BEFORE
// anything is minted or published; an edit clearing the seat is the identity
// record's own refusal, which goes first, so it answers the same code with
// nothing landed. The CONTROLS are a service account, created with no seat and
// unbound with `seat: ""`, which is legal.
//
// Mutation: drop the create's or the invitation's early check and its rows
// publish; drop the domain refusal's arm from the answer and the edit answers
// `invalid_body`.
func TestAPersonIsNeverCreatedOrInvitedWithoutASeat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target string
		body         map[string]any
	}{
		{"a create naming no seat", "/iam/people",
			map[string]any{"login": "dana.sre", "email": "dana@example.com"}},
		{"a create naming a blank seat", "/iam/people",
			map[string]any{"login": "dana.sre", "email": "dana@example.com",
				"seat": "   "}},
		{"a person's create, spelled out", "/iam/people",
			map[string]any{"kind": "person", "email": "dana@example.com"}},
		{"an invitation naming no seat", "/iam/invitations",
			map[string]any{"email": "dana@example.com"}},
		{"an invitation naming a blank seat", "/iam/invitations",
			map[string]any{"email": "dana@example.com", "seat": " "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			got := r.as(administrator(), http.MethodPost, tc.target, tc.body)
			if got.status != http.StatusBadRequest ||
				got.body["error"] != string(httpjson.CodeSeatRequired) ||
				got.body["field"] != "seat" {
				t.Fatalf("answered %d %v, want 400 seat_required naming the field",
					got.status, got.body)
			}
			if len(r.writer.calls) != 0 {
				t.Errorf("a gesture naming no seat published %v", r.writer.calls)
			}
			for _, handed := range []string{"id", "url", "op_id"} {
				if _, ok := got.body[handed]; ok {
					t.Errorf("the refusal carries %s: %v", handed, got.body)
				}
			}
		})
	}

	t.Run("an edit clearing a person's seat", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.writer.refusals = map[string]error{"identity": fmt.Errorf(
			"%w: person %s holds a human seat", iamdomain.ErrSeatRequired, alice)}
		got := r.as(administrator(), http.MethodPatch, "/iam/people/"+alice.String(),
			map[string]any{"seat": "", "stage": "suspended", "name": "Alice"})
		if got.status != http.StatusBadRequest ||
			got.body["error"] != string(httpjson.CodeSeatRequired) ||
			got.body["field"] != "seat" || got.body["landed"] != nil {
			t.Errorf("answered %d %v, want 400 seat_required with nothing landed",
				got.status, got.body)
		}
		if !slices.Equal(r.writer.calls, []string{"identity"}) {
			t.Errorf("calls %v, want the refused identity record alone — "+
				"nothing after it", r.writer.calls)
		}
		if detail, _ := got.body["detail"].(string); detail == "" ||
			strings.Contains(detail, "iamdomain") {
			t.Errorf("the detail is %q, want a sentence of the surface's own",
				detail)
		}
	})

	t.Run("a service account, created with no seat (the control)", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		got := r.as(administrator(), http.MethodPost, "/iam/people",
			map[string]any{"kind": "machine", "login": "ci:release",
				"grants": []iam.Grant{}})
		if got.status != http.StatusCreated || r.writer.created.Seat != "" {
			t.Errorf("answered %d %v with seat %q, want 201 and no seat",
				got.status, got.body, r.writer.created.Seat)
		}
	})

	t.Run("a service account, unbound (the control)", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.directory.people[ciRelease.String()] = iamdomain.PersonRow{
			ID: ciRelease.String(), Kind: iam.KindMachine, Stage: iam.StageActive,
			Login: "ci:release", Seat: "founder",
		}
		got := r.as(administrator(), http.MethodPatch,
			"/iam/people/"+ciRelease.String(), map[string]any{"seat": " "})
		if got.status != http.StatusOK {
			t.Fatalf("status %d (body %v)", got.status, got.body)
		}
		if len(r.writer.identity) != 1 ||
			r.writer.identity[0].PersonID != ciRelease.String() ||
			r.writer.identity[0].Seat == nil || *r.writer.identity[0].Seat != "" ||
			r.writer.identity[0].Login != nil {
			t.Errorf("identity changes %+v, want one clearing the service "+
				"account's seat alone, filed under it", r.writer.identity)
		}
	})
}

// A PERSON IS NEVER CREATED OR INVITED WITHOUT STATING WHAT THEY MAY DO.
//
// No default could stand for an omission: everything and the overview alone
// are both legitimate, so a body naming neither is one whose author did not
// decide. So `grants` is REQUIRED on a create, a service account's included,
// and on an invitation: absent is `400 invalid_body` naming the field, decided
// BEFORE ANY KEY IS READ OR LINK MINTED, as a missing seat is. An unknown name
// is refused the same way, naming the set, never forwarded for the record to
// refuse as authority nobody holds. The CONTROL is each body with `grants`.
//
// Mutation: drop the requirement and the omitted bodies publish; read an
// absent list as `[]` and they publish holding nothing.
func TestAPersonIsNeverCreatedOrInvitedWithoutGrants(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target string
		body         map[string]any
	}{
		{"a person's create", "/iam/people", map[string]any{
			"login": "dana.sre", "email": "dana@example.com", "seat": "founder"}},
		{"a service account's create", "/iam/people", map[string]any{
			"kind": "machine", "login": "ci:release"}},
		{"an invitation", "/iam/invitations", map[string]any{
			"email": "dana@example.com", "seat": "founder"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			got := r.as(administrator(), http.MethodPost, tc.target, tc.body)
			if got.status != http.StatusBadRequest ||
				got.body["error"] != string(httpjson.CodeInvalidBody) ||
				got.body["field"] != "grants" {
				t.Fatalf("an omitted list answered %d %v, want 400 invalid_body "+
					"naming grants", got.status, got.body)
			}
			if detail, _ := got.body["detail"].(string); !strings.Contains(detail,
				"from "+words.And(iam.AllGrants)+", or [] for the overview only") {
				t.Errorf("the refusal reads %q, want the permissions named", detail)
			}
			if len(r.writer.calls) != 0 {
				t.Errorf("an omitted list published %v", r.writer.calls)
			}
			for _, handed := range []string{"id", "url", "op_id"} {
				if _, ok := got.body[handed]; ok {
					t.Errorf("the refusal carries %s: %v", handed, got.body)
				}
			}

			unknown := maps.Clone(tc.body)
			unknown["grants"] = []string{"worklet", "billing"}
			got = r.as(administrator(), http.MethodPost, tc.target, unknown)
			// IN THE ONE SENTENCE EVERY SURFACE REFUSES IT WITH: this route
			// answers before the record would, and its own hand-joined
			// list was the only words /iam ever told. Mutation: put
			// that list back and this fails.
			if got.status != http.StatusBadRequest || got.body["field"] != "grants" ||
				got.body["detail"] != iam.NotAGrant("billing")+"." {
				t.Errorf("a name this build does not know answered %d %v, want "+
					"400 with %q", got.status, got.body, iam.NotAGrant("billing"))
			}
			if len(r.writer.calls) != 0 {
				t.Errorf("an unknown name published %v", r.writer.calls)
			}

			stated := maps.Clone(tc.body)
			stated["grants"] = iam.Apps
			if got := r.as(administrator(), http.MethodPost, tc.target,
				stated); got.status != http.StatusCreated {
				t.Errorf("the control, with grants stated, answered %d %v",
					got.status, got.body)
			}
		})
	}
}

// AN EMPTY LIST IS THE OVERVIEW, NOT AN OMISSION.
//
// `[]` is a decision — somebody who reads the overview and uses no app
// (ADR-0033) — and it reaches the record as an empty set, where an omission is
// refused: the two must never collapse into one, in either direction. The
// CONTROL is a list naming an app, which reaches the record as given.
//
// Mutation: read `[]` as absent and these answer 400; carry the pointer's nil
// through as the record's grants and the control's assertions still hold while
// the empty case reaches the record as nil.
func TestAnEmptyGrantListIsTheOverview(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
		"login": "dana.sre", "email": "dana@example.com", "seat": "founder",
		"grants": []string{},
	})
	if got.status != http.StatusCreated {
		t.Fatalf("a create stating [] answered %d %v, want 201", got.status, got.body)
	}
	if r.writer.created.Grants == nil || len(r.writer.created.Grants) != 0 {
		t.Errorf("the record was asked for grants %#v, want an empty set", r.writer.created.Grants)
	}
	got = r.as(administrator(), http.MethodPost, "/iam/invitations", map[string]any{
		"email": "eve@example.com", "seat": "founder", "grants": []string{},
	})
	if got.status != http.StatusCreated {
		t.Fatalf("an invitation stating [] answered %d %v, want 201", got.status,
			got.body)
	}
	if r.writer.invited.Grants == nil || len(r.writer.invited.Grants) != 0 {
		t.Errorf("the invitation carries grants %#v, want an empty set",
			r.writer.invited.Grants)
	}
	got = r.as(administrator(), http.MethodPost, "/iam/invitations", map[string]any{
		"email": "fay@example.com", "seat": "founder",
		"grants": []string{"doclet"},
	})
	if got.status != http.StatusCreated ||
		!slices.Equal(r.writer.invited.Grants, []iam.Grant{iam.GrantDoclet}) {
		t.Errorf("the control answered %d and carries %v, want doclet",
			got.status, r.writer.invited.Grants)
	}
}

// A NAME THIS BUILD DOES NOT KNOW MAY BE REMOVED OVER HTTP, AND NEVER ADDED.
//
// A newer peer may write a permission this build does not know onto a row; it
// is KEPT AND IGNORED (ADR-0033). An administrator may take it off
// (`remove_grants`) and restate the whole set with it left on (an edit leaving
// it alone must not be refused for its presence), but never add it, as
// `add_grants` or in a whole set whose row lacks it: refused `400` naming the
// set before anything publishes.
//
// Mutation: refuse every unknown name in a whole set and the restatement goes
// red; stop refusing unknown additions and the two additions publish; refuse
// one in `remove_grants` and the tidy-up does.
func TestAnUnknownGrantMayBeRemovedButNotAddedOverHTTP(t *testing.T) {
	t.Parallel()
	carrying := func(t *testing.T) *rig {
		r := newRig(t)
		row := r.directory.people[bob.String()]
		row.Grants = []iam.Grant{iam.GrantWorklet, "billing"}
		r.directory.people[bob.String()] = row
		r.writer.document = &iamdomain.Person{V: iamdomain.DocumentVersion,
			Kind: iam.KindPerson, Stage: iam.StageActive, Grants: row.Grants}
		return r
	}
	for _, tc := range []struct {
		name   string
		body   map[string]any
		status int
		want   []iam.Grant
	}{
		{"taken off with remove_grants", map[string]any{
			"remove_grants": []string{"billing"}}, http.StatusOK,
			[]iam.Grant{iam.GrantWorklet}},
		{"kept by a whole set that restates it", map[string]any{
			"grants": []string{"worklet", "doclet", "billing"}}, http.StatusOK,
			[]iam.Grant{iam.GrantWorklet, iam.GrantDoclet, "billing"}},
		{"added with add_grants", map[string]any{
			"add_grants": []string{"payroll"}}, http.StatusBadRequest, nil},
		{"added inside a whole set", map[string]any{
			"grants": []string{"worklet", "billing", "payroll"}},
			http.StatusBadRequest, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := carrying(t)
			got := r.as(administrator(), http.MethodPatch,
				"/iam/people/"+bob.String(), tc.body)
			if got.status != tc.status {
				t.Fatalf("answered %d %v, want %d", got.status, got.body, tc.status)
			}
			if tc.status != http.StatusOK {
				if got.body["detail"] != iam.NotAGrant("payroll")+"." {
					t.Errorf("the refusal reads %v, want %q", got.body,
						iam.NotAGrant("payroll"))
				}
				if len(r.writer.calls) != 0 {
					t.Errorf("an unknown addition published %v", r.writer.calls)
				}
				return
			}
			if !slices.Equal(r.writer.document.Grants, tc.want) {
				t.Errorf("the document holds %v, want %v", r.writer.document.Grants,
					tc.want)
			}
		})
	}
}

// A TOKEN WRITING AN ADMINISTRATIVE RECORD IS `token_refused`, NOT A LACK OF
// AUTHORITY.
//
// The estate refuses every administrative record written through a machine
// token ([iamdomain.ErrTokenRefused], naming no permission): what keeps a token
// (which may carry admin, ADR-0033) off inviting, granting and suspending is
// that nobody is present. The answer is the presence-row code, 403
// `token_refused`, NO permission named, never `unauthorized`, which would send
// the caller to ask for admin they hold. Matched BEFORE the refusal arms, since
// every token refusal is one. The CONTROL is a refusal a permission lifts.
//
// Mutation: match the refusal arms first and every row answers `forbidden`.
func TestATokenWritingAnAdministrativeRecordIsTokenRefused(t *testing.T) {
	t.Parallel()
	byToken := &iamdomain.Refusal{Grants: []iam.Grant{}, Err: fmt.Errorf("%w: "+
		"the stage was asked through the machine token pat:x, and an "+
		"administrative identity record needs a person present — sign in",
		iamdomain.ErrTokenRefused)}
	for _, tc := range administrativeRequests() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.refusals = map[string]error{tc.call: byToken}
			got := r.as(administrator(), tc.method, tc.target, tc.body)
			if got.status != http.StatusForbidden ||
				got.body["error"] != string(httpjson.CodeTokenRefused) ||
				got.body[authz.DetailReason] != string(authz.ReasonTokenRefused) {
				t.Fatalf("answered %d %v, want 403 token_refused", got.status, got.body)
			}
			if grants, _ := got.body[authz.DetailGrants].([]any); len(grants) != 0 {
				t.Errorf("the refusal names %v: no permission admits a token here",
					grants)
			}
			for _, handed := range []string{"url", "token"} {
				if _, ok := got.body[handed]; ok {
					t.Errorf("a refused record handed out a %s", handed)
				}
			}

			// THE CONTROL: the same record refused for authority alone.
			r = newRig(t)
			r.writer.refusals = map[string]error{tc.call: &iamdomain.Refusal{
				Grants: []iam.Grant{iam.GrantAdmin},
				Err:    errors.New("this party may not")}}
			got = r.as(administrator(), tc.method, tc.target, tc.body)
			if got.status != http.StatusForbidden ||
				got.body["error"] != string(httpjson.CodeUnauthorized) {
				t.Errorf("a plain refusal answered %d %v, want 403 unauthorized",
					got.status, got.body)
			}
		})
	}
}

// administrativeRequest is one request whose record the identity estate locks
// against a credential that is not a person at a keyboard: the writer call the
// rig refuses, and the request that reaches it.
type administrativeRequest struct {
	name, call, method, target string
	body                       map[string]any
}

// administrativeRequests are a suspension, an invitation and a create.
func administrativeRequests() []administrativeRequest {
	return []administrativeRequest{
		{"a suspension", "stage", http.MethodPatch, "/iam/people/" + bob.String(),
			map[string]any{"stage": "suspended"}},
		{"an invitation", "invite", http.MethodPost, "/iam/invitations",
			map[string]any{"email": "dana@example.com", "seat": "founder",
				"grants": iam.Apps}},
		{"a create", "create", http.MethodPost, "/iam/people",
			map[string]any{"email": "dana@example.com", "seat": "founder",
				"grants": iam.Apps}},
	}
}

// THE ASSISTANT WRITING AN ADMINISTRATIVE RECORD IS ANSWERED AS THE TABLE
// ANSWERS IT, NOT AS A LACK OF AUTHORITY.
//
// The identity estate refuses every administrative record written through the
// Dashboard Assistant ([iamdomain.ErrAssistRefused], wrapping ErrRefused), and
// the authority table refuses the same request at the route with reason
// `assist_refused` (ADR-0052). The record's refusal is answered the same way:
// 403 `unauthorized` carrying that reason and NO permission, since the person
// holds what the gesture needs and takes it themselves. It is matched BEFORE
// the authority arm it wraps, and is never `token_refused`.
//
// Mutation: drop the arm and the reason is missing from every row.
func TestTheAssistantWritingAnAdministrativeRecordIsAssistRefused(t *testing.T) {
	t.Parallel()
	byAssistant := fmt.Errorf("%w: %w. Do it yourself from People & access",
		iamdomain.ErrRefused, iamdomain.ErrAssistRefused)
	for _, tc := range administrativeRequests() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.refusals = map[string]error{tc.call: byAssistant}
			got := r.as(administrator(), tc.method, tc.target, tc.body)
			if got.status != http.StatusForbidden ||
				got.body["error"] != string(httpjson.CodeUnauthorized) ||
				got.body[authz.DetailReason] != string(authz.ReasonAssistRefused) {
				t.Fatalf("answered %d %v, want 403 unauthorized naming %q",
					got.status, got.body, authz.ReasonAssistRefused)
			}
			if grants, _ := got.body[authz.DetailGrants].([]any); len(grants) != 0 {
				t.Errorf("the refusal names %v: no permission admits the assistant "+
					"here", grants)
			}
		})
	}
}

// A SEAT NAMED ON A NODE THAT RUNS NO COMPANY IS `409 no_active_revision`, NOT
// A 503.
//
// The domain cannot check a seat against an organisation this node does not
// run, and every node of a fresh install answers that the same after every
// wait — so the 503 it was, carrying "come back in two seconds", sent an
// administrator round a loop that only importing a company ends. It is the
// answer `GET /iam/seats` gives the same state, with the same hint.
//
// Mutation: drop the arm and every row answers 500.
func TestASeatOnANodeRunningNoCompanyIsNoActiveRevision(t *testing.T) {
	t.Parallel()
	noCompany := fmt.Errorf("%w: seat %q cannot be bound yet",
		iamdomain.ErrNoCompany, "founder")
	for _, tc := range []struct {
		name, call, method, target string
		body                       map[string]any
	}{
		{"a create", "create", http.MethodPost, "/iam/people",
			map[string]any{"email": "dana@example.com", "seat": "founder",
				"grants": iam.Apps}},
		{"an invitation", "invite", http.MethodPost, "/iam/invitations",
			map[string]any{"email": "dana@example.com", "seat": "founder",
				"grants": iam.Apps}},
		{"a move", "identity", http.MethodPatch, "/iam/people/" + bob.String(),
			map[string]any{"seat": "founder"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.refusals = map[string]error{tc.call: noCompany}
			got := r.as(administrator(), tc.method, tc.target, tc.body)
			if got.status != http.StatusConflict ||
				got.body["error"] != string(httpjson.CodeNoActiveRevision) ||
				got.header.Get("Retry-After") != "" {
				t.Errorf("answered %d %v (Retry-After %q), want 409 "+
					"no_active_revision with no Retry-After", got.status, got.body,
					got.header.Get("Retry-After"))
			}
			if hint, _ := got.body["hint"].(string); !strings.Contains(hint,
				"Import one with a human seat") {
				t.Errorf("the hint %q does not say what brings a seat", hint)
			}
			if _, handed := got.body["url"]; handed {
				t.Errorf("a refused gesture handed out a link: %v", got.body)
			}
		})
	}
}

// THE INVITE URL IS RETURNED EXACTLY ONCE, AND IT IS THE DASHBOARD'S SCREEN.
//
// The estate holds the invitation's id and a VERIFIER of the secret, so
// nothing stores the URL and no route reads one back. The answer carries the
// whole link, built from api.external_url rather than the request, and it is
// the dashboard's invitation screen, `/dashboard#/invite/<id>.<secret>` (not a
// JSON route a person clicking it in mail would see as a document). The
// credential rides in the FRAGMENT, which a browser never sends: no access log
// records either half.
//
// Mutation: build the link from the API route again and the shape fails;
// drop the secret and the link opens nothing.
func TestTheInviteUrlIsReturnedExactlyOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPost, "/iam/invitations",
		map[string]any{"email": "sarah@example.com", "seat": " platform-lead ",
			"grants": iam.Apps})
	if got.status != http.StatusCreated {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	link, _ := got.body["url"].(string)
	id, _ := got.body["id"].(string)
	blinder, err := fixtureBlinder()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := blinder.InvitationSecret(id)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://crewlet.example.com/dashboard#/invite/" + id + "." +
		secret; link != want {
		t.Errorf("the link is %q, want the dashboard's invitation screen "+
			"built from api.external_url, %q", link, want)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatalf("the link does not parse: %v", err)
	}
	if strings.Contains(parsed.Path+parsed.RawQuery, secret) ||
		strings.Contains(parsed.Path+parsed.RawQuery, id) {
		t.Errorf("the link carries its credential where a request would send "+
			"it (path %q, query %q) rather than in the fragment",
			parsed.Path, parsed.RawQuery)
	}
	if r.writer.invited.Seat != "platform-lead" {
		t.Errorf("the invitation binds seat %q, want the one named, trimmed",
			r.writer.invited.Seat)
	}
	if !r.writer.invited.ExpiresAt.Shown().Equal(at.Add(credential.EnrolmentLinkLifetime)) {
		t.Errorf("the invitation expires at %s, want %s",
			r.writer.invited.ExpiresAt.Shown(), at.Add(credential.EnrolmentLinkLifetime))
	}
	if got.body["seat"] != "platform-lead" {
		t.Errorf("the answer names seat %v, want the one the invitation holds",
			got.body["seat"])
	}
	// AND NOTHING READS IT BACK. The listing names the invitation and never
	// its link, and no route reads one invitation back: the one place the
	// URL exists is the answer above.
	r.directory.invitations = []iamdomain.InvitationRow{{
		ID: id, Sealed: "sealed", ExpiresAt: fleettime.StoredDeadline(at.Add(time.Hour)),
		Verifier: iamdomain.InvitationVerifier(secret),
	}}
	listed := r.as(administrator(), http.MethodGet, "/iam/invitations", nil)
	if listed.status != http.StatusOK {
		t.Fatalf("the listing answered %d (body %v)", listed.status, listed.body)
	}
	raw, _ := json.Marshal(listed.body)
	for _, leak := range []string{secret, iamdomain.InvitationVerifier(secret),
		inviteRoute} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("the listing carries %q, so an invitation link is "+
				"readable back: %s", leak, raw)
		}
	}
	if got := r.as(administrator(), http.MethodGet, "/iam/invitations/"+id,
		nil); got.status == http.StatusOK {
		t.Error("one invitation is readable back by its id")
	}
}

// inviteRoute is the dashboard screen an invitation's link opens, which no
// listing may name.
const inviteRoute = "#/invite/"

// --- the report ---------------------------------------------------------- //

// THE REPORT NAMES A COMPANY THAT CANNOT ADMINISTER ITSELF.
//
// No active person holding an enrolled credential holds admin, which is the
// one finding that is not somebody to fix but nobody left to fix them with —
// and `people_with_admin` counts the persons who do. Admin is counted through
// [iam.Expand]'s premise and nothing else: a row of every app and no admin is
// nobody's administrator. The CONTROL is the same company once its admin has
// set a password, which counts her and raises nothing.
//
// Mutation: count a row holding any permission at all and the tracker-only
// person makes the company administrable.
func TestTheCheckNamesACompanyWithNoAdmin(t *testing.T) {
	t.Parallel()
	password := func(person uuid.UUID) []iamdomain.CredentialRow {
		return []iamdomain.CredentialRow{{ID: "pw-" + person.String(),
			PersonID: person.String(), Method: iamdomain.MethodPassword}}
	}
	r := newRig(t)
	// Only bob — every app, no admin — holds a credential.
	r.directory.people[bob.String()] = iamdomain.PersonRow{
		ID: bob.String(), Kind: iam.KindPerson, Stage: iam.StageActive,
		Login: "bob.sre", Seat: "sre-desk", Grants: slices.Clone(iam.Apps),
	}
	r.directory.creds = map[string][]iamdomain.CredentialRow{
		bob.String(): password(bob)}
	got := r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if got.status != http.StatusOK {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	if !hasFinding(got.body, string(iamapi.KindNoAdminHolder)) {
		t.Errorf("the report does not name the missing administrator: %v",
			got.body)
	}
	if n, _ := got.body["people_with_admin"].(float64); n != 0 {
		t.Errorf("people_with_admin = %v with nobody enrolled holding admin",
			got.body["people_with_admin"])
	}

	// THE CONTROL: alice, who holds admin, sets a password.
	r.directory.creds[alice.String()] = password(alice)
	got = r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if hasFinding(got.body, string(iamapi.KindNoAdminHolder)) {
		t.Errorf("a company with an enrolled admin was reported without one: %v",
			got.body)
	}
	if n, _ := got.body["people_with_admin"].(float64); n != 1 {
		t.Errorf("people_with_admin = %v, want 1 — alice alone",
			got.body["people_with_admin"])
	}
}

// THE REPORT GOES BY THE CURSOR, NOT BY HOW MANY PEOPLE A PAGE HELD. A page ends
// at the bytes one answer takes as well as at its row count, so one short of its
// limit is not the last. Here each holds one person, and the finding is about
// the last. Mutation: stop at a page shorter than MaxPageSize and bob is missed.
func TestTheCheckReadsPastAShortPage(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.directory.alone = true
	ids := slices.Sorted(maps.Keys(r.directory.people))
	last := ids[len(ids)-1]
	r.directory.creds = map[string][]iamdomain.CredentialRow{}
	for _, id := range ids[:len(ids)-1] {
		r.directory.creds[id] = []iamdomain.CredentialRow{{ID: "pw-" + id, PersonID: id,
			Method: iamdomain.MethodPassword}}
	}
	got := r.as(administrator(), http.MethodGet, "/iam/check", nil)
	finding := findingOf(got.body, string(iamapi.KindNoCredential))
	if len(ids) < 2 || finding == nil || finding["person"] != last {
		t.Errorf("the report names %v without a credential, want %s, on the last page: %v",
			finding, last, got.body)
	}
}

// A SERVICE ACCOUNT HOLDING ADMIN LEAVES THE COMPANY WITH NO ADMIN.
//
// A service account may hold admin (ADR-0033), and its live token is a way in
// it has used — but no token ever writes an administrative identity record
// (internal/iamdomain refuses one written through a machine token, and the
// directory's write rows ask a person present), so a company whose only
// active admin is a service account is one where nobody can invite, grant or
// revoke. Counted, it would be reported administrable. The CONTROL is the
// same company with a person holding admin and a password beside it.
//
// Mutation: count every kind toward the administrators and the first half
// reports nothing.
func TestAServiceAccountHoldingAdminLeavesTheCompanyWithNoAdmin(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	robot := unboundServiceAccount()
	robot.Grants = []iam.Grant{iam.GrantAdmin}
	r.directory.people[ciRelease.String()] = robot
	r.directory.creds = map[string][]iamdomain.CredentialRow{
		ciRelease.String(): {{ID: "tok", PersonID: ciRelease.String(),
			Method: iamdomain.MethodToken, ExpiresAt: fleettime.StoredDeadline(at.Add(time.Hour))}},
	}
	got := r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if got.status != http.StatusOK {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	if !hasFinding(got.body, string(iamapi.KindNoAdminHolder)) {
		t.Errorf("a company whose only enrolled admin is a service account "+
			"was reported administrable: %v", got.body)
	}
	if n, _ := got.body["people_with_admin"].(float64); n != 0 {
		t.Errorf("people_with_admin = %v, want 0: a service account is no person",
			got.body["people_with_admin"])
	}

	// THE CONTROL: alice, a person holding admin, sets a password.
	r.directory.creds[alice.String()] = []iamdomain.CredentialRow{{ID: "pw",
		PersonID: alice.String(), Method: iamdomain.MethodPassword}}
	got = r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if hasFinding(got.body, string(iamapi.KindNoAdminHolder)) {
		t.Errorf("a person holding admin and a password left the company "+
			"reported without one: %v", got.body)
	}
	if n, _ := got.body["people_with_admin"].(float64); n != 1 {
		t.Errorf("people_with_admin = %v, want 1", got.body["people_with_admin"])
	}
}

// THE DANGLING ARM ASKS THE RULE AND REPORTS ITS SENTENCE, and a node that
// cannot ask skips the arm rather than reporting every bound person.
//
// The rule is the engine's — the request path's own seat table — so what this
// asserts is the surface's half: only a BOUND person is asked about, a
// dangling answer becomes a finding carrying the rule's own detail rather than
// a sentence written here, and a node with no seam reports nothing.
func TestTheDanglingArmReportsWhatTheRuleSays(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(o *iamapi.Options) { o.Bindings = nil })
	got := r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if got.status != http.StatusOK {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	if hasFinding(got.body, string(iamapi.KindDanglingBinding)) {
		t.Errorf("a node that cannot ask reported a dangling binding: %v", got.body)
	}

	// AND THE CONTROL: a node that CAN ask reports the one the rule
	// calls dangling, in the rule's own words, and asks about nobody the
	// directory does not bind — the service account acting as itself.
	var asked []string
	const why = `seat "founder" is a "agent" seat now, and only a "human" seat ` +
		`can be held. Move them to another human seat, or remove them`
	with := newRig(t, func(o *iamapi.Options) {
		o.Bindings = func(_ context.Context, row iamdomain.PersonRow) (bool, string, error) {
			asked = append(asked, row.ID)
			return row.Seat == "founder", why, nil
		}
	})
	with.directory.people[ciRelease.String()] = unboundServiceAccount()
	got = with.as(administrator(), http.MethodGet, "/iam/check", nil)
	finding := findingOf(got.body, string(iamapi.KindDanglingBinding))
	if finding == nil {
		t.Fatalf("a node that can read the chart reported nothing: %v", got.body)
	}
	if finding["detail"] != why || finding["seat"] != "founder" {
		t.Errorf("the finding reads %v, want the rule's own sentence about "+
			"\"founder\"", finding)
	}
	slices.Sort(asked)
	if want := []string{alice.String(), bob.String()}; !slices.Equal(asked, want) {
		t.Errorf("the rule was asked about %v, want the two bound people %v "+
			"and never the unbound service account", asked, want)
	}
}

// unboundServiceAccount is a service account acting as itself: the one
// principal the directory holds that binds no seat.
func unboundServiceAccount() iamdomain.PersonRow {
	return iamdomain.PersonRow{
		ID: ciRelease.String(), Kind: iam.KindMachine, Stage: iam.StageActive,
		Login: "ci:release",
	}
}

// A BINDING THE NODE CANNOT JUDGE IS COUNTED, NEVER REPORTED AND NEVER HIDDEN.
//
// A node running no company yet cannot say whether a seat exists. Reporting the binding as dangling would send an administrator to
// unbind somebody whose seat is there; saying nothing at all would print
// "nothing to report" during exactly the stall that hides a real residue. So
// the answer carries how many it could not check.
func TestABindingTheChartCannotJudgeIsCountedAsUnchecked(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(o *iamapi.Options) {
		o.Bindings = func(context.Context, iamdomain.PersonRow) (bool, string, error) {
			return false, "", errors.New("this node runs no company yet")
		}
	})
	r.directory.people[ciRelease.String()] = unboundServiceAccount()
	got := r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if hasFinding(got.body, string(iamapi.KindDanglingBinding)) {
		t.Errorf("a binding nobody could judge was reported dangling: %v", got.body)
	}
	if n, _ := got.body["bindings_unchecked"].(float64); n != 2 {
		t.Errorf("bindings_unchecked = %v, want 2 — the two bound people whose "+
			"seats the chart could not answer for, and never the service "+
			"account that binds none", got.body["bindings_unchecked"])
	}

	// AND THE CONTROL: a chart that answers leaves nothing unchecked.
	fine := newRig(t)
	got = fine.as(administrator(), http.MethodGet, "/iam/check", nil)
	if n, present := got.body["bindings_unchecked"].(float64); !present || n != 0 {
		t.Errorf("bindings_unchecked = %v on a node that checked everything",
			got.body["bindings_unchecked"])
	}
}

// AN ADMIN A REFUSING NODE CLAMPS IS REPORTED, because the row holds admin
// and this node does not honour it — a legal state on a fleet whose nodes
// disagree about `api.auth.admin`, which nothing else would say. Only admin is
// ever clamped: the person's apps are kept, so bob, who holds an app and no
// admin, raises nothing. The CONTROL is a node that serves admin, where alice
// raises nothing either.
//
// Mutation: raise it for any row holding a permission and bob is reported;
// raise it whatever the posture and the control goes red.
func TestTheCheckNamesAnAdminARefusingNodeClamps(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(o *iamapi.Options) { o.Admin = iam.AdminRefuse })
	got := r.as(administrator(), http.MethodGet, "/iam/check", nil)
	finding := findingOf(got.body, string(iamapi.KindAdminClamped))
	if finding == nil || finding["person"] != alice.String() ||
		finding["grant"] != string(iam.GrantAdmin) {
		t.Errorf("the report does not name alice's clamped admin: %v", got.body)
	}
	rows, _ := got.body["findings"].([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if row["kind"] == string(iamapi.KindAdminClamped) &&
			row["person"] == bob.String() {
			t.Errorf("bob, who holds no admin, was reported clamped: %v", row)
		}
	}

	serving := newRig(t)
	got = serving.as(administrator(), http.MethodGet, "/iam/check", nil)
	if hasFinding(got.body, string(iamapi.KindAdminClamped)) {
		t.Errorf("a node serving admin reported a clamp: %v", got.body)
	}
}

// THE REPORT IS IN THE ORDER IT SAYS IT IS, and stable within a kind.
//
// [iamapi.FindingKinds] was declared "the order the report renders them" and
// read by nothing, while findings came out person by person with only the
// missing administrator put first — so the CLI and the dashboard, which both
// promise that order, printed whatever order the rows walked in. Every kind is
// raised here by one or two people, and the answer must be grouped by kind in
// the declared order with each kind's people in the directory's order.
//
// Mutation: drop the sort and the report is alice's, then bob's; sort
// unstably and the two people's missing credentials may swap.
func TestTheReportIsInTheOrderItSaysItIs(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(o *iamapi.Options) {
		o.Admin = iam.AdminRefuse
		o.Bindings = func(_ context.Context, row iamdomain.PersonRow) (bool, string, error) {
			return row.Seat == "founder", "the seat founder is not in the org chart", nil
		}
	})
	r.directory.people[carol.String()] = iamdomain.PersonRow{ID: carol.String(),
		Kind: iam.KindPerson, Stage: iam.StageActive, Login: "carol.lee"}
	r.directory.creds = map[string][]iamdomain.CredentialRow{carol.String(): {
		{ID: "pw", PersonID: carol.String(), Method: iamdomain.MethodPassword,
			SealedUnder: "k0"}}}
	got := r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if got.status != http.StatusOK {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	var order []string
	rows, _ := got.body["findings"].([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		who, _ := row["login"].(string)
		order = append(order, row["kind"].(string)+" "+who)
	}
	want := []string{
		string(iamapi.KindNoAdminHolder) + " ",
		string(iamapi.KindNoCredential) + " alice.admin",
		string(iamapi.KindNoCredential) + " bob.sre",
		string(iamapi.KindSignInKeyMissing) + " carol.lee",
		string(iamapi.KindDanglingBinding) + " alice.admin",
		string(iamapi.KindAdminClamped) + " alice.admin",
	}
	if !slices.Equal(order, want) {
		t.Errorf("the report reads\n  %s\nwant\n  %s", strings.Join(order, "\n  "),
			strings.Join(want, "\n  "))
	}
}

// A LIVE LINK IS A WAY IN, AND NOT AN ENROLMENT.
//
// A person created a minute ago holds their first password link and nothing
// else: they CAN get in, so they are not reported as holding no credential —
// but they have not, so a company whose only holder of admin is them is
// one nobody can administer yet, and the report says so in its own words,
// "an enrolled credential". A link that lapsed is no way in at all, and the
// finding names the reset that repairs it. The CONTROL is the same person
// holding a password.
//
// Mutation: count a link toward the administrators and the missing one goes
// unreported; stop counting it as a way in and the new person is reported.
func TestALiveLinkIsAWayInAndNotAnEnrolment(t *testing.T) {
	t.Parallel()
	link := func(expires time.Time) []iamdomain.CredentialRow {
		return []iamdomain.CredentialRow{{ID: "first", PersonID: alice.String(),
			Method: iamdomain.MethodReset, ExpiresAt: fleettime.StoredDeadline(expires)}}
	}
	nocred := func(body map[string]any) bool {
		finding := findingOf(body, string(iamapi.KindNoCredential))
		return finding != nil && finding["person"] == alice.String()
	}

	r := newRig(t)
	r.directory.creds = map[string][]iamdomain.CredentialRow{
		alice.String(): link(at.Add(time.Hour))}
	got := r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if nocred(got.body) {
		t.Errorf("a person holding a live first link was reported holding no "+
			"credential: %v", got.body)
	}
	if !hasFinding(got.body, string(iamapi.KindNoAdminHolder)) {
		t.Errorf("a company whose only administrator has never set a password "+
			"was reported administrable: %v", got.body)
	}

	r = newRig(t)
	r.directory.creds = map[string][]iamdomain.CredentialRow{
		alice.String(): link(at.Add(-time.Hour))}
	got = r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if !nocred(got.body) {
		t.Errorf("a person whose only link lapsed was not reported: %v", got.body)
	}
	if detail, _ := findingOf(got.body,
		string(iamapi.KindNoCredential))["detail"].(string); !strings.Contains(detail,
		"/password-reset") {
		t.Errorf("the finding reads %q, want the reset that repairs it", detail)
	}

	r = newRig(t)
	r.directory.creds = map[string][]iamdomain.CredentialRow{
		alice.String(): {{ID: "pw", PersonID: alice.String(),
			Method: iamdomain.MethodPassword}}}
	got = r.as(administrator(), http.MethodGet, "/iam/check", nil)
	if nocred(got.body) || hasFinding(got.body, string(iamapi.KindNoAdminHolder)) {
		t.Errorf("an administrator holding a password was reported: %v", got.body)
	}

	// AND A SERVICE ACCOUNT WITH NO TOKEN is told to mint one: it has no
	// password, so the reset link a person's finding names is refused for it.
	r.directory.people[ciRelease.String()] = iamdomain.PersonRow{
		ID: ciRelease.String(), Kind: iam.KindMachine, Stage: iam.StageActive,
		Login: "ci:release",
	}
	got = r.as(administrator(), http.MethodGet, "/iam/check", nil)
	rows, _ := got.body["findings"].([]any)
	var machine string
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if row["kind"] == string(iamapi.KindNoCredential) &&
			row["person"] == ciRelease.String() {
			machine, _ = row["detail"].(string)
		}
	}
	if !strings.Contains(machine, "/iam/credentials?person=") ||
		strings.Contains(machine, "password-reset") {
		t.Errorf("a service account with no token reads %q, want the mint that "+
			"repairs it", machine)
	}
}

// WHOSE SIGN-IN THIS NODE CAN'T CHECK IS NAMED, WITH WHAT ENDS IT.
//
// Every password this node refuses waits for these people, so the list holds
// everybody who could sign in and nobody else: a suspended person's, a revoked
// one and one under a key this ring has are not there. The finding names the key
// and the way out: the reset link and that credential's revocation, and first the
// second factor's reset where its seed is under a lost key too.
//
// Mutations: report every password under a missing key and the suspended person
// is named, whom no reset link can help; look at passwords alone and somebody
// whose code nothing can check is not.
func TestASignInUnderAMissingKeyIsNamedWithItsWaysOut(t *testing.T) {
	t.Parallel()
	under := func(method iamdomain.CredentialMethod, key string, revoked time.Time) iamdomain.CredentialRow {
		return iamdomain.CredentialRow{ID: string(method) + "-" + key, PersonID: alice.String(),
			Method: method, SealedUnder: key, RevokedAt: revoked}
	}
	const password, totp = iamdomain.MethodPassword, iamdomain.MethodTOTP
	const link, factor = "/password-reset", "/mfa/reset"
	revoke := "DELETE /iam/credentials/password-k0"
	for name, tc := range map[string]struct {
		creds []iamdomain.CredentialRow
		stage iam.Stage
		says  []string // in this order; none is no finding
		not   string
	}{
		"a password under a key this node lacks": {
			[]iamdomain.CredentialRow{under(password, "k0", time.Time{}), under(totp, "k1", time.Time{})},
			iam.StageActive, []string{`"k0"`, link, revoke}, factor},
		"a second factor alone": {
			[]iamdomain.CredentialRow{under(password, "k1", time.Time{}), under(totp, "k0", time.Time{})},
			iam.StageActive, []string{`"k0"`, factor}, link},
		"both, under two keys": {
			[]iamdomain.CredentialRow{under(totp, "k9", time.Time{}), under(password, "k0", time.Time{})},
			iam.StageActive, []string{`"k0" and "k9"`, factor, link, revoke}, ""},
		"under this node's key": {[]iamdomain.CredentialRow{under(password, "k1", time.Time{})},
			iam.StageActive, nil, ""},
		"revoked": {[]iamdomain.CredentialRow{under(password, "k0", at)}, iam.StageActive, nil, ""},
		"suspended": {[]iamdomain.CredentialRow{under(password, "k0", time.Time{})},
			iam.StageSuspended, nil, ""},
	} {
		r := newRig(t)
		person := r.directory.people[alice.String()]
		person.Stage = tc.stage
		r.directory.people[alice.String()] = person
		r.directory.creds = map[string][]iamdomain.CredentialRow{alice.String(): tc.creds}
		got := r.as(administrator(), http.MethodGet, "/iam/check", nil)
		finding := findingOf(got.body, string(iamapi.KindSignInKeyMissing))
		if (finding != nil) != (tc.says != nil) {
			t.Errorf("%s: reported %v, want named %v", name, finding, tc.says != nil)
			continue
		}
		detail, _ := finding["detail"].(string)
		rest := detail
		for _, words := range tc.says {
			_, after, found := strings.Cut(rest, words)
			if !found {
				t.Errorf("%s: the finding does not say %s in its place: %s", name, words, detail)
				break
			}
			rest = after
		}
		if tc.not != "" && strings.Contains(detail, tc.not) {
			t.Errorf("%s: the finding names %s, which ends nothing here: %s", name, tc.not, detail)
		}
		methods, _ := finding["methods"].([]any)
		if tc.says != nil && len(methods) != strings.Count(detail, factor)+strings.Count(detail, link) {
			t.Errorf("%s: the finding is about %v, and says %s", name, methods, detail)
		}
	}
}

func hasFinding(body map[string]any, kind string) bool {
	return findingOf(body, kind) != nil
}

// findingOf is the first finding of a kind, or nil.
func findingOf(body map[string]any, kind string) map[string]any {
	rows, _ := body["findings"].([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if held, _ := row["kind"].(string); held == kind {
			return row
		}
	}
	return nil
}

// --- the table ----------------------------------------------------------- //

// EVERY ROUTE THIS SURFACE MOUNTS NAMES A VERB THE AUTHORITY TABLE DECIDES.
//
// [authz.Router] refuses a policy the table has no rule for at MOUNT, which is
// what this asserts by mounting the whole surface — a route that shipped with
// a verb nobody wrote a rule for would be a hole that ships looking correct.
func TestEveryRouteMountsWithAVerbTheTableKnows(t *testing.T) {
	t.Parallel()
	service, err := iamapi.New(iamapi.Options{Fleet: fleettime.New(nil, nil),
		Directory: &fakeDirectory{},
		Authority: func(iam.Principal) iamapi.Writer {
			return &fakeWriter{}
		},
		Audit:        &recordingAudit{},
		Opener:       fakeOpener{},
		Keys:         &fakeKeys{},
		ExternalBase: "https://crewlet.example.com",
		TokenIDs:     func() []string { return nil },
		Seats:        fakeSeats{},
	})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if err := service.Routes(http.NewServeMux()); err != nil {
		t.Errorf("mounting the surface: %v", err)
	}
	// AND THE CONTROL: a verb the table has no rule for is refused.
	router := authz.NewRouter(http.NewServeMux(), func(*http.Request, authz.Policy) authz.Decision {
		return authz.Decision{Allowed: true}
	}, fleettime.New(nil, nil))
	if err := router.Handle("GET /iam/nothing",
		authz.Policy{Action: authz.Action("iam.nothing")},
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})); err == nil {

		t.Error("a verb with no rule mounted, so a route can ship ungated")
	}
}

// A LOGIN OUTSIDE ITS HOLDER'S KIND IS THE CALLER'S TO FIX, and says so.
//
// The domain refuses a person's `token:ops` and a kind it does not enrol with
// sentinels of their own, and this surface used to fall through to a 500 on
// both — telling an administrator who typed a login the engine was broken, and
// sending them looking for an outage instead of at the field. The detail is
// the domain's sentence without the sentinel a value's refusal opens with
// ([iamdomain.Sentence]): "invalid login: …" said what errors.Is finds, in
// front of what the administrator has to change. Mutation: answer err.Error()
// again and the login and value rows go red.
func TestARefusedLoginOrKindIsABadRequestAndNotAFault(t *testing.T) {
	t.Parallel()
	for refusal, want := range map[error]string{
		iamdomain.ErrInvalidLogin: "The domain's own sentence.",
		iamdomain.ErrNotEnrollable: "Only people and service accounts can be " +
			"added: the domain's own sentence.",
		iamdomain.ErrInvalid: "The domain's own sentence.",
	} {
		r := newRig(t)
		r.writer.err = fmt.Errorf("%w: the domain's own sentence", refusal)
		got := r.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
			"login": "token:ops", "email": "mallory@example.com", "name": "Mallory",
			"seat": "platform-lead", "grants": iam.Apps,
		})
		if got.status != http.StatusBadRequest {
			t.Errorf("%v answered %d, want 400 (body %v)", refusal, got.status,
				got.body)
		}
		if detail, _ := got.body["detail"].(string); detail != want {
			t.Errorf("%v: the detail is %q, want %q", refusal, detail, want)
		}
	}
}

// A WRITE THAT KEPT LOSING ITS RACE IS STALE, NOT A BAD REQUEST.
//
// The framework gives up on a write whose snapshot kept moving under it with
// statelog.ErrConflict, and the same request read again resolves it. This
// surface answered it `bad_params`, whose contract is a request that can never
// succeed however often it is sent — so a client following the code would drop
// a write it only had to retry. `/worklet` answers the same error `stale`.
//
// Mutation: map the conflict back to `bad_params` and this goes red.
func TestAWriteThatLostItsRaceIsStale(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.writer.err = fmt.Errorf("%w: the person moved under this write",
		statelog.ErrConflict)
	got := r.as(administrator(), http.MethodPost, "/iam/people", map[string]any{
		"login": "dana.sre", "email": "dana@example.com", "name": "Dana",
		"seat": "platform-lead", "grants": iam.Apps,
	})
	if got.status != http.StatusConflict || got.body["error"] != "stale" {
		t.Errorf("a lost race answered %d %v, want 409 stale", got.status,
			got.body)
	}
}

// A BODY OVER THE CAP IS ANSWERED 413, not abandoned: the handler returned without writing a status, and an empty 200 reads as a
// person created.
func TestAnOversizedWriteIsAnsweredRatherThanDropped(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPost, "/iam/people",
		strings.Repeat("x", iamapi.MaxBodyBytes))
	if got.status != http.StatusRequestEntityTooLarge {
		t.Errorf("an oversized write answered %d, want 413", got.status)
	}
}

// A MOVE IS AN IDENTITY CHANGE OF THE PERSON THE ROUTE NAMES.
//
// The record is filed under its person's bucket, which is where a node that
// cannot decode it files the deferral a read about that person finds — so the
// surface names the person the route names and just read, and sends the seat
// TRIMMED, as a create's: the domain looks a handle up as given, so an edit
// refused ` platform-lead ` an invitation accepted. A service account's unbind
// is the same record (TestAPersonIsNeverCreatedOrInvitedWithoutASeat).
//
// Mutation: send the seat untrimmed and the record names the spaces; compare
// the untrimmed value with the seat held and a seat they already hold is
// published again.
func TestAMoveIsAnIdentityChangeOfThePerson(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPatch, "/iam/people/"+alice.String(),
		map[string]any{"seat": " platform-lead "})
	if got.status != http.StatusOK {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	if len(r.writer.identity) != 1 || r.writer.identity[0].PersonID != alice.String() ||
		r.writer.identity[0].Seat == nil ||
		*r.writer.identity[0].Seat != "platform-lead" ||
		r.writer.identity[0].Login != nil {
		t.Errorf("identity changes %+v, want one moving %s's seat alone, trimmed",
			r.writer.identity, alice)
	}
	// AND A SEAT THEY ALREADY HOLD, however it is spaced, is no change.
	r = newRig(t)
	if got := r.as(administrator(), http.MethodPatch, "/iam/people/"+alice.String(),
		map[string]any{"seat": "founder "}); got.status != http.StatusOK ||
		len(r.writer.identity) != 0 {
		t.Errorf("a seat already held answered %d with %+v, want no record",
			got.status, r.writer.identity)
	}
}

// A LOGIN AND A SEAT MOVE IN ONE RECORD, AND IT GOES FIRST.
//
// The edit used to be a sequence of claims and releases, so a refusal partway
// left a seat moved and a login not, or a person with no login at all. The
// identity change is one record decided in its own snapshot against everybody
// else's, and it goes before the stage and the document, so a value somebody
// else holds refuses the edit with nothing landed; what the surface can judge
// itself it refuses before publishing anything at all.
func TestALoginAndASeatMoveInOneRecord(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPatch, "/iam/people/"+alice.String(),
		map[string]any{"seat": "platform-lead", "login": "alice.a.admin"})
	if got.status != http.StatusOK {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	if len(r.writer.identity) != 1 || r.writer.identity[0].Login == nil ||
		*r.writer.identity[0].Login != "alice.a.admin" ||
		r.writer.identity[0].Seat == nil ||
		*r.writer.identity[0].Seat != "platform-lead" {
		t.Errorf("identity changes %+v, want one moving the login and the seat",
			r.writer.identity)
	}
	if got.body["landed"] != nil {
		t.Errorf("an edit that landed whole names %v as landed — that list is "+
			"for an edit stopped partway", got.body["landed"])
	}
	// AND ONE WHOSE LAST RECORD IS THE DOCUMENT, which answers on the other
	// path: a seat move and a grants edit, both landed.
	r = newRig(t)
	got = r.as(administrator(), http.MethodPatch, "/iam/people/"+bob.String(),
		map[string]any{"seat": "sre", "grants": []string{"doclet"}})
	if got.status != http.StatusOK || got.body["landed"] != nil {
		t.Errorf("an edit whose every record landed answered %d %v, want 200 "+
			"naming nothing as landed", got.status, got.body)
	}
	if !slices.Equal(r.writer.calls, []string{"identity", "update"}) {
		t.Errorf("calls %v, want the identity change before the document",
			r.writer.calls)
	}

	// A LOGIN IS TRIMMED as a create's is, so the one they already hold,
	// however it is spaced, is no change — and a padded new one is sent
	// trimmed rather than refused for its grammar.
	r = newRig(t)
	if got := r.as(administrator(), http.MethodPatch, "/iam/people/"+alice.String(),
		map[string]any{"login": " alice.admin "}); got.status != http.StatusOK ||
		len(r.writer.identity) != 0 {
		t.Errorf("the login already held, spaced, answered %d with %+v, want "+
			"no record", got.status, r.writer.identity)
	}
	r = newRig(t)
	if got := r.as(administrator(), http.MethodPatch, "/iam/people/"+alice.String(),
		map[string]any{"login": " alice.a.admin "}); got.status != http.StatusOK ||
		len(r.writer.identity) != 1 || r.writer.identity[0].Login == nil ||
		*r.writer.identity[0].Login != "alice.a.admin" {
		t.Errorf("a padded new login answered %d with %+v, want one record "+
			"carrying it trimmed", got.status, r.writer.identity)
	}

	// AND WHAT THE SURFACE CAN JUDGE IS REFUSED BEFORE ANY RECORD, each
	// beside a seat move that would otherwise land: a login cleared — a
	// login of nothing but spaces too, told it is being cleared rather than
	// that its grammar is wrong — a stage this build cannot name, a
	// permission this build does not know being added.
	for name, tc := range map[string]struct {
		body   map[string]any
		status int
	}{
		"a cleared login": {map[string]any{"seat": "platform-lead",
			"login": ""}, http.StatusBadRequest},
		"a login of spaces": {map[string]any{"seat": "platform-lead",
			"login": "   "}, http.StatusBadRequest},
		"a stage nobody can name": {map[string]any{"seat": "platform-lead",
			"stage": "paused"}, http.StatusBadRequest},
		"a permission nobody knows, added": {map[string]any{
			"seat": "platform-lead", "grants": []string{"billing"}},
			http.StatusBadRequest},
	} {
		r := newRig(t)
		got := r.as(administrator(), http.MethodPatch,
			"/iam/people/"+alice.String(), tc.body)
		if got.status != tc.status {
			t.Errorf("%s answered %d, want %d (body %v)", name, got.status,
				tc.status, got.body)
		}
		if len(r.writer.calls) != 0 {
			t.Errorf("%s published %v before it was refused", name, r.writer.calls)
		}
		if detail, _ := got.body["detail"].(string); strings.Contains(name, "login") &&
			!strings.Contains(detail, "not cleared") {
			t.Errorf("%s answered %q, want it told a login is never cleared",
				name, detail)
		}
	}
}

// A NEW NAME REACHES THE RECORD, and an edit of the grants alone sends none: a
// nil name leaves the one the person has. Mutation: leave the name out of the
// edit.
func TestANewNameReachesTheRecord(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{"name": "Robert", "add_grants": ""} {
		r := newRig(t)
		sent := map[string]any{body: "Robert"}
		if want == "" {
			sent = map[string]any{body: []string{"doclet"}}
		}
		if got := r.as(administrator(), http.MethodPatch, "/iam/people/"+bob.String(), sent); got.status != http.StatusOK {
			t.Fatalf("a change of %s answered %d (%v)", body, got.status, got.body)
		}
		if name := r.writer.updated.Name; (name != nil) != (want != "") || name != nil && *name != want {
			t.Errorf("a change of %s sent the name %v, want %q", body, name, want)
		}
	}
}

// A CHANGE TO SOMEBODY'S GRANTS LEAVES THE ONES IT DOES NOT NAME AS THEY ARE
// WHEN IT LANDS.
//
// An editor works from a read, and another administrator may change the same
// person before the edit lands. Bob's row is read holding tracker; by the
// time the document is decided another administrator has stripped it in one
// case and given him knowledge in the other. Adding knowledge leaves the
// strip standing, and removing tracker leaves the new knowledge — where the
// whole set the editor's read implied would hand tracker back and take
// knowledge away, and nothing refuses either, since only an addition needs
// the caller to hold the grant. Mutation: apply the change to the row read
// before the decide rather than to the document it is handed, and both go red.
func TestAGrantChangeLeavesWhatItDoesNotNameAsItLands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		decided []iam.Grant
		body    map[string]any
		want    []iam.Grant
	}{
		"a grant stripped meanwhile stays stripped": {
			decided: nil,
			body:    map[string]any{"add_grants": []string{"doclet"}},
			want:    []iam.Grant{iam.GrantDoclet},
		},
		"a grant given meanwhile stays given": {
			decided: []iam.Grant{iam.GrantWorklet, iam.GrantDoclet},
			body:    map[string]any{"remove_grants": []string{"worklet"}},
			want:    []iam.Grant{iam.GrantDoclet},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.document = &iamdomain.Person{V: iamdomain.DocumentVersion,
				Kind: iam.KindPerson, Stage: iam.StageActive, Grants: tc.decided}
			got := r.as(administrator(), http.MethodPatch,
				"/iam/people/"+bob.String(), tc.body)
			if got.status != http.StatusOK {
				t.Fatalf("status %d (body %v)", got.status, got.body)
			}
			if !slices.Equal(r.writer.document.Grants, tc.want) {
				t.Errorf("the document holds %v, want %v", r.writer.document.Grants,
					tc.want)
			}
		})
	}

	// AND A BODY THAT CANNOT SAY WHICH IT MEANS IS REFUSED BEFORE ANY RECORD:
	// both shapes at once, a grant both added and removed, a name that is no
	// permission ADDED (one REMOVED is how a row is tidied of a newer peer's
	// name, which the unknown-name case below holds) — and an addition the
	// caller may not confer is refused there too: the caller here may edit
	// the row and holds every app, but not admin.
	for name, tc := range map[string]struct {
		body   map[string]any
		caller iam.Principal
		status int
	}{
		"the whole set and a change": {map[string]any{
			"grants": []string{"worklet"}, "add_grants": []string{"doclet"}},
			administrator(), http.StatusBadRequest},
		"a grant added and removed": {map[string]any{
			"add_grants": []string{"worklet"}, "remove_grants": []string{"worklet"}},
			administrator(), http.StatusBadRequest},
		"a name that is no permission, added": {map[string]any{
			"add_grants": []string{"trackr"}}, administrator(), http.StatusBadRequest},
	} {
		r := newRig(t)
		got := r.as(tc.caller, http.MethodPatch, "/iam/people/"+bob.String(),
			tc.body)
		if got.status != tc.status {
			t.Errorf("%s answered %d, want %d (body %v)", name, got.status,
				tc.status, got.body)
		}
		if len(r.writer.calls) != 0 {
			t.Errorf("%s published %v before it was refused", name, r.writer.calls)
		}
	}
	// AN ADDITION THE WRITER MAY NOT CONFER is refused before any record.
	// No caller this route admits lacks a permission the build knows —
	// admin carries them all — so the case hands the writer fewer grants
	// than its caller: what it pins is the ORDER, the record's own rule
	// asked before the first record publishes, which every refusal that
	// rule can give depends on. Mutation: drop the early ask and the edit
	// publishes before the record refuses it.
	r := newRig(t, func(o *iamapi.Options) {
		inner := o.Authority
		o.Authority = func(p iam.Principal) iamapi.Writer {
			p.Grants = []iam.Grant{iam.GrantWorklet}
			return inner(p)
		}
	})
	got := r.as(administrator(), http.MethodPatch, "/iam/people/"+bob.String(),
		map[string]any{"add_grants": []string{"doclet"}})
	if got.status != http.StatusForbidden {
		t.Errorf("an addition the writer may not confer answered %d, want 403 "+
			"(body %v)", got.status, got.body)
	}
	if len(r.writer.calls) != 0 {
		t.Errorf("a refused conferral published %v", r.writer.calls)
	}
}

// AN EDIT THAT CHANGED NO DOCUMENT ANSWERS ITS OUTCOME, beside the row.
//
// An edit with nothing left for the person's own document reads the row back,
// and that answer was the bare row: a bind, a suspension or a link answered no
// outcome, no op id and no position, so a client reading them — `crewlet iam`
// among them — reported "applied at" nothing. Mutation: answer the bare view
// again and all three are gone.
func TestAnEditThatChangedNoDocumentAnswersItsOutcome(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	got := r.as(administrator(), http.MethodPatch, "/iam/people/"+bob.String(),
		map[string]any{"seat": "sre", "stage": "suspended"})
	if got.status != http.StatusOK {
		t.Fatalf("status %d (body %v)", got.status, got.body)
	}
	if got.body["outcome"] != "applied" || got.body["op_id"] == nil ||
		got.body["position"] == nil {
		t.Errorf("the read-back carries outcome %v, op id %v, position %v — "+
			"want the write's own three", got.body["outcome"], got.body["op_id"],
			got.body["position"])
	}
	if got.body["id"] != bob.String() || got.body["login"] != "bob.sre" {
		t.Errorf("the read-back lost the row: %v", got.body)
	}
}

// A REFUSAL ONLY A RECORD COULD DECIDE NAMES WHAT LANDED BEFORE IT.
//
// A grant the caller's own row no longer lets them confer, met at the
// document's record, is a refusal nothing could meet before the first record —
// and a sequence cannot un-land the identity change ahead of it. Answered
// alone it reads as an edit that changed nothing while the login had moved.
// Mutation: drop `landed` from the partway answer and the move goes
// unreported.
func TestARefusalPartwayNamesWhatLanded(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.writer.refusals = map[string]error{"update": &iamdomain.Refusal{
		Grants: []iam.Grant{iam.GrantDoclet},
		Err:    errors.New("conferring doclet needs the same grant")}}
	got := r.as(administrator(), http.MethodPatch, "/iam/people/"+alice.String(),
		map[string]any{"login": "alice.ops", "grants": []string{"doclet"}})
	if got.status != http.StatusForbidden {
		t.Fatalf("status %d (body %v), want 403", got.status, got.body)
	}
	landed, _ := got.body["landed"].([]any)
	if len(landed) != 1 || landed[0] != "identity" {
		t.Errorf("the refusal says %v landed, want the identity change alone",
			got.body["landed"])
	}
	if got.body["hint"] == nil || got.body["id"] != alice.String() {
		t.Errorf("the refusal carries no hint or id: %v", got.body)
	}

	// AND A REFUSAL AT THE FIRST RECORD LANDED NOTHING, so it says nothing
	// landed rather than an empty list — a login somebody else holds,
	// named with who holds it.
	r = newRig(t)
	r.writer.refusals = map[string]error{"identity": &iamdomain.ErrTaken{
		Field: iamdomain.UniqueLogin, Value: "bob.sre", Person: bob.String()}}
	got = r.as(administrator(), http.MethodPatch, "/iam/people/"+alice.String(),
		map[string]any{"seat": "platform-lead", "login": "bob.sre"})
	if got.status != http.StatusConflict || got.body["landed"] != nil {
		t.Errorf("a refused first record answered %d %v, want 409 naming "+
			"nothing landed", got.status, got.body)
	}
	if !slices.Equal(r.writer.calls, []string{"identity"}) {
		t.Errorf("calls %v, want the refused identity change alone",
			r.writer.calls)
	}
}

// A CREATE WHOSE SEAT IS TAKEN CREATES NOBODY, AND SAYS SO.
//
// The seat is decided in the create's own record, so a refusal there is the
// whole create refused: the answer names who holds the seat and no person,
// because none was made. Mutation: answer the derived person's id beside the
// refusal and the 409 reads as a create that made somebody.
func TestACreateWhoseSeatIsTakenCreatesNobody(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.writer.refusals = map[string]error{"create": &iamdomain.ErrTaken{
		Field: iamdomain.UniqueSeat, Value: "platform-lead", Person: bob.String()}}
	got := r.as(administrator(), http.MethodPost, "/iam/people",
		map[string]any{"login": "dana.sre", "email": "dana@example.com",
			"seat": "platform-lead", "grants": iam.Apps})
	if got.status != http.StatusConflict {
		t.Fatalf("status %d (body %v), want the seat's 409", got.status, got.body)
	}
	if got.body["id"] != nil || got.body["landed"] != nil || got.body["url"] != nil {
		t.Errorf("the refused create answered %v, which names a person it "+
			"never made or a link to them", got.body)
	}
	if !slices.Equal(r.writer.calls, []string{"create"}) {
		t.Errorf("calls %v, want the one refused create", r.writer.calls)
	}
}

// A GESTURE'S OWN REASON SAYS WHAT WAS DONE AND BY WHOM, IN WORDS.
//
// Where its caller gave no reason, each write recorded the ROUTE it came
// through — "suspended through /iam/people", "every session was ended through
// /iam" — and that is what the identity trail's Detail and every session a
// suspension or a revocation ends were shown as. A stage change names its
// stage, since a suspension's reason is what every session it ends is listed
// as ended by. The CONTROL is a reason the caller gave, which is carried as
// given. Mutation: name the route again and every default case goes red; pass
// the edit's reason to the stage change and the stage cases do.
func TestAGesturesOwnReasonSaysWhatWasDoneAndByWhom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, target string
		body                 map[string]any
		call, want           string
	}{
		{"a create", http.MethodPost, "/iam/people", map[string]any{
			"login": "dana.sre", "email": "dana@example.com",
			"seat": "platform-lead", "grants": iam.Apps}, "create",
			"created by alice.admin"},
		{"an edit", http.MethodPatch, "/iam/people/" + bob.String(),
			map[string]any{"name": "Bob"}, "update", "changed by alice.admin"},
		{"a suspension", http.MethodPatch, "/iam/people/" + bob.String(),
			map[string]any{"stage": "suspended"}, "stage", "suspended by alice.admin"},
		{"a reactivation", http.MethodPatch, "/iam/people/" + bob.String(),
			map[string]any{"stage": "active"}, "stage", "reactivated by alice.admin"},
		{"a suspension with a reason (the control)", http.MethodPatch,
			"/iam/people/" + bob.String(), map[string]any{"stage": "suspended",
				"reason": "left the company"}, "stage", "left the company"},
		{"a removal", http.MethodDelete, "/iam/people/" + bob.String(), nil,
			"remove", "removed by alice.admin"},
		{"ending every session", http.MethodDelete,
			"/iam/people/" + bob.String() + "/sessions", nil,
			"revoke", "every session ended by alice.admin"},
		{"an invitation", http.MethodPost, "/iam/invitations",
			map[string]any{"email": "dana@example.com", "seat": "platform-lead",
				"grants": iam.Apps},
			"invite", "invited by alice.admin"},
		{"a cancellation", http.MethodDelete, "/iam/invitations/inv-1", nil,
			"cancel", "cancelled by alice.admin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			got := r.as(administrator(), tc.method, tc.target, tc.body)
			if got.status >= http.StatusBadRequest || r.writer.reasons[tc.call] != tc.want {
				t.Errorf("answered %d (%v) with the reason %q, want %q", got.status,
					got.body, r.writer.reasons[tc.call], tc.want)
			}
		})
	}
}

// A VALUE SOMEBODY ELSE HOLDS IS REFUSED IN WORDS AN ADMINISTRATOR CAN READ.
//
// The domain's error is written for a log (package name, raw holder id, an
// address's unreadable BLIND), so the answer is `invalid`, not `bad_params`
// (about a query parameter), naming the value and the holder by login, ids
// beside the sentence rather than in it. A value held by an open invitation
// names the invitation in its field and says to cancel it, without its id or
// the cancelling route, and says WHICH value: an invitation holds a seat as
// well as an address. Mutation: answer the domain's error as the detail and
// every case goes red; name the holder by id and the login cases do; word every
// invitation's value as an address and the seat's case does; put the
// invitation's id back in its sentence and both invitation cases do.
func TestAValueSomebodyHoldsIsRefusedInWordsAPersonReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		taken  *iamdomain.ErrTaken
		want   string
		absent string
	}{
		{"a seat", &iamdomain.ErrTaken{Field: iamdomain.UniqueSeat,
			Value: "platform-lead", Person: bob.String()},
			"The seat platform-lead is already taken by bob.sre", "invitation"},
		{"an address", &iamdomain.ErrTaken{Field: iamdomain.UniqueEmail,
			Value: "0123456789abcdef", Person: bob.String()},
			"That address is already taken by bob.sre", "invitation"},
		{"an address an invitation holds", &iamdomain.ErrTaken{
			Field: iamdomain.UniqueEmail, Value: "0123456789abcdef",
			Invitation: "inv-1"}, "That address belongs to an open invitation. " +
			"Cancel the invitation first, or wait for it to expire.", "seat"},
		{"a seat an invitation holds", &iamdomain.ErrTaken{
			Field: iamdomain.UniqueSeat, Value: "platform-lead",
			Invitation: "inv-1"}, "The seat platform-lead belongs to an open " +
			"invitation. Cancel the invitation first",
			"that address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.refusals = map[string]error{"create": tc.taken}
			got := r.as(administrator(), http.MethodPost, "/iam/people",
				map[string]any{"login": "dana.sre", "email": "dana@example.com",
					"seat": "platform-lead", "grants": iam.Apps})
			detail, _ := got.body["detail"].(string)
			if got.status != http.StatusConflict || got.body["error"] != "invalid" ||
				!strings.Contains(detail, tc.want) ||
				strings.Contains(detail, tc.absent) ||
				strings.Contains(detail, "iamdomain") ||
				strings.Contains(detail, tc.taken.Value) && tc.taken.Field == iamdomain.UniqueEmail ||
				strings.Contains(detail, bob.String()) ||
				tc.taken.Invitation != "" && strings.Contains(detail, tc.taken.Invitation) {
				t.Errorf("answered %d %v, want 409 `invalid` saying %q", got.status,
					got.body, tc.want)
			}
			if tc.taken.Invitation != "" && got.body["invitation"] != tc.taken.Invitation {
				t.Errorf("the refusal names invitation %v, want %s",
					got.body["invitation"], tc.taken.Invitation)
			}
		})
	}
}

// ANOTHER CREATE UNDER ONE KEY IS ANOTHER OPERATION, AND A RETRY IS ONE.
//
// Every create is on the directory's one subject, and the ledger answers an
// operation it holds before any decide runs — so a create published under the
// key itself, sent again with another body, was answered `applied` as the
// first with nothing of the second written. The create is published under a
// step of the key bound to the request: the same request is the same
// operation, another body another one — which reaches the person the first
// created, since the person is the key's, and is refused as a reused key.
//
// Mutation: publish the create under the key itself and the second body is
// the first's operation.
func TestAnotherCreateUnderOneKeyIsAnotherOperation(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	key := statelog.NewOpID(time.Now(), "")
	create := func(login string) (published, person string) {
		t.Helper()
		got := r.asWith(administrator(), http.MethodPost, "/iam/people",
			map[string]any{"login": login, "email": login + "@example.com",
				"seat": "platform-lead", "grants": iam.Apps},
			http.Header{opkey.Header: {key}})
		if got.status/100 != 2 {
			t.Fatalf("a create answered %d: %v", got.status, got.body)
		}
		return r.writer.created.OpID, r.writer.created.PersonID
	}
	first, person := create("dana.sre")
	again, samePerson := create("dana.sre")
	if again != first || samePerson != person {
		t.Errorf("the same create under one key was published as %q for %s "+
			"and then %q for %s: a retry would land twice", first, person,
			again, samePerson)
	}
	other, otherPerson := create("erin.sre")
	if other == first {
		t.Errorf("another create under the same key was the first one's "+
			"operation %q: the ledger answers it as landed and writes nothing "+
			"of it", first)
	}
	if otherPerson != person {
		t.Errorf("another create under the same key names %s, not the key's "+
			"person %s — the decide would create a second person rather than "+
			"refuse the reused key", otherPerson, person)
	}
}

// TWO EDITS ARE TWO OPERATIONS, AND A RETRY IS ONE.
//
// An op id is the identity of ONE operation, and the broker collapses a second
// publish carrying it inside its duplicate window into the first. It used to
// be derived from the person alone, so a second, DIFFERENT edit of somebody
// inside two minutes was acknowledged as the first and never happened. With no
// Idempotency-Key every request is its own operation; with one, the SAME
// request is one operation however often it is sent, which is what makes a
// retry after `unknown` land once — and another request under the key is
// another, rather than the first one's answered from the ledger with nothing
// of it written.
func TestTwoEditsAreTwoOperationsAndARetryIsOne(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	// patch answers the op id the edit was PUBLISHED under and the one its
	// answer handed back — the key a retry sends.
	patch := func(key string, grants []iam.Grant) (published, answered string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"grants": grants})
		req := httptest.NewRequest(http.MethodPatch, "/iam/people/"+bob.String(),
			strings.NewReader(string(body)))
		if key != "" {
			req.Header.Set(opkey.Header, key)
		}
		req = req.WithContext(iam.WithPrincipal(req.Context(), administrator()))
		rec := httptest.NewRecorder()
		r.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d (body %s)", rec.Code, rec.Body.String())
		}
		var answer struct {
			OpID string `json:"op_id"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		return r.writer.updated.OpID, answer.OpID
	}
	first, _ := patch("", []iam.Grant{iam.GrantWorklet})
	second, _ := patch("", []iam.Grant{iam.GrantDoclet})
	if first == second {
		t.Errorf("two different edits of one person were published under one "+
			"op id %q, so the broker acknowledges the second as the first", first)
	}
	// THE KEY IS SCOPED BY THE CALLER ([opkey.Key]), so what a keyed
	// request publishes under is a step of the scoped key its answer hands
	// back — the one a retry sends unchanged.
	key := statelog.NewOpID(time.Now(), "people-update")
	keyed, scoped := patch(key, []iam.Grant{iam.GrantWorklet})
	if scoped == "" || !strings.HasPrefix(keyed, scoped+".") {
		t.Errorf("a request carrying the Idempotency-Key %q answered %q and "+
			"was published as %q, which is not a step of it", key, scoped, keyed)
	}
	if again, _ := patch(key, []iam.Grant{iam.GrantWorklet}); again != keyed {
		t.Errorf("the same request under the same key was published as %q "+
			"and then %q: a retry would land twice", keyed, again)
	}
	if retried, _ := patch(scoped, []iam.Grant{iam.GrantWorklet}); retried != keyed {
		t.Errorf("the same request under the key its answer handed back was "+
			"published as %q, not %q: the retry an unknown asks for would land "+
			"twice", retried, keyed)
	}
	if other, _ := patch(key, []iam.Grant{iam.GrantDoclet}); other == keyed {
		t.Errorf("another edit under the same key was the first one's "+
			"operation %q: the ledger answers it as landed and writes "+
			"nothing of it", keyed)
	}
}

// THE TRAIL SERVES THE CREDENTIAL BESIDE THE ACTOR.
//
// A token acts as its owner, so an entry's actor is the owner whether they made
// the gesture or their token did — and `operator_id` is the one field that says
// which. An entry that names none (a gate, the node's own writer, a row older
// than the field) carries none, rather than an empty string a client would
// have to learn to ignore. Mutation: drop the field from the view and the
// token's entry reads as the owner's own.
func TestTheTrailServesTheCredentialBesideTheActor(t *testing.T) {
	t.Parallel()
	const via = "pat:0192f00d-0000-7000-8000-00000000000a"
	r := newRig(t)
	r.directory.history = []iamdomain.HistoryRow{
		{ID: "e2", Class: iamdomain.ClassChange, Op: iamdomain.OpStatus,
			PersonID: bob.String(), Actor: "alice.admin",
			ActorKind: iam.KindPerson, OperatorID: via, Version: 2},
		{ID: "e1", Class: iamdomain.ClassChange, Op: iamdomain.OpRemove,
			PersonID: bob.String(), Actor: "alice.admin",
			ActorKind: iam.KindPerson, Version: 1},
	}
	got := r.as(administrator(), http.MethodGet, "/iam/audit", nil)
	if got.status != http.StatusOK {
		t.Fatalf("the trail answered %d to an admin (body %v)", got.status,
			got.body)
	}
	events, _ := got.body["events"].([]any)
	if len(events) != 2 {
		t.Fatalf("the trail served %d entries, want 2: %v", len(events), got.body)
	}
	through, _ := events[0].(map[string]any)
	if through["actor"] != "alice.admin" || through["operator_id"] != via {
		t.Errorf("the token's entry is served as %v through %v, want "+
			"alice.admin through %s", through["actor"], through["operator_id"], via)
	}
	own, _ := events[1].(map[string]any)
	if _, present := own["operator_id"]; present {
		t.Errorf("an entry naming no credential serves operator_id %v",
			own["operator_id"])
	}
}

// THE TRAIL TAKES A POSITION A LOG CAN HAVE, 2^63-1 at most: the largest
// reaches the directory, and one past it is refused with nothing read, as a
// time is. Mutation: parse the two at 64 bits, and it is read.
func TestTheTrailRefusesAPositionPastTheLargestALogHas(t *testing.T) {
	t.Parallel()
	for name, read := range map[string]func(iamdomain.HistoryQuery) uint64{
		"since":  func(q iamdomain.HistoryQuery) uint64 { return q.Since },
		"before": func(q iamdomain.HistoryQuery) uint64 { return q.Before },
	} {
		r := newRig(t)
		got := r.as(administrator(), http.MethodGet, "/iam/audit?"+name+"=9223372036854775807", nil)
		if at := read(r.directory.trail); got.status != http.StatusOK || at != math.MaxInt64 {
			t.Errorf("the largest %s answered %d and was read as %d", name, got.status, at)
		}
		r = newRig(t)
		got = r.as(administrator(), http.MethodGet, "/iam/audit?"+name+"=9223372036854775808", nil)
		if at := read(r.directory.trail); got.status != http.StatusBadRequest ||
			got.body["error"] != "bad_params" || at != 0 {
			t.Errorf("a %s past the largest answered %d %v and was read as %d", name, got.status, got.body, at)
		}
	}
}

// A BODY THAT DOES NOT DECODE IS TOLD IN WORDS ([plainjson.Unreadable]): which
// field held what where something else belongs, never encoding/json's own
// sentence, which names Go's struct and the field's Go type ("json: cannot
// unmarshal string into Go struct field createBody.grants of type
// []iam.Grant"). Mutation: answer err.Error() again and both rows go red.
func TestABodyThatDoesNotDecodeIsToldInWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ body, says string }{
		{`{"email":"dana@example.com","seat":"founder","grants":"admin"}`,
			`In the body, "grants" holds text where a list belongs.`},
		{`[1]`, "The body is a list where an object belongs."},
	} {
		r := newRig(t)
		got := r.as(administrator(), http.MethodPost, "/iam/people",
			json.RawMessage(tc.body))
		if got.status != http.StatusBadRequest || got.body["error"] != "invalid_body" ||
			got.body["detail"] != tc.says {
			t.Errorf("%s answered %d %v, want 400 invalid_body saying %q", tc.body,
				got.status, got.body, tc.says)
		}
	}
}

// THE IDENTITY TRAIL IS THE AUDIT LOG'S, refused while it is withheld with the
// feature and the plan page carrying it as `want`, nothing read, and read once
// it is given back; a node that has not read the record is unavailable, never
// an answer.
//
// Mutation: drop the trail's withheld check, and the administrator reads it.
func TestTheIdentityTrailIsRefusedWhileTheAuditLogIsWithheld(t *testing.T) {
	t.Parallel()
	held := coord.Withholding{Features: []coord.Feature{coord.FeatureAuditLog},
		PlanPage: "https://console.example.com/plan"}
	r := newRig(t, func(o *iamapi.Options) { o.Withheld = held.Refuse })
	r.directory.history = []iamdomain.HistoryRow{{ID: "e1", Class: iamdomain.ClassChange,
		Op: iamdomain.OpRemove, PersonID: bob.String(), Actor: "alice.admin",
		ActorKind: iam.KindPerson, Version: 1}}
	got := r.as(administrator(), http.MethodGet, "/iam/audit", nil)
	if got.status != http.StatusConflict || got.body["error"] != "feature_withheld" ||
		got.body["feature"] != "audit_log" ||
		got.body["plan_page"] != "https://console.example.com/plan?want=audit_log" {
		t.Errorf("the trail while the audit log is withheld = %d %v, want 409 feature_withheld "+
			"with its plan link", got.status, got.body)
	}
	if _, read := got.body["events"]; read {
		t.Error("the refused trail served its entries")
	}
	given := newRig(t, func(o *iamapi.Options) { o.Withheld = coord.Withholding{}.Refuse })
	given.directory.history = r.directory.history
	if got := given.as(administrator(), http.MethodGet, "/iam/audit", nil); got.status != http.StatusOK {
		t.Errorf("the trail with the audit log given back = %d %v, want 200", got.status, got.body)
	}
	unread := newRig(t, func(o *iamapi.Options) {
		o.Withheld = func(coord.Feature) error { return coord.ErrUnavailable }
	})
	if got := unread.as(administrator(), http.MethodGet, "/iam/audit", nil); got.status != http.StatusServiceUnavailable {
		t.Errorf("the trail before the record is read = %d %v, want 503", got.status, got.body)
	}
}

// AN INVITATION IS STAMPED ON THE CAPPED CLOCK: a surface on a node two hours
// ahead, measured exactly but to within a nanosecond more than
// [fleettime.WindowClockErr], stamps the expiry on its raw clock; at the cap, at the
// fleet's latest.
//
// Mutation: build the surface on the clock as handed, and this is red.
func TestAnInvitationIsStampedOnTheRawClockPastTheMeasuresCap(t *testing.T) {
	t.Parallel()
	const ahead = 2 * time.Hour
	for _, tc := range []struct {
		within, from time.Duration
	}{{fleettime.WindowClockErr, fleettime.WindowClockErr}, {fleettime.WindowClockErr + time.Nanosecond, ahead}} {
		fleet := fleettime.New(func() time.Time { return at.Add(ahead) },
			func() (time.Duration, time.Duration, bool) { return ahead, tc.within, true })
		r := newRig(t, func(o *iamapi.Options) { o.Fleet = fleet })
		// The step-up this needs, proved on this node's own capped clock.
		admin := administrator()
		admin.ReauthAt = fleet.WithinAtMost(fleettime.WindowClockErr).Proved().Lapse(time.Hour)
		got := r.as(admin, http.MethodPost, "/iam/invitations",
			map[string]any{"email": "sarah@example.com", "seat": "platform-lead",
				"grants": iam.Apps})
		if got.status != http.StatusCreated {
			t.Fatalf("on a measure within %s: status %d (body %v)", tc.within, got.status, got.body)
		}
		want := fleettime.StoredDeadline(at.Add(tc.from + credential.EnrolmentLinkLifetime))
		if !r.writer.invited.ExpiresAt.Equal(want) {
			t.Errorf("on a measure within %s the invitation expires %s, want %s", tc.within,
				r.writer.invited.ExpiresAt.Shown(), want.Shown())
		}
	}
}
