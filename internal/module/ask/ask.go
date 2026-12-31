package ask

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"hash/maphash"
	"io"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/redact"
)

var log = logging.Get("module.ask")

// Do is what a program is asked.
type Do string

// The questions.
const (
	// DoCompany is whether what the company gave works ([Asker.Company]).
	DoCompany Do = "company"

	// DoWebhook is that the vendor sends its events here, or no longer
	// ([Asker.KeepWebhook], [Asker.RemoveWebhook]).
	DoWebhook Do = "webhook"

	// DoDraw is the text a person runs at the vendor, from what the form holds
	// ([Asker.Draw]).
	DoDraw Do = "draw"

	// DoTool is an agent's call of a tool ([Asker.Tool]), and DoPlan what a call would
	// change of one that asks an administrator ([Asker.Plan]).
	DoTool Do = "tool"
	DoPlan Do = "plan"

	// DoCheck is one reading for a plan or a watch ([Asker.Check]), and DoHolds
	// whether the credential may make it ([Asker.Holds]).
	DoCheck Do = "check"
	DoHolds Do = "check_holds"

	// DoAtlas is one part of what the company has at the vendor ([Asker.Atlas]).
	DoAtlas Do = "atlas"

	// DoOptions is what an agent can be given now ([Asker.Offer]).
	DoOptions Do = "options"

	// DoAccounts is what each agent has at the vendor ([Asker.Accounts]).
	DoAccounts Do = "accounts"

	// DoChange is one step of a change to an agent's account ([Asker.Change]).
	DoChange Do = "change"

	// DoTrip is where a person is sent whom a change waits for ([Asker.Trip]), and
	// DoTripBack what came of it once they are back ([Asker.TripBack]).
	DoTrip     Do = "trip"
	DoTripBack Do = "trip_back"

	// DoChatThread is what was said in a thread people talk in there ([Asker.ChatThread]).
	DoChatThread Do = "chat_thread"

	// The company's code, each as one agent: how a change stands ([Asker.CodeChange]), the
	// checks of a commit ([Asker.CodeChecks]), whether one commit holds another
	// ([Asker.CodeContains]), a merge ([Asker.CodeMerge]), and what there is to choose from
	// ([Asker.CodeRepositories], [Asker.CodeBranches]).
	DoCodeChange       Do = "code_change"
	DoCodeChecks       Do = "code_checks"
	DoCodeContains     Do = "code_contains"
	DoCodeMerge        Do = "code_merge"
	DoCodeRepositories Do = "code_repositories"
	DoCodeBranches     Do = "code_branches"

	// A repository's files, for the atlas: where a branch is ([Asker.CodeCommit]), what a
	// commit's tree has ([Asker.CodeFiles]) and what is in one of its files
	// ([Asker.CodeFile]).
	DoCodeCommit Do = "code_commit"
	DoCodeFiles  Do = "code_files"
	DoCodeFile   Do = "code_file"

	// DoProjects is which of the company's projects its tracker has ([Asker.Lacking]).
	DoProjects Do = "tracker_projects"

	// DoSearchPages is a search of the company's wiki ([Asker.SearchPages]), DoListPages
	// the pages of a space there ([Asker.Pages]), DoReadPages what some of them say
	// ([Asker.ReadPages]), and DoSpaces which of the company's spaces it has
	// ([Asker.LackingSpaces]). DoWritePage writes one there for an administrator
	// ([Asker.WritePage]), and DoDeletePage takes one away ([Asker.DeletePage]).
	DoSearchPages Do = "knowledge_search"
	DoListPages   Do = "knowledge_pages"
	DoReadPages   Do = "knowledge_read"
	DoSpaces      Do = "knowledge_spaces"
	DoWritePage   Do = "knowledge_write"
	DoDeletePage  Do = "knowledge_delete"

	// DoMissed is what the vendor tried to deliver ([Asker.Missed]), and DoResend that it
	// tries one of them again ([Asker.Resend]).
	DoMissed Do = "missed"
	DoResend Do = "resend"

	// DoFetch is what an event leaves out ([Asker.Fetch]).
	DoFetch Do = "fetch"
)

