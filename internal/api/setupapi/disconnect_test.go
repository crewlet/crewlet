package setupapi_test

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/secrets"
)

// A DISCONNECT NAMES WHAT IT LEAVES BEHIND, ON THE PATH THE DASHBOARD USES.
//
// The store is the company's, so a credential an operator may be sharing with
// another deployment is not something a Disconnect button removes. What the
// answer owes them is the list of what survives, on the ordinary path as on
// the FORCE one.
//
// It has to be computed HERE, before the intent is recorded, because every
// name in it is derived from a `${VAR}` in the company document and both paths
// end with that block gone.
func TestAnOrdinaryDisconnectNamesTheCredentialsItLeaves(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, identityDoc)

	// WITH A STATUS STORE, because the ordinary path records the intent on
	// the fleet row and refuses without one.
	s.withPass(t, &recordingPass{kind: integration.KindAtlassian},
		&recordingPass{kind: integration.KindJira})

	// THE WHOLE CARD, in the order the dashboard takes it: the products
	// first, the organization last, because the organization's credential
	// is what removes the accounts. The list an operator sees is the union,
	// and a shared credential is named by whichever request is the last to
	// still see a sibling using it.
	orphans := map[string]bool{}
	for _, kind := range []string{"jira", "atlassian"} {
		out := s.do(t, http.MethodDelete, "/setup/integrations/"+kind,
			`{"remove_seats": true}`, nil)
		if out.Code != http.StatusAccepted {
			t.Fatalf("disconnect %s = %d: %s", kind, out.Code, out.Body)
		}
		named, _ := decode(t, out)["orphaned_secrets"].([]any)
		for _, name := range named {
			orphans[fmt.Sprint(name)] = true
		}
	}

	// THE ORGANIZATION'S OWN KEY, which the old list would have named.
	if !orphans["ORG_KEY"] {
		t.Errorf("orphaned_secrets = %v, want the organization key named", orphans)
	}
	// AND THE SEAT'S, which it never did. A pass mints a token under the
	// name that seat's own mcp_env points at, and Atlassian seals the
	// ADDRESS beside it because its products authenticate
	// base64(address:token) — so a disconnect orphans two values per agent
	// and named neither.
	for _, want := range []string{"ATLASSIAN_TOKEN_SRE_LEAD", "ATLASSIAN_EMAIL_SRE_LEAD"} {
		if !orphans[want] {
			t.Errorf("orphaned_secrets = %v, want the seat's %s named", orphans, want)
		}
	}
}

// AND ONE PRODUCT GOING ALONE DOES NOT NAME THE CREDENTIAL THE OTHER USES.
//
// A seat opts in by naming a token, and the ordinary place is the SHARED
// `mcp_env.atlassian` block: Atlassian issues one API token per account and
// both products authenticate with it. Disconnecting Jira alone listed that
// token and the address beside it as orphaned while Confluence went on
// resolving both — measured on a live deployment, on the one list an operator
// reads to decide what to unset. Following it takes the product that stayed
// down.
func TestASingleAtlassianProductLeavesTheSharedCredentialUnnamed(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, identityDoc)
	// CONFLUENCE STAYS, reading the same shared credential Jira does.
	patch := s.do(t, http.MethodPatch, "/config",
		`{"integrations":{"confluence":{"url":"https://acme.atlassian.net/wiki","token":"${OPS_TOKEN}"}}}`,
		map[string]string{"X-Summary": "connect confluence"})
	if patch.Code != http.StatusCreated {
		t.Fatalf("connect confluence = %d: %s", patch.Code, patch.Body)
	}
	s.withPass(t, &recordingPass{kind: integration.KindJira},
		&recordingPass{kind: integration.KindConfluence})

	out := s.do(t, http.MethodDelete, "/setup/integrations/jira",
		`{"remove_seats": true}`, nil)
	if out.Code != http.StatusAccepted {
		t.Fatalf("disconnect = %d: %s", out.Code, out.Body)
	}
	orphans, _ := decode(t, out)["orphaned_secrets"].([]any)

	for _, shared := range []string{"ATLASSIAN_TOKEN_SRE_LEAD", "ATLASSIAN_EMAIL_SRE_LEAD"} {
		if slices.Contains(orphans, any(shared)) {
			t.Errorf("orphaned_secrets = %v names %s, which Confluence still "+
				"resolves: an operator who unsets it takes the product that "+
				"stayed down", orphans, shared)
		}
	}
	// AND JIRA'S OWN COMPANY-LEVEL CREDENTIAL IS STILL NAMED, because
	// nothing else reads it.
	if !slices.Contains(orphans, any("OPS_TOKEN")) {
		t.Errorf("orphaned_secrets = %v, want Jira's own credential named", orphans)
	}
}

