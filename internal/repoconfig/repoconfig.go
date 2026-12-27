// Package repoconfig is the one reading of a checkout's own harness config
// that a seat may trust: which files count, how they are digested, and how a
// repository's remote is named. The files live in the box alone, so the note
// helper digests them there: once when a seat reads a config to trust it (the
// digest the seat hands its tool) and again at each start; a trust holds only
// while the two agree byte for byte, and a run loads no other checkout's
// config (ADR-0215). The engine keys the trust's repository here too. It
// imports nothing outside the standard library, so the helper's builds stay
// small (as internal/skillname).
//
// # What counts
//
// Every file under each of a harness's [Roots], at any depth, index files
// included: for Antigravity every spelling of its customization directory,
// which holds the hooks, servers, agents, plugins, rules and skills a root
// loads. Instructions outside them (AGENTS.md, GEMINI.md) are text every run
// reads, never code it enables, so they are not gated. Nor are the scripts a
// hook or server runs from outside the roots: they are repository code the
// run may execute anyway, and the trust gates what the harness enables, as a
// person's folder trust does.
//
// A Claude Code checkout's settings may name folders of the repository's own as
// marketplaces of plugins, which it runs from where they lie. Those are roots
// too ([AllRoots]): the note helper reads them out of the settings and the
// marketplace's list, both digested, each time it takes a digest, so a config
// that names another folder digests to another one.
//
// # The digest
//
// [Digest] is SHA-256 over "crewlet.repo-config.v2\n", the harness and "\n",
// then one line per file in path byte order: path, NUL, kind, NUL, size in
// decimal, NUL, the hex SHA-256 of its content, "\n". A path holds no NUL and
// what follows it is fixed vocabulary, digits and hex, so no two manifests
// share an encoding. Byte order rather than a walk's, because a directory
// walk visits "a/b" before "a-c" and a seat's manifest may come in any order.
// The size is in it so the file and byte counts a trust record shows are the
// ones its digest stands for.
//
// A file is [KindExec] when any execute bit is set, since a hook may run it
// directly and a mode change alone changes what runs. A link is never
// followed: it is [KindLink], digested as its target text. [Walk] refuses a
// link whose target is absolute or whose resolution leaves the roots, because
// the content behind it could change what loads with no change to the
// digest; a target inside the roots is digested where it lies. It resolves a
// target as the kernel does, a link at a time with each `..` taken after the
// link before it, never lexically, and refuses a chain past the kernel's 40
// links, which loads nothing. It refuses a device, pipe or
// socket, and a path that is not UTF-8, which no tool shows the seat as it
// is, so it could not read what it would trust. A checkout Walk refuses is
// one no seat can trust.
//
// # Bounds
//
// [MaxFiles] and [MaxBytes] hold what every start pays to walk and digest a
// config before its harness runs under a second, as measured at each; a
// config past either is refused whole, never cut, since a digest over part of
// it would trust the rest unread.
//
// # Remotes
//
// A checkout outside Gitlet is keyed by its remote, as [RemoteKey] names it:
// `git:<host>/<path>`, the host lowercased and its default port dropped, with
// no scheme, user or trailing ".git", so the https and ssh spellings of one
// repository share a key. The engine names the URL a seat hands its tool this
// way and the helper names a checkout's `origin` the same way, which is why
// the function lives here. A Gitlet repository is keyed by its id, which only
// the engine knows.
package repoconfig

import "slices"

// Harness is a harness whose repository config Crewlet gates; its values are
// config.Harness's spellings.
type Harness string

// AntigravityCLI is Antigravity's agy.
const AntigravityCLI Harness = "antigravity-cli"

// Copilot is GitHub Copilot CLI.
const Copilot Harness = "copilot"

// ClaudeCode is Claude Code.
const ClaudeCode Harness = "claude-code"

// Harnesses is the closed set: those whose roots this package knows. A
// runner joins it with the measurement of what its harness loads.
var Harnesses = []Harness{AntigravityCLI, Copilot, ClaudeCode}

// Valid reports whether h is one of [Harnesses].
func (h Harness) Valid() bool { return slices.Contains(Harnesses, h) }

// Roots is h's config roots, the checkout-relative files, and directories
// with every file below them, that [Digest] covers, or nil for a harness this
// package does not know. Antigravity reads each of its four spellings, 1.5.30
// and 1.6.2 alike (measured). Copilot 1.0.129's are what it loads of the
// checkout it starts in only where that folder is trusted (measured), and not
// what it loads there either way: instructions, skills and agents. Claude Code
// 2.1.358's are all it loads of the checkout it starts in but its instructions,
// CLAUDE.md files and rules: it asks nobody in print mode, so its gate is where a
// run starts: elsewhere it takes up none of them but the skills, below which it reads a
// file (measured).
func Roots(h Harness) []string {
	switch h {
	case AntigravityCLI:
		return []string{".agents", ".agent", "_agents", "_agent"}
	case ClaudeCode:
		return []string{".claude/agents", ".claude/commands", ".claude/output-styles", ".claude/settings.json",
			".claude/settings.local.json", ".claude/skills", ".claude/workflows", ".mcp.json"}
	case Copilot:
		return []string{".claude/settings.json", ".claude/settings.local.json", ".copilot/skills",
			".github/copilot", ".github/extensions", ".github/hooks", ".github/mcp.json", ".mcp.json"}
	}
	return nil
}

// UnderRoots reports whether the clean, relative path p lies under one of
// roots, or is one.
func UnderRoots(roots []string, p string) bool {
	for _, r := range roots {
		if p == r || len(p) > len(r) && p[len(r)] == '/' && p[:len(r)] == r {
			return true
		}
	}
	return false
}
