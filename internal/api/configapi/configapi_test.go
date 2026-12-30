package configapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

var pinned = time.Date(2026, 8, 23, 15, 0, 0, 0, time.UTC)

// thisNode is the id the fixture's surface runs under: the node an unknown
// outcome names as holding the revision it stored.
const thisNode = "core-1"

// The keys of the desk that the fixture company is connected to: the one it carries, and
// the one that follows it.
const (
	signingSecret        = "whsec_YS1maXh0dXJlLXNpZ25pbmcta2V5LW9mLTMyYnl0ZXM="
	rotatedSigningSecret = "whsec_YS1yb3RhdGVkLXNpZ25pbmcta2V5LW9mLTMyYnl0ZXM="
)

// companyDoc is a company carrying one credential of each kind this surface
// has to keep out of a response: a literal subscription token, a ${VAR}
// reference that must survive an edit, and an integration secret.
//
// IT HAS NO ORG CHART: the cases written over it are about the settings
// around one, and the seats and units have a fixture of their own (orgDoc, in
// seatentity_test.go).
const companyDoc = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
      auth:
        token: sk-literal
        credential_bundle: "${ROTATED}"
integrations:
  desk:
    settings:
      url: https://desk.acme.example
      key: ` + signingSecret + "\n" + moduletest.Installed

// deskPackage is what the nodes of these tests have of the modules a company names.
var deskPackage = moduletest.Packages{moduletest.Digest: moduletest.Desk}

// surface is the service plus everything a test needs to look at.
type surface struct {
	mux     *http.ServeMux
	configs *store.Configs
	db      *store.DB
	plane   coord.Plane
	svc     *configapi.Service
	cipher  secrets.Cipher

	// secrets is the fleet's credential store the surface was handed
	// ([configapi.Options.Secrets]), over the plane's own fleet and under
	// its keyring, for a case that seeds a value a removal may delete.
	secrets *fleetsecrets.Store

	// oauth is the engine's hold on each MCP server's OAuth grant the
	// surface was handed ([configapi.Options.Grants]), for a case about a
	// removal that revokes one.
	oauth *fakeGrants

	// statuses is where the surface takes a connection's status away.
	statuses *endedStatuses

	// grants are what the caller [surface.do] attaches carries: every one,
	// unless a case about authority narrows them, so a case about what the
	// surface DOES is never quietly a case about who may.
	grants []iam.Grant

	// caller replaces the Tier A token [surface.do] attaches, for a case
	// about who a write is recorded as.
	caller *iam.Principal

	// held is what the directory this surface asks says holds each seat,
	// and directoryDown makes every read of it fail; asked is every question
	// the surface put to it, in order (the seats each admits, read with
	// [surface.admitted]).
	held          map[string]configapi.SeatHolder
	directoryDown error
	asked         []func(string) bool
}

// holders is the directory a case's surface asks, answering from s.held.
func (s *surface) holders(_ context.Context, asked func(string) bool) (
	map[string]configapi.SeatHolder, error) {

	s.asked = append(s.asked, asked)
	if s.directoryDown != nil {
		return nil, s.directoryDown
	}
	out := map[string]configapi.SeatHolder{}
	for seat, held := range s.held {
		if asked(seat) {
			out[seat] = held
		}
	}
	return out, nil
}

// admitted is which of seats the i-th question this surface put to the
// directory asked about, in the order given; none when there was no i-th.
func (s *surface) admitted(i int, seats ...string) []string {
	if i >= len(s.asked) {
		return nil
	}
	var out []string
	for _, seat := range seats {
		if s.asked[i](seat) {
			out = append(out, seat)
		}
	}
	return out
}

// newSurface is the service over a store, a plane and a KEYRING of the case's
// own — the three [configapi.New] requires, the last because every node holds
// one and a surface built without it stored revisions no node would apply.
func newSurface(t *testing.T) *surface {
	t.Helper()
	return newSurfaceWith(t, nil)
}

// testCipher is a fresh keyring for one case: two surfaces built apart share
// no key, exactly as two fleets do not.
func testCipher(t *testing.T) secrets.Cipher {
	t.Helper()
	cipher, err := secrets.NewCipher(secrets.Keyring{
		ActiveID: "k1", Keys: map[string][]byte{"k1": key(t)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return cipher
}

// newSurfaceWith is newSurface with the options a case needs to vary, such as
// a queue to record the nudge on.
func newSurfaceWith(t *testing.T, mutate func(*configapi.Options)) *surface {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "c.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })

	fleet, cipher := coordmemory.NewFleet(), testCipher(t)
	s := &surface{
		mux: http.NewServeMux(), configs: db.Configs(), db: db,
		plane: fleet, grants: iam.AllGrants, secrets: fleetsecrets.New(fleet, cipher),
		oauth: &fakeGrants{}, statuses: &endedStatuses{},
	}
	opts := configapi.Options{Clock: fleettime.New(nil, nil), Modules: deskPackage,
		Store: db, Plane: s.plane, Cipher: cipher, Secrets: s.secrets, Grants: s.oauth, Statuses: s.statuses,
		Holders: s.holders, Node: thisNode,
		Now: func() time.Time { return pinned },
	}
	if mutate != nil {
		mutate(&opts)
	}
	s.plane, s.cipher = opts.Plane, opts.Cipher
	svc, err := configapi.New(opts)
	if err != nil {
		t.Fatalf("configapi.New: %v", err)
	}
	s.svc = svc
	if err := s.svc.Routes(s.mux); err != nil {
		t.Fatalf("Routes: %v", err)
	}
	return s
}

// service is the same object the routes are mounted on, for the reads the
// query layer makes directly rather than over HTTP.
func (s *surface) service() *configapi.Service { return s.svc }

// active is the fleet's revision — the one the pointer names — as this node's
// history holds it, which is the company every answer here is about.
func (s *surface) active(ctx context.Context) (store.Revision, bool, error) {
	target, pointed, err := s.plane.Target(ctx)
	if err != nil || !pointed {
		return store.Revision{}, false, err
	}
	revision, found, err := s.configs.Get(ctx, target.RevisionID)
	if err != nil || !found {
		return store.Revision{}, false, fmt.Errorf("the fleet's revision %s is not in "+
			"this node's history (found=%v): %w", target.RevisionID, found, err)
	}
	return revision, true, nil
}

// activeDocument is the fleet's revision as a node applying it would see it:
// unsealed and UNREDACTED, which is the only view that can prove a mask was
// resolved rather than stored.
// companyJSONDoc is the smallest document PUT /config accepts, for the cases
// that write to a node with nothing on it yet.
const companyJSONDoc = `{"name":"Acme","providers":{"sandbox":{"fake":true},"llm":{"zulu":` +
	`{"model":"claude-sonnet-5"}}}}`

func (s *surface) activeDocument(t *testing.T) string {
	t.Helper()
	revision, found, err := s.active(t.Context())
	if err != nil || !found {
		t.Fatalf("active revision: %v (found=%v)", err, found)
	}
	document, err := secrets.Open(s.cipher, revision.Payload)
	if err != nil {
		t.Fatalf("unseal: %v", err)
	}
	return string(document)
}

func (s *surface) do(t *testing.T, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// THE CALLER THE GUARD WOULD HAVE RESOLVED, attached the way it
	// attaches one: every route here is decided on a grant, so a request
	// carrying no principal is refused before it reaches the surface.
	//
	// FRESH IN BOTH STEP-UP WINDOWS, as the guard stamps every Tier A
	// token: presenting it is the proof, so a write here is decided on its
	// grant alone.
	caller := iam.Principal{
		ID: uuid.NewSHA1(auth.TokenNamespace, []byte("ops")), Login: iam.TokenLogin("ops"),
		Kind: iam.KindMachine, Stage: iam.StageActive, Grants: s.grants,
		ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour),
	}
	if s.caller != nil {
		caller = *s.caller
	}
	req = req.WithContext(iam.WithPrincipal(req.Context(), caller))
	res := httptest.NewRecorder()
	s.mux.ServeHTTP(res, req)
	return res
}

// seed stores a revision the way the node's own seeding does: sealed under
// the node's keyring, which is this surface's.
func (s *surface) seed(t *testing.T, doc string) string {
	t.Helper()
	return s.seedSealedUnder(t, doc, s.cipher)
}

// seedSealedUnder is seed for a revision sealed under a keyring the case
// names — one this surface does not hold, for a case about that.
func (s *surface) seedSealedUnder(t *testing.T, doc string, cipher secrets.Cipher) string {
	t.Helper()
	payload, err := secrets.Seal(cipher, companyJSON(t, doc))
	if err != nil {
		t.Fatal(err)
	}
	return s.seedPayload(t, payload)
}

// seedUnsealed stores a revision WITHOUT a seal, as a build from before the
// keyring was required wrote one into a node's own store. No writer this
// build has can produce it, which is why the case plants the bytes.
func (s *surface) seedUnsealed(t *testing.T, doc string) string {
	t.Helper()
	return s.seedPayload(t, companyJSON(t, doc))
}

// companyJSON is an authored document as the bytes a revision stores.
func companyJSON(t *testing.T, doc string) []byte {
	t.Helper()
	document, err := json.Marshal(companyFrom(t, doc))
	if err != nil {
		t.Fatal(err)
	}
	return document
}

// seedPayload stores payload, byte for byte, and points the fleet at it, as
// a write does: stored as history, then activated over whatever the pointer
// named.
func (s *surface) seedPayload(t *testing.T, payload []byte) string {
	t.Helper()
	revision := store.Revision{
		CreatedByKind: iam.ActorOperator,
		Source:        "test", CreatedBy: "operator", Summary: "seed",
		Payload: payload, CreatedAt: pinned,
	}
	id, err := s.configs.Insert(t.Context(), revision)
	if err != nil {
		t.Fatalf("seed: %v", err)
	}
	target, pointed, err := s.plane.Target(t.Context())
	if err != nil {
		t.Fatalf("seed: read the pointer: %v", err)
	}
	request := coord.ActivationRequest{
		RevisionID: id, Summary: revision.Summary, Payload: payload, At: pinned,
		Origin: coord.RevisionOrigin{
			Author: revision.CreatedBy, AuthorKind: revision.CreatedByKind,
			Source: revision.Source, CreatedAt: revision.CreatedAt,
		},
		Expect: target.RevisionID, ExpectAbsent: !pointed,
	}
	if _, err := s.plane.Activate(t.Context(), request); err != nil {
		t.Fatalf("seed: activate: %v", err)
	}
	return id
}

func decode(t *testing.T, res *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", res.Body, err)
	}
	return body
}

// --- reads -----------------------------------------------------------------

func TestAnUnconfiguredNodeSaysSoRatherThanFailing(t *testing.T) {
	t.Parallel()
	// A deployment before its first import has no configuration. Reporting
	// that as an error would make a working new install look broken on the
	// operator's first look at it.
	s := newSurface(t)
	res := s.do(t, http.MethodGet, "/config", "", nil)
	if res.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", res.Code)
	}
	if decode(t, res)["error"] != "no_active_revision" {
		t.Errorf("body = %s", res.Body)
	}
	// And the history is an empty list, not a 404: "nothing has happened"
	// is an answer, where "this endpoint does not exist" is not.
	list := s.do(t, http.MethodGet, "/config/revisions", "", nil)
	if list.Code != http.StatusOK {
		t.Fatalf("revisions got %d, want 200", list.Code)
	}
	if strings.TrimSpace(list.Body.String()) != "[]" {
		t.Errorf("revisions = %s, want an empty list", list.Body)
	}
}

func TestTheActiveConfigComesBackRedacted(t *testing.T) {
	t.Parallel()
	// This surface is guarded, and it still does not serve credentials:
	// a bearer token authorises reading the COMPANY, not extracting every
	// secret it holds into a browser's network log.
	s := newSurface(t)
	s.seed(t, companyDoc)

	res := s.do(t, http.MethodGet, "/config", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	body := res.Body.String()
	if strings.Contains(body, "sk-literal") || strings.Contains(body, signingSecret) {
		t.Errorf("the config surface served a credential: %s", body)
	}
	if !strings.Contains(body, "${ROTATED}") {
		t.Error("the reference was masked, so the document cannot be edited")
	}
	if !strings.Contains(body, "Acme") {
		t.Error("the company itself did not come back")
	}
}

// THE DOCUMENT A CALLER OUTSIDE THE GUARD READS IS MASKED TOO: the operate
// surface answers DocumentOf as it stands, with no route of its own to redact.
func TestTheDocumentOfIsRedacted(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t, companyDoc)

	company, revision, err := s.svc.DocumentOf(t.Context())
	if err != nil {
		t.Fatalf("DocumentOf: %v", err)
	}
	if revision.ID == "" {
		t.Error("DocumentOf named no revision")
	}
	raw, err := json.Marshal(company)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if strings.Contains(body, "sk-literal") || strings.Contains(body, signingSecret) {
		t.Errorf("DocumentOf answered a credential: %s", body)
	}
	if !strings.Contains(body, "${ROTATED}") {
		t.Error("the reference was masked, so the document cannot be read for what it names")
	}
}

func TestTheConfigCanBeReadAsYAML(t *testing.T) {
	t.Parallel()
	// YAML is the form an operator edits and the form every example is
	// written in. A surface that only spoke JSON would make "read it,
	// change a line, send it back" a format conversion.
	s := newSurface(t)
	s.seed(t, companyDoc)

	res := s.do(t, http.MethodGet, "/config?format=yaml", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("got %d", res.Code)
	}
	if got := res.Header().Get("Content-Type"); got != "application/yaml" {
		t.Errorf("content type = %q", got)
	}
	var document map[string]any
	if err := yaml.Unmarshal(res.Body.Bytes(), &document); err != nil {
		t.Fatalf("the body is not yaml: %v", err)
	}
	if document["name"] != "Acme" {
		t.Errorf("name = %v", document["name"])
	}
}

func TestTheHistoryIsMetadataOnly(t *testing.T) {
	t.Parallel()
	// A listing carrying every payload would move the whole history
	// through the process to render a table of summaries, and the
	// documents are the largest rows in the database.
	s := newSurface(t)
	s.seed(t, companyDoc)
	s.seed(t, strings.Replace(companyDoc, "name: Acme", "name: Acme Two", 1))

	res := s.do(t, http.MethodGet, "/config/revisions", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("got %d", res.Code)
	}
	var revisions []map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &revisions); err != nil {
		t.Fatal(err)
	}
	if len(revisions) != 2 {
		t.Fatalf("%d revisions, want 2", len(revisions))
	}
	if _, present := revisions[0]["payload"]; present {
		t.Error("the listing carries payloads")
	}
	// Newest first, and only one is active.
	if revisions[0]["is_active"] != true || revisions[1]["is_active"] != false {
		t.Errorf("active flags = %v, %v", revisions[0]["is_active"], revisions[1]["is_active"])
	}
	for _, field := range []string{"revision_id", "created_at", "created_by", "summary", "source"} {
		if _, present := revisions[0][field]; !present {
			t.Errorf("the listing omits %q, which is what an operator reads at 3am", field)
		}
	}
}

func TestPaginationIsClampedNotRefused(t *testing.T) {
	t.Parallel()
	// A caller asking for more than the ceiling has made no mistake worth a
	// 400 — they want everything. A page size nobody bounds is one tab
	// pulling the whole history through a process every other tab shares.
	s := newSurface(t)
	s.seed(t, companyDoc)
	if got := s.do(t, http.MethodGet, "/config/revisions?limit=100000", "", nil).Code; got != http.StatusOK {
		t.Errorf("an oversized limit got %d, want 200", got)
	}
	// A limit that is not a number IS a mistake: silently substituting a
	// default would hide a broken client.
	res := s.do(t, http.MethodGet, "/config/revisions?limit=lots", "", nil)
	if res.Code != http.StatusBadRequest {
		t.Errorf("a non-numeric limit got %d, want 400", res.Code)
	}
}

func TestOneRevisionComesBackWithItsPayload(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	id := s.seed(t, companyDoc)

	res := s.do(t, http.MethodGet, "/config/revisions/"+id, "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	body := decode(t, res)
	if body["revision_id"] != id {
		t.Errorf("revision_id = %v", body["revision_id"])
	}
	payload, ok := body["payload"].(map[string]any)
	if !ok {
		t.Fatalf("payload = %v", body["payload"])
	}
	if payload["name"] != "Acme" {
		t.Errorf("payload name = %v", payload["name"])
	}
	// Redacted here too: a historical revision's credentials are as much a
	// credential as the active one's.
	if strings.Contains(res.Body.String(), "sk-literal") {
		t.Error("a historical revision served a credential")
	}
}

func TestAnUnknownRevisionIsNotFound(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	for _, path := range []string{
		"/config/revisions/00000000-0000-0000-0000-000000000000",
		"/config/revisions/00000000-0000-0000-0000-000000000000/diff",
	} {
		if got := s.do(t, http.MethodGet, path, "", nil).Code; got != http.StatusNotFound {
			t.Errorf("%s got %d, want 404", path, got)
		}
	}
}

// --- diff ------------------------------------------------------------------

func TestADiffNamesWhatChanged(t *testing.T) {
	t.Parallel()
	// A LINE diff was the alternative and it is the wrong tool: the stored
	// form is JSON produced by marshalling a struct, so a re-ordered map
	// rewrites lines that mean nothing. What an operator asks is "what
	// changed about the company".
	s := newSurface(t)
	first := s.seed(t, serverDoc)
	grown := serverDoc + "  - {name: notion, command: notion-mcp}\n"
	s.seed(t, grown)

	res := s.do(t, http.MethodGet, "/config/revisions/"+first+"/diff?against=active", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	var body struct {
		From    string             `json:"from"`
		To      string             `json:"to"`
		Changes []configapi.Change `json:"changes"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.To != first {
		t.Errorf("to = %q, want the revision that was asked about", body.To)
	}
	var paths []string
	for _, change := range body.Changes {
		paths = append(paths, change.Path+":"+change.Kind)
	}
	// The active side has the extra server, and the target does not — so
	// from the target's point of view it is removed.
	if !strings.Contains(strings.Join(paths, " "), "mcp_servers[1]") {
		t.Errorf("the diff does not mention the server that differs: %v", paths)
	}
}