// AND IT NAMES ONLY WHAT IS THERE.
//
// A list to act on has to be a list of things that exist: telling an operator
// to unset a variable nobody ever set is a step they cannot take, over an
// optional credential this company chose not to use.
func TestADisconnectNamesNoCredentialNobodySet(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, identityDoc)

	s.withPass(t, &recordingPass{kind: integration.KindGitLab})
	out := s.do(t, http.MethodDelete, "/setup/integrations/gitlab", `{}`, nil)
	if out.Code != http.StatusAccepted {
		t.Fatalf("disconnect = %d: %s", out.Code, out.Body)
	}
	orphans, _ := decode(t, out)["orphaned_secrets"].([]any)

	// The routing token is optional and this company never set one.
	if slices.Contains(orphans, any("GITLAB_ROUTING_TOKEN")) {
		t.Errorf("orphaned_secrets = %v, naming a credential nobody stored", orphans)
	}
	// What it DID set is still named.
	if !slices.Contains(orphans, any("GL_SIGN")) {
		t.Errorf("orphaned_secrets = %v, want the signing secret named", orphans)
	}
}

// A SEAT WHOSE ACCOUNT WAS REMOVED STOPS READING AS SATISFIED, AND STOPS
// NAMING THE ACCOUNT.
//
// The roster reads a seat's credential slot out of the company document and
// resolves it. That is honest — provided something clears the store when the
// account goes. Nothing did: a disconnect that deleted every agent's service
// account left every agent's credential sealed and resolving, so the roster
// went on reporting the seat satisfied, next to the address of an account that
// no longer existed.
//
// This asserts the roster through the same resolution the screen uses, over a
// store the teardown has emptied for that seat.
func TestASeatWhoseCredentialWentWithItsAccountIsNotSatisfied(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, identityDoc)
	// A provisioned seat: the pass sealed both slots.
	for name, value := range map[string]string{
		"ATLASSIAN_TOKEN_SRE_LEAD": "atlassian-token",
		"ATLASSIAN_EMAIL_SRE_LEAD": "crewlet-sre-lead@acme.invalid",
	} {
		if err := s.vault.Set(t.Context(), name, value, testAuthor, secrets.SourceAPI, pinned); err != nil {
			t.Fatalf("seal %s: %v", name, err)
		}
	}
	if seat := seatRow(t, s, "jira", "sre-lead"); seat["satisfied"] != true {
		t.Fatalf("precondition: a provisioned seat reads as %v", seat["satisfied"])
	}

	// WHAT THE TEARDOWN NOW DOES: the accounts went, so their credentials
	// went with them.
	s.vault.forget("ATLASSIAN_TOKEN_SRE_LEAD", "ATLASSIAN_EMAIL_SRE_LEAD")

	seat := seatRow(t, s, "jira", "sre-lead")
	if seat["satisfied"] == true {
		t.Error("the seat still reads as satisfied over an account that was removed")
	}
	// AND THE ADDRESS GOES WITH IT. The identity column is the account
	// Atlassian assigned, read back through the resolver — so a deleted
	// account's address is exactly what it kept showing.
	if detail, _ := seat["detail"].(string); strings.Contains(detail, "acme.invalid") {
		t.Errorf("detail = %q, still naming the removed account's address", detail)
	}
}

// seatRow reads one agent's roster entry off a tool's setup answer.
func seatRow(t *testing.T, s *surface, kind, handle string) map[string]any {
	t.Helper()
	state := decode(t, s.do(t, http.MethodGet, "/setup/integrations/"+kind, "", nil))
	rows, _ := state["seats"].([]any)
	for _, row := range rows {
		seat, _ := row.(map[string]any)
		if seat["handle"] == handle {
			return seat
		}
	}
	t.Fatalf("no roster row for %s on %s", handle, kind)
	return nil
}

