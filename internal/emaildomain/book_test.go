package emaildomain_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// monday is every harness's clock.
var monday = time.Date(2031, 4, 7, 9, 0, 0, 0, time.UTC)

// limitsAt are limits nothing here runs into, at an instant of the log's clock.
func limitsAt(now time.Time) book.Limits {
	l := book.Limits{Now: now, Domain: "agents.example.com", Space: 1 << 30,
		Agent:  func(string) (received, sent coord.Caps) { return nil, nil },
		Agents: func() []string { return []string{"maya"} }}
	for i, p := range period.Periods {
		l.Windows[i] = period.At(p, now, time.UTC)
	}
	return l
}

func atMonday() book.Limits { return limitsAt(monday) }

// open is one node over a log of its own.
func open(t testing.TB) (*node, *memFiles) {
	t.Helper()
	files := &memFiles{}
	return newNode(t, broker(t), "node-a", files, atMonday), files
}

// pair is two nodes over one log, as two mail servers of one company.
func pair(t testing.TB) (a, b *node) {
	t.Helper()
	q, files := broker(t), &memFiles{}
	return newNode(t, q, "node-a", files, atMonday), newNode(t, q, "node-b", files, atMonday)
}

func address(t testing.TB, text string) mailtext.Address {
	t.Helper()
	a, err := mailtext.ParseAddress(text)
	if err != nil {
		t.Fatalf("ParseAddress(%q): %v", text, err)
	}
	return a
}

// words that must stand nowhere in the clear.
var (
	theirAddress = "jane.doe@customer.example"
	theirWords   = []string{theirAddress, "jane.doe", "customer.example", "Jane Doe", "Invoice 4711", "msg-1@customer",
		"msg-0@customer", "maya+k7f3@agents"}
)

// letter is an email that came in, with something in every field a book's row has.
func letter(t testing.TB, key func(string) string) book.Row {
	id := uuid.New()
	return book.Row{
		Message: email.Message{ID: id, Thread: id, Answers: uuid.New(), Agent: "maya", Reason: "fine", Kind: email.KindMail,
			State: email.StateAccepted, Party: email.Party{Who: email.WhoOutsider, Address: address(t, theirAddress),
				Name: "Jane Doe", Seat: "jane", Proof: "SPF for customer.example", Doubt: email.DoubtReturn},
			For:     &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "dana", Grants: &[]iam.Grant{iam.GrantWorklet}},
			Return:  address(t, "maya+k7f3@agents.example.com"),
			Subject: "Invoice 4711", MessageID: "msg-1@customer.example", Refers: []string{"msg-0@customer.example"},
			ForAccount: "dana's account", SPF: true, Stray: true, Tries: 1, Rewrites: 2, Encryption: email.EncryptionNone, Size: 4096,
			At: monday, Due: monday.Add(time.Minute), AnswerBy: monday.Add(24 * time.Hour)},
		Keys: book.Keys{Agent: "maya", Same: key("same/" + id.String()), Word: key("word"), Message: key("msg-1"),
			Return: key("return/" + id.String()), Address: key("address:" + theirAddress), Writer: key("writer/" + theirAddress),
			Domain: key("domain/customer.example"), Ref: email.Ref(id)},
		Word: email.WordFine, Asked: monday, Silent: 1, Counted: monday, Sent: monday.Add(time.Second),
		New: true, Own: true, Once: key("once"), Shuts: book.ShutsWriter, Handed: monday.Add(2 * time.Second), Told: true, Also: []uuid.UUID{uuid.New(), uuid.New()},
		By: "claim-1", Claims: 4, Copies: 5, Leaving: true,
	}
}

// keep writes one email with a file of its own.
func (n *node) keep(t testing.TB) book.Row {
	t.Helper()
	var row book.Row
	err := n.Decide(t.Context(), &emaildomain.File{Body: email.Body{Text: "Dear Maya"}, Original: strings.NewReader("raw"),
		Size: 3}, func(v book.View, _ book.Limits) (book.Change, error) {
		if row.ID == uuid.Nil {
			row = letter(t, v.Key)
		}
		return book.Change{Rows: []book.Row{row}, Files: []uuid.UUID{row.ID}}, nil
	})
	if err != nil {
		t.Fatalf("keep an email: %v", err)
	}
	return row
}

