// Package plan is a call of a module's tool before it is made: what an
// administrator reads, the digest of what they allow, and what the access log
// keeps of it.
//
// WHAT IS ALLOWED IS WHAT IS SENT. A plan holds the exact requests, without what
// signs them, and all that somebody read of them. The one they were asked about is
// known by its [Plan.Binding], and it is made again once they allowed it: where a
// setting, the module or something at the vendor has changed what it says or would
// send, nothing is sent ([Plan.Holds]). A FILE IS ALLOWED BY ITS BYTES: the name an agent
// gave means whatever the artifact holds by then.
//
// WHAT NOBODY KNOWS YET IS ALLOWED BY ITS NAME: the id that a request brings for a later one
// ([call.Blank]). The request that would undo the others is allowed with them, since it goes
// out without another question ([Plan.Make]).
//
// WHAT IT SPENDS IS HELD TO THE COMPANY'S CAPS ([Plan.Within]) each time it is made: before
// anybody is asked, for whoever opens the call, and under its account's lease before it is
// sent. The rules are internal/spendguard's, and the figures the program's.
//
// ONE SHAPE FOR BOTH KINDS OF TOOL. What a call changes is the program's to say
// ([ask.Plan]). For a tool without one it is what the file and the agent's arguments
// say of it ([Of]), so that one card, one digest and one record serve both.
package plan

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/tools/argval"
	"github.com/crewlet/crewlet/internal/words"
)

// Plan is one call that is not made yet.
type Plan struct {
	// App is what a person calls the app. Module and Version are what is installed for
	// it, and Connection is the company's name for the account it is connected to.
	App, Module, Version, Connection string

	// Agent asks for it, Tool is what they call it, and Reason is why, in their words.
	Agent, Tool, Reason string

	// Plan is what it changes. planned is that the program says so, and not only the
	// agent's arguments.
	ask.Plan
	planned bool

	// Figures are what it spends beside the company's caps, once it was held to them
	// ([Plan.Within]) and both are set in the account's currency.
	Figures *growth.CardMoney

	// note is what the file says of how the vendor spends.
	note string

	// Sends are its requests, once it is drawn, and Undoes the one that throws away what
	// they began ([ask.Plan].Undo).
	Sends  []Send
	Undoes *Send
}

// Send is one request of a plan.
type Send struct {
	call.Drawn

	// Does is what it does, empty where it is the only one.
	Does string

	// Name is what the later ones call it by, and Wants what it needs of the earlier ones:
	// edit.id, which the one called edit reads as id.
	Name  string
	Wants []string

	// Reads is what the agent reads of the vendor's answer, and Whole that it reads all
	// of it.
	Reads []module.Kept
	Whole bool

	// Now sends it, with the id for each of Wants.
	Now func(ctx context.Context, ids map[string]string) (*call.Answer, error)
}

const (
	// maxInQuestion bounds each of an agent's own words in the question, which is one
	// line in a chat and in the Inbox. The call's page has them whole.
	maxInQuestion = 80

	// maxInContext bounds each value beside the question, and maxWhat all that is said of
	// what changes: the rest of [sandbox.MaxAskContextBytes] is for the reason and what
	// the engine adds.
	maxInContext = 300
	maxWhat      = 12 << 10

	// maxReason bounds the reason to what a person reads at a glance.
	maxReason = 500
)

// Of is what a call of the tool t says of itself, before anything is drawn: what the
// file makes of the agent's arguments.
func Of(d *module.Definition, connection string, t *module.Tool, to call.For) *Plan {
	reason, _ := argval.String(to.Args[module.AskReason])
	p := &Plan{
		App: d.Title, Module: d.Name, Version: d.Version, Connection: connection,
		Agent: to.Agent, Tool: module.ToolName(connection, t.Name),
		Reason: textcut.Within(redact.Secrets(strings.TrimSpace(reason)), maxReason),
		Plan:   ask.Plan{Class: t.Asks.For, Final: t.Asks.Final},
	}
	if d.Spend != nil {
		p.note = d.Spend.Note
	}
	does, _, err := t.Asks.To.Text(func(place string) (any, bool, error) {
		v, ok := to.Args[strings.TrimPrefix(place, "args.")]
		return short(asText(v), maxInQuestion), ok, nil
	})
	// Without words where a program plans it, and without all of them where an argument is
	// not there, which the tool's schema refuses.
	if p.To = does; err != nil || does == "" {
		p.To = "call " + p.Tool
	}
	var said ask.PlanChange
	for _, a := range t.Args {
		if v, ok := to.Args[a.Name]; ok && v != nil {
			said.Fields = append(said.Fields, ask.PlanField{Name: a.Name, After: asText(v)})
		}
	}
	p.Changes = []ask.PlanChange{said}
	return p
}

