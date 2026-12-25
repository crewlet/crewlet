package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodestart"
)

// runCaretaker is `crewlet caretaker`, which answers for a node from an engine that failed
// to the next one: until its parent process lets it go ([engineparent]), or somebody has the
// next one started. told is what that one says of the engine.
//
// IT HOLDS NOTHING ANYBODY WAITS FOR but the node's claim: no store, no member of the broker,
// no presence. So a command that works while the engine is down works beside it, and no peer
// takes the node for one that runs.
func runCaretaker(args []string, told io.Reader, stderr io.Writer, bind bindFunc, parent caretakerParent) error {
	if !parent.Beside() {
		return errors.New("`crewlet run` starts this command by itself, while its engine can't run")
	}
	failed, starts, err := engineparent.Told(told)
	if err != nil {
		return err
	}
	flags, err := parseNodeFlags("run", args, stderr)
	if err != nil {
		return err
	}
	ctx, signals := interruptContext(parent.Stopped())
	defer signals.end()
	log := logging.Get("cli")
	flags.logAsFlagged(log)
	c, err := standIn(ctx, flags, failed, bind, log)
	log.Warn("engine_retry_scheduled", "error", failed.Error, "tries", failed.Tries,
		"since", failed.Since, "next_try", failed.Next,
		// Each empty where nothing answers there.
		"addr", c.listeners.api.addr(), "public_addr", c.listeners.public.addr(),
		"artifacts_addr", c.listeners.artifacts.addr(),
		"detail", "this node's engine can't run. It is started again by itself, or at once when somebody "+
			"has it started; until then /health and /ready answer 503 engine_failed, and so does every "+
			"route the node serves")
	if err != nil {
		log.Warn("engine_failure_not_answered", "error", err.Error(),
			"detail", "nothing says for this node there that its engine failed: a caller finds nobody")
	}
	select {
	case <-ctx.Done():
	case <-c.startAsked():
	}
	asked := false
	select {
	case <-parent.Stopped():
		c.leave(starts())
	default:
		// NOT BY A SIGNAL OF ITS OWN, which whoever stops the node sent its parent too.
		asked = ctx.Err() == nil
		c.leave(asked)
	}
	if !asked {
		return nil
	}
	return parent.Again()
}

// caretakerParent is the parent process a caretaker ends for ([engineparent.Parent]).
type caretakerParent interface {
	Beside() bool
	Stopped() <-chan struct{}
	Again(args ...string) error
}

// caretaker is what stands in for a node's engine: on the node's listeners, for whoever asks
// there, and on the fleet's record of the nodes away.
type caretaker struct {
	listeners *nodeListeners
	node      *engine.FailedNode
	// ends undo what was taken for the two, the last of them first.
	ends []func()
}

// startAsked is closed once the node was told to start its engine.
func (c *caretaker) startAsked() <-chan struct{} {
	if c.node == nil {
		return nil
	}
	return c.node.StartAsked()
}

// leave ends it. starts is whether the engine is started now, rather than the node stopped.
func (c *caretaker) leave(starts bool) {
	if c.node != nil {
		c.node.Leave(context.Background(), starts)
	}
	for _, end := range slices.Backward(c.ends) {
		end()
	}
}

// standIn answers for the node of flags wherever it can, until it leaves. It is never nil, and
// err is where nothing answers for the node, and why.
func standIn(ctx context.Context, flags *nodeFlags, failed engineparent.Waiting, bind bindFunc, log *slog.Logger) (
	*caretaker, error,
) {
	c := &caretaker{listeners: &nodeListeners{}}
	// THE NODE'S FILE AS IT IS NOW, which may be what the engine failed at, and what
	// somebody is putting right.
	boot, err := config.LoadBootstrap(*flags.cfg.bootstrap, config.EnvOnly())
	if err != nil {
		return c, err
	}
	// NOT FOR WANT OF THE NODE'S DISK: that one may be what the engine fails at, and nobody but
	// this process says so then. Its log goes to stderr alone, and it goes without the claim,
	// which no other process could have taken there either.
	if detach, unopened := flags.logAsConfigured(boot); unopened == nil {
		c.ends = append(c.ends, detach)
	} else {
		log.Warn("log_file_unopened", "error", unopened.Error(),
			"detail", "what stands in for this node's engine logs to stderr alone")
	}
	nodeID, err := flags.nodeOf(boot)
	if err != nil {
		return c, err
	}
	switch release, unkept := nodestart.Beside(boot.Store.Path).Keep(); {
	case unkept == nil:
		c.ends = append(c.ends, release)
	case errors.Is(unkept, nodestart.ErrKept):
		return c, unkept
	default:
		log.Warn("node_unkept", "error", unkept.Error(),
			"detail", "what stands in for this node's engine does so without the lock beside its store")
	}
	c.node = engine.NewFailedNode(boot, nodeID, failed.Process, coord.NodeFailure{Error: failed.Error,
		Version: failed.Version, Tries: failed.Tries, Since: failed.Since.UTC(), NextTry: failed.Next.UTC()})
	if boot.API.Port != 0 {
		var surface *api.Boot
		if surface, err = api.NewStandIn(boot, nodeID, failed, c.node); err == nil {
			c.listeners, err = openListeners(ctx, boot, nodeID, surface, bind, log)
			c.ends = append(c.ends, func() { c.listeners.close(context.WithoutCancel(ctx), log) })
		}
	}
	// WHETHER OR NOT ANYBODY CAN ASK HERE, the rest of the fleet is told.
	c.node.Start(ctx)
	return c, err
}
