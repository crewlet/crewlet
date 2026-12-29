package door

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math"
	"os"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/panics"
)

// errClock is that the time for an answer is over.
var errClock = errors.New("it took longer than there is time for")

// isLeft is whether nobody waits for an answer any more: the sender left, or the talk was
// told to end.
func isLeft(ctx context.Context) bool {
	return ctx.Err() != nil && !errors.Is(context.Cause(ctx), errClock)
}

// failed is the outcome o, where a part of the engine gave no answer. The line about it
// comes at most once a minute for each outcome, since a stranger says how often that is.
func (d *Door) failed(ctx context.Context, o Outcome, err error) verdict {
	if isLeft(ctx) {
		return verdict{Outcome: Unfinished}
	}
	if d.lines.Take(string(o), "", 1) == nil {
		log.WarnContext(ctx, "email_put_off", "outcome", string(o), "error", err)
	}
	return verdict{Outcome: o}
}

// unread is the outcome where a process could not come to an end with an email.
func (d *Door) unread(ctx context.Context, err error) verdict {
	if d.asks.Broken(err) {
		return verdict{Outcome: Broken}
	}
	return d.failed(ctx, LaterServer, err)
}

// read has an email read, and puts into a what the book knows it by, also where it is refused.
// The verdict is why nobody can read it.
func (t *Talk) read(ctx context.Context, file *os.File, a *email.Arrival) (mailread.Message, verdict) {
	m, err := t.door.asks.Mail.Read(ctx, file)
	var v verdict
	switch {
	case err != nil:
		v = t.door.unread(ctx, err)
	case m.Broken == mailread.BrokenTooLong:
		v = verdict{Outcome: TooLong}
	case m.Broken != "":
		v = verdict{Outcome: Broken}
	}
	if v.isNo() { // so that only its bytes tell it from the next one
		sum := sha256.New()
		if _, err = io.Copy(sum, io.NewSectionReader(file, 0, math.MaxInt64)); err != nil {
			v = t.door.failed(ctx, LaterServer, err)
		}
		a.Digest = [32]byte(sum.Sum(nil))
	}
	t.to = inOrder(t.to, m.Header)
	for _, r := range t.to {
		a.To = append(a.To, r.target)
	}
	a.MessageID, a.Date, a.Refers, a.Subject, a.Copy = m.Header.MessageID, m.Header.Date, refers(m.Header), m.Header.Subject, m.Text
	ofItsDay(a)
	return m, v
}

// ofItsDay has an email without an ID and a date be one of the day on which it comes. Some devices
// write neither, and the same words each day: whoever should hear of them again would hear of the
// first one alone.
func ofItsDay(a *email.Arrival) {
	if a.MessageID == "" && a.Date.IsZero() {
		a.Date = time.Now().UTC().Truncate(24 * time.Hour)
	}
}

// refuse is v, and keeps a line of the email where v is a no. The no is the rule's, and
// stands whether or not that line could be kept. A listed system or site hears none, since
// nobody reads it there: the book holds its email instead, all of it, and the company is told.
func (d *Door) refuse(ctx context.Context, a email.Arrival, v verdict) verdict {
	if !v.isNo() {
		return v
	}
	a.Rule = string(v.Outcome)
	if a.Writer.Who.Program() {
		return d.take(ctx, a, Accepted)
	}
	d.enter(ctx, a, saveTime)
	return v
}

// enter puts an email into the book, which may take so long at most, whether or not anybody
// still waits. It says how the email stands there now, or that it does not.
func (d *Door) enter(ctx context.Context, a email.Arrival, most time.Duration) (email.Standing, verdict) {
	saving, stop := context.WithTimeout(context.WithoutCancel(ctx), most)
	defer stop()
	standing, err := d.asks.Book.Take(saving, a)
	if err != nil {
		return email.Standing{}, d.failed(ctx, LaterBook, err)
	}
	return standing, verdict{}
}

// arriving is a text on its way in. It keeps how that ended, and when.
type arriving struct {
	io.Reader
	talk *Talk  // which waits for its client at each piece, as between two commands
	over func() // called when it has ended
	end  error  // [io.EOF] where nothing is missing
	at   time.Time
}

func (a *arriving) Read(into []byte) (int, error) {
	a.talk.place.waits(a.talk.HangUp)
	count, err := a.Reader.Read(into)
	a.talk.place.speaks()
	if err != nil && a.end == nil {
		a.end, a.at = err, time.Now()
		a.over()
	}
	return count, err
}

