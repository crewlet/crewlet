package prompts

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/words"
)

// THE INTAKE (ADR-0169): a seat set to `sandbox.concurrency: auto` that is
// working is asked, before new work starts beside its runs, whether it takes it
// on now and whether it is part of what one of them is doing, and of a
// colleague's call, whether it joins the meet, and in which run. The question
// gives what each way costs and the facts, and neither a threshold nor a
// default: what is worth starting, and what is one job, is the seat's to reason
// out.

// IntakeTool is the one call an intake submits its decision by.
const IntakeTool = "decide_intake"

// IntakeRunName is the decision that gives the new work, or a meet's call, to the
// run shown under that name ([IntakeRun.Name]), i counted from zero.
func IntakeRunName(i int) string { return "run_" + strconv.Itoa(i+1) }

// What a contract says of each decision, a line each ([Intake.Contract]).
const (
	intakeCall = "Call " + IntakeTool + " once, with a decision and a reason of one plain sentence:\n"

	workNow         = "- now: the new work starts as a run of its own, beside what is running.\n"
	workFinishFirst = "- finish_first: the new work waits, so the seat finishes what it is working on.\n"
	workSaveUsage   = "- save_usage: the new work waits, so what is left of the seat's usage goes to what " +
		"is running.\n"

	meetNow         = "- now: the seat joins the meet, in a run of its own, beside what is running.\n"
	meetFinishFirst = "- finish_first: the seat stays out, so it finishes what it is working on.\n"
	meetSaveUsage   = "- save_usage: the seat stays out, so what is left of its usage goes to what is " +
		"running.\n"
)

// Intake is what a working seat weighs: new work, or a meet's call.
type Intake struct {
	// Seat is the seat's handle, and AtOnce how many runs it may hold at once, 0
	// where no number limits them.
	Seat   string
	AtOnce int

	// Meet is the call, nil where new work is weighed.
	Meet *IntakeMeet

	// New is the new work, oldest first, and Earlier how many more messages of
	// it came before the first shown.
	New     []IntakeWork
	Earlier int

	// Due says the new work has waited as long as it may ([Engine.weighIntake] in
	// internal/engine), so no decision puts it off again.
	Due bool

	// Runs is what the seat is working on.
	Runs []IntakeRun

	// Budgets is every capped token window of the seat and of the company,
	// BudgetsUnread that their counters could not be read, and Plans the limits
	// of the model plans the seat's runs sign in with, in the order they are
	// taken.
	Budgets       []IntakeBudget
	BudgetsUnread bool
	Plans         []IntakePlan
}

// Contract is the whole contract in is decided under: what each decision it takes
// comes to, and what each costs. It names the decisions internal/engine offers
// with in and no other, held equal by a test there.
func (in Intake) Contract() string {
	var named []words.Said
	for _, r := range in.Runs {
		if r.Name != "" {
			named = append(named, words.Said(r.Name))
		}
	}
	if in.Meet != nil {
		return callContract(named)
	}
	return newWorkContract(in.Due, named)
}

// newWorkContract is the contract of new work, which named, the runs it may be given
// to, and due, that it waits no longer, each change.
func newWorkContract(due bool, named []words.Said) string {
	said := "You decide for one seat of a company of AI agents what it does with a new piece of work. The seat " +
		"is working already. Each piece of work runs as its own run, beside the others, and they share the " +
		"seat's usage: its token budgets, and the limits of the model plans its runs sign in with. "
	if due {
		said += "The new work has waited for runs that have ended since, and waits no longer. " + intakeCall +
			workNow
	} else {
		said += "The seat has room for another run, so nothing but your decision holds the new work back. " +
			intakeCall + workNow + workFinishFirst + workSaveUsage
	}
	if len(named) > 0 {
		said += "- " + words.Or(named) + ": the new work is part of what the run of that name below is doing. It " +
			"is handed to that run as it works, under the permissions that run has, and the run takes it in, or " +
			"hands it back to run on its own.\n"
	}
	if !due {
		said += "Work that waits is kept. You are asked about it again when one of the runs ends while another " +
			"still works, and it waits no longer once every run working now has ended.\n"
	}
	said += "\nWeigh what each way costs, from the facts you are given. "
	if !due {
		said += "Waiting costs whoever the new work is for the time the running work still takes. "
	}
	said += "Starting takes usage the running work needs too, and a run that a limit cuts off stays unfinished " +
		"until that limit turns over. "
	if len(named) > 0 {
		said += "Two runs on one job each learn it for themselves, and can undo each other's work. A run that is " +
			"on the job knows it already, and has that much more to do. "
	} else {
		said += "Two runs on the same thing can also undo each other's work. "
	}
	return said + "Reason as the seat that has to get all of this work done.\n\n" + provenance.StandingInstruction
}

