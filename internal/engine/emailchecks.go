package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/auxspend"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/chain"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/toolsession"
)

// THE CHECKS OF AGENTS' EMAIL, ASKED. internal/email/mailcheck writes the questions and says
// what the answers come to. Here each is put to one of the two models that the company chose
// (`email.checks`), as a closed decision (closeddecision.go): the model has no tool but the one
// its word comes by, no web and no memory, and is told nothing but the question.
//
// NO WORD IS EVER MADE UP. Whatever keeps a model from giving one is an error that says which
// it was ([emailNoWord]), and whoever asked has the email wait.
//
// NOTHING ELSE THAT A MODEL OR ITS PROGRAM SAYS IS HANDED ON. Both have just read what a
// stranger wrote and may repeat it in a failure, so an error from here has the engine's words
// alone and may be logged.

const (
	// emailCheckTime is how long one check may take, with both its looks and what it waits in
	// line: what any closed question has. A look takes one to five seconds (measured, up to
	// 100 KB). Whoever waits for the word may give up sooner, and lets the check go on.
	emailCheckTime = decisionTimeout

	// emailCheckMember is how long one member of a fleet has for a look, so that one that
	// hangs leaves time for two more: six times the longest look.
	emailCheckMember = emailCheckTime / 3

	// emailCheckHome, with the node's id behind it, is where the checks' programs keep their
	// files ([llm.WithSeat]), and emailTryHome where those of [EmailCheckAsk] do: apart from
	// every agent's and helper's, since no handle has a colon. A HOME IS ONE PROCESS'S AT A
	// TIME, for as long as a call is in it, so with one for all whoever tries two models
	// beside a running node would have its checks wait, and so would two nodes that keep one
	// state directory.
	emailCheckHome = "email:checks:"
	emailTryHome   = "email:eval"
)

// emailChecker checks email with the company's two models, on the settings that this node runs
// at that moment.
type emailChecker struct{ e *Engine }

// Ready is whether both models can be asked now, which it knows without asking one, and the
// name of what is asked: the prompt's version and both models. A word is about an email only
// as long as that name stays the same.
func (c emailChecker) Ready(ctx context.Context) (with string, err error) {
	if err := c.off(); err != nil {
		return "", err
	}
	company := c.e.Company()
	with = mailcheck.VersionIn
	for _, second := range []bool{false, true} {
		m, err := c.model(ctx, company, second)
		if err != nil {
			return "", err
		}
		with += " " + m.what()
	}
	// Nobody knows yet who writes, so this is what holds for everybody.
	meter := c.meter(company, checkFirstOfAll)
	if err := meter.room(ctx); err != nil {
		if noWordIn(err).Why == noWordSpent {
			meter.Refused(ctx) // The email is turned away here, so the full counter says that it refused one.
		}
		return "", err
	}
	return with, nil
}

// off is that the company has no email at this moment, or nil while it has.
func (c emailChecker) off() error {
	if c.e.emailOn() != nil {
		return &emailNoWord{Why: noWordOff}
	}
	return nil
}

// In checks an email that came in ([mailcheck.In]), with what its writer wrote before in the same
// conversation. The looks are those of the models that were asked, also beside an error: one that gave no
// word is among them, and one that broke off, whose tokens are spent as well. One that nobody could ask is
// not.
func (c emailChecker) In(ctx context.Context, m email.Case) (email.Word, []email.Look, error) {
	isNew := m.Writer.Who == email.WhoOutsider && m.New
	of := checkFor{rank: checkKnown, shares: book.SharesOf(m.Writer.Who, email.KindMail, isNew)}
	switch {
	case m.Writer.Who == email.WhoPerson:
		of.rank = checkFirst
	case isNew:
		of.rank = checkNew
	}
	var looks []email.Look
	word, err := c.check(ctx, "in", of, func(ctx context.Context, a checkAsker) (word email.Word, err error) {
		if m.Earlier, err = c.earlier(ctx, m.Joins); err != nil {
			return "", err
		}
		word, looks, err = mailcheck.In(ctx, a.ask, m)
		return word, err
	})
	if last := len(looks) - 1; err != nil && last >= 0 && !looks[last].Broke && !errors.Is(err, mailcheck.ErrNoWord) {
		looks = looks[:last]
	}
	return word, looks, err
}

