package search

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/knowledge"
)

// THE SEARCH FAN-OUT: how a company's corpus scan is divided across the nodes
// that already hold it, and what an answer says when part of it did not come back.
//
// Every DATA node holds the WHOLE corpus; a node without `data` holds none and
// is never in the roster (it asks a data node, which coordinates). So a fan-out
// divides CPU, never data: each participant scans a range of [SearchShards]
// buckets and the union is one scan done N ways. A node that does not answer
// costs a slice of RELEVANCE, and the coordinator could have answered alone,
// which is why an unanswered assignment must be NAMED: a quietly short answer
// looks like a quietly short corpus.

// The merge is BY SCORE, never by rank: over one ranker across DISJOINT slices a
// rank says how a document stands in its slice, so rank 1 on a weak slice would
// tie with rank 1 on a strong one. So each participant returns its top
// [SliceDepth] WITH SCORES and the coordinator merges them by score,
// byte-identical to the single-scan path when every assignment answers. BM25's
// scores are comparable because every data node holds the whole corpus: THE SCAN
// IS BUCKET-LIMITED; THE STATISTICS ARE GLOBAL.

// Scored is one document, by the index's own key, and the BM25 score it was
// ranked on. Higher is better.
type Scored struct {
	Key   string
	Score float64
}

// byScore orders the better of two first, and of two as good the lower key: a
// search that answered the same query over the same data in two orders would look
// broken long before anyone suspected the ranking.
func byScore(a, b Scored) int {
	return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.Key, b.Key))
}

// Assigned is one participant and the bucket range it was given.
type Assigned struct {
	Node   string
	Shards Assignment
}

// SliceDepth is how many documents each participant returns, and how many an
// answer names: ONE HUNDRED, twice the most hits any search may be asked for
// (worklet.MaxSearchLimit, 50). A caller walks the answer past what it cannot
// show (a document removed since it was indexed, a tool skill's page), so the
// fifty beyond the largest answer are what those may take before one costs it a
// place.
const SliceDepth = 100

// Slice is one participant's answer: its top-[SliceDepth], WITH SCORES.
//
// The scores are what make the merge exact. A participant returning ranks
// would force the coordinator to merge ranks across slices, which is the
// failure this whole file is arranged against.
type Slice struct {
	// Node and Shards say WHOSE answer this is and for WHICH buckets.
	// Carried in the answer rather than tracked by the caller because a
	// scatter has no roster: the transport cannot say who replied, so the
	// payload must.
	Node   string
	Shards Assignment

	Hits []Scored

	// Building says this participant's INDEX has not completed a lap over the
	// sources this query named, so it did not cover its range and the
	// coordinator must count its buckets MISSING.
	//
	// Every data node holds the whole corpus, but the index is each node's
	// OWN, built on its own schedule, so a node that joined a minute ago can
	// find nothing in it. Its empty answer looked like a range with nothing in
	// it, so coverage was reported COMPLETE over a silently dropped slice.
	// The zero value is "ready".
	Building bool

	// OutOfService says this participant's copy of what this query reads is
	// OUT OF SERVICE — wrong rather than behind (ADR-0079) — so it scanned
	// nothing and the coordinator counts its buckets MISSING, never merges
	// an answer from rows the node has stopped serving. The zero value is a
	// copy in service.
	OutOfService bool
}

// FanQuery is what every participant is asked.
type FanQuery struct {
	Text       string
	Containers []string
	Sources    []string
}

// Scanner answers one bucket range out of the corpus this process holds.
//
// The interface is declared here, by the coordinator that calls it, and kept
// to the one method it needs: this node's own scan and a peer reached over the
// broker are the same question asked two ways.
type Scanner interface {
	Scan(ctx context.Context, q FanQuery, shards Assignment) (Slice, error)
}

// Peers scatters one query's assignment table across the fleet and returns
// the answers that arrived.
//
// ONE CALL FOR THE WHOLE TABLE rather than one per participant, because that
// is what the transport underneath is: a single scattered request that every
// node receives and only the named ones answer. Fewer answers than assignments
// is the ORDINARY outcome and never an error — a node that is slow, restarting
// or gone is exactly what the partial answer exists to report.
type Peers interface {
	Scatter(ctx context.Context, q FanQuery, table []Assigned) ([]Slice, error)
}

