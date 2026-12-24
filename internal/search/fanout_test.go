package search_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/search"
)

// THE MERGE RANKS BY SCORE, NEVER BY WHICH SLICE A DOCUMENT LANDED IN.
//
// The fixture is exact and it is the whole reason the merge is arranged the way
// it is: a rank says how a document stands in its own slice, so a merge by rank
// puts a 0.10 that leads a weak slice above a 0.98 that is second on a strong
// one.
func TestTheMergeRanksByScoreNotByAssignmentPlacement(t *testing.T) {
	t.Parallel()
	// A and B are the two strongest documents in the corpus and they are
	// in ONE slice. C is a weak document alone in another, where it ranks
	// first.
	strong := search.Slice{
		Node: "n1", Shards: search.Assignment{From: 0, To: 32},
		Hits: []search.Scored{{Key: "page:A", Score: 0.99}, {Key: "page:B", Score: 0.98}},
	}
	weak := search.Slice{
		Node: "n2", Shards: search.Assignment{From: 32, To: 64},
		Hits: []search.Scored{{Key: "page:C", Score: 0.10}},
	}

	fan := &search.FanOut{Self: "n1", Local: fixed{strong}, Peers: fixed{weak}}
	answer := run(t, fan, search.FanQuery{}, []string{"n1", "n2"})
	if want := []string{"page:A", "page:B", "page:C"}; !slices.Equal(answer.Keys, want) {
		t.Fatalf("the fan-out ranked %v, want %v — merging per-slice RANKS puts "+
			"C (0.10, rank 1 on its slice) above B (0.98, rank 2 on its), which "+
			"is ranking by placement rather than by relevance",
			answer.Keys, want)
	}
	if answer.Partial() {
		t.Fatalf("every assignment answered and the result reports %d missing "+
			"buckets", answer.BucketsMissing)
	}
}

// A MISSING ASSIGNMENT IS NAMED, NEVER SILENTLY TRUNCATED.
//
// The coordinator holds the whole corpus, so it could always have answered
// alone — which is exactly why a short answer must say so. A search that
// returns one fewer result looks identical to a corpus with one fewer
// document.
func TestAMissingAssignmentIsNamedNotSilent(t *testing.T) {
	t.Parallel()
	mine := search.Slice{
		Node: "n1", Shards: search.Assignment{From: 0, To: 22},
		Hits: []search.Scored{{Key: "page:A", Score: 0.9}},
	}
	answered := search.Slice{
		Node: "n2", Shards: search.Assignment{From: 22, To: 43},
		Hits: []search.Scored{{Key: "page:B", Score: 0.8}},
	}
	// n3 is in the table and never answers.
	fan := &search.FanOut{Self: "n1", Local: fixed{mine}, Peers: fixed{answered}}
	answer := run(t, fan, search.FanQuery{}, []string{"n1", "n2", "n3"})

	if !answer.Partial() {
		t.Fatal("a node that never answered left the result reporting a complete " +
			"scan — the answers were complete for what was searched and silent " +
			"about what was not, which is the failure this field exists for")
	}
	if want := []string{"n3"}; !slices.Equal(answer.Absent, want) {
		t.Fatalf("the absent nodes are %v, want %v — an operator has nowhere to "+
			"look for a slice that names nobody", answer.Absent, want)
	}
	if answer.BucketsAnswered+answer.BucketsMissing != search.SearchShards {
		t.Fatalf("%d buckets answered and %d missing, which is not the %d the "+
			"corpus has — the two must partition it or neither number means "+
			"anything", answer.BucketsAnswered, answer.BucketsMissing,
			search.SearchShards)
	}
	if answer.BucketsMissing != 21 {
		t.Fatalf("n3 held 21 buckets and %d are reported missing",
			answer.BucketsMissing)
	}
	// AND WHAT DID ANSWER IS STILL RETURNED. A partial answer that
	// returned nothing would make a slow peer an outage.
	if want := []string{"page:A", "page:B"}; !slices.Equal(answer.Keys, want) {
		t.Fatalf("a partial answer returned %v, want %v", answer.Keys, want)
	}
}

