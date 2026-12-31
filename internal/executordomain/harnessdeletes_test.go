package executordomain_test

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// readAt is the packed position a launch reading ana's set now reads it as of.
func readAt(t *testing.T, n *writeNode) int64 {
	t.Helper()
	n.drain()
	read, err := n.reader().HarnessSet(t.Context(), "ana", "claude-code", stale)
	if err != nil {
		t.Fatalf("read the set: %v", err)
	}
	return read.Position.Packed()
}

// WHAT A PERSON DELETED COMES BACK BY NO JOB THAT HAD THE NOTE AND DID NOT KNOW OF THE
// DELETE, however it came by the text and whatever another run has written at the path
// since: its change is held back and kept nowhere, and the job is answered both the
// delete and what stands there now. Told, it writes there as anyone does; so does one
// launched after the delete. A JOB THAT NEVER HAD THE NOTE KEEPS ITS OWN of that name,
// beside the set where another's stands: the person deleted another one.
//
// Mutations, each red: forget the delete with the file written again; hold no job that
// was refused, or saved the text itself, or was handed one kept beside the set; take a
// job's own removal for knowing, or a note it put back for one it never touched; hold one launched after, or one that never had the note;
// keep the held text beside the set.
func TestADeletedNoteComesBackByNoJobThatDidNotKnow(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	big := strings.Repeat("o", executordomain.HarnessInlineMaxBytes+1)
	for name, tc := range map[string]struct {
		given   *string // what the set held at the launch
		first   string  // what the job saved before the delete
		stood   bool    // another run's stood in its place
		removed bool    // the job removed the note first
		removes bool    // it removes its own once a person did, untold
		same    bool    // what it then writes is what it was given
		theirs  bool    // another run wrote the one that is deleted
		open    bool    // the launch handed a text kept beside the set
		after   bool    // launched after the delete
		running bool
		untold  bool // of a harness that saves nothing as it works
		lands   bool
	}{
		"given at the launch":            {given: some("given"), running: true},
		"given, at its end":              {given: some("given")},
		"saved by the job":               {first: "ours", running: true},
		"refused, then merged":           {first: "ours", stood: true, running: true},
		"refused, then merged, its end":  {first: "ours", stood: true},
		"refused without room":           {first: big, stood: true, running: true},
		"launched after the delete":      {given: some("given"), after: true, running: true, lands: true},
		"its own, another's deleted":     {theirs: true, running: true, lands: true},
		"its own, at its end":            {theirs: true, lands: true},
		"handed one beside the set":      {theirs: true, open: true, running: true},
		"handed one, at its end":         {theirs: true, open: true},
		"removed since, then written":    {given: some("given"), removes: true, running: true},
		"removed since, then put back":   {given: some("given"), removes: true, same: true, running: true},
		"put back, at its end":           {given: some("given"), removes: true, same: true},
		"untold, given at the launch":    {given: some("given"), untold: true},
		"untold, its own":                {theirs: true, untold: true, lands: true},
		"removed by the job, then again": {given: some("given"), removed: true, theirs: true, running: true},
	} {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, written again %t", name, again), func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				turn, given := newTurnID(), tc.given
				if given != nil {
					applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, given)))
				}
				launched := readAt(t, n)
				save := func(running bool, says string) executordomain.HarnessTurn {
					ht := savedBy("l1", turn, running, memory(path, given, &says))
					ht.SetAt = launched
					if tc.open {
						ht.Open = []string{path}
					}
					if tc.untold {
						ht.Job = nil
					}
					return ht
				}
				remove := func() {
					gone := savedBy("l1", turn, true, memory(path, given, nil))
					gone.SetAt = launched
					applyTurn(t, w, gone)
				}
				if tc.removed {
					remove()
				}
				if tc.stood || tc.theirs {
					applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("theirs"))))
				}
				if tc.first != "" {
					applyTurn(t, w, save(true, tc.first))
				}
				deletes(t, w, path)
				if tc.removes {
					remove()
				}
				if tc.after {
					launched = readAt(t, n)
					given = nil
				}
				if again {
					applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("a new note"))))
				}
				says := "ours, with the deleted text"
				if tc.same {
					says = *given
				}
				next := save(tc.running, says)
				res := applyTurn(t, w, next)
				f, _ := fileIn(harnessSet(t, n), path)
				want := ""
				if again {
					want = "a new note"
				}
				var beside []string
				switch {
				case tc.lands && again: // as anyone's stands in the place of another's
					beside = []string{"ours, with the deleted text"}
				case tc.lands:
					want = "ours, with the deleted text"
				}
				if got := unmergedTexts(t, n)[path]; f.Content != want || !slices.Equal(got, beside) {
					t.Fatalf("the note holds %q, beside it %q; want %q, and %q", f.Content, got, want, beside)
				}
				if tc.lands {
					if len(res.Standing) > 0 && res.Standing[0].Deleted != 0 {
						t.Errorf("the save answered %+v; want no delete said of a note the job never had", res.Standing)
					}
					return
				}
				if !names(res, path) {
					t.Errorf("the job is told %+v was left out; want the note", res.LeftOut)
				}
				if !tc.running {
					return
				}
				if len(res.Standing) != 1 || res.Standing[0].Deleted == 0 || res.Standing[0].Content != want {
					t.Fatalf("the save answered %+v; want the delete and what stands, %q", res.Standing, want)
				}
				if res = applyTurn(t, w, next); len(res.Standing) != 1 || res.Standing[0].Deleted == 0 {
					t.Errorf("saved again untold it answered %+v; want it held still", res.Standing)
				}
				told := res.Standing[0]
				next = save(true, "written by one who knows")
				next.Job.Deleted = map[string]int64{path: told.Deleted}
				next.Job.Handed = map[string]executordomain.HandedText{path: {Digest: told.Stored, Merged: true}}
				applyTurn(t, w, next)
				if f, _ = fileIn(harnessSet(t, n), path); f.Content != "written by one who knows" {
					t.Errorf("the note a told job wrote is %+v; want it kept", f)
				}
				deletes(t, w, path)
				next = save(true, "written on")
				next.Job.Deleted = map[string]int64{path: told.Deleted}
				next.Job.Handed = map[string]executordomain.HandedText{path: {Merged: true}}
				if res = applyTurn(t, w, next); len(res.Standing) != 1 || res.Standing[0].Deleted <= told.Deleted {
					t.Errorf("after a second delete the save answered %+v; want the later one", res.Standing)
				}
			})
		}
	}
}

