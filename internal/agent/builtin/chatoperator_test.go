package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/caveat"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/tools"
)

// The chat gestures only a person makes, as the operator surface serves them
// (the dashboard's act transport, a person's own assistant). Their receipts and
// retries are held in actanswer_test.go; these cases hold what each hands the
// store, and what each refuses before reaching it.

// operatorChatActor is what the operator surface's chat actor builds for a
// token bound to a person: the human seat as the handle every message carries,
// and the credential beside it ([builtin.ChatActorOf]).
func operatorChatActor(context.Context, *turnctx.Turn) (chatlet.Actor, error) {
	return chatlet.Actor{Handle: "jane", Kind: chatlet.AuthorHuman, OperatorID: "pat:1"}, nil
}

// chatChart is the org chart these cases decide on: `cto` leads the unit
// `sre`, nobody leads anything else, and no seat sits in any unit.
type chatChart struct{}

func (chatChart) Leads(context.Context, string, string) (bool, error)        { return false, nil }
func (chatChart) LeadsProject(context.Context, string, string) (bool, error) { return false, nil }
func (chatChart) LeadsUnit(_ context.Context, actor, unit string) (bool, error) {
	return actor == "cto" && unit == "sre", nil
}
func (chatChart) LeadsContainer(context.Context, string, string) (bool, error) {
	return false, nil
}
func (chatChart) LeadsAnyone(_ context.Context, actor string) (bool, error) {
	return actor == "cto", nil
}

// SeatGranted answers that no role carries a grant: no chat verb names one.
func (chatChart) SeatGranted(context.Context, string, authz.SeatGrant) (bool, error) {
	return false, nil
}
func (chatChart) MemberOf(context.Context, string, string) (bool, error) {
	return false, nil
}

// personBoundTo is a context carrying a PERSON bound to the human seat named,
// holding the grants named — the principal the operator surface acts for.
func personBoundTo(seat string, grants ...iam.Grant) context.Context {
	return iam.WithPrincipal(context.Background(), iam.Principal{
		ID:   uuid.NewSHA1(uuid.NameSpaceOID, []byte(seat)),
		Kind: iam.KindPerson, Login: seat + ".person", Seat: seat,
		Stage: iam.StageActive, Grants: grants,
	})
}

// operatorChat is the operator catalogue's chat over f, a read-state store and
// a mention resolver that names whoever the words name — acting as actor, or
// as the bound person jane when actor is nil.
func operatorChat(t *testing.T, f *fakeChat, cursors builtin.ChatCursors,
	actor func(context.Context, *turnctx.Turn) (chatlet.Actor, error)) map[string]tools.Callable {

	t.Helper()
	deps := chatDeps(f)
	deps.Actor = operatorChatActor
	if actor != nil {
		deps.Actor = actor
	}
	deps.Cursors = cursors
	deps.Mentions = fakeMentions{"bob"}
	deps.Now = func() time.Time { return time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC) }
	out := map[string]tools.Callable{}
	for _, tool := range builtin.OperatorTools(builtin.OperatorDeps{
		Chat: deps, Authorize: builtin.Decide(chatChart{}, fleettime.New(nil, nil)),
	}) {
		out[tool.Name()] = tool
	}
	return out
}

// callOperator makes one call the way the operator surface does — no turn, as
// the person jane holding every grant.
func callOperator(t *testing.T, tool tools.Callable, args map[string]any) tools.Result {
	t.Helper()
	return callOperatorAs(personBoundTo("jane", iam.AllGrants...), t, tool, args)
}

// callOperatorAs is [callOperator] as the principal ctx carries.
func callOperatorAs(ctx context.Context, t *testing.T, tool tools.Callable,
	args map[string]any) tools.Result {

	t.Helper()
	if tool == nil {
		t.Fatal("the operator catalogue does not serve this tool")
	}
	got, err := tool.Call(ctx, args)
	if err != nil {
		t.Fatalf("%s: %v", tool.Name(), err)
	}
	return got
}

// invokeOperator makes one call as the operator surface's transports do,
// through tools.Invoke's schema check (ADR-0059), as jane holding every grant,
// and fails t when the check refused it: what comes back is the tool's own
// answer to a call the check admitted.
func invokeOperator(t *testing.T, tool tools.Callable, raw map[string]any) tools.Result {
	t.Helper()
	got, refused, err := tools.Invoke(personBoundTo("jane", iam.AllGrants...),
		tools.Invocation{Name: tool.Name(), Tool: tool,
			Args: tools.ArgsOf(tool, false, raw), Where: "operator"})
	if err != nil {
		t.Fatal(err)
	}
	if refused {
		t.Fatalf("the check refused %v before the tool ran: %s", raw, got.Output)
	}
	return got
}

// A GESTURE THAT LANDED AS ANOTHER COPY, NOT APPLIED HERE YET, IS ANSWERED WITH THE ROOM'S ID: an
// empty name or topic, or `archived: false`, would read as the room's.
//
// Mutation: state the settings whatever the answer holds.
func TestAGestureOfAnotherCopyStatesNoSettings(t *testing.T) {
	t.Parallel()
	settings := []string{`"name"`, `"kind"`, `"topic"`, `"purpose"`, `"archived"`, `"auto_join"`}
	for _, c := range []struct {
		tool   string
		args   map[string]any
		states []string
	}{
		{chatlet.UpdateChannelTool, map[string]any{"channel": chatRoomID, "archived": true},
			[]string{`"name"`, `"topic"`, `"purpose"`, `"archived"`, `"auto_join"`}},
		{chatlet.CreateChannelTool, map[string]any{"channel": "launch"}, []string{`"name"`, `"kind"`}},
		{chatlet.SetChannelMembersTool, map[string]any{"channel": chatRoomID, "members": []any{}}, []string{`"name"`}},
	} {
		for _, elsewhere := range []bool{true, false} {
			f := newFakeChat()
			f.elsewhere = elsewhere
			got := callOperator(t, operatorChat(t, f, nil, nil)[c.tool], c.args)
			if got.Failed || !strings.Contains(got.Output, `"channel": "`+chatRoomID+`"`) {
				t.Fatalf("%s answered %s", c.tool, got.Output)
			}
			for _, field := range settings {
				want := !elsewhere && slices.Contains(c.states, field)
				if strings.Contains(got.Output, field) != want {
					t.Errorf("%s, landed as another copy %v, has %s: %v, want %v: %s", c.tool, elsewhere, field, !want, want, got.Output)
				}
			}
		}
	}
}

