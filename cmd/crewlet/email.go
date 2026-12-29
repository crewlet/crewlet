package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email/book"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet email`: whether the company's agents have email, the stop beside the switch in its
// settings, and what they got and sent (emails.go).
//
// It goes through a running node: the stop is a record in the coordination store, which on
// the default topology is inside the engine's own process, and how email stands is what the
// nodes say. `status` is a client of `GET /email/status`, `stop` and `resume` of
// `/email/stop`, and `on` and `off` of `PATCH /config` (emailswitch.go). `eval` alone
// needs no running node, and asks one only for values it stores (emaileval.go).

const emailUsage = `crewlet email: your agents' email

Usage:
  crewlet email status     Whether there is any, why not, what to enter in the DNS, the address
                           of each system you listed, how each server stands, and what is left
                           of the email budgets
  crewlet email on         Turn it on in the company's settings, once you were told what is missing
  crewlet email off        Turn it off there
  crewlet email stop       Stop it on every server at once, whatever the settings say
  crewlet email resume     Lift the stop, which turns nothing on
  crewlet email list       What your agents got and sent, the newest first
  crewlet email show ID    One email as plain text, or its original in a file
  crewlet email erase      Erase emails for good, once you were told which
  crewlet email eval       Try the two checking models on invented emails, with email on or
                           off. Asks paid models from here, and a node for stored values alone

Flags:
  -config PATH         Tier A config of the node to ask (default ./crewlet.yaml)
  -api URL             The node's API, where this machine holds no config of it
  -json                status, list, show: print the node's answer as JSON, for a script
  -reason TEXT         stop: why, for whoever wants to lift it; asked for where it is left out
  -yes                 resume, erase: go ahead without asking
  -agent HANDLE        list: the agent whose email it is; an administrator can leave it out
  -address ADDRESS     list, erase: every email to and from an address
  -older-than DAY      list: every email from before a day (2026-01-31) or a time;
                       erase: the same, but for those that somebody still waits for
  -state STATE,...     list: only emails in these states, such as refused,held
  -ref REF             list: the refused email whose refusal ended in these signs
  -thread ID           list: the emails of one conversation
  -largest             list: the ones that take the most space first
  -limit N             list: how many at most, up to 500 (default 50)
  -before PLACE        list: go on where a list ended
  -original FILE       show: write the email as it came, or was to leave, to this new file
  -waiting             erase: what is written and waits to go out, while email is off
  -all                 erase: every email, while email is off
  -company PATH        eval: the company whose two models are asked (default ./company.yaml)
  -paid                eval: confirm that paid models are asked

The switch is ` + emailSwitchPath + ` in the company's settings. The node's token comes from
` + apiTokenEnv + `.
`

func runEmail(environ config.Source, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	sub, rest := splitSubject(args)
	switch sub {
	case "status":
		return emailStatus(environ, rest, stdout, stderr)
	case "on", "off":
		return emailSwitch(environ, rest, sub == "on", stdout, stderr)
	case "stop":
		return emailStop(environ, rest, stdin, stdout, stderr)
	case "resume":
		return emailResume(environ, rest, stdin, stdout, stderr)
	case "list":
		return emailList(environ, rest, stdout, stderr)
	case "show":
		return emailShow(environ, rest, stdout, stderr)
	case "erase":
		return emailErase(environ, rest, stdin, stdout, stderr)
	case "eval":
		return emailEval(environ, rest, stdout, stderr)
	case "", "help":
		fmt.Fprint(stderr, emailUsage)
		return flag.ErrHelp
	default:
		fmt.Fprint(stderr, emailUsage)
		return fmt.Errorf("unknown email command %q", sub)
	}
}

