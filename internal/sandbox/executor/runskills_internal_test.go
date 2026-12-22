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

// skillBoxes is two direct boxes whose homes lead Muse Code's skills directory
// to one directory, and it.
func skillBoxes(t *testing.T) (string, []sandbox.Sandbox, []Paths) {
	t.Helper()
	shared := t.TempDir()
	boxes, paths := linkedBoxes(t, 2, filepath.Join(t.TempDir(), "settings.json"), true)
	for i := range boxes {
		boxes[i] = homeFiles(boxes[i])
		if err := os.MkdirAll(filepath.Dir(paths[i].MuseSkills()), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(shared, paths[i].MuseSkills()); err != nil {
			t.Fatal(err)
		}
	}
	return shared, boxes, paths
}

// holdSkill holds name in box for text, as a launch does before it writes any,
// and answers whether it need not write it, or why it was refused.
func holdSkill(t *testing.T, box sandbox.Sandbox, p Paths, name, text string) (stands bool, refused string) {
	t.Helper()
	skills := []runSkill{{name: name, file: []byte(text)}}
	if err := box.WriteFile(t.Context(), p.RunSkillsStaged()+"/"+name, skills[0].file); err != nil {
		t.Fatal(err)
	}
	res, err := sourced(t.Context(), box, p, holdRunSkills(skills, p.MuseSkills(), p.MuseSkillHeld, p))
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		return false, res.Stderr
	}
	return strings.TrimSpace(res.Stdout) == "="+name, ""
}

// A SKILL IS JUDGED BY EVERY RUN THAT USES IT, whatever stands in the file yet.
// Beside a run that holds the name and has written nothing, a launch with
// another text is refused and one with the same text is told to write it. Once
// the file stands, one with the same text is told it need not; and where the
// using run has changed the file since, one with the text it was written from
// is refused, the file being another run's to keep.
//
// Mutations, each red: judge by the file alone; judge by the entries alone;
// say no skill stands.
func TestASkillIsJudgedByEveryRunThatUsesIt(t *testing.T) {
	t.Parallel()
	const name, text, other = "crewlet:deploy", "deploy\n", "release\n"
	shared, boxes, paths := skillBoxes(t)
	file := filepath.Join(shared, name, "SKILL.md")
	if stands, refused := holdSkill(t, boxes[0], paths[0], name, text); stands || refused != "" {
		t.Fatalf("the first hold answered %v, %q, want a skill to write", stands, refused)
	}
	give := func() {
		t.Helper()
		if err := execOK(t.Context(), boxes[1], releaseRunSkills(paths[1].MuseSkills(), paths[1].MuseSkillHeld, paths[1]),
			"giving up"); err != nil {
			t.Fatal(err)
		}
	}
	if _, refused := holdSkill(t, boxes[1], paths[1], name, other); !strings.Contains(refused, "is in use by another run") {
		t.Errorf("another text beside a run that has not written yet was not refused: %q", refused)
	}
	give()
	if stands, refused := holdSkill(t, boxes[1], paths[1], name, text); stands || refused != "" {
		t.Errorf("the same text beside a run that has not written yet answered %v, %q, want it to write", stands, refused)
	}
	give()
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if stands, refused := holdSkill(t, boxes[1], paths[1], name, text); !stands || refused != "" {
		t.Errorf("the same text, written, answered %v, %q, want it standing", stands, refused)
	}
	give()
	if err := os.WriteFile(file, []byte("the run's own edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, refused := holdSkill(t, boxes[1], paths[1], name, text); !strings.Contains(refused, "is in use by another run") {
		t.Errorf("a file its run changed was not kept from another launch: %q", refused)
	}
}

// A BOX'S OWN LOST RECORDS REFUSE IT NOTHING: a run held a skill and its records
// in the work directory were deleted, so its entry still stands beside the file
// with a fresh lease; its box's next launch, with another text, takes the skill
// over at once.
//
// Mutation: count the box's own entry as another run's.
func TestABoxWhoseSkillRecordsAreLostTakesItsSkillOver(t *testing.T) {
	t.Parallel()
	const name = "crewlet:deploy"
	shared, boxes, paths := skillBoxes(t)
	if _, refused := holdSkill(t, boxes[0], paths[0], name, "deploy\n"); refused != "" {
		t.Fatal(refused)
	}
	records, err := filepath.Glob(paths[0].MuseSkillHeld(name) + "*")
	if err != nil || len(records) == 0 {
		t.Fatalf("the hold left the records %q (%v)", records, err)
	}
	for _, r := range records {
		if err = os.Remove(r); err != nil {
			t.Fatal(err)
		}
	}
	if stands, refused := holdSkill(t, boxes[0], paths[0], name, "release\n"); stands || refused != "" {
		t.Errorf("the box's next launch answered %v, %q, want the skill its to write", stands, refused)
	}
	entries, err := filepath.Glob(filepath.Join(shared, name, "SKILL.md"+heldShared+".d", "*"))
	if err != nil || len(entries) != 1 {
		t.Errorf("the skill has the holders %q (%v), want the box once", entries, err)
	}
}

// A REFUSED LAUNCH LEAVES NOTHING OF ITS SKILLS, judged at the function itself
// so no later put-back hides it: refused at its last skill, it has written
// none, holds none and leaves no directory it made. However long the paths it
// names, it says to its end what to do.
//
// Mutation: drop the release from a refused write, write each skill as it is
// judged, or cut what is said at a readable line's bound.
func TestARefusedLaunchLeavesNothingOfItsSkills(t *testing.T) {
	t.Parallel()
	shared, boxes, paths := skillBoxes(t)
	write := func(i int, skills ...runSkill) error {
		return writeRunSkills(t.Context(), boxes[i], paths[i], skills, paths[i].MuseSkills(), paths[i].MuseSkillHeld)
	}
	if err := write(0, runSkill{"crewlet:deploy", []byte("deploy\n")}); err != nil {
		t.Fatal(err)
	}
	err := write(1, runSkill{"crewlet:review", []byte("review\n")}, runSkill{"crewlet:deploy", []byte("release\n")})
	if err == nil || !strings.Contains(err.Error(), "crewlet:deploy/SKILL.md is in use by another run") ||
		!strings.HasSuffix(err.Error(), "launch it again once that run has ended, or 3 minutes after it was killed") {
		t.Fatalf("the launch was not refused for the skill in use: %v", err)
	}
	left, err := os.ReadDir(shared)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"crewlet:deploy"}) {
		t.Errorf("after the refusal the directory holds %q, want the other run's skill alone", names)
	}
	if records, _ := filepath.Glob(paths[1].MuseSkillHeld("*")); len(records) != 0 {
		t.Errorf("the refused launch still holds %q", records)
	}
	if raw, err := os.ReadFile(filepath.Join(shared, "crewlet:deploy", "SKILL.md")); err != nil || string(raw) != "deploy\n" {
		t.Errorf("the other run's skill reads %q (%v)", raw, err)
	}
}

