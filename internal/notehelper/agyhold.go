package main

import (
	"context"
	"slices"
)

// agyWatch reads what an Antigravity CLI run's main agent left at work as it rests: its
// commands and its sub-agents ([agyBrain]), never a job it set, which no run is held open
// for. THE TRANSCRIPT HAS A STEP ONLY ONCE THE AGENT DOES, and an agent resting in its
// Stop hook is handed nothing, so what waits for it is read off its message files
// ([agyMessage]). Nothing starts while the agent rests, so a Stop saying the agent is
// fully idle has nothing at work whatever the transcript says.
type agyWatch struct {
	brain *agyBrain
	root  string
	idle  bool
	// unread is why the run's conversations cannot be read, nil where they can.
	unread error
}

// newAgyWatch is the watch of the Stop in, of the run whose hooks keep f.state.
func newAgyWatch(in agyHookInput, f flags) *agyWatch {
	w := &agyWatch{root: in.Conversation, idle: in.FullyIdle || in.Transcript == ""}
	if !w.idle {
		w.brain, w.unread = openAgyBrain(agyBrainOf(in.Transcript), agyState(f.state))
	}
	return w
}

// look is [hookLook] over the run's conversations: a piece whose end waits for the agent
// has ended, the agent told nothing of it while its hook holds.
func (w *agyWatch) look(context.Context) ([]heldWork, error) {
	work, _, err := w.read()
	return work, err
}

// asked is the look of an ask, over once a message waits that Antigravity CLI opens a
// turn on as the hook returns ([errHookLets]).
func (w *agyWatch) asked(context.Context) ([]heldWork, error) {
	work, opens, err := w.read()
	if err == nil && opens {
		return nil, errHookLets
	}
	return work, err
}

// read is what the agent left at work, and whether a message waits that Antigravity CLI
// opens a turn on.
func (w *agyWatch) read() (work []heldWork, opens bool, err error) {
	work = []heldWork{}
	if w.idle || w.unread != nil {
		return work, false, w.unread
	}
	conv := w.brain.conversation(w.root)
	if err = conv.read(); err != nil {
		return nil, false, err
	}
	waiting, err := conv.kept.waiting()
	if err != nil {
		return nil, false, err
	}
	for _, t := range conv.running() {
		if t.works() {
			work = append(work, heldWork{ID: t.id, Kind: "shell", Name: holdName(t.name), untold: t.over(waiting)})
		}
	}
	children, err := conv.kept.children()
	if err != nil {
		return nil, false, err
	}
	for _, c := range children {
		at, err := w.brain.works(c)
		if err != nil {
			return nil, false, err
		}
		untold := !at && slices.ContainsFunc(waiting, c.tells)
		if at || untold {
			work = append(work, heldWork{ID: c.id, Kind: "subagent", Name: c.name, untold: untold})
		}
	}
	return work, agyOpens(waiting), nil
}
