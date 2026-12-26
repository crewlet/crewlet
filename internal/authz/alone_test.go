package authz_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
)

// WHAT THE ENGINE'S OWN PRINCIPAL MAY DO WITH NOBODY ASKED (ADR-3361).
//
// The Advisor's model decides what to ask for, and it has read words strangers
// wrote, so the table is what bounds it: these cases hold the column to its one
// list and the bar to the column.

// engineItself is the Advisor as it asks the engine's own routes, given every
// permission and a fresh proof, so the only thing that can refuse it here is
// being the engine.
func engineItself() iam.Principal {
	return proved(iam.Principal{ID: uuid.New(), Login: "engine:advisor", Kind: iam.KindEngine,
		Stage: iam.StageActive, Grants: iam.AllGrants})
}

// THE VERBS THE ADVISOR TAKES ALONE ARE EXACTLY THE INTENDED SET, each one that
// a wrong moment or a wrong name cannot make harmful.
//
// PINNED VERB BY VERB, because each entry is a reviewer's decision that no
// person needs to look first: nothing here writes the company or a credential,
// ends what serves, asks for a proof or needs somebody present. A restart, which
// ends every session of a server, and a clear, which takes the caller's word
// against the vendor's, are the two neighbours that stay a person's.
//
// Mutation: mark `tools.restart`, `models.clear` or `tools.draft` alone, or drop
// one of the five, and this names it.
func TestTheVerbsTheAdvisorTakesAloneAreExactlyTheIntendedSet(t *testing.T) {
	t.Parallel()
	want := []authz.Action{authz.ActionCodeRepair, authz.ActionModelsCheck, authz.ActionModelsRetry,
		authz.ActionToolsCheck, authz.ActionToolsRetry}
	var got []authz.Action
	for _, a := range authz.Actions() {
		alone, known := authz.AloneOf(a)
		if !known {
			t.Errorf("%s is in the table and AloneOf does not know it", a)
		}
		if !alone {
			continue
		}
		got = append(got, a)
		assist, _ := authz.AssistOf(a)
		class, _ := authz.ClassOf(a)
		recency, _ := authz.RecencyOf(a)
		presence, _ := authz.PresenceOf(a)
		human, _ := authz.HumanOnlyOf(a)
		irreversible, _ := authz.IrreversibleOf(a)
		if assist != authz.AssistApprove || class != authz.ClassAdmin || recency != iam.RecencyAny ||
			presence != authz.PresenceOptional || human || irreversible {
			t.Errorf("%s may be taken alone and is %q to the assistant, decided by %q at %q, presence %q, "+
				"human-only %v, irreversible %v: only an administrator's act that asks for nobody and "+
				"undoes nothing is taken with nobody asked", a, assist, class, recency, presence, human,
				irreversible)
		}
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the Advisor takes %v alone, want %v: a verb joins or leaves the list in a reviewed "+
			"diff here", got, want)
	}
	if _, known := authz.AloneOf("no.such.verb"); known {
		t.Error("AloneOf knows a verb the table has no row for")
	}
}

// THE ENGINE'S OWN REQUEST TAKES WHAT READS AND WHAT IT MAY DO ALONE, AND
// NOTHING ELSE, whatever permissions it holds.
//
// Every verb about every object, asked at a fresh proof: refused `not_alone`
// unless the verb reads (never one on the human-only list or needing a person
// present) or is on the list above. A person holding the same is admitted on many
// of the refused, so what refuses is being the engine. A bar asked earlier, and
// an artifact it has no relation to, keep their own answer.
//
// Mutation: drop the bar, or read the row's own class in place of the composed one
// (`secrets.reveal` reads as a read).
func TestTheEnginesOwnRequestTakesReadsAndItsListAlone(t *testing.T) {
	t.Parallel()
	engine, keyboard := engineItself(), assistant()
	taken, refusedToItAlone := map[authz.Action]bool{}, map[authz.Action]bool{}
	for _, a := range authz.Actions() {
		assist, _ := authz.AssistOf(a)
		alone, _ := authz.AloneOf(a)
		presence, _ := authz.PresenceOf(a)
		may := alone || assist == authz.AssistRead && presence == authz.PresenceOptional
		for name, object := range assistObjects(keyboard) {
			got := authz.Decide(t.Context(), engine, a, object, nimbus(), decidedOn)
			switch {
			case may && got.Reason == authz.ReasonNotAlone:
				t.Errorf("%s about %s is refused the engine as not alone, and it may take it", a, name)
			case may:
				taken[a] = taken[a] || got.Allowed
			case got.Allowed:
				t.Errorf("%s about %s was admitted to the engine with nobody asked", a, name)
			case got.Reason != authz.ReasonNotAlone && got.Reason != authz.ReasonSeatOnly &&
				got.Reason != authz.ReasonUnseated && got.Reason != authz.ReasonTokenRefused &&
				got.Reason != authz.ReasonNotShared:
				t.Errorf("%s about %s refused the engine %q, want %q", a, name, got.Reason,
					authz.ReasonNotAlone)
			case got.Reason == authz.ReasonNotAlone && len(got.Grants) != 0:
				t.Errorf("%s refused the engine naming the grants %v, and none would change it", a, got.Grants)
			default:
				if authz.Decide(t.Context(), keyboard, a, object, nimbus(), decidedOn).Allowed {
					refusedToItAlone[a] = true
				}
			}
		}
		if alone && !taken[a] {
			t.Errorf("%s is on the list and the engine was admitted to it on nothing", a)
		}
	}
	if len(taken) < 10 || len(refusedToItAlone) < 40 {
		t.Fatalf("the engine was admitted to %d verbs and refused %d a person is admitted to, so this walk "+
			"certifies too little", len(taken), len(refusedToItAlone))
	}
	for _, a := range []authz.Action{authz.ActionSecretReveal, authz.ActionConfigWrite, authz.ActionToolsRestart,
		authz.ActionModelsClear, authz.ActionToolsDraft, authz.ActionFleetOperate, authz.ActionFleetTrust,
		authz.ActionAdvisorAlone} {
		if !refusedToItAlone[a] {
			t.Errorf("%s was not refused to the engine where a person is admitted", a)
		}
	}
}

