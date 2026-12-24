package main

import (
	"errors"
	"flag"
	"log/slog"

	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/version"
)

// failureTold is the parent process of an engine, as one that fails tells it so
// ([engineparent.Parent]).
type failureTold interface {
	Beside() bool
	Failed(failure engineparent.Failure, next ...string) error
}

// engineStart is what one start of the engine has come to, for its parent process to hear
// where the engine fails.
type engineStart struct {
	parent failureTold
	// flags is nil until the command line was read, and node nobody's until Tier A
	// named its store.
	flags *nodeFlags
	node  nodestart.Files
	// kept reports that this process has taken the node, imported that the company it
	// was told to import is the company, and started that the engine was up.
	kept, imported, started bool
	signals                 *interrupts
}

// over tells the parent process of an engine that ends with err because it failed: not
// one that was told to stop, nor one whose node is another process's already.
func (s *engineStart) over(err error, log *slog.Logger) {
	if err == nil || !s.parent.Beside() || errors.Is(err, flag.ErrHelp) || s.signals.toldToStop() || s.anothers() {
		return
	}
	ran := s.started
	if !ran {
		var unread error
		if ran, unread = s.node.HasRun(); unread != nil {
			log.Warn("start_history_unread", "error", unread.Error(),
				"detail", "whether this node has run before couldn't be read, so unless an engine has run "+
					"since `crewlet run` was started, no other is started after this one")
		}
	}
	var next []string
	if s.flags != nil {
		next = s.flags.startedAgain(s.imported)
	}
	failure := engineparent.Failure{Error: err.Error(), Version: version.String(), Started: s.started, Ran: ran}
	if err := s.parent.Failed(failure, next...); err != nil {
		log.Error("engine_failure_not_told", "error", err.Error(),
			"detail", "the process that starts the engine again couldn't be told why this one failed, so "+
				"this node stops and doesn't come back by itself")
	}
}

// anothers reports whether another process is this node: a second copy that was started by
// mistake, whatever it failed at. Its parent would start one engine after another beside
// the node's own, until one of them took over from it.
func (s *engineStart) anothers() bool {
	if s.kept {
		return false
	}
	release, err := s.node.Keep()
	if err == nil {
		release()
	}
	return errors.Is(err, nodestart.ErrKept)
}
