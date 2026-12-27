package emaildomain_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// named is the file each email's row names, "" for none.
func (n *node) named(t testing.TB) map[string]string {
	t.Helper()
	out := map[string]string{}
	n.read(func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(t.Context(), `SELECT id, COALESCE(object, '') FROM email_messages`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		clear(out)
		for rows.Next() {
			var id, object string
			if err := rows.Scan(&id, &object); err != nil {
				return err
			}
			out[id] = object
		}
		return rows.Err()
	})
	return out
}

// WHAT A RECORD SAYS OF FILES IS WHAT IT DOES TO THE ROWS. A backup keeps the files that
// the records behind its copy name, and a restore replays them: one that a record hides is
// an email without its text.
//
// Mutation: leave the rows, or the emails that are gone, out of recordReferences.
func TestARecordNamesTheFilesOfItsRows(t *testing.T) {
	t.Parallel()
	n, files := open(t)
	in := n.accepted(t, 1)
	s, err := n.Write(t.Context(), answer(in))
	if err != nil {
		t.Fatalf("write an answer: %v", err)
	}
	if _, err := n.Claim(t.Context(), s.ID, "a"); err != nil {
		t.Fatalf("claim it: %v", err)
	}
	if err := n.End(t.Context(), s.ID, "a", email.Outcome{Word: email.WordRewriteSecret}); err != nil {
		t.Fatalf("ask for other words: %v", err)
	}
	again := answer(in)
	again.Body.Text = "Dear Jane, once more"
	if s, err := n.Write(t.Context(), again); err != nil || s.State != email.StateChecking {
		t.Fatalf("write other words: %+v, %v", s, err)
	}
	gone := n.accepted(t, 2)
	if count, err := n.Delete(t.Context(), email.Filter{ID: gone}); err != nil || count != 1 {
		t.Fatalf("erase one: %d, %v", count, err)
	}
	if files.count() != 4 {
		t.Fatalf("the premise: %d files, want two emails, an answer and its other words", files.count())
	}

	said := map[string]string{}
	for i, payload := range n.payloads(t) {
		references, err := emaildomain.ObjectReferences.Records(payload)
		if err != nil {
			t.Fatalf("what record %d names: %v", i+1, err)
		}
		for _, r := range references {
			if said[r.NamedBy] = ""; r.Names {
				said[r.NamedBy] = r.Object.Key.String()
			}
		}
	}
	if file, named := said[gone.String()]; !named || file != "" {
		t.Errorf("of an email that was erased the records name the file %q", file)
	}
	delete(said, gone.String())
	if stands := n.named(t); !maps.Equal(said, stands) || len(stands) != 2 {
		t.Errorf("the records name the files\n%v\nand the rows\n%v", said, stands)
	}
	if body, err := n.Body(t.Context(), s.ID); err != nil || body.Text != again.Body.Text {
		t.Errorf("the answer says %+v, %v: not its last words", body, err)
	}

	newer, err := emaildomain.Encode(emaildomain.Record{Envelope: emaildomain.Envelope{Needs: []string{"Change.Later"},
		Subject: emaildomain.BookSubject(), Op: emaildomain.OpChange}, Mutation: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := emaildomain.ObjectReferences.Records(newer); !errors.Is(err, objstore.ErrRecordUnreadable) {
		t.Errorf("a newer version's record names %v, want that nobody here can say", err)
	}
}

// AN EMAIL TO SEVERAL AGENTS HAS ONE FILE, which the last of its rows keeps.
//
// Mutation: name the file for the first row alone, in view.change.
func TestAnEmailToSeveralAgentsHasOneFile(t *testing.T) {
	t.Parallel()
	n, files := open(t)
	a := arrival(t, 1)
	a.To = append(a.To, email.Target{Agent: "ben"}, email.Target{Agent: "carl"})
	if s, err := n.Take(t.Context(), a); err != nil || s.State != email.StateAccepted {
		t.Fatalf("take it: %+v, %v", s, err)
	}
	keys := map[string]bool{}
	for _, object := range n.named(t) {
		keys[object] = true
	}
	if len(keys) != 1 || keys[""] || files.count() != 1 {
		t.Fatalf("three agents' rows name %v, of %d files", keys, files.count())
	}
	for _, agent := range []string{"maya", "ben"} {
		if count, err := n.Delete(t.Context(), email.Filter{Agent: agent, States: email.States}); err != nil || count != 1 {
			t.Fatalf("erase %s's: %d, %v", agent, count, err)
		}
	}
	left, err := n.List(t.Context(), email.Filter{})
	if err != nil || len(left) != 1 {
		t.Fatalf("List: %d emails, %v", len(left), err)
	}
	if body, err := n.Body(t.Context(), left[0].ID); err != nil || body.Text != a.Copy {
		t.Errorf("the last one's text is %+v, %v", body, err)
	}
}

// AN ORIGINAL IS KEPT WHOLE OR ITS EMAIL IS NOT TAKEN: what an admin gets back has to be
// what the sender's server handed over, and a server that broke off sends it again.
//
// Mutation: hand the original on as it is, in Book.Take.
func TestAnOriginalIsKeptWholeOrTheEmailIsNotTaken(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	for name, says := range map[string]int64{"shorter": 3, "longer": -3} {
		a := arrival(t, 1)
		a.Size += says
		if s, err := n.Take(t.Context(), a); err == nil || s.State == email.StateAccepted {
			t.Errorf("an original %s than its size says: %+v, %v", name, s, err)
		}
	}
	if len(n.payloads(t)) != 0 {
		t.Error("one of them is on the log")
	}
	id := n.accepted(t, 1)
	original, err := n.Original(t.Context(), id)
	if err != nil {
		t.Fatalf("Original: %v", err)
	}
	defer func() { _ = original.Close() }()
	if got, err := io.ReadAll(original); err != nil || string(got) != "Text 1" {
		t.Errorf("the original came back as %q, %v", got, err)
	}
	// One without a file has none, and says so.
	kept := n.keep(t)
	if err := n.move(t.Context(), kept.ID, func(r *book.Row) { r.Size = 0 }); err != nil {
		t.Fatalf("take its file away: %v", err)
	}
	if _, err := n.Original(t.Context(), kept.ID); !errors.Is(err, email.ErrLost) {
		t.Errorf("an email without a file: %v", err)
	}
	if body, err := n.Body(t.Context(), kept.ID); err != nil || body.Text != "" {
		t.Errorf("what an email without a file says: %+v, %v", body, err)
	}
}

// THE LARGEST RECORD FITS WHAT THE LOG ADMITS, and the log admits no more than that needs:
// the declaration sizes the room every log keeps for its gates. The largest two are an
// email to as many agents as one may have, every word of it at its longest, and the
// emails that an agent leaves on their way.
//
// Mutation: halve MaxRecordBytes, or double deleteMost.
func TestTheLargestRecordFitsWhatTheLogAdmits(t *testing.T) {
	t.Parallel()
	n, _ := open(t)
	// A quotation mark is two bytes as JSON, and no name or subject holds what takes more.
	a, quotes := arrival(t, 1), strings.Repeat(`"`, 2_000)
	host := strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + ".example"
	a.Writer.Address = address(t, strings.Repeat("x", 254-1-len(host))+"@"+host)
	a.Writer.Name, a.Subject, a.Writer.Seat = quotes, quotes, strings.Repeat("s", 64)
	a.Writer.Proof = strings.Repeat("p", 2*253)
	a.MessageID = quotes[:995]
	a.Refers = []string{quotes[:497], quotes[:497]} // as much of a thread as the book keeps
	a.To = nil
	for i := range 100 {
		a.To = append(a.To, email.Target{Agent: fmt.Sprintf("agent-%058d", i)})
	}
	if s, err := n.Take(t.Context(), a); err != nil || s.State != email.StateAccepted {
		t.Fatalf("an email to a hundred agents: %+v, %v", s, err)
	}
	shown, err := n.List(t.Context(), email.Filter{})
	if err != nil || len(shown) != len(a.To) {
		t.Fatalf("list them: %d, %v", len(shown), err)
	}
	if listed, err := json.Marshal(shown); err != nil || len(listed)/len(shown)*emaildomain.ListMost > statelog.AnswerBytes {
		t.Errorf("%d of the longest are %d bytes (%v), and a list of %d has to fit one answer of %d", len(shown), len(listed), err,
			emaildomain.ListMost, statelog.AnswerBytes)
	}

	const most = 400
	leaves := func(from, to int) {
		t.Helper()
		if err := n.Decide(t.Context(), nil, func(v book.View, _ book.Limits) (book.Change, error) {
			var c book.Change
			for range to - from {
				r := letter(t, v.Key)
				r.Keys.Agent, r.State, r.Out, r.Kind = "leaver", email.StateWaiting, true, email.KindAnswer
				r.Reason, r.By, r.Word = strings.Repeat("r", 600), strings.Repeat("c", 100), email.WordRewriteSecret
				c.Rows = append(c.Rows, r)
			}
			return c, nil
		}); err != nil {
			t.Fatalf("write what an agent leaves: %v", err)
		}
	}
	for from := 0; from < most; from += 50 {
		leaves(from, from+50)
	}
	if _, err := n.Delete(t.Context(), email.Filter{Agent: "leaver"}); err != nil {
		t.Fatalf("an agent that leaves %d emails on their way: %v", most, err)
	}
	largest := 0
	for i, payload := range n.payloads(t) {
		largest = max(largest, len(payload))
		t.Logf("record %d is %d bytes", i+1, len(payload))
	}
	if largest < emaildomain.MaxRecordBytes/2 {
		t.Errorf("the largest record is %d bytes, and the log is declared for %d", largest, emaildomain.MaxRecordBytes)
	}
}
