package search_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/search"
)

// outOfService is a node's verdict on its copies: every source's rows in
// service but the ones it names.
type outOfService []search.Source

func (o outOfService) Serves(_ context.Context, src search.Source) bool {
	return !slices.Contains(o, src)
}

// A PARTICIPANT WHOSE COPY IS OUT OF SERVICE COVERS NOTHING — ADR-0079.
//
// A copy out of service is wrong rather than behind, and the index over it is
// over rows that stopped being the fleet's. Scanned anyway, the participant
// answered its range from them and the coordinator merged that answer under
// complete coverage: the quietly short answer the fan-out exists to make
// visible. PER SOURCE, as building is: a query that reads only a corpus whose
// copy serves is answered normally.
func TestAParticipantWhoseCopyIsOutOfServiceCoversNothing(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	page(t, db, "p.one", "ENG", "Rollback", "roll back a deploy by release", 1)
	x := search.NewIndexerOver(db, db.Replicated().Reader(),
		[]search.LexicalSource{search.PageSource{}, search.TaskSource{}})
	indexAll(t, x)
	scanner := search.NodeScanner{Index: x, Copies: outOfService{search.SourcePage}}

	for name, sources := range map[string][]string{
		"every source":   nil,
		"the pages only": {string(search.SourcePage)},
	} {
		got, err := scanner.Scan(t.Context(),
			search.FanQuery{Text: "rollback", Sources: sources}, search.Everything())
		if err != nil {
			t.Fatalf("%s: scan: %v", name, err)
		}
		if !got.OutOfService || len(got.Hits) != 0 {
			t.Fatalf("%s: a scan over a pages copy out of service answered %+v — "+
				"want nothing covered, said so", name, got)
		}
	}
	got, err := scanner.Scan(t.Context(), search.FanQuery{Text: "rollback",
		Sources: []string{string(search.SourceTask)}}, search.Everything())
	if err != nil {
		t.Fatalf("a task-only scan: %v", err)
	}
	if got.OutOfService {
		t.Fatal("a scan of the tasks alone was refused over the pages' copy")
	}

	// AND A SCANNER THAT JUDGES NO COPY scans every one it holds.
	got, err = search.NodeScanner{Index: x}.Scan(t.Context(),
		search.FanQuery{Text: "rollback"}, search.Everything())
	if err != nil || got.OutOfService || len(got.Hits) != 1 {
		t.Fatalf("a scanner with no verdict = (%+v, %v), want the page found", got, err)
	}
}

// goesOut serves until it was asked times times.
type goesOut struct{ times int }

func (g *goesOut) Serves(context.Context, search.Source) bool {
	g.times--
	return g.times >= 0
}

// A COPY THAT GOES OUT WHILE IT IS SCANNED COVERS NOTHING either: a file put in place meanwhile may
// not say where its rows stand.
//
// Mutation: ask before the scan alone.
func TestACopyThatGoesOutUnderAScanCoversNothing(t *testing.T) {
	t.Parallel()
	db := openStore(t)
	page(t, db, "p.one", "ENG", "Rollback", "roll back a deploy by release", 1)
	x := search.NewIndexerOver(db, db.Replicated().Reader(), []search.LexicalSource{search.PageSource{}})
	indexAll(t, x)
	for times, out := range map[int]bool{1: true, 2: false} {
		got, err := search.NodeScanner{Index: x, Copies: &goesOut{times: times}}.Scan(t.Context(),
			search.FanQuery{Text: "rollback"}, search.Everything())
		if err != nil || got.OutOfService != out || (len(got.Hits) == 0) != out {
			t.Errorf("a copy that served %d times = (%+v, %v), want it out of service: %v", times, got, err, out)
		}
	}
}