// move writes what fn makes of the email called id.
func (n *node) move(ctx context.Context, id uuid.UUID, fn func(*book.Row)) error {
	return n.Decide(ctx, nil, func(v book.View, _ book.Limits) (book.Change, error) {
		rows, err := v.Rows(book.Pick{Column: book.ColumnID, Key: id.String()})
		if err != nil || len(rows) == 0 {
			return book.Change{}, errors.Join(err, email.ErrLost)
		}
		fn(&rows[0])
		return book.Change{Rows: rows}, nil
	})
}

// found is the email called id as a decision reads it.
func (n *node) found(t testing.TB, column book.Column, key string) []book.Row {
	t.Helper()
	var rows []book.Row
	if err := n.View(t.Context(), func(v book.View) (err error) {
		rows, err = v.Rows(book.Pick{Column: column, Key: key})
		return err
	}); err != nil {
		t.Fatalf("read by %s: %v", column, err)
	}
	return rows
}

// caughtUp waits until n has applied everything the log holds.
func (n *node) caughtUp(t testing.TB) {
	t.Helper()
	end, err := n.log.End(t.Context())
	if err != nil {
		t.Fatalf("read the log's end: %v", err)
	}
	if err := n.runner.WaitReached(t.Context(), statelog.Position{Stream: emaildomain.Domain{}.Stream().Name, Seq: end}); err != nil {
		t.Fatalf("wait for the applier: %v", err)
	}
}

// table is one table's rows, every column of them, sorted.
func (n *node) table(t testing.TB, name string) string {
	t.Helper()
	var lines []string
	n.read(func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(), `SELECT * FROM `+name)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		columns, err := rows.Columns()
		if err != nil {
			return err
		}
		lines = nil
		for rows.Next() {
			values := make([]any, len(columns))
			into := make([]any, len(columns))
			for i := range values {
				into[i] = &values[i]
			}
			if err := rows.Scan(into...); err != nil {
				return err
			}
			lines = append(lines, fmt.Sprintf("%v", values))
		}
		return rows.Err()
	})
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// payloads are the records on the log as they were published, in order.
func (n *node) payloads(t testing.TB) [][]byte {
	t.Helper()
	end, err := n.log.End(t.Context())
	if err != nil {
		t.Fatalf("read the log's end: %v", err)
	}
	var out [][]byte
	for seq := uint64(1); seq <= end; seq++ {
		_, framed, _, ok, err := n.log.At(t.Context(), seq)
		if err != nil || !ok {
			t.Fatalf("read record %d: %v (there: %v)", seq, err, ok)
		}
		body, _ := n.verifier.Open(framed)
		out = append(out, body)
	}
	return out
}

// records are the same, decoded.
func (n *node) records(t testing.TB) []emaildomain.Record {
	t.Helper()
	var out []emaildomain.Record
	for i, payload := range n.payloads(t) {
		record, err := emaildomain.Decode(payload)
		if err != nil {
			t.Fatalf("decode record %d: %v", i+1, err)
		}
		out = append(out, record)
	}
	return out
}

