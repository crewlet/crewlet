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
	after := s.after
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if after != "" {
		w.Header().Set("Retry-After", after)
	}
	w.WriteHeader(status)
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

// rig is a fleet's queue, a keyring and a hook a test's outboxes share.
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
	return &rig{t: t, fleet: memory.NewFleet(), cipher: cipher, clock: &clock{at: contractNow}, hook: hook,
		server: server}
}

// outbox is one node's outbox on the rig.
func (r *rig) outbox(sweep bool) *Outbox {
	r.t.Helper()
	h := NewHook(r.server.URL+"/v1/mail", testKeyID, testKey, r.clock.now)
	h.client = r.server.Client()
	o, err := New(Options{Store: r.fleet, Cipher: r.cipher, Hook: h, Sweep: sweep, Now: r.clock.now})
	if err != nil {
		r.t.Fatal(err)
	}
	return o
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

func deadline() time.Time { return exampleInvitation().ExpiresAt }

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
		want, now := backoffBase<<(attempt-1), r.clock.now()
		//fixedwait:stated the record's next attempt against the rig's hand-moved clock
		if due := left[0].NextAt; due.Before(now.Add(want*8/10)) || due.After(now.Add(want*12/10)) {
			t.Errorf("attempt %d is next due at %v, want %v after %v within its jitter", attempt, due, want, r.clock.now())
		}
		if wake := earliest(left[0].NextAt, r.clock.now().Add(pollInterval)); !next.Equal(wake) {
			t.Errorf("attempt %d: the loop wakes at %v, not when the mail is due or the poll (%v)", attempt, next, wake)
		}
		if left[0].Attempts != attempt || left[0].Answer == 0 {
			t.Errorf("attempt %d: record = %+v", attempt, left[0])
		}
		// NOT DUE, NOT SENT: a pass before the backoff sends nothing.
		o.Pass(t.Context())
		if n := len(r.hook.taken()); n != attempt {
			t.Fatalf("attempt %d: the hook took %d requests before the mail was due", attempt, n)
		}
		r.clock.set(left[0].NextAt)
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
	if len(left) != 1 || !left[0].NextAt.Equal(r.clock.now().Add(90*time.Second)) {
		t.Errorf("queue after a 429 asking 90 s = %+v", left)
	}
}

// A REFUSED MAIL IS DROPPED AFTER ONE ATTEMPT: sending it again changes
// nothing, and the contract says not to.
func TestARefusedMailIsDroppedAndNeverRetried(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusRequestEntityTooLarge,
		http.StatusUnsupportedMediaType, http.StatusUnprocessableEntity} {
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
	r.clock.set(deadline())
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
	held, _, err := r.fleet.QueuePlatformMail(t.Context(), coord.PlatformMail{Key: "inv-1", Template: "invitation",
		Sealed: mustSeal(t, r), QueuedAt: contractNow, Deadline: deadline(), NextAt: contractNow})
	if err != nil {
		t.Fatal(err)
	}
	dead := held
	dead.Attempts, dead.NextAt = 1, contractNow.Add(claimHold)
	if _, won, err := r.fleet.UpdatePlatformMail(t.Context(), dead); err != nil || !won {
		t.Fatalf("the dead node's claim: %v %v", won, err)
	}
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
	r := newRig(t, http.StatusServiceUnavailable)
	if _, _, err := r.fleet.QueuePlatformMail(t.Context(), coord.PlatformMail{Key: "inv-1", Template: "invitation",
		Sealed: mustSeal(t, r), QueuedAt: contractNow, Deadline: deadline(), NextAt: contractNow}); err != nil {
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
		t.Errorf("a sweeping node made %d attempts in all, want both queued mails retried (3)", n)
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

// THE QUEUE IS BOUNDED: past MaxQueued a mail is refused with ErrFull, and
// its issuer hands the link over instead.
func TestTheQueueIsBounded(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusAccepted)
	for i := range MaxQueued {
		if _, _, err := r.fleet.QueuePlatformMail(t.Context(), coord.PlatformMail{Key: fmt.Sprintf("inv-%d", i),
			Template: "invitation", Sealed: "enc:v1:k1:x", QueuedAt: contractNow, Deadline: deadline(),
			NextAt: contractNow}); err != nil {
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

// THE ANSWERS ARE CLASSIFIED AS THE CONTRACT DOES, and every status it does
// not name is retried rather than dropped.
func TestEveryAnswerIsClassifiedAsTheContractSays(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]Outcome{
		202: Delivered, 200: Delivered,
		400: Refused, 401: Refused, 413: Refused, 415: Refused, 422: Refused,
		429: Retry, 503: Retry, 500: Retry, 502: Retry, 504: Retry, 404: Retry, 403: Retry, 301: Retry, 307: Retry,
	} {
		rec := httptest.NewRecorder()
		rec.Header().Set("Retry-After", "3")
		rec.WriteHeader(status)
		a := answerOf(rec.Result(), contractNow)
		if a.Outcome != want || a.Status != status {
			t.Errorf("%d: %+v, want outcome %v", status, a, want)
		}
		if want == Retry && a.After != 3*time.Second {
			t.Errorf("%d: Retry-After read as %v", status, a.After)
		}
	}
}

// THE QUEUE IS MEASURED where an operator alerts on it: its depth at each
// sweep, every attempt by outcome, and every mail that expired unsent.
func TestTheQueueIsMeasured(t *testing.T) {
	t.Parallel()
	r := newRig(t, http.StatusServiceUnavailable, http.StatusUnprocessableEntity)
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
	o.Pass(t.Context()) // inv-01: 503, retried; inv-02: 422, refused
	if got := reading(rec, metrics.PlatformMailQueued, nil); got.Value != 2 {
		t.Errorf("queued = %v at the first sweep, want 2", got.Value)
	}
	r.clock.set(deadline())
	o.Pass(t.Context())
	for name, c := range map[string]struct {
		metric string
		attrs  map[string]string
		want   uint64
	}{
		"retried": {metrics.PlatformMailAttempts, map[string]string{"outcome": "retried"}, 1},
		"refused": {metrics.PlatformMailAttempts, map[string]string{"outcome": "refused"}, 1},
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