// AN OUT-OF-SERVICE SLICE IS COUNTED MISSING, its hits dropped and its node
// named with the reason it gave — a range cannot be both scanned and
// unscanned, and merged under "complete" it is the answer that is quietly
// short.
func TestAnOutOfServiceSliceIsCountedMissing(t *testing.T) {
	t.Parallel()
	fan := &search.FanOut{
		Self:  "n1",
		Local: fixed{search.Slice{Node: "n1", Hits: []search.Scored{{Key: "page:A", Score: 1}}}},
		Peers: peersFunc(func(context.Context, search.FanQuery, []search.Assigned) ([]search.Slice, error) {
			return []search.Slice{{Node: "n2", OutOfService: true,
				Hits: []search.Scored{{Key: "page:FROZEN", Score: 9}}}}, nil
		}),
		Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2"}, nil },
		Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
	}
	answer, err := fan.Search(t.Context(), search.FanQuery{})
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case !answer.Partial():
		t.Fatal("a peer whose copy is out of service was counted as covering its range")
	case !slices.Equal(answer.Absent, []string{"n2"}):
		t.Fatalf("absent = %v, want the out-of-service peer named", answer.Absent)
	case !slices.Equal(answer.Keys, []string{"page:A"}):
		t.Fatalf("keys = %v — a frozen copy's hits were merged", answer.Keys)
	case answer.BucketsAnswered+answer.BucketsMissing != search.SearchShards:
		t.Fatalf("answered %d + missing %d does not partition %d buckets",
			answer.BucketsAnswered, answer.BucketsMissing, search.SearchShards)
	}
	for _, node := range answer.Nodes {
		if node.ID == "n2" && !strings.Contains(node.Error, "out of service") {
			t.Fatalf("n2's coverage says %q, want the reason its reply gave", node.Error)
		}
	}
}

// A PEER THAT COVERED NOTHING IS GIVEN NO RANGE FOR A WHILE, so the next search
// is complete — and it is asked again once the window lapses.
//
// Every node holds the whole corpus, so a peer whose copy of what a search
// reads is out of service, or whose index is still on its first lap, is a
// share the rest can scan. Handed that share on every search regardless,
// every search in the company was answered over part of the corpus for as
// long as the state held, and paid a round trip to a node that scanned
// nothing. PER SHAPE: the sources a query names, since both states are per
// source.
func TestAPeerThatCoveredNothingIsGivenNoRangeForAWhile(t *testing.T) {
	t.Parallel()
	for name, nothing := range map[string]search.Slice{
		"out of service": {OutOfService: true},
		"still building": {Building: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var tables [][]search.Assigned
			fan := &search.FanOut{
				Self:  "n1",
				Local: fixed{search.Slice{Node: "n1"}},
				Peers: peersFunc(func(_ context.Context, _ search.FanQuery,
					table []search.Assigned) ([]search.Slice, error) {
					mu.Lock()
					tables = append(tables, table)
					mu.Unlock()
					var out []search.Slice
					for _, a := range table {
						if a.Node == "n1" {
							continue
						}
						reply := search.Slice{Node: a.Node}
						if a.Node == "n2" {
							reply = nothing
							reply.Node = a.Node
						}
						out = append(out, reply)
					}
					return out, nil
				}),
				Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2", "n3"}, nil },
				Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
			}
			now := time.Unix(1_700_000_000, 0)
			search.SetClock(fan, func() time.Time { return now })
			query := search.FanQuery{Text: "rollback", Sources: []string{"task"}}
			askedN2 := func() bool {
				mu.Lock()
				defer mu.Unlock()
				for _, a := range tables[len(tables)-1] {
					if a.Node == "n2" {
						return true
					}
				}
				return false
			}
			first, err := fan.Search(t.Context(), query)
			if err != nil {
				t.Fatal(err)
			}
			if !askedN2() {
				t.Fatal("the premise: n2 was not asked the first time")
			}
			if first.BucketsMissing == 0 {
				t.Fatal("the premise: the first search lost n2's range")
			}

			next, err := fan.Search(t.Context(), query)
			if err != nil {
				t.Fatal(err)
			}
			if askedN2() {
				t.Fatal("n2 was given a range again inside the window")
			}
			if next.BucketsMissing != 0 {
				t.Fatalf("the next search was answered %+v — the rest did not take n2's range",
					next.Coverage())
			}
			for _, node := range next.Nodes {
				if !node.Answered {
					t.Fatalf("the next search names %s absent: %+v", node.ID, next.Nodes)
				}
			}

			// ANOTHER SHAPE IS NOT PASSED OVER: n2 is asked for the pages.
			other := search.FanQuery{Text: query.Text, Sources: []string{"page"}}
			if _, err := fan.Search(t.Context(), other); err != nil {
				t.Fatal(err)
			}
			if !askedN2() {
				t.Fatal("n2 was passed over for a query of another shape")
			}

			// AND THE WINDOW LAPSES: n2 is asked again.
			now = now.Add(search.PassOverFor + time.Second)
			if _, err := fan.Search(t.Context(), query); err != nil {
				t.Fatal(err)
			}
			if !askedN2() {
				t.Fatal("n2 was still passed over after the window lapsed")
			}
		})
	}
}

