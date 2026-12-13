package platformmail

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

const testKeyID = "6f1c0a9e2b7d4c3a8e5f1b2c3d4e5f60"

var testKey = bytes.Repeat([]byte{7}, 32)

// clock is a test's hand-moved clock.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// set moves the clock to at.
func (c *clock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

// received is one request the stand-in hook took.
type received struct {
	signature string
	body      string
}

// standIn is a mail hook answering each request with the next status of a
// script (the last one repeats) and recording what it was sent.
type standIn struct {
	mu       sync.Mutex
	script   []int
	after    string
	raw      string // answered instead of the contract's body, where set
	requests []received
}

func (s *standIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests = append(s.requests, received{signature: r.Header.Get(SignatureHeader), body: string(body)})
	status := s.script[0]
	if len(s.script) > 1 {
		s.script = s.script[1:]
	}
	after, raw := s.after, s.raw
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if after != "" {
		w.Header().Set("Retry-After", after)
	}
	w.WriteHeader(status)
	if raw != "" {
		_, _ = io.WriteString(w, raw)
		return
	}
	switch status {
	case http.StatusAccepted:
		_, _ = io.WriteString(w, `{"status":"queued"}`)
	case http.StatusOK:
		_, _ = io.WriteString(w, `{"status":"duplicate"}`)
	default:
		_, _ = fmt.Fprintf(w, `{"error":"refused","detail":"status %d"}`, status)
	}
}

func (s *standIn) taken() []received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]received(nil), s.requests...)
}

// rig is a fleet's queue, a keyring and a hook a test's outboxes share. Its
// clock is the register's: every node on it reads its own off it.
type rig struct {
	t      *testing.T
	fleet  *memory.Fleet
	cipher secrets.Cipher
	clock  *clock
	hook   *standIn
	server *httptest.Server
}

func newRig(t *testing.T, script ...int) *rig {
	t.Helper()
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	hook := &standIn{script: script}
	server := httptest.NewServer(hook)
	t.Cleanup(server.Close)
	c := &clock{at: contractNow}
	fleet := memory.NewFleet()
	fleet.Clock = c.now
	return &rig{t: t, fleet: fleet, cipher: cipher, clock: c, hook: hook, server: server}
}

// outbox is one node's outbox on the rig, its clock the register's.
func (r *rig) outbox(sweep bool) *Outbox { return r.node(0, sweep) }

// node is one node's outbox on the rig whose own clock runs skew from the
// register's, its hook's and its fleet time's alike.
func (r *rig) node(skew time.Duration, sweep bool) *Outbox {
	r.t.Helper()
	o, _ := r.outboxOn(r.fleet, skew, sweep)
	return o
}

// outboxOn is a node's outbox over store, skew from the rig's clock,
// recording into a recorder of its own.
func (r *rig) outboxOn(store Store, skew time.Duration, sweep bool) (*Outbox, *metrics.Recorder) {
	r.t.Helper()
	rec, err := metrics.New()
	if err != nil {
		r.t.Fatal(err)
	}
	now := func() time.Time { return r.clock.now().Add(skew) }
	h := NewHook(r.server.URL+"/v1/mail", testKeyID, testKey, now)
	h.client = r.server.Client()
	o, err := New(Options{Store: store, Clock: fleettime.New(now, nil), Cipher: r.cipher, Hook: h, Sweep: sweep,
		Metrics: rec, Now: now})
	if err != nil {
		r.t.Fatal(err)
	}
	return o, rec
}

func (r *rig) queued() []coord.PlatformMail {
	r.t.Helper()
	all, err := r.fleet.ListPlatformMail(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	return all
}

func exampleMail(t *testing.T) Mail {
	t.Helper()
	m, err := exampleInvitation().Mail(contractNow)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// deadline is how long the example's mail is worth sending: until its link
// stops working.
func deadline() time.Duration { return exampleExpiresIn }

// A MAIL THE HOOK TOOK LEAVES THE QUEUE after one attempt, carrying the
// contract's body and a signature over it made at the attempt.
func TestAMailTheHookTookLeavesTheQueue(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusAccepted, http.StatusOK} {
		r := newRig(t, status)
		o := r.outbox(true)
		if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
			t.Fatal(err)
		}
		o.Pass(t.Context())
		got := r.hook.taken()
		if len(got) != 1 {
			t.Fatalf("%d: the hook took %d requests, want 1", status, len(got))
		}
		if got[0].body != exampleBody {
			t.Errorf("%d: body = %s, want the contract's", status, got[0].body)
		}
		if want := Sign(testKeyID, testKey, []byte(exampleBody), contractNow); got[0].signature != want {
			t.Errorf("%d: signature = %s, want %s", status, got[0].signature, want)
		}
		if left := r.queued(); len(left) != 0 {
			t.Errorf("%d: a mail the hook took is still queued: %+v", status, left)
		}
	}
}

