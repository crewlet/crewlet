package iamapi_test

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/iamapi"
	"github.com/crewlet/crewlet/internal/api/opkey"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// A WRITE NOBODY CAN CONFIRM IS NEITHER ANSWERED NOR ANNOUNCED AS LANDED.
//
// The writer answered a bare position, so an `unknown` outcome came back as a
// zero position beside a nil error and every route read it as success: a 200,
// an invitation link, a token value, and the removal, revocation, reset and
// credential events beside them — each said of a write that may not exist.
// Each case makes the route's write answer unknown and holds it to a 503
// carrying the Retry-After and the op id, with nothing announced and nothing
// handed out.
//
// Mutation: treat unknown as landed on any one route and its case answers 200
// (or 201), announces an event, or hands out a link or a token.
func TestAWriteNobodyCanConfirmIsNeitherAnsweredNorAnnounced(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, call, method, target string
		body                       any
	}{
		{"removing a person", "remove", http.MethodDelete,
			"/iam/people/" + bob.String(), nil},
		{"ending somebody's sessions", "revoke", http.MethodDelete,
			"/iam/people/" + bob.String() + "/sessions", nil},
		{"resetting a second factor", "credentials", http.MethodPost,
			"/iam/people/" + bob.String() + "/mfa/reset", nil},
		{"revoking a credential", "credentials", http.MethodDelete,
			"/iam/credentials/c-1?person=" + bob.String(), nil},
		{"minting a token", "mint", http.MethodPost,
			"/iam/credentials?person=" + alice.String(), map[string]any{"label": "ci"}},
		{"inviting somebody", "invite", http.MethodPost, "/iam/invitations",
			map[string]any{"email": "dana@example.com", "seat": "sre",
				"grants": iam.Apps}},
		{"creating a person", "create", http.MethodPost, "/iam/people",
			map[string]any{"login": "dana.sre", "email": "dana@example.com",
				"seat": "sre", "grants": iam.Apps}},
		{"invalidating every session", "invalidate", http.MethodPost,
			"/iam/invalidate-all", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.outcomes = map[string]statelog.Outcome{
				tc.call: statelog.OutcomeUnknown,
			}
			got := r.as(administrator(), tc.method, tc.target, tc.body)
			if got.status != http.StatusServiceUnavailable ||
				got.header.Get("Retry-After") != "2" {
				t.Fatalf("answered %d with Retry-After %q (%v), want 503 carrying 2",
					got.status, got.header.Get("Retry-After"), got.body)
			}
			if op, _ := got.body["op_id"].(string); op == "" {
				t.Errorf("body %v names no operation id — the only safe retry "+
					"is under the same one", got.body)
			}
			for _, handed := range []string{"url", "token"} {
				if _, ok := got.body[handed]; ok {
					t.Errorf("handed out a %s for a write nobody can confirm", handed)
				}
			}
			if seen := r.audit.all(); len(seen) != 0 {
				t.Errorf("announced %v about a write whose outcome is unknown", seen)
			}
		})
	}
}

// A PERSON'S CREATE NOBODY CAN CONFIRM HANDS OUT NO LINK, WHATEVER THE WRITER
// ANSWERED.
//
// The domain hands no first password link back beside an outcome nobody can
// confirm, and the surface holds the same rule itself rather than trusting the
// writer to: a link shown beside an unknown outcome may set the password of a
// person who does not exist, and the retry under the same key derives it again
// once there is an answer. So the 503 carries the person's id and the op id
// the retry is sent under — and no url, credential or expiry — and nothing is
// announced, the unvouched unknown included.
//
// Mutation: drop the surface's own unknown arm and the writer's link is shown.
func TestACreateNobodyCanConfirmHandsOutNoLink(t *testing.T) {
	t.Parallel()
	for name, unvouched := range map[string]bool{
		"an unknown outcome": false, "one this node's ledger cannot vouch for": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.linkAnyway = true
			r.writer.outcomes = map[string]statelog.Outcome{
				"create": statelog.OutcomeUnknown}
			r.writer.unvouched = map[string]bool{"create": unvouched}
			got := r.as(administrator(), http.MethodPost, "/iam/people",
				map[string]any{"login": "dana.sre", "email": "dana@example.com",
					"seat": "founder", "grants": iam.Apps})
			if got.status != http.StatusServiceUnavailable {
				t.Fatalf("answered %d (%v), want 503", got.status, got.body)
			}
			if got.body["id"] != r.writer.created.PersonID || got.body["op_id"] == nil {
				t.Errorf("body %v, want the person's id and the op id the retry "+
					"is sent under", got.body)
			}
			for _, handed := range []string{"url", "credential", "expires_at"} {
				if _, ok := got.body[handed]; ok {
					t.Errorf("handed out a %s beside a create nobody can "+
						"confirm: %v", handed, got.body)
				}
			}
			if seen := r.audit.all(); len(seen) != 0 {
				t.Errorf("announced %v about a create whose outcome is unknown",
					seen)
			}
		})
	}
}

