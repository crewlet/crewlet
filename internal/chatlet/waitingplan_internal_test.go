package chatlet

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// WHAT WAITS IS READ BY SEEK: one room's newest messages off its transcript's
// index, and each place's message by its id. A person's badges run the first
// for every room of theirs on every live frame, so a walk of either table is a
// cost that grows with the company's whole history. NEVER ANALYZEd, because no
// node is.
func TestWhatWaitsIsReadBySeek(t *testing.T) {
	t.Parallel()
	node, db := storetest.OpenEstate(t, filepath.Join(t.TempDir(), "node.db"),
		store.Options{}, 1)
	t.Cleanup(func() {
		if err := node.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})
	for _, c := range []struct {
		name, statement string
		seeks           []string
	}{
		{"one room's newest messages", roomWaitingStatement, []string{"chat_messages_channel_idx"}},
		{"the message each place says", waitingMessagesStatement(MaxWaitingPlaces), []string{
			"sqlite_autoindex_chat_messages_1", "sqlite_autoindex_chat_channels_1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := make([]any, strings.Count(c.statement, "?"))
			for i := range args {
				args[i] = 1
			}
			plan := storetest.Plan(t, db, c.statement, args)
			if line, ok := storetest.Decorrelated(plan); ok {
				t.Errorf("the planner reads a whole table for it: %s", line)
			}
			for _, index := range c.seeks {
				if !storetest.Seeks(plan, index) {
					t.Errorf("the plan does not seek %s:\n\t%s", index, strings.Join(plan, "\n\t"))
				}
			}
			for _, table := range []string{"chat_messages", "chat_channels", "chat_mentions"} {
				if storetest.ScansHeap(plan, table) {
					t.Errorf("the plan walks %s:\n\t%s", table, strings.Join(plan, "\n\t"))
				}
			}
		})
	}
}
