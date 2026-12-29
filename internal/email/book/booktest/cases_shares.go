package booktest

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/period"
)

// shareCases are about how much of the limits outsiders can use up together.
var shareCases = []suiteCase{
	{"OutsidersLeaveAQuarter", outsidersLeaveAQuarter},
	{"OutsidersLeaveAQuarterOfTheSpace", outsidersLeaveAQuarterOfTheSpace},
	{"PlacesOfColleaguesAreNoOutsiders", placesOfColleagues},
	{"ASecondAnswerIsHeldToTheOutsidersPart", aSecondAnswer},
	{"OneDomainHasAFifthOfTheDay", oneDomainHasAFifthOfTheDay},
	{"ADomainsDayIsOneHoweverItsEmailsAreProven", aDomainsDayIsOne},
	{"WhatACompanyListedTakesNothingFromItsFirm", listedAtTheFirm},
	{"AnAnswerMakesKnownWhoeverGotIt", anAnswerMakesKnownWhoeverGotIt},
	{"WhoeverPaysNoLongerIsHeard", whoeverPaysNoLongerIsHeard},
	{"WhoeverIsShutOutByMistakeIsHeardAgain", shutOutByMistake},
	{"OneMailboxAtGmailIsOneWriter", oneMailboxAtGmailIsOneWriter},
	{"AServiceThatHandsOutAddressesCountsWhole", aServiceThatHandsOutAddresses},
	{"OneDomainWakesAnAgentThreeAtATime", oneDomainWakesThreeAtATime},
	{"AnEmailOnItsWayTakesItsPlaceInEachCrowd", onItsWayInEachCrowd},
	{"AllStraysWakeAnAgentThreeAtATime", straysWakeThreeAtATime},
	{"AWholeDayLeavesRoomForItsEvening", aWholeDay},
}

// What a counter or a limit is called for a share of it.
var ofNew, ofOutsiders = book.ShareNew.Named, book.ShareOutsiders.Named

// allAnswered has an agent answer each of them a day ago, so that none of them is new.
func (w *world) allAnswered(all ...email.Party) {
	w.Helper()
	for _, from := range all {
		w.answered(w.taken(from, "carl"))
	}
	w.newDayKeeping()
}

// customers are n outsiders, each at a domain of his own, whom an agent has answered.
func (w *world) customers(n int) []email.Party {
	w.Helper()
	all := make([]email.Party, n)
	for i := range all {
		all[i] = outsider(fmt.Sprintf("known@customer%d.example", w.next()))
	}
	w.allAnswered(all...)
	return all
}

// hears wants an email of this writer to be told "later" for this limit, or to have room where it is
// empty.
func (w *world) hears(from email.Party, agent, limit string) email.Room {
	w.Helper()
	r := w.look(w.mail(from, agent)).Room
	if want := map[bool]email.May{true: email.MayYes, false: email.MayLater}[limit == ""]; r.May != want || r.Limit != limit {
		w.Errorf("%s: %+v, want it to hear %s (%s)", from.Address, r, want, limit)
	}
	return r
}

