package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// remover is a [builtin.SeatMemoryRemover] answering err, or else a delete
// applied, naming kept as the records it left; asked records each delete it was asked for, and by whom.
type remover struct {
	err   error
	kept  []string
	with  []string
	asked []builtin.SeatMemoryTarget
	by    []iam.Actor
}

func (r *remover) RemoveSeatMemory(_ context.Context, by iam.Actor,
	t builtin.SeatMemoryTarget) (builtin.SeatMemoryRemoved, error) {
	r.asked, r.by = append(r.asked, t), append(r.by, by)
	if r.err != nil {
		return builtin.SeatMemoryRemoved{}, r.err
	}
	return builtin.SeatMemoryRemoved{Outcome: statelog.OutcomeApplied, Recorded: true, RecordsKept: r.kept, With: r.with}, nil
}

// memoryTool is the operator catalogue's delete_seat_memory over r, called as
// caller and decided by the real authority table over [seatLeads].
func memoryTool(t *testing.T, r *remover, caller iam.Principal) (tools.Callable, context.Context) {
	t.Helper()
	return memoryToolAs(t, r, caller, builtin.PrincipalActor)
}

func memoryToolAs(t *testing.T, r *remover, caller iam.Principal,
	actor func(context.Context, *turnctx.Turn) (builtin.Actor, error)) (tools.Callable, context.Context) {
	t.Helper()
	o := organization(t)
	for _, tool := range builtin.OperatorTools(builtin.OperatorDeps{
		SeatMemory: builtin.SeatMemoryDeleteDeps{Remover: r,
			Org: func() *org.Organization { return o }, Actor: actor},
		Authorize: builtin.Decide(seatLeads, fleettime.New(nil, nil)),
	}) {
		if tool.Name() == builtin.DeleteSeatMemoryTool {
			return tool, builtin.OutsideAnyTurn(iam.WithPrincipal(context.Background(), caller))
		}
	}
	t.Fatal("the operator catalogue serves no delete_seat_memory with a remover wired")
	return nil, nil
}

// aFile is a delete of one of agent-cto's Claude Code files, named by the
// handle as typed.
func aFile() map[string]any {
	return map[string]any{"handle": "@agent-cto", "harness": "claude-code", "path": "memory/notes.md"}
}

// deleted reports whether res is a delete applied, failing the case otherwise.
func deleted(t *testing.T, res tools.Result, who string) {
	t.Helper()
	var out map[string]any
	if res.Failed || json.Unmarshal([]byte(res.Output), &out) != nil || out["outcome"] != "applied" {
		t.Fatalf("%s was answered %+v, want the delete applied", who, res)
	}
}

// refusedFor reports whether res is the authority's refusal and r was asked
// nothing.
func refusedFor(t *testing.T, res tools.Result, r *remover, who string) {
	t.Helper()
	if !res.Failed || !errors.Is(res.Cause, builtin.ErrRefused) ||
		tools.RefusalOf(res) != tools.RefusalForbidden || len(r.asked) != 0 {
		t.Errorf("%s was answered %+v and the engine asked %v, want the authority's refusal and "+
			"nothing asked", who, res, r.asked)
	}
}

// A DELETE IS THE SEAT'S OWNER'S OR LEADS' ALONE, or an admin's: what a seat's
// harness remembers is what its next run starts knowing, decided on the seat
// the handle resolves to, so a colleague is refused before anything is asked
// of the engine, and the person is what the engine is handed to record.
//
// Mutation: decide on another action, or hand the engine the system as its
// actor, and a case goes red.
func TestADeleteIsTheSeatOwnerOrLeadsAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		caller  iam.Principal
		allowed bool
	}{
		{"the seat's lead", boundTo("jane"), true},
		{"an admin", boundTo("ops", iam.GrantAdmin), true},
		{"a colleague who leads nobody", boundTo("sam", iam.Apps...), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &remover{}
			tool, ctx := memoryTool(t, r, tc.caller)
			res, err := tool.Call(ctx, aFile())
			if err != nil {
				t.Fatal(err)
			}
			if !tc.allowed {
				refusedFor(t, res, r, tc.name)
				return
			}
			deleted(t, res, tc.name)
			want := builtin.SeatMemoryTarget{Handle: "agent-cto", Harness: "claude-code", Path: "memory/notes.md"}
			if len(r.asked) != 1 || r.asked[0] != want || r.by[0].Kind != iam.ActorHuman ||
				r.by[0].Name != tc.caller.Seat {
				t.Errorf("the engine was asked %+v by %+v, want once, %+v, by the person %s", r.asked,
					r.by, want, tc.caller.Seat)
			}
		})
	}
}

