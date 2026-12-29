package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/version"
)

// parentTold is the parent process of an engine, as that one tells it what is to follow it
// ([engineparent.Parent]).
type parentTold interface {
	Beside() bool
	Again(next ...string) error
	StayDown(by engineparent.Stopped, next ...string) error
	Failed(failure engineparent.Failure, next ...string) error
	Unsay() error
}

// engineStart is what one start of the engine has come to, for its parent process to hear
// where the engine fails or was told to go down.
type engineStart struct {
	parent parentTold
	// flags is nil until the command line was read, and node nobody's until Tier A
	// named its store, and for as long as it is asked only whether it would start
	// ([checkStart]).
	flags *nodeFlags
	node  nodestart.Files
	// file is the node's as this start goes by it, nil for one that is only asked.
	file *nodeFile
	// process is what the fleet knows this engine by, empty until it is about to be started.
	process string
	// kept reports that this process has taken the node, imported that the company it
	// was told to import is the company, and started that the engine was up.
	kept, imported, started bool
	signals                 *interrupts
	// staysDown is its parent process having been told to start no other for now.
	staysDown atomic.Bool

	// telling is held for a word to the parent process, and told is that one was said which stands
	// whatever becomes of a trial.
	telling sync.Mutex
	told    bool
}

// tell says word, which stands, to the parent process.
func (s *engineStart) tell(word func() error) error {
	s.telling.Lock()
	defer s.telling.Unlock()
	s.told = true
	return word()
}

// comesBack has the parent process start another engine HOWEVER THIS ONE ENDS, for as long as it
// tries changed settings: they may be what ends it, without a word.
func (s *engineStart) comesBack(log *slog.Logger) {
	if !s.file.tries() {
		return
	}
	if err := s.parent.Again(s.flags.startedAgain(s.imported)...); err != nil {
		log.Error("parent_not_told", "error", err.Error(),
			"detail", "the process beside the engine couldn't be told that the node tries changed settings, so "+
				"the node ends with its engine, and the next start by what runs it takes them back")
	}
}

// triesSettings is the engine of a start, as one that tries changed settings is followed ([engine.Engine]).
type triesSettings interface {
	AtWork() <-chan struct{}
	MayShutOut(ctx context.Context, settings []string) bool
	GoBack(ctx context.Context)
}

// follow keeps the settings that this start tries once the node is at work with them. Where that takes somebody, it is
// theirs to do ([engineStart.keep]), and e goes back where nobody has in time.
func (s *engineStart) follow(ctx context.Context, e triesSettings, log *slog.Logger) {
	select {
	case <-ctx.Done():
		return
	case <-e.AtWork():
	}
	if !s.file.isAtWork() {
		return
	}
	// WHETHER IT TAKES SOMEBODY IS JUDGED AGAIN, by who takes requests now: a node that was stopped tries the change
	// whenever it is started, and the others may be gone by then. What was said of it as it was made stands.
	change := s.file.change
	takes := change.NeedsKeeping || e.MayShutOut(ctx, change.Settings)
	if ctx.Err() != nil {
		return
	}
	if !takes {
		if err := s.keep(); err != nil {
			log.Error("settings_change_not_settled", "error", err.Error(),
				"detail", "the node is at work with its changed settings, and that couldn't be written down, so its "+
					"next start takes them back. Free what keeps the folder of its settings file from being written "+
					"to, and have it keep them with crewlet fleet set "+s.file.node+" -keep")
		}
		return
	}
	if !s.file.awaitsKeeping() {
		return
	}
	select {
	case <-ctx.Done():
	case <-time.After(engine.NodeReturnWait()):
		if s.file.unkept() {
			e.GoBack(ctx)
		}
	}
}

// keep has the settings that this start tries stay ([engine.SettingsFile.Keep]), and takes back what its parent process
// was told for as long as they might not. NOT WHAT IT WAS TOLD SINCE: a person may have had the node go down by now.
func (s *engineStart) keep() error {
	if !s.file.tries() {
		return nil
	}
	if err := s.file.kept(); err != nil {
		return err
	}
	s.telling.Lock()
	defer s.telling.Unlock()
	if s.told {
		return nil
	}
	if err := s.parent.Unsay(); err != nil {
		logging.Get("cli").Error("parent_not_told", "error", err.Error(),
			"detail", "the process beside the engine couldn't be told that the node keeps its changed settings, so it "+
				"starts another engine should this one end")
	}
	return nil
}

// goesDown is [engine.Options.GoesDown]: it has the parent process start the next engine, or none
// until somebody has it started. SAID AS THE NODE IS TOLD, and not as this process ends: however
// it ends from there, that is what somebody asked for.
func (s *engineStart) goesDown(stays *engineparent.Stopped) {
	next := s.flags.startedAgain(true) // The engine runs, so what it was told to import has landed.
	word := func() error { return s.parent.Again(next...) }
	if stays != nil {
		word = func() error { return s.parent.StayDown(*stays, next...) }
	}
	s.staysDown.Store(stays != nil)
	if err := s.tell(word); err != nil {
		logging.Get("cli").Error("parent_not_told", "error", err.Error(),
			"detail", "the process beside the engine couldn't be told what this node was, so the node ends "+
				"with its engine and is started again by what runs it, or not at all")
	}
}

