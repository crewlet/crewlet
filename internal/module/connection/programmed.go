package connection

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT A MODULE'S PROGRAM DOES FOR AN AGENT'S ACCOUNT, in the terms the engine has
// of its own integrations. What is asked is internal/module/ask's, and which change
// an agent needs is the sync's: here one is made from the other.

// changeWords are a change's one sentence where the file has none, and what each is
// drawn as.
var changeWords = map[seataccess.Op]struct {
	verb      seataccess.StepVerb
	say, with string // with is for a module that has levels
}{
	seataccess.OpCreate:  {seataccess.VerbCreate, "Create its account", "Create its account with the level {level}"},
	seataccess.OpEnable:  {seataccess.VerbEnable, "Turn its account back on", "Turn its account back on with the level {level}"},
	seataccess.OpLevel:   {seataccess.VerbRerole, "Give its account the level {level}", ""}, // [vendor.usual] says permissions
	seataccess.OpScope:   {seataccess.VerbScope, "Let its account reach {scope}", ""},
	seataccess.OpMint:    {seataccess.VerbMint, "Make what it signs in with", ""},
	seataccess.OpDisable: {seataccess.VerbDisable, "Turn its account off", ""},
	seataccess.OpRevoke:  {seataccess.VerbRevoke, "Delete what it signs in with", ""},
	seataccess.OpRemove:  {seataccess.VerbRemove, "Delete its account", ""},
	seataccess.OpRotate:  {seataccess.VerbRotate, "Make it a new credential and delete the old one", ""},
	seataccess.OpRetire:  {seataccess.VerbRevoke, "Delete the credentials it no longer uses", ""},
}

// changes says whether an agent of the module's can need op at all.
func (v vendor) changes(op seataccess.Op) bool {
	switch op {
	case seataccess.OpLevel:
		return v.hasLevels() || v.ofPermissions()
	case seataccess.OpMint, seataccess.OpRetire:
		return v.Module.Agent.Brings()
	case seataccess.OpRevoke:
		return v.Module.Agent.Revocable()
	case seataccess.OpRotate:
		return v.Module.Agent.Brings() && v.Module.Agent.Access.Rotates
	}
	return true
}

func (v vendor) hasLevels() bool { return len(v.Module.Levels()) > 0 || v.Module.ListsLevels() }

// ofPermissions reports a module that gives its agents permissions one by one.
func (v vendor) ofPermissions() bool { return len(v.Module.Permissions()) > 0 }

// stepsOf is how many steps op has.
func (v vendor) stepsOf(op seataccess.Op) int {
	return max(1, len(v.Module.Agent.Access.Changes[string(op)]))
}

// changeSteps draws the steps the program takes, in the file's words.
func (v vendor) changeSteps(in seataccess.StepsInput) []seataccess.Step {
	if !v.changes(in.Op) {
		return nil
	}
	return v.worded(in, seataccess.ByCrewlet)
}

// saysHow is the file's own sentences for a change, none where the engine's has to do.
func (v vendor) saysHow(op seataccess.Op) []module.ChangeStep {
	if v.Module.Agent == nil || v.Module.Agent.Access == nil {
		return nil
	}
	return v.Module.Agent.Access.Changes[string(op)]
}

// worded is a change's steps in the file's words, or the one in the engine's.
func (v vendor) worded(in seataccess.StepsInput, by seataccess.StepActor) []seataccess.Step {
	verb, text := v.usual(in)
	said := v.saysHow(in.Op)
	if len(said) == 0 {
		return []seataccess.Step{{Op: in.Op, Verb: verb, By: by, Text: text}}
	}
	fill := func(place string) (string, error) {
		switch place {
		case "level":
			return v.levelOf(in), nil
		case "scope":
			return v.scopeNamed(in.Options, in.Want.Scope), nil
		case "account":
			if in.Have.Account == "" {
				return "its account", nil
			}
			return in.Have.Account, nil
		}
		return in.Seat.Name, nil
	}
	out := make([]seataccess.Step, 0, len(said))
	for _, s := range said {
		text, err := s.Say.Fill(fill)
		if err != nil {
			text = s.Say.String()
		}
		step := seataccess.Step{Op: in.Op, Verb: verb, By: by, Text: text, Note: s.Note}
		if s.Verb != "" {
			step.Verb = seataccess.StepVerb(s.Verb)
		}
		out = append(out, step)
	}
	return out
}

