package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/google/uuid"
	"golang.org/x/term"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet email list`, `show` and `erase`: what the company's agents got and sent by email, for the
// people who lead them and for administrators. They are clients of `POST /email/messages/search`,
// `GET /email/messages/{id}` with its original, and `POST /email/erase`.
//
// WHAT IS PRINTED IS A STRANGER'S: nothing of it moves a terminal's cursor, and no line of an
// email's text can be taken for one of this command's.

// listedEmail is one email as the node answers it: a shape of its own, held to the engine's by
// the tests, as [emailStanding] is.
type listedEmail struct {
	ID     string `json:"id"`
	Thread string `json:"thread"`
	Agent  string `json:"agent"`
	Out    bool   `json:"out"`
	Kind   string `json:"kind"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	Said   string `json:"said"`
	Ref    string `json:"ref"`
	Party  struct {
		Who     string `json:"who"`
		Address string `json:"address"`
		Name    string `json:"name"`
		Seat    string `json:"seat"`
		Proof   string `json:"proof"`
		Doubt   string `json:"doubt"`
	} `json:"party"`
	Subject    string    `json:"subject"`
	At         time.Time `json:"at"`
	Due        time.Time `json:"due"`
	Tries      int       `json:"tries"`
	Encryption string    `json:"encryption"`
	AnswerBy   time.Time `json:"answer_by"`
	Late       bool      `json:"late"`
	Size       int64     `json:"size"`
}

// isNote reports a line that is no letter, an automatic reply or a notice that an email didn't
// arrive: why says what it is, and nothing is kept of who wrote it, what about, and what it says.
func (m listedEmail) isNote() bool { return m.Kind == "automatic" || m.Kind == "returned" }

// emailPage is one page of a list.
type emailPage struct {
	Emails []listedEmail `json:"emails"`
	More   bool          `json:"more"`
	Next   string        `json:"next"`
}

// with is the other side of an email, whom Crewlet takes it for, and why.
func (m listedEmail) with() string {
	p := m.Party
	side := cmp.Or(printed(p.Address), "an address nobody could read")
	if name := printed(p.Name); name != "" {
		side += " " + strconv.Quote(name)
	}
	switch p.Who {
	case "person":
		side += ", one of your people: " + printed(p.Seat)
	case "system":
		side += ", the system " + printed(p.Seat)
	case "site":
		side += ", the site " + printed(p.Seat) + " that the agent signed up at"
	case "outsider":
		side += ", an outsider"
	}
	if proof := printed(p.Proof); proof != "" {
		side += ", proven by " + proof
	}
	return side
}

// left is how an email went to the mail server that took it, and empty for one that none has taken.
func (m listedEmail) left() string {
	switch m.Encryption {
	case "to_server":
		return "encrypted to the other mail server"
	case "to_relay":
		return "encrypted to your relay. Nobody here sees how it went on"
	case "none":
		return "in the clear: the other mail server offered no encryption that worked"
	}
	return ""
}

// render prints what a list shows of an email.
func (m listedEmail) render(w io.Writer) {
	fmt.Fprintf(w, "%s  %s  %s\n", stampOrDash(m.At), printed(m.Agent), printed(m.State))
	wide := columns(w) - len("  subject  ")
	line := func(name, text string) {
		if text == "" {
			return
		}
		for _, piece := range wrapped(text, wide) {
			fmt.Fprintf(w, "  %-8s %s\n", name, piece)
			name = "" // of what is left of it
		}
	}
	switch {
	case m.Out:
		line("to", m.with())
	case !m.isNote():
		line("from", m.with())
		line("", printed(m.Party.Doubt))
	}
	line("subject", printed(m.Subject))
	line("why", printed(cmp.Or(m.Said, m.Reason)))
	line("left", m.left())
	if m.State == "waiting" && (m.Tries > 0 || m.Reason != "") { // or it may leave at any moment
		line("next", "a try, not before "+stampOrDash(m.Due))
	}
	line("ref", printed(m.Ref))
	if !m.AnswerBy.IsZero() {
		by := stampOrDash(m.AnswerBy)
		if m.Late {
			by += ", which has passed"
		}
		line("answer", "promised by "+by)
	}
	line("id", printed(m.ID))
	if m.Size > 0 {
		line("size", humanBytes(m.Size))
	}
}