// A NOTE A JOB WROTE WHERE A PERSON HAD DELETED ANOTHER RUN'S IS ITS OWN FROM THEN ON:
// written on, removed and made again, and as its end leaves it. A later delete is of
// that note, and holds the job back.
//
// Mutations, each red: take any saved copy for one from before the delete, or a removal;
// move the position the job had it by with each save.
func TestAJobsOwnNoteAfterAnothersDeleteIsItsOwn(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	launched, turn := readAt(t, n), newTurnID()
	save := func(running bool, base, says *string) {
		t.Helper()
		ht := savedBy("l1", turn, running, memory(path, base, says))
		ht.SetAt = launched
		applyTurn(t, w, ht)
	}
	stands := func(want string) {
		t.Helper()
		if f, _ := fileIn(harnessSet(t, n), path); f.Content != want {
			t.Fatalf("the note holds %q, want %q", f.Content, want)
		}
	}
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("theirs"))))
	deletes(t, w, path)
	for _, says := range []*string{some("ours"), some("ours, more"), nil, some("ours again")} {
		save(true, nil, says)
		if says == nil {
			says = some("")
		}
		stands(*says)
	}
	deletes(t, w, path)
	save(true, nil, some("ours, written on"))
	stands("")
	save(false, some("ours again"), some("ours, written on"))
	stands("")

	turn, launched = newTurnID(), readAt(t, n)
	own := savedBy("l2", turn, true, memory(path, nil, some("a third's")))
	own.SetAt = launched - 1 // read before the delete
	applyTurn(t, w, own)
	stands("a third's")
	own = savedBy("l2", turn, false, memory(path, some("a third's"), some("a third's, at its end")))
	own.SetAt = launched - 1
	applyTurn(t, w, own)
	stands("a third's, at its end")
}

// A RUN HAD A NOTE FROM THE FIRST IT HAD OF IT, given by its launch or saved, also where a
// later copy of its own was a refused one, saved past the delete.
//
// Mutations, each red: say nothing of the launch in a refused copy's row; have a later
// row move the position.
func TestARunRefusedOnceStillHadItsNote(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	for _, given := range []bool{true, false} {
		t.Run(fmt.Sprintf("given %t", given), func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			var base *string
			if given {
				base = some("given")
				applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, base)))
			}
			launched, turn := readAt(t, n), newTurnID()
			save := func(says string, told int64) (deleted int64) {
				t.Helper()
				ht := savedBy("l1", turn, true, memory(path, base, &says))
				ht.SetAt = launched
				if told != 0 {
					ht.Job.Deleted = map[string]int64{path: told}
				}
				for _, at := range applyTurn(t, w, ht).Standing {
					deleted = at.Deleted
				}
				return deleted
			}
			if !given {
				save("ours, at first", 0)
			}
			deletes(t, w, path)
			applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("another's"))))
			at := save("ours", 0)
			if at == 0 {
				t.Fatal("the premise: the run is told of the delete")
			}
			save("ours", at)
			if again := save("ours, more", 0); again != at {
				t.Errorf("a save that knows of no delete is told of %d, want %d", again, at)
			}
			if got := unmergedTexts(t, n)[path]; !slices.Equal(got, []string{"ours"}) {
				t.Errorf("beside the note are %q, want the text its agent wrote knowing of the delete", got)
			}
		})
	}
}

