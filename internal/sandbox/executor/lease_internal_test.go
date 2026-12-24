package executor

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// leasedBoxes is two boxes whose homes' dir is a link to one directory, and it.
func leasedBoxes(t *testing.T, dir func(Paths) string) (first, second sandbox.Sandbox, shared string) {
	t.Helper()
	first, second, shared = storesBox(t), storesBox(t), t.TempDir()
	for _, box := range []sandbox.Sandbox{first, second} {
		link(t, shared, dir(PathsFor(box)))
	}
	return first, second, shared
}

// kimiLaunched writes what a launch in box does and answers its settings, which name
// the run's profile.
func kimiLaunched(t *testing.T, box sandbox.Sandbox) kimiSettings {
	t.Helper()
	if _, err := (Kimi{}).WriteConfig(t.Context(), box, sandbox.RunRequest{System: "THE SEAT'S"}, Session{}, PathsFor(box)); err != nil {
		t.Fatal(err)
	}
	var s kimiSettings
	readJSON(t, box, PathsFor(box).KimiSettings(), &s)
	return s
}

// A KIMI RUN'S PROFILE IN A LINKED DIRECTORY OUTLIVES ANOTHER BOX'S LAUNCH: each box
// removes its own as its run is cleared and never another's, both runs gone nothing
// is left, and a person's files stay throughout. Each says that it is none to choose
// for a subagent, and nothing of the seat there.
//
// Mutations, each red: keep the profile under the one directory every clear removes;
// remove every run's; drop the release; leave the description as in the home.
func TestAKimiRunsLinkedProfileOutlivesAnotherBoxsLaunch(t *testing.T) {
	t.Parallel()
	first, second, shared := leasedBoxes(t, Paths.KimiHome)
	agents := shared + "/agents"
	theirs := []string{"crewlet-run-notes.md", "crewlet/reviewer.md", "reviewer.md"}
	for _, f := range theirs {
		put(t, agents, f, "a person's\n")
	}
	stand := func(when string, runs ...string) {
		t.Helper()
		var got []string
		if err := filepath.WalkDir(agents, func(at string, d os.DirEntry, err error) error {
			if rel, _ := filepath.Rel(agents, at); err == nil && !d.IsDir() {
				got = append(got, rel)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		want := slices.Sorted(slices.Values(append(runs, theirs...)))
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("%s the shared agents hold %q, want %q", when, got, want)
		}
	}
	file := func(s kimiSettings) string { return "crewlet-run-" + strings.TrimPrefix(s.Profile, "crewlet-") + ".md" }
	clearBox := func(box sandbox.Sandbox) {
		t.Helper()
		if _, err := NewKimi().ClearArtifacts(t.Context(), box); err != nil {
			t.Fatal(err)
		}
	}
	a := kimiLaunched(t, first)
	profile := readBoxFile(agents, file(a))
	head, _, _ := strings.Cut(profile, "tools:")
	if !strings.Contains(profile, "THE SEAT'S") || !strings.HasPrefix(head, "---\nname: "+a.Profile+"\n") ||
		!strings.Contains(head, "Never choose it for a subagent") || strings.Contains(head, "seat") {
		t.Errorf("the profile reads:\n%s", profile)
	}
	clearBox(second)
	b := kimiLaunched(t, second)
	stand("with both runs going", file(a), file(b))
	clearBox(first)
	stand("with the second's going", file(b))
	clearBox(second)
	stand("with neither")
}

// A DEAD RUN'S FILE GOES BY ITS LEASE AND NO OTHER, under every shell a box may have:
// a launch's look removes one untouched for a lease, and never one touched since, one a
// run touches between its two looks (a machine's runs that slept past the lease wake
// together, the launch looking first), a link, or a file no run's name matches however
// old. With none lapsed it looks once.
//
// Mutations, each red: drop the look, turn its comparison about, widen the names, or
// remove at the first look.
func TestADeadRunsLeasedFileGoesByItsLease(t *testing.T) {
	t.Parallel()
	const live, dead, linked = "crewlet-run-00000000000a.md", "crewlet-run-00000000000b.md", "crewlet-run-00000000000c.md"
	const wakes = "crewlet-run-00000000000d.md"
	underEveryShell(t, func(t *testing.T, argv []string) {
		for _, c := range []struct {
			name  string
			ages  map[string]time.Duration
			waits string
			goes  []string
		}{
			{"none lapsed", map[string]time.Duration{live: 0, wakes: (heldLapseSeconds - 60) * time.Second}, "", nil},
			{"one dead, one that wakes", map[string]time.Duration{live: 0, dead: (heldLapseSeconds + 60) * time.Second, wakes: time.Hour},
				"5\n", []string{dead}},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				p, bin := Paths{Home: t.TempDir()}, t.TempDir()
				at := p.KimiAgents() + "/"
				writeHostProgram(t, bin+"/sleep", []byte("#!/bin/sh\necho \"$1\" >> "+shellword.Quote(bin+"/calls-sleep")+
					"\ntouch "+shellword.Quote(at+wakes)+"\n"), 0o700)
				ages := maps.Clone(c.ages)
				ages["crewlet-run-notes.md"], ages["crewlet-run-00000000000B.md"], ages["reviewer.md"] = time.Hour, time.Hour, time.Hour
				for name, age := range ages {
					putAt(t, at+name, "x")
					aged(t, at+name, age)
				}
				link(t, at+"reviewer.md", at+linked)
				if code, _, said := saidUnder(t, argv, bin, kimiLeasedProfile(p).look()); code != 0 || said != "" {
					t.Fatalf("the look ended %d saying %q", code, said)
				}
				want := append(slices.Collect(maps.Keys(ages)), linked)
				want = slices.DeleteFunc(want, func(f string) bool { return slices.Contains(c.goes, f) })
				entries, err := os.ReadDir(at)
				if err != nil {
					t.Fatal(err)
				}
				got := make([]string, len(entries))
				for i, e := range entries {
					got[i] = e.Name()
				}
				if slices.Sort(want); !slices.Equal(got, want) {
					t.Errorf("after the look the agents hold %q, want %q", got, want)
				}
				if waited := readAt(bin + "/calls-sleep"); waited != c.waits {
					t.Errorf("the look waited %q, want %q", waited, c.waits)
				}
			})
		}
	})
}

