package executor

import (
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A FOLDER ITS HARNESS WORKS IN ([memoryScope.Folder]) holds the harness's own files beside
// the seat's, so it says what is NOT the seat's, where every other scope is a directory all
// of whose files are.
//
// IT COSTS NOTHING BUT ITSELF: the harness works there without the seat's files too. So one
// that lies outside the home, or holds more than a launch lists, is left alone and named: no
// launch fails by it, the box is kept as before, and the row's other scopes are carried.
//
// ONE AROUND OTHERS ([memoryScope.Around]) is all of a harness's own folder, the home's or the
// one it reads where a run starts: it holds everything there that no other scope of its row does,
// since a run may leave a file of any name and the harness finds most of them by where they lie.
// A link there is left alone too, whoever made it.

// memoryFolder is what of a folder its harness works in is not kept as the rest of it is.
type memoryFolder struct {
	// Own is what the harness keeps there for the box, the run or its sign-in, each with all
	// under it: a path below the directory, a `*` its last character alone, with a class of
	// one character (`[0-9]`) before it or none, or `**/` and a name, for that name at any
	// depth. NEVER LISTED, so nothing of it is named, removed, restored or taken.
	Own []string

	// Trees are the names of directories, at any depth, of what a program fetched and can
	// fetch again, more files than any set holds. Not walked either, but a take names one
	// the run made ([executorkeep.LeftNeverCarried]): what is kept beside it comes to a new
	// box without it.
	Trees []string

	// Instructions are globs, as [memoryStore.Never]'s are, over a path below the
	// directory: the files whose words the harness loads as instructions, of that kind,
	// where every other is of the scope's.
	Instructions []string

	// Links is a folder of skills whose harness reads a link there as the directory it leads
	// to, so a take reads one a run made alike ([memoryStore.linkedSkills]).
	Links bool

	// Packages is a folder whose harness fetches directories into it, each kept by where it is from
	// alone (memorypackages.go).
	Packages *packages

	// apart are, of a folder around others, the directories under the row's root this box's
	// launches kept those in, beside those the listing at hand is told of
	// ([memoryStore.apartFrom]).
	apart []string
}

// workspaceFile is the scope of the one file name of the directory a run starts in, a repository's own where
// that is its checkout ([memoryScope.WorkspaceRepo]).
func workspaceFile(name string, kind executorkeep.FileKind) memoryScope {
	return memoryScope{Dir: path.Join(sandbox.WorkspaceSubdir, name), Kind: kind, File: true, Shared: true, WorkspaceRepo: true}
}

// homeFile is the scope of the one file name of the box's home itself.
func homeFile(name string, kind executorkeep.FileKind) memoryScope {
	return memoryScope{Dir: name, Kind: kind, File: true, Shared: true}
}

// own reports whether rel, a path below the directory, is the harness's own.
func (f *memoryFolder) own(rel string) bool {
	names := strings.Split(rel, "/")
	return slices.ContainsFunc(f.Own, func(glob string) bool {
		parts := strings.Split(glob, "/")
		for k := range names {
			if globMatch(parts, names[:k+1]) {
				return true
			}
		}
		return false
	})
}

// below is rel, a stored path in s, as one below s's directory, "" for the directory
// itself, whose own name no glob is asked of: `.*` would be Claude Code's `.claude`.
func (s memoryScope) below(rel string) string {
	return strings.TrimPrefix(strings.TrimPrefix(rel, s.stored()), "/")
}

// inTree reports whether rel, a stored path in s, is one of the trees s's folder never
// carries, or lies in one.
func (s memoryScope) inTree(rel string) bool {
	return s.Folder != nil && slices.ContainsFunc(strings.Split(s.below(rel), "/"),
		func(name string) bool { return slices.Contains(s.Folder.Trees, name) })
}

// kindOf is the kind of the file at rel, a stored path in s: s's own, but for the
// instructions of its folder.
func (s memoryScope) kindOf(rel string) executorkeep.FileKind {
	if s.Folder != nil && slices.ContainsFunc(s.Folder.Instructions, func(glob string) bool {
		return globMatch(strings.Split(glob, "/"), strings.Split(s.below(rel), "/"))
	}) {
		return executorkeep.FileInstructions
	}
	return s.Kind
}

// kindAt is the kind of the file at p, stored, or of the scope p names, "" in none.
func (row memoryStore) kindAt(paths Paths, p string) executorkeep.FileKind {
	s, _ := row.scopeOf(paths, p)
	return s.kindOf(p)
}

// trees is each of the trees read lists in row's folders, sorted.
func (row memoryStore) trees(paths Paths, read memoryRead) []string {
	return slices.Sorted(func(yield func(string) bool) {
		for _, p := range read.never {
			if s, _ := row.scopeOf(paths, p); s.inTree(p) && !yield(p) {
				return
			}
		}
	})
}

// isFolder reports whether stored is one of row's folders.
func (row memoryStore) isFolder(stored string) bool {
	return slices.ContainsFunc(row.Scopes, func(s memoryScope) bool { return s.Folder != nil && s.stored() == stored })
}

// inside is each directory, under the row's root, that places keeps one of row's scopes in,
// but for the one around them.
func (row memoryStore) inside(places map[string]string) []string {
	var dirs []string
	for _, s := range row.Scopes {
		if dir, ok := s.inBox(places); ok && !s.Around {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// apartFrom is row with its folder around others apart from every directory places keeps
// one of them in as well: a launch lists before it empties where the last one kept the
// memory, and a take where the harness has said it keeps it elsewhere since. Listed as the
// folder's, those notes would be kept twice, once as its configuration.
func (row memoryStore) apartFrom(places ...map[string]string) memoryStore {
	var apart []string
	for _, at := range places {
		apart = append(apart, row.inside(at)...)
	}
	row.Scopes = slices.Clone(row.Scopes)
	for i, s := range row.Scopes {
		if s.Around {
			folder := *s.Folder
			folder.apart = slices.Concat(folder.apart, apart)
			row.Scopes[i].Folder = &folder
		}
	}
	return row
}

// walk is the words that have find, handed the directory of s, a folder of row's, walk around
// what s does not hold in a box whose placed scopes places names: what is the harness's own,
// the scopes s is around, and the trees, each of those printed itself.
func (row memoryStore) walk(s memoryScope, places map[string]string) string {
	var words []string
	pass := func(tests ...string) { words = append(append(words, tests...), "-prune", "-o") }
	at := findLiteral(s.at())
	for _, own := range s.Folder.Own {
		if name, anywhere := strings.CutPrefix(own, "**/"); anywhere {
			pass("-name", name)
		} else {
			pass("-path", at+"/"+own)
		}
	}
	if s.Around {
		for _, dir := range dirsOf(slices.Concat(s.Folder.apart, row.inside(places))...) {
			if within(dir, s.at()) {
				pass("-path", findLiteral(dir))
			}
		}
	}
	words = append(words, "-type", "d", "(")
	for i, name := range s.Folder.Trees {
		if i > 0 {
			words = append(words, "-o")
		}
		words = append(words, "-name", findLiteral(name))
	}
	return " " + shellQuoteAll(append(words, ")", "-prune", "-print0", "-o"))
}

// findLiteral is s as a pattern of find's that matches s alone.
func findLiteral(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}

// onlyProse reports whether scrubbed is content, the file at p, with nothing taken out but
// words a model reads: a Markdown file's, below the header its harness reads.
func onlyProse(p, content, scrubbed string) bool {
	return path.Ext(p) == ".md" && markdownHeader(content) == markdownHeader(scrubbed)
}

// markdownHeader is the header content opens with, its `---` lines with it, or "".
func markdownHeader(content string) string {
	lines := strings.SplitAfter(content, "\n")
	if strings.TrimRight(lines[0], " \t\r\n") != "---" {
		return ""
	}
	n := len(lines[0])
	for _, line := range lines[1:] {
		n += len(line)
		if strings.TrimRight(line, " \t\r\n") == "---" {
			return content[:n]
		}
	}
	return content // a header nothing ends
}
