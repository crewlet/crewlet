package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/smtp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/mailcheck"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/walled"
)

// outside is the internet as the agents' email of a fleet has it ([engine.MailWorld]): a DNS in which a
// case enters what it likes, and one mail server for every domain but the company's, which takes each
// email that it is brought and keeps it. Without it a node of a test meets nobody.
type outside struct {
	mu     sync.Mutex
	names  map[string][]string // by type and name
	server net.Addr            // the mail server's, nil until a case opens it
	ports  []net.Addr          // of each member, as it opened its port last
	took   []taken
}

// taken is an email as the mail server outside was brought it.
type taken struct {
	to    []mailtext.Address
	words string
}

// Where everybody is: the mail server outside, and whoever connects to a member's port.
var (
	theirServer = netip.MustParseAddr("93.184.216.1")
	theirClient = netip.MustParseAddr("93.184.220.7")
)

func newOutside(members int) *outside {
	return &outside{ports: make([]net.Addr, members), names: map[string][]string{
		"MX gmail.com":       {"10 mx.example.net."},
		"MX outlook.com":     {"10 mx.example.net."},
		"MX client.example":  {"10 mx.example.net."},
		"A mx.example.net":   {theirServer.String()},
		"TXT client.example": {"v=spf1 ip4:" + theirClient.String() + " -all"},
	}}
}

// of is this internet as member i is on it.
func (o *outside) of(i int) *engine.MailWorld {
	return &engine.MailWorld{Names: o, Address: netip.AddrFrom4([4]byte{93, 184, 215, byte(1 + i)}), Client: theirClient,
		Dial: func(ctx context.Context, _ string) (net.Conn, error) {
			o.mu.Lock()
			server := o.server
			o.mu.Unlock()
			if server == nil {
				return nil, errors.New("this case has no mail server outside")
			}
			return new(net.Dialer).DialContext(ctx, "tcp", server.String())
		},
		Listen: func(ctx context.Context) (*net.TCPListener, error) {
			l, err := new(net.ListenConfig).Listen(ctx, "tcp", "127.0.0.1:0")
			if err != nil {
				return nil, err
			}
			o.mu.Lock()
			defer o.mu.Unlock()
			o.ports[i] = l.Addr()
			return l.(*net.TCPListener), nil
		}}
}

// find is what the DNS has of a type for a name.
func (o *outside) find(kind, name string) ([]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if found := o.names[kind+" "+strings.ToLower(strings.TrimSuffix(name, "."))]; len(found) > 0 {
		return found, nil
	}
	return nil, &net.DNSError{Err: "there is none", Name: name, IsNotFound: true}
}

func (o *outside) LookupTXT(_ context.Context, name string) ([]string, error) {
	return o.find("TXT", name)
}

func (o *outside) LookupAddr(_ context.Context, address string) ([]string, error) {
	return o.find("PTR", address)
}

func (o *outside) LookupNetIP(_ context.Context, network, name string) (out []netip.Addr, err error) {
	found, err := o.find(map[string]string{"ip4": "A", "ip6": "AAAA"}[network], name)
	for _, a := range found {
		out = append(out, netip.MustParseAddr(a))
	}
	return out, err
}

func (o *outside) LookupMX(_ context.Context, name string) (out []*net.MX, err error) {
	found, err := o.find("MX", name)
	for _, r := range found {
		_, host, _ := strings.Cut(r, " ")
		out = append(out, &net.MX{Host: host, Pref: 10})
	}
	return out, err
}

func (o *outside) HasCAA(_ context.Context, name string) (bool, error) {
	_, err := o.find("CAA", name)
	return err == nil, nil
}

// enter makes every one of the entries that the company's email needs.
func (o *outside) enter(entries []engine.EmailEntry) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, e := range entries {
		o.names[e.Type+" "+e.Name] = append(o.names[e.Type+" "+e.Name], e.Value)
	}
}

// open has the mail server outside take whoever comes, for as long as the case runs.
func (o *outside) open(t *testing.T) {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("open the mail server outside: %v", err)
	}
	o.mu.Lock()
	o.server = l.Addr()
	o.mu.Unlock()
	speaks := smtptalk.Server{Name: "mx.example.net"}
	var talks sync.WaitGroup
	talks.Go(func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			talks.Go(func() { _ = speaks.Serve(t.Context(), conn, theirClient, o) })
		}
	})
	t.Cleanup(func() { _ = l.Close(); talks.Wait() })
}

var welcome = smtptalk.Answer{Code: 250, Enhanced: "2.0.0", Text: "Taken"}

