package module

import (
	"encoding/json"
	"regexp"
	"regexp/syntax"
	"slices"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/vendortext"
)

// Party is one half of a connection: the company's, or an agent's own.
type Party struct {
	// Steps are what a person does at the vendor first, in order.
	Steps []vendortext.Text

	// Settings are what a person fills in, in the order the form asks.
	Settings []Setting

	// Keeps are the values nobody types: made by the engine, or found in an
	// answer. A setting and a kept value never share a name, since both are
	// read as `{company.<name>}` or `{agent.<name>}`.
	Keeps []Keep

	// Check is the request that says whether the credentials work.
	Check *Check
}

// Setting is one question of a form, and a key of the module's block.
type Setting struct {
	Name    string
	Kind    SettingKind
	Label   string
	Hint    vendortext.Text
	More    vendortext.Text
	Example string
	Default string

	// Optional says that nobody has to answer. A form folds such a setting away, which is
	// all that it says of a switch: one is on or off whoever answers, by its Default.
	Optional bool

	// None is the answer [NoAgent] in words, for an agent somebody should choose and
	// not pass over: "None: dismiss alerts nobody owns". The form has it chosen at
	// first. Such a setting is [Setting.Optional].
	None string

	// Only is the other setting's answer under which this one is asked, and
	// required. Nil asks it always.
	Only *Only

	// Shape is what a typed value has to look like.
	Shape *Shape

	// Options are a choice's, in the order the form lists them.
	Options []Option

	// Run is the text a person runs at the vendor to have the answer, nil for most.
	Run *Run

	// Units is what a list of the company's holds while nobody fills it in: each project, or
	// each page space, that its units and seats name ([Party.WithUnits]). It is unanswered
	// where they name none.
	Units Units
}

// Units is what a unit or a seat of the company's can name as its own.
type Units string

// What a unit names: its project at the tracker, and its space at the wiki.
const (
	UnitsProject Units = "project"
	UnitsSpace   Units = "space"
)

// Valid reports whether u is one that this build knows.
func (u Units) Valid() bool { return u == UnitsProject || u == UnitsSpace }

// Further are the names of what else an answer says, each a place of its own: a choice's
// further values ([Option.With]), of any of its options, and a text's parts.
func (s Setting) Further() []string {
	out := s.parts()
	for _, o := range s.Options {
		for _, w := range o.With {
			if !slices.Contains(out, w.Name) {
				out = append(out, w.Name)
			}
		}
	}
	return out
}

// parts are the names of the groups that a text's pattern has. OF A TEXT ALONE: a part of
// a secret is one too, and a place that names it would show it.
func (s *Setting) parts() []string {
	if s.Kind != SettingText {
		return nil
	}
	return s.Shape.parts()
}

// MayLack reports a part of a text that not every such text has, by the part's name.
func (s *Setting) MayLack(part string) bool {
	return slices.Contains(s.parts(), part) && s.Shape.mayLack(part)
}

// NoAgent is the answer to an agent setting that says nobody ([Setting.None]). The
// company's own check keeps every agent from having it for a handle.
const NoAgent = "none"

// SettingKind is what sort of value a setting holds.
type SettingKind string

const (
	// SettingText is words no rule holds beyond [Setting.Shape].
	SettingText SettingKind = "text"
	// SettingSecret is a credential: sealed, never shown again, and allowed
	// only where a definition signs or hands one over ([spot]).
	SettingSecret SettingKind = "secret"
	// SettingURL is an address with its scheme, the only typed value a
	// request's host may be made of alone.
	SettingURL SettingKind = "url"
	// SettingEmail is an address an account is known by.
	SettingEmail SettingKind = "email"
	// SettingChoice is one of [Setting.Options].
	SettingChoice SettingKind = "choice"
	// SettingToggle is on or off.
	SettingToggle SettingKind = "toggle"
	// SettingAgent is one of the company's agents.
	SettingAgent SettingKind = "agent"
	// SettingList is several texts.
	SettingList SettingKind = "list"
)

// SettingKinds is every kind.
var SettingKinds = []SettingKind{
	SettingText, SettingSecret, SettingURL, SettingEmail, SettingChoice, SettingToggle, SettingAgent, SettingList,
}

// Valid reports whether k is a kind this build knows.
func (k SettingKind) Valid() bool { return slices.Contains(SettingKinds, k) }

