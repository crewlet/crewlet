package executor

import (
	"crypto/rand"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// boxFilesMark opens each file in the answer of [boxFilesCommand], followed
// by the read's nonce, the file's size and its path.
const boxFilesMark = "crewlet-file "

// boxFilesEnd, then the read's nonce, closes the answer of [boxFilesCommand]:
// one the box's output bound cut ([sandbox] captureLimit, 256 KiB) ends
// without it, even where the bound's note happens to fill a file's declared
// size exactly. The bound is not raised for these reads: no harness's own cap
// on a settings file below it could be read (Claude Code 2.1.353 states its
// --settings cap in MiB, its value compiled away), so a real file may pass
// it, and every reader takes a cut answer the safe way: a Claude Code hook
// switched off, a Grok Build memory key set.
const boxFilesEnd = "crewlet-files-end "

// boxFilesNonce is a new read's nonce, in each of its marks and its close: a
// file growing between its size and its bytes, by a process of the box's,
// cannot forge a section or the close without it, so the answer reads as cut.
func boxFilesNonce() string { return rand.Text() }

// boxFilesCommand is the shell printing, for each of files the box's user
// can read as a regular file, the mark, the nonce, its size and its path on a
// line, then its bytes, and after the last the close and the nonce: the box's
// own view of a harness's settings, outside its home too (/etc), which
// [sandbox.Sandbox.ReadFile] does not reach on a box on the engine host. A
// file that user cannot read is not printed, as a harness running as that
// user cannot read it either. A glob that matches nothing stays a word no
// file is named; one that matches expands in bytewise order (LC_ALL=C),
// whatever the box's locale.
func boxFilesCommand(files []string, nonce string) string {
	words := make([]string, len(files))
	for i, f := range files {
		if strings.Contains(f, "*") {
			words[i] = f
			continue
		}
		words[i] = shellword.Quote(f)
	}
	return `LC_ALL=C; export LC_ALL; for f in ` + strings.Join(words, " ") + `; do [ -f "$f" ] && [ -r "$f" ] || continue; ` +
		`n=$(wc -c < "$f") || continue; printf '` + boxFilesMark + nonce + ` %s %s\n' $n "$f"; cat -- "$f"; done; ` +
		`printf '` + boxFilesEnd + nonce + `\n'; exit 0`
}

// boxFileRead is one file of a [boxFilesCommand] answer.
type boxFileRead struct {
	path string
	raw  []byte
}

// boxFilesParse parses out, the answer of [boxFilesCommand] with nonce, into
// its files in order, and whether it is whole: sections back to back, each
// mark naming nonce, then the close naming it and nothing after it. Anything
// else reads as cut, and the answer ends there.
func boxFilesParse(out, nonce string) ([]boxFileRead, bool) {
	var files []boxFileRead
	mark, end := boxFilesMark+nonce+" ", boxFilesEnd+nonce+"\n"
	for out != end {
		if !strings.HasPrefix(out, mark) {
			return files, false
		}
		out = out[len(mark):]
		head, rest, ok := strings.Cut(out, "\n")
		if !ok {
			return files, false
		}
		size, name, ok := strings.Cut(head, " ")
		n, err := strconv.Atoi(size)
		if !ok || err != nil || n < 0 || n > len(rest) {
			return files, false
		}
		files = append(files, boxFileRead{path: name, raw: []byte(rest[:n])})
		out = rest[n:]
	}
	return files, true
}
