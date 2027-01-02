package checkrun

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// fullCell is a catalogue whose kubernetes cell says it has room and then
// refuses every box asked of it as a full quota does: the race a runner's
// room check can lose. It notes whether its runner had room for another check
// at each ask, and how long each ask's context had left.
type fullCell struct {
	r     *Runner
	mu    sync.Mutex
	asked int
	room  []bool
	left  []time.Duration
}

func (c *fullCell) AcquireBox(ctx context.Context, _ sandbox.Spec, _ []sandbox.SetupStep) (sandbox.Sandbox, error) {
	room := c.r.room()
	deadline, _ := ctx.Deadline()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	c.room = append(c.room, room)
	c.left = append(c.left, deadline.Sub(c.r.now())) //fixedwait:stated the claim's deadline and the bubble's clock
	return nil, sandbox.Because(sandbox.WhyProviderUnavailable,
		fmt.Errorf("the namespace has no room: %w", sandbox.ErrNoRoom))
}

func (c *fullCell) Room(context.Context, sandbox.Placement) (bool, error) { return true, nil }
func (c *fullCell) Placements() []sandbox.Placement                       { return []sandbox.Placement{sandbox.Kubernetes} }
func (c *fullCell) EngineHost(sandbox.Placement) sandbox.EngineHost       { return "" }
func (c *fullCell) CheckBoxes(context.Context) ([]sandbox.CheckBox, error) {
	return nil, nil
}
func (c *fullCell) Provider(sandbox.Placement) (sandbox.Provider, error) {
	return nil, errors.New("no provider")
}

// unused is an estate, git order and token minter a held attempt never asks.
type unused struct{}

func (unused) Read(context.Context, gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
	return gitlet.ReadAnswer{}, errors.New("unused")
}
func (unused) Checks(context.Context, gitlet.ChecksRequest) (gitlet.ChecksResult, error) {
	return gitlet.ChecksResult{}, errors.New("unused")
}
func (unused) GitOrder(string) ([]string, error)                           { return nil, errors.New("unused") }
func (unused) Mint(gitlet.CheckKey, string, time.Duration) (string, error) { return "a-token", nil }

// endsAt is an estate whose attempt's row reads ended from its n-th read.
type endsAt struct {
	unused
	n, reads int
}

func (e *endsAt) Read(context.Context, gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
	e.reads++
	state := gitlet.CheckStateRunning
	if e.reads >= e.n {
		state = gitlet.CheckStateCancelled
	}
	return gitlet.ReadAnswer{Checks: []gitlet.CheckRow{{State: state}}}, nil
}

// kubeChecks is a company running its checks in the kubernetes cell.
func kubeChecks() *config.Company {
	return &config.Company{Code: config.Code{Backend: config.CodeGitlet},
		Providers: config.Providers{Sandbox: &config.SandboxProvider{DefaultRunIn: config.PlacementKubernetes,
			Kubernetes: &config.KubernetesSandbox{Namespace: "acme-box"}}}}
}

// heldAttempt is an attempt claimed now by a runner over cell and estate under
// company, run straight from its box (attempt.run), no walk around it.
func heldAttempt(t *testing.T, cell *fullCell, estate Estate, company *config.Company) (*Runner, *attempt) {
	t.Helper()
	r, err := New(Options{Clock: fleettime.New(nil, nil), NodeID: "node-1", Estate: estate, Order: unused{}, Tokens: unused{},
		Boxes:   func() (Boxes, bool) { return cell, true },
		Company: func() (Company, bool) { return Company{Config: company}, true },
		Bases:   func(sandbox.Placement) (Bases, error) { return Bases{}, nil }, Slots: 2})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cell.r = r
	def := gitlet.CheckDef{Name: "unit", Run: "make unit", TimeoutSeconds: 60}
	bases := Bases{Git: "https://git.example.com/box/git", Code: "https://read.example.com/box/gitlet"}
	return r, &attempt{r: r, bases: bases, claimed: r.now(), c: gitlet.RunnableCheck{Repo: "web", Def: &def,
		CheckKey: gitlet.CheckKey{RepoID: "01a24a52-b23e-7617-a5f8-f9a5e8924b11", OID: strings.Repeat("a", 40),
			Target: "refs/heads/main", Name: "unit", Attempt: 1}}}
}