// emailStanding is GET /email/status' answer as this command reads it: a shape of its own,
// as [deadLetterListing] is, held to the engine's by its tests.
type emailStanding struct {
	Enabled bool `json:"enabled"`
	On      bool `json:"on"`
	Leaves  bool `json:"leaves"`
	Off     []struct {
		Why  string `json:"why"`
		Said string `json:"said"`
		Do   string `json:"do"`
	} `json:"off"`
	Stop    *stoppedEmail `json:"stop"`
	Domain  string        `json:"domain"`
	Entries []emailEntry  `json:"entries"`
	Systems []emailSystem `json:"systems"`
	WayIn   *struct {
		Answer string    `json:"answer"`
		Last   time.Time `json:"last"`
		Said   string    `json:"said"`
		Do     string    `json:"do"`
	} `json:"way_in"`
	// Budgets is nil where the node couldn't read them.
	Budgets []emailBudget `json:"budgets"`
	Nodes   []struct {
		Node    string    `json:"node"`
		Server  bool      `json:"server"`
		Said    bool      `json:"said"`
		State   string    `json:"state"`
		Takes   bool      `json:"takes"`
		Works   bool      `json:"works"`
		Since   time.Time `json:"since"`
		Address string    `json:"address"`
		Tests   []struct {
			Name   string `json:"name"`
			Answer string `json:"answer"`
			Said   string `json:"said"`
		} `json:"tests"`
	} `json:"nodes"`
}

// emailBudget is one window of an email budget as the node answers it.
type emailBudget struct {
	Agent    string    `json:"agent"`
	Counts   string    `json:"counts"`
	Period   string    `json:"period"`
	ResetsAt time.Time `json:"resets_at"`
	Used     int       `json:"used"`
	Held     int       `json:"held"`
	Limit    int       `json:"limit"`
	Left     int       `json:"left"`
	Shares   []struct {
		Of   book.Share `json:"of"`
		Left int        `json:"left"`
	} `json:"shares"`
	Setting string `json:"setting"`
}

// emailSystem is a system of the company's settings, with the address it is to write to.
type emailSystem struct {
	Name    string `json:"name"`
	From    string `json:"from"`
	Agent   string `json:"agent"`
	Address string `json:"address"`
}

// emailEntry is an entry for the DNS as the node answers it.
type emailEntry struct {
	Test   string   `json:"test"`
	Type   string   `json:"type"`
	Name   string   `json:"name"`
	Value  string   `json:"value"`
	Split  []string `json:"split"`
	Answer string   `json:"answer"`
	Said   string   `json:"said"`
}

// stoppedEmail is a stop as the node answers it.
type stoppedEmail struct {
	By      string    `json:"by"`
	ByKind  string    `json:"by_kind"`
	Reason  string    `json:"reason"`
	At      time.Time `json:"at"`
	Version uint64    `json:"version"`
}

// says is who stopped email, when and why, in a line. A stop the node couldn't read, which a
// later Crewlet wrote in another shape, comes without them.
func (s stoppedEmail) says() string {
	by, why := cmp.Or(printed(s.By), "Somebody"), printed(s.Reason)
	if s.ByKind == "system" {
		by = "Crewlet itself"
	}
	if why == "" {
		return by + " stopped email. The Crewlet that answers can't read why: ask a server that runs a later one."
	}
	return fmt.Sprintf("%s stopped email on %s: %s", by, stampOrDash(s.At), why)
}

// printed is text somebody wrote, as one line of a terminal: a character that moves a
// terminal's cursor or colours its text is left out.
func printed(text string) string {
	text = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, text)
	return strings.Join(strings.Fields(text), " ")
}

// readEmail is how the company's email stands, as the node says it, and its answer whole.
func readEmail(ctx context.Context, client *nodeClient) (emailStanding, json.RawMessage, error) {
	var raw json.RawMessage
	var standing emailStanding
	if err := client.get(ctx, "/email/status", &raw); err != nil {
		return standing, nil, err
	}
	if err := json.Unmarshal(raw, &standing); err != nil {
		return standing, nil, fmt.Errorf("the node's answer about email is not the shape this build reads: %w", err)
	}
	return standing, raw, nil
}

func emailStatus(environ config.Source, args []string, stdout, stderr io.Writer) error {
	var asJSON *bool
	client, err := nodeClientFor(environ, args, "email status", stderr, func(fs *flag.FlagSet) {
		asJSON = fs.Bool("json", false, "print the node's answer as JSON, for a script")
	})
	if err != nil {
		return err
	}
	standing, raw, err := readEmail(context.Background(), client)
	if err != nil {
		return err
	}
	if *asJSON {
		return printAnswer(stdout, raw)
	}
	renderEmail(stdout, standing)
	return nil
}

