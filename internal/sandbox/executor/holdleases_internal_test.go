package executor

import (
	"os"
	"path/filepath"
	"strings"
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
			return holdHomeShell(p.CopilotSettings(), p.CopilotHeldSettings(), p.Box, ""), func() bool { return readAt(s.target) == run }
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

// refresherUnder is one Copilot run holding a home file, its script's start with
// its refresher run by the shell argv names, as a box's `sh`, and stands put
// before the refresher's loop, and the entry it renews.
func refresherUnder(t *testing.T, argv []string, stands string) (p Paths, entry, script string) {
	t.Helper()
	s := newSharedBoxes(t, 1, `{"theme":"dark"}`)
	s.hold(0)
	bin := t.TempDir()
	if err := os.Symlink(argv[0], bin+"/sh"); err != nil {
		t.Fatal(err)
	}
	const begins = `hrn=0 hrl=; `
	script = heldRefresh(s.paths[0])
	if strings.Count(script, begins) != 1 {
		t.Fatal("the refresher's loop begins some other way, so the case stands nothing in for it")
	}
	return s.paths[0], s.entries()[0], "PATH=" + shellword.Quote(bin) + `:"$PATH"; ` +
		strings.Replace(script, begins, begins+stands, 1)
}

// A LOOK THAT WAITS ON NOBODY BREAKS A LOCK AS OLD AS A LEASE ONLY ONCE IT SAW IT
// STAND ON, two seconds, UNDER EVERY SHELL A BOX MAY RUN: a machine that slept made
// a live holder's as old. One let go of meanwhile is had, one another holder took
// is left to it, and a young one is left at once.
//
// Mutations, each red: break it by its age alone; wait on for the new holder.
func TestALookBreaksAnOldLockOnlyOnceItStoodOn(t *testing.T) {
	t.Parallel()
	const stands = heldLockBreak - heldLockSeen
	underEveryShell(t, func(t *testing.T, argv []string) {
		for name, tc := range map[string]struct {
			age   time.Duration
			fifth string // what happens to the lock at the fifth sleep
			polls int
			had   bool
		}{
			"it stands on":             {time.Hour, ":", stands, true},
			"it is let go of":          {time.Hour, `rm -f "$k.lock"`, 5, true},
			"another holder takes it":  {time.Hour, `printf another > "$k.lock"`, stands, false},
			"one younger than a lease": {time.Minute, ":", 0, false},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				k := t.TempDir() + "/settings.json" + heldShared
				putAt(t, k+".lock", "first")
				aged(t, k+".lock", tc.age)
				code, out, said := saidUnder(t, argv, "", `n=0; sleep() { n=$((n+1)); echo .; [ "$n" != 5 ] || { `+tc.fifth+`; }; }; k=`+
					shellword.Quote(k)+`; ( `+heldLockNow()+`; echo had )`)
				if code != 0 || said != "" {
					t.Fatalf("the look ended %d saying %q", code, said)
				}
				if polls, had := strings.Count(out, "."), strings.Contains(out, "had"); polls != tc.polls || had != tc.had {
					t.Errorf("the look had the lock %v after %d polls, want %v after %d", had, polls, tc.had, tc.polls)
				}
			})
		}
	})
}

// A RUN RENEWS ITS LEASE BY THE CLOCK, UNDER EVERY SHELL A BOX MAY RUN: once a
// minute has passed on it, however few sleeps did, as where its machine slept, and
// once it was set back. Where no minute has passed, or no clock is read, sixty
// sleeps renew it.
//
// Mutations, each red: count the sleeps alone; go by the clock alone; pass over a
// clock set back.
func TestARunRenewsItsLeaseByTheClock(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for name, tc := range map[string]struct {
			first, then string // what `date` answers, "" for a failure: at first, and past the third sleep
			renewed     string // the sleep that first finds the entry touched since
		}{
			"a minute on":             {"1800000000", "1800000060", "4"},
			"an hour on":              {"1800000000", "1800003600", "4"},
			"set back":                {"1800000000", "1799999990", "4"},
			"a second under a minute": {"1800000000", "1800000059", "61"},
			"read no more":            {"1800000000", "", "61"},
			"never read":              {"", "", "61"},
			"no number":               {"1800000000", "noon", "61"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				putAt(t, dir+"/first", tc.first)
				putAt(t, dir+"/then", tc.then)
				putAt(t, dir+"/old", "")
				aged(t, dir+"/old", time.Hour)
				// THE THIRD SLEEP IS THE LONG ONE: past it the entry was last touched
				// years ago and the clock answers anew.
				_, entry, script := refresherUnder(t, argv, `hst=0 hsn=first; `+
					`date() { hsd=; read -r hsd < "DIR/$hsn"; [ -n "$hsd" ] && echo "$hsd"; }; `+
					`sleep() { hst=$((hst+1)); if [ "$hst" = 3 ]; then touch -t 200001010000 "ENTRY"; hsn=then; `+
					`elif [ "$hst" -gt 3 ] && [ "ENTRY" -nt "DIR/old" ]; then echo "$hst" > "DIR/next"; mv "DIR/next" "DIR/renewed"; `+
					`kill "$$"; fi; }; `)
				script = strings.NewReplacer("DIR", dir, "ENTRY", entry).Replace(script)
				code, _, said := saidUnder(t, argv, "", script+`i=0; until [ -e `+shellword.Quote(dir+"/renewed")+
					` ] || [ "$i" -ge 600 ]; do sleep 0.1; i=$((i+1)); done`)
				if code != 0 || said != "" {
					t.Fatalf("the script ended %d saying %q", code, said)
				}
				if got := strings.TrimSpace(readAt(dir + "/renewed")); got != tc.renewed {
					t.Errorf("the lease was found renewed at sleep %q, want %s", got, tc.renewed)
				}
			})
		}
	})
}