// AN OLDER DRAFT OF A JOB'S STAYS WHILE A NOTE OF THE CAPTURE IS KEPT NOWHERE, for want of
// room or for a person's delete: its words may have moved into that one. It goes once the
// job says its note holds it, and where every note is kept it gives way at once.
//
// Mutations, each red: have it give way whatever is kept nowhere; ask of a delete alone,
// of the room alone, or of this capture alone.
func TestAnOlderDraftStaysWhileANoteIsKeptNowhere(t *testing.T) {
	t.Parallel()
	const refused, moved = "memory/a.md", "memory/b.md"
	big := strings.Repeat("b", executordomain.HarnessInlineMaxBytes+1)
	for name, tc := range map[string]struct {
		deleted bool
		room    bool
		waits   bool // another capture's was
		stays   bool
	}{
		"every note kept": {}, "a person deleted it": {deleted: true, stays: true}, "no room for it": {room: true, stays: true},
		"it waits": {waits: true, stays: true},
	} {
		for _, running := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, running %t", name, running), func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				applyTurn(t, w, turnOf(newTurnID(), memory(moved, nil, some("given"))))
				launched, turn := readAt(t, n), newTurnID()
				applyTurn(t, w, turnOf(newTurnID(), memory(refused, nil, some("theirs"))))
				save := func(running bool, files ...executorkeep.FileChange) {
					ht := savedBy("l1", turn, running, files...)
					ht.SetAt, ht.Job.Waits = launched, tc.waits
					applyTurn(t, w, ht)
				}
				save(true, memory(refused, nil, some("moves")))
				says := "given, moves"
				if tc.deleted {
					deletes(t, w, moved)
				}
				if tc.room {
					applyTurn(t, w, turnOf(newTurnID(), memory(moved, some("given"), some("another's"))))
					says = big
				}
				save(running, memory(refused, nil, some("ours, merged anew")), memory(moved, some("given"), &says))
				want := []string{"ours, merged anew"}
				if tc.stays {
					want = []string{"moves", "ours, merged anew"}
				}
				got := unmergedTexts(t, n)[refused]
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("beside the set is %q, want %q", got, want)
				}
			})
		}
	}
}

// SO IT DOES WHERE THE SET LOST A NOTE SINCE ITS JOB SAVED IT, though this capture says
// nothing of that note: its job, which is not told yet, may have moved the draft's words
// there, and its box alone holds them.
//
// Mutations, each red: look at the notes this capture holds alone; at the refused ones
// alone; at those a person deleted from the set alone.
func TestAnOlderDraftStaysWhereAPersonDeletedASavedNote(t *testing.T) {
	t.Parallel()
	const draft, moved = "memory/a.md", "memory/b.md"
	for name, tc := range map[string]struct {
		refused, deleted, text, stays bool
	}{
		"kept, there": {}, "kept, deleted": {deleted: true, stays: true}, "refused, beside the set": {refused: true},
		"refused, deleted": {refused: true, deleted: true, stays: true}, "refused, its text deleted": {refused: true, text: true, stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			launched, turn := readAt(t, n), newTurnID()
			applyTurn(t, w, turnOf(newTurnID(), memory(draft, nil, some("theirs"))))
			if tc.refused {
				applyTurn(t, w, turnOf(newTurnID(), memory(moved, nil, some("theirs"))))
			}
			job := func(running bool, files ...executorkeep.FileChange) executordomain.HarnessTurn {
				ht := savedBy("l1", turn, running, files...)
				ht.SetAt = launched
				return ht
			}
			save := func(files ...executorkeep.FileChange) { applyTurn(t, w, job(true, files...)) }
			save(memory(draft, nil, some("moves")))
			save(memory(moved, nil, some("moves here")))
			if tc.text {
				if err := removeUnmerged(t, w, moved, executorkeep.FileDigest("moves here")); err != nil {
					t.Fatal(err)
				}
			} else if tc.deleted {
				deletes(t, w, moved)
			}
			save(memory(draft, nil, some("written anew")))
			want := []string{"written anew"}
			if tc.stays {
				want = []string{"moves", "written anew"}
			}
			got := unmergedTexts(t, n)[draft]
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("beside the set is %q, want %q", got, want)
			}
			if !tc.deleted {
				return
			}
			// Its agent deletes its copy, as told, and the run's end says the draft is over again.
			save(memory(moved, nil, nil))
			ends := job(false)
			ends.Job.Handed = map[string]executordomain.HandedText{draft: {Digest: executorkeep.FileDigest("theirs"), Merged: true}}
			ends.Files = append(ends.Files, memory(draft, nil, some("theirs, moves")))
			for _, text := range want {
				ends.Job.Past = append(ends.Job.Past,
					executordomain.HarnessUnmergedText{Path: draft, Digest: executorkeep.FileDigest(text)})
			}
			applyTurn(t, w, ends)
			if got = unmergedTexts(t, n)[draft]; len(got) != 0 {
				t.Errorf("after the run's end beside the set is %q, want nothing", got)
			}
		})
	}
}

