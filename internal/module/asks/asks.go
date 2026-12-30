// Package asks says what a module asks of the company that installs it: where
// it sends requests, the secrets it is handed, what it puts in an agent's box,
// and every word of its author's that an agent reads.
//
// ONE ANSWER FOR EVERY PLACE THAT ASKS A PERSON, the command, the Integrations
// page and the store's index, so none of them leaves something out. It is
// read from the definition alone, never from what the author says about it.
package asks

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// Asks is what one version of a module asks for.
type Asks struct {
	// Hosts are the hosts its requests go to, with <region> where a program chooses a part
	// of the name by a pattern ([module.Host]). One a choice completes is
	// listed once for each answer, and what somebody types stands there by
	// its label (`<Workspace>.example.com`), beside the host of an address's default.
	Hosts []string `json:"hosts"`

	// Links are the hosts of the vendor's pages people are sent to, written as
	// Hosts are. The engine sends nothing there.
	Links []string `json:"links"`

	Secrets []Secret `json:"secrets"`

	// SignIn is what somebody of the company signs in there for, null where nobody does.
	SignIn *SignIn `json:"sign_in"`

	// People is what each of the company's people is asked for, null for nothing.
	People *People `json:"people"`

	// Box is the variables and files each agent's box gets.
	Box []string `json:"box"`

	// Git is the hosts that git in an agent's box signs in to with the agent's own
	// credential, written as Hosts are.
	Git []string `json:"git"`

	// Events are what wakes an agent. One that wakes nobody, and only tells the engine
	// something, belongs to a job.
	Events []Event `json:"events"`

	// Tools are the requests an agent can make itself.
	Tools []Tool `json:"tools"`

	// Checks are what a plan's step or an agent's watch may look at.
	Checks []Check `json:"checks"`

	// Atlas is what its program puts on the company's atlas, and Owns the kinds
	// of name there it says are the company's own (`domain`, `hostname`), which a
	// check may then ask at their public addresses.
	Atlas []AtlasPart `json:"atlas"`
	Owns  []string    `json:"owns"`

	// Servers are the vendor's own MCP servers an agent is connected to,
	// whose tools and words are the vendor's to change.
	Servers []string `json:"servers"`

	// Program is whether it brings one, which runs on the company's nodes and
	// decides what is sent to the hosts.
	Program bool `json:"program"`

	// Accounts is whether the program makes each agent an account of its own at
	// the vendor, changes what the account may do and takes it away again.
	Accounts bool `json:"accounts"`

	// AccountsChosen is whether an agent gets one only once somebody gives it one, and works
	// with the company's until then ([module.CompanyDefault]). BY ITSELF, IN AN UPDATE, it is
	// that alone: each agent that nobody chose for moves from its own account to the company's.
	AccountsChosen bool `json:"accounts_chosen"`

	// Permissions are the ones each agent is given there, one by one, as somebody
	// chooses for it.
	Permissions []Permission `json:"permissions"`

	// Ends is whether what an agent signs in with is ended at the vendor once the agent is
	// turned off or gets another: it then works nowhere, also where a person uses it too.
	Ends bool `json:"ends"`

	// Runs are the texts of the program's that a person runs or pastes at the vendor, with
	// all the rights they have there ([module.Run]).
	Runs []Run `json:"runs"`

	// Trips are what a person is sent to the vendor for, to one of Hosts or Links, so
	// that they approve there what an agent then works with.
	Trips []Trip `json:"trips"`

	// Spend is what agents may ask to spend through it, null for nothing.
	Spend *Spend `json:"spend"`

	// Jobs are the parts of the engine it answers for.
	Jobs []Job `json:"jobs"`

	// Products are the module's, each with what it asks for beside that once it is
	// connected: a host the module talks to anyway is not said again.
	Products []Product `json:"products"`

	// levels are what an agent may be given there, least first: whether an update
	// gives a tool to more agents is read in the order they had before it.
	levels []string
}

// Product is one product of a module, and what it asks for: told apart from what another
// asks for, since two of them may each have a tool called the same.
type Product struct {
	Name     string          `json:"name"`
	Title    string          `json:"title"`
	Summary  string          `json:"summary"`
	Category module.Category `json:"category"`
	Asks     Asks            `json:"asks"`
}

