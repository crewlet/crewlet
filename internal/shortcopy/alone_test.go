package shortcopy

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
)

// startedAlone is a member that kept the set of a whole copy of S, whose server then dropped the first of its two blocks, and that
// starts alone at noon.
func startedAlone(t *testing.T) (m *mender, own map[string]streamCopy, storeDir string) {
	t.Helper()
	m, own, storeDir, msgs := wholeSince(t, nil)
	gapOf(t, storeDir, noon, "2.blk")
	if err := os.Remove(filepath.Join(msgs, "1.blk")); err != nil {
		t.Fatal(err)
	}
	if err := BeforeStartAlone(storeDir, noon); err != nil {
		t.Fatal(err)
	}
	return m, own, storeDir
}

// looksFrom has a node that runs alone at storeDir begin to look at now.
func looksFrom(t *testing.T, storeDir string, now time.Time) *mender {
	t.Helper()
	m := newMender(&Watch{storeDir: storeDir, record: newRecord("")})
	m.w.LeaveFree(func() (int64, error) { return 0, nil })
	if !m.looksAlone(t.Context(), now) {
		t.Fatalf("premise: at %s there is nothing left to look after", now)
	}
	return m
}

// keptOf is what is in the set of S and in what was set aside, by the block and what it holds.
func keptOf(t *testing.T, storeDir string) []string {
	t.Helper()
	var out []string
	files, err := filepath.Glob(filepath.Join(storeDir, lastwhole.Dir, "S", blocksDir, "*.blk"))
	asides, unread := filepath.Glob(filepath.Join(storeDir, AsideDir, "S", "*", blocksDir, "*.blk"))
	if err = errors.Join(err, unread); err != nil {
		t.Fatal(err)
	}
	for _, file := range slices.Concat(files, asides) {
		body, err := os.ReadFile(file) //nolint:gosec // the test's own directory
		if err != nil {
			t.Fatal(err)
		}
		within, _ := filepath.Rel(storeDir, file)
		out = append(out, within[:len("last")]+" "+filepath.Base(file)+" "+string(body))
	}
	slices.Sort(out)
	return out
}

// A NODE THAT STARTS ALONE KEEPS WHAT IT HAD OF WHOLE COPIES: whoever starts it so since the others are lost, or by a slip in its
// settings, finds there alone what they had its broker drop. That is so of a file that the broker has still, whose messages it may
// have dropped, and whatever it writes behind them from now on isn't in them.
//
// Mutation: remove it at the start; keep what the server has no file of alone; leave the last file a link; or say nothing of it.
func TestANodeAloneKeepsWhatItHadOfWholeCopies(t *testing.T) {
	t.Parallel()
	_, _, storeDir := startedAlone(t)
	last, err := os.OpenFile(filepath.Join(blocksAt(storeDir)("S"), "2.blk"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = last.WriteString(" and more"); errors.Join(err, last.Close()) != nil {
		t.Fatal(err)
	}
	m := looksFrom(t, storeDir, noon)
	if got, want := keptOf(t, storeDir), []string{"last 1.blk one", "last 2.blk two", "set- 2.blk two"}; !slices.Equal(got, want) {
		t.Errorf("after its start alone it keeps %q, want %q", got, want)
	}
	bytes, err := KeptBeside(storeDir)
	if kept := m.w.Kept(); err != nil || kept.Streams != 1 || kept.Bytes != bytes || bytes == 0 || len(kept.Dirs) != 2 || !kept.Goes.Equal(noon.Add(keepFor)) {
		t.Errorf("it says that it keeps %+v, and a start counts %d bytes (%v), want as many of one stream, for three days", kept, bytes, err)
	}
}

// AND LETS GO OF IT AFTER THREE DAYS, from its first start alone: one that starts again soon goes on counting. Nobody looks for
// anything while it is down for long, so then they begin anew, and so they do for a clock that was set.
//
// Mutation: count from the last start; never remove it; go by the date alone; or leave what is set aside.
func TestWhatANodeAloneKeepsGoesAfterThreeDays(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		starts, from time.Duration // Its second start, and what the three days count from then.
	}{
		"starts again soon":      {starts: 30 * time.Minute},
		"was down for two hours": {starts: 2 * time.Hour, from: 2 * time.Hour},
		"was down for a week":    {starts: 7 * 24 * time.Hour, from: 7 * 24 * time.Hour},
		"has its clock set back": {starts: -2 * time.Hour, from: -2 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, storeDir := startedAlone(t)
			looksFrom(t, storeDir, noon)
			if err := BeforeStartAlone(storeDir, noon.Add(c.starts)); err != nil {
				t.Fatal(err)
			}
			m, goes := looksFrom(t, storeDir, noon.Add(c.starts)), noon.Add(c.from+keepFor)
			if got := m.w.Kept().Goes; !got.Equal(goes) {
				t.Errorf("it says that it goes at %s, want %s", got, goes)
			}
			for at := noon.Add(c.starts + awayFor/2); at.Before(goes); at = at.Add(awayFor / 2) { //fixedwait:stated the instants the test looks at
				if !m.looksAlone(t.Context(), at) || len(keptOf(t, storeDir)) != 3 {
					t.Fatalf("at %s it keeps %q, want all of it until %s", at, keptOf(t, storeDir), goes)
				}
			}
			if m.looksAlone(t.Context(), goes) {
				t.Error("it goes on looking after nothing")
			}
			if left := keptOf(t, storeDir); len(left) > 0 || m.w.Kept().Streams > 0 {
				t.Errorf("after three days it keeps %q still, and says %+v", left, m.w.Kept())
			}
			for _, dir := range []string{lastwhole.Dir, filepath.Join(AsideDir, "S"), aloneFile} {
				if _, err := os.Stat(filepath.Join(storeDir, dir)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s is still there (%v)", dir, err)
				}
			}
		})
	}
}

