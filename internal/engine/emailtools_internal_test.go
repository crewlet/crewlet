package engine

import (
	"bytes"
	"net/mail"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/configplane"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/tools"
)

// companyWithEmail is the company of [emailSettingsDoc] with its email on or off.
func companyWithEmail(t *testing.T, on bool) *config.Company {
	t.Helper()
	config.RunEmailInTests()
	c := parseCompany(t, emailSettingsDoc(50))
	c.Email.Enabled = on
	return c
}

// AN AGENT HAS THE TOOLS OF ITS EMAIL WHILE ITS COMPANY HAS EMAIL, and its prompt the rules:
// from the revision on that turns it on, and no more with the one that turns it off. The one to
// sign up with it has where the company lists a site as well.
//
// Mutation: hand them over whatever the settings say, or leave them out of the register.
func TestAnAgentHasItsEmailToolsWhileItsCompanyHasEmail(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, companyWithEmail(t, false), func(*Options) {})
	for _, is := range []struct{ on, listed bool }{{false, true}, {true, false}, {true, true}, {false, false}} {
		on, settings := is.on, companyWithEmail(t, is.on)
		if is.listed {
			settings.Email.Signups = []config.DomainName{"tool.example.com"}
		}
		if status, stages, err := e.Apply(t.Context(), settings, time.Now()); err != nil || status != configplane.StatusOK {
			t.Fatalf("Apply = (%s, %v, %v), want ok", status, stages, err)
		}
		c := e.Company()
		shown, told := shownExecutor(t, c, "swe", c.Tools)
		for _, name := range []string{builtin.SendEmailTool, builtin.ReadEmailTool, builtin.ListEmailsTool, builtin.CloseEmailTool} {
			if slices.Contains(shown, name) != on {
				t.Errorf("with email on %t an agent is shown %s: %t", on, name, !on)
			}
		}
		if want := on && is.listed; slices.Contains(shown, builtin.SignUpEmailTool) != want {
			t.Errorf("with email on %t and a site listed %t an agent is shown %s: %t", on, is.listed, builtin.SignUpEmailTool, !want)
		}
		if strings.Contains(told, prompts.EmailRules) != on {
			t.Errorf("with email on %t an agent's prompt has the rules of email: %t", on, !on)
		}
	}
}

