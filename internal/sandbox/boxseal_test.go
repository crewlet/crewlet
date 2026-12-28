package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
)

// sealedLog is the fleet's sealed boxes as the coordinator reaches them: the
// log's rows by turn and the store's objects by key.
type sealedLog struct {
	mu       sync.Mutex
	off      string
	tooLarge bool
	// unread fails [sealedLog.Sealing], putErr each object's upload, and tooFull that of one
	// turn's box.
	unread, putErr error
	tooFull        string
	// uploads, where set, is how long each object's upload runs before it ends.
	uploads  time.Duration
	objects  map[string][]byte
	rows     map[string]executorkeep.BoxArchiveRow
	released []string
	// unbegun is the turns the log does not hold yet, which take no box.
	unbegun map[string]bool
	// readErr, takeErr, returnErr, releaseErr and openErr fail that call, takeLost is the
	// answer of a take that lands, and breaksOff fails each object's read once some of it came;
	// opened counts the opens.
	readErr, takeErr, takeLost, returnErr, releaseErr, openErr, breaksOff error
	opened                                                                int
	// naming, where set, is called as a box is named, before it is.
	naming func()
	// ledger is each object a name landed for. nameErr fails a name, which lands all the
	// same where nameLands; namingErr fails the read of what came of one, and lost is a
	// ledger that no longer reaches back to it. names counts the names asked for.
	ledger             map[string]bool
	nameErr, namingErr error
	nameLands, lost    bool
	names              int
	// minted dates an object's key, where a case needs it on the rig's clock.
	minted time.Time
}

func newSealedLog() *sealedLog {
	return &sealedLog{objects: map[string][]byte{}, rows: map[string]executorkeep.BoxArchiveRow{},
		unbegun: map[string]bool{}, ledger: map[string]bool{}}
}

func (l *sealedLog) Sealing(context.Context) (int64, string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unread != nil {
		return 0, "", l.unread
	}
	return 12 << 30, l.off, nil
}

