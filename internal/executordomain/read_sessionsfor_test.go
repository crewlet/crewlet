package executordomain_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/statelog"
)

// keptFor is a session that ana keeps, as a meet's ask weighs it.
type keptFor struct {
	name, conversation string
	item, ask          string
	worked             executorkeep.WorkedFor
	emails             executorkeep.EmailHeld
	// runs says that its turn has not ended, and nothing that it kept no session.
	runs, nothing bool
}

// keeps records each of all in turn, the earliest first, and answers its name by its turn.
func (n *writeNode) keeps(all ...keptFor) map[string]string {
	n.t.Helper()
	names := map[string]string{}
	for _, k := range all {
		turn := newTurnID()
		names[turn] = k.name
		if !k.nothing {
			c := newCaptureOf("ana", k.conversation, turn, 1, 1<<10, 64<<20)
			c.ReadThrough, c.Emails = n.waiter.Reached(), k.emails
			n.recorded(c)
		}
		if k.runs {
			continue
		}
		if _, err := n.writer.End(n.t.Context(), engineCall(), executordomain.NewEnd{Handle: "ana", Turn: turn,
			ConversationKey: k.conversation, WorkedFor: &k.worked, Emails: k.emails, WorkItem: k.item, Ask: k.ask,
			Ending: executorkeep.Ending{Outcome: executorkeep.OutcomeCompleted}}); err != nil {
			n.t.Fatalf("end %s: %v", k.name, err)
		}
	}
	return names
}

// A MEET IS OFFERED THE SESSIONS THAT ONE OF ITS TURNS WOULD GO ON WITH, AND ONLY THOSE THE CALLER CAN BE TOLD SOMETHING
// OF. In its own conversation it is what any turn goes on with there, whosever words came with it; in another only what
// its work may have, and nothing in an email's. Told is the session's item, or what was asked, and that to a run for the
// very same person alone and never of a session that holds an email. The latest begun is first.
//
// Mutations, each red: bound the meet's own conversation as any other, or no other; offer one in an email's conversation
// elsewhere; one of which nothing can be told, or whose ask is somebody else's; or take the item for no bound.
func TestAMeetIsOfferedTheSessionsThatItMayBeAbout(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	stale := statelog.Freshness{Level: statelog.ReadStale}
	cto := executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "cto"}
	forBob := executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "cto", WordsOf: bobsThread}
	names := n.keeps(
		keptFor{name: "on 1", conversation: "chat:1", item: "worklet:task/1", worked: cto},
		keptFor{name: "on 2", conversation: "chat:2", item: "worklet:task/2", worked: cto},
		keptFor{name: "asked", conversation: "chat:3", ask: "the figures", worked: cto},
		keptFor{name: "its own", conversation: "chat:4", ask: "the week's review", worked: executorkeep.WorkedFor{Kind: executorkeep.WorkedForOwn}},
		keptFor{name: "nothing said", conversation: "chat:5", worked: cto},
		keptFor{name: "asked, with an email", conversation: "chat:6", ask: "what bob wrote", worked: cto, emails: executorkeep.EmailWritten},
		keptFor{name: "for bob", conversation: "chat:7", item: "worklet:task/1", worked: forBob},
		keptFor{name: "in carol's", conversation: carolsThread, item: "worklet:task/1", worked: cto, emails: carolsThread},
		keptFor{name: "at work", conversation: "chat:8", item: "worklet:task/1", runs: true},
		keptFor{name: "kept none", conversation: "chat:9", item: "worklet:task/1", worked: cto, nothing: true},
	)
	clean := executordomain.HeadSight{Emails: allEmails, CameWith: executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat}}
	for _, tc := range []struct {
		name string
		own  string
		item string
		by   executorkeep.WorkedFor
		want []string
	}{
		{name: "for the cto", own: "chat:m", by: cto, want: []string{"asked", "on 2", "on 1"}},
		{name: "for somebody else", own: "chat:m", by: executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "dana"},
			want: []string{"on 2", "on 1"}},
		{name: "for a credential of that name", own: "chat:m", by: executorkeep.WorkedFor{Kind: executorkeep.WorkedForCredential, Name: "cto"},
			want: []string{"on 2", "on 1"}},
		{name: "for ana", own: "chat:m", by: executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "ana"},
			want: []string{"its own", "on 2", "on 1"}},
		{name: "for nobody that it can name", own: "chat:m", want: []string{"on 2", "on 1"}},
		{name: "on the item", own: "chat:m", item: "worklet:task/1", by: cto, want: []string{"on 1"}},
		{name: "in the chat where bob's words came", own: "chat:7", item: "worklet:task/1", by: cto, want: []string{"for bob", "on 1"}},
		{name: "in carol's conversation", own: carolsThread, item: "worklet:task/1", by: cto, want: []string{"in carol's", "on 1"}},
	} {
		got, err := n.reader().SessionsFor(t.Context(), executordomain.SessionsForAsk{Handle: "ana", Item: tc.item, Works: tc.by, Limit: 20,
			Sight: executordomain.MeetSight{Own: tc.own, There: executordomain.HeadSight{Emails: allEmails}, Elsewhere: clean}}, stale)
		var offered []string
		for _, s := range got {
			offered = append(offered, names[s.Turn])
		}
		if err != nil || !slices.Equal(offered, tc.want) {
			t.Errorf("a meet %s is offered %q (%v), want %q", tc.name, offered, err, tc.want)
		}
	}
	for name, ask := range map[string]executordomain.SessionsForAsk{
		"no bound there":     {Handle: "ana", Sight: executordomain.MeetSight{Own: "chat:m", Elsewhere: clean}},
		"no bound elsewhere": {Handle: "ana", Sight: executordomain.MeetSight{Own: "chat:m", There: clean}},
		"no seat":            {Sight: executordomain.MeetSight{Own: "chat:m", There: clean, Elsewhere: clean}},
	} {
		if got, err := n.reader().SessionsFor(t.Context(), ask, stale); !errors.Is(err, executordomain.ErrInvalid) {
			t.Errorf("a meet's ask with %s is answered %d sessions (%v), want it refused", name, len(got), err)
		}
	}
}

