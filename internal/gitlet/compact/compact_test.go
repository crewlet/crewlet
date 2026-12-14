package compact_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/compact"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// TestMain is the hook when real git starts this binary as proc-receive: a
// case's pushes go through the production relay.
func TestMain(m *testing.M) {
	if status, ok := gitlettest.RunHookIfAsked(); ok {
		os.Exit(status)
	}
	os.Exit(m.Run())
}

// fixture is one solo fleet holding gitlettest.RepoName, a person pushing to it
// from a work tree, and what a case's own compactor is built over: the Gitlet
// node's cache and the fleet's object store, the data node's reads and its
// committer.
type fixture struct {
	t     *testing.T
	fleet *gitlettest.SoloFleet
	c     *gitlettest.Case
	p     *gitlettest.Person
	work  string
	store *objstore.Store
	rng   *rand.Rand
	// pushes is how many pushes the fixture has made.
	pushes int
}

// fixtureProcesses is every fixture's git pool's read lane: four, so on any
// machine the maintenance lane is two slots and the maintainer keeps one, which
// a case judging a compaction's admission counts on.
const fixtureProcesses = 4

// newFixture is a fleet holding an empty gitlettest.RepoName.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	return newFixtureWith(t, nil)
}

// newFixtureWith is newFixture over a fleet whose options edit changes
// first, where it is set.
func newFixtureWith(t *testing.T, edit func(*gitlettest.SoloOptions)) *fixture {
	t.Helper()
	gittest.RequireNode(t)
	opts := gitlettest.SoloOptions{MaxProcesses: fixtureProcesses}
	if edit != nil {
		edit(&opts)
	}
	f := gitlettest.SoloNode(t, opts)
	f.Declare(t, gitlet.Declared{Name: gitlettest.RepoName, Settings: gitlettest.Settings()})
	store, err := objstore.NewStore(f.Objects())
	if err != nil {
		t.Fatal(err)
	}
	x := &fixture{t: t, fleet: f, c: &gitlettest.Case{T: t, Fleet: f, Ctx: t.Context()}, store: store,
		rng: rand.New(rand.NewChaCha8(sha256.Sum256([]byte(t.Name()))))}
	x.p = gitlettest.NewPerson(t, f, "ceo")
	x.work = x.p.Init()
	return x
}

// push makes one push of one commit to refs/heads/main, adding a file of
// seeded random bytes — incompressible, as most of a push's new bytes are —
// for each of sizes.
func (x *fixture) push(sizes ...int) string {
	x.t.Helper()
	files := map[string]string{}
	for i, n := range sizes {
		b := make([]byte, n)
		for j := range b {
			b[j] = byte(x.rng.Uint32())
		}
		files[fmt.Sprintf("p%04d/f%02d.bin", x.pushes, i)] = string(b)
	}
	x.pushes++
	head := x.p.Commit(x.work, files, fmt.Sprintf("push %d", x.pushes))
	x.c.MustPush(x.p, x.work, "main")
	return head
}

// pushN makes n pushes, each of sizes.
func (x *fixture) pushN(n int, sizes ...int) {
	x.t.Helper()
	for range n {
		x.push(sizes...)
	}
}

// node is the fleet's one Gitlet node.
func (x *fixture) node() gitlettest.Node { return x.fleet.Nodes()[0] }

// rows are the repository's rows, read linearizable.
func (x *fixture) rows() gitlettest.Rows {
	x.t.Helper()
	return x.c.Rows()
}

// candidate is the repository as a due listing names it — at the floor of one
// live pack, whatever the plan makes of it.
func (x *fixture) candidate() gitlet.CompactionCandidate {
	x.t.Helper()
	a, err := x.fleet.Data().Served().Read(x.c.Ctx, gitlet.ReadQuery{Kind: gitlet.ReadCompactionDue, MinPacks: 1,
		Fresh: gitlettest.Linearizable})
	if err != nil {
		x.t.Fatalf("the due listing: %v", err)
	}
	for _, cand := range a.Due {
		if cand.Name == gitlettest.RepoName {
			return cand
		}
	}
	x.t.Fatalf("the due listing names no %s: %+v", gitlettest.RepoName, a.Due)
	return gitlet.CompactionCandidate{}
}

