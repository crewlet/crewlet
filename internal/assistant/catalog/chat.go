package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/proposal"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

// THE COMPANY'S OWN CHAT: the reads that draw it as the chat screen does
// ([chatReads]), and the writes a person makes in a room, each executing as
// the chat gesture the dashboard's controls send on the act route, so one
// code path serves a prepared message and a typed one.
//
// A CHAT GESTURE IS A CALL, NOT A RESOURCE. The generic change cannot show
// which room an id names, who reads it, whom a membership list leaves out or
// which words an edit replaces. So a gesture whose effect turns on what the
// room or message holds is a write of its own, its preview reading the room
// (`GET /chatlet/channels/{channel_id}`) or message as the person (ADR-0051).
// The other gestures touch only what their call names, so the generic card
// shows all of them.

// A chat write names the room as people do and who will read it; binds the
// room as shown or the message's position (NOT the room's `revision`, which
// every message moves) so a stale approval is refused; states a membership
// whole, refusing a removal not named in `removes` (ADR-0055); and is
// destructive ([wire.RiskDestructive]) when it takes something away. People
// are named by handle or seat name ([Tool.Names]); a member the chart no
// longer lists is kept as the room holds them ([DirMember]).
//
// EVERY TEXT A CHAT CARD SHOWS PASSES redact.Secrets: a room is where a
// credential gets pasted, and taking such a message down must not copy it
// into the conversation's record.

// The reads of one room (internal/api's named reads): the room and a thread in
// it, which a chat write's preview reads too, and its transcript.
const (
	chatRoomRoute = "GET /chatlet/channels/{channel_id}"
	// chatThreadRoute is also how ONE MESSAGE is read: a thread is addressed
	// by the message it hangs off, and a read of any message's own id answers
	// that message as its root, which is how the chat tools themselves read
	// whose words a message is before an edit or a delete.
	chatThreadRoute = "GET /chatlet/channels/{channel_id}/threads/{root_id}"
	// chatReachRoute is whom a draft would reach, which a post's and a
	// reply's preview read: the post's own decision run dry.
	chatReachRoute = "GET /chatlet/channels/{channel_id}/reach"
)

// The bounds a chat write's arguments are held to. They are internal/chatlet's
// own, which this package may not import (a domain's writer), so they are
// copied here and held equal to the domain's by internal/agent/builtin's
// catalogue walk: a call the schema admits is within every bound the room
// holds it to. What a link is, the room decides, and the schema says it
// ([chatLinkShape]).
const (
	chatBodyBytes    = 32 << 10 // chatlet.MaxBody
	chatTopicChars   = 250      // chatlet.MaxTopic, in characters
	chatPurposeChars = 250      // chatlet.MaxPurpose, in characters
	chatLinks        = 8        // chatlet.MaxLinks
	chatLinkBytes    = 2 << 10  // chatlet.MaxLinkBytes
	chatMembers      = 1000     // chatlet.MaxMembers
	// chatDirectOthers is everybody a direct message reaches beside the
	// person, whom chatlet.MaxDMParticipants counts as well.
	chatDirectOthers = 7
	// chatChannelWakes is how many agents one `@channel` asks.
	chatChannelWakes = 32 // chatlet.MaxCollectiveRecipients
)

// chatWakes is who a person's chat message wakes, said in the tool a model
// reaches for when the question is whether an agent will see a message: the
// one that posts it.
//
// STATED, because a model left to guess says what it would expect of a person
// in a room: that the agents there "read the room on their next turn". They do
// not. An agent hears a message only when the routing wakes it, and one that
// is not woken never reads it later, so a person told otherwise waits on an
// answer nobody owes them. The rules are internal/chatlet's routing
// (`Resolve`), which a person's message reaches through the same write the
// chat screen makes.
var chatWakes = fmt.Sprintf("It wakes each agent it names with @handle, or all of them for "+
	"@channel (up to %d); naming only people wakes no agent. If it names nobody, it wakes "+
	"whoever follows the whole room and, where that is no agent, one to answer: the unit's "+
	"lead or the most senior. An agent it did not wake never reads it later.", chatChannelWakes)

// roomName is the name ref gives a room as people write it, normalised as the
// room's questions read it (without its "#", in lower case: internal/chatlet's
// RoomRef), or "" where ref names it by its id or names nothing.
func roomName(ref string) string {
	name := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ref), "#")))
	if name == "" || opaqueID(name) {
		return ""
	}
	return name
}

// roomWhere is where a read of the room ref names is, as its step and its
// card's title say it ([cards.Room.Where]): by the name the call wrote, else
// as o says the room the id names, a direct conversation by its people; "" where
// neither can say it.
func roomWhere(ref string, o cards.Options) string {
	if name := roomName(ref); name != "" {
		return cards.Room{Name: name}.Where()
	}
	if strings.TrimSpace(ref) == "" || o.Room == nil {
		return ""
	}
	if r, ok := o.Room(strings.TrimSpace(ref)); ok {
		return r.Where()
	}
	return ""
}

