package cards

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/redact"
)

// A REFUSAL A PERSON READS IS THE ENGINE'S OWN SENTENCE, chosen by what kind of
// refusal it is, never the route's account of the request.
//
// The route's `detail` and `hint`, and every error the assistant's own checks
// raise about a call, are written for whoever corrects the request: they name
// tools, fields, config keys, routes and the values to send instead. The model
// needs all of it ([wire.Refusal.ForModel]); a person learns nothing from it.
// So the sentence a person reads is decided here, once, from the refusal's
// code and status, and every place a refusal leaves the engine for a person (a
// step's line, a read's error card, a failed proposal's strip) goes through
// [PersonRefusal]. What to do next is the assistant's to say, from the detail
// it was handed.

// The sentences a person reads, by kind of refusal. Each is whole on its own,
// says nothing about what changed (a failed proposal's card adds "Nothing
// changed." itself), and names no tool, field, route or value.
//
// A REFUSAL ON AUTHORITY SAYS ITS RULE: the authority table answers most
// refusals `403 unauthorized`, few of them a missing permission, so by status
// all would read refusedAccess. One carrying the table's reason says the
// envelope's sentence for it ([httpjson.RefusalMessage]). The rule and the
// grants stay as closed-set words a client decides by: the grants alone cannot
// say whether a permission is the way past (a stale proof's admitted the
// person), the reason can.
const (
	refusedAccess    = "You do not have the access this needs."
	refusedSignedOut = "Your session has ended. Sign in again, then ask once more."
	refusedStepUp    = "This needs you to confirm it is you first."
	refusedMissing   = "The record this needs could not be found."
	refusedExists    = "That already exists."
	refusedRace      = "Another change landed at the same moment."
	refusedConflict  = "It has changed, or is in a state that does not take this change."
	refusedTooLarge  = "It is larger than the engine accepts."
	refusedBusy      = "The engine is busy. Try again in a moment."
	refusedValue     = "One of its values was not accepted."
	refusedUnsent    = "Ask Crewlet asked for it in a form the engine does not accept, " +
		"so it was not sent."
	refusedUnread  = "What this would change could not be read."
	refusedGeneric = "The engine did not accept it."
)

// Codes the assistant raises itself, before or instead of a route's answer.
// They are the turn's own (internal/assistant), named here because this is
// where their sentence is chosen.
const (
	// CodeInvalidCall is a call refused as the model wrote it, before
	// anything was sent.
	CodeInvalidCall = "invalid_input"
	// CodePreviewUnreadable is a change whose preview could not read the
	// object it changes.
	CodePreviewUnreadable = "preview_unreadable"
)

// RefusalResumes is the hint a failed proposal's card carries: the turn is
// handed the route's whole refusal, so the assistant says what can be done.
// Not "a change that can apply": a state refusal is cleared by whoever changes
// the state (an archived project's lead, a trashed task's restore), which no
// change the assistant could prepare does.
const RefusalResumes = "Ask Crewlet has the details and will say what can be done."

// RefusalSettled is the hint in its place for a refusal no change mends, to
// the same request or to the state it met — the turn has ended, has taken all
// the notes it takes, or the question was answered; the artifact's purge has
// begun; the write can no longer be undone: the assistant still has the
// details, and says what can be done instead.
const RefusalSettled = "Ask Crewlet has the details and will say what can still be done."

// RefusalHint is the hint a failed proposal's card carries for a refusal of
// code: [RefusalSettled] where no change mends it, else [RefusalResumes].
func RefusalHint(code string) string {
	switch code {
	case string(httpjson.CodeNotRunning), string(httpjson.CodeNotesSpent), string(httpjson.CodeAlreadyAnswered),
		string(httpjson.CodeArtifactPurging), string(httpjson.CodeNotUndoable):
		return RefusalSettled
	}
	return RefusalResumes
}

// codeSentences are the sentences for the codes that say more than their
// status: above all a 409's or a 412's, which is a race, a collision or the
// state of what the write is about (in the trash, past the storage quota, a
// full inbox), each a different thing for a person to do. By status all would
// read refusedRace, sending a person to retry what retrying never changes. A
// 409 or 412 whose code has no sentence here says only that it was not accepted.
var codeSentences = map[string]string{
	// THE RACES: somebody else's change landed first, and asking again
	// against what is there now is the whole of it.
	"stale":             refusedRace,
	"stale_version":     refusedRace,
	"version_moved":     refusedRace,
	"revision_advanced": refusedRace,
	"proposal_stale":    refusedRace,
	// THE COLLISIONS: what the write would make is there already.
	"exists":            refusedExists,
	"not_creatable":     refusedExists,
	"entity_exists":     refusedExists,
	"label_taken":       "Another version already has that label.",
	"source_taken":      "Another of its owner's artifacts already has that address.",
	"folder_name_taken": "Something in that folder already has that name.",
	// THE STATES: what the write is about refuses it, until somebody changes
	// it or for good ([RefusalHint] tells the two apart), and no rereading
	// changes it, so each is said as what it is. `conflict` is a state or a
	// race the domain said no more about.
	"conflict":            refusedConflict,
	"already_answered":    "Somebody has already answered it.",
	"reassignment_budget": "It has been handed between seats as often as it may be. A person has to pick it up now.",
	"inbox_full":          "The inbox holds as many marks as it may. Mark everything up to here read first.",
	"notes_full":          "The turn already holds as many notes as it can before it reads them. Send it again once it has read them, at its next step.",
	"notes_spent":         "The turn or meet has taken as many messages from people as one takes. Put the rest on the work item.",
	"not_running":         "It is not running any more, or not waiting for this.",
	"quota_exceeded":      "The company has used all the storage its quota allows.",
	"artifact_trashed":    "It is in the trash. Restore it first.",
	"artifact_purging":    "It is being deleted for good.",
	"labels_full":         "Every label it can keep is in use.",
	"folder_limit":        "There is no room for another folder there.",
	"folder_widens":       "This would show the folder to more people, which needs confirming first.",
	"folder_cycle":        "A folder cannot go inside itself.",
	"folder_depth":        "Folders cannot nest that deep.",
	"folder_ambiguous":    "That names more than one folder.",
	"carried_object_gone": "A file it carries over is gone.",
	"upload_missing":      "A file it names has not arrived.",
	"upload_consumed":     "That upload has already been used.",
	"still_running":       "An earlier attempt of it is still running. Send it again once that has answered.",
	"upload_expired":      "That upload is too old to use. Upload it again.",
	"not_undoable":        "It can no longer be undone.",
	"seat_not_granted":    httpjson.CodeSeatNotGranted.Message(),
	// WHATEVER THE STATUS.
	"step_up_required":    refusedStepUp,
	"body_too_large":      refusedTooLarge,
	CodePreviewUnreadable: refusedUnread,
}

