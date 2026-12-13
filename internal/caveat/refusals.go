package caveat

import (
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/words"
)

// THE REFUSAL CATALOG: the person's words for the refusals a person meets most
// often on the dashboard, answering a decision, filing or editing a work item,
// publishing an artifact an assistant drafted, writing its data past a limit
// on what the data may hold, and merging a change Gitlet refuses for a
// reason the change page's controls cannot say in words of their own. Every
// other refusal is answered with its code's own sentence until it has a
// phrasing here (ADR-0060 names the rest). Each names only what a person
// sees: a handle as `@handle`, a question, an option, a title.

// TitleMissing is a work item filed with no title.
func TitleMissing() Refusal {
	return Refusal{person: "A work item needs a title. Add one, then try again."}
}

// TitleTooLong is a work item's title over the most a title holds.
func TitleTooLong() Refusal {
	return Refusal{person: "The title is too long. Shorten it, and put the " +
		"detail in the description."}
}

// DescriptionTooLong is a work item's description over the most it holds.
func DescriptionTooLong() Refusal {
	return Refusal{person: "The description is too long. Shorten it, or put " +
		"the long form on a page and link to it."}
}

// CommentTooLong is a comment over the most a comment holds.
func CommentTooLong() Refusal {
	return Refusal{person: "The comment is too long. Shorten it, or put the " +
		"long form on a page and link to it."}
}

// NotAQuestion is an answer to a comment that asked nobody anything.
func NotAQuestion() Refusal {
	return Refusal{person: "That comment does not ask anything, so there is " +
		"nothing to answer."}
}

// DeferralOutOfRange is a "not yet" whose date is under an hour or over 90
// days ahead.
func DeferralOutOfRange() Refusal {
	return Refusal{person: "Pick a time to check back between an hour and 90 days from now."}
}

// DeferredTooOften is a "not yet" to a question after n in a row.
func DeferredTooOften(n int) Refusal {
	return Refusal{person: fmt.Sprintf("This was put off %d times in a row. Answer it, "+
		"or move the item.", n)}
}

// QuestionRemoved is an answer to a question that was removed.
func QuestionRemoved() Refusal {
	return Refusal{person: "That question was removed, so it can no longer " +
		"be answered."}
}

// AskedSomebodyElse is an answer to a question that was asked of handle, by
// somebody else.
func AskedSomebodyElse(handle string) Refusal {
	return Refusal{person: fmt.Sprintf("This question was asked of @%s, so "+
		"only they can answer it.", handle)}
}

// AnsweredAlready is an answer to an executor's question that another answer
// was recorded against first, by handle. No time: the person's screen says
// when, on their own clock, off the run's record.
func AnsweredAlready(handle string) Refusal {
	if handle == "" {
		return Refusal{person: "This question was already answered, so your answer " +
			"was not used."}
	}
	return Refusal{person: fmt.Sprintf("This question was already answered by @%s, "+
		"so your answer was not used.", handle)}
}

// RefusedReplyFirst is an answer to an executor's question that a reply too
// large for the executor to take reached first, from handle: the reply was
// refused, the executor is resumed told it did not reach it, and it asks again
// if it still needs an answer (ADR-0114). Never told as an answer the executor
// carries on with, which it did not get, nor as a telling already made, which
// is owed until a resumed turn makes it. No time, for [AnsweredAlready]'s
// reason.
func RefusedReplyFirst(handle string) Refusal {
	if handle == "" {
		return Refusal{person: "A reply in the conversation reached this question first and was too " +
			"long for the executor to take, so it was refused, and the executor is resumed told it did " +
			"not reach it. Your answer was not used either; if the executor still needs an answer, it " +
			"asks again."}
	}
	return Refusal{person: fmt.Sprintf("A reply from @%s reached this question first and was too long "+
		"for the executor to take, so it was refused, and the executor is resumed told it did not reach "+
		"it. Your answer was not used either; if the executor still needs an answer, it asks again.",
		handle)}
}

// HeldCallAnswer is a reply or a choice given to an executor that is waiting
// for a call to be approved, which only the call's own answers settle.
func HeldCallAnswer() Refusal {
	return Refusal{person: "This request waits for approval and is answered with Allow once or " +
		"Deny, not with a reply, so nothing was answered."}
}

// QuestionChanged is an answer to an executor's question given against a
// question the run no longer asks: it moved on to another since the person
// read it, which is the one they need to see before they answer.
func QuestionChanged() Refusal {
	return Refusal{person: "The question changed since you read it, so your answer " +
		"was not sent. Reload to see the question it asks now."}
}

