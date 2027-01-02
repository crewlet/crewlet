package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/config"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/worklet"
)

// ---- a log, its feeds and their dead letters, over a real broker ------ //

const (
	deferStream = "CREWLET_DEFERFEED_LOG"
	deferPrefix = "crewlet.deferfeed"
	deferDomain = "deferfeed"
	deferGroup  = "crewlet-deferfeed-feed"
)

// feedWithin bounds how long a case waits for what must happen: only a broken
// build reaches it.
const feedWithin = 15 * time.Second

// await is the next value on ch, failing the case once feedWithin has passed.
func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(feedWithin): //fixedwait:liveness
		t.Fatalf("%s never came", what)
	}
	var zero T
	return zero
}

// deferLog is one domain log on a case's own broker, whose queue holds the
// dead-letter stream, and the claims its feeds share as a fleet's nodes do.
type deferLog struct {
	q      *jetstream.Queue
	log    *jetstream.DomainLog
	claims *coordmem.Fleet
}

func newDeferLog(t *testing.T) deferLog {
	t.Helper()
	q, err := jetstream.Open(t.Context(), jetstream.Config{
		StoreDir: brokertest.TempDir(t), StoreMaxBytes: brokertest.StoreMaxBytes,
	})
	if err != nil {
		t.Fatalf("open the broker: %v", err)
	}
	t.Cleanup(func() { _ = q.Stop(context.WithoutCancel(t.Context())) })
	if err := q.EnsureDomainStream(t.Context(), jetstream.DomainStream{
		Name: deferStream, Subjects: []string{deferPrefix + ".>"},
		MaxBytes: 16 << 20, Duplicates: time.Minute,
	}); err != nil {
		t.Fatalf("create the log: %v", err)
	}
	l, err := q.DomainLog(t.Context(), deferStream)
	if err != nil {
		t.Fatalf("open the log: %v", err)
	}
	return deferLog{q: q, log: l, claims: coordmem.NewFleet()}
}

// needsNewer is what a newer build's record states it needs.
var needsNewer = []string{"Task.FromANewerBuild"}

// sealed is an envelope needing needs for op, sealed under ring.
func sealed(t *testing.T, ring recordseal.Keyring, needs []string, op string) []byte {
	t.Helper()
	body, err := json.Marshal(statelog.Envelope{Needs: needs, Kind: "task.create", OpID: op, Gen: 1})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := recordseal.NewSigner(deferDomain, ring)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	return signer.Seal(body)
}

// commit appends frame to the log, answering its sequence.
func (l deferLog) commit(t *testing.T, name string, frame []byte) uint64 {
	t.Helper()
	seq, _, err := l.log.Append(t.Context(), deferPrefix+"."+name, "", nil, frame)
	if err != nil {
		t.Fatalf("commit %s: %v", name, err)
	}
	return seq
}

// lettersHeld is what the feed's dead-letter subject holds.
func (l deferLog) lettersHeld(t *testing.T) []queue.Kept {
	t.Helper()
	kept, err := l.q.DeadLettersOn(t.Context(), changefeed.DeadLetterSubject(opWaker{}.Source()))
	if err != nil {
		t.Fatalf("list the dead letters: %v", err)
	}
	return kept
}

// readsOnly is a build's envelope reader that reads fields and no other: it
// refuses an envelope needing one it does not know, as that build does.
func readsOnly(fields ...string) func([]byte) (statelog.Envelope, error) {
	return func(body []byte) (statelog.Envelope, error) {
		var env statelog.Envelope
		if err := json.Unmarshal(body, &env); err != nil {
			return statelog.Envelope{}, err
		}
		for _, name := range env.Needs {
			if !slices.Contains(fields, name) {
				return statelog.Envelope{}, fmt.Errorf("the record needs %s, which this build does not read", name)
			}
		}
		return env, nil
	}
}

// opWaker wakes on every record, naming its op id: a translator over the
// envelope alone, so these cases are about the adapter and the feed.
type opWaker struct{}

func (opWaker) Source() changefeed.Source {
	return changefeed.Source{Name: "work", Group: deferGroup}
}

func (opWaker) Translate(_ context.Context, rec changefeed.Record) (changefeed.Delivery, bool, error) {
	return changefeed.Delivery{Body: map[string]any{"op": rec.ID}, ID: rec.ID, Actor: "ana"}, true, nil
}

// wakeSink hands every published wake's op id to the case.
type wakeSink chan string

func (w wakeSink) Publish(_ context.Context, _ string, ev *events.Event) error {
	raw, _ := events.DataAs[*types.RawWebhook](ev)
	op, _ := raw.Body["op"].(string)
	w <- op
	return nil
}

// settlement is how a feed settled one message: acked, or handed back after
// delay, and the deferral the opener met on it, if any.
type settlement struct {
	seq      uint64
	ack      bool
	delay    time.Duration
	deferred changefeed.DeferReason
}

// watchedOpener is the engine's adapter, with every message's settlement told
// to the case and the latest open's records kept.
type watchedOpener struct {
	inner   changefeed.Opener
	settled chan settlement

	mu   sync.Mutex
	last changefeed.Records
}

func (o *watchedOpener) Open(ctx context.Context, group string) (changefeed.Records, error) {
	r, err := o.inner.Open(ctx, group)
	if err != nil {
		return nil, err
	}
	o.mu.Lock()
	o.last = r
	o.mu.Unlock()
	return watchedRecords{Records: r, settled: o.settled}, nil
}