// A CREATE RETRIED UNDER THE KEY ITS UNKNOWN ANSWER CARRIED NAMES WHAT ITS
// FIRST ATTEMPT CREATED.
//
// The unknown answer says the only safe retry is the SAME one, sent back as the
// Idempotency-Key — and both creates minted a fresh id per request, so the
// retry named a second person or a second invitation, which the address the
// first attempt claimed refused as somebody else's: 409 against its own first
// attempt, and the link to an invitation that may have landed shown to nobody.
// Mutation: mint the person or the invitation per request again and the retry
// names another one.
func TestACreateRetriedUnderItsKeyNamesWhatItsFirstAttemptCreated(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, call, target string
		body               map[string]any
		created            func(r *rig, answer answered) string
	}{
		{"a person", "create", "/iam/people",
			map[string]any{"login": "dana.sre", "email": "dana@example.com",
				"seat": "sre", "grants": iam.Apps},
			func(r *rig, _ answered) string { return r.writer.created.PersonID }},
		{"an invitation", "invite", "/iam/invitations",
			map[string]any{"email": "dana@example.com", "seat": "sre", "grants": iam.Apps},
			func(_ *rig, answer answered) string {
				id, _ := answer.body["id"].(string)
				return id
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.outcomes = map[string]statelog.Outcome{
				tc.call: statelog.OutcomeUnknown}
			first := r.as(administrator(), http.MethodPost, tc.target, tc.body)
			key, _ := first.body["op_id"].(string)
			if first.status != http.StatusServiceUnavailable || key == "" {
				t.Fatalf("the first attempt answered %d (%v), want 503 with "+
					"the key to retry under", first.status, first.body)
			}
			firstPerson := r.writer.created.PersonID

			r.writer.outcomes = nil
			retry := r.asWith(administrator(), http.MethodPost, tc.target,
				tc.body, http.Header{opkey.Header: {key}})
			if retry.status/100 != 2 {
				t.Fatalf("the retry answered %d: %v", retry.status, retry.body)
			}
			if tc.call == "create" && tc.created(r, retry) != firstPerson {
				t.Errorf("the retry created %s, want its first attempt's %s",
					tc.created(r, retry), firstPerson)
			}
			if tc.call == "invite" {
				// THE SAME LINK: the id is derived from the key, so the
				// retry hands back the invitation the first attempt may
				// have issued.
				again := r.asWith(administrator(), http.MethodPost, tc.target,
					tc.body, http.Header{opkey.Header: {key}})
				if tc.created(r, retry) == "" ||
					tc.created(r, again) != tc.created(r, retry) {
					t.Errorf("two retries under one key answered invitations "+
						"%q and %q", tc.created(r, retry), tc.created(r, again))
				}
			}
			// AN ISSUE IS PUBLISHED UNDER ITS KEY'S SEED, the uuid the
			// scoped key the answer handed back begins with.
			seed, _, _ := strings.Cut(key, ".")
			if r.writer.invited.OpID != "" && r.writer.invited.OpID != seed {
				t.Errorf("the retry was published under %q, want its key's seed %q",
					r.writer.invited.OpID, seed)
			}
		})
	}
}

// A CREATE'S KEY IS A UUID7, because the id it creates is derived from it and
// every id this estate creates is a uuid7 whose instant is its creation.
func TestACreatesKeyThatIsNoUUID7IsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, target := range []string{"/iam/people", "/iam/invitations"} {
		got := r.asWith(administrator(), http.MethodPost, target,
			map[string]any{"login": "dana.sre", "email": "dana@example.com",
				"seat": "sre", "grants": iam.Apps},
			http.Header{opkey.Header: {"retry-1"}})
		if got.status != http.StatusBadRequest {
			t.Errorf("%s under the key retry-1 answered %d, want 400", target,
				got.status)
		}
	}
	if len(r.writer.calls) != 0 {
		t.Errorf("a refused key still published %v", r.writer.calls)
	}
}