// Job is a part of the engine that a module answers for, whose word on it the engine takes.
type Job string

// JobChat is the company's chat, where the company names the connection for that. An agent
// that is written to there wakes and is shown at work whether or not it does.
const JobChat Job = "chat"

// JobChatThread is what was said in a thread there, which an agent is shown as its
// program tells it.
const JobChatThread Job = "chat_thread"

// JobCodeHost is the company's code: its repositories, changes and checks are read there,
// a merge or a deployment is decided on what it says, and a merge is made through it.
const JobCodeHost Job = "code_host"

// JobCodeFiles is the files of those repositories that say what runs where, which the atlas
// reads through it.
const JobCodeFiles Job = "code_files"

// JobTracker is the company's work: what is assigned and said there wakes its agents, where
// the company names the connection for that.
const JobTracker Job = "tracker"

// JobKnowledge is the company's pages: its agents search them, and read its tool skills
// there, as the module's program hands them over, where the company names the connection for
// that.
const JobKnowledge Job = "knowledge"

// AllJobs is every one.
var AllJobs = []Job{JobChat, JobChatThread, JobCodeHost, JobCodeFiles, JobTracker, JobKnowledge}

// Valid reports whether j is one this build knows.
func (j Job) Valid() bool { return slices.Contains(AllJobs, j) }

// Secret is one credential a person hands over.
type Secret struct {
	Name string `json:"name"`
	// Label is what the form calls it.
	Label string `json:"label"`
	// Agents is one for each agent, and false for one of the company's.
	Agents bool `json:"agents"`
	// Optional is one that can be left out, by itself or with another answer of the form.
	Optional bool `json:"optional"`
}

// SignIn is a person's sign-in at the vendor for the company: what goes out with it is done
// there as that person ([module.SignIn]).
type SignIn struct {
	// Label is what the form calls it, and Hint who does it and how.
	Label string          `json:"label"`
	Hint  vendortext.Text `json:"hint"`

	// Scopes are what the vendor asks them to allow, by its own names, with what every
	// level needs that an agent can be given.
	Scopes []string `json:"scopes"`

	// Optional says that it does some of its work where nobody signed in.
	Optional bool `json:"optional"`
}

// beyond is s for a version before that had known, nil where that asked for as much. One that
// a company could leave out, and can't now, is more.
func (s *SignIn) beyond(known *SignIn) *SignIn {
	if s == nil || known == nil {
		return s
	}
	more := *s
	more.Scopes = without(s.Scopes, known.Scopes, itself)
	if len(more.Scopes) == 0 && (s.Optional || !known.Optional) {
		return nil
	}
	return &more
}

// Run is a text that the program writes and a person runs or pastes at the vendor, by the
// setting it answers.
type Run struct {
	Name  string `json:"name"`
	Label string `json:"label"`

	// Text is one to paste, such as a public key. A LIST THAT DOESN'T SAY means a script,
	// which is the more to agree to.
	Text bool `json:"text"`
}

// textOf is whether what is written in l is pasted, where nothing runs it.
func textOf(l module.Language) bool {
	return slices.Contains([]module.Language{module.LanguageText, module.LanguageJSON, module.LanguageYAML}, l)
}

// Trip is one way a person is sent to the vendor and back, by what its button says.
type Trip struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// People is the account a person has at the vendor, which their seat then says and
// agents read.
type People struct {
	// Label is what the vendor calls it, and Hint how a person finds theirs.
	Label string          `json:"label"`
	Hint  vendortext.Text `json:"hint"`

	// Mention is what agents are told to write to name a person, `{id}` being the
	// account, and empty where they are told of no way.
	Mention string `json:"mention"`
}

// Spend is the account at the vendor that is billed for what agents ask to spend. An
// administrator allows each call that does, within the caps the company sets for each
// account, and nothing is spent in one that has none.
type Spend struct {
	// Label is what the vendor calls one, Hint where a person finds it, and Example one
	// nobody has.
	Label   string          `json:"label"`
	Hint    vendortext.Text `json:"hint"`
	Example string          `json:"example"`

	// Note is what to know of how the vendor spends, and empty where there is nothing.
	Note string `json:"note"`
}