// PersonRefusal is r as a person reads it: its code, its rule's reason and its
// grants, and the engine's own sentence for its kind ([personSentence]) in
// place of the route's or the model's words. status is the route's answer,
// zero for a call refused before anything was sent. The detail is left
// behind: it is the model's.
func PersonRefusal(r wire.Refusal, status int) wire.Refusal {
	return wire.Refusal{Code: r.Code, Message: personSentence(r, status, false), Reason: r.Reason,
		Grants: slices.Clone(r.Grants)}
}

// AskedRefusal is [PersonRefusal] for a request the assistant made on its own
// within the turn (a read, a change's preview, a call refused before it was
// sent). A 404 there is the call naming something that is not here, which is
// said as the call's ([askedMissing]), never as a record gone; it and a call
// refused as written are marked [wire.Refusal.OwnCall].
func AskedRefusal(r wire.Refusal, status int) wire.Refusal {
	out := wire.Refusal{Code: r.Code, Message: personSentence(r, status, true), Reason: r.Reason,
		Grants: slices.Clone(r.Grants)}
	out.OwnCall = status == http.StatusNotFound || status == 0 && r.Code == CodeInvalidCall
	return out
}

// askedMissing is the sentence for r, a 404 of the assistant's own call: what
// it asked for that is not here, naming the integration where the call named
// one, never the value it sent.
func askedMissing(r wire.Refusal) string {
	on := "here"
	if r.Integration != "" {
		on = "on " + r.Integration
	}
	switch r.Code {
	case string(httpjson.CodeNoSuchSeat):
		return "Ask Crewlet asked for an agent that is not set up " + on + "."
	case string(httpjson.CodeNoSeatAccess):
		if r.Integration != "" {
			return "Ask Crewlet asked for access that is not set up " + on + "."
		}
		return "Ask Crewlet asked for an integration that is not set up here."
	case string(httpjson.CodeUnknownKind):
		return "Ask Crewlet asked for an integration that is not set up here."
	}
	return "Ask Crewlet asked for something that is not here."
}

// personSentence is the sentence for refusal r, answered at status: its
// rule's, where the authority table refused; a person's words, where the
// route wrote them for a person ([wire.Refusal.Said]) and they keep the rule
// every sentence here keeps; [askedMissing] for an asked call's 404; else
// its code's ([codeSentences]); else its status's class.
//
// A person's own words are read as they are: a route answering a tool's
// refusal answers in the words the refusal carries for a person, and in no
// `detail` where it carries none (internal/api/operator's Fail, ADR-0060). The
// route marks that `detail` as a person's by telling the tool's sentence beside
// it in process, never on the answer. Such words are redacted and held to
// [ForAPerson]; an unmarked detail is the model's.
func personSentence(r wire.Refusal, status int, asked bool) string {
	if r.Reason != "" {
		if said := httpjson.RefusalMessage(httpjson.Code(r.Code), r.Reason, r.Grants); said != "" {
			return said
		}
	}
	if said := redact.Secrets(r.Said); ForAPerson(said) {
		return said
	}
	if asked && status == http.StatusNotFound {
		return askedMissing(r)
	}
	code := r.Code
	if said, ok := codeSentences[code]; ok {
		return said
	}
	switch {
	case status == 0 && code == CodeInvalidCall:
		return refusedUnsent
	case status == http.StatusUnauthorized:
		return refusedSignedOut
	case status == http.StatusForbidden:
		return refusedAccess
	case status == http.StatusNotFound, status == http.StatusGone:
		return refusedMissing
	case status == http.StatusRequestEntityTooLarge:
		return refusedTooLarge
	case status == http.StatusTooManyRequests, status == http.StatusServiceUnavailable:
		return refusedBusy
	case status == http.StatusBadRequest, status == http.StatusUnprocessableEntity,
		status == http.StatusPreconditionRequired, status == http.StatusUnsupportedMediaType:
		return refusedValue
	}
	return refusedGeneric
}

// internalWords are what a sentence written for a model carries and a person
// never reads: a code span, a route, a snake_case name (a tool, a field, a
// code) and the em dash the product's copy does not use.
var internalWords = regexp.MustCompile("`|\\b(GET|PUT|POST|PATCH|DELETE) /|\\b[a-z]+_[a-z_]+\\b|\u2014")

// ForAPerson reports whether s is a sentence a person may read as it was
// written: whole, and naming none of the engine's internals. Every sentence
// [PersonRefusal] chooses keeps it, and the words a route wrote for a person
// are read only where they do.
func ForAPerson(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && strings.ContainsRune(".?!", rune(s[len(s)-1])) &&
		!internalWords.MatchString(s)
}