// AN OUTAGE DELAYS MAIL AND NEVER LOSES IT: no answer, a cap, an outage and
// a status the contract does not name are each retried, with the same key,
// signed afresh, after the backoff or the hook's Retry-After where longer,
// until the hook takes the mail.
func TestAnOutageDelaysMailAndNeverLosesIt(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusNotFound, http.StatusBadGateway, http.StatusAccepted)
	o := r.outbox(true)
	if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 5; attempt++ {
		next := o.Pass(t.Context())
		left := r.queued()
		if len(left) != 1 {
			t.Fatalf("attempt %d: queue = %+v; a retried mail must stay", attempt, left)
		}
		want := backoffBase << (attempt - 1)
		if due := left[0].NextAfter; due < want*8/10 || due > want*12/10 {
			t.Errorf("attempt %d is next due %s after it, want %s within its jitter", attempt, due, want)
		}
		// THE HOOK IS HELD until the mail is due again, so the loop wakes then
		// and not at a poll that could only find the hold.
		if next != left[0].NextAfter {
			t.Errorf("attempt %d: the loop wakes in %s, not when the hold ends (%s)", attempt, next, left[0].NextAfter)
		}
		if left[0].Attempts != attempt || left[0].Answer == 0 {
			t.Errorf("attempt %d: record = %+v", attempt, left[0])
		}
		// NOT DUE, NOT SENT: a pass before the backoff sends nothing.
		o.Pass(t.Context())
		if n := len(r.hook.taken()); n != attempt {
			t.Fatalf("attempt %d: the hook took %d requests before the mail was due", attempt, n)
		}
		r.clock.advance(left[0].NextAfter)
	}
	o.Pass(t.Context())
	got := r.hook.taken()
	if len(got) != 6 || len(r.queued()) != 0 {
		t.Fatalf("after the outage: %d requests, %d queued; want 6 and none", len(got), len(r.queued()))
	}
	for i, req := range got {
		if req.body != exampleBody {
			t.Errorf("attempt %d sent another body (another key?): %s", i+1, req.body)
		}
	}
	if got[0].signature == got[5].signature {
		t.Error("the last attempt carried the first one's signature; each attempt must be signed when it is sent")
	}
}

// THE HOOK'S RETRY-AFTER IS A FLOOR: a cap that asks for a minute is not
// asked again in five seconds.
func TestARetryAfterLongerThanTheBackoffIsHonoured(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusTooManyRequests)
	r.hook.after = "90"
	o := r.outbox(true)
	if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
		t.Fatal(err)
	}
	o.Pass(t.Context())
	left := r.queued()
	if len(left) != 1 || left[0].NextAfter != 90*time.Second {
		t.Errorf("queue after a 429 asking 90 s = %+v", left)
	}
}

// A REFUSED MAIL IS DROPPED AFTER ONE ATTEMPT: sending it again changes
// nothing, and the contract says not to.
func TestARefusedMailIsDroppedAndNeverRetried(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity} {
		r := newRig(t, status)
		o := r.outbox(true)
		if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
			t.Fatal(err)
		}
		o.Pass(t.Context())
		r.clock.advance(backoffCeiling)
		o.Pass(t.Context())
		if n, left := len(r.hook.taken()), r.queued(); n != 1 || len(left) != 0 {
			t.Errorf("%d: %d requests and %+v queued; want one and none", status, n, left)
		}
	}
}

// GIVE-UP IS THE LINK'S EXPIRY: a mail still unsent then is dropped without
// another attempt, since its link no longer works.
func TestAMailPastItsDeadlineIsDroppedUnsent(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusServiceUnavailable)
	o := r.outbox(true)
	if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
		t.Fatal(err)
	}
	o.Pass(t.Context())
	r.clock.set(contractNow.Add(deadline()))
	o.Pass(t.Context())
	if n, left := len(r.hook.taken()), r.queued(); n != 1 || len(left) != 0 {
		t.Errorf("at the deadline: %d requests and %+v queued; want the first attempt only, and none", n, left)
	}
}

