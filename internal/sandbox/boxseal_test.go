package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// sealedLog is the fleet's sealed boxes as the coordinator reaches them: the
// log's rows by turn and the store's objects by key.
type sealedLog struct {
	mu       sync.Mutex
	off      string
	tooLarge bool
	objects  map[string][]byte
	rows     map[string]executorkeep.BoxArchiveRow
	released []string
	// ended is the turns that are over, whose hold of a box is none.
	ended map[string]bool
	// readErr, takeErr and openErr fail that call, and breaksOff each object's read once
	// some of it came; opened counts the opens.
	readErr, takeErr, openErr, breaksOff error
	opened                               int
	// naming, where set, is called as a box is named, before it is.
	naming func()
}

func newSealedLog() *sealedLog {
	return &sealedLog{objects: map[string][]byte{}, rows: map[string]executorkeep.BoxArchiveRow{},
		ended: map[string]bool{}}
}

func (l *sealedLog) Sealing(context.Context) (int64, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return 12 << 30, l.off
}

func (l *sealedLog) Put(_ context.Context, _, _ string, archive io.ReadCloser) (objstore.Object, error) {
	defer func() { _ = archive.Close() }()
	body, err := io.ReadAll(archive)
	if err != nil {
		return objstore.Object{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.tooLarge {
		return objstore.Object{}, ErrBoxArchiveTooLarge
	}
	key := objstore.KeyAt(time.Now())
	l.objects[key.String()] = body
	return objstore.Object{Key: key, Size: int64(len(body))}, nil
}

func (l *sealedLog) Name(_ context.Context, row executorkeep.BoxArchiveRow, _ int64) error {
	if l.naming != nil {
		l.naming()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, named := l.rows[row.Turn]; named {
		return ErrNoBoxArchive
	}
	l.rows[row.Turn] = row
	return nil
}

func (l *sealedLog) Read(_ context.Context, _, turn string) (executorkeep.BoxArchiveRow, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	row, ok := l.rows[turn]
	switch {
	case l.readErr != nil:
		return executorkeep.BoxArchiveRow{}, l.readErr
	case !ok:
		return executorkeep.BoxArchiveRow{}, ErrNoBoxArchive
	}
	return row, nil
}

// Take is the log's take: a box another live turn took is that turn's, one taken by this
// turn is taken again, and each counts.
func (l *sealedLog) Take(_ context.Context, row executorkeep.BoxArchiveRow, by string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	now, ok := l.rows[row.Turn]
	switch {
	case l.takeErr != nil:
		return l.takeErr
	case !ok:
		return ErrNoBoxArchive
	case now.TakenBy != "" && now.TakenBy != by && !l.ended[now.TakenBy]:
		return ErrBoxArchiveTaken
	}
	now.TakenBy, now.Tries, now.Version = by, now.Tries+1, now.Version+1
	l.rows[row.Turn] = now
	return nil
}

// Return is the log's return: of a box another turn took, nothing.
func (l *sealedLog) Return(ctx context.Context, row executorkeep.BoxArchiveRow, by string, tries int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	now, ok := l.rows[row.Turn]
	if !ok || now.TakenBy != "" && now.TakenBy != by || ctx.Err() != nil {
		return ctx.Err()
	}
	now.TakenBy, now.Tries, now.Version = "", tries, now.Version+1
	l.rows[row.Turn] = now
	return nil
}

// opens is how often an object was opened.
func (l *sealedLog) opens() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.opened
}

// set changes what l answers.
func (l *sealedLog) set(change func(l *sealedLog)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change(l)
}

func (l *sealedLog) Open(_ context.Context, row executorkeep.BoxArchiveRow) (io.ReadCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.opened++
	body, ok := l.objects[row.Object.Key.String()]
	switch {
	case l.openErr != nil:
		return nil, l.openErr
	case !ok:
		return nil, ErrBoxArchiveMissing
	case l.breaksOff != nil:
		return io.NopCloser(io.MultiReader(strings.NewReader(string(body[:1])), iotest.ErrReader(l.breaksOff))), nil
	}
	return io.NopCloser(strings.NewReader(string(body))), nil
}

func (l *sealedLog) Release(_ context.Context, row executorkeep.BoxArchiveRow, reason executorkeep.BoxRelease) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.rows, row.Turn)
	l.released = append(l.released, row.Turn+"/"+string(reason))
	return nil
}

