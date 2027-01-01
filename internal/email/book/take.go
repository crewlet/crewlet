package book

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/textcut"
)

// Why a row is where it is, beside the name of a rule and the words of the check.
const (
	// ReasonCopy is an email that another agent answers.
	ReasonCopy = "copy"
	// ReasonSystem is a listed system's or site's email, whose agent was woken: nobody waits for
	// an answer.
	ReasonSystem = "system"
	// ReasonTaken is a site's email that the run which signed up there took itself, so its agent
	// is not woken with it.
	ReasonTaken = "taken"
	// ReasonUnlisted is one of a system or a site that the company had taken off its list before
	// anybody was woken with it, or whose agent had left by then. Nobody is.
	ReasonUnlisted = "unlisted"
	// ReasonNoAnswer is an email whose agent said that it needs no answer.
	ReasonNoAnswer = "no_answer"
	// ReasonSentence is an email that got the fixed sentence, or a draft that came after it.
	ReasonSentence = "sentence"
	// ReasonStray is a stray ([email.Message.Stray]) that ended where any other email gets the fixed
	// sentence. Nobody got a word.
	ReasonStray = "stray"
)

// Reasons are all of the book's own that an email can have which came in or, for out, which an agent
// wrote. Whoever shows emails to people has a sentence for each. Beside them there are the rules of
// the door, the words of the checks and the lines of other mail servers.
func Reasons(out bool) []string {
	if out {
		return []string{ReasonStopped, ReasonSilent, ReasonBroken, ReasonNotRewritten, ReasonTries, ReasonTwice, ReasonUnfit, ReasonLeft,
			ReasonUnread, ReasonDomain, ReasonGone, ReasonFull, ReasonSpam, ReasonUnsaid, ReasonNoRoom, ReasonNoAnswer,
			ReasonSentence}
	}
	return []string{ReasonCopy, ReasonSystem, ReasonTaken, ReasonUnlisted, ReasonNoAnswer, ReasonSentence, ReasonStray}
}

// Prints are the two digests an email is known again by.
//
// same tells it from every other email: its kind, the writer, the Message-ID, the date and
// the text, or all of its bytes where nobody can read those. Whom it was written to is not in
// it, so its copies have one print, but for a private address, which has work of its own for it.
//
// word tells what the check was asked: who wrote and how that is proven, what a model is
// shown, and which models with which prompt. A word is about exactly that. Neither the agent
// nor the address that brought it is in it, nor its Message-ID and date, so the same words
// sent twice cost one check, unless others of his were read with them ([email.Joined]).
// Two things that a model is shown are left out, or the next copy would be judged anew: whether an
// agent has answered the writer before, and whether one of those others is lost ([email.Case.Earlier]).
func Prints(a email.Arrival) (same, word [32]byte) {
	says, address := a.Printed(), a.Writer.Address.Key()
	text := string(says.Sum[:])
	tells := []string{string(a.Kind), address, a.MessageID, a.Date.UTC().Format(time.RFC3339Nano), text, string(a.Digest[:])}
	if len(a.To) > 0 && a.To[0].Private() { // which gets its messages by itself
		to := a.To[0]
		if to.System != "" {
			to.Agent = "" // the company may set another one for it, and the email is the same
		}
		tells = append(tells, to.Agent, to.System, to.Site)
	}
	same = digest(tells...)
	// The name and the subject are shown to the agent beside the text, so a word is about
	// them too: nobody changes them once an email with other ones was found fine.
	return same, digest(address, string(a.Writer.Who), string(a.Writer.Doubt), a.Writer.Seat, a.Writer.Name, a.Writer.Proof, a.Subject, text,
		a.With, fmt.Sprint(a.Postmaster), string(says.Facts[:]), string(a.Joins.Before[:]))
}

// digest is of the parts and of where each ends, so that none can take a letter from the
// next one.
func digest(parts ...string) [32]byte {
	h := sha256.New()
	for _, p := range parts {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(p)))
		h.Write(length[:])
		h.Write([]byte(p))
	}
	return [32]byte(h.Sum(nil))
}

// Look is how an email that is coming stands, before any model is asked: whether it is in
// the book already, whether it answers an email of ours, whether its writer is new or shut
// out, and whether there is room for it. It changes nothing.
//
// A State other than none and checked is final, and whoever brought the email hears it
// again. Where there is a Word, no model is asked: [Take] has it.
func Look(v View, l Limits, a email.Arrival) (email.Standing, error) {
	a.Word, a.Rule, a.Looks, a.Gone = "", "", nil, false
	t, err := arrive(v, l, a)
	if err != nil {
		return email.Standing{}, err
	}
	agent, open := t.undecided()
	switch {
	case open && t.early():
		return tooEarly, nil
	case !open || a.Kind != email.KindMail:
		return t.stands(), nil
	}
	said, err := t.said()
	if err != nil {
		return email.Standing{}, err
	}
	room, err := t.room(agent, said.word)
	if err != nil {
		return email.Standing{}, err
	}
	s := t.standing(t.known[agent])
	s.Word, s.Rest, s.Room = said.word, said.rest(l), room
	return s, nil
}

// Take decides what becomes of an email that came in, once a rule or the check has spoken
// or was asked in vain. Whoever brought it may be told yes only when the change is written
// and the Standing says accepted, held, handed, answered or closed.
//
// The first word about an email stands: where the book has one, the arrival's is not
// looked at. THE LOOKS OF AN ARRIVAL SAY THAT A MODEL WAS ASKED about it, whatever came of
// that. Without them its Word counts for nothing, and where it can't be taken nothing of it
// is kept. Nor does it count where another email of the conversation was let in since [Look]: no model
// has read the two together, so it has to be brought once more.
func Take(v View, l Limits, a email.Arrival) (Change, email.Standing, error) {
	t, err := arrive(v, l, a)
	if err != nil {
		return Change{}, email.Standing{}, err
	}
	s, err := t.take()
	if err != nil {
		return Change{}, email.Standing{}, err
	}
	return t.change(), s, nil
}

