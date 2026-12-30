package collect_test

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fakeSource is a source whose world the test sets.
type fakeSource struct {
	kind   integration.Kind // "tickets", where it is not said
	mu     sync.Mutex
	claims []atlas.Claim
	err    error
	reads  int
}

func (s *fakeSource) Kind() integration.Kind { return cmp.Or(s.kind, "tickets") }

func (s *fakeSource) Collect(_ context.Context, in collect.Input) (collect.Read, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	if s.err != nil {
		return collect.Read{}, s.err
	}
	var out []atlas.Claim
	for _, c := range s.claims {
		c.ObservedAt = in.Now
		out = append(out, c)
	}
	return collect.Read{Claims: out, Calls: 2}, nil
}

func (s *fakeSource) set(claims []atlas.Claim, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.claims, s.err = claims, err
}

// fakeLog is the atlas log as the duty sees it: one voice's live claims, kept
// by entry and slot, and the reads that moved them.
type fakeLog struct {
	mu      sync.Mutex
	live    map[atlas.Source]map[atlas.Ref]map[string]atlas.Claim
	reads   []atlasdomain.ReadInput
	purged  map[atlas.Ref]bool
	refuse  error
	callers []iam.Actor
}

func newFakeLog() *fakeLog {
	return &fakeLog{live: map[atlas.Source]map[atlas.Ref]map[string]atlas.Claim{}, purged: map[atlas.Ref]bool{}}
}

func (l *fakeLog) LiveOf(_ context.Context, src atlas.Source, _ statelog.Freshness) (atlasdomain.Live, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out atlasdomain.Live
	for _, slots := range l.live[src] {
		for _, c := range slots {
			out.Claims = append(out.Claims, c)
		}
	}
	out.Complete = true
	return out, nil
}

func (l *fakeLog) Read(_ context.Context, c atlasdomain.Call, in atlasdomain.ReadInput) (statelog.Result, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.callers = append(l.callers, c.By)
	if l.refuse != nil {
		return statelog.Result{}, l.refuse
	}
	if l.purged[in.Entry] {
		return statelog.Result{}, atlasdomain.ErrPurged
	}
	l.reads = append(l.reads, in)
	voice := l.live[in.Source]
	if voice == nil {
		voice = map[atlas.Ref]map[string]atlas.Claim{}
		l.live[in.Source] = voice
	}
	slots := voice[in.Entry]
	if slots == nil {
		slots = map[string]atlas.Claim{}
		voice[in.Entry] = slots
	}
	for _, claim := range in.Claims {
		claim.Source, claim.ObservedAt = in.Source, in.ObservedAt
		slots[claim.Slot()] = claim
	}
	for _, slot := range in.Withdrawn {
		delete(slots, slot)
	}
	return statelog.Result{}, nil
}

func (l *fakeLog) recorded() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.reads)
}

// harness is one worker over the fakes and the memory coordination store.
type harness struct {
	t      *testing.T
	source *fakeSource
	log    *fakeLog
	store  *collect.CoordStore
	worker *collect.Worker
	clock  time.Time
	held   bool
	claims int
}

func newHarness(t *testing.T, more ...func(*collect.Options)) *harness {
	t.Helper()
	store, err := collect.NewCoordStore(memory.NewFleet())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, source: &fakeSource{}, log: newFakeLog(), store: store, clock: t0, held: true}
	company := &config.Company{Name: "acme"}
	company.Integrations.Connections = map[string]config.Connection{"tickets": {}}
	opts := collect.Options{
		Sources:  []collect.Source{h.source},
		Store:    store,
		Log:      h.log,
		Input:    func(context.Context) (collect.Input, bool) { return collect.Input{Config: company}, true },
		Interval: func() time.Duration { return time.Hour },
		ClaimDuty: func(context.Context) (bool, error) {
			h.claims++
			return h.held, nil
		},
		Now: func() time.Time { return h.clock },
	}
	for _, with := range more {
		with(&opts)
	}
	h.worker, err = collect.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) tick(after time.Duration) {
	h.t.Helper()
	h.clock = h.clock.Add(after)
	h.worker.Tick(h.t.Context())
}