func (l *sealedLog) row(turn string) (executorkeep.BoxArchiveRow, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	row, ok := l.rows[turn]
	return row, ok
}

func (l *sealedLog) releases() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.released)
}

// sealingProvider is a [keepingProvider] whose kept boxes' homes are sealed and
// restored: a home is its box's id, and a restored box records what it was
// restored from.
type sealingProvider struct {
	*keepingProvider

	mu       sync.Mutex
	restored map[string]string
	// hold, where set, holds each seal until its context ends, saying on began
	// that it started.
	hold       bool
	began      chan struct{}
	restoreErr error
	// onRestored and onNew, where set, are handed each box a restore made, and each other
	// one, as it is made ([newSealedRig]); restoring says a restore makes one now.
	onRestored, onNew func(box *FakeSandbox)
	restoring         bool
	// gate, where set, holds each seal until it is closed, saying on began
	// that it started, then seals as usual.
	gate chan struct{}
}

func (p *sealingProvider) SealBox(ctx context.Context, id string, w io.Writer) (SealedHome, error) {
	if p.hold {
		p.began <- struct{}{}
		<-ctx.Done()
		return SealedHome{}, ctx.Err()
	}
	if p.gate != nil {
		p.began <- struct{}{}
		select {
		case <-p.gate:
		case <-ctx.Done():
			return SealedHome{}, ctx.Err()
		}
	}
	if _, err := io.WriteString(w, "home of "+id); err != nil {
		return SealedHome{}, err
	}
	return SealedHome{Base: executorkeep.BoxBaseDelta, BaseKey: strings.Repeat("c", 64),
		End: boxEnd{Entries: 1, Bytes: int64(len("home of " + id))}}, nil
}

func (p *sealingProvider) RestoreBox(ctx context.Context, spec Spec, _ []SetupStep, _ executorkeep.BoxArchiveRow,
	archive io.Reader) (Sandbox, error) {

	body, err := io.ReadAll(archive)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	restoreErr := p.restoreErr
	p.mu.Unlock()
	if restoreErr != nil {
		return nil, restoreErr
	}
	p.restoring = true
	box, err := p.Create(ctx, spec)
	p.restoring = false
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.restored[box.ID()] = string(body)
	return box, nil
}

// restoreFails has every restore fail with err, nil for none.
func (p *sealingProvider) restoreFails(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.restoreErr = err
}

func (p *sealingProvider) restoredFrom(box string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.restored[box]
}

// sealingNode is a [keepingNode] whose cell seals and restores, on sealed.
//
//fixedwait:bubble
func sealingNode(t *testing.T, budget int64) (*coordRig, *conversationLog, *sealingProvider, *keptStore,
	*keptMeterSpy, *Manager, *sealedLog) {

	t.Helper()
	var sealer *sealingProvider
	rig, logbook, _, store, meter, m := keepingNodeOf(t, budget, func(p *keepingProvider) Provider {
		sealer = &sealingProvider{keepingProvider: p, restored: map[string]string{}, began: make(chan struct{})}
		return sealer
	})
	sealed := newSealedLog()
	rig.coordinator.kept.archives = sealed
	return rig, logbook, sealer, store, meter, m, sealed
}

// keptFor keeps turnID's box as its settled ending does, after a launch
// continuing base, and ends the turn with its session kept: the box waits for
// the conversation's next turn, which continues the row it answers.
func keptFor(t *testing.T, rig *coordRig, m *Manager, logbook *conversationLog, turnID string,
	base executorkeep.TurnRow) (KeptBox, executorkeep.TurnRow) {

	t.Helper()
	launchBase(t, rig, m, logbook, turnID, base, nil)
	run := settled(rig, turnID)
	if !rig.coordinator.keepBox(t.Context(), run) {
		t.Fatalf("%s's box was not kept", turnID)
	}
	finish(t, rig, turnID)
	rig.coordinator.syncSeat(t.Context(), "swe")
	_, records := keeperAndRecordsIn(m, Placement(run.Placement))
	r, ok, err := recordOf(t.Context(), records, turnID)
	if err != nil || !ok {
		t.Fatalf("no record keeps %s's box", turnID)
	}
	return r, logbook.endedTurn(t, turnID, "s-"+turnID, turnID+"'s")
}

