package statelog

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/words"
)

// VoidedBy is what the log holds and nobody applies any more once somebody goes on past the nodes that wrote it. Uncounted is
// that the time was up before the count was through, so that Records may lack any of them. Lost is what goes with those nodes of what
// the log LOST ([ReanchorInputs.lostWith]), told of an eviction alone, and nil where that couldn't be read.
type VoidedBy struct {
	SkippedRecords
	Uncounted bool
	Lost      []GoesToo
}

// all is how many there are, by nodes that are evicted or not, and the newest.
func (v VoidedBy) all() (int, *TailRecord) {
	return v.Records + v.Evicted, newerOf(v.Newest, v.NewestEvicted)
}

// writers is who wrote them, evicted or not.
func (v VoidedBy) writers() []string { return eachOnce(v.Writers, v.EvictedWriters) }

// none is whether nothing is lost, as far as that was counted.
func (v VoidedBy) none() bool { n, _ := v.all(); return n == 0 && !v.Uncounted && len(v.Lost) == 0 }

// said names those that the log holds, for a sentence. NEVER NOTHING where the count isn't through: the operator evicts on it.
func (v VoidedBy) said() string {
	n, newest := v.all()
	if n == 0 {
		return "some of what the log holds, which isn't counted yet"
	}
	count := words.Count(n, "record", "records")
	if v.AtLeast || v.Uncounted {
		count = "at least " + count
	}
	return fmt.Sprintf("%s that the log holds, by %s in later generations, up to record %d", count, words.And(v.writers()), newest.Seq)
}

// Evicting is log as it answers once nodes are evicted after everything on it. What an eviction will cost is read and counted over
// it AS THE VERB ITSELF DOES AFTERWARDS: a second rule that guesses what that will do is wrong wherever it guesses otherwise.
func Evicting(log StandingLog, nodes []string) StandingLog {
	return evictingLog{StandingLog: log, nodes: nodes}
}

type evictingLog struct {
	StandingLog
	nodes []string
}

// evicting is whether node is taken as evicted there.
func (g gateReader) evicting(node string) bool {
	log, ok := g.log.(evictingLog)
	return ok && slices.Contains(log.nodes, node)
}

// OnceEvicted is what goes void of what the log holds once the peers past these rows are evicted, which their refusal sends the
// operator to do, and what the log lost and goes with them: AN EVICTION IS THE CONSENT TO THAT, so it's counted before. after is the
// facts as they are then, and log who is evicted ([Evicting]). ALL THE WAY until this node serves: rows that go on in an open generation
// first give up what's newer with the run after that.
func OnceEvicted(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog,
	after ReanchorInputs, gone PeerGone) VoidedBy {

	if len(after.ReanchoredPeers) > 0 {
		return after.AfterEviction // of whom the next answer names, and with them
	}
	void := onceVoid(ctx, d, spec, enc, log, after, gone)
	if then, ok := log.(evictingLog); ok {
		void.Lost = after.lostWith(then.nodes)
	}
	return void
}

// onceVoid is the part of [OnceEvicted] that the log holds.
func onceVoid(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog,
	after ReanchorInputs, gone PeerGone) VoidedBy {

	if after.Unheld != nil {
		return VoidedBy{Uncounted: true} // the verb asks about those by the newest, and counts none
	}
	void := VoidedBy{SkippedRecords: after.Skipped}
	if f := after.Followed; f == nil || f.Another || after.opensOver() {
		return void
	}
	if v, skips := after.skipsOver(after.Next(), true); skips {
		v.Gone = gone
		counted, err := countVoid(ctx, d, spec, enc, log, v)
		void = VoidedBy{SkippedRecords: void.with(counted), Uncounted: err != nil}
	}
	return void
}