func (h *harness) asks() map[integration.Kind]collect.Request {
	h.t.Helper()
	asked, err := h.store.Requests(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	return asked
}

func (h *harness) standing() collect.Status {
	h.t.Helper()
	all, err := h.store.Load(h.t.Context())
	if err != nil {
		h.t.Fatal(err)
	}
	return all["tickets"]
}

// misses is the source's standing with its misses, read by their key.
func (h *harness) misses() collect.Status {
	h.t.Helper()
	st, err := h.store.Misses(h.t.Context(), collect.Status{Kind: "tickets"})
	if err != nil {
		h.t.Fatal(err)
	}
	return st
}

// A SOURCE IS READ WHEN DUE, RECORDED ONCE, AND AN UNCHANGED READ WRITES
// NOTHING: the first tick records every entry, a tick before the interval
// reads nothing, and a tick after it reads again and records nothing.
//
// Mutation: skip the diff and record every read, and the third tick writes
// four records again.
func TestASourceIsReadWhenDueAndAnUnchangedReadWritesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.source.set(world(t, t0, originA), nil)
	h.tick(0)
	if got := h.log.recorded(); got != 4 {
		t.Fatalf("the first tick recorded %d entries, want 4", got)
	}
	st := h.standing()
	if !st.Completed || !st.LastCompleteAt.Equal(t0) || st.Recorded != 4 || st.Calls != 2 {
		t.Errorf("the standing after the first read: %+v", st)
	}
	h.tick(30 * time.Minute)
	if h.source.reads != 1 {
		t.Errorf("a tick half an hour later read the source again")
	}
	h.tick(31 * time.Minute)
	if h.source.reads != 2 || h.log.recorded() != 4 {
		t.Errorf("a tick an hour later read %d times and recorded %d entries, want 2 reads and no new record",
			h.source.reads, h.log.recorded())
	}
	for _, by := range h.log.callers {
		if by.Kind != iam.ActorSystem || by.Name != collect.DutyName {
			t.Errorf("a read was recorded as %+v, want the duty's own actor", by)
		}
	}
}

// A FAILED READ RECORDS AND RETIRES NOTHING AND FORGETS NO MISS: the standing
// says the fault, the source is retried after the retry wait, and the entry
// the failed reads never listed is retired only by complete ones.
func TestAFailedReadRecordsAndRetiresNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.source.set(world(t, t0, originA), nil)
	h.tick(0)
	h.source.set(nil, errors.New("tickets: read the zones: 503"))
	h.tick(time.Hour)
	st := h.standing()
	if st.Completed || st.LastError == "" || !st.LastCompleteAt.Equal(t0) || h.log.recorded() != 4 {
		t.Fatalf("after a failed read: %+v, %d records", st, h.log.recorded())
	}
	h.tick(collect.RetryAfter)
	if h.source.reads != 3 {
		t.Errorf("a failed source was not retried after %s: %d reads", collect.RetryAfter, h.source.reads)
	}
	h.tick(2 * collect.RetryAfter)
	if missed := h.misses(); h.standing().Missed != 0 || len(missed.Missing) != 0 {
		t.Errorf("failed reads marked entries missing: %d, %+v", h.standing().Missed, missed.Missing)
	}
	h.source.set(nil, nil)
	h.tick(collect.RetryAfter)
	if missed := h.misses(); h.log.recorded() != 4 || h.standing().Missed != 4 || len(missed.Missing) != 1 {
		t.Fatalf("an empty complete read retired at once or missed nothing: %d records, %d missed, %+v",
			h.log.recorded(), h.standing().Missed, missed.Missing)
	}
	h.tick(25 * time.Hour)
	if h.log.recorded() != 8 || h.standing().Retired != 4 {
		t.Errorf("an empty complete read a day later retired %d entries over %d records",
			h.standing().Retired, h.log.recorded()-4)
	}
}

// A READ THE LOG REFUSES AS PURGED IS COUNTED, NEVER RETRIED AS A FAULT, and
// the rest of the read is recorded.
func TestAPurgedEntryIsCountedAndTheRestRecorded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.log.purged[www] = true
	h.source.set(world(t, t0, originA), nil)
	h.tick(0)
	st := h.standing()
	if !st.Completed || st.Purged != 1 || st.Recorded != 3 || h.log.recorded() != 3 {
		t.Errorf("a purged entry: %+v, %d records", st, h.log.recorded())
	}
}

