package natsobj

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsinflight"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
)

// memberWindow is the window on a MEMBER's own client — a data node, whose
// connection reaches its own embedded member in its own process, so no link
// lies between the put and the stream for a request to queue on: sixteen
// messages, two mebibytes.
//
// SIZED BY THROUGHPUT, the smallest window measured at the client library's
// own: equal within the runs' spread at one replica, with and without an fsync
// a message, where four lost up to a tenth and sixty-four gained nothing.
// COUNTED FOR THE CONNECTION, so K puts at once share it rather than holding K
// of it in the member's memory and its stream's pipeline, at no measurable
// cost (the package doc's figures): eight 16 MiB puts at once ran at 159-177
// MB/s together against 164-183 with sixteen each.
const memberWindow = 16

// newMemberWindow is the window a member's own client is given: [memberWindow]
// messages, one a take ([Backend.pieceTake]), shared by every put on the
// connection first come first served, since K puts at once share it rather
// than hold K of it in the member's memory and its stream's pipeline.
func newMemberWindow() *jsapi.Window {
	w, err := jsapi.NewWindow(memberWindow)
	if err != nil {
		panic(err) // a constant above zero
	}
	return w
}

// pieceTake is what a put's message of dataBytes takes of b's window: across
// a link the bytes its request puts on the link ([jsapi.RequestBytes]), so a
// small object or an object's last piece takes what it carries, never a whole
// [MessageBytes], and small transfers interleave; on a member's own client one
// of its [memberWindow] messages, whatever its size, as it was measured.
func (b *Backend) pieceTake(dataBytes int) int {
	if !b.across {
		return 1
	}
	return jsapi.RequestBytes(dataBytes)
}

// objectHeader is the header every piece of a put names its object in, as the
// object's metadata subject ends ([nameToken]).
//
// THE PIECES' OWN WORD FOR WHOSE THEY ARE. Without it only the metadata joins
// them to a name, and a copy of the bucket that lost the metadata's block file
// shows a finished object as an upload that never finished. The collector then
// asks what still names the object ([objstore.Pending]) before it takes the
// pieces from every copy. ON EVERY PIECE, about 90 bytes beside each 128 KiB: a
// copy that lost more than one file may have lost any. A NEW SPELLING KEEPS THE
// HEADER'S NAME: a build that cannot read what it says keeps the pieces, and
// one that finds no such header does not ([objstore.Pending.Unreadable]).
const objectHeader = "Crewlet-Object"

// purgeWait bounds each step of a failed put's clean-up: the wait for the
// acknowledgements still out, and each purge after it.
//
// FIVE SECONDS, the broker API's own request timeout (the client's
// defaultAPITimeout): what a clean-up leaves the collector removes, abandoning
// an upload's pieces a day after it began and deleting metadata no row names,
// so the put's caller is not held past this for leftovers already provided for.
const purgeWait = 5 * time.Second

