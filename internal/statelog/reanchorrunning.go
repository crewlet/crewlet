package statelog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/words"
)

// SeenPeer is a peer whose rows a reanchor would go past ([ReanchorInputs.Passes]) and which the fleet
// still sees, as an eviction of it would be judged ([PermitEviction]).
type SeenPeer struct {
	Node string
	NodeSeen
}

// PeerStanding is where the register has a peer that counts.
type PeerStanding struct {
	GivenUp

	// Live is whether its rows are of the live log, created at Created, not of one that was deleted.
	Live    bool
	Created time.Time

	// Evicted is whether it stands evicted there. ONE THAT READ ON SINCE STILL COUNTS, so it's among these, and gives
	// a snapshot as any other, but no gate of its own lands.
	Evicted bool

	// Serves is whether it follows the log, so that it has a snapshot to give, and Evicts whether an eviction or a
	// readmission that it writes counts there. Reads is whether that log holds the next record its rows would read.
	Serves, Evicts, Reads bool

	// Runs is whether it runs as this is asked, and Asks and AsksNothing whether its row says that it asks what it had
	// read itself ([LostRead]), or that it doesn't. ALL TAKE A WORD FOR IT: a node that says none is no evidence of anything.
	Runs, Asks, AsksNothing bool

	// Diverged is whether its row says that the log holds another record at its checkpoint, and Stood what it had read.
	Diverged bool
	Stood    coord.StoodIn

	// Unplaced is whether its row says that it can't tell how far its rows go ([coord.DomainPosition.Unplaced]). It counts where it last
	// stood, for what may be given up of them. IT HAS SOME, so it's no node that holds nothing, and it serves no log, gives no
	// snapshot and writes no gate.
	Unplaced bool

	// onLog is whether its rows are the log's own and all that it had read is there, and parted whether they are from
	// before a restore: the log holds another record at their end, or none ([PeerStanding.reads]).
	onLog, parted bool
}

// servesAt is whether it serves the log to generation gen: it runs, isn't refused itself, and its rows are the log's own.
// All of it is by its last row: started again on other rows, it says so with its next one.
// NEVER BY ITS PLACE ALONE: a row that came back with the log's older copy names an old one, and a log written on grows
// past the rows of another history.
func (p PeerStanding) servesAt(gen uint32) bool {
	return p.Live && p.Runs && p.AsksNothing && !p.Diverged && p.onLog && (p.Generation == gen || p.atTheStart())
}

// atTheStart is whether its rows hold nothing of the log yet, so that no generation is theirs: a new node's, and every
// node's until the beat after the log's first record.
func (p PeerStanding) atTheStart() bool { return p.Seq == 0 && p.Generation == 0 }

// reads fills in whether log holds the next record that p's rows would read, and whether what they end at is that log's.
//
// AT 0 THEY ARE THE LOG'S while it begins at record 1, since nothing came before that. Rows right below a trimmed log's
// first record, as a snapshot's are until the node reads on, can't be told by the log, so they are evidence of nothing.
func (p *PeerStanding) reads(ctx context.Context, log LogReader, ends LogEnds) error {
	p.Reads = Replayable(p.Seq, ends.First)
	if !p.Reads || p.Seq < ends.First && p.Seq > 0 || p.Seq == 0 && ends.Last == 0 {
		return nil
	}
	if p.Seq > 0 {
		held, err := HoldsRecord(ctx, log, p.Seq, p.StoredAt)
		if p.Reads = held && err == nil; !p.Reads {
			p.parted = err == nil
			return err
		}
	}
	var err error
	p.onLog, err = p.readAll(ctx, log, ends.First)
	return err
}

// readAll is whether nothing that p had read is gone from both its rows, which end within log, and log.
func (p PeerStanding) readAll(ctx context.Context, log LogReader, first uint64) (bool, error) {
	if p.Stood.Seq == 0 {
		return true, nil
	}
	rows := Checkpoint{At: Position{Generation: p.Generation, Seq: p.Seq}, KeyedTo: p.Created, StoredAt: p.StoredAt}
	reads, err := readAlready(ctx, log, rows, true, p.Stood, p.Created, first, false)
	if err != nil || reads || !SameRecord(p.Stood.StreamCreatedAt, p.Created) {
		return reads, err
	}
	return HoldsRecord(ctx, log, p.Stood.Seq, p.Stood.StoredAt)
}

// ServedBy is which of peers, each with where the register has it, serve log as it is, which ends at ends, beside rows
// that stand at at: WHAT NEITHER THEY NOR THE LOG HOLD IS LOST TO THEM ALREADY, and they go on without it.
func ServedBy(ctx context.Context, log LogReader, ends LogEnds, at Position, peers []PeerStanding) ([]string, error) {
	for i := range peers {
		if !peers[i].Live {
			continue
		}
		if err := peers[i].reads(ctx, log, ends); err != nil {
			return nil, err
		}
	}
	return serving(peers, ends, at), nil
}

