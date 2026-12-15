package executor

import (
	"cmp"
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

// hermesOthers implements [memoryOthers] for Hermes's skills: a file in a
// directory of a seeded or hub-installed name, or in no skill's directory (a
// seeded category's DESCRIPTION.md), is the harness's; one in a directory
// other than a delivered skill's that takes a delivered skill's name shadows
// it (condition 4 of #2612).
func hermesOthers(ctx context.Context, box sandbox.Sandbox, paths Paths, read memoryRead,
	delivered map[string]string) (seeded, shadowing map[string]bool, err error) {
	theirs := map[string]bool{}
	root := paths.HermesHome()
	manifest, err := readIfAny(ctx, box, paths, path.Join(root, hermesSkillsDir, ".bundled_manifest"))
	if err != nil {
		return nil, nil, fmt.Errorf("executor: reading Hermes's manifest of its bundled skills: %w", err)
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
		return nil, nil, fmt.Errorf("executor: reading Hermes's record of its hub-installed skills: %w", err)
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
	deliveredNames, deliveredDirs := map[string]bool{}, map[string]bool{}
	for p := range delivered {
		if path.Base(p) != "SKILL.md" || !strings.HasPrefix(p, hermesSkillsDir+"/") {
			continue
		}
		// A delivered skill the run removed still owns its name.
		dir := path.Dir(p)
		deliveredNames[cmp.Or(names[dir], path.Base(dir))], deliveredDirs[dir] = true, true
	}
	seeded, shadowing = map[string]bool{}, map[string]bool{}
	for p := range listed {
		if !strings.HasPrefix(p, hermesSkillsDir+"/") {
			continue
		}
		dir, ok := hermesSkillOf(p, names)
		switch {
		case !ok || theirs[names[dir]]:
			seeded[p] = true
		case deliveredNames[names[dir]] && !deliveredDirs[dir]:
			shadowing[p] = true
		}
	}
	return seeded, shadowing, nil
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
