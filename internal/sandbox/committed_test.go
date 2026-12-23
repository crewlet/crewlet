package sandbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/events/types"
)

// A RUN'S LOG KEEPS WHAT ITS CALLS COMMITTED, each kind once, after the bound
// has dropped the call that committed it, and across the wire.
//
// Mutation: stop appendCall folding a call's kinds into the log, and the
// dropped call's kind is lost.
func TestARunsLogKeepsWhatItsCallsCommitted(t *testing.T) {
	t.Parallel()
	var log BridgeLog
	// PAST THE HEAD the bound keeps ([appendBounded]), so the committing
	// calls are among the ones it drops.
	head := MaxBridgeCalls/2 + 10
	for i := 1; i <= head; i++ {
		log.appendCall(BridgeCall{Name: fmt.Sprintf("read%03d", i), Seq: i})
	}
	log.appendCall(BridgeCall{Name: "create_work_item", Seq: head + 1, Committed: []string{"item"}})
	log.appendCall(BridgeCall{Name: "comment_on_work_item", Seq: head + 2,
		Committed: []string{"comment", "item"}})
	for i := head + 3; i <= MaxBridgeCalls+head+60; i++ {
		log.appendCall(BridgeCall{Name: fmt.Sprintf("read%03d", i), Seq: i})
	}
	if slices.ContainsFunc(log.Calls, func(c BridgeCall) bool { return c.Name == "create_work_item" }) {
		t.Fatal("the bound kept the committing call, so this case proves nothing about a dropped one")
	}
	if got := log.Changes(); !slices.Equal(got, []string{"item", "comment"}) {
		t.Errorf("changes = %v, want the item and the comment, each once", got)
	}

	raw, err := json.Marshal(log)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var read BridgeLog
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := read.Changes(); !slices.Equal(got, []string{"item", "comment"}) {
		t.Errorf("read back, changes = %v", got)
	}
}

// A CALL AN OLDER BUILD'S STORE APPENDED carries its kinds on the call alone,
// and the log's reader still counts them.
func TestALogReadsTheKindsItsListedCallsCarry(t *testing.T) {
	t.Parallel()
	log := BridgeLog{Calls: []BridgeCall{{Name: "post_message", Committed: []string{"chat"}}, {Name: "get_page"}}}
	if got := log.Changes(); !slices.Equal(got, []string{"chat"}) {
		t.Errorf("changes = %v, want the chat post's", got)
	}
	if got := (BridgeLog{}).Changes(); len(got) != 0 {
		t.Errorf("an empty log committed %v", got)
	}
}

// THE ITEMS A RUN'S CALLS WROTE ARE READ OFF ITS LOG AS FAR AS IT NAMES THEM
// WHOLE, and more says there was another, or may have been: a record refused for
// room, or an item whose append kept its record alone, as an older build's does.
//
// Mutation: count no records beside the whole item, and a log that lost one
// reads as a turn that wrote exactly one.
func TestTheItemsARunsCallsWroteAreReadOffItsLog(t *testing.T) {
	t.Parallel()
	one := types.WorkItem{Backend: types.WorkWorklet, ID: "task-1", Key: "ENG-1", Project: "ENG"}
	two := types.ItemWritten(types.WorkItem{Backend: types.WorkWorklet, ID: "task-2"})
	thread := types.ConversationWritten("chatlet:room-1:msg-0")
	for name, tc := range map[string]struct {
		log   BridgeLog
		items []types.WorkItem
		more  bool
	}{
		"nothing": {},
		"words":   {log: BridgeLog{Wrote: []types.WrittenRecord{thread}}},
		"one item": {log: BridgeLog{Wrote: []types.WrittenRecord{thread, types.ItemWritten(one)}, WroteItem: &one},
			items: []types.WorkItem{one}},
		"two items": {log: BridgeLog{Wrote: []types.WrittenRecord{types.ItemWritten(one), two}, WroteItem: &one},
			items: []types.WorkItem{one}, more: true},
		"one item by its record alone": {log: BridgeLog{Wrote: []types.WrittenRecord{two}}, more: true},
		"one item past a full set": {log: BridgeLog{Wrote: []types.WrittenRecord{types.ItemWritten(one)},
			WroteItem: &one, WroteMore: true}, items: []types.WorkItem{one}, more: true},
	} {
		if items, more := tc.log.WrittenItems(); !slices.Equal(items, tc.items) || more != tc.more {
			t.Errorf("%s: the log reads as writing %+v (more %v), want %+v (more %v)", name, items, more,
				tc.items, tc.more)
		}
	}
}
