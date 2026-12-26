package issuereport

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"

	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/store"
)

// NextStartDir is where a node keeps, beside its own database, what one process
// leaves for the next: the output of a crash, a migration that failed, and what hung
// in a node that ended itself for it.
const NextStartDir = "issue-reports"

const (
	// crashFile is where the runtime writes a crash, and leftCrashFile where a
	// start moves the last process's, until a revision says who is told of it.
	crashFile     = "crash"
	leftCrashFile = "crash.left"
	// migrationFile is a failed migration, kept for the next successful start.
	migrationFile = "migration"
	// wedgeFile is why a node ended itself ([NextStart.Wedged]).
	wedgeFile = "wedge"
)

// NextStart is what a node keeps on its own disk between one process and the
// next, for the defects a process cannot report itself: its crash, a migration
// that stopped it starting, and a duty that hung until it ended itself.
//
// KEPT WHATEVER THE SETTING, as every other defect is counted: the setting says who
// is told, and the company always is. The runtime writes the same crash to the
// process's own output, so the file holds nothing that is not in the log already, and
// the next process to apply a revision deletes it as it reads it ([NextStart.Left]).
type NextStart struct {
	dir string
	// tagged is a release's build, the one build a failed migration is kept from.
	tagged bool
}

// OpenNextStart moves the last process's crash under storeDir aside for
// [NextStart.Left], and points this one's at a file of its own.
func OpenNextStart(storeDir string, origin Origin) (*NextStart, error) {
	n := &NextStart{dir: filepath.Join(storeDir, NextStartDir), tagged: origin.Tagged()}
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		return nil, fmt.Errorf("issuereport: make %s: %w", n.dir, err)
	}
	if err := n.keepLastCrash(); err != nil {
		return nil, err
	}
	return n, n.arm()
}

// keepLastCrash moves the last process's crash aside. AN EMPTY FILE IS A PROCESS
// THAT DID NOT CRASH, and takes nothing away: a crash from before it, which it
// ended too soon to read, still waits.
func (n *NextStart) keepLastCrash() error {
	left, err := os.Stat(n.path(crashFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("issuereport: look for the last crash: %w", err)
	case left.Size() == 0:
		return nil
	}
	if err := os.Rename(n.path(crashFile), n.path(leftCrashFile)); err != nil {
		return fmt.Errorf("issuereport: keep the last crash: %w", err)
	}
	return nil
}

// Left reads what the last processes left, as signals, and deletes it.
func (n *NextStart) Left() ([]Signal, error) {
	var out []Signal
	crashed, err := n.leftCrash()
	if crashed != nil {
		out = append(out, *crashed)
	}
	failed, markErr := n.leftMigration()
	if failed != nil {
		out = append(out, *failed)
	}
	wedged, wedgeErr := n.leftWedge()
	if wedged != nil {
		out = append(out, *wedged)
	}
	return out, errors.Join(err, markErr, wedgeErr)
}

func (n *NextStart) leftCrash() (*Signal, error) {
	f, err := os.Open(n.path(leftCrashFile))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("issuereport: open the last crash: %w", err)
	}
	read, ok := readCrash(f)
	_ = f.Close()
	if err := removeIfThere(n.path(leftCrashFile)); err != nil || !ok {
		return nil, err
	}
	signal := crashSignal(read)
	return &signal, nil
}

// migrationMark is what a failed migration leaves: its closed values alone.
type migrationMark struct {
	Estate  store.Estate           `json:"estate"`
	Version string                 `json:"version"`
	From    int                    `json:"from"`
	Failure store.MigrationFailure `json:"failure"`
}

// MigrationFailed keeps a migration that stopped this process starting, for
// the next start that succeeds: on a release tag's build, for a failure of the
// engine's own. Upgrades between unreleased builds are not supported, so a
// migration between them is nobody's defect.
func (n *NextStart) MigrationFailed(err error) error {
	var failed *store.MigrationError
	if n == nil || !n.tagged || !errors.As(err, &failed) ||
		!slices.Contains(store.MigrationFailures(), failed.Failure) {
		return nil
	}
	return n.keep(migrationFile, migrationMark{Estate: failed.Estate, Version: failed.Version, From: failed.From,
		Failure: failed.Failure})
}

// keep writes a mark for the next start, WHOLE OR NOT AT ALL, so a process that
// dies writing it leaves no half.
func (n *NextStart) keep(name string, mark any) error {
	body, err := json.Marshal(mark)
	if err != nil {
		return fmt.Errorf("issuereport: keep the %s: %w", name, err)
	}
	temp := n.path(name + ".new")
	if err := os.WriteFile(temp, body, 0o600); err != nil {
		return fmt.Errorf("issuereport: keep the %s: %w", name, err)
	}
	if err := os.Rename(temp, n.path(name)); err != nil {
		return fmt.Errorf("issuereport: keep the %s: %w", name, err)
	}
	return nil
}