// writeMuseSkill writes and holds name for text in box as a launch does.
func writeMuseSkill(t *testing.T, box sandbox.Sandbox, p Paths, name, text string) {
	t.Helper()
	if err := writeRunSkills(t.Context(), box, p, []runSkill{{name, []byte(text)}}, p.MuseSkills(), p.MuseSkillHeld); err != nil {
		t.Fatal(err)
	}
}

// lapse sets the time of each file glob names, one at least, an hour back.
func lapse(t *testing.T, glob string) {
	t.Helper()
	at, err := filepath.Glob(glob)
	if err != nil || len(at) == 0 {
		t.Fatalf("%s names %q (%v), want one at least", glob, at, err)
	}
	then := time.Now().Add(-time.Hour)
	for _, f := range at {
		if err = os.Chtimes(f, then, then); err != nil {
			t.Fatal(err)
		}
	}
}

// A LOOK FOR DEAD RUNS' SKILLS TAKES WHAT NO LIVE RUN HOLDS AND WAITS ON NOBODY:
// a skill whose one holder's lease lapsed goes, what stood there back; one a
// live run holds stays beside a dead run's of it, and so does a `crewlet:` skill
// nobody holds. A hold whose lock another has is left at once, one whose lock's
// holder was killed is not.
//
// Mutations, each red: look over none; count a live holder as dead; take a
// skill no hold stands beside; wait for a lock; break none; break any.
func TestALookForDeadRunsSkillsTakesOnlyThose(t *testing.T) {
	t.Parallel()
	const name, text, own = "crewlet:deploy", "deploy\n", "a person's own\n"
	for title, tc := range map[string]struct {
		own    string
		live   bool   // another run joined the skill
		fresh  bool   // the holder's lease
		lock   string // how the hold's lock stands, "" for not at all
		stands bool   // the skill, past the look
	}{
		"lapsed, nothing there before":        {},
		"lapsed, the person's own before":     {own: own},
		"within its lease":                    {fresh: true, stands: true},
		"lapsed, a live run using it too":     {live: true, stands: true},
		"lapsed, its lock taken now":          {own: own, lock: "taken", stands: true},
		"lapsed, its lock left by a dead one": {own: own, lock: "left"},
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			shared, boxes, paths := skillBoxes(t)
			file := filepath.Join(shared, name, "SKILL.md")
			nobodys := filepath.Join(shared, "crewlet:nobodys", "SKILL.md")
			putAt(t, nobodys, "nobody's\n")
			if tc.own != "" {
				putAt(t, file, tc.own)
			}
			writeMuseSkill(t, boxes[0], paths[0], name, text)
			if tc.live {
				writeMuseSkill(t, boxes[1], paths[1], name, text)
			}
			if !tc.fresh {
				lapse(t, file+heldShared+".d/"+readAt(paths[0].MuseSkillHeld(name)+heldToken))
			}
			lock := file + heldShared + ".lock"
			if tc.lock != "" {
				putAt(t, lock, "another-look")
			}
			if tc.lock == "left" {
				lapse(t, lock)
			}
			res, err := boxes[1].Exec(t.Context(), `sleep() { echo waited; exit 9; }; `+dropDeadSkills(paths[1].MuseSkills()),
				sandbox.ExecOptions{})
			if err != nil || res.ExitCode != 0 || res.Stdout+res.Stderr != "" {
				t.Errorf("the look ended %d (%v), saying %q, want 0 and nothing said or waited for", res.ExitCode, err,
					res.Stdout+res.Stderr)
			}
			want := tc.own
			if tc.stands {
				want = text
			}
			if got := readAt(file); got != want {
				t.Errorf("past the look the skill reads %q, want %q", got, want)
			}
			if got := readAt(nobodys); got != "nobody's\n" {
				t.Errorf("past the look the skill nobody holds reads %q", got)
			}
			left, _ := filepath.Glob(file + heldShared + "*")
			_, err = os.Stat(filepath.Dir(file))
			if !tc.stands && (len(left) != 0 || (err == nil) != (tc.own != "")) {
				t.Errorf("past the look %q stand beside the skill, its directory there %v, want no record and the "+
					"directory only where the person had one", left, err == nil)
			}
		})
	}
}

