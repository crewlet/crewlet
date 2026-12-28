package plan_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/plan"
)

// vendor answers each request of a chain, and has what went out with which ids.
type vendor struct {
	answers map[string]func(ctx context.Context) (*call.Answer, error) // by what the request does
	sent    []string
}

func (v *vendor) send(does string, reads []module.Kept, wants ...string) plan.Send {
	return plan.Send{Does: does, Name: does, Reads: reads, Wants: wants, Drawn: call.Drawn{Method: "POST", Address: "https://desk.example.com/" + does, As: "company"},
		Now: func(ctx context.Context, ids map[string]string) (*call.Answer, error) {
			with := does
			for _, of := range wants {
				with += " " + ids[of]
			}
			if v.sent = append(v.sent, with); v.answers[does] != nil {
				return v.answers[does](ctx)
			}
			return body(`{"id": "e-1"}`)(ctx)
		}}
}

// body is an answer that says this.
func body(said string) func(context.Context) (*call.Answer, error) {
	return func(context.Context) (*call.Answer, error) {
		a := &call.Answer{Status: 200}
		d := json.NewDecoder(strings.NewReader(said))
		d.UseNumber()
		return a, d.Decode(&a.Doc.Body)
	}
}

func fails(err error) func(context.Context) (*call.Answer, error) {
	return func(context.Context) (*call.Answer, error) { return nil, err }
}

// edit is a chain of four: one that opens an edit, two that write to it and one that
// publishes it, with one that throws it away where the plan is staged.
func edit(t *testing.T, staged bool, answers map[string]func(context.Context) (*call.Answer, error)) (*plan.Plan, *vendor) {
	t.Helper()
	id, err := module.ParsePath("id")
	if err != nil {
		t.Fatal(err)
	}
	v, p := &vendor{answers: answers}, planned(t, func(p *ask.Plan) {
		if p.Staged = staged; staged {
			p.Undo = &ask.PlanWrite{To: "delete"}
		}
	})
	p.Sends = []plan.Send{v.send("open", []module.Kept{{Name: "id", From: id}, {Name: "note", From: id}}),
		v.send("upload", nil), v.send("write", nil, "open.id"), v.send("publish", nil, "open.id")}
	if staged {
		undo := v.send("delete", nil, "open.id")
		p.Undoes = &undo
	}
	return p, v
}

var (
	refused = &call.Error{Method: "POST", Status: 400, Outcome: module.Wrong}
	cutOff  = &call.Error{Method: "POST", Outcome: module.Down, Unsure: true, Err: errors.New("cut off")}
	late    = &call.Error{Method: "POST", Outcome: module.Down, Unsure: true, Err: context.DeadlineExceeded}
	unsent  = fmt.Errorf("desk_eu: %w", context.DeadlineExceeded)
	gone    = &call.Error{Method: "DELETE", Status: 404, Outcome: module.Gone}
)