// A TEXT KEPT AFTER THE JOB'S NOTE IS NOT OVER, though the job once saved that very text:
// another run wrote over the note since, so what is beside the set is its only copy. One
// from before the job's last save of the note is, its text put back unchanged included.
//
// Mutations, each red: judge the text by its digest alone; leave the saved copy as old as
// the save before where the job puts it back.
func TestATextKeptAfterTheJobsNoteIsNotOver(t *testing.T) {
	t.Parallel()
	const note = "memory/a.md"
	for name, back := range map[string]bool{"written over": false, "put back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			launched, ours, theirs := readAt(t, n), newTurnID(), newTurnID()
			save := func(launch, turn string, running bool, text string, handed map[string]executordomain.HandedText,
				past ...string) {
				t.Helper()
				ht := savedBy(launch, turn, running, memory(note, nil, some(text)))
				ht.SetAt, ht.Job.Handed = launched, handed
				ht.Job.Waits = running && launch == "l1" // so a text it merges is kept for now
				for _, p := range past {
					ht.Job.Past = append(ht.Job.Past,
						executordomain.HarnessUnmergedText{Path: note, Digest: executorkeep.FileDigest(p)})
				}
				applyTurn(t, w, ht)
			}
			given := func(text string, merged bool) map[string]executordomain.HandedText {
				return map[string]executordomain.HandedText{note: {Digest: executorkeep.FileDigest(text), Merged: merged}}
			}
			save("l1", ours, true, "ours", nil)
			save("l2", theirs, true, "theirs", given("ours", back))
			past, want := "ours", []string{"ours"}
			if back {
				save("l1", ours, true, "ours", given("theirs", true))
				past, want = "theirs", nil
			}
			if got := unmergedTexts(t, n)[note]; !slices.Equal(got, []string{past}) {
				t.Fatalf("before the run's end beside the set is %q, want %q", got, past)
			}
			save("l1", ours, false, "ours", nil, past)
			if got := unmergedTexts(t, n)[note]; !slices.Equal(got, want) {
				t.Errorf("beside the set is %q, want %q", got, want)
			}
		})
	}
}

// THE LINE OF A NOTE A PERSON DELETED COMES BACK WITH THE NOTE ALONE: the job's index, saved
// without the note, adds no line to it, and does once its agent writes the note again.
//
// Mutations, each red: add the line whatever became of its note; hold back that of a note
// the job writes; hold it for a job launched after the delete.
func TestTheLineOfADeletedNoteComesBackWithTheNote(t *testing.T) {
	t.Parallel()
	const a, b, at = "- [A](a.md)\n", "- [B](b.md)\n", "memory/MEMORY.md"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	index := func(was *string, says string) executorkeep.FileChange {
		return change(at, executorkeep.ClaudeMemoryIndex, was, &says)
	}
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("a")), memory("memory/b.md", nil, some("b")),
		index(nil, a)))
	launched, turn := readAt(t, n), newTurnID()
	deletes(t, w, "memory/b.md")
	line := func(what string, launched int64, want bool, name string, ht executordomain.HarnessTurn) {
		t.Helper()
		ht.SetAt = launched
		applyTurn(t, w, ht)
		f, _ := fileIn(harnessSet(t, n), at)
		if strings.Contains(f.Content, name) != want {
			t.Errorf("%s the index says %q; want %q in it: %t", what, f.Content, name, want)
		}
	}
	line("saved without its note,", launched, false, b, savedBy("l1", turn, true, index(some(a), a+b)))
	again := savedBy("l1", turn, true, memory("memory/b.md", some("b"), some("asked for again")), index(some(a), a+b))
	again.Job.Handed = map[string]executordomain.HandedText{"memory/b.md": {Merged: true}}
	again.Job.Deleted = map[string]int64{"memory/b.md": readAt(t, n)}
	line("saved with its note,", launched, true, b, again)
	deletes(t, w, "memory/a.md")
	line("of a later job", readAt(t, n), true, "[C]", savedBy("l2", newTurnID(), true, index(some(b), b+"- [C](a.md)\n")))
}

// SO DOES ANOTHER RUN'S TEXT THE JOB'S NOTE TAKES THE PLACE OF, said to be merged: a part of
// it may have moved on into the note that is kept nowhere. With no room beside the set it
// goes, as its agent said it may.
//
// Mutations, each red: keep it whatever is kept nowhere, or never; have it stand for want
// of room.
func TestATextMergedOverStaysWhileANoteIsKeptNowhere(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	big := strings.Repeat("t", executordomain.HarnessInlineMaxBytes+1)
	for name, tc := range map[string]struct {
		theirs string
		waits  bool
		want   []string
	}{
		"every note kept": {theirs: "theirs"}, "a note waits": {theirs: "theirs", waits: true, want: []string{"theirs"}},
		"with no room": {theirs: big, waits: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, &tc.theirs)))
			next := savedBy("l1", newTurnID(), true, memory(path, nil, some("ours")))
			next.Job.Handed = map[string]executordomain.HandedText{path: {Digest: executorkeep.FileDigest(tc.theirs), Merged: true}}
			next.Job.Waits = tc.waits
			applyTurn(t, w, next)
			f, _ := fileIn(harnessSet(t, n), path)
			if got := unmergedTexts(t, n)[path]; f.Content != "ours" || !slices.Equal(got, tc.want) {
				t.Errorf("the note holds %.20q, beside it %.20q; want the job's, and %.20q", f.Content, got, tc.want)
			}
		})
	}
}

