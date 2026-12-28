// Package boxrun runs one child of a harness inside a box as package childrun
// runs one on this machine: by the same code and with the same result, all of
// it carried over ONE exec.
//
// # One exec is the whole tie
//
// [Open] is the engine's end and [Do] the box's, a program that comes over the
// same exec first: the box's own shell says what machine it is, takes the
// program built for that and becomes it ([Command]). The two then speak HTTP/2
// over the exec's stdin and stdout, the box asking and the engine answering, so
// nothing in the box listens for the engine, no port of the engine's is
// reachable from it and no token admits anybody: what ties a box to its run is
// the exec itself. Its end ends the run, since the box's end that loses the
// engine ends the child with everything the child started.
//
// Both ends are one build, since each run brings its own, so what they say to
// each other has no version.
//
// # A box with no network
//
// The box reaches nothing, and that is PROVEN before it is given anything: its end
// looks, and one that finds anything open gets no run ([ErrOpen]). A setting that says
// "no network" is only a claim. Another argument of a container runtime's may undo it,
// and a cluster's network plugin holds a pod to its policy only from a moment after the
// pod's start, or not at all.
//
// So a box is opened before there is a run for it ([Open]), and may stand until there is
// one ([Box.Run]): it looks again for as long as it is there. THE LOOKS BEFORE ITS RUN
// ARE THE PROOF, since nothing but this program was in it by then. One during the run
// still stops it, but what runs there might say that all is closed.
//
// What the child does reach is what [Job.Forward] names. The box's end listens
// where the run was told that a proxy or a socket is, and each connection made
// there is carried to the real one on the engine's machine.
//
// # Files cross as bytes
//
// Nothing of the engine's disk is mounted. What the child needs goes in as
// archives ([Job.Trees]). What the engine reads of the child's files is copied out
// WHILE THE CHILD RUNS, as each changes ([Job.Copies]): the box goes with its run,
// and a login that its harness renewed there may be the only one that still works.
// A file can also be put in while the child runs ([Job.Puts]), and is there, whole,
// before whoever put it goes on. One directory comes back as an archive, which the
// engine keeps closed and never unpacks: only a box opens what a box wrote.
//
// # What a box says is a box's word
//
// Whatever runs in the box may speak in its end's place. So the engine's end
// takes each part once or in its order, bounds its size, and reads no address from
// it, nor any path but the name of a file it asked for by a pattern. A box can forge
// the answer of its own run, which the model whose run it is writes anyway, and
// those files, and nothing else.
package boxrun

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
)

var log = logging.Get("llm.harness")

// ErrOpen is a box that has a network after all, and so was given no run, or no more of it.
var ErrOpen = errors.New("the box's network is not closed")

// Job is one child to run in a box.
type Job struct {
	// Child is the child, as [childrun.Run] takes it, its paths the box's and its
	// environment laid over the box's own. Its output is captured in the box's
	// memory whatever OutDir and InMemory say. Refused is what cannot cross: a
	// child for the operator's terminal, and the seams of this process.
	Child childrun.Spec
	// Dirs are made, empty, for the child and nobody else.
	Dirs []string
	// Trees are laid out in their order, a later file over an earlier one.
	Trees []Tree
	// Forward are the ways out of the box.
	Forward []Forward
	// Copies are the child's files that the engine reads.
	Copies []Copy
	// Puts is where the engine gives the child a file while it runs. Nil is nowhere.
	Puts *Puts
	// Keep is a directory handed back as an archive, of at most KeepBytes of
	// files. "" is none.
	Keep      string
	KeepBytes int64
}

// Tree is an archive, of [Pack]'s or [Outcome.Kept], and where it is laid out: nil is an
// empty directory.
type Tree struct {
	Dir     string
	Archive []byte
}

// Forward carries each connection made to At, in the box, to To, on the
// engine's machine.
type Forward struct{ At, To Address }

// Address is where something listens: "tcp" on a loopback, or "unix".
type Address struct {
	Network string `json:"network"`
	Address string `json:"address"`
}

// Outcome is what became of a child that ran in a box.
type Outcome struct {
	childrun.Result

	// Kept is the archive of [Job.Keep], nil where it holds nothing or is lost, and Unkept
	// why it is lost.
	Kept   []byte
	Unkept string
}

// Exec runs argv in the box, its streams carried until it has exited, whatever is
// left unread of stdin. Its context's end ends it. An error is a command that never
// ran, or exited other than 0.
type Exec func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error

// Helper is the program that is the box's end, built for a box that says it is
// uname, the words of `uname -sm`. [Do] is all that it does when it is started
// with -adapter [Adapter].
type Helper func(uname string) ([]byte, error)

// Adapter is what the helper is started as, and Program where it stands in a box,
// for as long as the box does.
const (
	Adapter = "box-run"
	Program = "/tmp/crewlet-helper"
)

// THE LINK'S HEALTH. An engine that died ends the exec, and a box that died too,
// but through a cluster's API server a stream may only fall silent. A peer that
// has said nothing for pingAfter is asked whether it is there, and one that
// does not answer within pingWithin is gone: long enough for a machine that is
// short of processors, short enough that a lost run does not hold its caller.
const (
	pingAfter  = 30 * time.Second
	pingWithin = 60 * time.Second
)

// askWithin is how long a box that stands has to ask for the run it was given, which it
// does as soon as it is there.
const askWithin = 30 * time.Second

// stopMargin is how long past the child's grace a box has to say how a run that
// was stopped ended: all that is left is to send what the child printed.
const stopMargin = 10 * time.Second

// leaveWithin is how long the box's end has to exit once its last word was
// taken, which it does at once.
const leaveWithin = 5 * time.Second

// streamWindow is how much of one stream either end takes before somebody reads
// it. The engine's end takes the most net/http gives a whole link, four of
// those, so that lines nobody reads hold up no call of a tool.
const (
	streamWindow = 1 << 20
	linkWindow   = 4*streamWindow - 1
)

// maxAtOnce bounds the connections a child holds open at once; more wait.
const maxAtOnce = 512

// check refuses what cannot cross into a box.
func (j *Job) check() error {
	c := &j.Child
	switch {
	case c.Env == nil:
		return errors.New("it was given no environment of its own")
	case c.Grace <= 0:
		return errors.New("it was given no termination grace")
	case c.Foreground, c.Merged, c.Out.Mirror != nil, c.Err.Mirror != nil:
		return errors.New("it is a child for the operator's terminal, which no box has")
	case c.Hooks != nil, c.Janitor != nil:
		return errors.New("it was given seams of this process, which no box has")
	case slices.ContainsFunc(j.Copies, func(c Copy) bool { return !filepath.IsAbs(c.At) || !filepath.IsAbs(c.To) }):
		return errors.New("a file to copy out is not named in full at both ends")
	case j.Keep != "" && j.KeepBytes <= 0:
		return errors.New("it keeps a directory and does not say how much of it")
	}
	return nil
}