// serving is [ServedBy] of peers that were read. On a log nobody holds any of ([unheld]), whoever read nothing serves it.
func serving(peers []PeerStanding, ends LogEnds, at Position) (nodes []string) {
	none := unheld(peers, ends, at)
	for _, peer := range peers {
		if peer.servesAt(at.Generation) || none && peer.Runs && peer.AsksNothing && peer.readNothing() {
			nodes = append(nodes, peer.Node)
		}
	}
	slices.Sort(nodes)
	return nodes
}

// unheld is whether the log that ends at ends never held a record, and neither rows at at nor those of any of peers hold
// one. Such a log has no record to tell a node's rows by. ONLY WHERE NOBODY HOLDS ANY: rows that are left somewhere may be
// all there is of a log that was built anew.
func unheld(peers []PeerStanding, ends LogEnds, at Position) bool {
	return ends.Last == 0 && at.Seq == 0 && at.Generation == 0 &&
		!slices.ContainsFunc(peers, func(p PeerStanding) bool { return p.Unplaced || p.Seq > 0 || p.Generation > 0 })
}

// readNothing is whether p's row says neither that its node had read any of the log nor that the log diverged.
func (p PeerStanding) readNothing() bool { return p.Stood.Seq == 0 && !p.Diverged }

// servedBy is [ServedBy] of these facts, once they are weighed.
func (in ReanchorInputs) servedBy() []string {
	return serving(in.Peers, in.ends(), in.at())
}

// ends is where the log begins and ends, and at how far these rows have read it.
func (in ReanchorInputs) ends() LogEnds { return LogEnds{First: in.FirstSeq, Last: in.LastSeq} }
func (in ReanchorInputs) at() Position  { return Position{Generation: in.Generation, Seq: in.Position} }

// goingPast is in as the force flag has it judged, without the peers whose rows of generation 0 it gives up, where somebody
// serves the log once they don't count. IT ASKS NOTHING OF THE LOG ITSELF: only on one that never held a record can that
// change who serves it, where anybody's rows keep whoever read nothing from counting ([unheld]). Elsewhere each peer counts
// or doesn't by its own row. The eviction of those nodes has the same answer.
func (in ReanchorInputs) goingPast() ReanchorInputs {
	past := in
	past.Peers = in.peersPast()
	if !in.served() && past.served() {
		return past
	}
	return in
}

// peersPast is in.Peers without those whose rows of generation 0 the force flag gives up.
func (in ReanchorInputs) peersPast() []PeerStanding {
	return slices.DeleteFunc(slices.Clone(in.Peers), func(p PeerStanding) bool { return p.Seq > 0 && p.Generation == 0 })
}

// mayServe is who counts and MAY SERVE THE LOG AS IT IS, though nothing shows it, and would have to take this node's rows
// for it once a generation is opened. away don't run, and silent do, and their rows don't say whether they ask what they
// had read themselves. parted don't run either, and their rows are from before a restore by the register: STARTED ON THEM,
// one stops the writes of whoever serves.
type mayServe struct{ away, parted, silent []string }

// mayServe is that where a reanchor from these facts would open a generation over what this node had read. Not one that lost
// the same as this node ([ReanchorInputs.asWell]), nor once the record that opens it is on the log.
func (in ReanchorInputs) mayServe() (may mayServe) {
	which, _, err := in.goingPast().Case()
	asks := which == ReanchorLost || which == ReanchorRecreated && in.asksRowless()
	if err != nil || !asks || in.OwnOpened > in.Generation {
		return may
	}
	// WITHOUT THE ROWS THAT THE FORCE FLAG GIVES UP, or it would open a generation past who serves the log once started.
	none := unheld(in.peersPast(), in.ends(), in.at())
	for _, peer := range in.Peers {
		lost := slices.ContainsFunc(in.PeersRead, func(p PeerRead) bool { return p.Node == peer.Node })
		reads := peer.Live && (peer.Seq > 0 && peer.Generation == in.Generation || peer.atTheStart() && peer.onLog) ||
			none && peer.readNothing()
		switch {
		case lost || !reads || peer.Runs && (peer.Asks || peer.AsksNothing):
		case peer.parted || peer.Diverged:
			if !peer.Runs {
				may.parted = append(may.parted, peer.Node)
			}
		case peer.Runs:
			may.silent = append(may.silent, peer.Node)
		case !peer.Asks: // one that asked by its last row refuses the log once started, too
			may.away = append(may.away, peer.Node)
		}
	}
	slices.Sort(may.away)
	slices.Sort(may.parted)
	slices.Sort(may.silent)
	return may
}