// REFANNING DOES NOT CHANGE RELEVANCE ORDER.
//
// The same corpus divided one, two and four ways must merge to one order. This
// is what makes a fan-out a LATENCY decision rather than a ranking one. The
// corpus is two and a half times what a slice returns, so the slices of the
// first two divisions are trimmed and the answer is one the trims could change.
func TestRefanningDoesNotChangeRelevanceOrder(t *testing.T) {
	t.Parallel()
	corpus := map[string]float64{}
	for i := range 250 {
		corpus[fmt.Sprintf("page:d%03d", i)] = float64(1000-i) / 1000
	}
	// A DELIBERATE TIE, IN THE HEAD OF THE RANKING, because ties are where
	// a merge across concurrent answerers can disagree with itself: two
	// documents at one score have no arrival order worth preserving, so
	// the key decides. It has to be inside what an answer names or the tie
	// is never compared and this arm proves nothing.
	corpus["page:tie-b"] = 0.9855
	corpus["page:tie-a"] = 0.9855

	var reference []string
	for _, n := range []int{1, 2, 4} {
		nodes := make([]string, n)
		for i := range nodes {
			nodes[i] = fmt.Sprintf("n%d", i+1)
		}
		table := search.Divide(nodes)
		slicesByNode := map[string]search.Slice{}
		for _, a := range table {
			slicesByNode[a.Node] = search.Slice{Node: a.Node, Shards: a.Shards}
		}
		for key, score := range corpus {
			source, id, _ := strings.Cut(key, ":")
			shard := search.ShardOf(source, id)
			for _, a := range table {
				if !a.Shards.Contains(shard) {
					continue
				}
				s := slicesByNode[a.Node]
				s.Hits = append(s.Hits, search.Scored{Key: key, Score: score})
				slicesByNode[a.Node] = s
			}
		}
		// EACH SLICE IS TRIMMED TO SliceDepth, exactly as a participant
		// would trim it. Without this the test would prove that merging
		// untrimmed lists is exact, which is not the claim.
		var peers []search.Slice
		var mine search.Slice
		for _, a := range table {
			s := slicesByNode[a.Node]
			s.Hits = search.MergeByScore([][]search.Scored{s.Hits}, search.SliceDepth)
			if a.Node == "n1" {
				mine = s
				continue
			}
			peers = append(peers, s)
		}
		fan := &search.FanOut{Self: "n1", Local: fixed{mine}, Peers: fixedMany(peers)}
		answer := run(t, fan, search.FanQuery{}, nodes)
		if answer.Partial() {
			t.Fatalf("N = %d: %d buckets went unanswered", n, answer.BucketsMissing)
		}
		if reference == nil {
			reference = answer.Keys
			continue
		}
		if at := slices.Index(answer.Keys, "page:tie-a"); at < 0 ||
			at+1 >= len(answer.Keys) || answer.Keys[at+1] != "page:tie-b" {
			t.Fatalf("N = %d: the tied pair ranks %v — a tie the answer does "+
				"not order by key is a board that changes between reads of "+
				"the same data, and one outside the limit is a tie this test "+
				"never compares", n, answer.Keys)
		}
		if !slices.Equal(answer.Keys, reference) {
			t.Fatalf("N = %d ranked\n  %v\nand N = 1 ranks\n  %v\n\nA search that "+
				"answers differently depending on how the fleet is divided is a "+
				"fan-out that changed the ranking rather than the latency",
				n, answer.Keys, reference)
		}
	}
	if len(reference) != search.SliceDepth {
		t.Fatalf("the reference answer names %d documents, want the %d an answer holds",
			len(reference), search.SliceDepth)
	}
}

