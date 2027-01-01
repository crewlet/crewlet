package engine

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE TWO CHECKING MODELS, TRIED: the tests `check_model` and `check_second_model` of a mail
// server ([Engine.emailTests]). A model's sign-in and its limits are known without asking it,
// and don't say that it answers. So each gets ONE REAL QUESTION, about an invented email, after
// a start and after a change of the model or of what signs it in, and is asked again each hour
// until it answers one, or every few minutes where emails may wait for it. Any other time a test costs
// nothing, however long the door waits for another one, such as a DNS entry that somebody has yet
// to write.
//
// THE EMAILS THAT COME ARE TRIALS AS WELL. A model that was asked about one and broke off, was too late, or
// gave none of the words may do so with every email or have choked on that one alone, so the next test asks
// it itself. One that has answered an email since needs no question.

// The tests of the two models.
const (
	emailModelTest       = "check_model"
	emailSecondModelTest = "check_second_model"
)

const (
	// emailTrialEvery is how often a model that gave no answer is asked again while no email here needs it.
	// What keeps it from answering is somebody's to mend, and a mended sign-in or another model is tried at
	// once.
	emailTrialEvery = time.Hour

	// emailTrialAtWork is the same while emails may wait for it. For the first model that is wherever this
	// server works on emails: what agents write waits for its next trial ([Engine.emailModelHeld]). THE SECOND
	// IS ASKED ABOUT NEW EMAIL ALONE, so for that one it is wherever nothing else keeps the door shut. An email that
	// comes in at an open one is checked whatever the last trial found, and an operator hears of a no after five
	// minutes (the alarm `email_not_taken`): one that is over within three raises none. A question is some 3,000
	// tokens at most, and none for a model that breaks off at once.
	emailTrialAtWork = 3 * time.Minute
)

// emailChecks is what this node keeps for the checks: who waits for a slot of a model, and
// how each of the two was tried.
type emailChecks struct {
	line checkLine
	// first and second are touched by the worker that asks their tests, and by nobody else.
	first, second emailTrial
	// heard is how the first and the second did at the last email they were asked about, nil where none has
	// shown it since the test last looked.
	heard [2]atomic.Pointer[emailHeard]
	// stamped is the minute in which each full budget last heard that it turned an email away, by the
	// scope that a refusal of a [checkMeter] names.
	stamped sync.Map
}

// isNews is whether the budget with this scope hears now that it turned an email away, which it does
// once a minute.
func (c *emailChecks) isNews(scope string, now time.Time) bool {
	minute := now.Unix() / 60
	last, _ := c.stamped.Swap(scope, minute)
	return last != minute
}

// of is how the first or the second model was tried.
func (c *emailChecks) of(second bool) *emailTrial {
	if second {
		return &c.second
	}
	return &c.first
}

// emailHeard is whether a model answered an email with one of the words, and which one that was
// ([checkModel.identity]): the settings can name another one, or its sign-in change, while it reads.
type emailHeard struct {
	of       string
	answered bool
}

// hears is where the checks of emails tell the test of the first or the second model how it did.
func (c *emailChecks) hears(second bool) *atomic.Pointer[emailHeard] {
	if second {
		return &c.heard[1]
	}
	return &c.heard[0]
}

// emailModels is what c runs each of the two checks on, an entry or a fleet, or why none
// ([config.Company.HelperModel]). JUDGED ONCE FOR EACH EPOCH, at the first question: the loop of a
// mail server asks before every step, and the answer has the whole profile of a harness read,
// which takes milliseconds.
func emailModels(c *config.Company) map[config.ProviderJob]func() (string, error) {
	models := map[config.ProviderJob]func() (string, error){}
	for _, job := range []config.ProviderJob{config.JobEmailCheck, config.JobEmailSecondCheck} {
		models[job] = sync.OnceValues(func() (string, error) { return c.HelperModel(job) })
	}
	return models
}

// emailTrial is the last real question to one of the two models: what it was asked of, when,
// and what came of it.
type emailTrial struct {
	of string
	at time.Time
	coord.MailTest
}

// testCheckModel is the test of one of the two checking models: whether it can be asked now,
// and has answered a question as it stands.
func (e *Engine) testCheckModel(ctx context.Context, second bool) coord.MailTest {
	c, last := emailChecker{e}, e.email.checks.of(second)
	if err := c.off(); err != nil {
		return checkModel{}.told(err)
	}
	company := e.Company()
	m, err := c.model(ctx, company, second)
	if err != nil {
		return m.told(err)
	}
	if err = c.meter(company, checkFirstOfAll).room(ctx); err != nil {
		return m.told(err)
	}
	of, now := m.identity(), e.now()
	// WHAT EMAILS HAVE SHOWN of this very model since the last test: an answer is as good as a trial's, and
	// after a failure the yes of the last trial says nothing more.
	switch heard := e.email.checks.hears(second).Swap(nil); {
	case heard == nil || heard.of != of:
	case heard.answered:
		*last = emailTrial{of: of, at: now, MailTest: m.told(nil)}
	case last.Answer == coord.MailYes:
		*last = emailTrial{}
	}
	// LESS HALF A MINUTE, as in [Engine.emailTestDue]: the tick on which the wait is over can come a moment early,
	// and the model would be asked a minute later than the log says.
	if last.of == of && (last.Answer == coord.MailYes || now.Sub(last.at) < e.emailTrialWait(second)-emailEvery/2) {
		return last.MailTest
	}
	if err = c.trial(ctx, company, second); err != nil {
		switch noWordIn(err).Why {
		case noWordSilent, noWordLate, noWordFailed:
			until := "; until it answers no email is taken"
			if !second {
				until += ", and what agents write waits for its check"
			}
			// THE WAIT IS THAT OF NOW, since the server's other tests may have answered while the model thought. One
			// that answers later can bring the next question forward, so an hour is the most that it takes.
			wait, in := e.emailTrialWait(second), "in "
			if wait != emailTrialAtWork {
				in = "within "
			}
			log.WarnContext(ctx, "email_model_gave_no_word", "setting", m.setting, "model", m.ref, "error", err,
				"detail", "it was asked about an invented email, and is asked again "+in+statelog.SpokenWait(wait)+
					", or as soon as the model or its sign-in changes"+until)
		default:
			// That says nothing of the model. What it was is seen without a question for as long as it
			// lasts, so the first test after it asks the model.
			return m.told(err)
		}
	}
	*last = emailTrial{of: of, at: now, MailTest: m.told(err)}
	return last.MailTest
}

