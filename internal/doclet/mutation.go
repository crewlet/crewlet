package doclet

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// THE TYPED PAYLOADS, one per (kind, op).
//
// A small whole-document object (a container, a title claim, a gate) travels as
// FULL POST-STATE: one upsert, no patch semantics. A PAGE travels as a TYPED
// PATCH, since post-state would put a 512 KiB body on the wire for a label
// change. As in the tracker, a nil field is unchanged and the POINTER tells "set
// to empty" from "leave alone". A named scalar present carries its COMPLETE new
// value, never an excerpt or diff (a woken seat reads a comment whole from the
// payload, wakeBody; a new page's wake keeps an excerpt as a pointer to a body
// too large to carry; a save's is its message, which [MaxMessage] bounds below
// an excerpt's length). A collection the write TOUCHES is carried whole
// (capped), one it does not is absent, so a record can rebuild the row.

// CreatePayload makes a page. Its subject is the TITLE.
//
// The whole create is ONE record: the applier writes the title row, the page
// head, its first revision and the history entry in one transaction. That is
// what removes the create's two-key sequence — there is no orphan claim,
// because there is no window in which a title is held by a page that was never
// written.
type CreatePayload struct {
	V int `json:"v"`

	// PageID is the uuid the applier files the head under. CHOSEN BY THE
	// WRITER and carried, never derived by an applier, and a function of
	// the create's own operation id ([pageIDOf]): two creates racing for one
	// address are two operations and so two ids, so the one that lost never
	// names a page under the winner's — while a retry of one create names
	// the page its first attempt made.
	PageID string `json:"page_id"`

	// Container and Title are the address. Title is the DISPLAYED form,
	// keeping the author's own capitalisation; the subject carries the
	// normalised one it was arbitrated on.
	Container string `json:"container"`
	Title     string `json:"title"`

	ParentID string   `json:"parent_id,omitempty"`
	Body     string   `json:"body,omitempty"`
	Status   Status   `json:"status"`
	Labels   []string `json:"labels,omitempty"`
	Watchers []string `json:"watchers,omitempty"`

	Author string `json:"author,omitempty"`

	// TitleFromOutside is [Page.TitleFromOutside] of the title.
	TitleFromOutside bool `json:"title_from_outside,omitempty"`
}

// RenamePayload moves a page to a new address. Its subject is the NEW title.
//
// It carries the OLD title because the apply releases that claim, and a
// release the record did not state would be a row deleted on one node's
// authority rather than the log's.
type RenamePayload struct {
	V int `json:"v"`

	PageID string `json:"page_id"`

	// Container and Title are the NEW address, and the two the subject was
	// arbitrated on — the applier recomputes the subject from them and
	// refuses a record that took one address and claims another.
	Container string `json:"container"`
	Title     string `json:"title"`

	// FormerContainer and FormerTitle are the claim this record RELEASES.
	// Both, because a rename may move a page between spaces, and a release
	// that assumed the old container was the new one would leave the
	// original address held for ever.
	//
	// The old TOKEN is not carried: it is a pure function of the title,
	// and a stated one would be a second value that could disagree with
	// the title beside it.
	FormerContainer string `json:"former_container"`
	FormerTitle     string `json:"former_title"`

	// TitleFromOutside is [Page.TitleFromOutside] of the title it sets.
	TitleFromOutside bool `json:"title_from_outside,omitempty"`
}

// RetitlePayload changes a page's DISPLAYED title. Its subject is the PAGE.
//
// It carries NO CONTAINER and NO TOKEN because it moves neither: the address
// is unchanged by construction, so there is no claim to take and none to
// release, and the one row it writes is the head's `title` column. That is the
// whole difference from [RenamePayload], and it is why the two are separate
// shapes rather than one with half its fields unused.
type RetitlePayload struct {
	V int `json:"v"`

	PageID string `json:"page_id"`

	// Title is the new displayed form.
	Title string `json:"title"`

	// FormerTitle is the displayed title this record was DECIDED AGAINST,
	// and the applier's guard: it writes only while the row still holds
	// that same address.
	//
	// IT IS THE GUARD RATHER THAN PROVENANCE, because the page's subject
	// cannot arbitrate against a rename that MOVES the address — that
	// contends on the new title's subject, which this record never touches.
	// Stating the address here makes the skip a deterministic function of
	// the record and the row, so every node reaches the same answer.
	FormerTitle string `json:"former_title"`

	// TitleFromOutside is [Page.TitleFromOutside] of the title it sets.
	TitleFromOutside bool `json:"title_from_outside,omitempty"`
}