// A WRITE DURABLE AND NOT YET APPLIED HERE IS A 202, NOT A 200.
//
// `200` promises the administrator's next read HERE sees what they wrote;
// a pending record will be applied by every node and this one has not yet.
// The package doc promised the 202 and the handler never gave it. Mutation:
// answer pending as applied and the status is 200.
func TestAWriteDurableButNotAppliedHereIsAccepted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.writer.outcomes = map[string]statelog.Outcome{"revoke": statelog.OutcomePending}
	got := r.as(administrator(), http.MethodDelete,
		"/iam/people/"+bob.String()+"/sessions", nil)
	if got.status != http.StatusAccepted || got.body["position"] == "" ||
		got.body["outcome"] != string(statelog.OutcomePending) {
		t.Fatalf("answered %d (%v), want 202 with the position to read at",
			got.status, got.body)
	}
	// DURABLE IS LANDED: the ending is announced, because every node will
	// apply it.
	if seen := r.audit.all(); len(seen) != 1 {
		t.Errorf("announced %d events for a durable revocation, want 1", len(seen))
	}
}

// A STEP NOBODY CAN CONFIRM ENDS THE SEQUENCE THERE.
//
// An edit is several records, and each is built on the one before: an
// identity change whose outcome is unknown may or may not be on the log, so
// the stage and the document after it must not be published over a guess.
// Mutation: carry on past an unknown step and the update is asked for.
func TestAnEditStopsAtAStepNobodyCanConfirm(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.writer.outcomes = map[string]statelog.Outcome{"identity": statelog.OutcomeUnknown}
	stage := iam.StageSuspended
	got := r.as(administrator(), http.MethodPatch, "/iam/people/"+bob.String(),
		map[string]any{"seat": "platform", "stage": stage,
			"grants": []iam.Grant{iam.GrantWorklet}})
	if got.status != http.StatusServiceUnavailable {
		t.Fatalf("answered %d (%v), want 503", got.status, got.body)
	}
	for _, call := range r.writer.calls {
		if call == "stage" || call == "update" {
			t.Errorf("published %q after a step nobody could confirm (calls %v)",
				call, r.writer.calls)
		}
	}
}

// AN ESTATE THAT COULD NOT DECIDE IS A 503 THAT SAYS WHEN TO COME BACK, AND
// WHICH OPERATION TO COME BACK WITH.
//
// A framework refusal (node behind, below the trim floor, an undecodable
// record) is a 503 with Retry-After and the op id, so a client can tell it from
// a node gone for good and retry under the same key.
//
// AND WHEN IS THE REFUSAL'S OWN ANSWER: a write the log refused for good (record
// too large, full log, a broker refusal, an evicted node) carries no
// Retry-After, as on /worklet, since it could never land here. A node that is
// behind is the control, and keeps the hint.
func TestARefusedWriteSaysWhenAndWhatToRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason statelog.Reason
		retry  string
	}{
		{statelog.ReasonBehind, "2"},
		{statelog.ReasonRecordTooLarge, ""},
		{statelog.ReasonLogFull, ""},
		{statelog.ReasonBrokerRefused, ""},
		{statelog.ReasonEvicted, ""},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.err = fmt.Errorf("iamdomain: publish: %w", &statelog.Unavailable{
				Reason: tc.reason, Detail: "what the refusal is about"})
			req := "/iam/people/" + bob.String() + "/sessions"
			got := r.as(administrator(), http.MethodDelete, req, nil)
			if got.status != http.StatusServiceUnavailable ||
				got.header.Get("Retry-After") != tc.retry {
				t.Fatalf("a %s refusal answered %d with Retry-After %q, want 503 "+
					"with %q", tc.reason, got.status, got.header.Get("Retry-After"),
					tc.retry)
			}
			// THE KEY THE WRITE WAS PUBLISHED UNDER A STEP OF, which is
			// what a retry sends back ([iamapi.Service]'s opIDFor).
			if op, _ := got.body["op_id"].(string); len(r.writer.ops["revoke"]) != 1 ||
				op == "" || !strings.HasPrefix(r.writer.ops["revoke"][0], op+".") {
				t.Errorf("op id %q, want the key this route published under a "+
					"step of %v", op, r.writer.ops["revoke"])
			}
		})
	}
}