// OF THE NODES THAT FIND ONE MAIL DUE, ONE SENDS IT: an attempt is claimed by
// a compare-and-set on the record's version.
func TestEachAttemptIsSentByOneNode(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusServiceUnavailable)
	nodes := []*Outbox{r.outbox(true), r.outbox(true), r.outbox(true), r.outbox(true)}
	if err := nodes[0].Queue(t.Context(), exampleMail(t), deadline()); err != nil {
		t.Fatal(err)
	}
	for round := 1; round <= 3; round++ {
		var wg sync.WaitGroup
		for _, node := range nodes {
			wg.Go(func() { node.Pass(t.Context()) })
		}
		wg.Wait()
		if n := len(r.hook.taken()); n != round {
			t.Fatalf("round %d: the hook took %d requests from four nodes, want %d", round, n, round)
		}
		r.clock.advance(backoffCeiling)
	}
}

// A NODE THAT DIED MID-ATTEMPT HANDS THE MAIL ON when its claim's hold
// lapses, and not before.
func TestAClaimLapsesToAPeer(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusAccepted)
	r.deadClaim(t)
	peer := r.outbox(true)
	peer.Pass(t.Context())
	if n := len(r.hook.taken()); n != 0 {
		t.Fatalf("a peer sent a mail another node's claim holds (%d requests)", n)
	}
	r.clock.advance(claimHold)
	peer.Pass(t.Context())
	if n, left := len(r.hook.taken()), r.queued(); n != 1 || len(left) != 0 {
		t.Errorf("after the hold lapsed: %d requests and %+v queued; want one and none", n, left)
	}
}

// deadClaim queues inv-1 and claims its first attempt as a node that then
// died would, on the register's clock now.
func (r *rig) deadClaim(t *testing.T) {
	t.Helper()
	if _, _, err := r.fleet.QueuePlatformMail(t.Context(), coord.PlatformMail{Key: "inv-1", Template: "invitation",
		Sealed: mustSeal(t, r), DeadlineAfter: deadline()}); err != nil {
		t.Fatal(err)
	}
	dead, _, err := r.fleet.PlatformMail(t.Context(), "inv-1")
	if err != nil {
		t.Fatal(err)
	}
	dead.Attempts, dead.NextAfter = 1, claimHold
	if _, won, err := r.fleet.UpdatePlatformMail(t.Context(), dead); err != nil || !won {
		t.Fatalf("the dead node's claim: %v %v", won, err)
	}
}

// NODES AN HOUR EITHER SIDE OF THE REGISTER JUDGE EVERY MAIL ON ITS CLOCK
// (ADR-0210): a node an hour ahead neither takes a dead peer's attempt inside
// its claim's hold nor drops a mail inside its deadline, and a node an hour
// behind attempts none past it.
//
// Mutation: judge Due, Expired or the attempt's deadline on the node's own
// clock, and this is red.
func TestNodesAnHourApartJudgeEveryMailOnTheRegistersClock(t *testing.T) {
	t.Parallel()
	t.Run("a claim's hold", func(t *testing.T) {
		r := newRig(t, http.StatusAccepted)
		r.deadClaim(t)
		ahead := r.node(time.Hour, true)
		r.clock.advance(claimHold - time.Second)
		ahead.Pass(t.Context())
		if n := len(r.hook.taken()); n != 0 {
			t.Fatalf("a node an hour ahead took a dead peer's attempt inside its hold (%d requests)", n)
		}
		r.clock.advance(time.Second)
		ahead.Pass(t.Context())
		if n, left := len(r.hook.taken()), r.queued(); n != 1 || len(left) != 0 {
			t.Errorf("once the hold lapsed on the register: %d requests and %+v queued; want one and none", n, left)
		}
	})
	t.Run("a mail's deadline", func(t *testing.T) {
		r := newRig(t, http.StatusServiceUnavailable)
		ahead, behind := r.node(time.Hour, true), r.node(-time.Hour, true)
		if err := ahead.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
			t.Fatal(err)
		}
		r.clock.set(contractNow.Add(deadline() - time.Second))
		ahead.Pass(t.Context())
		if left := r.queued(); len(left) != 1 {
			t.Fatalf("a node an hour ahead dropped a mail a second inside its deadline: %+v queued", left)
		}
		sent := len(r.hook.taken())
		r.clock.advance(time.Second)
		behind.Pass(t.Context())
		if n, left := len(r.hook.taken()), r.queued(); n != sent || len(left) != 0 {
			t.Errorf("at the deadline, a node an hour behind made %d attempts and left %+v; want none and none",
				n-sent, left)
		}
	})
}

// linkWithin is the error a queueing node's measure of the fleet's time may
// carry, inside the outbox's cap (fleettime.WindowClockErr).
const linkWithin = 5 * time.Second

