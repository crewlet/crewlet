package statelog

import (
	"fmt"
	"strings"
	"time"
)

// A NODE THAT SHOULD RUN AND DOESN'T CAN'T SAY SO ITSELF, as it does whatever else is wrong with
// it. So every other data node judges it, from what the company's stores keep of it and never from
// what it saw itself: how long nothing has come from the node, and how its last starts went.
//
// TWO KINDS, and a node is under one of them at a time, since each asks for something else. What
// nothing comes from is looked for on its machine. What goes on trying to start says itself, in
// its log and on the record of the nodes away, what is wrong.

const (
	// NodeGoneGrace is how long nothing may have come from a node that should run before
	// somebody has to look for it: ten minutes, as long as a node that was told to restart
	// is given to come back (internal/engine's returnWithin, held to it by a test there). An
	// update, a restart and a reboot of the machine are over inside it.
	NodeGoneGrace = 10 * time.Minute

	// NodeStartTries is how many starts of a node's engine may fail in a row: six, with which
	// the waits between them (internal/engineparent: ten seconds, doubling) have come to the
	// five minutes they stay at, the first a little over five minutes ago. What passes by itself,
	// a broker that was away or a file somebody was still editing, has passed by then. Held to
	// that schedule by a test (internal/engineparent).
	NodeStartTries = 6

	// NodeRemovalGrace is how long a node's removal may wait for something before somebody has to see to it: half an
	// hour, as long as a setting of the fleet may ([FleetSettingAlarmAfter]). What it waits for is most often another
	// server that restarts, which is back long before.
	NodeRemovalGrace = FleetSettingAlarmAfter
)

// NodeCondition is what the company's stores say of one node that should run and whose engine
// doesn't: one that a log still counts, or that went to come back.
type NodeCondition struct {
	// Node is its id.
	Node string

	// Silent is how long nothing has come from it, at the least, and Heard when something last
	// did, each by the clock of the store that keeps it: Heard is shown and never judged.
	Silent time.Duration
	Heard  time.Time

	// Listened is for how long another node was heard, up to the last that anybody was: a
	// silence says nothing of this one but beside that.
	Listened time.Duration

	// Logs is how many of the company's logs still keep every change it hasn't applied.
	Logs int

	// Since is when it was told to start again (Told) or did so of itself, after a crash say,
	// and zero for one that hasn't begun to: it went at work.
	Since time.Time
	Told  bool

	// Tries is how many of its starts have failed in a row, and FailedSince when the first of
	// them did.
	Tries       int
	FailedSince time.Time

	// Trying is how long its engine has been starting, all its starts since it last ran
	// together, and StartWithin how long that may take: the rejoin window, zero where nobody
	// says.
	Trying, StartWithin time.Duration
}

// gone reports whether nothing has come from it for longer than whatever ends by itself.
func (n NodeCondition) gone() bool { return n.Silent >= NodeGoneGrace }

// unheard reports whether it may only seem to be gone: nobody was heard for as long as that takes to
// say, as where the whole company was down. It raises no alarm then and ends none ([Unjudged]), so
// whoever comes back with the others has the grace again.
func (n NodeCondition) unheard() bool { return n.gone() && n.Listened < NodeGoneGrace }

// failing reports whether it goes on trying to start, past the tries or the time in which one that
// comes to work by itself does.
func (n NodeCondition) failing() bool {
	return !n.gone() && (n.Tries >= NodeStartTries || n.StartWithin > 0 && n.Trying >= n.StartWithin)
}

// goneSaid is a gone node in the alarm's sentence.
func (n NodeCondition) goneSaid() string {
	since := " since " + n.Heard.UTC().Format(time.RFC3339)
	said := []string{"nothing has come from " + n.Node + since}
	if n.Told {
		said[0] = fmt.Sprintf("%s was told to start again at %s and isn't back: nothing has come from it%s",
			n.Node, n.Since.UTC().Format(time.RFC3339), since)
	}
	switch {
	case n.Tries == 1:
		said = append(said, "its last start failed")
	case n.Tries > 1:
		said = append(said, fmt.Sprintf("its last %d starts failed", n.Tries))
	}
	switch {
	case n.Logs == 1:
		said = append(said, "one of the company's logs still keeps every change it hasn't applied")
	case n.Logs > 1:
		said = append(said, fmt.Sprintf("%d of the company's logs still keep every change it hasn't applied", n.Logs))
	}
	return strings.Join(said, "; ")
}

// failingSaid is a node whose engine can't start in the alarm's sentence, and since when it can't.
func (n NodeCondition) failingSaid() (string, time.Time) {
	if n.Tries >= NodeStartTries {
		return fmt.Sprintf("%s's engine has failed to start %d times in a row since %s", n.Node, n.Tries,
			n.FailedSince.UTC().Format(time.RFC3339)), n.FailedSince
	}
	return fmt.Sprintf("%s's engine has been starting for %s, and the rejoin window is %s", n.Node,
		spoken(n.Trying), spoken(n.StartWithin)), n.Since
}

// NodeRemovalCondition is what the fleet's record says of one node that somebody removed, or took back where Returns.
type NodeRemovalCondition struct {
	// Node is its id.
	Node    string
	Returns bool

	// Waits is what somebody has to see to first, and For how long it has been that, at the least. Since is when it
	// began to, shown and never judged.
	Waits string
	For   time.Duration
	Since time.Time
}

// waits reports whether it has waited for longer than what ends by itself.
func (n NodeRemovalCondition) waits() bool { return n.Waits != "" && n.For >= NodeRemovalGrace }

// said is it in the alarm's sentence.
func (n NodeRemovalCondition) said() string {
	if n.Returns {
		return fmt.Sprintf("%s was taken back, and has come no further for %s: %s", n.Node, spoken(n.For), n.Waits)
	}
	return fmt.Sprintf("%s was removed, and that has come no further for %s: %s", n.Node, spoken(n.For), n.Waits)
}
