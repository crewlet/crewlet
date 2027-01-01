package booktest

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/period"
)

// limitCases are about how many emails there may be, and whose.
var limitCases = []suiteCase{
	{"WhatHoldsAPlaceAlwaysGoes", whatHoldsAPlaceAlwaysGoes},
	{"NewWritersLeaveTheRest", newWritersLeaveTheRest},
	{"AFileTakesItsRoomOnce", aFileTakesItsRoomOnce},
	{"NewWritersLeaveRoomForAnswers", newWritersLeaveRoomForAnswers},
	{"NewWritersWakeAnAgentThreeAtATime", newWritersWakeThreeAtATime},
	{"ThreeStoppedEmailsShutAWriterOut", threeStoppedEmailsShutAWriterOut},
	{"AMailServiceIsNeverCountedOrShutOutWhole", aMailServiceIsNeverCountedWhole},
	{"TheTenantsOfOneDomainCountEachForItself", theTenantsOfOneDomain},
	{"ACopySpeaksAgainstNobodysServer", aCopySpeaksAgainstNobodysServer},
	{"TheOrderOfStoppedEmailsDecidesNothing", theOrderOfStoppedEmails},
	{"TheFirstOfThreeIsKeptForAsLongAsItCounts", theFirstOfThreeIsKept},
	{"AllStraysShareOneDay", allStraysShareOneDay},
	{"AStrayCountsAgainstStraysAlone", aStrayCountsAgainstStraysAlone},
	{"YourOwnPeopleAndSystemsAreNeverShutOut", yourOwnAreNeverShutOut},
	{"OnlyWhoWeWroteToAnswersOurEmail", onlyWhoWeWroteToAnswers},
	{"AnAddressThatDoesNotExistIsNotUsedAgain", anAddressThatDoesNotExist},
	{"AChangedBudgetCountsAtOnce", aChangedBudgetCountsAtOnce},
	{"ANewDomainStartsWithFifty", aNewDomainStartsWithFifty},
	{"EveryLimitHolds", everyLimitHolds},
	{"AFullDayStaysFull", aFullDayStaysFull},
	{"TheSameWordsAgainCostNothing", theSameWordsAgainCostNothing},
	{"AnAgentsBudgetIsItsOwn", anAgentsBudgetIsItsOwn},
	{"OneFirstEmailUntilTheyAnswer", oneFirstEmailUntilTheyAnswer},
	{"AThreadTakesFiveAnswersADay", aThreadTakesFiveAnswers},
	{"AMonthThatIsUsedUpIsANoWithItsDate", aMonthThatIsUsedUp},
	{"ABudgetSaysWhatTheNextEmailHears", aBudgetSaysWhatTheNextEmailHears},
	{"AnEmailWithoutRoomSaysSo", anEmailWithoutRoomSaysSo},
	{"ManyAtOnceNeverPassOneLimit", manyAtOnceNeverPassOneLimit},
}

// AN EMAIL IS TAKEN ONLY WHILE IT CAN STILL BE ANSWERED, and what it takes for that nobody
// else gets: an answer goes on the fullest day, and an email that nobody waits for has to
// wait until all answers have their room.
func whatHoldsAPlaceAlwaysGoes(w *world) {
	w.set(func(l *book.Limits) { l.Sent = day(3) })
	one, two := w.taken(tom, "maya"), w.taken(eve, "ben")
	if u := w.used("", book.CounterSent, "day"); u.Used != 0 || u.Held != 2 || u.Ceiling != 3 {
		w.Fatalf("two emails to answer: %+v", u)
	}
	first := w.write(w.unasked("carl", person("ada")))
	if first.State != email.StateChecking || first.Room.May != email.MayYes {
		w.Fatalf("a third email has no room beside two answers: %s", words(first))
	}
	second := w.write(w.unasked("carl", person("bob")))
	if second.State != email.StateChecking {
		w.Fatalf("a fourth one is not saved: %s", words(second))
	}
	w.check(first.ID, email.WordSend)
	w.check(second.ID, email.WordSend)
	w.deliver(first.ID)
	if s := w.write(w.unasked("carl", person("cid"))); s.State != email.StateChecking || s.Room.May != email.MayLater || s.Room.Limit != book.LimitSent {
		w.Errorf("with the day full it is saved, and waits: %s", words(s))
	}
	w.lost(errOf(w.book.Claim(w.Context(), w.message(second.ID), "early")), "an email that nobody waits for, on a full day")
	if m := w.message(second.ID); m.State != email.StateWaiting || !m.Due.Equal(w.time().Add(time.Hour)) {
		w.Errorf("filled by answers still to come, it is %q and looked at again at %s", m.State, m.Due)
	}
	if s := w.look(w.mail(person("dan"), "maya")); s.Room.May != email.MayLater || s.Room.Limit != book.LimitSent || !s.Room.Until.IsZero() {
		w.Errorf("an email that could not be answered: %s", words(s))
	}
	for _, in := range []email.Message{one, two} {
		w.answered(in)
	}
	if u := w.used("", book.CounterSent, "day"); u.Used != 3 || u.Held != 0 {
		w.Errorf("on a full day both answers go: %+v", u)
	}
	w.pass(time.Hour)
	w.lost(errOf(w.book.Claim(w.Context(), w.message(second.ID), "early")), "one more on a day that is used up")
	midnight := w.used("", book.CounterSent, "day").Until
	if m := w.message(second.ID); !m.Due.Equal(midnight) {
		w.Errorf("on a day that is used up it is looked at again at %s", m.Due)
	}
	// The sentence takes the place it had, on the fullest day too.
	w.set(func(l *book.Limits) { l.Sent = day(4) })
	in := w.taken(tom, "maya")
	w.set(func(l *book.Limits) { l.Sent = day(1) })
	id := w.written(w.draft(in))
	w.check(id, email.WordStop)
	w.deliver(w.sentences(in.ID)[0].ID)
}

// NOBODY HAS TRIED AN EMAIL THAT HAS NO ROOM, and whoever looks at it reads that, and until when
// that is. It says so no longer once it leaves, nor once its check is asked anew, because its word
// became too old while it stood there.
func anEmailWithoutRoomSaysSo(w *world) {
	w.set(func(l *book.Limits) { l.Sent = day(1) })
	var ids []uuid.UUID
	for _, to := range []string{"ada", "bob", "cid"} {
		ids = append(ids, w.write(w.unasked("carl", person(to))).ID)
		w.check(ids[len(ids)-1], email.WordSend)
	}
	w.deliver(ids[0])
	stands := func(id uuid.UUID, state email.State, reason string, tries int) {
		w.Helper()
		if m := w.message(id); m.State != state || m.Reason != reason || m.Tries != tries {
			w.Errorf("it is %s for %q after %d tries, want %s for %q after %d", m.State, m.Reason, m.Tries, state, reason, tries)
		}
	}
	if !slices.Contains(book.Reasons(true), book.ReasonNoRoom) { // by which whoever shows emails has a sentence for it
		w.Error("the book doesn't list that there is no room among its reasons")
	}
	midnight := func() time.Time { return w.used("", book.CounterSent, "day").Until }
	for _, id := range ids[1:] {
		w.lost(errOf(w.book.Claim(w.Context(), w.message(id), "early")), "one more on a day that is used up")
		stands(id, email.StateWaiting, book.ReasonNoRoom, 0)
	}
	w.at(midnight())
	w.claim(ids[1])
	stands(ids[1], email.StateWaiting, "", 1)
	w.lost(errOf(w.book.Claim(w.Context(), w.message(ids[2]), "early")), "a second one on the next day")
	stands(ids[2], email.StateWaiting, book.ReasonNoRoom, 0)
	w.at(midnight())
	w.lost(errOf(w.book.Claim(w.Context(), w.message(ids[2]), "late")), "one whose word is too old")
	stands(ids[2], email.StateChecking, "", 0)
}