// countingScan is a coordinator's own scan that answers one slice and counts
// how often it was asked, and over which range.
type countingScan struct {
	mu     sync.Mutex
	slice  search.Slice
	calls  int
	shards []search.Assignment
}

func (c *countingScan) Scan(_ context.Context, _ search.FanQuery, shards search.Assignment) (search.Slice, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	c.shards = append(c.shards, shards)
	return c.slice, nil
}

func (c *countingScan) asked() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// answers sets the slice its next scans answer.
func (c *countingScan) answers(slice search.Slice) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slice = slice
}

// A COORDINATOR THAT CANNOT COVER A SHAPE GIVES ITS RANGE TO ITS PEERS — the
// pass-over applies to this node as it does to every other.
//
// A coordinator whose own index is still on its first lap (every freshly
// joined data node, for minutes) covers nothing of its own range — and the
// router sends it searches all the same, since nothing routes on the index.
// Kept as a participant regardless, its range was missing from EVERY search
// however many peers could have scanned it, and a passed-over peer's share that
// landed on it was missing too. Passed over like a peer, it scans nothing for
// that shape and its peers split every bucket.
func TestACoordinatorThatCannotCoverAShapeGivesItsRangeToItsPeers(t *testing.T) {
	t.Parallel()
	for name, nothing := range map[string]search.Slice{
		"still building": {Building: true},
		"out of service": {OutOfService: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local := &countingScan{slice: nothing}
			var mu sync.Mutex
			var tables [][]search.Assigned
			fan := &search.FanOut{
				Self:  "n1",
				Local: local,
				Peers: peersFunc(func(_ context.Context, _ search.FanQuery,
					table []search.Assigned) ([]search.Slice, error) {
					mu.Lock()
					tables = append(tables, table)
					mu.Unlock()
					out := make([]search.Slice, 0, len(table))
					for _, a := range table {
						out = append(out, search.Slice{Node: a.Node, Shards: a.Shards})
					}
					return out, nil
				}),
				Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2", "n3"}, nil },
				Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
			}
			now := time.Unix(1_700_000_000, 0)
			search.SetClock(fan, func() time.Time { return now })
			query := search.FanQuery{Text: "rollback", Sources: []string{"task"}}
			scattered := func() (named []string, width int) {
				mu.Lock()
				defer mu.Unlock()
				for _, a := range tables[len(tables)-1] {
					named = append(named, a.Node)
					width += a.Shards.Width()
				}
				return named, width
			}

			first, err := fan.Search(t.Context(), query)
			if err != nil {
				t.Fatal(err)
			}
			if local.asked() != 1 {
				t.Fatal("the premise: the coordinator did not scan its own range the first time")
			}
			if first.BucketsMissing == 0 {
				t.Fatalf("the premise: the first search lost nothing of the coordinator's range: %+v",
					first.Coverage())
			}

			next, err := fan.Search(t.Context(), query)
			if err != nil {
				t.Fatal(err)
			}
			if got := local.asked(); got != 1 {
				t.Fatalf("the coordinator scanned its own range again inside the window "+
					"(%d scans) — over a shape its last scan said it cannot cover", got)
			}
			named, width := scattered()
			if slices.Contains(named, "n1") || width != search.SearchShards {
				t.Fatalf("the next search scattered %v over %d buckets, want n2 and n3 "+
					"over all %d", named, width, search.SearchShards)
			}
			if next.BucketsMissing != 0 {
				t.Fatalf("the next search was answered %+v — the peers did not take the "+
					"coordinator's range", next.Coverage())
			}
			for _, node := range next.Nodes {
				if node.ID == "n1" || !node.Answered {
					t.Fatalf("the next search's coverage names %+v", next.Nodes)
				}
			}

			// ANOTHER SHAPE IS NOT PASSED OVER: the coordinator scans its
			// range for the pages.
			other := search.FanQuery{Text: query.Text, Sources: []string{"page"}}
			if _, err := fan.Search(t.Context(), other); err != nil {
				t.Fatal(err)
			}
			if local.asked() != 2 {
				t.Fatal("the coordinator was passed over for a query of another shape")
			}

			// AND THE WINDOW LAPSES: it scans its own range again.
			now = now.Add(search.PassOverFor + time.Second)
			if _, err := fan.Search(t.Context(), query); err != nil {
				t.Fatal(err)
			}
			if local.asked() != 3 {
				t.Fatal("the coordinator was still passed over after the window lapsed")
			}
			local.mu.Lock()
			defer local.mu.Unlock()
			for _, shards := range local.shards {
				if !shards.Covers() {
					t.Fatalf("the coordinator scanned %+v, want a bounded range of a "+
						"divided table", shards)
				}
			}
		})
	}
}