// EVERY FIELD OF A ROW COMES BACK AS IT WAS WRITTEN, whole and after a step, and it is found
// by each of its keys. A field the book gains and the table has no column for is lost at the
// next server, with nothing to say so.
//
// Mutations, each red: leave one field out of split, of joined or of equal.
func TestEveryFieldOfARowComesBack(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	want := n.keep(t)
	columns := map[book.Column]string{}
	for _, c := range book.Columns {
		columns[c] = want.Key(c)
	}
	for c, key := range columns {
		if key == "" {
			t.Fatalf("the premise: the email has no key in %s", c)
		}
		rows := n.found(t, c, key)
		if len(rows) != 1 {
			t.Fatalf("found %d emails by %s, want one", len(rows), c)
		}
		if !reflect.DeepEqual(rows[0], want) {
			t.Errorf("by %s it came back as\n%+v, for %+v,\nand was written as\n%+v, for %+v", c, rows[0], rows[0].For, want, want.For)
		}
	}
	// WHAT IS SEALED TOGETHER IS SEALED ANEW WHERE ONE WORD OF IT CHANGES, whichever that is.
	for what, change := range map[string]func(*book.Row){
		"address": func(r *book.Row) { r.Party.Address = address(t, "john@customer.example") },
		"name":    func(r *book.Row) { r.Party.Name = "John Doe" }, "seat": func(r *book.Row) { r.Party.Seat = "john" },
		"proof": func(r *book.Row) { r.Party.Proof = "DKIM" }, "doubt": func(r *book.Row) { r.Party.Doubt = email.DoubtDate },
		"own": func(r *book.Row) { r.Own = false }, "once": func(r *book.Row) { r.Once += "2" },
		"return address": func(r *book.Row) { r.Return = address(t, "r2@agents.example.com") },
		"subject":        func(r *book.Row) { r.Subject = "Invoice 4712" }, "message id": func(r *book.Row) { r.MessageID = "msg-2@customer.example" },
		"thread": func(r *book.Row) { r.Refers = nil },
	} {
		if err := n.move(t.Context(), want.ID, func(r *book.Row) { change(r); want = *r }); err != nil {
			t.Fatalf("change the %s: %v", what, err)
		}
		if got := n.found(t, book.ColumnID, want.ID.String()); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Errorf("with another %s alone it came back as\n%+v\nand was written as\n%+v", what, got, want)
		}
	}
	// A STEP moves what a step moves and leaves the rest.
	if err := n.move(t.Context(), want.ID, func(r *book.Row) {
		*r = book.Row{Message: r.Message, Keys: r.Keys, New: r.New, Also: r.Also}
		r.State, r.Reason, r.Due, r.AnswerBy, r.Tries, r.Rewrites = email.StateClosed, "", time.Time{}, time.Time{}, 0, 0
		r.Keys.Agent = ""
		want = *r
	}); err != nil {
		t.Fatalf("move it: %v", err)
	}
	if got := n.found(t, book.ColumnID, want.ID.String()); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("after a step it came back as\n%+v\nand was written as\n%+v", got, want)
	}
	if rows := n.found(t, book.ColumnAgent, "maya"); len(rows) != 0 {
		t.Errorf("an agent that has gone still has %d emails", len(rows))
	}
}

// NOTHING THAT NAMES THE OTHER SIDE STANDS IN THE CLEAR, in the log or in a table: no
// address, no name, no subject, no id of a message and nothing another server said.
//
// Mutation: seal nothing in Keys.sealed or in Keys.reason, or put a word of an email into a
// column.
func TestNothingThatNamesTheOtherSideStandsInTheClear(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	row := n.keep(t)
	said := "550 5.1.1 <" + theirAddress + ">: no such user"
	for what, change := range map[string]func(*book.Row){
		"its words": func(r *book.Row) { r.Subject += " again" },
		"its state": func(r *book.Row) { r.State, r.Reason = email.StateUndelivered, said },
	} {
		if err := n.move(t.Context(), row.ID, change); err != nil {
			t.Fatalf("change %s: %v", what, err)
		}
	}
	if rows := n.found(t, book.ColumnID, row.ID.String()); len(rows) != 1 || rows[0].Reason != said {
		t.Errorf("why it did not arrive came back as %+v", rows)
	}
	places := map[string]string{"the table": n.table(t, "email_messages")}
	for i, r := range n.records(t) {
		places[fmt.Sprintf("record %d", i+1)] = string(r.Mutation)
	}
	if len(places) != 4 {
		t.Fatalf("the premise: %d places, want the table and three records", len(places))
	}
	for where, text := range places {
		for _, word := range theirWords {
			if strings.Contains(strings.ToLower(text), strings.ToLower(word)) {
				t.Errorf("%s holds %q", where, word)
			}
		}
	}
}

