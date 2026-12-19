package executor

import (
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/shellword"
)

// boxFilesMark opens each file in the answer of [boxFilesCommand],
// followed by the file's size and path.
const boxFilesMark = "crewlet-file "

// boxFilesCommand is the shell printing, for each of files the box's user
// can read as a regular file, the mark, its size and its path on a line, then
// its bytes: the box's own view of a harness's settings, outside its home too
// (/etc), which [sandbox.Sandbox.ReadFile] does not reach on a box on the
// engine host. A file that user cannot read is not printed, as a harness
// running as that user cannot read it either. A glob that matches nothing
// stays a word no file is named; one that matches expands in bytewise order
// (LC_ALL=C), whatever the box's locale.
func boxFilesCommand(files []string) string {
	words := make([]string, len(files))
	for i, f := range files {
		if strings.Contains(f, "*") {
			words[i] = f
			continue
		}
		words[i] = shellword.Quote(f)
	}
	return `LC_ALL=C; export LC_ALL; for f in ` + strings.Join(words, " ") + `; do [ -f "$f" ] && [ -r "$f" ] || continue; ` +
		`n=$(wc -c < "$f") || continue; printf '` + boxFilesMark + `%s %s\n' $n "$f"; cat -- "$f"; done; exit 0`
}

// boxFileRead is one file of a [boxFilesCommand] answer.
type boxFileRead struct {
	path string
	raw  []byte
}

// boxFilesParse parses out, the answer of [boxFilesCommand], into its files
// in order, and whether it is whole: sections alone, back to back. An answer
// the box's output bound cut, inside a section or between two, ends in what
// the bound says of it, so anything but a section reads as cut, and the
// answer ends there.
func boxFilesParse(out string) ([]boxFileRead, bool) {
	var files []boxFileRead
	for out != "" {
		if !strings.HasPrefix(out, boxFilesMark) {
			return files, false
		}
		out = out[len(boxFilesMark):]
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