// A SEAT IS NOT SATISFIED ON AN INTEGRATION THE COMPANY DOES NOT HAVE.
//
// The roster answered about the CREDENTIAL and nothing else, so a seat whose
// `${VAR}` resolved read as satisfied over a surface that had been
// disconnected out of the document entirely — with the detail naming the
// config path the value sits at, which is a fact about YAML rather than a
// state. Measured after a Datadog disconnect: the block gone, every agent
// still shown ready on it.
func TestASeatIsNotSatisfiedOnASurfaceTheCompanyDoesNotDeclare(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, identityDoc)
	for name, value := range map[string]string{
		"ATLASSIAN_TOKEN_SRE_LEAD": "atlassian-token",
		"ATLASSIAN_EMAIL_SRE_LEAD": "crewlet-sre-lead@acme.invalid",
	} {
		if err := s.vault.Set(t.Context(), name, value, testAuthor, secrets.SourceAPI, pinned); err != nil {
			t.Fatalf("seal %s: %v", name, err)
		}
	}
	if seat := seatRow(t, s, "jira", "sre-lead"); seat["satisfied"] != true {
		t.Fatalf("precondition: a provisioned seat reads as %v", seat["satisfied"])
	}

	// THE INTEGRATION GOES, and the seat's sealed credentials stay — which
	// is what a disconnect that keeps the accounts deliberately leaves.
	drop := s.do(t, http.MethodPatch, "/config", `{"integrations":{"jira":null}}`,
		map[string]string{
			"Content-Type": "application/merge-patch+json", "X-Summary": "disconnect jira",
		})
	if drop.Code != http.StatusCreated {
		t.Fatalf("drop = %d: %s", drop.Code, drop.Body)
	}

	seat := seatRow(t, s, "jira", "sre-lead")
	if seat["satisfied"] == true {
		t.Error("the seat reads as satisfied on an integration this company " +
			"no longer declares, so nothing reads what it holds")
	}
	detail, _ := seat["detail"].(string)
	if !strings.Contains(detail, "connected") {
		t.Errorf("detail = %q, want the sentence to be about the integration "+
			"rather than about a variable", detail)
	}
}

// A SEAT THE LOOP HAS A FINDING ABOUT IS NOT SATISFIED, whatever the store says.
//
// The roster reads the document and the sealed store, so `satisfied` means "a
// credential is sealed where this app looks for one" — a real fact and not the
// one a green row is read as. A key deleted at the third-party app leaves the
// pointer resolving perfectly while every call the agent makes is refused, and
// the roster went on reporting it ready. The loop is the only thing that has
// asked the vendor, so its answer is folded in here.
func TestASeatTheLoopFoundBrokenIsNotSatisfied(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	status, _ := s.withPass(t, &recordingPass{})
	s.seedDocument(t, identityDoc)
	for name, value := range map[string]string{
		"ATLASSIAN_TOKEN_SRE_LEAD": "atlassian-token",
		"ATLASSIAN_EMAIL_SRE_LEAD": "crewlet-sre-lead@acme.invalid",
	} {
		if err := s.vault.Set(t.Context(), name, value, testAuthor, secrets.SourceAPI, pinned); err != nil {
			t.Fatalf("seal %s: %v", name, err)
		}
	}
	if seat := seatRow(t, s, "jira", "sre-lead"); seat["satisfied"] != true {
		t.Fatalf("precondition: a provisioned seat reads as %v", seat["satisfied"])
	}

	// WHAT A PASS FOUND AT THE VENDOR: the account is there and holds no
	// usable credential. Nothing about the document or the store changed.
	mustSaveStatus(t, status, integration.State{
		Kind:   integration.KindJira,
		Report: integration.Report{Phase: integration.PhaseProvisioning, Actor: integration.ActorEngine},
		Findings: []integration.Finding{{
			Kind: integration.FindingIdentityMissing, Subject: "sre-lead",
			Detail: "sre-lead's account holds no application key",
		}},
	})

	seat := seatRow(t, s, "jira", "sre-lead")
	if seat["satisfied"] == true {
		t.Error("the seat reads as satisfied over a credential the loop found broken")
	}
	if detail, _ := seat["detail"].(string); !strings.Contains(detail, "no application key") {
		t.Errorf("detail = %q, want the loop's own sentence", detail)
	}
}

