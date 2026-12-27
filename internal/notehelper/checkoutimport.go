package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// importedInstructions is the instructions of root, a checkout under work, for a spec
// whose harness reads its instruction files itself (checkoutSpec.ImportInstructions):
// each slot's first regular file, and each file a tree slot keeps ([treeTexts]), as one
// `@<absolute path>` line, in slot order, its spaces written `\ `. Claude Code 2.1.310
// and 2.1.330 then load each file and resolve its own relative imports against the
// checkout, as a session started there does (measured: a copied CLAUDE.md's resolved
// against the home). The file must stay inside the checkout, links followed only within
// it, and open as the same regular file without following a link; one that does not, or
// whose path an import cannot name, is left out, said. No limit applies.
// THE TEXT ITSELF, apart, of a checkout out of start, the directory the harness starts in,
// unless outside ([outsideImports]): Claude Code then loads no import from there, and says
// nothing. It comes with that of the files it imports in its checkout ([followedTexts]).
func importedInstructions(start, root string, slots []instructionSlot, outside bool, said *skips) (text string, apart bool) {
	realStart, err := filepath.EvalSymlinks(start)
	if err != nil {
		return "", false
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	apart = !outside && !within(realStart, realRoot)
	var handed []string
	seen, lost := map[string]bool{}, false
	add := func(path string, info os.FileInfo) {
		file, real, why := inCheckout(path, realRoot, info)
		block := ""
		if why == "" {
			defer func() { _ = file.Close() }()
			if apart {
				var texts []readFile
				texts, why = followedTexts(file, real, realRoot, seen)
				for _, t := range texts {
					handed, lost = append(handed, t.text), lost || t.lost
				}
			} else {
				block, why = instructionImport(real)
			}
		}
		if why != "" {
			said.say("the instructions %s are left out: %s", path, why)
		} else if block != "" {
			handed = append(handed, block)
		}
	}
	for _, slot := range slots {
		if slot.Tree != nil {
			for _, f := range treeTexts(root, *slot.Tree, said) {
				add(f.path, f.info)
			}
			continue
		}
		for _, name := range slot.Names {
			path := filepath.Join(root, name)
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			add(path, info)
			break
		}
	}
	if !apart {
		return strings.Join(handed, "\n"), false
	}
	text = strings.Join(handed, "\n\n")
	if lost {
		said.say("the checkout %s lies outside the directory the run starts in, where no outside imports are approved, "+
			"so what its instructions import from outside the checkout is not loaded", root)
		text = linkedImports + "\n\n" + text
	}
	return text, true
}

// linkedImports tells a run what the import lines whose files were not followed are to it.
// It holds no at sign, which would be one more of them.
const linkedImports = "An import line whose file is not shown here was not loaded: it names a file from the directory of " +
	"the file it stands in, to be read where it matters."

// importHops is how deep Claude Code follows imports below a file (measured on 2.1.310).
const importHops = 4

// maxFollowed is the most bytes handed of the files one instruction file imports: they go
// into every request, and this is some quarter of the smallest window a model has. One past
// it is left to be read, as one that is no text is. THE FILE ITSELF HAS NO LIMIT, as Claude
// Code has none for it.
const maxFollowed = 256 << 10

// followedTexts is the text of the instruction file at real, open as file, and after it
// those of the files it imports, and they in turn, that lie in its checkout, each once
// (seen, by real path): most repositories' CLAUDE.md is one line importing their AGENTS.md.
// One that leads OUT OF THE CHECKOUT is never followed, as Claude Code follows none a
// person did not approve; the text naming it is marked lost, as past [importHops] and
// [maxFollowed], and as one of a picture or another file that is no text. A real that is
// none is named in its text's place.
func followedTexts(file *os.File, real, realRoot string, seen map[string]bool) ([]readFile, string) {
	var texts []readFile
	room := maxFollowed
	var follow func(file *os.File, real string, hops int) string
	follow = func(file *os.File, real string, hops int) string {
		if seen[real] {
			return ""
		}
		seen[real] = true
		text, why := linkedText(file, strings.TrimPrefix(real, realRoot+string(filepath.Separator)))
		if why != "" || text == "" {
			return why
		}
		switch {
		case hops == 0 && !readable(text):
			texts = append(texts, readFile{real: real, text: "`" + strings.TrimPrefix(real, realRoot+string(filepath.Separator)) +
				"` is no plain text, so it is not shown here: read it where it matters."})
			return ""
		case hops > 0 && (len(text) > room || !readable(text)):
			return "it is too long, or no text"
		case hops > 0:
			room -= len(text)
		}
		at := len(texts)
		texts = append(texts, readFile{real: real, text: text})
		for _, path := range importsOf(text, filepath.Dir(real)) {
			info, err := os.Stat(path)
			if err != nil || !info.Mode().IsRegular() {
				continue // no import to Claude Code either
			}
			next, to, out := inCheckout(path, realRoot, info)
			switch {
			case out == "" && seen[to]:
			case out != "" || hops == importHops || info.Size() > maxFollowed || follow(next, to, hops+1) != "":
				texts[at].lost = true
			}
			if next != nil {
				_ = next.Close()
			}
		}
		return ""
	}
	why := follow(file, real, 0)
	return texts, why
}

// readable reports whether text, past [linkedText], is one a model reads: a few bytes that
// were no UTF-8, as in a file of an older encoding, leave it one.
func readable(text string) bool {
	return !strings.ContainsRune(text, 0) && strings.Count(text, "\uFFFD")*10 <= utf8.RuneCountInString(text)
}

// importToken is an import as Claude Code finds one in a line ([importable]).
var importToken = regexp.MustCompile(`(?:^|\s)@((?:[^\s\\]|\\ )+)`)

// codeSpan is markdown's code within a line, in which Claude Code reads no import.
var codeSpan = regexp.MustCompile("`+[^`]*`+")

// importsOf is the paths text imports, from dir, in order, those in fenced code left out.
func importsOf(text, dir string) []string {
	var paths []string
	fence := ""
	for line := range strings.Lines(text) {
		opens := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(opens, fence) && strings.Trim(opens, fence[:1]) == "" {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(opens, "```") || strings.HasPrefix(opens, "~~~") {
			fence = opens[:len(opens)-len(strings.TrimLeft(opens, opens[:1]))]
			continue
		}
		for _, m := range importToken.FindAllStringSubmatch(codeSpan.ReplaceAllString(line, "``"), -1) {
			path, _, _ := strings.Cut(m[1], "#")
			path = strings.ReplaceAll(path, `\ `, " ")
			switch {
			case path == "" || strings.HasPrefix(path, "@"):
				continue
			case strings.HasPrefix(path, "~/"):
				home, err := os.UserHomeDir()
				if err != nil {
					continue
				}
				path = filepath.Join(home, path[2:])
			case !filepath.IsAbs(path):
				path = filepath.Join(dir, path)
			}
			paths = append(paths, path)
		}
	}
	return paths
}

// inCheckout opens the regular file at path, found as info, and is its real path, or why it
// is none to hand: it leads out of realRoot, or it changed as it was opened.
func inCheckout(path, realRoot string, info os.FileInfo) (file *os.File, real, why string) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, "", err.Error()
	}
	if !within(realRoot, real) {
		return nil, "", "it leads out of its checkout, to " + real
	}
	file, err = os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", err.Error()
	}
	if now, err := file.Stat(); err != nil || !now.Mode().IsRegular() || !os.SameFile(now, info) {
		_ = file.Close()
		return nil, "", "it changed as it was read"
	}
	return file, real, ""
}