// chatWrites are the chat writes, in the order a model meets them: what the
// person says, then what they change about a room.
func chatWrites() []Tool {
	room := text("By its name (#launch) or its id.", nameBytes)
	links := linkList(fmt.Sprintf("Up to %d.", chatLinks))
	members := chatWrite("set_chat_room_members", authz.ActionChatMembers, true,
		"change who is in a chat room",
		"Propose a chat room's whole membership. Read the room first (GET "+
			"/chatlet/channels/{channel_id}) and send everybody who stays as well as anybody new.",
		object([]string{"channel", "members"}, map[string]*schema{
			"channel": room,
			"members": {kind: "array", description: "Everybody in the room after the change. One " +
				"given without follow_all keeps how they follow it.", maxItems: chatMembers,
				items: object([]string{"handle"}, map[string]*schema{
					"handle":     text("A seat's handle or name.", nameBytes),
					"follow_all": flag("Every message reaches them, named or not."),
				})},
			RemovesArgument: names("Whom the person asked to take out, by handle or name. "+
				"Anybody else left out of members refuses the change.", chatMembers),
		}))
	// A MEMBERSHIP NAMES WHO THE ROOM HOLDS, which may be a seat the chart no
	// longer lists: kept as written, for the preview to decide against the
	// room ([DirMember]).
	members.Names = map[string]Directory{"members": DirMember, RemovesArgument: DirMember}
	// `removes` ADMITS A REMOVAL AND IS NEVER SENT: the membership the
	// request states is the whole of it, and a member it leaves out is the
	// removal.
	membersTool := string(authz.ActionChatMembers)
	members.Build = func(a map[string]any) (exec.Request, error) {
		sent := maps.Clone(a)
		delete(sent, RemovesArgument)
		return act(membersTool, Args(sent))
	}
	direct := chatWrite("send_direct_message", authz.ActionChatDirect, false,
		"send direct messages",
		"Propose a direct message, opening the conversation if it is not open yet.",
		object([]string{"to", "body"}, map[string]*schema{
			"to": names(fmt.Sprintf("Handles or names, up to %d.", chatDirectOthers),
				chatDirectOthers),
			"body":  text("Markdown.", chatBodyBytes),
			"links": links,
		}))
	direct.Names = map[string]Directory{"to": DirSeat}
	direct.Receipt = conversationReceipt("Sent to ", false)
	handOver := chatWrite(HandOverTool, authz.ActionChatDirect, false, "send direct messages",
		"Propose that this chat goes on with the agent, or the colleague, whose work it is: a "+
			"direct message to them from this person, who is then taken to that conversation.",
		object([]string{"to", "body"}, map[string]*schema{
			"to": text("A seat's handle or name.", nameBytes),
			"body": text("What this person wants, in their own words, then what you found that "+
				"helps. Markdown, written as them.", chatBodyBytes),
		}))
	handOver.Names = map[string]Directory{"to": DirSeat}
	handOver.Receipt = conversationReceipt("Continues with ", true)
	handOver.Build = func(a map[string]any) (exec.Request, error) {
		return act(string(authz.ActionChatDirect), Args{"to": []string{Args(a).String("to")},
			"body": Args(a).String("body")})
	}
	return []Tool{
		chatWrite("post_chat_message", authz.ActionChatPost, false, "post in chat rooms",
			"Propose a message in a chat room; answer one with reply_in_chat_thread. "+chatWakes,
			object([]string{"channel", "body"}, map[string]*schema{
				"channel": room,
				"body":    text("Markdown. @handle tells somebody.", chatBodyBytes),
				"links":   links,
			})),
		chatWrite("reply_in_chat_thread", authz.ActionChatReply, false, "reply in chat threads",
			"Propose a reply to a chat message, in its thread. It wakes each agent it names with "+
				"@handle; if it names nobody, whoever started the thread and, as news, the "+
				"others in it.",
			object([]string{"channel", "reply_to", "body"}, map[string]*schema{
				"channel":  room,
				"reply_to": text("The id of the message it answers.", nameBytes),
				"body":     text("Markdown. @handle tells somebody.", chatBodyBytes),
				"links":    links,
			})),
		direct,
		handOver,
		chatWrite("edit_chat_message", authz.ActionChatEdit, true, "edit chat messages",
			"Propose new words for a chat message the person wrote. Only somebody they newly "+
				"name is told.",
			object([]string{"channel", "message_id", "body"}, map[string]*schema{
				"channel":    room,
				"message_id": text("", nameBytes),
				"body":       text("The whole new message, in Markdown.", chatBodyBytes),
				"links":      linkList("The whole new list: empty removes them, left out keeps them."),
			})),
		chatWrite("delete_chat_message", authz.ActionChatDelete, true, "delete chat messages",
			"Propose taking a chat message back, for good. Its words go; its place in the thread "+
				"stays.",
			object([]string{"channel", "message_id"}, map[string]*schema{
				"channel":    room,
				"message_id": text("", nameBytes),
			})),
		chatWrite("update_chat_room", authz.ActionChatUpdate, true, "change chat rooms",
			"Propose a chat room's new topic or purpose, or archiving or reopening it.",
			object([]string{"channel"}, map[string]*schema{
				"channel": room,
				"topic": chars("What is discussed now; empty clears it.",
					chatTopicChars),
				"purpose": chars("What the room is for; empty clears it.",
					chatPurposeChars),
				"archived": flag("true closes it to new messages, false reopens it."),
			})),
		members,
		chatWrite("leave_chat_room", authz.ActionChatLeave, false, "leave chat rooms",
			"Propose taking the person out of a chat room. Only a member can add them back to a "+
				"private one.",
			object([]string{"channel"}, map[string]*schema{"channel": room})),
	}
}

// linkList is a message's links as a chat write takes them: at most
// [chatLinks], each as long as a room takes one, which is far longer than a
// name ([names]): an address with its query is often past a hundred bytes.
// Its description ends with what a link is ([chatLinkShape]).
func linkList(description string) *schema {
	return &schema{kind: "array", description: description + " " + chatLinkShape,
		maxItems: chatLinks, items: &schema{kind: "string", maxLen: chatLinkBytes}}
}

// chatLinkShape is what a room takes as a link, as a model is told it: an
// absolute address in one of internal/chatlet's LinkSchemes. The room refuses
// any other only when the approved write reaches it, so this is where the
// model learns the rule before a person sees the card. internal/agent/builtin's
// catalogue walk holds it to that set.
const chatLinkShape = "Each a whole absolute address: http://, https:// or mailto:."

// chatWrite is a chat write: a write on the act route whose preview names who
// reads the result, since every chat write lands in front of the room's
// readers (D09).
func chatWrite(name string, verb authz.Action, destructive bool, phrase, description string,
	s *schema) Tool {
	t := write(name, verb, destructive, phrase, description, s)
	t.ChangesVisibility = true
	return t
}

// room is a chat room as its read answers it.
type room struct {
	id, kind, name, topic, purpose string
	archived                       bool
	members                        []roomMember
}

// roomMember is one member of a room: as its read answers them, or as a
// membership change leaves them.
type roomMember struct {
	handle    string
	followAll bool
}