// PagePatch is a change to a page head. Every field is a pointer or a
// collection, and absent means unchanged.
type PagePatch struct {
	V int `json:"v"`

	// A save states the version it edited — the broker enforces it, as
	// the page's own arbitration anchor — and the applier writes an
	// immutable revision AT THE VERSION THIS SAVE PRODUCES, in the same
	// transaction. So every version has exactly one revision row and
	// "open version 7" works for the newest as well as the oldest.
	Body    *string `json:"body,omitempty"`
	Message *string `json:"message,omitempty"`

	ParentID *string `json:"parent_id,omitempty"`
	Status   *Status `json:"status,omitempty"`

	// Labels, Watchers and Muted are carried WHOLE when touched, absent
	// when not. A delta map could not represent a write that replaces the
	// set, and every one of them is capped.
	Labels   []string `json:"labels,omitempty"`
	Watchers []string `json:"watchers,omitempty"`
	Muted    []string `json:"muted,omitempty"`

	// Comment is one comment added, edited or removed. A comment rides the
	// page for the reason the tracker's rides its task: it changes what
	// the page's card shows and what its history says.
	Comment *CommentPatch `json:"comment,omitempty"`

	// RetiredRevisions is the exact list of revision versions this apply
	// deletes.
	//
	// THE PRUNE RIDES THE COMMIT as an explicit list rather than a
	// "keep the last hundred" rule each node evaluates, so every node
	// deletes exactly the same rows at exactly the same position and no
	// node deletes a durable row on its own authority.
	RetiredRevisions []int `json:"retired_revisions,omitempty"`
}

// CommentPatch is one comment's create, edit or removal.
type CommentPatch struct {
	ID string `json:"id"`

	// Removed is the tombstone. Body is nil on a removal and non-nil on a
	// create or an edit, which is what tells the three apart without a
	// fourth field naming the operation.
	Removed bool `json:"removed,omitempty"`

	Body       *string    `json:"body,omitempty"`
	Author     string     `json:"author,omitempty"`
	AuthorKind AuthorKind `json:"author_kind,omitempty"`
	ReplyTo    string     `json:"reply_to,omitempty"`
	Mentions   []string   `json:"mentions,omitempty"`
	// Asks is an agent author's statement ([Comment.Asks]), and Closes the
	// open asking comments this one answers, which the applier marks answered.
	Asks   *bool    `json:"asks,omitempty"`
	Closes []string `json:"closes,omitempty"`
}

// ContainerPayload is a space's settings, as FULL POST-STATE.
type ContainerPayload struct {
	V int `json:"v"`

	Key     string `json:"key"`
	Name    string `json:"name,omitempty"`
	Purpose string `json:"purpose,omitempty"`

	// ChartEpoch is the configuration activation these settings were
	// derived from ([configplane.ActivationStamp]), which the next
	// EnsureContainer compares against so a node applying an older
	// configuration late cannot walk a newer one back.
	ChartEpoch int64 `json:"chart_epoch,omitempty"`
}

// StatusPayload is a trash, a restore or a purge — the three ops that change
// what a reader sees without changing what a page says.
//
// A PURGE CARRIES ITS REASON, because a permanent deletion is the one apply
// whose row survives its object: the deletion marker is how a node that was
// away tells a page that never existed from one that was destroyed.
type StatusPayload struct {
	V      int    `json:"v"`
	Reason string `json:"reason,omitempty"`
}

