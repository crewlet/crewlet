package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodestart"
)

// runCaretaker is `crewlet caretaker`, which answers for a node from an engine that failed, or was
// stopped, to the next one: until its parent process lets it go ([engineparent]), or somebody has
// the next one started. told is what that one says of the engine, and every how often a stopped
// node's file is read again.
//
// IT HOLDS NOTHING ANYBODY WAITS FOR but the node's claim: no store, no member of the broker,
// no presence. So a command that works while the engine is down works beside it, and no peer
// takes the node for one that runs.
func runCaretaker(args []string, told io.Reader, stderr io.Writer, bind bindFunc, parent caretakerParent,
	every time.Duration) error {
	if !parent.Beside() {
		return errors.New("`crewlet run` starts this command by itself, while its engine is down")
	}
	down, starts, err := engineparent.Told(told)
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
	c, err := standIn(ctx, flags, down, bind, log)
	// Each empty where nothing answers there.
	at := []any{"addr", c.listeners.api.addr(), "public_addr", c.listeners.public.addr(),
		"artifacts_addr", c.listeners.artifacts.addr()}
	var changed <-chan struct{}
	if by := down.Stopped; by == nil {
		log.Warn("engine_retry_scheduled", append(at, "error", down.Error, "tries", down.Tries,
			"since", down.Since, "next_try", down.Next,
			"detail", "this node's engine can't run. It is started again by itself, or at once when somebody "+
				"has it started; until then /health and /ready answer 503 engine_failed, and so does every "+
				"route the node serves")...)
	} else {
		log.Warn("node_stays_down", append(at, "by", by.By, "by_kind", string(by.ByKind),
			"operator_id", by.OperatorID, "since", by.Since,
			"detail", "this node was stopped. Its engine is started once somebody has it started, or what runs "+
				"the node starts it again; until then /health and /ready answer 503 engine_stopped, and so does "+
				"every route the node serves")...)
		changed = fileChanged(ctx, c.file, every)
	}
	if err != nil {
		log.Warn("engine_down_not_answered", "error", err.Error(),
			"detail", "nothing says for this node there that its engine is down: a caller finds nobody")
	}
	select {
	case <-ctx.Done():
	case <-c.asked():
	case <-changed:
		log.Info("node_file_changed", "path", *flags.cfg.bootstrap,
			"detail", "what answers for this node goes by the file as it is now")
	}
	select {
	case <-parent.Stopped():
		c.leave(starts())
		return nil
	default:
	}
	// NOT BY A SIGNAL OF ITS OWN, which whoever stops the node sent its parent too.
	followed := ctx.Err() == nil
	c.leave(followed)
	switch by := c.stays(); {
	case !followed:
		return nil
	case by != nil:
		return parent.StayDown(*by)
	}
	return parent.Again()
}

// fileReadAgain is how often a stopped node's file is read again: a person who has changed it looks
// within the minute whether the node goes by it, and reading a small file costs nothing.
const fileReadAgain = time.Minute

// fileChanged is closed once the node's file is another than what stands in for a stopped node goes by, maybe for
// weeks: where it answers, the tokens it believes and the way to the fleet. NOT WHILE THE FILE IS WRONG, as one that
// somebody is editing is.
func fileChanged(ctx context.Context, file *nodeFile, every time.Duration) <-chan struct{} {
	changed := make(chan struct{})
	go func() {
		again := time.NewTicker(every)
		defer again.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-again.C:
			}
			now, err := file.moved()
			if err != nil || now == nil {
				continue
			}
			if _, err = config.ParseBootstrap(now.Text(), config.EnvOnly()); err == nil {
				close(changed)
				return
			}
		}
	}()
	return changed
}

// caretakerParent is the parent process a caretaker ends for ([engineparent.Parent]).
type caretakerParent interface {
	Beside() bool
	Stopped() <-chan struct{}
	Again(args ...string) error
	StayDown(by engineparent.Stopped, args ...string) error
}

