package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// HERMES'S SKILLS DIRECTORY HAS THREE OWNERS BESIDE THE SEAT: the skills
// Hermes seeds from its own release (named in skills/.bundled_manifest, synced
// at its start: measured on 0.23.3), the ones `hermes skills install` fetched
// (skills/.hub/lock.json), and the ones the launch delivered. A skill is a
// directory holding a SKILL.md, named as Hermes names it ([hermesSkillName]);
// Hermes's own test of a skill its agent wrote is the same, neither bundled
// nor hub-installed (tools/skill_usage.py:260-271 at v0.23.3, read).

// hermesSkillsDir is Hermes's skills directory under its home.
const hermesSkillsDir = "skills"

// HERMES'S CURATOR KEEPS ITS STATE BESIDE THE SEAT'S SKILLS, hidden, and it is
// the seat's, carried as one set (tools/skill_usage.py and agent/curator.py at
// v0.23.3, read): its schedule (.curator_state), the built-ins it pruned
// (.curator_suppressed), the skills it archived (.archive/), and .usage.json,
// each skill's use and whether the curator manages it. Its schedule without
// the rest would judge, against a box's fresh .usage.json, every skill the
// seat made unused; without its schedule a box seeds a new one and defers
// the pass a whole interval, so it never runs.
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
// seeded category's DESCRIPTION.md), is the harness's. A skill under a
// delivered skill's name is the take's to refuse ([memoryStore.shadowing]).
// The curator's files are the seat's, an archived built-in too
// ([hermesCuratorFiles]).
func hermesOthers(ctx context.Context, box sandbox.Sandbox, paths Paths, read memoryRead) (map[string]bool, error) {
	theirs := map[string]bool{}
	root := paths.HermesHome()
	manifest, err := readIfAny(ctx, box, paths, path.Join(root, hermesSkillsDir, ".bundled_manifest"))
	if err != nil {
		return nil, fmt.Errorf("executor: reading Hermes's manifest of its bundled skills: %w", err)
	}
	for _, line := range strings.Split(strings.TrimPrefix(string(manifest), "\uFEFF"), "\n") {
		if name, _, _ := strings.Cut(executorkeep.HermesStrip(line), ":"); executorkeep.HermesStrip(name) != "" {
			theirs[executorkeep.HermesStrip(name)] = true
		}
	}
	listed := read.listed()
	contents := read.files
	names := map[string]string{} // a skill's directory: its name
	for p := range listed {
		if path.Base(p) == "SKILL.md" && strings.HasPrefix(p, hermesSkillsDir+"/") {
			dir := path.Dir(p)
			names[dir] = hermesSkillName(contents[p], path.Base(dir))
		}
	}
	lock, err := readIfAny(ctx, box, paths, path.Join(root, hermesSkillsDir, ".hub", "lock.json"))
	if err != nil {
		return nil, fmt.Errorf("executor: reading Hermes's record of its hub-installed skills: %w", err)
	}
	var hub struct {
		Installed map[string]struct {
			InstallPath string `json:"install_path"`
		} `json:"installed"`
	}
	if json.Unmarshal(lock, &hub) == nil {
		for name, e := range hub.Installed {
			theirs[name] = true
			if dir := path.Join(hermesSkillsDir, e.InstallPath); e.InstallPath != "" && names[dir] != "" {
				theirs[names[dir]] = true
			}
		}
	}
	seeded := map[string]bool{}
	for p := range listed {
		if !strings.HasPrefix(p, hermesSkillsDir+"/") ||
			slices.ContainsFunc(hermesCuratorFiles, func(f string) bool { return within(p, f) }) {
			continue
		}
		if dir, ok := hermesSkillOf(p, names); !ok || theirs[names[dir]] {
			seeded[p] = true
		}
	}
	return seeded, nil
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

// hermesSkillName is the name Hermes 0.23.3 gives a skill whose SKILL.md is
// content: the frontmatter's first non-empty `name:` within its first 4,000
// characters, its quotes stripped, else fallback, the directory's name
// (tools/skill_usage.py:246-257 at v0.23.3, read).
func hermesSkillName(content, fallback string) string {
	if r := []rune(strings.TrimPrefix(content, "\uFEFF")); len(r) > 4000 {
		content = string(r[:4000])
	} else {
		content = string(r)
	}
	lines := strings.Split(content, "\n")
	for i := range lines {
		lines[i] = executorkeep.HermesStrip(lines[i])
	}
	open := slices.Index(lines, "---")
	if open < 0 {
		return fallback
	}
	block := lines[open+1:]
	if end := slices.Index(block, "---"); end >= 0 {
		block = block[:end]
	}
	for _, line := range block {
		if v, ok := strings.CutPrefix(line, "name:"); ok {
			if v = strings.Trim(executorkeep.HermesStrip(v), `"'`); v != "" {
				return v
			}
		}
	}
	return fallback
}

// hermesInstalls implements [memoryStore.Installs] for Hermes: each of the
// run's skills, which its script copies into `skills/<listed name>/` after
// the restore ([hermesInstall]).
func hermesInstalls(req sandbox.RunRequest) (map[string]string, error) {
	out := map[string]string{}
	for _, sk := range req.Skills {
		file, err := skillFile(sk.Listed(), sk.Description, sk.Body)
		if err != nil {
			return nil, err
		}
		out[path.Join(hermesSkillsDir, hermesSkillDir(sk), "SKILL.md")] = string(file)
	}
	return out, nil
}
