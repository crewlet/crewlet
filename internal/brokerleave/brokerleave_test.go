package brokerleave_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/brokerleave"
)

// fleet is the members a to e over one server, by name, each its own peer id.
type fleet struct {
	t       *testing.T
	url     string
	members map[string]*brokerleave.Member
	voters  []string
}

func newFleet(t *testing.T, voters string) *fleet {
	t.Helper()
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	return &fleet{t: t, url: ns.ClientURL(), members: map[string]*brokerleave.Member{}, voters: strings.Split(voters, "")}
}

func (f *fleet) joins(name string, own brokerleave.Own) *brokerleave.Member {
	f.t.Helper()
	conn, err := nats.Connect(f.url)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(conn.Close)
	m, err := brokerleave.Join(brokerleave.System{Conn: conn}, name, name, func() brokerleave.Own { return own })
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(m.Close)
	f.members[name] = m
	return m
}

// up has every voter named in broken join with a stopped list, and the others well.
func (f *fleet) up(broken string) *fleet {
	for _, name := range f.voters {
		own := brokerleave.Own{Voters: len(f.voters), List: brokerleave.ListLevel}
		if strings.Contains(broken, name) {
			own.List = brokerleave.ListStopped
		}
		f.joins(name, own)
	}
	return f
}

// need is what name needs: every other voter, and no stream.
func (f *fleet) need(name string, broken bool) brokerleave.Need {
	n := brokerleave.Need{Broken: broken, Voters: map[string]string{}}
	for _, v := range f.voters {
		if v != name {
			n.Voters[v] = v
		}
	}
	return n
}

func withStreams(need brokerleave.Need, streams ...brokerleave.Stream) brokerleave.Need {
	need.Streams = streams
	return need
}

func kept(t *testing.T, err error) *brokerleave.NotSpared {
	t.Helper()
	no, ok := errors.AsType[*brokerleave.NotSpared](err)
	if !ok {
		t.Fatalf("%v, want who keeps it", err)
	}
	return no
}

// OF TWO THAT ASK AT THE SAME TIME AND CAN'T BOTH GO, THE FIRST IN THE ORDER GOES, IN THIS VERY
// ROUND, and the other one is told by whom it is kept: a broken member before an ordered one
// whatever their ids, and the lower id of two that are ordered.
//
// Mutations: no asking again, so that both stay; the order by the id alone.
func TestTheFirstInTheOrderGoesAtOnce(t *testing.T) {
	for _, c := range []struct{ name, voters, broken, first, second string }{
		{"a broken one with the lower id", "abc", "a", "a", "b"},
		{"a broken one with the higher id", "abc", "b", "b", "a"},
		{"two ordered", "abc", "", "a", "b"},
		{"two ordered of four", "abcd", "", "a", "b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFleet(t, c.voters).up(c.broken)
			for range 20 {
				got := map[string]error{}
				leaves := map[string]*brokerleave.Leave{}
				var mu sync.Mutex
				var asks sync.WaitGroup
				for _, name := range []string{c.first, c.second} {
					asks.Go(func() {
						leave, err := f.members[name].Ask(t.Context(), f.need(name, strings.Contains(c.broken, name)))
						mu.Lock()
						defer mu.Unlock()
						got[name], leaves[name] = err, leave
					})
				}
				asks.Wait()
				// One that asked alone, before the other began, goes whatever its place; beside a broken one
				// it is kept by that one's list then.
				if got[c.first] != nil {
					if got[c.second] != nil {
						t.Fatalf("neither went: %v; %v", got[c.first], got[c.second])
					}
					if c.broken != "" {
						t.Fatalf("the ordered one went beside a broken one: %v", got[c.first])
					}
				} else if no := kept(t, got[c.second]); !slices.Equal(no.Leaving, []string{c.first}) &&
					(c.broken == "" || !slices.Equal(no.Stopped, []string{c.broken})) {

					t.Fatalf("the other is kept by %+v, want %s leaving", no, c.first)
				}
				for _, leave := range leaves {
					if leave != nil {
						leave.Back()
					}
				}
			}
		})
	}
}