// NoQuestionForChoice is a choice made where no open question is addressed to
// the person making it.
func NoQuestionForChoice() Refusal {
	return Refusal{person: "There is no open question for you here, so a " +
		"choice cannot be recorded. Answer in a comment instead."}
}

// QuestionHasNoOptions is a choice made on a question that offers none.
func QuestionHasNoOptions() Refusal {
	return Refusal{person: "This question offers no options to choose from. " +
		"Answer it in words instead."}
}

// NotAnOption is a choice that is not one of the decision's options.
func NotAnOption() Refusal {
	return Refusal{person: "That choice is not one of this decision's " +
		"options. Pick one of the options shown, or answer in words."}
}

// ArtifactBreaksPolicy is a version of an artifact this company's artifact
// policy refuses.
func ArtifactBreaksPolicy() Refusal {
	return Refusal{person: "This version breaks the company's artifact rules, " +
		"so it was not published. Ask for a version that follows them."}
}

// ArtifactQuotaReached is a publish past the company's artifact storage limit.
func ArtifactQuotaReached() Refusal {
	return Refusal{person: "The company's artifact storage is full, so this " +
		"was not published. Remove artifacts nobody needs, or ask an admin to " +
		"raise the limit."}
}

// DatastoreQuotaReached is a write to an artifact's data, or a change to the
// collections it keeps, past a limit on what that data may hold: the
// company's storage settings, a collection's own row caps, or the engine's
// caps on one store's collections and documents. ONE PHRASING FOR EVERY ONE
// OF THEM, and true of each, because the refusal names which only in the
// datastore's reason, which is written for a model and never parsed for a
// person's words.
func DatastoreQuotaReached() Refusal {
	return Refusal{person: "This artifact's data has reached a limit on what " +
		"it can hold, so nothing was saved. Remove what is no longer needed, " +
		"or ask whoever sets the limit to raise it."}
}

// GateCondition is one condition of a merge gate that a change does not meet
// yet, as Gitlet judged it: its kind, by the host's own name for it
// (internal/gitlet's PreconditionKind), and the handles of whoever it waits on.
//
// THE WORDS ARE THIS CATALOG'S: a kind is a value off the host's closed set,
// said here as what the change still waits for, and a kind this build does
// not know is said as another condition of its target's gate, so no text a
// caller hands over becomes a person's words. A handle is said as `@handle`,
// as every handle in this catalog is.
type GateCondition struct {
	Kind    string
	WaitsOn []string
}

// gateWaitsFor is what a change still waits for while each condition of its
// merge gate is unmet, keyed by Gitlet's name for the condition: the
// checklist the change's page draws, said as what is missing.
// builtin.TestEveryGateConditionHasAPersonsWords holds it to the host's set.
var gateWaitsFor = map[string]string{
	"draft":           "its owner to mark it ready for review",
	"facts":           "its measure against its target",
	"approval":        "an approval of its latest revision",
	"human_approval":  "a person's approval for the paths its target keeps for people",
	"owners_approval": "an approval for every path owner it touches",
	"blocker":         "its standing blockers to be cleared",
	"check":           "its required checks to pass on its latest commit",
	"mergeable":       "a clean merge into its target",
	"merge_authority": "somebody who may merge into its target",
	"queue":           "its target's queue to land it",
}

// gateWaitsForUnknown is a condition of a kind this build does not know, which
// Gitlet judges in a newer build.
const gateWaitsForUnknown = "another condition its target's gate sets"

// MergeGateUnmet is a merge, or a place in its target's queue, refused because
// the change does not meet its target's merge gate yet: what it still waits
// for, each condition once, and whoever can move it forward, each once. The
// change's page names every condition with where it stands; these words say
// what stopped this press, which a page read before the gate moved may not.
func MergeGateUnmet(unmet []GateCondition) Refusal {
	const lead = "It does not meet its target's merge gate yet, so nothing was merged or queued."
	var needs, who []words.Said
	for _, c := range unmet {
		need, known := gateWaitsFor[c.Kind]
		if !known {
			need = gateWaitsForUnknown
		}
		if !slices.Contains(needs, words.Said(need)) {
			needs = append(needs, words.Said(need))
		}
		for _, handle := range c.WaitsOn {
			if at := words.Said("@" + handle); handle != "" && !slices.Contains(who, at) {
				who = append(who, at)
			}
		}
	}
	if len(needs) == 0 {
		return Refusal{person: lead + " The change's page names what it still waits for."}
	}
	person := lead + " It still waits for " + words.And(needs) + "."
	if len(who) > 0 {
		person += " " + words.And(who) + " can move it forward."
	}
	return Refusal{person: person}
}

