package engine

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE RECORD AND THE DROP NAME A MESSAGE THE SAME WAY: a turn records under
// the thread it read and the ids its block reported, and a retry is looked up
// under its own metadata. Differing by a byte, no drop would ever match a
// record: a guard that cannot fire, passing every test that stubs one side.
func TestTheWorkedThroughRecordAndTheDropAgreeOnAMessagesKey(t *testing.T) {
	t.Parallel()
	message := func(ts string) *events.Event {
		return events.New(types.ExternalNotification{
			NotificationSource: "slack", SourceEventType: "message",
			Metadata: map[string]string{
				notify.TransportField: "slack", "channel": "C9",
				"thread_ts": "root-post", "ts": ts,
			},
		}, events.TraceContext{})
	}
	waiting, trigger := message("post-1"), message("post-2")

	if got := triggerMessageOf([]*events.Event{trigger}); got != "post-2" {
		t.Fatalf("the trigger's message is %q, want its own ts", got)
	}
	recorded := workedThroughKeys(threadOf([]*events.Event{trigger}),
		[]prefetch.ShownMessage{{ID: "post-1"}}, nil)
	looked, edit, ok := chatKeyOf(waiting)
	if !ok || edit || len(recorded) != 1 || recorded[0] != looked {
		t.Fatalf("recorded %v, the retry looks up %q (edit=%v, ok=%v): the two do not agree",
			recorded, looked, edit, ok)
	}
	// AND A TOP-LEVEL MESSAGE HAS NO KEY: no thread block ever showed it to a
	// later turn, so nothing may drop it as answered there.
	toplevel := events.New(types.ExternalNotification{
		Metadata: map[string]string{notify.TransportField: "slack", "channel": "C9", "ts": "post-3"},
	}, events.TraceContext{})
	if _, _, ok := chatKeyOf(toplevel); ok {
		t.Fatal("a top-level message was given a worked-through key")
	}
}

// AN EDITED MESSAGE IS RECORDED AT THE VERSION THE BLOCK SHOWED, FOR WHOM THE
// TURN WORKED, and an edit's wake is looked up by that version alone. Bea's
// trigger, written for ada, showed bea's earlier message at edit e1: the mark
// drops e1's wake for ada and the post's redelivery, not a later edit e2's
// wake (words no turn saw) nor e1's wake for omar (owed a turn for omar). An
// unedited message is recorded by its id alone; an edit's wake with no
// trigger position has no key, so it runs.
//
// Mutation: key an edit's wake by the message's key; write no edit key; key
// the post's version for an unedited message; or leave the carrier or the
// version out of the edit key; and a row goes red.
func TestAMarkDropsOnlyTheEditItsTurnWasShownForTheSameWhom(t *testing.T) {
	t.Parallel()
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	omar := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "omar"}
	wake := func(id string, op chatlet.OpKind, trigger string, workingFor *types.WorkingFor) *events.Event {
		ev := events.New(types.ExternalNotification{
			NotificationSource: chatlet.Source, SourceEventType: string(op),
			Writer: notify.FirstPartyWriter(iam.ActorAgent, "bea", nil, workingFor),
			Metadata: map[string]string{
				notify.TransportField: chatlet.Source, notify.ChannelField: "room-1",
				notify.ThreadField: "msg-0", notify.MessageIDField: id,
			},
		}, events.TraceContext{})
		if trigger != "" {
			ev.Payload = map[string]any{notify.TriggerField: trigger}
		}
		return ev
	}
	at := func(seq uint64) string {
		return statelog.Position{Stream: "chat", Generation: 1, Seq: seq}.String()
	}
	e1, e2 := at(41), at(57)

	marked := workedThroughKeys(threadOf([]*events.Event{wake("msg-3", chatlet.OpPost, at(60), ada)}),
		[]prefetch.ShownMessage{{ID: "msg-1", Version: e1}, {ID: "msg-2"}}, ada)
	dropped := func(ev *events.Event) bool {
		key, _, ok := chatKeyOf(ev)
		return ok && slices.Contains(marked, key)
	}

	if key, edit, ok := chatKeyOf(wake("msg-1", chatlet.OpEdit, e1, ada)); !ok || !edit ||
		!slices.Contains(marked, key) {
		t.Errorf("the wake of edit e1, made for ada, is not dropped by the mark of a turn shown e1 "+
			"working for ada (key %q, edit %v, ok %v; the mark holds %v)", key, edit, ok, marked)
	}
	if !dropped(wake("msg-1", chatlet.OpPost, at(30), ada)) {
		t.Error("the redelivery of msg-1's post is not dropped: the turn answered the message")
	}
	if dropped(wake("msg-1", chatlet.OpEdit, e2, ada)) {
		t.Error("the wake of a later edit e2 is dropped by a mark of e1: no turn was shown its words")
	}
	if dropped(wake("msg-1", chatlet.OpEdit, e1, omar)) {
		t.Error("the wake of edit e1 made for omar is dropped by a turn that worked for ada: it is " +
			"owed a turn worked for omar, held to omar's apps")
	}
	if key, edit, ok := chatKeyOf(wake("msg-1", chatlet.OpEdit, "", ada)); ok || !edit {
		t.Errorf("an edit's wake with no trigger position has the key %q (edit %v, ok %v), want "+
			"none: nothing says which version it is, so it runs", key, edit, ok)
	}
	if !dropped(wake("msg-2", chatlet.OpPost, at(35), ada)) {
		t.Error("the redelivery of the unedited msg-2's post is not dropped")
	}
	if len(marked) != 3 {
		t.Errorf("the mark holds %d keys (%v), want three: msg-1's own and its version e1's, and "+
			"msg-2's own, since an unedited message names no version", len(marked), marked)
	}
}