// WHO KEEPS A MEMBER IS SAID BY NAME AND CAUSE: another one that goes, one that no longer writes
// its list, one that is silent, a fleet too small, and a stream whose other copies aren't enough.
//
// Mutation: take one whose streams are off for one that is about to go; or count a copy that couldn't be
// compared as whole, or as one that lacks messages.
func TestAMemberIsKeptByName(t *testing.T) {
	well := brokerleave.Own{Voters: 3, List: brokerleave.ListLevel}
	ask := func(t *testing.T, f *fleet, need brokerleave.Need) error {
		_, err := f.members["a"].Ask(t.Context(), need)
		return err
	}
	stream := func(copies int, whole ...string) []brokerleave.Stream {
		return []brokerleave.Stream{{Name: "MAIL", Copies: copies, Whole: whole}}
	}
	t.Run("nobody", func(t *testing.T) {
		f := newFleet(t, "abc").up("a")
		need := f.need("a", true)
		need.Streams = stream(3, "b", "c")
		if err := ask(t, f, need); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("one that leaves", func(t *testing.T) {
		f := newFleet(t, "abc").up("a")
		back := f.members["c"].Goes()
		if no := kept(t, ask(t, f, f.need("a", true))); !slices.Equal(no.Leaving, []string{"c"}) || !strings.Contains(no.Why(), `"c" is about to leave`) {
			t.Errorf("%+v: %s", no, no.Why())
		}
		// A MEMBER THAT STAYED AFTER ALL holds nobody up.
		back.Back()
		if err := ask(t, f, f.need("a", true)); err != nil {
			t.Error(err)
		}
	})
	// ONE THAT HAS STEPPED ASIDE says that it leaves for as long as it runs, hours maybe, and is told of by
	// what ends that. It has nothing left to take away, and keeps none that goes for its own start.
	t.Run("one that has stepped aside", func(t *testing.T) {
		f := newFleet(t, "abcde").up("a")
		f.members["c"].Close()
		f.joins("c", brokerleave.Own{List: brokerleave.ListOff}).Goes()
		f.members["e"].Close()
		need := f.need("a", true)
		if no := kept(t, ask(t, f, withStreams(need, brokerleave.Stream{Name: "MAIL", Copies: 5, Whole: []string{"b", "c", "d"}}))); len(no.Leaving) > 0 || !strings.Contains(no.Why(), `"c"'s broker has its streams switched off`) {
			t.Errorf("%+v: %s", no, no.Why())
		}
		need.Alone = true
		leave, err := f.members["a"].Ask(t.Context(), need)
		if err != nil {
			t.Fatalf("one that goes for its own start is kept: %v", err)
		}
		leave.Back()
		f.members["d"].Goes()
		if no := kept(t, ask(t, f, need)); !slices.Equal(no.Leaving, []string{"d"}) {
			t.Errorf("one that goes for its own start is kept by %+v, want the one that is about to go", no)
		}
	})
	// WHAT IS WRONG WITH EACH, since two lists that stopped leave the third member without a leader:
	// told alike, nobody could say which one is well.
	for list, says := range map[brokerleave.List]string{
		brokerleave.ListStopped: `"c"'s broker no longer writes the list of streams`,
		brokerleave.ListOff:     `"c"'s broker has its streams switched off`,
		brokerleave.ListBehind:  `"c"'s broker isn't level with the list of streams, or finds no leader for it`,
		"of another build":      `"c"'s broker isn't level with the list of streams, or finds no leader for it`,
	} {
		t.Run("one whose list is "+string(list), func(t *testing.T) {
			f := newFleet(t, "abc")
			f.joins("a", well)
			f.joins("b", well)
			f.joins("c", brokerleave.Own{Voters: 3, List: list})
			if no := kept(t, ask(t, f, f.need("a", true))); no.Why() != says {
				t.Errorf("%+v: %s, want %s", no, no.Why(), says)
			}
		})
	}
	t.Run("one that says nothing", func(t *testing.T) {
		f := newFleet(t, "abc")
		f.joins("a", well)
		f.joins("b", well)
		if no := kept(t, ask(t, f, f.need("a", true))); !slices.Equal(no.Silent, []string{"c"}) || !strings.Contains(no.Why(), `"c"'s broker gave no answer`) {
			t.Errorf("%+v: %s", no, no.Why())
		}
	})
	t.Run("one of five that says nothing keeps nobody", func(t *testing.T) {
		f := newFleet(t, "abcde")
		for _, name := range []string{"a", "b", "c", "d"} {
			f.joins(name, brokerleave.Own{Voters: 5, List: brokerleave.ListLevel})
		}
		if err := ask(t, f, f.need("a", true)); err != nil {
			t.Error(err)
		}
	})
	t.Run("a voter that only the others know of", func(t *testing.T) {
		f := newFleet(t, "abc")
		f.joins("a", well)
		f.joins("b", brokerleave.Own{Voters: 5, List: brokerleave.ListLevel})
		f.joins("c", well)
		if no := kept(t, ask(t, f, f.need("a", true))); no.Voters != 5 || no.Staying != 2 {
			t.Errorf("%+v, want 2 of 5 staying", no)
		}
	})
	t.Run("two members", func(t *testing.T) {
		f := newFleet(t, "ab").up("a")
		if no := kept(t, ask(t, f, f.need("a", true))); !strings.Contains(no.Why(), "2 members, too few") {
			t.Errorf("%+v: %s", no, no.Why())
		}
	})
	// A COPY THAT COULDN'T BE COMPARED is no whole one, and is said to be that: not to lack messages.
	untold := func(copies int, whole, uncompared string) []brokerleave.Stream {
		return []brokerleave.Stream{{Name: "MAIL", Copies: copies, Whole: strings.Split(whole, ""), Uncompared: strings.Split(uncompared, "")}}
	}
	const uncompared, short = "too few copies of 1 stream are known to be whole, since they couldn't be compared", "1 stream would have too few whole copies left"
	for name, c := range map[string]struct {
		voters  string
		streams []brokerleave.Stream
		stopped []string
		says    string
	}{
		"one of two copies beside it can't be compared": {voters: "abc", streams: untold(3, "b", "c"), says: uncompared},
		"neither can": {voters: "abc", streams: untold(3, "", "bc"), says: uncompared},
		"one can't, and is no longer written either":     {voters: "abc", streams: untold(3, "b", "c"), stopped: []string{"MAIL"}, says: short},
		"one of four can't, and the others are whole":    {voters: "abcde", streams: untold(5, "bde", "c")},
		"one of four can't, and another lacks something": {voters: "abcde", streams: untold(5, "be", "c"), says: uncompared},
		"one of four can't, and too many lack something": {voters: "abcde", streams: untold(5, "b", "c"), says: short},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, c.voters)
			for _, name := range f.voters {
				own := brokerleave.Own{Voters: len(f.voters), List: brokerleave.ListLevel}
				if name == "c" {
					own.Stopped = c.stopped
				}
				f.joins(name, own)
			}
			need := f.need("a", true)
			need.Streams = c.streams
			err := ask(t, f, need)
			if c.says == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			if no := kept(t, err); no.Why() != c.says {
				t.Errorf("%+v: %s, want %s", no, no.Why(), c.says)
			}
		})
	}
	for name, c := range map[string]struct {
		streams []brokerleave.Stream
		stopped []string
	}{
		"a stream's only copy":             {streams: stream(1)},
		"a stream of two copies":           {streams: stream(2, "b")},
		"a copy that lacks something":      {streams: stream(3, "b")},
		"a copy that is no longer written": {streams: stream(3, "b", "c"), stopped: []string{"MAIL"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, "abc")
			f.joins("a", well)
			f.joins("b", well)
			f.joins("c", brokerleave.Own{Voters: 3, List: brokerleave.ListLevel, Stopped: c.stopped})
			need := f.need("a", true)
			need.Streams = c.streams
			if no := kept(t, ask(t, f, need)); !slices.Equal(no.Streams, []string{"MAIL"}) || !strings.Contains(no.Why(), "1 stream would have too few") {
				t.Errorf("%+v: %s", no, no.Why())
			}
		})
	}
}