// consumer is the durable name the latest open read through.
func (o *watchedOpener) consumer() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.last.(*domainRecords).group.Name()
}

type watchedRecords struct {
	changefeed.Records
	settled chan settlement
}

func (r watchedRecords) Next(ctx context.Context) (*changefeed.Message, error) {
	msg, err := r.Records.Next(ctx)
	if err != nil || msg == nil {
		return msg, err
	}
	s := settlement{seq: msg.Position}
	if msg.Deferred != nil {
		s.deferred = msg.Deferred.Reason
	}
	ack, nak := msg.Ack, msg.Nak
	msg.Ack = func() error {
		err := ack()
		acked := s
		acked.ack = true
		r.settled <- acked
		return err
	}
	msg.Nak = func(d time.Duration) error {
		err := nak(d)
		naked := s
		naked.delay = d
		r.settled <- naked
		return err
	}
	return msg, nil
}

// droppedStore is the queue's dead-letter verbs, telling the case every drop.
type droppedStore struct {
	changefeed.DeadLetters
	dropped chan uint64
}

func (s droppedStore) DropDeadLetter(ctx context.Context, subject string, seq uint64) error {
	err := s.DeadLetters.DropDeadLetter(ctx, subject, seq)
	if err == nil {
		s.dropped <- seq
	}
	return err
}

// feedNode is one node's feed over the log, as the engine builds it.
type feedNode struct {
	opener  *watchedOpener
	wakes   wakeSink
	dropped chan uint64
	stop    func()
}

