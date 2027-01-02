package queue_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strconv"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
)

// THE LINE OF A FULL ASIDE LIST NAMES WHAT FILLS IT, the key most wait under first, and
// how many more keys there are past the ten it names.
//
// Mutation: name them in the order they came, or every one.
func TestTheLineOfAFullAsideListNamesWhatFillsIt(t *testing.T) {
	t.Parallel()
	keys := []string{"k03", "k01", "k02", "k01"}
	for i := 4; i <= 13; i++ {
		keys = append(keys, "k"+strconv.Itoa(i))
	}
	var buf bytes.Buffer
	queue.LogAsideFull(slog.New(slog.NewJSONHandler(&buf, nil)), "inbox", "g", keys)
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatalf("decoding %q: %v", buf.String(), err)
	}
	for key, want := range map[string]any{"msg": "aside_list_full", "level": "WARN", "topic": "inbox", "group": "g",
		"aside": float64(len(keys)), "takes_up_to": float64(queue.MaxAside), "other_keys": float64(3),
		"under": "k01: 2, k02: 1, k03: 1, k10: 1, k11: 1, k12: 1, k13: 1, k4: 1, k5: 1, k6: 1"} {
		if got := line[key]; got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
}

// A LIST PAST ITS BOUND HAS NO ROOM, never less than none: a handler that counts on what it
// is told would else take a negative room for an answer.
//
// Mutation: say the room as the backend counts it.
func TestAListPastItsBoundHasNoRoom(t *testing.T) {
	t.Parallel()
	for counted, want := range map[int]int{3: 3, 0: 0, -6: 0} {
		ctx := queue.WithAsideRoom(t.Context(), func() int { return counted })
		if room, known := queue.AsideRoom(ctx); room != want || !known {
			t.Errorf("AsideRoom with %d counted = %d, %v; want %d and known", counted, room, known, want)
		}
	}
	if _, known := queue.AsideRoom(t.Context()); known {
		t.Error("a backend that said nothing has a room")
	}
}
