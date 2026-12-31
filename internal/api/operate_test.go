package api_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/authevents"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// operateCredential is the grant every operate fixture serves: long enough to
// pass the Tier A token floor, as a derived credential is.
const operateCredential = "an-operate-credential-of-forty-characters"

// digestOf is the SHA-256 Tier A holds for a credential.
func digestOf(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])
}

// operateBootstrap is the fixture's Tier A with the operate grant set, beside
// the admin token every other fixture presents.
func operateBootstrap(t *testing.T) *config.Bootstrap {
	t.Helper()
	b := config.DefaultBootstrap()
	authorize(&b, config.APIToken{ID: "fixture", Token: fixtureToken})
	b.Operate = config.Operate{CredentialSHA256: digestOf(operateCredential),
		AllowedSources: []string{"192.0.2.0/24"}, BackupDir: t.TempDir()}
	return &b
}

// fakeOperateNode records the operate writes a node is asked for.
type fakeOperateNode struct {
	mu      sync.Mutex
	drains  []iam.Actor
	stops   []sandbox.RunStop
	stopped engine.RunsStopped
}

func newFakeOperateNode() *fakeOperateNode {
	return &fakeOperateNode{stopped: engine.RunsStopped{Seats: []string{"ceo"}, Failed: []string{}}}
}

func (f *fakeOperateNode) DrainAtOnce(_ context.Context, by iam.Actor) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drains = append(f.drains, by)
}

func (f *fakeOperateNode) StopHeldRuns(_ context.Context, stop sandbox.RunStop) engine.RunsStopped {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops = append(f.stops, stop)
	return f.stopped
}

// touched reports whether anything reached the node.
func (f *fakeOperateNode) touched() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.drains) > 0 || len(f.stops) > 0
}

// fakeOperatePeople is a directory page and count a case states, or the
// errors they answer.
type fakeOperatePeople struct {
	page     iamdomain.PeoplePage
	err      error
	asked    []iamdomain.PeopleQuery
	count    int
	countErr error
}

func (f *fakeOperatePeople) People(_ context.Context, q iamdomain.PeopleQuery) (iamdomain.PeoplePage, error) {
	f.asked = append(f.asked, q)
	return f.page, f.err
}

func (f *fakeOperatePeople) PeopleCount(context.Context) (int, error) { return f.count, f.countErr }

// fakeOperateDocument is an active revision a case states.
type fakeOperateDocument struct{}

func (fakeOperateDocument) DocumentOf(context.Context) (*config.Company, store.Revision, error) {
	return &config.Company{Name: "Acme"}, store.Revision{ID: "rev-1", CreatedAt: clock}, nil
}

// operateAudit records the runtime audit records and the failed attempts an
// App reports.
type operateAudit struct {
	mu       sync.Mutex
	records  []events.Payload
	failures []authevents.Failure
}

func (a *operateAudit) Publish(_ context.Context, _ string, ev *events.Event) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.records = append(a.records, ev.Data)
	return nil
}

func (a *operateAudit) Failed(_ context.Context, f authevents.Failure) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failures = append(a.failures, f)
}

// acted is every operate record the App published.
func (a *operateAudit) acted() []types.OperatorActed {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []types.OperatorActed
	for _, r := range a.records {
		if acted, ok := r.(*types.OperatorActed); ok && acted.Transport == types.TransportOperate {
			out = append(out, *acted)
		}
	}
	return out
}

// operateWorld is an App serving the operate grant over fakes a case reads.
type operateWorld struct {
	app    *api.App
	node   *fakeOperateNode
	people *fakeOperatePeople
	backup *fakeBackup
	audit  *operateAudit
	limits *coordmemory.Fleet
	boot   *config.Bootstrap
}

// newOperateWorld builds an App serving the grant; opts names anything else a
// case is about.
func newOperateWorld(t *testing.T, opts api.Options) operateWorld {
	t.Helper()
	w := operateWorld{node: newFakeOperateNode(), people: &fakeOperatePeople{},
		backup: &fakeBackup{}, audit: &operateAudit{}}
	if opts.Audit == nil {
		opts.Audit = w.audit
	}
	if opts.AuthEvents == nil {
		opts.AuthEvents = w.audit
	}
	if opts.Bootstrap == nil {
		opts.Bootstrap = operateBootstrap(t)
	}
	if opts.Operate.Document == nil {
		opts.Operate.Document = fakeOperateDocument{}
	}
	opts.Operate.People, opts.Operate.Node = w.people, w.node
	w.limits = coordmemory.NewFleet()
	opts.Operate.Limits = w.limits
	if opts.Operate.Storage == nil {
		opts.Operate.Storage = w.limits
	}
	if opts.Operate.Totals == nil {
		opts.Operate.Totals = w.limits
	}
	if opts.Operate.Runs == nil {
		opts.Operate.Runs = sandbox.NewCoordStore(w.limits, unmeasuredFleet)
	}
	if opts.Backup == nil {
		opts.Backup = w.backup
	}
	w.boot = opts.Bootstrap
	w.app = newApp(t, opts)
	return w
}

// operateCall is one answer: its status, header and body.
type operateCall struct {
	status int
	header http.Header
	body   string
}

