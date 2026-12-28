package logging

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

// watched is the lines at error told of from now to the test's end, by event.
func watched(t *testing.T) func() []ErrorLine {
	t.Helper()
	var lines []ErrorLine
	stop := WatchErrors(func(l ErrorLine) { lines = append(lines, l) })
	t.Cleanup(stop)
	return func() []ErrorLine { return lines }
}

// EVERY LINE AT ERROR IS TOLD OF, WITH WHO LOGGED IT AND WHAT IT SAID, and nothing
// quieter is: a count by name is only as good as the lines it hears of. The words come
// redacted, since a watcher keeps them where the log's own redaction no longer reaches, and
// are the line's detail only where it carries no error.
//
// Mutation: tell of a warning too, hand on the record as it came in, before redaction, or
// take a detail over the error beside it.
func TestAWatcherIsToldOfEachLineAtError(t *testing.T) {
	t.Cleanup(func() { Configure(slog.LevelInfo, FormatConsole, io.Discard) })
	var out bytes.Buffer
	install(settings{level: slog.LevelInfo, format: FormatJSON, console: &out})
	told := watched(t)

	log := Get("chat.lounge").With("seat", "eng.alice")
	log.Info("lounge_ready")
	log.Warn("lounge_slow", "error", "took 9s")
	log.Error("lounge_unavailable", "error", errors.New("bad token "+token), "attempt", 3)
	log.Error("lounge_gone", "attempt", 4)
	log.Error("nats_server", "detail", "no space left")
	log.Error("lounge_refused", "detail", "the seat stays off chat", "error", "not_allowed", "detail", "asked again")
	Get("mcp").WithGroup("server").With("component", "not this").Error("mcp_failed", "err", "exit 1")

	var got []ErrorLine
	for _, l := range told() {
		if l.At.IsZero() {
			t.Errorf("%s is told of with no time", l.Event)
		}
		if strings.Contains(l.Text, token) {
			t.Errorf("%s hands on the token: %s", l.Event, l.Text)
		}
		got = append(got, ErrorLine{Component: l.Component, Event: l.Event, Text: strings.SplitN(l.Text, " [", 2)[0]})
	}
	want := []ErrorLine{{Component: "chat.lounge", Event: "lounge_unavailable", Text: "bad token"},
		{Component: "chat.lounge", Event: "lounge_gone"},
		{Component: "chat.lounge", Event: "nats_server", Text: "no space left"},
		{Component: "chat.lounge", Event: "lounge_refused", Text: "not_allowed"},
		{Component: "mcp", Event: "mcp_failed", Text: "exit 1"}}
	if !slices.Equal(got, want) {
		t.Errorf("told of %+v, want %+v", got, want)
	}
}

// A WATCHER IS TOLD UNTIL IT STOPS, and one that stops takes nothing from another: each
// engine of a process has its own, and the first to end must not silence the rest.
//
// Mutation: have a stop clear every watcher, or have it do nothing.
func TestAWatcherThatStopsLeavesTheOthers(t *testing.T) {
	t.Cleanup(func() { Configure(slog.LevelInfo, FormatConsole, io.Discard) })
	Configure(slog.LevelInfo, FormatConsole, io.Discard)
	var first, second int
	stop := WatchErrors(func(ErrorLine) { first++ })
	t.Cleanup(WatchErrors(func(ErrorLine) { second++ }))

	log := Get("mcp")
	log.Error("mcp_server_failed")
	stop()
	stop()
	log.Error("mcp_server_failed")
	if first != 1 || second != 2 {
		t.Errorf("the one that stopped heard %d lines and the other %d, want 1 and 2", first, second)
	}
}
