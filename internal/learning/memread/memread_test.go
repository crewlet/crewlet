package memread_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/compact"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/learning"
	"github.com/crewlet/crewlet/internal/learning/memread"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

var pinned = time.Date(2026, 9, 21, 9, 0, 0, 0, time.UTC)

// node is one engine's worth of memory: its own store, its own incarnation.
type node struct {
	owner  string
	stores *memread.Stores
	db     *store.DB
}

func newNode(t *testing.T, owner string) *node {
	t.Helper()
	db := storetest.OpenNode(t, filepath.Join(t.TempDir(), "m.db"), store.Options{})
	t.Cleanup(func() { _ = db.Close() })
	return &node{owner: owner, db: db, stores: &memread.Stores{
		Diary:      learning.NewDiary(db),
		Episodes:   learning.NewEpisodes(db),
		Skills:     learning.NewSkills(db),
		Profiles:   learning.NewCounterparties(db),
		Onboarding: learning.NewOnboarding(db),
		Fleet:      fleettime.New(func() time.Time { return pinned.Add(time.Hour) }, nil),
	}}
}

// seatOf is the seat a case calls handle, as the asker resolves it: a stable
// id derived from the handle, and the handle.
func seatOf(handle string) memread.Seat {
	return memread.Seat{ID: seatID(handle), Handle: handle}
}

// seatID is a stable id for a fixture seat. The engine's is a UUIDv5 over the
// company and the handle; any stable function of the handle is one for a
// test.
func seatID(handle string) uuid.UUID {
	return uuid.NewSHA1(uuid.MustParse("3c0a5d2e-7b1f-4e8a-9c6d-1f2e3a4b5c6d"), []byte(handle))
}

// seatsOf is [seatOf] over several handles, in order.
func seatsOf(handles ...string) []memread.Seat {
	out := make([]memread.Seat, 0, len(handles))
	for _, h := range handles {
		out = append(out, seatOf(h))
	}
	return out
}

// remember writes n diary entries and n episodes for handle, their content
// naming who wrote them so an answer says whose store it came from.
func (n *node) remember(t *testing.T, handle, whose string, count int) {
	t.Helper()
	for i := range count {
		at := pinned.Add(time.Duration(i) * time.Second)
		if err := n.stores.Diary.Write(t.Context(), learning.DiaryEntry{
			ID: whose + "-d-" + strconv.Itoa(i), AgentID: seatID(handle).String(),
			Kind: learning.DiaryLong, Content: whose + " note " + strconv.Itoa(i),
			Source: learning.PersistSource, CreatedAt: startedAt(at),
		}); err != nil {
			t.Fatalf("diary: %v", err)
		}
		if _, err := n.stores.Episodes.Append(t.Context(), learning.Episode{
			ID: whose + "-ep-" + strconv.Itoa(i), Handle: handle, TurnID: "turn-" + strconv.Itoa(i),
			TaskSummary: whose + " episode", StartedAt: at, EndedAt: at.Add(time.Minute),
		}); err != nil {
			t.Fatalf("episode: %v", err)
		}
	}
}

// fleet is a broker and a lease table two nodes share.
type fleet struct {
	broker *memory.Broker
	leases *coordmemory.Backend
}

func newFleet() *fleet {
	return &fleet{broker: memory.NewBroker(), leases: coordmemory.New()}
}

// hold gives handle's lease to owner.
func (f *fleet) hold(t *testing.T, handle, owner string) {
	t.Helper()
	lease, _, err := f.leases.TryAcquire(t.Context(), coord.SeatResource(seatID(handle)),
		coord.AcquireOptions{Owner: owner, TTL: time.Minute})
	if err != nil || lease == nil {
		t.Fatalf("acquire %s for %s: %v", handle, owner, err)
	}
}

// reader makes n an answerer on the fleet's broker, attached to the given
// seats, and returns its reader.
func (f *fleet) reader(t *testing.T, n *node, attached ...string) *memread.Reader {
	t.Helper()
	q := f.broker.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ids := make([]uuid.UUID, 0, len(attached))
	for _, h := range attached {
		ids = append(ids, seatID(h))
	}
	seats := func() []uuid.UUID { return ids }
	stop, err := memread.Serve(t.Context(), q, n.owner, seats, n.stores, queue.NewAnswerBudget(nil))
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}
	t.Cleanup(func() { _ = stop(context.Background()) })
	return &memread.Reader{
		Owner: n.owner, Local: n.stores, Queue: q, Leases: f.leases, Attached: seats,
		Budget: 500 * time.Millisecond,
	}
}

// counting records every read put on the broker, so a case can say one was
// never asked.
type counting struct {
	memread.Asker
	asked int
}

func (c *counting) Ask(ctx context.Context, subject string, request []byte, want int) ([][]byte, error) {
	c.asked++
	return c.Asker.Ask(ctx, subject, request, want)
}

