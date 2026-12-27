package settingsfile_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// was is what a file held before a change that makes it is.
const was, is = "# Ours.\nnode:\n  id: a\n", "# Ours.\nnode:\n  id: a\n  max_concurrent: 3\n"

// byAda is who asked for a change, and what it moves.
func byAda() settingsfile.Asked {
	return settingsfile.Asked{By: "ada", ByKind: iam.ActorHuman, OperatorID: "session:1",
		At: time.Date(2031, 4, 2, 3, 4, 5, 0, time.UTC), Settings: []string{"node.max_concurrent"}, NeedsKeeping: true}
}

// changing is a settings file that held was, in a folder of its own, and that its node's process changed to is.
func changing(t *testing.T) (at string, file *settingsfile.File) {
	t.Helper()
	at = filepath.Join(t.TempDir(), "crewlet.yaml")
	write(t, at, was)
	if err := os.Chmod(at, 0o640); err != nil {
		t.Fatal(err)
	}
	file = settingsAt(t, filepath.Dir(at), "crewlet.yaml")
	if err := file.Hold(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	if err := file.Make("a", []byte(was), []byte(is), byAda()); err != nil {
		t.Fatal(err)
	}
	return at, file
}

// follows is the next process of node a that goes by the file at path, once the one that had it as last ended: an
// engine by [settingsfile.File.Begin], and what stands in for one by [settingsfile.File.Settle].
func follows(t *testing.T, last *settingsfile.File, at string,
	as func(*settingsfile.File, string) (*settingsfile.File, *settingsfile.Change, error),
) (*settingsfile.File, *settingsfile.Change) {
	t.Helper()
	next, change := followsOne(t, last, at, as)
	if change != nil && !reflect.DeepEqual(change.Asked, byAda()) {
		t.Errorf("the change is known as %+v, want %+v", change.Asked, byAda())
	}
	return next, change
}

// followsOne is [follows] for a change that anybody asked for.
func followsOne(t *testing.T, last *settingsfile.File, at string,
	as func(*settingsfile.File, string) (*settingsfile.File, *settingsfile.Change, error),
) (*settingsfile.File, *settingsfile.Change) {
	t.Helper()
	last.Release()
	file, err := settingsfile.Read(at)
	if err != nil {
		t.Fatal(err)
	}
	if err = file.Hold(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	next, change, err := as(file, "a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(next.Release)
	return next, change
}

// lies is what is in the folder of the file at path, which holds text, as open as it was before.
func lies(t *testing.T, at, text string, beside ...string) {
	t.Helper()
	held, err := os.ReadFile(at)
	if err != nil || string(held) != text {
		t.Errorf("the file holds %q (%v), want %q", held, err, text)
	}
	if as, err := os.Stat(at); err != nil || as.Mode().Perm() != 0o640 {
		t.Errorf("the file is %v (%v), want it as open as it was", as.Mode(), err)
	}
	entries, err := os.ReadDir(filepath.Dir(at))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if of, ok := strings.CutPrefix(entry.Name(), ".crewlet.yaml@a"); ok && of != ".lock" {
			names = append(names, of)
		}
	}
	slices.Sort(beside)
	if !slices.Equal(names, beside) {
		t.Errorf("beside the file lie %q, want %q", names, beside)
	}
}

// became is what the file says of node a's last change.
func became(t *testing.T, file *settingsfile.File, state settingsfile.ChangeState, why string) {
	t.Helper()
	switch change, err := file.Change("a"); {
	case err != nil || change == nil:
		t.Errorf("knows of the change %+v (%v), want one that is %s", change, err, state)
	case change.State != state || !strings.HasPrefix(change.Why, why) || (why == "") != (change.Why == "") ||
		change.SettledAt.IsZero() == state.Settled():
		t.Errorf("the change is %s because of %q since %s, want %s because of %q", change.State, change.Why,
			change.SettledAt, state, why)
	}
}

// A CHANGE STAYS ONCE AN ENGINE OF THE NODE IS AT WORK WITH IT, and until then what the file held before lies beside
// it, open to nobody else. Once it is settled nothing is left there but what is known of it, and nothing is to
// become of it at any later start.
//
// Mutations: keep the old text once the change is settled, or in a file that others may read; forget what became of
// it; settle it as it is made, or as an engine is started with it.
func TestAChangeStaysOnceTheNodeIsAtWorkWithIt(t *testing.T) {
	t.Parallel()
	at, file := changing(t)
	became(t, file, settingsfile.ChangeUntried, "")
	lies(t, at, is, ".before", ".change")
	if old, err := os.Stat(filepath.Join(filepath.Dir(at), ".crewlet.yaml@a.before")); err != nil || old.Mode().Perm() != 0o640 {
		t.Errorf("the old text is %v (%v), want it as open as the file", old.Mode(), err)
	}

	engine, tries := follows(t, file, at, (*settingsfile.File).Begin)
	if tries == nil || tries.State != settingsfile.ChangeTrying || string(engine.Text()) != is {
		t.Fatalf("an engine starts with %q and tries %+v, want the change", engine.Text(), tries)
	}
	became(t, engine, settingsfile.ChangeTrying, "")
	lies(t, at, is, ".before-tried", ".change")
	if before, err := engine.Proven("a"); err != nil || string(before.Text()) != was || before.Path() != at {
		t.Errorf("the node got to work with %q at %s last (%v), want what the file held before", before.Text(), before.Path(), err)
	}

	if err := engine.Kept("a"); err != nil {
		t.Fatal(err)
	}
	became(t, engine, settingsfile.ChangeKept, "")
	lies(t, at, is, ".change")
	if now, err := engine.Proven("a"); err != nil || now != engine {
		t.Errorf("the node got to work with %q last (%v), want what the file holds", now.Text(), err)
	}
	for range 2 {
		var change *settingsfile.Change
		if engine, change = follows(t, engine, at, (*settingsfile.File).Begin); change != nil || string(engine.Text()) != is {
			t.Errorf("a later engine starts with %q and finds %+v, want the file and nothing to do", engine.Text(), change)
		}
	}
	became(t, engine, settingsfile.ChangeKept, "")
}

// A CHANGE THAT THE NODE DIDN'T GET TO WORK WITH IS TAKEN BACK by whichever process of the node comes next, which
// goes by what the file held before and says why. HOWEVER THE ENGINE ENDED THAT TRIED IT: one that was killed has
// said nothing.
//
// Mutations: have a second engine try it; take it back once and forget it; give back the text and not who may read
// it; lose the reason, or the whole of a long one's bound.
func TestAChangeTheNodeDidNotGetToWorkWithIsTakenBack(t *testing.T) {
	t.Parallel()
	const silent = "its process ended while it tried that"
	for name, tc := range map[string]struct {
		as        func(*settingsfile.File, string) (*settingsfile.File, *settingsfile.Change, error)
		said, why string
	}{
		"by the next engine":           {as: (*settingsfile.File).Begin, said: "port 8000 is taken", why: "port 8000 is taken"},
		"by the next one after a kill": {as: (*settingsfile.File).Begin, why: silent},
		"by what stands in for one":    {as: (*settingsfile.File).Settle, said: "port 8000 is taken", why: "port 8000 is taken"},
		"after an error at length": {as: (*settingsfile.File).Begin, said: strings.Repeat("no ", 1000),
			why: strings.Repeat("no ", 300)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, file := changing(t)
			engine, _ := follows(t, file, at, (*settingsfile.File).Begin)
			if tc.said != "" {
				if err := engine.Failed("a", tc.said); err != nil {
					t.Fatal(err)
				}
			}
			next, back := follows(t, engine, at, tc.as)
			if back == nil || back.State != settingsfile.ChangePutBack || !strings.HasPrefix(back.Why, tc.why) ||
				len(back.Why) > 1<<10 || string(next.Text()) != was {
				t.Errorf("the next process goes by %q and says %+v, want the old text, because of %q", next.Text(), back, tc.why)
			}
			lies(t, at, was, ".change")
			became(t, next, settingsfile.ChangePutBack, tc.why)
			if after, change := follows(t, next, at, tc.as); change != nil || string(after.Text()) != was {
				t.Errorf("the one after it goes by %q and finds %+v, want the old text and nothing to do", after.Text(), change)
			}
		})
	}
}

// A CHANGE THAT SOMEBODY HAS TO HAVE THE NODE KEEP SAYS BY WHEN, for as long as it is tried and by the process that tries it:
// nothing else counts that time.
//
// Mutations: go on saying it of a change that is kept; say it in the zone of the machine; write it down for others to read.
func TestAChangeSaysByWhenItHasToBeKept(t *testing.T) {
	t.Parallel()
	at, file := changing(t)
	engine, _ := follows(t, file, at, (*settingsfile.File).Begin)
	saysBy := func(file *settingsfile.File, want time.Time) {
		t.Helper()
		change, err := file.Change("a")
		if err != nil || change == nil {
			t.Fatalf("knows of the change %+v (%v)", change, err)
		}
		if !change.KeepBy.Equal(want) || change.KeepBy.Location() != time.UTC {
			t.Errorf("a change that is %s is to be kept by %v, want %v", change.State, change.KeepBy, want)
		}
	}
	saysBy(engine, time.Time{})
	by := byAda().At.Add(10 * time.Minute)
	engine.AwaitsKeeping(by.In(time.FixedZone("theirs", 3600)))
	saysBy(engine, by)
	another, err := settingsfile.Read(at)
	if err != nil {
		t.Fatal(err)
	}
	saysBy(another, time.Time{})
	if err = engine.Kept("a"); err != nil {
		t.Fatal(err)
	}
	saysBy(engine, time.Time{})
}

// WHAT STANDS IN FOR AN ENGINE TRIES NOTHING: a change that no engine was started with is still untried after it.
//
// Mutation: have it begin the trial.
func TestWhatStandsInForAnEngineTriesNothing(t *testing.T) {
	t.Parallel()
	at, file := changing(t)
	standIn, change := follows(t, file, at, (*settingsfile.File).Settle)
	if before, err := standIn.Proven("a"); change != nil || err != nil || string(before.Text()) != was {
		t.Errorf("it finds %+v and goes by %q (%v), want nothing to do, and the old text", change, before.Text(), err)
	}
	lies(t, at, is, ".before", ".change")
	became(t, standIn, settingsfile.ChangeUntried, "")
	if _, tries := follows(t, standIn, at, (*settingsfile.File).Begin); tries == nil || tries.State != settingsfile.ChangeTrying {
		t.Errorf("the engine after it tries %+v, want the change", tries)
	}
}

// NOTHING IS PUT BACK OVER WHAT SOMEBODY WROTE THEMSELVES, before an engine was started with the change or while one
// tried it, whether that one got to work or not.
//
// Mutation: put the old text back whatever the file holds; count what the file holds then as the change.
func TestAnEditIsNeverWrittenOver(t *testing.T) {
	t.Parallel()
	const theirs = "node:\n  id: a\n  max_concurrent: 7\n"
	edit := func(t *testing.T, at string) {
		t.Helper()
		if err := os.WriteFile(at, []byte(theirs), 0o600); err != nil { // Which leaves the file as open as it is.
			t.Fatal(err)
		}
	}
	for name, settle := range map[string]func(t *testing.T, at string, file *settingsfile.File) *settingsfile.File{
		"before it is tried": func(t *testing.T, at string, file *settingsfile.File) *settingsfile.File {
			edit(t, at)
			next, _ := follows(t, file, at, (*settingsfile.File).Begin)
			return next
		},
		"while it is tried": func(t *testing.T, at string, file *settingsfile.File) *settingsfile.File {
			engine, _ := follows(t, file, at, (*settingsfile.File).Begin)
			edit(t, at)
			next, _ := follows(t, engine, at, (*settingsfile.File).Begin)
			return next
		},
		"while the engine gets to work": func(t *testing.T, at string, file *settingsfile.File) *settingsfile.File {
			engine, _ := follows(t, file, at, (*settingsfile.File).Begin)
			edit(t, at)
			if err := engine.Kept("a"); err != nil {
				t.Fatal(err)
			}
			next, _ := follows(t, engine, at, (*settingsfile.File).Begin)
			return next
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, file := changing(t)
			next := settle(t, at, file)
			if string(next.Text()) != theirs {
				t.Errorf("the next engine goes by %q, want what they wrote", next.Text())
			}
			lies(t, at, theirs, ".change")
			became(t, next, settingsfile.ChangeOverwritten, "")
		})
	}
}

