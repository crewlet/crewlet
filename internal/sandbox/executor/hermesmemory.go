package executor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// HERMES'S SKILLS DIRECTORY HAS THREE OWNERS BESIDE THE SEAT: the skills
// Hermes seeds from its own release (named in skills/.bundled_manifest, synced
// at its start: measured on 0.23.3), the ones `hermes skills install` fetched
// (skills/.hub/lock.json), and the ones the launch delivered. NONE OF THEM OWNS
// WHAT THE SEAT'S STORED SET HOLDS, but a skill the run fetched over it. A skill is a
// directory holding a SKILL.md, named as Hermes names it ([executorkeep.HermesSkillName]);
// Hermes's own test of a skill its agent wrote is the same, neither bundled
// nor hub-installed (tools/skill_usage.py:260-271 at v0.23.3, read).

// hermesSkillsDir is Hermes's skills directory under its home.
const hermesSkillsDir = "skills"

// HERMES'S CURATOR KEEPS ITS STATE BESIDE THE SEAT'S SKILLS, hidden, and it is
// the seat's (tools/skill_usage.py and agent/curator.py at v0.23.3, read): its
// schedule (.curator_state), the built-ins it pruned (.curator_suppressed), the
// skills it archived (.archive/), and .usage.json, each skill's use and whether
// the curator manages it. Without .usage.json the seat's skills drop out of
// curation, their opt-in gone; without its schedule a box seeds a new one and
// defers the pass a whole interval, so it never runs.
var hermesCuratorFiles = []string{hermesSkillsDir + "/.curator_state", hermesSkillsDir + "/.curator_suppressed",
	hermesSkillsDir + "/.archive", hermesSkillsDir + "/.usage.json"}

// hermesCuratorCarried is [hermesCuratorFiles] as the row's Carried names
// them, under the box's home.
func hermesCuratorCarried() []string {
	out := make([]string, 0, len(hermesCuratorFiles))
	for _, f := range hermesCuratorFiles {
		out = append(out, ".hermes/"+f)
	}
	return out
}

