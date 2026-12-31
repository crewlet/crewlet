package executor

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// harnessSet is a seat's stored set of files, by path.
func harnessSet(files map[string]string) *sandbox.HarnessMemory {
	set := &sandbox.HarnessMemory{}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		set.Files = append(set.Files, sandbox.HarnessMemoryFile{Path: p, Content: files[p]})
	}
	return set
}

// filesUnder is each regular file under dir, by its path from home.
func filesUnder(t *testing.T, home, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(filepath.Join(home, dir), func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(home, p)
		out[rel] = readBoxFile(home, rel)
		return err
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

// runWrites leaves in home what a run did: each file by path, "" deleted.
func runWrites(t *testing.T, home string, run map[string]string) {
	t.Helper()
	for p, content := range run {
		if content != "" {
			put(t, home, p, content)
		} else if err := os.Remove(filepath.Join(home, p)); err != nil {
			t.Fatal(err)
		}
	}
}

// A KEPT BOX HOLDS THE SEAT'S OWN HERMES FILES AS A NEW ONE DOES, those that
// read as Hermes's too: a file in no skill, and a skill of a name Hermes ships.
// Whatever stands there, the run starts with the set's, a skill of it with
// nothing beside, and the take brings back the run's edit, its addition and its
// deletion, and names nothing.
//
// Mutations, each red: have the clear, or the take, ask the name alone; have
// the clear remove the set's own files only.
func TestAKeptBoxHoldsTheSeatsHermesFilesAsANewOneDoes(t *testing.T) {
	t.Parallel()
	const script, shipped = "skills/deploy/run.sh", "skills/beta/SKILL.md"
	mine := hermesSkill("beta") + "the seat's\n"
	for name, c := range map[string]struct {
		stored  map[string]string
		run     map[string]string // by path, "" to delete it
		changed []string
	}{
		"a file in no skill":          {stored: map[string]string{script: "echo 1\n"}},
		"a file in no skill, edited":  {stored: map[string]string{script: "echo 1\n"}, run: map[string]string{script: "echo 2\n"}, changed: []string{script}},
		"a file in no skill, deleted": {stored: map[string]string{script: "echo 1\n"}, run: map[string]string{script: ""}, changed: []string{script}},
		"a shipped name":              {stored: map[string]string{shipped: mine}},
		"a shipped name, edited":      {stored: map[string]string{shipped: mine}, run: map[string]string{shipped: mine + "more\n"}, changed: []string{shipped}},
		"a shipped name, deleted":     {stored: map[string]string{shipped: mine}, run: map[string]string{shipped: ""}, changed: []string{shipped}},
		"a shipped name, added to":    {stored: map[string]string{shipped: mine}, run: map[string]string{"skills/beta/notes.md": "x\n"}, changed: []string{"skills/beta/notes.md"}},
	} {
		for where, kept := range map[string]bool{"a new box": false, "a kept box": true} {
			t.Run(name+" in "+where, func(t *testing.T) {
				t.Parallel()
				r, box, home := hermesMemoryBox(t)
				src := sandbox.MemorySetup{Made: true}
				if kept {
					src = sandbox.MemorySetup{From: launchMemory(t, r, box, &sandbox.HarnessMemory{}, src)}
					for rel, content := range hermesOwnFiles("beta") {
						put(t, home, "skills/beta/"+rel, content)
					}
					put(t, home, script, "echo an earlier run's\n")
					put(t, home, "skills/.bundled_manifest", "beta:"+betaBundled+"\n")
				}
				launchMemory(t, r, box, harnessSet(c.stored), src)
				got := filesUnder(t, home, "skills/beta")
				if c.stored[shipped] == "" {
					got = map[string]string{script: readBoxFile(home, script)}
				}
				if !maps.Equal(got, c.stored) {
					t.Fatalf("the run starts with %v, want the set's %v", got, c.stored)
				}
				runWrites(t, home, c.run)
				take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
				if err != nil {
					t.Fatal(err)
				}
				changes := changesByPath(take)
				if !slices.Equal(keysOf(changes), c.changed) || !take.LeftOut.Empty() {
					t.Errorf("the take changes %v and names %+v, want %v and nothing", keysOf(changes), take.LeftOut.Files, c.changed)
				}
				for p, change := range changes {
					if deleted := c.run[p] == ""; change.Removed() != deleted {
						t.Errorf("%s came back removed %t, want %t", p, change.Removed(), deleted)
					}
				}
			})
		}
	}
}

// A FILE UNDER A SHIPPED NAME THAT THE SET DOES NOT HOLD STAYS HERMES'S in a
// kept box, edited or not: the clear leaves it as it is and no take carries it,
// beside one of the seat's in the same directory too.
//
// Mutation: clear every directory a file of the set lies in, and it goes red.
func TestAShippedSkillTheSetDoesNotHoldStaysHermess(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string]map[string]string{
		"none of the seat's":             nil,
		"one of the seat's":              {"skills/other/SKILL.md": hermesSkill("other")},
		"one of the seat's in its place": {"skills/beta/mine.md": "a note\n"},
	} {
		for how, edit := range map[string]string{"untouched": "", "edited": "an edit\n"} {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				r, box, home := hermesMemoryBox(t)
				last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
				own := map[string]string{}
				for rel, content := range hermesOwnFiles("beta") {
					own["skills/beta/"+rel] = content
				}
				own["skills/beta/SKILL.md"] += edit
				runWrites(t, home, own)
				put(t, home, "skills/.bundled_manifest", "beta:"+betaBundled+"\n")
				launchMemory(t, r, box, harnessSet(stored), sandbox.MemorySetup{From: last})
				maps.Copy(own, stored)
				if got := filesUnder(t, home, "skills/beta"); !maps.Equal(got, onlyUnder(own, "skills/beta")) {
					t.Errorf("the box holds %v, want Hermes's own as they stood", keysOf(got))
				}
				put(t, home, "skills/beta/SKILL.md", hermesSkill("beta")+"this run's\n")
				take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
				if err != nil || len(take.Changes) != 0 {
					t.Errorf("the take carries %v (%v), want none of Hermes's skill", keysOf(changesByPath(take)), err)
				}
				if why := leftByPath(take)["skills/beta/SKILL.md"]; why != executorkeep.LeftDelivered {
					t.Errorf("the run's edit of Hermes's skill is left out as %q, want %q", why, executorkeep.LeftDelivered)
				}
			})
		}
	}
}

