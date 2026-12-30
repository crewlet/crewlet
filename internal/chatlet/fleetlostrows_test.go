package chatlet_test

import (
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/statelog"
)

// onlyOneReadRoom3 is a node that alone had read room 3, on a log restored to 2 that b has written past 3 since: the log
// ends past a's checkpoint again and holds another record there, and a's next beat is still to come.
func onlyOneReadRoom3(t *testing.T) (*fleetWorld, *fleetNode) {
	t.Helper()
	w := newFleetWorld(t, "a", "b")
	a, b := w.nodes[0], w.nodes[1]
	a.opensRoom(1)
	a.opensRoom(2)
	b.sync()
	a.opensRoom(3)
	a.sync()
	w.restored(2)
	b.build()
	b.opensRoom(4)
	b.opensRoom(5)
	if at := a.stands().seq; at != 3 || len(w.log.recs) != 4 {
		w.fails("a stands at %d on a log that ends at %d, want 3 and 4", at, len(w.log.recs))
	}
	return w, a
}

// chats is the company's chat as n serves it.
func (n *fleetNode) chats() *chatlet.Store {
	n.w.t.Helper()
	s, err := chatlet.NewStore(chatlet.Options{Publisher: n.pub, DB: n.estate.Reader(), Roster: suiteRoster{}})
	n.w.must(err)
	return s
}

// NOTHING THAT EXPECTS NONE BEFORE IT IS WRITTEN FROM ROWS A RESTORED LOG LOST, between the restore and the next beat.
// It would land after b's records, decided from what nobody else has: b can't apply a topic of the lost room 3 at all.
//
// Mutation: ask the log for its ends alone.
func TestNothingIsWrittenFromRowsARestoredLogLost(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]func(*fleetWorld, *fleetNode) error{
		"an eviction": func(w *fleetWorld, a *fleetNode) error {
			_, err := a.gates("c", false, w.op())
			return err
		},
		"a topic for the lost room": func(w *fleetWorld, a *fleetNode) error {
			topic := "what a restore took"
			_, err := a.chats().PatchChannel(w.t.Context(), chatlet.Actor{Handle: "suite", Kind: chatlet.AuthorHuman},
				"00000000-0000-7000-8000-000000000003", chatlet.ChannelPatch{Topic: &topic}, chatlet.ChannelAuthority{})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, a := onlyOneReadRoom3(t)
			err := write(w, a)
			var refused *statelog.Unavailable
			if !errors.As(err, &refused) || refused.Reason != statelog.ReasonWrongStream || !errors.Is(err, statelog.ErrLogDiverged) {
				w.fails("a's write = %v, want it refused %s over the record at its checkpoint", err, statelog.ReasonWrongStream)
			}
			if len(w.log.recs) != 4 {
				w.fails("the log ends at %d, want 4: a's write landed on it", len(w.log.recs))
			}
		})
	}
}

// NOR ONE THAT WOULD TAKE THE OTHER HISTORY'S RECORD FOR ITS EXPECTATION. The last record of the subject stands at or below a's
// checkpoint, where a's rows would have it if the log were theirs, so the broker takes the write: it would go over b's work,
// and nobody is told.
//
// Mutation: expect the record that the checkpoint covers without asking the log.
func TestNoWriteGoesOverWhatTheOtherHistoryWrote(t *testing.T) {
	t.Parallel()
	const room1 = "00000000-0000-7000-8000-000000000001"
	suite := chatlet.Actor{Handle: "suite", Kind: chatlet.AuthorHuman}
	for name, write := range map[string]func(w *fleetWorld, n *fleetNode) error{
		"a topic": func(w *fleetWorld, n *fleetNode) error {
			topic := "as " + n.id + " has it"
			_, err := n.chats().PatchChannel(w.t.Context(), suite, room1, chatlet.ChannelPatch{Topic: &topic}, chatlet.ChannelAuthority{})
			return err
		},
		"a room's name": func(w *fleetWorld, n *fleetNode) error {
			_, err := n.chats().CreateChannel(w.t.Context(), suite, chatlet.NewChannel{Name: "planning", Kind: chatlet.KindPublic})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newFleetWorld(t, "a", "b")
			a, b := w.nodes[0], w.nodes[1]
			a.opensRoom(1)
			a.opensRoom(2)
			b.sync()
			a.opensRoom(3)
			a.opensRoom(4)
			a.sync()
			w.restored(2)
			b.build()
			w.must(write(w, b)) // at 3
			b.opensRoom(5)
			b.opensRoom(6)
			ends := len(w.log.recs)
			if at := a.stands().seq; at != 4 || ends != 5 {
				w.fails("a stands at %d on a log that ends at %d, want 4 and 5", at, ends)
			}
			err := write(w, a)
			var refused *statelog.Unavailable
			if !errors.As(err, &refused) || refused.Reason != statelog.ReasonWrongStream || !errors.Is(err, statelog.ErrLogDiverged) {
				w.fails("a's write = %v, want it refused %s over the record at its checkpoint", err, statelog.ReasonWrongStream)
			}
			if len(w.log.recs) != ends {
				w.fails("the log ends at %d, want %d: a's write landed on it", len(w.log.recs), ends)
			}
		})
	}
}