// A NODE THAT DOES NOT HOLD THE DUTY READS NOTHING, and a source the company
// does not connect loses its standing.
func TestOnlyTheDutysHolderReadsAndADisconnectedSourceIsForgotten(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.source.set(world(t, t0, originA), nil)
	h.held = false
	h.tick(0)
	if h.source.reads != 0 || h.log.recorded() != 0 {
		t.Fatal("a node without the duty read a source")
	}
	h.held = true
	h.tick(0)
	if h.source.reads != 1 {
		t.Fatal("the duty's holder did not read")
	}
	h.source.set(nil, integration.ErrNotConfigured)
	h.tick(time.Hour)
	if _, kept := mustLoad(t, h)["tickets"]; kept {
		t.Error("a source the company no longer connects keeps its standing")
	}
	if h.log.recorded() != 4 {
		t.Error("a disconnect touched the log")
	}
}

// A SOURCE THE COMPANY'S DOCUMENT BRINGS IS READ FROM THE TICK IT IS THERE, and
// forgotten from the one it is not: a module is connected while the worker runs.
//
// Mutation: ask for them once, as the worker is made, and it is never read.
func TestASourceTheDocumentBringsComesAndGoes(t *testing.T) {
	t.Parallel()
	const desk = integration.Kind("desk")
	brought := &fakeSource{kind: desk}
	brought.set(world(t, t0, originA), nil)
	var there []collect.Source
	h := newHarness(t, func(o *collect.Options) { o.More = func() []collect.Source { return there } })
	h.source.set(nil, integration.ErrNotConfigured)
	h.tick(0)
	if brought.reads != 0 {
		t.Fatal("premise: it is read before it is there")
	}
	there = []collect.Source{brought}
	h.tick(time.Minute)
	if _, kept := mustLoad(t, h)[desk]; brought.reads != 1 || !kept {
		t.Errorf("read %d times once there, its standing kept: %v", brought.reads, kept)
	}
	there = nil
	h.tick(time.Hour)
	if _, kept := mustLoad(t, h)[desk]; brought.reads != 1 || kept {
		t.Errorf("read %d times once gone, its standing kept: %v", brought.reads, kept)
	}
}

// ONE BEING DISCONNECTED IS LEFT AS IT WAS: its standing says what its last read did until
// the company no longer connects it.
func TestASourceThatIsLeavingKeepsItsStanding(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.source.set(world(t, t0, originA), nil)
	h.tick(0)
	before := mustLoad(t, h)["tickets"]
	h.source.set(nil, collect.ErrLeaving)
	h.tick(time.Hour)
	if after, kept := mustLoad(t, h)["tickets"]; !kept || h.source.reads != 2 || !after.LastAttemptAt.Equal(before.LastAttemptAt) || after.LastError != "" {
		t.Errorf("read %d times, its standing kept: %v, at %v saying %q", h.source.reads, kept, after.LastAttemptAt, after.LastError)
	}
}

// A CONNECTION THIS NODE CAN'T READ JUST NOW KEEPS ITS STANDING: that its module could not
// be read says nothing of what the company connects, and when it was last read whole is
// what its entries are retired by. One the company disconnected keeps none.
func TestAConnectionThatCanNotBeReadKeepsItsStanding(t *testing.T) {
	t.Parallel()
	const desk = integration.Kind("desk")
	company := &config.Company{Name: "acme"}
	company.Integrations.Connections = map[string]config.Connection{"desk": {}}
	brought := &fakeSource{kind: desk}
	brought.set(world(t, t0, originA), nil)
	there := []collect.Source{brought}
	h := newHarness(t, func(o *collect.Options) {
		o.More = func() []collect.Source { return there }
		o.Input = func(context.Context) (collect.Input, bool) { return collect.Input{Config: company}, true }
	})
	h.tick(0)
	read := mustLoad(t, h)[desk]
	there = nil
	h.tick(time.Hour)
	if now, kept := mustLoad(t, h)[desk]; brought.reads != 1 || !kept || !now.LastCompleteAt.Equal(read.LastCompleteAt) || !read.LastCompleteAt.Equal(t0) {
		t.Errorf("read %d times, its standing was %+v and is %+v, kept: %v", brought.reads, read, now, kept)
	}
	company.Integrations.Connections = nil
	h.tick(time.Hour)
	if _, kept := mustLoad(t, h)[desk]; kept {
		t.Error("a connection the company no longer has keeps its standing")
	}
}

