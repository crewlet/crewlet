package jetstream

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// AN ACKNOWLEDGED WRITE PROVES THE LINK IT CROSSED, whatever the probe hears, WHERE NO MINORITY OF THE
// MEMBERS CAN HOLD MOST OF ITS STREAM'S COPIES ([provesReach]). The probe alone can't tell members cut
// off from most of the others, which this gate is for (ADR-0173), from a fleet in which one member no
// longer writes its list of streams: that one answers everybody's probe "not available" while every
// stream goes on. Members cut off get no such write acknowledged, so there the gate still falls.
//
// Only the link it crossed: a leaf's two links land on members of their own.

// proving is a client whose acknowledged writes prove links, its buckets' own among them. The
// asynchronous ones, which nothing on this client sends, prove none.
type proving struct {
	jetstream.JetStream
	links  func() []*dataPath
	copies *streamCopies
}

// DataWriter is a client of the queue's own connection whose writes prove the data path
// ([Queue.DataWrites]). It and [LeaseWriter] are TYPES OF THEIR OWN, so that the engine can't open its
// coordination on a client that proves nothing, or on the other one's.
type DataWriter struct{ proving }

// LeaseWriter is one of the lease connection ([Queue.LeaseWrites]).
type LeaseWriter struct{ proving }

// API is the one of the client whose writes these are, for whoever is handed this one ([jsapi.Of]).
func (p proving) API() (jsapi.API, error) { return jsapi.Of(p.JetStream) }

// writes runs one write, which answers the stream whose copies acknowledged it, empty where they
// didn't. That proves the links it began on, but for one whose proof was started anew meanwhile, its
// link another by then.
func (p proving) writes(write func() (stream string, err error)) error {
	links := p.links()
	began := make([]uint64, len(links))
	for i, d := range links {
		began[i] = d.proof()
	}
	stream, err := write()
	if err == nil && stream != "" && p.copies.prove(stream) {
		for i, d := range links {
			d.answer(began[i], nil)
		}
	}
	return err
}

func (p proving) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	var ack *jetstream.PubAck
	err := p.writes(func() (stream string, err error) {
		if ack, err = p.JetStream.PublishMsg(ctx, msg, opts...); err != nil {
			return "", err
		}
		if ack.Duplicate {
			return "", nil // Out of the leader's own memory: it asked no other copy.
		}
		return ack.Stream, nil
	})
	return ack, err
}

func (p proving) Publish(ctx context.Context, subject string, data []byte, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return p.PublishMsg(ctx, &nats.Msg{Subject: subject, Data: data}, opts...)
}

func (p proving) KeyValue(ctx context.Context, bucket string) (jetstream.KeyValue, error) {
	return p.bucket(p.JetStream.KeyValue(ctx, bucket)) //metaterm:bound the caller's, which this passes on
}

func (p proving) CreateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (jetstream.KeyValue, error) {
	return p.bucket(p.JetStream.CreateKeyValue(ctx, cfg)) //metaterm:bound the caller's, which this passes on
}

func (p proving) UpdateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (jetstream.KeyValue, error) {
	return p.bucket(p.JetStream.UpdateKeyValue(ctx, cfg)) //metaterm:bound the caller's, which this passes on
}

func (p proving) CreateOrUpdateKeyValue(ctx context.Context, cfg jetstream.KeyValueConfig) (jetstream.KeyValue, error) {
	return p.bucket(p.JetStream.CreateOrUpdateKeyValue(ctx, cfg)) //metaterm:bound the caller's, which this passes on
}

func (p proving) bucket(kv jetstream.KeyValue, err error) (jetstream.KeyValue, error) {
	if err != nil {
		return nil, err
	}
	return provingBucket{kv, p}, nil
}

// provingBucket is a bucket whose handle's own writes prove the client's links: nats.go sends them on
// the client it wraps, never through [proving.PublishMsg].
type provingBucket struct {
	jetstream.KeyValue
	client proving
}

// writes is [proving.writes] of the bucket's stream.
func (b provingBucket) writes(write func() error) error {
	return b.client.writes(func() (string, error) { return "KV_" + b.Bucket(), write() })
}

// puts is writes of a value, which answers its revision.
func (b provingBucket) puts(put func() (uint64, error)) (uint64, error) {
	var revision uint64
	err := b.writes(func() (err error) {
		revision, err = put()
		return err
	})
	return revision, err
}

func (b provingBucket) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return b.puts(func() (uint64, error) { return b.KeyValue.Put(ctx, key, value) })
}