// renderEmail prints whether there is email and why not, the stop, what belongs into the DNS, the
// address of each listed system, each server with what its tests found, whether other mail servers get
// in, and what is left of the budgets.
func renderEmail(w io.Writer, s emailStanding) {
	taking := s.taking()
	switch {
	case !s.On:
		fmt.Fprintln(w, "Your agents have no email.")
		for _, off := range s.Off {
			fmt.Fprintf(w, "  %s\n", strings.TrimSpace(off.Said+" "+off.Do))
		}
	case taking == 0:
		fmt.Fprintln(w, "Email is on, and no server takes any now: "+cmp.Or(s.noServer(), "see what its tests say."))
		if s.works() {
			written := "waits until the tests below let it leave"
			if s.Leaves {
				written = "leaves all the same"
			}
			fmt.Fprintf(w, "What was taken before still reaches your agents, and what they write %s.\n", written)
		}
	default:
		fmt.Fprintf(w, "Email is on, and %s.\n", words.Count(taking, "server takes it", "servers take it"))
	}
	if s.Stop != nil {
		fmt.Fprintf(w, "\n%s\n", s.Stop.says())
	}
	if s.Domain != "" && len(s.Entries) == 0 {
		fmt.Fprintln(w, "\nWhat to enter in the DNS comes within a minute: the server that answered has no key yet that your agents' "+
			"emails are signed with. Ask again then, and look into its log if it stays so.")
	}
	renderEntries(w, s.Entries)
	renderSystems(w, s)
	renderServers(w, s)
	renderFromOutside(w, s)
	renderBudgets(w, s)
}

// taking is how many servers take email at this moment.
func (s emailStanding) taking() (servers int) {
	for _, n := range s.Nodes {
		if n.Takes {
			servers++
		}
	}
	return servers
}

// works is whether a server works on the emails that were taken.
func (s emailStanding) works() bool {
	for _, n := range s.Nodes {
		if n.Works {
			return true
		}
	}
	return false
}

// led is the servers that the mail server's name leads to, by their own test of that.
func (s emailStanding) led() (nodes []string) {
	for _, n := range s.Nodes {
		for _, t := range n.Tests {
			if t.Name == "address" && t.Answer == "yes" {
				nodes = append(nodes, n.Node)
			}
		}
	}
	return nodes
}

// renderServers prints how each server's door stands, and what its tests found. A SERVER THAT
// `address` SAYS NO TO is asked hardly any other, so the few that stand there aren't all there are.
// Where the name leads to another one, whatever this one says to do would lead it back.
func renderServers(w io.Writer, s emailStanding) {
	if len(s.Nodes) == 0 {
		return
	}
	fmt.Fprintln(w)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "SERVER\tDOOR\tSINCE\tADDRESS")
	for _, n := range s.Nodes {
		door := n.State
		switch {
		case !n.Server:
			door = "(no mail server)"
		case !n.Said:
			door = "(says nothing of email)"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", n.Node, door, stampOrDash(n.Since), orDash(n.Address))
	}
	_ = table.Flush()
	led := s.led()
	for _, n := range s.Nodes {
		if len(n.Tests) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n%s\n", n.Node)
		waits, past := n.Server, false
		for _, t := range n.Tests {
			not := t.Name == "address" && t.Answer == "no"
			waits, past = waits && (t.Name == "boxes_25" || not), past || not && len(led) > 0
			fmt.Fprintf(w, "  %-10s  %s", cmp.Or(emailAnswers[t.Answer], t.Answer), t.Name)
			if t.Said != "" {
				fmt.Fprintf(w, ": %s", printed(t.Said))
			}
			fmt.Fprintln(w)
		}
		switch {
		case past:
			fmt.Fprintf(w, "  The mail server's name leads to %s, so nothing has to be mended here but a no of `boxes_25` or `lock`.\n", words.And(led))
		case waits:
			fmt.Fprintln(w, "  The other tests follow once `address` says yes.")
		}
	}
}

