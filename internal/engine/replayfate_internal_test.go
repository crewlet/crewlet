package engine

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// replayFate is what a copy of one signed channel's message does when it is
// replayed at a node that restarted inside its window, where the guard that
// took the original has gone with the process: exactly one field is set.
type replayFate struct {
	// addressed is the test, as "<package dir>.<TestName>", showing that the
	// copy names the boot that took it and runs nothing at a later one.
	addressed string
	// tolerated is why running the copy again is accepted.
	tolerated string
}

// replayAfterRestart is every signedask channel the tree builds, by name, and
// what a replay after a restart does there (internal/signedask, "A restart
// forgets, so a write names the process it is for").
var replayAfterRestart = map[string]replayFate{
	"estate":                {addressed: "internal/estate.TestAWriteReplayedAfterItsNodeRestartsRunsOnce"},
	"fleet.broker":          {addressed: "internal/engine.TestARemovalReplayedAfterTheMemberRestartsRemovesNothing"},
	"fleet.node":            {addressed: "internal/engine.TestAnOrderReplayedAfterTheNodeRestartedDoesNothing"},
	"sandbox.box_archive":   {addressed: "internal/engine.TestAnArchiveAskReplayedAfterTheNodeRestartsSealsNothing"},
	"assistant.stop":        {addressed: "internal/assistant/live.TestAStopReplayedAfterARestartStopsNothing"},
	"browser.view":          {addressed: "internal/browser/screen.TestOnlyTheIncarnationTheSeatsLeaseNamesAnswersAView"},
	"browser.input":         {addressed: "internal/browser/control.TestOnlyTheSeatsHolderAnswersAnInputAndAMoveIsAskedAgain"},
	"mcpbridge.open":        {addressed: "internal/httprelay.TestAnOpenReplayedAtARestartedHolderRunsNothing"},
	"meet.claim":            {addressed: "internal/engine.TestAMeetClaimReplayedAfterItsHolderRestartsClaimsNothing"},
	"mcpbridge.frame":       {tolerated: "a frame goes to its exchange's subject, which nobody serves once the process that opened it restarts"},
	"seat.steer":            {tolerated: "a restarted desk holds no turn, so the note is answered as no turn's; one that reached a run's record is kept once by its NoteID"},
	"sandbox.box_read":      {tolerated: "the host reads back only what the run's row still licenses and pauses the box as the collection does"},
	"sandbox.box_read_held": {tolerated: "it says whether a box read is in hand and changes nothing"},
	"assistant.replay":      {tolerated: "it hands back a turn's frames and changes nothing"},
	"live.relay":            {tolerated: "it answers what the peer's appliers committed and changes nothing"},
	"code.search":           {tolerated: "it reads the repositories it is assigned and changes nothing"},
	"code.repair":           {tolerated: "it has the node repair the copies it knows are damaged then, which is what was asked and harms nothing"},
	"mcp.check":             {tolerated: "it starts a server, lists its tools and stops it: a probe a person asked for, on a node it names"},
	"assistant.frame":       {tolerated: "a one-way frame keeps no id: a copy says only what the original said, until it expires"},
	"presence":              {tolerated: "a one-way frame keeps no id: a copy says only what the original said, until it expires"},
	"presence.people":       {tolerated: "a copy holds a person's notifications back a minute, only until their node's next frame"},
	"browser.frame":         {tolerated: "a one-way frame keeps no id: a copy says only what the original said, until it expires"},
}

// EVERY SIGNEDASK CHANNEL SAYS WHAT A REPLAY AFTER A RESTART DOES, since a
// guard's ids die with its process: a channel whose replay would write names
// the boot it is for, shown by a test that exists, or states why running a
// copy again is accepted. The channels are the walk's of
// TestEverySignedChannelTheTreeBuildsIsClaimed, by name; an unlisted one, a
// listed one nothing builds, or a named test that is gone fails. Mutation:
// build a channel the table does not list, or drop "estate" from it, and this
// fails.
func TestEverySignedAskChannelSaysWhatAReplayAfterARestartDoes(t *testing.T) {
	t.Parallel()
	walk := walkSignedChannels(t)
	built := map[string]string{}
	for _, b := range walk.built {
		if b.kind == twoWay || b.kind == oneWay {
			built[b.name] = b.built
		}
	}
	for name, at := range built {
		fate, listed := replayAfterRestart[name]
		switch {
		case !listed:
			t.Errorf("%s builds the signed channel %q, which replayAfterRestart does not list: a guard "+
				"forgets its ids at a restart, so say whether its requests name the boot they are for "+
				"(and the test showing a later boot runs nothing) or why a copy run again is accepted",
				at, name)
		case (fate.addressed == "") == (fate.tolerated == ""):
			t.Errorf("replayAfterRestart[%q] must name exactly one of a test or a reason", name)
		case fate.addressed != "":
			if err := testExists(walk.root, fate.addressed); err != nil {
				t.Errorf("replayAfterRestart[%q]: %v", name, err)
			}
		}
	}
	for name := range replayAfterRestart {
		if _, ok := built[name]; !ok {
			t.Errorf("replayAfterRestart lists %q, which no call the walk read builds: take it out", name)
		}
	}
}

// testExists is nil where a _test.go file of the package directory a names,
// "<dir>.<TestName>" under root, declares the test.
func testExists(root, a string) error {
	dot := strings.LastIndex(a, ".")
	if dot < 0 || !strings.HasPrefix(a[dot+1:], "Test") {
		return fmt.Errorf("%s is not <package dir>.<TestName>", a)
	}
	dir, name := filepath.Join(root, filepath.FromSlash(a[:dot])), a[dot+1:]
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
				return nil
			}
		}
	}
	return fmt.Errorf("%s names a test its package does not declare", a)
}