// mayServeFirst is the refusal over [ReanchorInputs.mayServe], which the force flag accepts, "" for none. NO EVICTION IS
// NAMED where this node's is refused ([ReanchorInputs.evictsNobody]): the log begins past these rows, or a trim's floor,
// which outlives a restore, lies past them.
func (in ReanchorInputs) mayServeFirst() string {
	may := in.mayServe()
	nodes, parted := may.away, may.parted
	evict := func(nodes []string, before, after string) string {
		switch {
		case in.evictsNobody():
			return ""
		case len(nodes) > 1:
			return before + "evict it, which gives up what only its rows hold (`crewlet retention evict <node> -confirm <node>` for each)" + after
		}
		return before + fmt.Sprintf("evict it, which gives up what only its rows hold (`crewlet retention evict %s -confirm %s`)", nodes[0], nodes[0]) + after
	}
	var said []string
	if len(nodes) > 0 {
		have, them, its := "isn't running", "it", "it takes a snapshot of this node's rows"
		if len(nodes) > 1 {
			have, them, its = "aren't running", "each", "each takes a snapshot of this node's rows"
		}
		said = append(said, fmt.Sprintf("%s %s, and may serve %s as it is. A reanchor here opens a new generation, in which "+
			"the log stays refused there until %s. So start %s FIRST and re-run in a minute: beside a node that serves the "+
			"log no generation is opened. One that was away since before the restore is started without its old rows "+
			"instead: %s before that start. If that isn't coming back, %sre-run with the force flag",
			words.And(nodes), have, in.Stream, its, them, MoveAside, evict(nodes, "", " and re-run, or ")))
	}
	if len(parted) > 0 {
		have := "isn't running, and its rows end"
		if len(parted) > 1 {
			have = "aren't running, and the rows of each end"
		}
		said = append(said, fmt.Sprintf("%s %s at a record that %s doesn't hold: they are from before the restore. Started on "+
			"them, a node refuses the log, and one that serves it stops writing there. So unless you re-anchor there "+
			"instead, %s before it starts%s, and re-run then, or re-run with the force flag",
			words.And(parted), have, in.Stream, MoveAside, evict(parted, ", or ", "")))
	}
	if len(may.silent) > 0 {
		// A NODE THAT TOOK A SNAPSHOT JUST NOW says it with its next heartbeat, one that can't read its own rows or database
		// once it can, and an older build never does.
		run := "runs, and its row doesn't say whether it asks"
		if len(may.silent) > 1 {
			run = "run, and the row of each doesn't say whether it asks"
		}
		said = append(said, fmt.Sprintf("%s %s about what it had read itself, so it may serve %s as it is. A reanchor here opens "+
			"a new generation, in which the log stays refused there until it takes a snapshot of this node's rows. So re-run in "+
			"a minute: beside a node that serves the log no generation is opened. If one still doesn't say so by then, it is "+
			"taking a long snapshot (wait for that), can't settle it (its log says why, `statelog_read_before_unjudged`), or runs "+
			"an older version (upgrade it). Only where none of that ends it, re-run with the force flag", words.And(may.silent), run, in.Stream))
	}
	return strings.Join(said, ". Besides, ")
}

// saidOfDamaged is refusal, which may be nil, with what comes first on each node it goes past or asks to start whose database can't say
// where its rows are: no reanchor goes on from those, and it has no snapshot to give. ONE THAT RUNS IS STOPPED to go on without it, which
// a refusal that sends the operator there ([ReanchorInputs.apart]) doesn't always say.
func (in ReanchorInputs) saidOfDamaged(refusal error) error {
	told, tells := Tell(refusal)
	if refusal == nil || !tells {
		return refusal
	}
	may := in.mayServe()
	named := slices.Concat(in.Passes(), may.away, may.parted, may.silent)
	var nodes, run []string
	for _, peer := range in.Peers {
		if peer.Unplaced && slices.Contains(named, peer.Node) {
			nodes = append(nodes, peer.Node)
			if slices.ContainsFunc(in.Running, func(p SeenPeer) bool { return p.Node == peer.Node }) {
				run = append(run, peer.Node)
			}
		}
	}
	if len(nodes) == 0 {
		return refusal
	}
	slices.Sort(nodes)
	slices.Sort(run)
	stop := ""
	if len(run) > 0 && !strings.Contains(told, "stop it first") && !strings.Contains(told, "stop them first") &&
		!strings.Contains(told, "stop "+words.And(run)) {
		stop = fmt.Sprintf(". To go on without them instead, stop %s first and re-run", words.And(run))
	}
	return joined(refusal, fmt.Sprintf("the database of %s can't say where its rows are, so nothing goes on from them until that is put "+
		"right: `crewlet retention reanchor -stream %s` there says how%s", words.And(nodes), in.Stream, stop))
}

// waits is whether its rows are stopped below generation opened with nothing to re-anchor: the log holds all that they
// lack, and they can't write the eviction that would let them past.
func (p PeerStanding) waits(opened uint32) bool {
	return p.Live && p.Reads && !p.Evicts && p.Generation < opened
}