// taken reads a mark a process left and deletes it, nil where there is none.
func (n *NextStart) taken(name string) ([]byte, error) {
	raw, err := os.ReadFile(n.path(name))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("issuereport: read the kept %s: %w", name, err)
	}
	if err := removeIfThere(n.path(name)); err != nil {
		return nil, err
	}
	return raw, nil
}

// leftMigration is the failed migration a process left, held to its shape:
// the file is this node's, and still nothing in it reaches a report unchecked.
func (n *NextStart) leftMigration() (*Signal, error) {
	raw, err := n.taken(migrationFile)
	if err != nil || raw == nil {
		return nil, err
	}
	mark, ok := markOf(raw)
	if !ok {
		return nil, nil
	}
	signal := migrationSignal(mark)
	return &signal, nil
}

// markOf reads a kept migration, false for one that does not decode or holds a
// value outside its closed shapes: garbled or written by anything else, it is
// no report.
func markOf(raw []byte) (migrationMark, bool) {
	var mark migrationMark
	if json.Unmarshal(raw, &mark) != nil {
		return migrationMark{}, false
	}
	return mark, mark.Estate.Valid() && mark.From >= 0 && mark.From <= maxMigrationNumber &&
		slices.Contains(store.MigrationFailures(), mark.Failure)
}

// migrationSignal is a failed migration as a signal: its file as the site, and
// the class's own site where the file's name is outside the shape.
func migrationSignal(mark migrationMark) Signal {
	at := MigrationLocationOf(string(mark.Estate), mark.Version)
	return Signal{Class: ClassMigrationFailed, Subject: string(at.Site), Location: at, Facts: map[FactKey]FactValue{
		FactEstate:        enumFact(string(mark.Estate)),
		FactFromMigration: intFact(int64(mark.From)),
		FactSQLErrorClass: enumFact(string(mark.Failure)),
	}}
}

// arm points the runtime's crash output at a fresh file of this node's alone.
func (n *NextStart) arm() error {
	f, err := os.OpenFile(n.path(crashFile), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("issuereport: open the crash file: %w", err)
	}
	// THE RUNTIME HOLDS ITS OWN DUPLICATE, so this handle closes here.
	defer func() { _ = f.Close() }()
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		return fmt.Errorf("issuereport: arm crash output: %w", err)
	}
	return nil
}

func (n *NextStart) path(name string) string { return filepath.Join(n.dir, name) }

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("issuereport: remove %s: %w", filepath.Base(path), err)
	}
	return nil
}

// crashSignal is a crash as a signal: its top module frame as the site, the
// frames under it, and its kinds. A crash any of whose module frames is in code
// that reads outside input or runs a tool call on a model's arguments is held,
// never sent: whoever can raise it can stop every node.
func crashSignal(c crash) Signal {
	at, frames := placeOfStack(c.frames)
	facts := map[FactKey]FactValue{FactFatalKind: enumFact(string(c.kind))}
	if c.kind == FatalPanic {
		facts[FactPanicKind] = enumFact(string(c.panicKind))
	}
	return Signal{Class: ClassProcessCrashed, Subject: string(at.Site), Kind: string(c.kind), Location: at,
		Frames: frames, Facts: facts, Held: exposedCrash(c.frames)}
}

// placeOfStack is a stack's place, its top module frame, and the few frames a report
// carries from there: neither where that frame is of no shape a report may hold.
func placeOfStack(stack []panics.Frame) (Location, []Frame) {
	if len(stack) == 0 {
		return Location{}, nil
	}
	at := LocationOf(stack[0].Function, stack[0].File)
	if at.Site == "" {
		return at, nil
	}
	frames := make([]Frame, 0, maxFrames)
	for _, f := range stack {
		if len(frames) == maxFrames {
			break
		}
		if frame, ok := FrameOf(f.Function, f.File, f.Line); ok {
			frames = append(frames, frame)
		}
	}
	return at, frames
}

// exposedCrash says a crash is held: any of the crashing goroutine's module
// frames, not only the few a report carries, is in code an outside party or a
// model's arguments can reach.
func exposedCrash(frames []panics.Frame) bool {
	for _, f := range frames {
		if site := SiteOf(f.Function); site != "" && exposedSite(site) {
			return true
		}
	}
	return false
}

func exposedSite(site Site) bool {
	pkg := site.Package()
	return BeforeAuthentication(pkg) || ExecutesToolCalls(pkg)
}
