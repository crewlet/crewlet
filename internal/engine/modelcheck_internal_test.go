package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/config"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// A CHECK DIAGNOSES THE ENTRY AS IT RUNS, OR THE DRAFT AS IT WOULD: the active
// entry by its key, and a draft as the document it would join, never the
// active entry under the draft's name.
//
// Mutation: diagnose the active entry when a draft is given, and this fails.
func TestACheckDiagnosesTheEntryOrItsDraft(t *testing.T) {
	t.Parallel()
	c, _ := chainCompany(t, chainMember{key: "plan", agent: "claude-code", model: "opus"})
	e := epochEngine(c)

	got, err := e.CheckModel(t.Context(), "plan", nil, nil, false)
	if err != nil || got.Provider != "plan" || got.Model != "opus" {
		t.Fatalf("CheckModel(plan) = %+v, %v; want the active entry's diagnosis", got, err)
	}
	if _, err := e.CheckModel(t.Context(), "nobody", nil, nil, false); !errors.Is(err, ErrNoModel) {
		t.Fatalf("checking an unknown entry = %v, want ErrNoModel", err)
	}
	draft := config.LLMProvider{Harness: "claude-code", Model: "haiku", StateDir: t.TempDir(),
		Overrides: map[string]any{"binary": "/nonexistent/claude"}}
	got, err = e.CheckModel(t.Context(), "plan", &draft, nil, false)
	if err != nil || got.Model != "haiku" {
		t.Fatalf("CheckModel(plan, draft) = %+v, %v; want the draft's diagnosis", got, err)
	}
}

// A CHECK SAYS WHAT A LAUNCH ON THE ENTRY WOULD MEET HERE NOW: that its box reaches
// none of its agent's tools, why and the fix, in the words the launch is refused
// with, and where it reaches them the address it dials, as the fleet's own where it
// is that.
//
// Mutations, each red: report on the variable alone; judge another cell than the
// entry's.
func TestACheckSaysWhereTheEntrysBoxesReachTheirTools(t *testing.T) {
	t.Parallel()
	e := epochEngine(companyWith(t, fmt.Sprintf(`name: Acme
providers:
  sandbox: {fake: true}
  llm:
    plan: {harness: claude-code, model: opus, run_in: container, state_dir: %s, overrides: {binary: /nonexistent/claude}}
roles:
  - {name: Dev, llm: plan}
`, t.TempDir())))
	e.bridge = fleetBridge(t, "http://127.0.0.1:8080")
	_ = e.bridge.Handler() // Mounted, as on a node that serves the API.
	check := func() harness.Diagnosis {
		t.Helper()
		got, err := e.CheckModel(t.Context(), "plan", nil, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	_ = e.bridge.TryFleet(t.Context(), reachUnanswered(t))
	_, why := e.toolsOutOfReach(config.PlacementContainer)
	if got := check(); why == nil || !strings.Contains(strings.Join(got.Problems, "\n"), why.Error()) {
		t.Errorf("where the address doesn't lead to the fleet the problems are %q, want %v among them", got.Problems, why)
	}
	client, _ := reachAnswers(t)
	if err := e.bridge.TryFleet(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	if got := check(); !slices.Contains(got.Executor, "tool bridge: "+fleetsAddress+", the fleet's own address") {
		t.Errorf("once it has answered the executor lines are %q, want the fleet's own address", got.Executor)
	}
}

// THE RUNS STILL OUT ON AN ENTRY ARE COUNTED from the runs' own rows, by launch
// entry: a credential write tells the person they keep the old credential. One
// whose turn resumed while its harness runs its passes keeps it too, until they
// are collected.
//
// Mutation: count only the runs a stop ends, and the resumed one is missed.
func TestTheRunsOutOnAnEntryAreCounted(t *testing.T) {
	t.Parallel()
	c, seat := chainCompany(t, chainMember{key: "plan", agent: "claude-code", model: "opus"})
	e, _ := launchRig(t, c, bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: "https://engine.example.com",
	}))
	l := launcherOn(e, c, seat, "t1")
	var handoffs []chain.Fallback
	if _, err := l.LaunchExecutor(t.Context(), launchRequest(l, &handoffs)); err != nil {
		t.Fatalf("LaunchExecutor: %v", err)
	}
	if n, err := e.RunningRunsOn(t.Context(), []string{"plan"}); err != nil || n != 1 {
		t.Errorf("RunningRunsOn(plan) = %d, %v; want the one run out on it", n, err)
	}
	if n, err := e.RunningRunsOn(t.Context(), []string{"other"}); err != nil || n != 0 {
		t.Errorf("RunningRunsOn(other) = %d, %v; want none", n, err)
	}

	ctx, pending := t.Context(), e.sandbox.Load().pending
	row, _, err := pending.Get(ctx, "t1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if ok, err := pending.MarkSuspended(ctx, "t1", sandbox.Suspension{Launch: sandboxtest.JobOf(t, pending, "t1"),
		State: json.RawMessage(`{}`)}); err != nil || !ok {
		t.Fatalf("MarkSuspended = %v, %v", ok, err)
	}
	if _, won, err := pending.MarkFinishing(ctx, "t1", row.LaunchID, []sandbox.HarnessPass{sandbox.PassMemory},
		time.Hour); err != nil || !won {
		t.Fatalf("MarkFinishing = %v, %v", won, err)
	}
	fence := sandbox.Fence{Owner: row.Owner, Epoch: row.OwnerEpoch}
	if _, won, err := pending.ClaimForResume(ctx, "t1", sandbox.CompletionTail(row.LaunchID), fence); err != nil || !won {
		t.Fatalf("ClaimForResume = %v, %v", won, err)
	}
	if n, err := e.RunningRunsOn(ctx, []string{"plan"}); err != nil || n != 1 {
		t.Errorf("RunningRunsOn(plan) = %d, %v while the run's passes work; want it counted", n, err)
	}
	if _, won, err := pending.ClaimPasses(ctx, "t1", row.LaunchID, sandbox.PassCollector{ID: "c", Owner: row.Owner,
		Epoch: row.OwnerEpoch}); err != nil || !won {
		t.Fatalf("ClaimPasses = %v, %v", won, err)
	}
	if _, won, err := pending.CollectPasses(ctx, "t1", sandbox.PassCollection{Launch: row.LaunchID,
		Over: sandbox.PassDone, Collector: "c"}); err != nil || !won {
		t.Fatalf("CollectPasses = %v, %v", won, err)
	}
	if n, err := e.RunningRunsOn(ctx, []string{"plan"}); err != nil || n != 0 {
		t.Errorf("RunningRunsOn(plan) = %d, %v once its passes are collected; want none", n, err)
	}
}