// do sends one request with the bearer (none when empty) and any cookies.
func do(t *testing.T, a *api.App, method, path, bearer string, cookies ...*http.Cookie) operateCall {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for _, c := range cookies {
		// AS A BROWSER SENDS IT: a signed-in page's write carries its
		// origin, so the request reaches the route rather than the
		// cross-site check.
		req.AddCookie(c)
		req.Header.Set("Origin", "http://127.0.0.1:8080")
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	return operateCall{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

// operatePaths is every operate route, with the discovery document.
var operatePaths = []struct{ method, path string }{
	{http.MethodGet, "/operate/capabilities"},
	{http.MethodGet, "/operate/v1/health"},
	{http.MethodGet, "/operate/v1/revision"},
	{http.MethodGet, "/operate/v1/fleet"},
	{http.MethodGet, "/operate/v1/integrations"},
	{http.MethodGet, "/operate/v1/usage"},
	{http.MethodGet, "/operate/v1/usage/totals"},
	{http.MethodGet, "/operate/v1/gauges"},
	{http.MethodGet, "/operate/v1/members"},
	{http.MethodGet, "/operate/v1/schedule"},
	{http.MethodPost, "/operate/v1/backup"},
	{http.MethodPost, "/operate/v1/drain"},
	{http.MethodPost, "/operate/v1/stop-boxes"},
	{http.MethodGet, "/operate/v1/limits"},
	{http.MethodPut, "/operate/v1/limits"},
}

// AN ENGINE WHOSE TIER A SETS NO GRANT SERVES NO OPERATE ROUTE, whatever is
// presented: the surface is absent, not refused.
func TestTheOperateSurfaceIsAbsentWithoutAGrant(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{})
	for _, route := range operatePaths {
		got := do(t, a, route.method, route.path, operateCredential)
		if got.status != http.StatusNotFound {
			t.Errorf("%s %s without a grant answered %d, want 404: %s",
				route.method, route.path, got.status, got.body)
		}
	}
}

// ONLY THE GRANT OPENS AN OPERATE ROUTE. Nothing presented, a wrong bearer, the
// deployment's own admin token, a person's admin access token, a service
// account's, and a signed-in administrator's session are each refused, before
// anything reaches the node.
//
// Mutation: admit any resolved principal on /operate/, and the token and
// session rows pass.
func TestOperateRefusesEveryCredentialButItsGrant(t *testing.T) {
	t.Parallel()
	boot := operateBootstrap(t)
	boot.API.ExternalURL = "http://127.0.0.1:8080"
	cookies := newCookieArm(t, boot)
	admin := cookies.person(t, []iam.Grant{iam.GrantAdmin}, time.Now())
	machine := postureTokens(t)
	w := newOperateWorld(t, api.Options{Bootstrap: boot, Tokens: machine.arm,
		Sessions: cookies.arm})

	cases := []struct {
		name    string
		bearer  string
		cookies []*http.Cookie
	}{
		{name: "nothing"},
		{name: "a wrong bearer", bearer: "a-wrong-credential-of-forty-characters!!"},
		{name: "the Tier A admin token", bearer: fixtureToken},
		{name: "a person's access token", bearer: machine.pat},
		{name: "a service account's admin token", bearer: machine.service},
		{name: "an administrator's session", cookies: []*http.Cookie{admin}},
		{name: "the digest itself", bearer: digestOf(operateCredential)},
	}
	for _, c := range cases {
		for _, route := range operatePaths {
			got := do(t, w.app, route.method, route.path, c.bearer, c.cookies...)
			if got.status != http.StatusUnauthorized {
				t.Errorf("%s: %s %s answered %d, want 401: %s", c.name, route.method,
					route.path, got.status, got.body)
			}
		}
	}
	if w.node.touched() || w.backup.dir != "" {
		t.Error("a refused request reached the node")
	}
}

// THE DEVELOPMENT PRINCIPAL NEVER OPENS AN OPERATE ROUTE: it stands in for a
// person on a laptop, and the operate surface admits its grant alone.
func TestTheDevelopmentPrincipalCannotOperate(t *testing.T) {
	t.Parallel()
	boot := operateBootstrap(t)
	boot.API.Host = "127.0.0.1"
	dev, err := auth.NewDevPrincipal("laptop", boot)
	if err != nil {
		t.Fatalf("NewDevPrincipal: %v", err)
	}
	w := newOperateWorld(t, api.Options{Bootstrap: boot, DevPrincipal: dev})
	if got := do(t, w.app, http.MethodGet, "/operate/v1/health", ""); got.status != http.StatusUnauthorized {
		t.Errorf("the development principal read operate health: %d %s", got.status, got.body)
	}
}

// A GRANT WHOSE CREDENTIAL IS UNDER THE TOKEN FLOOR OPENS NOTHING, though Tier
// A holds its digest: the floor holds without the engine seeing the
// credential.
func TestAShortOperateCredentialIsNeverAdmitted(t *testing.T) {
	t.Parallel()
	const short = "too-short"
	boot := operateBootstrap(t)
	boot.Operate.CredentialSHA256 = digestOf(short)
	w := newOperateWorld(t, api.Options{Bootstrap: boot})
	if got := do(t, w.app, http.MethodGet, "/operate/v1/health", short); got.status != http.StatusUnauthorized {
		t.Errorf("a credential under the floor was admitted: %d", got.status)
	}
}

// THE GRANT OPENS NO OTHER ROUTE: presented anywhere but /operate/ it is a
// bearer the guard does not know.
//
// Mutation: resolve the grant in the guard as a principal, and every row here
// answers something other than 401.
func TestTheOperateGrantOpensNoOtherRoute(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/fleet"},
		{http.MethodGet, "/query/fleet"},
		{http.MethodGet, "/config"},
		{http.MethodGet, "/secrets"},
		{http.MethodGet, "/iam/people"},
		{http.MethodPost, "/backup?dir=" + filepath.Join(t.TempDir(), "b")},
		{http.MethodPost, "/iam/invalidate-all"},
		{http.MethodPost, "/operator/mcp"},
		{http.MethodGet, "/ws/stream"},
	} {
		got := do(t, w.app, route.method, route.path, operateCredential)
		if got.status != http.StatusUnauthorized {
			t.Errorf("the operate grant on %s %s answered %d, want 401: %s",
				route.method, route.path, got.status, got.body)
		}
	}
	if w.backup.dir != "" {
		t.Error("the operate grant took a backup through POST /backup")
	}
}

// WHICH OPERATE ROUTES EXIST IS THE GRANT'S TO LEARN: without it an unknown one
// is the same 401 as a known one; with it, a 404.
func TestAnUnknownOperateRouteIsHiddenWithoutTheGrant(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	for _, path := range []string{"/operate/v1/secrets", "/operate/v9/health", "/operate/"} {
		if got := do(t, w.app, http.MethodGet, path, ""); got.status != http.StatusUnauthorized {
			t.Errorf("GET %s without the grant answered %d, want 401", path, got.status)
		}
		if got := do(t, w.app, http.MethodGet, path, operateCredential); got.status != http.StatusNotFound {
			t.Errorf("GET %s with the grant answered %d, want 404: %s", path, got.status, got.body)
		}
	}
}

// NO OPERATE ANSWER IS KEPT BY A CACHE, refusals included: they carry who is
// in the company.
func TestOperateAnswersAreNeverStored(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	for _, bearer := range []string{operateCredential, ""} {
		got := do(t, w.app, http.MethodGet, "/operate/v1/members", bearer)
		if cc := got.header.Get("Cache-Control"); cc != "no-store" {
			t.Errorf("an operate answer (%d) carries Cache-Control %q, want no-store", got.status, cc)
		}
	}
}

// THE CAPABILITIES DOCUMENT NAMES THE VERSIONS SERVED AND EVERY FEATURE, so a
// reader switches on by feature and never by an engine version.
func TestTheCapabilitiesNameTheServedVersions(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	got := do(t, w.app, http.MethodGet, "/operate/capabilities", operateCredential)
	if got.status != http.StatusOK {
		t.Fatalf("capabilities answered %d: %s", got.status, got.body)
	}
	var doc api.Capabilities
	if err := json.Unmarshal([]byte(got.body), &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Schema != api.CapabilitiesSchema || !slices.Equal(doc.Operate, api.OperateVersions()) {
		t.Errorf("capabilities = %+v", doc)
	}
	for _, want := range []api.OperateFeature{api.FeatureOperateBackup,
		api.FeatureOperateMembers, api.FeatureOperateDrain, api.FeatureOperateUsageTotals,
		api.FeatureOperateGauges, api.FeatureOperateWithheld} {
		if !slices.Contains(doc.Features, want) {
			t.Errorf("capabilities do not list %q: %v", want, doc.Features)
		}
	}
}

// MEMBERS ARE REPORTED BY ID, ROLE AND STATE, NEVER BY NAME: no login, name or
// address, and no service account, which is a credential rather than a member.
//
// Mutation: answer the directory rows as they are, and the login appears.
func TestOperateMembersNameNobody(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	w.people.page = iamdomain.PeoplePage{Next: "p-3", People: []iamdomain.PersonRow{
		{ID: "p-1", Kind: iam.KindPerson, Stage: iam.StageActive, Login: "jane.doe",
			NameSealed: []byte("sealed-name"), EmailSealed: []byte("sealed-email"),
			Seat: "founder", Grants: []iam.Grant{iam.GrantAdmin}, UpdatedAt: clock},
		{ID: "p-2", Kind: iam.KindMachine, Stage: iam.StageActive, Login: "svc:deploy",
			Grants: []iam.Grant{iam.GrantAdmin}, UpdatedAt: clock},
		{ID: "p-3", Kind: iam.KindPerson, Stage: iam.StageInvited, Login: "john.roe",
			Seat: "engineer", Grants: []iam.Grant{iam.GrantWorklet}, UpdatedAt: clock},
	}}
	got := do(t, w.app, http.MethodGet, "/operate/v1/members?after=p-0&limit=2", operateCredential)
	if got.status != http.StatusOK {
		t.Fatalf("members answered %d: %s", got.status, got.body)
	}
	for _, leak := range []string{"jane.doe", "john.roe", "svc:deploy", "sealed-name",
		"sealed-email", "founder", "engineer", "p-2"} {
		if strings.Contains(got.body, leak) {
			t.Errorf("members carries %q: %s", leak, got.body)
		}
	}
	var page api.OperateMembers
	if err := json.Unmarshal([]byte(got.body), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := []api.OperateMember{
		{ID: "p-1", Role: api.OperateRoleAdmin, State: iam.StageActive, UpdatedAt: clock},
		{ID: "p-3", Role: api.OperateRoleMember, State: iam.StageInvited, UpdatedAt: clock},
	}
	if !slices.Equal(page.Members, want) || page.Next != "p-3" {
		t.Errorf("members = %+v next %q, want %+v next p-3", page.Members, page.Next, want)
	}
	if asked := w.people.asked; len(asked) != 1 || asked[0].After != "p-0" || asked[0].Limit != 2 {
		t.Errorf("the directory was asked %+v, want after p-0, limit 2", asked)
	}
	if got := do(t, w.app, http.MethodGet, "/operate/v1/members?limit=none",
		operateCredential); got.status != http.StatusBadRequest {
		t.Errorf("a limit that is no number answered %d, want 400", got.status)
	}
}

// A NODE THAT HOLDS NO DIRECTORY SAYS SO, a 503 to ask elsewhere: never an
// empty company, which a reader would take for everybody gone.
func TestOperateMembersOnANodeWithoutTheDirectoryIsUnavailable(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	for _, why := range []error{store.ErrNoEstate, statelog.ErrStoreUnreadable} {
		w.people.err = fmt.Errorf("engine: no directory here: %w", why)
		if got := do(t, w.app, http.MethodGet, "/operate/v1/members", operateCredential); got.status != http.StatusServiceUnavailable {
			t.Errorf("members on a node without the directory (%v) answered %d, want 503: %s", why, got.status, got.body)
		}
	}
}

// AN OPERATE BACKUP IS WRITTEN UNDER THE DIRECTORY TIER A NAMES, in a new
// directory of its own, and recorded as the operate grant's: the caller names
// no path on this host, and is answered none.
func TestAnOperateBackupIsWrittenUnderItsStagingDirectory(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	got := do(t, w.app, http.MethodPost, "/operate/v1/backup?dir=/elsewhere", operateCredential)
	if got.status != http.StatusOK {
		t.Fatalf("backup answered %d: %s", got.status, got.body)
	}
	if filepath.Dir(w.backup.dir) != w.boot.Operate.StagingDir() {
		t.Errorf("the backup went to %q, want a new directory under %q", w.backup.dir,
			w.boot.Operate.StagingDir())
	}
	if strings.Contains(got.body, w.boot.Operate.StagingDir()) {
		t.Errorf("the answer names the path on this host: %s", got.body)
	}
}

// THE OPERATE SURFACE IS SERVED WHILE THE NODE DRAINS: a backup after the drain
// is the copy an upgrade rolls back to, and the drain is asked again.
//
// Mutation: drop the operate arm from the drain gate, and both are 503.
func TestOperateIsServedWhileTheNodeDrains(t *testing.T) {
	t.Parallel()
	draining := &fakeRuntime{state: api.RuntimeState{Posture: "serve", ShuttingDown: true}}
	w := newOperateWorld(t, api.Options{Runtime: draining})
	for _, path := range []string{"/operate/v1/backup", "/operate/v1/drain", "/operate/v1/stop-boxes"} {
		if got := do(t, w.app, http.MethodPost, path, operateCredential); got.status >= 500 {
			t.Errorf("POST %s on a draining node answered %d: %s", path, got.status, got.body)
		}
	}
	if got := do(t, w.app, http.MethodPost, "/backup?dir="+filepath.Join(t.TempDir(), "b"),
		fixtureToken); got.status != http.StatusServiceUnavailable {
		t.Errorf("POST /backup on a draining node answered %d, want the drain's 503", got.status)
	}
}

// A DRAIN IS ANSWERED AT ONCE AND IS THE OPERATE GRANT'S: the node says of itself who
// had it drain, and asked twice the answer is the same. That it drains once is the
// engine's own ([engine.Engine.DrainAtOnce]).
//
// Mutation: hand the node no actor.
func TestAnOperateDrainIsItsOwn(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	for range 2 {
		if got := do(t, w.app, http.MethodPost, "/operate/v1/drain", operateCredential); got.status != http.StatusAccepted {
			t.Fatalf("drain answered %d: %s", got.status, got.body)
		}
	}
	w.node.mu.Lock()
	defer w.node.mu.Unlock()
	if len(w.node.drains) != 2 {
		t.Fatalf("the node was asked to drain %d times, want what was asked", len(w.node.drains))
	}
	for _, by := range w.node.drains {
		if by.Name != "operate" || by.Kind != iam.ActorOperator {
			t.Errorf("the node drains for %+v, want the operate actor", by)
		}
	}
}

// A STOP OF EVERY BOX IS RECORDED AS THE OPERATE GRANT'S, a credential no
// person, token or service account can be recorded as.
func TestOperateStopsBoxesAsItself(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	got := do(t, w.app, http.MethodPost, "/operate/v1/stop-boxes", operateCredential)
	if got.status != http.StatusOK || !strings.Contains(got.body, `"ceo"`) {
		t.Fatalf("stop-boxes answered %d: %s", got.status, got.body)
	}
	w.node.mu.Lock()
	defer w.node.mu.Unlock()
	if len(w.node.stops) != 1 {
		t.Fatalf("the node was asked to stop %d times, want once", len(w.node.stops))
	}
	stop := w.node.stops[0]
	if stop.By != "operate" || stop.ByKind != string(iam.ActorOperator) || iam.ValidLogin(stop.By) ||
		iam.ValidMachineHandle(stop.By) {
		t.Errorf("the stop is recorded as %+v, want the operate actor, which no login can be", stop)
	}
}

// NO OPERATE ANSWER CARRIES A SECRET: not the grant or its digest, not the
// deployment's token, not a credential the company document holds, and not a
// person's login, over a real company document, fleet and usage domain.
func TestOperateAnswersCarryNoSecret(t *testing.T) {
	t.Parallel()
	const literal = "sk-literal-operate-probe"
	world := parityWorldOf(t, `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
      auth:
        token: `+literal+`
roles:
  - name: CEO
    handle: ceo
    llm: zulu
  - name: Jane Founder
    kind: human
    handle: founder
    email: jane.founder@example.com
    contact:
      accounts: {desk: acc-janefounder}
integrations:
  desk:
    settings:
      url: https://acme-example.desk.example.com
      key: ${DESK_KEY}
      owner: ops-bot@example.com
`+moduletest.Installed)
	opts := api.Options{}
	world.mount(&opts)
	opts.Operate.Document = world.config
	w := newOperateWorld(t, opts)
	w.people.page = iamdomain.PeoplePage{People: []iamdomain.PersonRow{{ID: "p-1",
		Kind: iam.KindPerson, Stage: iam.StageActive, Login: "jane.doe", UpdatedAt: clock}}}
	for _, route := range operatePaths {
		if route.method != http.MethodGet {
			continue
		}
		got := do(t, w.app, route.method, route.path, operateCredential)
		if got.status != http.StatusOK {
			t.Errorf("GET %s answered %d: %s", route.path, got.status, got.body)
			continue
		}
		for _, secret := range []string{operateCredential, digestOf(operateCredential),
			fixtureToken, literal, "jane.doe", "Jane Founder", "jane.founder@example.com",
			"acc-janefounder", "ops-bot@example.com", "acme-example.desk.example.com"} {
			if strings.Contains(got.body, secret) {
				t.Errorf("GET %s carries %q: %s", route.path, secret, got.body)
			}
		}
	}
}

// THE REVISION READ NAMES THE ACTIVE REVISION AND ITS DOCUMENT'S DIGEST, never
// the document: the digest moves exactly when the document does.
func TestTheOperateRevisionReadIsADigest(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	got := do(t, w.app, http.MethodGet, "/operate/v1/revision", operateCredential)
	if got.status != http.StatusOK {
		t.Fatalf("revision answered %d: %s", got.status, got.body)
	}
	var rev map[string]any
	if err := json.Unmarshal([]byte(got.body), &rev); err != nil {
		t.Fatalf("decode: %v", err)
	}
	document, _ := json.Marshal(&config.Company{Name: "Acme"})
	if rev["revision_id"] != "rev-1" || rev["document_sha256"] != digestOf(string(document)) {
		t.Errorf("revision = %v, want rev-1 and the document's digest", rev)
	}
	if _, ok := rev["document"]; ok || strings.Contains(got.body, "Acme") {
		t.Errorf("the revision read carries the document: %s", got.body)
	}
}

// A CALLER OUTSIDE THE ALLOWED SOURCES MEETS AN UNSERVED PATH, grant or no
// grant, and reaches nothing.
//
// Mutation: drop the source check, and the grant opens the routes from
// anywhere.
func TestOperateAnswersOnlyItsAllowedSources(t *testing.T) {
	t.Parallel()
	boot := operateBootstrap(t)
	boot.Operate.AllowedSources = []string{"10.0.0.0/8"}
	w := newOperateWorld(t, api.Options{Bootstrap: boot})
	for _, route := range operatePaths {
		if got := do(t, w.app, route.method, route.path, operateCredential); got.status != http.StatusNotFound {
			t.Errorf("%s %s from outside the allowed sources answered %d, want 404",
				route.method, route.path, got.status)
		}
	}
	if w.node.touched() || w.backup.dir != "" {
		t.Error("a caller outside the allowed sources reached the node")
	}
}

// A REFUSED CREDENTIAL IS A FAILED ATTEMPT, counted by source as the guard
// counts one; a request that presented nothing is not.
func TestARefusedOperateCredentialIsCounted(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	do(t, w.app, http.MethodGet, "/operate/v1/health", "")
	if len(w.audit.failures) != 0 {
		t.Fatalf("a request that presented nothing was counted: %+v", w.audit.failures)
	}
	do(t, w.app, http.MethodGet, "/operate/v1/health", "a-wrong-credential-of-forty-characters!!")
	if len(w.audit.failures) != 1 || w.audit.failures[0].Source != "192.0.2.1" {
		t.Errorf("a refused credential was counted %+v, want once from 192.0.2.1", w.audit.failures)
	}
}

// EVERY OPERATE WRITE LEAVES A RUNTIME AUDIT RECORD naming the operate actor,
// the client and what became of it; a backup's names its client too.
func TestOperateWritesAreAudited(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	do(t, w.app, http.MethodPost, "/operate/v1/drain", operateCredential)
	do(t, w.app, http.MethodPost, "/operate/v1/stop-boxes", operateCredential)
	do(t, w.app, http.MethodPost, "/operate/v1/backup", operateCredential)
	got := map[string]types.OperatorActed{}
	for _, r := range w.audit.acted() {
		got[r.Tool] = r
	}
	if r := got["drain"]; r.ActorName != "operate" || r.Remote != "192.0.2.1" || r.Outcome != types.AuditApplied {
		t.Errorf("the drain's record is %+v", r)
	}
	if r := got["stop_boxes"]; r.Count != 1 || r.Remote != "192.0.2.1" || r.Outcome != types.AuditApplied {
		t.Errorf("the stop's record is %+v, want one seat from 192.0.2.1", r)
	}
	var backup types.BackupRequested
	w.audit.mu.Lock()
	for _, r := range w.audit.records {
		if b, ok := r.(*types.BackupRequested); ok {
			backup = *b
		}
	}
	w.audit.mu.Unlock()
	if backup.ActorName != "operate" || backup.Remote != "192.0.2.1" {
		t.Errorf("the backup's record is %+v, want operate from 192.0.2.1", backup)
	}
}

// AN OPERATE BACKUP PAST THE LIMIT IS REFUSED, writing nothing, until a backup
// is moved away: the staging directory's disk is bounded.
func TestOperateBackupsStopAtTheirLimit(t *testing.T) {
	t.Parallel()
	boot := operateBootstrap(t)
	boot.Operate.BackupLimit = 2
	w := newOperateWorld(t, api.Options{Bootstrap: boot})
	for _, name := range []string{"20261201T080000.000000000Z", "20261201T090000.000000000Z"} {
		if err := os.Mkdir(filepath.Join(boot.Operate.StagingDir(), name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := do(t, w.app, http.MethodPost, "/operate/v1/backup", operateCredential)
	if got.status != http.StatusConflict || !strings.Contains(got.body, "backup_limit") {
		t.Fatalf("a backup past the limit answered %d: %s", got.status, got.body)
	}
	if w.backup.dir != "" {
		t.Error("a refused backup reached the backup subsystem")
	}
}

// A STAGING DIRECTORY THAT CANNOT TAKE A BACKUP IS THE NODE'S FAULT: a fixed
// hint, never the host path a destination refusal names.
func TestABadStagingDirectoryNamesNoPath(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	w.backup.err = fmt.Errorf("%w: /secret/host/path is not empty", backup.ErrBadDestination)
	got := do(t, w.app, http.MethodPost, "/operate/v1/backup", operateCredential)
	if got.status != http.StatusInternalServerError || strings.Contains(got.body, "/secret/host/path") ||
		strings.Contains(got.body, w.boot.Operate.StagingDir()) {
		t.Errorf("a bad staging directory answered %d: %s", got.status, got.body)
	}
}

// AN OPERATE BACKUP WITH NO ROOM POINTS AT THE SETTING, not at a directory: whoever
// asks for one names none, and Tier A's is the one to move.
//
// Mutation: answer it as POST /backup does and it asks for a directory.
func TestAnOperateBackupWithNoRoomPointsAtItsSetting(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	w.backup.err = &backup.NoRoomError{Dir: w.boot.Operate.StagingDir(), Needs: 2 << 30, Free: 1 << 30}
	got := do(t, w.app, http.MethodPost, "/operate/v1/backup", operateCredential)
	if got.status != http.StatusInsufficientStorage || !strings.Contains(got.body, "backup_no_room") ||
		!strings.Contains(got.body, "operate.backup_dir") || strings.Contains(got.body, w.boot.Operate.StagingDir()) {
		t.Errorf("a staging directory with no room answered %d: %s", got.status, got.body)
	}
}

// NO ASSISTANT GRANT REACHES THE OPERATE SURFACE, whatever it carries.
func TestNoAssistantGrantReachesOperate(t *testing.T) {
	t.Parallel()
	if !auth.AssistRefusedPath("/operate/v1/health") || !auth.AssistRefusedPath("/operate") {
		t.Error("an assistant grant may reach the operate surface")
	}
}

// sendJSON sends one request with a JSON body and the operate grant.
func sendJSON(t *testing.T, a *api.App, method, path, body string) operateCall {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+operateCredential)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	return operateCall{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

// THE LIMITS ARE WRITTEN AT THE VERSION READ, and read back as written: a write
// that read an older version is refused naming the one that holds, a limit no
// company could be held to is refused, and every write is audited.
//
// Mutation: write whatever version the body states, and the stale write lands.
func TestOperateLimitsAreWrittenAtTheirVersion(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	read := func() api.OperateLimits {
		t.Helper()
		got := do(t, w.app, http.MethodGet, "/operate/v1/limits", operateCredential)
		var l api.OperateLimits
		if got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &l) != nil {
			t.Fatalf("limits answered %d: %s", got.status, got.body)
		}
		return l
	}
	if l := read(); l.Version != 0 || l.MaxPeople != nil || l.MaxAgentSeats != nil {
		t.Fatalf("an unset record reads %+v, want no limit at version 0", l)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"max_people": 25, "max_agent_seats": 5, "version": 0}`); got.status != http.StatusOK {
		t.Fatalf("the first write answered %d: %s", got.status, got.body)
	}
	first := read()
	if first.Version == 0 || *first.MaxPeople != 25 || *first.MaxAgentSeats != 5 || first.SetAt == nil {
		t.Fatalf("the limits read %+v, want 25 and 5 at a version", first)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"max_people": 30, "version": 0}`); got.status != http.StatusConflict ||
		!strings.Contains(got.body, "stale_version") {
		t.Fatalf("a write at a version that moved answered %d: %s", got.status, got.body)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"max_people": 0, "version": `+strconv.FormatUint(first.Version, 10)+`}`); got.status != http.StatusBadRequest {
		t.Fatalf("a people limit of zero answered %d: %s", got.status, got.body)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"max_people": 30, "max_agent_seats": null, "version": `+
			strconv.FormatUint(first.Version, 10)+`}`); got.status != http.StatusOK {
		t.Fatalf("a write at the version read answered %d: %s", got.status, got.body)
	}
	if l := read(); *l.MaxPeople != 30 || l.MaxAgentSeats != nil {
		t.Errorf("the limits read %+v, want 30 people and no seat limit", l)
	}
	var set []types.OperatorActed
	for _, r := range w.audit.acted() {
		if r.Tool == "set_limits" {
			set = append(set, r)
		}
	}
	if len(set) != 2 {
		t.Fatalf("%d limit writes were audited, want the two that landed", len(set))
	}
	// EACH RECORD SAYS WHAT IT CHANGED, before and after.
	// Mutation: audit the verb alone, and the values are lost.
	last := set[1].Limits
	if last == nil || last.Before.MaxPeople == nil || *last.Before.MaxPeople != 25 ||
		last.Before.MaxAgentSeats == nil || *last.Before.MaxAgentSeats != 5 ||
		last.After.MaxPeople == nil || *last.After.MaxPeople != 30 || last.After.MaxAgentSeats != nil {
		t.Errorf("the second write's audit says %+v, want 25 and 5 before, 30 and none after", last)
	}
	if first := set[0].Limits; first == nil || first.Before.MaxPeople != nil || *first.After.MaxPeople != 25 {
		t.Errorf("the first write's audit says %+v, want none before and 25 after", first)
	}
}

// THE STORAGE LIMIT RIDES THE LIMITS RECORD: written with the others, kept by
// a write that leaves it out (a caller older than it), lifted by null,
// audited before and after, and answered beside the last count.
//
// Mutation: read a left-out `max_storage_bytes` as none, and the write that
// knows nothing of it lifts the limit.
func TestOperateKeepsTheStorageLimitAWriteLeavesOut(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	read := func() api.OperateLimits {
		t.Helper()
		got := do(t, w.app, http.MethodGet, "/operate/v1/limits", operateCredential)
		var l api.OperateLimits
		if got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &l) != nil {
			t.Fatalf("limits answered %d: %s", got.status, got.body)
		}
		return l
	}
	at := func(v uint64) string { return strconv.FormatUint(v, 10) }
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"max_storage_bytes": 1073741824, "storage_counts_backups": true, "version": 0}`); got.status != http.StatusOK {
		t.Fatalf("a write with a storage limit answered %d: %s", got.status, got.body)
	}
	first := read()
	if first.MaxStorageBytes == nil || *first.MaxStorageBytes != 1<<30 || !first.StorageCountsBackups ||
		first.Storage != nil {
		t.Fatalf("the limits read %+v, want 1 GiB counting backups and no count yet", first)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"max_people": 5, "version": `+at(first.Version)+`}`); got.status != http.StatusOK {
		t.Fatalf("a write leaving the storage limit out answered %d: %s", got.status, got.body)
	}
	second := read()
	if second.MaxStorageBytes == nil || *second.MaxStorageBytes != 1<<30 || !second.StorageCountsBackups {
		t.Fatalf("a write leaving the storage limit out left %+v, want it kept", second)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"max_storage_bytes": -1, "version": `+at(second.Version)+`}`); got.status != http.StatusBadRequest {
		t.Fatalf("a storage limit below zero answered %d: %s", got.status, got.body)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"max_storage_bytes": null, "version": `+at(second.Version)+`}`); got.status != http.StatusOK {
		t.Fatalf("a write lifting the storage limit answered %d: %s", got.status, got.body)
	}
	counted := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	if err := w.limits.RecordStorageCount(t.Context(), coord.StorageCount{Node: "node-a", Bytes: 42,
		BackupBytes: 7, CountedAt: counted}); err != nil {
		t.Fatal(err)
	}
	third := read()
	if third.MaxStorageBytes != nil || third.Storage == nil || third.Storage.Bytes != 42 ||
		third.Storage.BackupBytes != 7 || !third.Storage.CountedAt.Equal(counted) {
		t.Errorf("the limits read %+v (storage %+v), want no limit and the last count", third, third.Storage)
	}
	var last *types.LimitsChange
	for _, r := range w.audit.acted() {
		if r.Tool == "set_limits" {
			last = r.Limits
		}
	}
	if last == nil || last.Before.MaxStorageBytes == nil || *last.Before.MaxStorageBytes != 1<<30 ||
		last.After.MaxStorageBytes != nil {
		t.Errorf("the lifting write's audit says %+v, want 1 GiB before and none after", last)
	}
}