// node starts a feed reading the log through ring and envel, its clock now
// (nil for the wall clock).
func (l deferLog) node(t *testing.T, ring recordseal.Keyring, envel func([]byte) (statelog.Envelope, error),
	now func() time.Time) feedNode {

	t.Helper()
	verifier, err := recordseal.NewVerifier(deferDomain, ring)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	n := feedNode{
		opener: &watchedOpener{inner: worklet.FeedSource{Log: domainFeed{
			log: l.log, stream: deferStream, envel: envel, verify: verifier,
		}}, settled: make(chan settlement, 64)},
		wakes: make(wakeSink, 64), dropped: make(chan uint64, 64),
	}
	feed, err := changefeed.New(changefeed.Options{
		Opener: n.opener, Publisher: n.wakes, Claims: l.claims, Translator: opWaker{},
		DeadLetters: droppedStore{DeadLetters: l.q, dropped: n.dropped}, Now: now,
	})
	if err != nil {
		t.Fatalf("new feed: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		feed.Run(ctx)
	}()
	n.stop = sync.OnceFunc(func() {
		cancel()
		await(t, done, "the feed's stop")
	})
	t.Cleanup(n.stop)
	return n
}

var (
	keyOne = recordseal.OneKey("k1", "material-one")
	keyTwo = recordseal.OneKey("k2", "material-two")
)

// ---- the deferral, over the broker ------------------------------------ //

// A FRAME SEALED UNDER A KEY THIS NODE DOES NOT HOLD IS DEFERRED, NEVER ACKED,
// AND A NODE HOLDING THE KEY DELIVERS ITS WAKE.
//
// The rotation runbook adds a key on every node before anything is sealed
// under it, so a node not yet restarted onto it meets a record a peer can
// read: on the one durable consumer it hands the record back at the first
// backoff, and the holder takes the redelivery.
//
// Mutation: ack a deferral (the adapter's or the feed's), and the holder is
// never handed the record.
func TestAFrameUnderAKeyThisNodeLacksIsDeferredToANodeThatHoldsIt(t *testing.T) {
	t.Parallel()
	l := newDeferLog(t)
	seq := l.commit(t, "task.t1", sealed(t, keyTwo, nil, "op-under-k2"))

	without := l.node(t, keyOne, readsOnly(), nil)
	got := await(t, without.opener.settled, "the settlement on the node without the key")
	if got.ack || got.seq != seq || got.deferred != changefeed.DeferUnknownKey ||
		got.delay != changefeed.DeferDelay(1) {
		t.Fatalf("the node without the key settled the record as %+v, want it handed back as %s "+
			"after %v", got, changefeed.DeferUnknownKey, changefeed.DeferDelay(1))
	}
	without.stop()
	select {
	case op := <-without.wakes:
		t.Fatalf("the node without the key published a wake for %s", op)
	default:
	}

	holder := l.node(t, keyTwo, readsOnly(), nil)
	if op := await(t, holder.wakes, "the wake on the node holding the key"); op != "op-under-k2" {
		t.Fatalf("the node holding the key woke for %q, want op-under-k2", op)
	}
	if s := await(t, holder.opener.settled, "the holder's settlement"); !s.ack || s.seq != seq {
		t.Errorf("the holder settled %+v, want record %d acked once its wake was published", s, seq)
	}
}

// AN ENVELOPE A NEWER BUILD WRITES IS DEFERRED, NEVER ACKED, AND A NODE ON THAT
// BUILD DELIVERS ITS WAKE: mid-roll, the bytes will not improve on an older
// node, and will on a newer peer.
//
// Mutation: ack an undecodable envelope, and the newer node never sees it.
func TestAnEnvelopeANewerBuildWritesIsDeferredToANodeOnThatBuild(t *testing.T) {
	t.Parallel()
	l := newDeferLog(t)
	seq := l.commit(t, "task.t1", sealed(t, keyOne, needsNewer, "op-newer"))

	older := l.node(t, keyOne, readsOnly(), nil)
	got := await(t, older.opener.settled, "the settlement on the older build")
	if got.ack || got.seq != seq || got.deferred != changefeed.DeferNewerEnvelope {
		t.Fatalf("the older build settled the record as %+v, want it handed back as %s",
			got, changefeed.DeferNewerEnvelope)
	}
	older.stop()

	newer := l.node(t, keyOne, readsOnly(needsNewer...), nil)
	if op := await(t, newer.wakes, "the wake on the newer build"); op != "op-newer" {
		t.Fatalf("the newer build woke for %q, want op-newer", op)
	}
}

// A TAMPERED FRAME IS STILL ACKNOWLEDGED, AND WAKES NOBODY.
//
// A MAC failing under a key this node holds is not this fleet's writing, so no
// node should act on it: the adapter acks it and moves on, and the applier is
// what stops the fleet on it.
//
// Mutation: defer it, and the feed is handed it and holds it pending; never ack
// it, and the consumer holds it pending.
func TestATamperedFrameIsStillAcknowledgedAndWakesNobody(t *testing.T) {
	t.Parallel()
	l := newDeferLog(t)
	forged := sealed(t, keyOne, nil, "op-forged")
	forged[len(forged)-2] ^= 0xff
	l.commit(t, "task.forged", forged)
	good := l.commit(t, "task.good", sealed(t, keyOne, nil, "op-good"))

	n := l.node(t, keyOne, readsOnly(), nil)
	if op := await(t, n.wakes, "the good record's wake"); op != "op-good" {
		t.Fatalf("the feed woke for %q first, want the good record's op-good", op)
	}
	if s := await(t, n.opener.settled, "the good record's settlement"); !s.ack || s.seq != good {
		t.Fatalf("the first message the feed was handed settled as %+v, want the good record %d "+
			"acked: the tampered one reaches the feed for nobody", s, good)
	}
	cons, err := l.q.JetStream().Consumer(t.Context(), deferStream, n.opener.consumer())
	if err != nil {
		t.Fatalf("read the feed's consumer: %v", err)
	}
	pending := make(chan struct{})
	go func() {
		defer close(pending)
		for t.Context().Err() == nil {
			info, err := cons.Info(t.Context())
			if err == nil && info.NumAckPending == 0 && info.AckFloor.Stream >= good {
				return
			}
			select {
			case <-t.Context().Done():
			case <-time.After(5 * time.Millisecond): //fixedwait:liveness
			}
		}
	}()
	await(t, pending, "the tampered record's acknowledgement")
}

// ---- the dead letter and its replay at start -------------------------- //

// A NODE THAT STARTS ABLE TO READ A DEAD LETTER DERIVES ITS WAKE AND DROPS IT;
// A NODE THAT STILL CANNOT LEAVES IT.
//
// A node lacking the key, whose clock makes the record two hours old,
// dead-letters it, frame and all. A second node without the key starts, replays and leaves it (a record committed
// after the start, woken only after the replay, proves it finished). A node
// holding the key replays it through a delivery's verifier, publishes the wake
// once and drops it: the keyring is read at boot, so a start is how a key
// reaches a dead letter.
//
// Mutation: drop whatever the replay made of it, and the second node loses the
// wake; keep one whose wake was published, and it is still held at the end.
func TestANodeThatStartsAbleToReadADeadLetterDerivesItsWakeAndDropsIt(t *testing.T) {
	t.Parallel()
	l := newDeferLog(t)
	seq := l.commit(t, "task.t1", sealed(t, keyTwo, nil, "op-dead"))

	late := l.node(t, keyOne, readsOnly(), func() time.Time { return time.Now().UTC().Add(2 * time.Hour) })
	if s := await(t, late.opener.settled, "the dead-lettering"); !s.ack || s.seq != seq {
		t.Fatalf("the node that saw the record two hours old settled %+v, want it kept and acked", s)
	}
	late.stop()
	if held := l.lettersHeld(t); len(held) != 1 {
		t.Fatalf("the dead-letter subject holds %d entries, want the record's", len(held))
	}

	still := l.node(t, keyOne, readsOnly(), nil)
	l.commit(t, "task.after", sealed(t, keyOne, nil, "op-after"))
	if op := await(t, still.wakes, "the wake committed after the start"); op != "op-after" {
		t.Fatalf("the node without the key woke for %q, want op-after alone", op)
	}
	still.stop()
	if held := l.lettersHeld(t); len(held) != 1 {
		t.Fatalf("a node that cannot read the dead letter left %d entries, want it kept", len(held))
	}

	holder := l.node(t, keyTwo, readsOnly(), nil)
	if op := await(t, holder.wakes, "the replayed wake"); op != "op-dead" {
		t.Fatalf("the replay woke for %q, want op-dead", op)
	}
	await(t, holder.dropped, "the replayed entry's drop")
	if held := l.lettersHeld(t); len(held) != 0 {
		t.Errorf("the replayed entry is still held: %d", len(held))
	}
	select {
	case op := <-holder.wakes:
		t.Errorf("the replay published a second wake, for %q", op)
	default:
	}
}

// ---- the alarm's reading ---------------------------------------------- //

// boxSubject is the one feed subject a [letterBox] holds entries on: the
// probe feed's.
var boxSubject = changefeed.DeadLetterSubject(opWaker{}.Source())

// boxFeeds is the one feed the cases over a [letterBox] read, by its domain.
var boxFeeds = map[string]changefeed.Source{"tracker": opWaker{}.Source()}

// letterBox is the dead letters of one subject (the probe feed's, unless
// subject names another) as a case writes, lags and breaks them, counting
// every read the alarm's reading makes. Any other subject lists empty.
type letterBox struct {
	mu      sync.Mutex
	subject string
	kept    []queue.Kept
	// last is the last sequence the box gave any entry: one of the feed's,
	// or one kept beside them on another subject ([letterBox.keepElsewhere]).
	last uint64
	// fail is what every read answers, nil for none; lag is how many of the
	// next listings answer one entry short, as a leader that was replaced
	// can for a moment.
	fail error
	lag  int
	// marked, listed and frames are how many marks reads, listings and
	// frame reads the box answered.
	marked, listed, frames int
}

func (b *letterBox) KeepDeadLetter(context.Context, string, string, []byte, []byte) (bool, error) {
	return false, errors.New("no case here keeps through the box")
}

// on is the one subject the box holds entries on.
func (b *letterBox) on() string {
	if b.subject != "" {
		return b.subject
	}
	return boxSubject
}

func (b *letterBox) DeadLettersOn(_ context.Context, subject string) ([]queue.Kept, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail != nil {
		return nil, b.fail
	}
	b.listed++
	if subject != b.on() {
		return nil, nil
	}
	out := slices.Clone(b.kept)
	if b.lag > 0 && len(out) > 0 {
		b.lag--
		out = out[:len(out)-1]
	}
	return out, nil
}

func (b *letterBox) DeadLetterFrame(context.Context, string, uint64) ([]byte, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.frames++
	return nil, false, errors.New("the alarm's reading read a frame")
}

func (b *letterBox) DeadLetterMarks(context.Context, string) (queue.Marks, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail != nil {
		return queue.Marks{}, b.fail
	}
	b.marked++
	marks := queue.Marks{Counts: map[string]uint64{}, Last: b.last}
	if len(b.kept) > 0 {
		marks.Counts[b.on()] = uint64(len(b.kept))
	}
	return marks, nil
}

func (b *letterBox) DropDeadLetter(_ context.Context, _ string, seq uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.kept = slices.DeleteFunc(b.kept, func(k queue.Kept) bool { return k.Seq == seq })
	return nil
}

// set replaces what the box holds, and whether its reads fail; an entry's
// sequence is what it was kept under, so one past the last moves it.
func (b *letterBox) set(fail error, kept ...queue.Kept) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.kept, b.fail = kept, fail
	for _, k := range kept {
		b.last = max(b.last, k.Seq)
	}
}

