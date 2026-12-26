package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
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
// THE TEXT ITSELF, apart, of a checkout that is a link out of work, unless outside
// ([outsideImports]): Claude Code then loads no import from there, and says nothing.
func importedInstructions(work, root string, slots []instructionSlot, outside bool, said *skips) (text string, apart bool) {
	realWork, err := filepath.EvalSymlinks(work)
	if err != nil {
		return "", false
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	apart = !outside && !within(realWork, realRoot)
	var handed []string
	add := func(path string, info os.FileInfo) {
		file, real, why := inCheckout(path, realRoot, info)
		block := ""
		if why == "" {
			defer func() { _ = file.Close() }()
			if apart {
				block, why = linkedText(file, strings.TrimPrefix(real, realRoot+string(filepath.Separator)))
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
	if strings.Contains(text, "@") {
		said.say("the checkout %s is a link out of the working directory, where no outside imports are approved, "+
			"so the files its instructions import are not loaded", root)
		text = linkedImports + "\n\n" + text
	}
	return text, true
}

// linkedImports tells a run what the import lines in the text of a linked checkout are to
// it. It holds no at sign, which would be one more of them.
const linkedImports = "An import line in these files is not loaded here: it names a file from the directory of the file " +
	"it stands in, to be read where it matters."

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
	home, config := getenv("HOME"), getenv("CLAUDE_CONFIG_DIR")
	state := filepath.Join(home, ".claude.json")
	if config != "" {
		state = filepath.Join(config, ".claude.json")
	} else {
		config = filepath.Join(home, ".claude")
	}
	raw, err := os.ReadFile(filepath.Join(config, ".config.json")) // read in the other's place, where there is one (measured)
	if errors.Is(err, fs.ErrNotExist) {
		raw, err = os.ReadFile(state)
	}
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