// ScanBudget is what one search may cost: ONE SECOND, past which a person
// typing into a box takes it for broken. Over 10 000 documents the costliest
// search measured, five words of which one is in half the documents, takes
// 123 ms at the 95th percentile alone and 627 beside seven others, on two cores
// (BenchmarkLexicalSearchUnderLoad). It is what `search_slow` is judged by and
// how long a coordinator waits for its peers.
const ScanBudget = time.Second

// FanOutFloor is the corpus size below which a search does not fan out.
//
// TEN THOUSAND DOCUMENTS, where the costliest search crosses the tenth of a
// second a person feels as instant (BenchmarkLexicalSearchUnderLoad): 123 ms on
// one node and 67 for a third of the buckets, against ≈ 1 ms for a LAN round
// trip. Not lower: under it every search is that quick on one node, and a
// fan-out puts work on every data node and lets a slow one leave a hole in the
// answer. A FLOOR, not a switch: 200 pages should not pay a hop per keystroke,
// nor a million scan on one core.
const FanOutFloor = 10_000

// FanOut is the coordinator.
//
// THE LOCAL SCAN IS NOT A PARTICIPANT LIKE THE OTHERS. This node takes an
// assignment and runs it directly, never through the broker: a search that
// answered nothing because the broker hiccupped would be a fleet-wide outage
// of a read every data node could serve alone. A node its own last scan said
// cannot cover a shape is given no range for it ([FanOut.plan]), and it may
// have recovered since — so whatever range the others then leave uncovered, it
// scans in their place before it merges ([FanOut.standIn]): a broker failure
// never empties a search this node could answer.
type FanOut struct {
	// Self is this node's id, which is its name in the assignment table.
	Self string

	// Local is this node's own scan. Required.
	Local Scanner

	// Peers reaches the rest of the fleet. NIL IS A LEGAL DEPLOYMENT and
	// the common one — a single node, an embedded engine, every test — and
	// it means the local scan takes every bucket.
	Peers Peers

	// Roster answers which nodes are live, this one included. Nil, or an
	// error, degrades to the local scan alone rather than failing the
	// search: a coordination store that cannot be reached must not stop a
	// company searching what this node already holds.
	Roster func(ctx context.Context) ([]string, error)

	// Corpus reports how many documents this node holds, for the
	// [FanOutFloor] decision. Nil never fans out.
	Corpus func(ctx context.Context) (int, error)

	// Budget bounds the wait for the peers' assignments. Zero takes
	// [ScanBudget], which is what one search may cost.
	Budget time.Duration

	// Report is told what every answer covered and what it cost.
	//
	// A HOOK RATHER THAN A METRICS DEPENDENCY, so this package does not
	// import the recorder to say one sentence. It is what lets
	// `search_scoped` and `search_slow` fire at all: the first is a fraction
	// of the answers and the second a percentile of their cost, and an input
	// nobody records is an alarm that is permanently silent and looks exactly
	// like a system with nothing wrong.
	Report func(Answer, time.Duration)

	// Enter is called when a search BEGINS, and the function it returns
	// when that search ends.
	//
	// A SECOND SEAM RATHER THAN A FIELD ON THE REPORT, because the two
	// answer different questions and only one of them can be answered at
	// the end. [FanOut.Report] says what an answer covered and what it
	// cost, which is knowable once. How many scans are IN FLIGHT is a
	// LEVEL, and a level has to be sampled while they are running: eight
	// at once cost several times one alone. Nil counts nothing.
	Enter func() func()

	// passed is every node — this one included — that recently answered
	// that it could not cover a range: see [FanOut.plan]. The zero value
	// remembers nobody.
	passed passedOver

	// now is the clock the passes are timed by; nil is the wall clock.
	now func() time.Time
}

// passOverFor is how long a node that covered nothing (its copy of what the
// query reads out of service, or its index on its first lap) is given no range
// for queries of the same sources ([FanOut.plan]). The coordinator's own scan is
// passed over too.
//
// THIRTY SECONDS. Too long costs only PARALLELISM: a recovered node sits idle
// while the answer stays complete, since every node holds the whole corpus. Too
// short costs COVERAGE: each lapse spends one search re-learning the state,
// answered over part of the corpus. The states last (an eviction lift, a
// snapshot, an upgrade, a first lap of minutes), so the window is a presence
// lease's life, as the estate router's: at most one slice lost per half minute.
const passOverFor = 30 * time.Second