// readRoom reads one room through the grant, named as the call names it: by
// its name as people write it ("#launch") or by its id, which the room's read
// resolves by the one rule every surface reads a typed room by. A room the
// person may not read is the route's own not found, which is what it answers
// for a room nobody holds too.
//
// THE ID IT ANSWERS IS WHAT THE WRITE IS SENT WITH ([roomRequest]) and what
// the change is bound to, so a name is resolved once, here, and the card and
// the write name one room.
func readRoom(ctx context.Context, read proposal.Read, ref string) (room, error) {
	if strings.TrimSpace(ref) == "" {
		return room{}, fmt.Errorf("%w: channel names no room", ErrInvalidArguments)
	}
	doc, err := readGet(ctx, read, chatRoomRoute, map[string]string{"channel_id": ref}, nil)
	if err != nil {
		return room{}, err
	}
	out := room{id: value(doc, "channel.id"), kind: value(doc, "channel.kind"),
		name: value(doc, "channel.name"), topic: value(doc, "channel.topic"),
		purpose:  value(doc, "channel.purpose"),
		archived: value(doc, "channel.archived_at") != ""}
	if out.id == "" {
		return room{}, fmt.Errorf("%w: the room was answered without its id to bind the "+
			"change to", ErrPreviewRead)
	}
	list, _ := cards.Lookup(doc, "members").([]any)
	for _, m := range list {
		out.members = append(out.members, roomMember{handle: value(m, "handle"),
			followAll: value(m, "follow_all") == "true"})
	}
	return out, nil
}

// readByAll reports a room anybody in the company may read (internal/chatlet's
// Visible): a public room and a unit's. Every other kind is read by its
// members alone.
func (r room) readByAll() bool { return r.kind == "public" || r.kind == "unit" }

// direct reports a direct conversation, which is the people in it.
func (r room) direct() bool { return r.kind == "dm" || r.kind == "group" }

// called is how a card names the room: #launch for a named room, and what it
// is for one with no name, whose readers the card names beside it.
func (r room) called() string {
	switch {
	case r.name != "":
		return "#" + r.name
	case r.direct():
		return "Direct conversation"
	}
	return "Unnamed room"
}

// ref is the room as a card names it: a record linked to the room.
func (r room) ref() wire.Phrase { return naming(wire.ResourceRoom, r.id, r.called()) }

// handles are the room's members' handles.
func (r room) handles() []string { return handlesOf(r.members) }

// member reports whether handle is in the room.
func (r room) member(handle string) bool {
	return slices.ContainsFunc(r.members, func(m roomMember) bool { return m.handle == handle })
}

// readers are who reads the room once a write leaves members in it, as a card
// names them (D09): the whole company for a room anybody may read, and
// otherwise the members, each a seat.
func (r room) readers(seats company, members []string) []wire.Phrase {
	if r.readByAll() {
		return []wire.Phrase{seats.audience(string(artifacts.AudienceCompany))}
	}
	return namedOnCard(seats, members)
}

// bound is the revision a change of the room binds: the room as a card shows
// it, its settings and its whole membership, as a digest
// ([proposal.RevisionRoom]).
//
// WHAT THE CARD SHOWS, AND NOT THE ROOM'S `revision`. That number is the
// room's own log revision taken with its high-water mark, and every message
// said in the room moves the mark, so a change bound to it would go stale
// whenever anybody spoke. What a chat write is shown against is the room's
// settings (a topic it replaces, an archive it moves) and who reads it (the
// audience it names, the members it replaces), and those move only when
// somebody changes them.
func (r room) bound() string {
	type member struct {
		Handle    string `json:"handle"`
		FollowAll bool   `json:"follow_all"`
	}
	shown := struct {
		Topic    string   `json:"topic"`
		Purpose  string   `json:"purpose"`
		Archived bool     `json:"archived"`
		Members  []member `json:"members"`
	}{Topic: r.topic, Purpose: r.purpose, Archived: r.archived, Members: []member{}}
	for _, m := range r.members {
		shown.Members = append(shown.Members, member{Handle: m.handle, FollowAll: m.followAll})
	}
	// IN ONE ORDER whatever order the read answered them in, so a room that
	// did not change re-reads as the revision it was shown at.
	slices.SortFunc(shown.Members, func(a, b member) int { return strings.Compare(a.Handle, b.Handle) })
	// Strings and truths, which always encode.
	encoded, _ := json.Marshal(shown)
	sum := sha256.Sum256(encoded)
	return proposal.Revision{Kind: proposal.RevisionRoom, ID: r.id,
		Version: hex.EncodeToString(sum[:16])}.String()
}

// roomRequest is a chat write's request with its room as the room's read
// answered it: by its id, whatever the call named it by, so the write the
// person approves goes to the room the card shows. The call itself was held
// to the tool's schema before anything was read, so a malformed one is
// refused without a read.
func roomRequest(t Tool, args map[string]any, r room) (exec.Request, error) {
	pinned := maps.Clone(args)
	pinned["channel"] = r.id
	return built(t, pinned)
}

// openRoom reads the room a message is posted in, refusing one that takes no
// new messages: a card the person approves only to watch the post refused is
// a change the engine already knew it could not make.
func openRoom(ctx context.Context, read proposal.Read, id string) (room, error) {
	r, err := readRoom(ctx, read, id)
	if err != nil {
		return room{}, err
	}
	if r.archived {
		return room{}, fmt.Errorf("%w: %s is archived, so it takes no new messages. It has "+
			"to be opened again first", ErrInvalidArguments, r.called())
	}
	return r, nil
}

// handlesOf are members' handles, in their order.
func handlesOf(members []roomMember) []string {
	out := make([]string, 0, len(members))
	for _, m := range members {
		out = append(out, m.handle)
	}
	return out
}

// namedOnCard is handles as a card names them: the first [listNamed] each a
// seat, how many more after, and nobody for none.
func namedOnCard(seats company, handles []string) []wire.Phrase {
	if len(handles) == 0 {
		return []wire.Phrase{wire.Plain("Nobody")}
	}
	out := make([]wire.Phrase, 0, min(len(handles), listNamed)+1)
	for i, h := range handles {
		if i == listNamed {
			out = append(out, wire.Plain(fmt.Sprintf("and %d more", len(handles)-listNamed)))
			break
		}
		out = append(out, seats.seat(h))
	}
	return out
}

// andPhrases is phrases as a sentence lists them: "a", "a and b", "a, b and c".
func andPhrases(phrases []wire.Phrase) wire.Phrase {
	var out wire.Phrase
	for i, p := range phrases {
		switch {
		case i == 0:
		case i == len(phrases)-1:
			out = out.Plain(" and ")
		default:
			out = out.Plain(", ")
		}
		out = out.Then(p)
	}
	return out
}

