package prompts

import (
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/toolname"
)

// RunAround is one run in flight around an executor's run, as `list_runs`
// answers it and a launch's brief lists it ([RunsAround], ADR-0176), or one session
// of a colleague's, running or ended, as `list_runs` answers those of a seat it is
// asked for. One of the caller's own seat, or for the caller's requester, is shown
// whole ([RunAround.Whole]); another seat's for another requester shows its stage,
// its item and whether it is in the caller's conversation alone, since its task's
// words carry its requester's data (ADR-0109).
type RunAround struct {
	// Turn is its turn id, which `wait_for_run` names.
	Turn string

	// Seat is its seat's handle, and OwnSeat whether that is the caller's.
	Seat    string
	OwnSeat bool

	// Stage is where it stands (internal/sandbox's RunStage), "" once it ended,
	// Started when its run was first launched, and Ended when it ended.
	Stage          string
	Started, Ended time.Time

	// Item is the work item it is charged to, "" for none, and ItemTitle its title,
	// of a colleague's session, or of an item under the same top-level one as the
	// caller's, where the caller may read the tracker.
	Item      string
	ItemTitle string `untrusted:"name"`

	// Relation is how a run of another seat bears on the caller's work
	// ([RunRelation]); "" for a run of the caller's own seat, and for a
	// colleague's that does not.
	Relation RunRelation

	// SameRequester says it works for whom the caller works for.
	SameRequester bool

	// ForKind is the kind of whom it works for (internal/executorkeep's
	// WorkedForKind) and For their name, of a run shown whole.
	ForKind string
	For     string `untrusted:"name"`

	// Conversation is the kind of its conversation (a chat surface, a
	// tracker, a schedule), never its key, and SameConversation whether it
	// is the caller's own.
	Conversation     string
	SameConversation bool

	// Branch is the branch it declared it pushes to, "" for none.
	Branch string `untrusted:"name"`

	// Title is the first line of what its turn was asked, in the words of
	// whom it works for, read under Label; "" for a run not shown whole, and for
	// one that holds an email, whoever asks: an email's wake opens with who wrote it.
	Title string `untrusted:"fence"`
	Label provenance.Label

	// TakesMessages says a meet's message reaches it now: its harness reads one
	// between its steps, or the message carries it on from what it waits for.
	TakesMessages bool
}

// Whole reports whether the caller is shown r's conversation, branch, start and
// title: A SEAT'S OWN WORK IS NEVER WITHHELD FROM IT, whoever asked for it, but for
// the title of a run that holds an email ([RunAround.Title]).
func (r RunAround) Whole() bool { return r.OwnSeat || r.SameRequester }

// RunRelation is how another seat's run bears on a run's work: the same work
// item, the same conversation, a work item the tracker links to the caller's,
// a record one of the two runs created or wrote that the other is on, each
// way named apart, or else another part of the same goal: a work item under the
// caller's top-level one.
type RunRelation string

const (
	// RelationSameItem is a run charged to the caller's work item.
	RelationSameItem RunRelation = "same_item"
	// RelationSameConversation is a run in the caller's conversation.
	RelationSameConversation RunRelation = "same_conversation"
	// RelationLinkedItem is a run on an item the tracker links to the caller's.
	RelationLinkedItem RunRelation = "linked_item"
	// RelationOnWhatYouWrote is a run on a work item, or in a conversation,
	// the caller's calls created or wrote: the ticket it filed.
	RelationOnWhatYouWrote RunRelation = "on_what_you_wrote"
	// RelationWroteWhatYouAreOn is a run whose calls created or wrote the
	// caller's work item or conversation: the run that filed its ticket.
	RelationWroteWhatYouAreOn RunRelation = "wrote_what_you_are_on"
	// RelationSameTopLevelItem is a run that is none of these, on an item under the
	// same top-level one as the caller's, or on that one: another part of its goal.
	RelationSameTopLevelItem RunRelation = "same_top_level_item"
)

// RunRelations is the closed set.
var RunRelations = []RunRelation{RelationSameItem, RelationSameConversation, RelationLinkedItem,
	RelationOnWhatYouWrote, RelationWroteWhatYouAreOn, RelationSameTopLevelItem}

// Valid reports whether r is one of [RunRelations].
func (r RunRelation) Valid() bool { return slices.Contains(RunRelations, r) }

// KeyRunsAround keys the section [RunsAround] adds to a launch's fresh brief.
const KeyRunsAround = "runs_around"

// runsAroundHeader opens [RunsAround]'s section.
const runsAroundHeader = "## Other runs in flight around this one"

// RunsMeet is what `call_meet` reaches from the launch [RunsAround] lists the
// runs around: Offered says the launch is offered it at all, Colleagues that its
// turn may call other seats with it, which a turn at the depth limit may not,
// though it still meets its own seat's runs.
type RunsMeet struct{ Offered, Colleagues bool }