// message is what becomes of the text.
func (t *Talk) message(ctx context.Context, text io.Reader) verdict {
	d := t.door
	// THE CLOCK BEGINS BEHIND THE LAST BYTE, or whoever sends one a second has it run out. It
	// runs too while the file that the text went into is still not done.
	const asking = clockTime - saveTime
	keeping, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	coming := &arriving{Reader: text, talk: t, over: func() { time.AfterFunc(asking, func() { stop(errClock) }) }}
	file, err := d.asks.Mail.Keep(keeping, t.client, coming)
	if err == nil {
		defer func() { _ = file.Close() }()
	}
	switch {
	case coming.end != nil && coming.end != io.EOF: //nolint:errorlint // an error with one in it is no end (smtptalk.Door)
		t.cutShort(ctx)
		return verdict{Outcome: Unfinished}
	case err == nil && (coming.end == nil || len(t.to) == 0):
		err = errors.New("a message came that has no end, or no recipient")
	}
	if err != nil {
		return d.failed(ctx, LaterServer, err)
	}
	ctx, done := context.WithDeadlineCause(ctx, coming.at.Add(asking), errClock)
	defer done()

	// The place begins there too, or slow texts would hold all of them.
	place, _ := d.places.enter(t.network)
	if place == nil {
		return verdict{Outcome: LaterPlace}
	}
	defer place.leave()
	defer place.pay()
	if t.isNotice() {
		return t.notice(ctx, file)
	}
	return t.letter(ctx, file, place)
}

// cutShort leaves a line about a text to a private address that ended before it was whole, once a
// minute for each. SMTP refuses some for good by itself, which nobody at a system or a site reads,
// and which of them it was only the other side is told ([smtptalk.Door]).
func (t *Talk) cutShort(ctx context.Context) {
	if len(t.to) == 0 || !t.to[0].target.Private() {
		return
	}
	to := t.to[0].target
	if t.door.lines.Take("cut short "+to.Agent+" "+to.System+" "+to.Site, "", 1) == nil {
		log.WarnContext(ctx, "email_cut_short", "system", to.System, "site", to.Site, "agent", to.Agent,
			"detail", "it is not in the book. Where the connection broke it is brought again. One that is too large, that begins "+
				"with a space or a tab, or that has a bare CR, a bare LF or a NUL in it was refused for good")
	}
}

// notice is what becomes of a message to a return address: the notice that an email of the
// company's did not arrive, or an automatic reply, which a report is too that it is still tried.
// NOBODY HAS TO PROVE WHO WROTE IT, since many a notice comes without a proof, and only who got
// that email knows the address. None of its words goes any further.
func (t *Talk) notice(ctx context.Context, file *os.File) verdict {
	d := t.door
	a := email.Arrival{Case: email.Case{Writer: email.Party{Who: email.WhoOutsider}}, Kind: email.KindAutomatic}
	m, v := t.read(ctx, file, &a)
	if v.stands() {
		return d.refuse(ctx, a, v)
	}
	a.Subject, a.Refers = "", nil // its thread is that of the email whose address it is
	if m.Notice == nil {
		return d.take(ctx, a, Automatic)
	}
	a.Kind, a.Notice = email.KindReturned, email.Notice(*m.Notice)
	return d.take(ctx, a, Returned)
}