// served is the data node's code half as a compactor reaches it: its reads,
// and its committer's decide of a compaction and of an expunge's records.
type served struct{ f *gitlettest.SoloFleet }

func (s served) Read(ctx context.Context, q gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
	return s.f.Data().Served().Read(ctx, q)
}

func (s served) Compact(ctx context.Context, p gitlet.CompactionProposal) (gitlet.CompactResult, error) {
	return s.f.Data().Served().ProposeCompaction(ctx, p)
}

func (s served) Expunge(ctx context.Context, p gitlet.ExpungeProposal) (gitlet.ExpungeResult, error) {
	return s.f.Data().Served().ProposeExpunge(ctx, p)
}

// maintainers answers every question of which repositories this node
// maintains with maintains for each, or err, recording the charges asked in
// the order of their ids; this node is listed among the Gitlet nodes whatever
// it answers.
type maintainers struct {
	maintains bool
	err       error
	asked     *[]int64
}

func (m maintainers) MaintainerOf(charges map[string]int64) (map[string]bool, error) {
	if m.asked != nil {
		for _, id := range slices.Sorted(maps.Keys(charges)) {
			*m.asked = append(*m.asked, charges[id])
		}
	}
	if m.err != nil {
		return nil, m.err
	}
	out := map[string]bool{}
	for id := range charges {
		out[id] = m.maintains
	}
	return out, nil
}

func (maintainers) Listed() (bool, error) { return true, nil }

// askedMaintainers is a compactor's maintainers that records every question
// (its ids sorted, one entry a listing read) and answers maintains for each
// while maintains is set; this node is listed.
type askedMaintainers struct {
	mu        sync.Mutex
	maintains bool
	asked     [][]string
}

func (m *askedMaintainers) MaintainerOf(charges map[string]int64) (map[string]bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = append(m.asked, slices.Sorted(maps.Keys(charges)))
	out := map[string]bool{}
	for id := range charges {
		out[id] = m.maintains
	}
	return out, nil
}

func (*askedMaintainers) Listed() (bool, error) { return true, nil }

// readings is every question asked so far.
func (m *askedMaintainers) readings() [][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.asked)
}

// setMaintains makes every later answer maintains, or not.
func (m *askedMaintainers) setMaintains(maintains bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.maintains = maintains
}

// compactorOf builds a compactor over x's Gitlet node's cache and the fleet's
// store, listing and proposing through the data node, the maintainer of every
// repository — each of which edit may replace before New.
func (x *fixture) compactorOf(edit func(*compact.Options)) (*compact.Compactor, *metrics.Recorder, *logs) {
	x.t.Helper()
	rec, err := metrics.New()
	if err != nil {
		x.t.Fatal(err)
	}
	l := &logs{}
	// CLOCKS A DEBOUNCE AHEAD, the node's and the code log's (strictly past,
	// in the log's microseconds), so a publication pass takes a case's fresh
	// pushes as a settled burst (compact.PublishDebounce); a case about the
	// cadence judges compact.Due or hands its own clocks.
	onLog := logAhead{log: x.fleet.Data(), by: compact.PublishDebounce + time.Microsecond}
	o := compact.Options{Cache: x.node().Cache(), Objects: x.store, Estate: served{x.fleet},
		Maintainers: maintainers{maintains: true}, NodeID: x.node().ID(), Limits: gitlet.DefaultLimits, Metrics: rec,
		LogClock: onLog, Logger: l.logger(), Now: func() time.Time { return time.Now().Add(compact.PublishDebounce) }}
	if edit != nil {
		edit(&o)
	}
	c, err := compact.New(o)
	if err != nil {
		x.t.Fatalf("compact.New: %v", err)
	}
	x.t.Cleanup(func() { c.Stop(context.Background()) })
	return c, rec, l
}

// logAhead is a code log's clock read by ahead of what it answers.
type logAhead struct {
	log compact.LogClock
	by  time.Duration
}

func (l logAhead) Clock(ctx context.Context) (time.Time, error) {
	at, err := l.log.Clock(ctx)
	if err != nil {
		return time.Time{}, err
	}
	return at.Add(l.by), nil
}

// logClock is a code log's clock that answers what the case's clock reads.
type logClock func() time.Time

func (f logClock) Clock(context.Context) (time.Time, error) { return f(), nil }