// Weigh fills in peers' standing on log, where openers opened its generations past these rows and gone of
// them don't count.
//
// A NODE FOLLOWS THE LOG where it stands in the newest generation anybody opened, on a record the log holds
// or right below its first one, and asks nothing: a node that asks takes no snapshot of its rows until it is answered
// ([SkipReadBefore]). Any other stopped there as this one did, though it runs.
func (in *ReanchorInputs) Weigh(ctx context.Context, log LogReader, peers []PeerStanding, openers map[uint32]string,
	gone map[string]bool) error {

	newest := max(in.OwnOpened, in.over())
	if IdentityOf(in.KeyedTo, in.StreamCreatedAt, true) == StreamSame {
		newest = max(newest, in.Generation)
	}
	if in.Trim.Known && !in.Trim.Before && in.Trim.Generation > in.Abandoned {
		newest = max(newest, in.Trim.Generation)
	}
	for gen, writer := range openers {
		if !gone[writer] {
			newest = max(newest, gen)
		}
	}
	for _, peer := range peers {
		if peer.Live {
			newest = max(newest, peer.Generation)
		}
	}
	for i := range peers {
		peer := &peers[i]
		if !peer.Live {
			peer.Evicts = !peer.Evicted && !peer.Unplaced && in.FirstSeq <= 1
			continue
		}
		if err := peer.reads(ctx, log, in.ends()); err != nil {
			return err
		}
		if in.ClaimsIdentity && peer.Generation == in.Generation {
			past, _, err := RowsPast(ctx, log, in.LastSeq, peer.GivenUp, peer.Diverged)
			if err != nil {
				return err
			}
			if past != nil {
				in.waitsOn = append(in.waitsOn, peer.Node)
			}
		}
		peer.Evicts = !peer.Evicted && !peer.Unplaced && peer.Reads && in.Trim.Evicts(peer.Generation, peer.Seq, in.FirstSeq)
		peer.Serves = peer.Reads && peer.Generation >= newest && !peer.Asks && !peer.Unplaced
	}
	in.Peers = peers
	slices.Sort(in.waitsOn)
	return nil
}

// standing is where the register has node, nil where it says nothing of it.
func (in ReanchorInputs) standing(node string) *PeerStanding {
	at := slices.IndexFunc(in.Peers, func(p PeerStanding) bool { return p.Node == node })
	if at < 0 {
		return nil
	}
	return &in.Peers[at]
}

// FollowsIt is whether these rows follow their log as it is, so that nothing is to be done. Where [ReanchorInputs.Case] refuses for
// another reason, its answer says what comes first.
func (in ReanchorInputs) FollowsIt() bool {
	_, _, err := in.Case()
	return err != nil && len(in.ReanchoredPeers) == 0 && in.OwnOpened <= in.Generation
}

