package configapi_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
)

// WHETHER THE ADVISOR MAY ACT UNASKED IS CHANGED BY A PERSON ALONE, ON EVERY
// WRITE THAT CARRIES IT.
//
// Turned off, on, or taken out of the document (whose default is on), by an
// administrator's machine token or by Ask Crewlet with its person's approval:
// refused naming the setting, a check included, and nothing is written. The same
// writes land for an administrator at a keyboard, and one that leaves it meaning
// what it meant is the token's to make.
//
// Mutation: drop the check, ask it only of a write that turns it on, compare the
// spellings in place of what they mean, or skip it on a dry run.
func TestWhatTheAdvisorMayDoUnaskedIsChangedByAPersonAlone(t *testing.T) {
	t.Parallel()
	s := newSurface(t)
	base := s.seed(t, raiseDoc)
	assistant := adminPerson()
	assistant.Via, assistant.AssistScope = iam.AssistName(uuid.Must(uuid.NewV7())), iam.AssistScopeExec
	patch := func(p iam.Principal, body, query string) (int, map[string]any) {
		res := doAs(t, s, p, http.MethodPatch, "/config"+query, body, map[string]string{"X-Summary": "a change"})
		return res.Code, decode(t, res)
	}
	refused := func(state, body string) {
		t.Helper()
		before, _, err := s.active(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for name, c := range map[string]struct {
			p            iam.Principal
			query        string
			code, reason string
		}{
			"a machine token":              {adminToken(), "", string(httpjson.CodeTokenRefused), string(authz.ReasonTokenRefused)},
			"a machine token's check":      {adminToken(), "?dry_run=true", string(httpjson.CodeTokenRefused), string(authz.ReasonTokenRefused)},
			"Ask Crewlet with an approval": {assistant, "", string(httpjson.CodeUnauthorized), string(authz.ReasonAssistRefused)},
		} {
			code, answer := patch(c.p, body, c.query)
			if code != http.StatusForbidden || answer["error"] != c.code || answer[authz.DetailReason] != c.reason ||
				answer["path"] != "advisor.acts_alone" {
				t.Errorf("%s, %s: %d %v, want 403 %s naming the setting", state, name, code, answer, c.code)
			}
			if c.p.Via == assistant.Via && answer["detail"] != authz.AssistNeverSentence(authz.ActionAdvisorAlone) {
				t.Errorf("%s: Ask Crewlet is told %v", state, answer["detail"])
			}
		}
		if after, _, _ := s.active(t.Context()); after.ID != before.ID {
			t.Errorf("%s: a refused write left the revision %s, was %s", state, after.ID, before.ID)
		}
	}
	taken := func(state string, p iam.Principal, body string) {
		t.Helper()
		if code, answer := patch(p, body, ""); code/100 != 2 {
			t.Fatalf("%s = %d %v, want it written", state, code, answer)
		}
	}

	const off, on, absent = `{"advisor":{"acts_alone":false}}`, `{"advisor":{"acts_alone":true}}`, `{"advisor":{"acts_alone":null}}`
	refused("off from the default", off)
	taken("the default spelled out by a token", adminToken(), on)
	taken("another setting by a token", adminToken(), `{"mission":"ship it"}`)
	refused("off from a stated yes", off)
	taken("off by a person", adminPerson(), off)
	refused("back on", on)
	refused("back to the default by taking the setting out", absent)
	taken("the same no resent by a token", adminToken(), off)
	taken("back on by a person", adminPerson(), on)
	if rev, _, _ := s.active(t.Context()); rev.ID == base {
		t.Fatal("no write landed, so every refusal above certifies nothing")
	}
}

// A FIRST DOCUMENT DECIDES IT FOR WHOEVER MAY WRITE ONE, AND A DOCUMENT NOBODY
// CAN READ IS NOT TAKEN FOR ONE THAT SAID YES.
//
// With nothing active, a machine token creates a company that says no. Over an
// active revision stored without a seal, what it said is unknown, so replacing
// it is a person's whatever the new document says.
//
// Mutation: judge the first document against the default, or read an unread one
// as the default, and a half here fails.
func TestAFirstDocumentDecidesWhatTheAdvisorMayDo(t *testing.T) {
	t.Parallel()
	const doc = `{"name":"Acme","providers":{"llm":{"zulu":{"model":"claude-sonnet-5"}}},"advisor":{"acts_alone":%s},` +
		`"roles":[{"name":"Owner","handle":"owner","kind":"human"}]}`
	with := func(v string) string { return strings.Replace(doc, "%s", v, 1) }
	summary := map[string]string{"X-Summary": "a company"}
	first := newSurface(t)
	if res := doAs(t, first, adminToken(), http.MethodPut, "/config", with("false"), summary); res.Code/100 != 2 {
		t.Errorf("a token's first document = %d %s", res.Code, res.Body)
	}
	replaced := newSurface(t)
	replaced.seedUnsealed(t, raiseDoc)
	if res := doAs(t, replaced, adminToken(), http.MethodPut, "/config", with("true"), summary); res.Code != http.StatusForbidden ||
		decode(t, res)["path"] != "advisor.acts_alone" {
		t.Errorf("a token over a document nobody can read = %d %s, want it a person's", res.Code, res.Body)
	}
	if res := doAs(t, replaced, adminPerson(), http.MethodPut, "/config", with("true"), summary); res.Code/100 != 2 {
		t.Errorf("a person over a document nobody can read = %d %s", res.Code, res.Body)
	}
}

// A COMPANY WRITTEN FROM OUTSIDE CARRIES IT, through the token of whoever runs the engine: the
// Kubernetes operator's document turns it off and on again, on a company nobody else may write.
//
// Mutation: ask for a person's own session, or refuse every credential that is no person's, and
// this fails.
func TestAnOperatorsDocumentSaysWhatTheAdvisorMayDo(t *testing.T) {
	t.Parallel()
	s, was := managedSurface(t, "operator")
	for _, may := range []string{"false", "true", "null"} {
		res := doAs(t, s, tierA("operator"), http.MethodPatch, "/config", `{"advisor":{"acts_alone":`+may+`}}`,
			map[string]string{"X-Summary": "the operator's document"})
		now := s.activeID(t)
		if res.Code/100 != 2 || now == was {
			t.Fatalf("acts_alone: %s in the operator's document = %d %s, and the revision went from %s to %s", may, res.Code,
				res.Body, was, now)
		}
		was = now
	}
}