// EVERY GESTURE HANDS THE STORE WHAT THE PERSON ASKED, AS THE PERSON.
//
// A field dropped on the way is a setting a person believes they made: a
// member missing from a private room's founding set cannot read it, and an
// empty topic read as "no change" will not clear. The actor is always the
// operator surface's: no call can name the author.
func TestAPersonsChatGesturesReachTheStoreAsAsked(t *testing.T) {
	t.Parallel()
	f := newFakeChat()
	surface := operatorChat(t, f, nil, nil)

	if got := callOperator(t, surface[chatlet.CreateChannelTool], map[string]any{
		"channel": "#launch", "kind": "private", "topic": "the launch",
		"purpose": "ship it",
		"members": []any{"bob", map[string]any{"handle": "ana", "follow_all": true}},
	}); got.Failed {
		t.Fatalf("create_channel failed: %s", got.Output)
	}
	made := f.created[0]
	if made.Name != "launch" || made.Kind != chatlet.KindPrivate ||
		made.Topic != "the launch" || made.Purpose != "ship it" || made.Unit != "" {
		t.Errorf("create_channel handed the store %+v", made)
	}
	if want := []chatlet.Member{{Handle: "bob"}, {Handle: "ana", FollowAll: true}}; !slices.Equal(made.Members, want) {
		t.Errorf("the founding members were %+v, want %+v", made.Members, want)
	}

	// A NAMED FIELD IS SET, AN EMPTY ONE CLEARS, AN ABSENT ONE IS LEFT ALONE.
	if got := callOperator(t, surface[chatlet.UpdateChannelTool], map[string]any{
		"channel": chatRoomID, "topic": "", "archived": true,
	}); got.Failed {
		t.Fatalf("update_channel failed: %s", got.Output)
	}
	patch := f.patches[0]
	if patch.Topic == nil || *patch.Topic != "" {
		t.Errorf("an empty topic was not handed over as a topic cleared: %+v", patch.Topic)
	}
	if patch.Archived == nil || !*patch.Archived {
		t.Errorf("the archive was not handed over: %+v", patch.Archived)
	}
	if patch.Purpose != nil {
		t.Errorf("a setting the call did not name was changed: %+v", patch)
	}

	// AN EMPTY MEMBERSHIP IS A GESTURE, never nothing.
	if got := callOperator(t, surface[chatlet.SetChannelMembersTool], map[string]any{
		"channel": chatRoomID, "members": []any{},
	}); got.Failed {
		t.Fatalf("set_channel_members failed: %s", got.Output)
	}
	if set := f.memberSets[0]; set == nil || len(set) != 0 {
		t.Errorf("an emptied room was handed over as %#v, want an empty set", set)
	}

	// THE MENTIONS ARE THE NEW WORDS', re-read rather than carried.
	if got := callOperator(t, surface[chatlet.EditMessageTool], map[string]any{
		"channel": chatRoomID, "message_id": "m1", "body": "@bob it is friday",
	}); got.Failed {
		t.Fatalf("edit_message failed: %s", got.Output)
	}
	if edit := f.edits[0]; edit.Body != "@bob it is friday" || !slices.Equal(edit.Mentions, []string{"bob"}) {
		t.Errorf("edit_message handed the store %+v", edit)
	}
	// AND THE LINKS CHANGE ONLY WHEN NAMED: an edit that leaves them out
	// keeps them, while a named list, an empty one included, replaces them.
	if edit := f.edits[0]; edit.Links != nil {
		t.Errorf("an edit naming no links handed the store %v, which replaces them",
			*edit.Links)
	}
	for i, links := range [][]any{{}, {"https://example.com/plan"}} {
		if got := callOperator(t, surface[chatlet.EditMessageTool], map[string]any{
			"channel": chatRoomID, "message_id": "m1", "body": "see the plan",
			"links": links,
		}); got.Failed {
			t.Fatalf("edit_message with links failed: %s", got.Output)
		}
		edit := f.edits[1+i]
		if edit.Links == nil || len(*edit.Links) != len(links) {
			t.Errorf("an edit naming the links %v handed the store %+v", links, edit.Links)
		}
	}

	if got := callOperator(t, surface[chatlet.DeleteMessageTool], map[string]any{
		"channel": chatRoomID, "message_id": "m1",
	}); got.Failed || !slices.Equal(f.deleted, []string{"m1"}) {
		t.Fatalf("delete_message answered %+v and took back %v", got, f.deleted)
	}

	got := callOperator(t, surface[chatlet.OpenDMTool], map[string]any{"to": []any{"bob"}})
	if got.Failed || !strings.Contains(got.Output, `"created": true`) {
		t.Errorf("open_dm answered %+v, want the conversation and whether it was made", got)
	}

	for i, actor := range f.actors {
		if actor.Handle != "jane" || actor.Kind != chatlet.AuthorHuman || actor.OperatorID != "pat:1" {
			t.Errorf("gesture %d was made as %+v, not the operator surface's actor", i, actor)
		}
	}
}

// WHAT A GESTURE CANNOT READ IS REFUSED NAMING IT, AND REACHES NOTHING.
//
// Each is a shape otherwise silently read as something else: an unreadable
// list entry is a member left out of a private room, `archived: "yes"` no
// archive, and an update naming no field a log record of no change. A null is
// nothing sent, as the check at the surface reads it (ADR-0059): a null
// membership must not empty the room, and a null archive names no change.
func TestAPersonsChatGestureThatCannotBeReadIsRefusedNamingIt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		tool string
		args map[string]any
		says string
	}{
		"a member with no handle": {chatlet.CreateChannelTool, map[string]any{
			"channel": "launch", "members": []any{map[string]any{"follow_all": true}}},
			"entry 0 names no handle"},
		"a follow that is not a flag": {chatlet.SetChannelMembersTool, map[string]any{
			"channel": chatRoomID, "members": []any{map[string]any{"handle": "bob",
				"follow_all": "yes"}}}, "true or false"},
		"members not a list": {chatlet.SetChannelMembersTool, map[string]any{
			"channel": chatRoomID, "members": map[string]any{"handle": "bob"}},
			"a list of members"},
		"no membership at all": {chatlet.SetChannelMembersTool, map[string]any{
			"channel": chatRoomID}, "needs `members`"},
		"a membership sent as null": {chatlet.SetChannelMembersTool, map[string]any{
			"channel": chatRoomID, "members": nil}, "needs `members`"},
		"an archive that is not a flag": {chatlet.UpdateChannelTool, map[string]any{
			"channel": chatRoomID, "archived": "yes"}, "`archived` is true or false"},
		"an update naming nothing": {chatlet.UpdateChannelTool, map[string]any{
			"channel": chatRoomID}, "names no change"},
		"an archive sent as null": {chatlet.UpdateChannelTool, map[string]any{
			"channel": chatRoomID, "archived": nil}, "names no change"},
		"a create with no room": {chatlet.CreateChannelTool, map[string]any{
			"kind": "public"}, "needs a `channel`"},
		"an edit with no words": {chatlet.EditMessageTool, map[string]any{
			"channel": chatRoomID, "message_id": "m1"}, "delete_message"},
		"a delete naming no message": {chatlet.DeleteMessageTool, map[string]any{
			"channel": chatRoomID}, "needs a `message_id`"},
		"a conversation with nobody": {chatlet.OpenDMTool, map[string]any{},
			"needs a `to`"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeChat()
			got := callOperator(t, operatorChat(t, f, nil, nil)[c.tool], c.args)
			if tools.RefusalOf(got) != tools.RefusalInvalid {
				t.Fatalf("%s answered %+v, want the argument refusal", c.tool, got)
			}
			if !strings.Contains(got.Output, c.says) {
				t.Errorf("the refusal does not say %q: %s", c.says, got.Output)
			}
			if len(f.keys) != 0 || f.reads != 0 {
				t.Errorf("a refused %s reached the store: %d writes, %d reads",
					c.tool, len(f.keys), f.reads)
			}
		})
	}
}