// THE LAST QUARTER BELONGS TO THE COMPANY'S PEOPLE AND TO WHAT IT LISTED, since an agent answers by
// itself, and nobody at the company knows whom: all outsiders together use at most three quarters of
// what may be received and sent, rounded up, however many of them were answered. That is so for the
// company and for each agent.
func outsidersLeaveAQuarter(w *world) {
	known := w.customers(8)
	stranger := func() email.Party { return outsider(fmt.Sprintf("s@domain%d.example", w.next())) }
	nobody := func() { // sets a limit
		w.set(func(l *book.Limits) { l.Received, l.Sent = nil, nil })
		w.seat("maya", caps{})
	}
	for limit, set := range map[string]func(){
		book.LimitReceived:      func() { w.set(func(l *book.Limits) { l.Received = day(9) }) },
		book.LimitAgentReceived: func() { w.seat("maya", caps{received: day(9)}) },
		book.LimitSent:          func() { w.set(func(l *book.Limits) { l.Sent = day(9) }) },
		book.LimitAgentSent:     func() { w.seat("maya", caps{sent: day(9)}) },
	} {
		nobody()
		set()
		var in []email.Message
		for _, from := range known[:7] { // three quarters of nine are six and a bit
			w.hears(from, "maya", "")
			in = append(in, w.taken(from, "maya"))
		}
		w.hears(known[7], "maya", ofOutsiders(limit))
		w.hears(stranger(), "maya", ofOutsiders(limit)) // no new writer has used anything of their half

		// What an agent sends to them beyond an answer to each of theirs is held to it as well.
		places := limit == book.LimitSent || limit == book.LimitAgentSent
		if places {
			w.answered(in[0])
			if s := w.another(in[0]); s.State != email.StateChecking || s.Room.May != email.MayLater || s.Room.Limit != ofOutsiders(limit) {
				w.Errorf("%s: a second answer to one of them: %s", limit, words(s))
			}
			if s := w.write(w.unasked("maya", person("bob"))); s.Room.May != email.MayYes {
				w.Errorf("%s: an email to a colleague: %s", limit, words(s))
			}
		}
		in = append(in, w.taken(person("ada"), "maya"), w.taken(person("bob"), "maya"))
		w.hears(person("ada"), "maya", limit)

		for i, m := range in { // so that nobody holds a place on the next day
			if i > 0 || !places {
				w.answered(m)
			}
		}
		w.newDayKeeping()
	}

	// One of an agent's own that begins a thread is the company's, whoever gets it.
	nobody()
	w.set(func(l *book.Limits) { l.Sent = day(4) })
	for _, from := range known[:3] {
		w.taken(from, "ben")
	}
	w.hears(known[3], "ben", ofOutsiders(book.LimitSent))
	if s := w.write(w.unasked("maya", stranger())); s.State != email.StateChecking || s.Room.May != email.MayYes {
		w.Errorf("an agent begins a thread on a day that outsiders filled: %s", words(s))
	}
}

// And of the space, where nothing comes back at midnight: an email gives its room back when it is
// deleted, to whomever it was counted for.
func outsidersLeaveAQuarterOfTheSpace(w *world) {
	known := w.customers(3)
	before := w.used("", ofOutsiders(book.CounterBytes), "").Used
	w.set(func(l *book.Limits) { l.Space = 100_000 })
	large := func(from email.Party) email.Arrival {
		a := w.mail(from, "maya")
		a.Size, a.Original = 30_000, strings.NewReader(strings.Repeat("x", 30_000))
		return a
	}
	in := w.accepted(w.take(fine(large(known[0]))))
	w.accepted(w.take(fine(large(known[1]))))
	if r := w.look(large(known[2])).Room; r.May != email.MayLater || r.Limit != ofOutsiders(book.LimitSpace) {
		w.Errorf("outsiders would fill more than three quarters: %+v", r)
	}
	// An answer that nobody kept a place for needs room among theirs too, and one to a colleague doesn't.
	w.answered(in)
	d := w.draft(in)
	d.Another, d.Body.Bytes = true, make([]byte, 20_000)
	if s := w.write(d); s.State != "" || s.Room.May != email.MayLater || s.Room.Limit != ofOutsiders(book.LimitSpace) {
		w.Errorf("a second answer whose file goes beyond three quarters: %s", words(s))
	}
	own := w.unasked("maya", person("bob"))
	own.Body.Bytes = d.Body.Bytes
	if _, err := w.book.Delete(w.Context(), email.Filter{ID: w.written(own)}); err != nil {
		w.Fatal(err)
	}
	w.accepted(w.take(fine(large(person("ada")))))
	if u := w.used("", ofOutsiders(book.CounterBytes), ""); u.Used < before+60_000 || u.Used > before+61_000 || u.Ceiling != 75_000 {
		w.Errorf("the outsiders' part of the space: %+v, and %d before", u, before)
	}
	for _, from := range known {
		if _, err := w.book.Delete(w.Context(), email.Filter{Address: from.Address}); err != nil {
			w.Fatal(err)
		}
	}
	if u := w.used("", ofOutsiders(book.CounterBytes), ""); u.Used != 0 {
		w.Errorf("with all of theirs deleted: %+v", u)
	}
	if u := w.used("", book.CounterBytes, ""); u.Used < 30_000 || u.Used > 31_000 {
		w.Errorf("with one of a colleague's left: %+v", u)
	}
}

// A PLACE THAT IS HELD COUNTS WITH THOSE OF WHOEVER WROTE. The company's people whose emails wait for an
// answer use up nothing of what outsiders have together, only of the whole.
func placesOfColleagues(w *world) {
	known := w.customers(6)
	w.set(func(l *book.Limits) { l.Received, l.Sent = nil, day(8) }) // of which outsiders have six
	for range 3 {
		w.taken(person("ada"), "maya")
	}
	for _, from := range known[:5] {
		w.hears(from, "maya", "")
		w.taken(from, "maya")
	}
	w.hears(known[5], "maya", book.LimitSent) // since all eight are held
}

