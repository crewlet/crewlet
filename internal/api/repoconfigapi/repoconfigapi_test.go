package repoconfigapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/repoconfigapi"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// company is the chart the cases run in: one agent seat, `cto`.
func company() *org.Organization {
	o := &org.Organization{Name: "Nimbus", Roles: []*org.Role{{Name: "CTO"}}}
	o.Normalize()
	return o
}

// ctoSeat is the agent seat's id.
func ctoSeat(t *testing.T) uuid.UUID {
	t.Helper()
	id, ok := company().AgentIDFor(company().Role("cto"))
	if !ok {
		t.Fatal("the chart has no agent seat cto")
	}
	return id
}

// admin is a person holding admin, proved within the step-up window.
func admin() iam.Principal {
	return iam.Principal{ID: uuid.New(), Login: "jane.founder", Kind: iam.KindPerson, Stage: iam.StageActive,
		Grants: []iam.Grant{iam.GrantAdmin}, ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour)}
}

// digestOf is a 64-hex digest built from c.
func digestOf(c byte) string { return strings.Repeat(string(c), 64) }

// trust is a trust of seat in repoKey's config at digest.
func trust(seat uuid.UUID, repoKey, digest string) coord.RepoConfigTrust {
	return coord.RepoConfigTrust{Seat: seat, RepoKey: repoKey, Harness: repoconfig.AntigravityCLI,
		Digest: digest, Repo: strings.TrimPrefix(repoKey, repoconfig.RemotePrefix), Commit: strings.Repeat("c", 40),
		Branch: "main", Reason: "reviewed the hooks", By: "cto",
		Roots: []coord.RepoConfigRoot{{Path: repoconfig.Roots(repoconfig.AntigravityCLI)[0], Files: 2, Bytes: 40}},
		At:    time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
}

// filed is a memory fleet holding ts, each as created.
func filed(t *testing.T, ts ...coord.RepoConfigTrust) *coordmemory.Fleet {
	t.Helper()
	f := coordmemory.NewFleet()
	for _, tr := range ts {
		if _, ok, err := f.PutRepoConfigTrust(t.Context(), tr, 0); err != nil || !ok {
			t.Fatalf("filing %s: %v %v", tr.RepoKey, ok, err)
		}
	}
	return f
}

// audits keeps every revoke published.
type audits struct {
	mu   sync.Mutex
	rows []types.RepoConfigTrustActed
}

func (a *audits) Publish(_ context.Context, _ string, ev *events.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if row, ok := ev.Data.(*types.RepoConfigTrustActed); ok {
		a.rows = append(a.rows, *row)
	}
	return nil
}

func (a *audits) only(t *testing.T) types.RepoConfigTrustActed {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.rows) != 1 {
		t.Fatalf("one revoke left %d audit records, want one", len(a.rows))
	}
	return a.rows[0]
}

