// Package engineparent keeps a node's engine in a process of its own, below a
// small one that stays beside it (ADR-3385). `crewlet run` is the parent ([Run]), and
// what it starts is `crewlet engine` ([Command]), or, while that can't start or is to stay
// down, `crewlet caretaker` ([Caretaker]).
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
//   - THE REPORTS run back, one JSON object a line. An engine says one of three things of its
//     end, each with the command line of the next: start me again ([Parent.Again]), I
//     failed, and this is why ([Parent.Failed]), or, I was stopped, and this is who wants it
//     so ([Parent.StayDown]). The last one it says holds, until it takes that back
//     ([Parent.Unsay]). What a parent doesn't know it passes over, because the two can be of
//     different releases: a restart runs the program installed by then.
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
// AN ENGINE THAT DIES ENDS THE NODE. The parent starts another only when the engine said
// so: what one leaves behind as it crashes (tool servers, harness runs) goes only with its
// container or its unit, and who starts a node again after a crash is whoever runs it.
//
// # When the engine fails
//
// One that couldn't start, or lost what it can't run without, has taken down what it had
// brought up (ADR-3451). Nothing keeps the parent from starting another, and it goes on until one
// runs or it is told to stop: after 10 seconds, then twice as long each time up to 5
// minutes ([firstWait]). A broker that was away, or a file somebody was still editing, is
// often back by then.
//
// ONLY FOR A NODE THAT HAS RUN BEFORE, which an engine knows from what the one before it
// left (internal/nodestart), and the parent once an engine of its own has run. A new node
// ends with its error: somebody is setting it up, and is to see that.
//
// MEANWHILE A CARETAKER STANDS IN, a process that answers at the node's addresses what is
// wrong and when the engine is started again. It is another process, so that the parent
// goes on needing nothing and holding little, and it holds nothing the engine or a command
// that works offline would have to wait for. IT IS THE PARENT'S OWN PROGRAM, not the one
// installed now, which may be the very one that doesn't start: that one it only asks whether it
// would, by the path it is given for a name ([NextProgram]). It hears on its standard input
// what it stands in for and, as it is let go, whether the engine is started now or the node is
// stopped ([Told]): the lifeline closes for either.
//
// WHOEVER HAS PUT RIGHT WHAT WAS WRONG NEEDN'T WAIT FOR THE NEXT TRY: they have the engine
// started, which the caretaker is told, and it ends as one that is to come back does
// ([Parent.Again]).
//
// # When the engine is stopped
//
// One that somebody told to stay down is followed by none until somebody has it started
// (ADR-3625). The node is still there: a caretaker stands in for as long as that takes, and it
// is who hears that the engine is started ([Parent.Again]). SO THERE IS ALWAYS ONE: a caretaker
// that ends for any other reason is followed by another, or the node could be started on its
// machine alone. One that asks to be followed is so at once, saying again what it was told
// ([Parent.StayDown]): it does where its node's file reads differently than when it began.
//
// A STOP LASTS FOR AS LONG AS THE PARENT DOES. It is kept in no file, so whoever starts the
// service, or the machine, has the engine started, as they mean to. And the node ends well then,
// whatever its engine ended on: it was wanted down.
//
// # Before an engine goes
//
// AN ENGINE THAT IS TO COME BACK ASKS FIRST ([Check]): it has the program installed now,
// which another release may have replaced, say whether it would start as the next engine
// will be ([CheckFlag]). That one is its child for as long as it takes, over the same two
// pipes, and answers as an engine that failed does. `crewlet run` given the flag ends with
// the answer, whatever has run before it.
package engineparent

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/crewlet/crewlet/internal/childpipe"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Command is the engine's own command, which [Run] starts.
const Command = "engine"

// Caretaker is the command that stands in for an engine that failed, or was stopped.
const Caretaker = "caretaker"

// CheckFlag has [Command] say whether it would start as the rest of its command line has
// it, and end there.
const CheckFlag = "check"

// parentCommand is the command of a process that calls [Run].
const parentCommand = "run"

// pipesVar names an engine's two pipes: the lifeline's end, then the reports'.
const pipesVar = "CREWLET_ENGINE_PARENT"

// report is one line an engine says to its parent. Fields are only ever added:
// either side may be the older.
type report struct {
	// Again asks for the engine to be started again once this one has ended.
	Again bool `json:"again,omitempty"`
	// Failed is what is wrong with this one.
	Failed *Failure `json:"failed,omitempty"`
	// Stopped asks for no engine to be started until somebody has one started: who wants it so.
	Stopped *Stopped `json:"stopped,omitempty"`
	// Unsaid takes back whatever this process said before.
	Unsaid bool `json:"unsaid,omitempty"`
	// Args are what the next engine is started with, and every one after it. None:
	// what this one was.
	Args []string `json:"args,omitempty"`
}