// passedOver is a coordinator's memory of the nodes — itself included — it
// gives no range, each until when, by why ([passKey]).
type passedOver struct {
	mu    sync.Mutex
	until map[passKey]time.Time
}

// passKey is one node and the sources of a query it could not cover
// ([sourcesKey]), since a copy out of service and an index still building are
// both PER SOURCE.
type passKey struct{ node, sources string }

// sourcesKey is the sources q names as a pass is keyed by them: sorted, and
// empty for every source.
func sourcesKey(q FanQuery) string {
	return strings.Join(slices.Sorted(slices.Values(q.Sources)), ",")
}

// clock is now, from [FanOut.now] or the wall clock.
func (f *FanOut) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

// passes reports whether node is passed over for q at now.
func (p *passedOver) passes(node string, q FanQuery, now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := passKey{node: node, sources: sourcesKey(q)}
	until, held := p.until[key]
	switch {
	case !held:
	case now.Before(until):
		return true
	default:
		delete(p.until, key)
	}
	return false
}

// remember records what the slices answering q said they could not do, at
// now — the coordinator's own slice exactly as a peer's.
func (p *passedOver) remember(q FanQuery, answers []Slice, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range answers {
		if !a.OutOfService && !a.Building {
			continue
		}
		if p.until == nil {
			p.until = map[passKey]time.Time{}
		}
		key := passKey{node: a.Node, sources: sourcesKey(q)}
		if _, held := p.until[key]; !held {
			log.Debug("search_participant_passed_over", "node", a.Node,
				"sources", key.sources, "reason", passReason(a),
				"detail", "its range goes to the other participants for "+
					passOverFor.String()+", so searches stay complete; it is "+
					"asked again after that")
		}
		p.until[key] = now.Add(passOverFor)
	}
}

// passReason is why a node is passed over, for the line that says so.
func passReason(a Slice) string {
	if a.OutOfService {
		return "its copy of what the search reads is out of service"
	}
	return "its search index is still building its first pass"
}

// Answer is one search's ranking and what it is missing.
type Answer struct {
	// Keys are the documents found, best first, at most [SliceDepth] of
	// them, by the index's own key ([Indexer.Hydrate] reads them back).
	//
	// NOT CUT TO A CALLER'S LIMIT: the index is behind the rows, so a key may
	// name a document removed since, and a knowledge search never shows the
	// tool-skills container. A list cut first came up short whenever its
	// leaders held such a key, so the caller walks this one past what it
	// cannot show, and a hidden document costs that document, never a place.
	Keys []string

	// BucketsAnswered and BucketsMissing partition [SearchShards]. A
	// caller renders "answered over 42 of 64 buckets" from these, which is
	// the honest sentence: the answers were complete for what was searched
	// and silent about what was not.
	BucketsAnswered int
	BucketsMissing  int

	// Absent names the nodes whose assignment went UNSCANNED — exactly
	// the ones [Answer.BucketsMissing] counts — so an operator has
	// somewhere to look. Sorted, for a stable log line.
	//
	// Three ways in, and they read the same to a caller because the corpus
	// lost the same slice either way: a participant that never replied,
	// one that replied saying its index is still building (see
	// [Slice.Building]), and one that replied saying its copy of what the
	// query reads is out of service (see [Slice.OutOfService]). A
	// participant whose range the coordinator scanned in its place
	// ([FanOut.standIn]) is not absent — nothing of the corpus was lost —
	// and [Answer.Nodes] says it did not answer.
	Absent []string

	// Nodes is every participant in the assignment table — and the
	// coordinator, where it scanned a range in a participant's place —
	// sorted by id, and whether each answered — the per-node half of
	// [Answer.Coverage].
	Nodes []knowledge.NodeCoverage
}

// Partial reports whether part of the corpus went unscanned.
func (a Answer) Partial() bool { return a.BucketsMissing > 0 }