// STRANGERS NEVER GET THE LAST OF ANYTHING: whoever no agent has answered yet uses at most
// half of what may be received, rounded up, and half of the space. The rest is for the
// company's own people, its systems and those who were answered before.
func newWritersLeaveTheRest(w *world) {
	stranger := func(i int) email.Party { return outsider(fmt.Sprintf("s%d@domain%d.example", i, i)) }
	known := w.taken(tom, "ben")
	w.answered(known)
	w.newDayKeeping()
	for name, set := range map[string]func(){
		ofNew(book.LimitReceived):      func() { w.set(func(l *book.Limits) { l.Received = day(5) }); w.seat("maya", caps{}) },
		ofNew(book.LimitAgentReceived): func() { w.set(func(l *book.Limits) { l.Received = nil }); w.seat("maya", caps{received: day(5)}) },
	} {
		set()
		for i := range 3 {
			if s := w.look(w.mail(stranger(i), "maya")); s.Room.May != email.MayYes || !s.New {
				w.Fatalf("%s: stranger %d: %s, new %v", name, i, words(s), s.New)
			}
			w.taken(stranger(i), "maya")
		}
		if s := w.look(w.mail(stranger(4), "maya")); s.Room.May != email.MayLater || s.Room.Limit != name {
			w.Errorf("%s: a fourth stranger of five: %s", name, words(s))
		}
		for _, from := range []email.Party{tom, person("ada")} {
			if s := w.look(w.mail(from, "maya")); s.New {
				w.Errorf("%s: %s is new", name, from.Who)
			}
			w.taken(from, "maya")
		}
		if s := w.look(w.mail(system("bills"), "maya")); s.Room.May == email.MayYes {
			w.Errorf("%s: a sixth email of five: %s", name, words(s))
		}
		w.newDayKeeping()
	}

	w.set(func(l *book.Limits) { l.Received, l.Space = nil, 100_000 })
	w.seat("maya", caps{})
	before := w.used("", book.CounterBytes, "").Used
	large := func(from email.Party) email.Arrival {
		a := w.mail(from, "maya")
		a.Size, a.Original = 30_000, strings.NewReader(strings.Repeat("x", 30_000))
		return a
	}
	w.accepted(w.take(fine(large(stranger(5)))))
	if s := w.look(large(stranger(6))); s.Room.May != email.MayLater || s.Room.Limit != ofNew(book.LimitSpace) {
		w.Errorf("strangers would fill more than half of the space: %s", words(s))
	}
	w.accepted(w.take(fine(large(person("ada")))))
	w.accepted(w.take(fine(large(tom))))
	if s := w.look(large(person("ada"))); s.Room.May != email.MayLater || s.Room.Limit != book.LimitSpace {
		w.Errorf("the space is full: %s", words(s))
	}
	if u := w.used("", book.CounterBytes, ""); u.Used < before+90_000 || u.Ceiling != 100_000 {
		w.Errorf("the space: %+v", u)
	}
	if u := w.used("", ofNew(book.CounterBytes), ""); u.Used < 30_000 || u.Used > 31_000 || u.Ceiling != 50_000 {
		w.Errorf("the strangers' half of the space: %+v", u)
	}
	// An email that nobody waits for is not saved then, and can be written again later.
	first := w.unasked("maya", person("ada"))
	first.Body.Bytes = make([]byte, 20_000)
	if s := w.write(first); s.State != "" || s.Room.May != email.MayLater || s.Room.Limit != book.LimitSpace {
		w.Errorf("an email without room for it: %s", words(s))
	}
	if _, found := w.find(first.ID); found {
		w.Error("it was saved all the same")
	}
	// Whoever has an answer coming gets it, also from a full store.
	w.answered(w.list(email.Filter{Agent: "maya", States: []email.State{email.StateAccepted}})[0])
}

// An email to several agents is one file, and takes its room once: a stranger who writes to
// ten agents uses up no more of it than one who writes to one. Each row has its part of it,
// and gives that back when it is deleted.
func aFileTakesItsRoomOnce(w *world) {
	w.set(func(l *book.Limits) { l.Space = 100_000 })
	a := w.mail(tom)
	for i := range 10 {
		a.To = append(a.To, email.Target{Agent: fmt.Sprintf("agent%d", i)})
	}
	a.Size, a.Original = 45_001, strings.NewReader(strings.Repeat("x", 45_001))
	whole := int(a.Size) + len(a.Copy)
	w.accepted(w.take(fine(a)))
	for _, counter := range []string{book.CounterBytes, ofNew(book.CounterBytes)} {
		if used := w.used("", counter, "").Used; used < whole || used > whole+len(a.To) {
			w.Errorf("%s: a file of %d bytes that ten agents have takes %d", counter, whole, used)
		}
	}
	for left := len(a.To) - 1; left >= 0; left-- {
		if n, err := w.book.Delete(w.Context(), email.Filter{Agent: a.To[left].Agent, States: email.States}); err != nil || n != 1 {
			w.Fatalf("delete one of the copies: %d, %v", n, err)
		}
		if used, most := w.used("", book.CounterBytes, "").Used, (whole/len(a.To)+1)*left; used > most || left > 0 && used == 0 {
			w.Errorf("%d of ten rows take %d bytes, want %d", left, used, most)
		}
	}
}

// A new writer's email takes a place for its answer. NEW WRITERS TOGETHER TAKE AT MOST HALF OF
// THEM, the company's and an agent's, or a day's strangers would leave nobody else an answer
// and no agent an email of its own. What was sent to them stays theirs until the window ends.
func newWritersLeaveRoomForAnswers(w *world) {
	stranger := func() email.Party { return outsider(fmt.Sprintf("s@domain%d.example", w.next())) }
	w.set(func(l *book.Limits) { l.Sent = day(10) })
	w.seat("maya", caps{sent: day(4)})
	theirs := []email.Message{w.taken(stranger(), "maya"), w.taken(stranger(), "maya")}
	full := func(agent, limit string) {
		w.Helper()
		if s := w.look(w.mail(stranger(), agent)); s.Room.May != email.MayLater || s.Room.Limit != limit {
			w.Errorf("one more stranger for %s: %s, want %s", agent, words(s), limit)
		}
	}
	full("maya", ofNew(book.LimitAgentSent))
	for range 3 {
		theirs = append(theirs, w.taken(stranger(), "ben"))
	}
	full("ben", ofNew(book.LimitSent))
	if u := w.used("", ofNew(book.CounterSent), "day"); u.Used != 0 || u.Held != 5 || u.Ceiling != 5 {
		w.Errorf("the strangers' half: %+v", u)
	}
	// An answer to one of them uses up the place it had, and gives it to no other.
	w.answered(theirs[0])
	w.answered(theirs[4])
	full("ben", ofNew(book.LimitSent))
	if u := w.used("", ofNew(book.CounterSent), "day"); u.Used != 2 || u.Held != 3 {
		w.Errorf("the strangers' half after two answers: %+v", u)
	}
	// The other half is everybody else's.
	w.taken(person("ada"), "maya")
	id := w.written(w.unasked("maya", person("bob")))
	w.check(id, email.WordSend)
	w.deliver(id)
	w.taken(theirs[0].Party, "ben") // whom an agent has answered
	for _, in := range theirs[1:4] {
		w.answered(in)
	}
	w.pass(24 * time.Hour)
	w.taken(stranger(), "maya")
}

// newDayKeeping begins another day with every email still there.
func (w *world) newDayKeeping() { w.pass(24 * time.Hour) }

// Past 64 waiting wakes an agent's inbox is held for its colleagues too, so strangers wake
// it three at a time, and the others wait in the book. One that was handed an hour ago is
// no longer counted, whatever became of it.
func newWritersWakeThreeAtATime(w *world) {
	for i := range 5 {
		w.taken(outsider(fmt.Sprintf("s%d@domain%d.example", i, i)), "maya")
		w.pass(time.Second)
	}
	own := w.taken(person("ada"), "maya")
	wakes := func() []email.Message { return w.due(email.Ripe{States: []email.State{email.StateAccepted}}) }
	due := wakes()
	if len(due) != 4 || due[3].ID != own.ID {
		w.Fatalf("%d emails can be handed, want three strangers' and a colleague's", len(due))
	}
	for _, m := range due {
		w.hand(m.ID)
	}
	if n := len(wakes()); n != 0 {
		w.Errorf("%d more can be handed", n)
	}
	w.answered(due[0])
	if n := len(wakes()); n != 1 {
		w.Errorf("after one was answered %d can be handed, want the next", n)
	}
	w.pass(time.Hour)
	if n := len(wakes()); n != 2 {
		w.Errorf("an hour later %d can be handed, want both", n)
	}
}

