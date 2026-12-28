package config

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/words"
)

// Chat is which chat surface this company talks on.
//
// THE THIRD BACKEND AXIS, on the terms the tracker and the knowledge base run
// on: single-homed, derived from integration presence when left empty, and
// refused when Chatlet is declared beside the vendor it would duplicate. Two
// surfaces would both route and both answer "where was this decided", and a
// conversation is the one artefact this engine cannot reconcile afterwards.
//
// The vendor value names a POSTURE, not a product. See [ChatVendor].
type Chat struct {
	// Backend is which chat surface this company runs.
	//
	// Empty DERIVES: a company that declares a vendor's chat gets `vendor`,
	// and one that declares none gets `chatlet` — so a company that
	// configures nothing has somewhere for its seats to talk, and a company
	// already on Slack keeps the surface it had without reading this note.
	Backend ChatBackend `yaml:"backend,omitempty" json:"backend,omitempty" js:"enum=chatlet|vendor|none" desc:"Which chat surface: chatlet, vendor, or none. Empty derives from integrations.slack, the seats' Slack apps and any connection to a module that is a chat."`

	// TypingStatus is when an agent shows that it is working on a message, and
	// StatusPhrases what it says meanwhile.
	//
	// THE COMPANY'S, whichever chat it is on: whether somebody waits for this
	// agent is a property of the message and not of the product carrying it. A
	// company that moves to another chat, or has none for a while, keeps what
	// it decided.
	TypingStatus  WorkingStatus `yaml:"typing_status,omitempty" json:"typing_status,omitempty" js:"enum=always|addressed" desc:"When an agent shows that it is working on a message, on whichever chat the company runs (default always)."`
	StatusPhrases StatusPhrases `yaml:"status_phrases,omitempty" json:"status_phrases,omitzero" desc:"What the working indicator says in each phase, in place of the built-in lines."`

	// Chatlet is Chatlet's policy — the settings that exist
	// because the company owns the messages rather than renting a place to
	// put them.
	//
	// PRESENT ONLY ON A CHATLET COMPANY, and refused otherwise: a retention
	// horizon on a company whose messages live in somebody else's product
	// describes nothing, and the failure that produces is silence.
	Chatlet *ChatletConfig `yaml:"chatlet,omitempty" json:"chatlet,omitempty"`
}

// ChatBackend is which chat surface a company runs.
type ChatBackend string

// The chat surfaces.
const (
	// ChatChatlet is the engine's own: channels, messages and threads held
	// as records on the company's own log and applied on every data node.
	ChatChatlet ChatBackend = "chatlet"

	// ChatVendor is somebody else's chat, read and written through the
	// vendor transports.
	//
	// A POSTURE RATHER THAN A PRODUCT, which is where this axis differs
	// from `tracker.backend: jira` and `knowledge.backend: confluence`: it
	// is Slack, or a connection to a module that does the job. What the
	// engine decides on is "people are reached on a vendor's chat", which
	// [Company.vendorChats] answers and [Company.VendorChat] names.
	ChatVendor ChatBackend = "vendor"

	// ChatNone is a company whose seats do not talk to people in chat at
	// all: the tracker, the code host and schedules are what wake them.
	ChatNone ChatBackend = "none"
)

// ChatBackends is the closed set, read by both the validator and the schema
// generator so an editor's enum cannot drift from what the engine accepts.
var ChatBackends = []ChatBackend{ChatChatlet, ChatVendor, ChatNone}

// WorkingStatus is when a seat raises the "is thinking…" indicator while it
// reasons about a chat message.
type WorkingStatus string

const (
	// StatusAddressed shows it only when a human is plausibly waiting on
	// this seat, which is whatever the chat surface's own address rule says
	// (notify.AddressRule): a direct message, a personal mention, or a
	// thread the seat is in for a reason that owes an answer — never one it
	// reached through a room-wide address or only by having spoken there
	// once, which every seat in the room shares and most stay silent on.
	StatusAddressed WorkingStatus = "addressed"
	// StatusAlways shows it on every chat-triggered turn, including
	// passive channel messages and broadcasts. It is the DEFAULT: a turn
	// takes minutes, and a reader who sees nothing cannot tell an agent
	// working from an agent that is dead.
	StatusAlways WorkingStatus = "always"
)

// WorkingStatuses is the closed set.
//
// THERE IS NO "off". It was here, and what it bought was a company whose
// agents think in silence for minutes at a time, which is the state this
// whole feature exists to remove. An operator who finds the indicator noisy
// wants `addressed`, which is the same judgement made per message rather
// than once for the deployment.
var WorkingStatuses = []WorkingStatus{StatusAlways, StatusAddressed}