func TestADiffNeverCarriesEitherSecret(t *testing.T) {
	t.Parallel()
	// Comparing raw documents would put the OLD and the NEW value of a
	// rotated credential in one response — strictly worse than the read
	// this surface already refuses to serve.
	s := newSurface(t)
	first := s.seed(t, companyDoc)
	s.seed(t, strings.Replace(companyDoc, signingSecret, rotatedSigningSecret, 1))

	res := s.do(t, http.MethodGet, "/config/revisions/"+first+"/diff", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("got %d", res.Code)
	}
	body := res.Body.String()
	for _, secret := range []string{signingSecret, rotatedSigningSecret} {
		if strings.Contains(body, secret) {
			t.Errorf("the diff carries %q: %s", secret, body)
		}
	}
}

// --- writes ----------------------------------------------------------------

// A CONFIGURATION WRITE ANSWERS WHAT THE COMPANY DOES BESIDE THIS NODE'S TIER
// A: the person turning Gitlet on, on a fleet whose files bucket is the
// default object store, reads in the answer that applied it that every member
// holding the bucket will hold every pack — which neither document says alone.
//
// Mutation: drop the append of Options.TierWarnings from the write's
// warnings, and this goes red.
func TestAConfigWriteAnswersTheCrossTierWarnings(t *testing.T) {
	t.Parallel()
	b := config.DefaultBootstrap()
	b.Coordination = config.Coordination{Type: config.CoordinationEmbeddedKV}
	b.Stream.StoreDir = t.TempDir()
	b.Stream.Replicas = 3
	b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222,
		Peers: []string{"nats://b.example.com:6222", "nats://c.example.com:6222"}}
	s := newSurfaceWith(t, func(o *configapi.Options) {
		o.TierWarnings = func(c *config.Company) []config.Warning {
			return config.TierWarnings(&b, c)
		}
	})
	res := s.do(t, http.MethodPut, "/config", companyDoc+"code:\n  backend: gitlet\n",
		map[string]string{"X-Summary": "host our code"})
	if res.Code != http.StatusCreated {
		t.Fatalf("got %d, want 201: %s", res.Code, res.Body)
	}
	var answer struct {
		Warnings []config.Warning `json:"warnings"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode: %v (%s)", err, res.Body)
	}
	if !slices.ContainsFunc(answer.Warnings, func(w config.Warning) bool {
		return w.Kind == config.WarningAdvisory && w.Path == "store.objects.backend"
	}) {
		t.Fatalf("warnings = %+v, want the store.objects.backend advisory", answer.Warnings)
	}
}

func TestAWriteNeedsASummary(t *testing.T) {
	t.Parallel()
	// The history is what an operator reads at 3am to find the change that
	// broke something. A list of revisions with no summaries is a list of
	// uuids.
	s := newSurface(t)
	res := s.do(t, http.MethodPut, "/config", companyDoc, nil)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", res.Code)
	}
	if decode(t, res)["error"] != "summary_required" {
		t.Errorf("body = %s", res.Body)
	}
}

// EVERY REFUSAL HERE CARRIES THE SENTENCE ITS CODE HAS.
//
// `/config` is the surface the org builder's every save goes through, and it
// was the one whose refusals were hand-built `{"error": code}` objects: a
// screen rendering the envelope showed the org builder a code and nothing a
// person could act on. A refusal answered through internal/api/httpjson
// carries the code's own sentence, so the three shapes a save meets most —
// nothing configured, no summary, somebody else's change landed first —
// are asserted on the sentence as well as the code.
func TestEveryConfigRefusalCarriesItsSentence(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	check := func(what string, res *httptest.ResponseRecorder, status int, code httpjson.Code) {
		t.Helper()
		if res.Code != status {
			t.Fatalf("%s: got %d, want %d: %s", what, res.Code, status, res.Body)
		}
		body := decode(t, res)
		if body["error"] != string(code) {
			t.Errorf("%s: error = %v, want %s", what, body["error"], code)
		}
		if body["message"] != code.Message() {
			t.Errorf("%s: message = %v, want the code's own sentence", what, body["message"])
		}
	}
	check("a read before anything is configured", s.do(t, http.MethodGet, "/config", "", nil),
		http.StatusNotFound, httpjson.CodeNoActiveRevision)
	check("a write with no summary", s.do(t, http.MethodPut, "/config", companyDoc, nil),
		http.StatusBadRequest, httpjson.CodeSummaryRequired)

	base := s.seed(t, companyDoc)
	if got := s.do(t, http.MethodPut, "/config", strings.Replace(companyDoc, "Acme", "Theirs", 1),
		map[string]string{"X-Summary": "theirs"}).Code; got != http.StatusCreated {
		t.Fatalf("the first write got %d", got)
	}
	check("a write somebody else's beat", s.do(t, http.MethodPut, "/config",
		strings.Replace(companyDoc, "Acme", "Ours", 1),
		map[string]string{"X-Summary": "ours", "If-Match": base}),
		http.StatusPreconditionFailed, httpjson.CodeRevisionAdvanced)
}

func TestAWriteActivatesANewRevision(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	res := s.do(t, http.MethodPut, "/config", companyDoc,
		map[string]string{"X-Summary": "first import"})
	if res.Code != http.StatusCreated {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	body := decode(t, res)
	if body["revision_id"] == "" || body["epoch"] == nil {
		t.Fatalf("body = %s", res.Body)
	}
	// THE POINTER MOVED, which is what makes the write reach every node
	// rather than only the process that handled the request.
	target, found, err := s.plane.Target(t.Context())
	if err != nil || !found {
		t.Fatalf("target: found=%v err=%v", found, err)
	}
	if target.RevisionID != body["revision_id"] {
		t.Errorf("the pointer names %q, want the new revision", target.RevisionID)
	}
}

func TestAWriteIsAFullReplacement(t *testing.T) {
	t.Parallel()
	// Not a merge: a merge would make deleting a role impossible through
	// this surface, which is the one operation an operator most needs to
	// be sure of.
	s := newSurface(t)
	s.seed(t, companyDoc)
	shrunk := strings.Replace(companyDoc, "  - name: CTO\n    handle: cto\n    llm: zulu\n", "", 1)

	if got := s.do(t, http.MethodPut, "/config", shrunk,
		map[string]string{"X-Summary": "remove the CTO seat"}).Code; got != http.StatusCreated {
		t.Fatalf("got %d", got)
	}
	res := s.do(t, http.MethodGet, "/config", "", nil)
	if strings.Contains(res.Body.String(), "cto") {
		t.Errorf("the deleted seat survived a full replacement: %s", res.Body)
	}
}

func TestAMaskedDocumentCanBeSentBack(t *testing.T) {
	t.Parallel()
	// THE round trip, end to end over HTTP. Without it a reader who
	// fetched the config, changed one line and sent it back would replace
	// every credential in the company with the mask — silently, and only
	// discovered when each integration started failing to authenticate.
	s := newSurface(t)
	s.seed(t, companyDoc)

	fetched := s.do(t, http.MethodGet, "/config?format=yaml", "", nil)
	if fetched.Code != http.StatusOK {
		t.Fatalf("get: %d", fetched.Code)
	}
	edited := strings.Replace(fetched.Body.String(), "name: Acme", "name: Acme Renamed", 1)
	if !strings.Contains(edited, config.Redacted) {
		t.Fatal("the fetched document carried no mask, so this proves nothing")
	}

	written := s.do(t, http.MethodPut, "/config", edited,
		map[string]string{"X-Summary": "rename"})
	if written.Code != http.StatusCreated {
		t.Fatalf("put: %d — %s", written.Code, written.Body)
	}

	// The credentials came back, and the edit landed.
	stored, err := config.DecodeCompany([]byte(s.activeDocument(t)))
	if err != nil {
		t.Fatal(err)
	}
	if stored.Name != "Acme Renamed" {
		t.Errorf("name = %q", stored.Name)
	}
	if got := stored.Providers.LLM["zulu"].Auth.Token; got != "sk-literal" {
		t.Errorf("token = %q, want the one the previous revision held", got)
	}
	if got := stored.Integrations.Connections["desk"].Settings["key"]; got != signingSecret {
		t.Errorf("the desk's key = %q", got)
	}
}

func TestAnInvalidDocumentIsRefusedWithItsReason(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	broken := strings.Replace(companyDoc, "      model: claude-sonnet-5\n",
		"      harness: nonexistent\n      model: claude-sonnet-5\n", 1)
	res := s.do(t, http.MethodPut, "/config", broken,
		map[string]string{"X-Summary": "break it"})
	if res.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", res.Code)
	}
	body := decode(t, res)
	if body["error"] != "validation_error" {
		t.Fatalf("error = %v", body["error"])
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "nonexistent") {
		t.Errorf("the reason does not name the fault: %v", body["detail"])
	}
	// And nothing was stored, so a refused write leaves no trace.
	if _, found, _ := s.active(t.Context()); found {
		t.Error("a refused document was activated")
	}
}

func TestAnUnknownFieldIsRefusedAtTheDoor(t *testing.T) {
	t.Parallel()
	// The AUTHORED reader, which fails closed on a typo. That strictness
	// belongs here and not on the stored form: this is where a person's
	// document arrives, and a typo is a mistake to catch rather than a peer
	// running a newer build.
	s := newSurface(t)
	res := s.do(t, http.MethodPut, "/config", companyDoc+"\nnaem: typo\n",
		map[string]string{"X-Summary": "typo"})
	if res.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400", res.Code)
	}
	if decode(t, res)["error"] != "invalid_body" {
		t.Errorf("body = %s", res.Body)
	}
}

func TestConcurrentEditorsAreToldRatherThanOverwritten(t *testing.T) {
	t.Parallel()
	// Two operators editing one company through a full-document PUT is a
	// last-writer-wins race that silently discards the other's change.
	s := newSurface(t)
	base := s.seed(t, companyDoc)

	// Somebody else writes first.
	if got := s.do(t, http.MethodPut, "/config", strings.Replace(companyDoc, "Acme", "Theirs", 1),
		map[string]string{"X-Summary": "theirs"}).Code; got != http.StatusCreated {
		t.Fatalf("the first write got %d", got)
	}
	// Ours was based on the revision they replaced.
	res := s.do(t, http.MethodPut, "/config", strings.Replace(companyDoc, "Acme", "Ours", 1),
		map[string]string{"X-Summary": "ours", "If-Match": base})
	if res.Code != http.StatusPreconditionFailed {
		t.Fatalf("got %d, want 412: the revision If-Match named is not the active one", res.Code)
	}
	body := decode(t, res)
	if body["error"] != "revision_advanced" {
		t.Errorf("error = %v", body["error"])
	}
	if body["current_revision_id"] == base || body["current_revision_id"] == nil {
		t.Errorf("the answer does not name the revision to re-read: %v", body)
	}
}

func TestAMatchingPreconditionWrites(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	base := s.seed(t, companyDoc)
	res := s.do(t, http.MethodPut, "/config", strings.Replace(companyDoc, "Acme", "Ours", 1),
		map[string]string{"X-Summary": "ours", "If-Match": base})
	if res.Code != http.StatusCreated {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
}

func TestAPreconditionAgainstNothingIsRefused(t *testing.T) {
	t.Parallel()
	// If-Match names a revision to match, and there is none. Accepting it
	// would let a client believe it had won a race that was never run.
	s := newSurface(t)
	res := s.do(t, http.MethodPut, "/config", companyDoc,
		map[string]string{"X-Summary": "first", "If-Match": "some-revision"})
	if res.Code != http.StatusPreconditionFailed {
		t.Fatalf("got %d, want 412", res.Code)
	}
}

// --- revert ----------------------------------------------------------------

func TestARevertIsANewRevision(t *testing.T) {
	t.Parallel()
	// Never a pointer moved backwards. The history stays append-only, so
	// "we reverted at 04:12" is a fact somebody can find later — and the
	// epoch keeps advancing, which is what makes every node reconcile.
	s := newSurface(t)
	first := s.seed(t, companyDoc)
	s.seed(t, strings.Replace(companyDoc, "name: Acme", "name: Acme Broken", 1))

	res := s.do(t, http.MethodPost, "/config/revisions/"+first+"/revert", "", nil)
	if res.Code != http.StatusCreated {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	reverted := decode(t, res)["revision_id"]
	if reverted == first {
		t.Fatal("the revert reused the old revision instead of writing a new one")
	}
	active := s.do(t, http.MethodGet, "/config", "", nil)
	if !strings.Contains(active.Body.String(), `"Acme"`) {
		t.Errorf("the reverted company is not active: %s", active.Body)
	}
	revisions := s.do(t, http.MethodGet, "/config/revisions", "", nil)
	var all []map[string]any
	if err := json.Unmarshal(revisions.Body.Bytes(), &all); err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("%d revisions, want the two originals plus the revert", len(all))
	}
}

func TestRevertingToAnUnreadableRevisionIsRefused(t *testing.T) {
	t.Parallel()
	// Activating a document every node will fail to read is worse than
	// refusing, and finding out now is the point.
	s := newSurface(t)
	// Sealed under a keyring this surface does not have.
	sealedID := s.seedSealedUnder(t, companyDoc, testCipher(t))

	res := s.do(t, http.MethodPost, "/config/revisions/"+sealedID+"/revert", "", nil)
	refusedUnreadable(t, res, httpjson.CodeUnreadableRevision, sealedID, "secrets.keys")
}

// refusedUnreadable asserts the refusal a revision this node cannot open is
// answered with: 409, the code its cause names, the revision, the code's own
// sentence as the message and a hint carrying remedy.
func refusedUnreadable(t *testing.T, res *httptest.ResponseRecorder,
	code httpjson.Code, revision, remedy string) map[string]any {
	t.Helper()
	if res.Code != http.StatusConflict {
		t.Fatalf("got %d, want 409: %s", res.Code, res.Body)
	}
	body := decode(t, res)
	if body["error"] != string(code) {
		t.Errorf("error = %v, want %s", body["error"], code)
	}
	if body["message"] != code.Message() {
		t.Errorf("message = %q, want the %s sentence", body["message"], code)
	}
	if body["revision_id"] != revision {
		t.Errorf("revision_id = %v, want %s", body["revision_id"], revision)
	}
	if hint, _ := body["hint"].(string); !strings.Contains(hint, remedy) {
		t.Errorf("hint = %q, want it to name %q", hint, remedy)
	}
	return body
}

// A REVISION STORED WITHOUT A SEAL IS REFUSED BY EVERY READER, naming the
// import that brings its document back sealed.
//
// A node reads only sealed revisions — a plaintext one could have been written
// by anything that reached the store — so it is neither shown nor applied. It
// has its own code rather than the key's, whose message would tell the caller
// to put back a key that was never involved.
//
// Mutation: answer it under the key's code and the message names a key.
func TestAnUnsealedRevisionIsRefusedNamingTheImport(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	plainID := s.seedUnsealed(t, companyDoc)

	for _, req := range []struct{ method, path, body string }{
		{http.MethodGet, "/config", ""},
		{http.MethodGet, "/config/references", ""},
		{http.MethodGet, "/config/revisions/" + plainID, ""},
		{http.MethodPost, "/config/reload", ""},
	} {
		t.Run(req.method+" "+req.path+" while active", func(t *testing.T) {
			res := s.do(t, req.method, req.path, req.body, nil)
			refusedUnreadable(t, res, httpjson.CodeUnsealedRevision, plainID,
				"crewlet config import")
		})
	}

	s.seed(t, companyDoc)
	for _, req := range []struct{ method, path string }{
		{http.MethodGet, "/config/revisions/" + plainID},
		{http.MethodGet, "/config/revisions/" + plainID + "/diff?against=active"},
		{http.MethodPost, "/config/revisions/" + plainID + "/revert"},
	} {
		t.Run(req.method+" "+req.path+" once superseded", func(t *testing.T) {
			res := s.do(t, req.method, req.path, "", nil)
			refusedUnreadable(t, res, httpjson.CodeUnsealedRevision, plainID,
				"crewlet config import")
		})
	}
	// And the sealed revision that superseded it is served.
	if res := s.do(t, http.MethodGet, "/config", "", nil); res.Code != http.StatusOK {
		t.Errorf("GET /config over a sealed active revision = %d: %s", res.Code, res.Body)
	}
}

func TestASealedStoreRoundTripsThroughTheSurface(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	if got := s.do(t, http.MethodPut, "/config", companyDoc,
		map[string]string{"X-Summary": "sealed import"}).Code; got != http.StatusCreated {
		t.Fatalf("put: %d", got)
	}
	// Stored sealed...
	active, found, err := s.active(t.Context())
	if err != nil || !found {
		t.Fatal(err)
	}
	if !secrets.Sealed(active.Payload) {
		t.Fatal("the revision was stored in plaintext")
	}
	// ...and read back through the surface.
	res := s.do(t, http.MethodGet, "/config", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("get: %d", res.Code)
	}
	if !strings.Contains(res.Body.String(), "Acme") {
		t.Errorf("the sealed config did not come back: %s", res.Body)
	}
}

func TestABodyOverTheCapIsRefused(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	huge := companyDoc + "\n# " + strings.Repeat("x", configapi.MaxBodyBytes)
	res := s.do(t, http.MethodPut, "/config", huge, map[string]string{"X-Summary": "big"})
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413", res.Code)
	}
}

func key(t *testing.T) []byte {
	t.Helper()
	material, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return material
}

// --- the paths that only open when something else is broken ----------------

func TestAStoreThatCannotBeReadIsNotBlamedOnTheCaller(t *testing.T) {
	t.Parallel()
	// 500, not 404: "there is no revision" and "I could not look" are
	// opposite facts, and answering the second as the first would make a
	// database outage read as a company nobody had configured.
	//
	// The REASON stays in the log. A store error can carry a database path
	// or a driver's own message, and this surface is one an operator
	// reaches from a browser.
	s := newSurface(t)
	id := s.seed(t, companyDoc)
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/config", "/config/revisions", "/config/revisions/" + id,
		"/config/revisions/" + id + "/diff",
	} {
		res := s.do(t, http.MethodGet, path, "", nil)
		if res.Code != http.StatusInternalServerError {
			t.Errorf("%s got %d, want 500", path, res.Code)
		}
		// The reason stays in the log: a store error can carry a
		// database path or a driver's own message, and this surface is
		// one an operator reaches from a browser.
		if got := decode(t, res)["error"]; got != "internal_error" {
			t.Errorf("%s answered %v, want an opaque internal_error", path, got)
		}
	}
	write := s.do(t, http.MethodPut, "/config", companyDoc,
		map[string]string{"X-Summary": "while the store is down"})
	if write.Code != http.StatusInternalServerError {
		t.Errorf("a write against a closed store got %d, want 500", write.Code)
	}
}

func TestADiffAgainstANamedRevision(t *testing.T) {
	t.Parallel()
	// The default is the active revision, which answers "what would change
	// if I reverted to this". Naming both sides answers "what happened
	// between these two", which is the question after an incident.
	s := newSurface(t)
	first := s.seed(t, companyDoc)
	second := s.seed(t, strings.Replace(companyDoc, "name: Acme", "name: Acme Two", 1))

	res := s.do(t, http.MethodGet, "/config/revisions/"+second+"/diff?against="+first, "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	var body struct {
		From, To string
		Changes  []configapi.Change
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.From != first || body.To != second {
		t.Errorf("from/to = %s/%s, want %s/%s", body.From, body.To, first, second)
	}
	if len(body.Changes) != 1 || body.Changes[0].Path != "name" {
		t.Fatalf("changes = %+v, want the one field that differs", body.Changes)
	}
	if body.Changes[0].From != "Acme" || body.Changes[0].To != "Acme Two" {
		t.Errorf("change = %+v", body.Changes[0])
	}
}

func TestADiffAgainstSomethingMissingSaysWhichSide(t *testing.T) {
	t.Parallel()
	// "the revision you asked about" and "the one you asked to compare it
	// with" are different mistakes, and a single not_found makes the caller
	// check both.
	s := newSurface(t)
	id := s.seed(t, companyDoc)
	res := s.do(t, http.MethodGet, "/config/revisions/"+id+"/diff?against=nope", "", nil)
	if res.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", res.Code)
	}
	if decode(t, res)["error"] != "against_not_found" {
		t.Errorf("body = %s", res.Body)
	}
}

// AND IT SAYS SO WHEN ONE ID CONTAINS THE OTHER, which the version this
// replaces could not.
//
// The side used to be guessed by substring-matching the error's TEXT against
// the request's path value, so an `against` that merely contains the target's
// id reported the TARGET as missing — a revision that exists — and sent the
// operator to check the one thing that was fine. `against` is unvalidated, so
// producing the pair takes nothing but a typo on the end of a real id.
func TestADiffNamesTheMissingSideEvenWhenOneIDContainsTheOther(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	id := s.seed(t, companyDoc)

	res := s.do(t, http.MethodGet,
		"/config/revisions/"+id+"/diff?against="+id+"-typo", "", nil)
	if res.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", res.Code)
	}
	if got := decode(t, res)["error"]; got != "against_not_found" {
		t.Errorf("error = %v, want against_not_found: the revision in the path "+
			"exists and the one named by ?against does not", got)
	}
}

// And the other direction still reports the target, so the case above is the
// side being READ rather than the answer having flipped.
func TestADiffOfAMissingRevisionSaysSo(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	id := s.seed(t, companyDoc)

	res := s.do(t, http.MethodGet, "/config/revisions/nope/diff?against="+id, "", nil)
	if res.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", res.Code)
	}
	if got := decode(t, res)["error"]; got != "not_found" {
		t.Errorf("error = %v, want not_found", got)
	}
}

func TestADiffAgainstTheActiveOfAnUnconfiguredNode(t *testing.T) {
	t.Parallel()
	// There is no active revision to compare against, which is a different
	// answer from "the revision you named does not exist".
	//
	// A revision in this node's history that no pointer named and no tick
	// opened is what a node looks like before its first import: there is a
	// revision to diff, and no company to diff it against.
	s := newSurface(t)
	payload, err := secrets.Seal(s.cipher, companyJSON(t, companyDoc))
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.configs.Insert(t.Context(), store.Revision{
		CreatedByKind: iam.ActorOperator, Source: "test", CreatedBy: "operator",
		Summary: "stored", Payload: payload, CreatedAt: pinned,
	})
	if err != nil {
		t.Fatal(err)
	}
	res := s.do(t, http.MethodGet, "/config/revisions/"+id+"/diff", "", nil)
	if res.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", res.Code)
	}
	if decode(t, res)["error"] != "no_active_revision" {
		t.Errorf("body = %s", res.Body)
	}
}

func TestAMaskWithNothingToResolveItFromIsRefusedRatherThanStored(t *testing.T) {
	t.Parallel()
	// The end of the round-trip story. A caller who fetched the config and
	// renamed a provider entry sent its masks back under a key the previous
	// revision never held, so there is nothing to resolve them from — and
	// this surface refuses rather than storing the literal "__redacted__" as
	// a credential, which would fail at the first provider call with an
	// error naming nothing about where it came from.
	s := newSurface(t)
	s.seed(t, companyDoc)

	fetched := s.do(t, http.MethodGet, "/config", "", nil)
	document := decode(t, fetched)
	providers, _ := document["providers"].(map[string]any)
	llm, _ := providers["llm"].(map[string]any)
	zulu, _ := llm["zulu"].(map[string]any)
	auth, _ := zulu["auth"].(map[string]any)
	if auth["token"] != config.Redacted {
		t.Fatalf("the fetched document carried no mask to move: %v", zulu)
	}
	delete(llm, "zulu")
	llm["yankee"] = zulu

	edited, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	res := s.do(t, http.MethodPut, "/config", string(edited),
		map[string]string{"X-Summary": "rename the provider"})
	if res.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400 — a mask that could not be resolved was stored: %s",
			res.Code, res.Body)
	}
	body := decode(t, res)
	if body["error"] != "validation_error" {
		t.Fatalf("error = %v (%s)", body["error"], res.Body)
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "redaction marker") {
		t.Errorf("the reason does not explain what happened: %v", body["detail"])
	}
}

// --- the summary body key -------------------------------------------------- //

// THE BODY IS OFTEN THE ONLY THING A CALLER CONTROLS. A form post, a
// `curl -d @file`, a fetch behind a proxy that strips unknown headers — all of
// them can put a key in a document and none can necessarily add a header.
func TestASummaryInTheBodyIsAcceptedInsteadOfTheHeader(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	res := s.do(t, http.MethodPut, "/config",
		"_summary: imported from the body\n"+companyDoc, nil)
	if res.Code != http.StatusCreated {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	// AND IT REACHES THE HISTORY, which is the whole point of requiring it.
	if got := s.do(t, http.MethodGet, "/config/revisions", "", nil).Body.String(); !strings.Contains(got, "imported from the body") {
		t.Errorf("the summary did not reach the revision history: %s", got)
	}
}

// THE KEY IS REMOVED, NOT IGNORED. Tier B's parser refuses unknown fields
// deliberately, so a `_summary` left in the document would be rejected by name
// — actively hostile rather than merely unused.
func TestTheSummaryKeyIsStrippedBeforeTheDocumentIsParsed(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	res := s.do(t, http.MethodPut, "/config",
		"_summary: with a header too\n"+companyDoc,
		map[string]string{"X-Summary": "the header wins"})
	if res.Code != http.StatusCreated {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	// THE HEADER WINS when both are present: it is the more explicit
	// channel, and a `_summary` can survive in a document somebody keeps in
	// version control long after it stopped describing the write.
	got := s.do(t, http.MethodGet, "/config/revisions", "", nil).Body.String()
	if !strings.Contains(got, "the header wins") {
		t.Errorf("the header did not win: %s", got)
	}
	if strings.Contains(got, "with a header too") {
		t.Errorf("the body key won over the header: %s", got)
	}
}

// NEITHER CHANNEL IS STILL A REFUSAL, and the hint names both.
func TestAWriteWithNoSummaryAtAllNamesBothChannels(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	res := s.do(t, http.MethodPut, "/config", companyDoc, nil)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	body := decode(t, res)
	if body["error"] != "summary_required" {
		t.Fatalf("body = %s", res.Body)
	}
	hint, _ := body["hint"].(string)
	if !strings.Contains(hint, "X-Summary") || !strings.Contains(hint, "_summary") {
		t.Errorf("the hint names only one channel: %q", hint)
	}
}

// A `_summary` THAT IS NOT A STRING is a body problem, named as one.
func TestANonStringSummaryKeyIsRefusedAsABodyProblem(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	res := s.do(t, http.MethodPut, "/config",
		"_summary:\n  nested: true\n"+companyDoc, nil)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	if decode(t, res)["error"] != "invalid_body" {
		t.Errorf("body = %s", res.Body)
	}
}

// A DOCUMENT WITHOUT THE KEY IS PASSED THROUGH UNTOUCHED, so the parser's
// errors keep naming the lines the caller wrote.
func TestADocumentWithNoSummaryKeyKeepsItsLineNumbers(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	// Line 3 of the body is the bad one.
	bad := "name: Acme\nnotification_coalesce_max_batch: 3\nnonsense: true\n"
	res := s.do(t, http.MethodPut, "/config", bad,
		map[string]string{"X-Summary": "break it"})
	if res.Code != http.StatusBadRequest {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	detail, _ := decode(t, res)["detail"].(string)
	if !strings.Contains(detail, "line 3") {
		t.Errorf("the error does not name line 3: %q", detail)
	}
}

// AND A DOCUMENT CARRYING THE KEY KEEPS ITS LINE NUMBERS TOO.
//
// Lifting `_summary` out used to hand the reader the body encoded again, and
// that renumbers it: a YAML body opening with its summary, a blank line and a
// comment had a typo on line 6 reported on line 2. The reader takes the
// document as it was parsed from what the caller sent, so a failure names the
// line in their file, on every route that reads a body.
func TestADocumentCarryingTheSummaryKeyKeepsItsLineNumbers(t *testing.T) {
	t.Parallel()
	const opening = "_summary: break it\n\n# the company\n"
	for _, tc := range []struct {
		name, method, path, body string
		seeded                   bool
		line                     int
	}{
		{"a put", http.MethodPut, "/config",
			opening + "name: Acme\nnotification_coalesce_max_batch: 3\nnonsense: true\n", false, 6},
		{"a patch", http.MethodPatch, "/config",
			opening + "mission: checked\nnonsense: true\n", true, 5},
		{"an entity", http.MethodPut, "/config/llm-providers/zulu",
			opening + "harness: claude-code\nmodel: claude-sonnet-5\nrun_in: direct\nmodell: haiku\n", true, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			if tc.seeded {
				s.seed(t, companyDoc)
			}
			res := s.do(t, tc.method, tc.path, tc.body, nil)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("got %d: %s", res.Code, res.Body)
			}
			problems := problemsOf(t, res)
			if len(problems) != 1 || problems[0].Line != tc.line {
				t.Errorf("problems = %+v, want one on line %d, where the body has it", problems, tc.line)
			}
			detail, _ := decode(t, res)["detail"].(string)
			if want := "(line " + strconv.Itoa(tc.line) + ")"; !strings.Contains(detail, want) {
				t.Errorf("the detail %q does not name %s", detail, want)
			}
		})
	}
}

// A STORE, A PLANE, A KEYRING AND THE NODE'S NAME ARE REQUIRED, and a missing
// one is refused by name.
//
// The engine beside every API holds all of them, so a nil is a wiring mistake
// a narrower surface (every write answering 503) would hide. The keyring most
// of all: without one, revisions were stored in plaintext and no node applied
// them. THE NODE'S NAME: an unknown-outcome answer sends the caller to diff or
// revert on this node, by a name an empty one is not. THE CREDENTIAL STORE: an
// MCP server's removal deletes the values only it read. The control is the
// same options with all of them: built.
//
// Mutation: drop any one refusal and its row builds a surface.
func TestNewRefusesAMissingStorePlaneOrKeyring(t *testing.T) {
	t.Parallel()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "c.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	fleet, cipher := coordmemory.NewFleet(), testCipher(t)

	nobody := func(context.Context, func(string) bool) (
		map[string]configapi.SeatHolder, error) {

		return nil, nil
	}
	vault, oauth := fleetsecrets.New(fleet, cipher), &fakeGrants{}
	clk := fleettime.New(nil, nil)
	for field, opts := range map[string]configapi.Options{
		"Store":   {Clock: clk, Plane: fleet, Cipher: cipher, Holders: nobody, Node: thisNode, Secrets: vault, Grants: oauth, Statuses: fleet},
		"Plane":   {Clock: clk, Store: db, Cipher: cipher, Holders: nobody, Node: thisNode, Secrets: vault, Grants: oauth, Statuses: fleet},
		"Cipher":  {Clock: clk, Store: db, Plane: fleet, Holders: nobody, Node: thisNode, Secrets: vault, Grants: oauth, Statuses: fleet},
		"Holders": {Clock: clk, Store: db, Plane: fleet, Cipher: cipher, Node: thisNode, Secrets: vault, Grants: oauth, Statuses: fleet},
		"Node": {Clock: clk, Store: db, Plane: fleet, Cipher: cipher, Holders: nobody, Node: " ", Secrets: vault,
			Grants: oauth, Statuses: fleet},
		"Secrets": {Clock: clk, Store: db, Plane: fleet, Cipher: cipher, Holders: nobody, Node: thisNode, Grants: oauth, Statuses: fleet},
		"Grants":  {Clock: clk, Store: db, Plane: fleet, Cipher: cipher, Holders: nobody, Node: thisNode, Secrets: vault, Statuses: fleet},
		"Statuses": {Clock: clk, Store: db, Plane: fleet, Cipher: cipher, Holders: nobody, Node: thisNode, Secrets: vault,
			Grants: oauth},
		"Clock": {Store: db, Plane: fleet, Cipher: cipher, Holders: nobody, Node: thisNode, Secrets: vault,
			Grants: oauth, Statuses: fleet},
	} {
		svc, err := configapi.New(opts)
		if err == nil {
			t.Errorf("no %s built a config surface: %v", field, svc)
			continue
		}
		if !strings.Contains(err.Error(), "Options."+field) {
			t.Errorf("the refusal does not name Options.%s: %v", field, err)
		}
	}
	if _, err := configapi.New(configapi.Options{Clock: clk, Store: db, Plane: fleet,
		Cipher: cipher, Holders: nobody, Node: thisNode, Secrets: vault, Grants: oauth, Statuses: fleet}); err != nil {
		t.Errorf("a store, a plane, a keyring, a directory, a node and a credential "+
			"store were refused: %v", err)
	}
}

// The nudge. Every node has to hear an activation, so it is published — and it
// is deliberately thin, because a node acts by re-reading the pointer. Until
// this the event type was registered with a topic and nothing anywhere
// constructed it, so the "lands in milliseconds" the control-plane docs
// promise was a poll interval in every deployment.
func TestAWritePublishesTheActivationNudge(t *testing.T) {
	t.Parallel()
	pub := &nudgeRecorder{}
	s := newSurfaceWith(t, func(o *configapi.Options) { o.Queue = pub })

	res := s.do(t, http.MethodPut, "/config", companyDoc,
		map[string]string{"X-Summary": "raise the cap"})
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", res.Code, res.Body)
	}

	if len(pub.sent) != 1 {
		t.Fatalf("published %d events, want the one nudge (topics %v)", len(pub.sent), pub.topics)
	}
	if pub.topics[0] != topics.ConfigRevisionActivated {
		t.Errorf("topic = %q, want %q", pub.topics[0], topics.ConfigRevisionActivated)
	}
	payload, ok := pub.sent[0].Data.(*types.ConfigRevisionActivated)
	if !ok {
		t.Fatalf("payload is %T", pub.sent[0].Data)
	}
	active, _, err := s.active(t.Context())
	if err != nil {
		t.Fatalf("Active: %v", err)
	}
	if payload.RevisionID != active.ID {
		t.Errorf("nudge names revision %q, want the one just activated %q",
			payload.RevisionID, active.ID)
	}
	if payload.RevisionSummary != "raise the cap" {
		t.Errorf("summary = %q — an operator reading the feed wants to know WHAT changed",
			payload.RevisionSummary)
	}
}

// A REVISION NAMES ITS AUTHOR BESIDE THE CREDENTIAL, on the row, in the
// listing, on the fleet's pointer and in the nudge.
//
// `created_by` held one name and it was the credential: a person writing
// through their own machine token was recorded as `pat:<id>`, and the token's
// row — the only thing that says whose it was — is swept a week after it
// lapses, while a revision is kept for ever. The pointer is what every OTHER
// node records the revision from, so a pointer without the author left every
// node but this one naming `peer`. Mutation: record the credential as the
// author (the old conversion) and the first check fails; drop the author from
// the activation request and the pointer's does.
func TestARevisionNamesItsAuthorBesideTheCredential(t *testing.T) {
	t.Parallel()
	const pat = "pat:0192f00d-0000-7000-8000-00000000000a"
	for name, tc := range map[string]struct {
		caller *iam.Principal
		want   iam.Actor
	}{
		"a person through their own machine token": {
			caller: &iam.Principal{
				ID: uuid.New(), Login: "jane.doe", Kind: iam.KindPerson,
				Stage: iam.StageActive, Grants: iam.AllGrants, Via: pat,
				ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour),
			},
			want: iam.Actor{Name: "jane.doe", Kind: iam.ActorOperator, OperatorID: pat},
		},
		"a Tier A token, whose login is its credential": {
			want: iam.Actor{Name: "token:ops", Kind: iam.ActorOperator,
				OperatorID: "token:ops"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pub := &nudgeRecorder{}
			s := newSurfaceWith(t, func(o *configapi.Options) { o.Queue = pub })
			s.caller = tc.caller
			res := s.do(t, http.MethodPut, "/config", companyDoc,
				map[string]string{"X-Summary": "raise the cap"})
			if res.Code != http.StatusCreated {
				t.Fatalf("status = %d, want 201 (body %s)", res.Code, res.Body)
			}

			active, _, err := s.active(t.Context())
			if err != nil {
				t.Fatalf("Active: %v", err)
			}
			if got := (iam.Actor{Name: active.CreatedBy,
				Kind:       active.CreatedByKind,
				OperatorID: active.OperatorID}); got != tc.want {
				t.Errorf("the revision records %+v, want %+v", got, tc.want)
			}

			listing := s.do(t, http.MethodGet, "/config/revisions", "", nil)
			var revisions []map[string]any
			if err := json.Unmarshal(listing.Body.Bytes(), &revisions); err != nil {
				t.Fatal(err)
			}
			if len(revisions) == 0 || revisions[0]["created_by"] != tc.want.Name ||
				revisions[0]["created_by_kind"] != string(tc.want.Kind) ||
				revisions[0]["operator_id"] != tc.want.OperatorID {
				t.Errorf("the listing answers %v, want %+v", revisions, tc.want)
			}

			target, _, err := s.plane.Target(t.Context())
			if err != nil {
				t.Fatalf("Target: %v", err)
			}
			if origin := target.Origin; origin.Author != tc.want.Name ||
				origin.AuthorKind != tc.want.Kind ||
				origin.OperatorID != tc.want.OperatorID ||
				origin.Source != "api" || !origin.CreatedAt.Equal(pinned) {
				t.Errorf("the fleet's pointer carries origin %+v, want %+v from "+
					"api at %v — every other node records the revision from it",
					origin, tc.want, pinned)
			}

			if len(pub.sent) != 1 {
				t.Fatalf("published %d events, want the one nudge", len(pub.sent))
			}
			nudge, _ := pub.sent[0].Data.(*types.ConfigRevisionActivated)
			if nudge == nil || nudge.CreatedBy != tc.want.Name ||
				nudge.CreatedByKind != string(tc.want.Kind) ||
				nudge.OperatorID != tc.want.OperatorID {
				t.Errorf("the nudge carries %+v, want %+v", nudge, tc.want)
			}
		})
	}
}

// A queue that is not there costs a poll interval, never a revision: the
// pointer is the authoritative path and the write must land regardless.
func TestAWriteWithoutAQueueStillActivates(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	res := s.do(t, http.MethodPut, "/config", companyDoc,
		map[string]string{"X-Summary": "first import"})
	if res.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", res.Code, res.Body)
	}
	if _, found, err := s.plane.Target(t.Context()); err != nil || !found {
		t.Errorf("the pointer did not move without a queue (found=%v err=%v)", found, err)
	}
}

// nudgeRecorder captures what the surface published.
type nudgeRecorder struct {
	topics []string
	sent   []*events.Event
}

func (n *nudgeRecorder) Publish(_ context.Context, topic string, ev *events.Event) error {
	n.topics = append(n.topics, topic)
	n.sent = append(n.sent, ev)
	return nil
}

// THE READ CARRIES THE TOKEN THE WRITE NEEDS.
//
// `If-Match` was supported long before anything emitted a validator, so the
// only way to learn the revision id a conditional write takes was to read a
// DIFFERENT resource — /config/revisions. A conditional request whose
// precondition cannot be discovered from the representation it guards is a
// feature nobody can use correctly. RFC 9110 §8.8.3.
func TestTheDocumentReadCarriesAnEntityTag(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t, companyDoc)

	res := s.do(t, http.MethodGet, "/config", "", nil)
	tag := res.Header().Get("ETag")
	if tag == "" {
		t.Fatal("GET /config carries no ETag, so If-Match cannot be discovered from it")
	}
	if !strings.HasPrefix(tag, `"`) || !strings.HasSuffix(tag, `"`) {
		t.Errorf("ETag %s is not quoted, which RFC 9110 §8.8.3 requires", tag)
	}
	// AND IT IS ACCEPTED BACK. A tag a caller cannot return is decoration.
	put := s.do(t, http.MethodPut, "/config", s.activeDocument(t),
		map[string]string{"X-Summary": "conditional write", "If-Match": tag})
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT with the tag the read gave = %d, want 201: %s",
			put.Code, put.Body.String())
	}
	// Once the document changes the tag moves, and the stale one is refused.
	patchOnly(t, s, `{"mission": "somebody else's"}`, summaryHeader)
	stale := s.do(t, http.MethodPut, "/config", s.activeDocument(t),
		map[string]string{"X-Summary": "stale write", "If-Match": tag})
	if stale.Code != http.StatusPreconditionFailed {
		t.Errorf("PUT with a superseded tag = %d, want 412", stale.Code)
	}
}

// AN UNCHANGED DOCUMENT IS NOT RE-SENT. RFC 9110 §13.1.2.
func TestAnUnchangedDocumentAnswers304(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t, companyDoc)

	first := s.do(t, http.MethodGet, "/config", "", nil)
	again := s.do(t, http.MethodGet, "/config", "",
		map[string]string{"If-None-Match": first.Header().Get("ETag")})
	if again.Code != http.StatusNotModified {
		t.Fatalf("GET with the tag it just gave = %d, want 304", again.Code)
	}
	if again.Body.Len() != 0 {
		t.Errorf("a 304 carried a body of %d bytes", again.Body.Len())
	}
}

// THE PRECONDITIONS MEAN WHAT RFC 9110 §13.1 SAYS THEY MEAN.
//
// `If-Match: *` answered 409 — it was compared to the revision id as a
// literal, so the wildcard could never equal it — when the spec makes it
// "any current representation", the ordinary way to say "only if something is
// there". `If-None-Match: *` is the reverse, and the only create-only
// precondition: every other If-Match value is an entity-tag, whatever word it
// happens to be, and one no revision carries matches nothing, configured or
// not. A condition that is false is 412 (§13.1.1) whichever it is: an
// entity-tag the active revision does not carry was answered 409, the status
// of a race the request never stated a condition about.
func TestThePreconditionsFollowTheSpec(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, header, value string
		configured          bool
		want                int
		code                string
	}{
		{"a wildcard matches a configured node", "If-Match", "*", true, http.StatusCreated, ""},
		{"a wildcard refuses an unconfigured one", "If-Match", "*", false, http.StatusPreconditionFailed, "no_active_revision"},
		{"if-none-match:* is create-only", "If-None-Match", "*", false, http.StatusCreated, ""},
		{"if-none-match:* refuses an existing document", "If-None-Match", "*", true, http.StatusPreconditionFailed, "already_configured"},
		{"a word is an entity-tag an unconfigured node cannot match", "If-Match", "none", false, http.StatusPreconditionFailed, "no_active_revision"},
		{"a word is an entity-tag a configured node does not carry", "If-Match", "none", true, http.StatusPreconditionFailed, "revision_advanced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			body := companyJSONDoc
			if tc.configured {
				s.seed(t, companyDoc)
				body = s.activeDocument(t)
			}
			res := s.do(t, http.MethodPut, "/config", body,
				map[string]string{"X-Summary": "precondition", tc.header: tc.value})
			if res.Code != tc.want {
				t.Fatalf("%s: %s = %d, want %d: %s",
					tc.name, tc.header+": "+tc.value, res.Code, tc.want, res.Body.String())
			}
			if tc.code != "" {
				if got := decode(t, res)["error"]; got != tc.code {
					t.Errorf("%s: error = %v, want %s", tc.name, got, tc.code)
				}
			}
		})
	}
}

// IF-MATCH BESIDE IF-NONE-MATCH IS REFUSED, as an entity write refuses the
// pair: the two ask opposite things of one company, and answering either alone
// judged a condition the caller stated as though it had not been sent, so a
// stale If-Match beside `If-None-Match: *` was never refused.
func TestIfMatchBesideIfNoneMatchIsRefused(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			s.seed(t, companyDoc)
			body := s.activeDocument(t)
			if method == http.MethodPatch {
				body = `{"mission": "mine"}`
			}
			res := s.do(t, method, "/config", body, map[string]string{
				"X-Summary": "both", "If-Match": `"stale"`, "If-None-Match": "*",
			})
			if res.Code != http.StatusBadRequest || decode(t, res)["error"] != "conflicting_preconditions" {
				t.Errorf("%s /config with both = %d %s, want 400 conflicting_preconditions",
					method, res.Code, res.Body.String())
			}
		})
	}
}

// A PATCH FORMAT THIS RESOURCE DOES NOT SPEAK IS REFUSED AS A FORMAT.
//
// RFC 5789 §2.2 gives 415 for an unsupported patch document and §3.1 makes
// Accept-Patch how a server says what it does speak. An RFC 6902 document is
// a LIST of operations, and a merge patch that is not an object replaces the
// target outright — so it used to come back as a malformed merge patch, which
// told the caller their shape was wrong rather than their format.
func TestAnUnsupportedPatchFormatIsRefusedWithAcceptPatch(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t, companyDoc)

	res := s.do(t, http.MethodPatch, "/config",
		`[{"op":"replace","path":"/name","value":"Renamed"}]`,
		map[string]string{"X-Summary": "json patch", "Content-Type": "application/json-patch+json"})
	if res.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("PATCH with a JSON Patch document = %d, want 415: %s",
			res.Code, res.Body.String())
	}
	if got := res.Header().Get("Accept-Patch"); got != "application/merge-patch+json" {
		t.Errorf("Accept-Patch = %q, which does not name what would have worked", got)
	}
	// AND THE HINT NAMES A ROUTE THAT TAKES THE WRITE: one seat is edited at
	// its own address, because a merge patch replaces a list whole.
	if body := res.Body.String(); !strings.Contains(body, "PUT /config/roles/{handle}") {
		t.Errorf("the 415 hint does not send a seat edit to its entity route: %s", body)
	}
	// AND THE ONES IT DOES SPEAK STILL WORK, including the registered type
	// and the bare application/json every published example sends.
	for _, mediaType := range []string{
		"application/merge-patch+json", "application/json", "",
	} {
		headers := map[string]string{"X-Summary": "merge patch"}
		if mediaType != "" {
			headers["Content-Type"] = mediaType
		}
		// A MISSION OF ITS OWN each time: the same patch sent again leaves
		// the document as it is, which stores nothing.
		ok := s.do(t, http.MethodPatch, "/config",
			`{"mission":"ship it as `+mediaType+`"}`, headers)
		if ok.Code != http.StatusCreated {
			t.Errorf("PATCH with Content-Type %q = %d, want 201: %s",
				mediaType, ok.Code, ok.Body.String())
		}
	}
}

// AND THE RESOURCE SAYS SO WHEN ASKED. RFC 5789 §3.1: Accept-Patch "SHOULD
// appear in the OPTIONS response for any resource that supports PATCH".
func TestOptionsAdvertisesWhatThePatchRouteTakes(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t, companyDoc)

	res := s.do(t, http.MethodOptions, "/config", "", nil)
	if res.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /config = %d, want 204", res.Code)
	}
	if got := res.Header().Get("Accept-Patch"); got != "application/merge-patch+json" {
		t.Errorf("Accept-Patch = %q", got)
	}
	for _, verb := range []string{"GET", "PUT", "PATCH", "OPTIONS"} {
		if !strings.Contains(res.Header().Get("Allow"), verb) {
			t.Errorf("Allow = %q, missing %s", res.Header().Get("Allow"), verb)
		}
	}
}

// EVERY WRITE ROUTE LIFTS `_summary` OUT OF THE BODY, and on every one of them
// the header wins over it.
//
// The three routes shared one 20-line preamble by copy for long enough that
// the interesting failure was never the boilerplate — it was a route reading
// the header FIRST and returning early, which never splits the body and hands
// the parser a document carrying a `_summary` Tier B's strict decoder then
// refuses BY NAME. That is green until somebody uses the body channel on that
// one route, so it is asserted per route rather than once.
func TestEveryWriteRouteTakesTheSummaryFromEitherChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
		seed   bool
	}{
		{"put", http.MethodPut, "/config", "_summary: %s\n" + companyDoc, false},
		{"patch", http.MethodPatch, "/config", `{"_summary":%q,"mission":"ship it"}`, true},
		{"entity", http.MethodPut, "/config/llm-providers/zulu",
			`{"_summary":%q,"model":"claude-sonnet-5"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// The body channel alone is enough.
			s := newSurface(t)
			if tc.seed {
				s.seed(t, companyDoc)
			}
			res := s.do(t, tc.method, tc.path, fmt.Sprintf(tc.body, "from the body"), nil)
			if res.Code != http.StatusCreated {
				t.Fatalf("%s %s with a body summary = %d, want 201: %s",
					tc.method, tc.path, res.Code, res.Body.String())
			}
			if got := s.do(t, http.MethodGet, "/config/revisions", "", nil).Body.String(); !strings.Contains(got, "from the body") {
				t.Errorf("the body summary did not reach the history: %s", got)
			}

			// And when both are set, the header wins — on this route too.
			s = newSurface(t)
			if tc.seed {
				s.seed(t, companyDoc)
			}
			res = s.do(t, tc.method, tc.path, fmt.Sprintf(tc.body, "from the body"),
				map[string]string{"X-Summary": "from the header"})
			if res.Code != http.StatusCreated {
				t.Fatalf("%s %s with both = %d, want 201: %s",
					tc.method, tc.path, res.Code, res.Body.String())
			}
			history := s.do(t, http.MethodGet, "/config/revisions", "", nil).Body.String()
			if !strings.Contains(history, "from the header") {
				t.Errorf("the header did not win on %s: %s", tc.name, history)
			}
			if strings.Contains(history, "from the body") {
				t.Errorf("the body key won over the header on %s: %s", tc.name, history)
			}
		})
	}
}

