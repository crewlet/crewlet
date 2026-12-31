package connection

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/words"
)

func init() {
	seataccess.RegisterConnected(func(c *config.Company, name string) (seataccess.Vendor, bool) {
		of, err := Of(c, name)
		if err != nil || !of.Made {
			return nil, false
		}
		return vendor{of}, true
	})
}

// vendor is what a connection gives each of the company's agents, as the engine
// has it of every integration. An agent is on there or off, and that is all a
// module says that has no part for an agent.
//
// UNLESS THE MODULE'S PROGRAM MAKES THE ACCOUNTS (programmed.go), nothing is made or
// taken away at the vendor. A person makes the account there and fills in what it
// signs in with. So an agent turned on waits for that, and for one turned off it is
// forgotten here.
type vendor struct{ *Connection }

func (v vendor) Kind() integration.Kind { return integration.Kind(v.Name) }

func (v vendor) Catalog() seataccess.Catalog {
	fields, makes, by := v.allSealed(), v.Module.Makes(), seataccess.ByYou
	var identity seataccess.IdentitySpec
	switch use := v.Module.CompanyOr(); {
	case v.Module.AsCompany():
		identity = seataccess.CompanyOnly
	case use != "":
		identity = seataccess.IdentitySpec{Company: true, Account: true, Default: seataccess.IdentityOwn}
		if use == module.CompanyDefault {
			identity.Default = seataccess.IdentityCompany
		}
	}
	if makes || identity.Company {
		by = seataccess.ByCrewlet
	}
	reach := v.Module.Reach()
	var said *seataccess.ScopeWords
	if reach != nil {
		said = &seataccess.ScopeWords{Label: reach.Label, One: reach.One, Empty: reach.Empty}
	}
	return seataccess.Catalog{
		Kind: v.Kind(), Credentials: fields, Space: v.Space(v.Name), SignedIn: !makes, Looks: makes,
		Lanes: []seataccess.LaneSpec{{
			Lane: seataccess.Lane(v.Name), CreatedBy: by, EnabledBy: by, EngineHeld: len(fields) == 0,
			Levels: v.hasLevels(), LiveLevels: v.Module.ListsLevels(), Permissions: seataccess.ModulePermissions(v.Module),
			Scoped: reach != nil, ScopeRequired: reach != nil && reach.Required, ScopeWords: said,
			Rotatable: makes && v.changes(seataccess.OpRotate),
			Grants:    v.Module.Grantable() != nil, GrantTerms: v.grantTerms(), Identity: identity,
		}},
	}
}

// forAgents is the module's part for an agent, an empty one where it has none.
func (v vendor) forAgents() *module.Party {
	if v.Module.Agent == nil {
		return &module.Party{}
	}
	return &v.Module.Agent.Party
}

// sealedFields is each value kept sealed for an agent, with one it cannot do
// without first: what its program makes, or what a person has to fill in.
//
// THE FIRST IS THE AGENT'S CREDENTIAL to the sync, which has the program revoke it for as
// long as it is there. So one that a revoke deletes stands before any that is given out once.
func (v vendor) sealedFields() []string {
	var made, once, first, rest []string
	for _, s := range v.forAgents().Settings {
		switch {
		case s.Kind != module.SettingSecret:
		case !s.Optional && s.Only == nil:
			first = append(first, s.Name)
		default:
			rest = append(rest, s.Name)
		}
	}
	for _, keep := range v.forAgents().Keeps {
		switch {
		case keep.Issued != nil:
		case keep.Revocable():
			made = append(made, keep.Name)
		case keep.Brought():
			once = append(once, keep.Name)
		default:
			rest = append(rest, keep.Name)
		}
	}
	return slices.Concat(made, once, first, rest)
}

// allSealed is [vendor.sealedFields] and, last, what waits for the vendor to end it, which
// nothing but that is for: no box and no request of the agent's reads it.
func (v vendor) allSealed() []string {
	fields := v.sealedFields()
	if v.Module.Revokes() {
		fields = append(fields, module.RetiredField)
	}
	return fields
}