// queueInvitationOn queues an invitation whose link passes an hour after the
// rig's instant, from a node whose measure of the fleet's time errs by off
// within linkWithin, and returns that node's outbox and the link's deadline.
func (r *rig) queueInvitationOn(off time.Duration) (*Outbox, time.Time) {
	r.t.Helper()
	measured := fleettime.New(r.clock.now, func() (time.Duration, time.Duration, bool) { return off, linkWithin, true })
	h := NewHook(r.server.URL+"/v1/mail", testKeyID, testKey, r.clock.now)
	h.client = r.server.Client()
	o, err := New(Options{Store: r.fleet, Clock: measured, Cipher: r.cipher, Hook: h, Now: r.clock.now})
	if err != nil {
		r.t.Fatal(err)
	}
	inv := exampleInvitation()
	inv.ExpiresAt = fleettime.New(r.clock.now, nil).DeadlineIn(time.Hour)
	if err := o.QueueInvitation(r.t.Context(), inv); err != nil {
		r.t.Fatal(err)
	}
	return o, inv.ExpiresAt.Shown()
}

// AN INVITATION'S MAIL IS NEVER DROPPED WHILE ITS LINK IS HONOURED: queued for
// the least time the link has left, read at the fleet's earliest, so on the
// register's clock it is still attempted the instant before the link's
// deadline, however the queueing node's measure errs within its bound. No
// node judges the link passed before then (fleettime's Deadline).
//
// Mutation: queue it for the time left at the fleet's latest, and a node whose
// measure errs late drops it twice its bound before the deadline: red.
func TestAnInvitationsMailIsAttemptedUntilItsLinksDeadline(t *testing.T) {
	t.Parallel()
	for _, off := range []time.Duration{-linkWithin, 0, linkWithin} {
		r := newRig(t, http.StatusAccepted)
		o, deadline := r.queueInvitationOn(off)
		r.clock.set(deadline.Add(-time.Nanosecond))
		o.Pass(t.Context())
		if n := len(r.hook.taken()); n != 1 {
			t.Errorf("measure off by %s: the instant before its link's deadline, the mail had %d attempts, want 1",
				off, n)
		}
	}
}

// AN INVITATION'S MAIL IS ATTEMPTED AT MOST 2w + d_leader PAST ITS LINK'S END:
// twice the queueing node's bound w, and the disagreement d_leader between the
// register leader that stamped it and the one judging it after a failover,
// two members each within objstore.AssumedClockSkew of the fleet: two hours.
//
// Mutation: queue it for longer than the least time left, and this is red.
func TestAnInvitationsMailIsDroppedTwiceItsBoundAndALeadersSkewPastItsLink(t *testing.T) {
	t.Parallel()
	const leaderBehind = 2 * time.Hour
	for _, off := range []time.Duration{-linkWithin, 0, linkWithin} {
		r := newRig(t, http.StatusAccepted)
		o, deadline := r.queueInvitationOn(off)
		r.fleet.Clock = func() time.Time { return r.clock.now().Add(-leaderBehind) }
		r.clock.set(deadline.Add(2*linkWithin + leaderBehind))
		o.Pass(t.Context())
		if n, left := len(r.hook.taken()), r.queued(); n != 0 || len(left) != 0 {
			t.Errorf("measure off by %s: 2w + d_leader past its link's end, the mail had %d attempts and %d "+
				"records left, want none and none", off, n, len(left))
		}
	}
}

func mustSeal(t *testing.T, r *rig) string {
	t.Helper()
	m := exampleMail(t)
	m.IdempotencyKey = "inv-1"
	sealed, err := r.outbox(true).seal(m)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// A NODE THAT DOES NOT SWEEP sends what it queued once and leaves the rest,
// and its own retries, to the nodes that do.
func TestANodeThatDoesNotSweepAttemptsOnlyWhatItQueued(t *testing.T) {
	t.Parallel()
	// ONE 503 FOR THE INGRESS NODE'S OWN ATTEMPT, then a hook that takes mail,
	// so the sweeper's pass sends both and is held by nothing.
	r := newRig(t, http.StatusServiceUnavailable, http.StatusAccepted)
	if _, _, err := r.fleet.QueuePlatformMail(t.Context(), coord.PlatformMail{Key: "inv-1", Template: "invitation",
		Sealed: mustSeal(t, r), DeadlineAfter: deadline()}); err != nil {
		t.Fatal(err)
	}
	ingress := r.outbox(false)
	ingress.Pass(t.Context())
	if n := len(r.hook.taken()); n != 0 {
		t.Fatalf("a node that does not sweep sent a peer's mail (%d requests)", n)
	}
	if err := ingress.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
		t.Fatal(err)
	}
	ingress.Pass(t.Context())
	r.clock.advance(backoffCeiling)
	ingress.Pass(t.Context())
	if n := len(r.hook.taken()); n != 1 {
		t.Errorf("a node that does not sweep made %d attempts at its own mail, want its first only", n)
	}
	r.outbox(true).Pass(t.Context())
	if n := len(r.hook.taken()); n != 3 {
		t.Errorf("%d attempts in all, want the ingress node's one and the sweeper's two (3)", n)
	}
}

