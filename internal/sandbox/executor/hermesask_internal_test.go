package executor

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE HERMES THE ENGINE ASKS OF A RUN'S SESSION IS THE ONE THE RUN WAS LAUNCHED
// WITH: the live count and the record's read, each an exec of its own, find it
// in the box's own bin directory, before another the person's profile puts on
// PATH, and through that profile where the box's directory holds none,
// whatever the profile prints.
//
// Mutation: ask off the exec's own PATH, or with the box's directory last, or
// in a shell that reads no profile, and a row goes red.
func TestTheHermesAskedOfASessionIsTheOneItsRunWasLaunchedWith(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		own, profile bool
		want         string
	}{
		"in the box's bin directory alone":          {own: true, want: "own"},
		"there, and another on the profile's PATH":  {own: true, profile: true, want: "own"},
		"only where the person's profile finds one": {profile: true, want: "profile"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			real, err := local.Create(t.Context(), sandbox.Spec{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = real.Close(t.Context()) })
			box := homeFiles(real)
			paths := PathsFor(box)
			counts := map[string]int{"own": 4, "profile": 9}
			hermes := func(dir, who string) {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				// `--run-module cProfile -o /dev/null <script> <command> <args>`.
				writeHostProgram(t, filepath.Join(dir, "hermes"), []byte("#!/bin/sh\ncase \"$6\" in\n"+
					"requests) echo 'crewlet-carry ok "+string(rune('0'+counts[who]))+"' ;;\n"+
					"dump) printf "+who+" > \"${10}\"; echo 'crewlet-carry ok' ;;\nesac\n"), 0o700)
			}
			if c.own {
				hermes(paths.BinDir(), "own")
			}
			if c.profile {
				dir := filepath.Join(paths.Home, "person-bin")
				hermes(dir, "profile")
				if err := box.WriteFile(t.Context(), paths.Home+"/.profile",
					[]byte("PATH="+dir+":\"$PATH\"\necho welcome back\n")); err != nil {
					t.Fatal(err)
				}
			}
			if err := box.WriteFile(t.Context(), paths.HermesRunStart(), []byte(hermesFixtureTitle+" 0\n")); err != nil {
				t.Fatal(err)
			}
			if n, ok, err := (Hermes{}).storeRequests(t.Context(), box, paths); err != nil || !ok || n.requests != counts[c.want] {
				t.Errorf("the count is %+v, %v (%v); want the %s Hermes's %d", n, ok, err, c.want, counts[c.want])
			}
			record, err := hermesRecordDump(t.Context(), box, hermesFixtureTitle)
			if err != nil {
				t.Fatalf("the record's read: %v; want the %s Hermes's", err, c.want)
			}
			defer func() { _ = record.Close() }()
			if got, err := io.ReadAll(record); err != nil || string(got) != c.want {
				t.Errorf("the record is %q (%v), want the %s Hermes's", got, err, c.want)
			}
		})
	}
}
