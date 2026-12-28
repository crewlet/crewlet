package notify

import "slices"

// Why a seat is in a conversation of a module's connection. An event that names
// a seat, or that the seat made, puts it in ([moduleParser.remember]); the later
// events of the conversation reach whoever is in it ([moduleParser.followers]).
// Chatlet routes a room by reasons of its own (internal/chatlet).

// FollowReason is why a seat follows a conversation.
//
// Kept rather than reduced to a bool because it is the difference between
// "somebody named this seat" and "this seat happened to be in the room when
// somebody shouted" — the first question an operator asks when a seat
// answers something surprising.
type FollowReason string

const (
	// FollowMention means the seat was named personally.
	FollowMention FollowReason = "mention"
	// FollowCollective means it was one of those an event is for, and nobody
	// waits for it: an `@channel`, a watched item.
	FollowCollective FollowReason = "collective"
	// FollowParticipated means the seat acted in it, as every chat client has
	// a person who replies follow the thread.
	FollowParticipated FollowReason = "participated"
)

// followReasons is the vocabulary, strongest signal first. One list, so
// [FollowReason.Valid] and [keep] cannot know different sets.
var followReasons = []FollowReason{
	FollowMention, FollowCollective, FollowParticipated,
}

// keep is the reason a follow holds once a seat is asserted into its conversation
// for asserted: the STRONGER of that and what it held.
//
// NEVER A DOWNGRADE: the reason decides whether a reply obliges an answer
// ([FollowReason.Addresses]), and a seat named and then caught by an @here
// would otherwise follow as a broadcast and be free to ignore the next reply.
// A shout followed by a mention still upgrades.
//
// A held reason this build does not know is KEPT: a newer build wrote it,
// nothing here can rank it, and overwriting could be the downgrade. The write
// still refreshes it.
func keep(held FollowReason, following bool, asserted FollowReason) FollowReason {
	switch {
	case !following || held == "":
		return asserted
	case !held.Valid():
		return held
	case slices.Index(followReasons, held) <= slices.Index(followReasons, asserted):
		return held
	}
	return asserted
}

// Valid reports whether r is a reason the engine knows.
//
// A reason read back out of a follow store or off a notification's metadata
// is a VALUE rather than a panic: the row may have been written by a build
// that knew a reason this one does not, which a rolling upgrade guarantees.
func (r FollowReason) Valid() bool { return slices.Contains(followReasons, r) }

// Addresses reports whether a seat in a conversation FOR THIS REASON owes
// its next message a reply.
//
// MENTION ONLY. A collective address, or having spoken once, puts the seat in
// the room without making it the addressee of all that follows; otherwise
// agents answering each other's threads never stop.
//
// MENTION IS A PROXY, deliberately: the obligation wants "this conversation
// is the seat's own", but a parser holds one delivery, not who started it, so
// being named is the closest evidence. It errs toward answering, the half a
// person notices: silence reads as a lost message.
func (r FollowReason) Addresses() bool { return r == FollowMention }
