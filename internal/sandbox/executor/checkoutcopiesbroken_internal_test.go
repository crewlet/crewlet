package executor

import (
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A REMOVAL WHOSE LOCK ANOTHER RUN BROKE TAKES NOTHING MORE: it asks before each
// file, each directory and the copy's list, and stops, saying so once, whatever
// it was at, leaving the lock, the list and what still stands to the run that
// has the directory now.
//
// Mutations, each red: ask before the copy alone; ask before no file; ask before
// no directory; let the list go, or be written, unasked.
func TestARemovalWhoseLockWasBrokenTakesNothingMore(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		tool, args string // the program past whose nth call with args, a shell pattern, the lock is broken
		nth        string
		new        bool // whether another run landed its own copy there meanwhile
		left       bool // whether a skill's script left a file in the copy
		stays      []string
	}{
		"at a file's checksum":             {tool: "sha256sum", args: "*", nth: "2", stays: []string{".crewlet-copy", "notes", "sub/data"}},
		"at the last file's removal":       {tool: "rm", args: "'-f ./data'", nth: "1", stays: []string{"sub/"}},
		"as the copy's directory went":     {tool: "rmdir", args: "*/repo:s", nth: "1", new: true, stays: []string{"SKILL.md"}},
		"as what is left there was listed": {tool: "sed", args: "'1d;$d '*", nth: "2", left: true, stays: []string{"sub/mine"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			shared, runs := copyRuns(t, "ONE")
			r, copied, list := runs[0], shared+"/repo:s", shared+copyLists+"/repo:s"
			r.start(t)
			if c.left {
				putAt(t, copied+"/sub/mine", "MINE")
			}
			want, lock, q := readAt(list), shared+heldShared+".lock", shellword.Quote
			real := prereqtest.OnPath(t, c.tool, "the case runs the box's script", "install "+c.tool)
			tools := t.TempDir()
			broken := "printf another > " + q(lock)
			if c.new {
				want = "ANOTHER RUN'S\n"
				broken += "; mkdir " + q(copied) + "; echo S > " + q(copied+"/SKILL.md") + `; echo "ANOTHER RUN'S" > ` + q(list)
			}
			calls := q(tools + "/calls")
			putAt(t, tools+"/"+c.tool, "#!/bin/sh\n"+q(real)+" \"$@\"; rc=$?\ncase $* in "+c.args+") echo >> "+calls+
				"; [ $(wc -l < "+calls+") != "+c.nth+" ] || { "+broken+"; };; esac\nexit $rc\n")
			if err := os.Chmod(tools+"/"+c.tool, 0o700); err != nil { //nolint:gosec // a program the case runs
				t.Fatal(err)
			}
			said, err := r.tried(t, "PATH="+q(tools)+":$PATH; export PATH; "+Codex{}.checkoutHome(r.p).restore())
			if err != nil {
				t.Errorf("the run's end failed though its own hold went: %v", err)
			}
			if readAt(lock) != "another" {
				t.Fatalf("the lock reads %q, so it was not broken where this case has it: %q", readAt(lock), said)
			}
			if strings.Count(said, "the lock was broken from under the hold") != 1 {
				t.Errorf("the end said %q, want it said once that its lock was broken", said)
			}
			if got := readAt(list); got != want {
				t.Errorf("the copy's list reads %q, want it as it was, %q", got, want)
			}
			var stays []string
			for _, name := range c.stays {
				if _, err := os.Lstat(copied + "/" + name); err != nil {
					t.Errorf("%s went after the lock did: %v", name, err)
				} else if !strings.HasSuffix(name, "/") {
					stays = append(stays, name)
				}
			}
			if got := copyNames(t, copied); strings.Join(got, " ") != strings.Join(stays, " ") {
				t.Errorf("the copy holds %q, want %q", got, stays)
			}
		})
	}
}