// apart refuses, with a flag or without, where this node and each one it would go past run and none follows
// the log, nil elsewhere: no snapshot is there to give, and each would be sent to the other.
//
// THE ONE THAT REACHES FURTHEST GOES ON. The others are evicted for that, where an eviction counts, and take
// its snapshot once they're readmitted. A log that is another matter keeps its own answer.
func (in ReanchorInputs) apart() error {
	if !in.ClaimsIdentity || len(in.Running) == 0 || len(in.Elsewhere) > 0 ||
		slices.ContainsFunc(in.Peers, func(p PeerStanding) bool { return p.Serves }) {
		return nil
	}
	if in.FollowsIt() {
		return nil
	}
	others, themselves := make([]string, len(in.Running)), true
	for i, peer := range in.Running {
		at := in.standing(peer.Node)
		if at == nil || slices.Contains(in.UnreadRows, peer.Node) {
			return nil // nobody can say where it stands now
		}
		others[i], themselves = peer.Node, themselves && at.Evicts
	}
	runs := "it runs"
	if len(others) > 1 {
		runs = "they run"
	}
	none := fmt.Sprintf("%s and this node run, and none of them follows %s: each stopped there, so none has a snapshot "+
		"to give, and no flag gives up the rows of %s while %s", words.And(others), in.Stream, words.And(others), runs)
	const stale = "That's by the positions they last published: where one of them re-anchored only now, wait a minute " +
		"and ask again first"
	if refusal := in.apartFrom(others, themselves, none, stale); refusal != nil {
		return refusal
	}
	keeps, instead := "This node holds as much as any of them, so go on with its rows", in.instead(others)
	if keep := cmp.Or(in.furthest(others), in.besideAnotherLog(others)); keep != "" {
		own, sure := in.tailLostTo(keep)
		another := in.onAnotherLog(keep)
		if another { // which says it of all that these rows hold
			own = nil
		}
		if gives, some := in.EachWay[keep]; some || another { // THE OPERATOR CHOOSES, and hears what each way costs before taking one
			takes := "takes"
			if len(others) > 1 {
				takes = "take"
			}
			costs := "gives up " + gives.said()
			if another {
				costs = "gives up what this node's rows hold and those lack, since the two stand on different logs"
				if some {
					costs += ". It also gives up " + gives.said()
				}
			}
			if sure {
				costs += fmt.Sprintf(", and of this node's %s", own)
			} else if own != nil {
				costs += fmt.Sprintf(", and of this node's it may give up %s", own)
			}
			return refuseReanchor("%s. Each way loses something, and which is for you to choose. Going on with the rows of %s "+
				"%s: run the verb on %s for that. Its answer says whether this node is evicted first and readmitted "+
				"afterwards. Going on from this node gives up what the rows of %s hold and this node's lack: stop %s and re-run here. The answer "+
				"then names that, and the way to give it up. Then start %s again, which %s this node's snapshot. %s", none,
				words.And([]string{keep}), costs, words.And([]string{keep}), words.And(others), words.And(others), words.And(others), takes, stale)
		}
		if own == nil {
			return refuseReanchor("%s. %s holds more than this node, so go on with those rows: run the verb on %s. Its answer "+
				"says whether this node is evicted first and readmitted afterwards. This node then takes its snapshot. %s", none,
				words.And([]string{keep}), words.And([]string{keep}), stale)
		}
		lacks, loses, gives := "which the log lost and those rows lack", "loses", "gives"
		if !sure {
			lacks, loses, gives = "and nobody can tell whether those rows hold it", "may lose", "may give"
		}
		keeps = fmt.Sprintf("%s stands further than this node, but this node stands on %s, %s. Each way %s something, and which is "+
			"for you to choose. To go on with the rows of %s, run the verb on %s: that %s up %s, and its answer says "+
			"whether this node is evicted first and readmitted afterwards. To give up what the rows of %s hold and this node's lack, go on with "+
			"this node's", words.And([]string{keep}), own.Held, lacks, loses, words.And([]string{keep}), words.And([]string{keep}),
			gives, own, words.And(others))
	} else if own := in.parted(in.further()); own != "" {
		keeps = fmt.Sprintf("This node reaches as far as any of them, but %s. No reanchor keeps what both hold. To give "+
			"that up, go on with this node's rows", own)
		instead = fmt.Sprintf(" To keep that instead, stop this node and re-anchor on %s, whose answer names what of this "+
			"node's is given up.", words.And(in.partedNodes())) + instead
	}
	named, each, it := others[0], "", "It then takes"
	if len(others) > 1 {
		named, each, it = "<node>", " for each", "They then take"
	}
	where := "on this node"
	switch cannot := slices.ContainsFunc(others, func(node string) bool { return !in.evicts(node) }); {
	case untold(in.FloorUnread) && (!cannot || themselves):
		return refuseReanchor("%s. %s. One of them has to be evicted for that, and the floor that the trim published "+
			"couldn't be read, so nothing says which node can still write an eviction there. "+inAMinute+".%s %s",
			none, keeps, instead, stale)
	case cannot && themselves:
		where = "on " + words.And(others) + " itself"
		if len(others) > 1 {
			where = "each on itself"
		}
	case cannot:
		return refuseReanchor("%s. %s. No eviction counts from "+
			"where they stand, so stop %s, re-run here with the force flag, and start %s again. %s this node's snapshot, "+
			"which gives up what only the replaced rows hold.%s %s", none, keeps, words.And(others), words.And(others), it,
			instead, stale)
	}
	return refuseReanchor("%s. %s: evict %s %s (`crewlet "+
		"retention evict %s -confirm %s -force`%s) and re-run here. %s this node's snapshot, which gives up what only "+
		"the replaced rows hold. Then readmit %s here (`crewlet retention readmit %s -confirm %s`%s).%s %s", none, keeps,
		words.And(others), where, named, named, each, it, words.And(others), named, named, each, instead, stale)
}

// tailLostTo is this node's own tail where the log lost it and going on with node's rows gives it up, nil where they hold it.
// NOT sure where nobody can tell: whether they do, or whether the log lost it or a trim took it. ONLY BESIDE A LATER GENERATION:
// within one, whose rows reach further went through it, or that node's own answer says that they parted ([ReanchorInputs.parted]).
// THE NUMBERS OF A DELETED LOG compare with none of the live one's, so any node that stands on that is beside a later one.
func (in ReanchorInputs) tailLostTo(node string) (own *LostRecord, sure bool) {
	t := in.OwnTail
	at := in.standing(node)
	if t == nil {
		return nil, false
	}
	deleted := !SameRecord(t.Held.StreamCreatedAt, in.StreamCreatedAt)
	if at != nil && (deleted && !at.Live || !deleted && at.Generation <= in.Generation) {
		return nil, false
	}
	return in.tailWithout(node)
}