// failing makes every read answer err, the entries kept as they are.
func (b *letterBox) failing(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fail = err
}

// keepElsewhere is an entry kept on another subject — a subscription's poison
// — under seq: it moves the last sequence, and no count of the feed's.
func (b *letterBox) keepElsewhere(seq uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.last = max(b.last, seq)
}

// lagging makes the next n listings answer one entry short.
func (b *letterBox) lagging(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lag = n
}

// reads is how many marks reads, listings and frame reads the box answered.
func (b *letterBox) reads() (marked, listed, frames int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.marked, b.listed, b.frames
}

// expiredCount is how many lost wakes rec counted on the probe feed.
func expiredCount(rec *metrics.Recorder) uint64 {
	source := opWaker{}.Source().Name
	var n uint64
	for _, s := range rec.Read() {
		if s.Name == metrics.TrackerFeedDeadLetterExpired && s.Attrs["source"] == source {
			n += s.Total
		}
	}
	return n
}

// deadLetterAlarm is the feed_dead_lettered alarm of a report whose one log
// carries letters, and whether it was raised.
func deadLetterAlarm(at time.Time, letters []statelog.FeedDeadLetter) (statelog.Alarm, bool) {
	rep := statelog.NewReport(statelog.ReportInputs{NodeID: "node-1", At: at, RegisterReadable: true,
		Domains: []statelog.DomainInputs{{Domain: "tracker", Stream: "CREWLET_TRACKER_LOG",
			FeedDeadLetters: letters}}})
	for _, a := range rep.Alarms {
		if a.Kind == statelog.KindFeedDeadLettered {
			return a, true
		}
	}
	return statelog.Alarm{}, false
}