// validate refuses a status outside the set, at the path it was written.
//
// Without it `typing_status: alwyas` validates clean and then degrades
// silently to the default: the indicator appears on some turns and
// not others, and the operator concludes the feature is flaky rather than
// that they typed it wrong. Empty is valid — it is how a block takes the
// default.
func (w WorkingStatus) validate(path Path) error {
	if w == "" || slices.Contains(WorkingStatuses, w) {
		return nil
	}
	var p problems
	p.add(path, ErrUnknownValue, "%q (want %s)", w, words.Or(WorkingStatuses))
	return p.err()
}

// Status is when an agent shows that it is working, the default applied.
func (c *Chat) Status() WorkingStatus {
	if c.TypingStatus == "" {
		return StatusAlways
	}
	return c.TypingStatus
}

// StatusPhrases overrides the per-phase working-status lines.
//
// Each line is suffixed to the seat's name, so every phrase must complete
// that sentence: "is thinking very hard..." reads as "Agent SWE is thinking
// very hard…". A phase draws from its whole list — one line is picked per
// phase and held for its duration — so a list of one is a fixed label and a
// longer list gives the indicator variety across turns.
//
// Keep every phrase GENERIC TO THE PHASE. The pick is arbitrary and never
// inspects what the agent is doing, so a line naming real work ("is
// checking Jira...") is a claim that is false most of the time it shows.
type StatusPhrases struct {
	Execute []string `yaml:"execute,omitempty" json:"execute,omitempty" desc:"Lines shown while the agent works."`
	Review  []string `yaml:"review,omitempty" json:"review,omitempty" desc:"Lines shown while the reviewer judges the work."`
	// Default covers any phase added later that has no pool of its own.
	Default []string `yaml:"default,omitempty" json:"default,omitempty" desc:"Lines for any phase with no pool of its own."`
}

// IsZero lets an unset block drop out of a round trip.
func (s StatusPhrases) IsZero() bool {
	return len(s.Execute) == 0 && len(s.Review) == 0 && len(s.Default) == 0
}

// chatVendor is one chat among the engine's own integrations that a [ChatVendor]
// company can talk to people on.
type chatVendor struct {
	// name is the surface's own name, as [Company.DeclaresIntegration] takes
	// it and as a client is told it ([Company.VendorChat]).
	name string
	// title is how a sentence names it to a person.
	title string
	// declaredAt is the path a company declares this surface at, or nil for a
	// company that does not.
	declaredAt func(c *Company) Path
	// howToDeclare is each way in which an author does, for the refusal of a
	// vendor backend with no vendor to talk to.
	howToDeclare []words.Said
	// contactKey is where a seat's `contact` has the person's account there
	// ([org.Identity.Key]).
	contactKey string
}

// chatVendors is every such chat, in the order a screen names them.
//
// STATED ONCE: whether a company declares the surface at all
// ([Company.DeclaresIntegration]) and everything that is asked of the chat it
// is on ([Company.vendorChats]) read it here. A list of names beside a
// function testing the blocks by hand would tie nothing: a vendor added to
// one would have the viewer answer `vendor` naming none, or name one the
// backend decision never counted.
var chatVendors = []chatVendor{
	{
		name:  "slack",
		title: "Slack",
		// THE BLOCK, OR THE FIRST SEAT CARRYING AN APP. A company with seven
		// Slack apps on its seats may never have written the org-level block,
		// and a refusal naming it would send its author to a line that is not
		// there. Only the first seat: the refusal asks an author to choose a
		// chat surface, not to read a list of every seat that has an app.
		declaredAt: func(c *Company) Path {
			if c.Integrations.Slack != nil {
				return field("integrations.slack")
			}
			for role, path := range c.EachRole() {
				if role.Integrations.Slack != nil {
					return at(path, "integrations.slack")
				}
			}
			return nil
		},
		howToDeclare: []words.Said{"integrations.slack", "a seat carrying its own Slack app"},
		contactKey:   "slack_user_id",
	},
}

// vendorChat is a vendor's chat that a company declares.
type vendorChat struct {
	VendorApp
	// declaredAt is where, which is what a refusal tells an author to take out.
	declaredAt Path
	// contactKey is where a seat's `contact` has the person's account there
	// ([org.Identity.Key]), and empty for a chat that agents are told of no
	// way to name a person in.
	contactKey string
}