func (l *sealedLog) Put(ctx context.Context, _, turn string, archive io.ReadCloser) (objstore.Object, error) {
	defer func() { _ = archive.Close() }()
	body, err := io.ReadAll(archive)
	if err != nil {
		return objstore.Object{}, err
	}
	l.mu.Lock()
	uploads := l.uploads
	l.mu.Unlock()
	if uploads > 0 {
		ran := time.NewTimer(uploads) //fixedwait:simulated a slow store takes its time over an upload
		defer ran.Stop()
		select {
		case <-ran.C:
		case <-ctx.Done():
			return objstore.Object{}, ctx.Err()
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.putErr != nil:
		return objstore.Object{}, l.putErr
	case l.tooFull == turn:
		return objstore.Object{}, errors.New("no room left for it")
	case l.tooLarge:
		return objstore.Object{}, ErrBoxArchiveTooLarge
	}
	at := l.minted
	if at.IsZero() {
		at = time.Now()
	}
	key := objstore.KeyAt(at)
	l.objects[key.String()] = body
	return objstore.Object{Key: key, Size: int64(len(body))}, nil
}

func (l *sealedLog) Name(_ context.Context, row executorkeep.BoxArchiveRow, _ int64) error {
	if l.naming != nil {
		l.naming()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names++
	object := row.Object.Key.String()
	held, named := l.rows[row.Turn]
	switch {
	case l.nameErr != nil && !l.nameLands:
		return l.nameErr
	case l.ledger[object] && held.Object.Key != row.Object.Key:
		return errors.New("the name landed, and its row is gone")
	case named && held.Object.Key != row.Object.Key:
		return errors.New("the turn names another box")
	case !l.ledger[object]:
		l.rows[row.Turn], l.ledger[object] = row, true
	}
	return l.nameErr
}

// Naming is what the log says of row's name, as the domain's reader answers it.
func (l *sealedLog) Naming(_ context.Context, row executorkeep.BoxArchiveRow) (executorkeep.BoxNaming, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	held, named := l.rows[row.Turn]
	switch {
	case l.namingErr != nil:
		return "", l.namingErr
	case named && held.Object.Key == row.Object.Key:
		return executorkeep.BoxNamingNamed, nil
	case l.ledger[row.Object.Key.String()]:
		return executorkeep.BoxNamingPassed, nil
	case named:
		return executorkeep.BoxNamingMoot, nil
	case l.lost:
		return executorkeep.BoxNamingUnknown, nil
	}
	return executorkeep.BoxNamingOpen, nil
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

// Take is the log's take: from the turn row says holds the box, or again by the one that
// holds it, and each counts.
func (l *sealedLog) Take(_ context.Context, row executorkeep.BoxArchiveRow, by string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	now, ok := l.rows[row.Turn]
	switch {
	case l.takeErr != nil:
		return l.takeErr
	case !ok:
		return ErrNoBoxArchive
	case l.unbegun[by] || now.TakenBy != by && now.TakenBy != row.TakenBy:
		return ErrBoxArchiveTaken
	}
	now.TakenBy, now.Tries, now.Version = by, now.Tries+1, now.Version+1
	l.rows[row.Turn] = now
	return l.takeLost
}

// Return is the log's return: of a box another turn took, or one changed since by read it
// where nobody holds it, nothing.
func (l *sealedLog) Return(ctx context.Context, row executorkeep.BoxArchiveRow, by string, tries int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := cmp.Or(l.returnErr, ctx.Err()); err != nil {
		return err
	}
	now, ok := l.rows[row.Turn]
	if !ok || now.TakenBy != by && (now.TakenBy != "" || now.Version != row.Version) {
		return nil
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

// Release is the log's release: of a box another turn holds than the one row says, nothing.
func (l *sealedLog) Release(_ context.Context, row executorkeep.BoxArchiveRow, reason executorkeep.BoxRelease) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.releaseErr != nil {
		return l.releaseErr
	}
	if now, ok := l.rows[row.Turn]; !ok || now.TakenBy != row.TakenBy {
		return nil
	}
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
	// sealErr is why no box's home can be read.
	sealErr error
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
	if p.sealErr != nil {
		return SealedHome{}, p.sealErr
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
	if !keeps(t, rig.coordinator, run) {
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

// AN ENGINE SEALS NO BOX OF ANOTHER'S ON THE SAME ROOT, whatever its budget: sealed, its work
// would be named on this engine's log, and its box deleted beneath the engine that keeps it.
//
// Mutation: list every engine's records, and this goes red.
func TestAnEngineSealsOnlyItsOwnKeptBoxes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, _, _, m, sealed := sealingNode(t, 32<<30)
		root := t.TempDir()
		m.kept = filesAt(t, root)
		rig.coordinator.SetManager(m) // WHICH KEEPS A COPY
		kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
		theirs, err := NewKeptFiles(root, func() (uuid.UUID, error) { return uuid.UUID{15: 1}, nil })
		if err != nil {
			t.Fatal(err)
		}
		other := kept
		other.Box, other.Turn = "box-theirs", "t9"
		if err := theirs.Keep(t.Context(), other); err != nil {
			t.Fatal(err)
		}
		evict(t, rig)

		if _, named := sealed.row("t2"); !named {
			t.Fatal("the premise: this engine's own box was not sealed")
		}
		if _, named := sealed.row("t9"); named || slices.Contains(provider.KilledIDs(), other.Box) {
			t.Errorf("another engine's box was sealed (%v) or deleted: %v", named, provider.KilledIDs())
		}
		if left, err := theirs.List(t.Context()); err != nil || len(left) != 1 || left[0].Gone != "" {
			t.Errorf("the other engine keeps %+v, %v; want its box as it was", left, err)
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
// Mutation: keep a box past the bound or whose home cannot be read, or seal one
// with sealing off, and this goes red.
func TestABoxNotSealedIsDeletedAtItsEviction(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tooLarge bool
		off      string
		sealErr  error
		want     executorkeep.BoxLoss
	}{
		"past the bound":        {tooLarge: true, want: executorkeep.BoxTooLarge},
		"its home not readable": {sealErr: errors.New("input/output error"), want: executorkeep.BoxEvicted},
		"while sealing is off":  {off: "the company's objects live on the broker", want: executorkeep.BoxEvicted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
				kept, _ := keptFor(t, rig, m, logbook, "t2", logbook.endedTurn(t, "b1", "s-base", "b1's"))
				sealed.tooLarge, sealed.off, provider.sealErr = tc.tooLarge, tc.off, tc.sealErr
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
// the two leaves the box taken by its turn, which takes it again. A turn of
// another conversation that box's turn served waits while the first may still
// restore it, no box made, and starts in a new one once it has: the box is gone
// from the log then, and not before.
//
// Mutation: refuse a take the turn holds already, and the relaunch starts
// fresh; take the box from a run still launching, and two turns restore one box; start
// that one in a new box at once, and it loses a box the first may give back.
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
		if _, err := rig.pending.BeginLaunch(t.Context(), PendingRun{TurnID: "t3", AgentHandle: "swe",
			Status: StatusLaunching, Base: frozenReadOf(logbook, ended)}, rigLease); err != nil {
			t.Fatalf("BeginLaunch: %v", err)
		}
		made := len(meter.said())
		if _, err := rig.coordinator.Launch(t.Context(), m, restoringRequest(t, rig, logbook, "t4", ended,
			&row)); !errors.Is(err, ErrSealedWaits) {
			t.Fatalf("a turn finding the box another turn may be restoring = %v, want its message to wait", err)
		}
		if got := meter.said(); len(got) != made {
			t.Errorf("that turn was counted a box: %v", got[made:])
		}
		if now, _ := sealed.row("t2"); now.TakenBy != "t3" || now.Tries != 1 {
			t.Errorf("that turn left the box %q's at %d tries, want t3's at 1", now.TakenBy, now.Tries)
		}

		restoringTurn(t, rig, m, logbook, "t3", ended, &row, nil)
		if from := provider.restoredFrom(rig.get("t3").SandboxID); from != "home of "+kept.Box {
			t.Fatalf("the relaunch ran in a box restored from %q, want the sealed home", from)
		}
		finish(t, rig, "t3")
		rig.coordinator.syncSeat(t.Context(), "swe")

		restoringTurn(t, rig, m, logbook, "t5", ended, &row, nil)
		if from := provider.restoredFrom(rig.get("t5").SandboxID); from != "" {
			t.Errorf("a turn past the restore ran in a box restored from %q, want a new one", from)
		}
	})
}

// outages are what a seal needs that may not answer: each breaks it on a node, or heals it.
func outages() map[string]func(sealed *sealedLog, logbook *conversationLog, down bool) {
	return map[string]func(sealed *sealedLog, logbook *conversationLog, down bool){
		"whether the company seals boxes": func(sealed *sealedLog, _ *conversationLog, down bool) {
			sealed.set(func(l *sealedLog) {
				if l.unread = nil; down {
					l.unread = errors.New("no answer")
				}
			})
		},
		"the turn's row": func(_ *sealedLog, logbook *conversationLog, down bool) {
			logbook.mu.Lock()
			defer logbook.mu.Unlock()
			logbook.unread = down
		},
		"the object store": func(sealed *sealedLog, _ *conversationLog, down bool) {
			sealed.set(func(l *sealedLog) {
				if l.putErr = nil; down {
					l.putErr = errors.New("no answer")
				}
			})
		},
	}
}

// sealAll runs the sealer until it starts no more, and says how many seals it did.
func sealAll(t *testing.T, c *Coordinator) (seals int) {
	t.Helper()
	for {
		job, sealCtx := c.nextSeal(t.Context())
		if job == nil {
			return seals
		}
		c.sealKept(t.Context(), sealCtx, job)
		seals++
	}
}

// A BUDGET SOMEBODY SET IS NOT PASSED IN AN OUTAGE, the default written down among them: a
// limit written is a promise, to another tenant of the disk or a volume's own size limit. The
// first silence asks the watch for a pass, which has the boxes past the budget go: tried for
// two minutes, sealed where the outage ends by then and else deleted.
//
// Mutations, each red: keep the boxes past it; ask for no pass; delete them at the first
// silence.
func TestABudgetSomebodySetIsNotPassedInAnOutage(t *testing.T) {
	t.Parallel()
	for name, set := range outages() {
		for ends, back := range map[string]time.Duration{"for good": 0, "back within a minute": time.Minute} {
			t.Run(name+", "+ends, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					rig, logbook, provider, _, _, m, sealed := sealingNode(t, 32<<30)
					c := rig.coordinator
					c.mgr().keptOutageBytes = new(c.keptBudget())
					boxes := []KeptBox{askedBox(t, rig, m, logbook, "t2", "b1"), askedBox(t, rig, m, logbook, "u2", "c1")}
					full := func() { c.roomFor(t.Context(), c.mgr(), c.diskKeeperOf(Direct), c.keptBudget()) }
					set(sealed, logbook, true)
					if back > 0 {
						defer time.AfterFunc(back, func() { set(sealed, logbook, false) }).Stop()
					}
					began := time.Now()
					full()
					for len(c.kept.kick) > 0 {
						<-c.kept.kick
					}
					sealAll(t, c)
					if killed := provider.KilledIDs(); slices.Contains(killed, boxes[0].Box) || slices.Contains(killed, boxes[1].Box) {
						t.Fatalf("a box was deleted at the first silence: killed %v", killed)
					}
					if len(c.kept.kick) != 1 {
						t.Fatal("no pass was asked for, so the budget stays passed until the watch's next")
					}
					full()
					sealAll(t, c)
					waited := time.Since(began)
					if least := cmp.Or(back, sealTriedFor); waited < least || waited > least+sealTriedEvery {
						t.Errorf("the boxes went after %v, want %v", waited, least)
					}
					for _, box := range boxes {
						if _, named := sealed.row(box.Turn); named != (back > 0) {
							t.Errorf("%s's box is named on the log: %v, want %v", box.Turn, named, back > 0)
						}
						if !slices.Contains(provider.KilledIDs(), box.Box) {
							t.Errorf("%s's box was kept past the budget somebody set", box.Turn)
						}
					}
				})
			})
		}
	}
}

// AN OUTAGE DELETES NO KEPT BOX where nobody set the budget: where what a seal needs does not
// answer, the boxes past the node's budget stay kept, a next turn free to take one, and one
// more is kept beside them. The first silence ends the pass, and none starts for the budget
// before the watch's next. The node says how many wait, and since the first of it, for its
// alarm. Once it answers, all are sealed, the one tried longest ago first, and none waits.
//
// Mutations, each red: delete the box at any of the three; try every box of the pass; start
// another at once, or not at the watch's next; refuse a turn's box for the budget meanwhile;
// count the wait from the last pass, or go on counting it once the seals work or the boxes are
// within the budget again.
func TestAnOutageDeletesNoKeptBox(t *testing.T) {
	t.Parallel()
	for name, set := range outages() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
				c := rig.coordinator
				first := askedBox(t, rig, m, logbook, "t2", "b1")
				rig.now = rig.now.Add(time.Minute)
				second := askedBox(t, rig, m, logbook, "u2", "c1")
				c.mgr().keptBytes = 1 // both boxes are past it
				full := func() bool { return fits(t, c, c.mgr(), c.diskKeeperOf(Direct), 1) }
				kept := func(when string) {
					t.Helper()
					for _, box := range []KeptBox{first, second} {
						if r, ok := store.record(box.Box); !ok || !r.waiting() || slices.Contains(provider.KilledIDs(), box.Box) {
							t.Errorf("%s: %s's box is %+v (%v), want it kept, waiting for its next turn", when, box.Turn, r, ok)
						}
					}
				}

				set(sealed, logbook, true)
				began := time.Now()
				full()
				if n := sealAll(t, c); n != 1 {
					t.Errorf("a pass that met the outage tried %d seals, want it over at the first", n)
				}
				kept("after the outage's first pass")
				if !full() {
					t.Error("one more box was refused for the budget in the outage")
				}
				if n := sealAll(t, c); n != 0 {
					t.Errorf("%d seals were tried again at once, want none before the next pass", n)
				}

				time.Sleep(KeptWatchEvery)
				full()
				if n := sealAll(t, c); n != 1 {
					t.Errorf("the watch's next pass tried %d seals, want one", n)
				}
				kept("after the outage's second pass")
				if got := c.SealsPutOff(); got.Boxes != 2 || got.Seat != "swe" || !got.Since.Equal(began) || got.Why == "" {
					t.Errorf("the seals waiting are %+v, want both boxes, of swe's, since %s", got, began)
				}
				c.mgr().keptBytes = 32 << 30
				if fits(t, c, c.mgr(), c.diskKeeperOf(Direct), 0); c.SealsPutOff() != (SealsPutOff{}) {
					t.Errorf("within the budget again, the seals waiting are %+v, want none", c.SealsPutOff())
				}
				c.mgr().keptBytes = 1
				time.Sleep(KeptWatchEvery)
				full()
				if n := sealAll(t, c); n != 1 || c.SealsPutOff().Boxes != 2 {
					t.Errorf("past it again, %d seals were tried and %+v wait, want one and both boxes", n, c.SealsPutOff())
				}

				set(sealed, logbook, false)
				var named []string
				sealed.naming = func() {
					for _, turn := range []string{"t2", "u2"} {
						if _, done := sealed.row(turn); done {
							named = append(named, turn)
						}
					}
				}
				time.Sleep(KeptWatchEvery)
				full()
				if n := sealAll(t, c); n != 2 || !slices.Equal(named, []string{"u2"}) {
					t.Errorf("once it answered %d boxes were sealed, %v before the second; want both, u2's first", n, named)
				}
				if killed := provider.KilledIDs(); !slices.Contains(killed, first.Box) || !slices.Contains(killed, second.Box) {
					t.Errorf("the sealed boxes stayed on the disk: killed %v", killed)
				}
				if got := c.SealsPutOff(); got != (SealsPutOff{}) {
					t.Errorf("once all are sealed the seals waiting are %+v, want none", got)
				}
			})
		})
	}
}