// earlier is what the emails say that one joins, as much of it as the check reads, and that there were more
// where that is not all. WHERE NOBODY CAN SAY WHAT THAT WAS, NO MODEL IS ASKED: it would find the second half of an
// order harmless. One that is lost holds that up for an hour and no longer ([Engine.theirWords]).
func (c emailChecker) earlier(ctx context.Context, joins email.Joined) (string, error) {
	if len(joins.Emails) == 0 {
		return "", nil
	}
	words := earlierWords{more: joins.More}
	emails, err := c.e.allEmails()
	if err == nil {
		err = c.e.theirWords(ctx, emails, &words, joins.Emails, mailcheck.MaxEarlier)
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", &emailNoWord{Why: whyOver(ctx, noWordUnread)}, err)
	}
	return words.all(ctx), nil
}

// Out checks an email that an agent wrote ([mailcheck.Out]), also against what the company
// says must never leave. Its first model alone reads it.
func (c emailChecker) Out(ctx context.Context, l email.Letter) (email.Look, error) {
	// The letter doesn't say whether its reader was new when he wrote, so it counts for all outsiders.
	of := checkFor{rank: checkFirst, goesOut: true, shares: book.SharesOf(l.To.Who, l.Kind, false)}
	var look email.Look
	_, err := c.check(ctx, "out", of, func(ctx context.Context, a checkAsker) (_ email.Word, err error) {
		look, err = mailcheck.Out(ctx, a.ask, l, a.company.Config.Email.Checks.NeverSend)
		return look.Word, err
	})
	return look, err
}

// check runs one check within its time, with all its questions on one revision of the
// settings, and counts what it came to.
func (c emailChecker) check(ctx context.Context, direction string, of checkFor,
	run func(context.Context, checkAsker) (email.Word, error)) (word email.Word, err error) {

	ctx, cancel := context.WithTimeout(ctx, emailCheckTime)
	defer cancel()
	began := c.e.now()
	if err = c.off(); err == nil {
		word, err = run(ctx, checkAsker{emailChecker: c, company: c.e.Company(), checkFor: of})
	}
	came := string(word)
	if err != nil {
		came = string(noWordIn(err).Why)
	}
	c.e.metrics.Add(metrics.EmailChecks, 1, metrics.Attrs{"direction": direction, "word": came})
	c.e.metrics.Observe(metrics.EmailCheckDuration, c.e.now().Sub(began), metrics.Attrs{"direction": direction})
	return word, err
}

// checkAsker puts the questions of one check to the models of company, for whom it is.
type checkAsker struct {
	emailChecker
	company *Company
	checkFor
	// trial is a question of the engine's own, about an invented email. So whoever has to
	// mend the model may read what its program says of a failure.
	trial bool
}

// ask puts q to the model that it is for, once that one has a slot ([mailcheck.Ask]).
//
// WHETHER THERE IS EMAIL AND WHAT IS LEFT OF THE BUDGETS IS ASKED BEHIND THE LINE, right before
// the model is, since what was so in front of it may be long over.
func (a checkAsker) ask(ctx context.Context, q mailcheck.Question) (mailcheck.Answer, error) {
	var none mailcheck.Answer
	m, err := a.model(ctx, a.company, q.Second)
	if err != nil {
		return none, err
	}
	place, err := a.e.email.checks.line.enter(ctx, a.rank, m.slots)
	if err != nil {
		return none, &emailNoWord{Why: whyOver(ctx, noWordCrowded), Of: m.ref}
	}
	defer place.leave()
	if off := a.off(); off != nil {
		return none, off
	}
	meter := a.meter(a.company, a.checkFor)
	if unread := meter.read(ctx); unread != nil {
		return none, unread
	}
	of := m.identity() // as it is asked, since its sign-in can change while it reads
	provider, err := m.run.from(place.entry).called(func(key string, inner llm.Provider) llm.Provider {
		member := checkMember{key: key, place: place, trial: a.trial, Provider: recordedProvider{inner: inner, key: key,
			use:    m.use,
			ledger: a.e.auxSpend, zone: meter.basis.zone, now: a.e.now, clock: a.e.budgetClock,
			begin: m.run.inFlight(a.e.ledger, key)}}
		if len(m.run.members) > 1 {
			member.most = emailCheckMember
		}
		return member
	})
	if err != nil {
		return none, &emailNoWord{Why: noWordFailed, Of: m.ref}
	}
	got, err := askCheck(llm.WithSeat(ctx, emailCheckHome+a.e.nodeID()), decisionDeps{provider: provider,
		key: place.entry, host: a.e.sessions, budget: meter, now: a.e.now}, q)
	if err != nil {
		no := noWordOf(ctx, cmp.Or(got.Look.Entry, m.ref), err)
		broke := no.Why == noWordLate || no.Why == noWordFailed
		if broke {
			got.Look.Entry, got.Look.Broke = no.Of, true
		}
		if broke || no.Why == noWordSilent {
			a.hears(q.Second, emailHeard{of, false})
		}
		if a.trial {
			no.said = err
		}
		return got, no
	}
	a.hears(q.Second, emailHeard{of, true})
	return got, nil
}

