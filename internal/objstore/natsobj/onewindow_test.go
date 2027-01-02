package natsobj_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord/kv/kvtest"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// A REQUEST BEHIND AN UPLOAD AND A DOWNLOAD IS ANSWERED INSIDE ITS TERM:
// an upload and a download cross a leaf link at the floor each way in its ONE
// window, and a request goes to the member as each of three upload pieces
// leaves. DECIDED BY ORDER: what each side saw arrive after its own marker and
// before the request or its answer must cross the floor within what the term
// leaves. Back, only what was asked before the request reached the member
// counts: what was asked after it crosses first only while the member makes the
// answer, for seconds on a loaded one: jsprovision's term (ADR-0161, #2422).
//
// Mutation: let a get or a replay pull out without taking the window, or give
// each direction a window of its own, and this goes red by the bytes. Let a put
// out so, and all its pieces leave at once: the case then waits for one in vain.
func TestARequestBehindAnUploadAndADownloadIsAnsweredInsideItsTerm(t *testing.T) {
	t.Parallel()
	t.Run("answered at once", func(t *testing.T) { t.Parallel(); requestsInTheirTerm(t, false) })
	// THE WINDOW PASSES ON while the answer is made, each time to the replay,
	// which shares it with the upload alone: its rows cross ahead of the
	// answer, and none of them was ahead of the request (#4648).
	t.Run("answered late", func(t *testing.T) { t.Parallel(); requestsInTheirTerm(t, true) })
}