// A LAUNCH LOOKS OVER THE DIRECTORY IT WRITES IN: a dead run's profile is gone once
// another box launched there, the person's stay.
//
// Mutation, red: drop the look from the launch.
func TestAKimiLaunchLooksOverItsAgents(t *testing.T) {
	t.Parallel()
	first, second, shared := leasedBoxes(t, Paths.KimiHome)
	dead := shared + "/agents/crewlet-run-" + strings.TrimPrefix(kimiLaunched(t, first).Profile, "crewlet-") + ".md"
	aged(t, dead, time.Hour)
	kimiLaunched(t, second)
	if _, err := os.Lstat(dead); !os.IsNotExist(err) {
		t.Errorf("the dead run's profile stands after another launch: %v", err)
	}
}

// A LEASED FILE'S RECORD REMOVES A RUN'S FILE OF THAT DIRECTORY OR NOTHING, the run
// able to write the record too.
//
// Mutation, red: remove what the record names.
func TestALeasedFilesRecordRemovesNothingElse(t *testing.T) {
	t.Parallel()
	first, _, shared := leasedBoxes(t, Paths.KimiHome)
	p, notes := PathsFor(first), t.TempDir()
	put(t, notes, "notes.md", "a person's\n")
	put(t, shared, "agents/reviewer.md", "a person's\n")
	for _, at := range []string{notes + "/notes.md", p.KimiAgents() + "/reviewer.md", p.KimiAgents() + "/../agents/reviewer.md", ""} {
		put(t, filepath.Dir(p.KimiProfileLeased()), filepath.Base(p.KimiProfileLeased()), at)
		if _, err := NewKimi().ClearArtifacts(t.Context(), first); err != nil {
			t.Fatal(err)
		}
		if readBoxFile(notes, "notes.md") == "" || readBoxFile(shared, "agents/reviewer.md") == "" {
			t.Fatalf("a record naming %q removed a person's file", at)
		}
		if _, err := os.Lstat(p.KimiProfileLeased()); !os.IsNotExist(err) {
			t.Errorf("the record naming %q stays: %v", at, err)
		}
	}
}