// emailDate reads a day, which begins at midnight UTC, or a time.
func emailDate(text string) (time.Time, error) {
	if day, err := time.Parse(time.DateOnly, text); err == nil {
		return day, nil
	}
	at, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, fmt.Errorf("-older-than %q isn't a day such as 2026-01-31, or a time such as 2026-01-31T12:00:00Z", text)
	}
	return at.UTC(), nil
}

func emailList(environ config.Source, args []string, stdout, stderr io.Writer) error {
	asked := map[string]*string{}
	var older *string
	var largest, asJSON *bool
	var limit *int
	client, err := nodeClientFor(environ, args, "email list", stderr, func(fs *flag.FlagSet) {
		asked["agent"] = fs.String("agent", "", "the agent whose email it is, by its handle; an administrator can leave it out")
		asked["address"] = fs.String("address", "", "only emails to and from this address")
		asked["state"] = fs.String("state", "", "only emails in these states, with commas between them, such as refused,held")
		asked["ref"] = fs.String("ref", "", "the refused email whose refusal ended in these signs")
		asked["thread"] = fs.String("thread", "", "only the emails of one conversation, by its id")
		asked["before"] = fs.String("before", "", "go on where a list ended, with what it printed")
		older = fs.String("older-than", "", "only emails older than this day or time")
		largest = fs.Bool("largest", false, "the ones that take the most space first")
		limit = fs.Int("limit", 0, "how many at most, up to 500 (default 50)")
		asJSON = fs.Bool("json", false, "print the node's answer as JSON, for a script")
	})
	if err != nil {
		return err
	}
	question := map[string]any{"largest": *largest, "limit": *limit}
	for name, value := range asked {
		if text := strings.TrimSpace(*value); text != "" {
			question[name] = text
		}
	}
	if text := strings.TrimSpace(*older); text != "" {
		than, err := emailDate(text)
		if err != nil {
			return err
		}
		question["older_than"] = than.Format(time.RFC3339)
	}
	// IN A BODY, since an address may be in it, and every proxy on the way writes a URL down.
	var raw json.RawMessage
	if err := client.postKeyed(context.Background(), "/email/messages/search", "", question, &raw); err != nil {
		var refusal *nodeRefusal
		if errors.As(err, &refusal) && refusal.Status == http.StatusForbidden && question["agent"] == nil {
			return fmt.Errorf("%w\n\nEverybody's email is an administrator's to list. Whoever leads an agent names it with -agent", err)
		}
		return err
	}
	if *asJSON {
		return printAnswer(stdout, raw)
	}
	var page emailPage
	if err := json.Unmarshal(raw, &page); err != nil {
		return fmt.Errorf("the node's list of emails is not the shape this build reads: %w", err)
	}
	switch none := len(page.Emails) == 0; {
	case none && len(question) == 2: // nothing but the order and how many
		fmt.Fprintln(stdout, "There is no email here.")
	case none:
		fmt.Fprintln(stdout, "There is no such email.")
	}
	for i, m := range page.Emails {
		if i > 0 {
			fmt.Fprintln(stdout)
		}
		m.render(stdout)
	}
	switch {
	case page.Next != "":
		fmt.Fprintf(stdout, "\nThere are more. The next ones come with -before %s\n", printed(page.Next))
	case page.More:
		fmt.Fprintln(stdout, "\nThere are more, all of them smaller. -limit shows up to 500.")
	}
	return nil
}