// chatMessage is one chat message as the thread read answers it.
type chatMessage struct {
	room, id, author, body string
	links                  []string
	deleted                bool
	// version is the position of the record that last changed it: what an
	// edit and a delete move, and a reaction does not.
	version string
}

// readMessage reads one message of a room through the grant.
func readMessage(ctx context.Context, read proposal.Read, roomID, id string) (chatMessage, error) {
	doc, err := readGet(ctx, read, chatThreadRoute,
		map[string]string{"channel_id": roomID, "root_id": id},
		// THE MESSAGE ALONE: a thread read answers a page of the replies
		// under it too, which no preview reads.
		url.Values{"limit": {"1"}})
	if err != nil {
		return chatMessage{}, err
	}
	root := cards.Lookup(doc, "root")
	m := chatMessage{room: roomID, id: value(root, "message.id"),
		author: value(root, "message.author"), body: value(root, "message.body"),
		deleted: value(root, "message.deleted_at") != ""}
	generation, seq := value(root, "position.generation"), value(root, "position.seq")
	if m.id == "" || seq == "" {
		return chatMessage{}, fmt.Errorf("%w: the message was answered without its id and "+
			"position to bind the change to", ErrPreviewRead)
	}
	m.version = orDefault(generation, "0") + ":" + seq
	list, _ := cards.Lookup(root, "message.links").([]any)
	for _, l := range list {
		m.links = append(m.links, cards.Text(l))
	}
	return m, nil
}

// bound is the revision a change of the message binds.
func (m chatMessage) bound() string {
	return proposal.Revision{Kind: proposal.RevisionMessage,
		ID: url.PathEscape(m.room) + "/" + url.PathEscape(m.id), Version: m.version}.String()
}

// quote is the message a reply answers, as its card names it: its author, a
// seat, and the words on one line.
func (m chatMessage) quote(seats company) wire.Phrase {
	if m.deleted {
		return seats.seat(m.author).Plain(": a message that was taken back")
	}
	said := strings.Join(strings.Fields(redact.Secrets(m.body)), " ")
	return seats.seat(m.author).Plain(": " + textcut.Within(said, cardLineBytes))
}

// chatRevision re-reads a room's or a message's revision now, for [Revision].
// One gone since its preview, or out of the person's reach, has moved as far
// as anything can ([proposal.ErrGone]).
func chatRevision(ctx context.Context, read proposal.Read, r proposal.Revision) (string, error) {
	now, err := chatRevisionNow(ctx, read, r)
	var refused *PreviewRefusal
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
		return "", proposal.ErrGone
	}
	return now, err
}

// chatRevisionNow reads the room or the message r names, and the revision it
// is at now.
func chatRevisionNow(ctx context.Context, read proposal.Read, r proposal.Revision) (string, error) {
	if r.Kind == proposal.RevisionRoom {
		at, err := readRoom(ctx, read, r.ID)
		if err != nil {
			return "", err
		}
		return at.bound(), nil
	}
	roomPart, messagePart, _ := strings.Cut(r.ID, "/")
	roomID, roomErr := url.PathUnescape(roomPart)
	messageID, messageErr := url.PathUnescape(messagePart)
	if roomErr != nil || messageErr != nil || roomID == "" || messageID == "" {
		return "", fmt.Errorf("%w: revision %s names no message", proposal.ErrInvalid,
			r.String())
	}
	m, err := readMessage(ctx, read, roomID, messageID)
	if err != nil {
		return "", err
	}
	return m.bound(), nil
}

// said adds what a message says: its words, and the links it points at.
func (c *changes) said(a Args) {
	c.move("body", "Message", "", redact.Secrets(a.String("body")))
	if row, ok := proposal.List("links", "Links", nil, redactAll(a.Strings("links"))); ok {
		*c = append(*c, row)
	}
}

// redactAll is values, each through redact.Secrets.
func redactAll(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		out = append(out, redact.Secrets(v))
	}
	return out
}

func chatPostPreview(t Tool) proposal.Previewer {
	return func(ctx context.Context, read proposal.Read, _ time.Time, args map[string]any) (proposal.Preview, error) {
		if _, err := built(t, args); err != nil {
			return proposal.Preview{}, err
		}
		a := Args(args)
		seats, err := companyOf(ctx, read)
		if err != nil {
			return proposal.Preview{}, err
		}
		r, err := openRoom(ctx, read, a.String("channel"))
		if err != nil {
			return proposal.Preview{}, err
		}
		req, err := roomRequest(t, args, r)
		if err != nil {
			return proposal.Preview{}, err
		}
		reaches, err := readReach(ctx, read, r.id, "", a.String("body"), seats)
		if err != nil {
			return proposal.Preview{}, err
		}
		var c changes
		c.factOf("room", "Room", r.ref())
		c.factOf("reaches", "Reaches", reaches)
		c.said(a)
		return proposal.Preview{Title: "Post in room", Target: r.called(),
			Note: wire.Plain("Everyone it names with @ is told, and so is everyone who " +
				"follows the whole room."),
			ApproveLabel: "Approve and post", Changes: c.rows(), Request: req,
			Audience: r.readers(seats, r.handles()), SourceRevision: r.bound()}, nil
	}
}

func chatReplyPreview(t Tool) proposal.Previewer {
	return func(ctx context.Context, read proposal.Read, _ time.Time, args map[string]any) (proposal.Preview, error) {
		if _, err := built(t, args); err != nil {
			return proposal.Preview{}, err
		}
		a := Args(args)
		seats, err := companyOf(ctx, read)
		if err != nil {
			return proposal.Preview{}, err
		}
		r, err := openRoom(ctx, read, a.String("channel"))
		if err != nil {
			return proposal.Preview{}, err
		}
		req, err := roomRequest(t, args, r)
		if err != nil {
			return proposal.Preview{}, err
		}
		answered, err := readMessage(ctx, read, r.id, a.String("reply_to"))
		if err != nil {
			return proposal.Preview{}, err
		}
		reaches, err := readReach(ctx, read, r.id, answered.id, a.String("body"), seats)
		if err != nil {
			return proposal.Preview{}, err
		}
		var c changes
		c.factOf("room", "Room", r.ref())
		c.factOf("reply_to", "Replying to", answered.quote(seats))
		c.factOf("reaches", "Reaches", reaches)
		c.said(a)
		return proposal.Preview{Title: "Reply in thread", Target: r.called(),
			Note: wire.Plain("Everyone in the thread is told, and so is everyone it names " +
				"with @."),
			ApproveLabel: "Approve and reply", Changes: c.rows(), Request: req,
			Audience: r.readers(seats, r.handles()), SourceRevision: r.bound()}, nil
	}
}

