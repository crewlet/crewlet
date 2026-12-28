package builtin_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/iam"
	modulecall "github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/tools"
)

// AN AGENT IS TOLD HOW TO NAME A FILE, in the one form that is read, whatever the
// definition says of the argument.
//
// Mutation: hand on the definition's words alone, and an agent guesses at a form that is
// refused.
func TestAnAgentIsToldHowToNameAFile(t *testing.T) {
	t.Parallel()
	const want = "What it shows. Give it as artifact:<artifact id>/<path in it>: an asset of the artifact's, or a file of its live version."
	for _, file := range []string{moduletest.Pictures(), strings.Replace(moduletest.Pictures(), "What it shows", "What it shows.", 1)} {
		_, all := toolsOf(t, file)
		picture, _ := all["desk_eu_attach"].Parameters()["properties"].(map[string]any)["picture"].(map[string]any)
		if picture["type"] != "string" || picture["description"] != want {
			t.Errorf("a file is offered as %+v", picture)
		}
	}
}

// WHAT A CALL NAMES IS SENT FOR WHOEVER THE AGENT WORKS FOR, so each plan of it is held to
// them: before an administrator is asked, once more after the yes, and under the lease.
//
// Mutation: plan the ask without them, and a card is drawn of a file its requester may not
// open.
func TestEachPlanIsHeldToWhoeverTheTurnWorksFor(t *testing.T) {
	t.Parallel()
	o, _, _ := moving(t, nil)
	var tool *builtin.ModuleTool
	for _, one := range builtin.ModuleTools(o, &deskLedger{}, requesters{"founder": founderPrincipal(iam.Apps...)}, "desk_eu", "", o.desk) {
		if one.RawName() == "move" {
			tool = one
		}
	}
	var held []string
	o.planning = func(ctx context.Context) {
		c, bound, err := builtin.CallCeiling(ctx)
		if err != nil || !bound || c.Kind != authz.CeilingRequester {
			t.Errorf("a plan is held to %+v (%t), %v", c, bound, err)
		}
		held = append(held, c.Principal.Login)
	}
	desk, res, asks := holding(t, tool, tickets())
	if !asks || !slices.Equal(held, []string{"founder@example.com"}) {
		t.Fatalf("to ask, it is planned for %q: %s", held, res.Output)
	}
	h := desk.recorded[0].Held
	res, err := tool.CallForTurn(tools.WithApproval(t.Context(), tools.Approval{By: "founder", HeldID: h.ID, Binding: h.Binding}), asked(t), tickets())
	if err != nil || res.Failed || len(held) != 3 || slices.ContainsFunc(held, func(s string) bool { return s != "founder@example.com" }) {
		t.Errorf("allowed, it is planned for %q: %s, %v", held, res.Output, err)
	}
}

// A FILE THAT MAY NOT BE SENT SAYS WHY, in the reader's own words, before anybody is asked.
// Once it was allowed, it is a call that is no longer what somebody read, and one that
// nobody could check is not: it may be tried again.
//
// Mutation: read a refusal as a failure of the module, and the agent is told to ask for a
// repair of it.
func TestAFileThatMayNotBeSentSaysWhy(t *testing.T) {
	t.Parallel()
	for kind, want := range map[growth.RefusalKind]struct {
		class tools.Refusal
		step  growth.Step
	}{
		growth.RefusedNotFound:    {tools.RefusalNotFound, growth.StepVoid},
		growth.RefusedForbidden:   {tools.RefusalForbidden, growth.StepVoid},
		growth.RefusedInvalid:     {tools.RefusalInvalid, growth.StepVoid},
		growth.RefusedConflict:    {tools.RefusalConflict, growth.StepVoid},
		growth.RefusedUnavailable: {tools.RefusalUnavailable, growth.StepFailed},
	} {
		no := growth.Refuse(kind, "there is no such file.")
		o, log, tool := moving(t, nil)
		o.undrawn = no
		desk, res, held := holding(t, tool, tickets())
		if held || len(desk.recorded) != 0 || len(log.steps) != 0 || tools.RefusalOf(res) != want.class ||
			!strings.Contains(res.Output, "desk_eu_move didn't run: there is no such file. Nothing was sent.") {
			t.Errorf("%s: held %t, on the log %v, refused as %q: %s", kind, held, log.steps, tools.RefusalOf(res), res.Output)
		}
		o, log, res = moved(t, func(o *oneConnection, _ *deskLedger) { o.undrawn = no }, nil)
		if tools.RefusalOf(res) != want.class || o.sent != 0 || !strings.Contains(res.Output, "there is no such file. Nothing was sent.") ||
			!slices.Equal(log.steps, []growth.Step{growth.StepAllowed, want.step}) {
			t.Errorf("%s after the yes: %d sent, on the log %v, refused as %q: %s", kind, o.sent, log.steps, tools.RefusalOf(res), res.Output)
		}
	}
}

// A FILE THAT CAN'T BE READ AS IT IS SENT SENDS NOTHING of its request, and the agent reads
// which file it was. How the engine keeps files is for the node's log alone.
//
// Mutation: hand on the store's own words, and an agent reads the name of its host.
func TestAFileThatCannotBeReadIsSaidByItsName(t *testing.T) {
	t.Parallel()
	unread := &modulecall.Unread{Name: "shot.png", Err: errors.New("dial objects.internal: refused")}
	fails := func(o *oneConnection, _ *deskLedger) { o.err = unread }
	for name, makes := range map[string]func() (*oneConnection, *deskLedger, tools.Result){
		"the only request": func() (*oneConnection, *deskLedger, tools.Result) { return refunded(t, fails) },
		"the first of two": func() (*oneConnection, *deskLedger, tools.Result) { return moved(t, fails, nil) },
	} {
		o, log, res := makes()
		if o.sent != 1 || !res.Failed || !strings.Contains(res.Output, "the file shot.png could not be read") || strings.Contains(res.Output, "objects.internal") {
			t.Errorf("%s: %d tried, and the agent reads: %s", name, o.sent, res.Output)
		}
		if !slices.Equal(log.steps, []growth.Step{growth.StepAllowed, growth.StepFailed}) || log.records[1].Failure != growth.FailureEngineError {
			t.Errorf("%s: the log has %v: %+v", name, log.steps, log.records)
		}
	}
}