// AN ANSWER THAT NOBODY KEPT A PLACE FOR LEAVES ONLY WHERE OUTSIDERS HAVE ROOM, also where there was some
// as it was saved. Or an agent that writes several to each of them uses up the company's quarter.
func aSecondAnswer(w *world) {
	known := w.customers(6)
	w.set(func(l *book.Limits) { l.Received, l.Sent = nil, day(8) })
	in := w.taken(known[0], "maya")
	w.answered(in)
	s := w.another(in)
	if s.State != email.StateChecking || s.Room.May != email.MayYes {
		w.Fatalf("a second answer while there is room: %s", words(s))
	}
	w.check(s.ID, email.WordSend)
	for _, from := range known[1:] {
		w.taken(from, "maya")
	}
	w.lost(errOf(w.book.Claim(w.Context(), w.message(s.ID), "a claim")), "a second answer once outsiders have used up their part")
	own := w.written(w.unasked("maya", person("bob")))
	w.check(own, email.WordSend)
	w.deliver(own)
}

// ONE FIRM DOES NOT FILL THE DAY OF ALL THE OTHERS. Those at one domain whom an agent has answered
// have a fifth of it together, never less than ten, and the new ones there have ten of their own. It is
// a fifth of what may be received or of what may be sent, whichever is less.
func oneDomainHasAFifthOfTheDay(w *world) {
	at := func(name string, i int) email.Party { return outsider(fmt.Sprintf("%s%d@firm.example", name, i)) }
	known := []email.Party{at("k", 0), at("k", 1), at("k", 2), at("k", 3), at("k", 4)}
	other := outsider("ann@other-firm.example")
	w.allAnswered(append(known, other, person("ada"))...) // the last of whom makes no difference
	// come has all of some write until one hears later, and counts what was taken.
	come := func(all []email.Party) (n int, r email.Room) {
		for i := range 5 * len(all) {
			a := w.mail(all[i%len(all)], []string{"maya", "ben"}[i%2])
			if r = w.look(a).Room; r.May != email.MayYes {
				return n, r
			}
			m := w.accepted(w.take(fine(a)))
			w.must(w.book.Close(w.Context(), m.ID, false), "close") // so that none waits for an answer
			n++
		}
		return n, w.look(w.mail(all[0], "maya")).Room
	}
	fills := func(received, sent coord.Caps, want int) {
		w.Helper()
		w.set(func(l *book.Limits) { l.Received, l.Sent = received, sent })
		midnight := w.time().Truncate(24 * time.Hour).Add(24 * time.Hour)
		limit := book.LimitDomain
		if want == 5*len(known) { // each has written his own five
			limit = book.LimitWriter
		}
		if n, r := come(known); n != want || r.May != email.MayLater || r.Limit != limit || !r.Until.Equal(midnight) {
			w.Errorf("received %v, sent %v: %d of one firm are taken, want %d: %+v", received, sent, n, want, r)
		}
		news := []email.Party{at("n", w.next()), at("n", w.next()), at("n", w.next())} // of whom two would do
		if n, r := come(news); n != 10 || r.Limit != book.LimitDomain || !r.Until.Equal(midnight) {
			w.Errorf("received %v, sent %v: %d of new writers there are taken, want 10: %+v", received, sent, n, r)
		}
		w.hears(outsider("x@mail.firm.example"), "ben", book.LimitDomain)
		w.hears(other, "ben", "")
		w.hears(person("ada"), "ben", "")
		w.newDayKeeping()
	}
	// The domain of the company is young, and may send 50 emails a day whatever the settings say.
	fills(day(200), day(1000), 10)
	for range 2 {
		w.answered(w.taken(person("ada"), "maya"))
		w.newDayKeeping()
	}
	fills(day(200), day(1000), 15) // of 75, once there were three days on which it sent
	w.set(func(l *book.Limits) { l.Received, l.Sent = day(200), day(1000) })
	for range 24 {
		w.answered(w.taken(person("ada"), "maya"))
		w.newDayKeeping()
	}
	month := coord.Caps{period.Month: 9000}
	fills(day(101), day(1000), 21) // rounded up
	fills(day(200), day(101), 21)
	fills(day(101), month, 21)
	fills(month, day(101), 21)
	fills(day(45), day(1000), 10)
	fills(month, month, 5*len(known)) // there is no day to have a fifth of
}