// letter is what becomes of a message to agents. The package doc has the order of its
// questions, and why it is that one.
func (t *Talk) letter(ctx context.Context, file *os.File, place *place) verdict {
	d, to := t.door, t.to[0].target
	a := email.Arrival{
		Case: email.Case{Writer: email.Party{Who: email.WhoOutsider}, Postmaster: to.Postmaster}, Kind: email.KindMail,
	}

	// What it says, which nobody has to be asked about, so that the book's line has a subject
	// also where it is refused for its writer.
	m, unread := t.read(ctx, file, &a)
	if unread.stands() && !unread.isNo() {
		return unread
	}

	// Who wrote it?
	proof, err := d.asks.Mail.Prove(ctx, mailproof.Envelope{Client: t.client, Helo: t.helo, From: t.from}, file)
	if err != nil {
		v := d.unread(ctx, err)
		if v.isNo() && to.Private() { // nobody can prove that the one who may write there did
			return verdict{Outcome: Dropped}
		}
		return d.refuse(ctx, a, v)
	}
	a.Writer.Address, a.Writer.Name = proof.Writer, proof.Name
	a.SPF = proof.SPF.Proves() == mailproof.Yes
	own, err := d.asks.Company.Own(ctx)
	if err != nil {
		return d.failed(ctx, LaterDirectory, err)
	}
	// A private address is one writer's alone, whom the company knows by the proof.
	if o := writer(proof, t.domain, own); o != "" && !to.Private() {
		// The agents' own domain lists this very server, so SPF shows nobody there who came from
		// outside ([email.Message.SPF]).
		a.SPF = a.SPF && o != FromHere
		return d.refuse(ctx, a, verdict{Outcome: o})
	}
	sent := doubt(proof, t.from, t.to[0].address, m.Header)
	a.Own = a.SPF && sent == ""
	if a.Writer, err = d.asks.Company.Writer(ctx, to, proof, sent); err != nil {
		return d.failed(ctx, LaterDirectory, err)
	}
	fromOwn := isFromOwn(proof, a.Writer)
	isProgram := a.Writer.Who.Program() // which nobody lists but for its notices
	if to.Private() && !isProgram {
		return verdict{Outcome: Dropped}
	}
	// One of the company's people was seen to send theirs here, and nobody answers a program.
	if a.Writer.Who == email.WhoOutsider {
		switch sentHere(proof, t.from, own, m.Header) {
		case mailproof.Yes:
		case mailproof.No:
			a.Stray, a.Postmaster = true, false // nothing shows that he wrote to them either
		default:
			return verdict{Outcome: LaterDNS}
		}
	}
	// Before the rules are asked, since the book keeps what they stop of a program too.
	if a.Original, a.Size, err = whole(file); err != nil {
		return d.failed(ctx, LaterServer, err)
	}

	// Is it one that somebody wrote to be read?
	if unread.stands() {
		return d.refuse(ctx, a, unread)
	}
	if o := files(m.Files); o != "" {
		return d.refuse(ctx, a, verdict{Outcome: o})
	}
	if !isProgram && isAutomatic(m.Header, t.from) {
		// No check reads its words, so nobody else does.
		a.Kind, a.Subject, a.Writer.Name, a.Original, a.Size = email.KindAutomatic, "", "", nil, 0
		return d.take(ctx, a, Automatic)
	}
	a.Facts = facts(proof, fromOwn, t.helo, m, own, isProgram)
	// Whoever sends a signed email on could give it another ID or date each time, where it is not
	// signed, and it would be a new email each time. So it is not known by that. An answer still
	// names the ID, as the last of those that it goes on from.
	if !fromOwn {
		if a.MessageID != "" && slices.Contains(proof.Unproven, mailproof.LineMessageID) {
			a.Refers, a.MessageID = append(a.Refers, a.MessageID), ""
		}
		if slices.Contains(proof.Unproven, mailproof.LineDate) {
			a.Date = time.Time{}
		}
	}
	ofItsDay(&a)
	if !place.turn(ctx, topicOf(a)) {
		return tooLate(ctx)
	}

	// What does the book say of it?
	if a.With, err = d.asks.Checks.Ready(ctx); err != nil {
		return d.failed(ctx, LaterChecks, err)
	}
	standing, err := d.asks.Book.Look(ctx, a)
	if err != nil {
		return d.failed(ctx, LaterBook, err)
	}
	if standing.State != "" && standing.State != email.StateChecked {
		return cameTo(standing, Again, isProgram)
	}
	if room := standing.Room; room.May == email.MayNo && room.Limit == book.LimitShutOut {
		return d.refuse(ctx, a, verdict{Outcome: ShutOut, until: room.Until})
	}
	if !isProgram && !standing.Ours && isBulk(m.Header) {
		return d.refuse(ctx, a, verdict{Outcome: Bulk})
	}
	if v := roomFor(standing, isProgram); v.stands() {
		return v
	}

	// What do the models say?
	a.New, a.Joins, a.Word = standing.New, standing.Joins, standing.Word
	if a.Word == "" {
		if standing.Rest.After(time.Now()) {
			return verdict{Outcome: LaterWord}
		}
		if a.New && place.isLast() {
			return verdict{Outcome: LaterPlace}
		}
		if a.Word, a.Looks = d.ask(ctx, a, place); a.Word == "" {
			return tooLate(ctx)
		}
	}
	v := d.take(ctx, a, Accepted)
	// NOT WHOMEVER AN AGENT HAS ANSWERED, since anybody can bring that about, from as many networks as he
	// has. And only where the writer's own server came: anybody can send on what one of these wrote.
	if v.Outcome == Accepted && a.Writer.Who != email.WhoOutsider && fromOwn {
		d.know(t.network)
	}
	return v
}

// whole is all of a file from its first byte, wherever it was read to.
func whole(file *os.File) (io.Reader, int64, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	return io.NewSectionReader(file, 0, info.Size()), info.Size(), nil
}

