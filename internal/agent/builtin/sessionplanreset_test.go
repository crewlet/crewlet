package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// resetter is a [builtin.SessionPlanResetter] answering err, or else a reset
// applied; asked records each reset it was asked for.
type resetter struct {
	err   error
	asked []string
}

func (r *resetter) ResetSessionPlans(_ context.Context, by iam.Actor, handle,
	turnID string) (builtin.PlansReset, error) {
	r.asked = append(r.asked, fmt.Sprintf("%s:%s:%s:%s", handle, turnID, by.Kind, by.Name))
	if r.err != nil {
		return builtin.PlansReset{}, r.err
	}
	return builtin.PlansReset{Turn: turnID, Conversation: "chat:c", Harness: "claude-code",
		Outcome: statelog.OutcomeApplied, Recorded: true}, nil
}

// resetTool is the operator catalogue's reset_session_plans over r, called as
// caller and decided by the real authority table over [seatLeads].
func resetTool(t *testing.T, r *resetter, caller iam.Principal) (tools.Callable, context.Context) {
	t.Helper()
	o := organization(t)
	for _, tool := range builtin.OperatorTools(builtin.OperatorDeps{
		PlanResets: builtin.SessionPlanResetDeps{Resetter: r,
			Org: func() *org.Organization { return o }, Actor: builtin.PrincipalActor},
		Authorize: builtin.Decide(seatLeads, fleettime.New(nil, nil)),
	}) {
		if tool.Name() == builtin.ResetSessionPlansTool {
			return tool, builtin.OutsideAnyTurn(iam.WithPrincipal(context.Background(), caller))
		}
	}
	t.Fatal("the operator catalogue serves no reset_session_plans with a resetter wired")
	return nil, nil
}

// THE RESET IS THE SEAT'S LEADS' ALONE, or an admin's: what a seat's
// conversation works toward next is a person's decision about it, decided on
// the seat the handle resolves to, so a colleague and a seat however granted
// are refused before anything is asked of the engine, and the person is what
// the engine is handed to record.
//
// Mutation: decide on another action, serve a seat, or hand the engine the
// system as its actor, and a case goes red.
func TestTheResetIsTheSeatLeadsAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		caller  iam.Principal
		allowed bool
	}{
		{"the seat's lead", boundTo("jane"), true},
		{"an admin", boundTo("ops", iam.GrantAdmin), true},
		{"a colleague who leads nobody", boundTo("sam", iam.Apps...), false},
		{"a seat holding admin", iam.Principal{ID: uuid.New(), Kind: iam.KindSeat, Login: "agent-ceo",
			Seat: "agent-ceo", Stage: iam.StageActive, Grants: iam.AllGrants}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &resetter{}
			tool, ctx := resetTool(t, r, tc.caller)
			res, err := tool.Call(ctx, map[string]any{"handle": "@agent-cto", "turn_id": "t1"})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.allowed {
				if !res.Failed || !errors.Is(res.Cause, builtin.ErrRefused) ||
					tools.RefusalOf(res) != tools.RefusalForbidden || len(r.asked) != 0 {
					t.Errorf("%s was answered %+v and the engine asked %v, want the authority's refusal "+
						"and nothing asked", tc.name, res, r.asked)
				}
				return
			}
			var out map[string]any
			if res.Failed || json.Unmarshal([]byte(res.Output), &out) != nil || out["outcome"] != "applied" {
				t.Fatalf("%s was answered %+v, want the reset applied", tc.name, res)
			}
			want := fmt.Sprintf("agent-cto:t1:%s:%s", iam.ActorHuman, tc.caller.Seat)
			if len(r.asked) != 1 || r.asked[0] != want {
				t.Errorf("the engine was asked %v, want once, %s, as the person", r.asked, want)
			}
		})
	}
}

// A RESET THE ENGINE REFUSES IS ANSWERED IN ITS CLASS AND WORDS: a turn the
// log holds none of is not found; a session no reset reaches is invalid, its
// reason told; a fleet a node of which reads no reset yet is unavailable, a
// wait clearing it.
//
// Mutation: answer any of them as a fault, or drop the engine's reason.
func TestAResetTheEngineRefusesSaysWhy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err   error
		class tools.Refusal
		says  string
	}{
		{fmt.Errorf("%w: no row", executordomain.ErrNotFound), tools.RefusalNotFound, "no turn t1"},
		{&builtin.PlanResetRefused{Reason: builtin.ErrPlansNotResettable,
			Why: "its plans are kept in the conversation record"}, tools.RefusalInvalid,
			"kept in the conversation record"},
		{&builtin.PlanResetRefused{Reason: builtin.ErrPlanResetNotYet,
			Why: "node data-b reads the executor log to record version 18"}, tools.RefusalUnavailable,
			"record version 18"},
	} {
		tool, ctx := resetTool(t, &resetter{err: tc.err}, boundTo("jane"))
		res, err := tool.Call(ctx, map[string]any{"handle": "agent-cto", "turn_id": "t1"})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Failed || tools.RefusalOf(res) != tc.class || !strings.Contains(res.Output, tc.says) {
			t.Errorf("a reset refused %v was answered %+v, want %s saying %q", tc.err, res, tc.class, tc.says)
		}
	}
}