// Dos is every question.
var Dos = []Do{DoCompany, DoWebhook, DoDraw, DoTool, DoPlan, DoCheck, DoHolds, DoAtlas, DoOptions, DoAccounts, DoChange, DoTrip, DoTripBack,
	DoChatThread,
	DoCodeChange, DoCodeChecks, DoCodeContains, DoCodeMerge, DoCodeRepositories, DoCodeBranches,
	DoCodeCommit, DoCodeFiles, DoCodeFile, DoProjects,
	DoSearchPages, DoListPages, DoReadPages, DoSpaces, DoWritePage, DoDeletePage, DoMissed, DoResend, DoFetch}

// Valid reports whether d is one this build asks.
func (d Do) Valid() bool { return slices.Contains(Dos, d) }

// Runner runs a program: a [host.Host], or a test's own.
type Runner interface {
	Run(ctx context.Context, p host.Program, question json.RawMessage, calls protocol.Calls) (json.RawMessage, error)

	// Prepare waits until p can be run, or ctx ends.
	Prepare(ctx context.Context, p host.Program) error
}

// Sender sends what a program asks for: a [call.Caller], or what answers from a recording.
type Sender interface {
	// Pass sends r, and answers whatever the vendor said ([call.Caller.Pass]).
	Pass(ctx context.Context, r call.Passed) (*call.Answer, error)

	// SignsForAgent reports whether what is called as signs with an agent's own.
	SignsForAgent(as string) bool

	// SignedIn is how the sign-in stands that fills a place, nil for none.
	SignedIn(ctx context.Context, place string) (*call.SignIn, error)
}

// Keeper seals a value the program brought, under the definition's name for it:
// agent's own, or the company's where agent is empty. The value is there for good once
// it returns. One question calls it for one value at a time.
type Keeper func(ctx context.Context, agent, name, value string) error

// Options are what an [Asker] is made of.
type Options struct {
	Definition *module.Definition

	// Connection is the key under `integrations` the questions are about.
	Connection string

	// Program is the module's, as Runner takes it.
	Program host.Program
	Runner  Runner

	// Sender sends the program's requests, and Stored gives what stands in a
	// place, both as for a definition's own ([call.Options]).
	Sender Sender
	Stored func(ctx context.Context, agent, place string) (any, bool, error)

	// Addresses are this deployment's for an agent, nil where there are none.
	Addresses func(agent string) Addresses

	// Agents are those whose accounts a program can look with that sees as them
	// ([module.Program.AsAgents]), in the company's order, and nil for any other. all is
	// false where one more is on whose account is not known. It fails where none is yet.
	Agents func() (handles []string, all bool, err error)

	// Access is what the company gives an agent now, and who it works as, for a call of a tool: a program whose
	// vendor doesn't narrow the agent has to. Nil is for a definition without such a tool or
	// without an access.
	Access func(handle string) (As, Access, error)

	// Files finds the file that agent named in a call, as far as they may read it, and
	// reads nothing of it. Its error is a [*growth.Refusal] where they may not or there is
	// none. Nil is for a definition without a tool that takes one.
	Files func(ctx context.Context, agent, named string) (*File, error)
}

// ErrNobody is that no agent is on whose account a program could look with.
var ErrNobody = errors.New("no agent is on there, and the module looks with the agents' own accounts")

// ErrUnread is that agents are on whose accounts it could look with, and none can be used now:
// this node has read none yet, or each was turned off there.
var ErrUnread = errors.New("no account of an agent that is on there can be used now")

// Asker asks the program of one connection's module. It is safe for concurrent use.
type Asker struct {
	Options
	state state
	seed  maphash.Seed // of [Question].with
	now   func() time.Time
}

// New makes an asker.
func New(o Options) (*Asker, error) {
	if o.Definition == nil || o.Definition.Program == nil {
		return nil, errors.New("ask: the module has no program")
	}
	// A nil caller is a sender that is there, and none all the same.
	if caller, is := o.Sender.(*call.Caller); is && caller == nil {
		o.Sender = nil
	}
	if o.Connection == "" || o.Runner == nil || o.Sender == nil || o.Stored == nil {
		return nil, errors.New("ask: an asker needs the connection's name, what runs its program, what sends its requests " +
			"and what is stored for it")
	}
	if o.Definition.Program.AsAgents && o.Agents == nil {
		return nil, errors.New("ask: the program looks as the company's agents, and nothing says who they are")
	}
	if o.Access == nil && o.Definition.Agent != nil && o.Definition.Agent.Access != nil &&
		slices.ContainsFunc(o.Definition.Tools, func(t module.Tool) bool { return t.By == module.ByProgram }) {
		return nil, errors.New("ask: the module's tools do what an agent may, and nothing says what that is")
	}
	if o.Files == nil && slices.ContainsFunc(o.Definition.Tools, func(t module.Tool) bool { return t.TakesFile() }) {
		return nil, errors.New("ask: a tool of the module's takes a file, and nothing finds one")
	}
	return &Asker{Options: o, seed: maphash.MakeSeed(), now: time.Now}, nil
}