// reachReasons are the words a card says why a message reaches a seat in,
// for the reasons a person would not guess from the message alone. A mention,
// a direct message and a reply to the thread the seat started say themselves.
var reachReasons = map[string]string{
	"collective_request": "by @channel",
	"collective":         "by @channel",
	"answerer":           "to answer for the room",
	"reply":              "in the thread",
	"follow":             "following the thread",
	"follow_all":         "following every message",
}

// quietWords are why a draft reaches no agent, as a card says it.
var quietWords = map[string]string{
	"no_agent": "No agent. The room has no agent to answer it; name one with @ to ask " +
		"it.",
	"addressed_to_people": "No agent. It names only people, so it is for them.",
}

// readReach is whom a draft would reach, each a seat with why, read from the
// post's own decision run dry ([chatReachRoute]), so the card says what the
// approved post will do.
func readReach(ctx context.Context, read proposal.Read, roomID, replyTo, body string,
	seats company) (wire.Phrase, error) {

	q := url.Values{"body": {body}}
	if replyTo != "" {
		q.Set("reply_to", replyTo)
	}
	doc, err := readGet(ctx, read, chatReachRoute, map[string]string{"channel_id": roomID}, q)
	if err != nil {
		return nil, err
	}
	if words, ok := quietWords[value(doc, "quiet")]; ok {
		return wire.Plain(words), nil
	}
	list, _ := cards.Lookup(doc, "reach.recipients").([]any)
	if len(list) == 0 {
		return wire.Plain("Nobody"), nil
	}
	out := make([]wire.Phrase, 0, len(list))
	for _, item := range list {
		who := seats.seat(value(item, "handle"))
		if why, ok := reachReasons[value(item, "reason")]; ok {
			who = who.Plain(" " + why)
		}
		out = append(out, who)
	}
	return wire.Join(out, ", "), nil
}

// chatDirectPreview names who a direct message reaches. It reads no room: a
// conversation is the people in it, which the call itself names, so nothing
// it reaches can move before the approval.
func chatDirectPreview(t Tool) proposal.Previewer {
	return func(ctx context.Context, read proposal.Read, _ time.Time, args map[string]any) (proposal.Preview, error) {
		req, err := built(t, args)
		if err != nil {
			return proposal.Preview{}, err
		}
		a := Args(args)
		seats, err := companyOf(ctx, read)
		if err != nil {
			return proposal.Preview{}, err
		}
		viewer, err := readGet(ctx, read, "GET /viewer", nil, nil)
		if err != nil {
			return proposal.Preview{}, err
		}
		self := value(viewer, "handle")
		var others []string
		for _, h := range a.Strings("to") {
			if h != self && !slices.Contains(others, h) {
				others = append(others, h)
			}
		}
		named := seats.seatsOf(others)
		to := wire.Join(named, ", ")
		if len(others) == 0 {
			to = wire.Plain("Only you")
		}
		row := proposal.Fact("to", "To", to)
		if len(named) > 0 {
			row.Items = named
		}
		c := changes{row}
		c.said(a)
		return proposal.Preview{Title: "Send direct message", Target: to.Text(),
			Note:         wire.Plain("Everyone it goes to is told."),
			ApproveLabel: "Approve and send", Changes: c.rows(), Request: req,
			Audience: namedOnCard(seats, append([]string{self}, others...))}, nil
	}
}

// chatHandOverPreview names whose chat it becomes and what they do with it now.
// The person's own seat is nobody to hand it to.
func chatHandOverPreview(t Tool) proposal.Previewer {
	return func(ctx context.Context, read proposal.Read, _ time.Time, args map[string]any) (proposal.Preview, error) {
		req, err := built(t, args)
		if err != nil {
			return proposal.Preview{}, err
		}
		a := Args(args)
		seats, err := companyOf(ctx, read)
		if err != nil {
			return proposal.Preview{}, err
		}
		viewer, err := readGet(ctx, read, "GET /viewer", nil, nil)
		if err != nil {
			return proposal.Preview{}, err
		}
		self, to := value(viewer, "handle"), a.String("to")
		if to == self {
			return proposal.Preview{}, fmt.Errorf("%w: %s is this person's own seat. Name the "+
				"agent or the colleague whose work it is", ErrInvalidArguments, seats.seatName(to))
		}
		name := seats.seat(to)
		c := changes{proposal.Fact("to", "To", name)}
		c.said(a)
		return proposal.Preview{Title: "Continue with " + name.Text(), Target: name.Text(),
			Note: name.Plain(" is told once this is approved.").
				Then(seats.next(ctx, read, to, "answer", " It answers there on its next turn.")),
			ApproveLabel: "Approve and continue there", Changes: c.rows(), Request: req,
			Audience: namedOnCard(seats, []string{self, to})}, nil
	}
}

// conversationReceipt is a direct message's receipt: said, then the people it
// went to, who are what their conversation is called. Where goesOn, the person
// is taken to it.
func conversationReceipt(said string, goesOn bool) func(string, any) wire.Receipt {
	return func(target string, did any) wire.Receipt {
		id := value(did, "channel")
		out := wire.Receipt{Summary: wire.Plain(said).Then(naming(wire.ResourceRoom, id, target))}
		if goesOn && id != "" {
			out.Open = recordRef(wire.ResourceRoom, id, target).Open
		}
		return out
	}
}