// THE QUEUE HOLDS NO ADDRESS OR LINK IN THE CLEAR, and a sealed body moved
// onto another mail's record does not open there.
func TestTheQueueHoldsTheMailSealedToItsKey(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusAccepted)
	o := r.outbox(true)
	if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
		t.Fatal(err)
	}
	left := r.queued()
	if len(left) != 1 {
		t.Fatalf("queue = %+v", left)
	}
	for _, clear := range []string{"ada@example.com", "acme.example.com", "7Yx2kQ", "Grace Hopper"} {
		if strings.Contains(left[0].Sealed, clear) || strings.Contains(left[0].Template, clear) {
			t.Errorf("the queued record holds %q in the clear", clear)
		}
	}
	moved := left[0]
	moved.Key = "inv-other"
	if _, err := o.open(moved); err == nil {
		t.Error("a sealed mail opened under another mail's key")
	}
}

// THE WIDEST MAIL A TEMPLATE ALLOWS IS QUEUED: every field at its bound, in
// the characters that encode widest, seals within the record's bound, so a
// mail Check passes is never refused for its size.
//
// Mutation: escape markup in the sealed JSON, where an ampersand is six bytes,
// and this fails.
func TestTheWidestInvitationFitsItsRecord(t *testing.T) {
	t.Parallel()
	const domain = "@example.com"
	link := "https://acme.example.com/"
	for name, c := range map[string]struct{ text, uri string }{
		"ampersands":      {"&", "&"},
		"quotes":          {`"`, "'"},
		"four-byte runes": {"\U0001F600", "&"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, http.StatusAccepted)
			widest := Invitation{
				ID:          strings.Repeat("0", coord.MaxPlatformMailKeyBytes-len(InvitationKey(""))),
				To:          strings.Repeat("&", maxAddressBytes-len(domain)) + domain,
				CompanyName: strings.Repeat(c.text, maxNameRunes),
				InviterName: strings.Repeat(c.text, maxNameRunes),
				Link:        link + strings.Repeat(c.uri, maxLinkBytes-len(link)),
				ExpiresAt:   expiresIn(MaxExpiryAhead),
				Role:        RoleMember,
			}
			if err := r.outbox(true).QueueInvitation(t.Context(), widest); err != nil {
				t.Fatalf("the widest invitation is not queued: %v", err)
			}
			if left := r.queued(); len(left) != 1 || len(left[0].Sealed) > coord.MaxPlatformMailSealedBytes {
				t.Errorf("the queue holds %d records after the widest invitation; want one within %d bytes",
					len(left), coord.MaxPlatformMailSealedBytes)
			}
		})
	}
}

// THE QUEUE IS BOUNDED: past MaxQueued a mail is refused with ErrFull, and
// its issuer hands the link over instead.
func TestTheQueueIsBounded(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusAccepted)
	for i := range MaxQueued {
		if _, _, err := r.fleet.QueuePlatformMail(t.Context(), coord.PlatformMail{Key: fmt.Sprintf("inv-%d", i),
			Template: "invitation", Sealed: "enc:v1:k1:x", DeadlineAfter: deadline()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.outbox(true).Queue(t.Context(), exampleMail(t), deadline()); !errors.Is(err, ErrFull) {
		t.Errorf("Queue on a full queue = %v, want ErrFull", err)
	}
}

// QUEUEING ONE MAIL TWICE IS ONE MAIL: a retried request that issued the same
// invitation leaves the first queued as it was.
func TestQueueingAKeyAgainKeepsTheFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusAccepted)
	o := r.outbox(true)
	for range 2 {
		if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
			t.Fatal(err)
		}
	}
	if left := r.queued(); len(left) != 1 {
		t.Errorf("queue after two queues of one key = %+v, want one mail", left)
	}
}