// MergeWouldDeleteAKeptBranch is a merge asked to delete its branch where that
// deletion is refused: it is the repository's default branch, a protection
// rule keeps the branch, or whoever merges may not delete it. ONE PHRASING FOR
// ALL THREE, and true of each, for
// [DatastoreQuotaReached]'s reason: which one it was Gitlet names only
// in its sentence for a model, which is never parsed for a person's words.
func MergeWouldDeleteAKeptBranch() Refusal {
	return Refusal{person: "Nothing was merged, because this merge would also delete its " +
		"branch, and that branch is kept, as the repository's default branch, by a protection " +
		"rule, or because you may not delete it. Merge it keeping its branch."}
}

// DefaultBranchKept is a deletion of a repository's default branch, which no
// push, write or merge makes: every clone checks it out. NO REMEDY beside it:
// the repository's own Settings tab is where its default branch changes, and
// the words say so.
func DefaultBranchKept() Refusal {
	return Refusal{person: "This is the repository's default branch, which every clone checks " +
		"out, so it was not deleted. Make another branch the default in the repository's " +
		"settings first."}
}

// RepositoryFull is a merge whose commits would take its repository past the
// most the company lets a repository hold. NO REMEDY beside it, as
// [ArtifactQuotaReached] has none: no dashboard screen edits the company's code
// limits, so the words name who raises it.
func RepositoryFull() Refusal {
	return Refusal{person: "Merging it would take its repository past the most a repository " +
		"may hold, so nothing was merged. Ask an admin to raise the limit."}
}

// MergeAskedForSomebodyWhoMayNot is a merge, or a place in its target's queue,
// asked on behalf of somebody who may not make it: a seat's work for whoever
// started its turn, who may not change the company's code, read the
// repository or merge into the target.
func MergeAskedForSomebodyWhoMayNot() Refusal {
	return Refusal{person: "This merge was asked for somebody who may not make it, so nothing " +
		"was merged or queued. Somebody who may merge into its target can."}
}

// QueueEntryNotYours is a change taken off its target's queue by somebody who
// may not: whoever queued it, the change's owner, somebody who maintains its
// repository or a person takes it out, and nobody else.
func QueueEntryNotYours() Refusal {
	return Refusal{person: "Only whoever queued it, the change's owner, somebody who " +
		"maintains its repository or a person may take it off the queue, so it is still queued."}
}

// ReviewOfYourOwnChange is a review of a change by one of its authors: an
// author's review of their own change counts for nothing, so none is taken,
// and somebody else reviews it. NO REMEDY: the change page asks a reviewer
// from the same bar, and the words say to.
func ReviewOfYourOwnChange() Refusal {
	return Refusal{person: "You wrote this change, so your review would not count and none was " +
		"taken. Ask somebody else to review it."}
}

// ArtifactTrashed is a change to an artifact that is in the trash.
func ArtifactTrashed() Refusal {
	return Refusal{person: "This artifact is in the trash. Restore it first, " +
		"then try again."}
}

// MembersChanged is a room's membership stated against members that changed
// before the change landed: somebody added, removed or moved a member while
// the person was looking, so the whole set they would have written is not
// written over it.
func MembersChanged() Refusal {
	return Refusal{person: "The members of this room changed while you were " +
		"looking, so nothing was changed. Check the members again, then make " +
		"the change."}
}

// ValueInWrongForm is a change refused before it was made because the request
// sent a value in a form it does not take (ADR-0059's misread). WHO READS IT is
// mostly a person who approved an assistant's action, on the act route or the
// work API: the request was malformed, not their choice, so resending it gets
// the same answer, and what they can do is have it sent again correctly or
// make the change themselves.
func ValueInWrongForm() Refusal {
	return Refusal{person: "The request sent a value in a form this change " +
		"does not take, so nothing was changed. Ask Crewlet to send it " +
		"again, or make the change yourself."}
}

// TokenBudgetSpent is a call a token budget refused before anything was spent,
// carrying where the ceiling that refused it is changed. NEVER "WAIT" ALONE:
// the window turning over is one way back, and a raised ceiling is the other,
// which is the one the remedy beside these words opens.
func TokenBudgetSpent(where Remedy) Refusal {
	const back = " It comes back when the window resets, or as soon as the " +
		"ceiling is raised."
	if !where.valid() {
		where = CompanyTokenBudget()
	}
	var whose string
	switch where.Setting {
	case SettingSeatTokenBudget:
		whose = "@" + where.Seat + "'s token budget"
	case SettingAssistantTokenBudget:
		whose = "Your own Ask Crewlet budget"
	default:
		whose = "The company's token budget"
	}
	return Refusal{person: whose + " for this window is spent, so nothing was " +
		"sent." + back, remedy: where}
}

