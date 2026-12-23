// Package shortcopy finds a member's copy of a stream that holds fewer
// messages than another member's, and takes the stream's lead off it.
//
// # Why the engine compares what the broker replicates
//
// A member that lost messages of a stream (a block's file gone or unreadable,
// its index made anew from what is left) rejoins as if it were whole:
// nats-server compares only the last sequence, so it never refills the copy and
// lets it be elected. As the leader it answers every read, every count and
// every conditional write from what it has left: a lease another node holds
// reads as free, a stored file as missing (crewlet/crewlet#3267).
//
// So each member of the embedded cluster compares its own count of messages
// with every other member's, at each election it wins and once a minute. A
// short leader hands the lead to the copy that holds more. A copy short for a
// minute is reported ([Watch.Short]) until it holds as much again.
//
// # Where the counts come from
//
// From the servers, over no protocol of the engine's: each member answers
// `$SYS.REQ.SERVER.PING.JSZ` on the system account, which only this fleet's
// members share, and is read in process for its own half. An answer counts for
// a stream only where it speaks of the same raft group and comes from a server
// the group counts ([judge]).
//
// # What a difference proves
//
// Two copies are read at different moments, so they stand at different last
// sequences. A sequence adds one message at most: a difference larger than the
// distance between the two is a loss, whatever the traffic, and a smaller one is
// open and asked again. Three differences are no loss:
//
//   - EXPIRY runs on each member's own clock. A copy whose first messages went
//     within [clockSkew] of the other's is not short.
//   - AN ACKNOWLEDGEMENT takes a message off a mailbox at each member in its own
//     time, so there a difference must stand for a minute.
//   - A PURGE or a delete adds no sequence, and no setting tells a stream that has
//     them. A look between two members' purges can cost an election nobody
//     needed, once a minute at most, but no alarm, which takes a minute's looks
//     in a row.
//
// THE COPY WITH THE MOST MESSAGES IS THE RIGHT ONE, never the majority's: a short
// leader's snapshot makes a member that takes it short too, while a delete one
// copy missed is repaired by the server's next snapshot. The counts move the
// lead and raise the alarm. They are no ground for removing a copy: two copies can
// each hold what the other lacks.
//
// # Who acts, and what ends it
//
// Only the short leader itself hands over, so a stream has one actor. Each
// hand-over rests on an own count read after the other's answer came in, and the
// same two members trade a stream's lead once a minute at most. A short member
// elected again within that minute leads until it is over.
//
// # What it does not cover
//
// Nothing is repaired: a short copy stays short, off the lead. While the whole copy
// is down, the short ones have nobody to compare with that holds more, and lead. A
// member that lost messages and comes back with others that were stopped before the
// last one can make them short too, within milliseconds of its election: a race the
// hand-over can lose. docs/guides/deployment.md says both to an operator.
package shortcopy

import (
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
)

const (
	// lookEvery is how often a member compares every stream it holds, and how
	// long a difference stands before it is reported. An election is looked at
	// when it happens; this look finds a loss under a leader that stays, and a
	// short copy that doesn't lead.
	lookEvery = time.Minute

	// relookEvery is how soon a new difference is looked at again until it is gone
	// or has stood for lookEvery: twelve looks, so that one between two members'
	// purges or acknowledgements doesn't pass for a loss. Measured with whole
	// copies at 1,000 writes a second, up to a quarter of the looks fell on one,
	// and the longest unbroken run was 58 looks, some 0.2 s, on a stream expiring
	// after 2 s: a minute is three hundred times that. It is also how soon a short
	// leader held to handOverEvery is looked at again.
	relookEvery = lookEvery / 12

	// handOverEvery is the least time between two hand-overs of one stream to
	// the same member.
	handOverEvery = time.Minute

	// electionAsks bounds how often one election asks again while the counts
	// decide nothing. An answer takes under a millisecond; at 2,500 writes a
	// second whole copies met within 8 looks, and at 10,000 a loss larger than some
	// 130 messages decides at the first.
	electionAsks = 50

	// clockSkew is how far apart two members' clocks may drop a message that
	// expires, a tenth of the stream's age at most: a lease's 45 seconds leave
	// four and a half.
	clockSkew = 30 * time.Second
)

// asked is what the members are asked for: the streams of the engine's account,
// with their settings and raft groups.
var asked = server.JSzOptions{Account: server.DEFAULT_GLOBAL_ACCOUNT, Accounts: true,
	Streams: true, Config: true, RaftGroups: true}

// streamCopy is one member's copy of one stream, as its own server counts it.
type streamCopy struct {
	member string
	// group is the stream's raft group: a stream made again under its name gets
	// another, whose count says nothing about this one.
	group string
	// members are the servers this copy's server counts in the group.
	members []string
	leads   bool

	msgs, first, last uint64
	// firstAt is when the first message was stored; zero on an empty copy.
	firstAt time.Time

	keepsFor    time.Duration
	dropsOnAcks bool
}

// copiesIn reads a server's report into its copies, by stream.
func copiesIn(info *server.JSInfo, member string) map[string]streamCopy {
	out := map[string]streamCopy{}
	if info == nil {
		return out
	}
	for _, account := range info.AccountDetails {
		if account == nil || account.Id != server.DEFAULT_GLOBAL_ACCOUNT {
			continue
		}
		for _, s := range account.Streams {
			if s.Cluster == nil || s.RaftGroup == "" {
				continue
			}
			c := streamCopy{member: member, group: s.RaftGroup, leads: s.Cluster.Leader == member,
				msgs: s.State.Msgs, first: s.State.FirstSeq, last: s.State.LastSeq}
			if c.msgs > 0 {
				c.firstAt = s.State.FirstTime
			}
			if s.Cluster.Leader != "" {
				c.members = append(c.members, s.Cluster.Leader)
			}
			for _, r := range s.Cluster.Replicas {
				if r != nil && !slices.Contains(c.members, r.Name) {
					c.members = append(c.members, r.Name)
				}
			}
			if s.Config != nil {
				c.keepsFor, c.dropsOnAcks = s.Config.MaxAge, s.Config.Retention != server.LimitsPolicy
			}
			out[s.Name] = c
		}
	}
	return out
}