// requestsInTheirTerm is the case for a member that answers at once, and for
// one that answers late: once the next pull it was asked has ended.
func requestsInTheirTerm(t *testing.T, late bool) {
	across := kvtest.SlowLeaf(t, floorRate)
	memberJS := client(t, across.MemberBroker)
	leafJS := client(t, across.LeafBroker)
	// THE MEMBER'S FIRST, which creates the bucket, and the object to
	// download, over the member's own client.
	// RANDOM BYTES EVERY WAY: a leaf's link compresses, and a patterned
	// transfer would cross it at a fraction of the bytes the case counts.
	seeded := randomBytes(t, 6*natsobj.MessageBytes)
	if err := open(t, memberJS).Put(t.Context(), "download", bytes.NewReader(seeded), objstore.PutMeta{}); err != nil {
		t.Fatalf("seed the download: %v", err)
	}
	window := jsapi.NewLinkWindow()
	b := openWith(t, leafJS, natsobj.Config{MaxBytes: testCeiling, Replicas: 1, AcrossLink: true,
		Window: window})
	rows := replayRows(t, memberJS, leafJS)

	pieces := "$O." + natsobj.Bucket + ".C.>"
	leaving := watchInOrder(t, memberConn(t, across.LeafBroker), pieces)
	// THE REQUEST AS THE MEMBER SEES IT, its domain's form mapped to the
	// subject the member's JetStream serves. One answered late is the case's
	// own to answer.
	info, ask := "$JS.API.STREAM.INFO.REPLAY", "$JS."+jsapi.Domain+".API.STREAM.INFO.REPLAY"
	if late {
		info, ask = "case.late", "case.late"
	}
	up := watchInOrder(t, memberConn(t, across.MemberBroker), pieces, info, "mark.up.*", pullNext+">")
	down := watchInOrder(t, memberConn(t, across.LeafBroker), "_INBOX.>", "mark.down.*")
	sent := watchInOrder(t, memberConn(t, across.MemberBroker), "_INBOX.>")
	asker, answerer := memberConn(t, across.LeafBroker), memberConn(t, across.MemberBroker)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var transfers sync.WaitGroup
	defer func() {
		stop()
		transfers.Wait()
	}()
	// LONGER THAN THE THREE REQUESTS TAKE, as the replay is: the case ends both.
	upload := randomBytes(t, 12*natsobj.MessageBytes)
	transfers.Go(func() { _ = b.Put(ctx, "upload", bytes.NewReader(upload), objstore.PutMeta{}) })
	transfers.Go(func() { rows.pull(ctx, window) })
	if !late {
		transfers.Go(func() {
			// A LIVENESS BOUND, which a read must carry: the case ends it.
			read, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			if r, err := b.Get(read, "download", 0, -1); err == nil {
				_, _ = io.Copy(io.Discard, r)
				_ = r.Close()
			}
		})
		// A PIECE, never the object's metadata, which crosses while the get
		// still opens: what its opening reads is no part of the window's.
		down.await(t, func(m *nats.Msg) bool {
			return strings.HasPrefix(m.Subject, "$O."+natsobj.Bucket+".C.")
		})
	}
	// ALL UNDER WAY: a row crossed toward the leaf too.
	down.await(t, func(m *nats.Msg) bool { return strings.HasPrefix(m.Subject, "replay.") })

	marker := func(srv *js.Server, subject string) {
		nc := memberConn(t, srv)
		if err := nc.Publish(subject, nil); err != nil {
			t.Fatal(err)
		}
		if err := nc.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	// SENT AS AN UPLOAD'S PIECE LEAVES THE LEAF, three times: the request
	// queues behind that piece on its way out, and its answer behind whatever
	// the node has coming back, the worst instant for a request behind both.
	for i, seen := 0, len(leaving.all()); i < 3; i, seen = i+1, len(leaving.all()) {
		leaving.awaitPast(t, seen)
		markUp, markDown := fmt.Sprintf("mark.up.%d", i), fmt.Sprintf("mark.down.%d", i)
		marker(across.MemberBroker, markUp)
		marker(across.LeafBroker, markDown)
		reply := nats.NewInbox()
		// A LIVENESS BOUND, deciding nothing: the claim is the order below.
		answered, err := asker.SubscribeSync(reply)
		if err == nil {
			err = asker.PublishRequest(ask, reply, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		// THE REQUESTS GO ONE AT A TIME, so the first to arrive after the
		// marker is this one.
		isInfo := func(m *nats.Msg) bool { return m.Subject == info }
		upAhead, _ := up.between(t, markUp, isInfo, nil)
		asked := up.asked(markUp, isInfo)
		if late {
			sent.until(t, "no pull asked after the request ended", func(seen []*nats.Msg) bool {
				after := asked.after(seen)
				return slices.ContainsFunc(seen, func(m *nats.Msg) bool { return after[m] && endsPull(m) })
			})
			if err := answerer.Publish(reply, nil); err != nil {
				t.Fatal(err)
			}
		}
		_, err = answered.NextMsg(objstore.Stall)
		if err != nil {
			t.Fatalf("a request sent among an upload, a download and a replay on a link at the floor was "+
				"not answered within %v: %v", objstore.Stall, err)
		}
		_ = answered.Unsubscribe()
		downAhead, made := down.between(t, markDown, func(m *nats.Msg) bool { return m.Subject == reply },
			asked.after)
		ahead := upAhead + downAhead
		c := time.Duration(int64(ahead) * int64(objstore.MiBPace) / objstore.MiB)
		t.Logf("request %d: %d bytes ahead, %d toward the member and %d back, %v at the floor; "+
			"%d more asked after it crossed back while the member made its answer", i, ahead,
			upAhead, downAhead, c, made)
		if late && made == 0 {
			t.Errorf("request %d: nothing asked after it crossed ahead of its answer: it was not answered late", i)
		}
		if c > requestBudget {
			t.Errorf("request %d: %d bytes crossed the link ahead of it and its answer (%d toward the member, "+
				"%d back), %v at the floor: answered past the %v its %v term leaves after its own round trip",
				i, ahead, upAhead, downAhead, c, requestBudget, jsapi.RequestTerm)
		}
	}
}

// ONLY WHAT WAS ASKED BEFORE A REQUEST REACHED THE MEMBER COUNTS BACK against
// the window: what a pull sent after the request brought crossed ahead of its
// answer only while the member made it ([askedPulls.after], #2422). A pull is
// told by its end, never by the count it asked: its bytes end a replay's pull
// of 256 rows after eight (#4648).
//
// Mutation: count every delivery, or none, or by the count a pull asked, or
// take a heartbeat for an end, and this goes red.
func TestOnlyWhatWasAskedBeforeARequestCountsBack(t *testing.T) {
	t.Parallel()
	const request = "$JS.API.STREAM.INFO.REPLAY"
	pull := func(consumer, inbox string, batch int) *nats.Msg {
		return &nats.Msg{Subject: pullNext + consumer, Reply: inbox, Data: fmt.Appendf(nil, `{"batch":%d}`, batch)}
	}
	up := &ordered{}
	up.seen.Store(&[]*nats.Msg{
		pull("REPLAY.rows", "_INBOX.rows", 256),
		{Subject: "mark.up.0"},
		pull("OBJ_b.get", "_INBOX.get", 1),
		{Subject: request},
		pull("REPLAY.rows", "_INBOX.rows", 256),
		pull("OBJ_b.get", "_INBOX.get", 1),
	})
	asked := up.asked("mark.up.0", func(m *nats.Msg) bool { return m.Subject == request })
	ack := func(stream, consumer string, dseq int) *nats.Msg {
		// BOUND, as every message a watcher's subscription hands it is:
		// nats.go reads no metadata off an unbound one.
		return &nats.Msg{Sub: &nats.Subscription{}, Reply: fmt.Sprintf(
			"$JS.ACK.%s.%s.1.%d.%d.1700000000000000000.0", stream, consumer, dseq, dseq)}
	}
	status := func(inbox, code string) *nats.Msg {
		return &nats.Msg{Sub: &nats.Subscription{}, Subject: inbox, Header: nats.Header{"Status": {code}}}
	}
	crossed := []struct {
		what  string
		m     *nats.Msg
		after bool
	}{
		{"a row of the pull before the marker", ack("REPLAY", "rows", 1), false},
		{"a heartbeat of that pull", status("_INBOX.rows", "100"), false},
		{"a row after the heartbeat", ack("REPLAY", "rows", 2), false},
		{"the end of that pull, its bytes full", status("_INBOX.rows", "409"), false},
		{"a row of the pull after the request", ack("REPLAY", "rows", 3), true},
		{"a piece of the pull between marker and request", ack("OBJ_b", "get", 1), false},
		{"the end of that pull", status("_INBOX.get", "409"), false},
		{"a piece of the pull after the request", ack("OBJ_b", "get", 2), true},
		{"the end of the replay's pull after the request", status("_INBOX.rows", "409"), true},
		{"an acknowledgement, no delivery", &nats.Msg{Sub: &nats.Subscription{}, Subject: "_INBOX.a.b"}, false},
	}
	var seen []*nats.Msg
	for _, c := range crossed {
		seen = append(seen, c.m)
	}
	after := asked.after(seen)
	for _, c := range crossed {
		if after[c.m] != c.after {
			t.Errorf("%s: asked after the request = %v, want %v", c.what, after[c.m], c.after)
		}
	}
}

// A SPAN IS READ ONCE ITS OWN END IS SEEN, however late the record gets it.
// The requests of a case share a subject, so the first one's message, seen long
// before, would end the second one's wait with its marker and what crossed
// after it still on their way to the record (#3007).
//
// Mutation: wait in between for any message end matches, and this goes red.
func TestASpanIsReadOnceItsOwnEndIsSeen(t *testing.T) {
	t.Parallel()
	const request = "$JS.API.STREAM.INFO.REPLAY"
	isRequest := func(m *nats.Msg) bool { return m.Subject == request }
	synctest.Test(t, func(t *testing.T) {
		up := record(t)
		up.msgs <- &nats.Msg{Subject: "mark.up.0"}
		up.msgs <- &nats.Msg{Subject: request}
		if n, _ := up.between(t, "mark.up.0", isRequest, nil); n != 0 {
			t.Fatalf("the first request's span holds %d bytes, want none", n)
		}

		piece := &nats.Msg{Subject: "$O.b.C.x", Data: make([]byte, 1000)}
		pull := &nats.Msg{Subject: pullNext + "OBJ_b.get"}
		var late sync.WaitGroup
		defer late.Wait()
		late.Go(func() {
			for _, m := range []*nats.Msg{{Subject: "mark.up.1"}, piece, pull, {Subject: request}, piece} {
				time.Sleep(time.Second)
				up.msgs <- m
			}
		})
		if n, _ := up.between(t, "mark.up.1", isRequest, nil); n != piece.Size()+pull.Size() {
			t.Errorf("the second request's span holds %d bytes, want the %d seen between its marker and it",
				n, piece.Size()+pull.Size())
		}
		if got := up.asked("mark.up.1", isRequest).pulls["OBJ_b.get"]; got != 1 {
			t.Errorf("%d pulls came before the second request, want 1", got)
		}
	})
}

// A DOWNLOAD ACROSS A LINK HOLDS ONE PIECE AT A TIME.
//
// Across a link a get asks every pull itself, one piece each, bounded at that
// piece's bytes, and asks the next only once the last has ended: so the link
// carries at most one of its pieces at a time, which is what the link's
// window counts for it. Seen on the leaf, in the order its broker handled
// them, every pull the get sends and every piece the member delivers: never
// two pieces between two pulls, never a pull of more than a piece.
//
// Mutation: read across a link with a hand of four pieces, as a member's
// client does, and this goes red.
func TestADownloadAcrossALinkHoldsOnePieceAtATime(t *testing.T) {
	t.Parallel()
	across := kvtest.SlowLeaf(t, 32<<20)
	data := patterned(5*natsobj.MessageBytes + 1000)
	if err := open(t, client(t, across.MemberBroker)).Put(t.Context(), "pieces", bytes.NewReader(data),
		objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	b := openWith(t, client(t, across.LeafBroker), acrossLink())
	seen := watchInOrder(t, memberConn(t, across.LeafBroker), "_INBOX.>",
		"$JS."+jsapi.Domain+".API.CONSUMER.MSG.NEXT."+natsobj.Stream+".>")
	readBack(t, b, "pieces", data)

	// THE WATCHER IS ANOTHER CONNECTION, so the get may end before its last
	// piece is in the record: count once all six are.
	isPiece := func(m *nats.Msg) bool { return strings.HasPrefix(m.Subject, "$O."+natsobj.Bucket+".C.") }
	seen.until(t, "the get's six pieces were never all seen", func(seen []*nats.Msg) bool {
		n := 0
		for _, m := range seen {
			if isPiece(m) {
				n++
			}
		}
		return n >= 6
	})
	pulls, pieces, between := 0, 0, 0
	for _, m := range seen.all() {
		switch {
		case strings.Contains(m.Subject, "CONSUMER.MSG.NEXT"):
			var req server.JSApiConsumerGetNextRequest
			if err := json.Unmarshal(m.Data, &req); err != nil {
				t.Fatalf("a pull's request does not decode: %v", err)
			}
			if req.Batch != 1 || req.MaxBytes > natsobj.PieceBound(natsobj.MessageBytes) {
				t.Fatalf("a get across a link asked a pull of %d messages and %d bytes, want one piece's "+
					"%d at most", req.Batch, req.MaxBytes, natsobj.PieceBound(natsobj.MessageBytes))
			}
			pulls++
			between = 0
		case isPiece(m):
			pieces++
			if between++; between > 1 {
				t.Fatalf("two pieces crossed the link toward the leaf on one pull")
			}
		}
	}
	if pieces != 6 || pulls < pieces {
		t.Fatalf("the get read %d pieces on %d pulls, want its 6 pieces a pull each", pieces, pulls)
	}
}

// A WALK ACROSS A LINK ENDS AT ITS CONSUMER'S END.
//
// A ranged get walks its object's headers to its offset, and a listing walks
// the metadata, on pulls of up to a walk's batch bounded at the whole window.
// A pull the server holds once its consumer has nothing more holds the window
// to the pull's expiry: every ranged read and listing across a link, however
// fast, was answered seconds late, every transfer on the link held behind it.
// So every pull ends at its consumer's end. Seen on the leaf: every pull asks
// no_wait, and none ends at its expiry (408), only at the consumer's end (404).
//
// Mutation: ask the pulls without no_wait, and the walks end at 408.
func TestAWalkAcrossALinkEndsAtItsConsumersEnd(t *testing.T) {
	t.Parallel()
	across := kvtest.SlowLeaf(t, 32<<20)
	data := patterned(3*natsobj.MessageBytes + 1000)
	if err := open(t, client(t, across.MemberBroker)).Put(t.Context(), "walked", bytes.NewReader(data),
		objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	b := openWith(t, client(t, across.LeafBroker), acrossLink())
	seen := watchInOrder(t, memberConn(t, across.LeafBroker), "_INBOX.>",
		"$JS."+jsapi.Domain+".API.CONSUMER.MSG.NEXT."+natsobj.Stream+".>")
	off := int64(2*natsobj.MessageBytes + 10)
	r, err := b.Get(deadline(t), "walked", off, -1)
	if err != nil {
		t.Fatalf("a ranged get across a link: %v", err)
	}
	got, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil || !bytes.Equal(got, data[off:]) {
		t.Fatalf("a ranged get from %d across a link read %d bytes, %v; want the %d after it", off, len(got),
			err, len(data)-int(off))
	}
	listed := 0
	if err := b.List(deadline(t), func(objstore.Info) error { listed++; return nil }); err != nil || listed != 1 {
		t.Fatalf("a listing across a link named %d objects, %v; want the one put", listed, err)
	}

	// THE WATCHER IS ANOTHER CONNECTION: a pull's 404 reaches the reader first
	// and the watcher later, so count once every walk's pull has ended on the
	// watcher (a 404 each, or any 408) rather than when the get returns.
	seen.await(t, func(*nats.Msg) bool {
		walks, ends, expired := walkEnds(seen.all())
		return (walks >= 2 && ends >= walks) || expired > 0
	})
	walks, ends := 0, 0
	for _, m := range seen.all() {
		switch {
		case strings.Contains(m.Subject, "CONSUMER.MSG.NEXT"):
			var req server.JSApiConsumerGetNextRequest
			if err := json.Unmarshal(m.Data, &req); err != nil {
				t.Fatalf("a pull's request does not decode: %v", err)
			}
			if req.Batch > 1 {
				walks++
			}
			if !req.NoWait {
				t.Errorf("a pull of %d messages across a link was asked to wait out its expiry at its "+
					"consumer's end", req.Batch)
			}
		case m.Header.Get("Status") == "408":
			t.Errorf("a pull across a link ended at its expiry, holding its take of the window that long")
		case m.Header.Get("Status") == "404":
			ends++
		}
	}
	if walks < 2 || ends < 2 {
		t.Fatalf("the ranged get and the listing asked %d walks' pulls, %d ended at their consumer's end; "+
			"want both to walk and end there", walks, ends)
	}
}

// movingLink is a link meter that says the link moves while the case holds it
// moving, and has read nothing: the link's other traffic, as the case stages
// it, without a meter's socket.
type movingLink struct{ moving atomic.Bool }

func (l *movingLink) Moving(time.Duration) bool { return l.moving.Load() }
func (l *movingLink) Carried() (uint64, uint64) { return 0, 0 }

// A TRANSFER BEHIND A MOVING LINK IS NOT STALLED.
//
// Across a metered link a put's acknowledgement and a get's next piece queue
// behind whatever else the link is carrying, and a message at the transport's
// bound ahead of them holds them past their stall at the floor. The link is
// moving meanwhile, so neither is stalled: a transfer's silence is judged by
// the link's, never by its own acknowledgements alone. Here the stall is a
// second and the link carries three seconds of a bulk message ahead of each.
//
// Mutation: stall a put, or a get, on its own acknowledgements or pieces
// whatever its link does, and this goes red.
func TestATransferBehindAMovingLinkIsNotStalled(t *testing.T) {
	t.Parallel()
	const rate = 1 << 20
	across := kvtest.SlowLeaf(t, rate)
	data := patterned(2 * natsobj.MessageBytes)
	if err := open(t, client(t, across.MemberBroker)).Put(t.Context(), "behind", bytes.NewReader(data),
		objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	link := &movingLink{}
	b := openWith(t, client(t, across.LeafBroker), natsobj.Config{MaxBytes: testCeiling, Replicas: 1,
		AcrossLink: true, Window: jsapi.NewLinkWindow(), Link: link})
	natsobj.SetStall(b, time.Second)
	bulk := make([]byte, 3*rate)
	if _, err := rand.Read(bulk); err != nil {
		t.Fatal(err)
	}
	// A BULK MESSAGE EACH WAY, with a subscriber at the far end so the link
	// carries it, flushed so it is on the link ahead of the transfer.
	send := func(from, to *js.Server, subject string) {
		t.Helper()
		sub := memberConn(t, to)
		if _, err := sub.Subscribe(subject, func(*nats.Msg) {}); err != nil {
			t.Fatal(err)
		}
		if err := sub.Flush(); err != nil {
			t.Fatal(err)
		}
		pub := memberConn(t, from)
		if err := pub.Publish(subject, bulk); err != nil {
			t.Fatal(err)
		}
		if err := pub.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	link.moving.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	send(across.LeafBroker, across.MemberBroker, "bulk.up")
	if err := b.Put(ctx, "put-behind", bytes.NewReader(patterned(1000)), objstore.PutMeta{}); err != nil {
		t.Fatalf("a put behind a bulk message on a moving link = %v; want it stored", err)
	}

	r, err := b.Get(ctx, "behind", 0, -1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	first := make([]byte, natsobj.MessageBytes)
	if _, err := io.ReadFull(r, first); err != nil {
		t.Fatal(err)
	}
	send(across.MemberBroker, across.LeafBroker, "bulk.down")
	rest, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("a get whose next piece queued behind a bulk message on a moving link = %v; want it read", err)
	}
	if got := append(first, rest...); !bytes.Equal(got, data) {
		t.Fatalf("the get read %d bytes, want the %d stored", len(got), len(data))
	}
}

// A LEADER'S READ OF A WHOLE PIECE ACROSS A LINK IS LET OUT ALONE.
//
// A read that asks the stream's leader what follows on an object's pieces is
// answered with a whole piece, more than the link's window crosses in a
// request's term. So it takes the window alone: it waits while anything else
// holds any of it, even a byte, and holds it whole until its answer is in. On
// a member's own client, which crosses no link, it takes nothing.
//
// Mutation: ask the leader without taking the window, and this goes red.
func TestCaughtUpAcrossALinkIsLetOutAlone(t *testing.T) {
	t.Parallel()
	across := kvtest.SlowLeaf(t, 32<<20)
	member := open(t, client(t, across.MemberBroker))
	if err := member.Put(t.Context(), "piece", bytes.NewReader(patterned(1000)), objstore.PutMeta{}); err != nil {
		t.Fatal(err)
	}
	pieces := natsobj.PieceSubject("") + ">"
	window := jsapi.NewLinkWindow()
	b := openWith(t, client(t, across.LeafBroker), natsobj.Config{MaxBytes: testCeiling, Replicas: 1,
		AcrossLink: true, Window: window})
	if err := window.Take(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := natsobj.CaughtUp(t.Context(), b, pieces, 0)
		done <- err
	}()
	for {
		if _, waiting := window.Held(); waiting == 1 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("a leader's read of a piece across a link was answered (%v) beside a byte the "+
				"window held", err)
		default:
			runtime.Gosched()
		}
	}
	window.Give(1)
	if err := <-done; err != nil {
		t.Fatalf("a leader's read of a piece let out alone: %v", err)
	}
	if held, waiting := window.Held(); held != 0 || waiting != 0 {
		t.Fatalf("the read done, the window holds %d bytes with %d waiting", held, waiting)
	}

	whole := member.Window()
	if err := whole.Take(t.Context(), whole.Size()); err != nil {
		t.Fatal(err)
	}
	defer whole.Give(whole.Size())
	if _, err := natsobj.CaughtUp(t.Context(), member, pieces, 0); err != nil {
		t.Fatalf("a leader's read on a member's own client, its puts' window full: %v", err)
	}
}

// randomBytes is n bytes no link's compression shrinks.
func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// memberConn is a connection of srv's own, for a watcher, a responder or a
// publisher of a case's.
func memberConn(t *testing.T, srv *js.Server) *nats.Conn {
	t.Helper()
	nc, err := srv.Conn()
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	return nc
}

// ordered is what one connection's subscriptions saw, in the order its
// server sent it: every subscription feeds one channel, which nats.go fills
// from the connection's one read loop.
type ordered struct {
	msgs    chan *nats.Msg
	arrived chan struct{}
	seen    atomic.Pointer[[]*nats.Msg]
}

// watchInOrder subscribes nc to subjects, every one into one ordered record.
func watchInOrder(t *testing.T, nc *nats.Conn, subjects ...string) *ordered {
	t.Helper()
	w := record(t)
	for _, subject := range subjects {
		sub, err := nc.ChanSubscribe(subject, w.msgs)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return w
}

// record is an ordered record of what is sent on its msgs.
func record(t *testing.T) *ordered {
	t.Helper()
	w := &ordered{msgs: make(chan *nats.Msg, 1<<14), arrived: make(chan struct{}, 1)}
	w.seen.Store(&[]*nats.Msg{})
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case m := <-w.msgs:
				next := append(append([]*nats.Msg(nil), *w.seen.Load()...), m)
				w.seen.Store(&next)
				select {
				case w.arrived <- struct{}{}:
				default:
				}
			case <-stop:
				return
			}
		}
	}()
	return w
}

// walkEnds counts, in msgs, the pulls of more than one message (walks) and
// the statuses that end a pull at its consumer's end (404) or its expiry (408).
func walkEnds(msgs []*nats.Msg) (walks, ends, expired int) {
	for _, m := range msgs {
		switch {
		case strings.Contains(m.Subject, "CONSUMER.MSG.NEXT"):
			var req server.JSApiConsumerGetNextRequest
			if json.Unmarshal(m.Data, &req) == nil && req.Batch > 1 {
				walks++
			}
		case m.Header.Get("Status") == "404":
			ends++
		case m.Header.Get("Status") == "408":
			expired++
		}
	}
	return walks, ends, expired
}

// all is every message w saw so far, in order.
func (w *ordered) all() []*nats.Msg { return *w.seen.Load() }

// await returns once w has seen a message match says is one.
func (w *ordered) await(t *testing.T, match func(*nats.Msg) bool) {
	t.Helper()
	w.until(t, "the watched transfer never crossed the link", func(seen []*nats.Msg) bool {
		return slices.ContainsFunc(seen, match)
	})
}

// until returns once there says it is, of everything w has seen, and fails
// with never at its liveness bound.
func (w *ordered) until(t *testing.T, never string, there func([]*nats.Msg) bool) {
	t.Helper()
	deadline := time.After(time.Minute) //fixedwait:liveness
	for !there(w.all()) {
		select {
		case <-w.arrived:
		case <-deadline:
			t.Fatalf("%s; of %d messages seen, the subjects began %v", never, len(w.all()), w.kinds())
		}
	}
}

// kinds is the first two tokens of each subject w saw, and its reply's.
func (w *ordered) kinds() map[string]int {
	k := map[string]int{}
	for _, m := range w.all() {
		k[prefix(m.Subject)+" <- "+prefix(m.Reply)]++
	}
	return k
}

// prefix is a subject's first two tokens.
func prefix(subject string) string {
	tokens := strings.SplitN(subject, ".", 3)
	return strings.Join(tokens[:min(2, len(tokens))], ".")
}

// awaitPast returns once w has seen more than n messages.
func (w *ordered) awaitPast(t *testing.T, n int) {
	t.Helper()
	w.await(t, func(*nats.Msg) bool { return len(w.all()) > n })
}

// between is the bytes of everything w saw after the message on marker and
// before the first that end says ends the span, and of those the bytes of
// what apart, asked of all w saw, sets outside the count (none when nil). It returns
// once w has seen THAT end: an earlier span's, which end may match too, says
// nothing of whether this one has reached w's record yet (#3007).
func (w *ordered) between(t *testing.T, marker string, end func(*nats.Msg) bool,
	apart func([]*nats.Msg) map[*nats.Msg]bool) (counted, set int) {

	t.Helper()
	var span, all []*nats.Msg
	w.until(t, "the span after "+marker+" never ended", func(seen []*nats.Msg) bool {
		from := slices.IndexFunc(seen, func(m *nats.Msg) bool { return m.Subject == marker })
		if from < 0 {
			return false
		}
		to := slices.IndexFunc(seen[from+1:], end)
		if to < 0 {
			return false
		}
		span, all = seen[from+1:][:to], seen
		return true
	})
	var outside map[*nats.Msg]bool
	if apart != nil {
		outside = apart(all)
	}
	for _, m := range span {
		if outside[m] {
			set += m.Size()
		} else {
			counted += m.Size()
		}
	}
	return counted, set
}

// pullNext is the subject a pull reaches a member's JetStream on, less its
// stream and consumer.
const pullNext = "$JS.API.CONSUMER.MSG.NEXT."

// askedPulls is the pulls that reached the member before a request did: how
// many of each consumer ("stream.consumer"), and whose each inbox is.
type askedPulls struct {
	pulls map[string]int
	inbox map[string]string
}

// asked is every pull w saw, from its start, before the span after marker
// ended (end). Asked once between has returned for that span: before its end
// is seen, it is the pulls seen so far.
func (w *ordered) asked(marker string, end func(*nats.Msg) bool) askedPulls {
	a, in := askedPulls{pulls: map[string]int{}, inbox: map[string]string{}}, false
	for _, m := range w.all() {
		switch {
		case m.Subject == marker:
			in = true
		case in && end(m):
			return a
		case strings.HasPrefix(m.Subject, pullNext):
			consumer := strings.TrimPrefix(m.Subject, pullNext)
			a.pulls[consumer]++
			a.inbox[m.Reply] = consumer
		}
	}
	return a
}

// after is what, of seen from its consumers' start, a pull sent after a's
// brought. A consumer's pulls here go one at a time on one inbox, each ended by
// a status there ([jsapi.Pulls]), so a delivery is of the pull after those that
// ended before it, whatever count each asked. An end that no status told only
// ever counts more.
func (a askedPulls) after(seen []*nats.Msg) map[*nats.Msg]bool {
	ended, after := map[string]int{}, map[*nats.Msg]bool{}
	for _, m := range seen {
		consumer, known := a.inbox[m.Subject]
		if md, err := m.Metadata(); err == nil {
			consumer, known = md.Stream+"."+md.Consumer, true
		}
		if !known {
			continue
		}
		after[m] = ended[consumer] >= a.pulls[consumer]
		if endsPull(m) {
			ended[consumer]++
		}
	}
	return after
}

// endsPull reports a status that ends a pull: every one but a heartbeat.
func endsPull(m *nats.Msg) bool {
	status := m.Header.Get("Status")
	return status != "" && status != jsapi.StatusHeartbeat
}

// replayStand is a stream of rows a case pulls as a memory replay does.
type replayStand struct {
	nc   *nats.Conn
	api  jsapi.API
	cons jetstream.Consumer
	// rows is how many the stream holds, and taken how many the pulls
	// delivered: a replay ends once it has them all.
	rows, taken int
}

// replayRows makes a stream of rows on the member, each 16 KiB, and a
// consumer of it the leaf reads: what a seat's hydration pulls across the
// link.
func replayRows(t *testing.T, member, leaf jetstream.JetStream) *replayStand {
	t.Helper()
	ctx := t.Context()
	if _, err := member.CreateStream(ctx, jetstream.StreamConfig{Name: "REPLAY", Subjects: []string{"replay.>"},
		Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	const rows = 128
	row := randomBytes(t, 16<<10)
	for range rows {
		if _, err := member.Publish(ctx, "replay.row", row); err != nil {
			t.Fatal(err)
		}
	}
	// KEPT while its pulls wait their turn in the window, past the five
	// idle seconds the broker otherwise reaps an ephemeral consumer at.
	cons, err := leaf.CreateConsumer(ctx, "REPLAY", jetstream.ConsumerConfig{
		AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	api, err := jsapi.Of(leaf)
	if err != nil {
		t.Fatal(err)
	}
	return &replayStand{nc: leaf.Conn(), api: api, cons: cons, rows: rows}
}

// pull reads the rows as a memory replay across a link does, until it has
// them all or ctx ends: one pull at a time, each taking the window whole
// before it is asked and giving it back once it ends.
func (s *replayStand) pull(ctx context.Context, window *jsapi.Window) {
	p, err := jsapi.NewPulls(s.nc, s.api, "REPLAY", s.cons, jsprovision.Clustered(false).Timing())
	if err != nil {
		return
	}
	defer p.Stop()
	for ctx.Err() == nil && s.taken < s.rows {
		if window.Take(ctx, window.Size()) != nil {
			return
		}
		err := s.one(ctx, p, window.Size())
		window.Give(window.Size())
		if err != nil {
			return
		}
	}
}

// one asks a pull of bound bytes and reads it until it ends.
func (s *replayStand) one(ctx context.Context, p *jsapi.Pulls, bound int) error {
	if err := p.Ask(256, bound, 30*time.Second, 5*time.Second); err != nil {
		return err
	}
	for {
		ev, err := p.Next(ctx)
		switch {
		case err != nil:
			return err
		case ev.Kind == jsapi.Refused:
			return errors.New(ev.Description)
		}
		if ev.Kind == jsapi.Delivered {
			s.taken++
		}
		if ev.Ended {
			return nil
		}
	}
}

// A LISTING ACROSS A LINK NAMES EVERY OBJECT, however many pulls it takes. Its
// pulls were bounded by the window's bytes, and the server never delivers the
// name that did not fit one: a listing on a healthy broker lost a name a pull,
// and the collector abandoned the pieces of each. The window is small here, so
// a few names take several pulls.
//
// Mutation: bound a listing's pull by bytes, and this goes red.
func TestAListingAcrossALinkNamesEveryObject(t *testing.T) {
	t.Parallel()
	leaf := leafClient(t)
	b := openWith(t, leaf, acrossLink())
	var want []string
	for i := range 40 {
		name := objstore.KeyAt(time.Unix(int64(1_700_000_000+i), 0)).Name()
		if err := b.Put(t.Context(), name, strings.NewReader("held"),
			objstore.PutMeta{ContentType: "application/octet-stream"}); err != nil {
			t.Fatal(err)
		}
		want = append(want, name)
	}
	slices.Sort(want)
	small, err := jsapi.NewWindow(4 << 10)
	if err != nil {
		t.Fatal(err)
	}
	natsobj.SetWindow(b, small)
	names, short := watch(t, b).run(t, b)
	if !slices.Equal(names, want) {
		t.Errorf("a listing across a link named %d of %d objects", len(names), len(want))
	}
	if short {
		t.Error("the broker dropped a name of a listing across a link, which read it from the leader")
	}
	if err := b.Pending(deadline(t), func(p objstore.Pending) error {
		return fmt.Errorf("the pieces %s of a finished object were answered as an unfinished upload", p.ID)
	}); err != nil {
		t.Errorf("a pass over the unfinished uploads across a link: %v", err)
	}
}