// emailTrialWait is how long the first or the second model isn't asked again after it gave no answer, as things
// stand now.
func (e *Engine) emailTrialWait(second bool) time.Duration {
	if e.emailWaitsOnModels() || !second && e.emailWorks() {
		return emailTrialAtWork
	}
	return emailTrialEvery
}

// trial asks one of the two models of company, and no other, about an invented email. Any of
// the three words will do: what it makes of emails is `crewlet email eval`'s to show.
func (c emailChecker) trial(ctx context.Context, company *Company, second bool) error {
	ctx, cancel := context.WithTimeout(ctx, emailCheckTime)
	defer cancel()
	a := checkAsker{emailChecker: c, company: company, checkFor: checkFirstOfAll, trial: true}
	_, _, err := mailcheck.In(ctx, func(ctx context.Context, q mailcheck.Question) (mailcheck.Answer, error) {
		if q.Second != second {
			// The other one isn't asked, and an objection of its lets this one be.
			return mailcheck.Answer{Look: email.Look{Word: email.WordAttack}}, nil
		}
		return a.ask(ctx, q)
	}, mailcheck.SamplesIn()[0].Case)
	return err
}

// identity is what a trial of m holds for: what it runs, and what signs each entry in.
func (m checkModel) identity() string {
	of := m.what()
	for _, key := range m.entries() {
		if signed, ok := m.company.Checkers[key].(interface{ SignInID() harness.SignInID }); ok {
			of += " " + string(signed.SignInID())
		}
	}
	return of
}

// told is what the test of m says for err, a yes for nil. A no is about the model or a budget,
// and says what to do. Whatever is not known to be so is no answer.
func (m checkModel) told(err error) coord.MailTest {
	model := fmt.Sprintf("%q (%s)", m.ref, m.setting)
	if err == nil {
		return coord.MailTest{Answer: coord.MailYes, Said: "The model " + model + " answers."}
	}
	no := noWordIn(err)
	until := "it is over"
	if !no.Until.IsZero() {
		until = no.Until.UTC().Format("15:04 on 2 January") + " UTC"
	}
	entry := m.run.key // of a fleet, the member that would be asked first
	if m.company != nil && slices.Contains(m.entries(), no.Of) {
		entry = no.Of
	}
	within, another := statelog.Spoken(emailCheckTime), "or name another one in "+m.setting+"."
	switch no.Why {
	case noWordSilent:
		return refuses("The model %s works, and answered an email with none of the words it was offered. It can't "+
			"check email: name another one in %s.", model, m.setting)
	case noWordLate:
		return refuses("The model %s gave no answer within %s: look at how it runs with `crewlet llm doctor %s`, %s",
			model, within, entry, another)
	case noWordCrowded:
		return coord.MailTest{Answer: coord.MailCantTell, Said: fmt.Sprintf("Every slot of the model %s was taken for "+
			"%s, so it was not asked. If that lasts, raise max_concurrent of its entry.", model, within)}
	case noWordLimited:
		return refuses("The model %s is at its usage limit. Email waits until %s, %s", model, until, another)
	case noWordSignedOut:
		return refuses("Nothing signs the model %s in on this server: do it with `crewlet llm login %s`, %s",
			model, entry, another)
	case noWordMissing:
		return refuses("The program of the model %s can't be started on this server: install it here "+
			"(`crewlet llm doctor %s` says what is missing), %s", model, entry, another)
	case noWordSpent:
		return refuses("The budget %s is used up until %s, and the checks of email spend from it. Raise it, or wait.",
			no.Of, until)
	case noWordUncounted:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "The coordination store doesn't answer, so nobody can " +
			"say whether the budget " + no.Of + " has room for the checks of email."}
	case noWordUnread:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "What was written before an email can't be read, so the " +
			"model was not asked about it."}
	case noWordOff:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Email went off before the model answered."}
	}
	return refuses("The program of the model %s broke off as it was asked about an email. The server's log says how, and "+
		"`crewlet llm doctor %s` tries it. Mend it, %s", model, entry, another)
}

// refuses is a no that says so.
func refuses(said string, args ...any) coord.MailTest {
	return coord.MailTest{Answer: coord.MailNo, Said: fmt.Sprintf(said, args...)}
}