// AN EMAIL WRITTEN WITHIN WHAT NO SEAT HOLDS IS KEPT AS WRITTEN FOR A STRANGER, on every node:
// what becomes of it is told within that, and a grant said wrongly must never read as more. And one
// whose column says nobody whom this build can read is a stranger's, never one that names nobody.
//
// Mutation: write the carrier into its column as the record has it, or read a damaged one as none.
func TestAnEmailWithinWhatNoSeatHoldsIsAStrangers(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	row := n.keep(t)
	stranger := &types.WorkingFor{Kind: types.WorkingForStranger}
	for what, asked := range map[string]*types.WorkingFor{
		"a grant named twice":  {Kind: types.WorkingForSeat, Seat: "dana", Grants: &[]iam.Grant{iam.GrantDoclet, iam.GrantDoclet}},
		"an outsider with one": {Kind: types.WorkingForOutsider, Grants: &[]iam.Grant{iam.GrantDoclet}},
	} {
		if err := n.move(t.Context(), row.ID, func(r *book.Row) { r.For = asked }); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := n.found(t, book.ColumnID, row.ID.String()); len(got) != 1 || !reflect.DeepEqual(got[0].For, stranger) {
			t.Errorf("%s: it came back for %+v, want a stranger", what, got[0].For)
		}
	}
	for _, damaged := range []string{"{", "null", `"dana"`} {
		if err := n.estate.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), `UPDATE email_messages SET working_for = ? WHERE id = ?`, damaged, row.ID.String())
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got := n.found(t, book.ColumnID, row.ID.String()); len(got) != 1 || !reflect.DeepEqual(got[0].For, stranger) {
			t.Errorf("from the column %s it came back for %+v, want a stranger", damaged, got[0].For)
		}
	}
	if err := n.move(t.Context(), row.ID, func(r *book.Row) { r.For = nil }); err != nil {
		t.Fatal(err)
	}
	if got := n.found(t, book.ColumnID, row.ID.String()); len(got) != 1 || got[0].For != nil {
		t.Errorf("an email written for nobody came back for %+v", got[0].For)
	}
}

// A STEP CARRIES NO WORDS: the log has a week's room at its smallest because an email's
// words, most of its record, go there once.
//
// Mutation: write every changed row whole, or take the carrier of an email that was read twice for
// another one.
func TestAStepCarriesNoWords(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	row := n.keep(t)
	if err := n.Decide(t.Context(), nil, func(v book.View, _ book.Limits) (book.Change, error) {
		rows, err := v.Rows(book.Pick{Column: book.ColumnID, Key: row.ID.String()})
		_, again := v.Rows(book.Pick{Column: book.ColumnAgent, Key: "maya"})
		if err := errors.Join(err, again); err != nil || len(rows) != 1 {
			return book.Change{}, errors.Join(err, email.ErrLost)
		}
		rows[0].State, rows[0].Tries = email.StateHanded, rows[0].Tries+1
		return book.Change{Rows: rows}, nil
	}); err != nil {
		t.Fatalf("move it: %v", err)
	}
	if err := n.move(t.Context(), row.ID, func(*book.Row) {}); err != nil {
		t.Fatalf("move it nowhere: %v", err)
	}
	records := n.records(t)
	if len(records) != 2 {
		t.Fatalf("the log holds %d records, want the email and its one step: a change of nothing is none", len(records))
	}
	whole, step := string(records[0].Mutation), string(records[1].Mutation)
	if !strings.Contains(whole, `"sealed"`) || strings.Contains(step, `"sealed"`) || strings.Contains(step, `"rows"`) {
		t.Errorf("an email's first record has to hold its words and a step must not:\n%s\n%s", whole, step)
	}
	t.Logf("an email's first record is %d bytes and a step %d", len(whole), len(step))
}