// surface serves the routes over store, auditing into audit.
func surface(t *testing.T, store repoconfigapi.Store, audit *audits) http.Handler {
	t.Helper()
	svc, err := repoconfigapi.New(repoconfigapi.Options{Store: store, Org: company, Audit: audit,
		Clock: fleettime.New(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := svc.Routes(mux); err != nil {
		t.Fatal(err)
	}
	return mux
}

// call makes one request as as, answering its status, body and ETag.
func call(t *testing.T, h http.Handler, as iam.Principal, method, path string,
	header map[string]string) (int, map[string]any, string) {

	t.Helper()
	req := httptest.NewRequestWithContext(iam.WithPrincipal(t.Context(), as), method, path, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s %s answered %d with %q", method, path, w.Code, w.Body.String())
	}
	return w.Code, body, w.Header().Get("ETag")
}

// path is the address of the trust ref names.
func path(ref coord.RepoConfigTrustRef) string {
	return "/setup/access/repo-config-trusts/" + repoconfigapi.TrustID(ref)
}

// A PERSON'S REVOKE REMOVES THE TRUST THEY READ, AT THE VERSION THEY READ, AND
// IS AUDITED AS THEIRS. The trust is read at its address, its version its ETag;
// the revoke under that version removes it from the store every launch reads,
// answers it as it was, and leaves one `repo_config_trust_acted` naming the
// person, the seat and the repository. Mutation: delete at version 0, or audit
// the seat as the actor, and this is red.
func TestARevokeRemovesTheTrustReadAtItsVersionAndIsAudited(t *testing.T) {
	t.Parallel()
	seat := ctoSeat(t)
	held := trust(seat, "git:github.com/acme/web", digestOf('a'))
	store := filed(t, held)
	audit := &audits{}
	h := surface(t, store, audit)

	status, got, etag := call(t, h, admin(), http.MethodGet, path(held.Ref()), nil)
	if status != http.StatusOK || got["handle"] != "cto" || got["repo_key"] != held.RepoKey ||
		got["id"] != repoconfigapi.TrustID(held.Ref()) || etag == "" ||
		etag != strconv.Quote(strconv.FormatFloat(got["version"].(float64), 'f', -1, 64)) {
		t.Fatalf("the trust read %d %v under ETag %q", status, got, etag)
	}
	status, answer, _ := call(t, h, admin(), http.MethodDelete, path(held.Ref()), map[string]string{"If-Match": etag})
	if status != http.StatusOK {
		t.Fatalf("the revoke answered %d %v", status, answer)
	}
	if revoked, _ := answer["revoked"].(map[string]any); revoked["digest"] != held.Digest || revoked["handle"] != "cto" {
		t.Errorf("the revoke answered %v, want the trust as it was", answer)
	}
	if left, err := store.RepoConfigTrustsOf(t.Context(), seat); err != nil || len(left) != 0 {
		t.Errorf("the seat still holds %v (%v) after the revoke", left, err)
	}
	rec := audit.only(t)
	if rec.Action != types.RepoConfigRevoke || rec.Outcome != types.AuditApplied || rec.Failed ||
		rec.OperatorID != "jane.founder" || rec.ActorKind != string(iam.ActorOperator) ||
		rec.Agent != seat.String() || rec.AgentHandle != "cto" || rec.RepoKey != held.RepoKey ||
		rec.Repo != "github.com/acme/web" || rec.Harness != string(repoconfig.AntigravityCLI) ||
		rec.Digest != held.Digest || rec.Commit != held.Commit {
		t.Errorf("the revoke was audited as %+v", rec)
	}
}

// A REVOKE NAMES THE VERSION IT READ, AND REMOVES NOTHING THAT MOVED. Without
// If-Match it is `428 bad_if_match`, and `400` where that is no version; under
// a version the trust no longer holds it is `412 version_moved` carrying the
// trust as it stands; at an address no trust holds it is `404`. None removes
// anything, and each is audited as refused. Mutation: delete whatever version
// is there, or drop the version check, and this is red.
func TestARevokeRemovesNothingButTheVersionItRead(t *testing.T) {
	t.Parallel()
	seat := ctoSeat(t)
	held := trust(seat, "git:github.com/acme/web", digestOf('a'))
	other := trust(seat, "git:github.com/acme/api", digestOf('a'))
	for _, tc := range []struct {
		name   string
		path   string
		header map[string]string
		status int
		code   string
	}{
		{"no If-Match", path(held.Ref()), nil, http.StatusPreconditionRequired, "bad_if_match"},
		{"If-Match: *", path(held.Ref()), map[string]string{"If-Match": "*"}, http.StatusBadRequest,
			"bad_if_match"},
		{"a version it no longer holds", path(held.Ref()), map[string]string{"If-Match": `"99"`},
			http.StatusPreconditionFailed, "version_moved"},
		{"an address nothing holds", path(other.Ref()), map[string]string{"If-Match": `"1"`},
			http.StatusNotFound, "not_found"},
		{"an address no trust could have", "/setup/access/repo-config-trusts/web",
			map[string]string{"If-Match": `"1"`}, http.StatusNotFound, "not_found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := filed(t, held)
			audit := &audits{}
			status, body, _ := call(t, surface(t, store, audit), admin(), http.MethodDelete, tc.path, tc.header)
			if status != tc.status || body["error"] != tc.code {
				t.Fatalf("answered %d %v, want %d %s", status, body, tc.status, tc.code)
			}
			if tc.code == "version_moved" {
				if now, _ := body["trust"].(map[string]any); now["digest"] != held.Digest || now["version"] == nil {
					t.Errorf("a moved trust's refusal carries %v, want the trust as it stands", body["trust"])
				}
			}
			if left, err := store.RepoConfigTrustsOf(t.Context(), seat); err != nil || len(left) != 1 {
				t.Errorf("a refused revoke left %v (%v)", left, err)
			}
			if rec := audit.only(t); rec.Outcome != types.AuditRefused || rec.Refusal != tc.code {
				t.Errorf("the refused revoke was audited as %+v", rec)
			}
		})
	}
}

// A REVOKE THAT LOSES AT THE STORE SAYS WHAT THE TRUST IS NOW. A trust written
// between the revoke's read and its delete keeps the write: the delete is the
// store's compare-and-set, refused, and the person is answered `412` with the
// trust as it stands, or `404` where it went. Mutation: answer the lost delete
// as revoked, and this is red.
func TestARevokeThatLosesItsRaceSaysWhatTheTrustIsNow(t *testing.T) {
	t.Parallel()
	seat := ctoSeat(t)
	held := trust(seat, "git:github.com/acme/web", digestOf('a'))
	for _, tc := range []struct {
		name    string
		replace bool
		status  int
	}{
		{"trusted again meanwhile", true, http.StatusPreconditionFailed},
		{"withdrawn meanwhile", false, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fleet := filed(t, held)
			store := &racing{Fleet: fleet, before: func() {
				now, _ := fleet.RepoConfigTrustsOf(context.Background(), seat)
				if _, err := fleet.DeleteRepoConfigTrust(context.Background(), held.Ref(), now[0].Version); err != nil {
					t.Error(err)
				}
				if tc.replace {
					if _, _, err := fleet.PutRepoConfigTrust(context.Background(), held, 0); err != nil {
						t.Error(err)
					}
				}
			}}
			now, _ := fleet.RepoConfigTrustsOf(t.Context(), seat)
			status, body, _ := call(t, surface(t, store, &audits{}), admin(), http.MethodDelete, path(held.Ref()),
				map[string]string{"If-Match": strconv.Quote(strconv.FormatUint(now[0].Version, 10))})
			if status != tc.status {
				t.Fatalf("a revoke that lost its race answered %d %v, want %d", status, body, tc.status)
			}
			if left, _ := fleet.RepoConfigTrustsOf(t.Context(), seat); tc.replace && len(left) != 1 {
				t.Errorf("the trust written meanwhile is gone: %v", left)
			}
		})
	}
}

// racing is a store whose delete runs before first, as a write landing
// between a revoke's read and its delete does.
type racing struct {
	*coordmemory.Fleet
	before func()
}

func (r *racing) DeleteRepoConfigTrust(ctx context.Context, ref coord.RepoConfigTrustRef, version uint64) (bool, error) {
	r.before()
	return r.Fleet.DeleteRepoConfigTrust(ctx, ref, version)
}

// A REVOKE IS A PERSON'S, AND ONE REFUSED BEFORE IT RAN IS AUDITED TOO.
// Without `setup.access.write` the guard refuses it and it removes nothing;
// the refusal is a call somebody made, so it is recorded with the seat its
// address names. A seat's own principal is refused alike: a seat withdraws its
// trust through its tool. Mutation: mount the revoke without the refusal's
// audit, or on `setup.read`, and this is red.
func TestARevokeTheGuardRefusesIsAuditedAndRemovesNothing(t *testing.T) {
	t.Parallel()
	seat := ctoSeat(t)
	held := trust(seat, "git:github.com/acme/web", digestOf('a'))
	for name, as := range map[string]iam.Principal{
		"a member": {ID: uuid.New(), Login: "sam.member", Kind: iam.KindPerson, Stage: iam.StageActive},
		"a seat": {ID: uuid.New(), Login: "cto", Kind: iam.KindSeat, Seat: "cto", Stage: iam.StageActive,
			Grants: []iam.Grant{iam.GrantAdmin}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := filed(t, held)
			audit := &audits{}
			status, body, _ := call(t, surface(t, store, audit), as, http.MethodDelete, path(held.Ref()),
				map[string]string{"If-Match": `"1"`})
			if status != http.StatusForbidden && status != http.StatusUnauthorized {
				t.Fatalf("answered %d %v, want a refusal", status, body)
			}
			if left, _ := store.RepoConfigTrustsOf(t.Context(), seat); len(left) != 1 {
				t.Errorf("a refused revoke removed the trust")
			}
			if rec := audit.only(t); rec.Outcome != types.AuditRefused || rec.Agent != seat.String() ||
				rec.AgentHandle != "cto" || rec.OperatorID != as.Login {
				t.Errorf("the refused revoke was audited as %+v", rec)
			}
		})
	}
}