// vendorChats are the chats of [chatVendors] the company declares, then its
// connections to a module that does the job, whether or not it talks on a
// vendor's. A company on one has one ([Company.validateChat]).
//
// A module that nobody read is none of them, since what it does is not known.
func (c *Company) vendorChats() []vendorChat {
	var out []vendorChat
	for _, vendor := range chatVendors {
		if path := vendor.declaredAt(c); path != nil {
			out = append(out, vendorChat{VendorApp{Name: vendor.name, Title: vendor.title}, path, vendor.contactKey})
		}
	}
	apps := c.peopleApps()
	for _, name := range c.Connections() {
		d, read := c.Connected(name)
		if !read || d.Jobs.Chat == nil {
			continue
		}
		chat := vendorChat{declaredAt: entry(field("integrations"), name), VendorApp: VendorApp{Name: name,
			Title: module.ConnectionName(d.Title, c.ConnectionOf(name), name)}}
		if apps[name].Mention != nil {
			chat.contactKey = org.AccountKey(cmp.Or(apps[name].AccountAt, name))
		}
		out = append(out, chat)
	}
	return out
}

// chatVendorNamed is the vendor chat surface called name, if it is one.
func chatVendorNamed(name string) (chatVendor, bool) {
	for _, vendor := range chatVendors {
		if vendor.name == name {
			return vendor, true
		}
	}
	return chatVendor{}, false
}

// VendorApp is somebody else's app that does a job of the company's: its chat, or its
// tracker.
type VendorApp struct {
	// Name is the app's own, which its wakes and what its tools deliver are
	// filed under: a connection's where it is one. Title is how a sentence
	// names it to a person.
	Name, Title string
}

// VendorChat is the vendor's chat this company is on, and false where it talks
// on the engine's own or on none.
func (c *Company) VendorChat() (VendorApp, bool) {
	chat, on := c.onVendorChat()
	return chat.VendorApp, on
}

func (c *Company) onVendorChat() (vendorChat, bool) {
	if chats := c.vendorChats(); c.ChatBackendFor() == ChatVendor && len(chats) > 0 {
		return chats[0], true
	}
	return vendorChat{}, false
}

// Valid reports whether b is a chat surface this build serves.
func (b ChatBackend) Valid() bool {
	switch b {
	case ChatChatlet, ChatVendor, ChatNone:
		return true
	}
	return false
}

// ChatletConfig is the founder's policy over the engine's own chat.
//
// Everything else a chat surface could be told is a fact about the OPERATOR
// (log size, replay window: Tier A, under `stream.`) or a decision the engine
// makes once for everybody. What is left is a company's own: how long it keeps
// what people said, and whether a room is public by default.
//
// How much of a thread a woken seat is shown is deliberately NOT configuration:
// the turn-start prefetch bounds it at one byte ceiling for every chat surface
// (see internal/agent/prefetch).
type ChatletConfig struct {
	// MessageRetentionDays is how long a message lives before the prune
	// covers it.
	//
	// A POINTER, because this field has THREE settings: absent takes the
	// 365-day default, 0 keeps messages FOR EVER, and 30..3650 is a horizon.
	// Collapsing absent and 0 would silently map every operator who wrote 0
	// onto the default and delete a company's chat history a year after
	// somebody asked for it to be kept. Unlike `inbox.retention_days`, whose
	// 0 means "take the default" (an inbox row is derived from a record that
	// answers for ever), a message is the only copy of what somebody said,
	// so "for ever" is what a legal-hold policy needs.
	MessageRetentionDays *int `yaml:"message_retention_days,omitempty" json:"message_retention_days,omitempty" js:"min=0;max=3650" desc:"How long a message lives (default 365, 30..3650). 0 keeps messages for ever."`

	// DefaultChannelPrivate makes a channel created without an explicit
	// visibility private.
	//
	// A PLAIN BOOL, and the contrast with the field above is the whole of
	// the zero-value rule: false is not "unset" here, it is the SETTING —
	// channels are public unless somebody says otherwise, which is what a
	// company that put its conversations in one place wanted. There is no
	// third state to carry, so there is nothing for a pointer to hold.
	DefaultChannelPrivate bool `yaml:"default_channel_private,omitempty" json:"default_channel_private,omitempty" desc:"Create channels private when the caller names no visibility. Default false: a company's rooms are readable by its seats."`
}