// --- reload ---------------------------------------------------------------- //

// A ROTATED SECRET NEEDS AN ACTIVATION, and no other route on this surface
// produces one without an edit.
//
// A ${VAR} in the company config is resolved when a provider or a transport
// is constructed, from a snapshot taken at apply time. Writing a new value
// into the secret store therefore changes nothing in a running process: the
// pointer in the document is already correct, so there is no patch to make,
// and with no activation there is no apply and no refreshed snapshot. This is
// the gesture that closes that, and re-activating an unchanged revision is
// precisely why the activation pointer is append-only.
func TestReloadRepublishesTheActiveDocumentUnchanged(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	first := s.do(t, http.MethodPut, "/config", companyDoc,
		map[string]string{"X-Summary": "first import"})
	if first.Code != http.StatusCreated {
		t.Fatalf("import = %d: %s", first.Code, first.Body)
	}
	before := decode(t, first)["revision_id"]

	res := s.do(t, http.MethodPost, "/config/reload", "", nil)
	if res.Code != http.StatusCreated {
		t.Fatalf("reload = %d, want 201: %s", res.Code, res.Body)
	}
	body := decode(t, res)
	if body["revision_id"] == before {
		t.Fatal("reload re-pointed at the same revision; every node reads the " +
			"pointer, so nothing would re-apply")
	}

	// A NEW revision, and byte-identical to the one it replaced: the
	// document did not change, only the epoch did.
	diff := s.do(t, http.MethodGet,
		"/config/revisions/"+body["revision_id"].(string)+"/diff", "", nil)
	if diff.Code != http.StatusOK {
		t.Fatalf("diff = %d: %s", diff.Code, diff.Body)
	}
	changes, _ := decode(t, diff)["changes"].([]any)
	if len(changes) != 0 {
		t.Fatalf("reload changed the document: %v", changes)
	}

	// And it says what it was, in the history an operator reads.
	list := s.do(t, http.MethodGet, "/config/revisions", "", nil)
	var revisions []map[string]any
	if err := json.Unmarshal(list.Body.Bytes(), &revisions); err != nil {
		t.Fatalf("decode revisions: %v", err)
	}
	if revisions[0]["summary"] != "reload configuration" {
		t.Errorf("summary = %v, want the default reload sentence", revisions[0]["summary"])
	}
}

