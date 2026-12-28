package issuereport

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/stacks"
)

// WedgedDuty is what hung in a node that ended itself for it.
type WedgedDuty string

// The duties a node ends itself for (internal/seat's Watchdog).
const (
	// WedgedSeats is the heartbeat that renews the node's seats.
	WedgedSeats WedgedDuty = "seats"
	// WedgedStop is the node's own stop, once it has nothing left to wait for.
	WedgedStop WedgedDuty = "stop"
)

var wedgedDuties = []WedgedDuty{WedgedSeats, WedgedStop}

// dutyFunctions is the function each duty runs in, whose goroutine is the one that
// hangs: a stop's is the binary's own from its start, and the engine's teardown alone
// where a boot failed. BY NAME, held to the source by
// TestEveryDutysFunctionIsInTheSource: a rename would empty every report of its place.
var dutyFunctions = map[WedgedDuty][]string{
	WedgedSeats: {modulePrefix + "internal/seat.(*Host).heartbeatLoop"},
	WedgedStop:  {"main.shutdown", modulePrefix + "internal/engine.(*Engine).teardown"},
}

// wedgeMark is what a node that ends itself leaves: the duty, and where it hung as a
// crash's report says it, so no argument, no path and none of the other stacks.
type wedgeMark struct {
	Duty WedgedDuty `json:"duty"`
	// Frames starts at the place, empty where the duty's goroutine was not found.
	Frames []Frame `json:"frames,omitempty"`
	// Held is [exposedCrash] over the whole of every stack read, of which Frames is the top.
	Held bool `json:"held,omitempty"`
}

// Wedged keeps that this process ends because duty hangs, for the next start: every
// goroutine's stack as [runtime.Stack] prints it, read for the one that hangs. It is
// called as the process ends, so a disk that hangs too keeps no mark and delays nothing.
func (n *NextStart) Wedged(duty WedgedDuty, printed []byte) error {
	defer quietly("wedged")
	if n == nil {
		return nil
	}
	return n.keep(wedgeFile, wedgeOf(duty, printed))
}

func wedgeOf(duty WedgedDuty, printed []byte) wedgeMark {
	hung, held := hungFrames(dutyFunctions[duty], printed)
	_, frames := placeOfStack(hung)
	return wedgeMark{Duty: duty, Frames: frames, Held: held}
}

// heartbeatPass is what the seats' loop runs a pass in, and passStarts what the names of the
// functions begin with that it starts goroutines on: its renewals and the presence's claim. BY
// NAME, as [dutyFunctions] is, and held by internal/seat's TestAWedgedHeartbeatSaysWhereItHangs.
const heartbeatPass = modulePrefix + "internal/seat.(*Host).Heartbeat"

var passStarts = []string{heartbeatPass + ".", modulePrefix + "internal/seat.(*Host).renewAll."}

// hungFrames is the module's frames of where a duty hangs, and whether a report of it is held
// ([exposedCrash]): of the one goroutine that runs one of functions, or of the goroutines of
// its pass where that is what it waits for. NONE WHERE NONE OR SEVERAL RUN IT: a guessed place
// would send a maintainer to the wrong one.
//
// A HEARTBEAT WAITS FOR ITS RENEWALS, so its own stack reads the same whatever hangs in one.
// Where every goroutine of the pass that is left stands in one function, that is the place;
// where they stand in several, the pass that waits is.
func hungFrames(functions []string, printed []byte) (hung []panics.Frame, held bool) {
	runs := func(b stacks.Stack) bool {
		return slices.ContainsFunc(functions, func(fn string) bool { return slices.Contains(b.Functions, fn) })
	}
	var duty, pass []stacks.Stack
	for len(printed) > 0 {
		var one []byte
		one, printed, _ = bytes.Cut(printed, []byte("\n\n"))
		// A look at the bytes first: a node may hold a hundred thousand goroutines.
		if !slices.ContainsFunc(slices.Concat(functions, passStarts), func(fn string) bool {
			return bytes.Contains(one, []byte(fn))
		}) {
			continue
		}
		for _, stack := range stacks.Read(string(one)) {
			switch {
			case runs(stack):
				duty = append(duty, stack)
			case ofPass(stack):
				pass = append(pass, stack)
			}
		}
	}
	if len(duty) != 1 {
		return nil, false
	}
	hung, held = duty[0].Module, exposedCrash(duty[0].Module)
	if !awaitsPass(duty[0]) || !inOneFunction(pass) {
		return hung, held
	}
	return pass[0].Module, held || slices.ContainsFunc(pass, func(b stacks.Stack) bool { return exposedCrash(b.Module) })
}

