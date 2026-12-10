package estate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/worklet"
)

// TWO LIVE PROCESSES UNDER ONE NODE ID ARE NO WORSE THAN ONE: core NATS hands
// every request to both, and the lease names one of them (boot-1, beside
// boot-2) or a dead boot (boot-1, while boot-2 and boot-3 serve). A once-write
// runs at most on the two, never on data-b besides, and ends written or
// unknown, never "did not run" after it ran: any `restarted` answering the
// follow is not believed. Each sighting is counted, and logged once per pair.
// A repeatable write moves on to data-b under its operation id.
//
// Mutations, each red: that reply ends the attempt refused; a third boot's
// reply believed (data-b runs it with the lease on a dead boot); the count
// dropped; the log line dropped.
func TestTwoProcessesUnderOneNodeIDRunAWriteAtMostTwice(t *testing.T) {
	logs := &lockedLog{}
	logging.Configure(slog.LevelInfo, logging.FormatText, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	alive, dead := []string{bootOf("data-a"), "data-a:boot-2"}, []string{"data-a:boot-2", "data-a:boot-3"}
	for name, tc := range map[string]struct {
		boots         []string
		refusalFirst  bool
		runs, counted int
		unknown       bool
	}{
		"the refusal answers first":             {boots: alive, refusalFirst: true, runs: 2, counted: 1, unknown: true},
		"the write answers first":               {boots: alive, runs: 1},
		"a dead boot leased, the refusal first": {boots: dead, refusalFirst: true, runs: 1, counted: 1, unknown: true},
		"a dead boot leased, the write first":   {boots: dead, runs: 1},
	} {
		rec, err := metrics.New()
		if err != nil {
			t.Fatal(err)
		}
		fleet := newTwinFleet(t, tc.refusalFirst, tc.boots...)
		r := fleet.router(t, rec)
		lines := strings.Count(logs.String(), "estate_duplicate_boots")
		const writes = 3
		for i := range writes {
			before := fleet.runs()
			_, err := r.Pages().Create(t.Context(), doclet.Actor{}, doclet.NewPage{Container: "ENG", Title: "Runbook"})
			if got := fleet.runs() - before; got != tc.runs || fleet.b.times("page_create") != 0 {
				t.Errorf("%s, write %d: ran %d times on data-a and %d on data-b, want %d and none",
					name, i, got, fleet.b.times("page_create"), tc.runs)
			}
			if tc.unknown != errors.Is(err, ErrOutcomeUnknown) || (!tc.unknown && err != nil) {
				t.Errorf("%s, write %d: %v, want unknown %v (never unserved after a run)", name, i, err, tc.unknown)
			}
		}
		if got := duplicateBoots(rec, "data-a"); got != uint64(tc.counted*writes) {
			t.Errorf("%s: counted %d sightings of two processes, want %d", name, got, tc.counted*writes)
		}
		if got := strings.Count(logs.String(), "estate_duplicate_boots") - lines; got != min(tc.counted, 1) {
			t.Errorf("%s: logged two processes %d times for one pair, want %d:\n%s", name, got,
				min(tc.counted, 1), logs.String())
		}
	}

	fleet := newTwinFleet(t, true, alive...)
	r := fleet.router(t, nil)
	if _, err := r.WriterAs(swe).CreateTask(t.Context(), "op-twin", worklet.Task{Project: "ENG"}, nil); err != nil {
		t.Fatalf("a repeatable write = %v, want it written by data-b", err)
	}
	if got := fleet.b.ops(); !slices.Equal(got, []string{"op-twin"}) {
		t.Errorf("data-b ran %v, want op-twin under its own operation id", got)
	}
}

// A BOOT NAMED IN A TWIN'S REPLY IS LOGGED ONLY IN A BOOT'S SHAPE: one that
// is no boot of the node is logged as malformed, never as the words the reply
// carried.
//
// Mutation: twinBoots logs the named boot unchecked, red.
func TestATwinsMalformedBootIsLoggedAsMalformed(t *testing.T) {
	logs := &lockedLog{}
	logging.Configure(slog.LevelInfo, logging.FormatText, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	r, err := NewRouter(RouterOptions{Self: "agent-1", Queue: &restartingAsker{},
		Placement: &fakePlacement{}, Git: &fakePlacement{}, Session: NewSession(),
		Timing: Production(), Envelopes: fleetEnvelopes})
	if err != nil {
		t.Fatal(err)
	}
	for _, named := range []string{"data-b:boot-9", "data-a", "not a boot"} {
		r.twinBoots(t.Context(), "data-a", named, "data-a:boot-2")
	}
	got := logs.String()
	if strings.Contains(got, "data-b:boot-9") || strings.Contains(got, "not a boot") ||
		strings.Count(got, `boots="`+malformedBoot+` data-a:boot-2"`) != 1 {
		t.Errorf("logged %s, want each named boot as %q, once for the pair", got, malformedBoot)
	}
}

// twinFleet serves data-a as a process per boot and data-b as one, handing a
// request to every server of its subject, as core NATS does, and answering
// its asker with the `restarted` refusals first where refusalFirst. Every
// router's placement names data-a as bootOf("data-a"), served or not.
type twinFleet struct {
	refusalFirst bool
	a            []*fakeNode
	b            *fakeNode

	mu       sync.Mutex
	handlers map[string][]queue.AnswerFunc
}

func newTwinFleet(t *testing.T, refusalFirst bool, boots ...string) *twinFleet {
	t.Helper()
	f := &twinFleet{refusalFirst: refusalFirst, handlers: map[string][]queue.AnswerFunc{},
		b: &fakeNode{name: "data-b", units: chartOf("data-b")}}
	serve := func(incarnation string, node *fakeNode) {
		if _, err := Serve(t.Context(), f, ServerOptions{Taken: signedasktest.NewLedger(),
			Held: signedasktest.Uncounted, Incarnation: incarnation, Local: node, Seams: node.seams(),
			Envelopes: fleetEnvelopes}); err != nil {
			t.Fatal(err)
		}
	}
	for _, boot := range boots {
		node := &fakeNode{name: "data-a", units: chartOf("data-a")}
		f.a = append(f.a, node)
		serve(boot, node)
	}
	serve(bootOf("data-b"), f.b)
	return f
}

// router is a router asking data-a first for every unkeyed operation.
func (f *twinFleet) router(t *testing.T, rec *metrics.Recorder) *Router {
	t.Helper()
	nodes := []string{"data-a", "data-b"}
	for i := range 64 {
		r, err := NewRouter(RouterOptions{Self: fmt.Sprintf("agent-%d", i), Queue: f,
			Placement: &fakePlacement{nodes: nodes}, Git: &fakePlacement{}, Session: NewSession(),
			Timing: Production(), Envelopes: fleetEnvelopes, Metrics: rec})
		if err != nil {
			t.Fatal(err)
		}
		if r.order(opCreatePage.spec, nodes)[0] == "data-a" {
			return r
		}
	}
	t.Fatal("no router of 64 asks data-a first")
	return nil
}

// runs is how many times data-a's processes ran a page create.
func (f *twinFleet) runs() int {
	n := 0
	for _, node := range f.a {
		n += node.times("page_create")
	}
	return n
}

func (f *twinFleet) Serve(_ context.Context, subject string, _ int,
	h queue.AnswerFunc) (queue.Unsubscribe, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[subject] = append(f.handlers[subject], h)
	return func(context.Context) error { return nil }, nil
}

// Ask hands payload to every server of subject, each running it whole, in
// the order they began serving.
func (f *twinFleet) Ask(ctx context.Context, subject string, payload []byte, want int) ([][]byte, error) {
	f.mu.Lock()
	handlers := slices.Clone(f.handlers[subject])
	f.mu.Unlock()
	id := opened(ctx, payload).ID
	var refusals, answers [][]byte
	for _, h := range handlers {
		answering, replied := queue.Replying(queue.Arriving(context.WithoutCancel(ctx), time.Now()))
		out, err := h(answering, payload)
		replied()
		if err != nil || out == nil {
			continue
		}
		if rep, _, _ := fleetEnvelopes.openReply(out, id); rep.Unserved == unservedRestarted {
			refusals = append(refusals, out)
		} else {
			answers = append(answers, out)
		}
	}
	replies := append(answers, refusals...)
	if f.refusalFirst {
		replies = append(refusals, answers...)
	}
	return replies[:min(want, len(replies))], nil
}

// times is how many times op was asked of the node.
func (f *fakeNode) times(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, asked := range f.asked {
		if asked == op {
			n++
		}
	}
	return n
}

// duplicateBoots is the count of two processes seen answering as node.
func duplicateBoots(rec *metrics.Recorder, node string) uint64 {
	for _, s := range rec.Read() {
		if s.Name == metrics.EstateDuplicateBoots && s.Attrs["node"] == node {
			return s.Total
		}
	}
	return 0
}

// lockedLog is the process's log, written from every goroutine.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}