// Event is one thing that wakes agents.
type Event struct {
	// Did is what happened, and Told what else an agent reads with it.
	Did  string   `json:"did"`
	Told []string `json:"told"`

	// Wakes stands for the deliveries it takes and whom each wakes, one
	// entry a way, so that two versions of an event can be told apart: it
	// has no name.
	Wakes []string `json:"wakes"`
}

// Tool is one tool, and what an agent is told it is for.
type Tool struct {
	Name   string `json:"name"`
	About  string `json:"about"`
	Writes bool   `json:"writes"`

	// Asks is which of its calls an administrator allows first.
	Asks Asking `json:"asks"`

	// From is what a person calls the least level that has it, and empty where every
	// agent does. least is that level as the definition has it.
	From  string `json:"from"`
	least string
}

// Asking is which of a tool's calls an administrator allows before they are made.
type Asking string

const (
	// AsksNobody is a tool whose every call is made at once.
	AsksNobody Asking = ""

	// AsksSome is one whose program says of each call whether it is asked.
	AsksSome Asking = "some"

	// AsksEach is one that asks for every call.
	AsksEach Asking = "each"
)

// Askings is every one, the fewer calls it holds back the earlier.
var Askings = []Asking{AsksNobody, AsksSome, AsksEach}

// Valid reports whether a is one this build knows.
func (a Asking) Valid() bool { return slices.Contains(Askings, a) }

// Said is a in a sentence, and empty where nobody is asked.
func (a Asking) Said() string {
	switch a {
	case AsksSome:
		return "Its program says which calls an administrator allows first."
	case AsksEach:
		return "An administrator allows each call."
	}
	return ""
}

// askingOf is which calls of t are held back.
func askingOf(t module.Tool) Asking {
	switch {
	case t.Asks == nil:
		return AsksNobody
	case t.By == module.ByProgram:
		return AsksSome
	}
	return AsksEach
}

// within reports whether every agent that has t could do as much with b, the tool of a
// version with those levels. One they do not hold is below them all, as none is.
func (t Tool) within(b Tool, levels []string) bool {
	return b.Name == t.Name && (b.Writes || !t.Writes) && slices.Index(Askings, t.Asks) >= slices.Index(Askings, b.Asks) &&
		slices.Index(levels, t.least) >= slices.Index(levels, b.least)
}

// Check is one thing a plan or a watch may look at.
type Check struct {
	Name  string `json:"name"`
	About string `json:"about"`
	// Said is the sentence a reading is told in.
	Said string `json:"said"`
}

// Permission is one an agent can be given.
type Permission struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// AtlasPart is one listing that goes on the atlas.
type AtlasPart struct {
	Name  string `json:"name"`
	Label string `json:"label"`

	// As is the vendor whose the entries are said to be, by its word on the
	// atlas.
	As string `json:"as"`
}