// compactWhileBusy is c's compaction of cand, asked again while it answers
// busy, for a minute at most: the node's maintainer briefly takes the
// compaction's one maintenance slot (a commit-graph after a sync), which a
// case or benchmark arm judging something else waits out.
func compactWhileBusy(t testing.TB, c *compact.Compactor, cand gitlet.CompactionCandidate) (compact.Outcome, error) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		out, err := c.Compact(t.Context(), cand)
		if out != compact.OutcomeBusy || time.Now().After(deadline) { //fixedwait:measure a poll's own deadline: its caller judges the outcome it answers
			return out, err
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
}

// pollWhileBusy is c's pass, made again while the pass found its one
// compaction busy (compactWhileBusy's reason).
func pollWhileBusy(t testing.TB, c *compact.Compactor, rec *metrics.Recorder) compact.PollReport {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		busy := counter(rec, metrics.CodeCompactRuns, "outcome", string(compact.OutcomeBusy))
		report, err := c.Poll(t.Context())
		if err != nil {
			t.Fatalf("a pass: %v", err)
		}
		if counter(rec, metrics.CodeCompactRuns, "outcome", string(compact.OutcomeBusy)) == busy ||
			time.Now().After(deadline) { //fixedwait:measure a poll's own deadline: its caller judges the report it answers
			return report
		}
		time.Sleep(20 * time.Millisecond) //fixedwait:liveness
	}
}

// counter is a counter's total over the series whose attribute attr is value.
func counter(rec *metrics.Recorder, name, attr, value string) uint64 {
	var n uint64
	for _, s := range rec.Read() {
		if s.Name == name && s.Attrs[attr] == value {
			n += s.Total
		}
	}
	return n
}