// IT TAKES ONLY ROOM NOTHING ELSE NEEDS: beside a text of the job's own that no other place
// holds, or where the set has as many texts of others as it may, it goes, and they stay.
//
// Mutations, each red: keep it before the job's own text; have it evict; count none of
// what the set keeps.
func TestATextMergedOverTakesNoRoomAnotherNeeds(t *testing.T) {
	t.Parallel()
	const over, own = "memory/a.md", "memory/b.md"
	large := func(s string) string { return s + strings.Repeat("t", executordomain.HarnessInlineMaxBytes*3/5) }
	for name, tc := range map[string]struct {
		others int
		theirs string
		ours   string
		stays  bool
	}{
		"room for both":            {theirs: "theirs", ours: "ours", stays: true},
		"the record holds one":     {theirs: large("theirs"), ours: large("ours")},
		"the set holds one more":   {others: executorkeep.HarnessUnmergedMax - 1, theirs: "theirs", ours: "ours"},
		"the set has all it holds": {others: executorkeep.HarnessUnmergedMax, theirs: "theirs"},
	} {
		for _, running := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, running %t", name, running), func(t *testing.T) {
				t.Parallel()
				n := newWriteNode(t, openExecutorLog(t), "node-a")
				objects, _ := sessionStore(t, "k1")
				w := harnessWriter(t, n, objects)
				applyTurn(t, w, turnOf(newTurnID(), memory(over, nil, &tc.theirs), memory(own, nil, some("stands"))))
				for i := range tc.others {
					applyTurn(t, w, turnOf(newTurnID(), memory(own, some("given"), some(fmt.Sprint("only copy ", i)))))
				}
				files := []executorkeep.FileChange{memory(over, nil, some("both"))}
				if tc.ours != "" {
					files = append(files, memory(own, some("given"), &tc.ours))
				}
				next := savedBy("l1", newTurnID(), running, files...)
				next.Job.Handed = map[string]executordomain.HandedText{over: {Digest: executorkeep.FileDigest(tc.theirs), Merged: true}}
				next.Job.Waits = true
				res := applyTurn(t, w, next)
				got := unmergedTexts(t, n)
				if slices.ContainsFunc(res.LeftOut.Files, func(f executorkeep.LeftOut) bool {
					return f.Why == executorkeep.LeftUnmergedEvicted || f.Why == executorkeep.LeftChangedUnkept
				}) {
					t.Errorf("the save lost a text: %.200v", res.LeftOut.Files)
				}
				want := tc.others + len(files) - 1
				if len(got[own]) != want || tc.ours != "" && !slices.Contains(got[own], tc.ours) {
					t.Errorf("%d other texts are beside the set, want %d with the job's own", len(got[own]), want)
				}
				if slices.Contains(got[over], tc.theirs) != tc.stays {
					t.Errorf("the text merged over is beside the set: %t, want %t", !tc.stays, tc.stays)
				}
			})
		}
	}
}

// THE LAST TEXT OF A NOTE A PERSON DELETES IS THE NOTE'S DELETE, though a run deleted the
// file before: a job told of the run's delete alone does not write the text back. While
// the file, or another of its texts, is there, the note is not deleted.
//
// Mutations, each red: count no text's delete as the note's; count each.
func TestTheLastTextDeletedIsTheNotesDelete(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	for name, tc := range map[string]struct {
		more, stands, lands bool
	}{
		"the last": {}, "one of two": {more: true, lands: true}, "the file stands": {stands: true, lands: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			turn := newTurnID()
			applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("given"))))
			launched := readAt(t, n)
			stored := ""
			if tc.stands {
				applyTurn(t, w, turnOf(newTurnID(), memory(path, some("given"), some("theirs"))))
				stored = executorkeep.FileDigest("theirs")
			} else {
				applyTurn(t, w, turnOf(newTurnID(), memory(path, some("given"), nil)))
			}
			save := func(says string) executordomain.HarnessTurn {
				ht := savedBy("l1", turn, true, memory(path, some("given"), &says))
				ht.SetAt = launched
				return ht
			}
			applyTurn(t, w, save("ours"))
			if tc.more {
				applyTurn(t, w, turnOf(newTurnID(), memory(path, some("never given"), some("a third's"))))
			}
			if err := removeUnmerged(t, w, path, executorkeep.FileDigest("ours")); err != nil {
				t.Fatal(err)
			}
			next := save("ours and more")
			next.Job.Handed = map[string]executordomain.HandedText{path: {Digest: stored, Merged: true}}
			res := applyTurn(t, w, next)
			f, _ := fileIn(harnessSet(t, n), path)
			if lands := f.Content == "ours and more"; lands != tc.lands {
				t.Errorf("the job's note landed: %t, want %t", lands, tc.lands)
			}
			if !tc.lands && (len(res.Standing) != 1 || res.Standing[0].Deleted == 0) {
				t.Errorf("the save answered %+v; want the person's delete", res.Standing)
			}
		})
	}
}