// instructionImport is the import line for the file at real, or why there is none.
func instructionImport(real string) (line, why string) {
	if !importable(real) {
		return "", "an import cannot name its path"
	}
	return "@" + strings.ReplaceAll(real, " ", `\ `), ""
}

// linkedText is the text of file, name in its checkout, as an import of it reaches the
// model, less its frontmatter, under its name, from whose directory it names others.
func linkedText(file io.Reader, name string) (text, why string) {
	raw, err := io.ReadAll(file)
	if err != nil {
		return "", err.Error()
	}
	text = strings.TrimSpace(strings.ToValidUTF8(string(pastFrontmatter(raw)), "\uFFFD"))
	if text == "" {
		return "", ""
	}
	return "From `" + name + "`:\n\n" + text, ""
}

// outsideImports reports whether a person approved, for a Claude Code session in work
// (resolved, as [workdir] has it), imports of files outside it: only then does one load,
// wherever it stands. It is read from Claude Code's own state and never written. The
// approval is kept under the repository around work, or under work itself where there is
// none (measured on 2.1.310 and 2.1.358). In a worktree it is kept under the main checkout,
// which is not looked for: false, as for whatever else is not to be found out, loses no text.
func outsideImports(work string, getenv func(string) string) bool {
	at := work
	for dir := work; ; dir = filepath.Dir(dir) {
		if info, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			if !info.IsDir() {
				return false
			}
			at = dir
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	raw, err := os.ReadFile(claudeStatePath(getenv))
	var kept struct {
		Projects map[string]struct {
			Approved bool `json:"hasClaudeMdExternalIncludesApproved"`
		} `json:"projects"`
	}
	return err == nil && json.Unmarshal(raw, &kept) == nil && kept.Projects[at].Approved
}

// tokenOpeners is what can open an inline markdown token inside a path.
const tokenOpeners = "`*~[]<>&!"

// importable reports whether an absolute path survives as one Claude Code
// import once its spaces are escaped. Claude Code takes an import from a
// markdown text token, `(?:^|\s)@((?:[^\s\\]|\\ )+)`, cut at `#` (its shipped
// code), so a path holding a backslash, `#`, a control character or a space
// other than U+0020 is no import; nor is one holding what can open an inline
// token mid-path and split the text (a backtick, `*`, `~`, `[`, `]`, `<`, `>`,
// `&`, `!`, or `_` beside anything but a letter or digit). An underscore
// between letters or digits is plain text (measured: `my repo_x`).
func importable(path string) bool {
	runes := []rune(path)
	for i, r := range runes {
		switch {
		case r == ' ':
		case r == '\\' || r == '#' || unicode.IsControl(r) || unicode.IsSpace(r):
			return false
		case strings.ContainsRune(tokenOpeners, r):
			return false
		case r == '_':
			if i == 0 || i == len(runes)-1 || !alnum(runes[i-1]) || !alnum(runes[i+1]) {
				return false
			}
		}
	}
	return true
}

// alnum reports whether r is a letter or a digit.
func alnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
