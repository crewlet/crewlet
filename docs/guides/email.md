# Setting Up Agents' Email

How to give your agents an email address each, in the order you do it. [Agents' Email](../concepts/email.md) says how all of it works, and why.

## What you need

| | |
|---|---|
| A domain for the agents | one below your own that carries no other mail, such as `agents.example.com`, and access to its DNS entries |
| A server | Linux 5.13 or newer with Landlock switched on, and a public IPv4 address |
| Disk | room for a year of emails, which may take [a fifth of the file store](../concepts/email.md#how-much-room-the-files-have). On the smallest disk that Crewlet starts on, with 14 GiB free, that is 0.5 GiB: 200 emails a day of 75 KB each fill it in about 5 weeks, and 10 of the largest, 25 MB each, fill the half that new writers have. While it is full, no email comes in |
| Memory | 5 GiB for a server that does nothing but email, 12 GiB for one where agents work as well, both with models that run in Claude Code ([Memory lines](../reference/memory.md#every-line) says what the least is) |
| Port 25 | open in both directions. [Many hosts](../concepts/email.md#port-25) open it only once you ask, and some never do |
| DNS servers | those that the server is set up with answer Crewlet, which [asks them itself](../concepts/email.md#the-dns-entries) at port 53 |
| Two models | one that reads every email, and one that has to agree before an email that comes in is refused, best from two makers. Claude Code, OpenCode or Pi has to run them, since only those [leave a model no tool](../concepts/llm-backends.md#turning-the-web-off) |
| Agents in containers | email is refused while an agent's commands can run on the engine's own machine (`direct`) |

## In the dashboard or on the command line

An administrator can do most of this on a page of the dashboard, **Company › Integrations › Email** (`#/company/integrations/email`). The steps below name the commands.

| | In the dashboard | On the command line |
|---|---|---|
| Write the settings | **Set up email**, later **Edit** beside each part | `crewlet config import company.yaml` |
| See the DNS entries to make, and what is missing | the page itself, with a copy button beside each name and value | `crewlet email status` |
| Turn email on or off | **Turn on email**, **Turn off email** | `crewlet email on`, `crewlet email off` |
| Stop it at once, and let it go on | **Stop email**, **Let email go on** | `crewlet email stop`, `crewlet email resume` |
| See what came and went, and change the budgets | the page itself, and **Edit** beside **Budgets** | `crewlet email status`, `crewlet config import company.yaml` |
| List systems and sign-ups, or give one agent a budget of its own | **Settings › Configuration** | `crewlet config import company.yaml` |
| Read an agent's emails, and erase them | the tab **Mail** on the agent's page | `crewlet email list`, `crewlet email show`, `crewlet email erase` |
| Try the two models | not there | `crewlet email eval` |

Where [another system writes the settings](../concepts/configuration.md#managed-configuration), the page shows them and can't change them. **Stop email** works there too.

## 1. Write the settings

```yaml
email:
  domain: agents.example.com
  server_name: mx.agents.example.com
  contact: https://example.com/contact
  footer: |
    Example Ltd., 1 Main Street, Springfield
    https://example.com/privacy
  postmaster: maya
  checks:
    model: big
    second_model: other
    never_send: |
      Prices we have not published.
```

- `server_name` is the mail server's own name. It can't be the domain itself.
- `contact` is where somebody turns when their email went wrong, so it can't be an agent's address.
- `footer` stands below every email: your company's details and a link to your privacy notice. That notice should say that an AI reads and answers, and [who else sees the emails](#what-the-makers-of-the-models-see).
- `postmaster` is the agent who reads what is written to `postmaster@` and `abuse@`.
- `checks` names the two models, each an entry of `providers.llm` whose `harness` is `claude-code`, `opencode` or `pi`, or a `fleet:` of such entries. **Put the more careful one first**: it reads every email, and it alone reads what leaves. The second has to agree before one that comes in is refused, so it lets in what it finds harmless.
- `never_send` is what no email to somebody outside may say, in your own words.

[The reference](../getting-started/configuration.md#agents-email) has the bounds of each. Leave `enabled` out for now, and write the file into the settings with `crewlet config import company.yaml`.

## 2. Try the two models

Do this on the server that will take the email, as the user the engine runs as: the checks run there, with that user's programs and sign-ins.

1. **Install what runs the two models, and [sign it in](../concepts/llm-backends.md#authentication).** `crewlet llm doctor big` says whether one works there, and what it lacks. Best use an account that your agents don't: everything on one account [pauses together](../concepts/llm-backends.md#a-limit-is-the-sign-ins), so once your agents have used up its limit, every email waits.
2. **Show them some 130 invented emails.**

   ```bash
   crewlet email eval -paid -company company.yaml
   ```

   It says which good ones they would hold up, which bad ones they would let through, and what asking cost. Take another pair if you don't like what you see.

## 3. Get a server ready

**On Kubernetes** [another list](../concepts/email.md#on-kubernetes) takes the place of this step and the next: a load balancer, a name for the way out, and a network policy that keeps the agents' pods from port 25.

1. **Upgrade every node of the fleet first.** Then make this one a mail server: it needs the role [`mail`](../concepts/email.md#the-role) beside `data`. A node that lists no roles has it already.
2. **Open port 25 inwards**, in the firewall of your host and in the server's own. No test of Crewlet can see whether it is open: [your first email](#8-write-the-first-email) shows it.
3. **Have your host open port 25 outwards.** Where it stays shut, send [through a relay](../concepts/email.md#through-a-relay).
4. **Let Crewlet listen there** without running it as root, by one line in its systemd unit. [Opening port 25](deployment.md#opening-port-25) has another way.

   ```ini
   [Service]
   AmbientCapabilities=CAP_NET_BIND_SERVICE
   ```

## 4. Keep the agents' containers from port 25

An agent has a shell in its container. What it sent from there at port 25 would go past every check, and still count as your company's. So run this as root on every server where agents work:

```bash
iptables -I DOCKER-USER -p tcp --dport 25 -j REJECT
ip6tables -I DOCKER-USER -p tcp --dport 25 -j REJECT
```

The lines are gone after a restart. [A unit that sets them at every start](../concepts/email.md#no-agents-container-at-port-25) stands beside those for Podman, and for a firewall that is loaded from a file.

**These lines don't hold your tool servers.** One of the type Stdio runs beside the engine and not in a container, so it reaches port 25. Connect only those that you would trust with that.

## 5. Make the DNS entries

```bash
crewlet email status
```

It prints every entry ready to paste, with your own names and key in it, and says of each whether it stands. The last one, the reverse name, you set where you rent the server. A new entry can take an hour or longer to be seen.

## 6. Choose what the tools may do

In a turn that an email starts, the agent has [every tool it always has](../concepts/agent-runtime.md#a-turn-that-asks-nobody), and nobody is asked anything. A tool at **Needs approval** is refused there. So [set each tool's level](tools-and-mcp.md#setting-each-tools-level):

- **Always allow** for what the agent needs to answer an email, such as looking up an order or opening a task;
- **Needs approval** for what must never happen because a stranger wrote, such as paying, deleting or publishing.

**Whoever writes can also ask the agent to open a web address**, which no level holds back, since the agent has a shell. The shell's request leaves from the agent's container, and no check of emails sees it. What a container reaches is yours to say, and Crewlet itself shuts nothing there: `providers.sandbox.local.network` names the network it joins, and your server's firewall says [where that leads](../concepts/code-sandbox.md#security-model). On Kubernetes a network policy does. Shut first your cloud's metadata address (`169.254.169.254` at most clouds) and your company's own network, but for what the agents need there, such as the engine itself.

**A schedule that goes through the open items can have the agent write to an address that a stranger gave**, where one stands on an item, and also where the schedule doesn't ask for emails. Say in it [whom the agent may write to](../concepts/email.md#whose-words-came-with-the-work). That is an instruction like any other: Crewlet doesn't enforce it.

## 7. Turn it on

```bash
crewlet email on
crewlet email status
```

`on` prints what still stands in the way, and turns email on all the same. Each mail server then runs [its tests](../concepts/email.md#a-servers-tests), and opens its door by itself once these say yes. Only `dns`, `reverse_name` and `out_25` have no say in that: they hold back what your agents send. `status` shows each test, and with every no what to do. Nothing has to be turned on again after you have mended it.

Only an administrator can do this, never an agent. **If you keep the settings in a file, write `enabled: true` below `email` there too:** the next `crewlet config import` takes what the file says, and would turn email off again.

## 8. Write the first email

Write to one of your agents, such as `maya@agents.example.com`, **from a mailbox elsewhere**. Your own at another mail service will do.

- The answer comes from the agent's address, and says in its first line that an AI agent wrote it.
- `crewlet email list` shows both emails, how far each got, and why.
- `crewlet email status` now says that others get in. If your email never arrives, port 25 is shut inwards.

## What an agent does with email

- It answers whoever wrote, and at that address only.
- In your company's own work it also [writes first](../concepts/email.md#writing-first), such as when you ask it to in chat. It must not do so to win somebody over as a customer, whoever asks for it.
- Whoever waits for an answer has a word within 24 hours, as long as [emails can leave](../concepts/email.md#what-holds-email-up): the agent's, or [one fixed sentence](../concepts/email.md#until-it-may-leave) with your `contact`. That sentence doesn't go to the writer of [a copy that somebody else sent on](../concepts/email.md#who-wrote). An email that needs no answer, such as a thank you, gets none.
- It knows [one of your own people](../concepts/email.md#who-wrote) only by the exact address of their account, and only where they sent the email to it themselves: not in `Bcc`, and not through a list or a forwarding address. Everybody else is an outsider, who gets what is public and what is their own.
- It takes emails of a program, such as bills or the code of a site it signs up at, only from [those that you listed](../concepts/email.md#systems-and-sign-ups).

## Budgets

Without a figure of yours the company receives 200 emails a day and sends 1000, and each agent sends 100. A domain that has never sent begins with 50 a day, and that limit rises by itself for some weeks, since others trust a new sender slowly.

A quarter of each budget is kept for your own people and for what you listed. The people of one firm get a fifth of a day's emails together, and ten more from those no agent has answered yet. What a firm writes beyond that [waits until the next day](../concepts/email.md#limits-that-always-hold).

That fifth is 40 of 200, but begins at ten a day while your domain is new. After 12 days on which your agents sent something it is the whole 40. A larger `budget` raises it for a customer who writes a lot, and counts in full after 24 such days.

`crewlet email status` says what is left, and an administrator finds a notice in the Inbox when nothing is. [Email budgets](../concepts/email.md#email-budgets) says how to raise one, for the company or for one agent, and which limits are no settings. `checks.token_budget` limits what the checks themselves may spend.

## Turning it off

The first two have a button [in the dashboard](#in-the-dashboard-or-on-the-command-line) too.

| | Do | What happens |
|---|---|---|
| At once, when something goes wrong | `crewlet email stop` | no server takes, checks or sends an email a moment later, whatever the settings say, until an administrator lifts it with `crewlet email resume` |
| For a while | `crewlet email off`, and `enabled: false` in a file that you keep the settings in | the same as soon as the settings have reached every server. Emails for your agents wait at the other mail servers, which give up after some days |
| For good | the steps below | whoever writes hears at once that nobody takes email there |

A [restore from a backup](backup.md#before-email-goes-on) stops email too, so that nothing goes out twice. Look at what waits, then lift the stop.

**For good:**

1. `crewlet email off`.
2. `crewlet email erase -all` deletes every email. It says what [it doesn't reach](../concepts/email.md#erasing), such as your backups.
3. In the DNS, make the value of the `MX` entry `0 .`, and that of the SPF entry `v=spf1 -all`. Leave the DMARC entry. Then nobody can write to your agents, or pass for one of them.
4. Shut port 25 again, and take the `email` block out of the settings.

## What the makers of the models see

Each maker gets what its model reads. What it keeps, and for how long, stands in your contract with it. A model that runs on your own machines shows nobody anything.

- **The first checking model** reads the text of every email, and of its files. With one that an agent is to read go its subject, who wrote it, and what the same writer wrote before in that conversation. With one that an agent wrote go its subject where it begins a conversation, [the order that led to it](../concepts/email.md#writing-first), such as a colleague's messages in chat, and whom it is for: a colleague's handle, or the address of somebody outside. With an answer that address goes only where the agent had read it somewhere else as well. Where somebody outside gets the email, your `never_send` goes too, and pieces of what the agent read before it wrote, so that the model can tell what it rests on.
- **The second** reads only the emails that come in and that the first objects to, with the same beside them.
- **The agent's own model** reads all that the agent reads and writes.

## What no check can rule out

- **A model can be wrong.** An email that tricks either of the two is let in, since it takes both to refuse one. It can then trick the agent, who has every tool it always has. No person reads an email before it is answered. So give an agent with email only what you could bear to see misused.
- **An answer can say too much.** The check of what leaves finds most of what shouldn't, and not all.
- **The checks judge one email at a time.** They don't see what several could tell together, by their number, their timing or who gets them. A small [budget](#budgets) leaves less room for that.
- **An email proves a mailbox, not a person.** Whoever has broken into a colleague's mailbox is that colleague to your agents.
- **A good email can be turned away.** Its writer hears so at once, with your `contact` and a few signs, such as `Ref 7K2F-9XQ1`, by which `crewlet email list -ref` finds it.