// THE SKILLS' ORDER CROSSES THE WIRE TO THE HOLDER, which cuts the page. The
// holder drafted three skills, the oldest used most; a non-holder asking for
// a page of one in use order is handed that oldest skill, which a page cut
// newest first and sorted by the asker could never contain.
//
// Mutation: leave the order off the request, and the page is the newest.
func TestTheSkillsOrderIsTheHoldersToApply(t *testing.T) {
	t.Parallel()
	f := newFleet()
	a, b := newNode(t, "node-a:1"), newNode(t, "node-b:1")
	for i, name := range []string{"oldest", "middle", "newest"} {
		at := pinned.Add(time.Duration(i) * time.Hour)
		if err := a.stores.Skills.Insert(t.Context(), learning.Skill{
			ID: "sk-" + name, AgentHandle: "swe", Name: name, Content: "# " + name,
			CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatalf("skill: %v", err)
		}
	}
	a.stores.Skills.MarkUsed(t.Context(), "sk-oldest", pinned.Add(4*time.Hour))
	f.hold(t, "swe", a.owner)
	f.reader(t, a, "swe")
	readB := f.reader(t, b)

	got, err := readB.Memory(t.Context(), seatOf("swe"),
		memread.MemoryQuery{Limit: 1, Skills: learning.SkillsMostUsed})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if got.HeldBy != "node-a" || got.SkillsTotal != 3 || len(got.Skills) != 1 ||
		got.Skills[0].ID != "sk-oldest" {
		t.Errorf("a page of one in use order, from node-b, is %+v of %d held by %q, "+
			"want sk-oldest of 3 held by node-a", got.Skills, got.SkillsTotal, got.HeldBy)
	}
}

// A NON-HOLDER READS THE HOLDER'S MEMORY, NOT ITS OWN COPY.
//
// Two nodes each keep a copy of @swe's memory: node-b's is what it hydrated
// the last time it ran the seat, node-a's is current because node-a holds it
// now. A read served by node-b is answered by node-a — the rows, the totals and
// the name of the node that answered — and node-b's stale copy appears nowhere.
// Answered locally (the mutation), node-b's two old notes come back as the
// seat's memory with its own name on them.
func TestANonHolderReadsTheHoldersMemory(t *testing.T) {
	t.Parallel()
	f := newFleet()
	a, b := newNode(t, "node-a:1"), newNode(t, "node-b:1")
	a.remember(t, "swe", "current", 5)
	b.remember(t, "swe", "stale", 2)
	f.hold(t, "swe", a.owner)
	f.reader(t, a, "swe")
	readB := f.reader(t, b)

	got, err := readB.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if got.HeldBy != "node-a" {
		t.Errorf("held_by = %q, want node-a — the node that holds the seat", got.HeldBy)
	}
	if got.DiaryTotal != 5 || got.EpisodesTotal != 5 || len(got.Diary) != 5 {
		t.Errorf("a diary of %d (total %d) and %d episodes, want the holder's 5 of each",
			len(got.Diary), got.DiaryTotal, got.EpisodesTotal)
	}
	for _, row := range got.Diary {
		if !strings.HasPrefix(row.Content, "current") {
			t.Errorf("the answer carries %q from a copy the holder does not keep", row.Content)
		}
	}
}

// A SEAT IS READ FROM ITS HOLDER WHATEVER THE READER'S CLOCK SAYS of its lease:
// the lease table's clock runs ninety seconds behind the readers', so @swe's
// one-minute lease is live by the store and past its deadline on node-b's
// clock. A read of its memory and the overview are both answered by node-a
// (the coord package doc, "A lease a read hands out is the store's word").
//
// Mutation: judge the lease on the reader's clock, in Reader.read or in
// Reader.Overview, and that read answers @swe as held by nobody.
func TestASeatIsReadFromItsHolderWhateverTheReadersClock(t *testing.T) {
	t.Parallel()
	f := &fleet{broker: memory.NewBroker(), leases: &coordmemory.Backend{
		Clock: func() time.Time { return time.Now().Add(-90 * time.Second) },
	}}
	a, b := newNode(t, "node-a:1"), newNode(t, "node-b:1")
	a.remember(t, "swe", "current", 3)
	f.hold(t, "swe", a.owner)
	f.reader(t, a, "swe")
	readB := f.reader(t, b)

	got, err := readB.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil || got.HeldBy != "node-a" || got.DiaryTotal != 3 {
		t.Errorf("@swe's memory read from node-b is held by %q with %d notes (%v), want node-a's 3",
			got.HeldBy, got.DiaryTotal, err)
	}
	overview, err := readB.Overview(t.Context(), seatsOf("swe"))
	if err != nil {
		t.Fatalf("Overview: %v", err)
	}
	if row := overview.Seats[0]; row.HeldBy != "node-a" || row.DiaryTotal != 3 {
		t.Errorf("@swe's overview row is %+v, want node-a's 3 notes", row)
	}
}

// A SEAT NO NODE HOLDS HAS NO CURRENT COPY, and none is shown.
//
// This node's disk has @swe's rows from the last time it ran the seat. They are
// real and of unknown age, and drawing them as the seat's memory is the stale
// answer this package exists to stop: the answer is empty and says why.
func TestASeatNobodyHoldsIsAnsweredEmptyAndSaysSo(t *testing.T) {
	t.Parallel()
	f := newFleet()
	b := newNode(t, "node-b:1")
	b.remember(t, "swe", "stale", 3)
	read := f.reader(t, b)

	got, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if got.HeldBy != memread.HolderNone {
		t.Errorf("held_by = %q, want %q", got.HeldBy, memread.HolderNone)
	}
	if len(got.Diary) != 0 || got.DiaryTotal != 0 || got.LatestReflection != nil {
		t.Errorf("an unheld seat answered %d diary rows (total %d) from a copy nobody "+
			"keeps current", len(got.Diary), got.DiaryTotal)
	}
	if got.Diary == nil || got.Episodes == nil || got.Skills == nil || got.Counterparties == nil {
		t.Error("an empty answer omits a list rather than sending it empty")
	}
}

// A HOLDER THAT DOES NOT ANSWER IS AN UNKNOWN, never an empty memory.
//
// The lease names an incarnation that serves nothing — gone since, draining,
// or its heartbeat lapsed — and it is asked like any other. The read fails as
// unavailable, which a screen retries; answering "this seat remembers nothing"
// would be a claim nobody made.
func TestASilentHolderIsUnavailableNotEmpty(t *testing.T) {
	t.Parallel()
	f := newFleet()
	b := newNode(t, "node-b:1")
	f.hold(t, "swe", "node-c:9")
	read := f.reader(t, b)

	_, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if !errors.Is(err, memread.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if !strings.Contains(err.Error(), "node-c") {
		t.Errorf("err = %v — it should name the node that did not answer", err)
	}
}

// A HOLDER STILL TAKING THE SEAT IS NOT YET CURRENT, on this node or another.
//
// A seat is hydrated before its mailbox attaches, and between the two its
// memory is still arriving. Asked of itself or of a peer, that node refuses
// rather than answering a page that is short.
func TestAHolderStillTakingTheSeatRefuses(t *testing.T) {
	t.Parallel()
	f := newFleet()
	a, b := newNode(t, "node-a:1"), newNode(t, "node-b:1")
	a.remember(t, "swe", "arriving", 1)
	f.hold(t, "swe", a.owner)
	readA := f.reader(t, a) // holds the lease, has not attached
	readB := f.reader(t, b)

	for name, read := range map[string]*memread.Reader{"itself": readA, "a peer": readB} {
		if _, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{}); !errors.Is(err, memread.ErrUnavailable) {
			t.Errorf("asked by %s: err = %v, want ErrUnavailable", name, err)
		}
	}
}

// ONLY THE INCARNATION THE LEASE NAMES ANSWERS.
//
// node-a restarted: its old incarnation still serves (a process mid-teardown)
// and still has the seat in its attached set. The lease names the new one, and
// the read is its answer — the old one's copy is from a tenure that ended.
func TestOnlyTheIncarnationTheLeaseNamesAnswers(t *testing.T) {
	t.Parallel()
	f := newFleet()
	old, fresh, asker := newNode(t, "node-a:old"), newNode(t, "node-a:new"), newNode(t, "node-b:1")
	old.remember(t, "swe", "old", 1)
	fresh.remember(t, "swe", "new", 2)
	f.hold(t, "swe", fresh.owner)
	f.reader(t, old, "swe")
	f.reader(t, fresh, "swe")
	read := f.reader(t, asker)

	got, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if got.DiaryTotal != 2 || len(got.Diary) == 0 || !strings.HasPrefix(got.Diary[0].Content, "new") {
		t.Errorf("answered %+v, want the new incarnation's two notes", got.Diary)
	}
}

// A NODE WITH NO BROKER IS THE FLEET: its store is the only copy there is.
func TestANodeWithNoBrokerAnswersItself(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	n.remember(t, "swe", "only", 2)
	read := &memread.Reader{Owner: n.owner, Local: n.stores}
	got, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if got.HeldBy != "solo" || got.DiaryTotal != 2 {
		t.Errorf("held_by %q with %d notes, want solo with 2", got.HeldBy, got.DiaryTotal)
	}
}

// THE TOTALS ARE THE SEAT'S WHOLE SET, NOT THE PAGE.
//
// A panel that counted the rows it was sent reported the page size for exactly
// the seats whose memory had outgrown it. Every collection carries its count
// beside a page that is cut, and the latest reflection is the newest entry
// whatever the page — a page of one included.
func TestEveryCollectionCarriesItsTotalBesideItsPage(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	held := memread.PageLimit + 7
	n.remember(t, "swe", "seat", held)
	for i := range held {
		name := "skill-" + strconv.Itoa(i)
		if err := n.stores.Skills.Insert(t.Context(), learning.Skill{
			ID: name, AgentHandle: "swe", Name: name, Description: "drafted",
			CreatedAt: pinned, UpdatedAt: pinned,
		}); err != nil {
			t.Fatalf("skill: %v", err)
		}
		if _, err := n.stores.Profiles.(*learning.Counterparties).Record(t.Context(), learning.Observation{
			Observer: "swe", Subject: learning.Subject{Handle: "peer-" + strconv.Itoa(i), Name: name},
			At: pinned.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatalf("profile: %v", err)
		}
	}
	read := &memread.Reader{Owner: n.owner, Local: n.stores}

	page, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	for name, got := range map[string][2]int{
		"diary":          {len(page.Diary), page.DiaryTotal},
		"episodes":       {len(page.Episodes), page.EpisodesTotal},
		"skills":         {len(page.Skills), page.SkillsTotal},
		"counterparties": {len(page.Counterparties), page.CounterpartiesTotal},
	} {
		if got[0] != memread.PageLimit || got[1] != held {
			t.Errorf("%s: a page of %d with a total of %d, want %d of %d",
				name, got[0], got[1], memread.PageLimit, held)
		}
	}

	one, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{Limit: 1})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if len(one.Diary) != 1 || one.DiaryTotal != held {
		t.Errorf("a page of one carries %d of %d", len(one.Diary), one.DiaryTotal)
	}
	newest := "seat note " + strconv.Itoa(held-1)
	if one.LatestReflection == nil || one.LatestReflection.Content != newest {
		t.Errorf("latest reflection = %+v, want the newest entry %q", one.LatestReflection, newest)
	}
}

// ONBOARDED MEANS FINISHED, and the instant is when the seat FIRST onboarded.
//
// A claimed pass writes the marker row with no chain, which is not an
// onboarding; `onboarded_at` stays empty until a pass marks it, and a later
// re-onboarding keeps the first instant.
func TestOnboardedAtIsSetOnlyOnceAPassFinished(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	read := &memread.Reader{Owner: n.owner, Local: n.stores}
	if _, err := n.stores.Onboarding.Claim(t.Context(), seatID("swe").String(), pinned, time.Minute); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	claimed, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if claimed.OnboardedAt != "" {
		t.Errorf("onboarded_at = %q for a pass claimed and never finished", claimed.OnboardedAt)
	}
	if err := n.stores.Onboarding.Mark(t.Context(), learning.Marker{
		AgentID: seatID("swe").String(), ChainHash: "chain-1", Handle: "swe",
	}, pinned.Add(time.Minute)); err != nil {
		t.Fatalf("Mark: %v", err)
	}
	marked, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if marked.OnboardedAt == "" {
		t.Fatal("onboarded_at is empty for a seat whose pass finished")
	}
	if got, _ := time.Parse(time.RFC3339Nano, marked.OnboardedAt); got.After(pinned.Add(time.Minute)) {
		t.Errorf("onboarded_at = %s, after the pass that marked it", marked.OnboardedAt)
	}
}

// EVERY KEY ON EVERY ANSWER. A client cannot tell "this seat has learned
// nothing" from "this answer does not carry that half" if the key is simply
// not there, and both are ordinary states — so an answer about a seat with no
// memory at all sends every list empty and every total zero.
func TestAnEmptyMemoryCarriesEveryKey(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	read := &memread.Reader{Owner: n.owner, Local: n.stores}
	got, err := read.Memory(t.Context(), seatOf("nobody"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"diary", "episodes", "skills", "counterparties"} {
		if list, ok := body[key].([]any); !ok || len(list) != 0 {
			t.Errorf("%s = %#v, want an empty list", key, body[key])
		}
	}
	for _, key := range []string{"diary_total", "episodes_total", "skills_total",
		"counterparties_total", "onboarded_at", "held_by"} {
		if _, ok := body[key]; !ok {
			t.Errorf("the answer omits %s", key)
		}
	}
	if v, ok := body["latest_reflection"]; !ok || v != nil {
		t.Errorf("latest_reflection = %#v, want present and null", v)
	}
}

// THE PROFILES ARE READ A PAGE AT A TIME, in the store. The half-page this
// read draws was cut from the store's whole listing — two hundred trait bags
// read to keep the Overview's one row, on a poll.
func TestTheProfilesAreAskedForThePageAndNoMore(t *testing.T) {
	t.Parallel()
	asked := &askedProfiles{}
	local := &memread.Stores{Profiles: asked}
	for _, c := range []struct{ page, want int }{{1, 1}, {0, memread.PageLimit}, {500, memread.PageLimit}} {
		if _, err := local.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{Limit: c.page}); err != nil {
			t.Fatalf("Memory: %v", err)
		}
		if asked.limit != c.want {
			t.Errorf("a memory page of %d asked the profiles for %d, want %d", c.page, asked.limit, c.want)
		}
	}
}

// askedProfiles records the page it was asked for.
type askedProfiles struct{ limit int }

func (a *askedProfiles) List(_ context.Context, _ string, limit, _ int) ([]learning.Profile, error) {
	a.limit = limit
	return nil, nil
}

func (a *askedProfiles) Count(context.Context, string) (int, error) { return 0, nil }

// stubProfiles answers fixtures, or fails.
type stubProfiles struct {
	profiles []learning.Profile
	err      error
}

func (s stubProfiles) List(_ context.Context, _ string, limit, _ int) ([]learning.Profile, error) {
	return s.profiles[:min(limit, len(s.profiles))], s.err
}

func (s stubProfiles) Count(context.Context, string) (int, error) { return len(s.profiles), s.err }

// WHAT A SEAT LEARNED ABOUT A COLLEAGUE, as a screen reads it: both instants —
// they measure different cadences, and the gap between them is what says this
// seat has stopped learning about somebody it still works with — whether the
// subject is a seat of this company, and each identity only for its own kind.
func TestAProfileCarriesBothInstantsAndOneIdentity(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	seen := pinned.Add(-24 * time.Hour)
	n.stores.Profiles = stubProfiles{profiles: []learning.Profile{
		{
			Observer: "swe", Subject: learning.Subject{Handle: "cto", Name: "Cy"},
			Traits: map[string]any{"prefers": "async"}, InteractionCount: 7,
			FirstSeenAt: seen, LastUpdatedAt: pinned, LastCorroboratedAt: seen,
		},
		{
			Observer: "swe", InteractionCount: 1,
			Subject:     learning.Subject{ExternalID: "U0FOUNDER", Platform: "slack", Name: "Ada"},
			FirstSeenAt: seen, LastUpdatedAt: seen, LastCorroboratedAt: seen,
		},
	}}
	read := &memread.Reader{Owner: n.owner, Local: n.stores}
	got, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if len(got.Counterparties) != 2 || got.CounterpartiesTotal != 2 {
		t.Fatalf("%d profiles of %d, want 2 of 2", len(got.Counterparties), got.CounterpartiesTotal)
	}
	seat, person := got.Counterparties[0], got.Counterparties[1]
	if !seat.Resolved || seat.Subject.Handle != "cto" || seat.Subject.ExternalID != "" {
		t.Errorf("a seat subject = %+v, want resolved with only its handle", seat)
	}
	if person.Resolved || person.Subject.ExternalID != "U0FOUNDER" || person.Subject.Platform != "slack" {
		t.Errorf("a person on a surface = %+v, want unresolved with its platform identity", person)
	}
	if !seat.LastUpdatedAt.Equal(pinned) || !seat.LastCorroboratedAt.Equal(seen) ||
		seat.Interactions != 7 {
		t.Errorf("a profile's instants = %+v, want both carried as recorded", seat)
	}
	if person.Traits == nil {
		t.Error("a profile with no traits carries null rather than an empty map")
	}
}

// AN ERROR IS NOT AN EMPTY LIST. Everything in `learning` is best effort for a
// TURN, which must not die because a store was slow; a screen reporting "this
// seat has worked with nobody" when the store could not be reached is the
// collapse the three-valued answers exist to prevent.
func TestAFailedProfileReadIsNotAnEmptyList(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	sentinel := errors.New("the store could not be reached")
	n.stores.Profiles = stubProfiles{err: sentinel}
	read := &memread.Reader{Owner: n.owner, Local: n.stores}
	if _, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{}); !errors.Is(err, sentinel) {
		t.Errorf("a failed profile read answered %v, want the failure", err)
	}
}