// THE ANSWERS ARE CLASSIFIED AS THE CONTRACT DOES: only the hook's own word
// takes a mail, a refusal it names is final, and every other answer is
// retried rather than dropped.
func TestEveryAnswerIsClassifiedAsTheContractSays(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		status int
		body   string
		want   Outcome
	}{
		"202 queued":                 {202, `{"status":"queued"}`, Delivered},
		"200 duplicate":              {200, `{"status":"duplicate"}`, Delivered},
		"202 with no word":           {202, ``, Retry},
		"200 from a proxy":           {200, `<html><title>Sign in</title></html>`, Retry},
		"200 saying queued":          {200, `{"status":"queued"}`, Retry},
		"202 saying something else":  {202, `{"status":"ok"}`, Retry},
		"400 invalid":                {400, `{"error":"invalid"}`, Refused},
		"401 unauthorized":           {401, `{"error":"unauthorized"}`, Refused},
		"405 method_not_allowed":     {405, `{"error":"method_not_allowed"}`, Refused},
		"413 too_large":              {413, `{"error":"too_large"}`, Refused},
		"415 unsupported_media_type": {415, `{"error":"unsupported_media_type"}`, Refused},
		"422 refused":                {422, `{"error":"refused"}`, Refused},
		"429":                        {429, `{"error":"rate_limited"}`, Retry},
		"503":                        {503, `{"error":"unavailable"}`, Retry},
		"500":                        {500, ``, Retry},
		"502":                        {502, ``, Retry},
		"504":                        {504, ``, Retry},
		"404":                        {404, ``, Retry},
		"403":                        {403, ``, Retry},
		"301":                        {301, ``, Retry},
		"307":                        {307, ``, Retry},
	} {
		rec := httptest.NewRecorder()
		rec.Header().Set("Retry-After", "3")
		rec.WriteHeader(c.status)
		_, _ = io.WriteString(rec, c.body)
		a := answerOf(rec.Result(), contractNow)
		if a.Outcome != c.want || a.Status != c.status {
			t.Errorf("%s: %+v, want outcome %v", name, a, c.want)
		}
		// A WAIT IS READ ONLY OFF AN ANSWER THAT ASKS FOR ONE: a 200 or 202
		// that is not the hook's word carries none to honour.
		if c.want == Retry && c.status != 200 && c.status != 202 && a.After != 3*time.Second {
			t.Errorf("%s: Retry-After read as %v", name, a.After)
		}
	}
}

// AN ATTEMPT'S STATUS IS LABELLED FROM A CLOSED SET: the codes the contract
// names, then a class, so a 401 is alertable and no stray code is a series.
func TestEveryStatusIsLabelledFromAClosedSet(t *testing.T) {
	t.Parallel()
	for code, want := range map[int]string{
		0: "none", 200: "200", 202: "202", 400: "400", 401: "401", 405: "405", 413: "413", 415: "415",
		422: "422", 429: "429", 503: "503", 500: "5xx", 502: "5xx", 599: "5xx", 404: "other", 301: "other",
		418: "other", 600: "other",
	} {
		if got := statusLabel(code); got != want {
			t.Errorf("statusLabel(%d) = %q, want %q", code, got, want)
		}
	}
}

// THE QUEUE IS MEASURED where an operator alerts on it: its depth at each
// sweep, every attempt by outcome, and every mail that expired unsent.
func TestTheQueueIsMeasured(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusUnprocessableEntity, http.StatusServiceUnavailable)
	rec, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	o := r.outbox(true)
	o.metrics = rec
	for _, key := range []string{"01", "02"} {
		inv := exampleInvitation()
		inv.ID = key
		m, err := inv.Mail(contractNow)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.Queue(t.Context(), m, deadline()); err != nil {
			t.Fatal(err)
		}
	}
	o.Pass(t.Context()) // inv-01: 422, refused; inv-02: 503, retried
	if got := reading(rec, metrics.PlatformMailQueued, nil); got.Value != 2 {
		t.Errorf("queued = %v at the first sweep, want 2", got.Value)
	}
	r.clock.set(contractNow.Add(deadline()))
	o.Pass(t.Context())
	for name, c := range map[string]struct {
		metric string
		attrs  map[string]string
		want   uint64
	}{
		"retried": {metrics.PlatformMailAttempts, map[string]string{"outcome": "retried", "status": "503"}, 1},
		"refused": {metrics.PlatformMailAttempts, map[string]string{"outcome": "refused", "status": "422"}, 1},
		"expired": {metrics.PlatformMailExpired, nil, 1},
	} {
		if got := reading(rec, c.metric, c.attrs); got.Total != c.want {
			t.Errorf("%s = %d, want %d", name, got.Total, c.want)
		}
	}
	if got := reading(rec, metrics.PlatformMailQueued, nil); got.Value != 0 {
		t.Errorf("queued = %v once the last mail expired, want 0", got.Value)
	}
}

// reading is one series of rec, the zero Snapshot where none was recorded.
func reading(rec *metrics.Recorder, name string, attrs map[string]string) metrics.Snapshot {
	for _, s := range rec.Read() {
		if s.Name == name && maps.Equal(s.Attrs, attrs) {
			return s
		}
	}
	return metrics.Snapshot{}
}