// A STAGED PLAN IS DONE OR IT ISN'T. Where it stops before its last request took effect, what
// was begun is thrown away and the log says why it stopped, never that nobody knows. NO WORD
// OF THE LAST ONE IS THE ONE CASE WHERE NOBODY DOES, and then nothing is thrown away, since at
// an app where a draft and what is published have one id that would delete what is live.
//
// Mutation: undo on every failure, or record a request in the middle as unknown_outcome.
func TestAStagedPlanIsDoneOrItIsNot(t *testing.T) {
	t.Parallel()
	type answers = map[string]func(context.Context) (*call.Answer, error)
	for name, c := range map[string]struct {
		answers answers
		sent    []string
		failure growth.Failure
		left    string // of what is said of what may still be there
	}{
		"all of it":                    {nil, []string{"open", "upload", "write e-1", "publish e-1"}, "", ""},
		"the first refused":            {answers{"open": fails(refused)}, []string{"open"}, growth.FailureVendorRefused, ""},
		"no word of the first":         {answers{"open": fails(cutOff)}, []string{"open"}, growth.FailureVendorUnavailable, "nobody knows {open.id}"},
		"the first without an id":      {answers{"open": body(`{"id": ""}`)}, []string{"open"}, growth.FailureVendorUnavailable, "nobody knows {open.id}"},
		"one in the middle refused":    {answers{"write": fails(refused)}, []string{"open", "upload", "write e-1", "delete e-1"}, growth.FailureVendorRefused, ""},
		"no word of one in the middle": {answers{"write": fails(cutOff)}, []string{"open", "upload", "write e-1", "delete e-1"}, growth.FailureVendorUnavailable, ""},
		"out of time in the middle":    {answers{"upload": fails(late)}, []string{"open", "upload", "delete e-1"}, growth.FailureTimedOut, ""},
		"out of time before the last":  {answers{"publish": fails(unsent)}, []string{"open", "upload", "write e-1", "publish e-1", "delete e-1"}, growth.FailureTimedOut, ""},
		"the last refused":             {answers{"publish": fails(refused)}, []string{"open", "upload", "write e-1", "publish e-1", "delete e-1"}, growth.FailureVendorRefused, ""},
		"no word of the last":          {answers{"publish": fails(cutOff)}, []string{"open", "upload", "write e-1", "publish e-1"}, growth.FailureUnknownOutcome, ""},
		"gone already":                 {answers{"write": fails(refused), "delete": fails(gone)}, []string{"open", "upload", "write e-1", "delete e-1"}, growth.FailureVendorRefused, ""},
		"not thrown away":              {answers{"write": fails(refused), "delete": fails(cutOff)}, []string{"open", "upload", "write e-1", "delete e-1"}, growth.FailureVendorRefused, "cut off"},
	} {
		p, v := edit(t, true, c.answers)
		done, left := p.Make(t.Context())
		if !slices.Equal(v.sent, c.sent) {
			t.Errorf("%s: it was sent %q, want %q", name, v.sent, c.sent)
		}
		if (left != nil) != (c.left != "") || left != nil && !strings.Contains(left.Error(), c.left) {
			t.Errorf("%s: of what is left it says %v, want %q", name, left, c.left)
		}
		r := p.Record(done...)
		if r.Failure != c.failure {
			t.Errorf("%s: it is recorded as %q, want %q", name, r.Failure, c.failure)
		}
		if slices.ContainsFunc(r.Changes, func(c growth.RecordChange) bool { return c.Field == "requests_made" }) {
			t.Errorf("%s: the log counts the requests of what is one thing: %+v", name, r.Changes)
		}
	}
	if !cutOff.Unsure {
		t.Error("an answer that a caller holds was changed")
	}

	// A STAGED PLAN MAY SAY NO UNDO, for an app that lets what is unused lapse.
	p, v := edit(t, true, map[string]func(context.Context) (*call.Answer, error){"write": fails(refused)})
	p.Undoes = nil
	if _, left := p.Make(t.Context()); left == nil || len(v.sent) != 3 {
		t.Errorf("one without an undo was sent %q and leaves %v", v.sent, left)
	}
}

// WHAT WAS BEGUN IS THROWN AWAY THOUGH THE CALL IS OUT OF TIME, or was stopped: that is often
// why it has to be.
//
// Mutation: undo with the call's own context.
func TestAnUndoHasATimeOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(t.Context())
	var undoing error
	var until time.Time
	p, _ := edit(t, true, map[string]func(context.Context) (*call.Answer, error){
		"write": func(context.Context) (*call.Answer, error) { stop(); return nil, cutOff },
		"delete": func(ctx context.Context) (*call.Answer, error) {
			undoing = ctx.Err()
			until, _ = ctx.Deadline()
			return body(`{}`)(ctx)
		},
	})
	if _, left := p.Make(ctx); left != nil || undoing != nil || until.IsZero() {
		t.Errorf("it is undone with %v until %v, and leaves %v", undoing, until, left)
	}
}