// AN AGENT'S LAST SESSION ON OTHER WORK IS OFFERED HOWEVER MANY TURNS CAME SINCE that no meet may be about: one for every
// email it answered, and all the turns of one conversation but the last, which is gone on with in their place.
//
// Mutations, each red: bound the sessions after the page is read, not in it; or read one page alone.
func TestASessionIsOfferedBehindMoreThanAPageOfOthers(t *testing.T) {
	t.Parallel()
	n := newWriteNode(t, openExecutorLog(t), "n1")
	cto := executorkeep.WorkedFor{Kind: executorkeep.WorkedForSeat, Name: "cto"}
	kept := []keptFor{{name: "before", conversation: "chat:x", item: "worklet:task/1", worked: cto}}
	for range executordomain.MaxPageSize {
		thread := "email:" + newTurnID()
		kept = append(kept, keptFor{name: "an email's", conversation: thread, item: "worklet:task/2", worked: cto,
			emails: executorkeep.EmailOf(thread)})
	}
	for range executordomain.MaxPageSize {
		kept = append(kept, keptFor{name: "earlier", conversation: "chat:a", item: "worklet:task/2", worked: cto})
	}
	names := n.keeps(append(kept, keptFor{name: "the last there", conversation: "chat:a", item: "worklet:task/2", worked: cto})...)
	seen := executordomain.HeadSight{Emails: allEmails}
	for limit, want := range map[int][]string{1: {"the last there"}, 5: {"the last there", "before"}} {
		got, err := n.reader().SessionsFor(t.Context(), executordomain.SessionsForAsk{Handle: "ana", Limit: limit,
			Sight: executordomain.MeetSight{Own: "chat:m", There: seen, Elsewhere: seen}}, statelog.Freshness{Level: statelog.ReadStale})
		var offered []string
		for _, s := range got {
			offered = append(offered, names[s.Turn])
		}
		if err != nil || !slices.Equal(offered, want) {
			t.Errorf("at most %d are asked for, and %q offered (%v), want %q", limit, offered, err, want)
		}
	}
}