// provedBy is each secret of an agent's that the check signs in with, which is
// what a person replaces when the vendor refuses it.
func (v vendor) provedBy() []*module.Setting {
	party := v.forAgents()
	needs := v.needs(party.Check)
	var out []*module.Setting
	for i := range party.Settings {
		if s := &party.Settings[i]; s.Kind == module.SettingSecret && needs["agent."+s.Name] {
			out = append(out, s)
		}
	}
	return out
}

// signsIn reports whether read has what agent signs in with: all that a person fills in for
// it, and one of the secrets that the program brings. The one that proves its webhook doesn't
// count: the engine may make that before there is an account, and an account made without a
// webhook has none. Of an agent that left the company nobody has the answers any more that
// were no secrets, so those don't count either.
func (v vendor) signsIn(agent string, read Lookup) bool {
	left := !v.HasAgent(agent)
	if slices.ContainsFunc(v.forAgents().Unanswered(v.answered(read, agent)), func(s *module.Setting) bool {
		return !left || s.Kind == module.SettingSecret
	}) {
		return false
	}
	needs := false
	for _, keep := range v.forAgents().Keeps {
		place := "agent." + keep.Name
		if !keep.Brought() || v.proves(place) {
			continue
		}
		if _, there := v.stored(read, agent, place); there {
			return true
		}
		needs = true
	}
	return !needs
}

// Steps is [vendor.StepsFor] without what the vendor offers.
func (v vendor) Steps(
	seat seataccess.SeatRef, lane seataccess.Lane, op seataccess.Op, want seataccess.Desired, have seataccess.Observed,
) []seataccess.Step {
	return v.StepsFor(seataccess.StepsInput{Seat: seat, Lane: lane, Op: op, Want: want, Have: have})
}

// StepsFor says what the module's program does, or else what a person has to fill in
// and what is forgotten ([seataccess.NamedSteps]).
func (v vendor) StepsFor(in seataccess.StepsInput) []seataccess.Step {
	if v.Module.Makes() {
		return v.changeSteps(in)
	}
	seat, op, have := in.Seat, in.Op, in.Have
	step := seataccess.Step{Op: op, By: seataccess.ByYou}
	switch op {
	case seataccess.OpDisable, seataccess.OpRemove:
		return v.offSteps(op)
	case seataccess.OpCreate:
		step.Verb, step.Text = seataccess.VerbCreate, v.toFillIn(seat.Handle)
	case seataccess.OpEnable:
		// Which answers there are is the store's to say, and the pass's.
		step.Verb, step.Text = seataccess.VerbEnable, finish
	case seataccess.OpMint:
		if refused := v.provedBy(); have.CredentialGone && len(refused) > 0 {
			step.Verb, step.Text = seataccess.VerbMint, "Paste a new "+words.And(labels(refused))
		}
	case seataccess.OpLevel, seataccess.OpScope, seataccess.OpGrants:
		// OF AN ACCOUNT WHOSE CREDENTIAL IS REFUSED nobody read what it may do now, so
		// the new credential comes first.
		if have.CredentialGone || op == seataccess.OpLevel && !v.hasLevels() {
			return nil
		}
		step = v.worded(in, seataccess.ByYou)[0]
	}
	ends := seataccess.Step{Op: op, Verb: seataccess.VerbRevoke, By: seataccess.ByCrewlet,
		Text: "End what it signed in with before at " + v.Module.Title}
	switch {
	case op == seataccess.OpRetire && v.Module.Revokes():
		return []seataccess.Step{ends}
	case step.Text == "":
		return nil // nothing to do, as for the mint of an agent that has no secret
	case len(have.Retired) > 0:
		// NOT AFTER THE PERSON'S, who may take a week, while the vendor takes the old one.
		return []seataccess.Step{ends, step}
	}
	return []seataccess.Step{step}
}

const finish = "Finish its setup"

// ToFillIn says what the agent with this handle still has to be given, and is
// empty for one that has it all or is off.
func (c *Connection) ToFillIn(handle string, read Lookup) string {
	if left := (vendor{c}).forAgents().Unanswered(c.answered(read, handle)); c.HasOwn(handle) && len(left) > 0 {
		return fillIn(left)
	}
	return ""
}