// AN ID COMES FROM THE ANSWER THAT THE PLAN NAMES, and only an id does. Where there is none,
// nothing more is sent, not even what could do without it.
//
// Mutation: take what an answer says as it is, and an app's words stand in an address.
func TestAnIDIsTakenFromTheAnswer(t *testing.T) {
	t.Parallel()
	for said, id := range map[string]string{
		`{"id": "a_1.b:c/d-e"}`: "a_1.b:c/d-e", `{"id": 123456789012345678}`: "123456789012345678", `{"id": "` + strings.Repeat("a", 128) + `"}`: strings.Repeat("a", 128),
		`{}`: "", `{"id": null}`: "", `{"id": ""}`: "", `{"id": "a b"}`: "", `{"id": "a\"b"}`: "", `{"id": "a?b=c"}`: "", `{"id": "a%2Fb"}`: "",
		`{"id": ["a", "b"]}`: "", `{"id": {"of": "a"}}`: "", `{"id": "` + strings.Repeat("a", 129) + `"}`: "", `{"id": "é"}`: "",
	} {
		p, v := edit(t, false, map[string]func(context.Context) (*call.Answer, error){"open": body(said)})
		done, left := p.Make(t.Context())
		if left != nil {
			t.Errorf("%.60s: a plan that isn't staged leaves %v", said, left)
		}
		if id != "" {
			if want := []string{"open", "upload", "write " + id, "publish " + id}; !slices.Equal(v.sent, want) {
				t.Errorf("%.60s: it was sent %q, want %q", said, v.sent, want)
			}
			continue
		}
		no, ok := errors.AsType[*plan.Idless](done[1].Err)
		if len(v.sent) != 1 || !ok || no.Of != "open.id" || done[0].Outcome != plan.Made || done[1].Outcome != plan.NotSent || done[2].Err != nil {
			t.Errorf("%.60s: it was sent %q and came to %+v", said, v.sent, done)
		}
		r := p.Record(done...)
		if r.Failure != growth.FailureVendorUnavailable || !slices.ContainsFunc(r.Changes, func(c growth.RecordChange) bool { return c.After == "1/4" }) {
			t.Errorf("%.60s: it is recorded as %+v", said, r)
		}
	}

	// OF SEVERAL IT IS NOT THE FIRST: nobody said which of them is meant.
	each, err := module.ParsePath("items[].id")
	if err != nil {
		t.Fatal(err)
	}
	for said, sent := range map[string]int{`{"items": [{"id": "a"}]}`: 4, `{"items": [{"id": "a"}, {"id": "b"}]}`: 1, `{"items": []}`: 1} {
		p, v := edit(t, false, map[string]func(context.Context) (*call.Answer, error){"open": body(said)})
		p.Sends[0].Reads[0].From = each
		if p.Make(t.Context()); len(v.sent) != sent {
			t.Errorf("%s: it was sent %q, and %d were to be", said, v.sent, sent)
		}
	}
}

// WHOEVER ALLOWS A CALL ALLOWS WHAT WOULD UNDO IT TOO, and where each id goes: with another of
// either it is another call. They read both, and that the undo is no part of the change.
func TestAChainIsAllowedWhole(t *testing.T) {
	t.Parallel()
	asked, _ := edit(t, true, nil)
	seen := map[string]string{asked.Binding(): "as it was asked"}
	for name, change := range map[string]func(*plan.Plan){
		"another undo": func(p *plan.Plan) { p.Undoes.Address += "?all=1" },
		"no undo":      func(p *plan.Plan) { p.Undo, p.Undoes = nil, nil },
		"an undo as one more request": func(p *plan.Plan) {
			p.Sends, p.Undo, p.Undoes = append(p.Sends, *p.Undoes), nil, nil
		},
		"an id in it":    func(p *plan.Plan) { p.Sends[2].Blanks = []call.Blank{{At: 3, Of: "open.id"}} },
		"one elsewhere":  func(p *plan.Plan) { p.Sends[2].Blanks = []call.Blank{{At: 4, Of: "open.id"}} },
		"another's id":   func(p *plan.Plan) { p.Sends[2].Blanks = []call.Blank{{At: 3, Of: "open.note"}} },
		"nothing staged": func(p *plan.Plan) { p.Staged = false },
	} {
		p, _ := edit(t, true, nil)
		change(p)
		if as := seen[p.Binding()]; as != "" {
			t.Errorf("with %s it is the call %s", name, as)
		}
		seen[p.Binding()] = "with " + name
	}

	card := asked.Card(false)
	if len(card.Sends) != 5 || card.Sends[4].Address != "https://desk.example.com/delete" ||
		!maps.Equal(undos(card), map[string]bool{"https://desk.example.com/delete": true}) {
		t.Errorf("the card has %+v", card.Sends)
	}
	plain, _ := edit(t, false, nil)
	if card := plain.Card(false); len(card.Sends) != 4 || len(undos(card)) != 0 {
		t.Errorf("the card of one without an undo has %+v", card.Sends)
	}
}

// undos are the addresses of card's requests that would undo the others.
func undos(card growth.Card) map[string]bool {
	out := map[string]bool{}
	for _, s := range card.Sends {
		if s.Undo {
			out[s.Address] = true
		}
	}
	return out
}
