package try_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/try"
)

// desk is a support desk that nobody runs: agents have their own accounts there, and one
// tool asks an administrator.
const desk = `format: 1
name: acme_desk
version: 1.0.0
title: Acme Desk
summary: A support desk nobody runs.
category: support
hosts: ["{company.region}.desk.example.com"]
company:
  settings:
    region: {kind: choice, label: Region, options: [{value: eu, label: Europe}, {value: us, label: America}]}
    team: {kind: text, label: Team}
    signing_secret: {kind: secret, label: Signing secret}
    triage: {kind: agent, label: Who gets what nobody owns, optional: true}
  steps: [Open the settings.]
agent:
  settings:
    token: {kind: secret, label: Personal token}
  access:
    levels:
      - {value: read, label: Read}
      - {value: answer, label: Answer}
  check:
    get: https://{company.region}.desk.example.com/v1/me
    account: {id: id}
    level: role
auth:
  agent: {headers: {Authorization: "Bearer {agent.token}"}}
answers:
  says: error.message
webhook:
  steps: [Add the address with the signing secret.]
  proof:
    kind: hmac
    header: X-Desk-Signature
    hash: sha256
    value: "v1={hex}"
    signs: "{time}.{body}"
    time: {header: X-Desk-Time, within: 5m}
    secret: "{company.signing_secret}"
  handshakes:
    when: {type: ping}
    echo: challenge
    text: true
  id: id
  at: at
  events:
    - when: {type: ticket.given}
      did: A ticket was given to somebody
      by: {account: actor.id, name: actor.name}
      for:
        - {account: ticket.assignee.id, because: A ticket was given to you, waits: true}
        - {agent: "{company.triage}", because: Nobody has it, otherwise: true}
      about: ticket.id
      title: ticket.subject
      link: ticket.url
      text: ticket.body
      writer: ticket.requester.id
tools:
  find_ticket:
    about: Find a ticket.
    args: {words: {about: Words of it}, state: {about: Its state, optional: true}}
    get: https://{company.region}.desk.example.com/v1/search
    query: {q: "{args.words}", team: "{company.team}", state: "{args.state}"}
    answer: {found: "[].subject"}
  refund:
    about: Refund an order.
    args: {id: {about: The order's id}}
    from: answer
    asks: {for: public, to: "refund order {args.id}", final: true}
    post: https://{company.region}.desk.example.com/v1/refunds
    json: {order: "{args.id}"}
`

func read(t *testing.T, file string) *module.Definition {
	t.Helper()
	d, err := module.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func called(t *testing.T, c try.Call) string {
	t.Helper()
	var out strings.Builder
	if err := c.Show(t.Context(), &out, read(t, desk)); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	return out.String()
}

func has(t *testing.T, shown string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(shown, line) {
			t.Errorf("it doesn't show %q:\n%s", line, shown)
		}
	}
}

// A CALL IS SHOWN AS IT WOULD GO OUT, with what signs it by its name, and what an agent
// reads is the answer cut to the parts that the file names, in the engine's fence.
func TestACallIsShownAsItWouldGoOut(t *testing.T) {
	t.Parallel()
	c := try.Call{Tool: "find_ticket", Args: map[string]any{"words": "no invoice"}, Set: []string{"company.region=eu", "company.team=billing"}}
	shown := called(t, c)
	has(t, shown, "acme_desk_find_ticket\n", "Who has it: agents of every level", "Asks first: nobody",
		"Sends: GET https://eu.desk.example.com/v1/search?q=no+invoice&team=billing\n",
		"Authorization: Bearer {agent.token}", "No answer was given", "whether Acme Desk takes the request")
	if strings.Contains(shown, "The agent reads") {
		t.Errorf("without a recorded answer it shows one:\n%s", shown)
	}

	// An argument of null is one that the agent left out, as on a node.
	c.Args["state"] = nil
	if again := called(t, c); again != shown {
		t.Errorf("with an argument of null it shows\n%s", again)
	}

	c.Answer = []byte("HTTP/1.1 100 Continue\r\n\r\nHTTP/2 200 \r\ncontent-type: application/json\r\n\r\n" +
		`[{"subject": "No invoice", "note": "for us"}]`)
	shown = called(t, c)
	has(t, shown, "The agent reads:\n", "No invoice", "\nNot shown: whether Acme Desk takes the request, and whether the key may do it\n")
	if strings.Contains(shown, "for us") || strings.Contains(shown, "No answer was given") {
		t.Errorf("it shows more than the file names, or misses the answer:\n%s", shown)
	}
	if _, read, _ := strings.Cut(shown, "The agent reads:\n"); !strings.Contains(read, "[untrusted:") {
		t.Errorf("the answer stands in no fence:\n%s", read)
	}

	c.Answer = []byte("HTTP/1.1 200 Connection established\r\nVia: proxy\r\n\r\nHTTP/1.1 404 Not Found\n\n" + `{"error": {"message": "no such team"}}`)
	has(t, called(t, c), "The agent reads, as a call that wasn't done:\n", "no such team")

	// The level is the one that the call is shown for.
	c.Answer = []byte("HTTP/2 403 \n\n" + `{"error": {"message": "not yours"}}`)
	has(t, called(t, c), "not yours", "Crewlet has you at", "Read")
}

