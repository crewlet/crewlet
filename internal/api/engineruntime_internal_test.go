package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/tools"
)

// THE NODE'S RUNTIME ANSWERS THE ENGINE'S EXECUTOR READERS. Both composition
// roots, `crewlet run` and the end-to-end suite's copy, build the API over the
// runtime NewEngineRuntime makes, and api.New registers executor_tail and
// executor_browser, and mounts the frames and control routes, only where that
// runtime answers their reader, followers or controls: over a real data
// node's engine they are the engine's own, a take telling the very reader
// executor_browser asks, a launch no record names is answered not_running, the
// launch echoed, a watch of it is refused not_running, its control holds no
// record, and a record naming no seat opens none. Mutations, each red: answer
// nil from ExecutorTails, ExecutorBrowsers, BrowserViews, BrowserWatches or
// BrowserControls, another reader from ExecutorBrowsers or BrowserViews, or
// leave the engine's reader or followers unbuilt; the API's stand-ins pass.
func TestTheNodesRuntimeAnswersTheEnginesExecutorReaders(t *testing.T) {
	t.Parallel()
	e := nodeEngine(t, "")
	backends := e.Backends()
	reconciler, err := e.NewReconciler(t.Context(), engine.ReconcilerOptions{Store: backends.Store,
		Fleet: backends.Fleet, Queue: backends.Queue, NodeID: e.Node().ID()})
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := NewEngineRuntime(e, reconciler)
	if err != nil {
		t.Fatal(err)
	}
	tails := runtime.ExecutorTails()
	if tails == nil || e.ExecutorTails() == nil {
		t.Fatalf("a data node's runtime answers tail reader %v over the engine's %v: the node registers "+
			"no executor_tail", tails, e.ExecutorTails())
	}
	launch := uuid.New()
	answer, err := tails.Tail(t.Context(), sandbox.TailQuery{TurnID: "turn-nobody-ran", LaunchID: launch.String()})
	if err != nil || answer.Outcome != sandbox.TailNotRunning || answer.LaunchID != launch.String() {
		t.Errorf("the runtime's reader answered a launch no record names %+v, %v; want not_running", answer,
			err)
	}
	browsers := runtime.ExecutorBrowsers()
	if browsers == nil || e.BrowserReader() == nil {
		t.Fatalf("a data node's runtime answers browser reader %v over the engine's %v: the node registers "+
			"no executor_browser", browsers, e.BrowserReader())
	}
	if browsers != e.BrowserReader() {
		t.Fatalf("a data node's runtime answers browser reader %v over the engine's reader %v: executor_browser "+
			"asks a reader no take tells", browsers, e.BrowserReader())
	}
	if views := runtime.BrowserViews(); views == nil || views != browserapi.Views(e.BrowserReader()) {
		t.Fatalf("a data node's runtime answers a take views %v over the engine's reader %v: a take tells no "+
			"read executor_browser answers", views, e.BrowserReader())
	}
	status, err := browsers.View(t.Context(), screen.ViewQuery{TurnID: "turn-nobody-ran", LaunchID: launch})
	if err != nil || status.Outcome != screen.OutcomeNotRunning || status.LaunchID != launch {
		t.Errorf("the runtime's browser reader answered a launch no record names %+v, %v; want not_running",
			status, err)
	}
	watches := runtime.BrowserWatches()
	if watches == nil || e.BrowserFollowers() == nil {
		t.Fatalf("a data node's runtime answers followers %v over the engine's %v: the node mounts no frames "+
			"route", watches, e.BrowserFollowers())
	}
	_, err = watches.Admit(screen.WatchSpec{LaunchID: launch, Session: uuid.New(), Person: uuid.New(),
		Name: "jane"})
	var unwatchable *screen.Unwatchable
	if !errors.As(err, &unwatchable) || unwatchable.Outcome != screen.OutcomeNotRunning {
		t.Errorf("the runtime's followers admitted a watch of a launch no record names with %v; want it "+
			"refused not_running", err)
	}
	controls := runtime.BrowserControls()
	if controls == nil || e.BrowserControlClass() == nil {
		t.Fatalf("a data node's runtime answers controls %v over the engine's %v: the node mounts no control "+
			"route", controls, e.BrowserControlClass())
	}
	if _, found, err := controls.BrowserControl(t.Context(), launch); err != nil || found {
		t.Errorf("the runtime's controls read a launch nobody took as found %v, %v", found, err)
	}
	if seat, _ := controls.RunSeat(sandbox.PendingRun{TurnID: "turn-nobody-ran"}); !errors.Is(seat.Unverified,
		steer.ErrSeatUnnamed) {
		t.Errorf("the runtime opened a record naming no seat as %+v, want it unnamed", seat)
	}
}

// offeredTool is a builtin by its name alone, which is all an offer reads of
// one.
type offeredTool struct{ name string }

func (t offeredTool) Name() string             { return t.name }
func (t offeredTool) Description() string      { return "what " + t.name + " does" }
func (offeredTool) Parameters() map[string]any { return map[string]any{"type": "object"} }
func (offeredTool) Call(context.Context, map[string]any) (tools.Result, error) {
	return tools.Result{}, nil
}