// Of is what d asks for. A product says nothing of the program: there is one, and the module
// brings it.
func Of(d *module.Definition) Asks {
	a := Asks{Hosts: hosts(d, d.Hosts), Links: hosts(d, slices.Concat(d.PageHosts(), d.MessageHost())), Secrets: secrets(d.Company, false),
		Program: d.Program != nil && d.Base == nil}.Beyond(Asks{})
	if d.Agent != nil {
		a.Secrets = append(a.Secrets, secrets(d.Agent.Party, true)...)
		for _, v := range d.Agent.Box.Env {
			a.Box = append(a.Box, v.Name)
		}
		for _, f := range d.Agent.Box.Files {
			a.Box = append(a.Box, f.Path)
		}
		if git := d.Agent.Box.Git; git != nil {
			a.Git = hosts(d, []module.Host{{Template: git.Host}})
		}
		for _, s := range d.Agent.Servers {
			a.Servers = append(a.Servers, s.Name)
		}
		a.Accounts = d.Agent.Access != nil && d.Agent.Access.By == module.ByProgram
		a.AccountsChosen = d.CompanyOr() == module.CompanyDefault
		a.Ends = d.Revokes()
	}
	for _, p := range d.Permissions() {
		a.Permissions = append(a.Permissions, Permission{Name: p.Key, Label: p.Label})
	}
	for _, s := range d.Runs() {
		a.Runs = append(a.Runs, Run{Name: s.Name, Label: s.Run.Label, Text: textOf(s.Run.Language)})
	}
	for _, t := range d.Trips() {
		a.Trips = append(a.Trips, Trip{Name: t.Name, Label: t.Label})
	}
	if k := d.SignIn(); k != nil {
		var levels []string
		for _, l := range d.Levels() {
			levels = append(levels, l.Value)
		}
		a.SignIn = &SignIn{Label: k.Label, Hint: append(vendortext.Text{}, k.SignIn.Hint...), Scopes: append([]string{}, d.Scopes(levels)...),
			Optional: k.SignIn.Optional}
	}
	if p := d.People; p != nil {
		a.People = &People{Label: p.Label, Hint: append(vendortext.Text{}, p.Hint...), Mention: p.Mention.String()}
	}
	if s := d.Spend; s != nil {
		a.Spend = &Spend{Label: s.Account.Label, Hint: append(vendortext.Text{}, s.Account.Hint...), Example: s.Account.Example, Note: s.Note}
	}
	if d.Webhook != nil {
		for _, e := range d.Webhook.Events {
			if len(e.For) > 0 {
				a.Events = append(a.Events, eventOf(e))
			}
		}
	}
	if c := d.Jobs.Chat; c != nil {
		a.Jobs = append(a.Jobs, JobChat)
		if c.Thread {
			a.Jobs = append(a.Jobs, JobChatThread)
		}
	}
	if h := d.Jobs.CodeHost; h != nil {
		a.Jobs = append(a.Jobs, JobCodeHost)
		if h.Files {
			a.Jobs = append(a.Jobs, JobCodeFiles)
		}
	}
	if d.Jobs.Tracker != nil {
		a.Jobs = append(a.Jobs, JobTracker)
	}
	if d.Jobs.Knowledge != nil {
		a.Jobs = append(a.Jobs, JobKnowledge)
	}
	for _, l := range d.Levels() {
		a.levels = append(a.levels, l.Value)
	}
	for _, t := range d.Tools {
		tool := Tool{Name: t.Name, About: t.About, Writes: t.Request.Writes, Asks: askingOf(t), least: t.From}
		if t.From != "" {
			tool.From = d.LevelLabel(t.From)
		}
		a.Tools = append(a.Tools, tool)
	}
	for _, c := range d.Checks {
		a.Checks = append(a.Checks, Check{Name: c.Name, About: c.About, Said: c.Said.String()})
	}
	for _, p := range d.Atlas.Parts {
		a.Atlas = append(a.Atlas, AtlasPart{Name: p.Name, Label: p.Label, As: string(d.AtlasVendor())})
	}
	for _, k := range d.Atlas.Owns {
		a.Owns = append(a.Owns, string(k))
	}
	for _, p := range d.Products {
		a.Products = append(a.Products, Product{Name: p.Name, Title: p.Title, Summary: p.Summary, Category: p.Category,
			Asks: Of(p).beside(a)})
	}
	return a
}

// beside is a product's a less the names its module has already, which is connected before
// the product is. ONLY WHAT IS THE SAME THING FOR BOTH, a host or a kind of name: two
// secrets or tools that are called the same are still two.
func (a Asks) beside(m Asks) Asks {
	a.Hosts, a.Links = without(a.Hosts, m.Hosts, itself), without(a.Links, m.Links, itself)
	a.Git, a.Owns = without(a.Git, m.Git, itself), without(a.Owns, m.Owns, itself)
	return a
}

