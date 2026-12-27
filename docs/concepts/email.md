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

Fixed rules come first, those against spam among them. Then a model reads every email, in and out, before it goes any further. It has no tool and no memory, sees only what Crewlet shows it, and answers one question with one word of a short list. Anything else is no answer, and without one an email waits: it is neither let in nor sent.

**An email that comes in** is fine, spam or an attack. An attack tries to make the agent do what its writer has no right to: it gives orders to an AI, plays somebody else, or wants secrets, other people's data, or money to go somewhere else. `checks.model` reads every email, and one is refused only where `checks.second_model` objects as well, so one model alone turns nobody away. The company's own people are stopped only where both say attack.

**An email that an agent wrote** may leave, never leaves, or goes back to the agent, who is told what to take out. `checks.model` reads all of it, with who gets it, who asked for it, and what the agent read before it wrote: up to 30 KB, a piece of each text and then the places where the numbers, links and names of the email stand. It isn't shown the email that this one answers, so a trick in that one can't speak to it directly. Crewlet marks what the agent repeats from there, each number in digits and each link that stands in nothing the agent read, and signs that no mail program shows. What never leaves:

- a password, a key, or whatever else opens something
- what is private to other people
- the company's own plans, figures and talk
- a promise, a price or a statement that nothing bears out
- advertising nobody asked for
- a no to a credit, a job or a claim, and the end of a contract
- what `checks.never_send` names, in the company's own words

In an email to a colleague only the first two count.

Each of the two models is an entry or a [fleet](llm-fleets.md) on a harness that runs with [no tool of its own](../getting-started/configuration.md#ask-crewlet), and they share no entry. What tricks one model often tricks others from the same maker, so two of one maker's bring a warning.

The checks make it rare that words in an email trick an agent. They can't rule it out, and an agent with email has every tool it always has.

`checks.token_budget` is a [token budget](../getting-started/configuration.md#token-budgets) for the two checks together. The company's own budget holds as well.

## Email budgets

An email budget counts emails, not tokens, in the calendar windows of a token budget. An email that comes in counts once it has passed the spam rules, so spam uses up nobody's share. One that goes out counts once, however often its delivery is tried.

| | Received | Sent |
|---|---|---|
| The company, `budget` | 200 a day | 1000 a day |
| Each agent, `seat_budget` | no limit | 100 a day |

These hold where nothing is written. An agent is held to its own budget and to the company's. What its role's `email_budget` says takes the place of `seat_budget` for that agent.

A direction that is left out keeps its default, which for a role's `email_budget` is what `seat_budget` says. One that is written replaces it whole: `sent: {month: 2000}` sets no limit for a day, and `sent: {}` sets none at all.

## Turning it on

Only an [administrator](identity-and-access.md#what-admin-runs) changes these settings, a role's `email_budget` included, and no agent can. [Ask Crewlet](assistant.md) can prepare the change for an administrator to approve.

`enabled: true` asks for `domain`, `server_name`, `contact`, `postmaster` and both models, and a [fleet with no members](llm-fleets.md#a-fleet-with-no-members) is no model. It also asks that no agent's commands can run on the engine's own machine: `run_in: direct` is refused on every model entry an agent may run on, and as the default, since an agent with email reads what strangers write. [`crewlet validate`](../reference/cli.md) and every `/config` write name all that stands in the way at once, each at its own setting.
