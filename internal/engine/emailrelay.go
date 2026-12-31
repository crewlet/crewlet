package engine

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email/mailout"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/words"
)

// THE COMPANY'S RELAY (`email.relay`): another mail server that its agents' emails leave through,
// for a host that keeps port 25 shut. Whether there is one, and with which login, is asked of the
// settings at each step, so what an administrator changes counts from the next email on.
//
// THIS PROCESS SPEAKS TO IT ITSELF, as to no other mail server: nothing that opens emails or
// speaks with a stranger may have a password (internal/email/mailout, "Through a relay").

// emailRelay is the way through a relay, with an account there ([mailout.Relay]).
type emailRelay interface {
	Try(ctx context.Context, a mailout.Account, d smtptalk.Delivery, message []byte, ahead func(context.Context) error) (smtptalk.Result, error)
	Check(ctx context.Context, a mailout.Account, name string, from mailtext.Address) error
	Shut(a mailout.Account) *smtptalk.NoLogin
}

// emailRelay is this node's, which knows what the relay said last.
func (e *Engine) emailRelay() emailRelay {
	processes, dial := e.emailProcesses(), e.emailOutside().relay
	p := &e.email.port
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.relay == nil {
		p.relay = &mailout.Relay{Carrier: processes, Dial: dial}
	}
	return p.relay
}

// relayAccount is the company's account at the relay that c names, and whether it names one. What
// a ${VAR} stands for is looked up each time. Where nothing answers for one there is no login at
// all ([smtptalk.WhyAccount]), and none with half a password.
func (e *Engine) relayAccount(c *Company) (mailout.Account, bool) {
	r := c.Config.Email.Relay
	if !r.On() {
		return mailout.Account{}, false
	}
	a := mailout.Account{Port: r.Dialled(), Account: smtptalk.Account{Host: string(r.Host)}}
	if len(e.relayLacks(c)) == 0 {
		look := e.resolver()
		a.User, a.Password = look.Value(r.Username), look.Value(r.Password)
	}
	return a, true
}

// relayLacks is every ${VAR} of the account that nothing answers for.
func (e *Engine) relayLacks(c *Company) []string {
	r, look := c.Config.Email.Relay, e.resolver()
	return slices.Concat(look.Missing(r.Username), look.Missing(r.Password))
}

// emailWayOut is the way that an email leaves by: the company's relay where the settings of that
// moment name one, and else straight to the receiver's own mail server.
type emailWayOut struct {
	engine   *Engine
	straight emailRoad
}

// Try is as [emailRoad]'s, and relayed whether it was the relay that the email went to.
func (w emailWayOut) Try(ctx context.Context, d smtptalk.Delivery, message []byte, ahead func(context.Context) error) (said smtptalk.Result, relayed bool, err error) {
	a, relayed := w.engine.relayAccount(w.engine.Company())
	if relayed {
		said, err = w.engine.emailRelay().Try(ctx, a, d, message, ahead)
	} else {
		said, err = w.straight.Try(ctx, d, message, ahead)
	}
	return said, relayed, err
}

// emailRelayShut is why nothing can be sent through the company's relay now, for people to read,
// and nil where it can, or where there is none.
func (e *Engine) emailRelayShut() error {
	c := e.Company()
	if a, relayed := e.relayAccount(c); relayed {
		if no := e.emailRelay().Shut(a); no != nil {
			return errors.New(e.relayFault(c, no))
		}
	}
	return nil
}

// emailRelayTook is when the relay last agreed to everything, for which account and mail domain.
type emailRelayTook struct {
	of     mailout.Account
	domain string
	at     time.Time
}

