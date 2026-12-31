package module

import (
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Event is one thing the vendor tells of: which deliveries it is, whom it
// wakes, and what that agent is told. The first event whose condition holds
// is the one a delivery is; one that fits none is dropped.
type Event struct {
	When Condition

	// Fetch is [ByProgram] where the program looks up more about the event, for a vendor
	// that leaves the words out of what it sends: all that is said below may then read
	// `fetched.<path>`, but for When, By and Tells. Those have to stand in the delivery,
	// since what is fetched may not be there: the vendor can be away, or refuse.
	Fetch By

	// Did is what happened, as a sentence, and Do what to do about it. They
	// are the definition's own words, shown when the module is installed. No
	// place may stand in either, so a vendor's words never become an
	// instruction.
	Did string
	Do  string

	// For is whom it wakes. Each entry adds its agents; an agent that two of
	// them name is told the first one's reason. Empty is nobody, for an event
	// that Tells.
	For []Audience

	// Tells is what it says to the engine itself.
	Tells Tells

	// By is the account that acted, and zero where the file says `nobody`. An
	// agent's own act does not wake it, unless TellAuthor says that it is
	// news to them too. The file always says one or the other: an author who
	// forgot it would have written an agent that answers itself for ever.
	By         Value
	TellAuthor bool

	// ByName is what whoever acted goes by at the vendor, for an account that is an id: an
	// agent is told it of somebody the company doesn't know. Zero where the file has none.
	ByName Value

	// Follows is for how long the agent that acted hears what else happens to what the
	// event is about, as one of the Followers, and zero for not at all: who comments "yours,
	// Bo" has let go of it. Agents that an entry names hear it for [MostFollows] either way.
	Follows time.Duration

	// About is what it belongs to: events about one thing are handled
	// together, and find the run already working on it. Zero for a message in
	// the app's chat, where Chat says it.
	About Value
	Chat  *ChatPlace

	Title Value
	Link  Value

	// Text is what somebody wrote, and Writer who did, which is often not
	// who acted; of a comment and a message in the chat it is, so the file need not say it.
	// Whole says that Text is the thing's whole text again, so of several
	// events only the newest copy is shown, and Writer counts only where it is By too: whoever
	// else has changed the text since, the vendor doesn't say.
	Text   Value
	Writer Value
	Whole  bool

	// Comment says that Text is a comment that By has just written, and what it is on. Nil
	// for every other event.
	Comment *Comment

	// Work is the item it is about: the turn it wakes is charged to that. Zero for
	// an event about none.
	Work WorkItem

	Facts []Fact

	// Commit is the commit it is about, by its whole id: what a failed check ran on. Of an
	// agent's runs at work, the event goes to the one that made that commit.
	Commit Value

	// Answer is the module's tool that answers here, its arguments filled
	// from the delivery.
	Answer *Answer
}

// WorkItem is where an event says which ticket, issue or task it is about.
type WorkItem struct {
	// ID is what the vendor's own events call it, whatever it is renamed or moved
	// to, Key what people call it and Project what the project it is in is called.
	ID      Value
	Key     Value
	Project Value
}

// Audience is one way an event names agents.
type Audience struct {
	// Account is where the vendor's name for an account stands, one or many.
	Account Value

	// Mention is a text to look for mentions in, and As how one is written
	// there. It names the agent by its account at the vendor, which is its
	// name there (`@{account}`) or its id (`<@{id}>`), or, where people write
	// its name in the company instead, by its handle (`agent:{handle}`).
	Mention Value
	As      Template

	// Except is where those stand that were named before, for a vendor that
	// repeats the whole list when one is added: the accounts, or the text as
	// it was.
	Except Path

	// Project is where the message names the project it is about, and Space the page
	// space. Each names the lead of the unit, or the seat, that has it in the
	// company, and nobody where two could be meant. It hears of this event, and is no
	// follower by it.
	Project Value
	Space   Value

	// Followers are the agents named in this conversation before, assigned
	// to it, or that acted in it. The engine remembers them.
	Followers bool

	// Addressee is the agent whose own address the delivery came to.
	Addressee bool

	// Agent is a setting that holds an agent.
	Agent Template

	// Because is why it reaches them, to them: "You were assigned".
	Because string

	// Waits says that somebody waits for this agent's answer. On Followers
	// it holds for those that an entry which waits has named, not for those
	// that only acted: agents that answer in one place would else owe each
	// other an answer for ever.
	Waits bool

	// Otherwise makes the entry count only where none before it named anybody
	// of this company: an agent, or a person by the account they wrote down.
	Otherwise bool
}

// Tells is what an event says to one of the [Jobs]. Its zero value is nothing.
type Tells struct {
	// Change is a change at the code host that was merged or closed: what waits for
	// it goes on now, and not when the engine looks next.
	Change *Settled

	// Page is a page of the wiki that is another than it was: the engine reads it back
	// where it may hold a tool skill.
	Page *Written
}

// Settled is a change by the address of its page, how it ended, and when ([Moment]): the
// webhook's own time where this is zero.
type Settled struct {
	Address Value
	State   SettledState
	At      Value
}

// SettledState is how a change ends.
type SettledState string

// The two ways.
const (
	SettledMerged SettledState = "merged"
	SettledClosed SettledState = "closed"
)

// SettledStates is both.
var SettledStates = []SettledState{SettledMerged, SettledClosed}

// Valid reports whether s is one of them.
func (s SettledState) Valid() bool { return slices.Contains(SettledStates, s) }

// Fact is a short pair shown with an event.
type Fact struct {
	Name  string
	Value Value
}

// Comment is an event that is a comment: somebody has written it, and nothing else happened.
//
// WHAT IT SAYS IS ITS WRITER'S WORDS. A run at work is handed them as such, and those of
// whom it works for, or of who leads its agent, before anybody else's. Of any other event it
// is told as something that happened, whoever caused it: a review that asks for changes says
// more than its text, and of a text that was edited nobody knows who wrote which part.
type Comment struct {
	// Part is the part of its thing that it was written on, such as a file and a line, and
	// zero for one on the whole.
	Part Value

	// Unnamed holds where it is on one part and the message doesn't say which: its reader is
	// told to look. Empty for a vendor that always says.
	Unnamed Condition
}

// CommitFact is the fact that an event's commit is shown as, beside its own ([Event.Facts]).
const CommitFact = "Commit"

// Answer is a tool of the module and what it is called with.
type Answer struct {
	With string
	Args []Given
}

// Given is one argument taken from the delivery.
type Given struct {
	Name string
	From Value
}

// MostFollows is how long an agent hears of a thing that has gone quiet, and what
// [Event.Follows] is where the file doesn't say. It is how long the engine keeps who is in a
// conversation at all (coord.FollowRetention).
const MostFollows = 90 * 24 * time.Hour

// leastFollows is the shortest a file may say, since what is over within the hour is as well
// `false`.
const leastFollows = time.Hour

const (
	maxAudience = 12
	maxFacts    = 12
	maxSentence = 200
	maxDo       = 600
)

func (a at) event() Event {
	e := Event{Follows: MostFollows}
	var fetch at
	before := len(a.r.fetched)
	has := a.object(keys{
		"when": func(v at) {
			v.unfetched("and it is asked only once the event is known: hold the delivery itself to something",
				func() { e.When = v.condition() })
		},
		"fetch": func(v at) {
			fetch = v
			v.object(keys{"by": func(v at) { e.Fetch = oneOf(v, Bys) }}, "by")
			v.asks()
		},
		"did": func(v at) { e.Did = v.sentence(maxSentence) },
		"do":  func(v at) { e.Do = v.sentence(maxDo) },
		"for": func(v at) { v.oneOrMore(maxAudience, func(v at) { e.For = append(e.For, v.audience()) }) },
		"tells": func(v at) {
			v.unfetched("and the engine takes this from the delivery before anything is fetched", func() { e.Tells = v.tells() })
		},
		"by":          func(v at) { e.By, e.ByName = v.actor() },
		"tell_author": func(v at) { e.TellAuthor = v.flag() },
		"follows":     func(v at) { e.Follows = v.follows() },
		"about":       func(v at) { e.About = v.value() },
		"chat":        func(v at) { e.Chat = v.chatPlace() },
		"title":       func(v at) { e.Title = v.value() },
		"link":        func(v at) { e.Link = v.value() },
		"text":        func(v at) { e.Text = v.value() },
		"writer":      func(v at) { e.Writer = v.value() },
		"whole":       func(v at) { e.Whole = v.flag() },
		"comment":     func(v at) { e.Comment = v.comment() },
		"work":        func(v at) { e.Work = v.work() },
		"facts": func(v at) {
			pairs := v.pairs()
			if len(pairs) > maxFacts {
				v.fail("has %d entries, and %d is the most", len(pairs), maxFacts)
				return
			}
			for _, p := range pairs {
				e.Facts = append(e.Facts, Fact{Name: p.name.phrase(maxLabel), Value: p.value.value()})
			}
		},
		"commit": func(v at) { e.Commit = v.value() },
		"answer": func(v at) { e.Answer = v.answer() },
	}, "when", "did")
	reads := a.r.fetched[before:]
	a.r.fetched = a.r.fetched[:before]
	switch {
	case e.Fetch == "":
		for _, f := range reads {
			f.fail("reads what the program fetched, and nothing is for this event: add fetch: {by: %s}", ByProgram)
		}
	case !has["for"]:
		fetch.fail("is for an event that wakes nobody: leave it out")
	case len(reads) == 0:
		fetch.fail("is read by nothing: write fetched.<name> where the event says what was fetched")
	}
	switch {
	case has["chat"]:
		a.needs(has, "for", "by")
	case has["for"] || !has["tells"]:
		a.needs(has, "for", "by", "about")
	}
	switch {
	case has["chat"] && has["about"]:
		a.fail("has an about beside its chat, which already says what the message belongs to: leave about out")
	case has["chat"] && has["facts"]:
		a.fail("has facts beside its chat, and a message there is told by its words alone: leave facts out")
	case has["commit"] && (has["chat"] || !has["for"]):
		a.fail("has a commit, by which the engine finds the run of an agent's that the event is for: commit goes with for, " +
			"and not beside chat")
	case has["commit"] && slices.ContainsFunc(e.Facts, func(f Fact) bool { return strings.EqualFold(f.Name, CommitFact) }):
		a.fail("has a fact %s beside its commit, which is shown as that fact already: leave the fact out", CommitFact)
	case has["comment"] && (has["chat"] || has["whole"] || has["commit"]):
		a.fail("is a comment: leave out chat, whose messages are comments already, whole, which is for a text that was changed, " +
			"and commit, by which a failed check finds its run")
	case has["comment"] && (!has["text"] || len(e.For) == 0 || e.By.IsZero()):
		a.fail("is a comment, and it needs for, text, and a by that is not nobody: whoever acted wrote it")
	case e.Text.IsZero() && (!e.Writer.IsZero() || e.Whole):
		a.fail("has a writer, or is whole, of a text it does not have")
	case e.TellAuthor && e.By.IsZero():
		a.fail("tells its author, and says that nobody is named")
	case has["follows"] && (len(e.For) == 0 || e.By.IsZero()):
		a.fail("says for how long whoever acted follows it, and names nobody who did: follows goes with for, and with a by " +
			"that is not nobody")
	case len(e.For) > 0 && e.For[0].Otherwise:
		a.fail("begins with an entry that counts only after another")
	}
	if (e.Chat != nil || e.Comment != nil) && !e.Text.IsZero() && e.Writer.IsZero() {
		e.Writer = e.By
	}
	return e
}

// follows reads for how long whoever acted follows: a length of time, or the word for not
// at all.
func (a at) follows() time.Duration {
	a.r.following = append(a.r.following, a)
	switch s, ok := a.scalar(); {
	case !ok || s == "false":
		return 0
	case a.node.Tag == "!!bool":
		a.fail("must be false, or for how long whoever acted follows it, such as 168h: %s is what it is if you leave it out", MostFollows)
		return 0
	}
	return a.span(leastFollows, MostFollows)
}

// comment reads `true`, or what the comment is on.
func (a at) comment() *Comment {
	var c Comment
	if !a.isMapping() {
		if s, ok := a.scalar(); ok && s != "true" {
			a.fail("must be true, or say what it is on: {part: <a value>}. For an event that is none, leave it out")
		}
		return &c
	}
	a.object(keys{
		"part":    func(v at) { c.Part = v.value() },
		"unnamed": func(v at) { c.Unnamed = v.condition() },
	})
	return &c
}

func (a at) work() WorkItem {
	var w WorkItem
	a.object(keys{
		"id":      func(v at) { w.ID = v.value() },
		"key":     func(v at) { w.Key = v.value() },
		"project": func(v at) { w.Project = v.value() },
	}, "id")
	return w
}

func (a at) tells() Tells {
	var t Tells
	a.object(keys{
		"change": func(v at) {
			t.Change = &Settled{}
			v.object(keys{
				"address": func(v at) { t.Change.Address = v.value() },
				"state":   func(v at) { t.Change.State = oneOf(v, SettledStates) },
				"at":      func(v at) { t.Change.At = v.value() },
			}, "address", "state")
			a.r.told = append(a.r.told, v)
			if t.Change.At.IsZero() {
				a.r.timeless = append(a.r.timeless, v)
			}
		},
		"page": func(v at) { t.Page = v.written() },
	})
	if t == (Tells{}) {
		a.fail("tells nothing: write change or page, or leave it out")
	}
	return t
}

// actor reads who acted: an account, alone or beside the name its owner goes by, or the word
// for a vendor that names nobody. THE NAME MAY BE FETCHED, since only the account decides
// whom the event wakes.
func (a at) actor() (account, name Value) {
	if a.node.Kind == yaml.ScalarNode && a.node.Value == Nobody {
		return Value{}, Value{}
	}
	read := func(v at) {
		v.r.accounts = append(v.r.accounts, v)
		v.unfetched("and who acted has to stand in the delivery: an agent whose own act nobody knows would wake itself",
			func() { account = v.value() })
	}
	if !a.isMapping() {
		read(a)
		return account, name
	}
	a.object(keys{"account": read, "name": func(v at) { name = v.value() }}, "account", "name")
	return account, name
}

// sentence is the definition's own words, which hold no place.
func (a at) sentence(limit int) string {
	s := a.phrase(limit)
	for i := range len(s) {
		if s[i] == '{' || s[i] == '}' {
			a.fail("is a sentence of the module's own and takes nothing from the message: use title, text or facts")
			return ""
		}
	}
	return s
}

func (a at) audience() Audience {
	var u Audience
	if !a.isMapping() {
		u.Account = a.value()
		a.r.accounts = append(a.r.accounts, a)
		return u
	}
	a.object(keys{
		"account": func(v at) { u.Account = v.value(); a.r.accounts = append(a.r.accounts, v) },
		"mention": func(v at) { u.Mention = v.value() },
		"as": func(v at) {
			u.As = v.template(maxLabel, spot{half: companyHalf, own: []string{"account", "id", "handle"}})
		},
		"except":    func(v at) { u.Except = v.pathInto() },
		"project":   func(v at) { u.Project = v.value() },
		"space":     func(v at) { u.Space = v.value() },
		"followers": func(v at) { u.Followers = v.flag() },
		"addressee": func(v at) { u.Addressee = v.flag(); a.r.addressed = append(a.r.addressed, v) },
		"agent":     func(v at) { u.Agent = v.template(maxLabel, spot{half: companyHalf, agentName: true, alone: true}) },
		"because":   func(v at) { u.Because = v.sentence(maxSentence) },
		"waits":     func(v at) { u.Waits = v.flag() },
		"otherwise": func(v at) { u.Otherwise = v.flag() },
	})
	ways := 0
	for _, has := range []bool{!u.Account.IsZero(), !u.Mention.IsZero(), !u.Project.IsZero(), !u.Space.IsZero(),
		u.Followers, u.Addressee, !u.Agent.IsZero()} {
		if has {
			ways++
		}
	}
	byAccount := slices.ContainsFunc(u.As.Places(), func(place string) bool { return place == "account" || place == "id" })
	if byAccount {
		a.r.accounts = append(a.r.accounts, a)
	}
	switch {
	case ways != 1:
		a.fail("names agents in one way: account, mention, project, space, followers, addressee or agent")
	case u.Mention.IsZero() != u.As.IsZero():
		a.fail("needs both mention, a text, and as, how a mention is written in it")
	case !u.As.IsZero() && !byAccount && !slices.Contains(u.As.Places(), "handle"):
		a.fail("has an as that names nobody: it needs {account}, {id} or {handle}")
	case !u.Except.IsZero() && u.Account.IsZero() && u.Mention.IsZero():
		a.fail("has an except, which goes with account or mention")
	}
	return u
}

func (a at) answer() *Answer {
	var an Answer
	a.object(keys{
		"with": func(v at) { an.With = v.phrase(MaxName) },
		"args": func(v at) {
			v.named(maxFields, func(name string, v at) { an.Args = append(an.Args, Given{Name: name, From: v.value()}) })
		},
	}, "with")
	a.r.answers = append(a.r.answers, answered{at: a, answer: &an})
	return &an
}