// Eviction is a node's eviction from this log, or its readmission.
//
// A GATE, so it may carry no versioned field and its shape only grows by
// addition ([RecordEnvelope.readByEveryBuild]).
type Eviction struct {
	NodeID string `json:"node_id"`

	EvictedBy string    `json:"evicted_by,omitempty"`
	EvictedAt time.Time `json:"evicted_at"`

	// Readmitted makes this the INVERSE COMMIT rather than a delete, so an
	// eviction's whole history survives a replay — and a node that was
	// evicted, readmitted and evicted again reads correctly rather than as
	// one long absence.
	Readmitted bool `json:"readmitted,omitempty"`

	// Stands is where the evicted node stood as this was written ([statelog.Standings.Gone]).
	// An older build applies the record without it.
	Stands *statelog.PeerStands `json:"stands,omitempty"`

	// Past is what the gate was decided without, for whoever reads it: no applier goes by it ([statelog.GatePast]).
	Past *statelog.GatePast `json:"past,omitempty"`
}

// Generation is a reanchor's record: this log was recreated, and every
// position below this number is comparable and safely stale.
type Generation struct {
	Generation uint32 `json:"generation"`

	By string `json:"by,omitempty"`

	// PrevHighest is the highest sequence the fleet had seen on the OLD
	// stream, recorded so an operator can see what the transition stepped
	// over. Provenance only.
	PrevHighest uint64 `json:"prev_highest,omitempty"`

	// StreamCreatedAt is the new stream's own creation instant, which is
	// what detected the recreation.
	StreamCreatedAt time.Time `json:"stream_created_at"`

	// From is the generations of this log the re-anchored rows went through, nil from a
	// build that doesn't say, and GivenUp whose rows the operator accepted losing ([statelog.Decided]).
	From    []uint32           `json:"from,omitempty"`
	GivenUp []statelog.GivenUp `json:"given_up,omitempty"`

	// Gates is what it says of the node gates on its log ([statelog.Decided]).
	Gates statelog.DecidedGates `json:"gates,omitzero"`

	// Rows is every reanchor those rows stand after, this one first ([statelog.Decided]).
	Rows []statelog.ReanchoredRows `json:"rows,omitempty"`
}

// DecodeMutation reads the typed payload for one record.
//
// THE DISPATCH IS ON (kind, op) AND NOTHING ELSE, so a record whose pair this
// build does not know is an error naming both rather than a nil payload the
// applier would treat as an empty patch.
func DecodeMutation(rec MutationRecord) (any, error) {
	switch {
	case rec.Subject.Kind == KindTitle && rec.Op == OpCreate:
		return decodePayload[CreatePayload](rec)
	case rec.Subject.Kind == KindTitle && rec.Op == OpRename:
		return decodePayload[RenamePayload](rec)
	case rec.Subject.Kind == KindPage && rec.Op == OpPatch:
		return decodePayload[PagePatch](rec)
	case rec.Subject.Kind == KindPage && rec.Op == OpRetitle:
		return decodePayload[RetitlePayload](rec)
	case rec.Subject.Kind == KindPage &&
		(rec.Op == OpTombstone || rec.Op == OpRestore || rec.Op == OpPurge):
		return decodePayload[StatusPayload](rec)
	case rec.Subject.Kind == KindContainer && rec.Op == OpPatch:
		return decodePayload[ContainerPayload](rec)
	case rec.Subject.Kind == KindContainer && rec.Op == OpPurge:
		return decodePayload[StatusPayload](rec)
	case rec.Subject.Kind == KindEviction && rec.Op == OpEviction:
		return decodePayload[Eviction](rec)
	case rec.Subject.Kind == KindGeneration && rec.Op == OpGeneration:
		return decodePayload[Generation](rec)
	case rec.Subject.Kind == KindBarrier && rec.Op == OpBarrier,
		rec.Subject.Kind == KindTrimmed && rec.Op == OpTrimmed:
		// THE TWO PAYLOAD-FREE RECORDS, and nil is their value rather
		// than an absence: the applier's switch has a case for each that
		// writes nothing of this domain's, which is what keeps "this kind
		// wrote nothing" distinguishable from "nobody classified this
		// kind".
		return nil, nil
	}
	return nil, fmt.Errorf("doclet: no payload shape for (%s, %s); a record's "+
		"kind and op together name its payload, and a pair this build does not "+
		"know is a newer peer's record rather than an empty one",
		rec.Subject.Kind, rec.Op)
}