// WHAT AN ADMINISTRATOR IS ASKED is the engine's own question, with that nobody can undo it.
func TestACallThatAsksShowsTheQuestion(t *testing.T) {
	t.Parallel()
	shown := called(t, try.Call{Tool: "refund", Args: map[string]any{"id": "1042"}, Set: []string{"company.region=us"},
		Answer: []byte(`{"refund": "re_1"}`)})
	has(t, shown, "Who has it: agents with the access Answer (answer)", `Asks first: an administrator, each time: "May agent refund order 1042 at Acme Desk?"`,
		"Nobody can undo it.", `{"order":"1042"}`, "The agent reads:\n", "re_1")
}

// WHAT IS MISSING OR WRONG IS SAID AS WHAT TO WRITE, and a secret is never taken.
func TestAWrongCallSaysWhatToWrite(t *testing.T) {
	t.Parallel()
	words := map[string]any{"words": "x"}
	for name, c := range map[string]struct {
		try.Call
		want string
	}{
		"no value for the address": {try.Call{Tool: "find_ticket", Args: words}, "add -set company.region=VALUE"},
		"a secret":                 {try.Call{Tool: "find_ticket", Args: words, Set: []string{"agent.token=abc"}}, "Personal token is a secret"},
		"no such option":           {try.Call{Tool: "find_ticket", Args: words, Set: []string{"company.region=mars"}}, "eu"},
		"no such setting":          {try.Call{Tool: "find_ticket", Args: words, Set: []string{"company.size=1"}}, "no such setting"},
		"no half":                  {try.Call{Tool: "find_ticket", Args: words, Set: []string{"region=eu"}}, "NAME=VALUE"},
		"no such tool":             {try.Call{Tool: "find"}, "find_ticket"},
		"an argument too few":      {try.Call{Tool: "find_ticket"}, "words"},
		"an answer without a status": {try.Call{Tool: "find_ticket", Args: words, Set: []string{"company.region=eu"},
			Answer: []byte("HTTP/1.1\n\n{}")}, "says no status"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			err := c.Show(t.Context(), &out, read(t, desk))
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "abc") {
				t.Errorf("it says %v, want %q\n%s", err, c.want, &out)
			}
		})
	}
	// One that only a query lacks is left out, as a node leaves it, and named.
	has(t, called(t, try.Call{Tool: "find_ticket", Args: words, Set: []string{"company.region=eu"}}),
		"/v1/search?q=x\n", "company.team has no value here, so what it stands in is left out: add -set company.team=VALUE")
}

const given = `X-Desk-Signature: v1=00ff
X-Desk-Time: 2026-01-02T03:04:05Z

{"id": "ev-501", "type": "ticket.given", "at": "2026-01-02T03:04:00Z", "actor": {"id": "u-7", "name": "Cy"},
 "ticket": {"id": "t-81", "subject": "No invoice", "url": "https://eu.desk.example.com/t/81", "body": "Where is it?",
 "assignee": {"id": "u-81"}, "requester": {"id": "c-5"}}}`

func delivered(t *testing.T, file string, r try.Delivery) string {
	t.Helper()
	var out strings.Builder
	if err := r.Show(t.Context(), &out, read(t, file)); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	return out.String()
}