// ONE STOPPED EMAIL MAY BE A MISTAKE OF THE MODELS, three are not: whoever wrote three
// different ones within 30 days is refused for seven, and no model reads him.
func threeStoppedEmailsShutAWriterOut(w *world) {
	stop := func(from email.Party) email.Standing {
		w.Helper()
		s := w.take(says(w.mail(from, "maya"), email.WordSpam))
		if s.State != email.StateRefused {
			w.Fatalf("an email that both models stop is %s", words(s))
		}
		return s
	}
	shut := func(from email.Party) email.Room { return w.look(w.mail(from, "maya")).Room }

	// Tim is new at a domain where an agent has answered Tom, which makes nobody known but Tom.
	w.answered(w.taken(tom, "ben"))
	first := w.mail(tim, "maya")
	w.take(says(first, email.WordSpam))
	for range 3 { // one email, brought to three agents and brought again
		again := again(first)
		again.To = []email.Target{{Agent: "ben"}, {Agent: "carl"}, {Agent: "maya"}}
		w.take(again)
	}
	w.pass(24 * time.Hour)
	stop(tim)
	if r := shut(tim); r.May != email.MayYes {
		w.Errorf("after two different ones: %+v", r)
	}
	w.pass(27 * 24 * time.Hour)
	stop(outsider("tim+news@customer.example"))
	until := w.time().Add(7 * 24 * time.Hour)
	for _, from := range []email.Party{tim, outsider("TIM+x@customer.example"), outsider("ann@customer.example")} {
		if r := shut(from); r.May != email.MayNo || r.Limit != book.LimitShutOut || !r.Until.Equal(until) {
			w.Errorf("%s after three of Tim's within 30 days: %+v", from.Address.Local(), r)
		}
	}
	if r := shut(tom); r.May != email.MayYes {
		w.Errorf("Tom pays for Tim: %+v", r)
	}
	w.pass(7*24*time.Hour - time.Second)
	if r := shut(tim); r.May != email.MayNo {
		w.Errorf("before seven days are over: %+v", r)
	}
	w.pass(time.Second)
	if r := shut(tim); r.May != email.MayYes {
		w.Errorf("after seven days: %+v", r)
	}

	// At a domain that nobody knows it is everybody new there: its owner can make a new
	// address for each email.
	for i := range 3 {
		stop(outsider(fmt.Sprintf("n%d@spam.example", i)))
	}
	if r := shut(outsider("new@mail.spam.example")); r.May != email.MayNo || r.Limit != book.LimitShutOut {
		w.Errorf("a new address at the same place: %+v", r)
	}
	if r := shut(eve); r.May != email.MayYes {
		w.Errorf("another domain is shut out with it: %+v", r)
	}
	// Whose domain a system or a site has written from is known by that alone.
	for _, of := range []email.Party{system("bills"), site("shop.example")} {
		w.accepted(w.take(fine(w.private(of, "maya"))))
		at := of.Address.Domain()
		for i := range 3 {
			stop(outsider(fmt.Sprintf("n%d@%s", i, at)))
		}
		if r := shut(outsider("help@" + at)); r.May != email.MayYes {
			w.Errorf("three strangers at a %s's domain shut it out: %+v", of.Who, r)
		}
	}

	// Kim was shut out alone, at a domain that somebody knew. It stays so when nobody does
	// any longer.
	kim := outsider("kim@bills.example")
	for range 3 {
		stop(kim)
	}
	if _, err := w.book.Delete(w.Context(), email.Filter{Address: system("bills").Address}); err != nil {
		w.Fatal(err)
	}
	if r := shut(kim); r.May != email.MayNo {
		w.Errorf("three of Kim's: %+v", r)
	}
	if r := shut(outsider("ann@bills.example")); r.May != email.MayYes {
		w.Errorf("Ann pays for Kim: %+v", r)
	}

	// Whoever hangs up before he hears no has been judged as well.
	for i := range 3 {
		a := says(w.mail(outsider(fmt.Sprintf("n%d@hasty.example", i)), "maya"), email.WordAttack)
		a.Gone = true
		w.take(a)
	}
	if r := shut(outsider("new@hasty.example")); r.Limit != book.LimitShutOut {
		w.Errorf("three were stopped, and their senders had left: %+v", r)
	}

	// One text that comes three times was judged once, and that may be the one mistake.
	ann := outsider("ann@bakery.example")
	text := w.mail(ann, "maya")
	w.take(says(text, email.WordSpam))
	for range 2 {
		a := w.mail(ann, "maya")
		a.Copy, a.Subject = text.Copy, text.Subject
		if s := w.take(a); s.State != email.StateRefused {
			w.Errorf("the same words once more are %s", words(s))
		}
	}
	for _, from := range []email.Party{ann, outsider("bob@bakery.example")} {
		if r := shut(from); r.May != email.MayYes {
			w.Errorf("one judgement of the models shuts out a domain: %+v", r)
		}
	}

	// Two in a month, for a year, are nobody's third.
	for range 6 {
		w.pass(16 * 24 * time.Hour)
		stop(eve)
	}
	if r := shut(eve); r.May != email.MayYes {
		w.Errorf("one stopped email every 16 days: %+v", r)
	}
	// An email that has its word already needs no new check, so it is not refused for
	// somebody's others.
	ok := w.mail(eve, "maya")
	gone := fine(ok)
	gone.Gone = true
	w.take(gone)
	stop(eve)
	stop(eve)
	if r := shut(eve); r.May != email.MayNo {
		w.Fatalf("two more: %+v", r)
	}
	w.accepted(w.take(again(ok)))
}

// NOBODY PAYS FOR WHO ELSE IS AT GMAIL: at a mail service each address counts for itself.
func aMailServiceIsNeverCountedWhole(w *world) {
	at := func(i int) email.Party { return outsider(fmt.Sprintf("n%d@gmail.com", i)) }
	for i := range 12 {
		s := w.look(w.mail(at(i), "maya"))
		if s.Room.May != email.MayYes {
			w.Fatalf("writer %d at one mail service: %s", i, words(s))
		}
		w.take(says(w.mail(at(i), "maya"), email.WordSpam))
	}
	for range 2 {
		w.take(says(w.mail(at(0), "maya"), email.WordSpam))
	}
	if r := w.look(w.mail(at(0), "maya")).Room; r.Limit != book.LimitShutOut {
		w.Errorf("three of one address: %+v", r)
	}
	if r := w.look(w.mail(at(1), "maya")).Room; r.May != email.MayYes {
		w.Errorf("one of another: %+v", r)
	}
}

// At some domains each customer of one service has a name below it. ONE OF THEM IS NOT THE
// OTHERS: a tenant counts, is known and is shut out by itself. SO IS A MAIL SERVICE'S CUSTOMER WHO HAS
// A NAME THERE, since he can write from any address below it, while each at the service's own domain
// counts for itself.
func theTenantsOfOneDomain(w *world) {
	for _, service := range []string{"onmicrosoft.com", "fastmail.com"} {
		at := func(name, tenant string) email.Party { return outsider(name + "@" + tenant + "." + service) }
		for i := range 12 {
			w.take(says(w.mail(at("x", fmt.Sprint("tenant", i)), "maya"), email.WordSpam))
		}
		if s := w.look(w.mail(at("jane", "honest-bakery"), "maya")); s.Room.May != email.MayYes {
			w.Errorf("twelve other tenants of %s were stopped: %s", service, words(s))
		}
		for i := range 3 {
			w.take(says(w.mail(at(fmt.Sprint("n", i), "spammer"), "maya"), email.WordSpam))
		}
		if s := w.look(w.mail(at("n4", "spammer"), "maya")); s.Room.Limit != book.LimitShutOut {
			w.Errorf("three of one tenant of %s were stopped: %s", service, words(s))
		}
	}
	if s := w.look(w.mail(outsider("n4@fastmail.com"), "maya")); s.Room.May != email.MayYes {
		w.Errorf("three of a customer's own name were stopped: %s", words(s))
	}
}