// hermesOthers implements [memoryOthers] for Hermes's skills: a file in a
// directory of a seeded or hub-installed name, or in no skill's directory (a
// seeded category's DESCRIPTION.md), is the harness's; never a link in none
// that no such name has, as Hermes copies what it seeds: a run made it, over
// the seat's skill maybe, and kept, it would stand in the seat's way at every
// launch. A skill under a delivered skill's name is the take's to refuse
// ([memoryStore.shadowing]).
// The curator's files are the seat's, an archived built-in too
// ([hermesCuratorFiles]). What lies beside a skill a run holds is not
// Hermes's, though that skill's own file is in no listing ([memoryRead.held]).
func hermesOthers(ctx context.Context, box sandbox.Sandbox, paths Paths, read memoryRead, seat memorySeat) (
	harnessOwn, error) {
	theirs := map[string]hermesWrote{} // by name
	root := paths.HermesHome()
	manifest, err := readIfAny(ctx, box, paths, path.Join(root, hermesSkillsDir, ".bundled_manifest"))
	if err != nil {
		return harnessOwn{}, fmt.Errorf("executor: reading Hermes's manifest of its bundled skills: %w", err)
	}
	for _, line := range strings.Split(strings.TrimPrefix(string(manifest), "\uFEFF"), "\n") {
		name, hash, _ := strings.Cut(executorkeep.HermesStrip(line), ":")
		if name = executorkeep.HermesStrip(name); name != "" {
			theirs[name] = hermesWrote{bundled: executorkeep.HermesStrip(hash)}
		}
	}
	listed := read.listed()
	contents := read.files
	names := map[string]string{} // a skill's directory: its name
	for p := range listed {
		if path.Base(p) == "SKILL.md" && strings.HasPrefix(p, hermesSkillsDir+"/") {
			dir := path.Dir(p)
			names[dir] = executorkeep.HermesSkillName(contents[p], path.Base(dir))
		}
	}
	for p := range seat.files { // a skill of the seat's whose SKILL.md is gone is the seat's still
		if dir := path.Dir(p); executorkeep.IsSkillFile(p) && names[dir] == "" && strings.HasPrefix(p, hermesSkillsDir+"/") {
			names[dir] = path.Base(dir)
		}
	}
	hub, err := hermesHub(ctx, box, paths)
	if err != nil {
		return harnessOwn{}, err
	}
	fetched := map[string]bool{} // the directories the run had Hermes fetch a skill to
	for name, e := range hub {
		under := []string{name}
		if e.dir != "" && names[e.dir] != "" {
			under = append(under, names[e.dir])
		}
		for _, n := range under {
			theirs[n] = hermesWrote{bundled: theirs[n].bundled, hub: e.hash}
		}
		if e.dir != "" && !e.found && !seat.launching && seat.fetched[name] != e.kept {
			fetched[e.dir] = true
		}
	}
	// seats reports whether p, in the skill at dir where in is set, is the seat's:
	// a file of its set, or any beside a SKILL.md of it, whatever its name, which
	// Hermes may ship later and leaves alone then (tools/skills_sync.py at v1.1.0,
	// read). NOT WHERE THE RUN HAD HERMES FETCH A SKILL THERE, whose entry in the
	// lock file, stamped with its time, is not the launch's. A run may write that
	// file as it may the skill: it decides over its own text alone.
	seats := func(p, dir string, in bool) bool {
		return !inHeld(fetched, p) && (seat.files[p] || in && seat.files[dir+"/"+executorkeep.SkillFile])
	}
	seeded := map[string]bool{}
	for p := range listed {
		if !strings.HasPrefix(p, hermesSkillsDir+"/") ||
			slices.ContainsFunc(hermesCuratorFiles, func(f string) bool { return within(p, f) }) || inHeld(read.held, p) {
			continue
		}
		dir, ok := hermesSkillOf(p, names)
		if seats(p, dir, ok) {
			continue
		}
		_, its := theirs[names[dir]]
		_, itsLink := theirs[path.Base(p)]
		if its || !ok && (itsLink || !slices.Contains(read.links, p)) {
			seeded[p] = true
		}
	}
	return harnessOwn{files: seeded, fetched: fetched,
		named: func(dir string) bool {
			_, its := theirs[cmp.Or(names[dir], path.Base(dir))]
			return its
		},
		edited: func(ctx context.Context, launched func(string) (bool, bool)) ([]string, error) {
			return hermesEdited(ctx, box, path.Join(root, hermesSkillsDir), seeded, names, theirs, launched)
		}}, nil
}

// hermesFetch is Hermes's record of a skill `hermes skills install` fetched:
// the directory it wrote it to, under its home, the hash it keeps of the skill
// and a digest of the whole entry, its time of install among it. found is one
// it fetched nothing for: its start records as its own a skill it finds byte for
// byte one of its optional ones, the seat's maybe (tools/skills_sync_optional.py
// at v1.1.0, read).
type hermesFetch struct {
	dir, hash, kept string
	found           bool
}

// hermesHub is Hermes's record of the skills it fetched, by name; none where
// its lock file does not read.
func hermesHub(ctx context.Context, box sandbox.Sandbox, paths Paths) (map[string]hermesFetch, error) {
	lock, err := readIfAny(ctx, box, paths, path.Join(paths.HermesHome(), hermesSkillsDir, ".hub", "lock.json"))
	if err != nil {
		return nil, fmt.Errorf("executor: reading Hermes's record of its hub-installed skills: %w", err)
	}
	var hub struct {
		Installed map[string]json.RawMessage `json:"installed"`
	}
	_ = json.Unmarshal(lock, &hub)
	out := make(map[string]hermesFetch, len(hub.Installed))
	for name, raw := range hub.Installed {
		var e struct {
			InstallPath string `json:"install_path"`
			ContentHash string `json:"content_hash"`
			Verdict     string `json:"scan_verdict"`
		}
		var spaced bytes.Buffer
		if json.Unmarshal(raw, &e) != nil || json.Compact(&spaced, raw) != nil {
			continue
		}
		f := hermesFetch{hash: e.ContentHash, kept: executorkeep.FileDigest(spaced.String()),
			found: e.Verdict == "backfilled"}
		if e.InstallPath != "" {
			f.dir = path.Join(hermesSkillsDir, e.InstallPath)
		}
		out[name] = f
	}
	return out, nil
}