// verdict is what two copies' counts say about the first of them.
type verdict struct {
	// compared is false where the two are not copies of one stream, or the
	// other's server is not in the group: nothing was learned.
	compared bool
	// missing is how many messages the other holds that this one doesn't.
	missing uint64
	// open is a lower count that proves nothing yet: the distance between the
	// two last sequences may be all of it.
	open bool
	// settles marks a loss that must stand for lookEvery to be one, since
	// whole copies of such a stream differ for a moment too.
	settles bool
}

// judge compares own with other at now (the package doc has the rule).
func judge(own, other streamCopy, now time.Time) verdict {
	if own.group == "" || own.group != other.group || !slices.Contains(own.members, other.member) {
		return verdict{}
	}
	v := verdict{compared: true}
	if other.msgs <= own.msgs {
		return v
	}
	more, apart := other.msgs-own.msgs, max(own.last, other.last)-min(own.last, other.last)
	if more <= apart {
		v.open = true
		return v
	}
	v.missing, v.settles = more-apart, own.dropsOnAcks
	skew := min(clockSkew, own.keepsFor/10)
	if v.settles || own.keepsFor == 0 || now.Sub(other.firstAt) < own.keepsFor-skew {
		return v
	}
	// The other's first message is about to expire: what is missing may be gone
	// from this copy's start by its own clock.
	if own.first <= other.first || v.missing > own.first-other.first {
		return v
	}
	if own.msgs > 0 && own.firstAt.Sub(other.firstAt) <= skew {
		return verdict{compared: true}
	}
	v.settles = true
	return v
}

// pair is a stream and one other member of its group.
type pair struct{ stream, member string }

// Short is a stream this member has held fewer messages of than another member
// for [lookEvery] or longer.
type Short struct {
	Stream string
	// Member is the one that holds the most more, and Missing how many.
	Member  string
	Missing uint64
	// Since is the first look that found it.
	Since time.Time
}

// difference is a loss found at every look since.
type difference struct {
	since   time.Time
	missing uint64
	// leads is whether this member led the stream at the last of them.
	leads bool
}

// record is what the looks so far found. It is not safe for concurrent use.
type record struct {
	differs map[pair]difference
	// handed is when a stream's lead was last handed to a member.
	handed map[pair]time.Time
	// asks is how often a stream's election may still ask again.
	asks map[string]int
}

func newRecord() *record {
	return &record{differs: map[pair]difference{}, handed: map[pair]time.Time{}, asks: map[string]int{}}
}

// handOver is a lead to give up.
type handOver struct {
	pair
	own, other, missing uint64
}

// look takes one other member's answer against this member's own copies: the
// leads to hand to it, and whether to ask it again at once.
func (r *record) look(own, others map[string]streamCopy, now time.Time) (hand []handOver, again bool) {
	r.forget(own)
	for stream, mine := range own {
		theirs := others[stream]
		v := judge(mine, theirs, now)
		p := pair{stream, theirs.member}
		switch {
		case !v.compared:
			// Not known is not whole: a difference already found stands.
			continue
		case v.open:
			if mine.leads && r.asks[stream] > 0 {
				r.asks[stream]--
				again = true
			}
			continue
		case v.missing == 0:
			delete(r.differs, p)
			continue
		}
		d, stood := r.differs[p]
		if !stood {
			d.since = now
		}
		d.missing, d.leads = v.missing, mine.leads
		r.differs[p] = d
		if !mine.leads || (v.settles && now.Sub(d.since) < lookEvery) {
			continue
		}
		if at, ok := r.handed[p]; ok && now.Sub(at) < handOverEvery {
			continue
		}
		r.handed[p] = now
		hand = append(hand, handOver{p, mine.msgs, theirs.msgs, v.missing})
	}
	return hand, again
}

// forget drops what was found of a stream this member no longer holds, or
// against a server its group no longer counts.
func (r *record) forget(own map[string]streamCopy) {
	for p := range r.differs {
		if mine, held := own[p.stream]; !held || (len(mine.members) > 0 && !slices.Contains(mine.members, p.member)) {
			delete(r.differs, p)
		}
	}
}

// unsettled is whether a difference has not stood for lookEvery yet, or is a
// leader's.
func (r *record) unsettled(now time.Time) bool {
	for _, d := range r.differs {
		if d.leads || now.Sub(d.since) < lookEvery {
			return true
		}
	}
	return false
}

// short is what has stood for lookEvery, one entry a stream, by name.
func (r *record) short(now time.Time) []Short {
	worst := map[string]Short{}
	for p, d := range r.differs {
		if now.Sub(d.since) < lookEvery {
			continue
		}
		at, ok := worst[p.stream]
		if !ok || d.missing > at.Missing || (d.missing == at.Missing && p.member < at.Member) {
			worst[p.stream] = Short{Stream: p.stream, Member: p.member, Missing: d.missing, Since: d.since}
		}
	}
	out := make([]Short, 0, len(worst))
	for _, s := range worst {
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Short) int { return strings.Compare(a.Stream, b.Stream) })
	return out
}
