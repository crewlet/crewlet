package door

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/netip"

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
	// HangUp has the client told goodbye, and comes back at once. Whoever took the connection sets it
	// before the first question. The door calls it for a stranger who says nothing while others find
	// no room, so without it nobody gives way.
	HangUp func()

	door    *Door
	client  netip.Addr
	network email.Network
	place   *place // among the connections, and nil outside of the talk
	hidden  bool   // the client's address is one inside a network
	silent  bool   // it is in, and has begun no message yet
	wrong   int    // how many addresses that aren't there it named

	// The company's settings as they were when the message under way began, so that all
	// its questions are asked of the same ones.
	domain, contact string

	helo string
	from mailtext.Address
	to   []recipient
}

// End gives back what the talk holds, and counts one that brought nothing. No question of a
// [smtptalk.Door] says that a talk is over, and one whose process died asks none any more.
func (t *Talk) End() {
	if t.place != nil {
		t.place.leave()
		t.place = nil
	}
	if t.silent {
		t.silent = false
		defer func() { t.door.reportPanic(panics.RecoveredBeforeAuthentication(panics.ScopeEmail, recover())) }()
		t.door.asks.Count(Silent)
	}
}

// contain ends a talk that a fault happened in, and nothing beside it. Each question has it
// in a defer of its own.
func (t *Talk) contain(said *smtptalk.Answer) {
	p := panics.RecoveredBeforeAuthentication(panics.ScopeEmail, recover())
	if p == nil {
		return
	}
	t.door.reportPanic(p)
	*said = verdict{Outcome: LaterFault}.answer(t.contact)
	defer func() { _ = recover() }() // for the count may be what has the fault
	t.door.asks.Count(LaterFault)
}

// reportPanic logs a panic, if there was one, by where it happened. Its value stays out of
// the line, since it can hold what a stranger wrote, and he may also bring it about as often as
// he likes, so there is one line a minute for each function.
func (d *Door) reportPanic(p *panics.Panic) {
	if p == nil || d.lines.Take("panic "+p.Function(), "", 1) != nil {
		return
	}
	log.Error("email_door_panicked", "kind", string(p.Kind), "function", p.Function(), "stack", p.Stack)
}

// say counts what the door came to, and is what the client hears of it.
func (t *Talk) say(v verdict) smtptalk.Answer {
	t.door.asks.Count(v.Outcome)
	return v.answer(t.contact)
}

// begin reads the settings anew.
func (t *Talk) begin() { t.domain, t.contact = t.door.asks.Domain(), t.door.asks.Contact() }

// soon is a context for one answer before the text.
func soon(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, answerTime, errClock)
}

// stillOpen is [Door.open] for an email, which is counted apart from the connection it came by.
func (d *Door) stillOpen(ctx context.Context) verdict {
	v := d.open(ctx)
	if v.Outcome == Closed {
		v.Outcome = LaterClosed
	}
	return v
}

// open is whether an email may come at this moment.
func (d *Door) open(ctx context.Context) verdict {
	if d.checks.areOver() {
		return verdict{Outcome: Closed}
	}
	if err := d.asks.Company.Now(ctx); err != nil {
		return d.failed(ctx, Closed, err)
	}
	return verdict{}
}

// Connect is asked before the greeting. A yes is not counted yet: whether somebody has come to bring
// an email his first message says ([Talk.Mail]).
func (t *Talk) Connect(ctx context.Context, client netip.Addr) (said smtptalk.Answer) {
	defer t.contain(&said)
	ctx, stop := soon(ctx)
	defer stop()
	t.begin()
	if v := t.connect(ctx, client); v.stands() {
		return t.say(v)
	}
	t.silent = true
	t.place.waits(t.HangUp)
	return goodClient
}

// Nameless is what is said in place of [Talk.Connect] to whomever a load balancer brings that has to
// say who it is, and didn't. Nobody can tell who writes, so nothing is asked.
func (t *Talk) Nameless() smtptalk.Answer { return t.unknown(NoProxyLine) }

// Unlisted is the same for whomever one brings that says who it is, and that nobody has listed.
func (t *Talk) Unlisted() smtptalk.Answer { return t.unknown(UnlistedProxy) }

func (t *Talk) unknown(o Outcome) (said smtptalk.Answer) {
	defer t.contain(&said)
	t.begin()
	return t.say(verdict{Outcome: o})
}

func (t *Talk) connect(ctx context.Context, client netip.Addr) verdict {
	d := t.door
	if v := d.open(ctx); v.stands() {
		return v
	}
	t.client, t.network, t.hidden = client.Unmap(), email.NetworkOf(client), !httpx.Public(client)
	// The pace is for strangers. Whoever comes from inside brings nothing anyway, and is mostly a
	// load balancer that looks every few seconds whether this server is well.
	if !t.hidden && !d.mayConnect(t.network) {
		return verdict{Outcome: NetworkBusy}
	}
	var full bool
	switch t.place, full = d.connections.enter(t.network); {
	case t.place != nil:
		return verdict{}
	case t.hidden: // All who come through one load balancer share its places, so it isn't this one who has too many.
		return verdict{Outcome: PrivateClient}
	case full:
		return verdict{Outcome: Busy}
	}
	return verdict{Outcome: NetworkBusy}
}