// hermesFetched implements [memoryStore.Fetched].
func hermesFetched(ctx context.Context, box sandbox.Sandbox, paths Paths) (map[string]string, error) {
	hub, err := hermesHub(ctx, box, paths)
	out := make(map[string]string, len(hub))
	for name, e := range hub {
		out[name] = e.kept
	}
	return out, err
}

// hermesWrote is the hash Hermes keeps of a skill as it wrote it, bundled in
// its manifest and hub in its lock file, empty where it keeps none.
type hermesWrote struct{ bundled, hub string }

// hermesEdited implements [memoryEdited] for Hermes's own skills, which its
// agent edits in place as it does the seat's (tools/skill_manager_tool.py at
// v0.23.3, read). A skill holding a file the launch did not leave is one
// Hermes synced or installed since, or one the run added to: it is told by the
// hash Hermes keeps of it, and only by a rule of hashing shown to hold, one
// that answers what Hermes kept of another skill in the box: under a later
// release's rule every skill would read as changed, and hold the seat's
// removals for good. Where none answers, the log names the release. In no
// skill, Hermes writes a category's DESCRIPTION.md alone.
func hermesEdited(ctx context.Context, box sandbox.Sandbox, skills string, seeded map[string]bool,
	names map[string]string, theirs map[string]hermesWrote, launched func(string) (bool, bool)) ([]string, error) {
	var out []string
	skillDirs, added, said := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for p := range seeded {
		dir, in := hermesSkillOf(p, names)
		if in {
			skillDirs[dir] = true
		}
		left, changed := launched(p)
		switch {
		case !in && !left && path.Base(p) != "DESCRIPTION.md":
			out = append(out, p)
		case in && changed:
			said[dir] = true // the take names the file
		case in && !left:
			added[dir] = true
		}
	}
	for _, kind := range []struct {
		sum  hermesSum
		kept func(hermesWrote) string
	}{{hermesBundledSum, func(w hermesWrote) string { return w.bundled }},
		{hermesHubSum, func(w hermesWrote) string { return w.hub }}} {
		var dirs []string
		untold := false // a skill no file of which says whether the run changed it
		for dir := range skillDirs {
			if kind.kept(theirs[names[dir]]) != "" {
				dirs, untold = append(dirs, dir), untold || added[dir] && !said[dir]
			}
		}
		if !untold {
			continue
		}
		slices.Sort(dirs)
		sums, err := hermesSums(ctx, box, skills, kind.sum, dirs)
		if err != nil {
			return nil, err
		}
		var differ []string
		holds := false
		for i, dir := range dirs {
			switch {
			case sums[i] == "": // not hashed
			case kind.sum.answers(sums[i], kind.kept(theirs[names[dir]])):
				holds, said[dir] = true, true
			case added[dir] && !said[dir]:
				differ = append(differ, dir)
			}
		}
		if !holds {
			release, silent, err := releaseIn(ctx, box, Hermes{}, Hermes{})
			if err != nil {
				silent = err.Error()
			}
			log.WarnContext(ctx, "hermes_skill_hash_unmatched", "release", release, "release_unread", silent,
				"hash", kind.sum.tool, "skills", len(dirs), "detail", "no skill of Hermes's own hashes to what Hermes "+
					"kept of it, so text this run moved into one is not told")
			continue
		}
		out = append(out, differ...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// hermesSum is one of Hermes's two hashes of a skill's directory: over each
// file, its path in the directory, then end, then its bytes. A bundled one's is
// MD5, the files in order of their paths' names (tools/skills_sync.py, dir_hash);
// a hub's the first 16 digits of SHA-256, in order of the paths
// (tools/skills_guard.py, _content_digest; both at v0.23.3, read).
type hermesSum struct{ tool, end, order string }

var (
	hermesBundledSum = hermesSum{tool: "md5", order: `tr / '\001' | sort | tr '\001' /`}
	hermesHubSum     = hermesSum{tool: "sha256", end: `\000`, order: "sort"}
)

// answers reports whether kept is Hermes's hash of the directory sum is of.
func (h hermesSum) answers(sum, kept string) bool {
	if short, ok := strings.CutPrefix(kept, "sha256:"); ok && h == hermesHubSum {
		return len(short) >= 16 && strings.HasPrefix(sum, short)
	}
	return sum == kept
}

// hermesSumsAtOnce is how many directories one command hashes, each path at its
// longest well within [memoryCommandBytes].
const hermesSumsAtOnce = 128

// hermesSumsCommand prints h of each of dirs, a line each, empty for one the
// box cannot hash. Python's caches stay out, as Hermes leaves them out: a
// script of the skill that ran wrote them.
func hermesSumsCommand(h hermesSum, dirs []string) string {
	cmd := `export LC_ALL=C; for d in`
	for _, d := range dirs {
		cmd += " " + shellword.Quote(d)
	}
	return cmd + `; do ( cd -- "$d" 2> /dev/null || exit 0; ` +
		`find . -type d \( -name __pycache__ -o -name .pytest_cache -o -name .mypy_cache -o -name .ruff_cache \) -prune ` +
		`-o \( -type f -o -type l \) -print 2> /dev/null | sed 's|^\./||' | ` + h.order + ` | ` +
		`while IFS= read -r f; do [ -f "$f" ] || continue; ` +
		`case $f in *.py[co]) if [ -f "${f%.*}.py" ]; then continue; fi ;; esac; ` +
		`printf '%s` + h.end + `' "$f"; cat -- "$f" 2> /dev/null; done | ` +
		`if command -v ` + h.tool + `sum > /dev/null 2>&1; then ` + h.tool + `sum; ` +
		`elif command -v openssl > /dev/null 2>&1; then openssl ` + h.tool + ` -r; else cat > /dev/null; fi ) | ` +
		`{ s=; read -r s _; echo "$s"; }; done`
}

// hermesSums is h of each of dirs, under root, empty for one not hashed.
func hermesSums(ctx context.Context, box sandbox.Sandbox, root string, h hermesSum, dirs []string) ([]string, error) {
	sums := make([]string, 0, len(dirs))
	for some := range slices.Chunk(dirs, hermesSumsAtOnce) {
		at := make([]string, len(some))
		for i, d := range some {
			at[i] = path.Join(root, strings.TrimPrefix(d, hermesSkillsDir+"/"))
		}
		res, err := box.Exec(ctx, hermesSumsCommand(h, at), sandbox.ExecOptions{})
		if err != nil {
			return nil, fmt.Errorf("executor: hashing Hermes's own skills: %w", err)
		}
		said := strings.Split(strings.TrimSuffix(res.Stdout, "\n"), "\n")
		if res.ExitCode != 0 || len(said) != len(some) {
			said = make([]string, len(some))
		}
		sums = append(sums, said...)
	}
	return sums, nil
}

// hermesSkillOf is the deepest skill directory of names holding p, and false
// for a path in none.
func hermesSkillOf(p string, names map[string]string) (string, bool) {
	for dir := path.Dir(p); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if _, ok := names[dir]; ok {
			return dir, true
		}
	}
	return "", false
}

// hermesInstalls implements [memoryStore.Installs] for Hermes: each of the
// run's skills, which its launch writes as `skills/<listed name>/SKILL.md`
// ([writeRunSkills]).
func hermesInstalls(req sandbox.RunRequest) (map[string]string, error) {
	skills, err := runSkillFiles(req.Skills)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(skills))
	for _, s := range skills {
		out[path.Join(hermesSkillsDir, s.name, executorkeep.SkillFile)] = string(s.file)
	}
	return out, nil
}
