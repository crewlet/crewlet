package catalog_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/assistant/assistanttest"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
)

// roomPath and threadPath are where [assistanttest.World] holds its chat room
// and the message in it.
var (
	roomPath   = "/chatlet/channels/" + assistanttest.RecordID
	threadPath = roomPath + "/threads/" + assistanttest.RecordID
)

// chatWorld is [assistanttest.World] with its room's channel and its message
// changed by the two functions, either nil.
func chatWorld(room, message func(map[string]any)) map[string]any {
	world := assistanttest.World()
	if room != nil {
		room(world[roomPath].(map[string]any)["channel"].(map[string]any))
	}
	if message != nil {
		message(world[threadPath].(map[string]any)["root"].(map[string]any))
	}
	return world
}

// sentArgs are the arguments a preview's request carries to its act tool.
func sentArgs(t *testing.T, p proposal.Preview) map[string]any {
	t.Helper()
	var body struct {
		Args map[string]any `json:"args"`
	}
	if err := json.Unmarshal(p.Request.Body, &body); err != nil {
		t.Fatalf("the request body %s: %v", p.Request.Body, err)
	}
	return body.Args
}

// A ROOM'S MEMBERSHIP CHANGE REMOVES ONLY WHAT IT NAMES (ADR-0055).
//
// A membership is stated whole, so the card shows who is added and removed,
// each a row, the removals repeated atop the destructive card, and who reads
// the room after, by name (D09). A bare handle keeps how the member follows;
// a member left out without being named in removes refuses the step, as does a
// removal named for one who stays or is not in the room. A staying member may
// be a seat the chart no longer lists; a joining one may not. A no-op, a
// unit's room and a direct conversation are refused before any card.
// Mutation: drop removalsNamed or the summary, send removes to the tool, drop
// the membership read from the request's expectation, let a bare handle reset
// how a member follows, or add a handle no seat holds, and a case here fails.
func TestARoomMembershipChangeRemovesOnlyWhatItNames(t *testing.T) {
	t.Parallel()
	read := reader(assistanttest.World())
	members, _ := catalog.Lookup("set_chat_room_members")
	p, err := members.Preview(t.Context(), read, wednesday,
		assistanttest.ProposalArgs["set_chat_room_members"])
	if err != nil {
		t.Fatal(err)
	}
	got := rows(p)
	if added := got["members.engineer"]; added.Kind != wire.ChangeAdded ||
		added.To.Text() != "Backend engineer" {
		t.Errorf("the engineer joins as %+v", added)
	}
	if removed := got["members.ada"]; removed.Kind != wire.ChangeRemoved ||
		removed.From.Text() != "Ada Lovelace" {
		t.Errorf("ada leaves as %+v", removed)
	}
	if kept, shown := got["members.pm"]; shown {
		t.Errorf("pm stays as they follow the room and is a row: %+v", kept)
	}
	if !slices.Equal(p.Removes, []string{"Ada Lovelace (ada)"}) ||
		p.Summary.Text() != "This removes Ada Lovelace from #launch." ||
		p.Risk != wire.RiskDestructive {
		t.Errorf("the card leads with %q (%q) at risk %q", p.Summary.Text(), p.Removes, p.Risk)
	}
	if got := chatTexts(p.Audience); !slices.Equal(got, []string{"Product manager",
		"Backend engineer"}) {
		t.Errorf("the private room's readers after the change are %q", got)
	}
	sent := sentArgs(t, p)
	want := []any{map[string]any{"handle": "pm", "follow_all": true},
		map[string]any{"handle": "engineer", "follow_all": false}}
	if !reflect.DeepEqual(sent["members"], want) {
		t.Errorf("the request states the membership %v, want %v", sent["members"], want)
	}
	// THE ROOM AS THE CARD READ IT is the write's expectation, every member's
	// following said, so a change made after the read is refused by the tool.
	asRead := []any{map[string]any{"handle": "pm", "follow_all": true},
		map[string]any{"handle": "ada", "follow_all": false}}
	if !reflect.DeepEqual(sent["expected_members"], asRead) {
		t.Errorf("the request expects the membership %v, want the room as the card read it %v",
			sent["expected_members"], asRead)
	}
	if _, given := sent[catalog.RemovesArgument]; given {
		t.Errorf("the request sends removes to the tool: %v", sent)
	}

	refusals := map[string]struct {
		args map[string]any
		says string
	}{
		"a member left out and not named": {map[string]any{"channel": assistanttest.RecordID,
			"members": []any{map[string]any{"handle": "pm"}}}, "would remove ada from #launch"},
		"a removal of a member who stays": {map[string]any{"channel": assistanttest.RecordID,
			"members": []any{map[string]any{"handle": "pm"}, map[string]any{"handle": "ada"}},
			"removes": []any{"pm"}}, "names pm, who stays in #launch"},
		"a removal of somebody not in the room": {map[string]any{"channel": assistanttest.RecordID,
			"members": []any{map[string]any{"handle": "pm"}, map[string]any{"handle": "ada"},
				map[string]any{"handle": "engineer"}},
			"removes": []any{"qa"}}, "names qa, who is not in #launch"},
	}
	for name, c := range refusals {
		_, err := members.Preview(t.Context(), read, wednesday, c.args)
		var refused *catalog.PreviewRefusal
		if !errors.As(err, &refused) || refused.Refusal.Code != "undeclared_removal" ||
			!strings.Contains(refused.Refusal.Message, c.says) {
			t.Errorf("%s answered %v, want a refusal saying %q", name, err, c.says)
		}
	}

	p, err = members.Preview(t.Context(), read, wednesday, map[string]any{
		"channel": assistanttest.RecordID, "members": []any{
			map[string]any{"handle": "pm", "follow_all": false}, map[string]any{"handle": "ada"}}})
	if err != nil {
		t.Fatal(err)
	}
	if moved := rows(p)["members.pm"]; moved.Kind != wire.ChangeChanged ||
		moved.From.Text() != "Product manager (follows the whole room)" ||
		moved.To.Text() != "Product manager (follows only what names them)" {
		t.Errorf("pm's following moves as %+v", moved)
	}
	if p.Risk != "" || len(p.Summary) != 0 {
		t.Errorf("a change that takes nobody out reads %q at risk %q", p.Summary.Text(), p.Risk)
	}
	// A SEAT THE CHART NO LONGER LISTS STAYS AS THE ROOM HOLDS IT, and a
	// handle no seat holds does not join.
	departed := chatWorld(nil, nil)
	departed[roomPath].(map[string]any)["members"] = append(
		departed[roomPath].(map[string]any)["members"].([]any), map[string]any{"handle": "former-qa"})
	if _, err := members.Preview(t.Context(), reader(departed), wednesday, map[string]any{
		"channel": assistanttest.RecordID, "members": []any{map[string]any{"handle": "pm"},
			map[string]any{"handle": "engineer"}, map[string]any{"handle": "former-qa"}},
		"removes": []any{"ada"}}); err != nil {
		t.Errorf("a room holding a seat the chart no longer lists answered %v", err)
	}
	_, err = members.Preview(t.Context(), read, wednesday, map[string]any{
		"channel": assistanttest.RecordID, "members": []any{map[string]any{"handle": "pm"},
			map[string]any{"handle": "ada"}, map[string]any{"handle": "enginer"}}})
	if !errors.Is(err, catalog.ErrInvalidArguments) || !strings.Contains(err.Error(),
		`"enginer" is not one of the seats you can see`) {
		t.Errorf("a handle no seat holds joining answered %v", err)
	}
	if _, err := members.Preview(t.Context(), read, wednesday, map[string]any{
		"channel": assistanttest.RecordID, "members": []any{map[string]any{"handle": "pm"},
			map[string]any{"handle": "ada"}}}); !errors.Is(err, catalog.ErrInvalidArguments) {
		t.Errorf("a membership that moves nobody answered %v", err)
	}
	for _, kind := range []string{"unit", "dm"} {
		world := chatWorld(func(room map[string]any) { room["kind"] = kind }, nil)
		if _, err := members.Preview(t.Context(), reader(world), wednesday,
			assistanttest.ProposalArgs["set_chat_room_members"]); !errors.Is(err,
			catalog.ErrInvalidArguments) {
			t.Errorf("a %s room's membership change answered %v", kind, err)
		}
	}
}

