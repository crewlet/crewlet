# Writing an Integration

An app that Crewlet doesn't work with yet becomes an integration through a module: a file that says what the app needs, whom its events wake and what an agent can do there, and where a file can't say it, a small program. You write it in a repository of your own, and nothing in the engine changes. A company [installs it](../getting-started/configuration.md#modules) from the store, from an address or as a file.

- [Module Format](../reference/module-format.md) has every key of the file.
- [crewlet/integrations](https://github.com/crewlet/integrations) has Crewlet's own modules. Expo's is a small one to begin from, GitHub's uses nearly everything.

A module is right for an app that agents work in as themselves, or that should wake them. Where agents only need tools and a server for them exists, [`mcp_servers`](tools-and-mcp.md) is enough.

## What the engine does and what you do

The engine keeps the secrets, sends and signs every request, proves and queues every delivery, asks an administrator where one has to agree, and draws every page. A module says what is particular to its app. It never holds a credential, opens a connection or draws anything itself, which is why a company can install one from somebody it doesn't know: before it does, it is shown the hosts, the secrets and what agents will be able to do.

## A module that is a file

This is a whole module. Save it as `module.yaml` in a folder of its own.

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
      writer: ticket.customer.email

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

## Decide first who the agents are there

| | Where it fits | In the file |
|---|---|---|
| Each agent has an account that a person makes | Few agents, or an app without an API for accounts | `agent.settings` with a `secret`, and `agent.check` with its `account` |
| Each agent has an account that the program makes | The app has service accounts, robots or apps | `agent.access: {by: program}` |
| An administrator chooses for each agent: an account that the program makes, or the company's | Accounts at the app are few, cost money or have to be approved first | `agent.access: {by: program, company: default}` |
| All agents work as the company | The app knows no other account | Nothing but `access.levels` under `agent` |

An account of an agent's own is worth the work: the app then shows who did what, an event can name one agent, and turning an agent off ends what only it had. Give every module `levels` or `permissions` if the app has them, least first, since an agent without a level gets the first.

Say in `agent.leaves` what stays at the app of an agent that is turned off. If a credential can be ended by a request, `agent.revoke` sends it.

## Wake the right agent, once

- **`id` is the app's own id of the event**, the same in every try and at every address. An id of the delivery makes each try a new event.
- **`at` is when the event happened**, never when the ticket was opened: an old ticket's new comment is news.
- **`by` is who acted.** An agent isn't woken by what it did itself. A build that it started and that failed is news to it all the same: `tell_author: true`. Give the `name` too where the account is an id: an agent is told it of somebody the company doesn't know.
- **A comment says that it is one**: `comment: true`, or what it is on, `comment: {part: "{file}:{line}"}`. A run at work reads it as its writer's own words, and those of whom it works for before others. An edit, an approval and a request for changes are no comments, whatever words come with them.
- **A failed check names its `commit`**, by the whole id. An agent can be at work in several runs, and the one that made the commit is the one to correct it.
- **`about` is an id that stays**, not a title. Events about one thing are handled together.
- **An edit wakes only whom it newly names**: `except` takes the path to who was named before, and `when: {changes.body: {present: true}}` leaves out an edit of something else.
- **A mention is written as the app writes it.** `"@{account}"` holds the account's name, `"<@{id}>"` its id.
- **An event goes to somebody.** Where nobody is named, `{followers: true}` tells those who were in the conversation, and an entry with `otherwise: true` whoever looks after it. A person of the company counts as named.
- **What a message leaves out**, the program can look up: `fetch: {by: program}`.

Replay a few recorded deliveries of the app before you publish. Most mistakes are a path that one kind of event doesn't have.

## Tools an agent can use well

- **Say in `about` what an agent has to know to choose it**, and in each argument what form it takes.
- **`answer` what is needed next**, not the app's whole reply.
- **`asks` for whatever reaches customers, spends money or administers the account**, and set `final` where nobody can undo it.
- **Few tools, each for one thing.** An agent has to read about every one it has. An app's whole API comes as a [server](../reference/module-format.md#servers) or a command in the [box](../reference/module-format.md#box), if the app has one.
- **Name the vendor's own MCP servers that reach the same accounts** under [`replaces`](../reference/module-format.md#replaced-servers). An agent that has one of them gets around `asks` and its own level.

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

It is WebAssembly for WASI, so [any language that builds to it](#in-another-language) will do. It reads one question, asks the engine for the requests it needs, and writes one answer. [The protocol](https://github.com/crewlet/integrations/blob/main/sdk/protocol.md) has all of them. In Go there is a library for it:

```go
package main

import (
	"context"
	"encoding/json"

	"github.com/crewlet/integrations/sdk/go/module"
)

func main() {
	module.Serve(module.Program{
		Tools: map[string]module.Tool{"find_ticket": findTicket},
	})
}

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

`run.HTTP("agent")` is an ordinary `*http.Client` whose requests go out signed as the file's `auth.agent`. The program never sees the token.

What the engine holds a program to, and what it leaves to you:

- **A question that only looks may only look.** GET and HEAD pass. A search by POST has to stand in `program.reads`. If the app has a parameter that turns a read into a write, the program has to refuse it.
- **Nothing in memory lasts.** `run.Remember` keeps a value on one node to save requests, and nothing may rest on it.
- **A refusal is for somebody who can act on it**: say what the app said, and what to do. An error is for a fault of the module's or the app's.
- **An account is read as it is, not as it was made.** Compare all that bounds its rights at each look. Where the app doesn't show something, answer what was last applied, and say so in the README.
- **A secret that the app gives out once** is kept with `once: true`, by the request that brings it. A request keeps all of its values or none.
- **A plan shows all that will change.** The administrator allows exactly that, the engine asks again before it sends anything, and a plan that differs by then is void. Judge a bulk request by its worst item.
- **An empty scope is everything**, as its `empty` text says to the person.
- **What a plan adds to a day's spending may not grow while a person reads it**: a plan that adds more than what they allowed is void. A budget for a whole run costs more a day with less time left, so count whole days, and the days of the schedule alone.

### In another language

There is a library for Go alone. A program in another language speaks [the protocol](https://github.com/crewlet/integrations/blob/main/sdk/protocol.md) itself, and [two examples](https://github.com/crewlet/integrations/tree/main/sdk/examples) show how, with what builds each of them into its one file:

| | Built by | The program | One run |
|---|---|---|---|
| TypeScript | [Javy](https://github.com/bytecodealliance/javy), after `esbuild` | 1.4 MB | 13 ms |
| Python | [py2wasm](https://pypi.org/project/py2wasm/), with Python 3.11 | 27 MB | 40 ms |

A run is one call of a tool that reads 200 KB in two requests, on a node where the module is loaded, without the time the app takes. Two things that the library does for a program in Go are left to one in another language:

- **A long answer comes in pieces** of at most 64 KiB, and the program asks for each further one.
- **Requests go side by side** only where the program writes all of them before it reads an answer. The answers come in any order.

## Several products

An app with several products that a company wants one by one, such as an advertising and an analytics product behind one sign-in, stays one module. Each product has [a file of its own](../reference/module-format.md#products) with its own settings, agents, events and tools, and they share the connection.

## Test it

Test a program without the app and without an engine. The library's test kit, `moduletest`, plays the engine by your `module.yaml` against a stand-in for the app:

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

Then pack it. `crewlet module pack` reads the file as an engine does, and refuses what one would refuse:

```sh
GOOS=wasip1 GOARCH=wasm go build -trimpath -buildvcs=false -ldflags="-s -w" -o module.wasm .
crewlet module pack .
```

Add the file it writes to a test company, under **Company › Integrations › Add integration › Add one from an address or a file** or with [`crewlet module add`](../reference/cli.md#crewlet-module-add), and connect it to a real account: turn an agent on and off, wake it, and call each tool. A recorded answer can't show what the app does today.

## Publish it

A package holds `module.yaml`, `README.md`, `LICENSE`, `logo.svg`, and `module.wasm` and `products/` where it has them.

1. **Write the README** for whoever decides on installing it: what agents can do, what a person has to do at the app, what stays there, and what the module can't do. Say whether it has been tried with a real account.
2. **Push it** to a public container registry with [`crewlet module push`](../reference/cli.md#crewlet-module-push). A published version keeps its bytes, so any change is a new `version`.
3. **List it in the store**, if you want others to find it, with [a pull request](https://github.com/crewlet/integrations/blob/main/store/README.md).

A company that has it installed is asked again when a new version can do or reach something more. An app that retires the API you call needs a new version of the module, never of Crewlet: name the day under [`retires`](../reference/module-format.md#retirements), and every company that has the module is told in time.