// ON A ROUTE, THE ENGINE'S OWN REQUEST SENDS A WRITE'S METHOD ONLY ON A VERB IT
// MAY TAKE ALONE: a POST decided by a verb that reads still does something, and
// a check of a write (`dry_run`) is refused with the write.
//
// Mutation: drop the guard's method arm and the POST on `tools.read` is
// admitted.
func TestTheEnginesOwnRequestSendsAWriteOnlyOnItsList(t *testing.T) {
	t.Parallel()
	guard := authz.ContextGuard(authz.NoChart{}, fleettime.New(nil, nil))
	for _, c := range []struct {
		method, target string
		policy         authz.Policy
		allowed        bool
	}{
		{http.MethodGet, "http://x/mcp-servers/tracker", authz.Policy{Action: authz.ActionToolsRead}, true},
		{http.MethodPost, "http://x/mcp-servers/tracker/retry", authz.Policy{Action: authz.ActionToolsRetry}, true},
		{http.MethodPost, "http://x/llm/providers/fast/check", authz.Policy{Action: authz.ActionModelsCheck}, true},
		{http.MethodPost, "http://x/gitlet/repair", authz.Policy{Action: authz.ActionCodeRepair}, true},
		{http.MethodPost, "http://x/gitlet/repos/web/verify", authz.Policy{Action: authz.ActionFleetOperate}, false},
		{http.MethodPost, "http://x/anything", authz.Policy{Action: authz.ActionToolsRead}, false},
		{http.MethodPost, "http://x/mcp-servers/tracker/restart", authz.Policy{Action: authz.ActionToolsRestart}, false},
		{http.MethodPut, "http://x/config?dry_run=true", authz.Policy{Action: authz.ActionConfigWrite}.Checked(), false},
	} {
		r := httptest.NewRequest(c.method, c.target, nil)
		r = r.WithContext(iam.WithPrincipal(r.Context(), engineItself()))
		got := guard(r, c.policy)
		if got.Allowed != c.allowed || !c.allowed && got.Reason != authz.ReasonNotAlone {
			t.Errorf("%s %s on %s decided %+v, want admitted %v", c.method, c.target, c.policy.Action, got,
				c.allowed)
		}
	}
}

// WHAT THE ADVISOR MAY DO UNASKED IS A PERSON'S TO CHANGE, AND SO IS WHAT A NODE
// TRUSTS: an administrator's at a fresh proof, and never a machine token's, Ask
// Crewlet's with an approved request, an agent's seat's or the engine's itself,
// each holding everything.
//
// Mutation: drop either row's presence, take it off the human-only list, or drop
// its `humanOnly`, and a case here is admitted.
func TestWhatHoldsItsOwnAIInIsAPersonsToChange(t *testing.T) {
	t.Parallel()
	present := person("ana.admin", iam.GrantAdmin)
	stale := present
	stale.ReauthAt = fleettime.Lapse{}
	for name, c := range map[string]struct {
		p    iam.Principal
		want authz.Reason
	}{
		"an administrator present":                 {present, authz.ReasonGrant},
		"an administrator with an old proof":       {stale, authz.ReasonStepUp},
		"a member":                                 {person("jane.doe", iam.Apps...), authz.ReasonNoGrant},
		"their machine token":                      {throughToken(present), authz.ReasonTokenRefused},
		"Ask Crewlet with an approved request":     {assisted(present, iam.AssistScopeExec), authz.ReasonAssistRefused},
		"an agent's seat holding every permission": {proved(seat("cto", iam.AllGrants...)), authz.ReasonSeatRefused},
		"the engine itself":                        {engineItself(), authz.ReasonNotAlone},
	} {
		for _, verb := range []authz.Action{authz.ActionAdvisorAlone, authz.ActionFleetTrust} {
			got := authz.Decide(t.Context(), c.p, verb, authz.Object{Kind: authz.KindCompany}, authz.NoChart{}, decidedOn)
			if got.Allowed != (c.want == authz.ReasonGrant) || got.Reason != c.want {
				t.Errorf("%s decided %+v on %s, want %q", name, got, verb, c.want)
			}
		}
	}
}