// A SIGNED EMAIL CAN BE SENT ON BY ANYBODY, and is its writer's all the same. A signature holds on
// every copy, and SPF where a server that his domain lists sends it on. So what somebody can have
// sent on uses up nothing of his own day, leaves room in his domain's ([aDomainsDayIsOne]) to what is
// surer to come from him, and shuts nobody out there: a stranger who had the automatic answers of a
// help desk could shut out its company. That holds for each step, since a help desk's own server
// writes under a return address of its own for each email, as a server does that sends on. Against
// what is no surer everything counts.
func aCopySpeaksAgainstNobodysServer(w *world) {
	brought := func(from string, way proven) email.Arrival { return way.brings(w.mail(outsider(from), "maya")) }
	asked := func(from string, way proven, word email.Word) email.Arrival {
		a := says(brought(from, way), word)
		a.Gone = true // so that none of them takes a place for its answer
		w.take(a)
		return a
	}
	for _, c := range []struct {
		limit string
		most  int
		word  email.Word
		from  func(domain string, i int) string
	}{
		// Three bad ones, each from another address, as nobody at that domain is known.
		{book.LimitShutOut, 3, email.WordAttack, func(domain string, i int) string { return fmt.Sprintf("n%d@bad-%s", i, domain) }},
		// A writer's five of a day, and the ten of his domain.
		{book.LimitWriter, 5, email.WordFine, func(domain string, _ int) string { return "ann@" + domain }},
		{book.LimitDomain, 10, email.WordFine, func(domain string, i int) string { return fmt.Sprintf("n%d@all-%s", i, domain) }},
	} {
		for before := range himself + 1 {
			domain := fmt.Sprintf("customer%d.example", before)
			for i := range c.most {
				asked(c.from(domain, i), before, c.word)
			}
			for way := range himself + 1 {
				room := w.look(brought(c.from(domain, c.most), way)).Room
				if counts := before >= way; counts != (room.Limit == c.limit) || counts != (room.May != email.MayYes) {
					w.Errorf("%s: after %d that %s brought, one that %s brings has the room %+v", c.limit, c.most, before, way, room)
				}
			}
		}
	}

	// His own five are all there behind five that somebody sent on.
	for before := range himself {
		ann := fmt.Sprintf("ann@customer%d.example", before)
		for i := range 5 {
			if r := w.look(brought(ann, himself)).Room; r.May != email.MayYes {
				w.Errorf("behind five that %s brought, his own number %d of the day hears %+v", before, i+1, r)
			}
			asked(ann, himself, email.WordFine)
		}
	}

	// One bad one more, which is surer, is not the last of too many.
	for before := range himself {
		domain := fmt.Sprintf("bad-customer%d.example", before)
		for way := before + 1; way <= himself; way++ {
			asked("ann@"+domain, way, email.WordAttack)
			if r := w.look(brought("tom@"+domain, way)).Room; r.May != email.MayYes {
				w.Errorf("behind three bad ones that %s brought, one that %s brings is the fourth: %+v", before, way, r)
			}
		}
	}

	// And what is his own stays so, also where somebody sends the very same one on. Another copy, which is
	// stopped later, keeps him out no longer.
	until := w.time().Add(book.ShutOutFor)
	for i := range 3 {
		w.take(signed.brings(again(asked(fmt.Sprintf("n%d@spam.example", i), himself, email.WordSpam))))
	}
	w.pass(time.Hour)
	asked("n3@spam.example", listed, email.WordSpam)
	if r := w.look(brought("new@spam.example", himself)).Room; r.Limit != book.LimitShutOut || !r.Until.Equal(until) {
		w.Errorf("a spammer sends his own emails on, and he hears %+v, want that he is shut out until %s", r, until)
	}
	if r := w.look(brought("new@spam.example", listed)).Room; !r.Until.Equal(until.Add(time.Hour)) {
		w.Errorf("behind the copy that was stopped an hour later one more hears %+v", r)
	}
}

// THREE STOPPED EMAILS SHUT OUT WHOM THEY SPEAK AGAINST, WHICHEVER CAME FIRST, and nobody else: behind two copies
// and one that its writer was seen to send no more copies are read, and what he and the others there send
// themselves is. The same holds where it is one email that he sent and that somebody sent on, before or after.
//
// Mutation: note only what speaks against the email that is stopped, have a note hold against everybody whose
// emails are no surer than its row is by now, or count the seven days from the one that was brought last.
func theOrderOfStoppedEmails(w *world) {
	for copied := range himself {
		// stop has an email stopped, and its sender leaves before he hears that.
		stop := func(a email.Arrival) {
			a = says(again(a), email.WordAttack)
			a.Gone = true
			w.take(a)
			w.pass(time.Minute)
		}
		for what, come := range map[string]func(a, b, own email.Arrival){
			"his own, then the copies":   func(a, b, own email.Arrival) { stop(own); stop(a); stop(b) },
			"his own between them":       func(a, b, own email.Arrival) { stop(a); stop(own); stop(b) },
			"his own after them":         func(a, b, own email.Arrival) { stop(a); stop(b); stop(own) },
			"his own, sent on last":      func(a, b, own email.Arrival) { stop(own); stop(a); stop(b); stop(copied.brings(own)) },
			"his own, sent on before it": func(a, b, own email.Arrival) { stop(a); stop(b); stop(copied.brings(own)); stop(own) },
		} {
			domain := fmt.Sprintf("firm%d.example", w.next())
			from := func(name string) email.Party { return outsider(name + "@" + domain) }
			come(copied.brings(w.mail(from("ann"), "maya")), copied.brings(w.mail(from("bob"), "maya")), w.mail(from("kim"), "maya"))
			for _, name := range []string{"kim", "new"} {
				for way := range himself + 1 {
					r := w.look(way.brings(w.mail(from(name), "maya"))).Room
					if shut := way <= copied; shut != (r.Limit == book.LimitShutOut) || !shut && r.May != email.MayYes {
						w.Errorf("%s, sent on by %s: an email of %s that %s brings hears %+v", what, copied, name, way, r)
					}
				}
			}
		}
	}

	// The seven days run from the last one that a model stopped, also where the first is brought once more after it.
	first := says(w.mail(eve, "maya"), email.WordSpam)
	first.Gone = true
	w.take(first)
	for range 2 {
		w.pass(24 * time.Hour)
		w.take(says(w.mail(eve, "maya"), email.WordSpam))
	}
	until := w.time().Add(book.ShutOutFor)
	w.pass(time.Hour)
	if s := w.take(again(first)); s.State != email.StateRefused {
		w.Fatalf("the premise: the first of three, brought again, is %s", words(s))
	}
	if r := w.look(w.mail(eve, "maya")).Room; r.Limit != book.LimitShutOut || !r.Until.Equal(until) {
		w.Errorf("since the first of three was brought again their writer hears %+v, want that he is shut out until %s", r, until)
	}
}

// AN EMAIL THAT WAS STOPPED STAYS IN THE BOOK FOR AS LONG AS IT CAN COUNT: the last of three may come 30 days after
// the first, and shuts their writer out for seven more. The engine deletes what is older. Three that lie further
// apart shut out nobody, also where a copy between them brought about that somebody counts.
//
// Mutation: keep it for the 30 days alone, or count what came after the last of three with them.
func theFirstOfThreeIsKept(w *world) {
	for _, c := range []struct {
		stopped     map[int]proven // on which days one is, and who brought it
		from, until int            // the days on which he is shut out
	}{
		{map[int]proven{0: himself, 14: himself, 29: himself}, 29, 36},
		{map[int]proven{0: himself, 14: himself, 30: himself}, 0, 0},
		{map[int]proven{0: himself, 28: listed, 29: himself, 31: himself}, 0, 0},
	} {
		from := outsider(fmt.Sprintf("tim@customer%d.example", w.next()))
		for day := range 40 {
			if way, is := c.stopped[day]; is {
				if s := w.take(says(way.brings(w.mail(from, "maya")), email.WordSpam)); s.State != email.StateRefused {
					w.Fatalf("%v: the one of day %d is %s", c.stopped, day, words(s))
				}
			}
			if s := w.look(w.mail(from, "maya")); (s.Room.Limit == book.LimitShutOut) != (day >= c.from && day < c.until) {
				w.Errorf("%v: on day %d he hears %s", c.stopped, day, words(s))
			}
			w.pass(24 * time.Hour)
			if _, err := w.book.Delete(w.Context(), email.Filter{Before: w.time().Add(-book.StoppedKept)}); err != nil {
				w.Fatal(err)
			}
		}
	}
}