// THE DAY OF A DOMAIN IS ONE HOWEVER ITS EMAILS ARE PROVEN, that of the new ones there and that of those
// whom an agent has answered. What a signature alone proves has half of it, and together with what a server
// of the domain's brought three quarters. So copies leave the rest to what is surer to come from the writer
// himself.
func aDomainsDayIsOne(w *world) {
	at := func(name string, i int) email.Party { return outsider(fmt.Sprintf("%s%d@firm.example", name, i)) }
	known := []email.Party{at("k", 0), at("k", 1), at("k", 2)} // who have ten together while the company's domain is young
	w.allAnswered(known...)
	parts := map[proven]int{signed: 5, listed: 8, himself: 10}
	for whose, from := range map[string]func(i int) email.Party{
		"new":      func(int) email.Party { return at("n", w.next()) },
		"answered": func(i int) email.Party { return known[i%len(known)] },
	} {
		for _, order := range [][3]proven{{signed, listed, himself}, {himself, listed, signed}, {listed, signed, himself}, {signed, himself, listed}} {
			taken := 0
			for _, how := range order {
				want := max(taken, parts[how]) // of which it has what the ones before it have left
				for i := 0; ; i++ {
					a := how.brings(w.mail(from(i), "maya"))
					if r := w.look(a).Room; r.May != email.MayYes {
						if taken != want || r.May != email.MayLater || r.Limit != book.LimitDomain {
							w.Errorf("the %s ones, brought in the order %s: with %d taken, one that %s brings hears %+v, want that once %d are",
								whose, order, taken, how, r, want)
						}
						break
					}
					w.must(w.book.Close(w.Context(), w.accepted(w.take(fine(a))).ID, false), "close")
					taken++
				}
			}
			w.newDayKeeping()
		}
	}
}

// A PROGRAM THAT THE COMPANY LISTED IS NO OUTSIDER, and neither is a colleague who writes from there: what
// they send uses up nothing of the day that the outsiders at the same domain have.
func listedAtTheFirm(w *world) {
	ann := outsider("ann@firm.example")
	w.allAnswered(ann)
	bills, ada := system("bills"), person("ada")
	bills.Address, ada.Address = address("bills@firm.example"), address("ada@firm.example")
	for range 12 { // in the slow start of the company's domain a fifth is ten
		w.accepted(w.take(fine(w.private(bills, "ben"))))
		w.must(w.book.Close(w.Context(), w.taken(ada, "ben").ID, false), "close")
	}
	w.hears(ann, "maya", "")
	w.hears(outsider("new@firm.example"), "maya", "")
}

// AN ANSWER MAKES KNOWN WHOEVER GOT IT, AND NOBODY ELSE: an agent gives it by itself, so it says
// nothing about who has the domain. A new writer is shut out with the other new ones there, and one who
// was answered by himself: nobody pays for him, and he for nobody.
func anAnswerMakesKnownWhoeverGotIt(w *world) {
	stop := func(from string) {
		w.Helper()
		if s := w.take(says(w.mail(outsider(from), "maya"), email.WordSpam)); s.State != email.StateRefused {
			w.Fatalf("an email that both models stop is %s", words(s))
		}
	}
	isShut := func(want bool, from string) {
		w.Helper()
		if s := w.look(w.mail(outsider(from), "maya")); want != (s.Room.Limit == book.LimitShutOut) || !want && s.Room.May != email.MayYes {
			w.Errorf("%s: %s, want shut out %v", from, words(s), want)
		}
	}
	w.allAnswered(outsider("ann@firm.example"), outsider("bob@firm.example"))

	// Three of Bob's are his alone, also beside two of new ones.
	for range 3 {
		stop("bob@firm.example")
	}
	isShut(true, "bob+x@firm.example")
	isShut(false, "ann@firm.example")
	isShut(false, "new@firm.example")
	stop("n1@firm.example")
	stop("n2@firm.example")
	isShut(false, "new@firm.example")

	// The third one of theirs shuts out whoever is new there.
	stop("n3@mail.firm.example")
	isShut(true, "new@firm.example")
	isShut(true, "new@mail.firm.example")
	isShut(false, "ann@firm.example")
	w.answered(w.taken(outsider("ann@firm.example"), "maya"))
	isShut(true, "new@firm.example") // an answer opens it for nobody

	// And a colleague who writes from there makes the domain known, from that moment on.
	ada := person("ada")
	ada.Address = address("ada@firm.example")
	w.taken(ada, "maya")
	isShut(false, "new@firm.example")
	isShut(true, "bob@firm.example")
}