// mayConnect is whether one from n may once more, after all that have lately. HIS ADDRESS IS ASKED FIRST: once
// that has had what it may, what his network may stays for the others in it.
func (d *Door) mayConnect(n email.Network) bool {
	n = d.connections.countsAs(n)
	if host := n[email.Host]; host.IsValid() && d.hosts.Take(host.String(), "", 1) != nil {
		return false
	}
	return d.pace.Take(cmp.Or(n[email.Wide], n[email.Near]).String(), n[email.Near].String(), 1) == nil
}

// Mail is asked at MAIL FROM, which begins a message. THE FIRST ONE SAYS THAT A MAIL SERVER HAS COME,
// so only here is somebody turned away whose address nobody can tell, and it is known that one was.
func (t *Talk) Mail(ctx context.Context, envelope smtptalk.Envelope) (said smtptalk.Answer) {
	defer t.contain(&said)
	t.place.speaks()
	defer t.place.waits(t.HangUp)
	ctx, stop := soon(ctx)
	defer stop()
	t.begin()
	t.helo, t.from, t.to = envelope.Helo, envelope.From, nil
	first := t.silent
	t.silent = false
	if t.hidden {
		return t.say(verdict{Outcome: PrivateClient})
	}
	if first {
		t.door.asks.Count(Open)
	}
	if v := t.door.stillOpen(ctx); v.stands() {
		return t.say(v)
	}
	return goodSender
}

// Rcpt is asked at each RCPT TO, and is the last question before the text.
func (t *Talk) Rcpt(ctx context.Context, to mailtext.Address) (said smtptalk.Answer) {
	defer t.contain(&said)
	t.place.speaks()
	defer t.place.waits(t.HangUp)
	ctx, stop := soon(ctx)
	defer stop()
	target, v := t.recipient(ctx, to)
	if !v.stands() {
		t.to = append(t.to, recipient{address: to, target: target})
		return goodRecipient
	}
	said = t.say(v)
	if v.Outcome == NoSuchAddress {
		t.wrong++
		said.End = t.wrong >= maxWrong
	}
	return said
}

// recipient is whom an address stands for, or why its message is not to be sent.
func (t *Talk) recipient(ctx context.Context, to mailtext.Address) (email.Target, verdict) {
	d, none := t.door, email.Target{}
	if to.IsZero() { // <postmaster>, which every server has to know
		var err error
		if to, err = email.Address("postmaster", t.domain); err != nil {
			return none, d.failed(ctx, LaterDirectory, err)
		}
	}
	target, err := d.asks.Company.Target(ctx, to)
	switch {
	case errors.Is(err, email.ErrNobody):
		return none, verdict{Outcome: NoSuchAddress}
	case err == nil && (target == none || to.Domain() != t.domain):
		// NOTHING IS PASSED ON FOR OTHERS, whatever is said of their address. It is no no for
		// good, since the domain may have been changed a moment ago.
		err = errors.New("an address that is none of the company's is said to be one, or stands for nobody")
	}
	if err != nil {
		return none, d.failed(ctx, LaterDirectory, err)
	}
	if len(t.to) > 0 && !areHeldAlike(t.to[0].target, target) {
		return none, verdict{Outcome: Alone}
	}
	if !d.places.room(t.network) {
		return none, verdict{Outcome: LaterPlace}
	}
	return target, d.rooms.of(target, func() verdict { return d.roomOf(ctx, to, target) })
}

// roomOf asks whether an email to somebody could be answered now: whether the models can be asked
// about it, and the book has room for it. It asks for all who name that one in the next seconds,
// so it goes on where the one that asked has left.
func (d *Door) roomOf(ctx context.Context, to mailtext.Address, target email.Target) verdict {
	ctx, stop := soon(context.WithoutCancel(ctx))
	defer stop()
	probe := email.Arrival{To: []email.Target{target}, Kind: email.KindReturned}
	if target.Returned == uuid.Nil { // of what comes to a return address no model reads a word
		var err error
		if probe.With, err = d.asks.Checks.Ready(ctx); err != nil {
			return d.failed(ctx, LaterChecks, err)
		}
		// Nobody knows who writes yet. So this asks for somebody of the company's own, whom the
		// fewest limits hold of all who are owed an answer: where they have no room, nobody has.
		// Only at a private address it is known, and nobody is owed one there.
		probe.Kind, probe.Writer = email.KindMail, email.Party{Who: email.WhoPerson, Address: to}
		if target.Private() {
			probe.Writer.Who = email.WhoSystem
		}
	}
	standing, err := d.asks.Book.Look(ctx, probe)
	if err != nil {
		return d.failed(ctx, LaterBook, err)
	}
	return roomFor(standing, target.Private())
}

// areHeldAlike is whether the same rules hold for what is written to both. A return address
// stands for one email of the company's, and a private one is one writer's, so either is held
// like no other address.
func areHeldAlike(a, b email.Target) bool {
	isAlone := func(t email.Target) bool { return t.Returned != uuid.Nil || t.Private() }
	return !isAlone(a) && !isAlone(b) && a.Postmaster == b.Postmaster
}

// isNotice is whether the message under way goes to a return address.
func (t *Talk) isNotice() bool { return len(t.to) > 0 && t.to[0].target.Returned != uuid.Nil }

// Message is handed the text.
func (t *Talk) Message(ctx context.Context, _ smtptalk.Envelope, message io.Reader) (said smtptalk.Answer) {
	defer t.contain(&said)
	t.place.speaks()
	defer t.place.waits(t.HangUp)
	return t.say(t.message(ctx, message))
}