// A SKILL TAKEN BACK IS SAID TO HAVE CHANGED ONLY WHERE SOMEBODY CHANGED IT, by the
// clear of the box it was killed in and by another box's look: a launch writes
// its skill past its hold, so one killed before its script began leaves the file
// newer than its entry, its text its own. An edit is said once, with what the
// file became. With no program for a SHA-256 the time decides alone.
//
// Mutations, each red: judge by the time alone; say no skill's edit; say a
// removed skill is given back; count every text as the launch's where no
// program tells one.
func TestASkillsPutBackSaysOnlyAnEditSomebodyMade(t *testing.T) {
	t.Parallel()
	const name, text = "crewlet:deploy", "deploy\n"
	for title, tc := range map[string]struct {
		own, now string // what the person had before, and what the skill reads as it is taken back
		sumless  bool
		became   string // "" where nothing is said
	}{
		"as its launch wrote it":                    {now: text},
		"as its launch wrote it, over a person's":   {own: "own\n", now: text},
		"edited since":                              {now: "since\n", became: "removed, as there was none before that run"},
		"edited since, over a person's":             {own: "own\n", now: "since\n", became: "given back as it was before that run"},
		"as its launch wrote it, no program to say": {now: text, sumless: true, became: "removed, as there was none before that run"},
	} {
		for _, by := range []string{"its box's clear", "another box's look"} {
			t.Run(title+"/"+by, func(t *testing.T) {
				t.Parallel()
				shared, boxes, paths := skillBoxes(t)
				file := filepath.Join(shared, name, "SKILL.md")
				if tc.own != "" {
					putAt(t, file, tc.own)
				}
				writeMuseSkill(t, boxes[0], paths[0], name, text)
				lapse(t, file+heldShared+".d/*")
				putAt(t, file, tc.now)
				i, script := 1, dropDeadSkills(paths[1].MuseSkills())
				if by == "its box's clear" {
					i, script = 0, "che=1; "+releaseRunSkills(paths[0].MuseSkills(), paths[0].MuseSkillHeld, paths[0])
				}
				if tc.sumless {
					if script = strings.ReplaceAll(script, copySums, "crs=; "); strings.Contains(script, "sha256sum") {
						t.Fatal("the script looks for the program some other way, so this case shows nothing")
					}
				}
				want := ""
				if tc.became != "" {
					want = "crewlet: " + paths[i].MuseSkills() + "/" + name + "/SKILL.md changed after the run that held it was last seen alive, and is " +
						tc.became + ". If you edited it since, that edit is gone: make it again\n"
				}
				res, err := boxes[i].Exec(t.Context(), script, sandbox.ExecOptions{})
				if err != nil || res.ExitCode != 0 || res.Stdout+res.Stderr != want {
					t.Errorf("it ended %d (%v), saying %q, want 0 and %q", res.ExitCode, err, res.Stdout+res.Stderr, want)
				}
				if got := readAt(file); got != tc.own {
					t.Errorf("the skill reads %q past it, want what stood there before the run, %q", got, tc.own)
				}
			})
		}
	}
}