func chatEditPreview(t Tool) proposal.Previewer {
	return func(ctx context.Context, read proposal.Read, _ time.Time, args map[string]any) (proposal.Preview, error) {
		if _, err := built(t, args); err != nil {
			return proposal.Preview{}, err
		}
		a := Args(args)
		seats, err := companyOf(ctx, read)
		if err != nil {
			return proposal.Preview{}, err
		}
		viewer, err := readGet(ctx, read, "GET /viewer", nil, nil)
		if err != nil {
			return proposal.Preview{}, err
		}
		r, err := readRoom(ctx, read, a.String("channel"))
		if err != nil {
			return proposal.Preview{}, err
		}
		req, err := roomRequest(t, args, r)
		if err != nil {
			return proposal.Preview{}, err
		}
		m, err := readMessage(ctx, read, r.id, a.String("message_id"))
		if err != nil {
			return proposal.Preview{}, err
		}
		switch {
		case m.deleted:
			return proposal.Preview{}, fmt.Errorf("%w: the message was taken back, so it has "+
				"no words left to edit", ErrInvalidArguments)
		case m.author != value(viewer, "handle"):
			// ONLY ITS AUTHOR REWRITES A MESSAGE, whatever else they may do
			// in the room: an edit puts words in somebody's mouth.
			return proposal.Preview{}, fmt.Errorf("%w: only the person who wrote a message "+
				"can edit it, and %s wrote this one", ErrInvalidArguments,
				seats.seatName(m.author))
		}
		var c changes
		c.factOf("room", "Room", r.ref())
		c.factOf("author", "Written by", seats.seat(m.author))
		c.move("body", "Message", redact.Secrets(m.body), redact.Secrets(a.String("body")))
		if _, given := args["links"]; given {
			row, moved := proposal.List("links", "Links", redactAll(m.links),
				redactAll(a.Strings("links")))
			if moved {
				c = append(c, row)
			}
		}
		if len(c) < 3 {
			return proposal.Preview{}, fmt.Errorf("%w: the edit leaves the message exactly as "+
				"it is", ErrInvalidArguments)
		}
		return proposal.Preview{Title: "Edit message", Target: r.called(),
			Note: wire.Plain("Anybody the new words name with @ who was not named before is " +
				"told. Nobody else is woken again."),
			ApproveLabel: "Approve and edit", Changes: c.rows(), Request: req,
			Audience: r.readers(seats, r.handles()), SourceRevision: m.bound()}, nil
	}
}

func chatDeletePreview(t Tool) proposal.Previewer {
	return func(ctx context.Context, read proposal.Read, _ time.Time, args map[string]any) (proposal.Preview, error) {
		if _, err := built(t, args); err != nil {
			return proposal.Preview{}, err
		}
		a := Args(args)
		seats, err := companyOf(ctx, read)
		if err != nil {
			return proposal.Preview{}, err
		}
		r, err := readRoom(ctx, read, a.String("channel"))
		if err != nil {
			return proposal.Preview{}, err
		}
		req, err := roomRequest(t, args, r)
		if err != nil {
			return proposal.Preview{}, err
		}
		m, err := readMessage(ctx, read, r.id, a.String("message_id"))
		if err != nil {
			return proposal.Preview{}, err
		}
		if m.deleted {
			return proposal.Preview{}, fmt.Errorf("%w: the message is already taken back",
				ErrInvalidArguments)
		}
		var c changes
		c.factOf("room", "Room", r.ref())
		c.factOf("author", "Written by", seats.seat(m.author))
		c.move("body", "Message", redact.Secrets(m.body), "")
		if row, removed := proposal.List("links", "Links", redactAll(m.links), nil); removed {
			c = append(c, row)
		}
		// WHAT GOES LEADS THE CARD, as the generic change's deletion does:
		// the words are blanked for good, so it is destructive.
		return proposal.Preview{Title: "Delete message", Target: r.called(),
			Summary: wire.Plain("This deletes the message ").Then(seats.seat(m.author)).
				Plain(" wrote in ").Then(r.ref()).Plain(", for everyone who can read it."),
			Note: wire.Plain("Its place stays, so a thread under it keeps its first message. " +
				"Nobody is told, and its words cannot be brought back."),
			Risk:         wire.RiskDestructive,
			ApproveLabel: "Approve and delete", Changes: c.rows(), Request: req,
			Audience: r.readers(seats, r.handles()), SourceRevision: m.bound()}, nil
	}
}

func chatRoomPreview(t Tool) proposal.Previewer {
	return func(ctx context.Context, read proposal.Read, _ time.Time, args map[string]any) (proposal.Preview, error) {
		if _, err := built(t, args); err != nil {
			return proposal.Preview{}, err
		}
		a := Args(args)
		seats, err := companyOf(ctx, read)
		if err != nil {
			return proposal.Preview{}, err
		}
		r, err := readRoom(ctx, read, a.String("channel"))
		if err != nil {
			return proposal.Preview{}, err
		}
		req, err := roomRequest(t, args, r)
		if err != nil {
			return proposal.Preview{}, err
		}
		var c changes
		c.factOf("room", "Room", r.ref())
		if _, given := args["topic"]; given {
			c.move("topic", "Topic", redact.Secrets(r.topic), redact.Secrets(a.String("topic")))
		}
		if _, given := args["purpose"]; given {
			c.move("purpose", "Purpose", redact.Secrets(r.purpose),
				redact.Secrets(a.String("purpose")))
		}
		note := wire.Plain("Everyone who can read ").Then(r.ref()).Plain(" sees the change.")
		if archive, given := args["archived"].(bool); given && archive != r.archived {
			c = append(c, proposal.Changed("archived", "State", wire.Plain(roomState(r.archived)),
				wire.Plain(roomState(archive))))
			note = wire.Plain("People can post in ").Then(r.ref()).Plain(" again.")
			if archive {
				note = wire.Plain("Nobody can post in ").Then(r.ref()).Plain(" until it is " +
					"opened again. Everything said in it stays readable and searchable.")
			}
		}
		if len(c) < 2 {
			return proposal.Preview{}, fmt.Errorf("%w: %w: %s already reads exactly this",
				ErrInvalidArguments, proposal.ErrNoChange, r.called())
		}
		return proposal.Preview{Title: "Update room", Target: r.called(), Note: note,
			ApproveLabel: "Approve and update", Changes: c.rows(), Request: req,
			Audience: r.readers(seats, r.handles()), SourceRevision: r.bound()}, nil
	}
}

// roomState is a room's archive as a card shows it.
func roomState(archived bool) string {
	if archived {
		return "Archived"
	}
	return "Open"
}