// THE LISTING IS ONE SEAT'S OR EVERY SEAT'S, AND NEVER EMPTY FOR A STORE THAT
// DID NOT ANSWER. `?seat=` names a seat by its id and lists its trusts alone;
// no `?seat=` lists every seat's; a seat that is no id is `400 invalid_query`;
// a store that did not answer, or a node holding none, is `503`, since an
// empty list is a company whose seats trust nothing. Mutation: answer a failed
// read as an empty list, or ignore `?seat=`, and this is red.
func TestTheListingIsOneSeatsOrEverySeatsAndNeverEmptyForAnUnansweredStore(t *testing.T) {
	t.Parallel()
	seat, retired := ctoSeat(t), uuid.New()
	store := filed(t, trust(seat, "git:github.com/acme/web", digestOf('a')),
		trust(retired, "git:github.com/acme/web", digestOf('b')))
	h := surface(t, store, &audits{})
	count := func(body map[string]any) int { l, _ := body["trusts"].([]any); return len(l) }

	if status, body, _ := call(t, h, admin(), http.MethodGet, "/setup/access/repo-config-trusts", nil); status != http.StatusOK || count(body) != 2 {
		t.Errorf("every seat's listing answered %d %v", status, body)
	}
	status, body, _ := call(t, h, admin(), http.MethodGet, "/setup/access/repo-config-trusts?seat="+seat.String(), nil)
	if status != http.StatusOK || count(body) != 1 {
		t.Fatalf("one seat's listing answered %d %v", status, body)
	}
	if got := body["trusts"].([]any)[0].(map[string]any); got["handle"] != "cto" || got["seat"] != seat.String() {
		t.Errorf("the seat's trust is listed as %v", got)
	}
	status, body, _ = call(t, h, admin(), http.MethodGet, "/setup/access/repo-config-trusts?seat="+retired.String(), nil)
	if status != http.StatusOK || count(body) != 1 || body["trusts"].([]any)[0].(map[string]any)["handle"] != "" {
		t.Errorf("a seat the chart no longer names is listed as %d %v, want its trust with no handle", status, body)
	}
	if status, body, _ := call(t, h, admin(), http.MethodGet, "/setup/access/repo-config-trusts?seat=cto", nil); status != http.StatusBadRequest || body["error"] != "invalid_query" {
		t.Errorf("a seat named by handle answered %d %v, want 400 invalid_query", status, body)
	}
	for name, store := range map[string]repoconfigapi.Store{"an unanswered store": unanswered{}, "no store": nil} {
		h := surface(t, store, &audits{})
		for _, p := range []string{"/setup/access/repo-config-trusts", "/setup/access/repo-config-trusts?seat=" + seat.String(),
			path(trust(seat, "git:github.com/acme/web", digestOf('a')).Ref())} {
			if status, body, _ := call(t, h, admin(), http.MethodGet, p, nil); status != http.StatusServiceUnavailable {
				t.Errorf("%s: %s answered %d %v, want 503", name, p, status, body)
			}
		}
	}
}

