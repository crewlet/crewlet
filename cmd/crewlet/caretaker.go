package main

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodestart"
)

// runCaretaker is `crewlet caretaker`, which answers for a node from an engine that failed
// to the next one, until its parent process lets it go ([engineparent]). told is what that
// one says of the engine.
//
// IT HOLDS NOTHING ANYBODY WAITS FOR but the node's claim: no store, no broker, no presence.
// So a command that works while the engine is down works beside it, and no peer takes the
// node for one that runs. A signal ends it as it ends any process: the parent gets the
// same one and decides.
func runCaretaker(args []string, told io.Reader, stderr io.Writer, bind bindFunc,
	parent engineparent.Parent,
) error {
	if !parent.Beside() {
		return errors.New("`crewlet run` starts this command by itself, while its engine can't run")
	}
	engine, err := engineparent.Told(told)
	if err != nil {
		return err
	}
	flags, err := parseNodeFlags("run", args, stderr)
	if err != nil {
		return err
	}
	log := logging.Get("cli")
	flags.logAsFlagged(log)
	listeners, end, err := standIn(flags, engine, bind, log)
	defer end()

	log.Warn("engine_retry_scheduled", "error", engine.Error, "tries", engine.Tries,
		"since", engine.Since, "next_try", engine.Next,
		// Each empty where nothing answers there.
		"addr", listeners.api.addr(), "public_addr", listeners.public.addr(),
		"artifacts_addr", listeners.artifacts.addr(),
		"detail", "this node's engine can't run and is started again by itself; until then /health and "+
			"/ready answer 503 engine_failed, and so does every route the node serves")
	if err != nil {
		log.Warn("engine_failure_not_answered", "error", err.Error(),
			"detail", "nothing says for this node there that its engine failed: a caller finds nobody")
	}
	<-parent.Stopped()
	return nil
}

// standIn answers for the node of flags on whichever of its listeners it can, until end,
// which is never nil. err is where it can't, and why.
func standIn(flags *nodeFlags, engine engineparent.Waiting, bind bindFunc, log *slog.Logger) (
	l *nodeListeners, end func(), err error,
) {
	l, end = &nodeListeners{}, func() {}
	// THE NODE'S FILE AS IT IS NOW, which may be what the engine failed at, and what
	// somebody is putting right.
	boot, err := config.LoadBootstrap(*flags.cfg.bootstrap, config.EnvOnly())
	if err != nil {
		return l, end, err
	}
	// NOT FOR WANT OF THE NODE'S DISK: that one may be what the engine fails at, and nobody but
	// this process says so then. Its log goes to stderr alone, and it goes without the claim,
	// which no other process could have taken there either.
	detach, unopened := flags.logAsConfigured(boot)
	end = detach
	if unopened != nil {
		log.Warn("log_file_unopened", "error", unopened.Error(),
			"detail", "what stands in for this node's engine logs to stderr alone")
	}
	if err = flags.fold(boot); err != nil || boot.API.Port == 0 {
		return l, end, err
	}
	nodeID, err := config.ResolveNodeID(boot, nil)
	if err != nil {
		return l, end, err
	}
	surface, err := api.NewStandIn(boot, nodeID, engine)
	if err != nil {
		return l, end, err
	}
	release, err := nodestart.Beside(boot.Store.Path).Keep()
	switch {
	case errors.Is(err, nodestart.ErrKept):
		return l, end, err
	case err != nil:
		log.Warn("node_unkept", "error", err.Error(),
			"detail", "what stands in for this node's engine does so without the lock beside its store")
		release = func() {}
	}
	ctx := context.Background()
	l, err = openListeners(ctx, boot, nodeID, surface, bind, log)
	return l, func() {
		l.close(ctx, log)
		release()
		detach()
	}, err
}
