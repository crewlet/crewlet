package notify

import "slices"

// THE ONE RULE FOR "IS SOMEBODY WAITING ON THIS SEAT?".
//
// Three subsystems ask it and none may answer differently: the working
// indicator, the delivery check (which refuses an addressed turn ending in
// silence) and the prompt. A spinner over a turn allowed to end in silence is
// one question answered twice.
//
// It is a VALUE EACH BACKEND DECLARES, not a package-level list: a global
// union of channel types is right only by coincidence, since the partition key
// read the backend's OWN kinds and the reply obligation the global, so a
// backend with its own channel_type (Chatlet) was DIRECT to one and NOT
// ADDRESSED to the other, and the seat stopped owing answers in its DMs.

// AddressRule is one backend's answer to "was this message addressed to this
// seat?".
//
// THE ZERO VALUE ADDRESSES NOTHING, which is the conservative half of
// [Prompt.Addressed] and the right default for a backend that has not said:
// a seat wrongly told nobody is waiting keeps the freedom to stay silent,
// while one wrongly told somebody is must post something on every broadcast
// it observes.
type AddressRule struct {
	// DirectKinds are the values this backend writes to
	// [ChannelTypeField] for a conversation with no room around it — a
	// one-to-one DM and a group DM.
	//
	// A PRIVATE CHANNEL IS NOT ONE. "Direct" is what tells a seat the
	// message was addressed to it alone, and a five-person private
	// channel is a room.
	DirectKinds []string

	// Follows are the reasons for being in a conversation that oblige a
	// reply, and none for a backend that says so of each wake
	// ([AddressRule.WaitsField]).
	//
	// STATED RATHER THAN INHERITED, because the reason a seat is in a
	// conversation belongs to the BACKEND: Chatlet routes on reasons this
	// package has never heard of, and a rule that silently fell back to
	// this package's would read every one of them as "does not address".
	Follows []FollowReason

	// WaitsField is the metadata key under which a wake says itself that
	// somebody waits for the seat's answer (`true`), whatever brought it
	// there: a module's file says so of each event. Empty for a backend
	// whose wakes say no such thing.
	WaitsField string
}

// IsDirect reports whether an event happened in a direct conversation.
//
// ONLY BY THE CHANNEL TYPE, never by the channel's id: a backend's ids are opaque,
// and a test of how one is spelt marks random rooms as direct messages, where
// every seat then owes an answer to traffic nobody addressed to it.
func (r AddressRule) IsDirect(metadata map[string]string) bool {
	// An EMPTY channel type is "the backend did not say", never a kind.
	// Matching it would let a rule that happened to list the empty string
	// read every room as a direct message, so the emptiness is refused
	// before the lookup rather than trusted to the list.
	kind := metadata[ChannelTypeField]
	return kind != "" && slices.Contains(r.DirectKinds, kind)
}

// Addressed reports whether this message obliges the seat an answer.
//
// TWO KEYS where the wake does not say so itself ([AddressRule.WaitsField]),
// because they are two different facts and a message can carry
// either alone: [FollowReasonField] is why THIS MESSAGE reached the seat —
// the only answer a top-level mention has, since it rode no follow — and
// [FollowingField] is why the seat is in this THREAD at all, which is the
// only answer a later reply has once the message that named it has scrolled
// away.
func (r AddressRule) Addressed(metadata map[string]string) bool {
	if r.IsDirect(metadata) || r.waits(metadata) {
		return true
	}
	return r.addressing(FollowReason(metadata[FollowReasonField])) ||
		r.addressing(FollowReason(metadata[FollowingField]))
}

// waits reports whether the wake says itself that somebody waits.
func (r AddressRule) waits(metadata map[string]string) bool {
	return r.WaitsField != "" && metadata[r.WaitsField] == "true"
}

// addressing reports whether being in a conversation for this reason obliges
// a reply under this rule.
func (r AddressRule) addressing(reason FollowReason) bool {
	return reason != "" && slices.Contains(r.Follows, reason)
}
