package notify

import (
	"context"

	"github.com/crewlet/crewlet/internal/events/types"
)

// Reading a conversation back: the mirror of the write side in this package.
//
// [StatusPoster] and [Statuses] let the engine speak ON a chat surface; this
// asks a surface what was already said, so agents need not (three rounds via
// a per-role MCP server; one that skips it answers blind). The channel and
// thread root are on the trigger's metadata and each seat's client is held by
// its transport.
//
// # Vendor-neutral by construction
//
// A [Message] carries no vendor shape; the renderer needs only who said what,
// in order, and which was this seat.

// Message is one thing somebody said in a thread.
//
// Every field but four is read by the renderer — the text, the speaker and
// whose it is: a value type here exists to be rendered, and a field nothing
// reads is a field that drifts out of step with the vendor that fills it. The
// four that are not rendered say which message a turn was shown, which
// version of it, and whom it was written for: [Message.ID],
// [Message.Version], [Message.WorkingFor] and [Message.WorkingForUntold].
type Message struct {
	// SenderID is the sender's id ON THAT BACKEND, which is what the party
	// registry resolves a colleague from. Never a display name.
	SenderID string

	// SenderName is whatever the backend volunteered, and may be empty. It is
	// the fallback for a sender the registry does not know, so a stranger
	// renders as a person rather than as an opaque id where the backend
	// said enough to avoid it.
	SenderName string

	// Text is what they said, already reduced to the user-visible body —
	// so a file shared with no comment reads as a file rather than as a
	// blank line.
	Text string

	// Own marks this seat's own earlier reply.
	//
	// Resolved by the TRANSPORT, which is the only thing that knows the
	// seat's identity on that backend, and it is what stops an agent
	// reading its own replies as a colleague's and answering itself.
	Own bool

	// ID is the backend's own id for the message, the value a chat trigger's
	// metadata carries as [MessageIDField], and empty for the stand-in a
	// missing root is read as.
	//
	// NOT RENDERED: it is what lets the reader say WHICH messages a turn was
	// shown, which the turn's dispatch records so that a message a later turn
	// already saw in this block is not run again as a turn of its own when it
	// comes back behind that one (see engine's worked-through record). An
	// opaque string in the backend's own format, compared for equality and
	// nothing else.
	ID string

	// Version names the edit of the message the reader handed over: empty for
	// a message never edited, and on every vendor surface, whose wakes never
	// carry an edit.
	//
	// NOT RENDERED either. A message's id names every version of it, and an
	// edit's wake carries that same id, so a mark made of the id alone dropped
	// every later edit's wake — an edit made after the turn read the thread
	// among them, whose words no turn ever saw. The mark of an edited message
	// names this version too, and an edit's wake is dropped only by the mark
	// of its own version. An opaque token, compared for equality and nothing
	// else: on Chatlet, the log position of the record that last wrote the
	// message, which is what that edit's wake carries as its trigger.
	Version string

	// WorkingFor is whom an agent's message was written for (ADR-0109), as
	// its post's record carried it; nil for a message written for nobody
	// else and on every vendor surface, whose messages don't say.
	//
	// NOT RENDERED, and never a reader's: the engine's own turn-start read
	// alone hands it over, so a turn works through only the waiting
	// messages written for whom it works for. A pointer, so a Message stays
	// comparable. It holds identifiers, never words, so it is no fenced
	// field.
	WorkingFor *types.WorkingFor

	// WorkingForUntold says that nobody can tell whom it was written for: another agent of
	// the company's wrote it at a vendor's, in a company with email, so it may hold an
	// outsider's words. It is then written for nobody that a turn works for.
	//
	// NO CARRIER, which would say it was written at work that can't be told
	// ([types.WordsUntold]): a post of the engine's own chat may have been, and that one
	// belongs to a turn at the same work.
	WorkingForUntold bool
}

// Transcript is what a backend read back from a thread.
//
// A TYPE RATHER THAN A SLICE, because "this is the thread" and "this is as
// much of the thread as I could reach" are different answers, and a caller
// that cannot tell them apart states the first when the second is true. The
// prompt block this feeds tells a seat that the newest message in front of it
// is the one that woke the turn — on a read that stopped short, that sentence
// is guaranteed false.
type Transcript struct {
	// Messages are the thread's messages OLDEST FIRST, with the thread's
	// own root first.
	Messages []Message

	// Older is how many earlier messages the backend read and dropped to
	// hold a window of its own. Zero on a backend that answers the whole
	// thread in one response. Counted rather than lost, so a renderer can
	// say how many earlier messages are not in front of the seat instead
	// of implying that none are.
	Older int

	// StoppedShort says the backend hit a bound of its own before it
	// reached the end of the thread, so Messages stops short of the
	// NEWEST — the message that woke the turn included.
	//
	// THE ONE STATE A RENDERER MUST NOT SMOOTH OVER. Everything else this
	// seam drops is older context a seat can do without; this is the thing
	// it is answering.
	StoppedShort bool

	// Hosted says the thread is on a surface the engine hosts, where every
	// sender authenticated as a company principal, so a line whose sender
	// nobody can name is a colleague's rather than an outside party's
	// ([provenance.TrustForHosted]). Set by the engine's own chat reader;
	// a vendor's leaves it false.
	Hosted bool

	// WorkingForUnread says the read could not say whom its messages were
	// written for ([Message.WorkingFor]): the engine's own chat reader read
	// the plain thread, which happens while no data node serves its own
	// read, during a rolling upgrade. A turn then marks no waiting message
	// as worked through, the safe direction. A vendor's reader leaves it
	// false: what a person wrote there they wrote for themselves, and what an
	// agent did is marked one by one ([Message.WorkingForUntold]).
	WorkingForUnread bool
}