// THE PAGE IS BOUNDED IN BOTH DIRECTIONS. A store applies a LIMIT only when
// one is positive, so an absent or negative page would read a seat's whole
// collection through the process; and a memory page past the limit would carry
// a store's worth of rows to a panel that draws fifty.
//
// Mutation: let Page answer a negative ask as asked, and the second case goes
// red.
func TestThePagesAreBoundedInBothDirections(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		asked, memory int
	}{
		{"absent or zero", 0, memread.PageLimit},
		{"negative", -1, memread.PageLimit},
		{"inside", 7, 7},
		{"past the memory page", memread.PageLimit + 1, memread.PageLimit},
	} {
		if got := memread.Page(c.asked); got != c.memory {
			t.Errorf("%s: a memory page of %d, want %d", c.name, got, c.memory)
		}
	}
}

// THE SKILL PAGE IS TAKEN IN THE STORE rather than out of a fully read library.
//
// The page's bound is [learning.ListOptions.Limit], which the listing's SQL
// honours — and its zero value is the unbounded setting every non-paging
// caller of a whole read (the prefetch's offer, the refiner) relies on, so a
// bound that leaked into the default would silently truncate all of them. Both
// are asserted.
func TestTheSkillPageIsBoundedInTheStore(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	held := memread.PageLimit + 7
	for i := range held {
		name := "skill-" + strconv.Itoa(i)
		if err := n.stores.Skills.Insert(t.Context(), learning.Skill{
			ID: name, AgentHandle: "swe", Name: name, Description: "drafted",
			Content:   strings.Repeat("a body a page never renders. ", 64),
			CreatedAt: pinned, UpdatedAt: pinned,
		}); err != nil {
			t.Fatalf("insert %s: %v", name, err)
		}
	}
	page, err := n.stores.Skills.Listing(t.Context(), "swe",
		learning.ListOptions{Limit: memread.PageLimit}, memread.CollectionBytes)
	if err != nil {
		t.Fatalf("bounded listing: %v", err)
	}
	if len(page) != memread.PageLimit {
		t.Errorf("a listing bounded to %d read %d", memread.PageLimit, len(page))
	}
	whole, err := n.stores.Skills.List(t.Context(), "swe", learning.ListOptions{})
	if err != nil {
		t.Fatalf("unbounded listing: %v", err)
	}
	if len(whole) != held {
		t.Errorf("the zero Limit read %d of %d: it is the unbounded setting", len(whole), held)
	}
}