// callContract is the contract of the same question of a meet's call. The
// decisions are one set, so what differs is what each comes to: a call is
// answered while its caller waits, and is not kept.
func callContract(named []words.Said) string {
	said := "You decide for one seat of a company of AI agents whether it joins a meet now. In a " +
		"meet, runs of several seats settle something live, message by message. A colleague's run calls the seat " +
		"to one, in the middle of its own work, and waits for your decision. The seat is working already. Going " +
		"by work items and conversations alone, none of its runs is on what the call is about. Joining in a run " +
		"of its own starts one for the meet, beside the others, and they share the seat's usage: its token " +
		"budgets, and the limits of the model plans its runs sign in with. The seat has room for another run, so " +
		"nothing but your decision keeps it out of the meet. " + intakeCall + meetNow + meetFinishFirst +
		meetSaveUsage
	if len(named) > 0 {
		said += "- " + words.Or(named) + ": what the call is about is part of what the run of that name below is " +
			"doing, and that run is called to the meet, in place of a new one.\n"
	}
	said += "A call is not kept for later. The caller is told at once which it was, and goes on without a seat " +
		"that stays out.\n\n" +
		"Weigh what each way costs, from the facts you are given. Staying out costs the caller an answer it could " +
		"have now: what it needs from the seat is then asked and answered in writing, and each round waits for the " +
		"seat to get to it. Joining takes usage the running work needs too, for as long as the meet lasts, and a " +
		"run that a limit cuts off stays unfinished until that limit turns over. "
	if len(named) > 0 {
		said += "A new run learns what the call is about for itself. A run that is on it knows it already, and " +
			"its own work waits each time the meet asks something of it. "
	}
	return said + "Reason as the seat that has to get all of this work done.\n\n" + provenance.StandingInstruction
}

// IntakeMeet is a colleague's call to a meet.
type IntakeMeet struct {
	// Caller is the seat that calls, Leads whether it leads this one, and
	// Needed whether it meets nobody unless this seat joins.
	Caller        string
	Leads, Needed bool
	// For is whom the calling run works for, and Item the work item it is
	// charged to, each "" for none.
	For, Item string
	// Summary is what the meet is for, in the words Label says are the caller's.
	Summary string `untrusted:"fence"`
	Label   provenance.Label
}

// IntakeWork is one message or task of the new work. Age is how long ago it
// was sent, in words, and Item the work item it is about, "" for none, named as
// [IntakeRun.Item] is.
type IntakeWork struct {
	Age, Item string

	// Message is the message it came as, its relation the writer's to the seat.
	Message *steer.Wake

	// Lead is the engine's line on work no message brought (a schedule's task,
	// an item ready for the seat, a review another seat's call waits on), and
	// Text the words under it, somebody's where Label says whose.
	Lead  string
	Text  string `untrusted:"fence"`
	Label *provenance.Label
}

// IntakeRun is one of the seat's working runs.
type IntakeRun struct {
	// Task is what its turn was asked, Age how long ago it started, in words,
	// For whom it works for, and Item the work item it is charged to, each ""
	// for none.
	Task           string `untrusted:"fence"`
	Age, For, Item string

	// Name is the decision that gives it the new work or the call
	// ([IntakeRunName]), "" where it cannot be given it, and HandedBack that it
	// handed a message of the new work's conversation back.
	Name       string
	HandedBack bool
}

// IntakeBudget is one capped token window: the seat's, or the whole company's.
type IntakeBudget struct {
	Company bool
	// Period is day, week or month, and Left how long until it turns over, in
	// words.
	Period, Left string
	Used, Limit  int
}

// IntakePlan is one model plan: the harness it signs in with, the models the
// seat runs on it, and its limits as that harness last reported them.
type IntakePlan struct {
	Harness string
	Models  []string
	Limits  []IntakeLimit
}

// IntakeLimit is one limit window of a plan. Window is session, weekly, model
// or unknown (internal/providers/llm's LimitWindow), Hours its length where the
// vendor names it, and Model the one model a model window is of. Left is how
// long until it turns over and Seen how long ago it was read, in words, each ""
// where nobody said.
type IntakeLimit struct {
	Window, Model string
	Hours         int
	Reached       bool
	Used          *float64
	Left, Seen    string
}