// A WRITE THAT MET A CONDITION OF THE NODE IS NO FAULT: `503` with when to ask
// again, the key to ask under, and a sentence for a person that quotes nothing of
// the error. [TestADirectoryWriteThatFaultedKeepsItsWordsInTheLog] is the control.
func TestAWriteThatMetAConditionOfTheNodeIsAskedAgain(t *testing.T) {
	t.Parallel()
	for name, met := range map[string]error{
		"the coordination store didn't answer": fmt.Errorf("engine: read the key: %w: get: %w",
			coord.ErrUnavailable, context.DeadlineExceeded),
		"the store was busy":              fmt.Errorf("iamdomain: read: %w", store.ErrBusy),
		"the request ran out of its time": fmt.Errorf("iamdomain: publish: %w", context.DeadlineExceeded),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.err = met
			got := r.as(administrator(), http.MethodDelete, "/iam/people/"+bob.String()+"/sessions", nil)
			if got.status != http.StatusServiceUnavailable || got.header.Get("Retry-After") != "2" ||
				got.body["error"] != string(httpjson.CodeUnavailable) {
				t.Fatalf("answered %d (%v) with Retry-After %q, want 503 unavailable with 2",
					got.status, got.body, got.header.Get("Retry-After"))
			}
			said, _ := builtin.ConditionSentence(met)
			if got.body["detail"] != said || said == "" {
				t.Errorf("detail %q, want %q", got.body["detail"], said)
			}
			if op, _ := got.body["op_id"].(string); op == "" || len(r.writer.ops["revoke"]) != 1 ||
				!strings.HasPrefix(r.writer.ops["revoke"][0], op+".") {
				t.Errorf("op id %q, want the key of %v", op, r.writer.ops["revoke"])
			}
		})
	}
}

// A WRITE THAT FAULTED KEEPS ITS OWN WORDS IN THE LOG.
//
// `internal_error` says the reason is in this node's log, and a fault's reason
// is a store's or a driver's words — a database path here — which the directory
// sent as the answer's `detail`. The control is a refusal by the domain, whose
// sentence is written for the caller and still travels.
func TestADirectoryWriteThatFaultedKeepsItsWordsInTheLog(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.writer.err = errors.New("open /var/lib/crewlet/replicated.db: disk I/O error")
	got := r.as(administrator(), http.MethodDelete, "/iam/people/"+bob.String()+"/sessions", nil)
	if got.status != http.StatusInternalServerError {
		t.Fatalf("a write that faulted answered %d (%v), want 500", got.status, got.body)
	}
	if detail, _ := got.body["detail"].(string); strings.Contains(detail, "/var/lib") {
		t.Errorf("the fault's own words reached the caller: %v", got.body)
	}
}