// Coverage is this answer's division as every fleet answer reports one.
func (a Answer) Coverage() knowledge.Coverage {
	nodes := a.Nodes
	if nodes == nil {
		nodes = []knowledge.NodeCoverage{}
	}
	return knowledge.Coverage{
		Nodes:          nodes,
		Complete:       !a.Partial(),
		BucketsMissing: a.BucketsMissing,
	}
}

// Search runs one query across the fleet and merges what comes back.
//
// A QUERY PAST [knowledge.MaxQueryBytes] IS REFUSED before anything runs.
// Every surface refuses one first, in its own words for its own reader; this
// is where the rule meets the one path every native search of either kind
// takes — whichever node, surface or peer it came from — so no text past it
// is ranked or scattered to the peers.
func (f *FanOut) Search(ctx context.Context, q FanQuery) (Answer, error) {
	if err := knowledge.CheckQuery(q.Text); err != nil {
		return Answer{}, fmt.Errorf("search: %w", err)
	}
	started := time.Now()
	if f.Enter != nil {
		// BEFORE THE PLAN, because the plan is a coordination read and
		// a search waiting on one is a search this node is running.
		defer f.Enter()()
	}
	table, err := f.plan(ctx, q)
	if err != nil {
		return Answer{}, err
	}

	// WHETHER THIS NODE SCANS IS TRACKED, never read off the assignment:
	// a table that gives this node no range has no entry for it, and the
	// zero [Assignment] an absent entry would leave behind means EVERY
	// bucket — a scan merged over every peer's range.
	var mine Assignment
	scansHere := false
	peers := make([]Assigned, 0, len(table))
	for _, a := range table {
		if a.Node == f.Self {
			mine, scansHere = a.Shards, true
			continue
		}
		peers = append(peers, a)
	}

	// THE PEERS ARE ASKED FIRST AND WAITED ON LAST, so the local scan runs
	// inside the same window rather than after it. Asked afterwards, a
	// fan-out would cost the local scan PLUS the round trip and be slower
	// than not fanning out at all.
	type scattered struct {
		slices []Slice
		err    error
	}
	var replies chan scattered
	if len(peers) > 0 && f.Peers != nil {
		replies = make(chan scattered, 1)
		budget := cmp.Or(f.Budget, ScanBudget)
		go func() {
			deadline, done := context.WithTimeout(ctx, budget)
			defer done()
			// THIS ERR MUST BE THE GOROUTINE'S OWN. Assigning the
			// outer one would race the local scan below, which
			// writes it while this is in flight; the reply travels
			// down the channel instead, which is the handoff.
			//nolint:govet // shadow: deliberate; see the paragraph above.
			out, err := f.Peers.Scatter(deadline, q, peers)
			replies <- scattered{out, err}
		}()
	}

	answers := make([]Slice, 0, len(table))
	if scansHere {
		local, err := f.Local.Scan(ctx, q, mine)
		if err != nil {
			// THE LOCAL SCAN IS THE ONE FAILURE THAT IS AN ERROR. Every
			// other participant's silence is a partial answer; this one
			// is the store under the caller's own feet.
			return Answer{}, err
		}
		local.Node, local.Shards = f.Self, mine
		answers = append(answers, local)
	}
	var scatterErr error
	if replies != nil {
		got := <-replies
		if got.err == nil {
			answers = append(answers, got.slices...)
		} else {
			scatterErr = got.err
		}
	}
	settled := settle(answers, table)
	var stood standIns
	if !scansHere {
		var err error
		if stood, err = f.standIn(ctx, q, settled.gaps(table)); err != nil {
			return Answer{}, err
		}
	}
	// EVERY SLICE THIS SEARCH HOLDS, its own included — the ones it scanned
	// in a participant's place too: a coordinator that cannot cover a shape
	// is given none of it for a while, as a peer is.
	f.passed.remember(q, append(answers, stood.slices...), f.clock())
	answer := mergeSlices(settled, stood, table, scatterErr)
	if f.Report != nil {
		f.Report(answer, time.Since(started))
	}
	return answer, nil
}

