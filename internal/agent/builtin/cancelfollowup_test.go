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
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// canceller is a [builtin.FollowUpCanceller] answering err, or else a cancel
// applied; asked records each cancel it was asked for.
type canceller struct {
	err   error
	asked []string
	// pending is what the seat holds, which a person's cancel reads for
	// whom each works for; readErr fails that read.
	pending []executordomain.FollowUp
	readErr error
}

func (c *canceller) FollowUps(context.Context, string, statelog.Freshness) ([]executordomain.FollowUp, error) {
	return c.pending, c.readErr
}

func (c *canceller) CancelFollowUp(_ context.Context, by iam.Actor, handle string,
	id uuid.UUID) (statelog.Result, error) {
	c.asked = append(c.asked, fmt.Sprintf("%s:%s:%s:%s", handle, id, by.Kind, by.Name))
	if c.err != nil {
		return statelog.Result{}, c.err
	}
	return statelog.Result{Outcome: statelog.OutcomeApplied}, nil
}

// cancelTool is the operator catalogue's cancel_followup over c, called as
// caller and decided by the real authority table over [seatLeads].
func cancelTool(t *testing.T, c *canceller, caller iam.Principal) (tools.Callable, context.Context) {
	t.Helper()
	o := organization(t)
	for _, tool := range builtin.OperatorTools(builtin.OperatorDeps{
		FollowUps: builtin.FollowUpCancelDeps{Canceller: c,
			Org: func() *org.Organization { return o }, Actor: builtin.PrincipalActor},
		Authorize: builtin.Decide(seatLeads, fleettime.New(nil, nil)),
	}) {
		if tool.Name() == builtin.CancelFollowUpTool {
			return tool, builtin.OutsideAnyTurn(iam.WithPrincipal(context.Background(), caller))
		}
	}
	t.Fatal("the operator catalogue serves no cancel_followup with a canceller wired")
	return nil, nil
}

const followUpID = "0192f3c4-1d2e-7a8b-9c0d-1e2f3a4b5c70"

// A PERSON CANCELS A SEAT'S FOLLOW-UP AS ITS LEAD, AN ADMIN OR WHOM IT WORKS
// FOR (ADR-0212): when a seat's later turns start is a person's decision
// about it, decided on the seat the handle resolves to, so a colleague, a
// person another follow-up works for, and another seat however granted or
// worked for, are refused before anything is asked of the engine, and the
// person is what the engine is handed to record.
//
// Mutation: decide on another action, admit another seat, name whom another
// follow-up works for, or hand the engine the system as its actor, and a case
// goes red.
func TestAPersonCancelsAFollowUpAsTheSeatsLeadAnAdminOrWhomItWorksFor(t *testing.T) {
	t.Parallel()
	forSeat := func(id, seat string) executordomain.FollowUp {
		return executordomain.FollowUp{ID: uuid.MustParse(id), Handle: "agent-cto",
			WorkingFor: &types.WorkingFor{Kind: types.WorkingForSeat, Seat: seat, Grants: &[]iam.Grant{}}}
	}
	other := uuid.NewString()
	for _, tc := range []struct {
		name    string
		caller  iam.Principal
		pending []executordomain.FollowUp
		allowed bool
	}{
		{"the seat's lead", boundTo("jane"), nil, true},
		{"an admin", boundTo("ops", iam.GrantAdmin), nil, true},
		{"the person it works for", boundTo("sam"), []executordomain.FollowUp{forSeat(followUpID, "sam")}, true},
		{"a colleague who leads nobody", boundTo("sam", iam.Apps...), nil, false},
		{"a person another follow-up works for", boundTo("sam"),
			[]executordomain.FollowUp{forSeat(other, "sam"), forSeat(followUpID, "jane")}, false},
		{"a seat holding admin", iam.Principal{ID: uuid.New(), Kind: iam.KindSeat, Login: "agent-ceo",
			Seat: "agent-ceo", Stage: iam.StageActive, Grants: iam.AllGrants}, nil, false},
		{"a seat it works for", iam.Principal{ID: uuid.New(), Kind: iam.KindSeat, Login: "agent-ceo",
			Seat: "agent-ceo", Stage: iam.StageActive}, []executordomain.FollowUp{forSeat(followUpID, "agent-ceo")},
			false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &canceller{pending: tc.pending}
			tool, ctx := cancelTool(t, c, tc.caller)
			res, err := tool.Call(ctx, map[string]any{"handle": "@agent-cto", "followup_id": followUpID})
			if err != nil {
				t.Fatal(err)
			}
			if !tc.allowed {
				if !res.Failed || !errors.Is(res.Cause, builtin.ErrRefused) ||
					tools.RefusalOf(res) != tools.RefusalForbidden || len(c.asked) != 0 {
					t.Errorf("%s was answered %+v and the engine asked %v, want the authority's refusal "+
						"and nothing asked", tc.name, res, c.asked)
				}
				return
			}
			var out map[string]any
			if res.Failed || json.Unmarshal([]byte(res.Output), &out) != nil || out["outcome"] != "applied" ||
				out["followup_id"] != followUpID {
				t.Fatalf("%s was answered %+v, want the cancel applied", tc.name, res)
			}
			want := fmt.Sprintf("agent-cto:%s:%s:%s", followUpID, iam.ActorHuman, tc.caller.Seat)
			if len(c.asked) != 1 || c.asked[0] != want {
				t.Errorf("the engine was asked %v, want once, %s, as the person", c.asked, want)
			}
		})
	}
}