func eventOf(e module.Event) Event {
	out := Event{Did: e.Did, Told: []string{}, Wakes: []string{}}
	if e.Do != "" {
		out.Told = append(out.Told, e.Do)
	}
	when := []any{}
	for _, t := range e.When {
		when = append(when, t.Path.String(), t.Is, t.Not, t.Has, t.Present)
	}
	for _, f := range e.For {
		if f.Because != "" && !slices.Contains(out.Told, f.Because) { // Two ways may say the same.
			out.Told = append(out.Told, f.Because)
		}
		way, _ := json.Marshal([]any{when, f.Account.String(), f.Mention.String(), f.As.String(), f.Except.String(),
			f.Project.String(), f.Space.String(), f.Agent.String(), f.Followers, f.Addressee, f.Otherwise}) // Words and flags always encode.
		sum := sha256.Sum256(way)
		out.Wakes = append(out.Wakes, hex.EncodeToString(sum[:8]))
	}
	return out
}

// Beyond is what a asks for that before did not: what an update has to be
// agreed to for.
//
// WHAT IT CAN DO OR REACH, never how it is worded ([Asks.Reworded]). Words steer
// an agent only towards what was agreed to, and a question at every new wording
// teaches people to answer without reading it.
func (a Asks) Beyond(before Asks) Asks {
	people, spend := a.People, a.Spend
	if before.People != nil {
		people = nil
	}
	if before.Spend != nil {
		spend = nil
	}
	// EVERY LIST IS ONE, never null: a page draws each without asking first.
	return Asks{
		People:  people,
		Spend:   spend,
		SignIn:  a.SignIn.beyond(before.SignIn),
		Hosts:   without(a.Hosts, before.Hosts, itself),
		Links:   without(a.Links, before.Links, itself),
		Secrets: without(a.Secrets, before.Secrets, func(s Secret) string { return fmt.Sprint(s.Name, s.Agents) }),
		Box:     without(a.Box, before.Box, itself),
		Git:     without(a.Git, before.Git, itself),
		Events:  newEvents(a.Events, before.Events),
		// ONE THAT READ BEFORE AND WRITES NOW is new, and not the reverse. So is one that
		// asks about fewer calls, and one that agents of a lower level have now.
		Tools: slices.DeleteFunc(append([]Tool{}, a.Tools...), func(t Tool) bool {
			return slices.ContainsFunc(before.Tools, func(b Tool) bool { return t.within(b, before.levels) })
		}),
		Checks:  without(a.Checks, before.Checks, func(c Check) string { return c.Name }),
		Atlas:   without(a.Atlas, before.Atlas, func(p AtlasPart) string { return p.Name + " " + p.As }),
		Owns:    without(a.Owns, before.Owns, itself),
		Servers: without(a.Servers, before.Servers, itself),
		// ANOTHER PROGRAM CAN DO WHAT THE LAST ONE COULD: send to its hosts.
		Program: a.Program && !before.Program,
		Ends:    a.Ends && !before.Ends,

		// WHOSE ACCOUNT AN AGENT WORKS WITH that nobody chose for: its own is more than none,
		// and the company's may reach more than its own did.
		Accounts:       a.Accounts && (!before.Accounts || before.AccountsChosen && !a.AccountsChosen),
		AccountsChosen: a.AccountsChosen && !before.AccountsChosen,

		Permissions: without(a.Permissions, before.Permissions, func(p Permission) string { return p.Name }),
		// ONE THAT WAS PASTED AND IS RUN NOW is new, and not the reverse.
		Runs: slices.DeleteFunc(append([]Run{}, a.Runs...), func(r Run) bool {
			return slices.ContainsFunc(before.Runs, func(b Run) bool { return b.Name == r.Name && (r.Text || !b.Text) })
		}),
		Trips:    without(a.Trips, before.Trips, func(t Trip) string { return t.Name }),
		Jobs:     without(a.Jobs, before.Jobs, func(j Job) string { return string(j) }),
		Products: newProducts(a.Products, before.Products),
	}
}

// None reports that nothing is asked for.
func (a Asks) None() bool {
	return !a.Program && !a.Accounts && !a.AccountsChosen && !a.Ends && a.People == nil && a.Spend == nil && a.SignIn == nil && len(a.Hosts)+len(a.Links)+len(a.Secrets)+len(a.Box)+len(a.Git)+len(a.Events)+len(a.Tools)+len(a.Checks)+len(a.Atlas)+len(a.Owns)+
		len(a.Servers)+len(a.Jobs)+len(a.Permissions)+len(a.Runs)+len(a.Trips)+len(a.Products) == 0
}

