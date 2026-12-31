// Package moduletest is a made-up module, for the tests of what meets one.
package moduletest

import (
	"context"
	_ "embed"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
)

// Desk is a module of a support desk nobody runs: a setting of every kind, a
// secret the engine makes, a check, a webhook and a tool. Its requests go to the
// address the company gives, which a test's own server may have.
//
//go:embed desk.yaml
var Desk string

// Robots is a module of a service whose program makes each agent an account: levels, a
// scope, permissions beside them, and a token that only the engine keeps.
//
//go:embed robots.yaml
var Robots string

// Hub is a module of a code hub whose program gives each agent an app: permissions one by
// one, a scope, and a token the engine fetches with both.
//
//go:embed hub.yaml
var Hub string

// Visits is the robots' service where a person makes each robot and approves it: two trips,
// the first of which brings the token, to pages at a host of their own.
func Visits() string {
	return strings.NewReplacer("\nprogram:\n", `
pages:
  robots: {label: Robots, url: "https://console.robots.example.com/robots"}

program:
`, "    rotates: true\n", `    rotates: true
    trips:
      create: {by: program, label: Create the robot at Acme}
      approve: {by: program, label: Approve the robot at Acme}
`).Replace(Robots)
}

// Shared is the robots' service where an agent may work as the company, as use says: default or
// allowed. No agent has a permission beside its level, which nobody could hold one to there.
func Shared(use string) string {
	return strings.NewReplacer("    by: program\n    levels:\n", "    by: program\n    company: "+use+"\n    levels:\n",
		`    grants:
      whole: every project it reaches
      account: the whole account
      permission: a permission of the robot's, such as logs.read
      refusal: 403 and the name of the permission
`, "").Replace(Robots)
}

// Club is a module whose requests go out as whoever of the company signed in at the vendor,
// with a level for its agents that needs more of that sign-in.
//
//go:embed club.yaml
var Club string

// Forge is a module of a code host nobody runs, whose program reads the company's merge
// requests there, and whose webhook tells of one that ended.
//
//go:embed forge.yaml
var Forge string

// Lounge is a module of a chat nobody runs, which a company's people and its agents talk
// in: it shows there that an agent works, and its program reads what was said in a thread.
//
//go:embed lounge.yaml
var Lounge string

// LoungeMessages is where [LoungeLinked] has its messages.
const LoungeMessages = "https://{agent.site.workspace}.lounge.example.com/archives/{channel}/{message}"

// LoungeLinked is the [Lounge] whose program keeps the address of the workspace an agent is in, and whose
// file says where a message is there.
func LoungeLinked() string {
	return strings.NewReplacer("  check: {by: program}\n", "", "agent:\n  settings:\n", `agent:
  keeps:
    site: {label: Workspace, by: program, pattern: "https://(?P<workspace>[^/]+)\\.lounge\\.example\\.com/"}
  access:
    by: program
    grants: {whole: the whole workspace, account: the whole account, refusal: "403"}
    changes: {create: ["Create {account}"]}
  settings:
`, "jobs:\n  chat:\n", "jobs:\n  chat:\n    messages: \""+LoungeMessages+"\"\n").Replace(Lounge)
}

// LoungeOfAcme is a module called acme whose one product is the [Lounge], and which says
// for it how the vendor knows people.
func LoungeOfAcme() string {
	about, rest, _ := strings.Cut(Lounge, "program:\n")
	_, about, _ = strings.Cut(about, "version: 1.0.0\n")
	people, rest, _ := strings.Cut(rest, "company:\n")
	return Bundle("format: 1\nname: acme\nversion: 1.0.0\ntitle: Acme\nsummary: The company's account at Acme.\n"+
		"category: chat\nproducts: [lounge]\n\nprogram:\n"+people, map[string]string{"lounge": about + "company:\n" + rest})
}

// Shelf is a module of a wiki nobody runs, whose program searches the company's pages and
// hands over those of a space, and whose webhook tells of one that is another than it was.
//
//go:embed shelf.yaml
var Shelf string

// Backlog is the desk as an app that keeps work: each ticket is an item, with a page of
// its own.
func Backlog() string {
	return strings.Replace(Desk, "      about: ticket.id\ntools:\n", `      about: ticket.id
      work: {id: ticket.id}
jobs:
  tracker: {items: "{company.url}/tickets/{key}"}
tools:
`, 1)
}

