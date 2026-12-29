// How this package reads a whole bucket: ONE ORDERED PASS over the stream leader's own copy
// ([passReader]), carrying each key with its value and filtered at the broker, CERTIFIED
// against the leader's per-subject key index ([certify]). Never a key listing plus a Get per
// key (a round trip per key on top of a consumer per call), and never the batched direct
// read, which any replica answers. The argument is the package doc's: "Every listing is ONE
// CERTIFIED PASS, and never the client's ListKeys", "A pass cannot tell that it is complete,
// so it is certified", "A pass is read from the leader's own copy" and "The batched direct
// read, and why it is not here", which a reintroduction of that read must answer.

package kv

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
)

// eachEntry hands visit the latest revision of every LIVE key in a bucket — key
// AND value together — once per key, in key order. A visit's error stops the
// walk and is returned unwrapped, so a caller keeps its own vocabulary. Deletes
// are filtered: no caller sees a tombstone.
func eachEntry(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue,
	visit func(jetstream.KeyValueEntry) error) error {

	return eachEntryUnder(ctx, js, kv, jetstream.AllKeys, kv.Bucket(), visit)
}

// eachEntryUnder is [eachEntry] over the keys matching one filter, which the
// BROKER applies: a key is a subject token path (coord/keys.go), and the
// positions register holds eight classes a whole-bucket walk would move on
// every read of one.
//
// The filter is in the KEY's vocabulary ("floor.>", not "$KV.crewlet_x.floor.>")
// and has no default: an empty filter read as "everything" would decode eight
// classes as one. The index read narrows by the same filter, so both halves of
// a listing answer about the same keys. `what` names the LISTING, not the
// bucket, in "read <what>", since eight classes share one bucket. `js` carries
// both leader reads: the index ([keysUnder]) and each certifying read
// ([leaderReader]).
func eachEntryUnder(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue,
	keys, what string, visit func(jetstream.KeyValueEntry) error) error {

	return eachEntryUnderAny(ctx, js, kv, []string{keys}, what, visit)
}

// eachEntryUnderAny is [eachEntryUnder] over the keys matching any of several
// filters, in ONE pass: several classes of one bucket read together cost one
// index read and one pass, never one each, and the pass is one read of every
// row it hands on.
func eachEntryUnderAny(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue,
	keys []string, what string, visit func(jetstream.KeyValueEntry) error) error {

	// Resolved BEFORE the pass, though only a listing that lost a key uses it: a
	// client on an API this engine does not speak is a wiring error, never an outage.
	read, err := newLeaderReader(js, kv)
	if err != nil {
		return fmt.Errorf("coord/kv: read %s: %w", what, err)
	}
	return listUnder(ctx, js, read, kv, keys, what, false, visit)
}

// listHeadersUnder is [eachEntryUnder] over a pass delivering each key's
// headers alone: what a key's writer stated of it, never its value. A key the pass
// missed is still read WHOLE by [certify], value and headers, from the leader.
func listHeadersUnder(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue,
	keys, what string, visit func(jetstream.KeyValueEntry) error) error {

	read, err := newLeaderReader(js, kv)
	if err != nil {
		return fmt.Errorf("coord/kv: read %s: %w", what, err)
	}
	return listUnder(ctx, js, read, kv, []string{keys}, what, true, visit)
}

// listUnder is [eachEntryUnder] with its reads by key handed in, so a test can point
// them somewhere the index read does not go; headers passes over the keys' headers
// alone ([listHeadersUnder]).
func listUnder(ctx context.Context, js jetstream.JetStream, read *leaderReader, kv jetstream.KeyValue,
	keys []string, what string, headers bool, visit func(jetstream.KeyValueEntry) error) error {

	held, err := answerUnder(ctx, js, read, kv, keys, what, headers)
	if err != nil {
		return err
	}
	return visitLive(held.latest, visit)
}

// answer is what a listing found: each key's newest message, markers included.
type answer struct {
	latest map[string]jetstream.KeyValueEntry
	// upTo is the stream's last revision as the listing began: whatever was written
	// by then is in latest, or something newer on its key is.
	upTo uint64
}

