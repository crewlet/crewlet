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
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// fullCell is a catalogue whose kubernetes cell never has room: every box
// asked of it is refused as a full quota refuses one, and it notes whether
// its runner had room for another check at each ask.
type fullCell struct {
	r     *Runner
	mu    sync.Mutex
	asked int
	room  []bool
}

func (c *fullCell) AcquireBox(context.Context, sandbox.Spec, []sandbox.SetupStep) (sandbox.Sandbox, error) {
	room := c.r.room()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	c.room = append(c.room, room)
	return nil, sandbox.Because(sandbox.WhyProviderUnavailable,
		fmt.Errorf("the namespace has no room: %w", sandbox.ErrNoRoom))
}

func (c *fullCell) Placements() []sandbox.Placement                        { return []sandbox.Placement{sandbox.Kubernetes} }
func (c *fullCell) EngineHost(sandbox.Placement) sandbox.EngineHost        { return "" }
func (c *fullCell) CheckBoxes(context.Context) ([]sandbox.CheckBox, error) { return nil, nil }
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

// A CHECK HELD PAST ITS BOX'S BUDGET ENDS SAYING ITS CELL HAD NO ROOM: held,
// it asks for its box every poll and its runner has no room for another check
// meanwhile; at gitlet.CheckBoxGrace past its claim, which its token allows no
// more of, it ends `errored box_failed` naming the cell and the budget, and
// its runner has room again.
//
// Mutation: ask once, keep room while held, or leave the hold counted after
// it, and this fails.
func TestACheckHeldPastItsBoxsBudgetEndsSayingItsCellHadNoRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cell := &fullCell{}
		company := &config.Company{Code: config.Code{Backend: config.CodeGitlet},
			Providers: config.Providers{Sandbox: &config.SandboxProvider{DefaultRunIn: config.PlacementKubernetes,
				Kubernetes: &config.KubernetesSandbox{Namespace: "acme-box"}}}}
		r, err := New(Options{NodeID: "node-1", Estate: unused{}, Order: unused{}, Tokens: unused{},
			Boxes:   func() (Boxes, bool) { return cell, true },
			Company: func() (Company, bool) { return Company{Config: company}, true },
			GitBase: "https://git.example.com/box/git", CodeBase: "https://read.example.com/box/gitlet", Slots: 2})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		cell.r = r
		def := gitlet.CheckDef{Name: "unit", Run: "make unit", TimeoutSeconds: 60}
		a := &attempt{r: r, claimed: r.now(), c: gitlet.RunnableCheck{Repo: "web", Def: &def,
			CheckKey: gitlet.CheckKey{RepoID: "01a24a52-b23e-7617-a5f8-f9a5e8924b11", OID: strings.Repeat("a", 40), Target: "refs/heads/main",
				Name: "unit", Attempt: 1}}}

		ended, _ := a.run(t.Context())
		if ended == nil || ended.State != gitlet.CheckStateErrored || ended.Reason != gitlet.CheckReasonBoxFailed ||
			!strings.Contains(ended.Summary, "its kubernetes cell had no room for its box within 10m0s") {
			t.Fatalf("the held attempt ended %+v, want errored box_failed saying its cell had no room", ended)
		}
		if want := int(gitlet.CheckBoxGrace / CheckPoll); cell.asked != want {
			t.Errorf("the held attempt asked for its box %d times, want every poll of its budget: %d", cell.asked, want)
		}
		if len(cell.room) < 2 || cell.room[1] {
			t.Errorf("room at each ask %v, want none once the attempt was held", cell.room)
		}
		if !r.room() {
			t.Error("the runner has no room once its held attempt ended, want its hold given back")
		}
	})
}

// THE KUBERNETES CELL'S POD LIFE COUNTS A CHECK BOX'S GRACE: the config
// refuses a pod deadline shorter than a check's timeout and the time its box
// may take to be made, which it reads as config.MinBoxRunSeconds.
//
// Mutation: move either constant alone, and this fails.
func TestTheKubernetesCellsPodLifeCountsACheckBoxsGrace(t *testing.T) {
	t.Parallel()
	if got := time.Duration(config.MinBoxRunSeconds) * time.Second; got != gitlet.CheckBoxGrace {
		t.Fatalf("config.MinBoxRunSeconds is %s and gitlet.CheckBoxGrace %s, want them equal", got,
			gitlet.CheckBoxGrace)
	}
}