// The message horizon's default and bounds.
const (
	// DefaultMessageRetentionDays is a year: long enough that "what did we
	// decide last quarter" is answered out of chat, short enough that a
	// company that never thought about it is not keeping every message for
	// the life of the deployment by accident.
	DefaultMessageRetentionDays = 365

	// MinMessageRetentionDays is a month, below which the archive stops
	// being one: a decision taken while somebody was on leave would be gone
	// before they read it.
	MinMessageRetentionDays = 30

	// MaxMessageRetentionDays is ten years. Past it the horizon is not a
	// policy but a rounding error against "for ever", which is what 0 is
	// for and says plainly.
	MaxMessageRetentionDays = 3650
)

// MessageRetention is how long a message lives, with the default applied,
// and whether there is a horizon at all.
//
// TWO RETURNS, because a zero [time.Duration] is the one value that cannot
// say "for ever": every caller would have to remember that 0 means the
// opposite here of what it means everywhere else a duration is read, and the
// one caller that forgot would prune a company's entire history on its first
// sweep. A false second return is "no horizon", and the duration is then
// meaningless rather than zero.
func (n *ChatletConfig) MessageRetention() (time.Duration, bool) {
	days := DefaultMessageRetentionDays
	if n != nil && n.MessageRetentionDays != nil {
		days = *n.MessageRetentionDays
	}
	if days == 0 {
		return 0, false
	}
	return time.Duration(days) * 24 * time.Hour, true
}

// DefaultPrivate is whether a room created without a stated visibility is
// private, with the nil block answering the documented default.
//
// AN ACCESSOR RATHER THAN THE FIELD: `chat.chatlet` is optional, so every
// reader would otherwise carry the nil check, and a reader that forgot it
// would panic on the commonest company there is — one that wrote no chat
// block at all.
func (n *ChatletConfig) DefaultPrivate() bool {
	if n == nil {
		return false
	}
	return n.DefaultChannelPrivate
}

func (n *ChatletConfig) validate(path Path) error {
	var p problems
	if n == nil {
		return nil
	}
	// THE DECLARED RANGE, hole and all (settingRanges): 0 is for ever, and
	// 1 to 29 days is refused, so the screen that changes it reads one rule.
	if d := n.MessageRetentionDays; d != nil {
		p.withinSaying(at(path, "message_retention_days"), float64(*d),
			"under a month, someone who was away could miss a decision before they "+
				"read it. To keep messages longer, write 0, which keeps them for ever",
			fmt.Sprintf("Keep messages from %d days to %s, or for ever. Under a month, "+
				"someone who was away could miss a decision before they read it.",
				MinMessageRetentionDays, words.Count(MaxMessageRetentionDays/365, "year", "years")))
	}
	return p.err()
}

// ChatBackendFor resolves the chat surface, deriving an empty one.
func (c *Company) ChatBackendFor() ChatBackend {
	if c.Chat.Backend != "" {
		return c.Chat.Backend
	}
	if len(c.vendorChats()) > 0 {
		return ChatVendor
	}
	return ChatChatlet
}

// validateUnitRooms refuses two units that DECLARE one channel on a company
// whose chat is the engine's own.
//
// A Chatlet unit room belongs to ONE unit: a second unit naming it gets no
// room, is reported as not reconciled at every boot and apply, and its prompt
// calls the room its own. A vendor surface only advises ([Company.channelAdvisories]).
//
// AN ADMISSION RULE, not a runnable one ([Company.ValidateRunnable]): such a
// revision still runs, and refusing one a newer peer admitted would split the
// fleet's epoch. Channels compare as written ([unitChannel] admits only names
// normalisation leaves unchanged) and only DECLARED ones: a child writing
// none inherits its parent's room.
func (c *Company) validateUnitRooms() error {
	if c.ChatBackendFor() != ChatChatlet {
		return nil
	}
	type declarer struct {
		name string
		path Path
	}
	holders := map[string][]declarer{}
	var order []string
	var walk func(units []Unit, path Path)
	walk = func(units []Unit, path Path) {
		for i := range units {
			u := &units[i]
			here := idx(path, i)
			if u.Channel != "" {
				if _, seen := holders[u.Channel]; !seen {
					order = append(order, u.Channel)
				}
				holders[u.Channel] = append(holders[u.Channel], declarer{u.Name, here})
			}
			walk(u.Children, at(here, "children"))
		}
	}
	walk(c.Units, field("units"))

	// BESIDE EACH OF THEM, the placement a duplicated unit name gets:
	// fixing it means changing all but one, and an author shown the
	// refusal on only one of them cannot tell which.
	var p problems
	for _, channel := range order {
		units := holders[channel]
		if len(units) < 2 {
			continue
		}
		for i, u := range units {
			others := make([]string, 0, len(units)-1)
			for j, other := range units {
				if j != i {
					others = append(others, other.name)
				}
			}
			p.add(at(u.path, "channel"), ErrConflict,
				"unit %q declares the channel %q, and so does %s. In Chatlet "+
					"a unit's room belongs to one unit, so the others would "+
					"be left out of it. Give each its own channel, or leave a "+
					"child unit's empty so it inherits its parent's room",
				u.name, channel, words.And(others))
		}
	}
	return p.err()
}