// With nothing active there is nothing to re-publish, and saying so beats
// activating an empty document.
func TestReloadRefusesWhenNothingIsActive(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	res := s.do(t, http.MethodPost, "/config/reload", "", nil)
	if res.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", res.Code, res.Body)
	}
	if got := decode(t, res)["error"]; got != "no_active_revision" {
		t.Errorf("error = %v", got)
	}
}

// A RELOAD IS HELD TO THE REVISION ITS CALLER DECIDED ON, as every write is.
//
// A `/setup` rotation writes a value through the `${VAR}` the revision it read
// holds and then reloads, so a reload of whatever the pointer names by then —
// a write in between that put a literal in that slot — republished a company
// that never reads the value, and answered that the rotation landed. Given
// the revision it was decided on, a moved pointer is refused before anything
// is stored, naming both sides; given none, as `POST /config/reload` gives,
// it re-publishes whatever the fleet runs.
//
// Mutation: leave the expectation out of the reload's draft, and the stale
// reload lands over the newer revision.
func TestAReloadIsHeldToTheRevisionItWasDecidedOn(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	read := s.do(t, http.MethodPut, "/config", companyDoc,
		map[string]string{"X-Summary": "the revision the rotation read"})
	if read.Code != http.StatusCreated {
		t.Fatalf("import = %d: %s", read.Code, read.Body)
	}
	base, _ := decode(t, read)["revision_id"].(string)
	meanwhile := s.do(t, http.MethodPatch, "/config", `{"mission": "Changed in between"}`,
		map[string]string{"X-Summary": "a write in between"})
	if meanwhile.Code != http.StatusCreated {
		t.Fatalf("the write in between = %d: %s", meanwhile.Code, meanwhile.Body)
	}
	current, _ := decode(t, meanwhile)["revision_id"].(string)
	by := iam.Actor{Name: "founder", Kind: iam.ActorHuman}

	history, err := s.configs.List(t.Context(), 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.service().Reload(t.Context(), "rotate", by, base)
	var raced *configapi.RacedError
	if !errors.As(err, &raced) || raced.Base != base || raced.Current != current ||
		raced.Stored != "" {
		t.Fatalf("a reload decided on %s after %s landed = %v, want refused naming both "+
			"and storing nothing", base, current, err)
	}
	if after, err := s.configs.List(t.Context(), 50, 0); err != nil || len(after) != len(history) {
		t.Errorf("the refused reload stored a revision: %d rows, want %d (err %v)",
			len(after), len(history), err)
	}
	if active, _, err := s.active(t.Context()); err != nil || active.ID != current {
		t.Errorf("the fleet is on %s (err %v), want %s untouched", active.ID, err, current)
	}

	// THE FLEET'S OWN, bare or as the entity-tag an If-Match carries, and
	// none at all: each lands, and moves the pointer the next is held to.
	for _, spell := range []func(string) string{
		func(id string) string { return id },
		func(id string) string { return `"` + id + `"` },
		func(string) string { return "" },
	} {
		expect := spell(current)
		applied, err := s.service().Reload(t.Context(), "rotate", by, expect)
		if err != nil {
			t.Fatalf("a reload expecting %q, the fleet's own or none: %v", expect, err)
		}
		current = applied.RevisionID
	}
}

// GET /config/references answers which fields name a ${VAR}, which is what an
// operator needs before they remove a credential. The fixture's `${ROTATED}`
// sits in the same auth block as a literal token, so the route has to report
// the reference and only the reference, beside the variable that the desk reads
// with no field naming it.
func TestReferencesReportsEveryPathThatNamesAVariable(t *testing.T) {
	s := newSurface(t)
	s.seed(t, companyDoc)

	res := s.do(t, http.MethodGet, "/config/references", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", res.Code, res.Body)
	}
	body := decode(t, res)
	refs, _ := body["references"].([]any)
	got := map[string]string{}
	for _, entry := range refs {
		row, _ := entry.(map[string]any)
		got[fmt.Sprint(row["path"])] = fmt.Sprint(row["name"])
	}
	want := map[string]string{"providers.llm.zulu.auth.credential_bundle": "ROTATED",
		"integrations.desk": "MODULE_DESK__TEAM"}
	if len(got) != len(want) {
		t.Fatalf("references = %v, want %v", got, want)
	}
	for path, name := range want {
		if got[path] != name {
			t.Errorf("references[%q] = %q, want %q", path, got[path], name)
		}
	}
	// THE REVISION TRAVELS WITH IT. The index is derived from the
	// document, so a caller holding one has to know which document it
	// describes before acting on it.
	if body["revision"] == nil || body["revision"] == "" {
		t.Error("the answer named no revision")
	}
}

// A LITERAL CREDENTIAL IS NOT A REFERENCE, and reporting one would make the
// delete confirmation cry wolf: removing a stored secret cannot affect a
// value the document carries inline.
func TestReferencesNeverReportsALiteralCredential(t *testing.T) {
	s := newSurface(t)
	s.seed(t, companyDoc)

	res := s.do(t, http.MethodGet, "/config/references", "", nil)
	if body := res.Body.String(); strings.Contains(body, "auth.token") ||
		strings.Contains(body, "sk-literal") ||
		strings.Contains(body, signingSecret) {
		t.Errorf("a literal credential reached the reference index: %s", body)
	}
}

// AN EMBEDDED REFERENCE IS MASKED ON THE READ AND STILL INDEXED.
//
// A header written as "Bearer sk-live-${SUFFIX}" carries a literal half that
// is a credential, so GET /config masks the whole value. The reference index
// answers "what breaks if I remove SUFFIX", and building it from that mask
// would report that nothing does. Both halves are asserted together because
// either one alone is satisfied by a regression in the other direction.
func TestAnEmbeddedReferenceIsMaskedOnTheReadAndStillIndexed(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t, companyDoc+`
mcp_servers:
  - name: tracker
    transport: http
    url: https://tracker.example.com/mcp
    headers:
      Authorization: "Bearer sk-live-${SUFFIX}"
`)

	read := s.do(t, http.MethodGet, "/config", "", nil)
	if read.Code != http.StatusOK {
		t.Fatalf("GET /config = %d: %s", read.Code, read.Body)
	}
	if body := read.Body.String(); strings.Contains(body, "sk-live") {
		t.Errorf("the literal half of an embedded reference was served: %s", body)
	}

	res := s.do(t, http.MethodGet, "/config/references", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("GET /config/references = %d: %s", res.Code, res.Body)
	}
	body := res.Body.String()
	if !strings.Contains(body, `"mcp_servers[0].headers.Authorization"`) ||
		!strings.Contains(body, `"SUFFIX"`) {
		t.Errorf("the embedded reference is missing from the index: %s", body)
	}
	if strings.Contains(body, "sk-live") {
		t.Errorf("the reference index carried a value: %s", body)
	}
}