// RunsAround is the section of a launch's brief listing the runs in flight
// around it, one line each in `list_runs`'s form, under b, with one line on
// when to use the tools, a meet with the runs meet reaches among them, and that
// one of the seat's own can take this run's work over: "" for none, so a run
// alone is told nothing.
func RunsAround(runs []RunAround, b provenance.Boundary, meet RunsMeet) string {
	if len(runs) == 0 {
		return ""
	}
	var w strings.Builder
	w.WriteString(runsAroundHeader + "\n")
	w.WriteString("Before you start, check whether one of these works on the same work item, branch or " +
		"conversation as you. `" + toolname.ListRuns + "` says where it stands, and `" + toolname.WaitForRun +
		"` parks you until it finishes, rather than duplicate or collide with its work.")
	if slices.ContainsFunc(runs, func(r RunAround) bool { return r.Relation == RelationSameTopLevelItem }) {
		w.WriteString(sameGoal)
	}
	w.WriteString(" Leave the others be.")
	w.WriteString(meetAround(runs, meet))
	if slices.ContainsFunc(runs, func(r RunAround) bool { return r.OwnSeat }) {
		w.WriteString(" A run of your own seat can take over what this run was asked: `" + toolname.SubmitWork +
			"` with `handed_over` gives it to that run and ends this one.")
	}
	if slices.ContainsFunc(runs, func(r RunAround) bool { return r.Whole() && !r.SameRequester }) {
		w.WriteString(" Your own seat's are shown whole, whoever asked for each: what to pass on to whom is yours " +
			"to judge.")
	}
	w.WriteString("\n")
	for _, r := range runs {
		w.WriteString("\n- " + RunLine(r, b))
	}
	return w.String()
}

// sameGoal is what a run is told of those on other work under its top-level item: why they
// are listed, and that whether to talk is its to judge.
const sameGoal = " One on another part of the same top-level work item works towards the same goal as you: " +
	"judge whether what you decide, change or find bears on its part, or its on yours, and work that out with " +
	"its seat."

// meetAboutTheirs is how a call says that a meet is about the run it names of another
// seat's, on other work than the caller's.
const meetAboutTheirs = "with its turn id where the meet is about its work rather than yours"

// meetAround is the sentence offering a meet with the runs around a launch that
// meet reaches, "" for none: another seat's by its handle, which joins it in the
// run it has on the caller's work, or in the one the call names ([meetAboutTheirs]),
// since most of these runs are only near that work, and the caller's own seat's by
// turn id in `runs`. A run that collides with a colleague's is told it can settle it
// with them live, not only wait for them (docs/concepts/meets.md).
func meetAround(runs []RunAround, meet RunsMeet) string {
	if !meet.Offered {
		return ""
	}
	own := slices.ContainsFunc(runs, func(r RunAround) bool { return r.OwnSeat })
	other := meet.Colleagues && slices.ContainsFunc(runs, func(r RunAround) bool { return !r.OwnSeat })
	var with string
	switch {
	case own && other:
		with = "its seat's handle, " + meetAboutTheirs + ", or its turn id in `runs` for your own seat's"
	case other:
		with = "its seat's handle, " + meetAboutTheirs
	case own:
		with = "its turn id in `runs`"
	default:
		return ""
	}
	return " To work something out with one, meet it live, neither of you ending your turn: `" +
		toolname.CallMeet + "` with " + with + "."
}

// RunLine is one run as [RunsAround] lists it, under b: its turn and seat,
// stage and item, whether it is in the caller's conversation, and for a run
// shown whole its conversation, branch and title, the title inside its fence,
// and whom it works for where that is not the caller's requester.
func RunLine(r RunAround, b provenance.Boundary) string {
	seat := "this seat"
	if !r.OwnSeat {
		seat = "seat " + wakeName(b, r.Seat, "unnamed")
	}
	parts := []string{"turn `" + wakeName(b, r.Turn, "unnamed") + "` (" + seat + ")"}
	switch {
	case r.SameRequester:
	case r.Whole():
		parts = append(parts, runFor(b, r))
	default:
		parts = append(parts, "a run for another requester")
	}
	parts = append(parts, strings.ReplaceAll(r.Stage, "_", " "))
	if said, ok := relationSaid[r.Relation]; ok {
		parts = append(parts, said)
	}
	if r.Item != "" {
		on := "on work item " + wakeName(b, r.Item, "unnamed")
		if r.ItemTitle != "" {
			on += " titled " + provenance.Quoted(b, r.ItemTitle, wakeNameMax)
		}
		parts = append(parts, on)
	}
	if !r.Whole() {
		if r.SameConversation {
			parts = append(parts, "in this conversation")
		}
		return strings.Join(parts, ", ")
	}
	if !r.Started.IsZero() {
		parts = append(parts, "started "+r.Started.UTC().Format(time.RFC3339))
	}
	switch {
	case r.SameConversation:
		parts = append(parts, "in this conversation")
	case r.Conversation != "":
		parts = append(parts, "in a "+wakeName(b, r.Conversation, "")+" conversation")
	}
	if branch := provenance.Place(b, r.Branch); branch != "" {
		parts = append(parts, "branch "+branch)
	}
	if !r.TakesMessages {
		parts = append(parts, "takes no message now")
	}
	line := strings.Join(parts, ", ")
	if r.Title != "" {
		line += ":\n" + r.Label.Fence(b, r.Title)
	}
	return line
}

// runFor is whom r works for, in the engine's words.
func runFor(b provenance.Boundary, r RunAround) string {
	switch r.ForKind {
	case "":
		return "a run for another requester"
	case "own":
		return "your seat's own work"
	case "outsider":
		return "a run for " + types.OutsiderSaid
	case "stranger":
		return "a run for somebody the company does not know"
	}
	return "a run for `" + wakeName(b, r.For, "unnamed") + "`"
}

// relationSaid is each relation as a run's line says it.
var relationSaid = map[RunRelation]string{
	RelationSameItem:          "on the same work item as yours",
	RelationSameConversation:  "in the same conversation as yours",
	RelationLinkedItem:        "on a work item linked to yours",
	RelationOnWhatYouWrote:    "on a work item or conversation you filed or wrote",
	RelationWroteWhatYouAreOn: "it filed or wrote the work item or conversation you are on",
	RelationSameTopLevelItem:  "on another part of the same top-level work item as yours",
}
