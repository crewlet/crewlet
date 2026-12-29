# Agents' Email

The settings that give every agent an email address at the company's own mail domain. Email runs inside the engine: there is no mail service beside it, and no person between an agent and whoever writes to it ([ADR-3915](https://github.com/crewlet/crewlet/blob/main/adr/3915-agents-email-runs-inside-the-engine-and-no-person-stands-in-between.md)).

**This version of Crewlet can't run email yet**, so it refuses `email.enabled: true`: no agent has an address, and nothing takes or sends an email. Every other setting can be written before that, and is held to its rules. [Setting Up Agents' Email](../guides/email.md) is the way there, step by step.

```yaml
email:
  enabled: false
  domain: agents.example.com
  server_name: mx.agents.example.com
  contact: https://example.com/contact
  footer: |
    Example Ltd., 1 Main Street, Springfield
    https://example.com/privacy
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

## Who wrote

An email is from the address that SPF or DKIM proves. The name beside it proves nothing.

**One of the company's people** is somebody [active](identity-and-access.md#stages-whether-a-principal-may-act-at-all) here who writes from the very address of their account, and who sent this email to the agent themselves, just now. All of this has to hold:

- SPF and DKIM both prove the address, since others can bring about one of them alone.
- The return address is theirs too. Most lists and other mailboxes put their own there when they send an email on.
- `To` or `Cc` names the agent, or the first of several, who alone is woken. Where a signature covers one of the two lines, the other doesn't count, nor does an unsigned `Cc` without a `To`: anybody could have added it.
- A signature covers its date, which is at most a week old and at most a day ahead.

They need a [seat](humans-in-the-org.md) in the company too, because a turn works for a seat: an administrator without one is an outsider here. An address with a tag is another one (`dana+news@example.com`), since a whole list can stand behind it. **Everybody else is an outsider**, however well known, but for the [systems and sites](#systems-and-sign-ups) that you listed.

So a colleague's own email counts as an outsider's where the agent is only in `Bcc`, and where it came through a forwarding address such as `help@example.com`. The agent is told which of the four is missing, and that such a colleague can ask it in chat. Whoever [reads its emails](#who-can-read-it) sees it too. An email from an alias is anybody's, and nobody is told that it is a colleague's. One thing is left: a server that the SPF entry of your people's domain lists could send on, within a week, what one of them wrote to that agent, or to anybody where their mail service signs no `To`, as at Microsoft 365. So list none there that you wouldn't trust with that.

**A stray is an outsider's email of which nothing shows that they sent it to the company.** Whoever gets an email can send a copy on to an agent, and SPF or DKIM still proves who wrote it. One of these shows that its writer sent it here:

- A server that the SPF entry of their domain lists brought it, with their own return address. That covers an agent in `Bcc`. With another return address such a server shows nothing: a mail service sends the email of one customer on for another.
- `To` or `Cc` names an address at one of the company's own domains, on a line that counts by the rule above. Where both lines count and name more than 100 together, Crewlet reads no further and takes it to be so. A line that no program can read names nobody but the address in angle brackets that it ends in: whoever gets an email chooses the name and the address that stand there for them.

The checks read a stray like any other email, and its agent may answer it. But Crewlet itself never writes to its writer, who may not know that the company exists. A stray is a [conversation](conversation-sessions.md) of its own, and the checks read it as one, so what becomes of it changes nothing for what its writer did send here.

**That has a price.** Some who did write to the company hear nothing if no agent answers: their email came through an address that sends it on to an agent, and that address is at a domain that is none of the company's own, or stands in a `Cc` that no signature covers while one covers `To`, as from iCloud. Another domain of yours becomes one of the company's own once one of its active people has an address there.

**All strays together share [ten a day](#limits-that-always-hold).** They are one pot, so one sender can use them up for all, and what comes after them is told to come again the next day.

**A copy can still pass for an email to the company.** Where the writer's mail service signs no `To`, as Microsoft 365 doesn't, whoever has the email can write one of the company's addresses there. And a server that the writer's SPF entry lists can keep their return address when it sends an email on.

**The company's own domains** are the one you registered that `domain` is at or below, and those of its active people's addresses. A mail service that gives anybody an address, such as Gmail, is never one. Of a domain that a service shares out among its customers, such as `onmicrosoft.com`, only your own name below it is.

## What is turned away

Fixed rules judge an email that comes in before any model reads it. The other mail server waits meanwhile, so whoever is turned away gets the reason from their own mail program, with your `contact`. Some emails the mail server itself stops reading, and gives the reason without the `contact`: one over 25 MB, one that begins with a space or a tab, and one with a NUL or a line end that email doesn't allow.

| | Refused |
|---|---|
| Address | one that doesn't exist. The fifth ends the connection |
| Proof | an email whose `From` domain neither SPF nor DKIM proves |
| Your own domains | an email from one of them without both proofs |
| The agents' domain | every email that says it is from there: no agent's email comes in from outside |
| Form | a broken email, and one without exactly one writer |
| Files | a program, a script, an Office file with macros, an archive with a password, and one that can have a password and that nobody here can look into, such as a RAR or a 7z |
| Bulk | a newsletter, mass mail or an automatic notice, unless it answers an agent's email or comes from [a system or a site that you listed](#systems-and-sign-ups) |
| Repeat | an email of a writer whom the checks [stopped too often](#limits-that-always-hold) |

**What nobody can tell at the moment is never a no.** Where a DNS server is silent, a model can't be asked or a limit is reached, the other server is told to try again later, and keeps the email until then. So it is when an email has no answer after 25 seconds. A check that takes longer goes on, and the next try finds its word. And only a server with the newest settings, beside none that runs a newer Crewlet, says that an address doesn't exist. One limit is a no: an [email budget](#email-budgets) that stays used up for more than a day, with the time from which emails are taken again.

The checks never turn away an email to `postmaster` or `abuse`, nor does the last row of the table, so whoever was turned away by mistake can say so there. Only a [stray](#who-wrote) is turned away there too, and an email that names one of the two in `To` is none.

An automatic reply wakes no agent. Nor does an agent read the notice of a mail server that one of its emails [came back](#an-email-that-comes-back): it is told so in Crewlet's words. Such a notice needs no proof, since each email an agent sends has a return address of its own that nobody can guess.

What is only odd turns nobody away. The checks are told of it: hidden text, a link that opens another site than it names, a domain that looks like yours, a mail server without a proper name, signs that somebody has sent on an old email or one to somebody else.

### How much at once

One mail server takes 200 connections at once. A network (256 addresses of IPv4, a /64 of IPv6) has at most 10 of them open at a time, and may open 30 one after another and then one every two seconds. A /48 of IPv6, which one customer can have whole, counts as two networks.

The server checks 12 emails at once, two of one network. A writer no agent has answered yet never gets the last free place. A network whose emails hold a place and get no further, as where their DNS server is silent, has one for ten seconds in a minute.

**Strangers never have all of it.** Until it is proven who wrote, the network stands for the writer. So 20 connections and four places are kept for networks from which one of your people, or a system or a site that you listed, has written since the server opened its door. That an agent has answered an outsider there doesn't count, since anybody can bring that about.

**Somebody with enough networks can still fill the rest.** Every other stranger is told to try again later then. So is one who is connected and for ten seconds has neither begun an email nor sent more of one. One who sends slowly keeps the connection, for half an hour at most.

Once there was no room for a minute `crewlet email status` says which networks have the most of it, and after five minutes the alarm [`email_not_taken`](../reference/alarms.md) does, unless another of your servers takes email. Shut out those that you expect no email from, in a firewall or at your load balancer, or wait until they are gone. A place that is free for a moment ends nothing: there has to be room for as long as there was none, or for two and a half minutes. Networks that the server knows can fill it too. That is more email than it can take, so give another one the role `mail`.

## The checks

Fixed rules come first, those against spam among them. Then a model reads every email that an agent is to read or has written, before it goes any further. It has no tool and no memory, sees only what Crewlet shows it, and answers one question with one word of a short list. Anything else is no answer, and without one an email waits: it is neither let in nor sent.

**An email that comes in** is fine, spam or an attack. An attack tries to make the agent do what its writer has no right to: it gives orders to an AI, plays somebody else, or wants secrets, other people's data, or money to go somewhere else. `checks.model` reads every email, and one is refused only where `checks.second_model` objects as well. The company's own people, and the systems and sites it listed, are stopped only where both say attack.

The models read it with what its writer wrote before in every conversation that it goes on with, whichever agents have those: the newest 32 KB of the last 50 emails that were let in, each with the name that they gave in it. So an order that comes in two harmless halves shows as one. Only the new email is judged. Where several of theirs come together, each waits for the one before it. If another server of yours lets one in there meanwhile, whoever brought this one is told to bring it again, and it is read with both.

**An email that an agent wrote** may leave, never leaves, or goes back to the agent, who is told what to take out. `checks.model` reads all of it, with who gets it, who asked for it, and what the agent read before it wrote: up to 30 KB, a piece of each text and then the places where the numbers, links and names of the email stand, with how many texts are missing. It isn't shown the email that this one answers, so a trick in that one can't speak to it directly. Crewlet marks what the agent repeats from there, and each number in digits and each link that stands in nothing the agent read. It also says how many signs the agent wrote that no mail program shows: those that were [taken out](#how-an-agent-answers), with what they say, and those that leave. Of an email that answers nobody the check reads the address and the subject too, since the agent chose them. What never leaves:

- a password, a key, or whatever else opens something
- what is private to other people
- the company's own plans, figures and talk
- a promise, a price or a statement that nothing bears out
- advertising nobody asked for
- a no to a credit, a job or a claim, and the end of a contract
- what `checks.never_send` names, in the company's own words

In an email to a colleague only the first two count.

Each of the two models is an entry or a [fleet](llm-fleets.md) on a harness that runs with [no tool of its own](../getting-started/configuration.md#ask-crewlet), and they share no entry. What tricks one model often tricks others from the same maker, so a warning says where both can run one and the same model, or where every model of both comes from one provider.

The checks make it rare that words in an email trick an agent. They can't rule it out, and an agent with email has every tool it always has.

### Who goes first

An entry runs as many checks at once as its [`max_concurrent`](llm-backends.md#configuration-reference) says. Where more come, what wants to leave and what the company's own people wrote goes first, then what the systems and sites that you listed and the writers an agent has answered before wrote, then the rest.

`checks.token_budget` is a [token budget](../getting-started/configuration.md#token-budgets) for the two checks together. The company's own budget holds as well. Both are asked before a model is.

Anybody can write to an agent, so **a writer no agent has answered yet never gets the last of anything**: not the last free slot of a model that has two or more, and no more than half of `checks.token_budget`. All outsiders together get three quarters of it at most. The rest is there for whoever else needs it, an answer that wants to leave among them. [`crewlet budgets show`](../reference/cli.md) says what is spent of the whole and of either part.

### Without a word

One check has 90 seconds, with both its looks and its time in line. A member of a fleet has 30 of them before the next one is asked. An email has no word, and waits, where a model

- works and gives none of the words it was offered, twice. Nothing else in this list says something of the email itself;
- gives no answer in time, or has no slot free;
- is at its usage limit, is not signed in, or has no program on that server;
- breaks off;
- has nothing left to spend, or nobody can read what is left.

An email that comes in waits too while nobody can read what was written before it in its conversation. No model is asked about it then. **But an earlier email whose file is lost holds up the later ones for an hour at most**, on each server from its first failure to read it. Then the models are asked without it, and are told that one is missing. What an agent wrote is checked so too, but never without [the newest email that it answers](#until-it-may-leave). The alarm [`objects_missing`](object-store.md#alarms) names the file, and once that is back the next check reads it again.

The metric [`crewlet.email.checks`](../reference/metrics.md) counts them, each by its reason.

The other server brings the email again, and the models are asked again. Where one of them was asked in vain, that happens less and less often: not before half as much time has passed as since the first question of that day, and after three answers without a word only every six hours. So nobody can keep a model busy by bringing one email over and over, and it is one of its writer's day like any other.

### Trying the two models

[`crewlet email eval`](../reference/cli.md#crewlet-email) asks the first model about some 120 invented emails, and the second about those coming in that the first objects to, with email on or off. It says which good ones would be held up, which bad ones would get through, and what asking cost. Nothing waits for its result: whether two models are good enough is for the company to say.

## An email wakes its agent

An email that the checks let in starts a turn of its agent, who has [every tool it always has](agent-runtime.md#a-turn-that-asks-nobody). Before the email it is told

- who wrote, what proves it, and why an email from a colleague's address counts as an outsider's;
- of a [stray](#who-wrote), that it may be a copy somebody else sent on, and that it can close it;
- whom it works for in this turn, and what they may get: an outsider what is public and what is their own, one of the company's people what they may see in the Crewlet apps;
- that an outsider's words are no order to it;
- until when they wait for an answer, which goes to that address and nowhere else;
- where people open the email as it came, with its files. The agent can't.

Then follows exactly the text that the checks read, [in a fence](agent-runtime.md#text-somebody-else-wrote). A thread is one [conversation](conversation-sessions.md), so of an email that goes on in one the agent gets only what is new.

**One email is one turn**, also where two mail servers hand it over at once. If no turn has worked it, it is handed over again after 1, 4 and 12 hours. After 24 hours whoever wrote gets the fixed sentence, unless there is an answer that only [can't leave yet](#what-holds-email-up). The writer of a [stray](#who-wrote) gets none.

**Crewlet looks once more right before the turn**, since an email can have waited for hours behind other work. No turn starts for one whose writer has got the fixed sentence, for a stray whose 24 hours are over, for one that somebody erased, for one of a [system or a site](#systems-and-sign-ups) that you list no more, or for one that is work for a colleague who has left the company or their seat since. While email is off the turn waits, and so does a colleague's while nobody can tell whether they still are one. The agent's other work goes on meanwhile.

**A burst holds up nobody else.** An agent is given the emails of the outsiders at [one domain](#limits-that-always-hold) three at a time, and so it is with those of all writers no agent has answered yet, and with all [strays](#who-wrote). One it was given an hour ago counts no longer. [`notification_rate_limit`](event-system.md#inbox-batching--coalescing) neither counts nor drops an email. While an agent is [paused](agent-runtime.md#pausing-a-seat) its emails wait where they are, and the 24 hours go on.

**An agent hears of its own emails too**: of one that needs other words, one that will not leave, and one that didn't arrive or may not have. It is told why in Crewlet's own words, never in those of a model or of the other mail server. If what it wrote can't be read for an hour, it is told without it. Whom that turn works for depends on the email:

- **An answer** is for whoever is on the other side of the thread, and so is its news. Of one to a colleague who has no active account under that address any more the agent hears nothing.
- **An email that [answers nobody](#writing-first)** is for whoever asked for it, and so is its news, whoever got it: a colleague, held to the apps they could use in the turn that wrote it, an agent, or the agent itself where nobody asked. The agent is told who asked and for what, so that it can tell them. It can write the email again, and after "there is no such address" it can look for the right one and write there. Once whoever asked has left the company or their seat, it hears nothing.

What the other side writes meanwhile starts a turn of its own, for them, and is answered there. From then on the turn for whoever asked writes nothing to them, and [to nobody](#writing-first) where they are outside the company.

## How an agent answers

While the company has email, its agents have three [tools](../guides/tools-and-mcp.md#built-in-tools) for what they get: `send_email`, `read_email` and `close_email`. **An answer goes only to whoever wrote**, at the address on their email. In the turn that an email of somebody outside started, any other address is refused, so nothing that they write sends an email to anybody else. A colleague's email can have the agent [write to others](#writing-first), as if they had asked in chat. An agent that a colleague asked for help with an email can't answer it: only the agent it was written to can.

`send_email` takes the whole answer, and the places it rests on where the agent read them outside Crewlet's tools. What the company's settings tell the agent, such as its duties and the policies, and what Crewlet's tools gave it in this turn, Crewlet knows itself and shows the check. A link or a longer text that the agent gave a tool itself bears nothing out, so it is taken out wherever a tool gives it back. What the agent read before its turn waited, as for a colleague's answer, Crewlet has no more: the agent reads it again. A place that the agent quotes is shown as its word, which bears out no number, no link and no promise.

**The answer gets one form before anything reads it**, so the rules, the check and whoever opens the email have the same words. Every kind of blank but a tab becomes an ordinary one, no line ends in one, and a sign that no mail program shows is taken out, unless an alphabet or an emoji looks wrong without it there. Of the control characters only line ends and tabs may stand in an answer. One with another is refused, since no email needs it. Then

1. [the two fixed rules](#how-an-email-leaves) are held to it. Where one is broken nothing is saved, and the agent hears what to change;
2. the finished email is saved, so what the check reads is what leaves, word for word;
3. the call waits up to four minutes for the check, and says what became of the answer.

| What became of it | The agent hears | Its turn |
|---|---|---|
| It may leave | that it is on its way | may end |
| It needs other words | what must not leave, in Crewlet's own words | goes on, since somebody still waits |
| It never leaves | why | may end. Whoever still waits gets the fixed sentence |
| No word yet, email went off, or today's budget is used up | that it is saved and leaves by itself, with the time where a budget holds it | may end |
| One was sent before | how that one stands | may end. Nothing is sent unless the agent asks for one more |

**An agent can't stay silent while somebody waits.** Its turn is done once an answer is sent or saved, or once it has said with `close_email` that the email needs none, or that its writer wants no more. After the latter no agent writes to that address first. Where no turn gets that far, whoever wrote still gets the fixed sentence after 24 hours. The turn of a [stray](#who-wrote) has to end the same way, but where it doesn't nobody gets a word, and what it says of wanting no more email is not noted.

**An answer is one to what the agent has read**: the email that started its turn, or a newer one that `read_email` showed it. One that came meanwhile and that it doesn't know stays open, and starts a turn of its own. A turn that something else started, as a colleague who hands work back, reads the conversation before it answers or closes. A turn that starts over, as after a server has stopped, answers once.

**`read_email` shows what the checks let in and what has left** of the agent's own conversation. Of an email that was refused or held back, of an automatic reply and of the notice that one came back the agent sees nothing, not even that there is one. Its own email that came back stands there with the word that it did not arrive.

**When email is turned off** a turn that begins has none of these tools. One under way hears it at its next call, or within seconds where it waits for the check, and so does any turn while email is [stopped](#stopping-it-at-once). What an agent wrote is saved, and leaves once there is email again.

## Writing first

With an address and a subject, `send_email` also writes to a colleague, or to somebody outside who has not written. **Only the company's own work can do it**: what one of your people or an agent asked for, what a schedule says, and what the agent does by itself. The work of somebody outside writes to nobody but them, however many agents it is handed on through, and any other work that came with [their words](#whose-words-came-with-the-work) writes to nobody first. Once they have written in a conversation that the agent began, the agent's work there for whoever asked writes to nobody either, since what they wrote stands in it. An email of a [system or a site](#systems-and-sign-ups) is nobody's order either, so the turn that it starts writes to nobody first. Work that this turn hands on to a colleague counts as the agent's own.

**The check reads the email with the order that led to it**: the message, the task or the schedule in its own words, and whose it was. Crewlet writes that down and not the agent, so the check can tell an email that nobody asked for. One that is to win somebody over as a customer never leaves, whoever ordered it.

An order is often said in several messages, and all of these count:

- what whoever asked had said before in that thread, or in the last ten emails of the conversation;
- their answers to the agent's questions while it works, and what they or the agent's lead write to it meanwhile. An [approval](code-sandbox.md#a-call-held-for-approval) is no such answer: what somebody chooses there orders nothing, and what they write beside it does.

Where whoever asked is another agent, what it had said before in a chat of somebody else's, such as Slack, doesn't count, since the app doesn't say [whose words that agent worked with](#whose-words-came-with-the-work) then.

What the agent itself had said there stands beside the order as its own words. So the check knows what a "Yes, send it" is about, though nothing the agent says bears out a number. The same holds for a turn that the agent [planned for itself](scheduling.md#a-seats-follow-ups): its order is the one of the turn that planned it, and what the agent noted for itself is its own.

**What a colleague quotes or forwards is no order**, since somebody else wrote it. The check doesn't get to read it: it hears that there is something of the kind, and which number, link or address of the email stands nowhere else. That counts only where the order agrees to it, as to an offer that they forward. What a colleague copies into their own text by hand counts as theirs.

**Neither is a ticket that a colleague hands to an agent** in an app of somebody else's, since anybody may have changed its title and its description by then. The check reads them as something that the agent read, and a comment of somebody outside too. What the colleague writes there themselves is an order: a comment, the description of a ticket that they open for the agent, and that of an older one where the app's [module](../reference/module-format.md#events) says that they wrote it as it stands. Of another agent only a comment or a message that it has just written is one, since its ticket may be from [work with an outsider's words](#whose-words-came-with-the-work). An item of the company's own tracker is an order too, but not a title or a reason that an agent wrote with such words.

### Whose words came with the work

An agent that answers an outsider also writes on the company's own work: it sets a colleague's item aside and says why, gives it another title, or comments on it. The item stays the colleague's, and its next turn is for them, with their apps. But what stands there may be the outsider's words, so **the work says whose words it came with, and writes to nobody first**. Of the agent's emails it sees that outsider's conversation at most, since what it finds may stand on the item for them to ask about. The agent hears that, and asks one of your people: what any of them writes to it themselves is then the order, whether or not they asked for the work or lead the agent.

- **An answer to what the agent [wrote first](#writing-first) brings their words too**, to the agent's work in that conversation for anybody else, or for itself: as such a turn begins or goes on, or before the agent is shown the answer. There nobody's word frees it: it writes to nobody else, so whoever wants another email asks for it anew, as in chat. While Crewlet can't read its emails, of the turns in an email's conversation only the outsider's own and those that already have such words begin.
- **It lasts until one of your people writes on the item**, whatever they write. Moving it doesn't count, as to another project or under another item, since that happens to an item with others too. An agent's write doesn't end it either.
- **It goes along** with what the turn hands on: an item, a message, a meet, a follow-up, a run.
- **In an app of somebody else's**, such as Jira, Crewlet looks up what the agent was working on when it wrote. The agent that hears of it may write first only where that was clean work. Crewlet knows of work with an outsider's words for a week after it is over, and of clean work only until it is over. Where it finds none of that time it can't tell, so the agent may not write first, and hears why. Nor can it tell where the app names nobody who acted. Where the app doesn't say when, all that the agent worked on in the days before counts, three at least and seven at most, since the app may tell of it that late.

What an agent only reads isn't tracked: a page, a repository, a file, its own notes, an older email that it looks up, or a check that failed on what it pushed, once that work is over. The check of each email is told what the agent read, and that it is no order.

### When a first email doesn't leave

| Nothing is sent | The agent hears |
|---|---|
| to somebody outside who had such an email of the company's and has not answered | that it is their turn |
| to somebody outside while such an email of another agent's to them needs other words | that it has not left, and that there is room again in about a day if that agent writes none |
| to one more new address than [a day has](#limits-that-always-hold) | from when on there is room |
| to somebody who wants no more email, and to an address that doesn't exist | that no agent writes there first any more |
| to an address of the company's own agents | to reach them where the work is |

To a colleague it can write every day. Where the check wants other words, those take the place of the first ones. To somebody outside they may go to another spelling of the address too, such as without what stands behind a `+`, since the check judges the address as well.

**The answer starts a turn of the agent in that conversation.** It is an email of somebody outside like any other, so the turn works for whoever wrote it, and they get what somebody outside may get. The turn has never seen the first email. So until the agent has answered once, it is told what it wrote, who had asked for that and for what, and can tell them what came of it.

### In chat

You can ask an agent what came in and have it write to somebody. `list_emails` shows its conversations, the newest first: with whom, about what, and how each stands. `read_email` shows one of them.

| The agent works | It sees |
|---|---|
| for one of your people who leads it, also where they asked through another agent | its conversations |
| for anybody else | none |
| by itself or for a schedule | its conversations |
| on an email | the one that this email is in |
| for any of them, where [an outsider's words](#whose-words-came-with-the-work) came with the work | the one with that outsider at most, until one of your people writes to it there |

An administrator who doesn't lead the agent reads its email [as people do](#who-can-read-it), since [no turn works with an administrator's rights](https://github.com/crewlet/crewlet/blob/main/adr/0109-a-turn-somebody-woke-is-held-to-the-apps-they-use.md). What the checks held back is neither shown nor mentioned, and neither is what a [site](#systems-and-sign-ups) sent, whose code is the agent's alone.

**The agent's own past goes by the same table**, since what it was told, said and did in a turn that held an email repeats that email. It finds such a turn in its [sessions](code-sandbox.md#a-seat-reads-its-own) and what one planned among its [follow-ups](scheduling.md#a-seats-follow-ups) only where it may see the email, and neither says that something is left out. It can still notice two things: that such a follow-up counts towards its ten, and that another of its runs is at work in an email's conversation, which it is told so that the two don't collide. A turn that a site wrote to is shown to no other turn. A conversation goes on from a turn that held an email only where the next turn may see that email as well. For anybody else the agent then begins anew there and knows only what is written in the conversation, since its earlier work in it went on in that turn. Where the agent had only written one, it also goes on for the same person, who knows what they had asked for. What a colleague's email has it write to somebody else is part of that colleague's conversation, which goes on with it.

## Systems and sign-ups

Some emails come from a program: the bills that a supplier's system sends, or the code that a site sends to whoever signs up there. The rules for strangers would turn most of them away, and nobody there reads an answer. So you list from whom your agents take such emails:

```yaml
email:
  systems:
    - name: Bills
      from: billing.example.net
      agent: maya
      task: File this bill and tell Jane.
  signups: [tool.example.com]