// NOBODY KNOWN TO COVER IS ASKED AGAIN. When every node a search could divide
// its buckets among has said it cannot cover that shape, passing all of them
// over leaves nobody — and solo would ask only the coordinator, the one node
// known not to. So every node is asked again, and each reply refreshes what
// is known: a node that recovered is found by the next search rather than
// after the window.
func TestNobodyKnownToCoverIsAskedAgain(t *testing.T) {
	t.Parallel()
	local := &countingScan{slice: search.Slice{Building: true}}
	var mu sync.Mutex
	var tables [][]search.Assigned
	n2Building := true
	fan := &search.FanOut{
		Self:  "n1",
		Local: local,
		Peers: peersFunc(func(_ context.Context, _ search.FanQuery,
			table []search.Assigned) ([]search.Slice, error) {
			mu.Lock()
			defer mu.Unlock()
			tables = append(tables, table)
			out := make([]search.Slice, 0, len(table))
			for _, a := range table {
				out = append(out, search.Slice{Node: a.Node, Shards: a.Shards, Building: n2Building})
			}
			return out, nil
		}),
		Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2"}, nil },
		Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
	}
	now := time.Unix(1_700_000_000, 0)
	search.SetClock(fan, func() time.Time { return now })
	query := search.FanQuery{Text: "rollback"}

	first, err := fan.Search(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	if first.BucketsAnswered != 0 {
		t.Fatalf("the premise: a search over two building nodes answered %+v", first.Coverage())
	}

	mu.Lock()
	n2Building = false
	mu.Unlock()
	next, err := fan.Search(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	if local.asked() != 2 {
		t.Fatalf("the coordinator scanned %d time(s), want its range again — nobody "+
			"was known to cover, so every node is asked", local.asked())
	}
	mu.Lock()
	asked := len(tables)
	last := tables[len(tables)-1]
	mu.Unlock()
	if asked != 2 || len(last) != 1 || last[0].Node != "n2" {
		t.Fatalf("the second search scattered %d time(s), last %+v — want n2 asked again", asked, last)
	}
	answered := false
	for _, node := range next.Nodes {
		if node.ID == "n2" && node.Answered {
			answered = true
		}
	}
	if !answered || next.BucketsAnswered != last[0].Shards.Width() {
		t.Fatalf("n2 recovered and answered its range, and the search counted %+v", next.Coverage())
	}
}

// A COORDINATOR GIVEN NO RANGE STANDS IN FOR WHAT ITS PEERS LEFT UNCOVERED.
//
// Passed over for its own shape, a coordinator is given none of it for half a
// minute — and its index may finish its first lap, or its copy return to
// service, inside that time. So when the broker cannot be asked, or every peer
// stays silent, or one does, the ranges nobody covered are scanned here before
// the answer is merged: a coordinator that has recovered answers over every
// bucket, and the silent peers are named as not having answered. Given nothing
// in its place, a broker that failed inside the half minute emptied every
// search the coordinator could have answered alone. One that has not recovered
// still covers nothing, and the answer says that too.
func TestACoordinatorGivenNoRangeStandsInForWhatItsPeersLeftUncovered(t *testing.T) {
	t.Parallel()
	type peerFault int
	const (
		brokerFails peerFault = iota
		allSilent
		oneSilent
	)
	for name, tc := range map[string]struct {
		fault     peerFault
		recovered bool
		gap       search.Assignment
	}{
		"recovered, the broker fails": {
			fault: brokerFails, recovered: true, gap: search.Assignment{From: 0, To: 64},
		},
		"recovered, every peer silent": {
			fault: allSilent, recovered: true, gap: search.Assignment{From: 0, To: 64},
		},
		"recovered, one peer silent": {
			fault: oneSilent, recovered: true, gap: search.Assignment{From: 0, To: 32},
		},
		"still building, the broker fails": {
			fault: brokerFails, gap: search.Assignment{From: 0, To: 64},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			local := &countingScan{slice: search.Slice{Building: true}}
			var mu sync.Mutex
			fault := false
			fan := &search.FanOut{
				Self:  "n1",
				Local: local,
				Peers: peersFunc(func(_ context.Context, _ search.FanQuery,
					table []search.Assigned) ([]search.Slice, error) {
					mu.Lock()
					defer mu.Unlock()
					if fault && tc.fault == brokerFails {
						return nil, errors.New("nats: no responders")
					}
					var out []search.Slice
					for _, a := range table {
						switch {
						case fault && tc.fault == allSilent:
						case fault && tc.fault == oneSilent && a.Node == "n2":
						default:
							out = append(out, search.Slice{Node: a.Node, Shards: a.Shards,
								Hits: []search.Scored{{Key: "task:" + a.Node, Score: 1}}})
						}
					}
					return out, nil
				}),
				Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2", "n3"}, nil },
				Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
			}
			now := time.Unix(1_700_000_000, 0)
			search.SetClock(fan, func() time.Time { return now })
			query := search.FanQuery{Text: "rollback", Sources: []string{"task"}}
			if _, err := fan.Search(t.Context(), query); err != nil {
				t.Fatal(err)
			}
			if local.asked() != 1 {
				t.Fatal("the premise: the coordinator did not scan its own range the first time")
			}

			mu.Lock()
			fault = true
			mu.Unlock()
			if tc.recovered {
				local.answers(search.Slice{Hits: []search.Scored{{Key: "task:t1", Score: 2}}})
			}
			answer, err := fan.Search(t.Context(), query)
			if err != nil {
				t.Fatal(err)
			}
			local.mu.Lock()
			scans := slices.Clone(local.shards)
			local.mu.Unlock()
			if len(scans) != 2 || scans[1] != tc.gap {
				t.Fatalf("the coordinator scanned %+v, want its first range and then the "+
					"uncovered %+v in its peers' place", scans, tc.gap)
			}
			if !tc.recovered {
				if answer.BucketsAnswered != 0 || answer.BucketsMissing != search.SearchShards ||
					!slices.Equal(answer.Absent, []string{"n2", "n3"}) {
					t.Fatalf("a coordinator that covers nothing claimed %+v", answer.Coverage())
				}
				for _, node := range answer.Nodes {
					if !strings.Contains(node.Error, "n1 could not scan it in its place") {
						t.Fatalf("%s's absence does not say the coordinator could not stand "+
							"in: %q", node.ID, node.Error)
					}
				}
				return
			}
			if answer.BucketsMissing != 0 || answer.BucketsAnswered != search.SearchShards ||
				len(answer.Absent) != 0 {
				t.Fatalf("the search lost what the coordinator could scan: %+v", answer.Coverage())
			}
			if len(answer.Keys) == 0 || answer.Keys[0] != "task:t1" {
				t.Fatalf("the coordinator's stand-in hits were not merged: %v", answer.Keys)
			}
			silent := map[string]bool{"n2": true, "n3": tc.fault != oneSilent}
			for _, node := range answer.Nodes {
				switch {
				case node.ID == "n1":
					if !node.Answered {
						t.Fatalf("the coordinator scanned in its peers' place and is named "+
							"as not answering: %+v", answer.Nodes)
					}
				case silent[node.ID]:
					if node.Answered || !strings.Contains(node.Error, "n1 scanned its range in its place") {
						t.Fatalf("%s did not answer and is named %+v", node.ID, node)
					}
				case !node.Answered:
					t.Fatalf("%s answered and is named %+v", node.ID, node)
				}
			}
		})
	}
}
