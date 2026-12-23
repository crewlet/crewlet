// Package gitlab is the code-host integration: the forge agents review,
// merge and ship through.
//
// It is also the atlas's read of the group (ADR-0135, atlas.go): every
// project, its pipeline and its environments, read with GET alone under the
// company's read credential, or the provisioning token where there is none.
// And it serves the files of a project Gitlet does not mirror to the atlas's
// reader (ADR-0136, atlascode.go): a tree and a blob, never a choice of file.
package gitlab

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/logging"
)

var log = logging.Get("gitlab")

// Backend is the transport name.
const Backend = "gitlab"

// Reading a GitLab payload.
//
// # Typed, where the tracker's is not
//
// GitLab's webhook payloads are documented, versioned and stable across
// releases, so they decode into structs and every field a branch reads is
// declared in one place rather than spelled as a string at the point of use.
//
// A field GitLab adds is ignored rather than fatal, which makes an upgrade a
// non-event: encoding/json drops unknown keys and this deliberately keeps that.

// hook is one delivery, across every object kind this parser handles.
//
// ONE struct rather than one per kind. The kinds overlap heavily — every one
// carries a project, an actor and object_attributes — and a discriminated
// union would need the same fields declared four times, with four chances
// for one of them to be spelled differently.
type hook struct {
	Kind    string `json:"object_kind"`
	Attrs   attrs  `json:"object_attributes"`
	User    user   `json:"user"`
	Project struct {
		ID   int    `json:"id"`
		Path string `json:"path_with_namespace"`
	} `json:"project"`
	// ProjectID is the top-level fallback. The Note hook carries the
	// project id here as well as under project, and older releases carried
	// it ONLY here — a participants lookup keyed on the wrong one silently
	// returns nobody.
	ProjectID int `json:"project_id"`

	Assignees []user `json:"assignees"`
	Reviewers []user `json:"reviewers"`

	// MergeRequest and Issue are the NOTEABLE on a Note hook: the thing
	// commented on, carried alongside the note itself.
	MergeRequest noteable `json:"merge_request"`
	Issue        noteable `json:"issue"`

	Changes changes `json:"changes"`
}

type user struct {
	Username string `json:"username"`
}

type attrs struct {
	Action       string `json:"action"`
	IID          int    `json:"iid"`
	Title        string `json:"title"`
	Description  string `json:"description"`
	URL          string `json:"url"`
	Status       string `json:"status"`
	SHA          string `json:"sha"`
	Note         string `json:"note"`
	NoteableType string `json:"noteable_type"`
	// CreatedAt is GitLab's instant for the object, a note's place in its
	// thread.
	CreatedAt instant `json:"created_at"`

	// Type, LineCode, Position and Diff are a note's place on a diff
	// ([attrs.place]).
	Type     string   `json:"type"`
	LineCode string   `json:"line_code"`
	Position diffSpot `json:"position"`
	Diff     diffSpot `json:"st_diff"`
}

// diffNote is a note's `type` where it is on a line of a diff (docs.gitlab.com,
// "Discussions API").
const diffNote = "DiffNote"

// diffSpot is a place in a diff as a note hook carries one: `position`, in the
// shape the Discussions API documents, null for a note on the item as a whole; or
// `st_diff`, the file of a commit's, which names no line. A NUMBER ON OTHER HOOKS,
// an issue's rank among them, so what it cannot read is no place, never a
// decode error.
type diffSpot struct {
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
	OldLine int    `json:"old_line"`
	NewLine int    `json:"new_line"`
}

// UnmarshalJSON implements [json.Unmarshaler]: never an error, see [diffSpot].
func (d *diffSpot) UnmarshalJSON(raw []byte) error {
	type fields diffSpot
	var read fields
	if json.Unmarshal(raw, &read) == nil {
		*d = diffSpot(read)
	}
	return nil
}

// place is the part of a diff a note is on, "" for none, and whether it is on one
// the hook does not name.
func (a attrs) place() (on string, unplaced bool) {
	switch at := a.Position; {
	case at.NewPath != "" && at.NewLine > 0:
		return at.NewPath + ":" + strconv.Itoa(at.NewLine), false
	case at.OldPath != "" && at.OldLine > 0:
		return at.OldPath + ":" + strconv.Itoa(at.OldLine) + ", before the change", false
	case at.NewPath != "" || at.OldPath != "":
		return cmp.Or(at.NewPath, at.OldPath), false
	}
	if on = cmp.Or(a.Diff.NewPath, a.Diff.OldPath); on != "" {
		return on, a.LineCode != ""
	}
	return "", a.Type == diffNote || a.LineCode != ""
}