// OfFile has p send the one request that t's file writes down, as it was drawn. now sends it.
func (p *Plan) OfFile(drawn call.Drawn, t *module.Tool, now func(context.Context, map[string]string) (*call.Answer, error)) {
	p.Sends = []Send{{Drawn: drawn, Reads: t.Answer, Whole: len(t.Answer) == 0, Now: now}}
}

// Take has p be what the program says of it.
func (p *Plan) Take(said *ask.Plan) {
	p.Plan, p.planned = *said, true
	p.To = redact.Secrets(p.To)
}

// Maker shows and makes the requests that a program planned: a [call.Caller], or what answers
// from a recording.
type Maker interface {
	Show(ctx context.Context, r call.Passed) (*call.Drawn, error)
	Make(ctx context.Context, r call.Passed) (*call.Answer, error)
}

// Through has p send the requests that the program said, once [Plan.Take] has them, by through.
func (p *Plan) Through(ctx context.Context, through Maker) error {
	sends := make([]Send, len(p.Writes))
	for i := range p.Writes {
		var err error
		if sends[i], err = by(ctx, through, &p.Writes[i]); err != nil {
			return err
		}
	}
	p.Sends = sends
	if p.Undo != nil {
		undoes, err := by(ctx, through, p.Undo)
		if err != nil {
			return err
		}
		p.Undoes = &undoes
	}
	return nil
}

// by is a request that a program planned, as it is shown and once it is made.
func by(ctx context.Context, through Maker, w *ask.PlanWrite) (Send, error) {
	drawn, err := through.Show(ctx, w.Sends)
	if err != nil {
		return Send{}, err
	}
	return Send{Drawn: *drawn, Does: w.To, Name: w.Name, Wants: w.Sends.Wants(), Reads: w.Reads,
		Now: func(ctx context.Context, ids map[string]string) (*call.Answer, error) {
			return through.Make(ctx, w.Sends.Filled(func(of string) string { return ids[of] }))
		}}, nil
}

// Binding is what somebody allows, which [Plan.Holds] compares: the digest of all that has to
// be the same, and behind it what a plan that spends adds to a day, since less of that is
// allowed with it. Empty is none, which nothing holds to.
func (p *Plan) Binding() string {
	same := p.same()
	if p.Money == nil || same == "" {
		return same
	}
	return same + " " + strconv.FormatInt(p.Money.AddsMicros, 10)
}

// same is the digest of every word of the plan but its notes and its amounts, those about each
// request too, the requests as they go out, whose they are, and where they go.
func (p *Plan) same() string {
	said, currency := p.Plan, ""
	said.Notes, said.Money = nil, nil
	if p.Money != nil {
		currency = p.Money.Currency
	}
	return digest(p.Module, p.Version, p.Connection, p.Agent, p.Tool, said, currency, p.drawn())
}

// operation is the digest of what is sent, or of what the agent said where nothing
// could be drawn.
func (p *Plan) operation() string {
	if len(p.Sends) == 0 {
		return digest(p.Tool, p.Changes)
	}
	return digest(p.drawn())
}

// drawn are the requests as they go out, the one that would undo them last.
func (p *Plan) drawn() []call.Drawn {
	out := make([]call.Drawn, len(p.Sends))
	for i, s := range p.Sends {
		out[i] = s.Drawn
	}
	if p.Undoes != nil {
		out = append(out, p.Undoes.Drawn)
	}
	return out
}

// digest is the SHA-256 of parts as one JSON list, where no part can pass for the
// next one's beginning.
func digest(parts ...any) string {
	text, err := json.Marshal(parts)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}

// Subject is what the call decides, whatever reason it was given: a repeat of it by
// the same agent joins the one still open.
func (p *Plan) Subject() string {
	return delegated.Subject(p.Class.Act(), p.Connection, p.Tool, p.operation())
}

// Question is what an administrator is asked, within what a question may hold.
func (p *Plan) Question() string {
	before, after := "May "+p.Agent+" ", " at "+p.App+"?"
	return before + textcut.Within(p.To, decision.MaxQuestion-len(before)-len(after)) + after
}