// THE STATE LOG'S REFUSALS ARE TOLD IN WORDS FOR A PERSON.
//
// The refusal's own error names its subject ("statelog: conflict:
// crewlet.iam.directory kept changing ..."), which must not become the
// `detail` an administrator reads. A lost race and a reused key are told in the
// words every surface uses ([statelog.Sentence], [opkey.Reused]), a removal as
// a removal (the framework says "deleted", which nobody does to a person), each
// under its usual status. So is a CONDITION of the node, in the state log's
// sentence for its code ([statelog.ConditionSentence]).
//
// Mutation: answer any arm's `detail` with the error's own text again and its
// row goes red.
func TestTheStateLogsRefusalsAreToldInWordsForAPerson(t *testing.T) {
	t.Parallel()
	behindSaid, _ := statelog.ConditionSentence(&statelog.Unavailable{Reason: statelog.ReasonBehind})
	fullSaid, _ := statelog.ConditionSentence(&statelog.Unavailable{Reason: statelog.ReasonLogFull})
	for _, tc := range []struct {
		name   string
		err    error
		status int
		says   string
	}{
		{"a lost race", fmt.Errorf("%w: crewlet.iam.directory kept changing under "+
			"this write", statelog.ErrConflict), http.StatusConflict, statelog.LostRace},
		{"a removal", fmt.Errorf("iamdomain: publish: %w", &statelog.Unavailable{
			Reason: statelog.ReasonDeleted,
			Detail: "crewlet.iam.person.p-1 was deleted and stays deleted"}),
			http.StatusNotFound, "This person was removed, so nothing was written."},
		{"a reused key", fmt.Errorf("%w: %w", iamdomain.ErrOperationReused,
			&statelog.Unavailable{Reason: statelog.ReasonOpReused,
				Detail: `operation "op" landed on crewlet.iam.directory at 3:4, and ` +
					`this write is to crewlet.iam.person.p-1`}),
			http.StatusConflict, opkey.Reused},
		{"a node behind its log", fmt.Errorf("iamdomain: publish: %w", &statelog.Unavailable{
			Reason: statelog.ReasonBehind,
			Detail: "the write needs this node to have applied 3:4182"}),
			http.StatusServiceUnavailable, behindSaid},
		{"a log at its ceiling", fmt.Errorf("iamdomain: publish: %w", &statelog.Unavailable{
			Reason: statelog.ReasonLogFull,
			Detail: "raise stream.identity_max_bytes"}),
			http.StatusServiceUnavailable, fullSaid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.err = tc.err
			got := r.as(administrator(), http.MethodDelete,
				"/iam/people/"+bob.String()+"/sessions", nil)
			if got.status != tc.status || got.body["detail"] != tc.says {
				t.Errorf("answered %d with detail %q, want %d with %q", got.status,
					got.body["detail"], tc.status, tc.says)
			}
		})
	}
}

// A LINK WITH NO ADDRESS TO POINT AT IS A FAULT, NOT AN OUTAGE — an
// invitation's, and a created person's first password link alike.
//
// `api.external_url` is this node's own configuration, and waiting never
// supplies it; the 503 it answered told every client to retry in two seconds
// for ever. Refused BEFORE anything is published, since the person's create
// would otherwise land a link nobody could be handed. The CONTROL is a service
// account's create, which hands out no link and needs no address.
//
// Mutation: drop the create's check and its row publishes and answers 201.
func TestALinkWithNoExternalURLIsAFault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target string
		body         map[string]any
	}{
		{"an invitation", "/iam/invitations",
			map[string]any{"email": "dana@example.com", "seat": "sre", "grants": iam.Apps}},
		{"a person's create", "/iam/people",
			map[string]any{"email": "dana@example.com", "seat": "sre", "grants": iam.Apps}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, func(o *iamapi.Options) { o.ExternalBase = "" })
			got := r.as(administrator(), http.MethodPost, tc.target, tc.body)
			if got.status != http.StatusInternalServerError ||
				got.body["error"] != "no_external_url" {
				t.Errorf("answered %d (%v), want 500 no_external_url", got.status,
					got.body)
			}
			if len(r.writer.calls) != 0 {
				t.Errorf("published %v with no address to build a link from",
					r.writer.calls)
			}
		})
	}
	r := newRig(t, func(o *iamapi.Options) { o.ExternalBase = "" })
	if got := r.as(administrator(), http.MethodPost, "/iam/people",
		map[string]any{"kind": "machine", "login": "ci:release",
			"grants": []iam.Grant{}}); got.status != http.StatusCreated {
		t.Errorf("a service account's create answered %d (%v) on a node with no "+
			"external URL, want 201", got.status, got.body)
	}
}

