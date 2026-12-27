# Agents' Email

The settings that give every agent an email address at the company's own mail domain. Email runs inside the engine: there is no mail service beside it, and no person between an agent and whoever writes to it ([ADR-3915](https://github.com/crewlet/crewlet/blob/main/adr/3915-agents-email-runs-inside-the-engine-and-no-person-stands-in-between.md)).

**This version of Crewlet can't run email yet**, so it refuses `email.enabled: true`: no agent has an address, and nothing takes or sends an email. Every other setting can be written before that, and is held to its rules.

```yaml
email:
  enabled: false
  domain: agents.example.com
  server_name: mx.agents.example.com
  contact: https://example.com/contact
  postmaster: maya
  checks:
    model: fleet:strong
    second_model: other
    token_budget: {day: 10000000}
    never_send: |
      Prices we have not published.
  budget:
    received: {day: 200, month: 4000}
    sent: {day: 1000}
  seat_budget:
    sent: {day: 100}
```

[The settings reference](../getting-started/configuration.md#agents-email) has the bounds of each. A company that writes no `email` block has email off.

## An address

An agent's address is its handle at `domain`: `maya@agents.example.com`. People have none here and keep the email they have. The `email` field of an agent's own block is a label for commits and outside apps, never this address.

`domain` is best a subdomain that carries no other mail: all mail to a domain goes to the mail server it names, so with `example.com` itself the mail of the company's people would come here too. That server has a name of its own, `server_name`.

Some names have a meaning of their own at a mail domain, so while email is on no agent may have the handle `postmaster`, `abuse`, `mailer-daemon`, `noreply` or `engine`. What is written to `postmaster` and `abuse` is read by the agent `postmaster` names.

`contact` is where somebody turns when their email went wrong. It is a page on the web, or an address some other mail server takes mail for, since the agents' own is what didn't work.

## The checks

Fixed rules come first, those against spam among them. Then `checks.model` reads every email, in and out, before it goes any further. One that comes in is refused only where `checks.second_model` agrees, so one model alone turns nobody away. Each is an entry or a [fleet](llm-fleets.md) on a harness that runs with [no tool of its own](../getting-started/configuration.md#ask-crewlet), and the two share no entry. What tricks one model often tricks others from the same maker, so two models of one maker bring a warning.

The checks make it rare that words in an email trick an agent. They can't rule it out, and an agent with email has every tool it always has.

`checks.never_send` says in the company's own words what must never leave. The check of each email that goes out reads it.

`checks.token_budget` is a [token budget](../getting-started/configuration.md#token-budgets) for the two checks together. The company's own budget holds as well.

## Email budgets

An email budget counts emails, not tokens, in the calendar windows of a token budget. An email that comes in counts once it has passed the spam rules, so spam uses up nobody's share. One that goes out counts once, however often its delivery is tried.

| | Received | Sent |
|---|---|---|
| The company, `budget` | 200 a day | 1000 a day |
| Each agent, `seat_budget` | no limit | 100 a day |

These hold where nothing is written. An agent is held to its own budget and to the company's. What its role's `email_budget` says takes the place of `seat_budget` for that agent.

A direction that is left out keeps its default, which for a role's `email_budget` is what `seat_budget` says. One that is written replaces it whole: `sent: {month: 2000}` sets no limit for a day, and `sent: {}` sets none at all.

## What opens an email

The engine opens no email itself. It starts its own binary again for that ([`crewlet email-worker`](../reference/cli.md)): one process finds out who wrote an email and what proves it, another what it says, and one more hands an agent's email to the other mail server. Every email gets new ones, so no two strangers meet in one.

Such a process holds no key, no password and nothing of the engine's environment. Before it reads a word it gives up all files, new connections and starting programs, and it doesn't run where one of them still works. The engine asks the DNS for it, opens the connection a delivery goes over, and believes nothing it says that could not be so. A fault in the code that reads emails is then one in a process that reaches nothing.

It takes Linux 5.13 or newer with Landlock switched on, and no right that a container doesn't have. On any other machine, macOS among them, no email is opened.

| | At most |
|---|---|
| Emails worked on at the same time | 2 |
| Memory to open an email | 512 MiB |
| Memory to deliver one | 256 MiB |
| Processor time for either | 10 seconds |

A process takes some 20 MiB more to start. The heaviest known email takes 330 MiB in all, and a delivery 40. An email whose proof waits for a DNS server isn't worked on meanwhile, so somebody whose DNS servers say nothing holds up nobody else's.

An email that brings its process down, or needs more than that, is refused, since it would do the same each time. A process that the machine can't start, or kills, is no fault of the email's, so its sender is asked to come again later.

## Turning it on

Only an [administrator](identity-and-access.md#what-admin-runs) changes these settings, a role's `email_budget` included, and no agent can. [Ask Crewlet](assistant.md) can prepare the change for an administrator to approve.

`enabled: true` asks for `domain`, `server_name`, `contact`, `postmaster` and both models, and a [fleet with no members](llm-fleets.md#a-fleet-with-no-members) is no model. It also asks that no agent's commands can run on the engine's own machine: `run_in: direct` is refused on every model entry an agent may run on, and as the default, since an agent with email reads what strangers write. [`crewlet validate`](../reference/cli.md) and every `/config` write name all that stands in the way at once, each at its own setting.
