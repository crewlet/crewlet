package door

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/panics"
)

// Talk is what answers for one connection. It is a [smtptalk.Door], so it is asked one
// question at a time, and in their order.
type Talk struct {
	door    *Door
	client  netip.Addr
	network netip.Prefix
	place   *place // among the connections, and nil outside of the talk
	wrong   int    // how many addresses that aren't there it named

	// Of the message under way:
	helo string
	from mailtext.Address
	to   []recipient
}

// End gives back what the talk holds. No question of a [smtptalk.Door] says that a talk is
// over, and one whose process died asks none any more.
func (t *Talk) End() {
	if t.place != nil {
		t.place.leave()
		t.place = nil
	}
}

// contain ends a talk that a fault happened in, and nothing beside it. Each question has it
// in a defer of its own.
func (t *Talk) contain(said *smtptalk.Answer) {
	if p := panics.RecoveredBeforeAuthentication(panics.ScopeEmail, recover()); p != nil {
		reportPanic(p)
		*said = t.door.say(verdict{Outcome: LaterFault})
	}
}

// reportPanic logs a panic, if there was one, by where it happened. Its value stays out of
// the line, since it can hold what a stranger wrote.
func reportPanic(p *panics.Panic) {
	if p == nil {
		return
	}
	log.Error("email_door_panicked", "kind", string(p.Kind), "function", p.Function(), "stack", p.Stack)
}

// say counts what the door came to, and is what the client hears of it.
func (d *Door) say(v verdict) smtptalk.Answer {
	d.Count(v.Outcome)
	return v.answer(d.Contact())
}

// open is whether an email may come at this moment, or why not.
func (d *Door) open(ctx context.Context) verdict {
	if now := d.Company.Now(ctx); now.Code != yes {
		return verdict{Outcome: Closed, closed: now}
	}
	return verdict{}
}

// Connect is asked before the greeting.
func (t *Talk) Connect(ctx context.Context, client netip.Addr) (said smtptalk.Answer) {
	defer t.contain(&said)
	return t.door.say(t.connect(ctx, client))
}

func (t *Talk) connect(ctx context.Context, client netip.Addr) verdict {
	d := t.door
	if v := d.open(ctx); v.stands() {
		return v
	}
	if !httpx.Public(client) {
		return verdict{Outcome: PrivateClient}
	}
	t.client, t.network = client.Unmap(), networkOf(client)
	if d.pace.Take(t.network.String(), "", 1) != nil {
		return verdict{Outcome: NetworkBusy}
	}
	place, full := d.connections.enter(t.network)
	switch {
	case full:
		return verdict{Outcome: Busy}
	case place == nil:
		return verdict{Outcome: NetworkBusy}
	}
	t.End() // a client is one connection, however often this is asked
	t.place = place
	return verdict{Outcome: Open}
}

// Mail is asked at MAIL FROM, which begins a message.
func (t *Talk) Mail(ctx context.Context, envelope smtptalk.Envelope) (said smtptalk.Answer) {
	defer t.contain(&said)
	t.helo, t.from, t.to = envelope.Helo, envelope.From, nil
	if v := t.door.open(ctx); v.stands() {
		return t.door.say(v)
	}
	return smtptalk.Answer{Code: yes, Enhanced: "2.1.0", Text: "Go on"}
}

// Rcpt is asked at each RCPT TO, and is the last question before the text.
func (t *Talk) Rcpt(ctx context.Context, to mailtext.Address) (said smtptalk.Answer) {
	defer t.contain(&said)
	target, v := t.recipient(ctx, to)
	if !v.stands() {
		t.to = append(t.to, recipient{address: to, target: target})
		return smtptalk.Answer{Code: yes, Enhanced: "2.1.5", Text: "Go on"}
	}
	said = t.door.say(v)
	if v.Outcome == NoSuchAddress {
		t.wrong++
		said.End = t.wrong >= maxWrong
	}
	return said
}

// recipient is whom an address stands for, or why its message is not to be sent.
func (t *Talk) recipient(ctx context.Context, to mailtext.Address) (email.Target, verdict) {
	d, none := t.door, email.Target{}
	domain := d.Domain()
	if to.IsZero() { // <postmaster>, which every server has to know
		var err error
		if to, err = email.Address("postmaster", domain); err != nil {
			return none, d.failed(ctx, LaterDirectory, err)
		}
	}
	// NOTHING IS PASSED ON FOR OTHERS, whatever the company says of an address.
	if !strings.EqualFold(to.Domain(), domain) {
		return none, verdict{Outcome: NoSuchAddress}
	}
	target, err := d.Company.Target(ctx, to)
	switch {
	case errors.Is(err, email.ErrNobody):
		return none, verdict{Outcome: NoSuchAddress}
	case err == nil && target == none:
		err = errNoTarget
	}
	if err != nil {
		return none, d.failed(ctx, LaterDirectory, err)
	}
	if len(t.to) > 0 && (target.Returned != uuid.Nil || t.isNotice()) {
		return none, verdict{Outcome: Alone}
	}
	probe := email.Arrival{To: []email.Target{target}, Kind: email.KindReturned}
	if target.Returned == uuid.Nil { // of what comes to a return address no model reads a word
		with, err := d.Checks.Ready(ctx)
		if err != nil {
			return none, d.failed(ctx, LaterChecks, err)
		}
		// Nobody knows who writes yet. So this asks for somebody of the company's own, whom the
		// fewest limits hold: where not even they have room, nobody has.
		probe.Kind, probe.With, probe.Writer = email.KindMail, with, email.Party{Who: email.WhoPerson, Address: to}
	}
	if one, _ := d.places.room(t.network); !one {
		return none, verdict{Outcome: LaterPlace}
	}
	standing, err := d.Book.Look(ctx, probe)
	if err != nil {
		return none, d.failed(ctx, LaterBook, err)
	}
	return target, roomFor(standing)
}

// errNoTarget is a company that names nobody, and does not say so.
var errNoTarget = errors.New("an address stands for neither an agent nor an email")

// isNotice is whether the message under way goes to a return address.
func (t *Talk) isNotice() bool { return len(t.to) > 0 && t.to[0].target.Returned != uuid.Nil }

// Message is handed the text.
func (t *Talk) Message(ctx context.Context, _ smtptalk.Envelope, message io.Reader) (said smtptalk.Answer) {
	defer t.contain(&said)
	return t.door.say(t.message(ctx, message))
}

// Unheard says that the client did not hear the last answer. There is nothing to take
// back: what is in the book stays there, and whoever brings the message again hears it.
func (t *Talk) Unheard(context.Context) {}