// A CANCEL THE ENGINE REFUSES IS ANSWERED IN ITS CLASS: a follow-up not
// pending is not found; a fleet a node of which reads no follow-up yet is
// unavailable, a wait clearing it, its reason told; an id that is no id is
// the caller's argument to correct, and nothing is asked.
//
// Mutation: answer the not-yet as a fault, or parse no id.
func TestACancelTheEngineRefusesSaysWhy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		id    string
		err   error
		class tools.Refusal
		says  string
	}{
		{followUpID, fmt.Errorf("%w: gone", executordomain.ErrNotFound), tools.RefusalNotFound,
			"no pending follow-up"},
		{followUpID, fmt.Errorf("%w: node data-b reads the executor log to record version 21",
			builtin.ErrFollowUpsNotYet), tools.RefusalUnavailable, "record version 21"},
		{"tomorrow", nil, tools.RefusalInvalid, "followup_id"},
	} {
		c := &canceller{err: tc.err}
		tool, ctx := cancelTool(t, c, boundTo("jane"))
		res, err := tool.Call(ctx, map[string]any{"handle": "agent-cto", "followup_id": tc.id})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Failed || tools.RefusalOf(res) != tc.class || !strings.Contains(res.Output, tc.says) {
			t.Errorf("a cancel of %q refused %v was answered %+v, want %s saying %q", tc.id, tc.err, res,
				tc.class, tc.says)
		}
		if tc.err == nil && len(c.asked) != 0 {
			t.Errorf("a cancel of %q asked the engine %v", tc.id, c.asked)
		}
	}
}

// A PERSON'S CANCEL READS WHOM THE FOLLOW-UP WORKS FOR ONLY WHERE THE SEAT'S
// ARMS REFUSED THEM: the seat's lead cancels with the read failing, and a
// colleague whose read failed cancels nothing and is told it failed, never
// refused. Mutation: read before deciding, or read the failure as a refusal,
// and a case goes red.
func TestAPersonsCancelReadsWhomItWorksForOnlyWhereRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		caller  iam.Principal
		cancels bool
	}{
		{boundTo("jane"), true},
		{boundTo("sam"), false},
	} {
		c := &canceller{readErr: errors.New("the estate is unreachable")}
		tool, ctx := cancelTool(t, c, tc.caller)
		res, err := tool.Call(ctx, map[string]any{"handle": "agent-cto", "followup_id": followUpID})
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case tc.cancels && (res.Failed || len(c.asked) != 1):
			t.Errorf("%s with the read failing was answered %+v and asked %v, want it cancelled",
				tc.caller.Seat, res, c.asked)
		case !tc.cancels && (!res.Failed || errors.Is(res.Cause, builtin.ErrRefused) ||
			!strings.Contains(res.Output, "Nothing was cancelled") || len(c.asked) != 0):
			t.Errorf("%s with the read failing was answered %+v and asked %v, want a failure "+
				"cancelling nothing", tc.caller.Seat, res, c.asked)
		}
	}
}
