package shortcopy

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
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
}

// RestoredReader is a consumer that came with a stream: how far it had got, and how many servers keep that.
type RestoredReader struct {
	Name             string
	Acked, Delivered uint64 // the stream's sequences
	Given            bool   // whether it was given anything: Delivered is where it was to begin otherwise
	Copies           int
	// Ends is whether it is over once nobody has read through it for a while.
	Ends bool
}

// restoredLook is how long one look waits for the servers' answers: a round trip and a count, on machines whose disks are busy
// with the restore. Whoever asks looks again.
const restoredLook = 2 * time.Second

// ShortOfRestored names each of the streams in that fewer than copies servers hold as it was restored, nil once none is left.
//
// BY EACH SERVER'S OWN COUNT, asked for now over system: the question that a running member asks the others ([asked]), with the readers.
// A stream's leader calls a follower current that has the log's entry and none of the messages: it knows better only once the
// follower's request for them has come, and the first one can be sent before the leader listens (nats-server v2.15.4, raft.go Peers,
// jetstream_cluster.go checkClusterInfo and monitorStream, which sends the snapshot first). ONE THAT DOESN'T ANSWER HOLDS NOTHING,
// whatever it said before: each look has answers of its own.
func ShortOfRestored(ctx context.Context, system *nats.Conn, in []Restored, copies int) (short []string, err error) {
	err = eachHolding(ctx, system, func(said map[peerID]holding) bool {
		short = shortOf(in, said, copies)
		return len(short) == 0
	})
	if err != nil {
		return nil, err
	}
	return short, nil // Who didn't answer holds nothing.
}

// Without names each server that says itself, asked for now over system, that it holds nothing of the stream, and stops asking once
// that many do. ONE THAT DOESN'T ANSWER ISN'T NAMED: it may be one that hasn't heard of the stream's deletion.
func Without(ctx context.Context, system *nats.Conn, stream string, servers int) (names []string, err error) {
	err = eachHolding(ctx, system, func(said map[peerID]holding) bool {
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

// eachHolding asks every server what it holds, with its readers, until enough answered or restoredLook is over. enough is asked after each
// answer, and before the first.
func eachHolding(ctx context.Context, system *nats.Conn, enough func(said map[peerID]holding) bool) error {
	ctx, cancel := context.WithTimeout(ctx, restoredLook)
	defer cancel()
	inbox := system.NewInbox()
	answers, err := system.SubscribeSync(inbox)
	if err != nil {
		return fmt.Errorf("shortcopy: ask the servers what they hold: %w", err)
	}
	defer func() { _ = answers.Unsubscribe() }()
	question := asked
	question.Consumer = true
	if err = askServer(system, countsAsked, everyServer, inbox, question); err != nil {
		return fmt.Errorf("shortcopy: ask the servers what they hold: %w", err)
	}
	said := map[peerID]holding{}
	for !enough(said) {
		m, err := answers.NextMsgWithContext(ctx)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			return fmt.Errorf("shortcopy: ask the servers what they hold: %w", err)
		}
		var resp server.ServerAPIJszResponse
		if json.Unmarshal(m.Data, &resp) == nil && resp.Server != nil && resp.Data != nil && !resp.Data.Disabled {
			said[idOf(resp.Server.Name)] = holdingIn(resp.Data, resp.Server.Name)
		}
	}
	return nil
}

// holding is what the server called so says it holds: its copies by stream, and how far each reader got, by every stream and name.
type holding struct {
	server  string
	copies  map[string]streamCopy
	readers map[string]map[string]*server.ConsumerInfo
}

func holdingIn(info *server.JSInfo, name string) holding {
	is := holding{server: name, readers: map[string]map[string]*server.ConsumerInfo{}}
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
func shortOf(in []Restored, said map[peerID]holding, copies int) (short []string) {
	for _, r := range in {
		if r.wholeOn(said) < copies || !r.readOn(said) {
			short = append(short, r.Stream)
		}
	}
	return short
}

// wholeOn is how many of the servers that said something hold all of r, and the same.
func (r Restored) wholeOn(said map[peerID]holding) int {
	type counted struct {
		group             string
		msgs, first, last uint64
	}
	alike, most := map[counted]int{}, 0
	for _, is := range said {
		c, holds := is.copies[r.Stream]
		if !holds || c.moving || r.lackedBy(c) {
			continue
		}
		same := counted{c.group, c.msgs, c.first, c.last}
		alike[same]++
		most = max(most, alike[same])
	}
	return most
}

// lackedBy is whether c holds less of r than a copy may that nobody but the restore has written since. A LATER WRITE EXCUSES NOTHING: it
// adds a message, and replaces at most the one before it under its key. WHAT MAY BE GONE:
//   - at the beginning, what was old enough for the stream's age limit;
//   - of a mailbox, what one of its readers had been given: each server drops by itself what all have acknowledged.
func (r Restored) lackedBy(c streamCopy) bool {
	was := r.State
	if c.last < max(was.LastSeq, r.Last) {
		return true
	}
	may := uint64(0)
	expired := func(stored time.Time) bool { return c.keepsFor > 0 && c.at.Sub(stored) >= c.keepsFor-expiryMargin }
	if expired(was.FirstTime) && c.first > was.FirstSeq && (c.msgs > 0 || expired(was.LastTime)) {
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
	return was.Msgs > c.msgs && was.Msgs-c.msgs > may
}

// readOn is whether each reader of r is on as many servers as keep it, where it was. NEITHER BEHIND NOR AHEAD: nobody reads during a
// restore, and a copy from before it that is ahead would pass over messages once it leads. Only the age limit moves one, up to the first
// message that is left. One that was given nothing counts from zero where it isn't led. One that ends by itself may be over everywhere.
func (r Restored) readOn(said map[peerID]holding) bool {
	return !slices.ContainsFunc(r.Readers, func(reader RestoredReader) bool {
		there, far := 0, 0
		for _, is := range said {
			at := is.readers[r.Stream][reader.Name]
			if at == nil {
				continue
			}
			there++
			gone := max(is.copies[r.Stream].first, 1) - 1
			behind := at.AckFloor.Stream < reader.Acked || reader.Given && at.Delivered.Stream < reader.Delivered
			if !behind && at.AckFloor.Stream <= max(reader.Acked, gone) && at.Delivered.Stream <= max(reader.Delivered, gone) {
				far++
			}
		}
		return far < reader.Copies && (there > 0 || !reader.Ends)
	})
}