// answerUnder is a listing's answer: the leader's key index, a pass over the leader's own
// copy ([passReader]), and a read by key of what the index names and the pass did not
// deliver. The index first, and never beside the pass: a key it names has a message as the
// listing begins, and its reply would wait behind whatever the pass delivers.
//
// A PASS THAT DID NOT COME TO ITS END IS THROWN AWAY and another made, on an index of its
// own, which waits an election out. After [passesMost] every key is read by itself, said
// once in the log. BUT NOT WHERE A LEADER BEFORE THIS ONE MAY STILL ANSWER, as a pass it was
// met in ([jsapi.ErrLedBefore]) or an answer older than its pass ([errUnproven]) says one
// does, and a member that is away says one may ([jsapi.Index]): an answer for one key does not
// say whose copy it is. More passes are made then ([passesFor]), and past that the listing is
// unavailable.
func answerUnder(ctx context.Context, js jetstream.JetStream, read *leaderReader, kv jetstream.KeyValue,
	keys []string, what string, headers bool) (answer, error) {

	if len(keys) == 0 {
		return answer{}, fmt.Errorf("coord/kv: read %s names no filter, and none is read as every key", what)
	}
	p, ok := kv.(passReader)
	if !ok {
		return answer{}, fmt.Errorf("coord/kv: read %s: %s is not a bucket settled where it was opened, "+
			"so nothing passes over its leader's copy", what, kv.Bucket())
	}
	// It bounds the making of passes and no pass: one that delivers is never cut by it.
	making, cancel := context.WithTimeout(ctx, passesFor(ctx, js))
	defer cancel()
	var (
		last  error // why the pass before is not the answer
		older bool  // another server answers as the leader too, from an older copy
	)
	for made := 1; ; made++ {
		if made > passesMost {
			if err := pauseFor(making, betweenPasses); err != nil {
				return answer{}, unavailable("read "+what, fmt.Errorf("%w after %d passes, the last: %w", err, made-1, last))
			}
		}
		names, index, err := indexUnder(ctx, js, kv, keys, what)
		if err != nil {
			return answer{}, err
		}
		latest, err := p.passUnder(ctx, keys, headers, index)
		past := index.Last
		lost, other := errors.Is(err, jsapi.ErrPassLost), errors.Is(err, jsapi.ErrOtherCopy)
		older = older || errors.Is(err, jsapi.ErrLedBefore)
		switch {
		case lost && (older || made < passesMost || !index.Settled), other && (older || made < passesMost && !index.Settled):
			last = err
			continue
		case lost, other:
			// A SERVER THAT MAKES NO SUCH PASS ([jsapi.ErrOtherCopy]) has its keys read here
			// whoever may answer, at once or after [passesMost]: held to a pass, it would
			// list nothing for as long as a member is away.
			read.wholly.Do(func() {
				slog.WarnContext(ctx, "coordination_listing_read_key_by_key", "bucket", kv.Bucket(), "listing", what,
					"passes", made, "error", err)
			})
			latest, past = map[string]jetstream.KeyValueEntry{}, 0
		case err != nil:
			return answer{}, unavailable("read "+what, err)
		}
		err = certify(ctx, read, what, latest, names, past)
		if errors.Is(err, errUnproven) {
			last, older = err, true
			continue
		}
		if err != nil {
			return answer{}, err
		}
		return answer{latest: latest, upTo: index.Last}, nil
	}
}

// passesMost is how many passes a listing makes before it reads every key from the
// leader by itself. Three: a pass is lost to a leader that moves or a connection that
// drops, once each time, and a third one lost says that passes do not get through here.
const passesMost = 3

// passesFor is how long after a listing began it still begins a pass past [passesMost]: as
// long as a read of the leader is asked ([jsprovision.ReadBounded]), which is the client's
// own bound for a caller without a deadline, and [jsprovision.LookupBudget] at most.
func passesFor(ctx context.Context, js jetstream.JetStream) time.Duration {
	if _, set := ctx.Deadline(); set {
		return jsprovision.LookupBudget
	}
	return min(js.Options().DefaultTimeout, jsprovision.LookupBudget)
}

// betweenPasses is the pause before each pass past [passesMost], made only where the
// leader before may still answer. A tenth of the second in which one that is back hears of
// the next (nats-server raft.go, hbInterval), so a listing waits little longer than that.
const betweenPasses = 100 * time.Millisecond