// A STORAGE LIMIT NAMED IN ANOTHER CASE IS THE LIMIT, set and lifted alike:
// the body decodes keys without regard to case, so a key it took is never
// read as left out and the old limit kept.
//
// Mutation: probe for the exact key alone, and the upper-case write answers
// 200 with the old limit standing.
func TestOperateReadsTheStorageLimitInAnyCase(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	var answered string
	write := func(body string) api.OperateLimits {
		t.Helper()
		got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits", body)
		var l api.OperateLimits
		if got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &l) != nil {
			t.Fatalf("%s answered %d: %s", body, got.status, got.body)
		}
		answered = got.body
		return l
	}
	first := write(`{"max_storage_bytes": 1000, "version": 0}`)
	second := write(`{"MAX_STORAGE_BYTES": 2000, "version": ` + strconv.FormatUint(first.Version, 10) + `}`)
	if second.MaxStorageBytes == nil || *second.MaxStorageBytes != 2000 {
		t.Fatalf("an upper-case limit of 2000 was not taken: the write answered %s", answered)
	}
	third := write(`{"Max_Storage_Bytes": null, "version": ` + strconv.FormatUint(second.Version, 10) + `}`)
	if third.MaxStorageBytes != nil {
		t.Errorf("a mixed-case null was not taken: the write answered %s", answered)
	}
}

