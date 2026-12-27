package connection

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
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
// NOTHING IS MADE OR TAKEN AWAY AT THE VENDOR. A person makes the account there
// and fills in what it signs in with. So an agent turned on waits for that, and
// for one turned off it is forgotten here.
type vendor struct{ *Connection }

func (v vendor) Kind() integration.Kind { return integration.Kind(v.Name) }

func (v vendor) Catalog() seataccess.Catalog {
	fields := v.sealedFields()
	return seataccess.Catalog{
		Kind: v.Kind(), Credentials: fields, Space: v.space(), SignedIn: true,
		Lanes: []seataccess.LaneSpec{{
			Lane: seataccess.Lane(v.Name), CreatedBy: seataccess.ByYou, EnabledBy: seataccess.ByYou,
			EngineHeld: len(fields) == 0, Levels: len(v.Module.Levels()) > 0,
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
// without first.
func (v vendor) sealedFields() []string {
	var first, rest []string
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
		if keep.Issued == nil {
			rest = append(rest, keep.Name)
		}
	}
	return append(first, rest...)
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

// Steps says what a person has to fill in, and what is forgotten.
func (v vendor) Steps(
	seat seataccess.SeatRef, _ seataccess.Lane, op seataccess.Op, want seataccess.Desired, have seataccess.Observed,
) []seataccess.Step {
	step := seataccess.Step{Op: op, By: seataccess.ByYou}
	switch op {
	case seataccess.OpCreate:
		step.Verb, step.Text = seataccess.VerbCreate, v.toFillIn(seat.Handle)
	case seataccess.OpEnable:
		// Which answers there are is the store's to say, and the pass's.
		step.Verb, step.Text = seataccess.VerbEnable, finish
	case seataccess.OpMint:
		if refused := v.provedBy(); have.CredentialGone && len(refused) > 0 {
			step.Verb, step.Text = seataccess.VerbMint, "Paste a new "+words.And(labels(refused))
		}
	case seataccess.OpLevel:
		if len(v.Module.Levels()) == 0 {
			return nil
		}
		step.Verb, step.Text = seataccess.VerbRerole, "Give its account the level "+v.levelNamed(want.Level)+" at "+v.Module.Title
	case seataccess.OpDisable:
		step.Verb, step.By = seataccess.VerbRevoke, seataccess.ByCrewlet
		step.Text = "Forget what it signs in to " + v.Module.Title + " with"
	}
	if step.Text == "" {
		return nil // nothing to do, as for the mint of an agent that has no secret
	}
	return []seataccess.Step{step}
}

const finish = "Finish its setup"

// ToFillIn says what the agent with this handle still has to be given, and is
// empty for one that has it all or is off.
func (c *Connection) ToFillIn(handle string, read Lookup) string {
	if left := (vendor{c}).forAgents().Unanswered(c.answered(read, handle)); c.On(handle) && len(left) > 0 {
		return fillIn(left)
	}
	return ""
}

func fillIn(left []*module.Setting) string { return "Fill in its " + words.And(labels(left)) }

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
}

// ReadFor implements [seataccess.PassReads].
func (r Reads) ReadFor() integration.Kind { return integration.Kind(r.Connection) }

func (v vendor) Open(_ context.Context, in seataccess.OpenInput) (seataccess.Session, error) {
	s := &session{
		vendor: v, read: func(string) (string, bool) { return "", false }, now: time.Now().UTC(),
		left: map[string][]*module.Setting{}, said: map[string]string{},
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
	if reads, ok := in.Reads.(Reads); ok {
		s.sender, s.read = reads.Sender, reads.Read
		return s, nil
	}
	sender, err := call.New(call.Options{Definition: v.Module, Connection: v.Name, Stored: v.Stored(s.read)})
	if err != nil {
		return nil, fmt.Errorf("connection: %s: %w", v.Name, err)
	}
	s.sender = sender
	return s, nil
}

// session is one pass over the agents.
type session struct {
	vendor

	read   Lookup
	sender *call.Caller
	seal   Sealer // nil for a pass that only looks
	now    time.Time

	// left is what an agent was found to still need, and said the vendor's
	// words for refusing its credential: the step that waits says both.
	left map[string][]*module.Setting
	said map[string]string

	// silent counts the agents in a row that the vendor gave no answer for.
	silent int

	ending []integration.Finding
}

// Options is the module's levels, or on and off alone, which no vendor has to be
// asked for.
func (s *session) Options(_ context.Context, lane seataccess.Lane) (seataccess.Options, error) {
	return seataccess.Options{Lane: lane, Levels: s.FixedLevels(lane)}, nil
}

// FixedLevels is the module's levels, least access first ([seataccess.FixedLevels]).
func (v vendor) FixedLevels(seataccess.Lane) []seataccess.Level {
	var out []seataccess.Level
	for _, l := range v.Module.Levels() {
		out = append(out, seataccess.Level{ID: l.Value, Name: l.Label, Note: l.Note, Administers: l.Administers})
	}
	return out
}

// levelNamed is what a person calls the level of that value.
func (v vendor) levelNamed(value string) string {
	for _, l := range v.Module.Levels() {
		if l.Value == value {
			return l.Label
		}
	}
	return value
}

// Findings is each agent's credential that ends soon ([seataccess.Reporter]).
func (s *session) Findings() []integration.Finding { return s.ending }

// Observe asks the vendor who each agent signs in as.
func (s *session) Observe(ctx context.Context, in seataccess.ObserveInput) (seataccess.Observation, error) {
	out, faults := seataccess.Observation{}, seataccess.SeatFaults{}
	// EACH AGENT IS A REQUEST OF ITS OWN, so a sync of one asks for that one,
	// where the records are every agent's.
	for _, seat := range in.Seats {
		handle := seat.Handle
		seen, err := s.observe(ctx, handle, in.Record(handle))
		if err != nil {
			faults[handle] = err
			continue
		}
		out[handle] = map[seataccess.Lane]seataccess.Observed{seataccess.Lane(s.Name): seen}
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

	out := seataccess.Observed{Exists: true, Enabled: true, AccountID: noAccount(handle)}
	if held {
		out.AccountID, out.Account, out.Also = rec.Account.ID, rec.Account.Name, rec.Account.Also
	}
	// UNTIL THE VENDOR SAYS IT ANEW, an account has the level it had, and one
	// nobody asked about yet the level it was made for.
	out.Level = s.agents()[handle].level
	if held {
		if last, read := rec.Lanes[seataccess.Lane(s.Name)]; read && last.Observed.Exists {
			out.Level = last.Observed.Level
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
	for _, fault := range party.Judge(module.Answered{Values: answers, Agent: s.HasAgent}) {
		return out, &seataccess.Refusal{Said: fault.Says, Remedy: "Correct it", Actor: seataccess.ByYou}
	}
	return s.check(ctx, handle, party.Check, out)
}

// noAccount stands for the account of an agent nobody said the account of: the
// module checks none, or its check was not answered yet.
func noAccount(handle string) string { return "crewlet/" + handle }

// Account is who the agent of a ledger record is at the vendor: every id its
// events may name it by, and its name there. ok is false while nobody has said.
func Account(rec seataccess.Record) (ids []string, name string, ok bool) {
	if !rec.Held() || rec.Account.ID == noAccount(rec.Handle) {
		return nil, "", false
	}
	return append([]string{rec.Account.ID}, rec.Account.Also...), rec.Account.Name, true
}

// sealed is each of an agent's fields that something is sealed for.
func (s *session) sealed(handle string) []string {
	return slices.DeleteFunc(s.sealedFields(), func(field string) bool {
		_, there := s.stored(s.read, handle, "agent."+field)
		return !there
	})
}

// behind fails where this node reads nothing sealed for an agent that has
// something. A record whose account is nowhere is closed and its values deleted,
// which a node behind the store would do to what was only just pasted.
func (s *session) behind(ctx context.Context, handle string, held bool) error {
	if !held || s.seal == nil {
		return nil
	}
	for _, field := range s.sealedFields() {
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
	if check == nil {
		return out, nil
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
	if ends, ok := expiry(check, answer, s.now); ok && integration.ExpiresSoon(ends, s.now) {
		s.ending = append(s.ending, integration.Finding{
			Kind: integration.FindingCredentialExpiring, Subject: handle, Title: "Credential expires soon",
			Detail: "What " + s.agents()[handle].name + " signs in to " + s.Module.Title + " with ends on " +
				ends.Format(time.DateOnly) + ", and it can do nothing there from then on",
			Remedy: "Create its replacement and paste it on the Agents tab", ExpiresAt: ends,
		})
	}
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
		return out, fmt.Errorf("%s did not say who the agent is: %w", app, err)
	}
	s.silent = 0
	refusal := &seataccess.Refusal{Actor: seataccess.ByYou}
	switch no.Outcome {
	case module.Refused:
		if len(s.provedBy()) > 0 {
			out.CredentialGone, s.said[handle] = true, no.Says
			return out, nil
		}
		refusal.Said = app + " does not take what Crewlet signs in with for it"
		refusal.Remedy = "Repair the company's own setup first"
	case module.Forbidden:
		refusal.Said = app + " knows its account, and does not let it do what is needed"
		refusal.Remedy = "Give the account the access its steps name"
	default:
		refusal.Said = app + " does not know what its setup names"
		refusal.Remedy = "Check each of its answers against " + app
	}
	refusal.Said = quoting(refusal.Said, no.Says)
	return out, refusal
}

// oneAgentEach refuses an account to every agent but one: what arrives for it
// would wake them all, and what one does there the others would read as their
// own. The agent the ledger has it for keeps it.
func (s *session) oneAgentEach(in seataccess.ObserveInput, out seataccess.Observation, faults seataccess.SeatFaults) {
	lane := seataccess.Lane(s.Name)
	owner := map[string]string{}
	for _, handle := range slices.Sorted(maps.Keys(in.Records)) {
		rec := in.Records[handle]
		if !rec.Held() || !s.On(handle) {
			continue
		}
		if seen, read := out[handle]; !read || seen[lane].AccountID == rec.Account.ID {
			owner[rec.Account.ID] = handle
		}
	}
	for _, seat := range in.Seats {
		handle := seat.Handle
		id := out[handle][lane].AccountID
		if id == "" || !s.On(handle) {
			continue
		}
		first, taken := owner[id]
		if !taken {
			owner[id] = handle
		} else if first != handle {
			delete(out, handle)
			faults[handle] = &seataccess.Refusal{
				Said:   "it signs in to " + s.Module.Title + " as " + s.agents()[first].name + " does",
				Remedy: "Paste what an account of its own signs in with", Actor: seataccess.ByYou,
			}
		}
	}
}

// Apply takes the one step the engine has, and says what a person's waits for.
func (s *session) Apply(_ context.Context, in seataccess.ApplyInput) (seataccess.StepResult, error) {
	handle := in.Seat.Handle
	waits := func(what string) (seataccess.StepResult, error) {
		return seataccess.StepResult{Waiting: &seataccess.Waiting{Detail: what + "."}}, nil
	}
	switch in.Step.Op {
	case seataccess.OpDisable:
		// GONE, and not only off: nothing is left of it that could be turned
		// on again, so turning the agent on asks for it anew.
		return seataccess.StepResult{Gone: true, Did: "Forgot what it signed in to " + s.Module.Title + " with"}, nil
	case seataccess.OpCreate, seataccess.OpEnable:
		if left := s.left[handle]; len(left) > 0 {
			return waits(fillIn(left))
		}
		return waits(finish)
	case seataccess.OpLevel:
		has := "no level that Crewlet knows"
		if in.Have.Level != "" {
			has = "the level " + s.levelNamed(in.Have.Level)
		}
		return waits("Its account has " + has + " at " + s.Module.Title + ", and you chose " + s.levelNamed(in.Want.Level) +
			". Change it there, or choose its level here")
	case seataccess.OpMint:
		return waits(quoting(s.Module.Title+" no longer takes its "+words.And(labels(s.provedBy())), s.said[handle]) +
			". Paste a new one")
	}
	return seataccess.StepResult{}, fmt.Errorf("connection: %s: there is no %s for an agent", s.Name, in.Step.Op)
}