// THE ALARM READS EVERY FEED'S DEAD LETTERS ON EVERY BEAT: raised from the
// first entry, each aged to now (so what expires within a day is the
// reading's), a failed read read as the last listing that answered, and
// cleared once the entries are gone.
//
// Mutation: hand over the listing as it was taken rather than aged to now, and
// the hours never move; read a failed marks read as an empty listing, and a
// broker blip clears the alarm.
func TestTheAlarmReadsAFeedsDeadLettersOnEveryBeat(t *testing.T) {
	t.Parallel()
	day := 24 * time.Hour
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	box := &letterBox{}
	box.set(nil,
		queue.Kept{Seq: 4, StoredAt: now.Add(-29*day - 12*time.Hour), Expires: now.Add(12 * time.Hour)},
		queue.Kept{Seq: 9, StoredAt: now.Add(-2 * time.Hour), Expires: now.Add(30*day - 2*time.Hour)})
	w := newDeadLetterWatch(newDeadLetterLedger(box, nil), nil, nil)

	letters := w.read(t.Context(), boxFeeds, now, new(statelog.Reading))["tracker"]
	want := []statelog.FeedDeadLetter{{Age: 29*day + 12*time.Hour, ExpiresIn: 12 * time.Hour},
		{Age: 2 * time.Hour, ExpiresIn: 30*day - 2*time.Hour}}
	if fmt.Sprint(letters) != fmt.Sprint(want) {
		t.Fatalf("the reading carries %v, want %v", letters, want)
	}
	if a, raised := deadLetterAlarm(now, letters); !raised {
		t.Fatal("two dead letters raised no feed_dead_lettered")
	} else if wantDetail := "1 of them expiring within a day"; !strings.Contains(a.Detail, wantDetail) {
		t.Errorf("the alarm says %q, want %q", a.Detail, wantDetail)
	}

	// THIRTEEN HOURS ON THE BROKER DOES NOT ANSWER: the last listing that
	// answered, aged to now — and the entry that had twelve hours left is
	// past its expiry by one.
	box.failing(errors.New("nats: no responders available for request"))
	later := now.Add(13 * time.Hour)
	letters = w.read(t.Context(), boxFeeds, later, new(statelog.Reading))["tracker"]
	if len(letters) != 2 || letters[0].ExpiresIn != -time.Hour || letters[1].Age != 15*time.Hour {
		t.Fatalf("a failed read carries %v, want the last listing that answered aged thirteen hours", letters)
	}

	// AND ONCE THE ENTRIES ARE GONE the alarm clears.
	box.set(nil)
	if letters = w.read(t.Context(), boxFeeds, later.Add(time.Minute), new(statelog.Reading))["tracker"]; len(letters) != 0 {
		t.Fatalf("an empty subject carries %v", letters)
	}
	if a, raised := deadLetterAlarm(later, letters); raised {
		t.Errorf("a feed holding no dead letter still raises %q", a.Detail)
	}
}

// A BEAT WHOSE MARKS DID NOT MOVE READS THE MARKS AND NOTHING ELSE — and a keep
// anywhere moves them.
//
// A stalled roll can leave thousands of entries, read by every data node every
// beat, so a beat asks only the marks and, while they stand, ages the last
// listing, never reading a frame. A keep on another subject (a subscription's
// poison) moves the last sequence, and the feed's subject is listed again: a
// feed's keep could be beside it.
//
// Mutation: list on every beat, or read a frame, and the counts show it.
func TestABeatWhoseMarksDidNotMoveListsNothing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	box := &letterBox{}
	box.set(nil,
		queue.Kept{Seq: 1, StoredAt: now.Add(-time.Hour), Expires: now.Add(24 * time.Hour)},
		queue.Kept{Seq: 2, StoredAt: now.Add(-time.Minute), Expires: now.Add(30 * 24 * time.Hour)})
	w := newDeadLetterWatch(newDeadLetterLedger(box, nil), nil, nil)

	for beat := range 3 {
		at := now.Add(time.Duration(beat) * statelog.AlarmInterval)
		letters := w.read(t.Context(), boxFeeds, at, new(statelog.Reading))["tracker"]
		if len(letters) != 2 || letters[0].Age != time.Hour+time.Duration(beat)*statelog.AlarmInterval {
			t.Fatalf("beat %d reads %v, want both entries aged to the beat", beat, letters)
		}
	}
	if marked, listed, frames := box.reads(); marked != 3 || listed != 1 || frames != 0 {
		t.Errorf("three beats over unmoved marks read the marks %d times, listed %d times and "+
			"read %d frames: want the marks once a beat, one listing and no frame", marked, listed, frames)
	}

	box.keepElsewhere(7)
	w.read(t.Context(), boxFeeds, now.Add(3*statelog.AlarmInterval), new(statelog.Reading))
	if _, listed, _ := box.reads(); listed != 2 {
		t.Errorf("a keep beside the feed's entries moved the last sequence and the feed was listed "+
			"%d times in all, want it listed again", listed)
	}
}

// A KEEP AND AN EXPIRY ON ONE SUBJECT INSIDE ONE BEAT ARE BOTH SEEN: the count
// stands, but the keep moved the last sequence, so the subject is listed
// again, the new entry reaches the alarm and the expired one is counted.
//
// Mutation: relist only where a count moved, and the alarm keeps the expired
// entry and nothing is counted.
func TestAKeepAndAnExpiryInOneBeatAreBothSeen(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	month := 30 * 24 * time.Hour
	box := &letterBox{}
	box.set(nil, queue.Kept{Seq: 1, StoredAt: now.Add(5*time.Second - month), Expires: now.Add(5 * time.Second)})
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	w := newDeadLetterWatch(newDeadLetterLedger(box, nil), nil, rec)
	w.read(t.Context(), boxFeeds, now, new(statelog.Reading))

	beat := now.Add(statelog.AlarmInterval)
	box.set(nil, queue.Kept{Seq: 5, StoredAt: beat.Add(-time.Second), Expires: beat.Add(month)})
	letters := w.read(t.Context(), boxFeeds, beat, new(statelog.Reading))["tracker"]
	if len(letters) != 1 || letters[0].Age != time.Second {
		t.Errorf("the beat after a keep and an expiry reads %v, want the new entry alone", letters)
	}
	if got := expiredCount(rec); got != 1 {
		t.Errorf("the expired entry was counted %d time(s) as a lost wake, want once", got)
	}
}