// arriving is one email that comes in, as it is judged.
type arriving struct {
	*decision
	a       email.Arrival
	print   [32]byte // that its rows get their ids from
	sameKey string
	wordKey asking
	once    string         // [Row.Once] of this arrival
	agents  []string       // whom it was written to, each once
	about   map[string]Row // of an agent, the email of ours that this is a notice about
	// known is, of an agent, the row this email has: the one with which it was taken, or else
	// the one of this very question. It can have more of those, since it may come under
	// another name each time, or be brought by somebody else without a proof.
	known     map[string]Row
	others    []Row // the rows it has for agents it was not written to this time
	named     []Row // the emails it names, the last one first
	isNew     bool
	isOurs    bool
	isCounted bool // this question counts for the company already, and need not again
	// counts is when it was counted for an agent, for whom it need not be again.
	counts map[string]time.Time
}

func arrive(v View, l Limits, a email.Arrival) (*arriving, error) {
	d, err := decide(v, l, VerbTake)
	if err != nil {
		return nil, err
	}
	switch {
	case len(a.To) == 0:
		return nil, errors.New("book: the email was written to nobody")
	case !slices.Contains([]email.Kind{email.KindMail, email.KindAutomatic, email.KindReturned}, a.Kind):
		return nil, errors.New("book: this is no kind of email that comes in")
	case a.Word != "" && !slices.Contains(email.WordsIn, a.Word):
		return nil, errors.New("book: this is no word about an email that came in")
	case a.Kind == email.KindMail && a.Rule == "" && (!a.Writer.Who.Valid() || a.Writer.Address.IsZero()):
		return nil, errors.New("book: the email has no writer, and no rule refused it for that")
	case a.Kind == email.KindMail && a.Rule == "" && a.With == "":
		return nil, errors.New("book: Arrival.With is not set: a word holds only for the prompt and the models it is from")
	case a.Stray && a.Postmaster:
		return nil, errors.New("book: nothing shows that the writer of a stray wrote to anybody here, so not to postmaster")
	}
	t := &arriving{decision: d, a: a, about: map[string]Row{}, known: map[string]Row{}, counts: map[string]time.Time{}}
	if err = t.targets(); err != nil {
		return nil, err
	}
	if err = t.context(); err != nil {
		return nil, err
	}
	a.Joins = email.Joined{}
	same, itself := Prints(a)
	t.sameKey = d.key(ColumnSame, string(same[:]))
	joins, err := t.joins()
	if err != nil {
		return nil, err
	}
	if joins.Before != t.a.Joins.Before {
		t.a.Word = ""
	}
	t.a.Joins, t.wordKey = joins, t.ask(itself)
	if len(joins.Emails) > 0 {
		t.wordKey += "+" + t.ask(joins.Before)
	}
	// In the order of their lookup, which ends after so many rows: another order can find other conversations.
	t.once = string(t.ask(digest(append([]string{string(same[:]), string(itself[:])}, t.names()...)...)))
	_, word := Prints(t.a)
	t.print = digest(string(same[:]), string(word[:]), a.Rule, fmt.Sprint(a.Stray))
	rows, err := t.pick(Pick{Column: ColumnSame, Key: t.sameKey})
	if err != nil {
		return nil, err
	}
	question := string(t.wordKey)
	if a.Kind != email.KindMail || a.Rule != "" {
		question = "" // no model is asked, and the row says so
	}
	once := t.once
	for _, r := range rows {
		counted := t.counted(r)
		if counted {
			t.isCounted, t.counts[r.Keys.Agent] = true, r.Counted
		}
		if t.asksTheSame(r) && (counted || t.l.isOfToday(r)) {
			once = r.Once // or one email, brought for one agent after another, would be one more each time
		}
		_, known := t.known[r.Keys.Agent]
		switch {
		case a.Writer.Who == email.WhoPerson && r.Party.Who != email.WhoPerson, r.Stray && !a.Stray,
			a.Stray && !r.Stray && !wasTaken(r):
			// A COPY THAT SOMEBODY SENT ON DECIDES NOTHING FOR WHAT ITS WRITER SENDS, or whichever comes
			// first would say whose order a colleague's is, as where they write to an agent and to a list
			// that it is on, and whether anybody else ever hears a word. So the agent has theirs beside the
			// copy. While theirs waits for a word the copy brings none for it either: a stray is read without
			// the conversation that theirs goes on in ([arriving.joins]).
		case !wasTaken(r) && r.Keys.Word != question: // a no, or a "later", is for what was asked
		case !slices.Contains(t.agents, r.Keys.Agent):
			t.others = append(t.others, r)
		case wasTaken(r) || !known:
			t.known[r.Keys.Agent] = r
		}
	}
	t.once = once
	return t, nil
}

// wasTaken is whether whoever brought r heard yes.
func wasTaken(r Row) bool { return r.State != email.StateChecked && r.State != email.StateRefused }

// asking is the key of a question ([Keys].Word): of the email itself and, where others were read with it, of
// which those are, with a + between the two.
type asking string

func (t *arriving) ask(what [32]byte) asking {
	return asking(t.key(ColumnWord, fmt.Sprintf("%x", what)))
}

// itself is what was asked about the email alone: the same words are one question in every conversation.
func (a asking) itself() string {
	itself, _, _ := strings.Cut(string(a), "+")
	return itself
}

// asked is whether a model was asked about this very arrival.
func (t *arriving) asked() bool { return len(t.a.Looks) > 0 }

// asksTheSame is whether r is this very email, and what was asked about it is what would be asked now.
func (t *arriving) asksTheSame(r Row) bool {
	return r.Keys.Same == t.sameKey && r.Keys.Word == string(t.wordKey)
}

// counted is whether r says that this arrival is counted: on this day, whatever was let in since, or for as
// long as the word about its question stands. After that it is asked anew, and counts anew.
func (t *arriving) counted(r Row) bool {
	same := t.asksTheSame(r)
	return !r.Counted.IsZero() && ((same || r.Once == t.once) && t.l.today(r.Counted) ||
		same && r.Word != "" && t.l.fresh(r.Asked, wordKept))
}

