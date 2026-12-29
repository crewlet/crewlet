package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// WHEN A RUN OF ANTIGRAVITY CLI IS OVER, which agy never says: it waits for a command
// left running, a server for ever, and for a job its agent set, and a run whose turn
// failed it neither goes on from nor leaves (measured on 1.5.30 and 1.6.4). So the run's
// script asks each second while it runs (internal/sandbox/executor's overWatch), and
// ends it.

// agyLeft is what a run's stop found as it ended the run ([agyState.left]): the failure
// its main agent had come to rest on, or its cap's words, "" for none; its agents'
// commands still running; and the jobs they set that were still to come. TAKEN BEFORE AGY
// IS INTERRUPTED: 1.6.4 cancels both as it goes, and says so where their ends are read.
type agyLeft struct {
	Error     string     `json:"error,omitempty"`
	Shells    []agyShell `json:"shells,omitempty"`
	Scheduled []string   `json:"scheduled,omitempty"`
}

// agyShell is a command left running.
type agyShell struct {
	ID      string `json:"id"`
	Command string `json:"command"`
}

// runAgyOver reports whether the run whose hooks keep -state is over, its conversations
// in -dir: exit 0 where it is, 3 where it goes on, and 1 where that could not be told.
// -ended is the file the engine's end is marked in, -shells the number of commands agy
// runs, and -take has the run's end taken, for the stop that follows to be the last
// thing to reach agy.
func runAgyOver(_ context.Context, f flags, _ io.Reader, _, stderr io.Writer, _ func(string) string) int {
	if f.state == "" || f.dir == "" {
		fmt.Fprintln(stderr, "notehelper: agy-over takes -state, the run's state directory, and -dir, Antigravity CLI's conversations")
		return exitUsage
	}
	told, err := os.Stat(f.ended)
	over, err := agyState(f.state).over(f.dir, err == nil && told.Size() > 0, f.shells, f.take)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "notehelper: whether the run is over could not be told: %v\n", err)
		return exitError
	case over:
		return exitDone
	}
	return exitNothing
}

// over reports whether the run is over: its hooks said so ([agyState.stop]), or its main
// agent rests and either the engine ended the run (told), its last turn failed, or none
// but commands and jobs of its own are left. NEVER WHILE THE AGENT HAS SOMETHING TO COME:
// a sub-agent at work, or a message agy opens a turn on. A command is left only while a
// process of one is there, shells being the commands agy runs: one that ended by itself is
// the agent's to read of. With nothing left agy leaves by itself.
//
// Where take says so the run's end is taken: what is left is kept, and the main agent's
// rest is, where it had not gone on meanwhile ([agyFiring.asks]).
func (s agyState) over(brain string, told bool, shells int, take bool) (bool, error) {
	stop := s.ended()
	var rest agyRest
	if !readAgyFile(s.rest(), &rest) && stop.Why == "" {
		return false, nil
	}
	rest.Conversation = cmp.Or(rest.Conversation, stop.Main)
	var stands agyStanding
	b, err := openAgyBrain(brain, s)
	if err == nil {
		stands, err = b.stands(rest)
	}
	switch {
	case stop.Why != "" || told || rest.Ended == agyTurnFailed: // whatever is left, or could not be read
	case err != nil || !stands.over(shells):
		return false, err
	}
	if !take {
		return true, nil
	}
	if stop.Why == "" {
		if err = os.Rename(s.rest(), s.ending()); errors.Is(err, os.ErrNotExist) {
			return false, nil // the main agent asks
		}
	}
	if stands.Error = rest.failed(); stop.Why == agyStopCap {
		stands.Error = agyCapWords
	}
	raw, err := json.Marshal(stands.agyLeft)
	if err == nil {
		err = writeAtomic(s.left(), raw)
	}
	return true, err
}

// agyStanding is what a run's agents left as its main one came to rest, how many of the
// Shells are daemons, how many jobs agy waits for, and whether something is still to come
// to the main agent.
type agyStanding struct {
	agyLeft
	daemons, jobs int
	coming        bool
}

// over reports whether what is left is commands and jobs alone, shells being the commands
// agy runs.
func (a agyStanding) over(shells int) bool {
	if a.coming {
		return false
	}
	if len(a.Shells) > a.daemons {
		return shells > a.daemons
	}
	return a.jobs > 0
}

// stands is what the run's agents left, its main one at rest, whose sub-agents end with it.
func (b *agyBrain) stands(rest agyRest) (a agyStanding, err error) {
	if rest.Conversation == "" {
		return a, nil
	}
	conv := b.conversation(rest.Conversation)
	waiting, err := a.adds(conv, rest.Idle)
	if err != nil {
		return a, err
	}
	if a.coming = agyOpens(waiting); !a.coming {
		if a.coming, err = b.anyWorks(conv.kept, map[string]bool{}); err != nil {
			return a, err
		}
	}
	_, err = b.each(conv.kept, func(c agyChild) (bool, error) {
		_, unread := a.adds(b.conversation(c.id), rest.Idle)
		return false, unread
	})
	return a, err
}

// adds takes in what conv's agent left, and is what waits for that agent. IDLE, agy waits
// for nothing more of the run's, and daemons are left alone, whatever a transcript shows.
func (a *agyStanding) adds(conv *agyConversation, idle bool) (waiting []agyMessage, err error) {
	if err = conv.read(); err != nil {
		return nil, err
	}
	if waiting, err = conv.kept.waiting(); err != nil {
		return nil, err
	}
	for _, t := range conv.running() {
		switch {
		case t.over(waiting) || idle && !t.daemon:
		case t.kind != agyCommand:
			a.Scheduled = append(a.Scheduled, t.name)
			if !t.daemon {
				a.jobs++
			}
		default:
			a.Shells = append(a.Shells, agyShell{ID: t.id, Command: t.name})
			if t.daemon {
				a.daemons++
			}
		}
	}
	return waiting, nil
}

// failed is the failure the main agent came to rest on, "" for none: its Stop's own or,
// of a turn a hook ended, the hook's words, which the transcript alone has (measured on
// 1.5.30). One refused on [overWords] is none: how its agent did before stands.
func (r agyRest) failed() string {
	if r.Ended != agyHookEnded {
		return r.Error
	}
	var last agyLine
	if json.Unmarshal([]byte(lastLine(r.Transcript)), &last) != nil || last.Type != agyRefusal || last.Error == overWords {
		return ""
	}
	return last.Error
}
