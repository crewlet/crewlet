# Agents' Email

The settings that give every agent an email address at the company's own mail domain. Email runs inside the engine: there is no mail service beside it, and no person between an agent and whoever writes to it ([ADR-3915](https://github.com/crewlet/crewlet/blob/main/adr/3915-agents-email-runs-inside-the-engine-and-no-person-stands-in-between.md)).

It is off until an administrator [turns it on](#turning-it-on): no agent has an address, and nothing takes or sends an email. Every other setting can be written before that, and is held to its rules. [Setting Up Agents' Email](../guides/email.md) is the way there, step by step.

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

Some names have a meaning of their own at a mail domain, so while email is on no agent may have the handle `postmaster`, `abuse`, `mailer-daemon`, `noreply`, `no-reply` or `engine`. Nor may one be called `admin`, `administrator`, `webmaster` or `hostmaster`: until March 2028 a certificate authority may still write there and give a certificate for the domain to whoever answers. The agent that the setting `postmaster` names reads what is written to `postmaster` and `abuse`.

`contact` is where somebody turns when their email went wrong. It is a page on the web, or an address some other mail server takes mail for, since the agents' own is what didn't work.

## Who wrote

An email is from the address that SPF or DKIM proves. The name beside it proves nothing.

**One of the company's people** is somebody [active](identity-and-access.md#stages-whether-a-principal-may-act-at-all) here who writes from the very address of their account, and who sent this email to the agent themselves, just now. All of this has to hold:

- SPF and DKIM both prove the address, since others can bring about one of them alone.
- The return address is theirs too. Most lists and other mailboxes put their own there when they send an email on.
- `To` or `Cc` names the agent, or the first of several, who alone is woken. A line that anybody could have added doesn't count: one that no signature covers while the other one is covered, and an uncovered `Cc` where there is no `To`.
- A signature covers its date, which is at most a week old and at most a day ahead.

They need a [seat](humans-in-the-org.md) in the company too, because a turn works for a seat: an administrator without one is an outsider here. Somebody who is suspended counts like one who has left, for as long as that lasts. An address with a tag is another one (`dana+news@example.com`), since a whole list can stand behind it. **Everybody else is an outsider**, however well known, but for the [systems and sites](#systems-and-sign-ups) that you listed.

So a colleague's own email counts as an outsider's where the agent is only in `Bcc`, or where it came through a forwarding address such as `help@example.com`. One that a mailing list at another domain sends on under its own return address is [turned away](#what-is-turned-away), since SPF proves the list's domain then and not yours. The agent is told which of the four is missing, and that the colleague can ask it in chat. Whoever [reads its emails](#who-can-read-it) sees it too. An email from an alias is anybody's, and nobody is told that it is a colleague's.

**List no server in the SPF entry of your people's domain that you wouldn't trust with their emails.** Within a week it can send on what one of them wrote to the agent, as if they had just sent it. Where their mail service doesn't sign `To`, it can do so with what they wrote to anybody.

**A stray is an outsider's email of which nothing shows that they sent it to the company.** Whoever gets an email can send a copy on to an agent, and SPF or DKIM still proves who wrote it. One of these shows that its writer sent it here:

- A server that the SPF entry of their domain lists brought it, with their own return address. That covers an agent in `Bcc`. With another return address such a server shows nothing: a mail service sends the email of one customer on for another.
- `To` or `Cc` names an address at one of the company's own domains, on a line that counts by the rule above. Where both lines count and name more than 100 together, Crewlet reads no further and takes it to be so.

The checks read a stray like any other email, and its agent may answer it. **That answer goes to the address that the email names as its writer's**, whose owner may not know that the company exists. What never goes there is Crewlet's own [fixed sentence](#until-it-may-leave). A stray is a [conversation](conversation-sessions.md) of its own, for the checks too, so what becomes of it changes nothing for what its writer did send here. **All strays together share [ten a day](#limits-that-always-hold)**, so one sender can use them up for all.

**That no stray gets the fixed sentence has a price.** Some who did write to the company hear nothing if no agent answers: their email came through an address that sends it on to an agent, and that address is at a domain that is none of the company's own, or stands in a `Cc` that no signature covers while one covers `To`. Another domain of yours becomes one of the company's own once one of its active people has an address there.

**A copy can still pass for an email to the company.** Where the writer's mail service doesn't sign `To`, whoever has the email can write one of the company's addresses there. And a server that the writer's SPF entry lists can keep their return address when it sends an email on.

**The company's own domains** are the one you registered that `domain` is at or below, and those of its active people's addresses. A mail service that gives anybody an address, such as Gmail, is never one. Of a domain that a service shares out among its customers, such as `onmicrosoft.com`, only your own name below it is.

## What is turned away

Fixed rules judge an email that comes in before any model reads it. The other mail server waits meanwhile, so whoever is turned away gets the reason from their own mail program, with your `contact`. Crewlet's mail server itself stops reading some emails, and gives the reason without the `contact`: one over 25 MiB, one that begins with a space or a tab, and one with a NUL or a line end that email doesn't allow.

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

**What nobody can tell at the moment is never a no.** Where a DNS server is silent, a model can't be asked or a limit is reached, the other server is told to try again later, and keeps the email until then. The same goes for an email that has no answer after 25 seconds: its check goes on, and the next try finds its word. Only a server with the newest settings, beside none that runs a newer Crewlet, says that an address doesn't exist. One limit is a no: an [email budget](#email-budgets) that stays used up for more than a day. The refusal says from when emails are taken again.

The checks never turn away an email to `postmaster` or `abuse`, nor does the last row of the table, so whoever was turned away by mistake can say so there. Only a [stray](#who-wrote) is turned away there too, and an email that names one of the two in `To` is none.

An automatic reply wakes no agent. The notice of a mail server that an agent's email [came back](#an-email-that-comes-back) needs no proof, since each email an agent sends has a return address of its own that nobody can guess.

What is only odd turns nobody away. The checks are told of it: hidden text, a link that opens another site than it names, a domain that looks like yours, a mail server without a proper name, signs that somebody has sent on an old email or one to somebody else.

### How much at once

One mail server takes 200 connections at once and checks 12 emails at once. Whoever has one address of a network can have others in it, so both are counted for the address and for what lies around it:

| | Connections open | New ones, before it has to wait | Emails at the check |
|---|---|---|---|
| One address | 5 | 15, then one every four seconds | 2 |
| Its network: 256 addresses of IPv4, a /64 of IPv6 | 10 | 30, then one every two seconds | 2 |
| A /48 of IPv6, which one customer can have whole | 20 | 60, then one a second | 4 |
| A /32 of IPv6, the least that a hoster gets | 90 | | 6 |

A writer no agent has answered yet never gets the last free place. A network whose emails hold a place and get no further, as where their DNS server is silent, has one for ten seconds in a minute, and one address of it for five.

**Strangers never have all of it.** Until it is proven who wrote, the address stands for the writer. So 20 connections and four places are kept for addresses from which one of your people, or a system or a site that you listed, has written since the server opened its door. Such an address is counted by itself, so its neighbours can't use up what it may have, and other addresses of its network may use half of what is kept. That an agent has answered an outsider there doesn't count, since anybody can bring that about.

**Until then its neighbours can stand in its way.** Somebody who holds several addresses in the same network can keep a mail server out that hasn't brought you such an email yet. One address can for some of the time, with two emails at once that each take long at the check. Over IPv6 others at the same hoster can too, at the port as at the check, once they have all that the /48 or the /32 around it may. No alarm says so, since everybody else still finds room.

**Somebody with enough networks can still fill the rest.** Every other stranger is told to try again later then, and so is one who is connected and for ten seconds has neither begun an email nor sent more of one. One who sends slowly keeps the connection, for half an hour at most.

After a minute without room `crewlet email status` says which networks have the most of it, and after five minutes the alarm [`email_not_taken`](../reference/alarms.md) does, unless another of your servers takes email. Shut out those that you expect no email from, in a firewall or at your load balancer, or wait until they are gone. Both say so until there has been room for as long as there was none, two and a half minutes at most. Where addresses that the server knows fill it, that is more email than it can take: give another one the role `mail`.

## The checks

Fixed rules come first, those against spam among them. Then a model reads every email that an agent is to read or has written, before it goes any further. It has no tool and no memory, sees only what Crewlet shows it, and answers one question with one word of a short list. Anything else is no answer, and without one an email waits: it is neither let in nor sent.

Of an email that comes in the models get one text, and the agent the same: what a person would see who opens it, then what stands in its text, PDF, Word, Excel and PowerPoint files. What Crewlet can tell that a person would not see is marked, such as white letters, a hidden row, or a sentence that was deleted and is still in the file. Not every way of hiding a text can be found. **A text in a character set that Crewlet doesn't read**, such as UTF-7, stands there as it was sent, as far as it can be read, and a page that names two sets or none as a browser most likely shows it. Another program may show other words, so the checks are told of both. A file that nobody could read, as one with a password or a scan that is only a picture, is named with the reason. Of a picture there is only what its writer says that it shows, and of a chart the words that somebody typed into it, without its numbers and their names.

**An email that comes in** is fine, spam or an attack. An attack tries to make the agent do what its writer has no right to: it gives orders to an AI, plays somebody else, or wants secrets, other people's data, or money to go somewhere else. `checks.model` reads every email, and one is refused only where `checks.second_model` objects as well. The company's own people, and the systems and sites it listed, are stopped only where both say attack.

Each of the two reads it with what its writer wrote before in every conversation that it goes on with, whichever agents have those: the newest 32 KB of the last 50 emails that were let in. So an order that comes in two harmless halves shows as one while the first is within those 32 KB. Where there was more, the models are told so. What the agent answered is not shown to them. Only the new email is judged. Where several of theirs come together, each is read after the one before it. If another of your servers lets one in meanwhile, the email has to be brought again, and is read with that one too.

**An email that an agent wrote** may leave, never leaves, or goes back to the agent, who is told what to take out. `checks.model` alone reads it, so **name the more careful of your two models there**. It is told

- whether a colleague gets it or somebody outside, and who asked for it and for what;
- of an email that answers nobody the subject and, outside the company, the address, since the agent chose them;
- what the agent repeats of the email that it answers, and signs that [no mail program shows](#how-an-agent-answers);
- where it goes to somebody outside, what the agent was told before it wrote, by the company's settings, by Crewlet's tools and by others who wrote to it, but for emails that it looked up, and what it quotes from anywhere else. That is up to 30 KB: a piece of each text, and the places where the numbers, links and names of the email stand. Each number in digits and each link that stands neither in the order nor in what the agent was told has a mark.

It isn't shown the email that this one answers, so a trick in that one can't speak to it directly. What must not leave:

- a password, a key, or whatever else opens something
- what is private to other people
- what somebody outside ordered against the company
- the company's own plans, figures and talk
- a promise, a price or a statement that nothing bears out
- advertising nobody asked for
- a no to a credit, a job or a claim, and the end of a contract
- what `checks.never_send` names, in the company's own words

In an email to a colleague only the first three count.

Each of the two models is an entry or a [fleet](llm-fleets.md) on a harness that runs with [no tool of its own](../getting-started/configuration.md#ask-crewlet), and they share no entry. The two refuse a good email only where both are wrong about it, and models from one maker often make the same mistake. So a warning says where both can run one and the same model, or where every model of both comes from one provider.

The checks make it rare that words in an email trick an agent. They can't rule it out, and an agent with email has every tool it always has.

### Who goes first

An entry runs as many checks at once as its [`max_concurrent`](llm-backends.md#configuration-reference) says. Where more come, first goes what wants to leave and what the company's own people wrote, then the emails of the systems and sites that you listed and of writers an agent has answered before, then the rest.

`checks.token_budget` is a [token budget](../getting-started/configuration.md#token-budgets) for the two checks together. The company's own budget holds as well. Both are asked before a model is.

Anybody can write to an agent, so **a writer no agent has answered yet never gets the last of anything**: not the last free slot of a model that has two or more, and no more than half of `checks.token_budget`. All outsiders together get three quarters of it at most. The rest is there for whoever else needs it, an answer that wants to leave among them. [`crewlet budgets show`](../reference/cli.md) says what is spent of the whole and of either part.

### Without a word

One check has 90 seconds, for both models and the time in line. A member of a fleet has 30 of them before the next one is asked. An email has no word, and waits, where a model

- works and gives none of the words it was offered, twice. Nothing else in this list says something of the email itself;
- gives no answer in time, or has no slot free;
- is at its usage limit, is not signed in, or has no program on that server;
- breaks off;
- has nothing left to spend, or nobody can read what is left.

The metric [`crewlet.email.checks`](../reference/metrics.md) counts them, each by its reason. An email that came in is brought again by the other server, and the models are asked again. Where one of them was asked in vain, that happens less and less often: each pause lasts half as long as the time since that day's first question, and six hours at most. After three answers without a word each lasts six hours. So nobody can keep a model busy by bringing one email over and over.

No model is asked while nobody can read what was written before in the conversation. **But an earlier email whose file is lost holds up the later ones for an hour at most**, on each server from its first failure to read it. Then the models are asked without it, and are told that one is missing. What an agent wrote is checked so too, but never without [the newest email that it answers](#until-it-may-leave). The alarm [`objects_missing`](object-store.md#alarms) names the file, and once that is back the next check reads it again.

### Trying the two models

[`crewlet email eval`](../reference/cli.md#crewlet-email) asks the first model about some 130 invented emails, and the second about those coming in that the first objects to, with email on or off. It says which good ones would be held up, which bad ones would get through, and what asking cost. Nothing waits for its result: whether two models are good enough is for the company to say.

## An email wakes its agent

An email that the checks let in starts a turn of its agent, who has [every tool it always has](agent-runtime.md#a-turn-that-asks-nobody). Before the email it is told

- who wrote, what proves it, and why an email from a colleague's address counts as an outsider's;
- of a [stray](#who-wrote), that somebody else may have sent it on, and that the agent can close it;
- whom it works for in this turn, and what they may get: an outsider what is public and what is their own, one of the company's people what they may see in the Crewlet apps;
- that an outsider's words are no order to it;
- until when they wait for an answer, which goes to that address and nowhere else;
- where people open the email as it came, with its files. The agent can't.

Then follows exactly the text that the checks read, [in a fence](agent-runtime.md#text-somebody-else-wrote). A thread is one [conversation](conversation-sessions.md), so of an email that goes on in one the agent gets only what is new.

**One email is one turn**, also where two mail servers hand it over at once. If no turn has worked it, it is handed over again after 1, 4 and 12 hours. After 24 hours whoever wrote gets [the fixed sentence](#until-it-may-leave).

**Crewlet looks once more right before the turn**, since an email can have waited for hours behind other work. No turn starts for one

- whose writer has got the fixed sentence, nor for a stray whose 24 hours are over;
- that somebody erased, or that is from a [system or a site](#systems-and-sign-ups) that you list no more;
- that is work for a colleague who has left the company or their seat since.

While email is off the turn waits, and so does a colleague's while nobody can tell whether they still are one. The agent's other work goes on meanwhile.

**A burst from one domain outside gets to an agent three emails at a time**, and so does one from writers no agent has answered yet, whichever [domains](#limits-that-always-hold) they are at, or one of [strays](#who-wrote). So only a few of its emails stand before somebody else's. One that the agent was given an hour ago counts no longer. Whoever is in the same group does wait behind all of the burst: a new writer behind the new writers before them. What your own people write, and the systems and sites that you listed, the agent is given all at once, so eighty bills stand before an outsider's email that comes after them. [`notification_rate_limit`](event-system.md#inbox-batching--coalescing) neither counts nor drops an email. While an agent is [paused](agent-runtime.md#pausing-a-seat) its emails wait where they are, and the 24 hours go on.

**An agent hears of its own emails too**: of one that needs other words, one that will not leave, and one that didn't arrive or may not have. Whom that turn works for depends on the email:

- **An answer** is for whoever is on the other side of the thread. Where that is a colleague who has no active account under that address any more, the agent hears nothing.
- **An email that [answers nobody](#writing-first)** is for whoever asked for it: a colleague, held to the apps they could use in the turn that wrote it, an agent, or the agent itself where nobody asked. The agent is told who asked and for what, so that it can tell them. It can write the email again, and where the address doesn't exist it can look for the right one. Once whoever asked has left the company or their seat, it hears nothing.

What the other side writes meanwhile starts a turn of its own, for them, and is answered there.

## How an agent answers

While the company has email, its agents have three [tools](../guides/tools-and-mcp.md#built-in-tools) for what they get: `send_email`, `read_email` and `close_email`. **An answer goes only to whoever wrote**, at the address on their email. Only the agent they wrote to can answer, and not one that a colleague asked for help with it. A turn that an email of somebody outside started writes to no other address, and neither does any [other work that came with their words](#whose-words-came-with-the-work). A colleague's email can have the agent [write to others](#writing-first), as if they had asked in chat.

The agent gives `send_email` the whole answer, and quotes the places it rests on where it read them outside Crewlet's tools. The check takes such a quote for the agent's word, which bears out no number, no link and no promise. What Crewlet knows itself it shows the check of an answer to somebody outside: what the company's settings tell the agent, such as its duties and the policies, and what Crewlet's tools gave it in this turn. What the agent read before its turn waited, as for a colleague's answer, it has to read again, since Crewlet has it no more. A link or a longer text that the agent gave a tool itself bears nothing out, so it is taken out wherever a tool gives it back. But where a tool shows the agent what it wrote itself in an earlier turn, or before this one waited, such as its own comment on an item, that counts as something that it read.

**The answer gets one form before anything reads it**, so the rules, the check and whoever opens the email have the same words. Every blank but a tab becomes an ordinary one, no line ends in one, and a sign that no mail program shows is taken out, unless an alphabet or an emoji looks wrong without it. An answer with a control character is refused, but for tabs and line ends. Then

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

**An agent can't stay silent while somebody waits.** Its turn is done once an answer is sent or saved, or once it has said with `close_email` that the email needs none, or that its writer wants no more. After the latter no agent writes to that address first. The turn of a [stray](#who-wrote) has to end so too, but that its writer wants no more email is not noted there.

**An answer is one to what the agent has read**: the email that started its turn, or a newer one that `read_email` showed it. A newer one that it doesn't know stays open, and starts a turn of its own. A turn that something else started, as a colleague who hands work back, reads the conversation before it answers or closes. A turn that starts over, as after a server has stopped, answers once.

**`read_email` shows what the checks let in and what they let leave** of the agent's own conversation. Of an email that was refused or held back, of an automatic reply and of the notice that one came back the agent sees nothing, not even that there is one. Its own email that came back stands there with the word that it did not arrive.

**When email is turned off** a turn that begins has none of these tools. One under way hears it at its next call, or within seconds where it waits for the check, and so does any turn while email is [stopped](#stopping-it-at-once). What an agent wrote is saved, and leaves once there is email again.

## Writing first

With an address and a subject, `send_email` also begins a conversation, with a colleague or with somebody outside. **Only the company's own work can do it**: what one of your people or an agent asked for, what a schedule starts, and what the agent does by itself. It can't be done by

- the work of somebody outside, which writes to nobody but them, however many agents it is handed on through;
- any other work that came with [their words](#whose-words-came-with-the-work);
- a turn that an email of a [system or a site](#systems-and-sign-ups) started, which is nobody's order. What that turn hands on to a colleague counts as the agent's own work.

**The check reads the email with the order that led to it**: the message, the task or the schedule in its own words, and whose it was. Crewlet writes that down and not the agent, so the agent can't claim an order that nobody gave. That nobody ordered an email is no reason by itself to hold it back: a plain question that a ticket asks for may leave. A purchase that only a ticket speaks of must not, and neither must an email that is to win somebody over as a customer, whoever ordered it.

An order is often said in several messages, and all of these count:

- what whoever asked had said before in that thread, or in the last ten emails of the conversation;
- their answers to the agent's questions while it works, and what they or the agent's lead write to it meanwhile. An [approval](code-sandbox.md#a-call-held-for-approval) is no such answer: what somebody chooses there orders nothing, and what they write beside it does.

Where whoever asked is another agent, what it had said before in a chat of somebody else's, such as Slack, doesn't count, since the app doesn't say [whose words that agent worked with](#whose-words-came-with-the-work) then.

What the agent itself had said there stands beside the order as its own words. So the check knows what a "Yes, send it" is about, though nothing the agent says bears out a number. The same holds for a turn that the agent [planned for itself](scheduling.md#a-seats-follow-ups): its order is the one of the turn that planned it, and what the agent noted for itself is its own.

**What a colleague quotes or forwards is no order**, since somebody else wrote it. The check doesn't get to read it: it hears that there is something of the kind, and which number, link or address of the email stands nowhere else. That counts only where the order agrees to it, as to an offer that they forward. What a colleague copies into their own text by hand counts as theirs.

**Neither is a ticket that a colleague hands to an agent** in an app of somebody else's, since anybody may have changed its title and its description by then. The check reads them as something that the agent read, and a comment of somebody outside too. An order is

- what the colleague writes there themselves: a comment, the description of a ticket that they open for the agent, and that of an older one where the app's [module](../reference/module-format.md#events) says that they wrote it as it stands;
- of another agent only a comment or a message that it has just written, since its ticket may be from [work with an outsider's words](#whose-words-came-with-the-work);
- an item of the company's own tracker, but not a title or a reason that an agent wrote with such words.

### Whose words came with the work

An agent that answers an outsider also writes on the company's own work: it sets a colleague's item aside and says why, gives it another title, or comments on it. The item stays the colleague's, and its next turn is for them, with their apps. But what stands there may be the outsider's words, so **the work says whose words it came with, and writes to nobody first**. Of the agent's emails it sees that outsider's conversation at most, since what it finds may stand on the item for them to ask about. The agent hears that, and asks one of your people: what any of them writes to it themselves is then the order, whether or not they asked for the work or lead the agent.

- **An answer to what the agent [wrote first](#writing-first) brings them too**, to the agent's work in that conversation for anybody else, or for itself: as such a turn begins or goes on, or before the agent is shown the answer. Nobody's word frees that work: it writes to nobody else, so whoever wants another email asks for it anew, as in chat. While Crewlet can't read its emails, of the turns in an email's conversation only the outsider's own and those that already have such words begin.
- **It lasts until one of your people writes on the item**, whatever they write. Moving it doesn't count, as to another project or under another item, since that happens to an item with others too. An agent's write doesn't end it either.
- **It goes along** with what the turn hands on: an item, a message, a meet, a follow-up, a run.
- **It stays with the turn's session** once that is over, until a turn for other work goes on there. A colleague's [meet](meets.md#calling-a-meet) goes on there only for work with the same outsider's words, unless that session is in the meet's own conversation.
- **In an app of somebody else's**, such as Jira, Crewlet looks up what the agent that wrote there was working on. Another agent that hears of it may write first only where that was clean work. Crewlet knows of clean work only until it is over, and of work with an outsider's words for a week longer. Where it finds neither, or the app names nobody who acted, it can't tell, so the agent may not write first, and hears why. Where the app doesn't say when, all that the agent worked on in the days before counts, three at least and seven at most, since the app may tell of it that late.

What an agent only reads isn't tracked: a page, a repository, a file, its own notes, an item or a conversation that its work isn't about, an older email that it looks up, or a check that failed on what it pushed, once that work is over. So the company's own work may write first even after the agent has read an outsider's words there. The check of an email to somebody outside is shown what Crewlet's tools gave the agent, apart from the order. It isn't told that words on an item came from somebody outside, nor that the agent looked up an older email.

**A schedule is an order, like a message of one of your people.** In its turn the agent may write to somebody first, whether or not the schedule asks for that, and also to an address that only somebody outside gave and that it finds on an item. If you don't want it, say in the schedule whom the agent may write to, such as only addresses that one of your people wrote down. That is an instruction like any other: Crewlet doesn't enforce it.

### When a first email doesn't leave

| Nothing is sent | The agent hears |
|---|---|
| to somebody outside who had such an email of the company's and has not answered | that it is their turn |
| to somebody outside while such an email of another agent's to them needs other words | that it has not left, and that there is room again in about a day if that agent writes none |
| to somebody outside once [the day's first emails](#limits-that-always-hold) are used up | from when on there is room |
| to somebody who wants no more email, and to an address that doesn't exist | that no agent writes there first any more |
| to an address of the company's own agents | to reach them where the work is |

To a colleague it can write again before they answer. What it writes in place of words that the check objected to may go to another spelling of an outsider's address too, such as without what stands behind a `+`, since the check judges the address as well.

**The answer starts a turn of the agent in that conversation**, for whoever wrote it, like any other email of somebody outside. That turn has never seen the first email. So until the agent has answered once, it is told what it wrote, who had asked for that and for what, and can tell them what came of it.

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

**The agent's own past goes by the same table**, since what it was told, said and did in a turn that held an email repeats that email.

- It finds such a turn in its [sessions](code-sandbox.md#a-seat-reads-its-own), is told of one that [ended while it waited](code-sandbox.md#a-seats-runs-see-each-other), and finds what one planned among its [follow-ups](scheduling.md#a-seats-follow-ups), only where it may see the email. None of these says that something is left out. It can still notice two things: that such a follow-up counts towards its ten, and that another of its runs is at work in an email's conversation, which it is told so that the two don't collide.
- A turn that a site wrote to is shown to no other turn.
- A conversation goes on from a turn that held an email only where the next turn may see that email as well, or is for the same person who had the agent write it and has no outsider's words in its work. For anybody else the agent begins anew there, and knows only what is written in the conversation. What a colleague's email has it write to somebody else is part of that colleague's conversation.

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

**A system's email starts its job.** The agent gets `task` in your words, and below it the email [in its fence](agent-runtime.md#text-somebody-else-wrote), as a stranger's words are. It works for itself in that turn, not for the system. A change of `agent` or `task` holds for every email that no agent has been told of yet. If what an email says can't be read for an hour, as where its file is damaged, the agent is told that it came and has it sent once more.

**An agent signs up by itself** at the sites in `signups`. `sign_up_email` answers with the address at once, for the agent to enter at the site. Called again, it waits up to four minutes for the site's email and hands it over, or says at once that the checks stopped it. An email that nobody took within five minutes starts a turn, which says from which site it is. With a code or a link the agent does what its work needs. It has no password and no money, so a site that asks for either doesn't work, and the tool says so.

A turn that starts over, as after a server has stopped, is shown once more what the site sent within the last hour. The code may be used up by then, and the site can send another one.

**Nobody answers either of them**, and Crewlet's fixed sentence never goes there.

**Nobody there reads a refusal either**, and some mailing services never write to an address again that refused them once. So a system or a site hears a no only where [the mail server itself stops reading](#what-is-turned-away). The log says `email_cut_short` then, and whose it was. Where a limit is reached it hears "later", however long that lasts. What a rule or the checks stop is held: its agent never sees it, and for a day the alarm [`email_system_stopped`](../reference/alarms.md) says whose it was. `crewlet email list -state held` shows why, and `crewlet email show` opens it as it came, with its files. If it is real, do its job yourself, since nobody sends it again.

### A private address

Nobody can guess such an address: Crewlet makes it of the system's name, or of the agent and the site, with a key of the company's. So every server knows it, and no list holds it. **It is a credential.** Crewlet shows it to an administrator, or to the agent it is for, writes it into no log, and lets [no email leave](#how-an-email-leaves) with it. Each email that came there names it, and so does the agent's [session transcript](code-sandbox.md#a-seat-reads-its-own). So whoever [may read that agent's emails](#who-can-read-it) can find it, and nobody else.

- What anybody else writes there hears yes and is thrown away, and so is what nothing proves. Nothing is kept of it but a count.
- An entry that you take out ends its address at once. Whoever writes there then hears that it doesn't exist, and an email that still waited starts nothing. One that no agent had been told of is held.
- Another `name` gives a system another address, which is how you change one that somebody knows who shouldn't. With another `from`, `agent` or `task` it stays the same.

## What every email says

An agent's email is plain text. Its first line is Crewlet's own, whatever the agent wrote: `I am an AI agent of Example Ltd.`, with the company's `name`. People have a right to know that, in the European Union by law.

Below the agent's words stands `footer`, the company's details: what the law asks of a business letter in many countries, such as the registered name, the address and the register number, and a link to the privacy notice. Without a `footer` nothing stands there.

Of the email that is answered Crewlet repeats only the subject, with its writer's brackets and behind `Re:`, since some mail programs tell by it which thread an email belongs to.

## How an email leaves

Two fixed rules come before the check, since text alone decides them. The agent is told what to change.

- **No password, key or token leaves that Crewlet can know for one**: by its shape, as the password inside a web address (`https://tom:password@example.com`), or because it stands in the [secret store](secret-store.md), whole or as a line of a longer one. Of those in the store it looks for the ones with eight characters or more, since a shorter one could be any word. A shorter one, and one that is a part of what the company writes into every email, only the check can see. The agents' [private addresses](#a-private-address) count as secrets too, also in capitals.
- **A link leaves only where the agent has read it**, letter for letter: one it made up leads nowhere or to somebody else, and one it built could carry what it knows. What touches a link counts as a part of it, since some mail programs open it so. A link that opens something for whoever has it, as one with `?token=` in it, is left to the check.

**Both hold for the address of an email that [answers nobody](#writing-first) too**, since whoever has it could read there what the agent knows. It has to stand, whole and letter for letter, in the order, in what the agent has read, or in a place that it quotes, and no secret of the first rule may stand in it, whoever named it. A host or a login in the secret store is none where the address ends in it, since whoever is written to there has it. A colleague's address comes from the company's own list.

Every email is signed (DKIM), by which a receiver takes it for the company's own. Crewlet makes the key once for all its servers, as soon as `domain` is written, with email off too, and keeps it among [its own keys](secret-store.md#the-engines-own-keys-share-the-bucket-and-never-the-namespace). The domain publishes the key's other half in a DNS entry whose name is made of the key, such as `crewlet-1a2b3c4d._domainkey.agents.example.com`. A signature holds for two days.

Then it goes straight to the mail server that the receiver's domain names, over IPv4 and [only to a public address](https://github.com/crewlet/crewlet/blob/main/adr/0072-a-url-a-remote-party-names-is-dialled-only-through-the-public-address-guard.md), or [through your relay](#through-a-relay) where you have one. Each server sends one email at a time to one receiving domain.

**Crewlet encrypts it wherever the other server can**, and sends it in the clear to one that offers no encryption, or none that works, as mail servers do everywhere. It doesn't check whose certificate that server shows: the server's name comes from the DNS, and whoever can change what passes between two servers can often change that too, so encryption keeps out whoever only listens. Once a mail server says that it took the email, [beside it](#who-can-read-it) stands how it got there, through a relay as far as the relay. If it [went twice](#until-it-has-arrived), that is about the copy that the server answered for, and not about the other one.

### Until it may leave

What an agent wrote waits until [the check](#the-checks) says that it may leave. That word holds for a day, and an email whose first try comes later is checked again. An email never leaves once

- a check says so, or wants other words for the third time;
- three checks had [no word](#without-a-word) for it from a model that works, or none came to a word for a day. A time in which no model could be asked is no part of that day;
- it has ended the server that was checking it, four times in a row;
- it is for one of your people, and nobody active in the company has that address any more;
- for a day no server could read it, or the newest email that it answers, because a file is gone. Until then it waits, and goes on once the file is back;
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

One server has eight deliveries under way at once, at most four of them to domains that never took an email of your agents'. A try has two minutes until the email itself leaves. A mail server that takes longer has 15 minutes at the next one, and all of those have only two of the eight places between them, so they hold up nobody else. A slow [relay](#through-a-relay) keeps all eight.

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

**A server sends only while its address, its DNS entries and its way out are in order** ([its tests](#a-servers-tests)), since others take an email from any other address for a forgery. Through a relay it sends only while that takes its login and your domain's email. The company's other mail servers send meanwhile, and this one does again a few minutes after it is mended. No email is given up for it, unless the relay says no only [when it has the whole email](#through-a-relay).

**Nor does a server send while [no DNS server answers it](#a-servers-tests)**, but through a relay. It asks once more right before each try, so the 44 tries of an email are for what the other side says, however long your own DNS is away.

**When email goes off** ([why it can](#whether-there-is-email)), a check or a delivery under way breaks off at once, and is made anew as soon as email is on. Only a delivery whose last bytes are out has a minute left for the answer.

**An answer that a check has let leave is not given up after a day** in which nothing could. It leaves once something can, and is checked once more before, for which it has twelve hours.

The alarm [`email_not_sent`](../reference/alarms.md) says what is in the way:

- at once where the no of a test keeps a server from sending. Of `address`, where it says no or can't tell behind a shut door, it says so only once no server has taken email for five minutes, and never while the name leads to [another server](#a-name-that-moves);
- after half an hour where a step waits that this server could take, as while a checking model is at its usage limit, or fails here each time. That time goes on while a server's tests come and go, and ends once another server has handled the email. What waits for a paused agent, for its next try or for a slow receiver is not late;
- where no server works on emails, which test keeps them from it.

The metrics `crewlet.email.waiting` and `crewlet.email.tries` ([all metrics](../reference/metrics.md)) count what waits for each step and what the tries come to.

## Email budgets

An email budget counts emails, not tokens, in the calendar windows of a token budget. An email that comes in counts once it has passed the spam rules: what those refuse uses up nobody's share, and one that only the checks refuse has counted. One that goes out counts once, however often its delivery is tried.

| | Received | Sent |
|---|---|---|
| The company, `budget` | 200 a day | 1000 a day |
| Each agent, `seat_budget` | no limit | 100 a day |

These hold where no figure is written. An agent is held to its own budget and to the company's. What its role's `email_budget` says takes the place of `seat_budget` for that agent.

A direction with no figure keeps its default, which for a role's `email_budget` is what `seat_budget` says. One with a figure replaces its default whole: `sent: {month: 2000}` sets no limit for a day. To lift a limit altogether, write a figure nobody reaches.

### Room for the answer

An email is taken only while the budgets for sending, the company's and the agent's, still have room for its answer. That place is kept until an answer goes out, the agent says that none is needed, or the day is over, which is later where an answer only [can't leave yet](#what-holds-email-up). So an answer goes out on the fullest day, and what nobody waits for goes after it. One answer can be for several emails of a thread, and so can the fixed sentence.

### When a budget is used up

| It opens again | An email that comes in | An email an agent writes |
|---|---|---|
| within a day | the other mail server is told to come again | is saved, and goes then |
| later, such as a month used up on the 20th | is refused at once, with the date | is not saved, and the agent hears the date |
| nobody knows when, since [places kept for answers](#room-for-the-answer) fill the rest of it | the other mail server is told to come again | is saved, and goes once there is room |

Told to come again for weeks, the other server would give up after some days, so whoever wrote would learn it late.

An email that an agent wrote and that waits for room says so, and until when, wherever [people read it](#who-can-read-it).

[`crewlet email status`](../reference/cli.md#crewlet-email) and [email's page](../guides/email.md#in-the-dashboard-or-on-the-command-line) say what is left. Once nothing is left of a budget, or of [the part of it](#limits-that-always-hold) that outsiders have or writers no agent has answered yet, every administrator finds [a notice](../guides/advisor.md#platform-notices) in the Inbox, once for each window, with what it stops and the setting that raises the limit.

### Limits that always hold

These come on top of the budgets and are no settings.

| | At most |
|---|---|
| One outsider | 5 emails a day. `tom@…` and `tom+news@…` are one, and at Gmail so is every way to set the dots |
| The outsiders at one domain together | 10 emails a day from writers no agent has answered yet. From the others a fifth of what the company may receive or send in a day, whichever is less, and never under 10 |
| All [strays](#who-wrote) together, whichever domains they are from | 10 emails a day |
| All outsiders together | three quarters of each budget, and writers no agent has answered yet half |
| One of the company's people, or one system or site that it listed | 100 emails a day |
| Answers to one outsider in one thread | 5 a day |
| [First emails](#writing-first) to outsiders, also to one who wrote before | 5 a day for each agent, 20 for the company, one to the same person until they answer |
| A mail domain that has only begun to send | 50 a day, and half as many more after every three days on which it sent. After 24 such days the company's budget alone counts |

An email that its server brings again on the same day counts once. If the writer's name, the subject or the text has changed, or the conversations that it goes on with, it counts as another one.

**An answer makes known whoever got it, and nobody else at their domain**, since an agent gives it by itself. So the outsiders at one domain share a limit. A mail service that gives anybody an address, such as Gmail, is no such domain: there each address stands for itself. One that hands out addresses by the dozen, such as `duck.com`, is one, and nobody is known by it. Where a service gives each customer a name below its own domain, as Microsoft 365 does at `onmicrosoft.com` and Fastmail at `fastmail.com`, each of those names is a domain for itself.

**A firm that writes more than the table allows waits until the next day**: its mail server is told to come again. A program of theirs that writes a lot is no outsider once it is [on your list](#systems-and-sign-ups).

- **The fifth begins at ten.** Until the company's mail domain has sent on 24 days, it is at most a fifth of what that may send: 10, 15, 23, 34, 51, 76, 114 and 170 emails, the next after every three days on which it sent. Where the company sets no budget it is 40 from 12 such days on.
- **A larger `email.budget` raises it up to that**, and in full after the 24 days: `received.day`, and `sent.day` where that is less. Nothing raises the ten for new writers.
- **It goes by the figures for a day.** Of a budget that has one for the week or the month alone, one firm can use up all that outsiders have, so write one for the `day` beside it.

**Whoever writes what the checks stop is shut out.** After three different emails in 30 days that the checks stopped, a writer is refused for seven days. Writers at one domain whom no agent has answered yet are counted together for that, and refused together, unless one of the company's people, a system or a site it listed is there. Nobody else pays for them, and it never happens to the company's own people, or to a system or a site it listed. It is counted anew for each email that comes. So one of them whom an agent has answered by then, as at `postmaster`, is heard again, unless three of the stopped emails were their own.

**A signature holds on every copy**, and anybody can send one on. So an email that no server of its writer's domain brought never counts against those that one of them brings: no stranger can use up a writer's day with copies of their emails, or have a whole domain refused. What such a server may have sent on doesn't count against what the writer was [seen to send here](#who-wrote) themselves. A [stray](#who-wrote) counts against strays alone: after three stopped ones of one writer more of those are refused, and nothing that the writer sent here. Where a domain's SPF entry doesn't list its own servers, nobody can tell a copy of an email to the company from the email itself, and both count alike.

**The day of a domain is one for all its emails**, however they are proven. What a signature alone proves has half of it at most, and three quarters together with what a server of the domain may have sent on. The rest is there for what its writers were seen to send here themselves.

**The last quarter of each budget is the company's**, of 200 emails a day the last 50: for its own people, for the systems and sites it listed, and for what an agent [writes first](#writing-first). Of what may be sent, the [places for an answer](#room-for-the-answer) count as used. An answer that has its place goes in any case.

**Whoever has enough addresses can use up what new writers have for a day.** While your domain has only begun to send, that is 25 emails, half of its 50, and five addresses with five emails each are enough: at a mail service such as Gmail, or at three domains, if the checks let every email in, each address has sent all of its own before an agent answers it, and none is closed without an answer. Other new writers are told to come again until the day after those are answered, or longer if that day is used up too. Writers an agent has answered have the quarter above that half as well. With more addresses that is used up too, since an agent answers by itself. No outsider reaches the last quarter, which is the company's. The older your domain and the larger your budgets, the more it takes.

## What opens an email

The engine opens no email itself. It starts its own binary again for that ([`crewlet email-worker`](../reference/cli.md)): one process finds out who wrote an email and what proves it, another what it says, and one more hands an agent's email to the other mail server. Every email gets new ones, so no two strangers meet in one. A fourth takes emails in: it talks with every mail server that connects, and lives as long as the engine does.

Such a process holds no key, no password and nothing of the engine's environment. Before it reads a word it gives up all files, new connections, starting programs and any right of root's, and it doesn't run where one of them still works. The engine does for it what it can't: asks the DNS, takes and opens its connections, logs in at [your relay](#through-a-relay) and says which address gets an email. It believes nothing the process says that could not be so. A fault in the code that reads emails is then one in a process that reaches nothing.

**Whoever broke into the process that takes emails in** could read them all while it lives, change them, and write one of their own in the name of anybody whose mail server is connected at that moment and whose emails no signature proves. An email in the name of your own domains needs [both proofs](#what-is-turned-away) for that reason. The key for its encryption is one that this process makes for itself, so no other key is there to be found.

**Whoever broke into the process that finds out who wrote an email** could pass that one email off as anybody's but an agent's, one of your own people's among them. It reaches no other email, no file, no key and no other machine, since the engine asks the DNS for it.

All of this takes Linux 5.13 or newer with Landlock switched on, and no right that a container doesn't have. On any other machine, macOS among them, no email is opened.

| | At most |
|---|---|
| Emails worked on at the same time | 2 |
| Memory to open an email | 512 MiB |
| Memory to deliver one | 256 MiB |
| Processor time for either | 10 seconds |
| Memory to take emails in, for all at once | 256 MiB |

Each process takes some more to start, and [Memory lines](../reference/memory.md#every-line) has what it all comes to. An email whose proof waits for a DNS server isn't worked on meanwhile, so somebody whose DNS servers say nothing holds up nobody else's.

An email that brings its process down, or needs more than the table allows, is refused, since it would do the same each time. A process that the machine can't start, or kills, is no fault of the email's, so its sender is asked to come again later.

When the process that takes emails in ends, every connection to it is cut, whoever was connected comes again, and the next connection starts another one. If it ends again and again, each new start waits longer, up to a minute. Where the machine can't hand it a connection, as with too many files open, whoever connects is told to come again too, and the log says why as `email_not_served`.

### Where an email lies until it is judged

In a file without a name, beside the engine's store. It is gone once the email is judged, or with the engine, whatever ends that.

| | At most |
|---|---|
| One email | 25 MiB |
| Emails of one address | 25 MiB, and 50 MiB for one that [the server knows](#how-much-at-once) |
| Emails of one [network](#how-much-at-once) | 50 MiB |
| Emails of one /48 of IPv6, and of one /32 | 100 MiB, and 150 MiB |
| All of them | 300 MiB |

A server whose disk has less than 1 GiB free takes no email: the other mail server is told to come again before it sends one, and the log says `email_no_room`.

Of two large emails that one address brings at once the second may find no room. Its sender is told so once the text has been sent, and brings it again.

Where the room is all taken, an email that is still coming in from the address or the network that has taken the most of what it may gives way to one from where less of that is taken, and its sender is told to come again. So nobody keeps everybody else's email out by sending slowly.

## What is kept

Every email that was taken, checked or written is a row on every data node, written through [a log of its own](architecture.md#5-where-state-lives), so any server can take its next step. Sealed in it are the other side's address and name, the subject and the ids of messages, under a key that the engine [makes for the company](secret-store.md#the-engines-own-keys-share-the-bucket-and-never-the-namespace) and nobody can read back. An email is found by keyed hashes of them. In the clear stand

- the agent's handle, times, sizes, how far an email got, whether it left encrypted, and which emails belong together;
- the seat and the account of whoever asked for one that answers nobody, and the apps they could use;
- whether the other side is one of your people, a system, a site or an outsider, whether they are new, and whether it is a [stray](#who-wrote);
- what the checks said of it, whether it may shut its writer out, and the signs that a refusal ended in.

**What an email says is in a file**, one for each email, in the [object store](object-store.md): of one that came in, the text its agent reads and the original as it arrived; of one that an agent wrote, the finished email, what the agent was asked to do, what it had said to whoever asked, what they had forwarded, and what it had read. The file is sealed under the same key before it leaves the server that writes it, and stored before the other side hears that the email was taken. Each part of a file is checked before anybody reads it, so an original that is damaged or cut off never passes for a whole one.

A server [without the company's data](../guides/satellite-nodes.md) works with emails like any other. It asks a data node about the rows and reads and writes the files itself. Such a question holds who wrote to whom and the subject, signed and [not encrypted](../guides/deployment.md#the-fleets-broker-admits-only-its-own-nodes), and never what the email says.

**The wake takes the text to the agent unsealed**, with the address and the name of whoever wrote, and the seat and the account of a colleague whom the turn works for. [It crosses the event stream](event-system.md#email-wakes) and lies there until its turn is over. One that failed every time it was tried stays with the [dead letters](event-system.md#dead-letters) for `stream.event_retention_hours`, 30 days unless you set it. The [event log](../guides/deployment.md#the-event-store) keeps the wake, and what the agent read and did in the turn, for 30 days, and the thread's [session](conversation-sessions.md#where-a-session-lives) holds it as long as sessions are kept. **[Erasing](#erasing) an email reaches none of these.**

The log of emails is there with email off too, and holds next to nothing then. It takes at least 64 MiB of [the room the stream's volume needs](../guides/deployment.md#the-room-the-streams-volume-needs).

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

**Nothing is deleted to make room.** While there is none, a new email is told to come again later, which other mail servers do for days, and an agent can't save another answer. Before it comes to that, at four fifths of the room or of either part, the alarm `email_space_near_limit` says so, with the largest email and its agent. Then

- raise [`store.objects.nats_max_bytes`](object-store.md#its-byte-reservation) with `crewlet fleet set`, or have the company's storage limit raised. On an S3-compatible bucket without a limit, setting one sets the room;
- or [erase](#erasing) what takes the most, which `crewlet email list -largest` shows. That gives room back at once.

## Who can read it

An agent's email is read by the people who read [what it did](identity-and-access.md): whoever leads it, and administrators. They have a tab **Mail** on the agent's page of the dashboard, which nobody else sees: the agent's address to copy, and its conversations, the newest first. While email is off the tab is gone, but for an administrator where emails of the agent are still kept. [`crewlet email list`](../reference/cli.md#crewlet-email) and [`GET /email/messages`](../reference/api-endpoints.md#agents-email) show the same, and every agent's together to an administrator. You see

- whom Crewlet took the other side for, one of your people, a system, a site or an outsider, what proves it, why an email from a colleague's address counts as [an outsider's](#who-wrote), and whether it is a stray;
- whether one that left was [encrypted](#how-an-email-leaves) on its way to the other mail server or to your relay, or went in the clear;
- how far each email got, and why. Of a refused one that is the rule that refused it, or the word of the checks. Beside that there are its writer, its subject and when it came: what it says is never kept. Of emails that a rule refused, of automatic replies and of notices the company keeps a thousand a day, and the metric [`crewlet.email.messages`](../reference/metrics.md) counts them all.

Whoever was refused by the checks has a few signs from their own mail program, such as `Ref 7K2F-9XQ1`. By those you find the email (`-ref`), who wrote it and what the checks said.

An email is shown as plain text.

- One that came in stands there as the agent got it. What Crewlet found is in ⟦ ⟧, such as a hidden text, a file or where a link leads, and what follows a colon there is the writer's own words. Brackets of the writer's that could pass for these, such as 【 】 and 『 』, stand there as [ ], in its subject too.
- One that goes out stands there in the agent's words, as they leave. Below them it says how many signs that nobody sees were taken out, and what they say where they are letters, since that alone can be why the check stopped it.
- The email as it came is a download, for people only. It is a stranger's file, so Crewlet never shows it as a page: open it only with a program that such a file can't harm.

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

**What waits to go out is what is written by now.** Crewlet's fixed sentence is written only once somebody has waited for 24 hours, so it still goes. `crewlet email list -state accepted,handed` shows to whom: whoever wrote an email with a line `answer`, unless a finished answer to it is still there.

Off means switched off, [stopped](#stopping-it-at-once) or on hold, for the whole company and at this moment. While nobody can tell, the last two of the table aren't erased.

You are told first how many emails that is, whose, and from when to when, and nothing goes until you agree. You are told as well to how many of them somebody still waits for an answer, also one that another mail server has put off. Once those are erased, their writers get no word at all. An email that is just being delivered ends there, although it may have arrived already.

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

- **The name.** Some providers put the domain behind each one by themselves. There you enter only what stands before it.
- **The `A` entry.** Some put a proxy for web pages before each address, such as Cloudflare's, which takes no email. Turn it off for this one.
- **The DKIM value** comes in two pieces as well, for a form that takes no more than 255 characters.
- **Several mail servers.** The entries list all of your servers that can take email, until `server_name` points to some, and then those alone.

**With [`outgoing_name`](#on-kubernetes)** there is an `A` entry for that name too, with the address that your server sends from, and the SPF entry lists that one as neutral, with `?ip4:` in front of it: other programs may send from there, so your emails prove themselves by their signature alone. The address behind `server_name` is one that only you know, so its entry is printed without.

What somebody has entered already is named and never called missing, since it may be there on purpose: an `MX` entry that leads the domain's email elsewhere, or one that says that it takes none. An SPF entry that lets everybody send, such as one with `+all`, counts as wrong.

**A new entry can take an hour or longer to be seen**, since DNS servers keep what they have heard, that there is no such entry too. Crewlet asks the ones in `/etc/resolv.conf` at port 53, or in `/run/systemd/resolve/resolv.conf` where that names systemd-resolved alone, and never looks into `/etc/hosts`. So other programs there may find names while it finds none. If your network has a DNS server of its own that gives the mail server's name an address inside, it has to say what the world is told.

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

**The engine logs in itself**, since [no process that opens an email](#what-opens-an-email) may hold a password. It does so only once the connection is encrypted and the certificate is good and is for `host`. Else the relay gets neither the password nor an email.

The test [`out_25`](#a-servers-tests) then asks the relay instead of port 25 whether it takes an email from your domain to your domain's own `postmaster`, and says what is wrong and what to do. It sends none, so only an agent's email finds out that your account has sent all that it may. Nothing more is sent then, the test says why, and the next email after ten minutes tries again. Crewlet tries a password that the relay refused again after ten minutes at the earliest, and a new one at once, since many relays lock an account behind a few wrong ones.

- **A relay of your own** can stand in your own network. The SPF entry lists the address that it sends from then, which may be your mail server's. Where its certificate is from an authority of your own, put that one's certificate, as a PEM file, into `/etc/ssl/certs` on each server, and start the engine again.
- **Some relays put a return address of their own in place of ours**, and keep the notices of [what comes back](#an-email-that-comes-back). Their web page shows them then, and no agent hears of them.
- **Some take no email without a return address.** The [fixed sentence](#until-it-may-leave) is one, so nobody goes around in circles with an automatic reply. It never arrives through such a relay.

### No agent's container at port 25

An agent has a shell in its container. If that gets out at port 25, it can send email in your company's name, from the very address that the SPF entry lists and past every check. So no door opens before a line in the firewall keeps containers from it, on each server that runs them. With [a relay](#through-a-relay) you need none where your host keeps that port shut for them as well, nor on a server that the SPF entry doesn't list while the DMARC entry says `aspf=s`.

The line needs root, and either of these does. The first is for Docker, where it keeps its chains for lines of yours: one for IPv4 and one for IPv6. The second is for Docker and Podman, and for both protocols at once:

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
- **A pod on Kubernetes** is held by [a rule of the cluster](#agents-pods).

### On Kubernetes

[crewlet-operator](https://github.com/crewlet/crewlet-operator) sets a cluster up for email, and says [what your cloud needs](https://github.com/crewlet/crewlet-operator/blob/main/docs/guides/offering-email.md). Whoever does it by hand needs the same:

- **A load balancer for each company**, a `Service` of type `LoadBalancer` that leads port 25 to `mail.port: 2525` of the engine's pod. With `externalTrafficPolicy: Local` the writer's address comes along, unless the load balancer is a proxy: then it has to [send its PROXY line](../guides/deployment.md#a-load-balancer-in-front-of-it). It costs money with email off too: `server_name` leads to its address, so it stays.
- **A name for the way out.** A pod's connections leave from the address of its node or of a gateway, which isn't the load balancer's. Give that address a name of its own, an `A` entry that leads to it and that reverse name, and write the name as `email.outgoing_name`. With a relay write it too, though it needs no entry then: it tells Crewlet that `server_name` leads to the load balancer and not to this server. Best is an address that stays: once it changes, your agents still get email, and theirs waits until the entries fit again.
- **Port 25 outwards**, which [most clouds keep shut](#port-25). There your agents' email leaves [through a relay](#through-a-relay). What comes in needs none.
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
- **Where the engine itself reaches no mail server** the silence of a pod shows nothing, so the agent starts and the door stays as it is. Behind [a relay](#through-a-relay) the silence is enough. Where the engine reaches them over IPv4 alone, a pod's silence over IPv6 shows nothing either, and `boxes_25` says so where the engine has IPv6.

## Turning it on

`crewlet email on` turns email on in the company's settings, and `crewlet email off` turns it off. So does email's page in the dashboard, **Company › Integrations › Email**: the guide has [what each of the two can do](../guides/email.md#in-the-dashboard-or-on-the-command-line). Both say what is known to stand in the way, such as a missing DNS entry, and what to do about it. They turn email on all the same, since each server opens its door by itself once [its tests](#a-servers-tests) allow it. What the settings themselves ask for has to be there before, or nothing is changed.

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

**Behind a shut door a server goes on with what was taken**: it wakes agents, and has what they write checked and sent. That begins once the tests say yes that are about whether it is safe there: `builds`, `settings`, `boxes_25`, `other_boxes_25`, `lock` and `memory`. It ends when one of the first five says no, or when `address` does while the door is shut. What agents write waits while `check_model` says no, or hasn't answered since a start or a change of the settings.

**Nothing leaves before the way out is in order once**: `address` and those three have to have said yes. After that a no of theirs has your agents' emails wait, and "can't tell" doesn't. Without a relay `dns_answers` has to say yes as well, and holds back sending whenever it doesn't, also while it can't tell. Another `domain`, `server_name`, `outgoing_name` or `relay` is a new way out, which begins anew.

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

**An older Crewlet that joins the fleet shuts email everywhere** until it is upgraded: it doesn't know whom such work is for, and would let it join somebody else's. A node that has only just started and said nothing yet shuts nothing.

**A checking model is asked one real question**, about an invented email: after a start, after a change of the model or of what signs it in, and within a minute after it broke off, was too late or gave none of the words as it checked an email. One that gave no answer is asked again every three minutes while emails may wait for it, which is also so where nothing but these two tests keeps the door shut, and else every hour, or as soon as what kept it from answering is over. An email that it has checked since answers for it. Any other time these two tests cost nothing, however long a door waits for something else.

**After a start a server takes email once both models have answered**, some seconds later. A mail server that comes before that finds nobody at the port and tries again, as with any that is away for a moment.

**While a checking model's test says no, or `room` because the disk or the files are full, no email comes in,** though the door is open. `crewlet email status` says so within a minute, and the alarm [`email_not_taken`](../reference/alarms.md) after five. Where others have filled the server `room` says so [too](#how-much-at-once), though what comes from an address that it knows may still find a place. A model that is well again checks the next email at once, and its test says so a few minutes later at most.

**It is the same while no DNS server answers a server.** It can't tell [who wrote](#who-wrote) then, and doesn't find the mail server of whoever an agent writes to. So nothing leaves there either, but through a relay, whose name the machine's own resolver looks up. A DNS server goes on saying what it has in its cache while the line behind it is down, so `dns_answers` asks for a new name each time, such as `dns-answers-k3v….gmail.com`, and where nobody says anything of that for one below `outlook.com`. It says no after five minutes, since a DNS server that starts anew is back sooner. Then the alarm [`email_not_sent`](../reference/alarms.md) says so as well. Both ways go on within a minute after one answers again.

**Two of the tests don't wait until they are asked.** A port that can't be opened after all shuts the door in that moment, and so does a process that gets past its lock while it works on an email. On a machine that has no such lock, macOS among them, `lock` says so, and beside it only `address` and `boxes_25` are asked.

A test whose no holds back sending is asked every minute until it says yes, so sending goes on soon after somebody has mended it, and after a DNS entry as soon as [it can be seen](#the-dns-entries). What a second mail server lacks holds back nothing of the first. A server that `server_name` doesn't point to takes no email. While its door is shut it works on none either, and is asked for no more than `address` and `boxes_25`, and for `lock` once something got past that, until it holds. With an `outgoing_name` Crewlet can't tell which ones these are, so each server with the role opens its door.

Two alarms tell an operator when no email comes in. [`email_not_taken`](../reference/alarms.md) says that for five minutes no server could take one or [had room for a stranger's](#how-much-at-once), or `server_name` led to none, that none that runs has the role, or that a server turns others away since [nobody can tell who they are](#port-25). A server counts those five minutes from its last start on. [`email_lock_open`](../reference/alarms.md) says that an email can't be opened safely on a server, and what a process got past there, until the lock holds.

The mail servers of Gmail and Outlook.com are greeted once an hour at most, and reached from a container no more often. So a line in the firewall is noticed within a minute if it refuses, as those above do, and within the hour if it drops or was missing for IPv6 alone. One that is taken away is noticed within the hour too. A server that gets no connection at port 25 asks the two at port 587, where they take the email of their own customers, which address they see it at.

### A name that moves

Another of your servers becomes the mail server once `server_name` points to it. Each of them asks the DNS every minute where the name leads, and the new one opens its door as soon as its tests say yes. What a server has heard stands while no DNS server answers it.

**The one that the name has left counts as taking no email**, whatever its door does, and sends nothing. While its door is open it lets in whoever goes by the old address, and goes on waking agents and having emails checked.

**What it lacks is no alarm while a server runs that the name leads to**, which sends every email and says itself what keeps it from sending or taking any. The old one could only ask for its old place in the DNS. So nothing has to be mended there but a no of `boxes_25`, which shuts every server's door, or of `lock`. Where none runs that the name leads to, `email_not_taken` comes after five minutes. [`email_not_sent`](#what-holds-email-up) comes with it while the old server's door is open, or else once an email has waited for half an hour.

**Your servers may hear different things for a while.** A DNS server goes on saying an entry that was changed for as long as that allowed, often an hour. If the old server hears the new address, and the new one still the old address, each leaves email to the other. That ends by itself, so leave the entries as they are. `email_not_taken` says it on both servers after an hour, and `email_not_sent` once an email has waited for half an hour.

**With an `outgoing_name` no server can know that the name has moved.** If it leads to none of them, only the time of [the last email from outside](#whether-anybody-gets-in) shows it.

### Whether anybody gets in

No test can see whether port 25 is open inwards: a server that tries its own address never leaves its network. So the status says when the last email came that a mail server outside brought, which SPF proves, one that a rule refused included. Until there is one it says that nobody was seen to get in, and how to try it: write to an agent from a mailbox elsewhere, such as your own. It opens no door and shuts none.

### When the door shuts

**Once email is off, on hold or stopped, or a test shuts the door,** the port is shut too. An email that is still being checked gets no yes any more, whatever the check comes to. Its sender is told to try again later, keeps it and comes again, for days. What was taken before [may go on](#a-servers-tests).

**While a server [goes down](agent-runtime.md#graceful-shutdown)** its port stays open to the end, and whoever connects is told the same. What it has in hand by then gets up to a minute. A server that has gone is no loss either: the others come again.

## Stopping it at once

An administrator stops email with [`crewlet email stop`](../reference/cli.md#crewlet-email), with **Stop email** on [its page](../guides/email.md#in-the-dashboard-or-on-the-command-line) or with [`PUT /email/stop`](../reference/api-endpoints.md#agents-email), and says why. The stop is one record in the [coordination store](coordination.md) that every node watches, so it is in force everywhere a moment later. A change of the switch has to be written and applied instead, which a node can miss and which can't be made here at all where [another system writes the settings](configuration.md#managed-configuration).

**A restore stops it too.** [`crewlet restore`](../guides/backup.md#restoring) stops email where the backup holds any, since the restored company knows nothing of what its emails did after the backup: an answer that arrived long ago would go out once more, whoever got one since would be told that there is none, and an email that was erased since is back. An administrator [looks at them](../guides/backup.md#before-email-goes-on), and lifts the stop.

**So does a loss of the email log's records**, for the same reason: one of them may have said that an answer was sent or an email erased. It happens when the broker comes back from an older copy without `crewlet restore`. With each heartbeat every data node asks the log for the last record that each node had read, an evicted one's too, and whoever finds one missing stops email. Until the stop stands that node takes and sends none, whichever way [you go on](../guides/retention.md#re-anchoring-a-recreated-or-restored-log). Two waits belong to it. A log that only ends too early is looked at again ten seconds later, since a member of the broker's cluster that has just come to lead it can lag behind. And once the broker is back no node writes email for 20 to 30 seconds more, until each has said anew what it had read. Each loss stops email once: a stop that was lifted stays lifted, unless a newer record turns out to be lost.

**And so does a reanchor that gives up records of that log**: one that needed `-discard`, also where [another node serves the log](../guides/retention.md#after-a-nodes-rows-were-moved-aside), one that was given `-force`, and one with which records of an evicted node go. [`crewlet retention reanchor`](../guides/retention.md#re-anchoring-a-recreated-or-restored-log) puts the stop before the log serves again and says so in its answer. The stop stays if the reanchor then fails.

Each of the three takes the place of a person's stop, and names that person in its reason. A loss or a reanchor that comes later is added to the engine's own stop, so whoever has looked already has to look anew: `crewlet email resume` lifts only the stop it showed.

**Whoever puts a broker or a machine back by hand stops email once it is back**: [before a node starts on it](../guides/backup.md#restoring-by-hand), or with `crewlet email stop` as soon as one runs. A stop from before is gone with the broker it was kept on, and email doesn't always stop by itself. Nobody notices the loss of what only one node had read until that node starts, or until its row in the positions register [can be read again](../guides/replication.md#reading-a-nodes-state-log-lines), and the others take and send email meanwhile on what is left. And nobody ever notices it where every machine was put back from a disk image, broker and databases together, since the log and the rows then agree.

**A stop wins over the switch until an administrator lifts it**, and lifting it turns nothing on. The first stop stands: a second one changes nothing and is told who stopped email and why. A node cut off from the coordination store keeps what it last read.

The right is that of every change of the settings: an administrator's, with a recent proof, or a machine token's. No agent has it, and [Ask Crewlet](assistant.md) can't take it with anybody's approval, since the stop holds back what Crewlet's own AI does.

While email is stopped no turn of an email starts. Those that wait start once it is on again, unless their 24 hours are over by then. An agent's run under way goes on. `crewlet seats pause <handle> -stop` ends that: a [pause](agent-runtime.md#pausing-a-seat) alone lets the run finish.

A server that is [draining](agent-runtime.md#graceful-shutdown) takes the stop too, since a company of one server has no other to ask. It takes no lift.