// stoppedAt has one email of each of names at a domain stopped, and everybody new there shut out by it.
func (w *world) stoppedAt(domain string, names ...string) {
	w.Helper()
	for _, name := range names {
		if s := w.take(says(w.mail(outsider(name+"@"+domain), "maya"), email.WordSpam)); s.State != email.StateRefused {
			w.Fatalf("an email that both models stop is %s", words(s))
		}
	}
	w.shutAt(domain, true, append(names, "new")...)
}

// shutAt wants each of names at a domain to be shut out, or to be heard.
func (w *world) shutAt(domain string, want bool, names ...string) {
	w.Helper()
	for _, name := range names {
		if r := w.look(w.mail(outsider(name+"@"+domain), "maya")).Room; want != (r.Limit == book.LimitShutOut) || !want && r.May != email.MayYes {
			w.Errorf("%s@%s: %+v, want shut out %v", name, domain, r, want)
		}
	}
}

// THE EMAILS THAT SHUT SOMEBODY OUT ARE COUNTED FOR WHO HE IS NOW, whoever's was the third. One whom an agent has
// answered since pays for nobody else there, and once one of the company's people has written from there nobody
// does.
//
// Mutation: have the note on his own email hold against him, whomever it was for.
func whoeverPaysNoLongerIsHeard(w *world) {
	for i, order := range [][]string{{"n1", "n2", "bob"}, {"bob", "n1", "n2"}} {
		firm, other := fmt.Sprintf("firm%d.example", i), fmt.Sprintf("other%d.example", i)
		before := w.taken(outsider("bob@"+firm), "maya")
		until := w.time().Add(book.ShutOutFor)
		w.stoppedAt(firm, order...)
		w.answered(before)
		w.shutAt(firm, false, "bob")
		w.shutAt(firm, true, "n1", "new")
		// Nor do they pay for him: what he writes now keeps nobody else out longer.
		w.pass(time.Hour)
		w.take(says(w.mail(outsider("bob@"+firm), "maya"), email.WordSpam))
		if r := w.look(w.mail(outsider("new@"+firm), "maya")).Room; !r.Until.Equal(until) {
			w.Errorf("since one who was answered has an email stopped, a new one is shut out until %s, want %s", r.Until, until)
		}

		w.stoppedAt(other, order...)
		ada := person("ada")
		ada.Address = address("ada@" + other)
		w.taken(ada, "maya")
		w.shutAt(other, false, "bob", "n1", "new")
	}
}

// WHOEVER IS SHUT OUT BY MISTAKE HAS A WAY BACK: he writes to postmaster, which is open to everybody, and is heard
// again everywhere once an agent has answered him there. The others at his domain are not.
func shutOutByMistake(w *world) {
	for i, order := range [][]string{{"n1", "n2", "bob"}, {"bob", "n1", "n2"}} {
		domain := fmt.Sprintf("firm%d.example", i)
		w.stoppedAt(domain, order...)
		says := w.mail(outsider("bob@"+domain), "maya")
		says.Postmaster = true
		in := w.accepted(w.take(fine(says)))
		w.shutAt(domain, true, "bob") // since nobody has answered him yet
		w.answered(in)
		w.shutAt(domain, false, "bob")
		w.shutAt(domain, true, "n1", "n2", "new")
	}
}