// Failure is an engine that couldn't start, or couldn't go on.
type Failure struct {
	// Error is what kept it from running, as it said it.
	Error string `json:"error"`
	// Version is its release, empty where the parent couldn't start a process at all.
	Version string `json:"version,omitempty"`
	// Process is that engine as the fleet knew it (internal/incarnation), empty where it
	// failed before it had a name there.
	Process string `json:"process,omitempty"`
	// Started reports that this engine had started, and Ran that one of its node had, this
	// one or another before it.
	Started bool `json:"started,omitempty"`
	Ran     bool `json:"ran,omitempty"`
}

// Stopped is who told a node to go down and stay down. A company with one node keeps it nowhere
// else: the fleet's record of the nodes away takes a broker that others keep up.
type Stopped struct {
	// By, ByKind and OperatorID are who said so, as an [iam.Actor] has them, and Since when.
	By         string        `json:"by"`
	ByKind     iam.ActorKind `json:"by_kind"`
	OperatorID string        `json:"operator_id,omitempty"`
	Since      time.Time     `json:"since"`
	// Process is what answered for the node until then, as [Failure.Process] is.
	Process string `json:"process,omitempty"`
	// LastCopies is of how many streams its broker may hold the last whole copy, which the next start
	// may cut, and LastKnown whether those are known to be the last (coord.LastCopies).
	LastCopies int  `json:"last_copies,omitempty"`
	LastKnown  bool `json:"last_known,omitempty"`
}

// Waiting is what a caretaker is told of the engine it stands in for.
type Waiting struct {
	// Stopped is who had it stopped, and nil for one that failed, which the rest is about: a
	// node that was stopped has no next engine until somebody has it started.
	Stopped *Stopped `json:"stopped,omitempty"`
	// Failure is the last engine's.
	Failure
	// Tries is how many engines have failed in a row, and Since when the first of them did.
	Tries int       `json:"tries"`
	Since time.Time `json:"since"`
	// Next is when another is started.
	Next time.Time `json:"next"`
}

// lastWord is what it is told once it need not stand in any longer.
type lastWord struct {
	// Starts reports that the engine is started now, and not that the node is stopped.
	Starts bool `json:"starts"`
}

// Told is what a caretaker's parent tells it, on its standard input: an argument would show
// the error to whoever lists the machine's processes. At once that is what it stands in for.
// starts waits for the last of it, whether the engine is started now: not where the node is
// stopped, or where its parent is gone.
func Told(in io.Reader) (w Waiting, starts func() bool, err error) {
	told := json.NewDecoder(in)
	if err := told.Decode(&w); err != nil {
		return Waiting{}, nil, fmt.Errorf("what the parent process says of the engine: %w", err)
	}
	return w, func() bool {
		var last lastWord
		return told.Decode(&last) == nil && last.Starts
	}, nil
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

// Again asks for the engine to be started again once this process, an engine or a caretaker,
// has ended, however it ends, with args, or as this one was with none. THE ENGINE NAMES THEM: it
// alone knows which of its flags were meant for one start, and what a person asked for
// once would be done again at every restart. An engine on its own has nobody to ask:
// what it runs under starts it again whenever it ends (`crewlet engine`).
func (p Parent) Again(args ...string) error {
	if err := p.say(report{Again: true, Args: args}); err != nil {
		return fmt.Errorf("asking the parent process to start the engine again: %w", err)
	}
	return nil
}

// errorMost bounds the error an engine passes on. Its log has the whole of it.
const errorMost = 8 << 10

// Failed says that this engine is ending because it couldn't start or couldn't go on, and
// what the next one is started with ([Parent.Again]). NOT WHERE ANOTHER PROCESS IS THE
// NODE: that ends this one for good, or two parents would start an engine in turn for
// ever.
func (p Parent) Failed(f Failure, args ...string) error {
	f.Error = textcut.Within(f.Error, errorMost)
	if err := p.say(report{Failed: &f, Args: args}); err != nil {
		return fmt.Errorf("telling the parent process that the engine failed: %w", err)
	}
	return nil
}

// StayDown asks for no engine to be started once this process has ended, however it ends, until
// somebody has one started, and then with args ([Parent.Again]). An engine on its own can't be
// told to: what it runs under starts it again.
func (p Parent) StayDown(by Stopped, args ...string) error {
	if err := p.say(report{Stopped: &by, Args: args}); err != nil {
		return fmt.Errorf("telling the parent process that the engine is to stay down: %w", err)
	}
	return nil
}

// Unsay takes back what this process said it needs, so that its node ends with it again as any does whose
// engine says nothing: what it said was for as long as it may fail at what it was started for. A parent of
// an older release passes over this, and starts one engine more should this one die.
func (p Parent) Unsay() error {
	if err := p.say(report{Unsaid: true}); err != nil {
		return fmt.Errorf("telling the parent process that the engine needs no other after it: %w", err)
	}
	return nil
}

// say writes one report, which an engine on its own has nobody to read.
func (p Parent) say(r report) error {
	if !p.Beside() {
		return nil
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = p.reports.Write(append(line, '\n'))
	return err
}
