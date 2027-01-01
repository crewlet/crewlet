package shortcopy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/words"
)

// Restored is a stream as a restore put it onto a cluster: what every copy of it has to hold.
type Restored struct {
	Stream string
	// State is what the broker answered the restore's end with, or for a stream that the restore made itself what its leader
	// had once every write was confirmed.
	State server.StreamState
	// Last is what it ended at once the restore had written its last, 0 where that is State's.
	Last    uint64
	Readers []RestoredReader
	// Owed is the messages that a reader hadn't confirmed: of a stream that drops what all have confirmed.
	Owed []Owed
	// Unlisted is whether nobody knows them, as in a backup that nats-server 2.14 wrote, which has its files and doesn't list its messages.
	Unlisted bool
}

// Owed is so many messages that were stored within expiryMargin, from Stored on. NEITHER ONE BY ONE, as a mailbox may hold millions, nor as one
// number, since the stream's age limit takes the oldest.
type Owed struct {
	Stored   time.Time
	Messages uint64
}

// OwedToo is owed with one more, stored then, which the stream has behind them.
func OwedToo(owed []Owed, stored time.Time) []Owed {
	if n := len(owed); n > 0 && stored.Sub(owed[n-1].Stored) < expiryMargin {
		owed[n-1].Messages++
		return owed
	}
	return append(owed, Owed{Stored: stored, Messages: 1})
}

// Unlisted names each of the streams in whose readers may lack some of what they are owed though every copy is whole, as the backup doesn't
// list it.
func Unlisted(in []Restored) (names []string) {
	for _, r := range in {
		if r.Unlisted {
			names = append(names, r.Stream)
		}
	}
	return names
}

// RestoredReader is a consumer that came with a stream: how far it had got, and how many servers keep that.
type RestoredReader struct {
	Name             string
	Acked, Delivered uint64 // the stream's sequences
	Given            bool   // whether it was given anything: Delivered is where it was to begin otherwise
	Copies           int
	// Ends is whether it is over once nobody has read through it for a while.
	Ends bool
	// Owed is the messages that it hadn't confirmed itself ([Restored.Owed]).
	Owed []Owed
}

// askedAgain is how long whoever is silent has before the servers are asked again, each time twice as long: a question can get lost, and a
// server that is busy answers late, whom more questions don't make faster.
const askedAgain = 2 * time.Second

// lookedAgain is how long after the last server's answer all are asked again, where what they said isn't enough yet.
const lookedAgain = 100 * time.Millisecond

// ShortRestored is a stream that isn't as it was restored on every server yet, and what is known to be missing, for people: which server has
// how much of it, and which reader isn't where it was.
type ShortRestored struct {
	Stream string
	Lacks  []string
}

// ShortOfRestored names each of the streams in that fewer than copies of the cluster's servers hold as it was restored, nil once none is
// left. servers is how many there are.
//
// BY EACH SERVER'S OWN COUNT, asked for now over system: the question that a running member asks the others ([asked]), with the readers.
// A stream's leader calls a follower current that has the log's entry and none of the messages: it knows better only once the
// follower's request for them has come, and the first one can be sent before the leader listens (nats-server v2.15.4, raft.go Peers,
// jetstream_cluster.go checkClusterInfo and monitorStream, which sends the snapshot first). ONE THAT DOESN'T ANSWER HOLDS NOTHING,
// whatever it said before: each look has answers of its own.
//
// ONE THAT IS SLOW IS WAITED FOR, for as long as ctx lasts, and only then is it silent: it says where thousands of readers are.
func ShortOfRestored(ctx context.Context, system *nats.Conn, in []Restored, copies, servers int) (short []ShortRestored, err error) {
	err = eachHolding(ctx, system, servers, func(said map[peerID]holding) bool {
		short = shortOf(in, said, copies)
		return len(short) == 0 || len(said) >= servers
	})
	if err != nil {
		return nil, err
	}
	return short, nil // Who didn't answer holds nothing.
}