func fillIn(left []*module.Setting) string { return "Fill in its " + words.And(labels(left)) }

// Able are the agents whose accounts there can be used, in the company's order: on, and
// with an account that this node has read and that is on there. every is false where another
// has all it was asked for, and its account could not be read or was turned off there. agents
// is who each is at the connection, and false until this node has read that.
//
// ONE THAT WAITS FOR A PERSON IS LEFT OUT, though it is known: nothing can be signed as an app
// that nobody has installed, and what is asked as several agents would fail for them all. It
// has shown nothing yet, so nothing is missing without it.
//
// NOBODY IS USED BEFORE THEN: an agent's approval of its own change, or its report of a
// check on it, would count as somebody else's.
func (c *Connection) Able(agents func() ([]deliver.Agent, bool), read Lookup) (who []string, every bool, err error) {
	known, all := agents()
	if !all {
		return nil, false, fmt.Errorf("%s: this node has not read yet who each agent is at %s", c.Name, c.Module.Title)
	}
	every = true
	for _, a := range known {
		switch {
		case !c.HasOwn(a.Handle):
		case len(a.IDs) == 0:
			every = every && c.ToFillIn(a.Handle, read) != ""
		case a.On:
			who = append(who, a.Handle)
		default:
			every = every && !a.Lost
		}
	}
	return who, every, nil
}

// toFillIn is what an agent of whom nothing is sealed still has to be given, and
// empty where the module asks nothing it needs. An answer that names a variable
// may turn out to be none.
func (v vendor) toFillIn(handle string) string {
	answers := v.agents()[handle].answers
	if left := v.forAgents().Unanswered(answers); len(left) > 0 {
		return fillIn(left)
	}
	for _, answer := range answers {
		if _, whole := resolved(answer, func(string) (string, bool) { return "", false }); !whole {
			return finish
		}
	}
	return ""
}

// Reads is what the engine hands a session of the connection
// ([seataccess.OpenInput.Reads]): the sender the rest of the engine has for it,
// so whoever asks as the same account shares the tokens its vendor issued and
// the waits it asked for, and what is sealed as it is NOW, since a session makes
// what an agent needs and then signs in with it.
type Reads struct {
	Connection string
	Sender     *call.Caller
	Asker      *ask.Asker // nil for a module without a program
	Read       Lookup

	// Records are the accounts the ledger has at another connection, which rests on the
	// same one as this or is that ([ask.Beside]).
	Records func(ctx context.Context, connection string) (map[string]seataccess.Record, error)
}

// ReadFor implements [seataccess.PassReads].
func (r Reads) ReadFor() integration.Kind { return integration.Kind(r.Connection) }

func (v vendor) Open(_ context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	s := &session{
		vendor: v, read: func(string) (string, bool) { return "", false }, now: time.Now().UTC(),
		left: map[string][]*module.Setting{}, said: map[string]string{}, looked: map[string]*ask.Seen{},
	}
	if in.Env != nil {
		s.read = in.Env.LookupOK
	}
	if in.Sink != nil {
		seal, ok := in.Sink.(Sealer)
		if !ok {
			return nil, fmt.Errorf("connection: %s: %T cannot keep what the engine makes for an agent", v.Name, in.Sink)
		}
		s.seal = seal
	}
	s.base = in.WebhookBase
	if reads, ok := in.Reads.(Reads); ok {
		s.sender, s.asker, s.read, s.records = reads.Sender, reads.Asker, reads.Read, reads.Records
		return s.opened(), nil
	}
	sender, err := v.caller(s.read, v.Stored(s.read), nil)
	if err != nil {
		return nil, fmt.Errorf("connection: %s: %w", v.Name, err)
	}
	s.sender = sender
	return s.opened(), nil
}

// opened is s as the engine has it, which tells a session that has a catalogue of
// permissions by its type.
func (s *session) opened() seataccess.Session {
	if s.Module.Grantable() != nil {
		return granting{s}
	}
	return s
}