// A node before its first import has no document to reference anything, and
// reporting that as a failure would make a working new install look broken.
func TestReferencesAnswersNotFoundBeforeAnythingIsActive(t *testing.T) {
	s := newSurface(t)
	res := s.do(t, http.MethodGet, "/config/references", "", nil)
	if res.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: %s", res.Code, res.Body)
	}
	if got := decode(t, res)["error"]; got != "no_active_revision" {
		t.Errorf("error = %v, want no_active_revision", got)
	}
}

// Where the document alone makes the index, it changes exactly when that does,
// so it carries the document's own validator and a caller that already has this
// revision is told so rather than sent the list again.
func TestReferencesCarriesTheDocumentsOwnValidator(t *testing.T) {
	s := newSurface(t)
	s.seed(t, companyDoc)

	tag := s.do(t, http.MethodGet, "/config", "", nil).Header().Get("ETag")
	if own := s.do(t, http.MethodGet, "/config/references", "", nil).Header().Get("ETag"); tag == "" || own != tag {
		t.Fatalf("the reference index has the ETag %q, want the document's %q", own, tag)
	}
	again := s.do(t, http.MethodGet, "/config/references", "",
		map[string]string{"If-None-Match": tag})
	if again.Code != http.StatusNotModified {
		t.Fatalf("status = %d, want 304: %s", again.Code, again.Body)
	}
}