// tailWithout is this node's own tail where nothing shows that node's rows hold it, WHATEVER GENERATION THEY ARE OF, nil where that is
// shown. Sure is that they lack it: it isn't among the holders, it has a row to go by, and the log lost the record.
func (in ReanchorInputs) tailWithout(node string) (own *LostRecord, sure bool) {
	t := in.OwnTail
	if t == nil {
		return nil, false
	}
	holds := slices.IndexFunc(t.Holders, func(h LostHolder) bool { return h.Node == node })
	if holds >= 0 && t.Holders[holds].Proven {
		return nil, false
	}
	return t, holds < 0 && in.standing(node) != nil && in.tailLost()
}

// tailLost is whether the log lost this node's own tail, not a trim that removed it: every record of a deleted log is lost, and its
// number says nothing about where the live one begins.
func (in ReanchorInputs) tailLost() bool {
	held := in.OwnTail.Held
	return held.Seq >= in.FirstSeq || !SameRecord(held.StreamCreatedAt, in.StreamCreatedAt)
}

// tailAsked is whether this node's own tail keeps it from a snapshot where no peer past it is named: the log lost it, or went on in a
// later generation, whose nodes are asked for that very record. NOT WHERE ONLY A TRIM TOOK IT: whoever serves the log went through it.
func (in ReanchorInputs) tailAsked() bool {
	return in.OwnTail != nil && (in.tailLost() || in.Diverged || in.Followed != nil)
}

// apartFrom is [ReanchorInputs.apart] where one of the two opened the generation the other is stopped at, and no eviction
// counts from either: only the one that opened it goes on, HOWEVER MUCH THE OTHER HOLDS. Nil elsewhere.
func (in ReanchorInputs) apartFrom(others []string, themselves bool, none, stale string) error {
	if len(others) != 1 || themselves || in.evicts(others[0]) {
		return nil
	}
	if _, _, err := in.Case(); err != nil && slices.Contains(in.ReanchoredPeers, others[0]) {
		return refuseReanchor("%s. This node is stopped at the generation that %s opened, and no flag takes its rows past "+
			"it. So go on with the other's: run the verb on %s. Its answer says when to stop this node, which then takes its "+
			"snapshot. That gives up what only this node's rows hold, so keep "+copyOfRows+". %s", none,
			words.And(others), words.And(others), stale)
	}
	if in.OwnOpened > in.Generation && in.standing(others[0]).waits(in.OwnOpened) {
		return refuseReanchor("%s. %s is stopped at generation %d, which this node opened, and no flag takes its rows past "+
			"it. Go on with this node's, so stop %s, re-run here with the force flag, and start %s again. It then takes this "+
			"node's snapshot. That gives up what only its rows hold, so keep "+copyOfRows+". %s", none,
			words.And(others), in.OwnOpened, words.And(others), words.And(others), stale)
	}
	return nil
}

// furthest is which of nodes holds the most that these rows lack, "" where none does.
//
// A LATER GENERATION OF THE LIVE LOG COMES FIRST, however low its sequence: whoever opened it gave up what
// the older rows held beyond it. Where no record of it is left on the log, only its rows have what it wrote. BUT AFTER WHO
// HOLDS WHAT THE LOG LOST ([ReanchorInputs.keepMost]), which nobody else can bring back.
func (in ReanchorInputs) furthest(nodes []string) string {
	most := in.keepMost(nodes)
	own := slices.Contains(most, in.Node)
	nodes = slices.DeleteFunc(most, func(node string) bool { return node == in.Node })
	if keep := in.furthestOf(nodes); keep != "" || own {
		return keep
	}
	return slices.Min(nodes)
}

// furthestOf is [ReanchorInputs.furthest] by how far the rows of each go. Where that is a node [ReanchorInputs.onAnotherLog], its
// number says nothing beside these rows' own, and [ReanchorInputs.apart] calls neither the fuller.
func (in ReanchorInputs) furthestOf(nodes []string) string {
	var later []GivenUp
	for _, peer := range in.Peers {
		if peer.Live && peer.Generation > in.Generation && slices.Contains(nodes, peer.Node) {
			later = append(later, peer.GivenUp)
		}
	}
	if len(later) > 0 {
		return furthestOf(later)
	}
	for _, peer := range in.FurtherOnDeleted { // the furthest first
		if slices.Contains(nodes, peer.Node) {
			return peer.Node
		}
	}
	ahead := slices.DeleteFunc(slices.Concat(givenOf(in.further()), in.fuller()), func(g GivenUp) bool {
		return !in.beyond(g) || !slices.Contains(nodes, g.Node)
	})
	if len(ahead) == 0 {
		return ""
	}
	return furthestOf(ahead)
}