func onlyUnder(files map[string]string, dir string) map[string]string {
	out := maps.Clone(files)
	maps.DeleteFunc(out, func(p, _ string) bool { return !within(p, dir) })
	return out
}

// WHAT THE LAST LAUNCH RESTORED IS CLEARED THOUGH THE SEAT HAS DELETED IT: a
// kept box's next launch, and its revert, leave none of it, whatever Hermes
// calls it, or the deletion would come back in that box alone.
//
// Mutation: have either ask the launch's set alone, and it goes red.
func TestAKeptBoxLeavesNothingOfASkillTheSeatDeleted(t *testing.T) {
	t.Parallel()
	for name, next := range map[string]func(*testing.T, *Runner, sandbox.Sandbox, string){
		"the next launch": func(t *testing.T, r *Runner, box sandbox.Sandbox, last string) {
			launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{From: last})
		},
		"the revert": func(t *testing.T, r *Runner, box sandbox.Sandbox, last string) {
			if _, err := r.RevertSetup(t.Context(), box, last); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			last := launchMemory(t, r, box, harnessSet(map[string]string{"skills/beta/SKILL.md": hermesSkill("beta"),
				"skills/deploy/run.sh": "echo 1\n"}), sandbox.MemorySetup{Made: true})
			put(t, home, "skills/.bundled_manifest", "beta:"+betaBundled+"\n")
			next(t, r, box, last)
			for _, dir := range []string{"skills/beta", "skills/deploy"} {
				if got := filesUnder(t, home, dir); len(got) != 0 {
					t.Errorf("%s still holds %v", dir, keysOf(got))
				}
			}
		})
	}
}