// GMAIL TAKES NO NOTICE OF THE DOTS IN A NAME, nor of which of its two domains stands behind it. So
// one mailbox is one writer: in his day, in what he was answered and in what he asked of an agent. It is
// not so elsewhere, where a name with a dot can be somebody else's.
func oneMailboxAtGmailIsOneWriter(w *world) {
	spelled := []string{"john.smith@gmail.com", "johnsmith@gmail.com", "J.o.h.n.Smith+news@googlemail.com", "johnsmith@googlemail.com",
		"john.smit.h+a.b@gmail.com"}
	for i, from := range spelled {
		if s := w.look(w.mail(outsider(from), "maya")); s.Room.May != email.MayYes || !s.New {
			w.Fatalf("email %d of one mailbox: %s, new %v", i, words(s), s.New)
		}
		w.taken(outsider(from), "maya")
	}
	w.hears(outsider("j.ohnsmith@gmail.com"), "ben", book.LimitWriter)
	w.hears(outsider("john.smyth@gmail.com"), "ben", "")

	w.newDayKeeping()
	ours := w.answered(w.taken(outsider(spelled[0]), "maya"))
	if s := w.look(answers(w.mail(outsider(spelled[2]), "maya"), ours)); s.New || !s.Ours {
		w.Errorf("whoever was answered writes back under another spelling: new %v, ours %v", s.New, s.Ours)
	}
	w.must(w.book.Close(w.Context(), w.taken(outsider(spelled[3]), "maya").ID, true), "close")
	for _, to := range spelled {
		if s := w.write(w.unasked("ben", outsider(to))); s.Reason != book.ReasonNoMail {
			w.Errorf("an agent writes to %s, who wants no email: %s", to, words(s))
		}
	}

	for _, at := range []string{"firm.example", "outlook.com", "mail.gmail.com"} {
		for range 5 {
			w.taken(outsider("john.smith@"+at), "ben")
		}
		w.hears(outsider("john.smith@"+at), "ben", book.LimitWriter)
		w.hears(outsider("johnsmith@"+at), "ben", "")
	}
}

// AN ADDRESS THAT A SERVICE HANDS OUT BY THE DOZEN SAYS NOTHING OF WHO HAS IT, so what holds for a
// domain holds for all of them there. Nobody is known by it either, not even where one of the company's
// own people writes from one.
func aServiceThatHandsOutAddresses(w *world) {
	for _, at := range strings.Fields("duck.com mozmail.com passmail.net passinbox.com simplelogin.com slmail.me addy.io " +
		"anonaddy.com anonaddy.me") {
		from := func(name string) email.Party { return outsider(name + "@" + at) }
		known := []email.Party{from("tom"), from("tim"), from("pat"), from("sam")}
		w.allAnswered(known...)
		ada := person("ada")
		ada.Address = address("ada@" + at)
		w.taken(ada, "carl")
		for i := range 10 {
			w.taken(from(fmt.Sprint("n", i)), "maya")
		}
		w.hears(from("n10"), "maya", book.LimitDomain)
		for _, k := range known {
			w.taken(k, "ben")
		}
		// The inboxes of the other two are full.
		if n := len(w.due(email.Ripe{States: []email.State{email.StateAccepted}, Agents: []string{"maya", "carl"}})); n != 3 {
			w.Errorf("%s: %d of those who were answered wake their agent at once, want 3", at, n)
		}
		for _, m := range w.list(email.Filter{States: []email.State{email.StateAccepted}}) {
			w.must(w.book.Close(w.Context(), m.ID, false), "close")
		}
		w.newDayKeeping()

		for i := range 3 {
			w.take(says(w.mail(from(fmt.Sprint("bad", i)), "maya"), email.WordAttack))
		}
		if r := w.look(w.mail(from("n11"), "maya")).Room; r.Limit != book.LimitShutOut {
			w.Errorf("%s: a new writer after three bad ones: %+v", at, r)
		}
		w.hears(from("tom"), "maya", "")
	}
}