// WHEREVER A PROCESS IS KILLED, the next one knows how far it had got, and goes by the one text or the other whole.
//
// Mutations: believe what the record says over what lies there; leave the old text of a change that was never made.
func TestAProcessMayBeKilledAnywhere(t *testing.T) {
	t.Parallel()
	const gone = "the process that was to change the file ended before it did"
	rename := func(t *testing.T, from, to string) {
		t.Helper()
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		// cut makes of a change that was made what a process leaves there that was killed at that point.
		cut   func(t *testing.T, at, beside string)
		text  string
		state settingsfile.ChangeState
		why   string
	}{
		"before the file is replaced": {cut: func(t *testing.T, at, beside string) {
			rename(t, at, beside+".next")
			copyOf(t, beside+".before", at)
		}, text: was, state: settingsfile.ChangePutBack, why: gone},
		"after an engine got to work": {cut: func(t *testing.T, _, beside string) {
			if err := os.Remove(beside + ".before"); err != nil {
				t.Fatal(err)
			}
		}, text: is, state: settingsfile.ChangeKept},
		"after the old text is back": {cut: func(t *testing.T, at, beside string) {
			rename(t, beside+".before", at)
		}, text: was, state: settingsfile.ChangePutBack},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, file := changing(t)
			tc.cut(t, at, filepath.Join(filepath.Dir(at), ".crewlet.yaml@a"))
			next, change := follows(t, file, at, (*settingsfile.File).Begin)
			if change == nil || change.State != tc.state || string(next.Text()) != tc.text {
				t.Errorf("the next engine goes by %q and settles %+v, want %q and %s", next.Text(), change, tc.text, tc.state)
			}
			lies(t, at, tc.text, ".change")
			became(t, next, tc.state, tc.why)
		})
	}
	t.Run("before anything is known of the change", func(t *testing.T) {
		t.Parallel()
		at, file := changing(t)
		beside := filepath.Join(filepath.Dir(at), ".crewlet.yaml@a")
		rename(t, at, beside+".next")
		copyOf(t, beside+".before", at)
		if err := os.Remove(beside + ".change"); err != nil {
			t.Fatal(err)
		}
		if next, change := follows(t, file, at, (*settingsfile.File).Begin); change != nil || string(next.Text()) != was {
			t.Errorf("the next engine goes by %q and settles %+v, want the old text and nothing", next.Text(), change)
		}
		lies(t, at, was)
	})
}