// AND AN ADVISORY LEAVES IT ALONE. Two kinds are phase-ready by definition —
// a permission wider than the role asked for, a registration this engine no
// longer manages but which still delivers — and reporting either as a broken
// agent would contradict the card's own tag.
func TestAnAdvisoryFindingLeavesASeatSatisfied(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	status, _ := s.withPass(t, &recordingPass{})
	s.seedDocument(t, identityDoc)
	for name, value := range map[string]string{
		"ATLASSIAN_TOKEN_SRE_LEAD": "atlassian-token",
		"ATLASSIAN_EMAIL_SRE_LEAD": "crewlet-sre-lead@acme.invalid",
	} {
		if err := s.vault.Set(t.Context(), name, value, testAuthor, secrets.SourceAPI, pinned); err != nil {
			t.Fatalf("seal %s: %v", name, err)
		}
	}
	mustSaveStatus(t, status, integration.State{
		Kind:   integration.KindJira,
		Report: integration.Report{Phase: integration.PhaseReady, Actor: integration.ActorAdmin},
		Findings: []integration.Finding{{
			Kind: integration.FindingGrantExcess, Subject: "sre-lead",
			Detail: "sre-lead holds more access than its role asks for",
		}},
	})

	if seat := seatRow(t, s, "jira", "sre-lead"); seat["satisfied"] != true {
		t.Errorf("an advisory un-satisfied a working seat: %v", seat["satisfied"])
	}
}

// A SEAT IS NEVER SATISFIED ON FINDINGS NOT IN HAND, AND ONLY ON THOSE. The
// roster reads the loop's status by its key and the findings it names by
// theirs. Unread, or cut where a cut finding may name a seat, the seat is not
// confirmed, the reason saying which; a cut that names no seat (findings about
// nothing, an advisory's list) leaves it satisfied; and a seat's own finding
// the record kept without its words still says why, in its kind's words.
//
// Mutation: confirm no seat on any cut, say a read failed for a cut, or copy
// a wordless finding's empty detail, and an arm below fails.
func TestASeatIsNeverSatisfiedOnFindingsNotInHand(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		unread    bool
		record    integration.FindingsRecord
		findings  []integration.Finding
		satisfied bool
		says      string
	}{
		"findings unread": {unread: true, says: "could not read"},
		"a record cut where a seat's name may be": {record: integration.FindingsRecord{Omitted: 1, NamesOmitted: 1},
			says: "cut findings that may name"},
		"a record cut of findings about nothing": {record: integration.FindingsRecord{Omitted: 300},
			satisfied: true},
		"a seat's own finding kept without its words": {
			findings:  []integration.Finding{{Kind: integration.FindingIdentityFailed, Subject: "sre-lead", Seat: true}},
			record:    integration.FindingsRecord{SeatOmitted: 1},
			satisfied: false, says: "sre-lead",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSurface(t)
			status, _ := s.withPass(t, &recordingPass{})
			s.seedDocument(t, identityDoc)
			for name, value := range map[string]string{
				"ATLASSIAN_TOKEN_SRE_LEAD": "atlassian-token",
				"ATLASSIAN_EMAIL_SRE_LEAD": "crewlet-sre-lead@acme.invalid",
			} {
				if err := s.vault.Set(t.Context(), name, value, testAuthor, secrets.SourceAPI, pinned); err != nil {
					t.Fatalf("seal %s: %v", name, err)
				}
			}
			findings := c.findings
			if findings == nil {
				findings = []integration.Finding{{Kind: integration.FindingGrantShort, Subject: "eng-lead",
					Detail: "eng-lead needs more access"}}
			}
			mustSaveStatus(t, status, integration.State{Kind: integration.KindJira, FindingsRecord: c.record,
				Report:   integration.Report{Phase: integration.PhaseDegraded, Actor: integration.ActorAdmin},
				Findings: findings})
			status.mu.Lock()
			status.findingsUnread = c.unread
			status.mu.Unlock()

			seat := seatRow(t, s, "jira", "sre-lead")
			if got := seat["satisfied"] == true; got != c.satisfied {
				t.Errorf("the seat reads satisfied %t, want %t (detail %q)", got, c.satisfied, seat["detail"])
			}
			if detail, _ := seat["detail"].(string); !c.satisfied && !strings.Contains(detail, c.says) {
				t.Errorf("detail = %q, want it to say %q", detail, c.says)
			}
		})
	}
}