// Put implements [objstore.Backend].
//
// THE BACKEND'S OWN PUT, IN THE LIBRARY'S FORMAT: an object is its pieces on
// `$O.<bucket>.C.<nuid>` then one message on `$O.<bucket>.M.<name>` naming
// them, with `Nats-Rollup: sub`, so `nats object get` reads what it stored.
// Never the library's put, which gave each message's acknowledgement five
// seconds from its PUBLISH: one published behind bytes the link has not yet
// carried is acknowledged only once they cross, so a put across a slow link
// failed while moving (2 MiB at 1.25x the floor failed at 10.0 s, stored in
// 48.5 s by this put), filled a frozen TCP socket until the write deadline
// took the node's connection down, and failed through a frozen leaf on a
// metadata lookup a never-reused key does not need. See [put].
func (b *Backend) Put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error {
	// ITS ONE BUFFER IS TAKEN FROM [Backend.buffers] FIRST, and given back
	// once the publisher that may still name it is cleaned up (deferred
	// after this): a message, or one byte past a body that says it is
	// shorter ([objstore.MostOf]), the byte that shows it ended, charged
	// with what the put holds beside it ([putHeldBytes]).
	size := MessageBytes
	if most, ok := objstore.MostOf(r); ok && most < int64(size) {
		size = int(most) + 1
	}
	release, err := b.buffers.Take(ctx, int64(size+putHeldBytes))
	if err != nil {
		return fmt.Errorf("natsobj: put %s: %w", name, err)
	}
	defer release()
	p := &put{b: b, name: name, nuid: nuid.Next(), size: size, changed: make(chan struct{})}
	putCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	p.cancel = cancel
	pub, err := jetstream.New(b.js.Conn(),
		jetstream.WithPublishAsyncAckHandler(func(_ jetstream.JetStream, msg *nats.Msg, ack *jetstream.PubAck) {
			p.mu.Lock()
			p.acked = ack.Sequence
			p.mu.Unlock()
			p.answered(msg, nil)
		}),
		jetstream.WithPublishAsyncErrHandler(func(_ jetstream.JetStream, msg *nats.Msg, err error) {
			p.answered(msg, err)
		}))
	if err != nil {
		return fmt.Errorf("natsobj: put %s: a publisher: %w", name, err)
	}
	// LAST, after the clean-up: it fails every acknowledgement still out,
	// which the clean-up's wait for them would read as answered — and gives
	// their places in the window back, each through its error; and without
	// it every put would leave its reply subscription on the connection for
	// good.
	defer pub.CleanupPublisher()
	p.pub = pub
	if err := p.run(putCtx, r, m); err != nil {
		p.clean(context.WithoutCancel(ctx))
		if jsprovision.StreamFull(err) {
			// ONE THAT RESTS IS GIVEN ROOM BY THE ENGINE before files go there, and by
			// nobody else: whoever puts one meanwhile asks again.
			if info, unread := b.info(ctx); unread == nil && info.Config.MaxBytes == AtRest {
				return fmt.Errorf("natsobj: put %s: %s keeps no room for files now: %w", name, Bucket, err)
			}
			// THE RESERVATION IS SPENT: the stream refused a message past
			// its ceiling, which is the bucket filling, never the broker
			// failing, and the one refusal its caller can name to a person
			// ([objstore.ErrFull]), with the room this bucket needs.
			return &objstore.Full{Remedy: FullRemedy, Err: fmt.Errorf(
				"natsobj: put %s: %s holds as many bytes as it reserves: %w", name, Bucket, err)}
		}
		return fmt.Errorf("natsobj: put %s: %w", name, err)
	}
	return nil
}

// put is one [Backend.Put] in flight, paced by the broker's acknowledgements:
// pieces of [MessageBytes] are published IN ORDER from ONE buffer, refilled as
// each publish returns (nats.go copies a payload at the publish; only a
// RE-publish reads it again), each taking its share ([Backend.pieceTake]) of
// the window first: across a link the link's ONE window, shared by downloads
// and walks both ways; on a member's own client [memberWindow]
// messages the connection's puts share. NO PUBLISH RETRY: the library's retry
// of a piece answered "no responders" re-sends from its one reused message
// over its one reused buffer, which by then holds a later piece. A piece the
// stream did not take fails the put, which its caller asks again whole. The
// metadata goes last, once every piece is acknowledged.
type put struct {
	b    *Backend
	name string
	nuid string
	// size is the put's one buffer ([Backend.Put]).
	size int
	pub  jetstream.JetStream

	// cancel ends the put's context with a cause: the stall
	// ([put.check]), or an acknowledgement in error.
	cancel context.CancelCauseFunc

	mu sync.Mutex
	// out is how many of the put's messages are published and not yet
	// acknowledged.
	out int
	// last is when the broker last acknowledged one of them, or when one
	// went out into an empty window: the instant the stall is measured from.
	// A PUT ENDS ONLY WHEN THE BROKER HAS ACKNOWLEDGED NOTHING FOR
	// [objstore.Stall] WHILE PIECES ARE OUT ([objstore.ErrStalled]): a put
	// waiting on its caller's slow body, or its turn in the window (every take
	// ahead is bounded by its own), is not waiting on the broker. Across a
	// metered link the stall runs only while the link carries nothing at the
	// floor ([Backend.held]). No message waits behind more than the window, so
	// at the floor each one's bytes cross within four seconds of its publish
	// ([jsapi.LinkWindow]) and its acknowledgement follows a round trip later;
	// a leaf's compressed link acknowledged sixteen messages in blocks up to
	// 26.4 s apart (3.1 s over TCP), under the minute.
	last time.Time
	// timer runs [put.check] while messages are out.
	timer *time.Timer
	// changed is closed, and replaced, at every acknowledgement.
	changed chan struct{}
	// metaOut is set once the metadata message has been handed to the
	// connection, so a clean-up purges it; and piecesOut once a piece has,
	// so a put that never had a place in the window — nothing of it sent —
	// is not held a purge's [purgeWait] on a connection that answers
	// nothing.
	metaOut, piecesOut bool
	// metaOwed is whether the metadata was sent and nothing has yet said
	// that the stream stored it, or never will: it may be stored later.
	metaOwed bool
	// acked is the stream sequence of the message last acknowledged: the metadata's
	// once it was, which goes out alone.
	acked uint64
	// refused is why the leader did not store the metadata it was last sent,
	// where the name held something else ([put.publishMeta]).
	refused error
}