// WHOM A DELIVERY WAKES IS SAID WITH WHY, for each agent that was given, and what an agent
// then reads is the engine's own message.
func TestADeliverySaysWhomItWakesAndWhy(t *testing.T) {
	t.Parallel()
	r := try.Delivery{Raw: []byte(given), Accounts: []string{"ada=u-81", "bob=u-9"}}
	shown := delivered(t, desk, r)
	has(t, shown, "webhook.events[0]: A ticket was given to somebody\n", "id ev-501", "about t-81",
		"Proven: can't be told without company.signing_secret. X-Desk-Signature is there. It says that it was signed at "+
			"2026-01-02T03:04:05Z, and a node takes it for 5 minutes from then.",
		`Wakes ada: "A ticket was given to you", since account u-81 is at ticket.assignee.id`,
		"Doesn't wake bob: the event's `for` finds u-9 nowhere in it", "The agent reads:\n", "Where is it?", "No invoice",
		"Nobody is woken by {company.triage}, which has no value here: add -set company.triage=HANDLE",
		"Not shown: whether Acme Desk sends it like this today")

	named := strings.Replace(desk, "{account: ticket.assignee.id, ", `{mention: ticket.body, as: "@{account}", `, 1)
	mentions := try.Delivery{Raw: []byte(strings.Replace(given, "Where is it?", "@Ada-Acme, where is it?", 1)),
		Accounts: []string{"ada=u-81", "ada=ada-acme", "bob=u-9"}}
	has(t, delivered(t, named, mentions), "since @ada-acme is mentioned at ticket.body")

	r.Raw = []byte(strings.Replace(given, `"id": "u-7"`, `"id": "u-81"`, 1))
	has(t, delivered(t, desk, r), "Doesn't wake ada: account u-81 acted, which is ada, and the event has no tell_author")

	r.Raw = []byte(strings.Replace(given, `"assignee": {"id": "u-81"}, `, "", 1))
	r.Set = []string{"company.triage=bob"}
	has(t, delivered(t, desk, r), `Wakes bob: "Nobody has it", since {company.triage} names bob`, "Doesn't wake ada")

	has(t, delivered(t, desk, try.Delivery{Raw: []byte(given)}), "add -account HANDLE=ID")
	r.Raw = []byte(strings.Replace(given, "ticket.given", "ticket.closed", 1))
	has(t, delivered(t, desk, r), "none of webhook.events, so it wakes nobody")
}

// A PROOF IS NEVER SAID TO HOLD, since nothing here has the secret. That it doesn't is said
// where any secret would fail.
func TestAProofIsRefusedOrLeftOpen(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ old, now, want string }{
		"no signature":      {"X-Desk-Signature: v1=00ff\n", "", "Proven: no, it has no signature in the header X-Desk-Signature"},
		"written otherwise": {"v1=00ff", "00ff", "Proven: no, its signature in the header X-Desk-Signature is not written as v1={hex}"},
		"no time":           {"X-Desk-Time: 2026-01-02T03:04:05Z\n", "", "Proven: no, it does not say when it was signed"},
		"not a time":        {"2026-01-02T03:04:05Z", "noon", "is no time"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw := strings.Replace(given, c.old, c.now, 1)
			has(t, delivered(t, desk, try.Delivery{Raw: []byte(raw), Accounts: []string{"ada=u-81"}}), c.want, "A node refuses it", "Wakes ada")
		})
	}
}

// A RECORDING MAY HOLD THE APP'S REAL TOKEN, in a header or in its address, or the secret
// that a handshake brings. Each is named and never shown.
func TestASecretOfARecordingIsNeverShown(t *testing.T) {
	t.Parallel()
	const real = "whk-Zq81-real-token"
	hmac := desk[strings.Index(desk, "  proof:\n"):strings.Index(desk, "  handshakes:\n")]
	for name, c := range map[string]struct{ proof, first, want string }{
		"in a header":      {`  proof: {kind: token, header: X-Desk-Token, secret: "{company.signing_secret}"}` + "\n", "X-Desk-Token: " + real + "\n", "X-Desk-Token is there"},
		"in the address":   {`  proof: {kind: token, query: key, secret: "{company.signing_secret}"}` + "\n", "POST /hook?key=" + real + " HTTP/1.1\nHost: x\n", "The query value key is there"},
		"by neither of it": {`  proof: {kind: token, header: X-Desk-Token, secret: "{company.signing_secret}"}` + "\n", "Host: x\n", "it has no header X-Desk-Token"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, body, _ := strings.Cut(given, "\n\n")
			shown := delivered(t, strings.Replace(desk, hmac, c.proof, 1), try.Delivery{Raw: []byte(c.first + "\n" + body), Accounts: []string{"ada=u-81"}})
			has(t, shown, c.want, "Wakes ada")
			if strings.Contains(shown, real) {
				t.Errorf("it shows the app's token:\n%s", shown)
			}
		})
	}

	brings := strings.NewReplacer("    signing_secret: {kind: secret, label: Signing secret}\n", "",
		"  steps: [Open the settings.]\n", "  steps: [Open the settings.]\n  keeps:\n    signing_secret: {secret: true}\n",
		"    text: true\n", "    header: X-Desk-Secret\n    keep: signing_secret\n    unsigned: true\n", "when: {type: ping}", "when: {header.X-Desk-Secret: {present: true}}",
		"echo: challenge", "echo: header.X-Desk-Secret").Replace(desk)
	shown := delivered(t, brings, try.Delivery{Raw: []byte("X-Desk-Secret: " + real + "\n\n{}")})
	has(t, shown, "A handshake", "kept as company.signing_secret")
	if strings.Contains(shown, real) {
		t.Errorf("it shows the secret that the handshake brings:\n%s", shown)
	}
	var out strings.Builder
	if err := (try.Delivery{Raw: []byte(given), Set: []string{"company.signing_secret=" + real}}).Show(t.Context(), &out, read(t, brings)); err == nil ||
		!strings.Contains(err.Error(), "it is a secret") || strings.Contains(err.Error()+out.String(), real) {
		t.Errorf("it takes a secret that a handshake keeps: %v\n%s", err, &out)
	}
}

