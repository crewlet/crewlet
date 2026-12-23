package executor

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
				got, err := homeSides(t.Context(), underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}, home, dirs)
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

// A DIRECTORY MADE BEHIND A LINK THAT STAYS IN THE HOME IS WRITTEN BY WHERE IT
// REALLY LIES, under every shell a box may have, however many there are, and one
// that lies elsewhere fails them all: a write there would follow the link.
//
// Mutations, each red: answer each as it is spelled; answer one outside; ask of
// the first command's directories alone.
func TestADirectoryIsMadeWhereItsLinkLeads(t *testing.T) {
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
				put(t, stands, "real/a", "")
				beyond := t.TempDir()
				for at, to := range map[string]string{"absolute": filepath.Join(stands, "real"), "relative": "real", "out": beyond} {
					link(t, to, filepath.Join(stands, at))
				}
				want := map[string]string{home: home, home + "/plain/x": home + "/plain/x", home + "/new\nline\n": home + "/new\nline\n",
					home + "/absolute/x/y": home + "/real/x/y", home + "/relative/z": home + "/real/z"}
				for i := range 1200 { // past what one command holds
					dir := home + "/absolute/" + strings.Repeat("d", 100) + strconv.Itoa(i)
					want[dir] = strings.Replace(dir, "/absolute/", "/real/", 1)
				}
				got, err := makeInHome(t.Context(), underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}, home, slices.Sorted(maps.Keys(want)))
				if err != nil {
					t.Fatal(err)
				}
				for dir, at := range want {
					if fi, err := os.Stat(dir); got[dir] != at || err != nil || !fi.IsDir() {
						t.Fatalf("%q is written at %q, want %q (made: %v)", dir, got[dir], at, err)
					}
				}
				got, err = makeInHome(t.Context(), underShellBox{homeBox: asHomeBox(plain), argv: sh.argv}, home, []string{home + "/out/x", home + "/plain/x"})
				if err == nil || !strings.Contains(err.Error(), home+"/out/x") {
					t.Errorf("a directory outside the home is written at %q (%v), want it refused by name", got, err)
				}
			})
		}
	}
}