// A MEMBERSHIP IS READ AS THE CHECK AT THE SURFACE ADMITS IT (ADR-0059).
//
// Every call passes tools.Invoke's schema check first, so each spelling a
// model or a screen writes (the dashboard's new-room dialog sends bare
// handles) is admitted by the check AND read by the tool as the same members:
// bare handles, objects, both, one string where a list belongs, and a null
// entry, a member not named. Only a value naming nobody is refused after the
// check, where it would empty a room (TestOnlyTheEmptyListEmptiesARoom).
//
// Mutation: declare an entry an object alone and bare handles are refused as
// misread; read the list without the single string and "bob, ana" is refused;
// read a null entry as a handle and it is refused as naming none.
func TestAMembershipIsReadAsTheCheckAdmitsIt(t *testing.T) {
	t.Parallel()
	bob, ana := chatlet.Member{Handle: "bob"}, chatlet.Member{Handle: "ana"}
	for name, c := range map[string]struct {
		members any
		want    []chatlet.Member
	}{
		"bare handles": {[]any{"bob", "ana"}, []chatlet.Member{bob, ana}},
		"objects": {[]any{map[string]any{"handle": "bob", "follow_all": true}},
			[]chatlet.Member{{Handle: "bob", FollowAll: true}}},
		"both": {[]any{"bob", map[string]any{"handle": "ana", "follow_all": true}},
			[]chatlet.Member{bob, {Handle: "ana", FollowAll: true}}},
		"one string standing for the list": {"bob, ana", []chatlet.Member{bob, ana}},
		"a follow sent as null": {[]any{map[string]any{"handle": "bob", "follow_all": nil}},
			[]chatlet.Member{bob}},
		"a null beside a handle": {[]any{nil, "bob"}, []chatlet.Member{bob}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeChat()
			tool := operatorChat(t, f, nil, nil)[chatlet.SetChannelMembersTool]
			got := invokeOperator(t, tool, map[string]any{"channel": chatRoomID,
				"members": c.members})
			if got.Failed {
				t.Fatalf("the tool refused %v, which the check admitted: %s", c.members,
					got.Output)
			}
			if len(f.memberSets) != 1 || !slices.Equal(f.memberSets[0], c.want) {
				t.Errorf("the check admitted %v and the tool read %+v, want %+v",
					c.members, f.memberSets, c.want)
			}
		})
	}
}

// ONLY THE EMPTY LIST EMPTIES A ROOM.
//
// set_channel_members states the whole membership, and an emptied private
// room has nobody left to read it or set its members again. A string naming
// no handle and a list of nulls (both admitted by the check, ADR-0059) are
// likelier a caller meaning to send nothing, so only `[]` empties a room;
// every other value naming nobody is refused, nothing written, saying how.
//
// Mutation: drop the tool's empty-list test, and "", " , " and [null] each
// empty the room, answered `applied`.
func TestOnlyTheEmptyListEmptiesARoom(t *testing.T) {
	t.Parallel()
	for name, members := range map[string]any{
		"a blank string":    "",
		"commas and spaces": " , ",
		"a list of nulls":   []any{nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeChat()
			tool := operatorChat(t, f, nil, nil)[chatlet.SetChannelMembersTool]
			got := invokeOperator(t, tool, map[string]any{"channel": chatRoomID,
				"members": members})
			if tools.RefusalOf(got) != tools.RefusalInvalid ||
				!strings.Contains(got.Output, "names nobody") || !strings.Contains(got.Output, "[]") {

				t.Errorf("members %#v answered %+v, want it refused as naming nobody, "+
					"saying how to empty the room", members, got)
			}
			if len(f.keys) != 0 || f.reads != 0 {
				t.Errorf("a membership naming nobody reached the store: %d writes, %d reads",
					len(f.keys), f.reads)
			}
		})
	}

	f := newFakeChat()
	tool := operatorChat(t, f, nil, nil)[chatlet.SetChannelMembersTool]
	if got := invokeOperator(t, tool, map[string]any{"channel": chatRoomID,
		"members": []any{}}); got.Failed {
		t.Fatalf("the empty list was refused: %s", got.Output)
	}
	if len(f.memberSets) != 1 || f.memberSets[0] == nil || len(f.memberSets[0]) != 0 {
		t.Errorf("the empty list was handed over as %#v, want the room emptied", f.memberSets)
	}
}

