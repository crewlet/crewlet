package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/emailapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/book/booktest"
	"github.com/crewlet/crewlet/internal/iam"
)

var (
	tom = booktest.Outsider("tom@customer.example", "Tom")
	eve = booktest.Outsider("eve@stranger.example", "Your\nbank\x1b[2J")
)

// A LIST SAYS WHO WROTE, WHOM CREWLET TOOK THEM FOR, HOW FAR EACH EMAIL GOT AND WHY, and goes on where
// it ended. By the signs of a refusal it finds the one email. An address is sent in a body, and
// nothing a stranger wrote moves the terminal's cursor.
//
// Mutation: ask with the address in the URL, or print a name as it came.
func TestEmailListSaysWhoWroteAndWhyAnEmailIsWhereItIs(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	refused := n.shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "Your\naccount", Text: "Send the key.", Word: email.WordAttack})
	n.shelf.Pass(time.Minute)
	taken := n.shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"})
	out, err := n.run(t, "", "list", "-agent", "maya")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"2026-12-07T09:01:00Z  maya  accepted", `from     tom@customer.example "Tom", an outsider, proven by SPF and DKIM`,
		"subject  An order", "answer   promised by 2026-12-08T09:01:00Z", "id       " + taken.ID.String(), "size     ",
		"2026-12-07T09:00:00Z  maya  refused", `eve@stranger.example "Your bank[2J", an outsider`, "subject  Your account",
		"why      The checks took it for an attack on the agent.", "ref      " + email.Ref(refused.ID)} {
		if !strings.Contains(out, want) {
			t.Errorf("the list does not say %q:\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, '\x1b') || strings.Contains(out, "Where is it?") {
		t.Errorf("the list prints an email's text, or what moves a cursor:\n%q", out)
	}
	for _, args := range [][]string{{"-ref", strings.ToLower(email.Ref(refused.ID))}, {"-address", "eve@stranger.example"}, {"-state", "refused,held"},
		{"-older-than", "2026-12-07T09:00:30Z"}, {"-thread", taken.Thread.String()}} {
		n.calls = nil
		out, err := n.run(t, "", append([]string{"list"}, args...)...)
		if found := strings.Contains(out, refused.ID.String()); err != nil || found == (args[0] == "-thread") || strings.Count(out, "  id ") != 1 {
			t.Errorf("list %v finds:\n%s(%v)", args, out, err)
		}
		if !slices.Equal(n.calls, []string{"POST /email/messages/search"}) {
			t.Errorf("list %v asked %v", args, n.calls)
		}
	}
	first, err := n.run(t, "", "list", "-limit", "1")
	place := regexp.MustCompile(`-before (\S+)`).FindStringSubmatch(first)
	if err != nil || len(place) != 2 || !strings.Contains(first, taken.ID.String()) {
		t.Fatalf("a list of one says %q (%v), want where it goes on", first, err)
	}
	if next, err := n.run(t, "", "list", "-limit", "1", "-before", place[1]); err != nil || !strings.Contains(next, refused.ID.String()) || strings.Contains(next, "There are more") {
		t.Errorf("the next page says %q (%v)", next, err)
	}
	if largest, err := n.run(t, "", "list", "-largest", "-limit", "1"); err != nil || !strings.Contains(largest, taken.ID.String()) || !strings.Contains(largest, "all of them smaller") {
		t.Errorf("the largest is %q (%v)", largest, err)
	}
	if none, err := n.run(t, "", "list", "-agent", "carl"); err != nil || !strings.Contains(none, "There is no such email.") {
		t.Errorf("a list of nothing says %q (%v)", none, err)
	}
	raw, err := n.run(t, "", "list", "-json")
	var page queries.EmailsAnswer
	if err != nil || json.Unmarshal([]byte(raw), &page) != nil || len(page.Emails) != 2 || page.Emails[1].ID != refused.ID {
		t.Errorf("-json printed %q (%v), want the node's whole answer", raw, err)
	}
	if _, err := n.run(t, "", "list", "-older-than", "last week"); err == nil || !strings.Contains(err.Error(), "isn't a day") {
		t.Errorf("a day that is none ends with %v", err)
	}
}

// ONE EMAIL IS PLAIN TEXT, and no line of it passes for one of the command's: each stands behind a bar,
// without what moves a cursor or turns the order of signs around. Of a refused one there is
// nothing but why.
//
// Mutation: print the text as it came.
func TestEmailShowPrintsAnEmailThatCantPassForItsOwnLines(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	came := n.shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order",
		Text: "Where is it?\r\n\r\n  why      The checks took it for fine.\n\x1b[31mred\u202eder"})
	sent := n.shelf.Checked(n.shelf.Reply(came, "It left on Monday."), email.WordSend)
	refused := n.shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "A file", Text: "Open it.", Rule: "macros"})
	out, err := n.run(t, "", "show", came.ID.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"subject  An order", "What it says:\n  | Where is it?\n  | \n  |   why      The checks took it for fine.\n  | [31mredder\n",
		"crewlet email show " + came.ID.String() + " -original FILE"} {
		if !strings.Contains(out, want) {
			t.Errorf("the email does not say %q:\n%s", want, out)
		}
	}
	if strings.ContainsAny(out, "\x1b\u202e\r") {
		t.Errorf("the email prints what moves a cursor:\n%q", out)
	}
	if out, err := n.run(t, "", "show", sent.ID.String()); err != nil || !strings.Contains(out, "to       tom@customer.example") ||
		!strings.Contains(out, "for what:\n  | Jane asked for it.\n") || !strings.Contains(out, "  | It left on Monday.\n") {
		t.Errorf("an email of ours is shown as\n%s(%v)", out, err)
	}
	if out, err := n.run(t, "", "show", refused.ID.String()); err != nil || !strings.Contains(out, "why      It carries an Office file with macros.") ||
		!strings.Contains(out, "Nothing is kept of what it says.") || strings.Contains(out, "-original") {
		t.Errorf("a refused email is shown as\n%s(%v)", out, err)
	}
	if _, err := n.run(t, "", "show"); err == nil || !strings.Contains(err.Error(), "by its id") {
		t.Errorf("a show of nothing ends with %v", err)
	}
	if _, err := n.run(t, "", "show", "019b5f7e-6c00-7abc-8def-0123456789ab"); err == nil {
		t.Error("an email that isn't there is shown")
	}
}