// THE CLEAR OF A SKILL STAYS IN THE BOX'S HOME: a link a run left at the
// skill's directory, or in it, goes, and nothing of what it leads to does; a
// file at a directory of the seat's goes, and a directory at a file.
//
// Mutation: keep what stands in the way of the set's files, and it goes red.
func TestClearingASeatsHermesSkillFollowsNoLink(t *testing.T) {
	t.Parallel()
	const page = "skills/beta/SKILL.md"
	stored := map[string]string{page: hermesSkill("beta") + "the seat's\n", "skills/deploy/run.sh": "echo 1\n"}
	for name, leave := range map[string]func(t *testing.T, home, outside string){
		"a link at its directory": func(t *testing.T, home, outside string) {
			if err := os.Symlink(outside, filepath.Join(home, "skills/beta")); err != nil {
				t.Fatal(err)
			}
		},
		"a link in it": func(t *testing.T, home, outside string) {
			put(t, home, page, hermesSkill("beta"))
			if err := os.Symlink(outside, filepath.Join(home, "skills/beta/refs")); err != nil {
				t.Fatal(err)
			}
		},
		"a file at a directory": func(t *testing.T, home, _ string) { put(t, home, "skills/deploy", "x\n") },
		"a directory at a file": func(t *testing.T, home, _ string) { put(t, home, "skills/deploy/run.sh/x", "x\n") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			outside := t.TempDir()
			put(t, outside, "SKILL.md", hermesSkill("a person's"))
			put(t, outside, "notes.md", "a person's\n")
			before := filesUnder(t, outside, ".")
			last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			put(t, home, "skills/.bundled_manifest", "beta:"+betaBundled+"\n")
			leave(t, home, outside)
			launchMemory(t, r, box, harnessSet(stored), sandbox.MemorySetup{From: last})
			if got := filesUnder(t, outside, "."); !maps.Equal(got, before) {
				t.Errorf("what the link led to holds %v, want it untouched", got)
			}
			if got := filesUnder(t, home, "skills/beta"); !maps.Equal(got, onlyUnder(stored, "skills/beta")) {
				t.Errorf("the skill holds %v, want the set's alone", keysOf(got))
			}
			if got := readBoxFile(home, "skills/deploy/run.sh"); got != stored["skills/deploy/run.sh"] {
				t.Errorf("the script reads %q, want the set's", got)
			}
		})
	}
}