// AN EPISODE ROW SAYS WHAT IT IS. A raw row carries what woke the turn, what it
// was asked and what it did under their own names; a compacted row carries its
// pattern, how many of its turns ended done and what varied — the three things
// query_episodes answers a seat with, so the screen is not left drawing a
// compacted row as a turn with no summary.
func TestAnEpisodeRowSaysWhatItIs(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	for _, ep := range []learning.Episode{{
		ID: "raw", Handle: "swe", TurnID: "turn-1", WorkKey: "wk-raw", Kind: learning.KindRaw,
		TaskSummary: "Message from Ana: Slack message", Ask: "The staging deploy keeps failing.",
		PlanSummary: "Rolled staging back to v41.", ReviewOutcome: "done",
		StartedAt: pinned, EndedAt: pinned.Add(time.Minute),
	}, {
		ID: "folded", Handle: "swe", WorkKey: "wk-folded", Kind: learning.KindCompacted, Count: 12,
		CommonTaskPattern: "Triaging a failed staging deploy", SuccessRate: 0.75,
		NotablePatterns: "Two went to the SRE lead.", ReviewOutcome: "done",
		StartedAt: pinned.Add(-time.Hour), EndedAt: pinned,
	}} {
		if _, err := n.stores.Episodes.Append(t.Context(), ep); err != nil {
			t.Fatalf("episode %s: %v", ep.ID, err)
		}
	}
	got, err := (&memread.Reader{Owner: n.owner, Local: n.stores}).Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	rows := map[string]memread.EpisodeRow{}
	for _, row := range got.Episodes {
		rows[row.ID] = row
	}
	raw, folded := rows["raw"], rows["folded"]
	if raw.TaskSummary != "Message from Ana: Slack message" || raw.Ask != "The staging deploy keeps failing." ||
		raw.PlanSummary != "Rolled staging back to v41." || raw.Compaction != nil {
		t.Errorf("the raw row = %+v, want its label, its ask and what it did, and no compaction", raw)
	}
	if c := folded.Compaction; !folded.Compacted || folded.Count != 12 || c == nil ||
		c.CommonTaskPattern != "Triaging a failed staging deploy" || c.Done != 9 ||
		c.NotablePatterns != "Two went to the SRE lead." {
		t.Errorf("the compacted row = %+v (%+v), want its pattern, 9 of 12 done and what varied",
			folded, folded.Compaction)
	}
}