// THE BODY IS SAFE BEFORE THE RECORD THAT NAMES IT. Whoever brought an email hears yes once
// Take has come back, so a row whose file could not be stored must not exist.
//
// Mutation: publish first and store then.
func TestTheBodyIsStoredBeforeTheRecordThatNamesIt(t *testing.T) {
	t.Parallel()
	n, files := open(t)
	files.fails = errors.New("the store is full")
	err := n.Decide(t.Context(), &emaildomain.File{Original: strings.NewReader("raw")},
		func(v book.View, _ book.Limits) (book.Change, error) {
			row := letter(t, v.Key)
			return book.Change{Rows: []book.Row{row}, Files: []uuid.UUID{row.ID}}, nil
		})
	if err == nil || len(n.records(t)) != 0 {
		t.Fatalf("an email whose file could not be stored: %v, with %d records on the log", err, len(n.records(t)))
	}
	files.fails = nil
	row := n.keep(t)
	body, err := n.Body(t.Context(), row.ID)
	if err != nil || body.Text != "Dear Maya" {
		t.Errorf("Body = %+v, %v", body, err)
	}
	if err := n.Decide(t.Context(), &emaildomain.File{}, func(book.View, book.Limits) (book.Change, error) {
		return book.Change{}, nil
	}); err != nil || files.count() != 1 {
		t.Errorf("a decision that keeps nothing: %v, with %d files stored", err, files.count())
	}
}

// WHAT GOES WELL IS NOT COUNTED AS A WRITE THAT FAILED, which an operator is told of: an
// email that is taken, whose first decision only finds that its file has to be stored, and
// a claim that another server has.
//
// Mutation: answer errNeedsFile, or email.ErrLost, out of the publisher's decision.
func TestWhatGoesWellIsNoFailedWrite(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	s, err := n.Write(t.Context(), answer(n.accepted(t, 1)))
	if err != nil || s.State != email.StateChecking {
		t.Fatalf("write an answer: %+v, %v", s, err)
	}
	if _, err := n.Claim(t.Context(), email.Message{ID: s.ID, State: email.StateChecking}, "a"); err != nil {
		t.Fatalf("claim it: %v", err)
	}
	if _, err := n.Claim(t.Context(), email.Message{ID: s.ID, State: email.StateChecking}, "b"); !errors.Is(err, email.ErrLost) {
		t.Fatalf("claim it once more: %v", err)
	}
	counted := map[string]uint64{}
	for _, series := range n.metrics.Read() {
		counted[series.Name] += series.Total
	}
	if counted[metrics.StatelogPublishRefusals] != 0 || counted[metrics.StatelogPublishOutcomes] == 0 {
		t.Errorf("counted: %d writes that failed and %d that went well", counted[metrics.StatelogPublishRefusals],
			counted[metrics.StatelogPublishOutcomes])
	}
}