// usual is a change's one sentence, and what it is drawn as.
func (v vendor) usual(in seataccess.StepsInput) (seataccess.StepVerb, string) {
	usual := changeWords[in.Op]
	if in.Op == seataccess.OpGrants {
		usual.verb, usual.say = v.grantWords(in)
	}
	text := usual.say
	switch {
	case v.ofPermissions() && in.Op == seataccess.OpLevel:
		text = "Change what its account may do to {level}"
	case v.ofPermissions() && usual.with != "":
		text += " with {level}"
	case usual.with != "" && v.hasLevels():
		text = usual.with
	}
	text = strings.NewReplacer(
		"{level}", v.levelOf(in), "{scope}", v.scopeNamed(in.Options, in.Want.Scope),
	).Replace(text)
	return usual.verb, text + " at " + v.Module.Title
}

// levelOf is what a person calls what an agent is to have: its level, or its permissions.
// Of an account that changes those are the ones that do.
func (v vendor) levelOf(in seataccess.StepsInput) string {
	if !v.ofPermissions() {
		return v.levelIn(in.Options, in.Want.Level)
	}
	held := map[string]module.PermissionLevel{}
	if in.Op == seataccess.OpLevel {
		held = in.Have.Permissions
	}
	var keys []string
	for _, p := range v.Module.Permissions() {
		if in.Want.Permissions[p.Key] != held[p.Key] {
			keys = append(keys, p.Key)
		}
	}
	if len(keys) == 0 {
		return "no permissions"
	}
	return v.Module.PermissionWords(in.Want.Permissions, keys)
}

// levelIn is what a person calls a level: as the vendor calls it now or did last, or as
// the file has it.
func (v vendor) levelIn(o seataccess.Options, level string) string {
	if name, known := o.LevelNamed(level); known {
		return name
	}
	return v.levelNamed(level)
}

func (v vendor) scopeNamed(o seataccess.Options, scope []string) string {
	reach := v.Module.Reach()
	if reach == nil {
		return "everything"
	}
	if len(scope) == 0 {
		return reach.Empty
	}
	names := make([]words.Said, 0, len(scope))
	for _, entry := range scope {
		name := o.ScopeName(entry)
		if name == entry {
			name = v.lastNamed().ScopeName(entry)
		}
		names = append(names, words.Said(name))
	}
	return words.AndMore(names, 5)
}

// grantWords say which permissions beside its level an agent is given and which it
// loses.
func (v vendor) grantWords(in seataccess.StepsInput) (seataccess.StepVerb, string) {
	named := func(grants []seataccess.Grant) string {
		out := make([]words.Said, 0, len(grants))
		for _, g := range grants {
			name := g.Permission
			if entry, ok := in.Options.Grantable(g.Permission); ok {
				name = entry.Name
			}
			if len(g.Scope) > 0 {
				name += " on " + v.scopeNamed(in.Options, g.Scope)
			}
			out = append(out, words.Said(name))
		}
		return words.AndMore(out, 5)
	}
	less := func(a, b []seataccess.Grant) []seataccess.Grant {
		return slices.DeleteFunc(slices.Clone(a), func(g seataccess.Grant) bool {
			return slices.ContainsFunc(b, func(h seataccess.Grant) bool { return seataccess.GrantKey(g) == seataccess.GrantKey(h) })
		})
	}
	more, gone := less(in.Want.Grants, in.Have.Grants), less(in.Have.Grants, in.Want.Grants)
	switch {
	case len(gone) == 0:
		return seataccess.VerbGrant, "Give its account " + named(more)
	case len(more) == 0:
		return seataccess.VerbUngrant, "Take " + named(gone) + " from its account"
	}
	return seataccess.VerbGrant, "Give its account " + named(more) + ", and take " + named(gone) + " from it"
}