// A SHORT DISK DOES NOT WAIT AN OUTAGE OUT: new boxes would stop starting. The longest idle
// box is tried for two minutes, sealed where what it needs answers by then and else deleted;
// the next one shares that time, so a node full of boxes frees its disk in the same two
// minutes. A box only asked for frees nothing and stays kept, on any disk.
//
// Mutations, each red: leave the box of a short disk kept; delete it at the first silence;
// try each box for its own two minutes; delete a box that was only asked for.
func TestAShortDiskDoesNotWaitAnOutageOut(t *testing.T) {
	t.Parallel()
	for name, set := range outages() {
		for ends, back := range map[string]time.Duration{"for good": 0, "back within a minute": time.Minute} {
			t.Run(name+", "+ends, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
					c := rig.coordinator
					boxes := []KeptBox{askedBox(t, rig, m, logbook, "t2", "b1"), askedBox(t, rig, m, logbook, "u2", "c1")}
					set(sealed, logbook, true)
					if back > 0 {
						defer time.AfterFunc(back, func() { set(sealed, logbook, false) }).Stop()
					}
					provider.free = keptFreeFloor - 1
					for _, box := range boxes {
						c.evictKept(t.Context(), c.mgr(), c.keeperOf(Direct), box, false)
					}
					began := time.Now()
					sealAll(t, c)
					waited := time.Since(began)
					if least := cmp.Or(back, sealTriedFor); waited < least || waited > least+sealTriedEvery {
						t.Errorf("the two seals took %v, want %v together", waited, least)
					}
					for _, box := range boxes {
						if _, named := sealed.row(box.Turn); named != (back > 0) {
							t.Errorf("%s's box is named on the log: %v, want %v", box.Turn, named, back > 0)
						}
						if !slices.Contains(provider.KilledIDs(), box.Box) {
							t.Errorf("%s's box was left on the short disk", box.Turn)
						}
						if r, ok := store.record(box.Box); back == 0 && (!ok || r.Gone != executorkeep.BoxEvicted) {
							t.Errorf("%s's record = %+v (%v), want its tombstone saying evicted", box.Turn, r, ok)
						}
					}
				})
			})
		}
	}
	// ONE ONLY ASKED FOR IS NO FREE SPACE TO COME: a pass on a short disk evicts it as any other.
	t.Run("a box asked for, then evicted", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, provider, _, _, m, sealed := sealingNode(t, 32<<30)
			c := rig.coordinator
			kept := askedBox(t, rig, m, logbook, "t2", "b1")
			sealed.set(func(l *sealedLog) { l.putErr = errors.New("no answer") })
			provider.free = keptFreeFloor - 1
			reply := asking(t.Context(), t, c, askOf(kept, nil))
			c.roomFor(t.Context(), c.mgr(), c.diskKeeperOf(Direct), 0)
			sealAll(t, c)
			if got := <-reply; got.Code != BoxArchiveUnsealed || !slices.Contains(provider.KilledIDs(), kept.Box) {
				t.Errorf("answered %+v, the box deleted: %v; want %s, the disk freed", got,
					slices.Contains(provider.KilledIDs(), kept.Box), BoxArchiveUnsealed)
			}
		})
	})
	for room, free := range map[string]int64{"room to spare": 100 * keptFreeFloor, "a short disk": keptFreeFloor - 1} {
		t.Run("a box only asked for, "+room, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, _, m, sealed := sealingNode(t, 32<<30)
				kept := askedBox(t, rig, m, logbook, "t2", "b1")
				sealed.set(func(l *sealedLog) { l.putErr = errors.New("no answer") })
				provider.free = free
				reply := asking(t.Context(), t, rig.coordinator, askOf(kept, nil))
				sealNext(t, rig.coordinator, kept.Box)
				if got := <-reply; got.Code != BoxArchiveLater || slices.Contains(provider.KilledIDs(), kept.Box) {
					t.Errorf("answered %+v, the box deleted: %v; want %s, the box kept", got,
						slices.Contains(provider.KilledIDs(), kept.Box), BoxArchiveLater)
				}
			})
		})
	}
}