// THE MEMBERSHIP A CALLER READ REACHES THE STORE AS ITS EXPECTATION.
//
// `expected_members` makes a whole set stated from a screen safe: the store
// refuses the write when the room moved since that read
// (chatlet.Store.SetMembers). Absent is no expectation, a list is handed over
// exactly as read (following included), `[]` expects an empty room, and a
// value naming nobody is refused rather than read as an empty room, which
// would refuse every change to a room with people in it.
//
// Mutation: drop the argument, read it as members, or read a blank string as
// the empty list, and a case here fails.
func TestTheMembershipACallerReadIsHandedOverAsItsExpectation(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		expected any
		want     *[]chatlet.Member
	}{
		"absent": {nil, nil},
		"as read": {[]any{map[string]any{"handle": "bob", "follow_all": true}, "ana"},
			&[]chatlet.Member{{Handle: "bob", FollowAll: true}, {Handle: "ana"}}},
		"an empty room": {[]any{}, &[]chatlet.Member{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeChat()
			tool := operatorChat(t, f, nil, nil)[chatlet.SetChannelMembersTool]
			args := map[string]any{"channel": chatRoomID, "members": []any{"bob"}}
			if c.expected != nil {
				args["expected_members"] = c.expected
			}
			if got := invokeOperator(t, tool, args); got.Failed {
				t.Fatalf("the tool refused %v: %s", c.expected, got.Output)
			}
			if len(f.expected) != 1 {
				t.Fatalf("the store was handed %d expectations, want one", len(f.expected))
			}
			switch got := f.expected[0]; {
			case c.want == nil && got != nil:
				t.Errorf("no expectation was sent and the store was handed %+v", *got)
			case c.want != nil && (got == nil || !slices.Equal(*got, *c.want)):
				t.Errorf("the store was handed %+v, want %+v", got, *c.want)
			}
		})
	}

	f := newFakeChat()
	tool := operatorChat(t, f, nil, nil)[chatlet.SetChannelMembersTool]
	got := invokeOperator(t, tool, map[string]any{"channel": chatRoomID,
		"members": []any{"bob"}, "expected_members": " , "})
	if tools.RefusalOf(got) != tools.RefusalInvalid || !strings.Contains(got.Output,
		"`expected_members` names nobody") {
		t.Errorf("an expectation naming nobody answered %+v, want it refused", got)
	}
	if len(f.keys) != 0 {
		t.Errorf("an expectation naming nobody reached the store: %d writes", len(f.keys))
	}
}

// A MEMBERSHIP STATED AGAINST MEMBERS THAT CHANGED IS TOLD AS THAT.
//
// chatlet.ErrMembersChanged is a stale read the caller cures by reading the
// members again, not the generic conflict ("kept changing under this write"),
// so the tool names the read to make again and carries the person's refusal.
//
// Mutation: drop the ErrMembersChanged case, and the generic sentence and no
// person's words come back.
func TestAMembershipStatedAgainstChangedMembersSaysSo(t *testing.T) {
	t.Parallel()
	f := newFakeChat()
	f.writeErr = fmt.Errorf("%w: the members of #launch changed after they were read",
		chatlet.ErrMembersChanged)
	tool := operatorChat(t, f, nil, nil)[chatlet.SetChannelMembersTool]
	got := invokeOperator(t, tool, map[string]any{"channel": chatRoomID,
		"members": []any{"bob"}, "expected_members": []any{"bob", "ana"}})
	if tools.RefusalOf(got) != tools.RefusalStaleVersion ||
		!strings.Contains(got.Output, "the members of #launch changed after they were read") ||
		!strings.Contains(got.Output, "Read the room's members again") ||
		strings.Contains(got.Output, "kept changing") {
		t.Errorf("a stale membership answered %+v, want a stale version naming the read to "+
			"make again", got)
	}
	if got.PersonRefusal != caveat.MembersChanged() {
		t.Errorf("the person is told %q, want the catalog's words for changed members",
			got.PersonRefusal.Person())
	}
}

// A NULL IS NOTHING SENT, to a gesture as to the check at the surface
// (ADR-0059), so it changes nothing: read as named, it would clear a room's
// topic, remove a message's links or end a do-not-disturb. The empty value
// still clears (TestAPersonsChatGesturesReachTheStoreAsAsked,
// TestAPersonsReadStateIsWrittenAsStated). A null position in a flush's
// cursors is a room not named, so the rest of the flush is recorded.
//
// Mutation: read any of them as named whenever its key is present, or keep a
// null cursor position, and a case here fails.
func TestANullIsNothingSent(t *testing.T) {
	t.Parallel()
	f := newFakeChat()
	var flushed []flush
	surface := operatorChat(t, f, fakeCursors{flushed: &flushed}, nil)

	if got := callOperator(t, surface[chatlet.UpdateChannelTool], map[string]any{
		"channel": chatRoomID, "topic": nil, "purpose": "ship it",
	}); got.Failed {
		t.Fatalf("update_channel failed: %s", got.Output)
	}
	if patch := f.patches[0]; patch.Topic != nil || patch.Purpose == nil {
		t.Errorf("a null topic beside a purpose was handed over as %+v, want the "+
			"purpose alone", patch)
	}

	if got := callOperator(t, surface[chatlet.EditMessageTool], map[string]any{
		"channel": chatRoomID, "message_id": "m1", "body": "fixed the typo",
		"links": nil,
	}); got.Failed {
		t.Fatalf("edit_message failed: %s", got.Output)
	}
	if edit := f.edits[0]; edit.Links != nil {
		t.Errorf("a null list of links was handed over as %v, which replaces them",
			*edit.Links)
	}

	if got := callOperator(t, surface[chatlet.MarkChatReadTool], map[string]any{
		"cursors": nil, "mute": []any{chatRoomID}, "dnd_until": nil,
	}); got.Failed {
		t.Fatalf("mark_chat_read failed: %s", got.Output)
	}
	if len(flushed) != 1 {
		t.Fatalf("%d flushes reached the store", len(flushed))
	}
	if d := flushed[0].delta; d.Cursors != nil || d.DNDUntil != nil {
		t.Errorf("a null cursor set and do-not-disturb were handed over as %+v", d)
	}

	// THROUGH THE CHECK, as the act route sends a flush: the check admits a
	// null position as a room not named, and so does the tool.
	flushed = nil
	if got := invokeOperator(t, surface[chatlet.MarkChatReadTool], map[string]any{
		"cursors": map[string]any{chatRoomID: 4096, coordtest.ChatID("room-b"): nil},
		"mute":    []any{coordtest.ChatID("room-c")},
	}); got.Failed {
		t.Fatalf("a flush naming a null position was refused: %s", got.Output)
	}
	if len(flushed) != 1 {
		t.Fatalf("%d flushes reached the store", len(flushed))
	}
	if d := flushed[0].delta; len(d.Cursors) != 1 || d.Cursors[chatRoomID] != 4096 ||
		!slices.Equal(d.Mute, []string{coordtest.ChatID("room-c")}) {

		t.Errorf("a null position beside a cursor and a mute was handed over as %+v, "+
			"want that cursor and that mute alone", d)
	}
}

