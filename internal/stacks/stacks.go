// Package stacks reads the stacks that Go's runtime prints: every goroutine's of this process ([Every]), or a crash's.
// It is the one reader of that text, for what a crash was and where a node hung (internal/issuereport) and for what an
// engine's goroutines wait for (internal/selfprofile).
//
// NEVER AN ARGUMENT. The runtime prints each call's, and they are values. What leaves here is names, files and lines,
// and the runtime's own word for what a goroutine waits for.
//
// A LEAF: of the engine's it imports internal/panics alone, whose [panics.Frame] a frame is.
package stacks

import (
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/panics"
)

// Stack is one stack the runtime printed: the system stack, which a crash's output starts with, or a goroutine's.
type Stack struct {
	System bool
	// State is what the goroutine did or waited for, as the runtime says it: "running", "select" or
	// "sync.Mutex.Lock". Waited is how long it has, which the runtime tells in whole minutes and not at first.
	State  string
	Waited time.Duration
	// Functions are the frames' functions, innermost first, and Module this module's frames among them.
	Functions []string
	Module    []panics.Frame
}

// Running is the state of a goroutine that ran.
const Running = "running"

// maxFrames bounds the frames read of one stack, past the hundred that the runtime prints of an overflowing one.
const maxFrames = 512

// Read is the stacks in text, in its order. Whatever else is in it is passed over.
func Read(text string) []Stack {
	const system = "runtime stack:"
	var out []Stack
	var at *Stack     // The one that the lines are of, nil outside any.
	var module string // The function of this module's that the last line named, whose file the next one does.
	for line := range strings.Lines(text) {
		line = strings.TrimSuffix(line, "\n")
		of := module
		module = ""
		if line == system {
			out = append(out, Stack{System: true})
			at = &out[len(out)-1]
			continue
		}
		if state, waited, is := headerOf(line); is {
			out = append(out, Stack{State: state, Waited: waited})
			at = &out[len(out)-1]
			continue
		}
		switch {
		case line == "" || strings.HasPrefix(line, "created by "):
			at = nil
		case at == nil:
		case strings.HasPrefix(line, "\t"):
			if file, number, ok := fileOf(line); ok && of != "" {
				at.Module = append(at.Module, panics.Frame{Function: of, File: file, Line: number})
			}
		default:
			function, ok := functionOf(line)
			if !ok || len(at.Functions) >= maxFrames {
				continue
			}
			at.Functions = append(at.Functions, function)
			if strings.HasPrefix(function, panics.ModulePrefix) {
				module = function
			}
		}
	}
	return out
}

// headerOf reads the line a goroutine's stack starts with: what it did, and for how long.
func headerOf(line string) (state string, waited time.Duration, is bool) {
	rest, is := strings.CutPrefix(line, "goroutine ")
	if !is || !strings.HasSuffix(rest, ":") {
		return "", 0, false
	}
	// Its labels may follow the bracket, and what they hold isn't the runtime's.
	_, rest, _ = strings.Cut(rest, " [")
	rest, _, _ = strings.Cut(rest, "]")
	state, more, _ := strings.Cut(rest, ", ")
	for note := range strings.SplitSeq(more, ", ") {
		if minutes, told := strings.CutSuffix(note, " minutes"); told {
			if n, err := strconv.Atoi(minutes); err == nil {
				waited = time.Duration(n) * time.Minute
			}
		}
	}
	// What the collector was doing with it as it was printed is not what it does.
	return strings.TrimSuffix(state, " (scan)"), waited, true
}

// functionOf is a frame line's function, its arguments cut off: the runtime prints them in parentheses at the end.
func functionOf(line string) (string, bool) {
	if !strings.HasSuffix(line, ")") {
		return "", false
	}
	depth := 0
	for i := len(line) - 1; i >= 0; i-- {
		switch line[i] {
		case ')':
			depth++
		case '(':
			if depth--; depth == 0 {
				return line[:i], i > 0
			}
		}
	}
	return "", false
}

// fileOf is a frame's file and line, from the tab-led line under it.
func fileOf(line string) (string, int, bool) {
	location, _, _ := strings.Cut(strings.TrimPrefix(line, "\t"), " ")
	colon := strings.LastIndex(location, ":")
	if colon < 0 {
		return "", 0, false
	}
	number, err := strconv.Atoi(location[colon+1:])
	if err != nil || number < 1 {
		return "", 0, false
	}
	return location[:colon], number, true
}

// maxText bounds what [Every] reads: some hundred thousand goroutines' stacks.
const maxText = 64 << 20

// Every is every goroutine's stack, as the runtime prints them, but for those past the first 64 MiB. THE PROCESS STANDS
// STILL while they are read, some microseconds for each.
func Every() []byte {
	for size := 1 << 20; ; size *= 2 {
		buf := make([]byte, size)
		if n := runtime.Stack(buf, true); n < size || size >= maxText {
			return buf[:n]
		}
	}
}