// evict evicts every kept box from the node's budget, as a launch needing all
// of it does, and runs the seal of each queued, one at a time.
func evict(t *testing.T, rig *coordRig) {
	t.Helper()
	c := rig.coordinator
	c.roomFor(t.Context(), c.mgr(), c.diskKeeperOf(Direct), c.keptBudget())
	for {
		job, sealCtx := c.nextSeal(t.Context())
		if job == nil {
			return
		}
		c.sealKept(t.Context(), sealCtx, job)
	}
}

// restoringTurn is the next turn's launch continuing base with every lead, the
// sealed box sealed handed as its caller read it.
func restoringTurn(t *testing.T, rig *coordRig, m *Manager, logbook *conversationLog, turnID string,
	base executorkeep.TurnRow, sealed *executorkeep.BoxArchiveRow, decided *[]LaunchDecision) {

	t.Helper()
	req := restoringRequest(t, rig, logbook, turnID, base, sealed)
	if decided != nil {
		req.Decided = func(d LaunchDecision) { *decided = append(*decided, d) }
	}
	if _, err := rig.coordinator.Launch(t.Context(), m, req); err != nil {
		t.Fatalf("launching %s: %v", turnID, err)
	}
}

// restoringRequest is [restoringTurn]'s launch request, with the leads its
// runner writes for the box this node keeps of base or the sealed one its
// caller read ([runnerWrote]).
func restoringRequest(t *testing.T, rig *coordRig, logbook *conversationLog, turnID string,
	base executorkeep.TurnRow, sealed *executorkeep.BoxArchiveRow) LaunchRequest {

	t.Helper()
	req := continuingBase(turnID, frozenReadOf(logbook, base))
	req.Session = runnerWrote(t, rig, req.Base, req.Turn.TurnID, sealed)
	return req
}

// A KEPT BOX THE BUDGET EVICTS IS SEALED AND MOVES WITH ITS CONVERSATION: its
// home streams into an object named on the log for its turn, with what its
// keep left out, the box deleted and its record forgotten; the next turn,
// finding no box of its last turn here, restores the sealed home into a new
// box, hands the restored lead, counts `restored`, and releases the sealed box
// once its run is attached.
//
// Mutation: delete the evicted box rather than seal it, keep the record, skip
// the restore, or release the row before the run is attached, and this goes
// red.
func TestAnEvictedKeptBoxIsSealedAndRestoredForItsNextTurn(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, meter, m, sealed := sealingNode(t, 32<<30)
		kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		evict(t, rig)

		row, named := sealed.row("t2")
		if !named || row.Handle != "swe" || row.Base != executorkeep.BoxBaseDelta ||
			!slices.Equal(row.LeftOut, []string{"repo/.env"}) || row.Setup != "setup-1" {
			t.Fatalf("the sealed box was named %+v (%v), want t2's with its keep's left-out paths", row, named)
		}
		if !slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Error("the sealed box was left on the node's disk")
		}
		if r, ok := store.record(kept.Box); ok {
			t.Errorf("the sealed box's record stayed: %+v", r)
		}
		if got := meter.sealedBases(); !slices.Equal(got, []string{"delta"}) {
			t.Errorf("the seals were counted %v, want one delta", got)
		}

		var decided []LaunchDecision
		restoringTurn(t, rig, m, logbook, "t3", ended, &row, &decided)
		box := rig.get("t3").SandboxID
		if from := provider.restoredFrom(box); from != "home of "+kept.Box {
			t.Fatalf("the next turn ran in %s restored from %q, want the sealed home of %s", box, from, kept.Box)
		}
		started := rig.runner.Started()
		if last := started[len(started)-1]; last.Brief != "your last turn's home, moved into a new box, then the fresh brief" {
			t.Errorf("the next turn was handed %q, want the restored lead", last.Brief)
		}
		if len(decided) != 1 || !decided[0].InPlace || !decided[0].Restored {
			t.Errorf("the launch's caller was told %+v, want the base continued in its restored home", decided)
		}
		if got := sealed.releases(); !slices.Equal(got, []string{"t2/restored"}) {
			t.Errorf("the sealed box was released %v, want once, restored", got)
		}
		if got := meter.said(); !slices.Equal(got, []string{"fresh/not_kept", "restored/"}) {
			t.Errorf("the next turns' boxes were counted %v", got)
		}
	})
}