// A GESTURE WHOSE OUTCOME IS UNKNOWN IS NEITHER DONE NOR FAILED.
//
// Settings, members, words and the tombstone are STATED, so a repeat is
// offered as harmless. A create ADDS, so its answer says to look first, and
// why a second create is safe if the first landed.
func TestAPersonsChatGestureWhoseOutcomeIsUnknownSaysSo(t *testing.T) {
	t.Parallel()
	const op = "01a11a61-ff0c-77c1-8cb1-7b9e5497550e"
	for _, c := range []struct {
		tool string
		args map[string]any
		next string
	}{
		{chatlet.CreateChannelTool, map[string]any{"channel": "launch"},
			"the second is refused because the name is taken"},
		{chatlet.OpenDMTool, map[string]any{"to": []any{"bob"}}, "harmless"},
		{chatlet.UpdateChannelTool, map[string]any{"channel": chatRoomID, "topic": "t"}, "harmless"},
		{chatlet.SetChannelMembersTool, map[string]any{"channel": chatRoomID,
			"members": []any{"bob"}}, "harmless"},
		{chatlet.EditMessageTool, map[string]any{"channel": chatRoomID, "message_id": "m1",
			"body": "again"}, "harmless"},
		{chatlet.DeleteMessageTool, map[string]any{"channel": chatRoomID, "message_id": "m1"},
			"harmless"},
	} {
		t.Run(c.tool, func(t *testing.T) {
			t.Parallel()
			f := newFakeChat()
			outcome := statelog.Result{Outcome: statelog.OutcomeUnknown, OpID: op}
			f.outcome, f.opened = &outcome, &outcome
			got := callOperator(t, operatorChat(t, f, nil, nil)[c.tool], c.args)
			if !tools.UnknownOf(got) || tools.RefusalOf(got) != tools.RefusalUnavailable {
				t.Fatalf("an unknown %s answered %+v, want the unknown answer", c.tool, got)
			}
			for _, want := range []string{"is unknown", op, c.next} {
				if !strings.Contains(got.Output, want) {
					t.Errorf("the answer does not say %q: %s", want, got.Output)
				}
			}
		})
	}
}

// ---- mark_chat_read ---------------------------------------------------- //

// fakeCursors is a person's read-state store, recording every flush.
type fakeCursors struct {
	flushed *[]flush
	err     error
	state   coord.ChatReadState
}

type flush struct {
	handle string
	delta  coord.ChatReadDelta
}

func (f fakeCursors) AdvanceChatRead(_ context.Context, handle string,
	delta coord.ChatReadDelta) (coord.ChatReadState, error) {

	if f.flushed != nil {
		*f.flushed = append(*f.flushed, flush{handle: handle, delta: delta})
	}
	return f.state, f.err
}

// A PERSON'S READ STATE IS WRITTEN AS THEY STATED IT, AND ANSWERED AS THEIRS.
//
// Each fact has its own "absent": a cursor only moves forward, a mute and an
// unmute name the ROOMS that change (a room neither names keeps its state, and
// muting needs no read first), and an empty do-not-disturb ends it. A cursor
// is a packed log position with its generation above bit 40, so it is read
// exactly, never through a float. The record is kept under the seat the call
// acts as; the answer is that state, named by its person, applied at no
// position, without the reconcile's stamp.
func TestAPersonsReadStateIsWrittenAsStated(t *testing.T) {
	t.Parallel()
	var flushed []flush
	absent := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	cursors := fakeCursors{flushed: &flushed, state: coord.ChatReadState{
		Cursors: map[string]int64{chatRoomID: 9007199254740993},
		Muted:   []string{chatRoomID, coordtest.ChatID("room-noisy")}, Revision: 41,
		Absence: coord.Absence[coord.InChatReads]{Absent: true, Since: coord.StoredOn[coord.InChatReads](absent)},
	}}
	tool := operatorChat(t, newFakeChat(), cursors, nil)[chatlet.MarkChatReadTool]
	// THE WIRE'S OWN NUMBER, as the act transport decodes it: 2^53 + 1,
	// which a float cannot hold.
	got := callOperator(t, tool, map[string]any{
		"cursors":   map[string]any{chatRoomID: json.Number("9007199254740993")},
		"mute":      []any{chatRoomID},
		"unmute":    []any{coordtest.ChatID("room-quiet")},
		"dnd_until": "",
	})
	if got.Failed {
		t.Fatalf("mark_chat_read failed: %s", got.Output)
	}
	if len(flushed) != 1 {
		t.Fatalf("%d flushes reached the store", len(flushed))
	}
	written := flushed[0]
	if written.handle != "jane" {
		t.Errorf("the read state was written for %q, want the bound person's seat", written.handle)
	}
	if at := written.delta.Cursors[chatRoomID]; at != 9007199254740993 {
		t.Errorf("the cursor arrived as %d — a packed position read through a float", at)
	}
	if !slices.Equal(written.delta.Mute, []string{chatRoomID}) ||
		!slices.Equal(written.delta.Unmute, []string{coordtest.ChatID("room-quiet")}) {
		t.Errorf("the rooms arrived as mute %v and unmute %v, want [%s] and "+
			"[room-quiet] — exactly the rooms named, and no list", written.delta.Mute,
			written.delta.Unmute, chatRoomID)
	}
	if written.delta.DNDUntil == nil || !written.delta.DNDUntil.IsZero() {
		t.Errorf("an ended do-not-disturb arrived as %v", written.delta.DNDUntil)
	}
	if !written.delta.At.Equal(time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("the flush is stamped %s, not the surface's clock", written.delta.At)
	}
	var answer map[string]any
	decoder := json.NewDecoder(strings.NewReader(got.Output))
	decoder.UseNumber()
	if err := decoder.Decode(&answer); err != nil {
		t.Fatalf("the answer is not JSON: %v: %s", err, got.Output)
	}
	if answer["outcome"] != string(statelog.OutcomeApplied) || answer["position"] != nil {
		t.Errorf("a written read state answered outcome %v at %v, want applied at "+
			"no position — it is on no log", answer["outcome"], answer["position"])
	}
	read, ok := answer["read"].(map[string]any)
	if !ok {
		t.Fatalf("the answer carries no read state: %s", got.Output)
	}
	// NAMED BY ITS PERSON, as the push and the rail's `read` are: the screen
	// applying it must tell it from a state held for a credential's earlier
	// person.
	if read["handle"] != "jane" {
		t.Errorf("the answer's read state names %v, want the bound person: %s",
			read["handle"], got.Output)
	}
	held, _ := read["cursors"].(map[string]any)
	if at, _ := held[chatRoomID].(json.Number); at.String() != "9007199254740993" {
		t.Errorf("the answer's cursor is %v: %s", held[chatRoomID], got.Output)
	}
	// THE WHOLE SET the record now holds, which the person named one room
	// of: the answer is the state, not an echo of the call.
	if muted, ok := read["muted"].([]any); !ok || len(muted) != 2 ||
		muted[0] != chatRoomID || muted[1] != coordtest.ChatID("room-noisy") {

		t.Errorf("the answer's muted set is %#v: %s", read["muted"], got.Output)
	}
	// AND THE REVISION THE RECORD STANDS AT, which is how the screen that
	// flushed orders this answer against the push the same flush raises.
	if revision, _ := read["revision"].(json.Number); revision.String() != "41" {
		t.Errorf("the answer's revision is %v, want the record's: %s",
			read["revision"], got.Output)
	}
	if strings.Contains(got.Output, "absent") {
		t.Errorf("the answer carries the reconcile's absence stamp: %s", got.Output)
	}

	// AND WHAT IS NOT NAMED IS LEFT ALONE.
	flushed = nil
	if got := callOperator(t, tool, map[string]any{
		"cursors": map[string]any{chatRoomID: 12.0},
	}); got.Failed {
		t.Fatalf("a cursor alone failed: %s", got.Output)
	}
	if d := flushed[0].delta; d.Mute != nil || d.Unmute != nil || d.DNDUntil != nil {
		t.Errorf("a flush naming only a cursor changed the rest: %+v", d)
	}
}

