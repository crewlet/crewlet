package jsapi_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsapi/jsapitest"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// fakeAPI is a broker with no JetStream at all, where the case itself answers
// one API subject: every page a listing asks for, when, and whether at all.
// A real leader cannot be made to answer one page late and the next on time,
// to cut a page of three, or to name a consumer missing, and those are the
// answers the listings are written against.
type fakeAPI struct {
	js jetstream.JetStream

	mu sync.Mutex
	// asked is every request the fake was sent, in order.
	asked []json.RawMessage
}

// fakeBroker starts the broker and has answer reply to every request on
// subject — on a goroutine of each request's own, so a slow answer holds no
// other — with the reply it returns, or with nothing where it returns nil.
func fakeBroker(t *testing.T, subject string, answer func(n int, req []byte) any) *fakeAPI {
	t.Helper()
	srv, err := server.NewServer(&server.Options{
		ServerName: "jsapi-listing-test", DontListen: true, NoLog: true, NoSigs: true,
	})
	if err != nil {
		t.Fatalf("configure the broker: %v", err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(30 * time.Second) {
		srv.Shutdown()
		t.Fatal("the broker did not become ready")
	}
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	connect := func() *nats.Conn {
		nc, err := nats.Connect("", nats.InProcessServer(srv))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(nc.Close)
		return nc
	}
	js, err := jsapi.Account().Client(connect())
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeAPI{js: js}
	var answering sync.WaitGroup
	t.Cleanup(answering.Wait)
	responder := connect()
	if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
		f.mu.Lock()
		f.asked = append(f.asked, slices.Clone(msg.Data))
		n := len(f.asked)
		f.mu.Unlock()
		answering.Go(func() {
			reply := answer(n, msg.Data)
			if reply == nil {
				return
			}
			data, err := json.Marshal(reply)
			if err != nil {
				t.Errorf("encode the fake's answer: %v", err)
				return
			}
			_ = msg.Respond(data)
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
	return f
}

// offsets is the page each request the fake was sent asked for.
func (f *fakeAPI) offsets(t *testing.T) []int {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]int, len(f.asked))
	for i, req := range f.asked {
		var paged server.ApiPagedRequest
		if err := json.Unmarshal(req, &paged); err != nil {
			t.Fatalf("decode request %d: %v", i, err)
		}
		out[i] = paged.Offset
	}
	return out
}

// offsetOf is the page req asks for.
func offsetOf(req []byte) int {
	var paged server.ApiPagedRequest
	_ = json.Unmarshal(req, &paged)
	return paged.Offset
}

// subjectsPage is the leader's answer to a subject listing of list from
// offset, size subjects a page.
func subjectsPage(list []string, offset, size int) server.JSApiStreamInfoResponse {
	page := map[string]uint64{}
	for _, subject := range list[min(offset, len(list)):min(offset+size, len(list))] {
		page[subject] = 1
	}
	return server.JSApiStreamInfoResponse{
		ApiResponse: server.ApiResponse{Type: server.JSApiStreamInfoResponseType},
		ApiPaged:    server.ApiPaged{Total: len(list), Offset: offset, Limit: size},
		StreamInfo: &server.StreamInfo{
			Config:  server.StreamConfig{Name: "LOG", Storage: server.FileStorage},
			State:   server.StreamState{Subjects: page},
			Cluster: &server.ClusterInfo{Leader: "leader"},
		},
	}
}

// listSubjects lists every subject of LOG under log.> through f, a page at a
// time, and answers them in the order visited.
func listSubjects(ctx context.Context, t *testing.T, f *fakeAPI) ([]string, error) {
	t.Helper()
	leader, err := jsapi.NewLeader(f.js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	return listWith(ctx, leader)
}

// listWith lists every subject of LOG under log.> through leader.
func listWith(ctx context.Context, leader *jsapi.Leader) ([]string, error) {
	var got []string
	err := leader.Subjects(ctx, "log.>", func(page map[string]uint64) error {
		for subject := range page {
			got = append(got, subject)
		}
		return nil
	})
	slices.Sort(got)
	return got, err
}

// A PAGE A MEMBER DROPS IS ASKED AGAIN, AND ONLY THAT PAGE.
//
// Only a stream's leader answers its subject listing, a page at a time, and a
// member that still believes in a leader its group has just lost drops a page
// without a word. The listing was asked whole as one read: a dropped page —
// or merely a slow one, every page of a large listing being a sort of every
// subject the stream holds — started it again from its first page, every
// earlier request still running on the leader. Asked a page at a time, a
// dropped page costs that page.
func TestASubjectListingAsksAgainOnlyThePageNobodyAnswered(t *testing.T) {
	t.Parallel()
	list := []string{"log.a", "log.b", "log.c", "log.d", "log.e", "log.f", "log.g"}
	subject := fmt.Sprintf(server.JSApiStreamInfoT, "LOG")
	var dropped sync.Once
	f := fakeBroker(t, subject, func(_ int, req []byte) any {
		offset := offsetOf(req)
		answer := true
		if offset > 0 {
			dropped.Do(func() { answer = false })
		}
		if !answer {
			return nil
		}
		return subjectsPage(list, offset, 3)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*(jsprovision.ReadTerm+jsprovision.ReAsk))
	defer cancel()
	got, err := listSubjects(ctx, t, f)
	if err != nil {
		t.Fatalf("a listing whose second page was dropped once failed: %v", err)
	}
	if !slices.Equal(got, list) {
		t.Errorf("listed %v, want %v", got, list)
	}
	if offsets, want := f.offsets(t), []int{0, 2, 2, 4}; !slices.Equal(offsets, want) {
		t.Errorf("the listing asked pages from %v, want %v: the dropped page asked "+
			"again, and no page before it", offsets, want)
	}
}

// A PAGE IS GIVEN WHAT THE PAGE BEFORE IT TOOK.
//
// The leader sorts every subject under the filter to cut each page, so each
// page of a listing costs what the whole set does: a page that takes longer
// than the read term was presumed lost and asked again while the leader was
// still sorting for it, and the same work was asked of it twice. A reader's
// first page ever cannot know, and is asked again at the term; every page
// after it — the next listing's first included — is the same work, so it is
// given the read term beside what the one before took.
func TestALaterPageIsGivenWhatThePageBeforeItTook(t *testing.T) {
	t.Parallel()
	list := []string{"log.a", "log.b", "log.c", "log.d"}
	const slow = 2*jsprovision.ReadTerm + jsprovision.ReadTerm/2 // past a term and a re-ask
	subject := fmt.Sprintf(server.JSApiStreamInfoT, "LOG")
	f := fakeBroker(t, subject, func(_ int, req []byte) any {
		time.Sleep(slow)
		return subjectsPage(list, offsetOf(req), 3)
	})
	leader, err := jsapi.NewLeader(f.js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	for listing := range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), 4*slow)
		got, err := listWith(ctx, leader)
		cancel()
		if err != nil {
			t.Fatalf("slow listing %d failed: %v", listing, err)
		}
		if !slices.Equal(got, list) {
			t.Errorf("listing %d listed %v, want %v", listing, got, list)
		}
	}
	firsts, later := 0, 0
	for _, offset := range f.offsets(t) {
		if offset == 0 {
			firsts++
		} else {
			later++
		}
	}
	// The first listing's first page asked twice — a term and a re-ask
	// before its answer — and every other page once.
	if firsts != 3 || later != 2 {
		t.Errorf("first pages were asked %d times and second pages %d, want 3 and 2: "+
			"every page but the reader's first is the same work as the one before, "+
			"which took %v, and was asked again before that", firsts, later, slow)
	}
}

// A PAGE NOBODY ANSWERED STILL SAYS HOW LONG A PAGE TAKES — and a page that
// is answered says it again.
//
// An unanswered page teaches too: kept as at least as long as it was asked
// for, the next listing's first page is given that beside the read term and
// asked once, not three times. An answered page sets the figure back to what it
// took. The client's default here is 3.9 seconds, so a page at the read term
// alone is asked at none and two seconds, twice, inside it.
//
// EACH LISTING NOBODY ANSWERS RUNS IN A SYNCTEST BUBBLE, so timers fire at
// exactly their instants; its requests are counted behind a fence
// ([jsapitest.Held.Fence]). The listing the leader answers runs outside.
func TestASubjectPageNobodyAnsweredTeachesTheNextListingItsTerm(t *testing.T) {
	t.Parallel()
	const bound = 3900 * time.Millisecond
	srv, js := leaderServerFor(t, jetstream.WithDefaultTimeout(bound))
	leader, err := jsapi.NewLeader(js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	// list lists LOG's subjects for a caller that set no deadline, as the
	// object collector's sweep is.
	list := func(ctx context.Context) error {
		return leader.Subjects(ctx, "log.>", func(map[string]uint64) error { return nil })
	}
	// silent lists in a bubble, where held answers nothing, and is how many
	// requests the listing put to held.
	silent := func(listing string, held *jsapitest.Held) int {
		t.Helper()
		synctest.Test(t, func(t *testing.T) {
			if err := list(t.Context()); !jsprovision.Unanswered(t.Context(), err) {
				t.Fatalf("%s, which nobody answered, ended with %v rather than as silence", listing, err)
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		asked, err := held.Fence(ctx, js.Conn())
		if err != nil {
			t.Fatal(err)
		}
		return asked
	}

	held := jsapitest.Hold(t, srv, jsapitest.StreamInfo("LOG"))
	if n := silent("the first listing", held); n != 2 {
		t.Fatalf("the first listing's page was asked %d times inside its client's %v, want 2: "+
			"at none and two seconds, the read term alone", n, bound)
	}
	if n := silent("the second listing", held); n != 1 {
		t.Errorf("the second listing's page was asked %d times inside its client's %v, want 1: "+
			"the page before it went unanswered for that whole bound, so it is given that "+
			"beside the read term", n, bound)
	}

	held.Release()
	if err := list(t.Context()); err != nil {
		t.Fatalf("a listing the leader answers: %v", err)
	}
	again := jsapitest.Hold(t, srv, jsapitest.StreamInfo("LOG"))
	if n := silent("the listing after an answered one", again); n != 2 {
		t.Errorf("after a page the leader answered at once, the next listing's page was asked "+
			"%d times inside its client's %v, want 2: an answered page sets the term back to "+
			"what it took", n, bound)
	}
}

// A READER GIVEN A BOUND ASKS A PAGE FOR THAT LONG, THREE TIMES AT MOST, never
// for less than its client's own bound nor past the lookup ceiling: a page that
// takes ten seconds to sort, asked a second at a time, had the leader sort it
// five times at once. What it learns stays its own. In a bubble, as above.
//
// Mutation: start its first page at the read term, or keep the client's bound.
func TestAReaderGivenABoundAsksAPageForThatLong(t *testing.T) {
	t.Parallel()
	const own = 5 * time.Second
	for _, c := range []struct {
		name          string
		within, lasts time.Duration
		asks          int
	}{
		{"longer_than_the_clients", 15 * time.Second, 15 * time.Second, 3},
		{"shorter_than_the_clients", time.Second, own, 2},
		{"past_the_lookup_ceiling", time.Hour, jsprovision.LookupBudget, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			srv, js := leaderServerFor(t, jetstream.WithDefaultTimeout(own))
			leader, err := jsapi.NewLeader(js, "LOG")
			if err != nil {
				t.Fatal(err)
			}
			held := jsapitest.Hold(t, srv, jsapitest.StreamInfo("LOG"))
			asks := func(l *jsapi.Leader, lasts time.Duration) int {
				t.Helper()
				synctest.Test(t, func(t *testing.T) {
					began := time.Now()
					_, _, err := l.SubjectCount(t.Context(), "log.>")
					if !jsprovision.Unanswered(t.Context(), err) {
						t.Fatalf("a count nobody answered ended %v rather than as silence", err)
					}
					if took := time.Since(began); took != lasts {
						t.Errorf("a count nobody answered ended after %v, want %v", took, lasts)
					}
				})
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				n, err := held.Fence(ctx, js.Conn())
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n := asks(leader.Within(c.within), c.lasts); n != c.asks {
				t.Errorf("a count given %v was asked %d times, want %d", c.within, n, c.asks)
			}
			if n := asks(leader, own); n != 3 {
				t.Errorf("the reader it was made from then asked %d times inside %v, want 3: "+
					"at none, two and four seconds", n, own)
			}
		})
	}
}

// A PAGE ANSWERED AFTER A DROPPED REQUEST TOOK WHAT ITS OWN REQUEST TOOK.
//
// The term a reader gives its next page is what the page before it took, and
// that is the round trip of the request the leader answered: a page whose
// first request a member dropped across an election, and whose second was
// answered at once, is a page the leader answers at once. Timed from the
// first request, it read as two seconds and more, and the page after it — a
// page asked of a leader that answers in milliseconds — was not asked again
// for three.
func TestAPageAnsweredAfterADroppedRequestTookWhatItsOwnRequestTook(t *testing.T) {
	t.Parallel()
	list := []string{"log.a", "log.b", "log.c", "log.d"}
	subject := fmt.Sprintf(server.JSApiStreamInfoT, "LOG")
	f := fakeBroker(t, subject, func(n int, req []byte) any {
		switch n {
		case 1:
			// The first page's first request, dropped across an election.
			return nil
		case 3:
			// The second page's first request, dropped as well: asked
			// again a term and a re-ask later if the term is the read
			// term's, as the first page's answer says it should be.
			return nil
		}
		return subjectsPage(list, offsetOf(req), 3)
	})
	leader, err := jsapi.NewLeader(f.js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	// Room for two dropped requests, each a term and a re-ask, and the
	// answers — and not for a second page held back for a term of three
	// seconds.
	ctx, cancel := context.WithTimeout(t.Context(), 2*(jsprovision.ReadTerm+jsprovision.ReAsk)+
		jsprovision.ReadTerm/2)
	defer cancel()
	got, err := listWith(ctx, leader)
	if err != nil {
		t.Fatalf("a listing whose pages each lost their first request: %v", err)
	}
	if !slices.Equal(got, list) {
		t.Errorf("listed %v, want %v", got, list)
	}
}

// AN INFO ANSWERED WITHOUT A LEADER IS ASKED AGAIN, never taken and never the
// read's end.
//
// A stream's info is the leader's except while its group has none, when every
// member answers from its own copy — one that had not applied the last writes
// names less than the quorum holds. The group elects in a moment as a server leaves
// or comes back, so a read that ended on that answer failed for want of one more
// request. A listing asks again for that page alone.
//
// Mutation: read the info once the asking is over ([jsapi.Leader]'s answerTo), and
// every case ends on its first answer; take what names no leader, and each answers a
// member's copy.
func TestAnInfoAnsweredWithoutALeaderIsAskedAgain(t *testing.T) {
	t.Parallel()
	list := []string{"log.a", "log.b", "log.c", "log.d", "log.e", "log.f", "log.g"}
	listed := func(ctx context.Context, l *jsapi.Leader) (any, error) {
		got, err := listWith(ctx, l)
		return got, err
	}
	for name, c := range map[string]struct {
		// alone is which request a member answers without a leader, and asked
		// how many the read makes.
		alone, asked int
		read         func(context.Context, *jsapi.Leader) (any, error)
		want         any
	}{
		"a listing's first page":  {alone: 1, asked: 4, read: listed, want: list},
		"a listing's second page": {alone: 2, asked: 4, read: listed, want: list},
		"a listing's last sequence": {alone: 1, asked: 4, read: func(ctx context.Context, l *jsapi.Leader) (any, error) {
			return l.SubjectsSince(ctx, "log.>", func(map[string]uint64) error { return nil })
		}, want: uint64(9)},
		"a count": {alone: 1, asked: 2, read: func(ctx context.Context, l *jsapi.Leader) (any, error) {
			held, _, err := l.SubjectCount(ctx, "log.>")
			return held, err
		}, want: len(list)},
		"who leads": {alone: 1, asked: 2, read: func(ctx context.Context, l *jsapi.Leader) (any, error) {
			leader, _, err := l.Leading(ctx)
			return leader, err
		}, want: "leader"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := fakeBroker(t, jsapitest.StreamInfo("OBJ"), func(n int, req []byte) any {
				page := subjectsPage(list, offsetOf(req), 3)
				page.State.LastSeq = 9
				if n == c.alone {
					page = subjectsPage(list[:1], offsetOf(req), 3)
					page.State.LastSeq, page.Cluster.Leader = 1, ""
				}
				return page
			})
			got, err := c.read(t.Context(), mustLeader(t, f.js))
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Errorf("a read that met an election = %v, %v; want %v", got, err, c.want)
			}
			if asked := len(f.offsets(t)); asked != c.asked {
				t.Errorf("it asked %d times, want %d: one more than it has pages", asked, c.asked)
			}
		})
	}
	if refused := jsapi.ClientError(server.NewJSClusterNotAvailError()); errors.Is(refused, jsapi.ErrLeaderless) {
		t.Errorf("a member's refusal (%v) reads as an answer from its own copy", refused)
	}
}

// A SUBJECT LISTING'S LAST SEQUENCE IS THE ONE ITS FIRST PAGE STATED.
//
// A reader compares two listings' last sequences to learn whether anything
// was stored between them — the dead letters' alarm lists again only when it
// moved — and a message stored while a listing ran can be counted on a later
// page. So the listing answers the earliest sequence it read, its first
// page's: a message stored after that page moves the next listing's, however
// the pages fell. A listing of nothing still answers the sequence.
//
// Mutation: answer a later page's sequence, and the three pages read 9 where
// the first said 7.
func TestASubjectListingAnswersItsFirstPagesLastSequence(t *testing.T) {
	t.Parallel()
	list := []string{"log.a", "log.b", "log.c", "log.d", "log.e", "log.f", "log.g"}
	subject := fmt.Sprintf(server.JSApiStreamInfoT, "LOG")
	f := fakeBroker(t, subject, func(n int, req []byte) any {
		page := subjectsPage(list, offsetOf(req), 3)
		// A MESSAGE STORED BEFORE EACH LATER PAGE: the first states 7,
		// the second 8, the third 9.
		page.State.LastSeq = uint64(6 + n)
		return page
	})
	leader, err := jsapi.NewLeader(f.js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	last, err := leader.SubjectsSince(t.Context(), "log.>", func(page map[string]uint64) error {
		for subject := range page {
			got = append(got, subject)
		}
		return nil
	})
	slices.Sort(got)
	if err != nil || !slices.Equal(got, list) {
		t.Fatalf("listed %v (%v), want %v", got, err, list)
	}
	if offsets := f.offsets(t); len(offsets) != 3 {
		t.Fatalf("the listing asked %d pages, want three for the case to read one sequence "+
			"per page", len(offsets))
	}
	if last != 7 {
		t.Errorf("the listing answered the last sequence %d, want 7, the first page's", last)
	}

	none := fakeBroker(t, subject, func(int, []byte) any {
		page := subjectsPage(nil, 0, 3)
		page.State.LastSeq = 42
		return page
	})
	if leader, err = jsapi.NewLeader(none.js, "LOG"); err != nil {
		t.Fatal(err)
	}
	visited := false
	last, err = leader.SubjectsSince(t.Context(), "log.>", func(map[string]uint64) error {
		visited = true
		return nil
	})
	if err != nil || visited || last != 42 {
		t.Errorf("a listing of nothing answered %d (%v, visited %v), want 42 and nothing visited",
			last, err, visited)
	}
}

// A SUBJECT COUNT IS ONE PAGE, whatever the subjects, with the sequence that
// page states: a listing of a million objects takes one, where the names are
// ten pages and as many sorts of them all.
//
// Mutation: ask the page at the listing's start, and the leader sends the names
// too.
func TestASubjectCountIsOnePagePastTheNames(t *testing.T) {
	t.Parallel()
	list := []string{"log.a", "log.b", "log.c", "log.d", "log.e", "log.f", "log.g"}
	subject := fmt.Sprintf(server.JSApiStreamInfoT, "LOG")
	f := fakeBroker(t, subject, func(_ int, req []byte) any {
		page := subjectsPage(list, offsetOf(req), 3)
		page.State.LastSeq = 9
		return page
	})
	leader, err := jsapi.NewLeader(f.js, "LOG")
	if err != nil {
		t.Fatal(err)
	}
	held, last, err := leader.SubjectCount(t.Context(), "log.>")
	if err != nil || held != len(list) || last != 9 {
		t.Fatalf("counted %d through %d (%v), want %d through 9", held, last, err, len(list))
	}
	if offsets := f.offsets(t); len(offsets) != 1 || offsets[0] < len(list) {
		t.Errorf("the count asked the pages at %v, want one past the last name", offsets)
	}
}

// NAMES ARE ASKED A PAGE AT A TIME, the streams' and a stream's consumers' alike, a
// dropped page asked again (only the metadata leader answers them), and every one there
// throughout is named once.
//
// Mutation: page on by what a page held, and the two that move back are stepped over.
func TestNamesAreAskedAPageAtATime(t *testing.T) {
	t.Parallel()
	for listing, tc := range map[string]struct {
		subject string
		answer  func(paged server.ApiPaged, names []string) any
		list    func(*jsapi.Meta, context.Context, func(string) error) error
	}{
		"the streams": {server.JSApiStreams, func(paged server.ApiPaged, names []string) any {
			return server.JSApiStreamNamesResponse{ApiPaged: paged, Streams: names,
				ApiResponse: server.ApiResponse{Type: server.JSApiStreamNamesResponseType}}
		}, (*jsapi.Meta).StreamNames},
		"a stream's consumers": {jsapitest.ConsumerNames("S"), func(paged server.ApiPaged, names []string) any {
			return server.JSApiConsumerNamesResponse{ApiPaged: paged, Consumers: names,
				ApiResponse: server.ApiResponse{Type: server.JSApiConsumerNamesResponseType}}
		}, func(m *jsapi.Meta, ctx context.Context, visit func(string) error) error {
			return m.ConsumerNames(ctx, "S", visit)
		}},
	} {
		t.Run(listing, func(t *testing.T) {
			t.Parallel()
			askedAPageAtATime(t, tc.subject, tc.answer, tc.list)
		})
	}
}

// askedAPageAtATime is one listing of [TestNamesAreAskedAPageAtATime]: its pages are asked on
// subject and answered as answer encodes them, and list reads it whole.
func askedAPageAtATime(t *testing.T, subject string, answer func(server.ApiPaged, []string) any,
	list func(*jsapi.Meta, context.Context, func(string) error) error) {

	t.Helper()
	names := []string{"A", "B", "C", "D", "E", "F", "G"}
	var mu sync.Mutex
	current := slices.Clone(names)
	pages := 0
	var dropped sync.Once
	f := fakeBroker(t, subject, func(_ int, req []byte) any {
		offset := offsetOf(req)
		drop := false
		if offset > 0 {
			dropped.Do(func() { drop = true })
		}
		if drop {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		list := slices.Clone(current)
		if pages++; pages == 1 {
			// TWO DELETED behind the first page: offset paging would step
			// over the two that move back across the boundary.
			current = current[2:]
		}
		return answer(server.ApiPaged{Total: len(list), Offset: offset, Limit: 3},
			list[min(offset, len(list)):min(offset+3, len(list))])
	})
	meta, err := jsapi.NewMeta(f.js)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*(jsprovision.ReadTerm+jsprovision.ReAsk))
	defer cancel()
	var got []string
	if err := list(meta, ctx, func(name string) error {
		got = append(got, name)
		return nil
	}); err != nil {
		t.Fatalf("a listing whose second page was dropped once failed: %v", err)
	}
	if !slices.Equal(got, names) {
		t.Errorf("named %v, want %v once each, in order: the first page's and every "+
			"one there throughout", got, names)
	}
	if offsets := f.offsets(t); len(offsets) < 3 || offsets[0] != 0 || offsets[1] != offsets[2] {
		t.Errorf("the listing asked pages from %v, want the first once and the dropped "+
			"one asked again", offsets)
	}
}

// A CONSUMER LISTING SAYS WHAT EVERY CONSUMER IT COVERED IS, OR FAILS.
//
// The metadata leader gathers a page from every consumer's own leader and
// waits four seconds for them: a consumer whose leader did not answer is
// named missing and carries no info. The client's lister dropped it, and
// counted its page by the infos it carried — the consumer after it listed
// twice, the one it stood for not at all — and a mailbox sweep that read the
// listing judged a live mailbox absent. So an unread consumer fails the
// listing; one every peer of which is offline is listed from the leader's own
// record, which names it in its configuration alone; and one a newer server made
// with what this one does not support is listed with the reason, and no info.
func TestAConsumerListingSaysWhatEveryConsumerIs(t *testing.T) {
	t.Parallel()
	subject := fmt.Sprintf(server.JSApiConsumerListT, "S")
	info := func(name string) *server.ConsumerInfo {
		return &server.ConsumerInfo{Stream: "S", Name: name,
			Config: &server.ConsumerConfig{Durable: name}}
	}
	// record is what the leader lists for a consumer nobody is left to answer for
	// (server/jetstream_cluster.go, jsClusteredConsumerListRequest).
	record := func(cfg server.ConsumerConfig) *server.ConsumerInfo {
		return &server.ConsumerInfo{Config: &cfg}
	}
	page := func(consumers []*server.ConsumerInfo, missing []string, offline map[string]string) server.JSApiConsumerListResponse {
		return server.JSApiConsumerListResponse{
			ApiResponse: server.ApiResponse{Type: server.JSApiConsumerListResponseType},
			ApiPaged:    server.ApiPaged{Total: 5, Offset: 0, Limit: 256},
			Consumers:   consumers, Missing: missing, Offline: offline,
		}
	}
	list := func(t *testing.T, answer any) ([]jsapi.Consumer, error) {
		t.Helper()
		f := fakeBroker(t, subject, func(int, []byte) any { return answer })
		meta, err := jsapi.NewMeta(f.js)
		if err != nil {
			t.Fatal(err)
		}
		var got []jsapi.Consumer
		err = meta.Consumers(t.Context(), "S", func(c jsapi.Consumer) error {
			got = append(got, c)
			return nil
		})
		return got, err
	}

	t.Run("listed_offline_and_missing_with_info", func(t *testing.T) {
		t.Parallel()
		got, err := list(t, page(
			[]*server.ConsumerInfo{info("a"), info("c"),
				record(server.ConsumerConfig{Durable: "d"}), record(server.ConsumerConfig{Name: "e"})},
			[]string{"b", "d", "e"}, map[string]string{"b": "unsupported feature"}))
		if err != nil {
			t.Fatalf("Consumers: %v", err)
		}
		var names []string
		for _, c := range got {
			names = append(names, c.Name)
			switch {
			case c.Name == "b" && (c.Info != nil || c.Offline != "unsupported feature"):
				t.Errorf("the offline consumer = %+v, want its reason and no info", c)
			case c.Name != "b" && (c.Info == nil || c.Info.Name != c.Name || c.Info.Stream != "S" ||
				cmp.Or(c.Info.Config.Durable, c.Info.Config.Name) != c.Name):
				t.Errorf("consumer %s = %+v, want its info", c.Name, c)
			}
		}
		if want := []string{"a", "b", "c", "d", "e"}; !slices.Equal(names, want) {
			t.Errorf("listed %v, want %v once each, in order", names, want)
		}
	})
	t.Run("one_unread", func(t *testing.T) {
		t.Parallel()
		_, err := list(t, page(
			[]*server.ConsumerInfo{info("a"), info("c"), info("d"), record(server.ConsumerConfig{})},
			[]string{"b", "e"}, nil))
		var unread *jsapi.UnreadError
		if !errors.As(err, &unread) || !slices.Equal(unread.Consumers, []string{"b", "e"}) {
			t.Fatalf("a page naming b missing, and e with a record that doesn't name it, = %v, want an UnreadError naming both", err)
		}
	})
	t.Run("no_stream", func(t *testing.T) {
		t.Parallel()
		_, err := list(t, server.JSApiConsumerListResponse{
			ApiResponse: server.ApiResponse{Type: server.JSApiConsumerListResponseType,
				Error: server.NewJSStreamNotFoundError()}})
		if !errors.Is(err, jsapi.ErrNoStream) {
			t.Fatalf("a stream the leader does not hold = %v, want jsapi.ErrNoStream", err)
		}
	})
}

// A LISTING OF THE STREAMS SAYS HOW EACH ONE'S COPIES STAND, AND WHICH COULD NOT SAY.
//
// Whoever asks may be deciding whether a server can go, so a stream whose leader
// did not answer in time is named as one that did not, rather than left out, and one
// every copy of which is offline keeps the metadata leader's own record of it. One with a
// copy on its way says so, and is to be kept in as many as it goes back to.
//
// Mutation: drop the missing names, or let a missing name stand over its info, or give a
// lowered stream the count it has meanwhile.
func TestAStreamListingNamesTheStreamsThatCouldNotSayTheirCopies(t *testing.T) {
	t.Parallel()
	names := []string{"A", "B", "C", "D", "E", "F"}
	f := fakeBroker(t, server.JSApiStreamList, func(_ int, req []byte) any {
		offset := offsetOf(req)
		page := server.JSApiStreamListResponse{
			ApiResponse: server.ApiResponse{Type: server.JSApiStreamListResponseType},
			ApiPaged:    server.ApiPaged{Total: len(names), Offset: offset, Limit: 3},
		}
		for _, name := range names[min(offset, len(names)):min(offset+3, len(names))] {
			if name == "B" || name == "C" {
				page.Missing = append(page.Missing, name)
			}
			switch name {
			case "B":
			case "D":
				page.Streams = append(page.Streams, &server.StreamInfo{
					Config: server.StreamConfig{Name: name, Replicas: 1, Storage: server.FileStorage}})
			case "E":
				page.Streams = append(page.Streams, &server.StreamInfo{
					Config: server.StreamConfig{Name: name, Replicas: 2, Storage: server.FileStorage,
						Metadata: map[string]string{jsprovision.RefillCopies: "3"}},
					Cluster: &server.ClusterInfo{Leader: "node-b"}})
			case "F":
				page.Streams = append(page.Streams, &server.StreamInfo{
					Config:  server.StreamConfig{Name: name, Replicas: 3, Storage: server.FileStorage},
					Cluster: &server.ClusterInfo{Leader: "node-a", Desired: &server.DesiredClusterInfo{}}})
			default:
				page.Streams = append(page.Streams, &server.StreamInfo{
					Config: server.StreamConfig{Name: name, Replicas: 3, Storage: server.FileStorage},
					Cluster: &server.ClusterInfo{Leader: "node-a", Replicas: []*server.PeerInfo{
						{Name: "node-b", Peer: "peer-b", Current: true},
						{Name: "node-c", Peer: "peer-c", Offline: name == "C"}}}})
			}
		}
		return page
	})
	meta, err := jsapi.NewMeta(f.js)
	if err != nil {
		t.Fatal(err)
	}
	var got []jsapi.Stream
	if err := meta.Streams(t.Context(), func(s jsapi.Stream) error {
		got = append(got, s)
		return nil
	}); err != nil {
		t.Fatalf("Streams: %v", err)
	}
	copies := func(offline bool) []jsapi.StreamPeer {
		return []jsapi.StreamPeer{{Node: "node-b", ID: "peer-b", Current: true},
			{Node: "node-c", ID: "peer-c", Offline: offline}}
	}
	want := []jsapi.Stream{
		{Name: "A", Replicas: 3, Leader: "node-a", Peers: copies(false)},
		{Name: "B", Unanswered: true},
		{Name: "C", Replicas: 3, Leader: "node-a", Peers: copies(true)},
		{Name: "D", Replicas: 1},
		{Name: "E", Replicas: 3, Moving: true, Leader: "node-b"},
		{Name: "F", Replicas: 3, Moving: true, Leader: "node-a"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("listed\n%+v\nwant\n%+v", got, want)
	}
}

// A READ WHOSE ANSWER IS A WHOLE PIECE IS GIVEN ITS CROSSING.
//
// The broker sends a message read's reply whole, and the client hears nothing
// until its last byte is in — so a piece crossing a link at the object
// store's floor takes seconds before the reader sees any of it, and presumed
// lost at the read term it was asked again, and again, each request another
// piece on the link the first was still crossing. Carrying a piece's size,
// the read is presumed lost only once a reply of that size has had time to
// cross; the plain read, the control, is asked again at the term.
func TestAReadOfAWholePieceIsGivenItsCrossing(t *testing.T) {
	t.Parallel()
	const piece = 128 << 10
	// THE TERM IS THE ARRIVAL: a reply of a piece base64-encoded and its
	// envelope, handled at a second a mebibyte and crossing at the pace,
	// beside the read term.
	plain := mustLeader(t, fakeBroker(t, "unused", func(int, []byte) any { return nil }).js)
	pace := 30 * time.Second
	reply := float64(174764 + 1024)
	want := jsprovision.ReadTerm + time.Duration(float64(time.Second)*reply/float64(1<<20)) +
		time.Duration(float64(pace)*reply/float64(1<<20))
	if got := plain.Carrying(piece, pace).Term(); got != want {
		t.Errorf("a piece's term at 30 s a mebibyte = %v, want %v", got, want)
	}
	if got := plain.Term(); got != jsprovision.ReadTerm {
		t.Errorf("a plain read's term = %v, want the read term %v", got, jsprovision.ReadTerm)
	}

	// A reply that takes longer than a term and a re-ask, and less than a
	// piece's crossing at a pace that puts that crossing at about three
	// seconds.
	const slow = 2*jsprovision.ReadTerm + jsprovision.ReadTerm/2
	for _, tc := range []struct {
		name  string
		pace  time.Duration
		asked int
	}{
		{"carrying", 12 * time.Second, 1},
		{"control", 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject := fmt.Sprintf(server.JSApiMsgGetT, "OBJ")
			f := fakeBroker(t, subject, func(int, []byte) any {
				time.Sleep(slow)
				return server.JSApiMsgGetResponse{
					ApiResponse: server.ApiResponse{Type: server.JSApiMsgGetResponseType},
					Message:     &server.StoredMsg{Subject: "obj.c.x", Sequence: 1, Data: []byte("piece")},
				}
			})
			leader := mustLeader(t, f.js)
			if tc.pace > 0 {
				leader = leader.Carrying(piece, tc.pace)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*slow)
			defer cancel()
			if _, err := leader.First(ctx, "obj.c.x"); err != nil {
				t.Fatalf("First: %v", err)
			}
			if got := len(f.offsets(t)); got != tc.asked {
				t.Errorf("the read was asked %d times, want %d", got, tc.asked)
			}
		})
	}
}

// mustLeader is a leader reader of the stream OBJ through js.
func mustLeader(t *testing.T, js jetstream.JetStream) *jsapi.Leader {
	t.Helper()
	leader, err := jsapi.NewLeader(js, "OBJ")
	if err != nil {
		t.Fatal(err)
	}
	return leader
}
