package notify_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// fetchRig is the parser of a module whose second event has its words looked up, by the
// function what, which may let time pass.
type fetchRig struct {
	parser notify.Parser
	reg    *notify.Registry
	now    time.Time
	asked  int
	what   func() (any, string, error)
}

func newFetching(t *testing.T) *fetchRig {
	t.Helper()
	raw, err := os.ReadFile("../module/testdata/meter.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d, err := module.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	m, f := &moduleRig{coord: coordmemory.NewFleet()}, &fetchRig{reg: registry(t), now: t0}
	o := notify.ModuleOptions{Connection: "meter", Definition: d, Follows: m, Counter: m, Claims: m, Org: company(),
		Setting: func(context.Context, string) (string, bool, error) { return "", false, nil }, Now: func() time.Time { return f.now }}
	if _, _, err := notify.NewModule(o); err == nil || !strings.Contains(err.Error(), "what an event leaves out") {
		t.Fatalf("a parser that can't ask is made: %v", err)
	}
	o.Fetch = func(_ context.Context, event int, d deliver.Delivery) (any, string, error) {
		if f.asked++; event != 1 || !strings.Contains(string(d.Body), "note.added") {
			t.Errorf("asked about event %d: %s", event, d.Body)
		}
		return f.what()
	}
	if f.parser, _, err = notify.NewModule(o); err != nil {
		t.Fatal(err)
	}
	f.reg.SetAccounts(nil)
	return f
}

const (
	noteEvent  = `{"type":"note.added","note":{"id":"n-7"},"tags":"agent:engineering-lead"}`
	limitEvent = `{"type":"limit.reached","month":"2026-12","tags":"agent:engineering-lead"}`
)

// parse routes a delivery with so many tries left after this one.
func (f *fetchRig) parse(t *testing.T, body string, left int) ([]notify.Routed, error) {
	t.Helper()
	return f.parser.Parse(queue.WithHeadroom(t.Context(), []queue.Headroom{{Left: left}}), types.RawWebhook{BodyRaw: []byte(body)}, f.reg)
}

func (f *fetchRig) unfetched(t *testing.T, what string) {
	t.Helper()
	routed, err := f.parse(t, noteEvent, 3)
	if no, ok := errors.AsType[*notify.Deferral](err); !ok || no.Reason != notify.DeferUnfetched || !no.Reason.Valid() || len(routed) > 0 {
		t.Errorf("%s: the event is routed to %+v (%v), want it tried again", what, routed, err)
	}
}

func reaches(t *testing.T, what string, routed []notify.Routed, err error, want ...string) {
	t.Helper()
	var got []string
	for _, r := range routed {
		got = append(got, r.To.Handle+": "+r.Subject+": "+r.Body)
	}
	if err != nil || strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s reaches %q (%v), want %q", what, got, err, want)
	}
}

// WHAT WAS LOOKED UP NAMES WHO IS WOKEN, and is what they are told. Another event asks for
// nothing, and nothing is asked before the node knows who the agents are.
func TestAnEventIsRoutedByWhatWasFetched(t *testing.T) {
	const commit = "4a6357db00000000000000000000000000000000"
	f := newFetching(t)
	f.what = func() (any, string, error) {
		return module.Decode(`{"note":{"title":"Plan","text":"agent:backend-engineer, look.","commit":"` + commit + `"}}`), "", nil
	}
	routed, err := f.parse(t, noteEvent, 3)
	reaches(t, "a note", routed, err,
		"backend-engineer: Plan: agent:backend-engineer, look.", "engineering-lead: Plan: agent:backend-engineer, look.")
	for _, r := range routed {
		if r.Happened == nil || r.Happened.Commit != commit {
			t.Errorf("a note is told %s as %+v, want the commit that was looked up", r.To.Handle, r.Happened)
		}
	}
	routed, err = f.parse(t, limitEvent, 3)
	reaches(t, "an event with all its words", routed, err, "engineering-lead: A month's limit was reached: ")
	known := f.reg
	f.reg = registry(t)
	if _, err := f.parse(t, noteEvent, 3); err == nil || f.asked != 1 {
		t.Errorf("before the accounts are read it says %v, and asked %d times", err, f.asked)
	}
	f.reg = known

	f.what = func() (any, string, error) { return nil, "The page is not this account's to read.", nil }
	routed, err = f.parse(t, noteEvent, 3)
	reaches(t, "a note the vendor won't tell of", routed, err, "engineering-lead: n-7: ")
}

// AN EVENT WHOSE WORDS NOBODY CAN SAY NOW IS TRIED AGAIN, and routed without them at last,
// or an app that is away for long would lose it. Of a node that is stopping, that says nothing.
func TestAnEventWaitsForItsWords(t *testing.T) {
	f := newFetching(t)
	f.what = func() (any, string, error) { return nil, "", errors.New("the vendor is away") }
	f.unfetched(t, "with tries left")
	routed, err := f.parse(t, noteEvent, 0)
	reaches(t, "the last try", routed, err, "engineering-lead: n-7: ")

	stopping, stop := context.WithCancel(queue.WithHeadroom(t.Context(), []queue.Headroom{{Left: 0}}))
	stop()
	if _, err := f.parser.Parse(stopping, types.RawWebhook{BodyRaw: []byte(noteEvent)}, f.reg); err == nil {
		t.Error("a node that stops routed it without its words")
	}
	if _, err := f.parser.Parse(t.Context(), types.RawWebhook{BodyRaw: []byte(noteEvent)}, f.reg); err == nil {
		t.Error("where nobody says how many tries are left, it is taken for the last")
	}
}