// A RESTORED BOX IS AS OLD AS THE BOX IT WAS SEALED FROM: its home, checkouts
// included, is that box's, so its row is dated at that box's first launch
// ([BoxRef.Since]), never the restore's. Dated anew, a box moved by a seal and
// a restore before each bound would never age past [KeptBoxMaxAge], and its
// pushes would outlive Gitlet's grace.
//
// Mutation: attach the restored box without the sealed row's date, and this
// goes red.
func TestARestoredBoxIsAsOldAsTheBoxItWasSealedFrom(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, _, m, sealed := sealingNode(t, 32<<30)
		launched := rig.now
		_, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		evict(t, rig)
		row, named := sealed.row("t2")
		if !named || !row.BoxSince.Equal(launched) {
			t.Fatalf("the sealed box was named %+v (%v), want it dated at its launch %v", row, named, launched)
		}
		rig.now = rig.now.Add(time.Hour)
		restoringTurn(t, rig, m, logbook, "t3", ended, &row, nil)
		if got := rig.get("t3"); got.SandboxID == "" || !got.BoxSince.Shown().Equal(launched) {
			t.Errorf("the restored box %q is dated %v, want its sealed box's first launch %v",
				got.SandboxID, got.BoxSince, launched)
		}
	})
}

// A BOX CHAINED THROUGH A SEAL AND A RESTORE STILL AGES OUT AT [KeptBoxMaxAge]
// FROM ITS FIRST LAUNCH: the restored turn's box is kept, and continued in,
// only until the box it was sealed from would have been that old, however
// late the restore came. The age is read by both judges a next turn meets:
// the keep at the turn's end and the relaunch's [PriorBox.ContinuesIn].
//
// Mutation: date the restored box at its restore, and at its first launch's
// bound it is still kept and continued in, so this goes red.
func TestABoxChainedThroughASealAndARestoreAgesOutFromItsFirstLaunch(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, _, m, sealed := sealingNode(t, 32<<30)
		launched := rig.now
		_, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		evict(t, rig)
		row, named := sealed.row("t2")
		if !named {
			t.Fatal("the evicted box was not sealed")
		}
		rig.now = rig.now.Add(KeptBoxMaxAge / 2)
		restoringTurn(t, rig, m, logbook, "t3", ended, &row, nil)
		run := settled(rig, "t3")
		prior := PriorBox{SandboxID: run.SandboxID, Placement: run.Placement, Harness: run.Harness,
			Status: StatusResumed, LaunchNode: run.LaunchNode, Since: run.BoxSince}
		spec := Spec{Placement: Placement(run.Placement), Harness: run.Harness}
		for _, at := range []struct {
			name  string
			now   time.Time
			young bool
		}{
			{"a microsecond short of its first launch's bound", launched.Add(KeptBoxMaxAge - time.Microsecond), true},
			{"its first launch's bound", launched.Add(KeptBoxMaxAge), false},
		} {
			rig.now = at.now
			now, err := rig.pending.RunsNow(t.Context())
			if err != nil {
				t.Fatalf("reading the runs bucket's clock: %v", err)
			}
			if why := rig.coordinator.keepable(run, now); (why == "") != at.young {
				t.Errorf("at %s the restored box is kept %v (%q), want %v", at.name, why == "", why, at.young)
			}
			if continues := prior.ContinuesIn(spec, now); continues != at.young {
				t.Errorf("at %s a relaunch continues in the restored box %v, want %v", at.name, continues, at.young)
			}
		}
	})
}

// A TAKE ON THE NODE STOPS ITS BOX'S SEAL and continues in the box as it
// stands: an eviction's seal is background work, and a next turn that comes
// before it is named takes the box in place, nothing named on the log.
//
// Mutation: let the take continue without stopping the seal, or drop the box
// at a seal stopped, and this goes red.
func TestATakeOnTheNodeStopsItsBoxsSealAndContinuesInPlace(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, meter, m, sealed := sealingNode(t, 32<<30)
		kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		provider.hold = true
		c := rig.coordinator
		c.roomFor(t.Context(), c.mgr(), c.diskKeeperOf(Direct), c.keptBudget())
		job, sealCtx := c.nextSeal(t.Context())
		if job == nil {
			t.Fatal("the evicted box was not queued to seal")
		}
		go c.sealKept(t.Context(), sealCtx, job)
		<-provider.began

		restoringTurn(t, rig, m, logbook, "t3", ended, nil, nil)
		if got := rig.get("t3").SandboxID; got != kept.Box {
			t.Fatalf("the next turn ran in %s, want the box being sealed, %s", got, kept.Box)
		}
		c.kept.mu.Lock()
		_, sealing := c.kept.sealing[kept.Box]
		c.kept.mu.Unlock()
		if sealing {
			t.Error("the box's seal still ran once its take continued in it")
		}
		if _, named := sealed.row("t2"); named {
			t.Error("the box was named on the log under its take")
		}
		if slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Error("the stopped seal deleted the box its take continues in")
		}
		if got := meter.said(); !slices.Equal(got, []string{"fresh/not_kept", "in_place/"}) {
			t.Errorf("the next turns' boxes were counted %v", got)
		}
	})
}

