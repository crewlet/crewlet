package compact_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/compact"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// A COMPACTOR IS BUILT WHOLE OR NOT AT ALL: New refuses every missing seam by
// name, all in one error, before anything starts.
func TestACompactorMissingASeamIsRefusedByName(t *testing.T) {
	t.Parallel()
	_, err := compact.New(compact.Options{Limits: gitlet.DefaultLimits})
	if !errors.Is(err, compact.ErrOptions) {
		t.Fatalf("New with no seams = %v, want ErrOptions", err)
	}
	for _, name := range []string{"Cache", "Objects", "Estate", "Maintainers", "NodeID", "LogClock"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("New with no seams = %q, which does not name %s", err, name)
		}
	}
	if strings.Contains(err.Error(), "Limits") {
		t.Errorf("New refused the Limits it was handed: %q", err)
	}
}

// A PLAN NOT DUE IS NOT PLANNED AGAIN UNTIL THE REPOSITORY MOVES: a listed
// repository whose plan finds nothing worth merging is remembered at its row's
// version, so the next pass skips it with no sync and no plan, and a push,
// which moves the version, has it planned again.
//
// Mutation: drop the memory, and the second pass syncs and plans again.
func TestAPlanNotDueIsNotPlannedAgainUntilTheRepositoryMoves(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	x.pushN(2, 4<<10)
	cc := countedOver(x.node().Cache())
	c, rec, _ := x.compactorOf(func(o *compact.Options) {
		o.Cache, o.Estate = cc, &listed{Estate: served{x.fleet}}
	})
	for range 2 {
		if _, err := c.Poll(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if syncs, plans := cc.counts(); syncs != 1 || plans != 1 {
		t.Errorf("two passes over a repository not due and unmoved synced it %d times and planned it %d, "+
			"want once each", syncs, plans)
	}
	x.push(4 << 10)
	if _, err := c.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if syncs, plans := cc.counts(); syncs != 2 || plans != 2 {
		t.Errorf("a pass after a push synced the repository %d times in all and planned it %d, want twice "+
			"each", syncs, plans)
	}
	if n := counter(rec, metrics.CodeCompactRuns, "outcome", string(compact.OutcomeNotDue)); n != 2 {
		t.Errorf("%s{outcome=not_due} = %d, want one a plan made", metrics.CodeCompactRuns, n)
	}
}

// A COMPACTOR THAT CANNOT READ THE PLACEMENT COMPACTS NOTHING: a node that
// cannot tell whether it maintains a repository syncs and builds none of the
// pass's, and logs it once. It asks by the publication's charge, so a
// repository's compactions and publications fall to one node.
//
// Mutation: treat the error as the maintainer, and the pass syncs; or ask by
// the compaction's own charge, and the charge asked is not the publication's.
func TestACompactorThatCannotReadThePlacementCompactsNothing(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	x.pushN(2, 4<<10)
	x.fleet.Declare(t, gitlet.Declared{Name: "other", Settings: gitlettest.Settings()})
	other := x.p.Init()
	x.p.Commit(other, map[string]string{"README.md": "other\n"}, "other")
	if res := x.p.Push(t.Context(), other, x.node().URL()+"/git/other", "main"); res.Err != nil {
		t.Fatalf("the push to other: %s", res)
	}
	cc := countedOver(x.node().Cache())
	placement := errors.New("who serves git cannot be read")
	var asked []int64
	c, _, l := x.compactorOf(func(o *compact.Options) {
		o.Cache, o.Estate = cc, &listed{Estate: served{x.fleet}}
		o.Maintainers = maintainers{err: placement, asked: &asked}
	})
	report, err := c.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.Listed != 2 {
		t.Fatalf("the pass listed %d repositories, want both", report.Listed)
	}
	if syncs, _ := cc.counts(); syncs != 0 || report.Maintained != 0 {
		t.Errorf("a pass that could not read the placement synced %d times and counted %d repositories its "+
			"own, want none", syncs, report.Maintained)
	}
	if n := l.count("code_compaction_maintainer_unknown", `"level":"WARN"`); n != 1 {
		t.Errorf("the pass logged code_compaction_maintainer_unknown %d times, want once:\n%s", n, l)
	}
	cand := x.candidate()
	if want := c.PlacedBy(cand.LiveObjects); len(asked) == 0 || asked[0] != want {
		t.Errorf("the pass asked who maintains the repository by the charges %v, want its maintenance's %d, "+
			"which every loop is placed by", asked, want)
	}
}

// listedGate is a placement that has this node maintain every repository and
// list it among the Gitlet nodes once a case calls list, counting the asks.
type listedGate struct {
	mu     sync.Mutex
	listed bool
	asked  int
}

func (*listedGate) MaintainerOf(charges map[string]int64) (map[string]bool, error) {
	out := map[string]bool{}
	for id := range charges {
		out[id] = true
	}
	return out, nil
}

func (g *listedGate) Listed() (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked++
	return g.listed, nil
}

// list has every later question answered listed.
func (g *listedGate) list() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listed = true
}

// asks is how many times the gate was asked.
func (g *listedGate) asks() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked
}

