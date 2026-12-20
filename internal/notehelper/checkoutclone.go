package main

import (
	"os"
	"path/filepath"
	"strings"
)

// cloneFinished reports whether the checkout at root is a finished clone, one
// a firing may claim: its index written, no index.lock, and HEAD resolving to
// a commit. git 2.40.4 and 2.56.0 alike create .git, then a HEAD naming a
// branch that does not exist yet, fetch, hold index.lock for the whole
// checkout (the work tree's files appear meanwhile) and write the index last
// (measured): claimed earlier, a checkout would be handed once without the
// instructions and skills it was still receiving. A repository with no commit
// is never claimed; it has nothing a clone brings. A .git file (a worktree, a
// separated git directory) names the directory these live in. A reftable
// repository's HEAD names refs/heads/.invalid for good and its tables.list
// names a table from its creation (git 2.56.0, measured), so there the index
// is the end-of-clone signal, a listed table standing for HEAD.
func cloneFinished(root string) bool {
	gitDir, ok := gitDirOf(root)
	if !ok {
		return false
	}
	if _, err := os.Stat(filepath.Join(gitDir, "index")); err != nil {
		return false
	}
	if _, err := os.Lstat(filepath.Join(gitDir, "index.lock")); err == nil {
		return false
	}
	if reftable(gitDir) {
		return tablesListed(gitDir)
	}
	return headResolves(gitDir)
}

// gitDirOf is the git directory of the checkout at root: its .git, or the
// directory a .git file names; false where root holds neither. A .git that is
// neither is never opened, since a FIFO's open blocks every firing.
func gitDirOf(root string) (string, bool) {
	gitDir := filepath.Join(root, ".git")
	info, err := os.Stat(gitDir)
	switch {
	case err != nil:
		return "", false
	case info.IsDir():
		return gitDir, true
	case !info.Mode().IsRegular():
		return "", false
	}
	raw, err := readBounded(gitDir, 4096)
	if err != nil {
		return "", false
	}
	named, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: ")
	if !ok {
		return "", false
	}
	if !filepath.IsAbs(named) {
		named = filepath.Join(root, named)
	}
	return named, true
}

// gitDirs is gitDir and the common directory its commondir names, where a
// worktree's refs and config live.
func gitDirs(gitDir string) []string {
	dirs := []string{gitDir}
	if common, err := readBounded(filepath.Join(gitDir, "commondir"), 4096); err == nil {
		dir := strings.TrimSpace(string(common))
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(gitDir, dir)
		}
		dirs = append(dirs, dir)
	}
	return dirs
}

// reftable reports whether gitDir's repository keeps its refs in reftable:
// extensions.refStorage set to reftable in its config, the common
// directory's for a worktree.
func reftable(gitDir string) bool {
	value, _ := gitConfig(gitDir, "extensions", "", "refstorage")
	return strings.EqualFold(value, "reftable")
}

// tablesListed reports whether a reftable repository's tables.list names a
// table, in gitDir or its common directory.
func tablesListed(gitDir string) bool {
	for _, dir := range gitDirs(gitDir) {
		if info, err := os.Stat(filepath.Join(dir, "reftable", "tables.list")); err == nil && info.Size() > 0 {
			return true
		}
	}
	return false
}

// maxGitConfig is the most of a git config file read for a value: 1 MiB,
// far past a clone's few hundred bytes.
const maxGitConfig = 1 << 20

// gitConfig is the first value of key in section (sub its subsection, ""
// for none) in gitDir's config or its common directory's, as git-config(1)'s
// syntax spells it: section and key names in any case, a subsection exact, a
// value quoted, escaped or ended by a comment, "" for a key with no "=" (as
// `git config --get` prints it); false where none sets it. The first, as a
// remote's first url is the one git fetches from; includes are not followed,
// since a clone writes none.
func gitConfig(gitDir, section, sub, key string) (string, bool) {
	for _, dir := range gitDirs(gitDir) {
		raw, err := readBounded(filepath.Join(dir, "config"), maxGitConfig)
		if err != nil {
			continue
		}
		inSection := false
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") {
				var name, subName string
				name, subName, line = gitSectionHeader(line[1:])
				inSection = strings.EqualFold(name, section) && subName == sub
			}
			name, rest := line, ""
			if i := strings.IndexAny(line, "= \t"); i >= 0 {
				name, rest = line[:i], strings.TrimLeft(line[i:], " \t")
			}
			if !inSection || name == "" || !strings.EqualFold(name, key) {
				continue
			}
			value, _ := strings.CutPrefix(rest, "=")
			return gitConfigValue(value), true
		}
	}
	return "", false
}

