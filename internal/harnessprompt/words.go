package harnessprompt

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/words"
)

// What the agent is told of what it may not go on with yet, as the answer of its own
// call: said of a step or a plan ([sayOfStep], [sayOfPlan]), or of a question of its own
// ([sayOfQuestions]).
const (
	endTurn = "END YOUR TURN NOW: stop working and do not call `" + toolname.SubmitWork + "`. "

	nextPrompt = "Their answer arrives as your next prompt."

	sayUnread = "This was not done: a person has to allow it first, and the engine could not read what to ask " +
		"them. Go on without it, and say in your report that it was left out."

	sayEnded = "This run is no longer running, so nobody can be asked here and this was not done. End your turn."
)

// sayings is what the agent is told of one kind of prompt: that it was put to a person,
// that it waits already, that another question does, and that nobody was asked.
type sayings struct{ put, waitsAlready, waitsOnAnother, notAsked string }

var (
	sayOfStep = sayings{
		put: "This was not done: a person has to allow it first, and is asked as this run ends. Commit and " +
			"push your work in progress, then " + endTurn + nextPrompt + "\n" +
			"Until then do not reach the same result another way. If you are a subagent, stop here and report this " +
			"to the agent that started you.",
		waitsAlready: "This was not done: it is waiting for a person's answer already. " + endTurn + nextPrompt,
		waitsOnAnother: "This was not done: a person has to allow it first, and this run is already waiting on an " +
			"answer to another question. One answer carries it on, so it asks one question at a time. " + endTurn +
			"Try this again once the run carries on.",
		notAsked: "This was not done: a person has to allow it first, and the question could not be recorded, so " +
			"nobody was asked. Try it again.",
	}
	sayOfPlan = sayings{
		put: "Your plan is recorded, and is put to a person as this run ends. " + endTurn +
			"Their answer arrives as your next prompt: carry the plan out only once they approve it.",
		waitsAlready: sayOfStep.waitsAlready, waitsOnAnother: sayOfStep.waitsOnAnother, notAsked: sayOfStep.notAsked,
	}
	sayOfQuestions = sayings{
		put: "What you asked is recorded, and is put to a person as this run ends. Commit and push your work in " +
			"progress, then " + endTurn + nextPrompt,
		waitsAlready: "This is waiting for a person's answer already. " + endTurn + nextPrompt,
		waitsOnAnother: "This was not asked: this run is already waiting on an answer to another question. " + endTurn +
			"If you still need to know, ask again once the run carries on.",
		notAsked: "This could not be recorded, so nobody was asked. Ask it again.",
	}
)

// said is what the agent is told of a prompt of kind.
func said(kind sandbox.PromptKind) sayings {
	switch kind {
	case sandbox.PromptPlan:
		return sayOfPlan
	case sandbox.PromptQuestions:
		return sayOfQuestions
	}
	return sayOfStep
}

// The bounds of what a person reads of a step.
const (
	// besideBytes is what a question's context holds, a little under its cap
	// ([sandbox.MaxAskContextBytes]) for what a mark in place of a secret adds.
	besideBytes = sandbox.MaxAskContextBytes - 1<<10

	// maxFields is how many fields a step is shown by. One with more is shown as the
	// JSON it was called with, where each still reads as a field.
	maxFields = 24

	// inlineBytes is the longest value shown on its field's own line.
	inlineBytes = 120
)

// word is asked as a person is asked it: the question, what they read beside it, and
// the choice it is, evidence being what its run is about. refusal is what the agent is
// told instead of a plan or a question nobody can be shown.
func (a Asker) word(asked sandbox.PromptAsked, evidence []decision.Evidence) (ask sandbox.Ask, refusal string) {
	switch asked.Kind {
	case sandbox.PromptQuestions:
		return wordQuestions(asked, evidence)
	case sandbox.PromptPlan:
		ask.Question, ask.Context, refusal = a.wordPlan(asked)
	default:
		ask.Question, ask.Context = a.wordStep(asked)
	}
	ask.Decision = sandbox.PromptDecision(asked.Kind, ask.Question, evidence)
	return ask, refusal
}

// wordStep is a step as a person is asked to allow it: what it does in the question,
// and the whole of it beside.
func (a Asker) wordStep(asked sandbox.PromptAsked) (question, beside string) {
	var phrasings []string
	if on := redact.Secrets(strings.TrimSpace(asked.On)); asked.Act != "" && inline(on) {
		phrasings = append(phrasings, fmt.Sprintf("May %s %s `%s`?", a.Seat, asked.Act, on))
	}
	if inline(asked.Tool) {
		phrasings = append(phrasings, fmt.Sprintf("May %s use `%s`?", a.Seat, asked.Tool))
	}
	question = decision.FittingQuestion(append(phrasings, fmt.Sprintf("May %s take the step below?", a.Seat),
		"May this agent take the step below?")...)
	return question, a.besideStep(asked)
}

