package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/words"
)

// planWithin bounds the looking. The agent waits for it, and so does whoever opens the
// call.
const planWithin = time.Minute

// The most a plan may come to: what somebody reads before they answer, and what goes out
// for one yes.
const (
	maxPlanned = growth.MaxPublicActs
	maxFields  = 40
	maxNotes   = 10
	maxWrites  = 50
	maxSent    = 256 << 10
	maxJudged  = 64 << 10
	maxText    = 64 << 10

	maxDoes    = 160
	maxAbout   = 200
	maxLabel   = 80
	maxField   = 2000
	maxExcerpt = 1000
	maxAuthor  = 200
)

// planned is every class a plan may have.
var planned = append([]growth.Class{growth.ClassOperate}, module.Asks...)

// Plan is what a call would change, and the requests that change it.
//
// WHOEVER ALLOWS IT ALLOWS ALL OF IT BUT ITS NOTES. It is asked for again before
// anything is sent, and where a word of it is another by then, nothing is. Its money may
// add less by then, and never more (internal/module/plan).
type Plan struct {
	// Class is why somebody has to be asked, and [growth.ClassOperate] where nobody has.
	Class growth.Class `json:"class"`

	// To is what the call does, as the question has it after "May ops": "release
	// version 2.1".
	To string `json:"to" untrusted:"name"`

	// Final is that nobody can undo it.
	Final bool `json:"final"`

	// Account is what it is made in, such as an app or an ad account, and empty for the
	// connection's own. Target is the id of the one thing it changes there.
	Account PlanAccount `json:"account"`
	Target  string      `json:"target"`

	// Money is there for the class spend, and for no other.
	Money *PlanMoney `json:"money"`

	// Changes are what an administrator reads, and Notes what they should know besides.
	Changes []PlanChange `json:"changes"`
	Notes   []string     `json:"notes"`

	// Judged is what else it rests on, which is compared and shown to nobody.
	Judged json.RawMessage `json:"judged"`

	// Each is that every write stands by itself: one that fails stops none.
	Each bool `json:"each"`

	Writes []PlanWrite `json:"writes"`

	// Staged is that nothing takes effect before the last write, and Undo what throws away
	// that the others began, sent where the last is not reached or not done.
	Staged bool       `json:"staged"`
	Undo   *PlanWrite `json:"undo"`

	// Files are those of the call that the writes send.
	Files []PlanFile `json:"-"`

	// Refused is there in place of all the rest where there is nothing to ask about.
	Refused *Refused `json:"refused,omitempty"`
}

// PlanAccount is an account by the id the vendor knows it by, and its name.
type PlanAccount struct {
	ID   string `json:"id"`
	Name string `json:"name" untrusted:"name"`
}

// PlanChange is what becomes of one thing.
type PlanChange struct {
	// About is what it is ("Version 2.1"), and To what becomes of it where the plan's own
	// words do not say it.
	About string `json:"about" untrusted:"name"`
	To    string `json:"to" untrusted:"name"`

	Fields []PlanField `json:"fields"`

	// Text is what is published, whole, and AtMost the vendor's limit in Unicode
	// characters: 0 for none, and for one that is counted in another way.
	Text   string `json:"text" untrusted:"fence"`
	AtMost int    `json:"at_most"`

	Answers *Answered `json:"answers"`
}

// PlanField is one value and what it becomes. Label is made of the name where it is
// empty.
type PlanField struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Before string `json:"before" untrusted:"name"`
	After  string `json:"after" untrusted:"name"`
}

// Answered is what a text that is published answers.
//
// FOR WHOEVER ALLOWS IT ALONE: the author is a customer, whose name is in no log and in
// nothing an agent reads.
type Answered struct {
	Excerpt string `json:"excerpt" untrusted:"fence"`
	Rating  int    `json:"rating"`
	Author  string `json:"author" untrusted:"name"`
}

