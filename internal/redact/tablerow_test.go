package redact_test

import (
	"math/rand/v2"
	"testing"
)

// A TABLE ROW'S PIPE OPENS A BLOCK ONLY OVER A BLOCK'S LINES: under
// `| password: |`, lines that repeat the gutter, stand deeper than the key and
// end in no `|` are a block's, each hidden past the gutter, as written and in
// a logged string; a row below, at the key's depth or deeper, is the value's
// row as before, and a row with nothing below it names none, as before.
//
// Mutation: read the pipe as a row's close whatever follows, and the block's
// lines are shown past the first; or as a header whatever follows, and a
// blank row's pipe is taken for the value and the row under it shown.
func TestATableRowsPipeOpensABlockOnlyOverABlocksLines(t *testing.T) {
	t.Parallel()
	m := "[REDACTED:password]"
	r := rand.New(rand.NewPCG(2546, 15))
	for _, c := range []struct{ name, text, want string }{
		{"a block", "| password: |\n|   abc1\n|   def2\n| \n", "| password: |\n|   " + m + "\n|   " + m + "\n| \n"},
		{"a block in a logged string", `{"log": "| password: |\n|   abc1\n|   def2\n| "}` + "\n", `{"log": "| password: |\n|   ` + m + `\n|   ` + m + `\n| "}` + "\n"},
		{"a row at the key's depth", "| Password: |\n| hunter2x9 |\n", "| Password: |\n| " + m + " |\n"},
		{"a blank row over a row", "| Password: |\n|  |\n| hunter2x9 |\n", "| Password: |\n|  |\n| " + m + " |\n"},
		{"a deeper row", "| password: |\n|   abc1 |\n", "| password: |\n|   " + m + " |\n"},
		{"nothing below", "| Password: |\n", "| Password: |\n"},
	} {
		writesAlike(t, r, c.name, c.text, c.want)
	}
}