// plan decides who participates in q and which buckets each one takes.
//
// A node that said it could not cover a range (its copy of what q reads out of
// service, its index on its first lap) is passed over for [passOverFor] for
// queries of the same sources, and its buckets divided among the rest, so the
// next search is complete. THE COORDINATOR IS PASSED OVER BY ITS OWN SCAN as a
// peer is by its reply, since routing does not look at what else a scan needs.
// AND IT STILL STANDS IN: it holds the whole corpus, so a range the others leave
// uncovered it scans before merging ([FanOut.standIn]).
// WHEN NOBODY IS LEFT, EVERYBODY IS ASKED, so replies refresh what is known;
// solo would ask only the one node known not to cover.
func (f *FanOut) plan(ctx context.Context, q FanQuery) ([]Assigned, error) {
	solo := []Assigned{{Node: f.Self, Shards: Everything()}}
	if f.Peers == nil || f.Roster == nil || f.Corpus == nil {
		return solo, nil
	}
	held, err := f.Corpus(ctx)
	if err != nil {
		return nil, err
	}
	if held < FanOutFloor {
		return solo, nil
	}
	nodes, err := f.Roster(ctx)
	if err != nil {
		// A ROSTER THAT CANNOT BE READ IS NOT A SEARCH THAT FAILS. The
		// fleet's membership is a coordination read, and a company must
		// still be able to search what this node holds when
		// coordination is slow.
		//nolint:nilerr // Solo IS the answer here: this node holds the whole
		// corpus, so an unreadable roster costs parallelism and nothing else.
		return solo, nil
	}
	// THIS NODE IS ALWAYS IN THE ROSTER, whatever presence says. A roster
	// that has not yet seen this node's own lease would otherwise hand
	// every bucket to peers and make a local read depend on the network.
	nodes = slices.Compact(slices.Sorted(slices.Values(append(nodes, f.Self))))
	now := f.clock()
	participants := slices.DeleteFunc(slices.Clone(nodes), func(node string) bool {
		return f.passed.passes(node, q, now)
	})
	if len(participants) == 0 {
		participants = nodes
	}
	if len(participants) == 1 && participants[0] == f.Self {
		return solo, nil
	}
	if len(participants) > SearchShards && slices.Contains(participants, f.Self) {
		// THIS NODE KEEPS ITS SEAT when the fleet is larger than the
		// bucket count and it is a participant at all. [Divide] drops
		// the surplus by sorted id, and a coordinator that dropped
		// ITSELF would lose the one scan that needs no broker. The
		// table is this coordinator's own plan and travels with the
		// request, so two coordinators picking different sixty-four are
		// not in conflict.
		keep := make([]string, 0, SearchShards)
		keep = append(keep, f.Self)
		for _, node := range participants {
			if len(keep) == SearchShards {
				break
			}
			if node != f.Self {
				keep = append(keep, node)
			}
		}
		participants = keep
	}
	// One participant that is a PEER takes every bucket as an explicit
	// range ([Divide]), never the zero [Assignment].
	return Divide(participants), nil
}

// Divide splits [SearchShards] into one contiguous range per node.
//
// SORTED BY NODE ID and remainder-first, so every node in the fleet computes
// the same table from the same roster with nothing to agree on. A coordinator
// that asked for a plan would need one more thing to be up.
func Divide(nodes []string) []Assigned {
	if len(nodes) == 0 {
		return nil
	}
	ordered := slices.Clone(nodes)
	slices.Sort(ordered)
	if len(ordered) > SearchShards {
		// A FLEET LARGER THAN THE BUCKET COUNT CANNOT DIVIDE FURTHER,
		// so the surplus nodes are not participants — and dropping them
		// is the only safe answer rather than a tidy one. An empty range
		// is [Assignment]'s zero value, which means EVERY bucket: a node
		// handed one would scan the whole corpus, its documents would be
		// merged against every other node's, and the coverage arithmetic
		// would report more buckets than the corpus has.
		//
		// The first [SearchShards] by sorted id take one bucket each,
		// which every node computes identically from the same roster.
		ordered = ordered[:SearchShards]
	}

	base, extra := SearchShards/len(ordered), SearchShards%len(ordered)
	out := make([]Assigned, 0, len(ordered))
	at := 0
	for i, node := range ordered {
		width := base
		if i < extra {
			// THE REMAINDER GOES TO THE FIRST FEW rather than to the
			// last one: 64 over 3 is 22, 21, 21 and never 21, 21, 22
			// plus a leftover. A range nobody holds is a range no
			// answer covers.
			width++
		}
		out = append(out, Assigned{Node: node, Shards: Assignment{From: at, To: at + width}})
		at += width
	}
	return out
}