// run publishes r's pieces and then the metadata naming them, and answers once
// the broker has acknowledged every one — or the first failure.
func (p *put) run(ctx context.Context, r io.Reader, m objstore.PutMeta) error {
	body := objstore.ContextReader(ctx, r)
	buf := make([]byte, p.size)
	digest := sha256.New()
	whose := nats.Header{objectHeader: []string{nameToken(p.name)}}
	var size uint64
	var chunks uint32
	for {
		n, end, err := objstore.Fill(body, buf)
		if err != nil {
			// THE PUT'S OWN CAUSE where it has one — a stall or a piece
			// the stream refused, which ended ctx and so failed this read
			// as cancelled — and otherwise the read's own error.
			if cause := context.Cause(ctx); cause != nil {
				return cause
			}
			return err
		}
		if !end && p.size < MessageBytes {
			return fmt.Errorf("the body yielded more than the %d bytes it said it holds", p.size-1)
		}
		if n > 0 {
			_, _ = digest.Write(buf[:n])
			if err := p.publish(ctx, &nats.Msg{Subject: pieceSubject(p.nuid), Header: whose, Data: buf[:n]},
				false); err != nil {
				return err
			}
			size += uint64(n)
			chunks++
		}
		if end {
			break
		}
	}
	// EVERY PIECE ACKNOWLEDGED BEFORE ANYTHING NAMES THEM, so a put the
	// broker stops acknowledging has its metadata nowhere: published behind
	// its last piece at once, as the library's was, the metadata of a put
	// stalled on a frozen leaf was still on the link with the clean-up's
	// purges behind it, and the stream's ingest and its API keep no order
	// between them — after the thaw a listing found the object the purge had
	// missed (measured). What the wait costs is a round trip to the stream a
	// put: nothing on one member, a quorum's at three replicas (64 KiB took
	// 4.6–5.5 ms rather than 3.4–3.8).
	if err := p.wait(ctx, func() bool { return p.out == 0 }); err != nil {
		return err
	}
	meta := jetstream.ObjectMeta{Name: p.name,
		Opts: &jetstream.ObjectMetaOptions{ChunkSize: MessageBytes}}
	if m.ContentType != "" {
		meta.Headers = nats.Header{"Content-Type": []string{m.ContentType}}
	}
	data, err := json.Marshal(jetstream.ObjectInfo{ObjectMeta: meta, Bucket: Bucket, NUID: p.nuid,
		Size: size, Chunks: chunks, Digest: jetstream.GetObjectDigestValue(digest)})
	if err != nil {
		return fmt.Errorf("encode its metadata: %w", err)
	}
	if err := p.nameObject(ctx, data); err != nil {
		return err
	}
	p.mu.Lock()
	p.timer.Stop()
	p.mu.Unlock()
	return nil
}

// nameObject publishes meta, the put's metadata, OVER WHAT THE NAME HOLDS NOW
// and never over what comes after: over nothing first, all a key put once ever
// needs, and over what the leader holds where that is refused, an earlier put's.
//
// Sent with the rollup alone, the metadata of a put that failed on a link that
// stopped carrying replaced a later put's once the link moved again, and the
// file then named the failed put's pieces, already purged.
func (p *put) nameObject(ctx context.Context, meta []byte) error {
	err := p.publishMeta(ctx, meta, 0)
	if !outOfDate(err) {
		return err
	}
	_, over, err := p.b.metaAt(ctx, p.name)
	if err != nil && !errors.Is(err, objstore.ErrNotFound) && !errors.Is(err, objstore.ErrCorrupt) {
		return fmt.Errorf("read what the name holds: %w", err)
	}
	return p.publishMeta(ctx, meta, over)
}