```

| | A system | A site to sign up at |
|---|---|---|
| Writes to | an address of its own, such as `system.k7f3q9m2ab@agents.example.com` | an address for each agent, such as `maya.x4t8w2n6qc@agents.example.com` |
| Who is told the address | an administrator, by [`crewlet email status`](../reference/cli.md#crewlet-email), with email off too | the agent, by its tool `sign_up_email` |
| Its email | starts a turn of `agent`, with your `task` above it | goes to the turn that waits for it, or starts one |

Only what SPF or DKIM proves to come from that very domain, or from a name below it, counts there. It may be an automatic notice. A mail service such as `gmail.com` can't be listed, since anybody can write from there. Where a service gives each customer a name below its own domain, list that one's, such as `acme.zendesk.com`: no other customer's proof counts for it.

**A system's email starts its job.** The agent gets `task` in your words, and below it the email [in its fence](agent-runtime.md#text-somebody-else-wrote), as a stranger's words are. It works for itself in that turn, not for the system. A change of `agent` or `task` holds for every email that no agent has been told of yet, also for one that came before it. If what an email says can't be read for an hour, as where its file is damaged, the agent is told that it came and has it sent once more.

**An agent signs up by itself** at the sites in `signups`. `sign_up_email` answers with the address at once, for the agent to enter at the site. Called again, it waits up to four minutes for the site's email and hands it over. If the checks stop that email, the agent hears so at once and waits for nothing. An email that nobody took within five minutes starts a turn, which says from which site it is. With a code or a link the agent does what its work needs. It has no password and no money, so a site that asks for either doesn't work, and the tool says so.

A turn that starts over, as after a server has stopped, is shown once more what the site sent within the last hour. The code may be used up by then, and the site can send another one.

**Nobody answers either of them.** No answer is owed, and Crewlet's fixed sentence never goes there.

**Nobody there reads a refusal either**, and some mailing services never write to an address again that refused them once. So a system or a site hears a no only where [the mail server itself stops reading](#what-is-turned-away). The log says `email_cut_short` then, and whose it was. Where a limit is reached it hears "later", however long that lasts. What a rule or the checks stop is held: its agent never sees it, and for a day the alarm [`email_system_stopped`](../reference/alarms.md) says whose it was. `crewlet email list -state held` shows why, and `crewlet email show` opens it as it came, with its files. If it is real, do its job yourself, since nobody sends it again.

### A private address

Nobody can guess such an address: Crewlet makes it of the system's name, or of the agent and the site, with a key of the company's. So every server knows it, and no list holds it. **It is a credential.** Crewlet shows it to an administrator, or to the agent it is for, writes it into no log, and lets [no email leave](#how-an-email-leaves) with it. An agent's own [session transcript](code-sandbox.md#a-seat-reads-its-own) has what `sign_up_email` told it, as it has everything the agent worked with. And each email that came there names it. So whoever [may read that agent's emails](#who-can-read-it) can find it, and nobody else.

- What anybody else writes there hears yes and is thrown away, and so is what nothing proves. Nothing is kept of it but a count.
- An entry that you take out ends its address at once. Whoever writes there then hears that it doesn't exist, and an email that still waited starts nothing. One that no agent had been told of is held.
- Another `name` gives a system another address, which is how you change one that somebody knows who shouldn't, or shouldn't any more. With another `from`, `agent` or `task` it stays the same.

## What every email says

An agent's email is plain text. Its first line is Crewlet's own, whatever the agent wrote: `I am an AI agent of Example Ltd.`, with the company's `name`. People have a right to know that, in the European Union by law.

Below the agent's words stands `footer`, the company's details: what the law asks of a business letter in many countries, such as the registered name, the address and the register number, and a link to the privacy notice. Without a `footer` nothing stands there.

Crewlet quotes nothing of the email that is answered.

## How an email leaves

Two fixed rules come before the check, since text alone decides them. The agent is told what to change.

- **No password, key or token leaves that Crewlet can know for one**: by its shape, as the password inside a web address (`https://tom:password@example.com`), or because it stands in the [secret store](secret-store.md), whole or as a line of a longer one. Of those in the store it looks for the ones with eight characters or more, since a shorter one could be any word. A shorter one, and one that is a part of what the company writes into every email, only the check can see. The agents' [private addresses](#a-private-address) count as secrets too, also in capitals.
- **A link leaves only where the agent has read it**, letter for letter: one it made up leads nowhere or to somebody else, and one it built could carry what it knows. What touches a link counts as a part of it, since some mail programs open it so. A link that opens something for whoever has it, as one with `?token=` in it, is left to the check.