// instant is a payload timestamp in either format GitLab has sent: ISO 8601
// (GitLab 19.0 on, to the millisecond) or "2016-08-12 15:23:28 UTC" before it
// (docs.gitlab.com, "Webhook events"). One it cannot read is zero, never a
// decode error: a timestamp only sequences the wake, which falls back to its
// receipt, and must not cost the delivery.
type instant struct{ time.Time }

// instantLayouts are the formats [instant] reads, newest first.
var instantLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700"}

// UnmarshalJSON implements [json.Unmarshaler]: never an error, see [instant].
func (t *instant) UnmarshalJSON(raw []byte) error {
	t.Time = readInstant(raw)
	return nil
}

// readInstant is raw as an instant in one of [instantLayouts], zero for
// anything else.
func readInstant(raw []byte) time.Time {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return time.Time{}
	}
	for _, layout := range instantLayouts {
		if at, err := time.Parse(layout, s); err == nil {
			return at.UTC()
		}
	}
	return time.Time{}
}

type noteable struct {
	IID       int    `json:"iid"`
	Title     string `json:"title"`
	Assignees []user `json:"assignees"`
}

// changes is the before/after diff an update hook carries.
//
// Only the three this parser routes on. GitLab sends a diff entry for every
// field that moved — labels, milestone, due date, updated_at — and none of
// the others names a person to notify.
type changes struct {
	Assignees   userDiff `json:"assignees"`
	Reviewers   userDiff `json:"reviewers"`
	Description textDiff `json:"description"`
}

type userDiff struct {
	Previous []user `json:"previous"`
	Current  []user `json:"current"`
}

type textDiff struct {
	Previous string `json:"previous"`
	Current  string `json:"current"`
}

// decode reads a delivery.
//
// PREFERS THE RAW BYTES, which are the ones the signature was checked
// against and the only fully faithful copy: a payload that made a round trip
// through a map has had every number turned into a float, which is how an
// issue iid of 42 comes back as "42" in one place and "42.000000" in
// another. The map is the fallback for a delivery published from inside the
// engine, where there are no bytes because nothing arrived over a wire.
func decode(w types.RawWebhook) (hook, error) {
	var h hook
	raw := w.BodyRaw
	if len(raw) == 0 {
		encoded, err := json.Marshal(w.Body)
		if err != nil {
			return hook{}, fmt.Errorf("gitlab: re-encode delivery: %w", err)
		}
		raw = encoded
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return hook{}, fmt.Errorf("gitlab: decode delivery: %w", err)
	}
	return h, nil
}

// projectID is the project this delivery belongs to, from either place it
// can appear.
func (h hook) projectID() int {
	if h.Project.ID != 0 {
		return h.Project.ID
	}
	return h.ProjectID
}

// actor is who caused the event, lowercased.
//
// LOWERCASED EVERYWHERE, at every boundary, because GitLab preserves the
// case a username was created with and echoes whatever case a mention was
// typed in — so "@Ana" in a comment and "ana" on an assignee list are one
// person, and a parser comparing them raw wakes her twice or not at all.
func (h hook) actor() string { return strings.ToLower(h.User.Username) }

// usernames reads a users array, lowercased, skipping the empty entries a
// removed member leaves behind.
func usernames(users []user) []string {
	out := make([]string, 0, len(users))
	for _, u := range users {
		if name := strings.ToLower(strings.TrimSpace(u.Username)); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// added is who is newly present in a diff's current list.
//
// THE DIFF, NOT THE LIST. An update hook carries the whole assignee list
// every time any field changes, so routing to the list would ping every
// assignee each time somebody moved a label. Being ADDED is the moment the
// work becomes yours; being removed is not a task.
func added(d userDiff) []string {
	previous := make(map[string]bool, len(d.Previous))
	for _, name := range usernames(d.Previous) {
		previous[name] = true
	}
	var out []string
	for _, name := range usernames(d.Current) {
		if !previous[name] {
			out = append(out, name)
		}
	}
	return out
}