// standIns is what a coordinator that gave itself no range scanned in the
// place of the participants that left theirs uncovered: by is its id, and
// slices its scans, each over the range its Shards name.
type standIns struct {
	by     string
	slices []Slice
}

// covering is the stand-in scan that covered the whole of r, if one did — a
// scan that answered it covered nothing ([Slice.Building],
// [Slice.OutOfService]) covers no range.
func (in standIns) covering(r Assignment) (Slice, bool) {
	for _, s := range in.slices {
		if !s.Building && !s.OutOfService && s.Shards.From <= r.From && r.To <= s.Shards.To {
			return s, true
		}
	}
	return Slice{}, false
}

// refusal is why the coordinator could not scan r in its participant's place,
// or "" where it covered it or never tried.
func (in standIns) refusal(r Assignment) string {
	for _, s := range in.slices {
		if (s.Building || s.OutOfService) && s.Shards.From <= r.From && r.To <= s.Shards.To {
			return in.by + " could not scan it in its place: " + uncoveredReason(s)
		}
	}
	return ""
}

// standIn scans, in their participants' place, every range gaps names — the
// ranges no participant covered, as one scan per run of adjacent ones.
//
// ONLY FOR A COORDINATOR THAT GAVE ITSELF NO RANGE ([FanOut.plan]), which is
// otherwise a search that answers nothing when the broker does not: a
// coordinator that scanned its own range already answers that one, and the
// rest is the partial answer naming who did not cover theirs. A scan that
// answers it covered nothing — this node's copy is out of service, its index
// still building — is said beside the range it could not cover, and a scan
// that FAILS is the store under the caller's feet, as the coordinator's own
// scan failing is.
func (f *FanOut) standIn(ctx context.Context, q FanQuery, gaps []Assignment) (standIns, error) {
	in := standIns{by: f.Self}
	for _, gap := range gaps {
		scanned, err := f.Local.Scan(ctx, q, gap)
		if err != nil {
			return standIns{}, err
		}
		scanned.Node, scanned.Shards = f.Self, gap
		in.slices = append(in.slices, scanned)
	}
	return in, nil
}

// settledTable is which participants of a table covered their range: the
// slice each one that did answered with, and why each that replied covering
// nothing did not.
//
// THE ONE PLACE A REPLY IS JUDGED, so the coordinator's stand-in and the
// merge agree on which ranges went uncovered.
type settledTable struct {
	covered   map[string]Slice
	uncovered map[string]string
}

// settle judges the answers against the table.
//
// A slice from a node the table does not name is DROPPED WHOLE — its range
// overlaps somebody's, so its documents would be merged against themselves
// and ranked above where they belong — and so is a second answer from one
// node. A reply that says it covered nothing is not an answer: counting it
// would put its participant's buckets among the answered on the strength of a
// reply stating the opposite, which is the silent short answer the whole
// partition exists to make visible.
func settle(answers []Slice, table []Assigned) settledTable {
	assigned := make(map[string]bool, len(table))
	for _, a := range table {
		assigned[a.Node] = true
	}
	out := settledTable{covered: map[string]Slice{}, uncovered: map[string]string{}}
	for _, a := range answers {
		if _, seen := out.covered[a.Node]; !assigned[a.Node] || seen {
			continue
		}
		if a.Building || a.OutOfService {
			out.uncovered[a.Node] = uncoveredReason(a)
			continue
		}
		out.covered[a.Node] = a
	}
	return out
}

// gaps is every range of table no participant covered, in bucket order, with
// adjacent ranges joined into one.
func (t settledTable) gaps(table []Assigned) []Assignment {
	var out []Assignment
	for _, a := range slices.SortedFunc(slices.Values(table), func(x, y Assigned) int {
		return cmp.Compare(x.Shards.From, y.Shards.From)
	}) {
		if _, covered := t.covered[a.Node]; covered {
			continue
		}
		if n := len(out); n > 0 && out[n-1].To == a.Shards.From {
			out[n-1].To = a.Shards.To
			continue
		}
		out = append(out, a.Shards)
	}
	return out
}