// ModelAtLimit is a question no model was asked, because the model that
// answers it has reached a usage limit it reported, carrying the company's
// models as where it is given a fallback or its plan changed (ADR-0064). NO
// TIME, for [AnsweredAlready]'s reason: an instant in these words is on no
// reader's clock, and when the model is tried again rides beside them as the
// answer's Retry-After, for a screen to say on its own. And NEVER "WAIT"
// ALONE, for [TokenBudgetSpent]'s.
func ModelAtLimit() Refusal {
	return Refusal{person: "The model that answers questions has reached its " +
		"usage limit, so this wasn't answered and nothing was spent. It answers " +
		"again once the limit lifts, or sooner if the company's models change.",
		remedy: ModelProviders()}
}

// AtlasCredentialShaped is an atlas write whose key or value is shaped like a
// credential. THE VALUE IS NEVER REPEATED: the sentence says what was refused
// and what to record in its place.
func AtlasCredentialShaped() Refusal {
	return Refusal{person: "That looks like a credential, so nothing was recorded. The atlas keeps " +
		"no secrets. Record the name or the address it belongs to instead."}
}

// AtlasNotInItsForm is an atlas write whose key or value its kind's grammar
// does not take. why is the vocabulary's own words for the rule, which name
// the form and never a tool or an argument.
func AtlasNotInItsForm(why string) Refusal {
	return Refusal{person: fmt.Sprintf("Nothing was recorded, because the atlas takes it in one form "+
		"only (%s). Change it, then try again.", why)}
}

// AtlasDeclaredElsewhere is an atlas write on what the company's settings,
// Gitlet or the engine's own records declare. where names which, as a person
// reads it ("the company's settings").
func AtlasDeclaredElsewhere(where string) Refusal {
	return Refusal{person: fmt.Sprintf("That is declared by %s, and what they declare is changed "+
		"there, never in the atlas. Nothing was recorded.", where)}
}

// AtlasEntryExists is an add of an entry the atlas holds already. retired is
// one somebody retired, which is brought back rather than added again.
func AtlasEntryExists(retired bool) Refusal {
	if retired {
		return Refusal{person: "The atlas holds this entry already, retired. Restore it instead " +
			"of adding it again."}
	}
	return Refusal{person: "The atlas holds an entry with this kind and key already. Open it " +
		"and correct it there."}
}

// AtlasSourceUnread is an atlas write about an entry that a source the atlas
// could not read just now may describe. what names the source as a person
// reads it ("Gitlet's repositories").
func AtlasSourceUnread(what string) Refusal {
	return Refusal{person: fmt.Sprintf("The atlas could not read %s just now, and this change is "+
		"about something it describes, so nothing was recorded. Try again in a moment.", what)}
}

// AtlasChangedMeanwhile is an atlas write decided on an entry somebody
// changed since it was read.
func AtlasChangedMeanwhile() Refusal {
	return Refusal{person: "Somebody changed this entry while you were deciding, so nothing was " +
		"recorded. Look at it again, then decide."}
}

// ScheduleSwitchedOff is a run asked for now of a schedule somebody switched
// off: switching it off is the decision that it does not run, which a run by
// hand would overrule without changing.
func ScheduleSwitchedOff() Refusal {
	return Refusal{person: "This schedule is switched off, so it does not run, on its own " +
		"times or by hand, and nothing was run. Switch it on, then run it."}
}

// SchedulingSwitchedOff is a run asked for now on a company that switched its
// schedules off altogether.
func SchedulingSwitchedOff() Refusal {
	return Refusal{person: "Schedules are switched off for this company, so none runs, on " +
		"its own times or by hand, and nothing was run."}
}

// SchedulesWaitForAModel is a run asked for now on a company with no model,
// whose agents hold every piece of work until one is set up: a run sent now
// would start whenever that happened.
func SchedulesWaitForAModel() Refusal {
	return Refusal{person: "The company has no model set up yet, so no agent can do the " +
		"work and nothing was run. Add a model in Settings, then run it again."}
}

// ScheduleHasNobodyToRun is a run asked for now of a team's schedule no agent
// runs: one for its lead where no agent leads the team (toLead), or one for
// each member where no agent is a member.
func ScheduleHasNobodyToRun(toLead bool) Refusal {
	if toLead {
		return Refusal{person: "This schedule runs as its team's lead, and no agent leads " +
			"the team, so nothing was run."}
	}
	return Refusal{person: "This schedule runs for each agent in its team, and the team " +
		"has none, so nothing was run."}
}

