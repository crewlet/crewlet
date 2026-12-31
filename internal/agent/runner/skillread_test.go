package runner_test

import (
	"context"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/phase"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/llmtest"
	"github.com/crewlet/crewlet/internal/tools"
)

// The pages behind each rendered tool-skill catalogue are recorded as a
// `knowledge_read` with `via: skill_injected`; a load records the phase it
// ran in.

// reads is every knowledge_read a capture holds.
func (c *capture) reads() []*types.KnowledgeRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*types.KnowledgeRead
	for _, ev := range c.events {
		if got, ok := events.DataAs[*types.KnowledgeRead](ev); ok {
			out = append(out, got)
		}
	}
	return out
}

// skilledRunner builds a runner over two skills: one on a tool the executor
// has, and one scoped to Review on an MCP server the seat holds a tool of.
func skilledRunner(t *testing.T, prov *scriptedProvider, pub *capture, launcher runner.AgentLauncher) *runner.Runner {
	t.Helper()
	registry := skills.NewRegistry()
	registry.Replace([]skills.Skill{{
		Key: "chat-conventions", Title: "Chat conventions",
		Summary: "how this company writes on chat", Body: "Always thread your reply.",
		Trigger:      skills.Trigger{Tool: "slack_post"},
		SourcePageID: "pg-chat", SourceBackend: "native", SourceContainer: "SKILLS",
		SourceTitle: "Chat conventions page",
	}, {
		Key: "review-bar", Title: "Review bar",
		Summary: "REVIEW-BAR-SUMMARY", Body: "What a delivered change needs.",
		Trigger:      skills.Trigger{MCPServer: "github"},
		Phases:       []prompts.Phase{prompts.PhaseReview},
		SourcePageID: "pg-review", SourceBackend: "native", SourceContainer: "SKILLS",
		SourceTitle: "Review bar page",
	}})

	models, err := phase.NewRegistry([]phase.Entry{{Key: "default", Provider: prov}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	reg := tools.NewRegistry()
	if err := reg.Register(stubTool{name: "slack_post", out: "posted"},
		tools.OriginBuiltin); err != nil {
		t.Fatalf("Register: %v", err)
	}
	// The review skill's server, held as a seat holds one: by a tool of it
	// in the registry, not by an mcp_env block (which names credentials).
	if err := reg.Register(stubTool{name: "gh_search", out: "found"},
		tools.Origin("github")); err != nil {
		t.Fatalf("Register: %v", err)
	}
	// The real loader, publishing through the same capture so a load shows
	// its phase, with a real Authorizer: a nil one refuses every builtin, and
	// no read would be recorded for a reason unrelated to this file.
	if _, err := builtin.Register(reg, builtin.Deps{
		ToolSkills: registry, Events: pub,
		Authorize: builtin.Decide(authz.NoChart{}, fleettime.New(nil, nil)),
	}); err != nil {
		t.Fatalf("builtin.Register: %v", err)
	}
	role := &org.Role{Name: "CTO", DeclaredHandle: "cto"}
	company := &org.Organization{Name: "Acme", Roles: []*org.Role{role}}
	r, err := runner.New(runner.Config{
		Seat:     prompts.Seat{Org: company, Role: role},
		Registry: reg, Models: models, Skills: registry,
		Launcher:  launcher,
		Task:      "post the summary",
		Publisher: pub,
		Turn: runner.Turn{
			RunID: "t-read", WorkKey: "wk-read", AgentID: "agent-1", Emails: executorkeep.EmailOfMany,
			Context: &turnctx.Turn{RunID: "t-read", WorkKey: "wk-read", Seat: role, Org: company},
		},
		Sessions: sessions,
	})
	if err != nil {
		t.Fatalf("runner.New: %v", err)
	}
	return r
}

// THE EXECUTOR'S CATALOGUE IS RECORDED AGAINST ITS PAGES, once per prompt
// its run is launched with, and a skill the run then loads over the bridge is
// recorded as a read in the phase that loaded it.
func TestTheExecutorsSkillCatalogueIsRecordedAsARead(t *testing.T) {
	t.Parallel()
	pub := newCapture()
	launcher := &playLauncher{}
	r := skilledRunner(t, &scriptedProvider{}, pub, launcher)

	if _, _, err := r.Execute(context.Background(), 1, "", nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	play(t, launcher.last(t), run{calls: []llm.ToolCall{
		call(t, builtin.LoadToolSkillTool, `{"key":"chat-conventions"}`),
		submitWork(t),
	}})
	var injected, loaded []*types.KnowledgeRead
	for _, read := range pub.reads() {
		switch read.Via {
		case types.ReadViaSkillInjected:
			injected = append(injected, read)
		case types.ReadViaSkillLoaded:
			loaded = append(loaded, read)
		}
	}
	if len(injected) != 1 {
		t.Fatalf("%d catalogue reads for one executor prompt, want one; saw %v",
			len(injected), pub.kinds())
	}
	got := injected[0]
	want := types.KnowledgeReadPage{ID: "pg-chat", Container: "SKILLS", Title: "Chat conventions page"}
	if got.Phase != types.PhaseExecute || got.Backend != "native" || got.AgentHandle != "cto" ||
		got.TurnID != "t-read" || len(got.Pages) != 1 || got.Pages[0] != want {
		t.Errorf("catalogue read = %+v; want the executor offered %+v", got, want)
	}
	// The surface binds the turn as the calling phase, so the loader
	// records execute.
	if len(loaded) != 1 || loaded[0].Phase != types.PhaseExecute ||
		len(loaded[0].Pages) != 1 || loaded[0].Pages[0].ID != "pg-chat" {
		t.Errorf("load reads = %+v; want one skill_loaded of pg-chat in execute", loaded)
	}
}

// EVERY RECORD OF A TURN SAYS WHAT IT HOLDS OF ITS AGENT'S EMAILS, whichever phase and whichever tool of it
// published the record: whoever may not read those emails is shown each without its words.
//
// Mutation: publish a record past the emitter, or leave the mark off a tool's.
func TestEveryRecordOfATurnSaysWhatItHoldsOfEmails(t *testing.T) {
	t.Parallel()
	pub, launcher := newCapture(), &playLauncher{}
	r := skilledRunner(t, &scriptedProvider{review: []llmtest.Response{
		submitCall(t, runner.SubmitReviewTool, `{"decision":"done"}`),
	}}, pub, launcher)
	if _, _, err := r.Execute(context.Background(), 1, "", nil); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	play(t, launcher.last(t), run{calls: []llm.ToolCall{
		call(t, builtin.LoadToolSkillTool, `{"key":"chat-conventions"}`), submitWork(t),
	}})
	if _, err := r.Review(context.Background(), 1, workFor("posted"), nil); err != nil {
		t.Fatalf("Review: %v", err)
	}
	pub.mu.Lock()
	defer pub.mu.Unlock()
	for _, ev := range pub.events {
		if ev.Emails != executorkeep.EmailOfMany {
			t.Errorf("%s says that its turn held %q of its agent's emails", ev.Type, ev.Emails)
		}
	}
	if len(pub.events) < 4 {
		t.Errorf("only %v were published, so this proves little", pub.events)
	}
}

// A SKILL AN OPERATOR SCOPED TO REVIEW REACHES THE REVIEWER, and is recorded
// as offered there: the runner passes the registry to the reviewer's prompt,
// or a skill authored with `phases: [review]` reaches nobody.
func TestAReviewScopedSkillReachesTheReviewer(t *testing.T) {
	t.Parallel()
	prov := &scriptedProvider{review: []llmtest.Response{
		submitCall(t, runner.SubmitReviewTool, `{"decision":"done"}`),
	}}
	pub := newCapture()
	r := skilledRunner(t, prov, pub, &playLauncher{})

	if _, err := r.Review(context.Background(), 1, workFor("posted"), nil); err != nil {
		t.Fatalf("Review: %v", err)
	}
	requests := prov.requestsFor("review")
	if len(requests) == 0 {
		t.Fatal("the reviewer was never asked")
	}
	system := requests[0].Messages[0].Content
	if !strings.Contains(system, "REVIEW-BAR-SUMMARY") {
		t.Fatalf("the review-scoped skill is not in the reviewer's prompt:\n%s", system)
	}
	var injected []*types.KnowledgeRead
	for _, read := range pub.reads() {
		if read.Via == types.ReadViaSkillInjected {
			injected = append(injected, read)
		}
	}
	if len(injected) != 1 || injected[0].Phase != types.PhaseReview ||
		len(injected[0].Pages) != 1 || injected[0].Pages[0].ID != "pg-review" {
		t.Errorf("review catalogue reads = %+v; want one naming pg-review", injected)
	}
}