// publishMeta publishes meta where the newest message under the name is at the
// stream sequence over, none for zero, and answers the leader's refusal where
// it is not. A refusal while another write to the name is in flight compared
// nothing and is waited out ([jsinflight.Decide]).
func (p *put) publishMeta(ctx context.Context, meta []byte, over uint64) error {
	var began time.Time
	err := jsinflight.Decide(ctx, jsapi.Budget(p.b.js, 0), func(ctx context.Context) error {
		began = time.Now()
		msg := nats.NewMsg(metaSubject(p.name))
		msg.Header.Set(jetstream.MsgRollup, jetstream.MsgRollupSubject)
		msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(over, 10))
		msg.Data = meta
		p.mu.Lock()
		p.refused = nil
		p.mu.Unlock()
		if err := p.publish(ctx, msg, true); err != nil {
			return err
		}
		if err := p.wait(ctx, func() bool { return p.out == 0 }); err != nil {
			return err
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.refused
	})
	if err != nil {
		p.b.proof.End() // Somebody else stored it, or it is stored and nobody said where.
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.b.proof.Wrote(p.acked, began)
	return nil
}

// outOfDate is whether err is the leader's answer to metadata sent over
// another message than the name's newest.
func outOfDate(err error) bool {
	var api *jetstream.APIError
	return errors.As(err, &api) && api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence
}

// publish sends msg — the put's metadata where meta — once its share is taken
// from the [Backend]'s window ([Backend.pieceTake]), counting it out first:
// an acknowledgement can arrive before the publish call returns. Its turn is
// waited for under ctx alone: a put with pieces of its own out is ended by its
// own stall ([put.check]), which cancels ctx.
//
// NO RETRY ([jetstream.WithRetryAttempts] 0): see [Backend.Put].
func (p *put) publish(ctx context.Context, msg *nats.Msg, meta bool) error {
	if err := p.b.window.Take(ctx, p.b.pieceTake(len(msg.Data))); err != nil {
		return err
	}
	p.mu.Lock()
	if meta {
		p.metaOut, p.metaOwed = true, true
	} else {
		p.piecesOut = true
	}
	if p.out == 0 {
		// THE STALL'S CLOCK STARTS HERE: nothing was out, so the broker
		// owed nothing until now.
		p.last = time.Now()
		if p.timer == nil {
			p.timer = time.AfterFunc(p.b.stall, p.check)
		} else {
			p.timer.Reset(p.b.stall)
		}
	}
	p.out++
	p.mu.Unlock()
	if _, err := p.pub.PublishMsgAsync(msg, jetstream.WithRetryAttempts(0)); err != nil {
		// NOT SENT: no answer will come, so its take comes back here.
		p.settle(msg)
		return fmt.Errorf("publish %s: %w", msg.Subject, err)
	}
	return nil
}

// answered is the broker's answer to one message: its acknowledgement, or err
// — the stream refused it, the connection lost it, or the put gave up on it
// ([jetstream.JetStream.CleanupPublisher]) — which fails the put at once, but
// for metadata refused over what the name holds, which [put.publishMeta] reads.
// Called once for each message the publish sent, msg, so its take of the
// window comes back exactly once.
func (p *put) answered(msg *nats.Msg, err error) {
	refused := outOfDate(err) || jsinflight.InFlight(err)
	p.mu.Lock()
	// ANY OTHER ERROR DECIDES NOTHING: a connection lost, above all, whose
	// broker may yet read what was sent on it.
	if err == nil || refused || jsprovision.StreamFull(err) {
		p.metaOwed = false
	}
	if refused {
		p.refused, err = err, nil
	}
	p.mu.Unlock()
	p.settle(msg)
	if err != nil {
		p.cancel(err)
	}
}

// settle gives msg's take of the window back, what [put.publish] took for it,
// read off the message's own length, which the buffer refilled behind it does
// not move, and then counts msg, one message of the put's, no longer out.
//
// IN THAT ORDER: a put returns once it counts nothing out, and it must hold
// nothing of the link by then. Counted out first, a put returned with its last
// message's bytes still held.
func (p *put) settle(msg *nats.Msg) {
	p.b.window.Give(p.b.pieceTake(len(msg.Data)))
	p.mu.Lock()
	defer p.mu.Unlock()
	p.out = max(p.out-1, 0)
	p.last = time.Now()
	close(p.changed)
	p.changed = make(chan struct{})
}

// check is the stall timer: a put whose messages are out and that has had no
// acknowledgement for the stall bound is ended, as [objstore.ErrStalled].
//
// THE DECISION RE-READS THE LAST ACKNOWLEDGEMENT, under the same lock every
// acknowledgement is recorded under, so one recorded before it resets the
// minute and the timer is a sample, never a deadline fixed when the put began;
// and nothing out is nothing owed — a put waiting on its caller's body is not
// waiting on the broker. Across a metered link a put quiet for the bound
// while the link moves is held, judged again a [quietWait] later
// ([Backend.held]).
func (p *put) check() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.out == 0 {
		return
	}
	quiet := time.Since(p.last)
	switch {
	case quiet < p.b.stall:
		p.timer.Reset(p.b.stall - quiet)
		return
	case p.b.held(quiet):
		p.timer.Reset(quietWait)
		return
	}
	p.cancel(p.stalled(p.out))
}