// EVERY ROUTE IS ADMIN'S, reads included.
//
// They decided nothing: the guard in front of them answers only whether
// somebody resolved, which meant "the operator" while an operator token was the
// only credential this engine had. A person signed in holding a read-only
// permission alone could then rewrite the company document, revert it to any
// revision and read every `${VAR}` it names. Each route is stated against a
// caller holding admin and against one holding EVERY APP — the most a caller
// can carry without admin, and still refused naming admin alone (ADR-0033: the
// company document is no app's, and a lead's reach into the org chart is the
// lead tests' subject, not this one's — the caller here is a token bound to
// no seat, which leads nothing).
func TestEveryConfigRouteTakesTheGrantItsVerbNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/config", ""},
		{http.MethodGet, "/config/revisions", ""},
		{http.MethodGet, "/config/references", ""},
		{http.MethodOptions, "/config", ""},
		{http.MethodPut, "/config", companyJSONDoc},
		{http.MethodPost, "/config/reload", ""},
	} {
		name := c.method + " " + c.path
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			s.grants = []iam.Grant{iam.GrantAdmin}
			if res := s.do(t, c.method, c.path, c.body, nil); res.Code == http.StatusForbidden {
				t.Errorf("holding admin: refused %s", res.Body.String())
			}
			s.grants = slices.Clone(iam.Apps)
			res := s.do(t, c.method, c.path, c.body, nil)
			if res.Code != http.StatusForbidden {
				t.Fatalf("holding every app and not admin: %d %s, want 403",
					res.Code, res.Body.String())
			}
			var refusal map[string]any
			if err := json.Unmarshal(res.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode: %v", err)
			}
			grants, _ := refusal[authz.DetailGrants].([]any)
			if len(grants) != 1 || grants[0] != string(iam.GrantAdmin) {
				t.Errorf("refused naming %v, want [admin]", refusal[authz.DetailGrants])
			}
			// AND THE REFUSAL STILL CARRIES THE SURFACE'S no-store: it is
			// written under the same wrapper as every other answer here.
			if got := res.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("a refusal answered Cache-Control %q, want no-store", got)
			}
		})
	}
}

