package coordtest

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// ---- the agent meets ---------------------------------------------------- //

// WidestMeet is a meet holding every field at the bound [coord.Meet.Check]
// holds it to as stored, every byte of text one JSON writes as six where a
// field may hold one: the widest record the meets bucket takes.
func WidestMeet(id uuid.UUID) coord.Meet {
	at := time.Date(2026, 11, 24, 10, 0, 0, 123456789, time.UTC)
	code, ident := escapedText(coord.MaxMeetCodeBytes), escapedText(coord.MaxMeetIDBytes)
	session := escapedText(coord.MaxMeetRunBytes)
	ref := coord.MeetRef{Kind: code, ID: escapedText(coord.MaxMeetRefBytes)}
	m := coord.Meet{ID: id, Work: ref, Summary: escapedText(coord.MaxMeetSummaryBytes),
		Conversation: escapedText(coord.MaxConversationIDBytes),
		WorkItem:     widestJSON(coord.MaxMeetWorkItemBytes), Basis: code,
		WorkingFor: widestJSON(coord.MaxMeetWorkingForBytes),
		Caller:     coord.MeetCaller{Seat: escapedText(iam.MaxLogin), TurnID: ident, LaunchID: ident},
		Depth:      math.MinInt64, Seq: coord.MaxMeetSeq, Used: math.MinInt64, Budget: math.MinInt64,
		CloseReason: code, ClosedBy: escapedText(coord.MaxMeetKeyBytes), OutcomePosted: &ref,
		Outcome:  &coord.MeetOutcome{Seq: coord.MaxMeetSeq, By: coord.MaxMeetParticipants - 1, At: at},
		OpenedAt: at, LastAt: at, ClosedAt: at}
	for i := range coord.MaxMeetParticipants {
		seat := widestSeat(i)
		// A SESSION, never a run beside it: one holds either, and this key is the longer.
		m.Participants = append(m.Participants, coord.MeetParticipant{Seat: seat, Session: session, Needed: true,
			State: code, How: code, LaunchID: ident, TurnID: ident,
			ClaimedBy: &coord.MeetClaim{Node: strings.Repeat("n", coord.MaxNodeIDBytes), Epoch: math.MinInt64},
			Reason:    code, Since: coord.MaxMeetSeq, Spoke: coord.MaxMeetSeq, Asked: coord.MaxMeetSeq,
			Done: coord.MaxMeetSeq, Unread: coord.MaxMeetSeq, Waiting: &coord.MeetWaiting{Job: ident, Until: at},
			At: at})
	}
	for i := range coord.MaxMeetPeople {
		m.People = append(m.People, coord.MeetPerson{Kind: code, Name: widestSeat(i), Spoke: coord.MaxMeetSeq, At: at,
			Request: id, Asked: coord.MaxMeetSeq, AskedAt: at})
	}
	m.Steered = coord.MaxMeetSeq
	for range coord.MaxMeetUnsent {
		m.Unsent = append(m.Unsent, coord.MeetWord{Seq: coord.MaxMeetSeq, Kind: code,
			About: coord.MaxMeetParticipants - 1, Reason: code, To: 1<<coord.MaxMeetParticipants - 1,
			Recorded: true, At: at})
	}
	return m
}

// widestSeat is the i-th of distinct seat handles at their bound as stored.
func widestSeat(i int) string {
	return escapedText(iam.MaxLogin-6) + strings.Repeat(string(rune('a'+i)), 6)
}

// widestJSON is a JSON object of exactly n bytes as stored, every byte of its
// one string JSON writes as six.
func widestJSON(n int) json.RawMessage {
	return json.RawMessage(`{"w":"` + strings.Repeat(`\u003c`, (n-8)/6) + strings.Repeat("a", (n-8)%6) + `"}`)
}