// gitSectionHeader reads the header after its "[": the section's name, its
// subsection (`[remote "origin"]`, or the older `[section.sub]`, lowercased),
// and what follows the "]" on the line, which may set a key.
func gitSectionHeader(s string) (name, sub, rest string) {
	quote := strings.IndexByte(s, '"')
	if end := strings.IndexByte(s, ']'); quote < 0 || (end >= 0 && end < quote) {
		if end < 0 {
			return "", "", ""
		}
		name, sub, _ = strings.Cut(strings.TrimSpace(s[:end]), ".")
		return name, strings.ToLower(sub), strings.TrimSpace(s[end+1:])
	}
	name = strings.TrimSpace(s[:quote])
	var b strings.Builder
	for i := quote + 1; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s):
			i++
			b.WriteByte(s[i])
		case c == '"':
			after, ok := strings.CutPrefix(strings.TrimLeft(s[i+1:], " \t"), "]")
			if !ok {
				return "", "", ""
			}
			return name, b.String(), strings.TrimSpace(after)
		default:
			b.WriteByte(c)
		}
	}
	return "", "", ""
}

// gitConfigValue is a value as written after its "=": quotes removed, the
// escapes \\, \", \n, \t and \b read, ended by an unquoted "#" or ";",
// blanks outside quotes at either end dropped.
func gitConfigValue(s string) string {
	escapes := map[byte]byte{'\\': '\\', '"': '"', 'n': '\n', 't': '\t', 'b': '\b'}
	var b []byte
	quoted, kept := false, 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s):
			i++
			if e, ok := escapes[s[i]]; ok {
				b = append(b, e)
			}
			kept = len(b)
		case c == '"':
			quoted = !quoted
		case !quoted && (c == '#' || c == ';'):
			return string(b[:kept])
		case !quoted && (c == ' ' || c == '\t'):
			if len(b) > 0 {
				b = append(b, c)
			}
		default:
			b = append(b, c)
			kept = len(b)
		}
	}
	return string(b[:kept])
}

// headResolves reports whether gitDir's HEAD names a commit: an object name,
// or a ref that exists loose or packed, in gitDir or in the common directory
// a worktree's commondir names.
func headResolves(gitDir string) bool {
	commit, _ := headOf(gitDir)
	return commit != ""
}

// headOf is the commit gitDir's HEAD names, "" where it names none the files
// resolve (an unborn branch, a reftable repository's), and the branch it is
// on, "" for a detached HEAD.
func headOf(gitDir string) (commit, branch string) {
	raw, err := readBounded(filepath.Join(gitDir, "HEAD"), 4096)
	if err != nil {
		return "", ""
	}
	head := strings.TrimSpace(string(raw))
	ref, symbolic := strings.CutPrefix(head, "ref: ")
	if !symbolic {
		if isObjectName(head) {
			return head, ""
		}
		return "", ""
	}
	branch, _ = strings.CutPrefix(ref, "refs/heads/")
	if branch == ref {
		branch = ""
	}
	for _, dir := range gitDirs(gitDir) {
		if loose, err := readBounded(filepath.Join(dir, ref), 4096); err == nil {
			if id := strings.TrimSpace(string(loose)); isObjectName(id) {
				return id, branch
			}
		}
		if packed, err := readBounded(filepath.Join(dir, "packed-refs"), maxPackedRefs); err == nil {
			for _, line := range strings.Split(string(packed), "\n") {
				if id, name, ok := strings.Cut(line, " "); ok && name == ref && isObjectName(id) {
					return id, branch
				}
			}
		}
	}
	return "", branch
}

// isObjectName reports whether s is an object's full name: 40 lowercase hex
// digits, or 64 in a repository of SHA-256 objects.
func isObjectName(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

// maxPackedRefs is the most of a packed-refs file the check reads: 16 MiB, a
// hundred thousand refs at their longest, far past a clone's (a fresh clone
// packs its remote branches and tags there).
const maxPackedRefs = 16 << 20