// EachWay is, for each node whose rows hold some of what these go on without, what ITS rows would make void of what the log holds:
// it never stood in the generation that these go on over, and lacks something that this was opened over, so it goes past it.
// Neither way keeps everything then. A node that isn't in it loses nothing by its own.
func EachWay(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog, in ReanchorInputs,
	gone PeerGone) (map[string]VoidedBy, error) {

	out := map[string]VoidedBy{}
	if in.Followed == nil {
		return out, nil
	}
	further := in.further()
	for _, row := range in.Others {
		// ONE THAT IS EVICTED AND STILL COUNTS is sent to as any other, so its way has a price too.
		ahead := slices.ContainsFunc(further, func(p AheadPeer) bool { return p.Node == row.Node })
		if row.Evicted && !ahead || row.Unread || row.Rowless || in.keepsAll(row.Node) || row.stood(in) ||
			!ahead && !slices.ContainsFunc(in.Followed.Held, func(r LostRecord) bool { return r.heldBy(row.Node) }) {
			continue
		}
		v := RepeatVoids{Opens: in.Next(), After: max(in.FirstSeq, 1) - 1, Last: in.LastSeq, Node: row.Node, Gone: gone}
		if SameRecord(row.Held.StreamCreatedAt, in.StreamCreatedAt) {
			v.From, v.After = row.Held.Generation, max(v.After, row.Held.Seq)
		}
		if in.FirstSeq > 1 {
			v.Trimmed = in.Trim.took
		}
		counted, err := countVoid(ctx, d, spec, enc, log, v)
		void := VoidedBy{SkippedRecords: counted, Uncounted: err != nil}
		if void.none() || slices.Contains(void.writers(), row.Node) {
			continue // or it wrote there, and goes on over that as these do
		}
		if ahead {
			void = VoidedBy{Uncounted: true} // ONLY ITS ROWS SAY WHERE THEY PART from the log, and all after that goes
		}
		if out[row.Node] = void; err != nil {
			return out, err
		}
	}
	return out, nil
}

// runs is whether node is seen running, by its row.
func (in ReanchorInputs) runs(node string) bool {
	return slices.ContainsFunc(in.Others, func(row RegisterRow) bool { return row.Node == node && row.Runs })
}

// chosen is whether the force flag may go past node though it runs: THE ANSWER WITHOUT A FLAG NAMES the choice between its rows and
// these. It's asked for these very facts, since what it says first can leave the rest out.
func (in ReanchorInputs) chosen(node string) bool {
	if !in.choosable(node) {
		return false
	}
	_, refused := in.permit(ReanchorGuard{Confirm: ConfirmationOf(in.StreamCreatedAt)})
	said, _ := Tell(refused)
	return strings.Contains(said, in.choice(node))
}

// choosable is whether the operator can choose between node's rows and these: it runs, each way gives something up, and the
// question names EVERYTHING that goes with node's rows. Not where they hold more than that ([ReanchorInputs.pastAnyway]).
func (in ReanchorInputs) choosable(node string) bool {
	_, either := in.EachWay[node]
	return either && in.runs(node) && !slices.Contains(in.pastAnyway(), node)
}

// choice is what each way gives up beside node, as the answer says it.
func (in ReanchorInputs) choice(node string) string {
	held := slices.DeleteFunc(slices.Clone(in.Followed.Held), func(r LostRecord) bool { return !r.heldBy(node) })
	return fmt.Sprintf("%s runs, and each way loses something. Going on here gives up %s, which its rows hold. %s",
		words.And([]string{node}), lostSaid(held), in.goingOnThere(node))
}

// goingOnThere is what going on with node's rows gives up, and how that is done.
func (in ReanchorInputs) goingOnThere(node string) string {
	return fmt.Sprintf("Going on there gives up %s: run the verb on %s for that", in.EachWay[node].said(), words.And([]string{node}))
}

// keepsAll is whether node holds everything that the log's newest generation was opened over and the log lost.
func (in ReanchorInputs) keepsAll(node string) bool {
	return !slices.ContainsFunc(in.Kept, func(r LostRecord) bool { return !r.heldBy(node) })
}