// session is one pass over the agents.
type session struct {
	vendor

	read    Lookup
	sender  *call.Caller
	asker   *ask.Asker
	seal    Sealer // nil for a pass that only looks
	now     time.Time
	records func(ctx context.Context, connection string) (map[string]seataccess.Record, error)

	// base is where vendors can reach this deployment, and empty where they can't.
	base string

	// disconnects says that the connection goes, and with it every agent's part of it.
	disconnects bool

	// offered is what the program said can be given, nil until it was asked, and
	// unoffered why it won't say. nobody is that it looks as the agents, and none is on.
	offered   *ask.OptionsAnswer
	unoffered error
	nobody    bool

	// left is what an agent was found to still need, and said the vendor's
	// words for refusing its credential: the step that waits says both.
	left map[string][]*module.Setting
	said map[string]string

	// looked is what the program said of each account there is, for a change to it, and
	// beside what it was told of where else the agent is, which nobody changes meanwhile.
	looked map[string]*ask.Seen
	beside map[string][]ask.Beside

	// silent counts the agents in a row that the vendor gave no answer for.
	silent int

	ending []integration.Finding

	// unhooked is what stands in the way of the agents' own webhooks, and fruitless the time
	// that went by on those that were to go and did not ([session.unhook]).
	unhooked  []integration.Finding
	fruitless time.Duration
}

// On reports whether the agent is to have an account there ([Connection.HasOwn]). As the connection goes nobody is, whatever the
// company's document still says: the last its vendor hears of each agent is that it is off,
// also of one whose account can't be read now.
func (s *session) On(handle string) bool { return !s.disconnects && s.HasOwn(handle) }

// Options is the module's levels, or on and off alone, which no vendor has to be
// asked for, and what its program says beside that.
func (s *session) Options(ctx context.Context, lane seataccess.Lane) (seataccess.Options, error) {
	out := seataccess.Options{Lane: lane, Levels: s.FixedLevels(lane), Permissions: seataccess.ModulePermissions(s.Module)}
	if !s.Module.Offers() {
		return out, nil
	}
	return s.fromProgram(ctx, out)
}

// FixedLevels is the module's levels, least access first ([seataccess.FixedLevels]).
func (v vendor) FixedLevels(seataccess.Lane) []seataccess.Level {
	return seataccess.ModuleLevels(v.Module)
}

// levelNamed is what a person calls the level of that value.
func (v vendor) levelNamed(value string) string {
	for _, l := range v.Module.Levels() {
		if l.Value == value {
			return l.Label
		}
	}
	return v.lastNamed().LevelName(value)
}

// Findings is each agent's credential that ends soon, and what is wrong with the webhooks
// of their own ([seataccess.Reporter]).
func (s *session) Findings() []integration.Finding {
	return slices.Concat(s.ending, s.unhooked, s.unheard())
}

// unheard tells of the agents whose accounts have no webhook, where one comes with the
// account and nobody registers it since: an account made before the vendor could reach
// this deployment has none, and no later pass adds it.
func (s *session) unheard() []integration.Finding {
	hook := s.Module.Webhook
	if s.base == "" || !hook.Has(module.AddressAgent) || hook.Registers(module.AddressAgent) || s.Module.Pasted(module.AddressAgent) {
		return nil // The company's own finding asks for an address, or the agent's form for the rest.
	}
	var without []string
	for _, handle := range slices.Sorted(maps.Keys(s.looked)) {
		_, held, err := s.Text(s.read, handle, hook.Proof.Secret[module.AddressAgent])
		if s.On(handle) && !held && err == nil {
			without = append(without, handle)
		}
	}
	if len(without) == 0 {
		return nil
	}
	app := s.Module.Title
	return []integration.Finding{{
		Kind: integration.FindingCoveragePartial, Subject: "webhooks", Subjects: without, Title: "Agents without a webhook of their own",
		Detail: integration.Count(len(without), "agent") + " got an account at " + app + " without a webhook, " +
			"so what " + app + " sends to one agent alone never arrives",
		Remedy: "Where " + app + " can reach this deployment's public address, remove the account and turn the agent on again: " +
			"the new account has one",
	}}
}