// A REVOKE WHOSE DELETE WENT UNANSWERED IS UNKNOWN, NOT FAILED: it may have
// landed, so the person is told to read the trust again, and the audit says
// the outcome is not known. Mutation: audit it as failed, and this is red.
func TestARevokeWhoseDeleteWentUnansweredIsUnknown(t *testing.T) {
	t.Parallel()
	seat := ctoSeat(t)
	held := trust(seat, "git:github.com/acme/web", digestOf('a'))
	fleet := filed(t, held)
	now, _ := fleet.RepoConfigTrustsOf(t.Context(), seat)
	audit := &audits{}
	status, body, _ := call(t, surface(t, lostDelete{fleet}, audit), admin(), http.MethodDelete, path(held.Ref()),
		map[string]string{"If-Match": strconv.Quote(strconv.FormatUint(now[0].Version, 10))})
	if status != http.StatusServiceUnavailable {
		t.Fatalf("an unanswered delete answered %d %v", status, body)
	}
	if rec := audit.only(t); rec.Outcome != types.AuditUnknown {
		t.Errorf("an unanswered delete was audited as %+v, want unknown", rec)
	}
}

// unanswered is a store that answers nothing.
type unanswered struct{}

var errUnanswered = errors.New("the coordination store did not answer")

func (unanswered) RepoConfigTrustsOf(context.Context, uuid.UUID) ([]coord.RepoConfigTrust, error) {
	return nil, errUnanswered
}