// A TEXT NOT MERGED YET IS DELETED BY ITS DIGEST, the engine asked for that text and
// not for the file, and never together with an entry; one the seat does not keep is
// said to be neither the file nor an entry.
//
// Mutations, each red: drop the digest on its way to the engine; take both; name
// the file as what is missing.
func TestATextNotMergedYetIsDeletedByItsDigest(t *testing.T) {
	t.Parallel()
	r := &remover{}
	tool, ctx := memoryTool(t, r, boundTo("jane"))
	args := aFile()
	args["unmerged"] = "d1"
	res, err := tool.Call(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	deleted(t, res, "a delete of one text")
	if len(r.asked) != 1 || r.asked[0].Unmerged != "d1" || r.asked[0].Entry != "" || !strings.Contains(res.Output,
		"The file itself stands") {
		t.Errorf("the engine was asked %+v and the person told %s; want the text alone", r.asked, res.Output)
	}
	args["entry"] = "intro"
	if res, err = tool.Call(ctx, args); err != nil || !res.Failed || len(r.asked) != 1 {
		t.Errorf("an entry and a text together: %+v (%v), the engine asked %d times; want it refused unasked", res, err,
			len(r.asked))
	}
	delete(args, "entry")
	gone := &remover{err: &builtin.SeatMemoryNotHeld{Part: builtin.SeatMemoryUnmerged}}
	tool, ctx = memoryTool(t, gone, boundTo("jane"))
	if res, err = tool.Call(ctx, args); err != nil || tools.RefusalOf(res) != tools.RefusalNotFound ||
		!strings.Contains(res.Output, "not merged yet") {
		t.Errorf("a text the seat does not keep: %+v (%v); want it named not found", res, err)
	}
}

// AN AGENT CANNOT DELETE SEAT MEMORY, its own or a colleague's, however
// granted: a seat unlearning past the people who run it is the one thing the
// rule is for (humanOnly). Mutation: drop humanOnly from the rule.
func TestAnAgentCannotDeleteSeatMemory(t *testing.T) {
	t.Parallel()
	for _, handle := range []string{"agent-ceo", "agent-cto"} {
		r := &remover{}
		seat := iam.Principal{ID: uuid.New(), Kind: iam.KindSeat, Login: "agent-ceo", Seat: "agent-ceo",
			Stage: iam.StageActive, Grants: iam.AllGrants}
		tool, ctx := memoryTool(t, r, seat)
		args := aFile()
		args["handle"] = handle
		res, err := tool.Call(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		refusedFor(t, res, r, "a seat holding admin, deleting "+handle+"'s")
	}
}

// THE ASSISTANT DELETES ONLY WITH APPROVAL: through the Dashboard Assistant's
// read grant (the assistant on its own) a delete is refused for its scope,
// and through an exec grant (one request a person approved) it is the
// person's delete. Mutation: make the row AssistRead or AssistNever.
func TestTheAssistantDeletesOnlyWithApproval(t *testing.T) {
	t.Parallel()
	if class, _ := authz.AssistOf(authz.ActionSeatMemoryDelete); class != authz.AssistApprove {
		t.Fatalf("delete_seat_memory's assist class is %q, want %q", class, authz.AssistApprove)
	}
	for _, tc := range []struct {
		scope   iam.AssistScope
		allowed bool
	}{{iam.AssistScopeRead, false}, {iam.AssistScopeExec, true}} {
		caller := boundTo("jane")
		caller.Via, caller.AssistScope = iam.AssistName(uuid.Must(uuid.NewV7())), tc.scope
		r := &remover{}
		tool, ctx := memoryTool(t, r, caller)
		res, err := tool.Call(ctx, aFile())
		if err != nil {
			t.Fatal(err)
		}
		if !tc.allowed {
			if !res.Failed || len(r.asked) != 0 {
				t.Errorf("the assistant's %s grant was answered %+v and the engine asked %v, want "+
					"refused, nothing asked", tc.scope, res, r.asked)
			}
			continue
		}
		deleted(t, res, "the assistant's approved request")
	}
}

// A REQUEST'S KEY IS THE DELETE'S ASK, dated at its own instant, so the same
// request sent again is the same record; a call naming none hands the engine
// no ask, and an entry named is the entry asked. Mutation: drop the key, or
// date it at the call.
func TestARequestsKeyIsTheDeletesAsk(t *testing.T) {
	t.Parallel()
	minted := time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)
	key := statelog.NewOpID(minted, "request")
	keyed := func(ctx context.Context, turn *turnctx.Turn) (builtin.Actor, error) {
		a, err := builtin.PrincipalActor(ctx, turn)
		if err != nil {
			return builtin.Actor{}, err
		}
		return a.Keyed(key)
	}
	r := &remover{}
	tool, ctx := memoryToolAs(t, r, boundTo("jane"), keyed)
	args := aFile()
	args["entry"] = "notes.md"
	res, err := tool.Call(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	deleted(t, res, "a keyed request")
	if len(r.asked) != 1 || r.asked[0].Ask != key || !r.asked[0].AskedAt.Equal(minted) ||
		r.asked[0].Entry != "notes.md" {
		t.Errorf("the engine was asked %+v, want the entry under the request's key %s dated %s",
			r.asked, key, minted)
	}

	plain := &remover{}
	tool, ctx = memoryTool(t, plain, boundTo("jane"))
	if _, err = tool.Call(ctx, aFile()); err != nil {
		t.Fatal(err)
	}
	if len(plain.asked) != 1 || plain.asked[0].Ask != "" {
		t.Errorf("a call naming no key handed the engine %+v, want no ask", plain.asked)
	}
}

// A DELETE THE ENGINE REFUSES IS ANSWERED IN ITS CLASS AND WORDS: what the seat
// does not hold is not found, naming the part to check; a fleet a node of which
// reads no harness record yet is unavailable, a wait clearing it; a file of a
// skill alone is invalid, naming the skill's directory to delete instead.
//
// Mutation: answer any of them as a fault, or name another part.
func TestADeleteTheEngineRefusesSaysWhatToCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err   error
		class tools.Refusal
		says  string
	}{
		{&builtin.SeatMemoryNotHeld{Part: builtin.SeatMemoryHarness}, tools.RefusalNotFound,
			"keeps no files of a harness \"claude-code\": check the harness's name"},
		{&builtin.SeatMemoryNotHeld{Part: builtin.SeatMemoryFile}, tools.RefusalNotFound,
			"hold no \"memory/notes.md\": check the path"},
		{&builtin.SeatMemoryNotHeld{Part: builtin.SeatMemoryEntry}, tools.RefusalNotFound,
			"holds no entry \"notes.md\": check the entry's key"},
		{&builtin.SeatMemoryNotYet{Why: "node data-b reads the executor log to record version 15"},
			tools.RefusalUnavailable, "record version 15"},
		{fmt.Errorf("remove: %w", &executordomain.PartOfSkillError{Path: "skills/deploy/go.sh",
			Skill: "skills/deploy"}), tools.RefusalInvalid, "`skills/deploy/go.sh` is part of the skill " +
			"`skills/deploy`, which is kept as one entry: deleting one of its files would leave the skill " +
			"broken. Delete the skill instead: call delete_seat_memory with path `skills/deploy`."},
	} {
		tool, ctx := memoryTool(t, &remover{err: tc.err}, boundTo("jane"))
		args := aFile()
		args["entry"] = "notes.md"
		res, err := tool.Call(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Failed || tools.RefusalOf(res) != tc.class || !strings.Contains(res.Output, tc.says) {
			t.Errorf("a delete refused %v was answered %+v, want %s saying %q", tc.err, res, tc.class, tc.says)
		}
	}
	tool, ctx := memoryTool(t, &remover{}, boundTo("jane"))
	for field, bad := range map[string]string{"harness": "Claude Code", "path": "../etc/passwd"} {
		args := aFile()
		args[field] = bad
		res, err := tool.Call(ctx, args)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Failed || tools.RefusalOf(res) != tools.RefusalInvalid || !strings.Contains(res.Output,
			fmt.Sprintf("needs a `%s`", field)) {
			t.Errorf("a %s of %q was answered %+v, want it refused naming the field", field, bad, res)
		}
	}
}

// A SKILL'S DELETE THAT LEFT A RECORD SAYS SO: the files still holding the
// deleted skill's record, which the delete could not read, are in the answer
// with why, and an answer leaving none names none. Mutation: drop the field
// from the answer.
func TestADeleteNamesTheRecordsItCouldNotTake(t *testing.T) {
	t.Parallel()
	for _, kept := range [][]string{nil, {"skills/.usage.json"}} {
		r := &remover{kept: kept}
		tool, ctx := memoryTool(t, r, boundTo("jane"))
		res, err := tool.Call(ctx, map[string]any{"handle": "@agent-cto", "harness": "hermes",
			"path": "skills/deploy"})
		if err != nil {
			t.Fatal(err)
		}
		deleted(t, res, "the seat's lead")
		var out struct {
			Kept []string `json:"records_kept"`
			Why  string   `json:"records_kept_why"`
		}
		if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(out.Kept, kept) || (out.Why != "") != (len(kept) > 0) {
			t.Errorf("a delete leaving %q answered records_kept %q, why %q", kept, out.Kept, out.Why)
		}
	}
}

// A DELETE THAT TOOK OTHER FILES WITH IT SAYS SO, with why, and one that
// took none names none.
//
// Mutation, red: drop the field from the answer.
func TestADeleteNamesWhatWentWithIt(t *testing.T) {
	t.Parallel()
	for _, with := range [][]string{nil, {"memories", "memories-baseline"}} {
		tool, ctx := memoryTool(t, &remover{with: with}, boundTo("jane"))
		res, err := tool.Call(ctx, map[string]any{"handle": "@agent-cto", "harness": "hermes", "path": "threads.sqlite"})
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			With []string `json:"with"`
			Why  string   `json:"with_why"`
		}
		if err := json.Unmarshal([]byte(res.Output), &out); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(out.With, with) || (out.Why != "") != (len(with) > 0) {
			t.Errorf("a delete that took %q with it answered %q, why %q", with, out.With, out.Why)
		}
	}
}
