package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// opusToday is one harness's answer.
var opusToday = []harness.NamedModel{{ID: "opus", Name: "Opus", Model: "claude-opus-5-6"}}

// askedHarness is a stand-in for the harness's own answer: it counts its asks
// and answers whatever answer does.
type askedHarness struct {
	asks   atomic.Int32
	binary atomic.Value
	answer func(context.Context) ([]harness.NamedModel, error)
}

func (h *askedHarness) read(ctx context.Context, p harnessprofile.Profile) ([]harness.NamedModel, error) {
	h.asks.Add(1)
	h.binary.Store(string(p.Binary))
	return h.answer(ctx)
}

// installedAt writes a harness's binary at path: another release, another size.
func installedAt(t *testing.T, path, release string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n# "+release+"\n"), 0o755); err != nil { //nolint:gosec // a program is executable
		t.Fatal(err)
	}
}

// namesNode is a node running one Claude Code entry on the binary at path,
// asking h for its names until the case ends.
func namesNode(t *testing.T, path string, h *askedHarness) *Engine {
	t.Helper()
	e := epochEngine(&Company{Config: &config.Company{Providers: config.Providers{LLM: map[string]config.LLMProvider{
		"claude": {Harness: "claude-code", Model: "opus", Overrides: map[string]any{"binary": path}}}}}})
	e.harnessNames.read = h.read
	e.startModelChecks(t.Context())
	t.Cleanup(e.stopModelChecks)
	return e
}

// A HARNESS IS ASKED ONCE FOR EVERY PAGE, AGAIN WHEN ANOTHER RELEASE IS
// INSTALLED, and after a day where nothing here could see one was. A read that
// failed stands ten minutes, so a harness that cannot answer is not started by
// every page, and not past the release that could not.
//
// Mutation: drop the install from what an answer is kept for, or keep a failure
// as long as an answer, and a page shows what the last release ran.
func TestAHarnessIsAskedOnceUntilItsInstallMoves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "claude")
		installedAt(t, path, "2.1.354")
		h := &askedHarness{answer: func(context.Context) ([]harness.NamedModel, error) { return opusToday, nil }}
		e := namesNode(t, path, h)
		ask := func(when string, asks int32, says string) {
			t.Helper()
			got, err := e.HarnessNames(t.Context(), "claude-code")
			if says == "" && (err != nil || !slices.Equal(got, opusToday)) {
				t.Errorf("%s: HarnessNames = %+v, %v, want what the harness answered", when, got, err)
			}
			if says != "" && (err == nil || !strings.Contains(err.Error(), says)) {
				t.Errorf("%s: HarnessNames = %+v, %v, want an error saying %q", when, got, err, says)
			}
			if n := h.asks.Load(); n != asks {
				t.Errorf("%s: the harness was asked %d times, want %d", when, n, asks)
			}
		}
		ask("the first page", 1, "")
		ask("the second page", 1, "")
		time.Sleep(harnessNamesFresh - time.Second)
		ask("within the day", 1, "")
		time.Sleep(time.Second)
		ask("a day on", 2, "")
		installedAt(t, path, "2.1.355, another release")
		ask("another release", 3, "")

		h.answer = func(context.Context) ([]harness.NamedModel, error) { return nil, errors.New("unknown option") }
		installedAt(t, path, "2.0.0, a release that cannot be asked")
		ask("a release that cannot be asked", 4, "unknown option")
		time.Sleep(harnessNamesRetry - time.Second)
		ask("inside the retry", 4, "unknown option")
		time.Sleep(time.Second)
		ask("past the retry", 5, "unknown option")
		h.answer = func(context.Context) ([]harness.NamedModel, error) { return opusToday, nil }
		installedAt(t, path, "2.1.356, which can be asked again")
		ask("the release after it", 6, "")
		if got := h.binary.Load(); got != path {
			t.Errorf("the harness asked was %v, want the entry's own at %s", got, path)
		}
	})
}