// Thread is a chat thread that ALREADY EXISTS.
//
// The distinction from [Conversation] is the whole reason both types are
// here. A Conversation answers "where does a reply land", so a top-level
// message anchors on its own id — a thread that does not exist yet, which is
// exactly right for raising an indicator where the reply will appear. A
// Thread answers "what has already been said", and a message with no
// `thread_ts` has no such answer: reading a thread rooted at the triggering
// post returns that post and nothing else, which the turn was already handed.
type Thread struct {
	// Backend is the transport key, matched against a reader's own.
	Backend string

	// Channel is the room or private conversation the thread sits in.
	Channel string

	// Root is the post everything in the thread hangs off.
	Root string
}

// ThreadOf resolves the existing thread a trigger points at.
//
// It reports false for a non-chat trigger, a top-level message with no thread
// yet, and metadata missing either half of the address: all mean there is no
// earlier conversation to hand over.
//
// The `transport` key is read, not passed in, because the caller asks WHICH
// backend the trigger came from. It survives inbox coalescing (a chat
// partition is thread-grained wherever a thread exists, so a coalesced burst
// never straddles two threads) and the detached-sandbox round trip.
func ThreadOf(metadata map[string]string) (Thread, bool) {
	backend := metadata[TransportField]
	channel := metadata[ChannelField]
	root := metadata[ThreadField]
	if backend == "" || channel == "" || root == "" {
		return Thread{}, false
	}
	return Thread{Backend: backend, Channel: channel, Root: root}, true
}

// ThreadReader is one chat backend's read half. Implemented by each chat
// transport, which holds the per-seat credentials.
type ThreadReader interface {
	// ThreadBackend is the transport name, matched against
	// [Thread.Backend]. The same discriminator the write side matches on,
	// so a thread of the chat a company has left is never looked up on the
	// one it moved to.
	ThreadBackend() string

	// ReadThread returns the thread's messages OLDEST FIRST, root first: the
	// root is what the thread is about, and a renderer bounding the block
	// keeps it. A backend that could not reach the end of the thread says so
	// on the [Transcript].
	//
	// It never returns an error. False means nothing could be read (no such
	// seat here, a refused credential, a backend error, a deadline), which the
	// caller renders differently from an empty thread, since the two send an
	// agent to opposite places. A bool for the reason [StatusPoster.SetStatus]
	// returns one: no caller acts on which failure it was.
	ReadThread(ctx context.Context, handle, channel, root string) (Transcript, bool)
}

// ThreadReaders is the reader of each chat this node runs, addressed as one: a
// set on [Statuses]'s argument, made for the read side. A caller holding a
// single reader would read the wrong chat's thread or, far more likely, none at
// all.
type ThreadReaders struct{ readers []ThreadReader }

// NewThreadReaders collects the readers a node is running.
func NewThreadReaders(readers ...ThreadReader) *ThreadReaders {
	kept := make([]ThreadReader, 0, len(readers))
	for _, r := range readers {
		if r != nil {
			kept = append(kept, r)
		}
	}
	return &ThreadReaders{readers: kept}
}

// ReadThread reads the thread a trigger points at, from whichever backend
// owns it.
//
// NEVER NIL-CHECKED BY THE CALLER: a nil set, an empty one, and a thread on a
// backend this node has no reader for all report false, which the caller
// already has to handle — a maintenance-mode node runs no chat transport at
// all, and a node whose chat instance was unreachable at boot runs none
// either, so "no reader" is an ordinary state rather than a wiring bug.
func (r *ThreadReaders) ReadThread(ctx context.Context, handle string, t Thread) (Transcript, bool) {
	if r == nil || handle == "" || t.Backend == "" || t.Channel == "" || t.Root == "" {
		return Transcript{}, false
	}
	for _, reader := range r.readers {
		if reader.ThreadBackend() != t.Backend {
			continue
		}
		return reader.ReadThread(ctx, handle, t.Channel, t.Root)
	}
	return Transcript{}, false
}