// Observe asks the vendor who each agent signs in as.
func (s *session) Observe(ctx context.Context, in seataccess.ObserveInput) (seataccess.Observation, error) {
	s.disconnects = in.Disconnect
	out, faults := seataccess.Observation{}, seataccess.SeatFaults{}
	// EACH AGENT IS A REQUEST OF ITS OWN, so a sync of one asks for that one,
	// where the records are every agent's.
	var toAsk []seataccess.SeatRef
	for _, seat := range in.Seats {
		handle := seat.Handle
		seen, more, err := s.known(ctx, handle, in.Record(handle))
		if err != nil {
			faults[handle] = err
			continue
		}
		if more {
			toAsk = append(toAsk, seat)
		}
		out[handle] = map[seataccess.Lane]seataccess.Observed{seataccess.Lane(s.Name): seen}
	}
	if len(toAsk) > 0 {
		if err := s.look(ctx, in, toAsk, out, faults); err != nil {
			return nil, err
		}
	}
	s.oneAgentEach(in, out, faults)
	if len(faults) > 0 {
		return out, faults
	}
	return out, nil
}

func (s *session) observe(ctx context.Context, handle string, rec *seataccess.Record) (seataccess.Observed, error) {
	held := rec != nil && rec.Held()
	if !s.On(handle) {
		// AN AGENT THAT WAS ON READS AS ON STILL: turning that off is the step
		// that forgets what it signed in with. Of one that was not, something
		// sealed was pasted ahead, for a change this node has not read or that
		// waits for its approval, so it stays.
		there := held && len(s.sealedFields()) > 0
		return seataccess.Observed{Exists: there, Enabled: there}, nil
	}
	if s.seal != nil {
		if err := s.make(ctx, s.seal, handle); err != nil {
			return seataccess.Observed{}, err
		}
	}
	party, sealed := s.forAgents(), s.sealed(handle)
	answers := s.answered(s.read, handle)
	left := party.Unanswered(answers)
	s.left[handle] = left
	if len(left) > 0 && len(sealed) == 0 {
		return seataccess.Observed{}, s.behind(ctx, handle, held)
	}
	toEnd, err := s.toEnd(handle)
	if err != nil {
		return seataccess.Observed{}, err
	}

	out := seataccess.Observed{Exists: true, Enabled: true, AccountID: noAccount(handle), Retired: s.leftOver(toEnd)}
	if held {
		out.AccountID, out.Account, out.Also = rec.Account.ID, rec.Account.Name, rec.Account.Also
	}
	// UNTIL THE VENDOR SAYS IT ANEW, an account may do what it could, and one
	// nobody asked about yet what it was made for. An agent without one of its own may
	// do what was chosen, from the moment that it was.
	want := s.agents()[handle].want
	out.Level, out.Scope, out.Grants = want.Level, want.Scope, want.Grants
	if held && !s.Module.AsCompany() {
		if last, read := rec.Lanes[seataccess.Lane(s.Name)]; read && last.Observed.Exists {
			out.Level, out.Scope, out.Grants = last.Observed.Level, last.Observed.Scope, last.Observed.Grants
		}
	}
	if fields := s.sealedFields(); len(fields) > 0 && slices.Contains(sealed, fields[0]) {
		out.Credential = &seataccess.Credential{Variable: s.SecretName(fields[0], handle)}
	}
	if len(left) > 0 {
		out.Enabled, out.DisabledBy = false, seataccess.DisabledByCrewlet
		return out, nil
	}
	// The document refuses a wrong answer, but not one it only names.
	if err := s.wrong(party, answers); err != nil {
		return out, err
	}
	return s.check(ctx, handle, party.Check, out)
}

func (s *session) wrong(party *module.Party, answers map[string]any) error {
	for _, fault := range party.Judge(module.Answered{Values: answers, Agent: s.HasAgent}) {
		return &seataccess.Refusal{Said: fault.Says, Remedy: "Correct it", Actor: seataccess.ByYou}
	}
	return nil
}

// noAccount stands for the account of an agent nobody said the account of: the
// module checks none, or its check was not answered yet.
func noAccount(handle string) string { return "crewlet/" + handle }