func (unanswered) ListRepoConfigTrusts(context.Context) ([]coord.RepoConfigTrust, error) {
	return nil, errUnanswered
}

func (unanswered) DeleteRepoConfigTrust(context.Context, coord.RepoConfigTrustRef, uint64) (bool, error) {
	return false, errUnanswered
}

// lostDelete is a store whose delete is lost on its way back.
type lostDelete struct{ *coordmemory.Fleet }

func (lostDelete) DeleteRepoConfigTrust(context.Context, coord.RepoConfigTrustRef, uint64) (bool, error) {
	return false, errUnanswered
}

// EACH TRUST HAS AN ADDRESS OF ITS OWN: two trusts differing in any of their
// repository key, harness or digest have two, so a revoke never removes a
// neighbour, and the address is one path segment naming its seat. Mutation:
// leave the harness out of the address, or join the parts without their
// lengths, and this is red.
func TestEachTrustHasAnAddressOfItsOwn(t *testing.T) {
	t.Parallel()
	seat := uuid.New()
	base := coord.RepoConfigTrustRef{Seat: seat, RepoKey: "git:github.com/acme/web",
		Harness: repoconfig.AntigravityCLI, Digest: digestOf('a')}
	seen := map[string]string{}
	for name, ref := range map[string]coord.RepoConfigTrustRef{
		"the trust":          base,
		"another repo":       {Seat: seat, RepoKey: "git:github.com/acme/api", Harness: base.Harness, Digest: base.Digest},
		"another harness":    {Seat: seat, RepoKey: base.RepoKey, Harness: repoconfig.ClaudeCode, Digest: base.Digest},
		"another digest":     {Seat: seat, RepoKey: base.RepoKey, Harness: base.Harness, Digest: digestOf('b')},
		"another seat":       {Seat: uuid.New(), RepoKey: base.RepoKey, Harness: base.Harness, Digest: base.Digest},
		"a shifted boundary": {Seat: seat, RepoKey: base.RepoKey + "a", Harness: "ntigravity-cli", Digest: base.Digest},
	} {
		id := repoconfigapi.TrustID(ref)
		if prior, taken := seen[id]; taken {
			t.Errorf("%s and %s share the address %s", name, prior, id)
		}
		seen[id] = name
		if !strings.HasPrefix(id, ref.Seat.String()+".") || strings.ContainsAny(id, "/?#%") {
			t.Errorf("%s's address %q is not one segment naming its seat", name, id)
		}
	}
}
