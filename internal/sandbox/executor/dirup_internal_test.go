package executor

import (
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A WALK UP ENDS AT "/" OR ".", each step the directory the last was in, under every shell a
// box may have and with no program started.
//
// Mutations, each red: leave a slash at the path's end, before the step or after it; take ""
// for the root's directory; take a bare name for its own directory.
func TestADirectoryIsFoundInTheShellItself(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		for of, want := range map[string]string{
			"/a/b/c": "/a/b", "/a/b/": "/a", "/a//b": "/a", "/a": "/", "/a/": "/", "//a": "/", "/": "/", "//": "/",
			"a": ".", "a/b": "a", ".": ".", "/a b/*/c": "/a b/*", "/a/\xff": "/a", "/a\nb/c": "/a\nb", "/-n/!": "/-n",
		} {
			code, out, said := saidUnder(t, argv, "", "PATH=/none; "+dirUp+"dirup "+shellword.Quote(of)+`; echo "$dru|"`)
			if code != 0 || out != want+"|\n" {
				t.Errorf("dirup %q = %q (exit %d, %q), want %q", of, out, code, said, want)
			}
		}
	})
}