// A LISTED EPISODE CARRIES THE OPENINGS OF ITS LONG TEXTS, AND ONE READ HAS THEM
// WHOLE. An episode's ask is bounded only by the event that delivered it and its
// account by nothing, so a listed row carries each as its opening — cut on a
// rune boundary, never inside a character — with the size of the whole beside
// it, and the `episode` read returns the row with both complete. An id the seat
// does not hold, or another seat's, is no episode rather than a failure.
func TestAListedEpisodeCarriesItsOpeningsAndOneReadHasItWhole(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	ask := strings.Repeat("ünïcode in a pasted log line; ", 200)
	account := strings.Repeat("rolled back and filed the regression. ", 80)
	for _, ep := range []learning.Episode{{
		ID: "long", Handle: "swe", TurnID: "turn-1", WorkKey: "wk-long", Kind: learning.KindRaw,
		TaskSummary: "Message from Ana: Slack message", Ask: ask, PlanSummary: account,
		ReviewOutcome: "done", StartedAt: pinned, EndedAt: pinned.Add(time.Minute),
	}, {
		ID: "theirs", Handle: "cto", TurnID: "turn-2", WorkKey: "wk-theirs", Kind: learning.KindRaw,
		TaskSummary: "another seat's turn", StartedAt: pinned, EndedAt: pinned.Add(time.Minute),
	}} {
		if _, err := n.stores.Episodes.Append(t.Context(), ep); err != nil {
			t.Fatalf("episode %s: %v", ep.ID, err)
		}
	}
	reader := &memread.Reader{Owner: n.owner, Local: n.stores}
	got, err := reader.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil || len(got.Episodes) != 1 {
		t.Fatalf("Memory = %d episodes, %v", len(got.Episodes), err)
	}
	row := got.Episodes[0]
	if len(row.Ask) > memread.ListedTextBytes || !utf8.ValidString(row.Ask) ||
		!strings.HasPrefix(ask, row.Ask) || row.AskBytes != len(ask) {
		t.Fatalf("the listed ask is %d bytes (valid %v) of a %d-byte text named %d, want "+
			"its opening of at most %d bytes, whole characters, and the whole size",
			len(row.Ask), utf8.ValidString(row.Ask), len(ask), row.AskBytes, memread.ListedTextBytes)
	}
	if len(row.PlanSummary) > memread.ListedTextBytes || !strings.HasPrefix(account, row.PlanSummary) ||
		row.PlanSummaryBytes != len(account) {
		t.Fatalf("the listed account is %d bytes of %d named %d, want its opening and the "+
			"whole size", len(row.PlanSummary), len(account), row.PlanSummaryBytes)
	}

	whole, err := reader.Episode(t.Context(), seatOf("swe"), "long")
	if err != nil || whole.Episode == nil {
		t.Fatalf("Episode = %+v, %v", whole, err)
	}
	if e := whole.Episode; e.Ask != ask || e.PlanSummary != account ||
		e.AskBytes != len(ask) || e.PlanSummaryBytes != len(account) || whole.HeldBy != "solo" {
		t.Fatalf("the episode read whole carries a %d-byte ask and a %d-byte account (held "+
			"by %q), want both whole", len(e.Ask), len(e.PlanSummary), whole.HeldBy)
	}
	for _, id := range []string{"gone", "theirs"} {
		if absent, err := reader.Episode(t.Context(), seatOf("swe"), id); err != nil || absent.Episode != nil {
			t.Errorf("reading %q of swe = %+v, %v; want no episode and no failure", id, absent, err)
		}
	}
}