// queueMany queues n invitations' mail through o, keyed 000 to n-1.
func queueMany(t *testing.T, o *Outbox, n int) {
	t.Helper()
	for i := range n {
		inv := exampleInvitation()
		inv.ID = fmt.Sprintf("%03d", i)
		if err := o.QueueInvitation(t.Context(), inv); err != nil {
			t.Fatal(err)
		}
	}
}

// A HOOK THAT CANNOT TAKE MAIL HOLDS THE REST OF THE SWEEP: after an outage, a
// backlog meets one 429, not one each, and is sent once the hook's
// Retry-After has passed.
//
// Mutation: attempt every due mail whatever the first answered, and the hook
// takes twenty requests in the first pass.
func TestAHookThatCannotTakeMailHoldsTheRestOfTheSweep(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusTooManyRequests, http.StatusAccepted)
	r.hook.after = "30"
	o := r.outbox(true)
	queueMany(t, o, 20)
	next := o.Pass(t.Context())
	if n := len(r.hook.taken()); n != 1 {
		t.Fatalf("the first pass sent %d requests after a 429, want 1", n)
	}
	if want := 30 * time.Second; next != want {
		t.Errorf("the loop wakes in %s, want when the hold ends (%s)", next, want)
	}
	r.clock.advance(10 * time.Second)
	o.Pass(t.Context())
	if n := len(r.hook.taken()); n != 1 {
		t.Fatalf("a pass inside the hold sent %d requests in all, want still 1", n)
	}
	r.hook.mu.Lock()
	r.hook.after = ""
	r.hook.mu.Unlock()
	r.clock.set(contractNow.Add(30 * time.Second))
	o.Pass(t.Context())
	if n, left := len(r.hook.taken()), r.queued(); n != 21 || len(left) != 0 {
		t.Errorf("after the hold: %d requests and %d queued, want 21 and none", n, len(left))
	}
}

// A RETRY-AFTER IS HONOURED UP TO THE BACKOFF'S CEILING: a hook asking for an
// hour is asked again in five minutes, not left for the hour.
func TestARetryAfterIsCappedAtTheBackoffCeiling(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusServiceUnavailable)
	r.hook.after = "3600"
	o := r.outbox(true)
	if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
		t.Fatal(err)
	}
	next := o.Pass(t.Context())
	if left := r.queued(); len(left) != 1 || left[0].NextAfter != backoffCeiling || next != backoffCeiling {
		t.Errorf("after a 503 asking an hour: queue %+v, wake in %s; want both in %s", left, next, backoffCeiling)
	}
}

// ONLY THE HOOK'S OWN WORD TAKES A MAIL: a 200 from something else in its
// place (a proxy's login page) leaves the mail queued and retried.
func TestAnAnswerThatIsNotTheHooksIsRetried(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusOK)
	r.hook.raw = "<html><title>Sign in</title></html>"
	o := r.outbox(true)
	if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
		t.Fatal(err)
	}
	o.Pass(t.Context())
	if left := r.queued(); len(left) != 1 || left[0].Answer != http.StatusOK || left[0].Attempts != 1 {
		t.Errorf("after a 200 that is not the hook's: queue %+v, want the mail kept for a retry", left)
	}
}

// racedStore is the fleet's queue with every write of a mail made to wait at
// a gate, so two queues are both written before either counts.
type racedStore struct {
	*memory.Fleet
	gate *sync.WaitGroup
}

func (s racedStore) QueuePlatformMail(ctx context.Context, m coord.PlatformMail) (coord.PlatformMail, bool, error) {
	stored, wrote, err := s.Fleet.QueuePlatformMail(ctx, m)
	s.gate.Done()
	s.gate.Wait()
	return stored, wrote, err
}

// THE BOUND HOLDS AGAINST A RACE: two mails queued at once onto the last free
// place never both stay; the queue never holds more than MaxQueued.
//
// Mutation: count before writing instead of after, and both stay.
func TestTwoMailsRacingForTheLastPlaceNeverBothStay(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusAccepted)
	fill(t, r, MaxQueued-1)
	gate := &sync.WaitGroup{}
	gate.Add(2)
	o, _ := r.outboxOn(racedStore{Fleet: r.fleet, gate: gate}, 0, false)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			inv := exampleInvitation()
			inv.ID = fmt.Sprintf("race-%d", i)
			errs[i] = o.QueueInvitation(t.Context(), inv)
		})
	}
	wg.Wait()
	if n, err := r.fleet.CountPlatformMail(t.Context()); err != nil || n > MaxQueued {
		t.Fatalf("the queue holds %d (%v), past its bound of %d", n, err, MaxQueued)
	}
	for i, err := range errs {
		if err != nil && !errors.Is(err, ErrFull) {
			t.Errorf("queue %d: %v, want queued or ErrFull", i, err)
		}
	}
}