// roomFor is why there is no room for an email, or nothing where there is. A program hears
// "later" however long that lasts: nobody reads a no there, and some never write again after one.
func roomFor(s email.Standing, isProgram bool) verdict {
	switch {
	case s.Room.May == email.MayYes:
		return verdict{}
	case s.Room.May == email.MayNo && !isProgram:
		return verdict{Outcome: NoRoom, until: s.Room.Until}
	case s.Room.Limit == book.LimitWord:
		return verdict{Outcome: LaterWord}
	case s.Room.Limit == book.LimitLeaving:
		return verdict{Outcome: LaterBook}
	}
	return verdict{Outcome: LaterRoom}
}

// take has an email taken, where its sender hears the outcome as. If email was turned off
// meanwhile, or the sender has left, the book keeps the word alone, for when the email is
// brought again.
func (d *Door) take(ctx context.Context, a email.Arrival, as Outcome) verdict {
	closed := d.stillOpen(ctx)
	a.Gone = closed.stands() || ctx.Err() != nil
	end, _ := ctx.Deadline()
	standing, failed := d.enter(ctx, a, max(0, time.Until(end))+saveTime)
	switch {
	case closed.stands():
		return closed
	case a.Gone:
		return tooLate(ctx)
	case failed.stands():
		return failed
	}
	return cameTo(standing, as, a.Writer.Who.Program())
}

// tooLate is the outcome where there is no word for whoever waits for it, or nobody waits.
func tooLate(ctx context.Context) verdict {
	if isLeft(ctx) {
		return verdict{Outcome: Unfinished}
	}
	return verdict{Outcome: LaterWord}
}

// cameTo is what the sender of an email hears that stands so in the book. ONLY THESE STATES
// ARE A YES, which is counted as the outcome as.
func cameTo(s email.Standing, as Outcome, isProgram bool) verdict {
	switch s.State {
	case email.StateHeld:
		if as == Accepted {
			as = Held
		}
		return verdict{Outcome: as}
	case email.StateAccepted, email.StateHanded, email.StateAnswered, email.StateClosed:
		return verdict{Outcome: as}
	case email.StateRefused: // by the check, since no rule speaks for what a model is asked about
		return verdict{Outcome: Stopped, ref: email.Ref(s.ID)}
	}
	if v := roomFor(s, isProgram); v.stands() {
		return v
	}
	return verdict{Outcome: LaterWord}
}

// ask has both models asked about an email, unless that is under way, and waits for their
// word. Where it can wait no longer the check goes on without it, and keeps the place that
// the email has.
func (d *Door) ask(ctx context.Context, a email.Arrival, place *place) (email.Word, []email.Look) {
	_, print := book.Prints(a)
	place.hold()
	k, began := d.checks.join(ctx, print, func(ctx context.Context, k *check) {
		defer place.leave()
		d.check(ctx, print, k, a)
	})
	if place.asked = began; !began {
		place.leave()
	}
	if k == nil {
		return "", nil
	}
	return d.checks.wait(ctx, k, wordTime)
}

// check gets the word about an email for all who wait for it. It is what puts it into the
// book where nobody waits any more, and where there is none: the book counts how often.
func (d *Door) check(ctx context.Context, print [32]byte, k *check, a email.Arrival) {
	defer func() { d.reportPanic(panics.RecoveredBeforeAuthentication(panics.ScopeEmail, recover())) }()
	a.Word, a.Looks = d.look(ctx, a.Case)
	left := d.checks.end(print, k, a.Word, a.Looks)
	if a.Word != "" && !left || ctx.Err() != nil { // one that Close ended says nothing of the models
		return
	}
	a.Gone = true
	d.enter(ctx, a, saveTime)
}

// look has the models asked. THERE IS NO WORD after an error, a fault or a word that is
// none of the three, whatever else came.
func (d *Door) look(ctx context.Context, c email.Case) (word email.Word, looks []email.Look) {
	defer func() {
		if p := panics.RecoveredBeforeAuthentication(panics.ScopeEmail, recover()); p != nil {
			d.reportPanic(p)
			word, looks = "", nil
		}
	}()
	asking, stop := context.WithTimeout(ctx, checkTime)
	defer stop()
	word, looks, err := d.asks.Checks.In(asking, c)
	if err != nil {
		d.failed(ctx, LaterWord, err)
		return "", looks
	}
	if !slices.Contains(email.WordsIn, word) {
		return "", looks
	}
	return word, looks
}