// copyOf makes to a second file that is as from is.
func copyOf(t *testing.T, from, to string) {
	t.Helper()
	text, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	as, err := os.Stat(from)
	if err != nil {
		t.Fatal(err)
	}
	if err = errors.Join(os.WriteFile(to, text, 0o600), os.Chmod(to, as.Mode().Perm())); err != nil {
		t.Fatal(err)
	}
}

// third is what somebody makes of is.
const third = "# Ours.\nnode:\n  id: a\n  max_concurrent: 5\n"

// A CHANGE THAT ISN'T MADE LEAVES EVERYTHING AS IT WAS, what is known of the one before it included: one of a text that
// somebody has edited since, one that comes while the one before it is tried, one that something can't be kept of, and
// one of what is no file.
//
// Mutations: replace the file before all of it is kept; forget the change before; write over the edit.
func TestAChangeThatIsNotMadeLeavesEverythingAsItWas(t *testing.T) {
	t.Parallel()
	settled := func(t *testing.T) (string, *settingsfile.File) {
		t.Helper()
		at, file := changing(t)
		engine, _ := follows(t, file, at, (*settingsfile.File).Begin)
		if err := engine.Kept("a"); err != nil {
			t.Fatal(err)
		}
		return at, engine
	}
	t.Run("edited since", func(t *testing.T) {
		t.Parallel()
		at, file := settled(t)
		if err := os.WriteFile(at, []byte(was), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := file.Make("a", []byte(is), []byte(third), byAda()); !errors.Is(err, settingsfile.ErrEdited) {
			t.Errorf("made = %v, want that it was edited", err)
		}
		lies(t, at, was, ".change")
		became(t, file, settingsfile.ChangeKept, "")
	})
	t.Run("while the one before is tried", func(t *testing.T) {
		t.Parallel()
		at, file := changing(t)
		engine, _ := follows(t, file, at, (*settingsfile.File).Begin)
		if err := engine.Make("a", []byte(is), []byte(third), byAda()); !errors.Is(err, settingsfile.ErrTrying) {
			t.Errorf("made = %v, want it to wait", err)
		}
		lies(t, at, is, ".before-tried", ".change")
		became(t, engine, settingsfile.ChangeTrying, "")
	})
	// Each place that something has to be written to first: the new text, the old one, and what is known of the change.
	for _, taken := range []string{".next", ".before", ".change-next"} {
		t.Run("nowhere for "+taken, func(t *testing.T) {
			t.Parallel()
			at, file := settled(t)
			theirs := filepath.Join(filepath.Dir(at), ".crewlet.yaml@a"+taken)
			if err := os.MkdirAll(filepath.Join(theirs, "theirs"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := file.Make("a", []byte(is), []byte(third), byAda()); err == nil {
				t.Error("made")
			}
			lies(t, at, is, taken, ".change")
			if err := os.RemoveAll(theirs); err != nil {
				t.Fatal(err)
			}
			became(t, file, settingsfile.ChangeKept, "")
		})
	}
	t.Run("no file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		at := filepath.Join(dir, "crewlet.yaml")
		if err := os.Symlink(os.DevNull, at); err != nil {
			t.Fatal(err)
		}
		file := settingsAt(t, dir, "crewlet.yaml")
		if _, ok := errors.AsType[*settingsfile.Fixed](file.Make("a", nil, []byte(third), byAda())); !ok {
			t.Error("made of what is no file")
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
			t.Errorf("it leaves %v there (%v)", entries, err)
		}
	})
}

// A TEXT IS LOOKED AT WHERE THE FILE IS, as open as that is, and nothing of it stays: not after a look that fails, nor of a
// process that was killed in the middle of one. Of two at once each sees its own.
//
// Mutations: let anybody read it; leave it there; keep to itself what the look found; trip over one that a kill left there;
// have two look at once.
func TestATextIsLookedAtBesideTheFile(t *testing.T) {
	t.Parallel()
	at := filepath.Join(t.TempDir(), "crewlet.yaml")
	write(t, at, was)
	if err := os.Chmod(at, 0o640); err != nil {
		t.Fatal(err)
	}
	file := settingsAt(t, filepath.Dir(at), "crewlet.yaml")
	if err := file.Hold(t.Context(), "a"); err != nil {
		t.Fatal(err)
	}
	killed := filepath.Join(filepath.Dir(at), ".crewlet.yaml@a.check")
	write(t, killed, third)
	found := errors.New("no such key")
	if err := file.Staged("a", []byte(is), func(path string) error {
		as, err := os.Stat(path)
		if held, unread := os.ReadFile(path); err != nil || unread != nil || string(held) != is || as.Mode().Perm() != 0o640 ||
			filepath.Dir(path) != filepath.Dir(at) {
			t.Errorf("what is to be looked at is %s, %v (%v), and holds %q (%v)", path, as, err, held, unread)
		}
		return found
	}); !errors.Is(err, found) {
		t.Errorf("the look comes to %v, want what it found", err)
	}
	lies(t, at, was)

	var looks sync.WaitGroup
	for i := range 8 {
		looks.Go(func() {
			own := strings.Repeat("#", i+1) + "\n"
			for range 10 {
				if err := file.Staged("a", []byte(own), func(path string) error {
					if held, err := os.ReadFile(path); string(held) != own {
						t.Errorf("a look at %q sees %q (%v)", own, held, err)
					}
					return nil
				}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	looks.Wait()
	lies(t, at, was)

	write(t, killed, third)
	follows(t, file, at, (*settingsfile.File).Begin)
	lies(t, at, was)
}

// A CHANGE THAT NO ENGINE WAS STARTED WITH YET CAN BE CHANGED AGAIN, and stays one, as it was asked for last: where the
// node doesn't get to work with it, the file holds again what it held before the first. WHEREVER A PROCESS IS KILLED THAT
// CHANGES IT AGAIN, and where something keeps it from that, the first one is still untried.
//
// Mutations: put back what the first change made of the file; have the second wait for the first; know it by who asked
// first; take what the first one made for somebody's edit; drop the old text where the second isn't made.
func TestAChangeThatWasNotTriedCanBeChangedAgain(t *testing.T) {
	t.Parallel()
	byGrace := byAda()
	byGrace.By, byGrace.Settings = "grace", []string{"logging.level", "node.max_concurrent"}
	again := func(t *testing.T) (string, *settingsfile.File) {
		t.Helper()
		at, file := changing(t)
		if err := file.Make("a", []byte(is), []byte(third), byGrace); err != nil {
			t.Fatal(err)
		}
		lies(t, at, third, ".before", ".change")
		became(t, file, settingsfile.ChangeUntried, "")
		return at, file
	}
	tries := func(t *testing.T, file *settingsfile.File, at, text string, asked settingsfile.Asked) *settingsfile.File {
		t.Helper()
		engine, change := followsOne(t, file, at, (*settingsfile.File).Begin)
		if change == nil || change.State != settingsfile.ChangeTrying || !reflect.DeepEqual(change.Asked, asked) ||
			string(engine.Text()) != text {
			t.Fatalf("an engine starts with %q and tries %+v, want %q, as %s asked", engine.Text(), change, text, asked.By)
		}
		return engine
	}
	t.Run("kept", func(t *testing.T) {
		t.Parallel()
		at, file := again(t)
		engine := tries(t, file, at, third, byGrace)
		if err := engine.Kept("a"); err != nil {
			t.Fatal(err)
		}
		lies(t, at, third, ".change")
		became(t, engine, settingsfile.ChangeKept, "")
	})
	t.Run("put back", func(t *testing.T) {
		t.Parallel()
		at, file := again(t)
		next, change := followsOne(t, tries(t, file, at, third, byGrace), at, (*settingsfile.File).Begin)
		if change == nil || change.State != settingsfile.ChangePutBack || string(next.Text()) != was {
			t.Errorf("the next engine goes by %q and settles %+v, want what the file held before the first", next.Text(), change)
		}
		lies(t, at, was, ".change")
	})
	t.Run("killed before the file is replaced", func(t *testing.T) {
		t.Parallel()
		at, file := again(t)
		copyOf(t, at, filepath.Join(filepath.Dir(at), ".crewlet.yaml@a.next"))
		if err := os.WriteFile(at, []byte(is), 0o600); err != nil {
			t.Fatal(err)
		}
		if first, err := file.Change("a"); err != nil || first.State != settingsfile.ChangeUntried ||
			!reflect.DeepEqual(first.Asked, byAda()) {
			t.Errorf("the change is known as %+v (%v), want the first one, untried", first, err)
		}
		if err := tries(t, file, at, is, byAda()).Kept("a"); err != nil {
			t.Fatal(err)
		}
		lies(t, at, is, ".change")
	})
	for _, taken := range []string{".next", ".change-next"} {
		t.Run("nowhere for "+taken, func(t *testing.T) {
			t.Parallel()
			at, file := changing(t)
			theirs := filepath.Join(filepath.Dir(at), ".crewlet.yaml@a"+taken)
			if err := os.MkdirAll(filepath.Join(theirs, "theirs"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := file.Make("a", []byte(is), []byte(third), byGrace); err == nil {
				t.Error("made")
			}
			lies(t, at, is, taken, ".before", ".change")
			if err := os.RemoveAll(theirs); err != nil {
				t.Fatal(err)
			}
			became(t, file, settingsfile.ChangeUntried, "")
			tries(t, file, at, is, byAda())
		})
	}
}

// NODES THAT SHARE A FILE LEAVE EACH OTHER'S CHANGES ALONE: nobody but the node that made one tries it or takes it
// back.
//
// Mutation: name what lies beside the file without the node.
func TestAChangeIsItsOwnNodesAlone(t *testing.T) {
	t.Parallel()
	at, file := changing(t)
	another, err := settingsfile.Read(at)
	if err != nil {
		t.Fatal(err)
	}
	if err = another.Hold(t.Context(), "b"); err != nil {
		t.Fatal(err)
	}
	next, change, err := another.Begin("b")
	t.Cleanup(next.Release)
	if known, unread := next.Change("b"); change != nil || known != nil || err != nil || unread != nil {
		t.Errorf("another node settles %+v and knows %+v (%v, %v), want nothing", change, known, err, unread)
	}
	became(t, file, settingsfile.ChangeUntried, "")
	lies(t, at, is, ".before", ".change")
}

// WHERE A CHANGE CAN NEITHER BE TRIED NOR TAKEN BACK, the node goes by what the file held before, and what lies there
// waits for a start that can.
//
// Mutation: start with a change that couldn't be marked; start with one that failed.
func TestAChangeThatCannotBeSettledIsNotGoneBy(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		return // root is refused nothing in a directory
	}
	for name, tried := range map[string]bool{"untried": false, "tried": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at, file := changing(t)
			if tried {
				file, _ = follows(t, file, at, (*settingsfile.File).Begin)
			}
			file.Release()
			now, err := settingsfile.Read(at)
			if err != nil {
				t.Fatal(err)
			}
			if err = now.Hold(t.Context(), "a"); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(at)
			if err = os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			next, change, err := now.Begin("a")
			t.Cleanup(next.Release)
			if !errors.Is(err, fs.ErrPermission) || change != nil || string(next.Text()) != was {
				t.Errorf("the next engine goes by %q and settles %+v (%v), want the old text and why", next.Text(), change, err)
			}
			if others, err := next.Others("b"); err != nil || !slices.Equal(others, []string{"a"}) {
				t.Errorf("another node finds %q (%v), want this one by the file it goes by", others, err)
			}
			if err = os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			want := settingsfile.ChangeTrying
			if tried {
				want = settingsfile.ChangePutBack
			}
			if _, change = follows(t, next, at, (*settingsfile.File).Begin); change == nil || change.State != want {
				t.Errorf("a start that can settles %+v, want %s", change, want)
			}
		})
	}
}

// A RECORD THAT CAN'T BE READ IS AN ERROR, never no change: what lies beside the file is left as it is.
//
// Mutation: take a damaged record for none.
func TestADamagedRecordIsAnError(t *testing.T) {
	t.Parallel()
	at, file := changing(t)
	write(t, filepath.Join(filepath.Dir(at), ".crewlet.yaml@a.change"), "{")
	if _, change, err := file.Begin("a"); err == nil || change != nil {
		t.Errorf("begins %+v (%v), want an error", change, err)
	}
	if change, err := file.Change("a"); err == nil {
		t.Errorf("knows %+v, want an error", change)
	}
	if err := file.Make("a", []byte(is), []byte(was), byAda()); err == nil {
		t.Error("makes another one over it")
	}
	lies(t, at, is, ".before", ".change")
}