// AN ENTRY THAT GOES WHILE NOTHING IS KEPT LEAVES THE READING, AND ONE THAT
// EXPIRED IS COUNTED: a going lowers its subject's count, so the subject is
// listed again; the expired entry is counted, the one a peer's replay dropped
// (taking the claim) is not, and neither stays in the alarm.
//
// Mutation: relist only when the last sequence moves, and both stay in the
// alarm and the expiry is never counted.
func TestAnEntryThatGoesWhileNothingIsKeptLeavesTheReading(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	month := 30 * 24 * time.Hour
	expiring := queue.Kept{Seq: 1, StoredAt: now.Add(5*time.Second - month), Expires: now.Add(5 * time.Second)}
	replayed := queue.Kept{Seq: 2, StoredAt: now.Add(-time.Hour), Expires: now.Add(month - time.Hour)}
	young := queue.Kept{Seq: 3, StoredAt: now.Add(-time.Minute), Expires: now.Add(month - time.Minute)}
	box := &letterBox{}
	box.set(nil, expiring, replayed, young)
	claims := coordmem.NewFleet()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	w := newDeadLetterWatch(newDeadLetterLedger(box, claims), claims, rec)
	w.read(t.Context(), boxFeeds, now, new(statelog.Reading))

	// A PEER'S REPLAY DROPS THE MIDDLE ENTRY, taking the claim on its going,
	// and the retention takes the oldest.
	peer := newDeadLetterLedger(box, claims)
	peer.now = func() time.Time { return now }
	if err := peer.DropDeadLetter(t.Context(), boxSubject, replayed.Seq); err != nil {
		t.Fatal(err)
	}
	box.set(nil, young)
	letters := w.read(t.Context(), boxFeeds, now.Add(statelog.AlarmInterval), new(statelog.Reading))["tracker"]
	if len(letters) != 1 || letters[0].Age != time.Minute+statelog.AlarmInterval {
		t.Errorf("the beat after two entries went reads %v, want the young entry alone", letters)
	}
	if got := expiredCount(rec); got != 1 {
		t.Errorf("counted %d lost wake(s), want the one the retention took", got)
	}
}

// A LISTING THAT DISAGREES WITH THE MARKS IS LISTED AGAIN ON THE NEXT BEAT: a
// replica's listing can trail the leader's marks; the alarm reads it, but the
// marks stay unagreed, so the next beat relists and the missing entry arrives.
//
// Mutation: agree on a disagreeing listing, and the alarm stays one entry
// short for good.
func TestAListingThatDisagreesWithTheMarksIsListedAgain(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	month := 30 * 24 * time.Hour
	box := &letterBox{}
	box.set(nil,
		queue.Kept{Seq: 1, StoredAt: now.Add(-time.Hour), Expires: now.Add(month - time.Hour)},
		queue.Kept{Seq: 2, StoredAt: now.Add(-time.Minute), Expires: now.Add(month - time.Minute)})
	box.lagging(1)
	w := newDeadLetterWatch(newDeadLetterLedger(box, nil), nil, nil)

	if letters := w.read(t.Context(), boxFeeds, now, new(statelog.Reading))["tracker"]; len(letters) != 1 {
		t.Fatalf("the lagging listing reads %v, want the one entry it held", letters)
	}
	if letters := w.read(t.Context(), boxFeeds, now.Add(statelog.AlarmInterval), new(statelog.Reading))["tracker"]; len(letters) != 2 {
		t.Errorf("the beat after a lagging listing reads %v, want both entries the marks count", letters)
	}
	if letters := w.read(t.Context(), boxFeeds, now.Add(2*statelog.AlarmInterval), new(statelog.Reading))["tracker"]; len(letters) != 2 {
		t.Errorf("the beat after an agreeing listing reads %v, want both entries", letters)
	}
	if _, listed, _ := box.reads(); listed != 2 {
		t.Errorf("the subject was listed %d times, want twice: once lagging, once agreeing, and "+
			"no more once the marks agreed", listed)
	}
}

