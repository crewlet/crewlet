package engineparent_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
)

// ONLY WHAT TELLS OF THE PROGRAM IS HELD AGAINST IT: one that says why it wouldn't start,
// one that can't even say so, and one that isn't there. One that somebody ended says
// nothing either way, and whoever asked can ask again.
//
// Mutation: leave out the words or the release of the answer; take silence for a start;
// hold a kill against the program; ask without the arguments; keep all that it prints.
func TestAProgramSaysWhetherItWouldStart(t *testing.T) {
	// Not parallel: what it starts takes this process's environment.
	t.Setenv(procgrouptest.GORACE, procgrouptest.StandInRaceOptions())
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	empty := filepath.Join(t.TempDir(), "crewlet")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		program string
		part    []string
		// fails is what it would fail at and version the release that says so, both ""
		// where nothing says that it would.
		fails, version string
		// told is whether there is an answer.
		told bool
	}{
		"it would":                  {os.Args[0], []string{"starts"}, "", "", true},
		"it wouldn't, and says why": {os.Args[0], []string{"fails", "-config=a.yaml"}, "fails -config=a.yaml", "v2", true},
		"it can't even say why": {os.Args[0], []string{"breaks"},
			"ended without an answer (exit status 3): no such library", "", true},
		"it isn't there":    {"/no/such/crewlet", []string{"starts"}, "/no/such/crewlet: no such file", "", true},
		"it is no program":  {empty, []string{"starts"}, "permission denied", "", true},
		"somebody ended it": {os.Args[0], []string{"killed"}, "", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			err := engineparent.Check(ctx, tc.program, tc.part...)
			fails, would := errors.AsType[*engineparent.WouldFail](err)
			switch {
			case tc.fails == "" && (would || tc.told != (err == nil)):
				t.Errorf("answered %v, want that it would start: %t", err, tc.told)
			case tc.fails != "" && (!would || !strings.Contains(fails.Reason, tc.fails) || fails.Version != tc.version):
				t.Errorf("answered %v (%+v), want %q from %q", err, fails, tc.fails, tc.version)
			case would && len(fails.Reason) > 2<<10:
				t.Errorf("answered with %d bytes of what it printed, want how it began", len(fails.Reason))
			}
		})
	}
}

// A CHECK NOBODY WAITS FOR IS ENDED, long before it would end by itself: it is told to stop,
// and killed where it doesn't. What it ends with then is no answer.
//
// Mutation: wait for it all the same, leave one that stays, or hold its status against the
// program.
func TestACheckNobodyWaitsForIsEnded(t *testing.T) {
	// Not parallel, as above.
	t.Setenv(procgrouptest.GORACE, procgrouptest.StandInRaceOptions())
	for _, part := range []string{"leaves", "stays"} {
		t.Run(part, func(t *testing.T) {
			up := filepath.Join(t.TempDir(), "up")
			if err := syscall.Mkfifo(up, 0o600); err != nil {
				t.Fatal(err)
			}
			// Half as long as the stand-in stays where nobody ends it.
			bound, done := context.WithTimeout(t.Context(), within)
			defer done()
			ctx, cancel := context.WithCancel(bound)
			go func() {
				_, _ = os.ReadFile(up) // until the stand-in has opened it
				cancel()
			}()
			err := engineparent.Check(ctx, os.Args[0], part, up)
			if !errors.Is(err, context.Canceled) || bound.Err() != nil {
				t.Errorf("answered %v (%v), want at once that nobody waited for the answer", err, bound.Err())
			}
		})
	}
}