// WHAT A SEAT IS SHOWN WHOLE IS LISTED WHOLE. The screen's opening is the
// prompt's own figure (learning.EpisodeAccountBytes): an ask exactly that long
// is one a recalled turn shows a seat whole — no rewrite asked for — and the
// listing carries it whole too; a byte longer, the prompt condenses it and the
// listing opens it. Two figures, they drift: a screen cutting what every seat
// reads whole, or listing whole what no seat was ever shown.
func TestWhatASeatIsShownWholeIsListedWhole(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	at := learning.EpisodeAccountBytes
	shown := strings.Repeat("x", at)
	turns := []learning.Episode{{
		ID: "shown", Handle: "swe", TurnID: "turn-1", WorkKey: "wk-shown", Kind: learning.KindRaw,
		TaskSummary: "a message", Ask: shown, StartedAt: pinned, EndedAt: pinned.Add(time.Minute),
	}, {
		ID: "condensed", Handle: "swe", TurnID: "turn-2", WorkKey: "wk-condensed", Kind: learning.KindRaw,
		TaskSummary: "a message", Ask: shown + "y", StartedAt: pinned, EndedAt: pinned.Add(2 * time.Minute),
	}}
	for _, ep := range turns {
		if _, err := n.stores.Episodes.Append(t.Context(), ep); err != nil {
			t.Fatalf("episode %s: %v", ep.ID, err)
		}
	}
	// The zero binding can rewrite nothing: a text the prompt asks it to
	// condense would fail, and one shown whole never reaches it.
	if prompt := learning.PastTurns(t.Context(), turns[:1], compact.Bound{}, at); prompt[0].Ask != shown {
		t.Fatalf("the prompt showed a %d-byte ask as %q, want it whole", at, prompt[0].Ask)
	}
	reader := &memread.Reader{Owner: n.owner, Local: n.stores}
	got, err := reader.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil || len(got.Episodes) != 2 {
		t.Fatalf("Memory = %d episodes, %v", len(got.Episodes), err)
	}
	listed := map[string]memread.EpisodeRow{}
	for _, row := range got.Episodes {
		listed[row.ID] = row
	}
	if row := listed["shown"]; row.Ask != shown || row.AskBytes != at {
		t.Fatalf("the ask a seat is shown whole was listed as %d of %d bytes", len(row.Ask), row.AskBytes)
	}
	if row := listed["condensed"]; len(row.Ask) >= row.AskBytes || row.AskBytes != at+1 {
		t.Fatalf("an ask the prompt condenses was listed as %d of %d bytes, want its opening",
			len(row.Ask), row.AskBytes)
	}
}