// Apps is the robots' service where each robot is an app, with a webhook of its own whose
// secret comes with the robot. Beside those the company has one. The program registers them all.
func Apps() string {
	return strings.NewReplacer("  check: {by: program}\n", `  keeps:
    hook: {secret: true, make: token}
  check: {by: program}
`, "secret: true, by: program}\n", `secret: true, by: program}
    hook: {label: Webhook secret, secret: true, by: program}
`, "\nauth:\n", `
webhook:
  address: [agent, company]
  register: {by: program}
  proof:
    kind: hmac
    header: X-Robots-Signature
    hash: sha256
    value: "sha256={hex}"
    signs: "{body}"
    secret: {agent: "{agent.hook}", company: "{company.hook}"}
  missed: {by: program, horizon: 72h}
  id: header.X-Robots-Delivery
  events:
    - when: {type: comment}
      did: Somebody named you
      do: Answer the comment if it asks you something.
      for: {mention: text, as: "@{account}", because: You were named, waits: true}
      by: by
      about: on
      text: text
    - when: {type: run}
      did: A run failed
      for: {account: "for[]", because: The run was yours}
      by: nobody
      about: on

auth:
`).Replace(Robots)
}

// Pasted is the robots' service where a person makes each robot and pastes its token, and the
// program only looks at the account.
func Pasted() string {
	head, rest, _ := strings.Cut(Robots, "\nagent:\n")
	_, access, _ := strings.Cut(rest, "    levels:\n")
	access, _, _ = strings.Cut(access, "    rotates: true\n")
	_, auth, _ := strings.Cut(rest, "\nauth:\n")
	return head + "\nagent:\n  settings:\n    token: {kind: secret, label: Token}\n  check: {by: program}\n  access:\n    levels:\n" +
		access + "\nauth:\n" + auth
}

// Hooked is [Pasted] with a webhook of each robot's own that the program registers, and knows by
// its number. The engine makes the secret.
func Hooked() string {
	const token, auth = "    token: {kind: secret, label: Token}\n", "\nauth:\n"
	return strings.NewReplacer(token, token+`  keeps:
    hook: {secret: true, make: token}
    number: {label: Webhook, by: program}
`, auth, `
webhook:
  address: agent
  register: {by: program}
  proof: {kind: token, header: X-Robots-Token, secret: "{agent.hook}"}
  id: id
  events: [{when: {type: run}, did: A run failed, for: {addressee: true}, by: nobody, about: on}]
`+auth).Replace(Pasted())
}

// Suite is a module with two products, and a session of the company's that both would sign
// in with: one whose program makes each agent an account, and one without a part in it.
func Suite() string {
	return Bundle(suite, map[string]string{"suite_mail": Mail, "suite_ads": Ads})
}

// Mail and Ads are the files of the suite's products.
var (
	//go:embed suite.yaml
	suite string
	//go:embed suite_mail.yaml
	Mail string
	//go:embed suite_ads.yaml
	Ads string
)

// Clubs is the [Club] with two products: its bar, which goes out with whoever signed in to
// the club, and its shop, which somebody signs in to for itself, as the club's app.
func Clubs() string {
	return Bundle(strings.Replace(Club, "\nhosts:", "\nproducts: [club_bar, club_shop]\nhosts:", 1),
		map[string]string{"club_bar": bar, "club_shop": shop})
}

var (
	//go:embed club_bar.yaml
	bar string
	//go:embed club_shop.yaml
	shop string
)

// bundled begins the file of a product in a [Bundle], and its name follows. It is a line of
// YAML that says nothing.
const bundled = "\n#### "

// Bundle is a module's file with its products', by name, as [Packages] has them.
func Bundle(file string, products map[string]string) string {
	for _, name := range slices.Sorted(maps.Keys(products)) {
		file += bundled + name + "\n" + products[name]
	}
	return file
}

// Unbundled is what [Bundle] was made of.
func Unbundled(bundle string) (file []byte, products map[string][]byte) {
	parts := strings.Split(bundle, bundled)
	products = map[string][]byte{}
	for _, part := range parts[1:] {
		name, body, _ := strings.Cut(part, "\n")
		products[name] = []byte(body)
	}
	return []byte(parts[0]), products
}

// Refunds is the desk whose agents have the levels read and operate, with a tool from
// the second on, refund, whose every call an administrator allows.
func Refunds() string {
	file := strings.Replace(Desk, "\nagent:\n", `
agent:
  access:
    levels:
      - {value: read, label: Read, is: viewer}
      - {value: operate, label: Operate, is: editor}
`, 1)
	file = strings.Replace(file, "    account: {id: id}\n", "    account: {id: id}\n    level: roles[].name\n", 1)
	return file + `  refund:
    about: Give a customer their money back.
    from: operate
    args: {ticket: {about: The ticket}, note: {about: What the customer reads, optional: true}}
    asks: {for: admin, to: "refund ticket {args.ticket}", final: true}
    post: "{company.url}/api/tickets/{args.ticket}/refunds"
    json: {note: "{args.note}"}
`
}

