package notify

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/provenance"
)

// Coalescing: N events in one partition become ONE trigger.
//
// The companion of the broker's batched delivery. A seat's pending inbox is
// partitioned by PARTITION KEY (the conversation identity or a finer cut of
// it) and a partition of several events is merged here, so five comments on
// one issue cost one turn.
//
// The merged event keeps every consumer working unchanged: the flat fields
// mirror the LATEST constituent, whose metadata carries a reply's pointers;
// the full list rides alongside for workers that observe every sender; and
// the fields that bound a turn, recon and delegation depth, merge
// conservatively rather than taking the latest.

// Coalesce merges same-conversation notifications into one trigger.
//
// A single event is returned unchanged, which is the overwhelmingly common
// case and must stay exactly the pre-coalescing path: a partition of one that
// went through the merge would gain a digest header describing one event.
func Coalesce(prompts Prompts, evs []types.ExternalNotification, at []time.Time) (types.ExternalNotification, bool) {
	if len(evs) == 0 {
		return types.ExternalNotification{}, false
	}
	ordered := chronological(evs, at)
	latest := ordered[len(ordered)-1].event
	if len(ordered) == 1 {
		return latest, true
	}
	prompt := prompts.For(latest.NotificationSource)
	superseded := laterDuplicates(prompt, ordered)

	merged := latest
	merged.Body = digest(prompt, ordered, superseded)
	merged.SalientBody = mergedSalient(prompt, ordered, superseded)
	merged.Messages = constituents(ordered)
	// CONSERVATIVE: a merge must not be able to launder a constraint.
	// Addressed is any() across the constituents: one direct mention inside
	// a burst of broadcasts is still somebody waiting for an answer, and
	// coalescing it away would let a merge turn an ask into traffic the seat
	// may ignore.
	merged.Addressed = slices.ContainsFunc(ordered, func(c constituent) bool {
		return c.event.Addressed
	})
	merged.Owes = mergedOwes(ordered)
	// A DIGEST OF SEVERAL IS NO ONE'S COMMENT, whatever its latest is.
	merged.Comment, merged.Happened = nil, nil
	return merged, true
}

// mergedOwes is the chat surface a merged trigger owes: the LATEST
// constituent's that owes one.
//
// CARRIED THROUGH THE MERGE as Addressed is: a promised post followed in the
// same partition by a watcher's remark would otherwise lose the promise to
// whichever event the broker delivered last.
//
// ONE SURFACE, because a merged notification names one
// ([types.ExternalNotification.Owes]). Sources whose wakes can owe different
// surfaces partition them apart (the tracker cuts its key by the surface
// owed), so every constituent owes the same surface or none and latest-wins
// only picks among equals.
func mergedOwes(ordered []constituent) string {
	for i := len(ordered) - 1; i >= 0; i-- {
		if owes := ordered[i].event.Owes; owes != "" {
			return owes
		}
	}
	return ""
}

// constituent is one event with the timestamp it is ordered by.
//
// Carried alongside rather than read off the event because the ORDER is the
// caller's fact: the events arrive from a broker partition, and their envelope
// timestamps are what put them in sequence. A merge that sorted by something
// on the payload would reorder a conversation whenever a third-party app
// stamped its own clock.
type constituent struct {
	event types.ExternalNotification
	at    time.Time
}

// chronological pairs each event with its timestamp and sorts.
//
// A STABLE sort, so two events sharing a timestamp (which a third-party app
// emitting a burst routinely produces) keep the order the broker delivered
// them in. Re-ordering them would rewrite the conversation on nothing but a
// tie.
func chronological(evs []types.ExternalNotification, at []time.Time) []constituent {
	out := make([]constituent, 0, len(evs))
	for i, ev := range evs {
		c := constituent{event: ev}
		if i < len(at) {
			c.at = at[i]
		}
		out = append(out, c)
	}
	slices.SortStableFunc(out, func(a, b constituent) int { return a.at.Compare(b.at) })
	return out
}

