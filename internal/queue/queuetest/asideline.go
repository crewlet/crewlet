package queuetest

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/queue"
)

// asideLines keeps the name of each line about a full aside list, and tells of each.
type asideLines struct {
	mu   sync.Mutex
	said []string
	told chan struct{}
}

func (l *asideLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for line := range strings.Lines(string(p)) {
		var said struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &said) == nil && strings.HasPrefix(said.Msg, "aside_list_") {
			l.said = append(l.said, said.Msg)
			select {
			case l.told <- struct{}{}:
			default:
			}
		}
	}
	return len(p), nil
}

func (l *asideLines) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.said)
}

// RunAsideLines holds a backend to saying ONCE that an attachment takes no new mail, its
// aside list full, and ONCE that it goes on: nothing else shows a mailbox that stands
// still. What is handed back and waits again in between changes nothing. Its caller runs
// it beside no other case: it points the process's log at itself.
//
// Mutations, each red: say it at each drain; say nothing as it goes on.
func RunAsideLines(t *testing.T, newQueue Factory) {
	t.Helper()
	ctx := t.Context()
	lines := &asideLines{told: make(chan struct{}, 1)}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, lines)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	s := &suite{newQueue: newQueue}
	q := s.start(ctx, t)
	j := newAsideJournal()
	last := "e" + strconv.Itoa(queue.MaxAside)
	subscribeBatch(ctx, t, q, "aside.t", "g", j.handler(func(_ context.Context, evs []*events.Event, before int) string {
		label := labelOf(evs[0])
		if label == last && before > 0 {
			return ""
		}
		return label
	}), nil)
	for i := range queue.MaxAside + 1 {
		publish(ctx, t, q, "aside.t", newConvEvent("e"+strconv.Itoa(i), strconv.Itoa(i)))
	}
	said := func(want ...string) {
		t.Helper()
		waiting, cancel := context.WithTimeout(ctx, stallFor)
		defer cancel()
		for len(lines.all()) < len(want) {
			select {
			case <-lines.told:
			case <-waiting.Done():
				t.Fatalf("the log says %v, want %v", lines.all(), want)
			}
		}
		if got := lines.all(); !slices.Equal(got, want) {
			t.Fatalf("the log says %v, want %v", got, want)
		}
	}
	readmit := func(label string, times int) {
		t.Helper()
		// HOWEVER MANY IT COUNTS: one whose handler is still returning is handed back as it does.
		if _, err := q.Readmit(ctx, "aside.t", "g", label); err != nil {
			t.Fatalf("Readmit: %v", err)
		}
		j.await(t, label+" again", func([][]string) bool { return len(j.leftOf(label)) == times })
	}
	said("aside_list_full")
	for n := range 5 {
		readmit("e0", n+2)
	}
	said("aside_list_full")
	readmit(last, 2)
	said("aside_list_full", "aside_list_has_room")
}