func (b provingBucket) PutString(ctx context.Context, key, value string) (uint64, error) {
	return b.Put(ctx, key, []byte(value))
}

func (b provingBucket) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return b.puts(func() (uint64, error) { return b.KeyValue.Create(ctx, key, value, opts...) })
}

func (b provingBucket) Update(ctx context.Context, key string, value []byte, was uint64) (uint64, error) {
	return b.puts(func() (uint64, error) { return b.KeyValue.Update(ctx, key, value, was) })
}

func (b provingBucket) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	return b.writes(func() error { return b.KeyValue.Delete(ctx, key, opts...) })
}

func (b provingBucket) Purge(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	return b.writes(func() error { return b.KeyValue.Purge(ctx, key, opts...) })
}

// copiesReadAgain is when a stream's number of copies is read again. It changes with what the whole
// fleet has set, which [Queue.CopiesSet] tells of, and one reading is about a KiB of a satellite's link:
// some thirty streams in this time take a third of what the probe does.
const copiesReadAgain = 10 * time.Minute

// copiesHeardFor is how long a node goes by what the whole fleet has set once it hears no more of it:
// it is told every half minute, and four times in vain is a node that is cut off.
const copiesHeardFor = 2 * time.Minute

// copiesAskAgain is when a stream that nobody answered for is asked about again: each such asking takes
// a whole [dataPathBound], and what it waits for is a member's start or a stopped copy's repair.
const copiesAskAgain = time.Minute

// streamCopies is how many copies each stream keeps that this node writes to, AS ITS LEADER SAYS: a
// node's own `stream.replicas` says nothing of a stream that is there. Zero until it was read, so that a
// node which never heard proves its links by the probe alone. While the list of streams answers
// nobody, what was read last stands, but never for more copies than the whole fleet has set.
type streamCopies struct {
	mu sync.Mutex
	of map[string]copiesSaid
	// voters is how many members this node's own server counts, zero where it is none of them.
	voters int
	// set is how many copies the whole fleet has set for every stream, zero for none, and heard when this
	// node was told so last, zero where nobody tells it.
	set   int
	heard time.Time
}

type copiesSaid struct {
	copies int
	// on names the members that hold them.
	on []string
	// at is when it was read, and tried when that was last asked for, in vain too.
	at, tried time.Time
}

// due reports whether it is time to ask.
func (s copiesSaid) due() bool {
	return (s.at.IsZero() || time.Since(s.at) >= copiesReadAgain) &&
		(s.tried.IsZero() || s.tried.Equal(s.at) || time.Since(s.tried) >= copiesAskAgain)
}

// prove reports whether what stream's copies acknowledge proves a link, as last read; and has a stream
// that was never asked for be read.
func (c *streamCopies) prove(stream string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	said, asked := c.of[stream]
	if !asked {
		if c.of == nil {
			c.of = map[string]copiesSaid{}
		}
		c.of[stream] = said
	}
	if !c.heard.IsZero() && time.Since(c.heard) >= copiesHeardFor {
		return false
	}
	copies := c.atMost(said.copies)
	return copies > 0 && provesReach(copies, c.members())
}

// atMost is copies, or what the whole fleet has set where that is fewer.
func (c *streamCopies) atMost(copies int) int {
	if c.set > 0 {
		return min(copies, c.set)
	}
	return copies
}

// CopiesSet says how many copies the whole fleet has set for every stream, zero for nothing. Whoever
// says it once says it again, well within [copiesHeardFor].
//
// FEWER ARE GONE BY BEFORE THEY ARE READ: a member that is cut off reads none, and going by what it read
// last it would take a write to the one copy left, its own, for a proof that it reaches the others.
func (q *Queue) CopiesSet(copies int) { q.copies.goBy(copies) }

// goBy has each stream be read again where set is another number than before. WHAT WAS READ STANDS UNTIL
// THEN, cut to what was set meanwhile: while the list of streams answers nobody, none can be read, and
// every node of the fleet would prove nothing from then on.
func (c *streamCopies) goBy(set int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.heard = time.Now()
	if set == c.set {
		return
	}
	for stream, said := range c.of {
		c.of[stream] = copiesSaid{copies: c.atMost(said.copies), on: said.on}
	}
	c.set = set
}

// provesReach reports whether most of a stream's copies are always on a side that has most of the
// members: one that hasn't holds half of them at most.
func provesReach(copies, members int) bool { return copies/2+1 > members/2 }

// fewestMembers is what a broker is taken for that this node knows less of: a fleet has one member or
// at least three, and one that can be cut off isn't alone.
const fewestMembers = 3