// A SLICE'S TOP-SliceDepth IS SUFFICIENT FOR AN EXACT GLOBAL TOP-SliceDepth.
//
// The claim the merge rests on: the slices are disjoint, so a document outside
// its own slice's top-N has N better documents in that slice alone and cannot
// be in the global top-N. Asking each participant for SliceDepth is exact, not
// a sample.
func TestTheGlobalTopIsInsideTheUnionOfTheSliceTops(t *testing.T) {
	t.Parallel()
	// One slice holds the whole head of the ranking and the other holds a
	// long tail — the distribution that would break a scheme taking a
	// FIXED SHARE from each slice rather than a fixed DEPTH.
	head := make([]search.Scored, 0, 200)
	for i := range 200 {
		head = append(head, search.Scored{
			Key: fmt.Sprintf("page:h%03d", i), Score: 1 - float64(i)/1000,
		})
	}
	tail := make([]search.Scored, 0, 200)
	for i := range 200 {
		tail = append(tail, search.Scored{
			Key: fmt.Sprintf("page:t%03d", i), Score: 0.1 - float64(i)/10000,
		})
	}
	whole := search.MergeByScore([][]search.Scored{append(slices.Clone(head), tail...)},
		search.SliceDepth)
	split := search.MergeByScore([][]search.Scored{
		search.MergeByScore([][]search.Scored{head}, search.SliceDepth),
		search.MergeByScore([][]search.Scored{tail}, search.SliceDepth),
	}, search.SliceDepth)
	if !slices.Equal(keysOf(whole), keysOf(split)) {
		t.Fatalf("the merged top-%d is\n  %v\nand one scan's top-%d is\n  %v",
			search.SliceDepth, keysOf(split), search.SliceDepth, keysOf(whole))
	}
}

// THE DIVISION COVERS EVERY BUCKET EXACTLY ONCE.
//
// A bucket in nobody's range is a slice of the corpus no answer covers and
// nothing reports; a bucket in two ranges is a document counted twice, merged
// against itself, and ranked above where it belongs.
func TestTheDivisionCoversEveryBucketExactlyOnce(t *testing.T) {
	t.Parallel()
	for _, n := range []int{1, 2, 3, 5, 7, 8, 64, 100} {
		nodes := make([]string, n)
		for i := range nodes {
			nodes[i] = fmt.Sprintf("node-%03d", i)
		}
		covered := make([]int, search.SearchShards)
		widths := 0
		for _, a := range search.Divide(nodes) {
			widths += a.Shards.Width()
			for shard := range search.SearchShards {
				if a.Shards.Covers() && a.Shards.Contains(shard) {
					covered[shard]++
				}
			}
		}
		for shard, times := range covered {
			if times != 1 {
				t.Fatalf("N = %d: bucket %d is held by %d nodes", n, shard, times)
			}
		}
		if widths != search.SearchShards {
			t.Fatalf("N = %d: the assignment widths sum to %d, not %d",
				n, widths, search.SearchShards)
		}
	}
}

// THE DIVISION IS THE SAME ON EVERY NODE, from the same roster.
//
// Nothing publishes the table and nothing agrees on it: every node computes it
// from a sorted roster, so a coordinator that asked a peer to confirm the plan
// would need one more thing to be up.
func TestEveryNodeComputesTheSameDivision(t *testing.T) {
	t.Parallel()
	roster := []string{"beta", "alpha", "gamma"}
	want := search.Divide(roster)
	for _, shuffled := range [][]string{
		{"gamma", "beta", "alpha"}, {"alpha", "gamma", "beta"},
	} {
		if got := search.Divide(shuffled); !slices.Equal(got, want) {
			t.Fatalf("a roster in %v order divides as %v, and in %v order as %v "+
				"— two nodes would scan overlapping ranges and leave a gap",
				shuffled, got, roster, want)
		}
	}
}