// Context is what stands beside the question, as Markdown.
func (p *Plan) Context() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s asks to call `%s` on %s, %s. Allow once sends exactly this, once.",
		p.Agent, p.Tool, words.Inert(p.where()), p.signed())
	if p.Final {
		b.WriteString(" **It can't be undone.**")
	}
	said := b.Len()
	for _, line := range p.what() {
		if b.Len()-said+len(line) > maxWhat {
			b.WriteString("\n\nThere is more of it.")
			break
		}
		b.WriteString(line)
	}
	b.WriteString(p.spends())
	b.WriteString("\n\nThe call's page shows " + map[bool]string{true: "the whole request", false: "each request whole"}[len(p.Sends) < 2] +
		".\n\n**Reason given**\n\n" + words.Inert(p.Reason))
	return b.String()
}

// what is what changes, in pieces of Markdown that each begin a line.
func (p *Plan) what() []string {
	var out []string
	add := func(before string, parts ...string) {
		for i := range parts {
			parts[i] = words.Inert(short(parts[i], maxInContext))
		}
		out = append(out, before+strings.Join(parts, " → "))
	}
	for _, c := range p.Changes {
		if len(c.Fields) == 0 && c.About+c.To+c.Text == "" {
			continue // A tool without arguments.
		}
		usual := map[bool]string{true: "What changes", false: "What it says"}[p.planned]
		out = append(out, "\n\n**"+words.Inert(strings.Join(filled(cmp.Or(c.About, usual), c.To), ": "))+"**\n")
		for _, f := range c.Fields {
			label := "\n- " + words.Inert(labelOf(f)) + ": "
			if f.Before == "" {
				add(label, f.After)
			} else {
				add(label, f.Before, cmp.Or(f.After, "nothing"))
			}
		}
		if of := c.Answers; of != nil && of.Excerpt != "" {
			add("\n- It answers: ", of.Excerpt) // Never whose words they are ([ask.Answered]).
		}
		if c.Text != "" {
			add("\n- It says: ", c.Text)
		}
	}
	if len(p.Files) > 0 {
		out = append(out, "\n\n**Files it sends**\n")
	}
	for _, f := range p.Files {
		out = append(out, "\n- "+words.Inert(fmt.Sprintf("%s: %s, %d bytes of %s", fileLabel(f), short(f.Path, maxInContext), f.Size, f.Type)))
	}
	if len(p.Notes) > 0 {
		out = append(out, "\n\n**Worth knowing**\n")
	}
	for _, note := range p.Notes {
		add("\n- ", note)
	}
	return out
}

// filled is those of parts that say something.
func filled(parts ...string) []string {
	return slices.DeleteFunc(parts, func(s string) bool { return s == "" })
}

// where is the account the call goes to.
func (p *Plan) where() string {
	if account := cmp.Or(p.Account.Name, p.Account.ID); account != "" {
		return p.App + "'s account " + account
	}
	return p.App
}

// signed is whose name the call goes under at the app.
func (p *Plan) signed() string {
	if p.signer() == growth.SignerOwn {
		return "as itself"
	}
	return "in the company's name"
}

func (p *Plan) signer() growth.Signer {
	for _, s := range p.drawn() {
		if !s.Own {
			return growth.SignerCompany
		}
	}
	return growth.SignerOwn
}

// Card is what an administrator reads before they answer. moved is that it is no longer
// the plan they were asked about.
func (p *Plan) Card(moved bool) growth.Card {
	card := growth.Card{
		Act: p.Class.Act(), Product: p.Connection, App: p.App, Tool: p.Tool, Does: capital(p.To), Reason: p.Reason, Moved: moved, Findings: p.Notes,
		Money:   p.Figures,
		Account: growth.Account{Kind: p.Connection, Connection: p.Connection, ID: cmp.Or(p.Account.ID, p.Connection), Name: p.Account.Name},
	}
	for _, c := range p.Changes {
		act := growth.CardAct{Target: c.About, Summary: c.To, Danger: p.Final, Text: c.Text, TextLimit: c.AtMost}
		for _, f := range c.Fields {
			act.Changes = append(act.Changes, growth.CardChange{Field: f.Name, Label: labelOf(f), Before: f.Before, After: f.After})
		}
		if of := c.Answers; of != nil {
			act.TargetExcerpt, act.TargetRating, act.TargetAuthor = of.Excerpt, of.Rating, of.Author
		}
		card.Acts = append(card.Acts, act)
	}
	for _, s := range p.drawn() {
		card.Sends = append(card.Sends, growth.CardRequest{
			Method: s.Method, Address: s.Address, As: s.As, Own: s.Own, Where: s.Where, Header: s.Header, Body: s.Body})
	}
	if p.Undoes != nil {
		card.Sends[len(card.Sends)-1].Undo = true
	}
	for _, f := range p.Files {
		card.Files = append(card.Files, growth.CardFile{Label: fileLabel(f), Type: f.Type, Size: f.Size, SHA256: f.SHA256,
			Artifact: f.Artifact, Path: f.Path, Version: f.Version})
	}
	return card
}