// stalled is the put's stall, with out of its messages out.
func (p *put) stalled(out int) error {
	return fmt.Errorf("%w: the broker acknowledged nothing of it for %v, with %d of its messages out",
		objstore.ErrStalled, p.b.stall, out)
}

// wait returns once ready holds — read under the put's lock — or the put's
// context ends, with its cause.
func (p *put) wait(ctx context.Context, ready func() bool) error {
	for {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		p.mu.Lock()
		ok, changed := ready(), p.changed
		p.mu.Unlock()
		if ok {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
		}
	}
}

// clean takes back what a failed put stored, so no stat or listing finds it.
// ctx ends with nothing the put's caller does: the failure is often the
// caller giving up. It waits up to [purgeWait] for acknowledgements still out
// (purged before them, a put through a leaf had pieces land after the purge),
// takes the METADATA back FIRST where published ([put.unname]), then the
// pieces, each within [purgeWait]. METADATA IT CANNOT TAKE BACK KEEPS ITS
// PIECES, an object whole under a name no row holds, until a put of the name
// replaces it or the collector deletes it. A piece a very slow or thawed link
// delivers after the purge is an unfinished upload ([Backend.Pending]). A piece
// refused because the bucket holds its whole reservation fails the put at
// once, answered as [objstore.ErrFull].
func (p *put) clean(ctx context.Context) {
	p.mu.Lock()
	if p.timer != nil {
		p.timer.Stop()
	}
	p.mu.Unlock()
	drain, cancel := context.WithTimeout(ctx, purgeWait)
	_ = p.wait(drain, func() bool { return p.out == 0 })
	cancel()
	p.mu.Lock()
	metaOut, piecesOut := p.metaOut, p.piecesOut
	p.mu.Unlock()
	if metaOut {
		if err := p.unname(ctx); err != nil {
			log.WarnContext(ctx, "natsobj_put_cleanup_failed", "name", p.name, "subject", metaSubject(p.name),
				"error", err.Error(), "detail", "a failed put's metadata may name its pieces, "+
					"now or once it is stored, so they are kept; the collector takes what no "+
					"row names a day later")
			return
		}
	}
	if !piecesOut {
		return
	}
	if err := p.purge(ctx, pieceSubject(p.nuid)); err != nil {
		log.WarnContext(ctx, "natsobj_put_cleanup_failed", "name", p.name, "subject", pieceSubject(p.nuid),
			"error", err.Error(), "detail", "a failed put's pieces are an unfinished upload, which "+
				"the collector abandons a day after it began")
	}
}

// unname purges the metadata this put stored, if it landed, within [purgeWait].
//
// WHAT THE LEADER HOLDS IS READ FIRST, and the purge bounded to it as a
// delete's is ([Backend.purgeThrough]): a purge by the name alone, sent on a
// link that stopped carrying, is applied once the link moves again, and took
// the metadata of a later put that had finished meanwhile. An acknowledgement
// that was lost is why the read is needed: it is where the sequence was.
//
// METADATA STILL OWED AN ANSWER, and not under the name, is an error: a link
// that moves again as the leader is asked delivers it after the leader's answer,
// and it would name pieces already purged. NOTED BEFORE THE READ: an answer that
// comes after says it is stored now, not that the read saw it.
func (p *put) unname(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, purgeWait)
	defer cancel()
	p.mu.Lock()
	owed := p.metaOwed
	p.mu.Unlock()
	info, seq, err := p.b.metaAt(ctx, p.name)
	switch {
	case err == nil && info.NUID == p.nuid:
		return p.b.purgeThrough(ctx, metaSubject(p.name), seq)
	case err != nil && !errors.Is(err, objstore.ErrNotFound) && !errors.Is(err, objstore.ErrCorrupt):
		return err
	case owed:
		return errors.New("the stream has not answered for it, and may store it yet")
	}
	return nil
}

// purge removes every piece on subject, within [purgeWait]: no bound is
// needed, since a NUID is one put's.
func (p *put) purge(ctx context.Context, subject string) error {
	ctx, cancel := context.WithTimeout(ctx, purgeWait)
	defer cancel()
	if err := p.b.purge(ctx, subject); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
		return err
	}
	return nil
}