// grantTerms are how an agent and whoever decides for it read a grant.
func (v vendor) grantTerms() seataccess.GrantTerms {
	g := v.Module.Grantable()
	if g == nil {
		return seataccess.GrantTerms{}
	}
	out := seataccess.GrantTerms{
		Refusal:    cmp.Or(g.Refusal, "an answer that the account may not"),
		Permission: cmp.Or(g.Permission, "what "+v.Module.Title+" calls it"),
		Whole:      g.Whole, Account: g.Account,
	}
	if reach := v.Module.Reach(); reach != nil {
		out.Scope = "each " + reach.One + " by its name, else " + g.Whole
	}
	return out
}

// noProgram is a look or a change on a node that cannot run the program.
func (c *Connection) noProgram() error {
	return fmt.Errorf("connection: %s: this node has nothing that runs its program", c.Name)
}

// offer is what the program says can be given, asked once a session.
func (s *session) offer(ctx context.Context) (*ask.OptionsAnswer, error) {
	if s.offered != nil || s.unoffered != nil {
		return s.offered, s.unoffered
	}
	if s.asker == nil {
		return nil, s.noProgram()
	}
	answer, err := s.asker.Offer(ctx)
	if refused, ok := errors.AsType[*ask.Refused](err); ok {
		s.unoffered = s.refusal(refused) // for the next agent as well
		return nil, s.unoffered
	}
	// AN ACCOUNT NOBODY READ YET IS NO FAILURE EITHER: the sync that reads it asks this
	// first, so the first agent would wait for itself.
	if s.nobody = errors.Is(err, ask.ErrNobody) || errors.Is(err, ask.ErrUnread); s.nobody {
		answer, err = s.unseen(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", s.Module.Title, err)
	}
	s.offered = answer
	return answer, nil
}

// unseen is what can be given where the program looks with the agents' accounts and none
// is known yet. THE FIRST AGENT IS ALWAYS HERE, so a person can name what it reaches.
func (s *session) unseen() *ask.OptionsAnswer {
	out := &ask.OptionsAnswer{}
	if reach := s.Module.Reach(); reach != nil {
		out.Scope = &ask.ScopeOffer{Open: true, WhyNot: "Once an agent is on here, this lists what " + s.Module.Title + " shows it. Name the first " +
			reach.One + " yourself."}
	}
	return out
}

// fromProgram adds what the program says to what the file fixes.
func (s *session) fromProgram(ctx context.Context, out seataccess.Options) (seataccess.Options, error) {
	answer, err := s.offer(ctx)
	if err != nil {
		return seataccess.Options{}, err
	}
	out.ActionURL, out.VendorAccount, out.GrantsUnseen = answer.Where, answer.VendorAccount, s.nobody
	out.Live, out.OwnUnavailable = s.Module.ListsLevels(), closed(answer.Own)
	for _, l := range answer.Levels {
		if out.Live {
			out.Levels = append(out.Levels, seataccess.Level{ID: l.Value, Name: l.Label, Note: l.Note,
				Administers: l.Administers, Unavailable: closed(l.Closed)})
			continue
		}
		for i := range out.Levels {
			if out.Levels[i].ID == l.Value {
				out.Levels[i].Unavailable = closed(l.Closed)
			}
		}
	}
	for _, p := range answer.Permissions {
		for i := range out.Permissions {
			if out.Permissions[i].Key == p.Value {
				out.Permissions[i].Unavailable = closed(p.Closed)
			}
		}
	}
	reach := s.Module.Reach()
	if reach == nil {
		return out, nil
	}
	if reach.Shape != nil {
		out.ScopeTyped, out.ScopeFormat = reach.Shape.InBrowser(), reach.Shape.Says
	}
	if answer.Scope == nil {
		out.ScopeUnlisted = s.Module.Title + " did not say what there is to choose"
		return out, nil
	}
	out.ScopeOpen, out.ScopeUnlisted = answer.Scope.Open, answer.Scope.WhyNot
	put := func(to *map[string]string, entry, value string) {
		if value == "" {
			return
		}
		if *to == nil {
			*to = map[string]string{}
		}
		(*to)[entry] = value
	}
	for _, e := range answer.Scope.Entries {
		out.Scope = append(out.Scope, e.Value)
		put(&out.ScopeNames, e.Value, e.Label)
		put(&out.ScopeDetails, e.Value, e.Detail)
		put(&out.ScopeGroups, e.Value, e.Group)
	}
	return out, nil
}

// SpendAccounts implements [seataccess.Spender]. A module without `spend` is asked nothing.
func (s *session) SpendAccounts(ctx context.Context) (accounts []seataccess.SpendAccount, unlisted string, err error) {
	if s.Module.Spend == nil {
		return nil, "", nil
	}
	answer, err := s.offer(ctx)
	switch {
	case err != nil:
		return nil, "", err
	case s.nobody:
		return nil, "Once an agent is on here, this lists the accounts " + s.Module.Title + " shows it.", nil
	}
	accounts = make([]seataccess.SpendAccount, 0, len(answer.Spend))
	for _, a := range answer.Spend {
		accounts = append(accounts, seataccess.SpendAccount{ID: a.ID, Name: a.Name, Currency: a.Currency})
	}
	return accounts, "", nil
}

// levels is what the program listed, for the name of one.
func (s *session) levels() seataccess.Options {
	var out seataccess.Options
	if s.offered != nil {
		for _, l := range s.offered.Levels {
			if l.Label != "" {
				out.Levels = append(out.Levels, seataccess.Level{ID: l.Value, Name: l.Label})
			}
		}
	}
	return out
}

// closed is why something can't be given yet and what opens it, in one text.
func closed(c *ask.Closed) string {
	if c == nil {
		return ""
	}
	if c.Fix == "" {
		return c.Why
	}
	return strings.TrimRight(c.Why, ".") + ". " + c.Fix
}

// granting is a [session] of a module that gives permissions beside a level.
type granting struct{ *session }

// GrantCatalogue implements [seataccess.Granter].
func (g granting) GrantCatalogue(ctx context.Context, _ seataccess.Lane) ([]seataccess.GrantEntry, []string, error) {
	answer, err := g.offer(ctx)
	if err != nil {
		return nil, nil, err
	}
	scope := answer.GrantScope
	if scope == nil && answer.Scope != nil {
		for _, e := range answer.Scope.Entries {
			scope = append(scope, e.Value)
		}
	}
	kind := seataccess.GrantScopeKind("entry")
	if reach := g.Module.Reach(); reach != nil {
		kind = seataccess.GrantScopeKind(reach.One)
	}
	out := make([]seataccess.GrantEntry, 0, len(answer.Grants))
	for _, o := range answer.Grants {
		e := seataccess.GrantEntry{
			ID: o.Value, Name: o.Label, Group: o.Group, ScopeKind: kind, Write: !o.Reads, InLevel: o.InLevel, Note: o.Note,
			MaxHours: min(o.AtMostHours, seataccess.MaxGrantHours),
		}
		if e.Name == "" {
			e.Name = o.Value
		}
		if o.Account {
			e.ScopeKind = seataccess.GrantScopeAccount
		}
		if c := o.Closed; c != nil {
			if e.Unavailable, e.ActionURL = c.Why, c.URL; c.Fix != "" {
				e.Missing = []string{c.Fix}
			}
		}
		out = append(out, e)
	}
	return out, scope, nil
}

// member is what the engine knows of an agent, for a question about its account. One that a
// person makes is nobody's yet until the program said whose it is ([noAccount]).
func (c *Connection) member(seat seataccess.SeatRef, want seataccess.Desired, rec *seataccess.Record) ask.Member {
	m := ask.Member{Agent: ask.Agent{Handle: seat.Handle, Name: seat.Name}, On: want.Enabled, Access: accessOf(want)}
	if rec == nil {
		return m
	}
	m.Tried = rec.Tried
	if rec.Held() && Known(*rec) {
		m.Account = &ask.Account{ID: rec.Account.ID, Name: rec.Account.Name, Also: rec.Account.Also}
	}
	m.Credential = credentialOf(rec.Credential)
	if applied := rec.Lanes[seataccess.Lane(c.Name)].Applied; applied != nil {
		access := accessOf(*applied)
		m.Applied = &access
	}
	return m
}

// credentialOf is what a question says of an agent's credential, nil where it has none.
func credentialOf(c *seataccess.Credential) *ask.Credential {
	if c == nil {
		return nil
	}
	return &ask.Credential{ID: c.ID, Since: c.MintedAt}
}

// wanted is what the company document gives an agent at fleet's time.
func (c *Connection) wanted(handle string, fleet fleettime.Clock) seataccess.Desired {
	want := c.agents()[handle].want
	if len(want.Grants) > 0 {
		want.Grants = seataccess.LiveGrants(want.Grants, fleet)
	}
	return want
}

// Access is who the agent with this handle works as there, empty where nobody chooses that, and
// what it may do at fleet's time, as a program is told both.
func (c *Connection) Access(handle string, fleet fleettime.Clock) (ask.As, ask.Access) {
	var as ask.As
	switch {
	case c.Module.CompanyOr() == "":
	case c.WorksAsCompany(handle):
		as = ask.AsCompany
	default:
		as = ask.AsOwn
	}
	return as, accessOf(c.wanted(handle, fleet))
}

func accessOf(d seataccess.Desired) ask.Access {
	out := ask.Access{Level: d.Level, Permissions: d.Permissions, Scope: d.Scope}
	for _, g := range d.Grants {
		out.Grants = append(out.Grants, ask.Grant{Permission: g.Permission, Scope: g.Scope})
	}
	return out
}

func grantsOf(a ask.Access) []seataccess.Grant {
	var out []seataccess.Grant
	for _, g := range a.Grants {
		out = append(out, seataccess.Grant{Permission: g.Permission, Scope: g.Scope})
	}
	return out
}

// known is what the engine knows of an agent before anybody is asked, and whether the
// program is to say more.
func (s *session) known(ctx context.Context, handle string, rec *seataccess.Record) (seataccess.Observed, bool, error) {
	if !s.Module.Makes() {
		out, err := s.observe(ctx, handle, rec)
		// ONE THAT WAITS FOR A PERSON'S ANSWER has nothing to be read with.
		return out, err == nil && s.Module.Looks() && s.On(handle) && out.Exists && out.Enabled, err
	}
	held, on := rec != nil && rec.Held(), s.On(handle)
	if on {
		if s.seal != nil {
			if err := s.make(ctx, s.seal, handle); err != nil {
				return seataccess.Observed{}, false, err
			}
		}
		party, answers := s.forAgents(), s.answered(s.read, handle)
		s.left[handle] = party.Unanswered(answers)
		if err := s.wrong(party, answers); err != nil {
			return seataccess.Observed{}, false, err
		}
	}
	if !on && !held && (rec == nil || rec.Tried.IsZero()) {
		return seataccess.Observed{}, false, nil
	}
	var out seataccess.Observed
	if fields := s.sealedFields(); s.Module.Agent.Brings() {
		if slices.Contains(s.sealed(handle), fields[0]) {
			out.Credential = &seataccess.Credential{Variable: s.SecretName(fields[0], handle)}
			if rec == nil || rec.Credential == nil {
				out.Credential.MintedAt = s.now // when it was found, for one that nobody recorded
			}
		} else if err := s.behind(ctx, handle, held && rec.Credential != nil); err != nil {
			return seataccess.Observed{}, false, err
		}
	}
	return out, true, nil
}

// look has the program say what each of these agents has, which out holds what the
// engine knows of. One of them it could not read is that one's fault.
func (s *session) look(
	ctx context.Context, in seataccess.ObserveInput, seats []seataccess.SeatRef, out seataccess.Observation, faults seataccess.SeatFaults,
) error {
	if s.asker == nil {
		return s.noProgram()
	}
	members, handles := make([]ask.Member, 0, len(seats)), make([]string, 0, len(seats))
	for _, seat := range seats {
		want := s.wanted(seat.Handle, in.Fleet)
		want.Enabled = s.On(seat.Handle)
		members, handles = append(members, s.member(seat, want, in.Record(seat.Handle))), append(handles, seat.Handle)
	}
	var err error
	if s.beside, err = s.besides(ctx, s.records, handles); err != nil {
		return err
	}
	for i := range members {
		members[i].Beside = s.beside[members[i].Handle]
	}
	all, err := s.asker.Accounts(ctx, members)
	if refused, ok := errors.AsType[*ask.Refused](err); ok {
		return s.refusal(refused)
	}
	if err != nil {
		return s.told(fmt.Errorf("%s: %w", s.Module.Title, err))
	}
	lane := seataccess.Lane(s.Name)
	for _, seat := range seats {
		said := s.settled(all[seat.Handle], in.Record(seat.Handle), in.Fleet)
		seen, err := s.seen(seat.Handle, said, in.Record(seat.Handle), out[seat.Handle][lane])
		if err != nil {
			delete(out, seat.Handle)
			faults[seat.Handle] = err
			continue
		}
		out[seat.Handle] = map[seataccess.Lane]seataccess.Observed{lane: seen}
		if said.There {
			s.looked[seat.Handle] = said
		}
	}
	return nil
}

// settled is what the program said of an agent, but for what the vendor has not caught up
// with: until the last change has settled there, an account that differs from what it was
// given is read from before that change. Taken as it is said, a new account would be made
// again, one just turned on would count as turned off by hand, and a change would be made
// twice, the second time as somebody else's undone. Only the engine can tell, since the
// program is not told that anything settles.
func (s *session) settled(said *ask.Seen, rec *seataccess.Record, fleet fleettime.Clock) *ask.Seen {
	if said.Refused != nil || said.Failed != "" || rec == nil || !rec.Held() {
		return said
	}
	applied := rec.Lanes[seataccess.Lane(s.Name)].Applying(fleet)
	if applied == nil {
		return said
	}
	out := *said // its ID as well: another account is no older answer, and is refused as one
	if !out.There {
		out = ask.Seen{There: true, ID: rec.Account.ID, Name: rec.Account.Name, Also: rec.Account.Also}
	}
	out.On = applied.Enabled
	if applied.Enabled {
		out.Access = accessOf(*applied)
	}
	if out.Credential == ask.Gone {
		out.Credential = ""
	}
	return &out
}

// seen is what the program said of an agent, over what the engine knew.
func (s *session) seen(
	handle string, seen *ask.Seen, rec *seataccess.Record, out seataccess.Observed,
) (seataccess.Observed, error) {
	app := s.Module.Title
	switch {
	case seen.Refused != nil:
		return out, s.refusal(seen.Refused)
	case seen.Failed != "":
		run := &host.RunError{Module: s.Module.Name, Reason: host.Failed, Why: seen.Failed}
		if plain, away := errors.AsType[*integration.Plain](s.plainly(seen.Heard.Fault(run, seen.Failed))); away {
			return out, plain // it is the vendor's, and no agent's
		}
		return out, fmt.Errorf("%s did not say what its account is: %s", app, seen.Failed)
	}
	makes := s.Module.Makes()
	switch held := rec != nil && rec.Held(); {
	case makes && !seen.There:
		return seataccess.Observed{}, nil
	case !seen.There && len(s.provedBy()) > 0:
		out.CredentialGone = true
		return out, nil
	case !seen.There:
		return out, &seataccess.Refusal{
			Said: app + " has no account for what its setup names", Remedy: "Check each of its answers", Actor: seataccess.ByYou,
		}
	case makes && held && seen.ID != rec.Account.ID:
		return out, fmt.Errorf("%s answered with the account %s for one it made as %s", app, seen.ID, rec.Account.ID)
	case !makes && !seen.On:
		return out, &seataccess.Refusal{Said: "its account is turned off at " + app, Remedy: "Turn it on there", Actor: seataccess.ByYou}
	}
	out.Exists, out.Enabled = true, seen.On
	switch {
	case out.Enabled:
		out.DisabledBy = ""
	case rec == nil || !rec.Held() && rec.Tried.IsZero():
		// THE ENGINE HAS NO RECORD OF IT, so somebody else may have turned it off, and
		// only a person turns it on again. One a create left behind is the engine's own.
		out.DisabledBy = seataccess.DisabledByHand
	}
	out.AccountID, out.Account, out.Also = seen.ID, seen.Name, seen.Also
	out.Level, out.Scope, out.Grants = seen.Level, seen.Scope, grantsOf(seen.Access)
	out.Permissions, out.Ceiling = seen.Permissions, seen.Ceiling
	for _, r := range seen.Retired {
		out.Retired = append(out.Retired, seataccess.Retired{Label: r.Label, Since: r.Since})
	}
	out.CredentialGone = seen.Credential == ask.Gone || makes && s.toRenew(rec, seen.Ends)
	if !makes || !s.Module.Agent.Brings() {
		s.endsSoon(handle, seen.Ends)
	}
	return out, nil
}

// toRenew reports a credential of the program's that ends soon enough to make the
// next one now, which is what the sync does for one that is gone. One that never
// lasts long is renewed once two thirds of its time are over, and not on every pass.
func (s *session) toRenew(rec *seataccess.Record, ends time.Time) bool {
	if ends.IsZero() || rec == nil || rec.Credential == nil || !s.Module.Agent.Brings() || !integration.ExpiresSoon(ends, s.now) {
		return false
	}
	made := rec.Credential.MintedAt
	return made.IsZero() || !ends.After(made) || s.now.Sub(made) > ends.Sub(made)*2/3
}

// endsSoon tells that what an agent signs in with ends soon, nothing where ends is the
// zero time.
func (s *session) endsSoon(handle string, ends time.Time) {
	if ends.IsZero() || !integration.ExpiresSoon(ends, s.now) {
		return
	}
	remedy := "Create its replacement and paste it on the Agents tab"
	if s.Module.Makes() {
		remedy = "Renew it at " + s.Module.Title
	}
	s.ending = append(s.ending, integration.Finding{
		Kind: integration.FindingCredentialExpiring, Subject: handle, Title: "Credential expires soon",
		Detail: "What " + s.agents()[handle].name + " signs in to " + s.Module.Title + " with ends on " +
			ends.Format(time.DateOnly) + ", and it can do nothing there from then on",
		Remedy: remedy, ExpiresAt: ends,
	})
}

// refusal is a program's word that a person has to do something.
func (c *Connection) refusal(r *ask.Refused) *seataccess.Refusal {
	remedy := r.Remedy
	if remedy == "" {
		remedy = "Check it at " + c.Module.Title
	}
	return &seataccess.Refusal{Said: unstopped(r.Said), Remedy: unstopped(remedy), ActionURL: r.URL, Actor: seataccess.ByYou}
}

// change has the program take one step.
//
// WHAT IT MADE IS SAID WHATEVER BECAME OF THE STEP: an account and a sealed
// credential are there after a step that was refused or never answered.
func (s *session) change(ctx context.Context, in seataccess.ApplyInput) (seataccess.StepResult, error) {
	handle, op := in.Seat.Handle, in.Step.Op
	if s.asker == nil || s.seal == nil {
		return seataccess.StepResult{}, s.noProgram()
	}
	if op == seataccess.OpRevoke && !in.Record.Held() {
		return seataccess.StepResult{Did: "What it signed in with went with its account"}, nil
	}
	takesAway := op == seataccess.OpDisable || op == seataccess.OpRevoke || op == seataccess.OpRemove
	if left := s.left[handle]; len(left) > 0 && !takesAway {
		return seataccess.StepResult{Waiting: &seataccess.Waiting{Detail: fillIn(left) + "."}}, nil
	}
	if brings(op) && len(s.Module.Trips()) > 0 && s.asker.Back(handle) == "" {
		// BEFORE ANYTHING IS MADE, since an app is made with the address it sends people
		// back to, and nobody could finish one that has none.
		return seataccess.StepResult{}, &seataccess.Refusal{Said: s.Module.Title + " has to send somebody back to Crewlet for this, " +
			"and Crewlet does not know its own address", Remedy: "Set api.external_url", Actor: seataccess.ByYou}
	}
	q := ask.ChangeQuestion{
		Change: string(op), Step: in.Step.Index, Steps: s.stepsOf(op), Agent: s.member(in.Seat, in.Want, in.Record), Have: s.looked[handle],
	}
	q.Agent.Beside = s.beside[handle]
	// THE ONE IT HAD BEFORE THE CHANGE, to the change's end: the record has a new one from
	// the step that made it, and a later step that deletes the old one would delete that.
	q.Agent.Credential = credentialOf(in.Credential)
	var res seataccess.StepResult
	kept := map[string]bool{} // by this step and the change's earlier ones
	for _, p := range in.Prior {
		q.Before = append(q.Before, ask.Before{ID: p.AccountID, Name: p.Account, Also: p.Also, Off: p.Disabled, Gone: p.Gone, Made: p.CredentialID})
		for _, field := range p.Kept {
			kept[field] = true
		}
	}
	answer, err := s.asker.Change(ctx, q, func(ctx context.Context, agent, name, value string) error {
		if err := s.seal.Record(ctx, s.SecretName(name, agent), value); err != nil {
			return err
		}
		if err := s.seal.Flush(ctx); err != nil {
			return err
		}
		if agent == "" {
			return nil // the company's, whose names say nothing of what the agent has
		}
		if !slices.Contains(res.Kept, name) {
			res.Kept = append(res.Kept, name)
		}
		kept[name] = true
		return nil
	})
	if err != nil {
		if _, unfinished := errors.AsType[*ask.Unfinished](err); unfinished {
			err = fmt.Errorf("%w: %w", seataccess.ErrUnanswered, err)
		}
		return res, s.told(fmt.Errorf("%s: %w", s.Module.Title, err))
	}
	res.CredentialID, res.Did = answer.Made, answer.Did
	if answer.ID != "" && !in.Record.Held() {
		res.AccountID, res.Account, res.Also = answer.ID, answer.Name, answer.Also
	}
	switch {
	case answer.Refused != nil:
		return res, s.refusal(answer.Refused)
	case answer.Waits != nil:
		res.Waiting = &seataccess.Waiting{ActionURL: answer.Waits.URL, Detail: answer.Waits.For}
		if trip, ok := s.Module.Trip(answer.Waits.Trip); ok {
			res.Waiting.Trip = &seataccess.Trip{Name: trip.Name, Label: trip.Label}
		}
		return res, nil
	}
	last := in.Step.Index == q.Steps-1
	res.Disabled = answer.Off || last && op == seataccess.OpDisable && !answer.Gone
	res.Gone = answer.Gone
	for _, k := range s.forAgents().Keeps {
		// A NEW VALUE STANDS WHERE THE DEAD ONE STOOD, so only what was not made
		// anew is cleared.
		dead := slices.Contains(answer.Dead, k.Name) || last && op == seataccess.OpRevoke && k.Revocable()
		if k.By == module.ByProgram && dead && !kept[k.Name] {
			res.Revoked = append(res.Revoked, k.Name)
		}
	}
	if settles := answer.SettlesIn(); settles > 0 {
		res.Settling = &seataccess.StepSettling{Reason: s.Module.Title + " is still applying the change", Until: time.Now().Add(settles)}
	}
	if last {
		if s.fromTrip(in, res) {
			res.Kept = append(res.Kept, s.sealedFields()[0])
			kept[s.sealedFields()[0]] = true
		}
		return res, s.shortOf(in, res, kept)
	}
	return res, nil
}

// brings reports a change that ends with the agent having something to sign in with.
func brings(op seataccess.Op) bool {
	switch op {
	case seataccess.OpCreate, seataccess.OpEnable, seataccess.OpMint, seataccess.OpRotate:
		return true
	}
	return false
}

// fromTrip reports that a person brought back what this change was to bring, while it
// waited for them. It is the change's all the same, and nobody recorded it yet.
func (s *session) fromTrip(in seataccess.ApplyInput, res seataccess.StepResult) bool {
	if op := in.Step.Op; len(s.Module.Trips()) == 0 || !s.Module.Agent.Brings() || !brings(op) || op == seataccess.OpRotate {
		return false
	}
	it := s.sealedFields()[0]
	return in.Record.Credential == nil && !slices.Contains(slices.Concat(res.Kept, res.Revoked), it) && slices.Contains(s.sealed(in.Seat.Handle), it)
}

// shortOf is what a change that says it is done has not brought.
func (s *session) shortOf(in seataccess.ApplyInput, res seataccess.StepResult, kept map[string]bool) error {
	op := in.Step.Op
	if op == seataccess.OpCreate && res.AccountID == "" && !in.Record.Held() {
		return fmt.Errorf("%s's program says that it made the account, and not which one it is", s.Module.Title)
	}
	makes := brings(op) && (op != seataccess.OpEnable || in.Have.Credential == nil)
	if fields := s.sealedFields(); makes && s.Module.Agent.Brings() && !kept[fields[0]] {
		return fmt.Errorf("%s's program says that it is done, and brought nothing that the agent signs in with", s.Module.Title)
	}
	return nil
}