func mustLoad(t *testing.T, h *harness) map[integration.Kind]collect.Status {
	t.Helper()
	all, err := h.store.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// THE STANDING AND ITS MISSES ROUND-TRIP THROUGH THE COORDINATION STORE AS
// TWO RECORDS: the standing lists without its misses, which are read by
// their source's key, and a record this build cannot decode is skipped (a
// standing) or read as nothing missed (misses) rather than raised.
//
// Mutation: drop the misses' json:"-", and the standing's record carries them.
func TestAStandingRoundTripsThroughTheStore(t *testing.T) {
	t.Parallel()
	fleet := memory.NewFleet()
	store, err := collect.NewCoordStore(fleet)
	if err != nil {
		t.Fatal(err)
	}
	want := collect.Status{Kind: "tickets", LastAttemptAt: t0, Completed: true, LastCompleteAt: t0,
		Digest: "ab", Entries: 3, Missed: 3, Missing: []collect.Missing{{Since: t0, Entries: []string{"a", "b"}}},
		MissingOverflow: 1}
	if err := store.SaveMisses(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	if err := fleet.PutAtlasSourceStatus(t.Context(), "cloud", []byte("not json")); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[want.Kind].LastCompleteAt.Equal(t0) || got[want.Kind].Digest != "ab" ||
		got[want.Kind].Missed != 3 || got[want.Kind].Missing != nil {
		t.Errorf("Load = %+v, want the saved standing alone, its misses counted and not carried", got)
	}
	raw, err := fleet.AtlasSourceStatuses(t.Context())
	if err != nil || strings.Contains(string(raw["tickets"]), `"a"`) {
		t.Errorf("the standing's record %s (%v) carries its misses", raw["tickets"], err)
	}
	missed, err := store.Misses(t.Context(), got[want.Kind])
	if err != nil || missed.MissingOverflow != 1 || len(missed.Missing) != 1 ||
		!slices.Equal(missed.Missing[0].Entries, []string{"a", "b"}) || missed.Digest != "ab" {
		t.Errorf("Misses = %+v (%v), want the standing with its two misses and one held back", missed, err)
	}
	if err := fleet.PutAtlasSourceMisses(t.Context(), "cloud", []byte("not json")); err != nil {
		t.Fatal(err)
	}
	if none, err := store.Misses(t.Context(), collect.Status{Kind: "cloud"}); err != nil ||
		none.Missing != nil {
		t.Errorf("undecodable misses read as %+v (%v), want nothing missed", none.Missing, err)
	}
	if _, err := collect.NewCoordStore(nil); err == nil {
		t.Error("a nil backend was wrapped")
	}
}

// optionalSource is fakeSource as a source the company turns on by choice.
type optionalSource struct {
	*fakeSource
	on bool
}

func (s optionalSource) On(*config.Company) bool { return s.on }

// AN OPTIONAL SOURCE THE COMPANY HAS NOT ASKED FOR IS NEITHER READ NOR KEPT:
// its integration is connected, and still the duty reads nothing and keeps no
// standing for it, and the report of sources does not list it; asked for, it
// is read like any other.
//
// Mutation: read Connected as the integration alone, and the first tick reads
// the source.
func TestAnOptionalSourceIsReadOnlyOnceAsked(t *testing.T) {
	t.Parallel()
	company := &config.Company{Name: "acme"}
	company.Integrations.Connections = map[string]config.Connection{"tickets": {}}
	src := optionalSource{fakeSource: &fakeSource{}}
	if collect.Connected(src, company) {
		t.Fatal("an optional source nobody asked for counts as connected")
	}
	if !collect.Connected(&fakeSource{}, company) || collect.Connected(src, &config.Company{Name: "acme"}) {
		t.Fatal("Connected does not follow the integration")
	}
	store, err := collect.NewCoordStore(memory.NewFleet())
	if err != nil {
		t.Fatal(err)
	}
	src.fakeSource.set(world(t, t0, originA), nil)
	clock := t0
	build := func(s collect.Source) *collect.Worker {
		w, err := collect.New(collect.Options{Sources: []collect.Source{s}, Store: store, Log: newFakeLog(),
			Input:    func(context.Context) (collect.Input, bool) { return collect.Input{Config: company}, true },
			Interval: func() time.Duration { return time.Hour }, Now: func() time.Time { return clock }})
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	build(src).Tick(t.Context())
	if src.reads != 0 {
		t.Fatal("an optional source nobody asked for was read")
	}
	if _, kept := mustLoadStore(t, store)["tickets"]; kept {
		t.Fatal("an optional source nobody asked for keeps a standing")
	}
	src.on = true
	build(src).Tick(t.Context())
	if src.reads != 1 {
		t.Fatal("an optional source the company asked for was not read")
	}
}

func mustLoadStore(t *testing.T, store *collect.CoordStore) map[integration.Kind]collect.Status {
	t.Helper()
	all, err := store.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return all
}