// A SKILL THE RUN HAD HERMES FETCH OVER THE SEAT'S IS NOT THE SEAT'S, told by
// an entry of Hermes's lock file that the launch did not find there: none of it
// is taken, and a file of the seat's that the new copy lacks was not deleted. One it
// found, an earlier run's in a kept box, says nothing of the seat's restored
// since, nor does one Hermes's start wrote for a skill it found there. A run that writes the file itself decides over its own text alone: an
// entry it takes out has its edit taken, one it changes has it named, and what
// the set does not hold is no more the seat's for either. A file of the seat's the
// new copy has as the launch gave it is neither taken nor named.
//
// Mutations, each red: judge by any entry; by none; by the skill's name; or take
// what a fetched copy lacks for deleted; judge that file by the text as it is kept.
func TestASkillFetchedOverTheSeatsIsNotTheSeats(t *testing.T) {
	t.Parallel()
	const page, script, other, lock = "skills/beta/SKILL.md", "skills/beta/run.sh", "skills/fetched-dir/SKILL.md", "skills/.hub/lock.json"
	entry := func(at string) string {
		return `{"installed": {"beta": {"install_path": "beta", "content_hash": "` + fetchedHub + `", "installed_at": "` + at + `"},` +
			` "fetched": {"install_path": "fetched-dir", "content_hash": "` + otherHub + `", "installed_at": "1"}}}`
	}
	const alike = "skills/beta/alike.md"
	edit := hermesSkill("beta") + "new text\n"
	for name, c := range map[string]struct {
		earlier string // the lock file as the launch found it
		run     map[string]string
		taken   bool
	}{
		"fetched by the run":                      {run: map[string]string{lock: entry("1"), page: edit}},
		"fetched again by the run":                {earlier: entry("1"), run: map[string]string{lock: entry("2"), page: edit}},
		"found as it was by Hermes's start":       {run: map[string]string{lock: strings.ReplaceAll(entry("1"), `"installed_at"`, `"scan_verdict": "backfilled", "installed_at"`), page: edit}, taken: true},
		"fetched before the launch":               {earlier: entry("1"), run: map[string]string{page: edit}, taken: true},
		"the entry taken out by the run":          {earlier: entry("1"), run: map[string]string{lock: "{}", page: edit}, taken: true},
		"the lock file made unreadable by a run":  {earlier: entry("1"), run: map[string]string{lock: "x", page: edit}, taken: true},
		"a skill of its name in another place":    {run: map[string]string{lock: `{"installed": {"beta": {"install_path": "x/beta"}}}`, page: edit}, taken: true},
		"an entry that names a path out of there": {run: map[string]string{lock: `{"installed": {"beta": {"install_path": "../../beta"}}}`, page: edit}, taken: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			if c.earlier != "" {
				put(t, home, lock, c.earlier)
				put(t, home, page, hermesSkill("beta")+"as fetched\n")
				put(t, home, other, hermesSkill("fetched"))
			}
			stored := map[string]string{page: hermesSkill("beta"), script: "echo 1\n", alike: "read ${BOX_HOME}/a.md\n"}
			launchMemory(t, r, box, harnessSet(stored), sandbox.MemorySetup{From: last})
			if got := readBoxFile(home, page); got != stored[page] {
				t.Fatalf("the run starts with %q, want the set's", got)
			}
			if c.earlier != "" && readBoxFile(home, other) == "" {
				t.Error("the clear removed a fetched skill the set does not hold")
			}
			runWrites(t, home, c.run)
			runWrites(t, home, map[string]string{script: ""})
			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			for p, what := range map[string]string{page: "new text", script: "missing script"} {
				_, taken := changesByPath(take)[p]
				if named := leftByPath(take)[p] == executorkeep.LeftDelivered; taken != c.taken || named == c.taken {
					t.Errorf("the skill's %s is taken %t, named %t, want taken %t", what, taken, named, c.taken)
				}
			}
			if _, taken := changesByPath(take)[alike]; taken || leftByPath(take)[alike] != "" {
				t.Errorf("the skill's file as the launch gave it is taken %t, named %q", taken, leftByPath(take)[alike])
			}
		})
	}
}

// A SKILL OF HERMES'S OWN SHADOWS NONE OF THE SEAT'S: where a kept box holds
// one of the same name in another directory, still there or deleted by the run,
// the seat's edit is taken, as from a new box, which had it only once Hermes
// started.
//
// Mutation: judge the seat's skill by every file the launch found, and it goes
// red.
func TestASkillOfHermessOwnShadowsNoneOfTheSeats(t *testing.T) {
	t.Parallel()
	const page = "skills/mine/SKILL.md"
	for name, deleted := range map[string]bool{"still there": false, "deleted by the run": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, home := hermesMemoryBox(t)
			last := launchMemory(t, r, box, &sandbox.HarnessMemory{}, sandbox.MemorySetup{Made: true})
			put(t, home, "skills/apps/beta/SKILL.md", hermesSkill("beta"))
			put(t, home, "skills/.bundled_manifest", "beta:"+betaBundled+"\n")
			launchMemory(t, r, box, harnessSet(map[string]string{page: hermesSkill("beta")}), sandbox.MemorySetup{From: last})
			put(t, home, page, hermesSkill("beta")+"an edit\n")
			if deleted {
				if err := os.RemoveAll(filepath.Join(home, "skills/apps/beta")); err != nil {
					t.Fatal(err)
				}
			}
			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			if got := keysOf(changesByPath(take)); !slices.Equal(got, []string{page}) || leftByPath(take)[page] != "" {
				t.Errorf("the take changes %v and names %+v, want the seat's edit taken", got, take.LeftOut.Files)
			}
		})
	}
}
