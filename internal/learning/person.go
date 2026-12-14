package learning

import (
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/words"
)

// A preference note is about one person, and is shown only to a turn that
// person speaks in: "Sam prefers terse replies" read on a turn where Morgan
// is asking would be applied to Morgan. So the note names its person as a
// [Subject], the identity a turn's senders carry, and every seat-facing read
// keeps it only where that subject is among the turn's senders
// ([DiaryEntry.ShownTo]). A preference note naming nobody is never shown: a
// row can arrive without a person (an older build's copy carries none), and
// the read, not the writer, is the guarantee.

// Subject identifies a person a turn spoke with: who a preference note is
// about, and who a turn's senders are. Empty fields are "" rather than NULL:
// a note's person columns hold them as written, and a resolved seat (Handle
// set) and an unmapped external human (ExternalID plus Platform) are both
// whole identities.
type Subject struct {
	// Handle is the seat's handle, when the person resolved to one.
	Handle string
	// ExternalID and Platform identify an unmapped external human.
	ExternalID string
	Platform   string
	// Name is display only and is not part of the identity: a person
	// renaming themselves on a chat surface must not orphan their notes.
	Name string
}

// SubjectOf is the subject an inbound sender's identity names: the one
// conversion, so a note written about a sender and a filter told who the
// turn's senders are agree about who somebody is.
func SubjectOf(id types.CanonicalIdentity) Subject {
	return Subject{
		Handle:     strings.TrimSpace(id.Handle),
		ExternalID: strings.TrimSpace(id.ExternalID),
		Platform:   strings.TrimSpace(id.Platform),
		Name:       strings.TrimSpace(id.DisplayName),
	}
}

// Resolved reports whether the subject is a known seat.
func (s Subject) Resolved() bool { return s.Handle != "" }

// Valid reports whether the subject identifies anyone at all.
func (s Subject) Valid() bool {
	return s.Handle != "" || (s.ExternalID != "" && s.Platform != "")
}

// Label is how a prompt names the subject: the display name, then in
// parentheses the identity that outlives a rename ([Subject.PersonID]).
// Either half stands alone when the other is missing, and "" means nobody.
// One rendering, so the id a prompt shows is the one a writer passes back as
// a note's `person`.
func (s Subject) Label() string {
	name := strings.TrimSpace(s.Name)
	id := strings.TrimSpace(s.Handle)
	if id == "" {
		id = strings.TrimSpace(s.ExternalID)
		if platform := strings.TrimSpace(s.Platform); id != "" && platform != "" {
			id = platform + ":" + id
		}
	}
	switch {
	case name != "" && id != "" && name != id:
		return name + " (" + id + ")"
	case name != "":
		return name
	}
	return id
}

// PersonID is how a seat names a subject in a note's `person`: a colleague's
// handle, anyone else's platform and id as `platform:id`. It is the identity
// half of [Subject.Label], so the name a prompt shows in parentheses is the one
// a writer passes back; "" for a subject that identifies nobody.
func (s Subject) PersonID() string {
	if handle := strings.TrimSpace(s.Handle); handle != "" {
		return handle
	}
	id, platform := strings.TrimSpace(s.ExternalID), strings.TrimSpace(s.Platform)
	if id == "" || platform == "" {
		return ""
	}
	return platform + ":" + id
}

// SamePerson reports whether s and o are one person: one seat's handle, or one
// id on one platform. A colleague reaches a seat on several surfaces under one
// handle, so a handle match needs no platform; a subject naming nobody is
// nobody's match.
func (s Subject) SamePerson(o Subject) bool {
	if s.Handle != "" && s.Handle == o.Handle {
		return true
	}
	return s.ExternalID != "" && s.Platform != "" &&
		s.ExternalID == o.ExternalID && s.Platform == o.Platform
}

// PersonAmong is the sender id names, and whether exactly one does: id is a
// sender's [Subject.PersonID], their `platform:id`, or their bare platform id,
// the forms a prompt shows a sender by. Ambiguous or unknown is not found: a
// preference kept about the wrong person is worse than one not kept.
func PersonAmong(id string, senders []Subject) (Subject, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Subject{}, false
	}
	var found []Subject
	for _, s := range senders {
		if !s.Valid() || slices.ContainsFunc(found, s.SamePerson) {
			continue
		}
		if names(s, id) {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		return Subject{}, false
	}
	return found[0], true
}

// names reports whether id is one of the forms s is shown by.
func names(s Subject, id string) bool {
	if id == s.PersonID() {
		return true
	}
	external := strings.TrimSpace(s.ExternalID)
	if external == "" {
		return false
	}
	return id == external || (s.Platform != "" && id == strings.TrimSpace(s.Platform)+":"+external)
}

// ShownTo reports whether a seat may be shown d on a turn whose senders are
// senders: any note but a preference, and a preference only where its person
// is one of them. shownWhere is the same rule over agent_diary's columns.
func (d DiaryEntry) ShownTo(senders []Subject) bool {
	return d.About != AboutPreference || slices.ContainsFunc(senders, d.Person.SamePerson)
}

// shownWhere is [DiaryEntry.ShownTo] as a predicate over agent_diary's
// columns, with its arguments, so a read's limit is filled with notes it may
// show. TestTheShownPredicateIsShownTo holds the two to each other.
func shownWhere(senders []Subject) (string, []any) {
	var (
		clauses []string
		args    []any
	)
	for _, s := range senders {
		clauses = append(clauses, `(person_handle <> '' AND person_handle = ?)
			OR (person_external_id <> '' AND person_platform <> ''
				AND person_external_id = ? AND person_platform = ?)`)
		args = append(args, s.Handle, s.ExternalID, s.Platform)
	}
	if len(clauses) == 0 {
		return `provenance <> 'preference'`, nil
	}
	return `(provenance <> 'preference' OR ` + strings.Join(clauses, " OR ") + `)`, args
}

// PersonsShown is the senders a note may name as its person, one per person,
// each as "`id` (name)": what a refusal of a bad `person` lists, so the next
// call can name one.
func PersonsShown(senders []Subject) []words.Said {
	var (
		kept []Subject
		out  []words.Said
	)
	for _, s := range senders {
		id := s.PersonID()
		if id == "" || slices.ContainsFunc(kept, s.SamePerson) {
			continue
		}
		kept = append(kept, s)
		shown := "`" + id + "`"
		if name := strings.TrimSpace(s.Name); name != "" && name != id {
			shown += " (" + name + ")"
		}
		out = append(out, words.Said(shown))
	}
	return out
}