// A BOX NOT SEALED IS DELETED AT ITS EVICTION, its next turn told why: one past
// the bound a sealed box is held to (`too_large`), or any while the fleet seals
// none (its objects on the broker, or a log reader that reads no sealed box),
// which is evicted as before.
//
// Mutation: keep a box past the bound, or seal one with sealing off, and this
// goes red.
func TestABoxNotSealedIsDeletedAtItsEviction(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tooLarge bool
		off      string
		want     executorkeep.BoxLoss
	}{
		"past the bound":       {tooLarge: true, want: executorkeep.BoxTooLarge},
		"while sealing is off": {off: "the company's objects live on the broker", want: executorkeep.BoxEvicted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				sealed.tooLarge, sealed.off = tc.tooLarge, tc.off
				evict(t, rig)
				if _, named := sealed.row("t2"); named {
					t.Error("the box was named on the log")
				}
				if !slices.Contains(provider.KilledIDs(), kept.Box) {
					t.Error("the box was left on the node's disk")
				}
				if r, ok := store.record(kept.Box); !ok || r.Gone != tc.want {
					t.Errorf("its record = %+v (%v), want its tombstone saying %s", r, ok, tc.want)
				}
			})
		})
	}
}

// A RESTORE CUT SHORT IS FINISHED BY ITS TURN'S RELAUNCH: the take names the
// turn on the log before anything is restored, so a launch that dies between
// the two leaves the box taken by its turn, which takes it again; another
// turn, while the first lives, finds it taken.
//
// Mutation: refuse a take the turn holds already, and the relaunch starts
// fresh; accept another turn's, and two turns restore one box.
func TestARestoreCutShortIsFinishedByItsTurnsRelaunch(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, meter, m, sealed := sealingNode(t, 32<<30)
		kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		evict(t, rig)
		row, _ := sealed.row("t2")
		// THE FIRST LAUNCH OF t3 took the box and died before restoring it.
		if err := sealed.Take(t.Context(), row, "t3"); err != nil {
			t.Fatalf("Take: %v", err)
		}
		restoringTurn(t, rig, m, logbook, "t4", ended, &row, nil)
		if got := meter.said(); got[len(got)-1] != "fresh/taken" {
			t.Errorf("a turn finding the box another live turn took was counted %v, want fresh/taken", got)
		}
		finish(t, rig, "t4")
		rig.coordinator.syncSeat(t.Context(), "swe")

		restoringTurn(t, rig, m, logbook, "t3", ended, &row, nil)
		if from := provider.restoredFrom(rig.get("t3").SandboxID); from != "home of "+kept.Box {
			t.Fatalf("the relaunch ran in a box restored from %q, want the sealed home", from)
		}
	})
}

// A SEALED BOX THAT CANNOT BE RESTORED IS RELEASED, its next turn in a new box
// and told why: its object gone (`missing`), one that does not open as its row's
// or that the untar refuses (`corrupt`), or this node's cached home not the one
// it is held against (`mismatch`). One that may be restored yet is not
// ([TestTheThirdFailedRestoreMakesANewBoxBesideTheSealedOne]).
//
// Mutation: keep a corrupt box, and this goes red.
func TestASealedBoxThatCannotBeRestoredIsReleased(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fail    error
		gone    bool
		release string
		counts  string
	}{
		"its object gone": {gone: true, release: "t2/missing", counts: "fresh/archive_missing"},
		"not its row's":   {fail: ErrBoxArchiveCorrupt, release: "t2/corrupt", counts: "fresh/archive_missing"},
		"refused by the untar": {fail: fmt.Errorf("%w: a fifo", errUntarRefused), release: "t2/corrupt",
			counts: "fresh/archive_missing"},
		"another cached home": {fail: ErrBoxBaseMismatch, release: "t2/mismatch", counts: "fresh/mismatch"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, meter, m, sealed := sealingNode(t, 32<<30)
				_, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				evict(t, rig)
				row, _ := sealed.row("t2")
				if tc.gone {
					sealed.mu.Lock()
					delete(sealed.objects, row.Object.Key.String())
					sealed.mu.Unlock()
				}
				provider.mu.Lock()
				provider.restoreErr = tc.fail
				provider.mu.Unlock()
				restoringTurn(t, rig, m, logbook, "t3", ended, &row, nil)
				if from := provider.restoredFrom(rig.get("t3").SandboxID); from != "" {
					t.Fatalf("the next turn ran in a box restored from %q", from)
				}
				var want []string
				if tc.release != "" {
					want = []string{tc.release}
				}
				if got := sealed.releases(); !slices.Equal(got, want) {
					t.Errorf("the sealed box was released %v, want %v", got, want)
				}
				if got := meter.said(); got[len(got)-1] != tc.counts {
					t.Errorf("the next turn's box was counted %v, want %s last", got, tc.counts)
				}
			})
		})
	}
}