// chatMembersPreview shows a membership stated whole as the change it makes to
// the room as it is now: who is added, who is removed and whose following
// moves, each one row. A member the call leaves out is a removal only where
// the call names them in `removes` (ADR-0055), and a member given without
// follow_all keeps how they follow the room, which the preview writes into the
// request, so the approved membership is the one the card shows.
func chatMembersPreview(t Tool) proposal.Previewer {
	return func(ctx context.Context, read proposal.Read, _ time.Time, args map[string]any) (proposal.Preview, error) {
		a := Args(args)
		seats, err := companyOf(ctx, read)
		if err != nil {
			return proposal.Preview{}, err
		}
		r, err := readRoom(ctx, read, a.String("channel"))
		if err != nil {
			return proposal.Preview{}, err
		}
		switch {
		case r.kind == "unit":
			return proposal.Preview{}, fmt.Errorf("%w: %s is a unit's own room, and the org "+
				"chart decides who is in it. Change the unit in the company document "+
				"instead", ErrInvalidArguments, r.called())
		case r.direct():
			return proposal.Preview{}, fmt.Errorf("%w: a direct conversation is the people in "+
				"it, so who is in it cannot change. Start a new conversation instead",
				ErrInvalidArguments)
		}
		next, written, faults := membersAfter(r, args["members"])
		// A MEMBER WHO JOINS IS A SEAT ON THE CHART. The turn keeps a handle
		// it cannot place ([DirMember]), because one who stays may be a seat
		// the chart no longer lists; one who joins is not in the room yet, so
		// a handle no seat holds is a guess, refused with the seats as the
		// resolver refuses a name ([match]). EVERY ONE IS NAMED, beside every
		// other fault of the membership, in one refusal (ADR-0059).
		var notes []string
		for i, m := range next {
			if _, seat := seats.seats[m.handle]; !seat && !r.member(m.handle) {
				faults = append(faults, fmt.Errorf("%s.handle: %q is not one of the seats you "+
					"can see", written[i], m.handle))
				notes = []string{choices("seats", seats.entries())}
			}
		}
		if len(faults) > 0 {
			return proposal.Preview{}, refusedFor(faults, notes...)
		}
		var removed []string
		for _, h := range r.handles() {
			if !slices.ContainsFunc(next, func(m roomMember) bool { return m.handle == h }) {
				removed = append(removed, h)
			}
		}
		slices.Sort(removed)
		if refusal := removalsNamed(r, removed, a.Strings(RemovesArgument)); refusal != nil {
			return proposal.Preview{}, refusal
		}
		completed := maps.Clone(args)
		completed["members"] = membersArgument(next)
		req, err := roomRequest(t, completed, r)
		if err != nil {
			return proposal.Preview{}, err
		}
		// THE MEMBERSHIP THE CARD WAS DRAWN FROM rides the write as its
		// expectation, so the tool refuses it in the store's own snapshot if
		// the room's members moved after this read: the approval's re-read of
		// the room ([room.bound]) narrows that window and cannot close it.
		if req.Body, err = withActArg(req.Body, "expected_members",
			membersArgument(r.members)); err != nil {
			return proposal.Preview{}, err
		}
		var c changes
		c.factOf("room", "Room", r.ref())
		for _, m := range next {
			was := slices.IndexFunc(r.members, func(held roomMember) bool {
				return held.handle == m.handle
			})
			switch {
			case was < 0:
				shown := seats.seat(m.handle)
				if m.followAll {
					shown = shown.Plain(following(true))
				}
				c = append(c, proposal.Added("members."+m.handle, "Member", shown, false))
			case r.members[was].followAll != m.followAll:
				// THE SEAT IS THE VALUE, with how it follows the room: a
				// row's label is words, and a seat is drawn as itself.
				c = append(c, proposal.Changed("members."+m.handle, "Member",
					seats.seat(m.handle).Plain(following(r.members[was].followAll)),
					seats.seat(m.handle).Plain(following(m.followAll))))
			}
		}
		var removes []string
		var gone []wire.Phrase
		for _, h := range removed {
			removes = append(removes, seats.seatName(h))
			gone = append(gone, seats.seat(h))
			c = append(c, proposal.Removed("members."+h, "Member", seats.seat(h)))
		}
		if len(c) < 2 {
			return proposal.Preview{}, fmt.Errorf("%w: the change leaves who is in %s exactly "+
				"as it is", ErrInvalidArguments, r.called())
		}
		note := wire.Plain("Anybody in the company can read ").Then(r.ref()).Plain(" either " +
			"way. Its members are told about what is said in it.")
		if !r.readByAll() {
			note = wire.Plain("Only its members can read ").Then(r.ref()).Plain(", so whoever " +
				"is taken out can no longer read it and whoever is added can read all of it.")
		}
		p := proposal.Preview{Title: "Change room members", Target: r.called(), Note: note,
			ApproveLabel: "Approve and change", Changes: c.rows(), Request: req,
			Audience: r.readers(seats, handlesOf(next)), SourceRevision: r.bound(),
			Removes: removes}
		if len(removes) > 0 {
			// WHAT GOES LEADS THE CARD (ADR-0055), as a member the generic
			// change removes does: everyone it takes out, above every row.
			p.Summary = wire.Plain("This removes ").Then(andPhrases(gone)).Plain(" from ").
				Then(r.ref()).Plain(".")
			p.Risk = wire.RiskDestructive
		}
		return p, nil
	}
}

