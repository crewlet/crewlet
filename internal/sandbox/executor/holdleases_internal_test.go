package executor

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// aged sets the time of the file or directory at back by d.
func aged(t *testing.T, at string, d time.Duration) {
	t.Helper()
	then := time.Now().Add(-d)
	if err := os.Chtimes(at, then, then); err != nil {
		t.Fatal(err)
	}
}

// clocks is a box's `date` reading each way out by more than a lease, a stand-in
// program's directory ([standIns]) by what it does.
func clocks(t *testing.T) map[string]string {
	t.Helper()
	date := prereqtest.OnPath(t, "date", "the case's box reads its clock by it", "install coreutils")
	bins := map[string]string{}
	for name, by := range map[string]string{"ahead": "+200 seconds", "behind": "-200 seconds"} {
		bins[name] = t.TempDir()
		writeHostProgram(t, bins[name]+"/date", []byte("#!/bin/sh\nexec "+shellword.Quote(date)+" -d '"+by+"' \"$@\"\n"), 0o700)
	}
	return bins
}

// NO BOX'S CLOCK DECIDES WHOSE RUN IS DEAD, UNDER EVERY SHELL A BOX MAY RUN: a
// holder's entry, the lock a look meets, what a launch left as it took its hold and
// a staging another box builds in are each judged by the time the shared directory gives a file made now,
// so one touched just now stands and one touched four minutes ago goes, whether
// the judging box's own clock runs 200 s ahead or 200 s behind.
//
// Mutations, each red: read now off `date`, at the entries, at the lock, at what a
// launch left or at a staging.
func TestNoBoxsClockDecidesWhoseRunIsDead(t *testing.T) {
	t.Parallel()
	const name, text, person, run = "crewlet:deploy", "deploy\n", `{"theme":"dark"}`, `{"run":1}`
	bins := clocks(t)
	// Each answers what is judged, the script judging it, and whether it stood.
	cases := map[string]func(t *testing.T, age time.Duration) (script string, stood func() bool){
		"a holder of a home file": func(t *testing.T, age time.Duration) (string, func() bool) {
			s := newSharedBoxes(t, 2, person)
			s.hold(0)
			if err := os.Remove(s.paths[0].CopilotHeldSettings() + heldToken); err != nil { // or it is known live by it
				t.Fatal(err)
			}
			putAt(t, s.target, run)
			aged(t, s.target, time.Hour) // the run's own text, so nothing is said of it
			aged(t, s.entries()[0], age)
			p := s.paths[1]
			return holdHomeShell(p.CopilotSettings(), p.CopilotHeldSettings(), p.Box), func() bool { return readAt(s.target) == run }
		},
		"a holder of a skill": func(t *testing.T, age time.Duration) (string, func() bool) {
			shared, boxes, paths := skillBoxes(t)
			writeMuseSkill(t, boxes[0], paths[0], name, text)
			file := filepath.Join(shared, name, "SKILL.md")
			aged(t, file+heldShared+".d/"+readAt(paths[0].MuseSkillHeld(name)+heldToken), age)
			return dropDeadSkills(paths[1].MuseSkills()), func() bool { return readAt(file) == text }
		},
		"the holder of a lock": func(t *testing.T, age time.Duration) (string, func() bool) {
			shared, boxes, paths := skillBoxes(t)
			writeMuseSkill(t, boxes[0], paths[0], name, text)
			file := filepath.Join(shared, name, "SKILL.md")
			lapse(t, file+heldShared+".d/*")
			putAt(t, file+heldShared+".lock", "another-look")
			aged(t, file+heldShared+".lock", age)
			return dropDeadSkills(paths[1].MuseSkills()), func() bool { return readAt(file) == text }
		},
		"a launch taking its hold": func(t *testing.T, age time.Duration) (string, func() bool) {
			shared, _, paths := skillBoxes(t)
			left := filepath.Join(shared, skillNew+"0123456789abcdef")
			if err := os.Mkdir(left, 0o700); err != nil {
				t.Fatal(err)
			}
			aged(t, left, age)
			return dropDeadSkills(paths[1].MuseSkills()), func() bool { _, err := os.Stat(left); return err == nil }
		},
		"a staging": func(t *testing.T, age time.Duration) (string, func() bool) {
			home := t.TempDir()
			h := checkoutHome{box: "box-1", skills: home + "/skills", state: home + "/state"}
			putAt(t, h.skills+"/mine/SKILL.md", "mine\n")
			staging := home + "/" + siblingStagings + "box-2"
			putAt(t, staging+"/repo:s/SKILL.md", "BUILT")
			aged(t, staging, age)
			return h.removeSiblingStaging(), func() bool { return readAt(staging+"/repo:s/SKILL.md") == "BUILT" }
		},
	}
	underEveryShell(t, func(t *testing.T, argv []string) {
		for clock, bin := range bins {
			for what, set := range cases {
				for when, age := range map[string]time.Duration{"alive": 0, "dead": (heldLapseSeconds + 60) * time.Second} {
					t.Run(clock+"/"+what+"/"+when, func(t *testing.T) {
						t.Parallel()
						script, stood := set(t, age)
						code, _, said := saidUnder(t, argv, bin, script)
						if code != 0 || said != "" {
							t.Errorf("it ended %d saying %q, want 0 and nothing said", code, said)
						}
						if stood() != (age == 0) {
							t.Errorf("touched %s ago, it stands: %v, want %v", age, stood(), age == 0)
						}
					})
				}
			}
		}
	})
}

// NOR WHOSE COPIED SKILL GOES: beside a live run's copy, a launch whose clock runs
// ahead leaves the copy and its run's entry as they are.
//
// Mutation: read now off `date` at the entries.
func TestNoBoxsClockTakesALiveRunsCopy(t *testing.T) {
	t.Parallel()
	bin := clocks(t)["ahead"]
	shared, runs := copyRuns(t, "ONE", "TWO")
	runs[0].start(t)
	entry, copied := runs[0].entry(), shared+"/repo:s/sub/data"
	want := readAt(copied)
	runCodexRepoGate(t, runs[1].p, runs[1].work, bin+":"+os.Getenv("PATH"))
	if _, err := os.Stat(entry); err != nil || want == "" || readAt(copied) != want {
		t.Errorf("the live run's entry is gone or its copy changed: %v, %q, want %q", err, readAt(copied), want)
	}
}