// Known reports whether anybody ever said who the agent of a ledger record is at the
// vendor, so it got in there once. It may have been taken out since.
func Known(rec seataccess.Record) bool {
	return rec.Account != nil && rec.Account.ID != noAccount(rec.Handle)
}

// NotReady reports a record of no account at the connection called name that the agent could
// use, and what it waits for, as the last sync left it: a person's step, or the vendor's no.
func NotReady(rec seataccess.Record, name string) (missing bool, waits string) {
	if rec.Held() && Known(rec) && rec.Account.State == seataccess.AccountActive {
		return false, ""
	}
	if last := rec.Lanes[seataccess.Lane(name)].Sync; last != nil && last.Error != nil {
		return true, strings.TrimSpace(strings.TrimRight(last.Error.Said, ". ") + ". " + last.Error.Remedy)
	}
	return true, "Crewlet makes it with its next sync"
}

// Account is who the agent of a ledger record is at the vendor: every id its
// events may name it by, and its name there. ok is false while nobody has said.
func Account(rec seataccess.Record) (ids []string, name string, ok bool) {
	if !rec.Held() || !Known(rec) {
		return nil, "", false
	}
	return append([]string{rec.Account.ID}, rec.Account.Also...), rec.Account.Name, true
}

// On reports whether the account of a ledger record is there and on at the connection called
// name, as the last sync left it. lost is one that is not, and was once.
func On(rec seataccess.Record, name string) (on, lost bool) {
	lane := rec.Lanes[seataccess.Lane(name)]
	on = rec.Held() && Known(rec) && lane.Observed.Exists && lane.Observed.Enabled
	return on, !on && lane.Applied != nil && lane.Applied.Enabled
}

// sealed is each of an agent's fields that something is sealed for.
func (s *session) sealed(handle string) []string {
	return slices.DeleteFunc(s.allSealed(), func(field string) bool {
		_, there := s.stored(s.read, handle, "agent."+field)
		return !there
	})
}

// behind fails where the store holds something for an agent that this node has not
// read. A record whose account is nowhere is closed and its values deleted, which a
// node behind the store would do to what was only just pasted.
func (s *session) behind(ctx context.Context, handle string, held bool) error {
	if !held || s.seal == nil {
		return nil
	}
	read := s.sealed(handle)
	for _, field := range s.allSealed() {
		if slices.Contains(read, field) {
			continue
		}
		name := s.SecretName(field, handle)
		if _, there, err := s.seal.Value(ctx, name); err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		} else if there {
			return fmt.Errorf("this node has not read %s yet", name)
		}
	}
	return nil
}

// maxSilent is the agents in a row a vendor may leave unanswered before the rest
// are not asked: each costs a request's whole time, tried again, and the pass has
// a deadline. One account the vendor fails for keeps nobody after it waiting.
const maxSilent = 2

// check asks the vendor who an agent signs in as.
func (s *session) check(
	ctx context.Context, handle string, check *module.Check, out seataccess.Observed,
) (seataccess.Observed, error) {
	if check == nil || check.Asks() {
		return out, nil // the program is asked of all agents at once
	}
	if s.silent >= maxSilent {
		return out, fmt.Errorf("%s gave no answer for the agents before this one, so it was not asked", s.Module.Title)
	}
	answer, err := s.sender.Send(ctx, &check.Request, call.For{Agent: handle})
	if _, missing := errors.AsType[*module.Missing](err); missing {
		// A part of it is the company's, whose own finding says what is left,
		// or made by the first pass that may write.
		return out, nil
	}
	if err != nil {
		return s.refusedFor(handle, out, err)
	}
	s.silent = 0
	if s.seal != nil {
		if err := s.keep(ctx, s.seal, check, answer, handle); err != nil {
			return out, err
		}
	}
	if err := s.account(check, answer, &out); err != nil {
		return out, err
	}
	if !check.Level.IsZero() {
		held, _ := s.Module.Agent.Access.Held(check.Level.Values(answer.Doc))
		out.Level = held.Value
	}
	ends, _ := expiry(check, answer, s.now)
	s.endsSoon(handle, ends)
	return out, nil
}