// A MESSAGE A COMPLETED TURN WAS SHOWN STARTS NO TURN WHERE IT ASKS NOTHING,
// whoever wrote it, and one that asks the seat is owed its turn all the same. Any
// version shown stands for the message's post; an edit only for the version shown.
// One the block left out was shown to nobody.
//
// Mutations: leave out that it asks nothing, and a colleague's question is dropped;
// key an edit by its message alone, and words no turn saw are.
func TestAMessageATurnWasShownStartsNoTurnUnlessItAsks(t *testing.T) {
	t.Parallel()
	at := func(seq uint64) string {
		return statelog.Position{Stream: "chat", Generation: 1, Seq: seq}.String()
	}
	wake := func(id string, op chatlet.OpKind, trigger string, asks bool) *events.Event {
		ev := events.New(types.ExternalNotification{NotificationSource: chatlet.Source,
			SourceEventType: string(op), Addressed: asks, Metadata: map[string]string{
				notify.TransportField: chatlet.Source, notify.ChannelField: "room-1",
				notify.ThreadField: "msg-0", notify.MessageIDField: id}}, events.TraceContext{})
		ev.Payload = map[string]any{notify.TriggerField: trigger}
		return ev
	}
	shown := shownThroughKeys(threadOf([]*events.Event{wake("msg-9", chatlet.OpPost, at(60), true)}),
		[]prefetch.ShownMessage{{ID: "msg-1"}, {ID: "msg-2", Version: at(41)}}, nil)
	for name, c := range map[string]struct {
		ev   *events.Event
		runs bool
	}{
		"a remark it was shown":                 {wake("msg-1", chatlet.OpPost, at(30), false), false},
		"a question it was shown":               {wake("msg-1", chatlet.OpPost, at(30), true), true},
		"the post of a message shown as edited": {wake("msg-2", chatlet.OpPost, at(31), false), false},
		"the edit it was shown":                 {wake("msg-2", chatlet.OpEdit, at(41), false), false},
		"a later edit":                          {wake("msg-2", chatlet.OpEdit, at(57), false), true},
		"a remark the block left out":           {wake("msg-3", chatlet.OpPost, at(29), false), true},
	} {
		seat := newMarkedSeat()
		if err := seat.d.SeenThrough.Advance(t.Context(), "swe", notify.KeyOfAll([]*events.Event{c.ev}),
			statelog.Position{Stream: "chat", Generation: 1, Seq: 60}); err != nil {
			t.Fatal(err)
		}
		seat.d.recordWorked(t.Context(), "swe", Request{Handle: "swe"}, turn.Result{ShownThrough: shown})
		want := 0
		if c.runs {
			want = 1
		}
		if got := seat.drain(t, c.ev); got != want || len(seat.absorbed) != 1-want {
			t.Errorf("%s ran %d turns and absorbed %d, want %d turns", name, got, len(seat.absorbed), want)
		}
	}
}

