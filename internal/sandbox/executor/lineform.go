package executor

import (
	"fmt"
	"strings"
)

// A LINE'S FORM ([lineForm]) is how a harness writes a line its pack's trim
// must find: matched on the line's raw bytes, never on a decode. Its pieces
// are literal, and between each two lies a JSON string's body, its escapes
// read as escapes, so a form walks the line's top-level tokens in their
// written order and no value's text can match it.

// lineFormMaxBytes is the most of a line a form reads: a form is found within
// it. EIGHT KIBIBYTES holds the opening of a Qwen Code boundary whose working
// directory is as long as Linux lets a path be (PATH_MAX, 4,096 bytes) beside
// its fixed fields.
const lineFormMaxBytes = 8 << 10

// lineForm is one line's opening shape: pieces, each after the first opening
// with the quote that ends the string body before it, anchored at the line's
// start.
type lineForm struct {
	pieces []string
}

// namedForm is a form a pack's awk names ([lineFormsAwk]).
type namedForm struct {
	name string
	form lineForm
}

// lineFormsAwk is awk defining holds(s, f): whether the line s is of the form
// forms name f, byte for byte where the awk runs under LC_ALL=C. A string
// body is walked a character at a time, a backslash escaping the next.
func lineFormsAwk(forms ...namedForm) string {
	var b strings.Builder
	b.WriteString(`function hole(s, i, m,   c) {
  for (; i <= m; i++) { c = substr(s, i, 1); if (c == "\\") i++; else if (c == "\"") return i }
  return 0 }
function holds(s, f,   m, i, k, p, at) {
  m = length(s)
  if (m > M) m = M
  p = P[f, 1]
  if (length(p) > m || substr(s, 1, length(p)) != p) return 0
  at = length(p) + 1
  for (i = 2; i <= N[f]; i++) {
    k = hole(s, at, m); p = P[f, i]
    if (!k || k + length(p) - 1 > m || substr(s, k, length(p)) != p) return 0
    at = k + length(p) }
  return 1 }
`)
	fmt.Fprintf(&b, "BEGIN { M = %d\n", lineFormMaxBytes)
	for _, nf := range forms {
		fmt.Fprintf(&b, "  N[%s] = %d\n", awkString(nf.name), len(nf.form.pieces))
		for i, p := range nf.form.pieces {
			fmt.Fprintf(&b, "  P[%s, %d] = %s\n", awkString(nf.name), i+1, awkString(p))
		}
	}
	b.WriteString("}\n")
	return b.String()
}

// awkString is s as an awk string literal.
func awkString(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}