// A BUILTIN OFFER WITHHOLDS FROM THE SNAPSHOT ITS ROWS CAME FROM. The rows are
// the snapshot's builtins, and what each agent is
// withheld is the engine's one decision taken against that same snapshot: a
// builtin registered after the offer was read is neither listed nor withheld,
// so no agent is counted against a tool its rows do not carry. lookup_colleague
// is everybody's; fleet_health needs the health grant, which sre's role carries
// and dev's does not.
//
// Mutation: carry no withholding, or decide every seat as sre (dev is
// withheld nothing), and this goes red.
func TestABuiltinOfferWithholdsFromTheSnapshotItsRowsCameFrom(t *testing.T) {
	t.Parallel()
	cfg, err := config.ParseCompany([]byte(`
name: Acme
roles:
  - {name: SRE, handle: sre, health_tools: true}
  - {name: Dev, handle: dev}
`))
	if err != nil {
		t.Fatal(err)
	}
	o, err := cfg.Organization()
	if err != nil {
		t.Fatal(err)
	}
	reg := tools.NewRegistry()
	for _, name := range []string{builtin.LookupColleagueTool, builtin.FleetHealthTool} {
		if err := reg.Register(offeredTool{name}, tools.OriginBuiltin); err != nil {
			t.Fatal(err)
		}
	}
	offer := builtinOffer(reg.Snapshot(), nil, fleettime.New(nil, nil))
	if err := reg.Register(offeredTool{builtin.CodeStatusTool}, tools.OriginBuiltin); err != nil {
		t.Fatal(err)
	}

	rows := make([]string, 0, len(offer.Rows))
	for _, row := range offer.Rows {
		rows = append(rows, row.Name)
	}
	slices.Sort(rows)
	want := []string{builtin.FleetHealthTool, builtin.LookupColleagueTool}
	slices.Sort(want)
	if !slices.Equal(rows, want) {
		t.Errorf("the offer's rows are %v, want the snapshot's two builtins %v", rows, want)
	}
	if offer.Withheld == nil {
		t.Fatal("the offer carries no withholding, so every agent would be counted every built-in")
	}
	for handle, want := range map[string][]string{"dev": {builtin.FleetHealthTool}, "sre": nil} {
		if got := offer.Withheld(t.Context(), o, o.AgentSeatByHandle(handle)); !slices.Equal(got, want) {
			t.Errorf("%s is withheld %v, want %v", handle, got, want)
		}
	}
}

// stubTracker and stubPages are a tracker and a knowledge base no case calls:
// what registers the tools whose rows a case reads.
type (
	stubTracker struct {
		builtin.WorkReader
		builtin.WorkWriter
	}
	stubPages struct {
		builtin.PageReader
		builtin.PageWriter
	}
	stubDesk struct{ builtin.RunDesk }
)

// A BUILTIN'S ROW READS AS ITS SEATS' EXECUTOR RUNS ARE TOLD IT: each is
// described among the registry's tools and those the epoch hands a run beside
// them, which no registry holds (engine.Company.RunToolNames), so
// comment_on_page's and withdraw_ask's rows name the comment tool only where
// the registry holds it, as a company running Worklet's does, and
// ask_and_wait wherever a run is offered it, word for word as the run reads
// them. The catalogue's rows are the same derivation (catalogueRows).
//
// Mutation: render the rows among the registry's tools alone, or among none,
// or leave finish_run or hand_back_message out of what the epoch hands a run, and this
// goes red.
func TestABuiltinsRowReadsAsItsSeatsExecutorRunsAreToldIt(t *testing.T) {
	t.Parallel()
	run := (&engine.Company{AskTool: builtin.NewAskAndWait(builtin.RunAskDeps{}),
		FinishTool:   builtin.NewFinishRun(struct{ builtin.RunHoldDesk }{}),
		HandBackTool: builtin.NewHandBack(struct{ builtin.HandBackDesk }{})}).RunToolNames()
	if !slices.Equal(run, []string{builtin.AskAndWaitTool, builtin.FinishRunTool, builtin.HandBackTool}) {
		t.Fatalf("an epoch holding ask_and_wait, finish_run and hand_back_message hands a run %v", run)
	}
	for _, worklet := range []bool{true, false} {
		deps := builtin.Deps{Pages: builtin.PageDeps{Reader: stubPages{}, Writer: stubPages{}},
			Withdraw: builtin.WithdrawDeps{Desk: stubDesk{}, Clock: fleettime.New(nil, nil)}}
		if worklet {
			deps.Work = builtin.WorkDeps{Reader: stubTracker{},
				Writer: func(builtin.Actor) builtin.WorkWriter { return stubTracker{} }}
			deps.Withdraw.Resolver = func(builtin.Actor) builtin.AskResolver { return nil }
		}
		reg := tools.NewRegistry()
		if _, err := builtin.Register(reg, deps); err != nil {
			t.Fatal(err)
		}
		rows := builtinOffer(reg.Snapshot(), run, fleettime.New(nil, nil)).Rows
		offered := append(reg.Names(), run...)
		for _, name := range []string{builtin.CommentOnPageTool, builtin.WithdrawAskTool} {
			entry, ok := reg.Lookup(name)
			at := slices.IndexFunc(rows, func(r queries.ToolRow) bool { return r.Name == name })
			if !ok || at < 0 {
				t.Fatalf("Worklet %v: the offer lists no %s", worklet, name)
			}
			got := rows[at].Description
			if got != tools.DescriptionAmong(entry.Tool, offered) ||
				strings.Contains(got, builtin.CommentOnWorkTool) != worklet {
				t.Errorf("Worklet %v: %s's row reads %q", worklet, name, got)
			}
		}
		page := rows[slices.IndexFunc(rows, func(r queries.ToolRow) bool { return r.Name == builtin.CommentOnPageTool })]
		if want := "ask one in a message, or with `" + builtin.AskAndWaitTool + "`"; !worklet &&
			!strings.Contains(page.Description, want) {
			t.Errorf("a company on another tracker's %s row reads %q, want %q", builtin.CommentOnPageTool,
				page.Description, want)
		}
	}
}
