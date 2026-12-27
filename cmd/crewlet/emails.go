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
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/config"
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
	} `json:"party"`
	Subject  string    `json:"subject"`
	At       time.Time `json:"at"`
	AnswerBy time.Time `json:"answer_by"`
	Late     bool      `json:"late"`
	Tries    int       `json:"tries"`
	Size     int64     `json:"size"`
}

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
	case "outsider":
		side += ", an outsider"
	}
	if proof := printed(p.Proof); proof != "" {
		side += ", proven by " + proof
	}
	return side
}

// render prints what a list shows of an email.
func (m listedEmail) render(w io.Writer) {
	fmt.Fprintf(w, "%s  %s  %s\n", stampOrDash(m.At), printed(m.Agent), printed(m.State))
	line := func(name, text string) {
		if text != "" {
			fmt.Fprintf(w, "  %-8s %s\n", name, text)
		}
	}
	if m.Out {
		line("to", m.with())
	} else {
		line("from", m.with())
	}
	line("subject", printed(m.Subject))
	line("why", printed(cmp.Or(m.Said, m.Reason)))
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
	if len(page.Emails) == 0 {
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
	id, rest := splitSubject(args)
	if id == "" {
		fmt.Fprintln(stderr, "usage: crewlet email show ID [-original FILE] [-json]")
		return errors.New("name an email by its id, which `crewlet email list` prints")
	}
	var original *string
	var asJSON *bool
	client, err := nodeClientFor(environ, rest, "email show", stderr, func(fs *flag.FlagSet) {
		original = fs.String("original", "", "write the email as it came to this new file, and print nothing of it")
		asJSON = fs.Bool("json", false, "print the node's answer as JSON, for a script")
	})
	if err != nil {
		return err
	}
	ctx, at := context.Background(), "/email/messages/"+url.PathEscape(id)
	if *original != "" {
		if err := client.saveOriginal(ctx, at+"/original", *original); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "The email as it came is in %s. Its writer made it: open it only with a program that a "+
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
		Email    listedEmail `json:"email"`
		Text     string      `json:"text"`
		Order    string      `json:"order"`
		Original bool        `json:"original"`
	}
	if err := json.Unmarshal(raw, &one); err != nil {
		return fmt.Errorf("the node's answer about an email is not the shape this build reads: %w", err)
	}
	one.Email.render(stdout)
	if one.Email.Thread != "" {
		fmt.Fprintf(stdout, "  %-8s %s\n", "thread", printed(one.Email.Thread))
	}
	if one.Order != "" {
		fmt.Fprintf(stdout, "\nWho asked for it, and for what:\n%s", quoted(one.Order))
	}
	switch {
	case one.Text != "":
		fmt.Fprintf(stdout, "\nWhat it says:\n%s", quoted(one.Text))
	case one.Email.Kind == "sentence":
		fmt.Fprintln(stdout, "\nIt is Crewlet's own sentence, which says that no answer came.")
	default:
		fmt.Fprintln(stdout, "\nNothing is kept of what it says.")
	}
	if one.Original {
		fmt.Fprintf(stdout, "\nThe email as it is: crewlet email show %s -original FILE\n", printed(one.Email.ID))
	}
	return nil
}

// quoted is a text somebody wrote as lines of a terminal, each behind a bar, so that none is taken
// for a line of this command's. What moves a terminal's cursor, colours its text or turns the
// order of its signs around is left out.
func quoted(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || unicode.IsPrint(r):
			return r
		case unicode.IsSpace(r):
			return ' '
		}
		return -1
	}, strings.ReplaceAll(text, "\r\n", "\n"))
	var b strings.Builder
	for line := range strings.Lines(strings.TrimRight(text, "\n") + "\n") {
		b.WriteString("  | " + line)
	}
	return b.String()
}

// largestEmail is as many bytes as an email can have: 25 MB, and the lines that mail servers put on
// top of it.
const largestEmail = 26 << 20

// saveOriginal writes a download to a new file, whole or not at all.
func (c *nodeClient) saveOriginal(ctx context.Context, path, file string) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, http.NoBody)
	if err != nil {
		return fmt.Errorf("build the request: %w", err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.patiently(nodeRequestTimeout + objstore.PaceFor(largestEmail)).http.Do(req)
	if err != nil {
		return noAnswer{fmt.Errorf("reach the node at %s: %w", c.base, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, int64(c.answerCap())))
		if engineCode(resp.Header, body) == "" {
			return notTheNode(path, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
		return nodeError(resp.StatusCode, body, c.token != "")
	}
	// A NEW ONE, for this person alone: nothing that is there is written over.
	out, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("make the file for the email: %w", err)
	}
	_, err = io.Copy(out, resp.Body)
	if closed := out.Close(); err == nil {
		err = closed
	}
	if err != nil {
		_ = os.Remove(file)
		return fmt.Errorf("the email broke off on its way, so %s was not kept: %w", file, err)
	}
	return nil
}

// eraseWait is how long this command waits for one round of an erase, which the node ends itself
// after half a minute.
const eraseWait = time.Minute

func emailErase(environ config.Source, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	var address, older *string
	var waiting, all, yes *bool
	client, err := nodeClientFor(environ, args, "email erase", stderr, func(fs *flag.FlagSet) {
		address = fs.String("address", "", "erase every email to and from this address")
		older = fs.String("older-than", "", "erase every email older than this day or time")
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
	if *older != "" {
		than, err := emailDate(strings.TrimSpace(*older))
		if err != nil {
			return err
		}
		stamp := than.Format(time.RFC3339)
		name(true, "older_than", stamp, " from before "+stamp)
	}
	name(*waiting, "waiting", true, " that still wait to go out")
	name(*all, "all", true, ", which are all there are")
	if named != 1 {
		return errors.New("say what to erase, one thing at a time: -address ADDRESS, -older-than DAY, or while email is off -waiting or -all")
	}
	ctx, erased := context.Background(), 0
	var stays []string
	for {
		var found struct {
			Emails int       `json:"emails"`
			More   bool      `json:"more"`
			Agents []string  `json:"agents"`
			Oldest time.Time `json:"oldest"`
			Newest time.Time `json:"newest"`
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
			break
		}
	}
	if erased == 0 {
		fmt.Fprintln(stdout, "There is no such email, so nothing was erased.")
		return nil
	}
	fmt.Fprintf(stdout, "%s erased. What an erase doesn't reach:\n", words.Count(erased, "email is", "emails are"))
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