// A VENDOR THAT HANGS IS LEFT ALONE for nine times as long as it took, since the node routes
// nothing else meanwhile. What comes then WAITS FOR THE END OF IT AND SPENDS NO TRY: it is
// never routed without its words because of a question that was not asked. One that fails at
// once is asked again at once.
func TestAVendorThatHangsHoldsUpNobody(t *testing.T) {
	f := newFetching(t)
	takes := 30 * time.Second
	f.what = func() (any, string, error) {
		f.now = f.now.Add(takes)
		return nil, "", errors.New("it had no answer")
	}
	waits := func(what string, left int, until time.Time) {
		t.Helper()
		routed, err := f.parse(t, noteEvent, left)
		if no, ok := errors.AsType[*notify.Deferral](err); !ok || no.Reason != notify.DeferUnfetched || !no.Until.Equal(until) || len(routed) > 0 {
			t.Errorf("%s: the event is routed to %+v (%v), want it to wait until %s", what, routed, err, until)
		}
	}
	waits("a question that hangs, which is a try of its own", 3, time.Time{})
	rested := f.now.Add(9 * takes)
	f.now = rested.Add(-time.Second)
	waits("while it is left alone", 3, rested)
	waits("its last try, while it is left alone", 0, rested)
	routed, err := f.parse(t, limitEvent, 3)
	reaches(t, "another event meanwhile", routed, err, "engineering-lead: A month's limit was reached: ")
	if f.asked != 1 {
		t.Errorf("it was asked %d times by then, want once", f.asked)
	}
	f.now, takes = rested, 0
	waits("asked again", 3, time.Time{})
	waits("and at once after a failure that took no time", 3, time.Time{})
	if f.asked != 3 {
		t.Errorf("it was asked %d times, want 3", f.asked)
	}
}

// NOTHING WAITS FOR A VENDOR THAT HAS BEEN AWAY FOR MINUTES: its events are routed by what
// they say, and it is still asked now and then. An answer ends that, and a failure long after
// the last begins it anew.
//
// The log says once when that begins and once when it is over, for whoever wonders why an
// agent was not woken.
func TestNothingWaitsForAVendorThatStaysAway(t *testing.T) {
	var said bytes.Buffer
	logging.Configure(slog.LevelInfo, logging.FormatJSON, &said)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatJSON, os.Stderr) })
	logged := func(down, restored int) {
		t.Helper()
		if d, r := strings.Count(said.String(), "module_fetch_down"), strings.Count(said.String(), "module_fetch_restored"); d != down || r != restored {
			t.Errorf("the log says %d times that it is away and %d that it is back, want %d and %d", d, r, down, restored)
		}
	}
	f := newFetching(t)
	const takes, without = 30 * time.Second, "engineering-lead: n-7: "
	away := func() (any, string, error) {
		f.now = f.now.Add(takes)
		return nil, "", errors.New("it had no answer")
	}
	f.what = away
	for f.asked < 2 {
		f.unfetched(t, "in its first minutes")
		f.now = f.now.Add(9 * takes)
	}
	logged(0, 0)
	routed, err := f.parse(t, noteEvent, 3)
	reaches(t, "a note once ten minutes brought nothing", routed, err, without)
	routed, err = f.parse(t, noteEvent, 3)
	reaches(t, "another while it is left alone", routed, err, without)
	if f.asked != 3 {
		t.Errorf("it was asked %d times, want 3", f.asked)
	}
	logged(1, 0)

	f.now = f.now.Add(9 * takes)
	f.what = func() (any, string, error) { return module.Decode(`{"note":{"title":"Plan"}}`), "", nil }
	routed, err = f.parse(t, noteEvent, 3)
	reaches(t, "a note once it is back", routed, err, "engineering-lead: Plan: ")
	if _, err = f.parse(t, noteEvent, 3); err != nil {
		t.Error(err)
	}
	logged(1, 1)
	f.what = away
	f.unfetched(t, "away again after an answer")
	f.now = f.now.Add(time.Hour)
	f.unfetched(t, "away again an hour later, when nobody asked meanwhile")
}

// asideParser says of its first delivery that it can be handled at until, and how many tries
// it had left each time.
type asideParser struct {
	trackerParser
	until time.Time
	tries chan int
	came  int
}

func (p *asideParser) Parse(ctx context.Context, _ types.RawWebhook, _ *notify.Registry) ([]notify.Routed, error) {
	left, _ := queue.DeliveriesLeft(ctx)
	p.tries <- left
	if p.came++; p.came == 1 {
		return nil, &notify.Deferral{Reason: notify.DeferUnfetched, Until: p.until}
	}
	return []notify.Routed{to(notify.Recipient{Handle: "engineering-lead"}, "please look")}, nil
}

// A DELIVERY THAT WAITS FOR A TIME IS HANDLED AGAIN THEN, and has spent none of its tries.
func TestADeliveryWaitsAsideForItsTime(t *testing.T) {
	parser := &asideParser{until: t0, tries: make(chan int, 8)}
	h := newService(t, func(o *notify.Options, _ *harness) { o.Parsers = []notify.Parser{parser} })
	if err := h.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.svc.Stop(context.Background()) })
	if err := h.q.Publish(t.Context(), topics.NotificationsInbound, delivery("tracker")); err != nil {
		t.Fatal(err)
	}
	first, second := <-parser.tries, <-parser.tries
	if first != second {
		t.Errorf("it had %d tries left, and %d after it waited", first, second)
	}
	if got := h.inbox(t, "engineering-lead"); len(got) != 1 {
		t.Errorf("the seat has %d wakes, want one", len(got))
	}

	// Handled outside the subscription nobody can hold it aside, so it is passed.
	parser.came = 0
	if got := h.svc.Handle(t.Context(), delivery("tracker")); got.Outcome != queue.OutcomePass {
		t.Errorf("where nothing waits aside it is answered %+v, want a pass", got)
	}
}