// noServer is what to do where no node that runs can be a mail server, and empty where one can.
func (s emailStanding) noServer() string {
	for _, n := range s.Nodes {
		if n.Server {
			return ""
		}
	}
	return "no server that runs now has the role `mail`. Start one that has it, or add `mail` to `node.roles` in the own settings " +
		"of one that has `data`, and restart it."
}

// renderFromOutside prints whether other mail servers were seen to get in, which is asked only while
// the settings have email on.
func renderFromOutside(w io.Writer, s emailStanding) {
	if s.WayIn == nil {
		return
	}
	fmt.Fprintf(w, "\nFROM OUTSIDE\n  %-10s  %s\n", cmp.Or(emailAnswers[s.WayIn.Answer], printed(s.WayIn.Answer)),
		strings.TrimSpace(printed(s.WayIn.Said)+" "+printed(s.WayIn.Do)))
	if !s.WayIn.Last.IsZero() {
		fmt.Fprintf(w, "  %-10s  The last one came on %s.\n", "", stampOrDash(s.WayIn.Last))
	}
}

// renderBudgets prints each budget with what is left of it.
func renderBudgets(w io.Writer, s emailStanding) {
	if s.WayIn == nil {
		return
	}
	fmt.Fprintln(w)
	if s.Budgets == nil {
		fmt.Fprintln(w, "The email budgets can't be read at the moment.")
		return
	}
	table, slow := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0), false
	fmt.Fprintln(table, "BUDGET\tUSED\tKEPT\tLIMIT\tLEFT\tFOR OUTSIDERS\tFOR NEW WRITERS\tSTARTS ANEW")
	for _, b := range s.Budgets {
		left := map[book.Share]int{}
		for _, share := range b.Shares {
			left[share.Of] = share.Left
		}
		fmt.Fprintf(table, "%s, %s a %s\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n", cmp.Or(printed(b.Agent), "the company"), printed(b.Counts),
			printed(b.Period), b.Used, b.Held, b.Limit, b.Left, left[book.ShareOutsiders], left[book.ShareNew], stampOrDash(b.ResetsAt))
		slow = slow || b.Setting == ""
	}
	_ = table.Flush()
	fmt.Fprintln(w, "KEPT is for answers still to come. Outsiders have three quarters of each budget together, and those of them "+
		"whom no agent has answered yet half.")
	if slow {
		fmt.Fprintln(w, "The company's limit for a day is low because its mail domain is new. It rises by itself after every "+
			"three days on which it sends, and no setting raises it.")
	}
}

// emailAnswers is a test's answer in a person's words, where that is not the answer itself.
var emailAnswers = map[string]string{"cant_tell": "can't tell"}

// notKnown says where to find the value of an entry that the node doesn't know: the server's own
// address, or, in the SPF entry, the names of the servers that a relay sends from.
var notKnown = map[string]string{
	"A":   "(this server's public IPv4 address: its host shows it)",
	"TXT": "(what your relay's own pages say to enter for SPF, such as: v=spf1 include:ITS-NAME -all)",
}

// renderEntries prints each entry as the form of a DNS provider asks for it, its value alone on a
// line to copy, and behind the last one of a kind whether they stand. The reverse name comes
// last and apart, since it is set somewhere else.
func renderEntries(w io.Writer, entries []emailEntry) {
	const in = "        "
	for i, e := range entries {
		value := cmp.Or(printed(e.Value), notKnown[e.Type])
		switch isReverse := e.Type == "PTR"; {
		case isReverse && (i == 0 || entries[i-1].Type != "PTR"):
			fmt.Fprintln(w, "\nWHERE YOU RENT THE SERVER, as the reverse name of its address (reverse DNS, rDNS or PTR)")
		case i == 0:
			fmt.Fprintln(w, "\nIN THE DNS OF YOUR DOMAIN. Some providers put the domain behind each name by themselves.\n"+
				"A new entry can take an hour or longer to be seen.")
		}
		if e.Type == "PTR" {
			value = strings.TrimSuffix(value, ".")
		}
		fmt.Fprintf(w, "\n  %-4s  %s\n%s%s\n", printed(e.Type), printed(e.Name), in, value)
		if len(e.Split) > 0 {
			fmt.Fprintf(w, "%sor in %d pieces, where the form takes no more than 255 characters:\n", in, len(e.Split))
			for _, piece := range e.Split {
				fmt.Fprintf(w, "%s%s\n", in, printed(piece))
			}
		}
		if i+1 == len(entries) || entries[i+1].Test != e.Test {
			fmt.Fprintf(w, "%s%s: %s\n", in, cmp.Or(emailAnswers[e.Answer], printed(e.Answer)), printed(e.Said))
		}
	}
}