// Moves is the desk that gives refunds, and whose program plans how tickets move to
// another desk: what an administrator is asked about each time is the program's to say.
func Moves() string {
	return strings.Replace(Refunds(), "\nhosts:", "\nprogram: {protocol: 1}\nhosts:", 1) + `  move:
    about: Move tickets to another desk.
    args: {tickets: {about: Which, kind: list}}
    from: operate
    by: program
    asks: {for: admin}
`
}

// Budgets is the desk whose program plans what a campaign may spend in a day, in an ad
// account whose spending the company limits.
func Budgets() string {
	return strings.Replace(Desk, "\nhosts:", `
program: {protocol: 1}
spend:
  account:
    label: Ad account
    hint: "The number after **act_** in the address of the desk's ads."
    example: act_1234567890
    shape: {pattern: "act_[0-9]{1,20}", says: act_ and a number}
  note: Acme Desk may spend more than a daily budget on a single day.
hosts:`, 1) + `  set_budget:
    about: Set what a campaign may spend in a day.
    args: {campaign: {about: Which}, amount: {about: "What a day may cost, as 60.00"}}
    by: program
    asks: {for: spend}
`
}

// Pictures is the desk whose program plans how a ticket gets a picture: a file that the
// agent names, sent once an administrator allows it.
func Pictures() string {
	return strings.Replace(Desk, "\nhosts:", "\nprogram: {protocol: 1}\nhosts:", 1) + `  attach:
    about: Attach a picture to a ticket.
    args: {ticket: {about: Which}, picture: {about: What it shows, kind: file}, more: {about: More of them, kind: files, optional: true}}
    by: program
    asks: {for: public}
`
}

// Silent is the desk without its webhook, and without what only that uses.
func Silent() string {
	before, rest, _ := strings.Cut(Desk, "\nwebhook:\n")
	_, tools, _ := strings.Cut(rest, "\ntools:\n")
	var kept []string
	for line := range strings.Lines(before) {
		if key := strings.TrimSpace(line); !strings.HasPrefix(key, "triage:") && !strings.HasPrefix(key, "signing_secret:") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "") + "\ntools:\n" + tools
}

// Cloud is a module of a cloud that stores no key of a company's: agents sign in there with
// keys the engine makes, which a text that a person runs has the cloud trust.
//
//go:embed cloud.yaml
var Cloud string

// Digest is what a document pins the desk's package by.
const Digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// Installed is the part of a company's document that installs the desk.
const Installed = `modules:
  desk: {source: ghcr.io/acme/crewlet-desk, version: 1.0.0, digest: "` + Digest + `"}
`

// ConnectDesk installs the desk in c and connects c to it, for a company that a test makes
// without a document.
func ConnectDesk(c *config.Company) {
	c.Modules = map[string]config.Module{"desk": {Source: "ghcr.io/acme/crewlet-desk", Version: "1.0.0", Digest: Digest}}
	c.Integrations.Connections = map[string]config.Connection{"desk": {}}
	if err := c.AttachModules(context.Background(), Packages{Digest: Desk}); err != nil {
		panic(err)
	}
}

// InstalledSuite is [Installed] for the suite in the desk's place.
const InstalledSuite = `modules:
  suite: {source: ghcr.io/acme/crewlet-suite, version: 1.0.0, digest: "` + Digest + `"}
`

// Packages are the definitions a node has the packages of, each by its digest: a module's
// file, or a [Bundle].
type Packages map[string]string

// read holds each file's definition, which so stays the same one from revision
// to revision, as a node's own does.
var read sync.Map

// Definition reads one, and fails for a package that is not there.
func (p Packages) Definition(_ context.Context, _ string, m config.Module) (*module.Definition, error) {
	file, ok := p[m.Digest]
	if !ok {
		return nil, errors.New("no node has this package")
	}
	if held, ok := read.Load(file); ok {
		return held.(*module.Definition), nil
	}
	d, err := module.ParseAll(Unbundled(file))
	if err != nil {
		return nil, err
	}
	held, _ := read.LoadOrStore(file, d)
	return held.(*module.Definition), nil
}

// Keep has nothing to do for a package that is there, and fails for another.
func (p Packages) Keep(ctx context.Context, modules map[string]config.Module) error {
	for name, m := range modules {
		if _, err := p.Definition(ctx, name, m); err != nil {
			return err
		}
	}
	return nil
}