// logs is what a case's compactor logged, JSON a line.
type logs struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logs) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(l, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// count is how many lines carry msg and every one of attrs (JSON fragments).
func (l *logs) count(msg string, attrs ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for line := range strings.Lines(l.buf.String()) {
		if !strings.Contains(line, `"msg":"`+msg+`"`) {
			continue
		}
		all := true
		for _, a := range attrs {
			all = all && strings.Contains(line, a)
		}
		if all {
			n++
		}
	}
	return n
}

// String is every line, for a failure to quote.
func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// counted is a compaction's cache as a case watches it: every sync and every
// read of the live packs counted, and its admission answered by admit where
// admit is set.
type counted struct {
	compact.Cache
	mu    sync.Mutex
	syncs int
	plans int
	admit func(s cache.Synced, objects int64, limits gitlet.Limits) (*cache.Admission, error)
	// publish, where set, answers every publication's admission.
	publish func(s cache.Synced, layerObjects, repackObjects int64, limits gitlet.Limits) (*cache.Admission, error)
	// expunge, where set, answers every admission of an expunge's builds —
	// its kept and dropping packs', and its rescue's.
	expunge func(s cache.Synced, objects int64, limits gitlet.Limits) (*cache.Admission, error)
	// superseded, where set, answers every read of the live packs as the cache
	// answers one of a copy a swap replaced after the sync pinned it.
	superseded bool
}

func countedOver(c *cache.Cache) *counted { return &counted{Cache: c} }

func (c *counted) Sync(ctx context.Context, repoID string, fresh statelog.Freshness) (cache.Synced, error) {
	c.mu.Lock()
	c.syncs++
	c.mu.Unlock()
	return c.Cache.Sync(ctx, repoID, fresh)
}

func (c *counted) Packs(s cache.Synced) ([]gitlet.PackRow, error) {
	c.mu.Lock()
	c.plans++
	superseded := c.superseded
	c.mu.Unlock()
	if superseded {
		return nil, fmt.Errorf("%w: the case's swap", cache.ErrSuperseded)
	}
	return c.Cache.Packs(s)
}

func (c *counted) AdmitCompaction(s cache.Synced, objects int64, limits gitlet.Limits) (*cache.Admission, error) {
	c.mu.Lock()
	admit := c.admit
	c.mu.Unlock()
	if admit != nil {
		return admit(s, objects, limits)
	}
	return c.Cache.AdmitCompaction(s, objects, limits)
}

func (c *counted) AdmitPublication(s cache.Synced, base int, layerObjects, repackObjects int64, limits gitlet.Limits) (
	*cache.Admission, error) {

	c.mu.Lock()
	publish := c.publish
	c.mu.Unlock()
	if publish != nil {
		return publish(s, layerObjects, repackObjects, limits)
	}
	return c.Cache.AdmitPublication(s, base, layerObjects, repackObjects, limits)
}

func (c *counted) AdmitExpunge(s cache.Synced, objects int64, limits gitlet.Limits) (*cache.Admission, error) {
	c.mu.Lock()
	expunge := c.expunge
	c.mu.Unlock()
	if expunge != nil {
		return expunge(s, objects, limits)
	}
	return c.Cache.AdmitExpunge(s, objects, limits)
}

// answerAdmissions has every later compaction's admission answered by admit;
// nil asks the cache.
func (c *counted) answerAdmissions(admit func(cache.Synced, int64, gitlet.Limits) (*cache.Admission, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.admit = admit
}

// answerPublications has every later publication's admission answered by
// publish; nil asks the cache.
func (c *counted) answerPublications(publish func(cache.Synced, int64, int64, gitlet.Limits) (*cache.Admission,
	error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.publish = publish
}

// answerExpunges has every later admission of an expunge's builds answered by
// expunge; nil asks the cache.
func (c *counted) answerExpunges(expunge func(cache.Synced, int64, gitlet.Limits) (*cache.Admission, error)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expunge = expunge
}

// counts is the syncs and plans so far.
func (c *counted) counts() (syncs, plans int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.syncs, c.plans
}

// noMemory is an admission the node's memory refuses, as the cache answers it.
func noMemory(cache.Synced, int64, gitlet.Limits) (*cache.Admission, error) {
	return nil, fmt.Errorf("cache: compact %s: %w: a case's node too small for the build", gitlettest.RepoName,
		cache.ErrNoMemory)
}

// noMemoryToPublish is a publication's admission the node's memory refuses.
func noMemoryToPublish(cache.Synced, int64, int64, gitlet.Limits) (*cache.Admission, error) {
	return nil, fmt.Errorf("cache: publish %s: %w: a case's node too small for the build", gitlettest.RepoName,
		cache.ErrNoMemory)
}

// listed is a compactor's reads of Gitlet with every due listing answering
// gitlettest.RepoName at the floor of one live pack, its live packs shown as
// livePacks where set: a repository listed whatever its plan makes of it (at
// the pack bound, or under a production listing's floor) without pushing as
// many.
type listed struct {
	compact.Estate
	mu        sync.Mutex
	livePacks int64
}

func (l *listed) Read(ctx context.Context, q gitlet.ReadQuery) (gitlet.ReadAnswer, error) {
	if q.Kind != gitlet.ReadCompactionDue {
		return l.Estate.Read(ctx, q)
	}
	q.MinPacks = 1
	a, err := l.Estate.Read(ctx, q)
	if err != nil {
		return a, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range a.Due {
		if l.livePacks > 0 {
			a.Due[i].LivePacks = l.livePacks
		}
	}
	return a, nil
}

// showPacks has every later listing show livePacks live packs.
func (l *listed) showPacks(n int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.livePacks = n
}

// recordingStore is a compactor's object store that records every put's size
// and minted key, holds a put by hold where set before it reaches the store,
// answers it by refuse where set without reaching it, and counts every Stat.
type recordingStore struct {
	*objstore.Store
	mu     sync.Mutex
	puts   []objstore.Object
	sizes  []int64
	stats  int
	hold   func(ctx context.Context) error
	refuse func() error
	usage  func() (objstore.Usage, bool, error)
}

func (r *recordingStore) Stat(ctx context.Context, k objstore.Key) (objstore.Info, error) {
	r.mu.Lock()
	r.stats++
	r.mu.Unlock()
	return r.Store.Stat(ctx, k)
}

// statted is how many Stats the store was asked.
func (r *recordingStore) statted() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stats
}

func (r *recordingStore) Put(ctx context.Context, rd io.Reader, limit int64, m objstore.PutMeta) (objstore.Object,
	error) {
	r.mu.Lock()
	hold, refuse := r.hold, r.refuse
	r.sizes = append(r.sizes, limit)
	r.mu.Unlock()
	if hold != nil {
		if err := hold(ctx); err != nil {
			return objstore.Object{}, err
		}
	}
	if refuse != nil {
		if err := refuse(); err != nil {
			_, _ = io.Copy(io.Discard, rd)
			return objstore.Object{}, err
		}
	}
	obj, err := r.Store.Put(ctx, rd, limit, m)
	if err == nil {
		r.mu.Lock()
		r.puts = append(r.puts, obj)
		r.mu.Unlock()
	}
	return obj, err
}

func (r *recordingStore) Usage(ctx context.Context) (objstore.Usage, bool, error) {
	r.mu.Lock()
	usage := r.usage
	r.mu.Unlock()
	if usage != nil {
		return usage()
	}
	return r.Store.Usage(ctx)
}

// stored is every object a put stored, and every size a put was handed.
func (r *recordingStore) stored() ([]objstore.Object, []int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.puts), slices.Clone(r.sizes)
}

// set changes the store's hold, refusal and usage under its lock.
func (r *recordingStore) set(edit func(r *recordingStore)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	edit(r)
}

// pushRef is the principal a case's own proposals are made as.
var pushRef = gitlet.Principal{Kind: gitlet.PrincipalOperator, OperatorID: "compact-test", Seat: "ceo"}

// proposePack stores the pack named checksum in bare as one bundle and
// proposes it as a push creating ref at tip, through the data node's committer
// — a push no person's git made, carrying exactly the objects a case packed.
func (x *fixture) proposePack(bare, checksum, ref, tip string) gitlet.PackRow {
	x.t.Helper()
	pushID := uuid.Must(uuid.NewV7()).String()
	path := filepath.Join(bare, "objects", "pack", "pack-"+checksum+".pack")
	pack, err := gitlet.LayBundle(pushID, path, checksum)
	if err != nil {
		x.t.Fatal(err)
	}
	if err := gitlet.StoreBundle(x.c.Ctx, x.store, path, pack, nil); err != nil {
		x.t.Fatalf("store pack-%s: %v", checksum, err)
	}
	rows := x.rows()
	res, err := x.fleet.Data().Served().Propose(x.c.Ctx, gitlet.Proposal{
		PushID: pushID, RepoID: rows.Repo.ID, Principal: pushRef, Via: gitlet.ViaGit, Node: x.node().ID(),
		ReceivedAt: time.Now().UTC(), Pack: pack,
		Commands: []gitlet.Command{{Ref: ref, Old: gitlet.ZeroOID, New: tip}},
	})
	if err != nil || res.Outcome != statelog.OutcomeApplied || len(res.Answer.Commands) != 1 ||
		res.Answer.Commands[0].Result != gitlet.ResultOK {
		x.t.Fatalf("the push of pack-%s: %+v, %v", checksum, res, err)
	}
	for _, r := range x.rows().Packs {
		if r.PackID == pushID {
			return r
		}
	}
	x.t.Fatalf("the push of pack-%s applied and no row names it", checksum)
	return gitlet.PackRow{}
}

// objectIDs is every object id the bundle of r holds, read back from the
// store: its index's names.
func (x *fixture) objectIDs(r gitlet.PackRow) []string {
	x.t.Helper()
	ctx, cancel := context.WithTimeout(x.c.Ctx, time.Minute)
	defer cancel()
	rc, err := x.store.Open(ctx, r.Ref().Content())
	if err != nil {
		x.t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	all, err := io.ReadAll(rc)
	if err != nil {
		x.t.Fatal(err)
	}
	idx := filepath.Join(x.t.TempDir(), "pack.idx")
	if err := os.WriteFile(idx, all[r.Ref().PackBytes():r.Ref().PackBytes()+r.IndexBytes], 0o600); err != nil {
		x.t.Fatal(err)
	}
	n, f, err := gitlet.OpenIdx(idx)
	if err != nil {
		x.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	ids := make([]string, n)
	for i := range ids {
		var oid [20]byte
		if _, err := io.ReadFull(f, oid[:]); err != nil {
			x.t.Fatal(err)
		}
		ids[i] = fmt.Sprintf("%x", oid)
	}
	return ids
}

// errHeld is a hold's answer when its case ended first.
var errHeld = errors.New("the case ended while the put was held")