// WHOSE NAME IS ON A STRAY SAYS NOTHING OF WHO BROUGHT IT. So all of them together have the ten emails
// a day that the new writers at one domain have, whatever names they are in and whoever's server brings
// them. Those domains lose nothing by it, and learn nothing: none is shut out, and none is known since one
// was answered.
func allStraysShareOneDay(w *world) {
	w.answered(w.taken(outsider("ann@known.example"), "maya"))
	answered := w.accepted(w.take(fine(w.stray(outsider("n0@once.example"), "maya"))))
	id := w.written(w.draft(answered))
	w.check(id, email.WordSend)
	if due := w.due(email.Ripe{States: []email.State{email.StateWaiting}, Domains: []string{"once.example"}}); len(due) != 0 {
		w.Error("while the domain of its writer rests, the answer to a stray is due")
	}
	w.deliver(id)
	for i := 1; i < 10; i++ {
		name := fmt.Sprintf("n%d@%s", i, []string{"known.example", "gmail.com", fmt.Sprintf("d%d.example", i)}[i%3])
		if i == 4 {
			name = "ann@known.example" // whom an agent has answered
		}
		a := w.stray(outsider(name), "maya")
		a.SPF = i > 5
		w.accepted(w.take(fine(a)))
	}
	for _, at := range []string{"n10@known.example", "n10@gmail.com", "n10@once.example", "n10@new.example", "ann@known.example"} {
		a := w.stray(outsider(at), "maya")
		if a.SPF = true; w.look(a).Room.Limit != book.LimitDomain || w.take(fine(a)).State == email.StateAccepted {
			w.Errorf("the eleventh stray of a day, in the name of %s, has room", at)
		}
		if s := w.look(w.mail(outsider(at), "maya")); s.Room.May != email.MayYes {
			w.Errorf("behind ten strays, what %s sends here has no room: %s", at, words(s))
		}
	}
	for i := range 10 {
		w.accepted(w.take(fine(w.mail(outsider(fmt.Sprintf("m%d@once.example", i)), "maya"))))
	}
	if s := w.look(w.mail(outsider("m10@once.example"), "maya")); s.Room.Limit != book.LimitDomain {
		w.Errorf("a stray was answered, and anybody at its domain is known: %s", words(s))
	}

	w.newDay()
	for i := range 3 {
		w.take(says(w.stray(outsider(fmt.Sprintf("n%d@bad.example", i)), "maya"), email.WordAttack))
		w.take(says(w.stray(eve, "maya"), email.WordAttack))
	}
	for what, a := range map[string]email.Arrival{"a stray in the name of the last of them": w.stray(outsider("n2@bad.example"), "maya"),
		"a stray in another name there": w.stray(outsider("n9@bad.example"), "maya"),
		"what is sent from there":       w.mail(outsider("n9@bad.example"), "maya"), "what the writer of three sends": w.mail(eve, "maya"),
		"a stray in any other name": w.stray(tom, "maya")} {
		if s := w.look(a); s.Room.May != email.MayYes {
			w.Errorf("behind the strays that were stopped, %s has no room: %s", what, words(s))
		}
	}
	if s := w.look(w.stray(eve, "maya")); s.Room.Limit != book.LimitShutOut {
		w.Errorf("behind three stopped strays in one name, a fourth is %s", words(s))
	}
}

// THE WRITER OF A STRAY MAY HAVE WRITTEN IT TO ANYBODY. So it takes nothing of his day here and shuts him
// out of nothing but strays, also where what he sends the company comes without SPF, as through an
// address of its own that sends it on.
func aStrayCountsAgainstStraysAlone(w *world) {
	sentOn := func(from email.Party) email.Arrival {
		a := w.mail(from, "maya")
		a.SPF, a.Own = false, false
		return a
	}
	for range 5 { // as many as one writer has in a day
		w.accepted(w.take(fine(w.stray(tom, "maya"))))
	}
	for range 3 { // and as many as shut one out
		w.take(says(w.stray(eve, "maya"), email.WordSpam))
	}
	w.take(says(sentOn(eve), email.WordSpam)) // which is the first of hers
	for from, limit := range map[email.Party]string{tom: book.LimitWriter, eve: book.LimitShutOut} {
		if s := w.look(w.stray(from, "maya")); s.Room.Limit != limit {
			w.Errorf("behind as many as reach the limit %s, one more stray is %s", limit, words(s))
		}
		if s := w.look(sentOn(from)); s.Room.May != email.MayYes {
			w.Errorf("strays count against what their writer sent here: %s", words(s))
		}
	}

	// His own counts against strays, whichever of the three it was.
	w.newDayKeeping()
	for own := range 3 {
		from := outsider(fmt.Sprintf("eve@order%d.example", own))
		for i := range 3 {
			a := w.stray(from, "maya")
			if i == own {
				a = sentOn(from)
			}
			w.take(says(a, email.WordSpam))
		}
		if s := w.look(w.stray(from, "maya")); s.Room.Limit != book.LimitShutOut {
			w.Errorf("behind two strays and one of his own, which came as number %d, one more stray is %s", own+1, words(s))
		}
		if s := w.look(sentOn(from)); s.Room.May != email.MayYes {
			w.Errorf("behind two strays and one of his own, which came as number %d, one more of his own is %s", own+1, words(s))
		}
	}
}

func yourOwnAreNeverShutOut(w *world) {
	for _, from := range []email.Party{person("ada"), system("bills")} {
		for range 6 {
			w.take(says(w.mail(from, "maya"), email.WordAttack))
		}
		if s := w.look(w.mail(from, "maya")); s.Room.May != email.MayYes {
			w.Errorf("a %s after six attacks: %s", from.Who, words(s))
		}
	}
	// And an outsider at their place is shut out alone.
	for range 3 {
		w.take(says(w.mail(outsider("x@example.com"), "maya"), email.WordAttack))
	}
	if s := w.look(w.mail(outsider("y@example.com"), "maya")); s.Room.May != email.MayYes {
		w.Errorf("the company's own domain is shut out: %s", words(s))
	}
}

// Newsletters come by the thousand, and an answer to an email of ours is none. It is one
// only if it comes from whom we wrote to: anybody can name a Message-ID that he has seen.
func onlyWhoWeWroteToAnswers(w *world) {
	ours := w.answered(w.taken(tom, "maya"))
	for name, tc := range map[string]struct {
		from email.Party
		ours email.Message
		want bool
	}{
		"whom we wrote to":               {tom, ours, true},
		"the same with another plus tag": {outsider("tom+x@customer.example"), ours, true},
		"somebody else there":            {tim, ours, false},
		"somebody it was forwarded to":   {eve, ours, false},
		"nothing of ours":                {tom, email.Message{MessageID: "x@customer.example"}, false},
	} {
		if s := w.look(answers(w.mail(tc.from, "maya"), tc.ours)); s.Ours != tc.want {
			w.Errorf("%s: ours %v, want %v", name, s.Ours, tc.want)
		}
	}
	// One that never left can't be answered.
	in := w.taken(tom, "maya")
	draft := w.message(w.written(w.draft(in)))
	if s := w.look(answers(w.mail(tom, "maya"), draft)); s.Ours {
		w.Error("an answer to an email that never left")
	}
}

func anAddressThatDoesNotExist(w *world) {
	to := outsider("nobody@far.example")
	id := w.written(w.unasked("maya", to))
	w.check(id, email.WordSend)
	_, by := w.claim(id)
	w.end(id, by, email.Outcome{State: email.StateUndelivered, Dead: true, Reason: "no such user"})
	if m := w.message(id); m.State != email.StateUndelivered || m.Reason != book.ReasonGone {
		w.Errorf("it is %q for %q", m.State, m.Reason)
	}
	if n, err := w.book.Delete(w.Context(), email.Filter{Address: to.Address}); err != nil || n != 1 {
		w.Fatalf("%d emails went: %v", n, err)
	}
	for _, agent := range []string{"maya", "ben"} { // it outlives a deletion, and holds for all
		if s := w.write(w.unasked(agent, to)); s.State != "" || s.Reason != book.ReasonGone {
			w.Errorf("%s writes to it again: %s", agent, words(s))
		}
	}
	if s := w.write(w.unasked("ben", outsider("somebody@far.example"))); s.State != email.StateChecking {
		w.Errorf("somebody else there: %s", words(s))
	}
	// Whoever has it now and writes himself gets his answer.
	w.answered(w.taken(to, "maya"))
}

func aChangedBudgetCountsAtOnce(w *world) {
	w.set(func(l *book.Limits) { l.Received = day(1) })
	w.taken(tom, "maya")
	a := w.mail(person("ada"), "maya")
	if s := w.take(fine(a)); s.State != email.StateChecked || s.Room.May != email.MayLater || s.Room.Limit != book.LimitReceived {
		w.Fatalf("a second email of one: %s", words(s))
	}
	if u := w.used("", book.CounterReceived, "day"); u.Used != 1 || u.Ceiling != 1 {
		w.Errorf("a budget is passed: %+v", u)
	}
	w.set(func(l *book.Limits) { l.Received = day(2) })
	w.accepted(w.take(again(a))) // no model is asked a second time
	w.seat("maya", caps{received: day(1)})
	if s := w.look(w.mail(person("ada"), "maya")); s.Room.May == email.MayYes {
		w.Errorf("a budget that was lowered: %s", words(s))
	}
	w.set(func(l *book.Limits) { l.Received = nil })
	w.accepted(w.take(fine(w.mail(person("ada"), "ben"))))
	if u := w.used("maya", book.CounterReceived, "day"); u.Used != 2 || u.Ceiling != 1 {
		w.Errorf("one agent's: %+v", u)
	}
}