// ScheduleSeatsPaused is a run asked for now every seat of which a person
// paused, by their handles. A paused seat starts no work, so nothing was sent.
func ScheduleSeatsPaused(handles []string) Refusal {
	if len(handles) == 1 {
		return Refusal{person: fmt.Sprintf("@%s is paused, so nothing was run. Resume it, "+
			"then run the schedule again.", handles[0])}
	}
	return Refusal{person: fmt.Sprintf("%s are paused, so nothing was run. Resume them, "+
		"then run the schedule again.", words.And(atHandles(handles)))}
}

// CompanyHeld is new work asked of a company whatever runs the engine holds
// (ADR-0205): a schedule run now, an answer. Nothing started and nothing was
// spent; nobody in the company lifts it.
func CompanyHeld() Refusal {
	return Refusal{person: "This company is on hold, so nothing new was started. Ask again " +
		"once the hold is lifted."}
}

// ScheduleSeatsNotReady is a run asked for now whose seats could not be
// readied to take it, by their handles. Nothing was claimed or sent, so the
// same run asked for again a moment later is the remedy.
func ScheduleSeatsNotReady(handles []string) Refusal {
	return Refusal{person: fmt.Sprintf("%s could not take the run just now, so nothing was "+
		"sent. Run the schedule again in a moment.", words.And(atHandles(handles)))}
}

// atHandles is each handle as a person reads it, `@handle`.
func atHandles(handles []string) []string {
	out := make([]string, len(handles))
	for i, h := range handles {
		out[i] = "@" + h
	}
	return out
}

// LabelsNotDeclared is a work item filed or edited with labels its project has
// not declared: project is the project's key, labels the ones it lacks,
// declared its own labels and near the ones closest to the first missing
// label, which a person may have meant. A label is declared on its project
// before work is filed under it, so a misspelling never becomes a label of its
// own.
func LabelsNotDeclared(project string, labels, declared, near []string) Refusal {
	missing := fmt.Sprintf("%s has no label %s", project, words.And(labels))
	if len(labels) > 1 {
		missing = fmt.Sprintf("%s has no labels %s", project, words.And(labels))
	}
	said := missing + ", so nothing was saved."
	if len(near) > 0 {
		said += fmt.Sprintf(" Did you mean %s?", words.Or(near))
	}
	if len(declared) == 0 {
		return Refusal{person: said + " The project has no labels yet. Save it without one."}
	}
	return Refusal{person: said + fmt.Sprintf(" Its labels are %s. Choose one of them.",
		words.And(declared))}
}

// LabelArchived is new work filed under a label its project archived: the
// work already under it keeps it, and no new work takes it.
func LabelArchived(project, label string) Refusal {
	return Refusal{person: fmt.Sprintf("The label %s is archived in %s, so no new work is "+
		"filed under it and nothing was saved. Choose another label.", words.And([]string{label}), project)}
}

// ViewUnnamed is a saved view with no name, which no tab could show.
func ViewUnnamed() Refusal {
	return Refusal{person: "A saved view needs a name to show on its tab. Name it, then " +
		"save it again."}
}

// ViewNameTooLong is a saved view whose name is longer than a tab holds.
func ViewNameTooLong() Refusal {
	return Refusal{person: "The view's name is too long for its tab. Shorten it, then save " +
		"it again."}
}

// ViewShapeUnknown is a saved view whose shape is none of shapes, the ways a
// view shows its work.
func ViewShapeUnknown(shapes []string) Refusal {
	return Refusal{person: fmt.Sprintf("A view shows its work as one of %s, so nothing was "+
		"saved. Choose one of them.", words.Or(shapes))}
}

// ViewPersonalDefault is a view only its owner sees, saved as its place's
// default tab, which is everybody's landing tab.
func ViewPersonalDefault() Refusal {
	return Refusal{person: "A view only you see cannot be everybody's default tab, so " +
		"nothing was saved. Share it to make it the default, or pin it to put it first " +
		"for you."}
}

// ViewFiltersTooLarge is a saved view carrying more filters, or longer ones,
// than a saved view holds.
func ViewFiltersTooLarge() Refusal {
	return Refusal{person: "This view has more filters than a saved view holds, so nothing " +
		"was saved. Remove some, then save it again."}
}

// ViewFilterUnreadable is a saved view one of whose filters could not be read,
// which would be a view nobody could open.
func ViewFilterUnreadable() Refusal {
	return Refusal{person: "One of this view's filters could not be read, so nothing was " +
		"saved. Change or remove it, then save it again."}
}