// A SECOND SEAL WAITS FOR THE FIRST: the node seals at most SealsAtOnce boxes
// at once, whoever starts them, which is the one seal its memory lines count.
//
// Mutation: start a seal without holding one of the node's, and this goes red.
func TestASecondSealWaitsForTheFirst(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, _, m, _ := sealingNode(t, 32<<30)
		keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		keptFor(t, rig, m, logbook, "u2", logbook.endedTurn(t, "c1", "s-other", "c1's"))
		provider.hold = true
		c := rig.coordinator
		c.roomFor(t.Context(), c.mgr(), c.diskKeeperOf(Direct), c.keptBudget())
		first, firstCtx := c.nextSeal(t.Context())
		second, secondCtx := c.nextSeal(t.Context())
		if first == nil || second == nil {
			t.Fatal("the two evicted boxes were not both queued to seal")
		}
		go c.sealKept(t.Context(), firstCtx, first)
		<-provider.began
		go c.sealKept(t.Context(), secondCtx, second)
		synctest.Wait()
		select {
		case <-provider.began:
			t.Fatal("a second seal began while the first held the node's one")
		default:
		}
		first.cancel()
		<-first.done
		<-provider.began
		second.cancel()
		<-second.done
	})
}

// A LAUNCH WAITS FOR ONE OF ITS NODE'S RESTORES, at most RestoreWait: one
// freed while it waits restores its box; one that stays busy past the wait
// ends it, the sealed box neither taken nor released, for its message to wait.
//
// Mutation: restore past the node's restores, wait without bound, take the box first or
// start in a new one, and this goes red.
func TestALaunchWaitsForOneOfItsNodesRestoresAtMostTheWait(t *testing.T) {
	t.Parallel()
	for name, freed := range map[string]bool{"freed while it waits": true, "busy past the wait": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, meter, m, sealed := sealingNode(t, 32<<30)
				kept, ended := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				evict(t, rig)
				row, _ := sealed.row("t2")
				release, err := rig.coordinator.holdRestore(t.Context())
				if err != nil {
					t.Fatalf("holding the node's one restore: %v", err)
				}
				began := time.Now()
				launched := make(chan error, 1)
				req := restoringRequest(t, rig, logbook, "t3", ended, &row)
				go func() {
					_, err := rig.coordinator.Launch(t.Context(), m, req)
					launched <- err
				}()
				synctest.Wait()
				if freed {
					release()
				}
				err = <-launched
				waited := time.Since(began)
				if !freed {
					if left, _ := sealed.row("t2"); !errors.Is(err, ErrSealedWaits) || waited != RestoreWait ||
						left.Tries != 0 || left.TakenBy != "" || len(sealed.releases()) != 0 {
						t.Errorf("a launch waiting %v on busy restores ended with %v, the sealed box %+v, released %v; "+
							"want it over after %v, the box untouched", waited, err, left, sealed.releases(), RestoreWait)
					}
					release()
					return
				}
				from, counted := provider.restoredFrom(rig.get("t3").SandboxID), meter.said()
				if err != nil || from != "home of "+kept.Box || waited >= RestoreWait || counted[len(counted)-1] != "restored/" {
					t.Errorf("a launch whose restore freed after %v = %v, in a box restored from %q, counted %v; "+
						"want the sealed home", waited, err, from, counted)
				}
			})
		})
	}
}