func emailShow(environ config.Source, args []string, stdout, stderr io.Writer) error {
	subject, rest := splitSubject(args)
	id, err := uuid.Parse(subject)
	if err != nil {
		// NOT ASKED OF THE NODE, whose URL every proxy on the way writes down: what stands here is
		// an address, as often as not.
		fmt.Fprintln(stderr, "usage: crewlet email show ID [-original FILE] [-json]")
		return errors.New("name an email by its id, which `crewlet email list` prints. " +
			"The emails of one address come with `crewlet email list -address ADDRESS`")
	}
	var original *string
	var asJSON *bool
	client, err := nodeClientFor(environ, rest, "email show", stderr, func(fs *flag.FlagSet) {
		original = fs.String("original", "", "write the email itself to this new file, and print nothing of it")
		asJSON = fs.Bool("json", false, "print the node's answer as JSON, for a script")
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	at := "/email/messages/" + id.String()
	if *original != "" {
		if err := client.saveOriginal(ctx, at+"/original", *original); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "The email is in %s, as it came or as it was to leave. Open it only with a program that a "+
			"stranger's file can't harm.\n", *original)
		return nil
	}
	var raw json.RawMessage
	if err := client.get(ctx, at, &raw); err != nil {
		return err
	}
	if *asJSON {
		return printAnswer(stdout, raw)
	}
	var one struct {
		Email      listedEmail `json:"email"`
		Text       string      `json:"text"`
		Unseen     int         `json:"unseen"`
		UnseenText string      `json:"unseen_text"`
		Order      string      `json:"order"`
		Original   bool        `json:"original"`
	}
	if err := json.Unmarshal(raw, &one); err != nil {
		return fmt.Errorf("the node's answer about an email is not the shape this build reads: %w", err)
	}
	one.Email.render(stdout)
	if one.Email.Thread != "" {
		fmt.Fprintf(stdout, "  %-8s %s\n", "thread", printed(one.Email.Thread))
	}
	if one.Order != "" {
		fmt.Fprintf(stdout, "\nWho asked for it, and for what:\n%s", quoted(one.Order, columns(stdout)))
	}
	switch {
	case one.Text != "":
		fmt.Fprintf(stdout, "\nWhat it says:\n%s", quoted(one.Text, columns(stdout)))
	case one.Email.Kind == "sentence":
		fmt.Fprintln(stdout, "\nIt is Crewlet's own sentence, which says that no answer came.")
	case one.Original:
		fmt.Fprintln(stdout, "\nNobody could read what it says.")
	case !one.Email.isNote():
		fmt.Fprintln(stdout, "\nNothing is kept of what it says.")
	}
	if one.Unseen > 0 {
		fmt.Fprintf(stdout, "\n%s taken out of it", counted(one.Unseen, "sign that nobody sees was", "signs that nobody sees were"))
		if one.UnseenText != "" {
			fmt.Fprintf(stdout, ". They say:\n%s", quoted(one.UnseenText, columns(stdout)))
		} else {
			fmt.Fprintln(stdout, ".")
		}
	}
	if one.Original {
		fmt.Fprintf(stdout, "\nThe email as it is: crewlet email show %s -original FILE\n", printed(one.Email.ID))
	}
	return nil
}

// quoted is a text somebody wrote as rows of so many columns, each behind a bar, so that none is
// taken for a line of this command's. What moves a terminal's cursor, colours its text or turns
// the order of its signs around is left out.
func quoted(text string, wide int) string {
	const bar = "  | "
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || unicode.IsPrint(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}
		return -1
	}, strings.NewReplacer("\r\n", "\n", "\t", "    ").Replace(text))
	var b strings.Builder
	for line := range strings.SplitSeq(strings.TrimRight(text, "\n"), "\n") {
		for _, piece := range wrapped(line, wide-len(bar)) {
			b.WriteString(bar + piece + "\n")
		}
	}
	return b.String()
}

// columns is how wide the terminal is that w writes to, and 80 where w is none. Below 40 nothing
// would be left of a line to read.
func columns(w io.Writer) int {
	if f, ok := w.(*os.File); ok {
		if wide, _, err := term.GetSize(int(f.Fd())); err == nil {
			return max(wide, 40)
		}
	}
	return 80
}