// onAnotherLog is whether node's rows are of another log than these, and didn't go on from these onto the newer one, where the
// generation says who holds more. EACH MAY HOLD WHAT THE OTHER NEVER HAD then, and neither one's position says anything of the
// other's. Rows of the older log count though these went on from it: that left out what only node had read there.
func (in ReanchorInputs) onAnotherLog(node string) bool {
	return slices.ContainsFunc(in.Others, func(row RegisterRow) bool {
		held, own := row.Held, in.at()
		if row.Node != node || row.Unread || row.Rowless || held.StreamCreatedAt.IsZero() || in.KeyedTo.IsZero() ||
			held.Generation == 0 && held.Seq == 0 || own.Generation == 0 && in.reach() == 0 ||
			SameRecord(held.StreamCreatedAt, in.KeyedTo) {
			return false
		}
		return held.Generation <= own.Generation || in.KeyedTo.After(held.StreamCreatedAt)
	})
}

// besideAnotherLog is the first of nodes that is [ReanchorInputs.onAnotherLog], "" without one.
func (in ReanchorInputs) besideAnotherLog(nodes []string) string {
	at := slices.IndexFunc(nodes, in.onAnotherLog)
	if at < 0 {
		return ""
	}
	return nodes[at]
}

// furthestOf is the node of the peer that stands furthest, by generation and then by sequence.
func furthestOf(peers []GivenUp) string {
	return slices.MaxFunc(peers, func(a, b GivenUp) int {
		return cmp.Or(cmp.Compare(a.Generation, b.Generation), cmp.Compare(a.Seq, b.Seq))
	}).Node
}

// Passes is every peer that counts and whose rows hold what a reanchor from these would give up, or may, as where its row of the
// register can't be read: it takes this node's rows afterwards, whatever only its own held.
func (in ReanchorInputs) Passes() []string {
	if !in.ClaimsIdentity {
		return nil // every node re-anchors its own copy of such a log
	}
	past := append(in.pastAnyway(), in.UnreadRows...)
	for _, peer := range in.Followed.holding() {
		if !in.chosen(peer.Node) { // THE OPERATOR CHOOSES between its rows and these, though it runs
			past = append(past, peer.Node)
		}
	}
	slices.Sort(past)
	return slices.Compact(past)
}

// pastAnyway is [ReanchorInputs.Passes] but for who only holds records that the question names: they stand past these rows, on this
// log or another, hold a tail of their own that the log lost, or what a trim took.
func (in ReanchorInputs) pastAnyway() []string {
	past := slices.Clone(in.ReanchoredPeers)
	for _, peer := range in.FurtherOnDeleted {
		past = append(past, peer.Node)
	}
	for _, other := range in.Elsewhere {
		past = append(past, other.Peer)
	}
	for _, peer := range slices.Concat(givenOf(in.further()), in.untrimmed(), in.readTheTrimmed()) {
		past = append(past, peer.Node)
	}
	slices.Sort(past)
	return slices.DeleteFunc(slices.Compact(past), func(node string) bool { return node == "" || node == in.Node })
}

// untrimmed is the peers whose rows read what a trim took before these did, or may have ([ReanchorInputs.onRebuilt]).
func (in ReanchorInputs) untrimmed() []GivenUp {
	return append(slices.DeleteFunc(slices.Clone(in.OnLog), func(g GivenUp) bool { return !in.below() || !in.beyond(g) }), in.onRebuilt()...)
}

// onRebuilt is the peers that follow a log built again without its first records, where these rows are still of the deleted one: they
// may have read those, which nobody else holds then. NO POSITION COMPARES THE TWO, so neither Ahead nor OnLog has them. One that
// re-anchored the log is among ReanchoredPeers, and whoever opened a generation that stands open went past them then.
func (in ReanchorInputs) onRebuilt() (rows []GivenUp) {
	if in.Followed != nil || in.beginning() == nil || !in.ofDeletedLog() {
		return nil
	}
	for _, peer := range in.Peers {
		if peer.Live && (peer.Generation > 0 || peer.Seq > 0) && !slices.Contains(in.ReanchoredPeers, peer.Node) {
			rows = append(rows, peer.GivenUp)
		}
	}
	return rows
}

// ofDeletedLog is whether these rows are of a log that was deleted since. ITS NODE TAKES NO SNAPSHOT BY ITSELF then ([RowsTheLogLost]),
// unless a peer re-anchored the one built after it, and an eviction of this node doesn't change that wherever its old position is past
// what the new log lost.
func (in ReanchorInputs) ofDeletedLog() bool {
	return IdentityOf(in.KeyedTo, in.StreamCreatedAt, true) == StreamRecreated
}