// stood is whether row's node stands or stood in the generation that in's rows go on over, or past it.
func (row RegisterRow) stood(in ReanchorInputs) bool {
	return row.Held.Generation >= in.Followed.Generation && SameRecord(row.Held.StreamCreatedAt, in.StreamCreatedAt) ||
		row.Stood.Generation >= in.Followed.Generation && SameRecord(row.Stood.StreamCreatedAt, in.StreamCreatedAt)
}

// stopsFirst is the running nodes that no flag goes past, so that the operator who means it stops them before giving one.
func (in ReanchorInputs) stopsFirst() []string {
	nodes := in.pastAnyway()
	for _, g := range in.Followed.holding() {
		if !in.choosable(g.Node) {
			nodes = append(nodes, g.Node)
		}
	}
	slices.Sort(nodes)
	return slices.DeleteFunc(slices.Compact(nodes), func(node string) bool { return !in.runs(node) })
}

// adoption is the refusal of a replaced database's reanchor beside nodes that run, follow the log and hold all that the question
// names, nil without one: this node takes a snapshot of theirs by itself. NO WAY THAT GIVES SOMETHING UP IS OFFERED BESIDE THAT,
// nor what stopping such a node costs, which the answer says once it's stopped. THAT WAY IS NAMED TOO, for a snapshot that can't be had.
func (in ReanchorInputs) adoption() error {
	f := in.Followed
	if which, _, _ := in.Case(); which != ReanchorReplaced || f == nil || !in.ClaimsIdentity || // a refusal has no case
		in.Out != "" && !in.goesOn() {
		return nil
	}
	gives := slices.DeleteFunc(slices.Clone(in.ReanchoredPeers), func(node string) bool {
		at := in.standing(node)
		return at == nil || !at.Serves || !in.runs(node) || f.gone() != nil && !slices.Contains(f.Holders, node) ||
			slices.ContainsFunc(f.Held, func(r LostRecord) bool { return !r.heldBy(node) })
	})
	if len(gives) == 0 {
		return nil
	}
	if whole := slices.DeleteFunc(slices.Clone(gives), func(node string) bool { own, _ := in.tailBeside([]string{node}); return own != nil }); len(whole) > 0 {
		gives = whole
	}
	have, snapshot, _ := reanchoredPast(gives)
	it, is, its := "it", "is", "it"
	if len(gives) > 1 {
		it, is, its = "them", "are", "one"
	}
	since := fmt.Sprintf("rows of generation %d of %s or a later one, and %s since that was opened", f.Generation, in.Stream, f.behind())
	if f.undecided() && !f.Trimmed { // it may be the database it had
		since = fmt.Sprintf("already re-anchored %s past this node's rows", in.Stream)
	}
	adopt := fmt.Sprintf("Adopt %s, which holds all of it: this node does so by itself, so there's nothing to re-anchor here", snapshot)
	if own, sure := in.tailBeside(gives); own != nil && !in.TailGivenUp.Made() {
		return refuseReanchor("%s %s. %s. %s Otherwise which rows go on is for you to choose. To keep what this node holds, stop %s "+
			"and re-run: the answer then says what going on from here gives up. To take the snapshot instead, stop this node. Then "+
			EvictOrMoveAside+". "+AsksOnce, have, since, in.tailKeepsOut(own, snapshot, gives), f.putsBack(in), words.And(gives))
	} else if own != nil {
		adopt = fmt.Sprintf("Adopt %s: this node does so by itself, so there's nothing to re-anchor here. That %s", snapshot,
			in.givesTailUp(own, sure))
	}
	return refuseReanchor("%s %s. %s. If this node can't adopt %s, or %s %s to go for good, stop %s first and re-run", have, since,
		adopt, its, words.And(gives), is, it)
}