// A MESSAGE THE TURN ANSWERED IS RECORDED ONCE. Each key is a write the delivery waits
// for, and the answered message's own drops its post already; an edit keeps the key of
// the version shown, since the answered one is only for whom the turn worked.
//
// Mutations: key every message shown, and a thread of the trigger's writer's own
// remarks costs twice its writes; key none answered, and the edit runs a turn for
// somebody else.
func TestAnAnsweredMessageIsRecordedOnce(t *testing.T) {
	t.Parallel()
	thread := notify.Thread{Backend: chatlet.Source, Channel: "room-1", Root: "msg-0"}
	answered := []prefetch.ShownMessage{{ID: "msg-1"}, {ID: "msg-2", Version: "v2"}}
	shown := append([]prefetch.ShownMessage{{ID: "msg-0"}}, answered...)
	want := []string{chatShownKey(chatlet.Source, "room-1", "msg-0", ""),
		chatShownKey(chatlet.Source, "room-1", "msg-2", "v2")}
	if got := shownThroughKeys(thread, shown, answered); !slices.Equal(got, want) {
		t.Errorf("the turn records %d keys for what it was shown, want msg-0's and msg-2's edit's alone", len(got))
	}
}

// THE THREAD BLOCK SAYS THAT THE TASK HAS THE MESSAGE ONLY WHERE IT DOES: one that its writer
// edited before the turn read the thread is shown as it stands now, with its files' names,
// beside the task's old words, whether it woke the turn alone or with a message before it.
//
// Mutation: hand the block no text of the trigger's, or an earlier message's, and an unedited
// message is said twice.
func TestAMessageEditedBeforeItsTurnReadTheThreadIsShownAsItStands(t *testing.T) {
	t.Parallel()
	was := "Please deploy the importer to production on Friday afternoon, after the export is done."
	is := "Please do NOT deploy anything on Friday: the export is broken, wait for me on Monday."
	const inTask = "which your task has"
	for name, tc := range map[string]struct {
		now     string
		files   []string
		earlier bool
		shown   bool
	}{
		"as it was":                      {now: was},
		"as it was, woken by two":        {now: was, earlier: true},
		"edited":                         {now: is, shown: true},
		"edited, woken by two":           {now: is, earlier: true, shown: true},
		"with a file the task lacks yet": {now: was, files: []string{"runbook.pdf"}, shown: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _ := spendingEngine(t)
			thread := []ask.ChatMessage{{ID: "1.0", By: "u-ana", Text: "The importer."},
				{ID: "1.1", By: "u-ana", Text: "Are you there?"}, {ID: "1.2", By: "u-ana", Text: tc.now, Files: tc.files}}
			e.notify.chats = []*connection.Chat{loungeChat(t, httpxtest.InProcess(t, http.NotFoundHandler()), saidInThread(thread...), false)}
			var evs []*events.Event
			said := func(id, text string) {
				delivery := loungeMessage(id, "u-ana", text)
				delivery["thread"] = "1.0"
				ev := loungeEvent(delivery)
				notify.Stamp(ev, "one", "one")
				evs = append(evs, ev)
			}
			if tc.earlier {
				said("1.1", "Are you there?")
			}
			said("1.2", was)
			req := Request{Handle: "swe", RunID: "run-1", Events: evs}
			if tc.earlier {
				merged, ok := mergePartition(e.notifyPrompts(), evs)
				if !ok {
					t.Fatal("the two messages are no one wake")
				}
				req.Trigger = []*events.Event{merged}
			}
			block := e.prefetchFor(t.Context(), e.Company(), req, was, e.askOf(req),
				provenance.NewBoundary(), "", nil, false, nil).ThreadContext
			if strings.Contains(block, tc.now) != tc.shown || strings.Contains(block, inTask) == tc.shown {
				t.Errorf("the block is %q; want the message's words in it %v", block, tc.shown)
			}
			for _, file := range tc.files {
				if !strings.Contains(block, file) {
					t.Errorf("the block is %q; want %s named", block, file)
				}
			}
		})
	}
}