// ONE FIRM DOES NOT KEEP AN AGENT FROM ITS COLLEAGUES EITHER, whose emails lie behind it in the inbox:
// outsiders of one domain wake an agent three at a time, answered or not. At a mail service each writer
// counts for himself, and new writers of all domains count together as well.
func oneDomainWakesThreeAtATime(w *world) {
	firm := []email.Party{outsider("ann@firm.example"), outsider("bob@firm.example")}
	gmail := []email.Party{outsider("cid@gmail.com"), outsider("dan@gmail.com")}
	w.allAnswered(slices.Concat(firm, gmail, []email.Party{tom})...)
	wakes := func(want ...email.Message) {
		w.Helper()
		var got, ids []string
		for _, m := range w.due(email.Ripe{States: []email.State{email.StateAccepted}}) {
			got = append(got, m.ID.String())
		}
		for _, m := range want {
			ids = append(ids, m.ID.String())
		}
		if !slices.Equal(got, ids) {
			w.Fatalf("%d emails can be handed, want %d: %v and not %v", len(got), len(ids), got, ids)
		}
	}
	come := func(n int, agent string, all ...email.Party) (in []email.Message) {
		for i := range n {
			in = append(in, w.taken(all[i%len(all)], agent))
			w.pass(time.Second)
		}
		return in
	}
	a := come(5, "maya", firm...)
	b := come(4, "maya", gmail[0])
	c := come(1, "maya", gmail[1])
	d := come(1, "maya", tom)
	other := come(1, "ben", firm[1]) // whose inbox is another one
	e := come(3, "maya", outsider("new@firm.example"), outsider("new@else.example"), outsider("new@gmail.com"))
	f := come(1, "maya", outsider("next@third.example"))
	own := come(4, "maya", person("ada"))
	// The new one at the firm waits behind the firm's three, and leaves its place among the new ones.
	first := slices.Concat(a[:3], b[:3], c, d, other, e[1:], f, own)
	wakes(first...)
	for _, m := range first {
		w.hand(m.ID)
	}
	wakes()
	w.answered(a[0])
	wakes(a[3])
	w.hand(a[3].ID)
	w.must(w.book.Close(w.Context(), b[1].ID, false), "close")
	wakes(b[3])
	w.hand(b[3].ID)
	w.answered(a[1])
	w.answered(a[2])
	wakes(a[4]) // and the new one has a place at his firm now, and none among the new ones
	w.hand(a[4].ID)
	w.answered(e[1])
	wakes(e[0])

	// One that was handed an hour ago is counted no longer, whatever became of it.
	late := come(4, "maya", firm...)
	wakes(e[0])
	w.pass(time.Hour)
	wakes(e[0], late[0], late[1])
}

// AN EMAIL THAT IS ON ITS WAY TO ITS AGENT HAS ITS PLACE IN EACH CROWD, also where one of them is full by
// now: this server has begun with a new writer's as another one handed three of other new writers. Or
// his firm would wake the agent four at a time.
func onItsWayInEachCrowd(w *world) {
	ann := outsider("ann@firm.example")
	w.allAnswered(ann)
	come := func(from email.Party) email.Message {
		m := w.taken(from, "maya")
		w.pass(time.Second)
		return m
	}
	begun := come(outsider("new@firm.example"))
	for range 3 {
		w.hand(come(outsider(fmt.Sprintf("s@domain%d.example", w.next()))).ID)
	}
	hers := []uuid.UUID{come(ann).ID, come(ann).ID, come(ann).ID}
	var got []uuid.UUID
	for _, m := range w.due(email.Ripe{States: []email.State{email.StateAccepted},
		Begun: []email.Begun{{ID: begun.ID, State: begun.State, Due: begun.Due}}}) {
		got = append(got, m.ID)
	}
	if !slices.Equal(got, hers[:2]) {
		w.Errorf("beside one of the firm's that is on its way %d of its emails can be handed, want the first two of three", len(got))
	}
}

// ALL STRAYS ARE ONE CROWD, whomever they name, also at a mail service: whoever sends them on chooses whose
// they are. And none takes a place of what its writer sent here himself.
func straysWakeThreeAtATime(w *world) {
	names := []email.Party{outsider("ann@firm.example"), outsider("cid@gmail.com"), outsider("dan@gmail.com"), tom}
	w.allAnswered(names...)
	var strays, sent []uuid.UUID
	for i := range 5 {
		strays = append(strays, w.accepted(w.take(fine(w.stray(names[i%len(names)], "maya")))).ID)
		w.pass(time.Second)
	}
	for range 3 {
		sent = append(sent, w.taken(names[0], "maya").ID)
		w.pass(time.Second)
	}
	var got []uuid.UUID
	for _, m := range w.due(email.Ripe{States: []email.State{email.StateAccepted}}) {
		got = append(got, m.ID)
	}
	if want := slices.Concat(strays[:3], sent); !slices.Equal(got, want) {
		w.Errorf("of five strays and three emails of one writer %d can be handed, want three strays and those: %v and not %v", len(got), got, want)
	}
}

