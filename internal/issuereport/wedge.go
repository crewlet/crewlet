package issuereport

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/panics"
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
	// Held is [exposedCrash] over the whole stack, of which Frames is the top.
	Held bool `json:"held,omitempty"`
}

// Wedged keeps that this process ends because duty hangs, for the next start: every
// goroutine's stack as [runtime.Stack] prints it, read for the one that hangs. It is
// called as the process ends, so a disk that hangs too keeps no mark and delays nothing.
func (n *NextStart) Wedged(duty WedgedDuty, stacks []byte) error {
	defer quietly("wedged")
	if n == nil {
		return nil
	}
	return n.keep(wedgeFile, wedgeOf(duty, stacks))
}

func wedgeOf(duty WedgedDuty, stacks []byte) wedgeMark {
	hung := hungFrames(dutyFunctions[duty], stacks)
	_, frames := placeOfStack(hung)
	return wedgeMark{Duty: duty, Frames: frames, Held: exposedCrash(hung)}
}

// hungFrames is the module's frames of the one goroutine that runs one of functions.
// NONE WHERE NONE OR SEVERAL DO: a guessed place would send a maintainer to the wrong one.
func hungFrames(functions []string, stacks []byte) []panics.Frame {
	var hung []panics.Frame
	found := 0
	for len(stacks) > 0 {
		var one []byte
		one, stacks, _ = bytes.Cut(stacks, []byte("\n\n"))
		// A look at the bytes first: a node may hold a hundred thousand goroutines.
		if !slices.ContainsFunc(functions, func(fn string) bool { return bytes.Contains(one, []byte(fn+"(")) }) {
			continue
		}
		for _, block := range traceBlocks(strings.Split(string(one), "\n")) {
			if slices.ContainsFunc(functions, func(fn string) bool { return slices.Contains(block.functions, fn) }) {
				hung = block.module
				found++
			}
		}
	}
	if found != 1 {
		return nil
	}
	return hung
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
// site, and the class's own where none was found.
func wedgeSignal(mark wedgeMark) Signal {
	var at Location
	if len(mark.Frames) > 0 {
		at = Location{Site: mark.Frames[0].Function, File: mark.Frames[0].File}
	}
	return Signal{Class: ClassProcessWedged, Subject: string(at.Site), Kind: string(mark.Duty), Location: at,
		Frames: mark.Frames, Facts: map[FactKey]FactValue{FactDuty: enumFact(string(mark.Duty))}, Held: mark.Held}
}