// WHAT KEEPS A MEMBER IS NEWS BY ITS KIND, not by whom or how many it names, which change from one
// asking to the next.
//
// Mutation: the names in it.
func TestTheKindOfAReasonNamesNobody(t *testing.T) {
	one := brokerleave.NotSpared{Silent: []string{"b"}, Streams: []string{"S"}}
	same := brokerleave.NotSpared{Silent: []string{"c", "d"}, Streams: []string{"S", "T"}}
	other := brokerleave.NotSpared{Stopped: []string{"b"}, Streams: []string{"S"}}
	if one.Kind() != same.Kind() || one.Kind() == other.Kind() {
		t.Errorf("kinds %q, %q and %q, want the first two alike and the third another", one.Kind(), same.Kind(), other.Kind())
	}
	short, untold := brokerleave.NotSpared{Streams: []string{"S"}}, brokerleave.NotSpared{Uncompared: []string{"S"}}
	if short.Kind() == untold.Kind() || untold.Kind() == "" {
		t.Errorf("a stream whose copies lack messages is of the kind %q, and one whose copies couldn't be compared of %q, want two", short.Kind(), untold.Kind())
	}
}

// AN ASKING THAT ENDS LEAVES NOTHING BEHIND: whether the others kept the member or its caller gave
// up, the next one that asks finds it here.
func TestAnAskingEndsWithItsCaller(t *testing.T) {
	f := newFleet(t, "abc")
	own := brokerleave.Own{Voters: 3, List: brokerleave.ListLevel}
	f.joins("a", own)
	f.joins("b", own)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.members["b"].Ask(ctx, f.need("b", false)); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v, want the caller's own end", err)
	}
	kept(t, func() error { _, err := f.members["b"].Ask(t.Context(), f.need("b", false)); return err }())
	f.joins("c", own)
	if _, err := f.members["a"].Ask(t.Context(), f.need("a", true)); err != nil {
		t.Errorf("a is kept by one that no longer asks: %v", err)
	}
}

