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
// MAKES, a name, a login, a seat, a stage and permissions together too, and refuses
// one with another stage whole, before a first record: the change of login beside it
// would land and the stage not. In service it takes them all.
//
// Mutation: refuse at the step that needs the copy.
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
		"a name":                     {map[string]any{"name": "Bob"}, true},
		"a suspension and a login":   {map[string]any{"stage": "suspended", "login": "bob.gone"}, true},
		"a suspension and a seat":    {map[string]any{"stage": "suspended", "seat": "founder"}, true},
		"a suspension and a name":    {map[string]any{"stage": "suspended", "name": "Bob"}, true},
		"another stage":              {map[string]any{"stage": "retired"}, false},
		"another stage and a login":  {map[string]any{"stage": "retired", "login": "bob.gone"}, false},
		"another stage and a name":   {map[string]any{"stage": "retired", "name": "Bob"}, false},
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

// WHILE THE OWN COPY IS OUT, A LOGIN AND A SEAT THE DIRECTORY SHOWS ALREADY ARE SENT
// TOO, since the edit may be one sent again after a lost answer; in service nothing is
// written for them. Mutation: send only what differs.
func TestAnEditTheDirectoryShowsAlreadyIsSentWhileTheCopyIsOut(t *testing.T) {
	t.Parallel()
	for _, out := range []bool{true, false} {
		r := newRig(t, func(o *iamapi.Options) { o.Elsewhere = func(context.Context) bool { return out } })
		held := r.directory.people[bob.String()]
		got := r.as(administrator(), http.MethodPatch, "/iam/people/"+bob.String(),
			map[string]any{"login": held.Login, "seat": held.Seat})
		sent := len(r.writer.identity) == 1 && r.writer.identity[0].Login != nil && r.writer.identity[0].Seat != nil
		if got.status != http.StatusOK || sent != out || !out && len(r.writer.calls) != 0 {
			t.Errorf("out %v: answered %d %v, sent %+v", out, got.status, got.body, r.writer.identity)
		}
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