// AN ENTRY THAT VANISHES AT ITS EXPIRY IS COUNTED ONCE AS A LOST WAKE; ONE A
// REPLAY DROPPED IS NOT.
//
// An entry seen within a beat of its expiry and then gone is counted once
// fleet-wide, through the claim on its going. One a replay dropped, as near its
// expiry, published its wake: the drop took the claim first, so neither the
// dropping node nor a peer counts it. One gone long before its expiry was
// replayed by somebody.
//
// Mutation: count every vanished entry, and the replayed ones count; let a
// drop take no claim, and the peer counts the replayed one; count without the
// claim, and the peer counts the lost one again.
func TestAnEntryThatVanishesAtItsExpiryIsCountedOnceAsALostWake(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	stored := now.Add(-30 * 24 * time.Hour)
	expiring := queue.Kept{Seq: 1, StoredAt: stored, Expires: now.Add(5 * time.Second)}
	replayedHere := queue.Kept{Seq: 2, StoredAt: stored, Expires: now.Add(5 * time.Second)}
	replayedEarly := queue.Kept{Seq: 3, StoredAt: now.Add(-time.Hour), Expires: now.Add(30 * 24 * time.Hour)}
	box := &letterBox{}
	box.set(nil, expiring, replayedHere, replayedEarly)

	claims := coordmem.NewFleet()
	recHere, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	recPeer, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	here := newDeadLetterLedger(box, claims)
	here.now = func() time.Time { return now }
	watchHere := newDeadLetterWatch(here, claims, recHere)
	watchPeer := newDeadLetterWatch(newDeadLetterLedger(box, claims), claims, recPeer)
	watchHere.read(t.Context(), boxFeeds, now, new(statelog.Reading))
	watchPeer.read(t.Context(), boxFeeds, now, new(statelog.Reading))

	// THIS NODE'S REPLAY DROPS ONE, A PEER'S ANOTHER, AND THE RETENTION
	// TAKES THE THIRD.
	if err := here.DropDeadLetter(t.Context(), boxSubject, replayedHere.Seq); err != nil {
		t.Fatal(err)
	}
	box.set(nil)
	beat := now.Add(statelog.AlarmInterval)
	watchHere.read(t.Context(), boxFeeds, beat, new(statelog.Reading))
	watchPeer.read(t.Context(), boxFeeds, beat, new(statelog.Reading))

	if got := expiredCount(recHere) + expiredCount(recPeer); got != 1 {
		t.Errorf("the fleet counted %d lost wake(s), want the one entry the retention took, once "+
			"(this node %d, its peer %d)", got, expiredCount(recHere), expiredCount(recPeer))
	}
}

// AN ENTRY THAT EXPIRES WHILE THIS NODE'S READS FAIL IS STILL COUNTED; ONE THAT
// WENT BEFORE ITS EXPIRY IS NOT: after an outage the next answering listing can
// be hours late, and an entry whose expiry passed meanwhile was the
// retention's however long since it was seen; one not yet due went to a
// replay.
//
// Mutation: judge only by how near its expiry it was when last seen, and the
// outage's expiry is never counted; count every vanished entry, and the early
// replay counts too.
func TestAnEntryThatExpiresWhileTheListingsFailIsStillCounted(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	month := 30 * 24 * time.Hour
	expiring := queue.Kept{Seq: 1, StoredAt: now.Add(2*time.Hour - month), Expires: now.Add(2 * time.Hour)}
	replayed := queue.Kept{Seq: 2, StoredAt: now.Add(-time.Hour), Expires: now.Add(month - time.Hour)}
	box := &letterBox{}
	box.set(nil, expiring, replayed)
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	w := newDeadLetterWatch(newDeadLetterLedger(box, nil), nil, rec)
	w.read(t.Context(), boxFeeds, now, new(statelog.Reading))

	// THREE HOURS THE BROKER DOES NOT ANSWER, while the retention takes one
	// entry and a peer's replay the other.
	box.failing(errors.New("nats: no responders available for request"))
	w.read(t.Context(), boxFeeds, now.Add(time.Hour), new(statelog.Reading))
	box.set(nil)
	w.read(t.Context(), boxFeeds, now.Add(3*time.Hour), new(statelog.Reading))

	if got := expiredCount(rec); got != 1 {
		t.Errorf("counted %d lost wake(s) across the outage, want the one entry whose expiry "+
			"passed while the reads failed", got)
	}
}

// inboundAlarm is the inbound_dead_lettered alarm of a report whose node holds
// letters, and whether it was raised.
func inboundAlarm(at time.Time, letters []statelog.FeedDeadLetter) (statelog.Alarm, bool) {
	rep := statelog.NewReport(statelog.ReportInputs{NodeID: "node-1", At: at, RegisterReadable: true,
		Reading: statelog.Reading{InboundDeadLetters: letters}})
	for _, a := range rep.Alarms {
		if a.Kind == statelog.KindInboundDeadLettered {
			return a, true
		}
	}
	return statelog.Alarm{}, false
}

// inboundExpiredCount is how many lost wakes rec counted on the inbound group.
func inboundExpiredCount(rec *metrics.Recorder) uint64 {
	var n uint64
	for _, s := range rec.Read() {
		if s.Name == metrics.NotifyInboundDeadLetterExpired {
			n += s.Total
		}
	}
	return n
}

