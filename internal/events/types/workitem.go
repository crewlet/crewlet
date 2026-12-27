package types

// A turn is charged to ONE work item, and this is the vocabulary that names it
// on the wire: the item, the tracker it lives in, and why the engine believes
// the turn was on it. The resolution itself — which rule answers first, and
// when a turn is on nothing — belongs to the engine that dispatches the turn;
// what lives here is the shape every event, row and screen reads it as.

// WorkBackend names the tracker a work item lives in: one of those below, or a
// connected app, by the name of the connection.
//
// NOT the company's configured tracker (config.TrackerBackend): that says
// where a company keeps ITS work; this says where one ITEM lives. A company on
// the Worklet still has seats woken by a GitHub or GitLab issue, so the set
// here is wider than the trackers a company can choose.
type WorkBackend string

// The trackers the engine hosts or has an integration of its own for.
const (
	// WorkWorklet is a Worklet task. Its value, `native`, is part of every
	// stored item ref (`native:<task id>`) and every event's `work_item`.
	WorkWorklet WorkBackend = "native"

	// WorkJira is a Jira issue.
	WorkJira WorkBackend = "jira"

	// WorkGitHub is a GitHub issue or pull request.
	WorkGitHub WorkBackend = "github"

	// WorkGitLab is a GitLab issue or merge request.
	WorkGitLab WorkBackend = "gitlab"
)

// Valid reports whether b could name a tracker: small letters, digits and
// underscores after a letter, as every connection is named. Whether the company has
// that connection is not asked: an item is known by its [WorkItem.Ref] for longer.
func (b WorkBackend) Valid() bool {
	for i, r := range b {
		if (r < 'a' || r > 'z') && (i == 0 || r != '_' && (r < '0' || r > '9')) {
			return false
		}
	}
	return b != ""
}

// BuiltIn reports a tracker the engine hosts or has an integration of its own for.
func (b WorkBackend) BuiltIn() bool {
	switch b {
	case WorkWorklet, WorkJira, WorkGitHub, WorkGitLab:
		return true
	}
	return false
}

// MaxAppItemBytes is the most that a connected app's item's id, key and project each
// take as JSON writes them, since nothing else bounds what an app calls them. An item
// at it fits every record that holds one: a meet has the least room
// (coord.MaxMeetWorkItemBytes).
const MaxAppItemBytes = 200

// WorkItem names the one work item a turn is charged to, on the wire as
// `work_item{backend, id, key, project}`.
//
// THE ID IS THE IDENTITY and the key is the label. A key is what a person reads
// ("ENG-412") and what a project rename or a move changes; the id is what every
// join, every dedupe and every "is this the same item" compare uses, because it
// is the one of the four that survives both.
type WorkItem struct {
	// Backend is the tracker the item lives in.
	Backend WorkBackend `json:"backend"`
	// ID is the item's identity inside that tracker: the value it never
	// hands to another item and does not change when the item is renamed
	// or moved: a Worklet task id, a Jira issue id, the id a connected app's
	// module names, and on a code host the repository's or project's numeric
	// id joined to the item's number: `<repository id>#<number>` on GitHub,
	// `<project id>!<iid>` for a GitLab merge request and `<project id>#<iid>`
	// for an issue. NOT the code host's own global id, because GitHub gives a
	// pull request two of those — an issue comment carries the issue face's and
	// a review the pull request's — so one pull request would be two items.
	// Never a bare number either, which is only unique inside one repository
	// and would make two different items one [WorkItem.Ref].
	ID string `json:"id"`
	// Key is the human label the tracker shows — "ENG-412", "acme/api#88" —
	// as it read when the turn named the item. A connected app's follows the
	// connection's name, `desk/ENG-412`: most readers say a key without its
	// tracker, and the app may have one that Worklet has too.
	Key string `json:"key"`
	// Project is the container the item was in when the turn named it: a
	// Worklet project key, a Jira project, a repository path.
	Project string `json:"project"`
}

// Ref is the item's identity across every backend, `<backend>:<id>`.
//
// BACKEND-QUALIFIED because an id alone is not unique: a Worklet task id and a
// Jira issue id are drawn from different spaces, and nothing stops two of them
// being the same string. Everything that has to decide whether two turns were
// on the same item — a set of what a turn wrote, a per-item rollup — compares
// this, never the bare id and never the key.
func (w WorkItem) Ref() string { return string(w.Backend) + ":" + w.ID }

// WorkItemBasis is WHY a turn is charged to its work item, on the wire as
// `work_item_basis`. Each value is a rule, in the order the engine tries them.
//
// Carried beside the item rather than left implicit because the rules differ
// in how much they prove: a trigger that names an item is the item by
// construction, while a sole write is an inference from what the turn did. A
// reader weighing a per-item figure needs to know which kind of claim it is
// adding up.
type WorkItemBasis string

// The rules that can charge a turn to an item.
const (
	// BasisTrigger: the event that woke the turn names the item — a
	// tracker assignment, a comment, a pickup, a vendor issue's webhook, a
	// follow-up its seat scheduled while on one.
	BasisTrigger WorkItemBasis = "trigger"

	// BasisCalledBy: the turn hears a meet's message, and inherits the item
	// the meet is about, the CALLING turn's. Work in a meet on a task is work
	// on it.
	BasisCalledBy WorkItemBasis = "called_by"

	// BasisResume: the turn re-enters a parked run, which recorded the item
	// it was on when it parked.
	BasisResume WorkItemBasis = "resume"

	// BasisSoleWrite: nothing at dispatch named an item, and the turn wrote
	// to exactly one. Resolved at completion only, because only then is
	// "exactly one" a fact rather than a guess.
	BasisSoleWrite WorkItemBasis = "sole_write"
)

// Valid reports whether this build knows b.
func (b WorkItemBasis) Valid() bool {
	switch b {
	case BasisTrigger, BasisCalledBy, BasisResume, BasisSoleWrite:
		return true
	}
	return false
}