// pauseFor waits d, or answers why ctx ended.
func pauseFor(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// watchWalk is a pass NOTHING certifies — the marker sweep's — over a watcher
// it opens and stops on every return, so no early return leaks one.
//
// HEADERS ONLY ([headerWatcher]): every sweep decides on a key's operation,
// revision and instant, never its value, and a bucket of activation bodies or
// run logs walked whole moves megabytes across a link for nothing.
func watchWalk(ctx context.Context, kv jetstream.KeyValue, keys, what string) (map[string]jetstream.KeyValueEntry, error) {
	h, ok := kv.(headerWatcher)
	if !ok {
		return nil, fmt.Errorf("coord/kv: read %s: %s is not a bucket settled where it was opened, "+
			"so nothing watches its headers alone", what, kv.Bucket())
	}
	// Markers included: the sweep is after them.
	w, err := h.watchHeaders(ctx, []string{keys}, passIdle)
	if err != nil {
		return nil, unavailable("read "+what, err)
	}
	defer func() { _ = w.Stop() }()
	return passOver(ctx, w, what, passIdle)
}

// passOver is one walk over an ordered ephemeral consumer, which any member's copy may
// serve, answering the newest revision it saw of each key, markers included (a key
// deleted mid-pass arrives as its value, then its marker). A closed channel is a
// failure. It ENDS on the nil entry, or after quiet without a delivery: a marker the
// sweep misses goes next tick, and the nil entry NEVER comes for a pass whose pending
// messages were all removed (aged, purged, swept) before it reached them, so waiting
// would hold a deadline-free caller and a server-side consumer for ever.
func passOver(ctx context.Context, w jetstream.KeyWatcher, what string,
	quiet time.Duration) (map[string]jetstream.KeyValueEntry, error) {

	latest := map[string]jetstream.KeyValueEntry{}
	// Re-armed by each delivery.
	still := time.NewTimer(quiet)
	defer still.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, unavailable("read "+what, ctx.Err())
		case <-still.C:
			// QUIET for a whole quiet: waiting on removed messages or a
			// consumer that stopped delivering.
			return latest, nil
		case kve, ok := <-w.Updates():
			if !ok {
				return nil, unavailable("read "+what, errors.New("listing ended early"))
			}
			// nil marks the end of the initial values.
			if kve == nil {
				return latest, nil
			}
			keep(latest, kve)
			still.Reset(quiet)
		}
	}
}

// passIdle is how long a pass may go without a word from its consumer in process before
// it is ended; across a link it grows by the crossing of the largest value the pass may
// deliver ([settledBucket.quiet]).
//
// Five seconds is the client's own idleness interval for an ordered consumer
// (nats.go js.go orderedHeartbeatsInterval), where the broker calls it idle. Shorter, a
// busy server's pause throws a listing's pass away; longer, a lost one holds its caller
// longer. A cost bound, never a correctness one.
const passIdle = 5 * time.Second

// keep records kve unless the listing already holds a newer revision of its
// key. A pass delivers in stream order, so its later delivery IS the newer one;
// the comparison keeps the rule from depending on that.
func keep(latest map[string]jetstream.KeyValueEntry, kve jetstream.KeyValueEntry) {
	if prev, seen := latest[kve.Key()]; seen && prev.Revision() > kve.Revision() {
		return
	}
	latest[kve.Key()] = kve
}

// indexUnder is [keysUnder] of any of several filters, in ONE index read: under the
// filter itself where there is one, else under every key, keeping those a filter
// matches. The index carries names, never values, so the wider read costs the other
// classes' names alone, where a read per filter would cost a request each.
func indexUnder(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue,
	keys []string, what string) (names []string, index jsapi.Index, err error) {

	under := jetstream.AllKeys
	if len(keys) == 1 {
		under = keys[0]
	}
	names, index, err = keysUnder(ctx, js, kv, under, !slices.Contains(keys, jetstream.AllKeys))
	if err != nil {
		return nil, jsapi.Index{}, unavailable("read "+what, fmt.Errorf("read its key index to certify the pass: %w", err))
	}
	if len(keys) > 1 {
		names = slices.DeleteFunc(names, func(name string) bool {
			return !slices.ContainsFunc(keys, func(filter string) bool {
				return server.SubjectMatchesFilter(name, filter)
			})
		})
	}
	return names, index, nil
}