// tailBeside is this node's own tail where a snapshot of nodes' may lack it, nil where one of them is known to hold it, or the log
// does. A DONOR IS ASKED FOR THAT VERY RECORD, so the node stays out until one shows it, or an operator gave it up.
// Sure is that each of them lacks it ([ReanchorInputs.tailLostTo]).
func (in ReanchorInputs) tailBeside(nodes []string) (own *LostRecord, sure bool) {
	sure = len(nodes) > 0
	for _, node := range nodes {
		lost, known := in.tailLostTo(node)
		if lost == nil {
			return nil, false
		}
		own, sure = lost, sure && known
	}
	return own, sure
}

// givesTailUp is what a snapshot does to own, this node's tail, which somebody gave up, as it reads after "that".
func (in ReanchorInputs) givesTailUp(own *LostRecord, sure bool) string {
	if sure {
		return fmt.Sprintf("gives up %s, as was decided %s", own, in.TailGivenUp.said())
	}
	return fmt.Sprintf("may give up %s for good, as was decided %s: nobody can tell whether the rows that come instead hold that", own, in.TailGivenUp.said())
}

// adopting tells this node to adopt snapshot, which nodes give, in an answer that doesn't go into what each way costs. WHERE ITS ROWS KEEP
// IT OUT the answer says that and what ends it, for a node that is evicted too: an eviction gives up only what it held by then.
func (in ReanchorInputs) adopting(snapshot string, nodes []string) string {
	own, sure := in.tailBeside(nodes)
	switch {
	case own == nil:
		return fmt.Sprintf("Adopt %s instead", snapshot)
	case in.TailGivenUp.Made():
		return fmt.Sprintf("Adopt %s instead. That %s", snapshot, in.givesTailUp(own, sure))
	}
	return in.tailKeepsOut(own, snapshot, nodes) + ". To take the snapshot all the same, stop this node. Then " + EvictOrMoveAside + ". " + AsksOnce
}

// tailKeepsOut says what a snapshot of nodes' takes from this node, that it doesn't take one by itself for it, and of a node evicted
// before it read that, that it takes another eviction ([evictedAlready]).
func (in ReanchorInputs) tailKeepsOut(own *LostRecord, snapshot string, nodes []string) string {
	arent := "isn't"
	if len(nodes) > 1 {
		arent = "aren't"
	}
	return fmt.Sprintf("This node's rows hold %s, which the log doesn't hold any more and %s %s known to hold. So this node doesn't "+
		"adopt %s by itself: that would give it up%s", own, words.And(nodes), arent, snapshot, in.TailGivenUp.evictedAlready())
}

// eachWaySaid is the choice between these rows and those of each node that would make void what the log holds, "" for none.
func (in ReanchorInputs) eachWaySaid() string {
	if in.Followed == nil {
		return ""
	}
	var said []string
	for _, node := range slices.Sorted(maps.Keys(in.EachWay)) {
		if !in.runs(node) {
			continue
		}
		if !in.choosable(node) {
			said = append(said, fmt.Sprintf("%s runs, and its rows hold more than what is named here, so no flag goes past it while "+
				"it does. %s. To go on here instead, stop it first and re-run", words.And([]string{node}), in.goingOnThere(node)))
			continue
		}
		said = append(said, in.choice(node))
	}
	return strings.Join(said, ". ")
}

// EvictingGivesUp is whether the eviction that this reanchor's refusal sends to gives something up, or may.
func (in ReanchorInputs) EvictingGivesUp() bool {
	return !in.AfterEviction.none() && in.adoption() == nil
}