// A MUTE NAMES ONE ROOM AND KEEPS EVERY OTHER, through the real merge.
//
// The screen's toggle sends the one room it is on. Sending, or merging as, the
// whole list would unmute every other room the person had muted, and a fresh
// tab could not mute without reading the list first.
func TestAMuteNamesOneRoomAndKeepsTheRest(t *testing.T) {
	t.Parallel()
	tool := operatorChat(t, newFakeChat(), coordmem.NewFleet(), nil)[chatlet.MarkChatReadTool]
	mutedAfter := func(args map[string]any) []any {
		t.Helper()
		got := callOperator(t, tool, args)
		if got.Failed {
			t.Fatalf("mark_chat_read %v failed: %s", args, got.Output)
		}
		var answer struct {
			Read struct {
				Muted []any `json:"muted"`
			} `json:"read"`
		}
		if err := json.Unmarshal([]byte(got.Output), &answer); err != nil {
			t.Fatalf("the answer is not JSON: %v: %s", err, got.Output)
		}
		return answer.Read.Muted
	}
	mutedAfter(map[string]any{"mute": []any{coordtest.ChatID("room-a")}})
	if got := mutedAfter(map[string]any{"mute": []any{coordtest.ChatID("room-b")}}); len(got) != 2 {
		t.Errorf("muting room-b after room-a leaves %v, want both", got)
	}
	got := mutedAfter(map[string]any{"unmute": []any{coordtest.ChatID("room-a")}})
	if len(got) != 1 || got[0] != coordtest.ChatID("room-b") {
		t.Errorf("unmuting room-a leaves %v, want room-b alone", got)
	}
	// AND A CALL ABOUT SOMETHING ELSE LEAVES THE SET AS IT IS.
	if got := mutedAfter(map[string]any{"cursors": map[string]any{coordtest.ChatID("room-a"): 3.0}}); len(got) != 1 {
		t.Errorf("a cursor flush left the mutes as %v, want room-b still muted", got)
	}
}

// THE READER'S MARKS RIDE THE SAME RECORD, each named alone, through the real
// merge: a room's level, a star, a save, a thread follow and a thread's own
// place all land in one call and come back in the answer the screen applies,
// and a later call about one of them leaves the rest as they were.
//
// Mutation: drop any of these arguments from the delta and its field comes
// back empty.
func TestTheReadersMarksAreWrittenAsStated(t *testing.T) {
	t.Parallel()
	tool := operatorChat(t, newFakeChat(), coordmem.NewFleet(), nil)[chatlet.MarkChatReadTool]
	type read struct {
		ThreadCursors map[string]float64 `json:"thread_cursors"`
		Every         []string           `json:"every"`
		Starred       []string           `json:"starred"`
		Saved         []struct {
			ChannelID string `json:"channel_id"`
			MessageID string `json:"message_id"`
		} `json:"saved"`
		Threads []struct {
			RootID    string `json:"root_id"`
			Following bool   `json:"following"`
		} `json:"threads"`
	}
	after := func(args map[string]any) read {
		t.Helper()
		got := callOperator(t, tool, args)
		if got.Failed {
			t.Fatalf("mark_chat_read %v failed: %s", args, got.Output)
		}
		var answer struct {
			Read read `json:"read"`
		}
		if err := json.Unmarshal([]byte(got.Output), &answer); err != nil {
			t.Fatalf("the answer is not JSON: %v: %s", err, got.Output)
		}
		return answer.Read
	}
	got := after(map[string]any{
		"notify":         map[string]any{coordtest.ChatID("room-a"): "all"},
		"star":           []any{coordtest.ChatID("room-b")},
		"save":           []any{map[string]any{"channel_id": coordtest.ChatID("room-a"), "message_id": coordtest.ChatID("m-1")}},
		"unfollow":       []any{map[string]any{"channel_id": coordtest.ChatID("room-a"), "root_id": coordtest.ChatID("r-1")}},
		"thread_cursors": map[string]any{coordtest.ChatID("r-2"): 40.0},
	})
	switch {
	case len(got.Every) != 1 || got.Every[0] != coordtest.ChatID("room-a"):
		t.Errorf("notify all left every %v", got.Every)
	case len(got.Starred) != 1 || got.Starred[0] != coordtest.ChatID("room-b"):
		t.Errorf("a star left %v", got.Starred)
	case len(got.Saved) != 1 || got.Saved[0].MessageID != coordtest.ChatID("m-1"):
		t.Errorf("a save left %+v", got.Saved)
	case len(got.Threads) != 1 || got.Threads[0].RootID != coordtest.ChatID("r-1") || got.Threads[0].Following:
		t.Errorf("an unfollow left %+v", got.Threads)
	case got.ThreadCursors[coordtest.ChatID("r-2")] != 40:
		t.Errorf("a thread cursor left %v", got.ThreadCursors)
	}
	got = after(map[string]any{"unstar": []any{coordtest.ChatID("room-b")}})
	if len(got.Starred) != 0 || len(got.Saved) != 1 || len(got.Every) != 1 || len(got.Threads) != 1 {
		t.Errorf("an unstar disturbed the other marks: %+v", got)
	}
}