// THE PERSON'S OWN STAYS HELD WHERE IT COULD NOT GO BACK: a look, or a launch
// taking over a dead run's skill, that fails as it writes the person's own back
// has dropped the dead run's entry by then; the next launch still holds and
// gives back the person's own, never the dead run's text.
//
// Mutations, each red: leave no entry behind, at the look or at the hold.
func TestAPersonsSkillThatCouldNotGoBackStaysHeld(t *testing.T) {
	t.Parallel()
	const name, own = "crewlet:deploy", "a person's own\n"
	for _, by := range []string{"a look", "a launch"} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			shared, boxes, paths := skillBoxes(t)
			file := filepath.Join(shared, name, "SKILL.md")
			putAt(t, file, own)
			writeMuseSkill(t, boxes[0], paths[0], name, "deploy\n")
			lapse(t, file+heldShared+".d/*")
			p, next := paths[1], []runSkill{{name, []byte("release\n")}}
			script := dropDeadSkills(p.MuseSkills())
			if by == "a launch" {
				if err := boxes[1].WriteFile(t.Context(), p.RunSkillsStaged()+"/"+name, next[0].file); err != nil {
					t.Fatal(err)
				}
				script = holdRunSkills(next, p.MuseSkills(), p.MuseSkillHeld, p)
			}
			res, err := sourced(t.Context(), boxes[1], p,
				`cat() { case $1 in *`+heldShared+`) return 1;; esac; command cat "$@"; }; `+script)
			if err != nil || !strings.Contains(res.Stderr, "was not put back") || readAt(file) == own {
				t.Fatalf("the premise: the file reads %q past a failed put-back (%v), which said %q", readAt(file), err, res.Stderr)
			}
			release := func() {
				t.Helper()
				if err := execOK(t.Context(), boxes[1], releaseRunSkills(p.MuseSkills(), p.MuseSkillHeld, p), "giving up"); err != nil {
					t.Fatal(err)
				}
			}
			release()
			writeMuseSkill(t, boxes[1], p, name, "release\n")
			release()
			if got := readAt(file); got != own {
				t.Errorf("once the next run ended the skill reads %q, want the person's own", got)
			}
		})
	}
}