// keysUnder reads the stream's per-subject index: every key under the filter with a message
// as the stream leader answers, and what it says of itself then, a request a page, each asked
// again while nobody answers it ([jsapi.Leader.Index]). newest asks beside it for the subject
// of the bucket's newest message ([jsapi.Index.Newest]), for a pass that would not meet that
// message by itself, as one over every key does.
//
// An answer naming NO LEADER is asked again too, and never taken: it is one member's own copy
// while its group elects, and can name less than the quorum committed. An election past the
// page's bound fails the listing ([jsapi.ErrLeaderless]). A solo broker and an R1 stream name
// the server that answered, so only a replicated group between leaders is waited for.
func keysUnder(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue, keys string, newest bool) (
	[]string, jsapi.Index, error) {

	leader, err := jsapi.NewLeader(js, bucketStream(kv))
	if err != nil {
		return nil, jsapi.Index{}, err
	}
	pre := bucketSubjects(kv)
	var names []string
	read := leader.Index
	if newest {
		read = leader.IndexAndNewest
	}
	index, err := read(ctx, pre+keys, func(subjects map[string]uint64) error {
		for subject := range subjects {
			key, ok := strings.CutPrefix(subject, pre)
			if !ok {
				// The filter begins with the prefix, so a subject without it
				// is a broker answering something else; dropping it would be
				// the silent short answer this file exists to prevent.
				return fmt.Errorf("the key index answered %q, which is not under %q", subject, pre)
			}
			names = append(names, key)
		}
		return nil
	})
	if err != nil {
		return nil, jsapi.Index{}, err
	}
	return names, index, nil
}

// leaderInfo is stream's info as its LEADER answered it (a lease bucket's last
// write, the store's clock), asked as a metadata read ([jsprovision.ReadBounded]).
//
// ASKED AGAIN WHILE NOBODY ANSWERS: only the leader answers (jetstream_api.go
// jsStreamInfoRequest), so a member that still believes in a lost leader drops
// the request, and one request would wait out its caller's deadline or the
// client's five-second default where a retry reaches the new leader; a late
// request stays listened for while the next is out. A caller with no deadline
// is held to those five seconds. AND WHILE THE GROUP HAS NO LEADER, when each
// member answers its own copy: its sequence and clock are not the leader's. A
// HANDLE OF EACH REQUEST'S OWN, because they can be out together and the client
// caches each reply on its handle with no lock (lane.stream's reason).
func leaderInfo(ctx context.Context, js jetstream.JetStream, stream string) (*jetstream.StreamInfo, error) {
	return jsprovision.ReadBounded(ctx, js.Options().DefaultTimeout, func(ctx context.Context) (*jetstream.StreamInfo, error) {
		// js.Stream is itself the info request: the handle carries what it
		// just fetched, the server's timestamp among it.
		s, err := js.Stream(ctx, stream)
		if err != nil {
			return nil, err
		}
		info := s.CachedInfo()
		switch {
		case info == nil:
			return nil, fmt.Errorf("the answer to a read of %s's info carried none", stream)
		case info.Cluster != nil && info.Cluster.Leader == "":
			return nil, jsapi.LeaderlessInfo()
		}
		return info, nil
	}, nil)
}

// errUndecodableHeaders is a message the leader holds whose headers do not
// decode, so nothing can say whether it is a value or a marker.
//
// A fact about the STORED message, not the read: the leader answers the same
// bytes until the key is rewritten. No writer here stores one (the client
// encodes every header), so it was published raw or corrupted. Every read
// answers it as unknown, except the custody claim, for which an unreadable
// record is a definite answer about one batch ([coord.ErrCustodyUndecidable]):
// read as an outage it would stop every batch the keeper settles after it.
var errUndecodableHeaders = errors.New("the leader holds a message whose headers do not decode")