// A SMALL CORPUS DOES NOT FAN OUT.
//
// The round trip costs more than the scan it splits below [search.FanOutFloor],
// so a company with two hundred pages must not pay a network hop per keystroke.
func TestASmallCorpusIsAnsweredWithoutTheFleet(t *testing.T) {
	t.Parallel()
	asked := false
	fan := &search.FanOut{
		Self:  "n1",
		Local: fixed{search.Slice{Node: "n1", Hits: []search.Scored{{Key: "page:A", Score: 1}}}},
		Peers: peersFunc(func(context.Context, search.FanQuery, []search.Assigned) ([]search.Slice, error) {
			asked = true
			return nil, nil
		}),
		Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2"}, nil },
		Corpus: func(context.Context) (int, error) { return search.FanOutFloor - 1, nil },
	}
	answer, err := fan.Search(t.Context(), search.FanQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if asked {
		t.Fatalf("a corpus of %d documents fanned out — below the floor the "+
			"round trip costs more than the scan it divides",
			search.FanOutFloor-1)
	}
	if answer.BucketsAnswered != search.SearchShards || answer.Partial() {
		t.Fatalf("the solo scan reported %d answered and %d missing, want every "+
			"bucket answered", answer.BucketsAnswered, answer.BucketsMissing)
	}
}

// AN UNREADABLE ROSTER STILL ANSWERS.
//
// Fleet membership is a coordination read, and a company must be able to
// search what this node already holds while coordination is slow.
func TestAnUnreadableRosterFallsBackToTheLocalScan(t *testing.T) {
	t.Parallel()
	fan := &search.FanOut{
		Self:   "n1",
		Local:  fixed{search.Slice{Node: "n1", Hits: []search.Scored{{Key: "page:A", Score: 1}}}},
		Peers:  peersFunc(func(context.Context, search.FanQuery, []search.Assigned) ([]search.Slice, error) { return nil, nil }),
		Roster: func(context.Context) ([]string, error) { return nil, errors.New("coordination is unreachable") },
		Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
	}
	answer, err := fan.Search(t.Context(), search.FanQuery{})
	if err != nil {
		t.Fatalf("an unreadable roster failed the search: %v", err)
	}
	if !slices.Equal(answer.Keys, []string{"page:A"}) {
		t.Fatalf("the local answer is %v", answer.Keys)
	}
	if answer.Partial() {
		t.Fatal("a solo scan covers every bucket and must not report a partial " +
			"answer — an operator chasing a phantom missing slice is worse than " +
			"no report at all")
	}
}

// A PEER'S DEADLINE DOES NOT BECOME THE SEARCH'S.
//
// The peer answers only once its call's context ends, and the case's own
// context outlives the search, so the search returning at all says the budget
// released it, and the peer's context ending at a deadline says which. No
// clock is read. Mutation: scatter on the search's context without the
// budget's deadline, and this case never ends.
func TestASlowPeerCostsItsBucketsAndNotTheAnswer(t *testing.T) {
	t.Parallel()
	// Written before the reply is sent down the coordinator's channel, and
	// read after the search has received it.
	var ended error
	fan := &search.FanOut{
		Self:  "n1",
		Local: fixed{search.Slice{Node: "n1", Hits: []search.Scored{{Key: "page:A", Score: 1}}}},
		Peers: peersFunc(func(ctx context.Context, _ search.FanQuery, _ []search.Assigned) ([]search.Slice, error) {
			<-ctx.Done()
			ended = ctx.Err()
			return nil, ended
		}),
		Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2"}, nil },
		Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
		Budget: 200 * time.Millisecond,
	}
	answer, err := fan.Search(t.Context(), search.FanQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(ended, context.DeadlineExceeded) {
		t.Fatalf("the peer that never answered was released by %v, not by its budget's "+
			"deadline", ended)
	}
	if !answer.Partial() || !slices.Equal(answer.Absent, []string{"n2"}) {
		t.Fatalf("a peer that timed out is reported as %v with %d buckets missing",
			answer.Absent, answer.BucketsMissing)
	}
	if !slices.Equal(answer.Keys, []string{"page:A"}) {
		t.Fatalf("the local half of a partial answer is %v", answer.Keys)
	}
}

// A PARTICIPANT STILL BUILDING ITS INDEX IS ABSENT, NOT SHORT.
//
// Every data node holds the whole corpus, but the LEXICAL INDEX over it is each
// node's own — built by that node's own walk, on its own schedule. So a node
// that joined a minute ago holds every document and can find none of them, and
// handed a bucket range it answers almost nothing. Counted as an answer, the
// coordinator reports complete coverage over a corpus it silently dropped a
// slice of, which is the one failure the whole coverage partition exists to
// make visible — and the sentence was only ever true for a participant that did
// not reply at all.
func TestAPeerStillBuildingItsIndexCostsItsBucketsRatherThanGoingUnnoticed(t *testing.T) {
	t.Parallel()
	fan := &search.FanOut{
		Self:  "n1",
		Local: fixed{search.Slice{Node: "n1", Hits: []search.Scored{{Key: "page:A", Score: 1}}}},
		Peers: peersFunc(func(context.Context, search.FanQuery, []search.Assigned) ([]search.Slice, error) {
			return []search.Slice{{Node: "n2", Building: true}}, nil
		}),
		Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2"}, nil },
		Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
	}
	answer, err := fan.Search(t.Context(), search.FanQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !answer.Partial() {
		t.Fatal("a peer that replied \"my index is still building\" was counted as " +
			"having covered its range, so the answer claims a corpus it never scanned")
	}
	if !slices.Equal(answer.Absent, []string{"n2"}) {
		t.Fatalf("absent = %v, want the building peer named so an operator "+
			"has somewhere to look", answer.Absent)
	}
	if answer.BucketsAnswered+answer.BucketsMissing != search.SearchShards {
		t.Fatalf("answered %d + missing %d does not partition %d buckets",
			answer.BucketsAnswered, answer.BucketsMissing, search.SearchShards)
	}
	// AND THE HALF THAT DID ANSWER STILL ANSWERS. A partial answer is a
	// worse answer, never a failed one.
	if !slices.Equal(answer.Keys, []string{"page:A"}) {
		t.Fatalf("the covered half of a partial answer is %v", answer.Keys)
	}
}

// AND THE COORDINATOR'S OWN RANGE IS NOT EXEMPT.
//
// A node that has just booted is the coordinator for its own searches, and the
// local slice is the one nobody would think to doubt: it comes back, it comes
// back fast, and it is short for exactly the reason a peer's would be.
func TestACoordinatorStillBuildingReportsItsOwnRangeMissing(t *testing.T) {
	t.Parallel()
	fan := &search.FanOut{
		Self:  "n1",
		Local: fixed{search.Slice{Node: "n1", Building: true}},
	}
	answer, err := fan.Search(t.Context(), search.FanQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if answer.BucketsMissing != search.SearchShards {
		t.Fatalf("a solo coordinator whose index is still building reported %d "+
			"of %d buckets missing — its empty answer reads as an empty corpus",
			answer.BucketsMissing, search.SearchShards)
	}
	if !slices.Equal(answer.Absent, []string{"n1"}) {
		t.Fatalf("absent = %v, want the coordinator itself named", answer.Absent)
	}
}

// --- fixtures -------------------------------------------------------------

// fixed is a scanner and a peer set that answers with one canned slice.
type fixed struct{ slice search.Slice }

func (f fixed) Scan(context.Context, search.FanQuery, search.Assignment) (search.Slice, error) {
	return f.slice, nil
}

func (f fixed) Scatter(context.Context, search.FanQuery, []search.Assigned) ([]search.Slice, error) {
	return []search.Slice{f.slice}, nil
}

// fixedMany answers with a canned set of peer slices.
type fixedMany []search.Slice

func (f fixedMany) Scatter(context.Context, search.FanQuery, []search.Assigned) ([]search.Slice, error) {
	return f, nil
}

// peersFunc adapts a function to the peer seam.
type peersFunc func(context.Context, search.FanQuery, []search.Assigned) ([]search.Slice, error)

func (p peersFunc) Scatter(ctx context.Context, q search.FanQuery, table []search.Assigned) ([]search.Slice, error) {
	return p(ctx, q, table)
}

// run drives one search over an explicit roster above the fan-out floor.
func run(t *testing.T, fan *search.FanOut, q search.FanQuery, nodes []string) search.Answer {
	t.Helper()
	fan.Roster = func(context.Context) ([]string, error) { return nodes, nil }
	fan.Corpus = func(context.Context) (int, error) { return search.FanOutFloor * 10, nil }
	answer, err := fan.Search(t.Context(), q)
	if err != nil {
		t.Fatalf("fan-out search: %v", err)
	}
	return answer
}

func keysOf(s []search.Scored) []string {
	out := make([]string, 0, len(s))
	for _, one := range s {
		out = append(out, one.Key)
	}
	return out
}

// A QUERY PAST THE BOUND IS REFUSED BEFORE ANYTHING RUNS — no scan, and no
// scatter to the peers — and one at the bound, or one carried there by
// whitespace a searcher never reads, is a search.
//
// The fan-out is the one path every native search of either kind takes, from
// whichever surface or peer it came, so a surface that forgot the rule cannot
// put a pasted thread in front of the ranker.
func TestAQueryPastTheBoundIsRefusedBeforeAnythingRuns(t *testing.T) {
	t.Parallel()
	local, asked := &countedScan{}, 0
	fan := &search.FanOut{Self: "n1", Local: local,
		Peers: peersFunc(func(context.Context, search.FanQuery, []search.Assigned) ([]search.Slice, error) {
			asked++
			return nil, nil
		}),
		Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2"}, nil },
		Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
	}

	long := strings.Repeat("z", knowledge.MaxQueryBytes+1)
	if _, err := fan.Search(t.Context(), search.FanQuery{Text: long}); !errors.Is(err, knowledge.ErrQueryTooLong) {
		t.Fatalf("a %d-byte query answered %v, want ErrQueryTooLong", len(long), err)
	}
	if scans := local.calls.Load(); scans != 0 || asked != 0 {
		t.Fatalf("a refused query still ran: %d scans, %d scatters", scans, asked)
	}

	for _, at := range []string{
		strings.Repeat("z", knowledge.MaxQueryBytes),
		"  \n" + strings.Repeat("z", knowledge.MaxQueryBytes) + "\t ",
	} {
		before := local.calls.Load()
		if _, err := fan.Search(t.Context(), search.FanQuery{Text: at}); err != nil {
			t.Fatalf("a query at the bound: %v", err)
		}
		if local.calls.Load() != before+1 {
			t.Fatal("a query at the bound was not scanned")
		}
	}
}

// AN ABSENT NODE MAKES THE ANSWER INCOMPLETE, BY NAME.
//
// The answer's coverage carries every participant, whether it answered, and why
// not, which is what a screen and a seat read to tell a short answer from a
// short corpus.
func TestAnAbsentNodeMakesCoverageIncompleteByName(t *testing.T) {
	t.Parallel()
	hit := []search.Scored{{Key: "page:A", Score: 1}}
	fan := &search.FanOut{Self: "n1", Local: fixed{search.Slice{Hits: hit}},
		Peers: fixedMany{{Node: "n2", Building: true}}}
	cov := run(t, fan, search.FanQuery{Text: "rollback"}, []string{"n1", "n2", "n3"}).Coverage()
	if cov.Complete || cov.BucketsMissing != 42 {
		t.Fatalf("coverage = %+v, want incomplete with n2's and n3's 42 buckets", cov)
	}
	want := map[string]bool{"n1": true, "n2": false, "n3": false}
	if len(cov.Nodes) != 3 {
		t.Fatalf("coverage names %d nodes, want every participant", len(cov.Nodes))
	}
	for _, node := range cov.Nodes {
		if node.Answered != want[node.ID] {
			t.Errorf("node %s answered=%v", node.ID, node.Answered)
		}
		if !node.Answered && node.Error == "" {
			t.Errorf("node %s did not answer and says nothing about why", node.ID)
		}
	}
	if cov.Nodes[1].Error == cov.Nodes[2].Error {
		t.Errorf("a building index and a silent node read the same: %q", cov.Nodes[1].Error)
	}

	whole := run(t, &search.FanOut{Self: "n1", Local: fixed{search.Slice{Hits: hit}},
		Peers: fixed{search.Slice{Node: "n2"}}}, search.FanQuery{Text: "x"},
		[]string{"n1", "n2"}).Coverage()
	if !whole.Complete || whole.BucketsMissing != 0 {
		t.Errorf("a fully answered search reports %+v", whole)
	}
}

// A FLEET LARGER THAN THE BUCKET COUNT STILL INCLUDES THE COORDINATOR.
//
// 64 buckets cannot be divided 100 ways, so the surplus nodes are not
// participants. Which ones are dropped is arbitrary; that the ASKING node is
// never among them is not — a coordinator with no row in its own table falls
// back to an unbounded assignment, scans every bucket, and merges its whole
// corpus against the peers' slices of the same corpus.
func TestACoordinatorKeepsItsSeatInAnOversizedFleet(t *testing.T) {
	t.Parallel()
	nodes := make([]string, 0, 100)
	for i := range 100 {
		nodes = append(nodes, fmt.Sprintf("node-%03d", i))
	}
	// The LAST node by sorted id is the one Divide would drop first.
	self := nodes[len(nodes)-1]

	var table []search.Assigned
	fan := &search.FanOut{
		Self:  self,
		Local: fixed{search.Slice{Node: self}},
		Peers: peersFunc(func(_ context.Context, _ search.FanQuery, t []search.Assigned) ([]search.Slice, error) {
			table = t
			return nil, nil
		}),
		Roster: func(context.Context) ([]string, error) { return nodes, nil },
		Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
	}
	answer, err := fan.Search(t.Context(), search.FanQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(table) != search.SearchShards-1 {
		t.Fatalf("the coordinator handed out %d peer assignments over %d "+
			"buckets", len(table), search.SearchShards)
	}
	for _, a := range table {
		if a.Node == self {
			t.Fatal("the coordinator is in its own peer table, so it would " +
				"scan its assignment twice")
		}
		if a.Shards.Width() != 1 {
			t.Fatalf("%s holds %d buckets in a fleet of %d over %d",
				a.Node, a.Shards.Width(), search.SearchShards, search.SearchShards)
		}
	}
	// The coordinator answered one bucket, and the other 63 are missing
	// because this fixture's peers never reply.
	if answer.BucketsAnswered != 1 {
		t.Fatalf("the coordinator reports %d buckets answered, want its own 1 "+
			"— an unbounded assignment would claim all %d",
			answer.BucketsAnswered, search.SearchShards)
	}
	if answer.BucketsAnswered+answer.BucketsMissing != search.SearchShards {
		t.Fatalf("%d answered and %d missing is not %d",
			answer.BucketsAnswered, answer.BucketsMissing, search.SearchShards)
	}
}

// THE LOCAL SCAN AND THE SCATTER RUN INSIDE ONE WINDOW.
//
// If the peers were asked after the local scan finished, a fan-out would cost
// the local scan PLUS the round trip and every peer's scan in turn, slower than
// not fanning out at all, while every ranking assertion here still passed.
// HELD BY A RENDEZVOUS, not a stopwatch: the local scan answers only once the
// peers are asked, and the peers only once the local scan has begun, each
// waiting on the case's context, so a coordinator running them one after the
// other never ends and fails at the test's timeout, whatever the runner's
// load. Mutation: scan locally before starting the scatter, or wait on the
// scatter before scanning, and this case never ends.
func TestTheLocalScanRunsWhileThePeersAreAnswering(t *testing.T) {
	t.Parallel()
	caseCtx := t.Context()
	scanning, asked := make(chan struct{}), make(chan struct{})
	fan := &search.FanOut{
		Self: "n1",
		Local: meetingScan{began: scanning, meet: asked, slice: search.Slice{
			Node: "n1", Hits: []search.Scored{{Key: "page:A", Score: 1}},
		}},
		// ON THE CASE'S CONTEXT, not the scatter's: its budget is a deadline,
		// which would make the local scan's start a race against the clock.
		Peers: peersFunc(func(_ context.Context, _ search.FanQuery, table []search.Assigned) ([]search.Slice, error) {
			close(asked)
			select {
			case <-scanning:
			case <-caseCtx.Done():
				return nil, caseCtx.Err()
			}
			out := make([]search.Slice, 0, len(table))
			for _, a := range table {
				out = append(out, search.Slice{
					Node: a.Node, Shards: a.Shards,
					Hits: []search.Scored{{Key: "page:" + a.Node, Score: 0.5}},
				})
			}
			return out, nil
		}),
		Roster: func(context.Context) ([]string, error) { return []string{"n1", "n2"}, nil },
		Corpus: func(context.Context) (int, error) { return search.FanOutFloor * 10, nil },
	}

	answer, err := fan.Search(caseCtx, search.FanQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Partial() {
		t.Fatalf("both halves answered and %d buckets are missing",
			answer.BucketsMissing)
	}
	if !slices.Contains(answer.Keys, "page:A") || !slices.Contains(answer.Keys, "page:n2") {
		t.Fatalf("the answer is %v, want both the local and the peer's hit", answer.Keys)
	}
}

// meetingScan closes began as its scan starts and answers once meet is
// closed, or fails when its context ends first.
type meetingScan struct {
	began, meet chan struct{}
	slice       search.Slice
}

func (s meetingScan) Scan(ctx context.Context, _ search.FanQuery, _ search.Assignment) (search.Slice, error) {
	close(s.began)
	select {
	case <-s.meet:
		return s.slice, nil
	case <-ctx.Done():
		return search.Slice{}, ctx.Err()
	}
}