func itself(s string) string { return s }

func without[T any](all, known []T, key func(T) string) []T {
	out := []T{}
	for _, v := range all {
		if !slices.ContainsFunc(known, func(k T) bool { return key(k) == key(v) }) {
			out = append(out, v)
		}
	}
	return out
}

// newEvents are those of all that wake somebody in a way none of known does.
func newEvents(all, known []Event) []Event {
	var held []string
	for _, e := range known {
		held = append(held, e.Wakes...)
	}
	out := []Event{}
	for _, e := range all {
		if slices.ContainsFunc(e.Wakes, func(w string) bool { return !slices.Contains(held, w) }) {
			out = append(out, e)
		}
	}
	return out
}

// newProducts are those of all that known has not, and of any other what it asks for beyond
// what it did there.
func newProducts(all, known []Product) []Product {
	out := []Product{}
	for _, p := range all {
		before, there := productOf(known, p.Name)
		if p.Asks = p.Asks.Beyond(before.Asks); !there || !p.Asks.None() {
			out = append(out, p)
		}
	}
	return out
}

func productOf(all []Product, name string) (Product, bool) {
	i := slices.IndexFunc(all, func(p Product) bool { return p.Name == name })
	if i < 0 {
		return Product{}, false
	}
	return all[i], true
}

// Rewording is one tool, check or event whose words an update changes, or the way
// agents name a person.
type Rewording struct {
	// Of is the tool's or the check's name, what happened as the update says it, or
	// what a person's account is called, with the product before it where it is one's.
	Of  string   `json:"of"`
	Was []string `json:"was"`
	Now []string `json:"now"`
}

// Reworded is what an update tells agents in other words than before. What
// [Asks.Beyond] names is not in it, since its words are read there.
func (a Asks) Reworded(before Asks) []Rewording {
	out, beyond := []Rewording{}, a.Beyond(before)
	for _, t := range a.Tools {
		i := slices.IndexFunc(before.Tools, func(b Tool) bool { return b.Name == t.Name })
		if i >= 0 && before.Tools[i].About != t.About && !slices.Contains(beyond.Tools, t) {
			out = append(out, Rewording{Of: t.Name, Was: []string{before.Tools[i].About}, Now: []string{t.About}})
		}
	}
	for _, c := range a.Checks {
		i := slices.IndexFunc(before.Checks, func(b Check) bool { return b.Name == c.Name })
		if i >= 0 && before.Checks[i] != c {
			out = append(out, Rewording{Of: c.Name, Was: before.Checks[i].words(), Now: c.words()})
		}
	}
	if a.People != nil && before.People != nil && a.People.Mention != before.People.Mention {
		out = append(out, Rewording{Of: a.People.Label, Was: before.People.words(), Now: a.People.words()})
	}
	for _, e := range a.Events {
		i := slices.IndexFunc(before.Events, func(b Event) bool {
			return slices.ContainsFunc(b.Wakes, func(w string) bool { return slices.Contains(e.Wakes, w) })
		})
		if i < 0 || slices.ContainsFunc(beyond.Events, func(n Event) bool { return slices.Equal(n.Wakes, e.Wakes) }) {
			continue
		}
		was := append([]string{before.Events[i].Did}, before.Events[i].Told...)
		if now := append([]string{e.Did}, e.Told...); !slices.Equal(was, now) {
			out = append(out, Rewording{Of: e.Did, Was: was, Now: now})
		}
	}
	for _, p := range a.Products {
		if was, there := productOf(before.Products, p.Name); there {
			for _, r := range p.Asks.Reworded(was.Asks) {
				r.Of = p.Title + ": " + r.Of
				out = append(out, r)
			}
		}
	}
	return out
}

// words are the author's words of c that somebody reads.
func (c Check) words() []string {
	return slices.DeleteFunc([]string{c.About, c.Said}, func(s string) bool { return s == "" })
}