// membersAfter is the membership a call states, in its order, and where the
// call wrote each member (`members[2]`): a member given without follow_all
// keeps how they follow the room now, and a new one follows only what names
// them, as the chat tool reads a bare handle. A member named twice, or by no
// handle, is a fault of the call, which would state two memberships at once;
// EVERY ONE IS A FAULT OF ITS OWN, a blank handle by where it was written and a
// repeated one by every place it was (ADR-0059), and the membership is the
// members the call states once each.
func membersAfter(r room, raw any) ([]roomMember, []string, []error) {
	list, _ := raw.([]any)
	out := make([]roomMember, 0, len(list))
	written := make([]string, 0, len(list))
	var faults []error
	places := map[string][]string{}
	var repeated []string
	for i, e := range list {
		at := fmt.Sprintf("members[%d]", i)
		entry, _ := e.(map[string]any)
		handle := strings.TrimSpace(cards.Text(entry["handle"]))
		if handle == "" {
			faults = append(faults, fmt.Errorf("%s.handle is empty", at))
			continue
		}
		places[handle] = append(places[handle], at)
		switch len(places[handle]) {
		case 1:
		case 2:
			repeated = append(repeated, handle)
			continue
		default:
			continue
		}
		follow, given := entry["follow_all"].(bool)
		if held := slices.IndexFunc(r.members, func(m roomMember) bool {
			return m.handle == handle
		}); !given && held >= 0 {
			follow = r.members[held].followAll
		}
		out = append(out, roomMember{handle: handle, followAll: follow})
		written = append(written, at)
	}
	for _, handle := range repeated {
		faults = append(faults, fmt.Errorf("%s each name %s; name a member once",
			inWords(places[handle]), handle))
	}
	return out, written, faults
}

// membersArgument is a membership as the chat tool takes it, every member's
// following stated, so the request carries exactly the membership the card
// shows.
func membersArgument(members []roomMember) []any {
	out := make([]any, 0, len(members))
	for _, m := range members {
		out = append(out, map[string]any{"handle": m.handle, "follow_all": m.followAll})
	}
	return out
}

// removalsNamed holds a membership's removals to the call's `removes`, as
// [removalCheck] holds a replace's: every member it removes is one the call
// names, and every one it names is one it removes, so the card never warns of
// a removal that will not happen. BOTH FAULTS, EVERY ONE OF EACH, ARE ONE
// REFUSAL (ADR-0059). Its refusals name handles, which is how the model writes
// `removes` back. A MEMBER WHO STAYS AND ONE WHO IS NOT IN THE ROOM ARE TWO
// SENTENCES, as [undeclaredRemoval] says each fault of a replace: each group
// carries a clause of its own ("pm, who stays in #launch"), and two of them
// joined into one list leave the reader to find where the first one ends.
func removalsNamed(r room, removed, declared []string) error {
	var undeclared, stays, absent []string
	for _, h := range removed {
		if !slices.Contains(declared, h) {
			undeclared = append(undeclared, h)
		}
	}
	for _, h := range declared {
		switch {
		case slices.Contains(removed, h):
		case r.member(h):
			stays = append(stays, h)
		default:
			absent = append(absent, h)
		}
	}
	var said, hints []string
	if len(undeclared) > 0 {
		said = append(said, "This would remove "+inWords(undeclared)+" from "+r.called()+".")
		hints = append(hints, "Include them in members to keep them, or list them in "+
			"removes if the person asked for that.")
	}
	if len(stays) > 0 {
		said = append(said, "`removes` names "+inWords(stays)+", who "+staysIn(len(stays))+" "+
			r.called()+".")
	}
	if len(absent) > 0 {
		names := "`removes` names "
		if len(stays) > 0 {
			names = "`removes` also names "
		}
		said = append(said, names+inWords(absent)+", who "+isNotIn(len(absent))+" "+r.called()+".")
	}
	if len(stays) > 0 || len(absent) > 0 {
		hints = append(hints, "List in removes only the members the change takes out.")
	}
	if len(said) == 0 {
		return nil
	}
	return &PreviewRefusal{Status: http.StatusUnprocessableEntity, Refusal: wire.Refusal{
		Code: removalCode, Message: strings.Join(said, " "), Hint: strings.Join(hints, " "),
	}}
}

// staysIn and isNotIn are the verbs a removal refusal says of n members.
func staysIn(n int) string {
	if n == 1 {
		return "stays in"
	}
	return "stay in"
}

func isNotIn(n int) string {
	if n == 1 {
		return "is not in"
	}
	return "are not in"
}

// following is how a member follows a room, as a card says it after the seat.
func following(all bool) string {
	if all {
		return " (follows the whole room)"
	}
	return " (follows only what names them)"
}

func chatLeavePreview(t Tool) proposal.Previewer {
	return func(ctx context.Context, read proposal.Read, _ time.Time, args map[string]any) (proposal.Preview, error) {
		if _, err := built(t, args); err != nil {
			return proposal.Preview{}, err
		}
		a := Args(args)
		seats, err := companyOf(ctx, read)
		if err != nil {
			return proposal.Preview{}, err
		}
		viewer, err := readGet(ctx, read, "GET /viewer", nil, nil)
		if err != nil {
			return proposal.Preview{}, err
		}
		self := value(viewer, "handle")
		r, err := readRoom(ctx, read, a.String("channel"))
		if err != nil {
			return proposal.Preview{}, err
		}
		req, err := roomRequest(t, args, r)
		if err != nil {
			return proposal.Preview{}, err
		}
		switch {
		case r.kind == "unit":
			return proposal.Preview{}, fmt.Errorf("%w: %s is a unit's own room, and the org "+
				"chart decides who is in it. Leaving it would be undone the next time the "+
				"company's configuration is applied", ErrInvalidArguments, r.called())
		case r.direct():
			return proposal.Preview{}, fmt.Errorf("%w: a direct conversation is the people in "+
				"it, so nobody can leave it", ErrInvalidArguments)
		case !r.member(self):
			return proposal.Preview{}, fmt.Errorf("%w: the person is not in %s",
				ErrInvalidArguments, r.called())
		}
		var stay []string
		for _, h := range r.handles() {
			if h != self {
				stay = append(stay, h)
			}
		}
		var c changes
		c.factOf("room", "Room", r.ref())
		c = append(c, proposal.Removed("member", "Member", seats.seat(self)))
		note := wire.Plain("You can join ").Then(r.ref()).Plain(" again at any time.")
		if !r.readByAll() {
			note = wire.Plain("You can no longer read ").Then(r.ref()).Plain(", and only a " +
				"member can add you back.")
		}
		// A MEMBER TAKEN OUT, the person themself: destructive as any
		// member's removal is, what goes leading the card.
		return proposal.Preview{Title: "Leave room", Target: r.called(),
			Summary: wire.Plain("This removes you from ").Then(r.ref()).Plain("."), Note: note,
			Risk:         wire.RiskDestructive,
			ApproveLabel: "Approve and leave", Changes: c.rows(), Request: req,
			Audience: r.readers(seats, stay), SourceRevision: r.bound()}, nil
	}
}