func (*outside) Connect(context.Context, netip.Addr) smtptalk.Answer     { return welcome }
func (*outside) Mail(context.Context, smtptalk.Envelope) smtptalk.Answer { return welcome }
func (*outside) Rcpt(context.Context, mailtext.Address) smtptalk.Answer  { return welcome }
func (o *outside) Message(_ context.Context, e smtptalk.Envelope, words io.Reader) smtptalk.Answer {
	all, err := io.ReadAll(words)
	if err != nil {
		return smtptalk.Answer{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.took = append(o.took, taken{to: e.To, words: string(all)})
	return welcome
}

// brought is every email that the mail server outside has taken.
func (o *outside) brought() []taken {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.took)
}

// writes has somebody outside bring an email to postmaster at member i's port.
func (o *outside) writes(ctx context.Context, i int) error {
	o.mu.Lock()
	port := o.ports[i].String()
	o.mu.Unlock()
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", port)
	if err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, mailServerName)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if err := errors.Join(c.Hello("mx.example.net"), c.Mail("ada@client.example"), c.Rcpt("postmaster@"+mailDomain)); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := io.WriteString(w, "From: Ada <ada@client.example>\r\nTo: postmaster@"+mailDomain+"\r\nSubject: Better pills\r\n"+
		"Message-ID: <1@client.example>\r\nDate: "+time.Now().Format(time.RFC1123Z)+"\r\n\r\nBuy them today.\r\n"); err != nil {
		return err
	}
	return w.Close() // whose error is what the member says of the email
}

// The names of the fleet's agents' email.
const (
	mailDomain     = "agents.example.com"
	mailServerName = "mx.agents.example.com"
)

// checkRun is [claudeCodeRun] with no tool of its own, which is how a check runs: started with the
// arguments that the profile names for that. A `custom` entry can't have a web_denial beside arguments of
// its own, and the scripted harness has no web tool to turn off.
func checkRun() (map[string]any, error) {
	run, err := claudeCodeRun(scriptedHarnessBinary, "local_tools", "tools_off")
	profile, _ := harnessprofile.Builtin("claude-code")
	if err != nil || profile.ToolsOff == nil {
		return nil, errors.Join(err, errors.New("no arguments leave the claude-code profile with no tool"))
	}
	run["complete_args"] = slices.Concat(append([][]string{{"-test.run=^$"}}, profile.ToolsOff.Args...)...)
	run["no_web_tools"] = true
	return run, nil
}

// withEmail amends the fleet's company into one whose agents have email where on is true. Two entries check
// it, each the scripted model with no tool of its own ([checkRun]). Its agents run in no real box, since
// email refuses the `direct` ones that every company here has. never goes to the check of what leaves.
func withEmail(model *scriptedModel, on bool, never string) (string, error) {
	shape, err := checkRun()
	if err != nil {
		return "", err
	}
	doc := strings.Replace(fleetCompanyDoc(model, false), model.sandbox(), "  sandbox:\n    fake: true\n", 1)
	// ONE CHECK AT ONCE for each: a harness that nobody has measured is counted as the heaviest there is, and
	// a member has no room for eight of those.
	entry := func(key string) string {
		return shapedEntry(shape, key, model.url, model.stateDir) + "      max_concurrent: 1\n"
	}
	doc = strings.Replace(doc, "  llm:\n", "  llm:\n"+entry("reads")+entry("agrees"), 1)
	return doc + fmt.Sprintf(`email:
  enabled: %t
  domain: %s
  server_name: %s
  contact: https://example.com/contact
  postmaster: ceo
  checks: {model: reads, second_model: agrees, never_send: %q}
`, on, mailDomain, mailServerName, never), nil
}

// emailStatus is how n says that the company's email stands.
func emailStatus(t *testing.T, n *node) queries.EmailStatus {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, n.server.URL+"/email/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := n.server.Client().Do(present(req))
	if err != nil {
		t.Fatalf("GET /email/status on %s: %v", n.id, err)
	}
	defer resp.Body.Close()
	var status queries.EmailStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /email/status on %s answered %d (%v)", n.id, resp.StatusCode, err)
	}
	return status
}