// meetAt is a meet with a caller and two colleagues, opened at at.
func meetAt(id uuid.UUID, at time.Time) coord.Meet {
	return coord.Meet{ID: id, Summary: "settle the release date", Conversation: "meet:" + id.String(),
		Basis:      "called_by",
		WorkItem:   json.RawMessage(`{"backend":"worklet","id":"t-1","key":"ENG-1","project":"ENG"}`),
		WorkingFor: json.RawMessage(`{"kind":"seat","seat":"ceo"}`),
		Work:       coord.MeetRef{Kind: "work_item", ID: "t-1"},
		Caller:     coord.MeetCaller{Seat: "lead", TurnID: "turn-1", LaunchID: "launch-1"}, Depth: 1, Budget: 16,
		Participants: []coord.MeetParticipant{
			{Seat: "lead", Needed: true, State: "joined", How: "run", LaunchID: "launch-1", TurnID: "turn-1", At: at},
			{Seat: "eng", Needed: true, State: "called", At: at, ClaimedBy: &coord.MeetClaim{Node: "node-b", Epoch: 7}},
			{Seat: "qa", State: "declined", Reason: "at_capacity", At: at},
		},
		OpenedAt: at, LastAt: at}
}

func (h *fleetHarness) createMeet(m coord.Meet) {
	h.t.Helper()
	if created, err := h.f.CreateMeet(h.ctx, m); err != nil || !created {
		h.t.Fatalf("CreateMeet(%s) = %v, %v, want it created", m.ID, created, err)
	}
}

func (h *fleetHarness) meet(id uuid.UUID) (coord.Meet, bool) {
	h.t.Helper()
	m, found, err := h.f.Meet(h.ctx, id)
	if err != nil {
		h.t.Fatalf("Meet(%s): %v", id, err)
	}
	return m, found
}

func (h *fleetHarness) closeMeet(id uuid.UUID, at time.Time) {
	h.t.Helper()
	if _, found, err := h.f.UpdateMeet(h.ctx, id, func(m coord.Meet) (coord.Meet, error) {
		m.ClosedAt, m.LastAt, m.CloseReason = at, at, "idle"
		return m, nil
	}); err != nil || !found {
		h.t.Fatalf("closing meet %s = %v, %v", id, found, err)
	}
}

func meetIDs(ms []coord.Meet) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

// sortedIDs is ids in the order a listing answers them: by their text.
func sortedIDs(ids ...uuid.UUID) []uuid.UUID {
	return slices.SortedFunc(slices.Values(ids), func(a, b uuid.UUID) int {
		return strings.Compare(a.String(), b.String())
	})
}

var errMeetRefused = errors.New("coordtest: the transition refuses")