// A NOTICE RIDES THE LIMITS RECORD: written with the limits, kept by a write
// that leaves `notices` out (a caller older than them), cleared by `[]` or
// null, refused when no member could be shown it, and audited by id alone.
//
// Mutation: read a left-out `notices` as none, and the limits write that
// knows nothing of notices clears them.
func TestOperateNoticesAreKeptByAWriteThatLeavesThemOut(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	read := func() api.OperateLimits {
		t.Helper()
		got := do(t, w.app, http.MethodGet, "/operate/v1/limits", operateCredential)
		var l api.OperateLimits
		if got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &l) != nil {
			t.Fatalf("limits answered %d: %s", got.status, got.body)
		}
		return l
	}
	at := func(v uint64) string { return strconv.FormatUint(v, 10) }
	if l := read(); l.Notices == nil || len(l.Notices) != 0 {
		t.Fatalf("an unset record reads notices %#v, want an empty list", l.Notices)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits", `{"version": 0, "notices": [
		{"id": "maint", "kind": "maintenance", "severity": "warning", "title": "Maintenance tonight",
		 "body": "A short pause around 22:00 UTC.", "ends_at": "2030-01-01T23:00:00+01:00"}]}`); got.status != http.StatusOK {
		t.Fatalf("a write with a notice answered %d: %s", got.status, got.body)
	}
	first := read()
	if len(first.Notices) != 1 || first.Notices[0].ID != "maint" || first.Notices[0].EndsAt == nil ||
		first.Notices[0].EndsAt.Location() != time.UTC || first.Notices[0].EndsAt.Hour() != 22 {
		t.Fatalf("the notices read %+v, want the one written, its end in UTC", first.Notices)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"max_people": 10, "version": `+at(first.Version)+`}`); got.status != http.StatusOK {
		t.Fatalf("a write leaving notices out answered %d: %s", got.status, got.body)
	}
	second := read()
	if len(second.Notices) != 1 || second.Notices[0].ID != "maint" || *second.MaxPeople != 10 {
		t.Fatalf("a write leaving notices out left %+v, want the notice kept", second)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits", `{"version": `+at(second.Version)+
		`, "notices": [{"id": "Bad Id", "kind": "general", "severity": "info", "title": "t"}]}`); got.status != http.StatusBadRequest {
		t.Fatalf("a notice with a bad id answered %d: %s", got.status, got.body)
	}
	if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits",
		`{"version": `+at(second.Version)+`, "notices": null}`); got.status != http.StatusOK {
		t.Fatalf("a write clearing the notices answered %d: %s", got.status, got.body)
	}
	if l := read(); len(l.Notices) != 0 || l.MaxPeople != nil {
		t.Errorf("a write of null notices left %+v, want none", l)
	}
	var last *types.LimitsChange
	for _, r := range w.audit.acted() {
		if r.Tool == "set_limits" {
			last = r.Limits
		}
	}
	if last == nil || !slices.Equal(last.Before.Notices, []string{"maint"}) || len(last.After.Notices) != 0 {
		t.Errorf("the clearing write's audit says %+v, want the notice's id before and none after", last)
	}
}

