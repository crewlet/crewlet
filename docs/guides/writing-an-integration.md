# Writing an Integration

An app that Crewlet doesn't work with yet becomes an integration through a module: a file that says what the app needs, whom its events wake and what an agent can do there, and where a file can't say it, a small program. You write it in a repository of your own, and nothing in the engine changes. A company [installs it](../getting-started/configuration.md#modules) from the store, from an address or as a file.

- [Module Format](../reference/module-format.md) has every key of the file.
- [crewlet/integrations](https://github.com/crewlet/integrations) has Crewlet's own modules. Expo's is a small one to begin from, GitHub's uses nearly everything.

A module is right for an app that agents work in as themselves, or that should wake them. Where agents only need tools and a server for them exists, [`mcp_servers`](tools-and-mcp.md) is enough.

In this guide an *agent* is one of a company's AI colleagues, its [box](../concepts/code-sandbox.md) is where it works, and to *wake* it is to start it on something that happened. A *level* is what it may do at the app, such as Read or Write.

## What the engine does and what you do

The engine keeps the secrets, sends and signs every request, proves and queues every delivery, asks an administrator where one has to agree, and draws every page. A module says what is particular to its app. It never holds a credential, opens a connection or draws anything itself, which is why a company can install one from somebody it doesn't know: before it does, it is shown the hosts, the secrets and what agents will be able to do.

## Get the command

`crewlet module pack` reads a module as an engine does, and names everything that one would refuse, each with its line. It needs no engine and no account, so ask it early and often. The image that is built from every change to `main` has it:

```sh
docker run --rm --pull=always -u "$(id -u):$(id -g)" -v "$PWD:/module" -w /module ghcr.io/crewlet/crewlet:main module pack .
```

Run it in the module's folder. Where this guide says `crewlet module pack .`, that is the line.

## A first module

Where agents work with the company's account and nothing has to wake them, a module is a key and some tools. This one is whole. Save it as `module.yaml` in a folder of its own:

```yaml
format: 1
name: acme_translate
version: 0.1.0
title: Acme Translate
summary: Agents translate texts with the company's account.
category: other
hosts: [api.translate.example.com]

company:
  steps:
    - Create a key under **Account > API keys**.
  settings:
    api_key: {kind: secret, label: API key}
  check:
    get: https://api.translate.example.com/v1/usage

auth:
  company:
    headers: {Authorization: "Bearer {company.api_key}"}

tools:
  translate:
    about: Translate a text. Every character counts against the company's allowance.
    args:
      text: {about: The text to translate}
      to: {about: "The code of the language to translate into, such as de"}
    post: https://api.translate.example.com/v1/translate
    as: company
    writes: false
    json: {text: "{args.text}", target: "{args.to}"}
    answer: {translation: text}
```

- **`as: company` stands in each tool.** Left out, a tool goes out as the agent, which has no sign-in here.
- **`writes: false`** says that this POST changes nothing. Left out, every request but GET and HEAD counts as a change.
- **A place such as `"{args.text}"` goes in quotes.** Without them YAML reads an object, and the module is refused.

Put a `README.md`, a `LICENSE` and a `logo.svg` beside it, and pack it. The file that this writes can be [installed](../reference/cli.md#crewlet-module-add). Of [the reference](../reference/module-format.md) such a module needs [how the file is written](../reference/module-format.md#how-the-file-is-written), [Hosts](../reference/module-format.md#hosts), [Settings](../reference/module-format.md#settings), [Requests](../reference/module-format.md#requests) and [Tools](../reference/module-format.md#tools), and no more.

## A module that is a file

This one gives each agent an account of its own, and a ticket wakes the agent it is given to. It is still only a file:

```yaml
format: 1
name: acme_desk
version: 0.1.0
title: Acme Desk
summary: A ticket given to an agent wakes it, and it answers as itself.
category: support
hosts: [api.desk.example.com]

company:
  steps:
    - Create a key under **Settings > API** in [Acme Desk](https://desk.example.com/settings/api).
  settings:
    api_key: {kind: secret, label: API key}
  keeps:
    team: {label: Team}
    signing_secret: {secret: true, make: token}
  check:
    get: https://api.desk.example.com/v1/team
    keeps: {team: name}

agent:
  steps:
    - Invite a user named **{agent.handle}** and create a token as that user.
  settings:
    token: {kind: secret, label: Token}
  check:
    get: https://api.desk.example.com/v1/me
    account: {id: id, name: login}

auth:
  company:
    headers: {Authorization: "Bearer {company.api_key}"}
  agent:
    headers: {Authorization: "Bearer {agent.token}"}

webhook:
  steps:
    - Under **Settings > Webhooks**, add the address with this secret.
  proof:
    kind: hmac
    header: X-Desk-Signature
    hash: sha256
    value: "{hex}"
    signs: "{body}"
    secret: "{company.signing_secret}"
  id: event.id
  at: event.sent_at
  events:
    - when: {event.type: ticket.assigned}
      did: A ticket was given to you
      do: Answer the customer, or say what you have to know first.
      for: {account: ticket.assignee.id, waits: true}
      by: {account: event.actor.id, name: event.actor.name}
      about: ticket.id
      title: ticket.subject
      link: ticket.url
      text: ticket.body
      whole: true

tools:
  answer:
    about: Answer the customer of a ticket.
    args:
      ticket: {about: The ticket's id}
      body: {about: "The answer, in Markdown"}
    post: https://api.desk.example.com/v1/tickets/{args.ticket}/answers
    json: {body: "{args.body}"}
    answer: {id: answer.id}
  refund:
    about: Give a customer the money of an order back.
    args:
      order: {about: The order's number}
    asks: {for: admin, to: "refund order {args.order}", final: true}
    post: https://api.desk.example.com/v1/orders/{args.order}/refund
```

From it the engine makes:

- **the form** an administrator fills in, with the steps above it, and a second form for each agent;
- **the check** that says whether a credential works, and whose it is. An event names `ticket.assignee.id`, and that is how the engine knows the agent it means;
- **the address** for the app's webhook, and the secret it is proven with;
- **two tools**, `acme_desk_answer` and `acme_desk_refund`. Each call of the second waits until an administrator allows it.

See it work before you have an account at the app. [`crewlet module try`](../reference/cli.md#crewlet-module-try) shows what the file makes of one call or of one recorded delivery, and sends nothing:

```sh
crewlet module try . refund -args '{"order": "1042"}'
crewlet module try . -delivery assigned.txt -account ada=u-81
```

The first prints the request, what the administrator is asked, and `{agent.token}` where the token goes. The second says that Ada is woken, and why:

```
Wakes ada, since account u-81 is at ticket.assignee.id
```

`assigned.txt` is a delivery as the app sent it: its header lines, an empty line and its body. An app often shows its last ones beside the webhook's address. With `-answer FILE`, a call also shows what the agent reads of an answer that the app gave.

## Decide first who the agents are there

| | Where it fits | In the file |
|---|---|---|
| Each agent has an account that a person makes | Few agents, or an app without an API for accounts | `agent.settings` with a `secret`, and `agent.check` with its `account` |
| Each agent has an account that the program makes | The app has service accounts, robots or apps | `agent.access: {by: program}` |
| An administrator chooses for each agent: an account that the program makes, or the company's | Accounts at the app are few, cost money or have to be approved first | `agent.access: {by: program, company: default}` |
| Each agent is a user there, and the company's key signs for all of them | The app takes the user's name or id beside the key | `agent.settings` with that id, `agent.check` with `as: company`, and an `auth.agent` that has the company's key and the id |
| All agents work as the company | The app knows no other account | `as: company` in each tool, and no `agent`, or one with only `access.levels` |

An account of an agent's own is worth the work: the app then shows who did what, an event can name one agent, and turning an agent off ends what only it had.

**Give a module `levels` or `permissions` if the app has them**, least first, since an agent without a level gets the first. Where a person makes the account, `agent.check` needs a `level` too: the path to the account's role in the app's answer. The engine can then say on the agent's row that the account holds more or less than was chosen. List under a level's `is` each role that comes to it.

**Two agents with one account** can't be told apart by an event, so the engine refuses it to the second. Where the app has only one for several of them, `account: {shared: true}` allows it, and no event can then name an agent by its account.

Say in `agent.leaves` what stays at the app of an agent that is turned off. If a credential can be ended by a request, `agent.revoke` sends it.

## Wake the right agent, once

- **`id` is the app's own id of the event**, the same in every try and at every address. An id of the delivery makes each try a new event.
- **`at` is when the event happened**, never when the ticket was opened: an old ticket's new comment is news. A date alone is none. Where the app gives no time, leave `at` out: the engine then takes [the arrival](../reference/module-format.md#webhook).
- **`by` is who acted.** Where the app names nobody in some event, the path finds nothing, and the event still wakes. An agent isn't woken by what it did itself. A build that it started and that failed is news to it all the same: `tell_author: true`. Give the `name` too where the account is an id: an agent is told it of somebody the company doesn't know.
- **`writer` is who wrote `text` as it stands**, who needn't be who acted: some apps open a ticket once more where somebody moves it, and a message that somebody forwards was written by somebody else. An event that brings a text again, as an assignment, an edit or a deletion does, names none, since anybody may have changed it by then. The one that a ticket was written with does.
- **All of a ticket's own text is [`whole: true`](../reference/module-format.md#events)** in every event that brings it, and a comment's never is, also where the comment was changed or deleted.
- **A comment says that it is one**: `comment: true`, or what it is on, `comment: {part: "{file}:{line}"}`. A run at work reads it as its writer's own words, and those of whom it works for before others. Only by a comment, or a message in the chat, does one agent there have another [write an email](../concepts/email.md#writing-first). An edit, an approval and a request for changes are no comments, whatever words come with them.
- **A failed check names its `commit`**, by the whole id. An agent can be at work in several runs, and the one that made the commit is the one to correct it.
- **`about` is an id that stays**, not a title. Events about one thing are handled together.
- **An edit wakes only whom it newly names**: `except` takes the path to who was named before, and `when: {changes.body: {present: true}}` leaves out an edit of something else.
- **A mention is written as the app writes it.** `"@{account}"` holds the account's name, `"<@{id}>"` its id.
- **An event goes to somebody.** Where nobody is named, `{followers: true}` tells the agents that were named in the conversation before or acted in it, and an entry with `otherwise: true` whoever looks after it. A person of the company counts as named.
- **What a message leaves out**, the program can look up: `fetch: {by: program}`.

Replay a few recorded deliveries of the app before you publish. Most mistakes are a path that one kind of event doesn't have.

## Tools an agent can use well

- **Say in `about` what an agent has to know to choose it**, and in each argument what form it takes.
- **`answer` what is needed next**, not the app's whole reply. Of a list, `"[].name"` takes one key of each item and `items` takes the items whole.
- **`asks` for whatever reaches customers, spends money or administers the account**, and set `final` where nobody can undo it.
- **Few tools, each for one thing.** An agent has to read about every one it has. An app's whole API comes as a [server](../reference/module-format.md#servers) or a command in the [box](../reference/module-format.md#box), if the app has one.
- **Name the vendor's own MCP servers that reach the same accounts** under [`replaces`](../reference/module-format.md#replaced-servers). An agent that has one of them gets around `asks` and its own level. A module with neither needs no `replaces`: it would only keep a company from having both.

## When it takes a program

A program is for what the file can't say. Each such place says `by: program`:

| What it does | Where |
|---|---|
| Makes, changes and ends the agents' accounts | `agent.access` |
| Answers a tool that takes several requests, or plans one that asks | `tools.<name>` |
| Sets up the app's webhooks | `webhook.register` |
| Looks up what a delivery leaves out, or has lost ones sent again | `events[].fetch`, `webhook.missed` |
| Checks the setup in more than one request | `company.check`, `agent.check` |
| Says what is at the app | `atlas.parts`, `checks` |
| Shows a change's state and merges it; reads a chat's thread; says which projects a tracker has | `jobs` |

It is WebAssembly for WASI, so [any language that builds to it](#in-another-language) will do. It reads one question, asks the engine for the requests it needs, and writes one answer. [The protocol](https://github.com/crewlet/integrations/blob/main/sdk/protocol.md) has all of them. In Go there is a library for it, which `go mod init` and `go get github.com/crewlet/integrations/sdk/go` bring into the module's folder:

```go
package main

import (
	"context"
	"encoding/json"

	"github.com/crewlet/integrations/sdk/go/module"
)

var program = module.Program{
	Tools: map[string]module.Tool{"find_ticket": findTicket},
}

func main() { module.Serve(program) }

func findTicket(ctx context.Context, run *module.Run, q module.ToolQuestion) (any, error) {
	var args struct {
		Words string `json:"words"`
	}
	if err := json.Unmarshal(q.Args, &args); err != nil {
		return nil, err
	}
	return desk{run.HTTP("agent")}.search(ctx, args.Words)
}
```

`desk` is your own client of the app. `run.HTTP("agent")` is an ordinary `*http.Client` whose requests go out signed as the file's `auth.agent`. The program never sees the token. Go's own `http.DefaultClient` reaches nothing: a program has no network but `run`.

The file has to name what the program answers, and that it brings one:

```yaml
tools:
  find_ticket:
    about: Find tickets by the words in them.
    args:
      words: {about: What to look for}
    by: program
    writes: false

program:
  protocol: 1
```

What the engine holds a program to, and what it leaves to you:

- **A question that only looks may only look.** GET and HEAD pass. A search by POST has to stand in `program.reads`, and only what changes nothing at the app may stand there. A write that is listed as a read goes out without anybody being asked or anything being counted. It belongs in a tool with `writes: true`, or in the plan of one that asks. If the app has a parameter that turns a read into a write, the program has to refuse it. The engine looks right after a save too, and does the work a moment later: say of a webhook that isn't there yet that Crewlet makes it by itself, within minutes, never "once you save".
- **Nothing in memory lasts.** `run.Remember` keeps a value on one node to save requests, and nothing may rest on it.
- **A refusal is for somebody who can act on it**: say what the app said, and what to do. An error says that the module's program failed. So an app that is still busy, once the engine has waited as it asked, is a refusal that says to try again later.
- **An account is read as it is, not as it was made.** Compare all that bounds its rights at each look. Where the app doesn't show something, answer what was last applied, and say so in the README.
- **A credential that can't do what is wanted is `gone`**, as one that the app has no more: a token with a scope too few is replaced and never repaired. Say `gone` for it in `accounts`, and the engine makes another, or asks the person who gave it.
- **A secret of an agent's that the app gives out once**, such as an app's private key, is kept with `once: true`, by the request that brings it: turning the agent off then doesn't forget it. A request keeps all of its values or none.
- **A plan shows all that will change.** The administrator allows exactly that, the engine asks again before it sends anything, and a plan that differs by then is void. Judge a bulk request by its worst item.
- **An empty scope is everything**, as its `empty` text says to the person.
- **What a plan adds to a day's spending may not grow while a person reads it**: a plan that adds more than what they allowed is void. A budget for a whole run costs more a day with less time left, so count whole days, and the days of the schedule alone.

### A webhook whose secret the app makes

Most apps make the secret themselves and show it once, in the answer that creates the webhook. The file says that the program brings it, and proves deliveries with it:

```yaml
company:
  keeps:
    webhook: {label: Webhook, by: program}
    signing_secret: {secret: true, by: program}

webhook:
  register: {by: program}
  proof:
    kind: hmac
    header: X-Desk-Signature
    hash: sha256
    value: "{hex}"
    signs: "{body}"
    secret: "{company.signing_secret}"
```

The program names the secret's place before it sends the request. The engine takes the secret out of the answer and seals it, and the program reads `[withheld]` there:

```go
keeps, secret := module.Keep(ctx, "company.signing_secret", "webhook.secret")
made, err := app.createWebhook(keeps, q.Address)
if err != nil {
	return module.WebhookAnswer{}, err
}
if err := secret.Err(); err != nil {
	// Nobody has the secret, so nothing this webhook sends could be proven.
	return module.WebhookAnswer{}, errors.Join(err, app.deleteWebhook(ctx, made.ID))
}
return module.WebhookAnswer{Keep: map[string]string{"webhook": made.ID}}, nil
```

- **The engine asks again and again**, so look first for the webhook whose id you kept, and make none beside it.
- **One without its secret is no use**: where `q.Company.Has("signing_secret")` is false, delete the webhook that is there and make another.
- **`once` isn't for this.** It is an agent's alone. The company's secret stays until the connection goes.

Where the app lets you choose the secret, have the engine make it (`make: token`), and write it into the request with `module.Secret`.

### What an app may need besides

| The app | Say it in |
|---|---|
| lets a person of the company sign in instead of giving a key | [`sign_in`](../reference/module-format.md#kept-values) in the file |
| renews a token with a refresh token that works once | [`issued` with `next`](../reference/module-format.md#kept-values) in the file |
| wants a person on its own pages for each agent, to make an app or let it in | a [`trip`](https://github.com/crewlet/integrations/blob/main/sdk/protocol.md#trip). Some apps send the person back without its state: the engine then asks for `accounts`, which has to find what they did |
| gives its products one account for an agent | [`beside`](https://github.com/crewlet/integrations/blob/main/sdk/protocol.md#accounts), which says where else the agent is on, so that turning it off in one leaves the others. Give the account the same `id` at each: by that the dashboard tells people which accounts they must not delete |
| has MCP servers of its own for some connections alone | [`only`](../reference/module-format.md#servers) of a server |
| fills a draft and publishes it at the end | a [`staged` plan with `undo`](https://github.com/crewlet/integrations/blob/main/sdk/protocol.md#a-call-that-is-done-whole-or-not-at-all). `undo` throws the draft away. It can't take back what was published, so only the last write may take effect |

### In another language

There is a library for Go alone. A program in another language speaks [the protocol](https://github.com/crewlet/integrations/blob/main/sdk/protocol.md) itself, and [two examples](https://github.com/crewlet/integrations/tree/main/sdk/examples) show how, with what builds each of them into its one file:

| | Built by | The program | One run |
|---|---|---|---|
| TypeScript | [Javy](https://github.com/bytecodealliance/javy), after `esbuild` | 1.4 MB | 13 ms |
| Python | [py2wasm](https://pypi.org/project/py2wasm/), with Python 3.11 | 27 MB | 40 ms |

A run is one call of a tool that reads 200 KB in two requests, on a node where the module is loaded, without the time the app takes. Three things that the library does for a program in Go are left to one in another language:

- **Standard output is the conversation with the engine.** `console.log` in TypeScript and `print` in Python write there, and one stray line ends the run. Send a `log` line, or write to standard error.
- **A long answer comes in pieces** of at most 64 KiB, and the program asks for each further one.
- **Requests go side by side** only where the program writes all of them before it reads an answer. The answers come in any order, and at most 32 may be open at once.

## Several products

An app with several products that a company wants one by one, such as an advertising and an analytics product behind one sign-in, stays one module. Each product has [a file of its own](../reference/module-format.md#products) with its own settings, agents, events and tools, and they share the connection.

## Test it

[`crewlet module try`](../reference/cli.md#crewlet-module-try) shows what the file does alone, and with `-answers` it runs your built program against answers that you recorded:

```sh
crewlet module try . find_ticket -args '{"words": "invoice"}' -answers recorded
```

It names each request that has no recorded answer yet. For tests that stay, the library's test kit, `moduletest`, plays the engine by your `module.yaml` against a stand-in for the app:

```go
func TestFindTicket(t *testing.T) {
	app := http.NewServeMux()
	app.HandleFunc("GET api.desk.example.com/v1/search", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `[{"id": "t-81", "subject": "No invoice"}]`)
	})
	engine := moduletest.New(t, "module.yaml", program, app)
	engine.Agents["ada"] = &moduletest.Agent{Given: module.Values{"token": "adas-token"}}

	got, err := engine.Tool("ada", "find_ticket", map[string]any{"words": "invoice"})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(got)
}
```

Then build it and pack it. `crewlet module pack` compiles the program too, and refuses one that no node could run:

```sh
GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -ldflags="-s -w" -o module.wasm .
crewlet module pack .
```

Add the file it writes to a test company, under **Company › Integrations › Add integration › Add one from an address or a file** or with [`crewlet module add`](../reference/cli.md#crewlet-module-add), and connect it to a real account: turn an agent on and off, wake it, and call each tool. A recorded answer can't show what the app does today.

## Publish it

A package holds `module.yaml`, `README.md`, `LICENSE`, `logo.svg`, and `module.wasm` and `products/` where it has them. The logo is one SVG drawing of at most 256 KiB that needs no other file, is recognisable at 20 pixels and stands on a light and on a dark page. The first line of `LICENSE` names the licence, and the store shows it.

1. **Write the README** for whoever decides on installing it: what agents can do, what a person has to do at the app, what stays there, and what the module can't do. Say whether it has been tried with a real account.
2. **Publish it** where anyone can download it. With [the Hub's action](https://github.com/crewlet/hublet#2-publish-it) in your repository, each version tag you push publishes it in your GitHub account, where the Hub looks for it. To any other container registry, push it with [`crewlet module push`](../reference/cli.md#crewlet-module-push): people install it from there by its address, and the Hub can't list it. A published version keeps its bytes, so any change is a new `version`.
3. **List it on [Crewlet Hub](https://hub.crewlet.com)**, if you want others to find it, by sending [its form](https://github.com/crewlet/hublet/issues/new?template=integration.yml) once. Crewlet then offers it on the Integrations page, and finds its later versions there.

A company that has it installed is asked again when a new version can do or reach something more. An app that retires the API you call needs a new version of the module, never of Crewlet: name the day under [`retires`](../reference/module-format.md#retirements), and every company that has the module is told in time.