// allowed is what a question lets its run do.
type allowed struct {
	// agents are those the question is about, whose own credentials it may sign
	// with.
	agents []string

	// writes says that it may change something at the vendor, and own that it does so in
	// the name of the agent it is about, never in the company's.
	writes, own bool

	// alone says that what the one agent it is about may see is the whole of what is asked:
	// nothing signs with the company's.
	alone bool

	// records says that what the run finds of an agent's account lasts: the engine writes it
	// down, or puts back what somebody brought for it. A no that says nothing yet
	// ([call.Early]) is no answer then, or an account that is still being set up would be
	// taken for one that is gone.
	records bool

	// silent says that it may send nothing.
	silent bool

	// keep seals what a request brings, nil where the question keeps nothing. stands says
	// before that whether whoever it is for may still have it kept, nil where nobody is asked.
	keep   Keeper
	stands func(ctx context.Context) error

	// tells is the secret a request's body may hold, so that the vendor has it, and empty
	// where there is none to tell.
	tells proving

	// files are those a request's body may hold, and nil where it may hold none. NO RUN HAS
	// ANY: only the requests a plan ends in do, which the engine makes itself.
	files []PlanFile

	// chained says that a body may hold what an earlier request brings. NO RUN MAY, which has
	// the answer itself: only the requests a plan ends in, each of which the engine reads.
	chained bool

	// within bounds the run, the time it waits for the vendor included.
	within time.Duration

	// sent counts the requests that left for the vendor, and busy is the wait that the
	// vendor asked for last ([wait]). Each is nil where nobody wants to know.
	sent *atomic.Int64
	busy *wait

	// heard is what the run heard of the vendor, once it is over, and nil likewise.
	heard *Heard

	// unsaid finds what the question tells that is as good as a password for a while. The
	// program reads it, and nothing that is logged of the run has it. Nil finds nothing.
	unsaid *redact.Known
}

// quiet is text as it may be logged.
func (m *allowed) quiet(text string) string {
	if m.unsaid == nil {
		return text
	}
	return m.unsaid.Replace(text, call.Withheld)
}

// wait is how long a vendor asked a run to wait, where it did.
type wait struct{ nanos atomic.Int64 }

func (w *wait) asked(long time.Duration) { w.nanos.Store(int64(max(long, 1))) }

func (w *wait) of() (long time.Duration, was bool) {
	long = time.Duration(w.nanos.Load())
	return long, long > 0
}

// Unfinished is a question without an answer whose run had sent something by then
// that may have changed the vendor.
type Unfinished struct{ Err error }

func (u *Unfinished) Error() string { return u.Err.Error() + " (a change may have been made by then)" }

// Unwrap is why there is no answer.
func (u *Unfinished) Unwrap() error { return u.Err }

// answers is what a question is answered with. judge holds it to the definition and
// makes its words fit to be shown; its error says what is wrong with the answer.
type answers interface {
	judge(d *module.Definition) error
}

// refusable is an answer that may be the program's word that the vendor won't.
type refusable interface {
	answers
	no() *Refused
}

// asks is a question whole: a struct with a [Question] in it.
type asks interface{ base() Question }

func (q Question) base() Question { return q }

// ask has the program answer question, and reads that into answer.
func (a *Asker) ask(ctx context.Context, do Do, may allowed, question asks, answer answers) error {
	asked, err := json.Marshal(question)
	if err != nil {
		return fmt.Errorf("ask: %s: %w", do, err)
	}
	known, err := a.known(ctx, may.agents)
	if err != nil {
		return err
	}
	base := question.base()
	calls := &calls{asker: a, do: do, may: may, with: base.with, known: known}
	calls.silence.ending = func() bool { return !a.now().Before(base.stops()) }
	if err := a.run(ctx, do, calls, asked, answer); err != nil {
		if calls.wrote.Load() {
			return &Unfinished{Err: err}
		}
		return err
	}
	if may.heard != nil {
		*may.heard = calls.silence.heard(calls.heard.Load())
	}
	return nil
}