// renderSystems prints the address of each listed system, alone on a line to copy, or when there
// is one.
func renderSystems(w io.Writer, s emailStanding) {
	if len(s.Systems) == 0 {
		return
	}
	none := "(the server that answered can't say it now: ask again in a minute)"
	if s.Domain == "" {
		none = "(it has one as soon as the settings have an email.domain)"
	}
	fmt.Fprintln(w, "\nAT EACH SYSTEM THAT YOU LISTED, as the address its emails go to. Nobody else is to know it: the "+
		"address starts the system's job.")
	for _, system := range s.Systems {
		fmt.Fprintf(w, "\n  %s, which writes from %s, for %s\n        %s\n", printed(system.Name), printed(system.From),
			printed(system.Agent), cmp.Or(printed(system.Address), none))
	}
}

func emailStop(environ config.Source, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	var reason *string
	client, err := nodeClientFor(environ, args, "email stop", stderr, func(fs *flag.FlagSet) {
		reason = fs.String("reason", "", "why email is stopped, for whoever wants to lift the stop")
	})
	if err != nil {
		return err
	}
	why := strings.TrimSpace(*reason)
	if why == "" {
		fmt.Fprint(stdout, "Why is email stopped? ")
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if why = strings.TrimSpace(line); why == "" {
			fmt.Fprintln(stdout)
			if err != nil && !errors.Is(err, io.EOF) {
				return fmt.Errorf("read the reason: %w", err)
			}
			return fmt.Errorf("%w: a stop needs a reason, for whoever finds email stopped; pass -reason", errNotAgreed)
		}
	}
	var answer struct {
		Stop    stoppedEmail `json:"stop"`
		Already bool         `json:"already"`
	}
	if err := client.putKeyed(context.Background(), "/email/stop", "", map[string]string{"reason": why}, &answer); err != nil {
		return emailUnknown(err, "email may be stopped or not")
	}
	if answer.Already {
		fmt.Fprintf(stdout, "Email is stopped already, and that stop stays as it is.\n%s\n", answer.Stop.says())
		return nil
	}
	fmt.Fprintln(stdout, "Email is stopped on every server, until somebody lifts the stop with `crewlet email resume`.")
	return nil
}

func emailResume(environ config.Source, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	var yes *bool
	client, err := nodeClientFor(environ, args, "email resume", stderr, func(fs *flag.FlagSet) {
		yes = fs.Bool("yes", false, "lift the stop without asking")
	})
	if err != nil {
		return err
	}
	ctx := context.Background()
	standing, _, err := readEmail(ctx, client)
	if err != nil {
		return err
	}
	if standing.Stop == nil {
		fmt.Fprintln(stdout, "Email isn't stopped, so there is nothing to lift. `crewlet email status` says how it stands.")
		return nil
	}
	fmt.Fprintln(stdout, standing.Stop.says())
	if err := agree(stdin, stdout, "Lift this stop?", *yes); err != nil {
		return err
	}
	// THE STOP THAT WAS SHOWN, and no other: one that somebody set since is refused.
	header := http.Header{"If-Match": {strconv.Quote(strconv.FormatUint(standing.Stop.Version, 10))}}
	if err := client.send(ctx, http.MethodDelete, "/email/stop", header, nil, nil); err != nil {
		return emailUnknown(err, "the stop may be lifted or not")
	}
	fmt.Fprintln(stdout, "The stop is lifted. Whether there is email now is what the company's settings say: see "+
		"`crewlet email status`.")
	return nil
}

// emailUnknown is err, saying where a write got no answer that it may have been done.
func emailUnknown(err error, what string) error {
	var lost noAnswer
	if !errors.As(err, &lost) {
		return err
	}
	return fmt.Errorf("%w\n\nThe node gave no answer, so %s: `crewlet email status` says it", err, what)
}