// decodePayload reads one typed payload, refusing a shape from a newer build.
func decodePayload[T any](rec MutationRecord) (T, error) {
	var out T
	if len(rec.Mutation) == 0 {
		return out, fmt.Errorf("doclet: the record on %s carries no payload, and "+
			"(%s, %s) needs one", rec.Subject, rec.Subject.Kind, rec.Op)
	}
	if err := json.Unmarshal(rec.Mutation, &out); err != nil {
		return out, fmt.Errorf("doclet: decode the %s payload on %s: %w",
			rec.Op, rec.Subject, err)
	}
	return out, nil
}

// EncodeBarrier renders the read index's payload-free append.
//
// The read index owns when a barrier goes out and what its acknowledgement
// proves (a quorum-committed position); the domain owns its envelope, needs,
// subject grammar and the scope alphabet of its deferrals. This is where
// they meet.
//
// AN OP ID IS REFUSED: it becomes the Nats-Msg-Id, and a repeat inside the
// duplicate window is answered from the dedupe cache with no quorum round trip,
// returning a position nothing confirmed, which a barrier must never fake.
func EncodeBarrier(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.BarrierKind {
		return nil, fmt.Errorf("doclet: %q is not a barrier envelope", env.Kind)
	}
	if env.OpID != "" {
		return nil, fmt.Errorf("doclet: a barrier carries no op id and this one " +
			"has one — an op id becomes a message id, and a duplicate ack is " +
			"served with no quorum round trip at all")
	}
	return Encode(MutationRecord{
		RecordEnvelope: RecordEnvelope{
			// NEEDS NOTHING: the encoder refuses a barrier carrying a
			// versioned field
			// ([RecordEnvelope.readByEveryBuild]).
			Subject: BarrierSubject(),
			Op:      OpBarrier,
			Scope:   ScopeSet{Subject: true},
			Gen:     env.Gen,
		},
	})
}

// EncodeTrimmed renders the trim's trimmed record ([statelog.TrimmedEnvelope],
// ADR-0080) as a record this domain's applier decodes — the barrier's split:
// the framework owns when one is appended, what it removes and the floor its
// subject names, and the domain owns what a record on its log looks like.
//
// THE WRITER TRAVELS, unlike a barrier's: a trimmed record removes rows, so the
// eviction gate must be able to drop an evicted node's. NO OP ID, asserted —
// one becomes a message id and a ledger row nothing resolves. And the floor is
// CHECKED here, at the write, rather than in [Subject.Validate], which the
// read path runs too: a refusal there would turn one malformed record into an
// applier that stops on every node, where the framework's apply faults instead.
func EncodeTrimmed(env statelog.Envelope) ([]byte, error) {
	if env.Kind != statelog.TrimmedKind || env.Subject.Kind != statelog.TrimmedKind {
		return nil, fmt.Errorf("doclet: a %q envelope on %q is not a trimmed record",
			env.Kind, env.Subject)
	}
	if env.OpID != "" {
		return nil, fmt.Errorf("doclet: a trimmed record carries no op id and this " +
			"one has one — an op id becomes a message id and a ledger row nothing " +
			"resolves")
	}
	floor, err := statelog.TrimmedFloor(Domain{}.Stream().Name, env.Subject)
	if err != nil {
		return nil, fmt.Errorf("doclet: %w", err)
	}
	return Encode(MutationRecord{
		RecordEnvelope: RecordEnvelope{
			// NEEDS NOTHING, as a barrier does.
			Subject: TrimmedSubject(floor),
			Op:      OpTrimmed,
			Scope:   ScopeSet{Subject: true},
			Gen:     env.Gen,
			Writer:  env.Writer,
		},
	})
}