// A BOX THAT CANNOT BE STORED HOLDS UP NO OTHER: the store takes every box but the longest
// idle one, whose failed seal reads as an outage. The next pass seals another first, where both
// are past the budget and where one is; the one that cannot be stored stays kept.
//
// Mutations, each red: evict the longest idle whatever became of its last seal; seal them in
// that order.
func TestABoxThatCannotBeStoredHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	for name, fit := range map[string]int64{"both past the budget": 0, "one past it": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, _, store, _, m, sealed := sealingNode(t, 32<<30)
				c := rig.coordinator
				full := askedBox(t, rig, m, logbook, "t2", "b1")
				rig.now = rig.now.Add(time.Minute)
				askedBox(t, rig, m, logbook, "u2", "c1")
				c.mgr().keptBytes = max(1, fit*full.Bytes)
				sealed.set(func(l *sealedLog) { l.tooFull = "t2" })
				for pass, want := range []bool{false, true} {
					c.roomFor(t.Context(), c.mgr(), c.diskKeeperOf(Direct), 0)
					sealAll(t, c)
					if _, named := sealed.row("u2"); named != want {
						t.Errorf("after pass %d u2's box is sealed: %v, want %v", pass+1, named, want)
					}
					time.Sleep(KeptWatchEvery)
				}
				if r, ok := store.record(full.Box); !ok || !r.waiting() {
					t.Errorf("t2's box is %+v (%v), want it kept", r, ok)
				}
			})
		})
	}
}

