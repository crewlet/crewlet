package executor

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/shellword"
)

// WHAT A HOLD MOVES OUT OF ITS PATH IS THERE AFTER A KILL, at the path or beside it by a name that
// is said: a link somebody put there at any step of the hold, which was killed before it had
// looked at what it moved.
//
// Mutation, red: move it to a name the next take of the lock sweeps.
func TestALinkAHoldMovedAsideOutlastsAKill(t *testing.T) {
	t.Parallel()
	for _, shell := range []string{"dash", "mksh"} {
		t.Run(shell, func(t *testing.T) {
			t.Parallel()
			moved := 0
			for n := 1; ; n++ {
				h := newPlacedHome(t, []string{shell}, "a link leading nowhere")
				since := h.theirs + "/gone.json"
				h.over(true)
				steps := h.stepsPast(holdHomeShell(h.live, h.held, "box", ""), n,
					"ln -s "+shellword.Quote(since)+" "+h.live+".new && mv -fT "+h.live+".new "+h.live)
				if len(steps) == 0 {
					break
				}
				for _, step := range steps {
					if to, _ := os.Readlink(step.tree + strings.TrimPrefix(h.live, h.root)); step.n == n || to == since {
						continue
					}
					moved++
					h.do(os.RemoveAll(h.root))
					h.do(os.Rename(step.tree, h.root))
					said := step.said + h.over(true)
					if !strings.Contains(said, since) && len(h.linksTo(since)) == 0 {
						t.Errorf("put there as program %d started and killed as program %d, %s, did: the link is gone and nothing says so: %q",
							n, step.n, step.program, said)
					}
					break // a kill later finds it as this one does
				}
			}
			if moved == 0 {
				t.Error("no step had the link moved away")
			}
		})
	}
}

// linksTo is every link below the home's root that says to.
func (h *placedHome) linksTo(to string) (at []string) {
	h.t.Helper()
	h.do(filepath.WalkDir(h.root, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type()&os.ModeSymlink != 0 {
			if got, _ := os.Readlink(path); got == to {
				at = append(at, path)
			}
		}
		return err
	}))
	return at
}

// A LINK LEADING NOWHERE THAT A FILE TOOK THE PLACE OF IS SAID TO BE GONE, the file made there once
// the hold had taken the link away.
//
// Mutation, red: say nothing.
func TestALinkAFileTookThePlaceOfIsSaid(t *testing.T) {
	t.Parallel()
	underEveryShell(t, func(t *testing.T, argv []string) {
		gone := 0
		for n, steps := 1, 1; n <= steps; n++ {
			h := newPlacedHome(t, argv, "a link leading nowhere")
			h.over(true)
			codes, said, started := whileAt(t, h.argv, n, holdHomeShell(h.live, h.held, "box", ""),
				"[ -e "+h.live+" ] || [ -L "+h.live+" ] || echo since > "+h.live, false)
			if steps = started; n > steps {
				break
			}
			if codes[0] != 0 {
				t.Fatalf("a file made as program %d of %d started, the hold exited %d saying %q", n, steps, codes[0], said[0])
			}
			all := said[0] + h.over(false)
			if to, _ := os.Readlink(h.live); to == h.link {
				continue
			}
			gone++
			if !strings.Contains(all, h.live+" was a link to "+h.link+" before the run") {
				t.Errorf("a file made as program %d of %d started: the link is gone and nothing says so: %q", n, steps, all)
			}
		}
		if gone == 0 {
			t.Error("no step had the link gone")
		}
	})
}

// A FILE SAVED JUST AS A PUT-BACK HAS WRITTEN IT KEEPS ITS MODE AND ITS TIME, one written where it
// stood and one made where the file system takes no hard link: what the put-back gives it past
// that is the copy's. Behind its last look, before the two programs that give them, it is past help.
//
// Mutation, red: give them without looking again.
func TestASaveOverAFileJustPutBackKeepsItsModeAndTime(t *testing.T) {
	t.Parallel()
	const saved, pastHelp = "saved just now\n", 2
	for name, gone := range map[string]bool{"written": false, "written, closed to others": false, "made": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			underEveryShell(t, func(t *testing.T, argv []string) {
				met, lost := 0, []int{}
				for n, steps := 1, 1; n <= steps; n++ {
					h := newPlacedHome(t, argv, "a file")
					back := h.putBack(true)
					if gone {
						h.do(os.Remove(h.live))
						back = noHardLinks + back
					}
					// Closed to others, it has the mode the put-back gives a file while it writes it, and is not that file.
					mode := os.FileMode(0o640)
					if strings.HasSuffix(name, "to others") {
						mode = 0o600
						h.do(os.Chmod(h.live, 0o640))
						h.do(os.Chmod(h.holds+heldShared, 0o644))
					}
					putAt(t, h.root+"/own", h.own)
					h.aged()
					copied, err := os.Stat(h.holds + heldShared)
					h.do(err)
					var codes [2]int
					var said [2]string
					codes, said, steps = whileAt(t, h.argv, n, back, "if [ -s "+h.live+" ] && cmp -s "+h.live+" "+h.root+"/own; then echo '"+
						strings.TrimSpace(saved)+"' > "+h.live+".new && chmod "+strconv.FormatInt(int64(mode), 8)+" "+h.live+".new && mv -f "+h.live+".new "+h.live+"; fi", false)
					if n > steps {
						break
					}
					if codes[0] != 0 {
						t.Fatalf("saved as program %d of %d started, the put-back exited %d saying %q", n, steps, codes[0], said[0])
					}
					if readAt(h.live) != saved {
						continue
					}
					met++
					is, err := os.Stat(h.live)
					h.do(err)
					if is.Mode().Perm() != mode || is.ModTime().Equal(copied.ModTime()) {
						lost = append(lost, n)
					}
				}
				if t.Logf("%d saves stood, %d of them with the old mode or time", met, len(lost)); met == 0 || len(lost) > pastHelp {
					t.Errorf("those at programs %v have the old mode or time, want that at %d at most", lost, pastHelp)
				}
			})
		})
	}
}