// members is how many the broker has: as this node's own server counts them, and on one that is no
// member as many as the streams it writes to are kept on. That can be too few in a fleet that grew
// and left its streams where they were.
func (c *streamCopies) members() int {
	if c.voters > 0 {
		return c.voters
	}
	named := map[string]bool{}
	for _, said := range c.of {
		for _, member := range said.on {
			named[member] = true
		}
	}
	return max(len(named), fewestMembers)
}

// counted notes how many members this node's own server counts, but for a zero, which it says where it
// can't tell: what it counted last stands.
func (c *streamCopies) counted(voters int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if voters > 0 {
		c.voters = voters
	}
}

// learn has read ask for each stream that is due, the one tried longest ago first, until one isn't
// answered: THAT ONE WAITS ITS TURN from then on, so it keeps the others' numbers unread only once.
func (c *streamCopies) learn(read func(stream string) (copiesSaid, error)) {
	c.mu.Lock()
	tried := map[string]time.Time{}
	for stream, said := range c.of {
		if said.due() {
			tried[stream] = said.tried
		}
	}
	c.mu.Unlock()
	for _, stream := range slices.SortedFunc(maps.Keys(tried), func(a, b string) int {
		return cmp.Or(tried[a].Compare(tried[b]), strings.Compare(a, b))
	}) {
		said, err := read(stream)
		now := time.Now()
		c.mu.Lock()
		switch {
		case errors.Is(err, jetstream.ErrStreamNotFound):
			delete(c.of, stream)
		case err != nil:
			last := c.of[stream]
			last.tried = now
			c.of[stream] = last
		default:
			said.at, said.tried = now, now
			c.of[stream] = said
		}
		c.mu.Unlock()
		if err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
			return
		}
	}
}

// learnCopies reads what [streamCopies] lacks, once the fleet answered a probe: it answers this too then.
func (q *Queue) learnCopies(ctx context.Context) {
	ctx, done := context.WithTimeout(ctx, dataPathBound)
	defer done()
	q.copies.counted(q.embedded.voters())
	q.copies.learn(func(stream string) (copiesSaid, error) {
		info, err := jsprovision.LookupStream(ctx, q.js, stream)
		if err != nil {
			return copiesSaid{}, err
		}
		return copiesSaidBy(info), nil
	})
}

// copiesSaidBy is the copies of a stream whose leader gave info: those that acknowledge a write, or as
// many as it is to keep where it still gives some up.
func copiesSaidBy(info *jetstream.StreamInfo) copiesSaid {
	said := copiesSaid{copies: min(info.Config.Replicas, votingCopies(info.Cluster))}
	if on := info.Cluster; on != nil {
		said.on = append(said.on, on.Leader)
		for _, other := range on.Replicas {
			said.on = append(said.on, other.Name)
		}
	}
	return said
}

// votingCopies is how many copies of a stream there are, as its leader says. One that is still being made
// is pending: it is given what the others have, and acknowledges nothing until it has it all.
func votingCopies(on *jetstream.ClusterInfo) int {
	copies := 1
	if on != nil {
		for _, other := range on.Replicas {
			if !other.Pending {
				copies++
			}
		}
	}
	return copies
}

// DataWrites is js, a client of this queue's own connection, with each write acknowledged through it
// proving the data path.
func (q *Queue) DataWrites(js jetstream.JetStream) DataWriter {
	return DataWriter{proving{js, q.dataLinks, &q.copies}}
}

// LeaseWrites is js, a client of the lease connection ([Queue.DialLeases]), with each write
// acknowledged through it proving the lease link; on a member the data path too, since both
// connections end in this process's own server.
func (q *Queue) LeaseWrites(js jetstream.JetStream) LeaseWriter {
	return LeaseWriter{proving{js, q.leaseLinks, &q.copies}}
}

// leaseLinks is the links a write on the lease connection crosses.
func (q *Queue) leaseLinks() []*dataPath {
	q.mu.Lock()
	defer q.mu.Unlock()
	links := []*dataPath{q.leasePath}
	if q.embedded != nil && !q.embedded.leaf {
		links = append(links, q.path)
	}
	return started(links)
}

// dataLinks is the data path, once its probe has started.
func (q *Queue) dataLinks() []*dataPath {
	q.mu.Lock()
	defer q.mu.Unlock()
	return started([]*dataPath{q.path})
}

// started is those of links whose probe has started.
func started(links []*dataPath) []*dataPath {
	var is []*dataPath
	for _, d := range links {
		if d != nil {
			is = append(is, d)
		}
	}
	return is
}