// A PERSON'S DELETE IS KEPT WITHIN BOUNDS, the same on every node, and goes with the
// seat: past the horizon no job launched before it still writes, and past the bound the
// oldest goes.
//
// Mutations, each red: drop none past the horizon; drop none past the bound; leave a
// removed seat's.
func TestAPersonsDeletesAreKeptWithinBounds(t *testing.T) {
	t.Parallel()
	log := openExecutorLog(t)
	n, other := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	kept := func(n *writeNode) []string {
		t.Helper()
		n.drain()
		var out []string
		if err := n.db.Read(t.Context(), func(tx *sql.Tx) error {
			out = nil
			rows, err := tx.QueryContext(t.Context(), `SELECT path || ' ' || file || ' ' || entry || ' ' || at
				FROM executor_harness_deletes ORDER BY path`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var row string
				if err = rows.Scan(&row); err != nil {
					return err
				}
				out = append(out, row)
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	make := func(paths ...string) {
		for _, path := range paths {
			applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("a note"))))
		}
	}
	make("memory/a.md", "memory/b.md", "memory/c.md")
	deletes(t, w, "memory/a.md")
	now := takenNow(t, n)
	for _, node := range []*writeNode{n, other} {
		node.drain()
		alter(t, node, `UPDATE executor_harness_deletes SET at = ?`, store.EncodeTime(now.Add(-statelog.MintHorizon-time.Hour)))
	}
	deletes(t, w, "memory/b.md")
	if got := kept(n); len(got) != 1 || !strings.HasPrefix(got[0], "memory/b.md ") {
		t.Fatalf("past the horizon the set keeps %q; want b's alone", got)
	}
	for _, node := range []*writeNode{n, other} {
		node.drain()
		for i := range executorkeep.HarnessSetMaxRemovals - 1 {
			alter(t, node, `INSERT INTO executor_harness_deletes (agent_handle, harness, path, file, entry, at)
				VALUES ('ana', 'claude-code', ?, 1, 0, ?)`, fmt.Sprintf("later/%03d.md", i),
				store.EncodeTime(now.Add(time.Hour)))
		}
	}
	deletes(t, w, "memory/c.md")
	got := kept(n)
	if len(got) != executorkeep.HarnessSetMaxRemovals || slices.ContainsFunc(got, func(row string) bool {
		return strings.HasPrefix(row, "memory/b.md ")
	}) {
		t.Errorf("past the bound the set keeps %d, b's among them; want the oldest gone", len(got))
	}
	if there := kept(other); !slices.Equal(there, got) {
		t.Errorf("another node keeps %d deletes, this one %d; want the same", len(there), len(got))
	}
	if _, err := n.writer.DeleteSeat(t.Context(), engineCall(), "ana"); err != nil {
		t.Fatal(err)
	}
	if got = kept(n); len(got) != 0 {
		t.Errorf("a removed seat keeps %d deletes", len(got))
	}
}

// AN INDEX SAVE SAYS A PERSON TOOK AN ENTRY OUT where one did since the job's copy, and
// that another run changed it where none did.
//
// Mutations: say nothing of a person of an index that is there, or of one that is gone.
func TestAnIndexSaveSaysAPersonTookAnEntry(t *testing.T) {
	t.Parallel()
	const index = "memory/MEMORY.md"
	for _, by := range []string{"another run", "a person", "a person, the whole index"} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			line := func(note, says string) string { return "- [" + note + "](" + note + ".md) — " + says + "\n" }
			given, less := line("a", "one")+line("b", "one"), line("a", "one")
			applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("a")), memory("memory/b.md", nil, some("b")),
				change(index, executorkeep.ClaudeMemoryIndex, nil, &given)))
			launched := readAt(t, n)
			switch by {
			case "a person":
				if _, err := w.RemoveHarnessEntry(t.Context(), personDelete(index, "b.md"), "ana", "claude-code", index,
					"b.md"); err != nil {
					t.Fatal(err)
				}
			case "another run":
				applyTurn(t, w, turnOf(newTurnID(), change(index, executorkeep.ClaudeMemoryIndex, &given, &less)))
			default:
				deletes(t, w, index)
			}
			mine := given + line("a", "again") // two lines of one note: the file is judged whole
			ht := savedBy("l1", newTurnID(), true, change(index, executorkeep.ClaudeMemoryIndex, &given, &mine))
			ht.SetAt = launched
			res := applyTurn(t, w, ht)
			if len(res.Standing) != 1 || (res.Standing[0].Deleted != 0) != (by != "another run") {
				t.Errorf("the save answered %+v; want the index, taken from by %s", res.Standing, by)
			}
		})
	}
}

// WHAT A TEXT WAS TO REPLACE STAYS WHERE IT HAS NO ROOM BESIDE THE SET, its agent not
// having said it merged it: the job's own is still in its box, the other is in the set
// alone. The job is told why its own is not saved.
//
// Mutations, each red: let the job's take its place; keep the job's own before it, by
// the set's room or a record's; say nothing of the room.
func TestAReplacedTextWithNoRoomStands(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	for name, tc := range map[string]struct {
		theirs string
		others int // notes of the same save another's text stands in the place of
		lines  int // of the index saved beside it, each of which the record names
		stands bool
	}{
		"room":                       {theirs: "theirs"},
		"past what a record carries": {theirs: strings.Repeat("t", executordomain.HarnessInlineMaxBytes+1), stands: true},
		"beside a long index":        {theirs: strings.Repeat("t", 95<<10), lines: 400, stands: true},
		"beside the job's own":       {theirs: strings.Repeat("t", 60<<10), others: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			turn := newTurnID()
			files := []executorkeep.FileChange{memory(path, nil, some("ours"))}
			applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, &tc.theirs)))
			for i := range tc.others {
				other := fmt.Sprintf("memory/%d.md", i)
				applyTurn(t, w, turnOf(newTurnID(), memory(other, nil, some("another's"))))
				files = append(files, memory(other, nil, some(strings.Repeat(fmt.Sprint(i), 40<<10))))
			}
			if tc.lines > 0 {
				var index strings.Builder
				for i := range tc.lines {
					fmt.Fprintf(&index, "- [Note %d](%[1]d.md)\n", i)
				}
				files = append(files, change("memory/MEMORY.md", executorkeep.ClaudeMemoryIndex, nil, some(index.String())))
			}
			next := savedBy("l1", turn, true, files...)
			next.Job.Handed = map[string]executordomain.HandedText{path: {Digest: executorkeep.FileDigest(tc.theirs)}}
			res := applyTurn(t, w, next)
			f, _ := fileIn(harnessSet(t, n), path)
			at := slices.IndexFunc(res.Standing, func(s executordomain.HarnessStanding) bool { return s.Path == path })
			if tc.stands {
				if f.Digest != executorkeep.FileDigest(tc.theirs) || at < 0 || !res.Standing[at].NoRoom {
					t.Errorf("the note holds %.20q and the save answered %+.80v; want the other's, and why", f.Content, res.Standing)
				}
				return
			}
			if f.Content != "ours" || at >= 0 || !slices.Contains(unmergedTexts(t, n)[path], tc.theirs) {
				t.Errorf("the note holds %.20q, answered %t; want the job's, the other's kept beside it", f.Content, at >= 0)
			}
		})
	}
}