// A LAUNCH KILLED AS IT TOOK A SKILL'S HOLD LEAVES NOTHING FOR GOOD: cut right
// after it made a directory, moved one into place or was about to hold, what it
// left goes at the next look once as old as a lease, and never before: until
// then it may be a launch at work. What a person has there stays, their empty
// directory too.
//
// Mutations, each red: make the skill's directory in its place, marked after;
// leave a launch's mark, or its directory not yet moved; take either at once.
func TestALaunchKilledTakingAHoldLeavesNothingForGood(t *testing.T) {
	t.Parallel()
	const name = "crewlet:deploy"
	const cutMark = `rm() { case $#$2 in 2*crewlet-shared.in.*) exit 9;; esac; command rm "$@"; }; `
	for title, tc := range map[string]struct {
		cut     string // a shell function ending the launch where a kill would
		persons string // what the person has in the skill's directory, "/" for the directory alone
	}{
		"as it made a directory":            {cut: `mkdir() { command mkdir "$@"; [ "$1" = -p ] || exit 9; }; `},
		"as it moved it into place":         {cut: `mv() { command mv "$@"; exit 9; }; `},
		"once it held":                      {cut: cutMark},
		"once it held, in an empty one":     {cut: cutMark, persons: "/"},
		"once it held a person's own there": {cut: cutMark, persons: "/SKILL.md"},
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			shared, boxes, paths := skillBoxes(t)
			if tc.persons == "/" {
				if err := os.Mkdir(filepath.Join(shared, name), 0o700); err != nil {
					t.Fatal(err)
				}
			} else if tc.persons != "" {
				putAt(t, filepath.Join(shared, name)+tc.persons, "a person's own\n")
			}
			before := treeOf(t, shared)
			skills := []runSkill{{name, []byte("deploy\n")}}
			res, err := sourced(t.Context(), boxes[0], paths[0],
				tc.cut+holdRunSkills(skills, paths[0].MuseSkills(), paths[0].MuseSkillHeld, paths[0]))
			cut := treeOf(t, shared)
			if err != nil || res.ExitCode != 9 || maps.Equal(cut, before) {
				t.Fatalf("the premise: the cut launch ended %d (%v, %q) and left %v", res.ExitCode, err, res.Stderr, cut)
			}
			look := func(when string, want map[string]string) {
				t.Helper()
				if err := execOK(t.Context(), boxes[1], dropDeadSkills(paths[1].MuseSkills()), "looking"); err != nil {
					t.Fatal(err)
				}
				if got := treeOf(t, shared); !maps.Equal(got, want) {
					t.Errorf("%s the directory holds %v, want %v", when, got, want)
				}
			}
			look("past a look at once", cut)
			then := time.Now().Add(-time.Hour)
			for p := range cut {
				if strings.Contains(p, ".crewlet-") {
					if err = os.Chtimes(shared+p, then, then); err != nil {
						t.Fatal(err)
					}
				}
			}
			look("past a look once that is an hour old", before)
		})
	}
}

// A SKILL CAUGHT HALF WRITTEN BY A RUN WITH THE SAME TEXT REFUSES NOBODY: a run
// writes its text past the hold's lock, so a launch beside it with the same text
// may read part of it. It reads again and joins once the text is whole. A file
// that stays another text than its runs' own is still refused, and not written.
//
// Mutations, each red: judge by the first reading; join whatever is read last.
func TestASkillCaughtHalfWrittenIsReadAgain(t *testing.T) {
	t.Parallel()
	const name, text, half = "crewlet:deploy", "deploy\n", "dep"
	for title, ends := range map[string]bool{"the write ends": true, "a run changed the file": false} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			shared, boxes, paths := skillBoxes(t)
			file, p := filepath.Join(shared, name, "SKILL.md"), paths[1]
			writeMuseSkill(t, boxes[0], paths[0], name, text)
			putAt(t, file, half)
			if err := boxes[1].WriteFile(t.Context(), p.RunSkillsStaged()+"/"+name, []byte(text)); err != nil {
				t.Fatal(err)
			}
			// The pause between two readings is where the other run's write ends.
			pause := `sleep() { :; }; `
			if ends {
				pause = `sleep() { cp ` + shellword.Quote(p.RunSkillsStaged()+"/"+name) + ` ` + shellword.Quote(file) + `; }; `
			}
			res, err := sourced(t.Context(), boxes[1], p,
				pause+holdRunSkills([]runSkill{{name, []byte(text)}}, p.MuseSkills(), p.MuseSkillHeld, p))
			if err != nil {
				t.Fatal(err)
			}
			if ends {
				if res.ExitCode != 0 || readAt(file) != text {
					t.Errorf("the launch ended %d, saying %q, with %q in the file, want it to join the whole text",
						res.ExitCode, res.Stderr, readAt(file))
				}
				return
			}
			if res.ExitCode == 0 || !strings.Contains(res.Stderr, "is in use by another run with another text") || readAt(file) != half {
				t.Errorf("the launch ended %d, saying %q, with %q in the file, want it refused and the file left",
					res.ExitCode, res.Stderr, readAt(file))
			}
		})
	}
}
