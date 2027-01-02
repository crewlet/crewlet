package livestate

import (
	"slices"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

// WHAT ONE READER MAY SEE OF A SEAT'S LIVE STATE: status vs body, declared once
// (ADR-0033). Status is everybody's: which seats exist, what each does, what it
// costs, which executors run. A seat's BODY (prompt, answers, tool calls and
// arguments, narration, the waking message, an executor's question) is its
// trail, reaching only whom `audit.seat.read` admits: an admin and the seat's
// lead. A live call is the trail as written, masked as the trail's questions
// are decided. A WORK ITEM is the tracker's: without Worklet a reader sees the
// seat works, never which item. Configuration is an admin's ([Reach.Config]).
// One mask serves every shape ([*LiveCall], [leanCall]) through [MaskCall],
// [MaskRow], [Overlay.For] and [ExecutorEntry.For]; TestEveryLiveFieldIsClassified
// fails on an unclassified wire field. It never writes through: a push shares
// one clone across audiences, so changes go on a COPY and a map is replaced.

// Reach is what one reader may see of one seat's live state.
type Reach struct {
	// Body is whether the reader may read the seat's trail: an admin, or
	// a principal `audit.seat.read` admits to the seat (its lead).
	Body bool

	// Emails is whether the reader may read the emails of the seat's agent
	// (`email.read`). The body of a turn that held any is what those emails say
	// and what was said of them, so it asks this beside Body; what the seat
	// does, and how it ended, asks neither.
	Emails bool

	// Tracker is whether the reader holds Worklet, which a work item
	// the seat is on belongs to.
	Tracker bool

	// Config is whether the reader may read the company's configuration (an
	// admin). Three live fields name `providers.llm` entries or vendor text: a
	// run's `provider_key` ([LiveCall.Invocations]), an executor's launch entry
	// ([ExecutorEntry.ProviderKey], not the chain's head after a fallback) and a
	// failure's text ([ErrorInfo.Detail]). A seat's lead reads its trail and is
	// still not an admin; others get a failure's kind and an executor's model.
	// It gates the LIVE BROADCAST only: a history read (maskHistory in
	// internal/api/queries) is held to `audit.seat.read`.
	Config bool

	// Record is the reader's own record ([iam.RecordOwner]) — the seat an
	// executor's parked question may be put to, which is read there by
	// the person it is put to whatever their reach to the seat that asked.
	Record string

	// Administrator is whether the reader administers the company, whom a
	// question may be put to beside the people it names.
	Administrator bool

	// OwnEmails is whether the words of an email are the reader's where a question puts them to Record: `email.read`
	// on what is their own, which a person is let through for and nothing that reads in a person's place is.
	OwnEmails bool
}

// Reads reports whether the reader is shown the words of a turn that holds held of its agent's emails: the seat's
// body is theirs, and where the turn holds any, those emails are too.
func (r Reach) Reads(held executorkeep.EmailHeld) bool { return r.Body && r.emails(held) }

// IsAsked reports whether the reader is shown a question put to handles, and to every administrator where
// administrators says so, whatever their reach to the seat that asks, where its run holds held of its agent's
// emails: whoever is asked could not answer what they were not shown.
func (r Reach) IsAsked(handles []string, administrators bool, held executorkeep.EmailHeld) bool {
	asked := slices.Contains(handles, r.Record) || administrators && r.Administrator
	return r.Record != "" && asked && (r.OwnEmails || held == executorkeep.EmailNone)
}

// emails reports whether the reader may read held, which nobody has to where a turn holds none.
func (r Reach) emails(held executorkeep.EmailHeld) bool {
	return r.Emails || held == executorkeep.EmailNone
}

// runningArguments is the key of a running tool call's arguments inside each
// entry of [LiveCall.RunningCalls]: what the tool was asked to do, which is
// the body.
const runningArguments = "arguments"

// invocationEntry is the key of a harness run's providers.llm entry inside each
// entry of [LiveCall.Invocations]: the company's configuration.
const invocationEntry = "provider_key"

// MaskCall is THE ONE MASK of a live call, whichever shape carries it: a
// [*LiveCall], the projection's own, or the [leanCall] an `agents` push carries
// once [LiveCall.Without] has left out what a tab holds. Nil and a typed nil
// answer nil; any other dynamic type is withheld whole (nil), which
// TestMaskRowHandlesEveryShape keeps unreachable.
//
// With r.Body, and r.Emails for a turn that holds emails, the call comes back as
// it was but for the tracker rule. Without it, a [withheldCall]: no body key, running calls without arguments, every
// body version zero (the rounds' kept) and `body_withheld`; a reader never
// sent the body must not be told of a newer version, or its tab would loop on
// `live_call`. Without r.Tracker it carries no work item. It never writes
// through to v.
func MaskCall(v any, r Reach) any {
	switch c := v.(type) {
	case nil:
		return nil
	case *LiveCall:
		if c == nil {
			return nil
		}
		return maskWhole(c, r)
	case leanCall:
		if c.LiveCall == nil {
			return nil
		}
		return maskLean(c, r)
	}
	return nil
}

// maskWhole masks the projection's own shape.
func maskWhole(c *LiveCall, r Reach) any {
	if r.Reads(c.Emails) && r.Tracker && r.Config {
		return c
	}
	dup := *c
	dup.Error = dup.Error.For(r)
	if !r.Tracker {
		dup.WorkItem = nil
	}
	if !r.Config {
		dup.Invocations = withoutEntries(dup.Invocations)
	}
	if r.Reads(c.Emails) {
		return &dup
	}
	// THE ROUNDS AND THE RUNS ARE STATUS and a whole call carries them
	// always, so the withheld one does too.
	return withhold(&dup, &dup.Rounds, &dup.Invocations)
}

// maskLean masks the shape an `agents` push carries. c is a copy already —
// [leanCall] travels by value — so its shadow pointers are kept as they were:
// the push decided which heavy fields to leave out, and a reader with the
// body is sent exactly those.
func maskLean(c leanCall, r Reach) any {
	if r.Reads(c.Emails) && r.Tracker && r.Config {
		return c
	}
	dup := *c.LiveCall
	dup.Error = dup.Error.For(r)
	if !r.Tracker {
		dup.WorkItem = nil
	}
	if !r.Config {
		dup.Invocations = withoutEntries(dup.Invocations)
		if c.Invocations != nil {
			runs := withoutEntries(*c.Invocations)
			c.Invocations = &runs
		}
	}
	if r.Reads(dup.Emails) {
		c.LiveCall = &dup
		return c
	}
	// THE ROUNDS AND THE RUNS AS THE PUSH CARRIED THEM: present only when
	// it carried them, since a tab holding them at the version the push
	// names keeps its copy.
	return withhold(&dup, c.Rounds, c.Invocations)
}

// withhold builds the call a reader without its body receives from dup, a copy
// of the call it may no longer share with anybody, and the rounds and the runs
// as the input carried them.
//
// THE BODY IS CLEARED ON THE COPY TOO, beside the shadows that keep it off
// the wire: the value is handed out as `any`, and a reader that asserted the
// embedded call back out of it must not find the transcript there either.
//
// EVERY RUNNING CALL IS A FRESH MAP: the list's entries are the projection's
// own, shared with every other variant of the broadcast, so the arguments are
// left out of a copy rather than deleted from the entry.
func withhold(dup *LiveCall, rounds, runs *[]any) withheldCall {
	dup.Trigger = nil
	dup.Prompt, dup.PromptMessages, dup.Response = "", nil, ""
	dup.ToolExecutions, dup.RoundNarration, dup.PartialRound = nil, nil, nil
	dup.CallsElided, dup.ElidedCalls = 0, nil
	if dup.RunningCalls != nil {
		calls := make([]any, 0, len(dup.RunningCalls))
		for _, entry := range dup.RunningCalls {
			call, ok := entry.(map[string]any)
			if !ok {
				// Nothing the projection keeps (see runningCalls), and
				// nothing that could be stripped of its arguments.
				continue
			}
			running := make(map[string]any, len(call))
			for k, v := range call {
				if k != runningArguments {
					running[k] = v
				}
			}
			calls = append(calls, running)
		}
		dup.RunningCalls = calls
	}
	dup.Versions = CallVersions{Rounds: dup.Versions.Rounds,
		Invocations: dup.Versions.Invocations}
	return withheldCall{LiveCall: dup, Rounds: rounds, Invocations: runs, BodyWithheld: true}
}

// withoutEntries is a harness run list without the entry each run was served by,
// as fresh maps: the list's entries are the projection's own, shared with
// every other variant of the broadcast. Nil stays nil.
func withoutEntries(runs []any) []any {
	if runs == nil {
		return nil
	}
	out := make([]any, 0, len(runs))
	for _, entry := range runs {
		run, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		fresh := make(map[string]any, len(run))
		for k, v := range run {
			if k != invocationEntry {
				fresh[k] = v
			}
		}
		out = append(out, fresh)
	}
	return out
}

// For is the failure as reader r receives it: without its own text unless
// they read the company's configuration, and of a turn that held emails they
// may not read no more than the engine said of it, as a copy. Nil answers nil.
func (e *ErrorInfo) For(r Reach) *ErrorInfo {
	if e == nil || r.Config && r.emails(e.Emails) || e.Detail == "" {
		return e
	}
	dup := *e
	dup.Detail = ""
	if r.Config {
		dup.Detail = types.ReasonLine(e.Detail)
	}
	return &dup
}

// withheldCall is a live call as a reader without its seat's body receives it.
//
// [leanCall]'s trick: each field here SHADOWS the embedded call's field of the
// same JSON name, encoding/json takes the shallower of the two, and a nil
// pointer under omitempty leaves the key out altogether. The body keys are
// LEFT OUT rather than sent empty, because an empty prompt is a value a tab
// would draw — and the call's own body fields keep no omitempty, so only a
// shadow can drop them.
type withheldCall struct {
	*LiveCall
	Trigger        *struct{} `json:"trigger,omitempty"`
	Prompt         *struct{} `json:"prompt,omitempty"`
	PromptMessages *struct{} `json:"prompt_messages,omitempty"`
	Response       *struct{} `json:"response,omitempty"`
	ToolExecutions *struct{} `json:"tool_executions,omitempty"`
	CallsElided    *struct{} `json:"calls_elided,omitempty"`
	ElidedCalls    *struct{} `json:"elided_calls,omitempty"`
	RoundNarration *struct{} `json:"round_narration,omitempty"`
	PartialRound   *struct{} `json:"partial_round,omitempty"`
	// Rounds and Invocations are carried as the input carried them — see
	// [MaskCall].
	Rounds      *[]any `json:"rounds,omitempty"`
	Invocations *[]any `json:"invocations,omitempty"`
	// BodyWithheld says the call was masked, so a reader draws "not shown
	// to you" rather than a call that said nothing.
	BodyWithheld bool `json:"body_withheld"`
}

// For is the overlay as reader r receives it: each call masked by [MaskCall]
// and each turn by the tracker rule.
//
// `any` AND NEVER *Overlay, because [Overlay.LiveCalls] holds *LiveCall and
// cannot hold a withheld call; the value is an [overlayView]. Nil answers nil.
func (o *Overlay) For(r Reach) any {
	if o == nil {
		return nil
	}
	view := overlayView{Overlay: *o, LiveCalls: MaskCalls(o.LiveCalls, r),
		Turns: maskTurns(o.Turns, r)}
	view.LastError = o.LastError.For(r)
	return view
}

// overlayView is an [Overlay] as one reader receives it: a copy of the
// overlay, with the two fields the mask changes shadowed.
//
// NEITHER SHADOW IS omitempty, because the overlay states both keys ALWAYS: an
// empty list is how a client merging the overlay learns the seat has no call
// or turn, and an omitted key would leave the ones it held.
type overlayView struct {
	Overlay
	LiveCalls []any      `json:"live_calls"`
	Turns     []LiveTurn `json:"turns"`
}

// MaskCalls is [MaskCall] over a seat's calls, in whichever list shape carries
// them: the projection's []*LiveCall, or the []any an `agents` push builds of
// [leanCall]s. Always a list, `[]` for none or for a shape it does not know.
func MaskCalls(v any, r Reach) []any {
	out := []any{}
	switch calls := v.(type) {
	case []*LiveCall:
		for _, c := range calls {
			if masked := MaskCall(c, r); masked != nil {
				out = append(out, masked)
			}
		}
	case []any:
		for _, c := range calls {
			if masked := MaskCall(c, r); masked != nil {
				out = append(out, masked)
			}
		}
	}
	return out
}

// maskTurns is the turns as reader r receives them: without their work items
// when they do not hold Worklet, as a copy, and `[]` for none.
func maskTurns(turns []LiveTurn, r Reach) []LiveTurn {
	out := make([]LiveTurn, len(turns))
	for i, t := range turns {
		if !r.Tracker {
			t.WorkItem = nil
		}
		out[i] = t
	}
	return out
}

// For is the executor as reader r receives it.
//
// WHAT THE RUN WAS ASKED (`task`) IS ITS SEAT'S BODY, and so is the question
// it parked on, the call it holds included, except to the people the question
// is put to, who are asked it whatever their reach to the seat that asked, and
// could not answer what they were not shown. A reader shown neither is told so (`body_withheld`).
// Of a run that holds emails the body is shown by the right to those too ([Reach.Emails]).
// The work item is the tracker's, and the entry the run was launched on the
// company's configuration, an admin's whatever else the reader may read (see
// the package's doc); the model it runs under stays everybody's.
func (e ExecutorEntry) For(r Reach) ExecutorEntry {
	out := e
	if !r.Tracker {
		out.WorkItem = nil
	}
	if !r.Config {
		out.ProviderKey = ""
	}
	if r.Reads(e.Emails) {
		return out
	}
	out.Task = ""
	out.BodyWithheld = true
	if !r.IsAsked(e.AudienceHandles, e.AudienceAdministrators, e.Emails) {
		out.Question, out.QuestionContext, out.Decision, out.Questions, out.HeldCall = "", "", nil, nil, nil
	}
	return out
}

// MaskRow masks one `agents` or `seats` row (a roster row with the live
// overlay merged onto it, [LiveState.MergeAgents], or an overlay row,
// [LiveState.OverlayRows], its call already a [leanCall] where a push left
// fields out) and returns a NEW map: each call through [MaskCall], each turn
// through the tracker rule, the failure through [ErrorInfo.For], every other
// key as it was.
func MaskRow(row map[string]any, r Reach) map[string]any {
	if row == nil {
		return nil
	}
	out := make(map[string]any, len(row))
	for k, v := range row {
		out[k] = v
	}
	if calls, ok := row["live_calls"]; ok {
		out["live_calls"] = MaskCalls(calls, r)
	}
	if turns, ok := row["turns"].([]LiveTurn); ok {
		out["turns"] = maskTurns(turns, r)
	}
	if failure, ok := row["last_error"].(*ErrorInfo); ok {
		out["last_error"] = failure.For(r)
	}
	return out
}