// One section of the document reads as its own redacted value; an unknown one
// is refused naming the sections, and one the document leaves unset is absent.
func TestOneSectionOfTheConfigReadsAlone(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seed(t, companyDoc)
	res := s.do(t, http.MethodGet, "/config?section=name", "", nil)
	if res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != `"Acme"` {
		t.Errorf("the name section answered %d %s", res.Code, res.Body)
	}
	whole := s.do(t, http.MethodGet, "/config", "", nil)
	var document map[string]json.RawMessage
	if err := json.Unmarshal(whole.Body.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	for key, want := range document {
		got := s.do(t, http.MethodGet, "/config?section="+key, "", nil)
		if got.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(got.Body.Bytes()), want) {
			t.Errorf("section %s answered %d %.200s, want the document's own %.200s", key,
				got.Code, got.Body, want)
		}
	}
	if res := s.do(t, http.MethodGet, "/config?section=secrets", "", nil); res.Code !=
		http.StatusBadRequest || !strings.Contains(res.Body.String(), "integrations") {
		t.Errorf("an unknown section answered %d %s, want a refusal naming the sections",
			res.Code, res.Body)
	}
	if res := s.do(t, http.MethodGet, "/config?section=skill_variables", "", nil); res.Code !=
		http.StatusNotFound {
		t.Errorf("a section the document leaves unset answered %d %s", res.Code, res.Body)
	}
}
