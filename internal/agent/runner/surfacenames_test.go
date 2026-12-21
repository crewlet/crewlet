package runner_test

import (
	"context"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname/toolnametest"
)

// EVERY TOOL A PHASE SURFACE OFFERS OF ITS OWN IS A NAME THE WALK READS.
//
// internal/toolname's walk holds every string literal in the module to the
// tool names a model is offered ([toolnametest.Names]). A phase surface also
// offers tools no registry row names (the submissions, `ask_and_wait`,
// `wait_for_browser`, `trust_repository_config`, the meet tools); one the set
// lacks is a name the walk never reads, so a literal copy of it passes. So
// each is held to the set here, where the surfaces are built.
//
// Mutation: declare `ask_and_wait` beside its implementation alone again
// (builtin.AskAndWaitTool a literal and toolname.AskAndWait gone) and the
// executor's case is red.
func TestEveryToolAPhaseSurfaceOffersOfItsOwnIsANameTheWalkReads(t *testing.T) {
	t.Parallel()
	universe := toolnametest.Names(t)

	launcher := &playLauncher{}
	prov := &scriptedProvider{review: []llmtest.Response{
		submitCall(t, runner.SubmitReviewTool, `{"decision":"done","final_artifact":"a"}`),
	}}
	r, reg := buildWith(t, []phase.Entry{{Key: "default", Provider: prov}}, buildOpts{
		launcher:  launcher,
		ask:       builtin.NewAskAndWait(builtin.RunAskDeps{Desk: noAsks{}}),
		browser:   builtin.NewWaitForBrowser(noBrowserWaits{}),
		repoTrust: builtin.NewTrustRepositoryConfig(noTrusts{}),
		meets:     meetsDesk{may: true},
	})
	if _, _, err := r.Execute(context.Background(), 1, "", nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if _, err := r.Review(context.Background(), 1, workFor("posted"), nil); err != nil {
		t.Fatalf("Review: %v", err)
	}
	reviewed := prov.offeredFor("review")
	if len(reviewed) == 0 {
		t.Fatal("the reviewer made no model request, so its surface was never read")
	}

	for _, surface := range []struct {
		phase    string
		offered  []string
		register []string
	}{
		{"the executor's run", toolNames(launcher.last(t).Surface.ToolDefs()), reg.Names()},
		{"the reviewer", reviewed[0], reg.Names()},
	} {
		var own []string
		for _, name := range surface.offered {
			if !slices.Contains(surface.register, name) {
				own = append(own, name)
			}
		}
		if len(own) == 0 {
			t.Errorf("%s offers %v, nothing beyond the seat's registry: the case reads "+
				"no tool of the surface's own, so it certifies nothing", surface.phase,
				surface.offered)
		}
		for _, name := range own {
			if !slices.Contains(universe, name) {
				t.Errorf("%s offers %q, which neither the authority table nor "+
					"internal/toolname names, so internal/toolname's walk never reads "+
					"it and a literal copy of it passes: declare it in internal/toolname",
					surface.phase, name)
			}
		}
	}
	// THE CONTROL: the run's two endings, its browser wait, its trust and its
	// call of a meet are among the executor's tools, so the case read the
	// surface the run is offered.
	executor := toolNames(launcher.last(t).Surface.ToolDefs())
	for _, own := range []string{runner.SubmitWorkTool, builtin.AskAndWaitTool, builtin.WaitForBrowserTool,
		builtin.TrustRepositoryConfigTool, builtin.CallMeetTool} {
		if !slices.Contains(executor, own) {
			t.Errorf("the executor's run offers %v, without %s", executor, own)
		}
	}
}

// noAsks records nothing: the case reads the ask tool's name, never calls it.
type noAsks struct{}

func (noAsks) RecordAsk(context.Context, string, string, sandbox.Ask) (sandbox.AskOutcome, error) {
	return sandbox.AskRecorded, nil
}

func (noAsks) Get(context.Context, string) (sandbox.PendingRun, bool, error) {
	return sandbox.PendingRun{}, false, nil
}

// noTrusts keeps nothing: the case reads the trust tool's name, never calls it.
type noTrusts struct{}

func (noTrusts) Trust(context.Context, *turnctx.Turn, string,
	builtin.RepoConfigTrustRequest) (builtin.RepoConfigTrusted, error) {
	return builtin.RepoConfigTrusted{}, nil
}

func (noTrusts) Revoke(context.Context, *turnctx.Turn, string,
	builtin.RepoConfigRevokeRequest) (builtin.RepoConfigRevoked, error) {
	return builtin.RepoConfigRevoked{}, nil
}
