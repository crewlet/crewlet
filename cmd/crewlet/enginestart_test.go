package main

import (
	"errors"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/version"
)

// hearsFailure is a parent process, which nobody is where beside is false.
type hearsFailure struct {
	beside bool
	failed []engineparent.Failure
	next   []string
}

func (p *hearsFailure) Beside() bool { return p.beside }

func (p *hearsFailure) Failed(f engineparent.Failure, next ...string) error {
	p.failed, p.next = append(p.failed, f), next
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
		start        engineStart
		started, ran bool
		next         []string
	}{
		"before it read its flags":    {start: engineStart{}},
		"before it read its file":     {start: engineStart{flags: flags}, next: again},
		"on a node that never ran":    {start: engineStart{flags: flags, node: nodestart.Beside(filepath.Join(t.TempDir(), "crewlet.db")), kept: true}, next: again},
		"on one that did":             {start: engineStart{flags: flags, node: ranBefore, kept: true, process: "node-a:1"}, ran: true, next: again},
		"once the company was landed": {start: engineStart{flags: flags, node: ranBefore, kept: true, imported: true}, ran: true, next: again[:1]},
		"once it had started": {start: engineStart{flags: flags, node: ranBefore, kept: true, imported: true, started: true},
			started: true, ran: true, next: again[:1]},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parent := &hearsFailure{beside: true}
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
	release, err := taken.Keep()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	told := &interrupts{}
	told.asked.Store(true)
	broke := errors.New("address already in use")
	for name, tc := range map[string]struct {
		start engineStart
		err   error
	}{
		"it ended well":           {engineStart{node: node, kept: true, started: true}, nil},
		"it was told to stop":     {engineStart{node: node, kept: true, signals: told}, broke},
		"it was asked for a help": {engineStart{}, flag.ErrHelp},
		"another process is it":   {engineStart{node: taken}, broke},
	} {
		parent := &hearsFailure{beside: true}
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
		start engineStart
		tells bool
	}{
		"its node ran before":     {engineStart{node: ran, kept: true}, true},
		"it had started":          {engineStart{node: fresh, kept: true, started: true}, true},
		"its node has never run":  {engineStart{node: fresh, kept: true}, false},
		"it was told to stop":     {engineStart{node: ran, kept: true, signals: told}, false},
		"it has a parent process": {engineStart{node: ran, kept: true, parent: &hearsFailure{beside: true}}, false},
	} {
		if tc.start.parent == nil {
			tc.start.parent = &hearsFailure{}
		}
		tc.start.flags = flags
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
	parent := &hearsFailure{beside: true}
	start := engineStart{parent: parent, node: nodestart.Beside(filepath.Join(file, "crewlet.db")), kept: true}
	start.over(errors.New("no store"), slog.New(slog.NewTextHandler(&log, nil)))
	if len(parent.failed) != 1 || parent.failed[0].Ran || !strings.Contains(log.String(), "start_history_unread") {
		t.Errorf("it told its parent %+v, and its log says %q", parent.failed, log.String())
	}
}