// fuller is the peers whose rows hold what these lack though nothing of theirs lies past these: what a trim took before these
// read it ([ReanchorInputs.readTheTrimmed] too), or what a reanchor was opened over that these don't know, IN WHICHEVER GENERATION
// THEY STAND ([Followed.holding]).
func (in ReanchorInputs) fuller() []GivenUp {
	fuller := in.untrimmed()
	for _, g := range slices.Concat(in.readTheTrimmed(), in.Followed.holding()) {
		of := func(other GivenUp) bool { return other.Node == g.Node }
		if !slices.ContainsFunc(slices.Concat(givenOf(in.further()), fuller, in.Passed), of) &&
			!slices.Contains(in.ReanchoredPeers, g.Node) &&
			!slices.ContainsFunc(in.FurtherOnDeleted, func(p FurtherPeer) bool { return p.Node == g.Node }) &&
			!slices.ContainsFunc(in.Elsewhere, func(e ReanchoredElsewhere) bool { return e.Peer == g.Node }) {
			fuller = append(fuller, g)
		}
	}
	return fuller
}

// givenUp is the peers' rows that a forced reanchor gives up, and what peers had read that lost theirs.
func (in ReanchorInputs) givenUp() []GivenUp {
	return slices.Concat(givenOf(in.further()), in.fuller(), in.Passed, in.readGivenUp())
}

// pastRunning refuses a reanchor that would go past a node which still runs or comes back, WHATEVER THE
// FLAGS: that node holds what this one lacks and serves it, so nothing is lost until this one goes on.
// An operator who means it stops that node first.
func (in ReanchorInputs) pastRunning() error {
	if len(in.Running) == 0 {
		return nil
	}
	are, nodes := make([]words.Said, len(in.Running)), make([]string, len(in.Running))
	var gives, aside []string
	for i, peer := range in.Running {
		nodes[i], are[i] = peer.Node, words.Said(peer.Node+" is running")
		if peer.Away != "" {
			are[i] = words.Said(peer.Node + " " + peer.Away + ", so it still runs or comes back")
		}
		at := in.standing(peer.Node)
		is := func(g GivenUp) bool { return g.Node == peer.Node }
		switch {
		case at != nil && !at.Serves || slices.Contains(in.UnreadRows, peer.Node):
		case slices.ContainsFunc(in.onRebuilt(), is):
			aside = append(aside, peer.Node)
		case slices.Contains(in.ReanchoredPeers, peer.Node) || slices.ContainsFunc(in.fuller(), is):
			gives = append(gives, peer.Node)
		}
	}
	its, it, is, runs := "its", "it", "is", "it runs"
	if len(nodes) > 1 {
		its, it, is, runs = "their", "them", "are", "they run"
	}
	way := "Run the verb without a flag: its answer says how what both hold is kept"
	if len(gives) > 0 {
		way = fmt.Sprintf("This node takes a snapshot of %s by itself, so there's nothing to re-anchor here",
			words.And(gives))
		if own, sure := in.tailBeside(gives); own != nil && !in.TailGivenUp.Made() {
			way = fmt.Sprintf("This node's rows hold %s, which %s may lack, so it takes no snapshot of theirs by itself%s. Run the verb "+
				"without a flag: its answer says how each is kept", own, words.And(gives), in.TailGivenUp.evictedAlready())
		} else if own != nil {
			way = fmt.Sprintf("This node takes a snapshot of %s by itself, so there's nothing to re-anchor here. That %s",
				words.And(gives), in.givesTailUp(own, sure))
		}
	}
	if len(gives) == 0 && len(aside) > 0 {
		way = fmt.Sprintf("This node's rows are of the log that was deleted, so it takes no snapshot by itself. To go on with the rows "+
			"of %s, "+rowsAside, words.And(aside))
	}
	return refuseReanchor("%s, and this reanchor of %s would go past %s: what only %s rows hold would be gone, on "+
		"every node. No flag does that while %s. %s. If %s %s to go for good, stop %s first and re-run",
		words.And(are), in.Stream, words.And(nodes), its, runs, way, words.And(nodes), is, it)
}

// unlooked is refusal, and that nobody could tell which of the peers it goes past still run: the force flag
// decides that, as it does for an eviction, so what it decides is said before it is given. NOT WHERE NO FLAG LEADS ON, which the
// refusal says itself.
func (in ReanchorInputs) unlooked(refusal error) error {
	if _, _, err := in.Case(); err != nil || in.apart() != nil || !in.goesOn() {
		return refusal
	}
	var told *Telling
	past := in.Passes()
	if in.RunningUnread == nil || len(past) == 0 || !errors.As(refusal, &told) {
		return refusal
	}
	return &Telling{Say: fmt.Sprintf("%s. WHICH NODES RUN COULDN'T BE READ, so make sure yourself that %s is stopped "+
		"before you give the force flag: it goes past a node that runs as well then, and what only that one's rows "+
		"hold is lost", strings.TrimSuffix(told.Say, "."), words.And(past)), Err: told.Err}
}