// A CANDIDATE IS TESTED IN A HOME THAT IS GONE AFTERWARD, AND IS NEVER KEPT.
// However the test ends (answered, failed, or a context already cancelled),
// its throwaway home is removed and the value reaches neither the secret store
// nor any log line.
//
// Not parallel: it installs a sink for the process's log output, which only a
// test running alone may do.
//
// Mutation: drop the home's removal, run the candidate in the entry's own
// state directory, or log the values, and this fails.
func TestACandidatesTestLeavesNothingBehind(t *testing.T) {
	var logs bytes.Buffer
	logging.Configure(slog.LevelDebug, logging.FormatText, &logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	const candidate = "sk-ant-api03-CANDIDATE-NEVER-STORED-4242"
	c, _ := chainCompany(t, chainMember{key: "plan", agent: "claude-code", model: "opus"})
	e := epochEngine(c)
	fleet := coordmemory.NewFleet()
	e.backends = &Backends{Fleet: fleet}
	e.checkHomes = t.TempDir()

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	for name, ctx := range map[string]context.Context{"a test that ran": t.Context(), "a cancelled test": cancelled} {
		if _, err := e.CheckModel(ctx, "plan", nil, map[string]string{"ANTHROPIC_API_KEY": candidate}, true); err != nil {
			t.Fatalf("%s: CheckModel: %v", name, err)
		}
		if left, _ := os.ReadDir(e.checkHomes); len(left) != 0 {
			t.Errorf("%s left its home behind: %v", name, left)
		}
	}
	if rows, err := fleet.SecretValues(t.Context()); err != nil || len(rows) != 0 {
		t.Errorf("the secret store holds %d row(s) (%v) after a candidate's test, want none", len(rows), err)
	}
	if strings.Contains(logs.String(), candidate) {
		t.Error("a log line carries the candidate credential")
	}
}