// maxAccount bounds an id and a name, which the ledger keeps.
const maxAccount = 256

// account reads who signed in from the answer to a check.
func (s *session) account(check *module.Check, answer *call.Answer, out *seataccess.Observed) error {
	if check.Account == nil {
		return nil
	}
	read := func(path module.Path) (string, error) {
		if path.IsZero() {
			return "", nil
		}
		v, _ := path.First(answer.Doc)
		if len(v) > maxAccount {
			return "", fmt.Errorf("%s answered %d characters at %s, which is no account's", s.Module.Title, len(v), path)
		}
		return v, nil
	}
	id, err := read(check.Account.ID)
	if err != nil {
		return err
	}
	if id == "" {
		return fmt.Errorf("%s answered nothing at %s, where the account's id should be", s.Module.Title, check.Account.ID)
	}
	name, err := read(check.Account.Name)
	if err != nil {
		return err
	}
	out.AccountID, out.Account, out.Also = id, name, nil
	for _, path := range check.Account.Also {
		also, err := read(path)
		if err != nil {
			return err
		}
		if also != "" && also != id && !slices.Contains(out.Also, also) {
			out.Also = append(out.Also, also)
		}
	}
	return nil
}

// refusedFor is a check the vendor said no to. One it did not answer, or asked
// to wait with, says nothing about the agent, and is made again.
func (s *session) refusedFor(handle string, out seataccess.Observed, err error) (seataccess.Observed, error) {
	app := s.Module.Title
	no, ok := errors.AsType[*call.Error](err)
	if !ok || no.Outcome == module.Down || no.Outcome == module.Busy {
		if ok && no.Outcome == module.Down {
			s.silent++
		}
		told := s.told(err)
		if plain, plainly := errors.AsType[*integration.Plain](told); plainly && plain.Away() {
			return out, told // it is the vendor's, and no agent's
		}
		return out, integration.Because(app+" did not say who the agent is", told)
	}
	s.silent = 0
	refusal := &seataccess.Refusal{Actor: seataccess.ByYou}
	_, over := errors.AsType[*call.Over](err)
	switch {
	case no.OfBase:
		refusal.Said = s.Base.Module.Title + " does not take what Crewlet signs in with"
		refusal.Remedy = "Repair the company's own setup of " + s.Base.Module.Title + " first"
	case !over && no.Outcome == module.Refused && len(s.provedBy()) > 0:
		out.CredentialGone, s.said[handle] = true, no.Says
		return out, nil
	case over || no.SignIn && (no.Outcome == module.Refused || no.Outcome == module.Forbidden):
		refusal.Said = app + " does not let whoever signed in for the company look at its account"
		refusal.Remedy = "Sign in again on the connection's own setup first"
	case no.Outcome == module.Refused:
		refusal.Said = app + " does not take what Crewlet signs in with for it"
		refusal.Remedy = "Repair the company's own setup first"
	case no.Outcome == module.Forbidden:
		refusal.Said = app + " knows its account, and does not let it do what is needed"
		refusal.Remedy = "Give the account the access its steps name"
	default:
		refusal.Said = app + " does not know what its setup names"
		refusal.Remedy = "Check each of its answers against " + app
	}
	refusal.Said = quoting(refusal.Said, no.Says)
	return out, refusal
}

// oneAgentEach refuses an account to every agent but one, unless the module says that
// several may share theirs: what arrives for it would wake them all, and what one does
// there the others would read as their own. What a person pasted is one agent's in any
// case, or nobody could take it from one alone: the first one's by name, since a form
// refuses it to another and nothing says who else had it first.
func (s *session) oneAgentEach(in seataccess.ObserveInput, out seataccess.Observation, faults seataccess.SeatFaults) {
	lane := seataccess.Lane(s.Name)
	if !s.Module.SharedAccounts() {
		s.eachItsOwn(in, out, faults, func(handle string) string { return out[handle][lane].AccountID }, func(rec seataccess.Record) string { return rec.Account.ID })
	}
	if !s.Module.Makes() {
		pasted := func(handle string) string {
			var all []string
			for _, by := range s.provedBy() {
				if v, there := s.stored(s.read, handle, "agent."+by.Name); there {
					text, _ := v.(string)
					all = append(all, by.Name+"\x00"+text)
				}
			}
			return strings.Join(all, "\x00")
		}
		s.eachItsOwn(in, out, faults, pasted, func(rec seataccess.Record) string { return pasted(rec.Handle) })
	}
}

