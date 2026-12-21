package runner_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/tools"
)

// THE EXECUTOR'S SYSTEM PROMPT LISTS NOTHING IT HOLDS, AND IT HOLDS EVERY TOOL.
//
// Every tool, first-party and MCP, is on the executor's surface from launch,
// and its whole definition reaches the run over the tool bridge, under its
// server; the harness keeps a large server's tools out of requests that do not
// need them. A copy in the prompt (~17 KB with every builtin wired) would be
// paid on every turn of every run.
//
// REAL BUILTINS, registered by the builtin package itself, so the
// descriptions a regression would duplicate are the ones production sends.
func TestTheExecutorsPromptListsNothingItHolds(t *testing.T) {
	t.Parallel()
	pub := newCapture()
	got := executeRound(t, []phase.Entry{{Key: "default", Provider: &scriptedProvider{}}}, buildOpts{
		pub: pub,
		register: func(t *testing.T, reg *tools.Registry) {
			t.Helper()
			shipped := tools.NewRegistry()
			if _, err := builtin.Register(shipped, builtin.Deps{
				Knowledge: anySearcher{},
				Authorize: builtin.Decide(authz.NoChart{}, fleettime.New(nil, nil)),
			}); err != nil {
				t.Fatalf("builtin.Register: %v", err)
			}
			held := reg.Snapshot()
			for _, e := range shipped.Snapshot().Entries() {
				if _, taken := held.Lookup(e.Name()); taken {
					continue
				}
				if err := reg.RegisterWith(e.Tool, e.Origin, e.Annotations); err != nil {
					t.Fatalf("Register(%s): %v", e.Name(), err)
				}
			}
		},
	}, 1, "", nil, run{calls: []llm.ToolCall{submitWork(t)}}, runner.RunRecord{})
	system := got.launch.System
	defs := got.launch.Surface.ToolDefs()

	offered := toolNames(defs)
	for _, held := range []string{builtin.SearchKnowledgeTool, "slack_post", "jira_create"} {
		if !slices.Contains(offered, held) {
			t.Fatalf("%s was not offered (%v)", held, offered)
		}
	}
	for _, def := range defs {
		if strings.Contains(system, "- "+def.Name+":") || strings.Contains(system, "- "+def.Name+"\n") {
			t.Errorf("the system prompt lists %s, which the request already defines", def.Name)
		}
		if first, _, _ := strings.Cut(def.Description, "."); len(first) > 30 && strings.Contains(system, first) {
			t.Errorf("the system prompt repeats %s's description: %q", def.Name, first)
		}
	}
	for _, unwanted := range []string{"MCP server `slack`", "MCP server `jira`", "## Available tools"} {
		if strings.Contains(system, unwanted) {
			t.Errorf("the system prompt carries %q, which the request already defines", unwanted)
		}
	}

	// AND THE RECORD SAYS THE SAME: every tool held.
	done := completedPhase(t, pub, "execute")
	if !slices.Contains(done.ToolsAvailable, "slack_post") {
		t.Errorf("the record's tools held = %v, want the MCP tool among them", done.ToolsAvailable)
	}
}

// anySearcher is a knowledge backend that answers nothing, which is all
// registering search_knowledge needs.
type anySearcher struct{}

func (anySearcher) CanSearch(*org.Role, *org.Organization) bool { return true }
func (anySearcher) Search(context.Context, knowledge.Query) knowledge.Result {
	return knowledge.Result{}
}

// THE REVIEWER IS OFFERED ONLY ITS SUBMISSION.
//
// It grades the round from the evidence in front of it, and its prompt promises
// it no domain tools: a reviewer holding a write could post to the thread while
// judging whether the executor should have. A reviewer that calls slack_post
// anyway is refused by its harness, and the call never reaches the tool.
func TestTheReviewerIsOfferedOnlyItsSubmission(t *testing.T) {
	t.Parallel()
	r, prov, _ := fixture(t, &scriptedProvider{
		review: []llmtest.Response{
			calling(callOf(t, "slack_post", map[string]any{"text": "posted"})),
			submitCall(t, runner.SubmitReviewTool, `{"decision":"done","final_artifact":"a"}`),
		},
	})
	if _, err := r.Review(context.Background(), 1, workFor("posted"), nil); err != nil {
		t.Fatalf("Review: %v", err)
	}
	offered := prov.offeredFor("review")
	if len(offered) < 2 {
		t.Fatalf("the reviewer made %d model requests, want the refused call and its answer",
			len(offered))
	}
	// Refused BY ITS HARNESS: a name the reviewer was never offered never reaches
	// its tools at all.
	if got := prov.answerTo("review", "slack_post"); !strings.Contains(got, "No such tool") {
		t.Errorf("the reviewer's slack_post was answered %q, want its harness's refusal", got)
	}
	for i, got := range offered {
		if !slices.Equal(got, []string{runner.SubmitReviewTool}) {
			t.Errorf("review call %d offered %v, want only %s", i+1, got, runner.SubmitReviewTool)
		}
	}
}
