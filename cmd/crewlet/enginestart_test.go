package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/version"
)

// hearsEngine is a parent process, which nobody is where beside is false, and all that its engine
// told it, the last of it with next.
type hearsEngine struct {
	beside bool
	failed []engineparent.Failure
	again  int
	stays  []engineparent.Stopped
	unsaid int
	next   []string
}

func (p *hearsEngine) Beside() bool { return p.beside }

func (p *hearsEngine) Failed(f engineparent.Failure, next ...string) error {
	p.failed, p.next = append(p.failed, f), next
	return nil
}

func (p *hearsEngine) Again(next ...string) error {
	p.again, p.next = p.again+1, next
	return nil
}

func (p *hearsEngine) StayDown(by engineparent.Stopped, next ...string) error {
	p.stays, p.next = append(p.stays, by), next
	return nil
}

func (p *hearsEngine) Unsay() error {
	p.unsaid++
	return nil
}

// AN ENGINE THAT FAILS TELLS ITS PARENT WHY, which one it was to the fleet, whether its node
// ever ran, and what the next one is started with: the import it was told to do included,
// until that has landed.
//
// Mutation: forget that the node ran before, or which engine it is; leave out an import that
// never landed.
func TestAnEngineThatFailsTellsItsParentWhy(t *testing.T) {
	t.Parallel()
	flags, err := parseNodeFlags("run", []string{"a.yaml", "-import-company", "b.yaml"}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	again := []string{"-config=a.yaml", "-import-company=b.yaml"}
	ranBefore := nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db"))
	if err := ranBefore.Started(); err != nil {
		t.Fatal(err)
	}
	broke := errors.New("the broker didn't answer")
	for name, tc := range map[string]struct {
		start        *engineStart
		started, ran bool
		next         []string
	}{
		"before it read its flags":    {start: &engineStart{}},
		"before it read its file":     {start: &engineStart{flags: flags}, next: again},
		"on a node that never ran":    {start: &engineStart{flags: flags, node: nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db")), kept: true}, next: again},
		"on one that did":             {start: &engineStart{flags: flags, node: ranBefore, kept: true, process: "node-a:1"}, ran: true, next: again},
		"once the company was landed": {start: &engineStart{flags: flags, node: ranBefore, kept: true, imported: true}, ran: true, next: again[:1]},
		"once it had started": {start: &engineStart{flags: flags, node: ranBefore, kept: true, imported: true, started: true},
			started: true, ran: true, next: again[:1]},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := &hearsEngine{beside: true}
			tc.start.parent = parent
			tc.start.over(broke, slog.New(slog.DiscardHandler))
			want := engineparent.Failure{Error: broke.Error(), Version: version.String(), Process: tc.start.process,
				Started: tc.started, Ran: tc.ran}
			if !slices.Equal(parent.failed, []engineparent.Failure{want}) || !slices.Equal(parent.next, tc.next) {
				t.Errorf("it told its parent %+v and %q, want %+v and %q", parent.failed, parent.next, want, tc.next)
			}
		})
	}
}

// AN ENGINE TOLD TO GO DOWN HAS ITS PARENT KNOW WHAT FOLLOWS: the next one at once, or none until
// somebody has one started. That one is told to import nothing again, as this one landed what it was
// given. One that is to stay down didn't fail, whatever it ends with, and one that is to come back
// after all may.
//
// Mutation: have a stopped node's engine started again, or a restarted one's not; import the company
// once more; call a stop a failure, or go on passing over one once a restart took the stop's place.
func TestAnEngineToldToGoDownSaysWhatFollows(t *testing.T) {
	t.Parallel()
	flags, err := parseNodeFlags("run", []string{"a.yaml", "-import-company", "b.yaml"}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	ada := &engineparent.Stopped{By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1", Since: time.Unix(1, 0).UTC()}
	for name, tc := range map[string]struct {
		told   []*engineparent.Stopped // Each order's, nil for a restart's.
		again  int
		stays  []engineparent.Stopped
		failed int
	}{
		"a restart":                 {told: []*engineparent.Stopped{nil}, again: 1, failed: 1},
		"a stop":                    {told: []*engineparent.Stopped{ada}, stays: []engineparent.Stopped{*ada}},
		"a restart, then a stop":    {told: []*engineparent.Stopped{nil, ada}, again: 1, stays: []engineparent.Stopped{*ada}},
		"a stop, then a restart":    {told: []*engineparent.Stopped{ada, nil}, again: 1, stays: []engineparent.Stopped{*ada}, failed: 1},
		"neither, before it failed": {failed: 1},
	} {
		parent := &hearsEngine{beside: true}
		start := engineStart{parent: parent, flags: flags, kept: true, imported: true, started: true}
		for _, stays := range tc.told {
			start.goesDown(stays)
		}
		if want := []string{"-config=a.yaml"}; len(tc.told) > 0 && !slices.Equal(parent.next, want) {
			t.Errorf("%s: the next one is started with %q, want %q", name, parent.next, want)
		}
		start.over(errors.New("the broker didn't close"), slog.New(slog.DiscardHandler))
		if parent.again != tc.again || !slices.Equal(parent.stays, tc.stays) || len(parent.failed) != tc.failed {
			t.Errorf("%s: its parent heard %+v, want %d to start it again, %+v to stay down and %d failures", name,
				parent, tc.again, tc.stays, tc.failed)
		}
	}
}

// AN ENGINE WHOSE NODE SOMEBODY REMOVED STAYS DOWN, AND DIDN'T FAIL: its parent hears who removed the node, starts no other
// until somebody has it started, and then with the import that this one never came to.
//
// Mutation: tell of a failure, which has one engine started after another; leave out the import.
func TestAnEngineOfARemovedNodeStaysDown(t *testing.T) {
	t.Parallel()
	flags, err := parseNodeFlags("run", []string{"a.yaml", "-import-company", "b.yaml"}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	node := nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db"))
	if err := node.Started(); err != nil {
		t.Fatal(err)
	}
	parent := &hearsEngine{beside: true}
	start := engineStart{parent: parent, flags: flags, node: node, kept: true, process: "node-c:2"}
	at := time.Unix(1, 0).UTC()
	refused := &engine.NodeRemoved{Removal: coord.NodeRemoval{Node: "node-c", By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1", At: at}}
	start.over(fmt.Errorf("engine: stream: %w", refused), slog.New(slog.DiscardHandler))
	want := engineparent.Stopped{By: "ada", ByKind: iam.ActorHuman, OperatorID: "op-1", Since: at, Process: "node-c:2"}
	if len(parent.failed) != 0 || !slices.Equal(parent.stays, []engineparent.Stopped{want}) ||
		!slices.Equal(parent.next, []string{"-config=a.yaml", "-import-company=b.yaml"}) {
		t.Errorf("its parent heard %+v, want that it stays down for %+v", parent, want)
	}
}

// AN ENGINE THAT DIDN'T FAIL TELLS ITS PARENT NOTHING, or the node would go on without
// end: one that ended well, one somebody told to stop, one asked for its flags alone, and
// one whose node another process is, whatever that one failed at.
//
// Mutation: tell of any of them.
func TestAnEngineThatDidNotFailTellsItsParentNothing(t *testing.T) {
	t.Parallel()
	node := nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db"))
	if err := node.Started(); err != nil {
		t.Fatal(err)
	}
	taken := nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db"))
	kept, err := taken.Keep()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(kept.Release)
	told := &interrupts{}
	told.asked.Store(true)
	broke := errors.New("address already in use")
	for name, tc := range map[string]struct {
		start *engineStart
		err   error
	}{
		"it ended well":           {&engineStart{node: node, kept: true, started: true}, nil},
		"it was told to stop":     {&engineStart{node: node, kept: true, signals: told}, broke},
		"it was asked for a help": {&engineStart{}, flag.ErrHelp},
		"another process is it":   {&engineStart{node: taken}, broke},
	} {
		parent := &hearsEngine{beside: true}
		tc.start.parent = parent
		if tc.start.over(tc.err, slog.New(slog.DiscardHandler)); len(parent.failed) != 0 {
			t.Errorf("%s: it told its parent %+v", name, parent.failed)
		}
	}
}

// AN ENGINE WITH NO PROCESS BESIDE IT TELLS THE REST OF THE FLEET, on a node that has run
// before: whatever starts the next one says nothing to anybody. Seen here by what it can't
// tell, over a file that isn't there.
//
// Mutation: leave it to a parent that isn't there, or tell of a node that somebody is setting up.
func TestAnEngineOnItsOwnTellsTheFleet(t *testing.T) {
	t.Parallel()
	flags, err := parseNodeFlags("engine", []string{filepath.Join(t.TempDir(), "gone.yaml")}, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	fresh, ran := nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db")), nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db"))
	if err := ran.Started(); err != nil {
		t.Fatal(err)
	}
	told := &interrupts{}
	told.asked.Store(true)
	for name, tc := range map[string]struct {
		start *engineStart
		tells bool
	}{
		"its node ran before":     {&engineStart{node: ran, kept: true}, true},
		"it had started":          {&engineStart{node: fresh, kept: true, started: true}, true},
		"its node has never run":  {&engineStart{node: fresh, kept: true}, false},
		"it was told to stop":     {&engineStart{node: ran, kept: true, signals: told}, false},
		"it has a parent process": {&engineStart{node: ran, kept: true, parent: &hearsEngine{beside: true}}, false},
	} {
		if tc.start.parent == nil {
			tc.start.parent = &hearsEngine{}
		}
		tc.start.flags, tc.start.file = flags, engineFile(t.Context(), flags.cfg, slog.New(slog.DiscardHandler))
		var log lockedBuffer
		tc.start.over(errors.New("address already in use"), slog.New(slog.NewTextHandler(&log, nil)))
		if tried := strings.Contains(log.String(), "node_failure_not_told"); tried != tc.tells {
			t.Errorf("%s: it tried to tell the fleet: %t, want %t; its log says %q", name, tried, tc.tells, log.String())
		}
	}
}

// A NODE WHOSE PAST CAN'T BE READ SAYS SO, and is told of as one that never ran.
//
// Mutation: read a failed look as a node that ran, or say nothing of it.
func TestANodeWhosePastCannotBeReadSaysSo(t *testing.T) {
	t.Parallel()
	// A FOLDER THAT IS A FILE, which refuses root's look too.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var log lockedBuffer
	parent := &hearsEngine{beside: true}
	start := engineStart{parent: parent, node: nodestart.Beside(filepath.Join(file, "crewlet.db")), kept: true}
	start.over(errors.New("no store"), slog.New(slog.NewTextHandler(&log, nil)))
	if len(parent.failed) != 1 || parent.failed[0].Ran || !strings.Contains(log.String(), "start_history_unread") {
		t.Errorf("it told its parent %+v, and its log says %q", parent.failed, log.String())
	}
}

// A NODE THAT WAS KILLED HAS WHAT IT HELD AGAIN AS SOON AS IT IS STARTED: its next process finds who the last one was
// beside the store, and gives back what that one left before it claims, so that its own name isn't refused to it.
//
// Mutation: start the engine without what its node is kept by.
func TestAKilledNodeHasWhatItHeldAtOnce(t *testing.T) {
	// Not parallel, as every case that boots a whole node here.
	dir := brokertest.TempDir(t)
	cfg, company := bootstrapForStore(t, dir), companyFile(t, dir, "company.yaml", nil)
	for _, killed := range []bool{true, false} {
		var out lockedBuffer
		// THE ENGINE ALONE: below a parent it would drain once that one is killed.
		node := runProgram(t, &out, engineparent.Command, "-config", cfg, "-company", company,
			"-log-format", "json", "-roles", "data,ingress,workers")
		alive, stop := startedNode(t, node, &out)
		eventually(t, "the engine to start", alive, func() bool { return logOrder(out.String(), "engine_started")[0] >= 0 })
		if killed {
			if err := node.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the kill to end it", func() bool { return true }, func() bool { return !alive() })
			continue
		}
		stop()
		at := logOrder(out.String(), "leases_given_back", "engine_started", "node_presence_refused")
		if at[0] < 0 || at[0] > at[1] || at[2] >= 0 {
			t.Errorf("its next process gave back at line %d of its log what the killed one held, started at %d and "+
				"was refused its own presence at %d; want the first before the second, and never the third", at[0], at[1], at[2])
		}
	}
}