// eachItsOwn refuses what of says an agent has to every one but the first that has it,
// which is the one that the ledger already has with it (had).
func (s *session) eachItsOwn(
	in seataccess.ObserveInput, out seataccess.Observation, faults seataccess.SeatFaults,
	of func(handle string) string, had func(seataccess.Record) string,
) {
	owner := map[string]string{}
	for _, handle := range slices.Sorted(maps.Keys(in.Records)) {
		rec := in.Records[handle]
		if !rec.Held() || !s.On(handle) && !s.Module.Makes() {
			continue
		}
		id := had(rec)
		if _, read := out[handle]; id == "" || read && of(handle) != id {
			continue
		}
		if _, taken := owner[id]; !taken {
			owner[id] = handle
		}
	}
	for _, seat := range in.Seats {
		handle := seat.Handle
		if _, read := out[handle]; !read {
			continue
		}
		id := of(handle)
		if id == "" || !s.On(handle) && !s.Module.Makes() {
			continue
		}
		first, taken := owner[id]
		if !taken {
			owner[id] = handle
		} else if first != handle {
			delete(out, handle)
			if s.Module.Makes() {
				faults[handle] = fmt.Errorf("%s's program says that its account is %s, which is %s's", s.Module.Title, id, first)
				continue
			}
			faults[handle] = &seataccess.Refusal{
				Said:   "it signs in to " + s.Module.Title + " as " + s.agents()[first].name + " does",
				Remedy: "Paste what an account of its own signs in with", Actor: seataccess.ByYou,
			}
		}
	}
}

// Apply takes one step. WHICHEVER IT IS, one that the vendor did not answer, or answered with
// an error of its own, says that to whoever reads the agent's row, and never which request it was.
func (s *session) Apply(ctx context.Context, in seataccess.ApplyInput) (seataccess.StepResult, error) {
	res, err := s.take(ctx, in)
	return res, s.told(err)
}

// take takes the one step the engine has, and says what a person's waits for.
func (s *session) take(ctx context.Context, in seataccess.ApplyInput) (seataccess.StepResult, error) {
	if s.Module.Makes() {
		return s.change(ctx, in)
	}
	handle := in.Seat.Handle
	waits := func(what string) (seataccess.StepResult, error) {
		return seataccess.StepResult{Waiting: &seataccess.Waiting{Detail: what + "."}}, nil
	}
	switch op := in.Step.Op; {
	case turnsOff(op):
		return s.off(ctx, in)
	case s.Module.Revokes() && in.Step.By == seataccess.ByCrewlet:
		return s.end(ctx, in)
	}
	switch in.Step.Op {
	case seataccess.OpCreate, seataccess.OpEnable:
		if left := s.left[handle]; len(left) > 0 {
			return waits(fillIn(left))
		}
		return waits(finish)
	case seataccess.OpLevel:
		has, how := "no level that Crewlet knows", "Change it there"
		if len(s.saysHow(in.Step.Op)) > 0 {
			how = strings.TrimRight(in.Step.Text, ".")
		}
		if in.Have.Level != "" {
			has = "the level " + s.levelIn(s.levels(), in.Have.Level)
		}
		return waits("Its account has " + has + " at " + s.Module.Title + ", and you chose " + s.levelIn(s.levels(), in.Want.Level) +
			". " + how + ", or choose its level here")
	case seataccess.OpScope, seataccess.OpGrants:
		return waits(in.Step.Text + ", or choose here what it has there")
	case seataccess.OpMint:
		return waits(quoting(s.Module.Title+" no longer takes its "+words.And(labels(s.provedBy())), s.said[handle]) +
			". Paste a new one")
	}
	return seataccess.StepResult{}, fmt.Errorf("connection: %s: there is no %s for an agent", s.Name, in.Step.Op)
}
