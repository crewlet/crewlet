//go:build unix

package sandbox_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A DIRECT BOX SAYS WHICH PATHS IT WILL NOT FOLLOW, AND WHY, from every read:
// one that leads out of the box, whether or not anything is there; one whose
// links never end; and one its permissions close. Each is a refusal a retry
// meets again, told from a box that did not answer. An absent file, and a link
// to a directory inside the box, stay what they were.
//
// Mutation: leave a refusal unclassed, or class every failure, and a row here
// goes red.
func TestADirectBoxClassesThePathsItWillNotFollow(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	box, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = box.Close(t.Context()) })
	home, outside := box.Home(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(outside, "f"), []byte("x"), 0o600))
	must(os.Symlink(outside, filepath.Join(home, "out")))
	must(os.Symlink(filepath.Join(outside, "gone"), filepath.Join(home, "dangles")))
	must(os.Symlink("round", filepath.Join(home, "round")))
	must(os.Mkdir(filepath.Join(home, "closed"), 0o700))
	must(os.WriteFile(filepath.Join(home, "closed", "f"), []byte("x"), 0o600))
	must(os.Symlink("closed", filepath.Join(home, "inside")))
	must(os.WriteFile(filepath.Join(home, "locked"), []byte("x"), 0o000))

	denied := sandbox.PathDenied
	if os.Geteuid() == 0 {
		denied = "" // permissions close nothing to root, so the read succeeds.
	}
	for _, c := range []struct {
		path string
		want sandbox.PathRefusal
	}{
		{"out/f", sandbox.PathOutside}, {"dangles/f", sandbox.PathOutside}, {"round/f", sandbox.PathLoops},
		{"locked", denied}, {"absent", ""}, {"absent/f", ""}, {"inside/f", ""},
	} {
		path := home + "/" + c.path
		for name, read := range map[string]func() error{
			"ReadFile": func() error { _, err := box.ReadFile(t.Context(), path); return err },
			"ReadTail": func() error { _, err := box.ReadTail(t.Context(), path, 1); return err },
			"OpenFile": func() error {
				r, err := box.OpenFile(t.Context(), path)
				if err == nil {
					_ = r.Close()
				}
				return err
			},
			"OpenWhole": func() error {
				r, _, err := box.OpenWhole(t.Context(), path)
				if err == nil {
					_ = r.Close()
				}
				return err
			},
			"OpenRange": func() error {
				r, _, err := box.OpenRange(t.Context(), path, 0, 1)
				if err == nil {
					_ = r.Close()
				}
				return err
			},
		} {
			err := read()
			var refused *sandbox.PathRefusedError
			switch got := errors.As(err, &refused); {
			case c.want == "" && err != nil:
				t.Errorf("%s of %s: %v, want no error", name, c.path, err)
			case c.want != "" && (!got || refused.Refusal != c.want):
				t.Errorf("%s of %s: %v, want a path refused as %q", name, c.path, err, c.want)
			case got && (!refused.Refusal.Valid() || !strings.HasSuffix(refused.Reason(), "so it was not read")):
				t.Errorf("%s of %s: refused as %q, because it %s", name, c.path, refused.Refusal, refused.Reason())
			}
		}
	}
}