// words are the author's words of p that agents read.
func (p People) words() []string {
	return slices.DeleteFunc([]string{p.Mention}, func(s string) bool { return s == "" })
}

func secrets(p module.Party, agents bool) []Secret {
	var out []Secret
	for _, s := range p.Settings {
		if s.Kind == module.SettingSecret {
			out = append(out, Secret{Name: s.Name, Label: s.Label, Agents: agents, Optional: s.Optional || s.Only != nil})
		}
	}
	return out
}

// hosts writes out every host that list, one of d's, can come to.
func hosts(d *module.Definition, list []module.Host) []string {
	var out []string
	for _, h := range list {
		answers := []map[string]string{{}}
		for _, place := range h.Places() {
			if l := h.Label(place); l != nil && len(l.OneOf) > 0 {
				answers = each(answers, place, l.OneOf)
				continue
			}
			answers = answer(d, place, answers)
		}
		for _, given := range answers {
			host, err := h.Fill(func(place string) (string, error) {
				if l := h.Label(place); l != nil {
					return cmp.Or(given[place], "<"+l.Name+">"), nil
				}
				return stands(d, place, given)
			})
			if err == nil && !slices.Contains(out, host) {
				out = append(out, host)
			}
		}
	}
	return out
}

// answer is every one of answers with each way to answer what decides place: a
// choice, and before it the setting that says whether it is asked.
func answer(d *module.Definition, place string, answers []map[string]string) []map[string]string {
	setting, _ := d.Find(place)
	if setting == nil {
		return answers
	}
	half, _, _ := strings.Cut(place, ".")
	if setting.Only != nil {
		answers = answer(d, half+"."+setting.Only.Setting, answers)
	}
	var options []string
	switch setting.Kind {
	case module.SettingToggle:
		options = []string{"true", "false"}
	case module.SettingChoice:
		for _, o := range setting.Options {
			options = append(options, o.Value)
		}
	case module.SettingURL:
		// THE DEFAULT IS THE AUTHOR'S CHOICE, so its host is named as one written out is:
		// an update that moves it takes the company's key along.
		if setting.Default == "" {
			return answers
		}
		options = []string{setting.Default, typed(setting)}
	default:
		return answers
	}
	name := half + "." + setting.Name
	// ONCE, however many places read it: one answer fills them all.
	if _, answered := answers[0][name]; answered {
		return answers
	}
	return each(answers, name, options)
}

// each is every one of answers with each of options as name.
func each(answers []map[string]string, name string, options []string) []map[string]string {
	var next []map[string]string
	for _, given := range answers {
		for _, o := range options {
			one := maps.Clone(given)
			one[name] = o
			next = append(next, one)
		}
	}
	return next
}

// errNothing is a place an answer leaves empty, so no request goes there.
var errNothing = errors.New("nothing stands here")

// stands is what stands at a place of a host once given is answered: what
// somebody types stands there by its label.
func stands(d *module.Definition, place string, given map[string]string) (string, error) {
	if _, kept := d.Find(place); kept != nil {
		return "<" + cmp.Or(kept.Label, place) + ">", nil // Whatever part of it: nobody has it yet.
	}
	v, ok, err := d.Value(place, func(name string) (any, bool, error) {
		if o, ok := given[name]; ok {
			return o, true, nil
		}
		if setting, _ := d.Find(name); setting != nil {
			return typed(setting), true, nil
		}
		return "<" + name + ">", true, nil
	})
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errNothing
	}
	text := fmt.Sprint(v)
	if u, err := url.Parse(text); err == nil && u.Host != "" {
		text = strings.ToLower(u.Host)
	}
	return text, nil
}

// typed is how an answer that somebody types is written.
func typed(s *module.Setting) string { return "<" + s.Label + ">" }

// HostSaid is one of a's hosts as a person is told of it: a whole address that somebody
// types has no name before they do.
func HostSaid(host string) string {
	label, opens := strings.CutPrefix(host, "<")
	label, closes := strings.CutSuffix(label, ">")
	if !opens || !closes || strings.ContainsAny(label, "<>") {
		return host
	}
	return "the address you give as " + label
}