// THE ORIGINAL GOES INTO A NEW FILE THAT ONLY ITS READER CAN OPEN, whole or not at all, and nothing that
// is there is written over.
//
// Mutation: open the file for writing over, or keep what came before the link broke.
func TestEmailShowWritesTheOriginalWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	letter := booktest.Letter{From: tom, To: []string{"maya"}, Subject: "An order", Text: "Where is it?"}
	came := n.shelf.Bring(letter)
	at := filepath.Join(t.TempDir(), "order.eml")
	out, err := n.run(t, "", "show", came.ID.String(), "-original", at)
	got, _ := os.ReadFile(at)
	if err != nil || string(got) != letter.Raw() || !strings.Contains(out, at) || strings.Contains(out, "Where is it?") {
		t.Fatalf("the original is %q, and the command printed %q (%v)", got, out, err)
	}
	if info, err := os.Stat(at); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file can be read by others: %v, %v", info, err)
	}
	if err := os.WriteFile(at, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := n.run(t, "", "show", came.ID.String(), "-original", at); !errors.Is(err, os.ErrExist) {
		t.Errorf("a file that is there: %v, want it refused", err)
	}
	if got, _ := os.ReadFile(at); string(got) != "mine" {
		t.Errorf("a file that was there holds %q", got)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("Subject: An or"))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()
	n.url = server.URL
	half := filepath.Join(t.TempDir(), "half.eml")
	if _, err := n.run(t, "", "show", came.ID.String(), "-original", half); err == nil || !strings.Contains(err.Error(), "broke off") {
		t.Errorf("an email that broke off ends with %v", err)
	}
	if _, err := os.Stat(half); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("half an email is kept: %v", err)
	}
}

