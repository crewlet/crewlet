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

Some names have a meaning of their own at a mail domain, so while email is on no agent may have the handle `postmaster`, `abuse`, `mailer-daemon`, `noreply`, `no-reply` or `engine`. Nor may one be called `admin`, `administrator`, `webmaster` or `hostmaster`: until March 2028 a certificate authority may still write there and give a certificate for the domain to whoever answers. What is written to `postmaster` and `abuse` is read by the agent `postmaster` names.

`contact` is where somebody turns when their email went wrong. It is a page on the web, or an address some other mail server takes mail for, since the agents' own is what didn't work.

## The checks

Fixed rules come first, those against spam among them. Then `checks.model` reads every email, in and out, before it goes any further. One that comes in is refused only where `checks.second_model` agrees. Each is an entry or a [fleet](llm-fleets.md) on a harness that runs with [no tool of its own](../getting-started/configuration.md#ask-crewlet), and the two share no entry. A second model is worth something only where it isn't tricked as the first is, so a warning says where both can run one and the same model, or where every model of both comes from one provider: what tricks one model often tricks others from the same maker.

The checks make it rare that words in an email trick an agent. They can't rule it out, and an agent with email has every tool it always has.

`checks.never_send` says in the company's own words what must never leave. The check of each email that goes out reads it.

`checks.token_budget` is a [token budget](../getting-started/configuration.md#token-budgets) for the two checks together. The company's own budget holds as well.

## Email budgets

An email budget counts emails, not tokens, in the calendar windows of a token budget. An email that comes in counts once it has passed the spam rules: what those refuse uses up nobody's share, and one that only the checks refuse has counted. One that goes out counts once, however often its delivery is tried.

| | Received | Sent |
|---|---|---|
| The company, `budget` | 200 a day | 1000 a day |
| Each agent, `seat_budget` | no limit | 100 a day |

These hold where no figure is written. An agent is held to its own budget and to the company's. What its role's `email_budget` says takes the place of `seat_budget` for that agent.

A direction with no figure keeps its default, which for a role's `email_budget` is what `seat_budget` says, and taking the last figure away gives the default back. One with a figure replaces its default whole: `sent: {month: 2000}` sets no limit for a day. To lift a limit altogether, write a figure nobody reaches.

## Turning it on

Only an [administrator](identity-and-access.md#what-admin-runs) changes these settings, a role's `email_budget` included, and no agent can. (An agent that [its lead](identity-and-access.md#a-lead-edits-their-own-team) removes and adds again is a new one, held to `seat_budget`.) [Ask Crewlet](assistant.md) can prepare the change for an administrator to approve.

`enabled: true` asks for `domain`, `server_name`, `contact`, `postmaster` and both models, and a [fleet with no members](llm-fleets.md#a-fleet-with-no-members) is no model. It also asks that no agent's commands can run on the engine's own machine: `run_in: direct` is refused on every model entry an agent may run on, and as the default, since an agent with email reads what strangers write. [`crewlet validate`](../reference/cli.md) and every `/config` write name all that stands in the way at once, each at its own setting.
