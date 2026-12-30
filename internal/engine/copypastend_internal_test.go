package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// WHAT A NODE GAVE UP COMES BACK TO NOBODY. The broker is restored from an older copy, a node that had read past it moves its
// rows aside, starts and gives up what the logs lost. It is healthy, and its snapshot from before the restore is a few
// seconds old. A node that has to join then, running or with its own rows moved aside, stands level afterwards, and every
// healthy node goes on taking writes.
//
// Mutation: have the donor offer that snapshot, and the joiner install one past the log's end.
func TestWhatANodeGaveUpReachesNoNodeThatJoins(t *testing.T) {
	n := beforeACopy(t)

	// The node reads on past the copy: a room, a title, and a tail that no start-up record reaches. Then its snapshot.
	first := n.node
	first.Store.SnapshotDir = filepath.Join(t.TempDir(), "elsewhere")
	e, back := bootNode(t, &first, n.cfg)
	waitUntil(t, 20*time.Second, "the node to admit seats", hydrated(t, e))
	ceo := chatlet.Actor{Handle: "ceo", Kind: chatlet.AuthorAgent, WrittenFor: types.ForTurn(nil)}
	room, err := e.native.Load().chat.CreateChannel(t.Context(), ceo, chatlet.NewChannel{Name: "given-up", Kind: chatlet.KindPublic})
	if err != nil {
		t.Fatal(err)
	}
	retitle(t, e, "op-before", "t-1", "GIVEN UP")
	s := e.core.Load().log
	for _, running := range s.running() {
		if barrierEncoder(running.domain) == nil {
			continue
		}
		for range 20 {
			barrierOn(t, running)
		}
		waitApplied(t, running)
	}
	donor := donatesTo(t, s, n.node.Store.SnapshotDirFor())
	var old statelog.Manifest
	waitUntil(t, 30*time.Second, "its snapshot", func() bool {
		s.publishPositions(t.Context())
		old, err = donor.Take(t.Context())
		return err == nil
	})
	stopNode(e, back)

	// The restore, one node that serves the logs as they are, and one that is its twin.
	n.brokerBack(t)
	n.together(t)
	joiner := n.aged
	joiner.Node.ID, joiner.Store.Path = "node-joiner", filepath.Join(t.TempDir(), "joiner", "crewlet.db")
	if err = os.CopyFS(filepath.Dir(joiner.Store.Path), os.DirFS(filepath.Dir(n.aged.Store.Path))); err != nil {
		t.Fatal(err)
	}
	a, _ := bootPresent(t, &n.aged, n.cfg)
	quietRetention(t, a)
	quietTheCollector(a)

	// The documented steps.
	n.drops(t, false)
	b, _ := bootPresent(t, &n.node, n.cfg)
	quietRetention(t, b)
	quietTheCollector(b)
	if held, have := newestSnapshot(b.core.Load().log.snapshotDir); !have || !held.TakenAt.Equal(old.TakenAt) {
		t.Fatalf("the premise: the node still holds its snapshot from before the restore, not %+v", held)
	}
	answeredBeside(t, []*Engine{a, b})
	servesEveryLog(t, "the node that gave up what the logs lost", b)

	standsLevel := func(what string, c *Engine) {
		t.Helper()
		servesEveryLog(t, "the joiner, "+what, c)
		if rows := countRows(t, c, `SELECT COUNT(*) FROM chat_channels WHERE id = ?`, room.Channel.ID); rows != 0 {
			t.Errorf("%s, the joiner holds the room that was given up", what)
		}
		if title := taskState(t, c, "t-1").title; title == "GIVEN UP" {
			t.Errorf("%s, the joiner holds the title that was given up", what)
		}
		publishAll(t, []*Engine{a, b, c})
		for _, healthy := range []*Engine{a, b} {
			title := what + " " + healthy.id
			if _, err := healthy.native.Load().writer.UpdateTask(t.Context(), "op-"+title, "t-1", "ENG", worklet.NoIfMatch,
				worklet.TaskPatch{Title: &title}, worklet.ChangeFields, nil); err != nil {
				t.Errorf("%s, %s takes no write: %v", what, healthy.id, err)
			}
		}
	}

	// A running node falls below the tracker's log.
	c, cback := bootPresent(t, &joiner, n.cfg)
	quietRetention(t, c)
	_, _, log, last := appendPastTheNode(t, c, cback.Queue.(*jetstream.Queue))
	waitApplied(t, a.core.Load().log.Domain(worklet.Domain{}.Name()))
	waitApplied(t, b.core.Load().log.Domain(worklet.Domain{}.Name()))
	if err = log.Purge(t.Context(), last); err != nil {
		t.Fatal(err)
	}
	cs := c.core.Load().log
	waitUntil(t, 90*time.Second, "the running node to join", func() bool {
		cs.rejoinMu.Lock()
		cs.rejoinAfter = time.Time{} // it asks the fleet at each beat
		joining := cs.rejoining
		cs.rejoinMu.Unlock()
		if !joining && adoptions(t, cback) > 0 {
			return true
		}
		cs.publishPositions(t.Context())
		return false
	})
	standsLevel("having joined", c)

	// Its rows moved aside, as a refusal of its peers says, and started again.
	leaves(t, cback, joiner.Node.ID)
	stopNode(c, cback)
	(&lostRead{node: joiner}).drops(t, false)
	c, _ = bootPresent(t, &joiner, n.cfg)
	quietRetention(t, c)
	standsLevel("started without its rows", c)
}