var meetCases = []fleetCase{{
	// THE REASON IT IS FLEET STATE: a meet's seats are on different nodes,
	// and the node holding each decides from this record whether a message
	// reaches its run.
	name: "a meet created by one node is read whole by another",
	fn: func(h *fleetHarness) {
		at := h.now()
		want := meetAt(uuid.New(), at)
		want.Outcome, want.Participants[0].Done = &coord.MeetOutcome{Seq: 4, By: 1, At: at}, 5
		ada := coord.MeetPerson{Kind: "human", Name: "ada", Spoke: 6, At: at, Request: uuid.New(), Asked: 7, AskedAt: at}
		want.People, want.Steered = []coord.MeetPerson{ada}, 2
		h.createMeet(want)
		got, found, err := h.nodes(2)[1].Meet(h.ctx, want.ID)
		if err != nil || !found {
			h.t.Fatalf("a peer's Meet = %v, %v, want the meet a node created", found, err)
		}
		if !got.Open() || !got.OpenedAt.Equal(at) || got.Budget != 16 || got.Depth != 1 ||
			got.Caller != want.Caller || got.Work != want.Work || got.Conversation != want.Conversation ||
			got.Summary != want.Summary {
			h.t.Errorf("a peer read %+v, want %+v", got, want)
		}
		var item, by map[string]string
		if json.Unmarshal(got.WorkItem, &item) != nil || item["key"] != "ENG-1" ||
			json.Unmarshal(got.WorkingFor, &by) != nil || by["seat"] != "ceo" {
			h.t.Errorf("the work item and requester read %s and %s, want them whole", got.WorkItem, got.WorkingFor)
		}
		if len(got.Participants) != 3 {
			h.t.Fatalf("participants read %+v, want the three written", got.Participants)
		}
		if o := got.Outcome; o == nil || o.Seq != 4 || o.By != 1 || !o.At.Equal(at) || got.Participants[0].Done != 5 {
			h.t.Errorf("the outcome reads %+v and lead done at %d, want eng's message 4 and 5", o, got.Participants[0].Done)
		}
		if !slices.Equal(got.People, want.People) || got.Steered != 2 {
			h.t.Errorf("the people read %+v, their messages %d, want %+v and 2", got.People, got.Steered, want.People)
		}
		eng := got.Participants[1]
		if eng.Seat != "eng" || eng.ClaimedBy == nil || *eng.ClaimedBy != (coord.MeetClaim{Node: "node-b", Epoch: 7}) ||
			eng.State != "called" || !eng.At.Equal(at) {
			h.t.Errorf("participants read %+v, want the three written", got.Participants)
		}
	},
}, {
	// Three-valued: "no such meet" refuses a message; only an error may mean
	// the store could not be read.
	name: "an unknown meet is a refusal, never an error, and is never created by an update",
	fn: func(h *fleetHarness) {
		id := uuid.New()
		if _, found := h.meet(id); found {
			h.t.Error("Meet invented a record")
		}
		called := false
		m, found, err := h.f.UpdateMeet(h.ctx, id, func(m coord.Meet) (coord.Meet, error) {
			called = true
			return m, nil
		})
		if err != nil || found || m.ID != uuid.Nil || called {
			h.t.Errorf("UpdateMeet of an unknown meet = %+v, %v, %v (apply called %v), want false, nil, "+
				"never applied", m, found, err, called)
		}
		if _, found := h.meet(id); found {
			h.t.Error("an update created the meet it did not find")
		}
	},
}, {
	// The id is minted per call, so a second create is a retried write of
	// one call: it must not reset a meet already carrying messages.
	name: "a duplicate create is a retry, not a reset",
	fn: func(h *fleetHarness) {
		at := h.now()
		m := meetAt(uuid.New(), at)
		h.createMeet(m)
		if _, _, err := h.f.UpdateMeet(h.ctx, m.ID, func(m coord.Meet) (coord.Meet, error) {
			m.Seq, m.Used = 3, 3
			return m, nil
		}); err != nil {
			h.t.Fatalf("UpdateMeet: %v", err)
		}
		again := meetAt(m.ID, at.Add(time.Hour))
		again.Caller.Seat = "mallory"
		if created, err := h.f.CreateMeet(h.ctx, again); err != nil || created {
			h.t.Fatalf("a second CreateMeet = %v, %v, want false and no error", created, err)
		}
		if got, _ := h.meet(m.ID); got.Seq != 3 || got.Caller.Seat != "lead" {
			h.t.Errorf("a duplicate create rewrote the meet: %+v", got)
		}
	},
}, {
	// THE PROPERTY THE COMPARE-AND-SWAP BUYS: each node writes its own
	// seat's moves into the one record, so a lost update is a seat whose
	// join, message or leave the meet never saw. Across [ContendingNodes]
	// nodes, so the store's arbitration between writers is what is
	// certified, not only one node's coalescing.
	name: "concurrent updates across nodes lose none",
	fn: func(h *fleetHarness) {
		m := meetAt(uuid.New(), h.now())
		h.createMeet(m)
		nodes := h.nodes(ContendingNodes)
		const each = 8
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make(chan error, each*len(nodes))
		for i := range each * len(nodes) {
			wg.Go(func() {
				<-start
				if _, _, err := nodes[i%len(nodes)].UpdateMeet(h.ctx, m.ID,
					func(m coord.Meet) (coord.Meet, error) {
						m.Seq++
						return m, nil
					}); err != nil {
					errs <- err
				}
			})
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			h.t.Fatalf("a concurrent update failed: %v", err)
		}
		if got, _ := h.meet(m.ID); got.Seq != each*len(nodes) {
			h.t.Errorf("seq = %d after %d concurrent increments, want every one", got.Seq, each*len(nodes))
		}
	},
}, {
	// A transition refuses (a closed meet, a seat not in it) by its error,
	// and that refusal must leave the record as it was, or a refused
	// message would still be counted.
	name: "an update apply refuses, or a record past its bounds, writes nothing",
	fn: func(h *fleetHarness) {
		m := meetAt(uuid.New(), h.now())
		h.createMeet(m)
		_, _, err := h.f.UpdateMeet(h.ctx, m.ID, func(m coord.Meet) (coord.Meet, error) {
			m.Seq = 99
			return m, errMeetRefused
		})
		if !errors.Is(err, errMeetRefused) {
			h.t.Errorf("UpdateMeet whose apply refused = %v, want its error as it is", err)
		}
		_, _, err = h.f.UpdateMeet(h.ctx, m.ID, func(m coord.Meet) (coord.Meet, error) {
			m.Seq = 99
			for i := range coord.MaxMeetParticipants {
				m.Participants = append(m.Participants, coord.MeetParticipant{Seat: widestSeat(i)})
			}
			return m, nil
		})
		h.tooLarge("an update to more seats than a meet holds", err)
		if got, _ := h.meet(m.ID); got.Seq != 0 || len(got.Participants) != 3 {
			h.t.Errorf("a refused update wrote: seq %d, %d participants", got.Seq, len(got.Participants))
		}
	},
}, {
	// A RUN OF A SEAT IS A PARTICIPANT BESIDE THE SEAT: keyed by the two, so a
	// meet holds the caller's seat and its runs, and any one of them twice is
	// refused rather than shadowing the other.
	name: "a seat and each of its runs are participants, and none is held twice",
	fn: func(h *fleetHarness) {
		m := meetAt(uuid.New(), h.now())
		m.Participants = append(m.Participants, coord.MeetParticipant{Seat: "lead", Run: "turn-2", State: "called",
			At: h.now()})
		h.createMeet(m)
		if got, _ := h.meet(m.ID); len(got.Participants) != 4 || got.Participants[3].Run != "turn-2" {
			h.t.Errorf("a meet holding lead and its run turn-2 read back %+v", got.Participants)
		}
		for name, twice := range map[string]coord.MeetParticipant{
			"the seat": {Seat: "lead", State: "called"},
			"the run":  {Seat: "lead", Run: "turn-2", State: "called"},
		} {
			if _, _, err := h.f.UpdateMeet(h.ctx, m.ID, func(m coord.Meet) (coord.Meet, error) {
				m.Participants = append(m.Participants, twice)
				return m, nil
			}); err == nil {
				h.t.Errorf("a meet naming %s twice was written", name)
			}
		}
	},
}, {
	// A seat's hold reads only the open ones, the sweep those owing a word
	// too, and a read surface every one.
	name: "each listing holds its meets: the open, the unsettled and every one, in id order",
	fn: func(h *fleetHarness) {
		at := h.now()
		a, b, c, owing := uuid.New(), uuid.New(), uuid.New(), uuid.New()
		for _, id := range []uuid.UUID{a, b, c, owing} {
			h.createMeet(meetAt(id, at))
		}
		h.closeMeet(c, at.Add(time.Minute))
		h.closeMeet(owing, at.Add(time.Minute))
		word := coord.MeetWord{Seq: 1, Kind: "closing", To: 0b11, At: at}
		if _, _, err := h.f.UpdateMeet(h.ctx, owing, func(m coord.Meet) (coord.Meet, error) {
			m.Unsent = []coord.MeetWord{word}
			return m, nil
		}); err != nil {
			h.t.Fatalf("UpdateMeet: %v", err)
		}
		unsettled, err := h.f.UnsettledMeets(h.ctx)
		if err != nil {
			h.t.Fatalf("UnsettledMeets: %v", err)
		}
		if got, want := meetIDs(unsettled), sortedIDs(a, b, owing); !slices.Equal(got, want) {
			h.t.Errorf("unsettled meets = %v, want the open ones and the one owing a word, %v", got, want)
		}
		if got, _ := h.meet(owing); len(got.Unsent) != 1 || got.Unsent[0] != word {
			h.t.Errorf("the word owed reads back %+v, want %+v", got.Unsent, word)
		}
		open, err := h.f.OpenMeets(h.ctx)
		if err != nil {
			h.t.Fatalf("OpenMeets: %v", err)
		}
		if got, want := meetIDs(open), sortedIDs(a, b); !slices.Equal(got, want) {
			h.t.Errorf("open meets = %v, want %v", got, want)
		}
		all, err := h.f.AllMeets(h.ctx)
		if err != nil {
			h.t.Fatalf("AllMeets: %v", err)
		}
		if got, want := meetIDs(all), sortedIDs(a, b, c, owing); !slices.Equal(got, want) {
			h.t.Errorf("all meets = %v, want %v", got, want)
		}
		for _, m := range all {
			if m.ID == c && (m.Open() || m.CloseReason != "idle") {
				h.t.Errorf("the closed meet is listed as %+v, want it closed with its reason", m)
			}
		}
	},
}, {
	// Its seats act on an open meet however long it runs, so the purge
	// takes only what closed before the horizon.
	name: "an open meet is never purged, however old",
	fn: func(h *fleetHarness) {
		at := h.now()
		old, recent, open := uuid.New(), uuid.New(), uuid.New()
		for _, id := range []uuid.UUID{old, recent, open} {
			h.createMeet(meetAt(id, at))
		}
		h.closeMeet(old, at)
		h.closeMeet(recent, at.Add(10*time.Hour))
		n, err := h.f.PurgeMeets(h.ctx, at.Add(time.Hour))
		if err != nil || n != 1 {
			h.t.Errorf("PurgeMeets = %d, %v, want the one closed before the cutoff", n, err)
		}
		if _, found := h.meet(old); found {
			h.t.Error("the meet closed before the cutoff survived the purge")
		}
		if _, found := h.meet(recent); !found {
			h.t.Error("a meet closed after the cutoff was purged")
		}
		if _, found := h.meet(open); !found {
			h.t.Error("an open meet was purged")
		}
	},
}, {
	name: "a caller changing what it read cannot reach the store",
	fn: func(h *fleetHarness) {
		m := meetAt(uuid.New(), h.now())
		m.Outcome = &coord.MeetOutcome{Seq: 2, By: 1, At: h.now()}
		m.People = []coord.MeetPerson{{Kind: "human", Name: "ada", Spoke: 1, At: h.now(), Request: uuid.New()}}
		h.createMeet(m)
		got, _ := h.meet(m.ID)
		got.Participants[0].State = "left"
		got.Participants[1].ClaimedBy.Epoch = 99
		got.WorkItem[0] = '['
		got.Outcome.Seq = 99
		got.People[0].Spoke = 99
		if again, _ := h.meet(m.ID); again.Participants[0].State != "joined" || again.WorkItem[0] != '{' ||
			again.Participants[1].ClaimedBy.Epoch != 7 || again.Outcome == nil || again.Outcome.Seq != 2 ||
			len(again.People) != 1 || again.People[0].Spoke != 1 {
			h.t.Errorf("the store took a caller's change: %+v", again)
		}
		var handed coord.Meet
		if _, _, err := h.f.UpdateMeet(h.ctx, m.ID, func(m coord.Meet) (coord.Meet, error) {
			handed = m
			return m, nil
		}); err != nil {
			h.t.Fatalf("UpdateMeet: %v", err)
		}
		handed.Participants[0].State = "left"
		if again, _ := h.meet(m.ID); again.Participants[0].State != "joined" {
			h.t.Error("the store took a change to the copy apply was handed, after its write")
		}
	},
}, {
	// A seat's wait call returns on the meet's next message, so a watch hands
	// it the state the meet is in, then never an older one, and the latest
	// once writers on every node are done; and it ends with its context, or
	// each wait call would leak one.
	name: "a meet's watch hears the newest state through concurrent writes and ends at cancel",
	fn: func(h *fleetHarness) {
		m := meetAt(uuid.New(), h.now())
		h.createMeet(m)
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchMeet(ctx, m.ID)
		if err != nil {
			h.t.Fatalf("WatchMeet: %v", err)
		}
		if first := next(h, updates, "meet"); !first.Found || first.Meet.ID != m.ID || first.Meet.Seq != 0 ||
			first.Meet.Summary != m.Summary {
			h.t.Fatalf("the watch's first state = %+v, want the meet as created", first)
		}
		nodes := h.nodes(ContendingNodes)
		const each = 3
		var wg sync.WaitGroup
		errs := make(chan error, each*len(nodes))
		for i := range each * len(nodes) {
			wg.Go(func() {
				if _, _, err := nodes[i%len(nodes)].UpdateMeet(h.ctx, m.ID,
					func(m coord.Meet) (coord.Meet, error) {
						m.Seq++
						return m, nil
					}); err != nil {
					errs <- err
				}
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			h.t.Fatalf("a concurrent update failed: %v", err)
		}
		for seq := 0; seq < each*len(nodes); {
			u := next(h, updates, "meet")
			if !u.Found || u.Meet.Seq <= seq {
				h.t.Fatalf("after seq %d the watch delivered %+v, want a later state of the meet", seq, u)
			}
			seq = u.Meet.Seq
		}
		cancel()
		awaitClosed(h, updates, "meet")
	},
}, {
	// A watch of a meet nobody created says so, and then hears its create:
	// "none yet" is a state, never an error or a silence.
	name: "a meet's watch says it has none, then hears its create, its close and its purge",
	fn: func(h *fleetHarness) {
		at := h.now()
		m := meetAt(uuid.New(), at)
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		updates, err := h.f.WatchMeet(ctx, m.ID)
		if err != nil {
			h.t.Fatalf("WatchMeet: %v", err)
		}
		if first := next(h, updates, "meet"); first.Found {
			h.t.Fatalf("the watch of a meet nobody created began with %+v, want none", first)
		}
		h.createMeet(m)
		if u := next(h, updates, "meet"); !u.Found || u.Meet.ID != m.ID {
			h.t.Fatalf("after the create the watch delivered %+v, want the meet", u)
		}
		h.closeMeet(m.ID, at)
		if u := next(h, updates, "meet"); !u.Found || u.Meet.Open() {
			h.t.Fatalf("after the close the watch delivered %+v, want the meet closed", u)
		}
		if n, err := h.f.PurgeMeets(h.ctx, at.Add(time.Minute)); err != nil || n != 1 {
			h.t.Fatalf("PurgeMeets = %d, %v", n, err)
		}
		if u := next(h, updates, "meet"); u.Found {
			h.t.Errorf("after the purge the watch delivered %+v, want none", u)
		}
	},
}}

// meetRecordCases hold every backend to a meet's bounds (coord's meets.go):
// the widest meet is written whole, created and updated, and each bound
// passed is refused as too large before anything is written.
//
// Mutation: drop a backend's Check, or one field of [coord.Meet.Check], and
// its past case is written.
var meetRecordCases = []fleetCase{{
	name: "a meet at its widest is written whole and one past a bound is refused",
	fn: func(h *fleetHarness) {
		widest := WidestMeet(uuid.New())
		h.createMeet(widest)
		got, _ := h.meet(widest.ID)
		if len(got.Participants) != coord.MaxMeetParticipants || got.Conversation != widest.Conversation ||
			got.Participants[3].Seat != widest.Participants[3].Seat {
			h.t.Errorf("the widest meet read back cut: %d participants", len(got.Participants))
		}
		if _, _, err := h.f.UpdateMeet(h.ctx, widest.ID, func(m coord.Meet) (coord.Meet, error) {
			return WidestMeet(m.ID), nil
		}); err != nil {
			h.t.Errorf("an update writing the widest meet = %v, want it written", err)
		}
		past := map[string]func(*coord.Meet){
			"a seat":           func(m *coord.Meet) { m.Participants[0].Seat += "<" },
			"a seat more":      func(m *coord.Meet) { m.Participants = append(m.Participants, coord.MeetParticipant{Seat: "x"}) },
			"a reason":         func(m *coord.Meet) { m.Participants[1].Reason += "<" },
			"a turn":           func(m *coord.Meet) { m.Participants[2].TurnID += "<" },
			"a session":        func(m *coord.Meet) { m.Participants[6].Session += "<" },
			"a run's session":  func(m *coord.Meet) { m.Participants[5].Run = "run-1" },
			"a node":           func(m *coord.Meet) { m.Participants[2].ClaimedBy.Node += "n" },
			"a waiting job":    func(m *coord.Meet) { m.Participants[4].Waiting.Job += "<" },
			"the caller":       func(m *coord.Meet) { m.Caller.Seat += "<" },
			"the closer":       func(m *coord.Meet) { m.ClosedBy += "<" },
			"the work":         func(m *coord.Meet) { m.Work.ID += "<" },
			"the post":         func(m *coord.Meet) { m.OutcomePosted.Kind += "<" },
			"the outcome":      func(m *coord.Meet) { m.Outcome.Seq++ },
			"whose outcome":    func(m *coord.Meet) { m.Outcome.By++ },
			"the summary":      func(m *coord.Meet) { m.Summary += "<" },
			"the item":         func(m *coord.Meet) { m.WorkItem = widestJSON(coord.MaxMeetWorkItemBytes + 6) },
			"the requester":    func(m *coord.Meet) { m.WorkingFor = widestJSON(coord.MaxMeetWorkingForBytes + 6) },
			"the conversation": func(m *coord.Meet) { m.Conversation += "<" },
			"its words unsent": func(m *coord.Meet) { m.Unsent = append(m.Unsent, m.Unsent[0]) },
			"a run": func(m *coord.Meet) {
				m.Participants[5].Run, m.Participants[5].Session = m.Participants[5].Session+"<", ""
			},
			"whom a word is for": func(m *coord.Meet) {
				m.Participants, m.Unsent = m.Participants[:coord.MaxMeetParticipants-1], m.Unsent[:1]
				m.Unsent[0].About = 0
			},
			"a word's reason":            func(m *coord.Meet) { m.Unsent[0].Reason += "<" },
			"its last message":           func(m *coord.Meet) { m.Seq++ },
			"a word's number":            func(m *coord.Meet) { m.Unsent[1].Seq++ },
			"the message it joined at":   func(m *coord.Meet) { m.Participants[0].Since++ },
			"the message it said last":   func(m *coord.Meet) { m.Participants[1].Spoke++ },
			"the message that asked it":  func(m *coord.Meet) { m.Participants[6].Asked++ },
			"the message it has unread":  func(m *coord.Meet) { m.Participants[7].Unread++ },
			"the message it was done at": func(m *coord.Meet) { m.Participants[3].Done++ },
			"a number below none":        func(m *coord.Meet) { m.Participants[7].Unread = -1 },
			"a person more":              func(m *coord.Meet) { m.People = append(m.People, m.People[0]) },
			"a person's name":            func(m *coord.Meet) { m.People[1].Name += "<" },
			"a person's kind":            func(m *coord.Meet) { m.People[2].Kind += "<" },
			"the message a person said":  func(m *coord.Meet) { m.People[3].Spoke++ },
			"the message asking one":     func(m *coord.Meet) { m.People[0].Asked++ },
			"how many people sent":       func(m *coord.Meet) { m.Steered++ },
		}
		for what, pass := range past {
			m := WidestMeet(uuid.New())
			pass(&m)
			_, err := h.f.CreateMeet(h.ctx, m)
			h.tooLarge("a meet past its bound on "+what, err)
			if _, found := h.meet(m.ID); found {
				h.t.Errorf("a meet past its bound on %s was created", what)
			}
			_, _, err = h.f.UpdateMeet(h.ctx, widest.ID, func(stored coord.Meet) (coord.Meet, error) {
				m.ID = stored.ID
				return m, nil
			})
			h.tooLarge("an update past its bound on "+what, err)
		}
		if got, _ := h.meet(widest.ID); got.Conversation != widest.Conversation ||
			len(got.Participants) != coord.MaxMeetParticipants {
			h.t.Error("a refused update changed the widest meet")
		}
	},
}}