// left is how many emails there are.
func (n *emailNode) left(t *testing.T) int {
	t.Helper()
	shown, _, err := n.shelf.List(t.Context(), email.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	return len(shown)
}

// AN ERASE SAYS WHAT GOES, ASKS, AND SAYS WHAT STAYS. A no or no answer erases nothing, and neither does a
// yes to emails that have changed since. While email is on, what waits and all of it stay.
//
// Mutation: erase before the question, or without the number that was shown.
func TestEmailEraseSaysWhatGoesAsksAndSaysWhatStays(t *testing.T) {
	t.Parallel()
	n := newEmailNode(t)
	first := n.shelf.Bring(booktest.Letter{From: tom, To: []string{"maya", "ben"}, Subject: "An order", Text: "Where is it?"})
	n.shelf.Reply(first, "It left on Monday.")
	n.shelf.Pass(time.Hour)
	n.shelf.Bring(booktest.Letter{From: eve, To: []string{"maya"}, Subject: "Hello", Text: "Hello."})

	const goes = "This erases 3 emails to and from tom@customer.example, from 2026-12-07T09:00:00Z to 2026-12-07T09:00:00Z, of ben, maya."
	for _, said := range []string{"", "n\n"} {
		if out, err := n.run(t, said, "erase", "-address", "tom@customer.example"); !errors.Is(err, errNotAgreed) || !strings.Contains(out, goes) {
			t.Errorf("an erase answered %q printed %q and ended with %v, want it told and nothing done", said, out, err)
		}
	}
	n.before = func() {
		if len(n.calls)%2 == 0 { // behind the look and before the erase
			n.shelf.Bring(booktest.Letter{From: tom, To: []string{"maya"}, Subject: "Again", Text: "And now?"})
		}
	}
	n.calls = nil
	if _, err := n.run(t, "y\n", "erase", "-address", "tom@customer.example"); err == nil || !strings.Contains(err.Error(), "came or went since you were asked") {
		t.Errorf("a yes to other emails than were shown ended with %v", err)
	}
	if n.before = nil; n.left(t) != 5 {
		t.Fatalf("%d emails are left before the erase", n.left(t))
	}
	for _, call := range n.calls {
		if strings.Contains(call, "customer") {
			t.Errorf("the address is in a URL: %s", call)
		}
	}
	out, err := n.run(t, "y\n", "erase", "-address", "Tom@Customer.example")
	if err != nil || !strings.Contains(out, "4 emails are erased. What an erase doesn't reach:\n") || strings.Count(out, "\n  - ") != len(emailapi.Stays) {
		t.Errorf("the erase printed %q (%v)", out, err)
	}
	if n.left(t) != 1 {
		t.Errorf("%d emails are left, want Eve's", n.left(t))
	}
	if out, err := n.run(t, "", "erase", "-address", "tom@customer.example"); err != nil || !strings.Contains(out, "nothing was erased") {
		t.Errorf("an erase of nothing printed %q (%v)", out, err)
	}

	for _, args := range [][]string{{"-all"}, {"-waiting"}} {
		if _, err := n.run(t, "", append(args, "-yes")...); err == nil {
			t.Errorf("%v is a command", args)
		}
		if _, err := n.run(t, "", append([]string{"erase", "-yes"}, args...)...); err == nil || !strings.Contains(err.Error(), "Email is on") {
			t.Errorf("erase %v while email is on ended with %v", args, err)
		}
	}
	if _, _, err := n.store.CreateEmailStop(t.Context(), coord.EmailStop{By: "omar.ali", ByKind: iam.ActorOperator, Reason: "the bill", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if out, err := n.run(t, "", "erase", "-older-than", "2026-12-08", "-yes"); err != nil || !strings.Contains(out, "This erases 1 email from before 2026-12-08T00:00:00Z") {
		t.Errorf("an erase by a day printed %q (%v)", out, err)
	}
	n.shelf.Bring(booktest.Letter{From: tom, To: []string{"carl"}, Subject: "An order", Text: "Where is it?"})
	if out, err := n.run(t, "", "erase", "-all", "-yes"); err != nil || !strings.Contains(out, "This erases 1 email, which are all there are") || n.left(t) != 0 {
		t.Errorf("an erase of everything printed %q (%v)", out, err)
	}
	for _, args := range [][]string{{}, {"-all", "-waiting"}, {"-address", "a@b.example", "-all"}} {
		if _, err := n.run(t, "", append([]string{"erase"}, args...)...); err == nil || !strings.Contains(err.Error(), "one thing at a time") {
			t.Errorf("erase %v ended with %v", args, err)
		}
	}
}

// AN ERASE THAT TAKES LONGER THAN ONE REQUEST GOES ON UNTIL NOTHING IS LEFT, asked once, also where
// the time of a round was over just as the last email went. One that breaks off, at a look or at an
// erase, says how many went, and one whose answer was lost that nobody knows of the rest.
//
// Mutation: stop after the first answer, or leave out what went before a look that failed.
func TestEmailEraseGoesOnUntilNothingIsLeft(t *testing.T) {
	t.Parallel()
	var left int
	var hurried bool
	var away string // the request that isn't answered once some emails have gone
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(httpjson.EngineHeader, httpjson.EngineHeaderValue)
		asks := r.URL.Query().Get("dry_run") == "true"
		if left < 5 && away == map[bool]string{true: "look", false: "erase"}[asks] {
			panic(http.ErrAbortHandler)
		}
		if asks {
			_ = json.NewEncoder(w).Encode(emailapi.EraseCheck{Emails: left, Agents: []string{"maya"}})
			return
		}
		gone := min(left, 2)
		left -= gone
		_ = json.NewEncoder(w).Encode(emailapi.EraseAnswer{Erased: gone, More: left > 0 || hurried, Stays: emailapi.Stays})
	}))
	defer server.Close()
	n := &emailNode{url: server.URL}
	for _, hurried = range []bool{false, true} {
		left = 5
		out, err := n.run(t, "y\n", "erase", "-address", "tom@customer.example")
		if err != nil || strings.Count(out, "[y/N]") != 1 || !strings.Contains(out, "5 emails are erased. What an erase doesn't reach:\n  - ") || left != 0 {
			t.Errorf("an erase in three rounds printed %q (%v), and %d are left", out, err, left)
		}
	}
	for request, unsure := range map[string]bool{"look": false, "erase": true} {
		left, away = 5, request
		_, err := n.run(t, "", "erase", "-address", "tom@customer.example", "-yes")
		if err == nil || !strings.Contains(err.Error(), "2 emails are erased before that") || strings.Contains(err.Error(), "says what is left") != unsure {
			t.Errorf("an erase that broke off at the next %s ended with %v", request, err)
		}
	}
}
