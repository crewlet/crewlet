package executor

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// savedOver saves text at path as a program does that writes a new file and moves it there: a link
// at path is a plain file from then on.
func (h *placedHome) savedOver(path, text string) {
	h.t.Helper()
	putAt(h.t, path+".new", text)
	h.do(os.Rename(path+".new", path))
}

// A CHANGE SAVED OVER THE LINK A SETTINGS FILE IS KEPT AS STAYS, in the file the link leads to, the
// path the link again and the run's own entries nowhere: beside one saved at the link's end before it,
// and whether the run ended or was killed.
//
// Mutation, red: read the link's end alone.
func TestAChangeSavedOverALinkStays(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"a link", "a link to a link", "a link in a linked directory"} {
		for _, cleared := range []bool{false, true} {
			t.Run(layout+map[bool]string{true: ", killed"}[cleared], func(t *testing.T) {
				t.Parallel()
				underEveryShell(t, func(t *testing.T, argv []string) {
					h, launch, back := launchedHome(t, argv, layout)
					h.launches(launch)
					h.savedOver(h.live, h.own+"mine\n"+runsLine)
					h.own += "mine\n"
					code, said := h.runs(map[bool]string{true: "che=1 chl=1; "}[cleared] + back)
					if code != 0 || len(h.kept()) != 0 {
						t.Errorf("the put-back exited %d saying %q, and kept %q, want nothing set aside", code, said, h.kept())
					}
					h.backAsItWas()
				})
			})
		}
	}
}

// WITH OTHER RUNS AT THE FILE A CHANGE SAVED OVER A LINK TO IT STAYS TOO, whichever of them ends first,
// beside one saved over another link to that file, one saved where they lead, and a run that starts in
// between: every path is its link again, the file has it all, and no run's entries or records are left.
//
// Mutations, each red: leave the link to the last run at the file, whatever path that came by; make it
// again while another run is at the same path; hold the text to what a launch by another path wrote.
func TestAChangeSavedOverALinkStaysBesideOtherRuns(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		paths [3]string // each run's own way to the file, the third, where there is one, starting once one ended
		ends  [2]int    // of the first two
	}{
		"two links, the first ends first":  {[3]string{"one", "two", "one"}, [2]int{0, 1}},
		"two links, the second ends first": {[3]string{"one", "two", "two"}, [2]int{1, 0}},
		"one link, the first ends first":   {[3]string{"one", "one"}, [2]int{0, 1}},
		"one link, the second ends first":  {[3]string{"one", "one"}, [2]int{1, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				h := &placedHome{t: t, argv: argv, root: root}
				end := root + "/elsewhere/tool.json"
				putAt(t, end, "own\n")
				for _, path := range []string{"one", "two"} {
					linkTo(t, "../elsewhere/tool.json", root+"/"+path+"/settings.json")
				}
				writeHostProgram(t, root+"/helper", []byte(linesHelper), 0o700)
				run := func(i int) homeSettings {
					box := []string{"first", "second", "third"}[i]
					return homeSettings{harness: "muse-code", live: root + "/" + c.paths[i] + "/settings.json", held: root + "/" + box + "/held.json",
						helper: root + "/helper", home: root + "/" + c.paths[i], box: box}
				}
				must := func(cmd string) {
					t.Helper()
					if code, said := h.runs(cmd); code != 0 {
						t.Fatalf("it exited %d saying %q", code, said)
					}
				}
				starts := func(i int) {
					t.Helper()
					s := run(i)
					must(holdHomeShell(s.live, s.held, s.box, s.settle()))
					p := Paths{Home: root + "/" + s.box + "/box", Box: s.box}
					putAt(t, p.LaunchedSettings(), readAt(s.held)+"run "+s.box+"\n")
					must(launchedStands(s, p) + "ownhome")
				}
				want := "own\n"
				adds := func(at, line string, save func(string, string)) {
					t.Helper()
					save(at, readAt(at)+line+"\n")
					want += line + "\n"
				}
				starts(0)
				starts(1)
				adds(run(0).live, "by the first's", h.savedOver)
				if c.paths[1] != c.paths[0] {
					adds(run(1).live, "by the second's", h.savedOver)
				}
				adds(end, "where they lead", func(at, text string) { putAt(t, at, text) })
				must(run(c.ends[0]).putBack())
				if c.paths[2] != "" {
					starts(2)
				}
				must(run(c.ends[1]).putBack())
				if c.paths[2] != "" {
					must(run(2).putBack())
				}
				lines := func(text string) string {
					all := strings.Split(text, "\n")
					slices.Sort(all)
					return strings.Join(all, "\n")
				}
				if got := readAt(end); lines(got) != lines(want) {
					t.Errorf("the file reads %q, want the lines of %q", got, want)
				}
				for _, at := range []string{root + "/one/settings.json", root + "/two/settings.json", end} {
					if to, _ := os.Readlink(at); at != end && to != "../elsewhere/tool.json" {
						t.Errorf("%s leads to %q and reads %q, want it the link again", at, to, readAt(at))
					}
					if beside, _ := filepath.Glob(at + ".*"); len(beside) != 0 {
						t.Errorf("still there after every end: %q", beside)
					}
				}
			})
		})
	}
}