// EVERY FAULT OF A MEMBERSHIP IS ONE REFUSAL (ADR-0059). A membership that
// names two joiners no seat is, a member by no handle and one twice is refused
// once, each fault by where the call wrote it and the seats listed once; and a
// membership that would remove a member it does not declare, and declares a
// member who stays and one who is not in the room, is refused once naming all
// three, the two it declares each in a sentence of its own. The preview
// stopped at the first of each, so every fault cost the model an attempt.
// Mutation: return at the first joiner, the first blank handle or the first
// repeat, or at the first removal `removes` names but the change does not
// make, or join who stays and who is not in the room into one list again, and
// this fails.
func TestEveryFaultOfAMembershipIsOneRefusal(t *testing.T) {
	t.Parallel()
	read := reader(assistanttest.World())
	members, _ := catalog.Lookup("set_chat_room_members")
	_, err := members.Preview(t.Context(), read, wednesday, map[string]any{
		"channel": assistanttest.RecordID, "members": []any{map[string]any{"handle": "pm"},
			map[string]any{"handle": "ada"}, map[string]any{"handle": "enginer"},
			map[string]any{"handle": " "}, map[string]any{"handle": "qa-lead"},
			map[string]any{"handle": "pm"}}})
	if !errors.Is(err, catalog.ErrInvalidArguments) {
		t.Fatalf("a membership with four faults answered %v", err)
	}
	for _, want := range []string{
		`members[2].handle: "enginer" is not one of the seats you can see`,
		`members[4].handle: "qa-lead" is not one of the seats you can see`,
		"members[3].handle is empty",
		"members[0] and members[5] each name pm",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	if n := strings.Count(err.Error(), "The seats are:"); n != 1 {
		t.Errorf("the refusal lists the seats %d times, want once: %v", n, err)
	}

	_, err = members.Preview(t.Context(), read, wednesday, map[string]any{
		"channel": assistanttest.RecordID, "members": []any{map[string]any{"handle": "pm"}},
		"removes": []any{"pm", "qa"}})
	var refused *catalog.PreviewRefusal
	if !errors.As(err, &refused) || refused.Refusal.Code != "undeclared_removal" ||
		!strings.Contains(refused.Refusal.Message, "would remove ada from #launch") ||
		!strings.Contains(refused.Refusal.Message,
			"`removes` names pm, who stays in #launch. `removes` also names qa, who is "+
				"not in #launch.") ||
		!strings.Contains(refused.Refusal.Hint, "Include them in members") ||
		!strings.Contains(refused.Refusal.Hint, "List in removes only") {
		t.Errorf("an undeclared removal beside two unmade ones answered %v", err)
	}
}

// A CHAT CHANGE IS BOUND TO THE ROOM OR THE MESSAGE IT WAS SHOWN AGAINST
// (ADR-0051).
//
// A change of a room binds the room as its card shows it, settings and whole
// membership; an edit or a delete binds the message's position. Each re-reads
// as itself until something the card showed changes, then as another, so the
// approval is refused as stale; a room or message gone since is gone. A
// message said meanwhile moves the room's own revision but nothing the card
// showed, so the change stands: bound to that revision, every change to a
// room anybody talks in would go stale. Mutation: bind the room's `revision`,
// bind no revision, or bind an edit to the room rather than the message, and
// a case here fails.
func TestAChatChangeIsBoundToWhatItWasShownAgainst(t *testing.T) {
	t.Parallel()
	read := reader(assistanttest.World())
	update, _ := catalog.Lookup("update_chat_room")
	p, err := update.Preview(t.Context(), read, wednesday, assistanttest.ProposalArgs["update_chat_room"])
	if err != nil {
		t.Fatal(err)
	}
	bound, err := proposal.ParseRevision(p.SourceRevision)
	if err != nil || bound.Kind != proposal.RevisionRoom || bound.ID != assistanttest.RecordID {
		t.Fatalf("a room's change binds %q (%v), want the room", p.SourceRevision, err)
	}
	spoken := chatWorld(nil, nil)
	spoken[roomPath].(map[string]any)["revision"] = 9
	spoken[roomPath].(map[string]any)["message_seq"] = 13
	reordered := chatWorld(nil, nil)
	members := reordered[roomPath].(map[string]any)["members"].([]any)
	members[0], members[1] = members[1], members[0]
	for name, world := range map[string]map[string]any{
		"unchanged":                         assistanttest.World(),
		"a message said in it":              spoken,
		"its members read in another order": reordered,
	} {
		if now, err := catalog.Revision(t.Context(), reader(world), p.SourceRevision); err != nil ||
			now != p.SourceRevision {
			t.Errorf("a room %s re-reads as %q (%v), want the revision it was shown at %q",
				name, now, err, p.SourceRevision)
		}
	}
	joined := chatWorld(nil, nil)
	joined[roomPath].(map[string]any)["members"] = append(
		joined[roomPath].(map[string]any)["members"].([]any), map[string]any{"handle": "engineer"})
	refollowed := chatWorld(nil, nil)
	refollowed[roomPath].(map[string]any)["members"].([]any)[0].(map[string]any)["follow_all"] = false
	for name, world := range map[string]map[string]any{
		"whose topic moved": chatWorld(func(room map[string]any) { room["topic"] = "Monday" }, nil),
		"archived": chatWorld(func(room map[string]any) {
			room["archived_at"] = "2031-04-02T09:00:00Z"
		}, nil),
		"somebody joined":                   joined,
		"whose member follows it otherwise": refollowed,
	} {
		if now, err := catalog.Revision(t.Context(), reader(world), p.SourceRevision); err != nil ||
			now == p.SourceRevision {
			t.Errorf("a room %s re-reads as %q (%v), the revision it was shown at", name, now, err)
		}
	}

	edit, _ := catalog.Lookup("edit_chat_message")
	p, err = edit.Preview(t.Context(), read, wednesday, assistanttest.ProposalArgs["edit_chat_message"])
	if err != nil {
		t.Fatal(err)
	}
	if want := "message:" + assistanttest.RecordID + "/" + assistanttest.RecordID + "@1:42"; p.SourceRevision != want {
		t.Errorf("an edit binds %q, want the message at its position %q", p.SourceRevision, want)
	}
	if now, err := catalog.Revision(t.Context(), reader(spoken), p.SourceRevision); err != nil ||
		now != p.SourceRevision {
		t.Errorf("a message whose room was spoken in re-reads as %q, %v", now, err)
	}
	edited := chatWorld(nil, func(root map[string]any) {
		root["position"] = map[string]any{"stream": "chat", "generation": 1, "seq": 43}
	})
	if now, err := catalog.Revision(t.Context(), reader(edited), p.SourceRevision); err != nil ||
		now == p.SourceRevision {
		t.Errorf("a message edited since re-reads as %q, %v", now, err)
	}

	gone := assistanttest.World()
	delete(gone, roomPath)
	delete(gone, threadPath)
	for _, tool := range []string{"update_chat_room", "edit_chat_message"} {
		write, _ := catalog.Lookup(tool)
		p, err := write.Preview(t.Context(), read, wednesday, assistanttest.ProposalArgs[tool])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.Revision(t.Context(), reader(gone), p.SourceRevision); !errors.Is(err,
			proposal.ErrGone) {
			t.Errorf("%s's object gone re-reads as %v, want gone", tool, err)
		}
	}
}

// A CHAT CARD NAMES THE ROOM AND WHO READS IT (D09).
//
// A post names the room and who will read it (a private room's members by
// name, the company for a public one); a closed room refuses a post before
// any card. A room named "#launch" is read by that name and written by the
// id the read answered. A reply quotes its message, a direct message names
// everyone it reaches, an edit shows old beside new words, a delete the
// redacted words it takes down, a leave the person going; delete and leave
// are destructive. A message already taken back refuses an edit and a delete,
// and somebody else's refuses an edit. Mutation: name the room by its id,
// send the call's name for the room's id, show the call's words for the
// stored ones, or draw a delete or leave as ordinary, and a case here fails.
func TestAChatCardNamesTheRoomAndWhoReadsIt(t *testing.T) {
	t.Parallel()
	preview := func(name string, world map[string]any, args map[string]any) (proposal.Preview, error) {
		tool, _ := catalog.Lookup(name)
		if args == nil {
			args = assistanttest.ProposalArgs[name]
		}
		return tool.Preview(t.Context(), reader(world), wednesday, args)
	}

	// WHOM IT WOULD REACH is the post's own decision run dry, read from
	// the room's reach: pm follows the room whole.
	p, err := preview("post_chat_message", assistanttest.World(), nil)
	if err != nil || p.Target != "#launch" || rows(p)["room"].To.Text() != "#launch" ||
		rows(p)["body"].To.Text() != "Ship it on Friday." ||
		rows(p)["reaches"].To.Text() != "Product manager following every message" ||
		!slices.Equal(chatTexts(p.Audience), []string{"Product manager", "Ada Lovelace"}) {
		t.Errorf("a post previews %+v, %v", p, err)
	}
	public := chatWorld(func(room map[string]any) { room["kind"] = "public" }, nil)
	if p, err := preview("post_chat_message", public, nil); err != nil ||
		!slices.Equal(chatTexts(p.Audience), []string{"The whole company"}) {
		t.Errorf("a post in a public room names %q, %v", chatTexts(p.Audience), err)
	}
	archived := chatWorld(func(room map[string]any) {
		room["archived_at"] = "2031-04-01T09:00:00Z"
	}, nil)
	if _, err := preview("post_chat_message", archived, nil); !errors.Is(err,
		catalog.ErrInvalidArguments) {
		t.Errorf("a post in an archived room answered %v", err)
	}
	// A ROOM NAMED AS PEOPLE WRITE IT is read by that name, which the
	// room's read resolves as it resolves an id, and the post is sent to the
	// id that read answered, so the card and the write name one room.
	byName := assistanttest.World()
	for _, path := range []string{"%23launch", "launch", strings.ToUpper(assistanttest.RecordID)} {
		byName["/chatlet/channels/"+path] = byName[roomPath]
	}
	for _, named := range []string{"#launch", "launch", strings.ToUpper(assistanttest.RecordID)} {
		p, err := preview("post_chat_message", byName,
			map[string]any{"channel": named, "body": "Ship it."})
		if err != nil || p.Target != "#launch" ||
			sentArgs(t, p)["channel"] != assistanttest.RecordID {
			t.Errorf("a post to the room %q previews %q sending %v (%v), want #launch "+
				"by its id", named, p.Target, p.Request.Body, err)
		}
	}
	// EVERY CHAT WRITE ON A ROOM takes it by name, and reads the message it
	// is about in the room the name resolved to.
	for _, name := range []string{"reply_in_chat_thread", "edit_chat_message",
		"delete_chat_message", "update_chat_room", "set_chat_room_members",
		"leave_chat_room"} {
		args := maps.Clone(assistanttest.ProposalArgs[name])
		args["channel"] = "#launch"
		p, err := preview(name, byName, args)
		if err != nil || sentArgs(t, p)["channel"] != assistanttest.RecordID {
			t.Errorf("%s in the room #launch sends %s (%v), want the room's id", name,
				p.Request.Body, err)
		}
	}
	// A NAME NO ROOM THE PERSON MAY READ ANSWERS is the read's own not
	// found, as an id is.
	_, err = preview("post_chat_message", byName,
		map[string]any{"channel": "#elsewhere", "body": "Ship it."})
	var refused *catalog.PreviewRefusal
	if !errors.As(err, &refused) || refused.Status != http.StatusNotFound {
		t.Errorf("a post to a room nobody it may read is called answered %v", err)
	}

	if p, err := preview("reply_in_chat_thread", assistanttest.World(), nil); err != nil ||
		rows(p)["reply_to"].To.Text() != "Product manager: The old words." ||
		rows(p)["reaches"].To.Text() != "Product manager following every message" {
		t.Errorf("a reply previews %+v, %v", p, err)
	}
	// A DRAFT THAT WOULD REACH NO AGENT SAYS SO, and why, before the person
	// approves a message nobody will answer.
	quiet := assistanttest.World()
	quiet[roomPath+"/reach"] = map[string]any{"channel_id": assistanttest.RecordID,
		"reach": map[string]any{}, "quiet": "no_agent"}
	if p, err := preview("post_chat_message", quiet, nil); err != nil ||
		!strings.HasPrefix(rows(p)["reaches"].To.Text(), "No agent.") {
		t.Errorf("a post that reaches no agent previews %q, %v", rows(p)["reaches"].To.Text(), err)
	}
	if p, err := preview("send_direct_message", assistanttest.World(), nil); err != nil ||
		!slices.Equal(chatTexts(rows(p)["to"].Items), []string{"Ada Lovelace"}) ||
		!slices.Equal(chatTexts(p.Audience), []string{"Product manager", "Ada Lovelace"}) {
		t.Errorf("a direct message previews %+v, %v", p, err)
	}

	p, err = preview("edit_chat_message", assistanttest.World(), nil)
	if body := rows(p)["body"]; err != nil || body.Kind != wire.ChangeChanged ||
		body.From.Text() != "The old words." || body.To.Text() != "The new words." {
		t.Errorf("an edit previews %+v, %v", p.Changes, err)
	}
	if _, shown := rows(p)["links"]; shown {
		t.Error("an edit that leaves the links alone shows them changing")
	}
	theirs := chatWorld(nil, func(root map[string]any) {
		root["message"].(map[string]any)["author"] = "ada"
	})
	if _, err := preview("edit_chat_message", theirs, nil); !errors.Is(err,
		catalog.ErrInvalidArguments) || !strings.Contains(err.Error(), "Ada Lovelace (ada) wrote") {
		t.Errorf("an edit of somebody else's message answered %v", err)
	}

	secret := "ghp_" + strings.Repeat("c", 36)
	leaked := chatWorld(nil, func(root map[string]any) {
		root["message"].(map[string]any)["body"] = "The key is " + secret
	})
	p, err = preview("delete_chat_message", leaked, nil)
	if body := rows(p)["body"]; err != nil || body.Kind != wire.ChangeRemoved ||
		strings.Contains(body.From.Text(), secret) ||
		!strings.Contains(body.From.Text(), "[REDACTED") {
		t.Errorf("a delete previews %+v, %v", p.Changes, err)
	}
	if links := rows(p)["links"]; links.Kind != wire.ChangeRemoved ||
		!slices.Equal(chatTexts(links.FromItems), []string{"https://example.com/plan"}) {
		t.Errorf("a delete takes down the links as %+v", links)
	}
	if p.Risk != wire.RiskDestructive ||
		p.Summary.Text() != "This deletes the message Product manager wrote in #launch, for "+
			"everyone who can read it." {
		t.Errorf("a delete leads with %q at risk %q", p.Summary.Text(), p.Risk)
	}
	taken := chatWorld(nil, func(root map[string]any) {
		message := root["message"].(map[string]any)
		message["body"], message["deleted_at"] = "", "2031-04-02T09:00:00Z"
	})
	for _, name := range []string{"edit_chat_message", "delete_chat_message"} {
		if _, err := preview(name, taken, nil); !errors.Is(err, catalog.ErrInvalidArguments) {
			t.Errorf("%s of a message taken back answered %v", name, err)
		}
	}

	p, err = preview("leave_chat_room", assistanttest.World(), nil)
	if err != nil || rows(p)["member"].From.Text() != "Product manager" ||
		!slices.Equal(chatTexts(p.Audience), []string{"Ada Lovelace"}) ||
		!strings.Contains(p.Note.Text(), "no longer read") ||
		p.Summary.Text() != "This removes you from #launch." || p.Risk != wire.RiskDestructive {
		t.Errorf("leaving previews %+v, %v", p, err)
	}
}

// chatTexts are phrases as their words.
func chatTexts(phrases []wire.Phrase) []string {
	out := make([]string, 0, len(phrases))
	for _, p := range phrases {
		out = append(out, p.Text())
	}
	return out
}

// chatRefs are every record a preview's card names: in its rows, its summary,
// its note and its audience.
func chatRefs(p proposal.Preview) []wire.Ref {
	var out []wire.Ref
	add := func(phrases ...wire.Phrase) {
		for _, ph := range phrases {
			out = append(out, ph.Refs()...)
		}
	}
	for _, c := range p.Changes {
		add(c.From, c.To)
		add(c.Items...)
		add(c.FromItems...)
	}
	add(p.Summary, p.Note)
	add(p.Audience...)
	return out
}

// A CHAT IS HANDED OVER TO ONE SEAT, BY NAME, AND NEVER TO THE PERSON
// THEMSELVES. The card says who it goes on with, in its title, its rows and who
// can read it, shows the whole message, and its button says approving takes the
// person there; the write is the direct message that opens the conversation, its
// recipients the one seat. Mutation: send `to` as the bare handle, drop the
// refusal of the person's own seat, or name the target by its handle.
func TestAChatIsHandedOverToOneSeat(t *testing.T) {
	t.Parallel()
	handOver, _ := catalog.Lookup(catalog.HandOverTool)
	preview := func(to string) (proposal.Preview, error) {
		return handOver.Preview(t.Context(), reader(assistanttest.World()), wednesday,
			map[string]any{"to": to, "body": "Find out why checkout is slow."})
	}
	p, err := preview("engineer")
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Continue with Backend engineer" || p.Target != "Backend engineer" ||
		p.ApproveLabel != "Approve and continue there" ||
		rows(p)["to"].To.Text() != "Backend engineer" ||
		rows(p)["body"].To.Text() != "Find out why checkout is slow." ||
		!slices.Equal(chatTexts(p.Audience), []string{"Product manager", "Backend engineer"}) {
		t.Errorf("handing a chat over previews %+v", p)
	}
	if p.Request.Path != "/operator/act/send_dm" || !reflect.DeepEqual(sentArgs(t, p),
		map[string]any{"to": []any{"engineer"}, "body": "Find out why checkout is slow."}) {
		t.Errorf("handing a chat over sends %s %s", p.Request.Path, p.Request.Body)
	}
	if _, err := preview("pm"); !errors.Is(err, catalog.ErrInvalidArguments) ||
		!strings.Contains(err.Error(), "Product manager (pm) is this person's own seat") {
		t.Errorf("a chat handed over to the person themselves answered %v", err)
	}
}

// A DIRECT MESSAGE'S RECEIPT NAMES ITS CONVERSATION, AND ONLY A CHAT HANDED OVER
// TAKES THE PERSON THERE: the card links whom it was said to at the conversation
// the write opened, and the one the person was told would take them there
// carries its address to open. An answer naming no conversation names the people
// alone and opens nothing. Mutation: open the conversation of an ordinary direct
// message, or link the name to the seat.
func TestAReceiptTakesThePersonWhereAHandOverSaid(t *testing.T) {
	t.Parallel()
	const conversation = "0199c0de-0000-7000-8000-0000000000aa"
	for tool, want := range map[string]struct {
		said  string
		opens bool
	}{
		"send_direct_message": {"Sent to Backend engineer", false},
		catalog.HandOverTool:  {"Continues with Backend engineer", true},
	} {
		write, _ := catalog.Lookup(tool)
		got := write.Receipt("Backend engineer", map[string]any{"channel": conversation})
		refs := got.Summary.Refs()
		if got.Summary.Text() != want.said || len(refs) != 1 || refs[0].Open == nil ||
			refs[0].Kind != wire.ResourceRoom || refs[0].Open.Href != "#/chatlet/"+conversation {
			t.Errorf("%s's receipt is %q naming %+v", tool, got.Summary.Text(), refs)
		}
		if (got.Open != nil) != want.opens || got.Open != nil && *got.Open != *refs[0].Open {
			t.Errorf("%s's receipt opens %+v, want %v", tool, got.Open, want.opens)
		}
		bare := write.Receipt("Backend engineer", map[string]any{})
		if bare.Summary.Text() != want.said || len(bare.Summary.Refs()) != 0 || bare.Open != nil {
			t.Errorf("%s's receipt with no conversation is %+v", tool, bare)
		}
	}
}

// A CHAT CARD NAMES ITS ROOM AND ITS PEOPLE AS RECORDS: the room by its id,
// every author, member, recipient and reader a seat by its chart name, linked.
// Mutation: name a seat by its handle, or write it into a sentence's words.
func TestAChatCardNamesItsRoomAndItsPeopleAsRecords(t *testing.T) {
	t.Parallel()
	names := map[string]string{"pm": "Product manager", "ada": "Ada Lovelace",
		"engineer": "Backend engineer"}
	roomHref := "#/chatlet/" + assistanttest.RecordID
	for tool, want := range map[string]struct {
		room  int
		seats []string
	}{
		// How often the card names the room, and whom it names, in order.
		"post_chat_message":     {1, []string{"pm", "pm", "ada"}},
		"reply_in_chat_thread":  {1, []string{"pm", "pm", "pm", "ada"}},
		"send_direct_message":   {0, []string{"ada", "ada", "pm", "ada"}},
		"hand_over_chat":        {0, []string{"engineer", "engineer", "pm", "engineer"}},
		"edit_chat_message":     {1, []string{"pm", "pm", "ada"}},
		"delete_chat_message":   {2, []string{"pm", "pm", "pm", "ada"}},
		"update_chat_room":      {2, []string{"pm", "ada"}},
		"set_chat_room_members": {3, []string{"engineer", "ada", "ada", "pm", "engineer"}},
		"leave_chat_room":       {3, []string{"pm", "ada"}},
	} {
		write, _ := catalog.Lookup(tool)
		p, err := write.Preview(t.Context(), reader(assistanttest.World()), wednesday,
			assistanttest.ProposalArgs[tool])
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		rooms := 0
		var seats []string
		for _, r := range chatRefs(p) {
			switch r.Kind {
			case wire.ResourceRoom:
				rooms++
				if r.ID != assistanttest.RecordID || r.Name != "#launch" || r.Open == nil ||
					r.Open.Href != roomHref {
					t.Errorf("%s names the room as %+v (open %+v)", tool, r, r.Open)
				}
			case wire.ResourceSeat:
				seats = append(seats, r.ID)
				if r.Name != names[r.ID] || r.Open == nil ||
					r.Open.Href != "#/company/org/seats/"+r.ID {
					t.Errorf("%s names the seat %s as %q (open %+v), want %q linked to the seat",
						tool, r.ID, r.Name, r.Open, names[r.ID])
				}
			default:
				t.Errorf("%s names a %s, which no chat card names", tool, r.Kind)
			}
		}
		if rooms != want.room || !slices.Equal(seats, want.seats) {
			t.Errorf("%s names the room %d times and the seats %q, want %d and %q", tool,
				rooms, seats, want.room, want.seats)
		}
	}
}