// A PAGE OF LONG ASKS IS NOT REFUSED BY THE TRANSPORT. Fifty turns woken by
// large pasted logs were fifty whole asks in one reply, past what the transport
// carries, and the holder refused the whole memory read — the screen showed the
// seat unavailable for as long as those were its newest turns. Listed as their
// openings, the page is a few dozen kilobytes.
func TestAPageOfLongAsksIsAnsweredByItsHolder(t *testing.T) {
	t.Parallel()
	f := newFleet()
	a, b := newNode(t, "node-a:1"), newNode(t, "node-b:1")
	ask := strings.Repeat("x", queue.MaxPayloadBytes/memread.PageLimit+1)
	for i := range memread.PageLimit {
		at := pinned.Add(time.Duration(i) * time.Second)
		if _, err := a.stores.Episodes.Append(t.Context(), learning.Episode{
			ID: "ep-" + strconv.Itoa(i), Handle: "swe", TurnID: "turn-" + strconv.Itoa(i),
			WorkKey: "wk-" + strconv.Itoa(i), TaskSummary: "a pasted log", Ask: ask,
			StartedAt: at, EndedAt: at.Add(time.Minute),
		}); err != nil {
			t.Fatalf("episode: %v", err)
		}
	}
	f.hold(t, "swe", a.owner)
	f.reader(t, a, "swe")
	readB := f.reader(t, b)
	// Judged by the budget a screen's read is given, not the fixture's
	// shorter one. The fixture's 500ms is sized for a holder answering from a
	// handful of short rows; this holder reads fifty asks of 160 KB out of its
	// store and cuts each to its opening, under the race detector, and on a
	// loaded runner that alone took longer than 500ms. What this case claims
	// is that the page fits the transport, and a read that timed out says
	// nothing about that either way.
	readB.Budget = memread.DefaultBudget
	got, err := readB.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("a page of %d asks of %d bytes each was refused: %v", memread.PageLimit,
			len(ask), err)
	}
	if len(got.Episodes) != memread.PageLimit || got.Episodes[0].AskBytes != len(ask) {
		t.Fatalf("the page carried %d episodes, the first naming a %d-byte ask; want all %d "+
			"and the whole size", len(got.Episodes), got.Episodes[0].AskBytes, memread.PageLimit)
	}
}