// validateChat holds the rules that keep the chat axis single-homed:
// [Company.validateKnowledgeBackend]'s four over a third surface (an unknown
// value, Chatlet beside the vendor it would duplicate, a vendor backend with
// no vendor to talk to, and a Chatlet policy block on a company that does not
// run Chatlet), and that of two vendors' chats a company is on neither.
//
// Selection keys on integration-block PRESENCE, for the reason the other two
// axes give: every setting inside a chat block has a default, so no value in
// one can be the signal.
func (c *Company) validateChat() error {
	var p problems

	if b := c.Chat.Backend; b != "" && !b.Valid() {
		p.add(field("chat.backend"), ErrShape,
			"chat.backend must be one of %s", words.Or(ChatBackends))
	}
	p.wrap(c.Chat.TypingStatus.validate(field("chat.typing_status")))

	// THE PATHS RATHER THAN THE NAMES, because the refusals tell an author what
	// to delete, and a Slack company may have declared Slack only on a seat.
	vendors := c.vendorChats()
	paths := make([]words.Said, len(vendors))
	for i, vendor := range vendors {
		paths[i] = words.Said(vendor.declaredAt.String())
	}

	// A BACKEND AND ITS VENDOR TOGETHER IS THE MIRROR THE DOCTRINE FORBIDS,
	// and a conversation is the artefact it cannot be undone for: both
	// surfaces would route, both would wake seats, and a person who replied
	// in one of them has answered a thread the agents are reading the other
	// half of. Refused at the authored path so the message names what to
	// delete.
	if c.Chat.Backend == ChatChatlet && len(vendors) > 0 {
		// THE VENDOR SIDE IS ONE, however many blocks declare it: what can't
		// both run is Chatlet and the vendor chat, so "one" is Chatlet or
		// every block, never a single block of two.
		vendor := words.And(paths)
		if len(paths) > 1 {
			vendor = "the vendor surfaces at " + vendor
		}
		p.add(field("chat.backend"), ErrConflict,
			"Chatlet and %s can't both run, because conversations would "+
				"be split between them. Remove one", vendor)
	}
	// BESIDE EACH OF TWO, since taking out either repairs it and only the
	// author knows which. A company on none talks on neither, so there both may
	// stand.
	if c.ChatBackendFor() == ChatVendor && len(vendors) > 1 {
		for i, vendor := range vendors {
			p.add(vendor.declaredAt, ErrConflict, "a company talks with people on one chat, and %s is one too. "+
				"Remove one of them", words.And(slices.Delete(slices.Clone(paths), i, i+1)))
		}
	}
	// ONCE EVERY MODULE IS READ, since the chat may be the one that was not.
	if c.Chat.Backend == ChatVendor && len(vendors) == 0 && len(c.UnreadModules()) == 0 {
		var ways []words.Said
		for _, vendor := range chatVendors {
			ways = append(ways, vendor.howToDeclare...)
		}
		p.add(field("chat.backend"), ErrConflict, "chat.backend: vendor needs %s",
			words.Or(append(ways, "a connection to a module that is a chat")))
	}

	// A CHATLET BLOCK ON A COMPANY THAT DOES NOT RUN CHATLET describes nothing, and
	// the failure that produces is silence: an operator writes a retention
	// horizon that no message this company holds will ever be measured
	// against. Against the DERIVED backend rather than the literal field,
	// because an empty `backend` with no vendor chat IS Chatlet, and
	// refusing the default configuration would be the opposite of the
	// intent.
	if c.Chat.Chatlet != nil && c.ChatBackendFor() != ChatChatlet {
		p.add(field("chat.chatlet"), ErrConflict,
			"this company's chat is %q, so nothing reads `chat.chatlet`. "+
				"Remove the block, or use Chatlet", c.ChatBackendFor())
	}
	return p.err()
}