// question is what a member asks, read as one of another build would.
type question struct {
	Peer string `json:"peer"`
}

// AN ANSWER TO AN ASKING THAT HAS ENDED COUNTS FOR NOTHING IN THE NEXT ONE: it can be older than the
// asking of the member that gave it.
//
// Mutation: one inbox for every asking of a member.
func TestALateAnswerCountsForNothing(t *testing.T) {
	f := newFleet(t, "abc")
	f.joins("a", brokerleave.Own{Voters: 3, List: brokerleave.ListLevel})
	f.joins("b", brokerleave.Own{Voters: 3, List: brokerleave.ListLevel})
	conn, err := nats.Connect(f.url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	asked := make(chan *nats.Msg, 16)
	if _, err = conn.ChanSubscribe("crewlet.broker.standing", asked); err != nil {
		t.Fatal(err)
	}
	if err = conn.Flush(); err != nil {
		t.Fatal(err)
	}
	kept(t, func() error { _, err := f.members["a"].Ask(t.Context(), f.need("a", false)); return err }())
	first := <-asked
	again := make(chan error, 1)
	go func() { _, err := f.members["a"].Ask(t.Context(), f.need("a", false)); again <- err }()
	<-asked // The second asking has begun, and listens.
	if err = first.Respond([]byte(`{"peer":"c","name":"c","state":"here","voters":3,"level":true}`)); err != nil {
		t.Fatal(err)
	}
	if no := kept(t, <-again); !slices.Equal(no.Silent, []string{"c"}) {
		t.Errorf("%+v, want c silent", no)
	}
}

// WHOEVER HAS A MEMBER'S QUESTION IS TOLD THAT IT ASKS: it says so before the question goes out.
//
// Mutation: the state set after the question.
func TestAMemberSaysThatItAsksBeforeItDoes(t *testing.T) {
	f := newFleet(t, "ab")
	f.joins("a", brokerleave.Own{Voters: 2, List: brokerleave.ListLevel})
	conn, err := nats.Connect(f.url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	stands := make(chan string, 1)
	if _, err = conn.Subscribe("crewlet.broker.standing", func(m *nats.Msg) {
		var q question
		if json.Unmarshal(m.Data, &q) != nil || q.Peer != "a" {
			return
		}
		if answer, err := conn.Request("crewlet.broker.standing", []byte(`{"peer":"b"}`), 5*time.Second); err != nil {
			stands <- err.Error()
		} else {
			stands <- string(answer.Data)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err = conn.Flush(); err != nil {
		t.Fatal(err)
	}
	kept(t, func() error { _, err := f.members["a"].Ask(t.Context(), f.need("a", false)); return err }())
	if said := <-stands; !strings.Contains(said, `"state":"asking"`) {
		t.Errorf("a said %s", said)
	}
}

// A LEAVE IS NO ANSWER TO ANOTHER QUESTION: a member that leaves already is kept by whatever keeps any other,
// on whichever terms it was let go, as is one that asks again after it stayed. That leave stands, and the
// question that came to nothing leaves nothing behind once it is taken back.
//
// Mutations: a member that leaves already is let go unasked; a question that came to nothing ends the leave.
func TestALeaveIsNoAnswerToAnotherQuestion(t *testing.T) {
	asks := func(t *testing.T, f *fleet, need brokerleave.Need) *brokerleave.Leave {
		t.Helper()
		leave, err := f.members["a"].Ask(t.Context(), need)
		if err != nil {
			t.Fatalf("the first question: %v", err)
		}
		return leave
	}
	// two is a stream that the engine doesn't ask about: nobody could take it over whoever goes.
	two := brokerleave.Stream{Name: "TWO", Copies: 2, Whole: []string{"b"}}
	for name, tc := range map[string]struct {
		broken string
		first  func(*testing.T, *fleet) *brokerleave.Leave
		need   func(*fleet) brokerleave.Need
		by     brokerleave.NotSpared
		back   bool // whether that leave was taken back before the second question
	}{
		"told to go in any case": {"ab", func(_ *testing.T, f *fleet) *brokerleave.Leave { return f.members["a"].Goes() },
			func(f *fleet) brokerleave.Need { return f.need("a", true) }, brokerleave.NotSpared{Stopped: []string{"b"}}, false},
		"let go for its own start": {"ab", func(t *testing.T, f *fleet) *brokerleave.Leave {
			alone := f.need("a", true)
			alone.Alone = true
			return asks(t, f, alone)
		}, func(f *fleet) brokerleave.Need { return f.need("a", true) }, brokerleave.NotSpared{Stopped: []string{"b"}}, false},
		"let go with a stream left out": {"a", func(t *testing.T, f *fleet) *brokerleave.Leave { return asks(t, f, f.need("a", true)) },
			func(f *fleet) brokerleave.Need { return withStreams(f.need("a", true), two) }, brokerleave.NotSpared{Streams: []string{"TWO"}}, false},
		"let go, and another goes since it stayed": {"a", func(t *testing.T, f *fleet) *brokerleave.Leave {
			first := asks(t, f, f.need("a", true))
			first.Back()
			f.members["b"].Goes()
			return first
		}, func(f *fleet) brokerleave.Need { return f.need("a", true) }, brokerleave.NotSpared{Leaving: []string{"b"}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFleet(t, "abc").up(tc.broken)
			first := tc.first(t, f)
			_, err := f.members["a"].Ask(t.Context(), tc.need(f))
			no := kept(t, err)
			if !slices.Equal(no.Stopped, tc.by.Stopped) || !slices.Equal(no.Streams, tc.by.Streams) || !slices.Equal(no.Leaving, tc.by.Leaving) {
				t.Errorf("kept by %+v, want %+v", no, tc.by)
			}
			leaves := func() bool { // as the next one that asks hears it
				_, err := f.members["c"].Ask(t.Context(), withStreams(f.need("c", false), brokerleave.Stream{Name: "S", Copies: 9}))
				return slices.Contains(kept(t, err).Leaving, "a")
			}
			if got := leaves(); got != !tc.back {
				t.Errorf("after the question that came to nothing, a leaves: %v, want %v", got, !tc.back)
			}
			first.Back()
			if leaves() {
				t.Error("the next one hears that a leaves, though it stays")
			}
		})
	}
}

// A MEMBER LEAVES FOR AS LONG AS ANYBODY HAS IT LEAVE: its own stopped list and an order for its
// node can both, and neither a leave taken back nor an asking that comes to nothing ends the other's.
//
// Mutations: a leave taken back that ends every other; an asking's end that ends a leave.
func TestAMemberLeavesForAsLongAsAnybodyHasItLeave(t *testing.T) {
	leaves := func(t *testing.T, f *fleet, want bool) {
		t.Helper()
		back, err := f.members["b"].Ask(t.Context(), f.need("b", false))
		if err == nil {
			back.Back()
		}
		if got := err != nil; got != want {
			t.Errorf("the next one is kept: %v (%v), want %v", got, err, want)
		}
	}
	t.Run("two leaves", func(t *testing.T) {
		f := newFleet(t, "abc").up("")
		ordered := f.members["a"].Goes()
		broken, err := f.members["a"].Ask(t.Context(), f.need("a", true))
		if err != nil {
			t.Fatal(err)
		}
		ordered.Back()
		ordered.Back()
		leaves(t, f, true)
		broken.Back()
		leaves(t, f, false)
	})
	t.Run("the other way round", func(t *testing.T) {
		f := newFleet(t, "abc").up("")
		broken, err := f.members["a"].Ask(t.Context(), f.need("a", true))
		if err != nil {
			t.Fatal(err)
		}
		ordered, err := f.members["a"].Ask(t.Context(), f.need("a", true))
		if err != nil {
			t.Fatalf("its node asks as its broker leaves, and is told otherwise: %v", err)
		}
		ordered.Back()
		leaves(t, f, true)
		broken.Back()
		leaves(t, f, false)
	})
	t.Run("told to go while it asks", func(t *testing.T) {
		f := newFleet(t, "abc").up("")
		conn, err := nats.Connect(f.url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		asks := make(chan struct{}, 1)
		if _, err = conn.Subscribe("crewlet.broker.standing", func(*nats.Msg) {
			select {
			case asks <- struct{}{}:
			default:
			}
		}); err == nil {
			err = conn.Flush()
		}
		if err != nil {
			t.Fatal(err)
		}
		// One of its voters is nobody, so the asking stands until its caller ends it.
		need := f.need("a", true)
		need.Voters["d"], need.Voters["e"] = "d", "e"
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ended := make(chan error, 1)
		go func() { _, err := f.members["a"].Ask(ctx, need); ended <- err }()
		<-asks
		told := f.members["a"].Goes()
		cancel()
		if err := <-ended; err == nil {
			t.Fatal("two of four others let a member go")
		}
		leaves(t, f, true)
		told.Back()
		leaves(t, f, false)
	})
}