// Without names each server that says itself, asked over system from now on, that it holds nothing of the stream: once so many as servers
// do, or as ctx ends, by the last word of each. ONE THAT DOESN'T ANSWER ISN'T NAMED: it may be one that hasn't heard of the stream's deletion.
func Without(ctx context.Context, system *nats.Conn, stream string, servers int) (names []string, err error) {
	err = eachHolding(ctx, system, servers, func(said map[peerID]holding) bool {
		names = names[:0]
		for _, is := range said {
			if _, holds := is.readers[stream]; !holds {
				names = append(names, is.server)
			}
		}
		return len(names) >= servers
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

// eachHolding asks every one of so many servers what it holds, with its readers, until enough is content with the last word of each, or
// ctx ends. enough is asked after each answer, and before the first.
func eachHolding(ctx context.Context, system *nats.Conn, servers int, enough func(said map[peerID]holding) bool) error {
	inbox := system.NewInbox()
	answers := make(chan *nats.Msg, 64)
	sub, err := system.ChanSubscribe(inbox, answers)
	if err != nil {
		return fmt.Errorf("shortcopy: ask the servers what they hold: %w", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	question := asked
	question.Consumer = true
	said, since := map[peerID]holding{}, map[peerID]bool{} // since is who answered since the last question.
	again := time.NewTimer(0)
	defer again.Stop()
	for term := askedAgain; !enough(said); {
		select {
		case <-ctx.Done():
			return nil
		case <-again.C:
			if err = askServer(system, countsAsked, everyServer, inbox, question); err != nil {
				return fmt.Errorf("shortcopy: ask the servers what they hold: %w", err)
			}
			again.Reset(term)
			clear(since)
			term *= 2
		case m := <-answers:
			var resp server.ServerAPIJszResponse
			if json.Unmarshal(m.Data, &resp) != nil || resp.Server == nil || resp.Data == nil || resp.Data.Disabled {
				continue
			}
			from := idOf(resp.Server.Name)
			said[from], since[from] = holdingIn(resp.Data, resp.Server.Name), true
			if len(since) >= servers {
				term = askedAgain
				again.Reset(lookedAgain)
			}
		}
	}
	return nil
}

// holding is what the server called so says it holds: its copies by stream, and how far each reader got, by every stream and name.
type holding struct {
	server  string
	copies  map[string]streamCopy
	readers map[string]map[string]*server.ConsumerInfo
	meta    *server.MetaClusterInfo // The group that keeps the cluster's list of streams, as this server knows it.
}

func holdingIn(info *server.JSInfo, name string) holding {
	is := holding{server: name, meta: info.Meta, readers: map[string]map[string]*server.ConsumerInfo{}}
	is.copies, _ = copiesIn(info, name)
	for _, account := range info.AccountDetails {
		if account == nil || account.Id != server.DEFAULT_GLOBAL_ACCOUNT {
			continue
		}
		for _, s := range account.Streams {
			readers := map[string]*server.ConsumerInfo{}
			for _, c := range s.Consumer {
				if c != nil {
					readers[c.Name] = c
				}
			}
			is.readers[s.Name] = readers
		}
	}
	return is
}

// shortOf names each of the streams in that fewer than copies of the servers that said something hold as it was restored.
//
// THEY ALSO HAVE TO AGREE: one that was written to since holds more than was restored, and all of its copies the same more. AGREEING ISN'T
// ENOUGH: were an empty copy to lead, the others would drop what that one lacks, and all agree on nothing.
func shortOf(in []Restored, said map[peerID]holding, copies int) (short []ShortRestored) {
	for _, r := range in {
		whole, unread := r.wholeOn(said) >= copies, r.unreadOn(said)
		if whole && len(unread) == 0 {
			continue
		}
		is := ShortRestored{Stream: r.Stream}
		if !whole {
			is.Lacks = r.lacksOn(said, copies)
		}
		if more := len(unread) - missingNamed; more > 0 {
			unread = append(unread[:missingNamed], "and "+words.Count(more, "more reader", "more readers"))
		}
		is.Lacks = append(is.Lacks, unread...)
		short = append(short, is)
	}
	return short
}

// lacksOn is what each server that said something has of r, where that is too little. COPIES THAT ARE EACH ENOUGH AND NOT ALIKE are all
// told, since nobody knows which one is right.
func (r Restored) lacksOn(said map[peerID]holding, copies int) (lacks []string) {
	var alike []string
	for _, is := range slices.SortedFunc(maps.Values(said), func(a, b holding) int { return strings.Compare(a.server, b.server) }) {
		c, holds := is.copies[r.Stream]
		end, least := r.wants(c)
		switch {
		case !holds:
			lacks = append(lacks, is.server+" has none of it")
		case c.moving:
			lacks = append(lacks, is.server+"'s copy is still joining its group or leaving it")
		case c.last < end:
			lacks = append(lacks, fmt.Sprintf("%s has it up to message %d of %d", is.server, c.last, end))
		case c.msgs < least:
			lacks = append(lacks, fmt.Sprintf("%s has %d of %s", is.server, c.msgs, words.Count(int(least), "message", "messages")))
		default:
			alike = append(alike, fmt.Sprintf("%s has %s up to %d in the group %s", is.server, words.Count(int(c.msgs), "message", "messages"), c.last, c.group))
		}
	}
	if len(said) < copies {
		lacks = append(lacks, words.Count(len(said), "server answered", "servers answered"))
	}
	if len(lacks) == 0 {
		return append([]string{"its copies aren't alike"}, alike...)
	}
	return lacks
}

// wholeOn is how many of the servers that said something hold all of r, and the same.
func (r Restored) wholeOn(said map[peerID]holding) (most int) {
	var enough []streamCopy
	for _, is := range said {
		if c, holds := is.copies[r.Stream]; holds && !c.moving && !r.lackedBy(c) {
			enough = append(enough, c)
		}
	}
	for _, full := range enough {
		alike := 0
		for _, c := range enough {
			if c.last == full.last && c.holdsOf(full) {
				alike++
			}
		}
		most = max(most, alike)
	}
	return most
}

// holdsOf is whether c, which ends where full does, holds the same, BUT FOR WHAT HAS EXPIRED ON ITS SERVER ALONE. Each goes by its own clock: where
// two are apart, and a message grows too old at least as often as that, no look ever finds their copies the same.
func (c streamCopy) holdsOf(full streamCopy) bool {
	if c.group != full.group {
		return false
	}
	if c.msgs == full.msgs && c.first == full.first {
		return true
	}
	if c.msgs >= full.msgs {
		return false
	}
	_, did := c.expired(full, full.msgs-c.msgs)
	return did
}

// lackedBy is whether c holds less of r than a copy has to ([Restored.wants]).
func (r Restored) lackedBy(c streamCopy) bool {
	end, least := r.wants(c)
	return c.last < end || c.msgs < least
}

// wants is where c, a copy that nobody but the restore has written since, has to end at least, and how many messages it has to have. A LATER
// WRITE EXCUSES NOTHING: it adds a message, and replaces at most the one before it under its key. WHAT MAY BE GONE:
//   - at the beginning, what was old enough for the stream's age limit;
//   - of a mailbox, what nobody is owed: each server drops by itself what all have acknowledged, and a backup can hold some of it still.
//     Where that doesn't list its messages, whatever lies below the furthest reader.
//
// WHOSE MESSAGES ARE MISSING it can't tell, where a copy hasn't dropped all that it may: each reader's own leader does ([Restored.unreadOn]).
func (r Restored) wants(c streamCopy) (end, least uint64) {
	was := r.State
	end = max(was.LastSeq, r.Last)
	if c.dropsOnAcks && !r.Unlisted && len(r.Readers) > 0 {
		return end, c.stillOwed(r.Owed)
	}
	may := uint64(0)
	if c.agedOut(was.FirstTime) && c.first > was.FirstSeq && (c.msgs > 0 || c.agedOut(was.LastTime)) {
		may += c.first - was.FirstSeq
	}
	if c.dropsOnAcks {
		given := uint64(0)
		for _, reader := range r.Readers {
			if reader.Given {
				given = max(given, reader.Delivered)
			}
		}
		if given >= was.FirstSeq {
			may += given - was.FirstSeq + 1
		}
	}
	return end, was.Msgs - min(may, was.Msgs)
}

// agedOut is whether the stream's age limit may have taken what was stored then from c.
func (c streamCopy) agedOut(stored time.Time) bool {
	return c.keepsFor > 0 && c.at.Sub(stored) >= c.keepsFor-expiryMargin
}

// stillOwed is how many of the messages owed c has to have.
func (c streamCopy) stillOwed(owed []Owed) (n uint64) {
	for _, some := range owed {
		if !c.agedOut(some.Stored) {
			n += some.Messages
		}
	}
	return n
}

// unreadOn is each reader of r that isn't on as many servers as keep it, where it was, OR ISN'T TO BE GIVEN ALL THAT IT IS OWED: a reader
// that was deleted takes its messages along, and one that is made anew in its place stands right and has nothing to read. Its leader
// counts them, by its own copy, and copies are alike ([Restored.wholeOn]). NEITHER BEHIND NOR AHEAD: nobody reads during a
// restore, and a copy from before it that is ahead would pass over messages once it leads. Only the age limit moves one, up to the first
// message that is left. One that was given nothing counts from zero where it isn't led. One that ends by itself may be over everywhere.
func (r Restored) unreadOn(said map[peerID]holding) (short []string) {
	for _, reader := range r.Readers {
		there, far := 0, 0
		var has, owed uint64 // by its leader
		led := false
		for _, some := range reader.Owed {
			owed += some.Messages
		}
		for _, is := range said {
			at := is.readers[r.Stream][reader.Name]
			if at == nil {
				continue
			}
			there++
			if at.Cluster == nil || at.Cluster.Leader == is.server {
				if counts, still := at.NumPending+uint64(at.NumAckPending), is.copies[r.Stream].stillOwed(reader.Owed); !led || counts >= still {
					led, has, owed = true, counts, still
				}
			}
			gone := max(is.copies[r.Stream].first, 1) - 1
			behind := at.AckFloor.Stream < reader.Acked || reader.Given && at.Delivered.Stream < reader.Delivered
			if !behind && at.AckFloor.Stream <= max(reader.Acked, gone) && at.Delivered.Stream <= max(reader.Delivered, gone) {
				far++
			}
		}
		switch {
		case far < reader.Copies && (there > 0 || !reader.Ends):
			short = append(short, fmt.Sprintf("its reader %s is where it was on %d of %s", reader.Name, far, words.Count(reader.Copies, "server", "servers")))
		case !led && owed > 0:
			short = append(short, "nobody leads its reader "+reader.Name)
		case has < owed:
			short = append(short, fmt.Sprintf("its reader %s has %d of its %s", reader.Name, has, words.Count(int(owed), "message", "messages")))
		}
	}
	return short
}