// A NOTE WRITTEN AGAIN HAS ITS LINE AGAIN: the set lost both with another's delete, and
// the job's index, as it saved it last, still names the note. So does one whose index
// comes a save later. A line a person took out of the index since stays out.
//
// Mutations, each red: take the job's index for unchanged; ask only of notes in the same
// save; let the line back over a person's delete of it.
func TestANoteWrittenAgainHasItsLineAgain(t *testing.T) {
	t.Parallel()
	const path, index = "memory/a.md", "memory/MEMORY.md"
	line := "- [a](a.md) — one\n"
	for name, tc := range map[string]struct {
		later, entry, want bool
	}{
		"in one save": {want: true}, "the index a save later": {later: true, want: true},
		"its line deleted since": {later: true, entry: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			n := newWriteNode(t, openExecutorLog(t), "node-a")
			objects, _ := sessionStore(t, "k1")
			w := harnessWriter(t, n, objects)
			turn := newTurnID()
			mine := change(index, executorkeep.ClaudeMemoryIndex, nil, &line)
			applyTurn(t, w, savedBy("l1", turn, true, memory(path, nil, some("ours")), mine))
			applyTurn(t, w, turnOf(newTurnID(), memory(path, some("ours"), nil),
				change(index, executorkeep.ClaudeMemoryIndex, &line, nil)))
			files := []executorkeep.FileChange{memory(path, nil, some("ours again"))}
			if !tc.later {
				files = append(files, mine)
			}
			next := savedBy("l1", turn, true, files...)
			next.Job.Handed = map[string]executordomain.HandedText{path: {Merged: true}}
			applyTurn(t, w, next)
			if tc.entry {
				applyTurn(t, w, turnOf(newTurnID(), change(index, executorkeep.ClaudeMemoryIndex, nil, &line)))
				if _, err := w.RemoveHarnessEntry(t.Context(), personDelete(index, "a.md"), "ana", "claude-code", index,
					"a.md"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.later {
				applyTurn(t, w, savedBy("l1", turn, true, mine))
			}
			f, _ := fileIn(harnessSet(t, n), index)
			if got := strings.Contains(f.Content, "(a.md)"); got != tc.want {
				t.Errorf("the index holds %q; want the note's line: %t", f.Content, tc.want)
			}
		})
	}
}

// A REMOVAL HELD IS THE JOB'S TO MAKE STILL: a save that could not keep one of its
// changes keeps the notes it removed, and the next save, nothing in its way, takes them.
//
// Mutation: say the job's copy has the note gone.
func TestAHeldRemovalIsMadeByTheNextSave(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory("memory/a.md", nil, some("moves"))))
	turn := newTurnID()
	first := savedBy("l1", turn, true, memory("memory/a.md", some("moves"), nil))
	first.LeftOut.Add("memory/b.md", executorkeep.LeftTooLarge)
	if res := applyTurn(t, w, first); !slices.ContainsFunc(res.LeftOut.Files, func(f executorkeep.LeftOut) bool {
		return f.Path == "memory/a.md" && f.Why == executorkeep.LeftRemovalHeld
	}) {
		t.Fatalf("the premise: the removal is held, %+v", res.LeftOut)
	}
	applyTurn(t, w, savedBy("l1", turn, true, memory("memory/a.md", some("moves"), nil)))
	if _, held := fileIn(harnessSet(t, n), "memory/a.md"); held {
		t.Error("the note the job removed stands after a save that held nothing")
	}
}

// A SAVE THAT CHANGES NOTHING ANSWERS WHAT STANDS NOW, its job's own last save among it,
// though the node it is planned on has not applied that one yet, or had, and a snapshot has
// taken those rows' place: by older rows a removal would meet the text its job has merged
// since, and its agent be asked to merge it again.
//
// Mutations, red: answer it from the rows it was planned on; or by the last file's place.
func TestASaveAnsweredByANodeBehindIsNoOlderThanItsJobsLast(t *testing.T) {
	t.Parallel()
	for name, replaced := range map[string]bool{"behind": false, "on a snapshot put in place": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			saveAnsweredBehind(t, replaced)
		})
	}
}