// wordPlan is a plan as a person is asked to approve it: the plan itself beside the
// question, so nothing stands between them and what they approve.
func (a Asker) wordPlan(asked sandbox.PromptAsked) (question, beside, refusal string) {
	plan := strings.TrimSpace(asked.Plan)
	switch {
	case plan == "":
		return "", "", fmt.Sprintf("Your plan is empty, so nobody was asked to approve it. Write it to its file, "+
			"then call `%s` again.", asked.Tool)
	case len(plan) > besideBytes:
		return "", "", fmt.Sprintf("Your plan is %s and a person is shown at most %s, so nobody was asked to approve "+
			"it. Shorten it in its file, then call `%s` again.", textcut.Size(len(plan)), textcut.Size(besideBytes),
			asked.Tool)
	}
	var phrasings []string
	if title := planTitle(plan); title != "" {
		phrasings = append(phrasings, fmt.Sprintf("May %s carry out this plan: %s?", a.Seat, title))
	}
	return decision.FittingQuestion(append(phrasings, fmt.Sprintf("May %s carry out this plan?", a.Seat),
		"May this agent carry out this plan?")...), plan, ""
}

// planTitle is the words of plan's first heading, "" for one that opens with none.
func planTitle(plan string) string {
	first, _, _ := strings.Cut(plan, "\n")
	title, heading := strings.CutPrefix(first, "#")
	if !heading {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(strings.TrimLeft(title, "#")), "?.:!")
}

// inline reports whether text can stand in a line of prose as code: one line, and no
// backtick to close it early.
func inline(text string) bool {
	return text != "" && !strings.ContainsAny(text, "`\r\n")
}

// besideStep is what a person reads of a step: why it waits, and what its tool was
// called with, field by field. REDACTED BEFORE IT IS CUT, since a secret with its
// middle left out is one no pattern knows.
func (a Asker) besideStep(asked sandbox.PromptAsked) string {
	var b strings.Builder
	fmt.Fprintf(&b, "This step is one a person allows first, so it has not been taken: %s's run waits for this "+
		"answer.", a.Seat)
	if inline(asked.Tool) {
		fmt.Fprintf(&b, "\n\n**Tool:** `%s`", asked.Tool)
	}
	fields, ok := fieldsOf(asked.Input)
	if !ok || len(fields) > maxFields {
		fields = []field{{name: "Input", value: string(asked.Input)}}
	}
	sizes, room := make([]int, len(fields)), besideBytes-b.Len()
	for i := range fields {
		fields[i].value = redact.Secrets(fields[i].value)
		fields[i].name = words.Inert(textcut.Within(fields[i].name, inlineBytes))
		sizes[i] = len(fields[i].value)
		room -= len(fields[i].name) + fieldMarks
	}
	for i, share := range shares(sizes, max(room, 0)) {
		f := fields[i]
		if inline(f.value) && len(f.value) <= min(share, inlineBytes) {
			fmt.Fprintf(&b, "\n\n**%s:** `%s`", f.name, f.value)
			continue
		}
		fmt.Fprintf(&b, "\n\n**%s**\n\n%s", f.name, words.CodeBlock(textcut.Middle(f.value, share, "")))
	}
	// THE LAST WORD ON ITS LENGTH, for a value of backticks alone, whose fence is
	// longer than it is.
	return textcut.Within(b.String(), besideBytes)
}

// fieldMarks is the most a field's own marks add to its name and value: its
// emphasis, a fence of the usual length and the note of what was left out.
const fieldMarks = 80

// field is one field of a step's input, its value as a person reads it.
type field struct{ name, value string }

// fieldsOf is input, a JSON object, a field at a time in the order it was written: a
// text as it is, anything else as JSON. False where it is no object.
func fieldsOf(input json.RawMessage) ([]field, bool) {
	dec := json.NewDecoder(bytes.NewReader(input))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil, false
	}
	var out []field
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return nil, false
		}
		var written json.RawMessage
		if err = dec.Decode(&written); err != nil {
			return nil, false
		}
		f := field{name: fmt.Sprint(name), value: string(written)}
		var text string
		if json.Unmarshal(written, &text) == nil && string(written) != "null" {
			f.value = text
		}
		out = append(out, f)
	}
	return out, true
}

// shares divides room among values of sizes: each whole while an even part of what is
// left holds it, the shortest first, so only the long ones are cut.
func shares(sizes []int, room int) []int {
	order := make([]int, len(sizes))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int { return cmp.Compare(sizes[i], sizes[j]) })
	out := make([]int, len(sizes))
	for n, i := range order {
		out[i] = min(sizes[i], room/(len(order)-n))
		room -= out[i]
	}
	return out
}