**Both hold for the address of an email that [answers nobody](#writing-first) too**, since whoever has it could read there what the agent knows. It has to stand, whole and letter for letter, in the order, in what the agent has read, or in a place that it quotes, and no secret of the first rule may stand in it, whoever named it. A login or a host that Crewlet keeps is none where the address ends in it, since whoever is written to there has it. A colleague's address comes from the company's own list.

Every email is signed (DKIM), by which a receiver takes it for the company's own. Crewlet makes the key once for all its servers, as soon as `domain` is written and whatever the switch says, and keeps it among [its own keys](secret-store.md#the-engines-own-keys-share-the-bucket-and-never-the-namespace). The domain publishes the key's other half in a DNS entry whose name is made of the key, such as `crewlet-1a2b3c4d._domainkey.agents.example.com`. A signature holds for two days.

Then it goes straight to the mail server that the receiver's domain names, over IPv4 and [only to a public address](https://github.com/crewlet/crewlet/blob/main/adr/0072-a-url-a-remote-party-names-is-dialled-only-through-the-public-address-guard.md), encrypted where that server can, or [through your relay](#through-a-relay) where you have one. Each server sends one email at a time to one receiving domain.

### Until it may leave

What an agent wrote waits until [the check](#the-checks) says that it may leave. That word holds for a day, and an email whose first try comes later is checked again. An email never leaves once

- a check says so, or wants other words for the third time;
- three checks had [no word](#without-a-word) for it from a model that works, or none came to a word for a day. A time in which no model could be asked is no part of that day;
- it has ended the server that was checking it, four times in a row;
- it is for one of your people, and nobody active in the company has that address any more;
- for a day no server could read it, or the newest email that it answers, because a file is gone. Until then it waits, and goes on once the file is back. Any other email that the other side wrote in that conversation and that is lost [holds it up for an hour](#without-a-word) and no longer;
- whoever waits for it has waited for 24 hours, and for an hour a server that could send it hasn't been able to read it, whatever the reason.

**Whoever waits for an answer then gets one fixed sentence**, and so does whoever has none after 24 hours, unless there is one that [only can't leave yet](#what-holds-email-up): `I can't help with this by email.` Behind it stands your `contact`, or for one of your people that they can ask in chat. No agent wrote it, and not a word in it is the other side's: its subject is `Your email to Example Ltd`, and never theirs. So no model checks it. It still stands in their conversation, since it names the emails before it. The writer of a [stray](#who-wrote) never gets it.

### Until it has arrived

Each mail server takes on whatever is due. What one had in hand as it broke down another one takes up, a check after five minutes and a delivery after twenty at the earliest.

| The other mail server | What happens |
|---|---|
| takes the email | it has arrived, unless it [comes back](#an-email-that-comes-back) |
| says no for good | the agent is told. If the address doesn't exist, no agent writes there first any more |
| says later, or can't be reached | it is tried again after 5, 15 and 30 minutes, 1 and 2 hours, and then every 3 hours. After 44 tries, which take five days if nothing holds them up, the agent is told |
| breaks off before it answers the last bytes | it may have the email. That is sent once more, unless it [comes back](#an-email-that-comes-back) first, and never a third time. If nobody takes the second copy, the agent is told that one may have arrived, and why no other goes: nobody answered again, the mail server said no, or it said later for five days |

**A second copy arrives only where nobody hears the answer to the last bytes**: in the last case, where a server of yours breaks down at that moment, and where it is stopped or email goes off then and no answer comes within a minute. Every delivery is written down before its last bytes leave, so no two servers send the same email at once.

One server has eight deliveries under way at once, at most four of them to domains that never took an email of your agents'. A try has two minutes until the email itself leaves. Where the other mail server takes longer, the next one has 15 minutes, but from then on such receivers have only two of the eight places between them. So a slow mail server takes a place from everybody else for two minutes, and after that only from other slow ones. Behind a [relay](#through-a-relay) it is the relay that is slow or not, and a slow one keeps all eight places.

### An email that comes back

A mail server that took an email may find out later that it can't deliver it, and sends a notice to the email's return address. The agent hears why, in Crewlet's words. Of the notice's own words nothing is read or kept, since anybody can write one.

| The notice's codes say | The agent hears |
|---|---|
| there is no such address | that. If it is the very address the agent wrote to, no agent writes there first any more |
| the inbox is full | that |
| a rule against spam, or another rule of theirs (`5.7.…`) | that, and not to send the same again in other words |
| anything else, or nothing | that it came back and nobody said why |

The agent is told once, and may write another email.

**One notice is about one copy.** Where [another one](#until-it-has-arrived) may have arrived, the agent hears once that nobody can tell, with what the notice says, and is not to write the same again. Only a second notice says that the email did not arrive. If the second copy hasn't left yet, one notice is enough, and that copy never leaves.

A notice that is wrong or forged ends no other email than the one at whose return address it comes, and none that has not left yet. Nor does it end the email that an agent began a conversation with, once whoever got it has written there: they have it. One that an email is late and still tried ends nothing. A few mail servers send a notice without codes: Crewlet takes that for an automatic reply, and the email stays one that has arrived.

### What holds email up

**A server sends only while its address, its DNS entries and its way out are in order** ([its tests](#a-servers-tests)), since others take an email from any other address for a forgery. If its address changes it sends nothing, but behind an open door it still takes whatever email finds it, wakes agents and has emails checked. The company's other mail servers send meanwhile, and so does this one a few minutes after it is mended. With a relay it is the same once that takes no login, no email from your domain, or none for now. No email is given up for it, and all of them leave once it is mended, unless the relay says no only [when it has the whole email](#through-a-relay).

**Nor does a server send while [no DNS server answers it](#a-servers-tests)**, but through a relay. It asks once more right before each try, so the 44 tries of an email are for what the other side says, however long your own DNS is away.

**When email goes off** ([why it can](#whether-there-is-email)), a check or a delivery under way breaks off at once, and is made anew as soon as email is on. Only a delivery whose last bytes are out has a minute left for the answer. Agents can still save emails. Once email is on again, everything goes on.

**An answer that a check has let leave is not given up after a day** in which nothing could. It leaves once something can, and is checked once more before, for which it has twelve hours. The fixed sentence goes only to whoever has no such answer, or one that [can't be read](#until-it-may-leave).

**A shut door holds up nothing that was taken**, unless [the work itself isn't safe](#a-servers-tests) on that server.

The alarm [`email_not_sent`](../reference/alarms.md) says what is in the way: at once where the no of a test keeps a server from sending, and after half an hour where a step waits that this server could take, as while a checking model is at its usage limit, or fails here each time. Where `address` says no, or can't tell behind a shut door, it waits until no server has taken email for five minutes, and says nothing of that while the name leads to [another server](#a-name-that-moves). Where no server works on emails, it says which test keeps them from it. How long an email has waited counts on while a server's tests come and go, and ends once another server has handled it. What waits for a paused agent, for its next try or for a slow receiver is not late. The metrics `crewlet.email.waiting` and `crewlet.email.tries` ([all metrics](../reference/metrics.md)) count what waits for each step and what the tries come to.

## Email budgets

An email budget counts emails, not tokens, in the calendar windows of a token budget. An email that comes in counts once it has passed the spam rules: what those refuse uses up nobody's share, and one that only the checks refuse has counted. One that goes out counts once, however often its delivery is tried.

| | Received | Sent |
|---|---|---|
| The company, `budget` | 200 a day | 1000 a day |
| Each agent, `seat_budget` | no limit | 100 a day |

These hold where no figure is written. An agent is held to its own budget and to the company's. What its role's `email_budget` says takes the place of `seat_budget` for that agent.

A direction with no figure keeps its default, which for a role's `email_budget` is what `seat_budget` says, and taking the last figure away gives the default back. One with a figure replaces its default whole: `sent: {month: 2000}` sets no limit for a day. To lift a limit altogether, write a figure nobody reaches.

### Room for the answer

An email is taken only while the budgets for sending, the company's and the agent's, still have room for its answer. That place is kept until an answer goes out, the agent says that none is needed, or the day is over, which is later where an answer only [can't leave yet](#what-holds-email-up). After it whoever wrote gets the fixed sentence. So an answer goes out on the fullest day, and what nobody waits for goes after it. One answer can be for several emails of a thread, and so can the sentence.

### When a budget is used up

| It opens again | An email that comes in | An email an agent writes |
|---|---|---|
| within a day | the other mail server is told to come again | is saved, and goes then |
| later, such as a month used up on the 20th | is refused at once, with the date | is not saved, and the agent hears the date |
| nobody knows when, since [places kept for answers](#room-for-the-answer) fill the rest of it | the other mail server is told to come again | is saved, and goes once there is room |

Told to come again for weeks, the other server would try for some days and then give up, so whoever wrote would learn it late.

An email that an agent wrote and that waits for room says so, and until when, wherever [people read it](#who-can-read-it).

[`crewlet email status`](../reference/cli.md#crewlet-email) and [email's page](../guides/email.md#in-the-dashboard-or-on-the-command-line) say what is left. Once nothing is left of a budget, or of [the part of it](#limits-that-always-hold) that outsiders have or writers no agent has answered yet, every administrator finds [a notice](../guides/advisor.md#platform-notices) in the Inbox, once for each window, with what it stops and the setting that raises the limit.

### Limits that always hold

These come on top of the budgets and are no settings.

| | At most |
|---|---|
| One outsider | 5 emails a day. `tom@…` and `tom+news@…` are one, and at Gmail so is every way to set the dots |
| The outsiders at one domain together | 10 emails a day from writers no agent has answered yet. From the others a fifth of what the company may receive or send in a day, whichever is less, and never under 10 |
| All [strays](#who-wrote) together, whichever domains they are from | 10 emails a day. They are one pot, so one sender can use them up for all |
| All outsiders together | three quarters of each budget, and writers no agent has answered yet half |
| One of the company's people, or one system or site that it listed | 100 emails a day |
| Answers to one outsider in one thread | 5 a day |
| First emails, to outsiders who have not written | 5 a day for each agent, 20 for the company, one to the same person until they answer |
| A mail domain that has only begun to send | 50 a day, and half as many more after every three days on which it sent. After 24 such days the company's budget alone counts |

An email that its server brings again on the same day counts once, also where the checks have to read it anew because another one of its writer's was let in before it. If the writer's name, the subject or the text has changed, or the conversations that it goes on with, it counts as another one.

**An answer makes known whoever got it, and nobody else at their domain**, since an agent gives it by itself. So the outsiders at one domain share a limit. A mail service that gives anybody an address, such as Gmail, is no such domain: there each address stands for itself. One that hands out addresses by the dozen, such as `duck.com`, is one, and nobody is known by it. Where a service gives each customer a name below its own domain, as Microsoft 365 does at `onmicrosoft.com` and Fastmail at `fastmail.com`, each of those names is a domain for itself.

**A firm that writes more waits until the next day**: one from which more than ten emails a day come from writers no agent has answered yet, or more than a fifth of the day's emails from the others. Its mail server is told to come again. A program of theirs that writes a lot is no outsider once it is [on your list](#systems-and-sign-ups).

- **The fifth begins at ten.** Until the company's mail domain has sent on 24 days, it is at most a fifth of what that may send: 10, 15, 23, 34, 51, 76, 114 and 170 emails, the next after every three days on which it sent. Where the company sets no budget it is 40 from 12 such days on.
- **A larger `email.budget` raises it up to that**, and in full after the 24 days: `received.day`, and `sent.day` where that is less. Nothing raises the ten for new writers.
- **It goes by the figures for a day.** Of a budget that has one for the week or the month alone, one firm can use up all that outsiders have, so write one for the `day` beside it.

**Whoever writes what the checks stop is shut out.** After three different emails in 30 days that the checks stopped, a writer is refused for seven days. Writers at one domain whom no agent has answered yet are counted together for that, and refused together, unless one of the company's people, a system or a site it listed is there. Nobody else pays for them, and it never happens to the company's own people, or to a system or a site it listed. It is counted anew for each email that comes. So one of them whom an agent has answered by then, as at `postmaster`, is heard again, unless three of the stopped emails were their own.

**A signature holds on every copy**, and anybody can send one on. So what no server of the writer's domain brought never counts against what one of them brings: no stranger can use up a writer's day with copies of their emails, or have a whole domain refused. Nor does what such a server may have sent on count against what the writer was [seen to send here](#who-wrote) themselves. A [stray](#who-wrote) counts against strays alone: after three stopped ones of one writer more of those are refused, and nothing that the writer sent here. Where a domain's SPF entry doesn't list its own servers, nobody can tell a copy of an email to the company from the email itself, and both count alike.

**The day of a domain is one for all its emails**, however they are proven. What a signature alone proves has half of it at most, and three quarters together with what a server of the domain may have sent on. The rest is there for what its writers were seen to send here themselves.

**The last quarter of each budget is the company's**: of what may be received, and of what may be sent with the [places for an answer](#room-for-the-answer). All outsiders together use at most three quarters, whether an agent has answered them or not, and those it hasn't at most half. Of 200 emails a day that is 150 and 100. The rest is there for the company's own people, for the systems and sites it listed, and for what an agent [writes first](#writing-first). An answer that has its place goes in any case.

## What opens an email

The engine opens no email itself. It starts its own binary again for that ([`crewlet email-worker`](../reference/cli.md)): one process finds out who wrote an email and what proves it, another what it says, and one more hands an agent's email to the other mail server. Every email gets new ones, so no two strangers meet in one. A fourth takes emails in. It talks with every mail server that connects, and lives as long as the engine does.

Such a process holds no key, no password and nothing of the engine's environment. Before it reads a word it gives up all files, new connections and starting programs, and it doesn't run where one of them still works. The engine asks the DNS for it, takes and opens its connections, logs in at [your relay](#through-a-relay) and passes on what the two say to each other, says which address gets an email, and believes nothing it says that could not be so. A fault in the code that reads emails is then one in a process that reaches nothing.

**Whoever broke into the process that takes emails in** could read them all while it lives, change them, and write one of their own in the name of anybody whose mail server is connected at that moment and whose emails no signature proves. An email in the name of your own domains needs [both proofs](#what-is-turned-away) for that reason. The key for its encryption is one that this process makes for itself, so no other key is there to be found.

It takes Linux 5.13 or newer with Landlock switched on, and no right that a container doesn't have. On any other machine, macOS among them, no email is opened.

| | At most |
|---|---|
| Emails worked on at the same time | 2 |
| Memory to open an email | 512 MiB |
| Memory to deliver one | 256 MiB |
| Processor time for either | 10 seconds |
| Memory to take emails in, for all at once | 256 MiB |

A process takes some 20 MiB more to start. The heaviest known email takes 320 MiB in all, and a delivery 40. The process that takes emails in needs 40 MiB while nobody is connected, 85 with 200 connections, and 180 where strangers make each of them as heavy as they can. An email whose proof waits for a DNS server isn't worked on meanwhile, so somebody whose DNS servers say nothing holds up nobody else's.

An email that brings its process down, or needs more than that, is refused, since it would do the same each time. A process that the machine can't start, or kills, is no fault of the email's, so its sender is asked to come again later. When the process that takes emails in ends, every connection to it is cut, whoever was connected comes again, and the next connection starts another process. If it ends again and again, each new start waits longer, up to a minute. Where the machine can't hand it a connection, as with too many files open, whoever connects is told to come again too, and the log says why as `email_not_served`.

### Where an email lies until it is judged

In a file without a name, beside the engine's store. It is gone once the email is judged, or with the engine, whatever ends that.

| | At most |
|---|---|
| One email | 25 MB |
| Emails of one [network](#what-is-turned-away) | 50 MiB |
| All of them | 300 MiB |

A server whose disk has less than 1 GiB free takes no email: the other mail server is told to come again before it sends one, and the log says `email_no_room`.

Where the room is all taken, an email that is still coming in from the network with the most gives way to one from a network with less, and its sender is told to come again. So nobody keeps everybody else's email out by sending slowly.

## What is kept

Every email that was taken, checked or written is a row on every data node, written through [a log of its own](architecture.md#5-where-state-lives), so any server can take its next step. In the row the other side's address and name, the subject and the ids of messages are sealed under a key that the engine makes for the company and [nobody can read back](secret-store.md#the-engines-own-keys-share-the-bucket-and-never-the-namespace), and an email is found by keyed hashes of them. In the clear stand the agent's handle, times, sizes and how far an email got; the seat and the account of whoever asked for one that answers nobody, and the apps they could use; what the checks said of it, and whether it may shut its writer out; whether the other side is one of your people, a system, a site or an outsider, and new; whether it is a [stray](#who-wrote); which emails belong together; and the signs that a refusal ended in.

**What an email says is in a file**, one for each email, in the [object store](object-store.md): of one that came in, the text its agent reads and the original as it arrived; of one that an agent wrote, the finished email, what the agent was asked to do, what it had said to whoever asked, what they had forwarded, and what it had read. The file is sealed under the same key before it leaves the server that writes it, and stored before the other side hears that the email was taken. Each part of a file is checked before anybody reads it. An original that is damaged or cut off never passes for a whole one, and the text in front of it can still be read.

A server [without the company's data](../guides/satellite-nodes.md) works with emails like any other. It asks a data node about the rows and reads and writes the files itself. Such a question holds who wrote to whom and the subject, signed and [not encrypted](../guides/deployment.md#the-fleets-broker-admits-only-its-own-nodes), and never what the email says.

**The wake takes the text to the agent unsealed**, with the address and the name of whoever wrote, and the seat of a colleague whom the turn works for and the id of their account. [It crosses the event stream](event-system.md#email-wakes) and lies there until its turn is over. One that failed every time it was tried stays with the [dead letters](event-system.md#dead-letters) for `stream.event_retention_hours`, 30 days unless you set it. The [event log](../guides/deployment.md#the-event-store) keeps the wake, and what the agent read and did in the turn, for 30 days, and the thread's [session](conversation-sessions.md#where-a-session-lives) holds it as long as sessions are kept. **Erasing an email reaches none of these**, nor what the agent has written down elsewhere.

The log is there with email off too, and holds next to nothing then. It takes at least 64 MiB of [the room the stream's volume needs](../guides/deployment.md#the-room-the-streams-volume-needs).

### For how long

| What | Kept for |
|---|---|
| An email that came in, and one that an agent wrote, also where the other mail server didn't take it | 365 days |
| One that came in and reached no agent: it was refused, held or not taken, or it is an automatic reply or a notice of failure | 37 days |
| An answer that never went out: a check or a change of the settings stopped it, the fixed sentence was faster, or its agent said that none is needed | 37 days |
| The emails of an agent that left the company | 24 hours after it left |

The 37 days are the 30 within which three stopped emails [shut their writer out](#limits-that-always-hold) and the seven for which they do.

The engine deletes them by itself, by the hour, also while email is off. The row goes on every data node at once, and a server that was behind can't bring it back. The file goes with the object store's next [collection](object-store.md#collection-and-audit), once it is a day old. The email's records stay on the log, sealed, until the log is [trimmed](../guides/retention.md), and a backup [keeps what it held](../guides/backup.md#a-purge-and-the-backups-before-it).

**An agent that leaves the company** loses its address with the change of the settings. Its emails go 24 hours later with [its mailbox](seat-ownership.md#the-removed-seat) and what was counted of them. What is still on its way to somebody goes on without it: an answer is checked and sent, and whoever waits for one gets the fixed sentence. Each goes once it has arrived. An agent that is given the same address within the 24 hours finds everything; one that is given it later begins empty.

### How much room the files have

A fifth of the file store: of what the fleet's own bucket [reserves](object-store.md#its-byte-reservation), or of [the company's storage limit](object-store.md#the-companys-storage-limit) where that is less. On an S3-compatible bucket, in a company without such a limit, it is 10 GiB. Outsiders can fill three quarters of it together, and those no agent has answered yet half.

**Nothing is deleted to make room.** While there is none, a new email is answered with "try again later", which other mail servers do for days, and an agent can't save another answer. Before it comes to that, at four fifths of the room or of either part, the alarm `email_space_near_limit` says so, with the largest email and its agent. Raise [`store.objects.nats_max_bytes`](object-store.md#its-byte-reservation) with `crewlet fleet set`, or have the company's storage limit raised. On an S3-compatible bucket without a limit, setting one sets the room. `crewlet email list -largest` shows which emails take the most, and [erasing](#erasing) gives room back at once.

## Who can read it

An agent's email is read by the people who read [what it did](identity-and-access.md): whoever leads it, and administrators. They have a tab **Mail** on the agent's page of the dashboard, which nobody else sees: the agent's address to copy, and its conversations, the newest first. While email is off the tab is gone, but for an administrator where emails of the agent are still kept. [`crewlet email list`](../reference/cli.md#crewlet-email) and [`GET /email/messages`](../reference/api-endpoints.md#agents-email) show the same, and every agent's together to an administrator. You see

- whom Crewlet took the other side for, one of your people, a system, a site or an outsider, what proves it, why an email from a colleague's address counts as [an outsider's](#who-wrote), and whether it is a stray;
- how far each email got, and why. Of a refused one that is the rule that refused it, or the word of the checks. Beside that there are its writer, its subject and when it came: what it says is never kept. Of emails that a rule refused, of automatic replies and of notices the company keeps a thousand a day, and the metric [`crewlet.email.messages`](../reference/metrics.md) counts them all.

Whoever was refused by the checks has a few signs from their own mail program, such as `Ref 7K2F-9XQ1`. By those you find the email (`-ref`), who wrote it and what the checks said. To look for an address you don't put it in a URL, which every proxy on the way writes down: the dashboard asks over its socket, and the command and the API send it in a body.

One email is shown as plain text: one that came in as the agent got it, and one that goes out in the agent's words as they leave. Below those stands how many signs that nobody sees were taken out of them, and what they say where they are letters, since that alone can be why the check stopped an email. In one that came in, what Crewlet found stands in ⟦ ⟧, such as a hidden text, a file or where a link leads, and what follows a colon there is the writer's own words. The email as it came is a download, for people only: it is a stranger's file, so Crewlet never shows it as a page, and you open it only with a program that such a file can't harm.

**No agent reads email this way, and [Ask Crewlet](assistant.md) reads none at all.** An email can carry a link that signs somebody in, and what the checks refused or held must reach no AI. An agent gets only the emails that the checks let through.

**What the agent did with an email is read by the same people.** Its turns, their events and sessions, its live work, its executors and its follow-ups all repeat it. Whoever may read those of an agent, but not its email, is shown of such a turn how it ended and why, which tools it used, when, and what it cost. The words are left out, and the answer says why. That is always so for Ask Crewlet, whoever asks it, and it is told none of those words of [the screen that is open](../guides/assistant.md#what-it-sees-of-the-screen) either. A question that the agent puts to somebody out of an email is theirs to read and to answer all the same.

The engine writes none of those words onto [the agent's task](../guides/worklet.md#spend-is-on-the-task) either. What the agent itself writes down of an email, in its memory, a page, a task, a chat, a file or a [meet](meets.md), is read by whoever reads that.

## Erasing

An administrator erases emails for good, with a recent proof, as with messages of the [chat](chatlet.md). The **Mail** tab of any agent has the first three, one email by itself only where it was refused. [`crewlet email erase`](../reference/cli.md#crewlet-email) and [`POST /email/erase`](../reference/api-endpoints.md#agents-email) have them all:

| What | When |
|---|---|
| every email to and from one address | at any time |
| one conversation with every email of it, or one email by its id | at any time |
| every email older than a date, but for those that somebody still waits for | at any time |
| what waits to go out | while email is off |
| everything | while email is off |

**A date leaves what somebody still waits for**, however old it is: after a stop of a week a writer has had no word yet, and Crewlet tries for days to deliver an answer. Both go with their address, or with everything.

**What waits to go out is what is written by now.** Crewlet's fixed sentence for somebody who still waits isn't, until their day is over. `crewlet email list -state accepted,handed` shows whom it would go to once no finished answer for them is left: whoever wrote an email that has a line `answer`.

Off means switched off, [stopped](#stopping-it-at-once) or on hold, for the whole company and at this moment. While nobody can tell, neither of the two goes.

You are told first how many emails that is, whose, and from when to when, and nothing goes until you agree. You are told as well to how many of them somebody still waits for an answer, also one that another mail server has put off: once those are erased, their writers get none, and no word that there is none. An email that is just being delivered ends there, although it may have arrived already.

**What an erase doesn't reach:**

- [backups made before it](../guides/backup.md#a-purge-and-the-backups-before-it), until each is deleted;
- the records of the runs that read or wrote an email and the events that started those runs, which go at [their own time](../guides/retention.md);
- what an agent took from an email into its memory, a page, a task, a chat or a file. You delete it there;
- emails to and from others that quote it or name the same person. Each goes by its own address or date;
- the sealed file and the sealed records of an email, which go as those of [any email that is deleted](#for-how-long);
- that an address wants no email, or doesn't exist. Crewlet keeps that as a hash which nobody can read back, so that no agent writes there first any more. What was used up of a budget stays used up too.

`tom+news@customer.example` is another address than `tom@customer.example`, so a person who used both has two to erase.

## What a mail server needs

A mail server is a server of yours with a public IPv4 address that can [open an email](#what-opens-an-email). `server_name` points to it. What follows has to be right for it, and it tries all of it [by itself](#a-servers-tests).

### The role

Every node with the [role `mail`](../guides/fleet.md#node-roles) can be a mail server, and so can one that lists no roles. In a list the role stands beside `data`. Leave it out of a data node that is to take no email. Add it only once the node runs a Crewlet that knows the role, and take it out before you go back to one that doesn't: that one won't start with it.

### How much memory it needs

The processes that open emails and the programs of the two models that check them run beside all else the server does. [Memory lines](../reference/memory.md#every-line) gives the least that a mail server needs, by itself and with agents at work on it, for how many emails each model checks at once (`max_concurrent`). A server with less does everything else, and no email: [`crewlet email status`](../reference/cli.md#crewlet-email) says how much it needs.

### The DNS entries

[`crewlet email status`](../reference/cli.md#crewlet-email) prints them ready to paste, with your own names and key in them, and says of each whether it stands and what to do where it doesn't. They are there as soon as `domain` is written, with email off too. For the settings above and a server at `203.0.113.7`:

| Type | Name | Value | What it does |
|---|---|---|---|
| `MX` | `agents.example.com` | `10 mx.agents.example.com.` | leads whoever writes to an agent to the mail server |
| `A` | `mx.agents.example.com` | `203.0.113.7` | says where that server is |
| `TXT` | `agents.example.com` | `v=spf1 ip4:203.0.113.7 -all` | SPF: lists where your agents' email comes from |
| `TXT` | `crewlet-1a2b3c4d._domainkey.agents.example.com` | `v=DKIM1; k=rsa; p=…` | DKIM: holds the key an email's signature is checked with |
| `TXT` | `_dmarc.agents.example.com` | `v=DMARC1; p=reject; aspf=s` | DMARC: asks others to refuse what neither SPF nor DKIM proves, and to go by no SPF entry of another domain of yours |
| `CAA` | `agents.example.com` | `0 issue ";"` | advice: forbids everybody to issue a certificate for the domain |

Some providers put the domain behind each name by themselves, and then you enter only what stands before it. Some put a proxy for web pages before each address as well, such as Cloudflare's, which takes no email: turn it off for the `A` entry. The DKIM value comes in two pieces as well, for a form that takes no more than 255 characters. Where several of your servers can take email, the entries list all of them until `server_name` points to some, and then those alone.

**With [`outgoing_name`](#on-kubernetes)** there is an `A` entry for that name too, with the address that your server sends from, and the SPF entry lists that one as neutral, with `?ip4:` in front of it: other programs may send from there, so your emails prove themselves by their signature alone. The address behind `server_name` is one that only you know, so its entry is printed without.

What somebody has entered already is named and never called missing, since it may be there on purpose: an `MX` entry that leads the domain's email elsewhere, or one that says that it takes none. An SPF entry that lets everybody send, such as one with `+all`, counts as wrong.

**A new entry can take an hour or longer to be seen.** DNS servers keep what they have heard, that there is no such entry too. Asked are the ones your server is set up with, and never its own `/etc/hosts`: Crewlet itself asks those in `/etc/resolv.conf` at port 53, or in `/run/systemd/resolve/resolv.conf` where that names systemd-resolved alone. So other programs there may find names while it finds none. If your network has a DNS server of its own that gives the mail server's name an address inside, it has to say what the world is told.

**The reverse name** of the address that your server sends from has to be `mx.agents.example.com` too, or `outgoing_name` where you have one. You set that where you rent the server, which calls it reverse DNS, rDNS or PTR. Large mail servers take nothing from an address without one.

**With [a relay](#through-a-relay)** the SPF entry lists its servers instead of yours, so its own pages say what to enter, and the reverse name doesn't matter.

**The `CAA` entry** holds nothing back. An agent reads what is written to `postmaster@`, and [until March 2028](#an-address) a certificate authority may send the code there that proves whose a domain is. Whoever talked the agent into passing it on would have a certificate in your name. If you run a web page at the domain, name your own authority in the entry instead.

### Port 25

Mail servers hand each other email at port 25. Your firewall has to let others in there, and Crewlet has to be allowed to listen, which Linux grants only root by itself: [one line in its unit, or one in the firewall](../guides/deployment.md#opening-port-25) does it. Your server also has to get out to theirs, which many hosts don't allow at first. As of December 2026:

| Host | Port 25 outwards |
|---|---|
| OVHcloud, for a VPS or a dedicated server | [open](https://docs.ovhcloud.com/en/guides/bare-metal-cloud/dedicated-servers/mail-sending-optimization) |
| netcup | shut in both directions by a rule of its firewall [that you can delete](https://www.netcup.com/en/helpcenter/documentation/server/firewall) |
| Hetzner Cloud | opened [on request](https://docs.hetzner.com/cloud/servers/faq/), after a month and the first paid invoice |
| AWS | opened [by a form](https://repost.aws/knowledge-center/ec2-port-25-throttle), which takes up to two days and can be refused |
| Google Cloud | shut until [Google judges the project](https://docs.cloud.google.com/firewall/docs/firewalls) a low risk |
| Azure | shut, [but for an enterprise agreement](https://learn.microsoft.com/en-us/troubleshoot/azure/virtual-network/troubleshoot-outbound-smtp-connectivity) |
| DigitalOcean | [shut](https://docs.digitalocean.com/support/why-is-smtp-blocked/), as are 465 and 587 |

Where it stays shut outwards, your agents' email leaves through a relay.

**Whatever stands in front of it has to say who connects.** SPF, the limits of a network and who goes first at the checks all go by that address. A router or a load balancer that passes connections on with it needs nothing. One that connects under an address of its own has to put a PROXY line in front of each connection, [and you name it](../guides/deployment.md#a-load-balancer-in-front-of-it). Whoever comes with an address from inside a network is told to try again later, since nobody can tell who that is, and the alarm `email_not_taken` says so once that goes on. A load balancer that only looks whether the port is open says nothing, and counts for nothing.

### Through a relay

A relay is another company's mail server that takes email from its customers and hands it on, as most clouds offer one. It is off unless you name one, and the only part of email that is not your own:

```yaml
email:
  relay:
    host: smtp.example.net
    port: 587
    username: crewlet
    password: ${RELAY_PASSWORD}
```

The value of the password goes into the [secret store](secret-store.md): `crewlet secrets set RELAY_PASSWORD`. Each email leaves by the settings and the password of that moment.

**It changes the way out and nothing else.** An email is checked, signed and tried as without one. What others write still comes straight to your own server, which needs its address, its name, its entries, and port 25 open inwards. Whoever runs the relay can read every email that leaves through it.

1. **Verify the whole domain with the relay**, `agents.example.com`, and not one address: each email has a return address of its own, and a relay that knows only one takes none of them. Some relays say no to a domain that isn't verified only once they have the whole email. No test here finds that, and the emails come to nothing: write to an agent yourself once, and see its answer arrive.
2. **Have the SPF entry list the relay's servers.** Its own pages name them, mostly as `v=spf1 include:NAME -all`. Take your own server's address out: nothing leaves from there, and [an agent's container](#no-agents-container-at-port-25) could pass for your company.
3. **Choose the port.** At 465 the connection is encrypted from its first byte, at every other by STARTTLS, and 587 is the usual one. Where your host shuts those as well, many relays answer at 2525.

**The engine logs in itself**, since [no process that opens an email](#what-opens-an-email) may hold a password. It does so once the connection is encrypted and the certificate is good and is for `host`. Without a good certificate, or without encryption, the relay gets neither the password nor an email. The process that delivers an email speaks with the relay through the engine, which keeps the connection and its encryption to itself.

The test [`out_25`](#a-servers-tests) then asks the relay instead of port 25 whether it takes an email from your domain to your domain's own `postmaster`, and says what is wrong and what to do. It sends none, so only an agent's email finds out that your account has sent all that it may. Nothing more is sent then, the test says why, and the next email after ten minutes tries again. Crewlet tries a password that the relay refused again after ten minutes at the earliest, and a new one at once, since many relays lock an account behind a few wrong ones.

- **A relay of your own** can stand in your own network. The SPF entry lists the address that it sends from then, which may be your mail server's. Where its certificate is from an authority of your own, put that one's certificate, as a PEM file, into `/etc/ssl/certs` on each server, and start the engine again.
- **Some relays put a return address of their own in place of ours**, and keep the notices of [what comes back](#an-email-that-comes-back). Their web page shows them then, and no agent hears of them.
- **Some take no email without a return address.** The [fixed sentence](#until-it-may-leave) is one, so nobody goes around in circles with an automatic reply. It never arrives through such a relay.

### No agent's container at port 25

An agent has a shell in its container. If that gets out at port 25, it can send email in your company's name, from the very address that the SPF entry lists and past every check. So no door opens before a line in the firewall keeps containers from it, on each server that runs them. With [a relay](#through-a-relay) you need none where your host keeps that port shut for them as well, nor on a server that the SPF entry doesn't list while the DMARC entry says `aspf=s`. The line needs root. Either of these does, the first where Docker keeps its chains for lines of yours, one for IPv4 and one for IPv6, the second with Docker and with Podman, for both protocols at once:

```bash
iptables -I DOCKER-USER -p tcp --dport 25 -j REJECT
ip6tables -I DOCKER-USER -p tcp --dport 25 -j REJECT
```

```bash
nft 'add table inet crewlet; add chain inet crewlet forward { type filter hook forward priority -1; }; add rule inet crewlet forward tcp dport 25 reject'
```

They are gone once the server restarts. To have the second at every start, write `/etc/systemd/system/no-mail-from-containers.service` and switch it on with `systemctl enable --now no-mail-from-containers`:

```ini
[Unit]
Description=Keep containers from port 25
After=nftables.service
PartOf=nftables.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft 'add table inet crewlet; add chain inet crewlet forward { type filter hook forward priority -1; }; add rule inet crewlet forward tcp dport 25 reject'

[Install]
WantedBy=multi-user.target
```

- **A firewall of yours in `/etc/nftables.conf`** empties everything else each time it is loaded. Write this into that file instead:

  ```text
  table inet crewlet {
    chain forward {
      type filter hook forward priority -1;
      tcp dport 25 reject
    }
  }
  ```

- **Docker or Podman without root** sends what a container sends as if the server itself did, so no such line tells the two apart. A mail server's containers need the one that root runs.
- **An engine that runs in a container itself** is held by the same line. Give the agents' containers a network of their own, `docker network create -o com.docker.network.bridge.name=agents0 agents` with `providers.sandbox.local.network: agents`, and have the line name it: `-i agents0` for `iptables`, `iifname agents0` before `tcp` for `nft`.
- **A pod on Kubernetes** is held by a rule of the cluster, and [each is tried](#agents-pods) before its agent starts.

### On Kubernetes

[crewlet-operator](https://github.com/crewlet/crewlet-operator) sets a cluster up for email, and says [what your cloud needs](https://github.com/crewlet/crewlet-operator/blob/main/docs/guides/offering-email.md). Whoever does it by hand needs the same:

- **A load balancer for each company**, a `Service` of type `LoadBalancer` that leads port 25 to `mail.port: 2525` of the engine's pod. With `externalTrafficPolicy: Local` the writer's address comes along, unless the load balancer is a proxy: then it has to [send its PROXY line](../guides/deployment.md#a-load-balancer-in-front-of-it). It costs money with email off too: `server_name` leads to its address, so it stays.
- **A name for the way out.** A pod's connections leave from the address of its node or of a gateway, which isn't the load balancer's. Give that address a name of its own, an `A` entry that leads to it and that reverse name, and write the name as `email.outgoing_name`. With a relay write it too, though it needs no entry then: it tells Crewlet that `server_name` leads to the load balancer and not to this server. Best is an address that stays: once it changes, your agents still get email, and theirs waits until the entries fit again.
- **Port 25 outwards.** Google Cloud and DigitalOcean keep it shut, Azure does but for some contracts, and Amazon and Hetzner until you ask ([Port 25](#port-25)). There your agents' email leaves [through a relay](#through-a-relay). What comes in needs none.
- **Nodes whose Linux can lock a process in** ([Landlock](#what-opens-an-email)). Google's own system for nodes has it on only since December 2026, so upgrade yours first. The test `lock` says what is missing, and on which node where [`CREWLET_KUBERNETES_NODE`](../reference/environment-variables.md#core) is set.
- **Memory** for a mail server whose agents work in pods: [Memory lines](../reference/memory.md#every-line) has the figure.

#### Agents' pods

What keeps an agent's pod from port 25 is a `NetworkPolicy` that names every other port. A policy can only allow, so one beside it that lets the same pods out everywhere undoes it:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: no-mail-from-boxes, namespace: crewlet-boxes}
spec:
  podSelector:
    matchLabels: {app.kubernetes.io/managed-by: crewlet, app.kubernetes.io/component: box}
    # Ask Crewlet's box, which may reach nothing at all
    matchExpressions: [{key: crewlet.ai/box-for, operator: NotIn, values: [question]}]
  policyTypes: [Egress]
  egress:
    - ports:
        - {protocol: TCP, port: 1, endPort: 24}
        - {protocol: TCP, port: 26, endPort: 65535}
        - {protocol: UDP, port: 1, endPort: 65535}
```

The cluster's network plugin has to carry it out, and not all do. Amazon's does only once you switch that on, and lets a new pod do everything for a moment unless it is in its [strict mode](https://docs.aws.amazon.com/eks/latest/userguide/cni-network-policy-configure.html). Agents' email isn't offered on Amazon's IPv6 clusters.

So **Crewlet tries each pod itself**, from inside and before the agent's run is in it: whether it reaches port 25 of the mail servers that the engine has just reached, over IPv4 and IPv6. That goes on while email is stopped or on hold, since a pod may outlast that.

- **A pod that gets there runs no agent.** Some plugins are late with a new pod's rule, so it is asked three times more within some four seconds, and then taken away. `boxes_25` says no with the name of its machine, and the door shuts. The run comes again, and [a second refusal in a row pauses the agent](agent-runtime.md#pausing-a-seat). Some ten minutes after you mend the rule at most, the door opens and the agents go on by themselves.
- **A pod that doesn't starts its agent**, once it has been asked. [That takes some seconds](code-sandbox.md#kubernetes-boxes) for each pod, and not for each run in it.
- **Port 443 is tried first**, over both as well, since nothing gets out of a pod whose network isn't up yet. A pod that hears nothing there for two seconds starts its agent all the same, and is asked again within the minute, as is every pod that was there before email went on. If it gets out then, the door shuts, while its run goes on.
- **A plugin that doesn't know `endPort`** lets a pod out at port 1 alone, so your agents have no web. `boxes_25` and the log (`email_pod_without_web`) say so.
- **Where the try itself fails** no agent starts, and its run comes again. From an image without `git` nobody can try anything, so `boxes_25` says no: the door shuts, and agents start as they would without email.
- **Where the engine itself reaches no mail server** the silence of a pod shows nothing, so the agent starts and the door stays as it is. Behind [a relay](#through-a-relay) the silence is enough.
- **Where the engine reaches them over IPv4 alone** a pod is still tried over both, and one that gets out over IPv6 runs no agent either. Its silence there proves nothing then, and `boxes_25` says so where the engine has IPv6.

## Turning it on

`crewlet email on` turns email on in the company's settings, and `crewlet email off` turns it off. So does email's page in the dashboard, **Company › Integrations › Email**: the guide has [what each of the two can do](../guides/email.md#in-the-dashboard-or-on-the-command-line). Each is the change of `enabled` that a write of the settings would make. Both say what is known to stand in the way, such as a missing DNS entry, and what to do about it, and turn email on all the same: each server opens its door by itself once [its tests](#a-servers-tests) say yes, but for the three about the way out, which keep no door shut and hold back what agents send. What the settings themselves ask for has to be there before, or nothing is changed.

Only an [administrator](identity-and-access.md#what-admin-runs) changes these settings, a role's `email_budget` included, and no agent can. (An agent that [its lead](identity-and-access.md#a-lead-edits-their-own-team) removes and adds again is a new one, held to `seat_budget`.) [Ask Crewlet](assistant.md) can prepare the change for an administrator to approve.

`enabled: true` asks for `domain`, `server_name`, `contact`, `postmaster` and both models, and a [fleet with no members](llm-fleets.md#a-fleet-with-no-members) is no model. It also asks that no agent's commands can run on the engine's own machine: `run_in: direct` is refused on every model entry an agent may run on, and as the default, since an agent with email reads what strangers write. Nor may an agent's container share the server's own network, by `local.network` or `local.run_args`: it could send email from the mail server's address, past every check. [`crewlet validate`](../reference/cli.md) and every `/config` write name all that stands in the way at once, each at its own setting.

## Whether there is email

The switch says what the company wants. Its agents have email only while all of this holds, and every node judges it for itself, right before each step that can't be taken back:

- the settings the node runs have email on and break none of its rules. An older Crewlet in the fleet can store settings that do;
- nobody has [stopped it](#stopping-it-at-once);
- whatever runs the company doesn't [hold it](../guides/operate.md#holding-the-company);
- the node has read all of this. What it hasn't read yet is a no, as in the first moments after its start.

[`crewlet email status`](../reference/cli.md#crewlet-email), [email's page](../guides/email.md#in-the-dashboard-or-on-the-command-line) and [`GET /email/status`](../reference/api-endpoints.md#agents-email) say which of them stands in the way and what to do about it.

### A server's tests

Each server with [the role](#the-role) can be a mail server. It opens its door, and its port with it, only once each of its tests has said yes to the settings it runs, but for the three about the way out: `dns`, `reverse_name` and `out_25` decide about sending alone. "Can't tell", as where a DNS server or the coordination store doesn't answer, neither opens a door nor shuts one. A no says what to do about it.

**Behind a shut door a server goes on with what was taken**: it wakes agents, and has what they write checked and sent. That begins as soon as the tests say yes that are about whether it is safe there, `builds`, `settings`, `boxes_25`, `other_boxes_25`, `lock` and `memory`, and ends when one of the first five says no, or when `address` does while the door is shut. The second model, `port` and `room` are about new email alone. The first one also reads what agents write, which waits for it while its test says no, or hasn't answered since a start or a change of the settings.

**Nothing leaves before the way out is in order once**: `address` and those three have to have said yes. After that a no of theirs has your agents' emails wait, and "can't tell" doesn't. Without a relay `dns_answers` has to say yes as well, and holds back sending whenever it doesn't, also while it can't tell. With another `domain`, `server_name`, `outgoing_name` or `relay` it is a new way out, which begins anew. So behind a load balancer, whose address `server_name` keeps pointing to, a server that comes back with another address of its own, as a pod on another node does, goes on taking email while you mend the entries.

| Test | Yes when | Asked | A later no |
|---|---|---|---|
| `builds` | every live node runs a Crewlet that can take on the work an email starts, since that work may reach any of them | every minute | stops all email here |
| `settings` | no other server runs newer settings that this one [couldn't take on](control-plane.md#posture-what-a-lagging-node-does) | every minute | stops all email here |
| `check_model` | the first checking model has answered a question as it stands now, and can be asked: it is signed in on this server, below its limits, and its budgets have room | every minute | has each email that comes wait as it finds no word, and all that agents write |
| `check_second_model` | the same of the second | the same | has each email that comes wait as it finds no word |
| `dns_answers` | a DNS server of this machine finds a new name, or says that there is no such name. One that refuses or fails says neither | every minute | has each email that comes wait, and holds back sending, but for [a relay](#through-a-relay) |
| `address` | `server_name` points to this server. With an `outgoing_name`, that it points to an address on the internet, since only you know which one is the load balancer's | every minute | leads every new email past this server and holds back sending, and behind a shut door stops all email here |
| `dns` | the `MX`, `A`, SPF, DKIM and DMARC [entries](#the-dns-entries) stand, so that an email from this server, signed with the company's key, is proven. With a relay the SPF entry has to list others than your servers, unless the relay may send from an address of theirs | every minute, and every hour once the door is open | holds back sending |
| `reverse_name` | the address that this server sends from leads back to its name, or to `outgoing_name`, or you have a relay | the same | holds back sending |
| `out_25` | the mail server of Gmail or of Outlook.com says hello to this one at [port 25](#port-25), or [your relay](#through-a-relay) takes the login and email from your domain | the same | holds back sending |
| `boxes_25` | [no agent's container](#no-agents-container-at-port-25) on this server reaches port 25, or nobody takes what it sends from there for your agents' email; and [no agent's pod](#agents-pods) that it makes does | the same | stops all email here |
| `other_boxes_25` | every other server says the same of its own | every minute | stops all email here |
| `port` | Crewlet can listen at [port 25](#port-25), or at the one that `mail.port` names | every minute | shuts the door |
| `lock` | an email of Crewlet's own was taken, proven and read here, in [processes that reach nothing](#what-opens-an-email) | every minute, and every hour once the door is open | stops all email here |
| `memory` | this server has [the memory](#how-much-memory-it-needs) that email may take, beside all else it does | the same | ends nothing, and lets nothing begin |
| `room` | this server's disk has room for an email, [the files of emails](#how-much-room-the-files-have) have some left, and others haven't [filled the server](#how-much-at-once) | every minute | has each email that doesn't fit wait |

So an older Crewlet that joins the fleet shuts email everywhere until it is upgraded: it doesn't know whom such work is for, and would let it join somebody else's. A node that has only just started and said nothing yet shuts nothing.

A checking model is asked **one real question**, about an invented email, after a start and after a change of the model or of what signs it in, and within a minute after it broke off, was too late or gave none of the words as it checked an email. One that gave no answer is asked again every three minutes while emails may wait for it: the first wherever a server works on emails, the second only behind an open door. Otherwise it is every hour, or as soon as what kept it from answering is over, and an email that it has checked since answers for it. Any other time these two tests cost nothing, however long a door waits for something else.

**While a checking model's test says no, or `room` because the disk or the files are full, no email comes in,** though the door is open. `crewlet email status` says so within a minute, and the alarm [`email_not_taken`](../reference/alarms.md) after five. Where others have filled the server `room` says so [too](#how-much-at-once), though what comes from a network that it knows may still find a place. A model that is well again checks the next email at once, and its test says so a few minutes later at most.

**It is the same while no DNS server answers a server**, which can't tell [who wrote](#who-wrote) then. Nor does it find the mail server of whoever an agent writes to, so nothing leaves there either, but through a relay, whose name the machine's own resolver looks up. What a DNS server has in its cache doesn't count, since it goes on saying that while the line behind it is down. So `dns_answers` asks for a new name each time, such as `dns-answers-k3v….gmail.com`, and where nobody says anything of that for one below `outlook.com`. It can't tell at first, and says no after five minutes, since a DNS server that starts anew is back sooner. Then the alarm [`email_not_sent`](../reference/alarms.md) says so as well. Both ways go on within a minute after one answers again.

**Two of the tests don't wait until they are asked.** A port that can't be opened after all shuts the door in that moment, and so does a process that gets past its lock while it works on an email. On a machine that has no such lock, macOS among them, `lock` says so, and beside it only `address` and `boxes_25` are asked.

A test whose no holds back sending is asked every minute until it says yes, so sending goes on soon after somebody has mended it, and after a DNS entry as soon as [it can be seen](#the-dns-entries). What a second mail server lacks holds back nothing of the first. A server that `server_name` doesn't point to takes no email. While its door is shut it works on none either, and is asked for no more than `address` and `boxes_25`, and for `lock` once something got past that, until it holds. With an `outgoing_name` Crewlet can't tell which ones these are, so each server with the role opens its door.

Two alarms tell an operator when no email comes in. [`email_not_taken`](../reference/alarms.md) says that for five minutes no server could take one or [had room for a stranger's](#how-much-at-once), or `server_name` led to none, that none that runs has the role, or that a server turns others away since [nobody can tell who they are](#port-25). [`email_lock_open`](../reference/alarms.md) says that an email can't be opened safely on a server, and what a process got past there, until the lock holds.

Neither of the two mail servers outside is greeted more than once an hour, however often email goes off and on, nor reached from a container more often. A pod that is kept in reaches neither. Once one got out, none on its machine is tried for ten minutes, and then at one address. So a line in the firewall is noticed within a minute if it refuses, as those above do, and within the hour if it drops or was missing for IPv6 alone. One that is taken away is noticed within the hour too. A server that gets no connection at port 25 asks the two at port 587, where they take the email of their own customers, which address they see it at.

### A name that moves

Another of your servers becomes the mail server once `server_name` points to it. Each of them asks the DNS every minute where the name leads, and the new one opens its door as soon as its tests say yes. What a server has heard stands while no DNS server answers it.

**The one that the name has left counts as taking no email**, whatever its door does, and sends nothing. While its door is open it lets in whoever goes by the old address, and goes on waking agents and having emails checked.

**What it lacks is no alarm while a server runs that the name leads to**, which sends every email and says itself what keeps it from sending or taking any. The old one could only ask for its old place in the DNS. So nothing has to be mended there but a no of `boxes_25`, which shuts every server's door, or of `lock`. Where none runs that the name leads to, `email_not_taken` comes after five minutes. [`email_not_sent`](#what-holds-email-up) comes with it while the old server's door is open, or else once an email has waited for half an hour.

**Your servers may hear different things for a while.** A DNS server goes on saying an entry that was changed for as long as that allowed, often an hour. If the old server hears the new address, and the new one still the old address, each leaves email to the other. That ends by itself, so leave the entries as they are. `email_not_taken` says it on both servers after an hour, and `email_not_sent` once an email has waited for half an hour.

**With an `outgoing_name` no server can know that the name has moved.** If it leads to none of them, only the time of [the last email from outside](#whether-anybody-gets-in) shows it.

### Whether anybody gets in

No test can see whether port 25 is open inwards: a server that tries its own address never leaves its network. So the status says when the last email came that a mail server outside brought, which SPF proves, one that a rule refused included. Until there is one it says that nobody was seen to get in, and how to try it: write to an agent from a mailbox elsewhere, such as your own. It opens no door and shuts none.

### When the door shuts

**Once email is off, on hold or stopped, or a test shuts the door,** the port is shut too. An email that is still being checked gets no yes any more, whatever the check comes to. Its sender hears "try again later", keeps it and comes again, for days. What was taken before [may go on](#a-servers-tests).

**While a server [goes down](agent-runtime.md#graceful-shutdown)** its port stays open to the end, and whoever connects hears the same. What it has in hand by then gets up to a minute. A server that has gone is no loss either: the others come again.

## Stopping it at once

An administrator stops email with [`crewlet email stop`](../reference/cli.md#crewlet-email), with **Stop email** on [its page](../guides/email.md#in-the-dashboard-or-on-the-command-line) or with [`PUT /email/stop`](../reference/api-endpoints.md#agents-email), and says why. The stop is one record in the [coordination store](coordination.md) that every node watches, so it is in force everywhere a moment later. A change of the switch has to be written and applied instead, which a node can miss and which can't be made here at all where [another system writes the settings](configuration.md#managed-configuration).

**A restore stops it too.** [`crewlet restore`](../guides/backup.md#restoring) stops email where the backup holds any, since the restored company knows nothing of what its emails did after the backup: an answer that arrived long ago would go out once more, whoever got one since would be told that there is none, and an email that was erased since is back. An administrator [looks at them](../guides/backup.md#before-email-goes-on), and lifts the stop.

**So does a loss of the email log's records**, for the same reason: one of them may have said that an answer was sent or an email erased. It happens when the broker comes back from an older copy without `crewlet restore`. Every data node asks the log with each heartbeat for the last record that each node had read, an evicted one's too, and whoever finds one missing stops email. A node whose row in the positions register [can't be read](../guides/replication.md#reading-a-nodes-state-log-lines) counts by what that row last said, so what it alone read after that is found once its row reads again. Until the stop stands that node writes no email on the log, so it takes and sends none, whichever way [you go on](../guides/retention.md#re-anchoring-a-recreated-or-restored-log). A log that only ends too early is looked at a second time ten seconds later, since a member of the broker's cluster that has just come to lead it can lag behind. After the broker was gone a node writes no email for 20 to 30 seconds more: what each node had read came back as old as the broker's copy, and by then every node has said it anew. Each loss stops email once: a stop that was lifted stays lifted, unless a record turns out to be lost that is newer than those it was for.

**And so does a reanchor that gives up records of that log**. [`crewlet retention reanchor`](../guides/retention.md#re-anchoring-a-recreated-or-restored-log) puts the stop before the log serves again and says so in its answer, and the stop stays if the reanchor then fails. That is so whenever it needed `-discard`, also where [another node serves the log](../guides/retention.md#after-a-nodes-rows-were-moved-aside) and it opens nothing, whenever it was given `-force`, and where records of an evicted node go with it.

A person's stop gives way to each of the three, and they are named in its reason. The engine's own stands with its reason and date and gains a loss or a reanchor that comes later, so whoever has looked already has to look anew: `crewlet email resume` lifts only the stop it showed.

**Nobody notices what only a node had read that is down.** Where each node stands comes back with the broker, so until that node starts the others take and send email on what is left. Nor does anybody notice a whole machine put back from a disk image, its broker and databases together: its log and its rows agree. So whoever puts a broker or a machine back by hand stops email [before a node starts on it](../guides/backup.md#restoring-by-hand), or with `crewlet email stop` as soon as one runs. The stop is kept on that broker too, so one from before it was put back is gone.

**It wins over the switch until an administrator lifts it**, and lifting it turns nothing on. The first stop stands: a second one changes nothing and is told who stopped email and why. A lift names the stop it lifts, so nobody lifts one they never saw. A node cut off from the coordination store keeps what it last read.

The right is that of every change of the settings: an administrator's, with a recent proof, or a machine token's. No agent has it, and [Ask Crewlet](assistant.md) can't take it with anybody's approval, since the stop holds back what Crewlet's own AI does.

While email is stopped no turn of an email starts. Those that wait start once it is on again, unless their 24 hours are over by then. An agent's run under way goes on. `crewlet seats pause <handle> -stop` ends that: a [pause](agent-runtime.md#pausing-a-seat) alone lets the run finish.

A server that is [draining](agent-runtime.md#graceful-shutdown) takes the stop too, since a company of one server has no other to ask. It takes no lift.