// A BUDGET ALREADY PASSED IS HELD WHILE THE RUNS CANNOT BE COUNTED, by what the parked ones
// held when they last were: the store their rows are in is silent, so none has parked or ended
// since. No box more is kept meanwhile.
//
// Mutations, each red: evict none; forget the parked ones; keep one more.
func TestAKeptBudgetIsHeldByTheLastCountOfTheParkedBoxes(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, _, _, _, m, sealed := sealingNode(t, 32<<30)
		c := rig.coordinator
		first := askedBox(t, rig, m, logbook, "t2", "b1")
		rig.now = rig.now.Add(time.Minute)
		second := askedBox(t, rig, m, logbook, "u2", "c1")
		c.kept.parked = map[restingBox]int64{{box: "box-parked"}: first.Bytes}
		c.pending = &refusingStore{inner: rig.pending, refuse: []string{"ListActive"}}
		budget := first.Bytes + second.Bytes
		c.mgr().keptBytes = 100 * budget
		if fits(t, c, c.mgr(), c.diskKeeperOf(Direct), 1) {
			t.Error("one more box was kept, the parked ones not counted")
		}
		c.mgr().keptBytes = budget
		c.roomFor(t.Context(), c.mgr(), c.diskKeeperOf(Direct), 0)
		sealAll(t, c)
		_, sealedFirst := sealed.row("t2")
		if _, sealedSecond := sealed.row("u2"); !sealedFirst || sealedSecond {
			t.Errorf("sealed the longest idle: %v, and the other: %v; want the first alone", sealedFirst, sealedSecond)
		}
	})
}