// Ready waits until the program can be asked something on this node, which is once it has
// been compiled here. Where ctx ends before that it is a [host.RunError] for [host.NotReady].
func (a *Asker) Ready(ctx context.Context) error { return a.Runner.Prepare(ctx, a.Program) }

func (a *Asker) run(ctx context.Context, do Do, calls *calls, asked json.RawMessage, answer answers) error {
	within := calls.may.within
	if ends, bounded := ctx.Deadline(); bounded {
		within = min(within, time.Until(ends).Round(time.Second))
	}
	bounded, cancel := context.WithTimeout(ctx, calls.may.within)
	defer cancel()
	calls.silence.ended = bounded.Done()
	said, err := a.Runner.Run(bounded, a.Program, asked, calls)
	calls.silence.end()
	switch {
	case host.Unready(err):
		return err // It has not been asked, and this node says why.
	case errors.Is(err, context.DeadlineExceeded):
		// Its time is over, by its own bound or by its asker's.
		slow := a.fault(host.TooSlow, "it had no answer to %q after %s", do, within)
		slow.Err = context.DeadlineExceeded
		if no := calls.silence.atEnd(); no != nil {
			return &Unreached{Err: slow, No: no}
		}
		if ctx.Err() != nil {
			return err
		}
		return slow
	case err != nil:
		return a.heard(ctx, do, calls, err)
	}
	if err := jsonv2.Unmarshal(said, answer, jsonv2.RejectUnknownMembers(true)); err != nil {
		return a.fault(host.Broke, "its answer to %q is not in the shape of one: %s", do, calls.may.quiet(err.Error()))
	}
	if err := answer.judge(a.Definition); err != nil {
		return a.fault(host.Broke, "its answer to %q %s", do, calls.may.quiet(err.Error()))
	}
	return nil
}

// heard is why a run came to nothing, in words that may be shown. What the program
// wrote to its standard error is for the log alone, and all its words there are at
// debug ([logging]).
func (a *Asker) heard(ctx context.Context, do Do, calls *calls, err error) error {
	run, ok := errors.AsType[*host.RunError](err)
	if !ok {
		return err
	}
	may := &calls.may
	log.WarnContext(ctx, "module_program_failed", "connection", a.Connection, "do", do, "reason", run.Reason,
		"hint", "its own words are in this node's log at debug, as module_program_failed_why")
	why := may.quiet(run.Why)
	log.DebugContext(ctx, "module_program_failed_why", "connection", a.Connection, "do", do, "why", why, "said", may.quiet(run.Said))
	fault := a.fault(run.Reason, "%s", Said(why))
	no := calls.silence.behind(run.Why)
	if no == nil && run.Reason == host.Failed && !errors.Is(ctx.Err(), context.Canceled) {
		no = calls.silence.late
	}
	if no != nil {
		return &Unreached{Err: fault, No: no}
	}
	if no = calls.silence.failed(run.Why); no != nil && run.Reason == host.Failed {
		return &Failing{Err: fault, No: no}
	}
	return fault
}

// Said is a program's sentence as it may be shown: one line, without what nobody sees,
// and cut where it goes on for ever.
func Said(s string) string { return said(s, maxSaid) }

// fault is a run that came to nothing in a way only its asker sees.
func (a *Asker) fault(r host.Reason, format string, args ...any) *host.RunError {
	return &host.RunError{Module: a.Program.Module, Reason: r, Why: fmt.Sprintf(format, args...)}
}

// Question is what every question says beside what it asks.
type Question struct {
	Do Do `json:"do"`

	// Now is the engine's clock, in UTC, and Until when it waits for the answer no
	// longer.
	Now   time.Time `json:"now"`
	Until time.Time `json:"until"`

	Module Module `json:"module"`

	// Product is which of the module's products the question is of, and left out where it
	// is of the module itself.
	Product string `json:"product,omitempty"`

	Connection string `json:"connection"`

	// Company is what the company answered, and what is kept for it.
	Company Values `json:"company"`

	// Base is the same of the connection that a product's rests on.
	Base Values `json:"base,omitempty"`

	// with stands for all of Company and Base as they are, each secret by its own text,
	// and for nothing outside of this process.
	with uint64
}