// names are the ids of other emails that it names and that are looked for, the last one first and each once.
func (t *arriving) names() (ids []string) {
	for _, id := range slices.Backward(t.a.Refers[max(0, len(t.a.Refers)-maxNamed):]) {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// targets finds the agents that the email was written to.
func (t *arriving) targets() error {
	for _, to := range t.a.To {
		agent := to.Agent
		if to.Returned != uuid.Nil {
			if t.a.Kind == email.KindMail && t.a.Rule == "" {
				return errors.New("book: a return address takes notices, and this is none")
			}
			r, found, err := t.row(to.Returned)
			if err != nil {
				return err
			}
			if !found || r.Keys.Agent == "" && t.a.Kind != email.KindReturned {
				continue // erased, or its agent has gone: only a notice still says something of it
			}
			agent = r.Keys.Agent
			t.about[agent] = r
		} else if agent == "" {
			return errors.New("book: Target.Agent is not set: the address stands for no agent")
		}
		if !slices.Contains(t.agents, agent) {
			t.agents = append(t.agents, agent)
		}
	}
	return nil
}

// context finds out what the book knows of the writer and of the emails that this one
// names.
func (t *arriving) context() error {
	if t.a.Writer.Address.IsZero() || t.a.Rule != "" {
		return nil
	}
	writer, address := t.key(ColumnWriter, writer(t.a.Writer)), t.key(ColumnAddress, t.a.Writer.Address.Key())
	// Whoever names an email of somebody else's has seen it, and is no part of it: only the
	// writer's own are found, and those that went to him. A LOOK TAKES NO LONGER THE MORE HE
	// SENT, so an id counts once, and all of them together find so many and no more.
	left := maxNamedRows
	for _, id := range t.names() {
		if left == 0 {
			break
		}
		rows, err := t.pick(Pick{Column: ColumnMessage, Key: t.messageKey(t.a.Writer, id), Most: left})
		if err != nil {
			return err
		}
		left -= len(rows)
		for _, r := range rows {
			t.isOurs = t.isOurs || r.Out && !r.Sent.IsZero()
			if r.Keys.Address == address && r.Party.Who == t.a.Writer.Who && r.Party.Seat == t.a.Writer.Seat {
				t.named = append(t.named, r)
			}
		}
	}
	if t.a.Writer.Who != email.WhoOutsider {
		return nil
	}
	answered, err := t.pick(Pick{Column: ColumnWriter, Key: writer, States: []email.State{email.StateAnswered}, Most: 1})
	t.isNew = len(answered) == 0
	return err
}

// joins is what the writer wrote before in the conversations that he names an email of. ALL OF THEM COUNT: each
// receiver gets the email in his own ([arriving.keep]), and with another one alone the check would not have
// read what stands before it there. So it is one question for all copies as well, whoever each is brought for.
// The email itself is no earlier one, also where another agent has it already. An automatic reply and a notice
// are none either, since nothing of them is kept. A stray goes on in no conversation, and nobody in one by
// naming a stray ([arriving.threadOf]).
func (t *arriving) joins() (j email.Joined, err error) {
	const most = email.MaxBefore + 1 // of one conversation: where there are so many, he wrote more than is shown
	var before []Row
	in := map[uuid.UUID]bool{}
	for _, n := range t.named {
		if t.a.Stray || n.Stray || in[n.Thread] {
			continue
		}
		in[n.Thread] = true
		rows, err := t.pick(Pick{Column: ColumnThread, Key: idKey(n.Thread), Kinds: []email.Kind{email.KindMail}, States: email.LetIn,
			Most: most + 1}) // the email itself may be among them
		if err != nil {
			return email.Joined{}, err
		}
		// THE SAME ONES FOR EACH COPY OF IT, or the next one would be another question once an agent has it.
		rows = slices.DeleteFunc(rows, func(r Row) bool { return r.Keys.Same == t.sameKey })
		rows = rows[:min(most, len(rows))]
		// WHERE HE SENT THE SAME WORDS TWICE, so many rows are fewer emails, and others may stand behind them.
		before, j.More = append(before, rows...), j.More || len(rows) == most
	}
	slices.SortFunc(before, newestFirst)
	var those []string
	for _, r := range before {
		itself := asking(r.Keys.Word).itself()
		switch {
		case slices.Contains(those, itself): // it is one that two agents have
		case len(those) == email.MaxBefore:
			j.More = true
		default:
			those, j.Emails = append(those, itself), append(j.Emails, email.Earlier{ID: r.ID, Name: r.Party.Name})
		}
	}
	if j.More { // which the models are told, so a word from where those were all is none about this
		those = append(those, "more")
	}
	if len(those) > 0 {
		j.Before = digest(those...)
	}
	return j, nil
}

// newestFirst is the order of [View.Rows].
func newestFirst(a, b Row) int { return cmp.Or(b.At.Compare(a.At), bytes.Compare(b.ID[:], a.ID[:])) }

// its are the shares of a limit that the email counts in.
func (t *arriving) its() []Share {
	return SharesOf(t.a.Writer.Who, t.a.Kind, t.isNew)
}

// domain is the one that the writer counts with, and whether everybody there counts together.
func (t *arriving) domain() (name string, together bool) {
	name = mailtext.Owner(t.a.Writer.Address.Domain())
	return name, countsTogether(name)
}

// paysForDomain is whether the writer is shut out with everybody at his domain, since whoever has it
// can make a new address for each email: he is new, and nobody there is a person of the company or a
// listed system or site. AN ANSWER MAKES KNOWN WHOEVER GOT IT, AND NOBODY ELSE. An agent gives it by
// itself, so it says nothing of who has the domain. And whoever got it pays for nobody there.
func (t *arriving) paysForDomain() (bool, error) {
	domain, together := t.domain()
	if !t.isNew || !together {
		return false, nil
	}
	if handsOut(domain) {
		return true, nil
	}
	known, err := t.pick(Pick{Column: ColumnDomain, Key: t.key(ColumnDomain, domain),
		Whos: []email.Who{email.WhoPerson, email.WhoSystem, email.WhoSite}, Most: 1})
	return len(known) == 0, err
}

// undecided is the first agent for whom nobody has decided about the email yet.
func (t *arriving) undecided() (agent string, open bool) {
	for _, agent := range t.agents {
		if r, known := t.known[agent]; !known || r.State == email.StateChecked {
			return agent, true
		}
	}
	return "", false
}

// stands is the standing of an email about which everything is decided. Its sender hears
// one word for all whom it was written to, so where it was refused for some of them it is
// that of the first who has it.
func (t *arriving) stands() email.Standing {
	if len(t.agents) == 0 {
		return t.standing(Row{Message: email.Message{State: email.StateClosed}})
	}
	for _, agent := range t.agents {
		if r := t.known[agent]; r.State != email.StateRefused {
			return t.standing(r)
		}
	}
	return t.standing(t.known[t.agents[0]])
}

func (t *arriving) standing(r Row) email.Standing {
	return email.Standing{ID: r.ID, State: r.State, Reason: r.Reason, Word: r.Word, New: t.isNew, Ours: t.isOurs,
		Joins: t.a.Joins, Room: roomy}
}

// saying is what the check has said to the same question before: a word, or how often in a
// row it was silent. at is when it was last asked, and since when it is asked in vain today.
type saying struct {
	word      email.Word
	since, at time.Time
	silent    int
}

// rest is until when nobody asks it again: for a while where it was silent too often, and else
// for half as long as it is asked in vain by then. AN EMAIL COUNTS ONCE, HOWEVER OFTEN IT IS
// BROUGHT, so one that breaks a model off each time would have it asked all day long. This way
// it is asked some thirty times at most, and a server that comes back after twice the time, as
// Postfix does, has it asked again each time.
func (s saying) rest(l Limits) time.Time {
	var most time.Duration
	switch {
	case s.word != "":
	case s.silent >= maxSilent:
		most = silentRest
	case !s.since.IsZero():
		most = min(s.at.Sub(s.since)/2, silentRest)
	}
	if !l.fresh(s.at, most) {
		return time.Time{}
	}
	return s.at.Add(most)
}

// said finds the first word that was given to the same question, or how it was asked in vain.
func (t *arriving) said() (saying, error) {
	rows, err := t.pick(Pick{Column: ColumnWord, Key: string(t.wordKey), Since: t.l.Now.Add(-wordKept)})
	if err != nil {
		return saying{}, err
	}
	var none saying
	since := func(counted time.Time) { // the first question of a day is the one that is counted
		if t.l.today(counted) && (none.since.IsZero() || counted.Before(none.since)) {
			none.since = counted
		}
	}
	for _, counted := range t.counts { // also where another email was let in since
		since(counted)
	}
	for _, r := range rows {
		if r.Word != "" {
			if t.l.fresh(r.Asked, wordKept) {
				return saying{word: r.Word, at: r.Asked}, nil
			}
			continue
		}
		if none.silent = max(none.silent, r.Silent); r.Asked.After(none.at) {
			none.at = r.Asked
		}
		since(r.Counted)
	}
	return none, nil
}

// take judges the email for whoever of its receivers has not been decided about.
func (t *arriving) take() (email.Standing, error) {
	agent, open := t.undecided()
	switch {
	case !open:
		return t.stands(), nil
	case t.a.Rule != "" && t.a.Writer.Who.Program():
		return t.hold(t.of(agent))
	case t.a.Rule != "":
		return t.line(email.StateRefused, t.a.Rule)
	case t.early():
		return tooEarly, nil
	case t.a.Kind == email.KindReturned:
		return t.cameBack()
	case t.a.Kind != email.KindMail:
		return t.line(email.StateClosed, "")
	}
	said, err := t.said()
	if err != nil {
		return email.Standing{}, err
	}
	if said.word == "" && t.a.Word != "" && t.asked() {
		said = saying{word: t.a.Word, at: t.l.Now}
	}
	r := t.of(agent)
	if said.word == "" {
		return t.unsaid(r, said)
	}
	r.Word, r.Asked, r.Silent = said.word, said.at, 0
	if said.word == email.WordFine {
		return t.accept(r, email.StateAccepted)
	}
	if err := t.stop(&r); err != nil {
		return email.Standing{}, err
	}
	if t.neverRefused() {
		r.Reason = string(said.word)
		return t.accept(r, email.StateHeld)
	}
	if t.a.Gone {
		return t.leave(r, roomy)
	}
	return t.refuse(r)
}

// neverRefused is whether nobody hears a no from the check: whoever writes to postmaster, and
// a listed system or site, where nobody reads it.
func (t *arriving) neverRefused() bool { return t.a.Postmaster || t.a.Writer.Who.Program() }

// refuse keeps a line of an email that the check stopped for each agent it was written to,
// so that whoever brings it again hears of the same one. One that no model had to be asked
// about costs its writer nothing, so his day has to have room for it.
func (t *arriving) refuse(r Row) (email.Standing, error) {
	if t.asked() {
		if err := t.count(&r); err != nil {
			return email.Standing{}, err
		}
	} else if room, err := t.perDay(); err != nil {
		return email.Standing{}, err
	} else if room.May != email.MayYes {
		return t.leave(r, room)
	}
	for _, c := range t.each(r) {
		c.Reason, c.Keys.Ref = string(r.Word), email.Ref(c.ID)
		if err := t.step(&c, email.StateRefused); err != nil {
			return email.Standing{}, err
		}
		t.known[c.Keys.Agent] = c
	}
	return t.stands(), nil
}

// each is r, which is the first undecided agent's, and the rows of the others that are
// undecided, with what the check said.
func (t *arriving) each(r Row) []Row {
	rows := []Row{r}
	for _, agent := range t.agents {
		if old, known := t.known[agent]; agent == r.Agent || known && old.State != email.StateChecked {
			continue
		}
		c := t.of(agent)
		c.Word, c.Asked, c.Silent, c.Reason, c.Shuts = r.Word, r.Asked, 0, r.Reason, r.Shuts
		rows = append(rows, c)
	}
	return rows
}

// of is the email's row for one agent: the one it has, or a new one, with what this
// arrival says of it.
func (t *arriving) of(agent string) Row {
	r, known := t.known[agent]
	if !known {
		r.ID = arrivalID(t.l.Now, t.print, agent)
	}
	r.Agent, r.Kind, r.At, r.Once = agent, t.a.Kind, t.l.Now, t.once
	r.Subject = textcut.Within(t.a.Subject, mailtext.MaxSubject)
	r.SPF, r.Own, r.New = r.SPF || t.a.SPF, r.Own || t.a.Own, t.isNew // whoever sends a copy on takes nothing back
	r.Stray = t.a.Stray
	r.Keys.Agent, r.Keys.Same, r.Keys.Word = agent, t.sameKey, string(t.wordKey)
	if t.party(&r, t.a.Writer); r.Stray {
		r.Keys.Domain = t.key(ColumnDomain, strays)
	}
	return r
}

// unsaid keeps that a model was asked in vain. Where none was, the email comes again.
func (t *arriving) unsaid(r Row, before saying) (email.Standing, error) {
	now := before
	if t.asked() {
		if now.at = t.l.Now; now.since.IsZero() {
			now.since = now.at
		}
		// Only a model that works says something of the email with its silence.
		if slices.ContainsFunc(t.a.Looks, func(k email.Look) bool { return k.Word == "" && !k.Broke }) {
			now.silent++
		}
	}
	r.Word, r.Asked, r.Silent = "", now.at, now.silent
	rest := now.rest(t.l)
	s, err := t.leave(r, later(LimitWord, rest))
	if err != nil {
		return email.Standing{}, err
	}
	s.Rest = rest
	return s, nil
}

// leave keeps what the models said about an email that is not taken, for when it is brought
// again. Where none was asked the book has it all already, and nobody can fill it with lines
// by sending the same words again and again.
func (t *arriving) leave(r Row, room email.Room) (email.Standing, error) {
	if t.asked() {
		if err := t.count(&r); err != nil {
			return email.Standing{}, err
		}
		if err := t.step(&r, email.StateChecked); err != nil {
			return email.Standing{}, err
		}
	} else if _, known := t.known[r.Agent]; !known {
		r.ID = uuid.Nil
	}
	s := t.standing(r)
	s.Room = room
	return s, nil
}

// uncounted is whose budgets this question has still to be counted in: the company's, which is
// the empty one, and an agent's own. An email may have been asked about for another agent.
func (t *arriving) uncounted(agent string) (whose []string) {
	if !t.isCounted {
		whose = append(whose, "")
	}
	if _, counted := t.counts[agent]; !counted {
		whose = append(whose, agent)
	}
	return whose
}

// received is whether an email that counts has room in the budgets and in its writer's day.
func (t *arriving) received(agent string) (email.Room, error) {
	budgets, err := t.toReceive(t.uncounted(agent), t.its())
	if err != nil {
		return email.Room{}, err
	}
	day, err := t.perDay()
	return worst(budgets, day), err
}

// count counts the email as received: once for each question that is asked about it, however
// often it is brought, and once for those of one day that differ only in what was let in before.
// Its row then says when that was, or its word would cost once more on a later day. Where there
// is no room it is not counted, so that no budget and no day is ever passed: it is then not taken
// either, and counts when it is.
func (t *arriving) count(r *Row) error {
	whose := t.uncounted(r.Agent)
	if len(whose) == 0 {
		r.Counted = t.counts[r.Agent]
		return nil
	}
	r.Counted = time.Time{}
	room, err := t.received(r.Agent)
	if err != nil || room.May != email.MayYes {
		return err
	}
	t.isCounted, r.Counted = true, t.l.Now
	return t.add(CounterReceived, whose, t.its())
}

// answered is whether another agent has the email already and answers it.
func (t *arriving) answered() bool {
	has := func(r Row) bool { return wasTaken(r) && r.Reason != ReasonCopy }
	return slices.ContainsFunc(t.others, has) || slices.ContainsFunc(t.agents, func(a string) bool {
		r, known := t.known[a]
		return known && has(r)
	})
}

// owes is whether somebody waits for an answer to it. Nobody reads what a system or a site is
// sent.
func (t *arriving) owes() bool { return !t.a.Writer.Who.Program() }

// size is what the file of the email takes, which is one for all agents that get a copy.
func (t *arriving) size() int64 { return t.a.Size + t.a.Printed().Size }

// accept takes the email for the agent of r, or holds it, and gives the other agents a
// copy. It takes a place for the answer, which nobody else can then use up.
func (t *arriving) accept(r Row, to email.State) (email.Standing, error) {
	room, err := t.room(r.Agent, r.Word)
	if err != nil {
		return email.Standing{}, err
	}
	if room.May != email.MayYes || t.a.Gone {
		return t.leave(r, room)
	}
	// A COLLEAGUE IS SEEN TO WRITE TO THE FIRST AGENT, and to no other one (internal/email/door). So
	// their email wakes nobody else, not even where it was refused for the first one.
	copied := t.answered() || t.a.Writer.Who == email.WhoPerson && r.Agent != t.agents[0]
	if !copied || t.asked() {
		if err := t.count(&r); err != nil {
			return email.Standing{}, err
		}
	}
	rows := t.each(r)
	// Each row has its part of the file, so that all of them take what the file does and one
	// that is deleted gives its part back. Rounded up, a file is never counted short.
	part := (t.size() + int64(len(rows)) - 1) / int64(len(rows))
	for _, c := range rows {
		state := to
		if copied && to == email.StateAccepted {
			state, c.Reason = email.StateClosed, ReasonCopy
		}
		if err := t.keep(&c, part, state, copied); err != nil {
			return email.Standing{}, err
		}
		copied, t.known[c.Keys.Agent] = true, c
	}
	return t.stands(), nil
}

// keep puts a row with its part of the file into the book: one that its agent will be woken
// with, one that is held, or a copy.
func (t *arriving) keep(r *Row, part int64, to email.State, copied bool) error {
	if err := t.file(r, part); err != nil {
		return err
	}
	r.Thread = t.threadOf(*r)
	if t.a.MessageID != "" && to != email.StateHeld { // where nobody goes on, since no agent is shown it
		r.Keys.Message = t.messageKey(t.a.Writer, t.a.MessageID)
	}
	if copied {
		return t.step(r, to)
	}
	// Nobody answers a copy, so only this one says what an answer has to name.
	r.MessageID, r.Refers = t.a.MessageID, thread(t.a.Refers)
	if to == email.StateHeld {
		if err := t.step(r, to); err != nil || !t.owes() {
			return err
		}
		return t.sentence(*r)
	}
	r.Due = t.l.Now
	if t.a.Writer.Who == email.WhoSite {
		r.Due = t.l.Now.Add(TakenWithin)
	}
	if t.owes() {
		r.AnswerBy = t.l.Now.Add(AnswerWithin)
	}
	return t.step(r, to)
}

// threadOf is the thread that r goes on in: that of the last email it names which its agent has, or a
// new one. A stray is always a thread of its own (the package doc).
func (t *arriving) threadOf(r Row) uuid.UUID {
	if r.Stray {
		return r.ID
	}
	for _, n := range t.named {
		if n.Keys.Agent == r.Keys.Agent && !n.Stray {
			return n.Thread
		}
	}
	return r.ID
}

// hold keeps an email of a listed system or site that a rule stopped. IT IS KEPT WHOLE, as what
// the check stops is: nobody there reads a no and sends it again, so the company has to be able to
// open it. No model was asked and nobody waits for an answer, so it needs its space and its part
// of the writer's day, and no budget counts it.
func (t *arriving) hold(r Row) (email.Standing, error) {
	r.Reason, r.Keys.Word = t.a.Rule, ""
	store, err := t.toStore(t.size(), t.its())
	if err != nil {
		return email.Standing{}, err
	}
	day, err := t.perDay()
	if err != nil {
		return email.Standing{}, err
	}
	if room := worst(store, day); room.May != email.MayYes || t.a.Gone {
		return t.leave(r, room)
	}
	if err := t.keep(&r, t.size(), email.StateHeld, false); err != nil {
		return email.Standing{}, err
	}
	t.known[r.Agent] = r
	return t.stands(), nil
}

// thread is what is kept of the ids of a thread: the first one, which began it, and the
// last ones, as many as go on one line of an answer.
func thread(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	from, room := len(ids), maxRefers-len(ids[0])
	for from > 1 && room >= len(ids[from-1])+len(" <>") {
		from--
		room -= len(ids[from]) + len(" <>")
	}
	return append([]string{ids[0]}, ids[from:]...)
}

// tooEarly has whoever brings a notice bring it again.
var tooEarly = email.Standing{Room: later(LimitLeaving, time.Time{})}

// early is whether a notice came before the word that its email was taken: some mail servers
// send one back within the second. What became of it is not in the book yet, and would be
// written over what the notice says.
func (t *arriving) early() bool {
	return t.a.Kind == email.KindReturned && slices.ContainsFunc(t.agents, func(agent string) bool {
		r := t.about[agent]
		return r.State == email.StateWaiting && r.Leaving
	})
}

// cameBack takes back one copy of the email of ours that a mail server took and then sent back: the one that
// a server said it took, or else one that nobody heard of again. Where no other may have arrived the email did
// not, and its agent is told. IT IS THEIR SERVER'S NO, ONLY LATER, so an email that waits for its next try since
// nobody answered the first copy is tried no more. The notice is kept as a line. A FORGED ONE ENDS NO OTHER EMAIL
// than the one at whose return address it comes, and none of which no copy has left.
func (t *arriving) cameBack() (email.Standing, error) {
	for _, agent := range t.agents {
		r := t.about[agent]
		has, err := t.theyHave(r)
		if err != nil {
			return email.Standing{}, err
		}
		if has || r.Copies == 0 {
			continue
		}
		if r.Reason = t.why(r); r.Reason == ReasonGone {
			t.block = append(t.block, Block{Address: r.Keys.Address, Why: ReasonGone})
		}
		r.Copies--
		if to := r.orUnsure(email.StateUndelivered); to != r.State {
			err = t.over(&r, to)
		} else { // Its agent is told once that nobody can tell, and that is still so.
			err = t.step(&r, to)
		}
		if err != nil {
			return email.Standing{}, err
		}
	}
	return t.line(email.StateClosed, "")
}

// why is the reason that a notice says for r. NO ADDRESS IS GIVEN UP FOR WHAT IS SAID OF
// ANOTHER ONE, to which it may lead: that one can be put right. A word of a newer build's is
// none that this one knows.
func (t *arriving) why(r Row) string {
	n := t.a.Notice
	if !n.Why.Valid() || n.Why == mailtext.NoSuchAddress && n.To.Key() != r.Party.Address.Key() {
		return ReasonUnsaid
	}
	return string(n.Why)
}

// line keeps an email that no model has read: one that a rule refused, an automatic reply,
// or a notice that an email of ours did not arrive. The last two are kept without a word of
// theirs, so nobody can be shown one. A LINE IS A ROW OF ITS OWN, beside what a model has said
// about the same email before, which nobody makes the book forget by bringing it another way.
// After too many in a day nothing is kept: whoever brought it hears the same. But a notice that took back a copy
// always is, or it would take back another one when it is brought once more.
func (t *arriving) line(to email.State, reason string) (email.Standing, error) {
	for _, agent := range t.agents {
		if _, known := t.known[agent]; known {
			continue
		}
		if agent == "" { // it has gone, so a line would be nobody's
			t.known[agent] = Row{Message: email.Message{State: to, Reason: reason}}
			continue
		}
		r := t.of(agent)
		r.Reason = reason
		r.Keys.Word, r.Keys.Writer, r.Keys.Domain, r.Once = "", "", "", ""
		if t.a.Kind != email.KindMail {
			r = t.note(r)
		}
		kept, err := t.lined()
		if err != nil {
			return email.Standing{}, err
		}
		if _, tookBack := t.from[t.about[agent].ID]; kept || tookBack {
			if err := t.step(&r, to); err != nil {
				return email.Standing{}, err
			}
		}
		r.State = to
		t.known[agent] = r
	}
	return t.stands(), nil
}

// note is the row of an automatic reply or of a notice: its kind, its time and its thread.
func (t *arriving) note(r Row) Row {
	n := Row{Message: email.Message{ID: r.ID, Thread: t.threadOf(r), Agent: r.Agent, Kind: r.Kind, At: r.At,
		Party: email.Party{Who: t.a.Writer.Who}}, Keys: Keys{Agent: r.Keys.Agent, Same: r.Keys.Same}}
	if about, ok := t.about[r.Agent]; ok {
		n.Thread = about.Thread
	}
	return n
}

// lined counts a row that no model has read, and is whether there is room for it.
func (t *arriving) lined() (bool, error) {
	lines, err := t.tally(counter{coord.OrgScope, CounterLines})
	if err != nil || len(lines.Refusing(1, aDay(maxLines))) > 0 {
		return false, err
	}
	return true, t.add(CounterLines, company, whole)
}

// ---- limits ---- //

// room is whether the email may be taken for an agent, and asked about first where there is
// no word yet. A CHECK IS NEVER FREE: one that has to be asked about needs room in the budgets
// and in its writer's day also where it is a copy, which counts for nothing once it has its
// word. One that will be refused takes nothing but its part of the day.
func (t *arriving) room(agent string, word email.Word) (email.Room, error) {
	if stops(word) && !t.neverRefused() {
		return t.perDay()
	}
	judges := []func() (email.Room, error){
		func() (email.Room, error) { return t.toStore(t.size(), t.its()) },
	}
	copied := t.answered()
	if word == "" {
		judges = append(judges, t.shutOut)
	}
	if word == "" || !copied {
		judges = append(judges, func() (email.Room, error) { return t.received(agent) })
	}
	if !copied && t.owes() {
		judges = append(judges, func() (email.Room, error) { return t.toSend(agent, t.its()) },
			func() (email.Room, error) { return t.inThread(agent) })
	}
	rooms := make([]email.Room, len(judges))
	for i, judge := range judges {
		var err error
		if rooms[i], err = judge(); err != nil {
			return email.Room{}, err
		}
	}
	return worst(rooms...), nil
}

// inThread is whether the thread that the email joins has room for one more answer.
func (t *arriving) inThread(agent string) (email.Room, error) {
	r := t.of(agent)
	thread := t.threadOf(r)
	if thread == r.ID {
		return roomy, nil
	}
	return t.threadRoom(thread, t.a.Writer.Who, promised)
}

// strays stands in the place of a domain for every stray, and is none, since it has no dot. WHO WROTE
// ONE SAYS NOTHING OF WHO BROUGHT IT, so they count together whatever domains they name, known ones too.
const strays = "strays"

// perDay is whether the day of the writer has room for this email, and that of all outsiders like him
// at his domain. AN EMAIL IS ONE OF THE DAY on which a model was asked about it, and of the day on
// which it was taken or refused, so a day that is full stays full however often one is brought.
// Asked about under two names it is two.
//
// HIS OWN DAY COUNTS NOTHING THAT IS LESS SURE TO BE HIS ([arriving.speaks]), so copies that somebody sends
// on use up nothing of it. HIS DOMAIN'S IS ONE DAY HOWEVER ITS EMAILS ARE PROVEN: what is less sure has a
// part of it alone, together with all that is no surer ([sureQuarters]).
func (t *arriving) perDay() (email.Room, error) {
	midnight, most, isOutsider := t.l.Windows[0], fromKnown, t.a.Writer.Who == email.WhoOutsider
	if isOutsider {
		most = fromOutsider
	}
	full := func(rows []Row, most int64, counts func(r Row) bool) bool {
		others := map[string]bool{}
		for _, r := range rows {
			if !r.Out && r.Once != t.once && counts(r) && t.l.isOfToday(r) {
				others[r.Once] = true
			}
		}
		return int64(len(others)) >= most
	}
	his, err := t.pick(Pick{Column: ColumnWriter, Key: t.key(ColumnWriter, writer(t.a.Writer)), Since: midnight.Start})
	if err != nil {
		return email.Room{}, err
	}
	if full(his, int64(most), t.speaks) {
		return later(LimitWriter, midnight.End), nil
	}
	if t.a.Stray { // whose day has no parts, since whoever sends one on chooses whose it is
		var all []Row
		all, err = t.pick(Pick{Column: ColumnDomain, Key: t.key(ColumnDomain, strays), Since: midnight.Start})
		if err != nil || !full(all, fromUnknownDomain, func(Row) bool { return true }) {
			return roomy, err
		}
		return later(LimitDomain, midnight.End), nil
	}
	domain, together := t.domain()
	if !isOutsider || !together {
		return roomy, nil
	}
	most = fromUnknownDomain
	if !t.isNew {
		var capped bool
		if most, capped, err = t.fromDomain(); err != nil || !capped {
			return roomy, err
		}
	}
	theirs, err := t.pick(Pick{Column: ColumnDomain, Key: t.key(ColumnDomain, domain), Since: midnight.Start,
		Whos: []email.Who{email.WhoOutsider}})
	if err != nil {
		return email.Room{}, err
	}
	// The new ones and those who were answered count apart, or ten new addresses would use up the day
	// of everybody there whom an agent works with.
	theirs = slices.DeleteFunc(theirs, func(r Row) bool { return r.New != t.isNew })
	for sure := howSure(t.a.SPF, t.a.Own); sure <= himself; sure++ {
		if full(theirs, partOf(int64(most), sureQuarters[sure], 4), func(r Row) bool { return howSure(r.SPF, r.Own) <= sure }) {
			return later(LimitDomain, midnight.End), nil
		}
	}
	return roomy, nil
}

// stoppedStates are those in which an email may be that the check stopped.
var stoppedStates = []email.State{email.StateChecked, email.StateRefused, email.StateHeld}

func stops(w email.Word) bool { return w == email.WordSpam || w == email.WordAttack }

// sureness is how sure an email is to come from its writer himself, the higher the surer. A signature
// holds on every copy that anybody sends on, and SPF where a server of his domain's sends it on. That is a
// step of its own, since what a help desk or a shop sends under another return address is never surer.
type sureness int

const (
	signed  sureness = iota // by a signature alone
	listed                  // by a server that his domain lists
	himself                 // as his own come ([email.Arrival.Own])
)

func howSure(spf, own bool) sureness {
	switch {
	case own:
		return himself
	case spf:
		return listed
	}
	return signed
}

// speaks is whether r counts against the writer of this email, for his own day and for shutting him out.
// WHAT SOMEBODY CAN HAVE SENT ON SAYS NOTHING AGAINST WHAT IS SURER TO COME FROM HIM, or whoever has three
// bad ones, such as automatic answers that quote him, would shut out everybody there. Against what is no
// surer everything counts but a stray, which its writer may have written to anybody.
func (t *arriving) speaks(r Row) bool {
	return (t.a.Stray || !r.Stray) && howSure(r.SPF, r.Own) >= howSure(t.a.SPF, t.a.Own)
}

// stop notes on an email that the check stopped whom it may shut out, as the last of too many different ones:
// everybody new at its writer's domain where he pays for it ([arriving.paysForDomain]), or him alone. THE NOTE IS
// ONLY THE SIGN TO COUNT AGAIN for whoever comes next ([arriving.shutOut]). So it doesn't ask whom each of them
// speaks against, or their order would decide. A stray shuts nobody else out. Nobody of the company's own and no
// listed system is ever shut out.
func (t *arriving) stop(r *Row) error {
	if r.Shuts != ShutsNobody || t.a.Writer.Who != email.WhoOutsider {
		return nil
	}
	isLast := func(p Pick) (bool, error) {
		p.Since, p.States = t.l.Now.Add(-stoppedWithin), stoppedStates
		rows, err := t.pick(p)
		if err != nil {
			return false, err
		}
		return different(append(rows, *r), func(o Row) bool { return t.l.fresh(o.Asked, stoppedWithin) }) >= stoppedEmails, nil
	}
	pays, err := t.paysForDomain()
	if err != nil {
		return err
	}
	if pays && !t.a.Stray {
		if pays, err = isLast(Pick{Column: ColumnDomain, Key: r.Keys.Domain}); err != nil {
			return err
		}
		if pays {
			r.Shuts = ShutsDomain
			return nil
		}
	}
	his, err := isLast(Pick{Column: ColumnWriter, Key: r.Keys.Writer})
	if his {
		r.Shuts = ShutsWriter
	}
	return err
}

// different is how many different emails of rows the check stopped, of those that counts names. THEY ARE AS
// MANY AS THE MODELS WERE ASKED ABOUT: the same words sent three times were judged once.
func different(rows []Row, counts func(r Row) bool) int {
	asked := map[string]bool{}
	for _, r := range rows {
		if stops(r.Word) && counts(r) {
			asked[asking(r.Keys.Word).itself()] = true
		}
	}
	return len(asked)
}

// shutOut is a no where the writer is shut out: three different emails that speak against this very one were
// stopped within 30 days, the last of them in the seven until now. They are his own, or those of all new ones at
// his domain if he pays for it now. So whoever was answered since, or has a domain that is known by now, is
// heard, and what copies brought about never holds against what he is seen to send ([arriving.speaks]). Not for
// an email to postmaster: a domain has to take those (RFC 5321 section 4.5.1), and nobody can say there that he
// was shut out by mistake if that is shut too.
func (t *arriving) shutOut() (email.Room, error) {
	if t.a.Postmaster {
		return roomy, nil
	}
	his, err := t.shutBy(Pick{Column: ColumnWriter, Key: t.key(ColumnWriter, writer(t.a.Writer))},
		func(r Row) bool { return r.Shuts != ShutsNobody }, t.speaks)
	domain, together := t.domain()
	if err != nil || !t.isNew || !together {
		return his, err
	}
	theirs, err := t.shutBy(Pick{Column: ColumnDomain, Key: t.key(ColumnDomain, domain)},
		func(r Row) bool { return r.Shuts == ShutsDomain }, func(r Row) bool {
			return r.New && t.speaks(r) // whoever had been answered when he wrote it pays for it alone
		})
	if err != nil {
		return email.Room{}, err
	}
	if theirs.May == email.MayYes { // as a rule, and whether he pays is looked for in all that the domain ever sent
		return his, nil
	}
	pays, err := t.paysForDomain()
	if err != nil {
		return email.Room{}, err
	}
	if !pays {
		return his, nil
	}
	return worst(his, theirs), nil
}

// shutBy is a no for as long as three different emails shut somebody out, of those that p asks for and counts
// names. It counts them only where one of the last seven days has the note, which is seldom.
func (t *arriving) shutBy(p Pick, noted, counts func(r Row) bool) (email.Room, error) {
	p.States, p.Since = stoppedStates, t.l.Now.Add(-ShutOutFor)
	rows, err := t.pick(p)
	if err != nil {
		return email.Room{}, err
	}
	if !slices.ContainsFunc(rows, noted) {
		return roomy, nil
	}
	p.Since = t.l.Now.Add(-StoppedKept)
	if rows, err = t.pick(p); err != nil {
		return email.Room{}, err
	}
	rows = slices.DeleteFunc(rows, func(r Row) bool { return !stops(r.Word) || !counts(r) })
	slices.SortFunc(rows, func(a, b Row) int { return b.Asked.Compare(a.Asked) }) // the last one first
	for i, last := range rows {
		within := func(r Row) bool { return r.Asked.After(last.Asked.Add(-stoppedWithin)) }
		if t.l.fresh(last.Asked, ShutOutFor) && different(rows[i:], within) >= stoppedEmails {
			return email.Room{May: email.MayNo, Limit: LimitShutOut, Until: last.Asked.Add(ShutOutFor)}, nil
		}
	}
	return roomy, nil
}