// A READ STATE THAT CANNOT BE READ IS REFUSED, and reaches nothing — and a
// store that could not be written is the node's, never the person's input.
func TestAReadStateThatCannotBeWrittenIsRefusedWithItsClass(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		args map[string]any
		says string
	}{
		"a cursor that is not a position": {map[string]any{
			"cursors": map[string]any{chatRoomID: "yesterday"}},
			"whole, non-negative log position"},
		"a cursor below zero": {map[string]any{
			"cursors": map[string]any{chatRoomID: -1.0}},
			"whole, non-negative log position"},
		"cursors that are not an object": {map[string]any{"cursors": []any{1}},
			"`cursors` is an object of id"},
		"a level this build does not know": {map[string]any{
			"notify": map[string]any{chatRoomID: "loud"}}, "`all`, `mentions` or `muted`"},
		"a save that names no message": {map[string]any{
			"save": []any{map[string]any{"channel_id": chatRoomID}}},
			"`save` entry 0 needs a `channel_id` and a `message_id`"},
		"a follow that is no list": {map[string]any{"follow": 3.0},
			"`follow` is a list"},
		"a thread cursor below zero": {map[string]any{
			"thread_cursors": map[string]any{coordtest.ChatID("root-1"): -4.0}},
			"`thread_cursors` entry"},
		"cursors naming no room": {map[string]any{"cursors": map[string]any{}},
			"names nothing"},
		"cursors whose every position is null": {map[string]any{
			"cursors": map[string]any{chatRoomID: nil}}, "names nothing"},
		"a do-not-disturb that is no instant": {map[string]any{"dnd_until": "tonight"},
			"RFC 3339"},
		"nothing named": {map[string]any{}, "names nothing"},
		"only blank rooms named": {map[string]any{"mute": []any{" "}, "unmute": []any{""}},
			"names nothing"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var flushed []flush
			got := callOperator(t, operatorChat(t, newFakeChat(),
				fakeCursors{flushed: &flushed}, nil)[chatlet.MarkChatReadTool], c.args)
			if tools.RefusalOf(got) != tools.RefusalInvalid || !strings.Contains(got.Output, c.says) {
				t.Errorf("answered %+v, want invalid saying %q", got, c.says)
			}
			if len(flushed) != 0 {
				t.Errorf("a refused flush reached the store: %+v", flushed)
			}
		})
	}

	got := callOperator(t, operatorChat(t, newFakeChat(), fakeCursors{
		err: fmt.Errorf("%w: lost every compare-and-swap", coord.ErrUnavailable),
	}, nil)[chatlet.MarkChatReadTool], map[string]any{"mute": []any{chatRoomID}})
	if tools.RefusalOf(got) != tools.RefusalUnavailable || tools.UnknownOf(got) ||
		!strings.Contains(got.Output, "nothing was recorded") {

		t.Errorf("a store that took no write answered %+v, want the node's class "+
			"saying nothing was recorded", got)
	}

	// A FLUSH THE MERGE REFUSED is refused the same way every time, so it is
	// invalid, not the store's condition, told in the merge's own words
	// without the Go package's prefix (a second "refused").
	//
	// Mutation: drop the ErrInvalidReadState arm and it reads `unavailable`.
	merge := fmt.Errorf("%w: room %s is both muted and unmuted in one flush",
		coord.ErrInvalidReadState, chatRoomID)
	got = callOperator(t, operatorChat(t, newFakeChat(), fakeCursors{err: merge},
		nil)[chatlet.MarkChatReadTool], map[string]any{"mute": []any{chatRoomID}})
	switch {
	case tools.RefusalOf(got) != tools.RefusalInvalid || tools.UnknownOf(got):
		t.Errorf("a flush the merge refused answered %+v, want invalid", got)
	case !strings.Contains(got.Output, coord.ReadStateSentence(merge)),
		!strings.Contains(got.Output, "Nothing was recorded"):
		t.Errorf("a flush the merge refused answered %q, want the merge's own "+
			"words and that nothing was recorded", got.Output)
	case strings.Contains(got.Output, coord.ErrInvalidReadState.Error()):
		t.Errorf("a flush the merge refused answered %q, which carries the Go "+
			"package's prefix", got.Output)
	}
}

// A MARK NAMING AN ID CHATLET DID NOT MINT IS REFUSED NAMING ITS ARGUMENT,
// before the store is asked: the record keeps every id it is handed, and only
// the UUID Chatlet mints gives it a widest form (coord.MaxChatReadBytes).
// Every argument that carries an id is held, a room's and a message's alike.
//
// Mutation: drop refuseChatID from any reader, and its row reaches the store.
func TestAMarkNamingAnIDChatletDidNotMintIsRefusedNamingItsArgument(t *testing.T) {
	t.Parallel()
	message := coordtest.ChatID("m-1")
	long := strings.Repeat("a", 1<<20)
	for _, c := range []struct {
		name, arg, says string
		args            map[string]any
	}{
		{"a cursor", "cursors", "a key of `cursors` names \"eng\"",
			map[string]any{"cursors": map[string]any{"eng": 4.0}}},
		{"a thread cursor", "thread_cursors", "an id of 1048576 bytes",
			map[string]any{"thread_cursors": map[string]any{long: 4.0}}},
		{"a rewind", "rewind", "a key of `rewind`",
			map[string]any{"rewind": map[string]any{strings.ToUpper(chatRoomID): 4.0}}},
		{"a level", "notify", "a key of `notify`",
			map[string]any{"notify": map[string]any{"{" + chatRoomID + "}": "all"}}},
		{"a mute", "mute", "`mute[1]`", map[string]any{"mute": []any{chatRoomID, "urn:uuid:" + chatRoomID}}},
		// THE MERGE'S ORDER (coord's checkDeltaIDs): a mute before a star.
		{"a star and a mute", "mute", "`mute[0]` names \"ops\"",
			map[string]any{"star": []any{"eng"}, "mute": []any{"ops"}}},
		// THE PLACE IT WAS SENT AT, a blank and a repeat before it counted.
		{"a star after a blank and a repeat", "star", "`star[3]` names \"ops\"",
			map[string]any{"star": []any{"", chatRoomID, chatRoomID, "ops"}}},
		{"an unmute", "unmute", "`unmute[0]`", map[string]any{"unmute": []any{"eng"}}},
		{"a star", "star", "`star[0]`", map[string]any{"star": []any{"eng"}}},
		{"an unstar", "unstar", "`unstar[0]`", map[string]any{"unstar": []any{"eng"}}},
		{"a save's room", "save", "`save[0].channel_id`",
			map[string]any{"save": []any{map[string]any{"channel_id": "eng", "message_id": message}}}},
		{"an unsave's message", "unsave", "`unsave[0].message_id`",
			map[string]any{"unsave": []any{map[string]any{"channel_id": chatRoomID, "message_id": "m-1"}}}},
		{"a follow's root", "follow", "`follow[0].root_id`",
			map[string]any{"follow": []any{map[string]any{"channel_id": chatRoomID, "root_id": long}}}},
		{"an unfollow's room", "unfollow", "`unfollow[0].channel_id`",
			map[string]any{"unfollow": []any{map[string]any{"channel_id": "eng", "root_id": message}}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var flushed []flush
			got := callOperator(t, operatorChat(t, newFakeChat(),
				fakeCursors{flushed: &flushed}, nil)[chatlet.MarkChatReadTool], c.args)
			var named interface{ RefusedField() string }
			if tools.RefusalOf(got) != tools.RefusalInvalid || !strings.Contains(got.Output, c.says) ||
				!errors.As(got.Cause, &named) || named.RefusedField() != c.arg {
				t.Errorf("answered %.300q (%v), want invalid naming the argument %s and saying %q",
					got.Output, got.Cause, c.arg, c.says)
			}
			if len(flushed) != 0 {
				t.Errorf("a refused flush reached the store: %+v", flushed)
			}
		})
	}
}

