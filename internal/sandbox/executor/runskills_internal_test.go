package executor

import (
	"crypto/sha256"
	"fmt"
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

// stagedHold is the shell holding name in box for text and writing it, its text
// staged, as a launch does.
func stagedHold(t *testing.T, box sandbox.Sandbox, p Paths, name, text string) string {
	t.Helper()
	if err := box.WriteFile(t.Context(), p.RunSkillsStaged()+"/"+name, []byte(text)); err != nil {
		t.Fatal(err)
	}
	return holdRunSkills([]runSkill{{name: name, file: []byte(text)}}, p.MuseSkills(), p.MuseSkillHeld, p)
}

// holdSkill runs [stagedHold], and answers why it was refused, "" where it held.
func holdSkill(t *testing.T, box sandbox.Sandbox, p Paths, name, text string) string {
	t.Helper()
	res, err := box.Exec(t.Context(), stagedHold(t, box, p, name, text), sandbox.ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		return res.Stderr
	}
	return ""
}

// A SKILL IS JUDGED BY EVERY RUN THAT USES IT, whatever stands in the file yet.
// Beside a run that holds the name and was killed before it wrote, a launch with
// another text is refused and one with the same text writes it. Once the file
// stands, one with the same text leaves it as it is; and where the using run has
// changed the file since, one with the text it was written from is refused, the
// file being another run's to keep.
//
// Mutations, each red: judge by the file alone; judge by the entries alone;
// write whatever stands.
func TestASkillIsJudgedByEveryRunThatUsesIt(t *testing.T) {
	t.Parallel()
	const name, text, other = "crewlet:deploy", "deploy\n", "release\n"
	shared, boxes, paths := skillBoxes(t)
	file := filepath.Join(shared, name, "SKILL.md")
	if refused := holdSkill(t, boxes[0], paths[0], name, text); refused != "" || readAt(file) != text {
		t.Fatalf("the first hold was refused %q, the file reading %q", refused, readAt(file))
	}
	give := func() {
		t.Helper()
		if err := execOK(t.Context(), boxes[1], releaseRunSkills(paths[1].MuseSkills(), paths[1].MuseSkillHeld, paths[1]),
			"giving up"); err != nil {
			t.Fatal(err)
		}
	}
	unwritten := func() {
		t.Helper()
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	unwritten()
	if refused := holdSkill(t, boxes[1], paths[1], name, other); !strings.Contains(refused, "is in use by another run") {
		t.Errorf("another text beside a run that has not written yet was not refused: %q", refused)
	}
	give()
	if refused := holdSkill(t, boxes[1], paths[1], name, text); refused != "" || readAt(file) != text {
		t.Errorf("the same text beside a run that has not written yet: refused %q, the file reading %q, want it written",
			refused, readAt(file))
	}
	give()
	aged(t, file, time.Hour)
	before, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	refused := holdSkill(t, boxes[1], paths[1], name, text)
	after, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if refused != "" || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the same text, written, was refused %q or written again, want it joined", refused)
	}
	give()
	if err = os.WriteFile(file, []byte("the run's own edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if refused = holdSkill(t, boxes[1], paths[1], name, text); !strings.Contains(refused, "is in use by another run") ||
		readAt(file) != "the run's own edit\n" {
		t.Errorf("a file its run changed was not kept from another launch: %q, reading %q", refused, readAt(file))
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
	if refused := holdSkill(t, boxes[0], paths[0], name, "deploy\n"); refused != "" {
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
	if refused := holdSkill(t, boxes[0], paths[0], name, "release\n"); refused != "" ||
		readAt(filepath.Join(shared, name, "SKILL.md")) != "release\n" {
		t.Errorf("the box's next launch was refused %q, want its skill written", refused)
	}
	entries, err := filepath.Glob(filepath.Join(shared, name, "SKILL.md"+heldShared+".d", "*"))
	if err != nil || len(entries) != 1 {
		t.Errorf("the skill has the holders %q (%v), want the box once", entries, err)
	}
}

// A REFUSED LAUNCH LEAVES NOTHING OF ITS SKILLS, judged at the function itself
// so no later put-back hides it: refused at its last skill, it has none written,
// holds none and leaves no directory it made. However long the paths it names, it
// says to its end what to do.
//
// Mutation: drop the release from a refused write, or cut what is said at a
// readable line's bound.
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

// A LOOK FOR DEAD RUNS' SKILLS TAKES WHAT NO LIVE RUN HOLDS AND WAITS ON NO LIVE ONE:
// a skill whose one holder's lease lapsed goes, what stood there back; one a
// live run holds stays beside a dead run's of it, and so does a `crewlet:` skill
// nobody holds. A hold whose lock another has is left at once; one whose lock's
// holder was killed is taken once the look has seen that lock stand for the last
// of the break itself ([heldLockSeen]).
//
// Mutations, each red: look over none; count a live holder as dead; take a
// skill no hold stands beside; wait for a lock; break none; break any; wait a
// dead one's whole break out.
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
			polls := 0
			if tc.lock == "left" {
				polls = heldLockBreak - heldLockSeen
			}
			res, err := boxes[1].Exec(t.Context(), fmt.Sprintf(`zzp=0; sleep() { [ "$zzp" -lt %d ] || { echo waited; exit 9; }; `+
				`zzp=$((zzp+1)); }; `, polls)+dropDeadSkills(paths[1].MuseSkills()), sandbox.ExecOptions{})
			if err != nil || res.ExitCode != 0 || res.Stdout+res.Stderr != "" {
				t.Errorf("the look ended %d (%v), saying %q, want 0, nothing said and at most %d polls", res.ExitCode, err,
					res.Stdout+res.Stderr, polls)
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
// A changed text is set aside, whoever gives the skill up. Its name rests on a directory without a
// SKILL.md being no skill to the four harnesses that read them (internal/harnesscheck holds each to it).
//
// Mutations, each red: judge by the time alone; say no skill's edit; say a
// removed skill is given back; count every text as the launch's where no
// program tells one; set nothing aside, or what the launch wrote.
func TestASkillsPutBackSaysOnlyAnEditSomebodyMade(t *testing.T) {
	t.Parallel()
	const name, text = "crewlet:deploy", "deploy\n"
	for title, tc := range map[string]struct {
		own, now string // what the person had before, and what the skill reads as it is taken back
		sumless  bool
		aside    bool   // the text is set aside, said
		became   string // what is said of an edit lost, "" for none
	}{
		"as its launch wrote it":                    {now: text},
		"as its launch wrote it, over a person's":   {own: "own\n", now: text},
		"edited since":                              {now: "since\n", aside: true},
		"edited since, over a person's":             {own: "own\n", now: "since\n", aside: true},
		"edited since, no program to say":           {own: "own\n", now: "since\n", sumless: true, became: "given back as it was before that run"},
		"as its launch wrote it, no program to say": {now: text, sumless: true, became: "removed, as there was none before that run"},
	} {
		for _, by := range []string{"its run's end", "its box's clear", "another box's look"} {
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
				if by != "another box's look" {
					i, script = 0, releaseRunSkills(paths[0].MuseSkills(), paths[0].MuseSkillHeld, paths[0])
				}
				if by == "its box's clear" {
					script = "che=1; " + script
				}
				if tc.sumless {
					if script = strings.ReplaceAll(script, copySums, "crs=; "); strings.Contains(script, "sha256sum") {
						t.Fatal("the script looks for the program some other way, so this case shows nothing")
					}
				}
				want, aside := "", fmt.Sprintf("SKILL.md.changed-%x", sha256.Sum256([]byte(tc.now)))[:len("SKILL.md.changed-")+8]
				if tc.aside {
					want = "crewlet: " + paths[i].MuseSkills() + "/" + name + "/SKILL.md was changed during the run, so that text is set aside beside it as " + aside + "\n"
				}
				if tc.became != "" && by != "its run's end" {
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
				beside, err := filepath.Glob(filepath.Join(filepath.Dir(file), "*"))
				if err != nil {
					t.Fatal(err)
				}
				var asides, wants []string
				for _, at := range beside {
					if at != file {
						asides = append(asides, filepath.Base(at)+": "+readAt(at))
					}
				}
				if tc.aside {
					wants = []string{aside + ": " + tc.now}
				}
				if !slices.Equal(asides, wants) {
					t.Errorf("beside the skill are %q past it, want %q", asides, wants)
				}
			})
		}
	}
}

// A HOLD DROPS A RUN WHOSE LEASE LAPSED SINCE THE LAUNCH'S LOOK, its box and records
// still kept: the launch is refused neither for its text nor for an edit made since,
// holds the person's own and gives it back.
//
// Mutations, each red: take a kept box's records for a live run's at the hold;
// judge the launch by the dead run's entry too.
func TestASkillsHoldDropsARunThatLapsedSinceTheLook(t *testing.T) {
	t.Parallel()
	const name, own, text = "crewlet:deploy", "a person's own\n", "release\n"
	for title, tc := range map[string]struct{ dead, now string }{
		"another text":           {dead: "deploy\n", now: "deploy\n"},
		"its text, edited since": {dead: text, now: "since\n"},
		"its text, as it was":    {dead: text, now: text},
	} {
		t.Run(title, func(t *testing.T) {
			t.Parallel()
			shared, boxes, paths := skillBoxes(t)
			file := filepath.Join(shared, name, "SKILL.md")
			putAt(t, file, own)
			writeMuseSkill(t, boxes[0], paths[0], name, tc.dead)
			putAt(t, file, tc.now)
			lapse(t, file+heldShared+".d/*")
			if refused := holdSkill(t, boxes[1], paths[1], name, text); refused != "" || readAt(file) != text {
				t.Errorf("the launch was refused %q, the skill reading %q, want its own text written", refused, readAt(file))
			}
			if err := execOK(t.Context(), boxes[1], releaseRunSkills(paths[1].MuseSkills(), paths[1].MuseSkillHeld, paths[1]), "ending"); err != nil {
				t.Fatal(err)
			}
			if got := readAt(file); got != own {
				t.Errorf("past the run the skill reads %q, want the person's own", got)
			}
		})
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
	const name = "crewlet:deploy"
	own := strings.Repeat("a person's own\n", 300)
	for _, by := range []string{"a look", "a launch"} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			shared, boxes, paths := skillBoxes(t)
			file := filepath.Join(shared, name, "SKILL.md")
			putAt(t, file, own)
			writeMuseSkill(t, boxes[0], paths[0], name, "deploy\n")
			lapse(t, file+heldShared+".d/*")
			p := paths[1]
			script := dropDeadSkills(p.MuseSkills())
			if by == "a launch" {
				script = stagedHold(t, boxes[1], p, name, "release\n")
			}
			res, err := boxes[1].Exec(t.Context(), noRoom+script, sandbox.ExecOptions{})
			if err != nil || !strings.Contains(res.Stderr, "was not put back") || !beginningOf(readAt(file), own) {
				t.Fatalf("the premise: the file reads %.40q past a failed put-back (%v), which said %q", readAt(file), err, res.Stderr)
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
				t.Errorf("once the next run ended the skill reads %.40q, want the person's own", got)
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
// leave a launch's mark, its directory not yet moved or its lock; take any at once.
func TestALaunchKilledTakingAHoldLeavesNothingForGood(t *testing.T) {
	t.Parallel()
	const name = "crewlet:deploy"
	// A kill, so the lock's own trap doesn't run: at the first command past the take.
	const cutLock = `rm() { command rm "$@"; case $2 in *crewlet-shared.lock.*) trap - EXIT; exit 9;; esac; }; `
	const cutMark = `rm() { case $#$2 in 2*crewlet-shared.in.*) exit 9;; esac; command rm "$@"; }; `
	for title, tc := range map[string]struct {
		cut     string // a shell function ending the launch where a kill would
		persons string // what the person has in the skill's directory, "/" for the directory alone
	}{
		"as it made a directory":            {cut: `mkdir() { command mkdir "$@"; [ "$1" = -p ] || exit 9; }; `},
		"as it moved it into place":         {cut: `mv() { command mv "$@"; exit 9; }; `},
		"as it took the lock":               {cut: cutLock, persons: "/SKILL.md"},
		"as it took the lock, alone there":  {cut: cutLock},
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
			res, err := boxes[0].Exec(t.Context(), tc.cut+stagedHold(t, boxes[0], paths[0], name, "deploy\n"), sandbox.ExecOptions{})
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

// A RUN'S SKILL IS WRITTEN ONLY WHILE ITS HOLD STANDS, UNDER EVERY SHELL A BOX MAY
// RUN: a launch that stands still as it writes, past its lease and its lock's,
// while another box's look gives back what stood there, writes nothing once it goes
// on. What the person had, or that there was none, stands, with nothing of the
// launch's beside it for good; and a text on its way in is never seen in the file.
//
// Mutations, each red: write it past the hold; move it into place unasked whose
// lock it is; copy it straight into the file.
func TestARunsSkillIsWrittenOnlyWhileItsHoldStands(t *testing.T) {
	t.Parallel()
	const name, text = "crewlet:deploy", "deploy\n"
	q := shellword.Quote
	underEveryShell(t, func(t *testing.T, argv []string) {
		for had, own := range map[string]string{"one there": "a person's own\n", "none there": ""} {
			for when, stall := range map[string]string{"before it is copied in": `stood; command cp "$@"; `,
				"once it is": `command cp "$@"; stood; `} {
				t.Run(had+"/"+when, func(t *testing.T) {
					t.Parallel()
					shared, boxes, paths := skillBoxes(t)
					file, seen := filepath.Join(shared, name, "SKILL.md"), filepath.Join(t.TempDir(), "seen")
					if own != "" {
						putAt(t, file, own)
					}
					before := treeOf(t, shared)
					look := filepath.Join(t.TempDir(), "look")
					putAt(t, look, dropDeadSkills(paths[1].MuseSkills()))
					// WHERE THE TEXT IS COPIED IN, the launch stands still: its entry and its
					// lock lapse, and the other box looks.
					still := `stood() { cat ` + q(file) + ` > ` + q(seen) + ` 2> /dev/null; ` +
						`touch -t 200001010000 ` + q(file+heldShared) + `.d/* ` + q(file+heldShared+".lock") + `; sh ` + q(look) + `; }; ` +
						`cp() { case $1 in ` + q(paths[0].RunSkillsStaged()) + `/*) ` + stall + `;; *) command cp "$@";; esac; }; `
					code, _, said := saidUnder(t, argv, "", still+stagedHold(t, boxes[0], paths[0], name, text))
					if code == 0 || !strings.Contains(said, "SKILL.md was not written") {
						t.Errorf("the launch ended %d saying %q, want it refused, naming the skill", code, said)
					}
					if got := readAt(seen); got != own {
						t.Errorf("as the text came in the file read %q, want %q", got, own)
					}
					for what, script := range map[string]string{
						"its launch gave it up": releaseRunSkills(paths[0].MuseSkills(), paths[0].MuseSkillHeld, paths[0]),
						"the next look":         dropDeadSkills(paths[1].MuseSkills())} {
						if code, _, said = saidUnder(t, argv, "", script); code != 0 {
							t.Errorf("%s: exit %d: %s", what, code, said)
						}
					}
					if got := treeOf(t, shared); !maps.Equal(got, before) {
						t.Errorf("past it the directory holds %v, want what it held: %v", got, before)
					}
				})
			}
		}
	})
}

// A PUT-BACK THAT HAD TO WAIT TELLS NO EDIT NOBODY MADE, UNDER EVERY SHELL A BOX
// MAY RUN: a dead run's skill was closed to writes, so a look says to make it
// writable and leaves it. Once the person did, the next look gives their own back
// and says nothing; where they edited it too, it says so. With no program for a SHA-256
// the time decides, by the one of two dead runs last seen alive, so what a harness saved there
// while that one lived is no edit; with one, a text no launch wrote is set aside, whoever wrote it.
//
// Mutations, each red: mark the hold a dead run's by an entry of the look's own; by
// the dead run's, touched; by whichever dead run's comes first; set nothing aside.
func TestAPutBackThatWaitedTellsNoEditNobodyMade(t *testing.T) {
	t.Parallel()
	const name, own = "crewlet:deploy", "a person's own\n"
	underEveryShell(t, func(t *testing.T, argv []string) {
		for title, tc := range map[string]struct {
			edit    string // what the person wrote as they made it writable
			two     bool   // a second dead run, alive as a harness saved over the skill
			sumless bool
			told    string // what the next look says of the text it found, "" for nothing
		}{
			"made writable":                                        {},
			"made writable, no program to say":                     {sumless: true, told: "changed after the run"}, // the launch wrote it past its entry
			"made writable and edited":                             {edit: "an edit\n", told: "set aside beside it as SKILL.md.changed-"},
			"made writable and edited, no program to say":          {edit: "an edit\n", sumless: true, told: "changed after the run"},
			"saved beside one of two dead runs":                    {two: true, told: "set aside beside it as SKILL.md.changed-"},
			"saved beside one of two dead runs, no program to say": {two: true, sumless: true},
		} {
			t.Run(title, func(t *testing.T) {
				t.Parallel()
				shared, boxes, paths := skillBoxes(t)
				file := filepath.Join(shared, name, "SKILL.md")
				putAt(t, file, own)
				writeMuseSkill(t, boxes[0], paths[0], name, "deploy\n")
				if tc.two {
					writeMuseSkill(t, boxes[1], paths[1], name, "deploy\n")
					putAt(t, file, "a harness's own\n")
					aged(t, file, 2*time.Hour)
				}
				lapse(t, file+heldShared+".d/*")
				if entries, _ := filepath.Glob(file + heldShared + ".d/*"); tc.two {
					aged(t, entries[0], 3*time.Hour)
				}
				look := dropDeadSkills(paths[1].MuseSkills())
				if tc.sumless {
					if look = strings.ReplaceAll(look, copySums, "crs=; "); strings.Contains(look, "sha256sum") {
						t.Fatal("the script looks for the program some other way, so this case shows nothing")
					}
				}
				if err := os.Chmod(file, 0o400); err != nil {
					t.Fatal(err)
				}
				if code, _, said := saidUnder(t, argv, "", look); code != 0 || !strings.Contains(said, "is read-only") {
					t.Fatalf("the premise: the look at a skill closed to writes ended %d saying %q", code, said)
				}
				if err := os.Chmod(file, 0o600); err != nil {
					t.Fatal(err)
				}
				if tc.edit != "" {
					putAt(t, file, tc.edit)
				}
				code, _, said := saidUnder(t, argv, "", look)
				if code != 0 || !strings.Contains(said, tc.told) || tc.told == "" && said != "" || strings.Count(said, "\n") > 1 {
					t.Errorf("the next look ended %d saying %q, want %q told of it alone", code, said, tc.told)
				}
				if left, _ := filepath.Glob(file + heldShared + "*"); readAt(file) != own || len(left) != 0 {
					t.Errorf("past it the skill reads %q beside %q, want the person's own alone", readAt(file), left)
				}
			})
		}
	})
}

// A LAUNCH WRITES ITS SKILL IN A DEAD LINK'S PLACE, AND NEVER OVER A HOLD OF ITS OWN
// BOX'S THAT STILL STANDS: a SKILL.md that is a link leading nowhere is set aside, the
// run's text a file of its own there, and comes back as it was; and where an earlier
// run's could not be given back, the launch is refused, saying where it is held.
//
// Mutations, each red: set the link aside and write nothing; write through it; start
// beside the hold that stands.
func TestALaunchWritesItsSkillInADeadLinksPlace(t *testing.T) {
	t.Parallel()
	const name = "crewlet:deploy"
	underEveryShell(t, func(t *testing.T, argv []string) {
		shared, boxes, paths := skillBoxes(t)
		box, p, file := boxes[0], paths[0], filepath.Join(shared, name, "SKILL.md")
		if err := os.Mkdir(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		nowhere := filepath.Join(t.TempDir(), "gone")
		linkTo(t, nowhere, file)
		if code, _, said := saidUnder(t, argv, "", stagedHold(t, box, p, name, "deploy\n")); code != 0 || said != "" {
			t.Fatalf("the launch ended %d saying %q", code, said)
		}
		if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || readAt(file) != "deploy\n" || readAt(nowhere) != "" {
			t.Errorf("the skill reads %q (%v) and where its link led %q, want the run's own text in a file there", readAt(file), err, readAt(nowhere))
		}
		code, _, said := saidUnder(t, argv, "", stagedHold(t, box, p, name, "release\n"))
		if code == 0 || !strings.Contains(said, "is still at "+p.MuseSkillHeld(name)) || readAt(file) != "deploy\n" {
			t.Errorf("beside its box's own hold a launch ended %d saying %q, the skill reading %q, want it refused", code, said, readAt(file))
		}
		if code, _, said = saidUnder(t, argv, "", releaseRunSkills(p.MuseSkills(), p.MuseSkillHeld, p)); code != 0 {
			t.Errorf("giving the skill up: exit %d: %s", code, said)
		}
		if at, err := os.Readlink(file); err != nil || at != nowhere {
			t.Errorf("past the run the link leads to %q (%v), want %q", at, err, nowhere)
		}
	})
}