// caretaker is what stands in for a node's engine: on the node's listeners, for whoever asks
// there, and on the fleet's record of the nodes away.
type caretaker struct {
	listeners *nodeListeners
	// file is the node's, and node nil where nothing goes by it. stopped is who had the node stopped, nil for
	// one whose engine failed.
	file    *nodeFile
	node    *engine.DownNode
	stopped *engineparent.Stopped
	// ends undo what was taken for the two, the last of them first.
	ends []func()
}

// asked is closed once the node was told to start its engine, or to stay down.
func (c *caretaker) asked() <-chan struct{} {
	if c.node == nil {
		return nil
	}
	return c.node.Asked()
}

// stays is who has the node stay down, nil where its engine is started.
func (c *caretaker) stays() *engineparent.Stopped {
	if c.node == nil {
		return c.stopped
	}
	return c.node.Stays()
}

// leave ends it. followed is whether another process of the node follows it, the engine or
// another caretaker, rather than the node ending.
func (c *caretaker) leave(followed bool) {
	if c.node != nil {
		c.node.Leave(context.Background(), followed)
	}
	for _, end := range slices.Backward(c.ends) {
		end()
	}
}

// standIn answers for the node of flags wherever it can, until it leaves. It is never nil, and
// err is where nothing answers for the node, and why.
func standIn(ctx context.Context, flags *nodeFlags, down engineparent.Waiting, bind bindFunc, log *slog.Logger) (
	*caretaker, error,
) {
	// THE NODE'S FILE AS IT IS NOW, which may be what the engine failed at, and what
	// somebody is putting right.
	c := &caretaker{listeners: &nodeListeners{}, stopped: down.Stopped, file: standInFile(ctx, flags.cfg, log)}
	c.ends = append(c.ends, c.file.end)
	read, err := c.file.tierA()
	if err != nil {
		c.file.say()
		return c, err
	}
	boot := read.boot
	// NOT FOR WANT OF THE NODE'S DISK: that one may be what the engine fails at, and nobody but
	// this process says so then. Its log goes to stderr alone, and it goes without the claim,
	// which no other process could have taken there either.
	if detach, unopened := flags.logAsConfigured(boot); unopened == nil {
		c.ends = append(c.ends, detach)
	} else {
		log.Warn("log_file_unopened", "error", unopened.Error(),
			"detail", "what stands in for this node's engine logs to stderr alone")
	}
	c.file.say()
	nodeID, err := flags.nodeOf(boot)
	if err != nil {
		return c, err
	}
	switch kept, unkept := nodestart.Beside(boot.Store.Path).Keep(); {
	case unkept == nil:
		c.ends = append(c.ends, kept.Release)
	case errors.Is(unkept, nodestart.ErrKept):
		return c, unkept
	default:
		log.Warn("node_unkept", "error", unkept.Error(),
			"detail", "what stands in for this node's engine does so without the lock beside its store")
	}
	// THE ENGINE'S LINES ARE IN IT, up to what it failed at, for whoever asks this process.
	nodeLog, endNodeLog := keepLog(boot)
	c.ends = append(c.ends, endNodeLog)
	// ITS OWN FLAGS ARE THE NEXT ENGINE'S as they are, with the company that one is still to import.
	files := engine.DownNodeFiles{Settings: flags.settingsFile(c.file.at, engineparent.NextProgram(), false), Log: nodeLog}
	if by := down.Stopped; by != nil {
		c.node = engine.NewStoppedNode(boot, nodeID, *by, files)
	} else {
		c.node = engine.NewFailedNode(boot, nodeID, down.Process, coord.NodeFailure{Error: down.Error,
			Version: down.Version, Tries: down.Tries, Since: down.Since.UTC(), NextTry: down.Next.UTC()}, files)
	}
	if boot.API.Port != 0 {
		var surface *api.Boot
		if surface, err = api.NewStandIn(boot, nodeID, down, c.node); err == nil {
			c.listeners, err = openListeners(ctx, boot, nodeID, surface, bind, log)
			c.ends = append(c.ends, func() { c.listeners.close(context.WithoutCancel(ctx), log) })
		}
	}
	// WHETHER OR NOT ANYBODY CAN ASK HERE, the rest of the fleet is told.
	c.node.Start(ctx)
	return c, err
}