// A FLUSH WHOSE ANSWER WAS LOST MAY HAVE LANDED, AND IS NEVER REPORTED AS ONE
// THAT DID NOT.
//
// A read-state put whose reply never came is [coord.ErrWriteUnknown]:
// "nothing was recorded" would tell a person whose badge cleared that it did
// not, rendered as a refusal the dashboard retries. It is `unknown`, and says
// the repeat is safe because the merge is idempotent.
//
// Mutation: drop the ErrWriteUnknown arm and it reads as "nothing was
// recorded".
func TestAFlushWhoseAnswerWasLostIsUnknown(t *testing.T) {
	t.Parallel()
	got := callOperator(t, operatorChat(t, newFakeChat(), fakeCursors{
		err: fmt.Errorf("%w: %w: advance the chat read state for jane: nats: timeout",
			coord.ErrUnavailable, coord.ErrWriteUnknown),
	}, nil)[chatlet.MarkChatReadTool], map[string]any{"cursors": map[string]any{chatRoomID: 12.0}})
	if !tools.UnknownOf(got) || tools.RefusalOf(got) != tools.RefusalUnavailable {
		t.Fatalf("a flush whose answer was lost answered %+v, want unknown", got)
	}
	if strings.Contains(got.Output, "nothing was recorded") {
		t.Errorf("a flush that may have landed was told it was not recorded: %s", got.Output)
	}
	for _, want := range []string{"may have been recorded", "again is safe"} {
		if !strings.Contains(got.Output, want) {
			t.Errorf("the answer does not say %q: %s", want, got.Output)
		}
	}

	// AND A FLUSH THE STORE'S OWN MERGE REFUSES IS THE CALLER'S TO CHANGE:
	// one room past the mute cap is refused however often it is sent, so the
	// node's "try again" is advice nobody can follow. Through the real merge.
	muted := make([]any, coord.MaxReadCursors+1)
	for i := range muted {
		muted[i] = coordtest.ChatID(fmt.Sprintf("room-%d", i))
	}
	got = callOperator(t, operatorChat(t, newFakeChat(), coordmem.NewFleet(), nil)[chatlet.MarkChatReadTool],
		map[string]any{"mute": muted})
	if tools.RefusalOf(got) != tools.RefusalInvalid ||
		!strings.Contains(got.Output, fmt.Sprint(coord.MaxReadCursors)) {

		t.Errorf("a mute past the cap answered %+v, want invalid naming the cap", got)
	}
	both := callOperator(t, operatorChat(t, newFakeChat(), coordmem.NewFleet(), nil)[chatlet.MarkChatReadTool],
		map[string]any{"mute": []any{chatRoomID}, "unmute": []any{chatRoomID}})
	if tools.RefusalOf(both) != tools.RefusalInvalid ||
		!strings.Contains(both.Output, "both muted and unmuted") {

		t.Errorf("a room both muted and unmuted answered %+v, want invalid saying so", both)
	}
	if strings.Contains(got.Output, "try again") {
		t.Errorf("a refused flush told its caller to try again: %s", got.Output)
	}
	// AND IN THE MERGE'S OWN WORDS: a model reads this for the person, and a
	// Go package's prefix with a second "refused" is no instruction.
	if strings.Contains(got.Output, "coord:") ||
		strings.Count(got.Output, "refused") != 1 {

		t.Errorf("a refused flush reads to its sender as: %s", got.Output)
	}
}

// A CURSOR IS A PERSON'S: an agent is woken rather than reading, so its read
// state is attention nobody paid. The table refuses it (the verb is a
// person's), and so does the tool for a surface wired without the table,
// since the coordination store keys a read state by whatever handle it gets.
//
// Mutation: drop the tool's IsHuman check and the agent's read state is
// written behind an allow-all decision.
func TestAnAgentHasNoReadStateToRecord(t *testing.T) {
	t.Parallel()
	var flushed []flush
	deps := chatDeps(newFakeChat())
	deps.Cursors = fakeCursors{flushed: &flushed}
	deps.Actor = func(context.Context, *turnctx.Turn) (chatlet.Actor, error) {
		return chatlet.Actor{Handle: "agent-cto", Kind: chatlet.AuthorAgent, WrittenFor: types.ForTurn(nil)}, nil
	}
	allowAll := func(context.Context, authz.Action, authz.Object) error { return nil }
	var tool tools.Callable
	for _, candidate := range builtin.OperatorTools(builtin.OperatorDeps{
		Chat: deps, Authorize: allowAll,
	}) {
		if candidate.Name() == chatlet.MarkChatReadTool {
			tool = candidate
		}
	}
	got := callOperator(t, tool, map[string]any{"mute": []any{chatRoomID}})
	if tools.RefusalOf(got) != tools.RefusalForbidden {
		t.Errorf("an agent's read state answered %+v, want forbidden", got)
	}
	if len(flushed) != 0 {
		t.Errorf("an agent's read state was written: %+v", flushed)
	}
}