func TestAHandshakeIsShownAsOne(t *testing.T) {
	t.Parallel()
	raw := strings.Replace(given, given[strings.Index(given, "{"):], `{"type": "ping", "challenge": "abc123"}`, 1)
	has(t, delivered(t, desk, try.Delivery{Raw: []byte(raw)}), "A handshake: it tries the address, and wakes nobody.",
		"Once that is told, the node answers as text: abc123")
}

// house is a module whose two products take deliveries, each by a proof and events of its own.
func house(t *testing.T, listen ...string) *module.Definition {
	t.Helper()
	const own = `format: 1
name: house
version: 1.0.0
title: Acme House
summary: A house nobody runs.
category: support
hosts: ["{company.region}.house.example.com"]
products: [house_desk, house_wiki]
company:
  settings:
    region: {kind: choice, label: Region, options: [{value: eu, label: Europe}, {value: us, label: America}]}
  check:
    get: https://{company.region}.house.example.com/up
    as: nobody
`
	const product = `title: Acme NAME
summary: A part of the house nobody runs.
category: support
hosts: ["house.example.com"]
agent:
  settings:
    token: {kind: secret, label: Personal token}
  check:
    get: https://house.example.com/NAME/me
    account: {id: id}
auth:
  agent: {headers: {Authorization: "Bearer {agent.token}"}}
`
	const webhook = `company:
  settings:
    signing_secret: {kind: secret, label: Signing secret}
webhook:
  steps: [Add the address.]
  proof: {kind: token, header: X-NAME-Token, secret: "{company.signing_secret}"}
  id: id
  events:
    - when: {type: NAME.given}
      did: Something of NAME was given
      by: {account: actor, name: actor}
      for: {account: to}
      about: on
`
	products := map[string][]byte{}
	for _, name := range []string{"desk", "wiki"} {
		file := product
		if slices.Contains(listen, name) {
			file += webhook
		}
		products["house_"+name] = []byte(strings.ReplaceAll(file, "NAME", name))
	}
	d, err := module.ParseAll([]byte(own), products)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// ONE PRODUCT'S DELIVERY IS NEVER HELD TO ANOTHER'S PROOF AND EVENTS: where several listen,
// the author says which.
func TestADeliveryIsOfTheProductThatWasNamed(t *testing.T) {
	t.Parallel()
	const raw = "X-wiki-Token: t\n\n" + `{"id": "ev-1", "type": "wiki.given", "actor": "u-7", "to": "u-81", "on": "p-1"}`
	shows := func(d *module.Definition, of string, set ...string) (string, error) {
		var out strings.Builder
		err := (try.Delivery{Raw: []byte(raw), Of: of, Accounts: []string{"ada=u-81"}, Set: set}).Show(t.Context(), &out, d)
		return out.String(), err
	}
	both := house(t, "desk", "wiki")
	shown, err := shows(both, "house_wiki", "base.region=eu")
	if err != nil {
		t.Fatal(err)
	}
	has(t, shown, "Something of wiki was given", "X-wiki-Token is there", "Wakes ada")

	if shown, err = shows(both, "house_desk"); err != nil {
		t.Fatal(err)
	}
	has(t, shown, "it has no header X-desk-Token", "none of webhook.events")

	if shown, err = shows(house(t, "wiki"), ""); err != nil {
		t.Fatal(err)
	}
	has(t, shown, "Something of wiki was given")

	for name, c := range map[string]struct {
		d    *module.Definition
		of   string
		set  []string
		want string
	}{
		"none named":         {both, "", nil, "several that take deliveries: name house_desk or house_wiki before -delivery"},
		"one it hasn't":      {both, "house_shop", nil, "nothing called house_shop that takes deliveries. It has house_desk and house_wiki"},
		"one without a hook": {house(t, "wiki"), "house_desk", nil, "nothing called house_desk that takes deliveries. It has house_wiki"},
		"no hook at all":     {house(t), "", nil, "no webhook"},
		"an unknown half":    {both, "house_wiki", []string{"house.region=eu"}, "company, agent or base (what Acme House asks, which it rests on)"},
	} {
		if shown, err := shows(c.d, c.of, c.set...); err == nil || !strings.Contains(err.Error(), c.want) || shown != "" {
			t.Errorf("%s: it says %v, want %q\n%s", name, err, c.want, shown)
		}
	}
}

// A RECORDING THAT CAN'T BE READ IS REFUSED BY ITS LINE, whose text may be a token.
func TestAWrongRecordingIsRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		r    try.Delivery
		want string
	}{
		"a body alone":   {try.Delivery{Raw: []byte(`{"id": "1"}`)}, "its line 1 is no header line"},
		"no JSON":        {try.Delivery{Raw: []byte("Host: x\n\nhello")}, "it is no JSON"},
		"a broken line":  {try.Delivery{Raw: []byte("POST / HTTP/1.1\nHost: x\nsecret-abc\n\n{}")}, "its line 3 is no header line"},
		"a get":          {try.Delivery{Raw: []byte("GET /hook HTTP/1.1\nHost: x\n\n")}, "no POST"},
		"no account":     {try.Delivery{Raw: []byte(given), Accounts: []string{"ada"}}, "HANDLE=ID"},
		"nobody's alone": {try.Delivery{Raw: []byte(given), To: "ada"}, "no address for each agent"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			err := c.r.Show(t.Context(), &out, read(t, desk))
			if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "abc") {
				t.Errorf("it says %v, want %q\n%s", err, c.want, &out)
			}
		})
	}
}