// testEmailRelay is the test `out_25` where the settings of c name a relay, with the account a:
// whether it takes the company's emails. NOTHING IS SENT FOR IT. Once the relay agreed it is asked
// again in an hour, or as soon as it takes no email.
func (e *Engine) testEmailRelay(ctx context.Context, c *Company, a mailout.Account) coord.MailTest {
	if len(e.emailOutside().cards()) == 0 {
		// OR NOBODY KNOWS THIS SERVER'S ADDRESS, which the entries need all the same. One that makes no
		// containers would ask for it once in two hours, and lose it in between.
		e.greetWitnesses(ctx, c)
	}
	relay, p, domain := e.emailRelay(), &e.email.port, string(c.Config.Email.Domain)
	yes := coord.MailTest{Answer: coord.MailYes, Said: "Your relay, " + a.Host + ", takes the login, and email from " + domain + "."}
	p.mu.Lock()
	took := p.took
	p.mu.Unlock()
	if took.of == a && took.domain == domain && time.Since(took.at) < emailGreetAgain && relay.Shut(a) == nil {
		return yes
	}
	// AN ADDRESS THAT EVERY MAIL DOMAIN HAS: some relays ask the sender's own server whether there is one.
	from, err := mailtext.ParseAddress("postmaster@" + domain)
	if err == nil {
		err = relay.Check(ctx, a, c.Config.Email.SendsAs(), from)
	}
	switch no, is := errors.AsType[*smtptalk.NoLogin](err); {
	case is:
		return coord.MailTest{Answer: coord.MailNo, Said: e.relayFault(c, no)}
	case err != nil:
		return coord.MailTest{Answer: coord.MailCantTell, Said: "Your relay, " + a.Host + ", has not said yet whether it takes your " +
			"agents' email. Crewlet asks again every minute."}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.took = emailRelayTook{of: a, domain: domain, at: time.Now()}
	return yes
}

// relayFaults is what is wrong with a relay and what to do about it, for whoever has the company's
// settings. {said} is the relay's no in numbers, where it said one.
var relayFaults = map[smtptalk.Why]string{
	smtptalk.WhyAccount: "The user name or the password of `email.relay` is empty, or has a character in it that no login can " +
		"carry, so nothing can be sent. Write both again, as the relay's own pages give them.",
	smtptalk.WhyNoHost: "The DNS knows no {relay}, so nothing can be sent. Put the name that the relay's own pages give into " +
		"`email.relay.host`.",
	smtptalk.WhyAway: "Your relay, {relay}, doesn't answer at port {port}, so nothing can be sent. Crewlet asks again every " +
		"minute. If this lasts, the relay may be down, which its own pages say, or something keeps that port shut: your host, " +
		"or a firewall of yours. Some relays answer at port 2525 as well, which goes into `email.relay.port`.",
	smtptalk.WhyLater: "Your relay, {relay}, has this server come again later{said}, so nothing is sent for now. Crewlet asks " +
		"again every minute. If this lasts, ask whoever runs the relay.",
	smtptalk.WhyUnwelcome: "Your relay, {relay}, turns this server away before any login{said}, so nothing can be sent. Mostly " +
		"it has something against this server's address, or takes only the ones that you have told it of. Its own pages say " +
		"which.",
	smtptalk.WhyClear: "Your relay, {relay}, offers no encryption at port {port}, so it got neither your password nor an email. " +
		"Put the port that its own pages name for STARTTLS into `email.relay.port`, mostly 587, or 465.",
	smtptalk.WhyHandshake: "Crewlet and your relay, {relay}, found no encryption at port {port} that both of them speak, so nothing " +
		"can be sent. Most likely it is not the right port for `email.relay.port`: 465 is encrypted at once, and every other " +
		"one by STARTTLS, mostly 587. A relay that speaks nothing newer than TLS 1.1 gets no email.",
	smtptalk.WhyName: "The certificate of {relay} is for another name, so this may be somebody else's server. It got neither your " +
		"password nor an email. Put the name that the relay's own pages give into `email.relay.host`.",
	smtptalk.WhyAuthority: "This server trusts nobody who vouches for the certificate of {relay}, so that may be somebody else's " +
		"server. It got neither your password nor an email. Where the relay is your own, with a certificate of your own, have " +
		"this server trust it: docs/concepts/email.md says how.",
	smtptalk.WhyTime: "The certificate of {relay} has run out or isn't valid yet, or this server's clock is wrong. So the relay got " +
		"neither your password nor an email. If the clock is right, whoever runs the relay has to renew the certificate.",
	smtptalk.WhyCertificate: "The certificate of {relay} is none that a mail server can have, so the relay got neither your password " +
		"nor an email. Whoever runs it has to put a good one there.",
	smtptalk.WhyNoPassword: "Your relay, {relay}, takes no login by a user name and a password at port {port}, so nothing can be " +
		"sent. Some relays do so at another port, and some once you turn it on for your account. Its own pages say how.",
	smtptalk.WhyLogin: "Your relay, {relay}, refuses the login{said}, so nothing can be sent. The user name or the password of " +
		"`email.relay` is wrong, or the account is shut. Many relays have a password for this alone, not that of their web page. " +
		"Crewlet tries a new one at once, and the same one again after ten minutes, since a relay may lock an account behind " +
		"too many tries.",
	smtptalk.WhyLoginLater: "Your relay, {relay}, can't say now whether the login is right{said}, so nothing is sent for now. Crewlet " +
		"asks again after ten minutes. If this lasts, ask whoever runs the relay.",
	smtptalk.WhySender: "Your relay, {relay}, takes the login, and no email from {domain}{said}. Most want a proof first that the " +
		"domain is yours, all of it and not one address: their own pages call that verifying a domain. An account that has " +
		"sent all that it may for now can hear the same.",
	smtptalk.WhyNoEmail: "Your relay, {relay}, takes the login and email from {domain}, and then no email all the same{said}, so nothing " +
		"is sent for now. Mostly the account has sent all that it may within a day, or the relay has shut it. Its own pages say " +
		"which. Crewlet tries again every ten minutes.",
}

// relayFault is what no says of c's relay, in the words for it. NOTHING THAT THE RELAY WROTE is in
// it but numbers, and neither the user name nor the password.
func (e *Engine) relayFault(c *Company, no *smtptalk.NoLogin) string {
	if lacks := e.relayLacks(c); no.Why == smtptalk.WhyAccount && len(lacks) > 0 {
		var names []words.Said
		for _, name := range lacks {
			names = append(names, words.Said("`"+name+"`"))
		}
		return "Nothing answers for " + words.AndMore(names, 3) + ", which `email.relay` has its login from, so nothing can be sent. " +
			"Store it with `crewlet secrets set`."
	}
	said, r := "", c.Config.Email.Relay
	if no.Code != 0 {
		said = " (" + strings.TrimSpace(strconv.Itoa(no.Code)+" "+no.Enhanced) + ")"
	}
	return strings.NewReplacer("{relay}", string(r.Host), "{port}", strconv.Itoa(r.Dialled()), "{domain}", string(c.Config.Email.Domain),
		"{said}", said).Replace(relayFaults[no.Why])
}
