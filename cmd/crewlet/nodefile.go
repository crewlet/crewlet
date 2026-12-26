package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/seat"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// nodeFile is a node's settings file as one process of the node goes by it, with the last change that the node made
// there settled, or tried by this process: then the change stays only where the node gets to work, and otherwise the
// next process of it puts the old file back ([settingsfile.File.Begin]).
type nodeFile struct {
	cfg configFlags
	log *slog.Logger
	// at is the file, under the lock of node, nil where there is none to read, and goes what the process goes by: the
	// same, or what it held before a change that no engine has got to work with.
	at, goes *settingsfile.File
	node     string
	// change is the one that this process tries or settled, nil for neither. unheld is why the lock wasn't had, and
	// unsettled what couldn't be done about a change or, beside one, be written down of it.
	change            *settingsfile.Change
	unheld, unsettled error

	mu sync.Mutex
	// open is that the change is being tried and the node isn't at work yet, and late that its time for that is over.
	open, late bool
	// stop ends the run, nil until there is one to end. alarm goes off when the time is over, and forced ends the
	// process where it hangs from there.
	stop   func()
	alarm  *time.Timer
	forced *seat.Watchdog
	// watched says whether the engine holds its own stop to a limit, nil until it first does.
	// NOT UNDER mu, which whoever ends forced holds as it waits for it.
	watched atomic.Pointer[func() bool]
}

// engineFile is the file as an engine goes by it. What was changed there and not tried yet it tries.
func engineFile(ctx context.Context, cfg configFlags, log *slog.Logger) *nodeFile {
	f := takeNodeFile(ctx, cfg, (*settingsfile.File).Begin, log)
	if f.change != nil && f.change.State == settingsfile.ChangeTrying {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.open, f.alarm = true, time.AfterFunc(engine.NodeReturnWait(), f.timeIsUp)
	}
	return f
}

// standInFile is the file as what stands in for an engine goes by it: LESS WHAT NO ENGINE HAS GOT TO WORK WITH, which
// may keep this process from answering as well.
func standInFile(ctx context.Context, cfg configFlags, log *slog.Logger) *nodeFile {
	f := takeNodeFile(ctx, cfg, (*settingsfile.File).Settle, log)
	if f.at != nil {
		var unread error
		f.goes, unread = f.at.Proven(f.node)
		f.unsettled = errors.Join(f.unsettled, unread)
	}
	return f
}

// takeNodeFile reads the file, takes its lock and has settle see to the last change of it, BEFORE ANYTHING ELSE READS
// IT. Without the lock nothing is tried or settled, so the process goes by what an engine got to work with last.
func takeNodeFile(ctx context.Context, cfg configFlags, settle func(*settingsfile.File, string) (*settingsfile.File,
	*settingsfile.Change, error), log *slog.Logger,
) *nodeFile {
	f := &nodeFile{cfg: cfg, log: log}
	var err error
	if f.at, err = cfg.readTierA(); err != nil {
		return f // Which this process gets no further than either, and says.
	}
	if f.node, err = nodeOfFile(f.at); err != nil {
		f.goes = f.at
		return f // Likewise.
	}
	if f.unheld = f.at.Hold(ctx, f.node); f.unheld == nil {
		f.at, f.change, f.unsettled = settle(f.at, f.node)
	} else {
		f.at, f.unsettled = f.at.Proven(f.node)
	}
	f.goes = f.at
	return f
}

// nodeOfFile is the id of the node that file is the settings of.
func nodeOfFile(file *settingsfile.File) (string, error) {
	held, err := config.ParseNodeFile(file.Text())
	if err != nil {
		return "", err
	}
	return held.NodeID(config.EnvOnly())
}

// tierA is Tier A as this process goes by it.
func (f *nodeFile) tierA() (tierA, error) {
	if f.goes == nil {
		return f.cfg.loadTierA()
	}
	return f.cfg.parseTierA(f.goes)
}

// proven is Tier A as an engine of the node got to work with it last.
func (f *nodeFile) proven() (tierA, error) {
	if f.at == nil {
		return f.cfg.loadTierA()
	}
	file, _ := f.at.Proven(f.node) // As it lies there, where that can't be told.
	return f.cfg.parseTierA(file)
}

// moved is the file as it is now, as this process would go by it, and nil where that is what it goes by already.
func (f *nodeFile) moved() (*settingsfile.File, error) {
	now, err := f.cfg.readTierA()
	if err != nil {
		return nil, err
	}
	if now, err = now.Proven(f.node); err != nil || now.Same(f.goes) {
		return nil, err
	}
	return now, nil
}