// A domain that nobody has seen send must not send a thousand emails on its first day:
// 50 a day, half as many more after every three days on which it sent, and after 24 of
// them the company's own budget alone.
func aNewDomainStartsWithFifty(w *world) {
	w.set(func(l *book.Limits) { l.Sent, l.Received = coord.Caps{period.Day: 2000, period.Month: 9000}, nil })
	ceiling := func() int { return w.used("", book.CounterSent, "day").Ceiling }
	// WHOSE CEILING IT IS has to be known: no setting raises the domain's.
	isSlow := func(want bool) {
		w.Helper()
		for _, u := range []email.Used{w.used("", book.CounterSent, "day"), w.used("", ofNew(book.CounterSent), "day")} {
			if u.Slow != want {
				w.Errorf("a ceiling of %d is the domain's: %t, want %t", u.Ceiling, u.Slow, want)
			}
		}
		if w.used("maya", book.CounterSent, "day").Slow || w.used("ben", book.CounterReceived, "day").Slow {
			w.Error("the ceiling of one agent is the domain's")
		}
	}
	w.seat("maya", caps{sent: day(100)})
	w.seat("ben", caps{received: day(100)})
	want := []int{50, 75, 112, 168, 252, 378, 567, 850, 2000}
	for sent := range 25 {
		if got := ceiling(); got != want[sent/3] {
			w.Fatalf("after %d days on which it sent, it may send %d, want %d", sent, got, want[sent/3])
		}
		isSlow(sent < 24)
		w.answered(w.taken(person("ada"), "maya"))
		if got := ceiling(); got != want[sent/3] {
			w.Fatalf("on day %d the ceiling rises at noon to %d", sent, got)
		}
		w.pass(24 * time.Hour)
		if sent == 1 {
			w.pass(20 * 24 * time.Hour) // on which it sent nothing
		}
	}
	w.set(func(l *book.Limits) { l.Domain = "new.example.com" })
	if got := ceiling(); got != 50 {
		w.Errorf("another domain begins with %d", got)
	}
	if w.used("", book.CounterSent, "month").Slow {
		w.Error("the ceiling of a month is the domain's")
	}
	w.set(func(l *book.Limits) { l.Sent = day(30) })
	if got := ceiling(); got != 30 {
		w.Errorf("a smaller budget is raised to %d", got)
	}
	isSlow(false)
	w.set(func(l *book.Limits) { l.Sent = day(50) })
	isSlow(true) // of two alike, since whoever raises the setting alone changes nothing
	w.set(func(l *book.Limits) { l.Sent = nil })
	for i := range 50 {
		w.taken(person(fmt.Sprintf("p%d", i)), "maya")
	}
	if s := w.look(w.mail(person("ada"), "maya")); s.Room.May != email.MayLater || s.Room.Limit != book.LimitSent {
		w.Errorf("without a budget a new domain has no limit: %s", words(s))
	}
}

// EVERY LIMIT IS CODE. Each is used up, holds for one more, and opens again when it says.
func everyLimitHolds(w *world) {
	come := func(from email.Party, agent string) func() email.Room {
		return func() email.Room { return w.look(w.mail(from, agent)).Room }
	}
	some := func() email.Party { return outsider(fmt.Sprintf("o@d%d.example", w.next())) }
	write := func(agent string, to func() email.Party) func() email.Room {
		return func() email.Room {
			s := w.write(w.unasked(agent, to()))
			if (s.State == "") != (s.Room.May != email.MayYes) {
				w.Errorf("without room it is saved, or with room it is not: %s", words(s))
			}
			return s.Room
		}
	}
	var in email.Message // an outsider's
	adas := []email.Party{person("ada"), person("ada")}
	adas[1].Address = address("ada@another.example") // one of the company's people is a seat, and no address
	for _, tc := range []struct {
		limit string
		set   func()
		one   func(i int)
		most  int
		more  func() email.Room
		may   email.May
		opens bool // at the end of the day; if not, nobody knows when
	}{
		{limit: book.LimitReceived, set: func() { w.set(func(l *book.Limits) { l.Received = day(4) }) },
			one: func(int) { w.taken(person("ada"), "ben") }, most: 4, more: come(person("bob"), "maya"), may: email.MayLater, opens: true},
		{limit: book.LimitAgentReceived, set: func() { w.seat("maya", caps{received: day(4)}) },
			one: func(int) { w.taken(person("ada"), "maya") }, most: 4, more: come(person("bob"), "maya"), may: email.MayLater, opens: true},
		{limit: book.LimitAgentSent, set: func() { w.seat("maya", caps{sent: day(2)}) },
			one: func(int) { w.answered(w.taken(person("ada"), "maya")) }, most: 2, more: come(person("bob"), "maya"), may: email.MayLater, opens: true},
		{limit: book.LimitAgentSent, set: func() { w.seat("maya", caps{sent: day(2)}) }, // by places
			one: func(int) { w.taken(person("ada"), "maya") }, most: 2, more: come(person("bob"), "maya"), may: email.MayLater},
		{limit: book.LimitWriter, one: func(i int) { w.taken(tom, []string{"maya", "ben"}[i%2]) }, most: 5,
			more: come(outsider("Tom+more@customer.example"), "carl"), may: email.MayLater, opens: true},
		{limit: book.LimitWriter, one: func(int) { w.taken(system("bills"), "maya") }, most: 100,
			more: come(system("bills"), "ben"), may: email.MayLater, opens: true},
		{limit: book.LimitWriter, one: func(i int) { w.must(w.book.Close(w.Context(), w.taken(adas[i%2], "maya").ID, false), "close") }, most: 100,
			more: come(adas[0], "ben"), may: email.MayLater, opens: true},
		{limit: book.LimitDomain, one: func(i int) { w.taken(outsider(fmt.Sprintf("n%d@unknown.example", i/5)), "maya") }, most: 10,
			more: come(outsider("last@mail.unknown.example"), "ben"), may: email.MayLater, opens: true},
		{limit: book.LimitThread, set: func() { in = w.taken(tom, "maya") }, one: func(int) { w.oneMore(in) }, most: 5,
			more: func() email.Room { return w.look(named(w.mail(tom, "maya"), in)).Room }, may: email.MayLater, opens: true},
		{limit: book.LimitThread, set: func() { in = w.taken(tom, "maya") }, one: func(int) { w.oneMore(in) }, most: 5,
			more: func() email.Room { return w.another(in).Room }, may: email.MayLater, opens: true},
		{limit: book.LimitFirst, one: func(int) { w.written(w.unasked("maya", some())) }, most: 5, more: write("maya", some),
			may: email.MayLater, opens: true},
		// One who wrote before and has an answer counts as well: to begin is what is counted.
		{limit: book.LimitFirst, one: func(int) { to := some(); w.answered(w.taken(to, "maya")); w.written(w.unasked("maya", to)) },
			most: 5, more: write("maya", some), may: email.MayLater, opens: true},
		{limit: book.LimitFirst, one: func(i int) { w.written(w.unasked(fmt.Sprintf("agent%d", i%7), some())) }, most: 20,
			more: write("ben", some), may: email.MayLater, opens: true},
		{limit: book.LimitUnanswered, one: func(int) { w.written(w.unasked("maya", eve)) }, most: 1,
			more: write("ben", func() email.Party { return outsider("eve+again@other.example") }), may: email.MayNo},
	} {
		if tc.set != nil {
			tc.set()
		}
		for i := range tc.most {
			tc.one(i)
		}
		r := tc.more()
		if r.May != tc.may || r.Limit != tc.limit {
			w.Errorf("%s, after %d: %+v", tc.limit, tc.most, r)
		}
		if midnight := w.time().Truncate(24 * time.Hour).Add(24 * time.Hour); tc.opens && !r.Until.Equal(midnight) || !tc.opens && !r.Until.IsZero() {
			w.Errorf("%s: it opens again at %s", tc.limit, r.Until)
		}
		w.set(func(l *book.Limits) { l.Received = day(200) })
		w.seat("maya", caps{})
		if tc.opens {
			w.pass(24 * time.Hour)
			if r := tc.more(); r.May != email.MayYes {
				w.Errorf("%s: a day later there is no room: %+v", tc.limit, r)
			}
		}
		w.newDay()
	}
	// A colleague can be written to every day, and as often as the budgets allow.
	for range 8 {
		w.written(w.unasked("maya", person("ada")))
	}
	// Whoever answered a first email can be written to again.
	id := w.written(w.unasked("maya", eve))
	w.check(id, email.WordSend)
	w.deliver(id)
	w.pass(time.Minute)
	if m := w.accepted(w.take(fine(answers(w.mail(eve, "maya"), w.message(id))))); m.Thread != w.message(id).Thread {
		w.Error("the answer to a first email is in another thread")
	}
	w.written(w.unasked("ben", eve))
	for _, to := range []email.Party{system("bills"), site("shop.example")} {
		if s := w.write(w.unasked("maya", to)); s.State != "" || s.Reason != book.ReasonNotYours {
			w.Errorf("an email to a %s: %s", to.Who, words(s))
		}
	}
}

