package prefetch_test

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/gather"
	"github.com/crewlet/crewlet/internal/logging"
)

// stalledAtlas answers only once its read is called off, as a store that
// does not answer does, and says it waits deadline at most.
type stalledAtlas struct{ deadline time.Duration }

func (stalledAtlas) Systems(ctx context.Context, _ prefetch.Request) (atlas.View, bool, error) {
	<-ctx.Done()
	return atlas.View{}, false, ctx.Err()
}

func (s stalledAtlas) Deadline() time.Duration { return s.deadline }

// stalledDeadline is a clustered fleet's atlas read's deadline.
var stalledDeadline = gather.ReadDeadline(true)

// lockedBuffer takes log lines from every goroutine of a fetch.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// AN ATLAS READ PAST ITS DEADLINE COSTS THE TURN THE DEADLINE, AND SAYS SO:
// the turn starts once the read's deadline has passed, its prompt says
// in one line that the atlas could not be read this turn, the block reports
// itself late for the engine to count, and the node logs it. A store that
// does not answer held every turn's start for as long as the turn's own
// context allowed (crewlet/crewlet#2037). The logger is process-wide, so the
// case is never parallel.
//
// Mutation: drop the deadline (the case never ends), or render nothing past
// it, or drop the late mark or the log line, and the case is red.
func TestAnAtlasReadPastItsDeadlineSaysSoAndStartsTheTurn(t *testing.T) {
	logs := &lockedBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatJSON, logs)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })

	r := systemsRequest(t, "Checkout answers 502 behind api.acme.example since this morning")
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		blocks := prefetch.New(prefetch.Sources{Systems: stalledAtlas{stalledDeadline}}).Fetch(t.Context(), r)
		if took := time.Since(began); took != stalledDeadline {
			t.Errorf("the turn started %s in, want at the systems deadline, %s", took, stalledDeadline)
		}
		if blocks.Systems != prefetch.UnreadSystemsHint || strings.Count(blocks.Systems, "\n") != 0 {
			t.Errorf("the block is %q, want the one line saying the atlas went unread, %q",
				blocks.Systems, prefetch.UnreadSystemsHint)
		}
		if !blocks.SystemsLate || blocks.SystemsNamed != 0 {
			t.Errorf("the block reports late=%v named=%d, want late and nothing named",
				blocks.SystemsLate, blocks.SystemsNamed)
		}
	})
	if !strings.Contains(logs.String(), `"msg":"prefetch_systems_late"`) {
		t.Errorf("the node logged no prefetch_systems_late line:\n%s", logs.String())
	}
}

// AN ATLAS READ IN TIME IS NEVER MARKED LATE: the count is of turns that
// missed the atlas, and a turn that read it, or had nothing named, is none.
//
// Mutation: mark every block late, and the case is red.
func TestAnAtlasReadInTimeIsNotMarkedLate(t *testing.T) {
	t.Parallel()
	r := systemsRequest(t, "Checkout answers 502 behind api.acme.example since this morning")
	src := &systemsOf{view: fold(t, exists(atlas.MustRef(atlas.KindHostname, "api.acme.example"),
		atlas.SettingsSource("r1"))), readable: true}
	blocks := fetch(t, prefetch.Sources{Systems: src}, r)
	if blocks.SystemsLate || blocks.SystemsNamed != 1 {
		t.Errorf("an atlas read in time reports late=%v named=%d, want on time and one entry",
			blocks.SystemsLate, blocks.SystemsNamed)
	}
}

// A TURN CANCELLED ELSEWHERE ENDS ITS SYSTEMS BLOCK AT ONCE: the block's
// deadline is layered under the turn's own context, never detached from it,
// so a turn abandoned while its atlas read waits on a store that does not
// answer is not held for the read's deadline. A cancelled turn is not a late
// read: the block renders nothing and is not counted.
//
// Mutation: read the atlas under a context detached from the turn's, and the
// block waits out its deadline: red.
func TestACancelledTurnEndsItsSystemsBlockAtOnce(t *testing.T) {
	t.Parallel()
	r := systemsRequest(t, "Checkout answers 502 behind api.acme.example since this morning")
	synctest.Test(t, func(t *testing.T) {
		turn, cancel := context.WithCancel(t.Context())
		fetched := make(chan prefetch.Blocks, 1)
		began := time.Now()
		go func() {
			fetched <- prefetch.New(prefetch.Sources{Systems: stalledAtlas{stalledDeadline}}).Fetch(turn, r)
		}()
		synctest.Wait()
		cancel()
		blocks := <-fetched
		if took := time.Since(began); took != 0 {
			t.Errorf("the cancelled turn's prefetch returned %s in, want at once", took)
		}
		if blocks.SystemsLate || blocks.Systems != "" {
			t.Errorf("a cancelled turn's block is %q (late=%v), want nothing and not late",
				blocks.Systems, blocks.SystemsLate)
		}
	})
}