// AN UPLOAD'S OWN LENGTH KEEPS NO BOX PAST A LIMIT, a budget somebody set or the disk's: one
// that takes minutes to fail has its box tried again and then deleted, as one that fails at
// once, and one that neither fails nor ends in six minutes is ended there, its box deleted.
// From the first failure on the node says that they wait, for its alarm.
//
// Mutations, each red: count the tries from the end of each; delete a box at its first slow
// failure; let an upload run as long as it likes; say nothing while a box is tried again.
func TestAnUploadsOwnLengthKeepsNoBoxPastALimit(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		uploads time.Duration
		fails   error
		// first and last are when one box went, and the other.
		first, last time.Duration
	}{
		"each fails after three minutes": {uploads: 3 * time.Minute, fails: errors.New("no answer"),
			first: 6 * time.Minute, last: 9 * time.Minute},
		"each only crawls": {uploads: 10 * time.Hour, first: sealTryMost, last: 2 * sealTryMost},
	} {
		for limit, short := range map[string]bool{"a budget somebody set": false, "a short disk": true} {
			t.Run(name+", "+limit, func(t *testing.T) {
				t.Parallel()
				inBubble(t, func(t *testing.T) {
					rig, logbook, provider, _, _, m, sealed := sealingNode(t, 32<<30)
					c := rig.coordinator
					first := askedBox(t, rig, m, logbook, "t2", "b1")
					rig.now = rig.now.Add(time.Minute)
					second := askedBox(t, rig, m, logbook, "u2", "c1")
					sealed.set(func(l *sealedLog) { l.uploads, l.putErr = tc.uploads, tc.fails })
					if short {
						provider.free = keptFreeFloor - 1
					} else {
						c.mgr().keptOutageBytes = new(c.keptBudget())
					}
					// THE NODE'S SEALER AND WATCH, a pass at each kick, for an hour at most.
					ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
					defer cancel()
					var went []time.Duration
					began := time.Now()
					var waiting atomic.Pointer[SealsPutOff]
					defer time.AfterFunc(tc.first-time.Minute, func() { waiting.Store(new(c.SealsPutOff())) }).Stop()
					for len(went) < 2 && ctx.Err() == nil {
						c.roomFor(ctx, c.mgr(), c.diskKeeperOf(Direct), c.keptBudget())
						for job, sealCtx := c.nextSeal(ctx); job != nil; job, sealCtx = c.nextSeal(ctx) {
							c.sealKept(ctx, sealCtx, job)
							gone := 0
							for _, box := range []KeptBox{first, second} {
								if slices.Contains(provider.KilledIDs(), box.Box) {
									gone++
								}
							}
							for len(went) < gone {
								went = append(went, time.Since(began))
							}
						}
						select {
						case <-c.kept.kick:
						case <-time.After(KeptWatchEvery):
						}
					}
					for i, want := range []time.Duration{tc.first, tc.last} {
						if len(went) <= i || went[i] < want || went[i] > want+3*sealTriedEvery {
							t.Errorf("the boxes went after %v, want about %v and %v", went, tc.first, tc.last)
							break
						}
					}
					if got := waiting.Load(); tc.fails != nil && (got == nil || got.Boxes == 0 || got.Seat != "swe" ||
						!got.Since.Equal(began.Add(tc.uploads))) {
						t.Errorf("a minute before the first box went the seals waiting are %+v, want them said since "+
							"the first failure", got)
					}
				})
			})
		}
	}
}