// A CHECK HELD PAST ITS HOLD BUDGET ENDS SAYING ITS CELL HAD NO ROOM: held, it
// asks for its box every poll and its runner has no room for another check
// meanwhile; at HoldBudget past its claim it ends `errored box_failed` naming
// the cell and the budget, and its runner has room again. Its last ask still
// left its box the rest of gitlet.CheckBoxGrace to start and clone in.
//
// Mutation: ask once, hold for the whole grace, keep room while held, or leave
// the hold counted after it, and this fails.
func TestACheckHeldPastItsHoldBudgetEndsSayingItsCellHadNoRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cell := &fullCell{}
		r, a := heldAttempt(t, cell, unused{}, kubeChecks())

		ended, _ := a.run(t.Context())
		if ended == nil || ended.State != gitlet.CheckStateErrored || ended.Reason != gitlet.CheckReasonBoxFailed ||
			!strings.Contains(ended.Summary, "its kubernetes cell had no room for its box within 5m0s of its claim") {
			t.Fatalf("the held attempt ended %+v, want errored box_failed saying its cell had no room", ended)
		}
		if want := int(HoldBudget / CheckPoll); cell.asked != want {
			t.Errorf("the held attempt asked for its box %d times, want every poll of its hold: %d", cell.asked, want)
		}
		if last := cell.left[len(cell.left)-1]; last < gitlet.CheckBoxGrace-HoldBudget {
			t.Errorf("its last ask left its box %s to be made, want at least %s", last, gitlet.CheckBoxGrace-HoldBudget)
		}
		if len(cell.room) < 2 || cell.room[1] {
			t.Errorf("room at each ask %v, want none once the attempt was held", cell.room)
		}
		if !r.room() {
			t.Error("the runner has no room once its held attempt ended, want its hold given back")
		}
	})
}

// A HELD ATTEMPT WHOSE ROW ENDS ASKS NO MORE: a push that superseded it, or a
// person who stopped it, ends its row, and at its next poll the attempt stops
// asking for a box, records nothing of its own, and gives its runner's room
// back.
//
// Mutation: read no row while held, and this fails.
func TestAHeldAttemptWhoseRowEndsAsksNoMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cell := &fullCell{}
		r, a := heldAttempt(t, cell, &endsAt{n: 3}, kubeChecks())

		if ended, _ := a.run(t.Context()); ended != nil {
			t.Fatalf("the attempt whose row ended recorded %+v, want nothing of its own", ended)
		}
		if cell.asked != 3 {
			t.Errorf("the held attempt asked for its box %d times, want 3: none once its row read ended", cell.asked)
		}
		if !r.room() {
			t.Error("the runner has no room once its held attempt's row ended, want its hold given back")
		}
	})
}

// A CHECK WHOSE COMPANY NO LONGER RUNS CHECKS ENDS AS ITS DEFINITION'S: an
// apply between its claim and its box that left the company no cell for checks
// ends it `errored defs_invalid` with the company's own reason, and no box is
// asked for.
//
// Mutation: read the company's checks once, at the walk, and this fails.
func TestACheckWhoseCompanyNoLongerRunsChecksEndsDefsInvalid(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cell := &fullCell{}
		company := &config.Company{Code: config.Code{Backend: config.CodeGitlet}}
		_, a := heldAttempt(t, cell, unused{}, company)

		ended, _ := a.run(t.Context())
		if ended == nil || ended.State != gitlet.CheckStateErrored || ended.Reason != gitlet.CheckReasonDefsInvalid ||
			ended.Summary != company.ChecksRefusal() {
			t.Fatalf("the attempt ended %+v, want errored defs_invalid with the company's reason", ended)
		}
		if cell.asked != 0 {
			t.Errorf("a box was asked for %d times, want none", cell.asked)
		}
	})
}

// A CHECK'S DEADLINE IS HELD TO ITS POD'S LIFE: a command begun late in its
// box's grace still times out at most the grace and its timeout past its
// claim, the life its kubernetes pod must allow.
//
// Mutation: time the command from its start alone, and this fails.
func TestACheckDeadlineIsHeldToItsPodsLife(t *testing.T) {
	t.Parallel()
	claimed := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	a := &attempt{claimed: claimed, timeout: time.Hour}
	if got, want := a.deadline(claimed.Add(time.Minute)), claimed.Add(time.Hour+time.Minute); !got.Equal(want) {
		t.Errorf("a command begun a minute in times out at %s, want %s", got, want)
	}
	late := claimed.Add(gitlet.CheckBoxGrace + time.Minute)
	if got, want := a.deadline(late), claimed.Add(gitlet.CheckBoxGrace+time.Hour); !got.Equal(want) {
		t.Errorf("a command begun past its box's grace times out at %s, want %s", got, want)
	}
}

// THE KUBERNETES CELL'S POD LIFE COUNTS A CHECK BOX'S GRACE AND ITS ENDING:
// the config refuses a pod deadline shorter than a check's timeout, the time
// its box may take to be made (config.MinBoxRunSeconds) and the time its
// runner takes to see the timeout and read the ending (CheckEndSlackSeconds).
//
// Mutation: move the grace alone, or shrink the slack under a poll and an
// ending's read, and this fails.
func TestTheKubernetesCellsPodLifeCountsACheckBoxsGraceAndItsEnding(t *testing.T) {
	t.Parallel()
	if got := time.Duration(config.MinBoxRunSeconds) * time.Second; got != gitlet.CheckBoxGrace {
		t.Fatalf("config.MinBoxRunSeconds is %s and gitlet.CheckBoxGrace %s, want them equal", got,
			gitlet.CheckBoxGrace)
	}
	slack, need := time.Duration(config.CheckEndSlackSeconds)*time.Second, CheckPoll+Production().End
	if slack < need {
		t.Fatalf("config.CheckEndSlackSeconds is %s, want at least a poll and an ending's read: %s", slack, need)
	}
}