// hears tells the test of a model how it did at an email. What came of a trial that test has itself.
func (a checkAsker) hears(second bool, how emailHeard) {
	if !a.trial {
		a.e.email.checks.hears(second).Store(&how)
	}
}

// checkForm is the call a model answers a check by ([mailcheck.Tool]). Its quote is looked
// for in the email in [mailcheck.In], which reads as much of it.
var checkForm = decisionForm{tool: mailcheck.Tool, says: "Say what the email is.",
	answer: "word", words: "quote", hint: "the sentence you object to, or nothing", most: 600}

// askCheck puts q to the model that d runs on, in the home that ctx names.
func askCheck(ctx context.Context, d decisionDeps, q mailcheck.Question) (mailcheck.Answer, error) {
	got, err := decide(ctx, d, closedDecision[email.Word]{
		title: "a check of email", phase: "email_check", decisionForm: checkForm,
		answers: q.Words, system: q.System, user: q.User})
	return mailcheck.Answer{Look: email.Look{Entry: got.entry, Word: got.answer}, Quote: got.words}, err
}

// EmailCheckRun is one entry that a check can be asked on: its key, a helper's run of it
// ([BuildHelper]), and whether it is one of several members of a fleet.
type EmailCheckRun struct {
	Entry    string
	Provider llm.Provider
	Member   bool
}

// EmailCheckAsk puts the questions of one check to two runs as a node puts them to the company's
// models, for whoever tries two models without a node: in the same time, which begins with this
// call, but with no line in front of them, on no budget, and whether or not there is email. ITS
// ERRORS HOLD WHAT THE MODELS' PROGRAMS SAID, so it is for invented emails alone.
func EmailCheckAsk(host *toolsession.Host, first, second EmailCheckRun) mailcheck.Ask {
	over := time.Now().Add(emailCheckTime)
	return func(ctx context.Context, q mailcheck.Question) (mailcheck.Answer, error) {
		run, until := first, over
		if q.Second {
			run = second
		}
		if own := time.Now().Add(emailCheckMember); run.Member && own.Before(until) {
			until = own
		}
		ctx, cancel := context.WithDeadline(ctx, until)
		defer cancel()
		got, err := askCheck(llm.WithSeat(ctx, emailTryHome), decisionDeps{provider: run.Provider, key: run.Entry,
			host: host, now: time.Now}, q)
		switch {
		case errors.Is(err, errUndecided):
			err = mailcheck.ErrNoWord
		case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
			err = errTooLate
		}
		return got, err
	}
}

// checkModel is one of the two models as the company names it.
type checkModel struct {
	// setting is where the company names it, and ref the entry or fleet that it names there.
	setting, ref string
	company      *Company
	// use is what an answer of it is booked as.
	use auxspend.Use
	// run is the entries that can be asked now, and slots how many checks each may run.
	run   helperRun
	slots []checkSlots
}

// model is the first or the second model of company, and the [emailNoWord] of asking it where
// it would refuse as far as this node knows without a call.
func (c emailChecker) model(ctx context.Context, company *Company, second bool) (checkModel, error) {
	job, m := config.JobEmailCheck, checkModel{setting: "email.checks.model", company: company,
		use: auxspend.Use{Stage: types.AuxStageBackground, Purpose: types.AuxEmailCheck}}
	if second {
		job, m.setting = config.JobEmailSecondCheck, "email.checks.second_model"
		m.use = auxspend.Use{Stage: types.AuxStageBackground, Purpose: types.AuxEmailSecondCheck}
	}
	ref, err := company.emailModels[job]()
	if err != nil {
		return m, &emailNoWord{Why: noWordOff}
	}
	m.ref = ref
	run, err := helperPick(company, company.Checkers, m.setting, ref, string(job), false)
	if err != nil {
		return m, &emailNoWord{Why: noWordOff, Of: ref}
	}
	if m.run, err = run.ready(ctx); err != nil {
		return m, noWordOf(ctx, ref, err)
	}
	for _, key := range m.run.keys() {
		entry := company.Config.Providers.LLM[key]
		m.slots = append(m.slots, checkSlots{entry: key, slots: entry.Concurrency()})
	}
	return m, nil
}