// A SLOW UPLOAD IS ENDED ONLY FOR BYTES THE NODE WAITS FOR: with none due it runs to its end,
// however long, since it still saves the work, and is ended once the disk runs short. A box
// only asked for is ended for one waiting behind it, and stays kept, its asker told later.
//
// Mutations, each red: end every upload at six minutes; look once only; leave the asked one
// running; delete it.
func TestASlowUploadIsEndedOnlyForBytesTheNodeWaitsFor(t *testing.T) {
	t.Parallel()
	for name, shortAfter := range map[string]time.Duration{"room throughout": 0, "the disk runs short": 20 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, _, _, m, sealed := sealingNode(t, 32<<30)
				c := rig.coordinator
				kept := askedBox(t, rig, m, logbook, "t2", "b1")
				const uploads = time.Hour
				sealed.set(func(l *sealedLog) { l.uploads = uploads })
				if shortAfter > 0 {
					defer time.AfterFunc(shortAfter, func() {
						provider.keepingProvider.mu.Lock()
						defer provider.keepingProvider.mu.Unlock()
						provider.free = keptFreeFloor - 1
					}).Stop()
				}
				began := time.Now()
				c.evictKept(t.Context(), c.mgr(), c.keeperOf(Direct), kept, false)
				sealNext(t, c, kept.Box)
				_, named := sealed.row("t2")
				if ran, want := time.Since(began), cmp.Or(shortAfter, uploads); ran < want || ran > want+sealTriedEvery {
					t.Errorf("the upload ran %v, want %v", ran, want)
				}
				if named != (shortAfter == 0) || !slices.Contains(provider.KilledIDs(), kept.Box) {
					t.Errorf("the box was sealed: %v, want %v, and its space free", named, shortAfter == 0)
				}
			})
		})
	}
	t.Run("a box asked for, one waiting behind it", func(t *testing.T) {
		t.Parallel()
		inBubble(t, func(t *testing.T) {
			rig, logbook, provider, _, _, m, sealed := sealingNode(t, 32<<30)
			c := rig.coordinator
			c.mgr().keptOutageBytes = new(c.keptBudget())
			asked := askedBox(t, rig, m, logbook, "t2", "b1")
			behind := askedBox(t, rig, m, logbook, "u2", "c1")
			sealed.set(func(l *sealedLog) { l.uploads = 10 * time.Hour })
			began := time.Now()
			reply := asking(t.Context(), t, c, askOf(asked, nil))
			c.evictKept(t.Context(), c.mgr(), c.keeperOf(Direct), behind, false)
			sealNext(t, c, asked.Box)
			if ran := time.Since(began); ran != sealTryMost {
				t.Errorf("the asked box's upload ran %v before one that has to go, want %v", ran, sealTryMost)
			}
			if got := <-reply; got.Code != BoxArchiveLater || slices.Contains(provider.KilledIDs(), asked.Box) {
				t.Errorf("answered %+v, the box deleted: %v; want %s, the box kept", got,
					slices.Contains(provider.KilledIDs(), asked.Box), BoxArchiveLater)
			}
		})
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

// A TAKE THAT BEGAN BEFORE THE SEAL WAS QUEUED MAY LAND DURING IT: until the box's name is being
// written, nothing keeps a launch from it, and however the seal ends the box is the taker's.
//
// Mutation: drop the box off the record as the seal was queued with it.
func TestASealLeavesABoxTakenSinceToItsTaker(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*sealingProvider, *conversationLog){
		"sealed": func(*sealingProvider, *conversationLog) {},
		"its home can't be read": func(p *sealingProvider, _ *conversationLog) {
			p.sealErr = errors.New("a file of the home does not read")
		},
		"its session released": func(_ *sealingProvider, logbook *conversationLog) {
			logbook.mu.Lock()
			defer logbook.mu.Unlock()
			delete(logbook.rows, "t2")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inBubble(t, func(t *testing.T) {
				rig, logbook, provider, store, _, m, _ := sealingNode(t, 32<<30)
				c := rig.coordinator
				kept := askedBox(t, rig, m, logbook, "t2", "b1")
				set(provider, logbook)
				c.evictKept(t.Context(), c.mgr(), c.keeperOf(Direct), kept, false)
				job, sealCtx := c.nextSeal(t.Context())
				if job == nil {
					t.Fatal("the premise: no seal was queued")
				}
				if lost, err := store.Take(t.Context(), kept, "t3", ""); err != nil || lost != "" {
					t.Fatalf("Take: %q, %v", lost, err)
				}
				c.sealKept(t.Context(), sealCtx, job)
				if r, ok := store.record(kept.Box); !ok || r.TakenBy != "t3" || r.Gone != "" ||
					slices.Contains(provider.KilledIDs(), kept.Box) {
					t.Errorf("the box has the record %+v (%v) and the deleted are %v; want it the taker's", r, ok,
						provider.KilledIDs())
				}
			})
		})
	}
}