// kindsRead is a Gitlet whose every listing is empty, counting each kind read
// of it: a compactor's reads, and nothing for its passes to do.
type kindsRead struct {
	compact.Estate
	mu    sync.Mutex
	kinds map[gitlet.ReadKind]int
}

func (k *kindsRead) Read(_ context.Context, q gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.kinds[q.Kind]++
	return gitlet.ReadAnswer{}, nil
}

// read is how many reads of kind it counted.
func (k *kindsRead) read(kind gitlet.ReadKind) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.kinds[kind]
}

// THE LOOPS PASS ONCE THIS NODE IS LISTED, AND NOT BEFORE: an unlisted node
// maintains nothing (internal/estate's Router.Maintainer), and a booting node
// is listed only once its host beats, so an earlier pass would find every
// repository placed elsewhere or nowhere, and log a placement it could read.
// Start's loops ask every compact.ListedRecheck, reading no listing until
// listed, and then pass at the recheck that found it listed, not at their
// first tick a minute on.
//
// Mutation: pass at Start without asking, and the loops list while this node
// is unlisted; wait a tick before the first pass, and no loop has listed at
// the recheck.
func TestTheLoopsPassOnceThisNodeIsListed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := &listedGate{}
		seam := &kindsRead{kinds: map[gitlet.ReadKind]int{}}
		var l logs
		c, err := compact.New(compact.Options{Cache: idleCache{}, Objects: idleObjects{}, Estate: seam,
			Maintainers: gate, NodeID: "git-a", Limits: gitlet.DefaultLimits, LogClock: logClock(time.Now),
			Logger: l.logger()})
		if err != nil {
			t.Fatal(err)
		}
		c.Start()
		defer c.Stop(context.Background())
		kinds := []gitlet.ReadKind{gitlet.ReadCompactionDue, gitlet.ReadPublicationDue, gitlet.ReadExpungeDue}

		// EACH LOOP'S FIRST QUESTION, and its first recheck, unlisted: six,
		// and no listing read.
		time.Sleep(compact.ListedRecheck)
		synctest.Wait()
		if n := gate.asks(); n != 6 {
			t.Errorf("the loops asked whether this node is listed %d times by their first recheck, want each "+
				"loop's first question and its recheck, 6", n)
		}
		for _, kind := range kinds {
			if n := seam.read(kind); n != 0 {
				t.Errorf("the loops read %d %s listings with this node unlisted, want none", n, kind)
			}
		}

		gate.list()
		time.Sleep(compact.ListedRecheck)
		synctest.Wait()
		for _, kind := range kinds {
			if n := seam.read(kind); n != 1 {
				t.Errorf("the loops read %d %s listings at the recheck that found this node listed, want its "+
					"loop's pass at once", n, kind)
			}
		}
	})
}

// idleCache is a cache no pass over empty listings reaches, holding no refused
// layer.
type idleCache struct{ compact.Cache }

func (idleCache) Damaged() []gitlet.RepoRef { return nil }

// idleObjects is an object store nothing of a pass over empty listings
// reaches.
type idleObjects struct{ compact.Uploader }