// wrapped is a line in pieces of at most so many columns, broken between words where it can be. A
// terminal that has to wrap one begins its rest at the left edge, where this command's own lines
// begin, and whoever writes an email knows where that is. A sign outside ASCII counts for two
// columns, which is what the widest ones take.
func wrapped(line string, wide int) (pieces []string) {
	width := func(text string) (n int) {
		for _, r := range text {
			if n++; r > unicode.MaxASCII {
				n++
			}
		}
		return n
	}
	start, word, at := 0, 0, 0 // where the piece begins, its last word, and how many columns it has
	for i, r := range line {
		sign := width(string(r))
		for at+sign > wide {
			if word <= start {
				word = i
			}
			pieces, start = append(pieces, line[start:word]), word
			at = width(line[start:i])
		}
		if at += sign; r == ' ' {
			word = i + 1
		}
	}
	return append(pieces, line[start:])
}

// saveOriginal writes a download to a new file, whole or not at all: it has another name until its
// end has come, so none that was cut off, or whose command was ended, is taken for the email.
func (c *nodeClient) saveOriginal(ctx context.Context, path, file string) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, http.NoBody)
	if err != nil {
		return fmt.Errorf("build the request: %w", err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.patiently(nodeRequestTimeout + objstore.PaceFor(mailread.MaxMessage)).http.Do(req)
	if err != nil {
		return noAnswer{fmt.Errorf("reach the node at %s: %w", c.base, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 || !httpjson.Marked(resp.Header) { // which may be a proxy's page to sign in at
		body, _ := io.ReadAll(io.LimitReader(resp.Body, int64(c.answerCap())))
		if engineCode(resp.Header, body) == "" {
			return notTheNode(path, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
		return nodeError(resp.StatusCode, body, c.token != "")
	}
	// A NEW ONE, for this person alone. Its name is taken before anything is written, so that
	// nothing that is there by then is written over at the end.
	taken, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("make the file for the email: %w", err)
	}
	_ = taken.Close()
	defer func() {
		if err != nil {
			_ = os.Remove(file)
		}
	}()
	out, err := os.CreateTemp(filepath.Dir(file), ".crewlet-email-")
	if err != nil {
		return fmt.Errorf("make a file beside %s: %w", file, err)
	}
	defer func() { _ = os.Remove(out.Name()) }()
	_, err = io.Copy(out, resp.Body)
	if closed := out.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return fmt.Errorf("the email broke off on its way, so nothing is in %s: %w", file, err)
	}
	if err := os.Rename(out.Name(), file); err != nil {
		return fmt.Errorf("put the email in place: %w", err)
	}
	return nil
}

// eraseWait is how long this command waits for one round of an erase, which the node ends itself
// after half a minute.
const eraseWait = time.Minute

func emailErase(environ config.Source, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	var address, thread, one, older *string
	var waiting, all, yes *bool
	client, err := nodeClientFor(environ, args, "email erase", stderr, func(fs *flag.FlagSet) {
		address = fs.String("address", "", "erase every email to and from this address")
		thread = fs.String("thread", "", "erase every email of one conversation, by its id")
		one = fs.String("id", "", "erase one email, by its id")
		older = fs.String("older-than", "", "erase every email from before this day or time, but for those that somebody still waits for")
		waiting = fs.Bool("waiting", false, "erase what waits to go out, while email is off")
		all = fs.Bool("all", false, "erase every email, while email is off")
		yes = fs.Bool("yes", false, "erase without asking")
	})
	if err != nil {
		return err
	}
	var what string
	body, named := map[string]any{}, 0
	name := func(is bool, field string, value any, words string) {
		if is {
			body[field], what = value, words
			named++
		}
	}
	name(*address != "", "address", *address, " to and from "+printed(*address))
	name(*thread != "", "thread", *thread, " of conversation "+printed(*thread))
	name(*one != "", "id", *one, " with the id "+printed(*one))
	if *older != "" {
		than, err := emailDate(strings.TrimSpace(*older))
		if err != nil {
			return err
		}
		stamp := than.Format(time.RFC3339)
		name(true, "older_than", stamp, " from before "+stamp+" that nobody waits for any more")
	}
	name(*waiting, "waiting", true, " that still wait to go out")
	name(*all, "all", true, ", which are all there are")
	if named != 1 {
		return errors.New("say what to erase, one thing at a time: -address ADDRESS, -thread ID, -id ID, -older-than DAY, " +
			"or while email is off -waiting or -all")
	}
	ctx, erased, uncounted := context.Background(), 0, 0
	var stays []string
	for {
		var found struct {
			Emails     int       `json:"emails"`
			More       bool      `json:"more"`
			Unanswered int       `json:"unanswered"`
			Agents     []string  `json:"agents"`
			Oldest     time.Time `json:"oldest"`
			Newest     time.Time `json:"newest"`
		}
		if err := client.patiently(eraseWait).postKeyed(ctx, "/email/erase?dry_run=true", "", body, &found); err != nil {
			return before(err, erased)
		}
		if found.Emails == 0 {
			break // nothing was there, or nothing is left
		}
		if erased == 0 {
			count := words.Count(found.Emails, "email", "emails")
			if found.More {
				count = "more than " + count
			}
			fmt.Fprintf(stdout, "This erases %s%s, from %s to %s, of %s.\n", count, what, stampOrDash(found.Oldest),
				stampOrDash(found.Newest), printed(strings.Join(found.Agents, ", ")))
			if found.Unanswered > 0 {
				fmt.Fprintf(stdout, "Somebody still waits for an answer to %d of them, and gets none, and no word that there is none.\n",
					found.Unanswered)
			}
			if err := agree(stdin, stdout, "Nothing brings them back. Erase them?", *yes); err != nil {
				return err
			}
		}
		var done struct {
			Erased int      `json:"erased"`
			More   bool     `json:"more"`
			Stays  []string `json:"stays"`
		}
		if err := client.patiently(eraseWait).postKeyed(ctx, "/email/erase?confirm="+strconv.Itoa(found.Emails), "", body, &done); err != nil {
			return eraseFailed(err, erased)
		}
		if erased, stays = erased+done.Erased, done.Stays; !done.More {
			uncounted = max(0, found.Emails-done.Erased)
			break
		}
	}
	if erased+uncounted == 0 {
		fmt.Fprintln(stdout, "There is no such email, so nothing was erased.")
		return nil
	}
	fmt.Fprintf(stdout, "%s erased.", words.Count(erased, "email is", "emails are"))
	if uncounted > 0 {
		// GONE, and not by the count of the one who answers: another erase was quicker, or the node
		// had to ask twice where its first answer was lost.
		fmt.Fprintf(stdout, " %s not there any more, or had moved on: `crewlet email list` says what is left.",
			words.Count(uncounted, "other was", "others were"))
	}
	fmt.Fprintln(stdout, " What an erase doesn't reach:")
	for _, one := range stays {
		fmt.Fprintf(stdout, "  - %s\n", printed(one))
	}
	return nil
}

// before is err with what went before it.
func before(err error, erased int) error {
	if erased == 0 {
		return err
	}
	return fmt.Errorf("%w\n\n%s erased before that", err, words.Count(erased, "email is", "emails are"))
}

// eraseFailed is err as an erase tells it, after erased emails went.
func eraseFailed(err error, erased int) error {
	err = before(err, erased)
	var refusal *nodeRefusal
	var lost noAnswer
	switch {
	case errors.As(err, &refusal) && refusal.Status == http.StatusUnprocessableEntity:
		return fmt.Errorf("%w\n\nAn email came or went since you were asked. Run this again", err)
	case errors.As(err, &lost):
		return fmt.Errorf("%w\n\nThe node gave no answer, so emails may be erased or not. Run this again: it says what is left", err)
	}
	return err
}