// entries are the entries that m can run on, those that can't be asked at the moment among
// them.
func (m checkModel) entries() []string {
	return slices.DeleteFunc(slices.Clone(m.company.Config.FleetMembers(m.ref)), func(key string) bool {
		return m.company.Checkers[key] == nil
	})
}

// what is what m runs: each of its entries with its model. Not which of them can be asked now,
// or every word would be forgotten as one of them meets its limit.
func (m checkModel) what() string {
	var each []string
	for _, key := range m.entries() {
		entry := m.company.Config.Providers.LLM[key]
		each = append(each, fmt.Sprintf("%s(%s %s %s)", key, entry.HarnessName(), m.company.Checkers[key].Model(), entry.Effort))
	}
	slices.Sort(each)
	return m.ref + "=" + strings.Join(each, "+")
}

// checkMember is one entry of a checking model as a question is put to it: on a slot of its
// own, within its time, and with its failures in the engine's words ([wordless]).
type checkMember struct {
	llm.Provider
	key   string
	place *checkPlace
	most  time.Duration // of one of a fleet's several, 0 for what the check has left
	trial bool
}

func (m checkMember) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	if m.most > 0 {
		own, cancel := context.WithTimeout(ctx, m.most)
		defer cancel()
		ctx = own
	}
	if err := m.place.at(ctx, m.key); err != nil {
		return nil, &llm.Error{Kind: llm.KindTimeout, Key: m.key, Err: errNoSlot}
	}
	got, err := m.Provider.Complete(ctx, req)
	switch {
	case err == nil:
		return got, nil
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		// Its program was ended here, and says only that it was.
		return nil, &llm.Error{Kind: llm.KindTimeout, Key: m.key, Err: errTooLate}
	case !m.trial:
		err = wordless(m.key, err)
	}
	if m.most > 0 && errors.Is(err, llm.ErrNotRunnable) {
		// It would end the fleet's walk ([llm.KindFatal]), and with it whether this server takes email
		// at all, until somebody installs a program that the other members don't need.
		err = &llm.Error{Kind: llm.KindServer, Key: m.key, Err: err}
	}
	return nil, err
}

var (
	errNoSlot  = errors.New("no slot of its came free")
	errTooLate = errors.New("it gave no answer in its time")
	// errUnsaid stands for what a model's program said of a failure.
	errUnsaid = errors.New("what its program said is left out, since it has read an email")
)

// wordless is a model's failure without its words: what kind it is, and when to try again.
func wordless(key string, err error) error {
	out := &llm.Error{Kind: llm.KindOf(err), Key: key, Err: errUnsaid}
	var failure *llm.Error
	if errors.As(err, &failure) {
		out.Model, out.Harness, out.Subscription = failure.Model, failure.Harness, failure.Subscription
		out.RetryAt, out.ResetsAt, out.Window = failure.RetryAt, failure.ResetsAt, failure.Window
	}
	if errors.Is(err, llm.ErrNotRunnable) {
		out.Err = llm.ErrNotRunnable
	}
	return out
}

// noWordWhy is why a check has no word.
type noWordWhy string

const (
	// noWordSilent: the model works, and gave none of the words it was offered. The one of
	// these that says something of the email ([mailcheck.ErrNoWord]).
	noWordSilent noWordWhy = "silent"
	// noWordLate: it was asked, and gave no answer in time.
	noWordLate noWordWhy = "late"
	// noWordCrowded: no slot of its came free.
	noWordCrowded noWordWhy = "crowded"
	// noWordLimited: it is at its usage limit, or its vendor's.
	noWordLimited noWordWhy = "limited"
	// noWordSignedOut: nothing signs it in.
	noWordSignedOut noWordWhy = "signed_out"
	// noWordMissing: its program can't be started here.
	noWordMissing noWordWhy = "missing"
	// noWordFailed: its program broke off.
	noWordFailed noWordWhy = "failed"
	// noWordSpent: a token budget is used up.
	noWordSpent noWordWhy = "over_budget"
	// noWordUncounted: nobody can say what is left of one.
	noWordUncounted noWordWhy = "budget_unread"
	// noWordUnread: nobody can read what its writer wrote before in the same conversation.
	noWordUnread noWordWhy = "unread"
	// noWordOff: the company has no email at this moment, or whoever asked has gone.
	noWordOff noWordWhy = "off"
)

