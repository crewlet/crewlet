package executor

import (
	"os"
	"path/filepath"
	"testing"
)

// WHERE A DIRECTORY REALLY LIES IS JUDGED NAME BY NAME, under every shell a box
// may have: a link followed wherever it leads, what is not there, is no
// directory or is closed to the box by the one above it, and one behind a link the
// box cannot follow to a directory unknown.
//
// Mutations, each red: compare as strings; judge the path as it is spelled; take
// a dangling link's parent; take the home as it is spelled.
func TestADirectoryIsInsideTheHomeByWhereItLies(t *testing.T) {
	t.Parallel()
	for _, sh := range boxShellsAndTools(t) {
		for _, linkedHome := range []bool{false, true} {
			t.Run(sh.name+map[bool]string{true: "/the home behind a link", false: "/the home"}[linkedHome], func(t *testing.T) {
				t.Parallel()
				_, plain, _ := memoryBox(t)
				root := t.TempDir()
				home, stands := filepath.Join(root, "h"), filepath.Join(root, "h")
				if linkedHome {
					stands = filepath.Join(root, "elsewhere", "h")
					link(t, stands, home)
				}
				for _, d := range []string{"in/side", "new\nline/x", "closed/below"} {
					if err := os.MkdirAll(filepath.Join(stands, d), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				beyond := stands + "2" // the home's name, longer
				put(t, beyond, "a/b", "")
				put(t, stands+"\n", "a", "")
				put(t, stands, "file", "")
				for at, to := range map[string]string{"relative": "in/side", "absolute": filepath.Join(stands, "in"), "out": beyond,
					"nowhere": "none/at/all", "newline": stands + "\n", "loop": "loop", "tofile": "file",
					"toclosed": "closed", "up": "..", "whole": "."} {
					link(t, to, filepath.Join(stands, at))
				}
				closeDir(t, filepath.Join(stands, "closed"))
				want, dirs := map[string]homeSide{}, map[string]string{}
				for side, under := range map[homeSide][]string{
					homeInside: {".", "in", "in/side", "absent/below/that", "new\nline/x", "relative", "relative/absent",
						"absolute/side", "whole/in", "file/x", "closed", "closed/below"},
					homeOutside: {"out", "out/a", "out/absent/below", "newline", "newline/x", "up", "../h2/a", "../absent"},
					homeUnknown: {"nowhere", "nowhere/x", "loop/x", "tofile/x", "toclosed/below"},
				} {
					for _, d := range under {
						want[d], dirs[d] = side, home+"/"+d
					}
				}
				got, err := homeSides(t.Context(), underShellBox{Sandbox: plain, argv: sh.argv}, home, dirs)
				if err != nil {
					t.Fatal(err)
				}
				for d, side := range want {
					if got[d] != side {
						t.Errorf("%q is on side %v of the home, want %v", d, got[d], side)
					}
				}
			})
		}
	}
}