// digest renders the merged body: the earlier constituents in order, then the
// latest one in full.
//
// The latest LAST and complete, because a third-party app's prompt
// scaffolding (its triage rules, its "how to get full context" block) is
// built into that body. Rendering it once, from the most recent state, is
// what keeps a five-event digest from repeating the same boilerplate five
// times with progressively staler pointers in it.
func digest(prompt Prompt, ordered []constituent, superseded map[int]bool) string {
	var b strings.Builder
	b.WriteString("## Coalesced updates (" + strconv.Itoa(len(ordered)) +
		" events in this conversation)\n")
	b.WriteString("Oldest first, the MOST RECENT in full after them. Handle them as ONE piece of work, and " +
		"reply at most once.\n\n")
	// ONE TOKEN FOR THE DIGEST: the latest constituent's, which its body —
	// rendered whole below — is already fenced under and which the merged
	// event carries, so every earlier fence is moved onto it.
	fence := provenance.Boundary(ordered[len(ordered)-1].event.FenceBoundary)
	for i, c := range ordered[:len(ordered)-1] {
		b.WriteString(digestLine(prompt, c, superseded[i], fence) + "\n")
	}
	b.WriteString("\n---\n\n")
	b.WriteString(ordered[len(ordered)-1].event.Body)
	return b.String()
}

// digestLine renders one earlier constituent as a bullet.
//
// NO LENGTH CAP on the body: the seat reads the digest as its trigger, and the
// line that mattered may be at the end. Continuation lines are indented so a
// multi-line body stays inside its bullet.
//
// WHAT A CONSTITUENT'S PROMPT FENCED IS RENDERED FENCED. A source that fences
// what somebody said ([ChatPrompt]) put it in its own body under the
// constituent's own token; the line carries those fences re-keyed onto fence,
// the digest's token, since the raw message would hand the seat an earlier
// speaker's words unlabelled beside a later one's fenced. It begins at the
// message itself ([fromTheMessage]).
func digestLine(prompt Prompt, c constituent, duplicate bool, fence provenance.Boundary) string {
	sender := c.event.Sender
	if sender == "" {
		sender = "(unknown sender)"
	}
	when := c.event.Metadata["timestamp"]
	if when == "" && !c.at.IsZero() {
		when = c.at.UTC().Format(time.RFC3339)
	}
	label := "- **" + sender + "** (" + when
	if kind := eventTypeOf(c.event); kind != "" {
		label += ", " + kind
	}
	if note := prompt.DigestNote(c.event.Metadata); note != "" {
		label += "; " + note
	}
	label += ")"

	if duplicate {
		return label + ": (the same as a later update)"
	}
	body := strings.TrimSpace(effectiveBody(prompt, c.event))
	if body == "" {
		return label + ": (no message body)"
	}
	own := provenance.Boundary(c.event.FenceBoundary)
	if fenced := fromTheMessage(provenance.Fences(c.event.Body, own), own, rawBody(c.event)); len(fenced) > 0 {
		for i, f := range fenced {
			fenced[i] = provenance.Rekey(f, own, fence)
		}
		return label + ":\n  " + strings.ReplaceAll(strings.Join(fenced, "\n"), "\n", "\n  ")
	}
	return label + ": " + strings.ReplaceAll(body, "\n", "\n  ")
}

// fromTheMessage is fenced from the fence of the message itself on, and all of it
// where none holds that. WHAT A PROMPT FENCES AHEAD OF THE MESSAGE is what the
// conversation began with: the latest one tells it in full, under the sentences
// that say what it is, and in an earlier line it would read as the sender's words.
func fromTheMessage(fenced []string, own provenance.Boundary, message string) []string {
	carried := provenance.Unfence(own, provenance.Label{}.Fence(own, message))
	for i, f := range slices.Backward(fenced) {
		if provenance.Unfence(own, f) == carried {
			return fenced[i:]
		}
	}
	return fenced
}

// effectiveBody is the body a constituent contributes, per the source's
// supersede rule.
//
// ONE resolver for the digest and the merged salient text, so the trigger the
// executor reads and the ask the turn records can never say different things
// about what was said.
func effectiveBody(prompt Prompt, ev types.ExternalNotification) string {
	return prompt.DigestBody(eventTypeOf(ev), rawBody(ev))
}

// eventTypeOf prefers the third-party app's own metadata over the envelope field.
//
// A parser that carries a finer-grained type in metadata knows more than the
// envelope's coarse one, and the supersede rules are written against the finer
// name.
func eventTypeOf(ev types.ExternalNotification) string {
	if kind := ev.Metadata["event_type"]; kind != "" {
		return kind
	}
	return ev.SourceEventType
}

// rawBody honours the salient-body contract.
//
// nil means the producer emitted no distinct raw message — an extension
// without a prompt builder, for which the body IS the message — so it falls
// back. An EMPTY STRING is a genuinely contentless message and must not fall
// back, or the digest fills with the scaffolding the salient body exists to
// strip.
func rawBody(ev types.ExternalNotification) string {
	if ev.SalientBody != nil {
		return *ev.SalientBody
	}
	return ev.Body
}