// mustSaveStatus seeds the fleet row a pass would have written.
func mustSaveStatus(t *testing.T, status *statusStore, state integration.State) {
	t.Helper()
	if err := status.RecordPass(t.Context(), state); err != nil {
		t.Fatalf("seed the status row: %v", err)
	}
}

// AND A GITHUB DISCONNECT NAMES EACH AGENT'S OWN APP CREDENTIALS.
//
// GitHub is the one surface whose per-seat credentials nobody types in: the
// engine converts a manifest and writes what GitHub returns, so the private
// key and the app's webhook secret exist without an operator having chosen
// either name. They also SURVIVE a disconnect by design — GitHub offers no
// API to delete an app registration, so uninstalling is all the engine can do
// and deleting the key would destroy the only copy of a working one for an
// app that still exists. This list is the only place they are mentioned, so
// it names the per-seat sealed values as well as the company-level secret.
func TestAGitHubDisconnectNamesEachAgentsAppCredentials(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedGitHubApps(t)
	// AND THE ORG BLOCK, because a disconnect needs something to
	// disconnect: the roster fixture is a company whose agents each have
	// their own app and which declares no organization-wide integration,
	// which is a supported shape with no Disconnect button on it.
	res := s.do(t, http.MethodPatch, "/config",
		`{"integrations":{"github":{"enabled":true,"webhook_secret":"${GH_SIGN}"}}}`,
		map[string]string{"X-Summary": "connect github"})
	if res.Code != http.StatusCreated {
		t.Fatalf("connect = %d: %s", res.Code, res.Body)
	}

	s.withPass(t, &recordingPass{kind: integration.KindGitHub})
	out := s.do(t, http.MethodDelete, "/setup/integrations/github",
		`{"remove_seats": true}`, nil)
	if out.Code != http.StatusAccepted {
		t.Fatalf("disconnect = %d: %s", out.Code, out.Body)
	}
	orphans, _ := decode(t, out)["orphaned_secrets"].([]any)

	for _, want := range []string{"GITHUB_APP_KEY_REVIEWER", "GITHUB_APP_KEY_STRAY"} {
		if !slices.Contains(orphans, any(want)) {
			t.Errorf("orphaned_secrets = %v, want %s named: it stays sealed "+
				"after this disconnect and nothing else ever mentions it",
				orphans, want)
		}
	}
}

// A DISCONNECT REFUSED BY A CONCURRENT PASS SAYS IT IS WORTH REPEATING.
//
// Something else writing at the surface — a reconcile tick, or an operator's
// own pass — is the one refusal here that clears on its own, and it answered
// `internal_error`: a code a caller can only treat as terminal. The dashboard
// submits one DELETE per kind in order and stopped at the first refusal, so a
// collision on the second of Atlassian's three left the tool half
// disconnected with nothing retrying. Measured on a live disconnect, where
// the same gesture minutes later completed cleanly.
func TestADisconnectRefusedByAConcurrentPassSaysItIsRetryable(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, identityDoc)
	_, runner := s.withPass(t, &recordingPass{kind: integration.KindGitLab})

	// SOMETHING ELSE IS WRITING AT IT, held for the whole request.
	_, release, held, err := runner.Hold(t.Context(), integration.KindGitLab)
	if err != nil || !held {
		t.Fatalf("the premise is wrong: Hold = %v, %v", held, err)
	}
	defer release()

	out := s.do(t, http.MethodDelete, "/setup/integrations/gitlab", `{}`, nil)
	if out.Code != http.StatusServiceUnavailable {
		t.Fatalf("disconnect = %d: %s", out.Code, out.Body)
	}
	body := decode(t, out)
	if body["error"] != "surface_busy" {
		t.Errorf("error = %v, want surface_busy: a caller cannot tell a race "+
			"it should sit out from a refusal that will never change, and "+
			"treats both as terminal", body["error"])
	}
	if detail, _ := body["detail"].(string); !strings.Contains(detail, "Try again") ||
		strings.Contains(detail, "setupapi") || strings.Contains(detail, "gitlab") {
		t.Errorf("detail = %q, which does not say the request is worth "+
			"repeating, or says it in the error's own words", detail)
	}
	// AND WHEN: three seconds, the span this request already waited before
	// answering busy. The dashboard's dialog waits exactly this header and
	// has no cadence of its own, so the header is the whole of how often a
	// busy surface is asked again.
	if got := out.Header().Get("Retry-After"); got != "3" {
		t.Errorf("Retry-After = %q, want 3", got)
	}
}