// IT GIVES WAY SOONER WHERE OTHERS LACK THE ROOM, as in a fleet.
//
// Mutation: look at the age alone.
func TestWhatANodeAloneKeepsGivesWay(t *testing.T) {
	t.Parallel()
	_, _, storeDir := startedAlone(t)
	m := looksFrom(t, storeDir, noon)
	m.w.LeaveFree(func() (int64, error) { return 1 << 62, nil })
	if !m.looksAlone(t.Context(), noon.Add(lookEvery)) {
		t.Error("it no longer says of how many streams it keeps nothing")
	}
	if kept := m.w.Kept(); len(keptOf(t, storeDir)) > 0 || kept.Bytes != 0 || kept.GivenUp != 1 {
		t.Errorf("with no room it keeps %q, and says %+v, want nothing, and one stream given up", keptOf(t, storeDir), kept)
	}
}

// THE OLD BLOCKS OF A COPY TAKEN ANEW ARE A PERSON'S TO REMOVE on a node that runs alone, which names each: no look there finds that
// the new copy is whole, and it may hold less than they do. That is so without a set, and of one that nobody finished or can read.
//
// Mutation: name those alone that have a note; name what whole copies held too; or let them go with that.
func TestANodeAloneNamesItsOldBlocks(t *testing.T) {
	t.Parallel()
	_, _, storeDir := startedAlone(t)
	refilled := map[string]string{"1.blk": "old"}
	asideAs(t, storeDir, "REFILLED", outcomeOpen, refilled)
	asideAs(t, storeDir, "WHOLE", outcomeWhole, refilled)
	asideAs(t, storeDir, "TORN", outcomeOpen, refilled)
	named := func() (streams []string) {
		for _, old := range OldBlocks(storeDir) {
			if _, err := os.Stat(old.Dir); err != nil || !old.Goes.IsZero() {
				t.Errorf("it names %+v (%v), want a directory that is there, and no date", old, err)
			}
			streams = append(streams, old.Stream)
		}
		return streams
	}
	torn, err := filepath.Glob(filepath.Join(storeDir, AsideDir, "TORN", "*", noteFile))
	if err != nil || len(torn) != 1 {
		t.Fatalf("premise: there are the notes %q (%v), want one", torn, err)
	}
	if err = os.Remove(torn[0]); err != nil {
		t.Fatal(err)
	}
	want := []string{"REFILLED", "TORN", "WHOLE"}
	if got := named(); !slices.Equal(got, want) {
		t.Errorf("beside a set it names the old blocks of %q, want %q", got, want)
	}
	if err = forgetWholes(storeDir); err != nil {
		t.Fatal(err)
	}
	if got, left := named(), keptOf(t, storeDir); !slices.Equal(got, want) || len(left) > 0 {
		t.Errorf("once what whole copies held is gone (%q is left) it names those of %q, want %q", left, got, want)
	}
}