// A PASS JUDGES ITS MAINTAINERS AGAINST ONE LISTING: a pass asks who maintains
// what ONCE, for every listed repository it must judge (on a node maintaining
// none, every one, since no plan is made to remember), and plans none it does
// not maintain; once the maintainer has found each plan not due at its
// version, a pass asks nothing: a remembered repository costs a lookup.
//
// Mutation: ask who maintains a repository once a repository, and the first
// pass reads the listing twice.
func TestAPassJudgesItsMaintainersAgainstOneListing(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	x.pushN(2, 4<<10)
	x.fleet.Declare(t, gitlet.Declared{Name: "other", Settings: gitlettest.Settings()})
	other := x.p.Init()
	x.p.Commit(other, map[string]string{"README.md": "other\n"}, "other")
	if res := x.p.Push(t.Context(), other, x.node().URL()+"/git/other", "main"); res.Err != nil {
		t.Fatalf("the push to other: %s", res)
	}
	cc := countedOver(x.node().Cache())
	m := &askedMaintainers{}
	c, _, _ := x.compactorOf(func(o *compact.Options) {
		o.Cache, o.Estate, o.Maintainers = cc, &listed{Estate: served{x.fleet}}, m
	})

	report, err := c.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.Listed != 2 {
		t.Fatalf("the pass listed %d repositories, want both", report.Listed)
	}
	if got := m.readings(); len(got) != 1 || len(got[0]) != 2 {
		t.Errorf("a pass over two repositories on a node maintaining neither asked who maintains them %v, want "+
			"once, of both", got)
	}
	if syncs, _ := cc.counts(); syncs != 0 || report.Maintained != 0 {
		t.Errorf("a pass on a node maintaining neither repository synced %d times and counted %d its own, want "+
			"none", syncs, report.Maintained)
	}

	m.setMaintains(true)
	if report, err := c.Poll(t.Context()); err != nil || report.Maintained != 2 || report.Due != 0 {
		t.Fatalf("the pass on their maintainer = %+v, %v; want both planned and found not due", report, err)
	}
	if got := m.readings(); len(got) != 2 || len(got[1]) != 2 {
		t.Errorf("the second pass asked who maintains them %v, want once more, of both", got)
	}
	if _, err := c.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := m.readings(); len(got) != 2 {
		t.Errorf("a pass over two repositories remembered as not due asked who maintains them %v, want nothing "+
			"more", got)
	}
}

// A COMPACTION THE NODE CANNOT HOLD IS ADMITTED WHEN THE NODE GROWS: a build
// the node's memory refuses is counted, never remembered, since the budget is
// read at every pass (a container resized in place moves it); the next pass,
// with no push between, plans it again and, once memory holds it, applies it.
//
// Mutation: remember the refusal as a plan not due, and the second pass skips
// the repository.
func TestACompactionTheNodeCannotHoldIsAdmittedWhenTheNodeGrows(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	x.pushN(gitlet.CompactMinMerge, 4<<10)
	cc := countedOver(x.node().Cache())
	cc.answerAdmissions(noMemory)
	c, rec, _ := x.compactorOf(func(o *compact.Options) { o.Cache = cc })
	report, err := c.Poll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if report.Refused != 1 {
		t.Fatalf("the pass over a repository the node's memory cannot compact reported %+v, want it refused",
			report)
	}
	if n := counter(rec, metrics.CodeCompactRefusals, "reason", "memory"); n != 1 {
		t.Errorf("%s{reason=memory} = %d, want 1", metrics.CodeCompactRefusals, n)
	}
	cc.answerAdmissions(nil)
	report = pollWhileBusy(t, c, rec)
	if report.Compacted != 1 {
		t.Fatalf("the pass once the node holds the build reported %+v, want it compacted", report)
	}
	if live := x.rows().Repo.LivePacks; live != 1 {
		t.Errorf("the repository holds %d live packs after its compaction, want the one output", live)
	}
}

