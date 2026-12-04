package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/provenance"
)

// THE CHAT'S REACH OVER A PLAN IS THE PERSON'S TYPED WORDS AND WHAT REACHED
// THEM (ADR-0186): every move on a question no outside text reached, only the
// same plan's on one that was handed such text about a plan the person
// started, and none on a question a card or the plan offered, on one that
// read such text itself (a page the chip added included), or on a plan not
// started once outside text reached it. Mutation: drop any condition of
// [reachOf], and its case fails.
func TestTheChatsReachOverAPlanIsThePersonsWordsAndWhatReachedThem(t *testing.T) {
	t.Parallel()
	started := &wire.PlanCard{Mode: wire.PlanGuide}
	labelled := &wire.PlanCard{Mode: wire.PlanAuto, Taint: provenance.SourceAPIAnswer}
	for name, c := range map[string]struct {
		typed          bool
		read, labelled provenance.Source
		card           *wire.PlanCard
		want           moveReach
	}{
		"clean":                         {typed: true, card: &wire.PlanCard{}, want: reachAll},
		"a card's question":             {card: started, want: reachNone},
		"a page read itself":            {typed: true, read: provenance.SourceBrowserPage, card: started, want: reachNone},
		"no plan":                       {typed: true, want: reachNone},
		"history, started":              {typed: true, labelled: provenance.SourceAPIAnswer, card: started, want: reachSamePlan},
		"history, not started":          {typed: true, labelled: provenance.SourceAPIAnswer, card: &wire.PlanCard{}, want: reachNone},
		"a labelled plan, started":      {typed: true, card: labelled, want: reachSamePlan},
		"a labelled plan, not started":  {typed: true, card: &wire.PlanCard{Taint: provenance.SourceAPIAnswer}, want: reachNone},
		"history and a page read, too":  {typed: true, read: provenance.SourceAPIAnswer, labelled: provenance.SourceAPIAnswer, card: started, want: reachNone},
		"a card's question, no outside": {card: &wire.PlanCard{}, want: reachNone},
	} {
		if got := reachOf(c.typed, c.read, c.labelled, c.card); got != c.want {
			t.Errorf("%s: reach %d, want %d", name, got, c.want)
		}
	}
}

// THE SAME PLAN'S MOVES ARE HELD TO THE PLAN AS THE PERSON STARTED IT
// (ADR-0186): once outside text reached the conversation, only a resume, a
// check or a stop is the chat's, only on a plan with their choice recorded,
// a step that waits for their press is theirs to press, and while the plan's
// latest revision is not recorded with its hold, every step is, though the
// plan still stops. Mutation: widen the list, drop the started, the held or
// the recorded check, or hold a stop, and its case fails.
func TestTheSamePlansMovesAreHeldToThePlanThePersonStarted(t *testing.T) {
	t.Parallel()
	steps := []wire.PlanStep{{ID: "open", Title: "Open"}, {ID: "held", Title: "Held", AwaitsPress: true}}
	started := wire.PlanCard{Mode: wire.PlanAuto, Steps: steps}
	revised := wire.PlanCard{Mode: wire.PlanAuto, Steps: steps, Revision: 3}
	for name, c := range map[string]struct {
		move     PlanMove
		card     wire.PlanCard
		recorded int
		step     string
		want     string
	}{
		"resume, revision recorded":     {move: PlanResumeStep, card: revised, recorded: 3, step: "open"},
		"resume, revision not recorded": {move: PlanResumeStep, card: revised, recorded: 2, step: "open", want: "not recorded"},
		"check, revision not recorded":  {move: PlanCheckStep, card: revised, recorded: 2, step: "open", want: "not recorded"},
		"stop, revision not recorded":   {move: PlanStop, card: revised, recorded: 2},
		"resume":                        {move: PlanResumeStep, card: started, step: "open"},
		"check":                         {move: PlanCheckStep, card: started, step: "open"},
		"stop":                          {move: PlanStop, card: started},
		"stop, held step":               {move: PlanStop, card: started, step: "held"},
		"skip":                          {move: PlanSkipStep, card: started, step: "open", want: "their press on the card"},
		"mode":                          {move: PlanChooseMode, card: started, want: "their press on the card"},
		"reopen":                        {move: PlanReopenStep, card: started, step: "open", want: "their press on the card"},
		"not started":                   {move: PlanStop, card: wire.PlanCard{Steps: steps}, want: "have not started"},
		"resume, held":                  {move: PlanResumeStep, card: started, step: "held", want: "waits for their own press"},
		"check, held":                   {move: PlanCheckStep, card: started, step: "held", want: "waits for their own press"},
	} {
		err := samePlanRefusal(c.move, c.card, c.recorded, c.step, provenance.SourceBrowserPage)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused %v, want it made", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: answered %v, want refused with %q", name, err, c.want)
		}
	}
}