// fill queues n placeholder mails straight into the rig's store.
func fill(t *testing.T, r *rig, n int) {
	t.Helper()
	for i := range n {
		if _, _, err := r.fleet.QueuePlatformMail(t.Context(), coord.PlatformMail{Key: fmt.Sprintf("inv-fill-%d", i),
			Template: "invitation", Sealed: "enc:v1:k1:x", DeadlineAfter: deadline(),
			NextAfter: time.Hour}); err != nil {
			t.Fatal(err)
		}
	}
}

// failingStore is the fleet's queue with one verb failing.
type failingStore struct {
	*memory.Fleet
	count, delete bool
}

var errStoreDown = errors.New("coord: the store did not answer")

func (s failingStore) CountPlatformMail(ctx context.Context) (int, error) {
	if s.count {
		return 0, errStoreDown
	}
	return s.Fleet.CountPlatformMail(ctx)
}

func (s failingStore) DeletePlatformMail(ctx context.Context, m coord.PlatformMail) (bool, error) {
	if s.delete {
		return false, errStoreDown
	}
	return s.Fleet.DeletePlatformMail(ctx, m)
}

// EVERY MAIL NOT QUEUED IS COUNTED BY WHY, where the issuer was shown the
// link instead: a full queue, a field the hook would refuse, a store that did
// not answer.
func TestEveryMailNotQueuedIsCountedByWhy(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusAccepted)
	fill(t, r, MaxQueued)
	full, rec := r.outboxOn(r.fleet, 0, true)
	if err := full.QueueInvitation(t.Context(), exampleInvitation()); !errors.Is(err, ErrFull) {
		t.Fatalf("a full queue: %v", err)
	}
	refused := exampleInvitation()
	refused.CompanyName = "Acme <b>"
	if err := full.QueueInvitation(t.Context(), refused); !errors.Is(err, ErrRefused) {
		t.Fatalf("a refused name: %v", err)
	}
	down, downRec := newRig(t, http.StatusAccepted).outboxOn(failingStore{Fleet: memory.NewFleet(), count: true}, 0, true)
	if err := down.QueueInvitation(t.Context(), exampleInvitation()); err == nil ||
		errors.Is(err, ErrFull) || errors.Is(err, ErrRefused) {
		t.Fatalf("an unanswering store: %v", err)
	}
	for reason, counted := range map[string]*metrics.Recorder{"full": rec, "refused": rec, "unavailable": downRec} {
		if got := reading(counted, metrics.PlatformMailNotQueued, map[string]string{"reason": reason}); got.Total != 1 {
			t.Errorf("not_queued{reason=%s} = %d, want 1", reason, got.Total)
		}
	}
}

// SENT IS COUNTED ONCE THE MAIL HAS LEFT THE QUEUE: a delete that did not land
// leaves it to be sent again, and counted then.
func TestASendIsCountedOnlyOnceItsMailLeftTheQueue(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusAccepted)
	o, rec := r.outboxOn(failingStore{Fleet: r.fleet, delete: true}, 0, true)
	if err := o.Queue(t.Context(), exampleMail(t), deadline()); err != nil {
		t.Fatal(err)
	}
	o.Pass(t.Context())
	if got := reading(rec, metrics.PlatformMailAttempts, map[string]string{"outcome": "sent", "status": "202"}); got.Total != 0 {
		t.Errorf("sent = %d for a mail still queued, want 0", got.Total)
	}
	if left := r.queued(); len(left) != 1 {
		t.Errorf("queue = %+v, want the mail whose delete failed", left)
	}
}

// A WITHDRAWN MAIL IS NEVER SENT, and withdrawing one that is gone is no error.
func TestAWithdrawnMailIsNeverSent(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusAccepted)
	o := r.outbox(false)
	inv := exampleInvitation()
	if err := o.QueueInvitation(t.Context(), inv); err != nil {
		t.Fatal(err)
	}
	if err := o.Withdraw(t.Context(), InvitationKey(inv.ID)); err != nil {
		t.Fatal(err)
	}
	if err := o.Withdraw(t.Context(), InvitationKey(inv.ID)); err != nil {
		t.Errorf("withdrawing a mail already gone: %v", err)
	}
	o.Pass(t.Context())
	r.outbox(true).Pass(t.Context())
	if n, left := len(r.hook.taken()), r.queued(); n != 0 || len(left) != 0 {
		t.Errorf("after the withdrawal: %d requests and %+v queued, want none", n, left)
	}
}