// BuildIntake is the user message for one intake under fence, minted for the
// call: the new work with who sent it, or the meet with who calls; what the
// seat is working on; and what is left of its usage. Every name is held to one
// line and neutralised, and every word somebody else wrote stands in its fence.
func BuildIntake(fence provenance.Boundary, in Intake) string {
	var b strings.Builder
	if in.Meet != nil {
		b.WriteString("## The meet\n" + intakeMeet(fence, *in.Meet) + "\n")
	} else {
		b.WriteString("## The new work\n")
	}
	if in.Earlier > 0 {
		b.WriteString(words.Count(in.Earlier, "earlier message", "earlier messages") +
			" of it came before what is shown here.\n")
	}
	for _, w := range in.New {
		b.WriteString(intakeWork(fence, w) + "\n")
	}
	b.WriteString("\n## What the seat is working on\n")
	working := plural(len(in.Runs), "works", "work") + " now.\n"
	if in.AtOnce > 0 {
		b.WriteString("It may hold " + words.Count(in.AtOnce, "run", "runs") + " at once, and " +
			strconv.Itoa(len(in.Runs)) + " of them " + working)
	} else {
		b.WriteString("No fixed number limits its runs, and " + strconv.Itoa(len(in.Runs)) + " of them " + working)
	}
	for _, r := range in.Runs {
		b.WriteString(intakeRun(fence, in.Seat, r) + "\n")
	}
	b.WriteString("\n## What is left of the seat's usage\n" + intakeUsage(fence, in))
	return b.String()
}

// intakeMeet is a meet's call: the engine's line on who calls, for whom and
// whether they need the seat, then what the meet is for in the caller's fence.
func intakeMeet(fence provenance.Boundary, m IntakeMeet) string {
	line := wakeName(fence, m.Caller, "A colleague") + ", an agent "
	if m.Leads {
		line += "who leads the seat"
	} else {
		line += "in the company"
	}
	line += ", calls the seat to a meet. Its run works for " + wakeName(fence, m.For, "nobody in particular")
	if m.Item != "" {
		line += ", on work item " + wakeName(fence, m.Item, "unnamed")
	}
	if m.Needed {
		line += ". It needs the seat: if the seat stays out, it meets nobody."
	} else {
		line += ". If the seat stays out, it meets whoever else joins."
	}
	return line + " What the meet is for, in its words:\n" + m.Label.Fence(fence, strings.TrimSpace(m.Summary))
}

// intakeWork is one message or task of the new work: the engine's line on it,
// then its words.
func intakeWork(fence provenance.Boundary, w IntakeWork) string {
	m, item := w.Message, ""
	if w.Item != "" {
		item = " It is about work item " + wakeName(fence, w.Item, "unnamed") + "."
	}
	if m == nil {
		line := provenance.Neutralise(fence, strings.TrimSpace(w.Lead))
		if line == "" {
			line = "Work of the seat's own:"
		}
		if w.Age != "" {
			line += " (sent " + w.Age + " ago)"
		}
		line += item
		switch text := strings.TrimSpace(w.Text); {
		case text == "":
			return line
		case w.Label != nil:
			return line + "\n" + w.Label.Fence(fence, text)
		default:
			return line + "\n" + provenance.Neutralise(fence, text)
		}
	}
	if m.Happened != nil {
		return intakeEvent(fence, *m, w.Age, item)
	}
	line := intakeWriter(fence, *m)
	if w.Age != "" {
		line += " It was sent " + w.Age + " ago."
	}
	if m.OwesAnswer {
		line += " It asks for an answer."
	} else {
		line += " It asks for no answer."
	}
	if m.Cut > 0 {
		line += " It runs " + strconv.Itoa(m.Cut) + " characters past what is shown here."
	}
	return line + item + wakeOn(*m, fence) + "\n" + m.Label.Fence(fence, m.Text)
}

// intakeEvent is m, an event ([steer.Wake.Happened]), as [eventMessage] tells a
// run of one: what happened and what it names in the engine's lines, who did it
// and how they stand to the seat, item, the engine's sentence on its work item, and
// only the words it carries in a fence.
func intakeEvent(fence provenance.Boundary, m steer.Wake, age, item string) string {
	said := eventLines(*m.Happened, fence, "not shown here")
	line := ""
	if somebodyDid(m) {
		line = "Done by " + intakeActor(fence, m) + ". "
	}
	if age != "" {
		line += "It was sent " + age + " ago. "
	}
	if m.OwesAnswer {
		line += "It asks for an answer or an act where it happened."
	} else {
		line += "It asks for no answer."
	}
	said = append(said, line+item)
	if m.Text != "" {
		said = append(said, eventText(m, fence))
	}
	return strings.Join(said, "\n")
}