// ofPass reports whether a goroutine is one a heartbeat's pass started, by what it runs. NOT BY
// WHO CREATED IT: a hook the loop runs may start goroutines of its own, which outlive the pass.
func ofPass(b stacks.Stack) bool {
	return slices.ContainsFunc(b.Functions, func(fn string) bool {
		return slices.ContainsFunc(passStarts, func(start string) bool { return strings.HasPrefix(fn, start) })
	})
}

// awaitsPass reports whether a goroutine stands in the pass's own wait for the goroutines it
// started, on a channel or a [sync.WaitGroup]: not on a lock, nor in a hook it called.
func awaitsPass(b stacks.Stack) bool {
	at := slices.Index(b.Functions, heartbeatPass)
	return at == 0 || at > 0 && b.Functions[at-1] == "sync.(*WaitGroup).Wait"
}

// inOneFunction reports whether every goroutine stands in one function of the module's, one
// that a report may name. By function and not by line, as a report's site is.
func inOneFunction(all []stacks.Stack) bool {
	var first Site
	for i, b := range all {
		if len(b.Module) == 0 {
			return false
		}
		site := LocationOf(b.Module[0].Function, b.Module[0].File).Site
		if i == 0 {
			first = site
		}
		if site == "" || site != first {
			return false
		}
	}
	return len(all) > 0
}

// leftWedge is what a process that ended itself left, held to its shape again: a file
// can be changed, and nothing in it reaches a report unchecked.
func (n *NextStart) leftWedge() (*Signal, error) {
	raw, err := n.taken(wedgeFile)
	if err != nil || raw == nil {
		return nil, err
	}
	mark, ok := wedgeIn(raw)
	if !ok {
		return nil, nil
	}
	signal := wedgeSignal(mark)
	return &signal, nil
}

// wedgeIn reads a kept wedge, false for one that does not decode or holds a value
// outside its closed shapes.
func wedgeIn(raw []byte) (wedgeMark, bool) {
	var mark wedgeMark
	if json.Unmarshal(raw, &mark) != nil || !slices.Contains(wedgedDuties, mark.Duty) || len(mark.Frames) > maxFrames {
		return wedgeMark{}, false
	}
	for _, f := range mark.Frames {
		if read, ok := FrameOf(modulePrefix+string(f.Function), string(f.File), f.Line); !ok || read != f {
			return wedgeMark{}, false
		}
	}
	return mark, true
}

// wedgeSignal is a wedge as a signal: the function on top of the hung goroutine as the
// site, and the class's own where none was found. HELD BY ITS FRAMES TOO, not only as it was
// written: the process that reads it may be a newer build, which knows more exposed code.
func wedgeSignal(mark wedgeMark) Signal {
	var at Location
	if len(mark.Frames) > 0 {
		at = Location{Site: mark.Frames[0].Function, File: mark.Frames[0].File}
	}
	return Signal{Class: ClassProcessWedged, Subject: string(at.Site), Kind: string(mark.Duty), Location: at,
		Frames: mark.Frames, Facts: map[FactKey]FactValue{FactDuty: enumFact(string(mark.Duty))},
		Held: mark.Held || slices.ContainsFunc(mark.Frames, func(f Frame) bool { return exposedSite(f.Function) })}
}