// PlanWrite is one request of a plan. The engine sends it, never the program.
type PlanWrite struct {
	protocol.Request

	// Address is the request's url, which may have ids in it that an earlier write brings.
	Address protocol.Address `json:"url"`

	// Name is what later writes call it by, to have what it brings.
	Name string `json:"name"`

	// To is what it does, needed where there are several.
	To string `json:"to" untrusted:"name"`

	// Answer is what the agent reads of the vendor's answer, and a later write can have: a
	// name, and the path to it.
	Answer map[string]string `json:"answer"`

	// Sends and Reads are both as the engine takes them.
	Sends call.Passed   `json:"-"`
	Reads []module.Kept `json:"-"`

	blanks []call.Blank // in its address
}

// Above is a call that comes to more than the file has its tool ask for. What a call comes
// to can depend on what is there, so this is no fault of the program's: it is a [*Refused]
// to whoever has no words of their own for it.
type Above struct {
	Class, Most growth.Class
}

func (a *Above) Error() string {
	return fmt.Sprintf("This call is %s, and its tool asks an administrator for %s at most.", a.Class, a.Most)
}

// Unwrap is a as a refusal.
func (a *Above) Unwrap() error { return &Refused{Said: a.Error()} }

// Plan has the program say what agent's call of t would change. Nothing is changed. Its
// error is a [*Refused] where the program says that there is nothing to ask about, and an
// [*Above] where the call is another tool's to make.
func (a *Asker) Plan(ctx context.Context, agent string, t *module.Tool, args map[string]any) (*Plan, error) {
	asked, err := a.called(ctx, DoPlan, planWithin, agent, t, args)
	if err != nil {
		return nil, err
	}
	may := allowed{agents: asked.Agent.signs(), within: planWithin}
	p := &Plan{}
	if err = a.ask(ctx, DoPlan, may, asked, p); err != nil {
		return nil, err
	}
	if p.Refused != nil {
		return nil, p.Refused
	}
	if p.Class.Rank() > t.Asks.For.Rank() {
		return nil, &Above{Class: p.Class, Most: t.Asks.For}
	}
	// AFTER WHAT IS ANOTHER TOOL'S TO ASK: that is no fault of the program's.
	if err = p.judgeMoney(a.Definition); err != nil {
		return nil, a.fault(host.Broke, "its answer to %q %v", DoPlan, err)
	}
	p.Files, may.files, may.chained = p.sent(asked.files), asked.files, true
	c, sent := &calls{asker: a, do: DoPlan, may: may}, 0
	for _, w := range p.requests() {
		if w.Sends, err = c.passed(ctx, w.Request); err == nil {
			_, err = c.keeps(w.Keeps, agent)
		}
		if err != nil {
			return nil, a.fault(host.Broke, "its answer to %q has a request that is not sent: %v", DoPlan, err)
		}
		w.Sends.InURL = w.blanks
		if sent += len(w.URL) + len(w.Sends.Body); sent > maxSent {
			return nil, a.fault(host.Broke, "its answer to %q sends more than %d KiB, which nobody can read before they allow it",
				DoPlan, maxSent>>10)
		}
	}
	return p, nil
}