// rowOnly is a transcript store that answers one turn's row, for a check that
// reads nothing else.
type rowOnly struct {
	Transcripts
	row assistantdomain.Turn
}

func (r rowOnly) Turn(context.Context, uuid.UUID, uuid.UUID) (assistantdomain.Turn, error) {
	return r.row, nil
}

// A MOVE IS REFUSED ON THE ORIGIN THE TURN'S ROW RECORDS, NOT ON MEMORY ALONE
// (ADR-0186): a turn its row records as a plan step's run or the plan's own
// question never moves the plan, even where the turn's memory says the
// question is the person's typed words, and a question a card offered never
// does either, whatever the offer let through. Mutation: drop the row's
// re-read or the typed check from [surface.movedByPerson], and this fails.
func TestAMoveIsRefusedOnTheOriginTheTurnsRowRecords(t *testing.T) {
	t.Parallel()
	card := assistantdomain.Card{Card: wire.Card{Type: wire.CardPlan, Plan: &wire.PlanCard{}}}
	for name, c := range map[string]struct {
		row     assistantdomain.Turn
		offered bool
		want    string
	}{
		"a plan step's run":       {row: assistantdomain.Turn{Browser: &wire.TurnBrowser{}}, want: "the plan's own"},
		"the plan's own question": {row: assistantdomain.Turn{Asked: &wire.TurnAsked{}}, want: "the plan's own"},
		"a card's question":       {offered: true, want: "one a card offered"},
		"the person's question":   {},
	} {
		s := &surface{t: &turn{svc: &Service{transcripts: rowOnly{row: c.row}}, typed: !c.offered}}
		why, err := s.movedByPerson(t.Context(), card, true, "moves a plan", samePlanInstead)
		switch {
		case err != nil:
			t.Fatalf("%s: %v", name, err)
		case c.want == "" && why != "":
			t.Errorf("%s: refused %q, want it allowed", name, why)
		case c.want != "" && !strings.Contains(why, c.want):
			t.Errorf("%s: answered %q, want refused as %s", name, why, c.want)
		}
	}
}

// LET ASK CREWLET DO IT FROM THE CHAT NEVER SAVES A KEY (ADR-0186): the
// choice presses the step under way, and a key's save is the person's own
// press in the view, so where the current step saves one the chat's choice is
// refused naming that press, as a resume of it is; elsewhere it is made.
// Mutation: drop the key check from the mode move, and this fails.
func TestTheChatsChoiceNeverSavesAKey(t *testing.T) {
	t.Parallel()
	download := wire.PlanStep{ID: "download", State: wire.PlanDone, Kind: wire.PlanOutside,
		Browser: &wire.PlanBrowser{Sites: []string{"appstoreconnect.apple.com"}, Upload: "key",
			Identity: &wire.PlanBrowserIdentity{Agent: "SRE", LaneName: "App Store Connect"}}}
	for name, c := range map[string]struct {
		current wire.PlanStep
		want    string
	}{
		"a key's save": {current: wire.PlanStep{ID: "key", Title: "Save the key", State: wire.PlanNext,
			Kind: wire.PlanHandOff}, want: "saves a key"},
		"another step": {current: wire.PlanStep{ID: "other", Title: "Invite", State: wire.PlanNext,
			Kind: wire.PlanOutside}},
	} {
		built := wire.PlanCard{Mode: wire.PlanGuide, Steps: []wire.PlanStep{download, c.current}}
		err := chatRefusal(PlanChooseMode, built, assistantdomain.Transcript{}, "", wire.PlanAuto,
			chatMove{desktop: true})
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused %v, want the choice made", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: answered %v, want refused with %q", name, err, c.want)
		}
	}
}