// A DAY ON WHICH OUTSIDERS WRITE AS MUCH AS THEY CAN HAS AN EVENING FOR THE OTHERS, by the figures
// that a company has which sets none: on the first days of its domain, and once that may send what the
// settings say.
func aWholeDay(w *world) {
	const domains, colleagues = 5, 8
	agents := []string{"maya", "ben", "carl"}
	for _, agent := range agents {
		w.seat(agent, caps{sent: day(100)}) // which each agent has where nothing is set
	}
	customer := func(d, i int) email.Party { return outsider(fmt.Sprintf("c%d@firm%d.example", i, d)) }
	hers := func(i int) email.Party { return outsider(fmt.Sprintf("g%d@gmail.com", i)) }
	taken := map[string]int{} // by whom, and as what
	// fill has somebody write until he hears no yes, and gives what he heard.
	fill := func(from email.Party, as string) email.Room {
		for {
			a := w.mail(from, agents[w.next()%len(agents)])
			if r := w.look(a).Room; r.May != email.MayYes {
				return r
			}
			w.accepted(w.take(fine(a)))
			taken[as]++
		}
	}
	// day fills one from midnight on: the customers of one firm after the other, then new addresses there,
	// and at a mail service both.
	fillDay := func() (heard map[string]int) {
		clear(taken)
		heard = map[string]int{}
		for d := range domains {
			for i := range colleagues {
				heard[fill(customer(d, i), fmt.Sprint("firm ", d)).Limit]++
			}
			for range 4 {
				heard[fill(outsider(fmt.Sprintf("n%d@firm%d.example", w.next(), d)), fmt.Sprint("new at firm ", d)).Limit]++
			}
		}
		for i := range 20 {
			heard[fill(hers(i), "gmail").Limit]++
		}
		for range 20 {
			heard[fill(hers(1000+w.next()), "new at gmail").Limit]++
		}
		return heard
	}
	all := func() (n int) {
		for _, some := range taken {
			n += some
		}
		return n
	}
	closeAll := func() {
		for _, m := range w.list(email.Filter{States: []email.State{email.StateAccepted}}) {
			w.must(w.book.Close(w.Context(), m.ID, false), "close")
		}
	}
	evening := func(newcomer string) {
		w.Helper()
		w.pass(20 * time.Hour)
		w.hears(outsider(fmt.Sprintf("first@new%d.example", w.next())), "maya", newcomer)
		w.answered(w.taken(person("ada"), "maya"))
		w.accepted(w.take(fine(w.private(system("bills"), "ben"))))
		id := w.written(w.unasked("carl", person("bob")))
		w.check(id, email.WordSend)
		w.deliver(id)
	}

	// The first day of all: nobody was answered, and the domain may send 50 emails.
	w.at(time.Date(2026, time.December, 8, 0, 0, 0, 0, time.UTC))
	heard := fillDay()
	if taken["firm 0"] != 10 || taken["new at firm 0"] != 0 || all() != 25 {
		w.Errorf("of the 50 that a young domain may send new writers have 25, and one firm 10 of them: %v", taken)
	}
	if heard[book.LimitDomain] == 0 || heard[ofNew(book.LimitSent)] == 0 {
		w.Errorf("they hear %v", heard)
	}
	evening(ofNew(book.LimitSent))
	closeAll()

	// Days on which it sends, and in the course of which an agent answers each of them.
	w.at(time.Date(2026, time.December, 9, 0, 0, 0, 0, time.UTC))
	for i := range 24 {
		for d := range domains {
			if i < colleagues {
				w.answered(w.taken(customer(d, i), "maya"))
			}
		}
		if i < 20 {
			w.answered(w.taken(hers(i), "ben"))
		}
		w.answered(w.taken(person("ada"), "carl"))
		w.newDayKeeping()
	}
	heard = fillDay()
	if taken["firm 0"] != 40 || taken["new at firm 0"] != 10 || taken["firm 2"] != 40 || taken["firm 3"] != 0 || all() != 150 {
		w.Errorf("of the 200 that a company receives outsiders have 150, one firm 40 of them, and new ones there 10: %v", taken)
	}
	if heard[book.LimitDomain] == 0 || heard[book.LimitWriter] == 0 || heard[ofOutsiders(book.LimitReceived)] == 0 {
		w.Errorf("they hear %v", heard)
	}
	evening(ofOutsiders(book.LimitReceived))
	closeAll()

	// And a day on which only new addresses write leaves a quarter to those who were answered.
	w.at(time.Date(2027, time.January, 3, 0, 0, 0, 0, time.UTC))
	clear(taken)
	for range 40 {
		fill(hers(1000+w.next()), "new at gmail")
	}
	if all() != 100 {
		w.Errorf("new writers have half of the 200, and got %d", all())
	}
	w.hears(customer(0, 0), "ben", "")
	evening(ofNew(book.LimitReceived))
}