// TWO SERVERS THAT DECIDE AT ONCE DECIDE ONE AFTER THE OTHER: each number both add to holds
// what both added, and both servers' rows are the same bytes afterwards. A decision that lost
// every round to others wrote nothing and says so, and is asked for again: how often that is
// depends on the machine alone.
//
// Mutation: publish with statelog.PatternAdditive.
func TestTwoServersDecideOneAfterTheOther(t *testing.T) {
	t.Parallel()
	a, b := pair(t)
	const each = 20
	one := func(v book.View, _ book.Limits) (book.Change, error) {
		counts, err := v.Counts("org", "sent")
		if err != nil {
			return book.Change{}, err
		}
		next := book.Count{Scope: "org", Counter: "sent", Period: period.Day, Label: "2031-04-07"}
		if len(counts) == 1 {
			next.Used = counts[0].Used
		}
		next.Used++
		return book.Change{Counts: []book.Count{next}}, nil
	}
	var wg sync.WaitGroup
	for _, n := range []*node{a, b} {
		for range each {
			wg.Go(func() {
				err := n.Decide(t.Context(), nil, one)
				for errors.Is(err, emaildomain.ErrConflict) {
					err = n.Decide(t.Context(), nil, one)
				}
				if err != nil {
					t.Errorf("count one: %v", err)
				}
			})
		}
	}
	wg.Wait()
	for _, n := range []*node{a, b} {
		n.caughtUp(t)
	}
	if err := a.View(t.Context(), func(v book.View) error {
		counts, err := v.Counts("org", "sent")
		if err != nil || len(counts) != 1 || counts[0].Used != 2*each {
			t.Errorf("both servers counted %d each, and the number is %+v (%v)", each, counts, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the count: %v", err)
	}
	for _, table := range emaildomain.ReproducibleTables {
		if one, two := a.table(t, table), b.table(t, table); one != two {
			t.Errorf("%s differs between two servers:\n%s\n---\n%s", table, one, two)
		}
	}
}

// A LATE RECORD BRINGS NO ERASED EMAIL BACK. The one server erased it, and the other, whose
// rows still hold it, decides a step of it: at the broker that step comes too late, and
// decided again it finds nothing.
//
// Mutation: publish with statelog.PatternAdditive, and write a step as a whole row.
func TestALateRecordBringsNoErasedEmailBack(t *testing.T) {
	t.Parallel()
	a, b := pair(t)
	row := a.keep(t)
	b.caughtUp(t)
	reads := 0
	step := func(v book.View, _ book.Limits) (book.Change, error) {
		rows, err := v.Rows(book.Pick{Column: book.ColumnID, Key: row.ID.String()})
		if err != nil {
			return book.Change{}, err
		}
		if reads++; reads == 1 {
			if len(rows) != 1 {
				t.Errorf("the premise: the late server's rows hold %d emails, want the one", len(rows))
			}
			// A erases it while B is deciding.
			if err := a.Decide(t.Context(), nil, func(book.View, book.Limits) (book.Change, error) {
				return book.Change{Gone: []uuid.UUID{row.ID}}, nil
			}); err != nil {
				t.Errorf("erase it: %v", err)
			}
		}
		if len(rows) == 0 {
			return book.Change{}, email.ErrLost
		}
		rows[0].State = email.StateHanded
		return book.Change{Rows: rows}, nil
	}
	if err := b.Decide(t.Context(), nil, step); !errors.Is(err, email.ErrLost) {
		t.Errorf("a step of an erased email answered %v, want that it is over", err)
	}
	if reads != 2 {
		t.Errorf("the late server decided %d times, want again on the rows that lack it", reads)
	}
	for name, n := range map[string]*node{"the one that erased it": a, "the late one": b} {
		n.caughtUp(t)
		if got := n.table(t, "email_messages"); got != "" {
			t.Errorf("%s holds the email again:\n%s", name, got)
		}
	}
}

// EVERY EMAIL IS ON ONE PAGE OF A LIST, whatever its writer put into it. A page ends where the
// next email would not fit into one answer between two nodes, and the next one begins behind
// its last email: also in the middle of an email to several agents, which is several of one
// moment. An ampersand is six bytes there, and whoever writes chooses a thousand of them.
//
// Mutation: hold a page to ListMost alone, page by Before without BeforeID, or say that there
// are no more where a page ends early.
func TestEveryEmailIsOnOnePageOfAList(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	const emails, agents = 40, 3
	if err := n.Decide(t.Context(), nil, func(v book.View, _ book.Limits) (book.Change, error) {
		var c book.Change
		for i := range emails * agents {
			r := letter(t, v.Key)
			r.At = monday.Add(time.Duration(i/agents) * time.Minute)
			r.Subject, r.Party.Name = strings.Repeat("&", 255), strings.Repeat("&", 255)
			c.Rows = append(c.Rows, r)
		}
		return c, nil
	}); err != nil {
		t.Fatalf("write the emails: %v", err)
	}
	const most = 64 << 10
	ctx := statelog.WithAnswerBytes(t.Context(), most)
	for name, f := range map[string]email.Filter{"all": {}, "of one address": {Address: address(t, theirAddress)},
		"of two states": {States: []email.State{email.StateHeld, email.StateAccepted}}} {
		seen, pages := map[uuid.UUID]bool{}, 0
		for more := true; more && pages < emails*agents; pages++ {
			shown, others, err := n.List(ctx, f)
			if err != nil || len(shown) == 0 {
				t.Fatalf("%s, page %d: %d emails, %v", name, pages, len(shown), err)
			}
			if answer, err := json.Marshal(shown); err != nil || len(answer) > most+len(shown)+1 { // its commas and brackets
				t.Errorf("%s: a page of %d bytes, %v", name, len(answer), err)
			}
			for _, m := range shown {
				if seen[m.ID] {
					t.Errorf("%s: one email is on two pages", name)
				}
				seen[m.ID] = true
			}
			last := shown[len(shown)-1]
			f.Before, f.BeforeID, more = last.At, last.ID, others
		}
		if len(seen) != emails*agents || pages < 2 {
			t.Errorf("%s: %d of %d emails on %d pages", name, len(seen), emails*agents, pages)
		}
	}
}

// WHAT IS USED UP IS SAID OF EVERY BUDGET OR OF NONE, also where one answer between two nodes
// can't hold them all. Whoever reads the list takes an agent that it lacks for one that has no
// budget.
//
// Mutation: say the budgets that fit, or all of them however much they are.
func TestEveryBudgetIsSaidOrNone(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	if used, err := n.Used(t.Context()); err != nil || len(used) < 2 {
		t.Fatalf("Used: %+v, %v, want the company's two for its files at least", used, err)
	}
	if used, err := n.Used(statelog.WithAnswerBytes(t.Context(), 64)); !errors.Is(err, queue.ErrTooLarge) || used != nil {
		t.Errorf("in an answer that holds one it is %+v, %v", used, err)
	}
}

// A LIST SHOWS NO MORE THAN ITS MOST, and a deletion takes as many records as it needs, each
// small enough for the log. One that finds nothing writes nothing but the barrier it is asked
// on, however often it is asked.
//
// Mutation: end Book.Delete after its first record, list more than ListMost, or have the
// book write an agent's numbers that are nothing already.
func TestADeletionTakesAsManyRecordsAsItNeeds(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	const more = emaildomain.ListMost + 20
	for from := 0; from < more; from += 52 {
		if err := n.Decide(t.Context(), nil, func(v book.View, _ book.Limits) (book.Change, error) {
			c := book.Change{Counts: []book.Count{{Scope: "agent:maya", Counter: book.CounterSent, Period: period.Day,
				Label: "2031-04-07", Used: int64(from)}}}
			for i := range 52 {
				r := letter(t, v.Key)
				r.At, r.Due, r.AnswerBy = monday.Add(time.Duration(from+i)*time.Minute), time.Time{}, time.Time{}
				r.State, r.Size = email.StateClosed, int64(1+(from+i)%7)
				c.Rows = append(c.Rows, r)
			}
			return c, nil
		}); err != nil {
			t.Fatalf("write emails: %v", err)
		}
	}
	for name, f := range map[string]email.Filter{"the newest": {}, "the largest": {Largest: true},
		"of one address": {Address: address(t, theirAddress)}, "of one state": {States: []email.State{email.StateClosed}}} {
		shown, others, err := n.List(t.Context(), f)
		if err != nil || len(shown) != emaildomain.ListMost || !others {
			t.Errorf("%s: %d emails, and others %v, %v; want %d of %d", name, len(shown), others, err, emaildomain.ListMost, more)
		} else if newest := monday.Add((more - 1) * time.Minute); !f.Largest && !shown[0].At.Equal(newest) {
			t.Errorf("%s begin with the one of %s, want the newest", name, shown[0].At)
		}
	}
	before := len(n.payloads(t))
	if count, err := n.Delete(t.Context(), email.Filter{Address: address(t, theirAddress), Before: monday.Add(more * time.Minute)}); err != nil || count != more {
		t.Fatalf("%d emails went, %v; want %d", count, err, more)
	}
	if got := len(n.payloads(t)) - before; got != 1+3 {
		t.Errorf("a deletion of %d emails is %d records, want one that asks for the whole log and three", more, got)
	}
	for i, want := range []int{2, 1, 1} {
		before = len(n.payloads(t))
		if count, err := n.Delete(t.Context(), email.Filter{Agent: "maya"}); err != nil || count != 0 {
			t.Fatalf("an agent that has gone and left nothing: %d, %v", count, err)
		}
		if got := len(n.payloads(t)) - before; got != want {
			t.Errorf("time %d: %d records, want %d: its numbers go once", i, got, want)
		}
	}
}
