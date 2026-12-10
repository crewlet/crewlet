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

// TWO LIVE PROCESSES UNDER ONE NODE ID ARE NO WORSE THAN ONE: data-a runs as
// data-a:boot-1, which the placement names, and as data-a:boot-2, and core
// NATS hands every request to both. A once-write runs at most on the two of
// them, never on data-b besides, and ends written or unknown, never "did not
// run" after it ran: the follow's second `restarted`, from the boot first
// asked, is not believed. Each sighting is counted, and logged once per pair.
// A repeatable write moves on to data-b under its operation id.
//
// Mutations, each red: that reply ends the attempt refused (data-b runs the
// write a third time); the count dropped; the log line dropped.
func TestTwoProcessesUnderOneNodeIDRunAWriteAtMostTwice(t *testing.T) {
	logs := &lockedLog{}
	logging.Configure(slog.LevelInfo, logging.FormatText, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	for name, tc := range map[string]struct {
		refusalFirst  bool
		runs, counted int
		unknown       bool
	}{
		"the refusal answers first": {refusalFirst: true, runs: 2, counted: 1, unknown: true},
		"the write answers first":   {runs: 1},
	} {
		rec, err := metrics.New()
		if err != nil {
			t.Fatal(err)
		}
		fleet := newTwinFleet(t, tc.refusalFirst)
		r := fleet.router(t, rec)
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
	}
	if got := strings.Count(logs.String(), "estate_duplicate_boots"); got != 1 {
		t.Errorf("logged two processes %d times for one pair, want once:\n%s", got, logs.String())
	}

	fleet := newTwinFleet(t, true)
	r := fleet.router(t, nil)
	if _, err := r.WriterAs(swe).CreateTask(t.Context(), "op-twin", worklet.Task{Project: "ENG"}, nil); err != nil {
		t.Fatalf("a repeatable write = %v, want it written by data-b", err)
	}
	if got := fleet.b.ops(); !slices.Equal(got, []string{"op-twin"}) {
		t.Errorf("data-b ran %v, want op-twin under its own operation id", got)
	}
}

// twinFleet serves data-a as two live processes and data-b as one, handing a
// request to every server of its subject, as core NATS does, and answering
// its asker with the `restarted` refusal first where refusalFirst.
type twinFleet struct {
	refusalFirst bool
	boot1, boot2 *fakeNode
	b            *fakeNode

	mu       sync.Mutex
	handlers map[string][]queue.AnswerFunc
}

func newTwinFleet(t *testing.T, refusalFirst bool) *twinFleet {
	t.Helper()
	f := &twinFleet{refusalFirst: refusalFirst, handlers: map[string][]queue.AnswerFunc{},
		boot1: &fakeNode{name: "data-a", units: chartOf("data-a")},
		boot2: &fakeNode{name: "data-a", units: chartOf("data-a")},
		b:     &fakeNode{name: "data-b", units: chartOf("data-b")}}
	for incarnation, node := range map[string]*fakeNode{bootOf("data-a"): f.boot1,
		"data-a:boot-2": f.boot2, bootOf("data-b"): f.b} {
		if _, err := Serve(t.Context(), f, ServerOptions{Taken: signedasktest.NewLedger(),
			Held: signedasktest.Uncounted, Incarnation: incarnation, Local: node, Seams: node.seams(),
			Envelopes: fleetEnvelopes}); err != nil {
			t.Fatal(err)
		}
	}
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

func (f *twinFleet) runs() int { return f.boot1.times("page_create") + f.boot2.times("page_create") }

func (f *twinFleet) Serve(_ context.Context, subject string, _ int,
	h queue.AnswerFunc) (queue.Unsubscribe, error) {

	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[subject] = append(f.handlers[subject], h)
	return func(context.Context) error { return nil }, nil
}

// Ask hands payload to every server of subject, each running it whole.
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