// AN EMAIL TO A FLEET IS ANSWERED ONCE, whichever member took it.
//
// Every member is a mail server at a port of its own, and all of them look for what is due at the same moment.
// Somebody outside writes to postmaster through one, and both checks find advertising in it. An email to
// postmaster is never refused, so it is taken and held, no agent sees it, and whoever wrote hears the company's
// fixed sentence: from the one member that claimed it on the log, and then from nobody again.
//
// WHERE A MACHINE CAN'T LOCK IN what opens emails, which is any but one with Linux, no member opens its door,
// and the claim is that. THE CONFIGURATION IS GIVEN BACK, as after the code claim. The email stays, and the
// agreement claim after it holds every member's rows of it to one another.
//
// Mutation: have a claim of the book hold no other member off.
func claimAnEmailToAFleetIsAnsweredOnce(t *testing.T, c *cluster) {
	config.RunEmailInTests()
	c.outside.open(t)
	member := c.nodes[1]
	set := func(on bool, never, summary string) {
		t.Helper()
		doc, err := withEmail(member.model, on, never)
		if err != nil {
			t.Fatal(err)
		}
		c.awaitEpoch(t, putCompany(t, member, doc, summary))
	}
	var said queries.EmailStatus
	shows := func() string {
		return fmt.Sprintf("off for %+v, entries %+v, servers %+v", said.Off, said.Entries, said.Nodes)
	}
	everyMember := func(what string, is func(queries.EmailNode) bool) {
		t.Helper()
		waitFor(t, what, func() bool {
			said = emailStatus(t, member)
			return len(said.Nodes) == len(c.nodes) && !slices.ContainsFunc(said.Nodes, func(n queries.EmailNode) bool { return !is(n) })
		}, shows)
	}
	answers := func(name string, want coord.MailAnswer) func(queries.EmailNode) bool {
		return func(n queries.EmailNode) bool {
			return slices.ContainsFunc(n.Tests, func(t coord.MailTest) bool { return t.Name == name && t.Answer == want })
		}
	}

	set(false, "", "say how the agents' email is to be")
	waitFor(t, "the entries that lead to every member", func() bool {
		said = emailStatus(t, member)
		leads := 0
		for _, e := range said.Entries {
			if e.Type == "A" {
				leads++
			}
		}
		return leads == len(c.nodes)
	}, shows)
	c.outside.enter(said.Entries)
	set(true, "", "turn on the agents' email")
	if walled.CanLock() != nil {
		everyMember("no member to take email", answers("lock", coord.MailNo))
		return
	}
	// A MEMBER OPENS ITS DOOR ONCE EVERY OTHER HAS SAID that its containers send nothing, which each does a
	// moment after it was asked. Other settings have each test asked again at once, and not within a minute.
	everyMember("every member to say that its containers send no email", answers("boxes_25", coord.MailYes))
	set(true, "The name of a customer.", "say what never leaves")
	everyMember("every door to open", func(n queries.EmailNode) bool { return n.State == coord.MailOpen })

	if err := c.outside.writes(t.Context(), 1); err != nil {
		t.Fatalf("whoever writes to postmaster hears %v", err)
	}
	for _, n := range c.nodes {
		book, err := n.engine.EmailBook()
		if err != nil {
			t.Fatal(err)
		}
		var all []email.Message
		waitFor(t, n.id+" to say that the sentence was delivered", func() bool {
			all, _, err = book.List(t.Context(), email.Filter{})
			return err == nil && slices.ContainsFunc(all, func(m email.Message) bool { return m.Out && m.State == email.StateDelivered })
		}, func() string { return fmt.Sprintf("%+v, %v", all, err) })
		if len(all) != 2 || !slices.ContainsFunc(all, func(m email.Message) bool { return !m.Out && m.State == email.StateHeld }) {
			t.Errorf("%s has %+v; want one email that is held, and the sentence", n.id, all)
		}
	}
	// AFTER ALL OF THEM HAVE STOPPED, since only then nobody can still be sending it.
	c.awaitEpoch(t, putCompany(t, member, fleetCompanyDoc(member.model, false), "turn off the agents' email"))
	everyMember("every member to have no email", func(n queries.EmailNode) bool { return n.State == coord.MailOff })
	got := c.outside.brought()
	if len(got) != 1 || len(got[0].to) != 1 || got[0].to[0].String() != "ada@client.example" ||
		!strings.Contains(got[0].words, "I can't help with this by email.") {
		t.Errorf("the mail server outside was brought %+v; want the fixed sentence to whoever wrote, once", got)
	}
	for _, n := range c.nodes {
		if slices.Contains(n.model.seen(), "execute") && strings.Contains(strings.Join(n.model.promptsOf("execute"), "\n"), "Buy them today.") {
			t.Errorf("an agent on %s was shown an email that was held", n.id)
		}
	}
}

// checksEmail answers a check of email as a model does that finds advertising in every one.
func checksEmail() modelReply {
	return toolUse(mailcheck.Tool, map[string]any{"word": string(email.WordSpam)})
}