func saveAnsweredBehind(t *testing.T, replaced bool) {
	const path = "memory/a.md"
	log := openExecutorLog(t)
	ahead, behind := newWriteNode(t, log, "node-a"), newWriteNode(t, log, "node-b")
	objects, _ := sessionStore(t, "k1")
	w, late := harnessWriter(t, ahead, objects), harnessWriter(t, behind, objects)
	launched, turn := readAt(t, ahead), newTurnID()
	save := func(says *string) executordomain.HarnessTurn {
		ht := savedBy("l1", turn, true, memory(path, nil, says))
		ht.SetAt = launched
		return ht
	}
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("theirs"))))
	if res := applyTurn(t, w, save(some("ours"))); len(res.Standing) != 1 {
		t.Fatalf("the save answered %+v; want the other's text", res.Standing)
	}
	behind.drain()
	merged := save(some("ours and theirs"))
	merged.Job.Handed = map[string]executordomain.HandedText{path: {Digest: executorkeep.FileDigest("theirs"), Merged: true}}
	applyTurn(t, w, merged)
	if replaced {
		behind.waiter.last = func() statelog.Position {
			if err := behind.node.CloseReplicated(); err != nil {
				t.Error(err)
			}
			if _, err := behind.node.OpenReplicated(context.WithoutCancel(t.Context()), 1); err != nil {
				t.Error(err)
			}
			return ahead.waiter.Reached()
		}
	}
	res := applyTurn(t, late, save(nil))
	if f, there := fileIn(harnessSet(t, behind), path); there || len(res.Standing) != 0 {
		t.Errorf("the set holds %q (%t) and the save answered %+v; want the job's own note gone", f.Content, there, res.Standing)
	}
}

// A TEXT THE JOB SAYS IT MERGED STAYS BESIDE THE SET while a note of the same capture is
// kept nowhere: what it said may have moved into that one. It goes with the first save
// that keeps every note.
//
// Mutation, red: have it go with the note at its own path.
func TestAMergedTextStaysWhileANoteIsKeptNowhere(t *testing.T) {
	t.Parallel()
	const deleted, merged = "memory/a.md", "memory/b.md"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory(deleted, nil, some("given"))))
	launched, turn := readAt(t, n), newTurnID()
	applyTurn(t, w, turnOf(newTurnID(), memory(merged, nil, some("theirs"))))
	save := func(files ...executorkeep.FileChange) executordomain.HarnessTurn {
		ht := savedBy("l1", turn, true, files...)
		ht.SetAt = launched
		return ht
	}
	applyTurn(t, w, save(memory(merged, nil, some("moves"))))
	deletes(t, w, deleted)
	past := []executordomain.HarnessUnmergedText{{Path: merged, Digest: executorkeep.FileDigest("moves")}}
	says := save(memory(deleted, some("given"), some("moves here")), memory(merged, nil, some("theirs, merged")))
	says.Job.Handed = map[string]executordomain.HandedText{merged: {Digest: executorkeep.FileDigest("theirs"), Merged: true}}
	says.Job.Past = past
	res := applyTurn(t, w, says)
	if f, _ := fileIn(harnessSet(t, n), merged); f.Content != "theirs, merged" || len(unmergedOf(t, n)) != 2 {
		t.Fatalf("the note holds %q, beside it %+v; want the merge, and both texts it holds still kept", f.Content, unmergedOf(t, n))
	}
	knows := save(memory(deleted, some("given"), some("moves here, needed still")))
	knows.Job.Deleted = map[string]int64{deleted: res.Standing[0].Deleted}
	knows.Job.Past = append(past, executordomain.HarnessUnmergedText{Path: merged, Digest: executorkeep.FileDigest("theirs")})
	knows.Job.Handed = map[string]executordomain.HandedText{deleted: {Merged: true}}
	applyTurn(t, w, knows)
	if len(unmergedOf(t, n)) != 0 {
		t.Errorf("with every note kept a text is still beside the set: %+v", unmergedOf(t, n))
	}
}

// A TEXT HELD BACK FOR A PERSON'S DELETE IS KEPT BESIDE THE SET ONCE ITS JOB KNOWS OF THE
// DELETE and another's stands in its place: it was kept nowhere before.
//
// Mutation, red: write a saved copy as the text is held back, which says it was.
func TestAHeldTextIsKeptOnceItsJobKnows(t *testing.T) {
	t.Parallel()
	const path = "memory/a.md"
	n := newWriteNode(t, openExecutorLog(t), "node-a")
	objects, _ := sessionStore(t, "k1")
	w := harnessWriter(t, n, objects)
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("given"))))
	ht := savedBy("l1", newTurnID(), true, memory(path, some("given"), some("ours")))
	ht.SetAt = readAt(t, n)
	deletes(t, w, path)
	res := applyTurn(t, w, ht)
	if len(res.Standing) != 1 || len(unmergedOf(t, n)) != 0 {
		t.Fatalf("the save answered %+v and keeps %+v; want the delete, and nothing kept", res.Standing, unmergedOf(t, n))
	}
	applyTurn(t, w, turnOf(newTurnID(), memory(path, nil, some("a new note"))))
	ht.Job.Deleted = map[string]int64{path: res.Standing[0].Deleted}
	applyTurn(t, w, ht)
	if kept := unmergedTexts(t, n)[path]; !slices.Equal(kept, []string{"ours"}) {
		t.Errorf("beside the set is %q; want the job's own text", kept)
	}
}