// certify reads into latest, from the leader, every key the index named that the pass
// did not deliver: one written again before its turn, one that went since the index read
// (aged, purged, swept), and every one where no pass came to its end. One the leader still
// names and cannot read is an error ([jsapi.ErrUnread]), and anything else fails the listing.
//
// past is the revision the pass reached, or 0 where none came to its end. What a pass missed
// was written over since or is gone, so its answer is newer, or that there is none by an
// index that reaches past ([leaderReader.gone]). Any other is one of a leader before this
// one ([errUnproven]).
func certify(ctx context.Context, read *leaderReader, what string,
	latest map[string]jetstream.KeyValueEntry, indexed []string, past uint64) error {

	missed := slices.DeleteFunc(slices.Clone(indexed), func(key string) bool {
		_, delivered := latest[key]
		return delivered
	})
	found, err := read.each(ctx, missed)
	if err != nil {
		return unavailable("read "+what, err)
	}
	for _, kve := range found {
		if kve.Revision() <= past {
			return errUnproven
		}
		latest[kve.Key()] = kve
	}
	if past == 0 || len(found) == len(missed) {
		return nil
	}
	gone, err := read.gone(ctx, slices.DeleteFunc(missed, func(key string) bool { return latest[key] != nil }), past)
	switch {
	case err != nil:
		return unavailable("read "+what, err)
	case !gone:
		return errUnproven
	}
	return nil
}

// errUnproven is a key its pass missed, answered as no newer than the pass, or as holding
// nothing by an index that ends before it: what a leader that was replaced answers ([certify]).
var errUnproven = errors.New("coord/kv: a key its pass missed was answered as a leader that was replaced would")

// leaderReader reads a key's newest message from the stream LEADER, decoded as
// the bucket handle decodes an entry: the bucket's half of [jsapi.Leader], the
// one leader read the engine shares.
//
// NOT the bucket handle's Get, nor the client's GetLastMsgForSubject: on these
// buckets both are a direct get any replica may answer (package doc, "Every
// single-key read is the leader's"), and the client picks the API from the
// stream's allow_direct flag alone.
type leaderReader struct {
	leader *jsapi.Leader
	bucket string
	pre    string // the subject prefix a key is written under

	// holding and pace are the bucket's ([settledBucket]): each read waits
	// as its key's class says ([leaderReader.leaderFor]). A bucket opened
	// elsewhere declares none, and every read keeps the term.
	holding holding
	pace    time.Duration
	// wholly says once a bucket that a listing read every key by itself
	// ([answerUnder]).
	wholly *sync.Once
	// size is a value size the caller knows from a record naming it
	// ([sizedReader]), in place of the class's bound; 0 reads by class.
	size int
}

// each is the newest message of each of keys that the leader holds one for, read by key.
//
// ACROSS A LINK a value given its own crossing ([leaderReader.leaderFor]) is read by
// itself: beside another it would take both's, and be asked for again.
func (r *leaderReader) each(ctx context.Context, keys []string) ([]jetstream.KeyValueEntry, error) {
	var alone []string
	if r.pace > 0 {
		keys = slices.DeleteFunc(slices.Clone(keys), func(key string) bool {
			if r.holding.of(key).reply == replyTerm {
				return false
			}
			alone = append(alone, key)
			return true
		})
	}
	found, err := r.atOnce(ctx, keys, readsAtOnce)
	if err != nil {
		return nil, err
	}
	one, err := r.atOnce(ctx, alone, 1)
	return append(found, one...), err
}