// A NODE THAT STARTS IN A FLEET AFTER ONE ALONE GOES ON WITH IT as after any start: what nobody can account for is set aside once all are
// whole. The three days alone are over with that, and begin anew at the next start alone. Its broker starts there only with no stream
// left (internal/queue/jetstream, ErrStoreRanAlone), and takes the others' copies.
//
// Mutation: remove the sets as the fleet's server starts; or leave since when it was alone.
func TestANodeInAFleetAfterOneAloneGoesOnWithItsSets(t *testing.T) {
	t.Parallel()
	m, own, storeDir := startedAlone(t)
	looksFrom(t, storeDir, noon)
	BeforeStart(t.Context(), storeDir, "a", func(context.Context) (*nats.Conn, func(), error) { return nil, nil, errors.New("no route") })
	if got := inside(t, filepath.Join(storeDir, lastwhole.Dir, "S", blocksDir)); !slices.Equal(got, []string{"1.blk", "2.blk"}) {
		t.Fatalf("in a fleet it starts with %q of the set, want both blocks", got)
	}
	m.w.record.runs[m.w.record.self] = run{server: "a3"} // After the one alone, of which no list tells.
	back := menderOf(m.w.record, storeDir)
	back.w.ns, back.ends = m.w.ns, before(200)
	back.w.LeaveFree(func() (int64, error) { return 0, nil })
	looks(t, back, own, ledBy("c", "", noon.Add(30*time.Second)), noon.Add(lookEvery), noon.Add(2*lookEvery))
	untold, err := untoldIn(storeDir)
	if err != nil || !slices.ContainsFunc(untold, func(a *aside) bool {
		return !a.Gap && slices.Equal(inside(t, filepath.Join(a.dir, blocksDir)), []string{"1.blk"})
	}) {
		t.Errorf("with every copy whole again it has set aside %+v (%v), want the block that its server dropped", untold, err)
	}
	if err := BeforeStartAlone(storeDir, noon.Add(3*lookEvery)); err != nil {
		t.Fatal(err)
	}
	if got, want := looksFrom(t, storeDir, noon.Add(3*lookEvery)).w.Kept().Goes, noon.Add(3*lookEvery+keepFor); !got.Equal(want) {
		t.Errorf("alone once more it says that what it keeps goes at %s, want %s", got, want)
	}
}

// NOTHING IS LOOKED AFTER WHERE NOTHING IS KEPT, and what is known of short copies goes at a start alone all the same.
//
// Mutation: note a start alone whatever is kept; or leave what the last run knew.
func TestANodeAloneThatKeepsNothing(t *testing.T) {
	t.Parallel()
	storeDir := t.TempDir()
	if err := errors.Join(writeKnown(storeDir, map[string]known{"S": {Stream: "S"}}), writeState(storeDir, listFile, stopList{}),
		writeState(storeDir, aloneFile, alone{Since: noon, Seen: noon})); err != nil {
		t.Fatal(err)
	}
	if err := BeforeStartAlone(storeDir, noon); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(storeDir); err != nil || len(left) > 0 {
		t.Errorf("it leaves %v (%v), want nothing", left, err)
	}
	a := StartAlone(t.Context(), storeDir)
	if a != nil {
		t.Error("it looks after nothing")
	}
	a.LeaveFree(nil)
	a.Close()
	if kept := a.Kept(); kept.Streams > 0 {
		t.Errorf("it says that it keeps %+v", kept)
	}
}

// IT LOOKS BY ITSELF, from its start on, and ends with the last of what it keeps.
//
// Mutation: look once; or never say what is kept.
func TestANodeAloneLooksAfterWhatItKeeps(t *testing.T) {
	_, _, storeDir := startedAlone(t)
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		if err := writeState(storeDir, aloneFile, alone{Since: now.Add(10*time.Minute - keepFor), Seen: now}); err != nil {
			t.Fatal(err)
		}
		a := StartAlone(t.Context(), storeDir)
		defer a.Close()
		a.LeaveFree(func() (int64, error) { return 0, nil })
		synctest.Wait()
		if kept := a.Kept(); kept.Streams != 1 || !kept.Goes.Equal(now.Add(10*time.Minute)) {
			t.Errorf("as it starts it says %+v, want one stream for ten minutes more", kept)
		}
		time.Sleep(9 * time.Minute)
		synctest.Wait()
		if got := keptOf(t, storeDir); len(got) != 3 {
			t.Errorf("a minute before the end it keeps %q", got)
		}
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if got := keptOf(t, storeDir); len(got) > 0 || a.Kept().Streams > 0 {
			t.Errorf("after the end it keeps %q, and says %+v", got, a.Kept())
		}
	})
}

// WHAT CAN'T BE READ REMOVES NOTHING: since when a node is alone, where the disk doesn't say, isn't long ago.
//
// Mutation: go on as if it said nothing.
func TestAnUnreadableDateRemovesNothing(t *testing.T) {
	t.Parallel()
	_, _, storeDir := startedAlone(t)
	at := filepath.Join(storeDir, aloneFile)
	if err := errors.Join(os.Remove(at), os.Symlink(aloneFile, at)); err != nil { // Names itself, so it can be replaced and not read.
		t.Fatal(err)
	}
	m := looksFrom(t, storeDir, noon.Add(2*keepFor))
	if got := keptOf(t, storeDir); len(got) != 3 || !m.w.wholes.failed {
		t.Errorf("it keeps %q, and has said so: %v", got, m.w.wholes.failed)
	}
	body, err := json.Marshal(alone{})
	if err = errors.Join(err, os.Remove(at), os.WriteFile(at, body[:len(body)-1], 0o600)); err != nil { // Half of it.
		t.Fatal(err)
	}
	if m.looksAlone(t.Context(), noon.Add(2*keepFor+lookEvery)); len(keptOf(t, storeDir)) != 3 {
		t.Errorf("with half a date it keeps %q", keptOf(t, storeDir))
	}
}
