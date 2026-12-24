// Package engineparent keeps a node's engine in a process of its own, below a
// small one that stays beside it (ADR-3385). `crewlet run` is the parent ([Run]), and
// what it starts is `crewlet engine` ([Command]).
//
// # Why there is a parent
//
// An engine can't start itself again, say why it can't start, or put back the
// release it replaced: each takes a process that is there while it isn't. What runs
// the node can't do it for the engine either. systemd or a container runtime starts
// a node again by ending all of it, the runs in `direct` boxes with it, which
// outlive an engine that goes alone; it knows nothing to say of why an engine
// failed; and a node started by hand has nobody at all.
//
// THE PARENT IS SMALL SO THAT IT CAN'T FAIL AS AN ENGINE DOES. It reads no
// configuration, opens no port and no file, and says nothing: every line on the
// node's log is its engine's own, in the engine's format.
//
// A DEPLOYMENT THAT STARTS THE ENGINE AGAIN ITSELF RUNS `crewlet engine`, with no
// parent: two processes deciding when one engine runs would undo each other. On
// Kubernetes the kubelet is the parent, and an engine started again inside its
// container would be ended by the liveness probe, since the startup probe that
// covers a slow start covers a container's first alone. It is a command, never
// guessed from what surrounds the process.
//
// # What ties the two together
//
// Two pipes ([childpipe]), and never a signal.
//
//   - THE LIFELINE runs from the parent to the engine, and nothing is written on it:
//     the engine runs for as long as the parent holds it, and drains once it closes
//     ([Parent.Stopped]). A parent that dies closes it as well, so no engine is left
//     running with nobody beside it.
//   - THE REPORTS run back, one JSON object a line. Today an engine says one thing:
//     start me again once I have ended, with this command line ([Parent.Again]). What a
//     parent doesn't know it passes over, because the two can be of different releases:
//     a restart runs the program installed by then.
//
// A STOP IS THE PIPE'S STATE, NOT A MESSAGE, because the engine often hears of one
// twice. systemd signals every process of a unit, and a terminal every process in
// front of it, so the engine gets the first signal itself, beside its parent's word.
// A signal passed on would be the engine's second, and a second one ends it at once.
// A closed pipe stays closed however often it is said.
//
// The engine stays in the parent's process group, so a terminal's signals reach both
// as job control means them to.
//
// # How a node ends
//
// As its engine did, by the same status or the same signal, so what runs the node
// reads what it read when the engine was all there was.
//
//   - The first SIGINT or SIGTERM closes the lifeline, and the engine drains for as
//     long as it takes.
//   - The second kills the engine, and this process ends by it.
//   - SIGQUIT goes to the engine: whoever asks for a process's goroutines this way
//     means the engine's.
//
// AN ENGINE THAT DIES ENDS THE NODE. The parent starts it again only when it was
// asked to: what an engine leaves behind as it crashes (tool servers, harness runs)
// goes only with its container or its unit, and who starts a node again after a
// crash is whoever runs it.
package engineparent

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/crewlet/crewlet/internal/childpipe"
)

// Command is the engine's own command, which [Run] starts.
const Command = "engine"

// parentCommand is the command of a process that calls [Run].
const parentCommand = "run"

// pipesVar names an engine's two pipes: the lifeline's end, then the reports'.
const pipesVar = "CREWLET_ENGINE_PARENT"

// report is one line an engine says to its parent. Fields are only ever added:
// either side may be the older.
type report struct {
	// Again asks for the engine to be started again once this one has ended.
	Again bool `json:"again,omitempty"`
	// Args are what the next engine is started with, and every one after it. None:
	// what this one was.
	Args []string `json:"args,omitempty"`
}

// Parent is the engine's side of what ties it to its parent. The zero value is an
// engine started on its own, which nothing but a signal stops.
type Parent struct {
	stopped chan struct{}
	reports *os.File
}

// Of is this engine's parent. Called once, before the engine starts any process of
// its own ([childpipe.Take]).
func Of() (Parent, error) {
	pipes, err := childpipe.Take(pipesVar)
	if err != nil {
		return Parent{}, fmt.Errorf("the pipes to the parent process: %w; `crewlet run` starts this command, "+
			"and `crewlet engine` runs without %s", err, pipesVar)
	}
	if len(pipes) == 0 {
		return Parent{}, nil
	}
	if len(pipes) != 2 {
		return Parent{}, fmt.Errorf("%s names %d pipes, not the parent process's two", pipesVar, len(pipes))
	}
	p := Parent{stopped: make(chan struct{}), reports: pipes[1]}
	// For this process's whole life: it ends with the lifeline, which is what
	// this process's life hangs on.
	go func() {
		_, _ = io.Copy(io.Discard, pipes[0])
		close(p.stopped)
	}()
	return p, nil
}

// Beside reports whether a parent is there.
func (p Parent) Beside() bool { return p.reports != nil }

// Stopped is closed once the engine is to stop: its parent was told to, or is gone.
// Never, for an engine on its own.
func (p Parent) Stopped() <-chan struct{} { return p.stopped }

// Again asks for the engine to be started again once this process has ended,
// however it ends, with args, or as this one was with none. THE ENGINE NAMES THEM: it
// alone knows which of its flags were meant for one start, and what a person asked for
// once would be done again at every restart. An engine on its own has nobody to ask:
// what it runs under starts it again whenever it ends (`crewlet engine`).
func (p Parent) Again(args ...string) error {
	if !p.Beside() {
		return nil
	}
	line, err := json.Marshal(report{Again: true, Args: args})
	if err != nil {
		return err
	}
	if _, err := p.reports.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("asking the parent process to start the engine again: %w", err)
	}
	return nil
}