// intakeWriter is the sentence on who wrote m, the engine's fact.
func intakeWriter(fence provenance.Boundary, m steer.Wake) string {
	switch m.Relation {
	case steer.RelationSelf:
		return "It is the seat's own record of something it did."
	case steer.RelationEngine:
		return "It is the engine's own record: nobody wrote it."
	}
	return "It is from " + intakeActor(fence, m) + "."
}

// intakeActor is who wrote m, or did what it tells of: what kind of actor they
// are and how they stand to the seat.
func intakeActor(fence provenance.Boundary, m steer.Wake) string {
	said := wakeActor(m, fence)
	switch m.Relation {
	case steer.RelationSelf, steer.RelationEngine:
		return said
	case steer.RelationOutside:
		return said + ", who is outside the company"
	}
	switch m.ByKind {
	case iam.ActorHuman:
		said += ", a person"
	case iam.ActorAgent:
		said += ", an agent"
	case iam.ActorOperator:
		said += ", a credential of the company"
	}
	if m.Relation == steer.RelationLead {
		return said + " who leads the seat"
	}
	return said + " in the company"
}

// intakeRun is one run the seat is working on, its task in the fence of what a
// seat's turn was asked.
func intakeRun(fence provenance.Boundary, seat string, r IntakeRun) string {
	line := "- A run"
	if r.Name != "" {
		line = "- " + r.Name + ", a run"
	}
	if r.Age != "" {
		line += " started " + r.Age + " ago"
	}
	line += ", for " + wakeName(fence, r.For, "nobody in particular")
	if r.Item != "" {
		line += ", on work item " + wakeName(fence, r.Item, "unnamed")
	}
	if r.HandedBack {
		line += ", which was handed a message of the new work's conversation and gave it back"
	}
	return line + ":\n" + provenance.ExecutorSession(seat).Fence(fence, strings.TrimSpace(r.Task))
}

// intakeUsage is what the engine last read of the seat's usage, or that nothing
// it can read limits it.
func intakeUsage(fence provenance.Boundary, in Intake) string {
	var lines []string
	if in.BudgetsUnread {
		lines = append(lines, "Its token budgets could not be read just now.")
	}
	if len(in.Budgets) > 0 {
		lines = append(lines, "Token budgets, without what the running runs have spent, which is counted as "+
			"each ends:")
	}
	for _, w := range in.Budgets {
		whose := "the seat's"
		if w.Company {
			whose = "the whole company's"
		}
		line := fmt.Sprintf("- %s %s: %d of %d tokens used", whose, w.Period, w.Used, w.Limit)
		if w.Left != "" {
			line += ", turns over in " + w.Left
		}
		lines = append(lines, line)
	}
	limited := false
	for _, p := range in.Plans {
		if len(p.Limits) == 0 {
			continue
		}
		if !limited {
			lines = append(lines, "Model plan limits, as each plan's harness last reported them:")
			limited = true
		}
		plan := wakeName(fence, p.Harness, "a harness")
		if len(p.Models) > 0 {
			named := make([]words.Said, 0, len(p.Models))
			for _, m := range p.Models {
				named = append(named, words.Said(wakeName(fence, m, "unnamed")))
			}
			plan += " (" + words.And(named) + ")"
		}
		for _, l := range p.Limits {
			lines = append(lines, "- "+plan+", "+intakeLimit(fence, l))
		}
	}
	if len(lines) == 0 {
		return "No token budget caps the seat or the company, and no plan its runs sign in with has reported a " +
			"limit.\n"
	}
	return strings.Join(lines, "\n") + "\n"
}

// intakeLimit is one plan window as the message says it.
func intakeLimit(fence provenance.Boundary, l IntakeLimit) string {
	window := "a limit it did not name"
	switch l.Window {
	case "session", "weekly":
		window = l.Window + " limit"
	case "model":
		window = "limit of " + wakeName(fence, l.Model, "one model") + " alone"
	}
	if l.Hours > 0 {
		window += " over " + words.Count(l.Hours, "hour", "hours")
	}
	switch {
	case l.Reached:
		window += ": reached, so it refuses runs"
	case l.Used != nil:
		window += ": " + strconv.Itoa(int(math.Round(*l.Used*100))) + "% used"
	default:
		window += ": not reached, how much is used unknown"
	}
	if l.Left != "" {
		window += ", turns over in " + l.Left
	}
	if l.Seen != "" {
		window += " (read " + l.Seen + " ago)"
	}
	return window
}