// AND ONE REFUSED FOR ANY OTHER REASON IS NOT A BUSY SURFACE.
//
// A status row the node cannot read is not a race another writer is about to
// finish, and the dialog sits `surface_busy` out on its own — so reporting
// this as busy sends a caller round a loop the fault may not end. Both
// answers are 503 and both carry a Retry-After, because both may clear (a
// coordination store that could not be reached usually comes back within
// seconds, which is what the store's three-valued answer says); only one of
// them is a race worth retrying without being asked.
func TestADisconnectRefusedForAnyOtherReasonIsNotABusySurface(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, identityDoc)
	s.status.mu.Lock()
	s.status.loadErr = fmt.Errorf("read the status row: %w", coord.ErrUnavailable)
	s.status.mu.Unlock()

	out := s.do(t, http.MethodDelete, "/setup/integrations/gitlab", `{}`, nil)
	if out.Code != http.StatusServiceUnavailable {
		t.Fatalf("disconnect = %d: %s", out.Code, out.Body)
	}
	body := decode(t, out)
	if got := body["error"]; got != string(httpjson.CodeUnavailable) {
		t.Errorf("error = %v, want unavailable: it was internal_error, which a "+
			"caller reads as terminal, and surface_busy would be a race", got)
	}
	if body["message"] != httpjson.CodeUnavailable.Message() {
		t.Errorf("message = %v, want the code's own sentence", body["message"])
	}
	if got := out.Header().Get("Retry-After"); got != strconv.Itoa(authz.RetryUndecidedSeconds) {
		t.Errorf("Retry-After = %q, want the undecidable scale", got)
	}
}

// A DISCONNECT RECORDS WHO ASKED FOR IT, ON THE ROW THE LOOP ACTS ON.
//
// The ordinary path only records an intent: the loop carries the teardown out
// minutes later on whichever node holds its duty, and drops the block then —
// so the row is the one place that can say whose gesture that revision
// finishes. The forced path drops it inside this request and records the
// caller directly; this one used to leave the revision to be recorded as the
// loop's. Mutation: record the intent without the caller and the row names
// nobody.
func TestADisconnectRecordsWhoAskedOnTheRow(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, identityDoc)
	s.withPass(t, &recordingPass{kind: integration.KindJira})
	const via = "pat:0192f00d-0000-7000-8000-00000000000a"
	s.caller = &iam.Principal{
		ID: uuid.New(), Login: "ana.admin", Kind: iam.KindPerson,
		Stage: iam.StageActive, Grants: iam.AllGrants, Via: via,
		ReauthAt: fleettime.New(nil, nil).LapseIn(time.Hour),
	}

	out := s.do(t, http.MethodDelete, "/setup/integrations/jira", `{}`, nil)
	if out.Code != http.StatusAccepted {
		t.Fatalf("disconnect = %d: %s", out.Code, out.Body)
	}
	s.status.mu.Lock()
	row := s.status.states[integration.KindJira]
	s.status.mu.Unlock()
	want := iam.Actor{Name: "ana.admin", Kind: iam.ActorOperator, OperatorID: via}
	if by, named := row.RequestedBy.Actor(); !named || by != want {
		t.Errorf("the row names %+v (%v) as having asked, want %+v", by, named, want)
	}
}