// noWordWhys is every [noWordWhy], and of those that an entry can fail for, the one that is over first
// stands first: whoever was asked can be asked again at once, a limit ends by itself, and a
// sign-in or a program is somebody's to mend.
var noWordWhys = []noWordWhy{noWordSilent, noWordFailed, noWordLate, noWordCrowded, noWordLimited, noWordSignedOut,
	noWordMissing, noWordSpent, noWordUncounted, noWordUnread, noWordOff}

// Valid reports one of [noWordWhys].
func (w noWordWhy) Valid() bool { return slices.Contains(noWordWhys, w) }

// emailNoWord is a check without a word, and why.
type emailNoWord struct {
	Why noWordWhy
	// Of is the model or the entry it is about, as the settings name it, or the setting of the
	// budget.
	Of string
	// Until is when that is over by itself, zero where nobody knows.
	Until time.Time
	// said is what the model's program said, kept of a question about an invented email alone
	// ([checkAsker.trial]).
	said error
}

func (n *emailNoWord) Error() string {
	text := "the check of an email has no word"
	if n.Of != "" {
		text += " of " + n.Of
	}
	text += ": " + string(n.Why)
	if !n.Until.IsZero() {
		text += " until " + rfc3339(n.Until)
	}
	if n.said != nil {
		text += ": " + n.said.Error()
	}
	return text
}

// Is has one that is silent read as [mailcheck.ErrNoWord], and no other: three of those and an
// email rests, while a limit says nothing of it.
func (n *emailNoWord) Is(target error) bool {
	return n.Why == noWordSilent && target == mailcheck.ErrNoWord
}

// noWordIn is why a check that ended with err has no word.
func noWordIn(err error) *emailNoWord {
	var no *emailNoWord
	switch {
	case errors.As(err, &no):
		return no
	case errors.Is(err, mailcheck.ErrNoWord):
		return &emailNoWord{Why: noWordSilent}
	}
	return &emailNoWord{Why: noWordFailed}
}

// noWordOf is the [emailNoWord] of a question that ended with err: of the entry that failed, or of
// the model called of where the error names none.
//
// WHERE EVERY MEMBER OF A FLEET FAILED IT IS THE FAILURE THAT IS OVER FIRST ([noWordWhys]), and not
// the last one's: a fleet of which one member hung and another is at its limit for hours can be
// asked again right away.
func noWordOf(ctx context.Context, of string, err error) *emailNoWord {
	var fleet *chain.Error
	if errors.As(err, &fleet) && len(fleet.Failures) > 0 {
		each := make([]*emailNoWord, len(fleet.Failures))
		for i, failure := range fleet.Failures {
			each[i] = noWordOf(ctx, of, failure)
		}
		return slices.MinFunc(each, overBefore)
	}
	no := &emailNoWord{Why: noWordFailed, Of: of}
	var failure *llm.Error
	if errors.As(err, &failure) && failure.Key != "" {
		no.Of = failure.Key
	}
	var spent *toolloop.BudgetError
	switch {
	case errors.Is(err, errUndecided):
		no.Why = noWordSilent
	case errors.As(err, &spent):
		no.Why, no.Of, no.Until = noWordSpent, checkBudget(spent.Scope), spent.ResetsAt
	case errors.Is(err, llm.ErrNotRunnable):
		no.Why = noWordMissing
	case errors.Is(err, errNoSlot):
		no.Why = noWordCrowded
	default:
		switch llm.KindOf(err) {
		case llm.KindRateLimit:
			no.Why = noWordLimited
			no.Until, _, _ = llm.LimitedUntil(err)
		case llm.KindAuth:
			no.Why = noWordSignedOut
		case llm.KindTimeout:
			no.Why = noWordLate
		}
	}
	no.Why = whyOver(ctx, no.Why)
	return no
}

// overBefore orders what kept two entries from a word by which is over first, a limit whose end
// nobody knows behind every other one.
func overBefore(a, b *emailNoWord) int {
	if a.Why != b.Why {
		return cmp.Compare(slices.Index(noWordWhys, a.Why), slices.Index(noWordWhys, b.Why))
	}
	if a.Until.IsZero() || b.Until.IsZero() {
		return b.Until.Compare(a.Until)
	}
	return a.Until.Compare(b.Until)
}

// whyOver is why a check has no word: whoever asked has gone, or else why.
func whyOver(ctx context.Context, why noWordWhy) noWordWhy {
	if errors.Is(ctx.Err(), context.Canceled) {
		return noWordOff
	}
	return why
}
