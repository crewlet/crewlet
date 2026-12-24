package engine

import (
	"context"
	"errors"
	"io"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE STORE A TAKE MEANS NOTHING WITHOUT REACHES THE LOG'S WRITER, which alone
// decides by it, however the take gets there: applied at once, its store sealed
// or left out; or after a wait, its store copied to a fresh key, gone, or never
// filed since an earlier take's waits. A take that waited is of an entry version
// a build that would drop the field leaves waiting.
//
// What the turn left of the store's files goes with the store's change, and is named
// no more where that is left out: a writer refuses a file beside no change.
//
// Mutations, each red: name it still where the store is not sealed, or where its
// object is gone; leave it off the apply, out of the waiting record, or off
// what a record opens to; or file it under version 1.
func TestTheStoreATakeIsKeptWithReachesTheWriter(t *testing.T) {
	t.Parallel()
	const at, content = "db/state.sqlite", "a store's bytes"
	kept := []executorkeep.Together{{Path: at, Digest: executorkeep.FileDigest(content), With: []string{"t1.md", "left.md"}},
		{Path: "db/other.sqlite", With: []string{"other"}}}
	take := func(r *pendingRig, turn, content string, base *executorkeep.FileBase) sandbox.MemoryCapture {
		c := r.run(turn)
		digest := executorkeep.FileDigest(content)
		c.Changes = append(c.Changes, executorkeep.FileChange{Path: at, Kind: executorkeep.FileMemory, Base: base,
			Format: executorkeep.WholeFile.Name(), Digest: digest, Size: int64(len(content)), Binary: true})
		c.Together, c.Beside = kept, map[string]string{"left.md": "d"} // which the turn was given and left
		c.Stores = map[string]*sandbox.HarnessStore{at: {Size: int64(len(content)), Digest: digest,
			Open: func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil }}}
		return c
	}
	for name, c := range map[string]struct {
		refuse, lost error // the store's sealing, and its object once it waited
		waits        bool
		ahead        string                     // what an earlier take left of the store, "" for none
		given        string                     // the copy this take was made from, "" for none
		why          executorkeep.LeftOutReason // the store's, "" where it is applied
	}{
		"applied at once":        {},
		"its store not sealed":   {refuse: errors.New("the object store is full"), why: executorkeep.LeftNoRoom},
		"waited":                 {waits: true},
		"waited, its store gone": {waits: true, lost: executordomain.ErrUnreadable, why: executorkeep.LeftUnapplied},
		"behind another's":       {waits: true, ahead: "one", why: executorkeep.LeftChangedMeanwhile},
		"made from another's":    {waits: true, ahead: "one", given: "one"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPendingRig(t)
			r.seals.refuse = c.refuse
			minted := r.now
			r.seals.now = func() time.Time { return minted }
			if c.waits {
				r.log.err = errNoNodeServes
			}
			if c.ahead != "" {
				r.take(take(r, "t0", c.ahead, nil))
			}
			var base *executorkeep.FileBase
			if c.given != "" {
				base = &executorkeep.FileBase{Digest: executorkeep.FileDigest(c.given)}
			}
			r.take(take(r, "t1", content, base))
			if c.waits {
				for _, h := range r.heads() {
					if h.V != coord.HarnessPendingVersion || h.V < 2 {
						t.Errorf("it waits as a record of version %d, which a build with no word of its store reads", h.V)
					}
				}
				if c.lost != nil {
					r.now = r.now.Add(harnessPendingRekey + time.Minute)
				}
				r.log.err, r.log.turns, r.seals.lost = nil, nil, c.lost
				if err := r.drains(); err != nil {
					t.Fatal(err)
				}
			}
			if len(r.log.turns) == 0 {
				t.Fatal("the log was told nothing")
			}
			turn := r.log.turns[len(r.log.turns)-1]
			if !reflect.DeepEqual(turn.Together, kept) {
				t.Errorf("the writer is told the turn is kept with %+v, want %+v", turn.Together, kept)
			}
			if want := map[string]string{"left.md": "d"}; c.why == "" && !maps.Equal(turn.Beside, want) ||
				c.why != "" && len(turn.Beside) != 0 {
				t.Errorf("the writer is told %v beside its changes, want %v with its store and none without", turn.Beside, want)
			}
			files, left := map[string]bool{}, map[string]executorkeep.LeftOutReason{}
			for _, f := range turn.Files {
				files[f.Path] = true
			}
			for _, f := range turn.LeftOut.Files {
				left[f.Path] = f.Why
			}
			wantFiles, wantLeft := map[string]bool{"t1.md": true, at: true}, map[string]executorkeep.LeftOutReason{}
			if c.why != "" {
				delete(wantFiles, at)
				wantLeft[at] = c.why
			}
			if !maps.Equal(files, wantFiles) || !maps.Equal(left, wantLeft) {
				t.Errorf("the writer is handed %v with %v left out, want %v with %v", files, left, wantFiles, wantLeft)
			}
		})
	}
}