// THE COMPACTION-BEHIND ALARM HOLDS WHILE ITS COMPACTION IS REFUSED: every pass
// names in the alarm reading every listed repository it maintains at
// gitlet.MaxPacksPerRepo, before its memory of plans not due and whatever its
// compaction decides, because at the bound every push carrying a pack is
// refused and records nothing, so the version stands still. So one whose
// build the node's memory refuses is named after every pass, as is one whose
// plan not due the later passes skip.
//
// Mutation: name only the repositories a pass reached a compaction of, and the
// second arm's reading is empty from its second pass.
func TestTheCompactionBehindAlarmHoldsWhileItsCompactionIsRefused(t *testing.T) {
	t.Parallel()
	named := func(t *testing.T, c *compact.Compactor, pass int) {
		t.Helper()
		var r statelog.Reading
		c.AlarmReading(&r)
		if r.CodeCompactionBehind != 1 || r.CodeCompactionBehindRepo != gitlettest.RepoName ||
			r.CodeCompactionBehindLargest != gitlet.MaxPacksPerRepo {
			t.Errorf("after pass %d the reading is %d behind, the most %s at %d; want %s at %d", pass,
				r.CodeCompactionBehind, r.CodeCompactionBehindRepo, r.CodeCompactionBehindLargest,
				gitlettest.RepoName, gitlet.MaxPacksPerRepo)
		}
	}
	t.Run("its build refused for memory", func(t *testing.T) {
		t.Parallel()
		x := newFixture(t)
		x.pushN(gitlet.CompactMinMerge, 4<<10)
		cc := countedOver(x.node().Cache())
		cc.answerAdmissions(noMemory)
		est := &listed{Estate: served{x.fleet}}
		est.showPacks(gitlet.MaxPacksPerRepo)
		c, rec, _ := x.compactorOf(func(o *compact.Options) { o.Cache, o.Estate = cc, est })
		for pass := 1; pass <= 3; pass++ {
			if _, err := c.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			named(t, c, pass)
		}
		if n := counter(rec, metrics.CodeCompactRefusals, "reason", "memory"); n != 3 {
			t.Errorf("%s{reason=memory} = %d over three passes, want one each", metrics.CodeCompactRefusals, n)
		}
	})
	t.Run("its plan not due", func(t *testing.T) {
		t.Parallel()
		x := newFixture(t)
		x.pushN(2, 4<<10)
		cc := countedOver(x.node().Cache())
		est := &listed{Estate: served{x.fleet}}
		est.showPacks(gitlet.MaxPacksPerRepo)
		c, _, _ := x.compactorOf(func(o *compact.Options) { o.Cache, o.Estate = cc, est })
		for pass := 1; pass <= 3; pass++ {
			if _, err := c.Poll(t.Context()); err != nil {
				t.Fatal(err)
			}
			named(t, c, pass)
		}
		if _, plans := cc.counts(); plans != 1 {
			t.Errorf("three passes planned the repository %d times, want once: the plan not due is "+
				"remembered", plans)
		}
	})
}