// Option is one answer of a choice.
type Option struct {
	Value string
	Label string
	Note  string

	// With are further values the answer stands for, each its own place
	// (`{company.region.app}`): a vendor's regions differ in more than one
	// name, and a table is what a template cannot be.
	With []Named
}

// Named is one more value of an option.
type Named struct {
	Name  string
	Value string
}

// with is the option's further value of that name.
func (o Option) with(name string) (string, bool) {
	for _, w := range o.With {
		if w.Name == name {
			return w.Value, true
		}
	}
	return "", false
}

// Only is the answer to another setting that makes one be asked.
type Only struct {
	Setting string
	Is      []string
}

// Shape is a pattern a value has to match whole, and the pattern in words: a
// person is told the words.
type Shape struct {
	Pattern *regexp.Regexp
	Says    string
	// source is the pattern as written, its flags before it ([Shape.InBrowser]).
	source string
}

// parts are the names of the pattern's groups, each a place of its own.
func (s *Shape) parts() []string {
	if s == nil || s.Pattern == nil {
		return nil
	}
	var out []string
	for _, name := range s.Pattern.SubexpNames() { // the pattern's own list, so it is left as it is
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

// part is what the group of that name has of value, and false where it has nothing.
func (s *Shape) part(value, name string) (string, bool) {
	if !slices.Contains(s.parts(), name) {
		return "", false
	}
	found := s.Pattern.FindStringSubmatch(value)
	if found == nil {
		return "", false
	}
	part := found[s.Pattern.SubexpIndex(name)]
	return part, part != ""
}

// mayLack reports a group of that name that a value can match the pattern without: it
// repeats from none, or is one of several ways.
func (s *Shape) mayLack(name string) bool {
	whole, err := syntax.Parse(s.Pattern.String(), syntax.Perl)
	if err != nil {
		return true
	}
	var needed func(re *syntax.Regexp) bool
	needed = func(re *syntax.Regexp) bool {
		switch re.Op {
		case syntax.OpCapture:
			if re.Name == name {
				return !regexp.MustCompile(`\A(?:` + re.Sub[0].String() + `)\z`).MatchString("")
			}
			return needed(re.Sub[0])
		case syntax.OpConcat:
			return slices.ContainsFunc(re.Sub, needed)
		case syntax.OpPlus:
			return needed(re.Sub[0])
		case syntax.OpRepeat:
			return re.Min > 0 && needed(re.Sub[0])
		default:
			return false
		}
	}
	return !needed(whole)
}

// Keep is a value the engine holds that no person types.
type Keep struct {
	Name   string
	Label  string
	Secret bool

	// Make is how the engine makes it, empty where it does not.
	Make Make

	// Issued is the request that fetches it, nil where none does.
	Issued *Issued

	// SignIn is how a person of the company signs in for it, nil where nobody does. An
	// agent's never has one.
	SignIn *SignIn

	// By is [ByProgram] where a request of the program's brings it.
	By By

	// Shape is what one that the program brings looks like, by a pattern alone, whose named
	// groups are values of their own: a vendor's answer has a whole address where a name is
	// wanted. Nil for one that is taken as it is.
	Shape *Shape

	// Once says that the vendor gives it out a single time, so that it stays sealed while the
	// agent is off. Only an agent's secret that the program brings may say so.
	Once bool
}

// Brought reports whether k is a secret that the program brings.
func (k Keep) Brought() bool { return k.Secret && k.By == ByProgram }

// comes reports whether the engine sees to k itself: it makes it, has it issued, or has a
// person sign in for it.
func (k Keep) comes() bool { return k.Make != "" || k.Issued != nil || k.SignIn != nil }

// Stored reports whether k is sealed under the connection's own name for it. What is issued
// is held in memory alone, and a person's sign-in is kept among the company's others.
func (k Keep) Stored() bool { return k.Issued == nil && k.SignIn == nil }

// Revocable reports whether a revoke deletes k: a secret that the program can bring again
// once the agent is back on.
func (k Keep) Revocable() bool { return k.Brought() && !k.Once }

// Issued is a credential fetched while an agent works, and asked for again before
// it ends. It is held in memory and never sealed, but for one with a Next.
type Issued struct {
	Request Request

	// Value is where the answer says it. A credential that is several values,
	// good only together, has Parts in its place, and a place then names one
	// of them (`agent.session.key`).
	Value Path
	Parts []Kept

	// Expires is where the answer says when it ends, read by [Ends], and
	// Lasts how long it lives where the answer never says. One of the two.
	Expires Path
	Lasts   time.Duration

	// Next is for a request that uses up what it asks with, such as a refresh token that
	// works once: the company's setting that holds it, and where the answer has the one to
	// ask with the next time. Zero for any other.
	Next Kept
}

// Spends reports whether the request uses up the setting it asks with ([Issued.Next]).
func (i *Issued) Spends() bool { return i != nil && i.Next.Name != "" }

// Read is the credential an answer brings, as the one text it is held as, or
// the path the answer has nothing at.
//
// PARTS ARE ONE TEXT, a JSON object of them: whoever holds it, hands it on or
// compares it has all of one answer, never one part of it beside another's.
func (i *Issued) Read(answer Doc) (text string, lacks Path) {
	if len(i.Parts) == 0 {
		if text, _ = i.Value.First(answer); text == "" {
			return "", i.Value
		}
		return text, Path{}
	}
	parts := make(map[string]string, len(i.Parts))
	for _, p := range i.Parts {
		v, _ := p.From.First(answer)
		if v == "" {
			return "", p.From
		}
		parts[p.Name] = v
	}
	whole, _ := json.Marshal(parts) // texts always encode
	return string(whole), Path{}
}

// Part is the part of that name of a credential's text ([Issued.Read]), and the
// text itself of one that has no parts, where no name is given.
func (i *Issued) Part(text, name string) (string, bool) {
	if len(i.Parts) == 0 {
		return text, name == ""
	}
	var parts map[string]string
	if json.Unmarshal([]byte(text), &parts) != nil {
		return "", false
	}
	v, ok := parts[name]
	return v, ok
}

// Check is a request made with the credentials as they are, and what its
// answer tells beyond that they work.
type Check struct {
	// By is [ByProgram] where the program looks, with requests of its own. The
	// file then says nothing else of it.
	By By

	Request Request

	// Expires is where the answer says when the credential ends, read by
	// [Ends], for a person to be told before it does. Zero for one that
	// never says.
	Expires Path

	// Account is who an agent's credential is at the vendor. Without it the
	// engine cannot tell an agent's own acts from other people's, and an
	// agent that comments would wake itself.
	Account *Account

	// Level is where the answer says what an agent's account may do, in the
	// vendor's own words ([Level.Is]).
	Level Path

	// Keeps are the kept values the answer fills.
	Keeps []Kept
}

// Asks reports whether the check is the program's to make.
func (c *Check) Asks() bool { return c != nil && c.By == ByProgram }

// Account is one account at the vendor.
type Account struct {
	// ID is what the vendor's events call it.
	ID Path

	// Name is what a person sees, and a mention holds where it doesn't hold the ID.
	Name Path

	// Also are other ids the same account acts under.
	Also []Path

	// Shared says that several agents may have one account, each with a credential of
	// its own: a personal token, say, is the person's who made it.
	Shared bool
}

// Kept is where a kept value, or one part of a credential, stands in an answer.
type Kept struct {
	Name string
	From Path
}

// The bounds of a form. What a person reads is held to a length because it is
// drawn in a card or beside a field, where a paragraph pushes the form away.
const (
	maxTodo      = 12
	maxSettings  = 40
	maxKeeps     = 24
	maxParts     = 8
	maxOptions   = 64
	maxLabel     = 60
	maxHint      = 160
	maxMore      = 600
	maxStepWords = 300
	maxValue     = 400
	maxPattern   = 200
)

// partyKeys read what both halves have. The caller adds its own.
func (a at) partyKeys(p *Party, half half) keys {
	return keys{
		"steps": func(v at) { p.Steps = v.steps(half) },
		"settings": func(v at) {
			v.named(maxSettings, func(name string, v at) { p.Settings = append(p.Settings, v.setting(name, half)) })
		},
		"keeps": func(v at) {
			v.named(maxKeeps, func(name string, v at) { p.Keeps = append(p.Keeps, v.keep(name, half)) })
		},
		"check": func(v at) { c := v.check(half); p.Check = &c },
	}
}

func (a at) steps(half half) []vendortext.Text {
	var out []vendortext.Text
	a.list(maxTodo, func(v at) { out = append(out, v.words(maxStepWords, half)) })
	return out
}

func (a at) setting(name string, half half) Setting {
	s := Setting{Name: name}
	a.r.named[half.String()+"."+name] = a
	a.object(keys{
		"kind":     func(v at) { s.Kind = oneOf(v, SettingKinds) },
		"label":    func(v at) { s.Label = v.phrase(maxLabel) },
		"hint":     func(v at) { s.Hint = v.words(maxHint, half) },
		"more":     func(v at) { s.More = v.words(maxMore, half) },
		"example":  func(v at) { s.Example = v.phrase(maxLabel) },
		"default":  func(v at) { s.Default = v.phrase(maxValue) },
		"none":     func(v at) { s.None = v.phrase(maxLabel) },
		"optional": func(v at) { s.Optional = v.flag() },
		"only":     func(v at) { s.Only = v.only() },
		"shape":    func(v at) { s.Shape = v.shape() },
		"options":  func(v at) { v.list(maxOptions, func(v at) { s.Options = append(s.Options, v.option()) }) },
		"run":      func(v at) { s.Run = v.run() },
		"units":    func(v at) { s.Units = oneOf(v, []Units{UnitsProject, UnitsSpace}) },
	}, "kind", "label")

	switch {
	case s.Kind == SettingChoice && len(s.Options) == 0:
		a.fail("is a choice and needs options")
	case s.Kind != "" && s.Kind != SettingChoice && s.Options != nil:
		a.fail("has options, which only a choice has")
	case s.Kind == SettingSecret && (s.Default != "" || s.Example != ""):
		a.fail("is a secret, which has no default and no example")
	case s.Units != "" && (s.Kind != SettingList || half != companyHalf):
		a.fail("has units, which only a list of the company's has")
	case s.Units != "" && (s.Default != "" || s.Hint != nil):
		a.fail("has units, which say what it is while it is empty: leave out default and hint")
	case s.None != "" && s.Kind != SettingAgent:
		a.fail("has none, which only an agent has")
	case s.None != "" && (s.Optional || s.Default != ""):
		a.fail("has none, which is an answer and the one offered first: leave out optional and default")
	case s.Default != "" && s.Optional && s.Kind != SettingToggle:
		a.fail("has a default, so it is never without a value: leave out optional")
	case s.Kind == SettingChoice && s.Default != "" && !s.has(s.Default):
		a.fail("has the default %q, which is none of its options", s.Default)
	case s.Kind == SettingURL && s.Default != "" && ownAddress(s.Default) == "":
		a.fail("has the default %q, which must be an address such as https://api.example.com", s.Default)
	case s.Shape != nil && s.Kind != SettingText && s.Kind != SettingSecret && s.Kind != SettingList:
		a.fail("has a shape, which a %s has already", s.Kind)
	case s.Shape != nil && s.Default != "" && !s.Shape.Pattern.MatchString(s.Default):
		a.fail("has the default %q, which its own shape refuses", s.Default)
	case s.Shape != nil && s.Example != "" && !s.Shape.Pattern.MatchString(s.Example):
		a.fail("has the example %q, which its own shape refuses", s.Example)
	}
	s.Optional = s.Optional || s.None != ""
	return s
}

// Answers are all that a choice or a switch can be answered with, and nil for any other kind.
func (s Setting) Answers() []string {
	if s.Kind == SettingToggle {
		return []string{"true", "false"}
	}
	var out []string
	for _, o := range s.Options {
		out = append(out, o.Value)
	}
	return out
}

// has reports whether value is one of the options.
func (s Setting) has(value string) bool {
	return slices.ContainsFunc(s.Options, func(o Option) bool { return o.Value == value })
}

func (a at) option() Option {
	if !a.isMapping() {
		v := a.phrase(maxLabel)
		return Option{Value: v, Label: v}
	}
	var o Option
	a.object(keys{
		"value": func(v at) { o.Value = v.phrase(maxValue) },
		"label": func(v at) { o.Label = v.phrase(maxLabel) },
		"note":  func(v at) { o.Note = v.phrase(maxHint) },
		"with": func(v at) {
			v.named(maxOptions, func(name string, v at) { o.With = append(o.With, Named{Name: name, Value: v.phrase(maxValue)}) })
		},
	}, "value", "label")
	return o
}

func (a at) only() *Only {
	pairs := a.pairs()
	if len(pairs) != 1 {
		a.fail("names one other setting and its answer")
		return nil
	}
	o := &Only{Setting: pairs[0].key}
	pairs[0].value.oneOrMore(maxOptions, func(v at) {
		if s, ok := v.scalar(); ok {
			o.Is = append(o.Is, s)
		}
	})
	return o
}

func (a at) shape() *Shape { return a.shapeIn("") }

// shapeIn is a shape whose pattern is read with flags, as a pattern begins with
// them: `(?i)`.
func (a at) shapeIn(flags string) *Shape {
	var s Shape
	a.object(keys{
		"pattern": func(v at) { s.Pattern, s.source = v.pattern(flags) },
		"says":    func(v at) { s.Says = v.phrase(maxLabel) },
	}, "pattern", "says")
	if s.Pattern == nil {
		return nil
	}
	return &s
}

// pattern is one that a value is held to whole, so an author who leaves out the anchors
// has not let one through that only contains a good one. source is it as it is written,
// without those ([Shape.InBrowser]).
func (a at) pattern(flags string) (whole *regexp.Regexp, source string) {
	p := a.phrase(maxPattern)
	if p == "" {
		return nil, ""
	}
	whole, err := regexp.Compile(flags + `\A(?:` + p + `)\z`)
	if err != nil {
		a.fail("is no pattern: %s", err)
		return nil, ""
	}
	return whole, flags + `(?:` + p + `)`
}

func (a at) keep(name string, half half) Keep {
	k := Keep{Name: name}
	by := a
	if _, taken := a.r.named[half.String()+"."+name]; !taken {
		a.r.named[half.String()+"."+name] = a
	}
	known := keys{
		"label":  func(v at) { k.Label = v.phrase(maxLabel) },
		"secret": func(v at) { k.Secret = v.flag() },
		"make":   func(v at) { k.Make = oneOf(v, Makes) },
		"issued": func(v at) { k.Issued = v.issued(half) },
		"by":     func(v at) { by, k.By = v, oneOf(v, Bys) },
		"pattern": func(v at) {
			k.Shape = &Shape{}
			k.Shape.Pattern, k.Shape.source = v.pattern("")
			if k.Shape.Pattern != nil && len(k.Shape.parts()) == 0 {
				v.fail("names no part of the value, which is all it is for: write one as (?P<name>…)")
			}
		},
	}
	if half == agentHalf {
		known["once"] = func(v at) { k.Once = v.flag() }
		known["sign_in"] = func(v at) {
			v.fail("is the company's: a person is sent there for an agent by a trip of the program's, under access")
		}
	} else {
		known["once"] = func(v at) {
			v.fail("is for an agent's secret, which a revoke would end: the company's stays kept without it, so leave it out")
		}
		known["sign_in"] = func(v at) { k.SignIn = v.signIn() }
	}
	a.object(known)
	if k.By == ByProgram {
		a.r.brought = append(a.r.brought, brought{at: by, half: half, secret: k.Secret})
	}
	switch {
	case k.SignIn != nil && (k.Make != "" || k.Issued != nil || k.By != ""):
		a.fail("is what a person signs in for, so nothing else brings it: leave out make, issued and by")
	case k.SignIn != nil && (!k.Secret || k.Label == ""):
		a.fail("is a credential with a button of its own: write secret: true, and a label")
	case k.By != "" && (k.Make != "" || k.Issued != nil):
		a.fail("is brought by the program, so nothing makes it and nothing issues it")
	case k.Make != "" && k.Issued != nil:
		a.fail("is made by the engine or issued by the vendor, not both")
	case (k.Make != "" || k.Issued != nil) && !k.Secret:
		a.fail("is a credential: write secret: true")
	case k.Shape != nil && (k.By != ByProgram || k.Secret):
		a.fail("has a pattern, which is for a value that the program brings and that is no secret")
	case k.Once && !k.Brought():
		a.fail("is given out once, which only a secret that the program brings can be: write secret: true and by: %s", ByProgram)
	}
	return k
}

// Spent reports whether a request uses the setting of that name up ([Issued.Next]).
func (p *Party) Spent(setting string) bool {
	return slices.ContainsFunc(p.Keeps, func(k Keep) bool { return k.Issued.Spends() && k.Issued.Next.Name == setting })
}

func (a at) issued(half half) *Issued {
	var i Issued
	known := a.requestKeys(&i.Request, spot{half: half, spends: &i})
	known["value"] = func(v at) { i.Value = v.pathInto() }
	known["parts"] = func(v at) {
		v.named(maxParts, func(name string, v at) { i.Parts = append(i.Parts, Kept{Name: name, From: v.pathInto()}) })
	}
	known["expires"] = func(v at) { i.Expires = v.pathInto() }
	known["lasts"] = func(v at) { i.Lasts = v.span(time.Minute, 24*time.Hour) }
	known["next"] = func(v at) {
		if half != companyHalf {
			v.fail("is for the company's half alone: what an agent signs in with has to work as often as its box asks")
			return
		}
		v.named(1, func(name string, v at) { i.Next = Kept{Name: name, From: v.pathInto()} })
		if v.node.Kind == yaml.MappingNode && len(v.node.Content) == 0 {
			v.fail("names nothing: write the setting the request uses up, and where the answer has the next one")
		}
		v.r.successors = append(v.r.successors, successor{at: v, issued: &i})
	}
	a.object(known)
	a.request(&i.Request, half)
	if i.Value.IsZero() == (len(i.Parts) == 0) {
		a.fail("needs one of value, where the answer says the credential, and parts, for one that is several values")
	}
	if i.Expires.IsZero() == (i.Lasts == 0) {
		a.fail("needs one of expires, where the answer says when it ends, and lasts")
	}
	return &i
}

func (a at) check(half half) Check {
	var c Check
	known := a.requestKeys(&c.Request, spot{half: half})
	known["keeps"] = func(v at) {
		v.named(maxKeeps, func(name string, v at) {
			c.Keeps = append(c.Keeps, Kept{Name: name, From: v.pathInto()})
			a.r.fills = append(a.r.fills, fill{at: v, half: half, name: name})
		})
	}
	known["expires"] = func(v at) { c.Expires = v.pathInto() }
	if half == agentHalf {
		known["account"] = func(v at) { c.Account = v.account() }
		known["level"] = func(v at) { v.r.level = v; c.Level = v.pathInto() }
		a.r.named["agent.check"] = a
	}
	known["by"] = func(v at) { c.By = oneOf(v, Bys) }
	a.object(known)
	if c.Account != nil {
		a.r.accountOf(c)
	}
	if c.By == ByProgram {
		if c.Request.written() || c.Keeps != nil || !c.Expires.IsZero() || !c.Level.IsZero() {
			a.fail("is the program's, which makes its own requests and says what came of them: leave out all but by, and shared under account")
		}
		if half == companyHalf {
			a.asks(companyHalf)
		} else {
			a.asks() // it says who an agent's credential is, and keeps nothing
		}
		return c
	}
	a.request(&c.Request, half)
	if c.Request.Writes {
		a.fail("is made again and again, so it must only read: write writes: false if it does")
	}
	return c
}

func (a at) account() *Account {
	var acc Account
	a.r.accountKeys = map[string]at{"": a}
	is := func(name string, read func(at)) func(at) {
		return func(v at) { a.r.accountKeys[name] = v; read(v) }
	}
	a.object(keys{
		"id":     is("id", func(v at) { acc.ID = v.pathInto() }),
		"name":   is("name", func(v at) { acc.Name = v.pathInto() }),
		"also":   is("also", func(v at) { v.oneOrMore(8, func(v at) { acc.Also = append(acc.Also, v.pathInto()) }) }),
		"shared": is("shared", func(v at) { acc.Shared = v.flag() }),
	})
	return &acc
}

// accountOf holds what c says of an account to who looks: the file says where the
// answer has it, and a program says that itself.
func (r *reader) accountOf(c Check) {
	_, id := r.accountKeys["id"]
	if c.By == "" && !id && r.accountKeys[""].node.Kind == yaml.MappingNode {
		r.accountKeys[""].fail("needs %q", "id")
	}
	for _, name := range []string{"id", "name", "also"} {
		if v, there := r.accountKeys[name]; there && c.By == ByProgram {
			v.fail("is the program's to say: leave it out")
		}
	}
}

// SharedAccounts reports whether several agents may have one account at the vendor.
func (d *Definition) SharedAccounts() bool {
	return d.Agent != nil && d.Agent.Check != nil && d.Agent.Check.Account != nil && d.Agent.Check.Account.Shared
}
