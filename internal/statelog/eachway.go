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
// that the time was up before the count was through, so that Records may lack any of them.
type VoidedBy struct {
	SkippedRecords
	Uncounted bool
}

// all is how many there are, by nodes that are evicted or not, and the newest.
func (v VoidedBy) all() (int, *TailRecord) {
	return v.Records + v.Evicted, newerOf(v.Newest, v.NewestEvicted)
}

// writers is who wrote them, evicted or not.
func (v VoidedBy) writers() []string { return eachOnce(v.Writers, v.EvictedWriters) }

// none is whether nothing is lost, as far as that was counted.
func (v VoidedBy) none() bool { n, _ := v.all(); return n == 0 && !v.Uncounted }

// said names them for a sentence. NEVER NOTHING where the count isn't through: the operator evicts on it.
func (v VoidedBy) said() string {
	n, newest := v.all()
	if n == 0 {
		return "some of what later generations of the log hold, which isn't counted yet"
	}
	count := words.Count(n, "record", "records")
	if v.AtLeast || v.Uncounted {
		count = "at least " + count
	}
	return fmt.Sprintf("%s that the log holds, by %s in later generations, up to record %d", count, words.And(v.writers()), newest.Seq)
}

// AfterEviction is what going on from in's rows makes void once the peers past them are evicted, which their refusal sends the
// operator to do: AN EVICTION IS THE CONSENT TO THAT, so it's counted before. Nothing where these rows then go on in what those
// had opened ([ReanchorInputs.JoinsAfter]).
func AfterEviction(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog,
	in ReanchorInputs, gone PeerGone) (VoidedBy, error) {

	if !in.ClaimsIdentity || len(in.ReanchoredPeers) == 0 || in.JoinsAfter {
		return VoidedBy{}, nil
	}
	after := in
	after.ReanchoredPeers = nil
	after.Abandon(in.PassedAt)
	void, err := skippedPast(ctx, d, spec, enc, log, after, gone)
	return VoidedBy{SkippedRecords: void, Uncounted: err != nil}, err
}

// JoinsAfter is whether the rows of in go on in what the peers past them had opened, once those are evicted: they lose nothing
// there then, so nothing of it becomes void.
func JoinsAfter(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log StandingLog, db ReadEstate,
	in ReanchorInputs, facts FollowFacts) (bool, error) {

	if in.Followed != nil || len(in.ReanchoredPeers) == 0 {
		return false, nil
	}
	gone := facts.Gone
	facts.Gone = func(ctx context.Context, node string) (bool, error) {
		if slices.Contains(in.ReanchoredPeers, node) {
			return true, nil
		}
		return gone(ctx, node)
	}
	f, err := FollowOf(ctx, d, spec, enc, log, db, in, facts)
	return f != nil, err
}

// EachWay is, for each node that runs and holds some of what these rows go on without, what ITS rows would make void of what the
// log holds: it never stood in the generation that these go on over, and lacks something that this was opened over, so it goes
// past it. Neither way keeps everything then, and only the operator can choose. A node that isn't in it loses nothing by its own.
func EachWay(ctx context.Context, d Domain, spec StreamSpec, enc GenerationEncoder, log GenerationLog, in ReanchorInputs,
	gone PeerGone) (map[string]VoidedBy, error) {

	out := map[string]VoidedBy{}
	if in.Followed == nil {
		return out, nil
	}
	for _, r := range in.Followed.Held {
		for _, h := range r.Holders {
			if _, done := out[h.Node]; done || !h.Runs || h.Evicted || in.keepsAll(h.Node) || h.stood(in) {
				continue
			}
			v := RepeatVoids{Opens: in.Next(), After: max(in.FirstSeq, 1) - 1, Last: in.LastSeq, Node: h.Node, Gone: gone}
			if SameRecord(h.Held.StreamCreatedAt, in.StreamCreatedAt) {
				v.From, v.After = h.Held.Generation, max(v.After, h.Held.Seq)
			}
			if in.FirstSeq > 1 {
				v.Trimmed = in.Trim.took
			}
			counted, err := countVoid(ctx, d, spec, enc, log, v)
			void := VoidedBy{SkippedRecords: counted, Uncounted: err != nil}
			if void.none() || slices.Contains(void.writers(), h.Node) {
				continue // or it wrote there, and goes on over that as these do
			}
			if out[h.Node] = void; err != nil {
				return out, err
			}
		}
	}
	return out, nil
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

// eachWaySaid is the choice between these rows and those of each node that would make void what the log holds, "" for none.
func (in ReanchorInputs) eachWaySaid() string {
	if in.Followed == nil {
		return ""
	}
	var said []string
	for _, node := range slices.Sorted(maps.Keys(in.EachWay)) {
		var held HeldRecords
		for _, r := range in.Followed.Held {
			if r.heldBy(node) {
				held = append(held, r.Held)
			}
		}
		said = append(said, fmt.Sprintf("%s runs, and each way loses something. Going on here gives up %s, which its rows hold. "+
			"Going on there gives up %s: run the verb on %s for that", words.And([]string{node}), held, in.EachWay[node].said(),
			words.And([]string{node})))
	}
	return strings.Join(said, ". ")
}

// evictingGivesUp is refusal, which sends the operator to evict the peers past these rows, with what that gives up of what the log holds.
func (in ReanchorInputs) evictingGivesUp(refusal error) error {
	var told *Telling
	if in.AfterEviction.none() || !errors.As(refusal, &told) {
		return refusal
	}
	return &Telling{Say: fmt.Sprintf("%s. GOING ON FROM THIS NODE'S ROWS GIVES UP %s", strings.TrimSuffix(told.Say, "."),
		in.AfterEviction.said()), Err: told.Err}
}

// instead is what the log holds of others and this node gives up as it goes on before them, and the way that keeps it: that one
// gives up what only these rows hold.
func (in ReanchorInputs) instead(others []string) string {
	if in.AfterEviction.none() {
		return ""
	}
	gives := fmt.Sprintf(" Going on here gives up %s.", in.AfterEviction.said())
	at := slices.IndexFunc(others, func(node string) bool { return slices.Contains(in.ReanchoredPeers, node) })
	if at < 0 {
		return gives
	}
	var lacks HeldRecords
	for _, r := range in.Kept {
		if r.heldBy(in.Node) && !r.heldBy(others[at]) {
			lacks = append(lacks, r.Held)
		}
	}
	if len(lacks) == 0 {
		return gives
	}
	return gives + fmt.Sprintf(" To keep them, stop this node and re-anchor on %s instead, which then gives up %s.",
		words.And(others[at:at+1]), lacks)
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
	return joined(refusal, fmt.Sprintf("%s holds %s by %s in generations that this reanchor skips, up to %s. %s %s, so %s rows can "+
		"still keep them: stop this node, readmit %s and re-anchor there instead. Or re-run with the discard flag, which gives "+
		"them up for good", in.Stream, words.Count(in.Skipped.Evicted, "record", "records"), words.And(in.Skipped.EvictedWriters),
		*in.Skipped.NewestEvicted, words.And(runs), run, its, words.And(runs)))
}