// WHAT A PROGRAM ANSWERS IS NOT GUESSED AT: the kit that runs one is named.
func TestAProgramsWorkIsLeftToTheKit(t *testing.T) {
	t.Parallel()
	of := strings.Replace(desk, "auth:\n", "program: {protocol: 1}\nauth:\n", 1) + `  close:
    about: Close a ticket.
    by: program
    writes: true
`
	var out strings.Builder
	if err := (try.Call{Tool: "close"}).Show(t.Context(), &out, read(t, of)); err == nil || !strings.Contains(err.Error(), "moduletest") {
		t.Errorf("a program's tool: %v\n%s", err, &out)
	}
	of = strings.Replace(of, "      about: ticket.id\n", "      about: ticket.id\n      fetch: {by: program}\n      facts: {Plan: fetched.plan}\n", 1)
	if err := (try.Delivery{Raw: []byte(given)}).Show(t.Context(), &out, read(t, of)); err == nil || !strings.Contains(err.Error(), "moduletest") {
		t.Errorf("a program's event: %v\n%s", err, &out)
	}
}

// THE GUIDE SHOWS TWO RUNS of its own module, and these are what they print.
func TestTheGuidesRunsAreTrue(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile("../../../docs/guides/writing-an-integration.md")
	if err != nil {
		t.Fatal(err)
	}
	_, file, _ := strings.Cut(string(guide), "\nname: acme_desk\n")
	file, _, _ = strings.Cut(file, "\n```")
	d := read(t, "format: 1\nname: acme_desk\n"+file)
	var out strings.Builder
	if err := (try.Call{Tool: "refund", Args: map[string]any{"order": "1042"}}).Show(t.Context(), &out, d); err != nil {
		t.Fatal(err)
	}
	has(t, out.String(), "Sends: POST https://api.desk.example.com/v1/orders/1042/refund", "{agent.token}", "refund order 1042")
	out.Reset()
	assigned := "X-Desk-Signature: 00ff\n\n" + `{"event": {"id": "e1", "type": "ticket.assigned", "actor": {"id": "u-1"}},
		"ticket": {"id": "t-81", "subject": "No invoice", "assignee": {"id": "u-81"}, "body": "Where is it?"}}`
	if err := (try.Delivery{Raw: []byte(assigned), Accounts: []string{"ada=u-81"}}).Show(t.Context(), &out, d); err != nil {
		t.Fatal(err)
	}
	const line = "\nWakes ada, since account u-81 is at ticket.assignee.id\n"
	if has(t, out.String(), line); !strings.Contains(string(guide), line) {
		t.Errorf("the guide shows another line than %q", line)
	}
}
