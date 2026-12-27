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

## What is turned away

Fixed rules judge an email that comes in before any model reads it. The other mail server waits meanwhile, so whoever is turned away gets the reason from their own mail program, with your `contact`. An email over 25 MB, or one whose line ends are broken, is refused by the mail server itself, without the `contact`.

| | Refused |
|---|---|
| Address | one that doesn't exist. The fifth ends the connection |
| Proof | an email whose `From` domain neither SPF nor DKIM proves |
| Your own domains | an email from one of them without both proofs |
| The agents' domain | every email that says it is from there: no agent's email comes in from outside |
| Form | a broken email, one without exactly one writer, one over 25 MB |
| Files | a program, a script, an Office file with macros, an archive with a password, a RAR or 7z archive, since nobody here can tell whether it has one |
| Bulk | a newsletter, mass mail or an automatic notice, unless it answers an agent's email |
| Repeat | an email of a writer whom the checks [stopped too often](#limits-that-always-hold) |

**What nobody can tell is never a no.** Where a DNS server is silent, a model can't be asked or a limit is reached, the other server is told to try again later, and keeps the email until then. So it is when an email has no answer after 25 seconds. A check that takes longer goes on, and the next try finds its word. One limit is a no: an [email budget](#email-budgets) that stays used up for more than a day, with the time from which emails are taken again.

The checks never turn away an email to `postmaster` or `abuse`, nor does the last row of the table, so whoever was turned away by mistake can say so there.

An automatic reply wakes no agent. Neither does the notice of a mail server that an agent's email did not arrive. Such a notice needs no proof, since each email an agent sends has a return address of its own that nobody can guess.

One mail server takes 200 connections at once. A network (256 addresses of IPv4, a /64 of IPv6) has at most 10 of them, and opens 30 at once and then one every two seconds. A /48 of IPv6, which one customer can have whole, counts as two networks.

The server checks 12 emails at once, two of one network. A writer no agent has answered yet never gets the last free place. Until it is proven who wrote, the network stands for the writer:

- Four places are kept for networks from which one of your people or systems, or a writer an agent has answered, has written since the server started.
- A network whose emails hold a place and get no further, as where their DNS server is silent, has one for ten seconds in a minute.

What is only odd turns nobody away. The checks are told of it: hidden text, a link that opens another site than it names, a domain that looks like yours, a mail server without a proper name, signs that somebody has sent on an old email or one to somebody else.

## The checks

Fixed rules come first, those against spam among them. Then `checks.model` reads every email, in and out, before it goes any further. One that comes in is refused only where `checks.second_model` agrees. Each is an entry or a [fleet](llm-fleets.md) on a harness that runs with [no tool of its own](../getting-started/configuration.md#ask-crewlet), and the two share no entry. What tricks one model often tricks others from the same maker, so a warning says where both can run one and the same model, or where every model of both comes from one provider.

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

### Room for the answer

An email is taken only while the budgets for sending, the company's and the agent's, still have room for its answer. That place is kept until an answer goes out, the agent says that none is needed, or whoever wrote gets a fixed sentence after a day. So an answer goes out on the fullest day, and what nobody waits for goes after it. One answer can be for several emails of a thread, and so can the sentence.

### When a budget is used up

| It opens again | An email that comes in | An email an agent writes |
|---|---|---|
| within a day | the other mail server is told to come again | is saved, and goes then |
| later, such as a month used up on the 20th | is refused at once, with the date | is not saved, and the agent hears the date |

Told to come again for weeks, the other server would try for some days and then give up, so whoever wrote would learn it late.

### Limits that always hold

These come on top of the budgets and are no settings.

| | At most |
|---|---|
| One outsider | 5 emails a day. `tom@…` and `tom+news@…` are one |
| Everybody at a domain that nobody knows | 10 emails a day |
| One of the company's people, or one of its systems | 100 emails a day |
| Answers to one outsider in one thread | 5 a day |
| First emails, to outsiders who have not written | 5 a day for each agent, 20 for the company, one to the same person until they answer |
| A mail domain that has only begun to send | 50 a day, and half as many more after every three days on which it sent. After 24 such days the company's budget alone counts |

An email that its server brings again counts once. If the writer's name, the subject or the text has changed, the checks have to read it anew, and it counts as another one.

**A domain that nobody knows** is one where nobody is a person of the company, one of its systems or an outsider whom an agent has answered. A mail service that gives anybody an address, such as Gmail, never counts as one: there each address stands for itself. Where a service gives each customer a name below its own domain, such as `onmicrosoft.com`, each of those names is a domain for itself. After three different emails in 30 days that the checks stopped, a writer is refused for seven days, and so is everybody at a domain that nobody knows. It never happens to the company's own people or its systems.

**A signature holds on every copy**, and anybody can send one on. So an email that DKIM alone proves counts only against others like it. Nobody can use up a writer's day with old emails, or have a whole domain refused, as long as SPF proves what the writer's own mail server brings.

**Outsiders whom no agent has answered yet** use at most half of each budget: of what may be received, and of the places for an answer. So they never take the last of it from everybody else.

## Turning it on

Only an [administrator](identity-and-access.md#what-admin-runs) changes these settings, a role's `email_budget` included, and no agent can. (An agent that [its lead](identity-and-access.md#a-lead-edits-their-own-team) removes and adds again is a new one, held to `seat_budget`.) [Ask Crewlet](assistant.md) can prepare the change for an administrator to approve.

`enabled: true` asks for `domain`, `server_name`, `contact`, `postmaster` and both models, and a [fleet with no members](llm-fleets.md#a-fleet-with-no-members) is no model. It also asks that no agent's commands can run on the engine's own machine: `run_in: direct` is refused on every model entry an agent may run on, and as the default, since an agent with email reads what strangers write. [`crewlet validate`](../reference/cli.md) and every `/config` write name all that stands in the way at once, each at its own setting.