// laterDuplicates finds constituents a later one from the same sender repeats.
//
// Webhook sources re-emit unchanged state on every event — a code host sends
// the whole pull-request description each time a label moves — and rendering N
// identical copies buries the one actionable line of the text the turn reads.
//
// SAME SENDER and byte-identical, both required. The later copy still renders,
// in the digest or in full as the latest, so nothing is lost; and two
// different people each saying "+1" are two facts, not one repeated.
func laterDuplicates(prompt Prompt, ordered []constituent) map[int]bool {
	bodies := make([]string, len(ordered))
	for i, c := range ordered {
		bodies[i] = strings.TrimSpace(effectiveBody(prompt, c.event))
	}
	duplicates := map[int]bool{}
	for i := range ordered {
		if bodies[i] == "" {
			continue
		}
		for j := i + 1; j < len(ordered); j++ {
			if bodies[j] == bodies[i] && ordered[j].event.Sender == ordered[i].event.Sender {
				duplicates[i] = true
				break
			}
		}
	}
	return duplicates
}

// mergedSalient is the sender-attributed raw text of the whole conversation.
//
// What the turn it wakes is judged against: the engine's turn ask
// (prefetch.Request.Ask) is a notification's subject and this, which the turn
// records as asked. So it carries the same supersede rule the digest does — a
// body the source superseded contributes nothing here either.
// It is a POINTER because the field distinguishes nil from empty: a merge
// always produces a salient body, even an empty one, and letting it read as
// nil would send a worker back to the scaffolding-laden digest.
func mergedSalient(prompt Prompt, ordered []constituent, superseded map[int]bool) *string {
	var lines []string
	for i, c := range ordered {
		if superseded[i] {
			continue
		}
		body := strings.TrimSpace(effectiveBody(prompt, c.event))
		if body == "" {
			continue
		}
		sender := c.event.Sender
		if sender == "" {
			sender = "(unknown sender)"
		}
		lines = append(lines, sender+": "+body)
	}
	merged := strings.Join(lines, "\n\n")
	return &merged
}

// SalientMessage is one message of a delivered notification, and who wrote it.
type SalientMessage struct {
	Text  string
	Label provenance.Label

	// ByActor says that whoever caused its event is who wrote it, which a vendor's
	// notice names apart: who hands a ticket on needn't have written what is in it.
	// Said says that they have just done so ([BodySaidField]).
	ByActor, Said bool
}

// SalientMessages are the messages whose words the salient body of a delivered
// notification holds, each under its own label ([SalientLabels]): of a coalesced
// one what [mergedSalient] has of them, for a reader who has to tell one writer's
// words from another's.
func SalientMessages(prompts Prompts, n types.ExternalNotification, parties Parties, self string) []SalientMessage {
	labels := SalientLabels(prompts, n, parties, self)
	prompt := prompts.For(n.NotificationSource)
	ordered := []constituent{{event: n}}
	if len(n.Messages) > 0 {
		ordered = ordered[:0]
		for _, m := range n.Messages {
			ordered = append(ordered, constituent{at: m.Timestamp, event: types.ExternalNotification{
				Sender: m.Sender, SourceEventType: m.SourceEventType, SalientBody: &m.Body, Metadata: m.Metadata}})
		}
	}
	superseded := laterDuplicates(prompt, ordered)
	var said []SalientMessage
	for i, c := range ordered {
		text := rawBody(c.event)
		if len(n.Messages) > 0 {
			text = effectiveBody(prompt, c.event)
		}
		if text = strings.TrimSpace(text); text != "" && !superseded[i] {
			said = append(said, SalientMessage{Text: text, Label: labels[i],
				ByActor: actorWrote(c.event.Sender, c.event.Metadata), Said: c.event.Metadata[BodySaidField] != ""})
		}
	}
	return said
}

// constituents is every event in the conversation, at full fidelity.
//
// The flat fields mirror only the latest, which is right for replying but
// wrong for the turn's record: one that named only the last sender would never
// show the four people who spoke before them.
func constituents(ordered []constituent) []types.CoalescedMessage {
	out := make([]types.CoalescedMessage, 0, len(ordered))
	for _, c := range ordered {
		out = append(out, types.CoalescedMessage{
			Sender:          c.event.Sender,
			Body:            rawBody(c.event),
			Timestamp:       c.at,
			SourceEventType: c.event.SourceEventType,
			Metadata:        c.event.Metadata,
			Addressed:       c.event.Addressed,
			Writer:          c.event.Writer,
			SentFor:         c.event.SentFor,
			Origin:          c.event.Origin,
		})
	}
	return out
}