// evictingGivesUp is refusal, which sends the operator to evict the peers past these rows, with what that gives up, and where else it
// counts: EVERY LOG TAKES THE EVICTION, and this answer speaks of one.
func (in ReanchorInputs) evictingGivesUp(refusal error) error {
	var told *Telling
	if in.AfterEviction.none() && len(in.EvictedOn) == 0 || !errors.As(refusal, &told) {
		return refusal
	}
	say := strings.TrimSuffix(told.Say, ".")
	gives, may := in.evictionCosts()
	if other := in.besideAnotherLog(in.ReanchoredPeers); other != "" && gives != "" {
		gives += fmt.Sprintf(", and what the rows of %s hold and these lack: they are of a different log", words.And([]string{other}))
	}
	if gives != "" {
		say += ". GOING ON FROM THIS NODE'S ROWS GIVES UP " + gives
	}
	if may != "" {
		say += ". GOING ON FROM THIS NODE'S ROWS MAY GIVE UP " + may
	}
	if len(in.EvictedOn) > 0 {
		say += fmt.Sprintf(". The eviction counts on every log, so run this verb on %s before it too: that names what goes there", words.And(in.EvictedOn))
	}
	return &Telling{Say: say, Err: told.Err}
}

// instead is what this node gives up of others as it goes on before them, and the way that keeps it: that one gives up what only these
// rows hold, THEIR OWN TAIL TOO where the other isn't shown to hold it. By [ReanchorInputs.tailWithout], since one that re-anchored can
// have a row of this generation again, as where its database is new.
func (in ReanchorInputs) instead(others []string) string {
	if in.AfterEviction.none() {
		return ""
	}
	gives := fmt.Sprintf(" Going on here %s.", givingUp(in.evictionCosts()))
	at := slices.IndexFunc(others, func(node string) bool { return slices.Contains(in.ReanchoredPeers, node) })
	if at < 0 {
		return gives
	}
	lacks := slices.DeleteFunc(slices.Clone(in.Kept), func(r LostRecord) bool { return !r.heldBy(in.Node) || r.heldBy(others[at]) })
	own, sure := in.tailWithout(others[at])
	if own != nil && slices.ContainsFunc(lacks, func(r LostRecord) bool { return r.Held.is(own.Held) }) {
		own = nil
	}
	may := ""
	if own != nil && sure {
		lacks = append(lacks, *own)
	} else if own != nil {
		may = own.String()
	}
	costs := givingUp(lostSaid(lacks), may)
	if costs == "" {
		return gives
	}
	return gives + fmt.Sprintf(" To keep them, stop this node and re-anchor on %s instead, which then %s.",
		words.And(others[at:at+1]), costs)
}

// evictedRuns is refusal, which may be nil, and what a reanchor makes void of evicted nodes that may still run. WHERE ONE IS GONE
// ITS EVICTION WAS THE WORD FOR THIS, and no way is left that keeps them. One that runs has them, and goes on with them.
func (in ReanchorInputs) evictedRuns(refusal error) error {
	runs := slices.DeleteFunc(slices.Clone(in.Skipped.EvictedWriters), func(node string) bool {
		return !slices.ContainsFunc(in.Others, func(row RegisterRow) bool {
			return row.Node == node && row.Evicted && (row.Runs || row.Unread)
		})
	})
	if len(runs) == 0 || in.Skipped.NewestEvicted == nil {
		return refusal
	}
	run, its := "is evicted and may still run", "its"
	if len(runs) > 1 {
		run, its = "are evicted and may still run", "their"
	}
	more := ""
	if in.besideAnotherLog(runs) != "" {
		more = ", beside what they hold of a different log"
	}
	keep := "but can't be readmitted. Re-run"
	if verb, can := in.readmitVerb(runs...); can {
		keep = fmt.Sprintf("so %s rows can still keep them%s: readmit %s here (%s), then stop this node and re-anchor there instead. "+
			"Or re-run", its, more, words.And(runs), verb)
	}
	return joined(refusal, fmt.Sprintf("%s holds %s by %s in generations that this reanchor skips, up to %s. %s %s, %s with the "+
		"discard flag, which gives them up for good", in.Stream, words.Count(in.Skipped.Evicted, "record", "records"), words.And(in.Skipped.EvictedWriters),
		*in.Skipped.NewestEvicted, words.And(runs), run, keep))
}
