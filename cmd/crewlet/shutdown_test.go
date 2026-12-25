package main

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/logging"
)

// teardown records the order a node's parts are taken down in.
type teardown struct{ steps []string }

type teardownEngine struct{ t *teardown }

func (e teardownEngine) Drain(context.Context)       { e.t.steps = append(e.t.steps, "drain") }
func (e teardownEngine) AwaitSpared(context.Context) { e.t.steps = append(e.t.steps, "spared") }
func (e teardownEngine) Closing(context.Context)     { e.t.steps = append(e.t.steps, "closing") }
func (e teardownEngine) Stop(context.Context)        { e.t.steps = append(e.t.steps, "engine") }

// UntilHurried is a node's that was told not to wait.
func (e teardownEngine) UntilHurried(ctx context.Context) (context.Context, context.CancelFunc) {
	hurried, cancel := context.WithCancel(ctx)
	cancel()
	return hurried, cancel
}

type teardownListeners struct{ t *teardown }

func (l teardownListeners) finishGit(ctx context.Context) {
	if ctx.Err() == nil {
		l.t.steps = append(l.t.steps, "waits for")
	}
	l.t.steps = append(l.t.steps, "git")
}

func (l teardownListeners) stop(context.Context, *slog.Logger) {
	l.t.steps = append(l.t.steps, "listeners")
}

type teardownHub struct{ t *teardown }

func (h teardownHub) Stop(context.Context) { h.t.steps = append(h.t.steps, "hub") }

// A NODE COMES DOWN IN ONE ORDER, each step's reason a step before it:
//   - DRAIN first, listener up: probes answer while turns finish; it refuses new work.
//   - GIT REQUESTS next, but for a node told not to wait: a cut clone or push starts
//     over on a peer, and one still running reads the estate the engine closes.
//   - THE FLEET SPARES IT after both, or what was judged may hold no longer, and with
//     the listener up, so that a node that waits can be told not to.
//   - CLOSING once nothing is left to wait for: the limit it sets is on all that follows,
//     and would end a node whose turns or git requests are still running.
//   - LISTENERS after all of these: closed first, a node failed liveness doing its job.
//   - CHAT HUB after the drain: finishing turns post replies a peer's room learns of.
//   - ENGINE last: it closes the broker and store the hub and probes use.
//
// A node with no listener or hub comes down the same way. Mutation: swap two steps of
// [shutdown], or drop the nil check of [httpSurface.stop] or [httpSurface.finishGit].
func TestShutdownTakesANodeDownInOneOrder(t *testing.T) {
	t.Parallel()
	got := &teardown{}
	shutdown(t.Context(), teardownEngine{got}, teardownListeners{got}, teardownHub{got},
		logging.Get("test"))
	if want := []string{"drain", "git", "spared", "closing", "listeners", "hub", "engine"}; !slices.Equal(got.steps, want) {
		t.Errorf("a node came down as %v, want %v", got.steps, want)
	}

	none := &teardown{}
	var surface *httpSurface
	var hub *api.EngineChatLive
	shutdown(t.Context(), teardownEngine{none}, surface, hub, logging.Get("test"))
	if want := []string{"drain", "spared", "closing", "engine"}; !slices.Equal(none.steps, want) {
		t.Errorf("a node with no listener and no hub came down as %v, want %v",
			none.steps, want)
	}
}