// mergeSlices merges the answers by score into one ranking.
//
// THE COVERAGE IS COUNTED FROM THE TABLE, never from the answers: a peer's
// stale table must not inflate the coverage of a search that missed a third of
// the corpus; which participants covered their range is [settle]'s judgement. A
// reply that covered nothing never reaches the merge, so no range is both
// scanned and unscanned. scatterErr is why the peers could not be asked, and
// becomes each unanswered peer's own reason. A RANGE SCANNED IN ITS
// PARTICIPANT'S PLACE ([FanOut.standIn]) counts and merges while that
// participant is still named as not having answered.
func mergeSlices(settled settledTable, stood standIns, table []Assigned, scatterErr error) Answer {
	hits := make([][]Scored, 0, len(table)+len(stood.slices))
	out := Answer{}
	out.Nodes = make([]knowledge.NodeCoverage, 0, len(table)+1)
	stoodIn := false
	for _, a := range table {
		if covered, ok := settled.covered[a.Node]; ok {
			hits = append(hits, covered.Hits)
			out.BucketsAnswered += a.Shards.Width()
			out.Nodes = append(out.Nodes, knowledge.NodeCoverage{ID: a.Node, Answered: true})
			continue
		}
		why := absentReason(settled.uncovered[a.Node], scatterErr)
		if _, ok := stood.covering(a.Shards); ok {
			stoodIn = true
			out.BucketsAnswered += a.Shards.Width()
			out.Nodes = append(out.Nodes, knowledge.NodeCoverage{ID: a.Node,
				Error: why + "; " + stood.by + " scanned its range in its place"})
			continue
		}
		if refused := stood.refusal(a.Shards); refused != "" {
			why += "; " + refused
		}
		out.BucketsMissing += a.Shards.Width()
		out.Absent = append(out.Absent, a.Node)
		out.Nodes = append(out.Nodes, knowledge.NodeCoverage{ID: a.Node, Error: why})
	}
	if stoodIn {
		for _, scanned := range stood.slices {
			if !scanned.Building && !scanned.OutOfService {
				hits = append(hits, scanned.Hits)
			}
		}
		out.Nodes = append(out.Nodes, knowledge.NodeCoverage{ID: stood.by, Answered: true})
	}
	slices.Sort(out.Absent)
	slices.SortFunc(out.Nodes, func(a, b knowledge.NodeCoverage) int {
		return cmp.Compare(a.ID, b.ID)
	})

	for _, hit := range MergeByScore(hits, SliceDepth) {
		out.Keys = append(out.Keys, hit.Key)
	}
	return out
}

// uncoveredReason is why a participant that replied covered none of its range,
// in words an operator can act on — what the reply itself said.
func uncoveredReason(a Slice) string {
	if a.OutOfService {
		return "its copy of what this search reads is out of service — wrong " +
			"rather than behind — so it covered none of its range"
	}
	return "its search index is still building its first pass, so it " +
		"covered none of its range"
}

// absentReason is why one participant's range went unscanned, in words an
// operator can act on: the reason its own reply gave where it replied
// covering nothing, and otherwise why no reply counted.
func absentReason(uncovered string, scatterErr error) string {
	switch {
	case uncovered != "":
		return uncovered
	case scatterErr != nil:
		return "the fleet could not be asked: " + scatterErr.Error()
	}
	return "no answer arrived inside the search budget"
}

// MergeByScore merges per-slice candidate lists into one global list.
//
// Taking depth per slice is EXACT: the slices are disjoint, and a document
// outside its slice's top-N has N better ones in that slice alone, so the
// global top-N lies in the union of the per-slice top-N ([SliceDepth] is
// sufficient, not a sample). TIES BREAK ON THE KEY, ascending, because a merge
// across concurrent answerers has no arrival order worth preserving.
func MergeByScore(lists [][]Scored, depth int) []Scored {
	merged := make([]Scored, 0, depth*max(len(lists), 1))
	for _, list := range lists {
		merged = append(merged, list...)
	}
	slices.SortStableFunc(merged, byScore)
	if depth > 0 && len(merged) > depth {
		merged = merged[:depth]
	}
	return merged
}