// Record is the call as the access log keeps it, and what came of it once it is done.
// What reads as a name or a number is there in the clear, and every other word as its
// digest and length.
//
// UNDER THE CONNECTION'S NAME, as a built-in's stands under its own in the settings, so
// two accounts at one app are two lists.
func (p *Plan) Record(done ...Done) growth.Record {
	r := growth.Record{
		Product: p.Connection, Connection: p.Connection, Account: cmp.Or(p.Account.ID, p.Account.Name), Target: p.Target, Tool: p.Tool,
		Class: p.Class, Handle: p.Agent, Operation: p.operation(), Money: p.Figures,
	}
	if len(p.Sends) > 0 {
		r.Signer = p.signer()
	}
	if !accessdomain.GrowthIDRecordable(r.Account) {
		r.Account = p.Connection
	}
	made := 0
	for _, d := range done {
		if d.Outcome == Made {
			made++
		}
	}
	if made < len(done) {
		if !p.Each || made == 0 {
			r.Failure = FailureOf(why(done))
		}
		if len(done) > 1 && !p.Staged { // Staged, it is one thing: none of it is in effect.
			r.Changes = append(r.Changes, growth.RecordChange{Field: "requests_made", Label: "Requests made",
				After: fmt.Sprintf("%d/%d", made, len(done))})
		}
	}
	for _, f := range p.Files { // By its digest: that is what went out, and its name may be anything.
		r.Changes = append(r.Changes, growth.RecordChange{Field: f.Place(), Label: fileLabel(f), After: "sha256:" + f.SHA256})
	}
	for _, c := range p.Changes {
		for _, f := range c.Fields {
			if f.Before+f.After == "" {
				continue
			}
			label := labelOf(f)
			if len(label) > accessdomain.GrowthLabelMaxBytes || !accessdomain.GrowthValueRecordable(label) {
				label = ""
			}
			r.Changes = append(r.Changes, growth.RecordChange{Field: f.Name, Label: label, Before: f.Before, After: f.After,
				Text: !inClear(f.Before) || !inClear(f.After)})
		}
		if c.Text != "" { // What is published is never in the clear, however short it is.
			r.Changes = append(r.Changes, growth.RecordChange{Field: "text", Label: "Text", After: c.Text, Text: true})
		}
	}
	r.Changes = accessdomain.RecordableGrowthChanges(r.Changes)
	return r
}

// inClear reports a value that the access log may show: nothing, or what reads as a name
// or a number.
func inClear(s string) bool { return s == "" || accessdomain.GrowthIDRecordable(s) }

func labelOf(f ask.PlanField) string { return cmp.Or(f.Label, labelled(f.Name)) }

// labelled is a name as a person reads it: `line_items` is "Line items".
func labelled(name string) string { return capital(strings.ReplaceAll(name, "_", " ")) }

// fileLabel is what a person reads a file as: "Cover image", or "Shots 2" for the second of a
// list.
func fileLabel(f ask.PlanFile) string {
	if f.Nth == 0 {
		return labelled(f.Argument)
	}
	return fmt.Sprintf("%s %d", labelled(f.Argument), f.Nth)
}

func capital(s string) string {
	first, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return s
	}
	return string(unicode.ToUpper(first)) + s[size:]
}

// short is s on one line, without a secret, cut at limit bytes.
//
// REDACTED BEFORE ANYTHING ELSE: half a secret, or one with a backslash before each of
// its marks, is one no pattern knows.
func short(s string, limit int) string {
	return textcut.Within(strings.Join(strings.Fields(redact.Secrets(s)), " "), limit)
}

// asText is an argument as text. A list is its parts, and a number is as JSON has it.
func asText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case []any:
		out := make([]string, len(v))
		for i, one := range v {
			out[i] = asText(one)
		}
		return strings.Join(out, ", ")
	}
	text, _ := json.Marshal(v) // off a tool call's JSON, which it is again
	return string(text)
}