// stops is when a program stops waiting for what it asked, to have time left for its answer:
// a tenth of its time before that is over, and five seconds at the most. The SDK ends its
// handler's context then.
func (q Question) stops() time.Time {
	return q.Until.Add(-min(q.Until.Sub(q.Now)/10, 5*time.Second))
}

// Module is which one is asked.
type Module struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Agent is one the question is about.
type Agent struct {
	Handle string `json:"handle"`
	Name   string `json:"name"`

	// Short is the handle cut short ([module.Short]), as the definition's `{agent.short}`.
	Short string `json:"short"`

	// Settings are what this agent answered, and what is kept for it.
	Settings Values `json:"settings"`
}

// Values are a form's answers and the values kept beside them, by name and each in
// its own type: a text, true or false, or a list of texts. What has no value is left
// out. A SECRET IS true WHERE THERE IS ONE. A choice's further values stand beside it
// under its name and their own (`region.site`), and so do a text's parts and what a key
// that the engine made shows of itself (`key.jwks`).
type Values map[string]any

// question is do's, before what it asks is added. within is how long it may take.
func (a *Asker) question(ctx context.Context, do Do, within time.Duration) (Question, error) {
	var with maphash.Hash
	with.SetSeed(a.seed)
	d := a.Definition
	out := Question{Do: do, Module: Module{Name: d.Module().Name, Version: d.Version}, Connection: a.Connection}
	var err error
	if out.Company, err = a.values(ctx, "company.", &d.Company, "", &with); err == nil && d.Base != nil {
		out.Product = d.Name
		out.Base, err = a.values(ctx, "base.", &d.Base.Company, "", &with)
	}
	now := a.now().UTC()
	until := now.Add(within)
	if ends, bounded := ctx.Deadline(); bounded && ends.Before(until) {
		until = ends.UTC()
	}
	out.Now, out.Until, out.with = now, until, with.Sum64()
	return out, err
}

// agent is what a question says of the agent with this handle.
func (a *Asker) agent(ctx context.Context, handle string) (Agent, error) {
	name, _, err := a.Stored(ctx, handle, "agent.name")
	if err != nil {
		return Agent{}, err
	}
	called, _ := name.(string)
	out := Agent{Handle: handle, Name: called, Short: module.Short(handle), Settings: Values{}}
	if of := a.Definition.Agent; of != nil {
		out.Settings, err = a.values(ctx, "agent.", &of.Party, handle, io.Discard)
	}
	return out, err
}

// looks is what a run may do that looks at something for the engine: with the company's
// credentials, or with those of the agents the question then names. all is false where
// another one's could show it more.
func (a *Asker) looks(ctx context.Context, within time.Duration) (may allowed, as []Agent, all bool, err error) {
	may = allowed{within: within}
	if !a.Definition.Program.AsAgents {
		return may, nil, true, nil
	}
	may.agents, all, err = a.Agents()
	switch {
	case err != nil:
		return may, nil, false, err
	case len(may.agents) == 0 && all:
		return may, nil, false, ErrNobody
	case len(may.agents) == 0:
		return may, nil, false, fmt.Errorf("%s: %w", a.Connection, ErrUnread)
	}
	for _, handle := range may.agents {
		agent, err := a.agent(ctx, handle)
		if err != nil {
			return may, nil, false, err
		}
		as = append(as, agent)
	}
	return may, as, all, nil
}

// value is what a place holds as the definition reads it ([module.Definition.Value]): agent's,
// or the company's where none is named.
func (a *Asker) value(ctx context.Context, agent, place string) (any, bool, error) {
	return a.Definition.Value(place, func(place string) (any, bool, error) { return a.Stored(ctx, agent, place) })
}