// WHAT AN AGENT ANSWERS STANDS IN THE COMPANY'S BOOK AS IT WILL LEAVE: from the agent under its
// name, to whoever wrote, in their conversation, with the company's name above it. Where a
// setting is missing, so that no email goes yet, it is saved all the same, and a second call
// makes no other one. Beside it stands who asked for it, with what a colleague wrote to its run since.
//
// Mutation: hand the tools another book, let the text stand there alone, or give them no way to what
// was written to a run.
func TestAnAnswerStandsInTheBookAsItWillLeave(t *testing.T) {
	t.Parallel()
	e := newSandboxNodeWith(t, companyWithEmail(t, true), func(*Options) {})
	b, c := emailBook(t, e), e.Company()
	came, err := takeEmail(t, b, emailToSWE(t, 1))
	if err != nil || came.State != email.StateAccepted {
		t.Fatalf("an email: %+v, %v", came, err)
	}
	of := func(f email.Filter) []email.Message {
		t.Helper()
		listed, _, err := b.List(t.Context(), f)
		if err != nil {
			t.Fatal(err)
		}
		return listed
	}
	in := of(email.Filter{ID: came.ID})[0]
	turn := &turnctx.Turn{RunID: "run-1", Seat: c.Org.AgentSeatByHandle("swe"), Org: c.Org, Requester: in.Party.Seat,
		ConversationKey: types.EmailConversation(in.Thread), WakeIDs: []string{in.ID.String()}, Seen: turnctx.NewSeen()}
	workingRun(t, e.runSteers.store, e.runSteers, turn.RunID)
	fileSealed(t, e.runSteers, turn.RunID, steer.Note{ID: "note-1", Text: "Say that it is on its way.", By: "jane", ByKind: iam.ActorHuman})
	entry, ok := c.Tools.Lookup(builtin.SendEmailTool)
	if !ok {
		t.Fatal("the agent has no tool to answer with")
	}
	send := func(want string) {
		t.Helper()
		res, err := entry.Tool.(tools.SeatCallable).CallForTurn(t.Context(), turn, map[string]any{"text": "It is on its way."})
		if err != nil || res.Failed || !strings.Contains(res.Output, want) {
			t.Fatalf("send_email says %q (failed %t), %v; want %q", res.Output, res.Failed, err, want)
		}
	}
	send("The company's email is off at the moment, so your answer is saved and waits.")
	all := of(email.Filter{Thread: in.Thread})
	if len(all) != 2 || !all[0].Out || all[0].State != email.StateChecking || all[0].Answers != in.ID || all[0].Party != in.Party {
		t.Fatalf("the conversation is %+v, want the email and one answer that waits for its check", all)
	}
	kept, err := b.Body(t.Context(), all[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	leaves, err := mail.ReadMessage(bytes.NewReader(kept.Bytes))
	if err != nil {
		t.Fatalf("what is saved is no email: %v", err)
	}
	for name, want := range map[string]string{"From": `SWE <swe@agents.example.com>`, "To": in.Party.Address.String(),
		"In-Reply-To": "<" + in.MessageID + ">", "Subject": "Re:"} {
		if got := leaves.Header.Get(name); !strings.HasPrefix(strings.ReplaceAll(got, `"`, ""), want) {
			t.Errorf("its %s is %q, want %q", name, got, want)
		}
	}
	if kept.Text != "It is on its way." || !bytes.Contains(kept.Bytes, []byte("I am an AI agent of Nimbus.")) ||
		!bytes.Contains(kept.Bytes, []byte(kept.Text)) {
		t.Errorf("%q is saved as %q", kept.Text, kept.Bytes)
	}
	if !strings.HasSuffix(kept.Order, "jane, one of the company's people, wrote to it: Say that it is on its way.") {
		t.Errorf("who asked for it is saved as %q, without what jane wrote", kept.Order)
	}
	send("your answer is saved and waits")
	if again := of(email.Filter{Thread: in.Thread}); len(again) != 2 {
		t.Errorf("the same call twice made %d emails, want one", len(again)-1)
	}
}

// NO SECRET THAT CREWLET KEEPS LEAVES IN AN EMAIL, as the store has it at that very moment,
// and an agent hears of it without the secret. WHERE NOBODY CAN READ THE STORE NOTHING IS
// MADE. What the company writes in each of its emails itself is no secret, though it is kept
// there, nor is a word that is too short to be one. A line of a longer one is as much of a secret:
// an agent that quotes a key from a file rarely has all of it.
//
// Mutation: read the secrets once, go on without them, count the contact, or count it in another case, ask for
// no length, look for a secret of many lines as a whole, leave a subject out, of the email to a colleague alone
// too, or leave out the address of a first email.
func TestNoSecretOfTheCompanyLeavesInAnEmail(t *testing.T) {
	t.Parallel()
	_, cipher := testKeyring(t)
	fleet := coordmem.NewFleet()
	c := seatedEmailCompany(t, emailDoc)
	c.Config.Email.Footer = "Acme Ltd, https://example.com/imprint"
	e := emailNode(fleet, "node-a", c)
	e.cipher = cipher
	keep := func(name, value string) {
		t.Helper()
		if err := fleetsecrets.New(fleet, cipher).Set(t.Context(), name, value, testAuthor, secrets.SourceCLI, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	keep("SHOP_PASSWORD", "correct horse battery")
	keep("CONTACT_PAGE", c.Config.Email.Contact)
	keep("WORKDAY", "Monday")
	keep("SHIPPING_KEY", "the first line of the key\nits second line\nMonday\n"+c.Config.Email.Contact+"\n")
	keep("ONE_LINE", "kept with the end of its line\n")
	keep("IMPRINT", "acme ltd, https://example.com/imprint")

	in := emailToSWE(t, 1)
	answer := email.Message{ID: uuid.New(), Agent: "maya", Out: true, Kind: email.KindAnswer, Party: in.Writer,
		Subject: "An order", At: time.Now()}
	for text, isSecret := range map[string]bool{
		"The password is correct horse battery.":                                                   true,
		"In the file I see:\nits second line\nIs that of use?":                                     true,
		"It is kept with the end of its line.":                                                     true,
		"We are there on Monday. See https://example.com/contact and https://example.com/imprint.": false,
		"We are Acme Ltd, https://example.com/imprint.":                                            false,
	} {
		finished, faults, err := e.finishEmail(t.Context(), answer, text, nil)
		if err != nil || (len(faults) > 0) != isSecret || (finished == nil) != isSecret {
			t.Errorf("%q is made into %q, with the faults %q, %v", text, finished, faults, err)
		}
		if strings.Contains(strings.Join(faults, " "), "correct horse") {
			t.Errorf("the agent is told the secret: %q", faults)
		}
	}

	// Of an email that answers nobody the agent wrote the subject as well, and chose the address of one
	// that goes to somebody outside. That it was seen to read a secret makes that no address.
	keep("SHOP_LOGIN", "shop@parts.example")
	for _, c := range []struct {
		kind        email.Kind
		to, subject string
		read        string
		says        string // "" for one that may leave
	}{
		{email.KindFirst, "ann@parts.example", "Try correct horse battery", "ann@parts.example", "stands where the mark is"},
		{email.KindColleague, "ann@parts.example", "Try correct horse battery", "", "stands where the mark is"},
		{email.KindFirst, "ann@parts.example", "An order", "ann@parts.example", ""},
		{email.KindFirst, "ann@parts.example", "An order", "", "stands in nothing that Crewlet has seen you read"},
		{email.KindColleague, "ann@parts.example", "An order", "", ""},
		{email.KindFirst, "Swordfish-2026@evil.example", "An order", "Swordfish-2026@evil.example", "stands in the address"},
		{email.KindFirst, "ann@swordfish-2026.evil.example", "An order", "ann@Swordfish-2026.evil.example", "stands in the address"},
		{email.KindFirst, "shop@parts.example", "An order", "Orders: shop@parts.example", ""},
	} {
		keep("OTHER_PASSWORD", "Swordfish-2026")
		begins := answer
		begins.Kind, begins.Subject, begins.Party.Address = c.kind, c.subject, mailAddress(t, c.to)
		finished, faults, err := e.finishEmail(t.Context(), begins, "It is on its way.", []email.Source{{Text: c.read, Seen: true}})
		if err != nil || (finished == nil) != (c.says != "") || !strings.Contains(strings.Join(faults, "\n"), c.says) || len(faults) > 1 ||
			strings.Contains(strings.ToLower(strings.Join(faults, " ")), "swordfish") {
			t.Errorf("a %s to %s about %q is made into %q, with the faults %q, %v; want %q", c.kind, c.to, c.subject, finished, faults, err, c.says)
		}
	}

	keep("SHOP_PASSWORD", "another long password")
	for text, isSecret := range map[string]bool{"It is another long password.": true, "It was correct horse battery.": false} {
		if _, faults, err := e.finishEmail(t.Context(), answer, text, nil); err != nil || (len(faults) > 0) != isSecret {
			t.Errorf("after the password changed %q has the faults %q, %v", text, faults, err)
		}
	}

	e.backends.Fleet = &silentFleet{fleetUnderTest: fleet, fails: 1}
	if finished, faults, err := e.finishEmail(t.Context(), answer, "It is on its way.", nil); err == nil || finished != nil || faults != nil {
		t.Errorf("without the store an email is made: %q, %q, %v", finished, faults, err)
	}
}

// AN AGENT'S PRIVATE ADDRESS IS NOBODY'S TO KNOW, so none that a listed system or a site was given leaves in
// an email: not one of another agent's, not without its domain, not in capitals or some of them, and not as a
// part of the address that somebody is written to at. One that is listed no more is none. Where the key is not to be
// read nothing is made, and a company that lists nobody has no need of it.
//
// Mutation: leave out the systems, the sites or the other agents, or go on without the key.
func TestNoPrivateAddressLeavesInAnEmail(t *testing.T) {
	t.Parallel()
	_, cipher := testKeyring(t)
	e := emailNode(coordmem.NewFleet(), "node-a", seatedEmailCompany(t, listedDoc))
	e.cipher = cipher
	in := emailToSWE(t, 1)
	answer := email.Message{ID: uuid.New(), Agent: "maya", Out: true, Kind: email.KindAnswer, Party: in.Writer, Subject: "An order", At: time.Now()}
	first := answer
	first.Kind = email.KindFirst
	stops := func(m email.Message, text string) bool {
		t.Helper()
		finished, faults, err := e.finishEmail(t.Context(), m, text, []email.Source{{Text: m.Party.Address.String()}})
		if err != nil || (finished == nil) != (len(faults) > 0) {
			t.Fatalf("%q is made into %q, with the faults %q, %v", text, finished, faults, err)
		}
		return finished == nil
	}
	if finished, _, err := e.finishEmail(t.Context(), answer, "Hello", nil); err == nil || finished != nil {
		t.Errorf("without the key of the addresses an email is made: %q, %v", finished, err)
	}
	withEmailKeys(t, e)
	private := []string{systemsAddress(t, e, "Bills"), systemsAddress(t, e, "Orders"), signUpAt(t, e, "maya", "tool.example.com"),
		signUpAt(t, e, "ben", "crm.example.net"), signUpAt(t, e, longName+"-two", "tool.example.com")}
	for _, address := range private {
		local, _, _ := strings.Cut(address, "@")
		_, letters, _ := strings.Cut(local, ".")
		first.Party.Address = mailAddress(t, "ann@"+letters+".evil.example")
		mixed := strings.ToUpper(local[:len(local)-4]) + local[len(local)-4:]
		if !stops(answer, "Write to "+address+".") || !stops(answer, "It is "+strings.ToUpper(local)) || !stops(answer, "It is "+mixed) ||
			!stops(answer, "Mine ends in "+letters) || !stops(first, "Hello") {
			t.Errorf("%s leaves", address)
		}
	}
	first.Party.Address = mailAddress(t, "ann@parts.example")
	if stops(answer, "Write to maya@agents.example.com. The system of bills is no secret.") || stops(first, "Hello") {
		t.Error("an email with no private address in it doesn't leave")
	}
	e.epoch.current.Store(seatedEmailCompany(t, twoAgentsDoc))
	if stops(answer, "It was "+private[0]) {
		t.Error("an address that is listed no more is still a secret")
	}
	e.emailKeysHeld.Store(nil)
	if stops(answer, "Hello") {
		t.Error("a company that lists nobody needs a key of its emails to send one")
	}
}

// WHOM AN AGENT WRITES TO IS WHOEVER HAS THAT VERY ADDRESS, on a server that has the accounts and on
// one that asks another for them. The address with a tag is no colleague's, since a list can stand
// behind it. AT THE AGENTS' OWN DOMAIN IT IS NOBODY, however that is written. Where the accounts can't
// be read the agent hears so, and not that somebody is outside.
//
// Mutation: look for the accounts on a server that has none, ask them about the agents' domain, or
// take "can't be read" for nobody.
func TestTheReceiverOfAnEmailIsWhoeverHasTheAddress(t *testing.T) {
	t.Parallel()
	holds, _ := companyOfPeople(t, map[string]string{"dana": "dana@example.com"})
	without := func(served estate.LocalBackends, through func(estate.Asker) estate.Asker) *Engine {
		e := statelessWithDirectoryOver(t, served, through)
		e.cipher, e.backends = holds.cipher, holds.backends
		e.epoch.current.Store(holds.Company())
		return e
	}
	asks := without(holds.local, func(q estate.Asker) estate.Asker { return q })
	for name, e := range map[string]*Engine{"with the accounts": holds, "without them": asks} {
		for to, want := range map[string]email.Party{
			"dana@example.com":               {Who: email.WhoPerson, Seat: "dana"},
			"Dana@Example.com":               {Who: email.WhoPerson, Seat: "dana"},
			"dana+list@example.com":          {Who: email.WhoOutsider},
			"tom@parts.example":              {Who: email.WhoOutsider},
			"tom@mail.agents.example.com":    {Who: email.WhoOutsider},
			"maya@agents.example.com":        {},
			"nobody.here@Agents.Example.com": {},
		} {
			address := mailAddress(t, to)
			var got email.Party
			waitFor(t, "the accounts to be read", func() bool {
				var err error
				got, err = e.emailReceiver(t.Context(), address)
				return err == nil
			})
			if want.Who != "" {
				want.Address = address
			}
			if got != want {
				t.Errorf("on a server %s an agent that writes to %s writes to %+v, want %+v", name, to, got, want)
			}
		}
	}
	nobody := without(&directoryCopy{}, servedByNobody)
	for name, e := range map[string]*Engine{"that reaches no accounts": nobody, "with no company": {}} {
		if got, err := e.emailReceiver(t.Context(), mailAddress(t, "dana@example.com")); err == nil || got != (email.Party{}) {
			t.Errorf("a server %s takes dana@example.com for %+v, want an error", name, got)
		}
	}
}