// THE ADMISSION IS RELEASED BEFORE THE UPLOADS: once a build's last git process
// ends, its maintenance slot and memory charge are given back, so an upload
// the store paces (hours, for the largest) never idles the node's maintenance
// of other repositories: while one is held, another admission is granted.
//
// Mutation: release the admission when the compaction is answered, and the
// second admission is refused busy for as long as the upload is held.
func TestTheAdmissionIsReleasedBeforeTheUploads(t *testing.T) {
	t.Parallel()
	x := newFixture(t)
	x.pushN(gitlet.CompactMinMerge, 16<<10)
	entered, release := make(chan struct{}, gitlet.MaxCompactOutputs), make(chan struct{})
	rs := &recordingStore{Store: x.store}
	rs.hold = func(ctx context.Context) error {
		entered <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return errHeld
		}
	}
	c, _, _ := x.compactorOf(func(o *compact.Options) { o.Objects = rs })
	cand := x.candidate()
	done := make(chan compact.Outcome, 1)
	go func() {
		out, _ := compactWhileBusy(t, c, cand)
		done <- out
	}()
	select {
	case <-entered:
	case out := <-done:
		t.Fatalf("the compaction ended %s before its upload", out)
	case <-time.After(time.Minute): //fixedwait:liveness
		t.Fatal("the compaction reached no upload in a minute")
	}

	s, err := x.node().Cache().Sync(t.Context(), cand.ID, gitlettest.Linearizable)
	if err != nil {
		t.Fatal(err)
	}
	var adm *cache.Admission
	for deadline := time.Now().Add(10 * time.Second); ; {
		adm, err = x.node().Cache().AdmitCompaction(s, 1, gitlet.DefaultLimits())
		if err == nil || !errors.Is(err, gitproc.ErrBusy) || time.Now().After(deadline) { //fixedwait:measure a poll's own deadline: the admission is asserted after it
			break
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
	if err != nil {
		t.Errorf("a second admission while the first compaction's upload is held = %v, want it granted", err)
	} else {
		adm.Release()
	}
	s.Release()
	close(release)
	if out := <-done; out != compact.OutcomeApplied {
		t.Errorf("the compaction once its upload was let go: %s, want applied", out)
	}
}

// A REPOSITORY'S STORED OUTPUTS ANSWER ITS OWN HOLD, on a store that holds a
// reservation as on any: a repository still listed after its compaction
// landed (keeping gitlet.CompactMinMerge full packs, or left listed by a
// capped roll), whose first roll a full store refused, is planned again at its
// next, smaller roll once the room holds THAT roll, though not the first. Its
// stored outputs answer the refusal it was held for; a later roll's refusal
// would set its own estimate.
//
// Mutation: keep the repository's own hold once its outputs are stored
// (Compactor.stored), and the second roll is skipped at every pass, held to
// the first roll's estimate, which the room no longer reaches.
func TestAStoredCompactionReleasesItsOwnHold(t *testing.T) {
	t.Parallel()
	full := &objstore.Full{Remedy: "the operator raises the bucket's reservation", Err: errors.New("no room")}
	x := newFixture(t)
	// THE FIRST ROLL: gitlet.CompactMinMerge pushes of ten files (thirteen
	// objects) each, so its output outweighs the next roll's one-file pushes
	// (four objects) more than twice over, and git's split leaves it out.
	heavy := make([]int, 10)
	for i := range heavy {
		heavy[i] = 4 << 10
	}
	x.pushN(gitlet.CompactMinMerge, heavy...)
	var first int64
	for _, p := range x.rows().Packs {
		first += p.Size
	}

	var (
		mu   sync.Mutex
		room int64
	)
	setRoom := func(n int64) {
		mu.Lock()
		defer mu.Unlock()
		room = n
	}
	rs := &recordingStore{Store: x.store}
	rs.refuse = func() error { return full }
	rs.usage = func() (objstore.Usage, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		return objstore.Usage{Bytes: 1 << 30, MaxBytes: 1<<30 + room}, true, nil
	}
	// LISTED WHATEVER ITS PACK COUNT, as a repository keeping
	// gitlet.CompactMinMerge full packs beside its small ones is.
	comp, rec, _ := x.compactorOf(func(o *compact.Options) {
		o.Objects, o.Estate = rs, &listed{Estate: served{x.fleet}}
	})

	if report := pollWhileBusy(t, comp, rec); report.Refused != 1 {
		t.Fatalf("the pass whose outputs the store refused for room reported %+v, want it refused", report)
	}
	rs.set(func(r *recordingStore) { r.refuse = nil })
	setRoom(first)
	if report := pollWhileBusy(t, comp, rec); report.Compacted != 1 {
		t.Fatalf("the pass once the store had room for the first roll reported %+v, want it compacted", report)
	}

	// THE SECOND ROLL: every pack pushed since the first roll's output, which
	// its split leaves out.
	outputs := x.rows().Packs
	x.pushN(gitlet.CompactMinMerge, 1<<10)
	var second int64
	for _, p := range x.rows().Packs {
		if !slices.ContainsFunc(outputs, func(o gitlet.PackRow) bool { return o.PackID == p.PackID }) {
			second += p.Size
		}
	}
	if second >= first {
		t.Fatalf("the premise: the second roll weighs %d bytes, want it under the first's %d", second, first)
	}
	setRoom(first - 1)
	if report := pollWhileBusy(t, comp, rec); report.Compacted != 1 {
		t.Errorf("the pass over the next roll, %d bytes, with room for it and not for the first roll's %d "+
			"reported %+v, want it compacted: the repository's own outputs, stored, answered its hold", second,
			first, report)
	}
}