// TWELVE EMAILS ARE WITH THEIR MODELS AT ONCE, and before any word came there was room for
// each. As many are taken as the day has room for, and the others keep their word and hear
// "later", however often they are brought, until the next day.
func aFullDayStaysFull(w *world) {
	for _, tc := range []struct {
		limit string
		most  int
		from  func(i int) email.Party
	}{
		{book.LimitWriter, 5, func(int) email.Party { return tom }},
		{book.LimitDomain, 10, func(i int) email.Party { return outsider(fmt.Sprintf("n%d@unknown.example", i)) }},
	} {
		mails := make([]email.Arrival, 12)
		for i := range mails {
			mails[i] = w.mail(tc.from(i), "maya")
			if s := w.look(mails[i]); s.Room.May != email.MayYes {
				w.Fatalf("%s: email %d has no room: %s", tc.limit, i, words(s))
			}
		}
		is := func(state email.State) int { return len(w.list(email.Filter{States: []email.State{state}})) }
		for _, a := range mails {
			w.take(fine(a))
		}
		for range 2 {
			for _, a := range mails {
				if s := w.take(again(a)); s.State != email.StateAccepted && (s.State != email.StateChecked || s.Room.Limit != tc.limit) {
					w.Errorf("%s: brought again it is %s", tc.limit, words(s))
				}
			}
			w.pass(5 * time.Minute)
		}
		if n := is(email.StateAccepted); n != tc.most {
			w.Errorf("%s: %d were taken in a day, want %d", tc.limit, n, tc.most)
		}
		if u := w.used("", book.CounterReceived, "day"); u.Used != tc.most {
			w.Errorf("%s: %d count, want %d", tc.limit, u.Used, tc.most)
		}
		w.newDay()
	}

	// One that was asked about yesterday is one of today's five when it is taken today.
	left := make([]email.Arrival, 5)
	for i := range left {
		left[i] = fine(w.mail(tom, "maya"))
		left[i].Gone = true
		w.take(left[i])
	}
	w.pass(24 * time.Hour)
	for range 3 {
		w.taken(tom, "maya")
	}
	for i, a := range left {
		if s := w.take(again(a)); (s.State == email.StateAccepted) != (i < 2) {
			w.Errorf("after three of today, email %d of yesterday is %s", i, words(s))
		}
	}
}

// A STRANGER SENDS THE SAME WORDS AGAIN AND AGAIN, each time as a new email. No model is asked
// about them, so none counts as received, and beyond his day's five the book keeps no line.
func theSameWordsAgainCostNothing(w *world) {
	for from, word := range map[string]email.Word{"a@third.example": email.WordSpam, "b@fourth.example": email.WordFine} {
		first := w.mail(outsider(from), "maya")
		w.take(says(first, word))
		counted := w.used("", book.CounterReceived, "day").Used
		for i := range 20 {
			a := w.mail(first.Writer, "maya")
			a.Copy, a.Subject = first.Copy, first.Subject
			if s := w.take(a); (s.Room.Limit == book.LimitWriter) != (i >= 4) || s.Word != word {
				w.Errorf("%s: sent once more, copy %d is %s", word, i+1, words(s))
			}
		}
		if n := len(w.list(email.Filter{Address: first.Writer.Address})); n != 5 {
			w.Errorf("%s: 21 emails of one text are %d rows", word, n)
		}
		if u := w.used("", book.CounterReceived, "day"); word == email.WordSpam && u.Used != counted {
			w.Errorf("%d emails count that no model was asked about", u.Used-counted)
		}
	}
}

// AN AGENT'S BUDGET IS PASSED BY NO WAY ROUND: an email that was asked about for one agent and
// is then brought for another counts for that one too. For the company it counts once.
func anAgentsBudgetIsItsOwn(w *world) {
	w.seat("ben", caps{received: day(1)})
	for i := range 3 {
		a := fine(w.mail(person("ada"), "carl"))
		a.Gone = true
		w.take(a)
		bens := again(a)
		bens.To = []email.Target{{Agent: "ben"}}
		want := email.MayYes
		if i > 0 {
			want = email.MayLater
		}
		if s := w.look(bens); s.Room.May != want || i > 0 && s.Room.Limit != book.LimitAgentReceived {
			w.Errorf("email %d for ben, who may have one: %s", i+1, words(s))
		}
		if s := w.take(bens); (s.State == email.StateAccepted) != (i == 0) {
			w.Errorf("email %d for ben, who may have one, is %s", i+1, words(s))
		}
	}
	if u := w.used("ben", book.CounterReceived, "day"); u.Used != 1 {
		w.Errorf("ben has received %d", u.Used)
	}
	if u := w.used("", book.CounterReceived, "day"); u.Used != 3 {
		w.Errorf("three emails count %d times for the company", u.Used)
	}
}

// NOBODY GETS TWO EMAILS THAT HE DID NOT ASK FOR, whichever agents write them: one that still
// waits for other words stands there too, and what the check stopped is no answer of his, nor is a stray.
// That one has not left, so its limit is another: whoever asked is not told to wait for an answer to it.
func oneFirstEmailUntilTheyAnswer(w *world) {
	to := outsider("new@fresh.example")
	bens := func(what string, want email.May, limit ...string) {
		w.Helper()
		if s := w.write(w.unasked("ben", outsider("new+again@fresh.example"))); s.Room.May != want ||
			want != email.MayYes && s.Room.Limit != append(limit, book.LimitUnanswered)[0] {
			w.Errorf("%s, ben writes first as well: %s", what, words(s))
		}
	}
	id := w.written(w.unasked("maya", to))
	bens("in its check", email.MayNo)
	w.check(id, email.WordRewriteAdvertising)
	bens("while maya is to write other words", email.MayNo, book.LimitUnsent)
	if got := w.written(w.unasked("maya", to)); got != id {
		w.Error("maya's other words are another email")
	}
	w.check(id, email.WordSend)
	w.deliver(id)
	w.pass(time.Minute)
	w.take(says(answers(w.mail(to, "maya"), w.message(id)), email.WordSpam))
	bens("after a spam from there", email.MayNo)
	w.accepted(w.take(fine(w.stray(to, "maya"))))
	bens("after a stray", email.MayNo)
	gone := fine(answers(w.mail(to, "maya"), w.message(id)))
	gone.Gone = true
	w.take(gone)
	bens("after an answer that was not taken", email.MayNo)
	w.accepted(w.take(again(gone)))
	bens("after an answer", email.MayYes)
}

// An outsider gets at most five answers a day in one thread, so no more are saved than can go.
// A place is good for one answer, and each more needs room of its own.
func aThreadTakesFiveAnswers(w *world) {
	in := w.taken(tom, "maya")
	var saved []email.Standing
	for range 5 {
		saved = append(saved, w.another(in))
	}
	if s := w.another(in); s.State != "" || s.Room.May != email.MayLater || s.Room.Limit != book.LimitThread {
		w.Errorf("a sixth answer in one thread: %s", words(s))
	}
	if n := len(w.list(email.Filter{Thread: in.Thread})); n != 6 {
		w.Errorf("an email and five answers are %d rows", n)
	}
	for _, s := range saved {
		w.check(s.ID, email.WordSend)
		w.deliver(s.ID)
	}
	// Those that somebody waits for are held against the day too, also over midnight.
	first := w.taken(eve, "ben")
	for range 4 {
		w.accepted(w.take(fine(named(w.mail(eve, "ben"), first))))
	}
	w.pass(16 * time.Hour)
	if s := w.look(named(w.mail(eve, "ben"), first)); s.Room.May != email.MayLater || s.Room.Limit != book.LimitThread {
		w.Errorf("five answers are still to come in a thread, and a sixth email stands %s", words(s))
	}
}

// another writes one more answer to an email that has one.
func (w *world) another(in email.Message) email.Standing {
	d := w.draft(in)
	d.Another = true
	return w.write(d)
}

// oneMore sends one more answer.
func (w *world) oneMore(in email.Message) {
	w.Helper()
	s := w.another(in)
	if s.State != email.StateChecking {
		w.Fatalf("one more answer: %s", words(s))
	}
	w.check(s.ID, email.WordSend)
	w.deliver(s.ID)
}