// atOnce is [leaderReader.each] with so many of its reads out at a time. The first that
// fails ends it.
func (r *leaderReader) atOnce(ctx context.Context, keys []string, out int) ([]jetstream.KeyValueEntry, error) {
	held := make([]jetstream.KeyValueEntry, len(keys))
	reads, within := errgroup.WithContext(ctx)
	reads.SetLimit(out)
	for i, key := range keys {
		reads.Go(func() error {
			kve, err := r.last(within, key)
			switch {
			case errors.Is(err, jetstream.ErrKeyNotFound):
				return nil
			case err != nil:
				return fmt.Errorf("read %q, which the pass did not deliver: %w", key, err)
			}
			held[i] = kve
			return nil
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(held, func(kve jetstream.KeyValueEntry) bool { return kve == nil }), nil
}

// gone reports whether the stream holds nothing on any of keys, by an index of its leader that
// reaches past. A LEADER THAT WAS REPLACED HOLDS NOTHING on a key written since, too, and its
// index ends before that. What it names and its end are one answer ([jsapi.Leader.SubjectCount]),
// so this is as definite as the index that named the keys.
//
// NOT ANOTHER PASS over them: one misses a key that is written again before its turn, as the
// first did, so what it does not deliver may be held.
func (r *leaderReader) gone(ctx context.Context, keys []string, past uint64) (bool, error) {
	var held atomic.Bool // or may be: by a copy that ends before past
	reads, within := errgroup.WithContext(ctx)
	reads.SetLimit(readsAtOnce)
	for _, key := range keys {
		reads.Go(func() error {
			named, last, err := r.leader.SubjectCount(within, r.pre+key)
			if err != nil {
				return fmt.Errorf("read whether %q, which the pass did not deliver, is gone: %w", key, err)
			}
			if named > 0 || last < past {
				held.Store(true)
			}
			return nil
		})
	}
	err := reads.Wait()
	return err == nil && !held.Load(), err
}

// readsAtOnce is how many keys a listing asks its leader for at a time. Sixteen: a
// server answers at most so many requests at once that reach it through another member
// or a link (v2.15.4 server/jetstream_api.go, maxProcs), so more would wait there; and a
// link's round trip is then shared by sixteen keys, where one after another a few
// hundred keys were past any caller's deadline.
const readsAtOnce = 16

// newLeaderReader addresses the leader reads of kv's stream in the API js
// speaks, each given the time its key's class says ([leaderReader.leaderFor]).
func newLeaderReader(js jetstream.JetStream, kv jetstream.KeyValue) (*leaderReader, error) {
	leader, err := jsapi.NewLeader(js, bucketStream(kv))
	if err != nil {
		return nil, err
	}
	r := &leaderReader{leader: leader, bucket: kv.Bucket(), pre: bucketSubjects(kv), wholly: new(sync.Once)}
	if b, ok := kv.(settledBucket); ok {
		r.holding, r.pace, r.wholly = b.holding, b.pace, b.wholly
	}
	return r, nil
}

// leaderFor is the leader a read of key asks: a reply as large as the value
// the caller named ([sizedReader]) is given its arrival (jsapi's
// Leader.Carrying); else key's class decides, at its bound plus
// [kvHeaderBytes] and the bucket's pace: a deciding class its crossing alone
// (Leader.Deciding, what [Reach.readCrossing] counts for a run's value), a
// carrying class its arrival, a class read at the term nothing more.
//
// THE CROSSING ALONE for a deciding class, never the handling: a request a
// member dropped across an election is asked again two seconds later, inside
// the shortest caller budget (five seconds in process), which counting the
// handling would push past (jsapi's Leader.Deciding).
func (r *leaderReader) leaderFor(key string) *jsapi.Leader {
	if r.size > 0 {
		return r.leader.Carrying(r.size+kvHeaderBytes, r.pace)
	}
	return r.timed(r.holding.of(key))
}

// timed is the leader a read of a value of class c asks ([leaderReader.leaderFor]).
func (r *leaderReader) timed(c class) *jsapi.Leader {
	switch c.reply {
	case replyDeciding:
		return r.leader.Deciding(c.bound+kvHeaderBytes, r.pace)
	case replyCarrying:
		return r.leader.Carrying(c.bound+kvHeaderBytes, r.pace)
	}
	return r.leader
}

// last answers the newest message on key's subject as the stream leader holds
// it, decoded exactly as the client's KV Get decodes one: a key with no
// message at all is ErrKeyNotFound, and a delete or purge marker is an entry
// whose Operation says so.
func (r *leaderReader) last(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	return r.newest(ctx, key, r.leaderFor(key).Last)
}

// lastIfNamed is [leaderReader.last] for a key expected to hold nothing
// ([jsapi.Leader.LastIfNamed]).
func (r *leaderReader) lastIfNamed(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	return r.newest(ctx, key, r.leaderFor(key).LastIfNamed)
}

func (r *leaderReader) newest(ctx context.Context, key string,
	last func(context.Context, string) (jsapi.Message, error)) (jetstream.KeyValueEntry, error) {

	msg, err := last(ctx, r.pre+key)
	if errors.Is(err, jsapi.ErrNoMessage) {
		return nil, jetstream.ErrKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	return r.entry(key, msg)
}

// at answers key's message at one revision as the stream leader holds it: the
// leader's answer to the bucket handle's GetRevision, which a replica gives. A
// revision the key no longer holds (replaced or purged) is
// [jetstream.ErrKeyNotFound], as GetRevision says; a replica also says it of a
// revision not applied YET, the answer this exists not to give.
func (r *leaderReader) at(ctx context.Context, key string, revision uint64) (jetstream.KeyValueEntry, error) {
	msg, err := r.leaderFor(key).At(ctx, r.pre+key, revision)
	switch {
	case errors.Is(err, jsapi.ErrNoMessage):
		return nil, jetstream.ErrKeyNotFound
	case err != nil:
		return nil, err
	case msg.Subject != r.pre+key:
		// A REVISION ANOTHER KEY HOLDS is not this key's: GetRevision
		// answers it the same way.
		return nil, jetstream.ErrKeyNotFound
	}
	return r.entry(key, msg)
}

// entry is a message the leader answered, as the KV entry the client's own
// Get would have decoded it to.
func (r *leaderReader) entry(key string, msg jsapi.Message) (jetstream.KeyValueEntry, error) {
	op, header, err := operationOf(msg.Header)
	if err != nil {
		return nil, err
	}
	return leaderEntry{
		bucket: r.bucket, key: key, value: msg.Data,
		revision: msg.Sequence, created: msg.Time, op: op, header: header,
	}, nil
}

// live answers key's LIVE value as the leader holds it, the way the bucket
// handle's own Get answers one: a key with no message, and a key whose newest
// message is a delete or purge marker, are both [jetstream.ErrKeyNotFound].
// Every other failure — no leader, a leader that did not answer — is returned
// as it came, so a caller classifies it as unknown and never as absent.
func (r *leaderReader) live(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	kve, err := r.last(ctx, key)
	if err != nil {
		return nil, err
	}
	if kve.Operation() != jetstream.KeyValuePut {
		return nil, jetstream.ErrKeyNotFound
	}
	return kve, nil
}

// getLatest is EVERY single-key read in this package: key's live value in kv,
// as the stream leader holds it — see [leaderReader.live], and kv.go's "Every
// single-key read is the leader's" for why no read here is a direct get.
func getLatest(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue,
	key string) (jetstream.KeyValueEntry, error) {

	read, err := newLeaderReader(js, kv)
	if err != nil {
		return nil, err
	}
	return read.live(ctx, key)
}

// getSized is [getLatest] of a key whose value the caller knows to be
// valueBytes, from a record that names it (the activation's body, its size on
// the pointer): its read is given the time that reply takes to arrive, its
// handling and its crossing at the bucket's pace (jsapi's Leader.Carrying),
// beyond the read term, so a reply of megabytes across a link is asked for
// once and waited for whole, and no longer than its own size takes.
func getSized(ctx context.Context, js jetstream.JetStream, kv jetstream.KeyValue,
	key string, valueBytes int) (jetstream.KeyValueEntry, error) {

	read, err := sizedReader(js, kv, valueBytes)
	if err != nil {
		return nil, err
	}
	return read.live(ctx, key)
}

// sizedReader is the leader reader [getSized] reads through: the bucket's,
// each read sized by valueBytes in place of its class's bound.
func sizedReader(js jetstream.JetStream, kv jetstream.KeyValue, valueBytes int) (*leaderReader, error) {
	read, err := newLeaderReader(js, kv)
	if err != nil {
		return nil, err
	}
	read.size = valueBytes
	return read, nil
}

// operationOf reads what a stored KV message IS from its headers by the
// client's own rule (nats.go jetstream/kv.go get), beside the headers it
// decoded (none for none): decoded differently from the pass, it would list a
// key the pass dropped or drop one it listed. Headers that do not decode are
// [errUndecodableHeaders].
func operationOf(raw []byte) (jetstream.KeyValueOp, nats.Header, error) {
	if len(raw) == 0 {
		return jetstream.KeyValuePut, nil, nil
	}
	hdr, err := nats.DecodeHeadersMsg(raw)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", errUndecodableHeaders, err)
	}
	return operationOfHeader(hdr), hdr, nil
}

// operationOfHeader is [operationOf] of headers already decoded, as a watch
// delivers them ([settledBucket.watch]). The KV-Operation values are the KV
// protocol's (ADR-8), which neither library exports.
func operationOfHeader(hdr nats.Header) jetstream.KeyValueOp {
	if op := hdr.Get(server.KVOperation); op != "" {
		switch op {
		case kvOperationDelete:
			return jetstream.KeyValueDelete
		case string(server.KVOperationValuePurge):
			return jetstream.KeyValuePurge
		}
		return jetstream.KeyValuePut
	}
	switch hdr.Get(jetstream.MarkerReasonHeader) {
	case server.JSMarkerReasonMaxAge, server.JSMarkerReasonPurge:
		return jetstream.KeyValuePurge
	case server.JSMarkerReasonRemove:
		return jetstream.KeyValueDelete
	}
	return jetstream.KeyValuePut
}

// kvOperationDelete is the KV-Operation value of a delete marker.
const kvOperationDelete = "DEL"

// leaderEntry is a key's newest message as the leader answered it. Delta is
// always zero: it is the newest by construction.
type leaderEntry struct {
	bucket, key string
	value       []byte
	revision    uint64
	created     time.Time
	op          jetstream.KeyValueOp
	header      nats.Header // the message's headers as stored, which the client's entry drops
}

func (e leaderEntry) Bucket() string                  { return e.bucket }
func (e leaderEntry) Key() string                     { return e.key }
func (e leaderEntry) Value() []byte                   { return e.value }
func (e leaderEntry) Revision() uint64                { return e.revision }
func (e leaderEntry) Created() time.Time              { return e.created }
func (e leaderEntry) Delta() uint64                   { return 0 }
func (e leaderEntry) Operation() jetstream.KeyValueOp { return e.op }

// headers is the message's headers as stored ([headersOf]).
func (e leaderEntry) headers() nats.Header { return e.header }

// headersOf is the headers an entry this package decoded carries, and none for
// an entry of the client's own watch, which drops them.
func headersOf(kve jetstream.KeyValueEntry) nats.Header {
	if h, ok := kve.(interface{ headers() nats.Header }); ok {
		return h.headers()
	}
	return nil
}

// visitLive hands each live key to visit, once, in key order: a map iterates
// differently every time, and an unstable listing turns a downstream ordering
// bug into one that reproduces once in ten runs.
func visitLive(latest map[string]jetstream.KeyValueEntry,
	visit func(jetstream.KeyValueEntry) error) error {

	live := make([]jetstream.KeyValueEntry, 0, len(latest))
	for _, kve := range latest {
		if kve.Operation() == jetstream.KeyValuePut {
			live = append(live, kve)
		}
	}
	slices.SortFunc(live, func(a, b jetstream.KeyValueEntry) int { return strings.Compare(a.Key(), b.Key()) })
	for _, kve := range live {
		if err := visit(kve); err != nil {
			return err
		}
	}
	return nil
}

// bucketStream and bucketSubjects are the KV layer's naming convention — the
// stream behind bucket `b` is `KV_b` and its keys are the subjects under
// `$KV.b.` — which the protocol fixes (ADR-8) and the client applies without
// exporting. The index read addresses the stream directly, so it needs both.
func bucketStream(kv jetstream.KeyValue) string { return "KV_" + kv.Bucket() }

func bucketSubjects(kv jetstream.KeyValue) string { return "$KV." + kv.Bucket() + "." }

// putSubject is the subject a write of key to b is published on, by the
// client's own rule (nats.go jetstream/kv.go updateRevision, and :1605 where a
// handle is opened): the key's subject under the bucket, behind the client's
// API prefix where it is not the account's own, so a leaf's domain client
// reaches the fleet's stream. No bucket here mirrors, so the client's mirror
// prefix never applies.
func putSubject(b settledBucket, key string) (string, error) {
	api, err := jsapi.Of(b.js)
	if err != nil {
		return "", fmt.Errorf("coord/kv: write %q in %s: %w", key, b.Bucket(), err)
	}
	if domain := api.Domain(); domain != "" {
		return "$JS." + domain + ".API." + bucketSubjects(b) + key, nil
	}
	return bucketSubjects(b) + key, nil
}

// validKey is the client's rule for a key it writes (nats.go jetstream/kv.go
// keyValid), which a publish of this package's own must keep: a key the
// client refuses would otherwise publish to a subject no stream holds.
func validKey(key string) bool {
	if key == "" || key[0] == '.' || key[len(key)-1] == '.' || strings.Contains(key, "..") {
		return false
	}
	for i := 0; i < len(key); i++ {
		switch c := key[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-', c == '/', c == '_', c == '=', c == '.':
		default:
			return false
		}
	}
	return true
}