// A MEMORY PAGE IS HELD TO ITS BYTES, EACH COLLECTION TO ITS SHARE. The answer
// is one reply, and fifty rows bound nothing when an episode's label, a skill's
// description and a profile's traits are unbounded: so each is read to a fixed
// share of the reply, ending before the row that would pass it. A cut page
// still says how many there are, a seat whose one row alone is past its share
// is still shown it, and a skill's body, which a page never draws, is never
// read, so a library of large bodies still lists. The diary takes no share: a
// note is bounded where it is written.
//
// Mutations, each red: read the collections to the whole of pageBytes; ignore
// any one collection's bound; drop the first-row rule; list skills through the
// whole read, body counted.
func TestAMemoryPageIsHeldToItsBytesEachCollectionToItsShare(t *testing.T) {
	t.Parallel()
	n := newNode(t, "solo:1")
	third := strings.Repeat("x", memread.CollectionBytes/3)
	whole := strings.Repeat("y", memread.CollectionBytes+1)
	seed := func(handle, text string, count int) {
		t.Helper()
		for i := range count {
			at := pinned.Add(time.Duration(i) * time.Minute)
			name := handle + "-" + strconv.Itoa(i)
			if _, err := n.stores.Episodes.Append(t.Context(), learning.Episode{
				ID: name, Handle: handle, TurnID: "turn-" + name, WorkKey: "wk-" + name,
				TaskSummary: text, StartedAt: at, EndedAt: at.Add(time.Second),
			}); err != nil {
				t.Fatalf("episode: %v", err)
			}
			if err := n.stores.Skills.Insert(t.Context(), learning.Skill{
				ID: name, AgentHandle: handle, Name: name, Description: text,
				Content: whole, CreatedAt: at, UpdatedAt: at,
			}); err != nil {
				t.Fatalf("skill: %v", err)
			}
			if _, err := n.stores.Profiles.(*learning.Counterparties).Record(t.Context(),
				learning.Observation{
					Observer: handle, Subject: learning.Subject{Handle: "colleague-" + strconv.Itoa(i)},
					Traits: map[string]any{"notes": text}, At: at,
				}); err != nil {
				t.Fatalf("profile: %v", err)
			}
		}
	}
	seed("swe", third, 4)
	seed("big", whole, 1)
	for i := range 5 {
		if err := n.stores.Diary.Write(t.Context(), learning.DiaryEntry{
			ID: "note-" + strconv.Itoa(i), AgentID: seatID("swe").String(),
			Kind: learning.DiaryLong, Content: strings.Repeat("n", learning.MaxContentChars),
			Source: learning.PersistSource, CreatedAt: startedAt(pinned.Add(time.Duration(i) * time.Second)),
		}); err != nil {
			t.Fatalf("diary: %v", err)
		}
	}
	read := &memread.Reader{Owner: n.owner, Local: n.stores}

	got, err := read.Memory(t.Context(), seatOf("swe"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	for _, c := range []struct {
		name          string
		listed, total int
	}{
		{"episodes", len(got.Episodes), got.EpisodesTotal},
		{"skills", len(got.Skills), got.SkillsTotal},
		{"counterparties", len(got.Counterparties), got.CounterpartiesTotal},
	} {
		if c.listed != 2 || c.total != 4 {
			t.Errorf("%s: %d listed of %d, want the 2 rows of a third each that a share "+
				"of %d bytes holds, of 4", c.name, c.listed, c.total, memread.CollectionBytes)
		}
	}
	if len(got.Diary) != 5 || got.DiaryTotal != 5 {
		t.Errorf("the diary listed %d of %d, want all 5: it takes no share", len(got.Diary), got.DiaryTotal)
	}

	big, err := read.Memory(t.Context(), seatOf("big"), memread.MemoryQuery{})
	if err != nil {
		t.Fatalf("Memory: %v", err)
	}
	if len(big.Episodes) != 1 || len(big.Skills) != 1 || len(big.Counterparties) != 1 {
		t.Errorf("a seat whose one row of each is past its share listed %d episodes, %d "+
			"skills, %d profiles; want each row shown", len(big.Episodes), len(big.Skills),
			len(big.Counterparties))
	}
}

// THE SHARES FIT THE REPLY. The memory answer is one reply, so the most its
// rows can hold — three collections at their shares and a page of diary notes
// at the length a note is written to — is held inside pageBytes, and pageBytes
// inside half the reply, the other half the envelope's and the encoding's.
// A share read as a figure of its own grows the page past the transport.
//
// Mutations, each red: read each collection to the whole of pageBytes; take
// the whole reply as pageBytes.
func TestTheCollectionsSharesFitTheReply(t *testing.T) {
	t.Parallel()
	rows := 3*memread.CollectionBytes + memread.PageLimit*learning.MaxContentChars
	if rows > memread.PageBytes {
		t.Errorf("three shares of %d and a page of diary notes are %d bytes, past the page's %d",
			memread.CollectionBytes, rows, memread.PageBytes)
	}
	if 2*memread.PageBytes > queue.MaxPayloadBytes {
		t.Errorf("a page of %d bytes leaves the reply of %d less than half for its envelope",
			memread.PageBytes, queue.MaxPayloadBytes)
	}
}

// startedAt is a stamp minted at at on an unmeasured clock.
func startedAt(at time.Time) fleettime.Started {
	return fleettime.New(func() time.Time { return at }, nil).Started()
}
