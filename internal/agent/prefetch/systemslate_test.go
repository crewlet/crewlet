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
// does not answer does.
type stalledAtlas struct{}

func (stalledAtlas) Systems(ctx context.Context, _ prefetch.Request) (atlas.View, bool, error) {
	<-ctx.Done()
	return atlas.View{}, false, ctx.Err()
}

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
// the turn starts once [prefetch.SystemsTimeout] has passed, its prompt says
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
		blocks := prefetch.New(prefetch.Sources{Systems: stalledAtlas{}}).Fetch(t.Context(), r)
		if took := time.Since(began); took != prefetch.SystemsTimeout {
			t.Errorf("the turn started %s in, want at the systems deadline, %s", took, prefetch.SystemsTimeout)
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

// THE SYSTEMS DEADLINE IS THE MOST THE ATLAS READ BEHIND IT WAITS: the
// settings' read, then the read's store reads in waves of gather's
// ReadsInFlight, each wave up to the longest of their bounds. Shorter, a store
// answering every read inside its own bound would still cost the turn the
// block; longer, a wedged store holds the turn's start past any read's bound.
//
// Mutation: move gather's StoreReads past a wave, its ReadsInFlight, or a
// bound, without moving the deadline, and this goes red.
func TestTheSystemsDeadlineIsEveryWaitOfTheAtlasRead(t *testing.T) {
	t.Parallel()
	longest := max(gather.ListingBound, gather.EstateBound)
	if want := gather.SettingsBound + gather.ReadWaves*longest; prefetch.SystemsTimeout != want {
		t.Errorf("the systems deadline is %s, want the atlas read's settings read (%s) and %d waves of %d "+
			"store reads, each up to %s: %s", prefetch.SystemsTimeout, gather.SettingsBound, gather.ReadWaves,
			gather.ReadsInFlight, longest, want)
	}
}