func (p *Plan) judge(*module.Definition) error {
	if p.Refused != nil {
		*p = Plan{Refused: p.Refused}
		return p.Refused.judge()
	}
	p.To, p.Account.Name = does(p.To), said(p.Account.Name, maxAbout)
	switch {
	case !slices.Contains(planned, p.Class):
		return fmt.Errorf("has the class %q, and a plan's is %s", p.Class, words.Or(planned))
	case p.To == "":
		return errors.New("does not say what the call does")
	case p.Account.ID != "" && !IsRef(p.Account.ID), p.Target != "" && !IsRef(p.Target):
		return errors.New("has an id of more than letters, digits and _.:/-, or of more than 128 characters")
	case len(p.Changes) == 0 && p.Class != growth.ClassOperate:
		return errors.New("does not say what changes, which an administrator reads")
	case len(p.Writes) == 0:
		return errors.New("has no request that changes anything")
	case len(p.Changes) > maxPlanned, len(p.Notes) > maxNotes, len(p.Writes) > maxWrites:
		return fmt.Errorf("has more than %d changes, %d notes or %d writes", maxPlanned, maxNotes, maxWrites)
	case len(p.Judged) > maxJudged:
		return fmt.Errorf("rests on more than %d KiB", maxJudged>>10)
	}
	if len(p.Judged) > 0 {
		// THE SAME FACTS ARE THE SAME TEXT, in whatever order the program wrote them.
		p.Judged, _ = json.Marshal(module.Decode(string(p.Judged))) // It was JSON a moment ago.
	}
	for i := range p.Notes {
		p.Notes[i] = said(p.Notes[i], maxSaid)
	}
	for i := range p.Changes {
		if err := p.Changes[i].judge(); err != nil {
			return err
		}
	}
	for i := range p.Writes {
		if err := p.Writes[i].judge(len(p.Writes) > 1); err != nil {
			return err
		}
	}
	return p.judgeChain()
}

func (c *PlanChange) judge() error {
	c.About, c.To = said(c.About, maxAbout), does(c.To)
	switch {
	case len(c.Fields) > maxFields:
		return fmt.Errorf("has a change with more than %d fields", maxFields)
	case len(c.Text) > maxText || !utf8.ValidString(c.Text):
		return fmt.Errorf("publishes something of more than %d KiB, or that is no text", maxText>>10)
	case c.AtMost < 0, c.AtMost > 0 && utf8.RuneCountInString(c.Text) > c.AtMost:
		// NOBODY IS ASKED TO ALLOW WHAT THE VENDOR WOULD NOT TAKE: the program refuses the
		// call, and says how long it may be.
		return fmt.Errorf("publishes %d characters where %d is the most", utf8.RuneCountInString(c.Text), c.AtMost)
	case c.About+c.To+c.Text == "" && len(c.Fields) == 0:
		return errors.New("has a change that says nothing")
	}
	for i := range c.Fields {
		f := &c.Fields[i]
		if !module.IsName(f.Name) {
			return fmt.Errorf("has a field %q, and a name is small letters, digits and single underscores, at most %d", f.Name, module.MaxName)
		}
		f.Label, f.Before, f.After = said(f.Label, maxLabel), said(f.Before, maxField), said(f.After, maxField)
	}
	if of := c.Answers; of != nil {
		of.Excerpt, of.Author = said(of.Excerpt, maxExcerpt), said(of.Author, maxAuthor)
	}
	return nil
}

// judge holds a write to its shape. several is that there are others.
func (w *PlanWrite) judge(several bool) (err error) {
	if w.blanks, err = w.place(); err != nil {
		return err
	}
	if err = w.Check(); err != nil {
		return fmt.Errorf("has a request that is not sent: %w", err)
	}
	if w.To = does(w.To); w.To == "" && several {
		return errors.New("has several requests, and one that does not say what it does")
	}
	for _, name := range slices.Sorted(maps.Keys(w.Answer)) {
		from, err := module.ParsePath(w.Answer[name])
		if err != nil || !module.IsName(name) {
			return fmt.Errorf("has the agent read %q at %q, which is no name or no path", name, w.Answer[name])
		}
		w.Reads = append(w.Reads, module.Kept{Name: name, From: from})
	}
	return nil
}

// does is what something does, as it stands in the middle of a sentence.
func does(s string) string { return strings.TrimRight(said(s, maxDoes), ".? ") }

// IsRef reports an id that the access log takes ([accessdomain.GrowthIDRecordable], which
// a test holds this to).
func IsRef(s string) bool {
	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', i > 0 && strings.ContainsRune("_.:/-", r):
		default:
			return false
		}
	}
	return s != "" && len(s) <= 128
}