// A PAGE WAITS A FEW SECONDS FOR A HARNESS, NEVER OUT, and never starts it twice:
// the read goes on without the page and answers the next one.
//
// Mutation: read on the page's own time, or wait the read out, and a harness
// that hangs takes the catalogue's list down with it.
func TestAPageDoesNotWaitOutASlowHarness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "claude")
		installedAt(t, path, "2.1.354")
		answered := make(chan struct{})
		h := &askedHarness{answer: func(ctx context.Context) ([]harness.NamedModel, error) {
			select {
			case <-answered:
				return opusToday, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		e := namesNode(t, path, h)
		start := time.Now()
		if got, err := e.HarnessNames(t.Context(), "claude-code"); err == nil ||
			!strings.Contains(err.Error(), "still being asked") {
			t.Errorf("a slow harness = %+v, %v, want a page told it is still being asked", got, err)
		}
		if took := time.Since(start); took != HarnessNamesWait() {
			t.Errorf("the page waited %s, want %s", took, HarnessNamesWait())
		}
		gone, leave := context.WithCancel(t.Context())
		leave()
		if _, err := e.HarnessNames(gone, "claude-code"); !errors.Is(err, context.Canceled) {
			t.Errorf("a page that left = %v, want its own cancellation", err)
		}
		close(answered)
		synctest.Wait()
		got, err := e.HarnessNames(t.Context(), "claude-code")
		if err != nil || !slices.Equal(got, opusToday) {
			t.Errorf("the page after the answer = %+v, %v, want it", got, err)
		}
		if n := h.asks.Load(); n != 1 {
			t.Errorf("the harness was started %d times, want once", n)
		}
	})
}

// A NODE THAT STOPS TAKES ITS READ WITH IT, waits for it, and asks no harness
// after.
//
// Mutation: run the read on a context the stop does not end, and a stopping
// node waits it out.
func TestAStoppingNodeEndsItsReadOfAHarness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "claude")
		installedAt(t, path, "2.1.354")
		ended := make(chan error, 1)
		h := &askedHarness{answer: func(ctx context.Context) ([]harness.NamedModel, error) {
			<-ctx.Done()
			ended <- context.Cause(ctx)
			return nil, ctx.Err()
		}}
		e := namesNode(t, path, h)
		if _, err := e.HarnessNames(t.Context(), "claude-code"); err == nil {
			t.Error("a harness that has not answered was answered for")
		}
		e.stopModelChecks()
		select {
		case cause := <-ended:
			if !errors.Is(cause, errModelCheckNodeStopping) {
				t.Errorf("the read ended with %v, want the node stopping", cause)
			}
		default:
			t.Fatal("the stop returned with the read still running")
		}
		installedAt(t, path, "2.1.355, another release")
		if _, err := e.HarnessNames(t.Context(), "claude-code"); !errors.Is(err, ErrModelChecksStopped) {
			t.Errorf("a stopped node asked a harness: %v", err)
		}
	})
}

// THE HARNESS ASKED IS THE ONE INSTALLED HERE: an entry's own binary before the
// one on PATH, the one on PATH where no entry's is here, and where there is none
// the answer names what is missing. A harness with no names of its own has none.
//
// Mutation: ask the built-in's binary alone, and a node whose entries name their
// own says Claude Code is not installed.
func TestTheHarnessAskedIsTheOneInstalledHere(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	own := filepath.Join(t.TempDir(), "claude-pinned")
	h := &askedHarness{answer: func(context.Context) ([]harness.NamedModel, error) { return opusToday, nil }}
	e := namesNode(t, own, h)
	if _, err := e.HarnessNames(t.Context(), "claude-code"); err == nil ||
		!strings.Contains(err.Error(), "claude is not installed on this node") || h.asks.Load() != 0 {
		t.Errorf("no harness here = %v after %d asks, want it said and none", err, h.asks.Load())
	}
	for _, tc := range []struct{ install, asked string }{
		{install: filepath.Join(dir, "claude"), asked: "claude"},
		{install: own, asked: own},
	} {
		installedAt(t, tc.install, "2.1.354")
		if got, err := e.HarnessNames(t.Context(), "claude-code"); err != nil || !slices.Equal(got, opusToday) ||
			h.binary.Load() != tc.asked {
			t.Errorf("with %s installed: %+v, %v from %v, want its answer", tc.install, got, err, h.binary.Load())
		}
	}
	asks := h.asks.Load()
	if got, err := e.HarnessNames(t.Context(), "codex"); err != nil || len(got) != 0 || h.asks.Load() != asks {
		t.Errorf("a harness with no names of its own = %+v, %v, want none, asked nothing", got, err)
	}
}