// THE HOLD IS KEPT BY A WRITE THAT LEAVES IT OUT, so a caller written before it
// never lifts it, null lifts it, and a hold kept keeps when it began whatever
// its reason becomes. A reason outside the notice kinds is refused (ADR-0205).
func TestOperateHoldIsKeptByAWriteThatLeavesItOut(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	read := func() api.OperateLimits {
		t.Helper()
		got := do(t, w.app, http.MethodGet, "/operate/v1/limits", operateCredential)
		var l api.OperateLimits
		if got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &l) != nil {
			t.Fatalf("limits answered %d: %s", got.status, got.body)
		}
		if !strings.Contains(got.body, `"hold":`) {
			t.Fatalf("limits answered without a hold member: %s", got.body)
		}
		return l
	}
	write := func(body string, want int) {
		t.Helper()
		if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits", body); got.status != want {
			t.Fatalf("PUT %s answered %d, want %d: %s", body, got.status, want, got.body)
		}
	}
	at := func(v uint64) string { return strconv.FormatUint(v, 10) }
	if l := read(); l.Hold != nil {
		t.Fatalf("an unset record reads hold %+v, want null", l.Hold)
	}
	write(`{"version": 0, "hold": {"reason": "billing"}}`, http.StatusOK)
	held := read()
	if held.Hold == nil || held.Hold.Reason != coord.NoticeBilling || held.Hold.Since.IsZero() {
		t.Fatalf("the hold reads %+v, want billing with when it began", held.Hold)
	}
	write(`{"max_people": 10, "version": `+at(held.Version)+`}`, http.StatusOK)
	kept := read()
	if kept.Hold == nil || !kept.Hold.Since.Equal(held.Hold.Since) || *kept.MaxPeople != 10 {
		t.Fatalf("a write leaving the hold out left %+v, want it kept", kept.Hold)
	}
	write(`{"version": `+at(kept.Version)+`, "hold": {"reason": "limit"}}`, http.StatusOK)
	moved := read()
	if moved.Hold == nil || moved.Hold.Reason != coord.NoticeLimit || !moved.Hold.Since.Equal(held.Hold.Since) {
		t.Fatalf("a hold rewritten reads %+v, want the new reason and the first start", moved.Hold)
	}
	write(`{"version": `+at(moved.Version)+`, "hold": {"reason": "unpaid"}}`, http.StatusBadRequest)
	write(`{"version": `+at(moved.Version)+`, "hold": {"reason": "billing", "since": "2030-01-01T00:00:00Z"}}`,
		http.StatusBadRequest)
	write(`{"version": `+at(moved.Version)+`, "hold": null}`, http.StatusOK)
	if l := read(); l.Hold != nil {
		t.Errorf("a write of a null hold left %+v, want none", l.Hold)
	}
	var last *types.LimitsChange
	for _, r := range w.audit.acted() {
		if r.Tool == "set_limits" {
			last = r.Limits
		}
	}
	if last == nil || last.Before.Hold != "limit" || last.After.Hold != "" {
		t.Errorf("the lifting write's audit says %+v, want the hold's reason before and none after", last)
	}
}