// say has the node's log say what became of the change, or is to.
func (f *nodeFile) say() {
	if f.unheld != nil {
		f.log.Warn("settings_file_not_held", "error", f.unheld.Error(),
			"detail", "another node of this machine that reads the same file isn't told that this one does. A change "+
				"of it that isn't settled yet waits for the next start, and this one goes by what the file held before")
	}
	switch {
	case f.unsettled != nil && f.change != nil:
		f.log.Warn("settings_change_unwritten", f.about("error", f.unsettled.Error(),
			"detail", "how far the change of the node's settings file is couldn't be written down beside it")...)
	case f.unsettled != nil:
		f.log.Error("settings_change_unsettled", "error", f.unsettled.Error(), "path", f.at.Path(),
			"detail", "what was changed in the node's settings file can neither be tried nor taken back now, and the "+
				"next start looks again. This one goes by what the file held before, or by the file as it is where "+
				"that can't be told")
	}
	if f.change == nil {
		return
	}
	switch f.change.State {
	case settingsfile.ChangeTrying:
		f.log.Info("settings_change_tried", f.about("within_seconds", engine.NodeReturnWait().Seconds(),
			"detail", "the node starts with changed settings, and goes back to the old ones where it isn't at work "+
				"within that time")...)
	case settingsfile.ChangePutBack:
		f.log.Warn("settings_change_put_back", f.about("error", f.change.Why,
			"detail", "the node didn't get to work with its changed settings, so its file holds again what it held "+
				"before")...)
	case settingsfile.ChangeOverwritten:
		f.log.Warn("settings_change_overwritten", f.about(
			"detail", "somebody edited the node's settings file after it was changed and before that was tried "+
				"out, so it stays as they left it")...)
	default:
		f.log.Info("settings_change_kept", f.about()...)
	}
}

// about is what the log says of the change, and more.
func (f *nodeFile) about(more ...any) []any {
	return append([]any{"path", f.at.Path(), "settings", f.change.Settings, "by", f.change.By,
		"changed_at", f.change.At}, more...)
}

// tries reports whether this process tries a change that the node isn't at work with yet.
func (f *nodeFile) tries() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

// endBy has stop end the run once the time is over in which the node had to get to work, which it may be already.
func (f *nodeFile) endBy(stop func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stop = stop; f.late {
		stop()
	}
}

// timeIsUp ends a run whose node isn't at work in time. WHAT HANGS IN THAT IS ENDED BY FORCE, after as long as a host is
// told to allow a stop. It costs nothing: the next start puts the old file back however this one ended.
//
// THE ENGINE'S OWN STOP IS LEFT TO THE ENGINE, which knows what that waits for and leaves the next start word of one that
// hangs ([engine.Engine.Closing]). What is ended here leaves none: a start that takes long to end may wait for something.
func (f *nodeFile) timeIsUp() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.open {
		return
	}
	f.late = true
	f.log.Error("settings_change_late", f.about("error", errLate.Error(),
		"detail", "this engine stops, and the next one goes by the settings the node had before")...)
	f.forced = seat.NewStopWatchdog(engine.StopLimit(seat.SeatLeaseTTL))
	f.forced.Watch("the end of an engine that didn't get to work", &endPulse{last: time.Now(), file: f})
	f.forced.Start(context.Background())
	if f.stop != nil {
		f.stop()
	}
}

// closes is [engine.Options.Closes].
func (f *nodeFile) closes(watched func() bool) { f.watched.Store(&watched) }

// endPulse is an end as its watchdog sees it: nothing is heard of it until it is over, but for as long as the engine
// watches its own stop.
type endPulse struct {
	file *nodeFile
	mu   sync.Mutex
	last time.Time
}

// Beat is [seat.Pulse].
func (p *endPulse) Beat() (last time.Time, live bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if watched := p.file.watched.Load(); watched != nil && (*watched)() {
		p.last = time.Now()
	}
	return p.last, true
}

// errLate is a node that isn't at work in time.
var errLate = fmt.Errorf("it wasn't at work within %.0f minutes of being started with changed settings",
	engine.NodeReturnWait().Minutes())

// lateness is why the run ends where the time was over, and nil where that isn't why.
func (f *nodeFile) lateness() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.late {
		return errLate
	}
	return nil
}

// kept is the node being at work: a change that this process tried stays. It reports whether there was one.
func (f *nodeFile) kept() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.open || f.late {
		return false
	}
	f.open = false
	f.log.Info("settings_change_kept", f.about()...)
	if err := f.at.Kept(f.node); err != nil {
		f.log.Error("settings_change_not_settled", "error", err.Error(), "path", f.at.Path(),
			"detail", "the node is at work with its changed settings, and that couldn't be written down whole. While "+
				"`crewlet fleet settings` says that the change is being tried, the node's next start takes it back")
	}
	return true
}

// failed is the end of a run by err, nil for none, and told that somebody had the node go down. It keeps why the node
// never got to work with a change that this process tried, and reports whether there was one. NOR HAS A NODE THAT WAS
// TOLD TO GO DOWN PROVEN ANYTHING: whoever waits for one that doesn't come up has it started again.
func (f *nodeFile) failed(err error, told bool) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.open {
		return false
	}
	f.open = false
	why := "the node was told to go down before it was at work"
	switch {
	case f.late && err != nil && !errors.Is(err, errLate):
		why = fmt.Sprintf("%v: %v", errLate, err)
	case f.late:
		why = errLate.Error()
	case err != nil && !told:
		why = err.Error()
	}
	f.log.Warn("settings_change_failed", f.about("error", why,
		"detail", "the node's next start puts back what its settings file held before")...)
	if err := f.at.Failed(f.node, why); err != nil {
		f.log.Warn("settings_change_failure_unkept", "error", err.Error(),
			"detail", "the next start puts the old file back without saying why")
	}
	return true
}

// end lets go of the file, and of what watches over the trial of its change.
func (f *nodeFile) end() {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open = false
	if f.alarm != nil {
		f.alarm.Stop()
	}
	if f.forced != nil {
		f.forced.Stop()
	}
	f.at.Release()
}