// over says of an engine that ends with err that it failed: to its parent process, or to the
// rest of the fleet where it has none, since what starts the next engine then says nothing to
// anybody. Not of one that was told to stop, whoever told it, or whose node somebody removed, nor
// of one whose node is another process's already; nor to the parent process of one that tried
// changed settings, which has the next one started at once, with those from before.
func (s *engineStart) over(err error, log *slog.Logger) {
	if refused, is := errors.AsType[*engine.NodeRemoved](err); is {
		s.staysOut(refused.Removal, log)
	}
	told := s.signals.toldToStop() || s.staysDown.Load()
	tried := s.file.failed(err, told)
	if err == nil || errors.Is(err, flag.ErrHelp) || told || s.anothers() || tried && s.parent.Beside() {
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
	failure := engineparent.Failure{Error: err.Error(), Version: version.String(), Process: s.process,
		Started: s.started, Ran: ran}
	if !s.parent.Beside() {
		if ran {
			s.tellFleet(failure, log)
		}
		return
	}
	if err := s.tell(func() error { return s.parent.Failed(failure, s.next()...) }); err != nil {
		log.Error("engine_failure_not_told", "error", err.Error(),
			"detail", "the process that starts the engine again couldn't be told why this one failed, so "+
				"this node stops and doesn't come back by itself")
	}
}

// staysOut has the parent process start no other engine until somebody has the node started, as goesDown does for a node that is
// stopped: somebody removed this one, so any other would end as it starts, as this one did.
func (s *engineStart) staysOut(removed coord.NodeRemoval, log *slog.Logger) {
	by := engineparent.Stopped{By: removed.By, ByKind: removed.ByKind, OperatorID: removed.OperatorID, Since: removed.At,
		Process: s.process}
	s.staysDown.Store(true)
	if err := s.tell(func() error { return s.parent.StayDown(by, s.next()...) }); err != nil {
		log.Error("parent_not_told", "error", err.Error(),
			"detail", "the process beside the engine couldn't be told that somebody removed this node, so the node ends with "+
				"its engine, and comes back only where what runs it starts it once somebody has it back")
	}
}

// next is what the next engine is started with, nothing where this one never read what it was.
func (s *engineStart) next() []string {
	if s.flags == nil {
		return nil
	}
	return s.flags.startedAgain(s.imported)
}

// tellFleet has the rest of the fleet know that this node's engine failed, once.
func (s *engineStart) tellFleet(failure engineparent.Failure, log *slog.Logger) {
	tell := func() error {
		read, err := s.file.proven()
		if err != nil {
			return err
		}
		boot := read.boot
		nodeID, err := s.flags.nodeOf(boot)
		if err != nil {
			return err
		}
		return engine.NewFailedNode(boot, nodeID, failure.Process, coord.NodeFailure{Error: failure.Error,
			Version: failure.Version, Tries: 1, Since: time.Now().UTC()}, engine.DownNodeFiles{}).TellOnce(context.Background())
	}
	if err := tell(); err != nil {
		log.Warn("node_failure_not_told", "error", err.Error(),
			"detail", "the rest of the fleet isn't told that this node's engine failed")
	}
}

// errStoreLeftAlone is a check's answer to what only the node's store knows.
var errStoreLeftAlone = errors.New("a check opens no store")

// checkStart is a start asked only whether it would be one: nil where the node's files, its
// flags and its keyring let it start. IT TOUCHES NOTHING A RUNNING NODE HOLDS, since that is
// who asks ([engineparent.Check]): it takes no claim, binds no port, writes to no log file,
// and opens no store, which another release would migrate. NOR IS IT THE NODE: what it fails
// at is told whoever runs, and no engine is started after it.
func checkStart(ctx context.Context, flags *nodeFlags, log *slog.Logger) error {
	read, _, err := flags.cfg.loadForRun(ctx, flags.cfg.loadTierA, flags.set, *flags.importCompany,
		func(context.Context) (storedState, heldStore, error) {
			return storedState{}, heldStore{}, errStoreLeftAlone
		})
	// THE ONE THING IT PASSES OVER: what a masked credential stands for is in the store.
	masked := errors.Is(err, errStoreLeftAlone)
	if err != nil && !masked {
		return err
	}
	planned, err := flags.plan(read.boot)
	if err != nil {
		return err
	}
	log.InfoContext(ctx, "start_checked", "node", planned.nodeID, "mode", planned.mode, "company_masked", masked,
		"detail", "the node's files, its flags and its keyring let it start; what its store, its log file "+
			"and its ports would keep it from is the start's to find, and so are the rules of a "+
			"company file whose credentials are masked")
	return nil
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
