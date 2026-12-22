package executor

import (
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// homeLoads is what a runner's harness loads of a box's home as its own
// configuration or instructions, wherever it finds it: Dirs, each a directory
// (one or more names) whose files it loads, under the home or below its start
// directory; Names, each file name it loads as instructions, compared without
// case. A place a run states for its memory ([memoryAlso]) holds none of them,
// so no runner of the seat's chain loads a file restored there.
type homeLoads struct {
	Dirs, Names []string
}

// homeLoader is a runner that declares its [homeLoads].
type homeLoader interface {
	homeLoads(paths Paths) homeLoads
}

// loadsOf is a runner's [homeLoads] from what it reads of a checkout (spec's
// instruction names and trees, its skill directories) and its home's own
// configuration directories, each absolute; a directory outside the home is
// left out.
func loadsOf(paths Paths, spec checkoutSpec, homes ...string) homeLoads {
	var l homeLoads
	add := func(dir string) {
		if path.IsAbs(dir) {
			dir, _ = homeRelative(paths.Home, dir) // one outside the home is no place's concern
		}
		if dir != "" && dir != "." && !slices.Contains(l.Dirs, dir) {
			l.Dirs = append(l.Dirs, dir)
		}
	}
	for _, h := range homes {
		add(h)
	}
	for _, slot := range spec.Instructions {
		for _, n := range slot.Names {
			if d := path.Dir(n); d != "." {
				add(d)
			}
			l.Names = append(l.Names, path.Base(n))
		}
		if slot.Tree != nil {
			add(slot.Tree.Tree)
		}
	}
	for _, d := range slices.Concat(spec.SkillDirs, spec.HomeSkills) {
		add(d.Dir)
	}
	return l
}

// allHomeLoads is every registered runner's [homeLoads], joined, with the
// skill file every harness that keeps skills loads.
func allHomeLoads(paths Paths) homeLoads {
	all := homeLoads{Names: []string{executorkeep.SkillFile}}
	for _, h := range Registered() {
		if l, ok := h.(homeLoader); ok {
			got := l.homeLoads(paths)
			all.Dirs = append(all.Dirs, got.Dirs...)
			all.Names = append(all.Names, got.Names...)
		}
	}
	return all
}

// loadedName reports whether name, a file's base name, is one loads names,
// without case.
func (l homeLoads) loadedName(name string) bool {
	return slices.ContainsFunc(l.Names, func(n string) bool { return strings.EqualFold(n, name) })
}

// holds reports whether rel, a directory under the home, holds or lies in one
// of l's directories: in one at any depth, a directory a harness loads from
// wherever it lies being found by its names anywhere in rel, or holding one
// of the home's. A file restored below rel is held to it by its own
// directory.
func (l homeLoads) holds(rel string) bool {
	padded := "/" + rel + "/"
	return slices.ContainsFunc(l.Dirs, func(d string) bool {
		return strings.Contains(padded, "/"+d+"/") || within(d, rel)
	})
}

func (ClaudeCode) homeLoads(paths Paths) homeLoads {
	return loadsOf(paths, claudeCheckouts, paths.ClaudeConfigDir())
}

func (Codex) homeLoads(paths Paths) homeLoads {
	return loadsOf(paths, codexCheckouts(0), paths.CodexHome())
}

func (Copilot) homeLoads(paths Paths) homeLoads {
	return loadsOf(paths, copilotCheckouts(sandbox.RunRequest{}, paths), paths.CopilotHome())
}

func (Grok) homeLoads(paths Paths) homeLoads {
	return loadsOf(paths, grokCheckouts(paths), paths.GrokHome())
}

func (QwenCode) homeLoads(paths Paths) homeLoads {
	return loadsOf(paths, qwenCheckouts, paths.QwenDir())
}

func (OpenCode) homeLoads(paths Paths) homeLoads {
	return loadsOf(paths, openCodeCheckouts(paths, nil), paths.Home+"/.config/opencode", paths.Home+"/.opencode")
}

func (Kimi) homeLoads(paths Paths) homeLoads {
	return loadsOf(paths, kimiCheckouts(paths), paths.KimiHome())
}

func (Muse) homeLoads(paths Paths) homeLoads {
	return loadsOf(paths, museCheckouts(paths, true), paths.MuseConfig(), paths.Home+"/.local/share/muse")
}

// homeLoads of Hermes Agent: its checkouts' are read by its own code
// ([hermesCheckouts] names none), so its context files are named here
// (docs/concepts/code-sandbox.md, "Hermes Agent", measured on 0.23.3).
func (Hermes) homeLoads(paths Paths) homeLoads {
	l := loadsOf(paths, hermesCheckouts(paths), paths.HermesHome(), paths.Home+"/.cursor")
	l.Names = append(l.Names, ".hermes.md", "HERMES.md", "AGENTS.override.md", "AGENTS.md", "CLAUDE.md")
	return l
}

func (Pi) homeLoads(paths Paths) homeLoads {
	return loadsOf(paths, piCheckouts(), paths.Home+"/.pi")
}

// homeLoads of Antigravity CLI: it loads agents and rules from an agents
// directory anywhere in the home ([agyRootDirs]).
func (AntigravityCLI) homeLoads(paths Paths) homeLoads {
	l := loadsOf(paths, agyCheckouts, paths.AgyGemini())
	for _, d := range agyRootDirs {
		if !slices.Contains(l.Dirs, d) {
			l.Dirs = append(l.Dirs, d)
		}
	}
	return l
}
