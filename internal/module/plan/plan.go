// Package plan is a call of a module's tool before it is made: what an
// administrator reads, the digest of what they allow, and what the access log
// keeps of it.
//
// WHAT IS ALLOWED IS WHAT IS SENT. A plan holds the exact requests, without what
// signs them. The one that somebody was asked about is known by its
// [Plan.Binding], and it is drawn again once they allowed it: where a setting or
// the module has changed what would be sent, nothing is.
package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/decision"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/module"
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

	// Class is why somebody has to be asked, and Final that nobody can undo it.
	Class growth.Class
	Final bool

	// Does is what it does, as the question has it.
	Does string

	// Says is what the agent gave the tool, in the order the definition has it.
	Says []Said

	// Account is the app's own name for the account, empty where the settings hold
	// none, and Sends are the requests. Both are there once it is drawn.
	Account string
	Sends   []call.Drawn
}

// Said is one argument, as a person reads it.
type Said struct{ Name, Value string }

const (
	// maxInQuestion bounds each of an agent's own words in the question, which is one
	// line in a chat and in the Inbox. The call's page has them whole.
	maxInQuestion = 80

	// maxInContext bounds each argument beside the question.
	maxInContext = 300

	// maxReason bounds the reason to what a person reads at a glance.
	maxReason = 500
)

// Of is what a call of the tool t says of itself, before anything is drawn.
func Of(d *module.Definition, connection string, t *module.Tool, to call.For) *Plan {
	reason, _ := argval.String(to.Args[module.AskReason])
	p := &Plan{
		App: d.Title, Module: d.Name, Version: d.Version, Connection: connection,
		Agent: to.Agent, Tool: module.ToolName(connection, t.Name),
		Reason: textcut.Within(redact.Secrets(strings.TrimSpace(reason)), maxReason),
		Class:  t.Asks.For, Final: t.Asks.Final,
	}
	does, _, err := t.Asks.To.Text(func(place string) (any, bool, error) {
		v, ok := to.Args[strings.TrimPrefix(place, "args.")]
		return short(asText(v), maxInQuestion), ok, nil
	})
	if err != nil {
		does = "call " + p.Tool // An argument it needs is not there, which the tool's schema refuses.
	}
	p.Does = does
	for _, a := range t.Args {
		if v, ok := to.Args[a.Name]; ok && v != nil {
			p.Says = append(p.Says, Said{Name: a.Name, Value: asText(v)})
		}
	}
	return p
}

// Binding is the digest of what somebody allows: the requests, whose they are, and
// where they go.
func (p *Plan) Binding() string {
	return digest(p.Module, p.Version, p.Connection, p.Account, p.Agent, p.Tool, p.Class, p.Final, p.Sends)
}

// operation is the digest of what is sent, or of what the agent said where nothing
// could be drawn.
func (p *Plan) operation() string {
	if len(p.Sends) == 0 {
		return digest(p.Tool, p.Says)
	}
	return digest(p.Sends)
}

// digest is the SHA-256 of parts as one JSON list, where no part can pass for the
// next one's beginning.
func digest(parts ...any) string {
	text, _ := json.Marshal(parts) // texts, flags and plain structs: it can't fail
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
	return before + textcut.Within(p.Does, decision.MaxQuestion-len(before)-len(after)) + after
}

// Context is what stands beside the question, as Markdown.
func (p *Plan) Context() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s asks to call `%s` on %s, %s. Allow once sends exactly this, once.",
		p.Agent, p.Tool, words.Inert(p.where()), p.signed())
	if p.Final {
		b.WriteString(" **It can't be undone.**")
	}
	if len(p.Says) > 0 {
		b.WriteString("\n\n**What it says**\n")
	}
	for _, s := range p.Says {
		b.WriteString("\n- " + words.Inert(s.Name) + ": " + words.Inert(short(s.Value, maxInContext)))
	}
	b.WriteString("\n\nThe call's page shows the whole request.\n\n**Reason given**\n\n" + words.Inert(p.Reason))
	return b.String()
}

// where is the account the call goes to.
func (p *Plan) where() string {
	if p.Account == "" {
		return p.App
	}
	return p.App + "'s account " + p.Account
}

// signed is whose name the call goes under at the app.
func (p *Plan) signed() string {
	if p.signer() == growth.SignerOwn {
		return "as itself"
	}
	return "in the company's name"
}

func (p *Plan) signer() growth.Signer {
	for _, s := range p.Sends {
		if !s.Own {
			return growth.SignerCompany
		}
	}
	return growth.SignerOwn
}

// Card is what an administrator reads before they answer. moved is that something
// else would be sent now than when they were asked.
func (p *Plan) Card(moved bool) growth.Card {
	act := growth.CardAct{Summary: capital(p.Does), Danger: p.Final}
	for _, s := range p.Says {
		act.Changes = append(act.Changes, growth.CardChange{Field: s.Name, Label: label(s.Name), After: s.Value})
	}
	card := growth.Card{
		Act: p.Class.Act(), Product: p.Connection, App: p.App, Tool: p.Tool, Reason: p.Reason, Moved: moved,
		Account: growth.Account{Kind: p.Connection, Connection: p.Connection, ID: p.Connection, Name: p.Account},
		Acts:    []growth.CardAct{act},
	}
	for _, s := range p.Sends {
		card.Sends = append(card.Sends, growth.CardRequest(s))
	}
	return card
}

// Record is the call as the access log keeps it. What reads as a name or a number
// is there in the clear, and every other word as its digest and length.
//
// UNDER THE CONNECTION'S NAME, as a built-in's stands under its own in the settings, so
// two accounts at one app are two lists.
func (p *Plan) Record() growth.Record {
	r := growth.Record{
		Product: p.Connection, Connection: p.Connection, Account: p.Account, Tool: p.Tool, Class: p.Class,
		Handle: p.Agent, Operation: p.operation(),
	}
	if len(p.Sends) > 0 {
		r.Signer = p.signer()
	}
	if !accessdomain.GrowthIDRecordable(r.Account) {
		r.Account = p.Connection
	}
	for _, s := range p.Says {
		if s.Value != "" {
			r.Changes = append(r.Changes, growth.RecordChange{
				Field: s.Name, Label: label(s.Name), After: s.Value, Text: !accessdomain.GrowthIDRecordable(s.Value),
			})
		}
	}
	r.Changes = accessdomain.RecordableGrowthChanges(r.Changes)
	return r
}

// label is an argument's name as a person reads it: `line_items` is "Line items".
func label(name string) string { return capital(strings.ReplaceAll(name, "_", " ")) }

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
