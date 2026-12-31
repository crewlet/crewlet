package config

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/words"
)

// Chat is which chat surface this company talks on.
//
// THE THIRD BACKEND AXIS, on the terms of the tracker and the knowledge base:
// single-homed, and an app connected to is the company's chat only where the
// document names it. Any chat a company connects reaches its agents. ITS chat is
// where the units' rooms are, where its people are reached and where an agent
// writes unasked, and two of those would leave nobody knowing where a thing was
// decided.
type Chat struct {
	// Backend is which chat this company talks on: one of [ChatBackends], or the
	// name of a connection to an app that people talk on
	// ([Company.ChatConnection]). Empty is Chatlet, whatever is connected.
	Backend ChatBackend `yaml:"backend,omitempty" json:"backend,omitempty" desc:"Which chat: chatlet, none, or the name of a connection to an app that people talk on. Empty is chatlet."`

	// TypingStatus is when an agent shows that it is working on a message, and
	// StatusPhrases what it says meanwhile.
	//
	// THE COMPANY'S, on every chat its agents are written to: whether somebody
	// waits for this agent is a property of the message and not of the product
	// carrying it.
	TypingStatus  WorkingStatus `yaml:"typing_status,omitempty" json:"typing_status,omitempty" js:"enum=always|addressed" desc:"When an agent shows that it is working on a message, on every chat it is written to on (default always)."`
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

// ChatBackend is which chat a company talks on: one of [ChatBackends], or a
// connection's name, which is none of those words (takenNames).
type ChatBackend string

// The chats that are no connection's.
const (
	// ChatChatlet is the engine's own: channels, messages and threads held
	// as records on the company's own log and applied on every data node.
	ChatChatlet ChatBackend = "chatlet"

	// ChatNone is a company with no chat of its own: the tracker, the code
	// host and schedules are what wake its agents, and messages at an app it
	// connected.
	ChatNone ChatBackend = "none"
)

// ChatBackends is every chat that is no connection to a module, in the order the
// docs name them.
var ChatBackends = []ChatBackend{ChatChatlet, ChatNone}

// Own reports one of the engine's own words, and not a connection's name.
func (b ChatBackend) Own() bool { return slices.Contains(ChatBackends, b) }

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

// ChatBackendFor is the chat the company talks on, an unset one being Chatlet.
func (c *Company) ChatBackendFor() ChatBackend { return cmp.Or(c.Chat.Backend, ChatChatlet) }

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

// validateChat holds the chat to one there is, and the settings that are Chatlet's
// alone to a company on Chatlet.
func (c *Company) validateChat() error {
	var p problems

	if name, on := c.ChatConnection(); on {
		c.judgeNamed(&p, field("chat.backend"), name, strs(ChatBackends), "people talk on", talks)
	}
	p.wrap(c.Chat.TypingStatus.validate(field("chat.typing_status")))

	// A CHATLET BLOCK ON A COMPANY THAT DOES NOT RUN CHATLET describes nothing, and
	// the failure that produces is silence: an operator writes a retention
	// horizon that no message this company holds will ever be measured
	// against. An empty `backend` IS Chatlet, so it is judged as resolved.
	if c.Chat.Chatlet != nil && c.ChatBackendFor() != ChatChatlet {
		p.add(field("chat.chatlet"), ErrConflict,
			"this company's chat is %q, so nothing reads `chat.chatlet`. "+
				"Remove the block, or use Chatlet", c.ChatBackendFor())
	}
	return p.err()
}