// A MONTH THAT IS USED UP ON THE 7TH IS NO "TRY LATER": their server would try for days and
// then give the email back all the same. The writer hears the date at once, and so does an
// agent that wants to write. On the last day it is only a day away.
func aMonthThatIsUsedUp(w *world) {
	january := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
	month := func(n int) coord.Caps { return coord.Caps{period.Month: n} }
	ada, bob := person("ada"), person("bob")
	w.set(func(l *book.Limits) { l.Received = month(2) })
	in := w.taken(ada, "maya")
	w.taken(ada, "maya")
	a := w.mail(bob, "maya")
	if s := w.look(a); s.Room.May != email.MayNo || s.Room.Limit != book.LimitReceived || !s.Room.Until.Equal(january) {
		w.Errorf("with the month used up: %s", words(s))
	}
	w.set(func(l *book.Limits) { l.Received, l.Sent = day(200), month(3) })
	w.answered(in)
	w.oneMore(in)
	if s := w.look(a); s.Room.May != email.MayLater || !s.Room.Until.IsZero() {
		w.Errorf("one answer still to come fills the month: %s", words(s))
	}
	w.set(func(l *book.Limits) { l.Sent = month(2) })
	if s := w.look(a); s.Room.May != email.MayNo || s.Room.Limit != book.LimitSent || !s.Room.Until.Equal(january) {
		w.Errorf("an email that can't be answered this month: %s", words(s))
	}
	d := w.unasked("maya", bob)
	if s := w.write(d); s.State != "" || s.Room.May != email.MayNo || !s.Room.Until.Equal(january) {
		w.Errorf("an email that can't go this month: %s", words(s))
	}
	if _, found := w.find(d.ID); found {
		w.Error("it was saved all the same")
	}
	// One that was saved before the month was used up is looked at once a day until it is over.
	w.set(func(l *book.Limits) { l.Sent = month(4) })
	saved := w.written(w.unasked("maya", bob))
	w.check(saved, email.WordSend)
	w.set(func(l *book.Limits) { l.Sent = month(2) })
	w.lost(errOf(w.book.Claim(w.Context(), w.message(saved), "early")), "a claim in a month that is used up")
	if m := w.message(saved); !m.Due.Equal(w.time().Add(24*time.Hour)) || w.isDue(saved) {
		w.Errorf("in a month that is used up it is looked at again at %s", m.Due)
	}
	w.pass(24*24*time.Hour + 14*time.Hour) // to 11 o'clock in the evening of the 31st
	if s := w.look(a); s.Room.May != email.MayLater || !s.Room.Until.Equal(january) {
		w.Errorf("an hour before the month is over: %s", words(s))
	}
	s := w.write(d)
	if s.State != email.StateChecking || s.Room.May != email.MayLater {
		w.Fatalf("an hour before the month is over: %s", words(s))
	}
	w.check(d.ID, email.WordSend)
	w.lost(errOf(w.book.Claim(w.Context(), w.message(d.ID), "early")), "a claim in the old month")
	if m := w.message(d.ID); !m.Due.Equal(january) {
		w.Errorf("it is looked at again at %s", m.Due)
	}
	w.pass(time.Hour)
	w.deliver(d.ID)
}

// WHAT IS SAID OF A BUDGET IS WHAT THE NEXT EMAIL HEARS OF IT: that it has room, when it has
// room again, or a no with its date, and no moment where only places kept for answers fill it.
// Each window says so for itself, and so do the half of new writers and the space for files.
func aBudgetSaysWhatTheNextEmailHears(w *world) {
	month := func(n int) coord.Caps { return coord.Caps{period.Month: n} }
	midnight := time.Date(2026, time.December, 8, 0, 0, 0, 0, time.UTC)
	january := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
	bob, stranger := person("bob"), outsider("new@fresh.example")
	// Three came, two of them from new writers, whose answers are still to come. One went out.
	w.answered(w.taken(person("ada"), "maya"))
	w.taken(tom, "maya")
	w.taken(eve, "maya")
	hears := func(agent, counter string, p period.Period, from email.Party, may email.May, opens time.Time) {
		w.Helper()
		u, next := w.used(agent, counter, p), w.look(w.mail(from, "maya")).Room
		if u.May != may || !u.Opens.Equal(opens) {
			w.Errorf("%q, %s a %s: it says %+v, want %q until %s", agent, counter, p, u, may, opens)
		}
		if next.May != may || !next.Until.Equal(opens) {
			w.Errorf("%q, %s a %s: the next email hears %+v, want %q until %s", agent, counter, p, next, may, opens)
		}
	}
	for _, agent := range []string{"", "maya"} {
		for _, tc := range []struct {
			caps    caps
			counter string
			p       period.Period
			from    email.Party
			may     email.May
			opens   time.Time
		}{
			{caps{received: day(4)}, book.CounterReceived, period.Day, bob, email.MayYes, time.Time{}},
			{caps{received: day(4)}, ofNew(book.CounterReceived), period.Day, stranger, email.MayLater, midnight},
			{caps{received: day(3)}, book.CounterReceived, period.Day, bob, email.MayLater, midnight},
			{caps{received: month(3)}, book.CounterReceived, period.Month, bob, email.MayNo, january},
			{caps{sent: day(4)}, book.CounterSent, period.Day, bob, email.MayYes, time.Time{}},
			{caps{sent: month(3)}, book.CounterSent, period.Month, bob, email.MayLater, time.Time{}},
			{caps{sent: month(4)}, ofNew(book.CounterSent), period.Month, stranger, email.MayLater, time.Time{}},
			{caps{sent: day(1)}, book.CounterSent, period.Day, bob, email.MayLater, midnight},
			{caps{sent: month(1)}, book.CounterSent, period.Month, bob, email.MayNo, january},
		} {
			w.set(func(l *book.Limits) { l.Received, l.Sent = nil, nil })
			w.seat("maya", caps{})
			if agent == "" {
				w.set(func(l *book.Limits) { l.Received, l.Sent = tc.caps.received, tc.caps.sent })
			} else {
				w.seat(agent, tc.caps)
			}
			hears(agent, tc.counter, tc.p, tc.from, tc.may, tc.opens)
		}
	}
	w.seat("maya", caps{})
	hears("", book.CounterBytes, "", bob, email.MayYes, time.Time{})
	taken := int64(w.used("", book.CounterBytes, "").Used)
	w.set(func(l *book.Limits) { l.Space = taken })
	hears("", book.CounterBytes, "", bob, email.MayLater, time.Time{})
	w.set(func(l *book.Limits) { l.Space, l.Received = space, month(3) })
	w.pass(24*24*time.Hour + 14*time.Hour) // to 11 o'clock in the evening of the 31st
	hears("", book.CounterReceived, period.Month, bob, email.MayLater, january)
}

// Several servers decide at once. A budget is never passed all the same, one email is
// never taken twice, and one step is never two servers'.
func manyAtOnceNeverPassOneLimit(w *world) {
	const servers = 12
	at := func(do func(i int)) {
		var all sync.WaitGroup
		for i := range servers {
			all.Go(func() { do(i) })
		}
		all.Wait()
	}
	count := func(state email.State) (n int) {
		for _, m := range w.list(email.Filter{}) {
			if m.State == state {
				n++
			}
		}
		return n
	}
	w.set(func(l *book.Limits) { l.Received = day(7) })
	different := make([]email.Arrival, servers)
	for i := range different {
		different[i] = fine(w.mail(person("ada"), "maya"))
	}
	at(func(i int) {
		if _, err := w.book.Take(w.Context(), different[i]); err != nil {
			w.Errorf("take: %v", err)
		}
	})
	if n, u := count(email.StateAccepted), w.used("", book.CounterReceived, "day"); n != 7 || u.Used != 7 || u.Held != 0 {
		w.Errorf("of a budget of seven %d were taken, and %d count", n, u.Used)
	}

	w.set(func(l *book.Limits) { l.Received = nil })
	same := make([]email.Arrival, servers)
	one := w.mail(tom, "ben")
	for i := range same {
		same[i] = fine(again(one))
	}
	ids := make([]uuid.UUID, servers)
	at(func(i int) {
		s, err := w.book.Take(w.Context(), same[i])
		if err != nil {
			w.Errorf("take: %v", err)
		}
		ids[i] = s.ID
	})
	if ids = slices.Compact(ids); len(ids) != 1 {
		w.Fatalf("one email has %d ids", len(ids))
	}
	id := w.written(w.draft(w.message(ids[0])))
	seen := w.message(id)
	var won sync.Map
	at(func(i int) {
		if _, err := w.book.Claim(w.Context(), seen, fmt.Sprint("server ", i)); err == nil {
			won.Store(i, true)
		}
	})
	n := 0
	won.Range(func(any, any) bool { n++; return true })
	if n != 1 {
		w.Errorf("%d servers have one step", n)
	}
}