// values are those of party, whose places begin with half: agent's, or the company's where
// none is named. whole is written each of them as it is, a secret's own text too.
func (a *Asker) values(ctx context.Context, half string, party *module.Party, agent string, whole io.Writer) (Values, error) {
	out := Values{}
	put := func(name string, secret bool) error {
		v, ok, err := a.value(ctx, agent, half+name)
		if err != nil || !ok || v == nil {
			return err
		}
		fmt.Fprintf(whole, "%s%s=%#v\n", half, name, v)
		if secret {
			v = true
		}
		out[name] = v
		return nil
	}
	for _, s := range party.Settings {
		if err := put(s.Name, s.Kind == module.SettingSecret); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", a.Connection, half+s.Name, err)
		}
		for _, further := range s.Further() {
			if err := put(s.Name+"."+further, false); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", a.Connection, half+s.Name, err)
			}
		}
	}
	for _, k := range party.Keeps {
		switch {
		case k.SignIn != nil:
			in, err := a.Sender.SignedIn(ctx, half+k.Name)
			if err != nil {
				return nil, fmt.Errorf("%s: %s: %w", a.Connection, half+k.Name, err)
			}
			if in != nil && in.Over == nil {
				// WHICH SIGN-IN IT IS counts, as a secret's text does: what a program learnt
				// with the last one is not this one's.
				fmt.Fprintf(whole, "%s%s=%s\n", half, k.Name, in.ID)
				out[k.Name] = true
			}
			continue
		case k.Issued != nil:
			continue // fetched when a request needs it, and kept nowhere
		}
		if err := put(k.Name, k.Secret); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", a.Connection, half+k.Name, err)
		}
		for _, public := range k.Make.Publics() {
			if err := put(k.Name+"."+public, false); err != nil {
				return nil, fmt.Errorf("%s: %s: %w", a.Connection, half+k.Name, err)
			}
		}
	}
	return out, nil
}

// shortest is the fewest characters of a secret that is looked for in an answer. What a
// vendor issues is far longer, and a shorter one would be found in half of all texts.
const shortest = 8

// known finds the company's secrets and these agents' in a text. One that is issued is
// in none but the answer that brings it, which no program reads, and a sign-in's token in
// none but one to the request it signed, which is held to that ([call.Withheld]).
func (a *Asker) known(ctx context.Context, agents []string) (*redact.Known, error) {
	var values []string
	add := func(agent, half string, party *module.Party) error {
		var places []string
		for _, s := range party.Settings {
			if s.Kind == module.SettingSecret {
				places = append(places, half+s.Name)
			}
		}
		for _, k := range party.Keeps {
			if k.Secret && k.Stored() {
				places = append(places, half+k.Name)
			}
		}
		for _, place := range places {
			v, _, err := a.Stored(ctx, agent, place)
			if err != nil {
				return fmt.Errorf("%s: %s: %w", a.Connection, place, err)
			}
			if text, _ := v.(string); len(text) >= shortest {
				values = append(values, text)
			}
		}
		return nil
	}
	if err := add("", "company.", &a.Definition.Company); err != nil {
		return nil, err
	}
	if base := a.Definition.Base; base != nil {
		if err := add("", "base.", &base.Company); err != nil {
			return nil, err
		}
	}
	if of := a.Definition.Agent; of != nil {
		for _, agent := range agents {
			if err := add(agent, "agent.", &of.Party); err != nil {
				return nil, err
			}
		}
	}
	return redact.NewKnown(values, math.MaxInt), nil
}

// Refused is what a program answers where the vendor won't, or not before a person
// does something about it.
type Refused struct {
	// Said is what is wrong, a sentence.
	Said string `json:"said" untrusted:"fence"`

	// Remedy is what to do about it, and URL where.
	Remedy string `json:"remedy,omitempty" untrusted:"fence"`
	URL    string `json:"url,omitempty" untrusted:"name"`
}

// The lengths a program's words are cut to: a sentence or two for a card, and an
// address.
const (
	maxSaid    = 600
	maxAddress = 1000
)

// Error makes r what a question comes to where nothing of it could be answered.
func (r *Refused) Error() string { return r.Said }

// judge makes r fit to be shown.
func (r *Refused) judge() error {
	r.Said, r.Remedy, r.URL = said(r.Said, maxSaid), said(r.Remedy, maxSaid), link(r.URL)
	if r.Said == "" {
		return errors.New("refuses without a word about why")
	}
	return nil
}

// said is a program's sentence as it may be shown: one line, without what nobody
// sees, and at most this many characters.
func said(s string, most int) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if module.Unseen(r) {
			return ' '
		}
		return r
	}, s)), " ")
	if runes := []rune(s); len(runes) > most {
		return strings.TrimSpace(string(runes[:most-1])) + "…"
	}
	return s
}

// link is an address a program gave, and empty for one that a page would not open as
// an ordinary link.
func link(s string) string {
	if !strings.HasPrefix(s, "https://") || len(s) > maxAddress || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || module.Unseen(r) }) {
		return ""
	}
	return s
}