// A CREATE'S RETRY HANDS BACK THE SAME FIRST LINK, AND ANNOUNCES NOTHING.
//
// The person is derived from the key and the link from the person, so the
// retry an unknown answer asks for — answered from the ledger without a decide
// — hands back the link its first attempt issued. It was ANNOUNCED by the call
// whose record carried it, and only that one: a retry announcing again would
// be one link issued twice in the trail. A link that no longer opens by the
// time of the retry is not handed back, and the answer says what to do.
//
// Mutation: announce on landing rather than on this call's own, and the retry
// emits a second row; answer a closed link's url, and the last half goes red.
func TestACreatesRetryHandsBackTheSameFirstLink(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	key := statelog.NewOpID(time.Now(), "")
	body := map[string]any{"email": "dana@example.com", "seat": "sre", "grants": iam.Apps}
	first := r.asWith(administrator(), http.MethodPost, "/iam/people", body,
		http.Header{opkey.Header: {key}})
	if first.status != http.StatusCreated || first.body["url"] == nil {
		t.Fatalf("the create answered %d %v, want 201 with its link", first.status,
			first.body)
	}
	issued := only[types.IAMPasswordResetIssued](t, r.audit)
	if !issued.First || issued.Credential != first.body["credential"] ||
		issued.Person != first.body["id"] || issued.By != "founder" {
		t.Errorf("the create announced %+v, want its first link, by its caller",
			issued)
	}

	r.writer.collapsed = map[string]bool{"create": true}
	again := r.asWith(administrator(), http.MethodPost, "/iam/people", body,
		http.Header{opkey.Header: {key}})
	if again.status != http.StatusCreated || again.body["url"] != first.body["url"] ||
		again.body["id"] != first.body["id"] {
		t.Errorf("the retry answered %d %v, want the first attempt's person and "+
			"link %v", again.status, again.body, first.body["url"])
	}
	if seen := r.audit.all(); len(seen) != 1 {
		t.Errorf("the retry announced again: %#v", seen)
	}

	r.writer.linkClosed = true
	closed := r.asWith(administrator(), http.MethodPost, "/iam/people", body,
		http.Header{opkey.Header: {key}})
	detail, _ := closed.body["detail"].(string)
	if closed.status != http.StatusCreated || closed.body["url"] != nil ||
		!strings.Contains(detail, "/password-reset") {
		t.Errorf("a retry whose link no longer opens answered %d %v, want 201 "+
			"with no link and the reset named", closed.status, closed.body)
	}
}

// EVERY 503 THIS SURFACE ANSWERS SAYS WHETHER TO COME BACK, BECAUSE NOTHING
// HERE SPELLS ONE ITSELF OR PICKS ITS HINT WITHOUT ITS CAUSE.
//
// The same gate internal/api/authapi holds itself to: three sites here spelled
// a bare 503 through FailWith, and a behavioural case per site says nothing
// about the next one. No file in this package names the status, so
// httpjson.Unavailable and httpjson.UnavailableWith — which pair it with the
// header — are the only ways to answer one. And no file names the bare hint:
// every site asks auth.RetryIdentity with the 503's cause, so a refusal no
// wait clears carries no Retry-After here as it carries none on /worklet.
func TestEveryUnavailableAnswerHereSaysWhetherToComeBack(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		checked++
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "http" &&
					n.Sel.Name == "StatusServiceUnavailable" {
					t.Errorf("%s spells a 503 itself; answer it with "+
						"httpjson.Unavailable or UnavailableWith, which carry "+
						"the Retry-After", fset.Position(n.Pos()))
				}
				if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == "auth" &&
					n.Sel.Name == "RetryIdentitySeconds" {
					t.Errorf("%s takes the identity hint whatever caused the "+
						"503; ask auth.RetryIdentity with the cause, nil where "+
						"there is none", fset.Position(n.Pos()))
				}
			case *ast.BasicLit:
				if n.Kind == token.INT && n.Value == "503" {
					t.Errorf("%s spells a 503 as a literal", fset.Position(n.Pos()))
				}
			}
			return true
		})
	}
	// THE CONTROL: a glob that matched nothing would pass every rule.
	if checked < 5 {
		t.Fatalf("checked %d source files, which is not this package", checked)
	}
}

// A REUSED KEY IS ANSWERED AS EVERY SURFACE THAT TAKES A KEY ANSWERS ONE:
// `409 invalid_input` naming the header as the field to change, with the
// operation it was sent under. It was `bad_params` here, whose sentence is about
// a query parameter, while the act route answered the same refusal
// `invalid_input`, so one gesture read two ways under two codes. Both of the
// directory's reused keys are held: the state log's, told in [opkey.Reused],
// and the directory's own decide's, told in its own sentence, which says what
// the key already did.
//
// Mutation: answer either with `bad_params` again, or drop the field, and its
// row goes red.
func TestAReusedKeyIsAnsweredAsEverySurfaceTakingAKeyAnswersIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		says string
	}{
		{"the state log's", fmt.Errorf("%w: %w", iamdomain.ErrOperationReused,
			&statelog.Unavailable{Reason: statelog.ReasonOpReused,
				Detail: `operation "op" landed on crewlet.iam.directory at 3:4`}), opkey.Reused},
		{"the directory's own", fmt.Errorf("%w: the invitation it sent has "+
			"expired. Send a new one with a new key", iamdomain.ErrOperationReused),
			"Send a new one with a new key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.err = tc.err
			got := r.as(administrator(), http.MethodDelete,
				"/iam/people/"+bob.String()+"/sessions", nil)
			detail, _ := got.body["detail"].(string)
			if got.status != http.StatusConflict || got.body["error"] != "invalid_input" ||
				got.body["field"] != opkey.Header || got.body["op_id"] == nil ||
				!strings.Contains(detail, tc.says) {
				t.Errorf("answered %d %v, want 409 invalid_input naming %s and the "+
					"op_id, with a detail saying %q", got.status, got.body, opkey.Header,
					tc.says)
			}
		})
	}
}