// WITHHELD FEATURES AND THE PLAN PAGE ARE KEPT BY A WRITE THAT LEAVES THEM OUT,
// so a caller written before them never gives a feature back; `[]` and null
// clear them, the record holds them in one order, and a feature no engine
// names or a plan page no member could be sent to is refused (ADR-0209).
//
// Mutation: start a write from no withheld features, and the storage write
// gives the audit log back.
func TestOperateWithheldFeaturesAreKeptByAWriteThatLeavesThemOut(t *testing.T) {
	t.Parallel()
	w := newOperateWorld(t, api.Options{})
	read := func() api.OperateLimits {
		t.Helper()
		got := do(t, w.app, http.MethodGet, "/operate/v1/limits", operateCredential)
		var l api.OperateLimits
		if got.status != http.StatusOK || json.Unmarshal([]byte(got.body), &l) != nil {
			t.Fatalf("limits answered %d: %s", got.status, got.body)
		}
		if !strings.Contains(got.body, `"withheld":[`) || !strings.Contains(got.body, `"plan_page":`) {
			t.Fatalf("limits answered without withheld and plan_page members: %s", got.body)
		}
		return l
	}
	write := func(body string, want int) {
		t.Helper()
		if got := sendJSON(t, w.app, http.MethodPut, "/operate/v1/limits", body); got.status != want {
			t.Fatalf("PUT %s answered %d, want %d: %s", body, got.status, want, got.body)
		}
	}
	at := func(v uint64) string { return strconv.FormatUint(v, 10) }
	if l := read(); len(l.Withheld) != 0 || l.PlanPage != nil {
		t.Fatalf("an unset record reads withheld %v and plan page %v, want none", l.Withheld, l.PlanPage)
	}
	const page = "https://console.example.com/companies/c1/plan"
	write(`{"version": 0, "withheld": ["audit_export", "approvals"], "plan_page": "`+page+`"}`, http.StatusOK)
	set := read()
	if !slices.Equal(set.Withheld, []coord.Feature{coord.FeatureApprovals, coord.FeatureAuditExport}) ||
		set.PlanPage == nil || *set.PlanPage != page {
		t.Fatalf("the record reads withheld %v and plan page %v, want both in the record's order",
			set.Withheld, set.PlanPage)
	}
	write(`{"max_people": 10, "max_storage_bytes": 1024, "version": `+at(set.Version)+`}`, http.StatusOK)
	kept := read()
	if !slices.Equal(kept.Withheld, set.Withheld) || kept.PlanPage == nil || *kept.MaxPeople != 10 {
		t.Fatalf("a write leaving them out left withheld %v and plan page %v, want both kept",
			kept.Withheld, kept.PlanPage)
	}
	for _, bad := range []string{`"withheld": ["sso"]`, `"withheld": ["approvals", "approvals"]`,
		`"plan_page": "http://console.example.com/plan"`, `"plan_page": ""`,
		`"plan_page": "https://console.example.com/plan?want=approvals"`} {
		write(`{"version": `+at(kept.Version)+`, `+bad+`}`, http.StatusBadRequest)
	}
	write(`{"version": `+at(kept.Version)+`, "withheld": [], "plan_page": null}`, http.StatusOK)
	if l := read(); len(l.Withheld) != 0 || l.PlanPage != nil {
		t.Errorf("a write of [] and null left withheld %v and plan page %v, want none", l.Withheld, l.PlanPage)
	}
	var last *types.LimitsChange
	for _, r := range w.audit.acted() {
		if r.Tool == "set_limits" {
			last = r.Limits
		}
	}
	if last == nil || !slices.Equal(last.Before.Withheld, []string{"approvals", "audit_export"}) ||
		last.Before.PlanPage != page || last.After.Withheld != nil || last.After.PlanPage != "" {
		t.Errorf("the clearing write's audit says %+v, want the features and page before and none after", last)
	}
}