// THE ALARM READS THE INBOUND GROUP'S UNHANDLED DELIVERIES BESIDE THE FEEDS'
// DEAD LETTERS: nothing else names one while it waits for a node that reads
// it, which a roll paused for good may never bring. Each is aged every beat,
// raising `inbound_dead_lettered`; one the retention let go is counted once as
// a lost wake, and one a replay dropped with the claim is not, though by age
// alone it reads as the retention's.
//
// Mutation: leave the inbound subject out, and nothing is raised; count its
// expiry on the feeds' metric or not at all, and it is not the inbound group's;
// let the replay's drop take no claim, and its delivered entry counts as lost.
func TestTheAlarmReadsTheInboundGroupsUnhandledDeliveries(t *testing.T) {
	t.Parallel()
	day := 24 * time.Hour
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	expiring := queue.Kept{Seq: 3, StoredAt: now.Add(5*time.Second - 30*day), Expires: now.Add(5 * time.Second)}
	// DUE WITHIN A BEAT OF ITS EXPIRY when the replay drops it, as
	// `expiring` is when the retention takes it: only the claim the drop
	// takes keeps it from being counted.
	replayed := queue.Kept{Seq: 6, StoredAt: now.Add(4*time.Second - 30*day), Expires: now.Add(4 * time.Second)}
	waiting := queue.Kept{Seq: 8, StoredAt: now.Add(-2 * time.Hour), Expires: now.Add(30*day - 2*time.Hour)}
	box := &letterBox{subject: notify.UnhandledSubject()}
	box.set(nil, expiring, replayed, waiting)
	claims := coordmem.NewFleet()
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	w := newDeadLetterWatch(newDeadLetterLedger(box, claims), claims, rec)

	letters := w.readInbound(t.Context(), now, new(statelog.Reading))
	if len(letters) != 3 || letters[2].Age != 2*time.Hour {
		t.Fatalf("the reading carries %v, want the three entries aged to now", letters)
	}
	if a, raised := inboundAlarm(now, letters); !raised {
		t.Fatal("three unhandled deliveries raised no inbound_dead_lettered")
	} else if want := "2 of them expiring within a day"; !strings.Contains(a.Detail, want) {
		t.Errorf("the alarm says %q, want %q", a.Detail, want)
	}

	// A NODE'S REPLAY DROPS ONE through the ledger, taking the claim on its
	// going, and the retention takes the oldest.
	replay := newDeadLetterLedger(box, claims)
	replay.now = func() time.Time { return now }
	if err := replay.DropDeadLetter(t.Context(), notify.UnhandledSubject(), replayed.Seq); err != nil {
		t.Fatal(err)
	}
	box.set(nil, waiting)
	letters = w.readInbound(t.Context(), now.Add(statelog.AlarmInterval), new(statelog.Reading))
	if len(letters) != 1 {
		t.Errorf("the beat after two entries went reads %v, want the waiting one alone", letters)
	}
	if got := inboundExpiredCount(rec); got != 1 {
		t.Errorf("counted %d lost wake(s) of the inbound group, want the one the retention took", got)
	}
	if got := expiredCount(rec); got != 0 {
		t.Errorf("counted %d of the inbound group's lost wakes as a feed's, want none", got)
	}
	if _, raised := inboundAlarm(now, nil); raised {
		t.Error("an inbound group holding nothing raised inbound_dead_lettered")
	}
}

// probeSource and probeParser are the source and parser of the delivery
// TestTheInboundReplayDropsThroughTheEnginesLedger replays: it concerns
// nobody, so the replay handles and drops it.
const probeSource = "replay-probe"

type probeParser struct{}

func (probeParser) Source() string { return probeSource }

func (probeParser) Parse(context.Context, types.RawWebhook, *notify.Registry) ([]notify.Routed, error) {
	return nil, nil
}

// THE ENGINE'S INBOUND REPLAY DROPS THROUGH THE LEDGER ITS ALARM READING
// SHARES: only a drop through it takes the claim on the entry's going, without
// which the reading counts an entry gone within a beat of its expiry as a lost
// wake (TestTheAlarmReadsTheInboundGroupsUnhandledDeliveries). So the engine's
// notification service is handed the ledger, and its replay's drop is recorded
// here and claimed.
//
// Mutation: build the service on its queue's own dead letters, and the ledger
// never hears of the drop.
func TestTheInboundReplayDropsThroughTheEnginesLedger(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := memory.New()
	if err := q.Start(ctx); err != nil {
		t.Fatalf("start the queue: %v", err)
	}
	claims := coordmem.NewFleet()
	e := &Engine{backends: &Backends{Queue: q}}
	e.deadLetterLedger = newDeadLetterLedger(q, claims)

	ev := events.New(types.RawWebhook{Body: map[string]any{"probe": true}, Headers: map[string]string{}},
		events.NewTrace())
	ev.Source = probeSource
	frame, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("encode the copy: %v", err)
	}
	subject := notify.UnhandledSubject()
	if _, err := q.KeepDeadLetter(ctx, subject, "a copy the replay delivers", nil, frame); err != nil {
		t.Fatalf("KeepDeadLetter: %v", err)
	}
	kept, err := q.DeadLettersOn(ctx, subject)
	if err != nil || len(kept) != 1 {
		t.Fatalf("DeadLettersOn = %d entries, %v; want the one copy", len(kept), err)
	}
	at := letterAt{subject, kept[0].Seq}

	svc, err := e.inboundService(&Company{Config: &config.Company{}}, []notify.Parser{probeParser{}}, nil)
	if err != nil {
		t.Fatalf("inboundService: %v", err)
	}
	if err := svc.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		if err := svc.Stop(context.WithoutCancel(ctx)); err != nil {
			t.Errorf("Stop: %v", err)
		}
	})

	// LIVENESS: the replay's first pass drops the copy at once; only a
	// build that never drops it waits out the bound.
	bound, cancel := context.WithTimeout(ctx, feedWithin)
	defer cancel()
	poll := time.NewTicker(2 * time.Millisecond) //fixedwait:liveness
	defer poll.Stop()
	for !e.deadLetterLedger.droppedHere(at) {
		select {
		case <-bound.Done():
			t.Fatalf("the replay's drop of %d never reached the engine's ledger", at.seq)
		case <-poll.C:
		}
	}
	if won, err := claims.Claim(ctx, goneKey(at), expiredClaimTTL); err != nil || won {
		t.Errorf("the claim on the copy's going was free after the replay dropped it (%v): an "+
			"expiry count would take it", err)
	}
}