// A CREATE THAT LANDED AND CANNOT BE READ BACK HERE IS TOLD AS LANDED.
//
// A retry on a node that has not applied the create finds the person (or
// invitation) absent, so the link cannot be handed back until the rows arrive.
// Told as a condition of the node, it reads as a create that did not land, and
// a client replacing its key on anything but an unknown outcome retries under a
// new key, refused by the address and seat the first attempt holds: the link
// is lost. So it says what landed, carries the write's own outcome (never
// `unknown`) beside the op id to resend under, and names the person made.
//
// Mutation: drop the NotReadBack arm from answer, and both rows answer the
// condition's sentence with no outcome.
func TestACreateThatLandedAndCannotBeReadBackIsToldAsLanded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target string
		invitation   bool
		says         string
	}{
		{"a person's create", "/iam/people", false, "They were added, but this " +
			"node can't show their first password link yet. Send the same " +
			"request again in a moment to get it."},
		{"an invitation", "/iam/invitations", true, "The invitation was sent, " +
			"but this node can't show its link yet. Send the same request " +
			"again in a moment to get it."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.err = &iamdomain.NotReadBack{Invitation: tc.invitation,
				Result: statelog.Result{Outcome: statelog.OutcomePending}}
			got := r.as(administrator(), http.MethodPost, tc.target,
				map[string]any{"email": "dana@example.com", "seat": "sre",
					"grants": iam.Apps})
			if got.status != http.StatusServiceUnavailable ||
				got.body["detail"] != tc.says ||
				got.body["outcome"] != string(statelog.OutcomePending) ||
				got.body["op_id"] == nil || got.header.Get("Retry-After") == "" {
				t.Errorf("answered %d %v (Retry-After %q), want 503 saying %q with "+
					"the outcome, the op id and a hint", got.status, got.body,
					got.header.Get("Retry-After"), tc.says)
			}
			if _, named := got.body["id"]; named == tc.invitation {
				t.Errorf("the answer names the person it made: %v, want %v",
					named, !tc.invitation)
			}
		})
	}
}

// A READ THE STATE LOG REFUSED IS TOLD IN ITS OWN WORDS TOO, as a write is.
//
// The directory's reads answered every refusal "Can't check who you are right
// now. Try again in a moment.", which on a listing was not about who the
// caller is, and for a refusal no wait clears asked for a wait under no
// Retry-After — while a write of the same surface told the same refusal in the
// state log's sentence. Reads keep their code and now carry that sentence,
// whose advice agrees with the hint; the control clears and keeps one.
//
// Mutation: answer the read's 503 without the refusal's sentence and both rows
// go red.
func TestAReadTheStateLogRefusedIsToldInItsOwnWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"a log at its ceiling", &statelog.Refused{Code: statelog.RefuseLogFull,
			Level: statelog.ReadSession, Detail: "raise stream.identity_max_bytes"}, false},
		{"a node behind its log", &statelog.Refused{Code: statelog.RefuseBehind,
			Level: statelog.ReadSession, Detail: "400 records behind",
			RetryAfter: 3 * time.Second}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.directory.err = fmt.Errorf("iamdomain: list people: %w", tc.err)
			got := r.as(administrator(), http.MethodGet, "/iam/people", nil)
			said, _ := statelog.ConditionSentence(tc.err)
			if got.status != http.StatusServiceUnavailable ||
				got.body["error"] != "identity_unavailable" || got.body["detail"] != said ||
				(got.header.Get("Retry-After") != "") != tc.retry {
				t.Errorf("answered %d %v (Retry-After %q), want 503 identity_unavailable "+
					"saying %q", got.status, got.body, got.header.Get("Retry-After"), said)
			}
		})
	}
}
