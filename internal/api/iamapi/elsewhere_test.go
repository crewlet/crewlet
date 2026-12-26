package iamapi_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/iamapi"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A NODE WHOSE OWN COPY IS OUT TAKES AN EDIT EVERY STEP OF WHICH ANOTHER NODE
// MAKES, a stage and permissions together too, and refuses one with a name, a login,
// a seat or another stage whole, before a first record: the suspension beside it
// would land and the rest not. A login or a seat they hold already is no step. In
// service it takes them all.
//
// Mutations: refuse at the step that needs the copy; ask whether a login is named
// and not whether it moves; leave any one arm out.
func TestAnEditWithAStepNobodyElseMakesIsRefusedWhole(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body map[string]any
		made bool
	}{
		"a suspension":               {map[string]any{"stage": "suspended"}, true},
		"a suspension and why":       {map[string]any{"stage": "suspended", "reason": "left"}, true},
		"a reactivation":             {map[string]any{"stage": "active"}, true},
		"a permission":               {map[string]any{"add_grants": []string{"doclet"}}, true},
		"a suspension and no grants": {map[string]any{"stage": "suspended", "grants": []string{}}, true},
		"the login they hold":        {map[string]any{"stage": "active", "login": "bob.sre"}, true},
		"another stage":              {map[string]any{"stage": "retired"}, false},
		"a name":                     {map[string]any{"name": "Bob"}, false},
		"a suspension and a login":   {map[string]any{"stage": "suspended", "login": "bob.gone"}, false},
		"a suspension and a seat":    {map[string]any{"stage": "suspended", "seat": "founder"}, false},
		"a suspension and a name":    {map[string]any{"stage": "suspended", "name": "Bob"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, out := range []bool{true, false} {
				r := newRig(t, func(o *iamapi.Options) { o.Elsewhere = func(context.Context) bool { return out } })
				got := r.as(administrator(), http.MethodPatch, "/iam/people/"+bob.String(), tc.body)
				if made := tc.made || !out; (got.status == http.StatusOK) != made || (len(r.writer.calls) > 0) != made {
					t.Errorf("out %v: answered %d %v after %v, want it made = %v", out, got.status, got.body,
						r.writer.calls, made)
				}
				if !tc.made && out && (got.status != http.StatusServiceUnavailable || got.header.Get("Retry-After") != "" ||
					got.body["op_id"] == nil) {
					t.Errorf("the refusal is %d %v %v, want a 503 with its op id and no wait named", got.status,
						got.header, got.body)
				}
			}
		})
	}
}

// A CHANGE REFUSED ON ANOTHER NODE'S ROWS IS ANSWERED AS THE ROUTE'S OWN REFUSAL,
// with the reason that is true there; on newer rows than the caller's it is asked
// again, with the operation it was asked under; and one no other node makes
// names no wait. Mutation: drop either arm of answer, and the refusal is a fault.
func TestAChangeRefusedElsewhereIsAnsweredAsOneRefusedHere(t *testing.T) {
	t.Parallel()
	missing := authz.Refused{Reason: authz.ReasonNoGrant, Grants: []iam.Grant{iam.GrantAdmin}}
	newer := missing
	newer.Newer = true
	for name, tc := range map[string]struct {
		refusal error
		status  int
		code    httpjson.Code
		reason  any
		waits   bool
	}{
		"a permission gone":  {&missing, http.StatusForbidden, httpjson.CodeUnauthorized, string(authz.ReasonNoGrant), false},
		"on newer rows":      {&newer, http.StatusServiceUnavailable, httpjson.CodeUnavailable, nil, true},
		"a caller gone":      {&authz.Refused{Over: true}, http.StatusUnauthorized, httpjson.CodeInvalidToken, nil, false},
		"needs its own copy": {iamdomain.ErrOwnCopyNeeded, http.StatusServiceUnavailable, httpjson.CodeUnavailable, nil, false},
		"nobody made it": {errors.Join(statelog.ErrUnavailable), http.StatusServiceUnavailable,
			httpjson.CodeUnavailable, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.writer.refusals = map[string]error{"stage": tc.refusal}
			got := r.as(administrator(), http.MethodPatch, "/iam/people/"+bob.String(),
				map[string]any{"stage": "suspended"})
			if got.status != tc.status || got.body["error"] != string(tc.code) || got.body[authz.DetailReason] != tc.reason {
				t.Errorf("answered %d %v, want %d %s", got.status, got.body, tc.status, tc.code)
			}
			if waits := got.header.Get("Retry-After") != ""; waits != tc.waits {
				t.Errorf("a wait is named = %v, want %v", waits, tc.waits)
			}
			if tc.status == http.StatusServiceUnavailable && got.body["op_id"] == nil {
				t.Errorf("%v names no operation to ask again under", got.body)
			}
		})
	}
}