// A company whose agents are on at Jira: two turned on, each with the project
// role it was given, one turned off, and one with no block at all.
const jiraOnDoc = `{
  "name": "Acme",
  "providers": {"sandbox": {"fake": true}, "llm": {"zulu": {"model": "claude-sonnet-5"}}},
  "integrations": {
    "jira": {"url": "https://jira.example.com", "token": "${JIRA_TOKEN}",
             "webhook_secret": "${JIRA_WEBHOOK_SECRET}"}
  },
  "roles": [
    {"name": "SRE Lead", "handle": "sre-lead", "llm": "zulu",
     "integrations": {"jira": {"enabled": true, "project_role": "10101"}}},
    {"name": "Builder", "handle": "builder", "llm": "zulu",
     "integrations": {"jira": {"enabled": true, "project_role": "10102"}}},
    {"name": "Writer", "handle": "writer", "llm": "zulu",
     "integrations": {"jira": {"enabled": false}}},
    {"name": "Reviewer", "handle": "reviewer", "llm": "zulu"}
  ]
}`

// A DISCONNECT FINISHES WHILE AGENTS ARE STILL TURNED ON THERE. The document
// refuses an agent turned on at an integration the company has not connected,
// so the block alone cannot be removed. The disconnect's revision turns those
// agents off with the block, as ONE revision: each keeps what it was given
// (its project role), so connecting again and turning it on restores it, and
// a seat already off, or with no block, is not touched.
//
// THE CONTROL is the bare patch, which the document still refuses: the rule
// is right, and it is the disconnect that owes it the seats. Mutation: drop
// TurnOffDisconnected from configapi.Service.Disconnect and the forced
// disconnect answers the control's refusal.
func TestADisconnectTurnsOffTheAgentsStillOnThere(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	s.seedDocument(t, jiraOnDoc)
	before := s.active(t).ID

	bare := s.do(t, http.MethodPatch, "/config", `{"integrations":{"jira":null}}`,
		map[string]string{"Content-Type": "application/merge-patch+json", "X-Summary": "the block alone"})
	if bare.Code < 400 || !strings.Contains(bare.Body.String(), "turned on at jira") {
		t.Fatalf("the block alone = %d: %s; want the document's refusal of agents left on",
			bare.Code, bare.Body)
	}

	res := s.do(t, http.MethodDelete, "/setup/integrations/jira", `{"force": true}`, nil)
	if res.Code != http.StatusOK {
		t.Fatalf("a forced disconnect with agents on = %d: %s", res.Code, res.Body)
	}
	body := decode(t, res)
	off, _ := body["seats_off"].([]any)
	if body["removed"] != true || len(off) != 2 ||
		!slices.Contains(off, any("sre-lead")) || !slices.Contains(off, any("builder")) {
		t.Fatalf("the disconnect answered removed %v and seats_off %v, want the two agents that were on",
			body["removed"], off)
	}
	after := s.active(t)
	if after.ID == before || after.ParentID != before {
		t.Errorf("the disconnect wrote revision %s over %s, want ONE revision on the one it read",
			after.ID, before)
	}
	doc := decode(t, s.do(t, http.MethodGet, "/config", "", nil))
	config, _ := doc["config"].(map[string]any)
	if config == nil {
		config = doc
	}
	if in, _ := config["integrations"].(map[string]any); in["jira"] != nil {
		t.Errorf("integrations.jira is still %v", in["jira"])
	}
	seats := map[string]map[string]any{}
	roles, _ := config["roles"].([]any)
	for _, r := range roles {
		role, _ := r.(map[string]any)
		in, _ := role["integrations"].(map[string]any)
		block, _ := in["jira"].(map[string]any)
		seats[role["handle"].(string)] = block
	}
	for _, handle := range []string{"sre-lead", "builder", "writer"} {
		if seats[handle]["enabled"] != false {
			t.Errorf("%s is %v at jira after the disconnect, want off", handle, seats[handle]["enabled"])
		}
	}
	if role := seats["sre-lead"]["project_role"]; role != "10101" {
		t.Errorf("sre-lead's project role is %v, want what it was given kept for a reconnect", role)
	}
	if seats["reviewer"] != nil {
		t.Errorf("the reviewer, who had no block, was given one: %v", seats["reviewer"])
	}
}