// A SEAL WHOSE NAMING WAS NEVER WRITTEN PUT NO BOX OUT OF REACH: the node needs the box's bytes, its
// record's disk is full until the seal gives up, and a turn that took the box by then keeps it. FULL, as
// that still lets a record go ([closeKept]): one that fails every write lets no box be deleted either.
//
// Mutation: go by the seal having come to that write, and the taker's box is deleted.
func TestASealThatCouldNotWriteItsNamingLeavesABoxTakenSince(t *testing.T) {
	t.Parallel()
	inBubble(t, func(t *testing.T) {
		rig, logbook, provider, store, _, m, sealed := sealingNode(t, 32<<30)
		c := rig.coordinator
		kept := askedBox(t, rig, m, logbook, "t2", "b1")
		c.evictKept(t.Context(), c.mgr(), c.keeperOf(Direct), kept, true)
		job, sealCtx := c.nextSeal(t.Context())
		if job == nil {
			t.Fatal("the premise: no seal was queued")
		}
		began, refused := time.Now(), 0
		store.failKeep = func() (bool, error) { // under the store's lock, so the take is written as one
			if refused++; time.Since(began) >= sealTriedFor {
				taken := store.boxes[kept.Box]
				taken.TakenBy, taken.Cut = "t3", taken.Cut+1
				store.boxes[kept.Box] = taken
			}
			return false, syscall.ENOSPC
		}
		c.sealKept(t.Context(), sealCtx, job)
		if refused < 2 || sealed.names != 0 {
			t.Fatalf("the premise: the naming was refused %d times and the name asked %d; want it tried again and never",
				refused, sealed.names)
		}
		if r, ok := store.record(kept.Box); !ok || r.TakenBy != "t3" || r.Gone != "" ||
			slices.Contains(provider.KilledIDs(), kept.Box) {
			t.Errorf("the box has the record %+v (%v) and the deleted are %v; want it the taker's", r, ok, provider.KilledIDs())
		}
	})
}
